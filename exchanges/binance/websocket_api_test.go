package binance

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/buger/jsonparser"
	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/dispatch"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchange/stream"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/logtest"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
	"github.com/thrasher-corp/gocryptotrader/types"
	"golang.org/x/time/rate"
)

// wsAPIFixture is a WebSocket API method's recorded response to the parameters that request it
type wsAPIFixture struct {
	Signed bool            `json:"signed"`
	Params map[string]any  `json:"params"`
	Status int64           `json:"status"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

var loadWsAPIFixtures = sync.OnceValues(func() (map[string][]wsAPIFixture, error) {
	raw, err := os.ReadFile("testdata/wsSpotAPI.json")
	if err != nil {
		return nil, err
	}
	var fixtures map[string][]wsAPIFixture
	return fixtures, json.Unmarshal(raw, &fixtures)
})

// wsAPIRequestIDs holds the ID of every request sent to wsAPIMock, which the tests' exchanges take from one source
var wsAPIRequestIDs sync.Map

// wsAPIMock answers each WebSocket API request with the fixture whose parameters equal the request's, after checking
// that it carries an ID no other request has, and that a SIGNED request carries the placeholder API key, a timestamp and
// a valid signature over its other parameters
func wsAPIMock(tb testing.TB, msg []byte, w *gws.Conn) error {
	tb.Helper()
	fixtures, err := loadWsAPIFixtures()
	require.NoError(tb, err, "loadWsAPIFixtures must not error")
	var req struct {
		ID     string         `json:"id"`
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	require.NoError(tb, json.Unmarshal(msg, &req), "request must decode")
	assert.NotEmptyf(tb, req.ID, "%s should carry an ID to match its reply by", req.Method)
	_, used := wsAPIRequestIDs.LoadOrStore(req.ID, true)
	assert.Falsef(tb, used, "%s should carry an ID no other request has", req.Method)
	params := maps.Clone(req.Params)
	if params == nil {
		params = map[string]any{}
	}
	signature, signed := params["signature"]
	if signed {
		delete(params, "signature")
		payload, err := websocketParams(params).signaturePayload()
		require.NoError(tb, err, "signaturePayload must not error")
		assert.Equalf(tb, hmacSignature("mock-api-secret", payload), signature, "%s signature should cover every other parameter", req.Method)
		assert.Equalf(tb, "mock-api-key", params["apiKey"], "%s should send the API key", req.Method)
		assert.Positivef(tb, params["timestamp"], "%s should send a timestamp", req.Method)
		delete(params, "apiKey")
		delete(params, "timestamp")
	}
	for _, f := range fixtures[req.Method] {
		fixtureParams := f.Params
		if fixtureParams == nil {
			fixtureParams = map[string]any{}
		}
		if f.Signed != signed || !reflect.DeepEqual(fixtureParams, params) {
			continue
		}
		resp := map[string]any{
			"id":         req.ID,
			"status":     200,
			"rateLimits": []map[string]any{{"rateLimitType": "REQUEST_WEIGHT", "interval": "MINUTE", "intervalNum": 1, "limit": 6000, "count": 2}},
		}
		if f.Status != 0 {
			resp["status"] = f.Status
		}
		if len(f.Error) != 0 {
			resp["error"] = f.Error
		} else {
			resp["result"] = f.Result
		}
		data, err := json.Marshal(resp)
		require.NoError(tb, err, "response must encode")
		return w.WriteMessage(gws.TextMessage, data)
	}
	tb.Errorf("no %s fixture matches signed %t parameters %v", req.Method, signed, params)
	return w.WriteMessage(gws.TextMessage, fmt.Appendf(nil, `{"id":%q,"status":400,"error":{"code":-1,"msg":"no fixture"}}`, req.ID))
}

// wsAPIFixtureResult decodes the result of a method's fixture into the type the method returns. Methods returning a
// type they share with REST endpoints are compared with it, since the type's REST tests compare every decoded field
func wsAPIFixtureResult[T any](tb testing.TB, method string, index int) T {
	tb.Helper()
	fixtures, err := loadWsAPIFixtures()
	require.NoError(tb, err, "loadWsAPIFixtures must not error")
	require.Lessf(tb, index, len(fixtures[method]), "%s must have fixture %d", method, index)
	var result T
	require.NoErrorf(tb, json.Unmarshal(fixtures[method][index].Result, &result), "%s fixture %d result must decode", method, index)
	return result
}

// wsAPITimeRange returns the time range the fixtures were recorded with, or the last hour in live tests
func wsAPITimeRange() (start, end time.Time) {
	if mockTests {
		return time.UnixMilli(1744103854944), time.UnixMilli(1744190254944)
	}
	end = time.Now()
	return end.Add(-time.Hour), end
}

// newWsAPITestExchange returns an exchange connected only to the WebSocket API, which the fixtures serve in mock tests
// and Binance in live tests, or its testnet when useTestNet is set. Live tests of SIGNED methods skip before connecting
// without credentials, or without permission to manipulate orders when canManipulateOrders is passed
func newWsAPITestExchange(tb testing.TB, signed bool, canManipulateOrders ...bool) *Exchange {
	tb.Helper()
	ex := newTestExchange(tb)
	if signed && !mockTests {
		sharedtestvalues.SkipTestIfCredentialsUnset(tb, ex, canManipulateOrders...)
	}
	setup := ex.spotWebsocketAPIConnectionSetup(ex.Config)
	if mockTests {
		useMockWebsocket(tb, ex, setup, wsAPIMock)
	} else {
		if useTestNet {
			setup.URL = testnetWebsocketAPIURL
		}
		useWebsocket(tb, ex, setup)
	}
	require.NoError(tb, ex.Websocket.Connect(tb.Context()), "Connect must not error")
	return ex
}

// newExactWebsocketAPIExchange returns an exchange whose WebSocket API answers each request, which must be signed and equal
// to want without its API key, timestamp and signature, with reply. want is a method and its parameters, such as
// `order.status {"orderId":28,"symbol":"BTCUSDT"}`, and reply a response's status and its result or error
func newExactWebsocketAPIExchange(t *testing.T, want, reply string) (ex *Exchange, sent func() int) {
	t.Helper()
	ex = newTestExchange(t)
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
	var count atomic.Int32
	useMockWebsocket(t, ex, ex.spotWebsocketAPIConnectionSetup(ex.Config), func(tb testing.TB, msg []byte, w *gws.Conn) error {
		tb.Helper()
		count.Add(1)
		var req struct {
			ID     string                     `json:"id"`
			Method string                     `json:"method"`
			Params map[string]json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(msg, &req); err != nil {
			return err
		}
		for _, signing := range []string{"apiKey", "timestamp", "signature"} {
			assert.Containsf(tb, req.Params, signing, "%s should be signed", req.Method)
			delete(req.Params, signing)
		}
		params, err := json.Marshal(req.Params)
		if err != nil {
			return err
		}
		assert.Equal(tb, want, req.Method+" "+string(params), "the request should be the expected one")
		return w.WriteMessage(gws.TextMessage, fmt.Appendf(nil, `{"id":%q,%s}`, req.ID, reply))
	})
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	return ex, func() int { return int(count.Load()) }
}

// userDataAssets returns the assets of the exchange's User Data Stream subscriptions by subscription ID
func userDataAssets(ex *Exchange) map[uint64]asset.Item {
	ex.userData.mu.Lock()
	defer ex.userData.mu.Unlock()
	assets := make(map[uint64]asset.Item, len(ex.userData.subscriptions))
	for id, account := range ex.userData.subscriptions {
		assets[id] = account.asset
	}
	return assets
}

// configuredAccount returns the account the exchange's configured credentials sign for on an asset
func configuredAccount(ex *Exchange, a asset.Item) *assetAccount {
	return &assetAccount{creds: *ex.GetDefaultCredentials(), asset: a}
}

// hmacSignature returns the signature Binance expects of a payload, made without the package's own signing code
func hmacSignature(secret, payload string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}

func TestSignWebsocketAPIParams(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	ex.SkipAuthCheck = true
	ex.SetCredentials(&accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
	params := websocketParams{
		"symbol": "BTCUSDT", "side": "SELL", "type": "LIMIT", "timeInForce": "GTC", "quantity": "0.01000000",
		"price": "52000.00", "recvWindow": uint64(100), "symbols": []string{"BTCUSDT", "ETHUSDT"}, "omitZeroBalances": true,
	}
	require.NoError(t, ex.signWebsocketAPIParams(t.Context(), params), "signWebsocketAPIParams must not error")
	timestamp, ok := params["timestamp"].(int64)
	require.True(t, ok, "timestamp must be an integer")
	assert.Equal(t, "mock-api-key", params["apiKey"], "apiKey should be the API key")
	payload := "apiKey=mock-api-key&omitZeroBalances=true&price=52000.00&quantity=0.01000000&recvWindow=100&side=SELL" +
		`&symbol=BTCUSDT&symbols=["BTCUSDT","ETHUSDT"]&timeInForce=GTC&timestamp=` + strconv.FormatInt(timestamp, 10) + "&type=LIMIT"
	assert.Equal(t, hmacSignature("mock-api-secret", payload), params["signature"], "signature should sign the parameters sorted by name")

	// Signing the same parameters again, as a retry does, must not sign the earlier signature
	require.NoError(t, ex.signWebsocketAPIParams(t.Context(), params), "signWebsocketAPIParams must not error signing again")
	unsigned := maps.Clone(params)
	delete(unsigned, "signature")
	payload, err := unsigned.signaturePayload()
	require.NoError(t, err, "signaturePayload must not error")
	assert.Equal(t, hmacSignature("mock-api-secret", payload), params["signature"], "signing again should sign every parameter but the signature")

	assert.ErrorIs(t, ex.signWebsocketAPIParams(t.Context(), websocketParams{"symbol": func() {}}), errWebsocketAPIRequestFailed, "signWebsocketAPIParams should error for a parameter that it cannot sign")

	ex.SkipAuthCheck = false
	ex.API.AuthenticatedSupport = true
	ex.SetCredentials(&accounts.Credentials{})
	assert.ErrorIs(t, ex.signWebsocketAPIParams(t.Context(), websocketParams{}), exchange.ErrCredentialsAreEmpty, "signWebsocketAPIParams should error without credentials")

	t.Run("caller with an account of its own", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
		params := websocketParams{"symbol": "BTCUSDT"}
		require.NoError(t, ex.signWebsocketAPIParams(clientContexts["another account's credentials"](t.Context()), params), "signWebsocketAPIParams must not error")
		assert.Equal(t, "other-key", params["apiKey"], "apiKey should be the caller's API key")
		payload := fmt.Sprintf("apiKey=other-key&symbol=BTCUSDT&timestamp=%d", params["timestamp"])
		assert.Equal(t, hmacSignature("other-secret", payload), params["signature"], "signature should be made with the caller's secret")
	})
}

func TestRateLimitAndSignWebsocketAPIParams(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	ex.SkipAuthCheck = true
	ex.SetCredentials(&accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
	params := websocketParams{"symbol": "BTCUSDT"}
	require.NoError(t, ex.rateLimitAndSignWebsocketAPIParams(t.Context(), spotOrderRate, params), "rateLimitAndSignWebsocketAPIParams must not error")
	assert.NotEmpty(t, params["signature"], "rateLimitAndSignWebsocketAPIParams should sign the parameters")

	params = websocketParams{"symbol": "BTCUSDT"}
	err := ex.rateLimitAndSignWebsocketAPIParams(t.Context(), request.Unset, params)
	assert.ErrorIs(t, err, common.ErrNilPointer, "rateLimitAndSignWebsocketAPIParams should return the error of a limit without a limiter")
	assert.NotContains(t, params, "signature", "rateLimitAndSignWebsocketAPIParams should not sign a request it cannot rate limit")

	ex.SkipAuthCheck = false
	ex.API.AuthenticatedSupport = true
	ex.SetCredentials(&accounts.Credentials{})
	err = ex.rateLimitAndSignWebsocketAPIParams(t.Context(), spotOrderRate, websocketParams{})
	assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "rateLimitAndSignWebsocketAPIParams should return the signing error")
}

// useRateLimitedWsAPI connects an exchange's WebSocket API connection to mock with the rate limits Setup gives it
func useRateLimitedWsAPI(t *testing.T, ex *Exchange, mock mockws.WsMockFunc) {
	t.Helper()
	s := httptest.NewTestServer(t, mockws.CurryWsMockUpgrader(t, mock))
	s.Start()
	setup := ex.spotWebsocketAPIConnectionSetup(ex.Config)
	setup.URL = "ws" + strings.TrimPrefix(s.URL, "http")
	ex.Config.ConnectionMonitorDelay = time.Hour
	ex.Websocket = sharedtestvalues.NewTestWebsocket()
	require.NoError(t, ex.Websocket.Setup(&websocket.ManagerSetup{
		ExchangeConfig:               ex.Config,
		Features:                     &ex.Features.Supports.WebsocketCapabilities,
		UseMultiConnectionManagement: true,
		RateLimitDefinitions:         ex.Requester.GetRateLimiterDefinitions(),
	}), "Websocket Setup must not error")
	ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
	require.NoError(t, ex.Websocket.SetupNewConnection(setup), "SetupNewConnection must not error")
	t.Cleanup(func() {
		if ex.Websocket.IsConnected() {
			assert.NoError(t, ex.Websocket.Shutdown(), "Shutdown should not error")
		}
	})
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
}

// orderPlacedMock answers order.place requests with a placed order
func orderPlacedMock(tb testing.TB, msg []byte, w *gws.Conn) error {
	tb.Helper()
	var req WebsocketAPIRequest
	if err := json.Unmarshal(msg, &req); err != nil {
		return err
	}
	return w.WriteMessage(gws.TextMessage, fmt.Appendf(nil, `{"id":%q,"status":200,"result":{"symbol":"BTCUSDT","orderId":1,"orderListId":-1,"clientOrderId":"x","transactTime":1791284980615}}`, req.ID))
}

func TestSendSignedWebsocketAPIRequestSignsAfterRateLimit(t *testing.T) {
	t.Parallel()
	// MockHTTPInstance would disable the rate limiter whose queue this test measures
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.Name = t.Name()
	// The order pool admits ten orders a second, so the queue of orders outlasts a one second recvWindow. Orders signed
	// after their wait carry timestamps spread across the queue, while orders signed before it would all carry the
	// time they were made, and Binance would reject the later ones with -1021. The queue and the timestamps are
	// measured where the orders are made rather than on arrival, as a stalled test run delays arrivals however the
	// orders are signed
	const recvWindow = time.Second
	var mu sync.Mutex
	var signed []time.Time
	var firstArrival time.Time
	useRateLimitedWsAPI(t, ex, func(tb testing.TB, msg []byte, w *gws.Conn) error {
		tb.Helper()
		var req WebsocketAPIRequest
		if err := json.Unmarshal(msg, &req); err != nil {
			return err
		}
		timestamp, ok := req.Params["timestamp"].(float64)
		if !ok {
			return fmt.Errorf("no timestamp in %s", msg)
		}
		mu.Lock()
		if len(signed) == 0 {
			firstArrival = time.Now()
		}
		signed = append(signed, time.UnixMilli(int64(timestamp)))
		mu.Unlock()
		return orderPlacedMock(tb, msg, w)
	})
	ex.SkipAuthCheck = true
	ex.SetCredentials(&accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})

	const orders = 25
	errs := make(chan error, orders)
	var wg sync.WaitGroup
	start := time.Now()
	for range orders {
		wg.Go(func() {
			_, err := ex.WebsocketPlaceNewOrder(t.Context(), &WebsocketPlaceOrderRequest{Symbol: currency.NewBTCUSDT(), Side: "BUY", Type: "LIMIT", TimeInForce: "GTC", Price: 1, Quantity: 1})
			errs <- err
		})
	}
	wg.Wait()
	queued := time.Since(start)
	close(errs)
	for err := range errs {
		assert.NoError(t, err, "WebsocketPlaceNewOrder should place each order")
	}
	assert.Greater(t, queued, recvWindow, "the orders should have queued for longer than the recvWindow")
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, signed, orders, "every order must reach the server")
	earliest, latest := slices.MinFunc(signed, time.Time.Compare), slices.MaxFunc(signed, time.Time.Compare)
	// A stalled test run can sign the earliest late, by no more than the first order took to arrive
	assert.Greater(t, latest.Sub(earliest)+firstArrival.Sub(start), recvWindow, "WebsocketPlaceNewOrder should sign each order after its wait, so the queued orders' timestamps should span the queue")
}

func TestSendSignedWebsocketAPIRequestChargesRateLimitOnce(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	// An order pool refilling once an hour keeps the second order waiting however long the first takes to answer
	definitions := GetRateLimits()
	definitions[spotOrderRate] = request.NewRateLimitWithWeight(time.Hour, 1, 1)
	requester, err := request.New(ex.Name, &http.Client{}, request.WithLimiter(definitions))
	require.NoError(t, err, "request.New must not error")
	ex.Requester = requester
	useRateLimitedWsAPI(t, ex, orderPlacedMock)
	ex.SkipAuthCheck = true
	ex.SetCredentials(&accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
	// A fresh order pool admits one order at once, so charging an order twice would need a delay
	_, err = ex.WebsocketPlaceNewOrder(request.WithDelayNotAllowed(t.Context()), &WebsocketPlaceOrderRequest{Symbol: currency.NewBTCUSDT(), Side: "BUY", Type: "LIMIT", TimeInForce: "GTC", Price: 1, Quantity: 1})
	require.NoError(t, err, "WebsocketPlaceNewOrder must charge the order pool once")
	_, err = ex.WebsocketPlaceNewOrder(request.WithDelayNotAllowed(t.Context()), &WebsocketPlaceOrderRequest{Symbol: currency.NewBTCUSDT(), Side: "BUY", Type: "LIMIT", TimeInForce: "GTC", Price: 1, Quantity: 1})
	assert.ErrorIs(t, err, request.ErrDelayNotAllowed, "WebsocketPlaceNewOrder should wait for the order pool before a second order")
}

func TestSendSignedWebsocketAPIRequestCancelled(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	var received atomic.Int32
	useRateLimitedWsAPI(t, ex, func(tb testing.TB, msg []byte, w *gws.Conn) error {
		tb.Helper()
		received.Add(1)
		return orderPlacedMock(tb, msg, w)
	})
	ex.SkipAuthCheck = true
	ex.SetCredentials(&accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := ex.WebsocketPlaceNewOrder(ctx, &WebsocketPlaceOrderRequest{Symbol: currency.NewBTCUSDT(), Side: "BUY", Type: "LIMIT", TimeInForce: "GTC", Price: 1, Quantity: 1})
	assert.ErrorIs(t, err, context.Canceled, "WebsocketPlaceNewOrder should return the cancellation of an order cancelled before it was sent")
	// The server answers requests in order, so a cancelled order sent before this one would be counted by its reply
	_, err = ex.WebsocketPlaceNewOrder(t.Context(), &WebsocketPlaceOrderRequest{Symbol: currency.NewBTCUSDT(), Side: "BUY", Type: "LIMIT", TimeInForce: "GTC", Price: 1, Quantity: 1})
	require.NoError(t, err, "WebsocketPlaceNewOrder must not error")
	assert.Equal(t, int32(1), received.Load(), "an order cancelled before it was sent should not reach the server")
}

func TestUserDataStreamSubscriptionLateResponse(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	ex.SkipAuthCheck = true
	ex.SetCredentials(&accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
	received, release := make(chan struct{}, 1), make(chan struct{})
	var releaseOnce sync.Once
	releaseResponse := func() { releaseOnce.Do(func() { close(release) }) }
	useMockWebsocket(t, ex, ex.spotWebsocketAPIConnectionSetup(ex.Config), func(tb testing.TB, msg []byte, w *gws.Conn) error {
		tb.Helper()
		var req WebsocketAPIRequest
		if err := json.Unmarshal(msg, &req); err != nil {
			return err
		}
		select {
		case received <- struct{}{}:
		default:
		}
		<-release
		return w.WriteMessage(gws.TextMessage, fmt.Appendf(nil, `{"id":%q,"status":200,"result":{"subscriptionId":7}}`, req.ID))
	})
	t.Cleanup(releaseResponse)
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	errs := make(chan error, 1)
	go func() {
		_, err := ex.WebsocketSubscribeUserDataStream(ctx)
		errs <- err
	}()
	select {
	case <-received:
	case err := <-errs:
		require.FailNowf(t, "WebsocketSubscribeUserDataStream must send its request", "it returned first: %v", err)
	case <-time.After(30 * time.Second):
		require.FailNow(t, "WebsocketSubscribeUserDataStream must send its request")
	}
	cancel()
	select {
	case err := <-errs:
		assert.ErrorIs(t, err, context.Canceled, "WebsocketSubscribeUserDataStream should return the cancellation")
	case <-time.After(30 * time.Second):
		require.FailNow(t, "WebsocketSubscribeUserDataStream must return once cancelled")
	}
	// Binance made the subscription, so its events must still find their account
	releaseResponse()
	assert.Eventually(t, func() bool {
		return maps.Equal(userDataAssets(ex), map[uint64]asset.Item{7: asset.Spot})
	}, 30*time.Second, 10*time.Millisecond, "a subscription answered after its request was cancelled should be recorded")
}

func TestUserDataStreamsEndWithConnection(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	ex.SkipAuthCheck = true
	ex.SetCredentials(&accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
	useMockWebsocket(t, ex, ex.spotWebsocketAPIConnectionSetup(ex.Config), wsAPIMock)
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	pending := func() int {
		ex.userData.mu.Lock()
		defer ex.userData.mu.Unlock()
		return len(ex.userData.pending)
	}

	conn, err := ex.Websocket.GetConnection(spotWebsocketAPI)
	require.NoError(t, err, "GetConnection must not error")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = ex.sendUserDataStreamSubscription(ctx, conn, configuredAccount(ex, asset.Spot), wsConnectionMessageRate, "userDataStream.subscribe.signature", websocketParams{}, nil)
	require.ErrorIs(t, err, context.Canceled, "sendUserDataStreamSubscription must return the cancellation")
	assert.Zero(t, pending(), "a subscription request cancelled before it was sent should not be pending")

	// The connection reconnects without authenticating, so only the new connection can end the last one's state
	ex.userData.expect("answered", configuredAccount(ex, asset.Spot))
	ex.userData.recordResponse("answered", []byte(`{"id":"answered","status":200,"result":{"subscriptionId":3}}`))
	ex.userData.expect("unanswered", configuredAccount(ex, asset.Spot))
	require.NoError(t, ex.Websocket.Shutdown(), "Shutdown must not error")
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	assert.Zero(t, pending(), "a new connection should end the last one's subscription requests")
	assert.Empty(t, userDataAssets(ex), "a new connection should end the last one's subscriptions")
}

func TestWebsocketParamsSetString(t *testing.T) {
	t.Parallel()
	params := websocketParams{}
	params.setString("timeInForce", "")
	assert.Empty(t, params, "setString should leave an empty value out")
	params.setString("timeInForce", "GTC")
	params.setString("timeZone", "8")
	params.setString("newClientOrderId", " web 6A1b&c=3 ")
	params.setString("timeInForce", "")
	assert.Equal(t, websocketParams{"timeInForce": "GTC", "timeZone": "8", "newClientOrderId": " web 6A1b&c=3 "}, params, "setString should set each value as it is, and leave a parameter alone for an empty one")
	params.setString("timeInForce", "IOC")
	assert.Equal(t, websocketParams{"timeInForce": "IOC", "timeZone": "8", "newClientOrderId": " web 6A1b&c=3 "}, params, "setString should replace a parameter set before")
}

func TestWebsocketParamsSetUint(t *testing.T) {
	t.Parallel()
	params := websocketParams{}
	params.setUint("fromId", 0)
	assert.Empty(t, params, "setUint should leave zero out")
	params.setUint("fromId", 12569099453)
	params.setUint("limit", 1)
	params.setUint("orderId", math.MaxUint64)
	params.setUint("fromId", 0)
	assert.Equal(t, websocketParams{"fromId": uint64(12569099453), "limit": uint64(1), "orderId": uint64(math.MaxUint64)}, params, "setUint should set each value as an integer without narrowing it, and leave a parameter alone for zero")
	params.setUint("limit", 1000)
	assert.Equal(t, websocketParams{"fromId": uint64(12569099453), "limit": uint64(1000), "orderId": uint64(math.MaxUint64)}, params, "setUint should replace a parameter set before")
}

func TestWebsocketParamsSetFloat(t *testing.T) {
	t.Parallel()
	params := websocketParams{}
	params.setFloat("price", 0)
	assert.Empty(t, params, "setFloat should leave zero out")
	params.setFloat("price", 0.00000001)
	params.setFloat("quantity", 123456789.12345678)
	params.setFloat("stopPrice", 23416.1)
	params.setFloat("quoteOrderQty", 1e21)
	params.setFloat("icebergQty", -0.123456789)
	params.setFloat("price", 0)
	exp := websocketParams{"price": "0.00000001", "quantity": "123456789.12345678", "stopPrice": "23416.1", "quoteOrderQty": "1000000000000000000000", "icebergQty": "-0.123456789"}
	assert.Equal(t, exp, params, "setFloat should set each value as a string of its shortest exact decimal without an exponent, and leave a parameter alone for zero")
	params.setFloat("price", 52000)
	exp["price"] = "52000"
	assert.Equal(t, exp, params, "setFloat should replace a parameter set before")
}

func TestWebsocketParamsSetTime(t *testing.T) {
	t.Parallel()
	params := websocketParams{}
	params.setTime("startTime", time.Time{})
	assert.Empty(t, params, "setTime should leave the zero time out")
	params.setTime("startTime", time.UnixMilli(1744103854944))
	params.setTime("endTime", time.Unix(1744190254, 944999999).In(time.FixedZone("AEST", 10*60*60)))
	params.setTime("startTime", time.Time{})
	assert.Equal(t, websocketParams{"startTime": int64(1744103854944), "endTime": int64(1744190254944)}, params, "setTime should set each time as an integer of its whole Unix milliseconds in any zone, and leave a parameter alone for the zero time")
	params.setTime("startTime", time.UnixMilli(0))
	assert.Equal(t, websocketParams{"startTime": int64(0), "endTime": int64(1744190254944)}, params, "setTime should replace a parameter set before, and take the Unix epoch as a time")
}

func TestWebsocketParamsSetBool(t *testing.T) {
	t.Parallel()
	params := websocketParams{}
	params.setBool("omitZeroBalances", false)
	assert.Empty(t, params, "setBool should leave false out")
	params.setBool("omitZeroBalances", true)
	params.setBool("computeCommissionRates", true)
	params.setBool("omitZeroBalances", false)
	assert.Equal(t, websocketParams{"omitZeroBalances": true, "computeCommissionRates": true}, params, "setBool should set true as a boolean, and leave a parameter alone for false")
}

func TestWebsocketParamsSignaturePayload(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		params websocketParams
		exp    string
	}{
		{"no parameters", nil, ""},
		{"one parameter", websocketParams{"symbol": "BTCUSDT"}, "symbol=BTCUSDT"},
		{"named string types", websocketParams{"side": SideSell, "type": OrderTypeLimit}, "side=SELL&type=LIMIT"},
		{
			"every type",
			websocketParams{
				"type": OrderTypeLimit, "timestamp": int64(1744103854944), "symbols": []string{"BTCUSDT", "ETHUSDT"}, "symbolStatus": "TRADING", "symbol": "BTCUSDT",
				"price": "0.00000001", "orderId": uint64(math.MaxUint64), "omitZeroBalances": true, "offset": int64(-1), "limit": 5, "computeCommissionRates": false,
			},
			"computeCommissionRates=false&limit=5&offset=-1&omitZeroBalances=true&orderId=18446744073709551615&price=0.00000001" +
				`&symbol=BTCUSDT&symbolStatus=TRADING&symbols=["BTCUSDT","ETHUSDT"]&timestamp=1744103854944&type=LIMIT`,
		},
		{"empty text", websocketParams{"newClientOrderId": "", "symbol": "BTCUSDT"}, "newClientOrderId=&symbol=BTCUSDT"},
		{"text a query would encode", websocketParams{"newClientOrderId": "gct:1/2 3%&=é", "timeZone": "+05:45"}, "newClientOrderId=gct:1/2 3%&=é&timeZone=+05:45"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			payload, err := tc.params.signaturePayload()
			require.NoError(t, err, "signaturePayload must not error")
			assert.Equal(t, tc.exp, payload, "signaturePayload should join the parameters sorted by name, each as the text its request carries")
		})
	}

	t.Run("value JSON cannot encode", func(t *testing.T) {
		t.Parallel()
		_, cause := json.Marshal(func() {})
		require.Error(t, cause, "Marshal must not encode a function")
		payload, err := websocketParams{"apiKey": "key", "invalid": func() {}}.signaturePayload()
		require.ErrorIs(t, err, errWebsocketAPIRequestFailed, "signaturePayload must reject a value JSON cannot encode")
		assert.EqualError(t, err, `websocket API request failed "invalid": `+cause.Error(), "signaturePayload should name the parameter")
		wrapped, ok := err.(interface{ Unwrap() []error })
		require.True(t, ok, "signaturePayload must wrap the encoding error beside its own")
		assert.Contains(t, wrapped.Unwrap(), cause, "signaturePayload should keep the encoding error")
		assert.Empty(t, payload, "signaturePayload should return no text to sign with its error")
	})
}

// assertWaitsFor checks that call waits until release is called and then returns, so that a call missing the lock it
// needs, held until its release, fails without the race detector too
func assertWaitsFor(t *testing.T, release, call func()) {
	t.Helper()
	returned := make(chan struct{})
	go func() {
		call()
		close(returned)
	}()
	select {
	case <-returned:
		assert.Fail(t, "the call should wait for the release")
	case <-time.After(50 * time.Millisecond):
	}
	release()
	select {
	case <-returned:
	case <-time.After(10 * time.Second):
		assert.Fail(t, "the call should return once released")
	}
}

// spotAccount and marginAccount are the accounts whose subscriptions the user data stream record tests register
var (
	spotAccount   = assetAccount{accounts.Credentials{Key: "spot-key", Secret: "spot-secret"}, asset.Spot}
	marginAccount = assetAccount{accounts.Credentials{Key: "margin-key", Secret: "margin-secret", SubAccount: "margin-sub-account"}, asset.Margin}
)

func TestUserDataStreamsExpect(t *testing.T) {
	t.Parallel()
	u := userDataStreams{subscriptions: map[uint64]assetAccount{3: marginAccount}}
	u.expect("spot", &spotAccount)
	u.expect("margin", &marginAccount)
	u.returned("spot")
	u.expect("Spot", &spotAccount)
	exp := &userDataStreams{
		pending:       map[string]assetAccount{"spot": spotAccount, "margin": marginAccount, "Spot": spotAccount},
		awaiting:      map[string]assetAccount{"margin": marginAccount, "Spot": spotAccount},
		subscriptions: map[uint64]assetAccount{3: marginAccount},
	}
	assert.Equal(t, exp, &u, "expect should add each request to those pending and those awaited, and change nothing else")
	u.expect("Spot", &marginAccount)
	exp.pending["Spot"], exp.awaiting["Spot"] = marginAccount, marginAccount
	assert.Equal(t, exp, &u, "expect should take the account a request ID was last registered for")

	u.reset()
	u.expect("spot", &spotAccount)
	exp = &userDataStreams{pending: map[string]assetAccount{"spot": spotAccount}, awaiting: map[string]assetAccount{"spot": spotAccount}, subscriptions: u.subscriptions}
	assert.Equal(t, exp, &u, "expect should register requests after a reset")
	u.mu.Lock()
	assertWaitsFor(t, u.mu.Unlock, func() { u.expect("waiting", &spotAccount) })
}

func TestUserDataStreamsReturned(t *testing.T) {
	t.Parallel()
	var u userDataStreams
	u.returned("unknown")
	assert.Equal(t, new(userDataStreams), &u, "returned should change nothing before a request is made")
	u.expect("First", &spotAccount)
	u.expect("second", &spotAccount)
	u.expect("third", &marginAccount)
	// Each call after the first finds no request awaited under its ID
	for _, requestID := range []string{"First", "First", "unknown"} {
		u.returned(requestID)
	}
	exp := &userDataStreams{
		pending:  map[string]assetAccount{"First": spotAccount, "second": spotAccount, "third": marginAccount},
		awaiting: map[string]assetAccount{"second": spotAccount, "third": marginAccount},
	}
	assert.Equal(t, exp, &u, "returned should end the wait for its request alone, and leave it pending for a late response")

	u.recordResponse("second", []byte(`{"id":"second","status":200,"result":{"subscriptionId":4}}`))
	u.returned("second")
	exp = &userDataStreams{
		pending:       map[string]assetAccount{"First": spotAccount, "third": marginAccount},
		awaiting:      map[string]assetAccount{"third": marginAccount},
		subscriptions: map[uint64]assetAccount{4: spotAccount},
	}
	assert.Equal(t, exp, &u, "returned should leave the subscription a request's response recorded")
	u.returned("third")
	exp.awaiting = map[string]assetAccount{}
	assert.Equal(t, exp, &u, "returned should leave the requests pending and the subscriptions recorded when no request is awaited any more")
	u.mu.Lock()
	assertWaitsFor(t, u.mu.Unlock, func() { u.returned("unknown") })
}

func TestUserDataStreamsRecordResponse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, requestID, response string
		// exp holds every subscription after the response, of which 0 and 5 were recorded before it
		exp map[uint64]assetAccount
	}{
		{"spot subscription", "Spot", `{"id":"Spot","status":200,"result":{"subscriptionId":1}}`, map[uint64]assetAccount{0: marginAccount, 5: marginAccount, 1: spotAccount}},
		{"margin subscription", "margin", `{"id":"margin","status":200,"result":{"subscriptionId":1,"expirationTime":1749094553955907}}`, map[uint64]assetAccount{0: marginAccount, 5: marginAccount, 1: marginAccount}},
		{"largest subscription ID", "Spot", `{"id":"Spot","status":200,"result":{"subscriptionId":18446744073709551615}}`, map[uint64]assetAccount{0: marginAccount, 5: marginAccount, math.MaxUint64: spotAccount}},
		{"subscription ID in use", "Spot", `{"id":"Spot","status":200,"result":{"subscriptionId":5}}`, map[uint64]assetAccount{0: marginAccount, 5: spotAccount}},
		{"subscription ID zero in use", "Spot", `{"id":"Spot","status":200,"result":{"subscriptionId":0}}`, map[uint64]assetAccount{0: spotAccount, 5: marginAccount}},
		{"rejection", "Spot", `{"id":"Spot","status":400,"error":{"code":-2015,"msg":"Invalid API-key, IP, or permissions for action."}}`, map[uint64]assetAccount{0: marginAccount, 5: marginAccount}},
		{"null result", "Spot", `{"id":"Spot","status":200,"result":null}`, map[uint64]assetAccount{0: marginAccount, 5: marginAccount}},
		{"null subscription ID", "Spot", `{"id":"Spot","status":200,"result":{"subscriptionId":null}}`, map[uint64]assetAccount{0: marginAccount, 5: marginAccount}},
		{"subscription ID outside the result", "Spot", `{"id":"Spot","status":200,"subscriptionId":7,"result":{}}`, map[uint64]assetAccount{0: marginAccount, 5: marginAccount}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			u := userDataStreams{
				pending:       map[string]assetAccount{"Spot": spotAccount, "margin": marginAccount, "given up": spotAccount},
				awaiting:      map[string]assetAccount{"Spot": spotAccount, "margin": marginAccount},
				subscriptions: map[uint64]assetAccount{0: marginAccount, 5: marginAccount},
			}
			u.recordResponse(tc.requestID, []byte(tc.response))
			exp := &userDataStreams{
				pending:       map[string]assetAccount{"Spot": spotAccount, "margin": marginAccount, "given up": spotAccount},
				awaiting:      map[string]assetAccount{"Spot": spotAccount, "margin": marginAccount},
				subscriptions: tc.exp,
			}
			delete(exp.pending, tc.requestID)
			delete(exp.awaiting, tc.requestID)
			assert.Equal(t, exp, &u, "recordResponse should end its request alone, and record the subscription of a successful response for the request's account")
		})
	}

	t.Run("rejection of an account already subscribed", func(t *testing.T) {
		t.Parallel()
		var u userDataStreams
		u.expect("spot", &spotAccount)
		u.expect("margin", &marginAccount)
		u.expect("rejected", &spotAccount)
		u.recordResponse("spot", []byte(`{"id":"spot","status":200,"result":{"subscriptionId":0}}`))
		u.recordResponse("margin", []byte(`{"id":"margin","status":200,"result":{"subscriptionId":1,"expirationTime":1749094553955907}}`))
		u.recordResponse("rejected", []byte(`{"id":"rejected","status":400,"error":{"code":-2015,"msg":"Invalid API-key, IP, or permissions for action."}}`))
		assert.Equal(t, map[uint64]assetAccount{0: spotAccount, 1: marginAccount}, u.subscriptions, "successful responses should record their subscriptions, and a rejection should leave them alone")
		assert.Empty(t, u.pending, "responses should end their requests' pending state")
	})

	t.Run("requests answered late, twice or never made", func(t *testing.T) {
		t.Parallel()
		var u userDataStreams
		u.recordResponse("unknown", []byte(`{"id":"unknown","status":200,"result":{"subscriptionId":3}}`))
		assert.Equal(t, new(userDataStreams), &u, "a response to a request that is not a subscription should not record one")
		u.expect("spot", &spotAccount)
		u.expect("margin", &marginAccount)
		u.returned("spot")
		u.recordResponse("unknown", []byte(`{"id":"unknown","status":200,"result":{"subscriptionId":3}}`))
		response := []byte(`{"id":"spot","status":200,"result":{"subscriptionId":0}}`)
		u.recordResponse("spot", response)
		exp := &userDataStreams{
			pending:       map[string]assetAccount{"margin": marginAccount},
			awaiting:      map[string]assetAccount{"margin": marginAccount},
			subscriptions: map[uint64]assetAccount{0: spotAccount},
		}
		assert.Equal(t, exp, &u, "a response should record its subscription though its sender gave up, and one to an unknown request nothing")
		u.remove(0)
		u.recordResponse("spot", response)
		exp.subscriptions = map[uint64]assetAccount{}
		assert.Equal(t, exp, &u, "a response should record its subscription once")
		u.mu.Lock()
		assertWaitsFor(t, u.mu.Unlock, func() { u.recordResponse("unknown", nil) })
	})
}

func TestParseSubscriptionID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, data string
		path       []string
		exp        uint64
		err        error
	}{
		{"response", `{"id":"1","status":200,"subscriptionId":4,"result":{"subscriptionId":9}}`, []string{"result", "subscriptionId"}, 9, nil},
		{"event", `{"event":{"subscriptionId":9},"subscriptionId":4}`, []string{"subscriptionId"}, 4, nil},
		{"zero", `{"subscriptionId":0}`, []string{"subscriptionId"}, 0, nil},
		{"largest ID", `{"subscriptionId":18446744073709551615}`, []string{"subscriptionId"}, math.MaxUint64, nil},
		{"no ID", `{"event":{"e":"balanceUpdate"}}`, []string{"subscriptionId"}, 0, jsonparser.KeyPathNotFoundError},
		{"cut short", `{"subscriptionId":`, []string{"subscriptionId"}, 0, jsonparser.MalformedJsonError},
		{"null", `{"subscriptionId":null}`, []string{"subscriptionId"}, 0, strconv.ErrSyntax},
		{"negative", `{"subscriptionId":-1}`, []string{"subscriptionId"}, 0, strconv.ErrSyntax},
		{"fraction", `{"subscriptionId":1.5}`, []string{"subscriptionId"}, 0, strconv.ErrSyntax},
		{"hexadecimal text", `{"subscriptionId":"0x10"}`, []string{"subscriptionId"}, 0, strconv.ErrSyntax},
		{"past the largest ID", `{"subscriptionId":18446744073709551616}`, []string{"subscriptionId"}, math.MaxUint64, strconv.ErrRange},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseSubscriptionID([]byte(tc.data), tc.path...)
			require.ErrorIs(t, err, tc.err, "parseSubscriptionID must return the expected error")
			assert.Equal(t, tc.exp, got, "parseSubscriptionID should return the ID at the path, and with an error none or the largest one it is past")
		})
	}
}

func TestUserDataStreamsAccount(t *testing.T) {
	t.Parallel()
	u := userDataStreams{
		pending:       map[string]assetAccount{"7": spotAccount},
		awaiting:      map[string]assetAccount{"7": spotAccount},
		subscriptions: map[uint64]assetAccount{0: spotAccount, 1: marginAccount, math.MaxUint64: spotAccount},
	}
	for _, tc := range []struct {
		name    string
		streams *userDataStreams
		id      uint64
		exp     assetAccount
		ok      bool
	}{
		{"spot subscription", &u, 0, spotAccount, true},
		{"margin subscription", &u, 1, marginAccount, true},
		{"largest subscription ID", &u, math.MaxUint64, spotAccount, true},
		{"unknown subscription", &u, 7, assetAccount{}, false},
		{"nothing subscribed yet", new(userDataStreams), 0, assetAccount{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			account, ok := tc.streams.account(tc.id)
			assert.Equal(t, tc.ok, ok, "account should report whether the subscription is known")
			assert.Equal(t, tc.exp, account, "account should return the subscription's account")
		})
	}
	u.mu.Lock()
	assertWaitsFor(t, u.mu.Unlock, func() { u.account(0) })
}

func TestUserDataStreamsHas(t *testing.T) {
	t.Parallel()
	// So many other accounts' streams that a check of one of them alone would rarely pass
	subscriptions, awaiting := make(map[uint64]assetAccount), make(map[string]assetAccount)
	for i := range uint64(1000) {
		subscriptions[i], awaiting[strconv.FormatUint(i, 10)] = marginAccount, marginAccount
	}
	subscribed, requested := maps.Clone(subscriptions), maps.Clone(awaiting)
	subscribed[1000], requested["spot"] = spotAccount, spotAccount
	anotherAccount, subAccount, anotherAsset := spotAccount, spotAccount, spotAccount
	anotherAccount.creds.Key, subAccount.creds.SubAccount, anotherAsset.asset = "another-key", "sub-account", asset.Margin
	for _, tc := range []struct {
		name    string
		streams *userDataStreams
		account assetAccount
		exp     bool
	}{
		{"nothing subscribed", new(userDataStreams), spotAccount, false},
		{"other accounts' subscriptions and requests", &userDataStreams{pending: awaiting, awaiting: awaiting, subscriptions: subscriptions}, spotAccount, false},
		{"spot subscribed", &userDataStreams{subscriptions: subscribed}, spotAccount, true},
		{"spot request awaited", &userDataStreams{pending: requested, awaiting: requested}, spotAccount, true},
		{"spot request given up", &userDataStreams{pending: requested, awaiting: awaiting, subscriptions: subscriptions}, spotAccount, false},
		{"margin subscribed", &userDataStreams{subscriptions: map[uint64]assetAccount{1: marginAccount}}, marginAccount, true},
		{"margin request awaited", &userDataStreams{awaiting: map[string]assetAccount{"margin": marginAccount}}, marginAccount, true},
		{"margin request awaited beside a spot subscription", &userDataStreams{awaiting: map[string]assetAccount{"margin": marginAccount}, subscriptions: map[uint64]assetAccount{0: spotAccount}}, marginAccount, true},
		{"spot subscribed beside a margin request awaited", &userDataStreams{awaiting: map[string]assetAccount{"margin": marginAccount}, subscriptions: map[uint64]assetAccount{0: spotAccount}}, spotAccount, true},
		{"spot subscribed and awaited, but not margin", &userDataStreams{awaiting: map[string]assetAccount{"spot": spotAccount}, subscriptions: map[uint64]assetAccount{0: spotAccount}}, marginAccount, false},
		{"spot subscribed and awaited with another API key", &userDataStreams{awaiting: map[string]assetAccount{"spot": anotherAccount}, subscriptions: map[uint64]assetAccount{0: anotherAccount}}, spotAccount, false},
		{"margin subscribed and awaited with spot's credentials", &userDataStreams{awaiting: map[string]assetAccount{"margin": anotherAsset}, subscriptions: map[uint64]assetAccount{0: anotherAsset}}, spotAccount, false},
		{"spot subscribed and awaited for a sub-account", &userDataStreams{awaiting: map[string]assetAccount{"spot": subAccount}, subscriptions: map[uint64]assetAccount{0: subAccount}}, spotAccount, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, tc.streams.has(&tc.account), "has should report whether the account's stream is subscribed or its subscription awaited")
		})
	}
	var u userDataStreams
	u.mu.Lock()
	assertWaitsFor(t, u.mu.Unlock, func() { u.has(&spotAccount) })
	require.True(t, u.mu.TryLock(), "has must release the lock")
	u.mu.Unlock()
}

func TestUserDataStreamsRemove(t *testing.T) {
	t.Parallel()
	var unused userDataStreams
	unused.remove(0)
	assert.Equal(t, new(userDataStreams), &unused, "remove should change nothing before a subscription is recorded")
	newStreams := func(subscriptions map[uint64]assetAccount) *userDataStreams {
		return &userDataStreams{pending: map[string]assetAccount{"0": spotAccount}, awaiting: map[string]assetAccount{"0": spotAccount}, subscriptions: subscriptions}
	}
	u := newStreams(map[uint64]assetAccount{0: spotAccount, 1: marginAccount, 2: spotAccount, 1<<32 + 1: spotAccount})
	u.remove(9)
	assert.Equal(t, newStreams(map[uint64]assetAccount{0: spotAccount, 1: marginAccount, 2: spotAccount, 1<<32 + 1: spotAccount}), u, "remove should change nothing for an ID without a subscription")
	for _, id := range []uint64{0, 0, 1<<32 + 1} { // The second 0 finds no subscription either
		u.remove(id)
	}
	assert.Equal(t, newStreams(map[uint64]assetAccount{1: marginAccount, 2: spotAccount}), u, "remove should forget its subscription alone")
	u.remove(1)
	u.remove(2)
	assert.Equal(t, newStreams(map[uint64]assetAccount{}), u, "remove should leave the requests alone when it forgets the last subscription")
	u.mu.Lock()
	assertWaitsFor(t, u.mu.Unlock, func() { u.remove(1) })
}

func TestUserDataStreamsReset(t *testing.T) {
	t.Parallel()
	var u userDataStreams
	u.reset()
	assert.Equal(t, new(userDataStreams), &u, "reset should change nothing before a request is made")
	u.expect("spot", &spotAccount)
	u.expect("margin", &marginAccount)
	u.recordResponse("margin", []byte(`{"id":"margin","status":200,"result":{"subscriptionId":1,"expirationTime":1749094553955907}}`))
	u.expect("unanswered", &spotAccount)
	u.returned("unanswered")
	u.reset()
	assert.Empty(t, u.pending, "reset should forget every request, awaited or not")
	assert.Empty(t, u.awaiting, "reset should end the wait for every request")
	assert.Empty(t, u.subscriptions, "reset should forget every subscription")
	u.recordResponse("spot", []byte(`{"id":"spot","status":200,"result":{"subscriptionId":0}}`))
	assert.Empty(t, u.subscriptions, "a response to a request made before a reset should record no subscription")
	for _, tc := range []struct {
		name    string
		streams *userDataStreams
	}{
		{"a request awaited alone", &userDataStreams{pending: map[string]assetAccount{"spot": spotAccount}, awaiting: map[string]assetAccount{"spot": spotAccount}}},
		{"a request given up alone", &userDataStreams{pending: map[string]assetAccount{"spot": spotAccount}, awaiting: map[string]assetAccount{}}},
		{"a subscription alone", &userDataStreams{subscriptions: map[uint64]assetAccount{0: spotAccount}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.streams.reset()
			assert.Empty(t, tc.streams.pending, "reset should forget the request")
			assert.Empty(t, tc.streams.awaiting, "reset should end the wait for the request")
			assert.Empty(t, tc.streams.subscriptions, "reset should forget the subscription")
		})
	}
	u.mu.Lock()
	assertWaitsFor(t, u.mu.Unlock, u.reset)
}

func TestSendWebsocketAPIRequest(t *testing.T) { //nolint:tparallel // The cases share ex and its connection in order
	t.Parallel()
	ex := newTestExchange(t)
	err := ex.SendWebsocketAPIRequest(t.Context(), spotDefaultRate, "session.status", nil, nil)
	assert.ErrorIs(t, err, websocket.ErrNotConnected, "SendWebsocketAPIRequest should error without a connection")
	err = ex.SendSignedWebsocketAPIRequest(t.Context(), spotDefaultRate, "account.status", nil, nil)
	assert.ErrorIs(t, err, websocket.ErrNotConnected, "SendSignedWebsocketAPIRequest should error without a connection")

	responses := map[string]string{
		"error":      `"status":400,"error":{"code":-1121,"msg":"Invalid symbol."}`,
		"error.data": `"status":418,"error":{"code":-1003,"msg":"Way too much request weight used; IP banned until 1659146400000.","data":{"serverTime":1659142907531,"retryAfter":1659146400000}}`,
		"status":     `"status":429`,
		"null":       `"status":200,"result":null`,
		"result":     `"status":200,"result":{"subscriptionId":4}`,
	}
	useMockWebsocket(t, ex, ex.spotWebsocketAPIConnectionSetup(ex.Config), func(tb testing.TB, msg []byte, w *gws.Conn) error {
		tb.Helper()
		var req WebsocketAPIRequest
		require.NoError(tb, json.Unmarshal(msg, &req), "request must decode")
		return w.WriteMessage(gws.TextMessage, fmt.Appendf(nil, `{"id":%q,%s}`, req.ID, responses[req.Method]))
	})
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	// The cases share ex and its connection in order, so each also checks that a request keeps nothing from the last
	for _, method := range []string{"error", "error.data", "status"} {
		t.Run(subtestName(method), func(t *testing.T) {
			err = ex.SendWebsocketAPIRequest(t.Context(), spotDefaultRate, method, nil, nil)
			assert.ErrorIsf(t, err, errWebsocketAPIRequestFailed, "SendWebsocketAPIRequest should return the %s response's error", method)
		})
	}
	err = ex.SendWebsocketAPIRequest(t.Context(), spotDefaultRate, "error", nil, nil)
	assert.ErrorIs(t, err, currency.ErrPairNotFound, "SendWebsocketAPIRequest should return the error the code maps to")
	err = ex.SendWebsocketAPIRequest(t.Context(), spotDefaultRate, "error.data", nil, nil)
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr, "SendWebsocketAPIRequest must return an APIError")
	assert.Equal(t, &APIError{Code: -1003, Message: "Way too much request weight used; IP banned until 1659146400000.", Data: json.RawMessage(`{"serverTime":1659142907531,"retryAfter":1659146400000}`)}, apiErr, "SendWebsocketAPIRequest should return the error's code, message and data")
	var result WebsocketUserDataStreamSubscriptionResponse
	err = ex.SendWebsocketAPIRequest(t.Context(), spotDefaultRate, "null", nil, &result)
	assert.ErrorIs(t, err, common.ErrNoResponse, "SendWebsocketAPIRequest should error on a null result")
	require.NoError(t, ex.SendWebsocketAPIRequest(t.Context(), spotDefaultRate, "result", nil, nil), "SendWebsocketAPIRequest must not error when the result is not wanted")
	require.NoError(t, ex.SendWebsocketAPIRequest(t.Context(), spotDefaultRate, "result", nil, &result), "SendWebsocketAPIRequest must not error")
	assert.Equal(t, WebsocketUserDataStreamSubscriptionResponse{SubscriptionID: 4}, result, "SendWebsocketAPIRequest should decode the result")
}

func TestSendSignedWebsocketAPIRequest(t *testing.T) {
	t.Parallel()
	ex := newWsAPITestExchange(t, true)
	var resp []WebsocketRateLimitResponse
	require.NoError(t, ex.SendSignedWebsocketAPIRequest(t.Context(), currentOrderCountUsageRate, "account.rateLimits.orders", nil, &resp), "SendSignedWebsocketAPIRequest must sign a request without parameters")
	assert.NotEmpty(t, resp, "SendSignedWebsocketAPIRequest should decode the result")
}

func TestSendWebsocketAPIRequestOn(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	t.Run("fails a null response", func(t *testing.T) {
		t.Parallel()
		err := ex.sendWebsocketAPIRequestOn(t.Context(), nullResponseConnection{}, spotDefaultRate, &WebsocketAPIRequest{ID: "1", Method: "session.status"}, nil)
		assert.ErrorIs(t, err, errWebsocketAPIRequestFailed, "sendWebsocketAPIRequestOn should fail a null response")
		assert.ErrorIs(t, err, common.ErrNoResponse, "sendWebsocketAPIRequestOn should report a null response as no response")
		assert.EqualError(t, err, "websocket API request failed: session.status: "+common.ErrNoResponse.Error(), "sendWebsocketAPIRequestOn should name the method of a null response")
	})

	for _, tc := range []struct {
		name, reply string
		// err is the whole text of the error expected, for a reply other than a result, and errs what it wraps
		err  string
		errs []error
	}{
		{name: "result", reply: `{"id":"7","status":200,"result":{"mins":5,"price":"123456789.12345678","closeTime":1791285061000},"rateLimits":[]}`},
		{
			"error", `{"id":"7","status":400,"error":{"code":-1121,"msg":"Invalid symbol."}}`,
			"websocket API request failed: avgPrice status 400: " + (&APIError{Code: -1121, Message: "Invalid symbol."}).Error(),
			[]error{errWebsocketAPIRequestFailed, errAPIResponse, currency.ErrPairNotFound},
		},
		{
			"error with data", `{"id":"7","status":418,"error":{"code":-1003,"msg":"IP banned.","data":{"serverTime":1659142907531,"retryAfter":1659146400000}}}`,
			"websocket API request failed: avgPrice status 418: " + (&APIError{Code: -1003, Message: "IP banned.", Data: json.RawMessage(`{"serverTime":1659142907531,"retryAfter":1659146400000}`)}).Error(),
			[]error{errWebsocketAPIRequestFailed, errAPIResponse},
		},
		{
			"error beside a result", `{"id":"7","status":200,"result":{"mins":5,"price":"1","closeTime":1791285061000},"error":{"code":-1002,"msg":"Unauthorized."}}`,
			"websocket API request failed: avgPrice status 200: " + (&APIError{Code: -1002, Message: "Unauthorized."}).Error(),
			[]error{errWebsocketAPIRequestFailed, errAPIResponse, request.ErrAuthRequestFailed},
		},
		{"failed status without an error", `{"id":"7","status":429,"result":{"mins":5,"price":"1","closeTime":1791285061000}}`, "websocket API request failed: avgPrice status 429", []error{errWebsocketAPIRequestFailed}},
		{"no status", `{"id":"7","result":{"mins":5,"price":"1","closeTime":1791285061000}}`, "websocket API request failed: avgPrice status 0", []error{errWebsocketAPIRequestFailed}},
		{"no result", `{"id":"7","status":200}`, common.ErrNoResponse.Error(), []error{common.ErrNoResponse}},
		{"null result", `{"id":"7","status":200,"result":null}`, common.ErrNoResponse.Error(), []error{common.ErrNoResponse}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			req := &WebsocketAPIRequest{ID: "7", Method: "avgPrice", Params: map[string]any{"symbol": "BTCUSDT"}}
			var sent int
			conn := &answeredConnection{answer: func(gotCtx context.Context, epl request.EndpointLimit, signature, payload any) ([]byte, error) {
				sent++
				assert.Equal(t, ctx, gotCtx, "sendWebsocketAPIRequestOn should send the request with its caller's context")
				assert.Equal(t, getCurrentAveragePriceRate, epl, "sendWebsocketAPIRequestOn should send the request on the endpoint limit given")
				assert.Equal(t, "7", signature, "sendWebsocketAPIRequestOn should match the response by the request's ID")
				assert.Same(t, req, payload, "sendWebsocketAPIRequestOn should send the request given")
				return []byte(tc.reply), nil
			}}
			result := &WebsocketAveragePriceResponse{IntervalInMinutes: 1}
			err := ex.sendWebsocketAPIRequestOn(ctx, conn, getCurrentAveragePriceRate, req, &result)
			assert.Equal(t, 1, sent, "sendWebsocketAPIRequestOn should send the request once")
			if tc.err == "" {
				require.NoError(t, err, "sendWebsocketAPIRequestOn must not error")
				assert.Equal(t, &WebsocketAveragePriceResponse{IntervalInMinutes: 5, Price: 123456789.12345678, CloseTime: types.Time(time.UnixMilli(1791285061000))}, result, "sendWebsocketAPIRequestOn should decode the whole result")
				return
			}
			require.EqualError(t, err, tc.err, "sendWebsocketAPIRequestOn must return the expected error")
			for _, exp := range tc.errs {
				assert.ErrorIs(t, err, exp, "sendWebsocketAPIRequestOn should wrap the expected errors")
			}
			assert.Equal(t, &WebsocketAveragePriceResponse{IntervalInMinutes: 1}, result, "sendWebsocketAPIRequestOn should leave the result alone on an error")
		})
	}

	for _, tc := range []struct {
		name, reply string
		// err is the error of decoding what cannot be
		err error
	}{
		{"undecodable response", `{"id":"7","status":200`, json.Unmarshal([]byte(`{"id":"7","status":200`), new(*WebsocketAPIResponse))},
		{"undecodable result", `{"id":"7","status":200,"result":"none"}`, json.Unmarshal([]byte(`"none"`), new(*WebsocketAveragePriceResponse))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			conn := &answeredConnection{answer: func(context.Context, request.EndpointLimit, any, any) ([]byte, error) { return []byte(tc.reply), nil }}
			result := &WebsocketAveragePriceResponse{IntervalInMinutes: 1}
			err := ex.sendWebsocketAPIRequestOn(t.Context(), conn, getCurrentAveragePriceRate, &WebsocketAPIRequest{ID: "7", Method: "avgPrice"}, &result)
			require.Error(t, err, "sendWebsocketAPIRequestOn must return the decoding error")
			assert.Equal(t, tc.err, err, "sendWebsocketAPIRequestOn should return the decoding error as it is")
			assert.Equal(t, &WebsocketAveragePriceResponse{IntervalInMinutes: 1}, result, "sendWebsocketAPIRequestOn should leave the result alone on an error")
		})
	}

	for _, tc := range []struct {
		name, reply string
		err         error
	}{
		{"unwanted result", `{"id":"7","status":200,"result":{}}`, nil},
		{"unwanted null result", `{"id":"7","status":200,"result":null}`, nil},
		{"error without a result wanted", `{"id":"7","status":400,"error":{"code":-1121,"msg":"Invalid symbol."}}`, currency.ErrPairNotFound},
		{"failed status without a result wanted", `{"id":"7","status":503}`, errWebsocketAPIRequestFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			conn := &answeredConnection{answer: func(context.Context, request.EndpointLimit, any, any) ([]byte, error) { return []byte(tc.reply), nil }}
			err := ex.sendWebsocketAPIRequestOn(t.Context(), conn, spotDefaultRate, &WebsocketAPIRequest{ID: "7", Method: "order.test"}, nil)
			assert.ErrorIs(t, err, tc.err, "sendWebsocketAPIRequestOn should return only a failed request's error when no result is wanted")
		})
	}

	t.Run("no response", func(t *testing.T) {
		t.Parallel()
		result := &WebsocketAveragePriceResponse{IntervalInMinutes: 1}
		err := ex.sendWebsocketAPIRequestOn(t.Context(), failingSendConnection{}, getCurrentAveragePriceRate, &WebsocketAPIRequest{ID: "7", Method: "avgPrice"}, &result)
		require.ErrorIs(t, err, websocket.ErrSignatureTimeout, "sendWebsocketAPIRequestOn must return the connection's error")
		assert.Equal(t, &WebsocketAveragePriceResponse{IntervalInMinutes: 1}, result, "sendWebsocketAPIRequestOn should leave the result alone on an error")
	})

	t.Run("request cancelled before it is sent", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		conn := &answeredConnection{answer: func(context.Context, request.EndpointLimit, any, any) ([]byte, error) {
			assert.Fail(t, "a cancelled request should not be sent")
			return nil, websocket.ErrSignatureTimeout
		}}
		err := ex.sendWebsocketAPIRequestOn(ctx, conn, spotOrderRate, &WebsocketAPIRequest{ID: "7", Method: "order.place"}, nil)
		assert.ErrorIs(t, err, context.Canceled, "sendWebsocketAPIRequestOn should return the cancellation")
	})

	t.Run("average price on a connection", func(t *testing.T) {
		t.Parallel()
		ex := newWsAPITestExchange(t, false)
		var result *WebsocketAveragePriceResponse
		req := &WebsocketAPIRequest{ID: ex.MessageID(), Method: "avgPrice", Params: map[string]any{"symbol": "BTCUSDT"}}
		require.NoError(t, ex.sendWebsocketAPIRequestOn(t.Context(), ex.wsAPI.get(), getCurrentAveragePriceRate, req, &result), "sendWebsocketAPIRequestOn must not error")
		if mockTests {
			assert.Equal(t, &WebsocketAveragePriceResponse{IntervalInMinutes: 5, Price: 86109.15045074, CloseTime: types.Time(time.UnixMilli(1791285061000))}, result, "sendWebsocketAPIRequestOn should decode the average price")
		} else {
			assert.Positive(t, result.Price.Float64(), "sendWebsocketAPIRequestOn should decode the average price")
		}
	})
}

func TestGetWebsocketAveragePrice(t *testing.T) {
	t.Parallel()
	_, err := e.GetWebsocketAveragePrice(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetWebsocketAveragePrice must reject an empty pair")

	ex := newWsAPITestExchange(t, false)
	got, err := ex.GetWebsocketAveragePrice(t.Context(), currency.NewBTCUSDT())
	require.NoError(t, err, "GetWebsocketAveragePrice must not error")
	if mockTests {
		exp := &WebsocketAveragePriceResponse{
			IntervalInMinutes: 5,
			Price:             86109.15045074,
			CloseTime:         types.Time(time.Unix(1791285061, 0)),
		}
		assert.Equal(t, exp, got, "GetWebsocketAveragePrice should return the average price")
	} else {
		assert.Positive(t, got.Price.Float64(), "GetWebsocketAveragePrice should return a price")
	}
	_, err = ex.GetWebsocketAveragePrice(t.Context(), currency.NewPair(currency.BTC, currency.NewCode("XYZ")))
	assert.ErrorIs(t, err, errWebsocketAPIRequestFailed, "GetWebsocketAveragePrice should return the API's error for an unknown symbol")
}

func TestGetWebsocketOrderbook(t *testing.T) {
	t.Parallel()
	_, err := e.GetWebsocketOrderbook(t.Context(), currency.EMPTYPAIR, 0, "")
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetWebsocketOrderbook must reject an empty pair")

	ex := newWsAPITestExchange(t, false)
	got, err := ex.GetWebsocketOrderbook(t.Context(), currency.NewBTCUSDT(), 5, "TRADING")
	require.NoError(t, err, "GetWebsocketOrderbook must not error")
	if mockTests {
		assert.Equal(t, wsAPIFixtureResult[*OrderBookResponse](t, "depth", 0), got, "GetWebsocketOrderbook should return the order book")
	} else {
		assert.NotEmpty(t, got, "GetWebsocketOrderbook should return an order book")
	}
}

func TestGetWebsocketCandlestick(t *testing.T) {
	t.Parallel()
	start, end := wsAPITimeRange()
	_, err := e.GetWebsocketCandlestick(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetWebsocketCandlestick must reject a nil request")
	_, err = e.GetWebsocketCandlestick(t.Context(), &WebsocketKlinesRequest{Interval: kline.OneMin})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetWebsocketCandlestick must reject an empty pair")
	_, err = e.GetWebsocketCandlestick(t.Context(), &WebsocketKlinesRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.TenMin})
	require.ErrorIs(t, err, kline.ErrUnsupportedInterval, "GetWebsocketCandlestick must reject an unsupported interval")
	_, err = e.GetWebsocketCandlestick(t.Context(), &WebsocketKlinesRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.OneMin, StartTime: end, EndTime: start})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetWebsocketCandlestick must reject a start time after the end time")

	ex := newWsAPITestExchange(t, false)
	got, err := ex.GetWebsocketCandlestick(t.Context(), &WebsocketKlinesRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.OneMin, StartTime: start, EndTime: end, TimeZone: "8", Limit: 2})
	require.NoError(t, err, "GetWebsocketCandlestick must not error")
	if mockTests {
		assert.Equal(t, wsAPIFixtureResult[[]CandleStickResponse](t, "klines", 0), got, "GetWebsocketCandlestick should return the klines")
	} else {
		assert.Len(t, got, 2, "GetWebsocketCandlestick should return the requested number of klines")
	}
}

func TestGetWebsocketRollingWindowPriceChanges(t *testing.T) {
	t.Parallel()
	_, err := e.GetWebsocketRollingWindowPriceChanges(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetWebsocketRollingWindowPriceChanges must reject a nil request")
	_, err = e.GetWebsocketRollingWindowPriceChanges(t.Context(), &WebsocketRollingWindowTickerRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairsEmpty, "GetWebsocketRollingWindowPriceChanges must require symbols")
	_, err = e.GetWebsocketRollingWindowPriceChanges(t.Context(), &WebsocketRollingWindowTickerRequest{Symbols: currency.Pairs{currency.EMPTYPAIR}})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetWebsocketRollingWindowPriceChanges must reject an empty pair")
	_, err = e.GetWebsocketRollingWindowPriceChanges(t.Context(), &WebsocketRollingWindowTickerRequest{Symbols: currency.Pairs{currency.NewBTCUSDT()}, WindowSize: 90 * time.Minute})
	require.ErrorIs(t, err, errInvalidWindowSize, "GetWebsocketRollingWindowPriceChanges must reject an unsupported window size")

	ex := newWsAPITestExchange(t, false)
	got, err := ex.GetWebsocketRollingWindowPriceChanges(t.Context(), &WebsocketRollingWindowTickerRequest{Symbols: currency.Pairs{currency.NewBTCUSDT()}, WindowSize: 2 * time.Hour, Type: "FULL", SymbolStatus: "TRADING"})
	require.NoError(t, err, "GetWebsocketRollingWindowPriceChanges must not error for a symbol")
	if mockTests {
		assert.Equal(t, []PriceChangeStatsResponse{wsAPIFixtureResult[PriceChangeStatsResponse](t, "ticker", 0)}, got, "GetWebsocketRollingWindowPriceChanges should return the symbol's statistics")
	} else {
		assert.Len(t, got, 1, "GetWebsocketRollingWindowPriceChanges should return the symbol's statistics")
	}
	got, err = ex.GetWebsocketRollingWindowPriceChanges(t.Context(), &WebsocketRollingWindowTickerRequest{Symbols: currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)}, WindowSize: 7 * 24 * time.Hour, Type: "MINI"})
	require.NoError(t, err, "GetWebsocketRollingWindowPriceChanges must not error for several symbols")
	if mockTests {
		assert.Equal(t, wsAPIFixtureResult[[]PriceChangeStatsResponse](t, "ticker", 1), got, "GetWebsocketRollingWindowPriceChanges should return the symbols' statistics")
	} else {
		assert.Len(t, got, 2, "GetWebsocketRollingWindowPriceChanges should return the symbols' statistics")
	}
}

func TestWindowSizeToString(t *testing.T) {
	t.Parallel()
	for windowSize, exp := range map[time.Duration]string{
		time.Minute:        "1m",
		20 * time.Minute:   "20m",
		59 * time.Minute:   "59m",
		time.Hour:          "1h",
		23 * time.Hour:     "23h",
		24 * time.Hour:     "1d",
		7 * 24 * time.Hour: "7d",
	} {
		t.Run(windowSize.String(), func(t *testing.T) {
			t.Parallel()
			got, err := windowSizeToString(windowSize)
			require.NoErrorf(t, err, "windowSizeToString must not error for %s", windowSize)
			assert.Equalf(t, exp, got, "windowSizeToString should format %s", windowSize)
		})
	}
	for _, windowSize := range []time.Duration{-time.Minute, 0, 30 * time.Second, 90 * time.Second, 90 * time.Minute, 25 * time.Hour, 8 * 24 * time.Hour} {
		t.Run(windowSize.String(), func(t *testing.T) {
			t.Parallel()
			_, err := windowSizeToString(windowSize)
			assert.ErrorIsf(t, err, errInvalidWindowSize, "windowSizeToString should reject %s", windowSize)
		})
	}
}

func TestGetWebsocket24HourPriceChanges(t *testing.T) {
	t.Parallel()
	_, err := e.GetWebsocket24HourPriceChanges(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetWebsocket24HourPriceChanges must reject a nil request")
	_, err = e.GetWebsocket24HourPriceChanges(t.Context(), &WebsocketTickerRequest{Symbols: currency.Pairs{currency.EMPTYPAIR}})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetWebsocket24HourPriceChanges must reject an empty pair")

	ex := newWsAPITestExchange(t, false)
	got, err := ex.GetWebsocket24HourPriceChanges(t.Context(), &WebsocketTickerRequest{Symbols: currency.Pairs{currency.NewBTCUSDT()}})
	require.NoError(t, err, "GetWebsocket24HourPriceChanges must not error for a symbol")
	if mockTests {
		assert.Equal(t, []PriceChangeStatsResponse{wsAPIFixtureResult[PriceChangeStatsResponse](t, "ticker.24hr", 0)}, got, "GetWebsocket24HourPriceChanges should return the symbol's statistics")
	} else {
		assert.Len(t, got, 1, "GetWebsocket24HourPriceChanges should return the symbol's statistics")
	}
	got, err = ex.GetWebsocket24HourPriceChanges(t.Context(), &WebsocketTickerRequest{Symbols: currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)}, Type: "MINI", SymbolStatus: "TRADING"})
	require.NoError(t, err, "GetWebsocket24HourPriceChanges must not error for several symbols")
	if mockTests {
		assert.Equal(t, wsAPIFixtureResult[[]PriceChangeStatsResponse](t, "ticker.24hr", 1), got, "GetWebsocket24HourPriceChanges should return the symbols' statistics")
	} else {
		assert.Len(t, got, 2, "GetWebsocket24HourPriceChanges should return the symbols' statistics")
	}
	if mockTests {
		// Every symbol's statistics weigh 80, too much for live tests
		got, err = ex.GetWebsocket24HourPriceChanges(t.Context(), &WebsocketTickerRequest{})
		require.NoError(t, err, "GetWebsocket24HourPriceChanges must not error for every symbol")
		assert.Equal(t, wsAPIFixtureResult[[]PriceChangeStatsResponse](t, "ticker.24hr", 2), got, "GetWebsocket24HourPriceChanges should return every symbol's statistics")
	}
}

func TestGetWebsocketSymbolOrderbookTicker(t *testing.T) {
	t.Parallel()
	_, err := e.GetWebsocketSymbolOrderbookTicker(t.Context(), currency.Pairs{currency.EMPTYPAIR}, "")
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetWebsocketSymbolOrderbookTicker must reject an empty pair")

	ex := newWsAPITestExchange(t, false)
	got, err := ex.GetWebsocketSymbolOrderbookTicker(t.Context(), currency.Pairs{currency.NewBTCUSDT()}, "TRADING")
	require.NoError(t, err, "GetWebsocketSymbolOrderbookTicker must not error for a symbol")
	if mockTests {
		exp := []WebsocketBookTickerResponse{
			{
				Symbol:      "BTCUSDT",
				BidPrice:    86102,
				BidQuantity: 11.56871,
				AskPrice:    86102.01,
				AskQuantity: 0.08287,
			},
		}
		assert.Equal(t, exp, got, "GetWebsocketSymbolOrderbookTicker should return the symbol's best bid and ask")
	} else {
		assert.Len(t, got, 1, "GetWebsocketSymbolOrderbookTicker should return the symbol's best bid and ask")
	}
	got, err = ex.GetWebsocketSymbolOrderbookTicker(t.Context(), currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)}, "")
	require.NoError(t, err, "GetWebsocketSymbolOrderbookTicker must not error for several symbols")
	if mockTests {
		exp := []WebsocketBookTickerResponse{
			{
				Symbol:      "BTCUSDT",
				BidPrice:    86102,
				BidQuantity: 11.56824,
				AskPrice:    86102.01,
				AskQuantity: 0.06961,
			},
			{
				Symbol:      "ETHUSDT",
				BidPrice:    2711.38,
				BidQuantity: 55.022,
				AskPrice:    2711.39,
				AskQuantity: 6.6252,
			},
		}
		assert.Equal(t, exp, got, "GetWebsocketSymbolOrderbookTicker should return the symbols' best bids and asks")
	} else {
		assert.Len(t, got, 2, "GetWebsocketSymbolOrderbookTicker should return the symbols' best bids and asks")
	}
}

func TestGetWebsocketSymbolPriceTicker(t *testing.T) {
	t.Parallel()
	_, err := e.GetWebsocketSymbolPriceTicker(t.Context(), currency.Pairs{currency.EMPTYPAIR}, "")
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetWebsocketSymbolPriceTicker must reject an empty pair")

	ex := newWsAPITestExchange(t, false)
	got, err := ex.GetWebsocketSymbolPriceTicker(t.Context(), currency.Pairs{currency.NewBTCUSDT()}, "TRADING")
	require.NoError(t, err, "GetWebsocketSymbolPriceTicker must not error for a symbol")
	if mockTests {
		exp := []WebsocketPriceTickerResponse{
			{
				Symbol: "BTCUSDT",
				Price:  86100.06,
			},
		}
		assert.Equal(t, exp, got, "GetWebsocketSymbolPriceTicker should return the symbol's price")
	} else {
		assert.Len(t, got, 1, "GetWebsocketSymbolPriceTicker should return the symbol's price")
	}
	got, err = ex.GetWebsocketSymbolPriceTicker(t.Context(), currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)}, "")
	require.NoError(t, err, "GetWebsocketSymbolPriceTicker must not error for several symbols")
	if mockTests {
		exp := []WebsocketPriceTickerResponse{
			{
				Symbol: "BTCUSDT",
				Price:  86102,
			},
			{
				Symbol: "ETHUSDT",
				Price:  2711.38,
			},
		}
		assert.Equal(t, exp, got, "GetWebsocketSymbolPriceTicker should return the symbols' prices")
	} else {
		assert.Len(t, got, 2, "GetWebsocketSymbolPriceTicker should return the symbols' prices")
	}
}

func TestGetWebsocketTradingDayTickers(t *testing.T) {
	t.Parallel()
	_, err := e.GetWebsocketTradingDayTickers(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetWebsocketTradingDayTickers must reject a nil request")
	_, err = e.GetWebsocketTradingDayTickers(t.Context(), &WebsocketTradingDayTickerRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairsEmpty, "GetWebsocketTradingDayTickers must require symbols")
	_, err = e.GetWebsocketTradingDayTickers(t.Context(), &WebsocketTradingDayTickerRequest{Symbols: currency.Pairs{currency.EMPTYPAIR}})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetWebsocketTradingDayTickers must reject an empty pair")

	ex := newWsAPITestExchange(t, false)
	got, err := ex.GetWebsocketTradingDayTickers(t.Context(), &WebsocketTradingDayTickerRequest{Symbols: currency.Pairs{currency.NewBTCUSDT()}, TimeZone: "8", Type: "FULL", SymbolStatus: "TRADING"})
	require.NoError(t, err, "GetWebsocketTradingDayTickers must not error for a symbol")
	if mockTests {
		assert.Equal(t, []PriceChangeStatsResponse{wsAPIFixtureResult[PriceChangeStatsResponse](t, "ticker.tradingDay", 0)}, got, "GetWebsocketTradingDayTickers should return the symbol's statistics")
	} else {
		assert.Len(t, got, 1, "GetWebsocketTradingDayTickers should return the symbol's statistics")
	}
	got, err = ex.GetWebsocketTradingDayTickers(t.Context(), &WebsocketTradingDayTickerRequest{Symbols: currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)}})
	require.NoError(t, err, "GetWebsocketTradingDayTickers must not error for several symbols")
	if mockTests {
		assert.Equal(t, wsAPIFixtureResult[[]PriceChangeStatsResponse](t, "ticker.tradingDay", 1), got, "GetWebsocketTradingDayTickers should return the symbols' statistics")
	} else {
		assert.Len(t, got, 2, "GetWebsocketTradingDayTickers should return the symbols' statistics")
	}
}

func TestSetSymbols(t *testing.T) {
	t.Parallel()
	ethUSDT := currency.NewPairWithDelimiter("eth", "usdt", currency.DashDelimiter)
	for _, tc := range []struct {
		name  string
		ex    *Exchange
		pairs currency.Pairs
		exp   websocketParams
		err   error
	}{
		{"no pairs", e, nil, websocketParams{"limit": uint64(5)}, nil},
		{"one pair", e, currency.Pairs{currency.NewBTCUSDT()}, websocketParams{"limit": uint64(5), "symbol": "BTCUSDT"}, nil},
		{"one lower-case pair with a delimiter", e, currency.Pairs{ethUSDT}, websocketParams{"limit": uint64(5), "symbol": "ETHUSDT"}, nil},
		{"two pairs", e, currency.Pairs{ethUSDT, currency.NewBTCUSDT()}, websocketParams{"limit": uint64(5), "symbols": []string{"ETHUSDT", "BTCUSDT"}}, nil},
		{"three pairs", e, currency.Pairs{ethUSDT, currency.NewPair(currency.XRP, currency.USDT), currency.NewBTCUSDT()}, websocketParams{"limit": uint64(5), "symbols": []string{"ETHUSDT", "XRPUSDT", "BTCUSDT"}}, nil},
		{"pairs on an exchange with only a spot pair format", newSingleAssetExchange(t, asset.Spot), currency.Pairs{ethUSDT, currency.NewBTCUSDT()}, websocketParams{"limit": uint64(5), "symbols": []string{"ETHUSDT", "BTCUSDT"}}, nil},
		{"empty pair", e, currency.Pairs{currency.EMPTYPAIR}, websocketParams{"limit": uint64(5)}, currency.ErrCurrencyPairEmpty},
		{"empty pair after a pair", e, currency.Pairs{currency.NewBTCUSDT(), currency.EMPTYPAIR}, websocketParams{"limit": uint64(5)}, currency.ErrCurrencyPairEmpty},
		{"exchange without a spot pair format", newSingleAssetExchange(t, asset.Margin), currency.Pairs{currency.NewBTCUSDT()}, websocketParams{"limit": uint64(5)}, currency.ErrAssetNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params := websocketParams{"limit": uint64(5)}
			require.ErrorIs(t, tc.ex.setSymbols(params, tc.pairs), tc.err, "setSymbols must return the expected error")
			assert.Equal(t, tc.exp, params, "setSymbols should set symbol for one pair and symbols for several in their order, and nothing for none or on an error")
		})
	}
}

func TestSetSymbol(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ex   *Exchange
		pair currency.Pair
		exp  websocketParams
		err  error
	}{
		{"pair", e, currency.NewBTCUSDT(), websocketParams{"limit": uint64(5), "symbol": "BTCUSDT"}, nil},
		{"lower-case pair with a delimiter", e, currency.NewPairWithDelimiter("eth", "usdt", currency.DashDelimiter), websocketParams{"limit": uint64(5), "symbol": "ETHUSDT"}, nil},
		{"pair on an exchange with only a spot pair format", newSingleAssetExchange(t, asset.Spot), currency.NewBTCUSDT(), websocketParams{"limit": uint64(5), "symbol": "BTCUSDT"}, nil},
		{"empty pair", e, currency.EMPTYPAIR, websocketParams{"limit": uint64(5)}, currency.ErrCurrencyPairEmpty},
		{"exchange without a spot pair format", newSingleAssetExchange(t, asset.Margin), currency.NewBTCUSDT(), websocketParams{"limit": uint64(5)}, currency.ErrAssetNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params := websocketParams{"limit": uint64(5)}
			require.ErrorIs(t, tc.ex.setSymbol(params, tc.pair), tc.err, "setSymbol must return the expected error")
			assert.Equal(t, tc.exp, params, "setSymbol should set the pair's symbol, and nothing on an error")
		})
	}
}

func TestGetWebsocketAggregatedTrades(t *testing.T) {
	t.Parallel()
	start, end := wsAPITimeRange()
	_, err := e.GetWebsocketAggregatedTrades(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetWebsocketAggregatedTrades must reject a nil request")
	_, err = e.GetWebsocketAggregatedTrades(t.Context(), &WebsocketAggregatedTradesRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetWebsocketAggregatedTrades must reject an empty pair")
	_, err = e.GetWebsocketAggregatedTrades(t.Context(), &WebsocketAggregatedTradesRequest{Symbol: currency.NewBTCUSDT(), StartTime: end, EndTime: start})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetWebsocketAggregatedTrades must reject a start time after the end time")

	ex := newWsAPITestExchange(t, false)
	got, err := ex.GetWebsocketAggregatedTrades(t.Context(), &WebsocketAggregatedTradesRequest{Symbol: currency.NewBTCUSDT(), FromID: 4081866525, Limit: 2})
	require.NoError(t, err, "GetWebsocketAggregatedTrades must not error from a trade ID")
	if mockTests {
		assert.Equal(t, wsAPIFixtureResult[[]AggregatedTradeResponse](t, "trades.aggregate", 0), got, "GetWebsocketAggregatedTrades should return the trades from the ID")
	} else {
		assert.Len(t, got, 2, "GetWebsocketAggregatedTrades should return the requested number of trades")
	}
	got, err = ex.GetWebsocketAggregatedTrades(t.Context(), &WebsocketAggregatedTradesRequest{Symbol: currency.NewBTCUSDT(), StartTime: start, EndTime: end, Limit: 1000})
	require.NoError(t, err, "GetWebsocketAggregatedTrades must not error for a time range")
	if mockTests {
		assert.Equal(t, wsAPIFixtureResult[[]AggregatedTradeResponse](t, "trades.aggregate", 1), got, "GetWebsocketAggregatedTrades should return the trades in the time range")
	} else {
		assert.NotEmpty(t, got, "GetWebsocketAggregatedTrades should return the trades in the time range")
	}
}

func TestGetWebsocketMostRecentTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetWebsocketMostRecentTrades(t.Context(), currency.EMPTYPAIR, 0)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetWebsocketMostRecentTrades must reject an empty pair")

	ex := newWsAPITestExchange(t, false)
	got, err := ex.GetWebsocketMostRecentTrades(t.Context(), currency.NewBTCUSDT(), 2)
	require.NoError(t, err, "GetWebsocketMostRecentTrades must not error")
	if mockTests {
		assert.Equal(t, wsAPIFixtureResult[[]RecentTradeResponse](t, "trades.recent", 0), got, "GetWebsocketMostRecentTrades should return the trades")
	} else {
		assert.Len(t, got, 2, "GetWebsocketMostRecentTrades should return the requested number of trades")
	}
}

func TestGetWebsocketOptimisedCandlestick(t *testing.T) {
	t.Parallel()
	_, err := e.GetWebsocketOptimisedCandlestick(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetWebsocketOptimisedCandlestick must reject a nil request")

	ex := newWsAPITestExchange(t, false)
	got, err := ex.GetWebsocketOptimisedCandlestick(t.Context(), &WebsocketKlinesRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.OneDay, Limit: 2})
	require.NoError(t, err, "GetWebsocketOptimisedCandlestick must not error")
	if mockTests {
		assert.Equal(t, wsAPIFixtureResult[[]CandleStickResponse](t, "uiKlines", 0), got, "GetWebsocketOptimisedCandlestick should return the klines")
	} else {
		assert.Len(t, got, 2, "GetWebsocketOptimisedCandlestick should return the requested number of klines")
	}
}

func TestGetWebsocketKlines(t *testing.T) {
	t.Parallel()
	start, end := time.UnixMilli(1744103854944), time.UnixMilli(1744190254944)
	ex := newTestExchange(t)
	useMockWebsocket(t, ex, ex.spotWebsocketAPIConnectionSetup(ex.Config), wsAPIMock)
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	ctx := t.Context()
	var requests []*WebsocketAPIRequest
	var reply string
	ex.wsAPI.set(&answeredConnection{answer: func(gotCtx context.Context, epl request.EndpointLimit, _, payload any) ([]byte, error) {
		assert.Equal(t, ctx, gotCtx, "getWebsocketKlines should send its request with its caller's context")
		assert.Equal(t, getKlineRate, epl, "getWebsocketKlines should request klines on their rate limit")
		req, ok := payload.(*WebsocketAPIRequest)
		if assert.True(t, ok, "getWebsocketKlines should send a WebSocket API request") {
			requests = append(requests, req)
		}
		if reply == "" {
			return nil, websocket.ErrSignatureTimeout
		}
		return []byte(reply), nil
	}}, time.Minute)

	// The cases share ex in order, so each also checks that a request keeps nothing from the last
	for _, tc := range []struct {
		name, method string
		arg          *WebsocketKlinesRequest
		params       map[string]any
		result       string
		exp          []CandleStickResponse
	}{
		{
			"every parameter", "klines",
			&WebsocketKlinesRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.OneHour, StartTime: start, EndTime: end, TimeZone: "-1:00", Limit: 1000},
			map[string]any{"symbol": "BTCUSDT", "interval": "1h", "startTime": int64(1744103854944), "endTime": int64(1744190254944), "timeZone": "-1:00", "limit": uint64(1000)},
			`[[1744106400000,"78966.30000000","79061.60000000","78964.10000000","79014.40000000","2290.53800000",1744109999999,"180985487.37720000",2283,"1171.64000000","92576431.61600000","0"],` +
				`[1744110000000,"0.01083900","0.01084200","0.01083700","0.01084100","123456789.12345678",1744113599999,"1338395.05088914",1,"3.5","0.03794350","0"]]`,
			[]CandleStickResponse{
				{
					OpenTime: types.Time(time.UnixMilli(1744106400000)), OpenPrice: 78966.3, HighPrice: 79061.6, LowPrice: 78964.1, ClosePrice: 79014.4, Volume: 2290.538,
					CloseTime: types.Time(time.UnixMilli(1744109999999)), QuoteAssetVolume: 180985487.3772, NumberOfTrades: 2283, TakerBuyBaseAssetVolume: 1171.64, TakerBuyQuoteAssetVolume: 92576431.616,
				},
				{
					OpenTime: types.Time(time.UnixMilli(1744110000000)), OpenPrice: 0.010839, HighPrice: 0.010842, LowPrice: 0.010837, ClosePrice: 0.010841, Volume: 123456789.12345678,
					CloseTime: types.Time(time.UnixMilli(1744113599999)), QuoteAssetVolume: 1338395.05088914, NumberOfTrades: 1, TakerBuyBaseAssetVolume: 3.5, TakerBuyQuoteAssetVolume: 0.0379435,
				},
			},
		},
		{
			"required parameters alone", "uiKlines",
			&WebsocketKlinesRequest{Symbol: currency.NewPairWithDelimiter("eth", "usdt", currency.DashDelimiter), Interval: kline.OneMonth},
			map[string]any{"symbol": "ETHUSDT", "interval": "1M"},
			`[]`,
			[]CandleStickResponse{},
		},
		{
			"start time alone", "klines",
			&WebsocketKlinesRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.OneMin, StartTime: start},
			map[string]any{"symbol": "BTCUSDT", "interval": "1m", "startTime": int64(1744103854944)},
			`[]`,
			[]CandleStickResponse{},
		},
		{
			"end time alone", "klines",
			&WebsocketKlinesRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.OneMin, EndTime: end},
			map[string]any{"symbol": "BTCUSDT", "interval": "1m", "endTime": int64(1744190254944)},
			`[]`,
			[]CandleStickResponse{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests, reply = nil, `{"status":200,"result":`+tc.result+`}`
			got, err := ex.getWebsocketKlines(ctx, tc.method, tc.arg)
			require.NoError(t, err, "getWebsocketKlines must not error")
			require.Len(t, requests, 1, "getWebsocketKlines must send one request")
			assert.Equal(t, tc.method, requests[0].Method, "getWebsocketKlines should request the method given")
			assert.Equal(t, tc.params, requests[0].Params, "getWebsocketKlines should send the parameters set alone, unsigned")
			assert.Equal(t, tc.exp, got, "getWebsocketKlines should return every kline in its order")
		})
	}

	for _, tc := range []struct {
		name string
		arg  *WebsocketKlinesRequest
		err  error
	}{
		{"nil request", nil, common.ErrNilPointer},
		{"empty pair", &WebsocketKlinesRequest{Interval: kline.OneMin}, currency.ErrCurrencyPairEmpty},
		{"unsupported interval", &WebsocketKlinesRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.TenMin}, kline.ErrUnsupportedInterval},
		{"start time after the end time", &WebsocketKlinesRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.OneMin, StartTime: end, EndTime: start}, common.ErrStartAfterEnd},
		{"start time equal to the end time", &WebsocketKlinesRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.OneMin, StartTime: start, EndTime: start}, common.ErrStartEqualsEnd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests = nil
			got, err := ex.getWebsocketKlines(ctx, "klines", tc.arg)
			require.ErrorIs(t, err, tc.err, "getWebsocketKlines must return the expected error")
			assert.Nil(t, got, "getWebsocketKlines should return no klines with an error")
			assert.Empty(t, requests, "getWebsocketKlines should not send a request it refuses")
		})
	}

	arg := &WebsocketKlinesRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.OneMin}
	for _, tc := range []struct {
		name, reply string
		err         error
	}{
		{"error reply", `{"status":400,"error":{"code":-1121,"msg":"Invalid symbol."}}`, currency.ErrPairNotFound},
		{"null result", `{"status":200,"result":null}`, common.ErrNoResponse},
		{"no response", "", websocket.ErrSignatureTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reply = tc.reply
			got, err := ex.getWebsocketKlines(ctx, "klines", arg)
			require.ErrorIs(t, err, tc.err, "getWebsocketKlines must return the request's error")
			assert.Nil(t, got, "getWebsocketKlines should return no klines with an error")
		})
	}

	t.Run("not connected", func(t *testing.T) {
		t.Parallel()
		got, err := e.getWebsocketKlines(t.Context(), "klines", arg)
		require.ErrorIs(t, err, websocket.ErrNotConnected, "getWebsocketKlines must error without a connection")
		assert.Nil(t, got, "getWebsocketKlines should return no klines with an error")
	})

	t.Run("klines on a connection", func(t *testing.T) {
		t.Parallel()
		ex := newWsAPITestExchange(t, false)
		start, end := wsAPITimeRange()
		got, err := ex.getWebsocketKlines(t.Context(), "klines", &WebsocketKlinesRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.OneMin, StartTime: start, EndTime: end, TimeZone: "8", Limit: 2})
		require.NoError(t, err, "getWebsocketKlines must not error")
		if !mockTests {
			assert.Len(t, got, 2, "getWebsocketKlines should return the requested number of klines")
			return
		}
		exp := []CandleStickResponse{
			{
				OpenTime: types.Time(time.UnixMilli(1791284940000)), OpenPrice: 86118.01, HighPrice: 86118.01, LowPrice: 86084.76, ClosePrice: 86098.49, Volume: 14.53391,
				CloseTime: types.Time(time.UnixMilli(1791284999999)), QuoteAssetVolume: 1251305.669455, NumberOfTrades: 2848, TakerBuyBaseAssetVolume: 4.42658, TakerBuyQuoteAssetVolume: 381118.685144,
			},
			{
				OpenTime: types.Time(time.UnixMilli(1791285000000)), OpenPrice: 86098.48, HighPrice: 86098.49, LowPrice: 86070.01, ClosePrice: 86093.17, Volume: 13.57808,
				CloseTime: types.Time(time.UnixMilli(1791285059999)), QuoteAssetVolume: 1168830.8943479, NumberOfTrades: 3152, TakerBuyBaseAssetVolume: 5.04355, TakerBuyQuoteAssetVolume: 434161.5832813,
			},
		}
		assert.Equal(t, exp, got, "getWebsocketKlines should return the klines")
	})
}

func TestWebsocketLogOutOfSession(t *testing.T) {
	t.Parallel()
	ex := newWsAPITestExchange(t, false)
	got, err := ex.WebsocketLogOutOfSession(t.Context())
	require.NoError(t, err, "WebsocketLogOutOfSession must not error")
	if mockTests {
		exp := &WebsocketSessionStatusResponse{
			ConnectedSince: types.Time(time.UnixMilli(1649729873021)),
			ServerTime:     types.Time(time.UnixMilli(1649730611671)),
			UserDataStream: new(false),
		}
		assert.Equal(t, exp, got, "WebsocketLogOutOfSession should return the session's status")
	} else {
		assert.Empty(t, got.APIKey, "WebsocketLogOutOfSession should leave the session without an API key")
	}
}

func TestGetWebsocketSessionStatus(t *testing.T) {
	t.Parallel()
	ex := newWsAPITestExchange(t, false)
	got, err := ex.GetWebsocketSessionStatus(t.Context())
	require.NoError(t, err, "GetWebsocketSessionStatus must not error")
	if mockTests {
		exp := &WebsocketSessionStatusResponse{
			APIKey:           "mock-api-key",
			AuthorisedSince:  types.Time(time.UnixMilli(1649729878532)),
			ConnectedSince:   types.Time(time.UnixMilli(1649729873021)),
			ReturnRateLimits: true,
			ServerTime:       types.Time(time.UnixMilli(1649730611671)),
			UserDataStream:   new(true),
		}
		assert.Equal(t, exp, got, "GetWebsocketSessionStatus should return the session's status")
	} else {
		assert.False(t, got.ConnectedSince.Time().IsZero(), "GetWebsocketSessionStatus should return when the session connected")
	}
}

func TestWebsocketSessionStatusUserDataStream(t *testing.T) {
	t.Parallel()
	for raw, exp := range map[string]*bool{
		`{"userDataStream":true}`:  new(true),
		`{"userDataStream":false}`: new(false),
		`{"userDataStream":null}`:  nil,
		`{}`:                       nil,
	} {
		t.Run(subtestName(raw), func(t *testing.T) {
			t.Parallel()
			var got WebsocketSessionStatusResponse
			require.NoErrorf(t, json.Unmarshal([]byte(raw), &got), "Unmarshal must not error for %s", raw)
			assert.Equalf(t, exp, got.UserDataStream, "UserDataStream should tell %s apart from the other states", raw)
		})
	}
}

func TestWebsocketCancelOpenOrders(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketCancelOpenOrders(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "WebsocketCancelOpenOrders must reject an empty pair")

	ex := newWsAPITestExchange(t, true, canManipulateRealOrders)
	got, err := ex.WebsocketCancelOpenOrders(t.Context(), currency.NewBTCUSDT())
	require.NoError(t, err, "WebsocketCancelOpenOrders must not error")
	if mockTests {
		exp := []WebsocketCancelOrderResponse{
			{
				Symbol:                     "BTCUSDT",
				OriginalClientOrderID:      "4d96324ff9d44481926157",
				OrderID:                    12569099453,
				OrderListID:                -1,
				ClientOrderID:              "91fe37ce9e69c90d6358c0",
				TransactTime:               types.Time(time.UnixMilli(1684804350068)),
				Price:                      23416.1,
				OriginalQuantity:           0.00847,
				ExecutedQuantity:           0.00001,
				OriginalQuoteOrderQuantity: 198.335215,
				CumulativeQuoteQuantity:    0.234161,
				Status:                     "CANCELED",
				TimeInForce:                "GTC",
				Type:                       "STOP_LOSS_LIMIT",
				Side:                       "SELL",
				StopPrice:                  23400,
				TrailingDeltaInBasisPoints: 10,
				TrailingTime:               1684804350001,
				IcebergQuantity:            0.001,
				StrategyID:                 37463720,
				StrategyType:               1000000,
				SelfTradePreventionMode:    "EXPIRE_MAKER",
				PreventedMatchID:           3,
				PreventedQuantity:          1.2,
				UsedSOR:                    true,
				WorkingFloor:               "SOR",
				PegPriceType:               "PRIMARY_PEG",
				PegOffsetType:              "PRICE_LEVEL",
				PegOffsetValue:             5,
				PeggedPrice:                23416.1,
				ExpiryReason:               "INSUFFICIENT_LIQUIDITY",
			},
			{
				Symbol:            "BTCUSDT",
				OrderListID:       19431,
				ContingencyType:   "OCO",
				ListStatusType:    "ALL_DONE",
				ListOrderStatus:   "ALL_DONE",
				ListClientOrderID: "iuVNVJYYrByz6C4yGOPPK0",
				TransactionTime:   types.Time(time.UnixMilli(1660803702431)),
				Orders: []WebsocketOrderListOrder{
					{
						Symbol:        "BTCUSDT",
						OrderID:       12569099453,
						ClientOrderID: "bX5wROblo6YeDwa9iTLeyY",
					},
					{
						Symbol:        "BTCUSDT",
						OrderID:       12569099454,
						ClientOrderID: "Tnu2IP0J5Y4mxw3IATBfmW",
					},
				},
				OrderReports: []WebsocketOrderReport{
					{
						Symbol:                  "BTCUSDT",
						OriginalClientOrderID:   "bX5wROblo6YeDwa9iTLeyY",
						OrderID:                 12569099453,
						OrderListID:             19431,
						ClientOrderID:           "OFFXQtxVFZ6Nbcg4PgE2DA",
						TransactTime:            types.Time(time.UnixMilli(1684804350068)),
						Price:                   23450.5,
						OriginalQuantity:        0.0085,
						Status:                  "CANCELED",
						TimeInForce:             "GTC",
						Type:                    "STOP_LOSS_LIMIT",
						Side:                    "BUY",
						StopPrice:               23430,
						SelfTradePreventionMode: "NONE",
					},
					{
						Symbol:                  "BTCUSDT",
						OriginalClientOrderID:   "Tnu2IP0J5Y4mxw3IATBfmW",
						OrderID:                 12569099454,
						OrderListID:             19431,
						ClientOrderID:           "OFFXQtxVFZ6Nbcg4PgE2DA",
						TransactTime:            types.Time(time.UnixMilli(1684804350068)),
						Price:                   23400,
						OriginalQuantity:        0.0085,
						Status:                  "CANCELED",
						TimeInForce:             "GTC",
						Type:                    "LIMIT_MAKER",
						Side:                    "BUY",
						SelfTradePreventionMode: "NONE",
					},
				},
			},
		}
		assert.Equal(t, exp, got, "WebsocketCancelOpenOrders should return the cancelled orders and order lists")
	}
}

func TestWebsocketCancelExistingOrder(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketCancelExistingOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketCancelExistingOrder must reject a nil request")
	_, err = e.WebsocketCancelExistingOrder(t.Context(), &WebsocketCancelOrderRequest{Symbol: currency.NewBTCUSDT()})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "WebsocketCancelExistingOrder must require an order ID or client order ID")
	_, err = e.WebsocketCancelExistingOrder(t.Context(), &WebsocketCancelOrderRequest{OrderID: 12569099453})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "WebsocketCancelExistingOrder must reject an empty pair")
	_, err = e.WebsocketCancelExistingOrder(t.Context(), &WebsocketCancelOrderRequest{OriginalClientOrderID: "4d96324ff9d44481926157"})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "WebsocketCancelExistingOrder must accept a client order ID alone")

	ex := newWsAPITestExchange(t, true, canManipulateRealOrders)
	got, err := ex.WebsocketCancelExistingOrder(t.Context(), &WebsocketCancelOrderRequest{
		Symbol:                currency.NewBTCUSDT(),
		OrderID:               12569099453,
		OriginalClientOrderID: "4d96324ff9d44481926157",
		NewClientOrderID:      "91fe37ce9e69c90d6358c0",
		CancelRestrictions:    "ONLY_NEW",
	})
	require.NoError(t, err, "WebsocketCancelExistingOrder must not error")
	if mockTests {
		exp := &WebsocketCancelOrderResponse{
			Symbol:                     "BTCUSDT",
			OriginalClientOrderID:      "4d96324ff9d44481926157",
			OrderID:                    12569099453,
			OrderListID:                -1,
			ClientOrderID:              "91fe37ce9e69c90d6358c0",
			TransactTime:               types.Time(time.UnixMilli(1684804350068)),
			Price:                      23416.1,
			OriginalQuantity:           0.00847,
			ExecutedQuantity:           0.00001,
			OriginalQuoteOrderQuantity: 198.335215,
			CumulativeQuoteQuantity:    0.234161,
			Status:                     "CANCELED",
			TimeInForce:                "GTC",
			Type:                       "STOP_LOSS_LIMIT",
			Side:                       "SELL",
			StopPrice:                  23400,
			TrailingDeltaInBasisPoints: 10,
			TrailingTime:               1684804350001,
			IcebergQuantity:            0.001,
			StrategyID:                 37463720,
			StrategyType:               1000000,
			SelfTradePreventionMode:    "EXPIRE_MAKER",
			PreventedMatchID:           3,
			PreventedQuantity:          1.2,
			UsedSOR:                    true,
			WorkingFloor:               "SOR",
			PegPriceType:               "PRIMARY_PEG",
			PegOffsetType:              "PRICE_LEVEL",
			PegOffsetValue:             5,
			PeggedPrice:                23416.1,
			ExpiryReason:               "INSUFFICIENT_LIQUIDITY",
		}
		assert.Equal(t, exp, got, "WebsocketCancelExistingOrder should return the cancelled order")
	}
	got, err = ex.WebsocketCancelExistingOrder(t.Context(), &WebsocketCancelOrderRequest{Symbol: currency.NewBTCUSDT(), OrderID: 12569099454})
	require.NoError(t, err, "WebsocketCancelExistingOrder must not error for an order list's leg")
	if mockTests {
		exp := &WebsocketCancelOrderResponse{
			Symbol:            "BTCUSDT",
			OrderListID:       19431,
			ContingencyType:   "OCO",
			ListStatusType:    "ALL_DONE",
			ListOrderStatus:   "ALL_DONE",
			ListClientOrderID: "iuVNVJYYrByz6C4yGOPPK0",
			TransactionTime:   types.Time(time.UnixMilli(1660803702431)),
			Orders: []WebsocketOrderListOrder{
				{
					Symbol:        "BTCUSDT",
					OrderID:       12569099453,
					ClientOrderID: "bX5wROblo6YeDwa9iTLeyY",
				},
				{
					Symbol:        "BTCUSDT",
					OrderID:       12569099454,
					ClientOrderID: "Tnu2IP0J5Y4mxw3IATBfmW",
				},
			},
			OrderReports: []WebsocketOrderReport{
				{
					Symbol:                  "BTCUSDT",
					OriginalClientOrderID:   "bX5wROblo6YeDwa9iTLeyY",
					OrderID:                 12569099453,
					OrderListID:             19431,
					ClientOrderID:           "OFFXQtxVFZ6Nbcg4PgE2DA",
					TransactTime:            types.Time(time.UnixMilli(1684804350068)),
					Price:                   23450.5,
					OriginalQuantity:        0.0085,
					Status:                  "CANCELED",
					TimeInForce:             "GTC",
					Type:                    "STOP_LOSS_LIMIT",
					Side:                    "BUY",
					StopPrice:               23430,
					SelfTradePreventionMode: "NONE",
				},
				{
					Symbol:                  "BTCUSDT",
					OriginalClientOrderID:   "Tnu2IP0J5Y4mxw3IATBfmW",
					OrderID:                 12569099454,
					OrderListID:             19431,
					ClientOrderID:           "OFFXQtxVFZ6Nbcg4PgE2DA",
					TransactTime:            types.Time(time.UnixMilli(1684804350068)),
					Price:                   23400,
					OriginalQuantity:        0.0085,
					Status:                  "CANCELED",
					TimeInForce:             "GTC",
					Type:                    "LIMIT_MAKER",
					Side:                    "BUY",
					SelfTradePreventionMode: "NONE",
				},
			},
		}
		assert.Equal(t, exp, got, "WebsocketCancelExistingOrder should return the cancelled order list")
	}
}

func TestWebsocketCancelAndReplaceTradeOrder(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketCancelAndReplaceTradeOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketCancelAndReplaceTradeOrder must reject a nil request")
	arg := &WebsocketCancelReplaceOrderRequest{}
	_, err = e.WebsocketCancelAndReplaceTradeOrder(t.Context(), arg)
	require.ErrorIs(t, err, errCancelReplaceModeRequired, "WebsocketCancelAndReplaceTradeOrder must require a cancel replace mode")
	arg.CancelReplaceMode = "ALLOW_FAILURE"
	_, err = e.WebsocketCancelAndReplaceTradeOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "WebsocketCancelAndReplaceTradeOrder must require the order ID or client order ID to cancel")
	arg.CancelOriginalClientOrderID = "4d96324ff9d44481926157"
	_, err = e.WebsocketCancelAndReplaceTradeOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "WebsocketCancelAndReplaceTradeOrder must accept a client order ID alone")
	arg.CancelOriginalClientOrderID, arg.CancelOrderID = "", 125690984230
	_, err = e.WebsocketCancelAndReplaceTradeOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "WebsocketCancelAndReplaceTradeOrder must require a side")
	arg.Side = "SELL"
	_, err = e.WebsocketCancelAndReplaceTradeOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrTypeIsInvalid, "WebsocketCancelAndReplaceTradeOrder must require an order type")
	arg.Type = "STOP_LOSS_LIMIT"
	_, err = e.WebsocketCancelAndReplaceTradeOrder(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "WebsocketCancelAndReplaceTradeOrder must reject an empty pair")

	t.Run("sends one order", func(t *testing.T) {
		t.Parallel()
		ctx, ex := newVenueStepsExchange(t, true, venueStep{`order.cancelReplace {"cancelOrderId":1,"cancelReplaceMode":"STOP_ON_FAILURE","quantity":"0.5","side":"BUY","symbol":"BTCUSDT","type":"MARKET"}`, spotOrderRate, `{"cancelResult":"SUCCESS","newOrderResult":"SUCCESS"}`})
		_, err := ex.WebsocketCancelAndReplaceTradeOrder(ctx, &WebsocketCancelReplaceOrderRequest{Symbol: currency.NewBTCUSDT(), CancelReplaceMode: "STOP_ON_FAILURE", CancelOrderID: 1, Side: "BUY", Type: "MARKET", Quantity: 0.5})
		assert.NoError(t, err, "WebsocketCancelAndReplaceTradeOrder should not error")
	})

	ex := newWsAPITestExchange(t, true, canManipulateRealOrders)
	got, err := ex.WebsocketCancelAndReplaceTradeOrder(t.Context(), &WebsocketCancelReplaceOrderRequest{
		Symbol:                      currency.NewBTCUSDT(),
		CancelReplaceMode:           "ALLOW_FAILURE",
		CancelOrderID:               125690984230,
		CancelOriginalClientOrderID: "4d96324ff9d44481926157",
		CancelNewClientOrderID:      "91fe37ce9e69c90d6358c0",
		Side:                        "SELL",
		Type:                        "STOP_LOSS_LIMIT",
		TimeInForce:                 "GTC",
		Price:                       23416.1,
		Quantity:                    0.00847,
		QuoteOrderQuantity:          198.335215,
		NewClientOrderID:            "bX5wROblo6YeDwa9iTLeyY",
		NewOrderResponseType:        "FULL",
		StopPrice:                   23400,
		TrailingDeltaInBasisPoints:  10,
		IcebergQuantity:             0.001,
		StrategyID:                  37463720,
		StrategyType:                1000000,
		SelfTradePreventionMode:     "EXPIRE_MAKER",
		CancelRestrictions:          "ONLY_NEW",
		OrderRateLimitExceededMode:  "CANCEL_ONLY",
		PegPriceType:                "PRIMARY_PEG",
		PegOffsetValue:              5,
		PegOffsetType:               "PRICE_LEVEL",
	})
	require.NoError(t, err, "WebsocketCancelAndReplaceTradeOrder must not error")
	if mockTests {
		exp := &WebsocketCancelReplaceOrderResponse{
			CancelResult:   "SUCCESS",
			NewOrderResult: "SUCCESS",
			CancelResponse: WebsocketCancelReplaceCancelResponse{
				Symbol:                     "BTCUSDT",
				OriginalClientOrderID:      "4d96324ff9d44481926157",
				OrderID:                    12569099453,
				OrderListID:                -1,
				ClientOrderID:              "91fe37ce9e69c90d6358c0",
				TransactTime:               types.Time(time.UnixMilli(1684804350068)),
				Price:                      23416.1,
				OriginalQuantity:           0.00847,
				ExecutedQuantity:           0.00001,
				OriginalQuoteOrderQuantity: 198.335215,
				CumulativeQuoteQuantity:    0.234161,
				Status:                     "CANCELED",
				TimeInForce:                "GTC",
				Type:                       "STOP_LOSS_LIMIT",
				Side:                       "SELL",
				StopPrice:                  23400,
				TrailingDeltaInBasisPoints: 10,
				TrailingTime:               1684804350001,
				IcebergQuantity:            0.001,
				StrategyID:                 37463720,
				StrategyType:               1000000,
				SelfTradePreventionMode:    "EXPIRE_MAKER",
				PreventedMatchID:           3,
				PreventedQuantity:          1.2,
				UsedSOR:                    true,
				WorkingFloor:               "SOR",
				PegPriceType:               "PRIMARY_PEG",
				PegOffsetType:              "PRICE_LEVEL",
				PegOffsetValue:             5,
				PeggedPrice:                23416.1,
				ExpiryReason:               "INSUFFICIENT_LIQUIDITY",
			},
			NewOrderResponse: WebsocketCancelReplaceNewOrderResponse{
				Symbol:                     "BTCUSDT",
				OrderID:                    12569099453,
				OrderListID:                -1,
				ClientOrderID:              "4d96324ff9d44481926157ec08158a40",
				TransactTime:               types.Time(time.UnixMilli(1660801715793)),
				Price:                      23416.1,
				OriginalQuantity:           0.00847,
				ExecutedQuantity:           0.00847,
				OriginalQuoteOrderQuantity: 198.335215,
				CumulativeQuoteQuantity:    198.335215,
				Status:                     "FILLED",
				TimeInForce:                "GTC",
				Type:                       "LIMIT",
				Side:                       "SELL",
				WorkingTime:                1660801715793,
				SelfTradePreventionMode:    "EXPIRE_MAKER",
				Fills: []WebsocketOrderFill{
					{
						Price:           23416.1,
						Quantity:        0.00635,
						Commission:      0.0000011,
						CommissionAsset: currency.BNB,
						TradeID:         1650422481,
					},
					{
						Price:           23416.5,
						Quantity:        0.00212,
						Commission:      0.0000004,
						CommissionAsset: currency.BNB,
						TradeID:         1650422482,
					},
				},
				IcebergQuantity:            0.001,
				PreventedMatchID:           3,
				PreventedQuantity:          1.2,
				StopPrice:                  23400,
				StrategyID:                 37463720,
				StrategyType:               1000000,
				TrailingDeltaInBasisPoints: 10,
				TrailingTime:               -1,
				UsedSOR:                    true,
				WorkingFloor:               "EXCHANGE",
				PegPriceType:               "PRIMARY_PEG",
				PegOffsetType:              "PRICE_LEVEL",
				PegOffsetValue:             5,
				PeggedPrice:                23416.1,
				ExpiryReason:               "INSUFFICIENT_LIQUIDITY",
			},
		}
		assert.Equal(t, exp, got, "WebsocketCancelAndReplaceTradeOrder should return the cancellation and the new order")
	}

	partial := newTestExchange(t)
	useMockWebsocket(t, partial, partial.spotWebsocketAPIConnectionSetup(partial.Config), func(tb testing.TB, msg []byte, w *gws.Conn) error {
		tb.Helper()
		var req WebsocketAPIRequest
		require.NoError(tb, json.Unmarshal(msg, &req), "request must decode")
		return w.WriteMessage(gws.TextMessage, fmt.Appendf(nil, `{"id":%q,"status":409,"error":{"code":-2021,"msg":"Order cancel-replace partially failed.","data":{"cancelResult":"SUCCESS","newOrderResult":"FAILURE","cancelResponse":{"symbol":"BTCUSDT","origClientOrderId":"4d96324ff9d44481926157","orderId":125690984230,"orderListId":-1,"clientOrderId":"91fe37ce9e69c90d6358c0","transactTime":1684804350068},"newOrderResponse":{"code":-2010,"msg":"Order would immediately match and take."}}}}`, req.ID))
	})
	require.NoError(t, partial.Websocket.Connect(t.Context()), "Connect must not error")
	got, err = partial.WebsocketCancelAndReplaceTradeOrder(t.Context(), &WebsocketCancelReplaceOrderRequest{Symbol: currency.NewBTCUSDT(), CancelReplaceMode: "ALLOW_FAILURE", CancelOrderID: 125690984230, Side: SideSell, Type: OrderTypeLimit, TimeInForce: "GTC", Price: 23416.1, Quantity: 0.00847})
	require.ErrorIs(t, err, errWebsocketAPIRequestFailed, "WebsocketCancelAndReplaceTradeOrder must return the API's error")
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr, "WebsocketCancelAndReplaceTradeOrder must return an APIError")
	assert.Equal(t, int64(-2021), apiErr.Code, "WebsocketCancelAndReplaceTradeOrder should return the API's error code")
	exp := &WebsocketCancelReplaceOrderResponse{
		CancelResult:     "SUCCESS",
		NewOrderResult:   "FAILURE",
		CancelResponse:   WebsocketCancelReplaceCancelResponse{Symbol: "BTCUSDT", OriginalClientOrderID: "4d96324ff9d44481926157", OrderID: 125690984230, OrderListID: -1, ClientOrderID: "91fe37ce9e69c90d6358c0", TransactTime: types.Time(time.UnixMilli(1684804350068))},
		NewOrderResponse: WebsocketCancelReplaceNewOrderResponse{Code: -2010, Message: "Order would immediately match and take."},
	}
	assert.Equal(t, exp, got, "WebsocketCancelAndReplaceTradeOrder should return the outcome of both halves")
}

func TestWebsocketCancelOneCancelsTheOtherOrder(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketCancelOneCancelsTheOtherOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketCancelOneCancelsTheOtherOrder must reject a nil request")
	_, err = e.WebsocketCancelOneCancelsTheOtherOrder(t.Context(), &WebsocketCancelOrderListRequest{Symbol: currency.NewBTCUSDT()})
	require.ErrorIs(t, err, errOrderListIDRequired, "WebsocketCancelOneCancelsTheOtherOrder must require an order list ID or client order list ID")
	_, err = e.WebsocketCancelOneCancelsTheOtherOrder(t.Context(), &WebsocketCancelOrderListRequest{OrderListID: 1274512})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "WebsocketCancelOneCancelsTheOtherOrder must reject an empty pair")

	ex := newWsAPITestExchange(t, true, canManipulateRealOrders)
	got, err := ex.WebsocketCancelOneCancelsTheOtherOrder(t.Context(), &WebsocketCancelOrderListRequest{
		Symbol:            currency.NewBTCUSDT(),
		OrderListID:       1274512,
		ListClientOrderID: "6023531d7edaad348f5aff",
		NewClientOrderID:  "tTHrs4n3dWgqWQ1mXFZrzQ",
	})
	require.NoError(t, err, "WebsocketCancelOneCancelsTheOtherOrder must not error")
	if mockTests {
		exp := &WebsocketCancelOrderResponse{
			Symbol:            "BTCUSDT",
			OrderListID:       1274512,
			ContingencyType:   "OCO",
			ListStatusType:    "ALL_DONE",
			ListOrderStatus:   "ALL_DONE",
			ListClientOrderID: "6023531d7edaad348f5aff",
			TransactionTime:   types.Time(time.UnixMilli(1660801720215)),
			Orders: []WebsocketOrderListOrder{
				{
					Symbol:        "BTCUSDT",
					OrderID:       12569138901,
					ClientOrderID: "BqtFCj5odMoWtSqGk2X9tU",
				},
				{
					Symbol:        "BTCUSDT",
					OrderID:       12569138902,
					ClientOrderID: "jLnZpj5enfMXTuhKB1d0us",
				},
			},
			OrderReports: []WebsocketOrderReport{
				{
					Symbol:                  "BTCUSDT",
					OriginalClientOrderID:   "BqtFCj5odMoWtSqGk2X9tU",
					OrderID:                 12569138901,
					OrderListID:             1274512,
					ClientOrderID:           "tTHrs4n3dWgqWQ1mXFZrzQ",
					TransactTime:            types.Time(time.UnixMilli(1660801720215)),
					Price:                   23410,
					OriginalQuantity:        0.0065,
					Status:                  "CANCELED",
					TimeInForce:             "GTC",
					Type:                    "STOP_LOSS_LIMIT",
					Side:                    "SELL",
					StopPrice:               23405,
					SelfTradePreventionMode: "NONE",
				},
				{
					Symbol:                  "BTCUSDT",
					OriginalClientOrderID:   "jLnZpj5enfMXTuhKB1d0us",
					OrderID:                 12569138902,
					OrderListID:             1274512,
					ClientOrderID:           "tTHrs4n3dWgqWQ1mXFZrzQ",
					TransactTime:            types.Time(time.UnixMilli(1660801720215)),
					Price:                   23420,
					OriginalQuantity:        0.0065,
					Status:                  "CANCELED",
					TimeInForce:             "GTC",
					Type:                    "LIMIT_MAKER",
					Side:                    "SELL",
					SelfTradePreventionMode: "NONE",
				},
			},
		}
		assert.Equal(t, exp, got, "WebsocketCancelOneCancelsTheOtherOrder should return the cancelled order list")
	}
}

func TestWebsocketPlaceOneCancelsTheOtherOrder(t *testing.T) {
	t.Parallel()
	t.Run("each iceberg quantity in its own field", func(t *testing.T) {
		t.Parallel()
		ctx, ex := newOrderRouteExchange(t, true, orderRouteRequest{"orderList.place", url.Values{
			"symbol": {"BTCUSDT"}, "side": {"SELL"}, "price": {"23420"}, "quantity": {"0.0065"}, "limitIcebergQty": {"0.001"},
			"stopPrice": {"23410"}, "stopLimitPrice": {"23405"}, "stopLimitTimeInForce": {"GTC"}, "stopIcebergQty": {"0.002"},
		}, `{"orderListId":1}`})
		_, err := ex.WebsocketPlaceOneCancelsTheOtherOrder(ctx, &WebsocketPlaceOneCancelsTheOtherOrderRequest{
			Symbol: currency.NewBTCUSDT(), Side: SideSell, Price: 23420, Quantity: 0.0065, LimitIcebergQuantity: 0.001,
			StopPrice: 23410, StopLimitPrice: 23405, StopLimitTimeInForce: TimeInForceGoodTillCancel, StopIcebergQuantity: 0.002,
		})
		assert.NoError(t, err, "WebsocketPlaceOneCancelsTheOtherOrder should not error")
	})
	_, err := e.WebsocketPlaceOneCancelsTheOtherOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketPlaceOneCancelsTheOtherOrder must reject a nil request")
	arg := &WebsocketPlaceOneCancelsTheOtherOrderRequest{}
	_, err = e.WebsocketPlaceOneCancelsTheOtherOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "WebsocketPlaceOneCancelsTheOtherOrder must require a side")
	arg.Side = "SELL"
	_, err = e.WebsocketPlaceOneCancelsTheOtherOrder(t.Context(), arg)
	require.ErrorIs(t, err, limits.ErrPriceBelowMin, "WebsocketPlaceOneCancelsTheOtherOrder must require a price")
	arg.Price = 23420
	_, err = e.WebsocketPlaceOneCancelsTheOtherOrder(t.Context(), arg)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "WebsocketPlaceOneCancelsTheOtherOrder must require a quantity")
	arg.Quantity = 0.0065
	_, err = e.WebsocketPlaceOneCancelsTheOtherOrder(t.Context(), arg)
	require.ErrorIs(t, err, errStopPriceOrTrailingDeltaRequired, "WebsocketPlaceOneCancelsTheOtherOrder must require a stop price or trailing delta")
	arg.TrailingDeltaInBasisPoints = 10
	_, err = e.WebsocketPlaceOneCancelsTheOtherOrder(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "WebsocketPlaceOneCancelsTheOtherOrder must accept a trailing delta alone")
	arg.TrailingDeltaInBasisPoints, arg.StopPrice = 0, 23410
	_, err = e.WebsocketPlaceOneCancelsTheOtherOrder(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "WebsocketPlaceOneCancelsTheOtherOrder must reject an empty pair")

	ex := newWsAPITestExchange(t, true, canManipulateRealOrders)
	got, err := ex.WebsocketPlaceOneCancelsTheOtherOrder(t.Context(), &WebsocketPlaceOneCancelsTheOtherOrderRequest{
		Symbol:                     currency.NewBTCUSDT(),
		Side:                       "SELL",
		Price:                      23420,
		Quantity:                   0.0065,
		ListClientOrderID:          "08985fedd9ea2cf6b28996",
		LimitClientOrderID:         "jLnZpj5enfMXTuhKB1d0us",
		LimitIcebergQuantity:       0.001,
		LimitStrategyID:            1,
		LimitStrategyType:          1000000,
		StopPrice:                  23410,
		TrailingDeltaInBasisPoints: 10,
		StopClientOrderID:          "BqtFCj5odMoWtSqGk2X9tU",
		StopLimitPrice:             23405,
		StopLimitTimeInForce:       "GTC",
		StopIcebergQuantity:        0.001,
		StopStrategyID:             2,
		StopStrategyType:           1000001,
		NewOrderResponseType:       "RESULT",
		SelfTradePreventionMode:    "EXPIRE_TAKER",
	})
	require.NoError(t, err, "WebsocketPlaceOneCancelsTheOtherOrder must not error")
	if mockTests {
		exp := &WebsocketOrderListResponse{
			OrderListID:       1274512,
			ContingencyType:   "OCO",
			ListStatusType:    "EXEC_STARTED",
			ListOrderStatus:   "EXECUTING",
			ListClientOrderID: "08985fedd9ea2cf6b28996",
			TransactionTime:   types.Time(time.UnixMilli(1660801713793)),
			Symbol:            "BTCUSDT",
			Orders: []WebsocketOrderListOrder{
				{
					Symbol:        "BTCUSDT",
					OrderID:       12569138901,
					ClientOrderID: "BqtFCj5odMoWtSqGk2X9tU",
				},
				{
					Symbol:        "BTCUSDT",
					OrderID:       12569138902,
					ClientOrderID: "jLnZpj5enfMXTuhKB1d0us",
				},
			},
			OrderReports: []WebsocketOrderResponse{
				{
					Symbol:                  "BTCUSDT",
					OrderID:                 12569138901,
					OrderListID:             1274512,
					ClientOrderID:           "BqtFCj5odMoWtSqGk2X9tU",
					TransactTime:            types.Time(time.UnixMilli(1660801713793)),
					Price:                   23410,
					OriginalQuantity:        0.0065,
					Status:                  "NEW",
					TimeInForce:             "GTC",
					Type:                    "STOP_LOSS_LIMIT",
					Side:                    "SELL",
					WorkingTime:             -1,
					SelfTradePreventionMode: "NONE",
					StopPrice:               23405,
				},
				{
					Symbol:                  "BTCUSDT",
					OrderID:                 12569138902,
					OrderListID:             1274512,
					ClientOrderID:           "jLnZpj5enfMXTuhKB1d0us",
					TransactTime:            types.Time(time.UnixMilli(1660801713793)),
					Price:                   23420,
					OriginalQuantity:        0.0065,
					Status:                  "NEW",
					TimeInForce:             "GTC",
					Type:                    "LIMIT_MAKER",
					Side:                    "SELL",
					WorkingTime:             1660801713793,
					SelfTradePreventionMode: "NONE",
				},
			},
		}
		assert.Equal(t, exp, got, "WebsocketPlaceOneCancelsTheOtherOrder should return the order list")
	}
}

func TestWebsocketPlaceOneCancelsTheOtherOrderList(t *testing.T) {
	t.Parallel()
	t.Run("trailing delta above and pegged price below", func(t *testing.T) {
		t.Parallel()
		ctx, ex := newOrderRouteExchange(t, true, orderRouteRequest{"orderList.place.oco", url.Values{
			"symbol": {"BTCUSDT"}, "side": {"BUY"}, "quantity": {"0.01"}, "aboveType": {"STOP_LOSS"}, "aboveStopPrice": {"80000"}, "aboveTrailingDelta": {"100"},
			"belowType": {"LIMIT_MAKER"}, "belowPegPriceType": {"PRIMARY_PEG"}, "belowPegOffsetType": {"PRICE_LEVEL"}, "belowPegOffsetValue": {"5"},
		}, `{"orderListId":1}`})
		_, err := ex.WebsocketPlaceOneCancelsTheOtherOrderList(ctx, &OneCancelsTheOtherOrderListRequest{
			Symbol: currency.NewBTCUSDT(), Side: SideBuy, Quantity: 0.01,
			Above: OneCancelsTheOtherOrderListLeg{Type: "STOP_LOSS", StopPrice: 80000, TrailingDeltaInBasisPoints: 100},
			Below: OneCancelsTheOtherOrderListLeg{Type: "LIMIT_MAKER", PegPriceType: "PRIMARY_PEG", PegOffsetType: "PRICE_LEVEL", PegOffsetValue: 5},
		})
		assert.NoError(t, err, "WebsocketPlaceOneCancelsTheOtherOrderList should not error")
	})
	_, err := e.WebsocketPlaceOneCancelsTheOtherOrderList(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketPlaceOneCancelsTheOtherOrderList must reject a nil request")
	arg := &OneCancelsTheOtherOrderListRequest{}
	_, err = e.WebsocketPlaceOneCancelsTheOtherOrderList(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "WebsocketPlaceOneCancelsTheOtherOrderList must reject a request without a side")
	arg.Side = "SELL"
	_, err = e.WebsocketPlaceOneCancelsTheOtherOrderList(t.Context(), arg)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "WebsocketPlaceOneCancelsTheOtherOrderList must reject a request without a quantity")
	arg.Quantity, arg.Below.Type = 0.0065, "STOP_LOSS"
	_, err = e.WebsocketPlaceOneCancelsTheOtherOrderList(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrTypeIsInvalid, "WebsocketPlaceOneCancelsTheOtherOrderList must reject a request without an above order type")
	arg.Above.Type, arg.Below.Type = "TAKE_PROFIT_LIMIT", ""
	_, err = e.WebsocketPlaceOneCancelsTheOtherOrderList(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrTypeIsInvalid, "WebsocketPlaceOneCancelsTheOtherOrderList must reject a request without a below order type")
	arg.Below.Type = "STOP_LOSS"
	_, err = e.WebsocketPlaceOneCancelsTheOtherOrderList(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "WebsocketPlaceOneCancelsTheOtherOrderList must reject a request without a symbol")

	ex := newWsAPITestExchange(t, true, canManipulateRealOrders)
	got, err := ex.WebsocketPlaceOneCancelsTheOtherOrderList(t.Context(), &OneCancelsTheOtherOrderListRequest{
		Symbol:            currency.NewBTCUSDT(),
		ListClientOrderID: "08985fedd9ea2cf6b28996",
		Side:              "SELL",
		Quantity:          0.0065,
		Above: OneCancelsTheOtherOrderListLeg{
			Type:            "TAKE_PROFIT_LIMIT",
			ClientOrderID:   "jLnZpj5enfMXTuhKB1d0us",
			IcebergQuantity: 0.001,
			Price:           23500,
			StopPrice:       23480,
			TimeInForce:     "GTC",
			StrategyID:      1,
			StrategyType:    1000000,
			PegPriceType:    "PRIMARY_PEG",
			PegOffsetType:   "PRICE_LEVEL",
			PegOffsetValue:  5,
		},
		Below: OneCancelsTheOtherOrderListLeg{
			Type:                       "STOP_LOSS",
			ClientOrderID:              "BqtFCj5odMoWtSqGk2X9tU",
			StopPrice:                  23405,
			TrailingDeltaInBasisPoints: 10,
			StrategyID:                 2,
			StrategyType:               1000001,
		},
		NewOrderResponseType:    "RESULT",
		SelfTradePreventionMode: "EXPIRE_TAKER",
	})
	require.NoError(t, err, "WebsocketPlaceOneCancelsTheOtherOrderList must not error")
	if mockTests {
		exp := &WebsocketOrderListResponse{
			OrderListID:       1274513,
			ContingencyType:   "OCO",
			ListStatusType:    "EXEC_STARTED",
			ListOrderStatus:   "EXECUTING",
			ListClientOrderID: "08985fedd9ea2cf6b28996",
			TransactionTime:   types.Time(time.UnixMilli(1711062760648)),
			Symbol:            "BTCUSDT",
			Orders: []WebsocketOrderListOrder{
				{Symbol: "BTCUSDT", OrderID: 12569138903, ClientOrderID: "BqtFCj5odMoWtSqGk2X9tU"},
				{Symbol: "BTCUSDT", OrderID: 12569138904, ClientOrderID: "jLnZpj5enfMXTuhKB1d0us"},
			},
			OrderReports: []WebsocketOrderResponse{
				{
					Symbol:                     "BTCUSDT",
					OrderID:                    12569138903,
					OrderListID:                1274513,
					ClientOrderID:              "BqtFCj5odMoWtSqGk2X9tU",
					TransactTime:               types.Time(time.UnixMilli(1711062760648)),
					OriginalQuantity:           0.0065,
					Status:                     "NEW",
					TimeInForce:                "GTC",
					Type:                       "STOP_LOSS",
					Side:                       "SELL",
					WorkingTime:                -1,
					SelfTradePreventionMode:    "NONE",
					StopPrice:                  23405,
					StrategyID:                 2,
					StrategyType:               1000001,
					TrailingDeltaInBasisPoints: 10,
					TrailingTime:               -1,
				},
				{
					Symbol:                  "BTCUSDT",
					OrderID:                 12569138904,
					OrderListID:             1274513,
					ClientOrderID:           "jLnZpj5enfMXTuhKB1d0us",
					TransactTime:            types.Time(time.UnixMilli(1711062760648)),
					Price:                   23500,
					OriginalQuantity:        0.0065,
					Status:                  "NEW",
					TimeInForce:             "GTC",
					Type:                    "TAKE_PROFIT_LIMIT",
					Side:                    "SELL",
					WorkingTime:             -1,
					SelfTradePreventionMode: "NONE",
					IcebergQuantity:         0.001,
					StopPrice:               23480,
					StrategyID:              1,
					StrategyType:            1000000,
					PegPriceType:            "PRIMARY_PEG",
					PegOffsetType:           "PRICE_LEVEL",
					PegOffsetValue:          5,
					PeggedPrice:             23500,
				},
			},
		}
		assert.Equal(t, exp, got, "WebsocketPlaceOneCancelsTheOtherOrderList should return the order list")
	}
}

func TestSetWebsocketOneCancelsTheOtherLegParams(t *testing.T) {
	t.Parallel()
	for _, leg := range []string{"above", "below"} {
		for _, tc := range []struct {
			name    string
			iceberg float64
			exp     any
		}{
			{name: "fractional iceberg quantity", iceberg: 0.5, exp: "0.5"},
			{name: "iceberg quantity with four decimal places", iceberg: 0.0001, exp: "0.0001"},
			{name: "iceberg quantity with five decimal places", iceberg: 0.00013, exp: "0.00013"},
			{name: "iceberg quantity with eight decimal places", iceberg: 0.00000001, exp: "0.00000001"},
			{name: "iceberg quantity with nine decimal places", iceberg: 0.000000001, exp: "0.000000001"},
			{name: "iceberg quantity with nine significant digits", iceberg: 1.23456789, exp: "1.23456789"},
			{name: "iceberg quantity with ten significant digits", iceberg: 12345.12345, exp: "12345.12345"},
			{name: "whole iceberg quantity", iceberg: 2, exp: "2"},
			{name: "whole iceberg quantity ending in zero", iceberg: 10, exp: "10"},
			{name: "no iceberg quantity", iceberg: 0},
		} {
			t.Run(leg+" leg "+tc.name, func(t *testing.T) {
				t.Parallel()
				params := websocketParams{}
				setWebsocketOneCancelsTheOtherLegParams(params, leg, &OneCancelsTheOtherOrderListLeg{Type: "LIMIT_MAKER", IcebergQuantity: tc.iceberg, TimeInForce: TimeInForceGoodTillCancel})
				got, ok := params[leg+"IcebergQty"]
				assert.Equal(t, tc.exp, got, "the iceberg quantity should be sent as a plain decimal string")
				assert.Equal(t, tc.exp != nil, ok, "the iceberg quantity should be sent only when set")
			})
		}
	}
}

func TestWebsocketPlaceNewOrder(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketPlaceNewOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketPlaceNewOrder must reject a nil request")
	arg := &WebsocketPlaceOrderRequest{}
	_, err = e.WebsocketPlaceNewOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "WebsocketPlaceNewOrder must require a side")
	arg.Side = "SELL"
	_, err = e.WebsocketPlaceNewOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrTypeIsInvalid, "WebsocketPlaceNewOrder must require an order type")
	arg.Type = "LIMIT"
	_, err = e.WebsocketPlaceNewOrder(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "WebsocketPlaceNewOrder must reject an empty pair")

	ex := newWsAPITestExchange(t, true, canManipulateRealOrders)
	got, err := ex.WebsocketPlaceNewOrder(t.Context(), &WebsocketPlaceOrderRequest{
		Symbol:                  currency.NewBTCUSDT(),
		Side:                    "SELL",
		Type:                    "LIMIT",
		TimeInForce:             "GTC",
		Price:                   23416.1,
		Quantity:                0.00847,
		NewClientOrderID:        "4d96324ff9d44481926157ec08158a40",
		NewOrderResponseType:    "FULL",
		IcebergQuantity:         0.001,
		StrategyID:              37463720,
		StrategyType:            1000000,
		SelfTradePreventionMode: "EXPIRE_MAKER",
		PegPriceType:            "PRIMARY_PEG",
		PegOffsetValue:          5,
		PegOffsetType:           "PRICE_LEVEL",
	})
	require.NoError(t, err, "WebsocketPlaceNewOrder must not error for a limit order")
	if mockTests {
		exp := &WebsocketOrderResponse{
			Symbol:                     "BTCUSDT",
			OrderID:                    12569099453,
			OrderListID:                -1,
			ClientOrderID:              "4d96324ff9d44481926157ec08158a40",
			TransactTime:               types.Time(time.UnixMilli(1660801715793)),
			Price:                      23416.1,
			OriginalQuantity:           0.00847,
			ExecutedQuantity:           0.00847,
			OriginalQuoteOrderQuantity: 198.335215,
			CumulativeQuoteQuantity:    198.335215,
			Status:                     "FILLED",
			TimeInForce:                "GTC",
			Type:                       "LIMIT",
			Side:                       "SELL",
			WorkingTime:                1660801715793,
			SelfTradePreventionMode:    "EXPIRE_MAKER",
			Fills: []WebsocketOrderFill{
				{
					Price:           23416.1,
					Quantity:        0.00635,
					Commission:      0.0000011,
					CommissionAsset: currency.BNB,
					TradeID:         1650422481,
				},
				{
					Price:           23416.5,
					Quantity:        0.00212,
					Commission:      0.0000004,
					CommissionAsset: currency.BNB,
					TradeID:         1650422482,
				},
			},
			IcebergQuantity:            0.001,
			PreventedMatchID:           3,
			PreventedQuantity:          1.2,
			StopPrice:                  23400,
			StrategyID:                 37463720,
			StrategyType:               1000000,
			TrailingDeltaInBasisPoints: 10,
			TrailingTime:               -1,
			UsedSOR:                    true,
			WorkingFloor:               "EXCHANGE",
			PegPriceType:               "PRIMARY_PEG",
			PegOffsetType:              "PRICE_LEVEL",
			PegOffsetValue:             5,
			PeggedPrice:                23416.1,
			ExpiryReason:               "INSUFFICIENT_LIQUIDITY",
		}
		assert.Equal(t, exp, got, "WebsocketPlaceNewOrder should return the order and its fills")
	}
	if !mockTests {
		return
	}
	got, err = ex.WebsocketPlaceNewOrder(t.Context(), &WebsocketPlaceOrderRequest{
		Symbol:                     currency.NewBTCUSDT(),
		Side:                       "BUY",
		Type:                       "STOP_LOSS",
		Quantity:                   0.00847,
		StopPrice:                  23400,
		TrailingDeltaInBasisPoints: 10,
		NewOrderResponseType:       "ACK",
	})
	require.NoError(t, err, "WebsocketPlaceNewOrder must not error for a stop order")
	exp := &WebsocketOrderResponse{
		Symbol:        "BTCUSDT",
		OrderID:       12569099455,
		OrderListID:   -1,
		ClientOrderID: "x4hXc0n8Fs3UXwQnFxIjGq",
		TransactTime:  types.Time(time.UnixMilli(1660801715639)),
	}
	assert.Equal(t, exp, got, "WebsocketPlaceNewOrder should return the acknowledgement")
	got, err = ex.WebsocketPlaceNewOrder(t.Context(), &WebsocketPlaceOrderRequest{Symbol: currency.NewBTCUSDT(), Side: "BUY", Type: "MARKET", QuoteOrderQuantity: 100})
	require.NoError(t, err, "WebsocketPlaceNewOrder must not error for a market order by quote quantity")
	assert.Equal(t, uint64(12569099456), got.OrderID, "WebsocketPlaceNewOrder should return the order's ID")

	t.Run("order expired by self-trade prevention", func(t *testing.T) {
		t.Parallel()
		ex := newWsAPITestExchange(t, true, canManipulateRealOrders)
		got, err := ex.WebsocketPlaceNewOrder(t.Context(), &WebsocketPlaceOrderRequest{
			Symbol:                  currency.NewBTCUSDT(),
			Side:                    "SELL",
			Type:                    "LIMIT",
			TimeInForce:             "GTC",
			Price:                   1,
			Quantity:                3,
			NewClientOrderID:        "qMaz8yrOXk2iUIz74cFkiZ",
			NewOrderResponseType:    "FULL",
			SelfTradePreventionMode: "EXPIRE_BOTH",
		})
		require.NoError(t, err, "WebsocketPlaceNewOrder must not error")
		exp := &WebsocketOrderResponse{
			Symbol:                  "BTCUSDT",
			OrderID:                 5,
			OrderListID:             -1,
			ClientOrderID:           "qMaz8yrOXk2iUIz74cFkiZ",
			TransactTime:            types.Time(time.UnixMilli(1673842413170)),
			Price:                   1,
			OriginalQuantity:        3,
			Status:                  "EXPIRED_IN_MATCH",
			TimeInForce:             "GTC",
			Type:                    "LIMIT",
			Side:                    "SELL",
			WorkingTime:             1673842413170,
			SelfTradePreventionMode: "EXPIRE_BOTH",
			Fills:                   []WebsocketOrderFill{},
			TradeGroupID:            1,
			PreventedMatches:        []WebsocketOrderPreventedMatch{{MakerOrderID: 2, Price: 1, TakerPreventedQuantity: 3, MakerPreventedQuantity: 1}},
			PreventedQuantity:       3,
		}
		assert.Equal(t, exp, got, "WebsocketPlaceNewOrder should decode the prevented matches")
	})

	t.Run("transfer order expired by a decrement", func(t *testing.T) {
		t.Parallel()
		ex := newWsAPITestExchange(t, true, canManipulateRealOrders)
		got, err := ex.WebsocketPlaceNewOrder(t.Context(), &WebsocketPlaceOrderRequest{
			Symbol:                  currency.NewBTCUSDT(),
			Side:                    "SELL",
			Type:                    "LIMIT",
			TimeInForce:             "GTC",
			Price:                   2,
			Quantity:                2,
			NewClientOrderID:        "dwf3qOzD7GM9ysDn9XG9AS",
			NewOrderResponseType:    "FULL",
			SelfTradePreventionMode: SelfTradePreventionModeTransfer,
		})
		require.NoError(t, err, "WebsocketPlaceNewOrder must not error")
		exp := &WebsocketOrderResponse{
			Symbol:                  "BTCUSDT",
			OrderID:                 24,
			OrderListID:             -1,
			ClientOrderID:           "dwf3qOzD7GM9ysDn9XG9AS",
			TransactTime:            types.Time(time.UnixMilli(1741682816376)),
			Price:                   2,
			OriginalQuantity:        2,
			Status:                  "EXPIRED_IN_MATCH",
			TimeInForce:             "GTC",
			Type:                    "LIMIT",
			Side:                    "SELL",
			WorkingTime:             1741682816376,
			SelfTradePreventionMode: SelfTradePreventionModeTransfer,
			Fills:                   []WebsocketOrderFill{},
			PreventedMatches: []WebsocketOrderPreventedMatch{{
				PreventedMatchID: 4, MakerSymbol: "BTCUSDT", MakerOrderID: 23, Price: 2, TakerPreventedQuantity: 2, MakerPreventedQuantity: 2,
				EffectiveSelfTradePreventionMode: SelfTradePreventionModeDecrement,
			}},
			PreventedQuantity: 2,
		}
		assert.Equal(t, exp, got, "WebsocketPlaceNewOrder should decode the mode self-trade prevention applied")
	})
}

func TestWebsocketTestNewOrder(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketTestNewOrder(t.Context(), nil, false)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketTestNewOrder must reject a nil request")

	ex := newWsAPITestExchange(t, true)
	arg := &WebsocketPlaceOrderRequest{Symbol: currency.NewBTCUSDT(), Side: "SELL", Type: "LIMIT", TimeInForce: "GTC", Price: 23416.1, Quantity: 0.00847}
	got, err := ex.WebsocketTestNewOrder(t.Context(), arg, false)
	require.NoError(t, err, "WebsocketTestNewOrder must not error")
	assert.Nil(t, got, "WebsocketTestNewOrder should return no commission rates unless asked")
	got, err = ex.WebsocketTestNewOrder(t.Context(), arg, true)
	require.NoError(t, err, "WebsocketTestNewOrder must not error computing commission rates")
	if mockTests {
		exp := &WebsocketOrderCommissionRatesResponse{
			StandardCommissionForOrder: WebsocketOrderCommissionRates{
				Maker: 0.00000112,
				Taker: 0.00000114,
			},
			SpecialCommissionForOrder: WebsocketOrderCommissionRates{
				Maker: 0.05,
				Taker: 0.06,
			},
			TaxCommissionForOrder: WebsocketOrderCommissionRates{
				Maker: 0.00000112,
				Taker: 0.00000114,
			},
			Discount: WebsocketCommissionDiscount{
				EnabledForAccount: true,
				EnabledForSymbol:  true,
				DiscountAsset:     currency.BNB,
				Discount:          0.25,
			},
		}
		assert.Equal(t, exp, got, "WebsocketTestNewOrder should return the order's commission rates")
	} else {
		assert.NotNil(t, got, "WebsocketTestNewOrder should return the order's commission rates")
	}
}

func TestOrderParams(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		arg  *WebsocketPlaceOrderRequest
		exp  websocketParams
		err  error
	}{
		{
			name: "every parameter",
			arg: &WebsocketPlaceOrderRequest{
				Symbol:                     currency.NewPairWithDelimiter("btc", "usdt", currency.DashDelimiter),
				Side:                       SideSell,
				Type:                       OrderTypeStopLossLimit,
				TimeInForce:                TimeInForceGoodTillCancel,
				Price:                      123456789.12345678,
				Quantity:                   0.00000001,
				QuoteOrderQuantity:         100.5,
				NewClientOrderID:           "gct-order",
				NewOrderResponseType:       NewOrderResponseTypeResult,
				StopPrice:                  23416.1,
				TrailingDeltaInBasisPoints: 10,
				IcebergQuantity:            0.002,
				StrategyID:                 math.MaxUint64,
				StrategyType:               1000000,
				SelfTradePreventionMode:    SelfTradePreventionModeExpireMaker,
				PegPriceType:               PegPriceTypeMarketPeg,
				PegOffsetValue:             100,
				PegOffsetType:              PegOffsetTypePriceLevel,
			},
			exp: websocketParams{
				"symbol": "BTCUSDT", "side": Side("SELL"), "type": OrderType("STOP_LOSS_LIMIT"), "timeInForce": "GTC", "price": "123456789.12345678", "quantity": "0.00000001",
				"quoteOrderQty": "100.5", "newClientOrderId": "gct-order", "newOrderRespType": "RESULT", "stopPrice": "23416.1", "trailingDelta": uint64(10), "icebergQty": "0.002",
				"strategyId": uint64(math.MaxUint64), "strategyType": uint64(1000000), "selfTradePreventionMode": "EXPIRE_MAKER", "pegPriceType": "MARKET_PEG", "pegOffsetValue": uint64(100), "pegOffsetType": "PRICE_LEVEL",
			},
		},
		{
			name: "required parameters alone",
			arg:  &WebsocketPlaceOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeMarket},
			exp:  websocketParams{"symbol": "BTCUSDT", "side": Side("BUY"), "type": OrderType("MARKET")},
		},
		{name: "nil request", err: common.ErrNilPointer},
		{name: "no side", arg: &WebsocketPlaceOrderRequest{Symbol: currency.NewBTCUSDT(), Type: OrderTypeMarket, Quantity: 1}, err: order.ErrSideIsInvalid},
		{name: "no type", arg: &WebsocketPlaceOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Quantity: 1}, err: order.ErrTypeIsInvalid},
		{name: "empty pair", arg: &WebsocketPlaceOrderRequest{Side: SideBuy, Type: OrderTypeMarket, Quantity: 1}, err: currency.ErrCurrencyPairEmpty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := e.orderParams(tc.arg)
			require.ErrorIs(t, err, tc.err, "orderParams must return the expected error")
			assert.Equal(t, tc.exp, got, "orderParams should return the parameters set alone, and none with an error")
		})
	}
}

func TestWebsocketPlaceNewSOROrder(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketPlaceNewSOROrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketPlaceNewSOROrder must reject a nil request")
	arg := &WebsocketSOROrderRequest{}
	_, err = e.WebsocketPlaceNewSOROrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "WebsocketPlaceNewSOROrder must require a side")
	arg.Side = "BUY"
	_, err = e.WebsocketPlaceNewSOROrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrTypeIsInvalid, "WebsocketPlaceNewSOROrder must require an order type")
	arg.Type = "LIMIT"
	_, err = e.WebsocketPlaceNewSOROrder(t.Context(), arg)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "WebsocketPlaceNewSOROrder must require a quantity")
	arg.Quantity = 0.5
	_, err = e.WebsocketPlaceNewSOROrder(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "WebsocketPlaceNewSOROrder must reject an empty pair")

	t.Run("sends one order", func(t *testing.T) {
		t.Parallel()
		ctx, ex := newVenueStepsExchange(t, true, venueStep{`sor.order.place {"quantity":"0.5","side":"BUY","symbol":"BTCUSDT","type":"MARKET"}`, spotOrderRate, `[{"orderId":2}]`})
		_, err := ex.WebsocketPlaceNewSOROrder(ctx, &WebsocketSOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: "BUY", Type: "MARKET", Quantity: 0.5})
		assert.NoError(t, err, "WebsocketPlaceNewSOROrder should not error")
	})

	ex := newWsAPITestExchange(t, true, canManipulateRealOrders)
	got, err := ex.WebsocketPlaceNewSOROrder(t.Context(), &WebsocketSOROrderRequest{
		Symbol:                  currency.NewBTCUSDT(),
		Side:                    "BUY",
		Type:                    "LIMIT",
		TimeInForce:             "GTC",
		Price:                   31000,
		Quantity:                0.5,
		NewClientOrderID:        "sBI1KM6nNtOfj5tccZSKly",
		NewOrderResponseType:    "FULL",
		IcebergQuantity:         0.1,
		StrategyID:              37463720,
		StrategyType:            1000000,
		SelfTradePreventionMode: "EXPIRE_MAKER",
	})
	require.NoError(t, err, "WebsocketPlaceNewSOROrder must not error")
	if mockTests {
		exp := []WebsocketSOROrderResponse{
			{
				Symbol:                     "BTCUSDT",
				OrderID:                    2,
				OrderListID:                -1,
				ClientOrderID:              "sBI1KM6nNtOfj5tccZSKly",
				TransactTime:               types.Time(time.UnixMilli(1689149087774)),
				Price:                      31000,
				OriginalQuantity:           0.5,
				ExecutedQuantity:           0.5,
				OriginalQuoteOrderQuantity: 15500,
				CumulativeQuoteQuantity:    14000,
				Status:                     "FILLED",
				TimeInForce:                "GTC",
				Type:                       "LIMIT",
				Side:                       "BUY",
				WorkingTime:                1689149087774,
				Fills: []WebsocketSOROrderFill{
					{
						MatchType:       "ONE_PARTY_TRADE_REPORT",
						Price:           28000,
						Quantity:        0.5,
						Commission:      0.0001,
						CommissionAsset: currency.BTC,
						TradeID:         -1,
						AllocationID:    7,
					},
				},
				WorkingFloor:               "SOR",
				SelfTradePreventionMode:    "EXPIRE_MAKER",
				UsedSOR:                    true,
				StopPrice:                  30900,
				TrailingDeltaInBasisPoints: 10,
				IcebergQuantity:            0.1,
				StrategyID:                 37463720,
				StrategyType:               1000000,
				PreventedMatchID:           3,
				PreventedQuantity:          1.2,
				TrailingTime:               -1,
				PegPriceType:               "PRIMARY_PEG",
				PegOffsetType:              "PRICE_LEVEL",
				PegOffsetValue:             5,
				PeggedPrice:                31000,
				ExpiryReason:               "INSUFFICIENT_LIQUIDITY",
			},
		}
		assert.Equal(t, exp, got, "WebsocketPlaceNewSOROrder should return the order and its fills")
	}
	if !mockTests {
		return
	}

	t.Run("order expired by self-trade prevention", func(t *testing.T) {
		t.Parallel()
		ex := newWsAPITestExchange(t, true, canManipulateRealOrders)
		got, err := ex.WebsocketPlaceNewSOROrder(t.Context(), &WebsocketSOROrderRequest{
			Symbol:                  currency.NewBTCUSDT(),
			Side:                    "BUY",
			Type:                    "LIMIT",
			TimeInForce:             "GTC",
			Price:                   31000,
			Quantity:                0.5,
			NewClientOrderID:        "gct-sor-stp",
			NewOrderResponseType:    "FULL",
			SelfTradePreventionMode: "EXPIRE_TAKER",
		})
		require.NoError(t, err, "WebsocketPlaceNewSOROrder must not error")
		exp := []WebsocketSOROrderResponse{
			{
				Symbol:                  "BTCUSDT",
				OrderID:                 4,
				OrderListID:             -1,
				ClientOrderID:           "gct-sor-stp",
				TransactTime:            types.Time(time.UnixMilli(1689149087774)),
				Price:                   31000,
				OriginalQuantity:        0.5,
				Status:                  "EXPIRED_IN_MATCH",
				TimeInForce:             "GTC",
				Type:                    "LIMIT",
				Side:                    "BUY",
				WorkingTime:             1689149087774,
				Fills:                   []WebsocketSOROrderFill{},
				TradeGroupID:            1,
				PreventedMatches:        []WebsocketOrderPreventedMatch{{PreventedMatchID: 1, MakerSymbol: "BTCUSDC", MakerOrderID: 3, Price: 28000, TakerPreventedQuantity: 0.5}},
				WorkingFloor:            "SOR",
				SelfTradePreventionMode: "EXPIRE_TAKER",
				UsedSOR:                 true,
				PreventedQuantity:       0.5,
			},
		}
		assert.Equal(t, exp, got, "WebsocketPlaceNewSOROrder should decode the prevented matches")
	})
}

func TestWebsocketTestNewOrderUsingSOR(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketTestNewOrderUsingSOR(t.Context(), nil, false)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketTestNewOrderUsingSOR must reject a nil request")

	ex := newWsAPITestExchange(t, true)
	arg := &WebsocketSOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: "BUY", Type: "MARKET", Quantity: 0.5}
	got, err := ex.WebsocketTestNewOrderUsingSOR(t.Context(), arg, false)
	require.NoError(t, err, "WebsocketTestNewOrderUsingSOR must not error")
	assert.Nil(t, got, "WebsocketTestNewOrderUsingSOR should return no commission rates unless asked")
	got, err = ex.WebsocketTestNewOrderUsingSOR(t.Context(), arg, true)
	require.NoError(t, err, "WebsocketTestNewOrderUsingSOR must not error computing commission rates")
	if mockTests {
		exp := &WebsocketSOROrderCommissionRatesResponse{
			StandardCommissionForOrder: WebsocketOrderCommissionRates{
				Maker: 0.00000112,
				Taker: 0.00000114,
			},
			TaxCommissionForOrder: WebsocketOrderCommissionRates{
				Maker: 0.00000112,
				Taker: 0.00000114,
			},
			Discount: WebsocketCommissionDiscount{
				EnabledForAccount: true,
				EnabledForSymbol:  true,
				DiscountAsset:     currency.BNB,
				Discount:          0.25,
			},
		}
		assert.Equal(t, exp, got, "WebsocketTestNewOrderUsingSOR should return the order's commission rates")
	} else {
		assert.NotNil(t, got, "WebsocketTestNewOrderUsingSOR should return the order's commission rates")
	}
}

func TestWebsocketSOROrderParams(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		arg  *WebsocketSOROrderRequest
		exp  websocketParams
		err  error
	}{
		{
			name: "every parameter",
			arg: &WebsocketSOROrderRequest{
				Symbol:                  currency.NewPairWithDelimiter("btc", "usdt", currency.DashDelimiter),
				Side:                    SideSell,
				Type:                    OrderTypeLimit,
				TimeInForce:             TimeInForceImmediateOrCancel,
				Price:                   123456789.12345678,
				Quantity:                0.00000001,
				NewClientOrderID:        "gct-sor",
				NewOrderResponseType:    NewOrderResponseTypeAcknowledgement,
				IcebergQuantity:         0.002,
				StrategyID:              math.MaxUint64,
				StrategyType:            1000000,
				SelfTradePreventionMode: SelfTradePreventionModeExpireBoth,
			},
			exp: websocketParams{
				"symbol": "BTCUSDT", "side": Side("SELL"), "type": OrderType("LIMIT"), "timeInForce": "IOC", "price": "123456789.12345678", "quantity": "0.00000001",
				"newClientOrderId": "gct-sor", "newOrderRespType": "ACK", "icebergQty": "0.002", "strategyId": uint64(math.MaxUint64), "strategyType": uint64(1000000), "selfTradePreventionMode": "EXPIRE_BOTH",
			},
		},
		{
			name: "required parameters alone",
			arg:  &WebsocketSOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeMarket, Quantity: 0.5},
			exp:  websocketParams{"symbol": "BTCUSDT", "side": Side("BUY"), "type": OrderType("MARKET"), "quantity": "0.5"},
		},
		{name: "nil request", err: common.ErrNilPointer},
		{name: "no side", arg: &WebsocketSOROrderRequest{Symbol: currency.NewBTCUSDT(), Type: OrderTypeMarket, Quantity: 0.5}, err: order.ErrSideIsInvalid},
		{name: "no type", arg: &WebsocketSOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Quantity: 0.5}, err: order.ErrTypeIsInvalid},
		{name: "no quantity", arg: &WebsocketSOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeMarket}, err: limits.ErrAmountBelowMin},
		{name: "negative quantity", arg: &WebsocketSOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeMarket, Quantity: -0.5}, err: limits.ErrAmountBelowMin},
		{name: "empty pair", arg: &WebsocketSOROrderRequest{Side: SideBuy, Type: OrderTypeMarket, Quantity: 0.5}, err: currency.ErrCurrencyPairEmpty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := e.wsSOROrderParams(tc.arg)
			require.ErrorIs(t, err, tc.err, "wsSOROrderParams must return the expected error")
			assert.Equal(t, tc.exp, got, "wsSOROrderParams should return the parameters set alone, and none with an error")
		})
	}
}

func TestWebsocketAccountCommissionRates(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketAccountCommissionRates(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "WebsocketAccountCommissionRates must reject an empty pair")

	ex := newWsAPITestExchange(t, true)
	got, err := ex.WebsocketAccountCommissionRates(t.Context(), currency.NewBTCUSDT())
	require.NoError(t, err, "WebsocketAccountCommissionRates must not error")
	if mockTests {
		exp := &WebsocketAccountCommissionResponse{
			Symbol: "BTCUSDT",
			StandardCommission: WebsocketAccountCommissionRates{
				Maker:  0.0000001,
				Taker:  0.0000002,
				Buyer:  0.0000003,
				Seller: 0.0000004,
			},
			SpecialCommission: WebsocketAccountCommissionRates{
				Maker:  0.01,
				Taker:  0.02,
				Buyer:  0.03,
				Seller: 0.04,
			},
			TaxCommission: WebsocketAccountCommissionRates{
				Maker:  0.00000112,
				Taker:  0.00000114,
				Buyer:  0.00000118,
				Seller: 0.00000116,
			},
			Discount: WebsocketCommissionDiscount{
				EnabledForAccount: true,
				EnabledForSymbol:  true,
				DiscountAsset:     currency.BNB,
				Discount:          0.75,
			},
		}
		assert.Equal(t, exp, got, "WebsocketAccountCommissionRates should return the commission rates")
	} else {
		assert.Equal(t, "BTCUSDT", got.Symbol, "WebsocketAccountCommissionRates should return the symbol's commission rates")
	}
}

func TestWebsocketQueryAccountOrderRateLimits(t *testing.T) {
	t.Parallel()
	ex := newWsAPITestExchange(t, true)
	got, err := ex.WebsocketQueryAccountOrderRateLimits(t.Context())
	require.NoError(t, err, "WebsocketQueryAccountOrderRateLimits must not error")
	if mockTests {
		exp := []WebsocketRateLimitResponse{
			{
				RateLimitType:  "ORDERS",
				Interval:       "SECOND",
				IntervalNumber: 10,
				Limit:          50,
				Count:          3,
			},
			{
				RateLimitType:  "ORDERS",
				Interval:       "DAY",
				IntervalNumber: 1,
				Limit:          160000,
				Count:          4043,
			},
		}
		assert.Equal(t, exp, got, "WebsocketQueryAccountOrderRateLimits should return the unfilled order counts")
	} else {
		assert.NotEmpty(t, got, "WebsocketQueryAccountOrderRateLimits should return the unfilled order counts")
	}
}

func TestGetWebsocketAccountInfo(t *testing.T) {
	t.Parallel()
	ex := newWsAPITestExchange(t, true)
	got, err := ex.GetWebsocketAccountInfo(t.Context(), true)
	require.NoError(t, err, "GetWebsocketAccountInfo must not error")
	if mockTests {
		assert.Equal(t, wsAPIFixtureResult[*AccountResponse](t, "account.status", 0), got, "GetWebsocketAccountInfo should return the account")
	} else {
		assert.NotNil(t, got, "GetWebsocketAccountInfo should return the account")
	}
}

func TestWebsocketQueryAccountOneCancelsTheOtherOrderHistory(t *testing.T) {
	t.Parallel()
	start, end := wsAPITimeRange()
	_, err := e.WebsocketQueryAccountOneCancelsTheOtherOrderHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketQueryAccountOneCancelsTheOtherOrderHistory must reject a nil request")
	_, err = e.WebsocketQueryAccountOneCancelsTheOtherOrderHistory(t.Context(), &WebsocketOrderListHistoryRequest{StartTime: end, EndTime: start})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "WebsocketQueryAccountOneCancelsTheOtherOrderHistory must reject a start time after the end time")

	ex := newWsAPITestExchange(t, true)
	got, err := ex.WebsocketQueryAccountOneCancelsTheOtherOrderHistory(t.Context(), &WebsocketOrderListHistoryRequest{StartTime: start, EndTime: end, Limit: 2})
	require.NoError(t, err, "WebsocketQueryAccountOneCancelsTheOtherOrderHistory must not error for a time range")
	if mockTests {
		assert.Equal(t, wsAPIFixtureResult[[]OneCancelsTheOtherOrderResponse](t, "allOrderLists", 0), got, "WebsocketQueryAccountOneCancelsTheOtherOrderHistory should return the order lists in the time range")
	}
	got, err = ex.WebsocketQueryAccountOneCancelsTheOtherOrderHistory(t.Context(), &WebsocketOrderListHistoryRequest{FromID: 1274512})
	require.NoError(t, err, "WebsocketQueryAccountOneCancelsTheOtherOrderHistory must not error from an order list ID")
	if mockTests {
		assert.Equal(t, wsAPIFixtureResult[[]OneCancelsTheOtherOrderResponse](t, "allOrderLists", 1), got, "WebsocketQueryAccountOneCancelsTheOtherOrderHistory should return the order lists from the ID")
	}
}

func TestWebsocketQueryAccountOrderHistory(t *testing.T) {
	t.Parallel()
	start, end := wsAPITimeRange()
	_, err := e.WebsocketQueryAccountOrderHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketQueryAccountOrderHistory must reject a nil request")
	_, err = e.WebsocketQueryAccountOrderHistory(t.Context(), &WebsocketOrderHistoryRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "WebsocketQueryAccountOrderHistory must reject an empty pair")
	_, err = e.WebsocketQueryAccountOrderHistory(t.Context(), &WebsocketOrderHistoryRequest{Symbol: currency.NewBTCUSDT(), StartTime: end, EndTime: start})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "WebsocketQueryAccountOrderHistory must reject a start time after the end time")

	ex := newWsAPITestExchange(t, true)
	got, err := ex.WebsocketQueryAccountOrderHistory(t.Context(), &WebsocketOrderHistoryRequest{Symbol: currency.NewBTCUSDT(), OrderID: 12569099453, Limit: 2})
	require.NoError(t, err, "WebsocketQueryAccountOrderHistory must not error from an order ID")
	if mockTests {
		assert.Equal(t, wsAPIFixtureResult[[]TradeOrderResponse](t, "allOrders", 0), got, "WebsocketQueryAccountOrderHistory should return the orders from the ID")
	}
	got, err = ex.WebsocketQueryAccountOrderHistory(t.Context(), &WebsocketOrderHistoryRequest{Symbol: currency.NewBTCUSDT(), StartTime: start, EndTime: end})
	require.NoError(t, err, "WebsocketQueryAccountOrderHistory must not error for a time range")
	if mockTests {
		assert.Equal(t, wsAPIFixtureResult[[]TradeOrderResponse](t, "allOrders", 1), got, "WebsocketQueryAccountOrderHistory should return the orders in the time range")
	}
}

func TestWebsocketAccountAllocation(t *testing.T) {
	t.Parallel()
	start, end := wsAPITimeRange()
	_, err := e.WebsocketAccountAllocation(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketAccountAllocation must reject a nil request")
	_, err = e.WebsocketAccountAllocation(t.Context(), &WebsocketAllocationsRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "WebsocketAccountAllocation must reject an empty pair")
	_, err = e.WebsocketAccountAllocation(t.Context(), &WebsocketAllocationsRequest{Symbol: currency.NewBTCUSDT(), StartTime: end, EndTime: start})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "WebsocketAccountAllocation must reject a start time after the end time")

	ex := newWsAPITestExchange(t, true)
	got, err := ex.WebsocketAccountAllocation(t.Context(), &WebsocketAllocationsRequest{Symbol: currency.NewBTCUSDT(), StartTime: start, EndTime: end, Limit: 2})
	require.NoError(t, err, "WebsocketAccountAllocation must not error for a time range")
	if mockTests {
		exp := []WebsocketAllocationResponse{
			{
				Symbol:          "BTCUSDT",
				AllocationID:    1,
				AllocationType:  "SOR",
				OrderID:         500,
				OrderListID:     -1,
				Price:           1,
				Quantity:        0.1,
				QuoteQuantity:   0.1,
				Commission:      0.0000001,
				CommissionAsset: currency.BTC,
				Time:            types.Time(time.UnixMilli(1687319487614)),
				IsBuyer:         true,
				IsMaker:         true,
				IsAllocator:     true,
			},
		}
		assert.Equal(t, exp, got, "WebsocketAccountAllocation should return the allocations in the time range")
		got, err = ex.WebsocketAccountAllocation(t.Context(), &WebsocketAllocationsRequest{Symbol: currency.NewBTCUSDT(), OrderID: 500, FromAllocationID: 1})
		require.NoError(t, err, "WebsocketAccountAllocation must not error for an order")
		assert.Equal(t, exp, got, "WebsocketAccountAllocation should return the order's allocations")
	}
}

func TestWebsocketAccountPreventedMatches(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketAccountPreventedMatches(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketAccountPreventedMatches must reject a nil request")
	_, err = e.WebsocketAccountPreventedMatches(t.Context(), &WebsocketPreventedMatchesRequest{Symbol: currency.NewBTCUSDT()})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "WebsocketAccountPreventedMatches must require a prevented match ID or an order ID")
	_, err = e.WebsocketAccountPreventedMatches(t.Context(), &WebsocketPreventedMatchesRequest{PreventedMatchID: 1})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "WebsocketAccountPreventedMatches must reject an empty pair")

	ex := newWsAPITestExchange(t, true)
	got, err := ex.WebsocketAccountPreventedMatches(t.Context(), &WebsocketPreventedMatchesRequest{Symbol: currency.NewBTCUSDT(), PreventedMatchID: 1})
	require.NoError(t, err, "WebsocketAccountPreventedMatches must not error for a prevented match ID")
	if mockTests {
		exp := []WebsocketPreventedMatchResponse{
			{
				Symbol:                  "BTCUSDT",
				PreventedMatchID:        1,
				TakerOrderID:            5,
				MakerSymbol:             "BTCUSDT",
				MakerOrderID:            3,
				TradeGroupID:            1,
				SelfTradePreventionMode: "EXPIRE_MAKER",
				Price:                   1.1,
				MakerPreventedQuantity:  1.3,
				TransactTime:            types.Time(time.UnixMilli(1669101687094)),
			},
		}
		assert.Equal(t, exp, got, "WebsocketAccountPreventedMatches should return the prevented match")
		got, err = ex.WebsocketAccountPreventedMatches(t.Context(), &WebsocketPreventedMatchesRequest{Symbol: currency.NewBTCUSDT(), OrderID: 5, FromPreventedMatchID: 1, Limit: 2})
		require.NoError(t, err, "WebsocketAccountPreventedMatches must not error for an order")
		assert.Equal(t, exp, got, "WebsocketAccountPreventedMatches should return the order's prevented matches")

		t.Run("match expiring both orders of an account in no trade group", func(t *testing.T) {
			t.Parallel()
			ex := newWsAPITestExchange(t, true)
			got, err := ex.WebsocketAccountPreventedMatches(t.Context(), &WebsocketPreventedMatchesRequest{Symbol: currency.NewBTCUSDT(), PreventedMatchID: 2})
			require.NoError(t, err, "WebsocketAccountPreventedMatches must not error for an account in no trade group")
			exp := []WebsocketPreventedMatchResponse{
				{
					Symbol:                  "BTCUSDT",
					PreventedMatchID:        2,
					TakerOrderID:            5,
					MakerSymbol:             "BTCUSDT",
					MakerOrderID:            3,
					TradeGroupID:            -1,
					SelfTradePreventionMode: "EXPIRE_BOTH",
					Price:                   1.1,
					TakerPreventedQuantity:  0.7,
					MakerPreventedQuantity:  1.3,
					TransactTime:            types.Time(time.UnixMilli(1669101687094)),
				},
			}
			assert.Equal(t, exp, got, "WebsocketAccountPreventedMatches should decode every field of a match expiring both orders")
		})
	}
}

func TestWebsocketAccountTradeHistory(t *testing.T) {
	t.Parallel()
	start, end := wsAPITimeRange()
	_, err := e.WebsocketAccountTradeHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketAccountTradeHistory must reject a nil request")
	_, err = e.WebsocketAccountTradeHistory(t.Context(), &WebsocketAccountTradesRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "WebsocketAccountTradeHistory must reject an empty pair")
	_, err = e.WebsocketAccountTradeHistory(t.Context(), &WebsocketAccountTradesRequest{Symbol: currency.NewBTCUSDT(), StartTime: end, EndTime: start})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "WebsocketAccountTradeHistory must reject a start time after the end time")

	ex := newWsAPITestExchange(t, true)
	got, err := ex.WebsocketAccountTradeHistory(t.Context(), &WebsocketAccountTradesRequest{Symbol: currency.NewBTCUSDT(), OrderID: 12569099453, Limit: 2})
	require.NoError(t, err, "WebsocketAccountTradeHistory must not error for an order")
	if mockTests {
		exp := []WebsocketAccountTradeResponse{
			{
				Symbol:          "BTCUSDT",
				ID:              1650422481,
				OrderID:         12569099453,
				OrderListID:     -1,
				Price:           23416.1,
				Quantity:        0.00635,
				QuoteQuantity:   148.692235,
				Commission:      0.0000011,
				CommissionAsset: currency.BNB,
				Time:            types.Time(time.UnixMilli(1660801715793)),
				IsBuyer:         true,
				IsMaker:         true,
				IsBestMatch:     true,
			},
		}
		assert.Equal(t, exp, got, "WebsocketAccountTradeHistory should return the order's trades")
		got, err = ex.WebsocketAccountTradeHistory(t.Context(), &WebsocketAccountTradesRequest{Symbol: currency.NewBTCUSDT(), FromID: 1650422481})
		require.NoError(t, err, "WebsocketAccountTradeHistory must not error from a trade ID")
		assert.Equal(t, exp, got, "WebsocketAccountTradeHistory should return the trades from the ID")
	}
	got, err = ex.WebsocketAccountTradeHistory(t.Context(), &WebsocketAccountTradesRequest{Symbol: currency.NewBTCUSDT(), StartTime: start, EndTime: end})
	require.NoError(t, err, "WebsocketAccountTradeHistory must not error for a time range")
	if mockTests {
		assert.Empty(t, got, "WebsocketAccountTradeHistory should return no trades for a time range without any")
	}
}

func TestWebsocketCurrentOpenOneCancelsTheOtherOrders(t *testing.T) {
	t.Parallel()
	ex := newWsAPITestExchange(t, true)
	got, err := ex.WebsocketCurrentOpenOneCancelsTheOtherOrders(t.Context())
	require.NoError(t, err, "WebsocketCurrentOpenOneCancelsTheOtherOrders must not error")
	if mockTests {
		assert.Equal(t, wsAPIFixtureResult[[]OneCancelsTheOtherOrderResponse](t, "openOrderLists.status", 0), got, "WebsocketCurrentOpenOneCancelsTheOtherOrders should return the open order lists")
	}
}

func TestWebsocketCurrentOpenOrders(t *testing.T) {
	t.Parallel()
	ex := newWsAPITestExchange(t, true)
	got, err := ex.WebsocketCurrentOpenOrders(t.Context(), currency.NewBTCUSDT())
	require.NoError(t, err, "WebsocketCurrentOpenOrders must not error for a symbol")
	if mockTests {
		assert.Equal(t, wsAPIFixtureResult[[]TradeOrderResponse](t, "openOrders.status", 0), got, "WebsocketCurrentOpenOrders should return the symbol's open orders")
	}
	got, err = ex.WebsocketCurrentOpenOrders(t.Context(), currency.EMPTYPAIR)
	require.NoError(t, err, "WebsocketCurrentOpenOrders must not error for every symbol")
	if mockTests {
		assert.Equal(t, wsAPIFixtureResult[[]TradeOrderResponse](t, "openOrders.status", 1), got, "WebsocketCurrentOpenOrders should return every open order")
	}
}

func TestWebsocketCurrentOpenOrdersAtRate(t *testing.T) {
	t.Parallel()
	t.Run("symbol without a pair format", func(t *testing.T) {
		t.Parallel()
		result, err := new(Exchange).wsCurrentOpenOrdersAtRate(t.Context(), currency.NewBTCUSDT(), spotOpenOrdersAllRate)
		require.ErrorIs(t, err, currency.ErrPairManagerNotInitialised, "wsCurrentOpenOrdersAtRate must return the error formatting the symbol")
		assert.Nil(t, result, "wsCurrentOpenOrdersAtRate should return no orders")
	})

	// Listed with the greater symbol, ID and client order ID first, so that sorting a listing changes it
	const (
		ethOrder    = `{"symbol":"ETHUSDT","orderId":18446744073709551615,"orderListId":-1,"clientOrderId":"gct-3","price":"2700.00000001","side":"SELL","time":1744108000000}`
		btcOrder    = `{"symbol":"BTCUSDT","orderId":2,"orderListId":7,"clientOrderId":"gct-2","price":"123456789.12345678","executedQty":"0.00000001","status":"PARTIALLY_FILLED","side":"BUY","time":1744106000000}`
		oldBTCOrder = `{"symbol":"BTCUSDT","orderId":1,"orderListId":-1,"clientOrderId":"gct-1","price":"84000.00000000","side":"SELL","time":1744104000000}`
	)
	eth := TradeOrderResponse{Symbol: "ETHUSDT", OrderID: 18446744073709551615, OrderListID: -1, ClientOrderID: "gct-3", Price: 2700.00000001, Side: SideSell, Time: types.Time(time.UnixMilli(1744108000000))}
	btc := TradeOrderResponse{Symbol: "BTCUSDT", OrderID: 2, OrderListID: 7, ClientOrderID: "gct-2", Price: 123456789.12345678, ExecutedQuantity: 0.00000001, Status: "PARTIALLY_FILLED", Side: SideBuy, Time: types.Time(time.UnixMilli(1744106000000))}
	oldBTC := TradeOrderResponse{Symbol: "BTCUSDT", OrderID: 1, OrderListID: -1, ClientOrderID: "gct-1", Price: 84000, Side: SideSell, Time: types.Time(time.UnixMilli(1744104000000))}
	// WebsocketCurrentOpenOrders lists every symbol's orders on the IP pool, and a cancellation of every symbol's on the
	// cancel pool, while one symbol's listing always draws its own lighter weight
	for _, tc := range []struct {
		name                string
		symbol              currency.Pair
		allSymbols, drawsOn request.EndpointLimit
		params, result      string
		exp                 []TradeOrderResponse
	}{
		{"every symbol's", currency.EMPTYPAIR, spotOpenOrdersAllRate, spotOpenOrdersAllRate, "{}", "[" + ethOrder + "," + btcOrder + "," + oldBTCOrder + "]", []TradeOrderResponse{eth, btc, oldBTC}},
		{"every symbol's for a cancellation", currency.EMPTYPAIR, spotCancelAllListingRate, spotCancelAllListingRate, "{}", "[" + ethOrder + "," + btcOrder + "]", []TradeOrderResponse{eth, btc}},
		{"every symbol's with none open", currency.EMPTYPAIR, spotOpenOrdersAllRate, spotOpenOrdersAllRate, "{}", "[]", []TradeOrderResponse{}},
		{"a symbol's", currency.NewBTCUSDT(), spotOpenOrdersAllRate, spotOpenOrdersSpecificRate, `{"symbol":"BTCUSDT"}`, "[" + btcOrder + "," + oldBTCOrder + "]", []TradeOrderResponse{btc, oldBTC}},
		{"a symbol's for a cancellation", currency.NewPairWithDelimiter("eth", "usdt", currency.DashDelimiter), spotCancelAllListingRate, spotOpenOrdersSpecificRate, `{"symbol":"ETHUSDT"}`, "[" + ethOrder + "]", []TradeOrderResponse{eth}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newExactWebsocketAPIExchange(t, "openOrders.status "+tc.params, `"status":200,"result":`+tc.result)
			limitRequestsTo(t, ex, tc.drawsOn)
			result, err := ex.wsCurrentOpenOrdersAtRate(t.Context(), tc.symbol, tc.allSymbols)
			require.NoError(t, err, "wsCurrentOpenOrdersAtRate must not error")
			assert.Equal(t, tc.exp, result, "wsCurrentOpenOrdersAtRate should return each order in the order listed")
			assert.Equal(t, 1, sent(), "wsCurrentOpenOrdersAtRate should send one request")
		})
	}
	t.Run("a listing refused for its symbol", func(t *testing.T) {
		t.Parallel()
		ex, _ := newExactWebsocketAPIExchange(t, `openOrders.status {"symbol":"BTCUSDT"}`, `"status":400,"error":{"code":-1121,"msg":"Invalid symbol."}`)
		result, err := ex.wsCurrentOpenOrdersAtRate(t.Context(), currency.NewBTCUSDT(), spotOpenOrdersAllRate)
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "wsCurrentOpenOrdersAtRate must return the refusal")
		assert.Equal(t, &APIError{Code: -1121, Message: "Invalid symbol."}, apiErr, "wsCurrentOpenOrdersAtRate should return the refusal as sent")
		assert.ErrorIs(t, err, currency.ErrPairNotFound, "wsCurrentOpenOrdersAtRate should report the symbol as not found")
		assert.Nil(t, result, "wsCurrentOpenOrdersAtRate should return no orders")
	})
	t.Run("a cancelled listing", func(t *testing.T) {
		t.Parallel()
		ex, sent := newExactWebsocketAPIExchange(t, "openOrders.status {}", `"status":200,"result":[]`)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := ex.wsCurrentOpenOrdersAtRate(ctx, currency.EMPTYPAIR, spotOpenOrdersAllRate)
		require.ErrorIs(t, err, context.Canceled, "wsCurrentOpenOrdersAtRate must return the cancellation")
		assert.Zero(t, sent(), "wsCurrentOpenOrdersAtRate should send no request")
	})

	for i, tc := range []struct {
		name       string
		symbol     currency.Pair
		allSymbols request.EndpointLimit
	}{
		{"a symbol's, mocked or live", currency.NewBTCUSDT(), spotOpenOrdersAllRate},
		{"every symbol's, mocked or live", currency.EMPTYPAIR, spotCancelAllListingRate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newWsAPITestExchange(t, true)
			result, err := ex.wsCurrentOpenOrdersAtRate(t.Context(), tc.symbol, tc.allSymbols)
			require.NoError(t, err, "wsCurrentOpenOrdersAtRate must not error")
			if mockTests {
				assert.Equal(t, wsAPIFixtureResult[[]TradeOrderResponse](t, "openOrders.status", i), result, "wsCurrentOpenOrdersAtRate should decode every field")
				return
			}
			assert.NotNil(t, result, "wsCurrentOpenOrdersAtRate should return the open orders")
		})
	}
}

func TestWebsocketQueryOneCancelsTheOtherOrder(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketQueryOneCancelsTheOtherOrder(t.Context(), 0, "")
	require.ErrorIs(t, err, errOrderListIDRequired, "WebsocketQueryOneCancelsTheOtherOrder must require an order list ID or client order list ID")

	ex := newWsAPITestExchange(t, true)
	got, err := ex.WebsocketQueryOneCancelsTheOtherOrder(t.Context(), 1274512, "")
	require.NoError(t, err, "WebsocketQueryOneCancelsTheOtherOrder must not error for an order list ID")
	if mockTests {
		assert.Equal(t, wsAPIFixtureResult[*OneCancelsTheOtherOrderResponse](t, "orderList.status", 0), got, "WebsocketQueryOneCancelsTheOtherOrder should return the order list")
		got, err = ex.WebsocketQueryOneCancelsTheOtherOrder(t.Context(), 0, "08985fedd9ea2cf6b28996")
		require.NoError(t, err, "WebsocketQueryOneCancelsTheOtherOrder must not error for a client order list ID")
		assert.Equal(t, wsAPIFixtureResult[*OneCancelsTheOtherOrderResponse](t, "orderList.status", 1), got, "WebsocketQueryOneCancelsTheOtherOrder should return the order list")
	}
}

func TestWebsocketQueryOneCancelsTheOtherOrderAtRate(t *testing.T) {
	t.Parallel()
	t.Run("neither ID", func(t *testing.T) {
		t.Parallel()
		result, err := new(Exchange).wsQueryOneCancelsTheOtherOrderAtRate(t.Context(), 0, "", getOneCancelsTheOtherListRate)
		require.ErrorIs(t, err, errOrderListIDRequired, "wsQueryOneCancelsTheOtherOrderAtRate must require an ID")
		assert.Nil(t, result, "wsQueryOneCancelsTheOtherOrderAtRate should return no order list")
	})

	// WebsocketQueryOneCancelsTheOtherOrder looks a list up on the IP pool, and an untyped cancellation on the cancel pool
	for _, tc := range []struct {
		name              string
		orderListID       uint64
		listClientOrderID string
		limit             request.EndpointLimit
		params            string
	}{
		{"order list ID", 27, "", getOneCancelsTheOtherListRate, `{"orderListId":27}`},
		{"order list ID for a cancellation", 27, "", spotCancelLookupRate, `{"orderListId":27}`},
		{"largest order list ID", 18446744073709551615, "", getOneCancelsTheOtherListRate, `{"orderListId":18446744073709551615}`},
		{"list client order ID", 0, "gct-list-1", getOneCancelsTheOtherListRate, `{"origClientOrderId":"gct-list-1"}`},
		{"list client order ID for a cancellation", 0, "gct-list-1", spotCancelLookupRate, `{"origClientOrderId":"gct-list-1"}`},
		{"both IDs", 27, "gct-list-1", getOneCancelsTheOtherListRate, `{"orderListId":27,"origClientOrderId":"gct-list-1"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exp := &OneCancelsTheOtherOrderResponse{
				OrderListID: 27, ContingencyType: "OCO", ListStatusType: "EXEC_STARTED", ListOrderStatus: "EXECUTING",
				ListClientOrderID: "gct-list-1", TransactionTime: types.Time(time.UnixMilli(1565245913483)), Symbol: "LTCBTC",
				Orders: []OrderListOrder{{Symbol: "LTCBTC", OrderID: 5, ClientOrderID: "gct-take"}, {Symbol: "LTCBTC", OrderID: 4, ClientOrderID: "gct-stop"}},
			}
			if tc.orderListID != 0 {
				exp.OrderListID = tc.orderListID
			}
			reply := `"status":200,"result":{"orderListId":` + strconv.FormatUint(exp.OrderListID, 10) + `,"contingencyType":"OCO","listStatusType":"EXEC_STARTED","listOrderStatus":"EXECUTING","listClientOrderId":"gct-list-1","transactionTime":1565245913483,"symbol":"LTCBTC","orders":[{"symbol":"LTCBTC","orderId":5,"clientOrderId":"gct-take"},{"symbol":"LTCBTC","orderId":4,"clientOrderId":"gct-stop"}]}`
			ex, sent := newExactWebsocketAPIExchange(t, "orderList.status "+tc.params, reply)
			limitRequestsTo(t, ex, tc.limit)
			result, err := ex.wsQueryOneCancelsTheOtherOrderAtRate(t.Context(), tc.orderListID, tc.listClientOrderID, tc.limit)
			require.NoError(t, err, "wsQueryOneCancelsTheOtherOrderAtRate must not error")
			assert.Equal(t, exp, result, "wsQueryOneCancelsTheOtherOrderAtRate should return the order list asked for")
			assert.Equal(t, 1, sent(), "wsQueryOneCancelsTheOtherOrderAtRate should send one request")
		})
	}
	t.Run("a lookup refused for its timestamp", func(t *testing.T) {
		t.Parallel()
		ex, _ := newExactWebsocketAPIExchange(t, `orderList.status {"orderListId":1}`, `"status":400,"error":{"code":-1021,"msg":"Timestamp for this request is outside of the recvWindow."}`)
		result, err := ex.wsQueryOneCancelsTheOtherOrderAtRate(t.Context(), 1, "", getOneCancelsTheOtherListRate)
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "wsQueryOneCancelsTheOtherOrderAtRate must return the refusal")
		assert.Equal(t, &APIError{Code: -1021, Message: "Timestamp for this request is outside of the recvWindow."}, apiErr, "wsQueryOneCancelsTheOtherOrderAtRate should return the refusal as sent")
		assert.Nil(t, result, "wsQueryOneCancelsTheOtherOrderAtRate should return no order list")
	})
	t.Run("a cancelled lookup", func(t *testing.T) {
		t.Parallel()
		ex, sent := newExactWebsocketAPIExchange(t, `orderList.status {"orderListId":27}`, `"status":200,"result":{"orderListId":27}`)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := ex.wsQueryOneCancelsTheOtherOrderAtRate(ctx, 27, "", getOneCancelsTheOtherListRate)
		require.ErrorIs(t, err, context.Canceled, "wsQueryOneCancelsTheOtherOrderAtRate must return the cancellation")
		assert.Zero(t, sent(), "wsQueryOneCancelsTheOtherOrderAtRate should send no request")
	})

	t.Run("mocked or live", func(t *testing.T) {
		t.Parallel()
		ex := newWsAPITestExchange(t, true)
		if mockTests {
			result, err := ex.wsQueryOneCancelsTheOtherOrderAtRate(t.Context(), 1274512, "", spotCancelLookupRate)
			require.NoError(t, err, "wsQueryOneCancelsTheOtherOrderAtRate must not error")
			assert.Equal(t, wsAPIFixtureResult[*OneCancelsTheOtherOrderResponse](t, "orderList.status", 0), result, "wsQueryOneCancelsTheOtherOrderAtRate should decode every field")
			return
		}
		// liveTestOrderListID is the order list ID of a spot order list of the account's. Please supply your own for live
		// testing
		liveTestOrderListID := uint64(0)
		if liveTestOrderListID == 0 {
			t.Skip("liveTestOrderListID names no order list of the account's to look up")
		}
		result, err := ex.wsQueryOneCancelsTheOtherOrderAtRate(t.Context(), liveTestOrderListID, "", spotCancelLookupRate)
		require.NoError(t, err, "wsQueryOneCancelsTheOtherOrderAtRate must not error")
		require.NotNil(t, result, "wsQueryOneCancelsTheOtherOrderAtRate must return the order list")
		assert.Equal(t, liveTestOrderListID, result.OrderListID, "wsQueryOneCancelsTheOtherOrderAtRate should return the order list asked for")
		assert.NotEmpty(t, result.Orders, "wsQueryOneCancelsTheOtherOrderAtRate should return the order list's orders")
	})
	t.Run("an order list Binance does not know", func(t *testing.T) {
		t.Parallel()
		result, err := newWsAPITestExchange(t, true).wsQueryOneCancelsTheOtherOrderAtRate(t.Context(), 12569099454, "", getOneCancelsTheOtherListRate)
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "wsQueryOneCancelsTheOtherOrderAtRate must return Binance's refusal")
		assert.Equalf(t, int64(-2011), apiErr.Code, "wsQueryOneCancelsTheOtherOrderAtRate should be refused for the unknown order list, not for the request: %s", apiErr)
		assert.Nil(t, result, "wsQueryOneCancelsTheOtherOrderAtRate should return no order list")
	})
}

func TestWebsocketQueryOrder(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketQueryOrder(t.Context(), currency.NewBTCUSDT(), 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "WebsocketQueryOrder must require an order ID or client order ID")
	_, err = e.WebsocketQueryOrder(t.Context(), currency.EMPTYPAIR, 12569099453, "")
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "WebsocketQueryOrder must reject an empty pair")

	ex := newWsAPITestExchange(t, true)
	got, err := ex.WebsocketQueryOrder(t.Context(), currency.NewBTCUSDT(), 12569099453, "4d96324ff9d44481926157")
	require.NoError(t, err, "WebsocketQueryOrder must not error")
	if mockTests {
		assert.Equal(t, wsAPIFixtureResult[*TradeOrderResponse](t, "order.status", 0), got, "WebsocketQueryOrder should return the order")
	}
}

func TestWebsocketQueryOrderAtRate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		symbol        currency.Pair
		orderID       uint64
		clientOrderID string
		err           error
	}{
		{"empty symbol", currency.EMPTYPAIR, 28, "gct-1", currency.ErrCurrencyPairEmpty},
		{"neither ID", currency.NewBTCUSDT(), 0, "", order.ErrOrderIDNotSet},
		{"symbol without a pair format", currency.NewBTCUSDT(), 28, "gct-1", currency.ErrPairManagerNotInitialised},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := new(Exchange).wsQueryOrderAtRate(t.Context(), tc.symbol, tc.orderID, tc.clientOrderID, spotOrderQueryRate)
			require.ErrorIs(t, err, tc.err, "wsQueryOrderAtRate must return the expected error")
			assert.Nil(t, result, "wsQueryOrderAtRate should return no order")
		})
	}

	// WebsocketQueryOrder looks an order up on the IP pool, and an untyped cancellation on the cancel pool
	for _, tc := range []struct {
		name          string
		symbol        currency.Pair
		orderID       uint64
		clientOrderID string
		limit         request.EndpointLimit
		params        string
	}{
		{"order ID", currency.NewBTCUSDT(), 28, "", spotOrderQueryRate, `{"orderId":28,"symbol":"BTCUSDT"}`},
		{"order ID for a cancellation", currency.NewBTCUSDT(), 28, "", spotCancelLookupRate, `{"orderId":28,"symbol":"BTCUSDT"}`},
		{"largest order ID", currency.NewBTCUSDT(), 18446744073709551615, "", spotOrderQueryRate, `{"orderId":18446744073709551615,"symbol":"BTCUSDT"}`},
		{"client order ID", currency.NewPairWithDelimiter("btc", "usdt", currency.DashDelimiter), 0, "gct-1", spotOrderQueryRate, `{"origClientOrderId":"gct-1","symbol":"BTCUSDT"}`},
		{"client order ID for a cancellation", currency.NewBTCUSDT(), 0, "gct-1", spotCancelLookupRate, `{"origClientOrderId":"gct-1","symbol":"BTCUSDT"}`},
		{"both IDs", currency.NewBTCUSDT(), 28, "gct-1", spotOrderQueryRate, `{"orderId":28,"origClientOrderId":"gct-1","symbol":"BTCUSDT"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exp := &TradeOrderResponse{
				Symbol: "BTCUSDT", OrderID: 28, OrderListID: 7, ClientOrderID: "gct-1", Price: 123456789.12345678, OriginalQuantity: 0.00000002,
				ExecutedQuantity: 0.00000001, Status: "PARTIALLY_FILLED", Side: SideSell, Time: types.Time(time.UnixMilli(1744106000123)),
			}
			if tc.orderID != 0 {
				exp.OrderID = tc.orderID
			}
			reply := `"status":200,"result":{"symbol":"BTCUSDT","orderId":` + strconv.FormatUint(exp.OrderID, 10) + `,"orderListId":7,"clientOrderId":"gct-1","price":"123456789.12345678","origQty":"0.00000002","executedQty":"0.00000001","status":"PARTIALLY_FILLED","side":"SELL","time":1744106000123}`
			ex, sent := newExactWebsocketAPIExchange(t, "order.status "+tc.params, reply)
			limitRequestsTo(t, ex, tc.limit)
			result, err := ex.wsQueryOrderAtRate(t.Context(), tc.symbol, tc.orderID, tc.clientOrderID, tc.limit)
			require.NoError(t, err, "wsQueryOrderAtRate must not error")
			assert.Equal(t, exp, result, "wsQueryOrderAtRate should return the order asked for")
			assert.Equal(t, 1, sent(), "wsQueryOrderAtRate should send one request")
		})
	}
	for _, tc := range []struct {
		name     string
		reply    string
		refusal  *APIError
		notFound bool
	}{
		{"an order refused as not existing", `"status":400,"error":{"code":-2013,"msg":"Order does not exist."}`, &APIError{Code: -2013, Message: "Order does not exist."}, true},
		{"a lookup refused for its timestamp", `"status":400,"error":{"code":-1021,"msg":"Timestamp for this request is outside of the recvWindow."}`, &APIError{Code: -1021, Message: "Timestamp for this request is outside of the recvWindow."}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, _ := newExactWebsocketAPIExchange(t, `order.status {"orderId":1,"symbol":"BTCUSDT"}`, tc.reply)
			result, err := ex.wsQueryOrderAtRate(t.Context(), currency.NewBTCUSDT(), 1, "", spotOrderQueryRate)
			var apiErr *APIError
			require.ErrorAs(t, err, &apiErr, "wsQueryOrderAtRate must return the refusal")
			assert.Equal(t, tc.refusal, apiErr, "wsQueryOrderAtRate should return the refusal as sent")
			if tc.notFound {
				assert.ErrorIs(t, err, order.ErrOrderNotFound, "wsQueryOrderAtRate should report the order as not found")
			} else {
				assert.NotErrorIs(t, err, order.ErrOrderNotFound, "wsQueryOrderAtRate should not report the order as not found")
			}
			assert.Nil(t, result, "wsQueryOrderAtRate should return no order")
		})
	}
	t.Run("a cancelled lookup", func(t *testing.T) {
		t.Parallel()
		ex, sent := newExactWebsocketAPIExchange(t, `order.status {"orderId":28,"symbol":"BTCUSDT"}`, `"status":200,"result":{"orderId":28}`)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := ex.wsQueryOrderAtRate(ctx, currency.NewBTCUSDT(), 28, "", spotOrderQueryRate)
		require.ErrorIs(t, err, context.Canceled, "wsQueryOrderAtRate must return the cancellation")
		assert.Zero(t, sent(), "wsQueryOrderAtRate should send no request")
	})

	t.Run("mocked or live", func(t *testing.T) {
		t.Parallel()
		ex := newWsAPITestExchange(t, true)
		if mockTests {
			result, err := ex.wsQueryOrderAtRate(t.Context(), currency.NewBTCUSDT(), 12569099460, "", spotCancelLookupRate)
			require.NoError(t, err, "wsQueryOrderAtRate must not error")
			assert.Equal(t, wsAPIFixtureResult[*TradeOrderResponse](t, "order.status", 1), result, "wsQueryOrderAtRate should decode every field")
			return
		}
		// liveTestOrderID is the order ID of a spot order of the account's on BTCUSDT. Please supply your own for live
		// testing
		liveTestOrderID := uint64(0)
		if liveTestOrderID == 0 {
			t.Skip("liveTestOrderID names no order of the account's to look up")
		}
		result, err := ex.wsQueryOrderAtRate(t.Context(), currency.NewBTCUSDT(), liveTestOrderID, "", spotCancelLookupRate)
		require.NoError(t, err, "wsQueryOrderAtRate must not error")
		require.NotNil(t, result, "wsQueryOrderAtRate must return the order")
		assert.Equal(t, liveTestOrderID, result.OrderID, "wsQueryOrderAtRate should return the order asked for")
		assert.NotEmpty(t, result.Status, "wsQueryOrderAtRate should return the order's status")
	})
	t.Run("an order Binance does not know", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("a stand-in case above refuses order ID 1 as Binance's error code table describes")
		}
		result, err := newWsAPITestExchange(t, true).wsQueryOrderAtRate(t.Context(), currency.NewBTCUSDT(), 1, "", spotOrderQueryRate)
		require.ErrorIs(t, err, order.ErrOrderNotFound, "wsQueryOrderAtRate must report the order as not found")
		assert.Nil(t, result, "wsQueryOrderAtRate should return no order")
	})
}

func TestWebsocketSubscribeUserDataStream(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketSubscribeUserDataStream(t.Context())
	require.ErrorIs(t, err, websocket.ErrNotConnected, "WebsocketSubscribeUserDataStream must error without a connection")

	ex := newWsAPITestExchange(t, true)
	got, err := ex.WebsocketSubscribeUserDataStream(t.Context())
	require.NoError(t, err, "WebsocketSubscribeUserDataStream must not error")
	if mockTests {
		exp := &WebsocketUserDataStreamSubscriptionResponse{
			SubscriptionID: 1,
		}
		assert.Equal(t, exp, got, "WebsocketSubscribeUserDataStream should return the subscription")
	}
	assert.Equal(t, map[uint64]asset.Item{got.SubscriptionID: asset.Spot}, userDataAssets(ex), "the subscription should deliver the spot account's events")

	t.Run("caller with an account of its own", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
		useMockWebsocket(t, ex, ex.spotWebsocketAPIConnectionSetup(ex.Config), wsAPIMock)
		require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
		var signer any
		ex.wsAPI.set(&answeredConnection{answer: func(_ context.Context, _ request.EndpointLimit, _, payload any) ([]byte, error) {
			if req, ok := payload.(*WebsocketAPIRequest); ok {
				signer = req.Params["apiKey"]
			}
			return []byte(`{"status":200,"result":{"subscriptionId":1}}`), nil
		}}, time.Minute)
		_, err := ex.WebsocketSubscribeUserDataStream(clientContexts["another account's credentials"](t.Context()))
		require.NoError(t, err, "WebsocketSubscribeUserDataStream must not error")
		assert.Equal(t, "other-key", signer, "the request should be signed for the caller's account")
	})
}

func TestSubscribeUserDataStream(t *testing.T) {
	t.Parallel()
	t.Run("spot account on a connection", func(t *testing.T) {
		t.Parallel()
		ex := newWsAPITestExchange(t, true)
		got, err := ex.subscribeUserDataStream(t.Context(), ex.wsAPI.get())
		require.NoError(t, err, "subscribeUserDataStream must not error")
		if mockTests {
			assert.Equal(t, &WebsocketUserDataStreamSubscriptionResponse{SubscriptionID: 1}, got, "subscribeUserDataStream should return the subscription")
		}
		assert.Equal(t, map[uint64]asset.Item{got.SubscriptionID: asset.Spot}, userDataAssets(ex), "the subscription should deliver the spot account's events")
	})

	t.Run("signed request on its rate limit", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
		if err := ex.EnableRateLimiter(); err != nil {
			require.ErrorIs(t, err, request.ErrRateLimiterAlreadyEnabled, "EnableRateLimiter must only fail for a rate limiter already enabled")
		}
		// The subscription's limit admits one request every 30 seconds, and no other limit is defined for one to draw on
		request.WithLimiter(request.RateLimitDefinitions{userDataStreamSubscribeRate: request.NewWeightedRateLimitByDuration(30 * time.Second)})(ex.Requester)
		ctx := request.WithDelayNotAllowed(t.Context())
		var requests []*WebsocketAPIRequest
		conn := &answeredConnection{answer: func(gotCtx context.Context, epl request.EndpointLimit, signature, payload any) ([]byte, error) {
			req, ok := payload.(*WebsocketAPIRequest)
			if !assert.True(t, ok, "subscribeUserDataStream should send a WebSocket API request") {
				return nil, websocket.ErrSignatureTimeout
			}
			requests = append(requests, req)
			assert.Equal(t, ctx, gotCtx, "subscribeUserDataStream should send its request with its caller's context")
			assert.Equal(t, wsConnectionMessageRate, epl, "subscribeUserDataStream should send the request on a limit its wait has not charged")
			assert.Equal(t, req.ID, signature, "subscribeUserDataStream should match the response by the request's ID")
			// The connection's reader records a subscription before it hands the response on
			response := fmt.Appendf(nil, `{"id":%q,"status":200,"result":{"subscriptionId":7}}`, req.ID)
			ex.userData.recordResponse(req.ID, response)
			return response, nil
		}}
		before := time.Now().Truncate(time.Millisecond)
		got, err := ex.subscribeUserDataStream(ctx, conn)
		require.NoError(t, err, "subscribeUserDataStream must charge its rate limit once")
		assert.Equal(t, &WebsocketUserDataStreamSubscriptionResponse{SubscriptionID: 7}, got, "subscribeUserDataStream should return the subscription")
		assert.Equal(t, map[uint64]asset.Item{7: asset.Spot}, userDataAssets(ex), "the request should be registered for the spot account before it is sent")
		require.Len(t, requests, 1, "subscribeUserDataStream must send one request")
		assert.Equal(t, "userDataStream.subscribe.signature", requests[0].Method, "subscribeUserDataStream should subscribe with a signature")
		timestamp, ok := requests[0].Params["timestamp"].(int64)
		require.True(t, ok, "timestamp must be an integer")
		assert.WithinRange(t, time.UnixMilli(timestamp), before, time.Now(), "timestamp should be the time of signing")
		signature := hmacSignature("mock-api-secret", "apiKey=mock-api-key&timestamp="+strconv.FormatInt(timestamp, 10))
		exp := map[string]any{"apiKey": "mock-api-key", "timestamp": timestamp, "signature": signature}
		assert.Equal(t, exp, requests[0].Params, "subscribeUserDataStream should send the signed parameters alone")

		got, err = ex.subscribeUserDataStream(ctx, conn)
		require.ErrorIs(t, err, request.ErrDelayNotAllowed, "subscribeUserDataStream must wait for its rate limit")
		assert.Nil(t, got, "subscribeUserDataStream should return no subscription with an error")
		assert.Len(t, requests, 1, "subscribeUserDataStream should not send a request its rate limit holds")
		assert.Empty(t, ex.userData.pending, "a request that was not sent should not be pending")

		// Binance rejects a timestamp older than recvWindow, which one taken before the wait could be by its end
		request.WithLimiter(request.RateLimitDefinitions{userDataStreamSubscribeRate: request.NewWeightedRateLimitByDuration(100 * time.Millisecond)})(ex.Requester)
		before = time.Now()
		require.NoError(t, ex.Requester.InitiateRateLimit(ctx, userDataStreamSubscribeRate), "InitiateRateLimit must admit one request at once")
		ctx = t.Context()
		_, err = ex.subscribeUserDataStream(ctx, conn)
		require.NoError(t, err, "subscribeUserDataStream must not error after waiting for its rate limit")
		require.Len(t, requests, 2, "subscribeUserDataStream must send the request once its wait ends")
		timestamp, ok = requests[1].Params["timestamp"].(int64)
		require.True(t, ok, "timestamp must be an integer")
		assert.Greater(t, time.UnixMilli(timestamp).Sub(before), 50*time.Millisecond, "subscribeUserDataStream should sign a request after its wait")
	})

	t.Run("records the account that signs the request", func(t *testing.T) {
		t.Parallel()
		signer := &accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"}
		other := &accounts.Credentials{Key: "other-key", Secret: "other-secret"}
		for name, inContext := range map[string]bool{"the configured account": false, "the context's account": true} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ex := newTestExchange(t)
				sharedtestvalues.SetTestCredentials(ex, signer)
				callerCtx := t.Context()
				if inContext {
					ex.SetCredentials(other)
					callerCtx = accounts.DeployCredentialsToContext(callerCtx, signer)
				}
				// The exchange's credentials change at the call's second look at them, or else while its request is answered
				change := sync.OnceFunc(func() { ex.SetCredentials(other) })
				conn := &answeredConnection{answer: func(_ context.Context, _ request.EndpointLimit, _, payload any) ([]byte, error) {
					req, ok := payload.(*WebsocketAPIRequest)
					if !assert.True(t, ok, "subscribeUserDataStream should send a WebSocket API request") {
						return nil, websocket.ErrSignatureTimeout
					}
					assert.Equal(t, signer.Key, req.Params["apiKey"], "the request should be signed by the account the call started with")
					change()
					response := fmt.Appendf(nil, `{"id":%q,"status":200,"result":{"subscriptionId":7}}`, req.ID)
					ex.userData.recordResponse(req.ID, response)
					return response, nil
				}}
				var lookups int
				ctx := credentialsWatchingContext{Context: callerCtx, onCredentials: func() {
					lookups++
					if lookups == 2 {
						change()
					}
				}}
				_, err := ex.subscribeUserDataStream(ctx, conn)
				require.NoError(t, err, "subscribeUserDataStream must not error")
				assert.Equal(t, map[uint64]assetAccount{7: {*signer, asset.Spot}}, ex.userData.subscriptions, "the subscription should be recorded for the account that signed its request")
			})
		}
	})

	for _, tc := range []struct {
		name string
		// response answers the request, which has none when it is empty
		response string
		creds    accounts.Credentials
		err      error
		sent     int
		// pending is the count of requests a late response would still record
		pending int
	}{
		{"rejection", `"status":400,"error":{"code":-2015,"msg":"Invalid API-key, IP, or permissions for action."}`, accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"}, errWebsocketAPIRequestFailed, 1, 0},
		{"null result", `"status":200,"result":null`, accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"}, common.ErrNoResponse, 1, 0},
		{"no response", "", accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"}, websocket.ErrSignatureTimeout, 1, 1},
		{"no credentials", `"status":200,"result":{"subscriptionId":7}`, accounts.Credentials{}, exchange.ErrCredentialsAreEmpty, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			ex.SkipAuthCheck = false
			sharedtestvalues.SetTestCredentials(ex, &tc.creds)
			var sent int
			conn := &answeredConnection{answer: func(_ context.Context, _ request.EndpointLimit, signature, _ any) ([]byte, error) {
				sent++
				id, ok := signature.(string)
				if !assert.True(t, ok, "subscribeUserDataStream should match the response by a request ID") || tc.response == "" {
					return nil, websocket.ErrSignatureTimeout
				}
				response := fmt.Appendf(nil, `{"id":%q,%s}`, id, tc.response)
				ex.userData.recordResponse(id, response)
				return response, nil
			}}
			got, err := ex.subscribeUserDataStream(t.Context(), conn)
			require.ErrorIs(t, err, tc.err, "subscribeUserDataStream must return the expected error")
			assert.Nil(t, got, "subscribeUserDataStream should return no subscription with an error")
			assert.Equal(t, tc.sent, sent, "subscribeUserDataStream should send a request it can sign once")
			assert.Empty(t, userDataAssets(ex), "a failed request should record no subscription")
			assert.Empty(t, ex.userData.awaiting, "a failed request should hold no retry back")
			assert.Len(t, ex.userData.pending, tc.pending, "a request without a response should stay pending alone, for a late one to record")
		})
	}
}

func TestWebsocketAPIConnectionDuringFlush(t *testing.T) {
	t.Parallel()
	// Order requests look the WebSocket API connection up each time, so the lookup must not wait while the websocket
	// manager holds its lock, as flushing does while it subscribes a connection
	ex := newTestExchange(t)
	ex.Config.ConnectionMonitorDelay = time.Hour
	ex.Websocket = sharedtestvalues.NewTestWebsocket()
	require.NoError(t, ex.Websocket.Setup(&websocket.ManagerSetup{
		ExchangeConfig:                         ex.Config,
		Features:                               &ex.Features.Supports.WebsocketCapabilities,
		UseMultiConnectionManagement:           true,
		MaxWebsocketSubscriptionsPerConnection: 1024,
	}), "Websocket Setup must not error")
	ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
	apiServer := httptest.NewTestServer(t, mockws.CurryWsMockUpgrader(t, wsAPIMock))
	apiServer.Start()
	api := ex.spotWebsocketAPIConnectionSetup(ex.Config)
	api.URL = "ws" + strings.TrimPrefix(apiServer.URL, "http")
	require.NoError(t, ex.Websocket.SetupNewConnection(api), "SetupNewConnection must not error")

	subscribing, release := make(chan struct{}), make(chan struct{})
	var subscribingOnce sync.Once
	streamsServer := httptest.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(tb testing.TB, msg []byte, w *gws.Conn) error {
		tb.Helper()
		var req WebsocketPayloadRequest
		require.NoError(tb, json.Unmarshal(msg, &req), "Unmarshal must not error")
		subscribingOnce.Do(func() { close(subscribing) })
		select {
		case <-release:
		case <-time.After(30 * time.Second):
		}
		return w.WriteMessage(gws.TextMessage, fmt.Appendf(nil, `{"result":null,"id":%q}`, req.ID))
	}))
	streamsServer.Start()
	var subscribe atomic.Bool
	streams := ex.spotStreamConnectionSetup(ex.Config)
	streams.URL = "ws" + strings.TrimPrefix(streamsServer.URL, "http")
	streams.GenerateSubscriptions = func(context.Context) (subscription.List, error) {
		if !subscribe.Load() {
			return subscription.List{}, nil
		}
		return subscription.List{{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}, QualifiedChannel: "btcusdt@ticker"}}, nil
	}
	require.NoError(t, ex.Websocket.SetupNewConnection(streams), "SetupNewConnection must not error")
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	t.Cleanup(func() {
		if ex.Websocket.IsConnected() {
			assert.NoError(t, ex.Websocket.Shutdown(), "Shutdown should not error")
		}
	})
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	require.True(t, ex.canUseWebsocketAPIForOrders(), "orders must use the connected WebSocket API")

	subscribe.Store(true)
	flushed := make(chan error, 1)
	go func() { flushed <- ex.Websocket.FlushChannels(t.Context()) }()
	select {
	case <-subscribing:
	case <-time.After(30 * time.Second):
		close(release)
		require.FailNow(t, "FlushChannels must subscribe the streams connection")
	}
	checked := make(chan bool, 1)
	go func() { checked <- ex.canUseWebsocketAPIForOrders() }()
	select {
	case ok := <-checked:
		assert.True(t, ok, "orders should keep using the WebSocket API while a connection subscribes")
	case <-time.After(ex.Config.WebsocketResponseMaxLimit / 2):
		// A check waiting on the lock would return once the subscription timed out, so this gives up well before then
		assert.Fail(t, "canUseWebsocketAPIForOrders should not wait on the websocket manager's lock")
	}
	close(release)
	select {
	case err := <-flushed:
		assert.NoError(t, err, "FlushChannels should not error")
	case <-time.After(30 * time.Second):
		assert.Fail(t, "FlushChannels should finish once the subscription is answered")
	}
}

// useAPIAndStreamWebsockets replaces the exchange's websocket connections with the WebSocket API at apiURL and a market
// data stream connection served by a mock, which the connection monitor does not reconnect within the test
func useAPIAndStreamWebsockets(tb testing.TB, ex *Exchange, apiURL string) {
	tb.Helper()
	ex.Config.ConnectionMonitorDelay = time.Hour
	ex.Websocket = sharedtestvalues.NewTestWebsocket()
	require.NoError(tb, ex.Websocket.Setup(&websocket.ManagerSetup{
		ExchangeConfig:                         ex.Config,
		Features:                               &ex.Features.Supports.WebsocketCapabilities,
		UseMultiConnectionManagement:           true,
		MaxWebsocketSubscriptionsPerConnection: 1024,
	}), "Websocket Setup must not error")
	api := ex.spotWebsocketAPIConnectionSetup(ex.Config)
	api.URL = apiURL
	require.NoError(tb, ex.Websocket.SetupNewConnection(api), "SetupNewConnection must not error")
	streamsServer := httptest.NewTestServer(tb, mockws.CurryWsMockUpgrader(tb, func(testing.TB, []byte, *gws.Conn) error { return nil }))
	streamsServer.Start()
	streams := ex.spotStreamConnectionSetup(ex.Config)
	streams.URL = "ws" + strings.TrimPrefix(streamsServer.URL, "http")
	streams.SubscriptionsNotRequired = true
	require.NoError(tb, ex.Websocket.SetupNewConnection(streams), "SetupNewConnection must not error")
	tb.Cleanup(func() { disableWebsocket(tb, ex) })
}

func TestWebsocketAPIOutageLeavesStreams(t *testing.T) {
	t.Parallel()
	// The WebSocket API is optional, so a WebSocket API host refusing connections leaves the market data streams up,
	// with orders going over REST
	ex := newTestExchange(t)
	// A closed server's port can go to the next listener, while port 1 is outside the ranges listeners get by default
	useAPIAndStreamWebsockets(t, ex, "ws://127.0.0.1:1")

	err := ex.Websocket.Connect(t.Context())
	require.Error(t, err, "Connect must report the WebSocket API outage")
	assert.Contains(t, err.Error(), "unable to connect to the WebSocket API", "Connect should report the WebSocket API's failure")
	require.True(t, ex.Websocket.IsConnected(), "the market data streams must stay connected")
	_, err = ex.Websocket.GetConnection(asset.Spot)
	assert.NoError(t, err, "the market data stream connection should be up")
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	assert.False(t, ex.IsAPIStreamConnected(), "the WebSocket API should not count as connected")
	assert.False(t, ex.canUseWebsocketAPIForOrders(), "orders should go over REST")
}

func TestClosedWebsocketAPIConnection(t *testing.T) {
	t.Parallel()
	// Shutting the websocket down closes each connection before the websocket counts as disconnected, so a request in
	// between must not be routed to the closed WebSocket API connection
	ex := newWsAPITestExchange(t, false)
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	require.True(t, ex.canUseWebsocketAPIForOrders(), "orders must use the connected WebSocket API")
	conn := ex.wsAPI.get()
	require.NotNil(t, conn, "the WebSocket API connection must be kept")
	require.NoError(t, conn.Shutdown(), "Shutdown must not error")
	require.True(t, ex.Websocket.IsConnected(), "the websocket must still count as connected")
	_, _, err := ex.acquireWebsocketAPIConnection()
	assert.ErrorIs(t, err, websocket.ErrNotConnected, "acquireWebsocketAPIConnection should not return a closed connection")
	assert.False(t, ex.canUseWebsocketAPIForOrders(), "orders should not use a closed WebSocket API connection")
	// A request refused for a closed connection is not left counted, which a server shutdown would wait out
	ex.Config.WebsocketResponseMaxLimit = time.Hour
	ex.wsAPI.set(conn, wsAPIResponseLimit(ex.Config))
	_, _, err = ex.acquireWebsocketAPIConnection()
	require.ErrorIs(t, err, websocket.ErrNotConnected, "acquireWebsocketAPIConnection must not return a closed connection")
	retired := make(chan struct{})
	wait := ex.wsAPI.retire(conn)
	go func() {
		wait()
		close(retired)
	}()
	select {
	case <-retired:
	case <-time.After(30 * time.Second):
		assert.Fail(t, "retire should not wait for a request refused for a closed connection")
	}
}

func TestIsAPIStreamConnected(t *testing.T) { //nolint:tparallel // The cases share the connected exchange in order
	t.Parallel()
	connected := newWsAPITestExchange(t, false)
	closed := newFakeRetryConnection()
	closed.connected.Store(false)
	// Each case follows another on the connected exchange, so it also checks that a state keeps nothing from the last
	for _, tc := range []struct {
		name    string
		ex      *Exchange
		conn    websocket.Connection
		retired bool
		exp     bool
	}{
		{"connection up", connected, newFakeRetryConnection(), false, true},
		{"websocket not connected", newTestExchange(t), newFakeRetryConnection(), false, false},
		{"no connection kept", connected, nil, false, false},
		{"connection retired", connected, newFakeRetryConnection(), true, false},
		{"connection closed", connected, closed, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.ex.wsAPI.set(tc.conn, 30*time.Second)
			if tc.retired {
				tc.ex.wsAPI.retire(tc.conn)
			}
			assert.Equal(t, tc.exp, tc.ex.IsAPIStreamConnected(), "IsAPIStreamConnected should report whether the WebSocket API takes requests")
			start := time.Now()
			tc.ex.wsAPI.retire(tc.conn)()
			assert.Less(t, time.Since(start), 30*time.Second, "IsAPIStreamConnected should leave no request in flight for a retirement to wait on")
		})
	}
}

func TestAcquireWebsocketAPIConnection(t *testing.T) { //nolint:tparallel // The cases share the connected exchange in order
	t.Parallel()
	connected := newWsAPITestExchange(t, false)
	closed := newFakeRetryConnection()
	closed.connected.Store(false)
	// Each case follows another on the connected exchange, so it also checks that a state keeps nothing from the last
	for _, tc := range []struct {
		name    string
		ex      *Exchange
		conn    websocket.Connection
		retired bool
		err     string
	}{
		{"websocket not connected", newTestExchange(t), newFakeRetryConnection(), false, websocket.ErrNotConnected.Error()},
		{"no connection kept", connected, nil, false, websocket.ErrNotConnected.Error() + ": Spot-Websocket-API"},
		{"connection retired", connected, newFakeRetryConnection(), true, websocket.ErrNotConnected.Error() + ": Spot-Websocket-API"},
		{"connection closed", connected, closed, false, websocket.ErrNotConnected.Error() + ": Spot-Websocket-API"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.ex.wsAPI.set(tc.conn, 30*time.Second)
			if tc.retired {
				tc.ex.wsAPI.retire(tc.conn)
			}
			conn, release, err := tc.ex.acquireWebsocketAPIConnection()
			require.ErrorIs(t, err, websocket.ErrNotConnected, "acquireWebsocketAPIConnection must refuse a connection that takes no requests")
			assert.EqualError(t, err, tc.err, "acquireWebsocketAPIConnection should name the connection that is down")
			assert.Nil(t, conn, "acquireWebsocketAPIConnection should return no connection with an error")
			assert.Nil(t, release, "acquireWebsocketAPIConnection should return nothing to release with an error")
			start := time.Now()
			tc.ex.wsAPI.retire(tc.conn)()
			assert.Less(t, time.Since(start), 30*time.Second, "a refused request should not be left in flight for a retirement to wait on")
		})
	}

	for _, tc := range []struct {
		name string
		conn websocket.Connection
	}{
		{"connection up", newFakeRetryConnection()},
		{"connection that cannot tell whether it is up", &keptConnection{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			connected.wsAPI.set(tc.conn, time.Hour)
			conn, release, err := connected.acquireWebsocketAPIConnection()
			require.NoError(t, err, "acquireWebsocketAPIConnection must not error")
			assert.Same(t, tc.conn, conn, "acquireWebsocketAPIConnection should return the kept connection")
			// A retirement waits for the requests in flight
			assertWaitsFor(t, release, connected.wsAPI.retire(tc.conn))
		})
	}
}

func TestIsConnected(t *testing.T) {
	t.Parallel()
	conn := newFakeRetryConnection()
	assert.True(t, isConnected(conn), "isConnected should report a connection that is up")
	conn.connected.Store(false)
	assert.False(t, isConnected(conn), "isConnected should report a connection that has gone down")
	assert.True(t, isConnected(&keptConnection{}), "isConnected should take a connection that cannot tell as up")
}

func TestOrdersSkipReconnectingWebsocketAPI(t *testing.T) {
	t.Parallel()
	// An order may be time sensitive, so while the WebSocket API connects again it is refused at once rather than held
	// for the new connection, and the wrapper sends it over REST
	var restOrders atomic.Int32
	ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/order" {
			http.NotFound(w, r)
			return
		}
		restOrders.Add(1)
		assert.Equal(t, http.MethodPost, r.Method, "the order should be placed over REST")
		_, err := w.Write([]byte(`{"symbol":"BTCUSDT","orderId":123,"clientOrderId":"rest-order","transactTime":1700000000000,"price":"0","origQty":"1","executedQty":"1","cummulativeQuoteQty":"100","status":"FILLED","timeInForce":"GTC","type":"MARKET","side":"BUY","fills":[]}`))
		assert.NoError(t, err, "Write should not error")
	})
	// The WebSocket API mock checks signatures made with its own credentials
	ex.SetCredentials(&accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
	var dialOnce sync.Once
	var dials atomic.Int32
	redialling, release := make(chan struct{}), make(chan struct{})
	upgrade := mockws.CurryWsMockUpgrader(t, wsAPIMock)
	apiServer := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if dials.Add(1) > 1 {
			dialOnce.Do(func() { close(redialling) })
			<-release
		}
		upgrade(w, r)
	}))
	apiServer.Start()
	useAPIAndStreamWebsockets(t, ex, "ws"+strings.TrimPrefix(apiServer.URL, "http"))
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	require.True(t, ex.canUseWebsocketAPIForOrders(), "orders must use the connected WebSocket API")

	require.NoError(t, ex.Websocket.Shutdown(), "Shutdown must not error")
	connected := make(chan error, 1)
	go func() { connected <- ex.Websocket.Connect(t.Context()) }()
	select {
	case <-redialling:
	case <-time.After(30 * time.Second):
		close(release)
		require.FailNow(t, "the WebSocket API must be dialled again")
	}
	// Every call runs off the test goroutine, so a regression that waits for the connection fails here instead of
	// holding the test until the WebSocket API answers, which it only does once released
	placed := make(chan error, 1)
	go func() {
		_, err := ex.WebsocketPlaceNewOrder(t.Context(), &WebsocketPlaceOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeMarket, Quantity: 1})
		placed <- err
	}()
	routed := make(chan bool, 1)
	go func() { routed <- ex.canUseWebsocketAPIForOrders() }()
	submitted := make(chan error, 1)
	go func() {
		_, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, AssetType: asset.Spot, Pair: currency.NewBTCUSDT(), Type: order.Market, Side: order.Buy, Amount: 1, ClientOrderID: "rest-order"})
		submitted <- err
	}()
	select {
	case err := <-placed:
		assert.ErrorIs(t, err, websocket.ErrNotConnected, "an order sent while the WebSocket API reconnects should be refused")
	case <-time.After(5 * time.Second):
		assert.Fail(t, "an order should not wait for the WebSocket API to reconnect")
	}
	select {
	case useWebsocketAPI := <-routed:
		assert.False(t, useWebsocketAPI, "orders should go over REST while the WebSocket API reconnects")
	case <-time.After(5 * time.Second):
		assert.Fail(t, "canUseWebsocketAPIForOrders should not wait for the WebSocket API to reconnect")
	}
	select {
	case err := <-submitted:
		assert.NoError(t, err, "SubmitOrder should place the order over REST while the WebSocket API reconnects")
	case <-time.After(5 * time.Second):
		assert.Fail(t, "SubmitOrder should not wait for the WebSocket API to reconnect")
	}
	assert.Equal(t, int32(1), restOrders.Load(), "SubmitOrder should send the order over REST once")
	close(release)
	select {
	case err := <-connected:
		require.NoError(t, err, "Connect must not error once the WebSocket API answers")
	case <-time.After(30 * time.Second):
		require.FailNow(t, "Connect must return once the WebSocket API answers")
	}
	assert.True(t, ex.canUseWebsocketAPIForOrders(), "orders should use the WebSocket API once it has reconnected")
}

func TestSpotWebsocketAPIConnectionSetup(t *testing.T) { //nolint:tparallel // The cases share ex in order
	t.Parallel()
	ex := newTestExchange(t)
	// The cases share ex in order, so each also checks that a setup keeps nothing from the last
	for _, tc := range []struct {
		configured, exp time.Duration
	}{
		{config.DefaultWebsocketResponseMaxLimit, 11 * time.Second},
		{20 * time.Second, 20 * time.Second},
	} {
		t.Run(tc.configured.String(), func(t *testing.T) {
			setup := ex.spotWebsocketAPIConnectionSetup(&config.Exchange{WebsocketResponseMaxLimit: tc.configured})
			assert.Equalf(t, tc.exp, setup.ResponseMaxLimit, "spotWebsocketAPIConnectionSetup should await a response beyond Binance's 10 second processing timeout with %s configured", tc.configured)
		})
	}
}

func TestWebsocketAPIResponseLimit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		configured, exp time.Duration
	}{
		{0, 11 * time.Second},
		{11*time.Second - time.Nanosecond, 11 * time.Second},
		{11 * time.Second, 11 * time.Second},
		{11*time.Second + time.Nanosecond, 11*time.Second + time.Nanosecond},
		{20 * time.Second, 20 * time.Second},
	} {
		t.Run(tc.configured.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, wsAPIResponseLimit(&config.Exchange{WebsocketResponseMaxLimit: tc.configured}), "wsAPIResponseLimit should be the configured limit, raised to outlast Binance's 10 second processing timeout")
		})
	}
}

func TestWebsocketAuthenticateAPI(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		margin bool
	}{
		{"with credentials", true},
		{"with credentials and margin disabled", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
			require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Margin, tc.margin), "SetAssetEnabled must not error")
			setup := ex.spotWebsocketAPIConnectionSetup(ex.Config)
			if mockTests {
				useMockWebsocket(t, ex, setup, wsAPIMock)
			} else {
				useWebsocket(t, ex, setup)
			}
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
			if mockTests {
				assert.Equal(t, map[uint64]asset.Item{1: asset.Spot}, userDataAssets(ex), "Authenticate should subscribe to the spot account's User Data Stream alone, as margin's has its own connection")
			} else {
				assert.Equal(t, []asset.Item{asset.Spot}, slices.Collect(maps.Values(userDataAssets(ex))), "Authenticate should subscribe to the spot account's User Data Stream alone, as margin's has its own connection")
			}
		})
	}

	ex := newTestExchange(t)
	ex.SkipAuthCheck = false
	ex.API.AuthenticatedSupport = true
	ex.SetCredentials(&accounts.Credentials{})
	useMockWebsocket(t, ex, ex.spotWebsocketAPIConnectionSetup(ex.Config), wsAPIMock)
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error when the User Data Streams are unavailable")
	assert.True(t, ex.IsAPIStreamConnected(), "the WebSocket API should stay connected without User Data Streams")
	assert.Empty(t, userDataAssets(ex), "Authenticate should not record failed subscriptions")
	payloads := relayedPayloads(ex)
	require.Len(t, payloads, 1, "relay must hold the spot User Data Stream error alone, as margin's stream has its own connection")
	err, ok := payloads[0].(error)
	require.True(t, ok, "relay must hold an error")
	assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "the spot User Data Stream error should be the missing credentials")
	assert.ErrorContains(t, err, asset.Spot.String(), "the error should name spot")

	for _, tc := range []struct {
		name   string
		margin bool
	}{
		{"spot disabled", true},
		{"spot and margin disabled", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Spot, false), "SetAssetEnabled must not error")
			require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Margin, tc.margin), "SetAssetEnabled must not error")
			require.NoError(t, ex.WebsocketAuthenticateAPI(t.Context(), failingSendConnection{}), "WebsocketAuthenticateAPI must not error with spot disabled")
			assert.Empty(t, userDataAssets(ex), "WebsocketAuthenticateAPI should subscribe nothing with spot disabled, as margin's stream has its own connection")
			assert.Empty(t, relayedPayloads(ex), "WebsocketAuthenticateAPI should send no subscription request with spot disabled")
		})
	}

	const unconfigured = "another account's credentials and no configured account"
	clients := maps.Clone(clientContexts)
	clients[unconfigured] = clientContexts["another account's credentials"]
	for name, enabledWith := range clients {
		t.Run("enabled with "+name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			ex.SkipAuthCheck = false
			account := &accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"}
			sharedtestvalues.SetTestCredentials(ex, account)
			if name == unconfigured {
				ex.SetCredentials(nil)
				account = &accounts.Credentials{Key: "other-key", Secret: "other-secret"}
			}
			ex.userDataRetry.delay = time.Millisecond
			// The first subscription is refused, so that the second is its retry's, and the third follows the stream's end
			signers := make(chan string, 3)
			useMockWebsocket(t, ex, ex.spotWebsocketAPIConnectionSetup(ex.Config), func(tb testing.TB, msg []byte, w *gws.Conn) error {
				tb.Helper()
				var req struct {
					ID     string `json:"id"`
					Params struct {
						APIKey string `json:"apiKey"`
					} `json:"params"`
				}
				if err := json.Unmarshal(msg, &req); err != nil {
					return err
				}
				signers <- req.Params.APIKey
				if len(signers) == 1 {
					return w.WriteMessage(gws.TextMessage, fmt.Appendf(nil, `{"id":%q,"status":400,"error":{"code":-1001,"msg":"Internal error"}}`, req.ID))
				}
				return w.WriteMessage(gws.TextMessage, fmt.Appendf(nil, `{"id":%q,"status":200,"result":{"subscriptionId":%d}}`, req.ID, len(signers)))
			})
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			ctx := enabledWith(t.Context())
			require.NoError(t, ex.Websocket.Connect(ctx), "Connect must not error")
			subscribed := func(id uint64) func() bool {
				return func() bool { return maps.Equal(userDataAssets(ex), map[uint64]asset.Item{id: asset.Spot}) }
			}
			require.Eventually(t, subscribed(2), 30*time.Second, time.Millisecond, "the refused subscription must be made again")
			// The stream's end starts a retry of its own only once this one has ended
			require.Eventually(t, func() bool { return !userDataRetrying(ex, asset.Spot) }, 30*time.Second, time.Millisecond, "the retry must end")
			assert.Len(t, relayedPayloads(ex), 1, "only the refusal should be reported")
			conn := ex.wsAPI.get()
			require.NoError(t, ex.wsHandleSpotAPIData(ctx, conn, []byte(`{"subscriptionId":2,"event":{"e":"outboundAccountPosition","E":1791285058231,"u":1791285058230,"B":[{"a":"BTC","f":"1","l":"0"}]}}`)), "the balance event must be handled")
			stored, err := ex.Accounts.GetBalance("", account, asset.Spot, currency.BTC)
			require.NoError(t, err, "the event must be stored for the stream's account")
			assert.Equal(t, 1.0, stored.Total, "the event's balance should be stored")
			require.NoError(t, ex.wsHandleSpotAPIData(ctx, conn, []byte(`{"subscriptionId":2,"event":{"e":"eventStreamTerminated","E":1791285058232}}`)), "the stream's end must be handled")
			require.Eventually(t, subscribed(3), 30*time.Second, time.Millisecond, "the stream must be subscribed again")
			for range 3 {
				assert.Equal(t, account.Key, <-signers, "each subscription should use the key of the stream's account")
			}
		})
	}
}

func TestReportUserDataStreamError(t *testing.T) {
	// Not parallel: the logger captured is process-wide
	registerRelayPauseKey()
	logged := logtest.CaptureText(t, t.Name())

	for _, a := range []asset.Item{asset.Spot, asset.Margin, asset.USDTMarginedFutures} {
		t.Run(a.String(), func(t *testing.T) {
			ex := newTestExchange(t)
			var relays int
			ctx := &relayPauseContext{Context: t.Context(), pause: func() { relays++ }}
			ex.reportUserDataStreamError(ctx, a, websocket.ErrSignatureTimeout)
			assert.Equal(t, 1, relays, "reportUserDataStreamError should relay the error once, with its caller's context")
			payloads := relayedPayloads(ex)
			require.Len(t, payloads, 1, "reportUserDataStreamError must relay the error")
			err, ok := payloads[0].(error)
			require.True(t, ok, "reportUserDataStreamError must relay an error")
			assert.EqualError(t, err, ex.Name+" "+a.String()+" user data stream unavailable: "+websocket.ErrSignatureTimeout.Error(), "the relayed error should name the exchange, the account's asset and the cause")
			assert.ErrorIs(t, err, websocket.ErrSignatureTimeout, "the relayed error should wrap its cause")
			assert.Empty(t, logged(), "reportUserDataStreamError should not log an error it relays")
		})
	}

	for name, end := range map[string]func(context.Context) (context.Context, context.CancelFunc){
		"cancelled context": context.WithCancel,
		"expired context": func(ctx context.Context) (context.Context, context.CancelFunc) {
			return context.WithDeadline(ctx, time.Now())
		},
	} {
		t.Run(name, func(t *testing.T) {
			ex := newTestExchange(t)
			ctx, cancel := end(t.Context())
			cancel()
			ex.reportUserDataStreamError(ctx, asset.Spot, websocket.ErrSignatureTimeout)
			assert.Empty(t, relayedPayloads(ex), "reportUserDataStreamError should relay nothing once its context has ended")
			assert.Empty(t, logged(), "reportUserDataStreamError should log nothing once its context has ended")
		})
	}
	for name, cause := range map[string]error{"cancelled": context.Canceled, "timed out": context.DeadlineExceeded} {
		t.Run("request "+name+" under a live context", func(t *testing.T) {
			ex := newTestExchange(t)
			ex.reportUserDataStreamError(t.Context(), asset.Spot, cause)
			payloads := relayedPayloads(ex)
			require.Len(t, payloads, 1, "reportUserDataStreamError must relay an error that is not its own context's")
			err, ok := payloads[0].(error)
			require.True(t, ok, "reportUserDataStreamError must relay an error")
			assert.ErrorIs(t, err, cause, "the relayed error should wrap its cause")
		})
	}

	t.Run("relay without room", func(t *testing.T) {
		ex := newTestExchange(t)
		ex.Websocket.DataHandler = stream.NewRelay(1)
		require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), "earlier"), "Send must not error for an empty relay")
		errFull := ex.Websocket.DataHandler.Send(t.Context(), fmt.Errorf("another error: %w", websocket.ErrSignatureTimeout))
		require.Error(t, errFull, "Send must error for a full relay")
		ex.reportUserDataStreamError(t.Context(), asset.Spot, websocket.ErrSignatureTimeout)
		exp := []logtest.Line{{Header: "[ERROR]", SubLogger: "WEBSOCKET", Message: errFull.Error() + ": " + ex.Name + " spot user data stream unavailable: " + websocket.ErrSignatureTimeout.Error()}}
		assert.Equal(t, exp, logged(), "reportUserDataStreamError should log an error it cannot relay, and why")
		assert.Equal(t, []any{"earlier"}, relayedPayloads(ex), "reportUserDataStreamError should leave what the relay holds alone")
	})
}

func TestWebsocketAPIRuntimeChanges(t *testing.T) {
	t.Parallel()
	// Spot orders follow authenticated websocket use as it changes, while the spot account's User Data Stream is
	// subscribed each time the WebSocket API connects with spot enabled
	if !mockTests {
		t.Skip("the subscription IDs Binance assigns cannot be predicted")
	}
	ex := newTestExchange(t)
	require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Spot, false), "SetAssetEnabled must not error")
	useMockWebsocket(t, ex, ex.spotWebsocketAPIConnectionSetup(ex.Config), wsAPIMock)
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	require.True(t, ex.IsAPIStreamConnected(), "the WebSocket API must be connected")
	assert.False(t, ex.canUseWebsocketAPIForOrders(), "spot orders should go over REST while authenticated websocket use is off")
	assert.Empty(t, userDataAssets(ex), "a connection without authenticated websocket use should subscribe no User Data Stream")

	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	assert.True(t, ex.canUseWebsocketAPIForOrders(), "spot orders should go over the WebSocket API once authenticated websocket use is on")
	assert.Empty(t, userDataAssets(ex), "the User Data Stream should wait for the connection to connect again")
	require.NoError(t, ex.Websocket.Shutdown(), "Shutdown must not error")
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	require.NoError(t, ex.CurrencyPairs.IsAssetEnabled(asset.Margin), "margin must be enabled")
	assert.Empty(t, userDataAssets(ex), "connecting again with spot disabled should subscribe nothing, as margin's stream has its own connection")

	require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Spot, true), "SetAssetEnabled must not error")
	assert.Empty(t, userDataAssets(ex), "spot enabled later should wait for the connection to connect again")
	require.NoError(t, ex.Websocket.Shutdown(), "Shutdown must not error")
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	assert.Equal(t, map[uint64]asset.Item{1: asset.Spot}, userDataAssets(ex), "connecting again should subscribe the spot account then enabled")

	ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
	assert.False(t, ex.canUseWebsocketAPIForOrders(), "spot orders should go over REST once authenticated websocket use is off")
}

func TestWebsocketHandleSpotAPIData(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	ex.SkipAuthCheck = true
	ex.SetCredentials(&accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
	ex.userData.expect("spot", configuredAccount(ex, asset.Spot))
	ex.userData.expect("margin", configuredAccount(ex, asset.Margin))
	ex.userData.recordResponse("spot", []byte(`{"id":"spot","status":200,"result":{"subscriptionId":0}}`))
	ex.userData.recordResponse("margin", []byte(`{"id":"margin","status":200,"result":{"subscriptionId":1,"expirationTime":1749094553955907}}`))
	lines := fixtureLines(t, "testdata/wsSpotUserData.jsonl")
	for _, line := range lines {
		require.NoErrorf(t, ex.wsHandleSpotAPIData(t.Context(), nil, line), "wsHandleSpotAPIData must not error for %s", line)
	}
	pair := currency.NewPairWithDelimiter("BTC", "USDT", "-")
	exp := []any{
		accounts.SubAccounts{{AssetType: asset.Spot, Balances: accounts.CurrencyBalances{
			currency.BTC:  {Currency: currency.BTC, Total: 0.26, Hold: 0.01, Free: 0.25},
			currency.USDT: {Currency: currency.USDT, Total: 1250, Hold: 250, Free: 1000},
		}}},
		&WebsocketAccountPosition{
			EventType:             "outboundAccountPosition",
			EventTime:             types.Time(time.UnixMilli(1791285058231)),
			LastAccountUpdateTime: types.Time(time.UnixMilli(1791285058230)),
			Balances:              []WebsocketAccountBalance{{Asset: currency.BTC, Free: 0.5, Locked: 0.02}},
		},
		&WebsocketBalanceUpdate{
			EventType:    "balanceUpdate",
			EventTime:    types.Time(time.UnixMilli(1791285058331)),
			Asset:        currency.USDT,
			BalanceDelta: 100,
			ClearTime:    types.Time(time.UnixMilli(1791285058329)),
		},
		&order.Detail{
			Price:           86000,
			Amount:          0.01,
			RemainingAmount: 0.01,
			CostAsset:       currency.USDT,
			Exchange:        t.Name(),
			OrderID:         "5340845958",
			ClientOrderID:   "web_6a1b2c3d4e5f",
			Type:            order.Limit,
			Side:            order.Buy,
			Status:          order.New,
			AssetType:       asset.Spot,
			Date:            time.UnixMilli(1791285058999),
			LastUpdated:     time.UnixMilli(1791285058999),
			Pair:            pair,
			TimeInForce:     order.GoodTillCancel,
		},
		&order.Detail{
			Price:                86000,
			Amount:               0.01,
			AverageExecutedPrice: 86000,
			ExecutedAmount:       0.004,
			RemainingAmount:      0.006,
			Cost:                 344,
			CostAsset:            currency.USDT,
			Fee:                  0.000004,
			FeeAsset:             currency.BTC,
			Exchange:             t.Name(),
			OrderID:              "5340845958",
			ClientOrderID:        "web_6a1b2c3d4e5f",
			Type:                 order.Limit,
			Side:                 order.Buy,
			Status:               order.PartiallyFilled,
			AssetType:            asset.Spot,
			Date:                 time.UnixMilli(1791285058999),
			LastUpdated:          time.UnixMilli(1791285059999),
			Pair:                 pair,
			TimeInForce:          order.GoodTillCancel,
			Trades: []order.TradeHistory{{
				Price:     86000,
				Amount:    0.004,
				Fee:       0.000004,
				FeeAsset:  "BTC",
				Exchange:  t.Name(),
				TID:       "6739450700",
				Type:      order.Limit,
				Side:      order.Buy,
				Timestamp: time.UnixMilli(1791285059999),
				IsMaker:   true,
				Total:     344,
			}},
		},
		&order.Detail{
			Price:           87000,
			Amount:          0.02,
			RemainingAmount: 0.02,
			CostAsset:       currency.USDT,
			Exchange:        t.Name(),
			OrderID:         "5340845960",
			ClientOrderID:   "web_1a2b3c",
			Type:            order.LimitMaker,
			Side:            order.Sell,
			Status:          order.Cancelled,
			AssetType:       asset.Margin,
			Date:            time.UnixMilli(1791285050000),
			LastUpdated:     time.UnixMilli(1791285060999),
			CloseTime:       time.UnixMilli(1791285060999),
			Pair:            pair,
			TimeInForce:     order.PostOnly,
		},
		&order.Detail{
			Price:           90000,
			Amount:          0.01,
			TriggerPrice:    89000,
			RemainingAmount: 0.01,
			CostAsset:       currency.USDT,
			Exchange:        t.Name(),
			OrderID:         "5340845961",
			ClientOrderID:   "oto_pending_leg",
			Type:            order.TakeProfitLimit,
			Side:            order.Sell,
			Status:          order.Pending,
			AssetType:       asset.Spot,
			Date:            time.UnixMilli(1791285061999),
			LastUpdated:     time.UnixMilli(1791285061999),
			Pair:            pair,
			TimeInForce:     order.GoodTillCancel,
		},
		&order.Detail{
			Price:                0.1026441,
			Amount:               1,
			TriggerPrice:         0.102,
			AverageExecutedPrice: 0.1026441,
			QuoteAmount:          0.05,
			ExecutedAmount:       0.3,
			Cost:                 0.03079323,
			CostAsset:            currency.USDT,
			FeeAsset:             currency.BNB,
			Exchange:             t.Name(),
			OrderID:              "4293153",
			ClientOrderID:        "mUvoqJxFIILMdfAW5iGSOW",
			Type:                 order.TrailingStopLimit,
			Side:                 order.Sell,
			Status:               order.Expired,
			AssetType:            asset.Spot,
			Date:                 time.UnixMilli(1499405658657),
			LastUpdated:          time.UnixMilli(1499405658657),
			CloseTime:            time.UnixMilli(1499405658657),
			Pair:                 pair,
			TimeInForce:          order.GoodTillCancel,
		},
		&WebsocketListStatus{
			EventType:         "listStatus",
			EventTime:         types.Time(time.UnixMilli(1564035303637)),
			Symbol:            "BTCUSDT",
			OrderListID:       2,
			ContingencyType:   "OCO",
			ListStatusType:    "EXEC_STARTED",
			ListOrderStatus:   "EXECUTING",
			ListRejectReason:  "NONE",
			ListClientOrderID: "F4QN4G8DlFATFlIUQ0cjdD",
			TransactionTime:   types.Time(time.UnixMilli(1564035303625)),
			Orders: []WebsocketListStatusOrder{
				{
					Symbol:        "BTCUSDT",
					OrderID:       17,
					ClientOrderID: "AJYsMjErWJesZvqlJCTUgL",
				},
				{
					Symbol:        "BTCUSDT",
					OrderID:       18,
					ClientOrderID: "bfYPSQdLoqAJeNrOr9adzq",
				},
			},
		},
		&order.Detail{
			Exchange:      t.Name(),
			OrderID:       "list-2",
			ClientOrderID: "F4QN4G8DlFATFlIUQ0cjdD",
			Type:          order.OCO,
			Status:        order.Active,
			AssetType:     asset.Spot,
			Date:          time.UnixMilli(1564035303625),
			LastUpdated:   time.UnixMilli(1564035303625),
			Pair:          pair,
		},
		&WebsocketExternalLockUpdate{
			EventType:       "externalLockUpdate",
			EventTime:       types.Time(time.UnixMilli(1581557507324)),
			Asset:           currency.BNB,
			Delta:           10,
			TransactionTime: types.Time(time.UnixMilli(1581557507268)),
		},
	}
	// The cases take ex's relayed payloads in turn, so they run in order
	for i := range exp {
		t.Run("payload "+strconv.Itoa(i), func(t *testing.T) {
			require.NotEmptyf(t, ex.Websocket.DataHandler.C, "relay must hold payload %d", i)
			got := (<-ex.Websocket.DataHandler.C).Data
			if subAccounts, ok := got.(accounts.SubAccounts); ok {
				// Balances are stamped with their arrival time
				for _, subAccount := range subAccounts {
					for c, balance := range subAccount.Balances {
						assert.WithinDurationf(t, time.Now(), balance.UpdatedAt, time.Minute, "%s balance should be stamped with its arrival time", c)
						balance.UpdatedAt = time.Time{}
						subAccount.Balances[c] = balance
					}
				}
			}
			assert.Equalf(t, exp[i], got, "relayed payload %d should match", i)
		})
	}
	assert.Empty(t, ex.Websocket.DataHandler.C, "relay should hold nothing else")

	creds := &accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"}
	balance, err := ex.Accounts.GetBalance("", creds, asset.Spot, currency.USDT)
	require.NoError(t, err, "GetBalance must not error")
	assert.Equal(t, 1250.0, balance.Total, "the spot balance should be stored")
	_, err = ex.Accounts.GetBalance("", creds, asset.Margin, currency.BTC)
	assert.ErrorIs(t, err, accounts.ErrNoBalances, "a margin event should not be stored, as it carries no borrowing")
	testFramesOnFullRelay(t, ex, lines, ex.wsHandleSpotAPIData)

	t.Run("reports frames it cannot handle", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		ex.SkipAuthCheck = true
		ex.SetCredentials(&accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
		ex.userData.expect("spot", configuredAccount(ex, asset.Spot))
		ex.userData.recordResponse("spot", []byte(`{"id":"spot","status":200,"result":{"subscriptionId":0}}`))
		// The cases share ex in order, so each also checks that a frame leaves nothing for the next
		for _, tc := range []struct {
			name  string
			frame string
			err   error
		}{
			{"response without an ID", `{"result":null}`, errUnhandledMessage},
			{"event without a type", `{"event":{"E":1}}`, errUnhandledMessage},
			{"event without a subscription", `{"event":{"e":"balanceUpdate","E":1}}`, errUserDataEventWithoutSubscription},
			{"unknown subscription", `{"subscriptionId":9,"event":{"e":"balanceUpdate","E":1}}`, errUnknownUserDataStreamSubscription},
			{"unknown event", `{"subscriptionId":0,"event":{"e":"unknownEvent","E":1}}`, errUnhandledMessage},
			{"execution report of an unknown symbol", `{"subscriptionId":0,"event":{"e":"executionReport","E":1791285059000,"s":"BTCXYZ","i":1}}`, currency.ErrPairNotFound},
		} {
			t.Run(tc.name, func(t *testing.T) {
				assert.ErrorIsf(t, ex.wsHandleSpotAPIData(t.Context(), nil, []byte(tc.frame)), tc.err, "wsHandleSpotAPIData should error for %s", tc.frame)
			})
		}
		// The cases share ex in order, so each also checks that a frame leaves nothing for the next
		for _, tc := range []struct{ name, frame string }{
			{"undecodable account position", `{"subscriptionId":0,"event":{"e":"outboundAccountPosition","B":"invalid"}}`},
			{"undecodable balance update", `{"subscriptionId":0,"event":{"e":"balanceUpdate","d":true}}`},
			{"undecodable execution report", `{"subscriptionId":0,"event":{"e":"executionReport","s":"BTCUSDT","i":"invalid","X":"NEW","o":"LIMIT","S":"BUY","f":"GTC"}}`},
			{"undecodable list status", `{"subscriptionId":0,"event":{"e":"listStatus","O":"invalid"}}`},
			{"undecodable external lock update", `{"subscriptionId":0,"event":{"e":"externalLockUpdate","d":true}}`},
			{"undecodable stream termination", `{"subscriptionId":0,"event":{"e":"eventStreamTerminated","E":"invalid"}}`},
			{"undecodable server shutdown", `{"event":{"e":"serverShutdown","E":"invalid"}}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				assert.Errorf(t, ex.wsHandleSpotAPIData(t.Context(), nil, []byte(tc.frame)), "wsHandleSpotAPIData should error for %s", tc.frame)
			})
		}

		var unclassifiable [][]byte
		// The cases share ex and take its relayed errors in turn, so they run in order
		for _, tc := range []struct {
			name, field, value string
			err                error
		}{
			{"unclassifiable order status", "X", "UNKNOWN", errUnknownOrderStatus},
			{"unclassifiable order type", "o", "UNKNOWN", order.ErrUnrecognisedOrderType},
			{"unclassifiable side", "S", "UNKNOWN", order.ErrSideIsInvalid},
			{"unclassifiable time in force", "f", "UNKNOWN", order.ErrInvalidTimeInForce},
		} {
			t.Run(tc.name, func(t *testing.T) {
				frame := map[string]any{"e": "executionReport", "s": "BTCUSDT", "i": int64(5340845958), "X": "NEW", "o": "LIMIT", "S": "BUY", "f": "GTC"}
				frame[tc.field] = tc.value
				raw, err := json.Marshal(map[string]any{"subscriptionId": 0, "event": frame})
				require.NoError(t, err, "Marshal must not error")
				require.NoErrorf(t, ex.wsHandleSpotAPIData(t.Context(), nil, raw), "wsHandleSpotAPIData must relay an unclassifiable %s", tc.field)
				require.NotEmpty(t, ex.Websocket.DataHandler.C, "relay must hold the classification error")
				got, ok := (<-ex.Websocket.DataHandler.C).Data.(order.ClassificationError)
				require.True(t, ok, "relay must hold a classification error")
				assert.Equal(t, "5340845958", got.OrderID, "the classification error should name the order")
				assert.ErrorIsf(t, got.Err, tc.err, "the classification error should explain the %s value", tc.field)
				unclassifiable = append(unclassifiable, raw)
			})
		}

		// A list status is relayed as it arrives even when its symbol is unknown, and an unknown list order status is
		// reported to the order manager instead of the order list
		err := ex.wsHandleSpotAPIData(t.Context(), nil, []byte(`{"subscriptionId":0,"event":{"e":"listStatus","s":"BTCXYZ","g":3,"c":"OCO","L":"EXECUTING"}}`))
		assert.ErrorIs(t, err, currency.ErrPairNotFound, "wsHandleSpotAPIData should report a list status of an unknown symbol")
		assert.Equal(t, []any{&WebsocketListStatus{EventType: "listStatus", Symbol: "BTCXYZ", OrderListID: 3, ContingencyType: "OCO", ListOrderStatus: "EXECUTING"}}, relayedPayloads(ex), "the list status of an unknown symbol should be relayed")
		unclassifiableList := []byte(`{"subscriptionId":0,"event":{"e":"listStatus","s":"BTCUSDT","g":3,"c":"OCO","L":"UNKNOWN"}}`)
		require.NoError(t, ex.wsHandleSpotAPIData(t.Context(), nil, unclassifiableList), "wsHandleSpotAPIData must relay an unclassifiable list status")
		relayed := relayedPayloads(ex)
		require.Len(t, relayed, 2, "relay must hold the list status and its classification error")
		assert.Equal(t, &WebsocketListStatus{EventType: "listStatus", Symbol: "BTCUSDT", OrderListID: 3, ContingencyType: "OCO", ListOrderStatus: "UNKNOWN"}, relayed[0], "the unclassifiable list status should be relayed")
		got, ok := relayed[1].(order.ClassificationError)
		require.True(t, ok, "relay must hold a classification error")
		assert.Equal(t, "list-3", got.OrderID, "the classification error should name the order list")
		assert.ErrorIs(t, got.Err, errUnknownOrderStatus, "the classification error should explain the list order status")

		testFullRelay(t, ex, func(ctx context.Context) error { return ex.wsHandleSpotAPIData(ctx, nil, unclassifiableList) }, new(WebsocketListStatus), got)
		testFramesOnFullRelay(t, ex, unclassifiable, ex.wsHandleSpotAPIData)
	})

	for _, a := range []asset.Item{asset.Spot, asset.Margin} {
		t.Run("relays "+a.String()+" orders of a symbol listed since the pairs were stored", func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			require.NoError(t, ex.processExecutionReport(t.Context(), a, []byte(`{"e":"executionReport","s":"NEWCOINUSDT","i":5,"X":"NEW","o":"LIMIT","S":"BUY","f":"GTC"}`)), "processExecutionReport must not error")
			require.NoError(t, ex.processListStatus(t.Context(), a, []byte(`{"e":"listStatus","s":"NEWCOINUSDT","g":3,"c":"OCO","L":"EXECUTING"}`)), "processListStatus must not error")
			payloads := relayedPayloads(ex)
			require.Len(t, payloads, 3, "relay must hold the order, the list status and its order list")
			assert.IsType(t, &WebsocketListStatus{}, payloads[1], "the list status should be relayed before its order list")
			for i, id := range map[int]string{0: "5", 2: "list-3"} {
				d, ok := payloads[i].(*order.Detail)
				require.Truef(t, ok, "payload %d must be an order detail", i)
				assert.Equal(t, id, d.OrderID, "the order should be relayed")
				assert.Equal(t, currency.NewPairWithDelimiter("NEWCOIN", "USDT", currency.DashDelimiter), d.Pair, "the order should be relayed with its pair")
			}
		})
	}

	t.Run("closes the WebSocket API connection on server shutdown", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		apiServer := httptest.NewTestServer(t, mockws.CurryWsMockUpgrader(t, wsAPIMock))
		apiServer.Start()
		useAPIAndStreamWebsockets(t, ex, "ws"+strings.TrimPrefix(apiServer.URL, "http"))
		require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
		api, err := ex.Websocket.GetConnection(spotWebsocketAPI)
		require.NoError(t, err, "GetConnection must not error for the WebSocket API")
		streams, err := ex.Websocket.GetConnection(asset.Spot)
		require.NoError(t, err, "GetConnection must not error for the streams")

		require.NoError(t, ex.wsHandleSpotAPIData(t.Context(), api, []byte(`{"event":{"e":"serverShutdown","E":1770123456789}}`)), "wsHandleSpotAPIData must not error")
		apiConnected, ok := api.(interface{ IsConnected() bool })
		require.True(t, ok, "the WebSocket API connection must report whether it is connected")
		assert.Eventually(t, func() bool { return !apiConnected.IsConnected() }, 30*time.Second, 10*time.Millisecond, "serverShutdown should close the WebSocket API connection for the connection monitor to replace")
		// Shutting the websocket down would hold its lock while closing the WebSocket API connection, so this waits for it
		stillStreams, err := ex.Websocket.GetConnection(asset.Spot)
		require.NoError(t, err, "GetConnection must not error for the streams")
		assert.Same(t, streams, stillStreams, "the stream connection should not be reconnected")
		assert.True(t, ex.Websocket.IsConnected(), "the websocket should stay connected")
	})

	t.Run("rejects a response nothing requested", func(t *testing.T) {
		t.Parallel()
		ex := newWsAPITestExchange(t, false)
		conn, err := ex.Websocket.GetConnection(spotWebsocketAPI)
		require.NoError(t, err, "GetConnection must not error")
		err = ex.wsHandleSpotAPIData(t.Context(), conn, []byte(`{"id":"unrequested","status":200,"result":{}}`))
		assert.ErrorIs(t, err, websocket.ErrSignatureNotMatched, "wsHandleSpotAPIData should error for a response nothing requested")
	})

	t.Run("relays a withdrawal as a spot balance update", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			asset currency.Code
			delta string
			want  types.Number
		}{
			{currency.USDC, "-12.34567891", -12.34567891},
			{currency.BNB, "-0.00000029", -0.00000029},
		} {
			t.Run(tc.delta+" "+tc.asset.String(), func(t *testing.T) {
				t.Parallel()
				ex := newTestExchange(t)
				ex.userData.expect("spot", &assetAccount{asset: asset.Spot})
				ex.userData.recordResponse("spot", []byte(`{"id":"spot","status":200,"result":{"subscriptionId":7}}`))
				frame := `{"subscriptionId":7,"event":{"e":"balanceUpdate","E":1791285058331,"a":"` + tc.asset.String() + `","d":"` + tc.delta + `","T":1791285058329}}`
				require.NoError(t, ex.wsHandleSpotAPIData(t.Context(), nil, []byte(frame)), "wsHandleSpotAPIData must not error")
				payloads := relayedPayloads(ex)
				require.Len(t, payloads, 1, "wsHandleSpotAPIData must relay the balance update")
				assert.Equal(t, &WebsocketBalanceUpdate{
					EventType:    "balanceUpdate",
					EventTime:    types.Time(time.UnixMilli(1791285058331)),
					Asset:        tc.asset,
					BalanceDelta: tc.want,
					ClearTime:    types.Time(time.UnixMilli(1791285058329)),
				}, payloads[0], "a spot withdrawal should be relayed with its asset and negative delta")
			})
		}
	})
}

func TestProcessAccountPosition(t *testing.T) {
	t.Parallel()
	registerRelayPauseKey()
	creds := &accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"}
	updated := time.UnixMilli(1791285058230)
	event := []byte(`{"e":"outboundAccountPosition","E":1791285058231,"u":1791285058230,"B":[{"a":"BTC","f":"0.00000001","l":"0.5"},{"a":"USDT","f":"123456789.12345678","l":"1000"},{"a":"ETH","f":"0","l":"0"}]}`)
	btc := accounts.Balance{Currency: currency.BTC, Total: 0.50000001, Free: 0.00000001, Hold: 0.5}
	usdt := accounts.Balance{Currency: currency.USDT, Total: 123457789.12345678, Free: 123456789.12345678, Hold: 1000}
	eth := accounts.Balance{Currency: currency.ETH}
	xrp := accounts.Balance{Currency: currency.XRP, Total: 3, Free: 1, Hold: 2}
	spotAccount := func(balances ...accounts.Balance) accounts.SubAccounts {
		account := accounts.NewSubAccount(asset.Spot, "")
		for _, balance := range balances {
			account.Balances[balance.Currency] = balance
		}
		return accounts.SubAccounts{account}
	}
	// timeless returns accounts without the arrival times their balances are stamped with
	timeless := func(t *testing.T, stamped accounts.SubAccounts) accounts.SubAccounts {
		t.Helper()
		got := make(accounts.SubAccounts, len(stamped))
		for i, account := range stamped {
			got[i] = accounts.NewSubAccount(account.AssetType, account.ID)
			for c, balance := range account.Balances {
				assert.WithinDurationf(t, time.Now(), balance.UpdatedAt, time.Minute, "%s balance should be stamped with its arrival time", c)
				balance.UpdatedAt = time.Time{}
				got[i].Balances[c] = balance
			}
		}
		return got
	}
	relayedAccounts := func(t *testing.T, ex *Exchange) accounts.SubAccounts {
		t.Helper()
		payloads := relayedPayloads(ex)
		require.Len(t, payloads, 1, "processAccountPosition must relay an event's balances once")
		got, ok := payloads[0].(accounts.SubAccounts)
		require.True(t, ok, "processAccountPosition must relay sub-accounts")
		return timeless(t, got)
	}

	for _, tc := range []struct {
		name     string
		snapshot time.Time
		accepted bool
	}{
		{"no snapshot to order it against", time.Time{}, true},
		{"after the stored snapshot", updated.Add(-time.Millisecond), true},
		{"in the stored snapshot's millisecond", updated, true},
		{"predating the stored snapshot", updated.Add(time.Millisecond), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			sharedtestvalues.SetTestCredentials(ex, creds)
			require.NoError(t, ex.Accounts.Save(t.Context(), spotAccount(accounts.Balance{Currency: currency.BTC, Total: 2, Free: 1.75, Hold: 0.25}, xrp), true), "Save must not error")
			if !tc.snapshot.IsZero() {
				ex.balanceOrder.stateOf(creds, asset.Spot).replyTime = tc.snapshot
			}
			recorded := spotBalanceEvent{updated: updated, number: 1}
			events := map[*currency.Item]spotBalanceEvent{currency.BTC.Item: recorded, currency.USDT.Item: recorded, currency.ETH.Item: recorded}
			var stores, relays int
			ex.Accounts.Exchange = &storeWatchingExchange{Exchange: ex, beforeStore: func() {
				stores++
				if !assert.False(t, ex.balanceOrder.mu.TryLock(), "each balance should be stored holding the lock that orders them") {
					ex.balanceOrder.mu.Unlock()
				}
				assert.Equal(t, events, ex.balanceOrder.stateOf(creds, asset.Spot).events, "each currency's event should be recorded at the account update time before a balance is stored")
			}}
			ctx := &relayPauseContext{Context: t.Context(), pause: func() {
				relays++
				if !assert.False(t, ex.balanceOrder.mu.TryLock(), "an event should be relayed before a later one can be stored") {
					ex.balanceOrder.mu.Unlock()
				}
				stored, err := ex.Accounts.SubAccounts(creds, asset.Spot)
				if assert.NoError(t, err, "SubAccounts should not error") {
					assert.Equal(t, spotAccount(btc, usdt, eth, xrp), timeless(t, stored), "an event's balances should be stored by the time they are relayed, and other currencies' left alone")
				}
			}}
			require.NoError(t, ex.processAccountPosition(ctx, asset.Spot, event), "processAccountPosition must not error")
			if !tc.accepted {
				assert.Zero(t, stores, "an event predating the stored snapshot should store nothing")
				assert.Empty(t, relayedPayloads(ex), "an event predating the stored snapshot should not be relayed")
				assert.Empty(t, ex.balanceOrder.stateOf(creds, asset.Spot).events, "an event predating the stored snapshot should not be recorded")
				return
			}
			assert.Equal(t, 1, stores, "the event's balances should be stored together")
			assert.Equal(t, 1, relays, "the balances should be relayed once, with the caller's context")
			assert.Equal(t, spotAccount(btc, usdt, eth), relayedAccounts(t, ex), "processAccountPosition should relay the event's balances alone")
		})
	}

	t.Run("predating a snapshot stored while it waits", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		sharedtestvalues.SetTestCredentials(ex, creds)
		ex.balanceOrder.mu.Lock()
		var err error
		assertWaitsFor(t, func() {
			ex.balanceOrder.stateOf(creds, asset.Spot).replyTime = updated.Add(time.Millisecond)
			ex.balanceOrder.mu.Unlock()
		}, func() { err = ex.processAccountPosition(t.Context(), asset.Spot, event) })
		require.NoError(t, err, "processAccountPosition must not error")
		assert.Empty(t, relayedPayloads(ex), "an event should be ordered against a snapshot stored while it waited to be")
	})

	t.Run("one balance of the context's account", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		sharedtestvalues.SetTestCredentials(ex, creds)
		other := &accounts.Credentials{Key: "other-api-key", Secret: "other-api-secret"}
		oneBalance := []byte(`{"e":"outboundAccountPosition","E":1791285058231,"u":1791285058230,"B":[{"a":"BTC","f":"0.00000001","l":"0.5"}]}`)
		require.NoError(t, ex.processAccountPosition(accounts.DeployCredentialsToContext(t.Context(), other), asset.Spot, oneBalance), "processAccountPosition must not error")
		assert.Equal(t, spotAccount(btc), relayedAccounts(t, ex), "processAccountPosition should relay the balance")
		stored, err := ex.Accounts.SubAccounts(other, asset.Spot)
		require.NoError(t, err, "SubAccounts must not error")
		assert.Equal(t, spotAccount(btc), timeless(t, stored), "the balance should be stored for the account of the context's credentials")
		_, err = ex.Accounts.SubAccounts(creds, asset.Spot)
		assert.ErrorIs(t, err, accounts.ErrNoSubAccounts, "no balance should be stored for another account")
	})

	t.Run("no balances", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		sharedtestvalues.SetTestCredentials(ex, creds)
		require.NoError(t, ex.processAccountPosition(t.Context(), asset.Spot, []byte(`{"e":"outboundAccountPosition","E":1791285058231,"u":1791285058230,"B":[]}`)), "processAccountPosition must not error")
		assert.Empty(t, relayedPayloads(ex), "an event without balances should not be relayed")
	})

	t.Run("margin", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		sharedtestvalues.SetTestCredentials(ex, creds)
		var relays int
		ctx := &relayPauseContext{Context: t.Context(), pause: func() { relays++ }}
		require.NoError(t, ex.processAccountPosition(ctx, asset.Margin, event), "processAccountPosition must not error for balances")
		require.NoError(t, ex.processAccountPosition(ctx, asset.Margin, []byte(`{"e":"outboundAccountPosition","E":1791285058233002,"u":1791285058232001,"B":[]}`)), "processAccountPosition must not error for no balances")
		exp := []any{
			&WebsocketAccountPosition{
				EventType: "outboundAccountPosition", EventTime: types.Time(time.UnixMilli(1791285058231)), LastAccountUpdateTime: types.Time(updated),
				Balances: []WebsocketAccountBalance{{Asset: currency.BTC, Free: 0.00000001, Locked: 0.5}, {Asset: currency.USDT, Free: 123456789.12345678, Locked: 1000}, {Asset: currency.ETH}},
			},
			&WebsocketAccountPosition{EventType: "outboundAccountPosition", EventTime: types.Time(time.UnixMicro(1791285058233002)), LastAccountUpdateTime: types.Time(time.UnixMicro(1791285058232001)), Balances: []WebsocketAccountBalance{}},
		}
		assert.Equal(t, exp, relayedPayloads(ex), "margin events should be relayed as they are")
		assert.Equal(t, 2, relays, "margin events should be relayed with the caller's context")
		for _, a := range []asset.Item{asset.Spot, asset.Margin} {
			_, err := ex.Accounts.SubAccounts(creds, a)
			assert.ErrorIsf(t, err, accounts.ErrNoSubAccounts, "a margin event should store no %s balance", a)
		}
		assert.Empty(t, ex.balanceOrder.states, "a margin event should be recorded for no balance")
	})

	for a, payload := range map[asset.Item]any{asset.Spot: accounts.SubAccounts{}, asset.Margin: new(WebsocketAccountPosition)} {
		t.Run(a.String()+" full relay", func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			sharedtestvalues.SetTestCredentials(ex, creds)
			testFullRelay(t, ex, func(ctx context.Context) error { return ex.processAccountPosition(ctx, a, event) }, payload)
		})
	}

	invalid := `{"e":"outboundAccountPosition","B":"invalid"}`
	errDecoding := json.Unmarshal([]byte(invalid), new(WebsocketAccountPosition))
	for _, tc := range []struct {
		name, event string
		a           asset.Item
		creds       *accounts.Credentials
		err         error
	}{
		{"spot balance without its currency", `{"e":"outboundAccountPosition","u":1791285058230,"B":[{"a":"","f":"1","l":"0"},{"a":"BTC","f":"1","l":"0"}]}`, asset.Spot, creds, currency.ErrCurrencyCodeEmpty},
		{"no credentials", string(event), asset.Spot, &accounts.Credentials{}, exchange.ErrCredentialsAreEmpty},
		{"undecodable spot event", invalid, asset.Spot, creds, errDecoding},
		{"undecodable margin event", invalid, asset.Margin, creds, errDecoding},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			ex.SkipAuthCheck = false
			sharedtestvalues.SetTestCredentials(ex, tc.creds)
			err := ex.processAccountPosition(t.Context(), tc.a, []byte(tc.event))
			require.Error(t, err, "processAccountPosition must return the event's error")
			if tc.err == errDecoding {
				assert.Equal(t, tc.err, err, "processAccountPosition should return the decoding error as it is")
			} else {
				assert.ErrorIs(t, err, tc.err, "processAccountPosition should return the store's error")
			}
			assert.Empty(t, relayedPayloads(ex), "processAccountPosition should relay nothing for an event it fails")
			if errors.Is(err, currency.ErrCurrencyCodeEmpty) {
				assert.Equal(t, 1.0, storedBalance(t, ex, asset.Spot, currency.BTC).Free, "the balances that name their currency should be stored")
			}
		})
	}
}

// TestSaveEventBalances is not parallel, as while anything subscribes to the global dispatcher, every test's publishes
// queue on it, and a full queue returns them an error
func TestSaveEventBalances(t *testing.T) {
	require.NoError(t, dispatch.EnsureRunning(dispatch.DefaultMaxWorkers, dispatch.DefaultJobsLimit), "EnsureRunning must not error")
	several := map[currency.Code]accounts.Balance{currency.EMPTYCODE: {Total: 1}}
	for i := range 32 {
		several[currency.NewCode("COIN"+strconv.Itoa(i))] = accounts.Balance{Total: 1, Free: 1}
	}
	for _, tc := range []struct {
		name  string
		event map[currency.Code]accounts.Balance
		saved int
		err   error
	}{
		{name: "both sides of a trade", event: map[currency.Code]accounts.Balance{currency.BTC: {Total: 1, Free: 1}, currency.USDT: {Total: 500, Hold: 500, UpdatedAt: time.Now().Add(-time.Hour)}}, saved: 2},
		{name: "one balance that names no asset", event: map[currency.Code]accounts.Balance{currency.EMPTYCODE: {Total: 1}, currency.USDT: {Total: 500, Hold: 500}}, saved: 1, err: currency.ErrCurrencyCodeEmpty},
		{name: "one balance of several that names no asset", event: several, saved: 32, err: currency.ErrCurrencyCodeEmpty},
		{name: "no balance that names an asset", event: map[currency.Code]accounts.Balance{currency.EMPTYCODE: {Total: 1}}, err: currency.ErrCurrencyCodeEmpty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex := newSilentTestExchange(t)
			published, err := ex.SubscribeAccountBalances()
			require.NoError(t, err, "SubscribeAccountBalances must not error")
			t.Cleanup(func() { assert.NoError(t, published.Release(), "Release should not error") })
			event := accounts.NewSubAccount(asset.Spot, "")
			for c, balance := range tc.event {
				event.Balances.Set(c, balance)
			}
			if err := ex.saveEventBalances(t.Context(), event); tc.err != nil {
				require.ErrorIs(t, err, tc.err, "saveEventBalances must return the error of a balance it leaves out")
			} else {
				require.NoError(t, err, "saveEventBalances must not error")
			}
			require.Len(t, event.Balances, tc.saved, "saveEventBalances must leave the event the balances it can save")
			if tc.saved == 0 {
				_, err := ex.Accounts.SubAccounts(ex.GetDefaultCredentials(), asset.Spot)
				require.ErrorIs(t, err, accounts.ErrNoSubAccounts, "nothing must be stored for the account")
				return
			}
			stored, err := ex.Accounts.CurrencyBalances(ex.GetDefaultCredentials(), asset.Spot)
			require.NoError(t, err, "CurrencyBalances must not error")
			assert.Equal(t, event.Balances, stored, "the event should hold the balances as they are stored")
			for c, balance := range stored {
				assert.WithinDurationf(t, time.Now(), balance.UpdatedAt, time.Minute, "%s should be stamped with its arrival time", c)
				assert.Equalf(t, tc.event[c].Total, balance.Total, "%s should be stored at the event's total", c)
			}
			select {
			case change := <-published.Channel():
				changed, ok := change.(*accounts.SubAccount)
				require.True(t, ok, "the change must be published as a sub-account")
				assert.Equal(t, event.Balances, changed.Balances, "the first change published should hold every balance saved")
				clear(changed.Balances)
				assert.Len(t, event.Balances, tc.saved, "a subscriber's change to the balances it is given should leave the event's alone")
			case <-time.After(5 * time.Second):
				require.FailNow(t, "the event's balances must be published")
			}
		})
	}

	t.Run("no usable credentials to save for", func(t *testing.T) {
		ex := newSilentTestExchange(t)
		ex.SkipAuthCheck = false
		event := accounts.NewSubAccount(asset.Spot, "")
		event.Balances.Set(currency.BTC, accounts.Balance{Total: 1})
		event.Balances.Set(currency.EMPTYCODE, accounts.Balance{Total: 1})
		err := ex.saveEventBalances(t.Context(), event)
		assert.ErrorIs(t, err, exchange.ErrAuthenticationSupportNotEnabled, "saveEventBalances should return the save's error")
		assert.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "saveEventBalances should return the error of the balance it left out as well")
	})
}

func TestSpotBalancesOrderedByAccountUpdateTime(t *testing.T) {
	t.Parallel()
	// Spot events and REST snapshots both show the account update time their balances follow, so whichever is stored
	// last, each currency keeps the later one's balance. A snapshot of an event's millisecond keeps the event's balance
	// when the event arrives while the snapshot is requested, or a later snapshot is stored; otherwise the snapshot holds
	// the event's balance or a later one of that millisecond, which the stream misses while it is down
	type step struct {
		// poll polls a snapshot taken at account update time updateTime, where Binance gives one, which lists nothing if
		// empty, and otherwise an event reports balances at updateTime
		poll, empty bool
		updateTime  int64
		balances    string
	}
	// A millisecond time in the fixtures' range, to which each step's account update time is added
	const base = int64(1791285058000)
	snapshot := `"balances":[{"asset":"BTC","free":"1","locked":"0"},{"asset":"USDT","free":"100","locked":"0"}]`
	// An event older than the snapshots the subtests below store
	olderEvent := fmt.Appendf(nil, `{"e":"outboundAccountPosition","E":%d,"u":%d,"B":[{"a":"BTC","f":"0.5","l":"0.5"}]}`, base+1001, base+1000)
	btc := func(free, hold float64) accounts.Balance {
		return accounts.Balance{Currency: currency.BTC, Total: free + hold, Free: free, Hold: hold}
	}
	usdt := accounts.Balance{Currency: currency.USDT, Total: 100, Free: 100}
	storedBalances := func(t *testing.T, ex *Exchange) map[currency.Code]accounts.Balance {
		t.Helper()
		stored, err := ex.Accounts.CurrencyBalances(&accounts.Credentials{Key: "test-key", Secret: "test-secret"}, asset.Spot)
		require.NoError(t, err, "CurrencyBalances must not error")
		got := make(map[currency.Code]accounts.Balance, len(stored))
		for c, b := range stored {
			b.UpdatedAt = time.Time{}
			got[c] = b
		}
		return got
	}
	for _, tc := range []struct {
		name  string
		steps []step
		exp   map[currency.Code]accounts.Balance
	}{
		{"snapshot predating a stored event", []step{
			{updateTime: base + 2000, balances: `{"a":"BTC","f":"0.5","l":"0.5"}`}, {poll: true, updateTime: base + 1000},
		}, map[currency.Code]accounts.Balance{currency.BTC: btc(0.5, 0.5), currency.USDT: usdt}},
		{"snapshot between two stored events", []step{
			{updateTime: base + 1000, balances: `{"a":"BTC","f":"0.25","l":"0.5"}`}, {updateTime: base + 3000, balances: `{"a":"BTC","f":"0.5","l":"0.5"}`}, {poll: true, updateTime: base + 2000},
		}, map[currency.Code]accounts.Balance{currency.BTC: btc(0.5, 0.5), currency.USDT: usdt}},
		{"snapshot that lists nothing, predating a stored event", []step{
			{poll: true, updateTime: base + 500}, {updateTime: base + 2000, balances: `{"a":"BTC","f":"0.5","l":"0.5"}`}, {poll: true, empty: true, updateTime: base + 1000},
		}, map[currency.Code]accounts.Balance{currency.BTC: btc(0.5, 0.5)}},
		{"first snapshot, which lists nothing, predating a stored event", []step{
			{updateTime: base + 2000, balances: `{"a":"BTC","f":"0.5","l":"0.5"}`}, {poll: true, empty: true, updateTime: base + 1000},
		}, map[currency.Code]accounts.Balance{currency.BTC: btc(0.5, 0.5)}},
		{"snapshot after a stored event", []step{
			{updateTime: base + 1000, balances: `{"a":"BTC","f":"0.5","l":"0.5"}`}, {poll: true, updateTime: base + 2000},
		}, map[currency.Code]accounts.Balance{currency.BTC: btc(1, 0), currency.USDT: usdt}},
		{"event predating a stored snapshot", []step{
			{poll: true, updateTime: base + 2000}, {updateTime: base + 1000, balances: `{"a":"BTC","f":"0.5","l":"0.5"}`},
		}, map[currency.Code]accounts.Balance{currency.BTC: btc(1, 0), currency.USDT: usdt}},
		{"event after a stored snapshot", []step{
			{poll: true, updateTime: base + 1000}, {updateTime: base + 2000, balances: `{"a":"BTC","f":"0.5","l":"0.5"}`},
		}, map[currency.Code]accounts.Balance{currency.BTC: btc(0.5, 0.5), currency.USDT: usdt}},
		{"snapshot in a stored event's millisecond", []step{
			{updateTime: base + 2000, balances: `{"a":"BTC","f":"0.5","l":"0.5"}`}, {poll: true, updateTime: base + 2000},
		}, map[currency.Code]accounts.Balance{currency.BTC: btc(1, 0), currency.USDT: usdt}},
		{"snapshot in the millisecond of a stored event timed in microseconds", []step{
			{updateTime: (base+2000)*1000 + 999, balances: `{"a":"BTC","f":"0.5","l":"0.5"}`}, {poll: true, updateTime: base + 2000},
		}, map[currency.Code]accounts.Balance{currency.BTC: btc(1, 0), currency.USDT: usdt}},
		{"snapshot in the millisecond before a stored event timed in microseconds", []step{
			{updateTime: (base+2001)*1000 + 1, balances: `{"a":"BTC","f":"0.5","l":"0.5"}`}, {poll: true, updateTime: base + 2000},
		}, map[currency.Code]accounts.Balance{currency.BTC: btc(0.5, 0.5), currency.USDT: usdt}},
		{"currency a snapshot in a stored event's millisecond leaves out", []step{
			{updateTime: base + 2000, balances: `{"a":"ETH","f":"3","l":"0"}`}, {poll: true, updateTime: base + 2000},
		}, map[currency.Code]accounts.Balance{currency.BTC: btc(1, 0), currency.USDT: usdt}},
		{"event in a stored snapshot's millisecond", []step{
			{poll: true, updateTime: base + 2000}, {updateTime: base + 2000, balances: `{"a":"BTC","f":"0.25","l":"0.5"}`},
		}, map[currency.Code]accounts.Balance{currency.BTC: btc(0.25, 0.5), currency.USDT: usdt}},
		{"currency a later snapshot leaves out", []step{
			{updateTime: base + 2000, balances: `{"a":"ETH","f":"3","l":"0"}`}, {poll: true, updateTime: base + 3000},
		}, map[currency.Code]accounts.Balance{currency.BTC: btc(1, 0), currency.USDT: usdt}},
		{"snapshot without an account update time", []step{
			{updateTime: base + 2000, balances: `{"a":"BTC","f":"0.5","l":"0.5"}`}, {poll: true},
		}, map[currency.Code]accounts.Balance{currency.BTC: btc(1, 0), currency.USDT: usdt}},
		{"currency an earlier snapshot leaves out", []step{
			{updateTime: base + 2000, balances: `{"a":"ETH","f":"3","l":"0"}`}, {poll: true, updateTime: base + 1000},
		}, map[currency.Code]accounts.Balance{currency.BTC: btc(1, 0), currency.USDT: usdt, currency.ETH: {Currency: currency.ETH, Total: 3, Free: 3}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			replies := make(chan string, 1)
			ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/api/v3/account", r.URL.Path, "only the account should be requested")
				select {
				case reply := <-replies:
					_, err := w.Write([]byte(reply))
					assert.NoError(t, err, "Write should not error")
				default:
					assert.Fail(t, "each poll should make one request")
				}
			})
			for _, s := range tc.steps {
				if s.poll {
					reply := snapshot
					if s.empty {
						reply = `"balances":[]`
					}
					if s.updateTime != 0 {
						reply += fmt.Sprintf(`,"updateTime":%d`, s.updateTime)
					}
					replies <- "{" + reply + "}"
					got, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
					require.NoError(t, err, "UpdateAccountBalances must not error")
					stored, err := ex.Accounts.SubAccounts(ex.GetDefaultCredentials(), asset.Spot)
					require.NoError(t, err, "SubAccounts must not error")
					assert.Equal(t, stored, got, "UpdateAccountBalances should return the balances it leaves in the store")
					continue
				}
				event := fmt.Appendf(nil, `{"e":"outboundAccountPosition","E":%d,"u":%d,"B":[%s]}`, s.updateTime+1, s.updateTime, s.balances)
				require.NoError(t, ex.processAccountPosition(t.Context(), asset.Spot, event), "processAccountPosition must not error")
			}
			assert.Equal(t, tc.exp, storedBalances(t, ex), "each currency should keep the later balance")
		})
	}

	// heldPollExchange returns an exchange answering its first spot account request only once release is closed, closing
	// requested as that request arrives, and each request with the reply replies gives for its number, from 1
	heldPollExchange := func(t *testing.T, replies func(request int32) string) (ex *Exchange, requested, release chan struct{}) {
		t.Helper()
		requested, release = make(chan struct{}), make(chan struct{})
		var requests atomic.Int32
		ex = newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			if !assert.Equal(t, "/api/v3/account", r.URL.Path, "only the account should be requested") {
				return
			}
			n := requests.Add(1)
			if n == 1 {
				close(requested)
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			_, err := w.Write([]byte(replies(n)))
			assert.NoError(t, err, "Write should not error")
		})
		return ex, requested, release
	}
	// pollHeld starts a spot poll and returns once its request has arrived, with the channel its error is sent on
	pollHeld := func(t *testing.T, ex *Exchange, requested <-chan struct{}) <-chan error {
		t.Helper()
		polled := make(chan error, 1)
		go func() {
			_, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
			polled <- err
		}()
		select {
		case <-requested:
		case <-time.After(30 * time.Second):
			require.FailNow(t, "the poll must request its snapshot")
		}
		return polled
	}
	waitPolled := func(t *testing.T, polled <-chan error) {
		t.Helper()
		select {
		case err := <-polled:
			require.NoError(t, err, "UpdateAccountBalances must not error")
		case <-time.After(30 * time.Second):
			require.FailNow(t, "the poll must return")
		}
	}

	t.Run("snapshot in the millisecond of an event during its request", func(t *testing.T) {
		t.Parallel()
		eth := accounts.Balance{Currency: currency.ETH, Total: 3, Free: 3}
		for _, tc := range []struct {
			name   string
			events []string
			exp    map[currency.Code]accounts.Balance
		}{
			{"reported", []string{`{"a":"BTC","f":"0.5","l":"0.5"}`}, map[currency.Code]accounts.Balance{currency.BTC: btc(0.5, 0.5), currency.USDT: usdt}},
			{"left out", []string{`{"a":"ETH","f":"3","l":"0"}`}, map[currency.Code]accounts.Balance{currency.BTC: btc(1, 0), currency.USDT: usdt, currency.ETH: eth}},
			{"reported, with another event since", []string{`{"a":"BTC","f":"0.5","l":"0.5"}`, `{"a":"ETH","f":"3","l":"0"}`}, map[currency.Code]accounts.Balance{currency.BTC: btc(0.5, 0.5), currency.USDT: usdt, currency.ETH: eth}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, requested, release := heldPollExchange(t, func(int32) string {
					return fmt.Sprintf(`{"updateTime":%d,%s}`, base+2000, snapshot)
				})
				polled := pollHeld(t, ex, requested)
				for _, balances := range tc.events {
					event := fmt.Appendf(nil, `{"e":"outboundAccountPosition","E":%d,"u":%d,"B":[%s]}`, base+2001, base+2000, balances)
					require.NoError(t, ex.processAccountPosition(t.Context(), asset.Spot, event), "processAccountPosition must not error")
				}
				close(release)
				waitPolled(t, polled)
				assert.Equal(t, tc.exp, storedBalances(t, ex), "the balance of an event during the poll's request should stand")
			})
		}
	})

	t.Run("snapshot in a stored event's millisecond after a later snapshot", func(t *testing.T) {
		t.Parallel()
		// The first poll's reply shows the event's millisecond and lands after a second poll has stored a snapshot one
		// millisecond later
		ex, requested, release := heldPollExchange(t, func(request int32) string {
			if request == 1 {
				return fmt.Sprintf(`{"updateTime":%d,"balances":[{"asset":"BTC","free":"0.75","locked":"0"},{"asset":"USDT","free":"100","locked":"0"}]}`, base+2000)
			}
			return fmt.Sprintf(`{"updateTime":%d,%s}`, base+2001, snapshot)
		})
		event := fmt.Appendf(nil, `{"e":"outboundAccountPosition","E":%d,"u":%d,"B":[{"a":"BTC","f":"0.5","l":"0.5"}]}`, base+2001, base+2000)
		require.NoError(t, ex.processAccountPosition(t.Context(), asset.Spot, event), "processAccountPosition must not error")
		polled := pollHeld(t, ex, requested)
		_, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
		require.NoError(t, err, "UpdateAccountBalances must not error for the later poll")
		close(release)
		waitPolled(t, polled)
		assert.Equal(t, map[currency.Code]accounts.Balance{currency.BTC: btc(1, 0), currency.USDT: usdt}, storedBalances(t, ex), "the later snapshot's balance should stand")
	})

	t.Run("snapshot in the millisecond of an event and another snapshot during its request", func(t *testing.T) {
		t.Parallel()
		// The poll keeps the event's balance and otherwise shows what the other snapshot does, so neither may be the later
		var requests atomic.Int32
		ex, requested, release := heldPollExchange(t, func(int32) string {
			requests.Add(1)
			return fmt.Sprintf(`{"updateTime":%d,%s}`, base+2000, snapshot)
		})
		polled := pollHeld(t, ex, requested)
		_, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
		require.NoError(t, err, "UpdateAccountBalances must not error for the other poll")
		event := fmt.Appendf(nil, `{"e":"outboundAccountPosition","E":%d,"u":%d,"B":[{"a":"BTC","f":"0.5","l":"0.5"}]}`, base+2001, base+2000)
		require.NoError(t, ex.processAccountPosition(t.Context(), asset.Spot, event), "processAccountPosition must not error")
		close(release)
		waitPolled(t, polled)
		assert.Equal(t, map[currency.Code]accounts.Balance{currency.BTC: btc(0.5, 0.5), currency.USDT: usdt}, storedBalances(t, ex), "the event's balance should stand")
		assert.Equal(t, int32(2), requests.Load(), "the poll should not ask again once it keeps the event's balance")
	})

	t.Run("snapshot older than a stored snapshot", func(t *testing.T) {
		t.Parallel()
		// The first poll's reply lands after a second poll has stored a later snapshot, with no event for the changes
		// between them, which the stream misses while it is down
		ex, requested, release := heldPollExchange(t, func(request int32) string {
			if request == 1 {
				return fmt.Sprintf(`{"updateTime":%d,"balances":[{"asset":"BTC","free":"0.75","locked":"0"},{"asset":"USDT","free":"100","locked":"0"},{"asset":"ETH","free":"3","locked":"0"}]}`, base+1000)
			}
			return fmt.Sprintf(`{"updateTime":%d,%s}`, base+2000, snapshot)
		})
		polled := pollHeld(t, ex, requested)
		_, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
		require.NoError(t, err, "UpdateAccountBalances must not error for the later poll")
		close(release)
		waitPolled(t, polled)
		assert.Equal(t, map[currency.Code]accounts.Balance{currency.BTC: btc(1, 0), currency.USDT: usdt}, storedBalances(t, ex), "the later snapshot's balances should stand")
	})

	t.Run("the caller of an overtaken snapshot", func(t *testing.T) {
		t.Parallel()
		// An event and another poll's later snapshot are stored while the first poll waits for its reply
		var requests atomic.Int32
		var ex *Exchange
		ex = newTradingTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			reply := fmt.Sprintf(`{"updateTime":%d,%s}`, base+3000, snapshot)
			if requests.Add(1) == 1 {
				event := fmt.Appendf(nil, `{"e":"outboundAccountPosition","E":%d,"u":%d,"B":[{"a":"BTC","f":"0.5","l":"0.5"}]}`, base+2001, base+2000)
				assert.NoError(t, ex.processAccountPosition(t.Context(), asset.Spot, event), "processAccountPosition should not error")
				_, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
				assert.NoError(t, err, "UpdateAccountBalances should not error for the other poll")
				reply = fmt.Sprintf(`{"updateTime":%d,"balances":[{"asset":"BTC","free":"0.75","locked":"0"},{"asset":"USDT","free":"90","locked":"0"}]}`, base+1000)
			}
			_, err := w.Write([]byte(reply))
			assert.NoError(t, err, "Write should not error")
		})
		got, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		require.Len(t, got, 1, "UpdateAccountBalances must return the main account")
		assert.Equal(t, 0.75, got[0].Balances[currency.BTC].Free, "a currency that the stream has reported since should have the reply's balance, as the others do")
		assert.Equal(t, 90.0, got[0].Balances[currency.USDT].Free, "a currency that the stream has not reported should have the reply's balance")
		assert.Equal(t, map[currency.Code]accounts.Balance{currency.BTC: btc(1, 0), currency.USDT: usdt}, storedBalances(t, ex), "the later snapshot's balances should stand in the store")
	})

	t.Run("event predating a stored snapshot is not relayed", func(t *testing.T) {
		t.Parallel()
		ex := newTradingTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprintf(w, `{"updateTime":%d,%s}`, base+2000, snapshot)
		})
		_, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		require.NoError(t, ex.processAccountPosition(t.Context(), asset.Spot, olderEvent), "processAccountPosition must not error")
		assert.Empty(t, ex.Websocket.DataHandler.C, "an event older than the stored snapshot should not be relayed")
	})

	t.Run("another account's snapshot", func(t *testing.T) {
		t.Parallel()
		// The stream reports the configured account, so another account's snapshot neither keeps the stream's balances
		// nor holds back its later events
		ex := newTradingTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprintf(w, `{"updateTime":%d,%s}`, base+5000, snapshot)
		})
		other := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "other-key", Secret: "other-secret"})
		_, err := ex.UpdateAccountBalances(other, asset.Spot)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		require.NoError(t, ex.processAccountPosition(t.Context(), asset.Spot, olderEvent), "processAccountPosition must not error")
		balance, err := ex.Accounts.GetBalance("", &accounts.Credentials{Key: "test-key", Secret: "test-secret"}, asset.Spot, currency.BTC)
		require.NoError(t, err, "GetBalance must not error")
		assert.Equal(t, 0.5, balance.Free, "the configured account's event should be stored")
	})

	t.Run("later snapshots of a new configured account", func(t *testing.T) {
		t.Parallel()
		// The old account's later snapshot does not order the new account's, each of which replaces the one before
		var polls atomic.Int32
		ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			reply := fmt.Sprintf(`{"updateTime":%d,"balances":[{"asset":"BTC","free":"1","locked":"0"}]}`, base+3000)
			if r.Header.Get("X-MBX-APIKEY") != "test-key" {
				n := polls.Add(1)
				reply = fmt.Sprintf(`{"updateTime":%d,"balances":[{"asset":"BTC","free":"%d","locked":"0"}]}`, base+1000*int64(n), 10*n)
			}
			_, err := w.Write([]byte(reply))
			assert.NoError(t, err, "Write should not error")
		})
		_, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
		require.NoError(t, err, "UpdateAccountBalances must not error for the old account")
		creds := &accounts.Credentials{Key: "new-key", Secret: "new-secret"}
		ex.SetCredentials(creds)
		for _, free := range []float64{10, 20} {
			_, err = ex.UpdateAccountBalances(t.Context(), asset.Spot)
			require.NoError(t, err, "UpdateAccountBalances must not error for the new account")
			balance, err := ex.Accounts.GetBalance("", creds, asset.Spot, currency.BTC)
			require.NoError(t, err, "GetBalance must not error for the new account")
			assert.Equalf(t, free, balance.Free, "the new account's snapshot holding %v BTC should be stored", free)
		}
	})

	t.Run("snapshot of a new configured account", func(t *testing.T) {
		t.Parallel()
		// The old account's snapshot a millisecond after its event left the event's currency out, and the new account's
		// snapshot, of the event's millisecond or the one before, is stored as it is
		for _, tc := range []struct {
			name       string
			updateTime int64
		}{
			{"before the old account's event", base + 1999},
			{"in the old account's event's millisecond", base + 2000},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					if r.Header.Get("X-MBX-APIKEY") == "test-key" {
						_, _ = fmt.Fprintf(w, `{"updateTime":%d,"balances":[{"asset":"USDT","free":"100","locked":"0"}]}`, base+2001)
						return
					}
					_, _ = fmt.Fprintf(w, `{"updateTime":%d,%s}`, tc.updateTime, snapshot)
				})
				event := fmt.Appendf(nil, `{"e":"outboundAccountPosition","E":%d,"u":%d,"B":[{"a":"BTC","f":"0.5","l":"0.5"}]}`, base+2001, base+2000)
				require.NoError(t, ex.processAccountPosition(t.Context(), asset.Spot, event), "processAccountPosition must not error")
				_, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
				require.NoError(t, err, "UpdateAccountBalances must not error for the old account")
				require.Equal(t, map[currency.Code]accounts.Balance{currency.USDT: usdt}, storedBalances(t, ex), "the old account's snapshot must leave the event's currency out")
				creds := &accounts.Credentials{Key: "new-key", Secret: "new-secret"}
				ex.SetCredentials(creds)
				_, err = ex.UpdateAccountBalances(t.Context(), asset.Spot)
				require.NoError(t, err, "UpdateAccountBalances must not error for the new account")
				balance, err := ex.Accounts.GetBalance("", creds, asset.Spot, currency.BTC)
				require.NoError(t, err, "GetBalance must not error for the new account")
				assert.Equal(t, 1.0, balance.Free, "the new account's snapshot balance should be stored")
			})
		}
	})
}

func TestKeepStreamedSpotBalances(t *testing.T) {
	t.Parallel()
	eventTime := time.UnixMilli(1791285060000)
	event := func(code currency.Code, free string, updated time.Time) []byte {
		return fmt.Appendf(nil, `{"e":"outboundAccountPosition","E":%d,"u":%d,"B":[{"a":%q,"f":%q,"l":"0"}]}`, updated.UnixMilli()+1, updated.UnixMilli(), code, free)
	}
	rest := accounts.Balance{Total: 2, Free: 2}
	creds := &accounts.Credentials{Key: "other-key", Secret: "other-secret"} // Not the exchange's own
	for _, tc := range []struct {
		name string
		// asOf is the reply's account update time. The stream reports BTC before the request, and since it, two milliseconds
		// later or in the same one, that no ETH is left
		asOf             time.Time
		same             bool
		keptBTC, keptETH bool
	}{
		{name: "account updated before the events", asOf: eventTime.Add(-time.Millisecond), keptBTC: true, keptETH: true},
		{name: "account updated in the first event's millisecond", asOf: eventTime, keptETH: true},
		{name: "account updated in the millisecond of both events", asOf: eventTime, same: true, keptETH: true},
		{name: "account updated between the events", asOf: eventTime.Add(time.Millisecond), keptETH: true},
		{name: "account updated in the second event's millisecond", asOf: eventTime.Add(2 * time.Millisecond), keptETH: true},
		{name: "account updated after the events", asOf: eventTime.Add(3 * time.Millisecond)},
		{name: "no account update time"},
	} {
		for _, leftOut := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{true: ", without the currencies"}[leftOut], func(t *testing.T) {
				t.Parallel()
				ex := newSilentTestExchange(t)
				ctx := accounts.DeployCredentialsToContext(t.Context(), creds)
				require.NoError(t, ex.processAccountPosition(ctx, asset.Spot, event(currency.BTC, "1", eventTime)), "processAccountPosition must not error for BTC")
				number := ex.balanceOrder.number.Add(1)
				second := eventTime.Add(2 * time.Millisecond)
				if tc.same {
					second = eventTime
				}
				require.NoError(t, ex.processAccountPosition(ctx, asset.Spot, event(currency.ETH, "0", second)), "processAccountPosition must not error for ETH")
				reply := accounts.NewSubAccount(asset.Spot, "")
				reply.Balances.Set(currency.USDT, rest)
				if !leftOut {
					reply.Balances.Set(currency.BTC, rest)
					reply.Balances.Set(currency.ETH, rest)
				}
				exp := maps.Clone(reply.Balances)
				stored, err := ex.Accounts.CurrencyBalances(creds, asset.Spot)
				require.NoError(t, err, "CurrencyBalances must not error")
				require.Len(t, stored, 2, "the events' balances must be stored")
				if tc.keptBTC {
					exp[currency.BTC] = stored[currency.BTC]
				}
				if tc.keptETH {
					exp[currency.ETH] = stored[currency.ETH]
				}
				for range 2 { // As a second reply can predate the events too
					got := &accounts.SubAccount{AssetType: asset.Spot, Balances: maps.Clone(reply.Balances)}
					ex.keepStreamedSpotBalances(creds, got, tc.asOf, number)
					assert.Equal(t, exp, got.Balances, "only the currencies that the stream may have reported since should take their stored balances")
				}
			})
		}
	}

	t.Run("leaves the reply's balances", func(t *testing.T) {
		t.Parallel()
		for _, stored := range []bool{true, false} {
			t.Run(map[bool]string{true: "for another account's event", false: "for an event whose balance was not stored"}[stored], func(t *testing.T) {
				t.Parallel()
				ex := newSilentTestExchange(t)
				// The default account has an event and its balance either way, for a lookup under the wrong account to find
				require.NoError(t, ex.processAccountPosition(t.Context(), asset.Spot, event(currency.BTC, "1", eventTime)), "processAccountPosition must not error")
				if stored {
					held := accounts.NewSubAccount(asset.Spot, "")
					held.Balances.Set(currency.BTC, accounts.Balance{Total: 3, Free: 3})
					require.NoError(t, ex.Accounts.Save(accounts.DeployCredentialsToContext(t.Context(), creds), accounts.SubAccounts{held}, true), "Save must not error")
				} else {
					ex.balanceOrder.stateOf(creds, asset.Spot).events[currency.BTC.Item] = spotBalanceEvent{updated: eventTime, number: 2}
				}
				reply := accounts.NewSubAccount(asset.Spot, "")
				reply.Balances.Set(currency.BTC, rest)
				exp := maps.Clone(reply.Balances)
				ex.keepStreamedSpotBalances(creds, reply, eventTime.Add(-time.Millisecond), 1)
				assert.Equal(t, exp, reply.Balances, "the reply should keep its balances")
			})
		}
	})
}

func TestStateOf(t *testing.T) {
	t.Parallel()
	var o balanceOrder
	creds := accounts.Credentials{Key: "test-key", Secret: "test-secret"}
	state := o.stateOf(&creds, asset.Options)
	require.NotNil(t, state, "stateOf must add an account's state on first use")
	same, other, subAccount := creds, creds, creds
	other.Key, subAccount.SubAccount = "other-key", "sub"
	state.events[currency.BTC.Item] = spotBalanceEvent{number: 1}
	for name, c := range map[string]*accounts.Credentials{"another account": &other, "a sub-account": &subAccount} {
		assert.NotSamef(t, state, o.stateOf(c, asset.Options), "%s should have a state of its own", name)
		assert.Emptyf(t, o.stateOf(c, asset.Options).events, "%s should have none of the account's events", name)
	}
	assets := e.GetAssetTypes(false)
	states := make(map[*balanceState]bool, len(assets))
	for _, a := range assets {
		states[o.stateOf(&same, a)] = true
	}
	assert.Len(t, states, len(assets), "each asset should have a state of its own")
	assert.Same(t, state, o.stateOf(&same, asset.Options), "stateOf should return the state it added")
	assert.Len(t, o.states, len(assets)+2, "stateOf should add each state once")
}

func TestUserDataEventPayloads(t *testing.T) { //nolint:tparallel // the events decode in the fixture's order, so they run in order while the test runs in parallel
	t.Parallel()
	exp := []any{
		&WebsocketAccountPosition{
			EventType:             "outboundAccountPosition",
			EventTime:             types.Time(time.UnixMilli(1791285058131)),
			LastAccountUpdateTime: types.Time(time.UnixMilli(1791285058130)),
			Balances: []WebsocketAccountBalance{
				{
					Asset:  currency.BTC,
					Free:   0.25,
					Locked: 0.01,
				},
				{
					Asset:  currency.USDT,
					Free:   1000,
					Locked: 250,
				},
			},
		},
		&WebsocketAccountPosition{
			EventType:             "outboundAccountPosition",
			EventTime:             types.Time(time.UnixMilli(1791285058231)),
			LastAccountUpdateTime: types.Time(time.UnixMilli(1791285058230)),
			Balances: []WebsocketAccountBalance{
				{
					Asset:  currency.BTC,
					Free:   0.5,
					Locked: 0.02,
				},
			},
		},
		&WebsocketBalanceUpdate{
			EventType:    "balanceUpdate",
			EventTime:    types.Time(time.UnixMilli(1791285058331)),
			Asset:        currency.USDT,
			BalanceDelta: 100,
			ClearTime:    types.Time(time.UnixMilli(1791285058329)),
		},
		&WebsocketExecutionReport{
			EventType:               "executionReport",
			EventTime:               types.Time(time.Unix(1791285059, 0)),
			Symbol:                  "BTCUSDT",
			ClientOrderID:           "web_6a1b2c3d4e5f",
			Side:                    "BUY",
			OrderType:               "LIMIT",
			TimeInForce:             "GTC",
			OrderQuantity:           0.01,
			OrderPrice:              86000,
			OrderListID:             -1,
			CurrentExecutionType:    "NEW",
			CurrentOrderStatus:      "NEW",
			OrderRejectReason:       "NONE",
			OrderID:                 5340845958,
			TransactionTime:         types.Time(time.UnixMilli(1791285058999)),
			TradeID:                 -1,
			ExecutionID:             11388173160,
			IsOrderOnBook:           true,
			OrderCreationTime:       types.Time(time.UnixMilli(1791285058999)),
			WorkingTime:             types.Time(time.UnixMilli(1791285058999)),
			SelfTradePreventionMode: "EXPIRE_MAKER",
		},
		&WebsocketExecutionReport{
			EventType:                              "executionReport",
			EventTime:                              types.Time(time.Unix(1791285060, 0)),
			Symbol:                                 "BTCUSDT",
			ClientOrderID:                          "web_6a1b2c3d4e5f",
			Side:                                   "BUY",
			OrderType:                              "LIMIT",
			TimeInForce:                            "GTC",
			OrderQuantity:                          0.01,
			OrderPrice:                             86000,
			OrderListID:                            -1,
			CurrentExecutionType:                   "TRADE",
			CurrentOrderStatus:                     "PARTIALLY_FILLED",
			OrderRejectReason:                      "NONE",
			OrderID:                                5340845958,
			LastExecutedQuantity:                   0.004,
			CumulativeFilledQuantity:               0.004,
			LastExecutedPrice:                      86000,
			CommissionAmount:                       0.000004,
			CommissionAsset:                        currency.BTC,
			TransactionTime:                        types.Time(time.UnixMilli(1791285059999)),
			TradeID:                                6739450700,
			ExecutionID:                            11388173170,
			IsOrderOnBook:                          true,
			IsMaker:                                true,
			Ignore:                                 true,
			OrderCreationTime:                      types.Time(time.UnixMilli(1791285058999)),
			CumulativeQuoteAssetTransactedQuantity: 344,
			LastQuoteAssetTransactedQuantity:       344,
			WorkingTime:                            types.Time(time.UnixMilli(1791285058999)),
			SelfTradePreventionMode:                "EXPIRE_MAKER",
		},
		&WebsocketExecutionReport{
			EventType:               "executionReport",
			EventTime:               types.Time(time.Unix(1791285061, 0)),
			Symbol:                  "BTCUSDT",
			ClientOrderID:           "cancel_7f8e9d",
			Side:                    "SELL",
			OrderType:               "LIMIT_MAKER",
			TimeInForce:             "GTC",
			OrderQuantity:           0.02,
			OrderPrice:              87000,
			OrderListID:             -1,
			OriginalClientOrderID:   "web_1a2b3c",
			CurrentExecutionType:    "CANCELED",
			CurrentOrderStatus:      "CANCELED",
			OrderRejectReason:       "NONE",
			OrderID:                 5340845960,
			TransactionTime:         types.Time(time.UnixMilli(1791285060999)),
			TradeID:                 -1,
			ExecutionID:             11388173180,
			OrderCreationTime:       types.Time(time.Unix(1791285050, 0)),
			SelfTradePreventionMode: "NONE",
		},
		&WebsocketExecutionReport{
			EventType:               "executionReport",
			EventTime:               types.Time(time.Unix(1791285062, 0)),
			Symbol:                  "BTCUSDT",
			ClientOrderID:           "oto_pending_leg",
			Side:                    "SELL",
			OrderType:               "TAKE_PROFIT_LIMIT",
			TimeInForce:             "GTC",
			OrderQuantity:           0.01,
			OrderPrice:              90000,
			StopPrice:               89000,
			OrderListID:             21,
			CurrentExecutionType:    "NEW",
			CurrentOrderStatus:      "PENDING_NEW",
			OrderRejectReason:       "NONE",
			OrderID:                 5340845961,
			TransactionTime:         types.Time(time.UnixMilli(1791285061999)),
			TradeID:                 -1,
			ExecutionID:             11388173190,
			OrderCreationTime:       types.Time(time.UnixMilli(1791285061999)),
			SelfTradePreventionMode: "NONE",
		},
		&WebsocketExecutionReport{
			EventType:                              "executionReport",
			EventTime:                              types.Time(time.UnixMilli(1499405658658)),
			Symbol:                                 "BTCUSDT",
			ClientOrderID:                          "mUvoqJxFIILMdfAW5iGSOW",
			Side:                                   "SELL",
			OrderType:                              "STOP_LOSS_LIMIT",
			TimeInForce:                            "GTC",
			OrderQuantity:                          1,
			OrderPrice:                             0.1026441,
			StopPrice:                              0.102,
			IcebergQuantity:                        0.1,
			OrderListID:                            2,
			OriginalClientOrderID:                  "iuVNVJYYrByz6C4yGOPPK0",
			CurrentExecutionType:                   "TRADE_PREVENTION",
			CurrentOrderStatus:                     "EXPIRED_IN_MATCH",
			OrderRejectReason:                      "NONE",
			OrderID:                                4293153,
			LastExecutedQuantity:                   0.2,
			CumulativeFilledQuantity:               0.3,
			LastExecutedPrice:                      0.1026441,
			CommissionAmount:                       0.000001,
			CommissionAsset:                        currency.BNB,
			TransactionTime:                        types.Time(time.UnixMilli(1499405658657)),
			TradeID:                                12345,
			PreventedMatchID:                       3,
			ExecutionID:                            8641984,
			IsOrderOnBook:                          true,
			IsMaker:                                true,
			Ignore:                                 true,
			OrderCreationTime:                      types.Time(time.UnixMilli(1499405658657)),
			CumulativeQuoteAssetTransactedQuantity: 0.03079323,
			LastQuoteAssetTransactedQuantity:       0.02052882,
			QuoteOrderQuantity:                     0.05,
			WorkingTime:                            types.Time(time.UnixMilli(1499405658657)),
			SelfTradePreventionMode:                "EXPIRE_TAKER",
			TrailingDeltaInBasisPoints:             4,
			TrailingTime:                           1668680518494,
			StrategyID:                             1,
			StrategyType:                           1000000,
			PreventedQuantity:                      3,
			LastPreventedQuantity:                  3,
			TradeGroupID:                           1,
			CounterOrderID:                         37,
			CounterSymbol:                          "BTCUSDT",
			PreventedExecutionQuantity:             2.123456,
			PreventedExecutionPrice:                0.10000001,
			PreventedExecutionQuoteQuantity:        0.21234562,
			EffectiveSelfTradePreventionMode:       SelfTradePreventionModeExpireBoth,
			MatchType:                              "ONE_PARTY_TRADE_REPORT",
			AllocationID:                           1234,
			WorkingFloor:                           "SOR",
			UsedSOR:                                true,
			PeggedPriceType:                        "PRIMARY_PEG",
			PeggedOffsetType:                       "PRICE_LEVEL",
			PeggedOffsetValue:                      5,
			PeggedPrice:                            1,
			ExpiryReason:                           "INSUFFICIENT_LIQUIDITY",
		},
		&WebsocketListStatus{
			EventType:         "listStatus",
			EventTime:         types.Time(time.UnixMilli(1564035303637)),
			Symbol:            "BTCUSDT",
			OrderListID:       2,
			ContingencyType:   "OCO",
			ListStatusType:    "EXEC_STARTED",
			ListOrderStatus:   "EXECUTING",
			ListRejectReason:  "NONE",
			ListClientOrderID: "F4QN4G8DlFATFlIUQ0cjdD",
			TransactionTime:   types.Time(time.UnixMilli(1564035303625)),
			Orders: []WebsocketListStatusOrder{
				{
					Symbol:        "BTCUSDT",
					OrderID:       17,
					ClientOrderID: "AJYsMjErWJesZvqlJCTUgL",
				},
				{
					Symbol:        "BTCUSDT",
					OrderID:       18,
					ClientOrderID: "bfYPSQdLoqAJeNrOr9adzq",
				},
			},
		},
		&WebsocketExternalLockUpdate{
			EventType:       "externalLockUpdate",
			EventTime:       types.Time(time.UnixMilli(1581557507324)),
			Asset:           currency.BNB,
			Delta:           10,
			TransactionTime: types.Time(time.UnixMilli(1581557507268)),
		},
	}
	lines := fixtureLines(t, "testdata/wsSpotUserData.jsonl")
	require.Len(t, lines, len(exp), "fixture must hold an event per expected payload")
	// The events decode in the fixture's order, so each also checks that a decode keeps nothing from the events before
	for i, line := range lines {
		t.Run("event "+strconv.Itoa(i)+" "+reflect.TypeOf(exp[i]).Elem().Name(), func(t *testing.T) {
			event, _, _, err := jsonparser.Get(line, "event")
			require.NoErrorf(t, err, "event %d must be present", i)
			got := reflect.New(reflect.TypeOf(exp[i]).Elem()).Interface()
			require.NoErrorf(t, json.Unmarshal(event, got), "Unmarshal must not error for event %d", i)
			assert.Equalf(t, exp[i], got, "event %d should decode every field", i)
		})
	}
}

func TestProcessExecutionReport(t *testing.T) {
	t.Parallel()
	// Margin's order queries carry no trailing delta, so a margin trailing stop is relayed as the stop loss it reads back as
	marginTypes := map[order.Type]order.Type{order.TrailingStop: order.StopMarket, order.TrailingStopLimit: order.StopLimit}
	t.Run("relays the amounts REST reports", func(t *testing.T) {
		t.Parallel()
		// REST works out an order's remaining amount and average price in decimal arithmetic, so the stream does too, or the
		// store would change them on every update from the other source
		ex := newTestExchange(t)
		event := []byte(`{"e":"executionReport","E":1791285060000,"s":"BTCUSDT","c":"gct-decimal","S":"BUY","o":"LIMIT","f":"GTC","q":"0.30000000","p":"3.00000000","P":"0.00000000","x":"TRADE","X":"PARTIALLY_FILLED","r":"NONE","i":1,"l":"0.10000000","z":"0.10000000","L":"3.00000000","n":"0","N":null,"T":1791285060000,"t":7,"O":1791285059000,"Z":"0.30000000","Y":"0.30000000","Q":"0.00000000"}`)
		require.NoError(t, ex.processExecutionReport(t.Context(), asset.Spot, event), "processExecutionReport must not error")
		exp := []any{&order.Detail{
			Price:                3,
			Amount:               0.3,
			AverageExecutedPrice: 3,
			ExecutedAmount:       0.1,
			RemainingAmount:      0.2,
			Cost:                 0.3,
			CostAsset:            currency.USDT,
			Exchange:             t.Name(),
			OrderID:              "1",
			ClientOrderID:        "gct-decimal",
			Type:                 order.Limit,
			Side:                 order.Buy,
			Status:               order.PartiallyFilled,
			AssetType:            asset.Spot,
			Date:                 time.UnixMilli(1791285059000),
			LastUpdated:          time.UnixMilli(1791285060000),
			Pair:                 currency.NewPairWithDelimiter("BTC", "USDT", "-"),
			TimeInForce:          order.GoodTillCancel,
			Trades: []order.TradeHistory{{
				Price:     3,
				Amount:    0.1,
				Exchange:  t.Name(),
				TID:       "7",
				Type:      order.Limit,
				Side:      order.Buy,
				Timestamp: time.UnixMilli(1791285060000),
				Total:     0.3,
			}},
		}}
		assert.Equal(t, exp, relayedPayloads(ex), "processExecutionReport should relay the amounts REST reports")
	})

	t.Run("closes an order when its status is final", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		event := []byte(`{"e":"executionReport","E":1791285061000,"s":"BTCUSDT","c":"gct-filled","S":"BUY","o":"LIMIT","f":"GTC","q":"0.3","p":"3","P":"0","x":"TRADE","X":"FILLED","r":"NONE","i":2,"l":"0.3","z":"0.3","L":"3","n":"0","N":null,"T":1791285061000,"t":8,"O":1791285059000,"Z":"0.9","Y":"0.9","Q":"0"}`)
		require.NoError(t, ex.processExecutionReport(t.Context(), asset.Spot, event), "processExecutionReport must not error")
		d := relayedOrder(t, ex)
		assert.Equal(t, order.Filled, d.Status, "the order should carry the filled status")
		assert.Equal(t, time.UnixMilli(1791285061000), d.CloseTime, "the order should close at the transaction time")
	})

	t.Run("relays each execution with its own fill", func(t *testing.T) {
		t.Parallel()
		// Each row is an update of its own order. Takers with a limit fill at better prices than their limits, makers
		// at their limits and triggered orders away from their stop prices, and a buy's later fills follow 0.1 filled
		// at 3 and a sell's 0.1 filled at 3.3, so the rows tell a fill's own price and quantity from the order's limit,
		// stop price, size, average price and cumulative quantity
		const (
			limitBuy  = `"o":"LIMIT","S":"BUY","p":"3.1","P":"0","Q":"0",`
			limitSell = `"o":"LIMIT","S":"SELL","p":"3.1","P":"0","Q":"0",`
			noTrade   = `,"n":"0","N":null,"m":false`
		)
		for _, tc := range []struct {
			name, event string
			only        asset.Item
			exp         order.Detail
		}{
			{
				name:  "fill below the limit price",
				event: limitBuy + `"f":"GTC","q":"0.3","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3","t":9,"Z":"0.3","Y":"0.3","n":"0.0001","N":"BTC","m":false`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, AverageExecutedPrice: 3, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 0.3, FeeAsset: currency.BTC,
					Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "9", Total: 0.3}},
				},
			},
			{
				name:  "final fill below the limit price",
				event: limitBuy + `"f":"GTC","q":"0.3","x":"TRADE","X":"FILLED","l":"0.2","z":"0.3","L":"3.03","t":10,"Z":"0.906","Y":"0.606","n":"0.0002","N":"BTC","m":false`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, AverageExecutedPrice: 3.02, ExecutedAmount: 0.3, Cost: 0.906, FeeAsset: currency.BTC, Type: order.Limit,
					Side: order.Buy, Status: order.Filled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3.03, Amount: 0.2, Fee: 0.0002, FeeAsset: "BTC", TID: "10", Total: 0.606}},
				},
			},
			{
				name:  "second fill of a market order",
				event: `"o":"MARKET","S":"BUY","p":"0","P":"0","Q":"0","f":"GTC","q":"0.3","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"3.02","t":11,"Z":"0.602","Y":"0.302","n":"0.0001","N":"BTC","m":false`,
				exp: order.Detail{
					Amount: 0.3, AverageExecutedPrice: 3.01, ExecutedAmount: 0.2, RemainingAmount: 0.1, Cost: 0.602, FeeAsset: currency.BTC, Type: order.Market,
					Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3.02, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "11", Total: 0.302}},
				},
			},
			{
				name:  "final fill of a market order sized in quote currency",
				event: `"o":"MARKET","S":"BUY","p":"0","P":"0","Q":"0.906","f":"GTC","q":"0.3","x":"TRADE","X":"FILLED","l":"0.2","z":"0.3","L":"3.03","t":12,"Z":"0.906","Y":"0.606","n":"0.0002","N":"BTC","m":false`,
				exp: order.Detail{
					Amount: 0.3, QuoteAmount: 0.906, AverageExecutedPrice: 3.02, ExecutedAmount: 0.3, Cost: 0.906, FeeAsset: currency.BTC, Type: order.Market,
					Side: order.Buy, Status: order.Filled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3.03, Amount: 0.2, Fee: 0.0002, FeeAsset: "BTC", TID: "12", Total: 0.606}},
				},
			},
			{
				name:  "second fill of an immediate-or-cancel order",
				event: limitBuy + `"f":"IOC","q":"0.3","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"3.02","t":13,"Z":"0.602","Y":"0.302","n":"0.0001","N":"BTC","m":false`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, AverageExecutedPrice: 3.01, ExecutedAmount: 0.2, RemainingAmount: 0.1, Cost: 0.602, FeeAsset: currency.BTC,
					Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.ImmediateOrCancel,
					Trades: []order.TradeHistory{{Price: 3.02, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "13", Total: 0.302}},
				},
			},
			{
				name:  "final fill of an immediate-or-cancel order",
				event: limitBuy + `"f":"IOC","q":"0.3","x":"TRADE","X":"FILLED","l":"0.2","z":"0.3","L":"3.03","t":15,"Z":"0.906","Y":"0.606","n":"0.0002","N":"BTC","m":false`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, AverageExecutedPrice: 3.02, ExecutedAmount: 0.3, Cost: 0.906, FeeAsset: currency.BTC, Type: order.Limit,
					Side: order.Buy, Status: order.Filled, TimeInForce: order.ImmediateOrCancel,
					Trades: []order.TradeHistory{{Price: 3.03, Amount: 0.2, Fee: 0.0002, FeeAsset: "BTC", TID: "15", Total: 0.606}},
				},
			},
			{
				name:  "final fill of a fill-or-kill order",
				event: limitBuy + `"f":"FOK","q":"0.3","x":"TRADE","X":"FILLED","l":"0.2","z":"0.3","L":"3.03","t":14,"Z":"0.906","Y":"0.606","n":"0.0002","N":"BTC","m":false`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, AverageExecutedPrice: 3.02, ExecutedAmount: 0.3, Cost: 0.906, FeeAsset: currency.BTC, Type: order.Limit,
					Side: order.Buy, Status: order.Filled, TimeInForce: order.FillOrKill,
					Trades: []order.TradeHistory{{Price: 3.03, Amount: 0.2, Fee: 0.0002, FeeAsset: "BTC", TID: "14", Total: 0.606}},
				},
			},
			{
				name:  "fill of a triggered stop-limit order",
				event: `"o":"STOP_LOSS_LIMIT","S":"BUY","p":"3.1","P":"3","Q":"0","f":"GTC","q":"0.3","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3.03","t":16,"Z":"0.303","Y":"0.303","n":"0.0001","N":"BTC","m":false`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, TriggerPrice: 3, AverageExecutedPrice: 3.03, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 0.303,
					FeeAsset: currency.BTC, Type: order.StopLimit, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3.03, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "16", Total: 0.303}},
				},
			},
			{
				name:  "maker fill of a post-only order",
				event: `"o":"LIMIT_MAKER","S":"BUY","p":"3.1","P":"0","Q":"0","f":"GTC","q":"0.3","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3.1","t":17,"Z":"0.31","Y":"0.31","n":"0.0001","N":"BTC","m":true`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, AverageExecutedPrice: 3.1, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 0.31, FeeAsset: currency.BTC,
					Type: order.LimitMaker, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.PostOnly,
					Trades: []order.TradeHistory{{Price: 3.1, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "17", IsMaker: true, Total: 0.31}},
				},
			},
			{
				name:  "second fill of a sell above the limit price",
				event: limitSell + `"f":"GTC","q":"0.3","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"3.2","t":18,"Z":"0.65","Y":"0.32","n":"0.00032","N":"USDT","m":false`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, AverageExecutedPrice: 3.25, ExecutedAmount: 0.2, RemainingAmount: 0.1, Cost: 0.65, FeeAsset: currency.USDT,
					Type: order.Limit, Side: order.Sell, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3.2, Amount: 0.1, Fee: 0.00032, FeeAsset: "USDT", TID: "18", Total: 0.32}},
				},
			},
			{
				name:  "fill of a triggered take-profit-limit sell",
				event: `"o":"TAKE_PROFIT_LIMIT","S":"SELL","p":"3.1","P":"3.15","Q":"0","f":"GTC","q":"0.3","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3.17","t":19,"Z":"0.317","Y":"0.317","n":"0.000317","N":"USDT","m":false`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, TriggerPrice: 3.15, AverageExecutedPrice: 3.17, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 0.317,
					FeeAsset: currency.USDT, Type: order.TakeProfitLimit, Side: order.Sell, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3.17, Amount: 0.1, Fee: 0.000317, FeeAsset: "USDT", TID: "19", Total: 0.317}},
				},
			},
			{
				name:  "fill of a margin order",
				only:  asset.Margin,
				event: limitBuy + `"f":"GTC","q":"0.3","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3","t":26,"Z":"0.3","Y":"0.3","n":"0.0001","N":"BTC","m":false`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, AverageExecutedPrice: 3, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 0.3, FeeAsset: currency.BTC,
					Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "26", Total: 0.3}},
				},
			},
			{
				name:  "later fill whose average price does not terminate",
				event: limitBuy + `"f":"GTC","q":"0.4","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.3","L":"3.01","t":27,"Z":"0.901","Y":"0.301","n":"0.0001","N":"BTC","m":false`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.4, AverageExecutedPrice: 0.901 / 0.3, ExecutedAmount: 0.3, RemainingAmount: 0.1, Cost: 0.901, FeeAsset: currency.BTC,
					Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3.01, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "27", Total: 0.301}},
				},
			},
			{
				name:  "fill of a triggered stop-loss sell",
				event: `"o":"STOP_LOSS","S":"SELL","p":"0","P":"3","Q":"0","f":"GTC","q":"0.3","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"2.98","t":20,"Z":"0.298","Y":"0.298","n":"0.000298","N":"USDT","m":false`,
				exp: order.Detail{
					Amount: 0.3, TriggerPrice: 3, AverageExecutedPrice: 2.98, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 0.298, FeeAsset: currency.USDT,
					Type: order.StopMarket, Side: order.Sell, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 2.98, Amount: 0.1, Fee: 0.000298, FeeAsset: "USDT", TID: "20", Total: 0.298}},
				},
			},
			{
				name:  "maker fill after a taker fill",
				event: limitBuy + `"f":"GTC","q":"0.3","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"3.1","t":21,"Z":"0.61","Y":"0.31","n":"0.0001","N":"BTC","m":true`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, AverageExecutedPrice: 3.05, ExecutedAmount: 0.2, RemainingAmount: 0.1, Cost: 0.61, FeeAsset: currency.BTC,
					Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3.1, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "21", IsMaker: true, Total: 0.31}},
				},
			},
			{
				name:  "fill of an order list's limit leg",
				event: `"o":"LIMIT_MAKER","S":"SELL","p":"3.3","P":"0","Q":"0","f":"GTC","q":"0.3","g":2,"x":"TRADE","X":"FILLED","l":"0.3","z":"0.3","L":"3.3","t":23,"Z":"0.99","Y":"0.99","n":"0.00099","N":"USDT","m":true`,
				exp: order.Detail{
					Price: 3.3, Amount: 0.3, AverageExecutedPrice: 3.3, ExecutedAmount: 0.3, Cost: 0.99, FeeAsset: currency.USDT, Type: order.LimitMaker,
					Side: order.Sell, Status: order.Filled, TimeInForce: order.PostOnly,
					Trades: []order.TradeHistory{{Price: 3.3, Amount: 0.3, Fee: 0.00099, FeeAsset: "USDT", TID: "23", IsMaker: true, Total: 0.99}},
				},
			},
			{
				name:  "maker fill of an iceberg order",
				event: limitSell + `"f":"GTC","q":"0.3","F":"0.2","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3.1","t":24,"Z":"0.31","Y":"0.31","n":"0.00031","N":"USDT","m":true`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, AverageExecutedPrice: 3.1, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 0.31, FeeAsset: currency.USDT,
					Type: order.Limit, Side: order.Sell, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3.1, Amount: 0.1, Fee: 0.00031, FeeAsset: "USDT", TID: "24", IsMaker: true, Total: 0.31}},
				},
			},
			{
				name:  "fill of an order placed through smart order routing",
				only:  asset.Spot,
				event: limitBuy + `"f":"GTC","q":"0.3","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3","t":25,"Z":"0.3","Y":"0.3","n":"0.0001","N":"BTC","m":false,"uS":true`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, AverageExecutedPrice: 3, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 0.3, FeeAsset: currency.BTC,
					Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "25", Total: 0.3}},
				},
			},
			{
				name:  "first fill of a market buy sized in quote currency",
				event: `"o":"MARKET","S":"BUY","p":"0","P":"0","Q":"0.906","f":"GTC","q":"0.3","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3","t":27,"Z":"0.3","Y":"0.3","n":"0.0001","N":"BTC","m":false`,
				exp: order.Detail{
					Amount: 0.3, QuoteAmount: 0.906, AverageExecutedPrice: 3, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 0.3, FeeAsset: currency.BTC,
					Type: order.Market, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "27", Total: 0.3}},
				},
			},
			{
				name:  "fill with commission paid in BNB",
				event: limitSell + `"f":"GTC","q":"0.3","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3.2","t":28,"Z":"0.32","Y":"0.32","n":"0.0000004","N":"BNB","m":false`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, AverageExecutedPrice: 3.2, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 0.32, FeeAsset: currency.BNB,
					Type: order.Limit, Side: order.Sell, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3.2, Amount: 0.1, Fee: 0.0000004, FeeAsset: "BNB", TID: "28", Total: 0.32}},
				},
			},
			{
				name:  "fill of a triggered take-profit sell",
				event: `"o":"TAKE_PROFIT","S":"SELL","p":"0","P":"3.15","Q":"0","f":"GTC","q":"0.3","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3.17","t":29,"Z":"0.317","Y":"0.317","n":"0.000317","N":"USDT","m":false`,
				exp: order.Detail{
					Amount: 0.3, TriggerPrice: 3.15, AverageExecutedPrice: 3.17, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 0.317, FeeAsset: currency.USDT,
					Type: order.TakeProfitMarket, Side: order.Sell, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3.17, Amount: 0.1, Fee: 0.000317, FeeAsset: "USDT", TID: "29", Total: 0.317}},
				},
			},
			{
				name:  "maker fill of a triggered stop-limit order working on the book",
				event: `"o":"STOP_LOSS_LIMIT","S":"BUY","p":"3.1","P":"3","Q":"0","f":"GTC","q":"0.3","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3.1","t":30,"Z":"0.31","Y":"0.31","n":"0.0001","N":"BTC","m":true,"w":true,"W":1791285061000`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, TriggerPrice: 3, AverageExecutedPrice: 3.1, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 0.31,
					FeeAsset: currency.BTC, Type: order.StopLimit, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3.1, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "30", IsMaker: true, Total: 0.31}},
				},
			},
			{
				name:  "amended before a fill",
				only:  asset.Spot,
				event: limitBuy + `"f":"GTC","q":"0.2","x":"REPLACED","X":"NEW","l":"0","z":"0","L":"0","t":-1,"Z":"0","Y":"0"` + noTrade,
				exp: order.Detail{
					Price: 3.1, Amount: 0.2, RemainingAmount: 0.2, Type: order.Limit, Side: order.Buy, Status: order.New, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "sell amended before a fill",
				only:  asset.Spot,
				event: limitSell + `"f":"GTC","q":"0.2","x":"REPLACED","X":"NEW","l":"0","z":"0","L":"0","t":-1,"Z":"0","Y":"0"` + noTrade,
				exp: order.Detail{
					Price: 3.1, Amount: 0.2, RemainingAmount: 0.2, Type: order.Limit, Side: order.Sell, Status: order.New, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "amended after a partial fill",
				only:  asset.Spot,
				event: limitBuy + `"f":"GTC","q":"0.2","x":"REPLACED","X":"PARTIALLY_FILLED","l":"0","z":"0.1","L":"0","t":-1,"Z":"0.3","Y":"0"` + noTrade,
				exp: order.Detail{
					Price: 3.1, Amount: 0.2, AverageExecutedPrice: 3, ExecutedAmount: 0.1, RemainingAmount: 0.1, Cost: 0.3, Type: order.Limit, Side: order.Buy,
					Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "pending order amended",
				only:  asset.Spot,
				event: limitBuy + `"f":"GTC","q":"0.2","g":21,"x":"REPLACED","X":"PENDING_NEW","l":"0","z":"0","L":"0","t":-1,"Z":"0","Y":"0"` + noTrade,
				exp: order.Detail{
					Price: 3.1, Amount: 0.2, RemainingAmount: 0.2, Type: order.Limit, Side: order.Buy, Status: order.Pending, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "cancelled after a partial fill",
				event: limitBuy + `"f":"GTC","q":"0.3","C":"gct-placed","x":"CANCELED","X":"CANCELED","l":"0","z":"0.1","L":"0","t":-1,"Z":"0.3","Y":"0"` + noTrade,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, AverageExecutedPrice: 3, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 0.3, ClientOrderID: "gct-placed",
					Type: order.Limit, Side: order.Buy, Status: order.Cancelled, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "expired after a partial fill",
				event: limitBuy + `"f":"IOC","q":"0.3","x":"EXPIRED","X":"EXPIRED","l":"0","z":"0.1","L":"0","t":-1,"Z":"0.3","Y":"0","eR":"UNFILLED_IOC_QUANTITY_EXPIRED"` + noTrade,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, AverageExecutedPrice: 3, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 0.3, Type: order.Limit, Side: order.Buy,
					Status: order.Expired, TimeInForce: order.ImmediateOrCancel,
				},
			},
			{
				name:  "expired unfilled",
				event: limitBuy + `"f":"FOK","q":"0.3","x":"EXPIRED","X":"EXPIRED","l":"0","z":"0","L":"0","t":-1,"Z":"0","Y":"0","eR":"UNFILLED_FOK_ORDER_EXPIRED"` + noTrade,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, RemainingAmount: 0.3, Type: order.Limit, Side: order.Buy, Status: order.Expired, TimeInForce: order.FillOrKill,
				},
			},
			{
				name:  "market order expired after a partial fill",
				event: `"o":"MARKET","S":"BUY","p":"0","P":"0","Q":"0","f":"GTC","q":"0.3","x":"EXPIRED","X":"EXPIRED","l":"0","z":"0.1","L":"0","t":-1,"Z":"0.3","Y":"0","eR":"INSUFFICIENT_LIQUIDITY"` + noTrade,
				exp: order.Detail{
					Amount: 0.3, AverageExecutedPrice: 3, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 0.3, Type: order.Market, Side: order.Buy,
					Status: order.Expired, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "expired by the exchange",
				event: limitSell + `"f":"GTC","q":"0.3","x":"EXPIRED","X":"EXPIRED","l":"0","z":"0","L":"0","t":-1,"Z":"0","Y":"0","eR":"EXCHANGE_CANCELED"` + noTrade,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, RemainingAmount: 0.3, Type: order.Limit, Side: order.Sell, Status: order.Expired, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "expired by self-trade prevention before a fill",
				event: limitBuy + `"f":"GTC","q":"0.3","x":"TRADE_PREVENTION","X":"EXPIRED_IN_MATCH","l":"0","z":"0","L":"0","t":-1,"Z":"0","Y":"0","v":3,"A":"0.3","B":"0.3","u":1,"U":37,"Cs":"BTCUSDT","pl":"0.3","pL":"3","pY":"0.9"` + noTrade,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, Type: order.Limit, Side: order.Buy, Status: order.Expired, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "expired by self-trade prevention in an account in no trade group",
				event: limitBuy + `"f":"GTC","q":"0.3","x":"TRADE_PREVENTION","X":"EXPIRED_IN_MATCH","l":"0","z":"0","L":"0","t":-1,"Z":"0","Y":"0","v":4,"A":"0.3","B":"0.3","u":-1,"U":38,"Cs":"BTCUSDT","pl":"0.3","pL":"3","pY":"0.9"` + noTrade,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, Type: order.Limit, Side: order.Buy, Status: order.Expired, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "expired by the self-trade prevention mode of the order it would match",
				event: limitBuy + `"f":"GTC","q":"0.3","x":"TRADE_PREVENTION","X":"EXPIRED_IN_MATCH","l":"0","z":"0","L":"0","t":-1,"Z":"0","Y":"0","V":"NONE","eV":"EXPIRE_BOTH","v":6,"A":"0.3","B":"0.3","u":1,"U":40,"Cs":"BTCUSDT","pl":"0.3","pL":"3.1","pY":"0.93"` + noTrade,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, Type: order.Limit, Side: order.Buy, Status: order.Expired, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "taker expired by self-trade prevention against a smaller maker",
				event: `"o":"LIMIT","S":"SELL","p":"1","P":"0","Q":"0","f":"GTC","q":"3","x":"TRADE_PREVENTION","X":"EXPIRED_IN_MATCH","l":"0","z":"0","L":"0","t":-1,"Z":"0","Y":"0","V":"EXPIRE_BOTH","v":0,"A":"3","B":"3","u":1,"U":2,"Cs":"BTCUSDT","pl":"1","pL":"1","pY":"1"` + noTrade,
				exp: order.Detail{
					Price: 1, Amount: 3, Type: order.Limit, Side: order.Sell, Status: order.Expired, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "expired by self-trade prevention transferring its quantity",
				only:  asset.Spot,
				event: `"o":"LIMIT","S":"SELL","p":"0.2","P":"0","Q":"0","f":"GTC","q":"0.2","x":"TRADE_PREVENTION","X":"EXPIRED_IN_MATCH","l":"0","z":"0","L":"0","t":-1,"Z":"0","Y":"0","V":"TRANSFER","v":3,"A":"0.2","B":"0.2","u":1,"U":12,"Cs":"BTCUSDT","pl":"0.2","pL":"0.2","pY":"0.04"` + noTrade,
				exp: order.Detail{
					Price: 0.2, Amount: 0.2, Type: order.Limit, Side: order.Sell, Status: order.Expired, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "market order expired by self-trade prevention",
				event: `"o":"MARKET","S":"SELL","p":"0","P":"0","Q":"0","f":"GTC","q":"1","x":"TRADE_PREVENTION","X":"EXPIRED_IN_MATCH","l":"0","z":"0","L":"0","t":-1,"Z":"0","Y":"0","V":"EXPIRE_TAKER","v":8,"A":"1","B":"1","u":1,"U":0,"Cs":"BTCUSDT","pl":"1","pL":"1","pY":"1"` + noTrade,
				exp: order.Detail{
					Amount: 1, Type: order.Market, Side: order.Sell, Status: order.Expired, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "market buy expired by self-trade prevention",
				event: `"o":"MARKET","S":"BUY","p":"0","P":"0","Q":"0","f":"GTC","q":"0.3","x":"TRADE_PREVENTION","X":"EXPIRED_IN_MATCH","l":"0","z":"0","L":"0","t":-1,"Z":"0","Y":"0","V":"EXPIRE_TAKER","v":9,"A":"0.3","B":"0.3","u":1,"U":42,"Cs":"BTCUSDT","pl":"0.3","pL":"3.1","pY":"0.93"` + noTrade,
				exp: order.Detail{
					Amount: 0.3, Type: order.Market, Side: order.Buy, Status: order.Expired, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "immediate-or-cancel order expired by self-trade prevention",
				event: limitSell + `"f":"IOC","q":"0.3","x":"TRADE_PREVENTION","X":"EXPIRED_IN_MATCH","l":"0","z":"0","L":"0","t":-1,"Z":"0","Y":"0","V":"EXPIRE_BOTH","v":10,"A":"0.3","B":"0.3","u":1,"U":43,"Cs":"BTCUSDT","pl":"0.1","pL":"3.1","pY":"0.31"` + noTrade,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, Type: order.Limit, Side: order.Sell, Status: order.Expired, TimeInForce: order.ImmediateOrCancel,
				},
			},
			{
				name:  "expire-taker order expired by self-trade prevention against a smaller maker",
				event: limitSell + `"f":"GTC","q":"0.3","x":"TRADE_PREVENTION","X":"EXPIRED_IN_MATCH","l":"0","z":"0","L":"0","t":-1,"Z":"0","Y":"0","V":"EXPIRE_TAKER","v":11,"A":"0.3","B":"0.3","u":1,"U":44,"Cs":"BTCUSDT","pl":"0.1","pL":"3.1","pY":"0.31"` + noTrade,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, Type: order.Limit, Side: order.Sell, Status: order.Expired, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "transfer order expired by a decrement",
				only:  asset.Spot,
				event: limitSell + `"f":"GTC","q":"0.3","x":"TRADE_PREVENTION","X":"EXPIRED_IN_MATCH","l":"0","z":"0","L":"0","t":-1,"Z":"0","Y":"0","V":"TRANSFER","eV":"DECREMENT","v":12,"A":"0.3","B":"0.3","u":1,"U":45,"Cs":"BTCUSDT","pl":"0.3","pL":"3.1","pY":"0.93"` + noTrade,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, Type: order.Limit, Side: order.Sell, Status: order.Expired, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "expired by the expire-maker mode of the order it would match",
				event: limitBuy + `"f":"GTC","q":"0.3","x":"TRADE_PREVENTION","X":"EXPIRED_IN_MATCH","l":"0","z":"0","L":"0","t":-1,"Z":"0","Y":"0","V":"NONE","eV":"EXPIRE_MAKER","v":13,"A":"0.3","B":"0.3","u":1,"U":46,"Cs":"BTCUSDT","pl":"0.3","pL":"3.1","pY":"0.93"` + noTrade,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, Type: order.Limit, Side: order.Buy, Status: order.Expired, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "working after self-trade prevention decremented it",
				only:  asset.Spot,
				event: limitBuy + `"f":"GTC","q":"0.3","x":"TRADE_PREVENTION","X":"NEW","l":"0","z":"0","L":"0","t":-1,"Z":"0","Y":"0","v":5,"A":"0.1","B":"0.1","u":1,"U":39,"Cs":"BTCUSDT"` + noTrade,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, RemainingAmount: 0.2, Type: order.Limit, Side: order.Buy, Status: order.New, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "working after a second self-trade prevention decrement",
				only:  asset.Spot,
				event: limitBuy + `"f":"GTC","q":"0.3","x":"TRADE_PREVENTION","X":"NEW","l":"0","z":"0","L":"0","t":-1,"Z":"0","Y":"0","V":"DECREMENT","v":7,"A":"0.2","B":"0.1","u":1,"U":41,"Cs":"BTCUSDT","pl":"0.1","pL":"3.1","pY":"0.31"` + noTrade,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, RemainingAmount: 0.1, Type: order.Limit, Side: order.Buy, Status: order.New, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "expired by a second self-trade prevention decrement",
				only:  asset.Spot,
				event: limitBuy + `"f":"GTC","q":"0.3","x":"TRADE_PREVENTION","X":"EXPIRED_IN_MATCH","l":"0","z":"0","L":"0","t":-1,"Z":"0","Y":"0","V":"DECREMENT","v":14,"A":"0.3","B":"0.1","u":1,"U":47,"Cs":"BTCUSDT","pl":"0.1","pL":"3.1","pY":"0.31"` + noTrade,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, Type: order.Limit, Side: order.Buy, Status: order.Expired, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "fill after self-trade prevention decremented the order",
				only:  asset.Spot,
				event: limitBuy + `"f":"GTC","q":"0.3","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3","t":31,"Z":"0.3","Y":"0.3","n":"0.0001","N":"BTC","m":false,"A":"0.1"`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, AverageExecutedPrice: 3, ExecutedAmount: 0.1, RemainingAmount: 0.1, Cost: 0.3, FeeAsset: currency.BTC,
					Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "31", Total: 0.3}},
				},
			},
			{
				name:  "final fill after self-trade prevention decremented the order",
				only:  asset.Spot,
				event: limitBuy + `"f":"GTC","q":"0.3","x":"TRADE","X":"FILLED","l":"0.1","z":"0.2","L":"3.02","t":32,"Z":"0.602","Y":"0.302","n":"0.0001","N":"BTC","m":false,"A":"0.1"`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, AverageExecutedPrice: 3.01, ExecutedAmount: 0.2, Cost: 0.602, FeeAsset: currency.BTC,
					Type: order.Limit, Side: order.Buy, Status: order.Filled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3.02, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "32", Total: 0.302}},
				},
			},
			{
				name:  "fill of a smart order routing order by allocation",
				only:  asset.Spot,
				event: limitBuy + `"f":"GTC","q":"0.3","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3","t":-1,"Z":"0.3","Y":"0.3","n":"0","N":"BTC","m":false,"b":"ONE_PARTY_TRADE_REPORT","a":0,"k":"SOR","uS":true`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, AverageExecutedPrice: 3, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 0.3, FeeAsset: currency.BTC,
					Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3, Amount: 0.1, FeeAsset: "BTC", TID: "alloc-0", Total: 0.3}},
				},
			},
			{
				name:  "second allocation fill of a smart order routing order",
				only:  asset.Spot,
				event: limitBuy + `"f":"GTC","q":"0.3","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"3.02","t":-1,"Z":"0.602","Y":"0.302","n":"0","N":"BTC","m":false,"b":"ONE_PARTY_TRADE_REPORT","a":1,"k":"SOR","uS":true`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, AverageExecutedPrice: 3.01, ExecutedAmount: 0.2, RemainingAmount: 0.1, Cost: 0.602, FeeAsset: currency.BTC,
					Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3.02, Amount: 0.1, FeeAsset: "BTC", TID: "alloc-1", Total: 0.302}},
				},
			},
			{
				name:  "fill of a smart order routing market order by allocation",
				only:  asset.Spot,
				event: `"o":"MARKET","S":"BUY","p":"0","P":"0","Q":"0","f":"GTC","q":"0.3","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3","t":-1,"Z":"0.3","Y":"0.3","n":"0","N":"BTC","m":false,"b":"ONE_PARTY_TRADE_REPORT","a":2,"k":"SOR","uS":true`,
				exp: order.Detail{
					Amount: 0.3, AverageExecutedPrice: 3, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 0.3, FeeAsset: currency.BTC, Type: order.Market,
					Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3, Amount: 0.1, FeeAsset: "BTC", TID: "alloc-2", Total: 0.3}},
				},
			},
			{
				name:  "final allocation fill of a smart order routing immediate-or-cancel order",
				only:  asset.Spot,
				event: limitBuy + `"f":"IOC","q":"0.3","x":"TRADE","X":"FILLED","l":"0.1","z":"0.3","L":"3.04","t":-1,"Z":"0.906","Y":"0.304","n":"0","N":"BTC","m":false,"b":"ONE_PARTY_TRADE_REPORT","a":3,"k":"SOR","uS":true`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, AverageExecutedPrice: 3.02, ExecutedAmount: 0.3, Cost: 0.906, FeeAsset: currency.BTC, Type: order.Limit,
					Side: order.Buy, Status: order.Filled, TimeInForce: order.ImmediateOrCancel,
					Trades: []order.TradeHistory{{Price: 3.04, Amount: 0.1, FeeAsset: "BTC", TID: "alloc-3", Total: 0.304}},
				},
			},
			{
				name:  "allocation fill of a smart order routing sell with commission",
				only:  asset.Spot,
				event: limitSell + `"f":"GTC","q":"0.3","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3.2","t":-1,"Z":"0.32","Y":"0.32","n":"0.00032","N":"USDT","m":false,"b":"ONE_PARTY_TRADE_REPORT","a":4,"k":"SOR","uS":true`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, AverageExecutedPrice: 3.2, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 0.32, FeeAsset: currency.USDT,
					Type: order.Limit, Side: order.Sell, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3.2, Amount: 0.1, Fee: 0.00032, FeeAsset: "USDT", TID: "alloc-4", Total: 0.32}},
				},
			},
			{
				name:  "smart order routing order filled by a single allocation",
				only:  asset.Spot,
				event: limitBuy + `"f":"GTC","q":"0.3","g":-1,"x":"TRADE","X":"FILLED","l":"0.3","z":"0.3","L":"3.02","t":-1,"I":8641984,"Z":"0.906","Y":"0.906","n":"0","N":"BTC","m":false,"b":"ONE_PARTY_TRADE_REPORT","a":0,"k":"SOR","uS":true`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, AverageExecutedPrice: 3.02, ExecutedAmount: 0.3, Cost: 0.906, FeeAsset: currency.BTC,
					Type: order.Limit, Side: order.Buy, Status: order.Filled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3.02, Amount: 0.3, FeeAsset: "BTC", TID: "alloc-0", Total: 0.906}},
				},
			},
			{
				name:  "first allocation fill of a smart order routing immediate-or-cancel order",
				only:  asset.Spot,
				event: limitBuy + `"f":"IOC","q":"0.3","g":-1,"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3","t":-1,"I":8641985,"Z":"0.3","Y":"0.3","n":"0","N":"BTC","m":false,"b":"ONE_PARTY_TRADE_REPORT","a":5,"k":"SOR","uS":true`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, AverageExecutedPrice: 3, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 0.3, FeeAsset: currency.BTC,
					Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.ImmediateOrCancel,
					Trades: []order.TradeHistory{{Price: 3, Amount: 0.1, FeeAsset: "BTC", TID: "alloc-5", Total: 0.3}},
				},
			},
			{
				name:  "final allocation fill of a smart order routing market order",
				only:  asset.Spot,
				event: `"o":"MARKET","S":"BUY","p":"0","P":"0","Q":"0","f":"GTC","q":"0.3","g":-1,"x":"TRADE","X":"FILLED","l":"0.1","z":"0.3","L":"3.04","t":-1,"I":8641986,"Z":"0.906","Y":"0.304","n":"0","N":"BTC","m":false,"b":"ONE_PARTY_TRADE_REPORT","a":6,"k":"SOR","uS":true`,
				exp: order.Detail{
					Amount: 0.3, AverageExecutedPrice: 3.02, ExecutedAmount: 0.3, Cost: 0.906, FeeAsset: currency.BTC, Type: order.Market,
					Side: order.Buy, Status: order.Filled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3.04, Amount: 0.1, FeeAsset: "BTC", TID: "alloc-6", Total: 0.304}},
				},
			},
			{
				name:  "allocation fill of a smart order routing market sell",
				only:  asset.Spot,
				event: `"o":"MARKET","S":"SELL","p":"0","P":"0","Q":"0","f":"GTC","q":"0.3","g":-1,"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3.2","t":-1,"I":8641987,"Z":"0.32","Y":"0.32","n":"0","N":"USDT","m":false,"b":"ONE_PARTY_TRADE_REPORT","a":7,"k":"SOR","uS":true`,
				exp: order.Detail{
					Amount: 0.3, AverageExecutedPrice: 3.2, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 0.32, FeeAsset: currency.USDT, Type: order.Market,
					Side: order.Sell, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3.2, Amount: 0.1, FeeAsset: "USDT", TID: "alloc-7", Total: 0.32}},
				},
			},
			{
				name:  "allocation fill of a smart order routing buy with commission",
				only:  asset.Spot,
				event: limitBuy + `"f":"GTC","q":"0.3","g":-1,"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3","t":-1,"I":8641988,"Z":"0.3","Y":"0.3","n":"0.0001","N":"BTC","m":false,"b":"ONE_PARTY_TRADE_REPORT","a":8,"k":"SOR","uS":true`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, AverageExecutedPrice: 3, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 0.3, FeeAsset: currency.BTC,
					Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "alloc-8", Total: 0.3}},
				},
			},
			{
				name:  "maker fill of a smart order routing order resting on its own book",
				only:  asset.Spot,
				event: limitBuy + `"f":"GTC","q":"0.3","g":-1,"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"3.1","t":33,"I":8641989,"Z":"0.61","Y":"0.31","n":"0.0001","N":"BTC","m":true,"k":"EXCHANGE","uS":true`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, AverageExecutedPrice: 3.05, ExecutedAmount: 0.2, RemainingAmount: 0.1, Cost: 0.61, FeeAsset: currency.BTC,
					Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3.1, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "33", IsMaker: true, Total: 0.31}},
				},
			},
			{
				name:  "fill by the trade numbered 0",
				event: limitBuy + `"f":"GTC","q":"0.3","g":-1,"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3","t":0,"I":8641990,"Z":"0.3","Y":"0.3","n":"0.0001","N":"BTC","m":false`,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, AverageExecutedPrice: 3, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 0.3, FeeAsset: currency.BTC,
					Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "0", Total: 0.3}},
				},
			},
			{
				name:  "iceberg with a reserve larger than one slice",
				event: limitSell + `"f":"GTC","q":"1","F":"0.2","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3.1","t":34,"Z":"0.31","Y":"0.31","n":"0.00031","N":"USDT","m":true,"w":true,"W":1791285059000`,
				exp: order.Detail{
					Price: 3.1, Amount: 1, AverageExecutedPrice: 3.1, ExecutedAmount: 0.1, RemainingAmount: 0.9, Cost: 0.31, FeeAsset: currency.USDT,
					Type: order.Limit, Side: order.Sell, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3.1, Amount: 0.1, Fee: 0.00031, FeeAsset: "USDT", TID: "34", Total: 0.31, IsMaker: true}},
				},
			},
			{
				name:  "SOR market expiry after allocations",
				only:  asset.Spot,
				event: `"o":"MARKET","S":"BUY","p":"0","P":"0","Q":"0","f":"GTC","q":"11","g":-1,"x":"EXPIRED","X":"EXPIRED","l":"0","z":"10","L":"0","t":-1,"Z":"305900","Y":"0","eR":"INSUFFICIENT_LIQUIDITY","k":"SOR","uS":true` + noTrade,
				exp: order.Detail{
					Amount: 11, AverageExecutedPrice: 30590, ExecutedAmount: 10, RemainingAmount: 1, Cost: 305900,
					Type: order.Market, Side: order.Buy, Status: order.Expired, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "pending leg expires with the OTO working order",
				event: limitBuy + `"f":"GTC","q":"0.3","g":42,"x":"EXPIRED","X":"EXPIRED","l":"0","z":"0","L":"0","t":-1,"Z":"0","Y":"0","w":false,"eR":"OTO_PHASE_ONE_EXPIRED"` + noTrade,
				exp: order.Detail{
					Price: 3.1, Amount: 0.3, RemainingAmount: 0.3, Type: order.Limit, Side: order.Buy, Status: order.Expired, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "trailing stop limit with no fixed trigger",
				event: `"o":"STOP_LOSS_LIMIT","S":"BUY","f":"GTC","q":"0.1","p":"85000","P":"0","Q":"0","d":100,"D":-1,"g":-1,"x":"NEW","X":"NEW","l":"0","z":"0","L":"0","t":-1,"Z":"0","Y":"0","w":false` + noTrade,
				exp: order.Detail{
					Price: 85000, Amount: 0.1, RemainingAmount: 0.1, Type: order.TrailingStopLimit, Side: order.Buy, Status: order.New, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "stop leg expires with OCO_TRIGGER",
				event: `"o":"STOP_LOSS_LIMIT","S":"SELL","f":"GTC","q":"0.001","p":"69000","P":"70000","Q":"0","F":"0","g":1930,"C":"","x":"EXPIRED","X":"EXPIRED","l":"0","z":"0","L":"0","t":-1,"I":51,"w":false,"M":false,"Z":"0","Y":"0","V":"NONE","eR":"OCO_TRIGGER"` + noTrade,
				exp: order.Detail{
					Price: 69000, TriggerPrice: 70000, Amount: 0.001, RemainingAmount: 0.001, Type: order.StopLimit, Side: order.Sell, Status: order.Expired, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "self-trade prevention after a better execution price",
				event: `"o":"LIMIT","S":"BUY","f":"GTC","q":"0.3","p":"85000","P":"0","Q":"0","F":"0","g":-1,"C":"","x":"TRADE_PREVENTION","X":"EXPIRED_IN_MATCH","l":"0","z":"0.1","L":"0","t":-1,"I":53,"Z":"8400","Y":"0","w":false,"M":false,"V":"EXPIRE_TAKER","v":56,"A":"0.2","B":"0.2","u":1,"U":48,"Cs":"BTCUSDT","pl":"0.2","pL":"85000","pY":"17000"` + noTrade,
				exp: order.Detail{
					Price: 85000, Amount: 0.3, AverageExecutedPrice: 84000, ExecutedAmount: 0.1, Cost: 8400,
					Type: order.Limit, Side: order.Buy, Status: order.Expired, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "iceberg takes liquidity below its buy limit",
				event: `"o":"LIMIT","S":"BUY","f":"GTC","q":"0.5","p":"85000","P":"0","Q":"0","F":"0.2","g":-1,"C":"","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"84000","t":35,"I":54,"Z":"8400","Y":"8400","n":"0.0001","N":"BTC","m":false,"w":false,"M":false,"V":"NONE"`,
				exp: order.Detail{
					Price: 85000, Amount: 0.5, AverageExecutedPrice: 84000, ExecutedAmount: 0.1, RemainingAmount: 0.4, Cost: 8400, FeeAsset: currency.BTC,
					Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 84000, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "35", Total: 8400}},
				},
			},
			{
				name:  "SOR immediate-or-cancel limit expires after allocations",
				only:  asset.Spot,
				event: `"o":"LIMIT","S":"BUY","f":"IOC","q":"10","p":"31000","P":"0","Q":"0","F":"0","g":-1,"C":"","x":"EXPIRED","X":"EXPIRED","l":"0","z":"9","L":"0","t":-1,"I":55,"Z":"270900","Y":"0","w":false,"M":false,"V":"NONE","k":"SOR","uS":true,"eR":"UNFILLED_IOC_QUANTITY_EXPIRED"` + noTrade,
				exp: order.Detail{
					Price: 31000, Amount: 10, AverageExecutedPrice: 30100, ExecutedAmount: 9, RemainingAmount: 1, Cost: 270900,
					Type: order.Limit, Side: order.Buy, Status: order.Expired, TimeInForce: order.ImmediateOrCancel,
				},
			},
			{
				name:  "trailing stop limit fills after tracking starts",
				event: `"o":"STOP_LOSS_LIMIT","S":"BUY","f":"GTC","q":"0.1","p":"86100","P":"85000","Q":"0","F":"0","d":100,"D":1791285061000,"g":-1,"C":"","x":"TRADE","X":"FILLED","l":"0.1","z":"0.1","L":"85900","t":36,"I":56,"Z":"8590","Y":"8590","n":"0.0001","N":"BTC","m":false,"w":false,"M":false,"V":"NONE"`,
				exp: order.Detail{
					Price: 86100, TriggerPrice: 85000, Amount: 0.1, AverageExecutedPrice: 85900, ExecutedAmount: 0.1, Cost: 8590, FeeAsset: currency.BTC,
					Type: order.TrailingStopLimit, Side: order.Buy, Status: order.Filled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 85900, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "36", Total: 8590}},
				},
			},
			{
				name:  "market buy stops at the price range rule",
				event: `"o":"MARKET","S":"BUY","f":"GTC","q":"0.3","p":"0","P":"0","Q":"0","F":"0","g":-1,"C":"","x":"EXPIRED","X":"EXPIRED","l":"0","z":"0.1","L":"0","t":-1,"I":60,"Z":"8400","Y":"0","w":false,"M":false,"V":"NONE","eR":"EXECUTION_RULE_PRICE_RANGE_EXCEEDED"` + noTrade,
				exp: order.Detail{
					Amount: 0.3, AverageExecutedPrice: 84000, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 8400,
					Type: order.Market, Side: order.Buy, Status: order.Expired, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "market buy reaches its quote notional limit",
				only:  asset.Spot,
				event: `"o":"MARKET","S":"BUY","f":"GTC","q":"0.3","p":"0","P":"0","Q":"0","Qq":"8400","F":"0","g":-1,"C":"","x":"EXPIRED","X":"EXPIRED","l":"0","z":"0.1","L":"0","t":-1,"I":61,"Z":"8400","Y":"0","w":false,"M":false,"V":"NONE","eR":"INSUFFICIENT_QUOTE_NOTIONAL_LIMIT"` + noTrade,
				exp: order.Detail{
					Amount: 0.3, AverageExecutedPrice: 84000, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 8400,
					Type: order.Market, Side: order.Buy, Status: order.Expired, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "order expires after amendment to the filled quantity",
				only:  asset.Spot,
				event: `"o":"LIMIT","S":"BUY","f":"GTC","q":"0.1","p":"84000","P":"0","Q":"0","F":"0","g":-1,"C":"","x":"EXPIRED","X":"EXPIRED","l":"0","z":"0.1","L":"0","t":-1,"I":62,"Z":"8400","Y":"0","w":false,"W":1791285059000,"M":false,"V":"NONE","eR":"EXHAUSTED"` + noTrade,
				exp: order.Detail{
					Price: 84000, Amount: 0.1, AverageExecutedPrice: 84000, ExecutedAmount: 0.1, Cost: 8400,
					Type: order.Limit, Side: order.Buy, Status: order.Expired, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "pending OTO leg expires on rejection at placement",
				event: `"o":"LIMIT","S":"BUY","f":"GTC","q":"0.3","p":"84000","P":"0","Q":"0","F":"0","g":1935,"C":"","x":"EXPIRED","X":"EXPIRED","l":"0","z":"0","L":"0","t":-1,"I":63,"Z":"0","Y":"0","w":false,"M":false,"V":"NONE","eR":"REJECTED"` + noTrade,
				exp: order.Detail{
					Price: 84000, Amount: 0.3, RemainingAmount: 0.3,
					Type: order.Limit, Side: order.Buy, Status: order.Expired, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "resting buy expires when both orders specify expire maker",
				event: `"o":"LIMIT","S":"BUY","f":"GTC","q":"0.3","p":"84000","P":"0","Q":"0","F":"0","g":-1,"C":"","x":"TRADE_PREVENTION","X":"EXPIRED_IN_MATCH","l":"0","z":"0.1","L":"0","t":-1,"I":64,"Z":"8400","Y":"0","w":false,"W":1791285059000,"M":false,"V":"EXPIRE_MAKER","v":57,"A":"0.2","B":"0.2","u":1,"U":49,"Cs":"BTCUSDT","pl":"0.2","pL":"84000","pY":"16800"` + noTrade,
				exp: order.Detail{
					Price: 84000, Amount: 0.3, AverageExecutedPrice: 84000, ExecutedAmount: 0.1, Cost: 8400,
					Type: order.Limit, Side: order.Buy, Status: order.Expired, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "maker fill of a post-only iceberg on the book",
				only:  asset.Spot,
				event: `"o":"LIMIT_MAKER","S":"BUY","f":"GTC","q":"0.5","p":"84000","P":"0","Q":"0","F":"0.2","g":-1,"C":"","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"84000","t":65,"I":165,"Z":"8400","Y":"8400","n":"0.0001","N":"BTC","m":true,"w":true,"W":1791285059000,"M":false,"V":"NONE"`,
				exp: order.Detail{
					Price: 84000, Amount: 0.5, AverageExecutedPrice: 84000, ExecutedAmount: 0.1, RemainingAmount: 0.4, Cost: 8400, FeeAsset: currency.BTC,
					Type: order.LimitMaker, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.PostOnly,
					Trades: []order.TradeHistory{{Price: 84000, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "65", Total: 8400, IsMaker: true}},
				},
			},
			{
				name:  "maker fill of a stop-limit iceberg on the book",
				event: `"o":"STOP_LOSS_LIMIT","S":"BUY","f":"GTC","q":"0.5","p":"84000","P":"83500","Q":"0","F":"0.2","g":-1,"C":"","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"84000","t":66,"I":166,"Z":"8400","Y":"8400","n":"0.0001","N":"BTC","m":true,"w":true,"W":1791285060000,"M":false,"V":"NONE"`,
				exp: order.Detail{
					Price: 84000, TriggerPrice: 83500, Amount: 0.5, AverageExecutedPrice: 84000, ExecutedAmount: 0.1, RemainingAmount: 0.4, Cost: 8400, FeeAsset: currency.BTC,
					Type: order.StopLimit, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 84000, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "66", Total: 8400, IsMaker: true}},
				},
			},
			{
				name:  "maker fill of a take-profit-limit iceberg on the book",
				event: `"o":"TAKE_PROFIT_LIMIT","S":"BUY","f":"GTC","q":"0.5","p":"84000","P":"84500","Q":"0","F":"0.2","g":-1,"C":"","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"84000","t":67,"I":167,"Z":"8400","Y":"8400","n":"0.0001","N":"BTC","m":true,"w":true,"W":1791285060000,"M":false,"V":"NONE"`,
				exp: order.Detail{
					Price: 84000, TriggerPrice: 84500, Amount: 0.5, AverageExecutedPrice: 84000, ExecutedAmount: 0.1, RemainingAmount: 0.4, Cost: 8400, FeeAsset: currency.BTC,
					Type: order.TakeProfitLimit, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 84000, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "67", Total: 8400, IsMaker: true}},
				},
			},
			{
				name:  "user cancels the resting balance of a SOR limit",
				only:  asset.Spot,
				event: `"o":"LIMIT","S":"BUY","f":"GTC","q":"10","p":"31000","P":"0","Q":"0","F":"0","g":-1,"C":"gct-placed","x":"CANCELED","X":"CANCELED","l":"0","z":"9","L":"0","t":-1,"I":68,"Z":"270900","Y":"0","w":false,"W":1791285059000,"M":false,"V":"NONE","k":"EXCHANGE","uS":true` + noTrade,
				exp: order.Detail{
					Price: 31000, Amount: 10, AverageExecutedPrice: 30100, ExecutedAmount: 9, RemainingAmount: 1, Cost: 270900, ClientOrderID: "gct-placed",
					Type: order.Limit, Side: order.Buy, Status: order.Cancelled, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "exchange expires the resting balance of a SOR limit",
				only:  asset.Spot,
				event: `"o":"LIMIT","S":"BUY","f":"GTC","q":"10","p":"31000","P":"0","Q":"0","F":"0","g":-1,"C":"","x":"EXPIRED","X":"EXPIRED","l":"0","z":"9","L":"0","t":-1,"I":69,"Z":"270900","Y":"0","w":false,"W":1791285059000,"M":false,"V":"NONE","k":"EXCHANGE","uS":true,"eR":"EXCHANGE_CANCELED"` + noTrade,
				exp: order.Detail{
					Price: 31000, Amount: 10, AverageExecutedPrice: 30100, ExecutedAmount: 9, RemainingAmount: 1, Cost: 270900,
					Type: order.Limit, Side: order.Buy, Status: order.Expired, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "trailing stop-loss buy fills after tracking from a fixed stop",
				event: `"o":"STOP_LOSS","S":"BUY","f":"GTC","q":"0.1","p":"0","P":"85000","Q":"0","F":"0","d":100,"D":1791285061000,"g":-1,"C":"","x":"TRADE","X":"FILLED","l":"0.1","z":"0.1","L":"85900","t":70,"I":170,"Z":"8590","Y":"8590","n":"0.0001","N":"BTC","m":false,"w":false,"M":false,"V":"NONE"`,
				exp: order.Detail{
					TriggerPrice: 85000, Amount: 0.1, AverageExecutedPrice: 85900, ExecutedAmount: 0.1, Cost: 8590, FeeAsset: currency.BTC,
					Type: order.TrailingStop, Side: order.Buy, Status: order.Filled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 85900, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "70", Total: 8590}},
				},
			},
			{
				name:  "trailing take-profit buy fills after tracking from a fixed stop",
				event: `"o":"TAKE_PROFIT","S":"BUY","f":"GTC","q":"0.1","p":"0","P":"83000","Q":"0","F":"0","d":100,"D":1791285061000,"g":-1,"C":"","x":"TRADE","X":"FILLED","l":"0.1","z":"0.1","L":"83900","t":71,"I":171,"Z":"8390","Y":"8390","n":"0.0001","N":"BTC","m":false,"w":false,"M":false,"V":"NONE"`,
				exp: order.Detail{
					TriggerPrice: 83000, Amount: 0.1, AverageExecutedPrice: 83900, ExecutedAmount: 0.1, Cost: 8390, FeeAsset: currency.BTC,
					Type: order.TakeProfitMarket, Side: order.Buy, Status: order.Filled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 83900, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "71", Total: 8390}},
				},
			},
			{
				name:  "trailing take-profit-limit buy fills after tracking from a fixed stop",
				event: `"o":"TAKE_PROFIT_LIMIT","S":"BUY","f":"GTC","q":"0.1","p":"84100","P":"83000","Q":"0","F":"0","d":100,"D":1791285061000,"g":-1,"C":"","x":"TRADE","X":"FILLED","l":"0.1","z":"0.1","L":"83900","t":72,"I":172,"Z":"8390","Y":"8390","n":"0.0001","N":"BTC","m":false,"w":false,"M":false,"V":"NONE"`,
				exp: order.Detail{
					Price: 84100, TriggerPrice: 83000, Amount: 0.1, AverageExecutedPrice: 83900, ExecutedAmount: 0.1, Cost: 8390, FeeAsset: currency.BTC,
					Type: order.TakeProfitLimit, Side: order.Buy, Status: order.Filled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 83900, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "72", Total: 8390}},
				},
			},
			{
				name:  "user cancels the stop leg of an OCO",
				event: `"o":"STOP_LOSS_LIMIT","S":"SELL","f":"GTC","q":"0.001","p":"69000","P":"70000","Q":"0","F":"0","g":1935,"C":"lower-stop","x":"CANCELED","X":"CANCELED","l":"0","z":"0","L":"0","t":-1,"I":180,"w":false,"M":false,"Z":"0","Y":"0","V":"NONE"` + noTrade,
				exp: order.Detail{
					Price: 69000, TriggerPrice: 70000, Amount: 0.001, RemainingAmount: 0.001, ClientOrderID: "lower-stop",
					Type: order.StopLimit, Side: order.Sell, Status: order.Cancelled, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "user cancels the resting post-only leg of an OCO",
				event: `"o":"LIMIT_MAKER","S":"SELL","f":"GTC","q":"0.001","p":"80000","P":"0","Q":"0","F":"0","g":1936,"C":"upper-maker","x":"CANCELED","X":"CANCELED","l":"0","z":"0","L":"0","t":-1,"I":181,"w":false,"W":1791285059000,"M":false,"Z":"0","Y":"0","V":"NONE"` + noTrade,
				exp: order.Detail{
					Price: 80000, Amount: 0.001, RemainingAmount: 0.001, ClientOrderID: "upper-maker",
					Type: order.LimitMaker, Side: order.Sell, Status: order.Cancelled, TimeInForce: order.PostOnly,
				},
			},
		} {
			for _, a := range []asset.Item{asset.Spot, asset.Margin} {
				if tc.only != asset.Empty && tc.only != a {
					continue
				}
				t.Run(a.String()+" "+tc.name, func(t *testing.T) {
					t.Parallel()
					ex := newTestExchange(t)
					event := []byte(`{"e":"executionReport","E":1791285062001,"s":"BTCUSDT","c":"gct-order",` + tc.event + `,"r":"NONE","i":3,"T":1791285062000,"O":1791285059000}`)
					require.NoError(t, ex.processExecutionReport(t.Context(), a, event), "processExecutionReport must not error")
					d := relayedOrder(t, ex)
					got := d.Copy()
					exp := tc.exp.Copy()
					if typ, ok := marginTypes[exp.Type]; ok && a == asset.Margin {
						exp.Type = typ
					}
					exp.CostAsset = currency.USDT
					exp.Exchange = ex.Name
					exp.OrderID = "3"
					exp.ClientOrderID = cmp.Or(exp.ClientOrderID, "gct-order")
					exp.AssetType = a
					exp.Date = time.UnixMilli(1791285059000)
					exp.LastUpdated = time.UnixMilli(1791285062000)
					if exp.Status.IsInactive() {
						exp.CloseTime = exp.LastUpdated
					}
					exp.Pair = currency.NewPairWithDelimiter("BTC", "USDT", "-")
					fillTrades(&exp)
					assert.Equal(t, exp, got, "processExecutionReport should relay the update's order with its own fill")
				})
			}
		}
	})

	t.Run("relays each kind of update for each kind of order", func(t *testing.T) {
		t.Parallel()
		// Each order is for 0.4 with a limit of 3.1 where it has one. Takers fill buys below the limit and sells above it,
		// at prices apart from the stop price and from each other, and at the limit, where makers fill, so that each fill
		// after a taker fill differs from the average price
		const (
			takes = 1 << iota
			rests
			waits
			accepts
			expires
			expiresAfterFill
			preventsAsTaker
			pends
			cancelsOther
			amends
			replaces
			limitsNotional
			limited
			partial
			whole
			triggers
			transfers
		)
		type update struct {
			name, event, effective string
			needs                  int
			only                   asset.Item
			ownExpiry, rejected    bool
			exp                    order.Detail
		}
		const (
			noFill       = `"t":-1,"Y":"0","n":"0","N":null,"m":false`
			cancellation = `"C":"gct-placed","x":"CANCELED","X":"CANCELED","l":"0","L":"0",`
			expiry       = `"x":"EXPIRED","X":"EXPIRED","l":"0","L":"0",`
			prevention   = `"x":"TRADE_PREVENTION","X":"EXPIRED_IN_MATCH","l":"0","L":"0","u":1,"U":62,"Cs":"BTCUSDT","pL":"3.1",`
		)
		shared := []update{
			{
				name: "accepted", needs: accepts, event: `"x":"NEW","X":"NEW","l":"0","z":"0","L":"0","Z":"0",` + noFill,
				exp: order.Detail{RemainingAmount: 0.4, Status: order.New},
			},
			{
				name: "pending", needs: pends, event: `"x":"NEW","X":"PENDING_NEW","l":"0","z":"0","L":"0","Z":"0",` + noFill,
				exp: order.Detail{RemainingAmount: 0.4, Status: order.Pending},
			},
			{
				name: "cancelled before a fill", needs: waits, event: cancellation + `"z":"0","Z":"0",` + noFill,
				exp: order.Detail{RemainingAmount: 0.4, ClientOrderID: "gct-placed", Status: order.Cancelled},
			},
			{
				name: "cancelled after a maker fill", needs: rests, event: cancellation + `"z":"0.1","Z":"0.31",` + noFill,
				exp: order.Detail{
					AverageExecutedPrice: 3.1, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 0.31, ClientOrderID: "gct-placed", Status: order.Cancelled,
				},
			},
			{
				name: "expired unfilled", needs: expires, ownExpiry: true, event: expiry + `"z":"0","Z":"0",` + noFill,
				exp: order.Detail{RemainingAmount: 0.4, Status: order.Expired},
			},
			{
				name: "expired by the exchange", needs: waits, event: expiry + `"z":"0","Z":"0","eR":"EXCHANGE_CANCELED",` + noFill,
				exp: order.Detail{RemainingAmount: 0.4, Status: order.Expired},
			},
			{
				name: "expired by the exchange after a maker fill", needs: rests, event: expiry + `"z":"0.1","Z":"0.31","eR":"EXCHANGE_CANCELED",` + noFill,
				exp: order.Detail{AverageExecutedPrice: 3.1, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 0.31, Status: order.Expired},
			},
			{
				name: "expired by self-trade prevention as a taker", needs: preventsAsTaker,
				event: prevention + `"z":"0","Z":"0","v":21,"A":"0.4","B":"0.4","pl":"0.4","pY":"1.24",` + noFill,
				exp:   order.Detail{Status: order.Expired},
			},
			{
				name: "expired by self-trade prevention as a maker", needs: rests, effective: "EXPIRE_MAKER",
				event: prevention + `"z":"0","Z":"0","v":22,"A":"0.4","B":"0.4","pl":"0.1","pY":"0.31",` + noFill,
				exp:   order.Detail{Status: order.Expired},
			},
			{
				name: "expired by self-trade prevention as a maker after a maker fill", needs: rests, effective: "EXPIRE_MAKER",
				event: prevention + `"z":"0.1","Z":"0.31","v":23,"A":"0.3","B":"0.3","pl":"0.1","pY":"0.31",` + noFill,
				exp:   order.Detail{AverageExecutedPrice: 3.1, ExecutedAmount: 0.1, Cost: 0.31, Status: order.Expired},
			},
			{
				name: "expired by the price range rule", needs: takes, event: expiry + `"z":"0","Z":"0","eR":"EXECUTION_RULE_PRICE_RANGE_EXCEEDED",` + noFill,
				exp: order.Detail{RemainingAmount: 0.4, Status: order.Expired},
			},
			{
				name: "expired as the other leg executed", needs: cancelsOther, event: expiry + `"z":"0","Z":"0","eR":"OCO_TRIGGER",` + noFill,
				exp: order.Detail{RemainingAmount: 0.4, Status: order.Expired},
			},
			{
				name: "expired with its working order", needs: pends, event: expiry + `"z":"0","Z":"0","eR":"OTO_PHASE_ONE_EXPIRED",` + noFill,
				exp: order.Detail{RemainingAmount: 0.4, Status: order.Expired},
			},
			{
				name: "expired as its placement was rejected", needs: pends, event: expiry + `"z":"0","Z":"0","eR":"REJECTED",` + noFill,
				exp: order.Detail{RemainingAmount: 0.4, Status: order.Expired},
			},
			{
				name: "expired as its placement was rejected on its trigger", needs: triggers, event: expiry + `"z":"0","Z":"0","eR":"REJECTED",` + noFill,
				exp: order.Detail{RemainingAmount: 0.4, Status: order.Expired},
			},
			{
				name: "decremented by self-trade prevention", needs: rests, only: asset.Spot, effective: "DECREMENT",
				event: `"x":"TRADE_PREVENTION","X":"NEW","l":"0","L":"0","u":1,"U":62,"Cs":"BTCUSDT","pL":"3.1","z":"0","Z":"0","v":26,"A":"0.1","B":"0.1","pl":"0.1","pY":"0.31",` + noFill,
				exp:   order.Detail{RemainingAmount: 0.3, Status: order.New},
			},
			{
				name: "decremented by self-trade prevention after a maker fill", needs: rests, only: asset.Spot, effective: "DECREMENT",
				event: `"x":"TRADE_PREVENTION","X":"PARTIALLY_FILLED","l":"0","L":"0","u":1,"U":62,"Cs":"BTCUSDT","pL":"3.1","z":"0.1","Z":"0.31","v":27,"A":"0.1","B":"0.1","pl":"0.1","pY":"0.31",` + noFill,
				exp:   order.Detail{AverageExecutedPrice: 3.1, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 0.31, Status: order.PartiallyFilled},
			},
			{
				name: "transferred by self-trade prevention", needs: rests | transfers, only: asset.Spot, effective: "TRANSFER",
				event: `"x":"TRADE_PREVENTION","X":"NEW","l":"0","L":"0","u":1,"U":62,"Cs":"BTCUSDT","pL":"3.1","z":"0","Z":"0","v":29,"A":"0.1","B":"0.1","pl":"0.1","pY":"0.31",` + noFill,
				exp:   order.Detail{RemainingAmount: 0.3, Status: order.New},
			},
			{
				name: "transferred by self-trade prevention after a maker fill", needs: rests | transfers, only: asset.Spot, effective: "TRANSFER",
				event: `"x":"TRADE_PREVENTION","X":"PARTIALLY_FILLED","l":"0","L":"0","u":1,"U":62,"Cs":"BTCUSDT","pL":"3.1","z":"0.1","Z":"0.31","v":30,"A":"0.1","B":"0.1","pl":"0.1","pY":"0.31",` + noFill,
				exp:   order.Detail{AverageExecutedPrice: 3.1, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 0.31, Status: order.PartiallyFilled},
			},
			{
				name: "cancelled while pending", needs: pends, event: cancellation + `"z":"0","Z":"0",` + noFill,
				exp: order.Detail{RemainingAmount: 0.4, ClientOrderID: "gct-placed", Status: order.Cancelled},
			},
			{
				name: "amended while pending", needs: pends, only: asset.Spot, event: `"x":"REPLACED","X":"PENDING_NEW","l":"0","z":"0","L":"0","Z":"0",` + noFill,
				exp: order.Detail{RemainingAmount: 0.4, Status: order.Pending},
			},
			{
				name: "amended before a fill", needs: amends, only: asset.Spot, event: `"x":"REPLACED","X":"NEW","l":"0","z":"0","L":"0","Z":"0",` + noFill,
				exp: order.Detail{RemainingAmount: 0.4, Status: order.New},
			},
			{
				name: "amended after a maker fill", needs: amends | rests, only: asset.Spot,
				event: `"x":"REPLACED","X":"PARTIALLY_FILLED","l":"0","z":"0.1","L":"0","Z":"0.31",` + noFill,
				exp:   order.Detail{AverageExecutedPrice: 3.1, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 0.31, Status: order.PartiallyFilled},
			},
			{
				name: "amended down to what maker fills executed", needs: amends | rests, only: asset.Spot,
				event: expiry + `"z":"0.4","Z":"1.24","eR":"EXHAUSTED",` + noFill,
				exp:   order.Detail{AverageExecutedPrice: 3.1, ExecutedAmount: 0.4, Cost: 1.24, Status: order.Expired},
			},
			{
				name: "rejected as a cancel-replace's new order", needs: replaces, only: asset.Spot, rejected: true,
				event: `"x":"REJECTED","X":"REJECTED","l":"0","z":"0","L":"0","Z":"0",` + noFill,
				exp:   order.Detail{RemainingAmount: 0.4, Status: order.Rejected},
			},
		}
		sides := []struct {
			wire, stopPrice, quoteQty string
			side                      order.Side
			trigger, quoteAmount      float64
			updates                   []update
		}{
			{
				wire: "BUY", stopPrice: "3.05", quoteQty: "1.232", side: order.Buy, trigger: 3.05, quoteAmount: 1.232,
				updates: []update{
					{
						name: "first taker fill", needs: takes,
						event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3.06","t":101,"Z":"0.306","Y":"0.306","n":"0.0001","N":"BTC","m":false`,
						exp: order.Detail{
							AverageExecutedPrice: 3.06, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 0.306, FeeAsset: currency.BTC, Status: order.PartiallyFilled,
							Trades: []order.TradeHistory{{Price: 3.06, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "101", Total: 0.306}},
						},
					},
					{
						name: "later taker fill", needs: takes,
						event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"3.08","t":102,"Z":"0.614","Y":"0.308","n":"0.0001","N":"BTC","m":false`,
						exp: order.Detail{
							AverageExecutedPrice: 3.07, ExecutedAmount: 0.2, RemainingAmount: 0.2, Cost: 0.614, FeeAsset: currency.BTC, Status: order.PartiallyFilled,
							Trades: []order.TradeHistory{{Price: 3.08, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "102", Total: 0.308}},
						},
					},
					{
						name: "final taker fill", needs: takes,
						event: `"x":"TRADE","X":"FILLED","l":"0.2","z":"0.4","L":"3.09","t":103,"Z":"1.232","Y":"0.618","n":"0.0002","N":"BTC","m":false`,
						exp: order.Detail{
							AverageExecutedPrice: 3.08, ExecutedAmount: 0.4, Cost: 1.232, FeeAsset: currency.BTC, Status: order.Filled,
							Trades: []order.TradeHistory{{Price: 3.09, Amount: 0.2, Fee: 0.0002, FeeAsset: "BTC", TID: "103", Total: 0.618}},
						},
					},
					{
						name: "first maker fill", needs: rests,
						event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3.1","t":104,"Z":"0.31","Y":"0.31","n":"0.0001","N":"BTC","m":true`,
						exp: order.Detail{
							AverageExecutedPrice: 3.1, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 0.31, FeeAsset: currency.BTC, Status: order.PartiallyFilled,
							Trades: []order.TradeHistory{{Price: 3.1, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "104", Total: 0.31, IsMaker: true}},
						},
					},
					{
						name: "later maker fill", needs: rests,
						event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"3.1","t":105,"Z":"0.62","Y":"0.31","n":"0.0001","N":"BTC","m":true`,
						exp: order.Detail{
							AverageExecutedPrice: 3.1, ExecutedAmount: 0.2, RemainingAmount: 0.2, Cost: 0.62, FeeAsset: currency.BTC, Status: order.PartiallyFilled,
							Trades: []order.TradeHistory{{Price: 3.1, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "105", Total: 0.31, IsMaker: true}},
						},
					},
					{
						name: "final maker fill", needs: rests,
						event: `"x":"TRADE","X":"FILLED","l":"0.2","z":"0.4","L":"3.1","t":106,"Z":"1.24","Y":"0.62","n":"0.0002","N":"BTC","m":true`,
						exp: order.Detail{
							AverageExecutedPrice: 3.1, ExecutedAmount: 0.4, Cost: 1.24, FeeAsset: currency.BTC, Status: order.Filled,
							Trades: []order.TradeHistory{{Price: 3.1, Amount: 0.2, Fee: 0.0002, FeeAsset: "BTC", TID: "106", Total: 0.62, IsMaker: true}},
						},
					},
					{
						name: "taker fill at the limit", needs: takes | limited,
						event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3.1","t":107,"Z":"0.31","Y":"0.31","n":"0.0001","N":"BTC","m":false`,
						exp: order.Detail{
							AverageExecutedPrice: 3.1, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 0.31, FeeAsset: currency.BTC, Status: order.PartiallyFilled,
							Trades: []order.TradeHistory{{Price: 3.1, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "107", Total: 0.31}},
						},
					},
					{
						name: "cancelled after a taker fill", needs: takes | rests, event: cancellation + `"z":"0.1","Z":"0.306",` + noFill,
						exp: order.Detail{
							AverageExecutedPrice: 3.06, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 0.306, ClientOrderID: "gct-placed", Status: order.Cancelled,
						},
					},
					{
						name: "expired after a taker fill", needs: takes | expiresAfterFill, ownExpiry: true, event: expiry + `"z":"0.1","Z":"0.306",` + noFill,
						exp: order.Detail{AverageExecutedPrice: 3.06, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 0.306, Status: order.Expired},
					},
					{
						name: "expired by self-trade prevention as a taker after a taker fill", needs: takes | preventsAsTaker | partial,
						event: prevention + `"z":"0.1","Z":"0.306","v":24,"A":"0.3","B":"0.3","pl":"0.3","pY":"0.93",` + noFill,
						exp:   order.Detail{AverageExecutedPrice: 3.06, ExecutedAmount: 0.1, Cost: 0.306, Status: order.Expired},
					},
					{
						name: "maker fill after a taker fill", needs: takes | rests,
						event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"3.1","t":108,"Z":"0.616","Y":"0.31","n":"0.0001","N":"BTC","m":true`,
						exp: order.Detail{
							AverageExecutedPrice: 3.08, ExecutedAmount: 0.2, RemainingAmount: 0.2, Cost: 0.616, FeeAsset: currency.BTC, Status: order.PartiallyFilled,
							Trades: []order.TradeHistory{{Price: 3.1, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "108", Total: 0.31, IsMaker: true}},
						},
					},
					{
						name: "later taker fill at the limit", needs: takes | limited,
						event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"3.1","t":109,"Z":"0.616","Y":"0.31","n":"0.0001","N":"BTC","m":false`,
						exp: order.Detail{
							AverageExecutedPrice: 3.08, ExecutedAmount: 0.2, RemainingAmount: 0.2, Cost: 0.616, FeeAsset: currency.BTC, Status: order.PartiallyFilled,
							Trades: []order.TradeHistory{{Price: 3.1, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "109", Total: 0.31}},
						},
					},
					{
						name: "amended after a taker fill", needs: takes | rests | amends, only: asset.Spot,
						event: `"x":"REPLACED","X":"PARTIALLY_FILLED","l":"0","z":"0.1","L":"0","Z":"0.306",` + noFill,
						exp:   order.Detail{AverageExecutedPrice: 3.06, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 0.306, Status: order.PartiallyFilled},
					},
					{
						name: "expired by the exchange after a taker fill", needs: takes | rests, event: expiry + `"z":"0.1","Z":"0.306","eR":"EXCHANGE_CANCELED",` + noFill,
						exp: order.Detail{AverageExecutedPrice: 3.06, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 0.306, Status: order.Expired},
					},
					{
						name: "expired by self-trade prevention as a maker after a taker fill", needs: takes | rests, effective: "EXPIRE_MAKER",
						event: prevention + `"z":"0.1","Z":"0.306","v":25,"A":"0.3","B":"0.3","pl":"0.1","pY":"0.31",` + noFill,
						exp:   order.Detail{AverageExecutedPrice: 3.06, ExecutedAmount: 0.1, Cost: 0.306, Status: order.Expired},
					},
					{
						name: "expired by the price range rule after a taker fill", needs: takes | partial,
						event: expiry + `"z":"0.1","Z":"0.306","eR":"EXECUTION_RULE_PRICE_RANGE_EXCEEDED",` + noFill,
						exp:   order.Detail{AverageExecutedPrice: 3.06, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 0.306, Status: order.Expired},
					},
					{
						name: "amended down to what taker fills executed", needs: takes | rests | amends, only: asset.Spot,
						event: expiry + `"z":"0.4","Z":"1.232","eR":"EXHAUSTED",` + noFill,
						exp:   order.Detail{AverageExecutedPrice: 3.08, ExecutedAmount: 0.4, Cost: 1.232, Status: order.Expired},
					},
					{
						name: "decremented by self-trade prevention after a taker fill", needs: takes | rests, only: asset.Spot, effective: "DECREMENT",
						event: `"x":"TRADE_PREVENTION","X":"PARTIALLY_FILLED","l":"0","L":"0","u":1,"U":62,"Cs":"BTCUSDT","pL":"3.1","z":"0.1","Z":"0.306","v":28,"A":"0.1","B":"0.1","pl":"0.1","pY":"0.31",` + noFill,
						exp:   order.Detail{AverageExecutedPrice: 3.06, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 0.306, Status: order.PartiallyFilled},
					},
					{
						name: "accepted with a quote notional limit", needs: accepts | limitsNotional, only: asset.Spot,
						event: `"x":"NEW","X":"NEW","l":"0","z":"0","L":"0","Z":"0","Qq":"0.5",` + noFill,
						exp:   order.Detail{RemainingAmount: 0.4, Status: order.New},
					},
					{
						name: "first taker fill with a quote notional limit", needs: takes | limitsNotional | partial, only: asset.Spot,
						event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3.06","t":110,"Z":"0.306","Y":"0.306","n":"0.0001","N":"BTC","m":false,"Qq":"0.5"`,
						exp: order.Detail{
							AverageExecutedPrice: 3.06, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 0.306, FeeAsset: currency.BTC, Status: order.PartiallyFilled,
							Trades: []order.TradeHistory{{Price: 3.06, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "110", Total: 0.306}},
						},
					},
					{
						name: "expired by its quote notional limit before a fill", needs: rests | limitsNotional, only: asset.Spot,
						event: expiry + `"z":"0","Z":"0","Qq":"0.5","eR":"INSUFFICIENT_QUOTE_NOTIONAL_LIMIT",` + noFill,
						exp:   order.Detail{RemainingAmount: 0.4, Status: order.Expired},
					},
					{
						name: "expired by its quote notional limit after a taker fill", needs: takes | limitsNotional | partial, only: asset.Spot,
						event: expiry + `"z":"0.1","Z":"0.306","Qq":"0.5","eR":"INSUFFICIENT_QUOTE_NOTIONAL_LIMIT",` + noFill,
						exp:   order.Detail{AverageExecutedPrice: 3.06, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 0.306, Status: order.Expired},
					},
					{
						name: "maker fill after a taker fill within a quote notional limit", needs: takes | rests | limitsNotional, only: asset.Spot,
						event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"3.1","t":120,"Z":"0.616","Y":"0.31","n":"0.0001","N":"BTC","m":true,"Qq":"1.238"`,
						exp: order.Detail{
							AverageExecutedPrice: 3.08, ExecutedAmount: 0.2, RemainingAmount: 0.2, Cost: 0.616, FeeAsset: currency.BTC, Status: order.PartiallyFilled,
							Trades: []order.TradeHistory{{Price: 3.1, Amount: 0.1, Fee: 0.0001, FeeAsset: "BTC", TID: "120", Total: 0.31, IsMaker: true}},
						},
					},
					{
						name: "final taker fill within a quote notional limit", needs: takes | limitsNotional, only: asset.Spot,
						event: `"x":"TRADE","X":"FILLED","l":"0.2","z":"0.4","L":"3.09","t":121,"Z":"1.232","Y":"0.618","n":"0.0002","N":"BTC","m":false,"Qq":"1.235"`,
						exp: order.Detail{
							AverageExecutedPrice: 3.08, ExecutedAmount: 0.4, Cost: 1.232, FeeAsset: currency.BTC, Status: order.Filled,
							Trades: []order.TradeHistory{{Price: 3.09, Amount: 0.2, Fee: 0.0002, FeeAsset: "BTC", TID: "121", Total: 0.618}},
						},
					},
					{
						name: "expired unfilled as the whole order exceeds its quote notional limit", needs: expires | limitsNotional | whole, only: asset.Spot, ownExpiry: true,
						event: expiry + `"z":"0","Z":"0","Qq":"0.5",` + noFill,
						exp:   order.Detail{RemainingAmount: 0.4, Status: order.Expired},
					},
					{
						name: "taker fill with its commission in BNB", needs: takes,
						event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3.06","t":122,"Z":"0.306","Y":"0.306","n":"0.0005","N":"BNB","m":false`,
						exp: order.Detail{
							AverageExecutedPrice: 3.06, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 0.306, FeeAsset: currency.BNB, Status: order.PartiallyFilled,
							Trades: []order.TradeHistory{{Price: 3.06, Amount: 0.1, Fee: 0.0005, FeeAsset: "BNB", TID: "122", Total: 0.306}},
						},
					},
					{
						name: "maker fill with its commission in BNB", needs: rests,
						event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3.1","t":123,"Z":"0.31","Y":"0.31","n":"0.0004","N":"BNB","m":true`,
						exp: order.Detail{
							AverageExecutedPrice: 3.1, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 0.31, FeeAsset: currency.BNB, Status: order.PartiallyFilled,
							Trades: []order.TradeHistory{{Price: 3.1, Amount: 0.1, Fee: 0.0004, FeeAsset: "BNB", TID: "123", Total: 0.31, IsMaker: true}},
						},
					},
				},
			},
			{
				wire: "SELL", stopPrice: "3.15", quoteQty: "1.248", side: order.Sell, trigger: 3.15, quoteAmount: 1.248,
				updates: []update{
					{
						name: "first taker fill", needs: takes,
						event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3.14","t":111,"Z":"0.314","Y":"0.314","n":"0.000314","N":"USDT","m":false`,
						exp: order.Detail{
							AverageExecutedPrice: 3.14, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 0.314, FeeAsset: currency.USDT, Status: order.PartiallyFilled,
							Trades: []order.TradeHistory{{Price: 3.14, Amount: 0.1, Fee: 0.000314, FeeAsset: "USDT", TID: "111", Total: 0.314}},
						},
					},
					{
						name: "later taker fill", needs: takes,
						event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"3.12","t":112,"Z":"0.626","Y":"0.312","n":"0.000312","N":"USDT","m":false`,
						exp: order.Detail{
							AverageExecutedPrice: 3.13, ExecutedAmount: 0.2, RemainingAmount: 0.2, Cost: 0.626, FeeAsset: currency.USDT, Status: order.PartiallyFilled,
							Trades: []order.TradeHistory{{Price: 3.12, Amount: 0.1, Fee: 0.000312, FeeAsset: "USDT", TID: "112", Total: 0.312}},
						},
					},
					{
						name: "final taker fill", needs: takes,
						event: `"x":"TRADE","X":"FILLED","l":"0.2","z":"0.4","L":"3.11","t":113,"Z":"1.248","Y":"0.622","n":"0.000622","N":"USDT","m":false`,
						exp: order.Detail{
							AverageExecutedPrice: 3.12, ExecutedAmount: 0.4, Cost: 1.248, FeeAsset: currency.USDT, Status: order.Filled,
							Trades: []order.TradeHistory{{Price: 3.11, Amount: 0.2, Fee: 0.000622, FeeAsset: "USDT", TID: "113", Total: 0.622}},
						},
					},
					{
						name: "first maker fill", needs: rests,
						event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3.1","t":114,"Z":"0.31","Y":"0.31","n":"0.00031","N":"USDT","m":true`,
						exp: order.Detail{
							AverageExecutedPrice: 3.1, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 0.31, FeeAsset: currency.USDT, Status: order.PartiallyFilled,
							Trades: []order.TradeHistory{{Price: 3.1, Amount: 0.1, Fee: 0.00031, FeeAsset: "USDT", TID: "114", Total: 0.31, IsMaker: true}},
						},
					},
					{
						name: "later maker fill", needs: rests,
						event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"3.1","t":115,"Z":"0.62","Y":"0.31","n":"0.00031","N":"USDT","m":true`,
						exp: order.Detail{
							AverageExecutedPrice: 3.1, ExecutedAmount: 0.2, RemainingAmount: 0.2, Cost: 0.62, FeeAsset: currency.USDT, Status: order.PartiallyFilled,
							Trades: []order.TradeHistory{{Price: 3.1, Amount: 0.1, Fee: 0.00031, FeeAsset: "USDT", TID: "115", Total: 0.31, IsMaker: true}},
						},
					},
					{
						name: "final maker fill", needs: rests,
						event: `"x":"TRADE","X":"FILLED","l":"0.2","z":"0.4","L":"3.1","t":116,"Z":"1.24","Y":"0.62","n":"0.00062","N":"USDT","m":true`,
						exp: order.Detail{
							AverageExecutedPrice: 3.1, ExecutedAmount: 0.4, Cost: 1.24, FeeAsset: currency.USDT, Status: order.Filled,
							Trades: []order.TradeHistory{{Price: 3.1, Amount: 0.2, Fee: 0.00062, FeeAsset: "USDT", TID: "116", Total: 0.62, IsMaker: true}},
						},
					},
					{
						name: "taker fill at the limit", needs: takes | limited,
						event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3.1","t":117,"Z":"0.31","Y":"0.31","n":"0.00031","N":"USDT","m":false`,
						exp: order.Detail{
							AverageExecutedPrice: 3.1, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 0.31, FeeAsset: currency.USDT, Status: order.PartiallyFilled,
							Trades: []order.TradeHistory{{Price: 3.1, Amount: 0.1, Fee: 0.00031, FeeAsset: "USDT", TID: "117", Total: 0.31}},
						},
					},
					{
						name: "cancelled after a taker fill", needs: takes | rests, event: cancellation + `"z":"0.1","Z":"0.314",` + noFill,
						exp: order.Detail{
							AverageExecutedPrice: 3.14, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 0.314, ClientOrderID: "gct-placed", Status: order.Cancelled,
						},
					},
					{
						name: "expired after a taker fill", needs: takes | expiresAfterFill, ownExpiry: true, event: expiry + `"z":"0.1","Z":"0.314",` + noFill,
						exp: order.Detail{AverageExecutedPrice: 3.14, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 0.314, Status: order.Expired},
					},
					{
						name: "expired by self-trade prevention as a taker after a taker fill", needs: takes | preventsAsTaker | partial,
						event: prevention + `"z":"0.1","Z":"0.314","v":24,"A":"0.3","B":"0.3","pl":"0.3","pY":"0.93",` + noFill,
						exp:   order.Detail{AverageExecutedPrice: 3.14, ExecutedAmount: 0.1, Cost: 0.314, Status: order.Expired},
					},
					{
						name: "maker fill after a taker fill", needs: takes | rests,
						event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"3.1","t":118,"Z":"0.624","Y":"0.31","n":"0.00031","N":"USDT","m":true`,
						exp: order.Detail{
							AverageExecutedPrice: 3.12, ExecutedAmount: 0.2, RemainingAmount: 0.2, Cost: 0.624, FeeAsset: currency.USDT, Status: order.PartiallyFilled,
							Trades: []order.TradeHistory{{Price: 3.1, Amount: 0.1, Fee: 0.00031, FeeAsset: "USDT", TID: "118", Total: 0.31, IsMaker: true}},
						},
					},
					{
						name: "later taker fill at the limit", needs: takes | limited,
						event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"3.1","t":119,"Z":"0.624","Y":"0.31","n":"0.00031","N":"USDT","m":false`,
						exp: order.Detail{
							AverageExecutedPrice: 3.12, ExecutedAmount: 0.2, RemainingAmount: 0.2, Cost: 0.624, FeeAsset: currency.USDT, Status: order.PartiallyFilled,
							Trades: []order.TradeHistory{{Price: 3.1, Amount: 0.1, Fee: 0.00031, FeeAsset: "USDT", TID: "119", Total: 0.31}},
						},
					},
					{
						name: "amended after a taker fill", needs: takes | rests | amends, only: asset.Spot,
						event: `"x":"REPLACED","X":"PARTIALLY_FILLED","l":"0","z":"0.1","L":"0","Z":"0.314",` + noFill,
						exp:   order.Detail{AverageExecutedPrice: 3.14, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 0.314, Status: order.PartiallyFilled},
					},
					{
						name: "expired by the exchange after a taker fill", needs: takes | rests, event: expiry + `"z":"0.1","Z":"0.314","eR":"EXCHANGE_CANCELED",` + noFill,
						exp: order.Detail{AverageExecutedPrice: 3.14, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 0.314, Status: order.Expired},
					},
					{
						name: "expired by self-trade prevention as a maker after a taker fill", needs: takes | rests, effective: "EXPIRE_MAKER",
						event: prevention + `"z":"0.1","Z":"0.314","v":25,"A":"0.3","B":"0.3","pl":"0.1","pY":"0.31",` + noFill,
						exp:   order.Detail{AverageExecutedPrice: 3.14, ExecutedAmount: 0.1, Cost: 0.314, Status: order.Expired},
					},
					{
						name: "expired by the price range rule after a taker fill", needs: takes | partial,
						event: expiry + `"z":"0.1","Z":"0.314","eR":"EXECUTION_RULE_PRICE_RANGE_EXCEEDED",` + noFill,
						exp:   order.Detail{AverageExecutedPrice: 3.14, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 0.314, Status: order.Expired},
					},
					{
						name: "amended down to what taker fills executed", needs: takes | rests | amends, only: asset.Spot,
						event: expiry + `"z":"0.4","Z":"1.248","eR":"EXHAUSTED",` + noFill,
						exp:   order.Detail{AverageExecutedPrice: 3.12, ExecutedAmount: 0.4, Cost: 1.248, Status: order.Expired},
					},
					{
						name: "decremented by self-trade prevention after a taker fill", needs: takes | rests, only: asset.Spot, effective: "DECREMENT",
						event: `"x":"TRADE_PREVENTION","X":"PARTIALLY_FILLED","l":"0","L":"0","u":1,"U":62,"Cs":"BTCUSDT","pL":"3.1","z":"0.1","Z":"0.314","v":28,"A":"0.1","B":"0.1","pl":"0.1","pY":"0.31",` + noFill,
						exp:   order.Detail{AverageExecutedPrice: 3.14, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 0.314, Status: order.PartiallyFilled},
					},
					{
						name: "taker fill with its commission in BNB", needs: takes,
						event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3.14","t":124,"Z":"0.314","Y":"0.314","n":"0.0005","N":"BNB","m":false`,
						exp: order.Detail{
							AverageExecutedPrice: 3.14, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 0.314, FeeAsset: currency.BNB, Status: order.PartiallyFilled,
							Trades: []order.TradeHistory{{Price: 3.14, Amount: 0.1, Fee: 0.0005, FeeAsset: "BNB", TID: "124", Total: 0.314}},
						},
					},
					{
						name: "maker fill with its commission in BNB", needs: rests,
						event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3.1","t":125,"Z":"0.31","Y":"0.31","n":"0.0004","N":"BNB","m":true`,
						exp: order.Detail{
							AverageExecutedPrice: 3.1, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 0.31, FeeAsset: currency.BNB, Status: order.PartiallyFilled,
							Trades: []order.TradeHistory{{Price: 3.1, Amount: 0.1, Fee: 0.0004, FeeAsset: "BNB", TID: "125", Total: 0.31, IsMaker: true}},
						},
					},
				},
			},
		}
		const (
			trailingDelta = `"d":100,`
			trailing      = `"d":100,"D":1791285060000,`
			untracked     = `"d":100,"D":-1,`
		)
		for _, k := range []struct {
			name, wire, timeInForce, selfTradePrevention, extra, list, ownExpiry, rejection string
			typ                                                                             order.Type
			tif                                                                             order.TimeInForce
			limit, stop, quoteSized                                                         bool
			only                                                                            asset.Item
			can                                                                             int
		}{
			{
				name: "LIMIT", wire: "LIMIT", timeInForce: "GTC", selfTradePrevention: "NONE", typ: order.Limit, tif: order.GoodTillCancel, limit: true,
				can: takes | rests | waits | accepts | amends | replaces | limitsNotional | limited,
			},
			{
				name: "LIMIT with EXPIRE_TAKER", wire: "LIMIT", timeInForce: "GTC", selfTradePrevention: "EXPIRE_TAKER", typ: order.Limit, tif: order.GoodTillCancel, limit: true,
				can: takes | rests | waits | accepts | preventsAsTaker | amends | replaces | limitsNotional | limited,
			},
			{
				name: "LIMIT with DECREMENT", wire: "LIMIT", timeInForce: "GTC", selfTradePrevention: "DECREMENT", typ: order.Limit, tif: order.GoodTillCancel, limit: true,
				only: asset.Spot, can: takes | rests | waits | accepts | preventsAsTaker | amends | replaces | limitsNotional | limited,
			},
			{
				name: "LIMIT with TRANSFER", wire: "LIMIT", timeInForce: "GTC", selfTradePrevention: "TRANSFER", typ: order.Limit, tif: order.GoodTillCancel, limit: true,
				only: asset.Spot, can: takes | rests | waits | accepts | preventsAsTaker | amends | replaces | limitsNotional | limited | transfers,
			},
			{
				name: "LIMIT IOC", wire: "LIMIT", timeInForce: "IOC", selfTradePrevention: "EXPIRE_TAKER", ownExpiry: "UNFILLED_IOC_QUANTITY_EXPIRED", typ: order.Limit,
				tif: order.ImmediateOrCancel, limit: true, can: takes | accepts | expires | expiresAfterFill | preventsAsTaker | replaces | limitsNotional | limited,
			},
			{
				name: "LIMIT FOK", wire: "LIMIT", timeInForce: "FOK", selfTradePrevention: "EXPIRE_BOTH", ownExpiry: "UNFILLED_FOK_ORDER_EXPIRED", typ: order.Limit,
				tif: order.FillOrKill, limit: true, can: takes | accepts | expires | preventsAsTaker | replaces | limitsNotional | limited,
			},
			{
				name: "LIMIT_MAKER", wire: "LIMIT_MAKER", timeInForce: "GTC", selfTradePrevention: "EXPIRE_TAKER", rejection: "WOULD_MATCH_IMMEDIATELY", typ: order.LimitMaker,
				tif: order.PostOnly, limit: true, can: rests | waits | accepts | amends | replaces,
			},
			{
				name: "MARKET", wire: "MARKET", timeInForce: "GTC", selfTradePrevention: "EXPIRE_TAKER", ownExpiry: "INSUFFICIENT_LIQUIDITY", typ: order.Market,
				tif: order.GoodTillCancel, can: takes | accepts | expires | expiresAfterFill | preventsAsTaker | replaces | limitsNotional,
			},
			{
				name: "MARKET sized in quote currency", wire: "MARKET", timeInForce: "GTC", selfTradePrevention: "EXPIRE_BOTH", ownExpiry: "INSUFFICIENT_LIQUIDITY", typ: order.Market,
				tif: order.GoodTillCancel, quoteSized: true, can: takes | accepts | expires | expiresAfterFill | preventsAsTaker | replaces,
			},
			{
				name: "STOP_LOSS", wire: "STOP_LOSS", timeInForce: "GTC", selfTradePrevention: "EXPIRE_BOTH", ownExpiry: "INSUFFICIENT_LIQUIDITY",
				rejection: "STOP_PRICE_WOULD_TRIGGER_IMMEDIATELY", typ: order.StopMarket, tif: order.GoodTillCancel, stop: true,
				can: takes | waits | triggers | accepts | expires | expiresAfterFill | preventsAsTaker | amends | replaces | limitsNotional,
			},
			{
				name: "STOP_LOSS_LIMIT", wire: "STOP_LOSS_LIMIT", timeInForce: "GTC", selfTradePrevention: "EXPIRE_MAKER", rejection: "STOP_PRICE_WOULD_TRIGGER_IMMEDIATELY",
				typ: order.StopLimit, tif: order.GoodTillCancel, limit: true, stop: true, can: takes | rests | waits | triggers | accepts | amends | replaces | limitsNotional | limited,
			},
			{
				name: "STOP_LOSS_LIMIT with EXPIRE_TAKER", wire: "STOP_LOSS_LIMIT", timeInForce: "GTC", selfTradePrevention: "EXPIRE_TAKER", rejection: "STOP_PRICE_WOULD_TRIGGER_IMMEDIATELY",
				typ: order.StopLimit, tif: order.GoodTillCancel, limit: true, stop: true,
				can: takes | rests | waits | triggers | accepts | preventsAsTaker | amends | replaces | limitsNotional | limited,
			},
			{
				name: "STOP_LOSS_LIMIT IOC", wire: "STOP_LOSS_LIMIT", timeInForce: "IOC", selfTradePrevention: "EXPIRE_TAKER", ownExpiry: "UNFILLED_IOC_QUANTITY_EXPIRED",
				rejection: "STOP_PRICE_WOULD_TRIGGER_IMMEDIATELY", typ: order.StopLimit, tif: order.ImmediateOrCancel, limit: true, stop: true,
				can: takes | waits | triggers | accepts | expires | expiresAfterFill | preventsAsTaker | amends | replaces | limitsNotional | limited,
			},
			{
				name: "STOP_LOSS_LIMIT FOK", wire: "STOP_LOSS_LIMIT", timeInForce: "FOK", selfTradePrevention: "NONE", ownExpiry: "UNFILLED_FOK_ORDER_EXPIRED",
				rejection: "STOP_PRICE_WOULD_TRIGGER_IMMEDIATELY", typ: order.StopLimit, tif: order.FillOrKill, limit: true, stop: true,
				can: takes | waits | triggers | accepts | expires | amends | replaces | limitsNotional | limited,
			},
			{
				name: "TAKE_PROFIT", wire: "TAKE_PROFIT", timeInForce: "GTC", selfTradePrevention: "EXPIRE_TAKER", ownExpiry: "INSUFFICIENT_LIQUIDITY",
				rejection: "STOP_PRICE_WOULD_TRIGGER_IMMEDIATELY", typ: order.TakeProfitMarket, tif: order.GoodTillCancel, stop: true,
				can: takes | waits | triggers | accepts | expires | expiresAfterFill | preventsAsTaker | amends | replaces | limitsNotional,
			},
			{
				name: "TAKE_PROFIT_LIMIT", wire: "TAKE_PROFIT_LIMIT", timeInForce: "GTC", selfTradePrevention: "EXPIRE_BOTH", rejection: "STOP_PRICE_WOULD_TRIGGER_IMMEDIATELY",
				typ: order.TakeProfitLimit, tif: order.GoodTillCancel, limit: true, stop: true,
				can: takes | rests | waits | triggers | accepts | preventsAsTaker | amends | replaces | limitsNotional | limited,
			},
			{
				name: "TAKE_PROFIT_LIMIT IOC", wire: "TAKE_PROFIT_LIMIT", timeInForce: "IOC", selfTradePrevention: "EXPIRE_BOTH", ownExpiry: "UNFILLED_IOC_QUANTITY_EXPIRED",
				rejection: "STOP_PRICE_WOULD_TRIGGER_IMMEDIATELY", typ: order.TakeProfitLimit, tif: order.ImmediateOrCancel, limit: true, stop: true,
				can: takes | waits | triggers | accepts | expires | expiresAfterFill | preventsAsTaker | amends | replaces | limitsNotional | limited,
			},
			{
				name: "TAKE_PROFIT_LIMIT FOK", wire: "TAKE_PROFIT_LIMIT", timeInForce: "FOK", selfTradePrevention: "EXPIRE_TAKER", ownExpiry: "UNFILLED_FOK_ORDER_EXPIRED",
				rejection: "STOP_PRICE_WOULD_TRIGGER_IMMEDIATELY", typ: order.TakeProfitLimit, tif: order.FillOrKill, limit: true, stop: true,
				can: takes | waits | triggers | accepts | expires | preventsAsTaker | amends | replaces | limitsNotional | limited,
			},
			{
				name: "LIMIT iceberg", wire: "LIMIT", timeInForce: "GTC", selfTradePrevention: "EXPIRE_BOTH", extra: `"F":"0.1",`, typ: order.Limit, tif: order.GoodTillCancel,
				limit: true, can: takes | rests | waits | accepts | preventsAsTaker | amends | replaces | limitsNotional | limited,
			},
			{
				name: "LIMIT_MAKER iceberg", wire: "LIMIT_MAKER", timeInForce: "GTC", selfTradePrevention: "EXPIRE_MAKER", extra: `"F":"0.1",`, rejection: "WOULD_MATCH_IMMEDIATELY",
				typ: order.LimitMaker, tif: order.PostOnly, limit: true, only: asset.Spot, can: rests | waits | accepts | amends | replaces,
			},
			{
				name: "STOP_LOSS_LIMIT iceberg", wire: "STOP_LOSS_LIMIT", timeInForce: "GTC", selfTradePrevention: "EXPIRE_TAKER", extra: `"F":"0.1",`,
				rejection: "STOP_PRICE_WOULD_TRIGGER_IMMEDIATELY", typ: order.StopLimit, tif: order.GoodTillCancel, limit: true, stop: true,
				can: takes | rests | waits | triggers | accepts | preventsAsTaker | amends | replaces | limitsNotional | limited,
			},
			{
				name: "TAKE_PROFIT_LIMIT iceberg", wire: "TAKE_PROFIT_LIMIT", timeInForce: "GTC", selfTradePrevention: "EXPIRE_MAKER", extra: `"F":"0.1",`,
				rejection: "STOP_PRICE_WOULD_TRIGGER_IMMEDIATELY", typ: order.TakeProfitLimit, tif: order.GoodTillCancel, limit: true, stop: true,
				can: takes | rests | waits | triggers | accepts | amends | replaces | limitsNotional | limited,
			},
			{
				name: "trailing STOP_LOSS before it tracks", wire: "STOP_LOSS", timeInForce: "GTC", selfTradePrevention: "EXPIRE_MAKER", extra: trailingDelta,
				rejection: "STOP_PRICE_WOULD_TRIGGER_IMMEDIATELY", typ: order.TrailingStop, tif: order.GoodTillCancel, stop: true, can: waits | accepts | amends | replaces,
			},
			{
				name: "trailing STOP_LOSS", wire: "STOP_LOSS", timeInForce: "GTC", selfTradePrevention: "EXPIRE_TAKER", extra: trailing, ownExpiry: "INSUFFICIENT_LIQUIDITY",
				typ: order.TrailingStop, tif: order.GoodTillCancel, stop: true, can: takes | waits | triggers | expires | expiresAfterFill | preventsAsTaker | amends | limitsNotional,
			},
			{
				name: "trailing STOP_LOSS_LIMIT before it tracks", wire: "STOP_LOSS_LIMIT", timeInForce: "GTC", selfTradePrevention: "EXPIRE_BOTH", extra: trailingDelta,
				rejection: "STOP_PRICE_WOULD_TRIGGER_IMMEDIATELY", typ: order.TrailingStopLimit, tif: order.GoodTillCancel, limit: true, stop: true, can: waits | accepts | amends | replaces,
			},
			{
				name: "trailing STOP_LOSS_LIMIT", wire: "STOP_LOSS_LIMIT", timeInForce: "GTC", selfTradePrevention: "EXPIRE_BOTH", extra: trailing, typ: order.TrailingStopLimit,
				tif: order.GoodTillCancel, limit: true, stop: true, can: takes | rests | waits | triggers | preventsAsTaker | amends | limitsNotional | limited,
			},
			{
				name: "trailing TAKE_PROFIT before it tracks", wire: "TAKE_PROFIT", timeInForce: "GTC", selfTradePrevention: "NONE", extra: trailingDelta,
				rejection: "STOP_PRICE_WOULD_TRIGGER_IMMEDIATELY", typ: order.TakeProfitMarket, tif: order.GoodTillCancel, stop: true, can: waits | accepts | amends | replaces,
			},
			{
				name: "trailing TAKE_PROFIT", wire: "TAKE_PROFIT", timeInForce: "GTC", selfTradePrevention: "EXPIRE_BOTH", extra: trailing, ownExpiry: "INSUFFICIENT_LIQUIDITY",
				typ: order.TakeProfitMarket, tif: order.GoodTillCancel, stop: true, can: takes | waits | triggers | expires | expiresAfterFill | preventsAsTaker | amends | limitsNotional,
			},
			{
				name: "trailing TAKE_PROFIT_LIMIT before it tracks", wire: "TAKE_PROFIT_LIMIT", timeInForce: "GTC", selfTradePrevention: "EXPIRE_TAKER", extra: trailingDelta,
				rejection: "STOP_PRICE_WOULD_TRIGGER_IMMEDIATELY", typ: order.TakeProfitLimit, tif: order.GoodTillCancel, limit: true, stop: true, can: waits | accepts | amends | replaces,
			},
			{
				name: "trailing TAKE_PROFIT_LIMIT", wire: "TAKE_PROFIT_LIMIT", timeInForce: "GTC", selfTradePrevention: "EXPIRE_MAKER", extra: trailing, typ: order.TakeProfitLimit,
				tif: order.GoodTillCancel, limit: true, stop: true, can: takes | rests | waits | triggers | amends | limitsNotional | limited,
			},
			{
				name: "trailing STOP_LOSS_LIMIT IOC", wire: "STOP_LOSS_LIMIT", timeInForce: "IOC", selfTradePrevention: "EXPIRE_TAKER", extra: trailing,
				ownExpiry: "UNFILLED_IOC_QUANTITY_EXPIRED", typ: order.TrailingStopLimit, tif: order.ImmediateOrCancel, limit: true, stop: true,
				can: takes | waits | triggers | expires | expiresAfterFill | preventsAsTaker | amends | limitsNotional | limited,
			},
			{
				name: "trailing TAKE_PROFIT_LIMIT FOK", wire: "TAKE_PROFIT_LIMIT", timeInForce: "FOK", selfTradePrevention: "EXPIRE_BOTH", extra: trailing,
				ownExpiry: "UNFILLED_FOK_ORDER_EXPIRED", typ: order.TakeProfitLimit, tif: order.FillOrKill, limit: true, stop: true,
				can: takes | waits | triggers | expires | preventsAsTaker | amends | limitsNotional | limited,
			},
			{
				name: "trailing STOP_LOSS_LIMIT without a stop price before it tracks", wire: "STOP_LOSS_LIMIT", timeInForce: "GTC", selfTradePrevention: "EXPIRE_MAKER",
				extra: untracked, typ: order.TrailingStopLimit, tif: order.GoodTillCancel, limit: true, can: waits | accepts | amends | replaces,
			},
			{
				name: "trailing TAKE_PROFIT without a stop price before it tracks", wire: "TAKE_PROFIT", timeInForce: "GTC", selfTradePrevention: "EXPIRE_TAKER", extra: untracked,
				typ: order.TakeProfitMarket, tif: order.GoodTillCancel, can: waits | accepts | amends | replaces,
			},
			{
				name: "OCO limit maker leg", wire: "LIMIT_MAKER", timeInForce: "GTC", selfTradePrevention: "EXPIRE_MAKER", list: "42", typ: order.LimitMaker, tif: order.PostOnly,
				limit: true, can: rests | waits | accepts | cancelsOther | amends,
			},
			{
				name: "OCO stop-limit leg", wire: "STOP_LOSS_LIMIT", timeInForce: "GTC", selfTradePrevention: "EXPIRE_TAKER", list: "42", typ: order.StopLimit,
				tif: order.GoodTillCancel, limit: true, stop: true, can: takes | rests | waits | triggers | accepts | preventsAsTaker | cancelsOther | amends | limitsNotional | limited,
			},
			{
				name: "OCO trailing stop-limit leg", wire: "STOP_LOSS_LIMIT", timeInForce: "GTC", selfTradePrevention: "EXPIRE_BOTH", extra: trailing, list: "42",
				typ: order.TrailingStopLimit, tif: order.GoodTillCancel, limit: true, stop: true,
				can: takes | rests | waits | triggers | preventsAsTaker | cancelsOther | amends | limitsNotional | limited,
			},
			{
				name: "OTO working leg", wire: "LIMIT", timeInForce: "GTC", selfTradePrevention: "EXPIRE_BOTH", list: "43", typ: order.Limit, tif: order.GoodTillCancel,
				limit: true, can: takes | rests | waits | accepts | preventsAsTaker | amends | limitsNotional | limited,
			},
			{
				name: "OTO pending leg", wire: "MARKET", timeInForce: "GTC", selfTradePrevention: "EXPIRE_TAKER", list: "43", ownExpiry: "INSUFFICIENT_LIQUIDITY",
				typ: order.Market, tif: order.GoodTillCancel, can: takes | accepts | pends | expires | expiresAfterFill | preventsAsTaker | limitsNotional,
			},
		} {
			can := k.can
			if k.tif == order.FillOrKill {
				// A fill-or-kill order fills whole or not at all, where others can end with part of their quantity filled
				can |= whole
			} else {
				can |= partial
			}
			for _, s := range sides {
				for _, u := range append(append([]update{}, s.updates...), shared...) {
					if can&u.needs != u.needs {
						continue
					}
					for _, a := range []asset.Item{asset.Spot, asset.Margin} {
						if k.only != asset.Empty && k.only != a || u.only != asset.Empty && u.only != a {
							continue
						}
						t.Run(a.String()+" "+k.name+" "+s.wire+" "+u.name, func(t *testing.T) {
							t.Parallel()
							ex := newTestExchange(t)
							exp := u.exp.Copy()
							price, stopPrice, quoteQty := "0", "0", "0"
							if k.quoteSized {
								quoteQty, exp.QuoteAmount = s.quoteQty, s.quoteAmount
							}
							if k.limit {
								price, exp.Price = "3.1", 3.1
							}
							if k.stop {
								stopPrice, exp.TriggerPrice = s.stopPrice, s.trigger
							}
							event := u.event
							if u.ownExpiry {
								event += `,"eR":"` + k.ownExpiry + `"`
							}
							if u.effective != "" && u.effective != k.selfTradePrevention {
								// Binance reports the mode it applied only where it differs from the order's own
								event += `,"eV":"` + u.effective + `"`
							}
							rejection := "NONE"
							if u.rejected {
								rejection = cmp.Or(k.rejection, "INSUFFICIENT_BALANCES")
							}
							frame := []byte(`{"e":"executionReport","E":1791285062001,"s":"BTCUSDT","c":"gct-order","S":"` + s.wire + `","o":"` + k.wire + `","f":"` + k.timeInForce + `","q":"0.4","p":"` + price + `","P":"` + stopPrice + `","Q":"` + quoteQty + `",` + k.extra + `"g":` + cmp.Or(k.list, "-1") + `,"V":"` + k.selfTradePrevention + `",` + event + `,"r":"` + rejection + `","i":3,"T":1791285062000,"O":1791285059000}`)
							require.NoError(t, ex.processExecutionReport(t.Context(), a, frame), "processExecutionReport must not error")
							d := relayedOrder(t, ex)
							exp.Amount = 0.4
							exp.Type = k.typ
							if typ, ok := marginTypes[k.typ]; ok && a == asset.Margin {
								exp.Type = typ
							}
							exp.TimeInForce = k.tif
							exp.Side = s.side
							exp.CostAsset = currency.USDT
							exp.Exchange = ex.Name
							exp.OrderID = "3"
							exp.ClientOrderID = cmp.Or(exp.ClientOrderID, "gct-order")
							exp.AssetType = a
							exp.Date = time.UnixMilli(1791285059000)
							exp.LastUpdated = time.UnixMilli(1791285062000)
							if exp.Status.IsInactive() {
								exp.CloseTime = exp.LastUpdated
							}
							exp.Pair = currency.NewPairWithDelimiter("BTC", "USDT", "-")
							fillTrades(&exp)
							assert.Equal(t, exp, d.Copy(), "processExecutionReport should relay the update's order with its own fill")
						})
					}
				}
			}
		}
	})

	t.Run("keeps an order's allocation fills apart", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		secondAllocation := `"x":"TRADE","X":"PARTIALLY_FILLED","l":"1","z":"3","L":"15000","t":-1,"Z":"43000","Y":"15000","n":"0","N":"BTC","m":false,"b":"ONE_PARTY_TRADE_REPORT","a":1,"k":"SOR"`
		events := []string{
			`"x":"TRADE","X":"PARTIALLY_FILLED","l":"2","z":"2","L":"14000","t":-1,"Z":"28000","Y":"28000","n":"0","N":"BTC","m":false,"b":"ONE_PARTY_TRADE_REPORT","a":0,"k":"SOR"`,
			secondAllocation,
			secondAllocation,
			// The rest of the order rests on its own book, where it fills by a trade
			`"x":"TRADE","X":"FILLED","l":"1","z":"4","L":"15000","t":0,"Z":"58000","Y":"15000","n":"0.001","N":"BTC","m":true,"k":"EXCHANGE"`,
		}
		for _, event := range events {
			frame := `{"e":"executionReport","E":1791285062001,"s":"BTCUSDT","c":"gct-sor","S":"BUY","o":"LIMIT","f":"GTC","q":"4","p":"15000","P":"0","Q":"0",` + event + `,"r":"NONE","i":4,"T":1791285062000,"O":1791285059000,"uS":true}`
			require.NoError(t, ex.processExecutionReport(t.Context(), asset.Spot, []byte(frame)), "processExecutionReport must not error")
		}
		payloads := relayedPayloads(ex)
		require.Len(t, payloads, len(events), "processExecutionReport must relay each report")
		stored, ok := payloads[0].(*order.Detail)
		require.True(t, ok, "the first payload must be an order detail")
		for _, payload := range payloads[1:] {
			update, ok := payload.(*order.Detail)
			require.True(t, ok, "each payload must be an order detail")
			require.NoError(t, stored.UpdateOrderFromDetail(update), "UpdateOrderFromDetail must not error")
		}
		assert.Equal(t, 4.0, stored.ExecutedAmount, "the order should have executed its allocations and its trade")
		exp := []order.TradeHistory{
			{Price: 14000, Amount: 2, FeeAsset: "BTC", Exchange: ex.Name, TID: "alloc-0", Type: order.Limit, Side: order.Buy, Timestamp: time.UnixMilli(1791285062000), Total: 28000},
			{Price: 15000, Amount: 1, FeeAsset: "BTC", Exchange: ex.Name, TID: "alloc-1", Type: order.Limit, Side: order.Buy, Timestamp: time.UnixMilli(1791285062000), Total: 15000},
			{Price: 15000, Amount: 1, Fee: 0.001, FeeAsset: "BTC", Exchange: ex.Name, TID: "0", Type: order.Limit, Side: order.Buy, IsMaker: true, Timestamp: time.UnixMilli(1791285062000), Total: 15000},
		}
		assert.Equal(t, exp, stored.Trades, "the order should keep each allocation and trade as one fill of its own")
	})
}

// TestProcessListStatus feeds an OCO order list's events and applies what is relayed to the order as GCT tracks it
// after SubmitOrder, by the list's ID
func TestProcessListStatus(t *testing.T) {
	t.Parallel()
	pair := currency.NewPairWithDelimiter("BTC", "USDT", "-")
	for _, tc := range []struct {
		name         string
		frames       []string
		listStatuses int
		updates      int
		exp          order.Detail
	}{
		{
			name: "limit maker leg fills and stop leg expires",
			frames: []string{
				`{"subscriptionId":0,"event":{"e":"executionReport","E":1791284900000,"s":"BTCUSDT","c":"leg-stop","S":"SELL","o":"STOP_LOSS_LIMIT","f":"GTC","q":"0.00100000","p":"69000.00000000","P":"70000.00000000","F":"0.00000000","g":1930,"C":"","x":"EXPIRED","X":"EXPIRED","r":"NONE","i":5001,"l":"0.00000000","z":"0.00000000","L":"0.00000000","n":"0","N":null,"T":1791284900000,"t":-1,"I":1,"w":false,"m":false,"M":false,"O":1791284813000,"Z":"0.00000000","Y":"0.00000000","Q":"0.00000000","V":"NONE","eR":"OCO_TRIGGER"}}`,
				`{"subscriptionId":0,"event":{"e":"executionReport","E":1791284900000,"s":"BTCUSDT","c":"leg-limit","S":"SELL","o":"LIMIT_MAKER","f":"GTC","q":"0.00100000","p":"90000.00000000","P":"0.00000000","F":"0.00000000","g":1930,"C":"","x":"TRADE","X":"FILLED","r":"NONE","i":5002,"l":"0.00100000","z":"0.00100000","L":"90000.00000000","n":"0.09","N":"USDT","T":1791284900000,"t":77,"I":2,"w":false,"m":true,"M":true,"O":1791284813000,"Z":"90.00000000","Y":"90.00000000","Q":"0.00000000","V":"NONE"}}`,
				`{"subscriptionId":0,"event":{"e":"listStatus","E":1791284900000,"s":"BTCUSDT","g":1930,"c":"OCO","l":"ALL_DONE","L":"ALL_DONE","r":"NONE","C":"gct-oco","T":1791284900001,"O":[{"s":"BTCUSDT","i":5001,"c":"leg-stop"},{"s":"BTCUSDT","i":5002,"c":"leg-limit"}]}}`,
			},
			listStatuses: 1,
			updates:      1,
			exp: order.Detail{
				OrderID: "list-1930", ClientOrderID: "gct-oco", Type: order.OCO, Status: order.Closed,
				LastUpdated: time.UnixMilli(1791284900001), CloseTime: time.UnixMilli(1791284900001), Pair: pair,
			},
		},
		{
			name: "failed cancellation leaves the list working",
			frames: []string{
				`{"subscriptionId":0,"event":{"e":"listStatus","E":1791284900000,"s":"BTCUSDT","g":1930,"c":"OCO","l":"EXEC_STARTED","L":"EXECUTING","r":"NONE","C":"gct-oco","T":1791284900001,"O":[{"s":"BTCUSDT","i":5001,"c":"leg-stop"},{"s":"BTCUSDT","i":5002,"c":"leg-limit"}]}}`,
				`{"subscriptionId":0,"event":{"e":"listStatus","E":1791284910000,"s":"BTCUSDT","g":1930,"c":"OCO","l":"RESPONSE","L":"REJECT","r":"NONE","C":"gct-oco","T":1791284910001,"O":[{"s":"BTCUSDT","i":5001,"c":"leg-stop"},{"s":"BTCUSDT","i":5002,"c":"leg-limit"}]}}`,
			},
			listStatuses: 2,
			updates:      1,
			exp:          order.Detail{OrderID: "list-1930", ClientOrderID: "gct-oco", Type: order.OCO, Status: order.Active, Pair: pair},
		},
		{
			name: "leg client order ID change updates the list",
			frames: []string{
				`{"subscriptionId":0,"event":{"e":"listStatus","E":1791284900000,"s":"BTCUSDT","g":1930,"c":"OCO","l":"EXEC_STARTED","L":"EXECUTING","r":"NONE","C":"gct-oco","T":1791284900001,"O":[{"s":"BTCUSDT","i":5001,"c":"leg-stop"},{"s":"BTCUSDT","i":5002,"c":"leg-limit"}]}}`,
				`{"subscriptionId":0,"event":{"e":"listStatus","E":1791284920000,"s":"BTCUSDT","g":1930,"c":"OCO","l":"UPDATED","L":"EXECUTING","r":"NONE","C":"gct-oco","T":1791284920001,"O":[{"s":"BTCUSDT","i":5001,"c":"leg-stop-renamed"},{"s":"BTCUSDT","i":5002,"c":"leg-limit"}]}}`,
			},
			listStatuses: 2,
			updates:      2,
			exp:          order.Detail{OrderID: "list-1930", ClientOrderID: "gct-oco", Type: order.OCO, Status: order.Active, Pair: pair},
		},
		{
			name: "OTO list with the same ID updates no order",
			frames: []string{
				`{"subscriptionId":0,"event":{"e":"listStatus","E":1791284900000,"s":"BTCUSDT","g":1930,"c":"OTO","l":"EXEC_STARTED","L":"EXECUTING","r":"NONE","C":"gct-oto","T":1791284900001,"O":[{"s":"BTCUSDT","i":6001,"c":"working-leg"},{"s":"BTCUSDT","i":6002,"c":"pending-leg"}]}}`,
				`{"subscriptionId":0,"event":{"e":"listStatus","E":1791284910000,"s":"BTCUSDT","g":1930,"c":"OTO","l":"UPDATED","L":"EXECUTING","r":"NONE","C":"gct-oto","T":1791284910001,"O":[{"s":"BTCUSDT","i":6001,"c":"working-leg-renamed"},{"s":"BTCUSDT","i":6002,"c":"pending-leg"}]}}`,
				`{"subscriptionId":0,"event":{"e":"listStatus","E":1791284920000,"s":"BTCUSDT","g":1930,"c":"OTO","l":"RESPONSE","L":"REJECT","r":"NONE","C":"gct-oto","T":1791284920001,"O":[{"s":"BTCUSDT","i":6001,"c":"working-leg-renamed"},{"s":"BTCUSDT","i":6002,"c":"pending-leg"}]}}`,
				`{"subscriptionId":0,"event":{"e":"listStatus","E":1791284930000,"s":"BTCUSDT","g":1930,"c":"OTO","l":"ALL_DONE","L":"ALL_DONE","r":"NONE","C":"gct-oto","T":1791284930001,"O":[{"s":"BTCUSDT","i":6001,"c":"working-leg-renamed"},{"s":"BTCUSDT","i":6002,"c":"pending-leg"}]}}`,
			},
			listStatuses: 4,
			exp:          order.Detail{OrderID: "list-1930", ClientOrderID: "gct-oco", Type: order.OCO, Status: order.Active, Pair: pair},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, a := range []asset.Item{asset.Spot, asset.Margin} {
				t.Run(a.String(), func(t *testing.T) {
					t.Parallel()
					ex := newTestExchange(t)
					ex.userData.expect(a.String(), &assetAccount{asset: a})
					ex.userData.recordResponse(a.String(), []byte(`{"id":"`+a.String()+`","status":200,"result":{"subscriptionId":0}}`))
					tracked := &order.Detail{Exchange: ex.Name, OrderID: "list-1930", ClientOrderID: "gct-oco", Type: order.OCO, Status: order.Active, AssetType: a, Pair: pair}
					for _, frame := range tc.frames {
						require.NoErrorf(t, ex.wsHandleSpotAPIData(t.Context(), nil, []byte(frame)), "wsHandleSpotAPIData must not error for a %s event", a)
					}
					var listStatuses, updates int
					for _, payload := range relayedPayloads(ex) {
						switch p := payload.(type) {
						case *WebsocketListStatus:
							require.Less(t, listStatuses, tc.listStatuses, "each list status event must be relayed once")
							var frame struct {
								Event WebsocketListStatus `json:"event"`
							}
							// Every row's list status events come last
							require.NoError(t, json.Unmarshal([]byte(tc.frames[len(tc.frames)-tc.listStatuses+listStatuses]), &frame), "Unmarshal must not error")
							assert.Equal(t, &frame.Event, p, "an event should be relayed as it came")
							listStatuses++
						case *order.Detail:
							// The engine applies an order update to the tracked order with the same ID
							if p.OrderID == tracked.OrderID {
								require.NoError(t, tracked.UpdateOrderFromDetail(p), "UpdateOrderFromDetail must not error")
								updates++
							}
						}
					}
					assert.Equal(t, tc.listStatuses, listStatuses, "each list status event should be relayed")
					require.Equal(t, tc.updates, updates, "the order list's events must update the tracked order the expected number of times")
					exp := tc.exp
					exp.Exchange, exp.AssetType = ex.Name, a
					assert.Equal(t, &exp, tracked, "the tracked order list should take its list status")
				})
			}
		})
	}

	process := func(ctx context.Context, ex *Exchange, listStatusType, listOrderStatus string) error {
		return ex.processListStatus(ctx, asset.Spot, fmt.Appendf(nil, `{"e":"listStatus","E":1791284900000,"s":"BTCUSDT","g":1930,"c":"OCO","l":%q,"L":%q,"r":"NONE","C":"gct-oco","T":1791284900001,"O":[{"s":"BTCUSDT","i":5001,"c":"leg-stop"},{"s":"BTCUSDT","i":5002,"c":"leg-limit"}]}`, listStatusType, listOrderStatus))
	}
	t.Run("consumer changing the event", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		testConsumerChangesEvent(t, ex, func(event *WebsocketListStatus) {
			event.Orders[0], event.Orders[1] = WebsocketListStatusOrder{}, WebsocketListStatusOrder{} // The race detector misses what clear writes
			*event = WebsocketListStatus{}
		}, func() error { return process(t.Context(), ex, "EXEC_STARTED", "EXECUTING") })
	})
	t.Run("full relay", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		testFullRelay(t, ex, func(ctx context.Context) error { return process(ctx, ex, "EXEC_STARTED", "EXECUTING") }, new(WebsocketListStatus), new(order.Detail))
		testFullRelay(t, ex, func(ctx context.Context) error { return process(ctx, ex, "RESPONSE", "REJECT") }, new(WebsocketListStatus))
	})
}

// keptConnection stands in for a WebSocket API connection whose identity alone matters
type keptConnection struct{ websocket.Connection }

func TestWebsocketAPIConnectionRetire(t *testing.T) {
	t.Parallel()
	var w websocketAPIConnection
	conn := &keptConnection{}
	w.set(conn, time.Hour)
	held, release := w.acquire()
	require.Same(t, conn, held, "acquire must return the kept connection")
	retired := make(chan struct{}, 2)
	// A second notice for the same connection waits for the same requests
	for _, wait := range []func(){w.retire(conn), w.retire(conn)} {
		go func() {
			wait()
			retired <- struct{}{}
		}()
	}
	assert.Nil(t, w.get(), "a retired connection should not be returned for requests")
	held, _ = w.acquire()
	assert.Nil(t, held, "a retired connection should take no more requests")
	assert.Same(t, conn, w.kept(), "a retired connection should still be kept until another replaces it")
	assert.Never(t, func() bool { return len(retired) > 0 }, 100*time.Millisecond, time.Millisecond, "retire should wait for the requests in flight")
	release()
	assert.Eventually(t, func() bool { return len(retired) == 2 }, 30*time.Second, time.Millisecond, "retire should return once the requests in flight have")

	// Neither another connection nor a request outliving its response limit holds a retirement up
	other := &keptConnection{}
	w.set(other, 10*time.Millisecond)
	w.retire(conn)()
	held, release = w.acquire()
	require.Same(t, other, held, "retiring another connection must leave the kept one taking requests")
	defer release()
	returned := make(chan struct{})
	wait := w.retire(other)
	go func() {
		wait()
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(30 * time.Second):
		assert.Fail(t, "retire should stop waiting once the response limit has passed")
	}
}

func TestWebsocketAPIConnectionSet(t *testing.T) {
	t.Parallel()
	var w websocketAPIConnection
	first, second := &keptConnection{}, &keptConnection{}
	w.set(first, time.Hour)
	assert.Same(t, first, w.get(), "set should keep the connection for requests")
	assert.Equal(t, time.Hour, w.responseLimit, "set should keep the connection's response limit")
	_, release := w.acquire()
	waitFirst := w.retire(first)

	w.set(second, 30*time.Second)
	assert.Same(t, second, w.get(), "set should replace a retired connection with one taking requests")
	assert.Equal(t, 30*time.Second, w.responseLimit, "set should replace the response limit with a shorter one")
	start := time.Now()
	w.retire(second)()
	assert.Less(t, time.Since(start), 30*time.Second, "a new connection should have none of the replaced one's requests in flight")
	assertWaitsFor(t, release, waitFirst)

	w.set(second, time.Minute)
	assert.Same(t, second, w.get(), "set should have a retired connection take requests again")
	assert.Equal(t, time.Minute, w.responseLimit, "set should replace the response limit with a longer one")
	w.set(nil, 0)
	assert.Nil(t, w.kept(), "set should keep no connection when given none")
	assert.Zero(t, w.responseLimit, "set should keep no response limit without a connection")
	w.mu.RLock()
	assertWaitsFor(t, w.mu.RUnlock, func() { w.set(first, time.Hour) })
}

func TestWebsocketAPIConnectionGet(t *testing.T) {
	t.Parallel()
	var w websocketAPIConnection
	assert.Nil(t, w.get(), "get should return no connection before one is kept")
	first, second := &keptConnection{}, &keptConnection{}
	w.set(first, time.Hour)
	w.retire(second)
	assert.Same(t, first, w.get(), "get should return the kept connection though another is retired")
	w.retire(first)
	assert.Nil(t, w.get(), "get should not return a retired connection")
	w.set(second, time.Hour)
	assert.Same(t, second, w.get(), "get should return the connection that replaced a retired one")
	w.set(nil, 0)
	assert.Nil(t, w.get(), "get should return no connection while none is kept")
	w.mu.Lock()
	assertWaitsFor(t, w.mu.Unlock, func() { w.get() })
}

func TestWebsocketAPIConnectionKept(t *testing.T) {
	t.Parallel()
	var w websocketAPIConnection
	assert.Nil(t, w.kept(), "kept should return no connection before one is kept")
	first, second := &keptConnection{}, &keptConnection{}
	w.set(first, time.Hour)
	assert.Same(t, first, w.kept(), "kept should return the kept connection")
	w.retire(first)
	assert.Same(t, first, w.kept(), "kept should return a connection retired but not replaced")
	w.set(second, time.Hour)
	assert.Same(t, second, w.kept(), "kept should return the connection that replaced a retired one")
	w.set(nil, 0)
	assert.Nil(t, w.kept(), "kept should return no connection while none is kept")
	w.mu.Lock()
	assertWaitsFor(t, w.mu.Unlock, func() { w.kept() })
}

func TestWebsocketAPIConnectionAcquire(t *testing.T) {
	t.Parallel()
	first, second := &keptConnection{}, &keptConnection{}
	for _, tc := range []struct {
		name string
		keep func(*websocketAPIConnection)
	}{
		{"no connection kept yet", func(*websocketAPIConnection) {}},
		{"no connection kept", func(w *websocketAPIConnection) { w.set(nil, 0) }},
		{"connection retired", func(w *websocketAPIConnection) {
			w.set(first, 30*time.Second)
			w.retire(first)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var w websocketAPIConnection
			tc.keep(&w)
			conn, release := w.acquire()
			assert.Nil(t, conn, "acquire should return no connection that takes no requests")
			assert.Nil(t, release, "acquire should return nothing to release without a connection")
			start := time.Now()
			w.retire(first)()
			assert.Less(t, time.Since(start), 30*time.Second, "a refused request should not be left in flight for a retirement to wait on")
		})
	}

	for _, tc := range []struct {
		name string
		// kept is the connection kept for the second request, and firstLast has the first request return after it
		kept      *keptConnection
		firstLast bool
	}{
		{"two requests on a connection returning in order", first, false},
		{"two requests on a connection returning in reverse", first, true},
		{"requests on a connection and on its replacement", second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var w websocketAPIConnection
			w.set(first, time.Hour)
			conn, releaseFirst := w.acquire()
			assert.Same(t, first, conn, "acquire should return the kept connection")
			require.True(t, w.mu.TryLock(), "a request in flight must not hold the connection's lock")
			w.mu.Unlock()
			if tc.kept != first {
				w.set(tc.kept, time.Hour)
			}
			conn, releaseSecond := w.acquire()
			assert.Same(t, tc.kept, conn, "acquire should return the kept connection while an earlier request is in flight")
			wait := w.retire(tc.kept)
			conn, _ = w.acquire()
			assert.Nil(t, conn, "acquire should not return a retired connection with requests in flight")
			releases := []func(){releaseFirst, releaseSecond}
			if tc.firstLast {
				slices.Reverse(releases)
			}
			releases[0]()
			assertWaitsFor(t, releases[1], wait)
		})
	}

	var w websocketAPIConnection
	w.mu.Lock()
	assertWaitsFor(t, w.mu.Unlock, func() { w.acquire() })
}

// newServerShutdownTestExchange returns an exchange with authenticated websocket use, its spot streams served by a mock
// and its WebSocket API by one that signals each request on received and answers it with a filled order only once
// answer is called
func newServerShutdownTestExchange(t *testing.T) (ex *Exchange, received <-chan struct{}, answer func()) {
	t.Helper()
	ex = newTestExchange(t)
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
	arrived, answered := make(chan struct{}, 10), make(chan struct{})
	answer = sync.OnceFunc(func() { close(answered) })
	t.Cleanup(answer)
	apiServer := httptest.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(_ testing.TB, msg []byte, w *gws.Conn) error {
		var req WebsocketAPIRequest
		if err := json.Unmarshal(msg, &req); err != nil {
			return err
		}
		arrived <- struct{}{}
		<-answered
		return w.WriteMessage(gws.TextMessage, fmt.Appendf(nil, `{"id":%q,"status":200,"result":{"symbol":"BTCUSDT","orderId":1,"orderListId":-1,"clientOrderId":"x","transactTime":1791284980615,"status":"FILLED"}}`, req.ID))
	}))
	apiServer.Start()
	// A response limit no test waits out, so a connection closed only once the limit has passed fails the tests
	ex.Config.WebsocketResponseMaxLimit = 5 * time.Minute
	useAPIAndStreamWebsockets(t, ex, "ws"+strings.TrimPrefix(apiServer.URL, "http"))
	// Without authentication on connecting, the WebSocket API is sent no User Data Stream subscriptions to answer
	ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	require.True(t, ex.canUseWebsocketAPIForOrders(), "orders must use the connected WebSocket API")
	return ex, arrived, answer
}

func TestServerShutdownLetsRequestsReturn(t *testing.T) {
	t.Parallel()
	// Binance sends serverShutdown before it disconnects and still answers the requests it has, so an order placed
	// before the notice must not come back failed, which would have a caller place it again
	apiNotice := func(t *testing.T, ex *Exchange, api, _ websocket.Connection) {
		t.Helper()
		require.NoError(t, ex.wsHandleSpotAPIData(t.Context(), api, []byte(`{"event":{"e":"serverShutdown","E":1770123456789}}`)), "wsHandleSpotAPIData must not error")
	}
	streamNotice := func(t *testing.T, ex *Exchange, _, streams websocket.Connection) {
		t.Helper()
		require.NoError(t, ex.wsHandleData(t.Context(), streams, []byte(`{"stream":"!serverShutdown","data":{"e":"serverShutdown","E":1770123456789}}`)), "wsHandleData must not error")
	}
	for _, tc := range []struct {
		name             string
		notices          []func(*testing.T, *Exchange, websocket.Connection, websocket.Connection)
		websocketStopped bool
	}{
		{"WebSocket API notice", []func(*testing.T, *Exchange, websocket.Connection, websocket.Connection){apiNotice}, false},
		{"stream notice", []func(*testing.T, *Exchange, websocket.Connection, websocket.Connection){streamNotice}, true},
		{"WebSocket API notice twice", []func(*testing.T, *Exchange, websocket.Connection, websocket.Connection){apiNotice, apiNotice}, false},
		{"WebSocket API notice, then stream notice", []func(*testing.T, *Exchange, websocket.Connection, websocket.Connection){apiNotice, streamNotice}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, received, answer := newServerShutdownTestExchange(t)
			api, err := ex.Websocket.GetConnection(spotWebsocketAPI)
			require.NoError(t, err, "GetConnection must not error for the WebSocket API")
			streams, err := ex.Websocket.GetConnection(asset.Spot)
			require.NoError(t, err, "GetConnection must not error for the streams")
			placed := make(chan error, 1)
			var resp *WebsocketOrderResponse
			go func() {
				var err error
				resp, err = ex.WebsocketPlaceNewOrder(t.Context(), &WebsocketPlaceOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeMarket, Quantity: 1})
				placed <- err
			}()
			select {
			case <-received:
			case <-time.After(30 * time.Second):
				require.FailNow(t, "the order request must reach the WebSocket API")
			}
			for _, notice := range tc.notices {
				notice(t, ex, api, streams)
			}
			assert.False(t, ex.canUseWebsocketAPIForOrders(), "orders should go over REST once a server shutdown is announced")
			assert.Never(t, func() bool { return !isConnected(api) }, 200*time.Millisecond, 5*time.Millisecond, "the WebSocket API connection should stay open while a request on it is in flight")
			answer()
			select {
			case err := <-placed:
				require.NoError(t, err, "WebsocketPlaceNewOrder must return the response to an order placed before the notice")
				assert.Equal(t, "FILLED", resp.Status, "WebsocketPlaceNewOrder should return the filled order")
			case <-time.After(30 * time.Second):
				require.FailNow(t, "WebsocketPlaceNewOrder must return once its response arrives")
			}
			assert.Eventually(t, func() bool { return !isConnected(api) }, 30*time.Second, 5*time.Millisecond, "the WebSocket API connection should close once its requests have returned")
			if tc.websocketStopped {
				assert.Eventually(t, func() bool { return !ex.Websocket.IsConnected() }, 30*time.Second, 5*time.Millisecond, "the stream notice should shut the websocket down for the connection monitor to reconnect")
			} else {
				assert.True(t, ex.Websocket.IsConnected(), "the WebSocket API notice should leave the streams connected")
			}
		})
	}
}

func TestServerShutdownLeavesReconnectedWebsocket(t *testing.T) {
	t.Parallel()
	ex, received, _ := newServerShutdownTestExchange(t)
	streams, err := ex.Websocket.GetConnection(asset.Spot)
	require.NoError(t, err, "GetConnection must not error for the streams")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	placed := make(chan error, 1)
	go func() {
		_, err := ex.WebsocketPlaceNewOrder(ctx, &WebsocketPlaceOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeMarket, Quantity: 1})
		placed <- err
	}()
	select {
	case <-received:
	case <-time.After(30 * time.Second):
		require.FailNow(t, "the order request must reach the WebSocket API")
	}
	require.NoError(t, ex.wsHandleData(t.Context(), streams, []byte(`{"stream":"!serverShutdown","data":{"e":"serverShutdown","E":1770123456789}}`)), "wsHandleData must not error")
	// The websocket shuts down and connects again while the notice waits for the request
	require.NoError(t, ex.Websocket.Shutdown(), "Shutdown must not error")
	ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	cancel()
	select {
	case err := <-placed:
		assert.ErrorIs(t, err, context.Canceled, "WebsocketPlaceNewOrder should return its cancellation")
	case <-time.After(30 * time.Second):
		require.FailNow(t, "WebsocketPlaceNewOrder must return once cancelled")
	}
	assert.Never(t, func() bool { return !ex.Websocket.IsConnected() }, 500*time.Millisecond, 5*time.Millisecond, "a notice for the connections a reconnection replaced should leave the new ones alone")
}

func TestWebsocketConnectAPI(t *testing.T) {
	t.Parallel()
	t.Run("dials and answers pings", func(t *testing.T) {
		t.Parallel()
		testConnectsAsSpot(t, (*Exchange).WebsocketConnectAPI)
	})

	// A server shutdown waits for the requests in flight on the WebSocket API connection as long as they wait for their
	// responses, which a configured response limit can lengthen
	for _, tc := range []struct {
		configured, exp time.Duration
	}{
		{config.DefaultWebsocketResponseMaxLimit, wsAPIResponseMaxLimit},
		{20 * time.Second, 20 * time.Second},
	} {
		t.Run(tc.configured.String(), func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			ex.Config.WebsocketResponseMaxLimit = tc.configured
			setup := ex.spotWebsocketAPIConnectionSetup(ex.Config)
			useMockWebsocket(t, ex, setup, wsAPIMock)
			require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
			ex.wsAPI.mu.RLock()
			limit := ex.wsAPI.responseLimit
			ex.wsAPI.mu.RUnlock()
			assert.Equal(t, tc.exp, limit, "the WebSocket API connection should be kept with its response limit")
		})
	}

	t.Run("dial cancelled by a shutdown", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		ex.Config.HTTPTimeout = time.Hour // Only the shutdown can end the dial
		dialled, answer := make(chan struct{}, 1), make(chan struct{})
		server := httptest.NewTestServer(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			dialled <- struct{}{}
			<-answer
		}))
		t.Cleanup(func() { close(answer) })
		server.Start()
		setup := ex.spotWebsocketAPIConnectionSetup(ex.Config)
		setup.URL = "ws" + strings.TrimPrefix(server.URL, "http")
		useWebsocket(t, ex, setup)
		result := make(chan error, 1)
		go func() { result <- ex.Websocket.Connect(t.Context()) }()
		select {
		case <-dialled:
		case <-time.After(30 * time.Second):
			require.Fail(t, "Connect must dial the WebSocket API")
		}
		require.NoError(t, shutdownWithin(ex), "Shutdown must not error")
		select {
		case err := <-result:
			require.NoError(t, err, "Connect must not report a dial that a shutdown cancelled")
		case <-time.After(30 * time.Second):
			require.Fail(t, "Connect must return without the server's answer")
		}
		assert.Nil(t, ex.wsAPI.kept(), "a connection dialled for a websocket since shut down should not be kept for requests")
	})
}

func TestCancelAllSpotOrdersListingRateWebsocketAPI(t *testing.T) {
	t.Parallel()
	// Spot orders go through the WebSocket API while it is connected, so the listing a cancellation of every symbol's
	// orders starts with chooses its pool there as over REST: the cancel pool while it can take the listing at once,
	// rather than queue behind market data on the IP pool, and the IP pool once a burst of cancellations has spent it
	for _, tc := range []struct {
		name  string
		limit func(request.RateLimitDefinitions, *request.RateLimiterWithWeight)
	}{
		{"IP pool held", func(definitions request.RateLimitDefinitions, exhausted *request.RateLimiterWithWeight) {
			for epl, cost := range endpointCosts {
				if cost.pool == spotIPPool {
					definitions[epl] = exhausted
				}
			}
		}},
		{"cancel pool spent", func(definitions request.RateLimitDefinitions, exhausted *request.RateLimiterWithWeight) {
			definitions[spotCancelAllListingRate] = exhausted
			definitions[spotOpenOrdersAllRate] = request.GetRateLimiterWithWeight(rate.NewLimiter(rate.Inf, 1), 1)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testCancelAllSpotOrdersListingRateWebsocketAPI(t, tc.limit)
		})
	}
}

func testCancelAllSpotOrdersListingRateWebsocketAPI(t *testing.T, limit func(request.RateLimitDefinitions, *request.RateLimiterWithWeight)) {
	t.Helper()
	ex := newTestExchange(t)
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
	useMockWebsocket(t, ex, ex.spotWebsocketAPIConnectionSetup(ex.Config), func(tb testing.TB, msg []byte, w *gws.Conn) error {
		tb.Helper()
		var req WebsocketAPIRequest
		if err := json.Unmarshal(msg, &req); err != nil {
			return err
		}
		var result string
		switch req.Method {
		case "openOrders.status":
			result = `[{"symbol":"BTCUSDT","orderId":11}]`
		case "openOrders.cancelAll":
			result = `[{"symbol":"BTCUSDT","orderId":11,"status":"CANCELED"}]`
		default:
			assert.Failf(tb, "unexpected request", "%s should not be requested", req.Method)
		}
		return w.WriteMessage(gws.TextMessage, fmt.Appendf(nil, `{"id":%q,"status":200,"result":%s}`, req.ID, result))
	})
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	require.True(t, ex.canUseWebsocketAPIForOrders(), "orders must go through the WebSocket API")
	if err := ex.EnableRateLimiter(); err != nil {
		require.ErrorIs(t, err, request.ErrRateLimiterAlreadyEnabled, "EnableRateLimiter must only fail for a rate limiter already enabled")
	}
	exhausted := request.NewRateLimitWithWeight(time.Hour, 1, 1)
	require.NoError(t, exhausted.RateLimit(t.Context()), "RateLimit must take the limiter's only token")
	limit(ex.Requester.GetRateLimiterDefinitions(), exhausted)
	resp, err := ex.CancelAllOrders(request.WithDelayNotAllowed(t.Context()), &order.Cancel{AssetType: asset.Spot})
	require.NoError(t, err, "CancelAllOrders must list open orders over the WebSocket API without waiting on a held pool")
	assert.Equal(t, map[string]string{"11": "CANCELED"}, resp.Status, "CancelAllOrders should cancel every symbol's open orders")
}

// retriedUserDataMock answers WebSocket API User Data Stream subscriptions, failing the first failures with -1001 and
// holding every later one while hold is closed, and counts the subscriptions it receives
func retriedUserDataMock(signatures *atomic.Int32, failures int32, hold <-chan struct{}) mockws.WsMockFunc {
	return func(_ testing.TB, msg []byte, w *gws.Conn) error {
		var req WebsocketAPIRequest
		if err := json.Unmarshal(msg, &req); err != nil {
			return err
		}
		if req.Method != "userDataStream.subscribe.signature" {
			return w.WriteMessage(gws.TextMessage, fmt.Appendf(nil, `{"id":%q,"status":400,"error":{"code":-1,"msg":"unexpected request"}}`, req.ID))
		}
		if signatures.Add(1) <= failures {
			return w.WriteMessage(gws.TextMessage, fmt.Appendf(nil, `{"id":%q,"status":400,"error":{"code":-1001,"msg":"Internal error; unable to process your request. Please try again."}}`, req.ID))
		}
		select {
		case <-hold:
			return nil
		default:
		}
		return w.WriteMessage(gws.TextMessage, fmt.Appendf(nil, `{"id":%q,"status":200,"result":{"subscriptionId":1}}`, req.ID))
	}
}

// newRetriedUserDataTestExchange returns an exchange with spot and margin enabled whose failed User Data Stream
// subscriptions are tried again after a millisecond. It fails any REST request, as the WebSocket API subscribes the spot
// account's stream with a signature alone
func newRetriedUserDataTestExchange(t *testing.T) *Exchange {
	t.Helper()
	ex := newSilentTestExchange(t)
	for _, a := range []asset.Item{asset.Spot, asset.Margin} {
		require.NoErrorf(t, ex.CurrencyPairs.IsAssetEnabled(a), "%s must be enabled", a)
	}
	ex.userDataRetry.delay = time.Millisecond
	return ex
}

func TestUserDataStreamSubscriptionRetried(t *testing.T) {
	t.Parallel()
	// A User Data Stream subscription failing while the WebSocket API connects is tried again in the background, rather
	// than leaving the account without its stream for as long as the connection stays up
	var signatures atomic.Int32
	ex := newRetriedUserDataTestExchange(t)
	useMockWebsocket(t, ex, ex.spotWebsocketAPIConnectionSetup(ex.Config), retriedUserDataMock(&signatures, 2, nil))
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	assert.Eventually(t, func() bool {
		return maps.Equal(map[uint64]asset.Item{1: asset.Spot}, userDataAssets(ex))
	}, 30*time.Second, time.Millisecond, "the failed subscription should be made again")
	assert.Equal(t, int32(3), signatures.Load(), "the spot subscription should be made again until it is made")
	// Each failure is reported, the connection's and each failed retry's
	reported := map[asset.Item]int{}
	for _, payload := range relayedPayloads(ex) {
		if err, ok := payload.(error); ok {
			for _, a := range []asset.Item{asset.Spot, asset.Margin} {
				if strings.Contains(err.Error(), a.String()+" user data stream unavailable") {
					reported[a]++
				}
			}
		}
	}
	assert.Equal(t, map[asset.Item]int{asset.Spot: 2}, reported, "each failed spot subscription should be reported, and margin's stream has its own connection")
}

func TestRetrySpotUserDataStream(t *testing.T) {
	t.Parallel()
	// A retry ends without a subscription request while the account is subscribed or a request for its subscription
	// awaits its response, once the connection is retired or no longer kept for requests, or while spot is disabled or
	// the credentials are unusable
	for _, tc := range []struct {
		name string
		seed func(*testing.T, *Exchange)
	}{
		{"subscribed", func(_ *testing.T, ex *Exchange) {
			ex.userData.expect("seeded", configuredAccount(ex, asset.Spot))
			ex.userData.recordResponse("seeded", []byte(`{"id":"seeded","status":200,"result":{"subscriptionId":7}}`))
		}},
		{"subscription request awaiting its response", func(_ *testing.T, ex *Exchange) {
			ex.userData.expect("seeded", configuredAccount(ex, asset.Spot))
		}},
		{"connection no longer kept for requests", func(_ *testing.T, ex *Exchange) { ex.wsAPI.set(&keptConnection{}, time.Minute) }},
		{"connection retired", func(_ *testing.T, ex *Exchange) { ex.wsAPI.retire(ex.wsAPI.get()) }},
		{"spot disabled", func(t *testing.T, ex *Exchange) {
			t.Helper()
			require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Spot, false), "SetAssetEnabled must not error")
		}},
		{"spot and margin disabled", func(t *testing.T, ex *Exchange) {
			t.Helper()
			for _, a := range []asset.Item{asset.Spot, asset.Margin} {
				require.NoErrorf(t, ex.CurrencyPairs.SetAssetEnabled(a, false), "SetAssetEnabled must not error for %s", a)
			}
		}},
		{"credentials unusable", func(_ *testing.T, ex *Exchange) { ex.SetCredentials(&accounts.Credentials{}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var signatures atomic.Int32
			ex := newRetriedUserDataTestExchange(t)
			useMockWebsocket(t, ex, ex.spotWebsocketAPIConnectionSetup(ex.Config), retriedUserDataMock(&signatures, 0, nil))
			require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
			conn := ex.wsAPI.get()
			require.NotNil(t, conn, "the WebSocket API connection must be kept")
			tc.seed(t, ex)
			ex.retrySpotUserDataStream(t.Context(), conn, true)
			require.Eventually(t, func() bool { return !userDataRetrying(ex, asset.Spot) }, 30*time.Second, time.Millisecond, "the retry must end")
			assert.Zero(t, signatures.Load(), "the retry should send no subscription request")
		})
	}

	for _, tc := range []struct {
		name   string
		margin bool
	}{
		{"subscribes an unsubscribed spot account", true},
		{"subscribes an unsubscribed spot account with margin disabled", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var signatures atomic.Int32
			ex := newRetriedUserDataTestExchange(t)
			require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Margin, tc.margin), "SetAssetEnabled must not error")
			useMockWebsocket(t, ex, ex.spotWebsocketAPIConnectionSetup(ex.Config), retriedUserDataMock(&signatures, 0, nil))
			require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
			conn := ex.wsAPI.get()
			require.NotNil(t, conn, "the WebSocket API connection must be kept")
			ex.retrySpotUserDataStream(t.Context(), conn, true)
			require.Eventually(t, func() bool { return len(userDataAssets(ex)) > 0 }, 30*time.Second, time.Millisecond, "the retry must subscribe the spot account")
			assert.Equal(t, map[uint64]asset.Item{1: asset.Spot}, userDataAssets(ex), "the retry should subscribe the spot account's stream")
			assert.Equal(t, int32(1), signatures.Load(), "the retry should send one subscription request")
		})
	}

	t.Run("subscribes the account again beside another account's stream", func(t *testing.T) {
		t.Parallel()
		// Another account's subscription, and its request awaiting a response, bring none of this account's events
		other := assetAccount{accounts.Credentials{Key: "other-key", Secret: "other-secret"}, asset.Spot}
		var signatures atomic.Int32
		ex := newRetriedUserDataTestExchange(t)
		useMockWebsocket(t, ex, ex.spotWebsocketAPIConnectionSetup(ex.Config), retriedUserDataMock(&signatures, 0, nil))
		require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
		for _, requestID := range []string{"subscribed", "awaited"} {
			ex.userData.expect(requestID, &other)
		}
		ex.userData.recordResponse("subscribed", []byte(`{"id":"subscribed","status":200,"result":{"subscriptionId":7}}`))
		conn := ex.wsAPI.get()
		require.NotNil(t, conn, "the WebSocket API connection must be kept")
		ex.retrySpotUserDataStream(t.Context(), conn, true)
		require.Eventually(t, func() bool { return len(userDataAssets(ex)) > 1 }, 30*time.Second, time.Millisecond, "the retry must subscribe the account")
		ex.userData.mu.Lock()
		defer ex.userData.mu.Unlock()
		assert.Equal(t, map[uint64]assetAccount{7: other, 1: *configuredAccount(ex, asset.Spot)}, ex.userData.subscriptions, "the retry should add the account's stream to the other account's")
	})
}

// failingSendConnection is a connection whose requests fail without a response, as a request that times out does
type failingSendConnection struct{ websocket.Connection }

func (failingSendConnection) SendMessageReturnResponse(context.Context, request.EndpointLimit, any, any) ([]byte, error) {
	return nil, websocket.ErrSignatureTimeout
}

// nullResponseConnection is a connection whose requests are answered with a JSON null
type nullResponseConnection struct{ websocket.Connection }

func (nullResponseConnection) SendMessageReturnResponse(context.Context, request.EndpointLimit, any, any) ([]byte, error) {
	return []byte("null"), nil
}

// answeredConnection is a connection whose requests answer answers
type answeredConnection struct {
	websocket.Connection
	answer func(ctx context.Context, epl request.EndpointLimit, signature, payload any) ([]byte, error)
}

func (c *answeredConnection) SendMessageReturnResponse(ctx context.Context, epl request.EndpointLimit, signature, payload any) ([]byte, error) {
	return c.answer(ctx, epl, signature, payload)
}

func TestSendUserDataStreamSubscription(t *testing.T) {
	t.Parallel()
	// A subscription request whose sender gave up, as one that timed out does, no longer holds a retry back, while a
	// late response to it is still recorded
	ex := newTestExchange(t)
	account := marginAccount // Not the configured one
	err := ex.sendUserDataStreamSubscription(t.Context(), failingSendConnection{}, &account, wsConnectionMessageRate, "userDataStream.subscribe.signature", websocketParams{}, nil)
	require.ErrorIs(t, err, websocket.ErrSignatureTimeout, "sendUserDataStreamSubscription must return the request's failure")
	assert.False(t, ex.userData.has(&account), "a request given up should not hold a retry back")
	ex.userData.mu.Lock()
	ids := slices.Collect(maps.Keys(ex.userData.pending))
	ex.userData.mu.Unlock()
	require.Len(t, ids, 1, "the request given up must stay pending for a late response")
	ex.userData.recordResponse(ids[0], fmt.Appendf(nil, `{"id":%q,"status":200,"result":{"subscriptionId":9}}`, ids[0]))
	assert.Equal(t, map[uint64]assetAccount{9: account}, ex.userData.subscriptions, "a late response should still record its subscription")
}

func TestUserDataStreamRetryStartsOnce(t *testing.T) {
	t.Parallel()
	// A second retry for the account and connection a retry is running for is not started, as both could pass the
	// subscription check before either recorded its request
	var signatures atomic.Int32
	ex := newRetriedUserDataTestExchange(t)
	useMockWebsocket(t, ex, ex.spotWebsocketAPIConnectionSetup(ex.Config), retriedUserDataMock(&signatures, 0, nil))
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	conn := ex.wsAPI.get()
	require.NotNil(t, conn, "the WebSocket API connection must be kept")
	// Each attempt waits on the spent subscription pool after its subscription check, so a second retry started beside
	// the first would pass the check before either recorded its request
	if err := ex.EnableRateLimiter(); err != nil {
		require.ErrorIs(t, err, request.ErrRateLimiterAlreadyEnabled, "EnableRateLimiter must only fail for a rate limiter already enabled")
	}
	spent := request.NewRateLimitWithWeight(time.Second, 1, 1)
	require.NoError(t, spent.RateLimit(t.Context()), "RateLimit must take the limiter's only token")
	ex.Requester.GetRateLimiterDefinitions()[userDataStreamSubscribeRate] = spent
	ex.retrySpotUserDataStream(t.Context(), conn, true)
	ex.retrySpotUserDataStream(t.Context(), conn, true)
	require.Eventually(t, func() bool { return len(userDataAssets(ex)) > 0 }, 30*time.Second, time.Millisecond, "the retry must subscribe the account")
	assert.Never(t, func() bool { return signatures.Load() > 1 }, 1500*time.Millisecond, time.Millisecond, "one retry should run for the account and connection")
	assert.Equal(t, map[uint64]asset.Item{1: asset.Spot}, userDataAssets(ex), "the account should be subscribed once")
}

func TestUserDataStreamRetryStopsOnShutdown(t *testing.T) {
	t.Parallel()
	// A retry waiting on its response when the websocket shuts down is cancelled, rather than holding the shutdown up
	// for the response limit
	var signatures atomic.Int32
	ex := newRetriedUserDataTestExchange(t)
	hold := make(chan struct{})
	close(hold)
	useMockWebsocket(t, ex, ex.spotWebsocketAPIConnectionSetup(ex.Config), retriedUserDataMock(&signatures, 1, hold))
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	require.Eventually(t, func() bool { return signatures.Load() == 2 }, 30*time.Second, time.Millisecond, "the failed subscription must be made again")
	shutdown := make(chan error, 1)
	go func() { shutdown <- ex.Websocket.Shutdown() }()
	// Half the response limit leaves room for a slow test run while failing a shutdown that waits out the response
	select {
	case err := <-shutdown:
		assert.NoError(t, err, "Shutdown should not error")
	case <-time.After(wsAPIResponseLimit(ex.Config) / 2):
		assert.Fail(t, "Shutdown should not wait for a retry's response")
	}
	assert.Empty(t, userDataAssets(ex), "a retry cancelled by the shutdown should record no subscription")
}

func TestEventStreamTerminatedResubscribes(t *testing.T) {
	t.Parallel()
	if !mockTests {
		t.Skip("the subscription IDs Binance assigns cannot be predicted")
	}
	ex := newWsAPITestExchange(t, true)
	// A stream that ended is subscribed again at once, rather than after a retry's wait
	ex.userDataRetry.delay = time.Hour
	conn, err := ex.Websocket.GetConnection(spotWebsocketAPI)
	require.NoError(t, err, "GetConnection must not error")
	ex.userData.expect("spot", configuredAccount(ex, asset.Spot))
	ex.userData.recordResponse("spot", []byte(`{"id":"spot","status":200,"result":{"subscriptionId":5}}`))
	frame := []byte(`{"subscriptionId":5,"event":{"e":"eventStreamTerminated","E":1728973001334}}`)
	require.NoError(t, ex.wsHandleSpotAPIData(t.Context(), conn, frame), "wsHandleSpotAPIData must not error ending the subscription")
	assert.Eventually(t, func() bool {
		return maps.Equal(map[uint64]asset.Item{1: asset.Spot}, userDataAssets(ex))
	}, 30*time.Second, 10*time.Millisecond, "the ended subscription should be replaced by a new one for the spot account")
}
