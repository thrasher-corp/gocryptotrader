package binance

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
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
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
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

// wsAPIMock answers each WebSocket API request with the fixture whose parameters equal the request's, after checking
// that a SIGNED request carries the placeholder API key, a timestamp and a valid signature over its other parameters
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
	params := maps.Clone(req.Params)
	if params == nil {
		params = map[string]any{}
	}
	signature, signed := params["signature"]
	if signed {
		delete(params, "signature")
		payload, err := wsParams(params).signaturePayload()
		require.NoError(tb, err, "signaturePayload must not error")
		mac := hmac.New(sha256.New, []byte("mock-api-secret"))
		mac.Write([]byte(payload))
		assert.Equalf(tb, hex.EncodeToString(mac.Sum(nil)), signature, "%s signature should cover every other parameter", req.Method)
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
// and Binance in live tests. Live tests of SIGNED methods skip before connecting without credentials, or without
// permission to manipulate orders when canManipulateOrders is passed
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
		useWebsocket(tb, ex, setup)
	}
	require.NoError(tb, ex.Websocket.Connect(tb.Context()), "Connect must not error")
	return ex
}

// userDataAssets returns the assets of the exchange's User Data Stream subscriptions by subscription ID
func userDataAssets(ex *Exchange) map[uint64]asset.Item {
	ex.userData.mu.Lock()
	defer ex.userData.mu.Unlock()
	return maps.Clone(ex.userData.subscriptions)
}

