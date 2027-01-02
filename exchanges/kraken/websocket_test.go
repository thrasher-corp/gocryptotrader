package kraken

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	neturl "net/url"
	"reflect"
	"regexp"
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
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fill"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	testsubs "github.com/thrasher-corp/gocryptotrader/internal/testing/subscriptions"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
	"github.com/thrasher-corp/gocryptotrader/log"
	"github.com/thrasher-corp/gocryptotrader/types"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

var (
	// wsTestPair and wsTestDOGEPair are spot pairs in the test configuration's format
	wsTestPair     = currency.NewPairWithDelimiter("XBT", "USD", "_")
	wsTestDOGEPair = currency.NewPairWithDelimiter("XDG", "USD", "_")
)

// wsTestToken is the websocket token of the recorded GetWebSocketsToken response
const wsTestToken = "1Dwc4lzSwNWOAwkMdqhssNNFhs1ed606d1WcF3XfEMw"

// fixtureLines returns the lines of a websocket fixture file
func fixtureLines(tb testing.TB, path string) [][]byte {
	tb.Helper()
	var lines [][]byte
	testexch.FixtureToDataHandler(tb, path, func(_ context.Context, line []byte) error {
		lines = append(lines, slices.Clone(line))
		return nil
	})
	return lines
}

// useTestCredentials gives an exchange placeholder credentials, for tests that need credentials without sending them
func useTestCredentials(ex *Exchange) {
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "test-key", Secret: testSecret})
}

// useTestWebsocketToken gives ex test credentials and has it hold wsTradingTestToken as a token fetched with them
func useTestWebsocketToken(ex *Exchange) {
	useTestCredentials(ex)
	ex.wsToken = heldWebsocketToken{token: wsTradingTestToken, renewAt: time.Now().Add(time.Hour), credentials: *ex.GetDefaultCredentials()}
}

// newMockWebsocketURL starts a local websocket server answering each message with mock, returning its URL. The keep-alive
// pings a spot connection sends every wsPingDelay are not passed to mock, since a test slowed by load can outlive the delay
func newMockWebsocketURL(tb testing.TB, mock mockws.WsMockFunc) string {
	tb.Helper()
	s := httptest.NewTestServer(tb, mockws.CurryWsMockUpgrader(tb, func(tb testing.TB, msg []byte, w *gws.Conn) error {
		tb.Helper()
		if method, err := jsonparser.GetString(msg, "method"); err == nil && method == "ping" {
			return nil
		}
		return mock(tb, msg, w)
	}))
	s.Start()
	return "ws" + strings.TrimPrefix(s.URL, "http")
}

// serveWebsocketToken answers REST requests with Get Websockets Token's reply. Subscribing to a channel that takes a
// token refreshes it over REST, which this serves so that live test runs request none from Kraken
func serveWebsocketToken(t *testing.T) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/0/private/GetWebSocketsToken", r.URL.Path, "only a websocket token should be requested")
		_, err := w.Write([]byte(`{"error":[],"result":{"token":"` + wsTestToken + `","expires":900}}`))
		assert.NoError(t, err, "Write should not error")
	}
}

// unthrottledConnectionSetups returns the exchange's connection setups without their message limit, which a mock server
// has no need of
func unthrottledConnectionSetups(tb testing.TB, ex *Exchange) []*websocket.ConnectionSetup {
	tb.Helper()
	setups, err := ex.connectionSetups(ex.Config)
	require.NoError(tb, err, "connectionSetups must not error")
	for _, s := range setups {
		s.RateLimit = nil
	}
	return setups
}

// useTestWebsocket replaces the exchange's websocket with one holding the connections the message filters name. A
// non-empty url replaces their URLs, such as with a mock server's. The connection monitor does not reconnect within the
// test, a lull in traffic does not shut the websocket down, and a request's reply timer is set to testWaitTimeout times the
// replies it expects
func useTestWebsocket(tb testing.TB, ex *Exchange, url string, filters ...string) {
	tb.Helper()
	ex.Config.ConnectionMonitorDelay = time.Hour
	ex.Config.WebsocketTrafficTimeout = time.Hour
	ex.Config.WebsocketResponseMaxLimit = testWaitTimeout
	ex.Websocket = sharedtestvalues.NewTestWebsocket()
	require.NoError(tb, ex.Websocket.Setup(&websocket.ManagerSetup{
		ExchangeConfig:               ex.Config,
		Features:                     &ex.Features.Supports.WebsocketCapabilities,
		TradeFeed:                    ex.Features.Enabled.TradeFeed,
		FillsFeed:                    ex.Features.Enabled.FillsFeed,
		UseMultiConnectionManagement: true,
	}), "Websocket Setup must not error")
	ex.Websocket.SetCanUseAuthenticatedEndpoints(ex.API.AuthenticatedWebsocketSupport)
	for _, s := range unthrottledConnectionSetups(tb, ex) {
		if !slices.ContainsFunc(filters, func(f string) bool { return f == s.MessageFilter }) {
			continue
		}
		if url != "" {
			s.URL = url
		}
		require.NoError(tb, ex.Websocket.SetupNewConnection(s), "SetupNewConnection must not error")
	}
	tb.Cleanup(func() {
		// Disabling stops the connection monitor, which would otherwise outlive the test
		if ex.Websocket.IsEnabled() {
			assert.NoError(tb, ex.Websocket.Disable(), "Disable should not error")
		}
		if ex.Websocket.IsConnected() {
			assert.NoError(tb, ex.Websocket.Shutdown(), "Shutdown should not error")
		}
	})
}

// useBubbleWebsocket is useTestWebsocket for a synctest bubble, whose clock a connection over loopback would stop. It
// returns the connection the message filter names, connected without subscriptions to an in-memory server answering each
// message with mock
func useBubbleWebsocket(t *testing.T, ex *Exchange, filter string, mock mockws.WsMockFunc) websocket.Connection {
	t.Helper()
	// The bubble's clock stops once its test ends, so the last cleanup lets the disabled connection monitor wake and stop
	t.Cleanup(func() { time.Sleep(2 * time.Hour) })
	server, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, mock))
	useTestWebsocket(t, ex, "")
	setups := unthrottledConnectionSetups(t, ex)
	i := slices.IndexFunc(setups, func(s *websocket.ConnectionSetup) bool { return s.MessageFilter == filter })
	require.NotEqual(t, -1, i, "connectionSetups must return the connection's setup")
	setups[i].URL = "ws" + strings.TrimPrefix(server.URL, "http")
	setups[i].Connector = func(ctx context.Context, conn websocket.Connection) error { return conn.Dial(ctx, dialer, nil, nil) }
	require.NoError(t, ex.Websocket.SetupNewConnection(setups[i]), "SetupNewConnection must not error")
	ex.Features.Subscriptions = subscription.List{}
	ex.Websocket.SetSubscriptionsNotRequired()
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	conn, err := ex.Websocket.GetConnection(filter)
	require.NoError(t, err, "GetConnection must not error")
	return conn
}

// bookResubscription holds the requests that resubscribe wsTestPair's order book at a depth of 10
var bookResubscription = []string{
	`{"method":"unsubscribe","params":{"channel":"book","symbol":["BTC/USD"],"depth":10}}`,
	`{"method":"subscribe","params":{"channel":"book","symbol":["BTC/USD"],"depth":10}}`,
}

// connectHeldWebsocket connects ex's websocket in the background, over its public connection alone, with the handshake
// held until the function it returns refuses it, at the latest as the test ends
func connectHeldWebsocket(t *testing.T, ex *Exchange) func() {
	t.Helper()
	held := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-held
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	useTestWebsocket(t, ex, "ws"+strings.TrimPrefix(server.URL, "http"), wsPublicConnection)
	ex.Websocket.SetSubscriptionsNotRequired()
	connectErr := make(chan error, 1)
	go func() { connectErr <- ex.Websocket.Connect(t.Context()) }()
	refuse := sync.OnceFunc(func() {
		close(held)
		err := awaitError(t, connectErr, "Connect must return once its handshake is refused")
		assert.Error(t, err, "Connect should fail once its handshake is refused")
	})
	// Cleanups run last first, so the held handshake is let go and Connect has returned before the websocket is disabled
	t.Cleanup(refuse)
	require.Eventually(t, ex.Websocket.IsConnecting, testWaitTimeout, time.Millisecond, "the websocket must be connecting while its handshake is held")
	return refuse
}

// mockSubscriptionServer answers subscribe and unsubscribe requests as Kraken does, once for each symbol, and records
// each request without its req_id
type mockSubscriptionServer struct {
	m        sync.Mutex
	requests []string
	// rejected maps a symbol to the error its subscription is rejected with
	rejected map[string]string
	// unexpected answers with a symbol the request did not name
	unexpected bool
	// repeated answers each symbol of a request with the first
	repeated bool
	// replies, when set, answers each request with these replies as Kraken sent them, their req_id set to the request's
	replies []string
	// answering, when set, runs before each request is answered, while the call making it is still in progress
	answering func()
}

func (s *mockSubscriptionServer) handle(_ testing.TB, msg []byte, w *gws.Conn) error {
	var req struct {
		Method    string               `json:"method"`
		Params    wsSubscriptionParams `json:"params"`
		RequestID int64                `json:"req_id"`
	}
	if err := json.Unmarshal(msg, &req); err != nil {
		return err
	}
	s.m.Lock()
	s.requests = append(s.requests, string(jsonparser.Delete(slices.Clone(msg), "req_id")))
	s.m.Unlock()
	if s.answering != nil {
		s.answering()
	}
	for _, r := range s.replies {
		reply, err := jsonparser.Set([]byte(r), []byte(strconv.FormatInt(req.RequestID, 10)), "req_id")
		if err != nil {
			return err
		}
		if err := w.WriteMessage(gws.TextMessage, reply); err != nil {
			return err
		}
	}
	if len(s.replies) != 0 {
		return nil
	}
	symbols := req.Params.Symbols
	if len(symbols) == 0 {
		symbols = []string{""}
	}
	for _, symbol := range symbols {
		switch {
		case s.unexpected:
			symbol = "MOON/USD"
		case s.repeated:
			symbol = symbols[0]
		}
		reply := wsResponse{Method: req.Method, RequestID: req.RequestID, Success: true}
		if errText, ok := s.rejected[symbol]; ok {
			reply.Success, reply.Error, reply.Symbol = false, errText, symbol
		} else {
			result, err := json.Marshal(&wsSubscriptionResult{Channel: req.Params.Channel, Symbol: symbol})
			if err != nil {
				return err
			}
			reply.Result = result
		}
		b, err := json.Marshal(&reply)
		if err != nil {
			return err
		}
		if err := w.WriteMessage(gws.TextMessage, b); err != nil {
			return err
		}
	}
	return nil
}

// takeRequests returns and forgets the requests received
func (s *mockSubscriptionServer) takeRequests() []string {
	s.m.Lock()
	defer s.m.Unlock()
	r := s.requests
	s.requests = nil
	return r
}

// requireResubscribed waits for server to receive the requests that resubscribe s, in order, and for s to be subscribed again
func requireResubscribed(t *testing.T, ex *Exchange, server interface{ takeRequests() []string }, s *subscription.Subscription, exp []string) {
	t.Helper()
	var got []string
	require.Eventually(t, func() bool {
		got = append(got, server.takeRequests()...)
		return len(got) >= len(exp)
	}, testWaitTimeout, 10*time.Millisecond, "the subscription must be requested again")
	require.Equal(t, exp, got, "the subscription must be unsubscribed once and then requested once")
	require.Eventually(t, func() bool {
		return s.State() == subscription.SubscribedState && ex.Websocket.GetSubscription(s) == s
	}, testWaitTimeout, 10*time.Millisecond, "the subscription must be subscribed again")
}

// assertRequests asserts that the requests are the expected ones, each a JSON document, in any order
func assertRequests(tb testing.TB, exp, got []string) {
	tb.Helper()
	if !assert.Len(tb, got, len(exp), "requests should be the expected number") {
		return
	}
	remaining := slices.Clone(exp)
	for _, g := range got {
		i := slices.IndexFunc(remaining, func(e string) bool {
			return assert.ObjectsAreEqual(decodeJSON(tb, e), decodeJSON(tb, g))
		})
		if !assert.NotEqualf(tb, -1, i, "request %s should be expected", g) {
			continue
		}
		remaining = slices.Delete(remaining, i, i+1)
	}
}

func decodeJSON(tb testing.TB, s string) any {
	tb.Helper()
	var v any
	require.NoErrorf(tb, json.Unmarshal([]byte(s), &v), "Unmarshal must not error for %s", s)
	return v
}

// expectedSubscriptions returns the subscriptions the default subscriptions expand to for the test configuration
func expectedSubscriptions(ex *Exchange) subscription.List {
	pairs := currency.Pairs{wsTestPair}
	exp := subscription.List{
		{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Pairs: pairs},
		{Enabled: true, Asset: asset.Spot, Channel: subscription.AllTradesChannel, QualifiedChannel: wsChannelTrade, Pairs: pairs},
		{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, QualifiedChannel: wsChannelOHLC, Interval: kline.OneMin, Pairs: pairs},
		{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Levels: 1000, Pairs: pairs},
	}
	if ex.Websocket.CanUseAuthenticatedEndpoints() && ex.AreCredentialsValid(context.Background()) {
		exp = append(exp, &subscription.Subscription{
			Enabled:          true,
			Channel:          subscription.MyOrdersChannel,
			Authenticated:    true,
			QualifiedChannel: wsChannelExecutions,
			Params:           map[string]any{"snap_orders": true, "snap_trades": true},
		})
	}
	return exp
}

func TestMockWebsocketSkipsKeepAlivePings(t *testing.T) {
	t.Parallel()
	ex := newWsTradingTestExchange(t,
		`{"method":"cancel_all","params":{"token":"`+wsTradingTestToken+`"}}`,
		`{"method":"cancel_all","result":{"count":1,"warnings":["Untriggered orders cancelled"]},"success":true,"time_in":"2023-09-26T13:09:48.463201Z","time_out":"2023-09-26T13:09:48.471419Z"}`,
	)
	conn, err := ex.Websocket.GetConnection(wsPrivateConnection)
	require.NoError(t, err, "GetConnection must not error")
	// A test slowed by load can outlive wsPingDelay, so its mock must not take the keep-alive ping for a request
	require.NoError(t, conn.SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte(`{"method":"ping"}`)), "SendRawMessage must not error")
	_, err = ex.WebsocketCancelAllOpenOrders(t.Context())
	assert.NoError(t, err, "WebsocketCancelAllOpenOrders should not error after a keep-alive ping")
}

// pingRecorder stands in for a connection, as a real one sends its first keep-alive ping only after 27 seconds
type pingRecorder struct {
	websocket.Connection
	ping websocket.PingHandler
}

func (r *pingRecorder) Dial(context.Context, *gws.Dialer, http.Header, neturl.Values) error {
	return nil
}

func (r *pingRecorder) SetupPingHandler(_ request.EndpointLimit, ping websocket.PingHandler) {
	r.ping = ping
}

func TestConnectionSetups(t *testing.T) {
	t.Parallel()
	spotPing := websocket.PingHandler{MessageType: gws.TextMessage, Message: []byte(`{"method":"ping"}`), Delay: 27 * time.Second}
	exp := []struct {
		filter     string
		endpoint   exchange.URL
		defaultURL string
		optional   bool
		ping       websocket.PingHandler
	}{
		{wsPublicConnection, exchange.WebsocketSpot, wsPublicURL, false, spotPing},
		{wsPrivateConnection, exchange.WebsocketSpotSupplementary, wsPrivateURL, true, spotPing},
		{wsLevel3Connection, exchange.WebsocketPrivate, wsLevel3URL, true, spotPing},
		{wsFuturesConnection, exchange.WebsocketFutures, wsFuturesURL, true, websocket.PingHandler{MessageType: gws.PingMessage, Delay: 27 * time.Second}},
	}
	// Which connections are optional depends neither on the URLs configured nor on the assets enabled
	for _, configured := range []bool{false, true} {
		t.Run(fmt.Sprintf("configured URLs with spot disabled %t", configured), func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "testexch.Setup must not error")
			urls := make(map[string]string, len(exp))
			for _, e := range exp {
				urls[e.filter] = e.defaultURL
				if configured {
					urls[e.filter] = "wss://" + e.filter + ".kraken.invalid/v2"
					require.NoErrorf(t, ex.API.Endpoints.SetRunningURL(e.endpoint.String(), urls[e.filter]), "SetRunningURL must not error for the %s connection", e.filter)
				}
			}
			if configured {
				require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Spot, false), "SetAssetEnabled must not error")
			}
			setups, err := ex.connectionSetups(ex.Config)
			require.NoError(t, err, "connectionSetups must not error")
			require.Len(t, setups, 4, "connectionSetups must return the public, private, level 3 and futures connections")
			for i, e := range exp {
				t.Run(e.filter, func(t *testing.T) {
					t.Parallel()
					assert.Equalf(t, e.filter, setups[i].MessageFilter, "connection %d should have the expected message filter", i)
					assert.Equalf(t, urls[e.filter], setups[i].URL, "connection %d should use the configured websocket URL", i)
					assert.Equalf(t, e.optional, setups[i].Optional, "connection %d should be optional only when the others do not depend on it", i)
					require.NotNilf(t, setups[i].Connector, "connection %d must have a connector", i)
					conn := new(pingRecorder)
					require.NoErrorf(t, setups[i].Connector(t.Context(), conn), "connection %d's connector must not error", i)
					assert.Equalf(t, e.ping, conn.ping, "connection %d should set up the ping that its server takes", i)
					assert.NotNilf(t, setups[i].GenerateSubscriptions, "connection %d should generate subscriptions", i)
					assert.NotNilf(t, setups[i].Subscriber, "connection %d should have a subscriber", i)
					assert.NotNilf(t, setups[i].Unsubscriber, "connection %d should have an unsubscriber", i)
					assert.NotNilf(t, setups[i].Handler, "connection %d should have a handler", i)
					assert.EqualValuesf(t, 20, setups[i].RateLimit.Limit(), "connection %d should send at most 20 messages a second", i)
				})
			}
		})
	}

	for _, tc := range []struct {
		filter string
		subs   subscription.List
		exp    []string
	}{
		{filter: wsPrivateConnection, subs: subscription.List{{Channel: subscription.MyOrdersChannel, QualifiedChannel: wsChannelExecutions, Authenticated: true}}},
		{
			filter: wsFuturesConnection,
			subs:   subscription.List{futuresSubscription(subscription.MyWalletChannel, wsFuturesFeedBalances), futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker, futuresTestPair)},
			exp:    []string{`{"event":"subscribe","feed":"ticker","product_ids":["PF_XBTUSD"]}`},
		},
	} {
		t.Run("the "+tc.filter+" connection's first account feed once the credentials are removed", func(t *testing.T) {
			t.Parallel()
			ex := newHTTPTestExchange(t, serveWebsocketToken(t))
			seedTestAssetNames(ex)
			var server interface {
				handle(tb testing.TB, msg []byte, w *gws.Conn) error
				takeRequests() []string
			} = new(mockSubscriptionServer)
			account := &ex.wsPrivateAccount
			if tc.filter == wsFuturesConnection {
				server, account = new(mockFuturesServer), &ex.wsFuturesAccount
			}
			conn := connectTestWebsocket(t, ex, tc.filter, server.handle)
			setups, err := ex.connectionSetups(ex.Config)
			require.NoError(t, err, "connectionSetups must not error")
			i := slices.IndexFunc(setups, func(s *websocket.ConnectionSetup) bool { return s.MessageFilter == tc.filter })
			require.NotEqual(t, -1, i, "connectionSetups must return the connection")
			useTestWebsocketToken(ex)
			account.Store(ex.GetDefaultCredentials())
			invalid := new(invalidAPIKey)
			ex.wsInvalidKey.Store(invalid)
			ex.SetCredentials(nil)
			assert.ErrorIs(t, setups[i].Subscriber(t.Context(), conn, tc.subs), exchange.ErrCredentialsAreEmpty, "Subscriber should not subscribe to an account feed for the account the last ones were for")
			assertRequests(t, tc.exp, server.takeRequests())
			assert.Nil(t, account.Load(), "Subscriber should leave the connection without an account")
			assert.Same(t, invalid, ex.wsInvalidKey.Load(), "Subscriber should remember a key Kraken called invalid until an account is chosen")
		})
	}

	t.Run("a subscription Kraken does not stream among those of each connection", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, serveWebsocketToken(t))
		useTestCredentials(ex)
		seedTestAssetNames(ex)
		ex.API.AuthenticatedWebsocketSupport = true
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Interval: kline.TwoHour},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel},
			{Enabled: true, Channel: subscription.MyOrdersChannel, Authenticated: true},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.AllOrdersChannel, Levels: 10},
			{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel},
		}
		filters := make([]string, len(exp))
		for i, e := range exp {
			filters[i] = e.filter
			handle := new(mockSubscriptionServer).handle
			if e.filter == wsFuturesConnection {
				handle = new(mockFuturesServer).handle
			}
			require.NoErrorf(t, ex.API.Endpoints.SetRunningURL(e.endpoint.String(), newMockWebsocketURL(t, handle)), "SetRunningURL must not error for the %s connection", e.filter)
		}
		useTestWebsocket(t, ex, "", filters...)
		err := ex.Websocket.Connect(t.Context())
		require.ErrorIs(t, err, kline.ErrUnsupportedInterval, "Connect must return why the candles are left out")
		assert.Equal(t, 1, strings.Count(err.Error(), kline.ErrUnsupportedInterval.Error()), "Connect should report the candles once")
		assert.True(t, ex.Websocket.IsConnected(), "Connect should connect without the candles")
		assert.Equal(t, []string{wsChannelExecutions, wsChannelLevel3, wsChannelTicker, wsFuturesFeedTicker}, ex.Websocket.GetSubscriptions().QualifiedChannels(), "Connect should subscribe every connection to the others")
	})
}

// optionalTestServer serves one of the websocket connections and counts the dials it is sent. It refuses them while
// refusing is set, as a host does during an outage, and closes its connections when dropped, as a venue would
type optionalTestServer struct {
	dials    atomic.Int32
	refusing atomic.Bool
	m        sync.Mutex
	conns    []*gws.Conn
}

// start returns the URL of the server, which answers each message but a spot connection's keep-alive ping with handle
func (s *optionalTestServer) start(tb testing.TB, handle mockws.WsMockFunc) string {
	tb.Helper()
	server := httptest.NewTestServer(tb, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.dials.Add(1)
		if s.refusing.Load() {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		c, err := new(gws.Upgrader).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		s.m.Lock()
		s.conns = append(s.conns, c)
		s.m.Unlock()
		for {
			_, msg, err := c.ReadMessage()
			if err != nil {
				return
			}
			if method, err := jsonparser.GetString(msg, "method"); err == nil && method == "ping" {
				continue
			}
			if err := handle(tb, msg, c); err != nil {
				return
			}
		}
	}))
	server.Start()
	return "ws" + strings.TrimPrefix(server.URL, "http")
}

// drop closes the server's connections
func (s *optionalTestServer) drop() {
	s.m.Lock()
	defer s.m.Unlock()
	for _, c := range s.conns {
		_ = c.Close()
	}
	s.conns = nil
}

// serveAccountTokens answers REST requests with a websocket token named after the test key that signed them
func serveAccountTokens(t *testing.T) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/0/private/GetWebSocketsToken", r.URL.Path, "only a websocket token should be requested")
		token, ok := map[string]string{"test-key": "test-key", "a-later-key": "a-later-key"}[r.Header.Get("API-Key")]
		assert.True(t, ok, "the token should be requested with a configured account's key")
		_, err := w.Write([]byte(`{"error":[],"result":{"token":"` + token + `","expires":900}}`))
		assert.NoError(t, err, "Write should not error")
	}
}

func TestConfiguredAccountContext(t *testing.T) {
	t.Parallel()
	configured, client := &accounts.Credentials{Key: "test-key", Secret: testSecret}, &accounts.Credentials{Key: "a-clients-key", Secret: testSecret}
	for _, tc := range []struct {
		name       string
		configured *accounts.Credentials
		client     *accounts.Credentials
		subAccount bool
		exp        string
	}{
		{name: "no client's credentials", configured: configured, exp: "test-key"},
		{name: "a client's credentials", configured: configured, client: client, exp: "test-key"},
		{name: "a client's sub-account", configured: configured, subAccount: true, exp: "test-key"},
		{name: "a client's credentials without a configured account", client: client, exp: "a-clients-key"},
		{name: "a client's credentials and the config's placeholders", configured: &accounts.Credentials{Key: config.DefaultAPIKey, Secret: config.DefaultAPISecret}, client: client, exp: "a-clients-key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			useTestCredentials(ex)
			ex.SetCredentials(tc.configured)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.client != nil {
				ctx = accounts.DeployCredentialsToContext(ctx, tc.client)
			}
			if tc.subAccount {
				ctx = accounts.DeploySubAccountOverrideToContext(ctx, "a-clients-sub-account")
			}
			got := ex.configuredAccountContext(ctx)
			creds, err := ex.GetCredentials(got)
			require.NoError(t, err, "GetCredentials must not error")
			assert.Equal(t, tc.exp, creds.Key, "configuredAccountContext should give the expected account's credentials")
			assert.Empty(t, creds.SubAccount, "configuredAccountContext should leave out a client's sub-account")
			cancel()
			assert.ErrorIs(t, got.Err(), context.Canceled, "configuredAccountContext should return a context that ends with the one given")
		})
	}
}

func TestSameAPIKey(t *testing.T) {
	t.Parallel()
	creds := &accounts.Credentials{Key: "a-key", Secret: "a-secret"}
	for _, tc := range []struct {
		name string
		a, b *accounts.Credentials
		exp  bool
	}{
		{"one key", creds, &accounts.Credentials{Key: "a-key", Secret: "a-secret"}, true},
		{"one key under two sub-accounts' names", creds, &accounts.Credentials{Key: "a-key", Secret: "a-secret", SubAccount: "a-name"}, true},
		{"another key", creds, &accounts.Credentials{Key: "another-key", Secret: "a-secret"}, false},
		{"another secret", creds, &accounts.Credentials{Key: "a-key", Secret: "another-secret"}, false},
		{"first credentials unset", nil, creds, false},
		{"second credentials unset", creds, nil, false},
		{"both credentials unset", nil, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, sameAPIKey(tc.a, tc.b), "sameAPIKey should report whether the credentials hold one key and secret")
		})
	}
}

func TestIsAccountFeed(t *testing.T) {
	t.Parallel()
	for feed, exp := range map[string]bool{
		wsChannelExecutions: true, wsChannelBalances: true, wsChannelBook: false, wsChannelLevel3: false,
		wsFuturesFeedOpenOrders: true, wsFuturesFeedFills: true, wsFuturesFeedOpenPositions: true, wsFuturesFeedNotifications: true, wsFuturesFeedTicker: false,
	} {
		t.Run(feed, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, exp, isAccountFeed(&subscription.Subscription{QualifiedChannel: feed}), "isAccountFeed should tell an account's feeds from the others")
		})
	}
}

// TestConnectionAccounts connects, subscribes and unsubscribes under the contexts of clients with credentials of their
// own, while the configured account changes. Each connection's account feeds must be subscribed to for the account
// configured when the first of them was, and order books with the token of the one configured now
func TestConnectionAccounts(t *testing.T) {
	t.Parallel()
	ex := newHTTPTestExchange(t, serveAccountTokens(t))
	seedTestAssetNames(ex)
	private, level3, futures := new(mockSubscriptionServer), new(mockSubscriptionServer), new(mockFuturesServer)
	for u, handle := range map[exchange.URL]mockws.WsMockFunc{
		exchange.WebsocketSpotSupplementary: private.handle,
		exchange.WebsocketPrivate:           level3.handle,
		exchange.WebsocketFutures:           futures.handle,
	} {
		require.NoErrorf(t, ex.API.Endpoints.SetRunningURL(u.String(), newMockWebsocketURL(t, handle)), "SetRunningURL must not error for %s", u)
	}
	client, unusable := &accounts.Credentials{Key: "a-clients-key", Secret: testSecret}, &accounts.Credentials{Key: "a-clients-key", Secret: "not base64"}
	executions := &subscription.Subscription{Enabled: true, Channel: subscription.MyOrdersChannel, Authenticated: true}
	books := &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.AllOrdersChannel, Levels: 10}
	tickers := &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel}
	balances := &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.MyWalletChannel, Authenticated: true}
	fills := &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.MyTradesChannel, Authenticated: true}
	useTestWebsocket(t, ex, "", wsPrivateConnection, wsLevel3Connection, wsFuturesConnection)
	for i, step := range []struct {
		name, configured string
		// dialled holds the client that connects the websocket again, and is unset when one flushes its channels
		dialled          *accounts.Credentials
		subs             subscription.List
		refused          bool
		exp              []string
		private, futures string
	}{
		{name: "market feeds alone", configured: "test-key", dialled: client, subs: subscription.List{tickers}, exp: []string{"subscribe ticker "}},
		{name: "an account feed", configured: "test-key", subs: subscription.List{balances}, exp: []string{"unsubscribe ticker ", "subscribe balances test-key"}, futures: "test-key"},
		{
			name: "more feeds once another account is configured", configured: "a-later-key", subs: subscription.List{executions, books, balances, fills},
			exp: []string{"subscribe executions a-later-key", "subscribe level3 a-later-key", "subscribe fills test-key"}, private: "a-later-key", futures: "test-key",
		},
		{name: "a feed fewer then", configured: "a-later-key", subs: subscription.List{executions, books, balances}, exp: []string{"unsubscribe fills test-key"}, private: "a-later-key", futures: "test-key"},
		{
			name: "a new connection for a client whose credentials cannot be used", configured: "a-later-key", dialled: unusable, subs: subscription.List{executions, books, balances},
			exp: []string{"subscribe executions a-later-key", "subscribe level3 a-later-key", "subscribe balances a-later-key"}, private: "a-later-key", futures: "a-later-key",
		},
		{name: "no books once another account is configured", configured: "test-key", subs: subscription.List{executions, balances}, exp: []string{"unsubscribe level3 test-key"}, private: "a-later-key", futures: "a-later-key"},
		{
			name: "account feeds Kraken refuses", configured: "test-key", dialled: client, subs: subscription.List{executions, balances, tickers}, refused: true,
			exp: []string{"subscribe executions test-key", "subscribe balances test-key", "subscribe ticker "}, private: "test-key", futures: "test-key",
		},
		{
			name: "the refused feeds once another account is configured", configured: "a-later-key", subs: subscription.List{executions, balances, tickers},
			exp: []string{"subscribe executions a-later-key", "subscribe balances a-later-key"}, private: "a-later-key", futures: "a-later-key",
		},
	} {
		ex.SetCredentials(&accounts.Credentials{Key: step.configured, Secret: testSecret})
		ex.wsInvalidKey.Store(new(invalidAPIKey))
		ex.Features.Subscriptions = step.subs
		private.rejected, futures.alerts = nil, nil
		if step.refused {
			private.rejected, futures.alerts = map[string]string{"": "EAPI:Invalid key"}, map[string]string{wsFuturesFeedBalances: "Invalid API key"}
		}
		connect := ex.Websocket.FlushChannels
		if step.dialled != nil {
			if i != 0 {
				require.NoErrorf(t, ex.Websocket.Shutdown(), "Shutdown must not error before %s", step.name)
			}
			connect = ex.Websocket.Connect
		}
		err := connect(accounts.DeployCredentialsToContext(t.Context(), cmp.Or(step.dialled, client)))
		if step.refused {
			require.ErrorIsf(t, err, websocket.ErrSubscriptionFailure, "the refusals must be returned with %s", step.name)
		} else {
			require.NoErrorf(t, err, "subscribing must not error with %s", step.name)
		}
		var got []string
		for _, r := range slices.Concat(private.takeRequests(), level3.takeRequests()) {
			var req struct {
				Method string `json:"method"`
				Params struct {
					Channel string `json:"channel"`
					Token   string `json:"token"`
				} `json:"params"`
			}
			require.NoErrorf(t, json.Unmarshal([]byte(r), &req), "Unmarshal must not error for %s", r)
			got = append(got, req.Method+" "+req.Params.Channel+" "+req.Params.Token)
		}
		for _, r := range futures.takeRequests() {
			var req wsFuturesRequest
			require.NoErrorf(t, json.Unmarshal([]byte(r), &req), "Unmarshal must not error for %s", r)
			if req.Event != wsFuturesEventChallenge {
				got = append(got, req.Event+" "+req.Feed+" "+req.APIKey)
			}
		}
		assert.ElementsMatchf(t, step.exp, got, "each connection's account feeds should be for one account with %s", step.name)
		held := func(account *accounts.Credentials) string {
			if account == nil {
				return ""
			}
			return account.Key
		}
		assert.Equalf(t, step.private, held(ex.wsPrivateAccount.Load()), "the private connection should have the account its feeds are for with %s", step.name)
		assert.Equalf(t, step.futures, held(ex.wsFuturesAccount.Load()), "the futures connection should have the account its feeds are for with %s", step.name)
		chosen := slices.ContainsFunc(step.exp, func(r string) bool { return strings.HasPrefix(r, "subscribe executions") })
		assert.Equalf(t, chosen, ex.wsInvalidKey.Load() == nil, "a key Kraken called invalid should be tried again only once the private connection's account is chosen anew with %s", step.name)
	}
}

// TestConnectOptionalConnections refuses the dials of one connection, as a Kraken host can during an outage, or drops
// the futures connection once connected and then refuses its dials. A refused public connection fails Connect and
// leaves the others undialled until it is accepted; a private, level 3 or futures connection that is refused or
// dropped leaves the others connected and is dialled again on its own, after each refusal, until its host accepts
func TestConnectOptionalConnections(t *testing.T) {
	t.Parallel()
	filters := []string{wsPublicConnection, wsPrivateConnection, wsLevel3Connection, wsFuturesConnection}
	for _, tc := range []struct {
		name, filter string
		// dropped connects every connection before the filter's connection is dropped and its dials refused
		dropped bool
	}{
		{"public refused", wsPublicConnection, false},
		{"private refused", wsPrivateConnection, false},
		{"level 3 refused", wsLevel3Connection, false},
		{"futures refused", wsFuturesConnection, false},
		{"futures dropped", wsFuturesConnection, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newHTTPTestExchange(t, serveWebsocketToken(t))
			useTestCredentials(ex)
			seedTestAssetNames(ex)
			ex.Features.Subscriptions = subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel},
				{Enabled: true, Channel: subscription.MyOrdersChannel, Authenticated: true},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.AllOrdersChannel, Levels: 10},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel},
			}
			endpoints := map[string]exchange.URL{
				wsPublicConnection:  exchange.WebsocketSpot,
				wsPrivateConnection: exchange.WebsocketSpotSupplementary,
				wsLevel3Connection:  exchange.WebsocketPrivate,
				wsFuturesConnection: exchange.WebsocketFutures,
			}
			servers := make(map[string]*optionalTestServer, len(filters))
			for _, f := range filters {
				handle := new(mockSubscriptionServer).handle
				if f == wsFuturesConnection {
					handle = new(mockFuturesServer).handle
				}
				servers[f] = new(optionalTestServer)
				require.NoErrorf(t, ex.API.Endpoints.SetRunningURL(endpoints[f].String(), servers[f].start(t, handle)), "SetRunningURL must not error for the %s connection", f)
			}
			failing := servers[tc.filter]
			failing.refusing.Store(!tc.dropped)
			// The connection monitor retries within the test, and no lull in traffic reconnects every connection
			ex.Config.ConnectionMonitorDelay = 10 * time.Millisecond
			ex.Config.WebsocketTrafficTimeout = time.Hour
			ex.Config.WebsocketResponseMaxLimit = testWaitTimeout
			ex.Websocket = sharedtestvalues.NewTestWebsocket()
			require.NoError(t, ex.Websocket.Setup(&websocket.ManagerSetup{
				ExchangeConfig:               ex.Config,
				Features:                     &ex.Features.Supports.WebsocketCapabilities,
				UseMultiConnectionManagement: true,
			}), "Websocket Setup must not error")
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			for _, s := range unthrottledConnectionSetups(t, ex) {
				require.NoErrorf(t, ex.Websocket.SetupNewConnection(s), "SetupNewConnection must not error for the %v connection", s.MessageFilter)
			}
			t.Cleanup(func() {
				// Disabling stops the connection monitor, which may shut the websocket down first
				assert.NoError(t, ex.Websocket.Disable(), "Disable should not error")
				if err := ex.Websocket.Shutdown(); err != nil {
					assert.ErrorIs(t, err, websocket.ErrNotConnected, "Shutdown should succeed or find the websocket disconnected")
				}
			})
			connected := func(filter string) bool {
				conn, err := ex.Websocket.GetConnection(filter)
				return err == nil && conn.Subscriptions().Len() != 0
			}

			err := ex.Websocket.Connect(t.Context())
			if tc.filter == wsPublicConnection {
				assert.ErrorIs(t, err, gws.ErrBadHandshake, "Connect should return the public connection's refused dial")
				assert.False(t, ex.Websocket.IsConnected(), "Connect should leave the websocket disconnected while the public connection is refused")
				require.Eventually(t, func() bool { return failing.dials.Load() >= 3 }, testWaitTimeout, time.Millisecond, "the public connection must be dialled again after each refusal")
				// Serial: the cases check the connections as the scenario stands at this point
				for _, f := range filters[1:] {
					t.Run(f+" not dialled", func(t *testing.T) {
						assert.Zerof(t, servers[f].dials.Load(), "the %s connection should not be dialled while the public connection is refused", f)
					})
				}
				failing.refusing.Store(false)
				require.Eventually(t, ex.Websocket.IsConnected, testWaitTimeout, time.Millisecond, "the websocket must connect once the public connection is accepted")
				// Serial: the cases check the connections as the scenario stands at this point
				for _, f := range filters {
					t.Run(f+" connected", func(t *testing.T) {
						assert.Truef(t, connected(f), "the %s connection should be connected and subscribed once the public connection is accepted", f)
					})
				}
				return
			}
			require.NoErrorf(t, err, "Connect must not error when the %s connection is refused", tc.filter)
			require.True(t, ex.Websocket.IsConnected(), "Connect must leave the websocket connected")
			if tc.dropped {
				require.True(t, connected(tc.filter), "Connect must connect and subscribe the connection to drop")
				failing.refusing.Store(true)
				failing.drop()
			}
			require.Eventually(t, func() bool { return failing.dials.Load() >= 3 }, testWaitTimeout, time.Millisecond, "the failing connection must be dialled again after each refusal")
			assert.True(t, ex.Websocket.IsConnected(), "the websocket should stay connected while the failing connection is refused")
			_, err = ex.Websocket.GetConnection(tc.filter)
			assert.ErrorIs(t, err, websocket.ErrNotConnected, "the failing connection should not be connected while it is refused")
			// Serial: the cases check the connections as the scenario stands at this point
			for _, f := range filters {
				if f == tc.filter {
					continue
				}
				t.Run(f+" still connected", func(t *testing.T) {
					assert.Truef(t, connected(f), "the %s connection should stay connected and subscribed", f)
				})
			}
			failing.refusing.Store(false)
			require.Eventually(t, func() bool { return connected(tc.filter) }, testWaitTimeout, time.Millisecond, "the failing connection must be connected and subscribed again once it is accepted")
			// Serial: the cases check the connections as the scenario stands at this point
			for _, f := range filters {
				if f == tc.filter {
					continue
				}
				t.Run(f+" dialled once", func(t *testing.T) {
					assert.Equalf(t, int32(1), servers[f].dials.Load(), "the %s connection should be dialled only once", f)
				})
			}
		})
	}
}

func TestGenerateSubscriptions(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	exp := expectedSubscriptions(ex)
	public, err := ex.generatePublicSubscriptions(t.Context())
	require.NoError(t, err, "generatePublicSubscriptions must not error")
	testsubs.EqualLists(t, exp.Public(), public)
	private, err := ex.generatePrivateSubscriptions(t.Context())
	require.NoError(t, err, "generatePrivateSubscriptions must not error")
	testsubs.EqualLists(t, exp.Private(), private)

	ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
	private, err = ex.generatePrivateSubscriptions(t.Context())
	require.NoError(t, err, "generatePrivateSubscriptions must not error without authenticated websocket use")
	assert.Empty(t, private, "generatePrivateSubscriptions should return nothing without authenticated websocket use")

	t.Run("expansion and validation", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel}}
		subs, err := ex.generateSubscriptions()
		require.NoError(t, err, "generateSubscriptions must not error")
		testsubs.EqualLists(t, subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Pairs: currency.Pairs{wsTestPair}}}, subs)
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Levels: 7}}
		_, err = ex.generateSubscriptions()
		assert.ErrorIs(t, err, errInvalidDepth, "generateSubscriptions should validate the subscriptions it expands")
	})
	t.Run("an account subscription beside refused ones", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Levels: 7},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Interval: kline.TwoHour},
			{Enabled: true, Channel: subscription.MyOrdersChannel, Authenticated: true},
		}
		ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
		subs, err := ex.generateSubscriptions()
		assert.Nil(t, subs, "generateSubscriptions should return no list when nothing is left of it")
		assert.ErrorIs(t, err, errInvalidDepth, "generateSubscriptions should return why it refuses the order book")
		assert.ErrorIs(t, err, kline.ErrUnsupportedInterval, "generateSubscriptions should return why it refuses the candles")
		assert.NotErrorIs(t, err, websocket.ErrSubscriptionPartial, "generateSubscriptions should not let the websocket connect for nothing")
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		subs, err = ex.generateSubscriptions()
		assert.ErrorIs(t, err, websocket.ErrSubscriptionPartial, "generateSubscriptions should leave out the subscriptions it refuses")
		testsubs.EqualLists(t, subscription.List{{Enabled: true, Channel: subscription.MyOrdersChannel, QualifiedChannel: wsChannelExecutions, Authenticated: true}}, subs)
	})
	t.Run("an order book whose live one has another depth", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(nil, &subscription.Subscription{Asset: asset.Spot, QualifiedChannel: wsChannelBook, Levels: 10, Pairs: currency.Pairs{wsTestPair}}), "AddSuccessfulSubscriptions must not error")
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Levels: 25},
		}
		subs, err := ex.generateSubscriptions()
		assert.ErrorIs(t, err, subscription.ErrExclusiveSubscription, "generateSubscriptions should refuse another depth of a live order book")
		assert.NotErrorIs(t, err, websocket.ErrSubscriptionPartial, "generateSubscriptions should not have the live order book unsubscribed")
		assert.Nil(t, subs, "generateSubscriptions should return no list without the order book")
	})
	for _, tc := range []struct {
		name string
		sub  *subscription.Subscription
		kept *subscription.Subscription
		errs []error
	}{
		{name: "an order book 7 deep", sub: &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Levels: 7}, errs: []error{websocket.ErrSubscriptionPartial, errInvalidDepth}},
		{name: "an order book without a depth", sub: &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel}, errs: []error{websocket.ErrSubscriptionPartial, errInvalidDepth}},
		{
			name: "an order book without a depth for all assets",
			sub:  &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: subscription.OrderbookChannel},
			kept: &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.OrderbookChannel, QualifiedChannel: wsFuturesFeedBook, Pairs: currency.Pairs{futuresTestPair}},
			errs: []error{websocket.ErrSubscriptionPartial, errInvalidDepth},
		},
		{
			name: "an order book without a depth for all assets by Kraken's name",
			sub:  &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: wsChannelBook},
			kept: &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: wsChannelBook, QualifiedChannel: wsFuturesFeedBook, Pairs: currency.Pairs{futuresTestPair}},
			errs: []error{websocket.ErrSubscriptionPartial, errInvalidDepth},
		},
		{name: "two hour candles", sub: &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Interval: kline.TwoHour}, errs: []error{websocket.ErrSubscriptionPartial, kline.ErrUnsupportedInterval}},
		{name: "futures candles", sub: &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Interval: kline.OneMin}, errs: []error{websocket.ErrSubscriptionPartial, errFuturesUnsupportedFeed}},
		{name: "a futures order book 10 deep", sub: &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.OrderbookChannel, Levels: 10}, errs: []error{websocket.ErrSubscriptionPartial, errFuturesOrderbookLevels}},
		{name: "a second order book of a pair", sub: &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Levels: 25}, errs: []error{subscription.ErrExclusiveSubscription}},
	} {
		t.Run("beside others, "+tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			configured := subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Levels: 10},
				tc.sub,
				{Enabled: true, Asset: asset.Spot, Channel: wsChannelTrade},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Interval: kline.TenMin},
			}
			ex.Features.Subscriptions = configured.Clone()
			got, err := ex.generateSubscriptions()
			for _, exp := range append(tc.errs, kline.ErrUnsupportedInterval) {
				assert.ErrorIs(t, err, exp, "generateSubscriptions should return why it leaves each subscription out")
			}
			var exp subscription.List
			if slices.Contains(tc.errs, websocket.ErrSubscriptionPartial) {
				exp = subscription.List{
					{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Levels: 10, Pairs: currency.Pairs{wsTestPair}},
					{Enabled: true, Asset: asset.Spot, Channel: wsChannelTrade, QualifiedChannel: wsChannelTrade, Pairs: currency.Pairs{wsTestPair}},
					{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel, QualifiedChannel: wsFuturesFeedTicker, Pairs: currency.Pairs{futuresTestPair}},
				}
				if tc.kept != nil {
					exp = append(exp, tc.kept)
				}
			} else {
				assert.NotErrorIs(t, err, websocket.ErrSubscriptionPartial, "generateSubscriptions should refuse a list it cannot leave a subscription out of")
			}
			testsubs.EqualLists(t, exp, got)
			assert.Len(t, got, len(exp), "generateSubscriptions should return each subscription once")
			assert.Equal(t, configured, ex.Features.Subscriptions, "generateSubscriptions should leave the configured subscriptions as they were")
		})
	}
	t.Run("subscriptions for all assets", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name          string
			sub           *subscription.Subscription
			futuresStream bool
		}{
			{name: "ticker", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: subscription.TickerChannel}, futuresStream: true},
			{name: "trades", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: subscription.AllTradesChannel}, futuresStream: true},
			{name: "candles", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: subscription.CandlesChannel, Interval: kline.OneMin}},
			{name: "an order book at a depth", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: subscription.OrderbookChannel, Levels: 100}},
			{name: "a level 3 order book", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: subscription.AllOrdersChannel, Levels: 10}},
			{name: "ticker by Kraken's name", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: wsChannelTicker}, futuresStream: true},
			{name: "trades by Kraken's name", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: wsChannelTrade}, futuresStream: true},
			{name: "candles by Kraken's name", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: wsChannelOHLC, Interval: kline.OneMin}},
			{name: "an order book at a depth by Kraken's name", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: wsChannelBook, Levels: 100}},
			{name: "a level 3 order book by Kraken's name", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: wsChannelLevel3, Levels: 10}},
			{name: "my orders", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: subscription.MyOrdersChannel}, futuresStream: true},
			{name: "my trades", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: subscription.MyTradesChannel}, futuresStream: true},
			{name: "my wallet", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: subscription.MyWalletChannel}, futuresStream: true},
			{name: "a pair's ticker", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: subscription.TickerChannel, Pairs: currency.Pairs{wsTestPair}}},
			{name: "two pairs' ticker", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: subscription.TickerChannel, Pairs: currency.Pairs{wsTestPair, wsTestDOGEPair}}},
			{name: "a pair's trades", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: subscription.AllTradesChannel, Pairs: currency.Pairs{wsTestPair}}},
			{name: "a pair's trades by Kraken's name", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: wsChannelTrade, Pairs: currency.Pairs{wsTestPair}}},
			{name: "my orders naming a pair", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: subscription.MyOrdersChannel, Pairs: currency.Pairs{wsTestPair}}, futuresStream: true},
			{name: "my trades naming a pair", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: subscription.MyTradesChannel, Pairs: currency.Pairs{wsTestPair}}, futuresStream: true},
			{name: "my wallet naming a pair", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: subscription.MyWalletChannel, Pairs: currency.Pairs{wsTestPair}}, futuresStream: true},
			{name: "open orders by Kraken's name naming a pair", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: wsFuturesFeedOpenOrders, Pairs: currency.Pairs{wsTestPair}}, futuresStream: true},
			{name: "a heartbeat naming a pair", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: wsFuturesFeedHeartbeat, Pairs: currency.Pairs{wsTestPair}}, futuresStream: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newTestExchange(t)
				configured := tc.sub.Clone()
				ex.Features.Subscriptions = subscription.List{tc.sub}
				subs, err := ex.generateSubscriptions()
				require.NoErrorf(t, err, "generateSubscriptions must not error for %s for all assets", tc.name)
				assets := map[asset.Item]bool{}
				for _, s := range subs {
					assets[s.Asset] = true
				}
				assert.Truef(t, assets[asset.Spot], "generateSubscriptions should subscribe spot to %s for all assets", tc.name)
				assert.Equalf(t, tc.futuresStream, assets[asset.Futures], "generateSubscriptions should subscribe futures to %s for all assets only if it streams it", tc.name)
				assert.Equalf(t, configured.Asset, tc.sub.Asset, "generateSubscriptions should leave the configured subscription for %s as it was", tc.name)
			})
		}

		t.Run("several subscriptions", func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			ex.Features.Subscriptions = subscription.List{
				{Enabled: true, Asset: asset.All, Channel: subscription.CandlesChannel, Interval: kline.OneMin},
				{Enabled: true, Asset: asset.All, Channel: subscription.TickerChannel},
				{Enabled: true, Asset: asset.All, Channel: subscription.OrderbookChannel, Levels: 100},
			}
			subs, err := ex.generateSubscriptions()
			require.NoError(t, err, "generateSubscriptions must not error for several subscriptions for all assets")
			testsubs.EqualLists(t, subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, QualifiedChannel: wsChannelOHLC, Interval: kline.OneMin, Pairs: currency.Pairs{wsTestPair}},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Pairs: currency.Pairs{wsTestPair}},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel, QualifiedChannel: wsFuturesFeedTicker, Pairs: currency.Pairs{futuresTestPair}},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Levels: 100, Pairs: currency.Pairs{wsTestPair}},
			}, subs)
		})

		ex := newTestExchange(t)
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Interval: kline.OneMin}}
		_, err := ex.generateSubscriptions()
		assert.ErrorIs(t, err, errFuturesUnsupportedFeed, "generateSubscriptions should refuse a futures subscription to a feed Kraken does not stream")

		ex = newTestExchange(t)
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Channel: subscription.CandlesChannel, Interval: kline.OneMin}}
		subs, err := ex.generateSubscriptions()
		require.NoError(t, err, "generateSubscriptions must not error for candles without an asset")
		require.Len(t, subs, 1, "generateSubscriptions must subscribe candles without an asset once")
		assert.Equal(t, asset.Empty, subs[0].Asset, "generateSubscriptions should leave a subscription without an asset as it is")

		ex = newTestExchange(t)
		require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Spot, false), "SetAssetEnabled must not error")
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Asset: asset.All, Channel: subscription.OrderbookChannel}}
		subs, err = ex.generateSubscriptions()
		require.NoError(t, err, "generateSubscriptions must not error for an order book without a depth for all assets")
		require.Len(t, subs, 1, "generateSubscriptions must subscribe an enabled asset that streams an order book without a depth")
		assert.Equal(t, asset.Futures, subs[0].Asset, "generateSubscriptions should subscribe futures to an order book without a depth for all assets")

		ex.Features.Subscriptions = subscription.List{{Enabled: true, Asset: asset.All, Channel: subscription.CandlesChannel, Interval: kline.OneMin}}
		subs, err = ex.generateSubscriptions()
		require.NoError(t, err, "generateSubscriptions must not error for candles for all assets with spot disabled")
		assert.Empty(t, subs, "generateSubscriptions should subscribe nothing to candles for all assets with spot disabled")
	})
}

func TestGeneratePublicSubscriptions(t *testing.T) {
	t.Parallel()
	t.Run("public spot subscriptions alone", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		useTestCredentials(ex)
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Asset: asset.All, Channel: subscription.TickerChannel},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.AllOrdersChannel, Levels: 10},
			{Enabled: true, Channel: subscription.MyOrdersChannel, Authenticated: true},
			{Enabled: true, Asset: asset.Futures, Channel: subscription.OrderbookChannel},
		}
		subs, err := ex.generatePublicSubscriptions(t.Context())
		require.NoError(t, err, "generatePublicSubscriptions must not error")
		testsubs.EqualLists(t, subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Pairs: currency.Pairs{wsTestPair}}}, subs)
		for _, s := range subs {
			assert.Truef(t, s.Enabled, "generatePublicSubscriptions should keep %s enabled", s)
		}
	})
	t.Run("candles and an order book at any interval and depth", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Interval: kline.FiveMin},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Levels: 25},
		}
		subs, err := ex.generatePublicSubscriptions(t.Context())
		require.NoError(t, err, "generatePublicSubscriptions must not error")
		testsubs.EqualLists(t, subscription.List{
			{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, QualifiedChannel: wsChannelOHLC, Interval: kline.FiveMin, Pairs: currency.Pairs{wsTestPair}},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Levels: 25, Pairs: currency.Pairs{wsTestPair}},
		}, subs)
		for _, s := range subs {
			assert.Truef(t, s.Enabled, "generatePublicSubscriptions should keep %s enabled", s)
		}
	})
	t.Run("candles at each interval over an hour", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		ex.Features.Subscriptions = subscription.List{}
		intervals := []kline.Interval{kline.FourHour, kline.OneDay, kline.OneWeek, kline.FifteenDay}
		exp := make(subscription.List, 0, len(intervals))
		for _, i := range intervals {
			ex.Features.Subscriptions = append(ex.Features.Subscriptions, &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Interval: i})
			exp = append(exp, &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, QualifiedChannel: wsChannelOHLC, Interval: i, Pairs: currency.Pairs{wsTestPair}})
		}
		subs, err := ex.generatePublicSubscriptions(t.Context())
		require.NoError(t, err, "generatePublicSubscriptions must not error")
		testsubs.EqualLists(t, exp, subs)
	})
	t.Run("a public feed of no asset beside a ticker of two pairs", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Channel: wsChannelInstrument},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel, Pairs: currency.Pairs{wsTestPair, wsTestDOGEPair}},
		}
		subs, err := ex.generatePublicSubscriptions(t.Context())
		require.NoError(t, err, "generatePublicSubscriptions must not error")
		testsubs.EqualLists(t, subscription.List{
			{Enabled: true, Channel: wsChannelInstrument, QualifiedChannel: wsChannelInstrument},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Pairs: currency.Pairs{wsTestPair}},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Pairs: currency.Pairs{wsTestDOGEPair}},
		}, subs)
	})
	for _, tc := range []struct {
		name string
		sub  *subscription.Subscription
	}{
		{"a level 3 order book", &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.AllOrdersChannel, Levels: 10}},
		{"a level 3 order book named by its channel", &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: wsChannelLevel3, Levels: 10}},
		{"a futures feed without products", &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.HeartbeatChannel}},
		{"a futures feed qualified when configured, without products", &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.HeartbeatChannel, QualifiedChannel: wsFuturesFeedHeartbeat}},
		{"a futures feed of products", &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.OrderbookChannel}},
		{"an account feed", &subscription.Subscription{Enabled: true, Channel: subscription.MyOrdersChannel, Authenticated: true}},
		{"a balances feed", &subscription.Subscription{Enabled: true, Channel: subscription.MyWalletChannel, Authenticated: true}},
	} {
		t.Run(tc.name+" left to another connection", func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			useTestCredentials(ex)
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			tickers := &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel}
			if tc.sub.QualifiedChannel != "" { // ExpandTemplates refuses a list which mixes templates with qualified subscriptions
				tickers.QualifiedChannel, tickers.Pairs = wsChannelTicker, currency.Pairs{wsTestPair}
			}
			ex.Features.Subscriptions = subscription.List{tickers, tc.sub}
			subs, err := ex.generatePublicSubscriptions(t.Context())
			require.NoError(t, err, "generatePublicSubscriptions must not error")
			testsubs.EqualLists(t, subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Pairs: currency.Pairs{wsTestPair}}}, subs)
		})
	}
	for _, tc := range []struct {
		name string
		subs subscription.List
		err  error
	}{
		{"an order book 7 deep", subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Levels: 7}}, errInvalidDepth},
		{"ten minute candles", subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Interval: kline.TenMin}}, kline.ErrUnsupportedInterval},
		{"order books of a pair at two depths", subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Levels: 10}, {Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Levels: 25}}, subscription.ErrExclusiveSubscription},
		{"futures candles", subscription.List{{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel}}, errFuturesUnsupportedFeed},
		{"a futures order book 10 deep", subscription.List{{Enabled: true, Asset: asset.Futures, Channel: subscription.OrderbookChannel, Levels: 10}}, errFuturesOrderbookLevels},
	} {
		t.Run(tc.name+" failing validation", func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			ex.Features.Subscriptions = tc.subs
			subs, err := ex.generatePublicSubscriptions(t.Context())
			assert.ErrorIs(t, err, tc.err, "generatePublicSubscriptions should return the error generating the subscriptions")
			assert.Nil(t, subs, "generatePublicSubscriptions should return no subscriptions with an error")
		})
	}
}

func TestDefaultSubscriptions(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	// Kraken's config migration turns the previous default subscriptions into the defaults the config fixture holds
	testsubs.EqualLists(t, defaultSubscriptions.Clone(), ex.Config.Features.Subscriptions.Clone())
	// EqualLists leaves out whether a subscription is enabled or authenticated, which the migration matches saved
	// defaults on
	type savedDefault struct {
		channel                string
		asset                  asset.Item
		enabled, authenticated bool
	}
	defaults := make([]savedDefault, 0, len(defaultSubscriptions))
	saved := make([]savedDefault, 0, len(ex.Config.Features.Subscriptions))
	for _, s := range defaultSubscriptions {
		defaults = append(defaults, savedDefault{s.Channel, s.Asset, s.Enabled, s.Authenticated})
	}
	for _, s := range ex.Config.Features.Subscriptions {
		saved = append(saved, savedDefault{s.Channel, s.Asset, s.Enabled, s.Authenticated})
	}
	assert.ElementsMatch(t, defaults, saved, "the configured subscriptions should match the defaults by channel, asset, enabled and authenticated state")
	useTestCredentials(ex)
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	type feed struct {
		asset   asset.Item
		channel string
	}
	got := make(map[feed]bool)
	var all subscription.List
	for name, generate := range map[string]func(context.Context) (subscription.List, error){
		"generatePublicSubscriptions":  ex.generatePublicSubscriptions,
		"generatePrivateSubscriptions": ex.generatePrivateSubscriptions,
		"generateLevel3Subscriptions":  ex.generateLevel3Subscriptions,
		"generateFuturesSubscriptions": ex.generateFuturesSubscriptions,
	} {
		subs, err := generate(t.Context())
		require.NoErrorf(t, err, "%s must not error", name)
		for _, s := range subs {
			got[feed{s.Asset, s.QualifiedChannel}] = true
		}
		all = append(all, subs...)
	}
	assert.NoError(t, ex.ValidateSubscriptions(all), "the default subscriptions should be valid together")
	exp := map[feed]bool{
		{asset.Spot, wsChannelTicker}:            true,
		{asset.Spot, wsChannelTrade}:             true,
		{asset.Spot, wsChannelOHLC}:              true,
		{asset.Spot, wsChannelBook}:              true,
		{asset.Empty, wsChannelExecutions}:       true,
		{asset.Futures, wsFuturesFeedTicker}:     true,
		{asset.Futures, wsFuturesFeedTrade}:      true,
		{asset.Futures, wsFuturesFeedBook}:       true,
		{asset.Futures, wsFuturesFeedOpenOrders}: true,
		{asset.Futures, wsFuturesFeedFills}:      true,
		// The futures balances feed alone reports whether the multi-collateral wallet is the unified wallet
		{asset.Futures, wsFuturesFeedBalances}: true,
	}
	assert.Equal(t, exp, got, "the default subscriptions should cover the spot and futures market and account feeds")
}

func TestGeneratePrivateSubscriptions(t *testing.T) {
	t.Parallel()
	myOrders := &subscription.Subscription{Enabled: true, Channel: subscription.MyOrdersChannel, Authenticated: true}
	myTrades := &subscription.Subscription{Enabled: true, Channel: subscription.MyTradesChannel, Authenticated: true}
	myWallet := &subscription.Subscription{Enabled: true, Channel: subscription.MyWalletChannel, Authenticated: true}
	executions := func(channel string, snapOrders, snapTrades bool) *subscription.Subscription {
		return &subscription.Subscription{
			Enabled:          true,
			Channel:          channel,
			Authenticated:    true,
			QualifiedChannel: wsChannelExecutions,
			Params:           map[string]any{"snap_orders": snapOrders, "snap_trades": snapTrades},
		}
	}
	balances := &subscription.Subscription{Enabled: true, Channel: subscription.MyWalletChannel, Authenticated: true, QualifiedChannel: wsChannelBalances}
	ofAsset := func(s *subscription.Subscription, a asset.Item) *subscription.Subscription {
		s = s.Clone()
		s.Asset = a
		return s
	}
	for _, tc := range []struct {
		name string
		subs subscription.List
		exp  subscription.List
	}{
		{"my trades, my orders and my wallet for spot", subscription.List{ofAsset(myTrades, asset.Spot), ofAsset(myOrders, asset.Spot), ofAsset(myWallet, asset.Spot)}, subscription.List{ofAsset(executions(subscription.MyOrdersChannel, true, true), asset.Spot), ofAsset(balances, asset.Spot)}},
		{"my trades, my orders and my wallet for all assets", subscription.List{ofAsset(myTrades, asset.All), ofAsset(myOrders, asset.All), ofAsset(myWallet, asset.All)}, subscription.List{ofAsset(executions(subscription.MyOrdersChannel, true, true), asset.Spot), ofAsset(balances, asset.Spot)}},
		{"my orders and my wallet for a pair", subscription.List{{Enabled: true, Channel: subscription.MyOrdersChannel, Authenticated: true, Pairs: currency.Pairs{wsTestPair}}, {Enabled: true, Channel: subscription.MyWalletChannel, Authenticated: true, Pairs: currency.Pairs{wsTestPair}}}, subscription.List{executions(subscription.MyOrdersChannel, true, false), balances.Clone()}},
		{"my orders", subscription.List{myOrders}, subscription.List{executions(subscription.MyOrdersChannel, true, false)}},
		{"my trades", subscription.List{myTrades}, subscription.List{executions(subscription.MyTradesChannel, false, true)}},
		{"my trades, my orders and my wallet", subscription.List{myTrades, myOrders, myWallet}, subscription.List{executions(subscription.MyOrdersChannel, true, true), balances}},
		{"my wallet before my orders", subscription.List{myWallet, myOrders}, subscription.List{balances.Clone(), executions(subscription.MyOrdersChannel, true, false)}},
		{"my orders beside a level 3 order book marked authenticated", subscription.List{myOrders, {Enabled: true, Asset: asset.Spot, Channel: subscription.AllOrdersChannel, Levels: 10, Pairs: currency.Pairs{wsTestDOGEPair}, Authenticated: true}}, subscription.List{executions(subscription.MyOrdersChannel, true, false)}},
		{"my orders beside a level 3 order book under Kraken's channel name", subscription.List{myOrders, {Enabled: true, Asset: asset.Spot, Channel: wsChannelLevel3, Levels: 10, Pairs: currency.Pairs{wsTestDOGEPair}, Authenticated: true}}, subscription.List{executions(subscription.MyOrdersChannel, true, false)}},
		{"public only", subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel}}, subscription.List{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			useTestCredentials(ex)
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			ex.Features.Subscriptions = tc.subs.Clone()
			got, err := ex.generatePrivateSubscriptions(t.Context())
			require.NoError(t, err, "generatePrivateSubscriptions must not error")
			testsubs.EqualLists(t, tc.exp, got)
			for _, s := range got {
				assert.Emptyf(t, s.Pairs, "generatePrivateSubscriptions should give the %s subscription no pairs", s.Channel)
			}
			for _, s := range ex.Features.Subscriptions {
				assert.Nilf(t, s.Params, "generatePrivateSubscriptions should not change the configured %s subscription", s.Channel)
			}
		})
	}

	for _, tc := range []struct {
		name       string
		configured subscription.List
		exp        subscription.List
	}{
		{"context credentials", subscription.List{myTrades, myOrders, myWallet}, subscription.List{executions(subscription.MyOrdersChannel, true, true), balances}},
		{"context credentials for Kraken's channel name", subscription.List{{Enabled: true, Channel: wsChannelBalances, Authenticated: true}}, subscription.List{{Enabled: true, Channel: wsChannelBalances, Authenticated: true, QualifiedChannel: wsChannelBalances}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			ex.SetCredentials(nil)
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			ex.Features.Subscriptions = tc.configured.Clone()
			got, err := ex.generatePrivateSubscriptions(t.Context())
			require.NoError(t, err, "generatePrivateSubscriptions must not error without credentials")
			assert.Empty(t, got, "generatePrivateSubscriptions should return nothing without credentials")
			ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "test-key", Secret: testSecret})
			got, err = ex.generatePrivateSubscriptions(ctx)
			require.NoError(t, err, "generatePrivateSubscriptions must not error with context credentials")
			assert.Len(t, got, len(tc.exp), "generatePrivateSubscriptions should generate each subscription once")
			testsubs.EqualLists(t, tc.exp.Clone(), got)
			for _, s := range got {
				assert.Truef(t, s.Authenticated, "generatePrivateSubscriptions should keep the %s subscription authenticated", s.QualifiedChannel)
			}
			useTestCredentials(ex)
			invalid := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "test-key", Secret: "not base64"})
			got, err = ex.generatePrivateSubscriptions(invalid)
			require.NoError(t, err, "generatePrivateSubscriptions must not error with invalid context credentials")
			assert.Empty(t, got, "generatePrivateSubscriptions should return nothing for invalid context credentials, even with valid stored ones")
		})
	}

	ex := newTestExchange(t)
	useTestCredentials(ex)
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	ex.Features.Subscriptions = subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Levels: 5}}
	_, err := ex.generatePrivateSubscriptions(t.Context())
	assert.ErrorIs(t, err, errInvalidDepth, "generatePrivateSubscriptions should return an error from generating the subscriptions")
}

func TestValidateSubscriptions(t *testing.T) {
	t.Parallel()
	book := func(levels int, pairs ...currency.Pair) *subscription.Subscription {
		return &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Asset: asset.Spot, Levels: levels, Pairs: pairs}
	}
	ohlc := func(interval kline.Interval) *subscription.Subscription {
		return &subscription.Subscription{Channel: subscription.CandlesChannel, QualifiedChannel: wsChannelOHLC, Asset: asset.Spot, Interval: interval, Pairs: currency.Pairs{wsTestPair}}
	}
	tickerSub := &subscription.Subscription{Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Asset: asset.Spot, Pairs: currency.Pairs{wsTestPair}}
	assert.NoError(t, e.ValidateSubscriptions(subscription.List{tickerSub, book(1000, wsTestPair), book(1000, wsTestPair), book(10, wsTestDOGEPair), ohlc(kline.OneMin), ohlc(kline.FifteenDay)}), "ValidateSubscriptions should accept the depths and intervals Kraken streams")
	// The cases share e and run in turn, so the checks after them also catch a rejected depth leaving state behind
	for _, depth := range []int{0, 20, 2000} {
		t.Run("depth "+strconv.Itoa(depth), func(t *testing.T) {
			assert.ErrorIsf(t, e.ValidateSubscriptions(subscription.List{book(depth, wsTestPair)}), errInvalidDepth, "ValidateSubscriptions should reject a depth of %d", depth)
		})
	}
	assert.ErrorIs(t, e.ValidateSubscriptions(subscription.List{book(10, wsTestPair), book(100, wsTestPair)}), subscription.ErrExclusiveSubscription, "ValidateSubscriptions should reject a pair subscribed to at two depths")
	level3 := func(levels int, pairs ...currency.Pair) *subscription.Subscription {
		return &subscription.Subscription{Channel: subscription.AllOrdersChannel, QualifiedChannel: wsChannelLevel3, Asset: asset.Spot, Levels: levels, Pairs: pairs}
	}
	assert.NoError(t, e.ValidateSubscriptions(subscription.List{level3(10, wsTestPair), level3(10, wsTestPair), level3(100, wsTestDOGEPair), book(10, currency.NewPairWithDelimiter("ETH", "USD", "_"))}), "ValidateSubscriptions should accept the level 3 depths Kraken streams")
	// In turn too, so the level 3 checks after them catch the same
	for _, depth := range []int{0, 25, 500} {
		t.Run("level 3 depth "+strconv.Itoa(depth), func(t *testing.T) {
			assert.ErrorIsf(t, e.ValidateSubscriptions(subscription.List{level3(depth, wsTestPair)}), errInvalidDepth, "ValidateSubscriptions should reject a level 3 depth of %d", depth)
		})
	}
	assert.ErrorIs(t, e.ValidateSubscriptions(subscription.List{level3(10, wsTestPair), level3(100, wsTestPair)}), subscription.ErrExclusiveSubscription, "ValidateSubscriptions should reject a pair's level 3 order book subscribed to at two depths")
	assert.ErrorIs(t, e.ValidateSubscriptions(subscription.List{book(10, wsTestPair), level3(10, wsTestPair)}), subscription.ErrExclusiveSubscription, "ValidateSubscriptions should reject a pair's level 2 and level 3 order books, which share one book")
	for _, interval := range []kline.Interval{0, kline.ThirtySecond, kline.OneMin + kline.Interval(time.Nanosecond), kline.Interval(90 * time.Second), kline.ThreeMin, kline.TwoWeek} {
		t.Run("interval "+interval.Short(), func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, e.ValidateSubscriptions(subscription.List{ohlc(interval)}), kline.ErrUnsupportedInterval, "ValidateSubscriptions should reject an interval of %s", interval)
		})
	}
}

func TestGroupSubscriptions(t *testing.T) {
	t.Parallel()
	ethUSD := currency.NewPairWithDelimiter("ETH", "USD", "_")
	tickerXBT := &subscription.Subscription{QualifiedChannel: wsChannelTicker, Pairs: currency.Pairs{wsTestPair}}
	tickerETH := &subscription.Subscription{QualifiedChannel: wsChannelTicker, Pairs: currency.Pairs{ethUSD}}
	book10 := &subscription.Subscription{QualifiedChannel: wsChannelBook, Levels: 10, Pairs: currency.Pairs{wsTestPair}}
	book100 := &subscription.Subscription{QualifiedChannel: wsChannelBook, Levels: 100, Pairs: currency.Pairs{ethUSD}}
	ohlc1 := &subscription.Subscription{QualifiedChannel: wsChannelOHLC, Interval: kline.OneMin, Pairs: currency.Pairs{wsTestPair}}
	ohlc5 := &subscription.Subscription{QualifiedChannel: wsChannelOHLC, Interval: kline.FiveMin, Pairs: currency.Pairs{wsTestPair}}
	executions := &subscription.Subscription{QualifiedChannel: wsChannelExecutions}
	balances := &subscription.Subscription{QualifiedChannel: wsChannelBalances}
	instruments := &subscription.Subscription{QualifiedChannel: wsChannelInstrument}
	instrumentsAgain := &subscription.Subscription{QualifiedChannel: wsChannelInstrument}
	got := groupSubscriptions(subscription.List{tickerXBT, book10, tickerETH, book100, ohlc1, ohlc5, executions, balances, instruments, instrumentsAgain})
	exp := []subscription.List{{tickerXBT, tickerETH}, {book10}, {book100}, {ohlc1}, {ohlc5}, {executions}, {balances}, {instruments}, {instrumentsAgain}}
	assert.Equal(t, exp, got, "groupSubscriptions should group only subscriptions that differ by pair, keeping their order")
}

func callReturned(call chan struct{}) bool {
	select {
	case <-call:
		return true
	default:
		return false
	}
}

// testSubscribeCall checks that a subscribe call taking two requests, the first for an order book, is recorded as the
// book's last call and as in progress until it returns err. answering is the hook of the mock server the connection
// reaches
func testSubscribeCall(t *testing.T, ex *Exchange, conn websocket.Connection, answering *func(), subscribe func(context.Context, websocket.Connection, subscription.List) error, subs subscription.List, err error) {
	t.Helper()
	lastCall := func() chan struct{} { return ex.lastBookCall(subs[0].Pairs[0], subs[0].Asset) }
	var calls []chan struct{}
	*answering = func() {
		call := lastCall()
		assert.NotNil(t, call, "the call should be recorded while Kraken answers")
		assert.False(t, callReturned(call), "the call should be in progress while Kraken answers")
		calls = append(calls, call)
	}
	require.ErrorIs(t, subscribe(t.Context(), conn, subs), err, "the call must return the expected error")
	require.Len(t, calls, 2, "the call must make two requests")
	assert.Equal(t, calls[0], calls[1], "both requests should be recorded as one call")
	assert.Equal(t, calls[0], lastCall(), "the call should still be recorded once it returns")
	assert.True(t, callReturned(calls[0]), "the call should not be in progress once it returns")
}

// testRequestUnanswered checks the error send, which subscribes or unsubscribes a connection, returns for a request that
// ends without Kraken's reply
func testRequestUnanswered(t *testing.T, send func(*Exchange, context.Context, websocket.Connection, subscription.List) error) {
	t.Helper()
	for _, tc := range []struct {
		name               string
		conn               websocket.Connection
		cancelled, expired bool
		err                error
	}{
		{name: "a cancelled request", conn: new(immediateSubscriptionConnection), cancelled: true, err: context.Canceled},
		{name: "a request whose deadline has passed", conn: new(immediateSubscriptionConnection), expired: true, err: context.DeadlineExceeded},
		{name: "a request Kraken does not answer in time", conn: new(timedOutConnection), err: websocket.ErrSignatureTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			if tc.expired {
				ctx, cancel = context.WithDeadline(ctx, time.Now().Add(-time.Second))
				defer cancel()
			}
			s := &subscription.Subscription{Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Asset: asset.Spot, Pairs: currency.Pairs{wsTestPair}}
			assert.ErrorIsf(t, send(newTestExchange(t), ctx, tc.conn, subscription.List{s}), tc.err, "send should return the error of %s", tc.name)
		})
	}
}

// testTickersOverTwoRequests checks that send, which subscribes or unsubscribes a connection with method, asks for the
// tickers a request cannot hold in another
func testTickersOverTwoRequests(t *testing.T, method string, send func(*Exchange, context.Context, websocket.Connection, subscription.List) error) {
	t.Helper()
	t.Run("more tickers than a request holds", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			server := new(mockSubscriptionServer)
			ex := newTestExchange(t)
			seedTestAssetNames(ex)
			conn := useBubbleWebsocket(t, ex, wsPublicConnection, server.handle)
			pairs, err := ex.GetAvailablePairs(asset.Spot)
			require.NoError(t, err, "GetAvailablePairs must not error")
			require.Greater(t, len(pairs), wsSubscriptionRequestLimit, "the test exchange must hold more spot pairs than a request holds")
			subs := make(subscription.List, wsSubscriptionRequestLimit+1)
			symbols := make([]string, len(subs))
			for i := range subs {
				subs[i] = &subscription.Subscription{Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Asset: asset.Spot, Pairs: currency.Pairs{pairs[i]}}
				symbols[i] = ex.displaySymbol(pairs[i])
			}
			if method == wsMethodUnsubscribe {
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, subs...), "AddSuccessfulSubscriptions must not error")
			}
			require.NoError(t, send(ex, t.Context(), conn, subs), "send must not error")
			sent := server.takeRequests()
			requested := make([][]string, len(sent))
			for i, r := range sent {
				var req struct {
					Method string               `json:"method"`
					Params wsSubscriptionParams `json:"params"`
				}
				require.NoError(t, json.Unmarshal([]byte(r), &req), "Unmarshal must not error")
				assert.Equalf(t, method, req.Method, "send should %s", method)
				requested[i] = req.Params.Symbols
			}
			assert.Equal(t, [][]string{symbols[:wsSubscriptionRequestLimit], symbols[wsSubscriptionRequestLimit:]}, requested, "send should request the tickers a request cannot hold in another")
			for _, s := range subs {
				assert.Equalf(t, method == wsMethodSubscribe, ex.Websocket.GetSubscription(s) != nil, "the %s ticker should be held only once subscribed", s.Pairs)
			}
		})
	})
}

func TestSubscribeForConnection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		rejected map[string]string
		err      error
	}{
		{"a call in progress", nil, nil},
		{"a call in progress that Kraken refuses", map[string]string{"BTC/USD": "Currency pair not supported BTC/USD"}, errAPIResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := &mockSubscriptionServer{rejected: tc.rejected}
			ex, conn := newSubscriptionTestExchange(t, server)
			testSubscribeCall(t, ex, conn, &server.answering, ex.subscribeForConnection, subscription.List{
				{Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Asset: asset.Spot, Levels: 10, Pairs: currency.Pairs{wsTestPair}},
				{Channel: subscription.AllTradesChannel, QualifiedChannel: wsChannelTrade, Asset: asset.Spot, Pairs: currency.Pairs{wsTestPair}},
			}, tc.err)
		})
	}
	t.Run("a rejected subscription", func(t *testing.T) {
		t.Parallel()
		server := &mockSubscriptionServer{rejected: map[string]string{"DOGE/USD": "Currency pair not supported DOGE/USD"}}
		ex, conn := newSubscriptionTestExchange(t, server)
		accepted := &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Asset: asset.Spot, Levels: 10, Pairs: currency.Pairs{wsTestPair}}
		rejected := &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Asset: asset.Spot, Levels: 10, Pairs: currency.Pairs{wsTestDOGEPair}}
		err := ex.subscribeForConnection(t.Context(), conn, subscription.List{accepted, rejected})
		require.ErrorIs(t, err, errAPIResponse, "a rejected subscription must error")
		assert.ErrorContains(t, err, "Currency pair not supported DOGE/USD", "the error should carry Kraken's reason")
		assertRequests(t, []string{`{"method":"subscribe","params":{"channel":"book","symbol":["BTC/USD","DOGE/USD"],"depth":10}}`}, server.takeRequests())
		assert.NotNil(t, ex.Websocket.GetSubscription(accepted), "the accepted subscription should be stored")
		assert.Nil(t, ex.Websocket.GetSubscription(rejected), "the rejected subscription should not be stored")
		assert.NotEqual(t, subscription.SubscribedState, rejected.State(), "the rejected subscription should not be marked subscribed")
		_, ok := ex.bookDepth(wsTestPair)
		assert.True(t, ok, "the accepted subscription's order book depth should be recorded")
		_, ok = ex.bookDepth(wsTestDOGEPair)
		assert.True(t, ok, "the rejected subscription's order book depth should be kept, as another call can hold the book")
	})
	t.Run("a reply for a symbol not requested", func(t *testing.T) {
		t.Parallel()
		ex, conn := newSubscriptionTestExchange(t, &mockSubscriptionServer{unexpected: true})
		s := &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Asset: asset.Spot, Levels: 10, Pairs: currency.Pairs{wsTestPair}}
		err := ex.subscribeForConnection(t.Context(), conn, subscription.List{s})
		assert.ErrorIs(t, err, errUnexpectedSubscriptionReply, "a reply for a symbol not requested should error")
		assert.ErrorContains(t, err, "MOON/USD", "the error should carry the reply")
		assert.Nil(t, ex.Websocket.GetSubscription(s), "the subscription should not be stored")
		_, ok := ex.bookDepth(wsTestPair)
		assert.True(t, ok, "the failed subscription's order book depth should be kept, as another call can hold the book")
	})
	t.Run("a subscription without a reply", func(t *testing.T) {
		t.Parallel()
		ex, conn := newSubscriptionTestExchange(t, &mockSubscriptionServer{repeated: true})
		first := &subscription.Subscription{Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Asset: asset.Spot, Pairs: currency.Pairs{wsTestPair}}
		second := &subscription.Subscription{Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Asset: asset.Spot, Pairs: currency.Pairs{wsTestDOGEPair}}
		err := ex.subscribeForConnection(t.Context(), conn, subscription.List{first, second})
		assert.ErrorIs(t, err, errSubscriptionResponseMissing, "a subscription without a reply should error")
		assert.NotNil(t, ex.Websocket.GetSubscription(first), "the acknowledged subscription should be stored")
		assert.Nil(t, ex.Websocket.GetSubscription(second), "the unacknowledged subscription should not be stored")
	})
	t.Run("a failed token request", func(t *testing.T) {
		t.Parallel()
		server := new(mockSubscriptionServer)
		ex, conn := newTokenlessPrivateSubscriptionTestExchange(t, server)
		s := &subscription.Subscription{Channel: subscription.MyOrdersChannel, QualifiedChannel: wsChannelExecutions, Authenticated: true}
		err := ex.subscribeForConnection(t.Context(), conn, subscription.List{s})
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "a token request failing should fail the subscription")
		assert.Empty(t, server.takeRequests(), "no subscription should be sent without a token")
	})
	testRequestUnanswered(t, (*Exchange).subscribeForConnection)
	t.Run("a level 3 order book", func(t *testing.T) {
		t.Parallel()
		server := new(mockSubscriptionServer)
		ex := newHTTPTestExchange(t, serveWebsocketToken(t))
		seedTestAssetNames(ex)
		useTestCredentials(ex)
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.AllOrdersChannel, Levels: 100}}
		useTestWebsocket(t, ex, newMockWebsocketURL(t, server.handle), wsLevel3Connection)
		require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must subscribe without error")
		s := &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.AllOrdersChannel, QualifiedChannel: wsChannelLevel3, Levels: 100, Pairs: currency.Pairs{wsTestPair}}
		// EqualLists rekeys the subscriptions it compares, which would orphan the stored ones from their store entries
		testsubs.EqualLists(t, subscription.List{s}, ex.Websocket.GetSubscriptions().Clone())
		// The level3 channel takes a token, which a new connection's subscription refreshes
		assertRequests(t, []string{`{"method":"subscribe","params":{"channel":"level3","symbol":["BTC/USD"],"depth":100,"token":"` + wsTestToken + `"}}`}, server.takeRequests())
		depth, ok := ex.bookDepth(wsTestPair)
		require.True(t, ok, "subscribing must record the level 3 order book depth")
		assert.Equal(t, 100, depth, "the recorded depth should be the subscribed one")

		conn, err := ex.Websocket.GetConnection(wsLevel3Connection)
		require.NoError(t, err, "GetConnection must not error")
		stored := ex.Websocket.GetSubscription(s)
		require.NotNil(t, stored, "the manager must hold the subscription")
		// A snapshot failing its checksum resubscribes the book for a new one
		badSnapshot := `{"channel":"level3","type":"snapshot","data":[{"symbol":"BTC/USD","checksum":1,"bids":[],"asks":[],"timestamp":"2024-01-08T12:26:45.110524116Z"}]}`
		require.ErrorIs(t, ex.wsHandleData(t.Context(), conn, []byte(badSnapshot)), errChecksumMismatch, "a snapshot failing its checksum must error")
		exp := []string{
			`{"method":"unsubscribe","params":{"channel":"level3","symbol":["BTC/USD"],"depth":100,"token":"` + wsTestToken + `"}}`,
			`{"method":"subscribe","params":{"channel":"level3","symbol":["BTC/USD"],"depth":100,"token":"` + wsTestToken + `"}}`,
		}
		requireResubscribed(t, ex, server, stored, exp)
		assert.Same(t, stored, ex.Websocket.GetSubscription(s), "the book should be subscribed again as it was configured")

		ex.level3BooksMu.Lock()
		ex.level3Books = map[key.PairAsset]*level3Book{{Base: wsTestPair.Base.Item, Quote: wsTestPair.Quote.Item, Asset: asset.Spot}: {}}
		ex.level3BooksMu.Unlock()
		require.NoError(t, ex.Websocket.UnsubscribeChannels(t.Context(), conn, ex.Websocket.GetSubscriptions()), "UnsubscribeChannels must not error")
		assertRequests(t, []string{`{"method":"unsubscribe","params":{"channel":"level3","symbol":["BTC/USD"],"depth":100,"token":"` + wsTestToken + `"}}`}, server.takeRequests())
		_, ok = ex.bookDepth(wsTestPair)
		assert.False(t, ok, "unsubscribing should forget the depth")
		ex.level3BooksMu.Lock()
		assert.Empty(t, ex.level3Books, "unsubscribing should forget the level 3 order book")
		ex.level3BooksMu.Unlock()
	})

	for _, tc := range []struct {
		name          string
		rejectedFirst bool
	}{
		{"a rejection kept beside a later request's success", true},
		{"a rejection kept after an earlier request's success", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := &mockSubscriptionServer{rejected: map[string]string{"DOGE/USD": "Currency pair not supported DOGE/USD"}}
			ex, conn := newSubscriptionTestExchange(t, server)
			rejected := &subscription.Subscription{Channel: subscription.AllTradesChannel, QualifiedChannel: wsChannelTrade, Asset: asset.Spot, Pairs: currency.Pairs{wsTestDOGEPair}}
			accepted := &subscription.Subscription{Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Asset: asset.Spot, Pairs: currency.Pairs{wsTestPair}}
			subs := subscription.List{rejected, accepted}
			if !tc.rejectedFirst {
				subs = subscription.List{accepted, rejected}
			}
			err := ex.subscribeForConnection(t.Context(), conn, subs)
			require.ErrorIs(t, err, errAPIResponse, "a rejection must error whatever another request's reply")
			assert.ErrorContains(t, err, "Currency pair not supported DOGE/USD", "the error should carry Kraken's reason")
			assertRequests(t, []string{
				`{"method":"subscribe","params":{"channel":"trade","symbol":["DOGE/USD"]}}`,
				`{"method":"subscribe","params":{"channel":"ticker","symbol":["BTC/USD"]}}`,
			}, server.takeRequests())
			assert.Nil(t, ex.Websocket.GetSubscription(rejected), "the rejected subscription should not be stored")
			assert.NotNil(t, ex.Websocket.GetSubscription(accepted), "the accepted subscription should be stored")
		})
	}
	t.Run("five minute candles", func(t *testing.T) {
		t.Parallel()
		server := new(mockSubscriptionServer)
		ex, conn := newSubscriptionTestExchange(t, server)
		s := &subscription.Subscription{Channel: subscription.CandlesChannel, QualifiedChannel: wsChannelOHLC, Asset: asset.Spot, Interval: kline.FiveMin, Pairs: currency.Pairs{wsTestPair}}
		require.NoError(t, ex.subscribeForConnection(t.Context(), conn, subscription.List{s}), "subscribeForConnection must not error")
		assertRequests(t, []string{`{"method":"subscribe","params":{"channel":"ohlc","symbol":["BTC/USD"],"interval":5}}`}, server.takeRequests())
		assert.NotNil(t, ex.Websocket.GetSubscription(s), "the subscription should be stored")
	})
	t.Run("the balances channel", func(t *testing.T) {
		t.Parallel()
		server := new(mockSubscriptionServer)
		ex, conn := newPrivateSubscriptionTestExchange(t, server)
		s := &subscription.Subscription{Channel: subscription.MyWalletChannel, QualifiedChannel: wsChannelBalances, Authenticated: true}
		require.NoError(t, ex.subscribeForConnection(t.Context(), conn, subscription.List{s}), "subscribeForConnection must not error")
		assertRequests(t, []string{`{"method":"subscribe","params":{"channel":"balances","token":"` + wsTestToken + `"}}`}, server.takeRequests())
		assert.NotNil(t, ex.Websocket.GetSubscription(s), "the subscription should be stored")
	})
	t.Run("the executions channel for trades alone", func(t *testing.T) {
		t.Parallel()
		server := new(mockSubscriptionServer)
		ex, conn := newPrivateSubscriptionTestExchange(t, server)
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Channel: subscription.MyTradesChannel, Authenticated: true}}
		subs, err := ex.generatePrivateSubscriptions(t.Context())
		require.NoError(t, err, "generatePrivateSubscriptions must not error")
		require.Len(t, subs, 1, "generatePrivateSubscriptions must generate the executions subscription")
		require.NoError(t, ex.subscribeForConnection(t.Context(), conn, subs), "subscribeForConnection must not error")
		assertRequests(t, []string{`{"method":"subscribe","params":{"channel":"executions","snap_orders":false,"snap_trades":true,"token":"` + wsTestToken + `"}}`}, server.takeRequests())
		assert.NotNil(t, ex.Websocket.GetSubscription(subs[0]), "the subscription should be stored")
	})
	t.Run("the instrument channel", func(t *testing.T) {
		t.Parallel()
		server := new(mockSubscriptionServer)
		ex, conn := newSubscriptionTestExchange(t, server)
		s := &subscription.Subscription{Channel: wsChannelInstrument, QualifiedChannel: wsChannelInstrument}
		require.NoError(t, ex.subscribeForConnection(t.Context(), conn, subscription.List{s}), "subscribeForConnection must not error")
		assertRequests(t, []string{`{"method":"subscribe","params":{"channel":"instrument"}}`}, server.takeRequests())
		assert.NotNil(t, ex.Websocket.GetSubscription(s), "the subscription should be stored")
	})
	t.Run("candles at each interval over an hour", func(t *testing.T) {
		t.Parallel()
		server := new(mockSubscriptionServer)
		ex, conn := newSubscriptionTestExchange(t, server)
		intervals := []kline.Interval{kline.FourHour, kline.OneDay, kline.OneWeek, kline.FifteenDay}
		subs := make(subscription.List, 0, len(intervals))
		for _, i := range intervals {
			subs = append(subs, &subscription.Subscription{Channel: subscription.CandlesChannel, QualifiedChannel: wsChannelOHLC, Asset: asset.Spot, Interval: i, Pairs: currency.Pairs{wsTestPair}})
		}
		require.NoError(t, ex.subscribeForConnection(t.Context(), conn, subs), "subscribeForConnection must not error")
		assertRequests(t, []string{
			`{"method":"subscribe","params":{"channel":"ohlc","symbol":["BTC/USD"],"interval":240}}`,
			`{"method":"subscribe","params":{"channel":"ohlc","symbol":["BTC/USD"],"interval":1440}}`,
			`{"method":"subscribe","params":{"channel":"ohlc","symbol":["BTC/USD"],"interval":10080}}`,
			`{"method":"subscribe","params":{"channel":"ohlc","symbol":["BTC/USD"],"interval":21600}}`,
		}, server.takeRequests())
		for _, s := range subs {
			assert.NotNilf(t, ex.Websocket.GetSubscription(s), "the subscription to %s candles should be stored", s.Interval)
		}
	})
	testTickersOverTwoRequests(t, wsMethodSubscribe, (*Exchange).subscribeForConnection)

	// Live tests connect to Kraken from here, so the subtests above, served locally, are registered first to run even
	// when it cannot be reached
	ex := newTestExchange(t)
	if ex.HTTPRecording {
		t.Skip("the recorded replies are checked in mock mode")
	}
	server := new(mockSubscriptionServer)
	var url string
	if mockTests {
		url = newMockWebsocketURL(t, server.handle)
	}
	useTestWebsocket(t, ex, url, wsPublicConnection, wsPrivateConnection)
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must subscribe without error")
	exp := expectedSubscriptions(ex)
	subs := ex.Websocket.GetSubscriptions()
	testsubs.EqualLists(t, exp, subs.Clone())
	for _, s := range subs {
		assert.Equalf(t, subscription.SubscribedState, s.State(), "%s should be subscribed", s)
	}
	depth, ok := ex.bookDepth(wsTestPair)
	assert.True(t, ok, "subscribing should record the order book depth")
	assert.Equal(t, 1000, depth, "the recorded order book depth should be the subscribed one")
	if mockTests {
		assertRequests(t, []string{
			`{"method":"subscribe","params":{"channel":"ticker","symbol":["BTC/USD"]}}`,
			`{"method":"subscribe","params":{"channel":"trade","symbol":["BTC/USD"]}}`,
			`{"method":"subscribe","params":{"channel":"ohlc","symbol":["BTC/USD"],"interval":1}}`,
			`{"method":"subscribe","params":{"channel":"book","symbol":["BTC/USD"],"depth":1000}}`,
			`{"method":"subscribe","params":{"channel":"executions","snap_orders":true,"snap_trades":true,"token":"` + wsTestToken + `"}}`,
		}, server.takeRequests())
	}

	// The cases unsubscribe ex's connections in order, and the checks after the loop read what they left
	for _, filter := range []string{wsPublicConnection, wsPrivateConnection} {
		t.Run(filter, func(t *testing.T) {
			connSubs := slices.DeleteFunc(slices.Clone(subs), func(s *subscription.Subscription) bool {
				return s.Authenticated != (filter == wsPrivateConnection)
			})
			conn, err := ex.Websocket.GetConnection(filter)
			if len(connSubs) == 0 {
				assert.ErrorIsf(t, err, websocket.ErrNotConnected, "the %s connection should not connect without subscriptions", filter)
				return
			}
			require.NoErrorf(t, err, "GetConnection must not error for the %s connection", filter)
			require.NoErrorf(t, ex.Websocket.UnsubscribeChannels(t.Context(), conn, connSubs), "UnsubscribeChannels must not error for the %s connection", filter)
		})
	}
	assert.Empty(t, ex.Websocket.GetSubscriptions(), "UnsubscribeChannels should remove every subscription")
	_, ok = ex.bookDepth(wsTestPair)
	assert.False(t, ok, "unsubscribing should forget the order book depth")
	if mockTests {
		assertRequests(t, []string{
			`{"method":"unsubscribe","params":{"channel":"ticker","symbol":["BTC/USD"]}}`,
			`{"method":"unsubscribe","params":{"channel":"trade","symbol":["BTC/USD"]}}`,
			`{"method":"unsubscribe","params":{"channel":"ohlc","symbol":["BTC/USD"],"interval":1}}`,
			`{"method":"unsubscribe","params":{"channel":"book","symbol":["BTC/USD"],"depth":1000}}`,
			`{"method":"unsubscribe","params":{"channel":"executions","token":"` + wsTestToken + `"}}`,
		}, server.takeRequests())
	}
}

// connectTestWebsocket connects the exchange's connection of a message filter, without subscriptions, to a mock server
func connectTestWebsocket(t *testing.T, ex *Exchange, filter string, mock mockws.WsMockFunc) websocket.Connection {
	t.Helper()
	ex.Features.Subscriptions = subscription.List{}
	useTestWebsocket(t, ex, newMockWebsocketURL(t, mock), filter)
	ex.Websocket.SetSubscriptionsNotRequired()
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	conn, err := ex.Websocket.GetConnection(filter)
	require.NoError(t, err, "GetConnection must not error")
	return conn
}

// newSubscriptionTestExchange returns an exchange whose public connection, connected without subscriptions, is served
// by server
func newSubscriptionTestExchange(t *testing.T, server *mockSubscriptionServer) (*Exchange, websocket.Connection) {
	t.Helper()
	ex := newTestExchange(t)
	seedTestAssetNames(ex)
	return ex, connectTestWebsocket(t, ex, wsPublicConnection, server.handle)
}

// newPrivateSubscriptionTestExchange returns an exchange whose private connection, connected without subscriptions, is
// served by server, with websocket tokens served over REST
func newPrivateSubscriptionTestExchange(t *testing.T, server *mockSubscriptionServer) (*Exchange, websocket.Connection) {
	t.Helper()
	ex := newHTTPTestExchange(t, serveWebsocketToken(t))
	seedTestAssetNames(ex)
	return ex, connectTestWebsocket(t, ex, wsPrivateConnection, server.handle)
}

// newTokenlessPrivateSubscriptionTestExchange returns an exchange whose private connection, connected without
// subscriptions, is served by server, with every websocket token request refused over REST
func newTokenlessPrivateSubscriptionTestExchange(t *testing.T, server *mockSubscriptionServer) (*Exchange, websocket.Connection) {
	t.Helper()
	ex := newHTTPTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
		_, err := w.Write([]byte(`{"error":["EAPI:Invalid key"]}`))
		assert.NoError(t, err, "Write should not error")
	})
	seedTestAssetNames(ex)
	return ex, connectTestWebsocket(t, ex, wsPrivateConnection, server.handle)
}

func TestStartSubscribing(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	level3Pair := currency.NewPairWithDelimiter("ETH", "USD", "_")
	level3 := &subscription.Subscription{QualifiedChannel: wsChannelLevel3, Asset: asset.Spot, Pairs: currency.Pairs{level3Pair}}
	finish := ex.startSubscribing(subscription.List{
		{QualifiedChannel: wsChannelTicker, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewPairWithDelimiter("SOL", "USD", "_")}},
		{QualifiedChannel: wsChannelBook, Asset: asset.Spot, Pairs: currency.Pairs{wsTestPair, wsTestDOGEPair}},
		level3,
		futuresSubscription(subscription.OrderbookChannel, wsFuturesFeedBook, futuresTestPair),
	})
	first := ex.lastBookCall(wsTestPair, asset.Spot)
	require.NotNil(t, first, "startSubscribing must record the call")
	exp := map[key.PairAsset]chan struct{}{
		key.NewPairAsset(asset.Spot, wsTestPair):         first,
		key.NewPairAsset(asset.Spot, wsTestDOGEPair):     first,
		key.NewPairAsset(asset.Spot, level3Pair):         first,
		key.NewPairAsset(asset.Futures, futuresTestPair): first,
	}
	assert.Equal(t, exp, ex.bookCalls, "startSubscribing should record the call for each of its order books and for nothing else")

	finishSecond := ex.startSubscribing(subscription.List{level3})
	second := ex.lastBookCall(level3Pair, asset.Spot)
	exp[key.NewPairAsset(asset.Spot, level3Pair)] = second
	assert.NotEqual(t, first, second, "each call should be told apart")
	assert.False(t, callReturned(first), "a call should be in progress until its function is called")
	finish()
	assert.True(t, callReturned(first), "a call should have returned once its function is called")
	assert.False(t, callReturned(second), "one call returning should not end another")
	finishSecond()
	assert.True(t, callReturned(second), "each call should return")
	assert.Equal(t, exp, ex.bookCalls, "a later call should be recorded for its order books alone, and calls that have returned kept")
}

func TestStartResubscribing(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	books := subscription.List{{QualifiedChannel: wsChannelBook, Asset: asset.Spot, Pairs: currency.Pairs{wsTestPair, wsTestDOGEPair}}}
	ex.startSubscribing(books)()
	call := ex.lastBookCall(wsTestPair, asset.Spot)
	finish, ok := ex.startResubscribing(wsTestPair, asset.Spot, call)
	require.True(t, ok, "startResubscribing must start a retry of a book not requested since the call")
	retry := ex.lastBookCall(wsTestPair, asset.Spot)
	assert.NotEqual(t, call, retry, "the retry should be recorded as the book's last call")
	assert.Equal(t, call, ex.lastBookCall(wsTestDOGEPair, asset.Spot), "another book's last call should be kept")

	_, ok = ex.startResubscribing(wsTestPair, asset.Spot, call)
	assert.False(t, ok, "one retry should start for a call")
	assert.Equal(t, retry, ex.lastBookCall(wsTestPair, asset.Spot), "a retry that doesn't start should not be recorded")
	assert.False(t, callReturned(retry), "a retry should be in progress until its function is called")
	finish()
	assert.True(t, callReturned(retry), "a retry should have returned once its function is called")

	_, ok = ex.startResubscribing(wsTestPair, asset.Spot, retry)
	assert.True(t, ok, "a retry should start for a retry that did not request the book")
	_, ok = ex.startResubscribing(wsTestDOGEPair, asset.Spot, call)
	assert.True(t, ok, "each book of a call should have its own retry")
	ex.startSubscribing(books)
	_, ok = ex.startResubscribing(wsTestPair, asset.Spot, retry)
	assert.False(t, ok, "a retry should not start for a book a later call has requested")
}

func TestLastBookCall(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	assert.Nil(t, ex.lastBookCall(wsTestPair, asset.Spot), "a book should have no call before one requests it")
	ex.startSubscribing(subscription.List{{QualifiedChannel: wsChannelBook, Asset: asset.Spot, Pairs: currency.Pairs{wsTestPair}}})
	assert.NotNil(t, ex.lastBookCall(wsTestPair, asset.Spot), "a book should have the call that requested it")
	assert.Nil(t, ex.lastBookCall(wsTestDOGEPair, asset.Spot), "another pair's book should have no call")
	assert.Nil(t, ex.lastBookCall(wsTestPair, asset.Futures), "another asset's book should have no call")
}

func TestUnsubscribeForConnection(t *testing.T) {
	t.Parallel()
	t.Run("a rejected unsubscription", func(t *testing.T) {
		t.Parallel()
		server := &mockSubscriptionServer{}
		ex, conn := newSubscriptionTestExchange(t, server)
		s := &subscription.Subscription{Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Asset: asset.Spot, Pairs: currency.Pairs{wsTestPair}}
		require.NoError(t, ex.subscribeForConnection(t.Context(), conn, subscription.List{s}), "subscribeForConnection must not error")
		server.rejected = map[string]string{"BTC/USD": "Subscription Not Found"}
		err := ex.unsubscribeForConnection(t.Context(), conn, subscription.List{s})
		assert.ErrorIs(t, err, errAPIResponse, "a rejected unsubscription should error")
		assert.NotNil(t, ex.Websocket.GetSubscription(s), "a subscription Kraken did not unsubscribe should be kept")
		assert.Equal(t, subscription.SubscribedState, s.State(), "a subscription Kraken did not unsubscribe should stay subscribed")
	})
	t.Run("an unsubscription without a reply", func(t *testing.T) {
		t.Parallel()
		ex, conn := newSubscriptionTestExchange(t, &mockSubscriptionServer{repeated: true})
		first := &subscription.Subscription{Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Asset: asset.Spot, Pairs: currency.Pairs{wsTestPair}}
		second := &subscription.Subscription{Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Asset: asset.Spot, Pairs: currency.Pairs{wsTestDOGEPair}}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, first, second), "AddSuccessfulSubscriptions must not error")
		err := ex.unsubscribeForConnection(t.Context(), conn, subscription.List{first, second})
		assert.ErrorIs(t, err, errSubscriptionResponseMissing, "an unsubscription without a reply should error")
		assert.Nil(t, ex.Websocket.GetSubscription(first), "the acknowledged unsubscription should be removed")
		assert.NotNil(t, ex.Websocket.GetSubscription(second), "a subscription no reply confirmed should be kept")
	})
	t.Run("an order book Kraken unsubscribes", func(t *testing.T) {
		t.Parallel()
		server := new(mockSubscriptionServer)
		ex, conn := newSubscriptionTestExchange(t, server)
		s := &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Asset: asset.Spot, Levels: 10, Pairs: currency.Pairs{wsTestPair}}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
		ex.setBookDepth(wsTestPair, 10)
		require.NoError(t, ex.unsubscribeForConnection(t.Context(), conn, subscription.List{s}), "unsubscribeForConnection must not error")
		assertRequests(t, []string{`{"method":"unsubscribe","params":{"channel":"book","symbol":["BTC/USD"],"depth":10}}`}, server.takeRequests())
		assert.Nil(t, ex.Websocket.GetSubscription(s), "a subscription Kraken unsubscribed should be removed")
		_, ok := ex.bookDepth(wsTestPair)
		assert.False(t, ok, "unsubscribing an order book should forget its depth")
	})
	for _, tc := range []struct {
		name      string
		heldFirst bool
	}{
		{"a refusal among confirmed unsubscriptions", true},
		{"a refusal after a confirmed unsubscription", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := &mockSubscriptionServer{rejected: map[string]string{"DOGE/USD": "Subscription Not Found"}}
			ex, conn := newSubscriptionTestExchange(t, server)
			held := &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Asset: asset.Spot, Levels: 10, Pairs: currency.Pairs{wsTestDOGEPair}}
			gone := &subscription.Subscription{Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Asset: asset.Spot, Pairs: currency.Pairs{wsTestPair}}
			subs := subscription.List{held, gone}
			if !tc.heldFirst {
				subs = subscription.List{gone, held}
			}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, subs...), "AddSuccessfulSubscriptions must not error")
			ex.setBookDepth(wsTestDOGEPair, 10)
			err := ex.unsubscribeForConnection(t.Context(), conn, subs)
			require.ErrorIs(t, err, errAPIResponse, "a refused unsubscription must error whatever another request's reply")
			assert.ErrorContains(t, err, "Subscription Not Found", "the error should carry Kraken's reason")
			assertRequests(t, []string{
				`{"method":"unsubscribe","params":{"channel":"book","symbol":["DOGE/USD"],"depth":10}}`,
				`{"method":"unsubscribe","params":{"channel":"ticker","symbol":["BTC/USD"]}}`,
			}, server.takeRequests())
			assert.NotNil(t, ex.Websocket.GetSubscription(held), "a subscription Kraken did not unsubscribe should be kept")
			assert.Nil(t, ex.Websocket.GetSubscription(gone), "a subscription Kraken unsubscribed should be removed")
			depth, ok := ex.bookDepth(wsTestDOGEPair)
			assert.True(t, ok, "the depth of an order book Kraken did not unsubscribe should be kept")
			assert.Equal(t, 10, depth, "the depth kept should be the one subscribed")
		})
	}
	t.Run("tickers of two pairs Kraken unsubscribes", func(t *testing.T) {
		t.Parallel()
		server := new(mockSubscriptionServer)
		ex, conn := newSubscriptionTestExchange(t, server)
		subs := subscription.List{
			{Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Asset: asset.Spot, Pairs: currency.Pairs{wsTestPair}},
			{Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Asset: asset.Spot, Pairs: currency.Pairs{wsTestDOGEPair}},
		}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, subs...), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, ex.unsubscribeForConnection(t.Context(), conn, subs), "unsubscribeForConnection must not error")
		assertRequests(t, []string{`{"method":"unsubscribe","params":{"channel":"ticker","symbol":["BTC/USD","DOGE/USD"]}}`}, server.takeRequests())
		assert.Empty(t, ex.Websocket.GetSubscriptions(), "unsubscribeForConnection should remove every subscription Kraken unsubscribed")
	})
	t.Run("a reply for a symbol not requested", func(t *testing.T) {
		t.Parallel()
		ex, conn := newSubscriptionTestExchange(t, &mockSubscriptionServer{unexpected: true})
		s := &subscription.Subscription{Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Asset: asset.Spot, Pairs: currency.Pairs{wsTestPair}}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
		assert.ErrorIs(t, ex.unsubscribeForConnection(t.Context(), conn, subscription.List{s}), errUnexpectedSubscriptionReply, "a reply for a symbol not requested should error")
		assert.NotNil(t, ex.Websocket.GetSubscription(s), "a subscription no reply confirmed should be kept")
	})
	t.Run("a failed token request", func(t *testing.T) {
		t.Parallel()
		server := new(mockSubscriptionServer)
		ex, conn := newTokenlessPrivateSubscriptionTestExchange(t, server)
		s := &subscription.Subscription{Channel: subscription.MyOrdersChannel, QualifiedChannel: wsChannelExecutions, Authenticated: true}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
		assert.ErrorIs(t, ex.unsubscribeForConnection(t.Context(), conn, subscription.List{s}), request.ErrAuthRequestFailed, "a token request failing should fail the unsubscription")
		assert.Empty(t, server.takeRequests(), "no unsubscription should be sent without a token")
		assert.NotNil(t, ex.Websocket.GetSubscription(s), "a subscription whose unsubscription was not sent should be kept")
	})
	testRequestUnanswered(t, (*Exchange).unsubscribeForConnection)
	t.Run("five minute candles", func(t *testing.T) {
		t.Parallel()
		server := new(mockSubscriptionServer)
		ex, conn := newSubscriptionTestExchange(t, server)
		s := &subscription.Subscription{Channel: subscription.CandlesChannel, QualifiedChannel: wsChannelOHLC, Asset: asset.Spot, Interval: kline.FiveMin, Pairs: currency.Pairs{wsTestPair}}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, ex.unsubscribeForConnection(t.Context(), conn, subscription.List{s}), "unsubscribeForConnection must not error")
		assertRequests(t, []string{`{"method":"unsubscribe","params":{"channel":"ohlc","symbol":["BTC/USD"],"interval":5}}`}, server.takeRequests())
		assert.Nil(t, ex.Websocket.GetSubscription(s), "a subscription Kraken unsubscribed should be removed")
	})
	t.Run("candles at each interval over an hour", func(t *testing.T) {
		t.Parallel()
		server := new(mockSubscriptionServer)
		ex, conn := newSubscriptionTestExchange(t, server)
		intervals := []kline.Interval{kline.FourHour, kline.OneDay, kline.OneWeek, kline.FifteenDay}
		subs := make(subscription.List, 0, len(intervals))
		for _, i := range intervals {
			subs = append(subs, &subscription.Subscription{Channel: subscription.CandlesChannel, QualifiedChannel: wsChannelOHLC, Asset: asset.Spot, Interval: i, Pairs: currency.Pairs{wsTestPair}})
		}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, subs...), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, ex.unsubscribeForConnection(t.Context(), conn, subs), "unsubscribeForConnection must not error")
		assertRequests(t, []string{
			`{"method":"unsubscribe","params":{"channel":"ohlc","symbol":["BTC/USD"],"interval":240}}`,
			`{"method":"unsubscribe","params":{"channel":"ohlc","symbol":["BTC/USD"],"interval":1440}}`,
			`{"method":"unsubscribe","params":{"channel":"ohlc","symbol":["BTC/USD"],"interval":10080}}`,
			`{"method":"unsubscribe","params":{"channel":"ohlc","symbol":["BTC/USD"],"interval":21600}}`,
		}, server.takeRequests())
		assert.Empty(t, ex.Websocket.GetSubscriptions(), "unsubscribeForConnection should remove every subscription Kraken unsubscribed")
	})
	t.Run("the instrument channel", func(t *testing.T) {
		t.Parallel()
		server := new(mockSubscriptionServer)
		ex, conn := newSubscriptionTestExchange(t, server)
		s := &subscription.Subscription{Channel: wsChannelInstrument, QualifiedChannel: wsChannelInstrument}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, ex.unsubscribeForConnection(t.Context(), conn, subscription.List{s}), "unsubscribeForConnection must not error")
		assertRequests(t, []string{`{"method":"unsubscribe","params":{"channel":"instrument"}}`}, server.takeRequests())
		assert.Nil(t, ex.Websocket.GetSubscription(s), "a subscription Kraken unsubscribed should be removed")
	})
	testTickersOverTwoRequests(t, wsMethodUnsubscribe, (*Exchange).unsubscribeForConnection)
	for _, s := range []*subscription.Subscription{
		{Channel: subscription.MyWalletChannel, QualifiedChannel: wsChannelBalances, Authenticated: true},
		{Channel: subscription.MyOrdersChannel, QualifiedChannel: wsChannelExecutions, Authenticated: true},
	} {
		t.Run("the "+s.QualifiedChannel+" channel", func(t *testing.T) {
			t.Parallel()
			server := new(mockSubscriptionServer)
			ex, conn := newPrivateSubscriptionTestExchange(t, server)
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
			require.NoErrorf(t, ex.unsubscribeForConnection(t.Context(), conn, subscription.List{s}), "unsubscribeForConnection must not error for the %s channel", s.QualifiedChannel)
			assertRequests(t, []string{`{"method":"unsubscribe","params":{"channel":"` + s.QualifiedChannel + `","token":"` + wsTestToken + `"}}`}, server.takeRequests())
			assert.Nilf(t, ex.Websocket.GetSubscription(s), "the %s subscription Kraken unsubscribed should be removed", s.QualifiedChannel)
		})
	}
	t.Run("a level 3 order book on its own connection beside the private connection", func(t *testing.T) {
		t.Parallel()
		level3Server, privateServer := new(mockSubscriptionServer), new(mockSubscriptionServer)
		ex := newHTTPTestExchange(t, serveWebsocketToken(t))
		seedTestAssetNames(ex)
		for u, server := range map[exchange.URL]*mockSubscriptionServer{exchange.WebsocketPrivate: level3Server, exchange.WebsocketSpotSupplementary: privateServer} {
			require.NoErrorf(t, ex.API.Endpoints.SetRunningURL(u.String(), newMockWebsocketURL(t, server.handle)), "SetRunningURL must not error for %s", u)
		}
		ex.Features.Subscriptions = subscription.List{}
		useTestWebsocket(t, ex, "", wsPrivateConnection, wsLevel3Connection)
		ex.Websocket.SetSubscriptionsNotRequired()
		require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
		conn, err := ex.Websocket.GetConnection(wsLevel3Connection)
		require.NoError(t, err, "GetConnection must not error for the level 3 connection")
		_, err = ex.Websocket.GetConnection(wsPrivateConnection)
		require.NoError(t, err, "GetConnection must not error for the private connection")
		s := &subscription.Subscription{Channel: subscription.AllOrdersChannel, QualifiedChannel: wsChannelLevel3, Asset: asset.Spot, Levels: 10, Pairs: currency.Pairs{wsTestPair}}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
		ex.setBookDepth(wsTestPair, 10)
		require.NoError(t, ex.unsubscribeForConnection(t.Context(), conn, subscription.List{s}), "unsubscribeForConnection must not error")
		assertRequests(t, []string{`{"method":"unsubscribe","params":{"channel":"level3","symbol":["BTC/USD"],"depth":10,"token":"` + wsTestToken + `"}}`}, level3Server.takeRequests())
		assert.Empty(t, privateServer.takeRequests(), "unsubscribeForConnection should send nothing on the private connection")
		assert.Nil(t, ex.Websocket.GetSubscription(s), "a subscription Kraken unsubscribed should be removed")
		_, ok := ex.bookDepth(wsTestPair)
		assert.False(t, ok, "unsubscribing a level 3 order book should forget its depth")
	})
	t.Run("subscriptions made on connecting", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		seedTestAssetNames(ex)
		server := new(mockSubscriptionServer)
		var url string
		if mockTests {
			url = newMockWebsocketURL(t, server.handle)
		}
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Levels: 10},
		}
		useTestWebsocket(t, ex, url, wsPublicConnection)
		require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must subscribe without error")
		conn, err := ex.Websocket.GetConnection(wsPublicConnection)
		require.NoError(t, err, "GetConnection must not error")
		subs := ex.Websocket.GetSubscriptions()
		testsubs.EqualLists(t, subscription.List{
			{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Pairs: currency.Pairs{wsTestPair}},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Levels: 10, Pairs: currency.Pairs{wsTestPair}},
		}, subs.Clone())
		require.NoError(t, ex.unsubscribeForConnection(t.Context(), conn, subs), "unsubscribeForConnection must not error")
		assert.Empty(t, ex.Websocket.GetSubscriptions(), "unsubscribeForConnection should remove every subscription Kraken unsubscribed")
		_, ok := ex.bookDepth(wsTestPair)
		assert.False(t, ok, "unsubscribeForConnection should forget the order book's depth")
		if mockTests {
			assertRequests(t, []string{
				`{"method":"subscribe","params":{"channel":"ticker","symbol":["BTC/USD"]}}`,
				`{"method":"subscribe","params":{"channel":"book","symbol":["BTC/USD"],"depth":10}}`,
				`{"method":"unsubscribe","params":{"channel":"ticker","symbol":["BTC/USD"]}}`,
				`{"method":"unsubscribe","params":{"channel":"book","symbol":["BTC/USD"],"depth":10}}`,
			}, server.takeRequests())
		}
	})
}

// endedOnceLockedContext reports a context cancelled whenever mu is held, so that it ends between two steps of a call that
// takes the lock for the second
type endedOnceLockedContext struct {
	context.Context //nolint:containedctx // endedOnceLockedContext implements context.Context
	mu              *sync.Mutex
}

// Err returns context.Canceled while mu is held, and the context's own error otherwise
func (c *endedOnceLockedContext) Err() error {
	if !c.mu.TryLock() {
		return context.Canceled
	}
	c.mu.Unlock()
	return c.Context.Err()
}

func TestWebsocketToken(t *testing.T) {
	t.Parallel()
	var requests atomic.Uint64
	tokens := []string{"first-token", "", "second-token"}
	ex := newHTTPTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
		token := tokens[requests.Add(1)-1]
		_, err := w.Write([]byte(`{"error":[],"result":{"token":"` + token + `","expires":900}}`))
		assert.NoError(t, err, "Write should not error")
	})
	token, err := ex.websocketToken(t.Context(), false)
	require.NoError(t, err, "websocketToken must not error")
	assert.Equal(t, "first-token", token, "websocketToken should fetch a token when none is held")
	token, err = ex.websocketToken(t.Context(), false)
	require.NoError(t, err, "websocketToken must not error")
	assert.Equal(t, "first-token", token, "websocketToken should reuse the token held")
	assert.Equal(t, uint64(1), requests.Load(), "websocketToken should not fetch a token while one is held")
	_, err = ex.websocketToken(t.Context(), true)
	assert.ErrorIs(t, err, errWebsocketTokenEmpty, "websocketToken should reject an empty token")
	token, err = ex.websocketToken(t.Context(), false)
	require.NoError(t, err, "websocketToken must not error")
	require.Equal(t, "first-token", token, "websocketToken must still reuse the token held after a refresh fails")
	token, err = ex.websocketToken(t.Context(), true)
	require.NoError(t, err, "websocketToken must not error")
	assert.Equal(t, "second-token", token, "websocketToken should fetch a new token when refreshing")
	assert.Equal(t, uint64(3), requests.Load(), "websocketToken should fetch a token on each refresh")

	t.Run("an empty first token", func(t *testing.T) {
		t.Parallel()
		replies := make(chan string, 2)
		replies <- `{"error":[],"result":{"token":"","expires":900}}`
		replies <- `{"error":[],"result":{"token":"a-token","expires":900}}`
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, err := w.Write([]byte(<-replies))
			assert.NoError(t, err, "Write should not error")
		})
		_, err := ex.websocketToken(t.Context(), false)
		require.ErrorIs(t, err, errWebsocketTokenEmpty, "websocketToken must reject an empty token")
		token, err := ex.websocketToken(t.Context(), false)
		require.NoError(t, err, "websocketToken must not error")
		assert.Equal(t, "a-token", token, "websocketToken should fetch a token again after an empty one")
	})

	t.Run("credentials unset", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, serveWebsocketToken(t))
		useTestWebsocketToken(ex)
		ex.SetCredentials(nil)
		_, err := ex.websocketToken(t.Context(), false)
		assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "websocketToken should not give an account's token to a request without credentials")
	})
	t.Run("a request whose own credentials lack a secret", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, serveWebsocketToken(t))
		useTestWebsocketToken(ex)
		token, err := ex.websocketToken(accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "another-key"}), false)
		assert.ErrorContains(t, err, "requires API secret", "websocketToken should refuse a request made with incomplete credentials")
		assert.Empty(t, token, "websocketToken should not give the configured account's token to a request made with incomplete credentials")
	})
	for name, refresh := range map[string]bool{"request": false, "subscription": true} {
		t.Run("credentials looked up once for a "+name, func(t *testing.T) {
			t.Parallel()
			ex := newHTTPTestExchange(t, serveAccountTokens(t))
			ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "a-later-key", Secret: testSecret})
			token, err := ex.websocketToken(&credentialsOnceContext{Context: ctx}, refresh)
			require.NoError(t, err, "websocketToken must not error")
			assert.Equal(t, "a-later-key", token, "websocketToken should fetch the token with the credentials it looked up first")
			assert.Equal(t, "a-later-key", ex.wsToken.credentials.Key, "websocketToken should hold the token for those credentials")
		})
	}
	t.Run("requests for two accounts", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var requests atomic.Uint64
			refused := false
			names := map[string]string{"test-key": "first", "another-key": "second"}
			ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				body := `{"error":[],"result":{"token":"` + names[r.Header.Get("API-Key")] + `-` + strconv.FormatUint(requests.Add(1), 10) + `","expires":900}}`
				if refused {
					body = `{"error":["EAPI:Invalid key"]}`
				}
				_, err := w.Write([]byte(body))
				assert.NoError(t, err, "Write should not error")
			})
			first := ex.GetDefaultCredentials()
			named := &accounts.Credentials{Key: "test-key", Secret: testSecret, SubAccount: "a-name"}
			second := &accounts.Credentials{Key: "another-key", Secret: testSecret}
			for _, step := range []struct {
				name    string
				creds   *accounts.Credentials
				after   time.Duration
				refresh bool
				refused bool
				exp     string
				err     error
			}{
				{name: "a subscription", creds: first, refresh: true, exp: "first-1"},
				{name: "a request for the subscription's account", creds: first, exp: "first-1"},
				{name: "a request for the subscription's account under a sub-account's name", creds: named, exp: "first-1"},
				{name: "a request for another account refused a token", creds: second, refused: true, err: request.ErrAuthRequestFailed},
				{name: "a request for the subscription's account 10 seconds after that", creds: first, after: wsTokenReplaceWait, exp: "first-1"},
				{name: "a request for another account", creds: second, exp: "second-3"},
				{name: "another request for it", creds: second, exp: "second-3"},
				{name: "one for it past its token's expiry, refused a replacement", creds: second, after: 15 * time.Minute, refused: true, exp: "second-3"},
				{name: "a request for the subscription's account again", creds: first, exp: "first-5"},
			} {
				time.Sleep(step.after)
				refused = step.refused
				token, err := ex.websocketToken(accounts.DeployCredentialsToContext(t.Context(), step.creds), step.refresh)
				require.ErrorIsf(t, err, step.err, "websocketToken must return the expected error for %s", step.name)
				assert.Equalf(t, step.exp, token, "websocketToken should return the token of the account asking for %s", step.name)
			}
		})
	})

	reply := func(n uint64) string {
		return `{"error":[],"result":{"token":"token-` + strconv.FormatUint(n, 10) + `","expires":900}}`
	}
	// replacing returns an exchange that holds a token due for replacement, a minute from its expiry, answering each later
	// request for one with what replies returns for its number
	replacing := func(t *testing.T, requests *atomic.Uint64, replies func(ex *Exchange, n uint64) string) *Exchange {
		t.Helper()
		var ex *Exchange
		ex = newHTTPTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			body := `{"error":[],"result":{"token":"token-1","expires":60}}`
			if n := requests.Add(1); n > 1 {
				body = replies(ex, n)
			}
			_, err := w.Write([]byte(body))
			assert.NoError(t, err, "Write should not error")
		})
		token, err := ex.websocketToken(t.Context(), false)
		require.NoError(t, err, "websocketToken must not error")
		require.Equal(t, "token-1", token, "websocketToken must fetch a token when none is held")
		return ex
	}
	for _, tc := range []struct {
		name, reply, exp string
		expired          bool
	}{
		{name: "a token nearing its expiry", reply: reply(2), exp: "token-2"},
		{name: "a token nearing its expiry, its replacement refused", reply: `{"error":["EAPI:Invalid key"]}`, exp: "token-1"},
		{name: "a token nearing its expiry, its replacement empty", reply: `{"error":[],"result":{"token":"","expires":900}}`, exp: "token-1"},
		{name: "an expired token", reply: reply(2), exp: "token-2", expired: true},
		{name: "an expired token, its replacement refused", reply: `{"error":["EAPI:Invalid key"]}`, exp: "token-1", expired: true},
		{name: "an expired token, its replacement empty", reply: `{"error":[],"result":{"token":"","expires":900}}`, exp: "token-1", expired: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var requests atomic.Uint64
				ex := replacing(t, &requests, func(*Exchange, uint64) string {
					time.Sleep(time.Second)
					return tc.reply
				})
				exp := "token-1"
				if tc.expired {
					time.Sleep(time.Minute)
					exp = tc.exp
				}
				called := time.Now()
				var callers sync.WaitGroup
				for i := range 3 {
					callers.Go(func() {
						// A signed request holds the next one up for as long as this lock
						returns := time.Duration(i) * request.DefaultMutexLockTimeout
						time.Sleep(returns)
						if tc.expired {
							returns = time.Second
						}
						token, err := ex.websocketToken(t.Context(), false)
						assert.NoError(t, err, "websocketToken should not error")
						assert.Equal(t, exp, token, "websocketToken should return the expected token")
						assert.Equal(t, returns, time.Since(called), "websocketToken should wait for a replacement only once the token held has expired")
					})
				}
				callers.Wait()
				time.Sleep(time.Until(called.Add(time.Second)))
				synctest.Wait()
				for _, after := range []time.Duration{0, wsTokenReplaceWait - time.Nanosecond} {
					time.Sleep(after)
					token, err := ex.websocketToken(t.Context(), false)
					require.NoError(t, err, "websocketToken must not error")
					assert.Equalf(t, tc.exp, token, "websocketToken should return the expected token %s after the reply", after)
				}
				synctest.Wait()
				assert.EqualValues(t, 2, requests.Load(), "websocketToken should try one replacement for all the requests, and no other within 10 seconds")
			})
		})
	}
	t.Run("a request during a subscription's", func(t *testing.T) {
		t.Parallel()
		ex := replacing(t, new(atomic.Uint64), func(ex *Exchange, n uint64) string {
			if n == 2 && assert.True(t, ex.wsTokenMu.TryLock(), "websocketToken should not hold up other requests while it fetches a subscription's token") {
				ex.wsTokenMu.Unlock()
				token, err := ex.websocketToken(t.Context(), false)
				assert.NoError(t, err, "websocketToken should not error")
				assert.Equal(t, "token-1", token, "websocketToken should return the token held for a request made meanwhile")
			}
			return reply(n)
		})
		token, err := ex.websocketToken(t.Context(), true)
		require.NoError(t, err, "websocketToken must not error for a subscription")
		assert.Equal(t, "token-2", token, "websocketToken should return the token fetched for the subscription")
		token, err = ex.websocketToken(t.Context(), false)
		require.NoError(t, err, "websocketToken must not error")
		assert.Equal(t, "token-2", token, "websocketToken should return the subscription's token for a later request")
	})
	for name, tc := range map[string]struct {
		after   time.Duration
		refused bool
		exp     string
	}{
		"late":    {after: 2 * wsTokenReplaceWait, exp: "token-3"},
		"refused": {after: wsTokenReplaceWait / 2, refused: true, exp: "token-3"},
		"given":   {after: wsTokenReplaceWait / 2, exp: "token-2"},
	} {
		t.Run("a subscription's token arriving as a request waits for an expired one's replacement, which is "+name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ex := replacing(t, new(atomic.Uint64), func(_ *Exchange, n uint64) string {
					if n > 2 {
						time.Sleep(time.Second)
						return reply(n)
					}
					time.Sleep(tc.after)
					if tc.refused {
						return `{"error":["EAPI:Invalid key"]}`
					}
					return reply(n)
				})
				time.Sleep(time.Minute)
				var wg sync.WaitGroup
				wg.Go(func() {
					time.Sleep(time.Second)
					token, err := ex.websocketToken(t.Context(), true)
					assert.NoError(t, err, "websocketToken should not error for a subscription")
					assert.Equal(t, "token-3", token, "websocketToken should return the token fetched for the subscription")
				})
				token, err := ex.websocketToken(t.Context(), false)
				require.NoError(t, err, "websocketToken must not error")
				assert.Equal(t, tc.exp, token, "websocketToken should return the replacement, or the subscription's token without one, rather than the expired one")
				wg.Wait()
			})
		})
	}
	for _, tc := range []struct {
		name               string
		expired, cancelled bool
		err                error
		exp                string
	}{
		{name: "a request whose deadline passes before its account's first token arrives", err: context.DeadlineExceeded, exp: "token-1"},
		{name: "a request cancelled before its account's first token arrives", cancelled: true, err: context.Canceled, exp: "token-1"},
		{name: "a request cancelled before an expired token's replacement arrives", expired: true, cancelled: true, err: context.Canceled, exp: "token-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var requests atomic.Uint64
				ex := newHTTPTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
					n := requests.Add(1)
					time.Sleep(2 * time.Second)
					_, err := w.Write([]byte(reply(n)))
					assert.NoError(t, err, "Write should not error")
				})
				if tc.expired {
					_, err := ex.websocketToken(t.Context(), false)
					require.NoError(t, err, "websocketToken must not error")
					time.Sleep(time.Hour)
				}
				sent, called, left := requests.Load(), time.Now(), time.Second
				if tc.cancelled {
					left = time.Hour
				}
				ctx, cancel := context.WithTimeout(t.Context(), left)
				defer cancel()
				if tc.cancelled {
					time.AfterFunc(time.Second, cancel)
				}
				_, err := ex.websocketToken(ctx, false)
				require.ErrorIs(t, err, tc.err, "websocketToken must return the context's error, so that the request is not sent")
				assert.Equal(t, time.Second, time.Since(called), "websocketToken should return as soon as the context ends")
				token, err := ex.websocketToken(t.Context(), false)
				require.NoError(t, err, "websocketToken must not error")
				assert.Equal(t, tc.exp, token, "websocketToken should give the next request the token already asked for")
				assert.Equal(t, 2*time.Second, time.Since(called), "websocketToken should return the token as soon as it arrives")
				assert.Equal(t, sent+1, requests.Load(), "websocketToken should ask for one token for both requests")
			})
		})
	}
	t.Run("a request with no time for the rate limiter's wait", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ex := replacing(t, new(atomic.Uint64), func(_ *Exchange, n uint64) string { return reply(n) })
			require.NoError(t, ex.EnableRateLimiter(), "EnableRateLimiter must not error")
			_, err := ex.GetWebsocketToken(t.Context())
			require.NoError(t, err, "GetWebsocketToken must not error")
			ctx, cancel := context.WithTimeout(request.WithDelayNotAllowed(t.Context()), krakenRateInterval/2)
			defer cancel()
			token, err := ex.websocketToken(ctx, false)
			require.NoError(t, err, "websocketToken must not error")
			assert.Equal(t, "token-1", token, "websocketToken should return the token held")
			time.Sleep(krakenRateInterval)
			synctest.Wait()
			token, err = ex.websocketToken(t.Context(), false)
			require.NoError(t, err, "websocketToken must not error")
			assert.Equal(t, "token-3", token, "websocketToken should replace the token whatever delay the request that asked for it allows")
		})
	})
	t.Run("a subscription whose context ends as its token arrives", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, err := w.Write([]byte(reply(1)))
			assert.NoError(t, err, "Write should not error")
		})
		_, err := ex.websocketToken(&endedOnceLockedContext{Context: t.Context(), mu: &ex.wsTokenMu}, true)
		require.ErrorIs(t, err, context.Canceled, "websocketToken must return the context's error, so that the subscription is not sent")
		assert.Empty(t, ex.wsSubscriptionToken, "websocketToken should not keep the token of a subscription that is not sent")
	})
	t.Run("subscriptions' tokens and their replacements, through outages", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			// A bubble's clock starts on a whole second, which would hide a time cut to one
			time.Sleep(123456789 * time.Nanosecond)
			var requests atomic.Uint64
			var out atomic.Bool
			ex := newHTTPTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
				body, took := reply(requests.Add(1)), time.Second
				if out.Load() {
					body, took = `{"error":["EAPI:Invalid key"]}`, 20*time.Second
				}
				time.Sleep(took)
				_, err := w.Write([]byte(body))
				assert.NoError(t, err, "Write should not error")
			})
			for i, step := range []struct {
				name      string
				after     time.Duration
				subscribe bool
				out       bool
				left      time.Duration
				wait      time.Duration
				requests  uint64
				exp       string
			}{
				{name: "for a subscription", subscribe: true, wait: time.Second, requests: 1, exp: "token-1"},
				{name: "just before a minute from its expiry", after: 14*time.Minute - time.Second - time.Nanosecond, requests: 1, exp: "token-1"},
				{name: "a minute from its expiry", after: time.Nanosecond, requests: 2, exp: "token-1"},
				{name: "once its replacement arrives", after: time.Second, requests: 2, exp: "token-2"},
				{name: "long after the replacement's expiry", after: time.Hour, wait: time.Second, requests: 3, exp: "token-3"},
				{name: "a minute from that one's expiry, the replies now late", after: 14*time.Minute - time.Second, out: true, requests: 4, exp: "token-3"},
				{name: "just under 10 seconds after a replacement is refused", after: 30*time.Second - time.Nanosecond, out: true, requests: 4, exp: "token-3"},
				{name: "10 seconds after it is refused", after: time.Nanosecond, out: true, requests: 5, exp: "token-3"},
				{name: "just before its expiry", after: 30*time.Second - time.Nanosecond, out: true, requests: 5, exp: "token-3"},
				{name: "at its expiry", after: time.Nanosecond, out: true, wait: 10 * time.Second, requests: 6, exp: "token-1"},
				{name: "15 seconds into the wait for a replacement", after: 5 * time.Second, out: true, requests: 6, exp: "token-1"},
				{name: "with 4 seconds to its deadline as another is asked for", after: 15 * time.Second, out: true, left: 4 * time.Second, wait: 2 * time.Second, requests: 7, exp: "token-1"},
				{name: "3 seconds into that wait", after: time.Second, out: true, wait: 7 * time.Second, requests: 7, exp: "token-1"},
				{name: "the replies in time again", after: 20 * time.Second, wait: time.Second, requests: 8, exp: "token-8"},
				{name: "for another subscription", after: time.Second, subscribe: true, wait: time.Second, requests: 9, exp: "token-9"},
				{name: "a minute from that one's expiry", after: 14*time.Minute - time.Second, requests: 10, exp: "token-9"},
				{name: "long after its replacement's expiry, the replies late", after: time.Hour, out: true, wait: 10 * time.Second, requests: 11, exp: "token-9"},
				{name: "10 seconds after that one is refused", after: 20 * time.Second, wait: time.Second, requests: 12, exp: "token-12"},
			} {
				out.Store(step.out)
				time.Sleep(step.after)
				synctest.Wait()
				// A deadline that leaves time for a replacement changes nothing, so every other request has one
				if step.left == 0 && i%2 == 1 {
					step.left = 2*wsTokenReplaceWait + time.Millisecond
				}
				ctx, cancel := t.Context(), func() {}
				if step.left != 0 {
					ctx, cancel = context.WithTimeout(ctx, step.left)
				}
				called := time.Now()
				token, err := ex.websocketToken(ctx, step.subscribe)
				cancel()
				require.NoErrorf(t, err, "websocketToken must not error %s", step.name)
				require.Equalf(t, step.exp, token, "websocketToken must return the expected token %s", step.name)
				require.Equalf(t, step.wait, time.Since(called), "websocketToken must take the expected time %s", step.name)
				synctest.Wait()
				require.Equalf(t, step.requests, requests.Load(), "websocketToken must have sent the expected requests %s", step.name)
			}
		})
	})
}

func TestReplaceWebsocketToken(t *testing.T) {
	t.Parallel()
	own, other := accounts.Credentials{Key: "test-key", Secret: testSecret}, accounts.Credentials{Key: "another-key", Secret: testSecret}
	tokens := map[string]string{own.Key: "own-token", other.Key: "other-token"}
	for _, tc := range []struct {
		name                 string
		creds                accounts.Credentials
		subscribed, refused  bool
		takes                time.Duration
		exp, expSubscription string
		expDelay             time.Duration
	}{
		{name: "the held token's account", creds: own, exp: "own-token", expSubscription: "held-token"},
		{name: "another account", creds: other, exp: "other-token"},
		{name: "a subscription's token arriving first", creds: own, subscribed: true, exp: "later-token", expSubscription: "later-token"},
		{name: "a refused request", creds: own, refused: true, exp: "held-token", expSubscription: "held-token", expDelay: time.Second + wsTokenReplaceWait},
		{name: "an unanswered request", creds: own, refused: true, takes: time.Hour, exp: "held-token", expSubscription: "held-token", expDelay: time.Minute + wsTokenReplaceWait},
		{name: "another account's refused request", creds: other, refused: true, exp: "held-token", expSubscription: "held-token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					select {
					case <-time.After(max(time.Second, tc.takes)):
					case <-r.Context().Done():
						return
					}
					body := `{"error":[],"result":{"token":"` + tokens[r.Header.Get("API-Key")] + `","expires":900}}`
					if tc.refused {
						body = `{"error":["EAPI:Invalid key"]}`
					}
					_, err := w.Write([]byte(body))
					assert.NoError(t, err, "Write should not error")
				})
				require.NoError(t, ex.SetHTTPClientTimeout(0), "SetHTTPClientTimeout must not error")
				// A bubble's clock starts on a whole second, which would hide a time cut to one
				time.Sleep(123456789 * time.Nanosecond)
				due := time.Now()
				ex.wsTokenMu.Lock()
				ex.wsToken, ex.wsSubscriptionToken = heldWebsocketToken{token: "held-token", credentials: own, renewAt: due}, "held-token"
				fetch := ex.replaceWebsocketToken(&tc.creds)
				assert.Same(t, fetch, ex.replaceWebsocketToken(&tc.creds), "replaceWebsocketToken should return the request under way for the account")
				if tc.subscribed {
					ex.wsToken.token, ex.wsSubscriptionToken = "later-token", "later-token"
				}
				ex.wsTokenMu.Unlock()
				// A signed request holds the next one up for as long as this lock
				time.Sleep(request.DefaultMutexLockTimeout)
				ex.wsTokenMu.Lock()
				another := ex.replaceWebsocketToken(&accounts.Credentials{Key: "a-third-key", Secret: testSecret})
				ex.wsTokenMu.Unlock()
				assert.NotSame(t, fetch, another, "replaceWebsocketToken should send a request of its own for another account")
				<-fetch.done
				ex.wsTokenMu.Lock()
				assert.Same(t, another, ex.wsTokenFetch, "replaceWebsocketToken should keep the other account's request under way")
				assert.Equal(t, tc.exp, ex.wsToken.token, "replaceWebsocketToken should leave the expected token held")
				assert.Equal(t, tc.expSubscription, ex.wsSubscriptionToken, "replaceWebsocketToken should drop another account's subscription token alone")
				if tc.refused {
					assert.ErrorIs(t, fetch.err, request.ErrAuthRequestFailed, "replaceWebsocketToken should report a refusal")
					assert.Equal(t, tc.expDelay, ex.wsToken.renewAt.Sub(due), "replaceWebsocketToken should delay the next try after the held token's own refusal alone")
				} else {
					assert.NoError(t, fetch.err, "replaceWebsocketToken should not report an error")
					assert.Equal(t, tokens[tc.creds.Key], fetch.fetched.token, "replaceWebsocketToken should report the token fetched for the account")
				}
				ex.wsTokenMu.Unlock()
				<-another.done
				ex.wsTokenMu.Lock()
				defer ex.wsTokenMu.Unlock()
				assert.Nil(t, ex.wsTokenFetch, "replaceWebsocketToken should leave no request under way once each is answered")
			})
		})
	}
}

func TestFetchWebsocketToken(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		got, err := e.fetchWebsocketToken(t.Context())
		require.NoError(t, err, "fetchWebsocketToken must not error")
		assert.NotEmpty(t, got.token, "fetchWebsocketToken should return a token")
	})
	for _, tc := range []struct {
		name  string
		creds accounts.Credentials
		reply string
		err   error
	}{
		{name: "a token", creds: accounts.Credentials{Key: "test-key", Secret: testSecret}, reply: `{"error":[],"result":{"token":"a-token","expires":900}}`},
		{name: "an empty token", creds: accounts.Credentials{Key: "test-key", Secret: testSecret}, reply: `{"error":[],"result":{"token":"","expires":900}}`, err: errWebsocketTokenEmpty},
		{name: "a request refused", creds: accounts.Credentials{Key: "test-key", Secret: testSecret}, reply: `{"error":["EAPI:Invalid key"]}`, err: request.ErrAuthRequestFailed},
		{name: "credentials unset", err: exchange.ErrCredentialsAreEmpty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				// A bubble's clock starts on a whole second, which would hide a time cut to one
				time.Sleep(123456789 * time.Nanosecond)
				ex := newHTTPTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
					time.Sleep(time.Second)
					_, err := w.Write([]byte(tc.reply))
					assert.NoError(t, err, "Write should not error")
				})
				ex.SetCredentials(&tc.creds)
				var exp heldWebsocketToken
				if tc.err == nil {
					exp = heldWebsocketToken{
						token:       "a-token",
						credentials: accounts.Credentials{Key: "test-key", Secret: decodedTestSecret(t), SecretBase64Decoded: true},
						expires:     time.Now().Add(15 * time.Minute),
						renewAt:     time.Now().Add(14 * time.Minute),
					}
				}
				got, err := ex.fetchWebsocketToken(t.Context())
				require.ErrorIs(t, err, tc.err, "fetchWebsocketToken must return the expected error")
				assert.Equal(t, exp, got, "fetchWebsocketToken should return the token, its credentials, and when to replace it, counted from the request")
			})
		})
	}
}

func TestChannelPayloads(t *testing.T) {
	t.Parallel()
	ts := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339Nano, s)
		require.NoErrorf(t, err, "Parse must not error for %s", s)
		return v
	}
	level := func(price, qty string) WebsocketBookLevel {
		p, err := types.NewPreciseNumberFromString(price)
		require.NoErrorf(t, err, "NewPreciseNumberFromString must not error for %s", price)
		q, err := types.NewPreciseNumberFromString(qty)
		require.NoErrorf(t, err, "NewPreciseNumberFromString must not error for %s", qty)
		return WebsocketBookLevel{Price: p, Quantity: q}
	}
	for _, tc := range []struct {
		fixture string
		names   []string
		exp     []any
	}{
		{"testdata/wsPublic.jsonl", []string{"status update", "heartbeat", "ticker snapshot", "trade update", "ohlc update", "book snapshot", "first book update", "second book update", "instrument snapshot"}, []any{
			&[]WebsocketStatus{{
				System:       "online",
				APIVersion:   "v2",
				ConnectionID: 13834774380200032777,
				Version:      "2.0.0",
				UpcomingMaintenance: []MaintenanceEvent{{
					EventID:           21,
					Title:             "Scheduled Maintenance",
					ExpectedStart:     ts("2025-08-12T02:00:00Z"),
					ExpectedEnd:       ts("2025-08-12T03:00:00Z"),
					TimeToStart:       types.DurationSeconds(1800 * time.Second),
					Phase:             "approaching_30m",
					AffectedServices:  []string{"futures_ws", "futures_trading"},
					OrderSubmission:   "discouraged",
					RecommendedAction: "reduce_activity",
					CancelBefore:      ts("2025-08-12T01:55:00Z"),
					SourceURL:         "https://stspg.io/mt18zxvtzz00",
				}},
				Emergency: []EmergencyEvent{{
					EventID:          4821,
					Title:            "Spot Connectivity Incident",
					IncidentStatus:   "identified",
					Impact:           "major",
					AffectedServices: []string{"futures_ws"},
					StartedAt:        ts("2025-08-12T00:14:30Z"),
					NextSteps:        []EmergencyNextStep{{AppliesTo: []string{"futures_ws"}, Type: "expected_restart", ExpectedAt: ts("2025-08-12T00:45:00Z")}},
					SourceURL:        "https://status.kraken.com/incidents/4821",
				}},
			}},
			nil,
			&[]WebsocketTicker{{
				Symbol:                     "BTC/USD",
				Bid:                        81776.6,
				BidQuantity:                0.47200852,
				Ask:                        81776.7,
				AskQuantity:                0.00050857,
				Last:                       81776.6,
				Volume:                     4031.89061547,
				VolumeWeightedAveragePrice: 81871.6,
				Low:                        80328.6,
				High:                       83467.7,
				Change:                     -1448.7,
				ChangePercentage:           -1.74,
				Trades:                     197725,
				Timestamp:                  ts("2026-10-09T00:34:21.060761Z"),
			}},
			&[]WebsocketTrade{
				{Symbol: "BTC/USD", Side: "buy", Price: 81776.7, Quantity: 0.00005, OrderType: "limit", TradeID: 110763305, Timestamp: ts("2026-10-09T00:34:22.814908Z")},
				{Symbol: "BTC/USD", Side: "buy", Price: 81776.7, Quantity: 0.00000879, OrderType: "limit", TradeID: 110763306, Timestamp: ts("2026-10-09T00:34:22.814908Z")},
			},
			&[]WebsocketCandle{{
				Symbol:                     "BTC/USD",
				Open:                       81780.8,
				High:                       81780.8,
				Low:                        81767.3,
				Close:                      81776.7,
				VolumeWeightedAveragePrice: 81775.8,
				Trades:                     29,
				Volume:                     0.02155518,
				IntervalBegin:              ts("2026-10-09T00:34:00Z"),
				IntervalMinutes:            1,
			}},
			&[]WebsocketBook{{
				Symbol: "BTC/USD",
				Bids: []WebsocketBookLevel{
					level("81776.6", "0.47200852"), level("81776.1", "0.11790609"), level("81776.0", "1.84423887"), level("81775.6", "3.05714315"),
					level("81774.3", "3.05719335"), level("81773.2", "3.05723288"), level("81772.7", "0.00005100"), level("81768.7", "0.93754440"),
					level("81768.6", "3.05745897"), level("81768.4", "0.06320000"),
				},
				Asks: []WebsocketBookLevel{
					level("81776.7", "0.00050857"), level("81777.1", "0.00012500"), level("81780.7", "0.00005100"), level("81781.8", "0.02016285"),
					level("81781.9", "0.05474923"), level("81782.0", "0.18341452"), level("81783.1", "0.00012500"), level("81783.5", "0.05000000"),
					level("81783.7", "0.93145626"), level("81783.8", "3.05684048"),
				},
				Checksum:  2459006653,
				Timestamp: ts("2026-10-09T00:34:21.169750Z"),
			}},
			&[]WebsocketBook{{Symbol: "BTC/USD", Bids: []WebsocketBookLevel{}, Asks: []WebsocketBookLevel{level("81781.9", "0.00000000"), level("81784.8", "0.00005100")}, Checksum: 3437785338, Timestamp: ts("2026-10-09T00:34:21.904206Z")}},
			&[]WebsocketBook{{Symbol: "BTC/USD", Bids: []WebsocketBookLevel{}, Asks: []WebsocketBookLevel{level("81782.0", "0.00000000"), level("81784.9", "0.06320000")}, Checksum: 1758305755, Timestamp: ts("2026-10-09T00:34:21.910654Z")}},
			&WebsocketInstruments{
				Assets: []WebsocketInstrumentAsset{
					{ID: "BTC", Status: "enabled", Precision: 10, PrecisionDisplay: 5, Borrowable: true, CollateralValue: 0.99, Class: "currency", MarginRate: 0.01},
					{ID: "TSLAx", UnderlyingSymbol: "TSLA", Precision: 8, PrecisionDisplay: 8, CollateralValue: 0.8, MaximumCollateralUSDValue: 250000, Class: "tokenized_asset", Multiplier: 1},
				},
				Pairs: []WebsocketInstrumentPair{{
					Symbol:                         "BTC/USD",
					Base:                           "BTC",
					Quote:                          "USD",
					Status:                         "online",
					QuantityPrecision:              8,
					QuantityIncrement:              1e-08,
					PricePrecision:                 1,
					CostPrecision:                  5,
					MarginTradable:                 true,
					WebsocketDisplayPricePrecision: 1,
					CostMinimum:                    0.5,
					MarginInitial:                  0.1,
					PositionLimitLong:              350,
					PositionLimitShort:             250,
					PriceIncrement:                 0.1,
					QuantityMinimum:                5e-05,
				}},
			},
		}},
		{"testdata/wsPrivate.jsonl", []string{"executions snapshot", "executions update pending_new", "executions update new", "executions update trade", "balances snapshot", "balances update deposit", "balances update transfer"}, []any{
			&[]WebsocketExecution{{
				OrderID:                  "OAIYAU-LGI3M-PFM5VW",
				OrderUserReference:       100054,
				ClientOrderID:            "2c6be801-1f53-4f79-a0bb-4ea1c95dfae9",
				Symbol:                   "DOGE/USD",
				Side:                     "buy",
				OrderType:                "stop-loss-limit",
				OrderQuantity:            1200,
				CashOrderQuantity:        252,
				LimitPrice:               0.2101,
				LimitPriceType:           "static",
				StopPrice:                0.21,
				TimeInForce:              "GTD",
				PostOnly:                 true,
				ReduceOnly:               true,
				Margin:                   true,
				NoMarketPriceProtection:  true,
				FeeCurrencyPreference:    "fcib",
				DisplayQuantity:          100,
				DisplayQuantityRemaining: 80,
				EffectiveTime:            ts("2026-10-09T01:00:00Z"),
				ExpireTime:               ts("2026-10-10T01:00:00Z"),
				Triggers: WebsocketExecutionTriggers{
					Reference:   "index",
					Price:       0.21,
					PriceType:   "static",
					ActualPrice: 0.21,
					PeakPrice:   0.2205,
					LastPrice:   0.2099,
					Status:      "triggered",
					Timestamp:   ts("2026-10-09T01:05:00Z"),
				},
				Contingent: WebsocketExecutionContingent{
					OrderType:        "take-profit-limit",
					TriggerPrice:     5,
					TriggerPriceType: "pct",
					LimitPrice:       4.5,
					LimitPriceType:   "pct",
				},
				ExecutionType:              "trade",
				OrderStatus:                "partially_filled",
				Amended:                    true,
				Liquidated:                 true,
				Reason:                     "User requested",
				ExecutionID:                "TFEYXB-5OO6U-H7NFC5",
				TradeID:                    91342277,
				LastQuantity:               20,
				LastPrice:                  0.2101,
				LiquidityIndicator:         "m",
				Cost:                       4.202,
				MarginBorrow:               true,
				CumulativeQuantity:         20,
				CumulativeQuantityReported: true,
				CumulativeCost:             4.202,
				AveragePrice:               0.2101,
				Fees:                       []WebsocketExecutionFee{{Asset: "USD", Quantity: 0.0067}},
				FeeUSDEquivalent:           0.0067,
				PositionStatus:             "opened",
				OrderReferenceID:           "OLUMT4-UTEGU-ZYM7E9",
				ExternalOrderID:            "b9e0b9b0-6c6d-4a0f-9f0e-7d6f3f2b1a10",
				ExternalExecutionID:        "5d3c9e1a-2b4f-4c8e-9a7d-1e2f3a4b5c6d",
				SenderSubID:                "trader-7",
				User:                       "AA96N74GCGEFN8KI",
				RateCount:                  12,
				Timestamp:                  ts("2026-10-09T01:05:00.12Z"),
				Trigger:                    "index",
				TriggeredPrice:             0.2099,
				CancelReason:               "User requested",
			}},
			&[]WebsocketExecution{{
				OrderID:               "OK4GJX-KSTLS-7DZZO5",
				OrderUserReference:    3,
				Symbol:                "BTC/USD",
				OrderQuantity:         0.005,
				TimeInForce:           "GTC",
				ExecutionType:         "pending_new",
				Side:                  "sell",
				OrderType:             "limit",
				LimitPriceType:        "static",
				LimitPrice:            26500,
				OrderStatus:           "pending_new",
				FeeCurrencyPreference: "fciq",
				Timestamp:             ts("2023-09-22T10:33:05.709950Z"),
			}},
			&[]WebsocketExecution{{Timestamp: ts("2023-09-22T10:33:05.709982Z"), OrderStatus: "new", ExecutionType: "new", OrderUserReference: 3, OrderID: "OK4GJX-KSTLS-7DZZO5"}},
			&[]WebsocketExecution{{
				OrderID:                    "OK4GJX-KSTLS-7DZZO5",
				OrderUserReference:         3,
				ExecutionID:                "TGBB7L-HT5LX-J3BZ4A",
				ExecutionType:              "trade",
				TradeID:                    62887576,
				Symbol:                     "BTC/USD",
				Side:                       "sell",
				LastQuantity:               0.005,
				LastPrice:                  26599.9,
				LiquidityIndicator:         "t",
				Cost:                       132.9995,
				OrderType:                  "limit",
				Timestamp:                  ts("2023-09-22T10:33:05.709993Z"),
				OrderStatus:                "partially_filled",
				CumulativeQuantity:         0.005,
				CumulativeQuantityReported: true,
				CumulativeCost:             132.9995,
				AveragePrice:               26599.9,
				FeeUSDEquivalent:           0.3458,
				Fees:                       []WebsocketExecutionFee{{Asset: "USD", Quantity: 0.3458}},
			}},
			&[]WebsocketBalance{
				{Asset: "BTC", AssetClass: "currency", Balance: 1.2, Wallets: []WebsocketWallet{{Type: "spot", ID: "main", Balance: 1.2}}},
				{Asset: "MATIC", AssetClass: "currency", Balance: 500, Wallets: []WebsocketWallet{{Type: "spot", ID: "main", Balance: 300}, {Type: "earn", ID: "flex", Balance: 200}}},
				{Asset: "USD", AssetClass: "currency", Balance: 80595.4943, Wallets: []WebsocketWallet{{Type: "spot", ID: "main", Balance: 80595.4943}}},
			},
			&[]WebsocketLedgerEntry{{
				LedgerID:    "ADKKFF-WEA5A-CNUBHG",
				ReferenceID: "AGBWUJRU-LAREZ-W3UFAN",
				Timestamp:   ts("2023-09-22T10:23:42.925034Z"),
				Type:        "deposit",
				Asset:       "BTC",
				AssetClass:  "currency",
				Category:    "deposit",
				WalletType:  "spot",
				WalletID:    "main",
				Amount:      0.01,
				Balance:     0.02,
			}},
			&[]WebsocketLedgerEntry{{
				LedgerID:    "LQZ4GN-2WD7E-OIQAB5",
				ReferenceID: "RUSB7W6-ESIXUX-K6PVTM",
				Timestamp:   ts("2023-09-22T10:41:00Z"),
				Type:        "transfer",
				Subtype:     "spottostaking",
				Asset:       "DOT",
				AssetClass:  "currency",
				Category:    "withdrawal",
				WalletType:  "spot",
				WalletID:    "main",
				Amount:      -10,
				Balance:     40,
				User:        "AA96N74GCGEFN8KI",
			}},
		}},
	} {
		t.Run(strings.TrimPrefix(tc.fixture, "testdata/"), func(t *testing.T) {
			t.Parallel()
			lines := fixtureLines(t, tc.fixture)
			require.Lenf(t, lines, len(tc.exp), "%s must have one message for each expected payload", tc.fixture)
			require.Lenf(t, tc.names, len(tc.exp), "%s must have a case name for each expected payload", tc.fixture)
			for i, line := range lines {
				t.Run(tc.names[i], func(t *testing.T) {
					t.Parallel()
					var msg wsChannelMessage
					require.NoErrorf(t, json.Unmarshal(line, &msg), "Unmarshal must not error for %s message %d", tc.fixture, i)
					if tc.exp[i] == nil {
						assert.Emptyf(t, msg.Data, "%s message %d should have no data", tc.fixture, i)
						return
					}
					got := reflect.New(reflect.TypeOf(tc.exp[i]).Elem()).Interface()
					require.NoErrorf(t, json.Unmarshal(msg.Data, got), "Unmarshal must not error for %s message %d", tc.fixture, i)
					assert.Equalf(t, tc.exp[i], got, "%s message %d on %s should decode every field", tc.fixture, i, msg.Channel)
				})
			}
		})
	}
}

// relayed returns the payloads relayed so far
func relayed(ex *Exchange) []any {
	var payloads []any
	for len(ex.Websocket.DataHandler.C) > 0 {
		payloads = append(payloads, (<-ex.Websocket.DataHandler.C).Data)
	}
	return payloads
}

// overwriteRelayed overwrites what ex relays next, a T, as a receiver may change what it is given
func overwriteRelayed[T any](t *testing.T, ex *Exchange) {
	t.Helper()
	go func() {
		got, ok := (<-ex.Websocket.DataHandler.C).Data.(*T)
		if ok {
			*got = *new(T)
		}
		// Using t any earlier would hide a race, as its lock orders what the test's goroutines do
		assert.Truef(t, ok, "a %T should be relayed first", got)
	}()
	// The receiver waits before anything is relayed, and has checked what it got before the test ends
	synctest.Wait()
	t.Cleanup(synctest.Wait)
}

// fillRelay fills ex's data handler, so that it refuses the payload it is sent next
func fillRelay(t *testing.T, ex *Exchange) {
	t.Helper()
	for range cap(ex.Websocket.DataHandler.C) + 1 {
		if ex.Websocket.DataHandler.Send(t.Context(), nil) != nil {
			return
		}
	}
	require.FailNow(t, "a full data handler must refuse a payload")
}

func bookLevel(price float64, strPrice string, amount float64, strAmount string) orderbook.Level {
	return orderbook.Level{Price: price, StrPrice: strPrice, Amount: amount, StrAmount: strAmount}
}

func TestWebsocketBookLevels(t *testing.T) {
	t.Parallel()
	deepLevels, deepExp := make([][2]string, 1000), make(orderbook.Levels, 1000)
	for i := range deepLevels {
		price := strconv.Itoa(2000-i) + ".0"
		deepLevels[i] = [2]string{price, "0.5"}
		deepExp[i] = bookLevel(float64(2000-i), price, 0.5, "0.5")
	}
	for _, tc := range []struct {
		name string
		// levels holds each level's price and quantity as Kraken sends them
		levels [][2]string
		exp    orderbook.Levels
	}{
		{name: "no levels", exp: orderbook.Levels{}},
		{name: "the digits Kraken sent kept", levels: [][2]string{{"43000.50000", "0.05000000"}}, exp: orderbook.Levels{bookLevel(43000.5, "43000.50000", 0.05, "0.05000000")}},
		{name: "a level priced 0 left out", levels: [][2]string{{"101.0", "1"}, {"0.00000", "2"}, {"99.5", "3"}}, exp: orderbook.Levels{bookLevel(101, "101.0", 1, "1"), bookLevel(99.5, "99.5", 3, "3")}},
		{name: "a level without a quantity kept", levels: [][2]string{{"100.1", "0.00000000"}}, exp: orderbook.Levels{bookLevel(100.1, "100.1", 0, "0.00000000")}},
		{name: "a level priced 0 left out without a quantity", levels: [][2]string{{"101.0", "1"}, {"0.00000", "0.00000000"}}, exp: orderbook.Levels{bookLevel(101, "101.0", 1, "1")}},
		{name: "levels at one price kept in order", levels: [][2]string{{"0.2101", "1200"}, {"0.2101", "0"}}, exp: orderbook.Levels{bookLevel(0.2101, "0.2101", 1200, "1200"), bookLevel(0.2101, "0.2101", 0, "0")}},
		{name: "a price below a cent kept", levels: [][2]string{{"0.00001234", "1500000"}}, exp: orderbook.Levels{bookLevel(0.00001234, "0.00001234", 1500000, "1500000")}},
		{name: "the 1000 levels of the deepest book kept", levels: deepLevels, exp: deepExp},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			levels := make([]WebsocketBookLevel, len(tc.levels))
			for i, l := range tc.levels {
				price, err := types.NewPreciseNumberFromString(l[0])
				require.NoErrorf(t, err, "NewPreciseNumberFromString must not error for %s", l[0])
				qty, err := types.NewPreciseNumberFromString(l[1])
				require.NoErrorf(t, err, "NewPreciseNumberFromString must not error for %s", l[1])
				levels[i] = WebsocketBookLevel{Price: price, Quantity: qty}
			}
			assert.Equal(t, tc.exp, wsBookLevels(levels), "wsBookLevels should convert the levels in order, keeping the digits Kraken sent and leaving out those priced 0")
		})
	}
}

func TestWebsocketHandleData(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	seedTestAssetNames(ex)
	// The fixture's book was recorded with a depth of 10
	ex.setBookDepth(wsTestPair, 10)
	ex.Features.Enabled.TradeFeed = true
	ex.Websocket.Trade.Setup(true, ex.Websocket.DataHandler)
	testexch.FixtureToDataHandler(t, "testdata/wsPublic.jsonl", func(ctx context.Context, b []byte) error {
		return ex.wsHandleData(ctx, nil, b)
	})
	got := relayed(ex)
	require.Len(t, got, 8, "wsHandleData must relay every payload")

	status, ok := got[0].(*WebsocketStatus)
	require.True(t, ok, "the first payload must be the status")
	assert.Equal(t, "online", status.System, "the status should be relayed")

	expTicker := &ticker.Price{
		ExchangeName:               t.Name(),
		AssetType:                  asset.Spot,
		Pair:                       wsTestPair,
		Last:                       81776.6,
		Close:                      81776.6,
		High:                       83467.7,
		Low:                        80328.6,
		Bid:                        81776.6,
		BidSize:                    0.47200852,
		Ask:                        81776.7,
		AskSize:                    0.00050857,
		BaseVolume:                 4031.89061547,
		VolumeWeightedAveragePrice: 81871.6,
		Open24Hour:                 83225.3,
		PercentChange24Hour:        -1.74,
		LastUpdated:                time.Date(2026, 10, 9, 0, 34, 21, 60761000, time.UTC),
	}
	assert.Equal(t, []ticker.Price{*expTicker}, got[1], "the ticker should be relayed as a batch")
	stored, err := ticker.GetTicker(t.Name(), wsTestPair, asset.Spot)
	require.NoError(t, err, "GetTicker must not error")
	assert.Equal(t, expTicker, stored, "the ticker should be stored as it was relayed")

	tradeTime := time.Date(2026, 10, 9, 0, 34, 22, 814908000, time.UTC)
	assert.Equal(t, []trade.Data{
		{Exchange: t.Name(), CurrencyPair: wsTestPair, AssetType: asset.Spot, TID: "110763305", Side: order.Buy, Price: 81776.7, Amount: 0.00005, Timestamp: tradeTime},
		{Exchange: t.Name(), CurrencyPair: wsTestPair, AssetType: asset.Spot, TID: "110763306", Side: order.Buy, Price: 81776.7, Amount: 0.00000879, Timestamp: tradeTime},
	}, got[2], "the trades should be relayed")

	assert.Equal(t, kline.Item{
		Exchange: t.Name(),
		Pair:     wsTestPair,
		Asset:    asset.Spot,
		Interval: kline.OneMin,
		Candles: []kline.Candle{{
			Time:             time.Date(2026, 10, 9, 0, 34, 0, 0, time.UTC),
			Open:             81780.8,
			High:             81780.8,
			Low:              81767.3,
			Close:            81776.7,
			Volume:           0.02155518,
			QuoteVolume:      1762.692088644,
			ValidationIssues: kline.PartialCandle,
		}},
	}, got[3], "the candle, whose interval had not ended, should be relayed as partial")

	for i := 4; i < 7; i++ {
		assert.IsTypef(t, &orderbook.Depth{}, got[i], "payload %d should be the order book", i)
	}
	book, err := ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
	require.NoError(t, err, "GetOrderbook must not error")
	assert.Equal(t, orderbook.Levels{
		bookLevel(81776.6, "81776.6", 0.47200852, "0.47200852"), bookLevel(81776.1, "81776.1", 0.11790609, "0.11790609"),
		bookLevel(81776, "81776.0", 1.84423887, "1.84423887"), bookLevel(81775.6, "81775.6", 3.05714315, "3.05714315"),
		bookLevel(81774.3, "81774.3", 3.05719335, "3.05719335"), bookLevel(81773.2, "81773.2", 3.05723288, "3.05723288"),
		bookLevel(81772.7, "81772.7", 0.000051, "0.00005100"), bookLevel(81768.7, "81768.7", 0.9375444, "0.93754440"),
		bookLevel(81768.6, "81768.6", 3.05745897, "3.05745897"), bookLevel(81768.4, "81768.4", 0.0632, "0.06320000"),
	}, book.Bids, "the bids should be the snapshot's")
	assert.Equal(t, orderbook.Levels{
		bookLevel(81776.7, "81776.7", 0.00050857, "0.00050857"), bookLevel(81777.1, "81777.1", 0.000125, "0.00012500"),
		bookLevel(81780.7, "81780.7", 0.000051, "0.00005100"), bookLevel(81781.8, "81781.8", 0.02016285, "0.02016285"),
		bookLevel(81783.1, "81783.1", 0.000125, "0.00012500"), bookLevel(81783.5, "81783.5", 0.05, "0.05000000"),
		bookLevel(81783.7, "81783.7", 0.93145626, "0.93145626"), bookLevel(81783.8, "81783.8", 3.05684048, "3.05684048"),
		bookLevel(81784.8, "81784.8", 0.000051, "0.00005100"), bookLevel(81784.9, "81784.9", 0.0632, "0.06320000"),
	}, book.Asks, "the asks should have the updates applied")
	assert.Equal(t, time.Date(2026, 10, 9, 0, 34, 21, 910654000, time.UTC), book.LastUpdated, "the book should be as of the last update")

	instruments, ok := got[7].(*WebsocketInstruments)
	require.True(t, ok, "the last payload must be the instruments")
	assert.Len(t, instruments.Pairs, 1, "the instruments should be relayed")

	t.Run("private messages", func(t *testing.T) {
		t.Parallel()
		// The messages start reads over REST, which the local server answers: the balances', and that of the order the
		// snapshot lists by its fill alone
		ex := newRouteTestExchange(t, map[string][]byte{
			"/0/private/BalanceEx":   []byte(`{"error":[],"result":{"ZUSD":{"balance":"50","hold_trade":"0"}}}`),
			"/0/private/QueryOrders": []byte(`{"error":["EGeneral:Permission denied"]}`),
		})
		seedTestAssetNames(ex)
		useTestCredentials(ex)
		ex.Features.Enabled.FillsFeed = true
		ex.Websocket.Fills.Setup(true, ex.Websocket.DataHandler)
		testexch.FixtureToDataHandler(t, "testdata/wsPrivate.jsonl", func(ctx context.Context, b []byte) error {
			return ex.wsHandleData(ctx, nil, b)
		})
		got := relayed(ex)
		require.Len(t, got, 9, "wsHandleData must relay every payload")

		tradeTime := time.Date(2026, 10, 9, 1, 5, 0, 120000000, time.UTC)
		pendingTime := time.Date(2023, 9, 22, 10, 33, 5, 709950000, time.UTC)
		fillTime := time.Date(2023, 9, 22, 10, 33, 5, 709993000, time.UTC)
		exp := []any{
			&order.Detail{
				Exchange:             t.Name(),
				AssetType:            asset.Spot,
				OrderID:              "OAIYAU-LGI3M-PFM5VW",
				ClientOrderID:        "2c6be801-1f53-4f79-a0bb-4ea1c95dfae9",
				Pair:                 wsTestDOGEPair,
				FeeAsset:             currency.USD,
				Side:                 order.Buy,
				Type:                 order.StopLimit,
				Status:               order.PartiallyFilled,
				TimeInForce:          order.GoodTillTime | order.PostOnly,
				Amount:               1200,
				ExecutedAmount:       20,
				Fee:                  0.0067,
				RemainingAmount:      1180,
				AverageExecutedPrice: 0.2101,
				Cost:                 4.202,
				Price:                0.2101,
				TriggerPrice:         0.21,
				ReduceOnly:           true,
				LastUpdated:          tradeTime,
				Trades: []order.TradeHistory{{
					TID:       "TFEYXB-5OO6U-H7NFC5",
					Price:     0.2101,
					Amount:    20,
					Fee:       0.0067,
					FeeAsset:  "USD",
					Exchange:  t.Name(),
					Type:      order.StopLimit,
					Side:      order.Buy,
					IsMaker:   true,
					Timestamp: tradeTime,
					Total:     4.202,
				}},
			},
			[]fill.Data{{
				ID:            "TFEYXB-5OO6U-H7NFC5",
				Timestamp:     tradeTime,
				Exchange:      t.Name(),
				AssetType:     asset.Spot,
				CurrencyPair:  wsTestDOGEPair,
				Side:          order.Buy,
				OrderID:       "OAIYAU-LGI3M-PFM5VW",
				ClientOrderID: "2c6be801-1f53-4f79-a0bb-4ea1c95dfae9",
				TradeID:       "91342277",
				Price:         0.2101,
				Amount:        20,
			}},
			&order.Detail{
				Exchange:        t.Name(),
				AssetType:       asset.Spot,
				OrderID:         "OK4GJX-KSTLS-7DZZO5",
				Pair:            wsTestPair,
				FeeAsset:        currency.USD,
				Side:            order.Sell,
				Type:            order.Limit,
				Status:          order.Pending,
				TimeInForce:     order.GoodTillCancel,
				Amount:          0.005,
				RemainingAmount: 0.005,
				Price:           26500,
				Date:            pendingTime,
				LastUpdated:     pendingTime,
			},
			&order.Detail{
				Exchange:    t.Name(),
				AssetType:   asset.Spot,
				OrderID:     "OK4GJX-KSTLS-7DZZO5",
				Status:      order.New,
				LastUpdated: time.Date(2023, 9, 22, 10, 33, 5, 709982000, time.UTC),
			},
			&order.Detail{
				Exchange:             t.Name(),
				AssetType:            asset.Spot,
				OrderID:              "OK4GJX-KSTLS-7DZZO5",
				Pair:                 wsTestPair,
				FeeAsset:             currency.USD,
				Side:                 order.Sell,
				Type:                 order.Limit,
				Status:               order.PartiallyFilled,
				ExecutedAmount:       0.005,
				Fee:                  0.3458,
				AverageExecutedPrice: 26599.9,
				Cost:                 132.9995,
				LastUpdated:          fillTime,
				Trades: []order.TradeHistory{{
					TID:       "TGBB7L-HT5LX-J3BZ4A",
					Price:     26599.9,
					Amount:    0.005,
					Fee:       0.3458,
					FeeAsset:  "USD",
					Exchange:  t.Name(),
					Type:      order.Limit,
					Side:      order.Sell,
					Timestamp: fillTime,
					Total:     132.9995,
				}},
			},
			[]fill.Data{{
				ID:           "TGBB7L-HT5LX-J3BZ4A",
				Timestamp:    fillTime,
				Exchange:     t.Name(),
				AssetType:    asset.Spot,
				CurrencyPair: wsTestPair,
				Side:         order.Sell,
				OrderID:      "OK4GJX-KSTLS-7DZZO5",
				TradeID:      "62887576",
				Price:        26599.9,
				Amount:       0.005,
			}},
		}
		for i := range exp {
			assert.Equalf(t, exp[i], got[i], "payload %d should be relayed", i)
		}

		balances, ok := got[6].([]WebsocketBalance)
		require.True(t, ok, "the balances snapshot must be relayed as its balances")
		require.Len(t, balances, 3, "the balances snapshot must relay each asset's balance")
		assert.Equal(t, WebsocketBalance{
			Asset:      "MATIC",
			AssetClass: "currency",
			Balance:    500,
			Wallets:    []WebsocketWallet{{Type: "spot", ID: "main", Balance: 300}, {Type: "earn", ID: "flex", Balance: 200}},
		}, balances[1], "the balances snapshot should be relayed as sent")

		entries, ok := got[7].([]WebsocketLedgerEntry)
		require.True(t, ok, "a balances update must be relayed as its ledger entries")
		assert.Equal(t, "ADKKFF-WEA5A-CNUBHG", entries[0].LedgerID, "the ledger entry should be relayed")
		assert.IsType(t, []WebsocketLedgerEntry{}, got[8], "the second balances update should be relayed")
		assertStoredSpotBalances(t, ex, accounts.CurrencyBalances{
			currency.USD: {Currency: currency.USD, Total: 50, Free: 50, AvailableWithoutBorrow: 50},
		}, "the balances messages should refresh the stored spot balances")
	})
	t.Run("messages it rejects", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		seedTestAssetNames(ex)
		conn, err := ex.Websocket.CreateTestConnection(wsPublicConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		for _, tc := range []struct {
			name string
			msg  string
			err  error
		}{
			{"unmatched reply", `{"method":"subscribe","req_id":42,"success":true}`, websocket.ErrSignatureNotMatched},
			{"engine not online", `{"channel":"status","type":"update","data":[{"system":"maintenance"}]}`, errSystemNotOnline},
			{"ticker symbol", `{"channel":"ticker","type":"update","data":[{"symbol":"BTCUSD"}]}`, errInvalidSymbol},
			{"book symbol", `{"channel":"book","type":"snapshot","data":[{"symbol":"BTC"}]}`, errInvalidSymbol},
			{"book without a snapshot", `{"channel":"book","type":"update","data":[{"symbol":"DOGE/USD","bids":[{"price":0.2,"qty":1}],"asks":[],"checksum":1,"timestamp":"2026-10-09T00:00:00Z"}]}`, orderbook.ErrDepthNotFound},
			{"ohlc symbol", `{"channel":"ohlc","type":"update","data":[{"symbol":""}]}`, errInvalidSymbol},
			{"trade side", `{"channel":"trade","type":"update","data":[{"symbol":"BTC/USD","side":"up"}]}`, order.ErrSideIsInvalid},
			{"trade symbol", `{"channel":"trade","type":"update","data":[{"symbol":"BTC-USD","side":"buy"}]}`, errInvalidSymbol},
			{"execution symbol", `{"channel":"executions","type":"update","data":[{"symbol":"BTC"}]}`, errInvalidSymbol},
			{"execution side", `{"channel":"executions","type":"update","data":[{"side":"up"}]}`, order.ErrSideIsInvalid},
			{"execution order type", `{"channel":"executions","type":"update","data":[{"order_type":"moon"}]}`, errUnknownOrderType},
			{"execution order status", `{"channel":"executions","type":"update","data":[{"order_status":"moon"}]}`, errUnknownOrderStatus},
			{"execution time in force", `{"channel":"executions","type":"update","data":[{"time_in_force":"GTX"}]}`, order.ErrInvalidTimeInForce},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				assert.ErrorIs(t, ex.wsHandleData(t.Context(), conn, []byte(tc.msg)), tc.err, "wsHandleData should return the expected error")
			})
		}
		for name, msg := range map[string]string{
			"not JSON":                      `not json`,
			"undecodable status":            `{"channel":"status","data":"bad"}`,
			"undecodable ticker":            `{"channel":"ticker","data":"bad"}`,
			"undecodable book":              `{"channel":"book","data":"bad"}`,
			"undecodable ohlc":              `{"channel":"ohlc","data":"bad"}`,
			"undecodable trade":             `{"channel":"trade","data":"bad"}`,
			"undecodable instrument":        `{"channel":"instrument","data":"bad"}`,
			"undecodable executions":        `{"channel":"executions","data":"bad"}`,
			"undecodable balances snapshot": `{"channel":"balances","type":"snapshot","data":"bad"}`,
			"undecodable balances update":   `{"channel":"balances","type":"update","data":"bad"}`,
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				assert.Errorf(t, ex.wsHandleData(t.Context(), conn, []byte(msg)), "wsHandleData should reject %s", msg)
			})
		}
	})
	t.Run("heartbeats, pongs and unhandled channels", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		conn, err := ex.Websocket.CreateTestConnection(wsPublicConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		// The cases share ex and conn in order, and the check after the loop reads ex's relay
		for _, msg := range []string{`{"channel":"heartbeat"}`, `{"method":"pong","req_id":7}`, `{"method":"pong"}`} {
			t.Run(msg, func(t *testing.T) {
				require.NoErrorf(t, ex.wsHandleData(t.Context(), conn, []byte(msg)), "wsHandleData must not error for %s", msg)
			})
		}
		assert.Empty(t, ex.Websocket.DataHandler.C, "heartbeats and unmatched pongs should not be relayed")
		require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`{"channel":"moon","type":"update","data":[]}`)), "wsHandleData must not error for an unhandled channel")
		require.Len(t, ex.Websocket.DataHandler.C, 1, "an unhandled channel's message must be relayed")
		warning, ok := (<-ex.Websocket.DataHandler.C).Data.(websocket.UnhandledMessageWarning)
		require.True(t, ok, "an unhandled channel's message must be relayed as a warning")
		assert.Contains(t, warning.Message, "moon", "the warning should carry the message")
	})
	t.Run("relay full", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		seedTestAssetNames(ex)
		ex.Features.Enabled.TradeFeed = true
		ex.Websocket.Trade.Setup(true, ex.Websocket.DataHandler)
		fillRelay(t, ex)
		public := fixtureLines(t, "testdata/wsPublic.jsonl")
		for _, msg := range [][]byte{public[0], public[3], public[8], []byte(`{"channel":"moon"}`)} {
			assert.ErrorContainsf(t, ex.wsHandleData(t.Context(), nil, msg), "channel buffer is full", "wsHandleData should return the error relaying %s", msg)
		}
		<-ex.Websocket.DataHandler.C // Makes room for the order book that goes ahead of the level 3 message
		err := ex.wsHandleData(t.Context(), nil, fixtureLines(t, "testdata/wsLevel3.jsonl")[0])
		assert.ErrorContains(t, err, "failed to relay <*kraken.WebsocketLevel3Book>", "wsHandleData should return the error relaying a level 3 message")
	})
	t.Run("trade feed and trade saving disabled", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		ex.Features.Enabled.TradeFeed = false
		ex.Features.Enabled.SaveTradeData = false
		require.NoError(t, ex.wsHandleData(t.Context(), nil, []byte(`{"channel":"trade","data":"not decoded"}`)), "wsHandleData must not decode trades nobody uses")
		assert.Empty(t, ex.Websocket.DataHandler.C, "trades should not be relayed when the trade feed is disabled")
	})
	t.Run("fills feed disabled", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		seedTestAssetNames(ex)
		ex.Features.Enabled.FillsFeed = false
		msg := `{"channel":"executions","type":"update","data":[{"order_id":"OK4GJX-KSTLS-7DZZO5","exec_id":"TGBB7L-HT5LX-J3BZ4A","exec_type":"trade","trade_id":62887576,"symbol":"BTC/USD","side":"sell","last_qty":0.005,"last_price":26599.9,"timestamp":"2023-09-22T10:33:05.709993Z"}]}`
		require.NoError(t, ex.wsHandleData(t.Context(), nil, []byte(msg)), "wsHandleData must not error")
		got := relayed(ex)
		require.Len(t, got, 1, "only the order update must be relayed when the fills feed is disabled")
		assert.IsType(t, &order.Detail{}, got[0], "the order update should be relayed")
	})
	for _, tc := range []struct{ name, msg, exp string }{
		{"a finished order's report", `{"channel":"executions","type":"update","data":[{"order_id":"` + finishedSpotOrderID + `","order_status":"filled","exec_type":"filled","cum_qty":10,"timestamp":"2023-09-22T10:33:05.709993Z"}]}`, "/0/private/QueryOrders for test-key"},
		{"a balances message", `{"channel":"balances","type":"snapshot","data":[{"asset":"USD","asset_class":"currency","balance":100}]}`, "/0/private/BalanceEx for a-later-key"},
	} {
		t.Run(tc.name+" once another account is configured", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				reads := make(chan string, 1)
				ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					select {
					case reads <- r.URL.Path + " for " + r.Header.Get("API-Key"):
					default:
					}
					_, err := w.Write([]byte(`{"error":["EGeneral:Permission denied"]}`))
					assert.NoError(t, err, "Write should not error")
				})
				seedTestAssetNames(ex)
				ex.wsPrivateAccount.Store(ex.GetDefaultCredentials())
				ex.SetCredentials(&accounts.Credentials{Key: "a-later-key", Secret: testSecret})
				client := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "a-clients-key", Secret: testSecret})
				require.NoError(t, ex.wsHandleData(client, nil, []byte(tc.msg)), "wsHandleData must not error")
				assert.Equal(t, tc.exp, <-reads, "wsHandleData should read an order of the connection's account, and the balances of the configured one")
				// The refresher stops once its attempts are spent
				time.Sleep(time.Minute)
			})
		})
	}
}

// TestWebsocketBookSequence replays a recorded depth 10 order book snapshot and every update that followed it, each of
// which must pass its checksum
func TestWebsocketBookSequence(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	seedTestAssetNames(ex)
	ex.setBookDepth(wsTestPair, 10)
	testexch.FixtureToDataHandler(t, "testdata/wsBook.jsonl", func(ctx context.Context, b []byte) error {
		return ex.wsHandleData(ctx, nil, b)
	})
	assert.Len(t, relayed(ex), 20, "every snapshot and update should relay the order book")
	book, err := ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
	require.NoError(t, err, "GetOrderbook must not error")
	assert.Equal(t, orderbook.Levels{
		bookLevel(81776.6, "81776.6", 0.67200852, "0.67200852"), bookLevel(81776.1, "81776.1", 0.11790609, "0.11790609"),
		bookLevel(81776, "81776.0", 1.84423887, "1.84423887"), bookLevel(81775.6, "81775.6", 3.05714315, "3.05714315"),
		bookLevel(81774.3, "81774.3", 3.05719335, "3.05719335"), bookLevel(81773.2, "81773.2", 3.05723288, "3.05723288"),
		bookLevel(81772.7, "81772.7", 0.000051, "0.00005100"), bookLevel(81768.7, "81768.7", 0.9375444, "0.93754440"),
		bookLevel(81768.6, "81768.6", 3.05745897, "3.05745897"), bookLevel(81768.4, "81768.4", 0.0632, "0.06320000"),
	}, book.Bids, "the bids should have the updates applied")
	assert.Equal(t, orderbook.Levels{
		bookLevel(81776.7, "81776.7", 0.00050857, "0.00050857"), bookLevel(81777.1, "81777.1", 0.000125, "0.00012500"),
		bookLevel(81780.7, "81780.7", 0.000051, "0.00005100"), bookLevel(81783.1, "81783.1", 0.000125, "0.00012500"),
		bookLevel(81783.5, "81783.5", 0.05, "0.05000000"), bookLevel(81784.8, "81784.8", 0.000051, "0.00005100"),
		bookLevel(81785.7, "81785.7", 0.000365, "0.00036500"), bookLevel(81787.3, "81787.3", 0.0002, "0.00020000"),
		bookLevel(81788.9, "81788.9", 0.000051, "0.00005100"), bookLevel(81789.1, "81789.1", 0.00104194, "0.00104194"),
	}, book.Asks, "the asks should have the updates applied and be truncated to the subscribed depth")
	assert.Equal(t, time.Date(2026, 10, 9, 0, 34, 22, 115897000, time.UTC), book.LastUpdated, "the book should be as of the last update")
}

func TestWebsocketProcessTicker(t *testing.T) {
	t.Parallel()
	t.Run("relays only the tickers it stores", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		seedTestAssetNames(ex)
		batch := &wsChannelMessage{Channel: wsChannelTicker, Type: wsTypeSnapshot, Data: json.RawMessage(`[{"symbol":"BTCUSD"},{"symbol":"BTC/USD","bid":81776.6,"bid_qty":0.47200852,"ask":81776.7,"ask_qty":0.00050857,"last":81776.6,"volume":4031.89061547,"vwap":81871.6,"low":80328.6,"high":83467.7,"change":-1448.7,"change_pct":-1.74,"trades":197725,"timestamp":"2026-10-09T00:34:21.060761Z"}]`)}
		assert.ErrorIs(t, ex.wsProcessTicker(t.Context(), batch), errInvalidSymbol, "wsProcessTicker should report a ticker it cannot store")
		require.Len(t, ex.Websocket.DataHandler.C, 1, "wsProcessTicker must relay the tickers it stored")
		relayed, ok := (<-ex.Websocket.DataHandler.C).Data.([]ticker.Price)
		require.True(t, ok, "wsProcessTicker must relay the stored tickers as a batch")
		require.Len(t, relayed, 1, "the relayed batch must hold only the stored ticker")
		assert.Equal(t, wsTestPair, relayed[0].Pair, "the ticker after the one that failed should be relayed")
		stored, err := ticker.GetTicker(ex.Name, wsTestPair, asset.Spot)
		require.NoError(t, err, "GetTicker must not error for the ticker after the one that failed")
		assert.Equal(t, relayed[0], *stored, "the relayed ticker should be the stored one")

		assert.ErrorIs(t, ex.wsProcessTicker(t.Context(), &wsChannelMessage{Data: json.RawMessage(`[{"symbol":"BTCUSD"}]`)}), errInvalidSymbol, "wsProcessTicker should report a ticker it cannot store")
		assert.Empty(t, ex.Websocket.DataHandler.C, "wsProcessTicker should not relay an empty batch")
		assert.Error(t, ex.wsProcessTicker(t.Context(), &wsChannelMessage{Data: json.RawMessage(`"bad"`)}), "wsProcessTicker should reject data that is not a list")
	})
	t.Run("a ticker the store refuses beside one it stores", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		seedTestAssetNames(ex)
		stamped := time.Date(2026, 10, 20, 0, 0, 1, 103000000, time.UTC)
		msg := tickerMessage(stamped, stamped)
		msg.Data = append(json.RawMessage(`[{"symbol":"ETH/USD","bid":2650.5,"ask":2650.5},`), msg.Data[1:]...)
		assert.ErrorIs(t, ex.wsProcessTicker(t.Context(), msg), ticker.ErrBidEqualsAsk, "wsProcessTicker should report the ticker the store refuses")
		assert.Equal(t, []any{tickerMessagePrice(ex.Name, stamped)}, relayed(ex), "wsProcessTicker should relay only the ticker the store took")
	})
	t.Run("ticker times", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		seedTestAssetNames(ex)
		stamped := time.Date(2026, 10, 20, 0, 0, 1, 103000000, time.UTC)
		// The cases share ex in order, so each stores its ticker over the one before
		for _, tc := range []struct {
			name          string
			stamped, sent time.Time
		}{
			{name: "stamped, in a message sent a second later", stamped: stamped, sent: stamped.Add(time.Second)},
			{name: "stamped, in a message sent the day before", stamped: stamped, sent: stamped.Add(-24 * time.Hour)},
			{name: "unstamped, in a message sent at that time", sent: stamped},
		} {
			t.Run(tc.name, func(t *testing.T) {
				require.NoErrorf(t, ex.wsProcessTicker(t.Context(), tickerMessage(tc.stamped, tc.sent)), "wsProcessTicker must not error for a ticker %s", tc.name)
				assert.Equalf(t, []any{tickerMessagePrice(ex.Name, stamped)}, relayed(ex), "a ticker %s should be relayed with its own time before its message's", tc.name)
			})
		}
	})
}

// tickerMessage returns a ticker message sent at sent, holding a BTC/USD ticker stamped at stamped, or unstamped when
// stamped is zero
func tickerMessage(stamped, sent time.Time) *wsChannelMessage {
	var timestamp string
	if !stamped.IsZero() {
		timestamp = `,"timestamp":"` + stamped.Format(time.RFC3339Nano) + `"`
	}
	return &wsChannelMessage{Channel: wsChannelTicker, Type: "update", Timestamp: sent, Data: json.RawMessage(`[{"symbol":"BTC/USD","bid":81776.6,"bid_qty":0.47200852,` +
		`"ask":81776.7,"ask_qty":0.00050857,"last":81776.6,"volume":4031.89061547,"vwap":81871.6,"low":80328.6,"high":83467.7,"change":-1448.7,"change_pct":-1.74` + timestamp + `}]`)}
}

// tickerMessagePrice returns the price tickerMessage's ticker is relayed as, updated at updated
func tickerMessagePrice(exchangeName string, updated time.Time) []ticker.Price {
	return []ticker.Price{{
		ExchangeName:               exchangeName,
		AssetType:                  asset.Spot,
		Pair:                       wsTestPair,
		Last:                       81776.6,
		Close:                      81776.6,
		High:                       83467.7,
		Low:                        80328.6,
		Bid:                        81776.6,
		BidSize:                    0.47200852,
		Ask:                        81776.7,
		AskSize:                    0.00050857,
		BaseVolume:                 4031.89061547,
		VolumeWeightedAveragePrice: 81871.6,
		Open24Hour:                 83225.3,
		PercentChange24Hour:        -1.74,
		LastUpdated:                updated,
	}}
}

func TestWebsocketBookChecksumMismatch(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	seedTestAssetNames(ex)
	snapshot := func(checksum string) []byte {
		return []byte(`{"channel":"book","type":"snapshot","data":[{"symbol":"BTC/USD","bids":[{"price":81776.6,"qty":0.47200852}],"asks":[{"price":81776.7,"qty":0.00050857}],"checksum":` + checksum + `,"timestamp":"2026-10-09T00:34:21.169750Z"}]}`)
	}
	err := ex.wsHandleData(t.Context(), nil, snapshot("1"))
	require.ErrorIs(t, err, errChecksumMismatch, "a snapshot failing its checksum must error")
	_, err = ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
	assert.Error(t, err, "a snapshot failing its checksum should invalidate the book")

	b := &orderbook.Book{
		Bids: orderbook.Levels{{Price: 81776.6, StrPrice: "81776.6", Amount: 0.47200852, StrAmount: "0.47200852"}},
		Asks: orderbook.Levels{{Price: 81776.7, StrPrice: "81776.7", Amount: 0.00050857, StrAmount: "0.00050857"}},
	}
	checksum := strconv.FormatUint(uint64(bookChecksum(b)), 10)
	require.NoError(t, ex.wsHandleData(t.Context(), nil, snapshot(checksum)), "wsHandleData must load a snapshot passing its checksum")
	update := `{"channel":"book","type":"update","data":[{"symbol":"BTC/USD","bids":[{"price":81776.5,"qty":1}],"asks":[],"checksum":1,"timestamp":"2026-10-09T00:34:22Z"}]}`
	require.ErrorIs(t, ex.wsHandleData(t.Context(), nil, []byte(update)), orderbook.ErrOrderbookInvalid, "an update failing its checksum must error")
	_, err = ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
	assert.Error(t, err, "an update failing its checksum should invalidate the book")
}

func TestResubscribeSpotBook(t *testing.T) {
	t.Parallel()
	server := new(mockSubscriptionServer)
	ex, conn := newSubscriptionTestExchange(t, server)
	book := func(levels int) *subscription.Subscription {
		return &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Asset: asset.Spot, Levels: levels, Pairs: currency.Pairs{wsTestPair}}
	}
	s := book(10)
	require.NoError(t, ex.subscribeForConnection(t.Context(), conn, subscription.List{s}), "subscribeForConnection must not error")
	server.takeRequests()

	ex.resubscribeSpotBook(conn, wsChannelBook, wsTestDOGEPair)
	ex.resubscribeSpotBook(conn, wsChannelLevel3, wsTestPair)
	ex.resubscribeSpotBook(conn, wsChannelBook, wsTestPair)
	requireResubscribed(t, ex, server, s, bookResubscription)

	refused := map[string]string{"BTC/USD": "Already subscribed"}
	for _, tc := range []struct {
		name string
		// levels and failing are the depth of another request for the book and the server that fails it
		levels  int
		failing *mockSubscriptionServer
		err     error
	}{
		{"a duplicate Kraken refuses", 10, &mockSubscriptionServer{rejected: refused}, errAPIResponse},
		{"another depth Kraken refuses", 25, &mockSubscriptionServer{rejected: refused}, errAPIResponse},
		{"a request Kraken does not answer", 10, &mockSubscriptionServer{replies: []string{`{"channel":"heartbeat"}`}}, websocket.ErrSignatureTimeout},
		{"a reply for a symbol not requested", 10, &mockSubscriptionServer{unexpected: true}, errUnexpectedSubscriptionReply},
	} {
		t.Run("after "+tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ex := newTestExchange(t)
				seedTestAssetNames(ex)
				server := new(mockSubscriptionServer)
				var requests atomic.Int64
				conn := useBubbleWebsocket(t, ex, wsPublicConnection, func(tb testing.TB, msg []byte, w *gws.Conn) error {
					tb.Helper()
					if requests.Add(1) == 2 {
						return tc.failing.handle(tb, msg, w)
					}
					return server.handle(tb, msg, w)
				})
				require.NoError(t, ex.subscribeForConnection(t.Context(), conn, subscription.List{book(10)}), "subscribeForConnection must not error")
				require.ErrorIs(t, ex.subscribeForConnection(t.Context(), conn, subscription.List{book(tc.levels)}), tc.err, "subscribeForConnection must return the other request's failure")
				server.takeRequests()
				for _, recorded := range []bool{true, false} {
					if !recorded {
						ex.clearBookDepths(book(10))
					}
					ex.resubscribeSpotBook(conn, wsChannelBook, wsTestPair)
					time.Sleep(time.Minute)
					synctest.Wait()
					assert.Equalf(t, bookResubscription, server.takeRequests(), "resubscribeSpotBook should resubscribe the book at its own depth, a depth recorded %t", recorded)
					depth, _ := ex.bookDepth(wsTestPair)
					assert.Equal(t, 10, depth, "the depth recorded should be the book's own again")
				}
			})
		})
	}
}

func TestResubscribeBookChannelNames(t *testing.T) {
	t.Parallel()
	valid := bookChecksum(&orderbook.Book{
		Bids: orderbook.Levels{bookLevel(100, "100.0", 1, "1.0")},
		Asks: orderbook.Levels{bookLevel(101, "101.0", 1, "1.0")},
	})
	book := func(msgType string, checksum uint32) string {
		return `{"channel":"book","type":"` + msgType + `","data":[{"symbol":"BTC/USD","bids":[{"price":100.0,"qty":1.0}],"asks":[{"price":101.0,"qty":1.0}],"checksum":` +
			strconv.FormatUint(uint64(checksum), 10) + `,"timestamp":"2026-10-16T00:00:00Z"}]}`
	}
	level3Snapshot := `{"channel":"level3","type":"snapshot","data":[{"symbol":"BTC/USD","checksum":1,"bids":[],"asks":[],"timestamp":"2024-01-08T12:26:45.110524116Z"}]}`
	level3Update := `{"channel":"level3","type":"update","data":[{"symbol":"BTC/USD","checksum":1,"bids":[{"event":"add","order_id":"OQ5WAX-SNVPL-R7VY2E","limit_price":44939.4,"order_qty":0.5,"timestamp":"2024-01-08T12:26:46Z"}],"asks":[],"timestamp":"2024-01-08T12:26:46Z"}]}`
	bookParams := `"channel":"book","symbol":["BTC/USD"],"depth":10`
	level3Params := `"channel":"level3","symbol":["BTC/USD"],"depth":10,"token":"` + wsTestToken + `"`
	for _, tc := range []struct {
		name     string
		channel  string
		filter   string
		messages []string
		err      error
		params   string
	}{
		{"orderbook snapshot", subscription.OrderbookChannel, wsPublicConnection, []string{book(wsTypeSnapshot, 1)}, errChecksumMismatch, bookParams},
		{"book snapshot", wsChannelBook, wsPublicConnection, []string{book(wsTypeSnapshot, 1)}, errChecksumMismatch, bookParams},
		{"orderbook update", subscription.OrderbookChannel, wsPublicConnection, []string{book(wsTypeSnapshot, valid), book("update", 1)}, orderbook.ErrOrderbookInvalid, bookParams},
		{"book update", wsChannelBook, wsPublicConnection, []string{book(wsTypeSnapshot, valid), book("update", 1)}, orderbook.ErrOrderbookInvalid, bookParams},
		{"allOrders snapshot", subscription.AllOrdersChannel, wsLevel3Connection, []string{level3Snapshot}, errChecksumMismatch, level3Params},
		{"level3 snapshot", wsChannelLevel3, wsLevel3Connection, []string{level3Snapshot}, errChecksumMismatch, level3Params},
		{"allOrders update before a snapshot", subscription.AllOrdersChannel, wsLevel3Connection, []string{level3Update}, errLevel3OutOfSync, level3Params},
		{"level3 update before a snapshot", wsChannelLevel3, wsLevel3Connection, []string{level3Update}, errLevel3OutOfSync, level3Params},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := new(mockSubscriptionServer)
			ex := newHTTPTestExchange(t, serveWebsocketToken(t))
			seedTestAssetNames(ex)
			useTestCredentials(ex)
			ex.Features.Subscriptions = subscription.List{{Enabled: true, Asset: asset.Spot, Channel: tc.channel, Levels: 10}}
			useTestWebsocket(t, ex, newMockWebsocketURL(t, server.handle), tc.filter)
			require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must subscribe without error")
			subs := ex.Websocket.GetSubscriptions()
			require.Len(t, subs, 1, "Connect must make one subscription")
			server.takeRequests()
			conn, err := ex.Websocket.GetConnection(tc.filter)
			require.NoError(t, err, "GetConnection must not error")

			last := len(tc.messages) - 1
			for _, msg := range tc.messages[:last] {
				require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(msg)), "wsHandleData must not error")
			}
			require.ErrorIs(t, ex.wsHandleData(t.Context(), conn, []byte(tc.messages[last])), tc.err, "wsHandleData must reject the book")
			exp := []string{`{"method":"unsubscribe","params":{` + tc.params + `}}`, `{"method":"subscribe","params":{` + tc.params + `}}`}
			requireResubscribed(t, ex, server, subs[0], exp)
		})
	}
}

func TestBookChecksum(t *testing.T) {
	t.Parallel()
	// Kraken's documented example, whose numbers are strings
	msg := `{"symbol":"BTC/USD","bids":[{"price":"45283.5","qty":"0.10000000"},{"price":"45283.4","qty":"1.54582015"},{"price":"45282.1","qty":"0.10000000"},{"price":"45281.0","qty":"0.10000000"},{"price":"45280.3","qty":"1.54592586"},{"price":"45279.0","qty":"0.07990000"},{"price":"45277.6","qty":"0.03310103"},{"price":"45277.5","qty":"0.30000000"},{"price":"45277.3","qty":"1.54602737"},{"price":"45276.6","qty":"0.15445238"}],"asks":[{"price":"45285.2","qty":"0.00100000"},{"price":"45286.4","qty":"1.54571953"},{"price":"45286.6","qty":"1.54571109"},{"price":"45289.6","qty":"1.54560911"},{"price":"45290.2","qty":"0.15890660"},{"price":"45291.8","qty":"1.54553491"},{"price":"45294.7","qty":"0.04454749"},{"price":"45296.1","qty":"0.35380000"},{"price":"45297.5","qty":"0.09945542"},{"price":"45299.5","qty":"0.18772827"}],"checksum":3310070434}`
	var book WebsocketBook
	require.NoError(t, json.Unmarshal([]byte(msg), &book), "Unmarshal must not error")
	b := &orderbook.Book{Bids: wsBookLevels(book.Bids), Asks: wsBookLevels(book.Asks)}
	assert.Equal(t, uint32(3310070434), bookChecksum(b), "bookChecksum should match Kraken's documented example")
	assert.Equal(t, book.Checksum, bookChecksum(b), "bookChecksum should match the example's checksum")

	// Only the top 10 levels of each side are covered
	b.Bids = append(b.Bids, orderbook.Level{StrPrice: "45276.5", StrAmount: "1"})
	b.Asks = append(b.Asks, orderbook.Level{StrPrice: "45299.6", StrAmount: "1"})
	assert.Equal(t, uint32(3310070434), bookChecksum(b), "bookChecksum should ignore levels below the top 10")
}

func TestChecksumDigits(t *testing.T) {
	t.Parallel()
	for n, exp := range map[string]string{
		"45285.2":     "452852",
		"0.00100000":  "100000",
		"0.000005307": "5307",
		"81776":       "81776",
		"0.0":         "",
	} {
		t.Run(n, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, checksumDigits(n), "checksumDigits should remove the decimal point and leading zeros of %s", n)
		})
	}
}

func TestOrderTypeFromString(t *testing.T) {
	t.Parallel()
	for s, exp := range map[string]order.Type{
		"limit":               order.Limit,
		"iceberg":             order.Limit,
		"market":              order.Market,
		"settle-position":     order.Market,
		"stop-loss":           order.Stop,
		"stop-loss-limit":     order.StopLimit,
		"take-profit":         order.TakeProfit,
		"take-profit-limit":   order.TakeProfit | order.Limit,
		"trailing-stop":       order.TrailingStop,
		"trailing-stop-limit": order.TrailingStopLimit,
	} {
		t.Run(s, func(t *testing.T) {
			t.Parallel()
			got, err := orderTypeFromString(s)
			require.NoErrorf(t, err, "orderTypeFromString must not error for %s", s)
			assert.Equalf(t, exp, got, "orderTypeFromString should convert %s", s)
		})
	}
	_, err := orderTypeFromString("moon")
	assert.ErrorIs(t, err, errUnknownOrderType, "orderTypeFromString should reject an unknown order type")
}

func TestOrderStatusFromString(t *testing.T) {
	t.Parallel()
	for s, exp := range map[string]order.Status{
		"pending":          order.Pending,
		"pending_new":      order.Pending,
		"new":              order.New,
		"open":             order.Open,
		"partially_filled": order.PartiallyFilled,
		"filled":           order.Filled,
		"closed":           order.Filled,
		"canceled":         order.Cancelled,
		"expired":          order.Expired,
	} {
		t.Run(s, func(t *testing.T) {
			t.Parallel()
			got, err := orderStatusFromString(s)
			require.NoErrorf(t, err, "orderStatusFromString must not error for %s", s)
			assert.Equalf(t, exp, got, "orderStatusFromString should convert %s", s)
		})
	}
	_, err := orderStatusFromString("moon")
	assert.ErrorIs(t, err, errUnknownOrderStatus, "orderStatusFromString should reject an unknown order status")
}

func TestTimeInForceFromString(t *testing.T) {
	t.Parallel()
	for s, exp := range map[string]order.TimeInForce{
		"GTC": order.GoodTillCancel,
		"gtd": order.GoodTillTime,
		"IOC": order.ImmediateOrCancel,
		"FOK": order.FillOrKill,
	} {
		t.Run(s, func(t *testing.T) {
			t.Parallel()
			got, err := timeInForceFromString(s)
			require.NoErrorf(t, err, "timeInForceFromString must not error for %s", s)
			assert.Equalf(t, exp, got, "timeInForceFromString should convert %s", s)
		})
	}
	_, err := timeInForceFromString("GTX")
	assert.ErrorIs(t, err, order.ErrInvalidTimeInForce, "timeInForceFromString should reject an unknown time in force")
}

func TestChannelName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		channel string
		a       asset.Item
		exp     string
	}{
		{subscription.TickerChannel, asset.Spot, wsChannelTicker},
		{subscription.OrderbookChannel, asset.Spot, wsChannelBook},
		{subscription.CandlesChannel, asset.Spot, wsChannelOHLC},
		{subscription.AllTradesChannel, asset.Spot, wsChannelTrade},
		{subscription.AllOrdersChannel, asset.Spot, wsChannelLevel3},
		{subscription.MyOrdersChannel, asset.Empty, wsChannelExecutions},
		{subscription.MyTradesChannel, asset.Empty, wsChannelExecutions},
		{subscription.MyWalletChannel, asset.Empty, wsChannelBalances},
		{wsChannelInstrument, asset.Empty, wsChannelInstrument},
		{subscription.TickerChannel, asset.Futures, wsFuturesFeedTicker},
		{subscription.OrderbookChannel, asset.Futures, wsFuturesFeedBook},
		{subscription.AllTradesChannel, asset.Futures, wsFuturesFeedTrade},
		{subscription.MyOrdersChannel, asset.Futures, wsFuturesFeedOpenOrders},
		{subscription.MyTradesChannel, asset.Futures, wsFuturesFeedFills},
		{subscription.MyWalletChannel, asset.Futures, wsFuturesFeedBalances},
		{subscription.HeartbeatChannel, asset.Futures, wsFuturesFeedHeartbeat},
		// A feed without a standard channel is named by its feed
		{wsFuturesFeedOpenPositions, asset.Futures, wsFuturesFeedOpenPositions},
	} {
		t.Run(strings.TrimSpace(tc.a.String()+" "+tc.channel), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, channelName(&subscription.Subscription{Channel: tc.channel}, tc.a), "channelName should convert %s for %s", tc.channel, tc.a)
		})
	}
}

func TestPerPair(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		channel string
		a       asset.Item
		exp     bool
	}{
		{subscription.TickerChannel, asset.Spot, true},
		{subscription.AllOrdersChannel, asset.Spot, true},
		{subscription.MyOrdersChannel, asset.Spot, false},
		{subscription.MyTradesChannel, asset.Spot, false},
		{subscription.MyWalletChannel, asset.Spot, false},
		{wsChannelExecutions, asset.Spot, false},
		{wsChannelBalances, asset.Spot, false},
		{subscription.TickerChannel, asset.Futures, true},
		{subscription.OrderbookChannel, asset.Futures, true},
		{subscription.AllTradesChannel, asset.Futures, true},
		{subscription.MyOrdersChannel, asset.Futures, false},
		{subscription.MyWalletChannel, asset.Futures, false},
		{subscription.HeartbeatChannel, asset.Futures, false},
		{wsFuturesFeedNotifications, asset.Futures, false},
	} {
		t.Run(tc.a.String()+" "+tc.channel, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, perPair(&subscription.Subscription{Channel: tc.channel}, tc.a), "perPair should report whether %s %s is subscribed to for each pair", tc.a, tc.channel)
		})
	}
	assert.True(t, perPair(&subscription.Subscription{Channel: subscription.AllOrdersChannel, Authenticated: true}, asset.Spot), "perPair should report an authenticated level 3 order book is subscribed to for each pair")
}

// level3Order returns a level 3 order, or an update's event for one when event is set
func level3Order(t *testing.T, event, orderID, price, qty string) WebsocketLevel3Order {
	t.Helper()
	p, err := types.NewPreciseNumberFromString(price)
	require.NoErrorf(t, err, "NewPreciseNumberFromString must not error for %s", price)
	q, err := types.NewPreciseNumberFromString(qty)
	require.NoErrorf(t, err, "NewPreciseNumberFromString must not error for %s", qty)
	return WebsocketLevel3Order{Event: event, OrderID: orderID, LimitPrice: p, Quantity: q}
}

func TestLevel3BookChecksum(t *testing.T) {
	t.Parallel()
	// Kraken's documented example, whose numbers are strings
	lines := fixtureLines(t, "testdata/wsLevel3.jsonl")
	var snapshot struct {
		Data []WebsocketLevel3Book `json:"data"`
	}
	require.NoError(t, json.Unmarshal(lines[0], &snapshot), "Unmarshal must not error")
	book := &level3Book{bids: snapshot.Data[0].Bids, asks: snapshot.Data[0].Asks}
	assert.Equal(t, uint32(1063832831), book.checksum(), "checksum should match Kraken's documented example")

	// Only the orders of the top 10 price levels of each side are covered
	book.bids = append(book.bids, level3Order(t, "", "ONEXTB-AAAAA-BBBBBB", "44900.0", "1.00000000"))
	book.asks = append(book.asks, level3Order(t, "", "ONEXTA-AAAAA-BBBBBB", "44990.0", "1.00000000"))
	assert.Equal(t, uint32(1063832831), book.checksum(), "checksum should ignore price levels below the top 10")
}

func TestApplyLevel3Events(t *testing.T) {
	t.Parallel()
	bid := func(id, price, qty string) WebsocketLevel3Order { return level3Order(t, "", id, price, qty) }
	held := []WebsocketLevel3Order{bid("OA", "100.0", "1.0"), bid("OB", "100.0", "2.0"), bid("OC", "99.5", "3.0")}
	better := func(price, other float64) bool { return price > other }
	for _, tc := range []struct {
		name   string
		events []WebsocketLevel3Order
		exp    []WebsocketLevel3Order
	}{
		{
			name:   "add queues behind the orders at its price",
			events: []WebsocketLevel3Order{level3Order(t, "add", "OD", "100.0", "4.0")},
			exp:    []WebsocketLevel3Order{bid("OA", "100.0", "1.0"), bid("OB", "100.0", "2.0"), bid("OD", "100.0", "4.0"), bid("OC", "99.5", "3.0")},
		},
		{
			name:   "add at a better price",
			events: []WebsocketLevel3Order{level3Order(t, "add", "OD", "100.5", "4.0")},
			exp:    []WebsocketLevel3Order{bid("OD", "100.5", "4.0"), bid("OA", "100.0", "1.0"), bid("OB", "100.0", "2.0"), bid("OC", "99.5", "3.0")},
		},
		{
			name:   "add at the worst price",
			events: []WebsocketLevel3Order{level3Order(t, "add", "OD", "99.0", "4.0")},
			exp:    []WebsocketLevel3Order{bid("OA", "100.0", "1.0"), bid("OB", "100.0", "2.0"), bid("OC", "99.5", "3.0"), bid("OD", "99.0", "4.0")},
		},
		{
			name:   "modify keeps the order's place",
			events: []WebsocketLevel3Order{level3Order(t, "modify", "OA", "100.0", "0.5")},
			exp:    []WebsocketLevel3Order{bid("OA", "100.0", "0.5"), bid("OB", "100.0", "2.0"), bid("OC", "99.5", "3.0")},
		},
		{
			name:   "modify to another price requeues the order",
			events: []WebsocketLevel3Order{level3Order(t, "modify", "OA", "99.5", "1.0")},
			exp:    []WebsocketLevel3Order{bid("OB", "100.0", "2.0"), bid("OC", "99.5", "3.0"), bid("OA", "99.5", "1.0")},
		},
		{
			name:   "delete",
			events: []WebsocketLevel3Order{level3Order(t, "delete", "OB", "100.0", "2.0")},
			exp:    []WebsocketLevel3Order{bid("OA", "100.0", "1.0"), bid("OC", "99.5", "3.0")},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := applyLevel3Events(slices.Clone(held), tc.events, better)
			require.NoErrorf(t, err, "applyLevel3Events must not error for %s", tc.name)
			assert.Equalf(t, tc.exp, got, "applyLevel3Events should apply %s", tc.name)
		})
	}
	for _, tc := range []struct {
		name  string
		event WebsocketLevel3Order
	}{
		{"an order added twice", level3Order(t, "add", "OA", "100.0", "1.0")},
		{"an unknown order modified", level3Order(t, "modify", "OZ", "100.0", "1.0")},
		{"an unknown order deleted", level3Order(t, "delete", "OZ", "100.0", "1.0")},
		{"an unknown event", level3Order(t, "moon", "OA", "100.0", "1.0")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := applyLevel3Events(slices.Clone(held), []WebsocketLevel3Order{tc.event}, better)
			assert.ErrorIsf(t, err, errLevel3OutOfSync, "applyLevel3Events should reject %s", tc.name)
		})
	}
}

func TestTruncateLevel3(t *testing.T) {
	t.Parallel()
	ask := func(id, price string) WebsocketLevel3Order { return level3Order(t, "", id, price, "1.0") }
	asks := []WebsocketLevel3Order{ask("OA", "100.0"), ask("OB", "100.0"), ask("OC", "100.5"), ask("OD", "101.0"), ask("OE", "101.0")}
	assert.Equal(t, asks, truncateLevel3(slices.Clone(asks), 0), "truncateLevel3 should keep every order without a depth")
	assert.Equal(t, asks, truncateLevel3(slices.Clone(asks), 3), "truncateLevel3 should keep every order within the depth")
	assert.Equal(t, asks[:3], truncateLevel3(slices.Clone(asks), 2), "truncateLevel3 should keep the orders of the first price levels")
	assert.Equal(t, asks[:2], truncateLevel3(slices.Clone(asks), 1), "truncateLevel3 should keep every order of a level")
}

// TestWebsocketProcessLevel3 replays Kraken's documented level 3 order book example and updates whose checksums an
// independent implementation of Kraken's documented algorithm gave
func TestWebsocketProcessLevel3(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	seedTestAssetNames(ex)
	ex.setBookDepth(wsTestPair, 10)
	testexch.FixtureToDataHandler(t, "testdata/wsLevel3.jsonl", func(ctx context.Context, b []byte) error {
		var msg wsChannelMessage
		if err := json.Unmarshal(b, &msg); err != nil {
			return err
		}
		return ex.wsProcessLevel3(ctx, nil, &msg)
	})
	got := relayed(ex)
	require.Len(t, got, 8, "wsProcessLevel3 must relay the order book and the level 3 message for each message")
	for i := 0; i < len(got); i += 2 {
		assert.IsTypef(t, &orderbook.Depth{}, got[i], "payload %d should be the order book", i)
		l3, ok := got[i+1].(*WebsocketLevel3Book)
		require.Truef(t, ok, "payload %d must be the level 3 message", i+1)
		assert.Equalf(t, "BTC/USD", l3.Symbol, "payload %d should be the level 3 message", i+1)
	}
	book, err := ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
	require.NoError(t, err, "GetOrderbook must not error")
	// Each level is an order, the orders of a price queued in time order
	assert.Equal(t, orderbook.Levels{
		bookLevel(44945.0, "44945.0", 0.12, "0.12000000"),
		bookLevel(44939.4, "44939.4", 0.88968699, "0.88968699"),
		bookLevel(44939.4, "44939.4", 0.4521, "0.45210000"),
		bookLevel(44939.4, "44939.4", 0.1, "0.10000000"),
		bookLevel(44939.4, "44939.4", 0.14296323, "0.14296323"),
		bookLevel(44939.4, "44939.4", 0.25, "0.25000000"),
		bookLevel(44939.4, "44939.4", 0.10292988, "0.10292988"),
		bookLevel(44939.4, "44939.4", 0.3388, "0.33880000"),
		bookLevel(44939.4, "44939.4", 1.2814086, "1.28140860"),
		bookLevel(44939.4, "44939.4", 0.05, "0.05000000"),
		bookLevel(44937.1, "44937.1", 0.03346877, "0.03346877"),
		bookLevel(44934.7, "44934.7", 0.3563, "0.35630000"),
		bookLevel(44930.2, "44930.2", 0.22734299, "0.22734299"),
		bookLevel(44930.2, "44930.2", 0.01, "0.01000000"),
		bookLevel(44930.2, "44930.2", 0.7, "0.70000000"),
		bookLevel(44930.2, "44930.2", 0.15, "0.15000000"),
		bookLevel(44928.0, "44928.0", 0.0010524, "0.00105240"),
		bookLevel(44919.6, "44919.6", 0.3387, "0.33870000"),
		bookLevel(44919.5, "44919.5", 0.0761, "0.07610000"),
		bookLevel(44912.0, "44912.0", 0.3563, "0.35630000"),
		bookLevel(44909.7, "44909.7", 0.0669, "0.06690000"),
	}, book.Bids, "the bids should have the updates applied and be truncated to the subscribed depth")
	assert.Equal(t, orderbook.Levels{
		bookLevel(44950.0, "44950.0", 0.10334926, "0.10334926"),
		bookLevel(44953.0, "44953.0", 0.00064537, "0.00064537"),
		bookLevel(44955.0, "44955.0", 0.0025, "0.00250000"),
		bookLevel(44959.6, "44959.6", 0.3563, "0.35630000"),
		bookLevel(44959.6, "44959.6", 0.3563, "0.35630000"),
		bookLevel(44960.1, "44960.1", 0.00338072, "0.00338072"),
		bookLevel(44960.2, "44960.2", 0.88967575, "0.88967575"),
		bookLevel(44967.0, "44967.0", 3.14392283, "3.14392283"),
		bookLevel(44978.5, "44978.5", 0.0677896, "0.06778960"),
		bookLevel(44979.2, "44979.2", 0.3563, "0.35630000"),
		bookLevel(44980.0, "44980.0", 0.25, "0.25000000"),
		bookLevel(44980.0, "44980.0", 1, "1.00000000"),
	}, book.Asks, "the asks should have the updates applied, the level below the depth added as the best level was taken")
	assert.Equal(t, time.Date(2024, 1, 8, 12, 26, 47, 118034770, time.UTC), book.LastUpdated, "the book should be as of the last update")

	t.Run("messages it rejects", func(t *testing.T) {
		t.Parallel()
		snapshot := func(checksum string) []byte {
			return []byte(`{"channel":"level3","type":"snapshot","data":[{"symbol":"BTC/USD","checksum":` + checksum + `,"bids":[{"order_id":"OTCFZG-YOE2Q-LQKNM3","limit_price":44939.4,"order_qty":0.88968699,"timestamp":"2024-01-08T12:26:39.526146327Z"}],"asks":[{"order_id":"OFVLAA-HRSSP-BK75KB","limit_price":44939.5,"order_qty":4.52308393,"timestamp":"2024-01-08T12:18:05.770906486Z"}],"timestamp":"2024-01-08T12:26:45.110524116Z"}]}`)
		}
		update := func(event, orderID string) []byte {
			return []byte(`{"channel":"level3","type":"update","data":[{"symbol":"BTC/USD","checksum":1,"bids":[{"event":"` + event + `","order_id":"` + orderID + `","limit_price":44939.4,"order_qty":0.5,"timestamp":"2024-01-08T12:26:46Z"}],"asks":[],"timestamp":"2024-01-08T12:26:46Z"}]}`)
		}
		ex := newTestExchange(t)
		seedTestAssetNames(ex)
		require.ErrorIs(t, ex.wsHandleData(t.Context(), nil, update("add", "OQ5WAX-SNVPL-R7VY2E")), errLevel3OutOfSync, "an update before a snapshot must error")

		require.ErrorIs(t, ex.wsHandleData(t.Context(), nil, snapshot("1")), errChecksumMismatch, "a snapshot failing its checksum must error")
		_, err := ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
		assert.ErrorIs(t, err, orderbook.ErrDepthNotFound, "a snapshot failing its checksum should not load the book")

		book := &level3Book{bids: []WebsocketLevel3Order{level3Order(t, "", "OTCFZG-YOE2Q-LQKNM3", "44939.4", "0.88968699")}, asks: []WebsocketLevel3Order{level3Order(t, "", "OFVLAA-HRSSP-BK75KB", "44939.5", "4.52308393")}}
		require.NoError(t, ex.wsHandleData(t.Context(), nil, snapshot(strconv.FormatUint(uint64(book.checksum()), 10))), "wsHandleData must load a snapshot passing its checksum")
		require.ErrorIs(t, ex.wsHandleData(t.Context(), nil, update("modify", "OTCFZG-YOE2Q-LQKNM3")), errChecksumMismatch, "an update failing its checksum must error")
		_, err = ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "an update failing its checksum should invalidate the book")
		require.ErrorIs(t, ex.wsHandleData(t.Context(), nil, update("modify", "OTCFZG-YOE2Q-LQKNM3")), errLevel3OutOfSync, "an update after a failed update must error until a new snapshot")

		require.NoError(t, ex.wsHandleData(t.Context(), nil, snapshot(strconv.FormatUint(uint64(book.checksum()), 10))), "wsHandleData must load a new snapshot")
		require.ErrorIs(t, ex.wsHandleData(t.Context(), nil, update("delete", "OZZZZZ-ZZZZZ-ZZZZZZ")), errLevel3OutOfSync, "an update naming an order the book does not hold must error")
		_, err = ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "an update naming an order the book does not hold should invalidate the book")

		for name, msg := range map[string]string{
			"undecodable":    `{"channel":"level3","data":"bad"}`,
			"invalid symbol": `{"channel":"level3","type":"snapshot","data":[{"symbol":"BTC"}]}`,
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				assert.Errorf(t, ex.wsHandleData(t.Context(), nil, []byte(msg)), "wsHandleData should reject %s", msg)
			})
		}
	})
}

func TestGenerateLevel3Subscriptions(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	// The default order book subscription is XBT/USD's level 2 book, which the level 3 book cannot share
	ex.Features.Subscriptions = append(defaultSubscriptions.Clone(), &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.AllOrdersChannel, Levels: 10, Pairs: currency.Pairs{wsTestDOGEPair}})
	ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
	got, err := ex.generateLevel3Subscriptions(t.Context())
	require.NoError(t, err, "generateLevel3Subscriptions must not error")
	assert.Empty(t, got, "generateLevel3Subscriptions should return nothing without authenticated websocket use")

	useTestCredentials(ex)
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	got, err = ex.generateLevel3Subscriptions(t.Context())
	require.NoError(t, err, "generateLevel3Subscriptions must not error")
	level3 := &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.AllOrdersChannel, QualifiedChannel: wsChannelLevel3, Levels: 10, Pairs: currency.Pairs{wsTestDOGEPair}}
	testsubs.EqualLists(t, subscription.List{level3}, got)

	// The cases share ex, whose generators read the websocket state the test set up
	for name, generate := range map[string]func(context.Context) (subscription.List, error){
		"generatePublicSubscriptions":  ex.generatePublicSubscriptions,
		"generatePrivateSubscriptions": ex.generatePrivateSubscriptions,
	} {
		t.Run(name, func(t *testing.T) {
			subs, err := generate(t.Context())
			require.NoErrorf(t, err, "%s must not error", name)
			assert.Falsef(t, slices.ContainsFunc(subs, func(s *subscription.Subscription) bool {
				return s.QualifiedChannel == wsChannelLevel3 || s.Asset == asset.Futures
			}), "%s should leave out the level 3 and futures subscriptions", name)
		})
	}

	t.Run("context credentials", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		ex.SetCredentials(nil)
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.AllOrdersChannel, Levels: 10, Pairs: currency.Pairs{wsTestDOGEPair}}}
		got, err := ex.generateLevel3Subscriptions(t.Context())
		require.NoError(t, err, "generateLevel3Subscriptions must not error without credentials")
		assert.Empty(t, got, "generateLevel3Subscriptions should return nothing without credentials")
		ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "test-key", Secret: testSecret})
		got, err = ex.generateLevel3Subscriptions(ctx)
		require.NoError(t, err, "generateLevel3Subscriptions must not error with context credentials")
		assert.Len(t, got, 1, "generateLevel3Subscriptions should generate the level 3 subscription once")
		testsubs.EqualLists(t, subscription.List{level3.Clone()}, got)
		useTestCredentials(ex)
		invalid := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "test-key", Secret: "not base64"})
		got, err = ex.generateLevel3Subscriptions(invalid)
		require.NoError(t, err, "generateLevel3Subscriptions must not error with invalid context credentials")
		assert.Empty(t, got, "generateLevel3Subscriptions should return nothing for invalid context credentials, even with valid stored ones")
	})
}

// testConnector checks that connect dials filter's connection without a REST request, and returns a failed dial's error
func testConnector(t *testing.T, filter string, connect func(*Exchange, context.Context, websocket.Connection) error) {
	t.Helper()
	for _, seeded := range []bool{false, true} {
		t.Run("assets seeded "+strconv.FormatBool(seeded), func(t *testing.T) {
			t.Parallel()
			// The built-in asset names serve until Kraken's are read, and connecting would wait for a REST request
			ex := newHTTPTestExchange(t, func(_ http.ResponseWriter, r *http.Request) {
				assert.Failf(t, "connecting should make no REST request", "got %s", r.URL.Path)
			})
			if seeded {
				seedTestAssetNames(ex)
			}
			useTestWebsocket(t, ex, newMockWebsocketURL(t, func(testing.TB, []byte, *gws.Conn) error { return nil }), filter)
			conn, err := ex.Websocket.CreateTestConnection(filter)
			require.NoError(t, err, "CreateTestConnection must not error")
			require.NoError(t, connect(ex, t.Context(), conn), "connecting must not error")
			t.Cleanup(func() { assert.NoError(t, conn.Shutdown(), "Shutdown should not error") })
			assert.Equal(t, seeded, ex.assetNames.seeded(), "connecting should not seed the assets")

			useTestWebsocket(t, ex, "ws://127.0.0.1:1", filter)
			unreachable, err := ex.Websocket.CreateTestConnection(filter)
			require.NoError(t, err, "CreateTestConnection must not error")
			var dialErr *net.OpError
			assert.ErrorAs(t, connect(ex, t.Context(), unreachable), &dialErr, "connecting should return a failed dial's error")
		})
	}
}

func TestWebsocketConnect(t *testing.T) {
	t.Parallel()
	testConnector(t, wsPublicConnection, (*Exchange).wsConnect)
}

func TestGetSubscriptionTemplate(t *testing.T) {
	t.Parallel()
	tmpl, err := e.GetSubscriptionTemplate(nil)
	require.NoError(t, err, "GetSubscriptionTemplate must not error")
	require.NotNil(t, tmpl, "GetSubscriptionTemplate must return a template")
	assert.Equal(t, "master.tmpl", tmpl.Name(), "GetSubscriptionTemplate should return the master template")
}

// immediateSubscriptionConnection accepts each symbol of a subscribe or unsubscribe request as soon as it is sent
type immediateSubscriptionConnection struct {
	websocket.Connection
}

// SendMessageReturnResponses returns a successful reply for each symbol of a request, or the context's error
func (c *immediateSubscriptionConnection) SendMessageReturnResponses(ctx context.Context, _ request.EndpointLimit, _, payload any, _ int) ([][]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	req, ok := payload.(*wsRequest)
	if !ok {
		return nil, assert.AnError
	}
	params, ok := req.Params.(*wsSubscriptionParams)
	if !ok {
		return nil, assert.AnError
	}
	replies := make([][]byte, len(params.Symbols))
	for i, symbol := range params.Symbols {
		replies[i] = []byte(`{"method":"` + req.Method + `","success":true,"result":{"channel":"ticker","symbol":"` + symbol + `"}}`)
	}
	return replies, nil
}

func TestManageSubs(t *testing.T) {
	t.Parallel()
	server := &mockSubscriptionServer{rejected: map[string]string{"DOGE/USD": "Currency pair not supported DOGE/USD"}}
	ex, conn := newSubscriptionTestExchange(t, server)
	tickerBTC := &subscription.Subscription{Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Asset: asset.Spot, Pairs: currency.Pairs{wsTestPair}}
	tickerDOGE := &subscription.Subscription{Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Asset: asset.Spot, Pairs: currency.Pairs{wsTestDOGEPair}}
	trades := &subscription.Subscription{Channel: subscription.AllTradesChannel, QualifiedChannel: wsChannelTrade, Asset: asset.Spot, Pairs: currency.Pairs{wsTestPair}}
	err := ex.manageSubs(t.Context(), conn, wsMethodSubscribe, subscription.List{tickerBTC, tickerDOGE, trades})
	assert.ErrorIs(t, err, errAPIResponse, "manageSubs should report a subscription Kraken rejects")
	assertRequests(t, []string{
		`{"method":"subscribe","params":{"channel":"ticker","symbol":["BTC/USD","DOGE/USD"]}}`,
		`{"method":"subscribe","params":{"channel":"trade","symbol":["BTC/USD"]}}`,
	}, server.takeRequests())
	assert.Equal(t, subscription.SubscribedState, tickerBTC.State(), "manageSubs should record a subscription Kraken accepts")
	assert.Equal(t, subscription.SubscribedState, trades.State(), "manageSubs should record each group's subscriptions")
	assert.Nil(t, ex.Websocket.GetSubscription(tickerDOGE), "manageSubs should not record a subscription Kraken rejects")

	t.Run("account channels saved for an asset", func(t *testing.T) {
		t.Parallel()
		server := new(mockSubscriptionServer)
		ex := newHTTPTestExchange(t, serveWebsocketToken(t))
		seedTestAssetNames(ex)
		useTestCredentials(ex)
		conn := connectTestWebsocket(t, ex, wsPublicConnection, server.handle)
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Asset: asset.Spot, Channel: subscription.MyOrdersChannel, Authenticated: true},
			{Enabled: true, Asset: asset.All, Channel: subscription.MyWalletChannel, Authenticated: true},
		}
		subs, err := ex.generatePrivateSubscriptions(t.Context())
		require.NoError(t, err, "generatePrivateSubscriptions must not error")
		require.NoError(t, ex.manageSubs(t.Context(), conn, wsMethodSubscribe, subs), "manageSubs must not error for account channels saved for an asset")
		assertRequests(t, []string{
			`{"method":"subscribe","params":{"channel":"balances","token":"` + wsTestToken + `"}}`,
			`{"method":"subscribe","params":{"channel":"executions","snap_orders":true,"snap_trades":false,"token":"` + wsTestToken + `"}}`,
		}, server.takeRequests())
		for _, s := range subs {
			assert.Equalf(t, subscription.SubscribedState, s.State(), "manageSubs should record the %s subscription, whose reply names no symbol", s.QualifiedChannel)
		}
	})
	t.Run("requests of at most 400 symbols", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			server := &mockSubscriptionServer{rejected: map[string]string{"CHILLHOU1000/USD": "Currency pair not supported CHILLHOU1000/USD"}}
			ex := newTestExchange(t)
			seedTestAssetNames(ex)
			conn := useBubbleWebsocket(t, ex, wsPublicConnection, server.handle)
			subs := make(subscription.List, 1342)
			for i := range subs {
				// Longer than the longest symbol Kraken lists, CHILLHOUSE/USD
				base := currency.NewCode("CHILLHOU" + strconv.Itoa(1000+i))
				subs[i] = &subscription.Subscription{Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewPair(base, currency.USD)}}
			}
			assert.ErrorIs(t, ex.manageSubs(t.Context(), conn, wsMethodSubscribe, subs), errAPIResponse, "manageSubs should report a symbol of its first request that Kraken rejects")
			requests := server.takeRequests()
			assert.Len(t, requests, 4, "manageSubs should split the subscriptions into requests of 400 symbols")
			symbols := make(map[string]struct{}, len(subs))
			for _, r := range requests {
				// The request recorded leaves out req_id, which adds well under 92 bytes
				assert.LessOrEqual(t, len(r), 8100, "manageSubs should keep each request under the 8 KB or so Kraken takes")
				var req struct {
					Params wsSubscriptionParams `json:"params"`
				}
				require.NoError(t, json.Unmarshal([]byte(r), &req), "Unmarshal must not error")
				for _, symbol := range req.Params.Symbols {
					symbols[symbol] = struct{}{}
				}
			}
			assert.Len(t, symbols, len(subs), "manageSubs should request every symbol once")
			assert.Nil(t, ex.Websocket.GetSubscription(subs[0]), "manageSubs should not record the subscription Kraken rejects")
			for _, s := range subs[1:] {
				assert.Equal(t, subscription.SubscribedState, s.State(), "manageSubs should record each other subscription of each request")
			}

			require.NoError(t, ex.manageSubs(t.Context(), conn, wsMethodUnsubscribe, subs[1:]), "manageSubs must not error when unsubscribing")
			assert.Len(t, server.takeRequests(), 4, "manageSubs should split an unsubscription into requests of 400 symbols")
		})
	})
	t.Run("pauses between the requests of a large change", func(t *testing.T) {
		t.Parallel()
		subscriptions := func(n int, channels ...string) subscription.List {
			subs := make(subscription.List, n)
			for i := range subs {
				channel := channels[i%len(channels)]
				subs[i] = &subscription.Subscription{Channel: channel, QualifiedChannel: channel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewPair(currency.NewCode("PAUSE"+strconv.Itoa(i)), currency.USD)}}
			}
			return subs
		}
		// The fake clock has no window for a stall to fall in, and each request answered at once leaves it only the pauses.
		// Serial, as the cancelled context's case after the loop calls manageSubs too
		for _, tc := range []struct {
			name          string
			subscriptions int
			channels      []string
			pause         time.Duration
		}{
			{name: "one subscription", subscriptions: 1, channels: []string{wsChannelTicker}},
			{name: "400 subscriptions", subscriptions: 400, channels: []string{wsChannelTicker}},
			{name: "401 subscriptions", subscriptions: 401, channels: []string{wsChannelTicker}, pause: time.Second},
			{name: "401 subscriptions on two channels", subscriptions: 401, channels: []string{wsChannelTicker, wsChannelTrade}, pause: time.Second},
			{name: "1342 subscriptions", subscriptions: 1342, channels: []string{wsChannelTicker}, pause: 2 * time.Second},
		} {
			t.Run(tc.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					ex := newTestExchange(t)
					seedTestAssetNames(ex)
					subs := subscriptions(tc.subscriptions, tc.channels...)
					// Not subtests, as t.Run cannot be called in the bubble and the unsubscription undoes the subscription
					for _, method := range []string{wsMethodSubscribe, wsMethodUnsubscribe} {
						started := time.Now()
						require.NoErrorf(t, ex.manageSubs(t.Context(), new(immediateSubscriptionConnection), method, subs), "manageSubs must not error to %s", method)
						assert.Equalf(t, tc.pause, time.Since(started), "manageSubs should pause after each request of a change of more than 400 subscriptions alone, to %s %d on %d channels", method, tc.subscriptions, len(tc.channels))
					}
				})
			})
		}

		synctest.Test(t, func(t *testing.T) {
			ex := newTestExchange(t)
			seedTestAssetNames(ex)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			go func() {
				time.Sleep(100 * time.Millisecond)
				cancel()
			}()
			started := time.Now()
			assert.ErrorIs(t, ex.manageSubs(ctx, new(immediateSubscriptionConnection), wsMethodSubscribe, subscriptions(1342, wsChannelTicker)), context.Canceled, "manageSubs should return the context's error")
			assert.Equal(t, 100*time.Millisecond, time.Since(started), "manageSubs should end a pause when its context ends")
		})
	})
}

func TestManageSubGroup(t *testing.T) {
	t.Parallel()
	server := new(mockSubscriptionServer)
	ex := newHTTPTestExchange(t, serveWebsocketToken(t))
	seedTestAssetNames(ex)
	useTestCredentials(ex)
	conn := connectTestWebsocket(t, ex, wsPublicConnection, server.handle)
	ethUSD := currency.NewPairWithDelimiter("ETH", "USD", "_")
	books := &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Asset: asset.Spot, Levels: 25, Pairs: currency.Pairs{wsTestPair, wsTestDOGEPair}}
	// The cases share ex, conn and server in order, and the checks after the loop read the depths they recorded
	for _, tc := range []struct {
		name string
		sub  *subscription.Subscription
		exp  string
	}{
		{
			name: "candles",
			sub:  &subscription.Subscription{Channel: subscription.CandlesChannel, QualifiedChannel: wsChannelOHLC, Asset: asset.Spot, Interval: kline.FiveMin, Pairs: currency.Pairs{wsTestPair}},
			exp:  `{"method":"subscribe","params":{"channel":"ohlc","symbol":["BTC/USD"],"interval":5}}`,
		},
		{name: "order books", sub: books, exp: `{"method":"subscribe","params":{"channel":"book","symbol":["BTC/USD","DOGE/USD"],"depth":25}}`},
		{
			name: "level 3 order books",
			sub:  &subscription.Subscription{Channel: subscription.AllOrdersChannel, QualifiedChannel: wsChannelLevel3, Asset: asset.Spot, Levels: 10, Pairs: currency.Pairs{ethUSD}},
			exp:  `{"method":"subscribe","params":{"channel":"level3","symbol":["ETH/USD"],"depth":10,"token":"` + wsTestToken + `"}}`,
		},
		{
			name: "executions",
			sub:  &subscription.Subscription{Channel: subscription.MyOrdersChannel, QualifiedChannel: wsChannelExecutions, Authenticated: true, Params: map[string]any{"snap_orders": true, "snap_trades": false}},
			exp:  `{"method":"subscribe","params":{"channel":"executions","snap_orders":true,"snap_trades":false,"token":"` + wsTestToken + `"}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoErrorf(t, ex.manageSubGroup(t.Context(), conn, wsMethodSubscribe, subscription.List{tc.sub}), "manageSubGroup must not error subscribing to %s", tc.name)
			assertRequests(t, []string{tc.exp}, server.takeRequests())
			assert.Equalf(t, subscription.SubscribedState, tc.sub.State(), "manageSubGroup should record the %s subscription", tc.name)
		})
	}
	for _, p := range books.Pairs {
		depth, ok := ex.bookDepth(p)
		assert.Truef(t, ok, "manageSubGroup should record %s's order book depth", p)
		assert.Equalf(t, 25, depth, "manageSubGroup should record %s's subscribed depth", p)
	}
	depth, recorded := ex.bookDepth(ethUSD)
	assert.True(t, recorded, "manageSubGroup should record a level 3 order book's depth")
	assert.Equal(t, 10, depth, "manageSubGroup should record a level 3 order book's subscribed depth")
	require.NoError(t, ex.manageSubGroup(t.Context(), conn, wsMethodUnsubscribe, subscription.List{books}), "manageSubGroup must not error unsubscribing")
	assertRequests(t, []string{`{"method":"unsubscribe","params":{"channel":"book","symbol":["BTC/USD","DOGE/USD"],"depth":25}}`}, server.takeRequests())
	for _, p := range books.Pairs {
		_, ok := ex.bookDepth(p)
		assert.Falsef(t, ok, "manageSubGroup should forget %s's order book depth on unsubscribing", p)
	}
	assert.Nil(t, ex.Websocket.GetSubscription(books), "manageSubGroup should remove an unsubscribed subscription")

	t.Run("executions without snapshot settings", func(t *testing.T) {
		t.Parallel()
		privateServer := new(mockSubscriptionServer)
		private, privateConn := newPrivateSubscriptionTestExchange(t, privateServer)
		s := &subscription.Subscription{Channel: subscription.MyOrdersChannel, QualifiedChannel: wsChannelExecutions, Authenticated: true}
		require.NoError(t, private.manageSubGroup(t.Context(), privateConn, wsMethodSubscribe, subscription.List{s}), "manageSubGroup must not error")
		assertRequests(t, []string{`{"method":"subscribe","params":{"channel":"executions","token":"` + wsTestToken + `"}}`}, privateServer.takeRequests())
	})

	for _, configured := range []struct {
		name  string
		creds *accounts.Credentials
		err   error
	}{
		{name: "the same account", creds: &accounts.Credentials{Key: "test-key", Secret: testSecret}, err: request.ErrAuthRequestFailed},
		{name: "another account", creds: &accounts.Credentials{Key: "a-later-key", Secret: testSecret}, err: request.ErrAuthRequestFailed},
		{name: "no account", err: exchange.ErrCredentialsAreEmpty},
	} {
		for channel, params := range map[string]string{
			wsChannelLevel3:     `{"channel":"level3","symbol":["ETH/USD"],"depth":10,"token":"` + wsTradingTestToken + `"}`,
			wsChannelExecutions: `{"channel":"executions","token":"` + wsTradingTestToken + `"}`,
		} {
			for _, method := range []string{wsMethodSubscribe, wsMethodUnsubscribe} {
				t.Run(method+" "+channel+" its connection holds, without a new token and with "+configured.name+" configured", func(t *testing.T) {
					t.Parallel()
					heldServer := new(mockSubscriptionServer)
					tokenless, heldConn := newTokenlessPrivateSubscriptionTestExchange(t, heldServer)
					useTestWebsocketToken(tokenless)
					held := &subscription.Subscription{Channel: subscription.MyOrdersChannel, QualifiedChannel: channel, Authenticated: true}
					if channel == wsChannelLevel3 {
						held = &subscription.Subscription{Channel: subscription.AllOrdersChannel, QualifiedChannel: channel, Asset: asset.Spot, Levels: 10, Pairs: currency.Pairs{ethUSD}}
					}
					require.NoError(t, heldConn.Subscriptions().Add(held), "Add must not error")
					if method == wsMethodUnsubscribe {
						require.NoError(t, tokenless.Websocket.AddSuccessfulSubscriptions(heldConn, held), "AddSuccessfulSubscriptions must not error")
					}
					tokenless.SetCredentials(configured.creds)
					err := tokenless.manageSubGroup(t.Context(), heldConn, method, subscription.List{held})
					if method == wsMethodSubscribe && channel == wsChannelExecutions {
						assert.ErrorIs(t, err, configured.err, "manageSubGroup should not subscribe to an account feed with the token held, which can be another account's")
						assert.Empty(t, heldServer.takeRequests(), "manageSubGroup should send no subscription to an account feed without a new token")
						return
					}
					require.NoError(t, err, "manageSubGroup must not error")
					assertRequests(t, []string{`{"method":"` + method + `","params":` + params + `}`}, heldServer.takeRequests())
				})
			}
		}
	}

	refused := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/0/private/GetWebSocketsToken", r.URL.Path, "only a websocket token should be requested")
		_, _ = w.Write([]byte(`{"error":["EGeneral:Permission denied"]}`))
	})
	// A subscription on a connection that does not hold it needs a new token, whatever the one held
	useTestWebsocketToken(refused)
	executions := &subscription.Subscription{Channel: subscription.MyOrdersChannel, QualifiedChannel: wsChannelExecutions, Authenticated: true}
	err := refused.manageSubGroup(t.Context(), conn, wsMethodSubscribe, subscription.List{executions})
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "manageSubGroup should fail a subscription whose token Kraken refuses")
	assert.Empty(t, server.takeRequests(), "manageSubGroup should send no subscription without a new token")
	level3 := &subscription.Subscription{Channel: subscription.AllOrdersChannel, QualifiedChannel: wsChannelLevel3, Asset: asset.Spot, Levels: 10, Pairs: currency.Pairs{solUSDPair}}
	assert.ErrorContains(t, refused.manageSubGroup(t.Context(), conn, wsMethodSubscribe, subscription.List{level3}), "subscribe [allOrders spot SOL/USD]: ", "manageSubGroup should name a subscription whose token Kraken refuses")
	_, recorded = refused.bookDepth(solUSDPair)
	assert.True(t, recorded, "manageSubGroup should keep the order book depth of a subscription whose token Kraken refuses")

	unconnected, err := ex.Websocket.CreateTestConnection(wsPublicConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	unsent := &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Asset: asset.Spot, Levels: 10, Pairs: currency.Pairs{solUSDPair}}
	assert.ErrorContains(t, ex.manageSubGroup(t.Context(), unconnected, wsMethodSubscribe, subscription.List{unsent}), "subscribe [orderbook spot SOL/USD]: ", "manageSubGroup should return a failed send's error, naming the subscription")
	_, recorded = ex.bookDepth(solUSDPair)
	assert.True(t, recorded, "manageSubGroup should keep the order book depth of a subscription it could not send")

	// A reply that cannot be decoded fails the whole request. Serial, as the statements after the loop call
	// manageSubGroup too
	for _, reply := range []string{`{"method":"subscribe","req_id":1,"success":"yes"}`, `{"method":"subscribe","req_id":1,"result":"bad","success":true}`} {
		t.Run(reply, func(t *testing.T) {
			undecoded, undecodedConn := newSubscriptionTestExchange(t, &mockSubscriptionServer{replies: []string{reply}})
			book := &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Asset: asset.Spot, Levels: 10, Pairs: currency.Pairs{wsTestPair}}
			assert.ErrorContainsf(t, undecoded.manageSubGroup(t.Context(), undecodedConn, wsMethodSubscribe, subscription.List{book}), "subscribe [orderbook spot XBT/USD]: ", "manageSubGroup should reject the reply %s, naming the subscription", reply)
			assert.Nilf(t, undecoded.Websocket.GetSubscription(book), "manageSubGroup should not record a subscription whose reply %s it cannot decode", reply)
			_, ok := undecoded.bookDepth(wsTestPair)
			assert.Truef(t, ok, "manageSubGroup should keep the order book depth of a subscription whose reply %s it cannot decode", reply)
		})
	}

	unexpected := &mockSubscriptionServer{unexpected: true}
	ex, conn = newSubscriptionTestExchange(t, unexpected)
	tickerSub := &subscription.Subscription{Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Asset: asset.Spot, Pairs: currency.Pairs{wsTestPair}}
	err = ex.manageSubGroup(t.Context(), conn, wsMethodSubscribe, subscription.List{tickerSub})
	assert.ErrorIs(t, err, errUnexpectedSubscriptionReply, "manageSubGroup should reject a reply for a symbol it did not request")

	// Kraken's replies to a request for the 5 minute candles of BTC/USD, whose 1 minute candles the connection streamed,
	// and of ETH/USD: it streams one candle interval for a symbol on a connection, rejecting a second without naming the
	// symbol
	const (
		secondInterval    = `{"error":"Already subscribed to one ohlc interval on this symbol","method":"subscribe","req_id":2,"success":false,"time_in":"2026-10-19T07:50:24.425511Z","time_out":"2026-10-19T07:50:24.425560Z"}`
		ethAccepted       = `{"method":"subscribe","req_id":2,"result":{"channel":"ohlc","interval":5,"snapshot":false,"symbol":"ETH/USD","warnings":["timestamp is deprecated, use interval_begin"]},"success":true,"time_in":"2026-10-19T07:50:24.425511Z","time_out":"2026-10-19T07:50:24.425560Z"}`
		ethRejected       = `{"error":"Currency pair not supported ETH/USD","method":"subscribe","req_id":2,"success":false,"symbol":"ETH/USD","time_in":"2026-10-19T07:48:25.460238Z","time_out":"2026-10-19T07:48:25.460304Z"}`
		alreadySubscribed = "Already subscribed to one ohlc interval on this symbol"
	)
	for _, tc := range []struct {
		name    string
		replies []string
		err     error
		// reasons are the errors Kraken gave that the subscriptions no reply names fail with
		reasons []string
		// named is the reason of a rejection naming ETH/USD, which its subscription fails with
		named string
		// accepted is set when ETH/USD's subscription is recorded
		accepted bool
	}{
		{name: "a rejection naming no symbol", replies: []string{secondInterval, ethAccepted}, err: errAPIResponse, reasons: []string{alreadySubscribed}, accepted: true},
		{name: "a rejection naming a symbol and one naming none", replies: []string{ethRejected, secondInterval}, err: errAPIResponse, reasons: []string{alreadySubscribed}, named: "Currency pair not supported ETH/USD"},
		{name: "repeated rejections naming no symbol", replies: []string{secondInterval, secondInterval}, err: errAPIResponse, reasons: []string{alreadySubscribed}},
		{name: "distinct rejections naming no symbol", replies: []string{secondInterval, strings.Replace(secondInterval, alreadySubscribed, "Internal error", 1)}, err: errAPIResponse, reasons: []string{alreadySubscribed, "Internal error"}},
		{name: "a success naming no symbol", replies: []string{ethAccepted, strings.Replace(ethAccepted, `"symbol":"ETH/USD",`, "", 1)}, err: errUnexpectedSubscriptionReply},
		{name: "a reply naming a symbol not requested", replies: []string{secondInterval, strings.Replace(ethAccepted, "ETH/USD", "MOON/USD", 1)}, err: errUnexpectedSubscriptionReply},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := &mockSubscriptionServer{replies: tc.replies}
			ex, conn := newSubscriptionTestExchange(t, server)
			// Verbose logs the warnings of a subscription Kraken accepts
			ex.Verbose = true
			btc := &subscription.Subscription{Channel: subscription.CandlesChannel, QualifiedChannel: wsChannelOHLC, Asset: asset.Spot, Interval: kline.FiveMin, Pairs: currency.Pairs{wsTestPair}}
			eth := &subscription.Subscription{Channel: subscription.CandlesChannel, QualifiedChannel: wsChannelOHLC, Asset: asset.Spot, Interval: kline.FiveMin, Pairs: currency.Pairs{ethUSD}}
			err := ex.manageSubGroup(t.Context(), conn, wsMethodSubscribe, subscription.List{btc, eth})
			require.ErrorIsf(t, err, tc.err, "manageSubGroup must fail a request answered with %s", tc.name)
			assertRequests(t, []string{`{"method":"subscribe","params":{"channel":"ohlc","symbol":["BTC/USD","ETH/USD"],"interval":5}}`}, server.takeRequests())
			if tc.reasons != nil {
				var apiErr *APIError
				require.ErrorAsf(t, err, &apiErr, "manageSubGroup must return Kraken's error for a request answered with %s", tc.name)
				assert.Equalf(t, tc.reasons, apiErr.Errors, "the subscriptions no reply names should fail with each reason Kraken gave in %s", tc.name)
			}
			if tc.named != "" {
				assert.ErrorContainsf(t, err, tc.named, "the subscription a rejection names should fail with its reason in %s", tc.name)
			}
			assert.Nilf(t, ex.Websocket.GetSubscription(btc), "a subscription no reply accepts should not be recorded after %s", tc.name)
			if tc.accepted {
				assert.Equalf(t, subscription.SubscribedState, eth.State(), "the subscription Kraken accepted alongside %s should be recorded", tc.name)
				assert.NotNilf(t, ex.Websocket.GetSubscription(eth), "the subscription Kraken accepted alongside %s should be stored", tc.name)
				return
			}
			assert.Nilf(t, ex.Websocket.GetSubscription(eth), "no subscription should be recorded from a request answered with %s", tc.name)
		})
	}

	// A subscription holding several pairs subscribes only when Kraken accepts every one of them
	btcAccepted := strings.Replace(ethAccepted, "ETH/USD", "BTC/USD", 1)
	for _, tc := range []struct {
		name    string
		replies []string
		err     error
		reasons []string
	}{
		{name: "both pairs accepted", replies: []string{btcAccepted, ethAccepted}},
		{name: "a rejection naming no symbol", replies: []string{secondInterval, ethAccepted}, err: errAPIResponse, reasons: []string{alreadySubscribed}},
		{name: "a rejection naming one of its symbols", replies: []string{ethRejected, btcAccepted}, err: errAPIResponse, reasons: []string{"Currency pair not supported ETH/USD"}},
		{name: "one symbol answered twice and the other not at all", replies: []string{btcAccepted, btcAccepted}, err: errSubscriptionResponseMissing},
	} {
		t.Run("two-pair subscription, "+tc.name, func(t *testing.T) {
			t.Parallel()
			server := &mockSubscriptionServer{replies: tc.replies}
			multi, multiConn := newSubscriptionTestExchange(t, server)
			both := &subscription.Subscription{Channel: subscription.CandlesChannel, QualifiedChannel: wsChannelOHLC, Asset: asset.Spot, Interval: kline.FiveMin, Pairs: currency.Pairs{wsTestPair, ethUSD}}
			err := multi.manageSubGroup(t.Context(), multiConn, wsMethodSubscribe, subscription.List{both})
			assertRequests(t, []string{`{"method":"subscribe","params":{"channel":"ohlc","symbol":["BTC/USD","ETH/USD"],"interval":5}}`}, server.takeRequests())
			if tc.err == nil {
				require.NoErrorf(t, err, "manageSubGroup must not error for a subscription holding two pairs answered with %s", tc.name)
				assert.Equalf(t, subscription.SubscribedState, both.State(), "a subscription holding two pairs answered with %s should be recorded", tc.name)
				return
			}
			require.ErrorIsf(t, err, tc.err, "manageSubGroup must fail a subscription holding two pairs answered with %s", tc.name)
			if tc.reasons != nil {
				var apiErr *APIError
				require.ErrorAsf(t, err, &apiErr, "manageSubGroup must return Kraken's error for a subscription holding two pairs answered with %s", tc.name)
				assert.Equalf(t, tc.reasons, apiErr.Errors, "a subscription holding two pairs should fail with each reason Kraken gave in %s", tc.name)
			}
			assert.Nilf(t, multi.Websocket.GetSubscription(both), "a subscription holding a pair Kraken did not accept should not be recorded after %s", tc.name)
		})
	}
}

func TestSubscriptionRepliesErr(t *testing.T) {
	t.Parallel()
	const (
		alreadySubscribed = "Already subscribed to one ohlc interval on this symbol"
		ethNotSupported   = "Currency pair not supported ETH/USD"
		internal          = "Internal error"
	)
	for _, tc := range []struct {
		name    string
		replies subscriptionReplies
		symbols []string
		// reasons are the reasons the subscription fails with, and missing is set when it fails as unanswered
		reasons []string
		missing bool
	}{
		{name: "every symbol accepted", replies: subscriptionReplies{accepted: map[string]bool{"BTC/USD": true, "ETH/USD": true}}, symbols: []string{"BTC/USD", "ETH/USD"}},
		{name: "a symbol rejected", replies: subscriptionReplies{accepted: map[string]bool{"BTC/USD": true}, rejected: map[string][]string{"ETH/USD": {ethNotSupported}}}, symbols: []string{"BTC/USD", "ETH/USD"}, reasons: []string{ethNotSupported}},
		{name: "a symbol both accepted and rejected", replies: subscriptionReplies{accepted: map[string]bool{"ETH/USD": true}, rejected: map[string][]string{"ETH/USD": {internal}}}, symbols: []string{"ETH/USD"}, reasons: []string{internal}},
		{name: "symbols rejected for the same and distinct reasons", replies: subscriptionReplies{rejected: map[string][]string{"BTC/USD": {internal}, "ETH/USD": {internal, ethNotSupported}}}, symbols: []string{"BTC/USD", "ETH/USD"}, reasons: []string{internal, ethNotSupported}},
		{name: "a symbol no reply names, with rejections naming none", replies: subscriptionReplies{accepted: map[string]bool{"BTC/USD": true}, unnamed: []string{alreadySubscribed}}, symbols: []string{"BTC/USD", "ETH/USD"}, reasons: []string{alreadySubscribed}},
		{name: "a symbol no reply names, without rejections naming none", replies: subscriptionReplies{accepted: map[string]bool{"BTC/USD": true}}, symbols: []string{"BTC/USD", "ETH/USD"}, missing: true},
		{name: "a symbol rejected and another no reply names, with rejections naming none", replies: subscriptionReplies{rejected: map[string][]string{"BTC/USD": {internal}}, unnamed: []string{alreadySubscribed, internal}}, symbols: []string{"BTC/USD", "ETH/USD"}, reasons: []string{internal, alreadySubscribed}},
		{name: "a symbol rejected and another no reply names, without rejections naming none", replies: subscriptionReplies{rejected: map[string][]string{"BTC/USD": {internal}}}, symbols: []string{"BTC/USD", "ETH/USD"}, reasons: []string{internal}, missing: true},
		{name: "rejections naming no symbol, with every symbol accepted", replies: subscriptionReplies{accepted: map[string]bool{"BTC/USD": true}, unnamed: []string{alreadySubscribed}}, symbols: []string{"BTC/USD"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.replies.err(tc.symbols)
			if tc.reasons == nil && !tc.missing {
				assert.NoErrorf(t, err, "err should return nothing for %s", tc.name)
				return
			}
			if tc.reasons != nil {
				var apiErr *APIError
				if assert.ErrorAsf(t, err, &apiErr, "err should return Kraken's reasons for %s", tc.name) {
					assert.Equalf(t, tc.reasons, apiErr.Errors, "err should return each reason once for %s", tc.name)
				}
			} else {
				assert.NotErrorIsf(t, err, errAPIResponse, "err should return no reason for %s", tc.name)
			}
			if tc.missing {
				assert.ErrorIsf(t, err, errSubscriptionResponseMissing, "err should report the missing reply for %s", tc.name)
			} else {
				assert.NotErrorIsf(t, err, errSubscriptionResponseMissing, "err should not report a missing reply for %s", tc.name)
			}
		})
	}
}

func TestAppendReasons(t *testing.T) {
	t.Parallel()
	const alreadySubscribed = "Already subscribed to one ohlc interval on this symbol"
	assert.Equal(t, []string{"Internal error", alreadySubscribed}, appendReasons([]string{"Internal error"}, alreadySubscribed, "Internal error", alreadySubscribed), "appendReasons should append each reason not held, once")
	assert.Nil(t, appendReasons(nil), "appendReasons should return no reasons without any")
}

func TestSetBookDepth(t *testing.T) {
	t.Parallel()
	xbtUSD := key.NewPairAsset(asset.Spot, wsTestPair)
	xdgUSD := key.NewPairAsset(asset.Spot, wsTestDOGEPair)
	t.Run("the first depth recorded", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.setBookDepth(wsTestPair, 10)
		assert.Equal(t, map[key.PairAsset]int{xbtUSD: 10}, ex.bookDepths, "setBookDepth should record a depth under the pair's spot key")
	})
	t.Run("a pair's depth replaced whatever the pair's format", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.setBookDepth(wsTestPair, 10)
		ex.setBookDepth(currency.NewPairWithDelimiter("xbt", "usd", "/"), 100)
		assert.Equal(t, map[key.PairAsset]int{xbtUSD: 100}, ex.bookDepths, "setBookDepth should replace the depth recorded for a pair, whatever its format")
	})
	t.Run("each pair's depth kept", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.setBookDepth(wsTestPair, 10)
		ex.setBookDepth(wsTestDOGEPair, 25)
		assert.Equal(t, map[key.PairAsset]int{xbtUSD: 10, xdgUSD: 25}, ex.bookDepths, "setBookDepth should keep each pair's depth")
	})
	t.Run("each quote currency's depth kept", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.setBookDepth(wsTestPair, 10)
		ex.setBookDepth(currency.NewPairWithDelimiter("XBT", "EUR", "_"), 100)
		xbtEUR := key.PairAsset{Base: currency.XBT.Item, Quote: currency.EUR.Item, Asset: asset.Spot}
		assert.Equal(t, map[key.PairAsset]int{xbtUSD: 10, xbtEUR: 100}, ex.bookDepths, "setBookDepth should keep the depth of each pair of a base currency")
	})
	t.Run("the other pairs' depths kept when a pair's depth changes", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.setBookDepth(wsTestPair, 10)
		ex.setBookDepth(wsTestDOGEPair, 25)
		ex.setBookDepth(wsTestPair, 100)
		assert.Equal(t, map[key.PairAsset]int{xbtUSD: 100, xdgUSD: 25}, ex.bookDepths, "setBookDepth should keep the other pairs' depths when a pair's depth changes")
	})
	t.Run("a depth of 500 recorded", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.setBookDepth(wsTestPair, 500)
		assert.Equal(t, map[key.PairAsset]int{xbtUSD: 500}, ex.bookDepths, "setBookDepth should record a depth of 500 as given")
	})
	t.Run("a depth of 0 recorded", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.setBookDepth(wsTestPair, 0)
		assert.Equal(t, map[key.PairAsset]int{xbtUSD: 0}, ex.bookDepths, "setBookDepth should record a depth of 0, as an order book subscribed through the manager without one has, for its subscription to be found by that depth")
	})
}

func TestBookDepth(t *testing.T) {
	t.Parallel()
	xbtUSD := key.NewPairAsset(asset.Spot, wsTestPair)
	xbtEUR := key.PairAsset{Base: currency.XBT.Item, Quote: currency.EUR.Item, Asset: asset.Spot}
	for _, tc := range []struct {
		name   string
		depths map[key.PairAsset]int
		pair   currency.Pair
		depth  int
		ok     bool
	}{
		{name: "nothing recorded", pair: wsTestPair},
		{name: "a recorded depth", depths: map[key.PairAsset]int{xbtUSD: 100}, pair: wsTestPair, depth: 100, ok: true},
		{name: "a recorded depth whatever the pair's format", depths: map[key.PairAsset]int{xbtUSD: 100}, pair: currency.NewPairWithDelimiter("xbt", "usd", "/"), depth: 100, ok: true},
		{name: "a recorded depth of 0", depths: map[key.PairAsset]int{xbtUSD: 0}, pair: wsTestPair, ok: true},
		{name: "a recorded depth of 500", depths: map[key.PairAsset]int{xbtUSD: 500}, pair: wsTestPair, depth: 500, ok: true},
		{name: "the reverse pair's depth", depths: map[key.PairAsset]int{xbtUSD: 100}, pair: currency.NewPairWithDelimiter("USD", "XBT", "_")},
		{name: "another pair's depth", depths: map[key.PairAsset]int{xbtUSD: 100}, pair: wsTestDOGEPair},
		{name: "another quote currency's depth", depths: map[key.PairAsset]int{xbtUSD: 100}, pair: currency.NewPairWithDelimiter("XBT", "EUR", "_")},
		{name: "the depth of the pair's quote currency", depths: map[key.PairAsset]int{xbtUSD: 100, xbtEUR: 25}, pair: currency.NewPairWithDelimiter("XBT", "EUR", "_"), depth: 25, ok: true},
		{name: "a depth recorded for futures", depths: map[key.PairAsset]int{{Base: xbtUSD.Base, Quote: xbtUSD.Quote, Asset: asset.Futures}: 100}, pair: wsTestPair},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := &Exchange{bookDepths: tc.depths}
			depth, ok := ex.bookDepth(tc.pair)
			assert.Equal(t, tc.depth, depth, "bookDepth should return the depth recorded for the pair's spot order book")
			assert.Equal(t, tc.ok, ok, "bookDepth should report whether a depth is recorded for the pair's spot order book")
		})
	}
}

func TestClearBookDepths(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	ex.setBookDepth(wsTestPair, 10)
	ex.clearBookDepths(&subscription.Subscription{QualifiedChannel: wsChannelTicker, Pairs: currency.Pairs{wsTestPair}})
	_, ok := ex.bookDepth(wsTestPair)
	assert.True(t, ok, "clearBookDepths should keep the depth for a channel without a book")
	ex.clearBookDepths(&subscription.Subscription{QualifiedChannel: wsChannelBook, Levels: 10, Pairs: currency.Pairs{wsTestPair}})
	_, ok = ex.bookDepth(wsTestPair)
	assert.False(t, ok, "clearBookDepths should forget an order book's depth")

	ex.setBookDepth(wsTestPair, 10)
	ex.level3BooksMu.Lock()
	ex.level3Books = map[key.PairAsset]*level3Book{{Base: wsTestPair.Base.Item, Quote: wsTestPair.Quote.Item, Asset: asset.Spot}: {}}
	ex.level3BooksMu.Unlock()
	ex.clearBookDepths(&subscription.Subscription{QualifiedChannel: wsChannelLevel3, Levels: 10, Pairs: currency.Pairs{wsTestPair}})
	_, ok = ex.bookDepth(wsTestPair)
	assert.False(t, ok, "clearBookDepths should forget a level 3 order book's depth")
	ex.level3BooksMu.Lock()
	assert.Empty(t, ex.level3Books, "clearBookDepths should forget a level 3 order book")
	ex.level3BooksMu.Unlock()

	for channel, levels := range map[string]int{wsChannelBook: 25, wsChannelLevel3: 100} {
		t.Run(channel+" requested at another depth since", func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			ex.setBookDepth(wsTestPair, 10)
			ex.clearBookDepths(&subscription.Subscription{QualifiedChannel: channel, Levels: levels, Pairs: currency.Pairs{wsTestPair}})
			depth, _ := ex.bookDepth(wsTestPair)
			assert.Equal(t, 10, depth, "clearBookDepths should keep the depth another call has requested the book at since")
		})
	}
}

func TestWebsocketProcessStatus(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	require.NoError(t, ex.wsProcessStatus(t.Context(), &wsChannelMessage{Data: json.RawMessage(`[{"system":"online","api_version":"v2","connection_id":12893948,"version":"2.0.9"}]`)}), "wsProcessStatus must not error for an online engine")
	assert.Equal(t, []any{&WebsocketStatus{System: "online", APIVersion: "v2", ConnectionID: 12893948, Version: "2.0.9"}}, relayed(ex), "wsProcessStatus should relay the status")
	err := ex.wsProcessStatus(t.Context(), &wsChannelMessage{Data: json.RawMessage(`[{"system":"maintenance"}]`)})
	assert.ErrorIs(t, err, errSystemNotOnline, "wsProcessStatus should report an engine that is not online")
	assert.Equal(t, []any{&WebsocketStatus{System: "maintenance"}}, relayed(ex), "wsProcessStatus should relay a status that is not online")
	assert.Error(t, ex.wsProcessStatus(t.Context(), &wsChannelMessage{Data: json.RawMessage(`"online"`)}), "wsProcessStatus should reject data that is not a list")

	t.Run("a status its receiver changes", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ex := newTestExchange(t)
			overwriteRelayed[WebsocketStatus](t, ex)
			assert.NoError(t, ex.wsProcessStatus(t.Context(), &wsChannelMessage{Data: json.RawMessage(`[{"system":"online"}]`)}), "wsProcessStatus should not error for an online engine, whatever its receiver makes of the status")
		})
	})
}

// bookMessage decodes a book fixture line, returning the message and its only order book
func bookMessage(t *testing.T, line []byte) (*wsChannelMessage, *WebsocketBook) {
	t.Helper()
	var msg wsChannelMessage
	require.NoError(t, json.Unmarshal(line, &msg), "Unmarshal must not error for the message")
	var books []WebsocketBook
	require.NoError(t, json.Unmarshal(msg.Data, &books), "Unmarshal must not error for the order books")
	require.Len(t, books, 1, "the message must hold one order book")
	return &msg, &books[0]
}

func TestWebsocketProcessBook(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	seedTestAssetNames(ex)
	// The fixture's book was recorded with a depth of 10
	ex.setBookDepth(wsTestPair, 10)
	lines := fixtureLines(t, "testdata/wsBook.jsonl")
	for i, line := range lines[:3] {
		msg, _ := bookMessage(t, line)
		require.NoErrorf(t, ex.wsProcessBook(t.Context(), nil, msg), "wsProcessBook must not error for line %d", i+1)
	}
	_, update := bookMessage(t, lines[3])
	book, err := ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
	require.NoError(t, err, "GetOrderbook must not error")
	assert.Len(t, book.Bids, 10, "wsProcessBook should keep the subscribed depth of bids")
	assert.Len(t, book.Asks, 10, "wsProcessBook should keep the subscribed depth of asks")

	update.Checksum++
	data, err := json.Marshal([]WebsocketBook{*update})
	require.NoError(t, err, "Marshal must not error")
	err = ex.wsProcessBook(t.Context(), nil, &wsChannelMessage{Type: "update", Data: data})
	assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "wsProcessBook should reject an update failing its checksum")
	_, err = ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
	assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "wsProcessBook should invalidate a book failing its checksum")
	assert.ErrorIs(t, ex.wsProcessBook(t.Context(), nil, &wsChannelMessage{Type: wsTypeSnapshot, Data: json.RawMessage(`[{"symbol":"BTCUSD"}]`)}), errInvalidSymbol, "wsProcessBook should reject an unknown symbol")
	assert.Error(t, ex.wsProcessBook(t.Context(), nil, &wsChannelMessage{Data: json.RawMessage(`"bad"`)}), "wsProcessBook should reject data that is not a list")

	t.Run("book resubscription", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ex, server := newTestExchange(t), new(mockSubscriptionServer)
			seedTestAssetNames(ex)
			conn := useBubbleWebsocket(t, ex, wsPublicConnection, server.handle)
			s := &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Asset: asset.Spot, Levels: 10, Pairs: currency.Pairs{wsTestPair}}
			require.NoError(t, ex.subscribeForConnection(t.Context(), conn, subscription.List{s}), "subscribeForConnection must not error")
			server.takeRequests()
			snapshot, _ := bookMessage(t, lines[0])
			require.NoError(t, ex.wsProcessBook(t.Context(), conn, snapshot), "wsProcessBook must load the snapshot")
			rest, err := ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
			require.NoError(t, err, "GetOrderbook must not error")
			require.NoError(t, rest.Process(), "Process must load the book as REST does")

			update, applied := bookMessage(t, lines[1])
			require.ErrorIs(t, ex.wsProcessBook(t.Context(), conn, update), orderbook.ErrOrderbookInvalid, "wsProcessBook must return the book's refusal")
			synctest.Wait()
			assert.Equal(t, bookResubscription, server.takeRequests(), "wsProcessBook should resubscribe a book that refuses an update, unsubscribing first")
			assert.Equal(t, subscription.SubscribedState, s.State(), "the book should be subscribed again")
			next, _ := bookMessage(t, lines[2])
			assert.NoError(t, ex.wsProcessBook(t.Context(), conn, next), "wsProcessBook should drop updates until a new snapshot")
			synctest.Wait()
			assert.Empty(t, server.takeRequests(), "wsProcessBook should not resubscribe for an update it drops")

			require.NoError(t, ex.wsProcessBook(t.Context(), conn, snapshot), "wsProcessBook must load the new snapshot")
			require.NoError(t, ex.wsProcessBook(t.Context(), conn, update), "wsProcessBook must accept updates again")
			stored, err := ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
			require.NoError(t, err, "GetOrderbook must not error")
			assert.Equal(t, applied.Checksum, bookChecksum(stored), "wsProcessBook should apply updates again")

			fillRelay(t, ex)
			assert.ErrorContains(t, ex.wsProcessBook(t.Context(), conn, next), "channel buffer is full", "wsProcessBook should return the error relaying a book")
			synctest.Wait()
			assert.Empty(t, server.takeRequests(), "wsProcessBook should not resubscribe a book it could not relay, which is still valid")
		})
	})
}

func TestWebsocketLoadBookSnapshot(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	ex.setBookDepth(wsTestPair, 10)
	_, snapshot := bookMessage(t, fixtureLines(t, "testdata/wsBook.jsonl")[0])
	require.NoError(t, ex.wsLoadBookSnapshot(t.Context(), wsTestPair, snapshot), "wsLoadBookSnapshot must not error")
	book, err := ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
	require.NoError(t, err, "GetOrderbook must not error")
	assert.Len(t, book.Bids, 10, "wsLoadBookSnapshot should load each bid")
	assert.Equal(t, snapshot.Timestamp, book.LastUpdated, "wsLoadBookSnapshot should stamp the book with the snapshot's time")

	snapshot.Checksum++
	assert.ErrorIs(t, ex.wsLoadBookSnapshot(t.Context(), wsTestPair, snapshot), errChecksumMismatch, "wsLoadBookSnapshot should reject a snapshot failing its checksum")
	_, err = ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
	assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "wsLoadBookSnapshot should invalidate a snapshot failing its checksum")

	t.Run("a bid at a price of 0", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		ex.setBookDepth(wsTestPair, 1000)
		_, snapshot := bookMessage(t, fixtureLines(t, "testdata/wsBook.jsonl")[0])
		levels := len(snapshot.Bids)
		// Kraken reports a bid resting below the pair's precision at a price of 0, as it reported SHIB/EUR's on 31 October 2026
		var zero WebsocketBookLevel
		require.NoError(t, json.Unmarshal([]byte(`{"price":0.0,"qty":8000000.0}`), &zero), "Unmarshal must not error")
		snapshot.Bids = append(snapshot.Bids, zero)
		require.NoError(t, ex.wsLoadBookSnapshot(t.Context(), wsTestPair, snapshot), "wsLoadBookSnapshot must not error for a bid at a price of 0")
		book, err := ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
		require.NoError(t, err, "GetOrderbook must not error")
		assert.Len(t, book.Bids, levels, "wsLoadBookSnapshot should leave out a bid at a price of 0")

		// An update of that level alone, which the book never held, leaves the book as it is, however much it reports.
		// The cases update ex's book in order, and the statements after the loop use the book the last one read
		for _, quantity := range []string{"0.0", "9000000.0"} {
			t.Run(quantity, func(t *testing.T) {
				var level WebsocketBookLevel
				require.NoError(t, json.Unmarshal([]byte(`{"price":0.0,"qty":`+quantity+`}`), &level), "Unmarshal must not error")
				require.NoErrorf(t, ex.wsUpdateBook(t.Context(), wsTestPair, &WebsocketBook{Bids: []WebsocketBookLevel{level}, Timestamp: snapshot.Timestamp.Add(time.Second), Checksum: snapshot.Checksum}), "wsUpdateBook must not error for quantity %s at a price of 0", quantity)
				book, err = ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
				require.NoErrorf(t, err, "GetOrderbook must not error after an update of quantity %s at a price of 0", quantity)
				assert.Lenf(t, book.Bids, levels, "wsUpdateBook should leave the book as it was for quantity %s at a price of 0", quantity)
			})
		}

		// An update of that level and another applies the other
		var changed WebsocketBookLevel
		require.NoError(t, json.Unmarshal([]byte(`{"price":`+book.Bids[0].StrPrice+`,"qty":1.5}`), &changed), "Unmarshal must not error")
		expected := book.Bids[0]
		bids := slices.Clone(book.Bids)
		bids[0] = wsBookLevels([]WebsocketBookLevel{changed})[0]
		update := &WebsocketBook{Bids: []WebsocketBookLevel{zero, changed}, Timestamp: snapshot.Timestamp.Add(2 * time.Second), Checksum: bookChecksum(&orderbook.Book{Bids: bids, Asks: book.Asks})}
		require.NoError(t, ex.wsUpdateBook(t.Context(), wsTestPair, update), "wsUpdateBook must not error for an update of a level at a price of 0 and another")
		book, err = ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
		require.NoError(t, err, "GetOrderbook must not error")
		assert.Equal(t, expected.Price, book.Bids[0].Price, "wsUpdateBook should keep the other level's price")
		assert.Equal(t, 1.5, book.Bids[0].Amount, "wsUpdateBook should apply the other level")
	})
	t.Run("snapshots failing their checksum", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		seedTestAssetNames(ex)
		snapshot := func(checksum uint32) []byte {
			return []byte(`{"channel":"book","type":"snapshot","data":[{"symbol":"BTC/USD","bids":[{"price":100.0,"qty":1.0}],"asks":[{"price":101.0,"qty":1.0}],"checksum":` +
				strconv.FormatUint(uint64(checksum), 10) + `,"timestamp":"2026-10-13T00:00:00Z"}]}`)
		}
		require.ErrorIs(t, ex.wsHandleData(t.Context(), nil, snapshot(1)), errChecksumMismatch, "wsHandleData must reject a snapshot failing its checksum")
		assert.Empty(t, relayed(ex), "a snapshot failing its checksum should not be relayed")
		_, err := ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
		assert.ErrorIs(t, err, orderbook.ErrDepthNotFound, "a snapshot failing its checksum should not be stored")
		assert.ErrorIs(t, ex.wsHandleData(t.Context(), nil, snapshot(0)), errChecksumMismatch, "wsHandleData should reject a snapshot whose checksum of zero does not match")

		valid := bookChecksum(&orderbook.Book{
			Bids: orderbook.Levels{bookLevel(100, "100.0", 1, "1.0")},
			Asks: orderbook.Levels{bookLevel(101, "101.0", 1, "1.0")},
		})
		require.NoError(t, ex.wsHandleData(t.Context(), nil, snapshot(valid)), "wsHandleData must load a snapshot passing its checksum")
		relayed(ex)
		// A full relay must not stop a later snapshot's checksum from being checked
		fillRelay(t, ex)
		require.ErrorIs(t, ex.wsHandleData(t.Context(), nil, snapshot(1)), errChecksumMismatch, "wsHandleData must reject a snapshot failing its checksum while the relay is full")
		_, err = ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "a snapshot failing its checksum should leave the stored book invalid")
	})
	t.Run("a snapshot without a time", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		ex.setBookDepth(wsTestPair, 10)
		_, first := bookMessage(t, fixtureLines(t, "testdata/wsBook.jsonl")[0])
		require.NoError(t, ex.wsLoadBookSnapshot(t.Context(), wsTestPair, first), "wsLoadBookSnapshot must load the first snapshot")
		loaded, err := ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
		require.NoError(t, err, "GetOrderbook must not error")

		// The book is subscribed to again at another depth, and its snapshot passes its checksum but carries no time
		ex.setBookDepth(wsTestPair, 25)
		var second WebsocketBook
		require.NoError(t, json.Unmarshal([]byte(`{"symbol":"BTC/USD","bids":[{"price":100.0,"qty":1.0}],"asks":[{"price":101.0,"qty":1.0}]}`), &second), "Unmarshal must not error")
		second.Checksum = bookChecksum(&orderbook.Book{Bids: wsBookLevels(second.Bids), Asks: wsBookLevels(second.Asks)})
		require.ErrorIs(t, ex.wsLoadBookSnapshot(t.Context(), wsTestPair, &second), orderbook.ErrLastUpdatedNotSet, "wsLoadBookSnapshot must refuse a snapshot without a time")
		stored, err := ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
		require.NoError(t, err, "GetOrderbook must not error")
		assert.Equal(t, loaded, stored, "a refused snapshot should leave the previous book with its levels, options and time")
	})
	t.Run("consistent reads while snapshots load", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		// Each snapshot holds as many levels a side as its depth and is timed by its depth, so a book read holding one
		// snapshot's levels with the other's depth or time is caught
		snapshots := make(map[int]*WebsocketBook, 2)
		for _, depth := range []int{10, 25} {
			bids, asks := make([]string, depth), make([]string, depth)
			for i := range depth {
				bids[i] = `{"price":` + strconv.Itoa(1000-i) + `.0,"qty":1.0}`
				asks[i] = `{"price":` + strconv.Itoa(1001+i) + `.0,"qty":1.0}`
			}
			b := new(WebsocketBook)
			require.NoError(t, json.Unmarshal([]byte(`{"symbol":"BTC/USD","bids":[`+strings.Join(bids, ",")+`],"asks":[`+strings.Join(asks, ",")+`]}`), b), "Unmarshal must not error")
			b.Timestamp = time.Unix(int64(depth), 0)
			b.Checksum = bookChecksum(&orderbook.Book{Bids: wsBookLevels(b.Bids), Asks: wsBookLevels(b.Asks)})
			snapshots[depth] = b
		}
		ex.setBookDepth(wsTestPair, 10)
		require.NoError(t, ex.wsLoadBookSnapshot(t.Context(), wsTestPair, snapshots[10]), "wsLoadBookSnapshot must load the first snapshot")

		var mixed atomic.Int64
		done := make(chan struct{})
		var readers sync.WaitGroup
		for range 4 {
			readers.Go(func() {
				for {
					select {
					case <-done:
						return
					default:
					}
					b, err := ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
					if !assert.NoError(t, err, "GetOrderbook should not error while snapshots load") {
						return
					}
					if len(b.Bids) != b.MaxDepth || len(b.Asks) != b.MaxDepth || !b.LastUpdated.Equal(time.Unix(int64(b.MaxDepth), 0)) {
						mixed.Add(1)
					}
				}
			})
		}
		for i := range 1000 {
			depth := 25
			if i%2 != 0 {
				depth = 10
			}
			ex.setBookDepth(wsTestPair, depth)
			if !assert.NoErrorf(t, ex.wsLoadBookSnapshot(t.Context(), wsTestPair, snapshots[depth]), "wsLoadBookSnapshot should load snapshot %d", i+1) {
				break
			}
			relayed(ex)
		}
		close(done)
		readers.Wait()
		assert.Zero(t, mixed.Load(), "no book read should hold one snapshot's levels with the other's depth or time")
	})
}

func TestWebsocketUpdateBook(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	ex.setBookDepth(wsTestPair, 10)
	lines := fixtureLines(t, "testdata/wsBook.jsonl")
	_, snapshot := bookMessage(t, lines[0])
	_, update := bookMessage(t, lines[1])
	assert.ErrorIs(t, ex.wsUpdateBook(t.Context(), wsTestPair, update), orderbook.ErrDepthNotFound, "wsUpdateBook should reject an update before a snapshot")
	require.NoError(t, ex.wsLoadBookSnapshot(t.Context(), wsTestPair, snapshot), "wsLoadBookSnapshot must not error")
	require.NoError(t, ex.wsUpdateBook(t.Context(), wsTestPair, update), "wsUpdateBook must not error for an update passing its checksum")
	book, err := ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
	require.NoError(t, err, "GetOrderbook must not error")
	assert.Equal(t, update.Timestamp, book.LastUpdated, "wsUpdateBook should stamp the book with the update's time")

	t.Run("an update failing its checksum", func(t *testing.T) {
		t.Parallel()
		_, next := bookMessage(t, lines[2])
		next.Checksum++
		refusal := ex.wsUpdateBook(t.Context(), wsTestPair, next)
		assert.ErrorIs(t, refusal, orderbook.ErrOrderbookInvalid, "wsUpdateBook should reject an update failing its checksum")
		assert.NoError(t, ex.wsUpdateBook(t.Context(), wsTestPair, next), "wsUpdateBook should drop updates to an invalid book")
		_, err := ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
		assert.Equal(t, refusal, err, "wsUpdateBook should return the stored book's error and leave the book invalid")
		assert.NotErrorIs(t, err, errChecksumMismatch, "wsUpdateBook should add nothing to the stored book's error")
	})
}

func TestWebsocketBookDepthChange(t *testing.T) {
	t.Parallel()
	// side returns n levels of quantity 1 from price, each a step further from the best
	side := func(price, step float64, n int) orderbook.Levels {
		l := make(orderbook.Levels, n)
		for i := range l {
			p := price + step*float64(i)
			l[i] = bookLevel(p, strconv.FormatFloat(p, 'f', 1, 64), 1, "1.0")
		}
		return l
	}
	levelsJSON := func(l orderbook.Levels) string {
		s := make([]string, len(l))
		for i := range l {
			s[i] = `{"price":` + l[i].StrPrice + `,"qty":` + l[i].StrAmount + `}`
		}
		return "[" + strings.Join(s, ",") + "]"
	}
	// message returns a book message sending bids and asks, with the checksum of Kraken's book after it: bookBids and
	// bookAsks
	message := func(msgType string, bids, asks, bookBids, bookAsks orderbook.Levels) []byte {
		checksum := strconv.FormatUint(uint64(bookChecksum(&orderbook.Book{Bids: bookBids, Asks: bookAsks})), 10)
		return []byte(`{"channel":"book","type":"` + msgType + `","data":[{"symbol":"BTC/USD","bids":` + levelsJSON(bids) + `,"asks":` + levelsJSON(asks) +
			`,"checksum":` + checksum + `,"timestamp":"2026-10-16T00:00:00Z"}]}`)
	}
	for _, tc := range []struct {
		name          string
		first, second int
		// updates holds the bids each update sends, and bids the bids Kraken's book holds after each
		updates, bids []orderbook.Levels
	}{
		{
			name:  "deeper",
			first: 10, second: 25,
			updates: []orderbook.Levels{
				{bookLevel(100, "100.0", 2, "2.0")},
				// Removing the best bid brings the 11th into the top 10, and the 26th into the subscribed depth
				{bookLevel(100, "100.0", 0, "0.0"), bookLevel(75, "75.0", 1, "1.0")},
			},
			bids: []orderbook.Levels{
				append(orderbook.Levels{bookLevel(100, "100.0", 2, "2.0")}, side(99, -1, 24)...),
				side(99, -1, 25),
			},
		},
		{
			name:  "shallower",
			first: 25, second: 10,
			updates: []orderbook.Levels{
				// A new best bid pushes the 10th out of the subscribed depth, which Kraken sends no update for
				{bookLevel(100.5, "100.5", 1, "1.0")},
				// The level pushed out has since left Kraken's book unseen, so removing the best bid brings the next, 90.0,
				// into the subscribed depth
				{bookLevel(100.5, "100.5", 0, "0.0"), bookLevel(90, "90.0", 1, "1.0")},
			},
			bids: []orderbook.Levels{
				append(orderbook.Levels{bookLevel(100.5, "100.5", 1, "1.0")}, side(100, -1, 9)...),
				append(side(100, -1, 9), bookLevel(90, "90.0", 1, "1.0")),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, conn := newSubscriptionTestExchange(t, new(mockSubscriptionServer))
			book := func(depth int) *subscription.Subscription {
				return &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Asset: asset.Spot, Levels: depth, Pairs: currency.Pairs{wsTestPair}}
			}
			first := book(tc.first)
			require.NoError(t, ex.subscribeForConnection(t.Context(), conn, subscription.List{first}), "subscribeForConnection must not error")
			bids, asks := side(100, -1, tc.first), side(101, 1, tc.first)
			require.NoError(t, ex.wsHandleData(t.Context(), conn, message(wsTypeSnapshot, bids, asks, bids, asks)), "wsHandleData must load the first snapshot")
			require.NoError(t, ex.unsubscribeForConnection(t.Context(), conn, subscription.List{first}), "unsubscribeForConnection must not error")

			require.NoError(t, ex.subscribeForConnection(t.Context(), conn, subscription.List{book(tc.second)}), "subscribeForConnection must not error")
			bids, asks = side(100, -1, tc.second), side(101, 1, tc.second)
			require.NoError(t, ex.wsHandleData(t.Context(), conn, message(wsTypeSnapshot, bids, asks, bids, asks)), "wsHandleData must load the second snapshot")
			for i := range tc.updates {
				require.NoErrorf(t, ex.wsHandleData(t.Context(), conn, message("update", tc.updates[i], nil, tc.bids[i], asks)), "wsHandleData must apply update %d at the depth subscribed with", i+1)
			}
			stored, err := ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
			require.NoError(t, err, "GetOrderbook must not error")
			assert.Equal(t, tc.bids[len(tc.bids)-1], stored.Bids, "the bids should be those of Kraken's book at the depth subscribed with")
			assert.Equal(t, asks, stored.Asks, "the asks should be those of Kraken's book at the depth subscribed with")
		})
	}
}

func TestWebsocketLevel3BookRoundTrip(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	// The pair's book moves from the level3 channel to the book channel and back, at a depth of 10 on each
	ex.setBookDepth(wsTestPair, 10)
	level3 := level3Message(t, fixtureLines(t, "testdata/wsLevel3.jsonl")[0])
	_, level2 := bookMessage(t, fixtureLines(t, "testdata/wsBook.jsonl")[0])
	require.NoError(t, ex.wsLevel3Book(t.Context(), wsTestPair, true, level3), "wsLevel3Book must load the level 3 snapshot")
	require.NoError(t, ex.wsLoadBookSnapshot(t.Context(), wsTestPair, level2), "wsLoadBookSnapshot must load the level 2 snapshot")
	book, err := ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
	require.NoError(t, err, "GetOrderbook must not error")
	assert.Equal(t, 10, book.MaxDepth, "the level 2 book should take its snapshot's depth")
	assert.False(t, book.PriceDuplication, "the level 2 book should not allow duplicate prices")

	require.NoError(t, ex.wsLevel3Book(t.Context(), wsTestPair, true, level3), "wsLevel3Book must load the level 3 snapshot again")
	book, err = ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
	require.NoError(t, err, "GetOrderbook must not error")
	assert.Len(t, book.Bids, len(level3.Bids), "the level 3 book should hold each bid order as a level")
	assert.Zero(t, book.MaxDepth, "the level 3 book should take its snapshot's depth")
	assert.True(t, book.PriceDuplication, "the level 3 book should allow duplicate prices")
	assert.NoError(t, book.Validate(), "the level 3 book should validate with the orders that share a price")
}

func TestResubscribeOrderbook(t *testing.T) { //nolint:tparallel // a case sets the process-wide log hook, so only the others run in parallel
	spot, level3, futures := fixtureLines(t, "testdata/wsBook.jsonl"), fixtureLines(t, "testdata/wsLevel3.jsonl"), fixtureLines(t, "testdata/wsFutures.jsonl")
	level3Book := func(depth int, p currency.Pair) *subscription.Subscription {
		return &subscription.Subscription{Channel: subscription.AllOrdersChannel, QualifiedChannel: wsChannelLevel3, Asset: asset.Spot, Levels: depth, Pairs: currency.Pairs{p}}
	}
	for _, tc := range []struct {
		name, connection string
		serve            mockws.WsMockFunc
		// subs hold the book first. One call makes a request for each, so it is still in progress as the book's subscription is
		// stored
		subs     subscription.List
		snapshot []byte
		// unloaded has the book fail without having loaded
		unloaded                    bool
		failing                     []byte
		err                         error
		callRequests, retryRequests []string
	}{
		{
			name:       "a spot book",
			connection: wsPublicConnection,
			serve:      new(mockSubscriptionServer).handle,
			subs: subscription.List{
				{Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Asset: asset.Spot, Levels: 10, Pairs: currency.Pairs{wsTestPair}},
				{Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Asset: asset.Spot, Pairs: currency.Pairs{wsTestPair}},
				{Channel: subscription.AllTradesChannel, QualifiedChannel: wsChannelTrade, Asset: asset.Spot, Pairs: currency.Pairs{wsTestPair}},
			},
			snapshot: spot[0],
			failing:  bytes.Replace(spot[1], []byte("3437785338"), []byte("3437785337"), 1),
			err:      orderbook.ErrOrderbookInvalid,
			callRequests: []string{
				`{"method":"subscribe","params":{"channel":"book","symbol":["BTC/USD"],"depth":10}}`,
				`{"method":"subscribe","params":{"channel":"ticker","symbol":["BTC/USD"]}}`,
				`{"method":"subscribe","params":{"channel":"trade","symbol":["BTC/USD"]}}`,
			},
			retryRequests: bookResubscription,
		},
		{
			name:       "a level 3 book",
			connection: wsLevel3Connection,
			serve:      new(mockSubscriptionServer).handle,
			subs:       subscription.List{level3Book(10, wsTestPair), level3Book(100, wsTestDOGEPair), level3Book(1000, currency.NewPairWithDelimiter("ETH", "USD", "_"))},
			unloaded:   true,
			failing:    bytes.Replace(level3[0], []byte("1063832831"), []byte("1063832830"), 1),
			err:        errChecksumMismatch,
			callRequests: []string{
				`{"method":"subscribe","params":{"channel":"level3","symbol":["BTC/USD"],"depth":10,"token":"` + wsTestToken + `"}}`,
				`{"method":"subscribe","params":{"channel":"level3","symbol":["DOGE/USD"],"depth":100,"token":"` + wsTestToken + `"}}`,
				`{"method":"subscribe","params":{"channel":"level3","symbol":["ETH/USD"],"depth":1000,"token":"` + wsTestToken + `"}}`,
			},
			retryRequests: []string{
				`{"method":"unsubscribe","params":{"channel":"level3","symbol":["BTC/USD"],"depth":10,"token":"` + wsTestToken + `"}}`,
				`{"method":"subscribe","params":{"channel":"level3","symbol":["BTC/USD"],"depth":10,"token":"` + wsTestToken + `"}}`,
			},
		},
		{
			name:       "a futures book",
			connection: wsFuturesConnection,
			serve:      new(mockFuturesServer).handle,
			subs: subscription.List{
				futuresSubscription(subscription.OrderbookChannel, wsFuturesFeedBook, futuresTestPair),
				futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker, futuresTestPair),
				futuresSubscription(subscription.AllTradesChannel, wsFuturesFeedTrade, futuresTestPair),
			},
			snapshot: futures[3],
			failing:  futures[5],
			err:      errFuturesSequenceGap,
			callRequests: []string{
				`{"event":"subscribe","feed":"book","product_ids":["PF_XBTUSD"]}`,
				`{"event":"subscribe","feed":"ticker","product_ids":["PF_XBTUSD"]}`,
				`{"event":"subscribe","feed":"trade","product_ids":["PF_XBTUSD"]}`,
			},
			retryRequests: futuresBookResubscription,
		},
	} {
		for _, state := range []struct {
			name string
			// failing holds the requests being answered when the book fails. Answers to the first and fifth store its subscription,
			// and the fourth's removes it
			failing                  []int
			requestedAgain, reloaded bool
			// dropped has the book's connection drop its subscription as Kraken answers the retry, as when Kraken refuses a
			// caller unsubscribing the book meanwhile
			dropped bool
			retries int
		}{
			{name: "failing before its subscription is stored", failing: []int{1}, retries: 1},
			{name: "failing once its subscription is stored", failing: []int{2}, retries: 1},
			{name: "failing until its retry unsubscribes it", failing: []int{1, 2, 3, 4}, retries: 1},
			{name: "failing again as its retry subscribes to it", failing: []int{1, 5}, retries: 2},
			{name: "failing, then requested by a later call", failing: []int{1}, requestedAgain: true},
			{name: "failing, then loaded over REST", failing: []int{1}, reloaded: true, retries: 1},
			{name: "failing, then dropped by its connection", failing: []int{1}, dropped: true, retries: 1},
		} {
			t.Run(tc.name+" "+state.name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					var tokens atomic.Int64
					serveToken := serveWebsocketToken(t)
					ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
						// A retry refused a new token goes with the one held
						if tokens.Add(1) > int64(len(tc.subs)) {
							_, err := w.Write([]byte(`{"error":["EService:Unavailable"]}`))
							assert.NoError(t, err, "Write should not error")
							return
						}
						serveToken(w, r)
					})
					seedTestAssetNames(ex)
					subs, handle := tc.subs.Clone(), ex.wsHandleData
					book := subs[0]
					if book.Asset == asset.Futures {
						handle = ex.wsFuturesHandleData
					}
					var conn websocket.Connection
					var requests []string
					conn = useBubbleWebsocket(t, ex, tc.connection, func(tb testing.TB, msg []byte, w *gws.Conn) error {
						tb.Helper()
						requests = append(requests, string(jsonparser.Delete(slices.Clone(msg), "req_id")))
						assert.False(tb, callReturned(ex.lastBookCall(book.Pairs[0], book.Asset)), "the book's last call should be in progress while Kraken answers")
						if slices.Contains(state.failing, len(requests)) {
							if !tc.unloaded {
								assert.NoError(tb, handle(t.Context(), conn, tc.snapshot), "the book should load")
							}
							assert.ErrorIs(tb, handle(t.Context(), conn, tc.failing), tc.err, "the book should fail")
							if state.requestedAgain {
								// Still in progress once the call that made this request has returned
								time.AfterFunc(10*time.Second, ex.startSubscribing(subscription.List{book}))
							}
							if state.reloaded {
								assert.NoError(tb, (&orderbook.Book{Exchange: ex.Name, Pair: book.Pairs[0], Asset: book.Asset, Bids: orderbook.Levels{{Price: 1, Amount: 1}}}).Process(), "the book should load over REST")
							}
						}
						// Long enough for a retry that doesn't wait to act before the request is answered, and for the manager to
						// record the call's subscriptions before Kraken answers the retry
						time.Sleep(time.Second)
						if state.dropped && len(requests) == 5 {
							assert.NoError(tb, conn.Subscriptions().Remove(book), "Remove should not error")
						}
						return tc.serve(tb, msg, w)
					})
					require.NoError(t, ex.Websocket.SubscribeToChannels(t.Context(), conn, subs), "SubscribeToChannels must not error")
					time.Sleep(time.Minute)
					synctest.Wait()
					exp := slices.Concat(tc.callRequests, slices.Repeat(tc.retryRequests, state.retries))
					assert.Equal(t, exp, requests, "resubscribeOrderbook should resubscribe the book once the call returns, unless a later call has requested it")
					assert.Equal(t, subscription.SubscribedState, book.State(), "the book should be subscribed")
					assert.Same(t, book, ex.Websocket.GetSubscription(book), "the book's subscription should be stored")
					assert.Same(t, book, conn.Subscriptions().Get(book), "the book's connection should hold its subscription")
					if tc.connection == wsLevel3Connection {
						assert.Equal(t, int64(len(subs)+state.retries), tokens.Load(), "each level 3 subscription should request a token")
					}
				})
			})
		}
	}

	for name, requested := range map[string]bool{"a book no call has requested": false, "a book whose call left it without a subscription": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// A retry left waiting would keep the bubble from ending, which fails the test
			synctest.Test(t, func(t *testing.T) {
				ex, server := newTestExchange(t), new(mockSubscriptionServer)
				seedTestAssetNames(ex)
				conn := useBubbleWebsocket(t, ex, wsPublicConnection, server.handle)
				// Another pair's book has a subscription
				require.NoError(t, ex.subscribeForConnection(t.Context(), conn, subscription.List{{Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Asset: asset.Spot, Levels: 10, Pairs: currency.Pairs{wsTestPair}}}), "subscribeForConnection must not error")
				server.takeRequests()
				book := &subscription.Subscription{QualifiedChannel: wsChannelBook, Asset: asset.Spot, Levels: 10, Pairs: currency.Pairs{wsTestDOGEPair}}
				if requested {
					ex.startSubscribing(subscription.List{book})()
				}
				ex.resubscribeOrderbook(conn, book)
				time.Sleep(time.Minute)
				synctest.Wait()
				assert.Empty(t, server.takeRequests(), "resubscribeOrderbook should not resubscribe a book without a subscription")
			})
		})
	}

	// Not parallel, as the log hook and config are process-wide. logtest.Capture would drop a retry's lines, which a
	// goroutine of its own logs
	t.Run("a retry's error logged", func(t *testing.T) {
		var m sync.Mutex
		var logged []string
		require.NoError(t, log.SetGlobalLogConfig(log.GenDefaultSettings()), "SetGlobalLogConfig must not error")
		log.SetCustomLogHook(func(_, _ string, a ...any) bool {
			m.Lock()
			defer m.Unlock()
			logged = append(logged, fmt.Sprint(a...))
			return true
		})
		t.Cleanup(func() {
			log.SetCustomLogHook(nil)
			assert.NoError(t, log.SetGlobalLogConfig(&log.Config{}), "SetGlobalLogConfig should not error")
		})
		for _, tc := range []struct {
			name     string
			rejected map[string]string
			requests int
			exp      []string
		}{
			{name: "accepted", requests: 5},
			{
				name:     "refused",
				rejected: map[string]string{"BTC/USD": "Subscription Not Found"},
				requests: 2,
				exp:      []string{"[XBT_USD] spot order book: unsubscribe orderbook spot XBT/USD: API error response: Subscription Not Found"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					ex := newTestExchange(t)
					seedTestAssetNames(ex)
					server := new(mockSubscriptionServer)
					conn := useBubbleWebsocket(t, ex, wsPublicConnection, server.handle)
					book := &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Asset: asset.Spot, Levels: 10, Pairs: currency.Pairs{wsTestPair}}
					require.NoError(t, ex.subscribeForConnection(t.Context(), conn, subscription.List{book}), "subscribeForConnection must not error")
					server.rejected = tc.rejected
					// A refused retry leaves the book resubscribing, which the next finds. One left waiting would keep the bubble
					// from ending, which fails the test
					for range 2 {
						ex.resubscribeOrderbook(conn, book)
						time.Sleep(time.Minute)
						synctest.Wait()
					}
					assert.Len(t, server.takeRequests(), tc.requests, "resubscribeOrderbook should send no request for a book already resubscribing")
					m.Lock()
					defer m.Unlock()
					var got []string
					for _, line := range logged {
						if retry, ok := strings.CutPrefix(line, ex.Name+" resubscribing to the "); ok {
							got = append(got, retry)
						}
					}
					assert.Equal(t, tc.exp, got, "resubscribeOrderbook should log the error of a retry Kraken refuses, once")
				})
			})
		}
	})
}

func TestBookSubscriptionKeyMatch(t *testing.T) {
	t.Parallel()
	k := bookSubscriptionKey{&subscription.Subscription{QualifiedChannel: wsChannelBook, Asset: asset.Spot, Levels: 10, Pairs: currency.Pairs{wsTestPair}}}
	for _, tc := range []struct {
		name  string
		sub   *subscription.Subscription
		match bool
	}{
		{"the standard channel name", &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Asset: asset.Spot, Levels: 10, Pairs: currency.Pairs{wsTestPair}}, true},
		{"Kraken's channel name", &subscription.Subscription{Channel: wsChannelBook, QualifiedChannel: wsChannelBook, Asset: asset.Spot, Levels: 10, Pairs: currency.Pairs{wsTestPair}}, true},
		{"another channel", &subscription.Subscription{Channel: subscription.AllOrdersChannel, QualifiedChannel: wsChannelLevel3, Asset: asset.Spot, Levels: 10, Pairs: currency.Pairs{wsTestPair}}, false},
		{"another asset", &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Asset: asset.Futures, Levels: 10, Pairs: currency.Pairs{wsTestPair}}, false},
		{"another pair", &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Asset: asset.Spot, Levels: 10, Pairs: currency.Pairs{wsTestDOGEPair}}, false},
		{"another depth", &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Asset: asset.Spot, Levels: 25, Pairs: currency.Pairs{wsTestPair}}, true},
		{"a key without a subscription", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.match, k.Match(subscription.ExactKey{Subscription: tc.sub}), "Match should return %t for %s", tc.match, tc.name)
		})
	}
}

func TestBookSubscriptionKeyGetSubscription(t *testing.T) {
	t.Parallel()
	s := &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Asset: asset.Spot, Levels: 10, Pairs: currency.Pairs{wsTestPair}}
	assert.Same(t, s, bookSubscriptionKey{s}.GetSubscription(), "GetSubscription should return the key's subscription")
	assert.Nil(t, bookSubscriptionKey{}.GetSubscription(), "GetSubscription should return nil for a key without a subscription")
}

// badChecksumBookSnapshot is a BTC/USD book snapshot failing its checksum
const badChecksumBookSnapshot = `{"channel":"book","type":"snapshot","data":[{"symbol":"BTC/USD","bids":[{"price":100.0,"qty":1.0}],"asks":[{"price":101.0,"qty":1.0}],"checksum":1,"timestamp":"2026-10-16T00:00:00Z"}]}`

func TestResubscribeOrderbookReceivingConnection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// replaced has a caller resubscribe the second connection with a subscription equal to its own. The manager then holds
		// the new one, and the connection's store still holds the old
		replaced bool
	}{
		{"its subscription", false},
		{"a subscription equal to it", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// The connections hold the same book under different names, so a search by its channel alone finds the first
			// connection's subscription, even when the book fails on the second
			ex := newTestExchange(t)
			seedTestAssetNames(ex)
			useTestWebsocket(t, ex, "")
			setups := unthrottledConnectionSetups(t, ex)
			public := slices.IndexFunc(setups, func(s *websocket.ConnectionSetup) bool { return s.MessageFilter == wsPublicConnection })
			require.NotEqual(t, -1, public, "connectionSetups must return the public connection")
			servers := []*mockSubscriptionServer{new(mockSubscriptionServer), new(mockSubscriptionServer)}
			subs := subscription.List{
				{Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Asset: asset.Spot, Levels: 10, Pairs: currency.Pairs{wsTestPair}},
				{Channel: wsChannelBook, QualifiedChannel: wsChannelBook, Asset: asset.Spot, Levels: 10, Pairs: currency.Pairs{wsTestPair}},
			}
			filters := []string{"first", "second"}
			for i := range subs {
				s, sub := *setups[public], subs[i]
				s.URL, s.MessageFilter = newMockWebsocketURL(t, servers[i].handle), filters[i]
				s.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return subscription.List{sub}, nil }
				require.NoErrorf(t, ex.Websocket.SetupNewConnection(&s), "SetupNewConnection must not error for the %s connection", filters[i])
			}
			require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must subscribe without error")
			conn, err := ex.Websocket.GetConnection(filters[1])
			require.NoError(t, err, "GetConnection must not error")
			if tc.replaced {
				subs[1] = subs[1].Clone()
				require.NoError(t, ex.Websocket.ResubscribeToChannel(t.Context(), conn, subs[1]), "ResubscribeToChannel must not error")
				require.NotSame(t, subs[1], conn.Subscriptions().Get(subs[1]), "the second connection's store must still hold the old subscription")
			} else {
				require.Same(t, subs[1], conn.Subscriptions().Get(subs[1]), "the second connection's store must hold its subscription")
			}
			for _, server := range servers {
				server.takeRequests()
			}

			require.ErrorIs(t, ex.wsHandleData(t.Context(), conn, []byte(badChecksumBookSnapshot)), errChecksumMismatch, "wsHandleData must reject the book")
			requireResubscribed(t, ex, servers[1], subs[1], bookResubscription)
			assert.Empty(t, servers[0].takeRequests(), "the first connection should not be resubscribed")
			assert.Equal(t, subscription.SubscribedState, subs[0].State(), "the first connection's subscription should stay subscribed")
		})
	}
}

func TestResubscribeOrderbookStaleConnectionSubscription(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// refused has Kraken refuse the first subscription's resubscription, after which a caller subscribes to the book
		// again. Otherwise the caller resubscribes to it, with a subscription equal to the first
		refused    bool
		staleState subscription.State
	}{
		{"refused, then subscribed to again", true, subscription.UnsubscribedState},
		{"resubscribed by an equal subscription", false, subscription.SubscribedState},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			refusing := &mockSubscriptionServer{rejected: map[string]string{"BTC/USD": "Currency pair not supported BTC/USD"}}
			server := new(mockSubscriptionServer)
			var refuse atomic.Bool
			ex := newTestExchange(t)
			seedTestAssetNames(ex)
			ex.Features.Subscriptions = subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Levels: 10}}
			useTestWebsocket(t, ex, newMockWebsocketURL(t, func(tb testing.TB, msg []byte, w *gws.Conn) error {
				tb.Helper()
				if method, err := jsonparser.GetString(msg, "method"); err == nil && method == wsMethodSubscribe && refuse.Load() {
					return refusing.handle(tb, msg, w)
				}
				return server.handle(tb, msg, w)
			}), wsPublicConnection)
			require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must subscribe without error")
			conn, err := ex.Websocket.GetConnection(wsPublicConnection)
			require.NoError(t, err, "GetConnection must not error")
			subs := ex.Websocket.GetSubscriptions()
			require.Len(t, subs, 1, "Connect must make one subscription")
			stale := subs[0]
			live := &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelBook, Asset: asset.Spot, Levels: 10, Pairs: currency.Pairs{wsTestPair}}
			if tc.refused {
				refuse.Store(true)
				require.ErrorIs(t, ex.Websocket.ResubscribeToChannel(t.Context(), conn, stale), errAPIResponse, "ResubscribeToChannel must return Kraken's refusal")
				refuse.Store(false)
				require.ErrorIs(t, ex.Websocket.SubscribeToChannels(t.Context(), conn, subscription.List{live}), subscription.ErrDuplicate, "SubscribeToChannels must report the subscription the connection's store still holds")
			} else {
				require.NoError(t, ex.Websocket.ResubscribeToChannel(t.Context(), conn, live), "ResubscribeToChannel must not error")
			}
			require.Same(t, live, ex.Websocket.GetSubscription(live), "the manager must hold the new subscription")
			require.Same(t, stale, conn.Subscriptions().Get(stale), "the connection's store must still hold the old subscription")
			server.takeRequests()

			require.ErrorIs(t, ex.wsHandleData(t.Context(), conn, []byte(badChecksumBookSnapshot)), errChecksumMismatch, "wsHandleData must reject the book")
			requireResubscribed(t, ex, server, live, bookResubscription)
			assert.Equal(t, tc.staleState, stale.State(), "the old subscription should not be resubscribed")
		})
	}
}

// level3Message decodes a level 3 fixture line's only order book
func level3Message(t *testing.T, line []byte) *WebsocketLevel3Book {
	t.Helper()
	var msg wsChannelMessage
	require.NoError(t, json.Unmarshal(line, &msg), "Unmarshal must not error for the message")
	var books []WebsocketLevel3Book
	require.NoError(t, json.Unmarshal(msg.Data, &books), "Unmarshal must not error for the level 3 order books")
	require.Len(t, books, 1, "the message must hold one level 3 order book")
	return &books[0]
}

func TestWebsocketLevel3Book(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	ex.setBookDepth(wsTestPair, 10)
	lines := fixtureLines(t, "testdata/wsLevel3.jsonl")
	assert.ErrorIs(t, ex.wsLevel3Book(t.Context(), wsTestPair, false, level3Message(t, lines[1])), errLevel3OutOfSync, "wsLevel3Book should reject an update before a snapshot")
	snapshot := level3Message(t, lines[0])
	require.NoError(t, ex.wsLevel3Book(t.Context(), wsTestPair, true, snapshot), "wsLevel3Book must load a snapshot")
	book, err := ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
	require.NoError(t, err, "GetOrderbook must not error")
	assert.Len(t, book.Bids, len(snapshot.Bids), "wsLevel3Book should load each bid order as a level")
	assert.Len(t, book.Asks, len(snapshot.Asks), "wsLevel3Book should load each ask order as a level")
	assert.Equal(t, snapshot.Timestamp, book.LastUpdated, "wsLevel3Book should stamp the book with the snapshot's time")
	snapshot.Timestamp = time.Time{}
	loading := time.Now()
	require.NoError(t, ex.wsLevel3Book(t.Context(), wsTestPair, true, snapshot), "wsLevel3Book must load a snapshot without a timestamp")
	book, err = ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
	require.NoError(t, err, "GetOrderbook must not error")
	assert.WithinRange(t, book.LastUpdated, loading, time.Now(), "wsLevel3Book should stamp a book without a timestamp when it is loaded")
	bids := len(snapshot.Bids)
	snapshot.Bids = append(snapshot.Bids, level3Order(t, "", "B0", "0.0", "8000000"))
	require.NoError(t, ex.wsLevel3Book(t.Context(), wsTestPair, true, snapshot), "wsLevel3Book must load a snapshot holding an order priced 0")
	book, err = ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
	require.NoError(t, err, "GetOrderbook must not error")
	assert.Len(t, book.Bids, bids, "wsLevel3Book should leave out an order priced 0")

	require.NoError(t, ex.wsLevel3Book(t.Context(), wsTestPair, true, level3Message(t, lines[0])), "wsLevel3Book must load a snapshot")
	update := level3Message(t, lines[1])
	update.Checksum++
	assert.ErrorIs(t, ex.wsLevel3Book(t.Context(), wsTestPair, false, update), errChecksumMismatch, "wsLevel3Book should reject an update failing its checksum")
	_, err = ex.Websocket.Orderbook.GetOrderbook(wsTestPair, asset.Spot)
	assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "wsLevel3Book should invalidate a book failing its checksum")
	ex.level3BooksMu.Lock()
	assert.Empty(t, ex.level3Books, "wsLevel3Book should forget a book failing its checksum")
	ex.level3BooksMu.Unlock()
}

func TestLevel3BookApply(t *testing.T) {
	t.Parallel()
	b := &level3Book{
		bids: []WebsocketLevel3Order{level3Order(t, "", "B1", "100", "1"), level3Order(t, "", "B2", "99", "1")},
		asks: []WebsocketLevel3Order{level3Order(t, "", "A1", "101", "1"), level3Order(t, "", "A2", "102", "1")},
	}
	update := &WebsocketLevel3Book{
		Bids: []WebsocketLevel3Order{level3Order(t, "add", "B3", "100", "2")},
		Asks: []WebsocketLevel3Order{level3Order(t, "delete", "A1", "101", "1")},
	}
	require.NoError(t, b.apply(update, 1), "apply must not error")
	assert.Equal(t, []WebsocketLevel3Order{level3Order(t, "", "B1", "100", "1"), level3Order(t, "", "B3", "100", "2")}, b.bids, "apply should add an order behind its price's and keep the bids' first level")
	assert.Equal(t, []WebsocketLevel3Order{level3Order(t, "", "A2", "102", "1")}, b.asks, "apply should delete an order")
	assert.ErrorIs(t, b.apply(&WebsocketLevel3Book{Bids: []WebsocketLevel3Order{level3Order(t, "delete", "B9", "100", "1")}}, 1), errLevel3OutOfSync, "apply should reject a bid event for an order it does not hold")
	assert.ErrorIs(t, b.apply(&WebsocketLevel3Book{Asks: []WebsocketLevel3Order{level3Order(t, "modify", "A9", "102", "1")}}, 1), errLevel3OutOfSync, "apply should reject an ask event for an order it does not hold")
}

func TestInsertLevel3Order(t *testing.T) {
	t.Parallel()
	higher := func(price, other float64) bool { return price > other }
	var orders []WebsocketLevel3Order
	for _, o := range []WebsocketLevel3Order{
		level3Order(t, "", "B1", "100", "1"),
		level3Order(t, "", "B2", "99", "1"),
		level3Order(t, "", "B3", "100", "2"),
		level3Order(t, "", "B4", "101", "1"),
	} {
		orders = insertLevel3Order(orders, &o, higher)
	}
	ids := make([]string, len(orders))
	for i := range orders {
		ids[i] = orders[i].OrderID
	}
	assert.Equal(t, []string{"B4", "B1", "B3", "B2"}, ids, "insertLevel3Order should queue each order behind those at its price and better prices")
}

func TestAppendBookLevel(t *testing.T) {
	t.Parallel()
	first := bookLevel(43001, "43001.0", 1, "1")
	for _, tc := range []struct {
		name, price, quantity string
		exp                   orderbook.Levels
	}{
		{"the digits Kraken sent kept", "43000.50000", "0.05000000", orderbook.Levels{first, bookLevel(43000.5, "43000.50000", 0.05, "0.05000000")}},
		{"a quantity of 0 kept", "43000.5", "0.00000000", orderbook.Levels{first, bookLevel(43000.5, "43000.5", 0, "0.00000000")}},
		{"a price of 0 left out", "0.00000", "2", orderbook.Levels{first}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := level3Order(t, "", "", tc.price, tc.quantity)
			assert.Equal(t, tc.exp, appendBookLevel(orderbook.Levels{first}, o.LimitPrice, o.Quantity), "appendBookLevel should append a priced level after those before it")
		})
	}
}

func TestLevel3Levels(t *testing.T) {
	t.Parallel()
	exp := orderbook.Levels{bookLevel(0.1, "0.10", 1.5, "1.50000000"), bookLevel(0.09, "0.09", 2, "2")}
	assert.Equal(t, exp, level3Levels([]WebsocketLevel3Order{level3Order(t, "", "B1", "0.10", "1.50000000"), level3Order(t, "", "B2", "0.09", "2")}), "level3Levels should convert each order to a level, keeping the digits sent")
	assert.Empty(t, level3Levels(nil), "level3Levels should return no levels without orders")
	assert.Equal(t, exp, level3Levels([]WebsocketLevel3Order{level3Order(t, "", "B1", "0.10", "1.50000000"), level3Order(t, "", "B2", "0.09", "2"), level3Order(t, "", "B3", "0.0", "8000000")}), "level3Levels should leave out an order priced 0")
}

func TestWebsocketProcessCandles(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	seedTestAssetNames(ex)
	msg := &wsChannelMessage{
		Timestamp: time.Date(2026, 10, 9, 0, 35, 0, 0, time.UTC),
		Data: json.RawMessage(`[{"symbol":"BTC/USD","open":81700,"high":81800,"low":81600,"close":81750,"vwap":81710,"trades":10,"volume":1.5,"interval_begin":"2026-10-09T00:34:00Z","interval":1},` +
			`{"symbol":"BTC/USD","open":81750,"high":81760,"low":81740,"close":81755,"vwap":81752,"trades":2,"volume":0.1,"interval_begin":"2026-10-09T00:35:00Z","interval":1}]`),
	}
	require.NoError(t, ex.wsProcessCandles(t.Context(), msg), "wsProcessCandles must not error")
	exp := []any{
		kline.Item{Exchange: t.Name(), Pair: wsTestPair, Asset: asset.Spot, Interval: kline.OneMin, Candles: []kline.Candle{
			{Time: time.Date(2026, 10, 9, 0, 34, 0, 0, time.UTC), Open: 81700, High: 81800, Low: 81600, Close: 81750, Volume: 1.5, QuoteVolume: 122565},
		}},
		kline.Item{Exchange: t.Name(), Pair: wsTestPair, Asset: asset.Spot, Interval: kline.OneMin, Candles: []kline.Candle{
			{Time: time.Date(2026, 10, 9, 0, 35, 0, 0, time.UTC), Open: 81750, High: 81760, Low: 81740, Close: 81755, Volume: 0.1, QuoteVolume: 8175.2, ValidationIssues: kline.PartialCandle},
		}},
	}
	assert.Equal(t, exp, relayed(ex), "wsProcessCandles should relay each candle with its quote volume, the volume at the volume weighted average price, marking one whose interval had not ended as partial")
	fillRelay(t, ex)
	assert.ErrorContains(t, ex.wsProcessCandles(t.Context(), msg), "channel buffer is full", "wsProcessCandles should return the error relaying a candle")
	relayed(ex)
	assert.ErrorIs(t, ex.wsProcessCandles(t.Context(), &wsChannelMessage{Data: json.RawMessage(`[{"symbol":"BTCUSD","interval":1}]`)}), errInvalidSymbol, "wsProcessCandles should reject an unknown symbol")
	assert.ErrorIs(t, ex.wsProcessCandles(t.Context(), &wsChannelMessage{Data: json.RawMessage(`[{"symbol":"BTC/USD","interval":2}]`)}), kline.ErrUnsupportedInterval, "wsProcessCandles should reject an interval Kraken does not stream")
	assert.Error(t, ex.wsProcessCandles(t.Context(), &wsChannelMessage{Data: json.RawMessage(`"bad"`)}), "wsProcessCandles should reject data that is not a list")
}

func TestWebsocketProcessTrades(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	seedTestAssetNames(ex)
	msg := &wsChannelMessage{Data: json.RawMessage(`[{"symbol":"BTC/USD","side":"sell","price":81776.6,"qty":0.0005,"ord_type":"market","trade_id":110760690,"timestamp":"2026-10-09T00:34:21.060761Z"}]`)}
	require.NoError(t, ex.wsProcessTrades(t.Context(), msg), "wsProcessTrades must not error")
	exp := []any{[]trade.Data{{Exchange: t.Name(), CurrencyPair: wsTestPair, AssetType: asset.Spot, TID: "110760690", Side: order.Sell, Price: 81776.6, Amount: 0.0005, Timestamp: time.Date(2026, 10, 9, 0, 34, 21, 60761000, time.UTC)}}}
	assert.Equal(t, exp, relayed(ex), "wsProcessTrades should relay the trades")
	assert.ErrorIs(t, ex.wsProcessTrades(t.Context(), &wsChannelMessage{Data: json.RawMessage(`[{"symbol":"BTC/USD","side":"up"}]`)}), order.ErrSideIsInvalid, "wsProcessTrades should reject an unknown side")
	assert.ErrorIs(t, ex.wsProcessTrades(t.Context(), &wsChannelMessage{Data: json.RawMessage(`[{"symbol":"BTCUSD","side":"buy"}]`)}), errInvalidSymbol, "wsProcessTrades should reject an unknown symbol")
	assert.Error(t, ex.wsProcessTrades(t.Context(), &wsChannelMessage{Data: json.RawMessage(`"bad"`)}), "wsProcessTrades should reject data that is not a list")
	ex.Features.Enabled.TradeFeed = false
	assert.NoError(t, ex.wsProcessTrades(t.Context(), &wsChannelMessage{Data: json.RawMessage(`"bad"`)}), "wsProcessTrades should ignore trades with the trade feed and trade saving disabled")
	assert.Empty(t, relayed(ex), "wsProcessTrades should relay nothing with the trade feed and trade saving disabled")
}

func TestWebsocketProcessInstruments(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	require.NoError(t, ex.wsProcessInstruments(t.Context(), &wsChannelMessage{Data: json.RawMessage(`{"assets":[],"pairs":[]}`)}), "wsProcessInstruments must not error")
	assert.Equal(t, []any{&WebsocketInstruments{Assets: []WebsocketInstrumentAsset{}, Pairs: []WebsocketInstrumentPair{}}}, relayed(ex), "wsProcessInstruments should relay the reference data")
	assert.Error(t, ex.wsProcessInstruments(t.Context(), &wsChannelMessage{Data: json.RawMessage(`[]`)}), "wsProcessInstruments should reject data that is not an object")
}

func TestWebsocketProcessExecutions(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	seedTestAssetNames(ex)
	ex.Features.Enabled.FillsFeed = true
	ex.Websocket.Fills.Setup(true, ex.Websocket.DataHandler)
	fillTime := time.Date(2023, 9, 22, 10, 33, 5, 709993000, time.UTC)
	const fillExecution = `{"order_id":"OK4GJX-KSTLS-7DZZO5","exec_id":"TGBB7L-HT5LX-J3BZ4A","exec_type":"trade","trade_id":62887576,"symbol":"BTC/USD","side":"sell","last_qty":0.005,"last_price":26599.9,"liquidity_ind":"t","cost":132.9995,"fees":[{"asset":"USD","qty":0.3458}],"timestamp":"2023-09-22T10:33:05.709993Z"}`
	msg := &wsChannelMessage{Data: json.RawMessage(`[` + fillExecution + `]`)}
	require.NoError(t, ex.wsProcessExecutions(t.Context(), msg), "wsProcessExecutions must not error")
	got := relayed(ex)
	require.Len(t, got, 2, "wsProcessExecutions must relay the order update and its fill")
	fillUpdate, ok := got[0].(*order.Detail)
	require.True(t, ok, "wsProcessExecutions must relay the order update first")
	assert.Equal(t, "OK4GJX-KSTLS-7DZZO5", fillUpdate.OrderID, "wsProcessExecutions should relay the order's update")
	exp := []fill.Data{{ID: "TGBB7L-HT5LX-J3BZ4A", Timestamp: fillTime, Exchange: t.Name(), AssetType: asset.Spot, CurrencyPair: wsTestPair, Side: order.Sell, OrderID: "OK4GJX-KSTLS-7DZZO5", TradeID: "62887576", Price: 26599.9, Amount: 0.005}}
	assert.Equal(t, exp, got[1], "wsProcessExecutions should relay the trade as a fill")

	// An order reported cancelled with nothing filled is not read over REST, which this exchange would make to Kraken
	require.NoError(t, ex.wsProcessExecutions(t.Context(), &wsChannelMessage{Data: json.RawMessage(`[{"order_id":"OZJW0T-MIQ3C-5NATAU","exec_type":"canceled","order_status":"canceled","cum_qty":0,"timestamp":"2023-09-22T10:33:06Z"}]`)}), "wsProcessExecutions must not error for a cancellation")
	got = relayed(ex)
	require.Len(t, got, 1, "wsProcessExecutions must relay a cancellation's order update alone")
	assert.IsType(t, &order.Detail{}, got[0], "wsProcessExecutions should relay the cancelled order's update")
	assert.ErrorIs(t, ex.wsProcessExecutions(t.Context(), &wsChannelMessage{Data: json.RawMessage(`[{"side":"up"}]`)}), order.ErrSideIsInvalid, "wsProcessExecutions should reject an execution it cannot convert")
	assert.Empty(t, relayed(ex), "wsProcessExecutions should relay nothing for an execution it cannot convert")
	assert.Error(t, ex.wsProcessExecutions(t.Context(), &wsChannelMessage{Data: json.RawMessage(`"bad"`)}), "wsProcessExecutions should reject data that is not a list")

	// An execution that cannot be converted does not hold back the rest of the message
	err := ex.wsProcessExecutions(t.Context(), &wsChannelMessage{Data: json.RawMessage(`[{"order_id":"OAIYAU-LGI3M-PFM5VW","side":"up"},` + fillExecution + `]`)})
	assert.ErrorIs(t, err, order.ErrSideIsInvalid, "wsProcessExecutions should report an execution it cannot convert")
	got = relayed(ex)
	require.Len(t, got, 2, "wsProcessExecutions must relay the order update and fill after an execution it cannot convert")
	d, ok := got[0].(*order.Detail)
	require.True(t, ok, "wsProcessExecutions must relay the order update after an execution it cannot convert")
	assert.Equal(t, fillUpdate, d, "wsProcessExecutions should relay the same update after an execution it cannot convert")
	assert.Equal(t, exp, got[1], "wsProcessExecutions should relay the fill after an execution it cannot convert")

	t.Run("a snapshot with an execution it cannot convert", func(t *testing.T) {
		t.Parallel()
		server := &finishedSpotOrdersServer{replies: []string{permissionDeniedReply}}
		ex := newHTTPTestExchange(t, server.handle(t))
		seedTestAssetNames(ex)
		ex.spotOrders.interval = time.Millisecond
		err := ex.wsProcessExecutions(t.Context(), &wsChannelMessage{Type: wsTypeSnapshot, Data: json.RawMessage(`[{"order_id":"` + finishedSpotOrderID + `","side":"up"},` + fillExecution + `]`)})
		assert.ErrorIs(t, err, order.ErrSideIsInvalid, "wsProcessExecutions should report the execution it cannot convert")
		got := relayed(ex)
		require.Len(t, got, 1, "wsProcessExecutions must relay the execution after it")
		d, ok := got[0].(*order.Detail)
		require.Truef(t, ok, "wsProcessExecutions must relay an order update, not %T", got[0])
		require.Len(t, d.Trades, 1, "wsProcessExecutions must relay the execution's trade")
		assert.Equal(t, "TGBB7L-HT5LX-J3BZ4A", d.Trades[0].TID, "wsProcessExecutions should relay the execution after it")
		assert.Equal(t, [][]string{{finishedSpotOrderID}}, server.allReads(t, ex), "wsProcessExecutions should have an order read whose own entry it cannot convert")
	})

	tradeReport := func(executionID string, quantity, fee float64, state string) string {
		return fmt.Sprintf(`{"order_id":%q,"cl_ord_id":"buy","exec_id":%q,"exec_type":"trade","symbol":"BTC/USD","side":"buy","last_qty":%v,"last_price":26599.9,"fees":[{"asset":"USD","qty":%v}],%s}`, finishedSpotOrderID, executionID, quantity, fee, state)
	}
	openOrder := func(quantity uint64) string {
		return fmt.Sprintf(`{"order_id":%q,"exec_type":"new","symbol":"BTC/USD","side":"buy","order_qty":%d,"cum_qty":4,"order_status":"partially_filled"}`, finishedSpotOrderID, quantity)
	}
	lastFill := tradeReport("TFEYXB-5OO6U-H7NFC5", 6, 0.415, `"order_status":"filled","cum_qty":10`)
	const unfilledOrder = `{"order_id":"OAIYAU-LGI3M-PFM5VW","exec_type":"new","symbol":"BTC/USD","side":"buy","order_qty":1,"order_status":"new"}`
	for name, messages := range map[string][]struct {
		msgType, reports string
		fee              float64
	}{
		"the fee of an order that snapshots list while open and once filled": {
			{wsTypeSnapshot, tradeReport("TGBB7L-HT5LX-J3BZ4A", 4, 0.2766, `"order_status":"filled"`) + "," + openOrder(10), 0.2766},
			{"update", lastFill, 0.6916},
			{wsTypeSnapshot, lastFill + "," + tradeReport("TGBB7L-HT5LX-J3BZ4A", 4, 0.2766, `"order_status":"filled","cum_qty":4`), 0.6916},
		},
		"the fee of an order whose fill a later snapshot leaves out, and which is then cancelled": {
			{"update", tradeReport("TGBB7L-HT5LX-J3BZ4A", 4, 0.2766, `"order_status":"partially_filled","cum_qty":4`), 0.2766},
			{wsTypeSnapshot, openOrder(10), 0.2766},
			{"update", `{"order_id":"` + finishedSpotOrderID + `","exec_type":"canceled","cum_qty":4,"order_status":"canceled"}`, 0.2766},
		},
		"the fee of an order whose fills a snapshot lists latest first, ahead of the order": {
			{wsTypeSnapshot, tradeReport("TFEYXB-5OO6U-H7NFC5", 3, 0.2075, `"order_status":"filled"`) + "," + tradeReport("TGBB7L-HT5LX-J3BZ4A", 1, 0.0691, `"order_status":"filled"`) + "," + openOrder(10), 0.2766},
		},
		// Other orders' fills, which put the missing trades past the latest 50 a snapshot lists, are left out
		"the fee of an order whose first fill is never listed, with a live fill and one while disconnected after it": {
			{wsTypeSnapshot, openOrder(12), 0},
			{"update", tradeReport("TGBB7L-HT5LX-J3BZ4A", 4, 0.2766, `"order_status":"partially_filled","cum_qty":8`), 0},
			{wsTypeSnapshot, unfilledOrder + "," + tradeReport("TFEYXB-5OO6U-H7NFC5", 4, 0.2766, `"order_status":"filled"`), 0},
		},
		"the fee of an order whose first fill is never listed, with one while disconnected after it": {
			{wsTypeSnapshot, openOrder(8), 0},
			{wsTypeSnapshot, tradeReport("TGBB7L-HT5LX-J3BZ4A", 4, 0.2766, `"order_status":"filled"`) + "," + unfilledOrder, 0},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// Without credentials, no order that finishes is read over REST
			ex := newKeylessTestExchange(t)
			seedTestAssetNames(ex)
			for _, msg := range messages {
				require.NoError(t, ex.wsProcessExecutions(t.Context(), &wsChannelMessage{Type: msg.msgType, Data: json.RawMessage("[" + msg.reports + "]")}), "wsProcessExecutions must not error")
				updates := relayed(ex)
				require.Lenf(t, updates, strings.Count(msg.reports, `"order_id"`), "wsProcessExecutions must relay each report of the %s", msg.msgType)
				for _, payload := range updates {
					d, ok := payload.(*order.Detail)
					require.Truef(t, ok, "wsProcessExecutions must relay order updates alone, not %T", payload)
					assert.Equalf(t, msg.fee, d.Fee, "each report of the %s should be relayed with the fees of its order's fills", msg.msgType)
				}
			}
		})
	}

	t.Run("the fee of an order the API key may not query", func(t *testing.T) {
		t.Parallel()
		server := &finishedSpotOrdersServer{replies: []string{permissionDeniedReply}}
		ex := newHTTPTestExchange(t, server.handle(t))
		seedTestAssetNames(ex)
		ex.spotOrders.interval = time.Millisecond
		useConnectedRefreshers(ex)
		// Another order finished while the connection was down, so the snapshot leaves it out
		ex.spotFees = map[string]spotOrderFees{"OAIYAU-LGI3M-PFM5VW": {}}
		const first = `{"order_id":"` + finishedSpotOrderID + `","exec_id":"TGBB7L-HT5LX-J3BZ4A","exec_type":"trade","symbol":"BTC/USD","side":"buy","last_qty":4,"last_price":26599.9,"order_status":"partially_filled","cum_qty":4,"fees":[{"asset":"USD","qty":0.2766}]}`
		stored := &order.Detail{Exchange: ex.Name, AssetType: asset.Spot, OrderID: finishedSpotOrderID, Pair: spotTestPair, Side: order.Buy, Amount: 10}
		for _, msg := range []*wsChannelMessage{
			{Type: "update", Data: json.RawMessage(`[` + first + `]`)},
			// A reconnection's snapshot repeats the fill
			{Type: wsTypeSnapshot, Data: json.RawMessage(`[` + first + `]`)},
			{Type: "update", Data: json.RawMessage(`[{"order_id":"` + finishedSpotOrderID + `","exec_id":"TFEYXB-5OO6U-H7NFC5","exec_type":"trade","symbol":"BTC/USD","side":"buy","last_qty":6,"last_price":26599.9,"order_status":"filled","cum_qty":10,"fees":[{"asset":"USD","qty":0.415}]},` +
				`{"order_id":"` + finishedSpotOrderID + `","exec_type":"filled","order_status":"filled","cum_qty":10}]`)},
		} {
			require.NoError(t, ex.wsProcessExecutions(t.Context(), msg), "wsProcessExecutions must not error")
		}
		for _, payload := range relayed(ex) {
			d, ok := payload.(*order.Detail)
			require.Truef(t, ok, "wsProcessExecutions must relay order updates alone, not %T", payload)
			require.NoError(t, stored.UpdateOrderFromDetail(d), "UpdateOrderFromDetail must not error")
		}
		assert.Empty(t, ex.spotFees, "wsProcessExecutions should keep the fees of no order that has finished")
		assert.Equal(t, 0.6916, stored.Fee, "the order should be stored with the fees of all its fills")
		assert.Equal(t, currency.USD, stored.FeeAsset, "the order's fee should be stored in the quote currency")
		assert.Equal(t, [][]string{{finishedSpotOrderID}}, server.allReads(t, ex), "the order should be read once for its fee")
	})

	t.Run("several orders, a snapshot between their fills", func(t *testing.T) {
		t.Parallel()
		const otherOrderID, missedOrderID, lastOrderID = "OAIYAU-LGI3M-PFM5VW", "OQCLML-BW3P3-BUCMWZ", "OZJW0T-MIQ3C-5NATAU"
		const cancelledOrderID, nextCancelledOrderID = "OM5CRX-N2HAL-GFGWE9", "OLUMT4-UTEGU-ZYM7E9"
		orderIDs := []string{finishedSpotOrderID, otherOrderID, missedOrderID, lastOrderID, cancelledOrderID, nextCancelledOrderID}
		// Three messages have orders read, which can share a read
		server := &finishedSpotOrdersServer{replies: slices.Repeat([]string{permissionDeniedReply}, 3)}
		ex := newHTTPTestExchange(t, server.handle(t))
		seedTestAssetNames(ex)
		ex.spotOrders.interval = time.Millisecond
		useConnectedRefreshers(ex)
		ex.Features.Enabled.FillsFeed = true
		ex.Websocket.Fills.Setup(true, ex.Websocket.DataHandler)
		fills := []fill.Data{
			{ID: "first", CurrencyPair: wsTestPair, OrderID: finishedSpotOrderID, ClientOrderID: "buy", TradeID: "1", Side: order.Buy, Price: 100, Amount: 4},
			{ID: "second", CurrencyPair: ordersETHUSDPair, OrderID: otherOrderID, ClientOrderID: "sell", TradeID: "2", Side: order.Sell, Price: 200, Amount: 1},
			{ID: "missed", CurrencyPair: wsTestPair, OrderID: missedOrderID, ClientOrderID: "missed", TradeID: "3", Side: order.Buy, Price: 102, Amount: 5},
			{ID: "third", CurrencyPair: wsTestPair, OrderID: finishedSpotOrderID, ClientOrderID: "buy", TradeID: "4", Side: order.Buy, Price: 101, Amount: 6},
			{ID: "fourth", CurrencyPair: ordersXBTGBPPair, OrderID: lastOrderID, ClientOrderID: "last", TradeID: "5", Side: order.Buy, Price: 103, Amount: 7},
			{ID: "fifth", CurrencyPair: ordersXBTGBPPair, OrderID: lastOrderID, ClientOrderID: "last", TradeID: "6", Side: order.Buy, Price: 104, Amount: 1},
			{ID: "sixth", CurrencyPair: ordersETHUSDPair, OrderID: otherOrderID, ClientOrderID: "sell", TradeID: "7", Side: order.Sell, Price: 201, Amount: 2},
			{ID: "cancelled", CurrencyPair: wsTestPair, OrderID: cancelledOrderID, TradeID: "8", Side: order.Buy, Price: 99, Amount: 2},
			{ID: "cancelled too", CurrencyPair: wsTestPair, OrderID: nextCancelledOrderID, TradeID: "9", Side: order.Buy, Price: 98, Amount: 3},
		}
		// GCT cancelled these two over REST, and has not read them
		ex.readCancelledSpotOrders(t.Context(), cancelledOrderID, nextCancelledOrderID)
		var expFills []fill.Data
		expTrades := make(map[string][]order.TradeHistory)
		report := func(i int, status string, cumulative float64) string {
			f := fills[i]
			f.Exchange, f.AssetType, f.Timestamp = ex.Name, asset.Spot, fillTime.Add(time.Duration(i)*time.Second)
			expFills = append(expFills, f)
			expTrades[f.OrderID] = append(expTrades[f.OrderID], order.TradeHistory{TID: f.ID, Price: f.Price, Amount: f.Amount, Fee: f.Amount / 100, FeeAsset: f.CurrencyPair.Quote.String(), Exchange: ex.Name, Side: f.Side, Timestamp: f.Timestamp})
			return fmt.Sprintf(`{"exec_type":"trade","symbol":%q,"exec_id":%q,"order_id":%q,"cl_ord_id":%q,"trade_id":%s,"side":%q,"last_price":%v,"last_qty":%v,"fees":[{"asset":%q,"qty":%v}],"timestamp":%q,"order_status":%q,"cum_qty":%v}`,
				ex.displaySymbol(f.CurrencyPair), f.ID, f.OrderID, f.ClientOrderID, f.TradeID, f.Side.Lower(), f.Price, f.Amount, f.CurrencyPair.Quote.String(), f.Amount/100, f.Timestamp.Format(time.RFC3339Nano), status, cumulative)
		}
		openOrder := func(i int, quantity, cumulative float64) string {
			return fmt.Sprintf(`{"exec_type":"new","symbol":%q,"order_id":%q,"order_qty":%v,"cum_qty":%v,"order_status":"partially_filled"}`, ex.displaySymbol(fills[i].CurrencyPair), fills[i].OrderID, quantity, cumulative)
		}
		for _, msg := range []struct {
			msgType string
			reports []string
		}{
			{"update", []string{report(0, "partially_filled", 4), report(1, "partially_filled", 1)}},
			// One of a snapshot's fills, made while the connection was down. The first two orders' are older than any it lists
			{wsTypeSnapshot, []string{openOrder(0, 10, 4), openOrder(1, 3, 1), report(2, "filled", 5), report(7, "partially_filled", 2), report(8, "partially_filled", 3)}},
			{"update", []string{report(3, "filled", 10)}},
			{"update", []string{report(4, "partially_filled", 7), report(5, "filled", 8), report(6, "filled", 3)}},
		} {
			require.NoError(t, ex.wsProcessExecutions(t.Context(), &wsChannelMessage{Type: msg.msgType, Data: json.RawMessage("[" + strings.Join(msg.reports, ",") + "]")}), "wsProcessExecutions must not error")
		}
		type update struct {
			orderID               string
			status                order.Status
			amount, executed, fee float64
			feeAsset              currency.Code
		}
		var updates []update
		stored := make(map[string]*order.Detail)
		var gotFills []fill.Data
		for _, payload := range relayed(ex) {
			switch p := payload.(type) {
			case *order.Detail:
				updates = append(updates, update{p.OrderID, p.Status, p.Amount, p.ExecutedAmount, p.Fee, p.FeeAsset})
				if o, ok := stored[p.OrderID]; ok {
					require.NoError(t, o.UpdateOrderFromDetail(p), "UpdateOrderFromDetail must not error")
				} else {
					stored[p.OrderID] = p
				}
			case []fill.Data:
				gotFills = append(gotFills, p...)
			}
		}
		assert.Equal(t, expFills, gotFills, "wsProcessExecutions should relay each fill as its own order's")
		require.Equal(t, []update{
			{finishedSpotOrderID, order.PartiallyFilled, 0, 4, 0.04, currency.USD},
			{otherOrderID, order.PartiallyFilled, 0, 1, 0.01, currency.USD},
			{finishedSpotOrderID, order.PartiallyFilled, 10, 4, 0.04, currency.USD},
			{otherOrderID, order.PartiallyFilled, 3, 1, 0.01, currency.USD},
			{missedOrderID, order.Filled, 0, 5, 0.05, currency.USD},
			{cancelledOrderID, order.UnknownStatus, 0, 0, 0.02, currency.USD},
			{nextCancelledOrderID, order.UnknownStatus, 0, 0, 0.03, currency.USD},
			{finishedSpotOrderID, order.Filled, 0, 10, 0.1, currency.USD},
			{lastOrderID, order.PartiallyFilled, 0, 7, 0.07, currency.GBP},
			{lastOrderID, order.Filled, 0, 8, 0.08, currency.GBP},
			{otherOrderID, order.Filled, 0, 3, 0.03, currency.USD},
		}, updates, "wsProcessExecutions must relay each report as its own order's, with the fees of that order's fills")
		for orderID, trades := range expTrades {
			assert.Equalf(t, trades, stored[orderID].Trades, "order %s should be stored with each of its fills", orderID)
		}
		for orderID, fee := range map[string]float64{finishedSpotOrderID: 0.1, otherOrderID: 0.03, missedOrderID: 0.05, lastOrderID: 0.08, cancelledOrderID: 0.02, nextCancelledOrderID: 0.03} {
			assert.Equalf(t, fee, stored[orderID].Fee, "order %s should be stored with the fees of its own fills", orderID)
		}
		assert.ElementsMatch(t, orderIDs, slices.Concat(server.allReads(t, ex)...), "wsProcessExecutions should have each finished order read once")
	})

	// A step is a message of the executions channel, or a cancellation over REST while it is not connected, with a reply to
	// each read of the order that it starts
	type step struct {
		kind, reports string
		replies       []string
	}
	refused := []string{permissionDeniedReply}
	found := func(status string, executed, fee float64) []string {
		return []string{queryOrdersReply(t, status, executed, fee)}
	}
	ended := func(status string) string {
		return fmt.Sprintf(`{"order_id":%q,"exec_type":%q,"order_status":%q,"cum_qty":4}`, finishedSpotOrderID, status, status)
	}
	firstFill := func(status string) string {
		return tradeReport("TGBB7L-HT5LX-J3BZ4A", 4, 0.2766, fmt.Sprintf(`"order_type":"limit","order_status":%q,"timestamp":"2023-09-22T10:33:05.709950Z"`, status))
	}
	firstFillWithTotals := strings.Replace(firstFill("partially_filled"), "{", `{"time_in_force":"GTC","order_qty":10,"cum_qty":4,"cum_cost":106399.6,"avg_price":26599.9,"limit_price":26600,`, 1)
	fillsWithTotals := tradeReport("TFEYXB-5OO6U-H7NFC5", 3, 0.2075, `"order_qty":10,"cum_qty":7,"order_status":"partially_filled"`) + "," + firstFillWithTotals
	filledOrder := tradeReport("TFEYXB-5OO6U-H7NFC5", 6, 0.415, `"order_status":"filled"`)
	// A cancellation's report can leave out how much of the order filled
	cancelled := strings.Replace(ended("canceled"), `,"cum_qty":4`, "", 1)
	reduceOnly := func(report string) string { return strings.Replace(report, "{", `{"reduce_only":true,`, 1) }
	// fees holds the order's fee by how much of it remains
	fees := map[float64]float64{6: 0.2766, 3: 0.4841, 0: 0.6916}
	orderIDs := regexp.MustCompile(`O[0-9A-Z]{5}-[0-9A-Z]{5}-[0-9A-Z]{6}`)
	// Kraken does not say which status and totals a snapshot gives a fill that is not its order's latest
	for name, tc := range map[string]struct {
		steps     []step
		status    order.Status
		remaining float64
		// alone holds the order's fee, or 0 while unknown, given with each fill relayed without a status
		alone []float64
	}{
		"a cancelled and read order's fill listed again as filled":         {[]step{{"update", ended("canceled"), found("canceled", 4, 0.2766)}, {wsTypeSnapshot, firstFill("filled"), nil}}, order.PartiallyFilledCancelled, 6, []float64{0}},
		"a cancelled order's fill listed again as partly filled, twice":    {[]step{{"update", cancelled, refused}, {wsTypeSnapshot, firstFill("partially_filled"), nil}, {wsTypeSnapshot, firstFill("partially_filled"), nil}}, order.Cancelled, 6, []float64{0, 0}},
		"a cancelled order's fill listed again as cancelled":               {[]step{{"update", ended("canceled"), refused}, {wsTypeSnapshot, firstFill("canceled"), nil}}, order.PartiallyFilledCancelled, 6, []float64{0}},
		"an expired order's fill listed again as filled, its read refused": {[]step{{"update", ended("expired"), refused}, {wsTypeSnapshot, firstFill("filled"), nil}}, order.Expired, 6, []float64{0}},
		"a filled order's first fill listed again as partly filled":        {[]step{{"update", lastFill, refused}, {wsTypeSnapshot, firstFill("partially_filled"), nil}}, order.Filled, 0, []float64{0}},
		"a filled order's fills listed again with their totals":            {[]step{{"update", lastFill, refused}, {wsTypeSnapshot, lastFill + "," + firstFillWithTotals, nil}}, order.Filled, 0, []float64{0.6916, 0.6916}},
		"a fill listed after its order was cancelled over REST":            {[]step{{"cancel", "", nil}, {wsTypeSnapshot, firstFill("filled"), refused}}, order.Cancelled, 6, []float64{0}},
		"an order cancelled over REST, read once listed as partly filled":  {[]step{{"cancel", "", nil}, {wsTypeSnapshot, firstFill("partially_filled"), found("canceled", 7, 0.4841)}}, order.PartiallyFilledCancelled, 3, []float64{0}},
		"an order cancelled over REST, read once listed as filled":         {[]step{{"cancel", "", nil}, {wsTypeSnapshot, firstFill("filled"), found("canceled", 7, 0.4841)}}, order.PartiallyFilledCancelled, 3, []float64{0}},
		"an order cancelled unseen, read once listed as cancelled":         {[]step{{wsTypeSnapshot, firstFill("canceled"), found("canceled", 7, 0.4841)}}, order.PartiallyFilledCancelled, 3, nil},
		"an order cancelled unseen, listed as partly filled twice":         {[]step{{wsTypeSnapshot, fillsWithTotals, found("canceled", 7, 0.4841)}, {wsTypeSnapshot, fillsWithTotals, nil}}, order.PartiallyFilledCancelled, 3, []float64{0.4841, 0.4841}},
		"an order cancelled unseen, one of its fills listed twice":         {[]step{{wsTypeSnapshot, firstFill("partially_filled"), found("canceled", 7, 0.4841)}, {wsTypeSnapshot, firstFill("partially_filled"), nil}}, order.PartiallyFilledCancelled, 3, []float64{0}},
		"an open order, with only fills subscribed to":                     {[]step{{wsTypeSnapshot, firstFill("partially_filled"), slices.Repeat(found("open", 4, 0.2766), 5)}}, order.PartiallyFilled, 6, nil},
		"an order still listed open after its cancellation over REST":      {[]step{{"cancel", "", nil}, {wsTypeSnapshot, firstFill("filled") + "," + openOrder(10), nil}}, order.PartiallyFilled, 6, []float64{0.2766}},
		"an order listed open, as partly filled, after its cancellation":   {[]step{{"cancel", "", nil}, {wsTypeSnapshot, firstFill("partially_filled") + "," + openOrder(10), nil}}, order.PartiallyFilled, 6, []float64{0.2766}},
		"an order filled before its cancellation over REST took effect":    {[]step{{"cancel", "", nil}, {"update", lastFill, refused}}, order.Filled, 0, nil},
		"an open order's fill listed after the order as filled":            {[]step{{wsTypeSnapshot, strings.Replace(openOrder(10), "new", "amended", 1) + "," + firstFill("filled"), nil}}, order.PartiallyFilled, 6, []float64{0.2766}},
		"an open order's fill listed ahead of a reduce-only order":         {[]step{{wsTypeSnapshot, openOrder(10) + "," + firstFill("filled") + "," + reduceOnly(unfilledOrder), nil}}, order.PartiallyFilled, 6, []float64{0.2766}},
		"a cancelled reduce-only order's fill listed again":                {[]step{{"update", ended("canceled"), refused}, {wsTypeSnapshot, reduceOnly(firstFill("filled")), nil}}, order.PartiallyFilledCancelled, 6, []float64{0}},
		"an open order's fills listed again after the order":               {[]step{{"update", tradeReport("TFEYXB-5OO6U-H7NFC5", 3, 0.2075, `"order_status":"partially_filled"`), nil}, {wsTypeSnapshot, strings.Replace(openOrder(10), `"cum_qty":4`, `"cum_qty":7`, 1) + "," + tradeReport("TFEYXB-5OO6U-H7NFC5", 3, 0.2075, `"order_status":"filled"`) + "," + firstFillWithTotals, nil}}, order.PartiallyFilled, 3, []float64{0.4841, 0.4841}},
		"an order listed open after its fill, and filled since":            {[]step{{wsTypeSnapshot, firstFill("filled") + "," + openOrder(10), nil}, {wsTypeSnapshot, filledOrder, found("closed", 10, 0.6916)}}, order.Filled, 0, []float64{0.2766}},
		"an order listed as cancelled by an entry of its own":              {[]step{{wsTypeSnapshot, cancelled, found("canceled", 4, 0.2766)}}, order.PartiallyFilledCancelled, 6, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := new(finishedSpotOrdersServer)
			ex := newHTTPTestExchange(t, server.handle(t))
			seedTestAssetNames(ex)
			ex.spotOrders.interval = time.Millisecond
			stored, expReads := new(order.Detail), 0
			var alone []float64
			for _, s := range append([]step{{"update", openOrder(10) + "," + firstFill("partially_filled"), nil}}, tc.steps...) {
				server.replies = s.replies
				switch s.kind {
				case "cancel":
					ex.readCancelledSpotOrders(t.Context(), finishedSpotOrderID)
					stored.Status = order.Cancelled
				case wsTypeSnapshot:
					// Kraken sends one for each new connection
					if ex.Websocket.IsConnected() {
						require.NoError(t, ex.Websocket.Shutdown(), "Shutdown must not error")
						require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
					} else {
						connectTestWebsocket(t, ex, wsPrivateConnection, func(testing.TB, []byte, *gws.Conn) error { return nil })
					}
					fallthrough
				default:
					require.NoError(t, ex.wsProcessExecutions(t.Context(), &wsChannelMessage{Type: s.kind, Data: json.RawMessage("[" + s.reports + "]")}), "wsProcessExecutions must not error")
				}
				expReads += len(s.replies)
				assert.ElementsMatchf(t, slices.Repeat([][]string{{finishedSpotOrderID}}, expReads), server.allReads(t, ex), "the %s should have the order read only when it may have finished or filled further, until a read settles it or is given up on", s.kind)
				var reported []string
				var trades []order.TradeHistory
				for _, payload := range relayed(ex) {
					d, ok := payload.(*order.Detail)
					require.Truef(t, ok, "wsProcessExecutions must relay order updates alone, not %T", payload)
					// A read says when the order was placed, which none of these reports does
					if d.Date.IsZero() {
						reported = append(reported, d.OrderID)
					}
					if d.OrderID != finishedSpotOrderID {
						continue
					}
					if d.Status == order.UnknownStatus {
						require.Len(t, d.Trades, 1, "a fill that leaves its order's status alone must be relayed as its trade")
						assert.Contains(t, stored.Trades, d.Trades[0], "a fill that leaves its order's status alone should be a trade the order has")
						alone = append(alone, d.Fee)
						// The order store takes whether an order is reduce-only from its first update alone, which a fill's can be
						exp := &order.Detail{Exchange: ex.Name, AssetType: asset.Spot, OrderID: finishedSpotOrderID, ClientOrderID: "buy", Pair: wsTestPair, Side: order.Buy, ReduceOnly: strings.Contains(s.reports, reduceOnly(`{"order_id":"`+finishedSpotOrderID)), Fee: d.Fee, FeeAsset: currency.USD, Trades: d.Trades}
						assert.Equal(t, exp, d, "a fill that leaves its order's status alone should add only its trade and the order's fee to what never changes of the order")
					}
					if len(d.Trades) != 0 {
						assert.NotContains(t, trades, d.Trades[0], "no two fills of a message should be relayed with the same trade")
						trades = append(trades, d.Trades[0])
					}
					require.NoError(t, stored.UpdateOrderFromDetail(d), "UpdateOrderFromDetail must not error")
				}
				assert.Equalf(t, orderIDs.FindAllString(s.reports, -1), reported, "wsProcessExecutions should relay each report of the %s as its own order's", s.kind)
			}
			assert.Equal(t, tc.status, stored.Status, "the order should be stored with its own status")
			assert.Equal(t, tc.remaining, stored.RemainingAmount, "the order should be stored with what remains of it")
			assert.Equal(t, fees[tc.remaining], stored.Fee, "the order should be stored with the fee of all its fills")
			assert.Equal(t, tc.alone, alone, "only the fills that the case gives a fee for should leave their order's status alone")
		})
	}

	for name, reports := range map[string]string{
		"a reduce-only order first listed after its fill":  firstFill("filled") + "," + reduceOnly(openOrder(10)),
		"a reduce-only order first listed before its fill": reduceOnly(openOrder(10)) + "," + firstFill("filled"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := newKeylessTestExchange(t)
			seedTestAssetNames(ex)
			require.NoError(t, ex.wsProcessExecutions(t.Context(), &wsChannelMessage{Type: wsTypeSnapshot, Data: json.RawMessage("[" + reports + "]")}), "wsProcessExecutions must not error")
			updates := relayed(ex)
			require.Len(t, updates, 2, "wsProcessExecutions must relay the order and its fill")
			// An order store keeps the first update as the order, and merges each later one into it
			var stored *order.Detail
			for _, payload := range updates {
				d, ok := payload.(*order.Detail)
				require.Truef(t, ok, "wsProcessExecutions must relay order updates alone, not %T", payload)
				assert.Equal(t, finishedSpotOrderID, d.OrderID, "each update should be the order's")
				assert.True(t, d.ReduceOnly, "each update should say that the order is reduce-only")
				if stored == nil {
					stored = d
					continue
				}
				require.NoError(t, stored.UpdateOrderFromDetail(d), "UpdateOrderFromDetail must not error")
			}
			stored.LastUpdated = time.Time{}
			assert.Equal(t, &order.Detail{
				Exchange: ex.Name, AssetType: asset.Spot, OrderID: finishedSpotOrderID, ClientOrderID: "buy", Pair: wsTestPair, Side: order.Buy, Status: order.PartiallyFilled,
				ReduceOnly: true, Amount: 10, ExecutedAmount: 4, RemainingAmount: 6, Fee: 0.2766, FeeAsset: currency.USD,
				Trades: []order.TradeHistory{{TID: "TGBB7L-HT5LX-J3BZ4A", Price: 26599.9, Amount: 4, Fee: 0.2766, FeeAsset: "USD", Exchange: ex.Name, Type: order.Limit, Side: order.Buy, Timestamp: time.Date(2023, 9, 22, 10, 33, 5, 709950000, time.UTC)}},
			}, stored, "the order should be stored the same, but for when it was updated, wherever its fill is listed")
		})
	}

	t.Run("finished orders read once every report is relayed", func(t *testing.T) {
		t.Parallel()
		server := &finishedSpotOrdersServer{replies: []string{permissionDeniedReply}}
		ex := newHTTPTestExchange(t, server.handle(t))
		seedTestAssetNames(ex)
		ex.spotOrders.interval = time.Millisecond
		useConnectedRefreshers(ex)
		finished := []string{finishedSpotOrderID, "OZJW0T-MIQ3C-5NATAU"}
		reports := "[" + firstFill("filled") + "," + strings.Replace(firstFill("filled"), finished[0], finished[1], 1) + "]"
		// No read can start while the test holds the refreshers
		ex.spotOrders.mu.Lock()
		processed := make(chan error, 1)
		go func() {
			processed <- ex.wsProcessExecutions(t.Context(), &wsChannelMessage{Type: wsTypeSnapshot, Data: json.RawMessage(reports)})
		}()
		var updated []string
		assert.Eventually(t, func() bool {
			for _, payload := range relayed(ex) {
				if d, ok := payload.(*order.Detail); ok {
					updated = append(updated, d.OrderID)
				}
			}
			return slices.Equal(finished, updated)
		}, testWaitTimeout, time.Millisecond, "wsProcessExecutions should relay every report before it has an order read")
		ex.spotOrders.mu.Unlock()
		require.NoError(t, awaitError(t, processed, "wsProcessExecutions must return once its reads can start"), "wsProcessExecutions must not error")
		assert.Equal(t, [][]string{finished}, server.allReads(t, ex), "wsProcessExecutions should have a message's orders read together")
	})

	t.Run("relay full", func(t *testing.T) {
		t.Parallel()
		server := &finishedSpotOrdersServer{replies: []string{queryOrdersReply(t, "closed", 10, 0.6916)}, hold: make(chan struct{})}
		ex := newHTTPTestExchange(t, server.handle(t))
		// Cleanups run last first, so a held read is let go before the server closes
		release := sync.OnceFunc(func() { close(server.hold) })
		t.Cleanup(release)
		seedTestAssetNames(ex)
		ex.spotOrders.interval = time.Millisecond
		useConnectedRefreshers(ex)
		ex.Features.Enabled.FillsFeed = true
		ex.Websocket.Fills.Setup(true, ex.Websocket.DataHandler)
		fillRelay(t, ex)
		// A fill of one order, then the event reporting another order filled
		msg := &wsChannelMessage{Data: json.RawMessage(`[{"order_id":"OAIYAU-LGI3M-PFM5VW","exec_id":"TFEYXB-5OO6U-H7NFC5","exec_type":"trade","trade_id":91342277,"symbol":"DOGE/USD","side":"buy","last_qty":20,"last_price":0.2101,"order_status":"partially_filled","cum_qty":20,"timestamp":"2023-09-22T10:33:05.709993Z"},` +
			`{"order_id":"` + finishedSpotOrderID + `","exec_type":"filled","order_status":"filled","cum_qty":10,"timestamp":"2023-09-22T10:33:05.709994Z"}]`)}
		err := ex.wsProcessExecutions(t.Context(), msg)
		assert.EqualError(t, err, "channel buffer is full: failed to relay <*order.Detail>, channel buffer is full: failed to relay <*order.Detail>, channel buffer is full: failed to relay <[]fill.Data>",
			"wsProcessExecutions should return the error relaying each update and the fills")
		require.Eventually(t, func() bool { return len(server.readOrders()) == 1 }, testWaitTimeout, time.Millisecond, "the order reported filled must be read although its update was not relayed")
		relayed(ex)
		release()
		var fee float64
		assert.Eventually(t, func() bool {
			for _, payload := range relayed(ex) {
				if d, ok := payload.(*order.Detail); ok && d.OrderID == finishedSpotOrderID {
					fee = d.Fee
				}
			}
			return fee != 0
		}, testWaitTimeout, time.Millisecond, "the read should relay the order reported filled")
		assert.Equal(t, 0.6916, fee, "the read should relay the order's fee")
		assert.Equal(t, [][]string{{finishedSpotOrderID}}, server.allReads(t, ex), "only the order reported filled should be read")
	})

	t.Run("a fill of an order its receiver changes", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ex := newTestExchange(t)
			seedTestAssetNames(ex)
			ex.Features.Enabled.FillsFeed = true
			ex.Websocket.Fills.Setup(true, ex.Websocket.DataHandler)
			overwriteRelayed[order.Detail](t, ex)
			require.NoError(t, ex.wsProcessExecutions(t.Context(), &wsChannelMessage{Data: json.RawMessage("[" + fillExecution + "]")}), "wsProcessExecutions must not error")
			fills := slices.Clone(exp)
			fills[0].Exchange = ex.Name
			assert.Equal(t, []any{fills}, relayed(ex), "wsProcessExecutions should relay the fill Kraken reported, whatever its receiver makes of the order")
		})
	})
}

func TestAddSpotFees(t *testing.T) {
	t.Parallel()
	usd := func(quantity float64) WebsocketExecutionFee {
		return WebsocketExecutionFee{Asset: "USD", Quantity: quantity}
	}
	fillReport := func(quantity, cumulative float64, status string, fees ...WebsocketExecutionFee) WebsocketExecution {
		return WebsocketExecution{
			OrderID: finishedSpotOrderID, ExecutionID: strconv.FormatFloat(cumulative, 'f', -1, 64), ExecutionType: "trade", OrderStatus: status,
			Symbol: "BTC/USD", LastPrice: 81330, LastQuantity: quantity, CumulativeQuantity: cumulative, Fees: fees,
		}
	}
	orderReport := func(executionType, status string, cumulative float64) WebsocketExecution {
		return WebsocketExecution{OrderID: finishedSpotOrderID, ExecutionType: executionType, OrderStatus: status, CumulativeQuantity: cumulative, CumulativeQuantityReported: true}
	}
	// snapshotFill is a fill as a snapshot can list it, without what its order has executed
	snapshotFill := func(quantity, cumulative float64, fee WebsocketExecutionFee) WebsocketExecution {
		x := fillReport(quantity, cumulative, "filled", fee)
		x.CumulativeQuantity = 0
		return x
	}
	for _, tc := range []struct {
		name    string
		reports []WebsocketExecution
		// fees are the order's after each report, and held the orders whose fees are kept after the last
		fees []float64
		held int
		// snapshot indexes the reports that come in a snapshot
		snapshot []int
	}{
		{name: "fills in the quote currency", reports: []WebsocketExecution{fillReport(0.1, 0.1, "partially_filled", usd(0.1)), fillReport(0.2, 0.3, "filled", usd(0.2))}, fees: []float64{0.1, 0.3}},
		{name: "a fill charged in the base currency", reports: []WebsocketExecution{fillReport(0.015, 0.015, "filled", WebsocketExecutionFee{Asset: "BTC", Quantity: 0.000039})}, fees: []float64{3.17187}},
		{name: "a fill of another pair charged in its base currency", reports: []WebsocketExecution{{OrderID: finishedSpotOrderID, ExecutionType: "trade", OrderStatus: "filled", Symbol: "ETH/EUR", LastPrice: 2500, LastQuantity: 0.5, CumulativeQuantity: 0.5, Fees: []WebsocketExecutionFee{{Asset: "ETH", Quantity: 0.002}}}}, fees: []float64{5}},
		{name: "a fill charged in the quote currency, then one in the base currency", reports: []WebsocketExecution{fillReport(0.1, 0.1, "partially_filled", usd(0.1)), fillReport(0.015, 0.115, "filled", WebsocketExecutionFee{Asset: "BTC", Quantity: 0.000039})}, fees: []float64{0.1, 3.27187}},
		{name: "fills without a fee", reports: []WebsocketExecution{fillReport(0.1, 0.1, "partially_filled"), fillReport(0.2, 0.3, "filled", usd(0.2))}, fees: []float64{0, 0.2}},
		{name: "an earlier fill not reported", reports: []WebsocketExecution{fillReport(0.2, 0.3, "partially_filled", usd(0.2)), fillReport(0.1, 0.4, "partially_filled", usd(0.1))}, fees: []float64{0, 0}, held: 1},
		{name: "quantities a float64 rounds down", reports: []WebsocketExecution{fillReport(81547925.94002608, 81547925.94002608, "partially_filled", usd(5.00378074)), fillReport(845923.28855515, 82393849.22858123, "filled", usd(0.05190585))}, fees: []float64{5.00378074, 5.05568659}},
		{name: "quantities a float64 rounds up", reports: []WebsocketExecution{fillReport(81547925.94002601, 81547925.94002601, "partially_filled", usd(5.00378074)), fillReport(845923.28855515, 82393849.22858116, "filled", usd(0.05190585))}, fees: []float64{5.00378074, 5.05568659}},
		{name: "a tiny earlier fill not reported", reports: []WebsocketExecution{fillReport(2000000, 2000000.00000001, "partially_filled", usd(0.1))}, fees: []float64{0}, held: 1},
		{name: "fills of more than has executed", reports: []WebsocketExecution{fillReport(0.2, 0.2, "partially_filled", usd(0.2)), fillReport(0.1, 0.25, "partially_filled", usd(0.1))}, fees: []float64{0.2, 0}, held: 1},
		{name: "a fill reported twice, then another as large", reports: []WebsocketExecution{fillReport(0.1, 0.1, "partially_filled", usd(0.1)), fillReport(0.1, 0.1, "partially_filled", usd(0.1)), fillReport(0.1, 0.2, "partially_filled", usd(0.1))}, fees: []float64{0.1, 0.1, 0.2}, held: 1},
		{name: "a snapshot's fills, then their order", reports: []WebsocketExecution{snapshotFill(0.2, 0.3, usd(0.2)), snapshotFill(0.1, 0.1, usd(0.1)), orderReport("new", "partially_filled", 0.3)}, fees: []float64{0, 0, 0.3}, held: 1, snapshot: []int{0, 1, 2}},
		{name: "a snapshot's order, then its fills", reports: []WebsocketExecution{orderReport("new", "partially_filled", 0.3), snapshotFill(0.2, 0.3, usd(0.2)), snapshotFill(0.1, 0.1, usd(0.1))}, fees: []float64{0, 0, 0.3}, held: 1, snapshot: []int{0, 1, 2}},
		{name: "a snapshot's fills, latest first, with what had executed by each", reports: []WebsocketExecution{fillReport(0.2, 0.3, "filled", usd(0.2)), fillReport(0.1, 0.1, "filled", usd(0.1))}, fees: []float64{0, 0.3}, held: 1, snapshot: []int{0, 1}},
		{name: "a snapshot with a fill reported before it", reports: []WebsocketExecution{fillReport(0.1, 0.1, "partially_filled", usd(0.1)), snapshotFill(0.2, 0.3, usd(0.2)), snapshotFill(0.1, 0.1, usd(0.1)), fillReport(0.4, 0.7, "partially_filled", usd(0.4))}, fees: []float64{0.1, 0, 0, 0.7}, held: 1, snapshot: []int{1, 2}},
		{name: "a snapshot that leaves out an earlier fill", reports: []WebsocketExecution{snapshotFill(0.2, 0.3, usd(0.2)), orderReport("new", "partially_filled", 0.3), fillReport(0.4, 0.7, "filled", usd(0.4))}, fees: []float64{0, 0, 0}, snapshot: []int{0, 1}},
		{name: "a snapshot's fill charged in fee credits", reports: []WebsocketExecution{snapshotFill(0.1, 0.1, WebsocketExecutionFee{Asset: "KFEE", Quantity: 10}), orderReport("new", "partially_filled", 0.1)}, fees: []float64{0, 0}, held: 1, snapshot: []int{0, 1}},
		{name: "an order without a fill", reports: []WebsocketExecution{orderReport("new", "new", 0)}, fees: []float64{0}},
		{name: "a fill charged in fee credits", reports: []WebsocketExecution{fillReport(0.1, 0.1, "partially_filled", WebsocketExecutionFee{Asset: "KFEE", Quantity: 10}), fillReport(0.2, 0.3, "partially_filled", usd(0.2))}, fees: []float64{0, 0}, held: 1},
		{name: "a fill charged in two currencies", reports: []WebsocketExecution{fillReport(0.1, 0.1, "partially_filled", WebsocketExecutionFee{Asset: "KFEE", Quantity: 10}, usd(0.05))}, fees: []float64{0}, held: 1},
		{
			name: "fills of two orders",
			reports: []WebsocketExecution{
				fillReport(0.1, 0.1, "partially_filled", usd(0.1)),
				{OrderID: "OAIYAU-LGI3M-PFM5VW", ExecutionType: "trade", OrderStatus: "partially_filled", Symbol: "BTC/USD", LastPrice: 81330, LastQuantity: 0.4, CumulativeQuantity: 0.4, Fees: []WebsocketExecutionFee{usd(0.4)}},
				fillReport(0.2, 0.3, "filled", usd(0.2)),
			},
			fees: []float64{0.1, 0.4, 0.3},
			held: 1,
		},
		{
			name: "a cancellation after a fill",
			reports: []WebsocketExecution{
				fillReport(0.1, 0.1, "partially_filled", usd(0.1)),
				{OrderID: finishedSpotOrderID, ExecutionType: "canceled", OrderStatus: "canceled", CumulativeQuantity: 0.1, CumulativeQuantityReported: true},
			},
			fees: []float64{0.1, 0.1},
		},
		{name: "an expiry after a fill", reports: []WebsocketExecution{fillReport(0.1, 0.1, "partially_filled", usd(0.1)), orderReport("expired", "expired", 0.1)}, fees: []float64{0.1, 0.1}},
		{name: "a cancellation after a snapshot's fill", reports: []WebsocketExecution{snapshotFill(0.1, 0.1, usd(0.1)), orderReport("canceled", "canceled", 0.1)}, fees: []float64{0, 0.1}, snapshot: []int{0}},
		{
			name:    "a cancellation leaving out what has executed, after a fill",
			reports: []WebsocketExecution{fillReport(0.1, 0.1, "partially_filled", usd(0.1)), {OrderID: finishedSpotOrderID, ExecutionType: "canceled", OrderStatus: "canceled"}},
			fees:    []float64{0.1, 0.1},
		},
		{
			name:    "a cancellation leaving out what has executed, after a fill charged in fee credits",
			reports: []WebsocketExecution{fillReport(0.1, 0.1, "partially_filled", WebsocketExecutionFee{Asset: "KFEE", Quantity: 10}), {OrderID: finishedSpotOrderID, ExecutionType: "canceled", OrderStatus: "canceled"}},
			fees:    []float64{0, 0},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			seedTestAssetNames(ex)
			for i := range tc.reports {
				d, err := ex.executionOrderDetail(&tc.reports[i])
				require.NoError(t, err, "executionOrderDetail must not error")
				ex.addSpotFees(&tc.reports[i], d, slices.Contains(tc.snapshot, i))
				assert.Equalf(t, tc.fees[i], d.Fee, "addSpotFees should set the order's fee only when the fills reported are all it has executed, after report %d", i)
			}
			assert.Len(t, ex.spotFees, tc.held, "addSpotFees should forget an order that has finished")
		})
	}
}

func TestKeepSpotFees(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.spotFees = map[string]spotOrderFees{finishedSpotOrderID: {}, "OAIYAU-LGI3M-PFM5VW": {}}
	ex.keepSpotFees([]WebsocketExecution{{OrderID: "OQCLML-BW3P3-BUCMWZ"}, {OrderID: finishedSpotOrderID}})
	assert.Equal(t, map[string]spotOrderFees{finishedSpotOrderID: {}}, ex.spotFees, "keepSpotFees should keep the fees of the orders listed alone")
	ex.keepSpotFees(nil)
	assert.Empty(t, ex.spotFees, "keepSpotFees should keep no order's fees when none is listed")

	t.Run("several orders held", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		fees := func(fee float64) spotOrderFees { return spotOrderFees{fees: decimal.MustFromFloat(fee)} }
		ex.spotFees = map[string]spotOrderFees{"first": fees(1), "finished": fees(2), "last": fees(3), "cancelled": fees(4)}
		ex.keepSpotFees([]WebsocketExecution{{OrderID: "first"}, {OrderID: "new"}, {OrderID: "last"}})
		assert.Equal(t, map[string]spotOrderFees{"first": fees(1), "last": fees(3)}, ex.spotFees, "keepSpotFees should keep each listed order's own fees and forget every other's")
	})
}

func TestExecutionOrderDetail(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	seedTestAssetNames(ex)
	for _, tc := range remainingAmountCases {
		t.Run(tc.name, func(t *testing.T) {
			d, err := ex.executionOrderDetail(&WebsocketExecution{OrderID: "OAIYAU-LGI3M-PFM5VW", ExecutionType: "status", OrderType: "limit", OrderStatus: "partially_filled", OrderQuantity: tc.quantity, CumulativeQuantity: tc.filled})
			require.NoErrorf(t, err, "executionOrderDetail must not error for %s", tc.name)
			assert.Equalf(t, tc.expected, d.RemainingAmount, "executionOrderDetail should report exactly what remains with %s", tc.name)
		})
	}
	tradeTime := time.Date(2026, 10, 9, 1, 5, 0, 120000000, time.UTC)
	execution := &WebsocketExecution{
		OrderID:            "OAIYAU-LGI3M-PFM5VW",
		ClientOrderID:      "2c6be801-1f53-4f79-a0bb-4ea1c95dfae9",
		Symbol:             "DOGE/USD",
		Side:               "buy",
		OrderType:          "stop-loss-limit",
		OrderStatus:        "partially_filled",
		TimeInForce:        "GTD",
		PostOnly:           true,
		ReduceOnly:         true,
		OrderQuantity:      1200,
		CumulativeQuantity: 20,
		AveragePrice:       0.2101,
		CumulativeCost:     4.202,
		LimitPrice:         0.2101,
		Triggers:           WebsocketExecutionTriggers{Price: 0.21},
		ExecutionType:      "trade",
		ExecutionID:        "TFEYXB-5OO6U-H7NFC5",
		LastPrice:          0.2101,
		LastQuantity:       20,
		LiquidityIndicator: "m",
		Cost:               4.202,
		Fees:               []WebsocketExecutionFee{{Asset: "USD", Quantity: 0.0067}},
		Timestamp:          tradeTime,
	}
	d, err := ex.executionOrderDetail(execution)
	require.NoError(t, err, "executionOrderDetail must not error")
	exp := &order.Detail{
		Exchange:             t.Name(),
		AssetType:            asset.Spot,
		OrderID:              "OAIYAU-LGI3M-PFM5VW",
		ClientOrderID:        "2c6be801-1f53-4f79-a0bb-4ea1c95dfae9",
		Pair:                 wsTestDOGEPair,
		FeeAsset:             currency.USD,
		Side:                 order.Buy,
		Type:                 order.StopLimit,
		Status:               order.PartiallyFilled,
		TimeInForce:          order.GoodTillTime | order.PostOnly,
		Amount:               1200,
		ExecutedAmount:       20,
		RemainingAmount:      1180,
		AverageExecutedPrice: 0.2101,
		Cost:                 4.202,
		Price:                0.2101,
		TriggerPrice:         0.21,
		ReduceOnly:           true,
		LastUpdated:          tradeTime,
		Trades: []order.TradeHistory{{
			TID:       "TFEYXB-5OO6U-H7NFC5",
			Price:     0.2101,
			Amount:    20,
			Fee:       0.0067,
			FeeAsset:  "USD",
			Exchange:  t.Name(),
			Type:      order.StopLimit,
			Side:      order.Buy,
			IsMaker:   true,
			Timestamp: tradeTime,
			Total:     4.202,
		}},
	}
	assert.Equal(t, exp, d, "executionOrderDetail should convert a trade with its fill")

	// The cases share ex and reuse d and err in order
	for _, priceType := range []string{"pct", "quote"} {
		t.Run(priceType+" trigger", func(t *testing.T) {
			d, err = ex.executionOrderDetail(&WebsocketExecution{OrderID: "OAIYAU-LGI3M-PFM5VW", ExecutionType: "status", Triggers: WebsocketExecutionTriggers{Reference: "last", Price: 5, PriceType: priceType, ActualPrice: 95000}})
			require.NoErrorf(t, err, "executionOrderDetail must not error for a %s trigger", priceType)
			assert.Equalf(t, 95000.0, d.TriggerPrice, "executionOrderDetail should report the trigger price a %s trigger works out to", priceType)
		})
	}

	// The cases share ex and reuse d and err in order
	for _, tc := range []struct {
		name, priceType string
		limit, exp      float64
	}{
		{name: "limit price without a type", limit: 80150, exp: 80150},
		{name: "static limit price", priceType: "static", limit: 80150, exp: 80150},
		{name: "quote limit price above the trigger price", priceType: "quote", limit: 150},
		{name: "quote limit price below the trigger price", priceType: "quote", limit: -150},
		{name: "pct limit price", priceType: "pct", limit: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, err = ex.executionOrderDetail(&WebsocketExecution{
				OrderID:        "OAIYAU-LGI3M-PFM5VW",
				ExecutionType:  "status",
				OrderType:      "trailing-stop-limit",
				LimitPrice:     tc.limit,
				LimitPriceType: tc.priceType,
				Triggers:       WebsocketExecutionTriggers{Reference: "last", Price: 500, PriceType: "quote", ActualPrice: 80000},
			})
			require.NoErrorf(t, err, "executionOrderDetail must not error for a %s", tc.name)
			assert.Equalf(t, tc.exp, d.Price, "executionOrderDetail should report an absolute limit price alone as the order's price for a %s", tc.name)
		})
	}
	// The cases share ex and reuse d and err in order
	for _, executionType := range []string{"pending_new", "new", "trade", "filled", "iceberg_refill", "canceled", "expired", "amended", "restated", "status"} {
		t.Run(executionType+" report with a static limit price", func(t *testing.T) {
			d, err = ex.executionOrderDetail(&WebsocketExecution{OrderID: "OAIYAU-LGI3M-PFM5VW", ExecutionType: executionType, OrderType: "limit", LimitPrice: 26510, LimitPriceType: "static"})
			require.NoErrorf(t, err, "executionOrderDetail must not error for the %s report", executionType)
			assert.Equalf(t, 26510.0, d.Price, "executionOrderDetail should report a static limit price as the order's price in the %s report", executionType)
		})
	}
	// The cases share ex and reuse d and err in order
	for _, orderType := range []string{"limit", "iceberg", "stop-loss-limit", "take-profit-limit", "trailing-stop-limit"} {
		t.Run(orderType+" order with a static limit price", func(t *testing.T) {
			d, err = ex.executionOrderDetail(&WebsocketExecution{OrderID: "OAIYAU-LGI3M-PFM5VW", ExecutionType: "new", OrderType: orderType, LimitPrice: 2650.5, LimitPriceType: "static"})
			require.NoErrorf(t, err, "executionOrderDetail must not error for the %s order", orderType)
			assert.Equalf(t, 2650.5, d.Price, "executionOrderDetail should report the %s order's static limit price as its price", orderType)
		})
	}

	// The cases share ex and reuse d and err in order
	for _, tc := range []struct {
		name      string
		execution WebsocketExecution
		remaining float64
	}{
		{name: "a snapshot entry partly filled", execution: WebsocketExecution{OrderStatus: "partially_filled", OrderQuantity: 10, CumulativeQuantity: 4}, remaining: 6},
		{name: "a pending order", execution: WebsocketExecution{ExecutionType: "pending_new", OrderStatus: "pending_new", OrderQuantity: 10}, remaining: 10},
		{name: "a new order", execution: WebsocketExecution{OrderStatus: "new", OrderQuantity: 10}, remaining: 10},
		{name: "a trade without the order's quantity", execution: WebsocketExecution{ExecutionType: "trade", OrderStatus: "partially_filled", CumulativeQuantity: 4}},
		{name: "a partly filled order's quantity without what has executed", execution: WebsocketExecution{ExecutionType: "amended", OrderStatus: "partially_filled", OrderQuantity: 10}},
		{name: "a filled order", execution: WebsocketExecution{ExecutionType: "filled", OrderStatus: "filled", OrderQuantity: 10, CumulativeQuantity: 10}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.execution.OrderID = "OAIYAU-LGI3M-PFM5VW"
			d, err = ex.executionOrderDetail(&tc.execution)
			require.NoErrorf(t, err, "executionOrderDetail must not error for %s", tc.name)
			assert.Equalf(t, tc.remaining, d.RemainingAmount, "executionOrderDetail should report what remains of %s", tc.name)
		})
	}

	d, err = ex.executionOrderDetail(&WebsocketExecution{OrderID: "OAIYAU-LGI3M-PFM5VW", ExecutionType: "pending_new", OrderStatus: "pending_new", Timestamp: tradeTime})
	require.NoError(t, err, "executionOrderDetail must not error for a pending order")
	assert.Equal(t, tradeTime, d.Date, "executionOrderDetail should date a pending order by its event")
	// The cases share ex and reuse d and err in order
	for _, tc := range []struct {
		filled float64
		exp    order.Status
	}{{0, order.Cancelled}, {0.0001, order.PartiallyFilledCancelled}, {20, order.PartiallyFilledCancelled}} {
		t.Run("cancelled after "+strconv.FormatFloat(tc.filled, 'f', -1, 64)+" filled", func(t *testing.T) {
			d, err = ex.executionOrderDetail(&WebsocketExecution{OrderID: "OAIYAU-LGI3M-PFM5VW", ExecutionType: "canceled", OrderStatus: "canceled", CumulativeQuantity: tc.filled, Timestamp: tradeTime})
			require.NoErrorf(t, err, "executionOrderDetail must not error for a cancellation after %v filled", tc.filled)
			assert.Equalf(t, tc.exp, d.Status, "executionOrderDetail should report a cancellation after %v filled as %s", tc.filled, tc.exp)
		})
	}
	for _, tc := range []struct{ name, feeAsset, exp string }{
		{"a later fill, its fee in an asset REST names differently", "BTC", "XBT"},
		{"a later fill, its fee in an asset listed since the names were read", "NEW", "NEW"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, err := ex.executionOrderDetail(&WebsocketExecution{
				OrderID:        "OAIYAU-LGI3M-PFM5VW",
				ExecutionType:  "trade",
				ExecutionID:    "TFEYXB-5OO6U-H7NFC6",
				LastPrice:      100,
				LastQuantity:   0.1,
				Cost:           10,
				CumulativeCost: 30,
				Fees:           []WebsocketExecutionFee{{Asset: tc.feeAsset, Quantity: 0.0001}},
			})
			require.NoError(t, err, "executionOrderDetail must not error")
			assert.Equal(t, 30.0, d.Cost, "executionOrderDetail should report the cost of all the order's fills as the order's")
			assert.Equal(t, []order.TradeHistory{{TID: "TFEYXB-5OO6U-H7NFC6", Price: 100, Amount: 0.1, Total: 10, Fee: 0.0001, FeeAsset: tc.exp, Exchange: ex.Name}}, d.Trades,
				"executionOrderDetail should report the fill's own cost, and its fee's asset as REST names it")
		})
	}
	for _, tc := range []struct {
		name       string
		postOnly   bool
		reduceOnly bool
		exp        order.TimeInForce
	}{
		{name: "post only", postOnly: true, exp: order.PostOnly},
		{name: "reduce only", reduceOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, err := ex.executionOrderDetail(&WebsocketExecution{OrderID: "OAIYAU-LGI3M-PFM5VW", ExecutionType: "new", PostOnly: tc.postOnly, ReduceOnly: tc.reduceOnly})
			require.NoErrorf(t, err, "executionOrderDetail must not error for a %s order", tc.name)
			assert.Equalf(t, tc.exp, d.TimeInForce, "executionOrderDetail should take post only alone as a time in force for a %s order", tc.name)
			assert.Equalf(t, tc.reduceOnly, d.ReduceOnly, "executionOrderDetail should report whether a %s order only reduces a position", tc.name)
		})
	}
	for _, tc := range []struct {
		name      string
		execution *WebsocketExecution
		err       error
	}{
		{name: "symbol", execution: &WebsocketExecution{Symbol: "BTC"}, err: errInvalidSymbol},
		{name: "side", execution: &WebsocketExecution{Side: "up"}, err: order.ErrSideIsInvalid},
		{name: "order type", execution: &WebsocketExecution{OrderType: "moon"}, err: errUnknownOrderType},
		{name: "order status", execution: &WebsocketExecution{OrderStatus: "moon"}, err: errUnknownOrderStatus},
		{name: "time in force", execution: &WebsocketExecution{TimeInForce: "GTX"}, err: order.ErrInvalidTimeInForce},
	} {
		t.Run("invalid "+tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := ex.executionOrderDetail(tc.execution)
			assert.ErrorIsf(t, err, tc.err, "executionOrderDetail should reject an execution by its %s", tc.name)
		})
	}
}

func TestWebsocketExecutionUnmarshalJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		data string
		exp  WebsocketExecution
	}{
		{"executed quantity given", `{"order_id":"OK4GJX-KSTLS-7DZZO5","exec_type":"canceled","order_qty":0.01,"cum_qty":0.005}`, WebsocketExecution{OrderID: "OK4GJX-KSTLS-7DZZO5", ExecutionType: "canceled", OrderQuantity: 0.01, CumulativeQuantity: 0.005, CumulativeQuantityReported: true}},
		{"nothing executed", `{"order_id":"OK4GJX-KSTLS-7DZZO5","exec_type":"canceled","order_qty":0.01,"cum_qty":0}`, WebsocketExecution{OrderID: "OK4GJX-KSTLS-7DZZO5", ExecutionType: "canceled", OrderQuantity: 0.01, CumulativeQuantityReported: true}},
		{"executed quantity left out", `{"order_id":"OK4GJX-KSTLS-7DZZO5","exec_type":"canceled","order_qty":0.01}`, WebsocketExecution{OrderID: "OK4GJX-KSTLS-7DZZO5", ExecutionType: "canceled", OrderQuantity: 0.01}},
		{"executed quantity null", `{"order_id":"OK4GJX-KSTLS-7DZZO5","exec_type":"canceled","order_qty":0.01,"cum_qty":null}`, WebsocketExecution{OrderID: "OK4GJX-KSTLS-7DZZO5", ExecutionType: "canceled", OrderQuantity: 0.01}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got WebsocketExecution
			require.NoError(t, got.UnmarshalJSON([]byte(tc.data)), "UnmarshalJSON must not error")
			assert.Equal(t, tc.exp, got, "UnmarshalJSON should decode the report, noting whether it gave the executed quantity")
		})
	}
	t.Run("executed quantity not a number", func(t *testing.T) {
		t.Parallel()
		var got WebsocketExecution
		assert.Error(t, got.UnmarshalJSON([]byte(`{"cum_qty":"0.005"}`)), "UnmarshalJSON should reject an executed quantity that is not a number")
	})
	t.Run("a list", func(t *testing.T) {
		t.Parallel()
		var got WebsocketExecution
		assert.Error(t, got.UnmarshalJSON([]byte(`[]`)), "UnmarshalJSON should reject a report that is not an object")
	})
}

func TestWebsocketProcessBalances(t *testing.T) { //nolint:tparallel // The subtests share ex, and the check after them counts the balance reads they started
	t.Parallel()
	server := &spotBalancesServer{reply: `{"error":[],"result":{"ZUSD":{"balance":"100","hold_trade":"10","credit":"50","credit_used":"20"}}}`}
	ex := newHTTPTestExchange(t, server.handle(t))
	seedTestAssetNames(ex)
	ex.spotBalances.interval = time.Millisecond
	useConnectedRefreshers(ex)
	require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{{AssetType: asset.Spot, Balances: accounts.CurrencyBalances{currency.XDG: {Total: 7, Free: 7}}}}, true), "Save must not error")

	snapshot := &wsChannelMessage{Type: wsTypeSnapshot, Data: json.RawMessage(`[{"asset":"USD","asset_class":"currency","balance":150,"wallets":[{"type":"spot","id":"main","balance":120},{"type":"earn","id":"flex","balance":30}]}]`)}
	require.NoError(t, ex.wsProcessBalances(t.Context(), snapshot), "wsProcessBalances must not error for a snapshot")
	expBalances := []WebsocketBalance{{Asset: "USD", AssetClass: "currency", Balance: 150, Wallets: []WebsocketWallet{{Type: "spot", ID: "main", Balance: 120}, {Type: "earn", ID: "flex", Balance: 30}}}}
	assert.Equal(t, []any{expBalances}, relayed(ex), "wsProcessBalances should relay a snapshot's balances")
	// The snapshot's spot wallet holds 120, but only Get Extended Balance reports the hold and the credit
	assertStoredSpotBalances(t, ex, accounts.CurrencyBalances{
		currency.USD: {Currency: currency.USD, Total: 100, Hold: 10, Free: 120, AvailableWithoutBorrow: 90, Borrowed: 20},
	}, "a snapshot should refresh the stored balances whole, the unused credit counted as free and a currency no longer listed removed")

	server.setReply(`{"error":[],"result":{"ZUSD":{"balance":"60","hold_trade":"0"},"XXBT":{"balance":"0.005","hold_trade":"0"}}}`)
	update := &wsChannelMessage{Type: "update", Data: json.RawMessage(`[{"ledger_id":"L4UESK-KG3EQ-UFO4T5","ref_id":"TJKLXX-PGMUI-4NTLXU","timestamp":"2023-09-22T10:33:05.709993Z","type":"trade","category":"trade","asset":"BTC","asset_class":"currency","wallet_type":"spot","wallet_id":"main","amount":-0.005,"fee":0,"balance":1.195}]`)}
	require.NoError(t, ex.wsProcessBalances(t.Context(), update), "wsProcessBalances must not error for an update")
	exp := []any{[]WebsocketLedgerEntry{{
		LedgerID:    "L4UESK-KG3EQ-UFO4T5",
		ReferenceID: "TJKLXX-PGMUI-4NTLXU",
		Timestamp:   time.Date(2023, 9, 22, 10, 33, 5, 709993000, time.UTC),
		Type:        "trade",
		Category:    "trade",
		Asset:       "BTC",
		AssetClass:  "currency",
		WalletType:  "spot",
		WalletID:    "main",
		Amount:      -0.005,
		Balance:     1.195,
	}}}
	assert.Equal(t, exp, relayed(ex), "wsProcessBalances should relay an update's ledger entries")
	assertStoredSpotBalances(t, ex, accounts.CurrencyBalances{
		currency.USD: {Currency: currency.USD, Total: 60, Free: 60, AvailableWithoutBorrow: 60},
		currency.XBT: {Currency: currency.XBT, Total: 0.005, Free: 0.005, AvailableWithoutBorrow: 0.005},
	}, "an update should refresh the stored balances")

	t.Run("relay full", func(t *testing.T) {
		fillRelay(t, ex)
		assert.ErrorContains(t, ex.wsProcessBalances(t.Context(), update), "channel buffer is full", "wsProcessBalances should return the error relaying an update")
		relayed(ex)
	})

	// The update's refresh reads the balances once more, so the refresher must be idle before the reads are counted
	require.Eventually(t, func() bool {
		ex.spotBalances.mu.Lock()
		defer ex.spotBalances.mu.Unlock()
		return !ex.spotBalances.running
	}, testWaitTimeout, time.Millisecond, "the refresher must finish the update's refresh")
	reads := server.readCount()
	// The cases share ex in order, and the check after the loop counts the balance reads they started
	for _, msg := range []*wsChannelMessage{{Type: wsTypeSnapshot, Data: json.RawMessage(`"bad"`)}, {Type: "update", Data: json.RawMessage(`"bad"`)}} {
		t.Run(msg.Type, func(t *testing.T) {
			assert.Errorf(t, ex.wsProcessBalances(t.Context(), msg), "wsProcessBalances should reject a %s that is not a list", msg.Type)
		})
	}
	assert.Never(t, func() bool { return server.readCount() != reads }, 50*time.Millisecond, time.Millisecond, "a message wsProcessBalances rejects should start no refresh")
}

func TestIntervalFromMinutes(t *testing.T) {
	t.Parallel()
	for minutes, exp := range map[uint64]kline.Interval{1: kline.OneMin, 60: kline.OneHour, 1440: kline.OneDay, 10080: kline.OneWeek, 21600: kline.FifteenDay} {
		t.Run(strconv.FormatUint(minutes, 10), func(t *testing.T) {
			t.Parallel()
			interval, err := intervalFromMinutes(minutes)
			require.NoErrorf(t, err, "intervalFromMinutes must not error for %d minutes", minutes)
			assert.Equalf(t, exp, interval, "intervalFromMinutes should return the interval of %d minutes", minutes)
		})
	}
	_, err := intervalFromMinutes(2)
	assert.ErrorIs(t, err, kline.ErrUnsupportedInterval, "intervalFromMinutes should reject an interval Kraken does not stream")
}

func TestFormatTradeID(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "110760685", formatTradeID(110760685), "formatTradeID should format the trade ID in decimal")
	assert.Equal(t, "0", formatTradeID(0), "formatTradeID should format a zero trade ID")
}
