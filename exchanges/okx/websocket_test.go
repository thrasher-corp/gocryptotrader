package okx

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/buger/jsonparser"
	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/config"
	migration "github.com/thrasher-corp/gocryptotrader/config/versions/v25"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/stream"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/configversion"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
	"github.com/thrasher-corp/gocryptotrader/types"
	"golang.org/x/time/rate"
)

// websocketTestFrame holds a request a mock connection received
type websocketTestFrame struct {
	path      string // The path the connection dialled
	loggedIn  bool   // Whether the connection had logged in when the request arrived
	operation string
	arguments json.RawMessage
}

// omittedData is the data a websocketTestServer reply leaves out of its operation reply
type omittedData struct{}

// websocketTestServer serves mock OKX websocket connections: it answers
// logins with loginCode, leaves a subscription argument unanswered when
// unanswered says so, acknowledges each other one, or rejects it with the
// error code reject returns, and sends the pushes push returns for each
// subscription, and answers order operations with reply
type websocketTestServer struct {
	loginCode  string
	unanswered func(path, operation string, argument json.RawMessage) bool
	reject     func(path, operation string, argument json.RawMessage) (code string)
	reply      func(path, operation string, arguments json.RawMessage) (code string, data any)
	push       func(path string, argument json.RawMessage) []string

	mu     sync.Mutex
	dials  []string
	frames []websocketTestFrame
}

func (s *websocketTestServer) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	path := r.URL.Path
	s.mu.Lock()
	s.dials = append(s.dials, path)
	s.mu.Unlock()
	var loggedIn bool
	mockws.WsMockUpgrader(t, w, r, func(_ testing.TB, msg []byte, c *gws.Conn) error {
		if string(msg) == "ping" {
			return c.WriteMessage(gws.TextMessage, pongMsg)
		}
		var req struct {
			ID        string          `json:"id"`
			Operation string          `json:"op"`
			Arguments json.RawMessage `json:"args"`
		}
		if err := json.Unmarshal(msg, &req); err != nil {
			return err
		}
		s.mu.Lock()
		s.frames = append(s.frames, websocketTestFrame{path: path, loggedIn: loggedIn, operation: req.Operation, arguments: req.Arguments})
		s.mu.Unlock()
		switch req.Operation {
		case operationLogin:
			code := cmp.Or(s.loginCode, "0")
			event := "error"
			if code == "0" {
				event, loggedIn = operationLogin, true
			}
			return c.WriteMessage(gws.TextMessage, []byte(`{"event":"`+event+`","code":"`+code+`","msg":"","connId":"a4d3ae55"}`))
		case operationSubscribe, operationUnsubscribe:
			var args []json.RawMessage
			if err := json.Unmarshal(req.Arguments, &args); err != nil {
				return err
			}
			for _, arg := range args {
				if s.unanswered != nil && s.unanswered(path, req.Operation, arg) {
					continue
				}
				if s.reject != nil {
					if code := s.reject(path, req.Operation, arg); code != "" {
						if err := c.WriteMessage(gws.TextMessage, []byte(`{"event":"error","msg":"Subscribe failed, wrong URL or channel doesn't exist.","code":"`+code+`","connId":"a4d3ae55","id":"`+req.ID+`"}`)); err != nil {
							return err
						}
						continue
					}
				}
				if err := c.WriteMessage(gws.TextMessage, []byte(`{"id":"`+req.ID+`","event":"`+req.Operation+`","arg":`+string(arg)+`,"connId":"a4d3ae55"}`)); err != nil {
					return err
				}
				if s.push == nil || req.Operation != operationSubscribe {
					continue
				}
				for _, p := range s.push(path, arg) {
					if err := c.WriteMessage(gws.TextMessage, []byte(p)); err != nil {
						return err
					}
				}
			}
			return nil
		}
		code, data := "0", any([]any{})
		if s.reply != nil {
			code, data = s.reply(path, req.Operation, req.Arguments)
		}
		body := map[string]any{"id": req.ID, "op": req.Operation, "code": code, "msg": "", "data": data, "inTime": "1795406820638123", "outTime": "1795406820639456"}
		if _, omitted := data.(omittedData); omitted {
			delete(body, "data")
		}
		reply, err := json.Marshal(body)
		if err != nil {
			return err
		}
		return c.WriteMessage(gws.TextMessage, reply)
	})
}

// recorded returns the paths dialled and the requests received so far
func (s *websocketTestServer) recorded() (dials []string, frames []websocketTestFrame) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.dials), slices.Clone(s.frames)
}

// requests returns the requests received for an operation
func (s *websocketTestServer) requests(operation string) []websocketTestFrame {
	_, frames := s.recorded()
	return slices.DeleteFunc(frames, func(f websocketTestFrame) bool { return f.operation != operation })
}

// dialWebsocketTestServer dials an in-memory server on an unmanaged connection
// of the message filter, whose frames the exchange handles, and the server
// answers each request with the frames answer returns. In a synctest bubble
// the connection's waits run on the bubble's clock.
func dialWebsocketTestServer(t *testing.T, ex *Exchange, filter string, answer func(id, operation string, arguments []json.RawMessage) []string) websocket.Connection {
	t.Helper()
	server, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mockws.WsMockUpgrader(t, w, r, func(_ testing.TB, msg []byte, c *gws.Conn) error {
			var req struct {
				ID        string            `json:"id"`
				Operation string            `json:"op"`
				Arguments []json.RawMessage `json:"args"`
			}
			if err := json.Unmarshal(msg, &req); err != nil {
				return err
			}
			for _, frame := range answer(req.ID, req.Operation, req.Arguments) {
				if err := c.WriteMessage(gws.TextMessage, []byte(frame)); err != nil {
					return err
				}
			}
			return nil
		})
	}))
	conn, err := ex.Websocket.CreateTestConnection(filter)
	require.NoError(t, err, "CreateTestConnection must not error")
	conn.SetURL("ws" + strings.TrimPrefix(server.URL, "http") + "/ws/v5/public")
	require.NoError(t, conn.Dial(t.Context(), dialer, nil, nil), "Dial must not error")
	read := make(chan struct{})
	go func() {
		defer close(read)
		for {
			resp := conn.ReadMessage()
			if resp.Raw == nil {
				return
			}
			if err := ex.wsHandleData(context.Background(), conn, resp.Raw); err != nil {
				assert.NoError(t, ex.Websocket.DataHandler.Send(context.Background(), err), "a frame's error should be relayed")
			}
		}
	}()
	t.Cleanup(func() {
		assert.NoError(t, conn.Shutdown(), "Shutdown should not error")
		select {
		case <-read:
		case <-time.After(time.Minute):
			assert.Fail(t, "the reader should stop once the connection closes")
		}
	})
	return conn
}

// subscriptionReply returns OKX's acknowledgement of an argument of a request
func subscriptionReply(id, operation string, argument json.RawMessage) string {
	return `{"id":"` + id + `","event":"` + operation + `","arg":` + string(argument) + `,"connId":"a4d3ae55"}`
}

// patientExchange is an Exchange whose websocket waits longer than OKX's three
// seconds for each reply, as a busy host can take that long to serve a mock's,
// and holds no request back for OKX's rate limits, as its pools are its own
type patientExchange struct{ Exchange }

func (e *patientExchange) SetDefaults() {
	e.Exchange.SetDefaults()
	e.WebsocketResponseMaxLimit = 30 * time.Second
	_, definitions := countingLimits()
	request.WithLimiter(definitions)(e.Requester)
}

func newPatientExchange(t *testing.T) *Exchange {
	t.Helper()
	e := new(patientExchange)
	require.NoError(t, testexch.Setup(e), "Setup must not error")
	return &e.Exchange
}

func TestNewPatientExchange(t *testing.T) {
	t.Parallel()
	ex := newPatientExchange(t)
	assert.Equal(t, 30*time.Second, ex.WebsocketResponseMaxLimit, "the exchange should wait longer than its default limit for a reply")
	limits, others := ex.Requester.GetRateLimiterDefinitions(), newPatientExchange(t).Requester.GetRateLimiterDefinitions()
	require.Contains(t, limits, placeOrderEPL, "the exchange must limit its orders")
	assert.False(t, limits[placeOrderEPL].SharesBudgetWith(others[placeOrderEPL]), "each exchange should draw on limits of its own, so that no test waits for another's requests")
}

// newWebsocketTestExchange returns an exchange whose websocket connections dial
// srv, each on its documented path. With credentials the connections which log
// in do so; with nil subscriptions every connection dials without subscribing.
// configure, if any, adjusts the exchange before its websocket is set up.
func newWebsocketTestExchange(t *testing.T, srv *websocketTestServer, credentials bool, subs subscription.List, configure ...func(*Exchange)) *Exchange {
	t.Helper()
	ex, err := connectWebsocketTestExchange(t, srv, credentials, subs, configure...)
	require.NoError(t, err, "Connect must not error")
	return ex
}

// newWebsocketTestExchangeWithLimits returns newWebsocketTestExchange's
// exchange, its requester and websocket drawing on limits when given
func newWebsocketTestExchangeWithLimits(t *testing.T, srv *websocketTestServer, credentials bool, subs subscription.List, limits request.RateLimitDefinitions) *Exchange {
	t.Helper()
	ex, err := connectWebsocketTestExchangeWithLimits(t, srv, credentials, subs, limits)
	require.NoError(t, err, "Connect must not error")
	return ex
}

// connectWebsocketTestExchange is newWebsocketTestExchange returning the error
// connecting returns
func connectWebsocketTestExchange(t *testing.T, srv *websocketTestServer, credentials bool, subs subscription.List, configure ...func(*Exchange)) (*Exchange, error) {
	t.Helper()
	return connectWebsocketTestExchangeWithLimits(t, srv, credentials, subs, nil, configure...)
}

// connectWebsocketTestExchangeWithLimits is connectWebsocketTestExchange with
// the requester and websocket drawing on limits when given
func connectWebsocketTestExchangeWithLimits(t *testing.T, srv *websocketTestServer, credentials bool, subs subscription.List, limits request.RateLimitDefinitions, configure ...func(*Exchange)) (*Exchange, error) {
	t.Helper()
	var handlers sync.WaitGroup
	s := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handlers.Add(1)
		defer handlers.Done()
		srv.serve(t, w, r)
	}))
	s.Start()
	ex := newPatientExchange(t)
	if limits != nil {
		request.WithLimiter(limits)(ex.Requester)
	}
	wsURL := "ws" + strings.TrimPrefix(s.URL, "http")
	for endpoint, path := range map[exchange.URL]string{
		exchange.WebsocketSpot:              "/ws/v5/public",
		exchange.WebsocketPrivate:           "/ws/v5/private",
		exchange.WebsocketSpotSupplementary: "/ws/v5/business",
	} {
		require.NoError(t, ex.API.Endpoints.SetRunningURL(endpoint.String(), wsURL+path), "SetRunningURL must not error")
	}
	ex.Websocket = sharedtestvalues.NewTestWebsocket()
	ex.Features.Subscriptions = subs
	if credentials {
		ex.API.AuthenticatedWebsocketSupport = true
		ex.SetCredentials(&accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret", ClientID: "mock-passphrase"})
	}
	require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
	for _, f := range configure {
		f(ex)
	}
	require.NoError(t, ex.setupWebsocket(ex.Config), "setupWebsocket must not error")
	if subs == nil {
		ex.Websocket.SetSubscriptionsNotRequired()
	}
	ex.Websocket.SetCanUseAuthenticatedEndpoints(credentials)
	t.Cleanup(func() {
		var disableErr, shutdownErr error
		shutDown := make(chan struct{})
		go func() {
			defer close(shutDown)
			disableErr = ex.Websocket.Disable()
			// Shutdown waits for a flush still running, which a failed test can leave blocked
			shutdownErr = ex.Websocket.Shutdown()
		}()
		select {
		case <-shutDown:
		case <-time.After(time.Minute):
			assert.Fail(t, "the websocket should shut down within a minute")
			return
		}
		if disableErr != nil {
			assert.ErrorIs(t, disableErr, websocket.ErrAlreadyDisabled, "Disable should not error")
		}
		if shutdownErr != nil {
			assert.ErrorIs(t, shutdownErr, websocket.ErrNotConnected, "Shutdown should not error")
		}
		stopped := make(chan struct{})
		go func() {
			handlers.Wait()
			close(stopped)
		}()
		select {
		case <-stopped:
		case <-time.After(time.Minute):
			assert.Fail(t, "the mock server's handlers should return once the websocket is shut down")
		}
	})
	return ex, ex.Websocket.Connect(context.Background())
}

func TestSetupWebsocket(t *testing.T) {
	t.Parallel()

	t.Run("dials every connection with its login", func(t *testing.T) {
		t.Parallel()
		srv := new(websocketTestServer)
		newWebsocketTestExchange(t, srv, true, nil)
		require.Eventually(t, func() bool { return len(srv.requests(operationLogin)) == 3 }, time.Minute, 10*time.Millisecond, "the three login connections must log in")
		dials, _ := srv.recorded()
		slices.Sort(dials)
		assert.Equal(t, []string{"/ws/v5/business", "/ws/v5/business", "/ws/v5/private", "/ws/v5/public", "/ws/v5/public"}, dials, "every connection should dial its documented path")
		frames := srv.requests(operationLogin)
		logins := make([]string, 0, len(frames))
		for _, f := range frames {
			logins = append(logins, f.path)
		}
		slices.Sort(logins)
		assert.Equal(t, []string{"/ws/v5/business", "/ws/v5/private", "/ws/v5/public"}, logins, "one connection of each path should log in")
	})

	for _, filter := range []string{publicConnection, publicLoginConnection, privateConnection, businessConnection, businessLoginConnection} {
		t.Run("awaits a reply for the exchange's response limit on the "+filter+" connection", func(t *testing.T) {
			t.Parallel()
			ex := newPatientExchange(t)
			synctest.Test(t, func(t *testing.T) {
				conn := dialWebsocketTestServer(t, ex, filter, func(string, string, []json.RawMessage) []string { return nil })
				start := time.Now()
				_, err := conn.SendMessageReturnResponse(t.Context(), request.Unset, "1", &WebsocketSubscriptionRequest{ID: "1", Operation: operationLogin})
				require.ErrorIs(t, err, websocket.ErrSignatureTimeout, "SendMessageReturnResponse must report the missing reply")
				assert.Equal(t, ex.WebsocketResponseMaxLimit, time.Since(start), "the reply should be awaited for the limit set on the exchange before its setup")
			})
		})
	}

	for _, tc := range []struct {
		name    string
		setup   func(*Exchange) error
		err     error
		errText string
	}{
		{name: "the manager", setup: func(ex *Exchange) error { return ex.setupWebsocket(nil) }, err: common.ErrNilPointer},
		{name: "an endpoint without a URL", setup: func(ex *Exchange) error {
			ex.API.Endpoints = ex.NewEndpoints()
			return ex.setupWebsocket(ex.Config)
		}, err: exchange.ErrEndpointPathNotFound},
		{name: "a connection the manager refuses", setup: func(ex *Exchange) error {
			ex.Websocket.TrafficAlert = nil
			return ex.setupWebsocket(ex.Config)
		}, errText: "traffic alert is nil"},
	} {
		t.Run("returns the error of "+tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			ex.Websocket = sharedtestvalues.NewTestWebsocket()
			err := tc.setup(ex)
			if tc.err != nil {
				assert.ErrorIs(t, err, tc.err, "setupWebsocket should return the expected error")
				return
			}
			assert.ErrorContains(t, err, tc.errText, "setupWebsocket should return the manager's error")
		})
	}

	t.Run("a shutdown invalidates the books the websocket loaded", func(t *testing.T) {
		t.Parallel()
		srv := &websocketTestServer{push: func(_ string, argument json.RawMessage) []string {
			return []string{`{"arg":` + string(argument) + `,"action":"snapshot","data":[{"asks":[["101","1","0","1"]],"bids":[["100","1","0","1"]],"ts":"1659792392540","prevSeqId":-1,"seqId":10}]}`}
		}}
		ex := newWebsocketTestExchange(t, srv, false, subscription.List{
			{Enabled: true, Channel: channelOrderBooks, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}},
		}, func(ex *Exchange) { ex.Name = t.Name() })
		require.Eventually(t, func() bool {
			_, err := ex.Websocket.Orderbook.GetOrderbook(mainPair, asset.Spot)
			return err == nil
		}, time.Minute, 10*time.Millisecond, "the book must load from the snapshot")
		// Disabling keeps the connection monitor from connecting again, and may have it shut down first
		require.NoError(t, ex.Websocket.Disable(), "Disable must not error")
		if err := ex.Websocket.Shutdown(); err != nil {
			require.ErrorIs(t, err, websocket.ErrNotConnected, "Shutdown must not error")
		}
		_, err := ex.Websocket.Orderbook.GetOrderbook(mainPair, asset.Spot)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "a book no longer pushed should not be read, and should give way to the next REST refresh")
	})

	t.Run("routes each channel to its connection", func(t *testing.T) {
		t.Parallel()
		srv := new(websocketTestServer)
		newWebsocketTestExchange(t, srv, true, subscription.List{
			{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}},
			{Enabled: true, Channel: channelOrderBooksTBT, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}},
			{Enabled: true, Channel: subscription.MyOrdersChannel, Asset: asset.Spot, Authenticated: true},
			{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Interval: kline.OneMin},
			{Enabled: true, Channel: subscription.MyOrdersChannel, Asset: asset.Spread, Authenticated: true},
		})
		require.Eventually(t, func() bool { return len(srv.requests(operationSubscribe)) == 5 }, time.Minute, 10*time.Millisecond, "every subscription must reach the server")
		got := map[string]string{}
		for _, f := range srv.requests(operationSubscribe) {
			got[string(f.arguments)] = fmt.Sprintf("%s login=%t", f.path, f.loggedIn)
		}
		assert.Equal(t, map[string]string{
			`[{"channel":"tickers","instId":"BTC-USDT"}]`:      "/ws/v5/public login=false",
			`[{"channel":"books-l2-tbt","instId":"BTC-USDT"}]`: "/ws/v5/public login=true",
			`[{"channel":"orders","instType":"SPOT"}]`:         "/ws/v5/private login=true",
			`[{"channel":"candle1m","instId":"BTC-USDT"}]`:     "/ws/v5/business login=false",
			`[{"channel":"sprd-orders"}]`:                      "/ws/v5/business login=true",
		}, got, "each channel should be subscribed on the connection the docs serve it on")
	})

	t.Run("opens another connection above the subscription limit", func(t *testing.T) {
		t.Parallel()
		pairs := make(currency.Pairs, 31)
		for i := range pairs {
			pairs[i] = currency.NewPairWithDelimiter(fmt.Sprintf("TEST%d", i), "USDT", currency.DashDelimiter)
		}
		srv := new(websocketTestServer)
		ex := newWebsocketTestExchange(t, srv, false, subscription.List{{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: pairs}})
		require.Eventually(t, func() bool { return len(srv.requests(operationSubscribe)) == 2 }, time.Minute, 10*time.Millisecond, "both connections must subscribe")
		dials, _ := srv.recorded()
		assert.Equal(t, []string{"/ws/v5/public", "/ws/v5/public"}, dials, "31 subscriptions should need a second public connection")
		frames := srv.requests(operationSubscribe)
		counts := make([]int, 0, len(frames))
		for _, f := range frames {
			var args []SubscriptionArgument
			require.NoError(t, json.Unmarshal(f.arguments, &args), "subscription arguments must decode")
			counts = append(counts, len(args))
		}
		slices.Sort(counts)
		assert.Equal(t, []int{1, 30}, counts, "a connection should hold at most 30 subscriptions")
		assert.Len(t, ex.Websocket.GetSubscriptions(), 31, "every subscription should be tracked")
	})

	t.Run("subscribes an argument spot and margin share once where the first connection has room for one of them", func(t *testing.T) {
		t.Parallel()
		const tickers = `[{"channel":"tickers","instId":"BTC-USDT"}]`
		pairs := make(currency.Pairs, 31)
		for i := range pairs {
			pairs[i] = currency.NewPairWithDelimiter(fmt.Sprintf("TEST%d", i), "USDT", currency.DashDelimiter)
		}
		srv := new(websocketTestServer)
		ex := newWebsocketTestExchange(t, srv, false, subscription.List{
			{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot},
			{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Margin},
		}, func(ex *Exchange) {
			for _, a := range []asset.Item{asset.Spot, asset.Margin} {
				require.NoErrorf(t, ex.CurrencyPairs.SetAssetEnabled(a, true), "SetAssetEnabled must not error for %s", a)
				require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, append(slices.Clone(pairs), mainPair), false), "StorePairs must not error for %s", a)
			}
			require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, pairs, true), "StorePairs must enable the spot pairs")
			require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Margin, nil, true), "StorePairs must leave the margin pairs disabled")
		})
		sent := func(operation string) (requests int) {
			for _, f := range srv.requests(operation) {
				if string(f.arguments) == tickers {
					requests++
				}
			}
			return requests
		}
		dialled, _ := srv.recorded()
		require.Len(t, dialled, 2, "31 subscriptions must take two public connections")

		// The first connection, which holds 30 subscriptions, frees a slot
		require.NoError(t, ex.CurrencyPairs.DisablePair(asset.Spot, pairs[0]), "DisablePair must not error")
		require.NoError(t, ex.CurrencyPairs.EnablePair(asset.Spot, mainPair), "EnablePair must not error for spot")
		require.NoError(t, ex.CurrencyPairs.EnablePair(asset.Margin, mainPair), "EnablePair must not error for margin")
		require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error")
		assert.Equal(t, 1, sent(operationSubscribe), "the argument should be subscribed on one connection")
		assert.Len(t, ex.Websocket.GetSubscriptions(), 32, "the spot and the margin subscription should both be tracked")
		first, err := ex.Websocket.GetConnection(publicConnection)
		require.NoError(t, err, "GetConnection must not error")
		assert.Equal(t, 31, first.Subscriptions().Len(), "the first connection should hold the margin subscription beside the spot one it has room for")

		require.NoError(t, ex.CurrencyPairs.DisablePair(asset.Spot, mainPair), "DisablePair must not error for spot")
		require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error")
		assert.Zero(t, sent(operationUnsubscribe), "the argument should stay subscribed while the margin subscription needs it")
		require.NoError(t, ex.CurrencyPairs.DisablePair(asset.Margin, mainPair), "DisablePair must not error for margin")
		require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error")
		assert.Equal(t, 1, sent(operationUnsubscribe), "the argument should be unsubscribed with the last subscription to it")
		dials, _ := srv.recorded()
		assert.Equal(t, dialled, dials, "no flush should open another connection")
	})

	t.Run("subscribes public business channels without credentials", func(t *testing.T) {
		t.Parallel()
		srv := &websocketTestServer{push: func(_ string, arg json.RawMessage) []string {
			if strings.Contains(string(arg), `"candle1m"`) {
				return []string{`{"arg":{"channel":"candle1m","instId":"BTC-USDT"},"data":[["1795405200000","61502.4","61502.4","61489.3","61491.4","0.00161768","99.484871076","99.484871076","0"]]}`}
			}
			return nil
		}}
		ex := newWebsocketTestExchange(t, srv, false, subscription.List{
			{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Interval: kline.OneMin},
			{Enabled: true, Channel: channelSpreadTickers, Asset: asset.Spread, Pairs: currency.Pairs{spreadPair}},
			{Enabled: true, Channel: subscription.MyOrdersChannel, Asset: asset.Spread, Authenticated: true},
		})
		require.Eventually(t, func() bool { return len(srv.requests(operationSubscribe)) == 1 }, time.Minute, 10*time.Millisecond, "the public business subscriptions must reach the server")
		assert.Empty(t, srv.requests(operationLogin), "no connection should log in without credentials")
		dials, _ := srv.recorded()
		assert.Equal(t, []string{"/ws/v5/business"}, dials, "only the business connection should dial")
		f := srv.requests(operationSubscribe)[0]
		assert.Equal(t, "/ws/v5/business", f.path, "public business channels should be subscribed on the business connection")
		assert.False(t, f.loggedIn, "public business channels should be subscribed without a login")
		assert.JSONEq(t, `[{"channel":"candle1m","instId":"BTC-USDT"},{"channel":"sprd-tickers","sprdId":"BTC-USDT_BTC-USDT-SWAP"}]`, string(f.arguments), "both public business channels should be subscribed together")
		select {
		case resp := <-ex.Websocket.DataHandler.C:
			_, ok := resp.Data.(kline.Item)
			assert.Truef(t, ok, "the candlestick push should be relayed as a kline item, got %T", resp.Data)
		case <-time.After(time.Minute):
			assert.Fail(t, "the candlestick push should be relayed")
		}
	})

	t.Run("rejected subscriptions are reported and left untracked", func(t *testing.T) {
		t.Parallel()
		srv := &websocketTestServer{reject: func(_, _ string, arg json.RawMessage) string {
			if strings.Contains(string(arg), `"trades"`) {
				return "60018"
			}
			return ""
		}}
		ex, err := connectWebsocketTestExchange(t, srv, false, subscription.List{
			{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}},
			{Enabled: true, Channel: subscription.AllTradesChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}},
		})
		require.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "Connect must report the subscription failure")
		require.ErrorIs(t, err, errSubscriptionNotAcknowledged, "Connect must report the subscription OKX did not acknowledge")
		require.ErrorIs(t, err, errWebsocketRequestRejected, "Connect must report OKX's rejection")
		assert.ErrorContains(t, err, `code "60018"`, "the error should carry OKX's code")
		assert.True(t, ex.Websocket.IsConnected(), "a rejected subscription should leave the websocket connected")
		subs := ex.Websocket.GetSubscriptions()
		require.Len(t, subs, 1, "only the acknowledged subscription must be tracked")
		assert.JSONEq(t, `{"channel":"tickers","instId":"BTC-USDT"}`, subs[0].QualifiedChannel, "the acknowledged subscription should be tracked")
		assert.Equal(t, subscription.SubscribedState, subs[0].State(), "the acknowledged subscription should be subscribed")
		frames := srv.requests(operationSubscribe)
		require.Len(t, frames, 1, "both subscriptions must be sent in one request")
		assert.JSONEq(t, `[{"channel":"tickers","instId":"BTC-USDT"},{"channel":"trades","instId":"BTC-USDT"}]`, string(frames[0].arguments), "both arguments should be sent")
	})

	t.Run("a subscription that cannot be generated is reported and the others are subscribed", func(t *testing.T) {
		t.Parallel()
		srv := new(websocketTestServer)
		ex, err := connectWebsocketTestExchange(t, srv, true, subscription.List{
			{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}},
			{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Params: map[string]any{"instId": ""}},
			{Enabled: true, Channel: subscription.MyOrdersChannel, Asset: asset.Spot, Authenticated: true},
		})
		require.ErrorIs(t, err, websocket.ErrSubscriptionPartial, "Connect must report the partial generation")
		require.ErrorIs(t, err, errUnsupportedCandleInterval, "Connect must report why the candles cannot be generated")
		require.True(t, ex.Websocket.IsConnected(), "the other subscriptions must leave the websocket connected")
		exp := []string{`{"channel":"orders","instType":"SPOT"}`, `{"channel":"tickers","instId":"BTC-USDT"}`}
		assert.Equal(t, exp, ex.Websocket.GetSubscriptions().QualifiedChannels(), "the other subscriptions should be subscribed")

		subscribed := srv.requests(operationSubscribe)
		err = ex.Websocket.FlushChannels(t.Context())
		require.ErrorIs(t, err, websocket.ErrSubscriptionPartial, "FlushChannels must report the partial generation")
		require.ErrorIs(t, err, errUnsupportedCandleInterval, "FlushChannels must report why the candles cannot be generated")
		assert.Equal(t, exp, ex.Websocket.GetSubscriptions().QualifiedChannels(), "the other subscriptions should stay subscribed when flushed")
		assert.Equal(t, subscribed, srv.requests(operationSubscribe), "flushing should subscribe nothing again")
		assert.Empty(t, srv.requests(operationUnsubscribe), "flushing should unsubscribe nothing")
	})

	t.Run("a flush subscribes to an expired contract's successor", func(t *testing.T) {
		t.Parallel()
		srv := &websocketTestServer{reject: func(_, operation string, arg json.RawMessage) string {
			if operation == operationUnsubscribe && strings.Contains(string(arg), `"BTC-USD-240329"`) {
				return unsubscribeUnlisted
			}
			return ""
		}}
		contract := func(expiry string) *subscription.Subscription {
			return &subscription.Subscription{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Futures, Pairs: currency.Pairs{currency.NewPairWithDelimiter("BTC", "USD-"+expiry, currency.DashDelimiter)}}
		}
		ex := newWebsocketTestExchange(t, srv, false, subscription.List{contract("240329")}, func(ex *Exchange) {
			require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Futures, true), "SetAssetEnabled must not error")
		})
		ex.Features.Subscriptions = subscription.List{contract("240628")}
		require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error")
		assert.Equal(t, []string{`{"channel":"tickers","instId":"BTC-USD-240628"}`}, ex.Websocket.GetSubscriptions().QualifiedChannels(), "only the successor should be tracked")
	})

	t.Run("a flush subscribes the others past one OKX refuses", func(t *testing.T) {
		t.Parallel()
		srv := &websocketTestServer{reject: func(_, _ string, arg json.RawMessage) string {
			if strings.Contains(string(arg), `"REFUSED-USDT"`) {
				return "60018"
			}
			return ""
		}}
		tickers := func(pairs currency.Pairs) subscription.List {
			return subscription.List{{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: pairs}}
		}
		pairs := make(currency.Pairs, 0, 31)
		for i := range 29 {
			pairs = append(pairs, currency.NewPairWithDelimiter(fmt.Sprintf("TEST%d", i), "USDT", currency.DashDelimiter))
		}
		pairs = append(pairs, currency.NewPairWithDelimiter("REFUSED", "USDT", currency.DashDelimiter), mainPair)
		// The first 29 leave the connection one free slot
		ex := newWebsocketTestExchange(t, srv, false, tickers(pairs[:29]))
		require.Len(t, ex.Websocket.GetSubscriptions(), 29, "every ticker must be tracked")
		ex.Features.Subscriptions = tickers(pairs)
		require.ErrorIs(t, ex.Websocket.FlushChannels(t.Context()), errSubscriptionNotAcknowledged, "FlushChannels must report the refused ticker")
		subs := ex.Websocket.GetSubscriptions()
		assert.Len(t, subs, len(pairs)-1, "every ticker but the refused one should be tracked")
		assert.Contains(t, subs.QualifiedChannels(), `{"channel":"tickers","instId":"BTC-USDT"}`, "the ticker after the refused one should be tracked")
	})

	t.Run("a margin order book subscription sharing spot's takes spot's book when flushed", func(t *testing.T) {
		t.Parallel()
		bids, asks := make([]string, 10), make([]string, 10)
		for i := range 10 {
			bids[i] = fmt.Sprintf(`["%d","%d","0","1"]`, 99-i, i+1)
			asks[i] = fmt.Sprintf(`["%d","%d","0","1"]`, 100+i, i+2)
		}
		for _, tc := range []struct {
			name, channel, push string
			credentials         bool
			full                bool
		}{
			{name: "on the public connection", channel: subscription.OrderbookChannel, push: channelOrderBooks},
			{name: "on the login connection", channel: channelOrderBooksTBT, push: channelOrderBooksTBT, credentials: true},
			{name: "on the public connection its spot subscriptions fill", channel: subscription.OrderbookChannel, push: channelOrderBooks, full: true},
			{name: "on the login connection its spot subscriptions fill", channel: channelOrderBooksTBT, push: channelOrderBooksTBT, credentials: true, full: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				snapshot := `{"arg":{"channel":"` + tc.push + `","instId":"BTC-USDT"},"action":"snapshot","data":[{"asks":[` + strings.Join(asks, ",") + `],"bids":[` + strings.Join(bids, ",") + `],"ts":"1659792392540","prevSeqId":-1,"seqId":10}]}`
				srv := &websocketTestServer{push: func(_ string, arg json.RawMessage) []string {
					if strings.Contains(string(arg), `"`+tc.push+`"`) && strings.Contains(string(arg), `"BTC-USDT"`) {
						return []string{snapshot}
					}
					return nil
				}}
				spotPairs := currency.Pairs{mainPair}
				if tc.full {
					for i := range 29 {
						spotPairs = append(spotPairs, currency.NewPairWithDelimiter(fmt.Sprintf("TEST%d", i), "USDT", currency.DashDelimiter))
					}
				}
				ex := newWebsocketTestExchange(t, srv, tc.credentials, subscription.List{
					{Enabled: true, Channel: tc.channel, Asset: asset.Spot},
					{Enabled: true, Channel: tc.channel, Asset: asset.Margin},
				}, func(ex *Exchange) {
					ex.Name = t.Name()
					for _, a := range []asset.Item{asset.Spot, asset.Margin} {
						require.NoErrorf(t, ex.CurrencyPairs.SetAssetEnabled(a, true), "SetAssetEnabled must not error for %s", a)
					}
					require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, spotPairs, false), "StorePairs must not error for spot")
					require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Margin, currency.Pairs{mainPair}, false), "StorePairs must not error for margin")
					require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, spotPairs, true), "StorePairs must enable the spot pairs")
					require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Margin, nil, true), "StorePairs must leave the margin pair disabled")
				})
				require.Eventually(t, func() bool {
					_, err := ex.Websocket.Orderbook.GetOrderbook(mainPair, asset.Spot)
					return err == nil
				}, time.Minute, 10*time.Millisecond, "the spot book must load from the snapshot")
				subscribed := len(srv.requests(operationSubscribe))
				dialled, _ := srv.recorded()
				require.NoError(t, ex.CurrencyPairs.EnablePair(asset.Margin, mainPair), "EnablePair must not error")
				require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error")
				spot, err := ex.Websocket.Orderbook.GetOrderbook(mainPair, asset.Spot)
				require.NoError(t, err, "GetOrderbook must return the spot book")
				margin, err := ex.Websocket.Orderbook.GetOrderbook(mainPair, asset.Margin)
				require.NoError(t, err, "the margin book must be copied from the spot book its subscription shares")
				require.Len(t, spot.Bids, 10, "the spot book must hold every bid of the snapshot")
				assert.Equal(t, spot.Bids, margin.Bids, "the margin book should hold every bid of the spot book")
				assert.Equal(t, spot.Asks, margin.Asks, "the margin book should hold every ask of the spot book")
				assert.Equal(t, int64(10), margin.LastUpdateID, "the margin book should hold the spot book's sequence ID")
				assert.Len(t, srv.requests(operationSubscribe), subscribed, "the margin subscription should share the spot subscription rather than subscribe again")
				dials, _ := srv.recorded()
				assert.Equal(t, dialled, dials, "the margin subscription should be tracked on the connection keeping its argument rather than open another")
			})
		}
	})

	t.Run("live public subscriptions", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("live only: the mocked connections are covered above")
		}
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ethPair := currency.NewPairWithDelimiter("ETH", "USDT", currency.DashDelimiter)
		okbPair := currency.NewPairWithDelimiter("OKB", "USDT", currency.DashDelimiter)
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}},
			{Enabled: true, Channel: channelCandle + "1D", Asset: asset.Spot, Pairs: currency.Pairs{mainPair}},
			{Enabled: true, Channel: channelMarkPriceCandle + "1M", Asset: asset.Spot, Pairs: currency.Pairs{ethPair}},
			{Enabled: true, Channel: channelIndexCandle + "1H", Asset: asset.Spot, Pairs: currency.Pairs{okbPair}},
		}
		t.Cleanup(func() {
			if err := ex.Websocket.Disable(); err != nil {
				assert.ErrorIs(t, err, websocket.ErrAlreadyDisabled, "Disable should not error")
			}
			if err := ex.Websocket.Shutdown(); err != nil {
				assert.ErrorIs(t, err, websocket.ErrNotConnected, "Shutdown should not error")
			}
		})
		require.NoError(t, ex.Websocket.Connect(context.Background()), "Connect must not error")
		seen := map[string]currency.Pair{}
		deadline := time.After(30 * time.Second)
		for len(seen) < 4 {
			select {
			case resp := <-ex.Websocket.DataHandler.C:
				switch v := resp.Data.(type) {
				case []ticker.Price:
					seen["tickers"] = v[0].Pair
				case kline.Item:
					seen["candles"] = v.Pair
				case *WebsocketMarkPriceCandlesticksPush:
					seen["mark price candles"] = v.Argument.InstrumentID
				case *WebsocketIndexCandlesticksPush:
					seen["index candles"] = v.Argument.InstrumentID
				case error:
					require.NoError(t, v, "the live stream must not error")
				}
			case <-deadline:
				require.FailNowf(t, "live pushes must arrive", "seen %v", seen)
			}
		}
		exp := map[string]currency.Pair{"tickers": mainPair, "candles": mainPair, "mark price candles": ethPair, "index candles": okbPair}
		for k, p := range exp {
			assert.Truef(t, p.Equal(seen[k]), "the %s push should be for its subscribed pair %s, got %s", k, p, seen[k])
		}
	})
}

// dialRecorderConnection records when it is dialled
type dialRecorderConnection struct {
	websocket.Connection
	dials []time.Time
}

func (c *dialRecorderConnection) Dial(context.Context, *gws.Dialer, http.Header, url.Values) error {
	c.dials = append(c.dials, time.Now())
	return nil
}

func (c *dialRecorderConnection) SetupPingHandler(request.EndpointLimit, websocket.PingHandler) {}

func TestWebsocketConnect(t *testing.T) {
	t.Parallel()

	t.Run("dials every connection", func(t *testing.T) {
		t.Parallel()
		srv := new(websocketTestServer)
		ex := newWebsocketTestExchange(t, srv, false, nil)
		dials, _ := srv.recorded()
		assert.Len(t, dials, 5, "wsConnect should dial every connection")
		conn, err := ex.Websocket.GetConnection(publicConnection)
		require.NoError(t, err, "GetConnection must not error")
		connected, ok := conn.(interface{ IsConnected() bool })
		require.True(t, ok, "the manager's connections must report their state")
		assert.True(t, connected.IsConnected(), "wsConnect should leave the connection connected")

		unreachable, err := ex.Websocket.CreateTestConnection(publicConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		unreachable.SetURL("ws://127.0.0.1:1/ws/v5/public")
		assert.Error(t, ex.wsConnect(t.Context(), unreachable), "wsConnect should report a failed dial")
	})

	t.Run("forgets the order books a shutdown left", func(t *testing.T) {
		t.Parallel()
		srv := new(websocketTestServer)
		ex := newWebsocketTestExchange(t, srv, false, nil)
		ex.orderBookStates.load(mainPair.String(), channelOrderBooks, `{"channel":"books","instId":"BTC-USDT"}`)
		conn, err := ex.Websocket.CreateTestConnection(publicConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		conn.SetURL("ws://127.0.0.1:1/ws/v5/public")
		assert.Error(t, ex.wsConnect(t.Context(), conn), "wsConnect should report a failed dial")
		assert.Empty(t, ex.orderBookStates.sources, "wsConnect should forget the books no subscription keeps")
	})

	t.Run("every connection draws on one dial budget", func(t *testing.T) {
		t.Parallel()
		var pools map[request.EndpointLimit]*rate.Limiter
		srv := new(websocketTestServer)
		newWebsocketTestExchange(t, srv, true, nil, func(ex *Exchange) { pools = chargeToPools(t, ex) })
		dials, _ := srv.recorded()
		require.Len(t, dials, 5, "every connection must dial")
		assert.Equal(t, map[request.EndpointLimit]float64{websocketConnectionEPL: 5}, takenTokens(pools), "each dial should take one token of the connection budget")
	})

	t.Run("paces dials within OKX's limit of three a second", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		synctest.Test(t, func(t *testing.T) {
			request.WithLimiter(newRateLimits())(ex.Requester)
			conn := new(dialRecorderConnection)
			for range 4 {
				require.NoError(t, ex.wsConnect(t.Context(), conn), "wsConnect must not error")
			}
			require.Len(t, conn.dials, 4, "every connection must dial")
			for i, dial := range conn.dials {
				assert.InDeltaf(t, float64(i)*float64(400*time.Millisecond), float64(dial.Sub(conn.dials[0])), float64(time.Millisecond), "dial %d should wait 400ms after the one before", i)
			}
		})
	})

	t.Run("refuses a dial the context cannot wait for", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		synctest.Test(t, func(t *testing.T) {
			request.WithLimiter(newRateLimits())(ex.Requester)
			conn := new(dialRecorderConnection)
			require.NoError(t, ex.wsConnect(t.Context(), conn), "wsConnect must not error")
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			require.ErrorIs(t, ex.wsConnect(ctx, conn), context.DeadlineExceeded, "wsConnect must refuse a dial its context ends before")
			assert.Len(t, conn.dials, 1, "the refused dial should not be attempted")
		})
	})
}

func TestWebsocketAuthenticateConnection(t *testing.T) {
	t.Parallel()

	t.Run("logs in", func(t *testing.T) {
		t.Parallel()
		srv := new(websocketTestServer)
		newWebsocketTestExchange(t, srv, true, nil)
		require.Eventually(t, func() bool { return len(srv.requests(operationLogin)) == 3 }, time.Minute, 10*time.Millisecond, "every login connection must log in")
		var args []WebsocketLoginArgument
		require.NoError(t, json.Unmarshal(srv.requests(operationLogin)[0].arguments, &args), "the login arguments must decode")
		require.Len(t, args, 1, "a login must carry one account")
		assert.Equal(t, "mock-api-key", args[0].APIKey, "the login should carry the API key")
		assert.Equal(t, "mock-passphrase", args[0].Passphrase, "the login should carry the passphrase")
		assert.NotZero(t, args[0].Timestamp, "the login should carry its Unix time")
		assert.NotEmpty(t, args[0].Sign, "the login should be signed")
	})

	t.Run("records the credentials each connection logged in with", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t, new(websocketTestServer), true, nil)
		exp := newWebsocketLogin(&accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret", ClientID: "mock-passphrase"})
		for _, connection := range []string{publicLoginConnection, privateConnection, businessLoginConnection} {
			conn, err := ex.Websocket.GetConnection(connection)
			require.NoErrorf(t, err, "the %s connection must be available", connection)
			ex.websocketLoginsMu.Lock()
			login, ok := ex.websocketLogins[conn]
			ex.websocketLoginsMu.Unlock()
			require.Truef(t, ok, "the %s connection's login must be recorded", connection)
			assert.Equalf(t, exp, login, "the %s connection's login should record the credentials it logged in with", connection)
		}
	})

	t.Run("a rejected login fails the connection", func(t *testing.T) {
		t.Parallel()
		srv := &websocketTestServer{loginCode: "60009"}
		ex := newPatientExchange(t)
		ex.API.AuthenticatedWebsocketSupport = true
		ex.SetCredentials(&accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret", ClientID: "mock-passphrase"})
		server, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { srv.serve(t, w, r) }))
		conn, err := ex.Websocket.CreateTestConnection(privateConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		conn.SetURL("ws" + strings.TrimPrefix(server.URL, "http") + "/ws/v5/private")
		require.NoError(t, conn.Dial(t.Context(), dialer, nil, nil), "Dial must not error")
		t.Cleanup(func() { assert.NoError(t, conn.Shutdown(), "Shutdown should not error") })
		go func() {
			for {
				resp := conn.ReadMessage()
				if resp.Raw == nil {
					return
				}
				if err := ex.wsHandleData(t.Context(), conn, resp.Raw); err != nil {
					return
				}
			}
		}()
		err = ex.wsAuthenticateConnection(t.Context(), conn)
		require.Error(t, err, "a rejected login must error")
		assert.ErrorContains(t, err, "60009", "the error should carry OKX's code")
		ex.websocketLoginsMu.Lock()
		defer ex.websocketLoginsMu.Unlock()
		assert.NotContains(t, ex.websocketLogins, conn, "a rejected login should not be recorded")
	})

	t.Run("credentials are required", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.API.AuthenticatedWebsocketSupport = true
		ex.SetCredentials(&accounts.Credentials{})
		conn, err := ex.Websocket.CreateTestConnection(privateConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		assert.Error(t, ex.wsAuthenticateConnection(t.Context(), conn), "a login without credentials should error")
	})

	errSend := errors.New("send failed")
	for _, tc := range []struct {
		name  string
		reply string
		send  error
		err   error
	}{
		{name: "a login which fails to send", send: errSend, err: errSend},
		{name: "a login reply which does not decode", reply: `{`},
		{name: "a null login reply", reply: `null`, err: common.ErrNoResponse},
		{name: "a login refused with a code which is not a number", reply: `{"event":"error","code":"future-code","msg":"Login rejected"}`, err: errWebsocketRequestRejected},
	} {
		t.Run("returns the error of "+tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			ex.API.AuthenticatedWebsocketSupport = true
			ex.SetCredentials(&accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret", ClientID: "mock-passphrase"})
			conn := &loginReplyConnection{reply: []byte(tc.reply), err: tc.send}
			err := ex.wsAuthenticateConnection(t.Context(), conn)
			require.Error(t, err, "wsAuthenticateConnection must error")
			if tc.err != nil {
				assert.ErrorIs(t, err, tc.err, "wsAuthenticateConnection should return the expected error")
			}
			assert.NotContains(t, ex.websocketLogins, websocket.Connection(conn), "the failed login should not be recorded")
		})
	}
}

// loginReplyConnection answers a login with a set reply or error
type loginReplyConnection struct {
	websocket.Connection
	reply []byte
	err   error
}

func (c *loginReplyConnection) SendMessageReturnResponse(context.Context, request.EndpointLimit, any, any) ([]byte, error) {
	return c.reply, c.err
}

// unreportedConnection is a connection which does not report whether it is connected
type unreportedConnection struct {
	websocket.Connection
}

func TestNewWebsocketLogin(t *testing.T) {
	t.Parallel()
	creds := &accounts.Credentials{Key: "own-key", Secret: "own-secret", ClientID: "own-passphrase", PEMKey: "own-pem", SubAccount: "sub1", OneTimePassword: "123456", SecretBase64Decoded: true}
	exp := *creds
	login := newWebsocketLogin(creds)
	assert.Equal(t, exp, login.credentials, "newWebsocketLogin should hold every credential")
	creds.Key = "changed-key"
	assert.Equal(t, exp, login.credentials, "changing the caller's credentials should leave the login's as they were")
}

func TestWebsocketLoginNamesAccount(t *testing.T) {
	t.Parallel()
	login := newWebsocketLogin(&accounts.Credentials{Key: "own-key", Secret: "own-secret", ClientID: "own-passphrase", SubAccount: "sub1", OneTimePassword: "123456"})
	for _, tc := range []struct {
		name  string
		creds accounts.Credentials
		exp   bool
	}{
		{name: "the login's credentials", creds: login.credentials, exp: true},
		{name: "another sub-account and one-time password", creds: accounts.Credentials{Key: "own-key", Secret: "own-secret", ClientID: "own-passphrase", SubAccount: "sub2", OneTimePassword: "654321"}, exp: true},
		{name: "another key", creds: accounts.Credentials{Key: "other-key", Secret: "own-secret", ClientID: "own-passphrase", SubAccount: "sub1", OneTimePassword: "123456"}},
		{name: "another secret", creds: accounts.Credentials{Key: "own-key", Secret: "other-secret", ClientID: "own-passphrase", SubAccount: "sub1", OneTimePassword: "123456"}},
		{name: "another passphrase", creds: accounts.Credentials{Key: "own-key", Secret: "own-secret", ClientID: "other-passphrase", SubAccount: "sub1", OneTimePassword: "123456"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, login.namesAccount(&tc.creds), "namesAccount should compare the credentials OKX signs a login with alone")
		})
	}
}

func TestRecordWebsocketLogin(t *testing.T) {
	t.Parallel()
	own := &accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret", ClientID: "mock-passphrase"}
	other := &accounts.Credentials{Key: "other-key", Secret: "other-secret", ClientID: "other-passphrase"}
	ex := newWebsocketTestExchange(t, new(websocketTestServer), true, nil)
	live, err := ex.Websocket.GetConnection(privateConnection)
	require.NoError(t, err, "the private connection must be available")
	closed, err := ex.Websocket.CreateTestConnection(privateConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	unreported := &unreportedConnection{Connection: closed}
	recorded := func(conn websocket.Connection) (websocketLogin, bool) {
		ex.websocketLoginsMu.Lock()
		defer ex.websocketLoginsMu.Unlock()
		login, ok := ex.websocketLogins[conn]
		return login, ok
	}
	ex.recordWebsocketLogin(closed, own)
	_, ok := recorded(closed)
	require.True(t, ok, "a connection's login must be recorded")
	ex.recordWebsocketLogin(unreported, own)
	_, ok = recorded(closed)
	assert.False(t, ok, "a later login should drop the login of a connection which has closed")

	ex.recordWebsocketLogin(live, other)
	_, ok = recorded(unreported)
	assert.True(t, ok, "a connection which does not report its state should keep its login")
	login, ok := recorded(live)
	require.True(t, ok, "the live connection's login must stay recorded")
	assert.Equal(t, newWebsocketLogin(other), login, "a later login should replace the connection's recorded credentials")
	for _, connection := range []string{publicLoginConnection, businessLoginConnection} {
		conn, err := ex.Websocket.GetConnection(connection)
		require.NoErrorf(t, err, "the %s connection must be available", connection)
		login, ok := recorded(conn)
		require.Truef(t, ok, "the %s connection's login must stay recorded while it is connected", connection)
		assert.Equalf(t, newWebsocketLogin(own), login, "the %s connection's login should be unchanged", connection)
	}
}

func TestCheckWebsocketLogin(t *testing.T) {
	t.Parallel()
	own := &accounts.Credentials{Key: "own-key", Secret: "own-secret", ClientID: "own-passphrase"}
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.SkipAuthCheck = true
	ex.SetCredentials(own)
	conn, err := ex.Websocket.CreateTestConnection(privateConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	require.ErrorIs(t, ex.checkWebsocketLogin(t.Context(), conn), errWebsocketOtherAccount, "checkWebsocketLogin must refuse a connection which has not logged in")
	ex.recordWebsocketLogin(conn, own)
	for _, tc := range []struct {
		name  string
		creds *accounts.Credentials
		err   error
	}{
		{name: "the exchange's own credentials"},
		{name: "the login's credentials", creds: &accounts.Credentials{Key: "own-key", Secret: "own-secret", ClientID: "own-passphrase", SubAccount: "sub1", OneTimePassword: "123456"}},
		{name: "another key", creds: &accounts.Credentials{Key: "other-key", Secret: "own-secret", ClientID: "own-passphrase"}, err: errWebsocketOtherAccount},
		{name: "another secret", creds: &accounts.Credentials{Key: "own-key", Secret: "other-secret", ClientID: "own-passphrase"}, err: errWebsocketOtherAccount},
		{name: "another passphrase", creds: &accounts.Credentials{Key: "own-key", Secret: "own-secret", ClientID: "other-passphrase"}, err: errWebsocketOtherAccount},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			if tc.creds != nil {
				ctx = accounts.DeployCredentialsToContext(ctx, tc.creds)
			}
			assert.ErrorIs(t, ex.checkWebsocketLogin(ctx, conn), tc.err, "checkWebsocketLogin should accept only the credentials the connection logged in with")
		})
	}
	unusable := context.WithValue(t.Context(), accounts.ContextCredentialsFlag, "unusable")
	err = ex.checkWebsocketLogin(unusable, conn)
	require.ErrorIs(t, err, common.ErrTypeAssertFailure, "checkWebsocketLogin must report credentials it cannot read")
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "checkWebsocketLogin should refuse the credentials as a signed request does")
}

func TestWebsocketLoginCredentials(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	conn, err := ex.Websocket.CreateTestConnection(privateConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	_, err = ex.websocketLoginCredentials(conn)
	require.ErrorIs(t, err, errUnknownPushAccount, "a connection which has not logged in must name no account")
	own := &accounts.Credentials{Key: "own-key", Secret: "own-secret", ClientID: "own-passphrase", SubAccount: "sub1", OneTimePassword: "123456"}
	ex.recordWebsocketLogin(conn, own)
	got, err := ex.websocketLoginCredentials(conn)
	require.NoError(t, err, "websocketLoginCredentials must not error")
	assert.Equal(t, own, got, "websocketLoginCredentials should return every credential the connection logged in with")
	got.Key = "changed-key"
	again, err := ex.websocketLoginCredentials(conn)
	require.NoError(t, err, "websocketLoginCredentials must not error")
	assert.Equal(t, own, again, "changing the returned credentials should leave the login's record as it was")
}

func TestSendWebsocketRequest(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	var resp []*OrderActionResponse
	require.ErrorIs(t, ex.sendWebsocketRequest(t.Context(), privateConnection, placeOrderEPL, "", []string{}, &resp), errInvalidWebsocketRequest, "an empty operation must be rejected")
	require.ErrorIs(t, ex.sendWebsocketRequest(t.Context(), privateConnection, placeOrderEPL, "order", nil, &resp), errInvalidWebsocketRequest, "a nil payload must be rejected")
	require.ErrorIs(t, ex.sendWebsocketRequest(t.Context(), privateConnection, placeOrderEPL, "order", []string{}, &resp), websocket.ErrNotConnected, "a disconnected websocket must be reported")

	t.Run("a request whose context ends while a subscription flush holds the connections is not sent", func(t *testing.T) {
		t.Parallel()
		waiting, release := make(chan struct{}), make(chan struct{})
		var releaseOnce sync.Once
		releaseReply := func() { releaseOnce.Do(func() { close(release) }) }
		defer releaseReply()
		srv := &websocketTestServer{
			reject: func(_, operation string, argument json.RawMessage) string {
				if operation == operationSubscribe && strings.Contains(string(argument), "ETH-USDT") {
					close(waiting)
					<-release
				}
				return ""
			},
			reply: func(_, _ string, _ json.RawMessage) (string, any) {
				return "0", []map[string]string{{"ordId": "12345", "sCode": "0"}}
			},
		}
		tickers := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Enabled: true, Pairs: currency.Pairs{mainPair}}
		orders := &subscription.Subscription{Channel: subscription.MyOrdersChannel, Asset: asset.Spot, Enabled: true, Authenticated: true}
		// Its own limits, as a wait on limits other tests share ends with the context and sends nothing
		ex := newWebsocketTestExchangeWithLimits(t, srv, true, subscription.List{tickers, orders}, newRateLimits())
		ex.Features.Subscriptions = subscription.List{tickers, orders, {Channel: subscription.TickerChannel, Asset: asset.Spot, Enabled: true, Pairs: currency.Pairs{currency.NewPairWithDelimiter("ETH", "USDT", "-")}}}
		flushed := make(chan error, 1)
		go func() { flushed <- ex.Websocket.FlushChannels(t.Context()) }()
		select {
		case <-waiting:
		case <-time.After(time.Minute):
			require.FailNow(t, "the flush must send its subscribe request")
		}
		ctx, cancel := context.WithCancel(t.Context())
		sent := make(chan error, 1)
		self := make([]byte, 64)
		startedBy := " in goroutine " + strings.Fields(string(self[:runtime.Stack(self, false)]))[1] + "\n"
		go func() {
			var resp []*OrderActionResponse
			sent <- ex.sendWebsocketRequest(ctx, privateConnection, placeOrderEPL, "order", []PlaceOrderRequest{}, &resp)
		}()
		// The context ends only once the request waits for the connections the flush holds, as a stack dump shows
		require.Eventually(t, func() bool {
			dump := make([]byte, 4<<10*runtime.NumGoroutine())
			n := runtime.Stack(dump, true)
			for n == len(dump) {
				dump = make([]byte, 2*len(dump))
				n = runtime.Stack(dump, true)
			}
			for g := range strings.SplitSeq(string(dump[:n]), "\n\n") {
				if strings.Contains(g, "[sync.Mutex.Lock") && strings.Contains(g, ".(*Manager).GetConnection(") && strings.Contains(g, startedBy) {
					return true
				}
			}
			return false
		}, time.Minute, 10*time.Millisecond, "the request must await the flush")
		require.Empty(t, sent, "the request must await the flush")
		cancel()
		releaseReply()
		select {
		case err := <-flushed:
			require.NoError(t, err, "FlushChannels must not error")
		case <-time.After(time.Minute):
			require.FailNow(t, "the flush must return once OKX replies")
		}
		select {
		case err := <-sent:
			require.ErrorIs(t, err, context.Canceled, "sendWebsocketRequest must return the context's error")
		case <-time.After(time.Minute):
			require.FailNow(t, "the request must return once the flush ends")
		}
		// The server answers in order, so the reply to a live request follows any frame the ended one sent
		var resp []*OrderActionResponse
		require.NoError(t, ex.sendWebsocketRequest(t.Context(), privateConnection, placeOrderEPL, "order", []PlaceOrderRequest{}, &resp), "sendWebsocketRequest must send a request whose context is live")
		assert.Len(t, srv.requests("order"), 1, "only the request whose context is live should be sent")
	})

	t.Run("acts only for the account its connection logged in as", func(t *testing.T) {
		t.Parallel()
		other := &accounts.Credentials{Key: "other-key", Secret: "other-secret", ClientID: "other-passphrase"}
		for _, tc := range []struct {
			name       string
			connection string
			ctx        func(context.Context) context.Context
			rotate     bool
			err        error
		}{
			{name: "the login's account", connection: privateConnection},
			{name: "the login's account on the business connection", connection: businessLoginConnection},
			{name: "another account's context credentials", connection: privateConnection, ctx: func(ctx context.Context) context.Context { return accounts.DeployCredentialsToContext(ctx, other) }, err: errWebsocketOtherAccount},
			{name: "another account's context credentials on the business connection", connection: businessLoginConnection, ctx: func(ctx context.Context) context.Context { return accounts.DeployCredentialsToContext(ctx, other) }, err: errWebsocketOtherAccount},
			{name: "the exchange's credentials changed after the login", connection: privateConnection, rotate: true, err: errWebsocketOtherAccount},
			{name: "the changed credentials in the context", connection: privateConnection, rotate: true, ctx: func(ctx context.Context) context.Context { return accounts.DeployCredentialsToContext(ctx, other) }, err: errWebsocketOtherAccount},
			{name: "a connection which never logged in", connection: publicConnection, err: errWebsocketOtherAccount},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				srv := &websocketTestServer{reply: func(_, _ string, _ json.RawMessage) (string, any) {
					return "0", []map[string]string{{"ordId": "12345", "sCode": "0"}}
				}}
				ex := newWebsocketTestExchange(t, srv, true, nil)
				if tc.rotate {
					ex.SetCredentials(other)
				}
				ctx := t.Context()
				if tc.ctx != nil {
					ctx = tc.ctx(ctx)
				}
				var resp []*OrderActionResponse
				err := ex.sendWebsocketRequest(ctx, tc.connection, placeOrderEPL, "order", []PlaceOrderRequest{}, &resp)
				require.ErrorIs(t, err, tc.err, "sendWebsocketRequest must act only for the account the connection logged in as")
				if tc.err != nil {
					assert.Empty(t, srv.requests("order"), "a refused operation should not be sent")
				} else {
					assert.Len(t, srv.requests("order"), 1, "the operation should be sent")
				}
			})
		}
	})

	for _, tc := range []struct {
		name   string
		code   string
		data   any
		expErr error
		rows   int
		seeded bool
	}{
		{name: "success", code: "0", rows: 1},
		{name: "operation failed", code: "1", expErr: errOperationFailed, rows: 1},
		{name: "partial success", code: "2", expErr: errPartialSuccess, rows: 1},
		{name: "rejected", code: "60013", rows: 1},
		{name: "success with null data", code: "0", data: json.RawMessage("null")},
		{name: "success with null data into a populated list", code: "0", data: json.RawMessage("null"), seeded: true},
		{name: "success without data", code: "0", data: omittedData{}, expErr: common.ErrNoResponse},
		{name: "failure without data", code: "1", data: omittedData{}, expErr: errOperationFailed},
		{name: "partial success with null data", code: "2", data: json.RawMessage("null"), expErr: errPartialSuccess},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := &websocketTestServer{reply: func(_, _ string, _ json.RawMessage) (string, any) {
				return tc.code, cmp.Or[any](tc.data, []map[string]string{{"ordId": "12345", "sCode": "51008", "sMsg": "Order failed"}})
			}}
			ex := newWebsocketTestExchange(t, srv, true, nil)
			var resp []*OrderActionResponse
			if tc.seeded {
				resp = []*OrderActionResponse{{OrderID: "12345"}}
			}
			err := ex.sendWebsocketRequest(t.Context(), privateConnection, placeOrderEPL, "order", []PlaceOrderRequest{}, &resp)
			switch {
			case tc.expErr != nil:
				require.ErrorIs(t, err, tc.expErr, "sendWebsocketRequest must return the reply's outcome")
				if tc.rows != 0 {
					assert.ErrorContains(t, err, "Order failed", "a failed row should report its message")
				}
			case tc.code != "0":
				require.ErrorContains(t, err, tc.code, "sendWebsocketRequest must report the reply's code")
			default:
				require.NoError(t, err, "sendWebsocketRequest must not error")
			}
			assert.Len(t, resp, tc.rows, "the reply's rows should decode whatever its code")
		})
	}

	t.Run("returns the error of a reply which does not decode", func(t *testing.T) {
		t.Parallel()
		srv := &websocketTestServer{reply: func(_, _ string, _ json.RawMessage) (string, any) {
			return "future-code", []map[string]string{{"ordId": "12345", "sCode": "0"}}
		}}
		ex := newWebsocketTestExchange(t, srv, true, nil)
		var resp []*OrderActionResponse
		err := ex.sendWebsocketRequest(t.Context(), privateConnection, placeOrderEPL, "order", []PlaceOrderRequest{}, &resp)
		require.ErrorContains(t, err, "future-code", "sendWebsocketRequest must return the reply's decoding error")
		assert.Len(t, srv.requests("order"), 1, "the operation should have been sent")
		assert.Empty(t, resp, "no row should decode from the reply")
	})

	t.Run("an object result", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name      string
			data      any
			exp       *OrderActionResponse
			err       error
			decodeErr bool
		}{
			{name: "null", data: json.RawMessage("null"), err: common.ErrNoResponse},
			{name: "missing", data: omittedData{}, err: common.ErrNoResponse},
			{name: "decoded", data: map[string]string{"ordId": "12345", "sCode": "0"}, exp: &OrderActionResponse{OrderID: "12345"}},
			{name: "undecodable", data: "12345", decodeErr: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				srv := &websocketTestServer{reply: func(_, _ string, _ json.RawMessage) (string, any) { return "0", tc.data }}
				ex := newWebsocketTestExchange(t, srv, true, nil)
				var resp *OrderActionResponse
				err := ex.sendWebsocketRequest(t.Context(), privateConnection, placeOrderEPL, "order", []PlaceOrderRequest{}, &resp)
				if tc.decodeErr {
					data, marshalErr := json.Marshal(tc.data)
					require.NoError(t, marshalErr, "the reply's data must marshal")
					decodeErr := json.Unmarshal(data, new(*OrderActionResponse))
					require.Error(t, decodeErr, "the reply's data must not decode into an order action")
					assert.EqualError(t, err, decodeErr.Error(), "sendWebsocketRequest should return the data's decoding error")
					return
				}
				require.ErrorIs(t, err, tc.err, "sendWebsocketRequest must report an object result's reply without data")
				assert.Equal(t, tc.exp, resp, "sendWebsocketRequest should decode an object result")
			})
		}
	})

	t.Run("no result", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			code string
			data any
			err  error
		}{
			{name: "success with data", code: "0"},
			{name: "success without data", code: "0", data: omittedData{}},
			{name: "operation failed", code: "1", err: errOperationFailed},
			{name: "partial success", code: "2", err: errPartialSuccess},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				srv := &websocketTestServer{reply: func(_, _ string, _ json.RawMessage) (string, any) {
					return tc.code, cmp.Or[any](tc.data, []map[string]string{{"ordId": "12345", "sCode": "51008", "sMsg": "Order failed"}})
				}}
				ex := newWebsocketTestExchange(t, srv, true, nil)
				err := ex.sendWebsocketRequest(t.Context(), privateConnection, placeOrderEPL, "order", []PlaceOrderRequest{}, nil)
				assert.ErrorIs(t, err, tc.err, "a request wanting no result should only report the reply's outcome")
			})
		}
	})

	t.Run("refuses a non-finite number without sending it", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			price float64
		}{
			{"NaN", math.NaN()},
			{"positive infinity", math.Inf(1)},
			{"negative infinity", math.Inf(-1)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				srv := &websocketTestServer{reply: websocketOperationReply("0", []map[string]string{{"ordId": "12345", "sCode": "0"}})}
				ex := newWebsocketTestExchange(t, srv, true, nil)
				var resp []*OrderActionResponse
				err := ex.sendWebsocketRequest(t.Context(), privateConnection, placeOrderEPL, "order", []PlaceOrderRequest{{InstrumentIDCode: 1, Size: 1, Price: types.Number(tc.price)}}, &resp)
				require.ErrorIs(t, err, types.ErrNonFiniteNumber, "sendWebsocketRequest must refuse a payload holding a non-finite number")
				assert.Empty(t, srv.requests("order"), "a refused operation should not be sent")
			})
		}
	})

	t.Run("a typed nil result", func(t *testing.T) {
		t.Parallel()
		rows := []map[string]string{{"ordId": "12345", "sCode": "0"}}
		for _, tc := range []struct {
			name string
			code string
			data any
			err  error
		}{
			{name: "success with data", code: "0", data: rows},
			{name: "success without data", code: "0", data: omittedData{}, err: common.ErrNoResponse},
			{name: "operation failed without data", code: "1", data: omittedData{}, err: errOperationFailed},
			{name: "partial success without data", code: "2", data: omittedData{}, err: errPartialSuccess},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				srv := &websocketTestServer{reply: func(_, _ string, _ json.RawMessage) (string, any) { return tc.code, tc.data }}
				ex := newWebsocketTestExchange(t, srv, true, nil)
				var result *[]*OrderActionResponse
				err := ex.sendWebsocketRequest(t.Context(), privateConnection, placeOrderEPL, "order", []PlaceOrderRequest{}, result)
				if tc.err != nil {
					assert.ErrorIs(t, err, tc.err, "a typed nil result should report the reply's outcome")
					return
				}
				data, marshalErr := json.Marshal(tc.data)
				require.NoError(t, marshalErr, "the reply's data must marshal")
				decodeErr := json.Unmarshal(data, result)
				require.Error(t, decodeErr, "the reply's data must not decode into a typed nil result")
				assert.EqualError(t, err, decodeErr.Error(), "sendWebsocketRequest should return the decoder's error for a typed nil result")
			})
		}
	})
}

type mockHasError struct {
	err error
}

func (m *mockHasError) Error() error {
	return m.err
}

func TestParseWebsocketResponseErrors(t *testing.T) {
	t.Parallel()

	require.Panics(t, func() { _ = parseWebsocketResponseErrors(123, nil) }, "result must be a pointer")
	require.Panics(t, func() { _ = parseWebsocketResponseErrors(&mockHasError{}, nil) }, "result must be a slice")

	t.Run("no result", func(t *testing.T) {
		t.Parallel()
		require.ErrorIs(t, parseWebsocketResponseErrors(nil, errOperationFailed), errOperationFailed, "a request wanting no result must keep the reply's error")
	})
	t.Run("typed nil result", func(t *testing.T) {
		t.Parallel()
		require.ErrorIs(t, parseWebsocketResponseErrors((*[]*mockHasError)(nil), errOperationFailed), errOperationFailed, "a typed nil result must keep the reply's error")
	})

	var emptySlice []*mockHasError
	require.NoError(t, parseWebsocketResponseErrors(&emptySlice, nil), "an empty reply without an error must not error")
	require.ErrorIs(t, parseWebsocketResponseErrors(&emptySlice, errOperationFailed), errOperationFailed, "the reply's error must be kept")

	err1 := errors.New("error 1")
	err2 := errors.New("error 2")
	// A null row in a batch reply decodes to a nil element and is skipped.
	mockSlice := []*mockHasError{nil, {err: nil}, {err: err1}, {err: err2}}
	err := parseWebsocketResponseErrors(&mockSlice, errPartialSuccess)
	require.ErrorIs(t, err, errPartialSuccess, "the reply's error must be kept")
	require.ErrorIs(t, err, err1, "the first row error must be collected")
	require.ErrorIs(t, err, err2, "the second row error must be collected")
}

func TestSingleItem(t *testing.T) {
	t.Parallel()

	_, err := singleItem([]*any(nil))
	require.ErrorIs(t, err, common.ErrNoResponse, "an empty reply must be rejected")
	_, err = singleItem([]*mockHasError{{}, {}})
	require.ErrorIs(t, err, errMultipleItemsReturned, "a reply with more than one row must be rejected")
	_, err = singleItem([]*mockHasError{nil})
	require.ErrorIs(t, err, common.ErrInvalidResponse, "a null row must be rejected")

	got, err := singleItem([]*mockHasError{{}})
	require.NoError(t, err, "a single row must not error")
	require.NotNil(t, got, "the single row must be returned")
}

func TestWebsocketAPI(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	assert.Same(t, ex, ex.WebsocketAPI().e, "WebsocketAPI should operate on its exchange")
}

// subscriptionRecorderConnection records the subscription requests sent on it
// and answers each with what reply returns, or else acknowledges every argument
type subscriptionRecorderConnection struct {
	websocket.Connection
	subscriptions *subscription.Store
	reply         func(req *WebsocketSubscriptionRequest) ([][]byte, error)
	mu            sync.Mutex
	requests      []WebsocketSubscriptionRequest
}

// SendJSONMessage records a subscription request and delivers the replies to
// it, failing the send when reply errors
func (c *subscriptionRecorderConnection) SendJSONMessage(_ context.Context, _ request.EndpointLimit, payload any) error {
	req, ok := payload.(*WebsocketSubscriptionRequest)
	if !ok {
		return common.GetTypeAssertError("*WebsocketSubscriptionRequest", payload)
	}
	recorded := *req
	recorded.replies = nil
	c.mu.Lock()
	c.requests = append(c.requests, recorded)
	c.mu.Unlock()
	reply := acknowledgeArguments
	if c.reply != nil {
		reply = c.reply
	}
	replies, err := reply(req)
	if err != nil {
		return err
	}
	for _, r := range replies {
		req.deliver(r)
	}
	return nil
}

func (c *subscriptionRecorderConnection) Subscriptions() *subscription.Store { return c.subscriptions }

// Requests returns a snapshot of recorded subscription requests.
func (c *subscriptionRecorderConnection) Requests() []WebsocketSubscriptionRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.requests)
}

// boundedSynctest runs f through synctest.Test and fails the test should the
// bubble not end within a minute. It is for tests that wait for a loop or a
// retry to end: one that ran on could always have a goroutine to run or a timer
// to fire, and the bubble reports no deadlock while it does. A deadlock the
// bubble does report still panics and ends the test binary.
func boundedSynctest(t *testing.T, f func(*testing.T)) {
	t.Helper()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		synctest.Test(t, f)
	}()
	select {
	case <-ended:
	case <-time.After(time.Minute):
		require.FailNow(t, "the synctest bubble must end within a minute")
	}
}

// resubscribed returns a condition holding once conn has recorded one recovery's unsubscribe and subscribe requests,
// still holds each of subs, tracked by the manager, and OKX has acknowledged the recovery
func resubscribed(ex *Exchange, conn *subscriptionRecorderConnection, subs ...*subscription.Subscription) func() bool {
	return func() bool {
		if len(conn.Requests()) != 2 {
			return false
		}
		tracked, held := ex.trackedSubscriptions(), conn.Subscriptions().List()
		for _, s := range subs {
			if !tracked[s] || !slices.Contains(held, s) {
				return false
			}
		}
		return !recoveryUnderWay(ex, conn)
	}
}

// recoveryUnderWay returns whether a recovery of an argument on conn is under way or waits to be tried again
func recoveryUnderWay(ex *Exchange, conn websocket.Connection) bool {
	ex.orderBookStates.mu.Lock()
	defer ex.orderBookStates.mu.Unlock()
	for k, r := range ex.orderBookStates.recoveries {
		if k.conn == conn && r.acknowledged.IsZero() {
			return true
		}
	}
	return false
}

// operationUnderWay returns whether an operation holds or awaits conn's turn
func operationUnderWay(ex *Exchange, conn websocket.Connection) bool {
	ex.subscriptionTurns.mu.Lock()
	defer ex.subscriptionTurns.mu.Unlock()
	return ex.subscriptionTurns.turns[conn] != nil
}

// acknowledgeArguments returns OKX's replies acknowledging each argument of a
// subscription request
func acknowledgeArguments(req *WebsocketSubscriptionRequest) ([][]byte, error) {
	replies := make([][]byte, len(req.Arguments))
	for i := range req.Arguments {
		arg, err := json.Marshal(&req.Arguments[i])
		if err != nil {
			return nil, err
		}
		replies[i] = []byte(`{"id":"` + req.ID + `","event":"` + req.Operation + `","arg":` + string(arg) + `,"connId":"a4d3ae55"}`)
	}
	return replies, nil
}

// rejectArguments returns a subscriptionRecorderConnection reply rejecting the
// arguments at indexes with OKX's error for a channel which does not exist, and
// acknowledging the others
func rejectArguments(indexes ...int) func(*WebsocketSubscriptionRequest) ([][]byte, error) {
	return func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
		replies, err := acknowledgeArguments(req)
		if err != nil {
			return nil, err
		}
		for _, i := range indexes {
			replies[i] = []byte(`{"event":"error","msg":"Subscribe failed, wrong URL or channel doesn't exist.","code":"60018","connId":"a4d3ae55","id":"` + req.ID + `"}`)
		}
		return replies, nil
	}
}

func TestSubscriptionRecorderConnectionRequests(t *testing.T) {
	t.Parallel()

	conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
	req := &WebsocketSubscriptionRequest{ID: "1512", Operation: operationSubscribe, Arguments: []SubscriptionArgument{{Channel: channelTickers, InstrumentID: mainPair}}, replies: make(chan []byte, 2)}
	require.NoError(t, conn.SendJSONMessage(t.Context(), 0, req), "SendJSONMessage must not error")
	require.Len(t, req.replies, 1, "SendJSONMessage must deliver a reply for each argument")
	assert.JSONEq(t, `{"id":"1512","event":"subscribe","arg":{"channel":"tickers","instId":"BTC-USDT"},"connId":"a4d3ae55"}`, string(<-req.replies), "each argument should be acknowledged as OKX does")

	requests := conn.Requests()
	require.Equal(t, []WebsocketSubscriptionRequest{{ID: "1512", Operation: operationSubscribe, Arguments: req.Arguments}}, requests, "Requests must return the recorded request without its replies")
	requests[0].Operation = operationUnsubscribe
	require.Equal(t, operationSubscribe, conn.Requests()[0].Operation, "Requests must return an independent slice")

	conn.reply = func(*WebsocketSubscriptionRequest) ([][]byte, error) { return nil, errWebsocketRequestRejected }
	require.ErrorIs(t, conn.SendJSONMessage(t.Context(), 0, req), errWebsocketRequestRejected, "a reply's error must fail the send")
	assert.Empty(t, req.replies, "a failed send should deliver nothing")

	require.ErrorIs(t, conn.SendJSONMessage(t.Context(), 0, *req), common.ErrTypeAssertFailure, "a payload other than a subscription request must be refused")
	assert.Len(t, conn.Requests(), 2, "a refused payload should not be recorded")
}

func TestSubscribe(t *testing.T) {
	t.Parallel()

	t.Run("sends one request and tracks the acknowledged subscription", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		sub := &subscription.Subscription{Channel: channelTickers, Asset: asset.PerpetualSwap, Pairs: currency.Pairs{perpetualSwapPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT-SWAP"}`}
		require.NoError(t, ex.Subscribe(t.Context(), conn, subscription.List{sub}), "Subscribe must not error")
		requests := conn.Requests()
		require.Len(t, requests, 1, "Subscribe must send one request")
		assert.Len(t, requests[0].ID, 32, "the request should carry an ID of OKX's maximum length for its replies to echo")
		assert.Equal(t, []WebsocketSubscriptionRequest{{ID: requests[0].ID, Operation: operationSubscribe, Arguments: []SubscriptionArgument{{Channel: channelTickers, InstrumentID: perpetualSwapPair}}, subs: subscription.List{sub}}}, requests, "Subscribe should send one subscribe request")
		assert.NotNil(t, ex.Websocket.GetSubscription(sub), "Subscribe should track the subscription")
	})

	t.Run("replies routed over a connection decide what is tracked", func(t *testing.T) {
		t.Parallel()
		srv := &websocketTestServer{reject: func(_, _ string, arg json.RawMessage) string {
			if strings.Contains(string(arg), `"ETH-USDT"`) {
				return "60018"
			}
			return ""
		}}
		ex := newWebsocketTestExchange(t, srv, false, nil)
		conn, err := ex.Websocket.GetConnection(publicConnection)
		require.NoError(t, err, "GetConnection must not error")
		accepted := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT"}`}
		rejected := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewPairWithDelimiter("ETH", "USDT", currency.DashDelimiter)}, QualifiedChannel: `{"channel":"tickers","instId":"ETH-USDT"}`}
		err = ex.Subscribe(t.Context(), conn, subscription.List{accepted, rejected})
		require.ErrorIs(t, err, errSubscriptionNotAcknowledged, "Subscribe must report the rejected subscription")
		require.ErrorIs(t, err, errWebsocketRequestRejected, "Subscribe must report OKX's rejection")
		assert.ErrorContains(t, err, `subscribe {"channel":"tickers","instId":"ETH-USDT"}`, "the error should name the rejected argument")
		assert.ErrorContains(t, err, `code "60018"`, "the error should carry OKX's code")
		assert.Same(t, accepted, ex.Websocket.GetSubscription(accepted), "the acknowledged subscription should be tracked")
		assert.Equal(t, subscription.SubscribedState, accepted.State(), "the acknowledged subscription should be subscribed")
		assert.Nil(t, ex.Websocket.GetSubscription(rejected), "the rejected subscription should not be tracked")
		frames := srv.requests(operationSubscribe)
		require.Len(t, frames, 1, "Subscribe must send one request")
		assert.JSONEq(t, `[{"channel":"tickers","instId":"BTC-USDT"},{"channel":"tickers","instId":"ETH-USDT"}]`, string(frames[0].arguments), "both arguments should be sent in one request")
	})

	t.Run("an expanded argument naming an instrument type its channel does not take is not sent", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		markets := &subscription.Subscription{Channel: channelEventContractMarkets, QualifiedChannel: `{"channel":"event-contract-markets","instType":"SPOT"}`}
		require.ErrorIs(t, ex.Subscribe(t.Context(), conn, subscription.List{markets}), errSubscriptionParameter, "Subscribe must refuse the instrument type OKX does not take")
		assert.Empty(t, conn.Requests(), "the refused argument should not be sent")
		assert.Nil(t, ex.Websocket.GetSubscription(markets), "the refused subscription should not be tracked")
	})
}

func TestUnsubscribe(t *testing.T) {
	t.Parallel()

	t.Run("sends one request and stops tracking the acknowledged subscription", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		sub := &subscription.Subscription{Channel: channelTickers, Asset: asset.PerpetualSwap, Pairs: currency.Pairs{perpetualSwapPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT-SWAP"}`}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, ex.Unsubscribe(t.Context(), conn, subscription.List{sub}), "Unsubscribe must not error")
		requests := conn.Requests()
		require.Len(t, requests, 1, "Unsubscribe must send one request")
		assert.NotEmpty(t, requests[0].ID, "the request should carry an ID for its replies to echo")
		assert.Equal(t, []WebsocketSubscriptionRequest{{ID: requests[0].ID, Operation: operationUnsubscribe, Arguments: []SubscriptionArgument{{Channel: channelTickers, InstrumentID: perpetualSwapPair}}, subs: subscription.List{sub}}}, requests, "Unsubscribe should send one unsubscribe request")
		assert.Nil(t, ex.Websocket.GetSubscription(sub), "Unsubscribe should stop tracking the subscription")
	})

	t.Run("forgets the order book its last subscription kept", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		books := &subscription.Subscription{Channel: channelOrderBooks, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"books","instId":"BTC-USDT"}`}
		books5 := &subscription.Subscription{Channel: channelOrderBooks5, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"books5","instId":"BTC-USDT"}`}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, books, books5), "AddSuccessfulSubscriptions must not error")
		ex.orderBookStates.load(mainPair.String(), channelOrderBooks, books.QualifiedChannel)
		ex.orderBookStates.unlock(mainPair.String(), ex.orderBookStates.lock(mainPair.String()))
		require.NoError(t, ex.Unsubscribe(t.Context(), conn, subscription.List{books}), "Unsubscribe must not error")
		assert.Equal(t, map[string]string{mainPair.String(): channelOrderBooks}, ex.orderBookStates.sources, "a book another subscription keeps should stay loaded")
		require.NoError(t, ex.Unsubscribe(t.Context(), conn, subscription.List{books5}), "Unsubscribe must not error")
		assert.Empty(t, ex.orderBookStates.sources, "Unsubscribe should forget the book its last subscription kept")
		assert.Empty(t, ex.orderBookStates.locks, "Unsubscribe should forget the lock of the book its last subscription kept")
	})

	t.Run("an unacknowledged unsubscription stays tracked", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: rejectArguments(0)}
		sub := &subscription.Subscription{Channel: channelTickers, Asset: asset.PerpetualSwap, Pairs: currency.Pairs{perpetualSwapPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT-SWAP"}`}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
		err := ex.Unsubscribe(t.Context(), conn, subscription.List{sub})
		require.ErrorIs(t, err, errSubscriptionNotAcknowledged, "Unsubscribe must report the unsubscription OKX refused")
		require.ErrorIs(t, err, errWebsocketRequestRejected, "Unsubscribe must report OKX's rejection")
		assert.Same(t, sub, ex.Websocket.GetSubscription(sub), "a subscription OKX did not unsubscribe should stay tracked")
		assert.Equal(t, subscription.SubscribedState, sub.State(), "a subscription OKX did not unsubscribe should stay subscribed")
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("live only: the mocked connections are covered above")
		}
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}}}
		t.Cleanup(func() {
			if err := ex.Websocket.Shutdown(); err != nil {
				assert.ErrorIs(t, err, websocket.ErrNotConnected, "Shutdown should not error")
			}
		})
		require.NoError(t, ex.Websocket.Connect(context.Background()), "Connect must not error")
		subs := ex.Websocket.GetSubscriptions()
		require.Len(t, subs, 1, "the ticker subscription must be tracked")
		conn, err := ex.Websocket.GetConnection(publicConnection)
		require.NoError(t, err, "GetConnection must not error")
		require.NoError(t, ex.Unsubscribe(t.Context(), conn, subs), "Unsubscribe must not error")
		assert.Empty(t, ex.Websocket.GetSubscriptions(), "the acknowledged unsubscription should stop tracking the subscription")
	})
}

func TestHandleSubscription(t *testing.T) {
	t.Parallel()
	for _, channel := range []string{channelInstruments, channelLiquidationOrders, channelOrders, subscription.MyOrdersChannel} {
		for _, batch := range []bool{false, true} {
			for _, withPairs := range []bool{false, true} {
				for _, first := range []asset.Item{asset.Spot, asset.Margin} {
					t.Run(fmt.Sprintf("%s/batch=%t/pairs=%t/first=%s", channel, batch, withPairs, first), func(t *testing.T) {
						t.Parallel()
						tracked := new(Exchange)
						require.NoError(t, testexch.Setup(tracked), "exchange must initialise")
						second := asset.Margin
						if first == asset.Margin {
							second = asset.Spot
						}
						name, err := channelName(&subscription.Subscription{Channel: channel}, first)
						require.NoError(t, err, "channelName must not error")
						var subs subscription.List
						for _, a := range []asset.Item{first, second} {
							sub := &subscription.Subscription{
								Channel: channel, Asset: a,
								QualifiedChannel: fmt.Sprintf(`{"channel":%q,"instType":%q}`, name, GetInstrumentTypeFromAssetItem(a)),
							}
							if withPairs {
								sub.Pairs = currency.Pairs{currency.NewBTCUSDT()}
							}
							subs = append(subs, sub)
						}
						conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
						for _, operation := range []string{operationSubscribe, operationUnsubscribe} {
							before := len(conn.Requests())
							if batch {
								require.NoError(t, tracked.handleSubscription(t.Context(), conn, operation, subs), "both assets must be sent together")
							} else {
								for _, sub := range subs {
									require.NoError(t, tracked.handleSubscription(t.Context(), conn, operation, subscription.List{sub}), "each asset must be sent independently")
								}
							}
							var arguments []SubscriptionArgument
							for _, req := range conn.Requests()[before:] {
								require.Equal(t, operation, req.Operation, "outbound operation must match")
								arguments = append(arguments, req.Arguments...)
							}
							require.Equal(t, []SubscriptionArgument{
								{Channel: name, InstrumentType: GetInstrumentTypeFromAssetItem(first)},
								{Channel: name, InstrumentType: GetInstrumentTypeFromAssetItem(second)},
							}, arguments, "outbound requests must retain both instrument types")
							for _, sub := range subs {
								if operation == operationSubscribe {
									require.NotNil(t, tracked.Websocket.GetSubscription(sub), "sent subscriptions must be tracked")
								} else {
									require.Nil(t, tracked.Websocket.GetSubscription(sub), "unsubscribed assets must be removed")
								}
							}
						}
					})
				}
			}
		}
	}

	t.Run("replies", func(t *testing.T) {
		t.Parallel()
		const swapTickers = `{"channel":"tickers","instId":"BTC-USDT-SWAP"}`
		reply := func(event, arg string) func(*WebsocketSubscriptionRequest) ([][]byte, error) {
			return func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
				return [][]byte{[]byte(`{"id":"` + req.ID + `","event":"` + event + `","arg":` + arg + `,"connId":"a4d3ae55"}`)}, nil
			}
		}
		for _, tc := range []struct {
			name    string
			sub     *subscription.Subscription
			reply   func(*WebsocketSubscriptionRequest) ([][]byte, error)
			expErrs []error
			expWait time.Duration
		}{
			{
				name:  "acknowledgement",
				sub:   &subscription.Subscription{Channel: channelTickers, Asset: asset.PerpetualSwap, Pairs: currency.Pairs{perpetualSwapPair}, QualifiedChannel: swapTickers},
				reply: reply(operationSubscribe, swapTickers),
			},
			{
				name:  "acknowledgement without the configuration or user ID",
				sub:   &subscription.Subscription{Channel: channelAccount, QualifiedChannel: `{"channel":"account","extraParams":"{\"updateInterval\":\"0\"}"}`},
				reply: reply(operationSubscribe, `{"channel":"account","uid":"44*********584"}`),
			},
			{
				name:    "rejection",
				sub:     &subscription.Subscription{Channel: channelTickers, Asset: asset.PerpetualSwap, Pairs: currency.Pairs{perpetualSwapPair}, QualifiedChannel: swapTickers},
				reply:   rejectArguments(0),
				expErrs: []error{errSubscriptionNotAcknowledged, errWebsocketRequestRejected},
			},
			{
				name:    "no reply within the response limit",
				sub:     &subscription.Subscription{Channel: channelTickers, Asset: asset.PerpetualSwap, Pairs: currency.Pairs{perpetualSwapPair}, QualifiedChannel: swapTickers},
				reply:   func(*WebsocketSubscriptionRequest) ([][]byte, error) { return nil, nil },
				expErrs: []error{errSubscriptionNotAcknowledged, websocket.ErrSignatureTimeout},
				expWait: websocketResponseMaxLimit,
			},
			{
				name:    "a request which cannot be sent",
				sub:     &subscription.Subscription{Channel: channelTickers, Asset: asset.PerpetualSwap, Pairs: currency.Pairs{perpetualSwapPair}, QualifiedChannel: swapTickers},
				reply:   func(*WebsocketSubscriptionRequest) ([][]byte, error) { return nil, common.ErrFatal },
				expErrs: []error{errSubscriptionNotAcknowledged, common.ErrFatal},
			},
			{
				name:    "acknowledgement of another argument",
				sub:     &subscription.Subscription{Channel: channelTickers, Asset: asset.PerpetualSwap, Pairs: currency.Pairs{perpetualSwapPair}, QualifiedChannel: swapTickers},
				reply:   reply(operationSubscribe, `{"channel":"tickers","instId":"ETH-USDT-SWAP"}`),
				expErrs: []error{errSubscriptionNotAcknowledged},
			},
			{
				name:    "another operation's event",
				sub:     &subscription.Subscription{Channel: channelTickers, Asset: asset.PerpetualSwap, Pairs: currency.Pairs{perpetualSwapPair}, QualifiedChannel: swapTickers},
				reply:   reply(operationUnsubscribe, swapTickers),
				expErrs: []error{errSubscriptionNotAcknowledged},
			},
			{
				name: "a reply which does not decode",
				sub:  &subscription.Subscription{Channel: channelTickers, Asset: asset.PerpetualSwap, Pairs: currency.Pairs{perpetualSwapPair}, QualifiedChannel: swapTickers},
				reply: func(*WebsocketSubscriptionRequest) ([][]byte, error) {
					return [][]byte{[]byte(`{"event":`)}, nil
				},
				expErrs: []error{errSubscriptionNotAcknowledged},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				boundedSynctest(t, func(t *testing.T) { //nolint:thelper // A test the helper runs, not a helper
					conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: tc.reply}
					start := time.Now()
					err := ex.handleSubscription(t.Context(), conn, operationSubscribe, subscription.List{tc.sub})
					assert.Equal(t, tc.expWait, time.Since(start), "handleSubscription should wait for a missing reply for the response limit alone")
					require.Len(t, conn.Requests(), 1, "handleSubscription must send one request")
					if len(tc.expErrs) == 0 {
						require.NoError(t, err, "handleSubscription must not error")
						assert.Same(t, tc.sub, ex.Websocket.GetSubscription(tc.sub), "an acknowledged subscription should be tracked")
						return
					}
					for _, expErr := range tc.expErrs {
						require.ErrorIs(t, err, expErr, "handleSubscription must report the subscription OKX did not acknowledge")
					}
					assert.Nil(t, ex.Websocket.GetSubscription(tc.sub), "an unacknowledged subscription should not be tracked")
				})
			})
		}
	})

	t.Run("only acknowledged arguments are tracked", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: rejectArguments(1)}
		accepted := &subscription.Subscription{Channel: channelTickers, Asset: asset.PerpetualSwap, Pairs: currency.Pairs{perpetualSwapPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT-SWAP"}`}
		rejected := &subscription.Subscription{Channel: channelTickers, Asset: asset.PerpetualSwap, Pairs: currency.Pairs{currency.NewPairWithDelimiter("ETH", "USDT-SWAP", currency.DashDelimiter)}, QualifiedChannel: `{"channel":"tickers","instId":"ETH-USDT-SWAP"}`}
		err := ex.handleSubscription(t.Context(), conn, operationSubscribe, subscription.List{accepted, rejected})
		require.ErrorIs(t, err, errSubscriptionNotAcknowledged, "handleSubscription must report the rejected subscription")
		require.ErrorIs(t, err, errWebsocketRequestRejected, "handleSubscription must report OKX's rejection")
		assert.ErrorContains(t, err, `subscribe {"channel":"tickers","instId":"ETH-USDT-SWAP"}`, "the error should name the rejected argument")
		assert.NotContains(t, err.Error(), "BTC-USDT-SWAP", "the error should not name the acknowledged argument")
		assert.Len(t, conn.Requests(), 1, "both subscriptions should be sent in one request")
		assert.Same(t, accepted, ex.Websocket.GetSubscription(accepted), "the acknowledged subscription should be tracked")
		assert.Nil(t, ex.Websocket.GetSubscription(rejected), "the rejected subscription should not be tracked")
	})

	t.Run("an unsubscription OKX leaves unanswered keeps its subscription tracked and serving no argument until a later request for it is answered", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		const btcUSDTTickers = `{"channel":"tickers","instId":"BTC-USDT"}`
		spot := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: btcUSDTTickers}
		margin := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, QualifiedChannel: btcUSDTTickers}
		boundedSynctest(t, func(t *testing.T) { //nolint:thelper // A test the helper runs, not a helper
			answering := false
			conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
				if !answering {
					return nil, nil
				}
				return acknowledgeArguments(req)
			}}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, spot), "AddSuccessfulSubscriptions must not error")
			require.NoError(t, conn.subscriptions.Add(spot), "the connection must hold the spot subscription")
			err := ex.handleSubscription(t.Context(), conn, operationUnsubscribe, subscription.List{spot})
			require.ErrorIs(t, err, websocket.ErrSignatureTimeout, "handleSubscription must report the unanswered request")
			assert.Same(t, spot, ex.Websocket.GetSubscription(spot), "a subscription whose unsubscription OKX left unanswered should stay tracked")
			answering = true
			require.NoError(t, ex.handleSubscription(t.Context(), conn, operationSubscribe, subscription.List{margin}), "handleSubscription must not error")
			require.Len(t, conn.Requests(), 2, "the argument of a subscription whose unsubscription OKX left unanswered must be subscribed again")
			assert.Equal(t, operationSubscribe, conn.Requests()[1].Operation, "the argument should be subscribed again")
			require.NoError(t, conn.subscriptions.Add(margin), "the connection must hold the margin subscription")
			require.NoError(t, ex.handleSubscription(t.Context(), conn, operationUnsubscribe, subscription.List{spot}), "handleSubscription must not error")
			assert.Len(t, conn.Requests(), 2, "the argument the subscription subscribed again keeps should not be unsubscribed")
			assert.Nil(t, ex.Websocket.GetSubscription(spot), "the subscription should no longer be tracked once its unsubscription is answered")
			assert.Empty(t, ex.subscriptionRequests.unanswered, "nothing should stay recorded as unanswered once a later request is answered")
		})
	})

	t.Run("an unanswered unsubscription records its argument however the subscription it stands for is given", func(t *testing.T) {
		t.Parallel()
		const btcUSDTTickers = `{"channel":"tickers","instId":"BTC-USDT"}`
		for name, standIn := range map[string]func(*subscription.Subscription) *subscription.Subscription{
			"the subscription the connection holds": func(s *subscription.Subscription) *subscription.Subscription { return s },
			"a copy of it":                          (*subscription.Subscription).Clone,
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				spot := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: btcUSDTTickers}
				margin := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, QualifiedChannel: btcUSDTTickers}
				boundedSynctest(t, func(t *testing.T) { //nolint:thelper // A test the helper runs, not a helper
					answering := false
					conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
						if !answering {
							return nil, nil
						}
						return acknowledgeArguments(req)
					}}
					require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, spot), "AddSuccessfulSubscriptions must not error")
					require.NoError(t, conn.subscriptions.Add(spot), "the connection must hold the spot subscription")
					err := ex.handleSubscription(t.Context(), conn, operationUnsubscribe, subscription.List{standIn(spot)})
					require.ErrorIs(t, err, websocket.ErrSignatureTimeout, "handleSubscription must report the unanswered request")
					require.Len(t, conn.Requests(), 1, "the argument must be unsubscribed")
					assert.Same(t, spot, ex.Websocket.GetSubscription(spot), "the subscription whose unsubscription OKX left unanswered should stay tracked")
					answering = true
					require.NoError(t, ex.handleSubscription(t.Context(), conn, operationSubscribe, subscription.List{margin}), "handleSubscription must not error")
					require.Len(t, conn.Requests(), 2, "an argument OKX may have ended must be subscribed again")
					assert.Equal(t, operationSubscribe, conn.Requests()[1].Operation, "the argument should be subscribed again")
				})
			})
		}
	})

	t.Run("an argument OKX answers a later request for serves every subscription the connection holds with it", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		const btcUSDTTickers = `{"channel":"tickers","instId":"BTC-USDT"}`
		original := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: btcUSDTTickers}
		replacement := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: btcUSDTTickers}
		replacement.SetKey("replacement")
		boundedSynctest(t, func(t *testing.T) { //nolint:thelper // A test the helper runs, not a helper
			answering := false
			conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
				if !answering {
					return nil, nil
				}
				return acknowledgeArguments(req)
			}}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, original), "AddSuccessfulSubscriptions must not error")
			require.NoError(t, conn.subscriptions.Add(original), "the connection must hold the original subscription")
			err := ex.handleSubscription(t.Context(), conn, operationUnsubscribe, subscription.List{original})
			require.ErrorIs(t, err, websocket.ErrSignatureTimeout, "handleSubscription must report the unanswered request")
			answering = true
			require.NoError(t, ex.handleSubscription(t.Context(), conn, operationSubscribe, subscription.List{replacement}), "handleSubscription must not error")
			require.Len(t, conn.Requests(), 2, "the replacement's argument must be subscribed again")
			require.NoError(t, conn.subscriptions.Add(replacement), "the connection must hold the replacement")
			require.NoError(t, ex.handleSubscription(t.Context(), conn, operationUnsubscribe, subscription.List{replacement}), "handleSubscription must not error")
			assert.Len(t, conn.Requests(), 2, "the argument the original subscription keeps should not be unsubscribed")
			assert.Same(t, original, ex.Websocket.GetSubscription(original), "the original subscription should stay tracked")
			assert.Nil(t, ex.Websocket.GetSubscription(replacement), "the replacement should no longer be tracked")
		})
	})

	t.Run("an unsubscription OKX leaves unanswered on one connection leaves its argument serving on another", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		const btcUSDTTickers = `{"channel":"tickers","instId":"BTC-USDT"}`
		spot := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: btcUSDTTickers}
		margin := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, QualifiedChannel: btcUSDTTickers}
		boundedSynctest(t, func(t *testing.T) { //nolint:thelper // A test the helper runs, not a helper
			unanswering := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: func(*WebsocketSubscriptionRequest) ([][]byte, error) { return nil, nil }}
			answering := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: acknowledgeArguments}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(answering, spot), "AddSuccessfulSubscriptions must not error")
			for _, c := range []*subscriptionRecorderConnection{unanswering, answering} {
				require.NoError(t, c.subscriptions.Add(spot), "each connection must hold the spot subscription")
			}
			err := ex.handleSubscription(t.Context(), unanswering, operationUnsubscribe, subscription.List{spot})
			require.ErrorIs(t, err, websocket.ErrSignatureTimeout, "handleSubscription must report the unanswered request")
			require.NoError(t, ex.handleSubscription(t.Context(), answering, operationSubscribe, subscription.List{margin}), "handleSubscription must not error")
			assert.Empty(t, answering.Requests(), "the argument the other connection keeps subscribed should not be subscribed again")
			assert.Same(t, margin, ex.Websocket.GetSubscription(margin), "the subscription the other connection serves should be tracked")
		})
	})

	t.Run("spot and margin follow their shared argument", func(t *testing.T) {
		t.Parallel()
		for _, rejected := range []bool{false, true} {
			t.Run(fmt.Sprintf("rejected=%t", rejected), func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
				if rejected {
					conn.reply = rejectArguments(0)
				}
				spot := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT"}`}
				margin := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, QualifiedChannel: spot.QualifiedChannel}
				err := ex.handleSubscription(t.Context(), conn, operationSubscribe, subscription.List{spot, margin})
				requests := conn.Requests()
				require.Len(t, requests, 1, "handleSubscription must send one request")
				require.Equal(t, []SubscriptionArgument{{Channel: channelTickers, InstrumentID: mainPair}}, requests[0].Arguments, "spot and margin must share one argument")
				for _, sub := range []*subscription.Subscription{spot, margin} {
					if rejected {
						assert.Nilf(t, ex.Websocket.GetSubscription(sub), "the %s subscription should not be tracked when its argument is rejected", sub.Asset)
					} else {
						assert.Samef(t, sub, ex.Websocket.GetSubscription(sub), "the %s subscription should be tracked when its argument is acknowledged", sub.Asset)
					}
				}
				if rejected {
					require.ErrorIs(t, err, errSubscriptionNotAcknowledged, "handleSubscription must report both subscriptions")
					return
				}
				require.NoError(t, err, "handleSubscription must not error")
			})
		}
	})

	t.Run("an equivalent of a tracked subscription needs no request", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		spot := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT"}`}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, spot), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.Subscriptions().Add(spot), "the connection must hold the spot subscription")
		margin := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, QualifiedChannel: spot.QualifiedChannel}
		require.NoError(t, ex.handleSubscription(t.Context(), conn, operationSubscribe, subscription.List{margin}), "handleSubscription must not error")
		assert.Empty(t, conn.Requests(), "a subscription sharing a tracked equivalent's should not be sent")
		assert.Same(t, margin, ex.Websocket.GetSubscription(margin), "a subscription sharing a tracked equivalent's should be tracked")
	})

	t.Run("replies received within the response limit decide their arguments", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		tickers := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT"}`}
		trades := &subscription.Subscription{Channel: subscription.AllTradesChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"trades","instId":"BTC-USDT"}`}
		books := &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"books","instId":"BTC-USDT"}`}
		boundedSynctest(t, func(t *testing.T) { //nolint:thelper // A test the helper runs, not a helper
			conn := dialWebsocketTestServer(t, ex, publicConnection, func(id, operation string, arguments []json.RawMessage) []string {
				return []string{subscriptionReply(id, operation, arguments[0]), `{"id":"` + id + `","event":"error","code":"60012","msg":"Invalid request","connId":"a4d3ae55"}`}
			})
			start := time.Now()
			err := ex.handleSubscription(t.Context(), conn, operationSubscribe, subscription.List{tickers, trades, books})
			assert.Equal(t, ex.WebsocketResponseMaxLimit, time.Since(start), "the missing reply should be awaited for the response limit")
			require.ErrorIs(t, err, errSubscriptionNotAcknowledged, "the arguments without an acknowledgement must be reported")
			require.ErrorIs(t, err, errWebsocketRequestRejected, "the rejection received must be reported")
			require.ErrorIs(t, err, websocket.ErrSignatureTimeout, "the missing reply must be reported")
			assert.ErrorContains(t, err, `subscribe {"channel":"trades","instId":"BTC-USDT"}, {"channel":"books","instId":"BTC-USDT"}`, "the error should name the arguments without an acknowledgement")
			assert.ErrorContains(t, err, `code "60012"`, "the error should carry the rejection's code")
			assert.Same(t, tickers, ex.Websocket.GetSubscription(tickers), "the acknowledged subscription should be tracked")
			assert.Nil(t, ex.Websocket.GetSubscription(trades), "the rejected subscription should not be tracked")
			assert.Nil(t, ex.Websocket.GetSubscription(books), "the unanswered subscription should not be tracked")
		})
	})

	t.Run("arguments acknowledged alike are sent in separate requests", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		account := &subscription.Subscription{Channel: subscription.MyAccountChannel, Params: map[string]any{"ccy": "USDT"}, QualifiedChannel: `{"channel":"account","ccy":"USDT"}`}
		configured := &subscription.Subscription{Channel: channelAccount, Params: map[string]any{"ccy": "USDT", "extraParams": `{"updateInterval":"0"}`}, QualifiedChannel: `{"channel":"account","ccy":"USDT","extraParams":"{\"updateInterval\":\"0\"}"}`}
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
			replies := make([][]byte, len(req.Arguments))
			for i := range req.Arguments {
				replies[i] = []byte(`{"id":"` + req.ID + `","event":"subscribe","arg":{"channel":"account","ccy":"USDT"},"connId":"a4d3ae55"}`)
				if req.Arguments[i].ExtraParams != "" {
					replies[i] = []byte(`{"id":"` + req.ID + `","event":"error","code":"60012","msg":"Invalid request","connId":"a4d3ae55"}`)
				}
			}
			return replies, nil
		}}
		err := ex.handleSubscription(t.Context(), conn, operationSubscribe, subscription.List{account, configured})
		require.ErrorIs(t, err, errSubscriptionNotAcknowledged, "the rejected configuration must be reported")
		require.ErrorIs(t, err, errWebsocketRequestRejected, "OKX's rejection must be reported")
		sent := make([][]SubscriptionArgument, 0, len(conn.Requests()))
		for _, req := range conn.Requests() {
			sent = append(sent, req.Arguments)
		}
		exp := [][]SubscriptionArgument{
			{{Channel: channelAccount, Currency: currency.USDT}},
			{{Channel: channelAccount, Currency: currency.USDT, ExtraParams: `{"updateInterval":"0"}`}},
		}
		assert.Equal(t, exp, sent, "each configuration should be sent in a request of its own")
		assert.Same(t, account, ex.Websocket.GetSubscription(account), "the acknowledged configuration should be tracked")
		assert.Nil(t, ex.Websocket.GetSubscription(configured), "the rejected configuration should not be tracked")
	})

	t.Run("an argument a subscription on the connection keeps is not unsubscribed", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		spot := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT"}`}
		margin := &subscription.Subscription{Channel: channelTickers, Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, QualifiedChannel: spot.QualifiedChannel}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, spot, margin), "AddSuccessfulSubscriptions must not error")
		for _, s := range []*subscription.Subscription{spot, margin} {
			require.NoError(t, conn.Subscriptions().Add(s), "the connection must hold both subscriptions")
		}
		require.NoError(t, ex.handleSubscription(t.Context(), conn, operationUnsubscribe, subscription.List{spot}), "handleSubscription must not error")
		assert.Empty(t, conn.Requests(), "the argument the margin subscription keeps should not be unsubscribed")
		assert.Nil(t, ex.Websocket.GetSubscription(spot), "the spot subscription should no longer be tracked")
		assert.Same(t, margin, ex.Websocket.GetSubscription(margin), "the margin subscription should stay tracked")

		require.NoError(t, conn.Subscriptions().Remove(spot), "the connection must release the spot subscription")
		require.NoError(t, ex.handleSubscription(t.Context(), conn, operationUnsubscribe, subscription.List{margin}), "handleSubscription must not error")
		requests := conn.Requests()
		require.Len(t, requests, 1, "the last subscription to the argument must unsubscribe it")
		assert.Equal(t, []SubscriptionArgument{{Channel: channelTickers, InstrumentID: mainPair}}, requests[0].Arguments, "the shared argument should be unsubscribed")
		assert.Nil(t, ex.Websocket.GetSubscription(margin), "the margin subscription should no longer be tracked")
	})

	t.Run("the last subscription to an argument removed by an equivalent unsubscribes it", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}}}
		tracked, err := ex.generateSubscriptions(t.Context(), publicConnection)
		require.NoError(t, err, "generateSubscriptions must not error")
		require.Len(t, tracked, 1, "generateSubscriptions must generate the ticker subscription")
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, tracked[0]), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.Subscriptions().Add(tracked[0]), "the connection must hold the subscription")
		equivalent, err := ex.generateSubscriptions(t.Context(), publicConnection)
		require.NoError(t, err, "generateSubscriptions must not error")
		require.NotSame(t, tracked[0], equivalent[0], "the equivalent must be another subscription")
		require.NoError(t, ex.handleSubscription(t.Context(), conn, operationUnsubscribe, equivalent), "handleSubscription must not error")
		requests := conn.Requests()
		for i := range requests {
			requests[i].ID = ""
		}
		exp := []WebsocketSubscriptionRequest{{Operation: operationUnsubscribe, Arguments: []SubscriptionArgument{{Channel: channelTickers, InstrumentID: mainPair}}, subs: equivalent}}
		assert.Equal(t, exp, requests, "the argument should be unsubscribed once its last subscription goes")
		assert.Nil(t, ex.Websocket.GetSubscription(tracked[0]), "the subscription should no longer be tracked")
	})

	t.Run("a request at the frame limit reaches the peer whole", func(t *testing.T) {
		t.Parallel()
		ex := newPatientExchange(t)
		var mu sync.Mutex
		var frames []int
		srv, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mockws.WsMockUpgrader(t, w, r, func(_ testing.TB, msg []byte, c *gws.Conn) error {
				mu.Lock()
				frames = append(frames, len(msg))
				mu.Unlock()
				var req struct {
					ID        string            `json:"id"`
					Operation string            `json:"op"`
					Arguments []json.RawMessage `json:"args"`
				}
				if err := json.Unmarshal(msg, &req); err != nil {
					return err
				}
				if len(msg) > maxConnByteLen {
					return c.WriteMessage(gws.TextMessage, []byte(`{"id":"`+req.ID+`","event":"error","code":"60012","msg":"Invalid request","connId":"a4d3ae55"}`))
				}
				for _, arg := range req.Arguments {
					if err := c.WriteMessage(gws.TextMessage, []byte(subscriptionReply(req.ID, req.Operation, arg))); err != nil {
						return err
					}
				}
				return nil
			})
		}))
		conn, err := ex.Websocket.CreateTestConnection(privateConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		conn.SetURL("ws" + strings.TrimPrefix(srv.URL, "http"))
		require.NoError(t, conn.Dial(t.Context(), dialer, nil, nil), "Dial must not error")
		read := make(chan struct{})
		go func() {
			defer close(read)
			for {
				resp := conn.ReadMessage()
				if resp.Raw == nil {
					return
				}
				assert.NoError(t, ex.wsHandleData(t.Context(), conn, resp.Raw), "wsHandleData should not error")
			}
		}()
		t.Cleanup(func() {
			assert.NoError(t, conn.Shutdown(), "Shutdown should not error")
			select {
			case <-read:
			case <-time.After(time.Minute):
				assert.Fail(t, "the reader should stop once the connection closes")
			}
		})
		greeks, account := SubscriptionArgument{Channel: channelAccountGreeks}, SubscriptionArgument{Channel: channelAccount, ExtraParams: `{"updateInterval":"0"}`}
		encoded, err := json.Marshal(&WebsocketSubscriptionRequest{ID: ex.MessageID(), Operation: operationSubscribe, Arguments: []SubscriptionArgument{greeks, account}})
		require.NoError(t, err, "the request must encode")
		account.ExtraParams = `{"updateInterval":` + strings.Repeat(" ", maxConnByteLen-len(encoded)) + `"0"}`
		subs := make(subscription.List, 0, 2)
		for _, arg := range []SubscriptionArgument{greeks, account} {
			qualifiedChannel, err := json.Marshal(&arg)
			require.NoError(t, err, "the argument must encode")
			subs = append(subs, &subscription.Subscription{Channel: arg.Channel, QualifiedChannel: string(qualifiedChannel)})
		}
		require.NoError(t, ex.handleSubscription(t.Context(), conn, operationSubscribe, subs), "handleSubscription must not error")
		mu.Lock()
		defer mu.Unlock()
		require.NotEmpty(t, frames, "the peer must receive the subscriptions")
		for _, size := range frames {
			assert.LessOrEqual(t, size, maxConnByteLen, "each frame the peer receives should fit the frame limit")
		}
	})

	t.Run("returns without awaiting a push holding a book's lock and retires the book once the push ends", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(businessConnection, conn), "TrackTestConnection must not error")
		ex.orderBookStates.load(mainPair.String(), channelOrderBooks, "")
		held := ex.orderBookStates.lock(mainPair.String())
		candles := &subscription.Subscription{Channel: channelSpreadCandle + "1m", Asset: asset.Spread, QualifiedChannel: `{"channel":"sprd-candle1m","sprdId":"BTC-USDT_BTC-USDT-SWAP"}`}
		handled := make(chan error, 1)
		go func() {
			handled <- ex.handleSubscription(t.Context(), conn, operationSubscribe, subscription.List{candles})
		}()
		select {
		case err := <-handled:
			require.NoError(t, err, "handleSubscription must not error")
		case <-time.After(time.Minute):
			require.FailNow(t, "handleSubscription must return while a push holds a book's lock")
		}
		assert.NotNil(t, ex.Websocket.GetSubscription(candles), "the acknowledged subscription should be tracked")
		loaded := func() bool {
			ex.orderBookStates.mu.Lock()
			defer ex.orderBookStates.mu.Unlock()
			_, ok := ex.orderBookStates.sources[mainPair.String()]
			return ok
		}
		assert.True(t, loaded(), "the book a push holds should be left to a later retirement")
		ex.orderBookStates.unlock(mainPair.String(), held)
		assert.Eventually(t, func() bool { return !loaded() }, time.Minute, time.Millisecond, "the book no subscription keeps should be retired once the push ends")
	})

	t.Run("an operation decides once the outcomes of the one before it on the connection are tracked", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		spot := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT"}`}
		margin := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, QualifiedChannel: spot.QualifiedChannel}
		trades := &subscription.Subscription{Channel: subscription.AllTradesChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"trades","instId":"BTC-USDT"}`}
		synctest.Test(t, func(t *testing.T) {
			release := make(chan struct{})
			conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
				if req.Arguments[0].Channel == channelTrades {
					<-release
				}
				return acknowledgeArguments(req)
			}}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, spot, margin, trades), "AddSuccessfulSubscriptions must not error")
			for _, s := range []*subscription.Subscription{spot, margin, trades} {
				require.NoError(t, conn.Subscriptions().Add(s), "the connection must hold the subscriptions")
			}
			first, second := make(chan error, 1), make(chan error, 1)
			go func() {
				first <- ex.handleSubscription(t.Context(), conn, operationUnsubscribe, subscription.List{spot, trades})
			}()
			synctest.Wait()
			go func() {
				second <- ex.handleSubscription(t.Context(), conn, operationUnsubscribe, subscription.List{margin})
			}()
			synctest.Wait()
			require.Empty(t, second, "the second operation must await the first")
			close(release)
			require.NoError(t, <-first, "the first operation must not error")
			require.NoError(t, <-second, "the second operation must not error")
			requests := conn.Requests()
			sent := make([][]SubscriptionArgument, 0, len(requests))
			for _, req := range requests {
				sent = append(sent, req.Arguments)
			}
			exp := [][]SubscriptionArgument{{{Channel: channelTrades, InstrumentID: mainPair}}, {{Channel: channelTickers, InstrumentID: mainPair}}}
			assert.Equal(t, exp, sent, "the last subscription to the shared argument should unsubscribe it once the first operation's outcome is tracked")
			for _, s := range []*subscription.Subscription{spot, margin, trades} {
				assert.Nilf(t, ex.Websocket.GetSubscription(s), "the %s %s subscription should no longer be tracked", s.Asset, s.Channel)
			}
		})
	})

	t.Run("an ended context sends nothing", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		sub := &subscription.Subscription{Channel: channelTickers, Asset: asset.PerpetualSwap, Pairs: currency.Pairs{perpetualSwapPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT-SWAP"}`}
		require.ErrorIs(t, ex.handleSubscription(ctx, conn, operationSubscribe, subscription.List{sub}), context.Canceled, "handleSubscription must return the context's error")
		assert.Empty(t, conn.Requests(), "nothing should be sent once the context has ended")
		assert.Nil(t, ex.Websocket.GetSubscription(sub), "nothing should be tracked once the context has ended")
	})

	t.Run("a context which ends as a request is answered leaves the next unsent", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
			defer cancel()
			return acknowledgeArguments(req)
		}}
		// Arguments acknowledged alike are sent in separate requests
		sent := &subscription.Subscription{Channel: subscription.MyAccountChannel, Params: map[string]any{"ccy": "USDT"}, QualifiedChannel: `{"channel":"account","ccy":"USDT"}`}
		unsent := &subscription.Subscription{Channel: channelAccount, Params: map[string]any{"ccy": "USDT", "extraParams": `{"updateInterval":"0"}`}, QualifiedChannel: `{"channel":"account","ccy":"USDT","extraParams":"{\"updateInterval\":\"0\"}"}`}
		require.ErrorIs(t, ex.handleSubscription(ctx, conn, operationSubscribe, subscription.List{sent, unsent}), context.Canceled, "handleSubscription must return the context's error")
		assert.Len(t, conn.Requests(), 1, "the second request should not be sent once the context has ended")
		assert.Same(t, sent, ex.Websocket.GetSubscription(sent), "the acknowledged subscription should be tracked")
		assert.Nil(t, ex.Websocket.GetSubscription(unsent), "the unsent subscription should not be tracked")
	})

	t.Run("returns each error its requests meet", func(t *testing.T) {
		t.Parallel()
		tickers := func() *subscription.Subscription {
			return &subscription.Subscription{Channel: channelTickers, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT"}`}
		}
		books := func() *subscription.Subscription {
			return &subscription.Subscription{Channel: channelOrderBooks5, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: orderBookArgument(channelOrderBooks5, mainPair)}
		}
		// Arguments acknowledged alike are sent in separate requests
		account := &subscription.Subscription{Channel: subscription.MyAccountChannel, Params: map[string]any{"ccy": "USDT"}, QualifiedChannel: `{"channel":"account","ccy":"USDT"}`}
		configured := &subscription.Subscription{Channel: channelAccount, Params: map[string]any{"ccy": "USDT", "extraParams": `{"updateInterval":"0"}`}, QualifiedChannel: `{"channel":"account","ccy":"USDT","extraParams":"{\"updateInterval\":\"0\"}"}`}
		for _, tc := range []struct {
			name string
			// held is a subscription both stores already hold on the connection
			held    *subscription.Subscription
			subs    subscription.List
			refused bool
			// ended is a channel OKX ends as it answers, and cancelled is whether the context ends then
			ended     string
			cancelled bool
			expErrs   []error
		}{
			{name: "a refusal before the context ends", subs: subscription.List{account, configured}, refused: true, cancelled: true, expErrs: []error{errWebsocketRequestRejected, context.Canceled}},
			{name: "a refusal beside a subscription whose channel OKX ends", subs: subscription.List{books(), tickers()}, refused: true, ended: channelTickers, expErrs: []error{errWebsocketRequestRejected, errChannelConnectionLimit}},
			{name: "a refusal beside a duplicate of a subscription the connection holds", held: tickers(), subs: subscription.List{books(), tickers()}, refused: true, expErrs: []error{errWebsocketRequestRejected, subscription.ErrDuplicate}},
			{name: "a subscription and its duplicate whose channel OKX ends", subs: subscription.List{tickers(), tickers()}, ended: channelTickers, expErrs: []error{errChannelConnectionLimit, subscription.ErrDuplicate, subscription.ErrNotFound}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
				conn.reply = func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
					if tc.cancelled {
						cancel()
					}
					if tc.ended != "" {
						ex.subscriptionRequests.end(conn, tc.ended, errChannelConnectionLimit)
					}
					if tc.refused {
						return rejectArguments(0)(req)
					}
					return acknowledgeArguments(req)
				}
				require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
				if tc.held != nil {
					require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, tc.held), "AddSuccessfulSubscriptions must not error")
					require.NoError(t, conn.Subscriptions().Add(tc.held), "the connection must hold the subscription")
				}
				err := ex.handleSubscription(ctx, conn, operationSubscribe, tc.subs)
				for _, expErr := range tc.expErrs {
					assert.ErrorIs(t, err, expErr, "handleSubscription should return each error")
				}
				assert.Len(t, conn.Requests(), 1, "handleSubscription should send one request")
			})
		}
	})

	t.Run("a subscription relayed alone or sharing its equivalent's argument takes its equivalent's book once subscribed", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name      string
			operation string
			channel   string
			ended     bool
			full      bool
			refused   bool
			fresh     bool
			duplicate bool
			later     bool
			generic   bool
			held      bool
			third     bool
			same      bool
			expCopied bool
		}{
			{name: "subscribed", operation: operationSubscribe, expCopied: true},
			{name: "subscribed while the relay is full", operation: operationSubscribe, full: true, expCopied: true},
			{name: "subscribed while OKX refuses another argument of the request", operation: operationSubscribe, refused: true, expCopied: true},
			{name: "unsubscribed", operation: operationUnsubscribe},
			{name: "ended by OKX as it is subscribed", operation: operationSubscribe, ended: true},
			{name: "subscribed to the argument its equivalent's subscription keeps on the connection", operation: operationSubscribe, channel: channelOrderBooks, expCopied: true},
			{name: "unsubscribed from the argument its equivalent's subscription keeps on the connection", operation: operationUnsubscribe, channel: channelOrderBooks},
			{name: "subscribed to the argument its equivalent's subscription keeps on the connection beside an argument its request sends", operation: operationSubscribe, channel: channelOrderBooks, fresh: true, expCopied: true},
			{name: "subscribed to the argument its equivalent's subscription keeps on the connection beside a duplicate of another subscription it holds", operation: operationSubscribe, channel: channelOrderBooks, duplicate: true, expCopied: true},
			{name: "subscribed in a later request to the argument an earlier request sends for its equivalent's subscription", operation: operationSubscribe, channel: channelOrderBooks, later: true, expCopied: true},
			{name: "subscribed in a later request to the argument an earlier request sends for its equivalent's subscription, which OKX ends", operation: operationSubscribe, channel: channelOrderBooks, later: true, ended: true},
			{name: "subscribed in a later request to the argument an earlier request sends for its equivalent's subscription while OKX refuses another argument of the earlier request", operation: operationSubscribe, channel: channelOrderBooks, later: true, refused: true, expCopied: true},
			{name: "subscribed in a later request to the argument an earlier request sends for its equivalent's generic order book subscription", operation: operationSubscribe, channel: channelOrderBooks, later: true, generic: true, expCopied: true},
			{name: "subscribed in a later request to the argument its equivalent's subscription keeps on the connection", operation: operationSubscribe, channel: channelOrderBooks, later: true, held: true, expCopied: true},
			{name: "subscribed in a third request to the argument the first request sends for its equivalent's subscription", operation: operationSubscribe, channel: channelOrderBooks, later: true, third: true, expCopied: true},
			{name: "subscribed in the request sending its argument for its equivalent's subscription", operation: operationSubscribe, channel: channelOrderBooks, same: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				ex.Name = t.Name()
				conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
				channel := cmp.Or(tc.channel, channelOrderBooks5)
				if tc.ended {
					var once sync.Once
					conn.reply = func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
						once.Do(func() { ex.subscriptionRequests.end(conn, channel, errChannelConnectionLimit) })
						return acknowledgeArguments(req)
					}
				}
				require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
				margin := &subscription.Subscription{Channel: channelOrderBooks, Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, QualifiedChannel: orderBookArgument(channelOrderBooks, mainPair)}
				if tc.generic {
					margin.Channel = subscription.OrderbookChannel
				}
				if (!tc.later || tc.held) && !tc.same {
					require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, margin), "AddSuccessfulSubscriptions must not error")
					require.NoError(t, conn.Subscriptions().Add(margin), "the connection must hold the subscription")
				}
				book := &orderbook.Book{Exchange: ex.Name, Pair: mainPair, Asset: asset.Margin, LastUpdateID: 7, LastUpdated: time.Unix(7, 0), Bids: orderbook.Levels{{Price: 99, Amount: 2}}, Asks: orderbook.Levels{{Price: 100, Amount: 1}}}
				require.NoError(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), book), "LoadSnapshot must not error")
				spot := &subscription.Subscription{Channel: channel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: orderBookArgument(channel, mainPair)}
				if tc.operation == operationUnsubscribe {
					require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, spot), "AddSuccessfulSubscriptions must not error")
					require.NoError(t, conn.Subscriptions().Add(spot), "the connection must hold the subscription")
				}
				for tc.full && len(ex.Websocket.DataHandler.C) < cap(ex.Websocket.DataHandler.C) {
					require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), struct{}{}), "DataHandler must accept the saturation payload")
				}
				subs := subscription.List{spot}
				var expRequests [][]SubscriptionArgument
				if tc.refused {
					conn.reply = rejectArguments(1)
					subs = append(subs, &subscription.Subscription{Channel: channelBBOTBT, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: orderBookArgument(channelBBOTBT, mainPair)})
				}
				otherPair := currency.NewPairWithDelimiter("ETH", "USDT", currency.DashDelimiter)
				if tc.fresh {
					subs = append(subs, &subscription.Subscription{Channel: channelOrderBooks5, Asset: asset.Spot, Pairs: currency.Pairs{otherPair}, QualifiedChannel: orderBookArgument(channelOrderBooks5, otherPair)})
				}
				if tc.duplicate {
					held := &subscription.Subscription{Channel: channelOrderBooks5, Asset: asset.Spot, Pairs: currency.Pairs{otherPair}, QualifiedChannel: orderBookArgument(channelOrderBooks5, otherPair)}
					require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, held), "AddSuccessfulSubscriptions must not error")
					require.NoError(t, conn.Subscriptions().Add(held), "the connection must hold the subscription")
					subs = append(subs, &subscription.Subscription{Channel: held.Channel, Asset: held.Asset, Pairs: held.Pairs, QualifiedChannel: held.QualifiedChannel})
				}
				if tc.later {
					account := &subscription.Subscription{Channel: channelAccount, QualifiedChannel: `{"channel":"account","ccy":"USDT"}`}
					configured := &subscription.Subscription{Channel: channelAccount, QualifiedChannel: `{"channel":"account","ccy":"USDT","extraParams":"{\"updateInterval\":\"0\"}"}`}
					account.SetKey(subscriptionKey{account})
					configured.SetKey(subscriptionKey{configured})
					subs = subscription.List{margin, account, configured, spot}
					expRequests = [][]SubscriptionArgument{
						{{Channel: channelOrderBooks, InstrumentID: mainPair}, {Channel: channelAccount, Currency: currency.USDT}},
						{{Channel: channelAccount, Currency: currency.USDT, ExtraParams: `{"updateInterval":"0"}`}},
					}
					if tc.held {
						subs, expRequests[0] = subs[1:], expRequests[0][1:]
					}
					if tc.third {
						regular := &subscription.Subscription{Channel: channelAccount, QualifiedChannel: `{"channel":"account","ccy":"USDT","extraParams":"{\"updateInterval\":\"2000\"}"}`}
						regular.SetKey(subscriptionKey{regular})
						subs = slices.Insert(subs, len(subs)-1, regular)
						expRequests = append(expRequests, []SubscriptionArgument{{Channel: channelAccount, Currency: currency.USDT, ExtraParams: `{"updateInterval":"2000"}`}})
					}
					if tc.refused {
						refuse := rejectArguments(1)
						conn.reply = func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
							if len(req.Arguments) == 1 {
								return acknowledgeArguments(req)
							}
							return refuse(req)
						}
					}
				}
				if tc.same {
					subs = subscription.List{margin, spot}
				}
				err := ex.handleSubscription(t.Context(), conn, tc.operation, subs)
				switch {
				case tc.ended:
					require.ErrorIs(t, err, errChannelConnectionLimit, "handleSubscription must return the error ending the channel")
				case tc.duplicate:
					require.ErrorIs(t, err, subscription.ErrDuplicate, "handleSubscription must return the error tracking the duplicate")
				case tc.refused:
					require.ErrorIs(t, err, errWebsocketRequestRejected, "handleSubscription must return OKX's refusal")
				case tc.full:
					require.ErrorContains(t, err, "channel buffer is full", "handleSubscription must return the error relaying the copy")
				default:
					require.NoError(t, err, "handleSubscription must not error")
				}
				if tc.fresh {
					requests := conn.Requests()
					require.Len(t, requests, 1, "handleSubscription must send one request")
					assert.Equal(t, []SubscriptionArgument{{Channel: channelOrderBooks5, InstrumentID: otherPair}}, requests[0].Arguments, "the request should send the argument the connection does not keep alone")
				}
				if tc.later {
					requests := conn.Requests()
					require.Len(t, requests, len(expRequests), "handleSubscription must send the arguments OKX may echo alike in separate requests")
					for i, exp := range expRequests {
						assert.Equalf(t, exp, requests[i].Arguments, "request %d should send the books argument only in the first request, and only if the connection does not keep it", i)
					}
				}
				if tc.same {
					requests := conn.Requests()
					require.Len(t, requests, 1, "handleSubscription must send one request")
					assert.Equal(t, []SubscriptionArgument{{Channel: channelOrderBooks, InstrumentID: mainPair}}, requests[0].Arguments, "the request should send the books argument once for both subscriptions, its snapshot loading the spot book")
				}
				if tc.expCopied {
					assert.Equal(t, &orderbook.Book{LastUpdateID: 7, LastUpdated: time.Unix(7, 0), Bids: book.Bids, Asks: book.Asks}, bookTop(t, ex, mainPair, asset.Spot, 1), "the spot book should take the margin book")
				} else {
					_, err = ex.Websocket.Orderbook.GetOrderbook(mainPair, asset.Spot)
					assert.ErrorIs(t, err, orderbook.ErrDepthNotFound, "the spot book should stay missing")
				}
			})
		}
	})

	t.Run("a missing book a deeper channel kept is recovered by the next push of the deepest channel subscribed once that channel leaves", func(t *testing.T) {
		t.Parallel()
		const update = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"update","data":[{"asks":[],"bids":[["99","3","0","1"]],"ts":"1659792392640","prevSeqId":7,"seqId":8}]}`
		for _, tc := range []struct {
			name        string
			spotMissed  bool
			deeperEnded bool
		}{
			{name: "a book which missed a push, unsubscribed", spotMissed: true},
			{name: "a book which missed a push, ended by OKX", spotMissed: true, deeperEnded: true},
			{name: "a book never loaded, unsubscribed before the deeper channel's first snapshot"},
			{name: "a book never loaded, ended by OKX before the deeper channel's first snapshot", deeperEnded: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				ex.Name = t.Name()
				conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
				require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
				margin := &subscription.Subscription{Channel: channelOrderBooks, Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, QualifiedChannel: orderBookArgument(channelOrderBooks, mainPair)}
				deeper := &subscription.Subscription{Channel: channelOrderBooksTBT, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: orderBookArgument(channelOrderBooksTBT, mainPair)}
				for _, sub := range []*subscription.Subscription{margin, deeper} {
					require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
					require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
				}
				require.NoError(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{Exchange: ex.Name, Pair: mainPair, Asset: asset.Margin, LastUpdateID: 7, LastUpdated: time.Unix(7, 0), Bids: orderbook.Levels{{Price: 99, Amount: 2}}, Asks: orderbook.Levels{{Price: 100, Amount: 1}}}), "LoadSnapshot must not error")
				require.NoError(t, ex.Websocket.Orderbook.InvalidateOrderbook(mainPair, asset.Margin), "InvalidateOrderbook must not error")
				ex.orderBookStates.load("BTC-USDT", channelOrderBooks, "")
				records := map[asset.Item]orderBookRecord{asset.Margin: {channel: channelOrderBooks, push: 1, missed: true}}
				if tc.spotMissed {
					records[asset.Spot] = orderBookRecord{channel: channelOrderBooks, push: 1, missed: true}
				}
				ex.orderBookStates.records = map[string]map[asset.Item]orderBookRecord{"BTC-USDT": records}
				spot := &subscription.Subscription{Channel: channelOrderBooks5, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: orderBookArgument(channelOrderBooks5, mainPair)}
				require.NoError(t, ex.handleSubscription(t.Context(), conn, operationSubscribe, subscription.List{spot}), "handleSubscription must not error")
				if tc.deeperEnded {
					require.ErrorIs(t, ex.endChannelSubscriptions(conn, channelOrderBooksTBT, errChannelConnectionLimit), errChannelConnectionLimit, "endChannelSubscriptions must return the error ending the channel")
				} else {
					require.NoError(t, ex.handleSubscription(t.Context(), conn, operationUnsubscribe, subscription.List{deeper}), "handleSubscription must not error")
				}
				require.NoError(t, ex.CurrencyPairs.DisablePair(asset.Margin, mainPair), "DisablePair must not error")
				requests := len(conn.Requests())
				require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, []byte(update)), "the update must request the spot book's recovery")
				assert.Eventually(t, func() bool { return len(conn.Requests()) == requests+2 }, time.Minute, 10*time.Millisecond, "books should be resubscribed for a snapshot of the spot book")
			})
		}
	})

	t.Run("a book whose channel OKX already runs is recovered by the next update once subscribed", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		argument := orderBookArgument(channelOrderBooks, mainPair)
		subs := subscription.List{
			{Channel: channelOrderBooks, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: argument},
			{Channel: channelOrderBooks, Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, QualifiedChannel: argument},
		}
		boundedSynctest(t, func(t *testing.T) { //nolint:thelper // A test the helper runs, not a helper
			conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
			push := func(previous, sequence int64) error {
				action := wsOrderbookUpdate
				if previous == -1 {
					action = wsOrderbookSnapshot
				}
				return ex.wsProcessOrderBooks(t.Context(), conn, fmt.Appendf(nil, `{"arg":%s,"action":%q,"data":[{"asks":[["101","1","0","1"]],"bids":[["100","1","0","1"]],"ts":"16597923925%d","prevSeqId":%d,"seqId":%d}]}`, argument, action, sequence, previous, sequence))
			}
			late, running := true, false
			conn.reply = func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
				if req.Operation == operationUnsubscribe {
					running = false
				} else if !running {
					// OKX pushes a snapshot to a new subscription alone, each numbered by the requests sent
					running = true
					if err := push(-1, int64(10*len(conn.Requests()))); err != nil {
						return nil, err
					}
				}
				if late {
					late = false
					return nil, nil
				}
				return acknowledgeArguments(req)
			}
			require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
			require.ErrorIs(t, ex.handleSubscription(t.Context(), conn, operationSubscribe, subs), websocket.ErrSignatureTimeout, "handleSubscription must report the request OKX answered too late")
			require.ErrorIs(t, push(10, 11), subscription.ErrNotFound, "an update of the untracked channel must invalidate its books, with no subscription to recover them by")
			require.NoError(t, ex.handleSubscription(t.Context(), conn, operationSubscribe, subs), "handleSubscription must not error")
			for _, s := range subs {
				require.NoError(t, conn.subscriptions.Add(s), "the connection must hold the subscription, as the manager adds it")
			}
			require.NoError(t, push(11, 12), "the next update must be handled")
			synctest.Wait()
			requests := conn.Requests()
			operations := make([]string, len(requests))
			for i := range requests {
				operations[i] = requests[i].Operation
			}
			require.Equal(t, []string{operationSubscribe, operationSubscribe, operationUnsubscribe, operationSubscribe}, operations, "the update must request a snapshot, which OKX pushed none of when it acknowledged the subscription")
			require.NoError(t, push(40, 41), "an update continuing the snapshot must be handled")
			for _, s := range subs {
				id, err := ex.Websocket.Orderbook.LastUpdateID(mainPair, s.Asset)
				require.NoErrorf(t, err, "the %s book must be valid", s.Asset)
				assert.Equalf(t, int64(41), id, "the %s book should be live again", s.Asset)
			}
		})
	})
}

func TestResubscribe(t *testing.T) {
	t.Parallel()
	ethUSDT := currency.NewPairWithDelimiter("ETH", "USDT", currency.DashDelimiter)
	btcTickers, ethTickers := SubscriptionArgument{Channel: channelTickers, InstrumentID: mainPair}, SubscriptionArgument{Channel: channelTickers, InstrumentID: ethUSDT}
	tickers := func(a asset.Item, qualified string) *subscription.Subscription {
		s := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: a, QualifiedChannel: qualified}
		s.SetKey(subscriptionKey{s})
		return s
	}
	const (
		btcArgument        = `{"channel":"tickers","instId":"BTC-USDT"}`
		ethArgument        = `{"channel":"tickers","instId":"ETH-USDT"}`
		configuredArgument = `{"channel":"tickers","instId":"BTC-USDT","extraParams":"{\"updateInterval\":\"0\"}"}`
	)
	unloaded := func() bool { return false }
	// track returns an exchange whose stores both hold each of subs
	track := func(t *testing.T, conn *subscriptionRecorderConnection, subs ...*subscription.Subscription) *Exchange {
		t.Helper()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		for _, s := range subs {
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
			require.NoError(t, conn.Subscriptions().Add(s), "the connection must hold the subscription")
		}
		return ex
	}

	t.Run("sends the arguments of the chosen subscriptions, one the connection keeps for an equivalent included", func(t *testing.T) {
		t.Parallel()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		spot, margin, eth := tickers(asset.Spot, btcArgument), tickers(asset.Margin, btcArgument), tickers(asset.Spot, ethArgument)
		ex := track(t, conn, spot, margin, eth)
		require.NoError(t, ex.resubscribe(t.Context(), conn, func() subscription.List { return subscription.List{spot, eth} }, unloaded), "resubscribe must not error")
		requests := conn.Requests()
		require.Len(t, requests, 2, "resubscribe must send an unsubscribe and a subscribe request")
		for i, operation := range []string{operationUnsubscribe, operationSubscribe} {
			assert.Equalf(t, operation, requests[i].Operation, "request %d should %s", i, operation)
			assert.Equalf(t, []SubscriptionArgument{btcTickers, ethTickers}, requests[i].Arguments, "the %s should send every argument", operation)
			assert.Equalf(t, subscription.List{spot, eth}, requests[i].subs, "the %s should carry the chosen subscriptions", operation)
		}
		assert.Empty(t, ex.subscriptionRequests.sent, "neither request should stay recorded as sent")
		for _, s := range []*subscription.Subscription{spot, margin, eth} {
			assert.Equalf(t, subscription.SubscribedState, s.State(), "the %s subscription to %s should stay subscribed", s.Asset, s.QualifiedChannel)
		}
		assert.ElementsMatch(t, subscription.List{spot, margin, eth}, ex.Websocket.GetSubscriptions(), "the manager should keep every subscription")
		assert.ElementsMatch(t, subscription.List{spot, margin, eth}, conn.Subscriptions().List(), "the connection should keep every subscription")
	})

	t.Run("sends apart the arguments OKX may echo alike", func(t *testing.T) {
		t.Parallel()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		plain, configured := tickers(asset.Spot, btcArgument), tickers(asset.Spot, configuredArgument)
		ex := track(t, conn, plain, configured)
		conn.reply = func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
			for _, a := range req.Arguments {
				assert.Containsf(t, ex.subscriptionRequests.unansweredArguments(conn), a, "the argument should be recorded as unanswered as its %s is sent", req.Operation)
			}
			return acknowledgeArguments(req)
		}
		require.NoError(t, ex.resubscribe(t.Context(), conn, func() subscription.List { return subscription.List{plain, configured} }, unloaded), "resubscribe must not error")
		requests := conn.Requests()
		require.Len(t, requests, 4, "resubscribe must send each argument in a request of its own")
		for i, exp := range []struct {
			operation string
			sub       *subscription.Subscription
		}{
			{operation: operationUnsubscribe, sub: plain},
			{operation: operationUnsubscribe, sub: configured},
			{operation: operationSubscribe, sub: plain},
			{operation: operationSubscribe, sub: configured},
		} {
			assert.Equalf(t, exp.operation, requests[i].Operation, "request %d should %s", i, exp.operation)
			assert.Equalf(t, subscription.List{exp.sub}, requests[i].subs, "request %d should carry the subscription having its argument", i)
		}
		assert.Empty(t, ex.subscriptionRequests.unansweredConnections(), "nothing should stay recorded as unanswered")
	})

	unanswered := func(*WebsocketSubscriptionRequest) ([][]byte, error) { return nil, nil }
	unsent := func(*WebsocketSubscriptionRequest) ([][]byte, error) { return nil, websocket.ErrNotConnected }
	for _, tc := range []struct {
		name         string
		unsubscribed func(*WebsocketSubscriptionRequest) ([][]byte, error)
		subscribed   func(*WebsocketSubscriptionRequest) ([][]byte, error)
		expErr       error
		// expRecorded is whether the arguments stay recorded as unanswered
		expRecorded bool
	}{
		{name: "OKX acknowledges both requests", unsubscribed: acknowledgeArguments, subscribed: acknowledgeArguments},
		{name: "OKX refuses the unsubscribe", unsubscribed: rejectArguments(0), subscribed: acknowledgeArguments, expErr: errSubscriptionNotAcknowledged},
		{name: "OKX leaves the unsubscribe unanswered", unsubscribed: unanswered, subscribed: acknowledgeArguments, expErr: websocket.ErrSignatureTimeout},
		{name: "the unsubscribe is not sent", unsubscribed: unsent, subscribed: acknowledgeArguments, expErr: websocket.ErrNotConnected},
		{name: "OKX refuses the subscribe", unsubscribed: acknowledgeArguments, subscribed: rejectArguments(0), expErr: errSubscriptionNotAcknowledged, expRecorded: true},
		{name: "OKX leaves the subscribe unanswered", unsubscribed: acknowledgeArguments, subscribed: unanswered, expErr: websocket.ErrSignatureTimeout, expRecorded: true},
		{name: "the subscribe is not sent", unsubscribed: acknowledgeArguments, subscribed: unsent, expErr: websocket.ErrNotConnected, expRecorded: true},
	} {
		t.Run("records the arguments as unanswered until OKX acknowledges its subscribe when "+tc.name, func(t *testing.T) {
			t.Parallel()
			spot := tickers(asset.Spot, btcArgument)
			conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
			ex := track(t, conn, spot)
			conn.reply = func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
				assert.Equalf(t, map[SubscriptionArgument]bool{btcTickers: true}, ex.subscriptionRequests.unansweredArguments(conn), "the argument should be recorded as the %s is sent", req.Operation)
				if req.Operation == operationUnsubscribe {
					return tc.unsubscribed(req)
				}
				return tc.subscribed(req)
			}
			boundedSynctest(t, func(t *testing.T) { //nolint:thelper // A test the helper runs, not a helper
				err := ex.resubscribe(t.Context(), conn, func() subscription.List { return subscription.List{spot} }, unloaded)
				if tc.expErr != nil {
					require.ErrorIs(t, err, tc.expErr, "resubscribe must return the expected error")
				} else {
					require.NoError(t, err, "resubscribe must not error")
				}
				requests := conn.Requests()
				require.Len(t, requests, 2, "resubscribe must send both requests")
				assert.Equal(t, operationUnsubscribe, requests[0].Operation, "the first request should unsubscribe")
				assert.Equal(t, operationSubscribe, requests[1].Operation, "the second request should subscribe again")
				assert.Equal(t, tc.expRecorded, len(ex.subscriptionRequests.unansweredConnections()) != 0, "the argument should stay recorded unless OKX acknowledged the subscribe")
				assert.Same(t, spot, ex.Websocket.GetSubscription(spot), "the subscription should stay tracked")
				assert.Same(t, spot, conn.Subscriptions().Get(spot), "the connection should keep the subscription")
			})
		})
	}

	t.Run("returns OKX's refusal of one unsubscribe request beside a later one it acknowledges", func(t *testing.T) {
		t.Parallel()
		plain, configured := tickers(asset.Spot, btcArgument), tickers(asset.Spot, configuredArgument)
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		ex := track(t, conn, plain, configured)
		conn.reply = func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
			if len(conn.Requests()) == 1 {
				return rejectArguments(0)(req)
			}
			return acknowledgeArguments(req)
		}
		err := ex.resubscribe(t.Context(), conn, func() subscription.List { return subscription.List{plain, configured} }, unloaded)
		require.ErrorIs(t, err, errSubscriptionNotAcknowledged, "resubscribe must return the refusal, as the feed OKX kept brings no snapshot")
		require.ErrorIs(t, err, errWebsocketRequestRejected, "resubscribe must return OKX's reason")
		requests := conn.Requests()
		require.Len(t, requests, 4, "each argument must still be unsubscribed and subscribed")
		for i, sub := range []*subscription.Subscription{plain, configured, plain, configured} {
			assert.Equalf(t, []string{operationUnsubscribe, operationSubscribe}[i/2], requests[i].Operation, "request %d should have the expected operation", i)
			assert.Equalf(t, subscription.List{sub}, requests[i].subs, "request %d should carry the subscription having its argument", i)
		}
		assert.NotEqual(t, requests[0].Arguments, requests[1].Arguments, "the unsubscribe requests should send different arguments")
	})

	for _, tc := range []struct {
		name string
		// recorded is whether an earlier request left the argument recorded as unanswered
		recorded bool
		reply    func(*WebsocketSubscriptionRequest) ([][]byte, error)
		expSent  bool
		expErr   error
	}{
		{name: "sends nothing", reply: acknowledgeArguments},
		{name: "subscribes again an argument recorded as unanswered", recorded: true, reply: acknowledgeArguments, expSent: true},
		{name: "keeps an argument recorded whose subscribe OKX refuses", recorded: true, reply: rejectArguments(0), expSent: true, expErr: errSubscriptionNotAcknowledged},
	} {
		t.Run("unsubscribes nothing once the books are loaded and "+tc.name, func(t *testing.T) {
			t.Parallel()
			btc, eth := tickers(asset.Spot, btcArgument), tickers(asset.Spot, ethArgument)
			conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: tc.reply}
			ex := track(t, conn, btc, eth)
			if tc.recorded {
				ex.subscriptionRequests.awaitAnswer(conn, []SubscriptionArgument{btcTickers})
			}
			err := ex.resubscribe(t.Context(), conn, func() subscription.List { return subscription.List{eth, btc} }, func() bool { return true })
			if tc.expErr != nil {
				require.ErrorIs(t, err, tc.expErr, "resubscribe must return the expected error")
			} else {
				require.NoError(t, err, "resubscribe must not error")
			}
			requests := conn.Requests()
			if !tc.expSent {
				assert.Empty(t, requests, "nothing should be sent for a feed which works")
				return
			}
			require.Len(t, requests, 1, "resubscribe must send one request")
			assert.Equal(t, operationSubscribe, requests[0].Operation, "the request should subscribe")
			assert.Equal(t, subscription.List{btc}, requests[0].subs, "the request should carry the subscription whose argument is recorded alone")
			assert.Equal(t, tc.expErr != nil, ex.subscriptionRequests.unansweredArguments(conn)[btcTickers], "the argument should stay recorded unless OKX acknowledged the subscribe")
		})
	}

	for _, tc := range []struct {
		name   string
		loaded bool
		// answered is the number of OKX's answers it awaits in the turn
		answered int
	}{
		{name: "both its requests", answered: 2},
		{name: "the subscribe it sends alone once the books are loaded", loaded: true, answered: 1},
	} {
		t.Run("holds the connection's turn for "+tc.name, func(t *testing.T) {
			t.Parallel()
			spot := tickers(asset.Spot, btcArgument)
			conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
			ex := track(t, conn, spot)
			ex.subscriptionRequests.awaitAnswer(conn, []SubscriptionArgument{btcTickers})
			synctest.Test(t, func(t *testing.T) {
				answer := make(chan struct{})
				var answered atomic.Int64
				conn.reply = func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
					<-answer
					answered.Add(1)
					return acknowledgeArguments(req)
				}
				done := make(chan error, 1)
				go func() {
					done <- ex.resubscribe(t.Context(), conn, func() subscription.List { return subscription.List{spot} }, func() bool { return tc.loaded })
				}()
				synctest.Wait()
				require.Len(t, conn.Requests(), 1, "resubscribe must be awaiting the answer to its first request")
				given := make(chan int64, 1)
				go func() {
					endTurn, err := ex.subscriptionTurns.begin(t.Context(), conn)
					if assert.NoError(t, err, "begin should give the turn") {
						given <- answered.Load()
						endTurn()
					}
				}()
				synctest.Wait()
				close(answer)
				require.NoError(t, <-done, "resubscribe must not error")
				assert.EqualValues(t, tc.answered, <-given, "an operation awaiting the turn should be given it only once every request is answered")
			})
		})
	}

	t.Run("chooses once the connection's turn is taken", func(t *testing.T) {
		t.Parallel()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		ex := track(t, conn)
		synctest.Test(t, func(t *testing.T) {
			endTurn, err := ex.subscriptionTurns.begin(t.Context(), conn)
			require.NoError(t, err, "begin must give the turn")
			var chosen, asked atomic.Bool
			done := make(chan error, 1)
			go func() {
				done <- ex.resubscribe(t.Context(), conn, func() subscription.List {
					chosen.Store(true)
					return nil
				}, func() bool {
					asked.Store(true)
					return false
				})
			}()
			synctest.Wait()
			assert.False(t, asked.Load(), "resubscribe should not ask whether the books are loaded while another operation holds the connection's turn")
			assert.False(t, chosen.Load(), "resubscribe should not choose while another operation holds the connection's turn")
			endTurn()
			require.NoError(t, <-done, "resubscribe must not error")
			assert.True(t, asked.Load(), "resubscribe should ask whether the books are loaded once given the turn")
			assert.True(t, chosen.Load(), "resubscribe should choose once given the turn")
			assert.Empty(t, conn.Requests(), "nothing chosen should send nothing")
		})
	})

	t.Run("returns the context's error should it end before the turn is given", func(t *testing.T) {
		t.Parallel()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		ex := track(t, conn)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err := ex.resubscribe(ctx, conn, func() subscription.List {
			assert.Fail(t, "resubscribe should not choose once the context has ended")
			return nil
		}, unloaded)
		require.ErrorIs(t, err, context.Canceled, "resubscribe must return the context's error")
		assert.Empty(t, conn.Requests(), "nothing should be sent")
	})

	t.Run("leaves its argument recorded should the context end before its subscribe", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		spot := tickers(asset.Spot, btcArgument)
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
			cancel()
			return acknowledgeArguments(req)
		}}
		ex := track(t, conn, spot)
		err := ex.resubscribe(ctx, conn, func() subscription.List { return subscription.List{spot} }, unloaded)
		require.ErrorIs(t, err, context.Canceled, "resubscribe must return the context's error")
		require.Len(t, conn.Requests(), 1, "resubscribe must send no subscribe once the context ends")
		assert.Equal(t, []websocket.Connection{conn}, ex.subscriptionRequests.unansweredConnections(), "the argument OKX ended the feed of should stay recorded for the next flush")
	})

	for _, tc := range []struct {
		name        string
		left        bool
		expRequests []string
	}{
		{name: "subscribes again the subscriptions chosen once OKX answers the unsubscribe", left: true, expRequests: []string{operationUnsubscribe, operationSubscribe}},
		{name: "returns no error once nothing is left to subscribe again", expRequests: []string{operationUnsubscribe}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			btc, eth := tickers(asset.Spot, btcArgument), tickers(asset.Spot, ethArgument)
			unsubscribed := rejectArguments(0, 1)
			if tc.left {
				unsubscribed = acknowledgeArguments
			}
			chosen := subscription.List{btc, eth}
			conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
			conn.reply = func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
				if req.Operation == operationSubscribe {
					return acknowledgeArguments(req)
				}
				chosen = nil
				if tc.left {
					chosen = subscription.List{eth}
				}
				return unsubscribed(req)
			}
			ex := track(t, conn, btc, eth)
			require.NoError(t, ex.resubscribe(t.Context(), conn, func() subscription.List { return slices.Clone(chosen) }, unloaded), "resubscribe must not error")
			requests := conn.Requests()
			sent := make([]string, len(requests))
			for i := range requests {
				sent[i] = requests[i].Operation
			}
			require.Equal(t, tc.expRequests, sent, "resubscribe must send the expected requests")
			assert.Equal(t, subscription.List{btc, eth}, requests[0].subs, "the unsubscribe should carry the subscriptions first chosen")
			if tc.left {
				assert.Equal(t, subscription.List{eth}, requests[1].subs, "the subscribe should carry the subscription chosen then")
			}
		})
	}

	t.Run("sends nothing for an argument which does not decode, though its subscription ends meanwhile", func(t *testing.T) {
		t.Parallel()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		ex := track(t, conn)
		subs := subscription.List{tickers(asset.Spot, btcArgument), tickers(asset.Spot, "tickers")}
		err := ex.resubscribe(t.Context(), conn, func() subscription.List {
			chosen := slices.Clone(subs)
			subs = subs[:1]
			return chosen
		}, unloaded)
		require.Error(t, err, "resubscribe must report the argument which does not decode")
		assert.Empty(t, conn.Requests(), "nothing should be sent")
		assert.Empty(t, ex.subscriptionRequests.unanswered, "nothing should be recorded as unanswered")
	})
}

func TestSubscribeAgain(t *testing.T) {
	t.Parallel()
	tickers := func(a asset.Item, qualified string) *subscription.Subscription {
		return &subscription.Subscription{Channel: subscription.TickerChannel, Asset: a, Pairs: currency.Pairs{mainPair}, QualifiedChannel: qualified}
	}
	const btcUSDTTickers = `{"channel":"tickers","instId":"BTC-USDT"}`
	// track returns an exchange whose stores both hold each of subs
	track := func(t *testing.T, conn *subscriptionRecorderConnection, subs ...*subscription.Subscription) *Exchange {
		t.Helper()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		for _, s := range subs {
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
			require.NoError(t, conn.Subscriptions().Add(s), "the connection must hold the subscription")
		}
		return ex
	}
	books := func(channel string, a asset.Item) *subscription.Subscription {
		s := &subscription.Subscription{Channel: channel, Asset: a, Pairs: currency.Pairs{mainPair}, QualifiedChannel: orderBookArgument(channel, mainPair)}
		s.SetKey(subscriptionKey{s})
		return s
	}
	// loadSpotBook loads the spot book the books channel keeps, which a books5 margin subscription's book is taken from
	loadSpotBook := func(t *testing.T, ex *Exchange) {
		t.Helper()
		require.NoError(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
			Exchange:     ex.Name,
			Pair:         mainPair,
			Asset:        asset.Spot,
			LastUpdateID: 7,
			LastUpdated:  time.Unix(7, 0),
			Bids:         orderbook.Levels{{Price: 99, Amount: 2}},
			Asks:         orderbook.Levels{{Price: 100, Amount: 1}},
		}), "LoadSnapshot must not error")
		ex.orderBookStates.load(mainPair.String(), channelOrderBooks, "")
		ex.orderBookStates.loadBooks(mainPair.String(), channelOrderBooks, time.Unix(7, 0), []asset.Item{asset.Spot}, nil)
	}
	expBook := &orderbook.Book{LastUpdateID: 7, LastUpdated: time.Unix(7, 0), Bids: orderbook.Levels{{Price: 99, Amount: 2}}, Asks: orderbook.Levels{{Price: 100, Amount: 1}}}

	t.Run("leaves a subscription whose channel OKX ends meanwhile untracked", func(t *testing.T) {
		t.Parallel()
		sub := tickers(asset.Spot, btcUSDTTickers)
		var ex *Exchange
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		conn.reply = func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
			assert.ErrorIs(t, ex.endChannelSubscriptions(conn, channelTickers, errChannelConnectionLimit), errChannelConnectionLimit, "endChannelSubscriptions should return the error ending the channel")
			return acknowledgeArguments(req)
		}
		ex = track(t, conn, sub)
		synctest.Test(t, func(t *testing.T) {
			_, err := ex.subscribeAgain(t.Context(), conn, func() subscription.List { return subscription.List{sub} })
			require.ErrorIs(t, err, errChannelConnectionLimit, "subscribeAgain must report the channel OKX ended")
			assert.Nil(t, ex.Websocket.GetSubscription(sub), "the subscription should not be tracked")
			assert.Nil(t, conn.Subscriptions().Get(sub), "the connection should not hold the subscription")
		})
	})

	t.Run("returns the context's error without choosing", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := ex.subscribeAgain(ctx, conn, func() subscription.List {
			assert.Fail(t, "subscribeAgain should not choose once the context has ended")
			return nil
		})
		require.ErrorIs(t, err, context.Canceled, "subscribeAgain must return the context's error")
		assert.Empty(t, conn.Requests(), "nothing should be sent")
	})

	t.Run("stops once the context ends between requests", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
			cancel()
			return acknowledgeArguments(req)
		}}
		// OKX may echo either argument as the other, so they are sent apart
		plain := tickers(asset.Spot, btcUSDTTickers)
		configured := tickers(asset.Margin, `{"channel":"tickers","instId":"BTC-USDT","extraParams":"{\"updateInterval\":\"0\"}"}`)
		ex := track(t, conn, plain, configured)
		carried, err := ex.subscribeAgain(ctx, conn, func() subscription.List { return subscription.List{plain, configured} })
		require.ErrorIs(t, err, context.Canceled, "subscribeAgain must return the context's error")
		require.Len(t, conn.Requests(), 1, "subscribeAgain must send no request once the context ends")
		assert.Equal(t, subscription.List{plain}, carried, "subscribeAgain should return the subscription its request carried")
	})

	t.Run("refuses an argument OKX would refuse before sending any request", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		sub := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, QualifiedChannel: `{"channel":"tickers"}`}
		_, err := ex.subscribeAgain(t.Context(), conn, func() subscription.List { return subscription.List{sub} })
		require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "subscribeAgain must refuse an argument without its instrument")
		assert.Empty(t, conn.Requests(), "nothing should be sent")
	})

	t.Run("returns OKX's refusal of one request beside an argument it would refuse in the next", func(t *testing.T) {
		t.Parallel()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: rejectArguments(0)}
		sub := tickers(asset.Spot, btcUSDTTickers)
		ex := track(t, conn, sub)
		_, err := ex.subscribeAgain(t.Context(), conn, func() subscription.List {
			if len(conn.Requests()) == 0 {
				return subscription.List{sub}
			}
			return subscription.List{{Channel: subscription.TickerChannel, Asset: asset.Spot, QualifiedChannel: `{"channel":"tickers"}`}}
		})
		require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "subscribeAgain must refuse an argument without its instrument")
		assert.ErrorIs(t, err, errWebsocketRequestRejected, "subscribeAgain should return the refusal before it")
		assert.Len(t, conn.Requests(), 1, "subscribeAgain should send the first request alone")
	})

	t.Run("sends the argument of a subscription whose equivalent the connection holds", func(t *testing.T) {
		t.Parallel()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		spot, margin := tickers(asset.Spot, btcUSDTTickers), tickers(asset.Margin, btcUSDTTickers)
		ex := track(t, conn, spot, margin)
		carried, err := ex.subscribeAgain(t.Context(), conn, func() subscription.List { return subscription.List{spot} })
		require.NoError(t, err, "subscribeAgain must not error")
		requests := conn.Requests()
		require.Len(t, requests, 1, "subscribeAgain must send a request for the subscription")
		assert.Equal(t, []SubscriptionArgument{{Channel: channelTickers, InstrumentID: mainPair}}, requests[0].Arguments, "the request should send the argument its equivalent shares, as OKX may have ended the feed of both")
		assert.Equal(t, subscription.List{spot}, carried, "subscribeAgain should return the subscription its request carried")
	})

	t.Run("leaves an argument it has sent out of a request for another", func(t *testing.T) {
		t.Parallel()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		spot, margin := tickers(asset.Spot, btcUSDTTickers), tickers(asset.Margin, btcUSDTTickers)
		trades := &subscription.Subscription{Channel: subscription.AllTradesChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"trades","instId":"BTC-USDT"}`}
		ex := track(t, conn, spot, margin, trades)
		carried, err := ex.subscribeAgain(t.Context(), conn, func() subscription.List {
			if len(conn.Requests()) == 0 {
				return subscription.List{spot}
			}
			return subscription.List{spot, margin, trades}
		})
		require.NoError(t, err, "subscribeAgain must not error")
		requests := conn.Requests()
		require.Len(t, requests, 2, "subscribeAgain must send a request for the subscriptions chosen later")
		assert.Equal(t, []SubscriptionArgument{{Channel: channelTrades, InstrumentID: mainPair}}, requests[1].Arguments, "the later request should send the trades argument alone")
		assert.Equal(t, subscription.List{margin, trades}, requests[1].subs, "the later request should carry the margin subscription too, whose argument the first sent")
		assert.Equal(t, subscription.List{spot, margin, trades}, carried, "subscribeAgain should return the subscriptions its requests carried")
	})

	t.Run("sends no later request for a subscription whose channel OKX ends meanwhile", func(t *testing.T) {
		t.Parallel()
		var ex *Exchange
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		conn.reply = func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
			if len(conn.Requests()) == 1 {
				assert.ErrorIs(t, ex.endChannelSubscriptions(conn, channelTickers, errChannelConnectionLimit), errChannelConnectionLimit, "endChannelSubscriptions should return the error ending the channel")
			}
			return acknowledgeArguments(req)
		}
		// OKX may echo either tickers argument as the other, so the configured one waits for a later request beside the trades
		plain := tickers(asset.Spot, btcUSDTTickers)
		configured := tickers(asset.Margin, `{"channel":"tickers","instId":"BTC-USDT","extraParams":"{\"updateInterval\":\"0\"}"}`)
		trades := &subscription.Subscription{Channel: subscription.AllTradesChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"trades","instId":"BTC-USDT"}`}
		ex = track(t, conn, plain, configured, trades)
		// Run in real time, as a synctest bubble's clock would stand still while the call runs
		type returned struct {
			carried subscription.List
			err     error
		}
		resubscribed := make(chan returned, 1)
		go func() {
			carried, err := ex.subscribeAgain(t.Context(), conn, func() subscription.List {
				return slices.DeleteFunc(subscription.List{plain, configured, trades}, func(s *subscription.Subscription) bool {
					return conn.Subscriptions().Get(s) != s
				})
			})
			resubscribed <- returned{carried, err}
		}()
		var got returned
		select {
		case got = <-resubscribed:
		case <-time.After(time.Minute):
			require.FailNow(t, "subscribeAgain must return within a minute")
		}
		carried, err := got.carried, got.err
		require.ErrorIs(t, err, errChannelConnectionLimit, "subscribeAgain must report the channel OKX ended")
		requests := conn.Requests()
		require.Len(t, requests, 2, "subscribeAgain must send the trades in a later request")
		assert.Equal(t, subscription.List{trades}, requests[1].subs, "the later request should carry only the subscription the connection still holds")
		assert.Equal(t, []SubscriptionArgument{{Channel: channelTrades, InstrumentID: mainPair}}, requests[1].Arguments, "the later request should send only the trades argument")
		assert.Equal(t, subscription.List{plain, trades}, carried, "subscribeAgain should return the subscriptions its requests carried")
		assert.Nil(t, ex.Websocket.GetSubscription(configured), "the subscription whose channel OKX ended should not be tracked")
	})

	t.Run("gives a margin subscription relayed alone its spot equivalent's book", func(t *testing.T) {
		t.Parallel()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		margin := books(channelOrderBooks5, asset.Margin)
		ex := track(t, conn, books(channelOrderBooks, asset.Spot), margin)
		loadSpotBook(t, ex)
		_, err := ex.subscribeAgain(t.Context(), conn, func() subscription.List { return subscription.List{margin} })
		require.NoError(t, err, "subscribeAgain must not error")
		assert.Equal(t, expBook, bookTop(t, ex, mainPair, asset.Margin, 1), "the margin book should take the spot book, as no snapshot of the channel relayed alone loads it")
	})

	t.Run("gives a margin subscription relayed alone its spot equivalent's book though chosen once their argument was sent", func(t *testing.T) {
		t.Parallel()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		spot, margin := books(channelOrderBooks5, asset.Spot), books(channelOrderBooks5, asset.Margin)
		ex := track(t, conn, books(channelOrderBooks, asset.Spot), spot, margin)
		loadSpotBook(t, ex)
		carried, err := ex.subscribeAgain(t.Context(), conn, func() subscription.List {
			if len(conn.Requests()) == 0 {
				return subscription.List{spot}
			}
			return subscription.List{spot, margin}
		})
		require.NoError(t, err, "subscribeAgain must not error")
		assert.Len(t, conn.Requests(), 1, "the argument should be sent once")
		assert.Equal(t, subscription.List{spot, margin}, carried, "subscribeAgain should return both subscriptions, as one request answers for them")
		assert.Equal(t, expBook, bookTop(t, ex, mainPair, asset.Margin, 1), "the margin book should take the spot book, as the acknowledgement of their argument is its own")
	})

	t.Run("gives a margin subscription its spot equivalent's book though its own key finds another the connection holds", func(t *testing.T) {
		t.Parallel()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		margin, neighbour := books(channelOrderBooks5, asset.Margin), books(channelOrderBooks5, asset.Spot)
		margin.SetKey(subscription.IgnoringAssetKey{Subscription: margin})
		ex := track(t, conn, books(channelOrderBooks, asset.Spot), margin, neighbour)
		key, ok := margin.EnsureKeyed().(subscription.MatchableKey)
		require.True(t, ok && key.Match(subscriptionKey{neighbour}), "the margin subscription's key must find its neighbour")
		loadSpotBook(t, ex)
		// The stores visit their entries in random order, so the margin subscription's key finds the neighbour first in about one lookup in eight
		for attempt := range 200 {
			_, err := ex.subscribeAgain(t.Context(), conn, func() subscription.List { return subscription.List{margin} })
			require.NoErrorf(t, err, "subscribeAgain must not error in attempt %d", attempt)
			require.Equalf(t, expBook, bookTop(t, ex, mainPair, asset.Margin, 1), "the margin book must take the spot book in attempt %d", attempt)
			require.NoError(t, ex.Websocket.Orderbook.InvalidateOrderbook(mainPair, asset.Margin), "InvalidateOrderbook must not error")
		}
	})

	t.Run("reports the error relaying the spot equivalent's book it gives a margin subscription", func(t *testing.T) {
		t.Parallel()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		margin := books(channelOrderBooks5, asset.Margin)
		ex := track(t, conn, books(channelOrderBooks, asset.Spot), margin)
		loadSpotBook(t, ex)
		for len(ex.Websocket.DataHandler.C) < cap(ex.Websocket.DataHandler.C) {
			require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), struct{}{}), "DataHandler must accept the saturation payload")
		}
		synctest.Test(t, func(t *testing.T) {
			_, err := ex.subscribeAgain(t.Context(), conn, func() subscription.List { return subscription.List{margin} })
			require.ErrorContains(t, err, "channel buffer is full", "subscribeAgain must return the error relaying the copy")
		})
		assert.Equal(t, expBook, bookTop(t, ex, mainPair, asset.Margin, 1), "the margin book should still take the spot book")
	})

	endChannel := func(t *testing.T, ex *Exchange, conn *subscriptionRecorderConnection, _ *subscription.Subscription) {
		t.Helper()
		assert.ErrorIs(t, ex.endChannelSubscriptions(conn, channelOrderBooks5, errChannelConnectionLimit), errChannelConnectionLimit, "endChannelSubscriptions should return the error ending the channel")
	}
	untrack := func(t *testing.T, ex *Exchange, conn *subscriptionRecorderConnection, sub *subscription.Subscription) {
		t.Helper()
		assert.NoError(t, ex.Websocket.RemoveSubscriptions(conn, sub), "RemoveSubscriptions should not error")
	}
	drop := func(t *testing.T, _ *Exchange, conn *subscriptionRecorderConnection, sub *subscription.Subscription) {
		t.Helper()
		assert.NoError(t, conn.Subscriptions().Remove(sub), "Remove should not error")
	}
	replaceTracked := func(t *testing.T, ex *Exchange, conn *subscriptionRecorderConnection, sub *subscription.Subscription) {
		t.Helper()
		untrack(t, ex, conn, sub)
		assert.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, books(channelOrderBooks5, asset.Margin)), "AddSuccessfulSubscriptions should not error")
	}
	replaceHeld := func(t *testing.T, ex *Exchange, conn *subscriptionRecorderConnection, sub *subscription.Subscription) {
		t.Helper()
		drop(t, ex, conn, sub)
		assert.NoError(t, conn.Subscriptions().Add(books(channelOrderBooks5, asset.Margin)), "Add should not error")
	}
	for _, tc := range []struct {
		name string
		lose func(*testing.T, *Exchange, *subscriptionRecorderConnection, *subscription.Subscription)
		// chosen loses the subscription once it is chosen, before its request is sent, rather than while OKX holds the reply
		chosen bool
		expErr error
	}{
		{name: "gives no book to a subscription whose channel OKX ends before its request is sent", lose: endChannel, chosen: true},
		{name: "gives no book to a subscription whose channel OKX ends before replying", lose: endChannel, expErr: errChannelConnectionLimit},
		{
			name: "gives no book to a subscription whose channel's end is recorded before the stores lose it",
			lose: func(_ *testing.T, ex *Exchange, conn *subscriptionRecorderConnection, _ *subscription.Subscription) {
				// As endChannelSubscriptions records the end for the requests sent before it removes the subscriptions
				ex.subscriptionRequests.end(conn, channelOrderBooks5, errChannelConnectionLimit)
			},
			expErr: errChannelConnectionLimit,
		},
		{name: "gives no book to a subscription the manager stops tracking before its request is sent", lose: untrack, chosen: true},
		{name: "gives no book to a subscription the manager stops tracking before OKX replies", lose: untrack},
		{name: "gives no book to a subscription the connection drops before its request is sent", lose: drop, chosen: true},
		{name: "gives no book to a subscription the connection drops before OKX replies", lose: drop},
		{name: "gives no book to a subscription the manager tracks another in place of before OKX replies", lose: replaceTracked},
		{name: "gives no book to a subscription the connection holds another in place of before OKX replies", lose: replaceHeld},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var ex *Exchange
			margin := books(channelOrderBooks5, asset.Margin)
			conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
			conn.reply = func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
				if !tc.chosen {
					tc.lose(t, ex, conn, margin)
				}
				return acknowledgeArguments(req)
			}
			ex = track(t, conn, books(channelOrderBooks, asset.Spot), margin)
			loadSpotBook(t, ex)
			synctest.Test(t, func(t *testing.T) {
				var chosen bool
				carried, err := ex.subscribeAgain(t.Context(), conn, func() subscription.List {
					if chosen {
						return nil
					}
					chosen = true
					if tc.chosen {
						tc.lose(t, ex, conn, margin)
					}
					return subscription.List{margin}
				})
				if tc.expErr != nil {
					require.ErrorIs(t, err, tc.expErr, "subscribeAgain must return the expected error")
				} else {
					require.NoError(t, err, "subscribeAgain must not error")
				}
				require.Len(t, conn.Requests(), 1, "subscribeAgain must send the request for the chosen subscription")
				assert.Equal(t, subscription.List{margin}, carried, "subscribeAgain should return the subscription its request carried")
				_, err = ex.Websocket.Orderbook.GetOrderbook(mainPair, asset.Margin)
				assert.ErrorIs(t, err, orderbook.ErrDepthNotFound, "a subscription a store lost should be given no book")
			})
		})
	}

	for _, tc := range []struct {
		name  string
		reply func(*WebsocketSubscriptionRequest) ([][]byte, error)
		// user adds a subscription whose argument names a user, which OKX may echo as the plain argument too
		user bool
		// meanwhile has the margin subscription chosen only once the first request is sent
		meanwhile bool
		expErr    error
	}{
		{name: "sends an argument OKX acknowledges once with every subscription having it"},
		{name: "sends an argument OKX rejects once with every subscription having it", reply: rejectArguments(0), expErr: errSubscriptionNotAcknowledged},
		{name: "sends an argument OKX leaves unanswered once with every subscription having it", reply: func(*WebsocketSubscriptionRequest) ([][]byte, error) { return nil, nil }, expErr: websocket.ErrSignatureTimeout},
		{name: "sends an argument OKX acknowledges once though another subscription having it is chosen later", meanwhile: true},
		{name: "sends an argument OKX rejects once though another subscription having it is chosen later", meanwhile: true, reply: rejectArguments(0), expErr: errSubscriptionNotAcknowledged},
		{name: "sends an argument OKX leaves unanswered once though another subscription having it is chosen later", meanwhile: true, reply: func(*WebsocketSubscriptionRequest) ([][]byte, error) { return nil, nil }, expErr: websocket.ErrSignatureTimeout},
		{name: "sends an argument OKX acknowledges once with every subscription having it, one of them chunked into a third request", user: true},
		{name: "sends an argument OKX rejects once with every subscription having it, one of them chunked into a third request", user: true, reply: rejectArguments(0), expErr: errSubscriptionNotAcknowledged},
		{name: "sends an argument OKX leaves unanswered once with every subscription having it, one of them chunked into a third request", user: true, reply: func(*WebsocketSubscriptionRequest) ([][]byte, error) { return nil, nil }, expErr: websocket.ErrSignatureTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: tc.reply}
			// OKX may echo the configured argument as the plain one, so the configured one is sent apart from both holders of the plain one
			plain := tickers(asset.Spot, btcUSDTTickers)
			configured := tickers(asset.Spot, `{"channel":"tickers","instId":"BTC-USDT","extraParams":"{\"updateInterval\":\"0\"}"}`)
			user := tickers(asset.Spot, `{"channel":"tickers","instId":"BTC-USDT","uid":"7"}`)
			margin := tickers(asset.Margin, btcUSDTTickers)
			subs := subscription.List{plain, configured, margin}
			expRequests := []subscription.List{{plain, margin}, {configured}}
			expCarried := subscription.List{plain, margin, configured}
			switch {
			case tc.user:
				subs = subscription.List{plain, configured, user, margin}
				expRequests = append(expRequests, subscription.List{user})
				expCarried = append(expCarried, user)
			case tc.meanwhile:
				expRequests = []subscription.List{{plain}, {configured}}
				expCarried = subscription.List{plain, configured, margin}
			}
			for _, s := range subs {
				s.SetKey(subscriptionKey{s})
			}
			ex := track(t, conn, subs...)
			if tc.user {
				chunks, err := ex.chunkRequests(nil, subs, operationSubscribe)
				require.NoError(t, err, "chunkRequests must not error")
				require.Len(t, chunks, 3, "chunkRequests must split the three arguments OKX may echo alike")
				require.Equal(t, subscription.List{user, margin}, chunks[2].subs, "chunkRequests must put the margin subscription in the third request")
			}
			boundedSynctest(t, func(t *testing.T) { //nolint:thelper // A test the helper runs, not a helper
				carried, err := ex.subscribeAgain(t.Context(), conn, func() subscription.List {
					if tc.meanwhile && len(conn.Requests()) == 0 {
						return subscription.List{plain, configured}
					}
					return slices.Clone(subs)
				})
				if tc.expErr != nil {
					require.ErrorIs(t, err, tc.expErr, "subscribeAgain must return the expected error")
				} else {
					require.NoError(t, err, "subscribeAgain must not error")
				}
				requests := conn.Requests()
				require.Len(t, requests, len(expRequests), "subscribeAgain must send each argument once")
				assert.Equal(t, []SubscriptionArgument{{Channel: channelTickers, InstrumentID: mainPair}}, requests[0].Arguments, "the first request should send the plain argument")
				for i := range requests {
					assert.Equalf(t, operationSubscribe, requests[i].Operation, "request %d should subscribe", i)
					assert.Equalf(t, expRequests[i], requests[i].subs, "request %d should carry the subscriptions having its argument", i)
				}
				assert.Equal(t, expCarried, carried, "subscribeAgain should return the subscriptions its requests carried or answered for")
				assert.ElementsMatch(t, subs, ex.Websocket.GetSubscriptions(), "the manager should keep every subscription")
				assert.ElementsMatch(t, subs, conn.Subscriptions().List(), "the connection should keep every subscription")
			})
		})
	}
}

func TestSubscriptionTurnsBegin(t *testing.T) {
	t.Parallel()

	t.Run("a free turn is taken and forgotten once ended", func(t *testing.T) {
		t.Parallel()
		var turns subscriptionTurns
		end, err := turns.begin(t.Context(), &subscriptionRecorderConnection{})
		require.NoError(t, err, "begin must not error")
		require.Len(t, turns.turns, 1, "the connection's turn must be held")
		end()
		assert.Empty(t, turns.turns, "an ended turn nothing awaits should be forgotten")
	})

	t.Run("a turn waits for the one before it on its connection to end", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var turns subscriptionTurns
			conn := &subscriptionRecorderConnection{}
			end, err := turns.begin(t.Context(), conn)
			require.NoError(t, err, "begin must not error")
			began := make(chan func(), 1)
			go func() {
				next, err := turns.begin(t.Context(), conn)
				assert.NoError(t, err, "begin should not error")
				began <- next
			}()
			synctest.Wait()
			require.Empty(t, began, "a turn must wait while the one before it is held")
			end()
			next := <-began
			require.NotNil(t, next, "the next turn must be taken")
			require.Len(t, turns.turns, 1, "the next turn must be held")
			next()
			assert.Empty(t, turns.turns, "the ended turns should be forgotten")
		})
	})

	t.Run("turns on different connections do not wait for each other", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var turns subscriptionTurns
			end, err := turns.begin(t.Context(), &subscriptionRecorderConnection{})
			require.NoError(t, err, "begin must not error")
			other, err := turns.begin(t.Context(), &subscriptionRecorderConnection{})
			require.NoError(t, err, "begin must not error for another connection")
			require.Len(t, turns.turns, 2, "each connection's turn must be held")
			other()
			end()
			assert.Empty(t, turns.turns, "the ended turns should be forgotten")
		})
	})

	t.Run("an ended context returns its error while another holds the turn and leaves the turn to it", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var turns subscriptionTurns
			conn := &subscriptionRecorderConnection{}
			end, err := turns.begin(t.Context(), conn)
			require.NoError(t, err, "begin must not error")
			ctx, cancel := context.WithCancel(t.Context())
			waited := make(chan error, 1)
			go func() {
				_, err := turns.begin(ctx, conn)
				waited <- err
			}()
			synctest.Wait()
			cancel()
			require.ErrorIs(t, <-waited, context.Canceled, "begin must return the context's error")
			require.Len(t, turns.turns, 1, "the turn must stay with its holder")
			end()
			assert.Empty(t, turns.turns, "the ended turn should be forgotten")
			next, err := turns.begin(t.Context(), conn)
			require.NoError(t, err, "the turn must be free once ended")
			next()
		})
	})

	t.Run("an ended context returns its error though the turn is free", func(t *testing.T) {
		t.Parallel()
		var turns subscriptionTurns
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		conn := &subscriptionRecorderConnection{}
		// A free turn and an ended context are both ready, so the context is tried repeatedly
		for range 32 {
			end, err := turns.begin(ctx, conn)
			require.ErrorIs(t, err, context.Canceled, "begin must return the context's error")
			require.Nil(t, end, "no turn must be taken")
		}
		assert.Empty(t, turns.turns, "no turn should be kept")
	})
}

func TestSubscriptionRequestsSend(t *testing.T) {
	t.Parallel()
	conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
	first := &WebsocketSubscriptionRequest{ID: "1", Operation: operationSubscribe}
	second := &WebsocketSubscriptionRequest{ID: "2", Operation: operationUnsubscribe}
	var r subscriptionRequests
	r.send(conn, first)
	r.send(nil, second)
	exp := map[string]*sentSubscriptionRequest{"1": {conn: conn, request: first, awaiting: true}, "2": {request: second, awaiting: true}}
	assert.Equal(t, exp, r.sent, "send should record each request as awaiting its replies on its connection")
}

func TestSubscriptionRequestsRoute(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		room        int
		stopped     bool
		id          string
		exp         bool
		expReceived int
	}{
		{name: "a request awaiting the reply", room: 1, id: "1", exp: true, expReceived: 1},
		{name: "a request holding a reply for each argument", id: "1"},
		{name: "a request no longer awaiting replies", room: 1, stopped: true, id: "1"},
		{name: "no request with the ID", room: 1, id: "2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var r subscriptionRequests
				req := &WebsocketSubscriptionRequest{ID: "1", replies: make(chan []byte, tc.room)}
				r.send(nil, req)
				if tc.stopped {
					r.stopAwaiting(req.ID)
				}
				start := time.Now()
				assert.Equal(t, tc.exp, r.route(tc.id, []byte("reply")), "route should report whether a request took the reply")
				assert.Zero(t, time.Since(start), "route should not wait for room")
				assert.Len(t, req.replies, tc.expReceived, "route should pass the reply only to the request awaiting it")
			})
		})
	}
}

func TestSubscriptionRequestsStopAwaiting(t *testing.T) {
	t.Parallel()
	var r subscriptionRequests
	req := &WebsocketSubscriptionRequest{ID: "1", replies: make(chan []byte, 1)}
	r.send(nil, req)
	r.stopAwaiting("2")
	assert.True(t, r.sent["1"].awaiting, "stopping another request should leave the request awaiting")
	r.stopAwaiting("1")
	assert.Equal(t, map[string]*sentSubscriptionRequest{"1": {request: req}}, r.sent, "stopAwaiting should keep the request recorded without awaiting replies")
}

func TestSubscriptionRequestsSettle(t *testing.T) {
	t.Parallel()
	conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
	var r subscriptionRequests
	r.send(conn, &WebsocketSubscriptionRequest{ID: "1", Operation: operationSubscribe})
	r.send(conn, &WebsocketSubscriptionRequest{ID: "2", Operation: operationSubscribe})
	r.end(conn, channelPositions, errChannelConnectionLimit)
	assert.Equal(t, map[string]error{channelPositions: errChannelConnectionLimit}, r.settle("1"), "settle should return the channels OKX ended since the request was sent")
	assert.NotContains(t, r.sent, "1", "settle should forget the request")
	assert.Contains(t, r.sent, "2", "settle should keep the other requests")
	assert.Nil(t, r.settle("1"), "settling a forgotten request should return nothing")
}

func TestSubscriptionRequestsEnd(t *testing.T) {
	t.Parallel()
	conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
	other := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
	var r subscriptionRequests
	r.send(conn, &WebsocketSubscriptionRequest{ID: "subscribe", Operation: operationSubscribe})
	r.send(conn, &WebsocketSubscriptionRequest{ID: "unsubscribe", Operation: operationUnsubscribe})
	r.send(other, &WebsocketSubscriptionRequest{ID: "other", Operation: operationSubscribe})
	positionsErr, accountErr := fmt.Errorf("%w: positions", errChannelConnectionLimit), fmt.Errorf("%w: account", errChannelConnectionLimit)
	r.end(conn, channelPositions, positionsErr)
	r.end(conn, channelAccount, accountErr)
	ended := map[string]map[string]error{}
	for id, sent := range r.sent {
		ended[id] = sent.ended
	}
	exp := map[string]map[string]error{"subscribe": {channelPositions: positionsErr, channelAccount: accountErr}, "unsubscribe": nil, "other": nil}
	assert.Equal(t, exp, ended, "end should record the ended channels for the subscribe requests sent on the connection alone")
}

func TestSubscriptionRequestsSubscribing(t *testing.T) {
	t.Parallel()
	conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
	other := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
	books := &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"books","instId":"BTC-USDT"}`}
	tickers := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT"}`}
	marginBooks := &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, QualifiedChannel: books.QualifiedChannel}
	var r subscriptionRequests
	r.send(conn, &WebsocketSubscriptionRequest{ID: "1", Operation: operationSubscribe, subs: subscription.List{books, tickers}})
	r.send(conn, &WebsocketSubscriptionRequest{ID: "2", Operation: operationUnsubscribe, subs: subscription.List{marginBooks}})
	r.send(other, &WebsocketSubscriptionRequest{ID: "3", Operation: operationSubscribe, subs: subscription.List{marginBooks}})
	isBooks := func(s *subscription.Subscription) bool { return s.QualifiedChannel == books.QualifiedChannel }
	assert.Equal(t, subscription.List{books}, r.subscribing(conn, isBooks), "subscribing should return the matching subscriptions being subscribed on the connection")
	assert.Empty(t, r.subscribing(nil, isBooks), "subscribing should return nothing for a connection without requests")
}

func TestSubscriptionRequestsRequest(t *testing.T) {
	t.Parallel()
	var r subscriptionRequests
	r.request([]string{"a", "b"})
	r.request([]string{"a"})
	assert.Equal(t, map[string]int{"a": 2, "b": 1}, r.requestedArguments, "request should count each argument")
	assert.EqualValues(t, 3, r.requested.Load(), "request should count every argument requested")
}

func TestSubscriptionRequestsRelease(t *testing.T) {
	t.Parallel()
	var r subscriptionRequests
	r.request([]string{"a", "b"})
	r.request([]string{"a"})
	r.release([]string{"a", "b"})
	assert.Equal(t, map[string]int{"a": 1}, r.requestedArguments, "release should forget an argument once no request counts it")
	assert.EqualValues(t, 1, r.requested.Load(), "release should uncount the released arguments")
	assert.EqualValues(t, 1, r.released.Load(), "release should count the release")
	r.release([]string{"a"})
	assert.Empty(t, r.requestedArguments, "release should forget the last requested argument")
	assert.EqualValues(t, 2, r.released.Load(), "release should count each release")
}

func TestSubscriptionRequestsIsRequested(t *testing.T) {
	t.Parallel()
	var r subscriptionRequests
	assert.False(t, r.isRequested("a"), "no argument should be requested before any request")
	r.request([]string{"a"})
	assert.True(t, r.isRequested("a"), "a requested argument should be requested")
	assert.False(t, r.isRequested("b"), "another argument should not be requested")
	r.release([]string{"a"})
	assert.False(t, r.isRequested("a"), "a released argument should not be requested")
}

func TestSubscriptionRequestsAnswer(t *testing.T) {
	t.Parallel()
	conn, other := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}, &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
	tickers, trades := SubscriptionArgument{Channel: channelTickers, InstrumentID: mainPair}, SubscriptionArgument{Channel: channelTrades, InstrumentID: mainPair}
	newRequest := func(operation string, unanswered bool, args ...SubscriptionArgument) *WebsocketSubscriptionRequest {
		return &WebsocketSubscriptionRequest{Operation: operation, Arguments: args, unanswered: unanswered}
	}
	var r subscriptionRequests
	r.answer(conn, newRequest(operationUnsubscribe, false, tickers, trades), map[SubscriptionArgument]bool{tickers: true, trades: true})
	assert.Empty(t, r.unanswered, "an answered request should record nothing")
	r.answer(conn, newRequest(operationUnsubscribe, false, tickers), map[SubscriptionArgument]bool{tickers: false})
	assert.Empty(t, r.unanswered, "an argument whose unsubscription OKX answered with a rejection should not be recorded")
	r.answer(conn, newRequest(operationUnsubscribe, true, tickers, trades), map[SubscriptionArgument]bool{tickers: true, trades: false})
	assert.Equal(t, map[websocket.Connection]map[SubscriptionArgument]bool{conn: {trades: true}}, r.unanswered, "the arguments an unanswered unsubscribe request did not have acknowledged should be recorded on its connection")
	r.answer(other, newRequest(operationUnsubscribe, true, tickers), map[SubscriptionArgument]bool{})
	assert.Equal(t, map[websocket.Connection]map[SubscriptionArgument]bool{conn: {trades: true}, other: {tickers: true}}, r.unanswered, "an argument should be recorded on the connection whose request OKX left unanswered")
	r.answer(conn, newRequest(operationSubscribe, true, trades, tickers), map[SubscriptionArgument]bool{})
	assert.Equal(t, map[websocket.Connection]map[SubscriptionArgument]bool{conn: {trades: true}, other: {tickers: true}}, r.unanswered, "an unanswered subscribe request should record nothing")
	r.answer(conn, newRequest(operationSubscribe, false, trades), map[SubscriptionArgument]bool{trades: true})
	assert.Equal(t, map[websocket.Connection]map[SubscriptionArgument]bool{other: {tickers: true}}, r.unanswered, "an argument OKX acknowledges on a connection should no longer be recorded there")
	r.answer(other, newRequest(operationUnsubscribe, false, tickers), map[SubscriptionArgument]bool{tickers: false})
	assert.Equal(t, map[websocket.Connection]map[SubscriptionArgument]bool{other: {tickers: true}}, r.unanswered, "an argument OKX rejects should stay recorded")
}

func TestSubscriptionRequestsAwaitAnswer(t *testing.T) {
	t.Parallel()
	conn, other := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}, &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
	tickers, trades := SubscriptionArgument{Channel: channelTickers, InstrumentID: mainPair}, SubscriptionArgument{Channel: channelTrades, InstrumentID: mainPair}
	var r subscriptionRequests
	r.awaitAnswer(conn, []SubscriptionArgument{tickers})
	assert.Equal(t, map[websocket.Connection]map[SubscriptionArgument]bool{conn: {tickers: true}}, r.unanswered, "an argument should be recorded on its connection")
	r.awaitAnswer(other, []SubscriptionArgument{trades, tickers})
	assert.Equal(t, map[websocket.Connection]map[SubscriptionArgument]bool{conn: {tickers: true}, other: {trades: true, tickers: true}}, r.unanswered, "each argument should be recorded on its own connection alone")
	r.awaitAnswer(conn, []SubscriptionArgument{trades})
	assert.Equal(t, map[websocket.Connection]map[SubscriptionArgument]bool{conn: {trades: true, tickers: true}, other: {trades: true, tickers: true}}, r.unanswered, "a later argument should join those recorded on its connection")
	r.answer(conn, &WebsocketSubscriptionRequest{Operation: operationSubscribe, Arguments: []SubscriptionArgument{tickers}}, map[SubscriptionArgument]bool{tickers: true})
	assert.Equal(t, map[websocket.Connection]map[SubscriptionArgument]bool{conn: {trades: true}, other: {trades: true, tickers: true}}, r.unanswered, "an argument OKX acknowledges on its connection should no longer be recorded there")
}

func TestSubscriptionRequestsUnansweredArguments(t *testing.T) {
	t.Parallel()
	held := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT"}`}
	var tickers SubscriptionArgument
	require.NoError(t, json.Unmarshal([]byte(held.QualifiedChannel), &tickers), "the argument must decode")
	trades := SubscriptionArgument{Channel: channelTrades, InstrumentID: mainPair}
	conn, closed := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}, &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
	require.NoError(t, conn.subscriptions.Add(held), "the connection must hold the subscription")
	var r subscriptionRequests
	assert.Empty(t, r.unansweredArguments(conn), "nothing should be unanswered before any request")
	unsubscribe := &WebsocketSubscriptionRequest{Operation: operationUnsubscribe, Arguments: []SubscriptionArgument{tickers, trades}, unanswered: true}
	r.answer(conn, unsubscribe, nil)
	r.answer(closed, unsubscribe, nil)
	unanswered := r.unansweredArguments(conn)
	assert.Equal(t, map[SubscriptionArgument]bool{tickers: true}, unanswered, "the arguments a subscription the connection holds has should be returned")
	assert.Equal(t, map[websocket.Connection]map[SubscriptionArgument]bool{conn: {tickers: true}}, r.unanswered, "the arguments no subscription a connection holds has should be forgotten")
	delete(unanswered, tickers)
	assert.Equal(t, map[SubscriptionArgument]bool{tickers: true}, r.unansweredArguments(conn), "the record should not change with the arguments returned")
}

func TestSubscriptionRequestsUnansweredSubscriptions(t *testing.T) {
	t.Parallel()
	tickers := func(a asset.Item, qualified string) *subscription.Subscription {
		s := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: a, QualifiedChannel: qualified}
		s.SetKey(subscriptionKey{s})
		return s
	}
	spot, margin := tickers(asset.Spot, `{"channel":"tickers","instId":"BTC-USDT"}`), tickers(asset.Margin, `{"channel":"tickers","instId":"BTC-USDT"}`)
	eth, undecodable := tickers(asset.Spot, `{"channel":"tickers","instId":"ETH-USDT"}`), tickers(asset.Spot, `{"channel":"tickers","instId":"BTC-USDT","instType":5}`)
	conn, other := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}, &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
	for _, c := range []*subscriptionRecorderConnection{conn, other} {
		for _, s := range []*subscription.Subscription{spot, eth} {
			require.NoError(t, c.subscriptions.Add(s), "the connection must hold the subscription")
		}
	}
	subs := subscription.List{undecodable, spot, eth, margin}
	var r subscriptionRequests
	assert.Empty(t, r.unansweredSubscriptions(conn, subs), "no subscription should be unanswered before any request")
	recordUnanswered(t, &r, conn, spot)
	recordUnanswered(t, &r, other, eth)
	assert.Equal(t, subscription.List{spot, margin}, r.unansweredSubscriptions(conn, subs), "every subscription having an argument recorded on the connection should be returned")
	assert.Equal(t, subscription.List{eth}, r.unansweredSubscriptions(other, subs), "a subscription should not be returned for an argument recorded on another connection")
	assert.Empty(t, r.unansweredSubscriptions(conn, subscription.List{eth}), "a subscription whose argument is not recorded should not be returned")
}

func TestSubscriptionRequestsUnansweredConnections(t *testing.T) {
	t.Parallel()
	tickers := SubscriptionArgument{Channel: channelTickers, InstrumentID: mainPair}
	conn, other := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}, &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
	var r subscriptionRequests
	assert.Empty(t, r.unansweredConnections(), "no connection should be returned before any request")
	unsubscribe := &WebsocketSubscriptionRequest{Operation: operationUnsubscribe, Arguments: []SubscriptionArgument{tickers}, unanswered: true}
	r.answer(conn, unsubscribe, nil)
	r.answer(other, unsubscribe, nil)
	assert.ElementsMatch(t, []websocket.Connection{conn, other}, r.unansweredConnections(), "each connection with an unanswered argument should be returned")
	r.answer(conn, &WebsocketSubscriptionRequest{Operation: operationSubscribe, Arguments: []SubscriptionArgument{tickers}}, map[SubscriptionArgument]bool{tickers: true})
	assert.Equal(t, []websocket.Connection{other}, r.unansweredConnections(), "a connection whose arguments OKX has since answered should not be returned")
}

func TestWebsocketSubscriptionRequestDeliver(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		assert.False(t, (&WebsocketSubscriptionRequest{}).deliver([]byte("reply")), "a request not awaiting replies should refuse one")
		req := &WebsocketSubscriptionRequest{replies: make(chan []byte, 1)}
		assert.True(t, req.deliver([]byte("first")), "a request with room should take a reply")
		assert.False(t, req.deliver([]byte("second")), "a request holding a reply for each argument should refuse another")
		assert.Zero(t, time.Since(start), "deliver should never wait")
		require.Len(t, req.replies, 1, "the request must hold one reply")
		assert.Equal(t, []byte("first"), <-req.replies, "the request should hold the reply it took")
	})
}

func TestEndedSubscriptions(t *testing.T) {
	t.Parallel()
	positions := &subscription.Subscription{Channel: channelPositions, QualifiedChannel: `{"channel":"positions","instType":"SWAP"}`}
	account := &subscription.Subscription{Channel: channelAccount, QualifiedChannel: `{"channel":"account"}`}
	ended, err := endedSubscriptions(subscription.List{positions, account}, nil)
	require.NoError(t, err, "endedSubscriptions must not error when no channel ended")
	assert.Empty(t, ended, "no subscription should end when no channel ended")
	ended, err = endedSubscriptions(subscription.List{positions, account}, map[string]error{channelPositions: errChannelConnectionLimit})
	require.ErrorIs(t, err, errChannelConnectionLimit, "endedSubscriptions must return the error ending the channel")
	assert.ErrorContains(t, err, `ended {"channel":"positions","instType":"SWAP"}`, "the error should name the ended subscription")
	assert.Equal(t, subscription.List{positions}, ended, "the subscriptions to the ended channel alone should end")

	t.Run("names the subscriptions to every ended channel", func(t *testing.T) {
		t.Parallel()
		ended, err := endedSubscriptions(subscription.List{positions, account}, map[string]error{channelPositions: errChannelConnectionLimit, channelAccount: errChannelConnectionLimit})
		assert.Equal(t, subscription.List{positions, account}, ended, "the subscriptions to both channels should end")
		for _, s := range ended {
			assert.ErrorContains(t, err, "ended "+s.QualifiedChannel, "the error should name each ended subscription")
		}
	})
}

// lateReplyContext is an ended context which routes late replies as its error
// is read: after a wait for replies has ended but before routing to it stops
type lateReplyContext struct {
	done  chan struct{}
	once  sync.Once
	route func()
}

func newLateReplyContext(route func()) *lateReplyContext {
	done := make(chan struct{})
	close(done)
	return &lateReplyContext{done: done, route: route}
}

func (c *lateReplyContext) Deadline() (time.Time, bool) { return time.Time{}, false }

func (c *lateReplyContext) Done() <-chan struct{} { return c.done }

// Err routes the late replies once and returns context.Canceled
func (c *lateReplyContext) Err() error {
	c.once.Do(c.route)
	return context.Canceled
}

func (c *lateReplyContext) Value(any) any { return nil }

func TestSendSubscriptionRequest(t *testing.T) {
	t.Parallel()
	const btcTickers, ethTickers, solTickers = `{"channel":"tickers","instId":"BTC-USDT"}`, `{"channel":"tickers","instId":"ETH-USDT"}`, `{"channel":"tickers","instId":"SOL-USDT"}`
	btcArgument := SubscriptionArgument{Channel: channelTickers, InstrumentID: mainPair}
	ethArgument := SubscriptionArgument{Channel: channelTickers, InstrumentID: currency.NewPairWithDelimiter("ETH", "USDT", currency.DashDelimiter)}
	solArgument := SubscriptionArgument{Channel: channelTickers, InstrumentID: currency.NewPairWithDelimiter("SOL", "USDT", currency.DashDelimiter)}
	btc := &subscription.Subscription{Channel: channelTickers, Asset: asset.Spot, QualifiedChannel: btcTickers}
	eth := &subscription.Subscription{Channel: channelTickers, Asset: asset.Spot, QualifiedChannel: ethTickers}
	sol := &subscription.Subscription{Channel: channelTickers, Asset: asset.Spot, QualifiedChannel: solTickers}
	errSend := errors.New("send failed")
	// refuse returns a reply refusing each argument in turn with its code, or acknowledging one without
	refuse := func(codes ...string) func(*WebsocketSubscriptionRequest) ([][]byte, error) {
		return func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
			replies, err := acknowledgeArguments(req)
			if err != nil {
				return nil, err
			}
			for i, code := range codes {
				if code != "" {
					replies[i] = []byte(`{"event":"error","msg":"Unsubscribe failed, wrong URL or channel:tickers,instId:` + req.Arguments[i].InstrumentID.String() + ` doesn't exist. Please use the correct URL, channel and parameters referring to API document.","code":"` + code + `","connId":"bbf35260","id":"` + req.ID + `"}`)
				}
			}
			return replies, nil
		}
	}
	for _, tc := range []struct {
		name        string
		operation   string
		arguments   []SubscriptionArgument
		subs        subscription.List
		cancelled   bool
		reply       func(*WebsocketSubscriptionRequest) ([][]byte, error)
		limit       time.Duration
		outcomes    map[SubscriptionArgument]bool
		exp         subscription.List
		expErrs     []error
		expFailed   string
		expCodes    map[string]int
		expOutcomes map[SubscriptionArgument]bool
	}{
		{
			name: "every argument acknowledged", arguments: []SubscriptionArgument{btcArgument, ethArgument}, subs: subscription.List{btc, eth},
			exp: subscription.List{btc, eth}, expOutcomes: map[SubscriptionArgument]bool{btcArgument: true, ethArgument: true},
		},
		{
			name: "an argument refused", arguments: []SubscriptionArgument{btcArgument, ethArgument}, subs: subscription.List{btc, eth}, reply: rejectArguments(1),
			exp: subscription.List{btc}, expErrs: []error{errSubscriptionNotAcknowledged, errWebsocketRequestRejected}, expFailed: "subscribe " + ethTickers,
			expOutcomes: map[SubscriptionArgument]bool{btcArgument: true, ethArgument: false},
		},
		{
			name: "the first of two arguments refused", arguments: []SubscriptionArgument{btcArgument, ethArgument}, subs: subscription.List{btc, eth}, reply: rejectArguments(0),
			exp: subscription.List{eth}, expErrs: []error{errSubscriptionNotAcknowledged, errWebsocketRequestRejected}, expFailed: "subscribe " + btcTickers,
			expOutcomes: map[SubscriptionArgument]bool{btcArgument: false, ethArgument: true},
		},
		{
			name: "a request which fails to send", arguments: []SubscriptionArgument{btcArgument}, subs: subscription.List{btc},
			reply: func(*WebsocketSubscriptionRequest) ([][]byte, error) { return nil, errSend },
			exp:   subscription.List{}, expErrs: []error{errSubscriptionNotAcknowledged, errSend}, expFailed: "subscribe " + btcTickers,
			expOutcomes: map[SubscriptionArgument]bool{btcArgument: false},
		},
		{
			name: "a reply which does not decode", arguments: []SubscriptionArgument{btcArgument}, subs: subscription.List{btc},
			reply: func(*WebsocketSubscriptionRequest) ([][]byte, error) {
				return [][]byte{[]byte(`{"event":"subscribe","arg":{"channel":"tickers","instId":"B"}}`)}, nil
			},
			exp: subscription.List{}, expErrs: []error{errSubscriptionNotAcknowledged, currency.ErrCreatingPair}, expFailed: "subscribe " + btcTickers,
			expOutcomes: map[SubscriptionArgument]bool{btcArgument: false},
		},
		{
			name: "an acknowledgement after a reply which does not decode", arguments: []SubscriptionArgument{btcArgument, ethArgument}, subs: subscription.List{btc, eth},
			reply: func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
				replies, err := acknowledgeArguments(req)
				if err != nil {
					return nil, err
				}
				replies[0] = []byte(`{"id":"` + req.ID + `","event":"subscribe","arg":{"channel":"tickers","instId":"B"}}`)
				return replies, nil
			},
			exp: subscription.List{eth}, expErrs: []error{errSubscriptionNotAcknowledged, currency.ErrCreatingPair}, expFailed: "subscribe " + btcTickers,
			expOutcomes: map[SubscriptionArgument]bool{btcArgument: false, ethArgument: true},
		},
		{
			name: "a reply which does not decode after a refusal", arguments: []SubscriptionArgument{btcArgument, ethArgument}, subs: subscription.List{btc, eth},
			reply: func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
				replies, err := rejectArguments(0)(req)
				if err != nil {
					return nil, err
				}
				replies[1] = []byte(`{"id":"` + req.ID + `","event":"subscribe","arg":{"channel":"tickers","instId":"B"}}`)
				return replies, nil
			},
			exp: subscription.List{}, expErrs: []error{errSubscriptionNotAcknowledged, currency.ErrCreatingPair, errWebsocketRequestRejected}, expFailed: "subscribe " + btcTickers + ", " + ethTickers,
			expOutcomes: map[SubscriptionArgument]bool{btcArgument: false, ethArgument: false},
		},
		{
			name: "a refusal beside a subscription whose argument does not decode", arguments: []SubscriptionArgument{btcArgument}, reply: rejectArguments(0),
			subs:    subscription.List{btc, {Channel: channelTickers, QualifiedChannel: `{"channel":"tickers","instId":"B"}`}},
			expErrs: []error{errWebsocketRequestRejected, currency.ErrCreatingPair}, expOutcomes: map[SubscriptionArgument]bool{btcArgument: false},
		},
		{
			name: "an acknowledgement of an argument not sent", arguments: []SubscriptionArgument{btcArgument}, subs: subscription.List{btc},
			reply: func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
				return [][]byte{[]byte(`{"id":"` + req.ID + `","event":"subscribe","arg":` + ethTickers + `}`)}, nil
			},
			exp: subscription.List{}, expErrs: []error{errSubscriptionNotAcknowledged}, expFailed: "subscribe " + btcTickers,
			expOutcomes: map[SubscriptionArgument]bool{btcArgument: false},
		},
		{
			name: "an unsubscribe from two instruments OKX no longer lists and one it does", operation: operationUnsubscribe, arguments: []SubscriptionArgument{btcArgument, ethArgument, solArgument}, subs: subscription.List{btc, eth, sol}, reply: refuse("60035", "", "60035"),
			exp: subscription.List{btc, eth, sol}, expOutcomes: map[SubscriptionArgument]bool{btcArgument: true, ethArgument: true, solArgument: true},
		},
		{
			name: "an unsubscribe from two instruments OKX no longer lists beside another refusal", operation: operationUnsubscribe, arguments: []SubscriptionArgument{btcArgument, ethArgument, solArgument}, subs: subscription.List{btc, eth, sol}, reply: refuse("60035", "64007", "60035"),
			exp: subscription.List{}, expErrs: []error{errSubscriptionNotAcknowledged, errWebsocketRequestRejected}, expFailed: "unsubscribe " + btcTickers + ", " + ethTickers + ", " + solTickers, expCodes: map[string]int{"60035": 2, "64007": 1},
			expOutcomes: map[SubscriptionArgument]bool{btcArgument: false, ethArgument: false, solArgument: false},
		},
		{
			name: "an unsubscribe from what OKX no longer lists beside one it leaves unanswered", operation: operationUnsubscribe, arguments: []SubscriptionArgument{btcArgument, ethArgument}, subs: subscription.List{btc, eth},
			reply: func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
				replies, err := refuse("60035")(req)
				return slices.Delete(replies, 1, len(replies)), err
			},
			limit: time.Nanosecond,
			exp:   subscription.List{}, expErrs: []error{errSubscriptionNotAcknowledged, errWebsocketRequestRejected, websocket.ErrSignatureTimeout}, expFailed: "unsubscribe " + btcTickers + ", " + ethTickers, expCodes: map[string]int{"60035": 1},
			expOutcomes: map[SubscriptionArgument]bool{btcArgument: false, ethArgument: false},
		},
		{
			name: "a subscribe refused with the code for an unsubscribe from what OKX no longer lists", arguments: []SubscriptionArgument{btcArgument, ethArgument}, subs: subscription.List{btc, eth}, reply: refuse("60035"),
			exp: subscription.List{eth}, expErrs: []error{errSubscriptionNotAcknowledged, errWebsocketRequestRejected}, expFailed: "subscribe " + btcTickers, expCodes: map[string]int{"60035": 1},
			expOutcomes: map[SubscriptionArgument]bool{btcArgument: false, ethArgument: true},
		},
		{
			name: "a subscription whose argument an earlier request sent shares its outcome", subs: subscription.List{btc, eth}, outcomes: map[SubscriptionArgument]bool{btcArgument: true, ethArgument: false},
			exp: subscription.List{btc}, expErrs: []error{errSubscriptionNotAcknowledged}, expFailed: "subscribe " + ethTickers,
			expOutcomes: map[SubscriptionArgument]bool{btcArgument: true, ethArgument: false},
		},
		{
			name: "a subscription whose argument no request sent shares the connection's subscription to it", arguments: []SubscriptionArgument{btcArgument}, subs: subscription.List{btc, eth},
			exp: subscription.List{btc, eth}, expOutcomes: map[SubscriptionArgument]bool{btcArgument: true},
		},
		{
			name: "an ended context sends nothing", arguments: []SubscriptionArgument{btcArgument}, subs: subscription.List{btc}, cancelled: true,
			expErrs: []error{context.Canceled}, expOutcomes: map[SubscriptionArgument]bool{},
		},
		{
			name: "an argument which does not decode", subs: subscription.List{{Channel: channelTickers, QualifiedChannel: `{"channel":"tickers","instId":"B"}`}},
			expErrs: []error{currency.ErrCreatingPair}, expOutcomes: map[SubscriptionArgument]bool{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			ex.WebsocketResponseMaxLimit = cmp.Or(tc.limit, ex.WebsocketResponseMaxLimit)
			outcomes := make(map[SubscriptionArgument]bool)
			maps.Copy(outcomes, tc.outcomes)
			conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: tc.reply}
			operation := cmp.Or(tc.operation, operationSubscribe)
			req := &WebsocketSubscriptionRequest{ID: "1512", Operation: operation, Arguments: tc.arguments, subs: tc.subs}
			done, err := ex.sendSubscriptionRequest(ctx, conn, req, outcomes)
			if len(tc.expErrs) == 0 {
				require.NoError(t, err, "sendSubscriptionRequest must not error")
			}
			for _, expErr := range tc.expErrs {
				require.ErrorIs(t, err, expErr, "sendSubscriptionRequest must return each expected error")
			}
			if tc.expFailed != "" {
				assert.ErrorContains(t, err, tc.expFailed, "the error should name the operation and each argument OKX did not acknowledge")
			}
			for code, n := range tc.expCodes {
				assert.Equalf(t, n, strings.Count(err.Error(), `code "`+code+`"`), "the error should carry code %s for each argument OKX refused with it", code)
			}
			assert.Equal(t, tc.exp, done, "sendSubscriptionRequest should return the acknowledged subscriptions")
			assert.Equal(t, tc.expOutcomes, outcomes, "sendSubscriptionRequest should record the outcome of each argument sent")
			var sent []WebsocketSubscriptionRequest
			if len(tc.arguments) != 0 && !tc.cancelled {
				sent = []WebsocketSubscriptionRequest{{ID: "1512", Operation: operation, Arguments: tc.arguments, subs: tc.subs}}
			}
			assert.Equal(t, sent, conn.Requests(), "sendSubscriptionRequest should send the request once, and only when it has arguments")
			assert.Len(t, ex.subscriptionRequests.sent, len(sent), "a request sent should stay recorded until it is settled")
		})
	}
}

func TestAwaitSubscriptionReplies(t *testing.T) {
	t.Parallel()
	ack := func(id string) []byte {
		return []byte(`{"id":"` + id + `","event":"subscribe","arg":{"channel":"tickers","instId":"BTC-USDT"},"connId":"a4d3ae55"}`)
	}
	for _, tc := range []struct {
		name          string
		delivered     int
		late          int
		cancel        bool
		sendErr       error
		limit         time.Duration
		expErr        error
		expWait       time.Duration
		expUnanswered bool
	}{
		{name: "a reply for each argument", delivered: 2},
		{name: "a missing reply", delivered: 1, expErr: websocket.ErrSignatureTimeout, expWait: 3 * time.Second, expUnanswered: true},
		{name: "a missing reply with a longer limit set on the exchange", delivered: 1, limit: 10 * time.Second, expErr: websocket.ErrSignatureTimeout, expWait: 10 * time.Second, expUnanswered: true},
		{name: "an ended context", cancel: true, expErr: context.Canceled, expUnanswered: true},
		{name: "an ended context keeps the replies received", cancel: true, delivered: 1, expErr: context.Canceled, expUnanswered: true},
		{name: "an ended context after a reply for each argument", cancel: true, delivered: 2},
		{name: "replies arriving as the wait ends are kept", late: 2},
		{name: "a request which cannot be sent", sendErr: common.ErrFatal, expErr: common.ErrFatal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			ex.WebsocketResponseMaxLimit = cmp.Or(tc.limit, ex.WebsocketResponseMaxLimit)
			boundedSynctest(t, func(t *testing.T) { //nolint:thelper // A test the helper runs, not a helper
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				req := &WebsocketSubscriptionRequest{ID: "1512", Operation: operationSubscribe, Arguments: []SubscriptionArgument{{Channel: channelTickers, InstrumentID: mainPair}, {Channel: channelTrades, InstrumentID: mainPair}}}
				waitCtx := ctx
				if tc.late != 0 {
					waitCtx = newLateReplyContext(func() {
						for range tc.late {
							assert.True(t, ex.subscriptionRequests.route(req.ID, ack(req.ID)), "a late reply should be routed to the request")
						}
					})
				}
				conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
					if tc.cancel {
						cancel()
					}
					replies := make([][]byte, tc.delivered)
					for i := range replies {
						replies[i] = ack(req.ID)
					}
					return replies, tc.sendErr
				}}
				start := time.Now()
				replies, err := ex.awaitSubscriptionReplies(waitCtx, conn, req)
				assert.Equal(t, tc.expWait, time.Since(start), "awaitSubscriptionReplies should wait for a missing reply for the response limit alone")
				require.ErrorIs(t, err, tc.expErr, "awaitSubscriptionReplies must return the expected error")
				expReplies := tc.delivered + tc.late
				if tc.sendErr != nil {
					expReplies = 0
				}
				require.Len(t, replies, expReplies, "awaitSubscriptionReplies must return the replies received")
				for _, reply := range replies {
					assert.Equal(t, ack(req.ID), reply, "awaitSubscriptionReplies should return each reply as received")
				}
				assert.Equal(t, tc.expUnanswered, req.unanswered, "awaitSubscriptionReplies should mark a request sent with an argument it stopped awaiting a reply to unanswered")
				assert.False(t, ex.subscriptionRequests.route(req.ID, ack(req.ID)), "the request should no longer await replies")
				assert.Equal(t, map[string]*sentSubscriptionRequest{req.ID: {conn: conn, request: req}}, ex.subscriptionRequests.sent, "the request should stay recorded until it is settled")
			})
		})
	}
}

func TestSubscriptionArgumentIdentity(t *testing.T) {
	t.Parallel()
	argument := SubscriptionArgument{
		Channel: channelPositions, InstrumentType: instTypeSwap, InstrumentFamily: "BTC-USDT", InstrumentID: perpetualSwapPair, SpreadID: spreadPair,
		AlgoID: "449327675342323712", Currency: currency.USDT, ExtraParams: `{"updateInterval":"0"}`, UserID: "4470****9584",
	}
	sent, exp := argument, argument
	exp.ExtraParams, exp.UserID = "", ""
	assert.Equal(t, exp, subscriptionArgumentIdentity(&argument), "subscriptionArgumentIdentity should leave out the members OKX's replies need not echo alone")
	assert.Equal(t, sent, argument, "subscriptionArgumentIdentity should leave the argument as it was")
}

func TestEndChannelSubscriptions(t *testing.T) {
	t.Parallel()
	positions := func(a asset.Item, instType string) *subscription.Subscription {
		return &subscription.Subscription{Channel: channelPositions, Asset: a, QualifiedChannel: `{"channel":"positions","instType":"` + instType + `"}`}
	}
	for name, conn := range map[string]websocket.Connection{"no connection": nil, "a typed-nil connection": (*subscriptionRecorderConnection)(nil)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			assert.Same(t, errChannelConnectionLimit, ex.endChannelSubscriptions(conn, channelPositions, errChannelConnectionLimit), "endChannelSubscriptions should return the error alone without a connection")
		})
	}

	t.Run("forgets the order books of the ended subscriptions", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		books := &subscription.Subscription{Channel: channelOrderBooks, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"books","instId":"BTC-USDT"}`}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, books), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.Subscriptions().Add(books), "the connection must hold the subscription")
		ex.orderBookStates.load(mainPair.String(), channelOrderBooks, books.QualifiedChannel)
		require.ErrorIs(t, ex.endChannelSubscriptions(conn, channelOrderBooks, errChannelConnectionLimit), errChannelConnectionLimit, "endChannelSubscriptions must return the error ending the channel")
		assert.Empty(t, ex.orderBookStates.sources, "endChannelSubscriptions should forget the books the ended subscriptions kept")
	})

	for name, argument := range map[string]string{
		"a member name in another case": `{"Channel":"books","instId":"BTC-USDT"}`,
		"a repeated member":             `{"channel":"tickers","channel":"books","instId":"BTC-USDT"}`,
	} {
		t.Run("ends a subscription whose argument names the channel with "+name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
			require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
			books := &subscription.Subscription{Channel: channelOrderBooks, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: argument}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, books), "AddSuccessfulSubscriptions must not error")
			require.NoError(t, conn.Subscriptions().Add(books), "the connection must hold the subscription")
			ex.orderBookStates.load(mainPair.String(), channelOrderBooks, "")
			err := ex.endChannelSubscriptions(conn, channelOrderBooks, errChannelConnectionLimit)
			require.ErrorIs(t, err, errChannelConnectionLimit, "endChannelSubscriptions must return the error ending the channel")
			assert.ErrorContains(t, err, "ended "+argument, "the error should name the ended subscription")
			assert.Nil(t, ex.Websocket.GetSubscription(books), "the ended subscription should no longer be tracked")
			assert.Empty(t, conn.Subscriptions().List(), "the connection should release the ended subscription")
			assert.Empty(t, ex.orderBookStates.sources, "endChannelSubscriptions should forget the book the ended subscription kept")
		})
	}

	t.Run("the tracked subscriptions to the channel on the connection end", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(privateConnection, conn), "TrackTestConnection must not error")
		swap, untracked := positions(asset.PerpetualSwap, instTypeSwap), positions(asset.Futures, instTypeFutures)
		orders := &subscription.Subscription{Channel: channelOrders, Asset: asset.PerpetualSwap, QualifiedChannel: `{"channel":"orders","instType":"SWAP"}`}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, swap, orders), "AddSuccessfulSubscriptions must not error")
		for _, s := range []*subscription.Subscription{swap, untracked, orders} {
			require.NoError(t, conn.Subscriptions().Add(s), "the connection must hold the subscription")
		}
		err := ex.endChannelSubscriptions(conn, channelPositions, errChannelConnectionLimit)
		require.ErrorIs(t, err, errChannelConnectionLimit, "endChannelSubscriptions must return the error ending the channel")
		assert.ErrorContains(t, err, `ended {"channel":"positions","instType":"SWAP"}`, "the error should name the ended subscription")
		assert.NotContains(t, err.Error(), "FUTURES", "the error should not name a subscription the websocket does not track")
		assert.Nil(t, ex.Websocket.GetSubscription(swap), "the ended subscription should no longer be tracked")
		assert.Equal(t, subscription.UnsubscribedState, swap.State(), "the ended subscription should be unsubscribed")
		assert.ElementsMatch(t, subscription.List{untracked, orders}, conn.Subscriptions().List(), "the connection should release the ended subscription alone")
	})

	t.Run("ends a tracked subscription an earlier setup's subscription matches by its default key", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		public := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, public), "TrackTestConnection must not error")
		business := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(businessConnection, business), "TrackTestConnection must not error")
		shadow := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spread, Pairs: currency.Pairs{spreadPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT"}`}
		spreadTickers := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spread, Pairs: currency.Pairs{spreadPair}, QualifiedChannel: `{"channel":"sprd-tickers","sprdId":"BTC-USDT_BTC-USDT-SWAP"}`}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(public, shadow), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, public.Subscriptions().Add(shadow), "the public connection must hold its subscription")
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(business, spreadTickers), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, business.Subscriptions().Add(spreadTickers), "the business connection must hold its subscription")
		require.NotSame(t, spreadTickers, ex.Websocket.GetSubscription(spreadTickers), "the earlier setup's subscription must match the default key first")
		err := ex.endChannelSubscriptions(business, channelSpreadTickers, errChannelConnectionLimit)
		require.ErrorIs(t, err, errChannelConnectionLimit, "endChannelSubscriptions must return the error ending the channel")
		assert.ErrorContains(t, err, "ended "+spreadTickers.QualifiedChannel, "the error should name the ended subscription")
		assert.Empty(t, business.Subscriptions().List(), "the business connection should release the ended subscription")
		assert.Same(t, shadow, ex.Websocket.GetSubscription(shadow), "the public subscription should stay tracked")
	})

	t.Run("ends a tracked subscription held under a key of the caller's", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		business := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(businessConnection, business), "TrackTestConnection must not error")
		spreadTickers := &subscription.Subscription{Key: "caller key", Channel: subscription.TickerChannel, Asset: asset.Spread, Pairs: currency.Pairs{spreadPair}, QualifiedChannel: `{"channel":"sprd-tickers","sprdId":"BTC-USDT_BTC-USDT-SWAP"}`}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(business, spreadTickers), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, business.Subscriptions().Add(spreadTickers), "the business connection must hold its subscription")
		err := ex.endChannelSubscriptions(business, channelSpreadTickers, errChannelConnectionLimit)
		require.ErrorIs(t, err, errChannelConnectionLimit, "endChannelSubscriptions must return the error ending the channel")
		assert.ErrorContains(t, err, "ended "+spreadTickers.QualifiedChannel, "the error should name the ended subscription")
		assert.Empty(t, business.Subscriptions().List(), "the business connection should release the ended subscription")
		assert.Nil(t, ex.Websocket.GetSubscription("caller key"), "the ended subscription should no longer be tracked")
	})

	t.Run("returns the error of a subscription the manager holds for another connection beside the channel's", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		private := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(privateConnection, private), "TrackTestConnection must not error")
		business := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(businessConnection, business), "TrackTestConnection must not error")
		swap := positions(asset.PerpetualSwap, instTypeSwap)
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(business, positions(asset.Futures, instTypeFutures)), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(private, swap), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, business.Subscriptions().Add(swap), "the business connection must hold the subscription")
		err := ex.endChannelSubscriptions(business, channelPositions, errChannelConnectionLimit)
		require.ErrorIs(t, err, errChannelConnectionLimit, "endChannelSubscriptions must return the error ending the channel")
		assert.ErrorIs(t, err, subscription.ErrNotFound, "endChannelSubscriptions should return the error removing the subscription")
		assert.Empty(t, business.Subscriptions().List(), "the business connection should release the subscription")
	})

	t.Run("a subscription to the channel being subscribed is marked ended", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		ex.subscriptionRequests.send(conn, &WebsocketSubscriptionRequest{ID: "1", Operation: operationSubscribe, subs: subscription.List{positions(asset.PerpetualSwap, instTypeSwap)}})
		assert.Same(t, errChannelConnectionLimit, ex.endChannelSubscriptions(conn, channelPositions, errChannelConnectionLimit), "endChannelSubscriptions should return the error alone when nothing tracked ended")
		assert.Equal(t, map[string]error{channelPositions: errChannelConnectionLimit}, ex.subscriptionRequests.settle("1"), "the request being answered should record the ended channel")
	})
}

func TestChunkRequests(t *testing.T) {
	t.Parallel()

	t.Run("carries the instrument of every pair subscription", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		subs, err := ex.generateSubscriptions(t.Context(), publicConnection)
		require.NoError(t, err, "generateSubscriptions must not error")
		var checked int
		for _, sub := range subs {
			if len(sub.Pairs) == 0 {
				continue
			}
			reqs, err := ex.chunkRequests(nil, subscription.List{sub}, operationSubscribe)
			require.NoError(t, err, "chunkRequests must not error")
			for _, req := range reqs {
				for _, arg := range req.Arguments {
					require.Falsef(t, arg.InstrumentID.IsEmpty() && arg.SpreadID.IsEmpty(), "%s must keep its instrument through the template round-trip; got %q", sub.Channel, sub.QualifiedChannel)
					checked++
				}
			}
		}
		require.Positive(t, checked, "must exercise at least one pair specific subscription")
	})

	t.Run("splits requests above the byte limit", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		// Few long arguments, as chunkRequests encodes a request again for each argument it gains
		subs := make(subscription.List, 40)
		arguments := make([]SubscriptionArgument, len(subs))
		for i := range subs {
			arg := SubscriptionArgument{Channel: channelTickers, InstrumentID: currency.NewPairWithDelimiter(fmt.Sprintf("TEST%d", i), "USDT-SWAP", currency.DashDelimiter), ExtraParams: `{"updateInterval":` + strings.Repeat(" ", 2000) + `"0"}`}
			qualifiedChannel, err := json.Marshal(&arg)
			require.NoError(t, err, "the argument must encode")
			subs[i], arguments[i] = &subscription.Subscription{Channel: channelTickers, Asset: asset.PerpetualSwap, Pairs: currency.Pairs{arg.InstrumentID}, QualifiedChannel: string(qualifiedChannel)}, arg
		}
		reqs, err := ex.chunkRequests(nil, subs, operationSubscribe)
		require.NoError(t, err, "chunkRequests must not error")
		require.Len(t, reqs, 2, "40 arguments of 2 KB must exceed one request's 64 KiB")
		var sent []SubscriptionArgument
		var tracked subscription.List
		for _, req := range reqs {
			assert.Len(t, req.ID, 32, "a request should carry an ID for its replies to echo")
			b, err := json.Marshal(req)
			require.NoError(t, err, "a request must encode")
			assert.LessOrEqual(t, len(b), maxConnByteLen, "a request should fit the byte limit with its ID")
			assert.Len(t, req.subs, len(req.Arguments), "a request should track each subscription it sends")
			sent, tracked = append(sent, req.Arguments...), append(tracked, req.subs...)
		}
		assert.Equal(t, arguments, sent, "every argument should be sent once, in order")
		assert.Equal(t, subs, tracked, "every subscription should be tracked once, in order")
		assert.NotEqual(t, reqs[0].ID, reqs[1].ID, "each request should carry its own ID")
	})

	t.Run("sends an argument for each distinct subscription", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			subs subscription.List
			exp  []SubscriptionArgument
		}{
			{
				name: "candle intervals of one instrument",
				subs: subscription.List{
					{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Interval: kline.OneMin},
					{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Interval: kline.FiveMin},
				},
				exp: []SubscriptionArgument{{Channel: "candle1m", InstrumentID: mainPair}, {Channel: "candle5m", InstrumentID: mainPair}},
			},
			{
				name: "spot and margin candles of one interval",
				subs: subscription.List{
					{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Interval: kline.OneMin},
					{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, Interval: kline.OneMin},
				},
				exp: []SubscriptionArgument{{Channel: "candle1m", InstrumentID: mainPair}},
			},
			{
				name: "spot and margin candles of different intervals",
				subs: subscription.List{
					{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Interval: kline.OneMin},
					{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, Interval: kline.FiveMin},
				},
				exp: []SubscriptionArgument{{Channel: "candle1m", InstrumentID: mainPair}, {Channel: "candle5m", InstrumentID: mainPair}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				ex.Features.Subscriptions = tc.subs
				subs, err := ex.generateSubscriptions(t.Context(), businessConnection)
				require.NoError(t, err, "generateSubscriptions must not error")
				require.Len(t, subs, len(tc.subs), "each configured subscription must be generated")
				reqs, err := ex.chunkRequests(nil, subs, operationSubscribe)
				require.NoError(t, err, "chunkRequests must not error")
				require.Len(t, reqs, 1, "the subscriptions must fit one request")
				assert.Equal(t, tc.exp, reqs[0].Arguments, "each distinct argument should be sent once")
				assert.Equal(t, subs, reqs[0].subs, "the request should track every subscription")
			})
		}
	})

	t.Run("rejects an unexpanded subscription", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		_, err := ex.chunkRequests(nil, subscription.List{{Channel: channelTickers}}, operationSubscribe)
		assert.Error(t, err, "a subscription without a qualified channel should not encode")
	})

	t.Run("an expanded argument without what its channel requires is not subscribed", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name             string
			qualifiedChannel string
			expErr           error
		}{
			{name: "event contract markets of another instrument type", qualifiedChannel: `{"channel":"event-contract-markets","instType":"SPOT"}`, expErr: errSubscriptionParameter},
			{name: "event contract markets without an instrument type", qualifiedChannel: `{"channel":"event-contract-markets"}`, expErr: errSubscriptionParameter},
			{name: "option summary without an instrument family", qualifiedChannel: `{"channel":"opt-summary"}`, expErr: errSubscriptionParameter},
			{name: "grid positions without an algo ID", qualifiedChannel: `{"channel":"grid-positions"}`, expErr: errSubscriptionParameter},
			{name: "grid sub orders without an algo ID", qualifiedChannel: `{"channel":"grid-sub-orders"}`, expErr: errSubscriptionParameter},
			{name: "an instrument channel without an instrument", qualifiedChannel: `{"channel":"tickers"}`, expErr: currency.ErrCurrencyPairEmpty},
			{name: "an index channel without an index", qualifiedChannel: `{"channel":"index-tickers"}`, expErr: currency.ErrCurrencyPairEmpty},
			{name: "an instrument and type channel without a type", qualifiedChannel: `{"channel":"option-trades","instFamily":"BTC-USD"}`, expErr: errSubscriptionParameter},
			{name: "a spread channel without a spread", qualifiedChannel: `{"channel":"sprd-books5"}`, expErr: currency.ErrCurrencyPairEmpty},
			{name: "an asset channel without a type", qualifiedChannel: `{"channel":"orders"}`, expErr: errInvalidInstrumentType},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				valid := &subscription.Subscription{Channel: channelTickers, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT"}`}
				invalid := &subscription.Subscription{QualifiedChannel: tc.qualifiedChannel}
				_, err := ex.chunkRequests(nil, subscription.List{valid, invalid}, operationSubscribe)
				require.ErrorIs(t, err, tc.expErr, "chunkRequests must refuse to subscribe an argument OKX would refuse")
				reqs, err := ex.chunkRequests(nil, subscription.List{invalid}, operationUnsubscribe)
				require.NoError(t, err, "chunkRequests must not refuse to unsubscribe an argument")
				require.Len(t, reqs, 1, "the unsubscription must be one request")
				assert.Equal(t, subscription.List{invalid}, reqs[0].subs, "the unsubscription should carry the argument as subscribed")
			})
		}
	})

	t.Run("requests are sized as the connection sends them", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			encoded     int
			expRequests int
		}{
			{name: "an encoding a byte under the limit fits beside the writer's newline", encoded: maxConnByteLen - 1, expRequests: 1},
			{name: "an encoding at the limit leaves no room for the writer's newline", encoded: maxConnByteLen, expRequests: 2},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				greeks, account := SubscriptionArgument{Channel: channelAccountGreeks}, SubscriptionArgument{Channel: channelAccount, ExtraParams: `{"updateInterval":"0"}`}
				encoded, err := json.Marshal(&WebsocketSubscriptionRequest{ID: ex.MessageID(), Operation: operationSubscribe, Arguments: []SubscriptionArgument{greeks, account}})
				require.NoError(t, err, "the request must encode")
				account.ExtraParams = `{"updateInterval":` + strings.Repeat(" ", tc.encoded-len(encoded)) + `"0"}`
				subs := make(subscription.List, 0, 2)
				for _, arg := range []SubscriptionArgument{greeks, account} {
					qualifiedChannel, err := json.Marshal(&arg)
					require.NoError(t, err, "the argument must encode")
					subs = append(subs, &subscription.Subscription{Channel: arg.Channel, QualifiedChannel: string(qualifiedChannel)})
				}
				reqs, err := ex.chunkRequests(nil, subs, operationSubscribe)
				require.NoError(t, err, "chunkRequests must not error")
				require.Len(t, reqs, tc.expRequests, "chunkRequests must split a request the connection would send beyond the limit")
				for i := range reqs {
					written, err := json.Marshal(&reqs[i])
					require.NoError(t, err, "a request must encode")
					assert.LessOrEqual(t, len(written)+1, maxConnByteLen, "a request should fit the limit with the newline the connection's writer ends it with")
				}
			})
		}
	})

	t.Run("an argument too long for a request of its own is refused", func(t *testing.T) {
		t.Parallel()
		for _, operation := range []string{operationSubscribe, operationUnsubscribe} {
			t.Run(operation, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				tickers := &subscription.Subscription{Channel: channelTickers, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT"}`}
				qualifiedChannel, err := json.Marshal(&SubscriptionArgument{Channel: channelAccount, ExtraParams: `{"updateInterval":` + strings.Repeat(" ", maxConnByteLen) + `"0"}`})
				require.NoError(t, err, "the argument must encode")
				account := &subscription.Subscription{Channel: channelAccount, QualifiedChannel: string(qualifiedChannel)}
				_, err = ex.chunkRequests(nil, subscription.List{tickers, account}, operation)
				require.ErrorIs(t, err, errSubscriptionArgumentTooLong, "chunkRequests must refuse an argument no request can carry")
				conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
				require.ErrorIs(t, ex.handleSubscription(t.Context(), conn, operation, subscription.List{tickers, account}), errSubscriptionArgumentTooLong, "handleSubscription must refuse an argument no request can carry")
				assert.Empty(t, conn.Requests(), "nothing should be sent")
			})
		}
	})

	t.Run("an argument OKX may echo as another's goes in a later request", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		account := &subscription.Subscription{Channel: channelAccount, QualifiedChannel: `{"channel":"account","ccy":"USDT"}`}
		configured := &subscription.Subscription{Channel: channelAccount, QualifiedChannel: `{"channel":"account","ccy":"USDT","extraParams":"{\"updateInterval\":\"0\"}"}`}
		user := &subscription.Subscription{Channel: channelAccount, QualifiedChannel: `{"channel":"account","ccy":"USDT","uid":"77982378738415879"}`}
		tickers := &subscription.Subscription{Channel: channelTickers, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT"}`}
		reqs, err := ex.chunkRequests(nil, subscription.List{account, tickers, configured, user}, operationSubscribe)
		require.NoError(t, err, "chunkRequests must not error")
		require.Len(t, reqs, 3, "each argument echoed alike must start a request of its own")
		exp := []WebsocketSubscriptionRequest{
			{ID: reqs[0].ID, Operation: operationSubscribe, Arguments: []SubscriptionArgument{{Channel: channelAccount, Currency: currency.USDT}, {Channel: channelTickers, InstrumentID: mainPair}}, subs: subscription.List{account, tickers}},
			{ID: reqs[1].ID, Operation: operationSubscribe, Arguments: []SubscriptionArgument{{Channel: channelAccount, Currency: currency.USDT, ExtraParams: `{"updateInterval":"0"}`}}, subs: subscription.List{configured}},
			{ID: reqs[2].ID, Operation: operationSubscribe, Arguments: []SubscriptionArgument{{Channel: channelAccount, Currency: currency.USDT, UserID: "77982378738415879"}}, subs: subscription.List{user}},
		}
		assert.Equal(t, exp, reqs, "no request should carry two arguments OKX may echo alike")
	})

	t.Run("an argument a subscription on the connection keeps is not sent", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		spot := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT"}`}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, spot), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.Subscriptions().Add(spot), "the connection must hold the spot subscription")
		margin := &subscription.Subscription{Channel: channelTickers, Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, QualifiedChannel: spot.QualifiedChannel}
		trades := &subscription.Subscription{Channel: channelTrades, Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"trades","instId":"BTC-USDT"}`}
		reqs, err := ex.chunkRequests(conn, subscription.List{margin, trades}, operationSubscribe)
		require.NoError(t, err, "chunkRequests must not error")
		require.Len(t, reqs, 1, "the subscriptions must fit one request")
		exp := []WebsocketSubscriptionRequest{{ID: reqs[0].ID, Operation: operationSubscribe, Arguments: []SubscriptionArgument{{Channel: channelTrades, InstrumentID: mainPair}}, subs: subscription.List{margin, trades}}}
		assert.Equal(t, exp, reqs, "the argument the connection keeps should not be sent again")
	})

	t.Run("an unsubscription of a subscription the connection holds is sent, whatever its spelling of the argument", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		spot := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT"}`}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, spot), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.Subscriptions().Add(spot), "the connection must hold the spot subscription")
		respelt := spot.Clone()
		respelt.QualifiedChannel = `{"instId":"BTC-USDT","channel":"tickers"}`
		reqs, err := ex.chunkRequests(conn, subscription.List{respelt}, operationUnsubscribe)
		require.NoError(t, err, "chunkRequests must not error")
		require.Len(t, reqs, 1, "the unsubscription must fit one request")
		exp := []WebsocketSubscriptionRequest{{ID: reqs[0].ID, Operation: operationUnsubscribe, Arguments: []SubscriptionArgument{{Channel: channelTickers, InstrumentID: mainPair}}, subs: subscription.List{respelt}}}
		assert.Equal(t, exp, reqs, "the unsubscription should be sent for the subscription the stores take off with it")
	})
}

func TestWebsocketHandleData(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		frame    string
		expErr   error
		errText  string
		relayed  bool
		relayErr bool
		notice   *WebsocketNotice
	}{
		{name: "pong", frame: "pong"},
		{name: "subscription rejected", frame: `{"event":"error","code":"60012","msg":"Invalid request: {\"op\": \"subscribe\", \"args\":[{ \"channel\" : \"block-tickers\", \"instId\" : \"LTC-USD-200327\"}]}","connId":"a4d3ae55"}`, expErr: errWebsocketRequestRejected, errText: "60012"},
		{name: "liquidation subscription rejected", frame: `{"event":"error","code":"60012","msg":"Invalid request","arg":{"channel":"liquidation-orders","instType":"SWAP"}}`, expErr: errWebsocketRequestRejected, errText: "liquidation-orders"},
		{name: "unknown error code", frame: `{"event":"error","code":"future-code","msg":"Request rejected"}`, expErr: errWebsocketRequestRejected},
		{name: "error without a code", frame: `{"event":"error","msg":"Request rejected"}`, expErr: errWebsocketRequestRejected},
		{name: "channel connection count", frame: `{"event":"channel-conn-count","channel":"orders","connCount":"2","connId":"abcd1234"}`},
		{name: "channel connection limit", frame: `{"event":"channel-conn-count-error","channel":"orders","connCount":"30","connId":"a4d3ae55"}`, expErr: errChannelConnectionLimit, errText: "orders"},
		{name: "subscription acknowledged", frame: `{"event":"subscribe","arg":{"channel":"liquidation-orders","instType":"SWAP"},"connId":"accb8e21"}`},
		{name: "unsubscription acknowledged", frame: `{"event":"unsubscribe","arg":{"channel":"liquidation-orders","instType":"SWAP"},"connId":"d0b44253"}`},
		{name: "connection notice", frame: `{"event":"notice","code":"64008","msg":"The connection will soon be closed for a service upgrade. Please reconnect.","connId":"a4d3ae55"}`, notice: &WebsocketNotice{Code: "64008", Message: "The connection will soon be closed for a service upgrade. Please reconnect.", ConnectionID: "a4d3ae55"}},
		{name: "port retirement notice", frame: `{"event":"notice","code":"64010","msg":"WebSocket port 8443 will be retired soon. Please migrate to port 443.","connId":"d7d6f1f5"}`, notice: &WebsocketNotice{Code: "64010", Message: "WebSocket port 8443 will be retired soon. Please migrate to port 443.", ConnectionID: "d7d6f1f5"}},
		{name: "public subscription acknowledged", frame: `{"event":"subscribe","arg":{"channel":"liquidation-orders","instType":"SWAP"}}`},
		{name: "public unsubscription acknowledged", frame: `{"event":"unsubscribe","arg":{"channel":"liquidation-orders","instType":"SWAP"}}`},
		{name: "connection notice for a channel", frame: `{"event":"notice","code":"64008","msg":"The connection will soon be closed","arg":{"channel":"liquidation-orders"}}`, notice: &WebsocketNotice{Code: "64008", Message: "The connection will soon be closed"}},
		{name: "empty envelope", frame: `{}`},
		{name: "channel header without data", frame: `{"arg":{"channel":"funding-rate","instId":"BTC-USDT-SWAP"}}`},
		{name: "malformed frame", frame: `{"event":`, relayErr: true},
		{name: "unhandled channel", frame: `{"arg":{"channel":"unknown-channel"},"data":[{}]}`, relayed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			err := ex.wsHandleData(t.Context(), nil, []byte(tc.frame))
			switch {
			case tc.expErr != nil:
				require.ErrorIs(t, err, tc.expErr, "wsHandleData must report the rejection")
				if tc.errText != "" {
					assert.ErrorContains(t, err, tc.errText, "the error should carry the rejection's detail")
				}
			case tc.relayErr:
				require.Error(t, err, "a malformed frame must error")
			default:
				require.NoError(t, err, "wsHandleData must not error")
			}
			if tc.notice != nil {
				require.Len(t, ex.Websocket.DataHandler.C, 1, "a notice must be relayed")
				assert.Equal(t, tc.notice, (<-ex.Websocket.DataHandler.C).Data, "a notice should be relayed as OKX sent it")
				return
			}
			if !tc.relayed {
				assert.Empty(t, ex.Websocket.DataHandler.C, "control frames should not be relayed")
				return
			}
			require.Len(t, ex.Websocket.DataHandler.C, 1, "an unhandled push must be relayed")
			_, ok := (<-ex.Websocket.DataHandler.C).Data.(websocket.UnhandledMessageWarning)
			assert.True(t, ok, "an unhandled push should be relayed as a warning")
		})
	}

	t.Run("documented push frames", func(t *testing.T) {
		t.Parallel()
		for name, frame := range pushDataMap {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				ex.API.AuthenticatedSupport = false
				ex.API.AuthenticatedWebsocketSupport = false
				var conn websocket.Connection
				switch name {
				case "Balance And Position", "Accounts":
					creds := &accounts.Credentials{Key: "test", Secret: "test", ClientID: "test"}
					sharedtestvalues.SetTestCredentials(ex, creds)
					// The account push saves its balances under the login of the connection it arrives on
					conn = new(accountStreamConnection)
					ex.recordWebsocketLogin(conn, creds)
				case "Public Block Trades":
					// Block trades are pushed for the instruments subscribed, which are enabled
					enableWebsocketTestPair(t, ex, asset.Options, currency.NewPairWithDelimiter("BTC", "USD-231020-5000-P", currency.DashDelimiter))
				}
				err := ex.wsHandleData(t.Context(), conn, []byte(frame))
				switch name {
				case "Failure":
					require.ErrorIs(t, err, errWebsocketRequestRejected, "subscription rejection must reach the websocket manager")
					assert.ErrorContains(t, err, "60012", "rejection should preserve the exchange status code")
				default:
					require.NoErrorf(t, err, "%s must not error", name)
				}
			})
		}
	})

	t.Run("swap pushes", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		for name, frame := range map[string]string{
			"Ticker":             `{"arg": {"channel": "tickers","instId": "BTC-USD-SWAP"},"data": [{"instType": "SWAP","instId": "BTC-USD-SWAP","last": "9999.99","lastSz": "0.1","askPx": "9999.99","askSz": "11","bidPx": "8888.88","bidSz": "5","open24h": "9000","high24h": "10000","low24h": "8888.88","volCcy24h": "2222","vol24h": "2222","sodUtc0": "2222","sodUtc8": "2222","ts": "1597026383085"}]}`,
			"Candlesticks":       `{"arg": {"channel": "candle1D","instId": "BTC-USD-SWAP"},"data": [["1597026383085","8533.02","8553.74","8527.17","8548.26","45247","529.5858061"]]}`,
			"Snapshot OrderBook": `{"arg":{"channel":"books","instId":"BTC-USD-SWAP"},"action":"snapshot","data":[{"asks":[["0.07026","5","0","1"],["0.07027","765","0","3"],["0.07028","110","0","1"],["0.0703","1264","0","1"],["0.07034","280","0","1"],["0.07035","2255","0","1"],["0.07036","28","0","1"],["0.07037","63","0","1"],["0.07039","137","0","2"],["0.0704","48","0","1"],["0.07041","32","0","1"],["0.07043","3985","0","1"],["0.07057","257","0","1"],["0.07058","7870","0","1"],["0.07059","161","0","1"],["0.07061","4539","0","1"],["0.07068","1438","0","3"],["0.07088","3162","0","1"],["0.07104","99","0","1"],["0.07108","5018","0","1"],["0.07115","1540","0","1"],["0.07129","5080","0","1"],["0.07145","1512","0","1"],["0.0715","5016","0","1"],["0.07171","5026","0","1"],["0.07192","5062","0","1"],["0.07197","1517","0","1"],["0.0726","1511","0","1"],["0.07314","10376","0","1"],["0.07354","1","0","1"],["0.07466","10277","0","1"],["0.07626","269","0","1"],["0.07636","269","0","1"],["0.0809","1","0","1"],["0.08899","1","0","1"],["0.09789","1","0","1"],["0.10768","1","0","1"]],"bids":[["0.07014","56","0","2"],["0.07011","608","0","1"],["0.07009","110","0","1"],["0.07006","1264","0","1"],["0.07004","2347","0","3"],["0.07003","279","0","1"],["0.07001","52","0","1"],["0.06997","91","0","1"],["0.06996","4242","0","2"],["0.06995","486","0","1"],["0.06992","161","0","1"],["0.06991","63","0","1"],["0.06988","7518","0","1"],["0.06976","186","0","1"],["0.06975","71","0","1"],["0.06973","1086","0","1"],["0.06961","513","0","2"],["0.06959","4603","0","1"],["0.0695","186","0","1"],["0.06946","3043","0","1"],["0.06939","103","0","1"],["0.0693","5053","0","1"],["0.06909","5039","0","1"],["0.06888","5037","0","1"],["0.06886","1526","0","1"],["0.06867","5008","0","1"],["0.06846","5065","0","1"],["0.06826","1572","0","1"],["0.06801","1565","0","1"],["0.06748","67","0","1"],["0.0674","111","0","1"],["0.0672","10038","0","1"],["0.06652","1","0","1"],["0.06625","1526","0","1"],["0.06619","10924","0","1"],["0.05986","1","0","1"],["0.05387","1","0","1"],["0.04848","1","0","1"],["0.04363","1","0","1"]],"ts":"1659792392540","checksum":-1462286744}]}`,
		} {
			require.NoErrorf(t, ex.wsHandleData(t.Context(), nil, []byte(frame)), "%s must not error", name)
		}
	})

	t.Run("typed funding push", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		require.NoError(t, ex.wsHandleData(t.Context(), nil, []byte(`{"arg":{"channel":"funding-rate","instId":"BTC-USDT-SWAP"},"data":[{"instType":"SWAP","instId":"BTC-USDT-SWAP","fundingRate":"0.0001","fundingTime":"1700000000000","ts":"1699999990000"}]}`)), "funding push must decode through its channel type")
		require.Len(t, ex.Websocket.DataHandler.C, 1, "one typed funding response must be relayed")
		response, ok := (<-ex.Websocket.DataHandler.C).Data.(*WebsocketFundingRatePush)
		require.True(t, ok, "funding push must retain its concrete response type")
		require.Len(t, response.Data, 1, "funding push must contain one rate")
		assert.Equal(t, "BTC-USDT-SWAP", response.Argument.InstrumentID.String(), "routing metadata should remain available")
		assert.Equal(t, 0.0001, response.Data[0].FundingRate.Float64(), "funding rate should decode into its numeric type")
	})

	t.Run("event contract market without an upper bound", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		push := `{"arg":{"channel":"event-contract-markets","instType":"EVENTS"},"data":[{"capStrike":"INF","disputed":false,"eventId":"BTC-BETWEEN-DAILY-261129-1600","expTime":"1795939200000","fixTime":"","floorStrike":"66000","hitDir":"","instId":"BTC-BETWEEN-DAILY-261129-1600-66000-INF","listTime":"1795247974000","outcome":"0","seriesId":"BTC-BETWEEN-DAILY","settleValue":"","state":"live"}]}`
		require.NoError(t, ex.wsHandleData(t.Context(), nil, []byte(push)), "the event contract market push must decode through its channel type")
		require.Len(t, ex.Websocket.DataHandler.C, 1, "one event contract market push must be relayed")
		exp := &WebsocketEventContractMarketsPush{
			Argument: SubscriptionArgument{Channel: "event-contract-markets", InstrumentType: "EVENTS"},
			Data: []WebsocketEventContractMarket{
				{
					SeriesID:     "BTC-BETWEEN-DAILY",
					EventID:      "BTC-BETWEEN-DAILY-261129-1600",
					InstrumentID: currency.NewPairWithDelimiter("BTC", "BETWEEN-DAILY-261129-1600-66000-INF", "-"),
					ListTime:     types.Time(time.UnixMilli(1795247974000)),
					ExpiryTime:   types.Time(time.UnixMilli(1795939200000)),
					State:        "live",
					Outcome:      "0",
					FloorStrike:  66000,
					CapStrike:    EventContractCapStrike(math.Inf(1)),
				},
			},
		}
		assert.Equal(t, exp, (<-ex.Websocket.DataHandler.C).Data, "the push should relay OKX's INF as a market without an upper bound")
	})

	t.Run("routes a reply to its request", func(t *testing.T) {
		t.Parallel()
		srv := &websocketTestServer{reply: func(_, _ string, _ json.RawMessage) (string, any) {
			return "0", []map[string]string{{"ordId": "12345", "sCode": "0"}}
		}}
		ex := newWebsocketTestExchange(t, srv, true, nil)
		var resp []*OrderActionResponse
		require.NoError(t, ex.sendWebsocketRequest(t.Context(), privateConnection, placeOrderEPL, "order", []PlaceOrderRequest{}, &resp), "the reply must match its request by ID")
		require.Len(t, resp, 1, "the reply must decode")
		assert.Equal(t, "12345", resp[0].OrderID, "the reply's row should decode")
	})

	t.Run("a reply to a subscription request is routed to the request awaiting it", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		req := &WebsocketSubscriptionRequest{ID: "1512", Operation: operationSubscribe, Arguments: []SubscriptionArgument{{Channel: channelTickers, InstrumentID: mainPair}}, replies: make(chan []byte, 1)}
		ex.subscriptionRequests.send(nil, req)
		reply := []byte(`{"id":"1512","event":"subscribe","arg":{"channel":"tickers","instId":"BTC-USDT"},"connId":"a4d3ae55"}`)
		require.NoError(t, ex.wsHandleData(t.Context(), nil, reply), "a reply to a request awaiting it must be routed")
		require.Len(t, req.replies, 1, "the reply must reach the request")
		assert.Equal(t, reply, <-req.replies, "the request should receive the reply as sent")
	})

	t.Run("a connection count error ends the channel's subscriptions on the connection", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(privateConnection, conn), "TrackTestConnection must not error")
		swap := &subscription.Subscription{Channel: channelPositions, Asset: asset.PerpetualSwap, QualifiedChannel: `{"channel":"positions","instType":"SWAP"}`}
		futures := &subscription.Subscription{Channel: channelPositions, Asset: asset.Futures, QualifiedChannel: `{"channel":"positions","instType":"FUTURES"}`}
		orders := &subscription.Subscription{Channel: channelOrders, Asset: asset.PerpetualSwap, QualifiedChannel: `{"channel":"orders","instType":"SWAP"}`}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, swap, futures, orders), "AddSuccessfulSubscriptions must not error")
		for _, s := range []*subscription.Subscription{swap, futures, orders} {
			require.NoError(t, conn.Subscriptions().Add(s), "the connection must hold the subscription")
		}
		err := ex.wsHandleData(t.Context(), conn, []byte(`{"event":"channel-conn-count-error","channel":"positions","connCount":"30","connId":"a4d3ae55"}`))
		require.ErrorIs(t, err, errChannelConnectionLimit, "wsHandleData must report the ended subscriptions")
		assert.ErrorContains(t, err, `ended {"channel":"positions","instType":"FUTURES"}, {"channel":"positions","instType":"SWAP"}`, "the error should name the ended subscriptions")
		for _, s := range []*subscription.Subscription{swap, futures} {
			assert.Nilf(t, ex.Websocket.GetSubscription(s), "the ended %s subscription should no longer be tracked", s.QualifiedChannel)
		}
		assert.Same(t, orders, ex.Websocket.GetSubscription(orders), "another channel's subscription should stay tracked")
		assert.Equal(t, subscription.List{orders}, conn.Subscriptions().List(), "the connection should hold only the subscription OKX kept")
	})

	t.Run("a connection count error during the subscription leaves it untracked", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		positions := &subscription.Subscription{Channel: channelPositions, Asset: asset.PerpetualSwap, QualifiedChannel: `{"channel":"positions","instType":"SWAP"}`}
		account := &subscription.Subscription{Channel: channelAccount, QualifiedChannel: `{"channel":"account"}`}
		synctest.Test(t, func(t *testing.T) {
			conn := dialWebsocketTestServer(t, ex, privateConnection, func(id, operation string, arguments []json.RawMessage) []string {
				return []string{
					subscriptionReply(id, operation, arguments[0]),
					`{"event":"channel-conn-count-error","channel":"positions","connCount":"30","connId":"a4d3ae55"}`,
					subscriptionReply(id, operation, arguments[1]),
				}
			})
			err := ex.handleSubscription(t.Context(), conn, operationSubscribe, subscription.List{positions, account})
			require.ErrorIs(t, err, errChannelConnectionLimit, "handleSubscription must report the ended subscription")
			assert.ErrorContains(t, err, `ended {"channel":"positions","instType":"SWAP"}`, "the error should name the ended subscription")
			assert.Nil(t, ex.Websocket.GetSubscription(positions), "the ended subscription should not be tracked")
			assert.Same(t, account, ex.Websocket.GetSubscription(account), "the subscription OKX kept should be tracked")
		})
	})

	for _, tc := range []struct{ name, frame string }{
		{"an order reply", `{"id":"1512","op":"order","code":"0","msg":"","data":[]}`},
		{"a login", `{"event":"login","code":"0","msg":"","connId":"a4d3ae55"}`},
		{"a refused login", `{"event":"error","code":"60009","msg":"Login failed.","connId":"a4d3ae55"}`},
	} {
		t.Run("reports "+tc.name+" no request awaits", func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			conn, err := ex.Websocket.CreateTestConnection(privateConnection)
			require.NoError(t, err, "CreateTestConnection must not error")
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), conn, []byte(tc.frame)), websocket.ErrSignatureNotMatched, "wsHandleData should report a reply no request awaits")
		})
	}

	t.Run("returns the error of a relay too full for a notice", func(t *testing.T) {
		t.Parallel()
		err := newFullRelayExchange(t).wsHandleData(t.Context(), nil, []byte(`{"event":"notice","code":"64010","msg":"WebSocket port 8443 will be retired soon. Please migrate to port 443.","connId":"d7d6f1f5"}`))
		assert.ErrorContains(t, err, "channel buffer is full", "wsHandleData should return the relay's error")
	})

	t.Run("a service upgrade notice is relayed and reconnects the websocket", func(t *testing.T) {
		t.Parallel()
		var noticed atomic.Bool
		srv := &websocketTestServer{push: func(string, json.RawMessage) []string {
			if noticed.CompareAndSwap(false, true) {
				return []string{`{"event":"notice","code":"64008","msg":"The connection will soon be closed for a service upgrade. Please reconnect.","connId":"a4d3ae55"}`}
			}
			return nil
		}}
		ex := newWebsocketTestExchange(t, srv, false, subscription.List{{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}}}, func(ex *Exchange) {
			ex.Config.ConnectionMonitorDelay = 10 * time.Millisecond
		})
		select {
		case resp := <-ex.Websocket.DataHandler.C:
			assert.Equal(t, &WebsocketNotice{Code: "64008", Message: "The connection will soon be closed for a service upgrade. Please reconnect.", ConnectionID: "a4d3ae55"}, resp.Data, "the notice should be relayed")
		case <-time.After(time.Minute):
			require.FailNow(t, "the notice must be relayed")
		}
		require.Eventually(t, func() bool { return len(srv.requests(operationSubscribe)) == 2 }, time.Minute, 10*time.Millisecond, "the websocket must reconnect and subscribe again")
		dials, _ := srv.recorded()
		assert.Equal(t, []string{"/ws/v5/public", "/ws/v5/public"}, dials, "the connection should be dialled again")
	})

	t.Run("another notice is relayed without reconnecting", func(t *testing.T) {
		t.Parallel()
		srv := &websocketTestServer{push: func(string, json.RawMessage) []string {
			return []string{`{"event":"notice","code":"64010","msg":"WebSocket port 8443 will be retired soon. Please migrate to port 443.","connId":"d7d6f1f5"}`}
		}}
		ex := newWebsocketTestExchange(t, srv, false, subscription.List{{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}}}, func(ex *Exchange) {
			ex.Config.ConnectionMonitorDelay = 10 * time.Millisecond
		})
		select {
		case resp := <-ex.Websocket.DataHandler.C:
			assert.Equal(t, &WebsocketNotice{Code: "64010", Message: "WebSocket port 8443 will be retired soon. Please migrate to port 443.", ConnectionID: "d7d6f1f5"}, resp.Data, "the notice should be relayed")
		case <-time.After(time.Minute):
			require.FailNow(t, "the notice must be relayed")
		}
		assert.Never(t, func() bool { dials, _ := srv.recorded(); return len(dials) > 1 }, 200*time.Millisecond, 10*time.Millisecond, "the websocket should not reconnect")
	})
}

func TestReconnectWebsocket(t *testing.T) {
	t.Parallel()
	fastMonitor := func(ex *Exchange) { ex.Config.ConnectionMonitorDelay = 10 * time.Millisecond }

	t.Run("reconnects every connection, and again once that is done", func(t *testing.T) {
		t.Parallel()
		srv := new(websocketTestServer)
		ex := newWebsocketTestExchange(t, srv, false, subscription.List{
			{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}},
			{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Interval: kline.OneMin},
		}, fastMonitor)
		for cycle := 1; cycle <= 2; cycle++ {
			ex.reconnectWebsocket()
			require.Eventuallyf(t, func() bool {
				return len(srv.requests(operationSubscribe)) == 2*(cycle+1) && ex.Websocket.IsConnected() && !ex.websocketReconnecting.Load()
			}, time.Minute, 10*time.Millisecond, "reconnection %d must resubscribe both connections", cycle)
		}
		dials, _ := srv.recorded()
		slices.Sort(dials)
		assert.Equal(t, []string{"/ws/v5/business", "/ws/v5/business", "/ws/v5/business", "/ws/v5/public", "/ws/v5/public", "/ws/v5/public"}, dials, "each reconnection should dial every connection again")
	})

	t.Run("a reconnection under way absorbs another", func(t *testing.T) {
		t.Parallel()
		srv := new(websocketTestServer)
		ex := newWebsocketTestExchange(t, srv, false, subscription.List{{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}}}, fastMonitor)
		ex.websocketReconnecting.Store(true)
		ex.reconnectWebsocket()
		assert.Never(t, func() bool { dials, _ := srv.recorded(); return len(dials) > 1 }, 200*time.Millisecond, 10*time.Millisecond, "a second reconnection should not start")
		assert.True(t, ex.Websocket.IsConnected(), "the websocket should stay connected")
	})

	t.Run("a disconnected websocket is left alone", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.reconnectWebsocket()
		assert.False(t, ex.websocketReconnecting.Load(), "no reconnection should start for a websocket which is not connected")
	})
}

// newFullRelayExchange returns an exchange which feeds trades to a relay which
// takes no more
func newFullRelayExchange(t *testing.T) *Exchange {
	t.Helper()
	ex := newWebsocketHandlerExchange(t)
	ex.SetTradeFeedStatus(true)
	for len(ex.Websocket.DataHandler.C) < cap(ex.Websocket.DataHandler.C) {
		require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), struct{}{}), "the relay must take payloads until it is full")
	}
	return ex
}

func TestRelayPush(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	require.Error(t, relayPush[WebsocketMarkPricePush](t.Context(), ex, []byte(`{"data":[{"markPx":true}]}`)), "a push which does not decode must error")
	require.Empty(t, ex.Websocket.DataHandler.C, "a push which does not decode must not be relayed")
	require.NoError(t, relayPush[WebsocketMarkPricePush](t.Context(), ex, []byte(`{"arg":{"channel":"mark-price","instId":"BTC-USDT-SWAP"},"data":[{"instId":"BTC-USDT-SWAP","instType":"SWAP","markPx":"61475.7","ts":"1795405194146"}]}`)), "relayPush must not error")
	require.Len(t, ex.Websocket.DataHandler.C, 1, "relayPush must relay the push")
	exp := &WebsocketMarkPricePush{
		Argument: SubscriptionArgument{Channel: channelMarkPrice, InstrumentID: perpetualSwapPair},
		Data:     []WebsocketMarkPrice{{InstrumentType: instTypeSwap, InstrumentID: perpetualSwapPair, MarkPrice: 61475.7, Timestamp: types.Time(time.UnixMilli(1795405194146))}},
	}
	assert.Equal(t, exp, (<-ex.Websocket.DataHandler.C).Data, "relayPush should relay the decoded push")

	t.Run("returns the error of a full relay", func(t *testing.T) {
		t.Parallel()
		assert.ErrorContains(t, relayPush[WebsocketMarkPricePush](t.Context(), newFullRelayExchange(t), []byte(`{"data":[{"markPx":"61475.7"}]}`)), "channel buffer is full", "relayPush should return the relay's error")
	})
}

func TestRelayPushWithRows(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	rows := func(p *WebsocketGridPositionsPush) int { return len(p.Data) }
	require.ErrorIs(t, relayPushWithRows(t.Context(), ex, []byte(`{"data":[{"algoId":"449327675342323712","last":"NaN"}]}`), rows), types.ErrNonFiniteNumber, "a push which does not decode must error")
	require.NoError(t, relayPushWithRows(t.Context(), ex, []byte(`{"arg":{"channel":"grid-positions","uid":"4470****9584","algoId":"449327675342323712"},"data":[]}`), rows), "an empty push must not error")
	require.Empty(t, ex.Websocket.DataHandler.C, "neither a push which does not decode nor an empty one must be relayed")
	require.NoError(t, relayPushWithRows(t.Context(), ex, []byte(`{"arg":{"channel":"grid-positions","uid":"4470****9584","algoId":"449327675342323712"},"data":[{"algoId":"449327675342323712","last":"29852.7"}]}`), rows), "relayPushWithRows must not error")
	require.Len(t, ex.Websocket.DataHandler.C, 1, "relayPushWithRows must relay a push holding rows")
	exp := &WebsocketGridPositionsPush{
		Argument: SubscriptionArgument{Channel: channelGridPositions, UserID: "4470****9584", AlgoID: "449327675342323712"},
		Data:     []WebsocketGridPosition{{AlgoID: "449327675342323712", LastPrice: 29852.7}},
	}
	assert.Equal(t, exp, (<-ex.Websocket.DataHandler.C).Data, "relayPushWithRows should relay the decoded push")

	t.Run("returns the error of a full relay", func(t *testing.T) {
		t.Parallel()
		assert.ErrorContains(t, relayPushWithRows(t.Context(), newFullRelayExchange(t), []byte(`{"data":[{"last":"29852.7"}]}`), rows), "channel buffer is full", "relayPushWithRows should return the relay's error")
	})
}

func TestChannelName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		sub    *subscription.Subscription
		asset  asset.Item
		exp    string
		expErr error
	}{
		{"spot ticker", &subscription.Subscription{Channel: subscription.TickerChannel}, asset.Spot, channelTickers, nil},
		{"spread ticker", &subscription.Subscription{Channel: subscription.TickerChannel}, asset.Spread, channelSpreadTickers, nil},
		{"perpetual swap trades", &subscription.Subscription{Channel: subscription.AllTradesChannel}, asset.PerpetualSwap, channelTrades, nil},
		{"spread trades", &subscription.Subscription{Channel: subscription.AllTradesChannel}, asset.Spread, channelSpreadPublicTrades, nil},
		{"margin order book", &subscription.Subscription{Channel: subscription.OrderbookChannel}, asset.Margin, channelOrderBooks, nil},
		{"spread order book", &subscription.Subscription{Channel: subscription.OrderbookChannel}, asset.Spread, channelSpreadOrderBooks5, nil},
		{"one minute spot candles", &subscription.Subscription{Channel: subscription.CandlesChannel, Interval: kline.OneMin}, asset.Spot, "candle1m", nil},
		{"one day spot candles", &subscription.Subscription{Channel: subscription.CandlesChannel, Interval: kline.OneDay}, asset.Spot, "candle1Dutc", nil},
		{"one day spread candles", &subscription.Subscription{Channel: subscription.CandlesChannel, Interval: kline.OneDay}, asset.Spread, "sprd-candle1Dutc", nil},
		{"one second spot candles", &subscription.Subscription{Channel: subscription.CandlesChannel, Interval: kline.ThousandMilliseconds}, asset.Spot, "candle1s", nil},
		{"one second spread candles", &subscription.Subscription{Channel: subscription.CandlesChannel, Interval: kline.ThousandMilliseconds}, asset.Spread, "", errUnsupportedCandleInterval},
		{"one second spread candles of a subscription for spreads", &subscription.Subscription{Channel: subscription.CandlesChannel, Asset: asset.Spread, Interval: kline.ThousandMilliseconds}, asset.Spread, "", errUnsupportedCandleInterval},
		{"one second spread candles of an authenticated subscription for spreads", &subscription.Subscription{Channel: subscription.CandlesChannel, Asset: asset.Spread, Interval: kline.ThousandMilliseconds, Authenticated: true}, asset.Spread, "", errUnsupportedCandleInterval},
		{"one second spread candles of a subscription for all assets", &subscription.Subscription{Channel: subscription.CandlesChannel, Asset: asset.All, Interval: kline.ThousandMilliseconds}, asset.Spread, "candle1s", nil},
		{"one second spread candles of an authenticated subscription for all assets", &subscription.Subscription{Channel: subscription.CandlesChannel, Asset: asset.All, Interval: kline.ThousandMilliseconds, Authenticated: true}, asset.Spread, "candle1s", nil},
		{"one minute spread candles of a subscription for all assets", &subscription.Subscription{Channel: subscription.CandlesChannel, Asset: asset.All, Interval: kline.OneMin}, asset.Spread, "sprd-candle1m", nil},
		{"ten minute spot candles", &subscription.Subscription{Channel: subscription.CandlesChannel, Interval: kline.TenMin}, asset.Spot, "", errUnsupportedCandleInterval},
		{"futures orders", &subscription.Subscription{Channel: subscription.MyOrdersChannel}, asset.Futures, channelOrders, nil},
		{"spread orders", &subscription.Subscription{Channel: subscription.MyOrdersChannel}, asset.Spread, channelSpreadOrders, nil},
		{"spot fills", &subscription.Subscription{Channel: subscription.MyTradesChannel}, asset.Spot, channelFills, nil},
		{"spread fills", &subscription.Subscription{Channel: subscription.MyTradesChannel}, asset.Spread, channelSpreadTrades, nil},
		{"account", &subscription.Subscription{Channel: subscription.MyAccountChannel}, asset.Empty, channelAccount, nil},
		{"option summary", &subscription.Subscription{Channel: channelOptionSummary}, asset.Empty, channelOptionSummary, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := channelName(tc.sub, tc.asset)
			require.ErrorIs(t, err, tc.expErr, "channelName must return the expected error")
			assert.Equal(t, tc.exp, got, "channelName should select the channel OKX serves the asset on")
		})
	}
}

func TestSubscriptionChannel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, argument, exp string
	}{
		{name: "a qualified channel", argument: `{"channel":"tickers","instId":"BTC-USDT"}`, exp: channelTickers},
		{name: "an unexpanded subscription"},
		{name: "a member name in another case", argument: `{"Channel":"tickers","instId":"BTC-USDT"}`, exp: channelTickers},
		{name: "a repeated member", argument: `{"channel":"books","channel":"tickers","instId":"BTC-USDT"}`, exp: channelTickers},
		{name: "an argument which does not decode", argument: `{"channel":`},
		{name: "an argument whose other members do not decode as the requests send them", argument: `{"channel":"sprd-candle1m","sprdId":123}`, exp: channelSpreadCandle + "1m"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, subscriptionChannel(&subscription.Subscription{QualifiedChannel: tc.argument}), "subscriptionChannel should return the channel the requests send")
		})
	}
}

func TestChannelConnection(t *testing.T) {
	t.Parallel()
	for channel, exp := range map[string]string{
		channelTickers:              publicConnection,
		channelOrderBooksTBT:        publicLoginConnection,
		channelOrders:               privateConnection,
		channelAllTrades:            businessConnection,
		"candle1m":                  businessConnection,
		"sprd-candle1Dutc":          businessConnection,
		"mark-price-candle1M":       businessConnection,
		"index-candle1s":            businessConnection,
		channelSpreadOrders:         businessLoginConnection,
		channelEconomicCalendar:     businessLoginConnection,
		channelPublicBlockTrades:    businessConnection,
		"an undescribed channel":    publicConnection,
		channelEventContractMarkets: publicConnection,
	} {
		t.Run(channel, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, exp, channelConnection(channel), "the channel should be served by its documented connection")
		})
	}
}

func TestRequiresLogin(t *testing.T) {
	t.Parallel()
	for channel, exp := range map[string]bool{
		channelTickers:           false,
		channelOrderBooks50TBT:   true,
		channelAccount:           true,
		"candle1m":               false,
		channelDepositInfo:       true,
		"an undescribed channel": false,
	} {
		t.Run(channel, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, exp, requiresLogin(channel), "the channel should need a login only on a login connection")
		})
	}
}

func TestGenerateSubscriptions(t *testing.T) {
	t.Parallel()
	subs := subscription.List{
		{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}},
		{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spread, Pairs: currency.Pairs{spreadPair}},
		{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Interval: kline.OneDay},
		{Enabled: true, Channel: subscription.MyOrdersChannel, Asset: asset.Spot},
		{Enabled: true, Channel: subscription.MyOrdersChannel, Asset: asset.Spread},
		{Enabled: true, Channel: channelOrderBooksTBT, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}},
		{Enabled: true, Channel: subscription.MyAccountChannel},
		{Enabled: true, Channel: channelOptionSummary, Params: map[string]any{"instFamily": "BTC-USD"}},
		{Enabled: true, Channel: channelIndexTickers, Asset: asset.PerpetualSwap, Pairs: currency.Pairs{perpetualSwapPair}},
		{Enabled: true, Channel: channelEventContractMarkets, Params: map[string]any{"instType": "EVENTS"}},
		{Enabled: true, Channel: channelGridPositions, Params: map[string]any{"algoId": "449327675342323712"}},
		{Enabled: true, Channel: channelPositions, Asset: asset.All},
	}
	for _, tc := range []struct {
		name          string
		authenticated bool
		exp           map[string][]string
	}{
		{
			name:          "authenticated",
			authenticated: true,
			exp: map[string][]string{
				publicConnection:        {`{"channel":"event-contract-markets","instType":"EVENTS"}`, `{"channel":"index-tickers","instId":"BTC-USDT"}`, `{"channel":"opt-summary","instFamily":"BTC-USD"}`, `{"channel":"tickers","instId":"BTC-USDT"}`},
				publicLoginConnection:   {`{"channel":"books-l2-tbt","instId":"BTC-USDT"}`},
				privateConnection:       {`{"channel":"account"}`, `{"channel":"orders","instType":"SPOT"}`, `{"channel":"positions","instType":"FUTURES"}`, `{"channel":"positions","instType":"MARGIN"}`, `{"channel":"positions","instType":"OPTION"}`, `{"channel":"positions","instType":"SWAP"}`},
				businessConnection:      {`{"channel":"candle1Dutc","instId":"BTC-USDT"}`, `{"channel":"sprd-tickers","sprdId":"BTC-USDT_BTC-USDT-SWAP"}`},
				businessLoginConnection: {`{"channel":"grid-positions","algoId":"449327675342323712"}`, `{"channel":"sprd-orders"}`},
			},
		},
		{
			name: "unauthenticated",
			exp: map[string][]string{
				publicConnection:   {`{"channel":"event-contract-markets","instType":"EVENTS"}`, `{"channel":"index-tickers","instId":"BTC-USDT"}`, `{"channel":"opt-summary","instFamily":"BTC-USD"}`, `{"channel":"tickers","instId":"BTC-USDT"}`},
				businessConnection: {`{"channel":"candle1Dutc","instId":"BTC-USDT"}`, `{"channel":"sprd-tickers","sprdId":"BTC-USDT_BTC-USDT-SWAP"}`},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			ex.Websocket.SetCanUseAuthenticatedEndpoints(tc.authenticated)
			ex.Features.Subscriptions = subs
			got := map[string][]string{}
			for _, connection := range []string{publicConnection, publicLoginConnection, privateConnection, businessConnection, businessLoginConnection} {
				generated, err := ex.generateSubscriptions(t.Context(), connection)
				require.NoErrorf(t, err, "generateSubscriptions must not error for %s", connection)
				for _, s := range generated {
					got[connection] = append(got[connection], s.QualifiedChannel)
					assert.Equalf(t, requiresLogin(subscriptionChannel(s)), s.Authenticated, "%s should be authenticated only on a login connection", s.QualifiedChannel)
				}
				slices.Sort(got[connection])
			}
			assert.Equal(t, tc.exp, got, "each connection should generate the subscriptions it serves")
		})
	}

	// generated lists each connection's subscriptions as their asset and
	// qualified channel, sorted, with their authentication checked
	generated := func(t *testing.T, ex *Exchange) map[string][]string {
		t.Helper()
		got := map[string][]string{}
		for _, connection := range []string{publicConnection, publicLoginConnection, privateConnection, businessConnection, businessLoginConnection} {
			subs, err := ex.generateSubscriptions(t.Context(), connection)
			require.NoErrorf(t, err, "generateSubscriptions must not error for %s", connection)
			for _, s := range subs {
				got[connection] = append(got[connection], s.Asset.String()+" "+s.QualifiedChannel)
				assert.Equalf(t, requiresLogin(subscriptionChannel(s)), s.Authenticated, "%s should be authenticated only on a login connection", s.QualifiedChannel)
			}
			slices.Sort(got[connection])
		}
		return got
	}

	// defaultExpansion returns what generated lists for the default
	// subscriptions and ex's enabled pairs, leaving out the channels in skip.
	// Each enabled instrument subscribes its trades, order book and ticker,
	// and each enabled asset its orders; spreads use their own channels on the
	// business connection, as do perpetual swaps' block feeds and the
	// account's spread trades
	defaultExpansion := func(t *testing.T, ex *Exchange, skip ...string) map[string][]string {
		t.Helper()
		exp := map[string][]string{}
		add := func(connection string, a asset.Item, channel, argument string) {
			if !slices.Contains(skip, channel) {
				exp[connection] = append(exp[connection], a.String()+` {"channel":"`+channel+`"`+argument+`}`)
			}
		}
		add(privateConnection, asset.Empty, channelAccount, "")
		add(businessConnection, asset.Empty, channelPublicStructureBlockTrades, "")
		for _, a := range ex.GetAssetTypes(true) {
			pairs, err := ex.GetEnabledPairs(a)
			require.NoErrorf(t, err, "GetEnabledPairs must not error for %s", a)
			if a == asset.Spread {
				for _, p := range pairs {
					for _, channel := range []string{channelSpreadOrderBooks5, channelSpreadPublicTrades, channelSpreadTickers} {
						add(businessConnection, a, channel, `,"sprdId":"`+p.String()+`"`)
					}
				}
				add(businessLoginConnection, a, channelSpreadOrders, "")
				add(businessLoginConnection, a, channelSpreadTrades, "")
				continue
			}
			for _, p := range pairs {
				instrument := `,"instId":"` + p.Format(currency.PairFormat{Uppercase: true, Delimiter: "-"}).String() + `"`
				for _, channel := range []string{channelOrderBooks, channelTickers, channelTrades} {
					add(publicConnection, a, channel, instrument)
				}
				if a == asset.PerpetualSwap {
					add(businessConnection, a, channelBlockTickers, instrument)
					add(businessConnection, a, channelPublicBlockTrades, instrument)
				}
			}
			add(privateConnection, a, channelOrders, `,"instType":"`+GetInstrumentTypeFromAssetItem(a)+`"`)
		}
		for _, list := range exp {
			slices.Sort(list)
		}
		return exp
	}

	t.Run("default subscriptions", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		for _, a := range []asset.Item{asset.PerpetualSwap, asset.Spread} {
			pairs, err := ex.GetEnabledPairs(a)
			require.NoErrorf(t, err, "GetEnabledPairs must not error for %s", a)
			require.NotEmptyf(t, pairs, "the test config must enable a %s pair", a)
		}
		assert.Equal(t, defaultExpansion(t, ex), generated(t, ex), "the default subscriptions should expand to every enabled instrument on its connection")
	})

	t.Run("one second candles of all assets leave spreads out", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.All, Interval: kline.ThousandMilliseconds}}
		require.Contains(t, ex.GetAssetTypes(true), asset.Spread, "the test config must enable spreads")
		var exp []string
		for _, a := range ex.GetAssetTypes(true) {
			if a == asset.Spread {
				continue
			}
			pairs, err := ex.GetEnabledPairs(a)
			require.NoErrorf(t, err, "GetEnabledPairs must not error for %s", a)
			for _, p := range pairs {
				exp = append(exp, a.String()+` {"channel":"candle1s","instId":"`+p.Format(currency.PairFormat{Uppercase: true, Delimiter: "-"}).String()+`"}`)
			}
		}
		slices.Sort(exp)
		assert.Equal(t, map[string][]string{businessConnection: exp}, generated(t, ex), "every asset but spreads should subscribe to its one second candles")
	})

	t.Run("a subscription that cannot be generated leaves the others", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name         string
			subscription *subscription.Subscription
			err          error
		}{
			{"candles without an interval", &subscription.Subscription{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.Spot}, errUnsupportedCandleInterval},
			{"order books without an asset", &subscription.Subscription{Enabled: true, Channel: subscription.OrderbookChannel}, currency.ErrCurrencyPairEmpty},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
				exp := map[string][]string{}
				for connection, list := range defaultExpansion(t, ex) {
					for _, s := range list {
						_, argument, _ := strings.Cut(s, " ")
						exp[connection] = append(exp[connection], argument)
					}
					slices.Sort(exp[connection])
				}
				ex.Features.Subscriptions = append(subscription.List{tc.subscription}, ex.Features.Subscriptions...)
				got := map[string][]string{}
				for _, connection := range []string{publicConnection, publicLoginConnection, privateConnection, businessConnection, businessLoginConnection} {
					subs, err := ex.generateSubscriptions(t.Context(), connection)
					require.ErrorIs(t, err, websocket.ErrSubscriptionPartial, "generateSubscriptions must report a partial generation")
					require.ErrorIs(t, err, tc.err, "generateSubscriptions must report why the subscription cannot be generated")
					if len(subs) != 0 {
						got[connection] = subs.QualifiedChannels()
					}
				}
				assert.Equal(t, exp, got, "every other subscription should be generated on its connection")
			})
		}
	})

	t.Run("subscriptions of which none can be generated are refused", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Channel: subscription.OrderbookChannel}}
		subs, err := ex.generateSubscriptions(t.Context(), publicConnection)
		require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "generateSubscriptions must report the order books without an asset")
		require.NotErrorIs(t, err, websocket.ErrSubscriptionPartial, "generateSubscriptions must not offer an empty list as usable")
		assert.Nil(t, subs, "generateSubscriptions should return no subscriptions")

		ex.Features.Subscriptions = append(ex.Features.Subscriptions, &subscription.Subscription{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.Spot})
		subs, err = ex.generateSubscriptions(t.Context(), publicConnection)
		require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "generateSubscriptions must report the order books without an asset beside another failure")
		require.ErrorIs(t, err, errUnsupportedCandleInterval, "generateSubscriptions must report the candles without an interval")
		require.NotErrorIs(t, err, websocket.ErrSubscriptionPartial, "generateSubscriptions must not offer an empty list as usable after several failures")
		assert.Nil(t, subs, "generateSubscriptions should return no subscriptions after several failures")
	})

	t.Run("a refused retry of an unanswered argument leaves the other error", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}}}
		held, err := ex.generateSubscriptions(t.Context(), publicConnection)
		require.NoError(t, err, "generateSubscriptions must not error")
		require.Len(t, held, 1, "generateSubscriptions must return the ticker")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: rejectArguments(0)}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, held[0]), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.Subscriptions().Add(held[0]), "Add must not error")
		recordUnanswered(t, &ex.subscriptionRequests, conn, held[0])
		ex.Features.Subscriptions = append(ex.Features.Subscriptions, &subscription.Subscription{Enabled: true, Channel: subscription.OrderbookChannel})
		synctest.Test(t, func(t *testing.T) {
			subs, err := ex.generateSubscriptions(t.Context(), publicConnection)
			require.ErrorIs(t, err, websocket.ErrSubscriptionPartial, "generateSubscriptions must report a partial generation")
			require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "generateSubscriptions must report why the subscription cannot be generated")
			require.ErrorIs(t, err, errSubscriptionNotAcknowledged, "generateSubscriptions must report the refused retry")
			assert.ErrorContains(t, err, held[0].QualifiedChannel, "generateSubscriptions should name the ticker whose retry was refused")
			assert.Equal(t, held.QualifiedChannels(), subs.QualifiedChannels(), "generateSubscriptions should return the ticker")
			_, err = ex.generateSubscriptions(t.Context(), businessConnection)
			require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "generateSubscriptions must report why the subscription cannot be generated for another connection")
			assert.Len(t, conn.Requests(), 1, "the public connection should receive one retry of the ticker")
		})
	})

	t.Run("previous version config", func(t *testing.T) {
		t.Parallel()
		const previousDefaults = `[{"enabled":true,"channel":"allTrades","asset":"all"},{"enabled":true,"channel":"orderbook","asset":"all"},{"enabled":true,"channel":"ticker","asset":"all"},{"enabled":true,"channel":"myOrders","asset":"all","authenticated":true},{"enabled":true,"channel":"myAccount","authenticated":true}]`
		customised := strings.Replace(previousDefaults, `{"enabled":true,"channel":"allTrades"`, `{"enabled":false,"channel":"allTrades"`, 1)
		var customisedList subscription.List
		require.NoError(t, json.Unmarshal([]byte(customised), &customisedList), "Unmarshal must not error for the customised subscriptions")
		orderbookEntry := `{"enabled":true,"channel":"orderbook","asset":"all"}`
		perAsset := make([]string, 0, 5)
		for _, a := range []asset.Item{asset.Spot, asset.Margin, asset.Futures, asset.PerpetualSwap, asset.Options} {
			perAsset = append(perAsset, strings.Replace(orderbookEntry, `"all"`, `"`+a.String()+`"`, 1))
		}
		withoutSpreads := strings.Replace(previousDefaults, orderbookEntry, strings.Join(perAsset, ","), 1)
		var withSpreads subscription.List
		require.NoError(t, json.Unmarshal([]byte(strings.TrimSuffix(withoutSpreads, "]")+`,{"enabled":true,"channel":"orderbook","asset":"spread"}]`), &withSpreads), "Unmarshal must not error for the subscriptions with spreads")
		for _, tc := range []struct {
			name             string
			subscriptions    string
			expSubscriptions subscription.List
			skip             []string
		}{
			{
				// The previous version subscribed to the block feeds and spread
				// trades whatever its subscriptions held, so its defaults gain them
				name:             "previous defaults",
				subscriptions:    previousDefaults,
				expSubscriptions: defaultSubscriptions,
			},
			{
				name:             "previous defaults with field names in another case",
				subscriptions:    strings.NewReplacer(`"enabled"`, `"Enabled"`, `"channel"`, `"CHANNEL"`, `"asset"`, `"Asset"`, `"authenticated"`, `"AUTHENTICATED"`).Replace(previousDefaults),
				expSubscriptions: defaultSubscriptions,
			},
			{
				// A customised list is the user's choice, so it is kept as it is
				name:             "customised",
				subscriptions:    customised,
				expSubscriptions: customisedList,
				skip:             []string{channelTrades, channelSpreadPublicTrades, channelBlockTickers, channelPublicBlockTrades, channelPublicStructureBlockTrades, channelSpreadTrades},
			},
			{
				// The previous version subscribed to spread order books whatever
				// its subscriptions held, so a list naming only other assets
				// gains an entry for them
				name:             "customised order books of every asset but spreads",
				subscriptions:    withoutSpreads,
				expSubscriptions: withSpreads,
				skip:             []string{channelBlockTickers, channelPublicBlockTrades, channelPublicStructureBlockTrades, channelSpreadTrades},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				saved := configversion.SavedConfig(t, configversion.Number(t, new(migration.Version))-1)
				var names []string
				_, err := jsonparser.ArrayEach(saved, func(exch []byte, _ jsonparser.ValueType, _ int, _ error) {
					name, _ := jsonparser.GetString(exch, "name")
					names = append(names, name)
				}, "exchanges")
				require.NoError(t, err, "ArrayEach must read the saved exchanges")
				i := slices.Index(names, "Okx")
				require.NotEqual(t, -1, i, "the saved config must hold OKX")
				saved, err = jsonparser.Set(saved, []byte(tc.subscriptions), "exchanges", "["+strconv.Itoa(i)+"]", "features", "subscriptions")
				require.NoError(t, err, "Set must replace OKX's saved subscriptions")
				path := filepath.Join(t.TempDir(), "config.json")
				require.NoError(t, os.WriteFile(path, saved, 0o600), "WriteFile must not error")
				cfg := &config.Config{}
				require.NoError(t, cfg.LoadConfig(path, true), "LoadConfig must upgrade the previous version config")
				exchCfg, err := cfg.GetExchangeConfig("Okx")
				require.NoError(t, err, "GetExchangeConfig must not error")
				expSubscriptions, err := json.Marshal(tc.expSubscriptions)
				require.NoError(t, err, "Marshal must not error for the expected subscriptions")
				subscriptions, err := json.Marshal(exchCfg.Features.Subscriptions)
				require.NoError(t, err, "Marshal must not error for the upgraded subscriptions")
				assert.JSONEq(t, string(expSubscriptions), string(subscriptions), "the upgraded config should hold the expected subscriptions")

				ex := new(Exchange)
				ex.SetDefaults()
				ex.Websocket = sharedtestvalues.NewTestWebsocket()
				ex.Accounts = accounts.MustNewAccounts(ex)
				require.NoError(t, ex.Setup(exchCfg), "Setup must not error")
				ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
				assert.Equal(t, defaultExpansion(t, ex, tc.skip...), generated(t, ex), "the upgraded subscriptions should expand to the expected channels on each connection")
			})
		}
	})

	t.Run("channels with a required argument", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name       string
			channel    string
			params     map[string]any
			connection string
			exp        string
		}{
			{name: "grid positions with an algo ID", channel: channelGridPositions, params: map[string]any{"algoId": "42"}, connection: businessLoginConnection, exp: ` {"channel":"grid-positions","algoId":"42"}`},
			{name: "grid positions without an algo ID", channel: channelGridPositions, connection: businessLoginConnection},
			{name: "grid sub orders with an algo ID", channel: channelGridSubOrders, params: map[string]any{"algoId": "42"}, connection: businessLoginConnection, exp: ` {"channel":"grid-sub-orders","algoId":"42"}`},
			{name: "grid sub orders without an algo ID", channel: channelGridSubOrders, connection: businessLoginConnection},
			{name: "option summary with an instrument family", channel: channelOptionSummary, params: map[string]any{"instFamily": "BTC-USD"}, connection: publicConnection, exp: ` {"channel":"opt-summary","instFamily":"BTC-USD"}`},
			{name: "option summary without an instrument family", channel: channelOptionSummary, connection: publicConnection},
			{name: "event contract markets", channel: channelEventContractMarkets, connection: publicConnection, exp: ` {"channel":"event-contract-markets","instType":"EVENTS"}`},
			{name: "event contract markets of another instrument type", channel: channelEventContractMarkets, params: map[string]any{"instType": "SPOT"}, connection: publicConnection},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
				ex.Features.Subscriptions = subscription.List{{Enabled: true, Channel: tc.channel, Params: tc.params}}
				if tc.exp == "" {
					_, err := ex.generateSubscriptions(t.Context(), tc.connection)
					require.ErrorIs(t, err, errSubscriptionParameter, "generateSubscriptions must refuse a subscription without the argument OKX requires")
					return
				}
				assert.Equal(t, map[string][]string{tc.connection: {tc.exp}}, generated(t, ex), "the subscription should carry the argument OKX requires")
			})
		}
	})

	t.Run("subscriptions differing only in their parameters are tracked apart", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(privateConnection, conn), "TrackTestConnection must not error")
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Channel: channelAccount, Params: map[string]any{"ccy": "USDT"}},
			{Enabled: true, Channel: channelAccount, Params: map[string]any{"ccy": "USDT", "extraParams": `{"updateInterval":"0"}`}},
		}
		subs, err := ex.generateSubscriptions(t.Context(), privateConnection)
		require.NoError(t, err, "generateSubscriptions must not error")
		require.Len(t, subs, 2, "generateSubscriptions must generate both account subscriptions")
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, subs[0]), "AddSuccessfulSubscriptions must not error")
		assert.Nil(t, ex.Websocket.GetSubscription(subs[1]), "a subscription differing only in its parameters should not find the tracked one")
		regenerated, err := ex.generateSubscriptions(t.Context(), privateConnection)
		require.NoError(t, err, "generateSubscriptions must not error")
		assert.Same(t, subs[0], ex.Websocket.GetSubscription(regenerated[0]), "the subscription generated again should find the tracked one")
		assert.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, subs[1]), "a subscription differing only in its parameters should be tracked beside the other")
	})

	t.Run("an expanded subscription is generated as a copy of the configuration's", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		configured := &subscription.Subscription{Enabled: true, Channel: channelTickers, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT"}`}
		ex.Features.Subscriptions = subscription.List{configured}
		subs, err := ex.generateSubscriptions(t.Context(), publicConnection)
		require.NoError(t, err, "generateSubscriptions must not error")
		require.Len(t, subs, 1, "generateSubscriptions must generate the expanded subscription")
		require.NotSame(t, configured, subs[0], "the generated subscription must be a copy")
		assert.Equal(t, configured.QualifiedChannel, subs[0].QualifiedChannel, "the copy should keep the argument")
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(nil, subs[0]), "AddSuccessfulSubscriptions must not error")
		assert.Equal(t, subscription.InactiveState, configured.State(), "the configuration's subscription should stay inactive")
		assert.IsType(t, (*subscription.ExactKey)(nil), configured.EnsureKeyed(), "the configuration's subscription should keep the default key")
	})

	t.Run("a parameter set OKX rejected is subscribed once it is the only one configured", func(t *testing.T) {
		t.Parallel()
		var rejected atomic.Bool
		srv := &websocketTestServer{reject: func(_, operation string, argument json.RawMessage) string {
			if operation == operationSubscribe && strings.Contains(string(argument), "extraParams") && rejected.CompareAndSwap(false, true) {
				return "60012"
			}
			return ""
		}}
		configured := &subscription.Subscription{Enabled: true, Channel: channelAccount, Params: map[string]any{"ccy": "USDT", "extraParams": `{"updateInterval":"0"}`}}
		ex, err := connectWebsocketTestExchange(t, srv, true, subscription.List{{Enabled: true, Channel: channelAccount, Params: map[string]any{"ccy": "USDT"}}, configured})
		require.ErrorIs(t, err, errWebsocketRequestRejected, "Connect must report the rejected parameter set")
		ex.Features.Subscriptions = subscription.List{configured}
		require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error")
		_, frames := srv.recorded()
		var requests []string
		for _, f := range frames {
			if f.operation != operationLogin {
				requests = append(requests, f.operation+" "+string(f.arguments))
			}
		}
		exp := []string{
			`subscribe [{"channel":"account","ccy":"USDT"}]`,
			`subscribe [{"channel":"account","ccy":"USDT","extraParams":"{\"updateInterval\":\"0\"}"}]`,
			`unsubscribe [{"channel":"account","ccy":"USDT"}]`,
			`subscribe [{"channel":"account","ccy":"USDT","extraParams":"{\"updateInterval\":\"0\"}"}]`,
		}
		assert.Equal(t, exp, requests, "the rejected parameter set should be requested once it replaces the accepted one")
		tracked := ex.Websocket.GetSubscriptions()
		require.Len(t, tracked, 1, "one subscription must be tracked")
		assert.JSONEq(t, `{"channel":"account","ccy":"USDT","extraParams":"{\"updateInterval\":\"0\"}"}`, tracked[0].QualifiedChannel, "the configured parameter set should be tracked")
	})

	t.Run("retires the order books no subscription keeps", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Features.Subscriptions = subscription.List{}
		ex.orderBookStates.load(mainPair.String(), channelOrderBooks, "")
		subs, err := ex.generateSubscriptions(t.Context(), publicConnection)
		require.NoError(t, err, "generateSubscriptions must not error")
		assert.Empty(t, subs, "nothing should be generated")
		assert.Empty(t, ex.orderBookStates.sources, "generateSubscriptions should forget the books no subscription keeps")
		assert.Empty(t, ex.orderBookStates.locks, "generateSubscriptions should drop the locks of the books it forgets")
	})

	t.Run("generates each spread's candles without a request", func(t *testing.T) {
		t.Parallel()
		ex := newNoRequestExchange(t)
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.Spread, Pairs: currency.Pairs{spreadPair, inverseSpreadPair}, Interval: kline.OneMin}}
		exp := map[string][]string{businessConnection: {
			`spread {"channel":"sprd-candle1m","sprdId":"BTC-USD-SWAP_BTC-USD-261225"}`,
			`spread {"channel":"sprd-candle1m","sprdId":"BTC-USDT_BTC-USDT-SWAP"}`,
		}}
		assert.Equal(t, exp, generated(t, ex), "each spread's candles should be subscribed on the business connection")
	})

	// flush returns ex's FlushChannels error, failing the test should the flush not return within a minute
	flush := func(t *testing.T, ex *Exchange) error {
		t.Helper()
		flushed := make(chan error, 1)
		go func() { flushed <- ex.Websocket.FlushChannels(t.Context()) }()
		select {
		case err := <-flushed:
			return err
		case <-time.After(time.Minute):
			require.FailNow(t, "FlushChannels must return within a minute")
			return nil
		}
	}

	// flushUnanswered is flush with the exchange's default response limit, for a flush whose request OKX leaves unanswered
	flushUnanswered := func(t *testing.T, ex *Exchange) error {
		t.Helper()
		limit := ex.WebsocketResponseMaxLimit
		ex.WebsocketResponseMaxLimit = websocketResponseMaxLimit
		err := flush(t, ex)
		ex.WebsocketResponseMaxLimit = limit // Not deferred, as a flush which has not returned still reads it
		return err
	}

	t.Run("a flush wanting again a subscription whose unsubscribe OKX left unanswered subscribes it again", func(t *testing.T) {
		t.Parallel()
		var removed atomic.Bool
		srv := &websocketTestServer{unanswered: func(_, operation string, _ json.RawMessage) bool {
			return operation == operationUnsubscribe && removed.CompareAndSwap(false, true)
		}}
		btc := &subscription.Subscription{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}}
		eth := &subscription.Subscription{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewPairWithDelimiter("ETH", "USDT", currency.DashDelimiter)}}
		ex := newWebsocketTestExchange(t, srv, false, subscription.List{btc, eth})
		ex.Features.Subscriptions = subscription.List{eth}
		require.ErrorIs(t, flushUnanswered(t, ex), errSubscriptionNotAcknowledged, "FlushChannels must report the unsubscription OKX left unanswered")
		ex.Features.Subscriptions = subscription.List{btc, eth}
		require.NoError(t, flush(t, ex), "FlushChannels must not error")
		_, frames := srv.recorded()
		require.Len(t, frames, 3, "the venue must receive the subscription, the unsubscription and the repeated subscription")
		assert.Equal(t, operationSubscribe, frames[0].operation, "the first request should subscribe")
		for i, op := range []string{operationUnsubscribe, operationSubscribe} {
			assert.Equalf(t, op, frames[i+1].operation, "request %d should %s", i+1, op)
			assert.JSONEqf(t, `[{"channel":"tickers","instId":"BTC-USDT"}]`, string(frames[i+1].arguments), "request %d should name BTC-USDT's tickers", i+1)
		}
		assert.Empty(t, ex.subscriptionRequests.unansweredConnections(), "nothing should stay recorded as unanswered once OKX acknowledges the repeated subscription")
		assert.Len(t, ex.Websocket.GetSubscriptions(), 2, "both subscriptions should be tracked")
	})

	t.Run("reports a subscription OKX does not acknowledge again as a partial generation", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}}}
		generated, err := ex.generateSubscriptions(t.Context(), publicConnection)
		require.NoError(t, err, "generateSubscriptions must not error")
		require.Len(t, generated, 1, "generateSubscriptions must generate the subscription")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: rejectArguments(0)}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, generated[0]), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.Subscriptions().Add(generated[0]), "the connection must hold the subscription")
		recordUnanswered(t, &ex.subscriptionRequests, conn, generated[0])
		synctest.Test(t, func(t *testing.T) {
			subs, err := ex.generateSubscriptions(t.Context(), publicConnection)
			require.ErrorIs(t, err, websocket.ErrSubscriptionPartial, "generateSubscriptions must report a partial generation")
			require.ErrorIs(t, err, errSubscriptionNotAcknowledged, "generateSubscriptions must report the subscription OKX did not acknowledge")
			require.Len(t, subs, 1, "generateSubscriptions must return the subscriptions beside the error")
			assert.Equal(t, generated[0].QualifiedChannel, subs[0].QualifiedChannel, "generateSubscriptions should still generate the subscription")
			require.Len(t, conn.Requests(), 1, "the subscription must be subscribed again")
			assert.Equal(t, []websocket.Connection{conn}, ex.subscriptionRequests.unansweredConnections(), "the argument should stay recorded for the next flush")
		})
	})

	t.Run("a subscription OKX refuses to subscribe again is subscribed by a later flush once a flush removes its equivalent", func(t *testing.T) {
		t.Parallel()
		var removed, refused atomic.Bool
		srv := &websocketTestServer{
			unanswered: func(_, operation string, _ json.RawMessage) bool {
				return operation == operationUnsubscribe && removed.CompareAndSwap(false, true)
			},
			reject: func(_, operation string, argument json.RawMessage) string {
				if removed.Load() && operation == operationSubscribe && strings.Contains(string(argument), "BTC-USDT") && refused.CompareAndSwap(false, true) {
					return "60012"
				}
				return ""
			},
		}
		spot := &subscription.Subscription{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}}
		margin := &subscription.Subscription{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Margin, Pairs: currency.Pairs{mainPair}}
		eth := &subscription.Subscription{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewPairWithDelimiter("ETH", "USDT", currency.DashDelimiter)}}
		ex := newWebsocketTestExchange(t, srv, false, subscription.List{spot, margin})
		ex.Features.Subscriptions = subscription.List{}
		require.ErrorIs(t, flushUnanswered(t, ex), errSubscriptionNotAcknowledged, "FlushChannels must report the unsubscription OKX left unanswered")
		ex.Features.Subscriptions = subscription.List{spot, eth}
		require.ErrorIs(t, flush(t, ex), errSubscriptionNotAcknowledged, "FlushChannels must report the repeated subscription OKX refused")
		require.NoError(t, flush(t, ex), "FlushChannels must not error")
		const btcUSDTTickers, ethUSDTTickers = `[{"channel":"tickers","instId":"BTC-USDT"}]`, `[{"channel":"tickers","instId":"ETH-USDT"}]`
		exp := []struct{ operation, arguments string }{
			{operationSubscribe, btcUSDTTickers},
			{operationUnsubscribe, btcUSDTTickers},
			{operationSubscribe, btcUSDTTickers},
			{operationSubscribe, ethUSDTTickers},
			{operationSubscribe, btcUSDTTickers},
		}
		_, frames := srv.recorded()
		require.Len(t, frames, len(exp), "the venue must receive the expected requests, the margin subscription's removal sending none while spot keeps its argument")
		for i := range exp {
			assert.Equalf(t, exp[i].operation, frames[i].operation, "request %d should %s", i, exp[i].operation)
			assert.JSONEqf(t, exp[i].arguments, string(frames[i].arguments), "request %d should send the expected argument", i)
		}
		assert.Empty(t, ex.subscriptionRequests.unansweredConnections(), "nothing should stay recorded as unanswered once OKX acknowledges the repeated subscription")
		assert.Len(t, ex.Websocket.GetSubscriptions(), 2, "the spot subscriptions should be tracked")
	})
}

func TestResubscribeUnanswered(t *testing.T) {
	t.Parallel()
	tickers := func(pair currency.Pair) *subscription.Subscription {
		s := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{pair}, QualifiedChannel: `{"channel":"tickers","instId":"` + pair.String() + `"}`}
		s.SetKey(subscriptionKey{s})
		return s
	}
	ethUSDT := currency.NewPairWithDelimiter("ETH", "USDT", currency.DashDelimiter)
	// hold returns a connection the manager tracks whose stores both hold sub, with its unsubscribe left unanswered
	hold := func(t *testing.T, ex *Exchange, sub *subscription.Subscription, reply func(*WebsocketSubscriptionRequest) ([][]byte, error)) *subscriptionRecorderConnection {
		t.Helper()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: reply}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
		recordUnanswered(t, &ex.subscriptionRequests, conn, sub)
		return conn
	}

	t.Run("subscribes again a wanted subscription a connection holds whose unsubscribe OKX left unanswered", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		held := tickers(mainPair)
		conn := hold(t, ex, held, nil)
		answered := tickers(ethUSDT)
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, answered), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.Subscriptions().Add(answered), "the connection must hold the answered subscription")
		synctest.Test(t, func(t *testing.T) {
			require.NoError(t, ex.resubscribeUnanswered(t.Context(), subscription.List{tickers(mainPair), tickers(ethUSDT)}), "resubscribeUnanswered must not error")
			requests := conn.Requests()
			require.Len(t, requests, 1, "resubscribeUnanswered must send one request")
			assert.Equal(t, operationSubscribe, requests[0].Operation, "the request should subscribe")
			assert.Equal(t, subscription.List{held}, requests[0].subs, "the request should carry the subscription whose unsubscribe OKX left unanswered alone")
			assert.Empty(t, ex.subscriptionRequests.unansweredConnections(), "nothing should stay recorded as unanswered")
			assert.Same(t, held, ex.Websocket.GetSubscription(held), "the subscription should stay tracked")
			assert.Equal(t, subscription.SubscribedState, held.State(), "the subscription should stay subscribed")
		})
	})

	t.Run("subscribes once a subscription several wanted ones stand for", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		held := tickers(mainPair)
		conn := hold(t, ex, held, nil)
		synctest.Test(t, func(t *testing.T) {
			require.NoError(t, ex.resubscribeUnanswered(t.Context(), subscription.List{tickers(mainPair), tickers(mainPair)}), "resubscribeUnanswered must not error")
			requests := conn.Requests()
			require.Len(t, requests, 1, "resubscribeUnanswered must send one request")
			assert.Equal(t, subscription.List{held}, requests[0].subs, "the request should carry the subscription the connection holds once")
		})
	})

	for _, tc := range []struct {
		name   string
		reply  func(*WebsocketSubscriptionRequest) ([][]byte, error)
		expErr error
	}{
		{name: "subscribes again in one request the equivalents having an argument OKX acknowledges"},
		{name: "subscribes again in one request the equivalents having an argument OKX rejects", reply: rejectArguments(0), expErr: errSubscriptionNotAcknowledged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			ex.Name = t.Name()
			books := func(channel string, a asset.Item, qualified string) *subscription.Subscription {
				s := &subscription.Subscription{Channel: channel, Asset: a, Pairs: currency.Pairs{mainPair}, QualifiedChannel: qualified}
				s.SetKey(subscriptionKey{s})
				return s
			}
			const configuredBooks5 = `{"channel":"books5","instId":"BTC-USDT","extraParams":"{\"updateInterval\":\"0\"}"}`
			// The spot book is kept by the deeper channel, so the margin book takes it rather than a books5 snapshot
			wanted := func() subscription.List {
				return subscription.List{
					books(channelOrderBooks, asset.Spot, orderBookArgument(channelOrderBooks, mainPair)),
					books(channelOrderBooks5, asset.Spot, orderBookArgument(channelOrderBooks5, mainPair)),
					books(channelOrderBooks5, asset.Spot, configuredBooks5),
					books(channelOrderBooks5, asset.Margin, orderBookArgument(channelOrderBooks5, mainPair)),
				}
			}
			held := wanted()
			conn := hold(t, ex, held[1], tc.reply)
			for _, s := range []*subscription.Subscription{held[0], held[2], held[3]} {
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
				require.NoError(t, conn.Subscriptions().Add(s), "the connection must hold the subscription")
			}
			recordUnanswered(t, &ex.subscriptionRequests, conn, held[2])
			book := &orderbook.Book{
				Exchange:     ex.Name,
				Pair:         mainPair,
				Asset:        asset.Spot,
				LastUpdateID: 7,
				LastUpdated:  time.Unix(7, 0),
				Bids:         orderbook.Levels{{Price: 99, Amount: 2}},
				Asks:         orderbook.Levels{{Price: 100, Amount: 1}},
			}
			require.NoError(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), book), "LoadSnapshot must not error")
			ex.orderBookStates.load(mainPair.String(), channelOrderBooks, "")
			ex.orderBookStates.loadBooks(mainPair.String(), channelOrderBooks, time.Unix(7, 0), []asset.Item{asset.Spot}, nil)
			// Run in real time, as a synctest bubble's clock would stand still while the call runs
			resubscribed := make(chan error, 1)
			go func() { resubscribed <- ex.resubscribeUnanswered(t.Context(), wanted()) }()
			var err error
			select {
			case err = <-resubscribed:
			case <-time.After(time.Minute):
				require.FailNow(t, "resubscribeUnanswered must return within a minute")
			}
			if tc.expErr != nil {
				require.ErrorIs(t, err, tc.expErr, "resubscribeUnanswered must return the expected error")
			} else {
				require.NoError(t, err, "resubscribeUnanswered must not error")
			}
			requests := conn.Requests()
			require.Len(t, requests, 2, "resubscribeUnanswered must send each argument once")
			assert.Equal(t, subscription.List{held[1], held[3]}, requests[0].subs, "the first request should carry both equivalents having the plain argument")
			assert.Equal(t, subscription.List{held[2]}, requests[1].subs, "the second request should carry the configured subscription")
			if tc.expErr != nil {
				assert.Equal(t, []websocket.Connection{conn}, ex.subscriptionRequests.unansweredConnections(), "the arguments should stay recorded for the next flush")
				return
			}
			assert.Empty(t, ex.subscriptionRequests.unansweredConnections(), "nothing should stay recorded as unanswered")
			exp := &orderbook.Book{LastUpdateID: 7, LastUpdated: time.Unix(7, 0), Bids: orderbook.Levels{{Price: 99, Amount: 2}}, Asks: orderbook.Levels{{Price: 100, Amount: 1}}}
			assert.Equal(t, exp, bookTop(t, ex, mainPair, asset.Margin, 1), "the margin book should take the spot book once OKX acknowledges its argument")
		})
	}

	t.Run("keeps the record of an argument OKX does not acknowledge again", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		held := tickers(mainPair)
		conn := hold(t, ex, held, rejectArguments(0))
		synctest.Test(t, func(t *testing.T) {
			err := ex.resubscribeUnanswered(t.Context(), subscription.List{tickers(mainPair)})
			require.ErrorIs(t, err, errSubscriptionNotAcknowledged, "resubscribeUnanswered must report the subscription OKX did not acknowledge")
			assert.Len(t, conn.Requests(), 1, "the subscription should be subscribed again")
			assert.Equal(t, []websocket.Connection{conn}, ex.subscriptionRequests.unansweredConnections(), "the argument should stay recorded for the next flush")
		})
	})

	for _, tc := range []struct {
		name    string
		wanted  func() subscription.List
		untrack bool
	}{
		{name: "leaves a subscription no wanted one stands for", wanted: func() subscription.List { return subscription.List{tickers(ethUSDT)} }},
		{name: "leaves a held subscription the manager no longer tracks", wanted: func() subscription.List { return subscription.List{tickers(mainPair)} }, untrack: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			held := tickers(mainPair)
			conn := hold(t, ex, held, nil)
			if tc.untrack {
				require.NoError(t, ex.Websocket.RemoveSubscriptions(conn, held), "RemoveSubscriptions must not error")
			}
			require.NoError(t, ex.resubscribeUnanswered(t.Context(), tc.wanted()), "resubscribeUnanswered must not error")
			assert.Empty(t, conn.Requests(), "nothing should be subscribed again")
			assert.Equal(t, []websocket.Connection{conn}, ex.subscriptionRequests.unansweredConnections(), "the argument should stay recorded")
		})
	}

	t.Run("subscribes again on every connection and reports each argument OKX refuses", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		first, second := hold(t, ex, tickers(mainPair), rejectArguments(0)), hold(t, ex, tickers(ethUSDT), rejectArguments(0))
		synctest.Test(t, func(t *testing.T) {
			err := ex.resubscribeUnanswered(t.Context(), subscription.List{tickers(mainPair), tickers(ethUSDT)})
			require.ErrorIs(t, err, errSubscriptionNotAcknowledged, "resubscribeUnanswered must report the arguments OKX refuses")
			assert.ErrorContains(t, err, "BTC-USDT", "the error should name the first connection's argument")
			assert.ErrorContains(t, err, "ETH-USDT", "the error should name the second connection's argument")
		})
		assert.Len(t, first.Requests(), 1, "the first connection should subscribe again")
		assert.Len(t, second.Requests(), 1, "the second connection should subscribe again")
	})

	t.Run("leaves alone the turn of a connection with nothing wanted to subscribe again", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		held := tickers(mainPair)
		conn := hold(t, ex, held, nil)
		other := hold(t, ex, tickers(ethUSDT), nil)
		synctest.Test(t, func(t *testing.T) {
			endOther, err := ex.subscriptionTurns.begin(t.Context(), other)
			require.NoError(t, err, "begin must give the other connection's turn")
			done := make(chan error, 1)
			go func() { done <- ex.resubscribeUnanswered(t.Context(), subscription.List{tickers(mainPair)}) }()
			synctest.Wait()
			finished := len(done) == 1
			endOther()
			require.NoError(t, <-done, "resubscribeUnanswered must not error")
			assert.True(t, finished, "resubscribeUnanswered should not wait for the turn of a connection with nothing wanted to subscribe again")
		})
		assert.Len(t, conn.Requests(), 1, "the wanted subscription should be subscribed again")
		assert.Empty(t, other.Requests(), "nothing should be subscribed again on the other connection")
	})

	t.Run("chooses what to subscribe again once a connection's turn is taken", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		held := tickers(mainPair)
		conn := hold(t, ex, held, nil)
		synctest.Test(t, func(t *testing.T) {
			endTurn, err := ex.subscriptionTurns.begin(t.Context(), conn)
			require.NoError(t, err, "begin must give the turn")
			done := make(chan error, 1)
			go func() { done <- ex.resubscribeUnanswered(t.Context(), subscription.List{tickers(mainPair)}) }()
			synctest.Wait()
			assert.Empty(t, conn.Requests(), "nothing should be sent while another operation holds the connection's turn")
			// The operation holding the turn has OKX acknowledge a subscribe request for the argument
			argument := SubscriptionArgument{Channel: channelTickers, InstrumentID: mainPair}
			ex.subscriptionRequests.answer(conn, &WebsocketSubscriptionRequest{Operation: operationSubscribe, Arguments: []SubscriptionArgument{argument}}, map[SubscriptionArgument]bool{argument: true})
			endTurn()
			require.NoError(t, <-done, "resubscribeUnanswered must not error")
			assert.Empty(t, conn.Requests(), "an argument OKX has acknowledged meanwhile should not be subscribed again")
		})
	})

	t.Run("holds a connection's turn until OKX answers its request", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := hold(t, ex, tickers(mainPair), nil)
		synctest.Test(t, func(t *testing.T) {
			answer := make(chan struct{})
			conn.reply = func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
				<-answer
				return acknowledgeArguments(req)
			}
			done := make(chan error, 1)
			go func() { done <- ex.resubscribeUnanswered(t.Context(), subscription.List{tickers(mainPair)}) }()
			synctest.Wait()
			require.Len(t, conn.Requests(), 1, "resubscribeUnanswered must be awaiting the answer to its subscribe")
			given := make(chan error, 1)
			go func() {
				endTurn, err := ex.subscriptionTurns.begin(t.Context(), conn)
				if err == nil {
					endTurn()
				}
				given <- err
			}()
			synctest.Wait()
			assert.Empty(t, given, "an operation awaiting the turn should wait until OKX answers")
			close(answer)
			require.NoError(t, <-done, "resubscribeUnanswered must not error")
			synctest.Wait()
			require.Len(t, given, 1, "an operation awaiting the turn must be given it once OKX answers")
			assert.NoError(t, <-given, "begin should give the turn")
		})
	})

	t.Run("returns the context's error should it end before the turn is given", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := hold(t, ex, tickers(mainPair), acknowledgeArguments)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		require.ErrorIs(t, ex.resubscribeUnanswered(ctx, subscription.List{tickers(mainPair)}), context.Canceled, "resubscribeUnanswered must return the context's error")
		assert.Empty(t, conn.Requests(), "nothing should be sent")
	})

	t.Run("returns the errors met before the context ended with the context's error", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ctx, cancel := context.WithCancel(t.Context())
		refuse := func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
			cancel()
			return rejectArguments(0)(req)
		}
		first, second := hold(t, ex, tickers(mainPair), refuse), hold(t, ex, tickers(ethUSDT), refuse)
		synctest.Test(t, func(t *testing.T) {
			err := ex.resubscribeUnanswered(ctx, subscription.List{tickers(mainPair), tickers(ethUSDT)})
			require.ErrorIs(t, err, context.Canceled, "resubscribeUnanswered must return the context's error")
			assert.ErrorIs(t, err, errSubscriptionNotAcknowledged, "resubscribeUnanswered should report the argument OKX refused")
		})
		assert.Len(t, slices.Concat(first.Requests(), second.Requests()), 1, "no request should be sent once the context has ended")
	})
}

func TestGetSubscriptionTemplate(t *testing.T) {
	t.Parallel()
	tmpl, err := e.GetSubscriptionTemplate(nil)
	require.NoError(t, err, "GetSubscriptionTemplate must not error")
	assert.NotNil(t, tmpl, "GetSubscriptionTemplate should return a template")
}

func TestChannelScopeName(t *testing.T) {
	t.Parallel()
	// Serial, before the symbol channel cases, so later classifications catch state kept by earlier ones
	for _, tc := range []struct {
		name    string
		channel string
		asset   asset.Item
		exp     string
	}{
		{"tickers for spot", channelTickers, asset.Spot, "pair"},
		{"tickers for spread", channelTickers, asset.Spread, "none"},
		{"tickers without an asset", channelTickers, asset.Empty, "asset"},
		{"orders for futures", channelOrders, asset.Futures, "asset"},
		{"positions for spot", channelPositions, asset.Spot, "none"},
		{"spread orders for spread", channelSpreadOrders, asset.Spread, "asset"},
		{"spread tickers for spread", channelSpreadTickers, asset.Spread, "pair"},
		{"account for spot", channelAccount, asset.Spot, "asset"},
		{"an undescribed channel for spot", "an undescribed channel", asset.Spot, "asset"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equalf(t, tc.exp, channelScopeName(tc.channel, tc.asset), "%s for %s should have the expected scope", tc.channel, tc.asset)
		})
	}

	t.Run("symbol channels subscribe per instrument", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			channel string
			want    bool
		}{
			{subscription.CandlesChannel, true},
			{subscription.TickerChannel, true},
			{subscription.OrderbookChannel, true},
			{subscription.AllTradesChannel, true},
			{channelTickers, true},
			{channelTrades, true},
			{channelOrderBooks, true},
			{channelOrderBooks5, true},
			{channelOrderBooks50TBT, true},
			{channelOrderBooksTBT, true},
			{channelBBOTBT, true},
			{channelFundingRate, true},
			{channelMarkPrice, true},
			{channelOpenInterest, true},
			{channelPriceLimit, true},
			{channelInstruments, false},
			{channelLiquidationOrders, false},
			{channelOrders, false},
			{subscription.MyAccountChannel, false},
			{subscription.MyOrdersChannel, false},
			{"unknown", false},
		} {
			t.Run(tc.channel, func(t *testing.T) {
				t.Parallel()
				a, pair := asset.Spot, mainPair
				if tc.channel == channelFundingRate || tc.channel == channelMarkPrice || tc.channel == channelOpenInterest || tc.channel == channelPriceLimit {
					a, pair = asset.PerpetualSwap, perpetualSwapPair
				}
				sub := &subscription.Subscription{Enabled: true, Channel: tc.channel, Asset: a, Pairs: currency.Pairs{pair}, Interval: kline.OneMin}
				name, err := channelName(sub, a)
				require.NoError(t, err, "channelName must not error")
				require.Equal(t, tc.want, channelScopeName(name, a) == "pair", "symbol channel classification must match the API scope")
				if !tc.want {
					return
				}
				tracked := new(Exchange)
				require.NoError(t, testexch.Setup(tracked), "Test exchange setup must succeed")
				tracked.Websocket.SetCanUseAuthenticatedEndpoints(true)
				tracked.Features.Subscriptions = subscription.List{sub}
				got, err := tracked.generateSubscriptions(t.Context(), channelConnection(name))
				require.NoError(t, err, "Symbol subscription expansion must succeed")
				require.Len(t, got, 1, "Explicit single instrument must produce one subscription")
				assert.JSONEq(t, fmt.Sprintf(`{"channel":%q,"instId":%q}`, name, pair), got[0].QualifiedChannel, "symbol channels should name the chosen exchange channel and the subscribed instrument")
			})
		}
	})
}

func TestChannelArgument(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		sub      *subscription.Subscription
		channel  string
		asset    asset.Item
		pair     any
		exp      string
		expErr   error
		expCause error // the error expErr is returned with, if any
	}{
		{name: "instrument", sub: &subscription.Subscription{}, channel: channelTickers, asset: asset.Spot, pair: mainPair, exp: `{"channel":"tickers","instId":"BTC-USDT"}`},
		{name: "asset", sub: &subscription.Subscription{}, channel: channelOrders, asset: asset.PerpetualSwap, exp: `{"channel":"orders","instType":"SWAP"}`},
		{name: "spread asset", sub: &subscription.Subscription{}, channel: channelSpreadOrders, asset: asset.Spread, exp: `{"channel":"sprd-orders"}`},
		{name: "spread", sub: &subscription.Subscription{}, channel: channelSpreadOrderBooks5, asset: asset.Spread, pair: spreadPair, exp: `{"channel":"sprd-books5","sprdId":"BTC-USDT_BTC-USDT-SWAP"}`},
		{name: "index", sub: &subscription.Subscription{}, channel: channelIndexTickers, asset: asset.Futures, pair: currency.NewPairWithDelimiter("BTC", "USD_UM-261225", currency.DashDelimiter), exp: `{"channel":"index-tickers","instId":"BTC-USD"}`},
		{name: "instrument and type", sub: &subscription.Subscription{}, channel: channelEstimatedPrice, asset: asset.Futures, pair: currency.NewPairWithDelimiter("BTC", "USD-261127", currency.DashDelimiter), exp: `{"channel":"estimated-price","instType":"FUTURES","instId":"BTC-USD-261127"}`},
		{name: "family parameter", sub: &subscription.Subscription{Params: map[string]any{"instType": "OPTION", "instFamily": "BTC-USD"}}, channel: channelOptionTrades, asset: asset.Empty, exp: `{"channel":"option-trades","instType":"OPTION","instFamily":"BTC-USD"}`},
		{name: "every parameter", sub: &subscription.Subscription{Params: map[string]any{"instType": "SWAP", "instFamily": "BTC-USDT", "instId": "BTC-USDT-SWAP", "sprdId": "BTC-USDT_BTC-USDT-SWAP", "algoId": "1", "ccy": "BTC", "extraParams": `{"updateInterval":"0"}`}}, channel: "an undescribed channel", asset: asset.Empty, exp: `{"channel":"an undescribed channel","instType":"SWAP","instFamily":"BTC-USDT","instId":"BTC-USDT-SWAP","sprdId":"BTC-USDT_BTC-USDT-SWAP","algoId":"1","ccy":"BTC","extraParams":"{\"updateInterval\":\"0\"}"}`},
		{name: "parameters after null and empty ones", sub: &subscription.Subscription{Params: map[string]any{"instType": nil, "instFamily": "", "instId": "BTC-USDT-SWAP", "ccy": "", "extraParams": `{"updateInterval":"0"}`}}, channel: "an undescribed channel", asset: asset.Empty, exp: `{"channel":"an undescribed channel","instId":"BTC-USDT-SWAP","extraParams":"{\"updateInterval\":\"0\"}"}`},
		{name: "parameter of the wrong type", sub: &subscription.Subscription{Params: map[string]any{"algoId": 1}}, channel: channelGridPositions, asset: asset.Empty, expErr: errSubscriptionParameter, expCause: common.ErrTypeAssertFailure},
		{name: "false parameter", sub: &subscription.Subscription{Params: map[string]any{"instId": false}}, channel: channelTickers, asset: asset.Spot, pair: mainPair, expErr: errSubscriptionParameter, expCause: common.ErrTypeAssertFailure},
		{name: "malformed instrument parameter", sub: &subscription.Subscription{Params: map[string]any{"instId": "BT"}}, channel: channelTickers, asset: asset.Empty, expErr: errSubscriptionParameter, expCause: currency.ErrCreatingPair},
		{name: "malformed spread parameter", sub: &subscription.Subscription{Params: map[string]any{"sprdId": "BT"}}, channel: channelSpreadTickers, asset: asset.Empty, expErr: errSubscriptionParameter, expCause: currency.ErrCreatingPair},
		{name: "instrument channel without an instrument", sub: &subscription.Subscription{}, channel: "candle1D", asset: asset.Empty, expErr: currency.ErrCurrencyPairEmpty},
		{name: "spread channel without a spread", sub: &subscription.Subscription{}, channel: channelSpreadTickers, asset: asset.Empty, expErr: currency.ErrCurrencyPairEmpty},
		{name: "instrument and type channel without an instrument", sub: &subscription.Subscription{Params: map[string]any{"instType": "OPTION"}}, channel: channelOptionTrades, asset: asset.Empty, expErr: errSubscriptionParameter},
		{name: "asset channel without a type", sub: &subscription.Subscription{}, channel: channelOrders, asset: asset.Empty, expErr: errInvalidInstrumentType},
		{name: "event contract markets", sub: &subscription.Subscription{}, channel: channelEventContractMarkets, asset: asset.Empty, exp: `{"channel":"event-contract-markets","instType":"EVENTS"}`},
		{name: "event contract markets of a given type", sub: &subscription.Subscription{Params: map[string]any{"instType": "EVENTS"}}, channel: channelEventContractMarkets, asset: asset.Spot, exp: `{"channel":"event-contract-markets","instType":"EVENTS"}`},
		{name: "event contract markets of another type", sub: &subscription.Subscription{Params: map[string]any{"instType": "SPOT"}}, channel: channelEventContractMarkets, asset: asset.Empty, expErr: errSubscriptionParameter},
		{name: "event contract markets of a type spelled in lower case", sub: &subscription.Subscription{Params: map[string]any{"instType": "events"}}, channel: channelEventContractMarkets, asset: asset.Empty, expErr: errSubscriptionParameter},
		{name: "option summary", sub: &subscription.Subscription{Params: map[string]any{"instFamily": "BTC-USD"}}, channel: channelOptionSummary, asset: asset.Options, exp: `{"channel":"opt-summary","instFamily":"BTC-USD"}`},
		{name: "option summary without a family", sub: &subscription.Subscription{}, channel: channelOptionSummary, asset: asset.Options, expErr: errSubscriptionParameter},
		{name: "grid positions", sub: &subscription.Subscription{Params: map[string]any{"algoId": "449327675342323712"}}, channel: channelGridPositions, asset: asset.Empty, exp: `{"channel":"grid-positions","algoId":"449327675342323712"}`},
		{name: "grid positions without an algo ID", sub: &subscription.Subscription{}, channel: channelGridPositions, asset: asset.Empty, expErr: errSubscriptionParameter},
		{name: "grid sub orders", sub: &subscription.Subscription{Params: map[string]any{"algoId": "449327675342323712"}}, channel: channelGridSubOrders, asset: asset.Empty, exp: `{"channel":"grid-sub-orders","algoId":"449327675342323712"}`},
		{name: "grid sub orders without an algo ID", sub: &subscription.Subscription{}, channel: channelGridSubOrders, asset: asset.Empty, expErr: errSubscriptionParameter},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := e.channelArgument(tc.sub, tc.channel, tc.asset, tc.pair)
			require.ErrorIs(t, err, tc.expErr, "channelArgument must return the expected error")
			if tc.expErr != nil {
				if tc.expCause != nil {
					assert.ErrorIs(t, err, tc.expCause, "channelArgument should return what is wrong with the parameter")
				}
				return
			}
			assert.JSONEq(t, tc.exp, got, "channelArgument should form the documented argument")
		})
	}
	for _, param := range subscriptionParameters {
		for name, value := range map[string]any{"empty": "", "null": nil} {
			t.Run(name+" "+param, func(t *testing.T) {
				t.Parallel()
				got, err := e.channelArgument(&subscription.Subscription{Params: map[string]any{param: value}}, channelOrders, asset.Spot, nil)
				require.NoError(t, err, "channelArgument must accept a null or empty parameter")
				assert.JSONEq(t, `{"channel":"orders","instType":"SPOT"}`, got, "channelArgument should leave a null or empty parameter out")
			})
		}
	}
}

func TestCheckSubscriptionArgument(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		arg    SubscriptionArgument
		expErr error
	}{
		{name: "an instrument channel with an instrument", arg: SubscriptionArgument{Channel: channelTickers, InstrumentID: mainPair}},
		{name: "an instrument channel without an instrument", arg: SubscriptionArgument{Channel: channelTickers}, expErr: currency.ErrCurrencyPairEmpty},
		{name: "fills without an instrument", arg: SubscriptionArgument{Channel: channelFills}},
		{name: "an index channel without an index", arg: SubscriptionArgument{Channel: channelIndexTickers}, expErr: currency.ErrCurrencyPairEmpty},
		{name: "an instrument and type channel with a family", arg: SubscriptionArgument{Channel: channelOptionTrades, InstrumentType: instTypeOption, InstrumentFamily: "BTC-USD"}},
		{name: "an instrument and type channel without a type", arg: SubscriptionArgument{Channel: channelOptionTrades, InstrumentID: websocketOptionPair}, expErr: errSubscriptionParameter},
		{name: "an instrument and type channel without an instrument or family", arg: SubscriptionArgument{Channel: channelOptionTrades, InstrumentType: instTypeOption}, expErr: errSubscriptionParameter},
		{name: "a spread channel without a spread", arg: SubscriptionArgument{Channel: channelSpreadTickers}, expErr: currency.ErrCurrencyPairEmpty},
		{name: "an asset channel without a type", arg: SubscriptionArgument{Channel: channelOrders}, expErr: errInvalidInstrumentType},
		{name: "a spread asset channel without a type", arg: SubscriptionArgument{Channel: channelSpreadOrders}},
		{name: "event contract markets", arg: SubscriptionArgument{Channel: channelEventContractMarkets, InstrumentType: instTypeEvents}},
		{name: "event contract markets without a type", arg: SubscriptionArgument{Channel: channelEventContractMarkets}, expErr: errSubscriptionParameter},
		{name: "event contract markets of another type", arg: SubscriptionArgument{Channel: channelEventContractMarkets, InstrumentType: instTypeSpot}, expErr: errSubscriptionParameter},
		{name: "option summary without a family", arg: SubscriptionArgument{Channel: channelOptionSummary}, expErr: errSubscriptionParameter},
		{name: "grid positions without an algo ID", arg: SubscriptionArgument{Channel: channelGridPositions}, expErr: errSubscriptionParameter},
		{name: "grid sub orders without an algo ID", arg: SubscriptionArgument{Channel: channelGridSubOrders}, expErr: errSubscriptionParameter},
		{name: "a channel the package does not describe", arg: SubscriptionArgument{Channel: "an undescribed channel"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIs(t, checkSubscriptionArgument(&tc.arg), tc.expErr, "checkSubscriptionArgument should return the expected error")
		})
	}
}

func TestSubscriptionKeyMatch(t *testing.T) {
	t.Parallel()
	const tickers, account, configured = `{"channel":"tickers","instId":"BTC-USDT"}`, `{"channel":"account","ccy":"USDT"}`, `{"channel":"account","ccy":"USDT","extraParams":"{\"updateInterval\":\"0\"}"}`
	spot := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: tickers}
	key := subscriptionKey{spot}
	for _, tc := range []struct {
		name  string
		other subscription.MatchableKey
		exp   bool
	}{
		{name: "the same subscription", other: subscriptionKey{spot.Clone()}, exp: true},
		{name: "an exact key of the same subscription", other: &subscription.ExactKey{Subscription: spot.Clone()}, exp: true},
		{name: "another asset", other: subscriptionKey{&subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, QualifiedChannel: tickers}}},
		{name: "another argument", other: subscriptionKey{&subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"tickers","instId":"ETH-USDT"}`}}},
		{name: "no key", other: nil},
		{name: "a typed-nil exact key", other: (*subscription.ExactKey)(nil)},
		{name: "a typed-nil key", other: (*subscriptionKey)(nil)},
		{name: "a key without a subscription", other: subscriptionKey{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, key.Match(tc.other), "Match should compare the argument beside the exact key's fields")
		})
	}

	t.Run("parameters set apart subscriptions of one channel", func(t *testing.T) {
		t.Parallel()
		store := subscription.NewStore()
		plain := &subscription.Subscription{Channel: channelAccount, QualifiedChannel: account}
		plain.SetKey(subscriptionKey{plain})
		withInterval := &subscription.Subscription{Channel: channelAccount, QualifiedChannel: configured}
		withInterval.SetKey(subscriptionKey{withInterval})
		require.NoError(t, store.Add(plain), "Add must not error")
		require.NoError(t, store.Add(withInterval), "a subscription of other parameters must be added beside the first")
		assert.Same(t, withInterval, store.Get(subscriptionKey{&subscription.Subscription{Channel: channelAccount, QualifiedChannel: configured}}), "the store should find the subscription of its own parameters")
	})
}

func TestSubscriptionKeyGetSubscription(t *testing.T) {
	t.Parallel()
	spot := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT"}`}
	assert.Same(t, spot, subscriptionKey{spot}.GetSubscription(), "GetSubscription should return the keyed subscription")
}

func TestSubscriptionKeyString(t *testing.T) {
	t.Parallel()
	const tickers = `{"channel":"tickers","instId":"BTC-USDT"}`
	key := subscriptionKey{&subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: tickers}}
	assert.Equal(t, "ticker spot BTC/USDT "+tickers, key.String(), "String should name the exact key's fields and the argument")
}

func TestSubscriptionKeyGetQualifiedChannel(t *testing.T) {
	t.Parallel()
	tickers := `{"channel":"tickers","instId":"BTC-USDT"}`
	key := subscriptionKey{&subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: tickers}}
	assert.Equal(t, tickers, key.GetQualifiedChannel(), "GetQualifiedChannel should return the argument")
}

func TestSubscriptionRequestSize(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	sizes := make(chan int, 1)
	srv, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mockws.WsMockUpgrader(t, w, r, func(_ testing.TB, msg []byte, _ *gws.Conn) error {
			sizes <- len(msg)
			return nil
		})
	}))
	conn, err := ex.Websocket.CreateTestConnection(publicConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	conn.SetURL("ws" + strings.TrimPrefix(srv.URL, "http"))
	require.NoError(t, conn.Dial(t.Context(), dialer, nil, nil), "Dial must not error")
	t.Cleanup(func() { assert.NoError(t, conn.Shutdown(), "Shutdown should not error") })
	req := &WebsocketSubscriptionRequest{ID: ex.MessageID(), Operation: operationSubscribe, Arguments: []SubscriptionArgument{{Channel: channelAccount, Currency: currency.USDT, ExtraParams: `{"updateInterval":"<0>"}`}, {Channel: channelTickers, InstrumentID: mainPair}}}
	size, err := subscriptionRequestSize(req)
	require.NoError(t, err, "subscriptionRequestSize must not error")
	require.NoError(t, conn.SendJSONMessage(t.Context(), websocketRequestEPL, req), "SendJSONMessage must not error")
	select {
	case sent := <-sizes:
		assert.Equal(t, sent, size, "subscriptionRequestSize should measure the frame the connection sends")
	case <-time.After(time.Minute):
		require.FailNow(t, "the request must reach the peer")
	}
}

func TestIndexInstrumentID(t *testing.T) {
	t.Parallel()
	for in, exp := range map[currency.Pair]string{
		mainPair:          "BTC-USDT",
		perpetualSwapPair: "BTC-USDT",
		currency.NewPairWithDelimiter("BTC", "USD_UM-261225", currency.DashDelimiter):      "BTC-USD",
		currency.NewPairWithDelimiter("BTC", "USD-261127-60000-C", currency.DashDelimiter): "BTC-USD",
	} {
		t.Run(in.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, exp, indexInstrumentID(in).String(), "the instrument should be priced from its index")
		})
	}
}

func TestInit(t *testing.T) {
	t.Parallel()
	candlePrefixes := []string{channelCandle, channelIndexCandle, channelMarkPriceCandle, channelSpreadCandle}
	instrumentCandle := websocketChannel{businessConnection, channelScopeInstrument, instrumentAssets}
	indexCandle := websocketChannel{businessConnection, channelScopeIndex, instrumentAssets}
	spreadCandle := websocketChannel{businessConnection, channelScopeSpread, spreadAssets}
	for suffix := range candleIntervals {
		t.Run(suffix, func(t *testing.T) {
			t.Parallel()
			exp := map[string]websocketChannel{channelCandle + suffix: instrumentCandle, channelIndexCandle + suffix: indexCandle, channelMarkPriceCandle + suffix: instrumentCandle}
			if suffix != "1s" {
				exp[channelSpreadCandle+suffix] = spreadCandle
			}
			registered := make(map[string]websocketChannel, len(candlePrefixes))
			for _, prefix := range candlePrefixes {
				if c, ok := websocketChannels[prefix+suffix]; ok {
					registered[prefix+suffix] = c
				}
			}
			assert.Equal(t, exp, registered, "init should register the candlestick channels OKX accepts for the suffix")
		})
	}
	t.Run("undocumented suffix", func(t *testing.T) {
		t.Parallel()
		for _, prefix := range candlePrefixes {
			assert.NotContainsf(t, websocketChannels, prefix+"7m", "init should not register %s", prefix+"7m")
		}
	})
}

func TestCandleChannelSuffix(t *testing.T) {
	t.Parallel()
	for interval, exp := range map[kline.Interval]string{
		kline.ThousandMilliseconds: "1s",
		kline.FifteenMin:           "15m",
		kline.FourHour:             "4H",
		kline.SixHour:              "6Hutc",
		kline.OneWeek:              "1Wutc",
		kline.ThreeMonth:           "3Mutc",
	} {
		t.Run(exp, func(t *testing.T) {
			t.Parallel()
			got, err := candleChannelSuffix(interval)
			require.NoError(t, err, "candleChannelSuffix must not error")
			assert.Equal(t, exp, got, "the interval should use the UTC aligned channel where there is one")
		})
	}
	_, err := candleChannelSuffix(kline.OneYear)
	assert.ErrorIs(t, err, errUnsupportedCandleInterval, "an interval OKX does not stream should error")
}

func TestCandleChannelInterval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		channel, prefix string
		exp             kline.Interval
		expErr          error
	}{
		{"candle1m", channelCandle, kline.OneMin, nil},
		{"candle1Dutc", channelCandle, kline.OneDay, nil},
		{"candle1s", channelCandle, kline.ThousandMilliseconds, nil},
		{"sprd-candle3M", channelSpreadCandle, kline.ThreeMonth, nil},
		{"candle1Y", channelCandle, 0, kline.ErrInvalidInterval},
		{"candle", channelCandle, 0, kline.ErrInvalidInterval},
		{"tickers", channelCandle, 0, kline.ErrInvalidInterval},
	} {
		t.Run(tc.channel, func(t *testing.T) {
			t.Parallel()
			got, err := candleChannelInterval(tc.channel, tc.prefix)
			require.ErrorIsf(t, err, tc.expErr, "candleChannelInterval must return the expected error for %s", tc.channel)
			assert.Equalf(t, tc.exp, got, "%s should map to its interval", tc.channel)
		})
	}
}

func TestIsAssetChannel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		sub *subscription.Subscription
		exp bool
	}{
		{&subscription.Subscription{Channel: subscription.MyOrdersChannel, Asset: asset.Spot}, true},
		{&subscription.Subscription{Channel: subscription.MyOrdersChannel, Asset: asset.Spread}, true},
		{&subscription.Subscription{Channel: channelOrders}, true},
		{&subscription.Subscription{Channel: channelInstruments, Asset: asset.Margin}, true},
		{&subscription.Subscription{Channel: channelLiquidationOrders, Asset: asset.All}, true},
		{&subscription.Subscription{Channel: subscription.MyAccountChannel}, false},
		{&subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot}, false},
		{&subscription.Subscription{Channel: channelTickers, Asset: asset.Spot}, false},
		{&subscription.Subscription{Channel: subscription.CandlesChannel, Asset: asset.Spot, Interval: kline.TenMin}, false},
		{&subscription.Subscription{Channel: "unknown"}, false},
	} {
		t.Run(strings.TrimSpace(tc.sub.Channel+" "+tc.sub.Asset.String()), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, isAssetChannel(tc.sub), "the channel should be classified by its scope")
		})
	}

	t.Run("asset channels subscribe once for every instrument", func(t *testing.T) {
		t.Parallel()
		for _, channel := range []string{subscription.MyOrdersChannel, channelOrders, channelInstruments, channelLiquidationOrders} {
			t.Run(channel, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "test exchange setup must succeed")
				sub := &subscription.Subscription{Enabled: true, Channel: channel, Asset: asset.PerpetualSwap}
				name, err := channelName(sub, asset.PerpetualSwap)
				require.NoError(t, err, "channelName must not error")
				ex.Websocket.SetCanUseAuthenticatedEndpoints(requiresLogin(name))
				ex.Features.Subscriptions = subscription.List{sub}
				subs, err := ex.generateSubscriptions(t.Context(), channelConnection(name))
				require.NoError(t, err, "asset subscription expansion must succeed")
				require.Len(t, subs, 1, "all enabled instruments must share one asset subscription")
				assert.JSONEq(t, fmt.Sprintf(`{"channel":%q,"instType":"SWAP"}`, name), subs[0].QualifiedChannel, "asset channels should omit instrument-specific arguments")
			})
		}
	})
}

func TestPublicLiquidationSubscriptionCycle(t *testing.T) {
	t.Parallel()
	ex := newPatientExchange(t)
	ex.Features.Subscriptions = subscription.List{{Enabled: true, Channel: channelLiquidationOrders, Asset: asset.PerpetualSwap}}
	public, err := ex.generateSubscriptions(t.Context(), publicConnection)
	require.NoError(t, err, "public subscription expansion must succeed")
	require.Len(t, public, 1, "all enabled swap instruments must share one subscription")
	require.False(t, public[0].Authenticated, "liquidation observations must use public data")
	require.JSONEq(t, `{"channel":"liquidation-orders","instType":"SWAP"}`, public[0].QualifiedChannel, "subscription must match the documented asset scope")
	private, err := ex.generateSubscriptions(t.Context(), privateConnection)
	require.NoError(t, err, "private subscription expansion must succeed")
	require.Empty(t, private, "liquidation observations must not require credentials")

	done := make(chan struct{})
	server, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		assert.Equal(t, "/ws/v5/public", r.URL.Path, "liquidations should use the public socket")
		conn, err := (&gws.Upgrader{}).Upgrade(w, r, nil)
		if !assert.NoError(t, err, "local websocket upgrade should succeed") {
			return
		}
		defer conn.Close()
		assert.NoError(t, conn.SetReadDeadline(time.Now().Add(2*time.Minute)), "mock reads should be bounded")
		for _, operation := range []string{operationSubscribe, operationUnsubscribe} {
			_, payload, err := conn.ReadMessage()
			if !assert.NoError(t, err, "subscription message should arrive") {
				return
			}
			var req WebsocketSubscriptionRequest
			if !assert.NoError(t, json.Unmarshal(payload, &req), "subscription message should decode") {
				return
			}
			assert.NotEmpty(t, req.ID, "the request should carry an ID for its reply to echo")
			assert.JSONEq(t, fmt.Sprintf(`{"id":%q,"op":%q,"args":[{"channel":"liquidation-orders","instType":"SWAP"}]}`, req.ID, operation), string(payload), "wire request should contain only documented arguments")
			assert.NoError(t, conn.WriteMessage(gws.TextMessage, []byte(`{"id":"`+req.ID+`","event":"`+operation+`","arg":{"channel":"liquidation-orders","instType":"SWAP"},"connId":"a4d3ae55"}`)), "acknowledgement should write")
			if operation == operationSubscribe {
				assert.NoError(t, conn.WriteMessage(gws.TextMessage, []byte(`{"arg":{"channel":"liquidation-orders","instType":"SWAP"},"data":[{"instId":"BTC-USDT-SWAP","instType":"SWAP","details":[{"bkPx":"60000","posSide":"short","side":"buy","sz":"13","ts":"1700000000000"}]}]}`)), "liquidation push should write")
			}
		}
	}))
	conn, err := ex.Websocket.CreateTestConnection(publicConnection)
	require.NoError(t, err, "public connection must be available without authentication")
	require.Contains(t, conn.GetURL(), "/ws/v5/public", "default public connection must use the documented route")
	conn.SetURL("ws" + strings.TrimPrefix(server.URL, "http") + "/ws/v5/public")
	require.NoError(t, conn.Dial(t.Context(), dialer, nil, nil), "local public socket must connect")
	read := make(chan struct{})
	go func() {
		defer close(read)
		for {
			response := conn.ReadMessage()
			if response.Raw == nil {
				return
			}
			assert.NoError(t, ex.wsHandleData(context.Background(), conn, response.Raw), "each frame should be handled")
		}
	}()
	t.Cleanup(func() {
		assert.NoError(t, conn.Shutdown(), "local socket should close")
		select {
		case <-read:
		case <-time.After(time.Minute):
			assert.Fail(t, "the reader should stop once the socket closes")
		}
	})
	require.NoError(t, ex.Subscribe(t.Context(), conn, public), "asset subscription must be acknowledged")
	exp := &WebsocketLiquidationOrdersPush{
		Argument: SubscriptionArgument{Channel: channelLiquidationOrders, InstrumentType: instTypeSwap},
		Data: []WebsocketLiquidationOrder{{
			InstrumentType: instTypeSwap,
			InstrumentID:   perpetualSwapPair,
			Details:        []WebsocketLiquidationOrderDetail{{Side: "buy", PositionSide: positionSideShort, BankruptcyPrice: 60000, Size: 13, Timestamp: types.Time(time.UnixMilli(1700000000000))}},
		}},
	}
	select {
	case response := <-ex.Websocket.DataHandler.C:
		assert.Equal(t, exp, response.Data, "the liquidation push should decode its contracts unconverted")
	case <-time.After(time.Minute):
		require.FailNow(t, "the liquidation push must be relayed")
	}
	require.NoError(t, ex.Unsubscribe(t.Context(), conn, public), "asset unsubscription must be acknowledged")
	select {
	case <-done:
	case <-time.After(time.Minute):
		require.FailNow(t, "mock subscription cycle must complete")
	}
}

func TestSentSubscriptions(t *testing.T) {
	t.Parallel()
	const btcUSDTTickers, btcUSDTTrades = `{"channel":"tickers","instId":"BTC-USDT"}`, `{"channel":"trades","instId":"BTC-USDT"}`
	const oneMinute, fiveMinutes = `{"channel":"candle1m","instId":"BTC-USDT"}`, `{"channel":"candle5m","instId":"BTC-USDT"}`
	sub := func(channel string, a asset.Item, qualifiedChannel string) *subscription.Subscription {
		return &subscription.Subscription{Channel: channel, Asset: a, Pairs: currency.Pairs{mainPair}, QualifiedChannel: qualifiedChannel}
	}
	candles := func(a asset.Item, interval kline.Interval, qualifiedChannel string) *subscription.Subscription {
		return &subscription.Subscription{Channel: subscription.CandlesChannel, Asset: a, Pairs: currency.Pairs{mainPair}, Interval: interval, QualifiedChannel: qualifiedChannel}
	}
	const account, configuredAccount = `{"channel":"account","ccy":"USDT"}`, `{"channel":"account","ccy":"USDT","extraParams":"{\"updateInterval\":\"0\"}"}`
	for _, tc := range []struct {
		name           string
		held           *subscription.Subscription
		tracked        bool
		heldListed     bool
		heldEquivalent bool
		elsewhere      *subscription.Subscription
		operation      string
		noConn         bool
		typedNilConn   bool
		subs           subscription.List
		exp            []bool
	}{
		{name: "no subscriptions", exp: []bool{}},
		{name: "distinct arguments", subs: subscription.List{sub(channelTickers, asset.Spot, btcUSDTTickers), sub(channelTrades, asset.Spot, btcUSDTTrades), sub(channelTickers, asset.PerpetualSwap, `{"channel":"tickers","instId":"BTC-USDT-SWAP"}`)}, exp: []bool{true, true, true}},
		{name: "spot and margin of one argument", subs: subscription.List{sub(channelTickers, asset.Spot, btcUSDTTickers), sub(channelTickers, asset.Margin, btcUSDTTickers)}, exp: []bool{true, false}},
		{name: "margin and spot of one argument", subs: subscription.List{sub(channelTickers, asset.Margin, btcUSDTTickers), sub(channelTickers, asset.Spot, btcUSDTTickers)}, exp: []bool{true, false}},
		{name: "channels of one asset spelled apart with one argument", subs: subscription.List{sub(subscription.TickerChannel, asset.Spot, btcUSDTTickers), sub(channelTickers, asset.Spot, btcUSDTTickers)}, exp: []bool{true, false}},
		{name: "spot and margin of different intervals", subs: subscription.List{candles(asset.Spot, kline.OneMin, oneMinute), candles(asset.Margin, kline.FiveMin, fiveMinutes)}, exp: []bool{true, true}},
		{name: "spot and margin of one interval", subs: subscription.List{candles(asset.Spot, kline.OneMin, oneMinute), candles(asset.Margin, kline.OneMin, oneMinute)}, exp: []bool{true, false}},
		{name: "an argument a tracked subscription on the connection keeps", held: sub(subscription.TickerChannel, asset.Spot, btcUSDTTickers), tracked: true, subs: subscription.List{sub(channelTickers, asset.Margin, btcUSDTTickers), sub(channelTrades, asset.Margin, btcUSDTTrades)}, exp: []bool{false, true}},
		{name: "a subscription the connection holds untracked keeps nothing", held: sub(subscription.TickerChannel, asset.Spot, btcUSDTTickers), subs: subscription.List{sub(channelTickers, asset.Margin, btcUSDTTickers)}, exp: []bool{true}},
		{name: "a subscription tracked on another connection keeps nothing", elsewhere: sub(subscription.TickerChannel, asset.Spot, btcUSDTTickers), subs: subscription.List{sub(channelTickers, asset.Margin, btcUSDTTickers)}, exp: []bool{true}},
		{name: "a listed subscription the connection holds keeps nothing", held: sub(subscription.TickerChannel, asset.Spot, btcUSDTTickers), tracked: true, heldListed: true, subs: subscription.List{sub(channelTickers, asset.Margin, btcUSDTTickers)}, exp: []bool{true, false}},
		{name: "an equivalent of a subscription the connection holds stands for it", held: sub(subscription.TickerChannel, asset.Spot, btcUSDTTickers), tracked: true, heldEquivalent: true, subs: subscription.List{sub(channelTickers, asset.Margin, btcUSDTTickers)}, exp: []bool{true, false}},
		{
			name: "a subscription with another argument does not stand for one the connection holds", held: &subscription.Subscription{Channel: channelAccount, QualifiedChannel: account}, tracked: true,
			subs: subscription.List{{Channel: channelAccount, QualifiedChannel: configuredAccount}, {Channel: subscription.MyAccountChannel, QualifiedChannel: account}}, exp: []bool{true, false},
		},
		{name: "an argument a tracked subscription on the connection keeps spelt apart", held: sub(subscription.TickerChannel, asset.Spot, `{ "instId": "BTC-USDT", "channel": "tickers" }`), tracked: true, subs: subscription.List{sub(channelTickers, asset.Margin, btcUSDTTickers)}, exp: []bool{false}},
		{name: "an unsubscription of a subscription the connection holds, spelling its argument apart, is sent", held: sub(subscription.TickerChannel, asset.Spot, btcUSDTTickers), tracked: true, operation: operationUnsubscribe, subs: subscription.List{sub(subscription.TickerChannel, asset.Spot, `{"instId":"BTC-USDT","channel":"tickers"}`)}, exp: []bool{true}},
		{name: "subscriptions of one argument spelt apart", subs: subscription.List{sub(channelTickers, asset.Spot, btcUSDTTickers), sub(channelTickers, asset.Margin, `{ "instId": "BTC-USDT", "channel": "tickers" }`)}, exp: []bool{true, false}},
		{name: "an argument which does not decode", subs: subscription.List{sub(channelTickers, asset.Spot, `{"channel":`)}, exp: []bool{false}},
		{name: "no connection", noConn: true, subs: subscription.List{sub(channelTickers, asset.Spot, btcUSDTTickers), sub(channelTickers, asset.Margin, btcUSDTTickers)}, exp: []bool{true, false}},
		{name: "a typed-nil connection", typedNilConn: true, subs: subscription.List{sub(channelTickers, asset.Spot, btcUSDTTickers), sub(channelTickers, asset.Margin, btcUSDTTickers)}, exp: []bool{true, false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
			require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
			subs := tc.subs
			if tc.held != nil {
				require.NoError(t, conn.Subscriptions().Add(tc.held), "the connection must hold the subscription")
				if tc.tracked {
					require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, tc.held), "AddSuccessfulSubscriptions must not error")
				}
				if tc.heldListed {
					subs = append(subscription.List{tc.held}, subs...)
				}
				if tc.heldEquivalent {
					subs = append(subscription.List{tc.held.Clone()}, subs...)
				}
			}
			if tc.elsewhere != nil {
				other := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
				require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, other), "TrackTestConnection must not error")
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(other, tc.elsewhere), "AddSuccessfulSubscriptions must not error")
				require.NoError(t, other.Subscriptions().Add(tc.elsewhere), "the other connection must hold the subscription")
			}
			var c websocket.Connection = conn
			switch {
			case tc.noConn:
				c = nil
			case tc.typedNilConn:
				c = (*subscriptionRecorderConnection)(nil)
			}
			exp := make(map[*subscription.Subscription]bool)
			for i, s := range subs {
				if tc.exp[i] {
					exp[s] = true
				}
			}
			assert.Equal(t, exp, ex.sentSubscriptions(c, subs, cmp.Or(tc.operation, operationSubscribe)), "a subscription should send its argument unless an earlier one or one the connection keeps does")
		})
	}
}

// recordUnanswered records an unsubscribe request for sub's argument on conn which OKX left unanswered
func recordUnanswered(t *testing.T, r *subscriptionRequests, conn websocket.Connection, sub *subscription.Subscription) {
	t.Helper()
	var arg SubscriptionArgument
	require.NoError(t, json.Unmarshal([]byte(sub.QualifiedChannel), &arg), "the argument must decode")
	r.answer(conn, &WebsocketSubscriptionRequest{Operation: operationUnsubscribe, Arguments: []SubscriptionArgument{arg}, unanswered: true}, nil)
}

func TestServedArguments(t *testing.T) {
	t.Parallel()
	decode := func(argument string) SubscriptionArgument {
		var arg SubscriptionArgument
		require.NoError(t, json.Unmarshal([]byte(argument), &arg), "the argument must decode")
		return arg
	}
	tickers := func(argument string) *subscription.Subscription {
		return &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: argument}
	}
	keyed := func(s *subscription.Subscription, key any) *subscription.Subscription {
		if key == nil {
			key = subscriptionKey{s}
		}
		s.SetKey(key)
		return s
	}
	const btcUSDTTickers, btcUSDTTrades = `{"channel":"tickers","instId":"BTC-USDT"}`, `{"channel":"trades","instId":"BTC-USDT"}`
	const respelt = `{"instId":"BTC-USDT","channel":"tickers"}`
	ignoringAsset := tickers(btcUSDTTickers)
	ignoringAsset.SetKey(subscription.IgnoringAssetKey{Subscription: ignoringAsset})
	for _, tc := range []struct {
		name       string
		held       subscription.List
		untracked  bool
		listed     subscription.List
		listedHeld bool
		unanswered bool
		// unansweredElsewhere records the unanswered unsubscription on another connection holding the subscription
		unansweredElsewhere bool
		operation           string
		noConn              bool
		typedNilConn        bool
		exp                 map[SubscriptionArgument]bool
	}{
		{
			name: "the arguments of the tracked subscriptions the connection holds as the requests decode them",
			held: subscription.List{tickers(`{ "instId": "BTC-USDT", "channel": "tickers" }`), {Channel: subscription.AllTradesChannel, Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, QualifiedChannel: btcUSDTTrades}},
			exp:  map[SubscriptionArgument]bool{decode(btcUSDTTickers): true, decode(btcUSDTTrades): true},
		},
		{name: "the argument of a tracked subscription held under a key of the caller's", held: subscription.List{keyed(tickers(btcUSDTTickers), "caller key")}, exp: map[SubscriptionArgument]bool{decode(btcUSDTTickers): true}},
		{name: "a subscription the connection holds untracked serves nothing", held: subscription.List{tickers(btcUSDTTickers)}, untracked: true, exp: map[SubscriptionArgument]bool{}},
		{name: "a subscription standing for a listed one serves nothing", held: subscription.List{tickers(btcUSDTTickers)}, listed: subscription.List{keyed(tickers(btcUSDTTickers), nil)}, exp: map[SubscriptionArgument]bool{}},
		{name: "a subscription held with the key and argument generation gives a listed one serves nothing for a subscription, whatever the listed one's own key", held: subscription.List{keyed(tickers(btcUSDTTickers), nil)}, listed: subscription.List{keyed(tickers(btcUSDTTickers), "caller key")}, exp: map[SubscriptionArgument]bool{}},
		{name: "a subscription held with the key and argument generation gives a listed one serves its argument for an unsubscription the listed one's own key does not find it for", held: subscription.List{keyed(tickers(btcUSDTTickers), nil)}, listed: subscription.List{keyed(tickers(btcUSDTTickers), "caller key")}, operation: operationUnsubscribe, exp: map[SubscriptionArgument]bool{decode(btcUSDTTickers): true}},
		{
			name: "a subscription held with the key and argument generation gives a listed one serves its argument for an unsubscription the listed one's own key finds another for",
			held: subscription.List{keyed(tickers(btcUSDTTickers), nil), keyed(tickers(btcUSDTTickers), "caller key")}, listed: subscription.List{keyed(tickers(btcUSDTTickers), "caller key")}, operation: operationUnsubscribe,
			exp: map[SubscriptionArgument]bool{decode(btcUSDTTickers): true},
		},
		{name: "a subscription a listed one's own key finds serves nothing for an unsubscription, whatever the listed one's spelling of its argument", held: subscription.List{tickers(btcUSDTTickers)}, listed: subscription.List{tickers(respelt)}, operation: operationUnsubscribe, exp: map[SubscriptionArgument]bool{}},
		{name: "a subscription a listed one's own key of the caller's finds serves nothing for an unsubscription, whatever the listed one's spelling of its argument", held: subscription.List{keyed(tickers(btcUSDTTickers), "caller key")}, listed: subscription.List{keyed(tickers(respelt), "caller key")}, operation: operationUnsubscribe, exp: map[SubscriptionArgument]bool{}},
		{name: "a subscription a listed one's own key finds serves its argument for a subscription", held: subscription.List{tickers(btcUSDTTickers)}, listed: subscription.List{tickers(respelt)}, exp: map[SubscriptionArgument]bool{decode(btcUSDTTickers): true}},
		{
			name: "a subscription another listed one's own key can find serves its argument for an unsubscription when the connection holds the listed one",
			held: subscription.List{ignoringAsset, keyed(&subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, QualifiedChannel: btcUSDTTickers}, nil)}, listedHeld: true, operation: operationUnsubscribe,
			exp: map[SubscriptionArgument]bool{decode(btcUSDTTickers): true},
		},
		{name: "a subscription whose argument's unsubscription on the connection OKX left unanswered serves nothing for a subscription", held: subscription.List{tickers(btcUSDTTickers)}, unanswered: true, exp: map[SubscriptionArgument]bool{}},
		{name: "a subscription whose argument's unsubscription on the connection OKX left unanswered serves its argument for an unsubscription", held: subscription.List{tickers(btcUSDTTickers)}, unanswered: true, operation: operationUnsubscribe, exp: map[SubscriptionArgument]bool{decode(btcUSDTTickers): true}},
		{name: "a subscription whose argument's unsubscription on another connection OKX left unanswered serves its argument", held: subscription.List{tickers(btcUSDTTickers)}, unansweredElsewhere: true, exp: map[SubscriptionArgument]bool{decode(btcUSDTTickers): true}},
		{name: "an argument which does not decode serves nothing", held: subscription.List{tickers(`{"channel":`)}, exp: map[SubscriptionArgument]bool{}},
		{name: "no connection", noConn: true, exp: map[SubscriptionArgument]bool{}},
		{name: "a typed-nil connection", typedNilConn: true, exp: map[SubscriptionArgument]bool{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
			require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
			for _, s := range tc.held {
				require.NoError(t, conn.Subscriptions().Add(s), "the connection must hold the subscription")
				if !tc.untracked {
					require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
				}
			}
			if tc.unanswered {
				recordUnanswered(t, &ex.subscriptionRequests, conn, tc.held[0])
			}
			if tc.unansweredElsewhere {
				other := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
				require.NoError(t, other.subscriptions.Add(tc.held[0]), "the other connection must hold the subscription")
				recordUnanswered(t, &ex.subscriptionRequests, other, tc.held[0])
			}
			listed := tc.listed
			if tc.listedHeld {
				listed = subscription.List{tc.held[0]}
			}
			var c websocket.Connection = conn
			switch {
			case tc.noConn:
				c = nil
			case tc.typedNilConn:
				c = (*subscriptionRecorderConnection)(nil)
			}
			// A key matching several subscriptions finds the first in the store's map order, so each row is read repeatedly
			for range 256 {
				require.Equal(t, tc.exp, ex.servedArguments(c, listed, cmp.Or(tc.operation, operationSubscribe)), "servedArguments must return the decoded arguments of the tracked subscriptions the connection holds outside those listed")
			}
		})
	}
}

func TestTrackedSubscriptions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		tracked   bool
		shadowed  bool
		replaced  bool
		callerKey bool
		exp       bool
	}{
		{name: "a tracked subscription", tracked: true, exp: true},
		{name: "a tracked subscription an earlier setup's subscription matches by its default key", tracked: true, shadowed: true, exp: true},
		{name: "a tracked subscription held under a key of the caller's", tracked: true, callerKey: true, exp: true},
		{name: "a subscription the manager does not track"},
		{name: "a subscription whose key and argument the manager tracks another for", replaced: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			business := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
			require.NoError(t, ex.Websocket.TrackTestConnection(businessConnection, business), "TrackTestConnection must not error")
			spreadTickers := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spread, Pairs: currency.Pairs{spreadPair}, QualifiedChannel: `{"channel":"sprd-tickers","sprdId":"BTC-USDT_BTC-USDT-SWAP"}`}
			if tc.callerKey {
				spreadTickers.Key = "caller key"
			}
			if tc.shadowed {
				public := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
				require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, public), "TrackTestConnection must not error")
				shadow := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spread, Pairs: currency.Pairs{spreadPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT"}`}
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(public, shadow), "AddSuccessfulSubscriptions must not error")
			}
			if tc.tracked {
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(business, spreadTickers), "AddSuccessfulSubscriptions must not error")
			}
			if tc.replaced {
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(business, spreadTickers.Clone()), "AddSuccessfulSubscriptions must not error")
			}
			if tc.shadowed {
				require.NotSame(t, spreadTickers, ex.Websocket.GetSubscription(spreadTickers), "the earlier setup's subscription must match the default key first")
			}
			assert.Equal(t, tc.exp, ex.trackedSubscriptions()[spreadTickers], "trackedSubscriptions should hold the subscription only when the manager tracks it itself")
		})
	}
}

func TestInverseSpotMarginSubscription(t *testing.T) {
	t.Parallel()

	pair := currency.NewBTCUSDT()
	for _, tc := range []struct {
		name     string
		sub      *subscription.Subscription
		expOK    bool
		expAsset asset.Item
	}{
		{name: "nil", sub: nil, expOK: false},
		{name: "spot to margin", sub: &subscription.Subscription{Asset: asset.Spot, Pairs: []currency.Pair{pair}, Channel: subscription.TickerChannel}, expOK: true, expAsset: asset.Margin},
		{name: "margin to spot", sub: &subscription.Subscription{Asset: asset.Margin, Pairs: []currency.Pair{pair}, Channel: subscription.TickerChannel}, expOK: true, expAsset: asset.Spot},
		{name: "non spot margin", sub: &subscription.Subscription{Asset: asset.USDTMarginedFutures, Pairs: []currency.Pair{pair}, Channel: subscription.TickerChannel}, expOK: false},
		{name: "asset channel", sub: &subscription.Subscription{Asset: asset.Spot, Pairs: []currency.Pair{pair}, Channel: subscription.MyOrdersChannel}, expOK: false},
		{name: "an argument naming an instrument", sub: &subscription.Subscription{Asset: asset.Spot, Pairs: []currency.Pair{pair}, Channel: subscription.TickerChannel, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT"}`}, expOK: true, expAsset: asset.Margin},
		{name: "an argument naming a spread", sub: &subscription.Subscription{Asset: asset.Spot, Channel: channelSpreadCandle + "1m", Params: map[string]any{"sprdId": "BTC-USDT_BTC-USDT-SWAP"}, QualifiedChannel: `{"channel":"sprd-candle1m","sprdId":"BTC-USDT_BTC-USDT-SWAP"}`}, expOK: true, expAsset: asset.Margin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			inverse, ok := inverseSpotMarginSubscription(tc.sub)
			require.Equal(t, tc.expOK, ok, "inverseSpotMarginSubscription must report whether an inverse exists")
			if !tc.expOK {
				require.Nil(t, inverse, "no inverse must be returned")
				return
			}
			require.NotNil(t, inverse, "the inverse must be returned")
			require.NotSame(t, tc.sub, inverse, "the inverse must be a copy")
			require.Equal(t, tc.expAsset, inverse.Asset, "the inverse must hold the other asset")
			require.Equal(t, tc.sub.Channel, inverse.Channel, "the inverse must keep the channel")
			require.Equal(t, tc.sub.Pairs, inverse.Pairs, "the inverse must keep the pairs")
			require.Equal(t, tc.sub.QualifiedChannel, inverse.QualifiedChannel, "the inverse must keep the argument")
		})
	}
}

func TestSharesArgument(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		sub  *subscription.Subscription
		exp  bool
	}{
		{name: "a channel subscribed with neither asset nor instrument", sub: &subscription.Subscription{Asset: asset.PerpetualSwap, Channel: channelStatus, QualifiedChannel: `{"channel":"status"}`}, exp: true},
		{name: "a channel subscribed with neither asset nor instrument, for no asset", sub: &subscription.Subscription{Channel: channelStatus, QualifiedChannel: `{"channel":"status"}`}, exp: true},
		{name: "a channel the package does not describe, which is subscribed as those are", sub: &subscription.Subscription{Asset: asset.PerpetualSwap, Channel: "new-channel", QualifiedChannel: `{"channel":"new-channel"}`}, exp: true},
		{name: "an index ticker", sub: &subscription.Subscription{Asset: asset.PerpetualSwap, Channel: channelIndexTickers, QualifiedChannel: `{"channel":"index-tickers","instId":"BTC-USDT"}`}, exp: true},
		{name: "an index candle", sub: &subscription.Subscription{Asset: asset.Options, Channel: channelIndexCandle + "1m", QualifiedChannel: `{"channel":"index-candle1m","instId":"BTC-USD"}`}, exp: true},
		{name: "a spot instrument", sub: &subscription.Subscription{Asset: asset.Spot, Channel: channelTickers, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT"}`}, exp: true},
		{name: "a margin instrument", sub: &subscription.Subscription{Asset: asset.Margin, Channel: channelTickers, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT"}`}, exp: true},
		{name: "a derivative instrument", sub: &subscription.Subscription{Asset: asset.PerpetualSwap, Channel: channelTickers, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT-SWAP"}`}},
		{name: "a derivative instrument with its type", sub: &subscription.Subscription{Asset: asset.Futures, Channel: channelEstimatedPrice, QualifiedChannel: `{"channel":"estimated-price","instType":"FUTURES","instId":"BTC-USD-261225"}`}},
		{name: "a spread", sub: &subscription.Subscription{Asset: asset.Spread, Channel: channelSpreadTickers, QualifiedChannel: `{"channel":"sprd-tickers","sprdId":"BTC-USDT_BTC-USDT-SWAP"}`}},
		{name: "a spot asset", sub: &subscription.Subscription{Asset: asset.Spot, Channel: channelInstruments, QualifiedChannel: `{"channel":"instruments","instType":"SPOT"}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, sharesArgument(tc.sub), "sharesArgument should return whether another asset or instrument can have the subscription's argument")
		})
	}
}

func TestTrackEquivalentSubscriptionsOnExistingConnection(t *testing.T) {
	t.Parallel()
	for _, channel := range []string{channelInstruments, channelLiquidationOrders, channelOrders, subscription.MyOrdersChannel} {
		for _, a := range []asset.Item{asset.Spot, asset.Margin} {
			t.Run(channel+"/"+a.String(), func(t *testing.T) {
				t.Parallel()
				tracked := new(Exchange)
				require.NoError(t, testexch.Setup(tracked), "exchange must initialise")
				other := asset.Margin
				if a == asset.Margin {
					other = asset.Spot
				}
				name, err := channelName(&subscription.Subscription{Channel: channel}, a)
				require.NoError(t, err, "channelName must not error")
				incoming := &subscription.Subscription{
					Asset: a, Channel: channel, Pairs: currency.Pairs{currency.NewBTCUSDT()},
					QualifiedChannel: fmt.Sprintf(`{"channel":%q,"instType":%q}`, name, GetInstrumentTypeFromAssetItem(a)),
				}
				existing := incoming.Clone()
				existing.Asset = other
				conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
				require.NoError(t, tracked.Websocket.AddSuccessfulSubscriptions(conn, existing), "existing asset must be tracked by the manager")
				require.NoError(t, conn.subscriptions.Add(existing), "existing asset must belong to the connection")
				remaining, attached, err := tracked.trackEquivalentSubscriptionsOnExistingConnection(t.Context(), conn, subscription.List{incoming})
				require.NoError(t, err, "asset-scoped subscription must be evaluated")
				require.Equal(t, subscription.List{incoming}, remaining, "different instrument type must remain for outbound subscription")
				require.Empty(t, attached, "asset-scoped subscriptions must not be attached as equivalents")
				require.Empty(t, conn.Requests(), "equivalence hook must leave outbound handling to the caller")
			})
		}
	}

	newEquivalentSubs := func() (*subscription.Subscription, *subscription.Subscription) {
		pair := currency.NewBTCUSDT()
		marginSub := &subscription.Subscription{Asset: asset.Margin, Pairs: []currency.Pair{pair}, Channel: subscription.TickerChannel}
		spotSub := &subscription.Subscription{Asset: asset.Spot, Pairs: []currency.Pair{pair}, Channel: subscription.TickerChannel}
		marginSub.QualifiedChannel = `{"channel":"tickers","instId":"BTC-USDT"}`
		spotSub.QualifiedChannel = marginSub.QualifiedChannel
		return marginSub, spotSub
	}

	t.Run("TracksEquivalentOnOwningConnection", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "exchange must initialise")
		marginSub, spotSub := newEquivalentSubs()

		existingConn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, tracked.Websocket.AddSuccessfulSubscriptions(existingConn, marginSub), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, existingConn.subscriptions.Add(marginSub), "the connection must hold the margin subscription")

		remaining, trackedSubs, err := tracked.trackEquivalentSubscriptionsOnExistingConnection(t.Context(), existingConn, subscription.List{spotSub})
		require.NoError(t, err, "trackEquivalentSubscriptionsOnExistingConnection must not error")
		require.Empty(t, remaining, "equivalent spot subscription must be tracked on the existing connection")
		require.Len(t, trackedSubs, 1, "the spot subscription must be tracked")
		require.Same(t, spotSub, trackedSubs[0], "the spot subscription itself must be tracked")
		require.Empty(t, existingConn.Requests(), "tracking on an existing connection must not emit a new outbound subscribe request")
		require.Nil(t, tracked.Websocket.GetSubscription(spotSub), "hook must not mutate manager-level tracking state directly")
		require.Len(t, existingConn.subscriptions.List(), 1, "hook must not mutate connection subscription stores directly")
	})

	t.Run("tracks a subscription whose inverse a connection the manager manages holds", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "exchange must initialise")
		marginSub, spotSub := newEquivalentSubs()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, tracked.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		require.NoError(t, tracked.Websocket.AddSuccessfulSubscriptions(conn, marginSub), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.subscriptions.Add(marginSub), "the connection must hold the margin subscription")
		remaining, trackedSubs, err := tracked.trackEquivalentSubscriptionsOnExistingConnection(t.Context(), conn, subscription.List{spotSub})
		require.NoError(t, err, "trackEquivalentSubscriptionsOnExistingConnection must not error")
		assert.Empty(t, remaining, "a subscription whose inverse a managed connection holds should not remain")
		assert.Equal(t, subscription.List{spotSub}, trackedSubs, "a subscription whose inverse a managed connection holds should be tracked")
		assert.Empty(t, conn.Requests(), "the hook should send nothing")
	})

	t.Run("tracks a subscription naming a spread on the connection holding its argument", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "exchange must initialise")
		marginSub := &subscription.Subscription{Asset: asset.Margin, Channel: channelSpreadCandle + "1m", Params: map[string]any{"sprdId": spreadPair.String()}, QualifiedChannel: `{"channel":"sprd-candle1m","sprdId":"BTC-USDT_BTC-USDT-SWAP"}`}
		spotSub := marginSub.Clone()
		spotSub.Asset = asset.Spot
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, tracked.Websocket.AddSuccessfulSubscriptions(conn, marginSub), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.subscriptions.Add(marginSub), "the connection must hold the margin subscription")
		remaining, trackedSubs, err := tracked.trackEquivalentSubscriptionsOnExistingConnection(t.Context(), conn, subscription.List{spotSub})
		require.NoError(t, err, "trackEquivalentSubscriptionsOnExistingConnection must not error")
		assert.Empty(t, remaining, "a subscription whose argument the connection holds should not remain")
		assert.Equal(t, subscription.List{spotSub}, trackedSubs, "a subscription whose argument the connection holds should be tracked")
		assert.Empty(t, conn.Requests(), "the hook should send nothing for an argument the connection holds")
	})

	for name, tc := range map[string]struct{ channel, argument string }{
		"index subscription":                         {channelIndexTickers, `{"channel":"index-tickers","instId":"BTC-USDT"}`},
		"index candle subscription":                  {channelIndexCandle + "1m", `{"channel":"index-candle1m","instId":"BTC-USDT"}`},
		"subscription to a channel without an asset": {channelStatus, `{"channel":"status"}`},
	} {
		t.Run("tracks a derivative's "+name+" on the connection holding its argument", func(t *testing.T) {
			t.Parallel()
			tracked := new(Exchange)
			require.NoError(t, testexch.Setup(tracked), "exchange must initialise")
			spotSub := &subscription.Subscription{Asset: asset.Spot, Channel: tc.channel, Pairs: currency.Pairs{mainPair}, QualifiedChannel: tc.argument}
			swapSub := spotSub.Clone()
			swapSub.Asset, swapSub.Pairs = asset.PerpetualSwap, currency.Pairs{perpetualSwapPair}
			conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
			require.NoError(t, tracked.Websocket.AddSuccessfulSubscriptions(conn, spotSub), "AddSuccessfulSubscriptions must not error")
			require.NoError(t, conn.subscriptions.Add(spotSub), "the connection must hold the spot subscription")
			remaining, trackedSubs, err := tracked.trackEquivalentSubscriptionsOnExistingConnection(t.Context(), conn, subscription.List{swapSub})
			require.NoError(t, err, "trackEquivalentSubscriptionsOnExistingConnection must not error")
			assert.Empty(t, remaining, "a subscription whose argument the connection holds should not remain")
			assert.Equal(t, subscription.List{swapSub}, trackedSubs, "a subscription whose argument the connection holds should be tracked")
			assert.Empty(t, conn.Requests(), "the hook should send nothing for an argument the connection holds")
		})
	}

	t.Run("leaves a subscription whose inverse on the connection holds another argument", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "exchange must initialise")
		spotSub := &subscription.Subscription{Asset: asset.Spot, Channel: channelOrderBooks, Params: map[string]any{"instId": "SOL-USDT"}, QualifiedChannel: `{"channel":"books","instId":"SOL-USDT"}`}
		marginSub := &subscription.Subscription{Asset: asset.Margin, Channel: channelOrderBooks, Params: map[string]any{"instId": "ETH-USDT"}, QualifiedChannel: `{"channel":"books","instId":"ETH-USDT"}`}
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, tracked.Websocket.AddSuccessfulSubscriptions(conn, spotSub), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.subscriptions.Add(spotSub), "the connection must hold the spot subscription")
		remaining, trackedSubs, err := tracked.trackEquivalentSubscriptionsOnExistingConnection(t.Context(), conn, subscription.List{marginSub})
		require.NoError(t, err, "trackEquivalentSubscriptionsOnExistingConnection must not error")
		assert.Equal(t, subscription.List{marginSub}, remaining, "a subscription to another argument should remain to be subscribed")
		assert.Empty(t, trackedSubs, "a subscription to another argument should not be tracked as an equivalent")
		assert.Empty(t, conn.Requests(), "the hook should send nothing for a subscription it leaves")
	})

	t.Run("SkipsConnectionWithoutInverse", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "exchange must initialise")
		marginSub, spotSub := newEquivalentSubs()

		// The inverse (margin sub) lives in the manager-level store via a
		// different connection, but NOT on wrongConn's own subscription store.
		otherConn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, tracked.Websocket.AddSuccessfulSubscriptions(otherConn, marginSub), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, otherConn.subscriptions.Add(marginSub), "the other connection must hold the margin subscription")

		wrongConn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}

		remaining, trackedSubs, err := tracked.trackEquivalentSubscriptionsOnExistingConnection(t.Context(), wrongConn, subscription.List{spotSub})
		require.NoError(t, err, "trackEquivalentSubscriptionsOnExistingConnection must not error")
		require.Len(t, remaining, 1, "spot sub must NOT be tracked on a connection that doesn't own the inverse")
		require.Same(t, spotSub, remaining[0], "the spot subscription must remain")
		require.Empty(t, trackedSubs, "nothing must be tracked")
		require.Empty(t, wrongConn.subscriptions.List(), "wrongConn must not gain any subscriptions")
	})

	t.Run("leaves a subscription whose inverse on the connection is no longer tracked", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "exchange must initialise")
		marginSub, spotSub := newEquivalentSubs()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		// The manager has removed the margin subscription the connection still holds, as while it is unsubscribed
		require.NoError(t, conn.subscriptions.Add(marginSub), "the connection must hold the margin subscription")
		remaining, trackedSubs, err := tracked.trackEquivalentSubscriptionsOnExistingConnection(t.Context(), conn, subscription.List{spotSub})
		require.NoError(t, err, "trackEquivalentSubscriptionsOnExistingConnection must not error")
		assert.Equal(t, subscription.List{spotSub}, remaining, "a subscription whose inverse is being unsubscribed should remain to be subscribed")
		assert.Empty(t, trackedSubs, "a subscription whose inverse is being unsubscribed should not be tracked")
		assert.Empty(t, conn.Requests(), "the hook should send nothing")
	})

	t.Run("tracks a subscription whose argument the connection keeps for another tracked subscription", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "exchange must initialise")
		owner := &subscription.Subscription{Asset: asset.Spread, Channel: subscription.CandlesChannel, Pairs: currency.Pairs{currency.NewBTCUSDT()}, Interval: kline.OneMin, QualifiedChannel: `{"channel":"candle1m","instId":"BTC-USDT"}`}
		marginSub := &subscription.Subscription{Asset: asset.Margin, Channel: subscription.CandlesChannel, Pairs: currency.Pairs{currency.NewBTCUSDT()}, Interval: kline.OneMin, QualifiedChannel: owner.QualifiedChannel}
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, tracked.Websocket.AddSuccessfulSubscriptions(conn, owner), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.subscriptions.Add(owner), "the connection must hold the subscription")
		remaining, trackedSubs, err := tracked.trackEquivalentSubscriptionsOnExistingConnection(t.Context(), conn, subscription.List{marginSub})
		require.NoError(t, err, "trackEquivalentSubscriptionsOnExistingConnection must not error")
		assert.Empty(t, remaining, "a subscription whose argument another tracked subscription keeps should not remain")
		assert.Equal(t, subscription.List{marginSub}, trackedSubs, "a subscription whose argument another tracked subscription keeps should be tracked")
		assert.Empty(t, conn.Requests(), "the hook should send nothing")
	})

	t.Run("refreshes the order books of the subscriptions it tracks beside others remaining to be subscribed", func(t *testing.T) {
		t.Parallel()
		for name, trackedFirst := range map[string]bool{"tracked first": true, "remaining first": false} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				margin := &subscription.Subscription{Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, Channel: channelOrderBooksTBT, QualifiedChannel: orderBookArgument(channelOrderBooksTBT, mainPair)}
				spot := &subscription.Subscription{Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Channel: channelOrderBooksTBT, QualifiedChannel: margin.QualifiedChannel}
				other := &subscription.Subscription{Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, Channel: channelOrderBooks50TBT, QualifiedChannel: orderBookArgument(channelOrderBooks50TBT, mainPair)}
				subs := subscription.List{other, spot}
				if trackedFirst {
					subs = subscription.List{spot, other}
				}
				tracked := new(Exchange)
				require.NoError(t, testexch.Setup(tracked), "exchange must initialise")
				tracked.Name = t.Name()
				conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
				require.NoError(t, tracked.Websocket.AddSuccessfulSubscriptions(conn, margin), "AddSuccessfulSubscriptions must not error")
				require.NoError(t, conn.subscriptions.Add(margin), "the connection must hold the margin subscription")
				book := &orderbook.Book{Exchange: tracked.Name, Pair: mainPair, Asset: asset.Margin, LastUpdateID: 7, LastUpdated: time.Unix(7, 0), Bids: orderbook.Levels{{Price: 99, Amount: 2}}, Asks: orderbook.Levels{{Price: 100, Amount: 1}}}
				require.NoError(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), book), "LoadSnapshot must not error")
				relayed(tracked)
				remaining, trackedSubs, err := tracked.trackEquivalentSubscriptionsOnExistingConnection(t.Context(), conn, subs)
				require.NoError(t, err, "trackEquivalentSubscriptionsOnExistingConnection must not error")
				assert.Equal(t, subscription.List{other}, remaining, "the subscription whose argument the connection does not keep should remain")
				assert.Equal(t, subscription.List{spot}, trackedSubs, "the subscription whose argument the connection keeps should be tracked")
				assert.Equal(t, &orderbook.Book{LastUpdateID: 7, LastUpdated: time.Unix(7, 0), Bids: book.Bids, Asks: book.Asks}, bookTop(t, tracked, mainPair, asset.Spot, 1), "the tracked subscription's book should take the margin book")
				assert.Len(t, relayed(tracked), 1, "the copy should be relayed")
				assert.Empty(t, conn.Requests(), "the hook should send nothing")
			})
		}
	})

	t.Run("returns the error of a tracked subscription's book a full relay refuses", func(t *testing.T) {
		t.Parallel()
		ex := newFullRelayExchange(t)
		ex.Name = t.Name()
		margin := &subscription.Subscription{Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, Channel: channelOrderBooksTBT, QualifiedChannel: orderBookArgument(channelOrderBooksTBT, mainPair)}
		spot := &subscription.Subscription{Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Channel: channelOrderBooksTBT, QualifiedChannel: margin.QualifiedChannel}
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, margin), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.subscriptions.Add(margin), "the connection must hold the margin subscription")
		book := &orderbook.Book{Exchange: ex.Name, Pair: mainPair, Asset: asset.Margin, LastUpdateID: 7, LastUpdated: time.Unix(7, 0), Bids: orderbook.Levels{{Price: 99, Amount: 2}}, Asks: orderbook.Levels{{Price: 100, Amount: 1}}}
		require.ErrorContains(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), book), "channel buffer is full", "the margin book must load though its relay fails")
		remaining, trackedSubs, err := ex.trackEquivalentSubscriptionsOnExistingConnection(t.Context(), conn, subscription.List{spot})
		require.ErrorContains(t, err, "channel buffer is full", "the hook must return the relay failure of the book copied")
		assert.Empty(t, remaining, "no subscription should remain beside the error")
		assert.Empty(t, trackedSubs, "no subscription should be tracked beside the error")
	})

	t.Run("tracks a subscription whose argument the connection keeps spelt apart", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "exchange must initialise")
		marginSub, spotSub := newEquivalentSubs()
		marginSub.QualifiedChannel = `{ "instId": "BTC-USDT", "channel": "tickers" }`
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, tracked.Websocket.AddSuccessfulSubscriptions(conn, marginSub), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.subscriptions.Add(marginSub), "the connection must hold the margin subscription")
		remaining, trackedSubs, err := tracked.trackEquivalentSubscriptionsOnExistingConnection(t.Context(), conn, subscription.List{spotSub})
		require.NoError(t, err, "trackEquivalentSubscriptionsOnExistingConnection must not error")
		assert.Empty(t, remaining, "a subscription whose argument the connection keeps however spelt should not remain")
		assert.Equal(t, subscription.List{spotSub}, trackedSubs, "a subscription whose argument the connection keeps however spelt should be tracked")
	})

	t.Run("leaves a subscription whose argument OKX would refuse", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "exchange must initialise")
		marginSub, spotSub := newEquivalentSubs()
		marginSub.QualifiedChannel, spotSub.QualifiedChannel = `{"channel":"tickers"}`, `{"channel":"tickers"}`
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, tracked.Websocket.AddSuccessfulSubscriptions(conn, marginSub), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.subscriptions.Add(marginSub), "the connection must hold the margin subscription")
		remaining, trackedSubs, err := tracked.trackEquivalentSubscriptionsOnExistingConnection(t.Context(), conn, subscription.List{spotSub})
		require.NoError(t, err, "trackEquivalentSubscriptionsOnExistingConnection must not error")
		assert.Equal(t, subscription.List{spotSub}, remaining, "a subscription whose argument OKX would refuse should remain for the requests to refuse")
		assert.Empty(t, trackedSubs, "a subscription whose argument OKX would refuse should not be tracked")
	})

	t.Run("leaves a subscription whose inverse on the connection the manager tracks another for", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "exchange must initialise")
		marginSub, spotSub := newEquivalentSubs()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, conn.subscriptions.Add(marginSub), "the connection must hold the margin subscription")
		replacement := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		current := marginSub.Clone()
		require.NoError(t, tracked.Websocket.AddSuccessfulSubscriptions(replacement, current), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, replacement.subscriptions.Add(current), "the replacement connection must hold the current subscription")
		remaining, trackedSubs, err := tracked.trackEquivalentSubscriptionsOnExistingConnection(t.Context(), conn, subscription.List{spotSub})
		require.NoError(t, err, "trackEquivalentSubscriptionsOnExistingConnection must not error")
		assert.Equal(t, subscription.List{spotSub}, remaining, "a subscription whose inverse the manager tracks on another connection should remain")
		assert.Empty(t, trackedSubs, "a subscription should not be tracked on a connection holding an inverse the manager no longer tracks")
	})

	t.Run("leaves a subscription whose argument's subscription on the connection an operation before it unsubscribes", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "exchange must initialise")
		marginSub, spotSub := newEquivalentSubs()
		synctest.Test(t, func(t *testing.T) {
			conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
			require.NoError(t, tracked.Websocket.AddSuccessfulSubscriptions(conn, spotSub), "AddSuccessfulSubscriptions must not error")
			require.NoError(t, conn.subscriptions.Add(spotSub), "the connection must hold the spot subscription")
			end, err := tracked.subscriptionTurns.begin(t.Context(), conn)
			require.NoError(t, err, "begin must not error")
			type outcome struct {
				remaining, tracked subscription.List
				err                error
			}
			decided := make(chan outcome, 1)
			go func() {
				remaining, trackedSubs, err := tracked.trackEquivalentSubscriptionsOnExistingConnection(t.Context(), conn, subscription.List{marginSub})
				decided <- outcome{remaining, trackedSubs, err}
			}()
			synctest.Wait()
			require.Empty(t, decided, "the decision must await the operation before it on the connection")
			require.NoError(t, tracked.Websocket.RemoveSubscriptions(conn, spotSub), "RemoveSubscriptions must not error")
			end()
			got := <-decided
			require.NoError(t, got.err, "trackEquivalentSubscriptionsOnExistingConnection must not error")
			assert.Equal(t, subscription.List{marginSub}, got.remaining, "a subscription whose argument is going off the connection should be subscribed")
			assert.Empty(t, got.tracked, "a subscription whose argument is going off the connection should not be tracked")
		})
	})

	for _, tc := range []struct {
		name, channel string
		held          *subscription.Subscription
		others        subscription.List
	}{
		{
			name:    "a derivative's subscription",
			channel: channelTickers,
			held:    &subscription.Subscription{Asset: asset.PerpetualSwap, Channel: subscription.TickerChannel, Pairs: currency.Pairs{perpetualSwapPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT-SWAP"}`},
			others: subscription.List{
				{Asset: asset.PerpetualSwap, Channel: channelCandle + "1m", Pairs: currency.Pairs{perpetualSwapPair}, QualifiedChannel: `{"channel":"candle1m","instId":"BTC-USDT-SWAP"}`},
				{Asset: asset.Spot, Channel: channelCandle + "1m", Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"candle1m","instId":"BTC-USDT"}`},
			},
		},
		{
			name:    "an asset's subscription",
			channel: channelOrders,
			held:    &subscription.Subscription{Asset: asset.PerpetualSwap, Channel: subscription.MyOrdersChannel, QualifiedChannel: `{"channel":"orders","instType":"SWAP"}`},
			others: subscription.List{
				{Asset: asset.PerpetualSwap, Channel: channelPositions, QualifiedChannel: `{"channel":"positions","instType":"SWAP"}`},
				{Channel: channelAccount, QualifiedChannel: `{"channel":"account"}`},
			},
		},
	} {
		t.Run("tracks "+tc.name+" under another name for its channel beside one which can share its argument", func(t *testing.T) {
			t.Parallel()
			tracked := new(Exchange)
			require.NoError(t, testexch.Setup(tracked), "exchange must initialise")
			renamed := tc.held.Clone()
			renamed.Channel = tc.channel
			conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
			require.NoError(t, tracked.Websocket.AddSuccessfulSubscriptions(conn, tc.held), "AddSuccessfulSubscriptions must not error")
			require.NoError(t, conn.subscriptions.Add(tc.held), "the connection must hold the subscription")
			remaining, trackedSubs, err := tracked.trackEquivalentSubscriptionsOnExistingConnection(t.Context(), conn, append(subscription.List{renamed}, tc.others...))
			require.NoError(t, err, "trackEquivalentSubscriptionsOnExistingConnection must not error")
			assert.Equal(t, tc.others, remaining, "the subscriptions whose argument the connection does not keep should remain")
			assert.Equal(t, subscription.List{renamed}, trackedSubs, "the subscription whose argument the connection keeps under another name should be tracked")
			assert.Empty(t, conn.Requests(), "the hook should send nothing")
		})
	}

	t.Run("returns subscriptions which can share no argument with another asset or instrument without awaiting the connection's turn", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "exchange must initialise")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		end, err := tracked.subscriptionTurns.begin(t.Context(), conn)
		require.NoError(t, err, "begin must not error")
		defer end()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		subs := subscription.List{{Channel: channelTickers, Asset: asset.PerpetualSwap, Pairs: currency.Pairs{perpetualSwapPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT-SWAP"}`}}
		remaining, trackedSubs, err := tracked.trackEquivalentSubscriptionsOnExistingConnection(ctx, conn, subs)
		require.NoError(t, err, "trackEquivalentSubscriptionsOnExistingConnection must not error")
		assert.Equal(t, subs, remaining, "the subscriptions should remain to be subscribed")
		assert.Empty(t, trackedSubs, "nothing should be tracked")
	})

	t.Run("leaves a subscription whose argument's subscription on the connection OKX left unanswered on its unsubscription", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "exchange must initialise")
		marginSub, spotSub := newEquivalentSubs()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, tracked.Websocket.AddSuccessfulSubscriptions(conn, spotSub), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.subscriptions.Add(spotSub), "the connection must hold the spot subscription")
		recordUnanswered(t, &tracked.subscriptionRequests, conn, spotSub)
		remaining, trackedSubs, err := tracked.trackEquivalentSubscriptionsOnExistingConnection(t.Context(), conn, subscription.List{marginSub})
		require.NoError(t, err, "trackEquivalentSubscriptionsOnExistingConnection must not error")
		assert.Equal(t, subscription.List{marginSub}, remaining, "a subscription whose argument OKX may have ended should be subscribed")
		assert.Empty(t, trackedSubs, "a subscription whose argument OKX may have ended should not be tracked")
	})

	t.Run("returns the context's error while it awaits the operation before it on the connection", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "exchange must initialise")
		marginSub, spotSub := newEquivalentSubs()
		synctest.Test(t, func(t *testing.T) {
			conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
			require.NoError(t, tracked.Websocket.AddSuccessfulSubscriptions(conn, spotSub), "AddSuccessfulSubscriptions must not error")
			require.NoError(t, conn.subscriptions.Add(spotSub), "the connection must hold the spot subscription")
			end, err := tracked.subscriptionTurns.begin(t.Context(), conn)
			require.NoError(t, err, "begin must not error")
			defer end()
			ctx, cancel := context.WithCancel(t.Context())
			type outcome struct {
				remaining, tracked subscription.List
				err                error
			}
			decided := make(chan outcome, 1)
			go func() {
				remaining, trackedSubs, err := tracked.trackEquivalentSubscriptionsOnExistingConnection(ctx, conn, subscription.List{marginSub})
				decided <- outcome{remaining, trackedSubs, err}
			}()
			synctest.Wait()
			cancel()
			got := <-decided
			require.ErrorIs(t, got.err, context.Canceled, "trackEquivalentSubscriptionsOnExistingConnection must return the context's error")
			assert.Nil(t, got.remaining, "nothing should remain to be subscribed")
			assert.Nil(t, got.tracked, "nothing should be tracked")
		})
	})

	t.Run("refreshes the order book of a subscription whose own asset's subscription keeps its argument unless its own book is as current as the inverse's", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name                       string
			spotSequence, spotUpdated  int64
			spotChannel, marginChannel string
			spotLater                  bool
			spotUnrelayed              bool
			chain                      map[int64]int64
			expCopied                  bool
		}{
			{name: "an own book of a later push time", spotUpdated: 13},
			{name: "an own book of an earlier push time", spotUpdated: 11, expCopied: true},
			{name: "an own book of the same push time applied later, which the updates applied at that time lead from to the inverse's", spotUpdated: 12, spotLater: true, chain: map[int64]int64{10: 11, 11: 12}, expCopied: true},
			{name: "an own book of the same push time applied earlier, which the updates applied at that time do not order", spotUpdated: 12, chain: map[int64]int64{12: 13}, expCopied: true},
			{name: "an own book of the same push time applied later, which the updates applied at that time do not order", spotUpdated: 12, spotLater: true, chain: map[int64]int64{12: 13}},
			{name: "an own book of an earlier push time loaded from the channel the books are pushed on, beside an inverse loaded from another", spotUpdated: 11, marginChannel: channelOrderBooks5, expCopied: true},
			{name: "an own book of a later push time loaded from another channel than the inverse's, which the books are pushed on", spotUpdated: 13, spotChannel: channelOrderBooks5},
			{name: "an own book of a later push time whose latest state failed to relay", spotUpdated: 13, spotUnrelayed: true},
			{name: "an own book at the inverse's state loaded from the channel the books are pushed on, unlike the inverse's, whose latest state failed to relay", spotSequence: 12, spotUpdated: 12, marginChannel: channelOrderBooks5, spotUnrelayed: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				tracked := new(Exchange)
				require.NoError(t, testexch.Setup(tracked), "exchange must initialise")
				tracked.Name = t.Name()
				pair := currency.NewBTCUSDT()
				spotSub := &subscription.Subscription{Asset: asset.Spot, Pairs: []currency.Pair{pair}, Channel: channelOrderBooks, QualifiedChannel: `{"channel":"books","instId":"BTC-USDT"}`}
				alias := &subscription.Subscription{Asset: asset.Spot, Pairs: []currency.Pair{pair}, Channel: subscription.OrderbookChannel, QualifiedChannel: spotSub.QualifiedChannel}
				conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
				require.NoError(t, tracked.Websocket.AddSuccessfulSubscriptions(conn, spotSub), "AddSuccessfulSubscriptions must not error")
				require.NoError(t, conn.subscriptions.Add(spotSub), "the connection must hold the spot subscription")
				spotSequence := cmp.Or(tc.spotSequence, 10)
				for a, top := range map[asset.Item]struct {
					sequence, updated int64
					bid               float64
				}{asset.Spot: {spotSequence, tc.spotUpdated, 99}, asset.Margin: {12, 12, 98}} {
					require.NoError(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
						Exchange:          tracked.Name,
						Pair:              pair,
						Asset:             a,
						LastUpdateID:      top.sequence,
						LastUpdated:       time.Unix(top.updated, 0),
						Bids:              orderbook.Levels{{Price: top.bid, Amount: 2}},
						Asks:              orderbook.Levels{{Price: 100, Amount: 1}},
						ValidateOrderbook: tracked.ValidateOrderbook,
					}), "LoadSnapshot must not error")
				}
				spotChannel, marginChannel := cmp.Or(tc.spotChannel, channelOrderBooks), cmp.Or(tc.marginChannel, channelOrderBooks)
				var unrelayed []asset.Item
				if tc.spotUnrelayed {
					unrelayed = []asset.Item{asset.Spot}
				}
				tracked.orderBookStates.load("BTC-USDT", channelOrderBooks, spotSub.QualifiedChannel)
				if !tc.spotLater {
					tracked.orderBookStates.loadBooks("BTC-USDT", spotChannel, time.Time{}, []asset.Item{asset.Spot}, unrelayed)
				}
				tracked.orderBookStates.loadBooks("BTC-USDT", marginChannel, time.Time{}, []asset.Item{asset.Margin}, nil)
				for previous, sequence := range tc.chain {
					tracked.orderBookStates.applyUpdate("BTC-USDT", &orderBookPush{updated: time.Unix(12, 0), previousSequenceID: previous, sequenceID: sequence}, []asset.Item{asset.Margin}, nil)
				}
				if tc.spotLater {
					tracked.orderBookStates.loadBooks("BTC-USDT", spotChannel, time.Time{}, []asset.Item{asset.Spot}, unrelayed)
				}
				before := maps.Clone(tracked.orderBookStates.records["BTC-USDT"])
				relayed(tracked)
				remaining, trackedSubs, err := tracked.trackEquivalentSubscriptionsOnExistingConnection(t.Context(), conn, subscription.List{alias})
				require.NoError(t, err, "trackEquivalentSubscriptionsOnExistingConnection must not error")
				require.Empty(t, remaining, "the alias must be tracked")
				require.Equal(t, subscription.List{alias}, trackedSubs, "the alias must be tracked")
				spotBook, err := tracked.Websocket.Orderbook.GetOrderbook(pair, asset.Spot)
				require.NoError(t, err, "GetOrderbook must not error")
				expSequence, expRecord, expRelayed := spotSequence, before[asset.Spot], 0
				if tc.spotUnrelayed {
					expRelayed = 1
				}
				if tc.expCopied {
					expSequence, expRecord, expRelayed = 12, before[asset.Margin], 1
				}
				expRecord.unrelayed = false
				assert.Equal(t, expSequence, spotBook.LastUpdateID, "the spot book should take the margin book's unless its own is as current")
				assert.Len(t, relayed(tracked), expRelayed, "the spot book should be relayed when it takes the margin book's or its own failed to relay")
				assert.Equal(t, expRecord, tracked.orderBookStates.records["BTC-USDT"][asset.Spot], "the spot book should be recorded as loaded from the channel and push of the book it holds, and relayed")
			})
		}
	})

	t.Run("RefreshesOrderbookSnapshotWhenTrackingEquivalentReenable", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "exchange must initialise")
		tracked.Name = t.Name()

		pair := currency.NewBTCUSDT()
		spotSub := &subscription.Subscription{
			Asset:            asset.Spot,
			Pairs:            []currency.Pair{pair},
			Channel:          subscription.OrderbookChannel,
			QualifiedChannel: `{"channel":"books","instId":"BTC-USDT"}`,
		}
		marginSub := &subscription.Subscription{
			Asset:            asset.Margin,
			Pairs:            []currency.Pair{pair},
			Channel:          subscription.OrderbookChannel,
			QualifiedChannel: spotSub.QualifiedChannel,
		}

		existingConn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, tracked.Websocket.AddSuccessfulSubscriptions(existingConn, spotSub), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, existingConn.subscriptions.Add(spotSub), "the connection must hold the spot subscription")

		spotSnapshot := &orderbook.Book{
			Exchange:          tracked.Name,
			Pair:              pair,
			Asset:             asset.Spot,
			LastUpdateID:      123,
			LastUpdated:       time.Unix(123, 0),
			Bids:              orderbook.Levels{{Price: 99, Amount: 2}},
			Asks:              orderbook.Levels{{Price: 100, Amount: 1}},
			ValidateOrderbook: tracked.ValidateOrderbook,
		}
		require.NoError(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), spotSnapshot), "LoadSnapshot must not error")
		require.NoError(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
			Exchange:          tracked.Name,
			Pair:              pair,
			Asset:             asset.Margin,
			LastUpdateID:      7,
			LastUpdated:       time.Unix(7, 0),
			Bids:              orderbook.Levels{{Price: 1, Amount: 1}},
			Asks:              orderbook.Levels{{Price: 2, Amount: 1}},
			ValidateOrderbook: tracked.ValidateOrderbook,
		}), "LoadSnapshot must not error")
		tracked.orderBookStates.loadBooks("BTC-USDT", channelOrderBooks, time.Time{}, []asset.Item{asset.Margin}, nil)
		tracked.orderBookStates.loadBooks("BTC-USDT", channelOrderBooks, time.Time{}, []asset.Item{asset.Spot}, nil)

		remaining, trackedSubs, err := tracked.trackEquivalentSubscriptionsOnExistingConnection(t.Context(), existingConn, subscription.List{marginSub})
		require.NoError(t, err, "trackEquivalentSubscriptionsOnExistingConnection must not error")
		require.Empty(t, remaining, "the margin subscription must be tracked")
		require.Len(t, trackedSubs, 1, "the margin subscription must be tracked")
		require.Same(t, marginSub, trackedSubs[0], "the margin subscription itself must be tracked")
		require.Empty(t, existingConn.Requests(), "equivalent re-enable remains a logical track, not a new outbound subscribe")

		marginBook, err := tracked.Websocket.Orderbook.GetOrderbook(pair, asset.Margin)
		require.NoError(t, err, "GetOrderbook must not error")
		require.Equal(t, spotSnapshot.LastUpdateID, marginBook.LastUpdateID, "the margin book must take the spot book's sequence")
		require.Equal(t, spotSnapshot.LastUpdated, marginBook.LastUpdated, "the margin book must take the spot book's time")
		require.Equal(t, spotSnapshot.Bids, marginBook.Bids, "the margin book must take the spot book's bids")
		require.Equal(t, spotSnapshot.Asks, marginBook.Asks, "the margin book must take the spot book's asks")
	})
}

func TestWebsocketHandlePush(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		fixture string
		exp     []any
	}{
		{
			fixture: "account",
			exp: []any{
				&WebsocketAccountPush{
					Argument: SubscriptionArgument{
						Channel: "account",
						UserID:  "44*********584",
					},
					EventType:   "snapshot",
					CurrentPage: 1,
					LastPage:    true,
					Data: []WebsocketAccount{
						{
							UpdateTime:                   types.Time(time.UnixMilli(1705564223311)),
							TotalEquity:                  55868.06403501676,
							IsolatedMarginEquity:         120.5,
							AdjustedEquity:               55444.12216906034,
							AvailableEquity:              55444.12216906034,
							OrderFrozen:                  10.5,
							InitialMarginRequirement:     36.2,
							MaintenanceMarginRequirement: 18.1,
							BorrowFrozen:                 5.5,
							MarginRatio:                  57.36,
							NotionalUSD:                  1500,
							NotionalUSDForBorrow:         200,
							NotionalUSDForSwap:           600,
							NotionalUSDForFutures:        300,
							NotionalUSDForOption:         400,
							UnrealisedProfitAndLoss:      -7.4758,
							Delta:                        1250,
							DeltaLeverage:                0.0224,
							DeltaNeutralStatus:           "1",
							Details: []WebsocketAccountDetail{
								{
									Currency:                           currency.USDT,
									Equity:                             4892.951170691435,
									CashBalance:                        4750.426970691436,
									UpdateTime:                         types.Time(time.UnixMilli(1705564213903)),
									IsolatedMarginEquity:               100,
									AvailableEquity:                    4734.371190691435,
									DiscountEquity:                     4889.379316336831,
									FixedBalance:                       12,
									AvailableBalance:                   4734.371190691436,
									FrozenBalance:                      158.57998,
									OrderFrozen:                        20,
									Liabilities:                        4.6,
									UnrealisedProfitAndLoss:            -7.475800000000003,
									UnrealisedProfitAndLossLiabilities: 0.7,
									CrossLiabilities:                   3.5,
									IsolatedLiabilities:                1.1,
									RewardBalance:                      5,
									MarginRatio:                        32.5,
									InitialMarginRequirement:           2.5,
									MaintenanceMarginRequirement:       1.25,
									Interest:                           0.05,
									ForcedRepaymentIndicator:           1,
									ForcedRepaymentType:                "1",
									MaximumLoan:                        5000,
									EquityUSD:                          4889.379316336831,
									BorrowFrozen:                       1.2,
									NotionalLeverage:                   0.8,
									CoinUSDPrice:                       0.99927,
									StrategyEquity:                     150,
									IsolatedUnrealisedProfitAndLoss:    -0.6,
									SpotInUseAmount:                    0.4,
									ClientSpotInUseAmount:              0.3,
									MaximumSpotInUseAmount:             0.6,
									SpotIsolatedBalance:                2,
									SmartSyncEquity:                    25,
									SpotCopyTradingEquity:              30,
									SpotBalance:                        4750.42,
									OpenAveragePrice:                   0.9991,
									AccumulatedAveragePrice:            0.9989,
									SpotUnrealisedProfitAndLoss:        -1.2,
									SpotUnrealisedProfitAndLossRatio:   -0.0003,
									TotalProfitAndLoss:                 -2.4,
									TotalProfitAndLossRatio:            -0.0005,
									CollateralRestriction:              "1",
									CollateralBorrowAutoConversion:     "2",
									CollateralRestrict:                 true,
									CollateralEnabled:                  true,
									AutoLendStatus:                     "active",
									AutoLendMatchedAmount:              100,
								},
							},
						},
					},
				},
				&WebsocketAccountPush{
					Argument: SubscriptionArgument{
						Channel: "account",
						UserID:  "44*********584",
					},
					EventType: "event_update",
					Data: []WebsocketAccount{
						{
							UpdateTime:                   types.Time(time.UnixMilli(1705564223311)),
							TotalEquity:                  55868.06403501676,
							IsolatedMarginEquity:         120.5,
							AdjustedEquity:               55444.12216906034,
							AvailableEquity:              55444.12216906034,
							OrderFrozen:                  10.5,
							InitialMarginRequirement:     36.2,
							MaintenanceMarginRequirement: 18.1,
							BorrowFrozen:                 5.5,
							MarginRatio:                  57.36,
							NotionalUSD:                  1500,
							NotionalUSDForBorrow:         200,
							NotionalUSDForSwap:           600,
							NotionalUSDForFutures:        300,
							NotionalUSDForOption:         400,
							UnrealisedProfitAndLoss:      -7.4758,
							Delta:                        1250,
							DeltaLeverage:                0.0224,
							DeltaNeutralStatus:           "1",
							Details: []WebsocketAccountDetail{
								{
									Currency:                           currency.USDT,
									Equity:                             4892.951170691435,
									CashBalance:                        4750.426970691436,
									UpdateTime:                         types.Time(time.UnixMilli(1705564213903)),
									IsolatedMarginEquity:               100,
									AvailableEquity:                    4734.371190691435,
									DiscountEquity:                     4889.379316336831,
									FixedBalance:                       12,
									AvailableBalance:                   4734.371190691436,
									FrozenBalance:                      158.57998,
									OrderFrozen:                        20,
									Liabilities:                        4.6,
									UnrealisedProfitAndLoss:            -7.475800000000003,
									UnrealisedProfitAndLossLiabilities: 0.7,
									CrossLiabilities:                   3.5,
									IsolatedLiabilities:                1.1,
									RewardBalance:                      5,
									MarginRatio:                        32.5,
									InitialMarginRequirement:           2.5,
									MaintenanceMarginRequirement:       1.25,
									Interest:                           0.05,
									ForcedRepaymentIndicator:           1,
									ForcedRepaymentType:                "1",
									MaximumLoan:                        5000,
									EquityUSD:                          4889.379316336831,
									BorrowFrozen:                       1.2,
									NotionalLeverage:                   0.8,
									CoinUSDPrice:                       0.99927,
									StrategyEquity:                     150,
									IsolatedUnrealisedProfitAndLoss:    -0.6,
									SpotInUseAmount:                    0.4,
									ClientSpotInUseAmount:              0.3,
									MaximumSpotInUseAmount:             0.6,
									SpotIsolatedBalance:                2,
									SmartSyncEquity:                    25,
									SpotCopyTradingEquity:              30,
									SpotBalance:                        4750.42,
									OpenAveragePrice:                   0.9991,
									AccumulatedAveragePrice:            0.9989,
									SpotUnrealisedProfitAndLoss:        -1.2,
									SpotUnrealisedProfitAndLossRatio:   -0.0003,
									TotalProfitAndLoss:                 -2.4,
									TotalProfitAndLossRatio:            -0.0005,
									CollateralRestriction:              "1",
									CollateralBorrowAutoConversion:     "2",
									CollateralRestrict:                 true,
									CollateralEnabled:                  true,
									AutoLendStatus:                     "active",
									AutoLendMatchedAmount:              100,
								},
							},
						},
					},
				},
			},
		},
		{
			fixture: "positions",
			exp: []any{
				&WebsocketPositionsPush{
					Argument: SubscriptionArgument{
						Channel:        "positions",
						InstrumentType: "ANY",
						UserID:         "77982378738415879",
					},
					EventType:   "snapshot",
					CurrentPage: 1,
					LastPage:    true,
					Data: []WebsocketPosition{
						{
							InstrumentType:                        "FUTURES",
							MarginMode:                            "isolated",
							PositionID:                            "307173036051017730",
							PositionSide:                          "long",
							Position:                              1,
							HedgedPosition:                        0.5,
							BaseBalance:                           0.15,
							QuoteBalance:                          9000,
							BaseBorrowed:                          0.1,
							BaseInterest:                          0.0001,
							QuoteBorrowed:                         6150,
							QuoteInterest:                         0.6,
							PositionCurrency:                      currency.BTC,
							AvailablePosition:                     1,
							AveragePrice:                          2566.31,
							UnrealisedProfitAndLoss:               -0.0000009932766034,
							UnrealisedProfitAndLossRatio:          -0.0025490556801078,
							UnrealisedProfitAndLossLastPrice:      -0.0000009932766034,
							UnrealisedProfitAndLossRatioLastPrice: -0.0025490556801078,
							InstrumentID:                          currency.NewPairWithDelimiter("BTC", "USD-261127", "-"),
							Leverage:                              10,
							LiquidationPrice:                      2352.8496681818233,
							MarkPrice:                             2353.849,
							InitialMarginRequirement:              0.0002,
							Margin:                                0.0003896645377994,
							MarginRatio:                           11.731726509588816,
							MaintenanceMarginRequirement:          0.0000311811092368,
							Liabilities:                           0.01,
							LiabilitiesCurrency:                   currency.USDT,
							Interest:                              0.00001,
							TradeID:                               "109844",
							NotionalUSD:                           2276.2546609009605,
							OptionValue:                           0.0012,
							PendingCloseOrderLiabilityValue:       0.1,
							AutoDeleveragingIndicator:             "1",
							BusinessReferenceID:                   "1234567890",
							BusinessReferenceType:                 "coupon",
							Currency:                              currency.BTC,
							LastPrice:                             2566.22,
							IndexPrice:                            2566.13,
							USDPrice:                              61500.2,
							BreakEvenPrice:                        2353.949,
							DeltaBlackScholes:                     0.52,
							DeltaPriceAdjusted:                    0.0081,
							GammaBlackScholes:                     0.0001,
							GammaPriceAdjusted:                    0.0002,
							ThetaBlackScholes:                     -12.5,
							ThetaPriceAdjusted:                    -0.0003,
							VegaBlackScholes:                      35.1,
							VegaPriceAdjusted:                     0.0006,
							SpotInUseAmount:                       0.2,
							SpotInUseCurrency:                     currency.BTC,
							ClientSpotInUseAmount:                 0.1,
							MaximumSpotInUseAmount:                0.3,
							RealisedProfitAndLoss:                 0.001,
							ProfitAndLoss:                         0.0011,
							Fee:                                   -0.0001,
							FundingFee:                            -0.00002,
							LiquidationPenalty:                    -0.00003,
							CloseOrderAlgo: []WebsocketPositionCloseOrderAlgo{
								{
									AlgoID:                     "123",
									StopLossTriggerPrice:       123,
									StopLossTriggerPriceType:   "mark",
									TakeProfitTriggerPrice:     123,
									TakeProfitTriggerPriceType: "mark",
									CloseFraction:              0.6,
								},
								{
									AlgoID:                     "123",
									StopLossTriggerPrice:       123,
									StopLossTriggerPriceType:   "mark",
									TakeProfitTriggerPrice:     123,
									TakeProfitTriggerPriceType: "mark",
									CloseFraction:              0.4,
								},
							},
							CreationTime:              types.Time(time.UnixMilli(1619507758793)),
							UpdateTime:                types.Time(time.UnixMilli(1619507761462)),
							PushTime:                  types.Time(time.UnixMilli(1619507761462)),
							NonSettlementAveragePrice: 61400.5,
							SettledProfitAndLoss:      0.0004,
						},
					},
				},
			},
		},
		{
			fixture: "liquidation-warning",
			exp: []any{
				&WebsocketPositionRiskWarningPush{
					Argument: SubscriptionArgument{
						Channel:        "liquidation-warning",
						InstrumentType: "FUTURES",
						UserID:         "77982378738415879",
					},
					Data: []WebsocketPositionRiskWarning{
						{
							InstrumentType:   "FUTURES",
							MarginMode:       "isolated",
							PositionID:       "307173036051017730",
							PositionSide:     "long",
							Position:         1,
							PositionCurrency: currency.BTC,
							InstrumentID:     currency.NewPairWithDelimiter("BTC", "USD-261127", "-"),
							Leverage:         10,
							MarkPrice:        2353.849,
							MarginRatio:      11.731726509588816,
							Currency:         currency.BTC,
							CreationTime:     types.Time(time.UnixMilli(1619507758793)),
							UpdateTime:       types.Time(time.UnixMilli(1619507761462)),
							PushTime:         types.Time(time.UnixMilli(1619507761462)),
						},
					},
				},
			},
		},
		{
			fixture: "account-greeks",
			exp: []any{
				&WebsocketAccountGreeksPush{
					Argument: SubscriptionArgument{
						Channel: "account-greeks",
						UserID:  "614488474791936",
					},
					Data: []WebsocketAccountGreeks{
						{
							DeltaBlackScholes:  1.1246665403011684,
							DeltaPriceAdjusted: -0.0074021163991037,
							GammaPriceAdjusted: 0.0148042327982075,
							ThetaBlackScholes:  2.1342098201092528,
							ThetaPriceAdjusted: -0.0000000200876441,
							Currency:           currency.BTC,
							Timestamp:          types.Time(time.UnixMilli(1729179001692)),
						},
						{
							DeltaBlackScholes:  0.381067016169857,
							DeltaPriceAdjusted: -0.0688347042402955,
							GammaBlackScholes:  -0.0000000000230396,
							GammaPriceAdjusted: 0.137669348344032,
							ThetaBlackScholes:  0.3314776517141782,
							ThetaPriceAdjusted: 0.0000000001316008,
							VegaBlackScholes:   -0.0000000045069794,
							VegaPriceAdjusted:  -0.0000000000017267,
							Currency:           currency.ETH,
							Timestamp:          types.Time(time.UnixMilli(1729179001692)),
						},
					},
				},
				&WebsocketAccountGreeksPush{
					Argument: SubscriptionArgument{
						Channel:  "account-greeks",
						Currency: currency.BTC,
						UserID:   "614488474791936",
					},
					Data: []WebsocketAccountGreeks{
						{
							DeltaBlackScholes:  1.124666540194431,
							DeltaPriceAdjusted: -0.0074076183688949,
							GammaPriceAdjusted: 0.0148152367377899,
							ThetaBlackScholes:  2.0356991946421226,
							ThetaPriceAdjusted: -0.0000000200174309,
							Currency:           currency.BTC,
							Timestamp:          types.Time(time.UnixMilli(1729179082006)),
						},
					},
				},
			},
		},
		{
			fixture: "orders-algo",
			exp: []any{
				&WebsocketAlgoOrdersPush{
					Argument: SubscriptionArgument{
						Channel:        "orders-algo",
						InstrumentType: "SPOT",
						InstrumentID:   currency.NewPairWithDelimiter("BTC", "USDC", "-"),
						UserID:         "77982378738415879",
					},
					Data: []WebsocketAlgoOrder{
						{
							InstrumentType: "SPOT",
							InstrumentID:   currency.NewPairWithDelimiter("BTC", "USDC", "-"),
							Currency:       currency.USDC,
							OrderID:        "581878926302093313",
							OrderIDList: []string{
								"581878926302093313",
							},
							SubAlgoIDList: []string{
								"581878926302093314",
							},
							AlgoID:                 "581878926302093312",
							ClientOrderID:          "b16",
							Size:                   11,
							OrderType:              "conditional",
							Side:                   order.Buy,
							PositionSide:           "net",
							TradeMode:              "cross",
							SizeType:               "quote_ccy",
							Leverage:               3,
							State:                  "live",
							TakeProfitTriggerPrice: 1,
							TakeProfitTriggerType:  "last",
							TakeProfitOrderPrice:   -1,
							StopLossTriggerPrice:   25000,
							StopLossTriggerType:    "last",
							StopLossOrderPrice:     -1,
							TriggerPrice:           26100,
							TriggerPriceType:       "mark",
							OrderPrice:             26170,
							AdvanceOrderType:       "chase",
							ChaseParameters: []WebsocketAlgoChaseParameters{
								{
									ChaseType:         "distance",
									ChaseValue:        0.1,
									MaximumChaseType:  "ratio",
									MaximumChaseValue: 0.05,
								},
							},
							LastPrice:               26174.8,
							ActualSize:              11,
							ActualPrice:             26174.9,
							NotionalUSD:             11,
							Tag:                     "gct",
							ActualSide:              "tp",
							TriggerTime:             types.Time(time.UnixMilli(1708679675240)),
							ReduceOnly:              "true",
							CloseFraction:           1,
							QuickMarginType:         "manual",
							FailCode:                "51008",
							AlgoClientOrderID:       "algo-client-2",
							RequestID:               "r2",
							AmendResult:             "0",
							AmendPriceOnTriggerType: "0",
							AttachedAlgoOrders: []WebsocketAlgoAttachedOrder{
								{
									AttachAlgoClientOrderID: "attach-2",
									TakeProfitTriggerPrice:  27000,
									TakeProfitTriggerRatio:  0.3,
									TakeProfitTriggerType:   "last",
									TakeProfitOrderPrice:    -1,
									StopLossTriggerPrice:    25000,
									StopLossTriggerRatio:    0.1,
									StopLossTriggerType:     "index",
									StopLossOrderPrice:      -1,
									CallbackRatio:           0.05,
									CallbackSpread:          10,
									ActivationPrice:         26500,
								},
							},
							LinkedOrder: WebsocketAlgoLinkedOrder{
								OrderID: "98192973880283",
							},
							CreationTime:       types.Time(time.UnixMilli(1685002746818)),
							UpdateTime:         types.Time(time.UnixMilli(1708679675245)),
							IsTradeBorrowMode:  "true",
							ChaseType:          "distance",
							ChaseValue:         0.1,
							MaximumChaseType:   "ratio",
							MaximumChaseValue:  0.05,
							TradeQuoteCurrency: currency.USDT,
						},
					},
				},
			},
		},
		{
			fixture: "algo-advance",
			exp: []any{
				&WebsocketAdvanceAlgoOrdersPush{
					Argument: SubscriptionArgument{
						Channel:        "algo-advance",
						InstrumentType: "SPOT",
						InstrumentID:   mainPair,
						UserID:         "77982378738415879",
					},
					Data: []WebsocketAdvanceAlgoOrder{
						{
							InstrumentType:         "SPOT",
							InstrumentID:           mainPair,
							Currency:               currency.USDT,
							OrderID:                "355056228680335361",
							AlgoID:                 "355056228680335360",
							ClientOrderID:          "b17",
							Size:                   0.1,
							OrderType:              "iceberg",
							Side:                   order.Buy,
							PositionSide:           "net",
							TradeMode:              "cash",
							SizeType:               "base_ccy",
							Leverage:               2,
							State:                  "pause",
							TakeProfitTriggerPrice: 63000,
							TakeProfitOrderPrice:   -1,
							StopLossTriggerPrice:   59000,
							StopLossOrderPrice:     -1,
							TriggerPrice:           60500,
							OrderPrice:             61000,
							ActualSize:             0.05,
							ActualPrice:            61000.1,
							NotionalUSD:            6100,
							Tag:                    "adadadadad",
							ActualSide:             "buy",
							TriggerTime:            types.Time(time.UnixMilli(1630924295200)),
							CreationTime:           types.Time(time.UnixMilli(1630924001545)),
							PriceVariation:         0.01,
							PriceSpread:            1,
							SizeLimit:              0.1,
							PriceLimit:             10,
							TimeInterval:           types.DurationSeconds(time.Minute),
							Count:                  1,
							CallbackRatio:          0.05,
							CallbackSpread:         10,
							ActivationPrice:        61500,
							MoveTriggerPrice:       60900,
							FailCode:               "51008",
							AlgoClientOrderID:      "algo-client-3",
							ReduceOnly:             "true",
							PushTime:               types.Time(time.UnixMilli(1630924295204)),
							IsTradeBorrowMode:      true,
							TradeQuoteCurrency:     currency.USDT,
						},
					},
				},
			},
		},
		{
			fixture: "grid-orders-spot",
			exp: []any{
				&WebsocketSpotGridAlgoOrdersPush{
					Argument: SubscriptionArgument{
						Channel:        "grid-orders-spot",
						InstrumentType: "ANY",
						UserID:         "44705892343619584",
					},
					Data: []WebsocketSpotGridAlgoOrder{
						{
							AlgoID:            "568028283477164032",
							AlgoClientOrderID: "grid-client-1",
							InstrumentType:    "SPOT",
							InstrumentID:      mainPair,
							CreationTime:      types.Time(time.UnixMilli(1681700496249)),
							UpdateTime:        types.Time(time.UnixMilli(1682406665527)),
							AlgoOrderType:     "grid",
							State:             "running",
							RebateTransfers: []WebsocketGridRebateTransfer{
								{
									Rebate:         0.0001,
									RebateCurrency: currency.BTC,
								},
								{
									RebateCurrency: currency.USDT,
								},
							},
							TriggerParameters: []GridTriggerParameters{
								{
									TriggerAction:    "start",
									TriggerStrategy:  "rsi",
									Delay:            types.DurationSeconds(5 * time.Second),
									TriggerTime:      types.Time(time.UnixMilli(1681700496250)),
									TriggerType:      "auto",
									Timeframe:        "15m",
									Threshold:        30,
									TriggerCondition: "cross_up",
									TimePeriod:       14,
								},
								{
									TriggerAction:   "stop",
									TriggerStrategy: "price",
									TriggerType:     "manual",
									TriggerPrice:    5500,
									StopType:        "1",
								},
							},
							MaximumPrice:           5000,
							MinimumPrice:           400,
							GridNumber:             10,
							RunType:                "1",
							TakeProfitTriggerPrice: 6000,
							StopLossTriggerPrice:   300,
							TradeNumber:            4,
							ArbitrageNumber:        2,
							SingleAmount:           0.00101214,
							PerMinimumProfitRate:   0.09912004405286344,
							PerMaximumProfitRate:   1.14570215,
							RunPrice:               30031.7,
							TotalProfitAndLoss:     0.5,
							ProfitAndLossRatio:     0.02,
							Investment:             25,
							GridProfit:             0.2,
							FloatProfit:            0.3,
							TotalAnnualisedRate:    0.15,
							AnnualisedRate:         0.12,
							CancelType:             "0",
							StopType:               "2",
							QuoteSize:              25,
							BaseSize:               0.001,
							CurrentQuoteSize:       25,
							CurrentBaseSize:        0.0005,
							Profit:                 0.5,
							StopResult:             "1",
							ActiveOrderNumber:      10,
							Tag:                    "gct",
							ProfitSharingRatio:     0.1,
							CopyType:               "0",
							PushTime:               types.Time(time.UnixMilli(1682416738467)),
							TradeQuoteCurrency:     currency.USDT,
						},
					},
				},
			},
		},
		{
			fixture: "grid-orders-contract",
			exp: []any{
				&WebsocketContractGridAlgoOrdersPush{
					Argument: SubscriptionArgument{
						Channel:        "grid-orders-contract",
						InstrumentType: "ANY",
						UserID:         "4470****9584",
					},
					Data: []WebsocketContractGridAlgoOrder{
						{
							AlgoID:            "571039869070475264",
							AlgoClientOrderID: "grid-client-2",
							InstrumentType:    "SWAP",
							InstrumentID:      perpetualSwapPair,
							CreationTime:      types.Time(time.UnixMilli(1682418514204)),
							UpdateTime:        types.Time(time.UnixMilli(1682492552257)),
							AlgoOrderType:     "contract_grid",
							State:             "running",
							RebateTransfers: []WebsocketGridRebateTransfer{
								{
									Rebate:         0.0002,
									RebateCurrency: currency.USDT,
								},
							},
							TriggerParameters: []GridTriggerParameters{
								{
									TriggerAction:   "start",
									TriggerStrategy: "price",
									TriggerTime:     types.Time(time.UnixMilli(1682418561497)),
									TriggerType:     "manual",
									TriggerPrice:    1,
								},
								{
									TriggerAction:   "stop",
									TriggerStrategy: "instant",
									TriggerType:     "manual",
									StopType:        "1",
								},
							},
							MaximumPrice:           36437.3,
							MinimumPrice:           26931.9,
							GridNumber:             10,
							RunType:                "1",
							TakeProfitTriggerPrice: 40000,
							StopLossTriggerPrice:   20000,
							TradeNumber:            9,
							ArbitrageNumber:        3,
							SingleAmount:           1,
							PerMinimumProfitRate:   0.1263869357706788,
							PerMaximumProfitRate:   0.1687494513302446,
							RunPrice:               27306.9,
							TotalProfitAndLoss:     8.794565238708968,
							ProfitAndLossRatio:     0.0879456523870897,
							Investment:             100,
							GridProfit:             1.2,
							FloatProfit:            8.794565238708968,
							TotalAnnualisedRate:    38.52019574554529,
							AnnualisedRate:         0.2,
							CancelType:             "1",
							StopType:               "0",
							Direction:              "long",
							BasePosition:           true,
							Size:                   100,
							Leverage:               5,
							ActualLeverage:         2.348149463527665,
							LiquidationPrice:       16370.482143120824,
							OrderFrozen:            5.38638,
							AvailableEquity:        52.301539288708966,
							Equity:                 108.79456523870897,
							ActiveOrderNumber:      10,
							Tag:                    "gct",
							ProfitSharingRatio:     0.1,
							CopyType:               "1",
							TakeProfitRatio:        0.1,
							StopLossRatio:          0.05,
							Fee:                    -0.12,
							FundingFee:             -0.03,
							PushTime:               types.Time(time.UnixMilli(1682492574068)),
						},
					},
				},
			},
		},
		{
			fixture: "grid-positions",
			exp: []any{
				&WebsocketGridPositionsPush{
					Argument: SubscriptionArgument{
						Channel: "grid-positions",
						AlgoID:  "449327675342323712",
						UserID:  "4470****9584",
					},
					Data: []WebsocketGridPosition{
						{
							AlgoID:                       "449327675342323712",
							AlgoClientOrderID:            "grid-client-2",
							InstrumentType:               "SWAP",
							InstrumentID:                 perpetualSwapPair,
							CreationTime:                 types.Time(time.UnixMilli(1653400065917)),
							UpdateTime:                   types.Time(time.UnixMilli(1653445498682)),
							AveragePrice:                 29181.463888888888,
							Currency:                     currency.USDT,
							Leverage:                     5,
							LiquidationPrice:             604.7617536513744,
							PositionSide:                 "net",
							Position:                     35,
							MarginMode:                   "cross",
							MarginRatio:                  217.71740878394456,
							InitialMarginRequirement:     2089.2690000000002,
							MaintenanceMarginRequirement: 41.78538,
							UnrealisedProfitAndLoss:      232.83263888888962,
							UnrealisedProfitAndLossRatio: 0.1139826489932205,
							LastPrice:                    29852.7,
							NotionalUSD:                  10435.794191550001,
							AutoDeleveragingIndicator:    "1",
							MarkPrice:                    29849.7,
							PushTime:                     types.Time(time.UnixMilli(1653536068723)),
						},
					},
				},
			},
		},
		{
			fixture: "grid-sub-orders",
			exp: []any{
				&WebsocketGridSubOrdersPush{
					Argument: SubscriptionArgument{
						Channel: "grid-sub-orders",
						AlgoID:  "449327675342323712",
						UserID:  "44705892343619584",
					},
					Data: []WebsocketGridSubOrder{
						{
							AlgoID:              "449327675342323712",
							AlgoClientOrderID:   "grid-client-2",
							InstrumentType:      "SWAP",
							InstrumentID:        perpetualSwapPair,
							AlgoOrderType:       "contract_grid",
							GroupID:             "-1",
							OrderID:             "449518234142904321",
							CreationTime:        types.Time(time.UnixMilli(1653445498664)),
							UpdateTime:          types.Time(time.UnixMilli(1653445498674)),
							TradeMode:           "cross",
							Tag:                 "gct",
							OrderType:           "limit",
							Size:                1,
							State:               "live",
							Side:                order.Buy,
							Price:               28007.2,
							Fee:                 -0.01,
							FeeCurrency:         currency.USDT,
							Rebate:              0.001,
							RebateCurrency:      currency.USDT,
							AveragePrice:        28007.1,
							AccumulatedFillSize: 0.5,
							PositionSide:        "net",
							ProfitAndLoss:       0.3,
							ContractValue:       0.01,
							Leverage:            5,
							PushTime:            types.Time(time.UnixMilli(1653486524502)),
						},
					},
				},
			},
		},
		{
			fixture: "algo-recurring-buy",
			exp: []any{
				&WebsocketRecurringBuyOrdersPush{
					Argument: SubscriptionArgument{
						Channel:        "algo-recurring-buy",
						InstrumentType: "SPOT",
						UserID:         "447*******584",
					},
					Data: []WebsocketRecurringBuyOrder{
						{
							AlgoID:            "644497312047435776",
							AlgoClientOrderID: "recurring-client-1",
							InstrumentType:    "SPOT",
							CreationTime:      types.Time(time.UnixMilli(1699932133373)),
							UpdateTime:        types.Time(time.UnixMilli(1699932136249)),
							AlgoOrderType:     "recurring",
							State:             "running",
							StrategyName:      "stg1",
							RecurringList: []WebsocketRecurringBuyItem{
								{
									Currency:     currency.BTC,
									Ratio:        0.2,
									MinimumPrice: 30000,
									MaximumPrice: 50000,
									TotalAmount:  0.0011,
									Profit:       1.2,
									AveragePrice: 36000,
									Price:        36482,
								},
								{
									Currency:     currency.ETH,
									Ratio:        0.8,
									TotalAmount:  0.08,
									Profit:       4.3,
									AveragePrice: 2000,
									Price:        2057.54,
								},
							},
							Period:               "hourly",
							RecurringDay:         "1",
							RecurringHour:        "1",
							RecurringTime:        "12",
							TimeZone:             "8",
							Amount:               100,
							InvestmentAmount:     200,
							InvestmentCurrency:   currency.USDC,
							NextInvestTime:       types.Time(time.UnixMilli(1699934415300)),
							TotalProfitAndLoss:   5.5,
							TotalAnnualisedRate:  0.12,
							ProfitAndLossRatio:   0.0275,
							MarketCapitalisation: 205.5,
							Cycles:               2,
							Tag:                  "gct",
							PushTime:             types.Time(time.UnixMilli(1699933314691)),
							TradeQuoteCurrency:   currency.USDT,
							RecurringTimeType:    "hourly",
							RecurringTimeMinutes: "30",
							Source: []string{
								"1",
							},
						},
					},
				},
			},
		},
		{
			fixture: "copytrading-lead-notification",
			exp: []any{
				&WebsocketLeadTradingNotificationPush{
					Argument: SubscriptionArgument{
						Channel:        "copytrading-lead-notification",
						InstrumentType: "SWAP",
						UserID:         "525627088439549953",
					},
					Data: []WebsocketLeadTradingNotification{
						{
							InstrumentType:      "SWAP",
							InfoType:            "2",
							SubPositionID:       "667695035433385984",
							UniqueCode:          "3AF72F63E3EAD701",
							MaxLeadTraderNumber: 3,
						},
						{
							InstrumentType:      "SWAP",
							InfoType:            "1",
							SubPositionID:       "667695035433385985",
							UniqueCode:          "3AF72F63E3EAD701",
							InstrumentID:        perpetualSwapPair,
							Side:                "buy",
							PositionSide:        "long",
							MaxLeadTraderNumber: 3,
							MinimumLeadEquity:   1000,
						},
					},
				},
			},
		},
		{
			fixture: "bbo-rpi-tbt",
			exp: []any{
				&WebsocketOrderBookPush{
					Argument: SubscriptionArgument{
						Channel:      "bbo-rpi-tbt",
						InstrumentID: mainPair,
					},
					Data: []WebsocketOrderBook{
						{
							Asks: [][4]types.Number{
								{
									61503.9,
									5.04705961,
									0,
									1,
								},
							},
							Bids: [][4]types.Number{
								{
									61501.1,
									2.44258483,
									0,
									1,
								},
							},
							Timestamp:  types.Time(time.UnixMilli(1795405196709)),
							SequenceID: 84749422527,
						},
					},
				},
			},
		},
		{
			fixture: "call-auction-details",
			exp: []any{
				&WebsocketCallAuctionDetailsPush{
					Argument: SubscriptionArgument{
						Channel:      "call-auction-details",
						InstrumentID: currency.NewPairWithDelimiter("ONDO", "USDC", "-"),
					},
					Data: []WebsocketCallAuctionDetails{
						{
							InstrumentID:     currency.NewPairWithDelimiter("ONDO", "USDC", "-"),
							EquilibriumPrice: 0.6,
							MatchedSize:      44978,
							UnmatchedSize:    9988764,
							AuctionEndTime:   types.Time(time.Unix(1726542000, 0)),
							State:            "continuous_trading",
							Timestamp:        types.Time(time.UnixMilli(1726542000007)),
						},
					},
				},
			},
		},
		{
			fixture: "rfqs",
			exp: []any{
				&WebsocketRequestForQuotesPush{
					Argument: SubscriptionArgument{
						Channel: "rfqs",
						UserID:  "77982378738415879",
					},
					Data: []WebsocketRequestForQuote{
						{
							CreationTime: types.Time(time.UnixMilli(1611033737572)),
							UpdateTime:   types.Time(time.UnixMilli(1611033737572)),
							State:        "active",
							Counterparties: []string{
								"DSK4",
								"DSK5",
							},
							ValidUntil:              types.Time(time.UnixMilli(1611033857557)),
							ClientRequestForQuoteID: "rfq-client-1",
							Tag:                     "123456",
							FlowType:                "normal",
							TraderCode:              "DSK2",
							RequestForQuoteID:       "22534",
							AllowPartialExecution:   true,
							Legs: []WebsocketBlockTradeLeg{
								{
									InstrumentID:       currency.NewPairWithDelimiter("BTC", "USD-261127-60000-C", "-"),
									TradeMode:          "cross",
									Currency:           currency.USDT,
									Size:               25,
									Side:               order.Buy,
									PositionSide:       "long",
									SizeType:           "base_ccy",
									TradeQuoteCurrency: currency.USDT,
								},
								{
									InstrumentID:       currency.NewPairWithDelimiter("BTC", "USD-261127-65000-C", "-"),
									TradeMode:          "cross",
									Currency:           currency.USDT,
									Size:               25,
									Side:               order.Sell,
									PositionSide:       "long",
									SizeType:           "base_ccy",
									TradeQuoteCurrency: currency.USDT,
								},
							},
							GroupID: "22533",
							AccountAllocations: []WebsocketAccountAllocation{
								{
									Account: "sub1",
									Legs: []WebsocketAccountAllocationLeg{
										{
											InstrumentID: currency.NewPairWithDelimiter("BTC", "USD-261127-60000-C", "-"),
											Size:         25,
											TradeMode:    "cross",
											Currency:     currency.USDT,
											PositionSide: "long",
										},
									},
								},
							},
						},
					},
				},
			},
		},
		{
			fixture: "quotes",
			exp: []any{
				&WebsocketQuotesPush{
					Argument: SubscriptionArgument{
						Channel: "quotes",
						UserID:  "77982378738415879",
					},
					Data: []WebsocketQuote{
						{
							CreationTime:            types.Time(time.UnixMilli(1608267227834)),
							UpdateTime:              types.Time(time.UnixMilli(1608267227834)),
							State:                   "canceled",
							Reason:                  "mmp_canceled",
							ValidUntil:              types.Time(time.UnixMilli(1608997227854)),
							RequestForQuoteID:       "18753",
							ClientRequestForQuoteID: "rfq-client-1",
							QuoteID:                 "25092",
							ClientQuoteID:           "quote-client-1",
							Tag:                     "123456",
							TraderCode:              "SATS",
							QuoteSide:               order.Sell,
							Legs: []WebsocketBlockTradeLeg{
								{
									InstrumentID:       currency.NewPairWithDelimiter("BTC", "USD-261127-60000-C", "-"),
									TradeMode:          "cross",
									Currency:           currency.USDT,
									Size:               25,
									Price:              0.0023,
									Side:               order.Sell,
									PositionSide:       "long",
									SizeType:           "base_ccy",
									TradeQuoteCurrency: currency.USDT,
								},
								{
									InstrumentID:       currency.NewPairWithDelimiter("BTC", "USD-261127-65000-C", "-"),
									TradeMode:          "cross",
									Currency:           currency.USDT,
									Size:               25,
									Price:              0.0045,
									Side:               order.Buy,
									PositionSide:       "long",
									SizeType:           "base_ccy",
									TradeQuoteCurrency: currency.USDT,
								},
							},
						},
					},
				},
			},
		},
		{
			fixture: "struc-block-trades",
			exp: []any{
				&WebsocketStructureBlockTradesPush{
					Argument: SubscriptionArgument{
						Channel: "struc-block-trades",
						UserID:  "77982378738415879",
					},
					Data: []WebsocketStructureBlockTrade{
						{
							CreationTime:            types.Time(time.UnixMilli(1608267227834)),
							RequestForQuoteID:       "18753",
							ClientRequestForQuoteID: "rfq-client-1",
							QuoteID:                 "25092",
							ClientQuoteID:           "quote-client-1",
							BlockTradeID:            "180184",
							Tag:                     "123456",
							TakerTraderCode:         "ANAND",
							MakerTraderCode:         "WAGMI",
							IsSuccessful:            true,
							ErrorCode:               "0",
							Legs: []WebsocketStructureBlockTradeLeg{
								{
									InstrumentID: currency.NewPairWithDelimiter("BTC", "USD-261127-60000-C", "-"),
									Price:        0.0023,
									Size:         25,
									Side:         order.Sell,
									SizeType:     "base_ccy",
									Fee:          0.1001,
									FeeCurrency:  currency.BTC,
									TradeID:      "10211",
								},
								{
									InstrumentID: currency.NewPairWithDelimiter("BTC", "USD-261127-65000-C", "-"),
									Price:        0.0033,
									Size:         25,
									Side:         order.Buy,
									SizeType:     "base_ccy",
									Fee:          0.1001,
									FeeCurrency:  currency.BTC,
									TradeID:      "10212",
								},
							},
							AccountAllocations: []WebsocketBlockTradeAllocation{
								{
									BlockTradeID: "180184",
									ErrorCode:    "0",
									Account:      "sub1",
									Legs: []WebsocketBlockTradeAllocationLeg{
										{
											InstrumentID: currency.NewPairWithDelimiter("BTC", "USD-261127-60000-C", "-"),
											Size:         25,
											TradeID:      "10211",
											Fee:          -0.1001,
											FeeCurrency:  currency.BTC,
										},
									},
								},
							},
						},
					},
				},
			},
		},
		{
			fixture: "public-struc-block-trades",
			exp: []any{
				&WebsocketPublicStructureBlockTradesPush{
					Argument: SubscriptionArgument{
						Channel: "public-struc-block-trades",
					},
					Data: []WebsocketPublicStructureBlockTrade{
						{
							CreationTime: types.Time(time.UnixMilli(1795401770927)),
							BlockTradeID: "4123818584240009216",
							Strategy:     "CUSTOM",
							Legs: []WebsocketPublicBlockTradeLeg{
								{
									InstrumentID: currency.NewPairWithDelimiter("BTC", "USD-261124-60500-C", "-"),
									Price:        0.0128,
									Size:         4,
									Side:         order.Sell,
									TradeID:      "4123818584248397824",
								},
								{
									InstrumentID: currency.NewPairWithDelimiter("BTC", "USD-261124-62000-C", "-"),
									Price:        0.0045,
									Size:         4,
									Side:         order.Buy,
									TradeID:      "4123818584248397825",
								},
								{
									InstrumentID: currency.NewPairWithDelimiter("BTC", "USD-261124-62500-C", "-"),
									Price:        0.0031,
									Size:         2,
									Side:         order.Buy,
									TradeID:      "4123818584248397826",
								},
							},
						},
					},
				},
			},
		},
		{
			fixture: "block-tickers",
			exp: []any{
				&WebsocketBlockTickersPush{
					Argument: SubscriptionArgument{
						Channel:      "block-tickers",
						InstrumentID: currency.NewPairWithDelimiter("BTC", "USD-261127-50000-P", "-"),
					},
					Data: []WebsocketBlockTicker{
						{
							InstrumentID:         currency.NewPairWithDelimiter("BTC", "USD-261127-50000-P", "-"),
							InstrumentType:       "OPTION",
							VolumeCurrency24Hour: 0.05,
							Volume24Hour:         5,
							Timestamp:            types.Time(time.UnixMilli(1795404987314)),
						},
					},
				},
			},
		},
		{
			fixture: "event-contract-markets",
			exp: []any{
				&WebsocketEventContractMarketsPush{
					Argument: SubscriptionArgument{
						Channel:        "event-contract-markets",
						InstrumentType: "EVENTS",
					},
					Data: []WebsocketEventContractMarket{
						{
							SeriesID:     "BTC-UPDOWN-5MIN",
							EventID:      "BTC-UPDOWN-5MIN-261123-1140-1145",
							InstrumentID: currency.NewPairWithDelimiter("BTC", "UPDOWN-5MIN-261123-1140-1145", "-"),
							ListTime:     types.Time(time.Unix(1795403347, 0)),
							FixTime:      types.Time(time.UnixMilli(1795405201033)),
							ExpiryTime:   types.Time(time.Unix(1795405500, 0)),
							State:        "live",
							Outcome:      "0",
							FloorStrike:  61499.5,
						},
					},
				},
				&WebsocketEventContractMarketsPush{
					Argument: SubscriptionArgument{
						Channel:        "event-contract-markets",
						InstrumentType: "EVENTS",
					},
					Data: []WebsocketEventContractMarket{
						{
							SeriesID:     "BTC-UPDOWN-5MIN",
							EventID:      "BTC-UPDOWN-5MIN-261123-1135-1140",
							InstrumentID: currency.NewPairWithDelimiter("BTC", "UPDOWN-5MIN-261123-1135-1140", "-"),
							ListTime:     types.Time(time.UnixMilli(1795403349838)),
							FixTime:      types.Time(time.UnixMilli(1795404903034)),
							ExpiryTime:   types.Time(time.Unix(1795405200, 0)),
							State:        "expired",
							Outcome:      "2",
							FloorStrike:  61666.5,
							SettleValue:  61499.113,
						},
					},
				},
			},
		},
		{
			fixture: "open-interest",
			exp: []any{
				&WebsocketOpenInterestPush{
					Argument: SubscriptionArgument{
						Channel:      "open-interest",
						InstrumentID: perpetualSwapPair,
					},
					Data: []WebsocketOpenInterest{
						{
							InstrumentType:       "SWAP",
							InstrumentID:         perpetualSwapPair,
							OpenInterest:         3135943.750000013,
							OpenInterestCurrency: 31359.43750000013,
							OpenInterestUSD:      1927743021.718758,
							Timestamp:            types.Time(time.UnixMilli(1795405180951)),
						},
					},
				},
			},
		},
		{
			fixture: "funding-rate",
			exp: []any{
				&WebsocketFundingRatePush{
					Argument: SubscriptionArgument{
						Channel:      "funding-rate",
						InstrumentID: perpetualSwapPair,
					},
					Data: []WebsocketFundingRate{
						{
							InstrumentType:        "SWAP",
							InstrumentID:          perpetualSwapPair,
							Method:                "current_period",
							FormulaType:           "withRate",
							FundingRate:           0.0000228511443102,
							FundingTime:           types.Time(time.Unix(1795420800, 0)),
							NextFundingTime:       types.Time(time.Unix(1795449600, 0)),
							PreviousFundingTime:   types.Time(time.Unix(1795392000, 0)),
							MinimumFundingRate:    -0.00375,
							MaximumFundingRate:    0.00375,
							InterestRate:          0.0001,
							ImpactValue:           20000,
							SettlementState:       "settled",
							SettlementFundingRate: 0.0000151578247325,
							Premium:               -0.000421019093785,
							Timestamp:             types.Time(time.UnixMilli(1795405168472)),
						},
					},
				},
			},
		},
		{
			fixture: "price-limit",
			exp: []any{
				&WebsocketPriceLimitPush{
					Argument: SubscriptionArgument{
						Channel:      "price-limit",
						InstrumentID: perpetualSwapPair,
					},
					Data: []WebsocketPriceLimit{
						{
							InstrumentType: "SWAP",
							InstrumentID:   perpetualSwapPair,
							BuyLimit:       61782.9,
							SellLimit:      61167.8,
							Timestamp:      types.Time(time.UnixMilli(1795405193917)),
							Enabled:        true,
						},
					},
				},
			},
		},
		{
			fixture: "opt-summary",
			exp: []any{
				&WebsocketOptionSummaryPush{
					Argument: SubscriptionArgument{
						Channel:          "opt-summary",
						InstrumentFamily: "XAU-USD_UM",
					},
					Data: []WebsocketOptionSummary{
						{
							InstrumentType:       "OPTION",
							InstrumentID:         currency.NewPairWithDelimiter("XAU", "USD_UM-261124-3475-P", "-"),
							Underlying:           "XAU-USD",
							Delta:                -0.09170925,
							Gamma:                0.00158206,
							Vega:                 0.33803538,
							Theta:                -7.25911279,
							DeltaBlackScholes:    -0.09170925,
							GammaBlackScholes:    0.00158206,
							VegaBlackScholes:     0.33803538,
							ThetaBlackScholes:    -7.25911279,
							Leverage:             0.22248587,
							MarkVolatility:       0.50705825,
							BidVolatility:        0.49195237,
							AskVolatility:        0.5456632,
							AtTheMoneyVolatility: 0.43588062,
							ForwardPrice:         3609.4,
							BuyAnnualisedReturn:  0.34324088,
							SellAnnualisedReturn: 0.5062803,
							Distance:             -0.03723611,
							Timestamp:            types.Time(time.UnixMilli(1795405196827)),
						},
						{
							InstrumentType:       "OPTION",
							InstrumentID:         currency.NewPairWithDelimiter("XAU", "USD_UM-261123-3350-C", "-"),
							Underlying:           "XAU-USD",
							Delta:                0.9997693,
							Gamma:                0.00001114,
							Vega:                 0.0006895,
							Theta:                -0.03255672,
							DeltaBlackScholes:    0.9997693,
							GammaBlackScholes:    0.00001114,
							VegaBlackScholes:     0.0006895,
							ThetaBlackScholes:    -0.03255672,
							Leverage:             0.00385499,
							MarkVolatility:       0.95962919,
							AtTheMoneyVolatility: 0.43963757,
							ForwardPrice:         3609.4,
							Distance:             -0.0718679,
							Timestamp:            types.Time(time.UnixMilli(1795405196827)),
						},
					},
				},
			},
		},
		{
			fixture: "estimated-price",
			exp: []any{
				&WebsocketEstimatedPricePush{
					Argument: SubscriptionArgument{
						Channel:          "estimated-price",
						InstrumentType:   "FUTURES",
						InstrumentFamily: "XRP-USDT",
					},
					Data: []WebsocketEstimatedPrice{
						{
							InstrumentType:  "FUTURES",
							InstrumentID:    currency.NewPairWithDelimiter("XRP", "USDT-250307", currency.DashDelimiter),
							SettlementType:  "settlement",
							SettlementPrice: 2.4230631578947368,
							Timestamp:       types.Time(time.UnixMilli(1741244598708)),
						},
					},
				},
			},
		},
		{
			fixture: "mark-price",
			exp: []any{
				&WebsocketMarkPricePush{
					Argument: SubscriptionArgument{
						Channel:      "mark-price",
						InstrumentID: perpetualSwapPair,
					},
					Data: []WebsocketMarkPrice{
						{
							InstrumentType: "SWAP",
							InstrumentID:   perpetualSwapPair,
							MarkPrice:      61475.7,
							Timestamp:      types.Time(time.UnixMilli(1795405194146)),
						},
					},
				},
			},
		},
		{
			fixture: "index-tickers",
			exp: []any{
				&WebsocketIndexTickersPush{
					Argument: SubscriptionArgument{
						Channel:      "index-tickers",
						InstrumentID: mainPair,
					},
					Data: []WebsocketIndexTicker{
						{
							InstrumentID:       mainPair,
							IndexPrice:         61501.6,
							OpenPrice24Hour:    59217.5,
							HighestPrice24Hour: 61957.9,
							LowestPrice24Hour:  58775.5,
							OpenPriceUTC0:      61269.9,
							OpenPriceUTC8:      60890.8,
							Timestamp:          types.Time(time.UnixMilli(1795405194106)),
						},
					},
				},
			},
		},
		{
			fixture: "mark-price-candle1m",
			exp: []any{
				&WebsocketMarkPriceCandlesticksPush{
					Argument: SubscriptionArgument{
						Channel:      "mark-price-candle1m",
						InstrumentID: perpetualSwapPair,
					},
					Data: []WebsocketPriceCandlestick{
						{
							Timestamp:    types.Time(time.Unix(1795405200, 0)),
							OpenPrice:    61472.3,
							HighestPrice: 61473.7,
							LowestPrice:  61367,
							ClosePrice:   61367,
							Confirm:      true,
						},
					},
				},
			},
		},
		{
			fixture: "index-candle1m",
			exp: []any{
				&WebsocketIndexCandlesticksPush{
					Argument: SubscriptionArgument{
						Channel:      "index-candle1m",
						InstrumentID: mainPair,
					},
					Data: []WebsocketPriceCandlestick{
						{
							Timestamp:    types.Time(time.Unix(1795405200, 0)),
							OpenPrice:    61499.5,
							HighestPrice: 61500.5,
							LowestPrice:  61397.4,
							ClosePrice:   61397.4,
							Confirm:      true,
						},
					},
				},
			},
		},
		{
			fixture: "liquidation-orders",
			exp: []any{
				&WebsocketLiquidationOrdersPush{
					Argument: SubscriptionArgument{
						Channel:        "liquidation-orders",
						InstrumentType: "SWAP",
					},
					Data: []WebsocketLiquidationOrder{
						{
							InstrumentType:   "SWAP",
							InstrumentID:     currency.NewPairWithDelimiter("WLD", "USDT-SWAP", "-"),
							InstrumentFamily: "WLD-USDT",
							Underlying:       "WLD-USDT",
							Details: []WebsocketLiquidationOrderDetail{
								{
									Side:            "buy",
									PositionSide:    "short",
									BankruptcyPrice: 0.2365,
									Size:            2786,
									Timestamp:       types.Time(time.UnixMilli(1795370514833)),
								},
							},
						},
					},
				},
			},
		},
		{
			fixture: "adl-warning",
			exp: []any{
				&WebsocketADLWarningPush{
					Argument: SubscriptionArgument{
						Channel:          "adl-warning",
						InstrumentType:   "FUTURES",
						InstrumentFamily: "BTC-USDT",
					},
					Data: []WebsocketADLWarning{
						{
							InstrumentType:   "FUTURES",
							InstrumentFamily: "BTC-USDT",
							State:            "warning",
							Balance:          280784384.9564228,
							Timestamp:        types.Time(time.UnixMilli(1700210763001)),
						},
					},
				},
			},
		},
		{
			fixture: "economic-calendar",
			exp: []any{
				&WebsocketEconomicCalendarPush{
					Argument: SubscriptionArgument{
						Channel: "economic-calendar",
					},
					Data: []WebsocketEconomicCalendar{
						{
							Event:           "S&P Global Manufacturing PMI Final",
							Region:          "United States",
							Category:        "Manufacturing PMI",
							Actual:          49.2,
							Previous:        47.3,
							Forecast:        49.3,
							PreviousInitial: 47.1,
							Date:            types.Time(time.UnixMilli(1597026383085)),
							ReferenceDate:   types.Time(time.UnixMilli(1597026383085)),
							CalendarID:      "319275",
							Unit:            "%",
							Currency:        currency.USD,
							Importance:      "2",
							Timestamp:       types.Time(time.UnixMilli(1698648096590)),
						},
					},
				},
			},
		},
		{
			fixture: "deposit-info",
			exp: []any{
				&WebsocketDepositInfoPush{
					Argument: SubscriptionArgument{
						Channel: "deposit-info",
						UserID:  "289320****60975104",
					},
					Data: []WebsocketDepositInfo{
						{
							UserID:                     "289320****60975104",
							SubAccount:                 "test",
							PushTime:                   types.Time(time.UnixMilli(1674103661147)),
							Currency:                   currency.USDT,
							Chain:                      "USDT-TRC20",
							Amount:                     1,
							From:                       "135****0000",
							AreaCodeFrom:               "86",
							To:                         "TEhFAqpuHa3LY*****8ByNoGnrmexeGMw",
							TransactionID:              "bc5376817*****************dbb0d729f6b",
							Timestamp:                  types.Time(time.UnixMilli(1674103661123)),
							State:                      "2",
							DepositID:                  "88165462",
							FromWithdrawalID:           "63754561",
							ActualDepositBlockConfirms: 18,
						},
					},
				},
			},
		},
		{
			fixture: "withdrawal-info",
			exp: []any{
				&WebsocketWithdrawalInfoPush{
					Argument: SubscriptionArgument{
						Channel: "withdrawal-info",
						UserID:  "289320*****0975104",
					},
					Data: []WebsocketWithdrawalInfo{
						{
							UserID:           "289333*****1101696",
							SubAccount:       "test",
							PushTime:         types.Time(time.UnixMilli(1674103268578)),
							Currency:         currency.USDT,
							Chain:            "USDT-TRC20",
							NonTradableAsset: true,
							Amount:           2,
							Timestamp:        types.Time(time.UnixMilli(1674103268472)),
							From:             "135****0000",
							AreaCodeFrom:     "86",
							To:               "TN8CKTQMnpWfT******8KipbJ24ErguhF",
							AreaCodeTo:       "61",
							ToAddressType:    "1",
							Tag:              "t1",
							PaymentID:        "p1",
							Memo:             "7890",
							AddressExtension: WebsocketWithdrawalAddressExtra{
								"comment": "123456",
							},
							TransactionID: "0x8e7c*****5d3",
							Fee:           0.8,
							FeeCurrency:   currency.USDT,
							State:         "2",
							WithdrawalID:  "63754560",
							ClientID:      "w-client-1",
							Note:          "w1",
						},
					},
				},
			},
		},
		{
			fixture: "status",
			exp: []any{
				&WebsocketStatusPush{
					Argument: SubscriptionArgument{
						Channel: "status",
					},
					Data: []WebsocketStatus{
						{
							Title:           "Copy trading system scheduled maintenance",
							State:           "ongoing",
							Begin:           types.Time(time.Unix(1795071600, 0)),
							End:             types.Time(time.Unix(1795073400, 0)),
							ServiceType:     "11",
							System:          "unified",
							MaintenanceType: "1",
							Environment:     "1",
							Timestamp:       types.Time(time.UnixMilli(1795071600196)),
						},
					},
				},
			},
		},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			// The account push saves its balances under the login of the connection it arrives on
			creds := &accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret", ClientID: "mock-passphrase"}
			ex.API.AuthenticatedSupport = true
			ex.SetCredentials(creds)
			conn := new(accountStreamConnection)
			ex.recordWebsocketLogin(conn, creds)
			testexch.FixtureToDataHandler(t, "testdata/websocket/"+tc.fixture+".jsonl", func(ctx context.Context, b []byte) error {
				return ex.wsHandleData(ctx, conn, b)
			})
			got := make([]any, 0, len(tc.exp))
			for len(ex.Websocket.DataHandler.C) > 0 {
				got = append(got, (<-ex.Websocket.DataHandler.C).Data)
			}
			assert.Equal(t, tc.exp, got, "each push should decode every field")
		})
	}

	for _, tc := range []struct {
		channel string
		push    string
		deeper  string // The deeper order book channel's argument which leaves the push to be relayed as sent
	}{
		{channel: channelAccount, push: `{"arg":{"channel":"account"},"data":[{"details":[]}]}`},
		{channel: channelBalanceAndPosition, push: `{"arg":{"channel":"balance_and_position"},"data":[{"trades":[{"instId":"BTC-USDT-SWAP","tradeId":"1"}]}]}`},
		{channel: channelOrders, push: `{"arg":{"channel":"orders","instType":"SPOT"},"data":[{"instId":"BTC-USDT","ordId":"1","ordType":"limit","side":"buy","state":"live"}]}`},
		{channel: channelTickers, push: `{"arg":{"channel":"tickers","instId":"BTC-USDT"},"data":[{"instType":"SPOT","instId":"BTC-USDT","last":"61500","askPx":"61501","bidPx":"61499","ts":"1795405194000"}]}`},
		{channel: "candle1m", push: `{"arg":{"channel":"candle1m","instId":"BTC-USDT"},"data":[["1795405200000","101","106","100","105","4","402","402","0"]]}`},
		{channel: channelTrades, push: `{"arg":{"channel":"trades","instId":"BTC-USDT"},"data":[{"instId":"BTC-USDT","tradeId":"1","px":"61500","sz":"1","side":"buy","ts":"1795405194000"}]}`},
		{channel: channelOptionTrades, push: `{"arg":{"channel":"option-trades","instType":"OPTION","instFamily":"BTC-USD"},"data":[{"instId":"BTC-USD-261127-71000-P","tradeId":"1","px":"0.1","sz":"1","side":"sell","ts":"1795405194000"}]}`},
		{channel: channelPublicBlockTrades, push: `{"arg":{"channel":"public-block-trades","instId":"BTC-USD-261127-71000-P"},"data":[{"instId":"BTC-USD-261127-71000-P","tradeId":"1","px":"0.1","sz":"1","side":"sell","ts":"1795405194000"}]}`},
		{channel: channelSpreadPublicTrades, push: spreadPublicTradesJSON},
		{
			channel: channelOrderBooks5, deeper: `{"channel":"books","instId":"BTC-USDT"}`,
			push: `{"arg":{"channel":"books5","instId":"BTC-USDT"},"data":[{"asks":[["101","1","0","1"]],"bids":[["100","1","0","1"]],"ts":"1795405194000","seqId":10}]}`,
		},
		{
			channel: channelSpreadOrderBooks5, deeper: `{"channel":"sprd-books-l2-tbt","sprdId":"BTC-USDT_BTC-USDT-SWAP"}`,
			push: `{"arg":{"channel":"sprd-books5","sprdId":"BTC-USDT_BTC-USDT-SWAP"},"data":[{"asks":[["101","1","1"]],"bids":[["100","1","1"]],"ts":"1795405194000","seqId":10}]}`,
		},
		{channel: channelSpreadOrders, push: `{"arg":{"channel":"sprd-orders","sprdId":"BTC-USDT_BTC-USDT-SWAP"},"data":[{"sprdId":"BTC-USDT_BTC-USDT-SWAP","ordId":"1","ordType":"limit","side":"buy","state":"live"}]}`},
		{channel: channelSpreadTickers, push: `{"arg":{"channel":"sprd-tickers","sprdId":"BTC-USDT_BTC-USDT-SWAP"},"data":[{"sprdId":"BTC-USDT_BTC-USDT-SWAP","last":"4","askPx":"8.5","bidPx":"0.5","ts":"1795405194000"}]}`},
		{channel: "sprd-candle1m", push: `{"arg":{"channel":"sprd-candle1m","sprdId":"BTC-USDT_BTC-USDT-SWAP"},"data":[["1795405200000","10","12","9","11","4","0"]]}`},
		{channel: "unknown-channel", push: `{"arg":{"channel":"unknown-channel"},"data":[{}]}`},
	} {
		t.Run("returns the error of a full relay for "+tc.channel, func(t *testing.T) {
			t.Parallel()
			ex := newFullRelayExchange(t)
			if tc.deeper != "" {
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(nil, &subscription.Subscription{QualifiedChannel: tc.deeper}), "AddSuccessfulSubscriptions must not error")
			}
			assert.ErrorContains(t, ex.wsHandlePush(t.Context(), nil, tc.channel, []byte(tc.push)), "channel buffer is full", "wsHandlePush should return the relay's error")
		})
	}

	t.Run("returns the error of a push which does not decode on every channel", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		for channel := range websocketChannels {
			assert.Errorf(t, ex.wsHandlePush(t.Context(), nil, channel, []byte(`{"data":`)), "wsHandlePush should return the error decoding a %s push", channel)
		}
	})

	t.Run("empty grid pushes are ignored", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			channel string
			row     string
			exp     any
		}{
			{
				channel: channelGridPositions,
				row:     `{"algoId":"42","instId":"BTC-USDT-SWAP","pos":"1"}`,
				exp: &WebsocketGridPositionsPush{
					Argument: SubscriptionArgument{Channel: channelGridPositions, AlgoID: "42", UserID: "7"},
					Data:     []WebsocketGridPosition{{AlgoID: "42", InstrumentID: perpetualSwapPair, Position: 1}},
				},
			},
			{
				channel: channelGridSubOrders,
				row:     `{"algoId":"42","instId":"BTC-USDT-SWAP","ordId":"77","sz":"1"}`,
				exp: &WebsocketGridSubOrdersPush{
					Argument: SubscriptionArgument{Channel: channelGridSubOrders, AlgoID: "42", UserID: "7"},
					Data:     []WebsocketGridSubOrder{{AlgoID: "42", InstrumentID: perpetualSwapPair, OrderID: "77", Size: 1}},
				},
			},
		} {
			t.Run(tc.channel, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				ex.Websocket.DataHandler = stream.NewRelay(1)
				frame := func(data string) []byte {
					return []byte(`{"arg":{"channel":"` + tc.channel + `","uid":"7","algoId":"42"},"data":` + data + `}`)
				}
				for _, data := range []string{`[]`, `null`} {
					require.NoErrorf(t, ex.wsHandleData(t.Context(), nil, frame(data)), "a push with %s data must not error", data)
				}
				require.NoError(t, ex.wsHandleData(t.Context(), nil, frame(`[`+tc.row+`]`)), "a push with a row must be relayed")
				assert.Equal(t, []any{tc.exp}, relayed(ex), "only the push with a row should be relayed")
			})
		}
	})

	t.Run("index candlestick without its confirm field", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		require.NoError(t, ex.wsHandleData(t.Context(), nil, []byte(`{"arg":{"channel":"index-candle30m","instType":"SPOT","instId":"BTC-USDT"},"data":[["1597026383085","3811.31","3811.31","3811.31","3811.31"]]}`)), "wsHandleData must not error")
		exp := &WebsocketIndexCandlesticksPush{
			Argument: SubscriptionArgument{Channel: "index-candle30m", InstrumentType: instTypeSpot, InstrumentID: mainPair},
			Data: []WebsocketPriceCandlestick{{
				Timestamp:    types.Time(time.UnixMilli(1597026383085)),
				OpenPrice:    3811.31,
				HighestPrice: 3811.31,
				LowestPrice:  3811.31,
				ClosePrice:   3811.31,
			}},
		}
		require.Len(t, ex.Websocket.DataHandler.C, 1, "the push must be relayed")
		assert.Equal(t, exp, (<-ex.Websocket.DataHandler.C).Data, "the index candlestick should decode with its channel's interval in the argument")
	})
	t.Run("documented push schemas", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		testexch.FixtureToDataHandler(t, "testdata/wsPushSchemas.jsonl", func(ctx context.Context, b []byte) error {
			return ex.wsHandleData(ctx, nil, b)
		})
		var (
			priceLimits             []*WebsocketPriceLimitPush
			withdrawals             []*WebsocketWithdrawalInfoPush
			deposits                []*WebsocketDepositInfoPush
			gridPositions           []*WebsocketGridPositionsPush
			accountPushes           []*WebsocketAccountPush
			requestForQuotePushes   []*WebsocketRequestForQuotesPush
			liquidations            []*WebsocketLiquidationOrdersPush
			algoOrderPushes         []*WebsocketAlgoOrdersPush
			advancedAlgoOrderPushes []*WebsocketAdvanceAlgoOrdersPush
			recurringBuyPushes      []*WebsocketRecurringBuyOrdersPush
			spreadTickerBatches     [][]ticker.Price
		)
		for _, v := range relayed(ex) {
			switch v := v.(type) {
			case *WebsocketPriceLimitPush:
				priceLimits = append(priceLimits, v)
			case *WebsocketWithdrawalInfoPush:
				withdrawals = append(withdrawals, v)
			case *WebsocketDepositInfoPush:
				deposits = append(deposits, v)
			case *WebsocketGridPositionsPush:
				gridPositions = append(gridPositions, v)
			case *WebsocketAccountPush:
				accountPushes = append(accountPushes, v)
			case *WebsocketRequestForQuotesPush:
				requestForQuotePushes = append(requestForQuotePushes, v)
			case *WebsocketLiquidationOrdersPush:
				liquidations = append(liquidations, v)
			case *WebsocketAlgoOrdersPush:
				algoOrderPushes = append(algoOrderPushes, v)
			case *WebsocketAdvanceAlgoOrdersPush:
				advancedAlgoOrderPushes = append(advancedAlgoOrderPushes, v)
			case *WebsocketRecurringBuyOrdersPush:
				recurringBuyPushes = append(recurringBuyPushes, v)
			case []ticker.Price:
				spreadTickerBatches = append(spreadTickerBatches, v)
			}
		}

		t.Run("price limit decodes its own fields", func(t *testing.T) {
			t.Parallel()
			require.Len(t, priceLimits, 1, "the price-limit push must decode into the limit price struct")
			require.Len(t, priceLimits[0].Data, 1, "the price limit row must decode")
			assert.Equal(t, 52000.0, priceLimits[0].Data[0].BuyLimit.Float64(), "the documented buyLmt should decode")
			assert.Equal(t, 38000.0, priceLimits[0].Data[0].SellLimit.Float64(), "the documented sellLmt should decode")
			assert.True(t, priceLimits[0].Data[0].Enabled, "the documented enabled flag should decode")
		})

		t.Run("withdrawal info decodes into the withdrawal struct", func(t *testing.T) {
			t.Parallel()
			require.Len(t, withdrawals, 1, "the withdrawal-info push must decode into the withdrawal struct")
			require.Len(t, withdrawals[0].Data, 1, "the withdrawal row must decode")
			assert.Equal(t, "2", withdrawals[0].Data[0].ToAddressType, "the documented toAddrType should decode")
			assert.Equal(t, "w1", withdrawals[0].Data[0].Note, "the documented note should decode")
			assert.Equal(t, "W12345", withdrawals[0].Data[0].WithdrawalID, "the withdrawal id should decode")
		})

		t.Run("deposit info decodes into the deposit struct", func(t *testing.T) {
			t.Parallel()
			require.Len(t, deposits, 1, "the deposit-info push must decode into the deposit struct")
			require.Len(t, deposits[0].Data, 1, "the deposit row must decode")
			assert.Equal(t, "D12345", deposits[0].Data[0].DepositID, "the deposit id should decode")
		})

		t.Run("grid positions decode the position fields", func(t *testing.T) {
			t.Parallel()
			require.Len(t, gridPositions, 1, "the grid-positions push must decode into the grid position struct")
			require.Len(t, gridPositions[0].Data, 1, "the grid position row must decode")
			row := gridPositions[0].Data[0]
			assert.Equal(t, "grid-client-1", row.AlgoClientOrderID, "the documented algoClOrdId should decode")
			assert.Equal(t, 29181.46, row.AveragePrice.Float64(), "the entry price should decode")
			assert.Equal(t, "USDT", row.Currency.String(), "the margin currency should decode")
			assert.Equal(t, 12.5, row.UnrealisedProfitAndLoss.Float64(), "the unrealised PnL should decode")
			assert.Equal(t, 0.012, row.UnrealisedProfitAndLossRatio.Float64(), "the unrealised PnL ratio should decode")
			assert.Equal(t, 35.0, row.Position.Float64(), "the position size should decode")
		})

		t.Run("account snapshot decodes the pagination fields", func(t *testing.T) {
			t.Parallel()
			require.Len(t, accountPushes, 1, "the account push must decode into the account push struct")
			require.Len(t, accountPushes[0].Data, 1, "the account row must decode")
			assert.Equal(t, "snapshot", accountPushes[0].EventType, "the documented eventType should decode")
			assert.Equal(t, uint64(1), accountPushes[0].CurrentPage, "the documented curPage integer should decode")
			assert.True(t, accountPushes[0].LastPage, "the documented lastPage boolean should decode")
		})

		t.Run("rfqs push decodes the millisecond timestamps", func(t *testing.T) {
			t.Parallel()
			require.Len(t, requestForQuotePushes, 1, "the rfqs push must decode into the RFQ push struct")
			require.Len(t, requestForQuotePushes[0].Data, 1, "the rfq row must decode")
			row := requestForQuotePushes[0].Data[0]
			assert.Equal(t, int64(1611033737572), row.CreationTime.Time().UnixMilli(), "the documented cTime millisecond string should decode")
			assert.Equal(t, int64(1611033737572), row.UpdateTime.Time().UnixMilli(), "the documented uTime millisecond string should decode")
			assert.Equal(t, int64(1611033857557), row.ValidUntil.Time().UnixMilli(), "the documented validUntil millisecond string should decode")
			assert.Equal(t, "active", row.State, "the documented state should decode")
			assert.Equal(t, "22534", row.RequestForQuoteID, "the documented rfqId should decode")
		})

		t.Run("liquidation orders decode the envelope data", func(t *testing.T) {
			t.Parallel()
			require.Len(t, liquidations, 1, "the liquidation-orders push must decode into the envelope struct")
			require.Len(t, liquidations[0].Data, 1, "the liquidation order row must decode")
			row := liquidations[0].Data[0]
			assert.Equal(t, "IOST-USDT-SWAP", row.InstrumentID.String(), "the instrument id should decode")
			require.Len(t, row.Details, 1, "the liquidation detail must decode")
			assert.Equal(t, 0.007831, row.Details[0].BankruptcyPrice.Float64(), "the bankruptcy price should decode")
		})

		t.Run("orders-algo push decodes the reduceOnly string", func(t *testing.T) {
			t.Parallel()
			require.Len(t, algoOrderPushes, 1, "the orders-algo push must decode into the algo order struct")
			require.Len(t, algoOrderPushes[0].Data, 1, "the algo order row must decode")
			assert.Equal(t, "true", algoOrderPushes[0].Data[0].ReduceOnly, "the documented reduceOnly string should decode")
			assert.Equal(t, 62916.5, algoOrderPushes[0].Data[0].LastPrice.Float64(), "the last filled price should decode")
		})

		t.Run("algo-advance push decodes the empty reduceOnly form", func(t *testing.T) {
			t.Parallel()
			require.Len(t, advancedAlgoOrderPushes, 1, "the algo-advance push must decode into the advanced algo order struct")
			require.Len(t, advancedAlgoOrderPushes[0].Data, 1, "the advanced algo order row must decode")
			assert.Empty(t, advancedAlgoOrderPushes[0].Data[0].ReduceOnly, "the documented empty reduceOnly form should decode")
		})

		t.Run("algo-recurring-buy push decodes the funding source array", func(t *testing.T) {
			t.Parallel()
			require.Len(t, recurringBuyPushes, 1, "the algo-recurring-buy push must decode into the recurring buy struct")
			require.Len(t, recurringBuyPushes[0].Data, 1, "the recurring buy row must decode")
			row := recurringBuyPushes[0].Data[0]
			assert.Equal(t, []string{"1"}, row.Source, "the documented funding source array should decode")
			assert.Equal(t, "USDT", row.TradeQuoteCurrency.String(), "the documented tradeQuoteCcy should decode")
			require.Len(t, row.RecurringList, 1, "the recurring list must decode")
			assert.Equal(t, 30000.0, row.RecurringList[0].MinimumPrice.Float64(), "the documented minPx should decode")
			assert.Equal(t, 50000.0, row.RecurringList[0].MaximumPrice.Float64(), "the documented maxPx should decode")
		})

		t.Run("sprd-tickers push maps the 24 hour figures into the relayed ticker", func(t *testing.T) {
			t.Parallel()
			require.Len(t, spreadTickerBatches, 1, "the sprd-tickers push must relay a processed ticker batch")
			require.Len(t, spreadTickerBatches[0], 1, "the spread ticker row must relay")
			row := spreadTickerBatches[0][0]
			assert.Equal(t, 4.0, row.Open, "the documented open24h should map into the relayed ticker")
			assert.Equal(t, 14.5, row.High, "the documented high24h should map into the relayed ticker")
			assert.Equal(t, -2.2, row.Low, "the documented low24h should map into the relayed ticker")
			assert.Equal(t, 14.5, row.Last, "the last price should relay")
		})

		t.Run("orders schema decodes every documented field", func(t *testing.T) {
			t.Parallel()
			frame := []byte(`{"arg":{"channel":"orders","instType":"SWAP"},"data":[{"instType":"SWAP","instId":"BTC-USDT-SWAP","ordId":"680800019749904384","clOrdId":"ord-client-1","algoId":"algo-1","algoClOrdId":"algo-client-1","attachAlgoClOrdId":"attach-client-1","state":"partially_filled","fillPnl":"12.5","fillPxVol":"0.4","fillPxUsd":"42000","fillMarkVol":"0.39","fillFwdPx":"42001","fillMarkPx":"42000.5","fillIdxPx":"41999","pxUsd":"42000","pxVol":"0.4","pxType":"last","cancelSource":"1","amendSource":"2","stpMode":"cancel_maker","lastPx":"42000.5","reduceOnly":"true","attachAlgoOrds":[{"attachAlgoClOrdId":"tp-1","tpTriggerPx":"50000","tpOrdPx":"-1"}]}]}`)
			var resp WebsocketOrdersPush
			require.NoError(t, json.Unmarshal(frame, &resp), "the orders push schema must decode")
			require.Len(t, resp.Data, 1, "the order row must decode")
			row := resp.Data[0]
			assert.Equal(t, "1", row.CancelSource, "the documented cancelSource should decode")
			assert.Equal(t, "2", row.AmendSource, "the documented amendSource should decode")
			assert.Equal(t, 41999.0, row.FillIndexPrice.Float64(), "the documented fillIdxPx should decode")
			assert.Equal(t, "last", row.PriceType, "the documented pxType should decode")
			assert.True(t, row.ReduceOnly, "the reduceOnly flag should decode from its quoted wire form")
		})
	})

	t.Run("grid order schemas", func(t *testing.T) {
		t.Parallel()
		// The quoted trade count decodes into an unsigned integer, the quoted
		// decimals decode into numbers and the unset trigger prices decode from
		// the empty string
		var spot WebsocketSpotGridAlgoOrdersPush
		require.NoError(t, json.Unmarshal([]byte(`{"arg": {"channel": "grid-orders-spot","instType": "ANY"},"data": [{"algoId": "448965992920907776","algoOrdType": "grid","annualizedRate": "0","arbitrageNum": "0","baseSz": "0","cTime": "1653313834104","cancelType": "0","curBaseSz": "0.001776289214","curQuoteSz": "46.801755866","floatProfit": "-0.4953878967772","gridNum": "6","gridProfit": "0","instId": "BTC-USDC","instType": "SPOT","investment": "100","maxPx": "33444.8","minPx": "24323.5","pTime": "1653476023742","perMaxProfitRate": "0.060375293181491054543","perMinProfitRate": "0.0455275366818586","pnlRatio": "0","quoteSz": "100","runPx": "30478.1","runType": "1","singleAmt": "0.00059261","slTriggerPx": "","state": "running","stopResult": "0","stopType": "0","totalAnnualizedRate": "-0.9643551057262827","totalPnl": "-0.4953878967772","tpTriggerPx": "","tradeNum": "3","triggerTime": "1653378736894","uTime": "1653378736894"}]}`), &spot), "the spot grid push must decode")
		require.Len(t, spot.Data, 1, "the spot grid row must decode")
		spotRow := spot.Data[0]
		assert.Equal(t, uint64(3), spotRow.TradeNumber, "the documented tradeNum quoted count should decode")
		assert.Equal(t, 100.0, spotRow.Investment.Float64(), "the documented investment should decode")
		assert.Equal(t, 30478.1, spotRow.RunPrice.Float64(), "the documented runPx should decode")
		assert.Equal(t, -0.9643551057262827, spotRow.TotalAnnualisedRate.Float64(), "the documented totalAnnualizedRate should decode")
		assert.Zero(t, spotRow.StopLossTriggerPrice.Float64(), "the empty slTriggerPx should decode as zero")

		var contract WebsocketContractGridAlgoOrdersPush
		require.NoError(t, json.Unmarshal([]byte(`{"arg": {"channel": "grid-orders-contract","instType": "ANY"},"data": [{"actualLever": "1.02","algoId": "449327675342323712","algoOrdType": "contract_grid","annualizedRate": "0.7572437878956523","arbitrageNum": "1","basePos": true,"cTime": "1653400065912","cancelType": "0","direction": "long","eq": "10129.419829834853","floatProfit": "109.537858234853","gridNum": "50","gridProfit": "19.8819716","instId": "BTC-USDT-SWAP","instType": "SWAP","investment": "10000","lever": "5","liqPx": "603.2149534767834","maxPx": "100000","minPx": "10","pTime": "1653484573918","perMaxProfitRate": "995.7080916791230692","perMinProfitRate": "0.0946277854875634","pnlRatio": "0.0129419829834853","runPx": "29216.3","runType": "1","singleAmt": "1","slTriggerPx": "","state": "running","stopType": "0","sz": "10000","tag": "","totalAnnualizedRate": "4.929207431970923","totalPnl": "129.419829834853","tpTriggerPx": "","tradeNum": "37","triggerTime": "1653400066940","uTime": "1653484573589","uly": "BTC-USDT"}]}`), &contract), "the contract grid push must decode")
		require.Len(t, contract.Data, 1, "the contract grid row must decode")
		contractRow := contract.Data[0]
		assert.Equal(t, uint64(37), contractRow.TradeNumber, "the documented tradeNum quoted count should decode")
		assert.Equal(t, 1.02, contractRow.ActualLeverage.Float64(), "the documented actualLever should decode")
		assert.Equal(t, 5.0, contractRow.Leverage.Float64(), "the documented lever should decode")
		assert.Equal(t, 10000.0, contractRow.Investment.Float64(), "the documented investment should decode")
		assert.Zero(t, contractRow.StopLossTriggerPrice.Float64(), "the empty slTriggerPx should decode as zero")
	})
}

var pushDataMap = map[string]string{
	"Algo Orders":                           `{"arg": {"channel": "orders-algo","uid": "77982378738415879","instType": "FUTURES","instId": "BTC-USD-200329"},"data": [{"instType": "FUTURES","instId": "BTC-USD-200329","ordId": "312269865356374016","ccy": "BTC","algoId": "1234","px": "999","sz": "3","tdMode": "cross","tgtCcy": "","notionalUsd": "","ordType": "trigger","side": "buy","posSide": "long","state": "live","lever": "20","tpTriggerPx": "","tpTriggerPxType": "","tpOrdPx": "","slTriggerPx": "","slTriggerPxType": "","triggerPx": "99","triggerPxType": "last","ordPx": "12","actualSz": "","actualPx": "","tag": "adadadadad","actualSide": "","triggerTime": "1597026383085","cTime": "1597026383000"}]}`,
	"Advanced Algo Order":                   `{"arg": {"channel":"algo-advance","uid": "77982378738415879","instType":"SPOT","instId":"BTC-USDT"},"data":[{"actualPx":"","actualSide":"","actualSz":"0","algoId":"355056228680335360","cTime":"1630924001545","ccy":"","count":"1","instId":"BTC-USDT","instType":"SPOT","lever":"0","notionalUsd":"","ordPx":"","ordType":"iceberg","pTime":"1630924295204","posSide":"net","pxLimit":"10","pxSpread":"1","pxVar":"","side":"buy","slOrdPx":"","slTriggerPx":"","state":"pause","sz":"0.1","szLimit":"0.1","tdMode":"cash","timeInterval":"","tpOrdPx":"","tpTriggerPx":"","tag": "adadadadad","triggerPx":"","triggerTime":"","callbackRatio":"","callbackSpread":"","activePx":"","moveTriggerPx":""}]}`,
	"Position Risk":                         `{"arg": {"channel": "liquidation-warning","uid": "77982378738415879","instType": "FUTURES"},"data": [{"adl":"1","availPos":"1","avgPx":"2566.31","cTime":"1619507758793","ccy":"ETH","deltaBS":"","deltaPA":"","gammaBS":"","gammaPA":"","imr":"","instId":"ETH-USD-210430","instType":"FUTURES","interest":"0","last":"2566.22","lever":"10","liab":"","liabCcy":"","liqPx":"2352.8496681818233","markPx":"2353.849","margin":"0.0003896645377994","mgnMode":"isolated","mgnRatio":"11.731726509588816","mmr":"0.0000311811092368","notionalUsd":"2276.2546609009605","optVal":"","pTime":"1619507761462","pos":"1","posCcy":"","posId":"307173036051017730","posSide":"long","thetaBS":"","thetaPA":"","tradeId":"109844","uTime":"1619507761462","upl":"-0.0000009932766034","uplRatio":"-0.0025490556801078","vegaBS":"","vegaPA":""}, {"adl":"1","availPos":"1","avgPx":"2566.31","cTime":"1619507758793","ccy":"ETH","deltaBS":"","deltaPA":"","gammaBS":"","gammaPA":"","imr":"","instId":"ETH-USD-SWAP","instType":"SWAP","interest":"0","last":"2566.22","lever":"10","liab":"","liabCcy":"","liqPx":"2352.8496681818233","markPx":"2353.849","margin":"0.0003896645377994","mgnMode":"isolated","mgnRatio":"11.731726509588816","mmr":"0.0000311811092368","notionalUsd":"2276.2546609009605","optVal":"","pTime":"1619507761462","pos":"1","posCcy":"","posId":"307173036051017730","posSide":"long","thetaBS":"","thetaPA":"","tradeId":"109844","uTime":"1619507761462","upl":"-0.0000009932766034","uplRatio":"-0.0025490556801078","vegaBS":"","vegaPA":""}]}`,
	"Account Greeks":                        `{"arg": {"channel": "account-greeks","ccy": "BTC"},"data": [{"thetaBS": "","thetaPA":"","deltaBS":"","deltaPA":"","gammaBS":"","gammaPA":"","vegaBS":"","vegaPA":"","ccy":"BTC","ts":"1620282889345"}]}`,
	"RequestForQuotes":                      `{"arg": {"channel": "account-greeks","ccy": "BTC"},"data": [{"thetaBS": "","thetaPA":"","deltaBS":"","deltaPA":"","gammaBS":"","gammaPA":"","vegaBS":"","vegaPA":"","ccy":"BTC","ts":"1620282889345"}]}`,
	"Accounts":                              `{"arg": {"channel": "account","ccy": "BTC","uid": "77982378738415879"},	"data": [{"uTime": "1597026383085","totalEq": "41624.32","isoEq": "3624.32","adjEq": "41624.32","ordFroz": "0","imr": "4162.33","mmr": "4","notionalUsd": "","mgnRatio": "41624.32","details": [{"availBal": "","availEq": "1","ccy": "BTC","cashBal": "1","uTime": "1617279471503","disEq": "50559.01","eq": "1","eqUsd": "45078.3790756226851775","frozenBal": "0","interest": "0","isoEq": "0","liab": "0","maxLoan": "","mgnRatio": "","notionalLever": "0.0022195262185864","ordFrozen": "0","upl": "0","uplLiab": "0","crossLiab": "0","isoLiab": "0","coinUsdPrice": "60000","stgyEq":"0","spotInUseAmt":"","isoUpl":""}]}]}`,
	"Quotes":                                `{"arg": {"channel":"quotes"},"data":[{"validUntil":"1608997227854","uTime":"1608267227834","cTime":"1608267227834","legs":[{"px":"0.0023","sz":"25.0","instId":"BTC-USD-220114-25000-C","side":"sell","tgtCcy":""},{"px":"0.0045","sz":"25","instId":"BTC-USD-220114-35000-C","side":"buy","tgtCcy":""}],"quoteId":"25092","rfqId":"18753","traderCode":"SATS","quoteSide":"sell","state":"canceled","clQuoteId":""}]}`,
	"Structure Block Trades":                `{"arg": {"channel":"struc-block-trades"},"data":[{"cTime":"1608267227834","rfqId":"18753","clRfqId":"","quoteId":"25092","clQuoteId":"","blockTdId":"180184","tTraderCode":"ANAND","mTraderCode":"WAGMI","legs":[{"px":"0.0023","sz":"25.0","instId":"BTC-USD-20220630-60000-C","side":"sell","fee":"0.1001","feeCcy":"BTC","tradeId":"10211","tgtCcy":""},{"px":"0.0033","sz":"25","instId":"BTC-USD-20220630-50000-C","side":"buy","fee":"0.1001","feeCcy":"BTC","tradeId":"10212","tgtCcy":""}]}]}`,
	"Spot Grid Algo Orders":                 `{"arg": {"channel": "grid-orders-spot","instType": "ANY"},"data": [{"algoId": "448965992920907776","algoOrdType": "grid","annualizedRate": "0","arbitrageNum": "0","baseSz": "0","cTime": "1653313834104","cancelType": "0","curBaseSz": "0.001776289214","curQuoteSz": "46.801755866","floatProfit": "-0.4953878967772","gridNum": "6","gridProfit": "0","instId": "BTC-USDC","instType": "SPOT","investment": "100","maxPx": "33444.8","minPx": "24323.5","pTime": "1653476023742","perMaxProfitRate": "0.060375293181491054543","perMinProfitRate": "0.0455275366818586","pnlRatio": "0","quoteSz": "100","runPx": "30478.1","runType": "1","singleAmt": "0.00059261","slTriggerPx": "","state": "running","stopResult": "0","stopType": "0","totalAnnualizedRate": "-0.9643551057262827","totalPnl": "-0.4953878967772","tpTriggerPx": "","tradeNum": "3","triggerTime": "1653378736894","uTime": "1653378736894"}]}`,
	"Contract Grid Algo Orders":             `{"arg": {"channel": "grid-orders-contract","instType": "ANY"},"data": [{"actualLever": "1.02","algoId": "449327675342323712","algoOrdType": "contract_grid","annualizedRate": "0.7572437878956523","arbitrageNum": "1","basePos": true,"cTime": "1653400065912","cancelType": "0","direction": "long","eq": "10129.419829834853","floatProfit": "109.537858234853","gridNum": "50","gridProfit": "19.8819716","instId": "BTC-USDT-SWAP","instType": "SWAP","investment": "10000","lever": "5","liqPx": "603.2149534767834","maxPx": "100000","minPx": "10","pTime": "1653484573918","perMaxProfitRate": "995.7080916791230692","perMinProfitRate": "0.0946277854875634","pnlRatio": "0.0129419829834853","runPx": "29216.3","runType": "1","singleAmt": "1","slTriggerPx": "","state": "running","stopType": "0","sz": "10000","tag": "","totalAnnualizedRate": "4.929207431970923","totalPnl": "129.419829834853","tpTriggerPx": "","tradeNum": "37","triggerTime": "1653400066940","uTime": "1653484573589"}]}`,
	"Grid Positions":                        `{"arg": {"channel": "grid-positions","uid": "44705892343619584","algoId": "449327675342323712"},"data": [{"adl": "1","algoId": "449327675342323712","avgPx": "29181.4638888888888895","cTime": "1653400065917","ccy": "USDT","imr": "2089.2690000000002","instId": "BTC-USDT-SWAP","instType": "SWAP","last": "29852.7","lever": "5","liqPx": "604.7617536513744","markPx": "29849.7","mgnMode": "cross","mgnRatio": "217.71740878394456","mmr": "41.78538","notionalUsd": "10435.794191550001","pTime": "1653536068723","pos": "35","posSide": "net","uTime": "1653445498682","upl": "232.83263888888962","uplRatio": "0.1139826489932205"}]}`,
	"Grid Sub Orders":                       `{"arg": {"channel": "grid-sub-orders","uid": "44705892343619584","algoId": "449327675342323712"},"data": [{"accFillSz": "0","algoId": "449327675342323712","algoOrdType": "contract_grid","avgPx": "0","cTime": "1653445498664","ctVal": "0.01","fee": "0","feeCcy": "USDT","groupId": "-1","instId": "BTC-USDT-SWAP","instType": "SWAP","lever": "5","ordId": "449518234142904321","ordType": "limit","pTime": "1653486524502","pnl": "","posSide": "net","px": "28007.2","side": "buy","state": "live","sz": "1","tag":"","tdMode": "cross","uTime": "1653445498674"}]}`,
	"Instrument":                            `{"arg": {"channel": "instruments","instType": "FUTURES"},"data": [{"instType": "FUTURES","instId": "BTC-USD-191115","uly": "BTC-USD","instFamily": "BTC-USD","category": "1","baseCcy": "","quoteCcy": "","settleCcy": "BTC","ctVal": "10","ctMult": "1","ctValCcy": "USD","optType": "","stk": "","listTime": "","expTime": "","tickSz": "0.01","lotSz": "1","minSz": "1","ctType": "linear","alias": "this_week","state": "live","maxLmtSz":"10000","maxMktSz":"99999","maxTwapSz":"99999","maxIcebergSz":"99999","maxTriggerSz":"9999","maxStopSz":"9999"}]}`,
	"Open Interest":                         `{"arg": {"channel": "open-interest","instId": "LTC-USD-SWAP"},"data": [{"instType": "SWAP","instId": "LTC-USD-SWAP","oi": "5000","oiCcy": "555.55","ts": "1597026383085"}]}`,
	"Trade":                                 `{"arg": {"channel": "trades","instId": "BTC-USDT"},"data": [{"instId": "BTC-USDT","tradeId": "130639474","px": "42219.9","sz": "0.12060306","side": "buy","ts": "1630048897897"}]}`,
	"Estimated Delivery And Exercise Price": `{"arg": {"channel": "estimated-price","instType": "FUTURES","instFamily": "BTC-USD"},"data": [{"instType": "FUTURES","instId": "BTC-USD-170310","settlePx": "200","ts": "1597026383085"}]}`,
	"Mark Price":                            `{"arg": {"channel": "mark-price","instId": "LTC-USD-190628"},"data": [{"instType": "FUTURES","instId": "LTC-USD-190628","markPx": "0.1","ts": "1597026383085"}]}`,
	"Mark Price Candlestick":                `{"arg": {"channel": "mark-price-candle1D","instId": "BTC-USD-190628"},"data": [["1597026383085", "3.721", "3.743", "3.677", "3.708"],["1597026383085", "3.731", "3.799", "3.494", "3.72"]]}`,
	"Price Limit":                           `{"arg": {"channel": "price-limit","instId": "LTC-USD-190628"},"data": [{"instId": "LTC-USD-190628","buyLmt": "200","sellLmt": "300","ts": "1597026383085"}]}`,
	"Test Snapshot Orderbook":               `{"arg": {"channel":"books","instId":"BTC-USDT"},"action":"snapshot","data":[{"asks":[["0.07026","5","0","1"],["0.07027","765","0","3"],["0.07028","110","0","1"],["0.0703","1264","0","1"],["0.07034","280","0","1"],["0.07035","2255","0","1"],["0.07036","28","0","1"],["0.07037","63","0","1"],["0.07039","137","0","2"],["0.0704","48","0","1"],["0.07041","32","0","1"],["0.07043","3985","0","1"],["0.07057","257","0","1"],["0.07058","7870","0","1"],["0.07059","161","0","1"],["0.07061","4539","0","1"],["0.07068","1438","0","3"],["0.07088","3162","0","1"],["0.07104","99","0","1"],["0.07108","5018","0","1"],["0.07115","1540","0","1"],["0.07129","5080","0","1"],["0.07145","1512","0","1"],["0.0715","5016","0","1"],["0.07171","5026","0","1"],["0.07192","5062","0","1"],["0.07197","1517","0","1"],["0.0726","1511","0","1"],["0.07314","10376","0","1"],["0.07354","1","0","1"],["0.07466","10277","0","1"],["0.07626","269","0","1"],["0.07636","269","0","1"],["0.0809","1","0","1"],["0.08899","1","0","1"],["0.09789","1","0","1"],["0.10768","1","0","1"]],"bids":[["0.07014","56","0","2"],["0.07011","608","0","1"],["0.07009","110","0","1"],["0.07006","1264","0","1"],["0.07004","2347","0","3"],["0.07003","279","0","1"],["0.07001","52","0","1"],["0.06997","91","0","1"],["0.06996","4242","0","2"],["0.06995","486","0","1"],["0.06992","161","0","1"],["0.06991","63","0","1"],["0.06988","7518","0","1"],["0.06976","186","0","1"],["0.06975","71","0","1"],["0.06973","1086","0","1"],["0.06961","513","0","2"],["0.06959","4603","0","1"],["0.0695","186","0","1"],["0.06946","3043","0","1"],["0.06939","103","0","1"],["0.0693","5053","0","1"],["0.06909","5039","0","1"],["0.06888","5037","0","1"],["0.06886","1526","0","1"],["0.06867","5008","0","1"],["0.06846","5065","0","1"],["0.06826","1572","0","1"],["0.06801","1565","0","1"],["0.06748","67","0","1"],["0.0674","111","0","1"],["0.0672","10038","0","1"],["0.06652","1","0","1"],["0.06625","1526","0","1"],["0.06619","10924","0","1"],["0.05986","1","0","1"],["0.05387","1","0","1"],["0.04848","1","0","1"],["0.04363","1","0","1"]],"ts":"1659792392540","checksum":-1462286744}]}`,
	"Options Trades":                        `{"arg": {"channel": "option-trades", "instType": "OPTION", "instFamily": "BTC-USD" }, "data": [ { "fillVol": "0.5066007836914062", "fwdPx": "16469.69928595038", "idxPx": "16537.2", "instFamily": "BTC-USD", "instId": "BTC-USD-230224-18000-C", "markPx": "0.04690107010619562", "optType": "C", "px": "0.045", "side": "sell", "sz": "2", "tradeId": "38", "ts": "1672286551080" } ] }`,
	"Public Block Trades":                   `{"arg": {"channel":"public-block-trades", "instId":"BTC-USD-231020-5000-P" }, "data":[ { "fillVol":"5", "fwdPx":"26808.16", "idxPx":"27222.5", "instId":"BTC-USD-231020-5000-P", "markPx":"0.0022406326071111", "px":"0.0048", "side":"buy", "sz":"1", "tradeId":"633971452580106242", "ts":"1697422572972"}]}`,
	"Option Summary":                        `{"arg": {"channel": "opt-summary","instFamily": "BTC-USD"},"data": [{"instType": "OPTION","instId": "BTC-USD-200103-5500-C","uly": "BTC-USD","delta": "0.7494223636","gamma": "-0.6765419039","theta": "-0.0000809873","vega": "0.0000077307","deltaBS": "0.7494223636","gammaBS": "-0.6765419039","thetaBS": "-0.0000809873","vegaBS": "0.0000077307","realVol": "0","bidVol": "","askVol": "1.5625","markVol": "0.9987","lever": "4.0342","fwdPx": "39016.8143629068452065","ts": "1597026383085"}]}`,
	"Funding Rate":                          `{"arg": {"channel": "funding-rate","instId": "BTC-USD-SWAP"},"data": [{"instType": "SWAP","instId": "BTC-USD-SWAP","fundingRate": "0.018","nextFundingRate": "","fundingTime": "1597026383085"}]}`,
	"Index Candlestick":                     `{"arg": {"channel": "index-candle30m","instId": "BTC-USDT"},"data": [["1597026383085", "3811.31", "3811.31", "3811.31", "3811.31"]]}`,
	"Index Ticker":                          `{"arg": {"channel": "index-tickers","instId": "BTC-USDT"},"data": [{"instId": "BTC-USDT","idxPx": "0.1","high24h": "0.5","low24h": "0.1","open24h": "0.1","sodUtc0": "0.1","sodUtc8": "0.1","ts": "1597026383085"}]}`,
	"Status":                                `{"arg": {"channel": "status"},"data": [{"title": "Spot System Upgrade","state": "scheduled","begin": "1610019546","href": "","end": "1610019546","serviceType": "1","system": "classic","scheDesc": "","ts": "1597026383085"}]}`,
	"Public Struct Block Trades":            `{"arg": {"channel":"public-struc-block-trades"},"data":[{"cTime":"1608267227834","blockTdId":"1802896","legs":[{"px":"0.323","sz":"25.0","instId":"BTC-USD-20220114-13250-C","side":"sell","tradeId":"15102"},{"px":"0.666","sz":"25","instId":"BTC-USD-20220114-21125-C","side":"buy","tradeId":"15103"}]}]}`,
	"Block Ticker":                          `{"arg": {"channel": "block-tickers"},"data": [{"instType": "SWAP","instId": "LTC-USD-SWAP","volCcy24h": "0","vol24h": "0","ts": "1597026383085"}]}`,
	"Account":                               `{"arg": {"channel": "block-tickers"},"data": [{"instType": "SWAP","instId": "LTC-USD-SWAP","volCcy24h": "0","vol24h": "0","ts": "1597026383085"}]}`,
	"Position":                              `{"arg": {"channel":"positions","instType":"FUTURES"},"data":[{"adl":"1","availPos":"1","avgPx":"2566.31","cTime":"1619507758793","ccy":"ETH","deltaBS":"","deltaPA":"","gammaBS":"","gammaPA":"","imr":"","instId":"ETH-USD-210430","instType":"FUTURES","interest":"0","last":"2566.22","lever":"10","liab":"","liabCcy":"","liqPx":"2352.8496681818233","markPx":"2353.849","margin":"0.0003896645377994","mgnMode":"isolated","mgnRatio":"11.731726509588816","mmr":"0.0000311811092368","notionalUsd":"2276.2546609009605","optVal":"","pTime":"1619507761462","pos":"1","posCcy":"","posId":"307173036051017730","posSide":"long","thetaBS":"","thetaPA":"","tradeId":"109844","uTime":"1619507761462","upl":"-0.0000009932766034","uplRatio":"-0.0025490556801078","vegaBS":"","vegaPA":""}]}`,
	"Position Data With Underlying":         `{"arg": {"channel": "positions","uid": "77982378738415879","instType": "FUTURES"},"data": [{"adl":"1","availPos":"1","avgPx":"2566.31","cTime":"1619507758793","ccy":"ETH","deltaBS":"","deltaPA":"","gammaBS":"","gammaPA":"","imr":"","instId":"ETH-USD-210430","instType":"FUTURES","interest":"0","last":"2566.22","usdPx":"","lever":"10","liab":"","liabCcy":"","liqPx":"2352.8496681818233","markPx":"2353.849","margin":"0.0003896645377994","mgnMode":"isolated","mgnRatio":"11.731726509588816","mmr":"0.0000311811092368","notionalUsd":"2276.2546609009605","optVal":"","pTime":"1619507761462","pos":"1","posCcy":"","posId":"307173036051017730","posSide":"long","thetaBS":"","thetaPA":"","tradeId":"109844","uTime":"1619507761462","upl":"-0.0000009932766034","uplRatio":"-0.0025490556801078","vegaBS":"","vegaPA":""}, {"adl":"1","availPos":"1","avgPx":"2566.31","cTime":"1619507758793","ccy":"ETH","deltaBS":"","deltaPA":"","gammaBS":"","gammaPA":"","imr":"","instId":"ETH-USD-SWAP","instType":"SWAP","interest":"0","last":"2566.22","usdPx":"","lever":"10","liab":"","liabCcy":"","liqPx":"2352.8496681818233","markPx":"2353.849","margin":"0.0003896645377994","mgnMode":"isolated","mgnRatio":"11.731726509588816","mmr":"0.0000311811092368","notionalUsd":"2276.2546609009605","optVal":"","pTime":"1619507761462","pos":"1","posCcy":"","posId":"307173036051017730","posSide":"long","thetaBS":"","thetaPA":"","tradeId":"109844","uTime":"1619507761462","upl":"-0.0000009932766034","uplRatio":"-0.0025490556801078","vegaBS":"","vegaPA":""}]}`,
	"Balance And Position":                  `{"arg": {"channel": "balance_and_position","uid": "77982378738415879"},"data": [{"pTime": "1597026383085","eventType": "snapshot","balData": [{"ccy": "BTC","cashBal": "1","uTime": "1597026383085"}],"posData": [{"posId": "1111111111","tradeId": "2","instId": "BTC-USD-191018","instType": "FUTURES","mgnMode": "cross","posSide": "long","pos": "10","ccy": "BTC","posCcy": "","avgPx": "3320","uTIme": "1597026383085"}]}]}`,
	"Deposit Info Details":                  `{"arg": {"channel": "deposit-info", "uid": "289320****60975104" }, "data": [{ "actualDepBlkConfirm": "0", "amt": "1", "areaCodeFrom": "", "ccy": "USDT", "chain": "USDT-TRC20", "depId": "88165462", "from": "", "fromWdId": "", "pTime": "1674103661147", "state": "0", "subAcct": "test", "to": "TEhFAqpuHa3LY*****8ByNoGnrmexeGMw", "ts": "1674103661123", "txId": "bc5376817*****************dbb0d729f6b", "uid": "289320****60975104" }] }`,
	"Withdrawal Info Details":               `{"arg": {"channel": "deposit-info", "uid": "289320****60975104" }, "data": [{ "actualDepBlkConfirm": "0", "amt": "1", "areaCodeFrom": "", "ccy": "USDT", "chain": "USDT-TRC20", "depId": "88165462", "from": "", "fromWdId": "", "pTime": "1674103661147", "state": "0", "subAcct": "test", "to": "TEhFAqpuHa3LY*****8ByNoGnrmexeGMw", "ts": "1674103661123", "txId": "bc5376817*****************dbb0d729f6b", "uid": "289320****60975104" }] }`,
	"Recurring Buy Order":                   `{"arg": {"channel": "algo-recurring-buy", "instType": "SPOT", "uid": "447*******584" }, "data": [{ "algoClOrdId": "", "algoId": "644497312047435776", "algoOrdType": "recurring", "amt": "100", "cTime": "1699932133373", "cycles": "0", "instType": "SPOT", "investmentAmt": "0", "investmentCcy": "USDC", "mktCap": "0", "nextInvestTime": "1699934415300", "pTime": "1699933314691", "period": "hourly", "pnlRatio": "0", "recurringDay": "", "recurringHour": "1", "recurringList": [{ "avgPx": "0", "ccy": "BTC", "profit": "0", "px": "36482", "ratio": "0.2", "totalAmt": "0" }, { "avgPx": "0", "ccy": "ETH", "profit": "0", "px": "2057.54", "ratio": "0.8", "totalAmt": "0" }], "recurringTime": "12", "state": "running", "stgyName": "stg1", "tag": "", "timeZone": "8", "totalAnnRate": "0", "totalPnl": "0", "uTime": "1699932136249" }] }`,
	"Liquidation Orders":                    `{"arg": {"channel": "liquidation-orders", "instType": "SWAP" }, "data": [ { "details": [ { "bkLoss": "0", "bkPx": "0.007831", "ccy": "", "posSide": "short", "side": "buy", "sz": "13", "ts": "1692266434010" } ], "instFamily": "IOST-USDT", "instId": "IOST-USDT-SWAP", "instType": "SWAP", "uly": "IOST-USDT"}]}`,
	"Economic Calendar":                     `{"arg": {"channel": "economic-calendar" }, "data": [ { "calendarId": "319275", "date": "1597026383085", "region": "United States", "category": "Manufacturing PMI", "event": "S&P Global Manufacturing PMI Final", "refDate": "1597026383085", "actual": "49.2", "previous": "47.3", "forecast": "49.3", "importance": "2", "prevInitial": "", "ccy": "", "unit": "", "ts": "1698648096590" } ] }`,
	"Failure":                               `{ "event": "error", "code": "60012", "msg": "Invalid request: {\"op\": \"subscribe\", \"args\":[{ \"channel\" : \"block-tickers\", \"instId\" : \"LTC-USD-200327\"}]}", "connId": "a4d3ae55" }`,
	"Balance Without Credentials":           `{"arg": {"channel": "balance_and_position","uid": "77982378738415880"},"data": [{"pTime": "1597026383085","eventType": "snapshot","balData": [{"ccy": "BTC","cashBal": "1","uTime": "1597026383085"}],"posData": [{"posId": "1111111111","tradeId": "2","instId": "BTC-USD-191018","instType": "FUTURES","mgnMode": "cross","posSide": "long","pos": "10","ccy": "BTC","posCcy": "","avgPx": "3320","uTIme": "1597026383085"}]}]}`,
}