func TestSignWebsocketAPIParams(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	ex.SkipAuthCheck = true
	ex.SetCredentials(&accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
	params := wsParams{
		"symbol": "BTCUSDT", "side": "SELL", "type": "LIMIT", "timeInForce": "GTC", "quantity": "0.01000000",
		"price": "52000.00", "recvWindow": uint64(100), "symbols": []string{"BTCUSDT", "ETHUSDT"}, "omitZeroBalances": true,
	}
	require.NoError(t, ex.signWsAPIParams(t.Context(), params), "signWsAPIParams must not error")
	timestamp, ok := params["timestamp"].(int64)
	require.True(t, ok, "timestamp must be an integer")
	assert.Equal(t, "mock-api-key", params["apiKey"], "apiKey should be the API key")
	payload := "apiKey=mock-api-key&omitZeroBalances=true&price=52000.00&quantity=0.01000000&recvWindow=100&side=SELL" +
		`&symbol=BTCUSDT&symbols=["BTCUSDT","ETHUSDT"]&timeInForce=GTC&timestamp=` + strconv.FormatInt(timestamp, 10) + "&type=LIMIT"
	mac := hmac.New(sha256.New, []byte("mock-api-secret"))
	mac.Write([]byte(payload))
	assert.Equal(t, hex.EncodeToString(mac.Sum(nil)), params["signature"], "signature should sign the parameters sorted by name")

	// Signing the same parameters again, as a retry does, must not sign the earlier signature
	require.NoError(t, ex.signWsAPIParams(t.Context(), params), "signWsAPIParams must not error signing again")
	unsigned := maps.Clone(params)
	delete(unsigned, "signature")
	payload, err := unsigned.signaturePayload()
	require.NoError(t, err, "signaturePayload must not error")
	mac = hmac.New(sha256.New, []byte("mock-api-secret"))
	mac.Write([]byte(payload))
	assert.Equal(t, hex.EncodeToString(mac.Sum(nil)), params["signature"], "signing again should sign every parameter but the signature")

	ex.SkipAuthCheck = false
	ex.API.AuthenticatedSupport = true
	ex.SetCredentials(&accounts.Credentials{})
	assert.ErrorIs(t, ex.signWsAPIParams(t.Context(), wsParams{}), exchange.ErrCredentialsAreEmpty, "signWsAPIParams should error without credentials")

	payload, err = wsParams{"side": SideSell, "type": OrderTypeLimit}.signaturePayload()
	require.NoError(t, err, "signaturePayload must not error for named string types")
	assert.Equal(t, "side=SELL&type=LIMIT", payload, "signaturePayload should sign a named string type as its text")

	_, err = wsParams{"invalid": func() {}}.signaturePayload()
	assert.ErrorIs(t, err, errWebsocketAPIRequestFailed, "signaturePayload should reject a value JSON cannot encode")
}

func TestRateLimitAndSignWebsocketAPIParams(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	ex.SkipAuthCheck = true
	ex.SetCredentials(&accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
	params := wsParams{"symbol": "BTCUSDT"}
	require.NoError(t, ex.rateLimitAndSignWsAPIParams(t.Context(), spotOrderRate, params), "rateLimitAndSignWsAPIParams must not error")
	assert.NotEmpty(t, params["signature"], "rateLimitAndSignWsAPIParams should sign the parameters")

	params = wsParams{"symbol": "BTCUSDT"}
	err := ex.rateLimitAndSignWsAPIParams(t.Context(), request.Unset, params)
	assert.ErrorIs(t, err, common.ErrNilPointer, "rateLimitAndSignWsAPIParams should return the error of a limit without a limiter")
	assert.NotContains(t, params, "signature", "rateLimitAndSignWsAPIParams should not sign a request it cannot rate limit")

	ex.SkipAuthCheck = false
	ex.API.AuthenticatedSupport = true
	ex.SetCredentials(&accounts.Credentials{})
	err = ex.rateLimitAndSignWsAPIParams(t.Context(), spotOrderRate, wsParams{})
	assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "rateLimitAndSignWsAPIParams should return the signing error")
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
	assert.Greater(t, latest.Sub(earliest), recvWindow, "WebsocketPlaceNewOrder should sign each order after its wait, so the queued orders' timestamps should span the queue")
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
		a, ok := ex.userData.asset(7)
		return ok && a == asset.Spot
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
	err = ex.sendUserDataStreamSubscription(ctx, conn, asset.Spot, wsConnectionMessageRate, "userDataStream.subscribe.signature", wsParams{}, nil)
	require.ErrorIs(t, err, context.Canceled, "sendUserDataStreamSubscription must return the cancellation")
	assert.Zero(t, pending(), "a subscription request cancelled before it was sent should not be pending")

	// The connection reconnects without authenticating, so only the new connection can end the last one's state
	ex.userData.expect("answered", asset.Spot)
	ex.userData.recordResponse("answered", []byte(`{"id":"answered","status":200,"result":{"subscriptionId":3}}`))
	ex.userData.expect("unanswered", asset.Spot)
	require.NoError(t, ex.Websocket.Shutdown(), "Shutdown must not error")
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	assert.Zero(t, pending(), "a new connection should end the last one's subscription requests")
	assert.Empty(t, userDataAssets(ex), "a new connection should end the last one's subscriptions")
}

func TestWebsocketParamsSetters(t *testing.T) {
	t.Parallel()
	params := wsParams{}
	params.setString("string", "")
	params.setUint("uint", 0)
	params.setFloat("float", 0)
	params.setTime("time", time.Time{})
	params.setBool("bool", false)
	assert.Empty(t, params, "unset values should not be sent")

	params.setString("string", "GTC")
	params.setUint("uint", 12569099453)
	params.setFloat("float", 0.00000001)
	params.setTime("time", time.UnixMilli(1744103854944))
	params.setBool("bool", true)
	exp := wsParams{"string": "GTC", "uint": uint64(12569099453), "float": "0.00000001", "time": int64(1744103854944), "bool": true}
	assert.Equal(t, exp, params, "set values should be sent as the documented JSON types, decimals without exponents")
}

func TestUserDataStreams(t *testing.T) {
	t.Parallel()
	var u userDataStreams
	u.recordResponse("unknown", []byte(`{"id":"unknown","status":200,"result":{"subscriptionId":3}}`))
	_, ok := u.asset(3)
	assert.False(t, ok, "a response to a request that is not a subscription should not record one")

	u.expect("spot", asset.Spot)
	u.expect("margin", asset.Margin)
	u.expect("rejected", asset.Spot)
	u.recordResponse("spot", []byte(`{"id":"spot","status":200,"result":{"subscriptionId":0}}`))
	u.recordResponse("margin", []byte(`{"id":"margin","status":200,"result":{"subscriptionId":1,"expirationTime":1749094553955907}}`))
	u.recordResponse("rejected", []byte(`{"id":"rejected","status":400,"error":{"code":-2015,"msg":"Invalid API-key, IP, or permissions for action."}}`))
	assert.Equal(t, map[uint64]asset.Item{0: asset.Spot, 1: asset.Margin}, u.subscriptions, "successful responses should record their subscriptions")
	assert.Empty(t, u.pending, "responses should end their requests' pending state")

	a, ok := u.asset(0)
	assert.True(t, ok, "subscription 0 should be known")
	assert.Equal(t, asset.Spot, a, "subscription 0 should deliver the spot account's events")
	u.remove(0)
	_, ok = u.asset(0)
	assert.False(t, ok, "remove should forget the subscription")
	u.expect("unanswered", asset.Spot)
	u.reset()
	_, ok = u.asset(1)
	assert.False(t, ok, "reset should forget every subscription")
	assert.Empty(t, u.pending, "reset should end requests still waiting for their responses")
}

func TestSendWebsocketAPIRequest(t *testing.T) {
	t.Parallel()
	t.Run("fails a null response", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		err := ex.sendWsAPIRequest(t.Context(), nullResponseConnection{}, spotDefaultRate, &WebsocketAPIRequest{ID: "1", Method: "session.status"}, nil)
		assert.ErrorIs(t, err, errWebsocketAPIRequestFailed, "sendWsAPIRequest should fail a null response")
		assert.ErrorIs(t, err, common.ErrNoResponse, "sendWsAPIRequest should report a null response as no response")
	})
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
	arg.CancelOrderID = 125690984230
	_, err = e.WebsocketCancelAndReplaceTradeOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "WebsocketCancelAndReplaceTradeOrder must require a side")
	arg.Side = "SELL"
	_, err = e.WebsocketCancelAndReplaceTradeOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrTypeIsInvalid, "WebsocketCancelAndReplaceTradeOrder must require an order type")
	arg.Type = "STOP_LOSS_LIMIT"
	_, err = e.WebsocketCancelAndReplaceTradeOrder(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "WebsocketCancelAndReplaceTradeOrder must reject an empty pair")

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
	arg.StopPrice = 23410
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
	_, err := e.WebsocketPlaceOneCancelsTheOtherOrderList(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketPlaceOneCancelsTheOtherOrderList must reject a nil request")
	arg := &OneCancelsTheOtherOrderListRequest{}
	_, err = e.WebsocketPlaceOneCancelsTheOtherOrderList(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "WebsocketPlaceOneCancelsTheOtherOrderList must reject a request without a side")
	arg.Side = "SELL"
	_, err = e.WebsocketPlaceOneCancelsTheOtherOrderList(t.Context(), arg)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "WebsocketPlaceOneCancelsTheOtherOrderList must reject a request without a quantity")
	arg.Quantity = 0.0065
	_, err = e.WebsocketPlaceOneCancelsTheOtherOrderList(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrTypeIsInvalid, "WebsocketPlaceOneCancelsTheOtherOrderList must reject a request without an above order type")
	arg.Above.Type = "TAKE_PROFIT_LIMIT"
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
				params := wsParams{}
				setWsOneCancelsTheOtherLegParams(params, leg, &OneCancelsTheOtherOrderListLeg{Type: "LIMIT_MAKER", IcebergQuantity: tc.iceberg, TimeInForce: TimeInForceGoodTillCancel})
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
	tb.Cleanup(func() {
		if ex.Websocket.IsEnabled() {
			assert.NoError(tb, ex.Websocket.Disable(), "Disable should not error")
		}
		// Shutdown waits for the websocket's lock, which a connect that never returns keeps, so it is bounded for such a
		// regression to fail the test rather than hold it until go test's timeout
		if err := shutdownWithin(ex); err != nil {
			assert.ErrorIs(tb, err, websocket.ErrNotConnected, "Shutdown should return, and only fail once the monitor has shut the websocket down")
		}
	})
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
	_, _, err := ex.acquireWsAPIConnection()
	assert.ErrorIs(t, err, websocket.ErrNotConnected, "acquireWsAPIConnection should not return a closed connection")
	assert.False(t, ex.canUseWebsocketAPIForOrders(), "orders should not use a closed WebSocket API connection")
	// A request refused for a closed connection is not left counted, which a server shutdown would wait out
	ex.Config.WebsocketResponseMaxLimit = time.Hour
	ex.wsAPI.set(conn, wsAPIResponseLimit(ex.Config))
	_, _, err = ex.acquireWsAPIConnection()
	require.ErrorIs(t, err, websocket.ErrNotConnected, "acquireWsAPIConnection must not return a closed connection")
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
	ex.userData.expect("spot", asset.Spot)
	ex.userData.expect("margin", asset.Margin)
	ex.userData.recordResponse("spot", []byte(`{"id":"spot","status":200,"result":{"subscriptionId":0}}`))
	ex.userData.recordResponse("margin", []byte(`{"id":"margin","status":200,"result":{"subscriptionId":1,"expirationTime":1749094553955907}}`))
	for _, line := range fixtureLines(t, "testdata/wsSpotUserData.jsonl") {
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
			Type:                 order.StopLimit,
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

	t.Run("reports frames it cannot handle", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		ex.SkipAuthCheck = true
		ex.SetCredentials(&accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
		ex.userData.expect("spot", asset.Spot)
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
			{"undecodable execution report", `{"subscriptionId":0,"event":{"e":"executionReport","i":"invalid"}}`},
			{"undecodable list status", `{"subscriptionId":0,"event":{"e":"listStatus","O":"invalid"}}`},
			{"undecodable external lock update", `{"subscriptionId":0,"event":{"e":"externalLockUpdate","d":true}}`},
			{"undecodable stream termination", `{"subscriptionId":0,"event":{"e":"eventStreamTerminated","E":"invalid"}}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				assert.Errorf(t, ex.wsHandleSpotAPIData(t.Context(), nil, []byte(tc.frame)), "wsHandleSpotAPIData should error for %s", tc.frame)
			})
		}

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
			})
		}

		// A list status is relayed as it arrives even when its symbol is unknown, and an unknown list order status is
		// reported to the order manager instead of the order list
		err := ex.wsHandleSpotAPIData(t.Context(), nil, []byte(`{"subscriptionId":0,"event":{"e":"listStatus","s":"BTCXYZ","g":3,"c":"OCO","L":"EXECUTING"}}`))
		assert.ErrorIs(t, err, currency.ErrPairNotFound, "wsHandleSpotAPIData should report a list status of an unknown symbol")
		assert.Equal(t, []any{&WebsocketListStatus{EventType: "listStatus", Symbol: "BTCXYZ", OrderListID: 3, ContingencyType: "OCO", ListOrderStatus: "EXECUTING"}}, relayedPayloads(ex), "the list status of an unknown symbol should be relayed")
		require.NoError(t, ex.wsHandleSpotAPIData(t.Context(), nil, []byte(`{"subscriptionId":0,"event":{"e":"listStatus","s":"BTCUSDT","g":3,"c":"OCO","L":"UNKNOWN"}}`)), "wsHandleSpotAPIData must relay an unclassifiable list status")
		relayed := relayedPayloads(ex)
		require.Len(t, relayed, 2, "relay must hold the list status and its classification error")
		assert.Equal(t, &WebsocketListStatus{EventType: "listStatus", Symbol: "BTCUSDT", OrderListID: 3, ContingencyType: "OCO", ListOrderStatus: "UNKNOWN"}, relayed[0], "the unclassifiable list status should be relayed")
		got, ok := relayed[1].(order.ClassificationError)
		require.True(t, ok, "relay must hold a classification error")
		assert.Equal(t, "list-3", got.OrderID, "the classification error should name the order list")
		assert.ErrorIs(t, got.Err, errUnknownOrderStatus, "the classification error should explain the list order status")
	})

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
				ex.userData.expect("spot", asset.Spot)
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

func TestSpotBalancesOrderedByAccountUpdateTime(t *testing.T) {
	t.Parallel()
	// Spot events and REST snapshots both show the account update time their balances follow, so whichever is stored
	// last, each currency keeps the later one's balance. A snapshot of an event's millisecond keeps the event's balance
	// when the event arrives while the snapshot is requested, or a later snapshot is stored; otherwise the snapshot holds
	// the event's balance or a later one of that millisecond, which the stream misses while it is down
	type step struct {
		// poll polls a snapshot taken at account update time updateTime, where Binance gives one, and otherwise an
		// event reports balances at updateTime
		poll       bool
		updateTime int64
		balances   string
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
			var updateTime atomic.Int64
			ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v3/account" {
					http.NotFound(w, r)
					return
				}
				if t := updateTime.Load(); t != 0 {
					_, _ = fmt.Fprintf(w, `{"updateTime":%d,%s}`, t, snapshot)
					return
				}
				_, _ = fmt.Fprintf(w, `{%s}`, snapshot)
			})
			for _, s := range tc.steps {
				if s.poll {
					updateTime.Store(s.updateTime)
					_, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
					require.NoError(t, err, "UpdateAccountBalances must not error")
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
		for _, tc := range []struct {
			name     string
			balances string
			exp      map[currency.Code]accounts.Balance
		}{
			{"reported", `{"a":"BTC","f":"0.5","l":"0.5"}`, map[currency.Code]accounts.Balance{currency.BTC: btc(0.5, 0.5), currency.USDT: usdt}},
			{"left out", `{"a":"ETH","f":"3","l":"0"}`, map[currency.Code]accounts.Balance{currency.BTC: btc(1, 0), currency.USDT: usdt, currency.ETH: {Currency: currency.ETH, Total: 3, Free: 3}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, requested, release := heldPollExchange(t, func(int32) string {
					return fmt.Sprintf(`{"updateTime":%d,%s}`, base+2000, snapshot)
				})
				polled := pollHeld(t, ex, requested)
				event := fmt.Appendf(nil, `{"e":"outboundAccountPosition","E":%d,"u":%d,"B":[%s]}`, base+2001, base+2000, tc.balances)
				require.NoError(t, ex.processAccountPosition(t.Context(), asset.Spot, event), "processAccountPosition must not error")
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

	t.Run("event store holds the balance store lock", func(t *testing.T) {
		t.Parallel()
		ex := newTradingTestExchange(t, http.NotFound)
		var stores atomic.Int32
		ex.Accounts.Exchange = &storeWatchingExchange{Exchange: ex, beforeStore: func() {
			stores.Add(1)
			if ex.balanceRefresh.storeMu.TryLock() {
				ex.balanceRefresh.storeMu.Unlock()
				assert.Fail(t, "a balance should be stored under the balance store lock")
			}
		}}
		require.NoError(t, ex.processAccountPosition(t.Context(), asset.Spot, olderEvent), "processAccountPosition must not error")
		assert.Positive(t, stores.Load(), "the balances should be stored")
	})
}

func TestKeepStreamedSpotBalances(t *testing.T) {
	t.Parallel()
	eventTime := time.UnixMilli(1791285060000)
	event := fmt.Appendf(nil, `{"e":"outboundAccountPosition","E":%d,"u":%d,"B":[{"a":"BTC","f":"0.5","l":"0.5"}]}`, eventTime.UnixMilli()+1, eventTime.UnixMilli())
	otherEvent := fmt.Appendf(nil, `{"e":"outboundAccountPosition","E":%d,"u":%d,"B":[{"a":"ETH","f":"3","l":"0"}]}`, eventTime.UnixMilli()+1, eventTime.UnixMilli())
	rest := accounts.Balance{Total: 2, Free: 2}
	for _, tc := range []struct {
		name string
		// asOf is the snapshot's account update time, and reported has the snapshot report the event's currency
		asOf     time.Time
		reported bool
		// sinceRequest records the event after the poll has counted the events recorded before its request, otherEvent
		// and otherEventBefore record another currency's event after the count or after the event and before the count,
		// snapshotTime records a stored snapshot of that account update time, before the event where it is the event's own
		// time or earlier and after it otherwise, and unstored records the event without its balance, as a failed store
		// leaves it
		sinceRequest, otherEvent, otherEventBefore, unstored bool
		snapshotTime                                         time.Time
		kept                                                 bool
	}{
		{name: "reported before the event", asOf: eventTime.Add(-time.Millisecond), reported: true, kept: true},
		{name: "reported after the event", asOf: eventTime.Add(time.Millisecond), reported: true},
		{name: "reported at the event's time, recorded since the request", asOf: eventTime, reported: true, sinceRequest: true, kept: true},
		{name: "reported at the event's time, recorded before the request", asOf: eventTime, reported: true},
		{name: "reported at the event's time, recorded before the request with another event since", asOf: eventTime, reported: true, otherEvent: true},
		{name: "reported at the event's time, recorded before the request with another event after it", asOf: eventTime, reported: true, otherEventBefore: true},
		{name: "reported at the event's time, recorded before a later snapshot", asOf: eventTime, reported: true, snapshotTime: eventTime.Add(time.Millisecond), kept: true},
		{name: "reported at the event's time, recorded after a snapshot of that time", asOf: eventTime, reported: true, snapshotTime: eventTime},
		{name: "reported before an event whose balance was not stored", asOf: eventTime.Add(-time.Millisecond), reported: true, unstored: true},
		{name: "reported at the time of an event recorded since the request whose balance was not stored", asOf: eventTime, reported: true, sinceRequest: true, unstored: true},
		{name: "reported before an event whose balance was not stored, after an earlier snapshot", asOf: eventTime.Add(-time.Millisecond), reported: true, snapshotTime: eventTime.Add(-time.Millisecond), unstored: true},
		{name: "reported at the time of an event recorded since the request whose balance was not stored, after a snapshot of that time", asOf: eventTime, reported: true, sinceRequest: true, snapshotTime: eventTime, unstored: true},
		{name: "left out before the event", asOf: eventTime.Add(-time.Millisecond), kept: true},
		{name: "left out after the event", asOf: eventTime.Add(time.Millisecond)},
		{name: "left out at the event's time, recorded since the request", asOf: eventTime, sinceRequest: true, kept: true},
		{name: "left out at the event's time, recorded before the request", asOf: eventTime},
		{name: "left out at the event's time, recorded before a later snapshot", asOf: eventTime, snapshotTime: eventTime.Add(time.Millisecond), kept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTradingTestExchange(t, func(_ http.ResponseWriter, _ *http.Request) {
				assert.Fail(t, "no REST request should be made")
			})
			if !tc.snapshotTime.IsZero() && !tc.snapshotTime.After(eventTime) {
				ex.recordBalanceSnapshot(t.Context(), asset.Spot, tc.snapshotTime, nil)
			}
			eventsBefore := ex.balanceEventsRecorded()
			var streamed accounts.Balance
			if tc.unstored {
				ex.recordBalanceEvent(asset.Spot, eventTime, currency.BTC)
			} else {
				require.NoError(t, ex.processAccountPosition(t.Context(), asset.Spot, event), "processAccountPosition must not error")
				streamed = storedBalance(t, ex, asset.Spot, currency.BTC)
			}
			if tc.otherEventBefore {
				require.NoError(t, ex.processAccountPosition(t.Context(), asset.Spot, otherEvent), "processAccountPosition must not error for the other event")
			}
			if !tc.sinceRequest {
				eventsBefore = ex.balanceEventsRecorded()
			}
			if tc.otherEvent {
				require.NoError(t, ex.processAccountPosition(t.Context(), asset.Spot, otherEvent), "processAccountPosition must not error for the other event")
			}
			if tc.snapshotTime.After(eventTime) {
				ex.recordBalanceSnapshot(t.Context(), asset.Spot, tc.snapshotTime, nil)
			}
			subAccount := accounts.NewSubAccount(asset.Spot, "")
			subAccount.Balances.Set(currency.USDT, rest)
			snapshotUSDT := subAccount.Balances[currency.USDT]
			if tc.reported {
				subAccount.Balances.Set(currency.BTC, rest)
			}
			snapshotBTC := subAccount.Balances[currency.BTC]
			var ordered bool
			require.NoError(t, ex.withBalanceStore(func() error {
				ordered = ex.keepStreamedSpotBalances(t.Context(), subAccount, tc.asOf, eventsBefore)
				return nil
			}), "withBalanceStore must not error")
			assert.True(t, ordered, "a snapshot of the configured account with an update time should be ordered")
			got, ok := subAccount.Balances[currency.BTC]
			switch {
			case tc.unstored:
				assert.Equal(t, snapshotBTC, got, "the snapshot's balance should stand for an event whose balance was not stored")
			case tc.kept:
				require.True(t, ok, "the snapshot must hold the event's currency")
				assert.Equal(t, streamed, got, "the event's balance should stand")
			case tc.reported:
				assert.Equal(t, snapshotBTC, got, "the balance the snapshot reports should stand")
			default:
				assert.False(t, ok, "the currency the snapshot leaves out should stay out")
			}
			if tc.snapshotTime.After(tc.asOf) {
				assert.NotContains(t, subAccount.Balances, currency.USDT, "a snapshot older than the one stored should not restore a currency the store lacks")
			} else {
				assert.Equal(t, snapshotUSDT, subAccount.Balances[currency.USDT], "a currency no event reported should keep the snapshot's balance")
			}
		})
	}

	for _, tc := range []struct {
		name string
		// asOf is the snapshot's account update time, and other polls with another account's credentials
		asOf  time.Time
		other bool
	}{
		{name: "snapshot without an account update time"},
		{name: "another account's snapshot", asOf: eventTime, other: true},
	} {
		t.Run("leaves "+tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTradingTestExchange(t, func(_ http.ResponseWriter, _ *http.Request) {
				assert.Fail(t, "no REST request should be made")
			})
			require.NoError(t, ex.processAccountPosition(t.Context(), asset.Spot, event), "processAccountPosition must not error")
			ctx := t.Context()
			if tc.other {
				ctx = accounts.DeployCredentialsToContext(ctx, &accounts.Credentials{Key: "other-key", Secret: "other-secret"})
			}
			subAccount := accounts.NewSubAccount(asset.Spot, "")
			subAccount.Balances.Set(currency.BTC, rest)
			snapshotBTC := subAccount.Balances[currency.BTC]
			var ordered bool
			require.NoError(t, ex.withBalanceStore(func() error {
				ordered = ex.keepStreamedSpotBalances(ctx, subAccount, tc.asOf, 0)
				return nil
			}), "withBalanceStore must not error")
			assert.False(t, ordered, "the snapshot should not be ordered against the stream")
			assert.Equal(t, snapshotBTC, subAccount.Balances[currency.BTC], "the snapshot should keep its balance")
		})
	}

	t.Run("snapshot older than the one stored", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			asOf time.Time
			// storedID is the sub-account the stored balances belong to, and earlierAccount records the stored snapshot's
			// time for the account configured before the one whose balances are stored
			storedID       string
			earlierAccount bool
			kept           bool
		}{
			{name: "before the stored snapshot", asOf: eventTime.Add(-time.Millisecond), kept: true},
			{name: "of the stored snapshot's time", asOf: eventTime},
			{name: "before another sub-account's stored snapshot", asOf: eventTime.Add(-time.Millisecond), storedID: "other"},
			{name: "before an earlier configured account's snapshot", asOf: eventTime.Add(-time.Millisecond), earlierAccount: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newTradingTestExchange(t, func(_ http.ResponseWriter, _ *http.Request) {
					assert.Fail(t, "no REST request should be made")
				})
				if tc.earlierAccount {
					ex.recordBalanceSnapshot(t.Context(), asset.Spot, eventTime, nil)
					ex.SetCredentials(&accounts.Credentials{Key: "new-key", Secret: "new-secret"})
				}
				stored := accounts.NewSubAccount(asset.Spot, tc.storedID)
				stored.Balances.Set(currency.USDT, accounts.Balance{Total: 3, Free: 3})
				stored.Balances.Set(currency.ETH, accounts.Balance{Total: 1, Free: 1})
				require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{stored}, true), "Save must not error")
				if !tc.earlierAccount {
					ex.recordBalanceSnapshot(t.Context(), asset.Spot, eventTime, nil)
				}
				creds, err := ex.GetCredentials(t.Context())
				require.NoError(t, err, "GetCredentials must not error")
				storedBalances, err := ex.Accounts.CurrencyBalances(creds, asset.Spot)
				require.NoError(t, err, "CurrencyBalances must not error")
				subAccount := accounts.NewSubAccount(asset.Spot, "")
				subAccount.Balances.Set(currency.USDT, rest)
				subAccount.Balances.Set(currency.BTC, rest)
				snapshot := maps.Clone(subAccount.Balances)
				var ordered bool
				require.NoError(t, ex.withBalanceStore(func() error {
					ordered = ex.keepStreamedSpotBalances(t.Context(), subAccount, tc.asOf, ex.balanceEventsRecorded())
					return nil
				}), "withBalanceStore must not error")
				assert.True(t, ordered, "a snapshot of the configured account with an update time should be ordered")
				if tc.kept {
					assert.Equal(t, storedBalances, subAccount.Balances, "a snapshot older than the one stored should keep every stored balance")
				} else {
					assert.Equal(t, snapshot, subAccount.Balances, "the snapshot should keep its own balances unless its own sub-account stored a later one")
				}
			})
		}
	})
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
		payloads := relayedPayloads(ex)
		require.Len(t, payloads, 1, "processExecutionReport must relay the filled order")
		d, ok := payloads[0].(*order.Detail)
		require.True(t, ok, "the payload must be an order detail")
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
					Price: 85000, Amount: 0.1, RemainingAmount: 0.1, Type: order.StopLimit, Side: order.Buy, Status: order.New, TimeInForce: order.GoodTillCancel,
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
					Type: order.StopLimit, Side: order.Buy, Status: order.Filled, TimeInForce: order.GoodTillCancel,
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
					Type: order.StopMarket, Side: order.Buy, Status: order.Filled, TimeInForce: order.GoodTillCancel,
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
					payloads := relayedPayloads(ex)
					require.Len(t, payloads, 1, "processExecutionReport must relay the order")
					d, ok := payloads[0].(*order.Detail)
					require.True(t, ok, "the payload must be an order detail")
					got := d.Copy()
					exp := tc.exp.Copy()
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
					for i := range exp.Trades {
						exp.Trades[i].Exchange = ex.Name
						exp.Trades[i].Type = exp.Type
						exp.Trades[i].Side = exp.Side
						exp.Trades[i].Timestamp = exp.LastUpdated
					}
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
				rejection: "STOP_PRICE_WOULD_TRIGGER_IMMEDIATELY", typ: order.StopMarket, tif: order.GoodTillCancel, stop: true, can: waits | accepts | amends | replaces,
			},
			{
				name: "trailing STOP_LOSS", wire: "STOP_LOSS", timeInForce: "GTC", selfTradePrevention: "EXPIRE_TAKER", extra: trailing, ownExpiry: "INSUFFICIENT_LIQUIDITY",
				typ: order.StopMarket, tif: order.GoodTillCancel, stop: true, can: takes | waits | triggers | expires | expiresAfterFill | preventsAsTaker | amends | limitsNotional,
			},
			{
				name: "trailing STOP_LOSS_LIMIT before it tracks", wire: "STOP_LOSS_LIMIT", timeInForce: "GTC", selfTradePrevention: "EXPIRE_BOTH", extra: trailingDelta,
				rejection: "STOP_PRICE_WOULD_TRIGGER_IMMEDIATELY", typ: order.StopLimit, tif: order.GoodTillCancel, limit: true, stop: true, can: waits | accepts | amends | replaces,
			},
			{
				name: "trailing STOP_LOSS_LIMIT", wire: "STOP_LOSS_LIMIT", timeInForce: "GTC", selfTradePrevention: "EXPIRE_BOTH", extra: trailing, typ: order.StopLimit,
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
				ownExpiry: "UNFILLED_IOC_QUANTITY_EXPIRED", typ: order.StopLimit, tif: order.ImmediateOrCancel, limit: true, stop: true,
				can: takes | waits | triggers | expires | expiresAfterFill | preventsAsTaker | amends | limitsNotional | limited,
			},
			{
				name: "trailing TAKE_PROFIT_LIMIT FOK", wire: "TAKE_PROFIT_LIMIT", timeInForce: "FOK", selfTradePrevention: "EXPIRE_BOTH", extra: trailing,
				ownExpiry: "UNFILLED_FOK_ORDER_EXPIRED", typ: order.TakeProfitLimit, tif: order.FillOrKill, limit: true, stop: true,
				can: takes | waits | triggers | expires | preventsAsTaker | amends | limitsNotional | limited,
			},
			{
				name: "trailing STOP_LOSS_LIMIT without a stop price before it tracks", wire: "STOP_LOSS_LIMIT", timeInForce: "GTC", selfTradePrevention: "EXPIRE_MAKER",
				extra: untracked, typ: order.StopLimit, tif: order.GoodTillCancel, limit: true, can: waits | accepts | amends | replaces,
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
				typ: order.StopLimit, tif: order.GoodTillCancel, limit: true, stop: true,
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
							payloads := relayedPayloads(ex)
							require.Len(t, payloads, 1, "processExecutionReport must relay the order")
							d, ok := payloads[0].(*order.Detail)
							require.True(t, ok, "the payload must be an order detail")
							exp.Amount = 0.4
							exp.Type = k.typ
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
							for i := range exp.Trades {
								exp.Trades[i].Exchange = ex.Name
								exp.Trades[i].Type = exp.Type
								exp.Trades[i].Side = exp.Side
								exp.Trades[i].Timestamp = exp.LastUpdated
							}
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
					ex.userData.expect(a.String(), a)
					ex.userData.recordResponse(a.String(), []byte(`{"id":"`+a.String()+`","status":200,"result":{"subscriptionId":0}}`))
					tracked := &order.Detail{Exchange: ex.Name, OrderID: "list-1930", ClientOrderID: "gct-oco", Type: order.OCO, Status: order.Active, AssetType: a, Pair: pair}
					for _, frame := range tc.frames {
						require.NoErrorf(t, ex.wsHandleSpotAPIData(t.Context(), nil, []byte(frame)), "wsHandleSpotAPIData must not error for a %s event", a)
					}
					var listStatuses, updates int
					for _, payload := range relayedPayloads(ex) {
						switch p := payload.(type) {
						case *WebsocketListStatus:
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
}

// keptConnection stands in for a WebSocket API connection whose identity alone matters
type keptConnection struct{ websocket.Connection }

func TestWebsocketAPIConnectionRetire(t *testing.T) {
	t.Parallel()
	var w wsAPIConnection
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

// newServerShutdownTestExchange returns an exchange with authenticated websocket use, its spot streams served by a mock
// and its WebSocket API by one that signals each request on received and answers it with a filled order only once
// answer is called
func newServerShutdownTestExchange(t *testing.T) (ex *Exchange, received <-chan struct{}, answer func()) {
	t.Helper()
	ex = newTestExchange(t)
	ex.API.AuthenticatedSupport = true
	ex.API.AuthenticatedWebsocketSupport = true
	ex.SetCredentials(&accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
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
	ex.API.AuthenticatedSupport = true
	ex.API.AuthenticatedWebsocketSupport = true
	ex.SetCredentials(&accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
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
	ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Failf(t, "no REST request should be sent", "%s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	})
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
	// A retry sends no subscription request while the account is subscribed or a request for its subscription awaits
	// its response, once the connection is retired or no longer kept for requests, or while spot is disabled or the
	// credentials are unusable
	for _, tc := range []struct {
		name string
		seed func(*testing.T, *Exchange)
	}{
		{"subscribed", func(_ *testing.T, ex *Exchange) {
			ex.userData.expect("seeded", asset.Spot)
			ex.userData.recordResponse("seeded", []byte(`{"id":"seeded","status":200,"result":{"subscriptionId":7}}`))
		}},
		{"subscription request awaiting its response", func(_ *testing.T, ex *Exchange) { ex.userData.expect("seeded", asset.Spot) }},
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
			assert.Never(t, func() bool { return signatures.Load() > 0 }, 200*time.Millisecond, time.Millisecond, "the retry should send no subscription request")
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

func TestSendUserDataStreamSubscription(t *testing.T) {
	t.Parallel()
	// A subscription request whose sender gave up, as one that timed out does, no longer holds a retry back, while a
	// late response to it is still recorded
	ex := newTestExchange(t)
	err := ex.sendUserDataStreamSubscription(t.Context(), failingSendConnection{}, asset.Spot, wsConnectionMessageRate, "userDataStream.subscribe.signature", wsParams{}, nil)
	require.ErrorIs(t, err, websocket.ErrSignatureTimeout, "sendUserDataStreamSubscription must return the request's failure")
	assert.False(t, ex.userData.has(asset.Spot), "a request given up should not hold a retry back")
	ex.userData.mu.Lock()
	ids := slices.Collect(maps.Keys(ex.userData.pending))
	ex.userData.mu.Unlock()
	require.Len(t, ids, 1, "the request given up must stay pending for a late response")
	ex.userData.recordResponse(ids[0], fmt.Appendf(nil, `{"id":%q,"status":200,"result":{"subscriptionId":9}}`, ids[0]))
	assert.Equal(t, map[uint64]asset.Item{9: asset.Spot}, userDataAssets(ex), "a late response should still record its subscription")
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
	ex.userData.expect("spot", asset.Spot)
	ex.userData.recordResponse("spot", []byte(`{"id":"spot","status":200,"result":{"subscriptionId":5}}`))
	frame := []byte(`{"subscriptionId":5,"event":{"e":"eventStreamTerminated","E":1728973001334}}`)
	require.NoError(t, ex.wsHandleSpotAPIData(t.Context(), conn, frame), "wsHandleSpotAPIData must not error ending the subscription")
	assert.Eventually(t, func() bool {
		return maps.Equal(map[uint64]asset.Item{1: asset.Spot}, userDataAssets(ex))
	}, 30*time.Second, 10*time.Millisecond, "the ended subscription should be replaced by a new one for the spot account")
}
