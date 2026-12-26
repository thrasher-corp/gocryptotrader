package binance

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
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
	"github.com/thrasher-corp/gocryptotrader/exchange/stream"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket/orderbookmanager"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/futures"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/logtest"
	testsubs "github.com/thrasher-corp/gocryptotrader/internal/testing/subscriptions"
	testutils "github.com/thrasher-corp/gocryptotrader/internal/testing/utils"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
	"github.com/thrasher-corp/gocryptotrader/types"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

var (
	errTestNoSnapshot   = errors.New("no snapshot in this test")
	errTestDial         = errors.New("test dial failure")
	errTestRetryAttempt = errors.New("test retry attempt failure")
)

type derivativesBookSetting struct {
	levels   int
	interval kline.Interval
}

// String names the setting for test cases
func (s derivativesBookSetting) String() string {
	kind := "diff book"
	if s.levels != 0 {
		kind = strconv.Itoa(s.levels) + "-level book"
	}
	if s.interval == 0 {
		return kind + " without a speed"
	}
	return kind + " at " + s.interval.Short()
}

// derivativesBookStreams names the stream of each derivatives order book setting. USDⓈ-M and COIN-M books without a speed
// update every 250ms, while options books always name their speed
var derivativesBookStreams = map[derivativesBookSetting]string{
	{0, 0}: "depth", {0, kline.HundredMilliseconds}: "depth@100ms", {0, kline.FiveHundredMilliseconds}: "depth@500ms",
	{5, 0}: "depth5", {5, kline.HundredMilliseconds}: "depth5@100ms", {5, kline.FiveHundredMilliseconds}: "depth5@500ms",
	{10, 0}: "depth10", {10, kline.HundredMilliseconds}: "depth10@100ms", {10, kline.FiveHundredMilliseconds}: "depth10@500ms",
	{20, 0}: "depth20", {20, kline.HundredMilliseconds}: "depth20@100ms", {20, kline.FiveHundredMilliseconds}: "depth20@500ms",
}

// derivativesBookSettings returns the order book settings a derivatives asset takes, in a fixed order; options take
// only those naming a speed
func derivativesBookSettings(a asset.Item) []derivativesBookSetting {
	settings := make([]derivativesBookSetting, 0, 12)
	for _, levels := range []int{0, 5, 10, 20} {
		for _, interval := range []kline.Interval{0, kline.HundredMilliseconds, kline.FiveHundredMilliseconds} {
			if interval != 0 || a != asset.Options {
				settings = append(settings, derivativesBookSetting{levels, interval})
			}
		}
	}
	return settings
}

// fixtureTime converts a millisecond fixture timestamp
func fixtureTime(ms int64) types.Time {
	return types.Time(time.UnixMilli(ms))
}

// streamRequestRecorder records the requests a mock stream server receives and answers them. reply returns the frame
// sent back for a request, or nil for the success reply
type streamRequestRecorder struct {
	mu       sync.Mutex
	requests []DerivativesStreamRequest
	reply    func(*DerivativesStreamRequest) []byte
}

func (r *streamRequestRecorder) handle(tb testing.TB, msg []byte, w *gws.Conn) error {
	tb.Helper()
	var req DerivativesStreamRequest
	if err := json.Unmarshal(msg, &req); err != nil {
		return err
	}
	r.mu.Lock()
	r.requests = append(r.requests, req)
	r.mu.Unlock()
	resp := fmt.Appendf(nil, `{"result":null,"id":%d}`, req.ID)
	if r.reply != nil {
		if custom := r.reply(&req); custom != nil {
			resp = custom
		}
	}
	return w.WriteMessage(gws.TextMessage, resp)
}

func (r *streamRequestRecorder) recorded() []DerivativesStreamRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]DerivativesStreamRequest(nil), r.requests...)
}

// newDerivativesWsTestExchange returns a test exchange whose REST requests are served from testdata/http.json and
// whose connections are dialled, without subscriptions, to a mock stream server answering with recorder
func newDerivativesWsTestExchange(t *testing.T, recorder *streamRequestRecorder) *Exchange {
	t.Helper()
	ex := newDerivativesTestExchange(t)
	require.NoError(t, testexch.MockHTTPInstance(ex), "MockHTTPInstance must not error")
	s := httptest.NewTestServer(t, mockws.CurryWsMockUpgrader(t, recorder.handle))
	s.Start()
	require.NoError(t, ex.Websocket.SetAllConnectionURLs("ws"+strings.TrimPrefix(s.URL, "http")), "SetAllConnectionURLs must not error")
	ex.Features.Subscriptions = subscription.List{}
	ex.Websocket.SetSubscriptionsNotRequired()
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	t.Cleanup(func() {
		// Disabled first, as the connection monitor would otherwise redial the closed mock server; the monitor may then
		// shut the websocket down itself
		assert.NoError(t, ex.Websocket.Disable(), "Disable should not error")
		if err := shutdownWithin(ex); err != nil {
			assert.ErrorIs(t, err, websocket.ErrNotConnected, "Shutdown should only fail once the monitor has shut the websocket down")
		}
	})
	return ex
}

// liveStreamsSkip is why the live derivatives stream cases skip in the mock build
const liveStreamsSkip = "live websocket streams are only tested with -tags mock_test_off"

// newLiveDerivativesExchange returns an exchange set up from the test configuration with only asset a enabled, so the
// WebSocket API connection, which the derivatives streams do not use, is not registered, and with the test credentials
// when they are set
func newLiveDerivativesExchange(t *testing.T, a asset.Item) *Exchange {
	t.Helper()
	root, err := testutils.RootPathFromCWD()
	require.NoError(t, err, "RootPathFromCWD must not error")
	cfg := &config.Config{}
	require.NoError(t, cfg.LoadConfig(filepath.Join(root, "testdata", "configtest.json"), true), "LoadConfig must not error")
	exchCfg, err := cfg.GetExchangeConfig("Binance")
	require.NoError(t, err, "GetExchangeConfig must not error")
	for _, other := range exchCfg.CurrencyPairs.GetAssetTypes(false) {
		if other != a {
			require.NoErrorf(t, exchCfg.CurrencyPairs.SetAssetEnabled(other, false), "SetAssetEnabled must not error for %s", other)
		}
	}
	ex := new(Exchange)
	ex.SetDefaults()
	ex.Websocket = sharedtestvalues.NewTestWebsocket()
	ex.Accounts = accounts.MustNewAccounts(ex)
	require.NoError(t, ex.Setup(exchCfg), "Setup must not error")
	ex.Name = t.Name()
	if apiCredentials.Key != "" && apiCredentials.Secret != "" {
		sharedtestvalues.SetTestCredentials(ex, apiCredentials)
	}
	return ex
}

// connectLiveDerivatives connects ex's websocket to Binance with subs as its configured subscriptions, so the stream
// connections made are those of the subscriptions and, with authenticated websocket use, the enabled asset's private
// connection. A pair other than the empty pair becomes a's one pair
func connectLiveDerivatives(t *testing.T, ex *Exchange, a asset.Item, pair currency.Pair, subs subscription.List) {
	t.Helper()
	if !pair.IsEmpty() {
		require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, currency.Pairs{pair}, false), "StorePairs must not error for %s", a)
		require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, currency.Pairs{pair}, true), "StorePairs must not error for %s", a)
	}
	ex.Features.Subscriptions = subs
	// Registered before connecting, as a failed connection leaves the connection monitor trying again
	t.Cleanup(func() {
		// Disabled first, as the connection monitor would otherwise keep reconnecting after the test; the monitor may
		// then shut the websocket down itself
		assert.NoError(t, ex.Websocket.Disable(), "Disable should not error")
		if err := ex.Websocket.Shutdown(); err != nil {
			assert.ErrorIs(t, err, websocket.ErrNotConnected, "Shutdown should only fail once the monitor has shut the websocket down")
		}
	})
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
}

// liveTickerSubscriptions returns a's stored ticker subscriptions once connectLiveDerivatives has subscribed them
func liveTickerSubscriptions(t *testing.T, ex *Exchange, a asset.Item) subscription.List {
	t.Helper()
	subs := slices.DeleteFunc(ex.Websocket.GetSubscriptions(), func(s *subscription.Subscription) bool {
		return s.Asset != a || s.Channel != subscription.TickerChannel
	})
	require.Lenf(t, subs, 1, "the %s ticker must be subscribed", a)
	return subs
}

// liveListenKeys is held for reading by the live cases that need the account's listen keys to stay valid until they
// end, and for writing by the live cases closing the keys, which run in parallel with them
var liveListenKeys sync.RWMutex

// liveUserDataConnections are the private connections whose user data streams the live cases subscribe to
var liveUserDataConnections = []struct {
	filter string
	a      asset.Item
}{
	{usdtmPrivateFilter, asset.USDTMarginedFutures},
	{coinmPrivateFilter, asset.CoinMarginedFutures},
	{optionsPrivateFilter, asset.Options},
}

// liveUserDataSubscription returns a's stored user data stream subscription once authenticated websocket use has
// subscribed it
func liveUserDataSubscription(t *testing.T, ex *Exchange, a asset.Item) *subscription.Subscription {
	t.Helper()
	subs := slices.DeleteFunc(ex.Websocket.GetSubscriptions(), func(s *subscription.Subscription) bool {
		return s.Asset != a || s.Channel != userDataStreamChannel
	})
	require.Lenf(t, subs, 1, "the %s user data stream must be subscribed", a)
	return subs[0]
}

// failingDialConnection is a connection whose dial fails
type failingDialConnection struct{ websocket.Connection }

func (failingDialConnection) Dial(context.Context, *gws.Dialer, http.Header, url.Values) error {
	return errTestDial
}

// matchRecordingConnection records the signatures and frames of the request replies routed to it, returning err for each
type matchRecordingConnection struct {
	websocket.Connection
	signatures []any
	replies    []string
	err        error
}

func (c *matchRecordingConnection) RequireMatchWithData(signature any, data []byte) error {
	c.signatures = append(c.signatures, signature)
	c.replies = append(c.replies, string(data))
	return c.err
}

// repliedConnection stands in for a stream connection, recording the signature and frame of each request sent over it
type repliedConnection struct {
	websocket.Connection
	answer     func(context.Context, request.EndpointLimit, any, any) ([]byte, error)
	mu         sync.Mutex
	signatures []any
	frames     []string
}

func (c *repliedConnection) SendMessageReturnResponse(ctx context.Context, limit request.EndpointLimit, signature, payload any) ([]byte, error) {
	return c.answer(ctx, limit, signature, payload)
}

// sent returns the frames of the requests sent so far, with <id> in place of each request's ID
func (c *repliedConnection) sent() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.frames)
}

// newRepliedConnection returns a stand-in stream connection answering each request with reply, and the context its
// requests must be sent with. Each request must carry the signature its reply is matched by as its ID and draw on the
// connection's message rate. <id> stands for the request's ID in the frame reply is given and in the answer it returns
func newRepliedConnection(t *testing.T, reply func(frame string) (string, error)) (context.Context, *repliedConnection) {
	t.Helper()
	type requestKey struct{}
	ctx := context.WithValue(t.Context(), requestKey{}, t.Name())
	conn := &repliedConnection{}
	conn.answer = func(got context.Context, limit request.EndpointLimit, signature, payload any) ([]byte, error) {
		assert.Same(t, ctx, got, "the request should be sent with the caller's context")
		assert.Equal(t, wsConnectionMessageRate, limit, "the request should draw on the connection's message rate")
		id, err := json.Marshal(signature)
		if err != nil {
			return nil, err
		}
		frame, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		assert.Containsf(t, string(frame), `"id":`+string(id), "the request should carry its signature as its ID in %s", frame)
		normalised := strings.Replace(string(frame), `"id":`+string(id), `"id":<id>`, 1)
		conn.mu.Lock()
		conn.signatures = append(conn.signatures, signature)
		conn.frames = append(conn.frames, normalised)
		conn.mu.Unlock()
		answer, err := reply(normalised)
		if err != nil {
			return nil, err
		}
		return []byte(strings.ReplaceAll(answer, "<id>", string(id))), nil
	}
	return ctx, conn
}

// subscriptionStates returns the states of subscriptions by stream name
func subscriptionStates(subs subscription.List) map[string]subscription.State {
	states := make(map[string]subscription.State, len(subs))
	for _, s := range subs {
		states[s.QualifiedChannel] = s.State()
	}
	return states
}

// subscriptionRequestCase is a SUBSCRIBE or UNSUBSCRIBE request for three streams and what handling its reply must leave
type subscriptionRequestCase struct {
	name     string
	method   string
	reply    string
	replyErr error
	recorded bool // the first subscription is marked subscribed while the request awaits its reply
	removed  bool // the first subscription is removed while the request awaits its reply
	state    subscription.State
	stored   bool
	errs     []error
	errText  string
}

// testSubscriptionRequests runs manage, which sends one subscription request and records its outcome, over cases. It
// checks the request's frame, the subscriptions stored and their states while the request awaits its reply and after it,
// that a subscription of another request is left alone, and that a list that cannot be recorded sends no request
func testSubscriptionRequests(t *testing.T, cases []subscriptionRequestCase, manage func(*Exchange, context.Context, websocket.Connection, string, subscription.List) error) {
	t.Helper()
	const depth, trades, candles, prices = "btcusdt@depth@100ms", "btcusdt@aggTrade", "btcusdt@kline_1m", "btcusdt@ticker"
	newExchange := func(t *testing.T) *Exchange {
		t.Helper()
		ex := new(Exchange)
		ex.Websocket = sharedtestvalues.NewTestWebsocket()
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(nil, &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: depth}), "AddSuccessfulSubscriptions must not error")
		return ex
	}
	for i := range cases {
		t.Run(cases[i].name, func(t *testing.T) {
			t.Parallel()
			tc := &cases[i]
			ex := newExchange(t)
			// Out of order, as the request names its streams in order
			subs := subscription.List{
				{Channel: subscription.TickerChannel, QualifiedChannel: prices},
				{Channel: subscription.AllTradesChannel, QualifiedChannel: trades},
				{Channel: subscription.CandlesChannel, QualifiedChannel: candles},
			}
			pending := subscription.SubscribingState
			if tc.method == wsUnsubscribeMethod {
				pending = subscription.UnsubscribingState
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(nil, subs...), "AddSuccessfulSubscriptions must not error")
			}
			ctx, conn := newRepliedConnection(t, func(string) (string, error) {
				exp := map[string]subscription.State{depth: subscription.SubscribedState, trades: pending, candles: pending, prices: pending}
				assert.Equal(t, exp, subscriptionStates(ex.Websocket.GetSubscriptions()), "the subscriptions should be stored as pending while the request awaits its reply")
				if tc.recorded {
					assert.NoError(t, subs[0].SetState(subscription.SubscribedState), "SetState should not error for a pending subscription")
				}
				if tc.removed {
					assert.NoError(t, ex.Websocket.RemoveSubscriptions(nil, subs[0]), "RemoveSubscriptions should not error for a pending subscription")
				}
				return tc.reply, tc.replyErr
			})
			err := manage(ex, ctx, conn, tc.method, subs)
			if len(tc.errs) == 0 {
				assert.NoError(t, err, "an accepted request should not error")
			}
			for _, expected := range tc.errs {
				assert.ErrorIs(t, err, expected, "every cause of the failure should be reported")
			}
			if tc.errText != "" {
				assert.EqualError(t, err, tc.errText, "the error should name the request's outcome and its streams")
			}
			assert.Equal(t, []string{`{"method":"` + tc.method + `","params":["btcusdt@aggTrade","btcusdt@kline_1m","btcusdt@ticker"],"id":<id>}`}, conn.sent(), "one request should name every stream")
			named := map[string]subscription.State{trades: tc.state, candles: tc.state, prices: tc.state}
			assert.Equal(t, named, subscriptionStates(subs), "every subscription should take the state the reply leaves it in")
			stored := map[string]subscription.State{depth: subscription.SubscribedState}
			if tc.stored {
				maps.Copy(stored, named)
			}
			assert.Equal(t, stored, subscriptionStates(ex.Websocket.GetSubscriptions()), "the store should hold the subscriptions the reply leaves in place, and the one of an earlier request")
		})
	}
	for _, tc := range []struct {
		name   string
		method string
		sub    *subscription.Subscription
		state  subscription.State
		err    error
	}{
		{"subscription stored already", wsSubscribeMethod, &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: depth}, subscription.SubscribingState, subscription.ErrDuplicate},
		{"unsubscription awaiting its reply already", wsUnsubscribeMethod, &subscription.Subscription{Channel: subscription.TickerChannel, QualifiedChannel: prices}, subscription.UnsubscribingState, subscription.ErrInStateAlready},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newExchange(t)
			require.NoErrorf(t, tc.sub.SetState(tc.state), "SetState must not error for state %d", tc.state)
			ctx, conn := newRepliedConnection(t, func(string) (string, error) { return `{"result":null,"id":<id>}`, nil })
			assert.ErrorIs(t, manage(ex, ctx, conn, tc.method, subscription.List{tc.sub}), tc.err, "a subscription that cannot be recorded should be refused")
			assert.Empty(t, conn.sent(), "no request should be sent for a refused subscription")
		})
	}
}

// testSubscriptionBatches checks that manage, which subscribes or unsubscribes a list with method, names every stream
// once in requests of up to 50 streams, and that a rejected request leaves the outcome of the others alone
func testSubscriptionBatches(t *testing.T, method string, manage func(*Exchange, context.Context, websocket.Connection, subscription.List) error) {
	t.Helper()
	for _, tc := range []struct {
		name     string
		streams  int
		requests []int // the streams each request names, in ascending order
		rejected bool  // whether Binance rejects the request naming the last stream
	}{
		{name: "no stream"},
		{name: "one stream", streams: 1, requests: []int{1}},
		{name: "as many streams as a request takes", streams: 50, requests: []int{50}},
		{name: "one stream more than a request takes", streams: 51, requests: []int{1, 50}},
		{name: "three requests", streams: 101, requests: []int{1, 50, 50}},
		{name: "last request rejected", streams: 102, requests: []int{2, 50, 50}, rejected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			ex.Websocket = sharedtestvalues.NewTestWebsocket()
			subs := make(subscription.List, tc.streams)
			names := make([]string, tc.streams)
			for i := range subs {
				names[i] = fmt.Sprintf("btcusdt@%03d", i)
				subs[i] = &subscription.Subscription{Channel: names[i], QualifiedChannel: names[i]}
			}
			if method == wsUnsubscribeMethod {
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(nil, subs...), "AddSuccessfulSubscriptions must not error")
			}
			ctx, conn := newRepliedConnection(t, func(frame string) (string, error) {
				if tc.rejected && strings.Contains(frame, names[tc.streams-1]) {
					return `{"error":{"code":2,"msg":"Invalid request: unknown variant"},"id":<id>}`, nil
				}
				return `{"result":null,"id":<id>}`, nil
			})
			err := manage(ex, ctx, conn, subs)
			assert.Equalf(t, tc.rejected, err != nil, "a rejected request alone should be reported, not %v", err)
			var requests []int
			var streams []string
			for _, frame := range conn.sent() {
				var req struct {
					Method string   `json:"method"`
					Params []string `json:"params"`
				}
				require.NoError(t, json.Unmarshal([]byte(strings.Replace(frame, "<id>", "1", 1)), &req), "a request must decode")
				assert.Equal(t, method, req.Method, "each request should use the method")
				requests = append(requests, len(req.Params))
				streams = append(streams, req.Params...)
			}
			slices.Sort(requests)
			slices.Sort(streams)
			assert.Equal(t, tc.requests, requests, "each request should name up to 50 streams")
			assert.ElementsMatch(t, names, streams, "each stream should be named once")
			exp := map[string]subscription.State{}
			for i, name := range names {
				switch rejected := tc.rejected && i >= 100; {
				case method == wsSubscribeMethod && !rejected:
					exp[name] = subscription.SubscribedState
				case method == wsUnsubscribeMethod && rejected:
					exp[name] = subscription.UnsubscribingState
				}
			}
			assert.Equal(t, exp, subscriptionStates(ex.Websocket.GetSubscriptions()), "the store should hold the streams Binance still sends")
		})
	}
}

func TestWebsocketDerivativesConnect(t *testing.T) { //nolint:tparallel // the cases share ex, so they run in order while the test runs in parallel
	t.Parallel()
	err := e.WebsocketDerivativesConnect(t.Context(), failingDialConnection{})
	assert.ErrorIs(t, err, errTestDial, "WebsocketDerivativesConnect should return the dial error")

	ex := testexch.MockWebsocketInstance[Exchange](t, mockws.CurryWsMockUpgrader(t, mockws.EchoHandler))
	// The cases share ex and its connections, so they run in order
	for _, filter := range []string{usdtmPublicFilter, usdtmMarketFilter, usdtmPrivateFilter, coinmFilter, coinmPrivateFilter, optionsPublicFilter, optionsMarketFilter, optionsPrivateFilter} {
		t.Run(subtestName(filter), func(t *testing.T) {
			_, err := ex.Websocket.GetConnection(filter)
			assert.NoErrorf(t, err, "WebsocketDerivativesConnect should dial the %s connection at its configured URL", filter)
		})
	}
}

func TestGenerateUSDTMarginedFuturesPublicSubscriptions(t *testing.T) {
	t.Parallel()
	ex := newDerivativesTestExchange(t)
	subs, err := ex.generateUSDTMarginedFuturesPublicSubscriptions(t.Context())
	require.NoError(t, err, "generateUSDTMarginedFuturesPublicSubscriptions must not error")
	testsubs.EqualLists(t, subscription.List{
		{Channel: subscription.OrderbookChannel, Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testUSDTMarginedFuturesPair}, Interval: kline.HundredMilliseconds, QualifiedChannel: "btcusdt@depth@100ms"},
	}, subs)

	require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.USDTMarginedFutures, false), "SetAssetEnabled must not error")
	subs, err = ex.generateUSDTMarginedFuturesPublicSubscriptions(t.Context())
	require.NoError(t, err, "generating subscriptions for a disabled asset must not error")
	assert.Empty(t, subs, "a disabled asset should generate no subscriptions, so its connection is skipped")
}

func TestGenerateUSDTMarginedFuturesMarketSubscriptions(t *testing.T) {
	t.Parallel()
	ex := newDerivativesTestExchange(t)
	subs, err := ex.generateUSDTMarginedFuturesMarketSubscriptions(t.Context())
	require.NoError(t, err, "generateUSDTMarginedFuturesMarketSubscriptions must not error")
	testsubs.EqualLists(t, subscription.List{
		{Channel: subscription.TickerChannel, Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testUSDTMarginedFuturesPair}, QualifiedChannel: "btcusdt@ticker"},
		{Channel: subscription.AllTradesChannel, Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testUSDTMarginedFuturesPair}, QualifiedChannel: "btcusdt@aggTrade"},
		{Channel: subscription.CandlesChannel, Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testUSDTMarginedFuturesPair}, Interval: kline.OneMin, QualifiedChannel: "btcusdt@kline_1m"},
	}, subs)

	require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.USDTMarginedFutures, false), "SetAssetEnabled must not error")
	subs, err = ex.generateUSDTMarginedFuturesMarketSubscriptions(t.Context())
	require.NoError(t, err, "generating subscriptions for a disabled asset must not error")
	assert.Empty(t, subs, "a disabled asset should generate no subscriptions, so its connection is skipped")
}

func TestIsOrderbookSubscription(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		sub  *subscription.Subscription
		exp  bool
	}{
		{"order book", &subscription.Subscription{Channel: subscription.OrderbookChannel}, true},
		{"order book of every asset", &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.All, Interval: kline.HundredMilliseconds}, true},
		{"top levels of an order book", &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.USDTMarginedFutures, Levels: 20}, true},
		{"ticker", &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.USDTMarginedFutures}, false},
		{"trades", &subscription.Subscription{Channel: subscription.AllTradesChannel, Asset: asset.USDTMarginedFutures}, false},
		{"candles", &subscription.Subscription{Channel: subscription.CandlesChannel, Asset: asset.USDTMarginedFutures, Interval: kline.OneMin}, false},
		{"orders", &subscription.Subscription{Channel: subscription.MyOrdersChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}, false},
		{"ticker with order book levels", &subscription.Subscription{Channel: subscription.TickerChannel, Levels: 20, QualifiedChannel: "btcusdt@depth20"}, false},
		{"order book stream's name", &subscription.Subscription{Channel: "depth"}, false},
		{"no channel", &subscription.Subscription{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, isOrderbookSubscription(tc.sub), "isOrderbookSubscription should tell an order book by its channel alone")
		})
	}
}

func TestGenerateUSDTMarginedFuturesUserDataSubscriptions(t *testing.T) {
	t.Parallel()
	testUserDataSubscriptionGenerator(t, asset.USDTMarginedFutures, (*Exchange).generateUSDTMarginedFuturesUserDataSubscriptions)
}

func TestGenerateDerivativesSubscriptions(t *testing.T) {
	t.Parallel()
	t.Run("partial failure", func(t *testing.T) {
		t.Parallel()
		ex := newDerivativesTestExchange(t)
		// An enabled asset whose pairs cannot be formatted must not fail every other connection
		require.NoError(t, ex.CurrencyPairs.Store(asset.USDTMarginedFutures, &currency.PairStore{
			AssetEnabled: true,
			Available:    currency.Pairs{testUSDTMarginedFuturesPair},
			Enabled:      currency.Pairs{testUSDTMarginedFuturesPair},
		}), "Store must not error")
		_, err := ex.generateDerivativesSubscriptions(asset.USDTMarginedFutures, func(*subscription.Subscription) bool { return true })
		assert.ErrorIs(t, err, websocket.ErrSubscriptionPartial, "generateDerivativesSubscriptions should return a partial subscription error")
	})
}

func TestGenerateConfiguredDerivativesSubscriptions(t *testing.T) {
	t.Parallel()
	root, err := testutils.RootPathFromCWD()
	require.NoError(t, err, "RootPathFromCWD must not error")
	// The configuration asks for a USDⓈ-M partial book, USDⓈ-M trades of a pair of its own and no USDⓈ-M candles, for
	// COIN-M tickers alone, for options candles of another interval without tickers, and for nothing on spot; the order
	// book subscriptions of an asset keep to one a pair, and a subscription Binance has no stream for is reported
	// without holding up the others
	setup := func(t *testing.T, subs subscription.List) *Exchange {
		t.Helper()
		cfg := &config.Config{}
		require.NoError(t, cfg.LoadConfig(filepath.Join(root, "testdata", "configtest.json"), true), "LoadConfig must not error")
		exchCfg, err := cfg.GetExchangeConfig("Binance")
		require.NoError(t, err, "GetExchangeConfig must not error")
		exchCfg.Features.Subscriptions = subs
		ex := new(Exchange)
		ex.SetDefaults()
		ex.Websocket = sharedtestvalues.NewTestWebsocket()
		ex.Accounts = accounts.MustNewAccounts(ex)
		require.NoError(t, ex.Setup(exchCfg), "Setup must not error")
		for a, p := range map[asset.Item]currency.Pair{asset.USDTMarginedFutures: testUSDTMarginedFuturesPair, asset.CoinMarginedFutures: testCoinMarginedFuturesPair, asset.Options: testOptionsPair} {
			require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, currency.Pairs{p}, false), "StorePairs must not error for %s available pairs", a)
			require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, currency.Pairs{p}, true), "StorePairs must not error for %s enabled pairs", a)
		}
		return ex
	}
	ex := setup(t, subscription.List{
		{Enabled: false, Asset: asset.Spot, Channel: subscription.TickerChannel},
		{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.TickerChannel},
		{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.AllTradesChannel, Pairs: currency.Pairs{testUSDTMarginedFuturesDisabledPair}},
		{Enabled: false, Asset: asset.USDTMarginedFutures, Channel: subscription.CandlesChannel, Interval: kline.OneMin},
		{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.OrderbookChannel, Levels: 20, Interval: kline.HundredMilliseconds},
		{Enabled: true, Asset: asset.CoinMarginedFutures, Channel: subscription.TickerChannel},
		{Enabled: true, Asset: asset.CoinMarginedFutures, Channel: subscription.OrderbookChannel, Interval: kline.OneMin},
		{Enabled: false, Asset: asset.Options, Channel: subscription.TickerChannel},
		{Enabled: true, Asset: asset.Options, Channel: subscription.CandlesChannel, Interval: kline.FiveMin},
		{Enabled: true, Asset: asset.Options, Channel: subscription.OrderbookChannel, Levels: 10, Interval: kline.HundredMilliseconds},
		{Enabled: true, Asset: asset.Options, Channel: subscription.OrderbookChannel, Interval: kline.HundredMilliseconds},
	})
	type generationCase struct {
		name     string
		generate func(*Exchange, context.Context) (subscription.List, error)
		exp      subscription.List
		partial  bool
		setup    func(*testing.T) *Exchange
	}
	type listedStream struct {
		pair  currency.Pair
		topic string
	}
	const explicitPairs = "explicit pairs determine the streams/"
	listing := func(name string, a asset.Item, template *subscription.Subscription, available, enabled currency.Pairs, generate func(*Exchange, context.Context) (subscription.List, error), streams ...listedStream) generationCase {
		listed := make(currency.Pairs, 0, len(streams))
		want := make(subscription.List, 0, len(streams))
		for _, stream := range streams {
			listed = append(listed, stream.pair)
			s := template.Clone()
			s.Asset = a
			s.Pairs = currency.Pairs{stream.pair}
			s.QualifiedChannel = stream.topic
			want = append(want, s)
		}
		return generationCase{
			name: explicitPairs + name, generate: generate, exp: want,
			setup: func(t *testing.T) *Exchange {
				t.Helper()
				configured := template.Clone()
				configured.Pairs = listed
				rowExchange := setup(t, subscription.List{configured})
				require.NoError(t, rowExchange.CurrencyPairs.StorePairs(a, available, false), "StorePairs must set the available pairs")
				require.NoError(t, rowExchange.CurrencyPairs.StorePairs(a, enabled, true), "StorePairs must set the enabled pairs")
				return rowExchange
			},
		}
	}
	trades := func(name string, a, configuredAsset asset.Item, available, enabled currency.Pairs, generate func(*Exchange, context.Context) (subscription.List, error), streams ...listedStream) generationCase {
		return listing(name, a, &subscription.Subscription{Enabled: true, Asset: configuredAsset, Channel: subscription.AllTradesChannel}, available, enabled, generate, streams...)
	}
	btcUSDC := currency.NewPairWithDelimiter("BTC", "USDC", currency.UnderscoreDelimiter)
	bnbUSDT := currency.NewPairWithDelimiter("BNB", "USDT", currency.UnderscoreDelimiter)
	dotPerpetual := currency.NewPairWithDelimiter("DOTUSD", "PERP", currency.UnderscoreDelimiter)
	ethPut := currency.NewPairWithDelimiter("ETH", "261009-2700-P", currency.DashDelimiter)
	firstStrike := currency.NewPairWithDelimiter("ETH", "261225-2700-C", currency.DashDelimiter)
	strikes := make([]listedStream, 0, 51)
	for i := range 50 {
		strike := strconv.Itoa(2700 + 10*i)
		pair := currency.NewPairWithDelimiter("ETH", "261225-"+strike+"-C", currency.UnderscoreDelimiter)
		strikes = append(strikes, listedStream{pair, "eth-261225-" + strike + "-c@optionTrade"})
	}
	strikes = append(strikes, listedStream{currency.NewPairWithDelimiter("BTC", "261225-2700-C", currency.DashDelimiter), "btc-261225-2700-c@optionTrade"})
	delimiters := []string{currency.UnderscoreDelimiter, currency.DashDelimiter, currency.ForwardSlashDelimiter}
	moreStrikes := make([]listedStream, 0, 202)
	for i := range 201 {
		strike := strconv.Itoa(2700 + 10*i)
		pair := currency.NewPairWithDelimiter("ETH", "261225-"+strike+"-C", delimiters[i%len(delimiters)])
		moreStrikes = append(moreStrikes, listedStream{pair, "eth-261225-" + strike + "-c@optionTrade"})
	}
	moreStrikes = append(moreStrikes, listedStream{currency.NewPairWithDelimiter("BTC", "261225-2700-C", currency.ForwardSlashDelimiter), "btc-261225-2700-c@optionTrade"})
	usdtMarginedPerpetuals := make([]listedStream, 0, 51)
	coinMarginedPerpetuals := make([]listedStream, 0, 51)
	for i := range 51 {
		base := "ALT" + strconv.Itoa(i)
		usdtMarginedPerpetuals = append(usdtMarginedPerpetuals, listedStream{currency.NewPairWithDelimiter(base, "USDT", currency.UnderscoreDelimiter), strings.ToLower(base) + "usdt@aggTrade"})
		coinMarginedPerpetuals = append(coinMarginedPerpetuals, listedStream{currency.NewPairWithDelimiter(base+"USD", "PERP", currency.UnderscoreDelimiter), strings.ToLower(base) + "usd_perp@aggTrade"})
	}
	ethfiUSDT := currency.NewPairWithDelimiter("ETHFI", "USDT", currency.UnderscoreDelimiter)
	xrpUSDT := currency.NewPairWithDelimiter("XRP", "USDT", currency.UnderscoreDelimiter)
	expand := func(template *subscription.Subscription, streams ...listedStream) subscription.List {
		subs := make(subscription.List, 0, len(streams))
		for _, stream := range streams {
			s := template.Clone()
			s.Pairs = currency.Pairs{stream.pair}
			s.QualifiedChannel = stream.topic
			subs = append(subs, s)
		}
		return subs
	}
	withPairs := func(template *subscription.Subscription, pairs ...currency.Pair) *subscription.Subscription {
		s := template.Clone()
		s.Pairs = slices.Clone(pairs)
		return s
	}
	bnbUSDTSlash := currency.NewPairWithDelimiter("BNB", "USDT", currency.ForwardSlashDelimiter)
	usdtMarginedTrades := &subscription.Subscription{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.AllTradesChannel}
	usdtMarginedTicker := &subscription.Subscription{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.TickerChannel}
	usdtMarginedCandles := &subscription.Subscription{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.CandlesChannel, Interval: kline.OneMin}
	usdtMarginedMonthlyCandles := &subscription.Subscription{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.CandlesChannel, Interval: kline.OneMonth}
	usdtMarginedBook := &subscription.Subscription{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.OrderbookChannel, Levels: 5, Interval: kline.HundredMilliseconds}
	coinMarginedTicker := &subscription.Subscription{Enabled: true, Asset: asset.CoinMarginedFutures, Channel: subscription.TickerChannel}
	coinMarginedCandles := &subscription.Subscription{Enabled: true, Asset: asset.CoinMarginedFutures, Channel: subscription.CandlesChannel, Interval: kline.OneMin}
	coinMarginedBook := &subscription.Subscription{Enabled: true, Asset: asset.CoinMarginedFutures, Channel: subscription.OrderbookChannel}
	optionsTicker := &subscription.Subscription{Enabled: true, Asset: asset.Options, Channel: subscription.TickerChannel}
	optionsBook := &subscription.Subscription{Enabled: true, Asset: asset.Options, Channel: subscription.OrderbookChannel, Levels: 10, Interval: kline.HundredMilliseconds}
	optionsCandles := &subscription.Subscription{Enabled: true, Asset: asset.Options, Channel: subscription.CandlesChannel, Interval: kline.OneMin}
	usdtMarginedPairs := currency.Pairs{testUSDTMarginedFuturesPair, testUSDTMarginedFuturesDisabledPair}
	coinMarginedPairs := currency.Pairs{testCoinMarginedFuturesDisabledPair, dotPerpetual}
	optionsPairs := currency.Pairs{testOptionsPair, testOptionsDisabledPair}
	everyChannel := func(t *testing.T) *Exchange {
		t.Helper()
		return setup(t, subscription.List{
			withPairs(usdtMarginedTicker, usdtMarginedPairs...), withPairs(usdtMarginedCandles, usdtMarginedPairs...), withPairs(usdtMarginedMonthlyCandles, usdtMarginedPairs...),
			withPairs(usdtMarginedBook, usdtMarginedPairs...),
			withPairs(coinMarginedTicker, coinMarginedPairs...), withPairs(coinMarginedCandles, coinMarginedPairs...), withPairs(coinMarginedBook, coinMarginedPairs...),
			withPairs(optionsTicker, optionsPairs...), withPairs(optionsBook, optionsPairs...), withPairs(optionsCandles, optionsPairs...),
		})
	}
	const everyChannelOn = explicitPairs + "tickers, candles and order books of two pairs on "
	allAssets := func(template *subscription.Subscription) *subscription.Subscription {
		s := template.Clone()
		s.Asset = asset.All
		return s
	}
	everyAllAssetsChannel := func(templates ...*subscription.Subscription) func(*testing.T) *Exchange {
		return func(t *testing.T) *Exchange {
			t.Helper()
			configured := make(subscription.List, 0, len(templates))
			for _, template := range templates {
				configured = append(configured, allAssets(template))
			}
			return setup(t, configured)
		}
	}
	const everyAllAssetsChannelOn = explicitPairs + "all-assets tickers, candles and order books of two pairs on "
	usdtMarginedAllAssets := everyAllAssetsChannel(withPairs(usdtMarginedTicker, usdtMarginedPairs...), withPairs(usdtMarginedCandles, usdtMarginedPairs...), withPairs(usdtMarginedBook, usdtMarginedPairs...))
	optionsAllAssets := everyAllAssetsChannel(withPairs(optionsTicker, optionsPairs...), withPairs(optionsBook, optionsPairs...), withPairs(optionsCandles, optionsPairs...))
	usdtMarginedDiffBook := &subscription.Subscription{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.OrderbookChannel, Interval: kline.HundredMilliseconds}
	usdtMarginedDeepBook := &subscription.Subscription{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.OrderbookChannel, Levels: 20, Interval: kline.HundredMilliseconds}
	usdtMarginedSlowBook := &subscription.Subscription{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.OrderbookChannel, Levels: 5, Interval: kline.FiveHundredMilliseconds}
	usdtMarginedSpeedlessBook := &subscription.Subscription{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.OrderbookChannel}
	usdtMarginedSlowDiffBook := &subscription.Subscription{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.OrderbookChannel, Interval: kline.FiveHundredMilliseconds}
	spotTrades := &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.AllTradesChannel}
	usdtMarginedDisabled := func(t *testing.T) *Exchange {
		t.Helper()
		rowExchange := setup(t, subscription.List{withPairs(coinMarginedTicker, testCoinMarginedFuturesPair), withPairs(optionsTicker, testOptionsPair)})
		require.NoError(t, rowExchange.CurrencyPairs.SetAssetEnabled(asset.USDTMarginedFutures, false), "SetAssetEnabled must not error")
		return rowExchange
	}
	spotMonthlyCandles := &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Interval: kline.OneMonth}
	spotCandles := &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Interval: kline.OneMin}
	spotDeepBook := &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Levels: 20, Interval: kline.HundredMilliseconds}
	spotDiffBook := &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Interval: kline.HundredMilliseconds}
	spotBook := &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Levels: 5, Interval: kline.HundredMilliseconds}
	spotTicker := &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel}
	spotSecondCandles := &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Interval: kline.ThousandMilliseconds}
	legacyTicker := &subscription.Subscription{Enabled: true, Channel: subscription.TickerChannel}
	legacyBook := &subscription.Subscription{Enabled: true, Channel: subscription.OrderbookChannel, Levels: 10, Interval: kline.FiveHundredMilliseconds}
	coinMarginedTrades := &subscription.Subscription{Enabled: true, Asset: asset.CoinMarginedFutures, Channel: subscription.AllTradesChannel}
	optionsTrades := &subscription.Subscription{Enabled: true, Asset: asset.Options, Channel: subscription.AllTradesChannel}
	coinMarginedPartialBook := &subscription.Subscription{Enabled: true, Asset: asset.CoinMarginedFutures, Channel: subscription.OrderbookChannel, Levels: 5, Interval: kline.HundredMilliseconds}
	optionsPartialBook := &subscription.Subscription{Enabled: true, Asset: asset.Options, Channel: subscription.OrderbookChannel, Levels: 5, Interval: kline.HundredMilliseconds}
	// All-assets subscriptions without pairs of each channel, with two enabled pairs for each asset and spot's enabling none
	// a derivatives asset enables, so a connection streaming only some of its enabled pairs or another asset's shows
	allAssetsEnabled := map[asset.Item]currency.Pairs{
		asset.Spot:                {currency.NewPair(currency.BNB, currency.USDT), currency.NewPair(currency.XRP, currency.USDT)},
		asset.USDTMarginedFutures: usdtMarginedPairs,
		asset.CoinMarginedFutures: {testCoinMarginedFuturesPair, testCoinMarginedFuturesDisabledPair},
		asset.Options:             optionsPairs,
	}
	// A pair each asset has available but not enabled, which no subscription without pairs streams
	allAssetsAvailableOnly := map[asset.Item]currency.Pair{
		asset.Spot:                currency.NewPair(currency.LTC, currency.USDT),
		asset.USDTMarginedFutures: xrpUSDT,
		asset.CoinMarginedFutures: dotPerpetual,
		asset.Options:             ethPut,
	}
	allAssetsWithoutPairs := func(t *testing.T) *Exchange {
		t.Helper()
		rowExchange := setup(t, subscription.List{
			{Enabled: true, Asset: asset.All, Channel: subscription.TickerChannel},
			{Enabled: true, Asset: asset.All, Channel: subscription.AllTradesChannel},
			{Enabled: true, Asset: asset.All, Channel: subscription.CandlesChannel, Interval: kline.OneMin},
			{Enabled: true, Asset: asset.All, Channel: subscription.OrderbookChannel, Levels: 5, Interval: kline.HundredMilliseconds},
		})
		for a, pairs := range allAssetsEnabled {
			require.NoErrorf(t, rowExchange.CurrencyPairs.StorePairs(a, append(slices.Clone(pairs), allAssetsAvailableOnly[a]), false), "StorePairs must set the %s available pairs", a)
			require.NoErrorf(t, rowExchange.CurrencyPairs.StorePairs(a, pairs, true), "StorePairs must set the %s enabled pairs", a)
		}
		return rowExchange
	}
	// Subscriptions without an asset of each channel listing a pair, beside each derivatives asset's own trades of another
	// so that none of them streams its defaults
	withoutAnAsset := func(t *testing.T) *Exchange {
		t.Helper()
		return setup(t, subscription.List{
			withPairs(legacyTicker, testUSDTMarginedFuturesDisabledPair),
			withPairs(&subscription.Subscription{Enabled: true, Channel: subscription.AllTradesChannel}, testUSDTMarginedFuturesDisabledPair),
			withPairs(&subscription.Subscription{Enabled: true, Channel: subscription.CandlesChannel, Interval: kline.OneMin}, testUSDTMarginedFuturesDisabledPair),
			withPairs(legacyBook, testUSDTMarginedFuturesDisabledPair),
			withPairs(usdtMarginedTrades, testUSDTMarginedFuturesPair), withPairs(coinMarginedTrades, testCoinMarginedFuturesPair), withPairs(optionsTrades, testOptionsPair),
		})
	}
	const withoutAnAssetOff = explicitPairs + "subscriptions without an asset of each channel stay off "
	const allAssetsWithoutPairsOn = "all-assets subscriptions without pairs of each channel on "
	// Every setting each derivatives asset's streams take, each order book on a contract of its own so that none of them
	// conflict, configured together to show which connection takes which
	type everySetting struct {
		configured subscription.List
		streams    map[string]subscription.List
	}
	futuresCandleIntervals := map[kline.Interval]string{
		kline.OneMin: "1m", kline.ThreeMin: "3m", kline.FiveMin: "5m", kline.FifteenMin: "15m", kline.ThirtyMin: "30m", kline.OneHour: "1h",
		kline.TwoHour: "2h", kline.FourHour: "4h", kline.SixHour: "6h", kline.EightHour: "8h", kline.TwelveHour: "12h", kline.OneDay: "1d",
		kline.ThreeDay: "3d", kline.OneWeek: "1w", kline.OneMonth: "1M",
	}
	optionsCandleIntervals := map[kline.Interval]string{
		kline.OneMin: "1m", kline.ThreeMin: "3m", kline.FiveMin: "5m", kline.FifteenMin: "15m", kline.ThirtyMin: "30m", kline.OneHour: "1h",
		kline.TwoHour: "2h", kline.FourHour: "4h", kline.SixHour: "6h", kline.TwelveHour: "12h", kline.OneDay: "1d", kline.ThreeDay: "3d",
		kline.OneWeek: "1w",
	}
	// The connection each kind of stream is expected on, named by channel
	everySettingOf := func(a asset.Item, pair, allAssetsPair currency.Pair, symbol, allAssetsSymbol, ticker, trades string, candles map[kline.Interval]string, book func(int) (currency.Pair, string), route func(string) string) everySetting {
		every := everySetting{streams: make(map[string]subscription.List)}
		add := func(template *subscription.Subscription, configuredAsset asset.Item, p currency.Pair, stream string) {
			configured := withPairs(template, p)
			configured.Asset = configuredAsset
			every.configured = append(every.configured, configured)
			connection := route(template.Channel)
			every.streams[connection] = append(every.streams[connection], expand(template, listedStream{p, stream})...)
		}
		// Each setting as the asset's own subscription and as an all-assets one, each on a pair of its own
		for _, configured := range []struct {
			a      asset.Item
			pair   currency.Pair
			symbol string
		}{{a, pair, symbol}, {asset.All, allAssetsPair, allAssetsSymbol}} {
			add(&subscription.Subscription{Enabled: true, Asset: a, Channel: subscription.TickerChannel}, configured.a, configured.pair, configured.symbol+"@"+ticker)
			add(&subscription.Subscription{Enabled: true, Asset: a, Channel: subscription.AllTradesChannel}, configured.a, configured.pair, configured.symbol+"@"+trades)
			for interval, name := range candles {
				add(&subscription.Subscription{Enabled: true, Asset: a, Channel: subscription.CandlesChannel, Interval: interval}, configured.a, configured.pair, configured.symbol+"@kline_"+name)
			}
		}
		for i, setting := range derivativesBookSettings(a) {
			template := &subscription.Subscription{Enabled: true, Asset: a, Channel: subscription.OrderbookChannel, Levels: setting.levels, Interval: setting.interval}
			for j, configuredAsset := range []asset.Item{a, asset.All} {
				p, bookSymbol := book(2*i + j)
				add(template, configuredAsset, p, bookSymbol+"@"+derivativesBookStreams[setting])
			}
		}
		return every
	}
	splitBooks := func(channel string) string {
		if channel == subscription.OrderbookChannel {
			return "public"
		}
		return "market"
	}
	everyUSDTMarginedSetting := everySettingOf(asset.USDTMarginedFutures, testUSDTMarginedFuturesPair, testUSDTMarginedFuturesDisabledPair, "btcusdt", "ethusdt", "ticker", "aggTrade", futuresCandleIntervals,
		func(i int) (currency.Pair, string) {
			return currency.NewPairWithDelimiter("BOOK"+strconv.Itoa(i), "USDT", currency.UnderscoreDelimiter), "book" + strconv.Itoa(i) + "usdt"
		}, splitBooks)
	everyCoinMarginedSetting := everySettingOf(asset.CoinMarginedFutures, testCoinMarginedFuturesPair, testCoinMarginedFuturesDisabledPair, "btcusd_perp", "ethusd_perp", "ticker", "aggTrade", futuresCandleIntervals,
		func(i int) (currency.Pair, string) {
			return currency.NewPairWithDelimiter("BOOK"+strconv.Itoa(i)+"USD", "PERP", currency.UnderscoreDelimiter), "book" + strconv.Itoa(i) + "usd_perp"
		}, func(string) string { return "coin-m" })
	everyOptionsSetting := everySettingOf(asset.Options, testOptionsPair, testOptionsDisabledPair, "btc-261030-85000-c", "eth-261009-2700-c", "optionTicker", "optionTrade", optionsCandleIntervals,
		func(i int) (currency.Pair, string) {
			strike := strconv.Itoa(2700 + 10*i)
			return currency.NewPairWithDelimiter("ETH", "261225-"+strike+"-C", currency.DashDelimiter), "eth-261225-" + strike + "-c"
		}, func(channel string) string {
			if channel == subscription.CandlesChannel {
				return "market"
			}
			return "public"
		})
	withEverySetting := func(every everySetting) func(*testing.T) *Exchange {
		return func(t *testing.T) *Exchange {
			t.Helper()
			return setup(t, every.configured.Clone())
		}
	}
	// Spot keeps BTCUSDT as its only enabled pair, so any other pair a row streams comes from a subscription's list
	spotListing := func(subs ...*subscription.Subscription) func(*testing.T) *Exchange {
		return func(t *testing.T) *Exchange {
			t.Helper()
			rowExchange := setup(t, subs)
			require.NoError(t, rowExchange.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSDT()}, false), "StorePairs must set the available pairs")
			require.NoError(t, rowExchange.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSDT()}, true), "StorePairs must set the enabled pairs")
			return rowExchange
		}
	}
	enabledStrikes := make([]listedStream, 0, 201)
	for i := range 201 {
		strike := strconv.Itoa(2700 + 10*i)
		enabledStrikes = append(enabledStrikes, listedStream{currency.NewPairWithDelimiter("ETH", "261225-"+strike+"-C", currency.DashDelimiter), "eth-261225-" + strike + "-c@optionTicker"})
	}
	withEnabledStrikes := func(template *subscription.Subscription) func(*testing.T) *Exchange {
		return func(t *testing.T) *Exchange {
			t.Helper()
			contracts := make(currency.Pairs, 0, len(enabledStrikes))
			for _, stream := range enabledStrikes {
				contracts = append(contracts, stream.pair)
			}
			rowExchange := setup(t, subscription.List{template.Clone()})
			require.NoError(t, rowExchange.CurrencyPairs.StorePairs(asset.Options, contracts, false), "StorePairs must set the available pairs")
			require.NoError(t, rowExchange.CurrencyPairs.StorePairs(asset.Options, contracts, true), "StorePairs must set the enabled pairs")
			return rowExchange
		}
	}
	usdtMarginedPerpetualsEnabled := make(currency.Pairs, 0, len(usdtMarginedPerpetuals))
	for _, stream := range usdtMarginedPerpetuals {
		usdtMarginedPerpetualsEnabled = append(usdtMarginedPerpetualsEnabled, stream.pair)
	}
	// An all-assets subscription's listed pairs reach every derivatives asset unfiltered, as with subscription templates
	mixedAssets := func(connection string, a asset.Item, generate func(*Exchange, context.Context) (subscription.List, error), enabled currency.Pair, streams ...listedStream) generationCase {
		return trades("all-assets list of every derivatives asset's pairs on "+connection, a, asset.All, currency.Pairs{enabled}, currency.Pairs{enabled}, generate, streams...)
	}
	for _, tc := range []generationCase{
		{"spot", (*Exchange).generateSubscriptions, subscription.List{}, false, nil},
		{"USDⓈ-M /public", (*Exchange).generateUSDTMarginedFuturesPublicSubscriptions, subscription.List{
			{Enabled: true, Channel: subscription.OrderbookChannel, Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testUSDTMarginedFuturesPair}, Levels: 20, Interval: kline.HundredMilliseconds, QualifiedChannel: "btcusdt@depth20@100ms"},
		}, false, nil},
		{"USDⓈ-M /market", (*Exchange).generateUSDTMarginedFuturesMarketSubscriptions, subscription.List{
			{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testUSDTMarginedFuturesPair}, QualifiedChannel: "btcusdt@ticker"},
			{Enabled: true, Channel: subscription.AllTradesChannel, Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testUSDTMarginedFuturesDisabledPair}, QualifiedChannel: "ethusdt@aggTrade"},
		}, false, nil},
		{"COIN-M", (*Exchange).generateCoinMarginedFuturesSubscriptions, subscription.List{
			{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.CoinMarginedFutures, Pairs: currency.Pairs{testCoinMarginedFuturesPair}, QualifiedChannel: "btcusd_perp@ticker"},
		}, true, nil},
		{"options /public", (*Exchange).generateOptionsPublicSubscriptions, subscription.List{
			{Enabled: true, Channel: subscription.OrderbookChannel, Asset: asset.Options, Pairs: currency.Pairs{testOptionsPair}, Interval: kline.HundredMilliseconds, QualifiedChannel: "btc-261030-85000-c@depth@100ms"},
		}, true, nil},
		{"options /market", (*Exchange).generateOptionsMarketSubscriptions, subscription.List{
			{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.Options, Pairs: currency.Pairs{testOptionsPair}, Interval: kline.FiveMin, QualifiedChannel: "btc-261030-85000-c@kline_5m"},
		}, false, nil},
		trades("USDⓈ-M with one enabled pair listed", asset.USDTMarginedFutures, asset.USDTMarginedFutures,
			currency.Pairs{testUSDTMarginedFuturesPair, testUSDTMarginedFuturesDisabledPair, bnbUSDT},
			currency.Pairs{testUSDTMarginedFuturesPair, bnbUSDT}, (*Exchange).generateUSDTMarginedFuturesMarketSubscriptions,
			listedStream{testUSDTMarginedFuturesDisabledPair, "ethusdt@aggTrade"},
			listedStream{testUSDTMarginedFuturesPair, "btcusdt@aggTrade"}, listedStream{btcUSDC, "btcusdc@aggTrade"}),
		trades("COIN-M with a subset of enabled pairs listed", asset.CoinMarginedFutures, asset.CoinMarginedFutures,
			currency.Pairs{testCoinMarginedFuturesPair, testCoinMarginedFuturesDisabledPair, dotPerpetual},
			currency.Pairs{testCoinMarginedFuturesPair, testCoinMarginedFuturesDisabledPair, dotPerpetual}, (*Exchange).generateCoinMarginedFuturesSubscriptions,
			listedStream{testCoinMarginedFuturesDisabledPair, "ethusd_perp@aggTrade"}, listedStream{testCoinMarginedFuturesPair, "btcusd_perp@aggTrade"}),
		trades("options without an enabled pair listed", asset.Options, asset.Options,
			currency.Pairs{testOptionsPair, testOptionsDisabledPair}, currency.Pairs{testOptionsPair}, (*Exchange).generateOptionsPublicSubscriptions,
			listedStream{testOptionsDisabledPair, "eth-261009-2700-c@optionTrade"}, listedStream{ethPut, "eth-261009-2700-p@optionTrade"}),
		trades("all-assets list with a dated USDⓈ-M contract", asset.USDTMarginedFutures, asset.All,
			currency.Pairs{testUSDTMarginedFuturesPair, bnbUSDT}, currency.Pairs{testUSDTMarginedFuturesPair, bnbUSDT}, (*Exchange).generateUSDTMarginedFuturesMarketSubscriptions,
			listedStream{testUSDTMarginedFuturesPair, "btcusdt@aggTrade"},
			listedStream{currency.NewPairWithDelimiter("BTCUSDT", "261225", currency.UnderscoreDelimiter), "btcusdt_261225@aggTrade"}),
		trades("COIN-M perpetual and quarterly contracts", asset.CoinMarginedFutures, asset.All,
			currency.Pairs{testCoinMarginedFuturesPair, testCoinMarginedFuturesDisabledPair, dotPerpetual}, currency.Pairs{testCoinMarginedFuturesPair, dotPerpetual}, (*Exchange).generateCoinMarginedFuturesSubscriptions,
			listedStream{currency.NewPairWithDelimiter("ETHUSD", "PERP", currency.DashDelimiter), "ethusd_perp@aggTrade"},
			listedStream{testCoinMarginedFuturesPair, "btcusd_perp@aggTrade"}, listedStream{testCoinMarginedFuturesUnlistedPair, "btcusd_261225@aggTrade"}),
		trades("all-assets list of 51 options contracts", asset.Options, asset.All,
			currency.Pairs{firstStrike}, currency.Pairs{firstStrike}, (*Exchange).generateOptionsPublicSubscriptions, strikes...),
		{
			name:     explicitPairs + "pairs listed on two trades subscriptions and a ticker",
			generate: (*Exchange).generateUSDTMarginedFuturesMarketSubscriptions,
			exp: subscription.List{
				{Enabled: true, Channel: subscription.AllTradesChannel, Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testUSDTMarginedFuturesPair}, QualifiedChannel: "btcusdt@aggTrade"},
				{Enabled: true, Channel: subscription.AllTradesChannel, Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testUSDTMarginedFuturesDisabledPair}, QualifiedChannel: "ethusdt@aggTrade"},
				{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testUSDTMarginedFuturesPair}, QualifiedChannel: "btcusdt@ticker"},
			},
			setup: func(t *testing.T) *Exchange {
				t.Helper()
				return setup(t, subscription.List{
					{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.AllTradesChannel, Pairs: currency.Pairs{testUSDTMarginedFuturesPair}},
					{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.AllTradesChannel, Pairs: currency.Pairs{testUSDTMarginedFuturesDisabledPair}},
					{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.TickerChannel, Pairs: currency.Pairs{testUSDTMarginedFuturesPair}},
				})
			},
		},
		{
			name:     explicitPairs + "trades subscriptions listing overlapping pairs, one of them twice",
			generate: (*Exchange).generateUSDTMarginedFuturesMarketSubscriptions,
			exp: expand(usdtMarginedTrades, listedStream{testUSDTMarginedFuturesPair, "btcusdt@aggTrade"}, listedStream{testUSDTMarginedFuturesDisabledPair, "ethusdt@aggTrade"},
				listedStream{xrpUSDT, "xrpusdt@aggTrade"}, listedStream{ethfiUSDT, "ethfiusdt@aggTrade"}, listedStream{bnbUSDTSlash, "bnbusdt@aggTrade"}),
			setup: func(t *testing.T) *Exchange {
				t.Helper()
				return setup(t, subscription.List{
					withPairs(usdtMarginedTrades, testUSDTMarginedFuturesPair, testUSDTMarginedFuturesDisabledPair, testUSDTMarginedFuturesPair, xrpUSDT),
					withPairs(usdtMarginedTrades, testUSDTMarginedFuturesDisabledPair, ethfiUSDT, bnbUSDTSlash),
				})
			},
		},
		{
			name: everyChannelOn + "USDⓈ-M /public", generate: (*Exchange).generateUSDTMarginedFuturesPublicSubscriptions, setup: everyChannel,
			exp: expand(usdtMarginedBook, listedStream{testUSDTMarginedFuturesPair, "btcusdt@depth5@100ms"}, listedStream{testUSDTMarginedFuturesDisabledPair, "ethusdt@depth5@100ms"}),
		},
		{
			name: everyChannelOn + "USDⓈ-M /market", generate: (*Exchange).generateUSDTMarginedFuturesMarketSubscriptions, setup: everyChannel,
			exp: slices.Concat(
				expand(usdtMarginedTicker, listedStream{testUSDTMarginedFuturesPair, "btcusdt@ticker"}, listedStream{testUSDTMarginedFuturesDisabledPair, "ethusdt@ticker"}),
				expand(usdtMarginedCandles, listedStream{testUSDTMarginedFuturesPair, "btcusdt@kline_1m"}, listedStream{testUSDTMarginedFuturesDisabledPair, "ethusdt@kline_1m"}),
				expand(usdtMarginedMonthlyCandles, listedStream{testUSDTMarginedFuturesPair, "btcusdt@kline_1M"}, listedStream{testUSDTMarginedFuturesDisabledPair, "ethusdt@kline_1M"}),
			),
		},
		{
			name: everyChannelOn + "COIN-M", generate: (*Exchange).generateCoinMarginedFuturesSubscriptions, setup: everyChannel,
			exp: slices.Concat(
				expand(coinMarginedTicker, listedStream{testCoinMarginedFuturesDisabledPair, "ethusd_perp@ticker"}, listedStream{dotPerpetual, "dotusd_perp@ticker"}),
				expand(coinMarginedCandles, listedStream{testCoinMarginedFuturesDisabledPair, "ethusd_perp@kline_1m"}, listedStream{dotPerpetual, "dotusd_perp@kline_1m"}),
				expand(coinMarginedBook, listedStream{testCoinMarginedFuturesDisabledPair, "ethusd_perp@depth"}, listedStream{dotPerpetual, "dotusd_perp@depth"}),
			),
		},
		{
			name: everyChannelOn + "options /public", generate: (*Exchange).generateOptionsPublicSubscriptions, setup: everyChannel,
			exp: slices.Concat(
				expand(optionsTicker, listedStream{testOptionsPair, "btc-261030-85000-c@optionTicker"}, listedStream{testOptionsDisabledPair, "eth-261009-2700-c@optionTicker"}),
				expand(optionsBook, listedStream{testOptionsPair, "btc-261030-85000-c@depth10@100ms"}, listedStream{testOptionsDisabledPair, "eth-261009-2700-c@depth10@100ms"}),
			),
		},
		{
			name: everyChannelOn + "options /market", generate: (*Exchange).generateOptionsMarketSubscriptions, setup: everyChannel,
			exp: expand(optionsCandles, listedStream{testOptionsPair, "btc-261030-85000-c@kline_1m"}, listedStream{testOptionsDisabledPair, "eth-261009-2700-c@kline_1m"}),
		},
		trades("all-assets list of USDⓈ-M pairs none of them available, dated contracts written with a dash and a slash", asset.USDTMarginedFutures, asset.All,
			currency.Pairs{testUSDTMarginedFuturesPair}, currency.Pairs{testUSDTMarginedFuturesPair}, (*Exchange).generateUSDTMarginedFuturesMarketSubscriptions,
			listedStream{testUSDTMarginedFuturesDisabledPair, "ethusdt@aggTrade"},
			listedStream{currency.NewPairWithDelimiter("ETHUSDT", "260327", currency.DashDelimiter), "ethusdt_260327@aggTrade"},
			listedStream{currency.NewPairWithDelimiter("BTCUSDT", "260626", currency.ForwardSlashDelimiter), "btcusdt_260626@aggTrade"}),
		trades("all-assets list of COIN-M quarterly contracts", asset.CoinMarginedFutures, asset.All,
			currency.Pairs{testCoinMarginedFuturesPair}, currency.Pairs{testCoinMarginedFuturesPair}, (*Exchange).generateCoinMarginedFuturesSubscriptions,
			listedStream{testCoinMarginedFuturesUnlistedPair, "btcusd_261225@aggTrade"},
			listedStream{currency.NewPairWithDelimiter("ETHUSD", "260327", currency.DashDelimiter), "ethusd_260327@aggTrade"},
			listedStream{currency.NewPairWithDelimiter("XRPUSD", "260626", currency.ForwardSlashDelimiter), "xrpusd_260626@aggTrade"}),
		trades("all-assets list of options puts differing only in expiry", asset.Options, asset.All,
			currency.Pairs{testOptionsPair}, currency.Pairs{testOptionsPair}, (*Exchange).generateOptionsPublicSubscriptions,
			listedStream{currency.NewPairWithDelimiter("ETH", "261225-2700-P", currency.DashDelimiter), "eth-261225-2700-p@optionTrade"},
			listedStream{currency.NewPairWithDelimiter("ETH", "260327-2700-P", currency.DashDelimiter), "eth-260327-2700-p@optionTrade"}),
		{
			name:     explicitPairs + "USDⓈ-M trades listing exactly its enabled pairs beside a ticker of every enabled pair",
			generate: (*Exchange).generateUSDTMarginedFuturesMarketSubscriptions,
			exp: slices.Concat(
				expand(usdtMarginedTrades, listedStream{testUSDTMarginedFuturesPair, "btcusdt@aggTrade"}, listedStream{bnbUSDT, "bnbusdt@aggTrade"}),
				expand(usdtMarginedTicker, listedStream{testUSDTMarginedFuturesPair, "btcusdt@ticker"}, listedStream{bnbUSDT, "bnbusdt@ticker"}),
			),
			setup: func(t *testing.T) *Exchange {
				t.Helper()
				rowExchange := setup(t, subscription.List{withPairs(usdtMarginedTrades, testUSDTMarginedFuturesPair, bnbUSDT), usdtMarginedTicker.Clone()})
				require.NoError(t, rowExchange.CurrencyPairs.StorePairs(asset.USDTMarginedFutures, currency.Pairs{testUSDTMarginedFuturesPair, testUSDTMarginedFuturesDisabledPair, bnbUSDT}, false), "StorePairs must set the available pairs")
				require.NoError(t, rowExchange.CurrencyPairs.StorePairs(asset.USDTMarginedFutures, currency.Pairs{testUSDTMarginedFuturesPair, bnbUSDT}, true), "StorePairs must set the enabled pairs")
				return rowExchange
			},
		},
		mixedAssets("USDⓈ-M /market", asset.USDTMarginedFutures, (*Exchange).generateUSDTMarginedFuturesMarketSubscriptions, testUSDTMarginedFuturesPair,
			listedStream{dotPerpetual, "dotusdperp@aggTrade"}, listedStream{testOptionsPair, "btc261030-85000-c@aggTrade"}, listedStream{testUSDTMarginedFuturesPair, "btcusdt@aggTrade"}),
		mixedAssets("COIN-M", asset.CoinMarginedFutures, (*Exchange).generateCoinMarginedFuturesSubscriptions, dotPerpetual,
			listedStream{testUSDTMarginedFuturesPair, "btc_usdt@aggTrade"}, listedStream{testOptionsPair, "btc_261030-85000-c@aggTrade"}, listedStream{dotPerpetual, "dotusd_perp@aggTrade"}),
		mixedAssets("options /public", asset.Options, (*Exchange).generateOptionsPublicSubscriptions, testOptionsPair,
			listedStream{testUSDTMarginedFuturesPair, "btc-usdt@optionTrade"}, listedStream{dotPerpetual, "dotusd-perp@optionTrade"}, listedStream{testOptionsPair, "btc-261030-85000-c@optionTrade"}),
		trades("USDⓈ-M list of 51 pairs", asset.USDTMarginedFutures, asset.USDTMarginedFutures,
			currency.Pairs{testUSDTMarginedFuturesPair}, currency.Pairs{testUSDTMarginedFuturesPair}, (*Exchange).generateUSDTMarginedFuturesMarketSubscriptions, usdtMarginedPerpetuals...),
		trades("COIN-M list of 51 contracts", asset.CoinMarginedFutures, asset.CoinMarginedFutures,
			currency.Pairs{testCoinMarginedFuturesPair}, currency.Pairs{testCoinMarginedFuturesPair}, (*Exchange).generateCoinMarginedFuturesSubscriptions, coinMarginedPerpetuals...),
		trades("all-assets list of 202 options contracts, 201 of them on one underlying", asset.Options, asset.All,
			currency.Pairs{firstStrike}, currency.Pairs{firstStrike}, (*Exchange).generateOptionsPublicSubscriptions, moreStrikes...),
		listing("all-assets candles listing options contracts", asset.Options, &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: subscription.CandlesChannel, Interval: kline.OneMin},
			currency.Pairs{testOptionsPair}, currency.Pairs{testOptionsPair}, (*Exchange).generateOptionsMarketSubscriptions,
			listedStream{testOptionsPair, "btc-261030-85000-c@kline_1m"}, listedStream{testOptionsDisabledPair, "eth-261009-2700-c@kline_1m"}),
		listing("all-assets order books listing USDⓈ-M pairs", asset.USDTMarginedFutures, &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: subscription.OrderbookChannel, Interval: kline.HundredMilliseconds},
			currency.Pairs{testUSDTMarginedFuturesPair}, currency.Pairs{testUSDTMarginedFuturesPair}, (*Exchange).generateUSDTMarginedFuturesPublicSubscriptions,
			listedStream{testUSDTMarginedFuturesPair, "btcusdt@depth@100ms"}, listedStream{testUSDTMarginedFuturesDisabledPair, "ethusdt@depth@100ms"}),
		{
			name: everyAllAssetsChannelOn + "USDⓈ-M /public", generate: (*Exchange).generateUSDTMarginedFuturesPublicSubscriptions, setup: usdtMarginedAllAssets,
			exp: expand(usdtMarginedBook, listedStream{testUSDTMarginedFuturesPair, "btcusdt@depth5@100ms"}, listedStream{testUSDTMarginedFuturesDisabledPair, "ethusdt@depth5@100ms"}),
		},
		{
			name: everyAllAssetsChannelOn + "USDⓈ-M /market", generate: (*Exchange).generateUSDTMarginedFuturesMarketSubscriptions, setup: usdtMarginedAllAssets,
			exp: slices.Concat(
				expand(usdtMarginedTicker, listedStream{testUSDTMarginedFuturesPair, "btcusdt@ticker"}, listedStream{testUSDTMarginedFuturesDisabledPair, "ethusdt@ticker"}),
				expand(usdtMarginedCandles, listedStream{testUSDTMarginedFuturesPair, "btcusdt@kline_1m"}, listedStream{testUSDTMarginedFuturesDisabledPair, "ethusdt@kline_1m"}),
			),
		},
		{
			name: everyAllAssetsChannelOn + "COIN-M", generate: (*Exchange).generateCoinMarginedFuturesSubscriptions,
			setup: everyAllAssetsChannel(withPairs(coinMarginedTicker, coinMarginedPairs...), withPairs(coinMarginedCandles, coinMarginedPairs...), withPairs(coinMarginedBook, coinMarginedPairs...)),
			exp: slices.Concat(
				expand(coinMarginedTicker, listedStream{testCoinMarginedFuturesDisabledPair, "ethusd_perp@ticker"}, listedStream{dotPerpetual, "dotusd_perp@ticker"}),
				expand(coinMarginedCandles, listedStream{testCoinMarginedFuturesDisabledPair, "ethusd_perp@kline_1m"}, listedStream{dotPerpetual, "dotusd_perp@kline_1m"}),
				expand(coinMarginedBook, listedStream{testCoinMarginedFuturesDisabledPair, "ethusd_perp@depth"}, listedStream{dotPerpetual, "dotusd_perp@depth"}),
			),
		},
		{
			name: everyAllAssetsChannelOn + "options /public", generate: (*Exchange).generateOptionsPublicSubscriptions, setup: optionsAllAssets,
			exp: slices.Concat(
				expand(optionsTicker, listedStream{testOptionsPair, "btc-261030-85000-c@optionTicker"}, listedStream{testOptionsDisabledPair, "eth-261009-2700-c@optionTicker"}),
				expand(optionsBook, listedStream{testOptionsPair, "btc-261030-85000-c@depth10@100ms"}, listedStream{testOptionsDisabledPair, "eth-261009-2700-c@depth10@100ms"}),
			),
		},
		{
			name: everyAllAssetsChannelOn + "options /market", generate: (*Exchange).generateOptionsMarketSubscriptions, setup: optionsAllAssets,
			exp: expand(optionsCandles, listedStream{testOptionsPair, "btc-261030-85000-c@kline_1m"}, listedStream{testOptionsDisabledPair, "eth-261009-2700-c@kline_1m"}),
		},
		{
			name:     explicitPairs + "all-assets trades beside the asset's own trades listing other pairs",
			generate: (*Exchange).generateUSDTMarginedFuturesMarketSubscriptions,
			exp: expand(usdtMarginedTrades, listedStream{testUSDTMarginedFuturesPair, "btcusdt@aggTrade"}, listedStream{testUSDTMarginedFuturesDisabledPair, "ethusdt@aggTrade"},
				listedStream{bnbUSDT, "bnbusdt@aggTrade"}),
			setup: func(t *testing.T) *Exchange {
				t.Helper()
				return setup(t, subscription.List{allAssets(withPairs(usdtMarginedTrades, usdtMarginedPairs...)), withPairs(usdtMarginedTrades, testUSDTMarginedFuturesPair, bnbUSDT)})
			},
		},
		{
			name:     explicitPairs + "trades of every enabled pair beside trades listing other pairs",
			generate: (*Exchange).generateUSDTMarginedFuturesMarketSubscriptions,
			exp: expand(usdtMarginedTrades, listedStream{testUSDTMarginedFuturesPair, "btcusdt@aggTrade"}, listedStream{testUSDTMarginedFuturesDisabledPair, "ethusdt@aggTrade"},
				listedStream{bnbUSDT, "bnbusdt@aggTrade"}),
			setup: func(t *testing.T) *Exchange {
				t.Helper()
				return setup(t, subscription.List{usdtMarginedTrades.Clone(), withPairs(usdtMarginedTrades, testUSDTMarginedFuturesDisabledPair, bnbUSDT)})
			},
		},
		listing("COIN-M partial order books of two contracts", asset.CoinMarginedFutures,
			&subscription.Subscription{Enabled: true, Asset: asset.CoinMarginedFutures, Channel: subscription.OrderbookChannel, Levels: 5, Interval: kline.HundredMilliseconds},
			coinMarginedPairs, coinMarginedPairs, (*Exchange).generateCoinMarginedFuturesSubscriptions,
			listedStream{testCoinMarginedFuturesDisabledPair, "ethusd_perp@depth5@100ms"}, listedStream{dotPerpetual, "dotusd_perp@depth5@100ms"}),
		listing("COIN-M partial order book without a speed", asset.CoinMarginedFutures,
			&subscription.Subscription{Enabled: true, Asset: asset.CoinMarginedFutures, Channel: subscription.OrderbookChannel, Levels: 5},
			currency.Pairs{testCoinMarginedFuturesPair}, currency.Pairs{testCoinMarginedFuturesPair}, (*Exchange).generateCoinMarginedFuturesSubscriptions,
			listedStream{testCoinMarginedFuturesPair, "btcusd_perp@depth5"}),
		listing("COIN-M partial order book of a contract other than the enabled one", asset.CoinMarginedFutures,
			&subscription.Subscription{Enabled: true, Asset: asset.CoinMarginedFutures, Channel: subscription.OrderbookChannel, Levels: 5, Interval: kline.HundredMilliseconds},
			currency.Pairs{testCoinMarginedFuturesPair, dotPerpetual}, currency.Pairs{testCoinMarginedFuturesPair}, (*Exchange).generateCoinMarginedFuturesSubscriptions,
			listedStream{dotPerpetual, "dotusd_perp@depth5@100ms"}),
		listing("USDⓈ-M order books of two pairs of one base currency", asset.USDTMarginedFutures, usdtMarginedDiffBook,
			currency.Pairs{testUSDTMarginedFuturesPair, btcUSDC}, currency.Pairs{testUSDTMarginedFuturesPair}, (*Exchange).generateUSDTMarginedFuturesPublicSubscriptions,
			listedStream{testUSDTMarginedFuturesPair, "btcusdt@depth@100ms"}, listedStream{btcUSDC, "btcusdc@depth@100ms"}),
		listing("COIN-M order books of a perpetual and a quarterly contract of one underlying", asset.CoinMarginedFutures, coinMarginedBook,
			currency.Pairs{testCoinMarginedFuturesPair, currency.NewPairWithDelimiter("BTCUSD", "261225", currency.UnderscoreDelimiter)}, currency.Pairs{testCoinMarginedFuturesPair},
			(*Exchange).generateCoinMarginedFuturesSubscriptions,
			listedStream{testCoinMarginedFuturesPair, "btcusd_perp@depth"}, listedStream{currency.NewPairWithDelimiter("BTCUSD", "261225", currency.UnderscoreDelimiter), "btcusd_261225@depth"}),
		listing("options order books of a call and a put of one strike", asset.Options, optionsBook,
			currency.Pairs{testOptionsPair, currency.NewPairWithDelimiter("BTC", "261030-85000-P", currency.DashDelimiter)}, currency.Pairs{testOptionsPair},
			(*Exchange).generateOptionsPublicSubscriptions,
			listedStream{testOptionsPair, "btc-261030-85000-c@depth10@100ms"}, listedStream{currency.NewPairWithDelimiter("BTC", "261030-85000-P", currency.DashDelimiter), "btc-261030-85000-p@depth10@100ms"}),
		{
			name:     explicitPairs + "partial order book of a pair after a diff one of it at a speed with no stream",
			generate: (*Exchange).generateUSDTMarginedFuturesPublicSubscriptions,
			exp:      expand(usdtMarginedBook, listedStream{testUSDTMarginedFuturesPair, "btcusdt@depth5@100ms"}),
			partial:  true,
			setup: func(t *testing.T) *Exchange {
				t.Helper()
				return setup(t, subscription.List{
					{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.OrderbookChannel, Pairs: currency.Pairs{testUSDTMarginedFuturesPair}, Interval: kline.OneMin},
					withPairs(usdtMarginedBook, testUSDTMarginedFuturesPair),
				})
			},
		},
		{
			name:     "an order book at a speed with no stream before one at a speed with a stream",
			generate: (*Exchange).generateUSDTMarginedFuturesPublicSubscriptions,
			exp:      expand(usdtMarginedDiffBook, listedStream{testUSDTMarginedFuturesDisabledPair, "ethusdt@depth@100ms"}),
			partial:  true,
			setup: func(t *testing.T) *Exchange {
				t.Helper()
				return setup(t, subscription.List{
					{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.OrderbookChannel, Pairs: currency.Pairs{testUSDTMarginedFuturesPair}, Interval: kline.OneMin},
					withPairs(usdtMarginedDiffBook, testUSDTMarginedFuturesDisabledPair),
				})
			},
		},
		{
			name:     explicitPairs + "two partial order books of a pair, the deeper first",
			generate: (*Exchange).generateUSDTMarginedFuturesPublicSubscriptions,
			exp:      expand(usdtMarginedDeepBook, listedStream{testUSDTMarginedFuturesPair, "btcusdt@depth20@100ms"}, listedStream{testUSDTMarginedFuturesDisabledPair, "ethusdt@depth20@100ms"}),
			partial:  true,
			setup: func(t *testing.T) *Exchange {
				t.Helper()
				return setup(t, subscription.List{withPairs(usdtMarginedDeepBook, usdtMarginedPairs...), withPairs(usdtMarginedBook, testUSDTMarginedFuturesPair)})
			},
		},
		{
			name:     explicitPairs + "two partial order books of a pair, the shallower first",
			generate: (*Exchange).generateUSDTMarginedFuturesPublicSubscriptions,
			exp:      expand(usdtMarginedBook, listedStream{testUSDTMarginedFuturesPair, "btcusdt@depth5@100ms"}),
			partial:  true,
			setup: func(t *testing.T) *Exchange {
				t.Helper()
				return setup(t, subscription.List{withPairs(usdtMarginedBook, testUSDTMarginedFuturesPair), withPairs(usdtMarginedDeepBook, testUSDTMarginedFuturesPair)})
			},
		},
		{
			name:     explicitPairs + "two partial order books of a pair at one depth, the slower first",
			generate: (*Exchange).generateUSDTMarginedFuturesPublicSubscriptions,
			exp:      expand(usdtMarginedSlowBook, listedStream{testUSDTMarginedFuturesPair, "btcusdt@depth5@500ms"}),
			partial:  true,
			setup: func(t *testing.T) *Exchange {
				t.Helper()
				return setup(t, subscription.List{withPairs(usdtMarginedSlowBook, testUSDTMarginedFuturesPair), withPairs(usdtMarginedBook, testUSDTMarginedFuturesPair)})
			},
		},
		{
			name:     explicitPairs + "diff order book of a pair before a partial one",
			generate: (*Exchange).generateUSDTMarginedFuturesPublicSubscriptions,
			exp:      expand(usdtMarginedDiffBook, listedStream{testUSDTMarginedFuturesPair, "btcusdt@depth@100ms"}),
			partial:  true,
			setup: func(t *testing.T) *Exchange {
				t.Helper()
				return setup(t, subscription.List{withPairs(usdtMarginedDiffBook, testUSDTMarginedFuturesPair), withPairs(usdtMarginedDeepBook, testUSDTMarginedFuturesPair)})
			},
		},
		{
			name:     explicitPairs + "COIN-M ticker with USDⓈ-M disabled",
			generate: (*Exchange).generateCoinMarginedFuturesSubscriptions,
			exp:      expand(coinMarginedTicker, listedStream{testCoinMarginedFuturesPair, "btcusd_perp@ticker"}),
			setup:    usdtMarginedDisabled,
		},
		{
			name:     explicitPairs + "options ticker with USDⓈ-M disabled",
			generate: (*Exchange).generateOptionsPublicSubscriptions,
			exp:      expand(optionsTicker, listedStream{testOptionsPair, "btc-261030-85000-c@optionTicker"}),
			setup:    usdtMarginedDisabled,
		},
		{
			name:     explicitPairs + "USDⓈ-M order book without a speed",
			generate: (*Exchange).generateUSDTMarginedFuturesPublicSubscriptions,
			exp:      expand(usdtMarginedSpeedlessBook, listedStream{testUSDTMarginedFuturesPair, "btcusdt@depth"}),
			setup: func(t *testing.T) *Exchange {
				t.Helper()
				return setup(t, subscription.List{withPairs(usdtMarginedSpeedlessBook, testUSDTMarginedFuturesPair)})
			},
		},
		{
			name:     explicitPairs + "all-assets partial order book of a pair before the asset's own",
			generate: (*Exchange).generateUSDTMarginedFuturesPublicSubscriptions,
			exp:      expand(usdtMarginedDeepBook, listedStream{testUSDTMarginedFuturesPair, "btcusdt@depth20@100ms"}),
			partial:  true,
			setup: func(t *testing.T) *Exchange {
				t.Helper()
				return setup(t, subscription.List{allAssets(withPairs(usdtMarginedDeepBook, testUSDTMarginedFuturesPair)), withPairs(usdtMarginedBook, testUSDTMarginedFuturesPair)})
			},
		},
		{
			name:     explicitPairs + "the asset's own partial order book of a pair before an all-assets one",
			generate: (*Exchange).generateUSDTMarginedFuturesPublicSubscriptions,
			exp:      expand(usdtMarginedBook, listedStream{testUSDTMarginedFuturesPair, "btcusdt@depth5@100ms"}),
			partial:  true,
			setup: func(t *testing.T) *Exchange {
				t.Helper()
				return setup(t, subscription.List{withPairs(usdtMarginedBook, testUSDTMarginedFuturesPair), allAssets(withPairs(usdtMarginedDeepBook, testUSDTMarginedFuturesPair))})
			},
		},
		{
			name:     explicitPairs + "diff order book of the enabled pairs before a listed one of the same pair",
			generate: (*Exchange).generateUSDTMarginedFuturesPublicSubscriptions,
			exp:      expand(usdtMarginedSlowDiffBook, listedStream{testUSDTMarginedFuturesPair, "btcusdt@depth@500ms"}),
			partial:  true,
			setup: func(t *testing.T) *Exchange {
				t.Helper()
				return setup(t, subscription.List{usdtMarginedSlowDiffBook.Clone(), withPairs(usdtMarginedDiffBook, testUSDTMarginedFuturesPair)})
			},
		},
		{
			name:     explicitPairs + "listed diff order book of a pair before one of the enabled pairs",
			generate: (*Exchange).generateUSDTMarginedFuturesPublicSubscriptions,
			exp:      expand(usdtMarginedDiffBook, listedStream{testUSDTMarginedFuturesPair, "btcusdt@depth@100ms"}),
			partial:  true,
			setup: func(t *testing.T) *Exchange {
				t.Helper()
				return setup(t, subscription.List{withPairs(usdtMarginedDiffBook, testUSDTMarginedFuturesPair), usdtMarginedSlowDiffBook.Clone()})
			},
		},
		{
			name:     explicitPairs + "every setting of each USDⓈ-M channel, /market taking all but the order books",
			generate: (*Exchange).generateUSDTMarginedFuturesMarketSubscriptions, exp: everyUSDTMarginedSetting.streams["market"], setup: withEverySetting(everyUSDTMarginedSetting),
		},
		{
			name:     explicitPairs + "every setting of each USDⓈ-M channel, /public taking only the order books",
			generate: (*Exchange).generateUSDTMarginedFuturesPublicSubscriptions, exp: everyUSDTMarginedSetting.streams["public"], setup: withEverySetting(everyUSDTMarginedSetting),
		},
		{
			name:     explicitPairs + "every setting of each COIN-M channel",
			generate: (*Exchange).generateCoinMarginedFuturesSubscriptions, exp: everyCoinMarginedSetting.streams["coin-m"], setup: withEverySetting(everyCoinMarginedSetting),
		},
		{
			name:     explicitPairs + "every setting of each options channel, /public taking all but the candles",
			generate: (*Exchange).generateOptionsPublicSubscriptions, exp: everyOptionsSetting.streams["public"], setup: withEverySetting(everyOptionsSetting),
		},
		{
			name:     explicitPairs + "every setting of each options channel, /market taking only the candles",
			generate: (*Exchange).generateOptionsMarketSubscriptions, exp: everyOptionsSetting.streams["market"], setup: withEverySetting(everyOptionsSetting),
		},
		{
			name:     withoutAnAssetOff + "USDⓈ-M /market",
			generate: (*Exchange).generateUSDTMarginedFuturesMarketSubscriptions,
			exp:      expand(usdtMarginedTrades, listedStream{testUSDTMarginedFuturesPair, "btcusdt@aggTrade"}),
			setup:    withoutAnAsset,
		},
		{name: withoutAnAssetOff + "USDⓈ-M /public", generate: (*Exchange).generateUSDTMarginedFuturesPublicSubscriptions, exp: subscription.List{}, setup: withoutAnAsset},
		{
			name:     withoutAnAssetOff + "COIN-M",
			generate: (*Exchange).generateCoinMarginedFuturesSubscriptions,
			exp:      expand(coinMarginedTrades, listedStream{testCoinMarginedFuturesPair, "btcusd_perp@aggTrade"}),
			setup:    withoutAnAsset,
		},
		{
			name:     withoutAnAssetOff + "options /public",
			generate: (*Exchange).generateOptionsPublicSubscriptions,
			exp:      expand(optionsTrades, listedStream{testOptionsPair, "btc-261030-85000-c@optionTrade"}),
			setup:    withoutAnAsset,
		},
		{name: withoutAnAssetOff + "options /market", generate: (*Exchange).generateOptionsMarketSubscriptions, exp: subscription.List{}, setup: withoutAnAsset},
		{
			name:     explicitPairs + "a pair's partial order book given twice around a deeper one",
			generate: (*Exchange).generateUSDTMarginedFuturesPublicSubscriptions,
			exp:      expand(usdtMarginedBook, listedStream{testUSDTMarginedFuturesPair, "btcusdt@depth5@100ms"}),
			partial:  true,
			setup: func(t *testing.T) *Exchange {
				t.Helper()
				return setup(t, subscription.List{
					allAssets(withPairs(usdtMarginedBook, testUSDTMarginedFuturesPair)), withPairs(usdtMarginedDeepBook, testUSDTMarginedFuturesPair),
					withPairs(usdtMarginedBook, testUSDTMarginedFuturesPair),
				})
			},
		},
		{
			name:     "USDⓈ-M ticker of every enabled pair, a USDC one included",
			generate: (*Exchange).generateUSDTMarginedFuturesMarketSubscriptions,
			exp:      expand(usdtMarginedTicker, listedStream{testUSDTMarginedFuturesPair, "btcusdt@ticker"}, listedStream{btcUSDC, "btcusdc@ticker"}),
			setup: func(t *testing.T) *Exchange {
				t.Helper()
				rowExchange := setup(t, subscription.List{usdtMarginedTicker.Clone()})
				require.NoError(t, rowExchange.CurrencyPairs.StorePairs(asset.USDTMarginedFutures, currency.Pairs{testUSDTMarginedFuturesPair, btcUSDC}, false), "StorePairs must set the available pairs")
				require.NoError(t, rowExchange.CurrencyPairs.StorePairs(asset.USDTMarginedFutures, currency.Pairs{testUSDTMarginedFuturesPair, btcUSDC}, true), "StorePairs must set the enabled pairs")
				return rowExchange
			},
		},
		{
			name:     explicitPairs + "USDⓈ-M ticker with spot disabled",
			generate: (*Exchange).generateUSDTMarginedFuturesMarketSubscriptions,
			exp:      expand(usdtMarginedTicker, listedStream{testUSDTMarginedFuturesPair, "btcusdt@ticker"}),
			setup: func(t *testing.T) *Exchange {
				t.Helper()
				rowExchange := setup(t, subscription.List{withPairs(usdtMarginedTicker, testUSDTMarginedFuturesPair)})
				require.NoError(t, rowExchange.CurrencyPairs.SetAssetEnabled(asset.Spot, false), "SetAssetEnabled must not error")
				return rowExchange
			},
		},
		{
			name:     explicitPairs + "spot candles at one month and one minute",
			generate: (*Exchange).generateSubscriptions,
			exp: slices.Concat(
				expand(spotMonthlyCandles, listedStream{currency.NewBTCUSDT(), "btcusdt@kline_1M"}),
				expand(spotCandles, listedStream{currency.NewBTCUSDT(), "btcusdt@kline_1m"}),
			),
			setup: spotListing(withPairs(spotMonthlyCandles, currency.NewBTCUSDT()), withPairs(spotCandles, currency.NewBTCUSDT())),
		},
		{
			name:     explicitPairs + "spot partial order book of two pairs beside a diff book of one",
			generate: (*Exchange).generateSubscriptions,
			exp: slices.Concat(
				expand(spotDiffBook, listedStream{currency.NewBTCUSDT(), "btcusdt@depth@100ms"}),
				expand(spotDeepBook, listedStream{currency.NewPair(currency.ETH, currency.USDT), "ethusdt@depth20@100ms"}),
			),
			partial: true,
			setup:   spotListing(withPairs(spotDeepBook, currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)), withPairs(spotDiffBook, currency.NewBTCUSDT())),
		},
		{
			name:     explicitPairs + "spot trades listing pairs other than its enabled one",
			generate: (*Exchange).generateSubscriptions,
			exp:      expand(spotTrades, listedStream{currency.NewPair(currency.ETH, currency.USDT), "ethusdt@trade"}, listedStream{currency.NewPair(currency.BNB, currency.USDT), "bnbusdt@trade"}),
			setup:    spotListing(withPairs(spotTrades, currency.NewPair(currency.ETH, currency.USDT), currency.NewPair(currency.BNB, currency.USDT))),
		},
		{
			name:     explicitPairs + "all-assets trades beside spot's own trades listing other pairs",
			generate: (*Exchange).generateSubscriptions,
			exp: expand(spotTrades, listedStream{currency.NewBTCUSDT(), "btcusdt@trade"}, listedStream{currency.NewPair(currency.ETH, currency.USDT), "ethusdt@trade"},
				listedStream{currency.NewPair(currency.BNB, currency.USDT), "bnbusdt@trade"}),
			setup: spotListing(allAssets(withPairs(spotTrades, currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT))),
				withPairs(spotTrades, currency.NewBTCUSDT(), currency.NewPair(currency.BNB, currency.USDT))),
		},
		{
			name:     explicitPairs + "all-assets partial order book of a pair before spot's own",
			generate: (*Exchange).generateSubscriptions,
			exp:      expand(spotDeepBook, listedStream{currency.NewBTCUSDT(), "btcusdt@depth20@100ms"}),
			partial:  true,
			setup:    spotListing(allAssets(withPairs(spotDeepBook, currency.NewBTCUSDT())), withPairs(spotBook, currency.NewBTCUSDT())),
		},
		{
			name:     explicitPairs + "spot ticker listing a pair other than its enabled one",
			generate: (*Exchange).generateSubscriptions,
			exp:      expand(spotTicker, listedStream{currency.NewPair(currency.ETH, currency.USDT), "ethusdt@ticker"}),
			setup:    spotListing(withPairs(spotTicker, currency.NewPair(currency.ETH, currency.USDT))),
		},
		{
			name:     explicitPairs + "spot candles listing a pair other than its enabled one",
			generate: (*Exchange).generateSubscriptions,
			exp:      expand(spotCandles, listedStream{currency.NewPair(currency.ETH, currency.USDT), "ethusdt@kline_1m"}),
			setup:    spotListing(withPairs(spotCandles, currency.NewPair(currency.ETH, currency.USDT))),
		},
		{
			name:     explicitPairs + "spot order book listing a pair other than its enabled one",
			generate: (*Exchange).generateSubscriptions,
			exp:      expand(spotDeepBook, listedStream{currency.NewPair(currency.ETH, currency.USDT), "ethusdt@depth20@100ms"}),
			setup:    spotListing(withPairs(spotDeepBook, currency.NewPair(currency.ETH, currency.USDT))),
		},
		{
			name:     explicitPairs + "subscriptions without an asset of each channel listing a pair other than spot's enabled one",
			generate: (*Exchange).generateSubscriptions,
			exp: slices.Concat(
				expand(spotTicker, listedStream{currency.NewPair(currency.ETH, currency.USDT), "ethusdt@ticker"}),
				expand(spotTrades, listedStream{currency.NewPair(currency.ETH, currency.USDT), "ethusdt@trade"}),
				expand(spotCandles, listedStream{currency.NewPair(currency.ETH, currency.USDT), "ethusdt@kline_1m"}),
				expand(spotDeepBook, listedStream{currency.NewPair(currency.ETH, currency.USDT), "ethusdt@depth20@100ms"}),
			),
			setup: spotListing(
				withPairs(legacyTicker, currency.NewPair(currency.ETH, currency.USDT)),
				withPairs(&subscription.Subscription{Enabled: true, Channel: subscription.AllTradesChannel}, currency.NewPair(currency.ETH, currency.USDT)),
				withPairs(&subscription.Subscription{Enabled: true, Channel: subscription.CandlesChannel, Interval: kline.OneMin}, currency.NewPair(currency.ETH, currency.USDT)),
				withPairs(&subscription.Subscription{Enabled: true, Channel: subscription.OrderbookChannel, Levels: 20, Interval: kline.HundredMilliseconds}, currency.NewPair(currency.ETH, currency.USDT)),
			),
		},
		{
			name:     explicitPairs + "a lone ticker without an asset listing a pair other than spot's enabled one",
			generate: (*Exchange).generateSubscriptions,
			exp:      expand(spotTicker, listedStream{currency.NewPair(currency.ETH, currency.USDT), "ethusdt@ticker"}),
			setup:    spotListing(withPairs(legacyTicker, currency.NewPair(currency.ETH, currency.USDT))),
		},
		{
			name:     explicitPairs + "an order book without an asset before spot's own of the same pair",
			generate: (*Exchange).generateSubscriptions,
			exp:      expand(spotDeepBook, listedStream{currency.NewBTCUSDT(), "btcusdt@depth20@100ms"}),
			partial:  true,
			setup: spotListing(withPairs(&subscription.Subscription{Enabled: true, Channel: subscription.OrderbookChannel, Levels: 20, Interval: kline.HundredMilliseconds}, currency.NewBTCUSDT()),
				withPairs(spotBook, currency.NewBTCUSDT())),
		},
		{
			name:     explicitPairs + "spot's own order book before one without an asset of the same pair",
			generate: (*Exchange).generateSubscriptions,
			exp:      expand(spotBook, listedStream{currency.NewBTCUSDT(), "btcusdt@depth5@100ms"}),
			partial:  true,
			setup: spotListing(withPairs(spotBook, currency.NewBTCUSDT()),
				withPairs(&subscription.Subscription{Enabled: true, Channel: subscription.OrderbookChannel, Levels: 20, Interval: kline.HundredMilliseconds}, currency.NewBTCUSDT())),
		},
		{
			name:     explicitPairs + "spot tickers of two pairs of one base currency",
			generate: (*Exchange).generateSubscriptions,
			exp:      expand(spotTicker, listedStream{currency.NewBTCUSDT(), "btcusdt@ticker"}, listedStream{currency.NewPair(currency.BTC, currency.USDC), "btcusdc@ticker"}),
			setup:    spotListing(withPairs(spotTicker, currency.NewBTCUSDT(), currency.NewPair(currency.BTC, currency.USDC))),
		},
		{
			name:     explicitPairs + "spot partial order book of two pairs before a shallower one of one of them",
			generate: (*Exchange).generateSubscriptions,
			exp:      expand(spotDeepBook, listedStream{currency.NewBTCUSDT(), "btcusdt@depth20@100ms"}, listedStream{currency.NewPair(currency.ETH, currency.USDT), "ethusdt@depth20@100ms"}),
			partial:  true,
			setup:    spotListing(withPairs(spotDeepBook, currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)), withPairs(spotBook, currency.NewBTCUSDT())),
		},
		{
			name:     allAssetsWithoutPairsOn + "spot",
			generate: (*Exchange).generateSubscriptions,
			exp: slices.Concat(
				expand(spotTicker, listedStream{currency.NewPair(currency.BNB, currency.USDT), "bnbusdt@ticker"}, listedStream{currency.NewPair(currency.XRP, currency.USDT), "xrpusdt@ticker"}),
				expand(spotTrades, listedStream{currency.NewPair(currency.BNB, currency.USDT), "bnbusdt@trade"}, listedStream{currency.NewPair(currency.XRP, currency.USDT), "xrpusdt@trade"}),
				expand(spotCandles, listedStream{currency.NewPair(currency.BNB, currency.USDT), "bnbusdt@kline_1m"}, listedStream{currency.NewPair(currency.XRP, currency.USDT), "xrpusdt@kline_1m"}),
				expand(spotBook, listedStream{currency.NewPair(currency.BNB, currency.USDT), "bnbusdt@depth5@100ms"}, listedStream{currency.NewPair(currency.XRP, currency.USDT), "xrpusdt@depth5@100ms"}),
			),
			setup: allAssetsWithoutPairs,
		},
		{
			name:     allAssetsWithoutPairsOn + "USDⓈ-M /market",
			generate: (*Exchange).generateUSDTMarginedFuturesMarketSubscriptions,
			exp: slices.Concat(
				expand(usdtMarginedTicker, listedStream{testUSDTMarginedFuturesPair, "btcusdt@ticker"}, listedStream{testUSDTMarginedFuturesDisabledPair, "ethusdt@ticker"}),
				expand(usdtMarginedTrades, listedStream{testUSDTMarginedFuturesPair, "btcusdt@aggTrade"}, listedStream{testUSDTMarginedFuturesDisabledPair, "ethusdt@aggTrade"}),
				expand(usdtMarginedCandles, listedStream{testUSDTMarginedFuturesPair, "btcusdt@kline_1m"}, listedStream{testUSDTMarginedFuturesDisabledPair, "ethusdt@kline_1m"}),
			),
			setup: allAssetsWithoutPairs,
		},
		{
			name:     allAssetsWithoutPairsOn + "USDⓈ-M /public",
			generate: (*Exchange).generateUSDTMarginedFuturesPublicSubscriptions,
			exp:      expand(usdtMarginedBook, listedStream{testUSDTMarginedFuturesPair, "btcusdt@depth5@100ms"}, listedStream{testUSDTMarginedFuturesDisabledPair, "ethusdt@depth5@100ms"}),
			setup:    allAssetsWithoutPairs,
		},
		{
			name:     allAssetsWithoutPairsOn + "COIN-M",
			generate: (*Exchange).generateCoinMarginedFuturesSubscriptions,
			exp: slices.Concat(
				expand(coinMarginedTicker, listedStream{testCoinMarginedFuturesPair, "btcusd_perp@ticker"}, listedStream{testCoinMarginedFuturesDisabledPair, "ethusd_perp@ticker"}),
				expand(coinMarginedTrades, listedStream{testCoinMarginedFuturesPair, "btcusd_perp@aggTrade"}, listedStream{testCoinMarginedFuturesDisabledPair, "ethusd_perp@aggTrade"}),
				expand(coinMarginedCandles, listedStream{testCoinMarginedFuturesPair, "btcusd_perp@kline_1m"}, listedStream{testCoinMarginedFuturesDisabledPair, "ethusd_perp@kline_1m"}),
				expand(coinMarginedPartialBook, listedStream{testCoinMarginedFuturesPair, "btcusd_perp@depth5@100ms"}, listedStream{testCoinMarginedFuturesDisabledPair, "ethusd_perp@depth5@100ms"}),
			),
			setup: allAssetsWithoutPairs,
		},
		{
			name:     allAssetsWithoutPairsOn + "options /public",
			generate: (*Exchange).generateOptionsPublicSubscriptions,
			exp: slices.Concat(
				expand(optionsTicker, listedStream{testOptionsPair, "btc-261030-85000-c@optionTicker"}, listedStream{testOptionsDisabledPair, "eth-261009-2700-c@optionTicker"}),
				expand(optionsTrades, listedStream{testOptionsPair, "btc-261030-85000-c@optionTrade"}, listedStream{testOptionsDisabledPair, "eth-261009-2700-c@optionTrade"}),
				expand(optionsPartialBook, listedStream{testOptionsPair, "btc-261030-85000-c@depth5@100ms"}, listedStream{testOptionsDisabledPair, "eth-261009-2700-c@depth5@100ms"}),
			),
			setup: allAssetsWithoutPairs,
		},
		{
			name:     allAssetsWithoutPairsOn + "options /market",
			generate: (*Exchange).generateOptionsMarketSubscriptions,
			exp:      expand(optionsCandles, listedStream{testOptionsPair, "btc-261030-85000-c@kline_1m"}, listedStream{testOptionsDisabledPair, "eth-261009-2700-c@kline_1m"}),
			setup:    allAssetsWithoutPairs,
		},
		{
			name:     explicitPairs + "spot candles at one second",
			generate: (*Exchange).generateSubscriptions,
			exp:      expand(spotSecondCandles, listedStream{currency.NewBTCUSDT(), "btcusdt@kline_1s"}),
			setup:    spotListing(withPairs(spotSecondCandles, currency.NewBTCUSDT())),
		},
		{
			name:     explicitPairs + "USDⓈ-M trades listing pairs beside a ticker of other enabled pairs",
			generate: (*Exchange).generateUSDTMarginedFuturesMarketSubscriptions,
			exp: slices.Concat(
				expand(usdtMarginedTrades, listedStream{testUSDTMarginedFuturesDisabledPair, "ethusdt@aggTrade"}, listedStream{bnbUSDT, "bnbusdt@aggTrade"}),
				expand(usdtMarginedTicker, listedStream{testUSDTMarginedFuturesPair, "btcusdt@ticker"}, listedStream{xrpUSDT, "xrpusdt@ticker"}),
			),
			setup: func(t *testing.T) *Exchange {
				t.Helper()
				rowExchange := setup(t, subscription.List{withPairs(usdtMarginedTrades, testUSDTMarginedFuturesDisabledPair, bnbUSDT), usdtMarginedTicker.Clone()})
				require.NoError(t, rowExchange.CurrencyPairs.StorePairs(asset.USDTMarginedFutures, currency.Pairs{testUSDTMarginedFuturesPair, testUSDTMarginedFuturesDisabledPair, bnbUSDT, xrpUSDT}, false), "StorePairs must set the available pairs")
				require.NoError(t, rowExchange.CurrencyPairs.StorePairs(asset.USDTMarginedFutures, currency.Pairs{testUSDTMarginedFuturesPair, xrpUSDT}, true), "StorePairs must set the enabled pairs")
				return rowExchange
			},
		},
		{
			name:     explicitPairs + "USDⓈ-M ticker of 51 enabled pairs",
			generate: (*Exchange).generateUSDTMarginedFuturesMarketSubscriptions,
			exp: expand(usdtMarginedTicker, func() []listedStream {
				tickers := make([]listedStream, 0, len(usdtMarginedPerpetuals))
				for _, stream := range usdtMarginedPerpetuals {
					tickers = append(tickers, listedStream{stream.pair, strings.TrimSuffix(stream.topic, "@aggTrade") + "@ticker"})
				}
				return tickers
			}()...),
			setup: func(t *testing.T) *Exchange {
				t.Helper()
				rowExchange := setup(t, subscription.List{usdtMarginedTicker.Clone()})
				require.NoError(t, rowExchange.CurrencyPairs.StorePairs(asset.USDTMarginedFutures, usdtMarginedPerpetualsEnabled, false), "StorePairs must set the available pairs")
				require.NoError(t, rowExchange.CurrencyPairs.StorePairs(asset.USDTMarginedFutures, usdtMarginedPerpetualsEnabled, true), "StorePairs must set the enabled pairs")
				return rowExchange
			},
		},
		{
			name:     "options ticker of 201 enabled contracts",
			generate: (*Exchange).generateOptionsPublicSubscriptions,
			exp:      expand(optionsTicker, enabledStrikes...),
			setup:    withEnabledStrikes(optionsTicker),
		},
		{
			name:     "options candles of 201 enabled contracts",
			generate: (*Exchange).generateOptionsMarketSubscriptions,
			exp: expand(optionsCandles, func() []listedStream {
				candles := make([]listedStream, 0, len(enabledStrikes))
				for _, stream := range enabledStrikes {
					candles = append(candles, listedStream{stream.pair, strings.TrimSuffix(stream.topic, "@optionTicker") + "@kline_1m"})
				}
				return candles
			}()...),
			setup: withEnabledStrikes(optionsCandles),
		},
		{
			name:     explicitPairs + "options trades of 200 contracts beside a ticker",
			generate: (*Exchange).generateOptionsPublicSubscriptions,
			exp: slices.Concat(
				expand(optionsTrades, moreStrikes[:200]...),
				expand(optionsTicker, listedStream{testOptionsPair, "btc-261030-85000-c@optionTicker"}),
			),
			setup: func(t *testing.T) *Exchange {
				t.Helper()
				contracts := make(currency.Pairs, 0, 200)
				for _, stream := range moreStrikes[:200] {
					contracts = append(contracts, stream.pair)
				}
				return setup(t, subscription.List{withPairs(optionsTrades, contracts...), withPairs(optionsTicker, testOptionsPair)})
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rowExchange := ex
			if tc.setup != nil {
				rowExchange = tc.setup(t)
			}
			configured := rowExchange.Features.Subscriptions.Clone()
			saved, err := json.Marshal(rowExchange.Config.Features.Subscriptions)
			require.NoError(t, err, "Marshal must not error")
			subs, err := tc.generate(rowExchange, t.Context())
			if tc.partial {
				assert.ErrorIsf(t, err, websocket.ErrSubscriptionPartial, "%s generation should report the subscriptions it left out", tc.name)
			} else {
				assert.NoErrorf(t, err, "%s generation should not error", tc.name)
			}
			assert.Len(t, subs, len(tc.exp), "each expected stream should be generated once")
			testsubs.EqualLists(t, tc.exp, subs)
			assert.Equal(t, configured, rowExchange.Features.Subscriptions.Clone(), "generation should leave the configured subscriptions as they are")
			savedAfter, err := json.Marshal(rowExchange.Config.Features.Subscriptions)
			require.NoError(t, err, "Marshal must not error")
			assert.JSONEq(t, string(saved), string(savedAfter), "generation should leave the saved subscriptions as they are")
		})
	}
	t.Run("generation leaves the nested parameters of the configured subscriptions as they are", func(t *testing.T) {
		t.Parallel()
		book := withPairs(usdtMarginedBook, usdtMarginedPairs...)
		require.NoError(t, json.Unmarshal([]byte(`{"depth":{"levels":10}}`), &book.Params), "Unmarshal must decode the parameters as the loader does")
		rowExchange := setup(t, subscription.List{book})
		configured, err := json.Marshal(rowExchange.Features.Subscriptions)
		require.NoError(t, err, "Marshal must not error")
		saved, err := json.Marshal(rowExchange.Config.Features.Subscriptions)
		require.NoError(t, err, "Marshal must not error")
		for _, generate := range []func(context.Context) (subscription.List, error){
			rowExchange.generateUSDTMarginedFuturesPublicSubscriptions, rowExchange.generateUSDTMarginedFuturesMarketSubscriptions, rowExchange.generateCoinMarginedFuturesSubscriptions,
			rowExchange.generateOptionsPublicSubscriptions, rowExchange.generateOptionsMarketSubscriptions,
		} {
			_, err := generate(t.Context())
			require.NoError(t, err, "generating subscriptions must not error")
		}
		generated, err := json.Marshal(rowExchange.Features.Subscriptions)
		require.NoError(t, err, "Marshal must not error")
		assert.JSONEq(t, string(configured), string(generated), "generation should leave the configured subscriptions' nested parameters as they are")
		savedAfter, err := json.Marshal(rowExchange.Config.Features.Subscriptions)
		require.NoError(t, err, "Marshal must not error")
		assert.JSONEq(t, string(saved), string(savedAfter), "generation should leave the saved subscriptions' nested parameters as they are")
	})
	t.Run("an all-assets ticker listing 1,025 pairs streams each of them on every connection carrying tickers", func(t *testing.T) {
		t.Parallel()
		pairs := make(currency.Pairs, 0, 1025)
		for i := range 1025 {
			pairs = append(pairs, currency.NewPairWithDelimiter("ALT"+strconv.Itoa(i), "USDT", currency.UnderscoreDelimiter))
		}
		rowExchange := setup(t, subscription.List{allAssets(withPairs(usdtMarginedTicker, pairs...))})
		for _, g := range []struct {
			name     string
			generate func(context.Context) (subscription.List, error)
			stream   func(currency.Pair) string
		}{
			{"spot", rowExchange.generateSubscriptions, func(p currency.Pair) string { return strings.ToLower(p.Base.String()) + "usdt@ticker" }},
			{"USDⓈ-M /market", rowExchange.generateUSDTMarginedFuturesMarketSubscriptions, func(p currency.Pair) string { return strings.ToLower(p.Base.String()) + "usdt@ticker" }},
			{"COIN-M", rowExchange.generateCoinMarginedFuturesSubscriptions, func(p currency.Pair) string { return strings.ToLower(p.Base.String()) + "_usdt@ticker" }},
			{"options /public", rowExchange.generateOptionsPublicSubscriptions, func(p currency.Pair) string { return strings.ToLower(p.Base.String()) + "-usdt@optionTicker" }},
		} {
			t.Run(g.name, func(t *testing.T) {
				t.Parallel()
				subs, err := g.generate(t.Context())
				assert.NoErrorf(t, err, "%s generation should not error", g.name)
				exp := make([]string, 0, len(pairs))
				for _, p := range pairs {
					exp = append(exp, g.stream(p))
				}
				assert.ElementsMatchf(t, exp, subs.QualifiedChannels(), "%s generation should stream each listed pair once", g.name)
			})
		}
	})
	t.Run("an asset's own ticker streams each of 1,025 pairs it lists or the asset enables", func(t *testing.T) {
		t.Parallel()
		for _, g := range []struct {
			name      string
			a         asset.Item
			delimiter string
			listed    bool
			generate  func(*Exchange, context.Context) (subscription.List, error)
		}{
			{"spot listing them", asset.Spot, currency.DashDelimiter, true, (*Exchange).generateSubscriptions},
			{"spot enabling them", asset.Spot, currency.DashDelimiter, false, (*Exchange).generateSubscriptions},
			{"USDⓈ-M /market listing them", asset.USDTMarginedFutures, currency.UnderscoreDelimiter, true, (*Exchange).generateUSDTMarginedFuturesMarketSubscriptions},
			{"USDⓈ-M /market enabling them", asset.USDTMarginedFutures, currency.UnderscoreDelimiter, false, (*Exchange).generateUSDTMarginedFuturesMarketSubscriptions},
		} {
			t.Run(g.name, func(t *testing.T) {
				t.Parallel()
				pairs := make(currency.Pairs, 0, 1025)
				exp := make([]string, 0, 1025)
				for i := range 1025 {
					base := "ALT" + strconv.Itoa(i)
					pairs = append(pairs, currency.NewPairWithDelimiter(base, "USDT", g.delimiter))
					exp = append(exp, strings.ToLower(base)+"usdt@ticker")
				}
				configured := &subscription.Subscription{Enabled: true, Asset: g.a, Channel: subscription.TickerChannel}
				if g.listed {
					configured.Pairs = pairs
				}
				rowExchange := setup(t, subscription.List{configured})
				if !g.listed {
					require.NoError(t, rowExchange.CurrencyPairs.StorePairs(g.a, pairs, false), "StorePairs must set the available pairs")
					require.NoError(t, rowExchange.CurrencyPairs.StorePairs(g.a, pairs, true), "StorePairs must set the enabled pairs")
				}
				subs, err := g.generate(rowExchange, t.Context())
				assert.NoErrorf(t, err, "%s generation should not error", g.name)
				assert.ElementsMatchf(t, exp, subs.QualifiedChannels(), "%s generation should stream each pair once", g.name)
			})
		}
	})

	// An asset the configuration has no subscription of, enabled or not, streams its defaults
	for _, tc := range []struct {
		name string
		subs subscription.List
		exp  int
	}{
		{"an asset without configured subscriptions streams its four defaults", subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel}}, 4},
		{"an asset whose configured subscriptions are all disabled streams nothing", subscription.List{{Enabled: false, Asset: asset.CoinMarginedFutures, Channel: subscription.TickerChannel}}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			subs, err := setup(t, tc.subs).generateCoinMarginedFuturesSubscriptions(t.Context())
			require.NoError(t, err, "generateCoinMarginedFuturesSubscriptions must not error")
			assert.Len(t, subs, tc.exp, "COIN-M should stream its defaults only where the configuration has no subscription of it")
		})
	}

	// An all-assets subscription, enabled or not, is a configured subscription of spot and of each derivatives asset, so
	// none of them streams its defaults beside it, while an asset's own subscriptions still stream
	generateAll := func(t *testing.T, ex *Exchange) subscription.List {
		t.Helper()
		var all subscription.List
		for _, generate := range []func(context.Context) (subscription.List, error){
			ex.generateSubscriptions, ex.generateUSDTMarginedFuturesPublicSubscriptions, ex.generateUSDTMarginedFuturesMarketSubscriptions,
			ex.generateCoinMarginedFuturesSubscriptions, ex.generateOptionsPublicSubscriptions, ex.generateOptionsMarketSubscriptions,
		} {
			subs, err := generate(t.Context())
			require.NoError(t, err, "generating subscriptions must not error")
			all = append(all, subs...)
		}
		return all
	}
	tickers := func() subscription.List {
		return subscription.List{
			{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}, QualifiedChannel: "btcusdt@ticker"},
			{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testUSDTMarginedFuturesPair}, QualifiedChannel: "btcusdt@ticker"},
			{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.CoinMarginedFutures, Pairs: currency.Pairs{testCoinMarginedFuturesPair}, QualifiedChannel: "btcusd_perp@ticker"},
			{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Options, Pairs: currency.Pairs{testOptionsPair}, QualifiedChannel: "btc-261030-85000-c@optionTicker"},
		}
	}
	for _, tc := range []struct {
		name string
		subs subscription.List
		exp  subscription.List
	}{
		{"enabled all-assets ticker", subscription.List{{Enabled: true, Asset: asset.All, Channel: subscription.TickerChannel}}, tickers()},
		{"disabled all-assets ticker", subscription.List{{Enabled: false, Asset: asset.All, Channel: subscription.TickerChannel}}, subscription.List{}},
		{
			"all-assets ticker beside USDⓈ-M trades",
			subscription.List{
				{Enabled: true, Asset: asset.All, Channel: subscription.TickerChannel},
				{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.AllTradesChannel},
			},
			append(tickers(), &subscription.Subscription{Enabled: true, Channel: subscription.AllTradesChannel, Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testUSDTMarginedFuturesPair}, QualifiedChannel: "btcusdt@aggTrade"}),
		},
		{
			// Each asset's own ticker is the same stream as the all-assets one's, whatever delimiter its pairs are given
			// with, so each stream is subscribed once
			"all-assets ticker beside each asset's own",
			subscription.List{
				{Enabled: true, Asset: asset.All, Channel: subscription.TickerChannel},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel},
				{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.TickerChannel, Pairs: currency.Pairs{currency.NewBTCUSDT()}},
				{Enabled: true, Asset: asset.CoinMarginedFutures, Channel: subscription.TickerChannel},
				{Enabled: true, Asset: asset.Options, Channel: subscription.TickerChannel},
			},
			tickers(),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := setup(t, tc.subs)
			require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSDT()}, false), "StorePairs must not error for spot available pairs")
			require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSDT()}, true), "StorePairs must not error for spot enabled pairs")
			generated := generateAll(t, ex)
			require.Len(t, generated, len(tc.exp), "each stream must be generated once")
			testsubs.EqualLists(t, tc.exp, generated)
		})
	}

	// Each asset's user data stream already carries its orders, so MyOrdersChannel has no stream of its own
	myOrders := func(a asset.Item) subscription.List {
		return subscription.List{{Enabled: true, Asset: a, Channel: subscription.MyOrdersChannel, Authenticated: true}}
	}
	allMyOrders := func() subscription.List {
		subs := make(subscription.List, 0, 5)
		for _, a := range []asset.Item{asset.Spot, asset.USDTMarginedFutures, asset.CoinMarginedFutures, asset.Options, asset.All} {
			subs = append(subs, myOrders(a)...)
		}
		return subs
	}
	for _, auth := range []struct {
		name                 string
		canUseAuthenticated  bool
		flaggedAuthenticated bool
	}{
		{"my orders only generates no streams", true, true},
		{"my orders only without usable credentials generates no streams", false, true},
		{"my orders only not flagged as authenticated generates no streams", true, false},
		{"my orders only neither flagged nor with usable credentials generates no streams", false, false},
	} {
		t.Run(auth.name, func(t *testing.T) {
			t.Parallel()
			subs := allMyOrders()
			for _, s := range subs {
				s.Authenticated = auth.flaggedAuthenticated
			}
			// MyOrdersChannel leaves each asset's defaults in place, so they are taken out again to leave each generator
			// only MyOrdersChannel to consider
			myOrdersEx := setup(t, subs)
			myOrdersEx.Features.Subscriptions = subs
			myOrdersEx.Websocket.SetCanUseAuthenticatedEndpoints(auth.canUseAuthenticated)
			for _, tc := range []struct {
				name     string
				generate func(context.Context) (subscription.List, error)
			}{
				{"spot", myOrdersEx.generateSubscriptions},
				{"USDⓈ-M /public", myOrdersEx.generateUSDTMarginedFuturesPublicSubscriptions},
				{"USDⓈ-M /market", myOrdersEx.generateUSDTMarginedFuturesMarketSubscriptions},
				{"COIN-M", myOrdersEx.generateCoinMarginedFuturesSubscriptions},
				{"options /public", myOrdersEx.generateOptionsPublicSubscriptions},
				{"options /market", myOrdersEx.generateOptionsMarketSubscriptions},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					subs, err := tc.generate(t.Context())
					require.NoErrorf(t, err, "%s generation must not error with only MyOrdersChannel configured", tc.name)
					assert.Emptyf(t, subs, "%s generation should generate no streams with only MyOrdersChannel configured", tc.name)
				})
			}
		})
	}

	// MyOrdersChannel has no stream of its own, so beside it a derivatives asset streams its defaults where nothing else
	// configures the asset, and exactly what else does where something does
	for _, tc := range []struct {
		name string
		subs subscription.List
		exp  map[string]int // streams of the generators that do not stream their defaults
	}{
		{"my orders of USDⓈ-M", subscription.List{spotTicker, {Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.MyOrdersChannel, Authenticated: true}}, nil},
		{"my orders of USDⓈ-M not flagged as authenticated", subscription.List{spotTicker, {Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.MyOrdersChannel}}, nil},
		{"my orders of COIN-M", subscription.List{spotTicker, {Enabled: true, Asset: asset.CoinMarginedFutures, Channel: subscription.MyOrdersChannel, Authenticated: true}}, nil},
		{"my orders of options", subscription.List{spotTicker, {Enabled: true, Asset: asset.Options, Channel: subscription.MyOrdersChannel, Authenticated: true}}, nil},
		{"my orders of all assets", subscription.List{spotTicker, {Enabled: true, Asset: asset.All, Channel: subscription.MyOrdersChannel, Authenticated: true}}, nil},
		{"my orders of all assets not flagged as authenticated", subscription.List{spotTicker, {Enabled: true, Asset: asset.All, Channel: subscription.MyOrdersChannel}}, nil},
		{"disabled my orders of all assets", subscription.List{spotTicker, {Enabled: false, Asset: asset.All, Channel: subscription.MyOrdersChannel, Authenticated: true}}, nil},
		{
			"my orders beside a USDⓈ-M ticker",
			subscription.List{spotTicker, {Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.TickerChannel}, {Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.MyOrdersChannel, Authenticated: true}},
			map[string]int{"USDⓈ-M /public": 0, "USDⓈ-M /market": 1},
		},
		{
			"my orders beside a disabled USDⓈ-M ticker",
			subscription.List{spotTicker, {Enabled: false, Asset: asset.USDTMarginedFutures, Channel: subscription.TickerChannel}, {Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.MyOrdersChannel, Authenticated: true}},
			map[string]int{"USDⓈ-M /public": 0, "USDⓈ-M /market": 0},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := setup(t, tc.subs)
			for _, g := range []struct {
				name     string
				generate func(context.Context) (subscription.List, error)
				defaults int
			}{
				{"USDⓈ-M /public", ex.generateUSDTMarginedFuturesPublicSubscriptions, 1},
				{"USDⓈ-M /market", ex.generateUSDTMarginedFuturesMarketSubscriptions, 3},
				{"COIN-M", ex.generateCoinMarginedFuturesSubscriptions, 4},
				{"options /public", ex.generateOptionsPublicSubscriptions, 3},
				{"options /market", ex.generateOptionsMarketSubscriptions, 1},
			} {
				t.Run(g.name, func(t *testing.T) {
					t.Parallel()
					exp, ok := tc.exp[g.name]
					if !ok {
						exp = g.defaults
					}
					subs, err := g.generate(t.Context())
					require.NoErrorf(t, err, "%s generation must not error", g.name)
					assert.Lenf(t, subs, exp, "%s should stream its defaults beside MyOrdersChannel, or only what else configures it", g.name)
				})
			}
		})
	}

	t.Run("my orders only still subscribes each private user data stream", func(t *testing.T) {
		t.Parallel()
		ex := setup(t, allMyOrders())
		ex.API.AuthenticatedWebsocketSupport = true
		ex.SetCredentials(&accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		for _, tc := range []struct {
			a        asset.Item
			generate func(context.Context) (subscription.List, error)
		}{
			{asset.USDTMarginedFutures, ex.generateUSDTMarginedFuturesUserDataSubscriptions},
			{asset.CoinMarginedFutures, ex.generateCoinMarginedFuturesUserDataSubscriptions},
			{asset.Options, ex.generateOptionsUserDataSubscriptions},
		} {
			t.Run(tc.a.String(), func(t *testing.T) {
				t.Parallel()
				subs, err := tc.generate(t.Context())
				require.NoErrorf(t, err, "%s user data generation must not error", tc.a)
				testsubs.EqualLists(t, subscription.List{{Channel: userDataStreamChannel, QualifiedChannel: userDataStreamChannel, Asset: tc.a, Authenticated: true}}, subs)
			})
		}
	})
}

func TestDerivativesStreamName(t *testing.T) {
	t.Parallel()
	everyKlineInterval := []kline.Interval{
		kline.Raw, kline.TenMilliseconds, kline.TwentyMilliseconds, kline.HundredMilliseconds, kline.TwoHundredAndFiftyMilliseconds, kline.FiveHundredMilliseconds,
		kline.ThousandMilliseconds, kline.TenSecond, kline.FifteenSecond, kline.ThirtySecond, kline.OneMin, kline.ThreeMin, kline.FiveMin, kline.TenMin,
		kline.FifteenMin, kline.ThirtyMin, kline.OneHour, kline.TwoHour, kline.ThreeHour, kline.FourHour, kline.SixHour, kline.SevenHour, kline.EightHour,
		kline.TwelveHour, kline.OneDay, kline.TwoDay, kline.ThreeDay, kline.FiveDay, kline.SevenDay, kline.FifteenDay, kline.OneWeek, kline.TwoWeek,
		kline.ThreeWeek, kline.OneMonth, kline.ThreeMonth, kline.SixMonth, kline.NineMonth, kline.OneYear,
	}
	for _, tc := range []struct {
		name    string
		a       asset.Item
		sub     *subscription.Subscription
		exp     string
		wantErr error
	}{
		{name: "USDⓈ-M ticker", a: asset.USDTMarginedFutures, sub: &subscription.Subscription{Channel: subscription.TickerChannel}, exp: "ticker"},
		{name: "options ticker", a: asset.Options, sub: &subscription.Subscription{Channel: subscription.TickerChannel}, exp: "optionTicker"},
		{name: "COIN-M trades", a: asset.CoinMarginedFutures, sub: &subscription.Subscription{Channel: subscription.AllTradesChannel}, exp: "aggTrade"},
		{name: "options trades", a: asset.Options, sub: &subscription.Subscription{Channel: subscription.AllTradesChannel}, exp: "optionTrade"},
		{name: "USDⓈ-M candles without an interval", a: asset.USDTMarginedFutures, sub: &subscription.Subscription{Channel: subscription.CandlesChannel}, wantErr: kline.ErrUnsupportedInterval},
		{name: "COIN-M candles without an interval", a: asset.CoinMarginedFutures, sub: &subscription.Subscription{Channel: subscription.CandlesChannel}, wantErr: kline.ErrUnsupportedInterval},
		{name: "options candles without an interval", a: asset.Options, sub: &subscription.Subscription{Channel: subscription.CandlesChannel}, wantErr: kline.ErrUnsupportedInterval},
		{name: "USDⓈ-M my orders", a: asset.USDTMarginedFutures, sub: &subscription.Subscription{Channel: subscription.MyOrdersChannel}, wantErr: subscription.ErrNotSupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := e.derivativesStreamName(tc.a, tc.sub)
			if tc.wantErr != nil {
				assert.ErrorIsf(t, err, tc.wantErr, "derivativesStreamName should reject %s %s", tc.a, tc.sub.Channel)
				return
			}
			require.NoErrorf(t, err, "derivativesStreamName must not error for %s %s", tc.a, tc.sub.Channel)
			assert.Equalf(t, tc.exp, got, "derivativesStreamName should name %s %s", tc.a, tc.sub.Channel)
		})
	}
	futuresCandles := map[kline.Interval]string{
		kline.OneMin: "kline_1m", kline.ThreeMin: "kline_3m", kline.FiveMin: "kline_5m", kline.FifteenMin: "kline_15m", kline.ThirtyMin: "kline_30m",
		kline.OneHour: "kline_1h", kline.TwoHour: "kline_2h", kline.FourHour: "kline_4h", kline.SixHour: "kline_6h", kline.EightHour: "kline_8h",
		kline.TwelveHour: "kline_12h", kline.OneDay: "kline_1d", kline.ThreeDay: "kline_3d", kline.OneWeek: "kline_1w", kline.OneMonth: "kline_1M",
	}
	for _, tc := range []struct {
		name  string
		a     asset.Item
		names map[kline.Interval]string
	}{
		{"USDⓈ-M", asset.USDTMarginedFutures, futuresCandles},
		{"COIN-M", asset.CoinMarginedFutures, futuresCandles},
		{"options", asset.Options, map[kline.Interval]string{
			kline.OneMin: "kline_1m", kline.ThreeMin: "kline_3m", kline.FiveMin: "kline_5m", kline.FifteenMin: "kline_15m", kline.ThirtyMin: "kline_30m",
			kline.OneHour: "kline_1h", kline.TwoHour: "kline_2h", kline.FourHour: "kline_4h", kline.SixHour: "kline_6h", kline.TwelveHour: "kline_12h",
			kline.OneDay: "kline_1d", kline.ThreeDay: "kline_3d", kline.OneWeek: "kline_1w",
		}},
	} {
		for interval, exp := range tc.names {
			t.Run(tc.name+" candles at "+interval.Short(), func(t *testing.T) {
				t.Parallel()
				got, err := e.derivativesStreamName(tc.a, &subscription.Subscription{Channel: subscription.CandlesChannel, Interval: interval})
				require.NoErrorf(t, err, "derivativesStreamName must not error for %s candles at %s", tc.a, interval)
				assert.Equalf(t, exp, got, "derivativesStreamName should name %s candles at %s", tc.a, interval)
			})
		}
		refused := make(map[kline.Interval]struct{}, len(everyKlineInterval))
		for _, interval := range everyKlineInterval {
			// Whether options stream one month candles is undetermined, so they are left out either way
			if _, ok := tc.names[interval]; !ok && (tc.a != asset.Options || interval != kline.OneMonth) {
				refused[interval] = struct{}{}
			}
		}
		for interval := range refused {
			t.Run(tc.name+" candles at "+interval.Short()+" refused", func(t *testing.T) {
				t.Parallel()
				_, err := e.derivativesStreamName(tc.a, &subscription.Subscription{Channel: subscription.CandlesChannel, Interval: interval})
				assert.ErrorIsf(t, err, kline.ErrUnsupportedInterval, "derivativesStreamName should refuse %s candles at %s", tc.a, interval)
			})
		}
	}
	// An explicit 250ms is left out for USDⓈ-M and COIN-M, whose books without a speed update at that rate
	futuresRefusedSpeeds := []kline.Interval{
		kline.TenMilliseconds, kline.TwentyMilliseconds, kline.Interval(200 * time.Millisecond), kline.Interval(300 * time.Millisecond),
		kline.Interval(400 * time.Millisecond), kline.Interval(600 * time.Millisecond), kline.ThousandMilliseconds, kline.OneMin,
	}
	for _, tc := range []struct {
		name           string
		a              asset.Item
		acceptedSpeeds []kline.Interval
		refusedSpeeds  []kline.Interval
	}{
		{"USDⓈ-M", asset.USDTMarginedFutures, []kline.Interval{0, kline.HundredMilliseconds, kline.FiveHundredMilliseconds}, futuresRefusedSpeeds},
		{"COIN-M", asset.CoinMarginedFutures, []kline.Interval{0, kline.HundredMilliseconds, kline.FiveHundredMilliseconds}, futuresRefusedSpeeds},
		{"options", asset.Options, []kline.Interval{kline.HundredMilliseconds, kline.FiveHundredMilliseconds}, append([]kline.Interval{0, kline.TwoHundredAndFiftyMilliseconds}, futuresRefusedSpeeds...)},
	} {
		refused := make([]derivativesBookSetting, 0, 9*len(tc.acceptedSpeeds)+4*len(tc.refusedSpeeds))
		for _, levels := range []int{-20, -1, 1, 7, 15, 50, 100, 500, 1000} {
			for _, interval := range tc.acceptedSpeeds {
				refused = append(refused, derivativesBookSetting{levels, interval})
			}
		}
		for _, interval := range tc.refusedSpeeds {
			for _, levels := range []int{0, 5, 10, 20} {
				refused = append(refused, derivativesBookSetting{levels, interval})
			}
		}
		for _, setting := range derivativesBookSettings(tc.a) {
			t.Run(tc.name+" "+setting.String(), func(t *testing.T) {
				t.Parallel()
				got, err := e.derivativesStreamName(tc.a, &subscription.Subscription{Channel: subscription.OrderbookChannel, Levels: setting.levels, Interval: setting.interval})
				require.NoErrorf(t, err, "derivativesStreamName must not error for the %s %s", tc.name, setting)
				assert.Equalf(t, derivativesBookStreams[setting], got, "derivativesStreamName should name the %s %s", tc.name, setting)
			})
		}
		for _, setting := range refused {
			t.Run(tc.name+" "+setting.String()+" refused", func(t *testing.T) {
				t.Parallel()
				_, err := e.derivativesStreamName(tc.a, &subscription.Subscription{Channel: subscription.OrderbookChannel, Levels: setting.levels, Interval: setting.interval})
				assert.ErrorIsf(t, err, errUnsupportedStreamOption, "derivativesStreamName should refuse the %s %s", tc.name, setting)
			})
		}
	}
}

func TestSubscribeDerivatives(t *testing.T) {
	t.Parallel()
	recorder := &streamRequestRecorder{reply: func(req *DerivativesStreamRequest) []byte {
		switch req.Params[0] {
		case "btcusdt@rejected":
			return fmt.Appendf(nil, `{"error":{"code":2,"msg":"Invalid request: unknown variant"},"id":%d}`, req.ID)
		case "btcusdt@unexpected":
			return fmt.Appendf(nil, `{"result":true,"id":%d}`, req.ID)
		}
		return nil
	}}
	ex := newDerivativesWsTestExchange(t, recorder)
	conn, err := ex.Websocket.GetConnection(usdtmMarketFilter)
	require.NoError(t, err, "GetConnection must not error")
	// The connection was set up without subscriptions, so the subscriptions come from the defaults
	ex.Features.Subscriptions = defaultSubscriptions.Clone()
	subs, err := ex.generateUSDTMarginedFuturesMarketSubscriptions(t.Context())
	require.NoError(t, err, "generateUSDTMarginedFuturesMarketSubscriptions must not error")

	require.NoError(t, ex.SubscribeDerivatives(t.Context(), conn, subs), "SubscribeDerivatives must not error")
	for _, s := range subs {
		assert.Equalf(t, subscription.SubscribedState, s.State(), "%s should be subscribed", s.QualifiedChannel)
	}
	require.NoError(t, ex.UnsubscribeDerivatives(t.Context(), conn, subs), "UnsubscribeDerivatives must not error")
	for _, s := range subs {
		assert.Equalf(t, subscription.UnsubscribedState, s.State(), "%s should be unsubscribed", s.QualifiedChannel)
	}
	requests := recorder.recorded()
	require.Len(t, requests, 2, "SubscribeDerivatives and UnsubscribeDerivatives must send one request each")
	for i := range requests {
		slices.SortFunc(requests[i].Params, func(a, b any) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
	}
	exp := []DerivativesStreamRequest{
		{Method: "SUBSCRIBE", Params: []any{"btcusdt@aggTrade", "btcusdt@kline_1m", "btcusdt@ticker"}, ID: requests[0].ID},
		{Method: "UNSUBSCRIBE", Params: []any{"btcusdt@aggTrade", "btcusdt@kline_1m", "btcusdt@ticker"}, ID: requests[1].ID},
	}
	assert.Equal(t, exp, requests, "the requests should carry the stream names")
	assert.NotEqual(t, requests[0].ID, requests[1].ID, "each request should have its own ID")

	rejected := subscription.List{{Channel: "rejected", Asset: asset.USDTMarginedFutures, QualifiedChannel: "btcusdt@rejected"}}
	err = ex.SubscribeDerivatives(t.Context(), conn, rejected)
	assert.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "SubscribeDerivatives should report a subscription failure")
	assert.ErrorIs(t, err, errStreamRequestRejected, "SubscribeDerivatives should report the rejection")
	assert.Nil(t, ex.Websocket.GetSubscription(rejected[0]), "a rejected subscription should not be stored")

	unexpected := subscription.List{{Channel: "unexpected", Asset: asset.USDTMarginedFutures, QualifiedChannel: "btcusdt@unexpected"}}
	assert.ErrorIs(t, ex.SubscribeDerivatives(t.Context(), conn, unexpected), errUnexpectedStreamResult, "SubscribeDerivatives should reject a result other than null")

	testSubscriptionBatches(t, wsSubscribeMethod, (*Exchange).SubscribeDerivatives)
}

func TestUnsubscribeDerivatives(t *testing.T) {
	t.Parallel()
	recorder := &streamRequestRecorder{reply: func(req *DerivativesStreamRequest) []byte {
		if req.Method == wsUnsubscribeMethod {
			return fmt.Appendf(nil, `{"error":{"code":2,"msg":"Invalid request: unknown variant"},"id":%d}`, req.ID)
		}
		return nil
	}}
	ex := newDerivativesWsTestExchange(t, recorder)
	conn, err := ex.Websocket.GetConnection(usdtmMarketFilter)
	require.NoError(t, err, "GetConnection must not error")
	subs := subscription.List{{Channel: subscription.TickerChannel, Asset: asset.USDTMarginedFutures, QualifiedChannel: "btcusdt@ticker"}}
	require.NoError(t, ex.SubscribeDerivatives(t.Context(), conn, subs), "SubscribeDerivatives must not error")
	err = ex.UnsubscribeDerivatives(t.Context(), conn, subs)
	assert.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "UnsubscribeDerivatives should report a subscription failure")
	assert.ErrorIs(t, err, errStreamRequestRejected, "UnsubscribeDerivatives should report the rejection")
	requests := recorder.recorded()
	require.Len(t, requests, 2, "SubscribeDerivatives and UnsubscribeDerivatives must send one request each")
	assert.Equal(t, DerivativesStreamRequest{Method: "UNSUBSCRIBE", Params: []any{"btcusdt@ticker"}, ID: requests[1].ID}, requests[1], "UnsubscribeDerivatives should name the stream")

	testSubscriptionBatches(t, wsUnsubscribeMethod, (*Exchange).UnsubscribeDerivatives)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip(liveStreamsSkip)
		}
		ex := newLiveDerivativesExchange(t, asset.USDTMarginedFutures)
		connectLiveDerivatives(t, ex, asset.USDTMarginedFutures, currency.NewBTCUSDT(), subscription.List{{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.USDTMarginedFutures}})
		conn, err := ex.Websocket.GetConnection(usdtmMarketFilter)
		require.NoError(t, err, "GetConnection must not error")
		subs := liveTickerSubscriptions(t, ex, asset.USDTMarginedFutures)
		require.NoError(t, ex.UnsubscribeDerivatives(t.Context(), conn, subs), "UnsubscribeDerivatives must not error")
		assert.Equal(t, subscription.UnsubscribedState, subs[0].State(), "the ticker should be unsubscribed")
		assert.Nil(t, ex.Websocket.GetSubscription(subs[0]), "the ticker should no longer be stored")
		streams, err := ex.ListSubscriptions(t.Context(), conn)
		require.NoError(t, err, "ListSubscriptions must not error")
		assert.Empty(t, streams, "Binance should list no stream after the unsubscription")
	})
}

func TestManageDerivativesSubscriptions(t *testing.T) {
	t.Parallel()
	const (
		accepted = `{"result":null,"id":<id>}`
		rejected = `{"error":{"code":2,"msg":"Invalid request: unknown variant"},"id":<id>}`
		streams  = "; streams: btcusdt@aggTrade, btcusdt@kline_1m, btcusdt@ticker"
	)
	testSubscriptionRequests(t, []subscriptionRequestCase{
		{name: "subscription accepted", method: wsSubscribeMethod, reply: accepted, state: subscription.SubscribedState, stored: true},
		{
			name: "subscription rejected", method: wsSubscribeMethod, reply: rejected, state: subscription.UnsubscribedState,
			errs:    []error{websocket.ErrSubscriptionFailure, errStreamRequestRejected},
			errText: "subscription failure: stream request rejected: SUBSCRIBE code 2: Invalid request: unknown variant" + streams,
		},
		{
			name: "subscription answered with a result", method: wsSubscribeMethod, reply: `{"result":true,"id":<id>}`, state: subscription.UnsubscribedState,
			errs:    []error{websocket.ErrSubscriptionFailure, errUnexpectedStreamResult},
			errText: "subscription failure: unexpected stream request result for SUBSCRIBE: true" + streams,
		},
		{
			name: "subscription unanswered", method: wsSubscribeMethod, replyErr: websocket.ErrSignatureTimeout, state: subscription.UnsubscribedState,
			errs: []error{websocket.ErrSubscriptionFailure, websocket.ErrSignatureTimeout},
		},
		{
			name: "subscription recorded before it is accepted", method: wsSubscribeMethod, reply: accepted, recorded: true, state: subscription.SubscribedState, stored: true,
			errs: []error{subscription.ErrInStateAlready},
		},
		{
			name: "subscription removed before it is rejected", method: wsSubscribeMethod, reply: rejected, removed: true, state: subscription.UnsubscribedState,
			errs: []error{websocket.ErrSubscriptionFailure, errStreamRequestRejected, subscription.ErrNotFound},
		},
		{name: "unsubscription accepted", method: wsUnsubscribeMethod, reply: accepted, state: subscription.UnsubscribedState},
		{
			name: "unsubscription rejected", method: wsUnsubscribeMethod, reply: rejected, state: subscription.UnsubscribingState, stored: true,
			errs:    []error{websocket.ErrSubscriptionFailure, errStreamRequestRejected},
			errText: "subscription failure: stream request rejected: UNSUBSCRIBE code 2: Invalid request: unknown variant" + streams,
		},
		{
			name: "unsubscription unanswered", method: wsUnsubscribeMethod, replyErr: websocket.ErrSignatureTimeout, state: subscription.UnsubscribingState, stored: true,
			errs: []error{websocket.ErrSubscriptionFailure, websocket.ErrSignatureTimeout},
		},
		{
			name: "subscription removed before its unsubscription is accepted", method: wsUnsubscribeMethod, reply: accepted, removed: true, state: subscription.UnsubscribedState,
			errs: []error{subscription.ErrNotFound},
		},
	}, (*Exchange).manageDerivativesSubscriptions)

	t.Run("each connection keeps its own subscriptions", func(t *testing.T) {
		t.Parallel()
		recorder := &streamRequestRecorder{reply: func(req *DerivativesStreamRequest) []byte {
			if req.Params[0] == "btcusdt@rejected" {
				return fmt.Appendf(nil, `{"error":{"code":2,"msg":"Invalid request: unknown variant"},"id":%d}`, req.ID)
			}
			return nil
		}}
		ex := newDerivativesWsTestExchange(t, recorder)
		conn, err := ex.Websocket.GetConnection(usdtmMarketFilter)
		require.NoError(t, err, "GetConnection must not error")
		other, err := ex.Websocket.GetConnection(coinmFilter)
		require.NoError(t, err, "GetConnection must not error for another connection")
		streams := func() subscription.List {
			return subscription.List{
				{Channel: subscription.TickerChannel, Asset: asset.USDTMarginedFutures, QualifiedChannel: "btcusdt@ticker"},
				{Channel: "rejected", Asset: asset.USDTMarginedFutures, QualifiedChannel: "btcusdt@rejected"},
			}
		}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(other, streams()...), "AddSuccessfulSubscriptions must not error")
		subs := streams()
		require.NoError(t, ex.manageDerivativesSubscriptions(t.Context(), conn, wsSubscribeMethod, subs[:1]), "manageDerivativesSubscriptions must subscribe a stream another connection has")
		err = ex.manageDerivativesSubscriptions(t.Context(), conn, wsSubscribeMethod, subs[1:])
		assert.ErrorIs(t, err, errStreamRequestRejected, "manageDerivativesSubscriptions should report the rejection")
		assert.NotErrorIs(t, err, subscription.ErrNotFound, "a rejected subscription should be removed from its own connection")
		assert.Len(t, ex.Websocket.GetSubscriptions(), 3, "each connection should keep its own subscriptions")
		require.NoError(t, ex.manageDerivativesSubscriptions(t.Context(), conn, wsUnsubscribeMethod, subs[:1]), "manageDerivativesSubscriptions must unsubscribe the connection's own subscription")
		assert.Equal(t, map[string]subscription.State{"btcusdt@ticker": subscription.SubscribedState, "btcusdt@rejected": subscription.SubscribedState}, subscriptionStates(ex.Websocket.GetSubscriptions()), "the other connection's subscriptions should be left alone")
		assert.Equal(t, []DerivativesStreamRequest{
			{Method: "SUBSCRIBE", Params: []any{"btcusdt@ticker"}, ID: 1},
			{Method: "SUBSCRIBE", Params: []any{"btcusdt@rejected"}, ID: 2},
			{Method: "UNSUBSCRIBE", Params: []any{"btcusdt@ticker"}, ID: 3},
		}, recorder.recorded(), "each request should have its own ID")
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip(liveStreamsSkip)
		}
		ex := newLiveDerivativesExchange(t, asset.USDTMarginedFutures)
		connectLiveDerivatives(t, ex, asset.USDTMarginedFutures, currency.NewBTCUSDT(), subscription.List{{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.USDTMarginedFutures}})
		conn, err := ex.Websocket.GetConnection(usdtmMarketFilter)
		require.NoError(t, err, "GetConnection must not error")
		subs := subscription.List{{Channel: subscription.AllTradesChannel, Asset: asset.USDTMarginedFutures, QualifiedChannel: "btcusdt@aggTrade"}}
		require.NoError(t, ex.manageDerivativesSubscriptions(t.Context(), conn, wsSubscribeMethod, subs), "manageDerivativesSubscriptions must subscribe")
		streams, err := ex.ListSubscriptions(t.Context(), conn)
		require.NoError(t, err, "ListSubscriptions must not error")
		assert.ElementsMatch(t, []string{"btcusdt@aggTrade", "btcusdt@ticker"}, streams, "Binance should list the stream subscribed beside the ticker")
		require.NoError(t, ex.manageDerivativesSubscriptions(t.Context(), conn, wsUnsubscribeMethod, subs), "manageDerivativesSubscriptions must unsubscribe")
		streams, err = ex.ListSubscriptions(t.Context(), conn)
		require.NoError(t, err, "ListSubscriptions must not error after the unsubscription")
		assert.Equal(t, []string{"btcusdt@ticker"}, streams, "Binance should list the ticker alone after the unsubscription")
	})
}

func TestListSubscriptions(t *testing.T) {
	t.Parallel()
	recorder := &streamRequestRecorder{reply: func(req *DerivativesStreamRequest) []byte {
		return fmt.Appendf(nil, `{"result":["btcusdt@aggTrade","btcusdt@kline_1m"],"id":%d}`, req.ID)
	}}
	ex := newDerivativesWsTestExchange(t, recorder)
	conn, err := ex.Websocket.GetConnection(usdtmMarketFilter)
	require.NoError(t, err, "GetConnection must not error")
	result, err := ex.ListSubscriptions(t.Context(), conn)
	require.NoError(t, err, "ListSubscriptions must not error")
	assert.Equal(t, []string{"btcusdt@aggTrade", "btcusdt@kline_1m"}, result, "ListSubscriptions should decode the stream names")
	requests := recorder.recorded()
	require.Len(t, requests, 1, "ListSubscriptions must send one request")
	assert.Equal(t, DerivativesStreamRequest{Method: "LIST_SUBSCRIPTIONS", ID: requests[0].ID}, requests[0], "ListSubscriptions should send a request without params")

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip(liveStreamsSkip)
		}
		ex := newLiveDerivativesExchange(t, asset.USDTMarginedFutures)
		connectLiveDerivatives(t, ex, asset.USDTMarginedFutures, currency.NewBTCUSDT(), subscription.List{{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.USDTMarginedFutures}})
		conn, err := ex.Websocket.GetConnection(usdtmMarketFilter)
		require.NoError(t, err, "GetConnection must not error")
		streams, err := ex.ListSubscriptions(t.Context(), conn)
		require.NoError(t, err, "ListSubscriptions must not error")
		assert.Equal(t, liveTickerSubscriptions(t, ex, asset.USDTMarginedFutures).QualifiedChannels(), streams, "ListSubscriptions should list the subscribed stream")
	})
}

func TestSetProperty(t *testing.T) {
	t.Parallel()
	recorder := &streamRequestRecorder{reply: func(req *DerivativesStreamRequest) []byte {
		if req.Params[0] == "unknown" {
			return fmt.Appendf(nil, `{"error":{"code":0,"msg":"Unknown property"},"id":%d}`, req.ID)
		}
		return nil
	}}
	ex := newDerivativesWsTestExchange(t, recorder)
	conn, err := ex.Websocket.GetConnection(coinmFilter)
	require.NoError(t, err, "GetConnection must not error")
	require.NoError(t, ex.SetProperty(t.Context(), conn, "combined", true), "SetProperty must not error")
	requests := recorder.recorded()
	require.Len(t, requests, 1, "SetProperty must send one request")
	assert.Equal(t, DerivativesStreamRequest{Method: "SET_PROPERTY", Params: []any{"combined", true}, ID: requests[0].ID}, requests[0], "SetProperty should send the property and value")
	assert.ErrorIs(t, ex.SetProperty(t.Context(), conn, "unknown", true), errStreamRequestRejected, "SetProperty should report a rejected property")

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip(liveStreamsSkip)
		}
		ex := newLiveDerivativesExchange(t, asset.CoinMarginedFutures)
		connectLiveDerivatives(t, ex, asset.CoinMarginedFutures, currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter), subscription.List{{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.CoinMarginedFutures}})
		conn, err := ex.Websocket.GetConnection(coinmFilter)
		require.NoError(t, err, "GetConnection must not error")
		assert.NoError(t, ex.SetProperty(t.Context(), conn, "combined", true), "SetProperty should keep the connection's streams combined")
	})
}

func TestSendDerivativesStreamRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		method      string
		params      []any
		frame       string
		reply       string
		replyErr    error
		result      json.RawMessage
		err         error
		errText     string
		undecodable bool
	}{
		{
			name: "streams", method: "SUBSCRIBE", params: []any{"btcusdt@ticker", "btcusdt@aggTrade"},
			frame: `{"method":"SUBSCRIBE","params":["btcusdt@ticker","btcusdt@aggTrade"],"id":<id>}`,
			reply: `{"result":null,"id":<id>}`, result: json.RawMessage(`null`),
		},
		{
			name: "property", method: "SET_PROPERTY", params: []any{"combined", true},
			frame: `{"method":"SET_PROPERTY","params":["combined",true],"id":<id>}`, reply: `{"id":<id>}`,
		},
		{
			name: "no params", method: "LIST_SUBSCRIPTIONS", frame: `{"method":"LIST_SUBSCRIPTIONS","id":<id>}`,
			reply: `{"result":["btcusdt@aggTrade","btcusdt@ticker"],"id":<id>}`, result: json.RawMessage(`["btcusdt@aggTrade","btcusdt@ticker"]`),
		},
		{
			name: "rejected", method: "UNSUBSCRIBE", params: []any{"btcusdt"}, frame: `{"method":"UNSUBSCRIBE","params":["btcusdt"],"id":<id>}`,
			reply: `{"error":{"code":2,"msg":"Invalid request: unknown variant"},"id":<id>}`,
			err:   errStreamRequestRejected, errText: "stream request rejected: UNSUBSCRIBE code 2: Invalid request: unknown variant",
		},
		{
			name: "rejected without a message", method: "UNSUBSCRIBE", params: []any{"btcusdt"}, frame: `{"method":"UNSUBSCRIBE","params":["btcusdt"],"id":<id>}`,
			reply: `{"error":{"code":2},"id":<id>}`, err: errStreamRequestRejected, errText: "stream request rejected: UNSUBSCRIBE code 2: ",
		},
		{
			name: "rejected with a result", method: "SET_PROPERTY", params: []any{"unknown", 1}, frame: `{"method":"SET_PROPERTY","params":["unknown",1],"id":<id>}`,
			reply: `{"result":true,"error":{"code":0,"msg":"Unknown property"},"id":<id>}`,
			err:   errStreamRequestRejected, errText: "stream request rejected: SET_PROPERTY code 0: Unknown property",
		},
		{
			name: "unanswered", method: "LIST_SUBSCRIPTIONS", frame: `{"method":"LIST_SUBSCRIPTIONS","id":<id>}`,
			replyErr: websocket.ErrSignatureTimeout, err: websocket.ErrSignatureTimeout,
		},
		{
			name: "undecodable", method: "LIST_SUBSCRIPTIONS", frame: `{"method":"LIST_SUBSCRIPTIONS","id":<id>}`,
			reply: `{"result":["btcusdt@aggTrade"],"id":`, undecodable: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, conn := newRepliedConnection(t, func(string) (string, error) { return tc.reply, tc.replyErr })
			result, err := new(Exchange).sendDerivativesStreamRequest(ctx, conn, tc.method, tc.params)
			if tc.undecodable {
				assert.Error(t, err, "sendDerivativesStreamRequest should report an undecodable reply")
			} else {
				assert.ErrorIs(t, err, tc.err, "sendDerivativesStreamRequest should return the expected error")
			}
			if tc.errText != "" {
				assert.EqualError(t, err, tc.errText, "sendDerivativesStreamRequest should name the method, code and message of a rejection")
			}
			assert.Equal(t, tc.result, result, "sendDerivativesStreamRequest should return the reply's result, and none with an error")
			assert.Equal(t, []string{tc.frame}, conn.sent(), "sendDerivativesStreamRequest should send one request with the method and params")
		})
	}
	t.Run("each request has its own ID", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ctx, conn := newRepliedConnection(t, func(string) (string, error) { return `{"result":null,"id":<id>}`, nil })
		for range 2 {
			_, err := ex.sendDerivativesStreamRequest(ctx, conn, wsListSubscriptionsMethod, nil)
			require.NoError(t, err, "sendDerivativesStreamRequest must not error")
		}
		assert.Equal(t, []any{int64(1), int64(2)}, conn.signatures, "replies should be matched by the int64 IDs handleFuturesStream reads from them")
	})
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip(liveStreamsSkip)
		}
		ex := newLiveDerivativesExchange(t, asset.USDTMarginedFutures)
		connectLiveDerivatives(t, ex, asset.USDTMarginedFutures, currency.NewBTCUSDT(), subscription.List{{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.USDTMarginedFutures}})
		conn, err := ex.Websocket.GetConnection(usdtmMarketFilter)
		require.NoError(t, err, "GetConnection must not error")
		result, err := ex.sendDerivativesStreamRequest(t.Context(), conn, wsListSubscriptionsMethod, nil)
		require.NoError(t, err, "sendDerivativesStreamRequest must not error")
		assert.JSONEq(t, `["btcusdt@ticker"]`, string(result), "sendDerivativesStreamRequest should return Binance's list of the subscribed stream")
	})
}

func TestSendDerivativesStreamCommand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		reply       string
		replyErr    error
		err         error
		errText     string
		undecodable bool
	}{
		{name: "null result", reply: `{"result":null,"id":<id>}`},
		{name: "no result", reply: `{"id":<id>}`},
		{name: "true", reply: `{"result":true,"id":<id>}`, err: errUnexpectedStreamResult, errText: "unexpected stream request result for <method>: true"},
		{name: "false", reply: `{"result":false,"id":<id>}`, err: errUnexpectedStreamResult, errText: "unexpected stream request result for <method>: false"},
		{name: "the text null", reply: `{"result":"null","id":<id>}`, err: errUnexpectedStreamResult, errText: `unexpected stream request result for <method>: "null"`},
		{name: "zero", reply: `{"result":0,"id":<id>}`, err: errUnexpectedStreamResult, errText: "unexpected stream request result for <method>: 0"},
		{name: "an empty object", reply: `{"result":{},"id":<id>}`, err: errUnexpectedStreamResult, errText: "unexpected stream request result for <method>: {}"},
		{name: "no streams", reply: `{"result":[],"id":<id>}`, err: errUnexpectedStreamResult, errText: `unexpected stream request result for <method>: []`},
		{name: "stream names", reply: `{"result":["btcusdt@ticker"],"id":<id>}`, err: errUnexpectedStreamResult, errText: `unexpected stream request result for <method>: ["btcusdt@ticker"]`},
		{
			name: "rejected", reply: `{"error":{"code":3,"msg":"Invalid JSON"},"id":<id>}`,
			err: errStreamRequestRejected, errText: "stream request rejected: <method> code 3: Invalid JSON",
		},
		{name: "unanswered", replyErr: websocket.ErrSignatureTimeout, err: websocket.ErrSignatureTimeout},
		{name: "undecodable", reply: `{"result":null,"id":`, undecodable: true},
	} {
		for _, req := range []struct {
			method string
			params []any
			frame  string
		}{
			{wsSetPropertyMethod, []any{"combined", true}, `{"method":"SET_PROPERTY","params":["combined",true],"id":<id>}`},
			{wsSubscribeMethod, []any{"btcusdt@ticker"}, `{"method":"SUBSCRIBE","params":["btcusdt@ticker"],"id":<id>}`},
		} {
			t.Run(tc.name+" for "+req.method, func(t *testing.T) {
				t.Parallel()
				ctx, conn := newRepliedConnection(t, func(string) (string, error) { return tc.reply, tc.replyErr })
				err := new(Exchange).sendDerivativesStreamCommand(ctx, conn, req.method, req.params)
				if tc.undecodable {
					assert.Error(t, err, "sendDerivativesStreamCommand should report an undecodable reply")
				} else {
					assert.ErrorIs(t, err, tc.err, "sendDerivativesStreamCommand should accept a null result alone")
				}
				if tc.errText != "" {
					assert.EqualError(t, err, strings.Replace(tc.errText, "<method>", req.method, 1), "sendDerivativesStreamCommand should name the method and what Binance answered")
				}
				assert.Equal(t, []string{req.frame}, conn.sent(), "sendDerivativesStreamCommand should send one request with the method and params")
			})
		}
	}
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip(liveStreamsSkip)
		}
		ex := newLiveDerivativesExchange(t, asset.CoinMarginedFutures)
		connectLiveDerivatives(t, ex, asset.CoinMarginedFutures, currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter), subscription.List{{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.CoinMarginedFutures}})
		conn, err := ex.Websocket.GetConnection(coinmFilter)
		require.NoError(t, err, "GetConnection must not error")
		assert.NoError(t, ex.sendDerivativesStreamCommand(t.Context(), conn, wsSetPropertyMethod, []any{"combined", true}), "Binance should accept the property with a null result")
	})
}

// clientContexts are the contexts of clients that enable the websocket with an account of their own, or part of one
var clientContexts = map[string]func(context.Context) context.Context{
	"another account's credentials": func(ctx context.Context) context.Context {
		return accounts.DeployCredentialsToContext(ctx, &accounts.Credentials{Key: "other-key", Secret: "other-secret"})
	},
	"another sub-account": func(ctx context.Context) context.Context {
		return accounts.DeploySubAccountOverrideToContext(ctx, "other-sub-account")
	},
	"an API key without its secret": func(ctx context.Context) context.Context {
		return accounts.DeployCredentialsToContext(ctx, &accounts.Credentials{Key: "other-key"})
	},
}

func TestConfiguredAccountContext(t *testing.T) {
	t.Parallel()
	configured := &accounts.Credentials{Key: "test-key", Secret: "test-secret", SubAccount: "test-sub-account"}
	for name, enabledWith := range clientContexts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := newTradingTestExchange(t, func(_ http.ResponseWriter, _ *http.Request) {
				assert.Fail(t, "no REST request should be made")
			})
			ctx := enabledWith(t.Context())
			for _, unusable := range []*accounts.Credentials{nil, {Key: "test-key"}} {
				ex.SetCredentials(unusable)
				assert.Equal(t, ctx, ex.configuredAccountContext(ctx), "the client's context should be kept without a usable configured account")
			}
			ex.SetCredentials(configured)
			creds, err := ex.GetCredentials(ex.configuredAccountContext(ctx))
			require.NoError(t, err, "GetCredentials must not error")
			assert.Equal(t, configured, creds, "the context should give the configured account's credentials")
			assert.Equal(t, t.Context(), ex.configuredAccountContext(t.Context()), "a context without an account should be kept")
			creds, err = ex.GetCredentials(ex.configuredAccountContext(accounts.DeploySubAccountOverrideToContext(ctx, "third-sub-account")))
			require.NoError(t, err, "GetCredentials must not error for a client with a sub-account override as well")
			assert.Equal(t, configured, creds, "the client's sub-account override should be dropped as well")
			// The configured account signs nothing in an exchange loaded by config without authenticated support
			ex.SkipAuthCheck, ex.LoadedByConfig = false, true
			ex.API.AuthenticatedSupport, ex.API.AuthenticatedWebsocketSupport = false, false
			assert.Equal(t, ctx, ex.configuredAccountContext(ctx), "the client's context should be kept without authenticated support")
		})
	}
}

// TestUserDataStreamsOfConfiguredAccount checks that a user data stream's listen key requests are the configured
// account's, or without one the client's, and that its events store the configured account's balances, whichever client
// enabled the websocket
func TestUserDataStreamsOfConfiguredAccount(t *testing.T) {
	t.Parallel()
	margin := userDataRetryProduct{asset.Margin, marginPrivateFilter, "/sapi/v2/margin/listen-key", (*Exchange).generateMarginUserDataSubscriptions, (*Exchange).wsHandleMarginUserData}
	for _, p := range append([]userDataRetryProduct{margin}, userDataRetryProducts...) {
		for name, tc := range map[string]struct {
			configured *accounts.Credentials
			refused    bool // the first listen key request, so that the stream is its retry's
			apiKey     string
		}{
			"kept alive":                           {&accounts.Credentials{Key: "test-key", Secret: "test-secret"}, false, "test-key"},
			"retried without a configured account": {nil, true, "other-key"},
		} {
			t.Run(p.a.String()+" first subscription "+name, func(t *testing.T) {
				t.Parallel()
				v := &userDataRetryVenue{refuseKey: func(n int32) bool { return tc.refused && n == 1 }}
				ex := newUserDataRetryExchange(t, p, v, time.Millisecond)
				ex.userDataRetry.keepalive = 10 * time.Millisecond
				ex.SetCredentials(tc.configured)
				err := ex.Websocket.Connect(clientContexts["another account's credentials"](t.Context()))
				require.Equal(t, tc.refused, errors.Is(err, websocket.ErrSubscriptionFailure), "Connect must report a subscription failure exactly when the first request is refused")
				require.Eventually(t, func() bool { return v.streams.Load() == 1 && v.keepalives.Load() > 0 }, 30*time.Second, time.Millisecond, "the stream must be subscribed and kept alive")
				require.NoError(t, shutdownWithin(ex), "Shutdown must not error")
				assert.Equal(t, []string{tc.apiKey}, v.sentAPIKeys(), "every request should use the stream account's API key")
			})
		}

		for name, enabledWith := range clientContexts {
			t.Run(p.a.String()+" enabled with "+name, func(t *testing.T) {
				t.Parallel()
				// Listen key request 1 is the subscription's, 2 its retry's, 3 the renewal's and 4 the unsubscription's
				v := &userDataRetryVenue{refuseKey: func(n int32) bool { return n == 1 }}
				ex := newUserDataRetryExchange(t, p, v, time.Millisecond)
				ex.userDataRetry.keepalive = 50 * time.Millisecond
				ctx := enabledWith(t.Context())
				require.ErrorIs(t, ex.Websocket.Connect(ctx), websocket.ErrSubscriptionFailure, "Connect must report the refused subscription")
				conn, err := ex.Websocket.GetConnection(p.filter)
				require.NoError(t, err, "GetConnection must not error")
				require.Eventually(t, func() bool { return v.streams.Load() == 1 && v.keepalives.Load() > 0 }, 30*time.Second, time.Millisecond, "the stream must be subscribed again and kept alive")
				require.NoError(t, p.handle(ex, ctx, conn, []byte(`{"stream":"ended","data":{"e":"listenKeyExpired","E":1791300000001}}`)), "the expiry must be handled")
				require.Eventually(t, func() bool { return v.streams.Load() == 2 }, 30*time.Second, time.Millisecond, "the stream must be renewed")
				s := ex.Websocket.GetSubscription(&subscription.Subscription{Channel: userDataStreamChannel, Asset: p.a})
				require.NoError(t, ex.UnsubscribeUserData(ctx, conn, subscription.List{s}), "UnsubscribeUserData must not error")
				assert.Equal(t, int32(4), v.listenKeys.Load(), "the subscription, its retry, the renewal and the unsubscription should each request the listen key")
				// Shut down first, as an event starts a REST refresh of the balances while the websocket is connected
				require.NoError(t, shutdownWithin(ex), "Shutdown must not error")
				if i := slices.IndexFunc(balanceEvents, func(event balanceEvent) bool { return event.a == p.a }); i >= 0 {
					event := balanceEvents[i]
					update := fmt.Appendf(nil, `{"stream":%q,"data":%s}`, testListenKey, event.walletEvent(event.eventTotal))
					require.NoError(t, p.handle(ex, ctx, conn, update), "the balance event must be handled")
					assert.Equal(t, event.eventTotal, storedBalance(t, ex, event.a, event.code).Total, "the event should be stored for the configured account")
				}
				assert.Equal(t, []string{"test-key"}, v.sentAPIKeys(), "every listen key request should be the configured account's")
			})
		}
	}
}

func TestGenerateUserDataSubscriptions(t *testing.T) { //nolint:tparallel // the cases share ex, so they run in order while the test runs in parallel
	t.Parallel()
	ex := newDerivativesTestExchange(t)
	generators := map[asset.Item]func(context.Context) (subscription.List, error){
		asset.USDTMarginedFutures: ex.generateUSDTMarginedFuturesUserDataSubscriptions,
	}
	// The cases share ex, whose authenticated use is turned on after them, so they run in order
	for a, generate := range generators {
		t.Run("unauthenticated "+a.String(), func(t *testing.T) {
			subs, err := generate(t.Context())
			require.NoErrorf(t, err, "%s user data generation must not error", a)
			assert.Emptyf(t, subs, "%s user data should not be subscribed without authenticated websocket use", a)
		})
	}
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	// The cases share ex, which the statements after them change, so they run in order
	for a, generate := range generators {
		t.Run("authenticated "+a.String(), func(t *testing.T) {
			subs, err := generate(t.Context())
			require.NoErrorf(t, err, "%s user data generation must not error", a)
			require.Lenf(t, subs, 1, "%s user data generation must return one subscription", a)
			testsubs.EqualLists(t, subscription.List{{Channel: userDataStreamChannel, QualifiedChannel: userDataStreamChannel, Asset: a}}, subs)
			assert.Truef(t, subs[0].Authenticated, "%s user data subscription should be authenticated", a)
		})
	}
	require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Options, false), "SetAssetEnabled must not error")
	t.Run("options disabled", func(t *testing.T) {
		subs, err := ex.generateUserDataSubscriptions(t.Context(), asset.Options)
		require.NoError(t, err, "options user data generation must not error")
		assert.Empty(t, subs, "a disabled asset should not subscribe its user data")
	})
	ex.SetCredentials(&accounts.Credentials{})
	t.Run("credentials unset", func(t *testing.T) {
		subs, err := ex.generateUSDTMarginedFuturesUserDataSubscriptions(t.Context())
		require.NoError(t, err, "USDⓈ-M user data generation must not error")
		assert.Empty(t, subs, "user data should not be subscribed without usable credentials")
	})
	t.Run("credentials in the context", func(t *testing.T) {
		ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "context-key", Secret: "context-secret"})
		subs, err := ex.generateUSDTMarginedFuturesUserDataSubscriptions(ctx)
		require.NoError(t, err, "USDⓈ-M user data generation must not error")
		require.Len(t, subs, 1, "USDⓈ-M user data generation must return one subscription")
		testsubs.EqualLists(t, subscription.List{{Channel: userDataStreamChannel, QualifiedChannel: userDataStreamChannel, Asset: asset.USDTMarginedFutures}}, subs)
		assert.True(t, subs[0].Authenticated, "USDⓈ-M user data subscription should be authenticated")
	})
	t.Run("credentials in the context with options disabled", func(t *testing.T) {
		ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "context-key", Secret: "context-secret"})
		subs, err := ex.generateUserDataSubscriptions(ctx, asset.Options)
		require.NoError(t, err, "options user data generation must not error")
		assert.Empty(t, subs, "a disabled asset should not subscribe its user data with credentials in the context")
	})
	ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
	t.Run("credentials in the context without authenticated websocket use", func(t *testing.T) {
		ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "context-key", Secret: "context-secret"})
		subs, err := ex.generateUSDTMarginedFuturesUserDataSubscriptions(ctx)
		require.NoError(t, err, "USDⓈ-M user data generation must not error")
		assert.Empty(t, subs, "user data should not be subscribed without authenticated websocket use, even with credentials in the context")
	})
}

func TestSubscribeUserData(t *testing.T) {
	t.Parallel()
	recorder := &streamRequestRecorder{}
	ex := newDerivativesWsTestExchange(t, recorder)
	// The cases share ex and the recorder, whose requests are checked in order after them, so they run in order
	for _, tc := range []struct {
		filter string
		a      asset.Item
	}{
		{usdtmPrivateFilter, asset.USDTMarginedFutures},
		{coinmPrivateFilter, asset.CoinMarginedFutures},
		{optionsPrivateFilter, asset.Options},
	} {
		t.Run(tc.a.String(), func(t *testing.T) {
			conn, err := ex.Websocket.GetConnection(tc.filter)
			require.NoErrorf(t, err, "GetConnection must not error for %s", tc.filter)
			subs := subscription.List{{Channel: userDataStreamChannel, Asset: tc.a, Authenticated: true}}
			require.NoErrorf(t, ex.SubscribeUserData(t.Context(), conn, subs), "SubscribeUserData must not error for %s", tc.a)
			assert.Equalf(t, subscription.SubscribedState, subs[0].State(), "%s user data should be subscribed", tc.a)
			require.NoErrorf(t, ex.UnsubscribeUserData(t.Context(), conn, subs), "UnsubscribeUserData must not error for %s", tc.a)
			assert.Equalf(t, subscription.UnsubscribedState, subs[0].State(), "%s user data should be unsubscribed", tc.a)
		})
	}
	requests := recorder.recorded()
	require.Len(t, requests, 6, "each subscribe and unsubscribe must send one request")
	for i := range requests {
		exp := DerivativesStreamRequest{Method: "SUBSCRIBE", Params: []any{testListenKey}, ID: requests[i].ID}
		if i%2 == 1 {
			exp.Method = "UNSUBSCRIBE"
		}
		assert.Equal(t, exp, requests[i], "user data requests should name the listen key as the stream")
	}

	conn, err := ex.Websocket.GetConnection(usdtmPrivateFilter)
	require.NoError(t, err, "GetConnection must not error")
	spot := subscription.List{{Channel: userDataStreamChannel, Asset: asset.Spot, Authenticated: true}}
	err = ex.SubscribeUserData(t.Context(), conn, spot)
	assert.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "SubscribeUserData should report a subscription failure")
	assert.ErrorIs(t, err, asset.ErrNotSupported, "SubscribeUserData should reject an asset without user data streams")
	assert.Nil(t, ex.Websocket.GetSubscription(spot[0]), "a failed user data subscription should not be stored")

	t.Run("resubscribed by the websocket manager", func(t *testing.T) {
		t.Parallel()
		ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			if !assert.Equal(t, "/fapi/v1/listenKey", r.URL.Path, "only listen keys should be requested") {
				return
			}
			_, err := fmt.Fprintf(w, `{"listenKey":%q}`, testListenKey)
			assert.NoError(t, err, "Write should not error")
		})
		recorder := &streamRequestRecorder{}
		useMockWebsocket(t, ex, &websocket.ConnectionSetup{
			MessageFilter:            usdtmPrivateFilter,
			Connector:                ex.WebsocketDerivativesConnect,
			Subscriber:               ex.SubscribeUserData,
			Unsubscriber:             ex.UnsubscribeUserData,
			Handler:                  ex.wsHandleUSDTMarginedFuturesUserData,
			ResponseCheckTimeout:     ex.Config.WebsocketResponseCheckTimeout,
			ResponseMaxLimit:         ex.Config.WebsocketResponseMaxLimit,
			SubscriptionsNotRequired: true,
		}, recorder.handle)
		require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
		conn, err := ex.Websocket.GetConnection(usdtmPrivateFilter)
		require.NoError(t, err, "GetConnection must not error")
		s := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}
		require.NoError(t, ex.SubscribeUserData(t.Context(), conn, subscription.List{s}), "SubscribeUserData must not error")
		// The manager unsubscribes the subscription and subscribes the same one again
		require.NoError(t, ex.Websocket.ResubscribeToChannel(t.Context(), conn, s), "ResubscribeToChannel must not error")
		recorded := recorder.recorded()
		methods := make([]string, 0, len(recorded))
		for _, req := range recorded {
			methods = append(methods, req.Method)
		}
		assert.Equal(t, []string{"SUBSCRIBE", "UNSUBSCRIBE", "SUBSCRIBE"}, methods, "the resubscription should subscribe the stream again")
		assert.Equal(t, subscription.SubscribedState, s.State(), "the resubscribed stream should be subscribed")
	})

	t.Run("refused as a duplicate while the stream's failed subscription is tried again", func(t *testing.T) {
		t.Parallel()
		// Listen key request 1 is the first subscription's and 2 the retry's, made once the duplicate is refused
		v := &userDataRetryVenue{refuseKey: func(n int32) bool { return n == 1 }}
		p := userDataRetryProducts[0]
		ex := newUserDataRetryExchange(t, p, v, 200*time.Millisecond)
		require.ErrorIs(t, ex.Websocket.Connect(t.Context()), websocket.ErrSubscriptionFailure, "Connect must report the failed subscription")
		conn, err := ex.Websocket.GetConnection(p.filter)
		require.NoError(t, err, "GetConnection must not error")
		failed := ex.Websocket.GetSubscription(&subscription.Subscription{Channel: userDataStreamChannel, Asset: p.a})
		require.NotNil(t, failed, "the failed subscription must stay registered")
		duplicate := &subscription.Subscription{Channel: userDataStreamChannel, Asset: p.a, Authenticated: true}
		assert.ErrorIs(t, ex.SubscribeUserData(t.Context(), conn, subscription.List{duplicate}), subscription.ErrDuplicate, "SubscribeUserData should refuse a second subscription to the stream")
		ex.userDataRetry.mu.Lock()
		_, retried := ex.userDataRetry.running[duplicate]
		ex.userDataRetry.mu.Unlock()
		assert.False(t, retried, "the refused subscription should not be tried again")
		require.Eventually(t, func() bool { return failed.State() == subscription.SubscribedState }, 30*time.Second, time.Millisecond, "the retry must subscribe the failed subscription")
		assert.Eventually(t, func() bool { return !userDataRetrying(ex, p.a) }, 30*time.Second, time.Millisecond, "the retry should end once the stream is subscribed")
		assert.Same(t, failed, ex.Websocket.GetSubscription(duplicate), "the failed subscription should stay registered")
		assert.Equal(t, []string{"SUBSCRIBE"}, v.methods(), "the stream should be subscribed once")
	})

	t.Run("tried again after its caller's context ends", func(t *testing.T) {
		t.Parallel()
		// Listen key request 1 is the subscription's and 2 the retry's
		v := &userDataRetryVenue{refuseKey: func(n int32) bool { return n == 1 }}
		ex, conn := newUserDataVenueConnection(t, v)
		ex.userDataRetry.delay = 50 * time.Millisecond
		ex.userDataRetry.keepalive = 20 * time.Millisecond
		s := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}
		ctx, cancel := context.WithCancel(t.Context())
		require.ErrorIs(t, ex.SubscribeUserData(ctx, conn, subscription.List{s}), websocket.ErrSubscriptionFailure, "SubscribeUserData must report the failed subscription")
		cancel()
		require.Eventually(t, func() bool { return s.State() == subscription.SubscribedState }, 30*time.Second, time.Millisecond, "the retry must subscribe the stream after its caller's context ends")
		assert.Eventually(t, func() bool { return v.keepalives.Load() > 0 }, 30*time.Second, time.Millisecond, "the listen key should be kept alive after the caller's context ends")
		assert.Equal(t, []string{"SUBSCRIBE"}, v.methods(), "the stream should be subscribed once")
	})

	t.Run("tried again after a resubscription fails", func(t *testing.T) {
		t.Parallel()
		// Listen key request 1 is the resubscription's and 2 the retry's
		v := &userDataRetryVenue{refuseKey: func(n int32) bool { return n == 1 }}
		ex, conn := newUserDataVenueConnection(t, v)
		ex.userDataRetry.delay = 20 * time.Millisecond
		// The websocket manager's resubscription marks its subscription resubscribing and passes it back unregistered once
		// it has unsubscribed the stream through the connection's record of it
		s := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}
		require.NoError(t, s.SetState(subscription.ResubscribingState), "SetState must not error")
		require.ErrorIs(t, ex.SubscribeUserData(t.Context(), conn, subscription.List{s}), websocket.ErrSubscriptionFailure, "SubscribeUserData must report the failed resubscription")
		require.Eventually(t, func() bool { return s.State() == subscription.SubscribedState }, 30*time.Second, time.Millisecond, "the retry must subscribe the stream whose resubscription failed")
		assert.Same(t, s, ex.Websocket.GetSubscription(s), "the subscription should stay registered")
		assert.Equal(t, []string{"SUBSCRIBE"}, v.methods(), "the stream should be subscribed once")
	})

	t.Run("not tried again once unsubscribed during its failing request", func(t *testing.T) {
		t.Parallel()
		// Listen key request 1 is the subscription's, held until the unsubscription, whose request is 2, has returned
		held := newHeldRequest()
		v := &userDataRetryVenue{refuseKey: func(n int32) bool { return n == 1 }, heldKeys: map[int32]*heldRequest{1: held}}
		ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			if !assert.Equal(t, "/fapi/v1/listenKey", r.URL.Path, "only listen keys should be requested") {
				return
			}
			n := v.listenKeys.Add(1)
			if h := v.heldKeys[n]; h != nil {
				h.hold()
			}
			writeListenKeyReply(t, w, v.refuseKey(n))
		})
		ex.userDataRetry.delay = time.Millisecond
		useMockWebsocket(t, ex, &websocket.ConnectionSetup{
			MessageFilter:            usdtmPrivateFilter,
			Connector:                ex.WebsocketDerivativesConnect,
			Handler:                  ex.wsHandleUSDTMarginedFuturesUserData,
			ResponseCheckTimeout:     ex.Config.WebsocketResponseCheckTimeout,
			ResponseMaxLimit:         ex.Config.WebsocketResponseMaxLimit,
			SubscriptionsNotRequired: true,
		}, v.recorder.handle)
		require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		conn, err := ex.Websocket.GetConnection(usdtmPrivateFilter)
		require.NoError(t, err, "GetConnection must not error")
		s := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}
		subscribed := make(chan error, 1)
		go func() { subscribed <- ex.SubscribeUserData(t.Context(), conn, subscription.List{s}) }()
		select {
		case <-held.entered:
		case <-time.After(30 * time.Second):
			require.FailNow(t, "the subscription must request its listen key")
		}
		require.NoError(t, ex.UnsubscribeUserData(t.Context(), conn, subscription.List{s}), "UnsubscribeUserData must not error")
		close(held.release)
		select {
		case err := <-subscribed:
			require.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "SubscribeUserData must report its refused listen key request")
		case <-time.After(30 * time.Second):
			require.FailNow(t, "SubscribeUserData must return")
		}
		assert.False(t, userDataRetrying(ex, asset.USDTMarginedFutures), "a subscription unsubscribed during its failing request should not be tried again")
		assert.Never(t, func() bool { return ex.Websocket.GetSubscription(s) != nil || v.listenKeys.Load() != 2 }, 100*time.Millisecond, time.Millisecond, "the stream unsubscribed during the failing request should stay unsubscribed")
		assert.Equal(t, []string{"UNSUBSCRIBE"}, v.methods(), "only the unsubscription should reach the stream")
	})

	t.Run("a retry's request under way is cancelled when the websocket shuts down", func(t *testing.T) {
		t.Parallel()
		// Listen key request 1 is the subscription's and 2 the retry's, held until the case ends
		held := newHeldRequest()
		v := &userDataRetryVenue{refuseKey: func(n int32) bool { return n == 1 }, heldKeys: map[int32]*heldRequest{2: held}}
		ex, conn := newUserDataVenueConnection(t, v)
		ex.userDataRetry.delay = time.Millisecond
		s := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}
		require.ErrorIs(t, ex.SubscribeUserData(t.Context(), conn, subscription.List{s}), websocket.ErrSubscriptionFailure, "SubscribeUserData must report the failed subscription")
		waitFor(t, held.entered, "the retry must request its listen key")
		require.NoError(t, shutdownWithin(ex), "Shutdown must not wait for the retry's request under way")
		close(held.release)
		assert.Empty(t, v.methods(), "the cancelled retry should subscribe nothing")
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip(liveStreamsSkip)
		}
		for _, tc := range liveUserDataConnections {
			t.Run(tc.a.String(), func(t *testing.T) {
				t.Parallel()
				ex := newLiveDerivativesExchange(t, tc.a)
				sharedtestvalues.SkipTestIfCredentialsUnset(t, ex)
				liveListenKeys.RLock()
				t.Cleanup(liveListenKeys.RUnlock)
				// Connecting with authenticated websocket use subscribes the private connection through SubscribeUserData
				ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
				connectLiveDerivatives(t, ex, tc.a, currency.EMPTYPAIR, subscription.List{})
				conn, err := ex.Websocket.GetConnection(tc.filter)
				require.NoErrorf(t, err, "GetConnection must not error for %s", tc.filter)
				assert.Equalf(t, subscription.SubscribedState, liveUserDataSubscription(t, ex, tc.a).State(), "%s user data should be subscribed", tc.a)
				listenKey, err := ex.startUserDataStream(t.Context(), tc.a)
				require.NoErrorf(t, err, "startUserDataStream must return the %s account's listen key", tc.a)
				streams, err := ex.ListSubscriptions(t.Context(), conn)
				require.NoError(t, err, "ListSubscriptions must not error")
				assert.Equalf(t, []string{listenKey}, streams, "Binance should list the %s account's listen key as the subscribed stream", tc.a)
			})
		}
	})
}

func TestUnsubscribeUserData(t *testing.T) {
	t.Parallel()
	ex := newDerivativesWsTestExchange(t, &streamRequestRecorder{})
	conn, err := ex.Websocket.GetConnection(usdtmPrivateFilter)
	require.NoError(t, err, "GetConnection must not error")
	spot := subscription.List{{Channel: userDataStreamChannel, Asset: asset.Spot, Authenticated: true}}
	// The unsubscription follows a refused subscription, which leaves the subscription unsubscribed
	require.ErrorIs(t, ex.SubscribeUserData(t.Context(), conn, spot), asset.ErrNotSupported, "SubscribeUserData must refuse an asset without user data streams")
	err = ex.UnsubscribeUserData(t.Context(), conn, spot)
	assert.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "UnsubscribeUserData should report a subscription failure")
	assert.ErrorIs(t, err, asset.ErrNotSupported, "UnsubscribeUserData should reject an asset without user data streams")

	for _, a := range []asset.Item{asset.USDTMarginedFutures, asset.CoinMarginedFutures, asset.Options} {
		for _, tc := range []struct {
			name string
			// refused has Binance refuse the UNSUBSCRIBE rather than the listen key request failing
			refused bool
			methods []string
		}{
			{name: "fails at the listen key request", methods: []string{"SUBSCRIBE"}},
			{name: "is refused by Binance", refused: true, methods: []string{"SUBSCRIBE", "UNSUBSCRIBE"}},
		} {
			t.Run("ends a "+a.String()+" subscription whose unsubscription "+tc.name, func(t *testing.T) {
				t.Parallel()
				var listenKeys atomic.Int32
				ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					if !assert.Contains(t, []string{"/fapi/v1/listenKey", "/dapi/v1/listenKey", "/eapi/v1/listenKey"}, r.URL.Path, "only listen keys should be requested") {
						return
					}
					// The second listen key request is the unsubscription's
					writeListenKeyReply(t, w, !tc.refused && listenKeys.Add(1) == 2)
				})
				recorder := &streamRequestRecorder{reply: func(req *DerivativesStreamRequest) []byte {
					if tc.refused && req.Method == wsUnsubscribeMethod {
						return fmt.Appendf(nil, `{"error":{"code":2,"msg":"Invalid request: unknown variant"},"id":%d}`, req.ID)
					}
					return nil
				}}
				useMockWebsocket(t, ex, &websocket.ConnectionSetup{
					MessageFilter:            usdtmPrivateFilter,
					Connector:                ex.WebsocketDerivativesConnect,
					Handler:                  ex.wsHandleUSDTMarginedFuturesUserData,
					ResponseCheckTimeout:     ex.Config.WebsocketResponseCheckTimeout,
					ResponseMaxLimit:         ex.Config.WebsocketResponseMaxLimit,
					SubscriptionsNotRequired: true,
				}, recorder.handle)
				require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
				conn, err := ex.Websocket.GetConnection(usdtmPrivateFilter)
				require.NoError(t, err, "GetConnection must not error")
				s := &subscription.Subscription{Channel: userDataStreamChannel, Asset: a, Authenticated: true}
				require.NoError(t, ex.subscribeUserDataKeptAlive(t.Context(), t.Context(), conn, s), "subscribeUserDataKeptAlive must not error")
				err = ex.UnsubscribeUserData(t.Context(), conn, subscription.List{s})
				require.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "UnsubscribeUserData must report the failed unsubscription")
				assert.Equal(t, subscription.UnsubscribedState, s.State(), "the failed unsubscription should end the subscription")
				assert.Nil(t, ex.Websocket.GetSubscription(s), "the failed unsubscription should remove the subscription")
				methods := make([]string, 0, len(tc.methods))
				for _, req := range recorder.recorded() {
					methods = append(methods, req.Method)
				}
				assert.Equal(t, tc.methods, methods, "the unsubscription should send an UNSUBSCRIBE only once it has the listen key")
			})
		}
	}

	for _, tc := range []struct {
		name string
		// resubscribe fails the websocket manager's resubscription rather than a flush of the disabled asset
		resubscribe bool
	}{
		{name: "failed by a flush of the disabled asset"},
		{name: "failed by the websocket manager's resubscription", resubscribe: true},
	} {
		t.Run("ends a subscription whose unsubscription is "+tc.name, func(t *testing.T) {
			t.Parallel()
			var listenKeys, keepalives atomic.Int32
			var wanted atomic.Bool
			ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				if !assert.Equal(t, "/fapi/v1/listenKey", r.URL.Path, "only listen keys should be requested") {
					return
				}
				if r.Method == http.MethodPut {
					// Keepalives before the flush wanting the stream again, and those after the fourth since, wait for the
					// case to end, so the test server's request allowance holds however long the case is held up
					if !wanted.Load() || keepalives.Add(1) > 4 {
						<-r.Context().Done()
						return
					}
					writeListenKeyReply(t, w, false)
					return
				}
				// The second listen key request is the unsubscription's
				writeListenKeyReply(t, w, listenKeys.Add(1) == 2)
			})
			ex.userDataRetry.keepalive = 20 * time.Millisecond
			recorder := &streamRequestRecorder{}
			useMockWebsocket(t, ex, &websocket.ConnectionSetup{
				MessageFilter:         usdtmPrivateFilter,
				Connector:             ex.WebsocketDerivativesConnect,
				GenerateSubscriptions: ex.generateUSDTMarginedFuturesUserDataSubscriptions,
				Subscriber:            ex.SubscribeUserData,
				Unsubscriber:          ex.UnsubscribeUserData,
				Handler:               ex.wsHandleUSDTMarginedFuturesUserData,
				ResponseCheckTimeout:  ex.Config.WebsocketResponseCheckTimeout,
				ResponseMaxLimit:      ex.Config.WebsocketResponseMaxLimit,
			}, recorder.handle)
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
			conn, err := ex.Websocket.GetConnection(usdtmPrivateFilter)
			require.NoError(t, err, "GetConnection must not error")
			key := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures}
			s := ex.Websocket.GetSubscription(key)
			require.NotNil(t, s, "connecting must register the user data subscription")
			if tc.resubscribe {
				err = ex.Websocket.ResubscribeToChannel(t.Context(), conn, s)
			} else {
				require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.USDTMarginedFutures, false), "SetAssetEnabled must not error")
				err = ex.Websocket.FlushChannels(t.Context())
			}
			require.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "the failed unsubscription must be reported")
			assert.Equal(t, subscription.UnsubscribedState, s.State(), "the failed unsubscription should end the subscription")
			require.Nil(t, ex.Websocket.GetSubscription(key), "the failed unsubscription must remove the subscription")
			if !tc.resubscribe {
				assert.Nil(t, conn.Subscriptions().Get(key), "the flush should release the subscription from its connection")
				require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.USDTMarginedFutures, true), "SetAssetEnabled must not error")
			}
			wanted.Store(true)
			err = ex.Websocket.FlushChannels(t.Context())
			if tc.resubscribe {
				// The manager's resubscription returns without releasing the subscription from its connection
				assert.ErrorIs(t, err, subscription.ErrDuplicate, "the flush should report the subscription the resubscription left on its connection")
				require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "the flush after it must not error")
			} else {
				require.NoError(t, err, "the flush wanting the stream again must not error")
			}
			fresh := ex.Websocket.GetSubscription(key)
			require.NotNil(t, fresh, "the flush must subscribe the stream afresh")
			assert.NotSame(t, s, fresh, "the flush should subscribe a new subscription")
			assert.Equal(t, subscription.SubscribedState, fresh.State(), "the stream should be subscribed again")
			assert.Eventually(t, func() bool { return keepalives.Load() >= 2 }, 30*time.Second, time.Millisecond, "the listen key of the stream subscribed again should be kept alive")
			require.NoError(t, ex.processListenKeyExpired(t.Context(), conn, listenKeyExpiredFrame("expired"), asset.USDTMarginedFutures), "the expiry must be handled")
			assert.Eventually(t, func() bool { return len(recorder.recorded()) == 3 }, 30*time.Second, time.Millisecond, "the renewal after the expiry should subscribe the stream's new listen key")
			methods := make([]string, 0, 3)
			for _, req := range recorder.recorded() {
				methods = append(methods, req.Method)
			}
			assert.Equal(t, []string{"SUBSCRIBE", "SUBSCRIBE", "SUBSCRIBE"}, methods, "the stream should be subscribed when connecting, by the flush wanting it and after its listen key expires")
		})
	}

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip(liveStreamsSkip)
		}
		for _, tc := range liveUserDataConnections {
			t.Run(tc.a.String(), func(t *testing.T) {
				t.Parallel()
				ex := newLiveDerivativesExchange(t, tc.a)
				sharedtestvalues.SkipTestIfCredentialsUnset(t, ex)
				liveListenKeys.RLock()
				t.Cleanup(liveListenKeys.RUnlock)
				ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
				connectLiveDerivatives(t, ex, tc.a, currency.EMPTYPAIR, subscription.List{})
				conn, err := ex.Websocket.GetConnection(tc.filter)
				require.NoErrorf(t, err, "GetConnection must not error for %s", tc.filter)
				s := liveUserDataSubscription(t, ex, tc.a)
				require.NoErrorf(t, ex.UnsubscribeUserData(t.Context(), conn, subscription.List{s}), "UnsubscribeUserData must not error for %s", tc.a)
				assert.Equalf(t, subscription.UnsubscribedState, s.State(), "%s user data should be unsubscribed", tc.a)
				assert.Nilf(t, ex.Websocket.GetSubscription(s), "%s user data should no longer be stored", tc.a)
				streams, err := ex.ListSubscriptions(t.Context(), conn)
				require.NoError(t, err, "ListSubscriptions must not error")
				assert.Emptyf(t, streams, "Binance should list no stream after the %s unsubscription", tc.a)
			})
		}
	})
}

func TestSubscribeUserDataRetried(t *testing.T) { //nolint:tparallel // the cases share ex and its recorder, so they run in order while the test runs in parallel
	t.Parallel()
	// A user data stream subscription failing as its private connection connects stays registered, and recorded against
	// the connection by the websocket manager, so that a flush sees the connection in use, and is tried again in the
	// background, kept alive as a first subscription is
	var listenKeys, keepalives atomic.Int32
	ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		if !assert.Equal(t, "/fapi/v1/listenKey", r.URL.Path, "only listen keys should be requested") {
			return
		}
		if r.Method == http.MethodPut {
			// Keepalives after the first wait for the test to end, so the test server's request allowance holds however
			// long the test is held up
			if keepalives.Add(1) > 1 {
				<-r.Context().Done()
				return
			}
		} else if listenKeys.Add(1) == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, err := w.Write([]byte(`{"code":-1001,"msg":"Internal error; unable to process your request. Please try again."}`))
			assert.NoError(t, err, "Write should not error")
			return
		}
		_, err := fmt.Fprintf(w, `{"listenKey":%q}`, testListenKey)
		assert.NoError(t, err, "Write should not error")
	})
	ex.userDataRetry.delay = time.Millisecond
	ex.userDataRetry.keepalive = 20 * time.Millisecond
	recorder := &streamRequestRecorder{}
	useMockWebsocket(t, ex, &websocket.ConnectionSetup{
		MessageFilter:         usdtmPrivateFilter,
		Connector:             ex.WebsocketDerivativesConnect,
		GenerateSubscriptions: ex.generateUSDTMarginedFuturesUserDataSubscriptions,
		Subscriber:            ex.SubscribeUserData,
		Unsubscriber:          ex.UnsubscribeUserData,
		Handler:               ex.wsHandleUSDTMarginedFuturesUserData,
		ResponseCheckTimeout:  ex.Config.WebsocketResponseCheckTimeout,
		ResponseMaxLimit:      ex.Config.WebsocketResponseMaxLimit,
	}, recorder.handle)
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	require.ErrorIs(t, ex.Websocket.Connect(t.Context()), websocket.ErrSubscriptionFailure, "Connect must report the failed subscription")
	conn, err := ex.Websocket.GetConnection(usdtmPrivateFilter)
	require.NoError(t, err, "GetConnection must not error")
	sub := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures}
	failed := ex.Websocket.GetSubscription(sub)
	require.NotNil(t, failed, "the failed subscription must stay registered while it is tried again")
	assert.Same(t, failed, conn.Subscriptions().Get(sub), "the failed subscription should be recorded against its connection")
	require.Eventually(t, func() bool { return failed.State() == subscription.SubscribedState }, 30*time.Second, time.Millisecond, "the failed subscription must be made again")
	assert.Same(t, failed, ex.Websocket.GetSubscription(sub), "the subscription made again should stay registered")
	assert.Same(t, failed, conn.Subscriptions().Get(sub), "the subscription made again should stay recorded against its connection")
	assert.Eventually(t, func() bool { return keepalives.Load() > 0 }, 30*time.Second, time.Millisecond, "the listen key of the subscription made again should be kept alive")
	assert.Equal(t, int32(2), listenKeys.Load(), "the listen key should be requested again once")
	requests := recorder.recorded()
	require.Len(t, requests, 1, "the stream must be subscribed once")
	assert.Equal(t, DerivativesStreamRequest{Method: "SUBSCRIBE", Params: []any{testListenKey}, ID: requests[0].ID}, requests[0], "the retry should subscribe the listen key")
	// Unsubscribing ends the keepalives, which would otherwise outlast the test server's request allowance
	require.NoError(t, ex.UnsubscribeUserData(t.Context(), conn, subscription.List{failed}), "UnsubscribeUserData must not error")

	// A retry stops without asking again for a stream whose failed subscription another has replaced or is no longer
	// registered
	retryTo := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.CoinMarginedFutures, Authenticated: true}
	require.NoError(t, ex.Websocket.AddSubscriptions(conn, retryTo), "AddSubscriptions must not error")
	ex.userDataRetry.mu.Lock()
	ex.userDataRetry.delay = 50 * time.Millisecond
	ex.userDataRetry.mu.Unlock()
	retrying := func(a asset.Item) bool { return userDataRetrying(ex, a) }
	// The cases share ex and the recorder, so they run in order
	for _, tc := range []struct {
		name string
		a    asset.Item
	}{
		{"subscribed since", asset.CoinMarginedFutures},
		{"no longer registered", asset.Options},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(recorder.recorded())
			failed := &subscription.Subscription{Channel: userDataStreamChannel, Asset: tc.a, Authenticated: true}
			ex.retryUserDataSubscription(t.Context(), conn, failed, failed.Asset, false, func(ctx context.Context) (bool, error) {
				return ex.resubscribeUserData(ctx, t.Context(), conn, failed)
			})
			assert.Eventuallyf(t, func() bool { return !retrying(tc.a) }, 30*time.Second, time.Millisecond, "the retry should stop for a stream %s", tc.name)
			assert.Lenf(t, recorder.recorded(), before, "a retry should not subscribe a stream %s", tc.name)
			assert.Emptyf(t, relayedPayloads(ex), "a retry should report nothing for a stream %s", tc.name)
		})
	}

	t.Run("waits while the stream is not wanted", func(t *testing.T) {
		failed := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}
		require.NoError(t, ex.Websocket.AddSubscriptions(conn, failed), "AddSubscriptions must not error")
		ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
		before := len(recorder.recorded())
		ex.retryUserDataSubscription(t.Context(), conn, failed, failed.Asset, false, func(ctx context.Context) (bool, error) {
			return ex.resubscribeUserData(ctx, t.Context(), conn, failed)
		})
		assert.Never(t, func() bool { return !retrying(asset.USDTMarginedFutures) || len(recorder.recorded()) != before }, 200*time.Millisecond, time.Millisecond, "the retry should wait without subscribing while the stream is not wanted")
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		require.Eventually(t, func() bool { return failed.State() == subscription.SubscribedState }, 30*time.Second, time.Millisecond, "the retry must subscribe the stream once it is wanted again")
		assert.Len(t, recorder.recorded(), before+1, "the retry should subscribe the stream once")
		require.NoError(t, ex.UnsubscribeUserData(t.Context(), conn, subscription.List{failed}), "UnsubscribeUserData must not error")
	})

	// An asset without user data streams cannot be subscribed however often it is tried
	spot := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.Spot, Authenticated: true}
	require.ErrorIs(t, ex.SubscribeUserData(t.Context(), conn, subscription.List{spot}), asset.ErrNotSupported, "SubscribeUserData must reject an asset without user data streams")
	assert.Nil(t, ex.Websocket.GetSubscription(spot), "a subscription nothing tries again should not stay registered")
	assert.False(t, retrying(asset.Spot), "an asset without user data streams should not be tried again")
}

// userDataRetryProduct is a derivatives product whose private connection the user data retry cases set up as Setup
// does
type userDataRetryProduct struct {
	a        asset.Item
	filter   string
	keyPath  string
	generate func(*Exchange, context.Context) (subscription.List, error)
	handle   func(*Exchange, context.Context, websocket.Connection, []byte) error
}

var userDataRetryProducts = []userDataRetryProduct{
	{asset.USDTMarginedFutures, usdtmPrivateFilter, "/fapi/v1/listenKey", (*Exchange).generateUSDTMarginedFuturesUserDataSubscriptions, (*Exchange).wsHandleUSDTMarginedFuturesUserData},
	{asset.CoinMarginedFutures, coinmPrivateFilter, "/dapi/v1/listenKey", (*Exchange).generateCoinMarginedFuturesUserDataSubscriptions, (*Exchange).wsHandleCoinMarginedFuturesUserData},
	{asset.Options, optionsPrivateFilter, "/eapi/v1/listenKey", (*Exchange).generateOptionsUserDataSubscriptions, (*Exchange).wsHandleOptionsUserData},
}

// heldRequest is a mock venue request held until release is closed; entered is closed once the request arrives
type heldRequest struct {
	entered, release chan struct{}
}

func newHeldRequest() *heldRequest {
	return &heldRequest{entered: make(chan struct{}), release: make(chan struct{})}
}

// waitFor requires c to be closed within 30 seconds, failing with msg otherwise
func waitFor(t *testing.T, c <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(30 * time.Second):
		require.FailNow(t, msg)
	}
}

// receiveNoError requires c to deliver a nil error within 30 seconds, failing with msg otherwise
func receiveNoError(t *testing.T, c <-chan error, msg string) {
	t.Helper()
	select {
	case err := <-c:
		require.NoError(t, err, msg)
	case <-time.After(30 * time.Second):
		require.FailNow(t, msg)
	}
}

// relayedBalances returns the balances of each relayed payload, requiring every payload to be one sub-account's of a
func relayedBalances(t *testing.T, ex *Exchange, a asset.Item) []accounts.CurrencyBalances {
	t.Helper()
	payloads := relayedPayloads(ex)
	balances := make([]accounts.CurrencyBalances, 0, len(payloads))
	for _, payload := range payloads {
		subAccounts, ok := payload.(accounts.SubAccounts)
		require.True(t, ok, "only balances must be relayed")
		require.Len(t, subAccounts, 1, "each relay must carry one sub-account")
		require.Equal(t, a, subAccounts[0].AssetType, "each relay must carry the asset's balances")
		require.NotEmpty(t, subAccounts[0].Balances, "each relay must carry balances")
		balances = append(balances, subAccounts[0].Balances)
	}
	return balances
}

// userDataRetryVenue answers a product's listen key requests and its private connection's stream requests, each numbered
// from 1, refusing those refuseKey and refuseStream name and holding those in heldKeys and heldStreams, and counts the
// keepalives it is sent
type userDataRetryVenue struct {
	refuseKey, refuseStream func(n int32) bool
	heldKeys, heldStreams   map[int32]*heldRequest
	// heldKeepalive holds the first keepalive, and refuseKeepalive refuses every keepalive
	heldKeepalive   *heldRequest
	refuseKeepalive bool
	// listenKey returns the listen key that listen key request n is answered with, testListenKey when unset
	listenKey func(n int32) string
	// apiKeys holds the API keys the requests were sent with, each once
	mu                     sync.Mutex
	apiKeys                []string
	listenKeys, keepalives atomic.Int32
	streams                atomic.Int32
	recorder               streamRequestRecorder
}

// hold waits for a held request's release, giving up after 30 seconds so a failed case cannot hang its server
func (h *heldRequest) hold() {
	close(h.entered)
	select {
	case <-h.release:
	case <-time.After(30 * time.Second):
	}
}

// sentAPIKeys returns the API keys the requests were sent with, each once
func (v *userDataRetryVenue) sentAPIKeys() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.apiKeys)
}

// serveListenKeys returns a handler answering the listen key requests on path as v sets out
func (v *userDataRetryVenue) serveListenKeys(t *testing.T, path string) func(http.ResponseWriter, *http.Request) {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		if !assert.Equal(t, path, r.URL.Path, "only listen keys should be requested") {
			return
		}
		v.mu.Lock()
		if apiKey := r.Header.Get("X-MBX-APIKEY"); !slices.Contains(v.apiKeys, apiKey) {
			v.apiKeys = append(v.apiKeys, apiKey)
		}
		v.mu.Unlock()
		if r.Method == http.MethodPut {
			if v.keepalives.Add(1) == 1 && v.heldKeepalive != nil {
				v.heldKeepalive.hold()
			}
			writeListenKeyReply(t, w, v.refuseKeepalive)
			return
		}
		n := v.listenKeys.Add(1)
		if h := v.heldKeys[n]; h != nil {
			h.hold()
		}
		refused := v.refuseKey != nil && v.refuseKey(n)
		if refused || v.listenKey == nil {
			writeListenKeyReply(t, w, refused)
			return
		}
		_, err := fmt.Fprintf(w, `{"listenKey":%q}`, v.listenKey(n))
		assert.NoError(t, err, "Write should not error")
	}
}

// methods returns the methods of the stream requests the venue received, in order
func (v *userDataRetryVenue) methods() []string {
	recorded := v.recorder.recorded()
	methods := make([]string, len(recorded))
	for i := range recorded {
		methods[i] = recorded[i].Method
	}
	return methods
}

// newUserDataRetryExchange returns an exchange whose private connection for product p is set up as Setup sets it up,
// subscribed and flushed through the websocket manager with authenticated websocket use on, and served by v, with failed
// subscriptions tried again after delay
func newUserDataRetryExchange(t *testing.T, p userDataRetryProduct, v *userDataRetryVenue, delay time.Duration) *Exchange {
	t.Helper()
	ex := newTradingTestExchange(t, v.serveListenKeys(t, p.keyPath))
	ex.userDataRetry.delay = delay
	v.recorder.reply = func(req *DerivativesStreamRequest) []byte {
		n := v.streams.Add(1)
		if h := v.heldStreams[n]; h != nil {
			h.hold()
		}
		if v.refuseStream != nil && v.refuseStream(n) {
			return fmt.Appendf(nil, `{"error":{"code":2,"msg":"Invalid request: unknown variant"},"id":%d}`, req.ID)
		}
		return nil
	}
	useMockWebsocket(t, ex, &websocket.ConnectionSetup{
		MessageFilter:         p.filter,
		Connector:             ex.WebsocketDerivativesConnect,
		GenerateSubscriptions: func(ctx context.Context) (subscription.List, error) { return p.generate(ex, ctx) },
		Subscriber:            ex.SubscribeUserData,
		Unsubscriber:          ex.UnsubscribeUserData,
		Handler: func(ctx context.Context, conn websocket.Connection, msg []byte) error {
			return p.handle(ex, ctx, conn, msg)
		},
		ResponseCheckTimeout: ex.Config.WebsocketResponseCheckTimeout,
		ResponseMaxLimit:     ex.Config.WebsocketResponseMaxLimit,
	}, v.recorder.handle)
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	return ex
}

// userDataRetrying reports whether a user data subscription of asset a, or the asset itself, is being tried again
func userDataRetrying(ex *Exchange, a asset.Item) bool {
	ex.userDataRetry.mu.Lock()
	defer ex.userDataRetry.mu.Unlock()
	for key := range ex.userDataRetry.running {
		if s, ok := key.(*subscription.Subscription); key == a || ok && s.Asset == a {
			return true
		}
	}
	return false
}

func TestResubscribeUserData(t *testing.T) {
	t.Parallel()
	// A retry of a refused subscription whose stream is unsubscribed, or is being unsubscribed, by the time the retry's
	// listen key arrives leaves the stream unsubscribed
	for _, tc := range []struct {
		name string
		// held keeps the unsubscription's own listen key request waiting until the retry's request is answered, and
		// equivalent unsubscribes through another subscription to the stream, as a caller holding its own may
		held, equivalent bool
	}{
		{name: "unsubscribed"},
		{name: "being unsubscribed", held: true},
		{name: "unsubscribed through an equivalent subscription", equivalent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			retryRequested, releaseRetry := make(chan struct{}), make(chan struct{})
			unsubscriptionRequested, releaseUnsubscription := make(chan struct{}), make(chan struct{})
			var listenKeys atomic.Int32
			ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				if !assert.Equal(t, "/fapi/v1/listenKey", r.URL.Path, "only listen keys should be requested") {
					return
				}
				var release chan struct{}
				switch listenKeys.Add(1) {
				case 1:
					w.WriteHeader(http.StatusBadRequest)
					_, err := w.Write([]byte(`{"code":-1001,"msg":"Internal error; unable to process your request. Please try again."}`))
					assert.NoError(t, err, "Write should not error")
					return
				case 2:
					close(retryRequested)
					release = releaseRetry
				case 3:
					if tc.held {
						close(unsubscriptionRequested)
						release = releaseUnsubscription
					}
				}
				if release != nil {
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
				}
				_, err := fmt.Fprintf(w, `{"listenKey":%q}`, testListenKey)
				assert.NoError(t, err, "Write should not error")
			})
			ex.userDataRetry.delay = time.Millisecond
			recorder := &streamRequestRecorder{}
			useMockWebsocket(t, ex, &websocket.ConnectionSetup{
				MessageFilter:            usdtmPrivateFilter,
				Connector:                ex.WebsocketDerivativesConnect,
				Handler:                  ex.wsHandleUSDTMarginedFuturesUserData,
				ResponseCheckTimeout:     ex.Config.WebsocketResponseCheckTimeout,
				ResponseMaxLimit:         ex.Config.WebsocketResponseMaxLimit,
				SubscriptionsNotRequired: true,
			}, recorder.handle)
			require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			conn, err := ex.Websocket.GetConnection(usdtmPrivateFilter)
			require.NoError(t, err, "GetConnection must not error")
			failed := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}
			require.ErrorIs(t, ex.SubscribeUserData(t.Context(), conn, subscription.List{failed}), websocket.ErrSubscriptionFailure, "SubscribeUserData must report the refused subscription")
			select {
			case <-retryRequested:
			case <-time.After(30 * time.Second):
				require.FailNow(t, "the retry must request a listen key")
			}
			require.Same(t, failed, ex.Websocket.GetSubscription(failed), "the retry must subscribe the refused subscription, registered during its request")
			unsubscribing := failed
			if tc.equivalent {
				unsubscribing = &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}
			}
			unsubscribed := make(chan error, 1)
			go func() { unsubscribed <- ex.UnsubscribeUserData(t.Context(), conn, subscription.List{unsubscribing}) }()
			waitUnsubscribed := func() {
				t.Helper()
				select {
				case err := <-unsubscribed:
					require.NoError(t, err, "UnsubscribeUserData must not error")
				case <-time.After(30 * time.Second):
					require.FailNow(t, "the unsubscription must return")
				}
			}
			if tc.held {
				select {
				case <-unsubscriptionRequested:
				case <-time.After(30 * time.Second):
					require.FailNow(t, "the unsubscription must request a listen key")
				}
			} else {
				waitUnsubscribed()
			}
			close(releaseRetry)
			require.Eventually(t, func() bool { return !userDataRetrying(ex, asset.USDTMarginedFutures) }, 30*time.Second, time.Millisecond, "the retry must stop")
			if tc.held {
				close(releaseUnsubscription)
				waitUnsubscribed()
			}
			recorded := recorder.recorded()
			methods := make([]string, 0, len(recorded))
			for _, req := range recorded {
				methods = append(methods, req.Method)
			}
			assert.Equal(t, []string{"UNSUBSCRIBE"}, methods, "the retry should not subscribe the stream unsubscribed during its request")
			assert.Nil(t, ex.Websocket.GetSubscription(failed), "the stream should stay unsubscribed")
			assert.Nil(t, conn.Subscriptions().Get(failed), "the retry should not record the stream against its connection")
		})
	}

	// A failed subscription stays registered, and recorded against its connection by the websocket manager, while it is
	// tried again, so a flush keeps the connection up, leaves the stream to the retry and sends nothing
	// requireLive requires conn to be the connected private connection of p's websocket, which a flush shutting it down
	// would have released
	requireLive := func(t *testing.T, ex *Exchange, p userDataRetryProduct, conn websocket.Connection) {
		t.Helper()
		got, err := ex.Websocket.GetConnection(p.filter)
		require.NoError(t, err, "GetConnection must find the private connection")
		require.Same(t, conn, got, "the private connection must be the one subscribed")
		require.True(t, isConnected(conn), "the private connection must stay up")
	}
	// requireSubscribed requires s to be the stream's only registered subscription, subscribed and recorded against conn
	requireSubscribed := func(t *testing.T, ex *Exchange, conn websocket.Connection, s *subscription.Subscription) {
		t.Helper()
		require.Eventually(t, func() bool { return s.State() == subscription.SubscribedState }, 30*time.Second, time.Millisecond, "the stream must be subscribed")
		require.Same(t, s, conn.Subscriptions().Get(s), "the subscription must be recorded against its connection")
		require.Equal(t, subscription.List{s}, ex.Websocket.GetSubscriptions(), "the subscription must be the only one registered")
	}
	// requireQuietFlush requires a flush wanting the stream to send nothing and keep its subscription
	requireQuietFlush := func(t *testing.T, ex *Exchange, v *userDataRetryVenue, s *subscription.Subscription) {
		t.Helper()
		sent := len(v.recorder.recorded())
		require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "a flush wanting the stream must not error")
		assert.Len(t, v.recorder.recorded(), sent, "a flush wanting the stream should send nothing")
		assert.Same(t, s, ex.Websocket.GetSubscription(s), "a flush wanting the stream should keep its subscription")
	}
	const atListenKey, atSubscribe = "listen key request", "SUBSCRIBE"
	for _, p := range userDataRetryProducts {
		for _, initial := range []string{atListenKey, atSubscribe} {
			for _, heldAt := range []string{atListenKey, atSubscribe} {
				for _, refused := range []bool{false, true} {
					outcome := "answered"
					if refused {
						outcome = "refused"
					}
					t.Run(fmt.Sprintf("%s subscription failing at its %s flushed while the retry's %s is held and %s", p.a, initial, heldAt, outcome), func(t *testing.T) {
						t.Parallel()
						// Listen key request 1 and stream request 1, when its key arrives, are the first subscription's; the
						// retry's first attempt makes the next of each, and its second, after a refusal, the one after
						held := newHeldRequest()
						retrySubscribe := int32(1)
						if initial == atSubscribe {
							retrySubscribe = 2
						}
						v := &userDataRetryVenue{
							refuseKey: func(n int32) bool {
								return (n == 1 && initial == atListenKey) || (n == 2 && heldAt == atListenKey && refused)
							},
							refuseStream: func(n int32) bool {
								return (n == 1 && initial == atSubscribe) || (n == retrySubscribe && heldAt == atSubscribe && refused)
							},
						}
						if heldAt == atListenKey {
							v.heldKeys = map[int32]*heldRequest{2: held}
						} else {
							v.heldStreams = map[int32]*heldRequest{retrySubscribe: held}
						}
						ex := newUserDataRetryExchange(t, p, v, time.Millisecond)
						require.ErrorIs(t, ex.Websocket.Connect(t.Context()), websocket.ErrSubscriptionFailure, "Connect must report the failed subscription")
						conn, err := ex.Websocket.GetConnection(p.filter)
						require.NoError(t, err, "GetConnection must not error")
						failed := ex.Websocket.GetSubscription(&subscription.Subscription{Channel: userDataStreamChannel, Asset: p.a})
						require.NotNil(t, failed, "the failed subscription must stay registered")
						require.Same(t, failed, conn.Subscriptions().Get(failed), "the failed subscription must be recorded against its connection")
						waitFor(t, held.entered, "the retry must reach its held request")
						requireQuietFlush(t, ex, v, failed)
						requireLive(t, ex, p, conn)
						close(held.release)
						requireSubscribed(t, ex, conn, failed)
						assert.Eventually(t, func() bool { return !userDataRetrying(ex, p.a) }, 30*time.Second, time.Millisecond, "the retry should end once the stream is subscribed")
						subscribes := 1
						if initial == atSubscribe {
							subscribes++
						}
						if heldAt == atSubscribe && refused {
							subscribes++
						}
						assert.Equal(t, slices.Repeat([]string{"SUBSCRIBE"}, subscribes), v.methods(), "the stream should be subscribed once after the refusals")
						requireQuietFlush(t, ex, v, failed)
						requireLive(t, ex, p, conn)
					})
				}
			}
			t.Run(fmt.Sprintf("%s subscription failing at its %s flushed before the retry's attempt", p.a, initial), func(t *testing.T) {
				t.Parallel()
				v := &userDataRetryVenue{
					refuseKey:    func(n int32) bool { return n == 1 && initial == atListenKey },
					refuseStream: func(n int32) bool { return n == 1 && initial == atSubscribe },
				}
				// The retry waits past the case's end, so its attempt is made here once the flush has run
				ex := newUserDataRetryExchange(t, p, v, time.Hour)
				require.ErrorIs(t, ex.Websocket.Connect(t.Context()), websocket.ErrSubscriptionFailure, "Connect must report the failed subscription")
				conn, err := ex.Websocket.GetConnection(p.filter)
				require.NoError(t, err, "GetConnection must not error")
				failed := ex.Websocket.GetSubscription(&subscription.Subscription{Channel: userDataStreamChannel, Asset: p.a})
				require.NotNil(t, failed, "the failed subscription must stay registered")
				requireQuietFlush(t, ex, v, failed)
				requireLive(t, ex, p, conn)
				require.True(t, userDataRetrying(ex, p.a), "the retry must still be waiting")
				done, err := ex.resubscribeUserData(t.Context(), t.Context(), conn, failed)
				require.NoError(t, err, "the retry's attempt must not error")
				assert.True(t, done, "the retry's attempt should report the stream subscribed")
				requireSubscribed(t, ex, conn, failed)
				requireQuietFlush(t, ex, v, failed)
				requireLive(t, ex, p, conn)
			})
		}

		for _, heldAt := range []string{atListenKey, atSubscribe} {
			t.Run(fmt.Sprintf("%s stream disabled while the retry's %s is held, then enabled", p.a, heldAt), func(t *testing.T) {
				t.Parallel()
				// Listen key request 1 is the first subscription's, 2 the retry's and 3 the unsubscription's
				held := newHeldRequest()
				v := &userDataRetryVenue{refuseKey: func(n int32) bool { return n == 1 }}
				if heldAt == atListenKey {
					v.heldKeys = map[int32]*heldRequest{2: held}
				} else {
					v.heldStreams = map[int32]*heldRequest{1: held}
				}
				ex := newUserDataRetryExchange(t, p, v, time.Millisecond)
				require.ErrorIs(t, ex.Websocket.Connect(t.Context()), websocket.ErrSubscriptionFailure, "Connect must report the failed subscription")
				key := &subscription.Subscription{Channel: userDataStreamChannel, Asset: p.a}
				waitFor(t, held.entered, "the retry must reach its held request")
				require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(p.a, false), "SetAssetEnabled must not error")
				flushed := make(chan error, 1)
				go func() { flushed <- ex.Websocket.FlushChannels(t.Context()) }()
				if heldAt == atListenKey {
					select {
					case err := <-flushed:
						require.NoError(t, err, "the flush of the disabled asset must not error")
					case <-time.After(30 * time.Second):
						require.FailNow(t, "the flush of the disabled asset must return")
					}
					close(held.release)
				} else {
					// The unsubscription's UNSUBSCRIBE waits behind the held SUBSCRIBE, as Binance answers in order
					require.Eventually(t, func() bool { return v.listenKeys.Load() == 3 }, 30*time.Second, time.Millisecond, "the unsubscription must request its listen key")
					close(held.release)
					select {
					case err := <-flushed:
						require.NoError(t, err, "the flush of the disabled asset must not error")
					case <-time.After(30 * time.Second):
						require.FailNow(t, "the flush of the disabled asset must return")
					}
				}
				require.Eventually(t, func() bool { return !userDataRetrying(ex, p.a) }, 30*time.Second, time.Millisecond, "the retry must end")
				assert.Nil(t, ex.Websocket.GetSubscription(key), "the flush of the disabled asset should leave no subscription registered")
				exp := make([]string, 0, 3)
				if heldAt == atSubscribe {
					exp = append(exp, "SUBSCRIBE")
				}
				exp = append(exp, "UNSUBSCRIBE")
				assert.Equal(t, exp, v.methods(), "the retry should not subscribe the stream after its unsubscription")
				require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(p.a, true), "SetAssetEnabled must not error")
				require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "the flush of the enabled asset must not error")
				conn, err := ex.Websocket.GetConnection(p.filter)
				require.NoError(t, err, "GetConnection must find the private connection")
				fresh := ex.Websocket.GetSubscription(key)
				require.NotNil(t, fresh, "the flush of the enabled asset must subscribe the stream afresh")
				requireSubscribed(t, ex, conn, fresh)
				assert.Equal(t, append(exp, "SUBSCRIBE"), v.methods(), "the flush of the enabled asset should subscribe the stream")
			})
		}

		t.Run(p.a.String()+" retry's SUBSCRIBE acknowledged during a flush of the disabled asset", func(t *testing.T) {
			t.Parallel()
			// Listen key request 1 is the first subscription's, 2 the retry's and 3 the unsubscription's; stream request 1
			// is the retry's SUBSCRIBE and 2 the unsubscription's UNSUBSCRIBE
			heldSubscribe, heldUnsubscribe := newHeldRequest(), newHeldRequest()
			v := &userDataRetryVenue{
				refuseKey:   func(n int32) bool { return n == 1 },
				heldStreams: map[int32]*heldRequest{1: heldSubscribe, 2: heldUnsubscribe},
			}
			ex := newUserDataRetryExchange(t, p, v, time.Millisecond)
			ex.userDataRetry.keepalive = 20 * time.Millisecond
			require.ErrorIs(t, ex.Websocket.Connect(t.Context()), websocket.ErrSubscriptionFailure, "Connect must report the failed subscription")
			key := &subscription.Subscription{Channel: userDataStreamChannel, Asset: p.a}
			failed := ex.Websocket.GetSubscription(key)
			require.NotNil(t, failed, "the failed subscription must stay registered")
			waitFor(t, heldSubscribe.entered, "the retry must send its SUBSCRIBE")
			require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(p.a, false), "SetAssetEnabled must not error")
			flushed := make(chan error, 1)
			go func() { flushed <- ex.Websocket.FlushChannels(t.Context()) }()
			require.Eventually(t, func() bool { return v.listenKeys.Load() == 3 }, 30*time.Second, time.Millisecond, "the unsubscription must request its listen key")
			close(heldSubscribe.release)
			require.Eventually(t, func() bool { return !userDataRetrying(ex, p.a) }, 30*time.Second, time.Millisecond, "the retry must end on the acknowledgement")
			waitFor(t, heldUnsubscribe.entered, "the unsubscription must send its UNSUBSCRIBE")
			assert.Never(t, func() bool { return v.keepalives.Load() != 0 }, 200*time.Millisecond, time.Millisecond, "the subscription being unsubscribed should not be kept alive")
			assert.NotEqual(t, subscription.SubscribedState, failed.State(), "the subscription being unsubscribed should not be marked subscribed")
			close(heldUnsubscribe.release)
			select {
			case err := <-flushed:
				require.NoError(t, err, "the flush of the disabled asset must not error")
			case <-time.After(30 * time.Second):
				require.FailNow(t, "the flush of the disabled asset must return")
			}
			assert.Nil(t, ex.Websocket.GetSubscription(key), "the flush should leave no subscription registered")
			assert.Never(t, func() bool { return v.keepalives.Load() != 0 }, 200*time.Millisecond, time.Millisecond, "the retired subscription should send no keepalive")
		})

		t.Run(p.a.String()+" retry failing late after the manager replaced its subscription", func(t *testing.T) {
			t.Parallel()
			// Listen key request 1 is the first subscription's, 2 the retry's, 3 the unsubscription's and 4 the replacement's
			held := newHeldRequest()
			v := &userDataRetryVenue{
				refuseKey: func(n int32) bool { return n == 1 || n == 2 },
				heldKeys:  map[int32]*heldRequest{2: held},
			}
			ex := newUserDataRetryExchange(t, p, v, time.Millisecond)
			require.ErrorIs(t, ex.Websocket.Connect(t.Context()), websocket.ErrSubscriptionFailure, "Connect must report the failed subscription")
			conn, err := ex.Websocket.GetConnection(p.filter)
			require.NoError(t, err, "GetConnection must not error")
			key := &subscription.Subscription{Channel: userDataStreamChannel, Asset: p.a}
			failed := ex.Websocket.GetSubscription(key)
			require.NotNil(t, failed, "the failed subscription must stay registered")
			waitFor(t, held.entered, "the retry must request its listen key")
			require.NoError(t, ex.Websocket.UnsubscribeChannels(t.Context(), conn, subscription.List{failed}), "UnsubscribeChannels must not error")
			replacement := &subscription.Subscription{Channel: userDataStreamChannel, Asset: p.a, Authenticated: true}
			require.NoError(t, ex.Websocket.SubscribeToChannels(t.Context(), conn, subscription.List{replacement}), "SubscribeToChannels must not error")
			close(held.release)
			require.Eventually(t, func() bool { return !userDataRetrying(ex, p.a) }, 30*time.Second, time.Millisecond, "the retry must end once its subscription is replaced")
			assert.Equal(t, []string{"UNSUBSCRIBE", "SUBSCRIBE"}, v.methods(), "only the replacement should subscribe the stream")
			assert.Equal(t, subscription.List{replacement}, ex.Websocket.GetSubscriptions(), "the replacement should stay the only subscription registered")
			assert.Equal(t, subscription.SubscribedState, replacement.State(), "the replacement should stay subscribed")
			assert.Same(t, replacement, conn.Subscriptions().Get(key), "the connection should record the replacement alone")
			requireQuietFlush(t, ex, v, replacement)
			requireLive(t, ex, p, conn)
		})

		t.Run(p.a.String()+" stream subscribed through the manager while the retry waits", func(t *testing.T) {
			t.Parallel()
			v := &userDataRetryVenue{refuseKey: func(n int32) bool { return n == 1 }}
			// The retry waits past the case's end
			ex := newUserDataRetryExchange(t, p, v, time.Hour)
			require.ErrorIs(t, ex.Websocket.Connect(t.Context()), websocket.ErrSubscriptionFailure, "Connect must report the failed subscription")
			conn, err := ex.Websocket.GetConnection(p.filter)
			require.NoError(t, err, "GetConnection must not error")
			failed := ex.Websocket.GetSubscription(&subscription.Subscription{Channel: userDataStreamChannel, Asset: p.a})
			require.NotNil(t, failed, "the failed subscription must stay registered")
			other := &subscription.Subscription{Channel: userDataStreamChannel, Asset: p.a, Authenticated: true}
			assert.ErrorIs(t, ex.Websocket.SubscribeToChannels(t.Context(), conn, subscription.List{other}), subscription.ErrDuplicate, "SubscribeToChannels should refuse a second subscription to the stream being tried again")
			assert.Empty(t, v.methods(), "the refused subscription should send nothing")
			requireQuietFlush(t, ex, v, failed)
			requireLive(t, ex, p, conn)
			require.NoError(t, ex.Websocket.ResubscribeToChannel(t.Context(), conn, failed), "ResubscribeToChannel must subscribe the stream being tried again")
			requireSubscribed(t, ex, conn, failed)
			assert.Equal(t, []string{"UNSUBSCRIBE", "SUBSCRIBE"}, v.methods(), "the resubscription should subscribe the stream")
			requireQuietFlush(t, ex, v, failed)
			requireLive(t, ex, p, conn)
			done, err := ex.resubscribeUserData(t.Context(), t.Context(), conn, failed)
			require.NoError(t, err, "the retry's next attempt must not error")
			assert.True(t, done, "the retry's next attempt should find the stream subscribed")
			assert.Len(t, v.methods(), 2, "the retry's next attempt should send nothing")
		})

		t.Run(p.a.String()+" resubscription failing at its listen key request", func(t *testing.T) {
			t.Parallel()
			// Listen key request 1 is the first subscription's, 2 the resubscription's unsubscription's, 3 its subscription's
			// and 4 the retry's
			v := &userDataRetryVenue{refuseKey: func(n int32) bool { return n == 3 }}
			ex := newUserDataRetryExchange(t, p, v, time.Millisecond)
			require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
			conn, err := ex.Websocket.GetConnection(p.filter)
			require.NoError(t, err, "GetConnection must not error")
			s := ex.Websocket.GetSubscription(&subscription.Subscription{Channel: userDataStreamChannel, Asset: p.a})
			require.NotNil(t, s, "connecting must subscribe the stream")
			require.ErrorIs(t, ex.Websocket.ResubscribeToChannel(t.Context(), conn, s), websocket.ErrSubscriptionFailure, "ResubscribeToChannel must report the failed subscription")
			requireSubscribed(t, ex, conn, s)
			assert.Eventually(t, func() bool { return !userDataRetrying(ex, p.a) }, 30*time.Second, time.Millisecond, "the retry should end once the stream is subscribed")
			assert.Equal(t, []string{"SUBSCRIBE", "UNSUBSCRIBE", "SUBSCRIBE"}, v.methods(), "the retry should subscribe the stream again without a flush")
			assert.Empty(t, relayedPayloads(ex), "the retry that subscribed the stream should report nothing")
			requireQuietFlush(t, ex, v, s)
			requireLive(t, ex, p, conn)
		})

		t.Run(p.a.String()+" stream failing through the manager's own subscription call, then subscribed by the retry", func(t *testing.T) {
			t.Parallel()
			// Listen key request 1 is the first subscription's, 2 the failed unsubscription's, 3 the manager's subscription's
			// and 4 the retry's
			v := &userDataRetryVenue{refuseKey: func(n int32) bool { return n == 2 || n == 3 }}
			ex := newUserDataRetryExchange(t, p, v, time.Millisecond)
			require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
			conn, err := ex.Websocket.GetConnection(p.filter)
			require.NoError(t, err, "GetConnection must not error")
			// The failed unsubscription ends the subscription, leaving the connection up and recording nothing
			require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(p.a, false), "SetAssetEnabled must not error")
			require.ErrorIs(t, ex.Websocket.FlushChannels(t.Context()), websocket.ErrSubscriptionFailure, "the flush must report the failed unsubscription")
			require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(p.a, true), "SetAssetEnabled must not error")
			s := &subscription.Subscription{Channel: userDataStreamChannel, Asset: p.a, Authenticated: true}
			require.ErrorIs(t, ex.Websocket.SubscribeToChannels(t.Context(), conn, subscription.List{s}), websocket.ErrSubscriptionFailure, "SubscribeToChannels must report the failed subscription")
			requireSubscribed(t, ex, conn, s)
			requireQuietFlush(t, ex, v, s)
			requireLive(t, ex, p, conn)
			assert.Equal(t, []string{"SUBSCRIBE", "SUBSCRIBE"}, v.methods(), "the stream should be subscribed when connecting and by the retry")
		})

		t.Run(p.a.String()+" subscription failing while its stream's retry runs on the connection", func(t *testing.T) {
			t.Parallel()
			// Listen key request 1 is the first subscription's, 2 the retry's, 3 the failed unsubscription's, 4 the next
			// subscription's and 5 the retry's attempt at that one
			held := newHeldRequest()
			v := &userDataRetryVenue{
				refuseKey: func(n int32) bool { return n == 1 || n == 3 || n == 4 },
				heldKeys:  map[int32]*heldRequest{2: held},
			}
			ex := newUserDataRetryExchange(t, p, v, time.Millisecond)
			require.ErrorIs(t, ex.Websocket.Connect(t.Context()), websocket.ErrSubscriptionFailure, "Connect must report the failed subscription")
			conn, err := ex.Websocket.GetConnection(p.filter)
			require.NoError(t, err, "GetConnection must not error")
			key := &subscription.Subscription{Channel: userDataStreamChannel, Asset: p.a}
			waitFor(t, held.entered, "the retry must request its listen key")
			// The failed unsubscription ends the subscription but leaves the connection, which the flush then keeps
			require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(p.a, false), "SetAssetEnabled must not error")
			require.ErrorIs(t, ex.Websocket.FlushChannels(t.Context()), websocket.ErrSubscriptionFailure, "the flush must report the failed unsubscription")
			require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(p.a, true), "SetAssetEnabled must not error")
			require.ErrorIs(t, ex.Websocket.FlushChannels(t.Context()), websocket.ErrSubscriptionFailure, "the flush must report the failed subscription")
			next := ex.Websocket.GetSubscription(key)
			require.NotNil(t, next, "the subscription that failed must stay registered")
			close(held.release)
			requireSubscribed(t, ex, conn, next)
			assert.Eventually(t, func() bool { return !userDataRetrying(ex, p.a) }, 30*time.Second, time.Millisecond, "the retry should end once the stream is subscribed")
			assert.Equal(t, []string{"SUBSCRIBE"}, v.methods(), "the retry should subscribe the stream once")
			requireLive(t, ex, p, conn)
		})
	}
}

func TestSubscribeUserDataKeptAlive(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// unsubscribe unsubscribes the stream while the subscription's listen key request waits, held keeps the
		// unsubscription's own listen key request waiting until the subscription has returned, and equivalent unsubscribes
		// through another subscription to the same stream, as a caller holding its own may
		unsubscribe, held, equivalent bool
	}{
		{name: "subscribes and keeps the listen key alive after its context ends"},
		{name: "an unsubscription during the listen key request is not undone", unsubscribe: true},
		{name: "an unsubscription under way when the listen key arrives is not undone", unsubscribe: true, held: true},
		{name: "an unsubscription through an equivalent subscription during the listen key request is not undone", unsubscribe: true, equivalent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			subscriptionRequested, releaseSubscription := make(chan struct{}), make(chan struct{})
			unsubscriptionRequested, releaseUnsubscription := make(chan struct{}), make(chan struct{})
			// Keepalives wait for the subscription's context to end, and those after the fourth for the case to end, so the
			// test server's request allowance holds however long the case is held up
			subscriptionEnded := make(chan struct{})
			var listenKeys, keepalives atomic.Int32
			ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				if !assert.Equal(t, "/fapi/v1/listenKey", r.URL.Path, "only listen keys should be requested") {
					return
				}
				var release chan struct{}
				if r.Method == http.MethodPut {
					select {
					case <-subscriptionEnded:
					case <-r.Context().Done():
						return
					}
					if keepalives.Add(1) > 4 {
						<-r.Context().Done()
						return
					}
				} else {
					switch listenKeys.Add(1) {
					case 1:
						close(subscriptionRequested)
						release = releaseSubscription
					case 2:
						if tc.held {
							close(unsubscriptionRequested)
							release = releaseUnsubscription
						}
					}
				}
				if release != nil {
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
				}
				_, err := fmt.Fprintf(w, `{"listenKey":%q}`, testListenKey)
				assert.NoError(t, err, "Write should not error")
			})
			ex.userDataRetry.keepalive = 20 * time.Millisecond
			recorder := &streamRequestRecorder{}
			useMockWebsocket(t, ex, &websocket.ConnectionSetup{
				MessageFilter:            usdtmPrivateFilter,
				Connector:                ex.WebsocketDerivativesConnect,
				Handler:                  ex.wsHandleUSDTMarginedFuturesUserData,
				ResponseCheckTimeout:     ex.Config.WebsocketResponseCheckTimeout,
				ResponseMaxLimit:         ex.Config.WebsocketResponseMaxLimit,
				SubscriptionsNotRequired: true,
			}, recorder.handle)
			require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			conn, err := ex.Websocket.GetConnection(usdtmPrivateFilter)
			require.NoError(t, err, "GetConnection must not error")
			s := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}
			// The subscription is made under a context that ends once it returns, as a retry's attempt is, and its listen key
			// is kept alive under one that ends with the case
			subscribeCtx, endSubscription := context.WithCancel(t.Context())
			defer endSubscription()
			keepAliveCtx, endKeepalives := context.WithCancel(t.Context())
			defer endKeepalives()
			subscribed := make(chan error, 1)
			go func() { subscribed <- ex.subscribeUserDataKeptAlive(subscribeCtx, keepAliveCtx, conn, s) }()
			select {
			case <-subscriptionRequested:
			case <-time.After(30 * time.Second):
				require.FailNow(t, "the subscription must request a listen key")
			}
			unsubscribed := make(chan error, 1)
			waitUnsubscribed := func() {
				t.Helper()
				select {
				case err := <-unsubscribed:
					require.NoError(t, err, "UnsubscribeUserData must not error")
				case <-time.After(30 * time.Second):
					require.FailNow(t, "the unsubscription must return")
				}
			}
			if tc.unsubscribe {
				unsubscribing := s
				if tc.equivalent {
					unsubscribing = &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}
				}
				go func() { unsubscribed <- ex.UnsubscribeUserData(t.Context(), conn, subscription.List{unsubscribing}) }()
				if tc.held {
					select {
					case <-unsubscriptionRequested:
					case <-time.After(30 * time.Second):
						require.FailNow(t, "the unsubscription must request a listen key")
					}
				} else {
					waitUnsubscribed()
				}
			}
			close(releaseSubscription)
			select {
			case err := <-subscribed:
				require.NoError(t, err, "subscribeUserDataKeptAlive must not error")
			case <-time.After(30 * time.Second):
				require.FailNow(t, "the subscription must return")
			}
			endSubscription()
			close(subscriptionEnded)
			if tc.held {
				close(releaseUnsubscription)
				waitUnsubscribed()
			}
			recorded := recorder.recorded()
			methods := make([]string, 0, len(recorded))
			for _, req := range recorded {
				methods = append(methods, req.Method)
			}
			if !tc.unsubscribe {
				assert.Equal(t, []string{"SUBSCRIBE"}, methods, "the subscription should subscribe the listen key")
				assert.Equal(t, subscription.SubscribedState, s.State(), "the stream should be subscribed")
				assert.Eventually(t, func() bool { return keepalives.Load() >= 4 }, 30*time.Second, time.Millisecond, "the listen key should be kept alive after the subscription's context ends")
				return
			}
			assert.Equal(t, []string{"UNSUBSCRIBE"}, methods, "the subscription should not subscribe the stream unsubscribed during its listen key request")
			assert.False(t, isSubscribedUserDataStream(s), "the stream should not be subscribed")
			if !tc.equivalent {
				assert.Equal(t, subscription.UnsubscribedState, s.State(), "the stream should stay unsubscribed")
			}
			assert.Nil(t, ex.Websocket.GetSubscription(s), "the stream should not be stored")
		})
	}

	for _, tc := range []struct {
		name string
		// failed has the unsubscription fail its listen key request, which ends the subscription as a completed one does,
		// underWay leaves the subscription unsubscribing and registered, as an unsubscription still waiting on its request
		// does, unregistered then removes it through an equivalent subscription, and replaced registers another
		// subscription to the stream before the subscription is subscribed again
		failed, underWay, unregistered, replaced bool
		methods                                  []string
	}{
		{name: "subscribes afresh a subscription unsubscribed before", methods: []string{"SUBSCRIBE", "UNSUBSCRIBE", "SUBSCRIBE"}},
		{name: "subscribes afresh a subscription a failed unsubscription ended", failed: true, methods: []string{"SUBSCRIBE", "SUBSCRIBE"}},
		{name: "subscribes afresh a subscription left unsubscribing and no longer registered", underWay: true, unregistered: true, methods: []string{"SUBSCRIBE", "SUBSCRIBE"}},
		{name: "refuses a subscription still registered while its unsubscription is under way", underWay: true, methods: []string{"SUBSCRIBE"}},
		{name: "refuses a subscription left unsubscribing that another has replaced and lets it unsubscribe the replacement", underWay: true, unregistered: true, replaced: true, methods: []string{"SUBSCRIBE", "SUBSCRIBE", "UNSUBSCRIBE"}},
		{name: "refuses a subscription another has replaced and lets it unsubscribe the replacement", failed: true, replaced: true, methods: []string{"SUBSCRIBE", "SUBSCRIBE", "UNSUBSCRIBE"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var listenKeys atomic.Int32
			ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				if !assert.Equal(t, "/fapi/v1/listenKey", r.URL.Path, "only listen keys should be requested") {
					return
				}
				// The second listen key request is the unsubscription's
				writeListenKeyReply(t, w, tc.failed && listenKeys.Add(1) == 2)
			})
			recorder := &streamRequestRecorder{}
			useMockWebsocket(t, ex, &websocket.ConnectionSetup{
				MessageFilter:            usdtmPrivateFilter,
				Connector:                ex.WebsocketDerivativesConnect,
				Handler:                  ex.wsHandleUSDTMarginedFuturesUserData,
				ResponseCheckTimeout:     ex.Config.WebsocketResponseCheckTimeout,
				ResponseMaxLimit:         ex.Config.WebsocketResponseMaxLimit,
				SubscriptionsNotRequired: true,
			}, recorder.handle)
			require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
			conn, err := ex.Websocket.GetConnection(usdtmPrivateFilter)
			require.NoError(t, err, "GetConnection must not error")
			s := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}
			require.NoError(t, ex.subscribeUserDataKeptAlive(t.Context(), t.Context(), conn, s), "subscribeUserDataKeptAlive must not error")
			switch {
			case tc.underWay:
				require.NoError(t, s.SetState(subscription.UnsubscribingState), "SetState must not error")
				if tc.unregistered {
					equivalent := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}
					require.NoError(t, ex.Websocket.RemoveSubscriptions(conn, equivalent), "RemoveSubscriptions must not error for the equivalent subscription")
					require.Nil(t, ex.Websocket.GetSubscription(s), "the equivalent subscription's removal must remove the stream")
				}
			case tc.failed:
				require.Error(t, ex.UnsubscribeUserData(t.Context(), conn, subscription.List{s}), "UnsubscribeUserData must report its failed request")
				require.Equal(t, subscription.UnsubscribedState, s.State(), "the failed unsubscription must end the stream")
				require.Nil(t, ex.Websocket.GetSubscription(s), "the failed unsubscription must remove the stream")
			default:
				require.NoError(t, ex.UnsubscribeUserData(t.Context(), conn, subscription.List{s}), "UnsubscribeUserData must not error")
				require.Equal(t, subscription.UnsubscribedState, s.State(), "the stream must be unsubscribed")
			}
			if tc.replaced {
				replacement := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}
				require.NoError(t, ex.subscribeUserDataKeptAlive(t.Context(), t.Context(), conn, replacement), "subscribeUserDataKeptAlive must not error for the replacement")
			}
			err = ex.subscribeUserDataKeptAlive(t.Context(), t.Context(), conn, s)
			if tc.replaced {
				assert.ErrorIs(t, err, subscription.ErrDuplicate, "subscribeUserDataKeptAlive should refuse a subscription another has replaced")
				require.NoError(t, ex.UnsubscribeUserData(t.Context(), conn, subscription.List{s}), "UnsubscribeUserData must not error for the replaced subscription")
				assert.Nil(t, ex.Websocket.GetSubscription(s), "unsubscribing through the replaced subscription should remove its replacement")
			}
			recorded := recorder.recorded()
			methods := make([]string, 0, len(recorded))
			for _, req := range recorded {
				methods = append(methods, req.Method)
			}
			switch {
			case tc.replaced:
				assert.Equal(t, tc.methods, methods, "only the replacement should be subscribed and then unsubscribed")
			case tc.underWay && !tc.unregistered:
				assert.ErrorIs(t, err, subscription.ErrDuplicate, "subscribeUserDataKeptAlive should refuse a subscription still registered")
				assert.Equal(t, tc.methods, methods, "the refused subscription should send nothing")
				assert.Equal(t, subscription.UnsubscribingState, s.State(), "the refused subscription should keep its state")
			default:
				require.NoError(t, err, "subscribeUserDataKeptAlive must not error for the subscription no longer registered")
				assert.Equal(t, tc.methods, methods, "the subscription no longer registered should be subscribed again")
				assert.Equal(t, subscription.SubscribedState, s.State(), "the stream should be subscribed again")
				assert.Same(t, s, ex.Websocket.GetSubscription(s), "the stream should be stored again")
			}
		})
	}

	// heldListenKeys returns an exchange whose listen key request numbered heldRequest is answered only once release is
	// closed, and the others at once
	heldListenKeys := func(t *testing.T, heldRequest int32) (ex *Exchange, conn websocket.Connection, recorder *streamRequestRecorder, entered, release chan struct{}) {
		t.Helper()
		entered, release = make(chan struct{}), make(chan struct{})
		var listenKeys atomic.Int32
		ex = newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			if !assert.Equal(t, "/fapi/v1/listenKey", r.URL.Path, "only listen keys should be requested") {
				return
			}
			if listenKeys.Add(1) == heldRequest {
				close(entered)
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			writeListenKeyReply(t, w, false)
		})
		recorder = &streamRequestRecorder{}
		useMockWebsocket(t, ex, &websocket.ConnectionSetup{
			MessageFilter:            usdtmPrivateFilter,
			Connector:                ex.WebsocketDerivativesConnect,
			Handler:                  ex.wsHandleUSDTMarginedFuturesUserData,
			ResponseCheckTimeout:     ex.Config.WebsocketResponseCheckTimeout,
			ResponseMaxLimit:         ex.Config.WebsocketResponseMaxLimit,
			SubscriptionsNotRequired: true,
		}, recorder.handle)
		require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
		var err error
		conn, err = ex.Websocket.GetConnection(usdtmPrivateFilter)
		require.NoError(t, err, "GetConnection must not error")
		return ex, conn, recorder, entered, release
	}
	requestMethods := func(recorder *streamRequestRecorder) []string {
		recorded := recorder.recorded()
		methods := make([]string, 0, len(recorded))
		for _, req := range recorded {
			methods = append(methods, req.Method)
		}
		return methods
	}
	waitResult := func(t *testing.T, c <-chan error, msg string) error {
		t.Helper()
		select {
		case err := <-c:
			return err
		case <-time.After(30 * time.Second):
			require.FailNow(t, msg)
			return nil
		}
	}

	t.Run("a subscription replaced during its listen key request leaves the stream to its replacement", func(t *testing.T) {
		t.Parallel()
		ex, conn, recorder, entered, release := heldListenKeys(t, 1)
		s := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}
		subscribed := make(chan error, 1)
		go func() { subscribed <- ex.subscribeUserDataKeptAlive(t.Context(), t.Context(), conn, s) }()
		waitFor(t, entered, "the subscription must request a listen key")
		equivalent := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}
		require.NoError(t, ex.UnsubscribeUserData(t.Context(), conn, subscription.List{equivalent}), "UnsubscribeUserData must not error")
		replacement := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}
		require.NoError(t, ex.subscribeUserDataKeptAlive(t.Context(), t.Context(), conn, replacement), "subscribeUserDataKeptAlive must not error for the replacement")
		close(release)
		require.NoError(t, waitResult(t, subscribed, "the subscription must return"), "subscribeUserDataKeptAlive must not error")
		assert.Equal(t, []string{"UNSUBSCRIBE", "SUBSCRIBE"}, requestMethods(recorder), "only the replacement should subscribe the stream")
		assert.Same(t, replacement, ex.Websocket.GetSubscription(s), "the replacement should stay registered")
	})

	t.Run("a renewal during a fresh subscription's listen key request leaves the subscription to it", func(t *testing.T) {
		t.Parallel()
		// The second subscription's listen key request is the third
		ex, conn, recorder, entered, release := heldListenKeys(t, 3)
		s := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}
		require.NoError(t, ex.subscribeUserDataKeptAlive(t.Context(), t.Context(), conn, s), "subscribeUserDataKeptAlive must not error")
		require.NoError(t, ex.UnsubscribeUserData(t.Context(), conn, subscription.List{s}), "UnsubscribeUserData must not error")
		subscribed := make(chan error, 1)
		go func() { subscribed <- ex.subscribeUserDataKeptAlive(t.Context(), t.Context(), conn, s) }()
		waitFor(t, entered, "the fresh subscription must request a listen key")
		ex.renewUserDataStream(t.Context(), conn, asset.USDTMarginedFutures, errListenKeyExpired)
		assert.Equal(t, []string{"SUBSCRIBE", "UNSUBSCRIBE"}, requestMethods(recorder), "the renewal should not subscribe a stream being subscribed afresh")
		close(release)
		require.NoError(t, waitResult(t, subscribed, "the fresh subscription must return"), "subscribeUserDataKeptAlive must not error for the fresh subscription")
		assert.Equal(t, []string{"SUBSCRIBE", "UNSUBSCRIBE", "SUBSCRIBE"}, requestMethods(recorder), "the fresh subscription should subscribe the stream")
	})

	for _, a := range []asset.Item{asset.USDTMarginedFutures, asset.CoinMarginedFutures, asset.Options} {
		for _, tc := range []struct {
			name string
			// unsubscriptionFails fails the unsubscription's listen key request, which ends the subscription as a
			// completed unsubscription does
			unsubscriptionFails bool
			methods             []string
		}{
			{name: "a failed listen key request after a failed unsubscription leaves the stream to a fresh subscription", unsubscriptionFails: true, methods: []string{"SUBSCRIBE"}},
			{name: "a failed listen key request after an unsubscription leaves the stream to a fresh subscription", methods: []string{"UNSUBSCRIBE", "SUBSCRIBE"}},
		} {
			t.Run(a.String()+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				entered, release := make(chan struct{}), make(chan struct{})
				var listenKeys atomic.Int32
				ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					if !assert.Contains(t, []string{"/fapi/v1/listenKey", "/dapi/v1/listenKey", "/eapi/v1/listenKey"}, r.URL.Path, "only listen keys should be requested") {
						return
					}
					// The subscription's listen key request is the first, and fails once the fresh subscription is made; the
					// unsubscription's is the second
					switch listenKeys.Add(1) {
					case 1:
						close(entered)
						select {
						case <-release:
						case <-r.Context().Done():
							return
						}
						writeListenKeyReply(t, w, true)
					case 2:
						writeListenKeyReply(t, w, tc.unsubscriptionFails)
					default:
						writeListenKeyReply(t, w, false)
					}
				})
				recorder := &streamRequestRecorder{}
				useMockWebsocket(t, ex, &websocket.ConnectionSetup{
					MessageFilter:            usdtmPrivateFilter,
					Connector:                ex.WebsocketDerivativesConnect,
					Handler:                  ex.wsHandleUSDTMarginedFuturesUserData,
					ResponseCheckTimeout:     ex.Config.WebsocketResponseCheckTimeout,
					ResponseMaxLimit:         ex.Config.WebsocketResponseMaxLimit,
					SubscriptionsNotRequired: true,
				}, recorder.handle)
				require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
				conn, err := ex.Websocket.GetConnection(usdtmPrivateFilter)
				require.NoError(t, err, "GetConnection must not error")
				s := &subscription.Subscription{Channel: userDataStreamChannel, Asset: a, Authenticated: true}
				subscribed := make(chan error, 1)
				go func() { subscribed <- ex.subscribeUserDataKeptAlive(t.Context(), t.Context(), conn, s) }()
				waitFor(t, entered, "the subscription must request a listen key")
				err = ex.UnsubscribeUserData(t.Context(), conn, subscription.List{s})
				if tc.unsubscriptionFails {
					require.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "UnsubscribeUserData must report its failed listen key request")
				} else {
					require.NoError(t, err, "UnsubscribeUserData must not error")
				}
				fresh := &subscription.Subscription{Channel: userDataStreamChannel, Asset: a, Authenticated: true}
				require.NoError(t, ex.subscribeUserDataKeptAlive(t.Context(), t.Context(), conn, fresh), "subscribeUserDataKeptAlive must not error for the fresh subscription")
				close(release)
				require.ErrorIs(t, waitResult(t, subscribed, "the subscription must return"), websocket.ErrSubscriptionFailure, "the subscription must report its failed listen key request")
				assert.Same(t, fresh, ex.Websocket.GetSubscription(s), "the fresh subscription should stay registered")
				assert.Equal(t, subscription.SubscribedState, fresh.State(), "the fresh subscription should stay subscribed")
				assert.Equal(t, tc.methods, requestMethods(recorder), "only the fresh subscription should subscribe the stream")
			})
		}
	}
}

// newUserDataVenueConnection returns an exchange connected, without subscriptions, to a USDⓈ-M private connection served
// by v, and that connection
func newUserDataVenueConnection(t *testing.T, v *userDataRetryVenue) (*Exchange, websocket.Connection) {
	t.Helper()
	ex := newTradingTestExchange(t, v.serveListenKeys(t, "/fapi/v1/listenKey"))
	v.recorder.reply = func(req *DerivativesStreamRequest) []byte {
		n := v.streams.Add(1)
		if h := v.heldStreams[n]; h != nil {
			h.hold()
		}
		if v.refuseStream != nil && v.refuseStream(n) {
			return fmt.Appendf(nil, `{"error":{"code":2,"msg":"Invalid request: unknown variant"},"id":%d}`, req.ID)
		}
		return nil
	}
	useMockWebsocket(t, ex, &websocket.ConnectionSetup{
		MessageFilter:            usdtmPrivateFilter,
		Connector:                ex.WebsocketDerivativesConnect,
		Handler:                  ex.wsHandleUSDTMarginedFuturesUserData,
		ResponseCheckTimeout:     ex.Config.WebsocketResponseCheckTimeout,
		ResponseMaxLimit:         ex.Config.WebsocketResponseMaxLimit,
		SubscriptionsNotRequired: true,
	}, v.recorder.handle)
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	conn, err := ex.Websocket.GetConnection(usdtmPrivateFilter)
	require.NoError(t, err, "GetConnection must not error")
	return ex, conn
}

func TestSubscribeListenKey(t *testing.T) {
	t.Parallel()
	register := func(t *testing.T, ex *Exchange, conn websocket.Connection) *subscription.Subscription {
		t.Helper()
		s := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}
		require.NoError(t, ex.Websocket.AddSubscriptions(conn, s), "AddSubscriptions must not error")
		return s
	}

	t.Run("subscribes a registered subscription and keeps its listen key alive", func(t *testing.T) {
		t.Parallel()
		v := &userDataRetryVenue{}
		ex, conn := newUserDataVenueConnection(t, v)
		ex.userDataRetry.keepalive = 20 * time.Millisecond
		s := register(t, ex, conn)
		keepAliveCtx, endKeepalives := context.WithCancel(t.Context())
		defer endKeepalives()
		require.NoError(t, ex.subscribeListenKey(t.Context(), keepAliveCtx, conn, s), "subscribeListenKey must not error")
		assert.Equal(t, subscription.SubscribedState, s.State(), "the subscription should be marked subscribed")
		assert.Equal(t, []string{"SUBSCRIBE"}, v.methods(), "the listen key should be subscribed")
		assert.Eventually(t, func() bool { return v.keepalives.Load() > 0 }, 30*time.Second, time.Millisecond, "the listen key should be kept alive")
	})

	t.Run("answers an expiry awaiting a ListenKeyRenewed once subscribed", func(t *testing.T) {
		t.Parallel()
		v := &userDataRetryVenue{}
		ex, conn := newUserDataVenueConnection(t, v)
		awaitListenKeyExpiry(t, ex)
		s := register(t, ex, conn)
		require.NoError(t, ex.subscribeListenKey(t.Context(), t.Context(), conn, s), "subscribeListenKey must not error")
		requests := v.recorder.recorded()
		require.Len(t, requests, 1, "the subscription must send one stream request")
		assert.Equal(t, DerivativesStreamRequest{Method: "SUBSCRIBE", Params: []any{testListenKey}, ID: requests[0].ID}, requests[0], "the subscription should subscribe the listen key")
		assert.Equal(t, []any{ListenKeyRenewed{Asset: asset.USDTMarginedFutures, ExpiredListenKey: "expired"}}, relayedPayloads(ex), "the subscription should answer the awaiting expiry once")
		assert.Empty(t, awaitingListenKeys(&ex.listenKeyExpiries, asset.USDTMarginedFutures), "the answered expiry should no longer await a ListenKeyRenewed")
	})

	for _, tc := range []struct {
		name string
		// expired is the listen key of the expiry recorded during the subscription's listen key request, which
		// Binance returned before it
		expired  string
		relayed  []any
		awaiting []string
	}{
		{name: "answers an expiry of the key it replaces recorded during its request", expired: "expired", relayed: []any{ListenKeyRenewed{Asset: asset.USDTMarginedFutures, ExpiredListenKey: "expired"}}},
		{name: "leaves an expiry of the key it subscribes recorded during its request awaiting", expired: testListenKey, awaiting: []string{testListenKey}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			held := newHeldRequest()
			v := &userDataRetryVenue{heldKeys: map[int32]*heldRequest{1: held}}
			ex, conn := newUserDataVenueConnection(t, v)
			returnListenKey(t, ex, asset.USDTMarginedFutures, tc.expired)
			s := register(t, ex, conn)
			subscribed := make(chan error, 1)
			go func() { subscribed <- ex.subscribeListenKey(t.Context(), t.Context(), conn, s) }()
			waitFor(t, held.entered, "the subscription must request its listen key")
			ex.listenKeyExpiries.add(asset.USDTMarginedFutures, tc.expired)
			close(held.release)
			receiveNoError(t, subscribed, "subscribeListenKey must not error")
			assert.Equal(t, []string{"SUBSCRIBE"}, v.methods(), "the listen key should be subscribed")
			assert.Equal(t, tc.relayed, relayedPayloads(ex), "the subscription should answer only an expiry its key replaces")
			assert.Equal(t, tc.awaiting, awaitingListenKeys(&ex.listenKeyExpiries, asset.USDTMarginedFutures), "an expiry of the key subscribed should await a replacement")
		})
	}

	for _, tc := range []struct {
		name      string
		refuseKey bool
	}{
		{name: "leaves a subscription whose listen key request is refused registered", refuseKey: true},
		{name: "leaves a subscription whose SUBSCRIBE is refused registered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := &userDataRetryVenue{
				refuseKey:    func(int32) bool { return tc.refuseKey },
				refuseStream: func(int32) bool { return !tc.refuseKey },
			}
			ex, conn := newUserDataVenueConnection(t, v)
			awaitListenKeyExpiry(t, ex)
			s := register(t, ex, conn)
			assert.ErrorIs(t, ex.subscribeListenKey(t.Context(), t.Context(), conn, s), websocket.ErrSubscriptionFailure, "subscribeListenKey should report the refusal")
			assert.Same(t, s, ex.Websocket.GetSubscription(s), "the subscription should stay registered")
			assert.Equal(t, subscription.SubscribingState, s.State(), "the subscription should stay being subscribed")
			assert.Empty(t, relayedPayloads(ex), "a refused subscription should relay nothing")
			assert.Equal(t, []string{"expired"}, awaitingListenKeys(&ex.listenKeyExpiries, asset.USDTMarginedFutures), "the expiry should await the stream's next subscription")
		})
	}

	t.Run("leaves a subscription unsubscribed during its listen key request", func(t *testing.T) {
		t.Parallel()
		held := newHeldRequest()
		v := &userDataRetryVenue{heldKeys: map[int32]*heldRequest{1: held}}
		ex, conn := newUserDataVenueConnection(t, v)
		awaitListenKeyExpiry(t, ex)
		s := register(t, ex, conn)
		subscribed := make(chan error, 1)
		go func() { subscribed <- ex.subscribeListenKey(t.Context(), t.Context(), conn, s) }()
		waitFor(t, held.entered, "the subscription must request its listen key")
		require.NoError(t, ex.UnsubscribeUserData(t.Context(), conn, subscription.List{s}), "UnsubscribeUserData must not error")
		close(held.release)
		select {
		case err := <-subscribed:
			require.NoError(t, err, "subscribeListenKey must not error")
		case <-time.After(30 * time.Second):
			require.FailNow(t, "subscribeListenKey must return")
		}
		assert.Equal(t, []string{"UNSUBSCRIBE"}, v.methods(), "the stream unsubscribed during the request should not be subscribed")
		assert.Equal(t, subscription.UnsubscribedState, s.State(), "the subscription should stay unsubscribed")
		assert.Empty(t, relayedPayloads(ex), "a stream unsubscribed during its listen key request should relay nothing")
		assert.Equal(t, []string{"expired"}, awaitingListenKeys(&ex.listenKeyExpiries, asset.USDTMarginedFutures), "the expiry should await the stream's next subscription")
	})

	t.Run("subscribes a registered subscription being resubscribed", func(t *testing.T) {
		t.Parallel()
		v := &userDataRetryVenue{}
		ex, conn := newUserDataVenueConnection(t, v)
		s := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}
		require.NoError(t, s.SetState(subscription.ResubscribingState), "SetState must not error")
		require.NoError(t, ex.Websocket.AddSubscriptions(conn, s), "AddSubscriptions must not error")
		require.NoError(t, ex.subscribeListenKey(t.Context(), t.Context(), conn, s), "subscribeListenKey must not error")
		assert.Equal(t, []string{"SUBSCRIBE"}, v.methods(), "the subscription being resubscribed should be subscribed")
		assert.Equal(t, subscription.SubscribedState, s.State(), "the subscription should be marked subscribed")
	})

	for _, tc := range []struct {
		name string
		// replace removes the subscription through an equivalent one and registers a replacement, rather than leaving it
		// unsubscribing as an unsubscription under way does
		replace bool
	}{
		{name: "neither marks subscribed nor keeps alive a subscription being unsubscribed when Binance acknowledges it"},
		{name: "neither marks subscribed nor keeps alive a replaced subscription when Binance acknowledges it", replace: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			held := newHeldRequest()
			v := &userDataRetryVenue{heldStreams: map[int32]*heldRequest{1: held}}
			ex, conn := newUserDataVenueConnection(t, v)
			ex.userDataRetry.keepalive = 20 * time.Millisecond
			awaitListenKeyExpiry(t, ex)
			s := register(t, ex, conn)
			subscribed := make(chan error, 1)
			go func() { subscribed <- ex.subscribeListenKey(t.Context(), t.Context(), conn, s) }()
			waitFor(t, held.entered, "the subscription must send its SUBSCRIBE")
			state := subscription.UnsubscribingState
			if tc.replace {
				state = subscription.SubscribingState
				equivalent := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}
				require.NoError(t, ex.Websocket.RemoveSubscriptions(conn, equivalent), "RemoveSubscriptions must not error for the equivalent subscription")
				replacement := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, replacement), "AddSuccessfulSubscriptions must not error for the replacement")
			} else {
				require.NoError(t, s.SetState(state), "SetState must not error")
			}
			close(held.release)
			select {
			case err := <-subscribed:
				require.NoError(t, err, "subscribeListenKey must not error")
			case <-time.After(30 * time.Second):
				require.FailNow(t, "subscribeListenKey must return")
			}
			assert.Equal(t, state, s.State(), "the subscription should keep its state")
			assert.Never(t, func() bool { return v.keepalives.Load() != 0 }, 100*time.Millisecond, time.Millisecond, "the subscription should not be kept alive")
			assert.Empty(t, relayedPayloads(ex), "a subscription no longer wanted when Binance acknowledges it should relay nothing")
			assert.Equal(t, []string{"expired"}, awaitingListenKeys(&ex.listenKeyExpiries, asset.USDTMarginedFutures), "the expiry should await the stream's next subscription")
		})
	}
}

func TestKeepUserDataStreamAlive(t *testing.T) {
	t.Parallel()
	// subscribed returns a subscribed user data stream subscription registered on a venue's private connection
	subscribed := func(t *testing.T, v *userDataRetryVenue) (*Exchange, websocket.Connection, *subscription.Subscription) {
		t.Helper()
		ex, conn := newUserDataVenueConnection(t, v)
		ex.userDataRetry.keepalive = 20 * time.Millisecond
		s := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
		return ex, conn, s
	}

	t.Run("cancels a keepalive under way when the websocket shuts down", func(t *testing.T) {
		t.Parallel()
		held := newHeldRequest()
		v := &userDataRetryVenue{heldKeepalive: held}
		ex, conn, s := subscribed(t, v)
		ex.keepUserDataStreamAlive(context.WithoutCancel(t.Context()), conn, s)
		waitFor(t, held.entered, "the keepalive must reach the venue")
		require.NoError(t, shutdownWithin(ex), "Shutdown must not wait for the keepalive under way")
		assert.Empty(t, relayedPayloads(ex), "the cancelled keepalive should neither renew the listen key nor report a failure")
		close(held.release)
	})

	t.Run("neither renews nor reports a keepalive cancelled with its context", func(t *testing.T) {
		t.Parallel()
		held := newHeldRequest()
		v := &userDataRetryVenue{heldKeepalive: held}
		ex, conn, s := subscribed(t, v)
		ctx, cancel := context.WithCancel(t.Context())
		ex.keepUserDataStreamAlive(ctx, conn, s)
		waitFor(t, held.entered, "the keepalive must reach the venue")
		cancel()
		assert.Never(t, func() bool { return v.listenKeys.Load() != 0 || len(relayedPayloads(ex)) != 0 }, 200*time.Millisecond, time.Millisecond, "a keepalive cancelled with its context should neither renew the listen key nor report a failure")
		close(held.release)
	})

	t.Run("neither renews nor reports a keepalive refused once the connection is down", func(t *testing.T) {
		t.Parallel()
		held := newHeldRequest()
		v := &userDataRetryVenue{heldKeepalive: held, refuseKeepalive: true}
		ex, conn, s := subscribed(t, v)
		ex.keepUserDataStreamAlive(context.WithoutCancel(t.Context()), conn, s)
		waitFor(t, held.entered, "the keepalive must reach the venue")
		require.NoError(t, conn.Shutdown(), "Shutdown must not error for the connection")
		close(held.release)
		assert.Never(t, func() bool { return v.listenKeys.Load() != 0 || len(relayedPayloads(ex)) != 0 }, 200*time.Millisecond, time.Millisecond, "a keepalive refused once the connection is down should neither renew the listen key nor report a failure")
	})

	t.Run("stops keeping the listen key alive once the connection is down", func(t *testing.T) {
		t.Parallel()
		v := &userDataRetryVenue{}
		ex, conn, s := subscribed(t, v)
		ex.keepUserDataStreamAlive(context.WithoutCancel(t.Context()), conn, s)
		require.Eventually(t, func() bool { return v.keepalives.Load() > 0 }, 30*time.Second, time.Millisecond, "the listen key must be kept alive")
		require.NoError(t, conn.Shutdown(), "Shutdown must not error for the connection")
		sent := v.keepalives.Load()
		assert.Never(t, func() bool { return v.keepalives.Load() > sent+1 }, 200*time.Millisecond, time.Millisecond, "the listen key should not be kept alive once the connection is down")
	})
}

func TestUserDataRetriesTracker(t *testing.T) {
	t.Parallel()
	var r userDataRetries
	r.mu.Lock()
	defer r.mu.Unlock()
	running := r.tracker(false)
	require.NotNil(t, running, "tracker must make the map of subscription retries on first use")
	running[asset.Spot] = &userDataRetry{}
	assert.Equal(t, running, r.tracker(false), "tracker should return the map of subscription retries it made")
	renewing := r.tracker(true)
	require.NotNil(t, renewing, "tracker must make the map of renewals on first use")
	assert.Empty(t, renewing, "tracker should track renewals apart from subscription retries")
	renewing[asset.Spot] = &userDataRetry{}
	assert.Equal(t, renewing, r.tracker(true), "tracker should return the map of renewals it made")
	assert.Len(t, r.tracker(false), 1, "tracking a renewal should leave the subscription retries alone")
}

func TestIsUnsubscribedState(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state subscription.State
		exp   bool
	}{
		{"inactive", subscription.InactiveState, false},
		{"subscribing", subscription.SubscribingState, false},
		{"subscribed", subscription.SubscribedState, false},
		{"resubscribing", subscription.ResubscribingState, false},
		{"unsubscribing", subscription.UnsubscribingState, true},
		{"unsubscribed", subscription.UnsubscribedState, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, isUnsubscribedState(tc.state), "isUnsubscribedState should report whether the %s state is left by an unsubscription", tc.name)
		})
	}
}

func TestIsSubscribedUserDataStream(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state subscription.State
		exp   bool
	}{
		{"inactive", subscription.InactiveState, false},
		{"subscribing", subscription.SubscribingState, false},
		{"subscribed", subscription.SubscribedState, true},
		{"resubscribing", subscription.ResubscribingState, true},
		{"unsubscribing", subscription.UnsubscribingState, false},
		{"unsubscribed", subscription.UnsubscribedState, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}
			if tc.state != subscription.InactiveState {
				require.NoErrorf(t, s.SetState(tc.state), "SetState must not error for the %s state", tc.name)
			}
			assert.Equalf(t, tc.exp, isSubscribedUserDataStream(s), "isSubscribedUserDataStream should report whether a stream in the %s state is delivered", tc.name)
		})
	}
}

// fakeRetryConnection is a connection whose state the retry tests set, standing in for a private connection. The
// check numbered heldCheck, from 1, waits for release once it has closed checked, as a retry checks the connection
// before each attempt
type fakeRetryConnection struct {
	websocket.Connection
	connected         atomic.Bool
	checks            atomic.Int32
	heldCheck         int32
	checked, released chan struct{}
}

func (c *fakeRetryConnection) IsConnected() bool {
	if c.checks.Add(1) == c.heldCheck {
		close(c.checked)
		select {
		case <-c.released:
		case <-time.After(30 * time.Second):
		}
	}
	return c.connected.Load()
}

func newFakeRetryConnection() *fakeRetryConnection {
	c := new(fakeRetryConnection)
	c.connected.Store(true)
	return c
}

func TestRetryUserDataSubscription(t *testing.T) {
	t.Parallel()
	ex := newDerivativesTestExchange(t)
	ex.userDataRetry.delay = time.Millisecond
	conn := newFakeRetryConnection()
	var attempts atomic.Int32
	ex.retryUserDataSubscription(t.Context(), conn, asset.USDTMarginedFutures, asset.USDTMarginedFutures, false, func(context.Context) (bool, error) {
		if attempts.Add(1) < 3 {
			return false, errTestRetryAttempt
		}
		return true, nil
	})
	require.Eventually(t, func() bool { return !userDataRetrying(ex, asset.USDTMarginedFutures) }, 30*time.Second, time.Millisecond, "the retry must end once an attempt is done")
	assert.Equal(t, int32(3), attempts.Load(), "the retry should try until an attempt is done")
	reports := relayedPayloads(ex)
	require.Len(t, reports, 2, "each failed attempt must be reported")
	for _, report := range reports {
		reported, ok := report.(error)
		require.True(t, ok, "a failed attempt must be reported as an error")
		assert.ErrorIs(t, reported, errTestRetryAttempt, "the report should carry the attempt's error")
	}

	down := newFakeRetryConnection()
	down.connected.Store(false)
	var attemptsWhileDown atomic.Int32
	ex.retryUserDataSubscription(t.Context(), down, asset.CoinMarginedFutures, asset.CoinMarginedFutures, false, func(context.Context) (bool, error) {
		attemptsWhileDown.Add(1)
		return true, nil
	})
	require.Eventually(t, func() bool { return !userDataRetrying(ex, asset.CoinMarginedFutures) }, 30*time.Second, time.Millisecond, "the retry must end once its connection is down")
	assert.Zero(t, attemptsWhileDown.Load(), "the retry should not try on a connection that is down")
}

func TestRetryUserData(t *testing.T) {
	t.Parallel()
	// attempt returns a retry attempt counting its runs, which waits for release when given one, and reports done
	attempt := func(done bool, entered chan<- struct{}, release <-chan struct{}) (*atomic.Int32, func(context.Context) (bool, error)) {
		runs := new(atomic.Int32)
		return runs, func(context.Context) (bool, error) {
			runs.Add(1)
			if entered != nil {
				entered <- struct{}{}
			}
			if release != nil {
				select {
				case <-release:
				case <-time.After(30 * time.Second):
				}
			}
			return done, nil
		}
	}
	renewing := func(ex *Exchange, key any) bool {
		ex.userDataRetry.mu.Lock()
		defer ex.userDataRetry.mu.Unlock()
		_, running := ex.userDataRetry.renewing[key]
		return running
	}
	running := func(ex *Exchange, key any) bool {
		ex.userDataRetry.mu.Lock()
		defer ex.userDataRetry.mu.Unlock()
		_, running := ex.userDataRetry.running[key]
		return running
	}
	const a = asset.USDTMarginedFutures

	for _, tc := range []struct {
		name    string
		renewal bool
	}{
		{name: "makes another attempt when asked again during its own"},
		{name: "a renewal makes another attempt when asked again during its own", renewal: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newDerivativesTestExchange(t)
			ex.userDataRetry.delay = time.Millisecond
			conn := newFakeRetryConnection()
			var key any = new(subscription.Subscription)
			tracked := running
			if tc.renewal {
				key, tracked = a, renewing
			}
			entered, release := make(chan struct{}, 2), make(chan struct{})
			runs, first := attempt(true, entered, release)
			otherRuns, other := attempt(true, nil, nil)
			ex.retryUserData(t.Context(), conn, key, a, true, tc.renewal, first)
			waitFor(t, entered, "the retry must make its first attempt")
			ex.retryUserData(t.Context(), conn, key, a, true, tc.renewal, other)
			close(release)
			require.Eventually(t, func() bool { return !tracked(ex, key) }, 30*time.Second, time.Millisecond, "the retry must end")
			assert.Equal(t, int32(2), runs.Load(), "the retry should make another attempt when asked again during its own")
			assert.Zero(t, otherRuns.Load(), "asking again should start no second retry")
		})
	}

	t.Run("an attempt covers asking again before it", func(t *testing.T) {
		t.Parallel()
		ex := newDerivativesTestExchange(t)
		ex.userDataRetry.delay = time.Millisecond
		// The retry checks its connection as it starts and before each attempt, and the check before its second attempt
		// waits until it has been asked again
		conn := newFakeRetryConnection()
		conn.heldCheck, conn.checked, conn.released = 3, make(chan struct{}), make(chan struct{})
		key := new(subscription.Subscription)
		var calls atomic.Int32
		ex.retryUserData(t.Context(), conn, key, a, true, false, func(context.Context) (bool, error) {
			return calls.Add(1) > 1, nil
		})
		waitFor(t, conn.checked, "the retry must wait to make its second attempt")
		ex.retryUserData(t.Context(), conn, key, a, true, false, func(context.Context) (bool, error) { return true, nil })
		close(conn.released)
		require.Eventually(t, func() bool { return !running(ex, key) }, 30*time.Second, time.Millisecond, "the retry must end")
		assert.Equal(t, int32(2), calls.Load(), "the attempt after asking again should be the last")
	})

	t.Run("waits its first retry delay before another attempt asked for during its own", func(t *testing.T) {
		t.Parallel()
		ex := newDerivativesTestExchange(t)
		ex.userDataRetry.delay = time.Hour
		conn := newFakeRetryConnection()
		key := new(subscription.Subscription)
		entered, release := make(chan struct{}, 2), make(chan struct{})
		runs, first := attempt(true, entered, release)
		ex.retryUserData(t.Context(), conn, key, a, true, false, first)
		waitFor(t, entered, "the retry must make its first attempt")
		ex.retryUserData(t.Context(), conn, key, a, true, false, first)
		close(release)
		assert.Never(t, func() bool { return runs.Load() > 1 }, 50*time.Millisecond, time.Millisecond, "the retry should wait before another attempt")
		assert.True(t, running(ex, key), "the retry should keep waiting to make another attempt")
	})

	t.Run("waits twice as long after each failed attempt", func(t *testing.T) {
		t.Parallel()
		ex := newDerivativesTestExchange(t)
		const delay = 20 * time.Millisecond
		ex.userDataRetry.delay = delay
		attempts := make(chan time.Time, 4)
		ex.retryUserData(t.Context(), newFakeRetryConnection(), new(subscription.Subscription), a, true, false, func(context.Context) (bool, error) {
			attempts <- time.Now()
			return len(attempts) == cap(attempts), nil
		})
		require.Eventually(t, func() bool { return len(attempts) == cap(attempts) }, 30*time.Second, time.Millisecond, "the retry must make each attempt")
		last := <-attempts
		for wait := delay; len(attempts) > 0; wait *= 2 {
			at := <-attempts
			assert.GreaterOrEqual(t, at.Sub(last), wait, "the retry should wait twice as long as before its last attempt")
			last = at
		}
	})

	t.Run("subscriptions are tried again apart", func(t *testing.T) {
		t.Parallel()
		ex := newDerivativesTestExchange(t)
		ex.userDataRetry.delay = time.Millisecond
		conn := newFakeRetryConnection()
		first, second := new(subscription.Subscription), new(subscription.Subscription)
		entered, release := make(chan struct{}, 2), make(chan struct{})
		firstRuns, firstAttempt := attempt(true, entered, release)
		secondRuns, secondAttempt := attempt(true, nil, nil)
		ex.retryUserData(t.Context(), conn, first, a, true, false, firstAttempt)
		waitFor(t, entered, "the first subscription's retry must make its attempt")
		ex.retryUserData(t.Context(), conn, second, a, true, false, secondAttempt)
		require.Eventually(t, func() bool { return secondRuns.Load() == 1 && !running(ex, second) }, 30*time.Second, time.Millisecond, "the second subscription's retry must run while the first's attempt waits")
		close(release)
		require.Eventually(t, func() bool { return !running(ex, first) }, 30*time.Second, time.Millisecond, "the first subscription's retry must end")
		assert.Equal(t, int32(1), firstRuns.Load(), "the first subscription's retry should make its attempt once")
	})

	t.Run("a retry on a replaced connection leaves its successor", func(t *testing.T) {
		t.Parallel()
		ex := newDerivativesTestExchange(t)
		ex.userDataRetry.delay = time.Millisecond
		replaced, successor := newFakeRetryConnection(), newFakeRetryConnection()
		entered, release := make(chan struct{}, 2), make(chan struct{})
		replacedRuns, replacedAttempt := attempt(true, entered, release)
		ex.retryUserData(t.Context(), replaced, a, a, true, false, replacedAttempt)
		waitFor(t, entered, "the replaced connection's retry must make its attempt")
		replaced.connected.Store(false)
		successorEntered, successorRelease := make(chan struct{}, 2), make(chan struct{})
		successorRuns, successorAttempt := attempt(true, successorEntered, successorRelease)
		ex.retryUserData(t.Context(), successor, a, a, true, false, successorAttempt)
		waitFor(t, successorEntered, "the successor's retry must make its attempt")
		// Asked again on the replaced connection, the successor's retry is not
		ex.retryUserData(t.Context(), replaced, a, a, true, false, replacedAttempt)
		close(release)
		assert.Never(t, func() bool { return !running(ex, a) }, 50*time.Millisecond, time.Millisecond, "the replaced connection's retry should leave its successor tracked")
		close(successorRelease)
		require.Eventually(t, func() bool { return !running(ex, a) }, 30*time.Second, time.Millisecond, "the successor's retry must end")
		assert.Equal(t, int32(1), replacedRuns.Load(), "the replaced connection's retry should make its attempt once")
		assert.Equal(t, int32(1), successorRuns.Load(), "the successor's retry should make its attempt once")
	})
}

func TestUserDataRetryReportsOnlyBinanceRefusal(t *testing.T) {
	t.Parallel()
	// A retry that Binance refuses again is reported with Binance's error alone
	var listenKeys atomic.Int32
	ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		if !assert.Equal(t, "/fapi/v1/listenKey", r.URL.Path, "only listen keys should be requested") {
			return
		}
		if r.Method != http.MethodPut && listenKeys.Add(1) <= 2 {
			w.WriteHeader(http.StatusBadRequest)
			_, err := w.Write([]byte(`{"code":-4109,"msg":"This account is inactive, please activate the account first."}`))
			assert.NoError(t, err, "Write should not error")
			return
		}
		_, err := fmt.Fprintf(w, `{"listenKey":%q}`, testListenKey)
		assert.NoError(t, err, "Write should not error")
	})
	ex.userDataRetry.delay = time.Millisecond
	ex.userDataRetry.keepalive = time.Hour
	recorder := &streamRequestRecorder{}
	useMockWebsocket(t, ex, &websocket.ConnectionSetup{
		MessageFilter:            usdtmPrivateFilter,
		Connector:                ex.WebsocketDerivativesConnect,
		Handler:                  ex.wsHandleUSDTMarginedFuturesUserData,
		ResponseCheckTimeout:     ex.Config.WebsocketResponseCheckTimeout,
		ResponseMaxLimit:         ex.Config.WebsocketResponseMaxLimit,
		SubscriptionsNotRequired: true,
	}, recorder.handle)
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	conn, err := ex.Websocket.GetConnection(usdtmPrivateFilter)
	require.NoError(t, err, "GetConnection must not error")
	sub := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}
	require.ErrorIs(t, ex.SubscribeUserData(t.Context(), conn, subscription.List{sub}), websocket.ErrSubscriptionFailure, "SubscribeUserData must report the failed subscription")
	require.Eventually(t, func() bool {
		s := ex.Websocket.GetSubscription(sub)
		return s != nil && s.State() == subscription.SubscribedState
	}, 30*time.Second, time.Millisecond, "the subscription must be made by the retry after the refused one")
	reports := relayedPayloads(ex)
	require.Len(t, reports, 1, "the refused retry must be reported once")
	reported, ok := reports[0].(error)
	require.True(t, ok, "the refused retry must be reported as an error")
	assert.ErrorIs(t, reported, websocket.ErrSubscriptionFailure, "the refused retry should be reported as a subscription failure")
	assert.ErrorContains(t, reported, "-4109", "the refused retry should report Binance's error")
	assert.NotErrorIs(t, reported, subscription.ErrInStateAlready, "the refused retry should not report its subscription's state")
	require.NoError(t, ex.UnsubscribeUserData(t.Context(), conn, subscription.List{ex.Websocket.GetSubscription(sub)}), "UnsubscribeUserData must not error")
}

func TestNextUserDataRetryWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		wait, exp time.Duration
	}{
		{0, userDataRetryDelay},
		{userDataRetryDelay, 2 * userDataRetryDelay},
		{2 * userDataRetryDelay, 4 * userDataRetryDelay},
		{userDataRetryMaxDelay - time.Second, userDataRetryMaxDelay},
		{userDataRetryMaxDelay, userDataRetryMaxDelay},
	} {
		t.Run(tc.wait.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, nextUserDataRetryWait(tc.wait, userDataRetryDelay), "nextUserDataRetryWait should follow a wait of %s with the expected one", tc.wait)
		})
	}
}

func TestStartUserDataStream(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		a        asset.Item
		endpoint exchange.URL
		path     string
	}{
		{asset.USDTMarginedFutures, exchange.RestUSDTMargined, "/fapi/v1/listenKey"},
		{asset.CoinMarginedFutures, exchange.RestCoinMargined, "/dapi/v1/listenKey"},
		{asset.Options, exchange.RestOptions, "/eapi/v1/listenKey"},
		{asset.Margin, exchange.RestSpotSupplementary, "/sapi/v2/margin/listen-key"},
	} {
		t.Run(tc.a.String(), func(t *testing.T) {
			t.Parallel()
			serve := func(listenKey string) *Exchange {
				ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					assert.Equalf(t, http.MethodPost+" "+tc.path, r.Method+" "+r.URL.Path, "startUserDataStream should request a %s listen key", tc.a)
					assert.Equalf(t, "listen-key.test", r.Host, "startUserDataStream should request the %s listen key from its endpoint", tc.a)
					assert.Equalf(t, "test-key", r.Header.Get("X-MBX-APIKEY"), "%s %s should send the API key", r.Method, r.URL.Path)
					_, err := fmt.Fprintf(w, `{"listenKey":%q}`, listenKey)
					assert.NoError(t, err, "Fprintf should not error")
				})
				require.NoError(t, ex.API.Endpoints.SetRunningURL(tc.endpoint.String(), "http://listen-key.test"), "SetRunningURL must not error")
				return ex
			}
			listenKey, err := serve(testListenKey).startUserDataStream(t.Context(), tc.a)
			require.NoErrorf(t, err, "startUserDataStream must not error for %s", tc.a)
			assert.Equalf(t, testListenKey, listenKey, "startUserDataStream should return the %s listen key", tc.a)
			_, err = serve("").startUserDataStream(t.Context(), tc.a)
			assert.ErrorIsf(t, err, errListenKeyEmpty, "startUserDataStream should reject an empty %s listen key", tc.a)
		})
	}
	t.Run("asset without user data streams", func(t *testing.T) {
		t.Parallel()
		_, err := e.startUserDataStream(t.Context(), asset.Spot)
		assert.ErrorIs(t, err, asset.ErrNotSupported, "startUserDataStream should reject an asset without user data streams")
	})
}

func TestKeepaliveUserDataStream(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		a        asset.Item
		endpoint exchange.URL
		path     string
	}{
		{asset.USDTMarginedFutures, exchange.RestUSDTMargined, "/fapi/v1/listenKey"},
		{asset.CoinMarginedFutures, exchange.RestCoinMargined, "/dapi/v1/listenKey"},
		{asset.Options, exchange.RestOptions, "/eapi/v1/listenKey"},
		{asset.Margin, exchange.RestSpotSupplementary, "/sapi/v2/margin/listen-key"},
	} {
		t.Run(tc.a.String(), func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				assert.Equalf(t, http.MethodPut+" "+tc.path, r.Method+" "+r.URL.Path, "the %s keepalive should extend its listen key", tc.a)
				assert.Equalf(t, "listen-key.test", r.Host, "the %s keepalive should be sent to its endpoint", tc.a)
				assert.Equalf(t, "test-key", r.Header.Get("X-MBX-APIKEY"), "the %s keepalive should send the API key", tc.a)
				_, err := w.Write([]byte(`{}`))
				assert.NoError(t, err, "Write should not error")
			})
			require.NoError(t, ex.API.Endpoints.SetRunningURL(tc.endpoint.String(), "http://listen-key.test"), "SetRunningURL must not error")
			require.NoErrorf(t, ex.keepaliveUserDataStream(t.Context(), tc.a), "keepaliveUserDataStream must not error for %s", tc.a)
			assert.Equalf(t, int32(1), requests.Load(), "keepaliveUserDataStream should send one request for %s", tc.a)
		})
		t.Run(tc.a.String()+" refused", func(t *testing.T) {
			t.Parallel()
			ex := newTradingTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_, err := w.Write([]byte(`{"code":-1125,"msg":"This listenKey does not exist."}`))
				assert.NoError(t, err, "Write should not error")
			})
			var refusal *APIError
			require.ErrorAsf(t, ex.keepaliveUserDataStream(t.Context(), tc.a), &refusal, "keepaliveUserDataStream must return Binance's refusal for %s", tc.a)
			assert.Equal(t, int64(-1125), refusal.Code, "keepaliveUserDataStream should return the refusal's code")
		})
	}
	t.Run("asset without user data streams", func(t *testing.T) {
		t.Parallel()
		assert.ErrorIs(t, e.keepaliveUserDataStream(t.Context(), asset.Spot), asset.ErrNotSupported, "keepaliveUserDataStream should reject an asset without user data streams")
	})
}

func TestKeepaliveUserDataSubscription(t *testing.T) {
	t.Parallel()
	recorder := &streamRequestRecorder{}
	ex := newDerivativesWsTestExchange(t, recorder)
	conn, err := ex.Websocket.GetConnection(usdtmPrivateFilter)
	require.NoError(t, err, "GetConnection must not error")
	// The cases share ex, conn and the recorder, which are checked after them, so they run in order
	for _, a := range []asset.Item{asset.USDTMarginedFutures, asset.CoinMarginedFutures, asset.Options} {
		t.Run(a.String(), func(t *testing.T) {
			s := &subscription.Subscription{Channel: userDataStreamChannel, Asset: a, Authenticated: true}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
			assert.Truef(t, ex.keepaliveUserDataSubscription(t.Context(), conn, s), "keepaliveUserDataSubscription should keep the %s stream alive", a)
			require.NoError(t, s.SetState(subscription.UnsubscribedState), "SetState must not error")
			assert.Falsef(t, ex.keepaliveUserDataSubscription(t.Context(), conn, s), "keepaliveUserDataSubscription should stop for the unsubscribed %s stream", a)
			// A subscription marked subscribed after an unsubscription or a replacement removed it keeps nothing alive
			require.NoError(t, s.SetState(subscription.UnsubscribingState), "SetState must not error")
			require.NoError(t, ex.Websocket.RemoveSubscriptions(conn, s), "RemoveSubscriptions must not error")
			require.NoError(t, s.SetState(subscription.SubscribedState), "SetState must not error")
			assert.Falsef(t, ex.keepaliveUserDataSubscription(t.Context(), conn, s), "keepaliveUserDataSubscription should stop for the %s stream no longer registered", a)
			replacement := &subscription.Subscription{Channel: userDataStreamChannel, Asset: a, Authenticated: true}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, replacement), "AddSuccessfulSubscriptions must not error for the replacement")
			assert.Falsef(t, ex.keepaliveUserDataSubscription(t.Context(), conn, s), "keepaliveUserDataSubscription should stop for the replaced %s subscription", a)
			require.NoError(t, ex.Websocket.RemoveSubscriptions(conn, replacement), "RemoveSubscriptions must not error for the replacement")
		})
	}
	assert.Empty(t, recorder.recorded(), "a successful keepalive should not resubscribe")
	assert.Empty(t, relayedPayloads(ex), "a successful keepalive should relay nothing")

	// A failed keepalive renews the stream; an asset without user data streams makes the renewal fail too
	unsupported := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.Spot, Authenticated: true}
	require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, unsupported), "AddSuccessfulSubscriptions must not error")
	assert.True(t, ex.keepaliveUserDataSubscription(t.Context(), conn, unsupported), "keepaliveUserDataSubscription should keep trying while subscribed")
	payloads := relayedPayloads(ex)
	require.Len(t, payloads, 1, "a failed renewal must relay one error")
	relayedErr, ok := payloads[0].(error)
	require.True(t, ok, "the relayed payload must be an error")
	assert.ErrorIs(t, relayedErr, asset.ErrNotSupported, "the renewal error should carry its cause")

	for _, tc := range []struct {
		name     string
		awaiting bool
		relayed  []any
	}{
		{name: "renewal after a failed keepalive is not reported"},
		{name: "renewal after a failed keepalive answers an awaiting expiry", awaiting: true, relayed: []any{ListenKeyRenewed{Asset: asset.USDTMarginedFutures, ExpiredListenKey: "expired"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				if !assert.Equal(t, "/fapi/v1/listenKey", r.URL.Path, "only listen keys should be requested") {
					return
				}
				switch r.Method {
				case http.MethodPut:
					w.WriteHeader(http.StatusBadRequest)
					_, err := w.Write([]byte(`{"code":-1125,"msg":"This listenKey does not exist."}`))
					assert.NoError(t, err, "Write should not error")
				case http.MethodPost:
					_, err := fmt.Fprintf(w, `{"listenKey":%q}`, testListenKey)
					assert.NoError(t, err, "Write should not error")
				default:
					w.WriteHeader(http.StatusMethodNotAllowed)
				}
			})
			recorder := &streamRequestRecorder{}
			useMockWebsocket(t, ex, &websocket.ConnectionSetup{
				MessageFilter:            usdtmPrivateFilter,
				Connector:                ex.WebsocketDerivativesConnect,
				Handler:                  ex.wsHandleUSDTMarginedFuturesUserData,
				ResponseCheckTimeout:     ex.Config.WebsocketResponseCheckTimeout,
				ResponseMaxLimit:         ex.Config.WebsocketResponseMaxLimit,
				SubscriptionsNotRequired: true,
			}, recorder.handle)
			require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
			conn, err := ex.Websocket.GetConnection(usdtmPrivateFilter)
			require.NoError(t, err, "GetConnection must not error")
			s := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}
			require.NoError(t, ex.Websocket.AddSubscriptions(conn, s), "AddSubscriptions must not error")
			require.NoError(t, s.SetState(subscription.SubscribedState), "SetState must not error")
			if tc.awaiting {
				awaitListenKeyExpiry(t, ex)
			}
			// The renewal is made before the keepalive returns, so everything it relays has been relayed by then
			assert.True(t, ex.keepaliveUserDataSubscription(t.Context(), conn, s), "keepaliveUserDataSubscription should keep the stream alive")
			requests := recorder.recorded()
			require.Len(t, requests, 1, "the renewal must subscribe the new listen key")
			assert.Equal(t, DerivativesStreamRequest{Method: "SUBSCRIBE", Params: []any{testListenKey}, ID: requests[0].ID}, requests[0], "the renewal should subscribe the new listen key")
			assert.Equal(t, tc.relayed, relayedPayloads(ex), "a failed keepalive's renewal should relay only a ListenKeyRenewed for an awaiting expiry")
		})
	}
}

func TestProcessListenKeyExpired(t *testing.T) {
	t.Parallel()
	recorder := &streamRequestRecorder{}
	ex := newDerivativesWsTestExchange(t, recorder)
	expiries := []struct {
		a       asset.Item
		filter  string
		fixture string
		handle  func(context.Context, websocket.Connection, []byte) error
		exp     *ListenKeyExpired
		// listenKey is the listen key Binance returns for the renewal
		listenKey string
	}{
		{asset.USDTMarginedFutures, usdtmPrivateFilter, "testdata/wsUFuturesUserData.jsonl", ex.wsHandleUSDTMarginedFuturesUserData, &ListenKeyExpired{EventType: "listenKeyExpired", EventTime: fixtureTime(1736996475556), ListenKey: testListenKey, Asset: asset.USDTMarginedFutures}, renewedListenKeys["/fapi/v1/listenKey"]},
		{asset.CoinMarginedFutures, coinmPrivateFilter, "testdata/wsCFuturesUserData.jsonl", ex.wsHandleCoinMarginedFuturesUserData, &ListenKeyExpired{EventType: "listenKeyExpired", EventTime: fixtureTime(1576653824250), ListenKey: testListenKey, Asset: asset.CoinMarginedFutures}, renewedListenKeys["/dapi/v1/listenKey"]},
		{asset.Options, optionsPrivateFilter, "testdata/wsOptionsUserData.jsonl", ex.wsHandleOptionsUserData, &ListenKeyExpired{EventType: "listenKeyExpired", EventTime: fixtureTime(1736996475556), ListenKey: testListenKey, Asset: asset.Options}, renewedListenKeys["/eapi/v1/listenKey"]},
		{asset.Margin, marginPrivateFilter, "testdata/wsMarginUserData.jsonl", ex.wsHandleMarginUserData, &ListenKeyExpired{EventType: "listenKeyExpired", EventTime: fixtureTime(1736996475556), ListenKey: testMarginListenKey, Asset: asset.Margin}, renewedListenKeys["/sapi/v2/margin/listen-key"]},
	}
	serveRenewedListenKeys(t, ex)
	// A listen key expires on a connection subscribed to its user data stream. A failed renewal of a subscribed stream is
	// tried again, which the test leaves out by waiting longer than the test lasts
	ex.userDataRetry.mu.Lock()
	ex.userDataRetry.delay = time.Hour
	ex.userDataRetry.mu.Unlock()
	for _, tc := range expiries {
		conn, err := ex.Websocket.GetConnection(tc.filter)
		require.NoErrorf(t, err, "GetConnection must not error for %s", tc.filter)
		s := &subscription.Subscription{Channel: userDataStreamChannel, Asset: tc.a, Authenticated: true}
		require.NoErrorf(t, ex.Websocket.AddSubscriptions(conn, s), "AddSubscriptions must not error for %s", tc.a)
		require.NoErrorf(t, s.SetState(subscription.SubscribedState), "SetState must not error for %s", tc.a)
		returnListenKey(t, ex, tc.a, tc.exp.ListenKey)
	}
	// Each expiry starts a renewal in the background, so the cases give the handlers the test's context
	ctx := t.Context()
	// The cases share ex and the recorder, and each waits for what its renewal relays, so they run in order, and a
	// payload a renewal relays late is among the next case's, or left once the websocket has shut down
	for _, tc := range expiries {
		t.Run(subtestName(tc.filter), func(t *testing.T) {
			conn, err := ex.Websocket.GetConnection(tc.filter)
			require.NoErrorf(t, err, "GetConnection must not error for %s", tc.filter)
			before := len(recorder.recorded())
			require.NoErrorf(t, tc.handle(ctx, conn, fixtureFrame(t, tc.fixture, "listenKeyExpired")), "handling listenKeyExpired must not error for %s", tc.filter)
			var relayed []any
			require.Eventuallyf(t, func() bool {
				relayed = append(relayed, relayedPayloads(ex)...)
				return len(relayed) >= 2
			}, 30*time.Second, time.Millisecond, "the expiry and its answer must be relayed for %s", tc.filter)
			assert.Equalf(t, []any{tc.exp, ListenKeyRenewed{Asset: tc.a, ExpiredListenKey: tc.exp.ListenKey}}, relayed, "the expiry and then its answer alone should be relayed for %s", tc.filter)
			requests := recorder.recorded()[before:]
			require.Lenf(t, requests, 1, "the renewal must send one stream request for %s", tc.filter)
			assert.Equalf(t, DerivativesStreamRequest{Method: "SUBSCRIBE", Params: []any{tc.listenKey}, ID: requests[0].ID}, requests[0], "the renewal should subscribe the new listen key for %s", tc.filter)
		})
	}

	// A renewal whose listen key request fails relays the failure as the expiry's, after the expiry
	failing := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, err := w.Write([]byte(`{"code":-1001,"msg":"Internal error; unable to process your request. Please try again."}`))
		assert.NoError(t, err, "Write should not error")
	}))
	failing.Start()
	for _, u := range []exchange.URL{exchange.RestUSDTMargined, exchange.RestCoinMargined, exchange.RestOptions, exchange.RestSpotSupplementary} {
		require.NoError(t, ex.API.Endpoints.SetRunningURL(u.String(), failing.URL), "SetRunningURL must not error")
	}
	subscribed := len(recorder.recorded())
	for _, tc := range expiries {
		t.Run(subtestName(tc.filter)+" renewal fails", func(t *testing.T) {
			conn, err := ex.Websocket.GetConnection(tc.filter)
			require.NoErrorf(t, err, "GetConnection must not error for %s", tc.filter)
			require.NoErrorf(t, tc.handle(ctx, conn, fixtureFrame(t, tc.fixture, "listenKeyExpired")), "handling listenKeyExpired must not error for %s", tc.filter)
			var relayed []any
			require.Eventuallyf(t, func() bool {
				relayed = append(relayed, relayedPayloads(ex)...)
				return len(relayed) >= 2
			}, 30*time.Second, time.Millisecond, "the expiry and its failed renewal must be relayed for %s", tc.filter)
			require.Lenf(t, relayed, 2, "the expiry and its failed renewal alone must be relayed for %s", tc.filter)
			assert.Equalf(t, tc.exp, relayed[0], "the expiry should be relayed first for %s", tc.filter)
			failure, ok := relayed[1].(error)
			require.Truef(t, ok, "the failed renewal must relay an error for %s", tc.filter)
			assert.ErrorIsf(t, failure, errListenKeyExpired, "a failed renewal should relay its error as the listen key expiry's for %s", tc.filter)
			var apiErr *APIError
			if assert.ErrorAsf(t, failure, &apiErr, "a failed renewal should relay the listen key request's refusal for %s", tc.filter) {
				assert.Equalf(t, int64(-1001), apiErr.Code, "a failed renewal should relay Binance's error code for %s", tc.filter)
			}
			assert.Truef(t, strings.HasPrefix(failure.Error(), tc.a.String()+" user data stream renewal"), "a failed renewal should name its asset for %s", tc.filter)
		})
	}
	// Shutting down waits for the renewals, so whatever they relay has been relayed by the time it returns
	require.NoError(t, shutdownWithin(ex), "Shutdown must not error")
	assert.Empty(t, relayedPayloads(ex), "a failed renewal should relay nothing beside its error")
	assert.Len(t, recorder.recorded(), subscribed, "a failed renewal should subscribe nothing")

	t.Run("a frame without data is refused", func(t *testing.T) {
		t.Parallel()
		ex, conn, _, recorder, requests := newRenewalTestExchange(t, func(_ int32, w http.ResponseWriter, _ *http.Request) {
			writeListenKeyReply(t, w, false)
		})
		err := ex.processListenKeyExpired(t.Context(), conn, []byte(`{"stream":"expired"}`), asset.USDTMarginedFutures)
		require.ErrorIs(t, err, errUnhandledStreamEvent, "processListenKeyExpired must refuse a frame without data")
		assert.ErrorIs(t, err, jsonparser.KeyPathNotFoundError, "processListenKeyExpired should wrap the missing data's error")
		assert.Empty(t, relayedPayloads(ex), "a refused frame should relay nothing")
		assert.Empty(t, awaitingListenKeys(&ex.listenKeyExpiries, asset.USDTMarginedFutures), "a refused frame should leave no expiry awaiting")
		assert.Never(t, func() bool { return requests.Load() > 1 || len(recorder.recorded()) > 1 }, 100*time.Millisecond, time.Millisecond, "a refused frame should renew nothing")
	})

	for _, tc := range []struct {
		name, frame, listenKey string
	}{
		{name: "an event naming no listen key takes its stream's", frame: `{"stream":"closed","data":{"e":"eventStreamTerminated","E":1793646860552}}`, listenKey: "closed"},
		{name: "an event with an empty listen key takes its stream's", frame: `{"stream":"closed","data":{"e":"eventStreamTerminated","E":1793646860552,"listenKey":""}}`, listenKey: "closed"},
		{name: "an event's listen key is taken over its stream's", frame: `{"stream":"closed","data":{"e":"eventStreamTerminated","E":1793646860552,"listenKey":"named"}}`, listenKey: "named"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, conn, _, recorder, _ := newRenewalTestExchange(t, func(_ int32, w http.ResponseWriter, _ *http.Request) {
				writeListenKeyReply(t, w, false)
			})
			require.NoError(t, ex.processListenKeyExpired(t.Context(), conn, []byte(tc.frame), asset.USDTMarginedFutures), "the end of the stream must be handled")
			require.Eventually(t, func() bool { return len(recorder.recorded()) == 2 }, 30*time.Second, time.Millisecond, "the renewal must subscribe the new listen key")
			var relayed []any
			require.Eventually(t, func() bool {
				relayed = append(relayed, relayedPayloads(ex)...)
				return len(relayed) >= 2
			}, 30*time.Second, time.Millisecond, "the end of the stream and its answer must be relayed")
			ended := &ListenKeyExpired{EventType: "eventStreamTerminated", EventTime: fixtureTime(1793646860552), ListenKey: tc.listenKey, Asset: asset.USDTMarginedFutures}
			assert.Equal(t, []any{ended, ListenKeyRenewed{Asset: asset.USDTMarginedFutures, ExpiredListenKey: tc.listenKey}}, relayed, "the end of the stream and its answer should carry the listen key that ended")
		})
	}

	t.Run("an expiry a consumer changes awaits a ListenKeyRenewed for the key that expired", func(t *testing.T) {
		t.Parallel()
		held := newHeldRequest()
		ex, conn, _, recorder, _ := newRenewalTestExchange(t, func(n int32, w http.ResponseWriter, _ *http.Request) {
			if n == 2 {
				held.hold()
			}
			writeListenKeyReply(t, w, false)
		})
		relayedPayloads(ex)
		changed := make(chan struct{})
		go func() {
			defer close(changed)
			select {
			case p := <-ex.Websocket.DataHandler.C:
				if expiry, ok := p.Data.(*ListenKeyExpired); assert.True(t, ok, "the expiry should be relayed first") {
					expiry.ListenKey = "changed"
				}
			case <-t.Context().Done():
			}
		}()
		require.NoError(t, ex.processListenKeyExpired(t.Context(), conn, listenKeyExpiredFrame("expired"), asset.USDTMarginedFutures), "the expiry must be handled")
		waitFor(t, changed, "the consumer must change the expiry it receives")
		waitFor(t, held.entered, "the renewal must request its listen key")
		assert.Equal(t, []string{"expired"}, awaitingListenKeys(&ex.listenKeyExpiries, asset.USDTMarginedFutures), "the expiry should await a ListenKeyRenewed for the key that expired")
		close(held.release)
		require.Eventually(t, func() bool { return len(recorder.recorded()) == 2 }, 30*time.Second, time.Millisecond, "the renewal must subscribe the new listen key")
		var relayed []any
		require.Eventually(t, func() bool {
			relayed = append(relayed, relayedPayloads(ex)...)
			return len(relayed) > 0
		}, 30*time.Second, time.Millisecond, "the renewal must relay a ListenKeyRenewed")
		assert.Equal(t, []any{ListenKeyRenewed{Asset: asset.USDTMarginedFutures, ExpiredListenKey: "expired"}}, relayed, "the renewal should answer the key that expired")
	})

	t.Run("an expiry DataHandler refuses awaits no ListenKeyRenewed", func(t *testing.T) {
		t.Parallel()
		held := newHeldRequest()
		ex, conn, _, recorder, _ := newRenewalTestExchange(t, func(n int32, w http.ResponseWriter, _ *http.Request) {
			if n == 2 {
				held.hold()
			}
			writeListenKeyReply(t, w, false)
		})
		var filled int
		for ex.Websocket.DataHandler.Send(t.Context(), filled) == nil {
			filled++
		}
		require.Error(t, ex.processListenKeyExpired(t.Context(), conn, listenKeyExpiredFrame("expired"), asset.USDTMarginedFutures), "processListenKeyExpired must report the expiry DataHandler refused")
		waitFor(t, held.entered, "the refused expiry must still renew the stream")
		assert.Empty(t, awaitingListenKeys(&ex.listenKeyExpiries, asset.USDTMarginedFutures), "an expiry consumers did not receive should await no ListenKeyRenewed")
		close(held.release)
		require.Eventually(t, func() bool { return len(recorder.recorded()) == 2 }, 30*time.Second, time.Millisecond, "the renewal must subscribe the new listen key")
	})

	t.Run("an expiry awaits its ListenKeyRenewed before its renewal starts", func(t *testing.T) {
		t.Parallel()
		ex, conn, _, recorder, requests := newRenewalTestExchange(t, func(_ int32, w http.ResponseWriter, _ *http.Request) {
			writeListenKeyReply(t, w, false)
		})
		relayedPayloads(ex)
		// The handler parks recording the expiry while the lock is held, and a renewal started before then reads its
		// credentials meanwhile, as its listen key request does before taking the lock
		renewalStarted := make(chan struct{})
		ctx := credentialsWatchingContext{Context: t.Context(), onCredentials: sync.OnceFunc(func() { close(renewalStarted) })}
		ex.listenKeyExpiries.mu.Lock()
		unlock := sync.OnceFunc(ex.listenKeyExpiries.mu.Unlock)
		defer unlock()
		processed := make(chan error, 1)
		go func() {
			processed <- ex.processListenKeyExpired(ctx, conn, listenKeyExpiredFrame("expired"), asset.USDTMarginedFutures)
		}()
		require.Eventually(t, func() bool { return len(ex.Websocket.DataHandler.C) == 1 }, 30*time.Second, time.Millisecond, "the expiry must be relayed")
		assert.Never(t, func() bool {
			select {
			case <-renewalStarted:
				return true
			default:
				return false
			}
		}, 100*time.Millisecond, time.Millisecond, "the renewal should not start before the expiry awaits its ListenKeyRenewed")
		assert.Equal(t, int32(1), requests.Load(), "the renewal should request no listen key before the expiry awaits its ListenKeyRenewed")
		unlock()
		receiveNoError(t, processed, "the expiry must be handled")
		require.Eventually(t, func() bool { return len(recorder.recorded()) == 2 }, 30*time.Second, time.Millisecond, "the renewal must subscribe the new listen key")
		var relayed []any
		require.Eventually(t, func() bool {
			relayed = append(relayed, relayedPayloads(ex)...)
			return len(listenKeyRenewals(relayed)) > 0
		}, 30*time.Second, time.Millisecond, "the renewal must relay a ListenKeyRenewed")
		expired := &ListenKeyExpired{EventType: "listenKeyExpired", EventTime: fixtureTime(1791284812500), ListenKey: "expired", Asset: asset.USDTMarginedFutures}
		assert.Equal(t, []any{expired, ListenKeyRenewed{Asset: asset.USDTMarginedFutures, ExpiredListenKey: "expired"}}, relayed, "the renewal should answer the expiry relayed before it")
	})

	t.Run("each expiry before a renewal is answered once", func(t *testing.T) {
		t.Parallel()
		// Listen key request 1 is the first subscription's, 2 the first expiry's renewal's, held until the second
		// expiry's renewal has subscribed, and 3 the second's
		held := newHeldRequest()
		ex, conn, _, recorder, _ := newRenewalTestExchange(t, func(n int32, w http.ResponseWriter, _ *http.Request) {
			if n == 2 {
				held.hold()
			}
			writeListenKeyReply(t, w, false)
		})
		expiry := listenKeyExpiredFrame("expired")
		require.NoError(t, ex.processListenKeyExpired(t.Context(), conn, expiry, asset.USDTMarginedFutures), "the first expiry must be handled")
		waitFor(t, held.entered, "the first expiry's renewal must request its listen key")
		require.NoError(t, ex.processListenKeyExpired(t.Context(), conn, expiry, asset.USDTMarginedFutures), "the second expiry must be handled")
		require.Eventually(t, func() bool { return len(recorder.recorded()) == 2 }, 30*time.Second, time.Millisecond, "the second expiry's renewal must subscribe")
		close(held.release)
		require.Eventually(t, func() bool { return len(recorder.recorded()) == 3 }, 30*time.Second, time.Millisecond, "the first expiry's renewal must subscribe")
		var relayed []any
		require.Eventually(t, func() bool {
			relayed = append(relayed, relayedPayloads(ex)...)
			return len(relayed) >= 4
		}, 30*time.Second, time.Millisecond, "both expiries and their answers must be relayed")
		assert.Never(t, func() bool { return len(ex.Websocket.DataHandler.C) > 0 }, 100*time.Millisecond, time.Millisecond, "the first expiry's renewal should relay nothing once the second has answered both")
		expired := &ListenKeyExpired{EventType: "listenKeyExpired", EventTime: fixtureTime(1791284812500), ListenKey: "expired", Asset: asset.USDTMarginedFutures}
		renewed := ListenKeyRenewed{Asset: asset.USDTMarginedFutures, ExpiredListenKey: "expired"}
		assert.Equal(t, []any{expired, expired, renewed, renewed}, relayed, "both expiries should be relayed, then each answered once")
	})

	for _, tc := range []struct {
		name      string
		subscribe func(*testing.T, *Exchange, asset.Item)
	}{
		{"an expiry its renewal leaves unanswered is answered by a later flush's subscription", func(t *testing.T, ex *Exchange, a asset.Item) {
			t.Helper()
			ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
			require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "a flush without the stream must not error")
			require.Nil(t, ex.Websocket.GetSubscription(&subscription.Subscription{Channel: userDataStreamChannel, Asset: a}), "the flush must unsubscribe the stream")
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "a flush wanting the stream must not error")
		}},
		{"an expiry its renewal leaves unanswered is answered once connected again", func(t *testing.T, ex *Exchange, _ asset.Item) {
			t.Helper()
			require.NoError(t, shutdownWithin(ex), "Shutdown must not error with the renewal's retry pending")
			require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Listen key request 1 is the connection's subscription's and 2 the renewal's, refused, whose retry waits longer
			// than the case lasts; the stream is then subscribed again with a new key
			product := userDataRetryProducts[0]
			v := &userDataRetryVenue{refuseKey: func(n int32) bool { return n == 2 }, listenKey: func(n int32) string {
				if n == 1 {
					return testListenKey
				}
				return "renewedListenKey"
			}}
			ex := newUserDataRetryExchange(t, product, v, time.Hour)
			require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
			conn, err := ex.Websocket.GetConnection(product.filter)
			require.NoError(t, err, "GetConnection must not error")
			require.NoError(t, product.handle(ex, t.Context(), conn, fixtureFrame(t, "testdata/wsUFuturesUserData.jsonl", "listenKeyExpired")), "the expiry must be handled")
			var relayed []any
			require.Eventually(t, func() bool {
				relayed = append(relayed, relayedPayloads(ex)...)
				return slices.ContainsFunc(relayed, func(p any) bool {
					err, ok := p.(error)
					return ok && errors.Is(err, errListenKeyExpired)
				})
			}, 30*time.Second, time.Millisecond, "the refused renewal must be reported")
			tc.subscribe(t, ex, product.a)
			assert.Equal(t, []any{ListenKeyRenewed{Asset: product.a, ExpiredListenKey: testListenKey}}, listenKeyRenewals(append(relayed, relayedPayloads(ex)...)), "the later subscription should answer the expiry once")
			assert.Empty(t, awaitingListenKeys(&ex.listenKeyExpiries, product.a), "the answered expiry should no longer await a ListenKeyRenewed")
		})
	}
}

// newRenewalTestExchange returns an exchange whose USDⓈ-M private connection has subscribed its user data stream, its
// retries waiting a millisecond, with each listen key request answered by reply and numbered from 1, the first
// subscription's, and the count of those requests
func newRenewalTestExchange(t *testing.T, reply func(n int32, w http.ResponseWriter, r *http.Request)) (*Exchange, websocket.Connection, *subscription.Subscription, *streamRequestRecorder, *atomic.Int32) {
	t.Helper()
	requests := new(atomic.Int32)
	ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/fapi/v1/listenKey", r.URL.Path, "the request should manage a listen key")
		assert.Equal(t, http.MethodPost, r.Method, "the request should create a listen key")
		reply(requests.Add(1), w, r)
	})
	ex.userDataRetry.delay = time.Millisecond
	recorder := &streamRequestRecorder{}
	useMockWebsocket(t, ex, &websocket.ConnectionSetup{
		MessageFilter:            usdtmPrivateFilter,
		Connector:                ex.WebsocketDerivativesConnect,
		Handler:                  ex.wsHandleUSDTMarginedFuturesUserData,
		ResponseCheckTimeout:     ex.Config.WebsocketResponseCheckTimeout,
		ResponseMaxLimit:         ex.Config.WebsocketResponseMaxLimit,
		SubscriptionsNotRequired: true,
	}, recorder.handle)
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	conn, err := ex.Websocket.GetConnection(usdtmPrivateFilter)
	require.NoError(t, err, "GetConnection must not error")
	s := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.USDTMarginedFutures, Authenticated: true}
	require.NoError(t, ex.SubscribeUserData(t.Context(), conn, subscription.List{s}), "the first subscription must succeed")
	require.Len(t, recorder.recorded(), 1, "the first subscription must reach the server")
	return ex, conn, s, recorder, requests
}

// writeListenKeyReply answers a listen key request with the test listen key, or with Binance's transient internal error
func writeListenKeyReply(t *testing.T, w http.ResponseWriter, fail bool) {
	t.Helper()
	if fail {
		w.WriteHeader(http.StatusBadRequest)
		_, err := w.Write([]byte(`{"code":-1001,"msg":"Internal error; unable to process your request. Please try again."}`))
		assert.NoError(t, err, "Write should not error")
		return
	}
	_, err := fmt.Fprintf(w, `{"listenKey":%q}`, testListenKey)
	assert.NoError(t, err, "Write should not error")
}

// renewedListenKeys are the listen keys serveRenewedListenKeys returns, by request path, each a key other than the
// fixtures' as Binance returns once a key has ended
var renewedListenKeys = map[string]string{
	"/fapi/v1/listenKey":         "renewedUSDTMarginedListenKey",
	"/dapi/v1/listenKey":         "renewedCoinMarginedListenKey",
	"/eapi/v1/listenKey":         "renewedOptionsListenKey",
	"/sapi/v2/margin/listen-key": "renewedMarginListenKey",
}

// serveRenewedListenKeys serves ex's listen key requests itself, as the mock fixtures return the keys the tests expire
func serveRenewedListenKeys(t *testing.T, ex *Exchange) {
	t.Helper()
	s := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		listenKey, ok := renewedListenKeys[r.URL.Path]
		if !assert.Truef(t, ok, "only listen key requests should be served, not %s", r.URL.Path) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, err := fmt.Fprintf(w, `{"listenKey":%q}`, listenKey)
		assert.NoError(t, err, "Write should not error")
	}))
	s.Start()
	for _, u := range []exchange.URL{exchange.RestUSDTMargined, exchange.RestCoinMargined, exchange.RestOptions, exchange.RestSpotSupplementary} {
		require.NoErrorf(t, ex.API.Endpoints.SetRunningURL(u.String(), s.URL), "SetRunningURL must not error for %s", u)
	}
}

// awaitListenKeyExpiry records an expiry of the USDⓈ-M listen key "expired" after a request for ex's account returned
// it, as for an earlier subscription's stream
func awaitListenKeyExpiry(t *testing.T, ex *Exchange) {
	t.Helper()
	returnListenKey(t, ex, asset.USDTMarginedFutures, "expired")
	ex.listenKeyExpiries.add(asset.USDTMarginedFutures, "expired")
}

// listenKeyExpiredFrame returns a user data frame of the listenKeyExpired event for listenKey, on its stream
func listenKeyExpiredFrame(listenKey string) []byte {
	return []byte(`{"stream":"` + listenKey + `","data":{"e":"listenKeyExpired","E":1791284812500,"listenKey":"` + listenKey + `"}}`)
}

// accountKey returns the API key of the credentials ex signs with, the account its listen key requests are made for
func accountKey(t *testing.T, ex *Exchange) string {
	t.Helper()
	creds, err := ex.GetCredentials(t.Context())
	require.NoError(t, err, "GetCredentials must not error")
	return creds.Key
}

// returnListenKey records listenKey as returned for an asset to a request made for ex's account, as an earlier
// subscription's request would
func returnListenKey(t *testing.T, ex *Exchange, a asset.Item, listenKey string) {
	t.Helper()
	ex.listenKeyExpiries.returned(a, listenKey, ex.listenKeyExpiries.requesting(accountKey(t, ex)))
}

// awaitingListenKeys returns the listen keys of an asset's expiries awaiting a ListenKeyRenewed, in the order they were
// recorded, or nil when none awaits
func awaitingListenKeys(l *listenKeyExpiries, a asset.Item) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	expiries := l.awaiting[a]
	if len(expiries) == 0 {
		return nil
	}
	listenKeys := make([]string, len(expiries))
	for i := range expiries {
		listenKeys[i] = expiries[i].listenKey
	}
	return listenKeys
}

// listenKeyRenewals returns the ListenKeyRenewed events among payloads, in order
func listenKeyRenewals(payloads []any) []any {
	var renewals []any
	for _, payload := range payloads {
		if renewal, ok := payload.(ListenKeyRenewed); ok {
			renewals = append(renewals, renewal)
		}
	}
	return renewals
}

// TestRenewUserDataStream ensures that a failed renewal of an expired listen key is tried again while the stream is
// subscribed, as no user data arrives until one succeeds, beside any subscription retry of the asset, and that the
// retries end once one has succeeded or the stream is no longer subscribed, without undoing an unsubscription made
// during the renewal's or a retry's request
func TestRenewUserDataStream(t *testing.T) {
	t.Parallel()
	renewing := func(ex *Exchange) bool {
		ex.userDataRetry.mu.Lock()
		defer ex.userDataRetry.mu.Unlock()
		_, ok := ex.userDataRetry.renewing[asset.USDTMarginedFutures]
		return ok
	}
	expire := func(t *testing.T, ex *Exchange, conn websocket.Connection) {
		t.Helper()
		require.NoError(t, ex.processListenKeyExpired(t.Context(), conn, listenKeyExpiredFrame("expired"), asset.USDTMarginedFutures), "the expiry must be handled")
	}
	expired := &ListenKeyExpired{EventType: "listenKeyExpired", EventTime: fixtureTime(1791284812500), ListenKey: "expired", Asset: asset.USDTMarginedFutures}
	for _, tc := range []struct {
		name  string
		fails func(n int32) bool
		// end, when set, leaves the stream no longer subscribed once a retry has failed
		end func(*testing.T, *Exchange, websocket.Connection, *subscription.Subscription)
	}{
		{"renewed after a failure", func(n int32) bool { return n == 2 }, nil},
		{"given up once unsubscribed", func(n int32) bool { return n > 1 }, func(t *testing.T, ex *Exchange, conn websocket.Connection, s *subscription.Subscription) {
			t.Helper()
			require.NoError(t, ex.Websocket.RemoveSubscriptions(conn, s), "RemoveSubscriptions must not error")
		}},
		{"given up while unsubscribing", func(n int32) bool { return n > 1 }, func(t *testing.T, _ *Exchange, _ websocket.Connection, s *subscription.Subscription) {
			t.Helper()
			// An unsubscription of the stream under way leaves it registered as unsubscribing
			require.NoError(t, s.SetState(subscription.UnsubscribingState), "SetState must not error")
		}},
		{"given up once a failed unsubscription ended the stream", func(n int32) bool { return n > 1 }, func(t *testing.T, ex *Exchange, conn websocket.Connection, s *subscription.Subscription) {
			t.Helper()
			require.Error(t, ex.UnsubscribeUserData(t.Context(), conn, subscription.List{s}), "UnsubscribeUserData must report its failed request")
			require.Equal(t, subscription.UnsubscribedState, s.State(), "the failed unsubscription must end the stream")
			require.Nil(t, ex.Websocket.GetSubscription(s), "the failed unsubscription must remove the stream")
		}},
		{"given up while subscribed afresh", func(n int32) bool { return n > 1 }, func(t *testing.T, _ *Exchange, _ websocket.Connection, s *subscription.Subscription) {
			t.Helper()
			// A subscription of the stream under way subscribes its own listen key
			require.NoError(t, s.SetState(subscription.SubscribingState), "SetState must not error")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, conn, s, recorder, requests := newRenewalTestExchange(t, func(n int32, w http.ResponseWriter, _ *http.Request) {
				writeListenKeyReply(t, w, tc.fails(n))
			})
			expire(t, ex, conn)
			if tc.end == nil {
				require.Eventually(t, func() bool { return len(recorder.recorded()) == 2 }, 30*time.Second, time.Millisecond, "the renewed listen key must be subscribed")
			} else {
				require.Eventually(t, func() bool { return requests.Load() >= 4 }, 30*time.Second, time.Millisecond, "the failed renewal must be tried again")
				tc.end(t, ex, conn, s)
			}
			require.Eventually(t, func() bool { return !renewing(ex) }, 30*time.Second, time.Millisecond, "the renewal must stop being tried")
			// The retry has ended, so every relay it makes has been made: the expiry, the failure of each attempt and, once
			// one succeeds, the expiry's answer
			relayed := relayedPayloads(ex)
			require.NotEmpty(t, relayed, "the expiry must be relayed")
			assert.Equal(t, expired, relayed[0], "the expiry should be relayed first")
			failures := relayed[1:]
			if tc.end == nil {
				require.Len(t, relayed, 3, "the expiry, the renewal's failure and the expiry's answer alone must be relayed")
				assert.Equal(t, ListenKeyRenewed{Asset: asset.USDTMarginedFutures, ExpiredListenKey: "expired"}, relayed[2], "a renewal that succeeds on a retry should answer the expiry once")
				failures = relayed[1:2]
				assert.Equal(t, int32(3), requests.Load(), "the renewal should be tried until it succeeds, and no more")
				requests := recorder.recorded()
				require.Len(t, requests, 2, "the renewed listen key must be subscribed once")
				assert.Equal(t, DerivativesStreamRequest{Method: "SUBSCRIBE", Params: []any{testListenKey}, ID: requests[1].ID}, requests[1], "the retry should subscribe the new listen key")
				assert.Empty(t, awaitingListenKeys(&ex.listenKeyExpiries, asset.USDTMarginedFutures), "the answered expiry should no longer await a ListenKeyRenewed")
			} else {
				assert.Len(t, recorder.recorded(), 1, "a stream no longer subscribed should not be subscribed again")
				assert.Equal(t, []string{"expired"}, awaitingListenKeys(&ex.listenKeyExpiries, asset.USDTMarginedFutures), "the expiry should await the stream's next subscription")
			}
			require.NotEmpty(t, failures, "the failed attempts must be relayed")
			for _, payload := range failures {
				err, ok := payload.(error)
				if assert.True(t, ok, "a failed attempt should relay an error") {
					assert.ErrorIs(t, err, errListenKeyExpired, "a failed attempt should relay its failure as the expiry's renewal's")
				}
			}
		})
	}

	t.Run("tried again after the context that asked for it ends", func(t *testing.T) {
		t.Parallel()
		// A keepalive loop's context ends with the loop, which a replacement of its subscription ends while the stream stays
		// wanted
		ctx, cancel := context.WithCancel(t.Context())
		// Listen key request 1 is the first subscription's, 2 the renewal's and 3 and 4 its retry's. The retry makes one
		// request at a time, so holding request 3 until ctx is cancelled after the check keeps it from succeeding before
		// then, and failing request 3 leaves its success to a request made after cancellation. If the hold's 30 s deadline
		// ends it instead, the case fails
		ex, conn, _, recorder, requests := newRenewalTestExchange(t, func(n int32, w http.ResponseWriter, _ *http.Request) {
			if n == 3 {
				select {
				case <-ctx.Done():
				case <-time.After(30 * time.Second):
					assert.Fail(t, "the retry's listen key request should be released once the renewal has been checked")
				}
			}
			writeListenKeyReply(t, w, n == 2 || n == 3)
		})
		ex.userDataRetry.mu.Lock()
		ex.userDataRetry.delay = 50 * time.Millisecond
		ex.userDataRetry.mu.Unlock()
		ex.renewUserDataStream(ctx, conn, asset.USDTMarginedFutures, errTestRetryAttempt)
		require.True(t, renewing(ex), "the failed renewal must be tried again")
		cancel()
		require.Eventually(t, func() bool { return len(recorder.recorded()) == 2 }, 30*time.Second, time.Millisecond, "the renewal must be tried again after the context that asked for it ends")
		require.Eventually(t, func() bool { return !renewing(ex) }, 30*time.Second, time.Millisecond, "the renewal must stop being tried")
		assert.Equal(t, int32(4), requests.Load(), "the renewal should be tried until it succeeds, and no more")
		// The retry has ended, so every relay it makes has been made: the renewal's failure and its first retry's, and no
		// ListenKeyRenewed, as no expiry awaits one
		relayed := relayedPayloads(ex)
		require.Len(t, relayed, 2, "the two failed attempts alone must be relayed")
		for _, payload := range relayed {
			err, ok := payload.(error)
			if assert.True(t, ok, "a failed attempt should relay an error") {
				assert.ErrorIs(t, err, errTestRetryAttempt, "a failed attempt should relay its failure as the renewal's")
			}
		}
	})

	t.Run("a ListenKeyRenewed DataHandler refuses neither fails nor repeats the renewal", func(t *testing.T) {
		t.Parallel()
		ex, conn, _, recorder, requests := newRenewalTestExchange(t, func(_ int32, w http.ResponseWriter, _ *http.Request) {
			writeListenKeyReply(t, w, false)
		})
		awaitListenKeyExpiry(t, ex)
		var filled int
		for ex.Websocket.DataHandler.Send(t.Context(), filled) == nil {
			filled++
		}
		// A successful renewal returns once it has relayed, so it is checked as it returns
		ex.renewUserDataStream(t.Context(), conn, asset.USDTMarginedFutures, errListenKeyExpired)
		assert.False(t, renewing(ex), "the renewal should not be tried again")
		assert.Equal(t, int32(2), requests.Load(), "the renewal should request one listen key")
		assert.Len(t, recorder.recorded(), 2, "the renewal should subscribe once")
		assert.Empty(t, awaitingListenKeys(&ex.listenKeyExpiries, asset.USDTMarginedFutures), "the expiry should be answered though its ListenKeyRenewed was refused")
		relayed := relayedPayloads(ex)
		assert.Len(t, relayed, filled, "DataHandler should hold only what filled it")
		assert.Empty(t, listenKeyRenewals(relayed), "the refused ListenKeyRenewed should not be relayed later")
	})

	t.Run("requests no listen key once the stream is no longer subscribed", func(t *testing.T) {
		t.Parallel()
		// Listen key request 1 is the first subscription's and 2 the renewal's, refused once the stream is no longer
		// subscribed, so the retry finds it unsubscribed before its first attempt
		held := newHeldRequest()
		ex, conn, s, recorder, requests := newRenewalTestExchange(t, func(n int32, w http.ResponseWriter, _ *http.Request) {
			if n == 2 {
				held.hold()
			}
			writeListenKeyReply(t, w, n > 1)
		})
		expire(t, ex, conn)
		waitFor(t, held.entered, "the renewal must request its listen key")
		require.NoError(t, ex.Websocket.RemoveSubscriptions(conn, s), "RemoveSubscriptions must not error")
		close(held.release)
		var reported bool
		require.Eventually(t, func() bool {
			for _, p := range relayedPayloads(ex) {
				if _, ok := p.(error); ok {
					reported = true
				}
			}
			return reported && !renewing(ex)
		}, 30*time.Second, time.Millisecond, "the failed renewal must be reported and stop being tried")
		assert.Never(t, func() bool { return requests.Load() != 2 }, 100*time.Millisecond, time.Millisecond, "the renewal should request no listen key once the stream is no longer subscribed")
		assert.Len(t, recorder.recorded(), 1, "a stream no longer subscribed should not be subscribed again")
	})

	t.Run("a retry's request under way is cancelled when the websocket shuts down", func(t *testing.T) {
		t.Parallel()
		// Listen key request 1 is the first subscription's, 2 the renewal's and 3 its retry's, held until the case ends
		held := newHeldRequest()
		ex, conn, _, recorder, _ := newRenewalTestExchange(t, func(n int32, w http.ResponseWriter, _ *http.Request) {
			if n == 3 {
				held.hold()
			}
			writeListenKeyReply(t, w, n > 1)
		})
		ex.renewUserDataStream(t.Context(), conn, asset.USDTMarginedFutures, errTestRetryAttempt)
		waitFor(t, held.entered, "the failed renewal must be tried again")
		require.NoError(t, shutdownWithin(ex), "Shutdown must not wait for the renewal's request under way")
		close(held.release)
		assert.False(t, renewing(ex), "the renewal should stop being tried once the websocket shuts down")
		assert.Len(t, recorder.recorded(), 1, "the cancelled renewal should subscribe nothing")
	})

	t.Run("renewed beside a subscription retry", func(t *testing.T) {
		t.Parallel()
		ex, conn, _, recorder, requests := newRenewalTestExchange(t, func(n int32, w http.ResponseWriter, _ *http.Request) {
			writeListenKeyReply(t, w, n == 2)
		})
		// A subscription retry of the asset on the connection, as a failed subscription leaves, ends without renewing the
		// stream once it finds the stream subscribed
		held, release := make(chan struct{}), make(chan struct{})
		ex.retryUserDataSubscription(t.Context(), conn, asset.USDTMarginedFutures, asset.USDTMarginedFutures, true, func(ctx context.Context) (bool, error) {
			close(held)
			select {
			case <-release:
			case <-ctx.Done():
			}
			return true, nil
		})
		select {
		case <-held:
		case <-time.After(30 * time.Second):
			require.Fail(t, "the subscription retry must start")
		}
		expire(t, ex, conn)
		require.Eventually(t, func() bool { return len(recorder.recorded()) == 2 }, 30*time.Second, time.Millisecond, "the renewal must be tried again beside the subscription retry")
		close(release)
		require.Eventually(t, func() bool { return !renewing(ex) }, 30*time.Second, time.Millisecond, "the renewal must stop being tried")
		assert.Equal(t, int32(3), requests.Load(), "the renewal should be tried until it succeeds, and no more")
	})

	for _, tc := range []struct {
		name string
		// held is the listen key request answered only once the stream has been, or is being, unsubscribed: the
		// renewal's own, or the first retry's after the renewal's request fails
		held int32
		// unsubscribing keeps the unsubscription's own listen key request waiting until the renewal has returned
		unsubscribing bool
	}{
		{name: "an unsubscription during the renewal's request is not undone", held: 2},
		{name: "an unsubscription under way when the renewal's key arrives is not undone", held: 2, unsubscribing: true},
		{name: "an unsubscription during a retry's request is not undone", held: 3},
		{name: "an unsubscription under way when a retry's key arrives is not undone", held: 3, unsubscribing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			entered, releaseRenewal := make(chan struct{}), make(chan struct{})
			unsubscriptionRequested, releaseUnsubscription := make(chan struct{}), make(chan struct{})
			ex, conn, s, recorder, _ := newRenewalTestExchange(t, func(n int32, w http.ResponseWriter, r *http.Request) {
				var release chan struct{}
				switch {
				case n == tc.held:
					close(entered)
					release = releaseRenewal
				case n == tc.held+1 && tc.unsubscribing:
					close(unsubscriptionRequested)
					release = releaseUnsubscription
				}
				if release != nil {
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
				}
				writeListenKeyReply(t, w, n > 1 && n < tc.held)
			})
			// The renewal is run here rather than from an expiry, so that the test can wait for it to return
			awaitListenKeyExpiry(t, ex)
			renewed := make(chan struct{})
			go func() {
				defer close(renewed)
				ex.renewUserDataStream(t.Context(), conn, asset.USDTMarginedFutures, errListenKeyExpired)
			}()
			select {
			case <-entered:
			case <-time.After(30 * time.Second):
				require.FailNow(t, "the held listen key request must be made")
			}
			unsubscribed := make(chan error, 1)
			go func() { unsubscribed <- ex.UnsubscribeUserData(t.Context(), conn, subscription.List{s}) }()
			waitUnsubscribed := func() {
				t.Helper()
				select {
				case err := <-unsubscribed:
					require.NoError(t, err, "UnsubscribeUserData must not error")
				case <-time.After(30 * time.Second):
					require.FailNow(t, "the unsubscription must return")
				}
			}
			if tc.unsubscribing {
				select {
				case <-unsubscriptionRequested:
				case <-time.After(30 * time.Second):
					require.FailNow(t, "the unsubscription must request a listen key")
				}
			} else {
				waitUnsubscribed()
			}
			close(releaseRenewal)
			select {
			case <-renewed:
			case <-time.After(30 * time.Second):
				require.FailNow(t, "the renewal must return")
			}
			require.Eventually(t, func() bool { return !renewing(ex) }, 30*time.Second, time.Millisecond, "the renewal must stop being tried")
			if tc.unsubscribing {
				close(releaseUnsubscription)
				waitUnsubscribed()
			}
			recorded := recorder.recorded()
			methods := make([]string, 0, len(recorded))
			for _, req := range recorded {
				methods = append(methods, req.Method)
			}
			assert.Equal(t, []string{"SUBSCRIBE", "UNSUBSCRIBE"}, methods, "the renewal should not subscribe the stream unsubscribed during its request")
			assert.Empty(t, listenKeyRenewals(relayedPayloads(ex)), "a renewal whose key arrives after the stream was unsubscribed should relay no ListenKeyRenewed")
			assert.Equal(t, []string{"expired"}, awaitingListenKeys(&ex.listenKeyExpiries, asset.USDTMarginedFutures), "the expiry should await the stream's next subscription")
		})
	}

	t.Run("an expiry joining a retry for another reason is answered when the retry succeeds", func(t *testing.T) {
		t.Parallel()
		// Listen key request 1 is the first subscription's, 2 the keepalive renewal's, refused, 3 its retry's, held until
		// the expiry of the first subscription's key has been handled and its renewal, 4, has been refused too, and then
		// answered with the key that replaces it
		held := newHeldRequest()
		ex, conn, _, _, _ := newRenewalTestExchange(t, func(n int32, w http.ResponseWriter, _ *http.Request) {
			if n == 3 {
				held.hold()
				_, err := w.Write([]byte(`{"listenKey":"renewed"}`))
				assert.NoError(t, err, "Write should not error")
				return
			}
			writeListenKeyReply(t, w, n == 2 || n == 4)
		})
		ex.renewUserDataStream(t.Context(), conn, asset.USDTMarginedFutures, errTestRetryAttempt)
		waitFor(t, held.entered, "the failed renewal must be tried again")
		require.NoError(t, ex.processListenKeyExpired(t.Context(), conn, listenKeyExpiredFrame(testListenKey), asset.USDTMarginedFutures), "the expiry must be handled")
		var relayed []any
		require.Eventually(t, func() bool {
			relayed = append(relayed, relayedPayloads(ex)...)
			return slices.ContainsFunc(relayed, func(p any) bool {
				err, ok := p.(error)
				return ok && errors.Is(err, errListenKeyExpired)
			})
		}, 30*time.Second, time.Millisecond, "the expiry's refused renewal must be reported")
		close(held.release)
		require.Eventually(t, func() bool { return !renewing(ex) }, 30*time.Second, time.Millisecond, "the retry must stop being tried once it succeeds")
		assert.Equal(t, []any{ListenKeyRenewed{Asset: asset.USDTMarginedFutures, ExpiredListenKey: testListenKey}}, listenKeyRenewals(append(relayed, relayedPayloads(ex)...)), "the retry's subscription, whose key replaces the one that ended, should answer the expiry once")
	})
}

func TestRenewListenKey(t *testing.T) {
	t.Parallel()
	refused := func(req *DerivativesStreamRequest) []byte {
		return fmt.Appendf(nil, `{"error":{"code":2,"msg":"Invalid request"},"id":%d}`, req.ID)
	}
	for _, tc := range []struct {
		name   string
		a      asset.Item
		reason error
		reply  func(*DerivativesStreamRequest) []byte
		// returned is a listen key Binance returned for the asset before the renewal, if any
		returned string
		// awaiting are the listen keys of the expiries awaiting a ListenKeyRenewed before the renewal
		awaiting []string
		// acknowledged runs once Binance has acknowledged the renewal's subscription, before the renewal takes the
		// acknowledgement, as when the reader handles an expiry that arrived after it, given the account's API key
		acknowledged func(ex *Exchange, account string)
		// wanted answers the renewal's checks in turn, once its listen key arrives and once its subscription is
		// acknowledged, each answering true when unset
		wanted []bool
		// fullRelay fills DataHandler before the renewal
		fullRelay     bool
		err           error
		subscribed    bool
		renewed       []string
		awaitingAfter []string
	}{
		{name: "an awaiting expiry is answered", a: asset.USDTMarginedFutures, reason: errListenKeyExpired, awaiting: []string{"expired"}, subscribed: true, renewed: []string{"expired"}},
		{name: "a renewal for another reason answers an awaiting expiry", a: asset.USDTMarginedFutures, reason: errTestRetryAttempt, awaiting: []string{"expired"}, subscribed: true, renewed: []string{"expired"}},
		{name: "each awaiting expiry is answered once in order", a: asset.USDTMarginedFutures, reason: errListenKeyExpired, awaiting: []string{"first", "second"}, subscribed: true, renewed: []string{"first", "second"}},
		{name: "a renewal with no expiry awaiting is not reported", a: asset.USDTMarginedFutures, reason: errListenKeyExpired, subscribed: true},
		{name: "an expiry of the key it subscribed recorded as acknowledged awaits a replacement", a: asset.USDTMarginedFutures, reason: errTestRetryAttempt, returned: testListenKey, acknowledged: func(ex *Exchange, _ string) { ex.listenKeyExpiries.add(asset.USDTMarginedFutures, testListenKey) }, subscribed: true, awaitingAfter: []string{testListenKey}},
		{name: "an expiry of the key it replaces recorded as acknowledged is answered", a: asset.USDTMarginedFutures, reason: errTestRetryAttempt, returned: "expired", acknowledged: func(ex *Exchange, _ string) { ex.listenKeyExpiries.add(asset.USDTMarginedFutures, "expired") }, subscribed: true, renewed: []string{"expired"}},
		{name: "an expiry of a key returned since it requested its own awaits a replacement", a: asset.USDTMarginedFutures, reason: errTestRetryAttempt, returned: "expired", acknowledged: func(ex *Exchange, account string) {
			ex.listenKeyExpiries.returned(asset.USDTMarginedFutures, "newer", ex.listenKeyExpiries.requesting(account))
			ex.listenKeyExpiries.add(asset.USDTMarginedFutures, "newer")
		}, subscribed: true, awaitingAfter: []string{"newer"}},
		{name: "an earlier expiry is answered while one of the key it subscribed awaits", a: asset.USDTMarginedFutures, reason: errListenKeyExpired, returned: testListenKey, awaiting: []string{"expired"}, acknowledged: func(ex *Exchange, _ string) { ex.listenKeyExpiries.add(asset.USDTMarginedFutures, testListenKey) }, subscribed: true, renewed: []string{"expired"}, awaitingAfter: []string{testListenKey}},
		{name: "a stream no longer wanted is neither subscribed nor reported", a: asset.USDTMarginedFutures, reason: errListenKeyExpired, awaiting: []string{"expired"}, wanted: []bool{false}, awaitingAfter: []string{"expired"}},
		{name: "a stream no longer wanted once subscribed is not reported", a: asset.USDTMarginedFutures, reason: errListenKeyExpired, awaiting: []string{"expired"}, wanted: []bool{true, false}, subscribed: true, awaitingAfter: []string{"expired"}},
		{name: "a renewal without a listen key is not reported", a: asset.Spot, reason: errListenKeyExpired, awaiting: []string{"expired"}, err: asset.ErrNotSupported, awaitingAfter: []string{"expired"}},
		{name: "a refused subscription is not reported", a: asset.USDTMarginedFutures, reason: errListenKeyExpired, awaiting: []string{"expired"}, reply: refused, err: errStreamRequestRejected, subscribed: true, awaitingAfter: []string{"expired"}},
		{name: "a full DataHandler does not fail the renewal", a: asset.USDTMarginedFutures, reason: errListenKeyExpired, awaiting: []string{"expired"}, fullRelay: true, subscribed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// The stream server reads ex and account only once the renewal has sent its subscription, after both are set
			var ex *Exchange
			var account string
			recorder := &streamRequestRecorder{reply: func(req *DerivativesStreamRequest) []byte {
				if tc.acknowledged != nil {
					tc.acknowledged(ex, account)
				}
				if tc.reply != nil {
					return tc.reply(req)
				}
				return nil
			}}
			ex = newDerivativesWsTestExchange(t, recorder)
			conn, err := ex.Websocket.GetConnection(usdtmPrivateFilter)
			require.NoError(t, err, "GetConnection must not error")
			account = accountKey(t, ex)
			ex.listenKeyExpiries.requesting(account)
			if tc.returned != "" {
				returnListenKey(t, ex, tc.a, tc.returned)
			}
			for _, listenKey := range tc.awaiting {
				ex.listenKeyExpiries.add(tc.a, listenKey)
			}
			var filled int
			if tc.fullRelay {
				for ex.Websocket.DataHandler.Send(t.Context(), filled) == nil {
					filled++
				}
			}
			var checks int
			wanted := func() bool {
				checks++
				return checks > len(tc.wanted) || tc.wanted[checks-1]
			}
			err = ex.renewListenKey(t.Context(), conn, tc.a, tc.reason, wanted)
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err, "renewListenKey must return the cause of the failed renewal")
				assert.ErrorIs(t, err, tc.reason, "renewListenKey should return the failure as the renewal's after its reason")
			} else {
				require.NoError(t, err, "renewListenKey must not error")
			}
			requests := recorder.recorded()
			if tc.subscribed {
				require.Len(t, requests, 1, "the renewal must subscribe once")
				assert.Equal(t, DerivativesStreamRequest{Method: "SUBSCRIBE", Params: []any{testListenKey}, ID: requests[0].ID}, requests[0], "the renewal should subscribe the new listen key")
			} else {
				assert.Empty(t, requests, "the renewal should subscribe nothing")
			}
			relayed := relayedPayloads(ex)
			if tc.fullRelay {
				assert.Len(t, relayed, filled, "a full DataHandler should keep only what filled it")
				relayed = slices.DeleteFunc(relayed, func(p any) bool { _, ok := p.(int); return ok })
			}
			if len(tc.renewed) == 0 {
				assert.Empty(t, relayed, "the renewal should report nothing")
			} else {
				renewals := make([]any, len(tc.renewed))
				for i, listenKey := range tc.renewed {
					renewals[i] = ListenKeyRenewed{Asset: tc.a, ExpiredListenKey: listenKey}
				}
				assert.Equal(t, renewals, relayed, "the renewal should answer each expiry its key replaces once, in order")
			}
			assert.Equal(t, tc.awaitingAfter, awaitingListenKeys(&ex.listenKeyExpiries, tc.a), "an expiry should await a ListenKeyRenewed until one is relayed for it")
		})
	}
}

func TestPinCredentials(t *testing.T) {
	t.Parallel()
	t.Run("pins the exchange's credentials", func(t *testing.T) {
		t.Parallel()
		ex := newTradingTestExchange(t, func(http.ResponseWriter, *http.Request) {})
		ctx, creds, err := ex.pinCredentials(t.Context())
		require.NoError(t, err, "pinCredentials must not error")
		assert.Equal(t, "test-key", creds.Key, "pinCredentials should return the exchange's credentials")
		ex.SetCredentials(&accounts.Credentials{Key: "other-key", Secret: "other-secret"})
		pinned, err := ex.GetCredentials(ctx)
		require.NoError(t, err, "GetCredentials must not error")
		assert.Equal(t, "test-key", pinned.Key, "a request under the context should sign with the credentials pinned")
	})

	t.Run("pins a context's credentials", func(t *testing.T) {
		t.Parallel()
		ex := newTradingTestExchange(t, func(http.ResponseWriter, *http.Request) {})
		store := new(accounts.ContextCredentialsStore)
		store.Load(&accounts.Credentials{Key: "other-key", Secret: "other-secret"})
		ctx, creds, err := ex.pinCredentials(context.WithValue(t.Context(), accounts.ContextCredentialsFlag, store))
		require.NoError(t, err, "pinCredentials must not error")
		assert.Equal(t, "other-key", creds.Key, "pinCredentials should return the context's credentials")
		store.Load(&accounts.Credentials{Key: "third-key", Secret: "third-secret"})
		pinned, err := ex.GetCredentials(ctx)
		require.NoError(t, err, "GetCredentials must not error")
		assert.Equal(t, "other-key", pinned.Key, "a request under the context should sign with the credentials pinned")
	})

	t.Run("refuses without credentials", func(t *testing.T) {
		t.Parallel()
		ex := newTradingTestExchange(t, func(http.ResponseWriter, *http.Request) {})
		ex.SkipAuthCheck, ex.API.AuthenticatedSupport = false, true
		ex.SetCredentials(&accounts.Credentials{})
		ctx, _, err := ex.pinCredentials(t.Context())
		assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "pinCredentials should refuse without credentials")
		assert.Equal(t, t.Context(), ctx, "pinCredentials should return the context unchanged without credentials")
	})
}

func TestSigningContext(t *testing.T) {
	t.Parallel()
	ex := newTradingTestExchange(t, func(http.ResponseWriter, *http.Request) {})
	configured, other := ex.GetDefaultCredentials(), &accounts.Credentials{Key: "other-key", Secret: "other-secret"}
	ctx := ex.signingContext(t.Context())
	ex.SetCredentials(other)
	creds, err := ex.GetCredentials(ctx)
	require.NoError(t, err, "GetCredentials must not error")
	assert.Equal(t, configured, creds, "every request under the context should sign for the account configured at the call")

	ex.SkipAuthCheck = false
	ex.SetCredentials(nil)
	assert.Equal(t, t.Context(), ex.signingContext(t.Context()), "signingContext should return the context unchanged without credentials")
}

func TestRequestListenKey(t *testing.T) {
	t.Parallel()
	t.Run("a returned key is numbered after what the request found", func(t *testing.T) {
		t.Parallel()
		ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/fapi/v1/listenKey", r.URL.Path, "the request should manage a listen key")
			writeListenKeyReply(t, w, false)
		})
		awaitListenKeyExpiry(t, ex)
		listenKey, req, err := ex.requestListenKey(t.Context(), asset.USDTMarginedFutures)
		require.NoError(t, err, "requestListenKey must not error")
		assert.Equal(t, testListenKey, listenKey, "requestListenKey should return the listen key Binance returned")
		assert.Equal(t, listenKeyRequest{account: "test-key", number: 2}, req, "requestListenKey should return what was recorded before the request")
		assert.Equal(t, []listenKeyEvent{{listenKey: "expired", number: 1}, {listenKey: testListenKey, number: 3}}, ex.listenKeyExpiries.keys[asset.USDTMarginedFutures], "the returned key should be recorded after the request")
		assert.Equal(t, map[string]accounts.Credentials{testListenKey: {Key: "test-key", Secret: "test-secret"}}, ex.listenKeyAccounts.keys, "the returned key should be recorded for the account that requested it")
	})

	t.Run("a failed request records no key", func(t *testing.T) {
		t.Parallel()
		ex := newTradingTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			writeListenKeyReply(t, w, true)
		})
		returnListenKey(t, ex, asset.USDTMarginedFutures, "expired")
		listenKey, req, err := ex.requestListenKey(t.Context(), asset.USDTMarginedFutures)
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "requestListenKey must return the refusal")
		assert.Equal(t, int64(-1001), apiErr.Code, "requestListenKey should return Binance's error code")
		assert.Empty(t, listenKey, "requestListenKey should return no listen key")
		assert.Equal(t, listenKeyRequest{account: "test-key", number: 1}, req, "requestListenKey should return what was recorded before the request")
		assert.Equal(t, []listenKeyEvent{{listenKey: "expired", number: 1}}, ex.listenKeyExpiries.keys[asset.USDTMarginedFutures], "a failed request should record no key")
	})

	t.Run("a request for another account drops the previous account's expiries", func(t *testing.T) {
		t.Parallel()
		ex := newTradingTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			writeListenKeyReply(t, w, false)
		})
		awaitListenKeyExpiry(t, ex)
		ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "other-key", Secret: "other-secret"})
		_, req, err := ex.requestListenKey(ctx, asset.USDTMarginedFutures)
		require.NoError(t, err, "requestListenKey must not error")
		assert.Equal(t, listenKeyRequest{account: "other-key", number: 2}, req, "requestListenKey should make the request for the context's account")
		assert.Empty(t, awaitingListenKeys(&ex.listenKeyExpiries, asset.USDTMarginedFutures), "another account's request should drop the previous account's expiries")
		assert.Equal(t, []listenKeyEvent{{listenKey: testListenKey, number: 3}}, ex.listenKeyExpiries.keys[asset.USDTMarginedFutures], "another account's request should keep only its own key")
		assert.Equal(t, map[string]accounts.Credentials{testListenKey: {Key: "other-key", Secret: "other-secret"}}, ex.listenKeyAccounts.keys, "the returned key should be recorded for the context's account")
	})

	t.Run("a request without credentials leaves the expiries", func(t *testing.T) {
		t.Parallel()
		ex := newTradingTestExchange(t, func(http.ResponseWriter, *http.Request) {
			assert.Fail(t, "nothing should be requested without credentials")
		})
		awaitListenKeyExpiry(t, ex)
		ex.SkipAuthCheck, ex.API.AuthenticatedSupport = false, true
		ex.SetCredentials(&accounts.Credentials{})
		_, _, err := ex.requestListenKey(t.Context(), asset.USDTMarginedFutures)
		require.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "requestListenKey must refuse a request without credentials")
		assert.Equal(t, []string{"expired"}, awaitingListenKeys(&ex.listenKeyExpiries, asset.USDTMarginedFutures), "a refused request should leave the account's expiries awaiting")
	})

	t.Run("an asset without user data streams is refused", func(t *testing.T) {
		t.Parallel()
		ex := newTradingTestExchange(t, func(http.ResponseWriter, *http.Request) {
			assert.Fail(t, "nothing should be requested for an asset without user data streams")
		})
		_, _, err := ex.requestListenKey(t.Context(), asset.Spot)
		require.ErrorIs(t, err, asset.ErrNotSupported, "requestListenKey must refuse an asset without user data streams")
		assert.Empty(t, ex.listenKeyExpiries.keys, "a refused request should record no key")
	})
}

func TestListenKeyAccounts(t *testing.T) {
	t.Parallel()
	first := accounts.Credentials{Key: "first-key", Secret: "first-secret"}
	second := accounts.Credentials{Key: "second-key", Secret: "second-secret", SubAccount: "second-sub-account"}
	recorded := func(t *testing.T) *listenKeyAccounts {
		t.Helper()
		var l listenKeyAccounts
		l.record("first", &first)
		l.record("second", &second)
		return &l
	}

	t.Run("record", func(t *testing.T) {
		t.Parallel()
		l := recorded(t)
		l.record("first again", &first)
		assert.Equal(t, map[string]accounts.Credentials{"first": first, "first again": first, "second": second}, l.keys, "record should keep an account's earlier listen key beside its new one")
		l.record("second", &first)
		assert.Equal(t, first, l.keys["second"], "record should take the credentials a key was last requested with")
		l.mu.Lock()
		assertWaitsFor(t, l.mu.Unlock, func() { l.record("waiting", &first) })
	})

	t.Run("accountContext", func(t *testing.T) {
		t.Parallel()
		ex := newTradingTestExchange(t, func(http.ResponseWriter, *http.Request) {})
		l := recorded(t)
		creds, err := ex.GetCredentials(l.accountContext(t.Context(), []byte(`{"stream":"second","data":{}}`)))
		require.NoError(t, err, "GetCredentials must not error")
		assert.Equal(t, &second, creds, "accountContext should carry the credentials recorded for the frame's listen key")
		for _, frame := range []string{`{"stream":"third","data":{}}`, `{"data":{}}`} {
			assert.Equalf(t, t.Context(), l.accountContext(t.Context(), []byte(frame)), "accountContext should return ctx as it is for %s", frame)
		}
		l.mu.Lock()
		assertWaitsFor(t, l.mu.Unlock, func() { l.accountContext(t.Context(), []byte(`{"stream":"first"}`)) })
	})
}

func TestUserDataStoredForSubscribedAccount(t *testing.T) {
	t.Parallel()
	// A user data stream's events are stored, and the refreshes they start signed, for the account its subscription or
	// listen key was requested with, though SetCredentials has configured another since
	subscribed := &accounts.Credentials{Key: "test-key", Secret: "test-secret", SubAccount: "test-sub-account"}
	configured := &accounts.Credentials{Key: "other-key", Secret: "other-secret"}
	assertStoredForSubscribed := func(t *testing.T, ex *Exchange, a asset.Item, code currency.Code, total float64) {
		t.Helper()
		balance, err := ex.Accounts.GetBalance("", subscribed, a, code)
		if assert.NoError(t, err, "GetBalance should not error for the subscribed account") {
			assert.Equal(t, total, balance.Total, "the balance should be stored for the subscribed account")
		}
		_, err = ex.Accounts.GetBalance("", configured, a, code)
		assert.ErrorIs(t, err, accounts.ErrNoBalances, "nothing should be stored for the account configured since")
	}

	t.Run(asset.Spot.String(), func(t *testing.T) {
		t.Parallel()
		ex := newTradingTestExchange(t, func(_ http.ResponseWriter, r *http.Request) {
			assert.Failf(t, "unexpected request", "%s should not be requested", r.URL.Path)
		})
		conn := &answeredConnection{answer: func(ctx context.Context, _ request.EndpointLimit, _, payload any) ([]byte, error) {
			req, ok := payload.(*WebsocketAPIRequest)
			if !assert.True(t, ok, "a WebSocket API request should be sent") {
				return nil, websocket.ErrSignatureTimeout
			}
			response := fmt.Appendf(nil, `{"id":%q,"status":200,"result":{"subscriptionId":7}}`, req.ID)
			return response, ex.wsHandleSpotAPIData(ctx, new(matchRecordingConnection), response)
		}}
		ex.SetCredentials(subscribed)
		_, err := ex.subscribeUserDataStream(t.Context(), conn)
		require.NoError(t, err, "subscribeUserDataStream must not error")
		ex.SetCredentials(configured)
		event := []byte(`{"subscriptionId":7,"event":{"e":"outboundAccountPosition","E":1791300000001,"u":1791300000000,"B":[{"a":"BTC","f":"0.25","l":"0.01"}]}}`)
		require.NoError(t, ex.wsHandleSpotAPIData(t.Context(), nil, event), "wsHandleSpotAPIData must not error")
		assertStoredForSubscribed(t, ex, asset.Spot, currency.BTC, 0.26)
	})

	orders := map[asset.Item]string{
		asset.USDTMarginedFutures: "BTCUSDT",
		asset.CoinMarginedFutures: "BTCUSD_PERP",
		asset.Options:             "BTC-261030-85000-C",
	}
	for i, tc := range balanceEvents {
		product := userDataRetryProducts[i]
		for _, event := range []struct {
			name, data string
			refreshes  int  // an order event's refresh is confirmed by another
			replaced   bool // another listen key is returned before the event is handled
		}{
			{"balance event", string(tc.walletEvent(tc.restTotal)), 1, false},
			{"balance event of a replaced listen key", string(tc.walletEvent(tc.restTotal)), 1, true},
			{"order event", `{"e":"ORDER_TRADE_UPDATE","E":1791300000001,"T":1791300000000,"o":{"s":"` + orders[tc.a] + `","S":"BUY","o":"LIMIT","f":"GTC","q":"1","p":"500","x":"NEW","X":"NEW","i":33,"T":1791300000000}}`, 2, false},
		} {
			t.Run(tc.a.String()+" "+event.name, func(t *testing.T) {
				t.Parallel()
				require.Equal(t, tc.a, product.a, "the balance event must be the product's")
				var mu sync.Mutex
				var signers []string
				listenKeys := []string{testListenKey, "another-listen-key"}
				serveBalances := serveBalanceRefreshReplies(t)
				ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					defer mu.Unlock()
					if r.URL.Path == product.keyPath {
						_, err := fmt.Fprintf(w, `{"listenKey":%q}`, listenKeys[0])
						assert.NoError(t, err, "Write should not error")
						listenKeys = listenKeys[1:]
						return
					}
					signers = append(signers, r.Header.Get("X-MBX-APIKEY"))
					serveBalances(w, r)
				})
				connectBalanceRefreshes(t, ex)
				ex.SetCredentials(subscribed)
				_, _, err := ex.requestListenKey(t.Context(), tc.a)
				require.NoError(t, err, "requestListenKey must not error")
				if event.replaced {
					_, _, err = ex.requestListenKey(t.Context(), tc.a)
					require.NoError(t, err, "requestListenKey must not error for the listen key's replacement")
				}
				ex.SetCredentials(configured)
				require.NoError(t, product.handle(ex, t.Context(), nil, []byte(`{"stream":"`+testListenKey+`","data":`+event.data+`}`)), "handling the event must not error")
				require.Eventually(t, func() bool {
					mu.Lock()
					defer mu.Unlock()
					return len(signers) == event.refreshes
				}, 30*time.Second, time.Millisecond, "the event must refresh the balances")
				assertStoredForSubscribed(t, ex, tc.a, tc.code, tc.restTotal)
				mu.Lock()
				defer mu.Unlock()
				for _, signer := range signers {
					assert.Equal(t, subscribed.Key, signer, "each refresh should be signed for the subscribed account")
				}
			})
		}
	}
}

func TestListenKeyExpiriesRequesting(t *testing.T) {
	t.Parallel()
	var expiries listenKeyExpiries
	assert.Equal(t, listenKeyRequest{account: "account"}, expiries.requesting("account"), "requesting should find nothing before anything is recorded")
	expiries.returned(asset.USDTMarginedFutures, "first", listenKeyRequest{account: "account"})
	expiries.add(asset.Margin, "margin")
	assert.Equal(t, listenKeyRequest{account: "account", number: 2}, expiries.requesting("account"), "requesting should count every asset's returned keys and expiries")
	assert.Equal(t, []string{"margin"}, awaitingListenKeys(&expiries, asset.Margin), "a request for the same account should keep its expiries")
	assert.Equal(t, listenKeyRequest{account: "other", number: 2}, expiries.requesting("other"), "requesting should keep numbering for another account")
	assert.Empty(t, expiries.awaiting, "a request for another account should drop the previous account's expiries")
	assert.Empty(t, expiries.keys, "a request for another account should drop the previous account's keys")
}

func TestListenKeyExpiriesReturned(t *testing.T) {
	t.Parallel()
	t.Run("keys are kept per asset, numbered as first returned", func(t *testing.T) {
		t.Parallel()
		var expiries listenKeyExpiries
		req := expiries.requesting("account")
		expiries.returned(asset.USDTMarginedFutures, "first", req)
		expiries.returned(asset.Margin, "margin", req)
		expiries.returned(asset.USDTMarginedFutures, "second", req)
		expiries.returned(asset.USDTMarginedFutures, "first", req)
		assert.Equal(t, map[asset.Item][]listenKeyEvent{
			asset.USDTMarginedFutures: {{listenKey: "first", number: 1}, {listenKey: "second", number: 3}},
			asset.Margin:              {{listenKey: "margin", number: 2}},
		}, expiries.keys, "returned should keep each asset's keys in order, numbered as first returned")
		assert.Empty(t, expiries.awaiting, "returned should record no expiry")
	})

	t.Run("a request for another account records nothing", func(t *testing.T) {
		t.Parallel()
		var expiries listenKeyExpiries
		req := expiries.requesting("account")
		expiries.requesting("other")
		expiries.returned(asset.USDTMarginedFutures, "first", req)
		assert.Empty(t, expiries.keys, "returned should record no key of a request for an account other than the current one")
	})

	t.Run("only the last keys are kept", func(t *testing.T) {
		t.Parallel()
		var expiries listenKeyExpiries
		req := expiries.requesting("account")
		want := make([]listenKeyEvent, 0, maxReturnedListenKeys)
		for i := range maxReturnedListenKeys + 1 {
			listenKey := "key" + strconv.Itoa(i)
			expiries.returned(asset.USDTMarginedFutures, listenKey, req)
			if i > 0 {
				want = append(want, listenKeyEvent{listenKey: listenKey, number: uint64(i) + 1})
			}
		}
		assert.Equal(t, want, expiries.keys[asset.USDTMarginedFutures], "returned should keep only the last keys, oldest first")
	})
}

func TestListenKeyExpiriesAdd(t *testing.T) {
	t.Parallel()
	var expiries listenKeyExpiries
	expiries.add(asset.USDTMarginedFutures, "first")
	expiries.add(asset.Margin, "margin")
	expiries.add(asset.USDTMarginedFutures, "")
	expiries.add(asset.USDTMarginedFutures, "first")
	expiries.add(asset.USDTMarginedFutures, "second")
	assert.Equal(t, map[asset.Item][]listenKeyEvent{
		asset.USDTMarginedFutures: {{listenKey: "first", number: 1}, {listenKey: "first", number: 3}, {listenKey: "second", number: 4}},
		asset.Margin:              {{listenKey: "margin", number: 2}},
	}, expiries.awaiting, "add should keep each expiry naming a key, numbered across assets, in order")
	assert.Equal(t, uint64(4), expiries.numbered, "add should number only the expiries it keeps")
}

func TestListenKeyExpiriesAnswer(t *testing.T) {
	t.Parallel()
	evicted := make([]string, maxReturnedListenKeys+1)
	for i := range evicted {
		evicted[i] = "key" + strconv.Itoa(i)
	}
	for _, tc := range []struct {
		name string
		// returned are the listen keys Binance returned before the subscription's request, and returnedSince those
		// returned since, in order
		returned, returnedSince []string
		// before and since are the listen keys of the expiries recorded before the request and since
		before, since []string
		// otherAccount makes a request for another account after the subscription's
		otherAccount bool
		listenKey    string
		answered     []string
		awaiting     []string
	}{
		{name: "nothing awaits", listenKey: "new"},
		{name: "expiries recorded before the request are answered in order", before: []string{"older", "old"}, listenKey: "new", answered: []string{"older", "old"}},
		{name: "an expiry of a key returned before the request is answered", returned: []string{"old"}, since: []string{"old"}, listenKey: "new", answered: []string{"old"}},
		{name: "an expiry of a key returned before an older key is returned again is answered", returned: []string{"older", "old", "older"}, returnedSince: []string{"older"}, since: []string{"old"}, listenKey: "new", answered: []string{"old"}},
		{name: "an expiry of a key returned before the request and again since is answered", returned: []string{"old"}, returnedSince: []string{"old"}, since: []string{"old"}, listenKey: "new", answered: []string{"old"}},
		{name: "an expiry of the key it subscribed awaits", returned: []string{"old"}, since: []string{"old"}, listenKey: "old", awaiting: []string{"old"}},
		{name: "an expiry of the key it subscribed recorded before the request awaits", before: []string{"old"}, listenKey: "old", awaiting: []string{"old"}},
		{name: "an expiry of a key returned since the request awaits", returned: []string{"old"}, returnedSince: []string{"newer"}, since: []string{"newer"}, listenKey: "new", awaiting: []string{"newer"}},
		{name: "an expiry of a key not returned before the request awaits", since: []string{"unknown"}, listenKey: "new", awaiting: []string{"unknown"}},
		{name: "an expiry of a key no longer kept as returned awaits", returned: evicted, since: []string{evicted[0]}, listenKey: "new", awaiting: []string{evicted[0]}},
		{name: "an expiry of the oldest key kept as returned is answered", returned: evicted, since: []string{evicted[1]}, listenKey: "new", answered: []string{evicted[1]}},
		{name: "earlier expiries are answered while one of the key it subscribed awaits", returned: []string{"old"}, before: []string{"older"}, since: []string{"old", "new"}, listenKey: "new", answered: []string{"older", "old"}, awaiting: []string{"new"}},
		{name: "an awaiting expiry keeps a later one it would answer awaiting", returned: []string{"old"}, since: []string{"unknown", "old"}, listenKey: "new", awaiting: []string{"unknown", "old"}},
		{name: "a partial answer keeps every later expiry awaiting in order", returned: []string{"old"}, before: []string{"older"}, since: []string{"new", "unknown", "old"}, listenKey: "new", answered: []string{"older"}, awaiting: []string{"new", "unknown", "old"}},
		{name: "a request for another account answers nothing", before: []string{"old"}, otherAccount: true, since: []string{"other"}, listenKey: "new", awaiting: []string{"other"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var expiries listenKeyExpiries
			first := expiries.requesting("account")
			for _, listenKey := range tc.returned {
				expiries.returned(asset.USDTMarginedFutures, listenKey, first)
			}
			for _, listenKey := range tc.before {
				expiries.add(asset.USDTMarginedFutures, listenKey)
			}
			if !tc.otherAccount {
				expiries.add(asset.Margin, "margin")
			}
			req := expiries.requesting("account")
			if tc.otherAccount {
				expiries.requesting("other")
			}
			for _, listenKey := range tc.returnedSince {
				expiries.returned(asset.USDTMarginedFutures, listenKey, expiries.requesting(expiries.account))
			}
			for _, listenKey := range tc.since {
				expiries.add(asset.USDTMarginedFutures, listenKey)
			}
			assert.Equal(t, tc.answered, expiries.answer(asset.USDTMarginedFutures, tc.listenKey, req), "answer should return the listen keys of the expiries the subscription recovers from, in order")
			assert.Equal(t, tc.awaiting, awaitingListenKeys(&expiries, asset.USDTMarginedFutures), "answer should leave the other expiries awaiting, in order")
			_, kept := expiries.awaiting[asset.USDTMarginedFutures]
			assert.Equal(t, len(tc.awaiting) != 0, kept, "answer should keep the asset only while an expiry awaits")
			if !tc.otherAccount {
				assert.Equal(t, []string{"margin"}, awaitingListenKeys(&expiries, asset.Margin), "answer should leave another asset's expiries")
			}
		})
	}
}

func TestRelayListenKeyRenewed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		awaiting     []string
		disconnected bool
		// fullRelay fills DataHandler before the relay
		fullRelay     bool
		relayed       []any
		awaitingAfter []string
	}{
		{name: "nothing is relayed while no expiry awaits"},
		{name: "each awaiting expiry is answered once in order", awaiting: []string{"first", "second"}, relayed: []any{ListenKeyRenewed{Asset: asset.USDTMarginedFutures, ExpiredListenKey: "first"}, ListenKeyRenewed{Asset: asset.USDTMarginedFutures, ExpiredListenKey: "second"}}},
		{name: "a connection down leaves the expiries awaiting", awaiting: []string{"first"}, disconnected: true, awaitingAfter: []string{"first"}},
		{name: "a full DataHandler loses the notices", awaiting: []string{"first", "second"}, fullRelay: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			conn := newFakeRetryConnection()
			conn.connected.Store(!tc.disconnected)
			ex.listenKeyExpiries.requesting("account")
			for _, listenKey := range tc.awaiting {
				ex.listenKeyExpiries.add(asset.USDTMarginedFutures, listenKey)
			}
			ex.listenKeyExpiries.add(asset.Margin, "margin")
			var filled int
			if tc.fullRelay {
				for ex.Websocket.DataHandler.Send(t.Context(), filled) == nil {
					filled++
				}
			}
			req := ex.listenKeyExpiries.requesting("account")
			wanted := func() bool { return true }
			ex.relayListenKeyRenewed(t.Context(), conn, asset.USDTMarginedFutures, testListenKey, req, wanted)
			ex.relayListenKeyRenewed(t.Context(), conn, asset.USDTMarginedFutures, testListenKey, req, wanted)
			var relayed []any
			var fillers int
			for _, p := range relayedPayloads(ex) {
				if _, ok := p.(int); ok {
					fillers++
					continue
				}
				relayed = append(relayed, p)
			}
			assert.Equal(t, filled, fillers, "DataHandler should keep what filled it")
			assert.Equal(t, tc.relayed, relayed, "relayListenKeyRenewed should relay one ListenKeyRenewed for each awaiting expiry of its asset the subscription recovers from")
			assert.Equal(t, tc.awaitingAfter, awaitingListenKeys(&ex.listenKeyExpiries, asset.USDTMarginedFutures), "relayListenKeyRenewed should take only the expiries it answers or loses")
			assert.Equal(t, []string{"margin"}, awaitingListenKeys(&ex.listenKeyExpiries, asset.Margin), "relayListenKeyRenewed should leave another asset's expiries awaiting")
		})
	}

	first := ListenKeyRenewed{Asset: asset.USDTMarginedFutures, ExpiredListenKey: "first"}
	second := ListenKeyRenewed{Asset: asset.USDTMarginedFutures, ExpiredListenKey: "second"}
	for _, tc := range []struct {
		name string
		// down and unwanted end the second relay's connection or stream while it waits for the first relay
		down, unwanted bool
		relayed        []any
		awaitingAfter  []string
	}{
		{name: "overlapping relays send their notices in the order the expiries were recorded", relayed: []any{first, second}},
		{name: "a relay waiting for another answers nothing once its connection is down", down: true, relayed: []any{first}, awaitingAfter: []string{"second"}},
		{name: "a relay waiting for another answers nothing once its stream is not wanted", unwanted: true, relayed: []any{first}, awaitingAfter: []string{"second"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			registerRelayPauseKey()
			ex := newTestExchange(t)
			conn, waiting := newFakeRetryConnection(), newFakeRetryConnection()
			conn.connected.Store(true)
			waiting.connected.Store(true)
			var unwanted atomic.Bool
			ex.listenKeyExpiries.requesting("account")
			ex.listenKeyExpiries.add(asset.USDTMarginedFutures, "first")
			paused, resume := make(chan struct{}), make(chan struct{})
			ctx := &relayPauseContext{Context: t.Context(), pause: sync.OnceFunc(func() {
				close(paused)
				select {
				case <-resume:
				case <-t.Context().Done():
				}
			})}
			firstDone, secondDone := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(firstDone)
				ex.relayListenKeyRenewed(ctx, conn, asset.USDTMarginedFutures, "new", ex.listenKeyExpiries.requesting("account"), func() bool { return true })
			}()
			waitFor(t, paused, "the first relay must start relaying its notice")
			ex.listenKeyExpiries.add(asset.USDTMarginedFutures, "second")
			go func() {
				defer close(secondDone)
				ex.relayListenKeyRenewed(t.Context(), waiting, asset.USDTMarginedFutures, "newer", ex.listenKeyExpiries.requesting("account"), func() bool { return !unwanted.Load() })
			}()
			assert.Never(t, func() bool { return len(awaitingListenKeys(&ex.listenKeyExpiries, asset.USDTMarginedFutures)) == 0 }, 100*time.Millisecond, time.Millisecond, "the second relay should not answer while the first relays its notice")
			waiting.connected.Store(!tc.down)
			unwanted.Store(tc.unwanted)
			close(resume)
			waitFor(t, firstDone, "the first relay must finish")
			waitFor(t, secondDone, "the second relay must finish")
			assert.Equal(t, tc.relayed, relayedPayloads(ex), "the notices should be relayed in the order their expiries were recorded, by relays still wanted on a connection that is up")
			assert.Equal(t, tc.awaitingAfter, awaitingListenKeys(&ex.listenKeyExpiries, asset.USDTMarginedFutures), "a relay no longer wanted or connected should leave its expiries awaiting")
		})
	}
}

func TestFetchDerivativesOrderbook(t *testing.T) { //nolint:tparallel // the cases share ex and its server, so they run in order while the test runs in parallel
	t.Parallel()
	ex := newDerivativesTestExchange(t)
	srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body string
		switch r.URL.Path {
		case "/fapi/v1/depth", "/dapi/v1/depth":
			assert.Equal(t, "1000", r.URL.Query().Get("limit"), "the futures order book should request 1000 levels")
			body = `{"lastUpdateId":1027024,"E":1589436922972,"T":1589436922959,"bids":[["4.00000000","431.00000000"]],"asks":[["4.00000200","12.00000000"]]}`
		case "/eapi/v1/depth":
			assert.Equal(t, "50", r.URL.Query().Get("limit"), "the options order book should request 50 levels")
			body = `{"T":1762866729358,"lastUpdateId":42788078000,"bids":[["3645.000","1.00"]],"asks":[["3675.000","5.00"]]}`
		default:
			http.NotFound(w, r)
			return
		}
		_, err := w.Write([]byte(body))
		assert.NoError(t, err, "Write should not error")
	}))
	srv.Start()
	for _, u := range []exchange.URL{exchange.RestUSDTMargined, exchange.RestCoinMargined, exchange.RestOptions} {
		require.NoError(t, ex.API.Endpoints.SetRunningURL(u.String(), srv.URL), "SetRunningURL must not error")
	}
	require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")

	// The cases share ex and its server, which the statements after them repoint, so they run in order
	for _, tc := range []struct {
		a    asset.Item
		pair currency.Pair
		exp  *orderbook.Book
	}{
		{asset.USDTMarginedFutures, currency.NewBTCUSDT(), &orderbook.Book{Bids: orderbook.Levels{{Price: 4, Amount: 431}}, Asks: orderbook.Levels{{Price: 4.000002, Amount: 12}}, LastUpdateID: 1027024, LastUpdated: time.UnixMilli(1589436922959)}},
		{asset.CoinMarginedFutures, testCoinMarginedFuturesPair, &orderbook.Book{Bids: orderbook.Levels{{Price: 4, Amount: 431}}, Asks: orderbook.Levels{{Price: 4.000002, Amount: 12}}, LastUpdateID: 1027024, LastUpdated: time.UnixMilli(1589436922959)}},
		{asset.Options, testOptionsPair, &orderbook.Book{Bids: orderbook.Levels{{Price: 3645, Amount: 1}}, Asks: orderbook.Levels{{Price: 3675, Amount: 5}}, LastUpdateID: 42788078000, LastUpdated: time.UnixMilli(1762866729358)}},
	} {
		t.Run(tc.a.String(), func(t *testing.T) {
			book, err := ex.fetchDerivativesOrderbook(t.Context(), tc.pair, tc.a)
			require.NoErrorf(t, err, "fetchDerivativesOrderbook must not error for %s", tc.a)
			tc.exp.Exchange, tc.exp.Pair, tc.exp.Asset, tc.exp.ValidateOrderbook = ex.Name, tc.pair, tc.a, ex.ValidateOrderbook
			assert.Equalf(t, tc.exp, book, "fetchDerivativesOrderbook should convert the %s snapshot", tc.a)
		})
	}
	_, err := ex.fetchDerivativesOrderbook(t.Context(), currency.NewBTCUSDT(), asset.Spot)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "fetchDerivativesOrderbook should reject an asset without derivatives depth")

	overflow := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, err := w.Write([]byte(`{"lastUpdateId":18446744073709551615,"T":1589436922959,"bids":[],"asks":[]}`))
		assert.NoError(t, err, "Write should not error")
	}))
	overflow.Start()
	require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestUSDTMargined.String(), overflow.URL), "SetRunningURL must not error")
	_, err = ex.fetchDerivativesOrderbook(t.Context(), currency.NewBTCUSDT(), asset.USDTMarginedFutures)
	assert.ErrorIs(t, err, errUpdateIDOutOfRange, "fetchDerivativesOrderbook should reject an update ID beyond int64")
}

func TestFetchDerivativesOrderbookDepth(t *testing.T) {
	t.Parallel()
	const invalidSymbol = `{"code":-1121,"msg":"Invalid symbol."}`
	for _, tc := range []struct {
		name     string
		a        asset.Item
		pair     currency.Pair
		limit    uint64
		validate bool
		requests []string
		reply    string
		exp      *orderbook.Book // the book without its exchange name, or nil for none
		err      error
		apiErr   *APIError
	}{
		{
			name: "USDⓈ-M", a: asset.USDTMarginedFutures, pair: currency.NewBTCUSDT(), limit: 1000, validate: true,
			requests: []string{"GET fapi.test/fapi/v1/depth?limit=1000&symbol=BTCUSDT"},
			reply:    `{"lastUpdateId":9223372036854775807,"E":1589436922972,"T":1589436922959,"bids":[["123456789.12345678","0.00000001"],["4.1","431"],["4","2"]],"asks":[["123456790","12"],["123456791.5","0.5"]]}`,
			exp: &orderbook.Book{
				Bids: orderbook.Levels{{Price: 123456789.12345678, Amount: 0.00000001}, {Price: 4.1, Amount: 431}, {Price: 4, Amount: 2}},
				Asks: orderbook.Levels{{Price: 123456790, Amount: 12}, {Price: 123456791.5, Amount: 0.5}},
				Pair: currency.NewBTCUSDT(), Asset: asset.USDTMarginedFutures, LastUpdated: time.UnixMilli(1589436922959), LastUpdateID: math.MaxInt64, ValidateOrderbook: true,
			},
		},
		{
			name: "COIN-M delivery contract", a: asset.CoinMarginedFutures, pair: testCoinMarginedFuturesDeliveryPair, limit: 5,
			requests: []string{"GET dapi.test/dapi/v1/depth?limit=5&symbol=BTCUSD_261225"},
			reply:    `{"lastUpdateId":16769853,"symbol":"BTCUSD_261225","pair":"BTCUSD","E":1591250106370,"T":1591250106368,"bids":[["9638.0","431"]],"asks":[["9638.2","12"],["9638.3","7"]]}`,
			exp: &orderbook.Book{
				Bids: orderbook.Levels{{Price: 9638, Amount: 431}}, Asks: orderbook.Levels{{Price: 9638.2, Amount: 12}, {Price: 9638.3, Amount: 7}},
				Pair: testCoinMarginedFuturesDeliveryPair, Asset: asset.CoinMarginedFutures, LastUpdated: time.UnixMilli(1591250106368), LastUpdateID: 16769853,
			},
		},
		{
			name: "options", a: asset.Options, pair: testOptionsPair, limit: 10, validate: true,
			requests: []string{"GET eapi.test/eapi/v1/depth?limit=10&symbol=BTC-261030-85000-C"},
			reply:    `{"T":1762866729358,"lastUpdateId":42788078000,"bids":[["3645.000","1.00"],["3640.000","2.50"]],"asks":[["3675.000","5.00"]]}`,
			exp: &orderbook.Book{
				Bids: orderbook.Levels{{Price: 3645, Amount: 1}, {Price: 3640, Amount: 2.5}}, Asks: orderbook.Levels{{Price: 3675, Amount: 5}},
				Pair: testOptionsPair, Asset: asset.Options, LastUpdated: time.UnixMilli(1762866729358), LastUpdateID: 42788078000, ValidateOrderbook: true,
			},
		},
		{
			name: "Binance's default depth of a delivery contract's empty book", a: asset.USDTMarginedFutures, pair: testUSDTMarginedFuturesDeliveryPair,
			requests: []string{"GET fapi.test/fapi/v1/depth?symbol=BTCUSDT_261225"}, reply: `{"lastUpdateId":1,"E":1589436922972,"T":1589436922959,"bids":[],"asks":[]}`,
			exp: &orderbook.Book{
				Bids: orderbook.Levels{}, Asks: orderbook.Levels{}, Pair: testUSDTMarginedFuturesDeliveryPair, Asset: asset.USDTMarginedFutures, LastUpdated: time.UnixMilli(1589436922959), LastUpdateID: 1,
			},
		},
		{
			name: "update ID beyond int64", a: asset.CoinMarginedFutures, pair: testCoinMarginedFuturesPair, limit: 5,
			requests: []string{"GET dapi.test/dapi/v1/depth?limit=5&symbol=BTCUSD_PERP"}, reply: `{"lastUpdateId":9223372036854775808,"E":1591250106370,"T":1591250106368,"bids":[["4","431"]],"asks":[["5","12"]]}`,
			err: errUpdateIDOutOfRange,
		},
		{
			name: "USDⓈ-M request refused", a: asset.USDTMarginedFutures, pair: currency.NewBTCUSDT(), limit: 1000,
			requests: []string{"GET fapi.test/fapi/v1/depth?limit=1000&symbol=BTCUSDT"}, reply: invalidSymbol, apiErr: &APIError{Code: -1121, Message: "Invalid symbol."},
		},
		{
			name: "COIN-M request refused", a: asset.CoinMarginedFutures, pair: testCoinMarginedFuturesPair, limit: 1000,
			requests: []string{"GET dapi.test/dapi/v1/depth?limit=1000&symbol=BTCUSD_PERP"}, reply: invalidSymbol, apiErr: &APIError{Code: -1121, Message: "Invalid symbol."},
		},
		{
			name: "options request refused", a: asset.Options, pair: testOptionsPair, limit: 10,
			requests: []string{"GET eapi.test/eapi/v1/depth?limit=10&symbol=BTC-261030-85000-C"}, reply: invalidSymbol, apiErr: &APIError{Code: -1121, Message: "Invalid symbol."},
		},
		{
			name: "null reply", a: asset.USDTMarginedFutures, pair: currency.NewBTCUSDT(), limit: 1000,
			requests: []string{"GET fapi.test/fapi/v1/depth?limit=1000&symbol=BTCUSDT"}, reply: `null`, err: common.ErrNoResponse,
		},
		{name: "no pair", a: asset.USDTMarginedFutures, limit: 1000, err: currency.ErrCurrencyPairEmpty},
		{name: "spot", a: asset.Spot, pair: currency.NewBTCUSDT(), limit: 1000, err: asset.ErrNotSupported},
		{name: "margin", a: asset.Margin, pair: currency.NewBTCUSDT(), limit: 1000, err: asset.ErrNotSupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var sent []string
			ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				sent = append(sent, r.Method+" "+r.Host+r.URL.RequestURI())
				mu.Unlock()
				_, _ = w.Write([]byte(tc.reply))
			})
			for u, host := range map[exchange.URL]string{exchange.RestUSDTMargined: "http://fapi.test", exchange.RestCoinMargined: "http://dapi.test", exchange.RestOptions: "http://eapi.test"} {
				require.NoErrorf(t, ex.API.Endpoints.SetRunningURL(u.String(), host), "SetRunningURL must not error for %s", host)
			}
			ex.ValidateOrderbook = tc.validate
			book, err := ex.fetchDerivativesOrderbookDepth(t.Context(), tc.pair, tc.a, tc.limit)
			if tc.apiErr != nil {
				var apiErr *APIError
				require.ErrorAs(t, err, &apiErr, "fetchDerivativesOrderbookDepth must return Binance's refusal")
				assert.Equal(t, tc.apiErr, apiErr, "fetchDerivativesOrderbookDepth should keep Binance's code and message")
			} else {
				assert.ErrorIs(t, err, tc.err, "fetchDerivativesOrderbookDepth should return the expected error")
			}
			if tc.exp != nil {
				tc.exp.Exchange = ex.Name
			}
			assert.Equal(t, tc.exp, book, "fetchDerivativesOrderbookDepth should return the whole snapshot, and no book with an error")
			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, tc.requests, sent, "fetchDerivativesOrderbookDepth should send one request for the pair and limit to its asset's host")
		})
	}
	for a, pair := range map[asset.Item]currency.Pair{asset.USDTMarginedFutures: currency.NewBTCUSDT(), asset.CoinMarginedFutures: testCoinMarginedFuturesPair, asset.Options: testOptionsPair} {
		t.Run("cancelled "+a.String()+" request", func(t *testing.T) {
			t.Parallel()
			ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"lastUpdateId":1}`)) })
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			_, err := ex.fetchDerivativesOrderbookDepth(ctx, pair, a, 10)
			assert.ErrorIs(t, err, context.Canceled, "fetchDerivativesOrderbookDepth should send its request with the caller's context")
		})
	}
	ensureTradablePairs(t)
	for _, tc := range []struct {
		name  string
		a     asset.Item
		pair  currency.Pair
		limit uint64
		exp   *orderbook.Book
	}{
		{"USDⓈ-M from Binance", asset.USDTMarginedFutures, currency.NewBTCUSDT(), 1000, &orderbook.Book{
			Bids:        orderbook.Levels{{Price: 86163, Amount: 13.582}, {Price: 86162.9, Amount: 0.021}, {Price: 86162.8, Amount: 0.034}},
			Asks:        orderbook.Levels{{Price: 86163.1, Amount: 5.38}, {Price: 86163.2, Amount: 0.957}, {Price: 86163.3, Amount: 0.041}},
			LastUpdated: time.UnixMilli(1791283481757), LastUpdateID: 11747025852863,
		}},
		{"COIN-M from Binance", asset.CoinMarginedFutures, coinmTradablePair, 1000, &orderbook.Book{
			Bids:        orderbook.Levels{{Price: 86110.6, Amount: 4217}, {Price: 86110.5, Amount: 13}, {Price: 86109.3, Amount: 1}},
			Asks:        orderbook.Levels{{Price: 86110.7, Amount: 768}, {Price: 86111.4, Amount: 1}, {Price: 86112.6, Amount: 2}},
			LastUpdated: time.UnixMilli(1791285170281), LastUpdateID: 11747177501814,
		}},
		{"options from Binance", asset.Options, optionsTradablePair, 10, &orderbook.Book{
			Bids:        orderbook.Levels{{Price: 295, Amount: 7.78}, {Price: 290, Amount: 49.9}, {Price: 285, Amount: 12.59}},
			Asks:        orderbook.Levels{{Price: 300, Amount: 18.98}, {Price: 305, Amount: 17.29}, {Price: 310, Amount: 46.92}},
			LastUpdated: time.UnixMilli(1791285203088), LastUpdateID: 42791009448,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			book, err := e.fetchDerivativesOrderbookDepth(t.Context(), tc.pair, tc.a, tc.limit)
			require.NoErrorf(t, err, "fetchDerivativesOrderbookDepth must not error for %s", tc.a)
			if mockTests && !e.HTTPRecording {
				tc.exp.Exchange, tc.exp.Pair, tc.exp.Asset, tc.exp.ValidateOrderbook = e.Name, tc.pair, tc.a, e.ValidateOrderbook
				assert.Equalf(t, tc.exp, book, "fetchDerivativesOrderbookDepth should convert the recorded %s snapshot", tc.a)
				return
			}
			assert.Equal(t, tc.pair, book.Pair, "the snapshot should be the pair's")
			assert.Equal(t, tc.a, book.Asset, "the snapshot should be the asset's")
			assert.Positive(t, book.LastUpdateID, "the snapshot should have an update ID")
			assert.False(t, book.LastUpdated.IsZero(), "the snapshot should have a time")
		})
	}
}

func TestCheckDerivativesPendingUpdate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                  string
		lastUpdateID          int64
		previousFinalUpdateID int64
		finalUpdateID         int64
		skip                  bool
		wantErr               error
	}{
		{name: "ends before the snapshot", lastUpdateID: 100, previousFinalUpdateID: 80, finalUpdateID: 99, skip: true},
		{name: "spans the snapshot", lastUpdateID: 100, previousFinalUpdateID: 90, finalUpdateID: 110},
		{name: "ends at the snapshot", lastUpdateID: 100, previousFinalUpdateID: 90, finalUpdateID: 100},
		{name: "follows the snapshot", lastUpdateID: 100, previousFinalUpdateID: 100, finalUpdateID: 120},
		{name: "starts after the snapshot", lastUpdateID: 100, previousFinalUpdateID: 101, finalUpdateID: 120, wantErr: orderbookmanager.ErrOrderbookSnapshotOutdated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			skip, err := checkDerivativesPendingUpdate(tc.lastUpdateID, tc.previousFinalUpdateID+1, &orderbook.Update{UpdateID: tc.finalUpdateID})
			assert.ErrorIsf(t, err, tc.wantErr, "checkDerivativesPendingUpdate should return the expected error for an event that %s", tc.name)
			assert.Equalf(t, tc.skip, skip, "checkDerivativesPendingUpdate should decide whether to skip an event that %s", tc.name)
		})
	}
}

func TestProcessDerivativesDepthUpdate(t *testing.T) {
	t.Parallel()
	err := new(Exchange).processDerivativesDepthUpdate(t.Context(), 1, &orderbook.Update{})
	assert.ErrorIs(t, err, errOrderbookSyncNotSetUp, "processDerivativesDepthUpdate should require the order book synchronisation")
}

// orderbookState is the part of a stored order book the synchronisation tests compare
type orderbookState struct {
	Bids, Asks   orderbook.Levels
	LastUpdateID int64
	LastUpdated  time.Time
	LastPushed   time.Time
}

func storedOrderbookState(ex *Exchange, pair currency.Pair, a asset.Item) (*orderbookState, error) {
	book, err := ex.Websocket.Orderbook.GetOrderbook(pair, a)
	if err != nil {
		return nil, err
	}
	return &orderbookState{Bids: book.Bids, Asks: book.Asks, LastUpdateID: book.LastUpdateID, LastUpdated: book.LastUpdated, LastPushed: book.LastPushed}, nil
}

func TestDerivativesOrderbookSync(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		fixture  string
		stream   string
		handle   func(*Exchange) func(context.Context, websocket.Connection, []byte) error
		a        asset.Item
		pair     currency.Pair
		snapshot *orderbook.Book
		exp      *orderbookState
	}{
		{
			name: "USDⓈ-M", fixture: "testdata/wsUFuturesPublic.jsonl", stream: "btcusdt@depth@100ms", a: asset.USDTMarginedFutures, pair: testUSDTMarginedFuturesPair,
			handle: func(ex *Exchange) func(context.Context, websocket.Connection, []byte) error {
				return ex.wsHandleUSDTMarginedFuturesData
			},
			snapshot: &orderbook.Book{
				Bids:         orderbook.Levels{{Price: 85999.9, Amount: 15}, {Price: 85999.8, Amount: 0.2}, {Price: 85999.7, Amount: 1}},
				Asks:         orderbook.Levels{{Price: 86000, Amount: 4}, {Price: 86000.1, Amount: 0.5}},
				LastUpdateID: 11747004259000,
			},
			exp: &orderbookState{
				Bids:         orderbook.Levels{{Price: 85999.9, Amount: 16.201}, {Price: 85999.8, Amount: 0.381}},
				Asks:         orderbook.Levels{{Price: 86000.1, Amount: 0.702}, {Price: 86000.2, Amount: 1.157}},
				LastUpdateID: 11747004265102,
				LastUpdated:  time.UnixMilli(1791283218271),
				LastPushed:   time.UnixMilli(1791283218273),
			},
		},
		{
			name: "COIN-M", fixture: "testdata/wsCFutures.jsonl", stream: "btcusd_perp@depth@100ms", a: asset.CoinMarginedFutures, pair: testCoinMarginedFuturesPair,
			handle: func(ex *Exchange) func(context.Context, websocket.Connection, []byte) error {
				return ex.wsHandleCoinMarginedFuturesData
			},
			snapshot: &orderbook.Book{
				Bids:         orderbook.Levels{{Price: 86135.4, Amount: 2649}, {Price: 86135.3, Amount: 21}, {Price: 86133.6, Amount: 1}},
				Asks:         orderbook.Levels{{Price: 86135.5, Amount: 3502}, {Price: 86135.6, Amount: 32}},
				LastUpdateID: 11747023540000,
			},
			exp: &orderbookState{
				Bids:         orderbook.Levels{{Price: 86135.4, Amount: 2700}, {Price: 86135.3, Amount: 815}},
				Asks:         orderbook.Levels{{Price: 86135.6, Amount: 858}, {Price: 86135.7, Amount: 12}},
				LastUpdateID: 11747023544100,
				LastUpdated:  time.UnixMilli(1791283450364),
				LastPushed:   time.UnixMilli(1791283450370),
			},
		},
		{
			name: "options", fixture: "testdata/wsOptions.jsonl", stream: "btc-261030-85000-c@depth@100ms", a: asset.Options, pair: testOptionsPair,
			handle: func(ex *Exchange) func(context.Context, websocket.Connection, []byte) error {
				return ex.wsHandleOptionsData
			},
			snapshot: &orderbook.Book{
				Bids:         orderbook.Levels{{Price: 3645, Amount: 1}, {Price: 3640, Amount: 5.12}},
				Asks:         orderbook.Levels{{Price: 3675, Amount: 5}, {Price: 3680, Amount: 4.01}, {Price: 3690, Amount: 4.01}},
				LastUpdateID: 42788078000,
			},
			exp: &orderbookState{
				Bids:         orderbook.Levels{{Price: 3645, Amount: 2.17}, {Price: 3640, Amount: 5.12}},
				Asks:         orderbook.Levels{{Price: 3670, Amount: 0.56}, {Price: 3680, Amount: 4.01}, {Price: 3690, Amount: 4.01}},
				LastUpdateID: 42788078248,
				LastUpdated:  time.UnixMilli(1791283337855),
				LastPushed:   time.UnixMilli(1791283337936),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newDerivativesTestExchange(t)
			var fetches atomic.Int32
			useTestOrderbookSync(ex, func(_ context.Context, p currency.Pair, a asset.Item) (*orderbook.Book, error) {
				fetches.Add(1)
				book := *tc.snapshot
				book.Exchange, book.Pair, book.Asset, book.LastUpdated = ex.Name, p, a, time.UnixMilli(1)
				book.Bids, book.Asks = append(orderbook.Levels(nil), tc.snapshot.Bids...), append(orderbook.Levels(nil), tc.snapshot.Asks...)
				return &book, nil
			})
			handle := tc.handle(ex)
			var last []byte
			var depthFrames [][]byte
			for _, frame := range fixtureFrames(t, tc.fixture) {
				if name, _, _, _ := decodeStreamFrame(frame); name == tc.stream {
					depthFrames = append(depthFrames, frame)
					last = frame
				}
			}
			require.NoError(t, handleFramesWithin(t.Context(), handle, depthFrames), "handling all diff depth frames must return")
			var got *orderbookState
			require.Eventually(t, func() bool {
				var err error
				got, err = storedOrderbookState(ex, tc.pair, tc.a)
				return err == nil && got.LastUpdateID == tc.exp.LastUpdateID
			}, time.Second*30, time.Millisecond*10, "the order book must synchronise to the last event")
			assert.Equal(t, tc.exp, got, "the synchronised order book should apply every event to the snapshot")

			// An event delivered again chains by pu to the event before it, not to the book it moved on, so it must be
			// dropped rather than invalidate a book that is in sync
			require.NoError(t, handle(t.Context(), nil, last), "handling a diff depth frame delivered again must not error")
			got, err := storedOrderbookState(ex, tc.pair, tc.a)
			require.NoError(t, err, "a re-delivered event must leave the book valid")
			assert.Equal(t, tc.exp, got, "a re-delivered event should leave the book as it was")
			assert.Equal(t, int32(1), fetches.Load(), "a re-delivered event should not take a new snapshot")
		})
	}
}

func TestProcessFuturesDepth(t *testing.T) {
	t.Parallel()
	ex := newDerivativesTestExchange(t)
	require.NoError(t, ex.wsHandleUSDTMarginedFuturesData(t.Context(), nil, fixtureFrame(t, "testdata/wsUFuturesPublic.jsonl", "btcusdt@depth5@100ms")), "wsHandleUSDTMarginedFuturesData must not error")
	got, err := storedOrderbookState(ex, testUSDTMarginedFuturesPair, asset.USDTMarginedFutures)
	require.NoError(t, err, "the partial depth snapshot must be stored")
	exp := &orderbookState{
		Bids:         orderbook.Levels{{Price: 85999.9, Amount: 15.739}, {Price: 85999.8, Amount: 0.195}},
		Asks:         orderbook.Levels{{Price: 86000, Amount: 4.613}, {Price: 86000.1, Amount: 0.005}},
		LastUpdateID: 11747004261842,
		LastUpdated:  time.UnixMilli(1791283218111),
		LastPushed:   time.UnixMilli(1791283218113),
	}
	assert.Equal(t, exp, got, "partial depth should load the top levels as a snapshot")
}

func TestIsPartialDepthStream(t *testing.T) {
	t.Parallel()
	for stream, exp := range map[string]bool{
		"btcusdt@depth":                    false,
		"btcusdt@depth@100ms":              false,
		"btcusd_perp@depth@500ms":          false,
		"btcusdt@depth5":                   true,
		"btcusdt@depth10@100ms":            true,
		"btc-261030-85000-c@depth20@500ms": true,
		"btcusdt@rpiDepth@500ms":           false,
		"btcusdt@bookTicker":               false,
	} {
		t.Run(subtestName(stream), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, isPartialDepthStream(stream), "isPartialDepthStream should classify %q", stream)
		})
	}
}

func TestFuturesSymbolTypeAsset(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		symbolType uint64
		connAsset  asset.Item
		exp        asset.Item
		wantErr    error
	}{
		{"unset on a USDⓈ-M connection", 0, asset.USDTMarginedFutures, asset.USDTMarginedFutures, nil},
		{"unset on a COIN-M connection", 0, asset.CoinMarginedFutures, asset.CoinMarginedFutures, nil},
		{"USDⓈ-M on a COIN-M connection", 1, asset.CoinMarginedFutures, asset.USDTMarginedFutures, nil},
		{"COIN-M on a USDⓈ-M connection", 2, asset.USDTMarginedFutures, asset.CoinMarginedFutures, nil},
		{"unknown symbol type", 3, asset.USDTMarginedFutures, asset.Empty, errUnknownSymbolType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := futuresSymbolTypeAsset(tc.symbolType, tc.connAsset)
			assert.ErrorIsf(t, err, tc.wantErr, "futuresSymbolTypeAsset should return the expected error for symbol type %d", tc.symbolType)
			assert.Equalf(t, tc.exp, got, "futuresSymbolTypeAsset should map symbol type %d", tc.symbolType)
		})
	}
}

func TestOwnProductEntries(t *testing.T) {
	t.Parallel()
	entries := []FuturesMarkPrice{{Symbol: "BTCUSDT", SymbolType: 1}, {Symbol: "BTCUSD_PERP", SymbolType: 2}, {Symbol: "ETHUSDT"}, {Symbol: "UNKNOWN", SymbolType: 9}}
	got := ownProductEntries(entries, func(m *FuturesMarkPrice) uint64 { return m.SymbolType }, asset.USDTMarginedFutures)
	assert.Equal(t, []FuturesMarkPrice{{Symbol: "BTCUSDT", SymbolType: 1}, {Symbol: "ETHUSDT"}}, got, "ownProductEntries should keep the connection's product")
}

func TestMatchDerivativesPair(t *testing.T) { //nolint:tparallel // the cases share ex, so they run in order while the test runs in parallel
	t.Parallel()
	ex := newDerivativesTestExchange(t)
	// The cases share ex, so they run in order
	for _, tc := range []struct {
		name    string
		symbol  string
		a       asset.Item
		exp     currency.Pair
		enabled bool
		wantErr error
	}{
		{"enabled USDⓈ-M pair", "BTCUSDT", asset.USDTMarginedFutures, testUSDTMarginedFuturesPair, true, nil},
		{"disabled USDⓈ-M pair", "ETHUSDT", asset.USDTMarginedFutures, testUSDTMarginedFuturesDisabledPair, false, nil},
		{"enabled COIN-M pair", "BTCUSD_PERP", asset.CoinMarginedFutures, testCoinMarginedFuturesPair, true, nil},
		{"disabled COIN-M pair", "ETHUSD_PERP", asset.CoinMarginedFutures, testCoinMarginedFuturesDisabledPair, false, nil},
		{"enabled options pair", "BTC-261030-85000-C", asset.Options, testOptionsPair, true, nil},
		{"disabled options pair", "ETH-261009-2700-C", asset.Options, testOptionsDisabledPair, false, nil},
		{"COIN-M symbol as USDⓈ-M", "BTCUSD_PERP", asset.USDTMarginedFutures, currency.EMPTYPAIR, false, currency.ErrPairNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pair, enabled, err := ex.matchDerivativesPair(tc.symbol, tc.a)
			assert.ErrorIsf(t, err, tc.wantErr, "matchDerivativesPair should return the expected error for %s %s", tc.a, tc.symbol)
			assert.Equalf(t, tc.exp, pair, "matchDerivativesPair should match %s %s", tc.a, tc.symbol)
			assert.Equalf(t, tc.enabled, enabled, "matchDerivativesPair should report whether %s %s is enabled", tc.a, tc.symbol)
		})
	}
}

func TestDecodeStreamFrame(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		frame   string
		stream  string
		data    string
		event   string
		wantErr error
		errText string
	}{
		{name: "event", frame: `{"stream":"btcusdt@ticker","data":{"e":"24hrTicker"}}`, stream: "btcusdt@ticker", data: `{"e":"24hrTicker"}`, event: "24hrTicker"},
		{name: "event array", frame: `{"stream":"!ticker@arr","data":[{"e":"24hrTicker"},{"e":"24hrTicker"}]}`, stream: "!ticker@arr", data: `[{"e":"24hrTicker"},{"e":"24hrTicker"}]`, event: "24hrTicker"},
		{name: "empty array", frame: `{"stream":"!ticker@arr","data":[]}`, stream: "!ticker@arr", data: `[]`},
		{name: "empty array with a space", frame: `{"stream":"!ticker@arr","data":[ ]}`, stream: "!ticker@arr", data: `[ ]`},
		{name: "without a stream", frame: `{"data":{"e":"24hrTicker"}}`, wantErr: errUnhandledStreamEvent, errText: "frame without a stream"},
		{name: "without data", frame: `{"stream":"btcusdt@ticker"}`, wantErr: errUnhandledStreamEvent, errText: "frame without data"},
		{name: "without an event type", frame: `{"stream":"btcusdt@ticker","data":{"s":"BTCUSDT"}}`, wantErr: errUnhandledStreamEvent, errText: "frame without an event type"},
		{name: "array without an event type", frame: `{"stream":"!ticker@arr","data":["24hrTicker"]}`, wantErr: errUnhandledStreamEvent, errText: "frame without an event type"},
		// jsonparser reports an unreadable first element as missing, as it does for an empty array
		{name: "invalid array", frame: `{"stream":"!ticker@arr","data":[x]}`, wantErr: errUnhandledStreamEvent, errText: "frame with an invalid array"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			name, data, event, err := decodeStreamFrame([]byte(tc.frame))
			require.ErrorIsf(t, err, tc.wantErr, "decodeStreamFrame must return the expected error for %s", tc.frame)
			if tc.wantErr != nil {
				assert.ErrorContainsf(t, err, tc.errText, "decodeStreamFrame should give the reason it rejects %s", tc.frame)
				return
			}
			assert.Equalf(t, tc.stream, name, "decodeStreamFrame should return the stream of %s", tc.frame)
			assert.Equalf(t, tc.data, string(data), "decodeStreamFrame should return the data of %s", tc.frame)
			assert.Equalf(t, tc.event, event, "decodeStreamFrame should return the event of %s", tc.frame)
		})
	}
}

func TestDerivativesOrderType(t *testing.T) {
	t.Parallel()
	for in, exp := range map[OrderType]order.Type{
		"LIMIT": order.Limit, "MARKET": order.Market, "STOP": order.StopLimit, "STOP_MARKET": order.StopMarket, "TAKE_PROFIT": order.TakeProfitLimit,
		"TAKE_PROFIT_MARKET": order.TakeProfitMarket, "TRAILING_STOP_MARKET": order.TrailingStop, "LIQUIDATION": order.Liquidation,
	} {
		t.Run("order type "+string(in), func(t *testing.T) {
			t.Parallel()
			got, err := derivativesOrderType(in)
			require.NoErrorf(t, err, "derivativesOrderType must not error for %s", in)
			assert.Equalf(t, exp, got, "derivativesOrderType should convert %s", in)
		})
	}
	_, err := derivativesOrderType("ICEBERG")
	assert.ErrorIs(t, err, order.ErrUnrecognisedOrderType, "derivativesOrderType should reject an unknown type")
}

func TestDerivativesOrderStatus(t *testing.T) {
	t.Parallel()
	for in, exp := range map[string]order.Status{
		"NEW": order.New, "PARTIALLY_FILLED": order.PartiallyFilled, "FILLED": order.Filled, "CANCELED": order.Cancelled, "EXPIRED": order.Expired,
		"EXPIRED_IN_MATCH": order.Expired, "NEW_INSURANCE": order.Liquidated, "NEW_ADL": order.AutoDeleverage,
	} {
		t.Run("status "+in, func(t *testing.T) {
			t.Parallel()
			got, err := derivativesOrderStatus(in)
			require.NoErrorf(t, err, "derivativesOrderStatus must not error for %s", in)
			assert.Equalf(t, exp, got, "derivativesOrderStatus should convert %s", in)
		})
	}
	_, err := derivativesOrderStatus("SUSPENDED")
	assert.ErrorIs(t, err, errUnknownOrderStatus, "derivativesOrderStatus should reject an unknown status")
}

func TestDerivativesTimeInForce(t *testing.T) {
	t.Parallel()
	for in, exp := range map[TimeInForce]order.TimeInForce{
		"GTC": order.GoodTillCancel, "IOC": order.ImmediateOrCancel, "FOK": order.FillOrKill, "GTX": order.PostOnly, "GTD": order.GoodTillDay, "RPI": order.PostOnly,
		"GTE_GTC": order.GoodTillCancel, "OTC": order.UnknownTIF,
	} {
		t.Run("time in force "+string(in), func(t *testing.T) {
			t.Parallel()
			got, err := derivativesTimeInForce(in)
			require.NoErrorf(t, err, "derivativesTimeInForce must not error for %s", in)
			assert.Equalf(t, exp, got, "derivativesTimeInForce should convert %s", in)
		})
	}
	_, err := derivativesTimeInForce("DAY")
	assert.ErrorIs(t, err, order.ErrInvalidTimeInForce, "derivativesTimeInForce should reject an unknown time in force")
}

func TestFuturesPosition(t *testing.T) {
	t.Parallel()
	updated := time.UnixMilli(1564745798938)
	for _, tc := range []struct {
		name         string
		positionSide string
		amount       float64
		direction    order.Side
		closed       bool
	}{
		{"one-way long", "BOTH", 1, order.Long, false},
		{"one-way short", "BOTH", -1, order.Short, false},
		{"one-way closed", "BOTH", 0, order.UnknownSide, true},
		{"hedge long closed", "LONG", 0, order.Long, true},
		{"hedge short", "SHORT", 2, order.Short, false},
		{"no position side", "", -0.1, order.Short, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			amount := decimal.MustFromFloat(tc.amount)
			exp := futures.Position{
				Exchange: "test", Asset: asset.USDTMarginedFutures, Pair: testUSDTMarginedFuturesPair, LatestSize: amount.Abs(), Status: order.Open,
				OpeningDirection: tc.direction, LatestDirection: tc.direction, LastUpdated: updated,
			}
			if tc.closed {
				exp.Status, exp.CloseDate = order.Closed, updated
			}
			got := futuresPosition("test", asset.USDTMarginedFutures, testUSDTMarginedFuturesPair, tc.positionSide, amount, updated)
			assert.Equalf(t, exp, got, "futuresPosition should build the %s %v position", tc.positionSide, tc.amount)
		})
	}
}

func TestProcessAndSendTicker(t *testing.T) {
	t.Parallel()
	registerRelayPauseKey()
	for _, tc := range []struct {
		name  string
		price ticker.Price // without its exchange name
		err   error
	}{
		{name: "valid", price: ticker.Price{Last: 1, Bid: 1, Ask: 2, Pair: testUSDTMarginedFuturesPair, AssetType: asset.USDTMarginedFutures, LastUpdated: time.UnixMilli(1791283239234)}},
		// Processing stamps a ticker without an update time, so what is relayed must be the ticker processed
		{name: "without an update time", price: ticker.Price{Last: 1, Bid: 1, Ask: 2, Pair: testUSDTMarginedFuturesPair, AssetType: asset.USDTMarginedFutures}},
		{name: "last price alone", price: ticker.Price{Last: 1, Pair: testCoinMarginedFuturesPair, AssetType: asset.CoinMarginedFutures}},
		{name: "crossed", price: ticker.Price{Last: 1, Bid: 3, Ask: 3, Pair: testCoinMarginedFuturesPair, AssetType: asset.CoinMarginedFutures}, err: ticker.ErrBidEqualsAsk},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newDerivativesTestExchange(t)
			ex.Name += " " + ex.MessageID() // apart from the tickers an earlier run stored
			price := tc.price
			price.ExchangeName = ex.Name
			var relayed []*ticker.Price // the stored ticker as each relay begins
			ctx := &relayPauseContext{Context: t.Context(), pause: func() {
				stored, err := ticker.GetTicker(ex.Name, price.Pair, price.AssetType)
				assert.NoError(t, err, "a ticker should be stored before it is relayed")
				relayed = append(relayed, stored)
			}}
			err := ex.processAndSendTicker(ctx, &price)
			assert.ErrorIs(t, err, tc.err, "processAndSendTicker should return the processing error")
			stored, err := ticker.GetTicker(ex.Name, price.Pair, price.AssetType)
			if tc.err != nil {
				assert.ErrorIs(t, err, ticker.ErrTickerNotFound, "processAndSendTicker should not store a ticker that fails processing")
				assert.Empty(t, relayedPayloads(ex), "processAndSendTicker should not relay a ticker that fails processing")
				return
			}
			require.NoError(t, err, "processAndSendTicker must store the ticker")
			exp := tc.price
			exp.ExchangeName, exp.LastUpdated = ex.Name, stored.LastUpdated
			assert.Equal(t, &exp, stored, "processAndSendTicker should store the ticker")
			if !tc.price.LastUpdated.IsZero() {
				assert.Equal(t, tc.price.LastUpdated, stored.LastUpdated, "processAndSendTicker should keep the ticker's update time")
			}
			assert.Equal(t, []*ticker.Price{stored}, relayed, "processAndSendTicker should relay the ticker once")
			assert.Equal(t, []any{stored}, relayedPayloads(ex), "processAndSendTicker should relay the ticker as stored")

			ex.Websocket.DataHandler = stream.NewRelay(1)
			require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), "fills the relay"), "Send must not error")
			assert.ErrorContains(t, ex.processAndSendTicker(t.Context(), &price), "channel buffer is full", "processAndSendTicker should report a ticker that cannot be relayed")
		})
	}
}

func TestProcessAndSendTickers(t *testing.T) {
	t.Parallel()
	ex := newDerivativesTestExchange(t)
	valid := ticker.Price{Last: 1, Bid: 1, Ask: 2, Pair: testUSDTMarginedFuturesPair, ExchangeName: ex.Name, AssetType: asset.USDTMarginedFutures, LastUpdated: time.UnixMilli(1791283239234)}
	crossed := ticker.Price{Last: 1, Bid: 3, Ask: 3, Pair: testCoinMarginedFuturesPair, ExchangeName: ex.Name, AssetType: asset.CoinMarginedFutures}

	err := ex.processAndSendTickers(t.Context(), []ticker.Price{valid, crossed})
	assert.ErrorIs(t, err, ticker.ErrBidEqualsAsk, "processAndSendTickers should report the entry that fails processing")
	assert.Equal(t, []any{[]ticker.Price{valid}}, relayedPayloads(ex), "processAndSendTickers should relay only the processed entries")

	err = ex.processAndSendTickers(t.Context(), []ticker.Price{crossed})
	assert.ErrorIs(t, err, ticker.ErrBidEqualsAsk, "processAndSendTickers should report a batch that fails processing")
	assert.Empty(t, relayedPayloads(ex), "processAndSendTickers should not relay an empty batch")

	assert.NoError(t, ex.processAndSendTickers(t.Context(), nil), "processAndSendTickers should not error without tickers")
	assert.Empty(t, relayedPayloads(ex), "processAndSendTickers should not relay without tickers")
}

// Delivery contracts newFuturesStreamTestExchange enables beside the derivatives test exchange's enabled pairs
var (
	testUSDTMarginedFuturesDeliveryPair = currency.NewPairWithDelimiter("BTCUSDT", "261225", currency.UnderscoreDelimiter)
	testCoinMarginedFuturesDeliveryPair = currency.NewPairWithDelimiter("BTCUSD", "261225", currency.UnderscoreDelimiter)
)

// newFuturesStreamTestExchange returns a derivatives test exchange with a delivery contract enabled for each futures
// asset too, so a frame can name two enabled pairs. Its name is its own, so no ticker of another run passes for its own
func newFuturesStreamTestExchange(t *testing.T) *Exchange {
	t.Helper()
	ex := newDerivativesTestExchange(t)
	ex.Name += " " + ex.MessageID()
	for a, pairs := range map[asset.Item]currency.Pairs{
		asset.USDTMarginedFutures: {testUSDTMarginedFuturesPair, testUSDTMarginedFuturesDeliveryPair, testUSDTMarginedFuturesDisabledPair},
		asset.CoinMarginedFutures: {testCoinMarginedFuturesPair, testCoinMarginedFuturesDeliveryPair, testCoinMarginedFuturesDisabledPair},
	} {
		require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, pairs, false), "StorePairs must not error for %s available pairs", a)
		require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, pairs[:2], true), "StorePairs must not error for %s enabled pairs", a)
	}
	return ex
}

// futuresStreamCase is a futures market data payload and what handling it must relay
type futuresStreamCase struct {
	name        string
	a           asset.Item // the connection's asset
	stream      string
	data        string
	relayed     []any
	err         error
	undecodable bool // the payload is refused with the JSON library's own error
}

// testFuturesStreamCases runs process over each case on an exchange of its own. It checks the error returned, that the
// payloads are relayed once each, in order and with the caller's context, and that one that cannot be relayed is
// reported
func testFuturesStreamCases(t *testing.T, cases []futuresStreamCase, process func(context.Context, *Exchange, *futuresStreamCase) error) {
	t.Helper()
	registerRelayPauseKey()
	for i := range cases {
		t.Run(cases[i].name, func(t *testing.T) {
			t.Parallel()
			tc := &cases[i]
			ex := newFuturesStreamTestExchange(t)
			ctx := context.WithValue(t.Context(), relayPauseKey{}, tc.name)
			err := process(ctx, ex, tc)
			if tc.undecodable {
				assert.Error(t, err, "an undecodable payload should be reported")
			} else {
				assert.ErrorIs(t, err, tc.err, "handling the payload should return the expected error")
			}
			var relayed []any
			for len(ex.Websocket.DataHandler.C) != 0 {
				p := <-ex.Websocket.DataHandler.C
				assert.Equal(t, tc.name, p.Ctx[relayPauseKey{}], "a payload should be relayed with the caller's context")
				relayed = append(relayed, p.Data)
			}
			assert.Equal(t, tc.relayed, relayed, "handling the payload should relay it once when it is the connection's, and nothing else")
			if len(tc.relayed) == 0 {
				return
			}
			ex.Websocket.DataHandler = stream.NewRelay(1)
			require.NoError(t, ex.Websocket.DataHandler.Send(ctx, "fills the relay"), "Send must not error")
			assert.ErrorContains(t, process(ctx, ex, tc), "channel buffer is full", "a payload that cannot be relayed should be reported")
		})
	}
}

func TestHandleFuturesStream(t *testing.T) {
	t.Parallel()
	ex := newDerivativesTestExchange(t)
	conn := &matchRecordingConnection{}
	require.NoError(t, ex.handleFuturesStream(t.Context(), conn, []byte(`{"result":null,"id":7}`), asset.USDTMarginedFutures), "a request reply must be routed")
	assert.Equal(t, []any{int64(7)}, conn.signatures, "a request reply should be routed by its id")
	assert.Equal(t, []string{`{"result":null,"id":7}`}, conn.replies, "a request reply should be routed whole")
	unmatched := &matchRecordingConnection{err: websocket.ErrSignatureNotMatched}
	assert.ErrorIs(t, ex.handleFuturesStream(t.Context(), unmatched, []byte(`{"result":null,"id":8}`), asset.CoinMarginedFutures), websocket.ErrSignatureNotMatched, "a request reply no request awaits should be reported")

	// The cases share ex and conn, whose relayed payloads are checked after them, so they run in order
	for frame, wantErr := range map[string]error{
		`{"stream":"btcusdt@unknown","data":{"e":"unknownEvent"}}`:                                 errUnhandledStreamEvent,
		`{"stream":"btcusdt@ticker","data":{"e":"24hrTicker","s":"BTCUSDT","st":3}}`:               errUnknownSymbolType,
		`{"stream":"btcusdt@depth@100ms","data":{"e":"depthUpdate","s":"BTCUSDT","st":9}}`:         errUnknownSymbolType,
		`{"stream":"btcusdt@aggTrade","data":{"e":"aggTrade","s":"BTCUSDT","st":7}}`:               errUnknownSymbolType,
		`{"stream":"btcusdt@miniTicker","data":{"e":"24hrMiniTicker","s":"BTCUSDT","st":5}}`:       errUnknownSymbolType,
		`{"stream":"notlisted@kline_1m","data":{"e":"kline","s":"NOTLISTED","k":{"i":"1m"}}}`:      currency.ErrPairNotFound,
		`{"stream":"btcusdt@kline_1m","data":{"e":"kline","s":"BTCUSDT","k":{"i":"1s0"}}}`:         kline.ErrInvalidInterval,
		`{"stream":"btcusdt@ticker","data":{"e":"24hrTicker","s":"NOTLISTEDUSDT","st":1}}`:         currency.ErrPairNotFound,
		`{"stream":"btcusdt@miniTicker","data":{"e":"24hrMiniTicker","s":"NOTLISTEDUSDT","st":1}}`: currency.ErrPairNotFound,
		`{"data":{"e":"24hrTicker","s":"BTCUSDT","st":1}}`:                                         errUnhandledStreamEvent,
	} {
		t.Run(subtestName(frame), func(t *testing.T) {
			assert.ErrorIsf(t, ex.handleFuturesStream(t.Context(), conn, []byte(frame), asset.USDTMarginedFutures), wantErr, "handleFuturesStream should reject %s", frame)
		})
	}
	assert.ErrorContains(t, ex.handleFuturesStream(t.Context(), conn, []byte(`{"stream":"btcusdt@unknown","data":{"e":"unknownEvent"}}`), asset.USDTMarginedFutures), `"unknownEvent" on stream "btcusdt@unknown"`, "handleFuturesStream should name the event and stream it does not handle")
	// The cases share ex and conn, as the cases above do, so they run in order
	for _, frame := range []string{
		`{"stream":"btcusdt@ticker","data":{"e":"24hrTicker","E":"invalid"}}`,
		`{"stream":"!ticker@arr","data":[{"e":"24hrTicker","E":"invalid"}]}`,
		`{"stream":"btcusdt@miniTicker","data":{"e":"24hrMiniTicker","E":"invalid"}}`,
		`{"stream":"!miniTicker@arr","data":[{"e":"24hrMiniTicker","E":"invalid"}]}`,
		`{"stream":"btcusdt@bookTicker","data":{"e":"bookTicker","u":"invalid"}}`,
		`{"stream":"btcusdt@depth@100ms","data":{"e":"depthUpdate","U":"invalid"}}`,
		`{"stream":"btcusdt@aggTrade","data":{"e":"aggTrade","a":"invalid"}}`,
		`{"stream":"btcusdt@forceOrder","data":{"e":"forceOrder","E":"invalid"}}`,
		`{"stream":"!contractInfo","data":{"e":"contractInfo","E":"invalid"}}`,
		`{"stream":"btcusdt@kline_1m","data":{"e":"kline","E":"invalid"}}`,
		`{"stream":"btcusdt@markPrice","data":{"e":"markPriceUpdate","E":"invalid"}}`,
		`{"stream":"!markPrice@arr","data":[{"e":"markPriceUpdate","E":"invalid"}]}`,
		`{"stream":"!assetIndex@arr","data":[{"e":"assetIndexUpdate","E":"invalid"}]}`,
	} {
		t.Run(subtestName(frame), func(t *testing.T) {
			assert.Errorf(t, ex.handleFuturesStream(t.Context(), conn, []byte(frame), asset.USDTMarginedFutures), "handleFuturesStream should report the decoding error of %s", frame)
		})
	}
	require.NoError(t, ex.handleFuturesStream(t.Context(), conn, []byte(`{"stream":"ethusdt@kline_1m","data":{"e":"kline","s":"ETHUSDT","k":{"i":"1m"}}}`), asset.USDTMarginedFutures), "a disabled pair must be skipped")
	assert.Empty(t, relayedPayloads(ex), "nothing should be relayed for rejected or disabled frames")
	assert.Equal(t, []any{int64(7)}, conn.signatures, "a stream frame should not be routed as a request reply")

	const name = "futures stream routes"
	tick := func(p currency.Pair, a asset.Item) *ticker.Price {
		return &ticker.Price{Last: 86026.4, Pair: p, ExchangeName: name, AssetType: a, LastUpdated: time.UnixMilli(1791283239234)}
	}
	candle := func(p currency.Pair, a asset.Item) kline.Item {
		return kline.Item{Exchange: name, Pair: p, Asset: a, Interval: kline.OneMin, Candles: []kline.Candle{{Time: time.UnixMilli(1791283200000), Close: 86000}}}
	}
	// A payload without a symbol type is the connection's, so it shows the asset each route is given, and one of the other
	// product on a symbol's own stream and on an all-market one shows the stream
	testFuturesStreamCases(t, []futuresStreamCase{
		{
			name: "USDⓈ-M best bid and ask", a: asset.USDTMarginedFutures, stream: "!bookTicker", data: `{"e":"bookTicker","s":"BTCUSDT","st":1}`,
			relayed: []any{&FuturesBookTicker{EventType: "bookTicker", Symbol: "BTCUSDT", SymbolType: 1}},
		},
		{
			name: "COIN-M best bid and ask", a: asset.CoinMarginedFutures, stream: "!bookTicker", data: `{"e":"bookTicker","s":"BTCUSD_PERP","st":2}`,
			relayed: []any{&FuturesBookTicker{EventType: "bookTicker", Symbol: "BTCUSD_PERP", SymbolType: 2}},
		},
		{name: "best bid and ask of the other product", a: asset.USDTMarginedFutures, stream: "!bookTicker", data: `{"e":"bookTicker","s":"BTCUSD_PERP","st":2}`},
		{
			name: "best bid and ask of the other product's symbol", a: asset.USDTMarginedFutures, stream: "btcusd_perp@bookTicker", data: `{"e":"bookTicker","s":"BTCUSD_PERP","st":2}`,
			relayed: []any{&FuturesBookTicker{EventType: "bookTicker", Symbol: "BTCUSD_PERP", SymbolType: 2}},
		},
		{
			name: "RPI depth", a: asset.USDTMarginedFutures, stream: "btcusdt@rpiDepth@500ms", data: `{"e":"depthUpdate","s":"BTCUSDT","u":5}`,
			relayed: []any{&FuturesDepthUpdate{EventType: "depthUpdate", Symbol: "BTCUSDT", FinalUpdateID: 5}},
		},
		{
			name: "USDⓈ-M liquidation", a: asset.USDTMarginedFutures, stream: "!forceOrder@arr", data: `{"e":"forceOrder","o":{"s":"BTCUSDT","st":1}}`,
			relayed: []any{&FuturesLiquidationOrder{EventType: "forceOrder", Order: FuturesLiquidationOrderDetail{Symbol: "BTCUSDT", SymbolType: 1}}},
		},
		{
			name: "COIN-M liquidation", a: asset.CoinMarginedFutures, stream: "!forceOrder@arr", data: `{"e":"forceOrder","o":{"s":"BTCUSD_PERP","st":2}}`,
			relayed: []any{&FuturesLiquidationOrder{EventType: "forceOrder", Order: FuturesLiquidationOrderDetail{Symbol: "BTCUSD_PERP", SymbolType: 2}}},
		},
		{name: "liquidation of the other product", a: asset.USDTMarginedFutures, stream: "!forceOrder@arr", data: `{"e":"forceOrder","o":{"s":"BTCUSD_PERP","st":2}}`},
		{
			name: "liquidation of the other product's symbol", a: asset.USDTMarginedFutures, stream: "btcusd_perp@forceOrder", data: `{"e":"forceOrder","o":{"s":"BTCUSD_PERP","st":2}}`,
			relayed: []any{&FuturesLiquidationOrder{EventType: "forceOrder", Order: FuturesLiquidationOrderDetail{Symbol: "BTCUSD_PERP", SymbolType: 2}}},
		},
		{
			name: "USDⓈ-M mini ticker", a: asset.USDTMarginedFutures, stream: "btcusdt@miniTicker", data: `{"e":"24hrMiniTicker","E":1791283239234,"s":"BTCUSDT","c":"86026.40"}`,
			relayed: []any{tick(testUSDTMarginedFuturesPair, asset.USDTMarginedFutures)},
		},
		{
			name: "COIN-M mini tickers", a: asset.CoinMarginedFutures, stream: "!miniTicker@arr", data: `[{"e":"24hrMiniTicker","E":1791283239234,"s":"BTCUSD_PERP","c":"86026.40"}]`,
			relayed: []any{[]ticker.Price{*tick(testCoinMarginedFuturesPair, asset.CoinMarginedFutures)}},
		},
		{
			name: "USDⓈ-M tickers", a: asset.USDTMarginedFutures, stream: "!ticker@arr", data: `[{"e":"24hrTicker","E":1791283239234,"s":"BTCUSDT","c":"86026.40"}]`,
			relayed: []any{[]ticker.Price{*tick(testUSDTMarginedFuturesPair, asset.USDTMarginedFutures)}},
		},
		{
			name: "COIN-M ticker", a: asset.CoinMarginedFutures, stream: "btcusd_perp@ticker", data: `{"e":"24hrTicker","E":1791283239234,"s":"BTCUSD_PERP","c":"86026.40"}`,
			relayed: []any{tick(testCoinMarginedFuturesPair, asset.CoinMarginedFutures)},
		},
		{name: "no ticker", a: asset.USDTMarginedFutures, stream: "!ticker@arr", data: `[]`},
		{
			name: "composite index", a: asset.USDTMarginedFutures, stream: "btcdomusdt@compositeIndex", data: `{"e":"compositeIndex","s":"BTCDOMUSDT"}`,
			relayed: []any{&FuturesCompositeIndex{EventType: "compositeIndex", Symbol: "BTCDOMUSDT"}},
		},
		{
			name: "continuous contract candle", a: asset.CoinMarginedFutures, stream: "btcusd_next_quarter@continuousKline_1m", data: `{"e":"continuous_kline","ps":"BTCUSD","ct":"NEXT_QUARTER"}`,
			relayed: []any{&FuturesContinuousKline{EventType: "continuous_kline", Pair: "BTCUSD", ContractType: "NEXT_QUARTER"}},
		},
		{
			name: "USDⓈ-M contract", a: asset.USDTMarginedFutures, stream: "!contractInfo", data: `{"e":"contractInfo","s":"BTCUSDT","st":1}`,
			relayed: []any{&FuturesContractInfo{EventType: "contractInfo", Symbol: "BTCUSDT", SymbolType: 1}},
		},
		{
			name: "COIN-M contract", a: asset.CoinMarginedFutures, stream: "!contractInfo", data: `{"e":"contractInfo","s":"BTCUSD_PERP","st":2}`,
			relayed: []any{&FuturesContractInfo{EventType: "contractInfo", Symbol: "BTCUSD_PERP", SymbolType: 2}},
		},
		{
			name: "USDⓈ-M candle", a: asset.USDTMarginedFutures, stream: "btcusdt@kline_1m", data: `{"e":"kline","s":"BTCUSDT","k":{"t":1791283200000,"i":"1m","c":"86000","x":true}}`,
			relayed: []any{candle(testUSDTMarginedFuturesPair, asset.USDTMarginedFutures)},
		},
		{
			name: "COIN-M candle", a: asset.CoinMarginedFutures, stream: "btcusd_perp@kline_1m", data: `{"e":"kline","s":"BTCUSD_PERP","k":{"t":1791283200000,"i":"1m","c":"86000","x":true}}`,
			relayed: []any{candle(testCoinMarginedFuturesPair, asset.CoinMarginedFutures)},
		},
		{
			name: "USDⓈ-M mark prices", a: asset.USDTMarginedFutures, stream: "!markPrice@arr", data: `[{"e":"markPriceUpdate","s":"BTCUSDT","st":1},{"e":"markPriceUpdate","s":"BTCUSD_PERP","st":2}]`,
			relayed: []any{[]FuturesMarkPrice{{EventType: "markPriceUpdate", Symbol: "BTCUSDT", SymbolType: 1}}},
		},
		{
			name: "COIN-M mark prices", a: asset.CoinMarginedFutures, stream: "!markPrice@arr", data: `[{"e":"markPriceUpdate","s":"BTCUSDT","st":1},{"e":"markPriceUpdate","s":"BTCUSD_PERP","st":2}]`,
			relayed: []any{[]FuturesMarkPrice{{EventType: "markPriceUpdate", Symbol: "BTCUSD_PERP", SymbolType: 2}}},
		},
		{
			name: "asset indices", a: asset.USDTMarginedFutures, stream: "!assetIndex@arr", data: `[{"e":"assetIndexUpdate","s":"BTCUSD"},{"e":"assetIndexUpdate","s":"USDTUSD"}]`,
			relayed: []any{[]FuturesAssetIndex{{EventType: "assetIndexUpdate", Symbol: "BTCUSD"}, {EventType: "assetIndexUpdate", Symbol: "USDTUSD"}}},
		},
		{
			name: "index price", a: asset.CoinMarginedFutures, stream: "btcusd@indexPrice", data: `{"e":"IndexUpdate","s":"BTCUSD"}`,
			relayed: []any{&CoinMarginedFuturesIndexPrice{EventType: "IndexUpdate", Pair: "BTCUSD"}},
		},
		{
			name: "index price under its documented event type", a: asset.CoinMarginedFutures, stream: "btcusd@indexPrice", data: `{"e":"indexPriceUpdate","s":"BTCUSD"}`,
			relayed: []any{&CoinMarginedFuturesIndexPrice{EventType: "indexPriceUpdate", Pair: "BTCUSD"}},
		},
		{
			name: "index price candle", a: asset.CoinMarginedFutures, stream: "btcusd@indexPriceKline_1m", data: `{"e":"indexPrice_kline","ps":"BTCUSD"}`,
			relayed: []any{&CoinMarginedFuturesPriceKline{EventType: "indexPrice_kline", Pair: "BTCUSD"}},
		},
		{
			name: "mark price candle", a: asset.CoinMarginedFutures, stream: "btcusd_perp@markPriceKline_1m", data: `{"e":"markPrice_kline","ps":"BTCUSD"}`,
			relayed: []any{&CoinMarginedFuturesPriceKline{EventType: "markPrice_kline", Pair: "BTCUSD"}},
		},
		{
			name: "equity trading session", a: asset.USDTMarginedFutures, stream: "tradingSession", data: `{"e":"EquityUpdate","S":"PRE_MARKET"}`,
			relayed: []any{&FuturesTradingSession{EventType: "EquityUpdate", SessionType: "PRE_MARKET"}},
		},
		{
			name: "commodity trading session", a: asset.USDTMarginedFutures, stream: "tradingSession", data: `{"e":"CommodityUpdate","S":"REGULAR"}`,
			relayed: []any{&FuturesTradingSession{EventType: "CommodityUpdate", SessionType: "REGULAR"}},
		},
	}, func(ctx context.Context, ex *Exchange, tc *futuresStreamCase) error {
		ex.Name = name
		return ex.handleFuturesStream(ctx, nil, []byte(`{"stream":"`+tc.stream+`","data":`+tc.data+`}`), tc.a)
	})

	for _, tc := range []struct {
		a      asset.Item
		pair   currency.Pair
		symbol string
	}{
		{asset.USDTMarginedFutures, testUSDTMarginedFuturesPair, "BTCUSDT"},
		{asset.CoinMarginedFutures, testCoinMarginedFuturesPair, "BTCUSD_PERP"},
	} {
		t.Run(tc.a.String()+" trade and order book", func(t *testing.T) {
			t.Parallel()
			ex := newFuturesStreamTestExchange(t)
			require.NoError(t, ex.handleFuturesStream(t.Context(), nil, []byte(`{"stream":"trades","data":{"e":"aggTrade","s":"`+tc.symbol+`","a":7,"p":"86000","q":"2","T":1791283227688}}`), tc.a), "handleFuturesStream must not error for a trade")
			exp := []trade.Data{{TID: "7", Exchange: ex.Name, CurrencyPair: tc.pair, AssetType: tc.a, Side: order.Buy, Price: 86000, Amount: 2, Timestamp: time.UnixMilli(1791283227688)}}
			assert.Equal(t, []any{exp}, relayedPayloads(ex), "handleFuturesStream should relay a trade of the connection's asset")

			require.NoError(t, ex.handleFuturesStream(t.Context(), nil, []byte(`{"stream":"symbol@depth5","data":{"e":"depthUpdate","E":1791283218113,"T":1791283218111,"s":"`+tc.symbol+`","u":5,"b":[["1","2"]],"a":[["3","4"]]}}`), tc.a), "handleFuturesStream must not error for a partial order book")
			got, err := storedOrderbookState(ex, tc.pair, tc.a)
			require.NoError(t, err, "handleFuturesStream must store a partial order book as the connection's asset's")
			assert.Equal(t, &orderbookState{
				Bids: orderbook.Levels{{Price: 1, Amount: 2}}, Asks: orderbook.Levels{{Price: 3, Amount: 4}}, LastUpdateID: 5, LastUpdated: time.UnixMilli(1791283218111), LastPushed: time.UnixMilli(1791283218113),
			}, got, "handleFuturesStream should store the partial order book")
		})
	}
}

func TestSendDecoded(t *testing.T) {
	t.Parallel()
	testFuturesStreamCases(t, []futuresStreamCase{
		{
			name: "payload", data: `{"e":"IndexUpdate","E":1791283451000,"s":"BTCUSD","p":"123456789.12345678"}`,
			relayed: []any{&CoinMarginedFuturesIndexPrice{EventType: "IndexUpdate", EventTime: fixtureTime(1791283451000), Pair: "BTCUSD", IndexPrice: 123456789.12345678}},
		},
		{name: "payload without fields", data: `{}`, relayed: []any{&CoinMarginedFuturesIndexPrice{}}},
		{name: "undecodable field", data: `{"e":"IndexUpdate","E":"invalid","s":"BTCUSD","p":"1"}`, undecodable: true},
		{name: "array", data: `[{"e":"IndexUpdate","s":"BTCUSD"}]`, undecodable: true},
	}, func(ctx context.Context, ex *Exchange, tc *futuresStreamCase) error {
		return sendDecoded[CoinMarginedFuturesIndexPrice](ctx, ex, []byte(tc.data))
	})
}

func TestSendDecodedArray(t *testing.T) {
	t.Parallel()
	testFuturesStreamCases(t, []futuresStreamCase{
		{
			name: "entries", data: `[{"e":"IndexUpdate","E":1791283451000,"s":"BTCUSD","p":"86169.89067719"},{"e":"indexPriceUpdate","E":1791283451001,"s":"ETHUSD","p":"0.00000001"}]`,
			relayed: []any{[]CoinMarginedFuturesIndexPrice{
				{EventType: "IndexUpdate", EventTime: fixtureTime(1791283451000), Pair: "BTCUSD", IndexPrice: 86169.89067719},
				{EventType: "indexPriceUpdate", EventTime: fixtureTime(1791283451001), Pair: "ETHUSD", IndexPrice: 0.00000001},
			}},
		},
		{name: "one entry", data: `[{"e":"IndexUpdate","s":"BTCUSD"}]`, relayed: []any{[]CoinMarginedFuturesIndexPrice{{EventType: "IndexUpdate", Pair: "BTCUSD"}}}},
		{name: "no entry", data: `[]`},
		{name: "undecodable entry", data: `[{"e":"IndexUpdate","s":"BTCUSD"},{"e":"IndexUpdate","E":"invalid","s":"ETHUSD"}]`, undecodable: true},
		{name: "object", data: `{"e":"IndexUpdate","s":"BTCUSD"}`, undecodable: true},
	}, func(ctx context.Context, ex *Exchange, tc *futuresStreamCase) error {
		return sendDecodedArray[CoinMarginedFuturesIndexPrice](ctx, ex, []byte(tc.data))
	})
}

func TestProcessFuturesBookTicker(t *testing.T) {
	t.Parallel()
	// The payloads lack their symbol type and closing brace, which each case adds
	const (
		usdtMargined = `{"e":"bookTicker","u":18446744073709551615,"E":1791283218110,"T":1791283218109,"s":"BTCUSDT","ps":"BTCUSDTPAIR","b":"123456789.12345678","B":"0.00000001","a":"123456790.5","A":"4.613"`
		coinMargined = `{"e":"bookTicker","u":11747023575855,"E":1791283450746,"T":1791283450745,"s":"BTCUSD_261225","ps":"BTCUSD","b":"86135.4","B":"2649","a":"86135.5","A":"3010"`
	)
	usdtMarginedTicker := func(symbolType uint64) []any {
		return []any{&FuturesBookTicker{
			EventType: "bookTicker", UpdateID: math.MaxUint64, EventTime: fixtureTime(1791283218110), TransactionTime: fixtureTime(1791283218109), Symbol: "BTCUSDT", Pair: "BTCUSDTPAIR",
			BestBidPrice: 123456789.12345678, BestBidQuantity: 0.00000001, BestAskPrice: 123456790.5, BestAskQuantity: 4.613, SymbolType: symbolType,
		}}
	}
	coinMarginedTicker := func(symbolType uint64) []any {
		return []any{&FuturesBookTicker{
			EventType: "bookTicker", UpdateID: 11747023575855, EventTime: fixtureTime(1791283450746), TransactionTime: fixtureTime(1791283450745), Symbol: "BTCUSD_261225", Pair: "BTCUSD",
			BestBidPrice: 86135.4, BestBidQuantity: 2649, BestAskPrice: 86135.5, BestAskQuantity: 3010, SymbolType: symbolType,
		}}
	}
	testFuturesStreamCases(t, []futuresStreamCase{
		{name: "USDⓈ-M symbol", a: asset.USDTMarginedFutures, stream: "btcusdt@bookTicker", data: usdtMargined + `,"st":1}`, relayed: usdtMarginedTicker(1)},
		{name: "COIN-M delivery contract", a: asset.CoinMarginedFutures, stream: "btcusd_261225@bookTicker", data: coinMargined + `,"st":2}`, relayed: coinMarginedTicker(2)},
		{name: "COIN-M symbol on the USDⓈ-M connection", a: asset.USDTMarginedFutures, stream: "btcusd_261225@bookTicker", data: coinMargined + `,"st":2}`, relayed: coinMarginedTicker(2)},
		{name: "USDⓈ-M symbol on the COIN-M connection", a: asset.CoinMarginedFutures, stream: "btcusdt@bookTicker", data: usdtMargined + `,"st":1}`, relayed: usdtMarginedTicker(1)},
		{name: "symbol with an unknown symbol type", a: asset.USDTMarginedFutures, stream: "btcusdt@bookTicker", data: usdtMargined + `,"st":3}`, relayed: usdtMarginedTicker(3)},
		{name: "every symbol, USDⓈ-M entry on its connection", a: asset.USDTMarginedFutures, stream: "!bookTicker", data: usdtMargined + `,"st":1}`, relayed: usdtMarginedTicker(1)},
		{name: "every symbol, COIN-M entry on its connection", a: asset.CoinMarginedFutures, stream: "!bookTicker", data: coinMargined + `,"st":2}`, relayed: coinMarginedTicker(2)},
		{name: "every symbol, COIN-M entry on the USDⓈ-M connection", a: asset.USDTMarginedFutures, stream: "!bookTicker", data: coinMargined + `,"st":2}`},
		{name: "every symbol, USDⓈ-M entry on the COIN-M connection", a: asset.CoinMarginedFutures, stream: "!bookTicker", data: usdtMargined + `,"st":1}`},
		{name: "every symbol, USDⓈ-M connection's entry without a symbol type", a: asset.USDTMarginedFutures, stream: "!bookTicker", data: usdtMargined + `}`, relayed: usdtMarginedTicker(0)},
		{name: "every symbol, COIN-M connection's entry without a symbol type", a: asset.CoinMarginedFutures, stream: "!bookTicker", data: coinMargined + `}`, relayed: coinMarginedTicker(0)},
		{name: "every symbol, unknown symbol type", a: asset.USDTMarginedFutures, stream: "!bookTicker", data: usdtMargined + `,"st":3}`, err: errUnknownSymbolType},
		{name: "undecodable", a: asset.USDTMarginedFutures, stream: "btcusdt@bookTicker", data: `{"e":"bookTicker","u":"invalid"}`, undecodable: true},
		{name: "every symbol, undecodable", a: asset.USDTMarginedFutures, stream: "!bookTicker", data: `{"e":"bookTicker","u":-1,"st":1}`, undecodable: true},
	}, func(ctx context.Context, ex *Exchange, tc *futuresStreamCase) error {
		return ex.processFuturesBookTicker(ctx, tc.stream, []byte(tc.data), tc.a)
	})
}

func TestProcessFuturesAggregateTrade(t *testing.T) {
	// Serial: the cases that save trades start the trade package's processor, which is package-level state

	// The payloads lack their symbol type and closing brace, which each case adds
	const (
		usdtMargined = `{"e":"aggTrade","E":1791283227690,"a":18446744073709551615,"s":"BTCUSDT","p":"123456789.12345678","q":"0.00000001","nq":"4.571","f":8149533714,"l":8149533773,"T":1791283227688,"m":true`
		coinMargined = `{"e":"aggTrade","E":1791283466486,"a":499297335,"s":"BTCUSD_261225","p":"86137.7","q":"3","f":1157454905,"l":1157454906,"T":1791283466336,"m":false`
		// The trade buffer cannot be read, so a trade it refuses shows whether a trade was offered to it
		noQuantity = `{"e":"aggTrade","a":499297336,"s":"BTCUSDT","p":"86000","q":"0","T":1791283227688,"m":true}`
	)
	usdtMarginedTrade := trade.Data{TID: "18446744073709551615", CurrencyPair: testUSDTMarginedFuturesPair, AssetType: asset.USDTMarginedFutures, Side: order.Sell, Price: 123456789.12345678, Amount: 0.00000001, Timestamp: time.UnixMilli(1791283227688)}
	coinMarginedTrade := trade.Data{TID: "499297335", CurrencyPair: testCoinMarginedFuturesDeliveryPair, AssetType: asset.CoinMarginedFutures, Side: order.Buy, Price: 86137.7, Amount: 3, Timestamp: time.UnixMilli(1791283466336)}
	noQuantityTrade := trade.Data{TID: "499297336", CurrencyPair: testUSDTMarginedFuturesPair, AssetType: asset.USDTMarginedFutures, Side: order.Sell, Price: 86000, Timestamp: time.UnixMilli(1791283227688)}
	for _, tc := range []struct {
		name                     string
		a                        asset.Item
		tradeFeed, saveTradeData bool
		fullRelay                bool
		data                     string
		relayed                  *trade.Data // the relayed trade without its exchange name, or nil for none
		err                      error
		errText                  string
		undecodable              bool
	}{
		{name: "USDⓈ-M trade whose buyer is the maker", a: asset.USDTMarginedFutures, tradeFeed: true, data: usdtMargined + `,"st":1}`, relayed: &usdtMarginedTrade},
		{name: "COIN-M delivery contract's trade whose seller is the maker", a: asset.CoinMarginedFutures, tradeFeed: true, data: coinMargined + `,"st":2}`, relayed: &coinMarginedTrade},
		{name: "COIN-M trade on the USDⓈ-M connection", a: asset.USDTMarginedFutures, tradeFeed: true, data: coinMargined + `,"st":2}`, relayed: &coinMarginedTrade},
		{name: "USDⓈ-M trade on the COIN-M connection", a: asset.CoinMarginedFutures, tradeFeed: true, data: usdtMargined + `,"st":1}`, relayed: &usdtMarginedTrade},
		{name: "USDⓈ-M connection's trade without a symbol type", a: asset.USDTMarginedFutures, tradeFeed: true, data: usdtMargined + `}`, relayed: &usdtMarginedTrade},
		{name: "COIN-M connection's trade without a symbol type", a: asset.CoinMarginedFutures, tradeFeed: true, data: coinMargined + `}`, relayed: &coinMarginedTrade},
		{name: "trade feed and saving off", a: asset.USDTMarginedFutures, data: `"undecodable"`},
		{name: "undecodable", a: asset.USDTMarginedFutures, tradeFeed: true, data: `"undecodable"`, undecodable: true},
		{name: "undecodable while saving trades", a: asset.USDTMarginedFutures, saveTradeData: true, data: `"undecodable"`, undecodable: true},
		{name: "undecodable last field", a: asset.USDTMarginedFutures, tradeFeed: true, data: usdtMargined + `,"st":"invalid"}`, undecodable: true},
		{name: "saves trades with saving on", a: asset.USDTMarginedFutures, saveTradeData: true, data: noQuantity, errText: "received invalid trade data"},
		{name: "does not save trades with saving off", a: asset.USDTMarginedFutures, tradeFeed: true, data: noQuantity, relayed: &noQuantityTrade},
		{name: "relays and saves trades with the trade feed and saving on", a: asset.USDTMarginedFutures, tradeFeed: true, saveTradeData: true, data: noQuantity, relayed: &noQuantityTrade, errText: "received invalid trade data"},
		{name: "relay full", a: asset.USDTMarginedFutures, tradeFeed: true, fullRelay: true, data: usdtMargined + `,"st":1}`, errText: "channel buffer is full"},
		{name: "unknown symbol type", a: asset.USDTMarginedFutures, tradeFeed: true, data: usdtMargined + `,"st":3}`, err: errUnknownSymbolType},
		{name: "symbol of the other product", a: asset.CoinMarginedFutures, tradeFeed: true, data: usdtMargined + `,"st":2}`, err: currency.ErrPairNotFound},
		{name: "USDⓈ-M pair not enabled", a: asset.USDTMarginedFutures, tradeFeed: true, data: `{"e":"aggTrade","a":1,"s":"ETHUSDT","p":"2713.41","q":"4.577","T":1791283227688,"st":1}`},
		{name: "COIN-M pair not enabled", a: asset.CoinMarginedFutures, tradeFeed: true, data: `{"e":"aggTrade","a":1,"s":"ETHUSD_PERP","p":"2713.41","q":"4","T":1791283227688,"st":2}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex := newFuturesStreamTestExchange(t)
			ex.Features.Enabled.TradeFeed, ex.Features.Enabled.SaveTradeData = tc.tradeFeed, tc.saveTradeData
			if tc.fullRelay {
				ex.Websocket.DataHandler = stream.NewRelay(1)
				require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), "fills the relay"), "Send must not error")
			}
			ex.Websocket.Trade.Setup(tc.tradeFeed, ex.Websocket.DataHandler)
			err := ex.processFuturesAggregateTrade([]byte(tc.data), tc.a)
			switch {
			case tc.undecodable:
				assert.Error(t, err, "processFuturesAggregateTrade should reject an undecodable payload")
			case tc.errText != "":
				assert.ErrorContains(t, err, tc.errText, "processFuturesAggregateTrade should report a trade the relay or the trade buffer refuses")
			default:
				assert.ErrorIs(t, err, tc.err, "processFuturesAggregateTrade should return the expected error")
			}
			if tc.fullRelay {
				return
			}
			var exp []any
			if tc.relayed != nil {
				relayed := *tc.relayed
				relayed.Exchange = ex.Name
				exp = []any{[]trade.Data{relayed}}
			}
			assert.Equal(t, exp, relayedPayloads(ex), "processFuturesAggregateTrade should relay an enabled pair's trade once with the trade feed on")
		})
	}
}

func TestProcessFuturesLiquidation(t *testing.T) {
	t.Parallel()
	// The orders lack their symbol type and the closing braces, which each case adds
	const (
		usdtMargined = `{"e":"forceOrder","E":1791285206184,"o":{"s":"BTCUSDT","ps":"BTCUSDTPAIR","S":"SELL","o":"LIMIT","f":"IOC","q":"0.042","p":"123456789.12345678","ap":"86012.3","X":"FILLED","l":"0.00000001","z":"0.041","T":1791285205175`
		coinMargined = `{"e":"forceOrder","E":1591154240950,"o":{"s":"BTCUSD_261225","ps":"BTCUSD","S":"BUY","o":"MARKET","f":"GTC","q":"5","p":"85425.5","ap":"85496.5","X":"NEW","l":"1","z":"2","T":1591154240949`
	)
	usdtMarginedOrder := func(symbolType uint64) []any {
		return []any{&FuturesLiquidationOrder{EventType: "forceOrder", EventTime: fixtureTime(1791285206184), Order: FuturesLiquidationOrderDetail{
			Symbol: "BTCUSDT", Pair: "BTCUSDTPAIR", Side: "SELL", OrderType: "LIMIT", TimeInForce: "IOC", OriginalQuantity: 0.042, Price: 123456789.12345678, AveragePrice: 86012.3,
			OrderStatus: "FILLED", OrderLastFilledQuantity: 0.00000001, OrderFilledAccumulatedQuantity: 0.041, OrderTradeTime: fixtureTime(1791285205175), SymbolType: symbolType,
		}}}
	}
	coinMarginedOrder := func(symbolType uint64) []any {
		return []any{&FuturesLiquidationOrder{EventType: "forceOrder", EventTime: fixtureTime(1591154240950), Order: FuturesLiquidationOrderDetail{
			Symbol: "BTCUSD_261225", Pair: "BTCUSD", Side: "BUY", OrderType: "MARKET", TimeInForce: "GTC", OriginalQuantity: 5, Price: 85425.5, AveragePrice: 85496.5,
			OrderStatus: "NEW", OrderLastFilledQuantity: 1, OrderFilledAccumulatedQuantity: 2, OrderTradeTime: fixtureTime(1591154240949), SymbolType: symbolType,
		}}}
	}
	testFuturesStreamCases(t, []futuresStreamCase{
		{name: "USDⓈ-M symbol", a: asset.USDTMarginedFutures, stream: "btcusdt@forceOrder", data: usdtMargined + `,"st":1}}`, relayed: usdtMarginedOrder(1)},
		{name: "COIN-M delivery contract", a: asset.CoinMarginedFutures, stream: "btcusd_261225@forceOrder", data: coinMargined + `,"st":2}}`, relayed: coinMarginedOrder(2)},
		{name: "COIN-M symbol on the USDⓈ-M connection", a: asset.USDTMarginedFutures, stream: "btcusd_261225@forceOrder", data: coinMargined + `,"st":2}}`, relayed: coinMarginedOrder(2)},
		{name: "USDⓈ-M symbol on the COIN-M connection", a: asset.CoinMarginedFutures, stream: "btcusdt@forceOrder", data: usdtMargined + `,"st":1}}`, relayed: usdtMarginedOrder(1)},
		{name: "symbol with an unknown symbol type", a: asset.USDTMarginedFutures, stream: "btcusdt@forceOrder", data: usdtMargined + `,"st":3}}`, relayed: usdtMarginedOrder(3)},
		{name: "every symbol, USDⓈ-M order on its connection", a: asset.USDTMarginedFutures, stream: "!forceOrder@arr", data: usdtMargined + `,"st":1}}`, relayed: usdtMarginedOrder(1)},
		{name: "every symbol, COIN-M order on its connection", a: asset.CoinMarginedFutures, stream: "!forceOrder@arr", data: coinMargined + `,"st":2}}`, relayed: coinMarginedOrder(2)},
		{name: "every symbol, COIN-M order on the USDⓈ-M connection", a: asset.USDTMarginedFutures, stream: "!forceOrder@arr", data: coinMargined + `,"st":2}}`},
		{name: "every symbol, USDⓈ-M order on the COIN-M connection", a: asset.CoinMarginedFutures, stream: "!forceOrder@arr", data: usdtMargined + `,"st":1}}`},
		{name: "every symbol, USDⓈ-M connection's order without a symbol type", a: asset.USDTMarginedFutures, stream: "!forceOrder@arr", data: usdtMargined + `}}`, relayed: usdtMarginedOrder(0)},
		{name: "every symbol, COIN-M connection's order without a symbol type", a: asset.CoinMarginedFutures, stream: "!forceOrder@arr", data: coinMargined + `}}`, relayed: coinMarginedOrder(0)},
		{name: "every symbol, unknown symbol type", a: asset.CoinMarginedFutures, stream: "!forceOrder@arr", data: coinMargined + `,"st":3}}`, err: errUnknownSymbolType},
		{name: "undecodable", a: asset.USDTMarginedFutures, stream: "btcusdt@forceOrder", data: `{"e":"forceOrder","o":{"T":"invalid"}}`, undecodable: true},
		{name: "every symbol, undecodable", a: asset.USDTMarginedFutures, stream: "!forceOrder@arr", data: `{"e":"forceOrder","o":{"st":"invalid"}}`, undecodable: true},
	}, func(ctx context.Context, ex *Exchange, tc *futuresStreamCase) error {
		return ex.processFuturesLiquidation(ctx, tc.stream, []byte(tc.data), tc.a)
	})
}

func TestProcessFuturesContractInfo(t *testing.T) {
	t.Parallel()
	// The payloads lack their symbol type and closing brace, which each case adds
	const (
		listed = `{"e":"contractInfo","E":1669356423908,"s":"BTCUSDT","ct":"PERPETUAL","dt":4133404800000,"ot":1569398400000,"cs":"TRADING",` +
			`"bks":[{"bs":1,"bnf":0.5,"bnc":5000,"mmr":0.01,"cf":0.25,"mi":21,"ma":50},{"bs":2,"bnf":5001,"bnc":123456789.12345678,"mmr":0.025,"cf":75,"mi":11,"ma":20}]`
		bracketChanged = `{"e":"contractInfo","E":1669647330375,"s":"BTCUSD_261225","ps":"BTCUSD","ct":"NEXT_QUARTER","dt":1798185600000,"ot":1666594800000,"cs":"PENDING_TRADING",` +
			`"bks":[{"bs":3,"bnf":7,"bnc":500000,"mmr":0.0065,"cf":76,"mi":51,"ma":75}]`
		settling = `{"e":"contractInfo","E":1798185600001,"s":"BTCUSD_261225","ps":"BTCUSD","ct":"CURRENT_QUARTER","dt":1798185600000,"ot":1666594800000,"cs":"SETTLING"`
	)
	usdtMargined := func(symbolType uint64) []any {
		return []any{&FuturesContractInfo{
			EventType: "contractInfo", EventTime: fixtureTime(1669356423908), Symbol: "BTCUSDT", ContractType: "PERPETUAL", DeliveryDateTime: fixtureTime(4133404800000), OnboardDateTime: fixtureTime(1569398400000),
			ContractStatus: "TRADING", SymbolType: symbolType, NotionalBrackets: []FuturesContractInfoBracket{
				{NotionalBracket: 1, BracketFloorNotional: 0.5, BracketNotionalCap: 5000, MaintenanceRatio: 0.01, AuxiliaryNumber: 0.25, MinLeverage: 21, MaxLeverage: 50},
				{NotionalBracket: 2, BracketFloorNotional: 5001, BracketNotionalCap: 123456789.12345678, MaintenanceRatio: 0.025, AuxiliaryNumber: 75, MinLeverage: 11, MaxLeverage: 20},
			},
		}}
	}
	coinMargined := func(symbolType uint64) []any {
		return []any{&FuturesContractInfo{
			EventType: "contractInfo", EventTime: fixtureTime(1669647330375), Symbol: "BTCUSD_261225", Pair: "BTCUSD", ContractType: "NEXT_QUARTER", DeliveryDateTime: fixtureTime(1798185600000), OnboardDateTime: fixtureTime(1666594800000),
			ContractStatus: "PENDING_TRADING", SymbolType: symbolType, NotionalBrackets: []FuturesContractInfoBracket{
				{NotionalBracket: 3, BracketFloorNotional: 7, BracketNotionalCap: 500000, MaintenanceRatio: 0.0065, AuxiliaryNumber: 76, MinLeverage: 51, MaxLeverage: 75},
			},
		}}
	}
	testFuturesStreamCases(t, []futuresStreamCase{
		{name: "USDⓈ-M contract on its connection", a: asset.USDTMarginedFutures, data: listed + `,"st":1}`, relayed: usdtMargined(1)},
		{name: "COIN-M contract on its connection", a: asset.CoinMarginedFutures, data: bracketChanged + `,"st":2}`, relayed: coinMargined(2)},
		{name: "contract without brackets", a: asset.CoinMarginedFutures, data: settling + `,"st":2}`, relayed: []any{&FuturesContractInfo{
			EventType: "contractInfo", EventTime: fixtureTime(1798185600001), Symbol: "BTCUSD_261225", Pair: "BTCUSD", ContractType: "CURRENT_QUARTER", DeliveryDateTime: fixtureTime(1798185600000), OnboardDateTime: fixtureTime(1666594800000),
			ContractStatus: "SETTLING", SymbolType: 2,
		}}},
		{name: "COIN-M contract on the USDⓈ-M connection", a: asset.USDTMarginedFutures, data: bracketChanged + `,"st":2}`},
		{name: "USDⓈ-M contract on the COIN-M connection", a: asset.CoinMarginedFutures, data: listed + `,"st":1}`},
		{name: "USDⓈ-M connection's contract without a symbol type", a: asset.USDTMarginedFutures, data: listed + `}`, relayed: usdtMargined(0)},
		{name: "COIN-M connection's contract without a symbol type", a: asset.CoinMarginedFutures, data: bracketChanged + `}`, relayed: coinMargined(0)},
		{name: "unknown symbol type", a: asset.USDTMarginedFutures, data: listed + `,"st":3}`, err: errUnknownSymbolType},
		{name: "undecodable", a: asset.USDTMarginedFutures, data: `{"e":"contractInfo","bks":{}}`, undecodable: true},
	}, func(ctx context.Context, ex *Exchange, tc *futuresStreamCase) error {
		return ex.processFuturesContractInfo(ctx, []byte(tc.data), tc.a)
	})
}

func TestProcessFuturesMarkPrices(t *testing.T) {
	t.Parallel()
	// entry returns an update whose numbers n sets apart from every other entry's, as Binance sends it and decoded
	entry := func(n int, symbol string, symbolType uint64) (payload string, decoded FuturesMarkPrice) {
		payload = fmt.Sprintf(`{"e":"markPriceUpdate","E":17912832390%d1,"s":%q,"p":"%d2","i":"%d3","P":"%d4","r":"-0.0000%d5","ap":"%d6","T":17913024000%d7,"st":%d}`, n, symbol, n, n, n, n, n, n, symbolType)
		scaled := float64(n * 10)
		return payload, FuturesMarkPrice{
			EventType: "markPriceUpdate", EventTime: fixtureTime(1791283239001 + int64(n)*10), Symbol: symbol, MarkPrice: types.Number(scaled + 2), IndexPrice: types.Number(scaled + 3), EstimatedSettlePrice: types.Number(scaled + 4),
			FundingRate: types.Number(-(scaled + 5) / 1e6), MarkPriceMovingAverage: types.Number(scaled + 6), NextFundingTime: fixtureTime(1791302400007 + int64(n)*10), SymbolType: symbolType,
		}
	}
	perpetual, perpetualPrice := entry(1, "BTCUSDT", 1)
	delivery, deliveryPrice := entry(2, "BTCUSD_261225", 2)
	inverse, inversePrice := entry(3, "BTCUSD_PERP", 2)
	linear, linearPrice := entry(4, "ETHUSDT", 1)
	untyped, untypedPrice := entry(5, "SOLUSDT", 0)
	unknown, unknownPrice := entry(6, "BTCUSDT", 3)
	merged := "[" + strings.Join([]string{delivery, perpetual, unknown, linear, inverse, untyped}, ",") + "]"
	testFuturesStreamCases(t, []futuresStreamCase{
		{name: "USDⓈ-M symbol", a: asset.USDTMarginedFutures, data: perpetual, relayed: []any{&perpetualPrice}},
		{name: "COIN-M delivery contract", a: asset.CoinMarginedFutures, data: delivery, relayed: []any{&deliveryPrice}},
		{name: "COIN-M symbol on the USDⓈ-M connection", a: asset.USDTMarginedFutures, data: inverse, relayed: []any{&inversePrice}},
		{name: "symbol with an unknown symbol type", a: asset.CoinMarginedFutures, data: unknown, relayed: []any{&unknownPrice}},
		{name: "USDⓈ-M connection's entries of every symbol", a: asset.USDTMarginedFutures, data: merged, relayed: []any{[]FuturesMarkPrice{perpetualPrice, linearPrice, untypedPrice}}},
		{name: "COIN-M connection's entries of every symbol", a: asset.CoinMarginedFutures, data: merged, relayed: []any{[]FuturesMarkPrice{deliveryPrice, inversePrice, untypedPrice}}},
		{name: "one entry", a: asset.CoinMarginedFutures, data: "[" + inverse + "]", relayed: []any{[]FuturesMarkPrice{inversePrice}}},
		{name: "entries of the other product alone", a: asset.CoinMarginedFutures, data: "[" + perpetual + "," + linear + "]"},
		{name: "no entry", a: asset.USDTMarginedFutures, data: `[]`},
		{name: "undecodable", a: asset.USDTMarginedFutures, data: `{"e":"markPriceUpdate","T":"invalid"}`, undecodable: true},
		{name: "undecodable entry", a: asset.USDTMarginedFutures, data: "[" + perpetual + `,{"e":"markPriceUpdate","T":"invalid"}]`, undecodable: true},
	}, func(ctx context.Context, ex *Exchange, tc *futuresStreamCase) error {
		return ex.processFuturesMarkPrices(ctx, []byte(tc.data), tc.a)
	})
}

func TestProcessFuturesAssetIndices(t *testing.T) {
	t.Parallel()
	const (
		btcusd = `{"e":"assetIndexUpdate","E":1791285204000,"s":"BTCUSD","i":"86156.1448564","b":"0.05","a":"0.06","B":"81848.33761358","A":"90463.95209922","q":"0.025","g":"0.035","Q":"84002.24123499","G":"88310.04847781"}`
		adausd = `{"e":"assetIndexUpdate","E":1791285204001,"s":"ADAUSD","i":"0.99968617","b":"0.0001","a":"0.0002","B":"0.9995862","A":"0.99978614","q":"0.0003","g":"0.0004","Q":"0.9993862","G":"0.99998614"}`
	)
	btcusdIndex := FuturesAssetIndex{
		EventType: "assetIndexUpdate", EventTime: fixtureTime(1791285204000), Symbol: "BTCUSD", IndexPrice: 86156.1448564, BidBuffer: 0.05, AskBuffer: 0.06, BidRate: 81848.33761358, AskRate: 90463.95209922,
		AutoExchangeBidBuffer: 0.025, AutoExchangeAskBuffer: 0.035, AutoExchangeBidRate: 84002.24123499, AutoExchangeAskRate: 88310.04847781,
	}
	adausdIndex := FuturesAssetIndex{
		EventType: "assetIndexUpdate", EventTime: fixtureTime(1791285204001), Symbol: "ADAUSD", IndexPrice: 0.99968617, BidBuffer: 0.0001, AskBuffer: 0.0002, BidRate: 0.9995862, AskRate: 0.99978614,
		AutoExchangeBidBuffer: 0.0003, AutoExchangeAskBuffer: 0.0004, AutoExchangeBidRate: 0.9993862, AutoExchangeAskRate: 0.99998614,
	}
	testFuturesStreamCases(t, []futuresStreamCase{
		{name: "one asset's index", data: btcusd, relayed: []any{&btcusdIndex}},
		{name: "every asset's index", data: "[" + btcusd + "," + adausd + "]", relayed: []any{[]FuturesAssetIndex{btcusdIndex, adausdIndex}}},
		{name: "array of one index", data: "[" + adausd + "]", relayed: []any{[]FuturesAssetIndex{adausdIndex}}},
		{name: "no index", data: `[]`},
		{name: "undecodable", data: `{"e":"assetIndexUpdate","E":"invalid"}`, undecodable: true},
		{name: "undecodable entry", data: "[" + btcusd + `,{"e":"assetIndexUpdate","E":"invalid"}]`, undecodable: true},
	}, func(ctx context.Context, ex *Exchange, tc *futuresStreamCase) error {
		return ex.processFuturesAssetIndices(ctx, []byte(tc.data))
	})
}

// testFuturesTickerStream checks process, a handler of 24 hour tickers, over single tickers and all-market arrays. Its
// tickers carry the JSON fields of a mini ticker and those extra returns, whose values complete sets in the ticker they
// make. Every number of the nth ticker is its own
func testFuturesTickerStream(t *testing.T, extra func(n int) string, complete func(n int, p *ticker.Price), process func(*Exchange, context.Context, []byte, asset.Item) error) {
	t.Helper()
	registerRelayPauseKey()
	entry := func(n int, symbol string, symbolType uint64) string {
		payload := fmt.Sprintf(`{"E":17912832390%d0,"s":%q,"c":"%d1","o":"%d2","h":"%d3","l":"%d4","v":"%d5","q":"%d6"%s`, n, symbol, n, n, n, n, n, n, extra(n))
		if symbolType == 0 {
			return payload + "}"
		}
		return payload + `,"st":` + strconv.FormatUint(symbolType, 10) + "}"
	}
	price := func(n int, pair currency.Pair, a asset.Item) ticker.Price {
		scaled := float64(n * 10)
		p := ticker.Price{
			Last: scaled + 1, Open: scaled + 2, High: scaled + 3, Low: scaled + 4, BaseVolume: scaled + 5, QuoteVolume: scaled + 6,
			Pair: pair, AssetType: a, LastUpdated: time.UnixMilli(1791283239000 + int64(n)*10),
		}
		if a == asset.CoinMarginedFutures {
			p.BaseVolume, p.QuoteVolume = scaled+6, 0
		}
		complete(n, &p)
		return p
	}
	// Entries of every kind an all-market array may hold for either connection. A symbol listed for the connection does not
	// make up for a symbol type that is not its own
	merged := "[" + strings.Join([]string{
		entry(1, "BTCUSD_261225", 2), entry(2, "BTCUSDT_261225", 1), entry(3, "BTCUSDT", 2), entry(4, "BTCUSD_PERP", 1), entry(5, "BTCUSDT", 3), entry(6, "BTCUSD_PERP", 3),
		entry(7, "ETHUSDT", 1), entry(8, "ETHUSD_PERP", 2), entry(9, "NOTLISTEDUSDT", 1), entry(1, "NOTLISTED_PERP", 2), entry(3, "BTCUSDT", 0), entry(4, "BTCUSD_PERP", 0),
	}, ",") + "]"
	for _, tc := range []struct {
		name        string
		a           asset.Item // the connection's asset
		data        string
		prices      []ticker.Price // the tickers stored and relayed, without their exchange name
		err         error
		undecodable bool
	}{
		{name: "USDⓈ-M symbol", a: asset.USDTMarginedFutures, data: entry(1, "BTCUSDT", 1), prices: []ticker.Price{price(1, testUSDTMarginedFuturesPair, asset.USDTMarginedFutures)}},
		{name: "USDⓈ-M delivery contract", a: asset.USDTMarginedFutures, data: entry(2, "BTCUSDT_261225", 1), prices: []ticker.Price{price(2, testUSDTMarginedFuturesDeliveryPair, asset.USDTMarginedFutures)}},
		{name: "COIN-M symbol", a: asset.CoinMarginedFutures, data: entry(3, "BTCUSD_PERP", 2), prices: []ticker.Price{price(3, testCoinMarginedFuturesPair, asset.CoinMarginedFutures)}},
		{name: "COIN-M delivery contract", a: asset.CoinMarginedFutures, data: entry(4, "BTCUSD_261225", 2), prices: []ticker.Price{price(4, testCoinMarginedFuturesDeliveryPair, asset.CoinMarginedFutures)}},
		{name: "COIN-M symbol on the USDⓈ-M connection", a: asset.USDTMarginedFutures, data: entry(5, "BTCUSD_PERP", 2), prices: []ticker.Price{price(5, testCoinMarginedFuturesPair, asset.CoinMarginedFutures)}},
		{name: "USDⓈ-M symbol on the COIN-M connection", a: asset.CoinMarginedFutures, data: entry(6, "BTCUSDT", 1), prices: []ticker.Price{price(6, testUSDTMarginedFuturesPair, asset.USDTMarginedFutures)}},
		{name: "USDⓈ-M connection's symbol without a symbol type", a: asset.USDTMarginedFutures, data: entry(7, "BTCUSDT", 0), prices: []ticker.Price{price(7, testUSDTMarginedFuturesPair, asset.USDTMarginedFutures)}},
		{name: "COIN-M connection's symbol without a symbol type", a: asset.CoinMarginedFutures, data: entry(8, "BTCUSD_PERP", 0), prices: []ticker.Price{price(8, testCoinMarginedFuturesPair, asset.CoinMarginedFutures)}},
		{name: "unknown symbol type", a: asset.USDTMarginedFutures, data: entry(1, "BTCUSDT", 3), err: errUnknownSymbolType},
		{name: "symbol of the other product", a: asset.USDTMarginedFutures, data: entry(1, "BTCUSDT", 2), err: currency.ErrPairNotFound},
		{name: "USDⓈ-M pair not enabled", a: asset.USDTMarginedFutures, data: entry(1, "ETHUSDT", 1)},
		{name: "COIN-M pair not enabled", a: asset.CoinMarginedFutures, data: entry(1, "ETHUSD_PERP", 2)},
		{name: "undecodable", a: asset.USDTMarginedFutures, data: `{"E":"invalid","s":"BTCUSDT","st":1}`, undecodable: true},
		{name: "every symbol on the USDⓈ-M connection", a: asset.USDTMarginedFutures, data: merged, prices: []ticker.Price{
			price(2, testUSDTMarginedFuturesDeliveryPair, asset.USDTMarginedFutures), price(3, testUSDTMarginedFuturesPair, asset.USDTMarginedFutures),
		}},
		{name: "every symbol on the COIN-M connection", a: asset.CoinMarginedFutures, data: merged, prices: []ticker.Price{
			price(1, testCoinMarginedFuturesDeliveryPair, asset.CoinMarginedFutures), price(4, testCoinMarginedFuturesPair, asset.CoinMarginedFutures),
		}},
		{name: "array of one ticker", a: asset.CoinMarginedFutures, data: "[" + entry(5, "BTCUSD_PERP", 2) + "]", prices: []ticker.Price{price(5, testCoinMarginedFuturesPair, asset.CoinMarginedFutures)}},
		{name: "array without an enabled pair of the connection", a: asset.USDTMarginedFutures, data: "[" + entry(1, "BTCUSD_PERP", 2) + "," + entry(2, "ETHUSDT", 1) + "]"},
		{name: "empty array", a: asset.USDTMarginedFutures, data: "[]"},
		{name: "undecodable array", a: asset.USDTMarginedFutures, data: "[" + entry(1, "BTCUSDT", 1) + `,{"E":"invalid","s":"BTCUSDT_261225","st":1}]`, undecodable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newFuturesStreamTestExchange(t)
			exp := slices.Clone(tc.prices)
			for i := range exp {
				exp[i].ExchangeName = ex.Name
			}
			stored := func() []ticker.Price {
				tickers, _ := ticker.GetExchangeTickers(ex.Name) // fails while the exchange has no ticker stored
				prices := make([]ticker.Price, len(tickers))
				for i := range tickers {
					prices[i] = *tickers[i]
				}
				return prices
			}
			var relays int
			err := process(ex, &relayPauseContext{Context: t.Context(), pause: func() {
				relays++
				assert.ElementsMatch(t, exp, stored(), "every ticker should be stored before it is relayed")
			}}, []byte(tc.data), tc.a)
			if tc.undecodable {
				assert.Error(t, err, "an undecodable payload should be reported")
			} else {
				assert.ErrorIs(t, err, tc.err, "handling the payload should return the expected error")
			}
			assert.ElementsMatch(t, exp, stored(), "the tickers of the connection's product and enabled pairs should be stored alone")
			if len(exp) == 0 {
				assert.Empty(t, relayedPayloads(ex), "nothing should be relayed without a ticker stored")
				return
			}
			assert.Equal(t, 1, relays, "the tickers stored should be relayed once with the caller's context")
			relayed := any(&exp[0])
			if tc.data[0] == '[' {
				relayed = exp
			}
			assert.Equal(t, []any{relayed}, relayedPayloads(ex), "the tickers stored should be relayed in the payload's order, those of an array together")

			ex.Websocket.DataHandler = stream.NewRelay(1)
			require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), "fills the relay"), "Send must not error")
			assert.ErrorContains(t, process(ex, t.Context(), []byte(tc.data), tc.a), "channel buffer is full", "a ticker that cannot be relayed should be reported")
		})
	}
	for name, data := range map[string]string{
		"ticker that fails processing": entry(1, "BTCUSDT", 1),
		"array that fails processing":  "[" + entry(1, "BTCUSDT", 1) + "," + entry(2, "BTCUSDT_261225", 1) + "]",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := newFuturesStreamTestExchange(t)
			ex.Name = "" // the store refuses a ticker without its exchange's name
			assert.ErrorIs(t, process(ex, t.Context(), []byte(data), asset.USDTMarginedFutures), common.ErrExchangeNameNotSet, "a ticker the store refuses should be reported")
			assert.Empty(t, relayedPayloads(ex), "a ticker the store refuses should not be relayed")
		})
	}
}

func TestProcessFuturesTickers(t *testing.T) {
	t.Parallel()
	testFuturesTickerStream(t, func(n int) string {
		return fmt.Sprintf(`,"e":"24hrTicker","ps":"PAIR","p":"%d07","P":"%d8","w":"%d9","Q":"%d17","O":1791196800%d00,"C":1791283239%d99,"F":%d18,"L":%d19,"n":%d20`, n, n, n, n, n, n, n, n, n)
	}, func(n int, p *ticker.Price) {
		p.PercentChange24Hour, p.VolumeWeightedAveragePrice, p.LastSize = float64(n*10+8), float64(n*10+9), float64(n*100+17)
	}, (*Exchange).processFuturesTickers)
}

func TestFuturesTickerPrice(t *testing.T) {
	t.Parallel()
	source := &FuturesTicker{
		EventType: "24hrTicker", EventTime: fixtureTime(1791283239234), Symbol: "SYMBOL", Pair: "PAIR", PriceChange: 9.9, PriceChangePercent: -0.012, WeightedAveragePrice: 85685.71, LastPrice: 123456789.12345678,
		LastQuantity: 0.00000001, OpenPrice: 86016.5, HighPrice: 123456790, LowPrice: 84910, TotalTradedBaseAssetVolume: 119489.809, TotalTradedQuoteAssetVolume: 10238568766.13,
		StatisticsOpenTime: fixtureTime(1791196800000), StatisticsCloseTime: fixtureTime(1791283239999), FirstTradeID: 8146765064, LastTradeID: 8149534072, TotalNumberOfTrades: 2756829, SymbolType: 7,
	}
	exp := func(pair currency.Pair, a asset.Item, baseVolume, quoteVolume float64) ticker.Price {
		return ticker.Price{
			Last: 123456789.12345678, LastSize: 0.00000001, VolumeWeightedAveragePrice: 85685.71, High: 123456790, Low: 84910, Open: 86016.5, PercentChange24Hour: -0.012,
			BaseVolume: baseVolume, QuoteVolume: quoteVolume, Pair: pair, ExchangeName: "ticker conversion", AssetType: a, LastUpdated: time.UnixMilli(1791283239234),
		}
	}
	for _, tc := range []struct {
		name string
		t    *FuturesTicker
		pair currency.Pair
		a    asset.Item
		exp  ticker.Price
	}{
		{"USDⓈ-M", source, testUSDTMarginedFuturesPair, asset.USDTMarginedFutures, exp(testUSDTMarginedFuturesPair, asset.USDTMarginedFutures, 119489.809, 10238568766.13)},
		{"COIN-M", source, testCoinMarginedFuturesPair, asset.CoinMarginedFutures, exp(testCoinMarginedFuturesPair, asset.CoinMarginedFutures, 10238568766.13, 0)},
		{"COIN-M delivery contract", source, testCoinMarginedFuturesDeliveryPair, asset.CoinMarginedFutures, exp(testCoinMarginedFuturesDeliveryPair, asset.CoinMarginedFutures, 10238568766.13, 0)},
		{"no trade in the window", &FuturesTicker{EventTime: fixtureTime(1791283239234), FirstTradeID: -1, LastTradeID: -1}, testUSDTMarginedFuturesPair, asset.USDTMarginedFutures, ticker.Price{
			Pair: testUSDTMarginedFuturesPair, ExchangeName: "ticker conversion", AssetType: asset.USDTMarginedFutures, LastUpdated: time.UnixMilli(1791283239234),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			ex.Name = "ticker conversion"
			assert.Equal(t, tc.exp, ex.futuresTickerPrice(tc.t, tc.pair, tc.a), "futuresTickerPrice should convert every field, COIN-M's base volume being its quote volume field")
		})
	}
}

func TestProcessFuturesMiniTickers(t *testing.T) {
	t.Parallel()
	testFuturesTickerStream(t, func(int) string { return `,"e":"24hrMiniTicker","ps":"PAIR"` }, func(int, *ticker.Price) {}, (*Exchange).processFuturesMiniTickers)
}

func TestFuturesMiniTickerPrice(t *testing.T) {
	t.Parallel()
	source := &FuturesMiniTicker{
		EventType: "24hrMiniTicker", EventTime: fixtureTime(1791283239234), Symbol: "SYMBOL", Pair: "PAIR", ClosePrice: 123456789.12345678, OpenPrice: 0.00000001, HighPrice: 123456790, LowPrice: 0.00000002,
		TotalTradedBaseAssetVolume: 119489.809, TotalTradedQuoteAssetVolume: 10238568766.13, SymbolType: 7,
	}
	for _, tc := range []struct {
		name                    string
		pair                    currency.Pair
		a                       asset.Item
		baseVolume, quoteVolume float64
	}{
		{"USDⓈ-M", testUSDTMarginedFuturesPair, asset.USDTMarginedFutures, 119489.809, 10238568766.13},
		{"USDⓈ-M delivery contract", testUSDTMarginedFuturesDeliveryPair, asset.USDTMarginedFutures, 119489.809, 10238568766.13},
		{"COIN-M", testCoinMarginedFuturesPair, asset.CoinMarginedFutures, 10238568766.13, 0},
		{"COIN-M delivery contract", testCoinMarginedFuturesDeliveryPair, asset.CoinMarginedFutures, 10238568766.13, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			ex.Name = "mini ticker conversion"
			assert.Equal(t, ticker.Price{
				Last: 123456789.12345678, Open: 0.00000001, High: 123456790, Low: 0.00000002, BaseVolume: tc.baseVolume, QuoteVolume: tc.quoteVolume,
				Pair: tc.pair, ExchangeName: "mini ticker conversion", AssetType: tc.a, LastUpdated: time.UnixMilli(1791283239234),
			}, ex.futuresMiniTickerPrice(source, tc.pair, tc.a), "futuresMiniTickerPrice should convert every field, COIN-M's base volume being its quote volume field")
		})
	}
}

func TestProcessFuturesKline(t *testing.T) {
	t.Parallel()
	// payload returns a candle of symbol whose own symbol, taker volumes and other times and counts are not the item's
	payload := func(symbol, interval string, closed bool) string {
		return fmt.Sprintf(`{"e":"kline","E":1791283466336,"s":%q,"k":{"t":1791283440000,"T":1791283499999,"s":"SYMBOL","i":%q,"f":1157454853,"L":1157454905,"o":"86111.5","c":"123456789.12345678","h":"123456790","l":"0.00000001","v":"546","n":53,"x":%t,"q":"0.63398896","V":"543","Q":"0.63050617","B":"1"}}`, symbol, interval, closed)
	}
	item := func(pair currency.Pair, a asset.Item, interval kline.Interval, issues string) []any {
		return []any{kline.Item{Exchange: "futures candles", Pair: pair, Asset: a, Interval: interval, Candles: []kline.Candle{{
			Time: time.UnixMilli(1791283440000), Open: 86111.5, High: 123456790, Low: 0.00000001, Close: 123456789.12345678, Volume: 546, ValidationIssues: issues,
		}}}}
	}
	testFuturesStreamCases(t, []futuresStreamCase{
		{name: "closed USDⓈ-M candle", a: asset.USDTMarginedFutures, data: payload("BTCUSDT", "1m", true), relayed: item(testUSDTMarginedFuturesPair, asset.USDTMarginedFutures, kline.OneMin, "")},
		{name: "open USDⓈ-M delivery contract candle", a: asset.USDTMarginedFutures, data: payload("BTCUSDT_261225", "3d", false), relayed: item(testUSDTMarginedFuturesDeliveryPair, asset.USDTMarginedFutures, kline.ThreeDay, kline.PartialCandle)},
		{name: "open COIN-M candle", a: asset.CoinMarginedFutures, data: payload("BTCUSD_PERP", "1w", false), relayed: item(testCoinMarginedFuturesPair, asset.CoinMarginedFutures, kline.OneWeek, kline.PartialCandle)},
		{name: "closed COIN-M delivery contract candle", a: asset.CoinMarginedFutures, data: payload("BTCUSD_261225", "1M", true), relayed: item(testCoinMarginedFuturesDeliveryPair, asset.CoinMarginedFutures, kline.OneMonth, "")},
		{name: "unknown interval", a: asset.USDTMarginedFutures, data: payload("BTCUSDT", "2m", true), err: kline.ErrInvalidInterval},
		{name: "COIN-M symbol on the USDⓈ-M connection", a: asset.USDTMarginedFutures, data: payload("BTCUSD_PERP", "1m", true), err: currency.ErrPairNotFound},
		{name: "USDⓈ-M symbol on the COIN-M connection", a: asset.CoinMarginedFutures, data: payload("BTCUSDT", "1m", true), err: currency.ErrPairNotFound},
		{name: "USDⓈ-M pair not enabled", a: asset.USDTMarginedFutures, data: payload("ETHUSDT", "1m", true)},
		{name: "COIN-M pair not enabled", a: asset.CoinMarginedFutures, data: payload("ETHUSD_PERP", "1m", true)},
		{name: "undecodable", a: asset.USDTMarginedFutures, data: `{"e":"kline","s":"BTCUSDT","k":{"t":"invalid","i":"1m"}}`, undecodable: true},
	}, func(ctx context.Context, ex *Exchange, tc *futuresStreamCase) error {
		ex.Name = "futures candles"
		return ex.processFuturesKline(ctx, []byte(tc.data), tc.a)
	})
}

func TestHandleFuturesUserData(t *testing.T) { //nolint:tparallel // the cases share ex and conn, so they run in order while the test runs in parallel
	t.Parallel()
	ex := newDerivativesTestExchange(t)
	conn := &matchRecordingConnection{}
	require.NoError(t, ex.wsHandleUSDTMarginedFuturesUserData(t.Context(), conn, []byte(`{"result":null,"id":3}`)), "a request reply must be routed")
	assert.Equal(t, []any{int64(3)}, conn.signatures, "a request reply should be routed by its id")
	// The cases share ex and conn, whose relayed payloads are checked after them, so they run in order
	for data, wantErr := range map[string]error{
		``:                      errUnhandledStreamEvent,
		`{"E":1}`:               errUnhandledStreamEvent,
		`{"e":"UNKNOWN_EVENT"}`: errUnhandledStreamEvent,
		`{"e":"ORDER_TRADE_UPDATE","o":{"s":"BTCUSDT","S":"UP"}}`:                                  order.ErrSideIsInvalid,
		`{"e":"ORDER_TRADE_UPDATE","o":{"s":"BTCUSDT","S":"BUY","o":"ICEBERG"}}`:                   order.ErrUnrecognisedOrderType,
		`{"e":"ORDER_TRADE_UPDATE","o":{"s":"BTCUSDT","S":"BUY","o":"LIMIT","X":"SUSPENDED"}}`:     errUnknownOrderStatus,
		`{"e":"ORDER_TRADE_UPDATE","o":{"s":"BTCUSDT","S":"BUY","o":"LIMIT","X":"NEW","f":"GTE"}}`: order.ErrInvalidTimeInForce,
	} {
		t.Run(subtestName(data), func(t *testing.T) {
			frame := `{"stream":"` + testListenKey + `"}`
			if data != "" {
				frame = `{"stream":"` + testListenKey + `","data":` + data + `}`
			}
			err := ex.wsHandleUSDTMarginedFuturesUserData(t.Context(), conn, []byte(frame))
			require.ErrorIsf(t, err, wantErr, "wsHandleUSDTMarginedFuturesUserData must reject %s", data)
			assert.NotContains(t, err.Error(), testListenKey, "user data errors should never quote the listen key")
		})
	}
	// The cases share ex and conn, as the cases above do, so they run in order
	for _, data := range []string{
		`{"e":"ORDER_TRADE_UPDATE","E":"invalid"}`,
		`{"e":"ALGO_UPDATE","E":"invalid"}`,
		`{"e":"ACCOUNT_UPDATE","E":"invalid"}`,
		`{"e":"MARGIN_CALL","E":"invalid"}`,
		`{"e":"listenKeyExpired","E":"invalid"}`,
	} {
		t.Run(subtestName(data), func(t *testing.T) {
			assert.Errorf(t, ex.wsHandleUSDTMarginedFuturesUserData(t.Context(), conn, []byte(`{"stream":"`+testListenKey+`","data":`+data+`}`)), "wsHandleUSDTMarginedFuturesUserData should reject %s", data)
		})
	}
	assert.Empty(t, relayedPayloads(ex), "nothing should be relayed for rejected frames")
}

func TestWebsocketHandleUSDTMarginedFuturesData(t *testing.T) {
	t.Parallel()
	ex := newDerivativesTestExchange(t)
	useTestOrderbookSync(ex, func(context.Context, currency.Pair, asset.Item) (*orderbook.Book, error) {
		return nil, errTestNoSnapshot
	})
	for _, path := range []string{"testdata/wsUFuturesPublic.jsonl", "testdata/wsUFuturesMarket.jsonl"} {
		require.NoError(t, handleFramesWithin(t.Context(), ex.wsHandleUSDTMarginedFuturesData, fixtureFrames(t, path)), "handling the fixture must return")
	}
	miniTicker := ticker.Price{
		Last: 86026.4, High: 86683.9, Low: 84910, Open: 86016.5, BaseVolume: 119489.809, QuoteVolume: 10238568766.13,
		Pair: testUSDTMarginedFuturesPair, ExchangeName: ex.Name, AssetType: asset.USDTMarginedFutures, LastUpdated: time.UnixMilli(1791283239234),
	}
	tick := ticker.Price{
		Last: 86026.4, LastSize: 0.05, VolumeWeightedAveragePrice: 85685.71, High: 86683.9, Low: 84910, Open: 86016.5, PercentChange24Hour: 0.012,
		BaseVolume: 119489.809, QuoteVolume: 10238568766.13, Pair: testUSDTMarginedFuturesPair, ExchangeName: ex.Name, AssetType: asset.USDTMarginedFutures,
		LastUpdated: time.UnixMilli(1791283239234),
	}
	markPrice := FuturesMarkPrice{
		EventType: "markPriceUpdate", EventTime: fixtureTime(1791283239000), Symbol: "BTCUSDT", MarkPrice: 86026.4, IndexPrice: 86059.26913043,
		EstimatedSettlePrice: 86090.55903865, FundingRate: -0.00003629, MarkPriceMovingAverage: 86026.3, NextFundingTime: fixtureTime(1791302400000), SymbolType: 1,
	}
	assetIndex := FuturesAssetIndex{
		EventType: "assetIndexUpdate", EventTime: fixtureTime(1791285204000), Symbol: "BTCUSD", IndexPrice: 86156.1448564, BidBuffer: 0.05, AskBuffer: 0.06,
		BidRate: 81848.33761358, AskRate: 90463.95209922, AutoExchangeBidBuffer: 0.025, AutoExchangeAskBuffer: 0.035, AutoExchangeBidRate: 84002.24123499,
		AutoExchangeAskRate: 88310.04847781,
	}
	exp := []any{
		&FuturesBookTicker{
			EventType: "bookTicker", UpdateID: 11747004261523, EventTime: fixtureTime(1791283218110), TransactionTime: fixtureTime(1791283218109),
			Symbol: "BTCUSDT", Pair: "BTCUSDT", BestBidPrice: 85999.9, BestBidQuantity: 15.739, BestAskPrice: 86000, BestAskQuantity: 4.613, SymbolType: 1,
		},
		&FuturesDepthUpdate{
			EventType: "depthUpdate", EventTime: fixtureTime(1791285277442), TransactionTime: fixtureTime(1791285277441), Symbol: "BTCUSDT", Pair: "BTCUSDT",
			FirstUpdateID: 11747185666708, FinalUpdateID: 11747185738417, PreviousFinalUpdateID: 11747185666537,
			Bids:       orderbook.LevelsArrayPriceAmount{{Price: 84441.6, Amount: 0.019}, {Price: 84444.9, Amount: 0.01}},
			Asks:       orderbook.LevelsArrayPriceAmount{{Price: 86160.1, Amount: 0.32}, {Price: 86160.2, Amount: 0.004}},
			SymbolType: 1,
		},
		[]trade.Data{{
			TID: "3476465318", Exchange: ex.Name, CurrencyPair: testUSDTMarginedFuturesPair, AssetType: asset.USDTMarginedFutures, Side: order.Sell,
			Price: 86000, Amount: 4.577, Timestamp: time.UnixMilli(1791283227688),
		}},
		&FuturesLiquidationOrder{
			EventType: "forceOrder", EventTime: fixtureTime(1791285206184),
			Order: FuturesLiquidationOrderDetail{
				Symbol: "BTCUSDT", Pair: "BTCUSDT", Side: "SELL", OrderType: "LIMIT", TimeInForce: "IOC", OriginalQuantity: 0.042, Price: 85910.1,
				AveragePrice: 86012.3, OrderStatus: "FILLED", OrderLastFilledQuantity: 0.012, OrderFilledAccumulatedQuantity: 0.042,
				OrderTradeTime: fixtureTime(1791285205175), SymbolType: 1,
			},
		},
		[]ticker.Price{miniTicker},
		&miniTicker,
		[]ticker.Price{tick},
		&tick,
		&FuturesCompositeIndex{
			EventType: "compositeIndex", EventTime: fixtureTime(1791285204001), Symbol: "BTCDOMUSDT", Price: 5202.64806682, BaseAssetCategory: "quoteAsset",
			Composition: []FuturesCompositeIndexComposition{
				{BaseAsset: currency.BTC, QuoteAsset: currency.ETH, WeightInQuantity: 73.39600873, WeightInPercentage: 0.447459, IndexPrice: 31.76492999},
				{BaseAsset: currency.BTC, QuoteAsset: currency.SOL, WeightInQuantity: 0.68201057, WeightInPercentage: 0.094744, IndexPrice: 716.7927661},
			},
		},
		&FuturesContinuousKline{
			EventType: "continuous_kline", EventTime: fixtureTime(1791283239106), Pair: "BTCUSDT", ContractType: "PERPETUAL",
			Kline: FuturesContinuousCandle{
				StartTime: fixtureTime(1791283200000), CloseTime: fixtureTime(1791283259999), Interval: "1m", FirstUpdateID: 11747002966903,
				LastUpdateID: 11747005833109, OpenPrice: 85999.9, ClosePrice: 86026.5, HighPrice: 86026.5, LowPrice: 85999.8, Volume: 10.516,
				NumberOfTrades: 447, IsClosed: true, QuoteAssetVolume: 904406.8029, TakerBuyVolume: 7.507, TakerBuyQuoteAssetVolume: 645620.8782, Ignore: 1,
			},
		},
		&FuturesContractInfo{
			EventType: "contractInfo", EventTime: fixtureTime(1669356423908), Symbol: "BTCUSDT", ContractType: "PERPETUAL",
			DeliveryDateTime: fixtureTime(4133404800000), OnboardDateTime: fixtureTime(1569398400000), ContractStatus: "TRADING",
			NotionalBrackets: []FuturesContractInfoBracket{
				{NotionalBracket: 1, BracketFloorNotional: 0.5, BracketNotionalCap: 5000, MaintenanceRatio: 0.01, AuxiliaryNumber: 0.25, MinLeverage: 21, MaxLeverage: 50},
				{NotionalBracket: 2, BracketFloorNotional: 5000, BracketNotionalCap: 25000, MaintenanceRatio: 0.025, AuxiliaryNumber: 75, MinLeverage: 11, MaxLeverage: 20},
			},
			SymbolType: 1,
		},
		kline.Item{
			Exchange: ex.Name, Pair: testUSDTMarginedFuturesPair, Asset: asset.USDTMarginedFutures, Interval: kline.OneMin,
			Candles: []kline.Candle{{Time: time.UnixMilli(1791283200000), Open: 85999.9, High: 86000.1, Low: 85999.8, Close: 86000, Volume: 5.427}},
		},
		&markPrice,
		[]FuturesMarkPrice{markPrice},
		[]FuturesAssetIndex{assetIndex, {
			EventType: "assetIndexUpdate", EventTime: fixtureTime(1791285204000), Symbol: "USDTUSD", IndexPrice: 0.99968617, BidBuffer: 0.0001, AskBuffer: 0.0002,
			BidRate: 0.9995862, AskRate: 0.99978614, AutoExchangeBidBuffer: 0.0001, AutoExchangeAskBuffer: 0.0003, AutoExchangeBidRate: 0.9995862,
			AutoExchangeAskRate: 0.99978614,
		}},
		&assetIndex,
		&FuturesTradingSession{EventType: "EquityUpdate", EventTime: fixtureTime(1791285203779), SessionStartTime: fixtureTime(1791273600000), SessionEndTime: fixtureTime(1791293400000), SessionType: "PRE_MARKET"},
	}
	assert.Equal(t, exp, relayedPayloads(ex), "wsHandleUSDTMarginedFuturesData should relay every stream of the connection's product and enabled pairs")
}

// normaliseBalanceTimes clears the local arrival times UpdateBalance stamps, after checking they are set
func normaliseBalanceTimes(tb testing.TB, payloads []any) {
	tb.Helper()
	for _, p := range payloads {
		subAccounts, ok := p.(accounts.SubAccounts)
		if !ok {
			continue
		}
		for _, s := range subAccounts {
			for c, b := range s.Balances {
				assert.WithinDurationf(tb, time.Now(), b.UpdatedAt, time.Minute, "%s balance should be stamped with its arrival time", c)
				b.UpdatedAt = time.Time{}
				s.Balances[c] = b
			}
		}
	}
}

// isEventFrame reports whether a user data frame carries an event, which some tests exercise separately
func isEventFrame(frame []byte, event string) bool {
	_, _, e, err := decodeStreamFrame(frame)
	return err == nil && e == event
}

func TestWebsocketHandleUSDTMarginedFuturesUserData(t *testing.T) {
	t.Parallel()
	ex := newDerivativesTestExchange(t)
	for _, frame := range fixtureFrames(t, "testdata/wsUFuturesUserData.jsonl") {
		if isEventFrame(frame, "listenKeyExpired") {
			continue // TestProcessListenKeyExpired renews the stream over a connection
		}
		require.NoErrorf(t, ex.wsHandleUSDTMarginedFuturesUserData(t.Context(), nil, frame), "wsHandleUSDTMarginedFuturesUserData must not error for %s", frame)
	}
	payloads := relayedPayloads(ex)
	normaliseBalanceTimes(t, payloads)
	updated := time.UnixMilli(1564745798938)
	exp := []any{
		&FuturesMarginCall{
			EventType: "MARGIN_CALL", EventTime: fixtureTime(1587727187525), CrossWalletBalance: 3.16812045,
			Positions: []FuturesMarginCallPosition{{
				Symbol: "BTCUSDT", PositionSide: "LONG", PositionAmount: 1.327, MarginType: "CROSSED", IsolatedWallet: 0.5, MarkPrice: 86187.17127,
				UnrealisedPNL: -1.166074, MaintenanceMarginRequired: 1.614445,
			}},
		},
		accounts.SubAccounts{{AssetType: asset.USDTMarginedFutures, Balances: accounts.CurrencyBalances{
			currency.USDT: {Currency: currency.USDT, Total: 122624.12345678, Free: 122624.12345678},
			currency.BNB:  {Currency: currency.BNB, Total: 1, Free: 1},
		}}},
		[]futures.Position{
			{
				Exchange: ex.Name, Asset: asset.USDTMarginedFutures, Pair: testUSDTMarginedFuturesPair, PositionMargin: decimal.MustFromFloat(86.1),
				RealisedPNL: decimal.MustFromFloat(200), UnrealisedPNL: decimal.MustFromFloat(1.8245), Status: order.Open,
				OpeningPrice: decimal.MustFromFloat(86100), OpeningDirection: order.Short, LatestSize: decimal.MustFromFloat(-0.02).Abs(),
				LatestDirection: order.Short, LastUpdated: updated,
			},
			{
				Exchange: ex.Name, Asset: asset.USDTMarginedFutures, Pair: testUSDTMarginedFuturesPair, PositionMargin: decimal.MustFromFloat(0),
				RealisedPNL: decimal.MustFromFloat(12.5), UnrealisedPNL: decimal.MustFromFloat(0), Status: order.Closed,
				OpeningPrice: decimal.MustFromFloat(0), OpeningDirection: order.Long, LatestSize: decimal.MustFromFloat(0).Abs(),
				LatestDirection: order.Long, LastUpdated: updated, CloseDate: updated,
			},
		},
		&order.Detail{
			TimeInForce: order.GoodTillCancel, ReduceOnly: true, Price: 86100.1, Amount: 0.5, TriggerPrice: 86476.89, AverageExecutedPrice: 86104.2,
			ExecutedAmount: 0.25, Cost: 21526.05, CostAsset: currency.USDT, RemainingAmount: 0.25, Fee: 0.03444168, FeeAsset: currency.USDT, Exchange: ex.Name, OrderID: "8886774", ClientOrderID: "TEST",
			Type: order.TrailingStop, Side: order.Sell, Status: order.PartiallyFilled, AssetType: asset.USDTMarginedFutures,
			Date: time.UnixMilli(1568879465650), LastUpdated: time.UnixMilli(1568879465650), Pair: testUSDTMarginedFuturesPair,
			Trades: []order.TradeHistory{{
				Price: 86104.2, Amount: 0.125, Fee: 0.03444168, Exchange: ex.Name, TID: "10125", Type: order.TrailingStop, Side: order.Sell,
				Timestamp: time.UnixMilli(1568879465650), IsMaker: true, FeeAsset: "USDT",
			}},
		},
		&FuturesAccountConfigUpdate{
			EventType: "ACCOUNT_CONFIG_UPDATE", EventTime: fixtureTime(1611646737479), TransactionTime: fixtureTime(1611646737476),
			AccountConfiguration: &FuturesAccountConfiguration{Symbol: "BTCUSDT", Leverage: 25},
		},
		&FuturesAccountConfigUpdate{
			EventType: "ACCOUNT_CONFIG_UPDATE", EventTime: fixtureTime(1611646737480), TransactionTime: fixtureTime(1611646737477),
			UserAccountConfiguration: &FuturesUserAccountConfiguration{MultiAssetsMode: true},
		},
		&FuturesTradeLite{
			EventType: "TRADE_LITE", EventTime: fixtureTime(1721895408092), TransactionTime: fixtureTime(1721895408214), Symbol: "BTCUSDT",
			OriginalQuantity: 0.001, OriginalPrice: 86000.1, IsMaker: true, ClientOrderID: "z8hcUoOsqEdKMeKPSABslD", Side: "BUY",
			LastFilledPrice: 86000.1, OrderLastFilledQuantity: 0.001, TradeID: 109100866, OrderID: 8886775,
		},
		&FuturesConditionalOrderTriggerReject{
			EventType: "CONDITIONAL_ORDER_TRIGGER_REJECT", EventTime: fixtureTime(1685517224945), MessageSendTime: fixtureTime(1685517224955),
			OrderReject: FuturesConditionalOrderReject{Symbol: "BTCUSDT", OrderID: 155618472834, RejectReason: "Due to the order could not be filled immediately, the FOK order has been rejected."},
		},
		&FuturesStrategyUpdate{
			EventType: "STRATEGY_UPDATE", TransactionTime: fixtureTime(1669261797627), EventTime: fixtureTime(1669261797628),
			StrategyUpdate: FuturesStrategy{StrategyID: 176054594, StrategyType: "GRID", StrategyStatus: "NEW", Symbol: "BTCUSDT", UpdateTime: fixtureTime(1669261797627), OpCode: 8007},
		},
		&FuturesGridUpdate{
			EventType: "GRID_UPDATE", TransactionTime: fixtureTime(1669262908216), EventTime: fixtureTime(1669262908218),
			GridUpdate: FuturesGridStrategy{
				StrategyID: 176057039, StrategyType: "GRID", StrategyStatus: "WORKING", Symbol: "BTCUSDT", RealisedPNL: -0.00300716,
				UnmatchedAveragePrice: 86720, UnmatchedQuantity: -0.001, UnmatchedFee: -0.00300716, MatchedPNL: 0.5, UpdateTime: fixtureTime(1669262908197),
			},
		},
		&FuturesAlgoUpdate{
			EventType: "ALGO_UPDATE", TransactionTime: fixtureTime(1750515742297), EventTime: fixtureTime(1750515742303),
			Order: FuturesAlgoUpdateOrder{
				ClientAlgoID: "Q5xaq5EGKgXXa0fD7fs0Ip", AlgoID: 2148719, AlgoType: "CONDITIONAL", OrderType: "TAKE_PROFIT", Symbol: "BTCUSDT",
				Side: "SELL", PositionSide: "BOTH", TimeInForce: "GTC", Quantity: 0.01, AlgoStatus: "TRIGGERED", OrderID: "8886776",
				AverageFillPrice: 86750, ExecutedQuantity: 0.01, ActualOrderType: "LIMIT", TriggerPrice: 86750, OrderPrice: 86750,
				SelfTradePreventionMode: "EXPIRE_MAKER", WorkingType: "CONTRACT_PRICE", PriceMatchMode: "NONE", IsCloseAll: true,
				IsPriceProtected: true, IsReduceOnly: true, TriggerTime: fixtureTime(1750515742290), GoodTillDate: fixtureTime(1750602142297),
				FailedReason: "Reduce Only reject", IsActivated: true,
			},
		},
		&order.Detail{
			TimeInForce: order.GoodTillCancel, ReduceOnly: true, Price: 86750, Amount: 0.01, TriggerPrice: 86750, AverageExecutedPrice: 86750,
			ExecutedAmount: 0.01, Exchange: ex.Name, OrderID: "algo-2148719", ClientOrderID: "Q5xaq5EGKgXXa0fD7fs0Ip", TriggeredOrderID: "8886776", Type: order.TakeProfitLimit,
			Side: order.Sell, Status: order.Active, AssetType: asset.USDTMarginedFutures, Date: time.UnixMilli(1750515742297),
			LastUpdated: time.UnixMilli(1750515742297), Pair: testUSDTMarginedFuturesPair,
		},
	}
	assert.Equal(t, exp, payloads, "wsHandleUSDTMarginedFuturesUserData should relay every user data event")
	creds, err := ex.GetCredentials(t.Context())
	require.NoError(t, err, "GetCredentials must not error")
	stored, err := ex.Accounts.GetBalance("", creds, asset.USDTMarginedFutures, currency.USDT)
	require.NoError(t, err, "the account update must store the balance")
	assert.Equal(t, 122624.12345678, stored.Total, "the account update should store the wallet balance")
}

// Pairs of symbols listed since the available pairs were stored, as user data derives them. Formatting a pair upper
// case, as the stored format is, marks its codes upper case, so a delivery date has to be marked too
var (
	testCoinMarginedFuturesUnlistedPair = currency.NewPairWithDelimiter("BTCUSD", "261225", currency.UnderscoreDelimiter).Upper()
	testOptionsUnlistedPair             = currency.NewPairWithDelimiter("BTC", "261031-90000-C", currency.DashDelimiter)
)

func TestUserDataPair(t *testing.T) { //nolint:tparallel // the cases share ex, so they run in order while the test runs in parallel
	t.Parallel()
	ex := newDerivativesTestExchange(t)
	// USD ends FDUSD, so its pairs are either side of the FDUSD one
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSD(), currency.NewPair(currency.BTC, currency.NewCode("FDUSD")), currency.NewPair(currency.ETH, currency.USD), currency.NewPair(currency.BTC, currency.NewCode("U"))}, false), "StorePairs must not error")
	// The cases share ex, whose options pairs are deleted after them, so they run in order
	for _, tc := range []struct {
		symbol  string
		a       asset.Item
		exp     currency.Pair
		wantErr error
	}{
		{"BTCUSDT", asset.USDTMarginedFutures, testUSDTMarginedFuturesPair, nil},
		{"ETHUSD_PERP", asset.CoinMarginedFutures, testCoinMarginedFuturesDisabledPair, nil},
		{"BTC-261030-85000-C", asset.Options, testOptionsPair, nil},
		{"BTCUSD_261225", asset.CoinMarginedFutures, testCoinMarginedFuturesUnlistedPair, nil},
		{"BTC-261031-90000-C", asset.Options, testOptionsUnlistedPair, nil},
		{"NEWCOINUSDT", asset.USDTMarginedFutures, currency.NewPairWithDelimiter("NEWCOIN", "USDT", currency.UnderscoreDelimiter), nil},
		{"NEWCOINXYZ", asset.USDTMarginedFutures, currency.EMPTYPAIR, currency.ErrPairNotFound},
		{"USDT", asset.USDTMarginedFutures, currency.EMPTYPAIR, currency.ErrPairNotFound},
		{"NEWCOINFDUSD", asset.Spot, currency.NewPairWithDelimiter("NEWCOIN", "FDUSD", currency.DashDelimiter), nil},
		{"NEWCOINUSD", asset.Spot, currency.NewPairWithDelimiter("NEWCOIN", "USD", currency.DashDelimiter), nil},
		{"NEWCOINU", asset.Spot, currency.NewPairWithDelimiter("NEWCOIN", "U", currency.DashDelimiter), nil},
		{"NEWMARGINCOINUSDT", asset.Margin, currency.NewPairWithDelimiter("NEWMARGINCOIN", "USDT", currency.DashDelimiter), nil},
		{"BTCUSDT_261225", asset.USDTMarginedFutures, currency.NewPairWithDelimiter("BTCUSDT", "261225", currency.UnderscoreDelimiter).Upper(), nil},
		{"BTCUSD261225", asset.CoinMarginedFutures, currency.EMPTYPAIR, currency.ErrPairNotFound},
		{"BTC261031C", asset.Options, currency.EMPTYPAIR, currency.ErrPairNotFound},
		{"", asset.Options, currency.EMPTYPAIR, currency.ErrSymbolStringEmpty},
	} {
		t.Run(subtestName(tc.symbol), func(t *testing.T) {
			pair, err := ex.userDataPair(tc.symbol, tc.a)
			require.ErrorIsf(t, err, tc.wantErr, "userDataPair must return the expected error for %s %q", tc.a, tc.symbol)
			assert.Equalf(t, tc.exp, pair, "userDataPair should return the pair of %s %q", tc.a, tc.symbol)
		})
	}
	t.Run("before any pairs are loaded", func(t *testing.T) {
		unloaded := new(Exchange)
		unloaded.SetDefaults()
		pair, err := unloaded.userDataPair("BTC-261031-90000-C", asset.Options)
		require.NoError(t, err, "userDataPair must not error")
		assert.Equal(t, testOptionsUnlistedPair, pair, "userDataPair should split the symbol at its delimiter")
	})
	t.Run("an asset GCT does not have", func(t *testing.T) {
		unknown := new(Exchange)
		unknown.CurrencyPairs.UseGlobalFormat, unknown.CurrencyPairs.ConfigFormat = true, &currency.PairFormat{Uppercase: true}
		_, err := unknown.userDataPair("BTCUSDT", asset.Empty)
		assert.ErrorIs(t, err, asset.ErrNotSupported, "userDataPair should return the error of the asset's pairs")
	})
	ex.CurrencyPairs.Delete(asset.Options)
	_, err := ex.userDataPair("BTC-261031-90000-C", asset.Options)
	assert.ErrorIs(t, err, currency.ErrAssetNotFound, "userDataPair should return the error of a missing pair format")
}

func TestUserDataOfNewListings(t *testing.T) {
	t.Parallel()
	// Contracts are listed between updates of the available pairs, and what happens to the account on them must not wait
	// for the next one
	for name, event := range map[string]string{
		"order":      `{"e":"ORDER_TRADE_UPDATE","E":1791300000001,"T":1791300000000,"o":{"s":"NEWCOINUSDT","S":"BUY","o":"LIMIT","f":"GTC","q":"5","p":"1.5","x":"NEW","X":"NEW","i":31,"T":1791300000000}}`,
		"algo order": `{"e":"ALGO_UPDATE","E":1791300000001,"T":1791300000000,"o":{"s":"NEWCOINUSDT","S":"SELL","o":"STOP_MARKET","f":"GTC","at":"CONDITIONAL","q":"5","X":"NEW","aid":31,"tp":"1.5"}}`,
		"position":   `{"e":"ACCOUNT_UPDATE","E":1791300000001,"T":1791300000000,"a":{"m":"ORDER","B":[],"P":[{"s":"NEWCOINUSDT","pa":"5","ep":"1.5","ps":"BOTH"}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := newDerivativesTestExchange(t)
			data := fmt.Appendf(nil, `{"stream":%q,"data":%s}`, testListenKey, event)
			require.NoError(t, ex.wsHandleUSDTMarginedFuturesUserData(t.Context(), nil, data), "wsHandleUSDTMarginedFuturesUserData must not error")
			payloads := relayedPayloads(ex)
			require.NotEmpty(t, payloads, "the event must be relayed")
			var pair currency.Pair
			switch relayed := payloads[len(payloads)-1].(type) {
			case *order.Detail:
				pair = relayed.Pair
			case []futures.Position:
				require.Len(t, relayed, 1, "the position must be relayed")
				pair = relayed[0].Pair
			}
			assert.Equal(t, currency.NewPairWithDelimiter("NEWCOIN", "USDT", currency.UnderscoreDelimiter), pair, "the event should be relayed with the contract's pair")
		})
	}
}

func TestUserDataUnknownSymbols(t *testing.T) {
	t.Parallel()
	ex := newDerivativesTestExchange(t)
	updated := time.UnixMilli(1791300000000)
	// The cases share ex, whose relayed payloads each drains, so they run in order
	for _, tc := range []struct {
		name   string
		handle func(context.Context, websocket.Connection, []byte) error
		data   string
		exp    []any
	}{
		{
			name:   "USDⓈ-M order of a symbol without a pair",
			handle: ex.wsHandleUSDTMarginedFuturesUserData,
			data:   `{"e":"ORDER_TRADE_UPDATE","E":1791300000001,"T":1791300000000,"o":{"s":"NEWCOINXYZ","c":"new-coin","S":"BUY","o":"LIMIT","f":"GTC","q":"5","p":"1.5","ap":"0","sp":"0","x":"NEW","X":"NEW","i":31,"l":"0","z":"0","L":"0","N":"USDT","n":"0","T":1791300000000,"t":0,"b":"7.5","a":"0","m":false,"R":false,"wt":"CONTRACT_PRICE","ot":"LIMIT","ps":"BOTH","cp":false,"rp":"0","pP":false,"V":"NONE","pm":"NONE"}}`,
		},
		{
			name:   "USDⓈ-M account update with a position of a symbol without a pair",
			handle: ex.wsHandleUSDTMarginedFuturesUserData,
			data:   `{"e":"ACCOUNT_UPDATE","E":1791300000001,"T":1791300000000,"a":{"m":"ORDER","B":[{"a":"USDT","wb":"1000","cw":"1000","bc":"0"}],"P":[{"s":"NEWCOINXYZ","pa":"5","ep":"1.5","bep":"1.5","cr":"0","up":"0","mt":"cross","iw":"0","ps":"BOTH"},{"s":"BTCUSDT","pa":"0.1","ep":"86000","bep":"86034.4","cr":"0","up":"1.5","mt":"cross","iw":"0","ps":"BOTH"}]}}`,
			exp: []any{
				accounts.SubAccounts{{AssetType: asset.USDTMarginedFutures, Balances: accounts.CurrencyBalances{
					currency.USDT: {Currency: currency.USDT, Total: 1000, Free: 1000},
				}}},
				[]futures.Position{{
					Exchange: ex.Name, Asset: asset.USDTMarginedFutures, Pair: testUSDTMarginedFuturesPair, PositionMargin: decimal.MustFromFloat(0),
					RealisedPNL: decimal.MustFromFloat(0), UnrealisedPNL: decimal.MustFromFloat(1.5), Status: order.Open,
					OpeningPrice: decimal.MustFromFloat(86000), OpeningDirection: order.Long, LatestSize: decimal.MustFromFloat(0.1).Abs(),
					LatestDirection: order.Long, LastUpdated: updated,
				}},
			},
		},
		{
			name:   "USDⓈ-M account update whose only position has no pair",
			handle: ex.wsHandleUSDTMarginedFuturesUserData,
			data:   `{"e":"ACCOUNT_UPDATE","E":1791300000003,"T":1791300000002,"a":{"m":"ORDER","B":[{"a":"USDT","wb":"990","cw":"990","bc":"0"}],"P":[{"s":"NEWCOINXYZ","pa":"0","ep":"0","bep":"0","cr":"-10","up":"0","mt":"cross","iw":"0","ps":"BOTH"}]}}`,
			exp: []any{accounts.SubAccounts{{AssetType: asset.USDTMarginedFutures, Balances: accounts.CurrencyBalances{
				currency.USDT: {Currency: currency.USDT, Total: 990, Free: 990},
			}}}},
		},
		{
			name:   "COIN-M order of a contract listed since the pairs were stored",
			handle: ex.wsHandleCoinMarginedFuturesUserData,
			data:   `{"e":"ORDER_TRADE_UPDATE","E":1791300000001,"T":1791300000000,"i":"SfsR","o":{"s":"BTCUSD_261225","c":"quarterly","S":"SELL","o":"LIMIT","f":"GTC","q":"10","p":"88000","ap":"0","sp":"0","x":"NEW","X":"NEW","i":32,"l":"0","z":"0","L":"0","ma":"BTC","N":"BTC","n":"0","T":1791300000000,"t":0,"b":"0","a":"0.01136364","m":false,"R":false,"wt":"CONTRACT_PRICE","ot":"LIMIT","ps":"BOTH","cp":false,"rp":"0","pP":false,"V":"NONE","pm":"NONE"}}`,
			exp: []any{&order.Detail{
				TimeInForce: order.GoodTillCancel, Price: 88000, Amount: 10, RemainingAmount: 10, FeeAsset: currency.BTC, Exchange: ex.Name,
				OrderID: "32", ClientOrderID: "quarterly", Type: order.Limit, Side: order.Sell, Status: order.New, AssetType: asset.CoinMarginedFutures,
				Date: updated, LastUpdated: updated, Pair: testCoinMarginedFuturesUnlistedPair,
			}},
		},
		{
			name:   "COIN-M account update with positions of unlisted symbols",
			handle: ex.wsHandleCoinMarginedFuturesUserData,
			data:   `{"e":"ACCOUNT_UPDATE","E":1791300000001,"T":1791300000000,"i":"SfsR","a":{"m":"ORDER","B":[{"a":"BTC","wb":"1.5","cw":"1.5","bc":"0"}],"P":[{"s":"BTCUSD_261225","pa":"-10","ep":"88000","bep":"88010","cr":"0","up":"0","mt":"cross","iw":"0","ps":"BOTH"},{"s":"BTCUSD261225","pa":"1","ep":"88000","bep":"88000","cr":"0","up":"0","mt":"cross","iw":"0","ps":"BOTH"}]}}`,
			exp: []any{
				accounts.SubAccounts{{AssetType: asset.CoinMarginedFutures, Balances: accounts.CurrencyBalances{
					currency.BTC: {Currency: currency.BTC, Total: 1.5, Free: 1.5},
				}}},
				[]futures.Position{{
					Exchange: ex.Name, Asset: asset.CoinMarginedFutures, Pair: testCoinMarginedFuturesUnlistedPair, PositionMargin: decimal.MustFromFloat(0),
					RealisedPNL: decimal.MustFromFloat(0), UnrealisedPNL: decimal.MustFromFloat(0), Status: order.Open,
					OpeningPrice: decimal.MustFromFloat(88000), OpeningDirection: order.Short, LatestSize: decimal.MustFromFloat(-10).Abs(),
					LatestDirection: order.Short, LastUpdated: updated,
				}},
			},
		},
		{
			name:   "options order of an option listed since the pairs were stored",
			handle: ex.wsHandleOptionsUserData,
			data:   `{"e":"ORDER_TRADE_UPDATE","E":1791300000001,"T":1791300000000,"o":{"s":"BTC-261031-90000-C","c":"new-option","S":"BUY","o":"LIMIT","f":"GTC","q":"1","p":"500","ap":"0","x":"NEW","X":"NEW","i":33,"l":"0","z":"0","L":"0","N":"USDT","n":"0","T":1791300000000,"t":0,"b":"1","a":"0","m":false,"R":false,"ot":"LIMIT","rp":"0","V":"NONE"}}`,
			exp: []any{&order.Detail{
				TimeInForce: order.GoodTillCancel, Price: 500, Amount: 1, RemainingAmount: 1, CostAsset: currency.USDT, FeeAsset: currency.USDT, Exchange: ex.Name,
				OrderID: "33", ClientOrderID: "new-option", Type: order.Limit, Side: order.Buy, Status: order.New, AssetType: asset.Options,
				Date: updated, LastUpdated: updated, Pair: testOptionsUnlistedPair,
			}},
		},
		{
			name:   "options balance and position update with positions of unlisted symbols",
			handle: ex.wsHandleOptionsUserData,
			data:   `{"e":"BALANCE_POSITION_UPDATE","E":1791300000001,"T":1791300000000,"m":"ORDER","B":[{"a":"USDT","b":"9500","bc":"0"}],"P":[{"s":"BTC261031C","c":"2","p":"1000","a":"500"},{"s":"BTC-261031-90000-C","c":"1","p":"500","a":"500"}]}`,
			exp: []any{
				accounts.SubAccounts{{AssetType: asset.Options, Balances: accounts.CurrencyBalances{
					currency.USDT: {Currency: currency.USDT, Total: 9500, Free: 9500},
				}}},
				[]futures.Position{{
					Exchange: ex.Name, Asset: asset.Options, Pair: testOptionsUnlistedPair, NotionalSize: decimal.MustFromFloat(500).Abs(), Status: order.Open,
					OpeningPrice: decimal.MustFromFloat(500), OpeningDirection: order.Long, LatestSize: decimal.MustFromFloat(1).Abs(),
					LatestDirection: order.Long, LastUpdated: updated,
				}},
			},
		},
		{
			name:   "options balance and position update whose only position has no pair",
			handle: ex.wsHandleOptionsUserData,
			data:   `{"e":"BALANCE_POSITION_UPDATE","E":1791300000003,"T":1791300000002,"m":"ORDER","B":[{"a":"USDT","b":"9400","bc":"0"}],"P":[{"s":"BTC261031C","c":"0","p":"0","a":"0"}]}`,
			exp: []any{accounts.SubAccounts{{AssetType: asset.Options, Balances: accounts.CurrencyBalances{
				currency.USDT: {Currency: currency.USDT, Total: 9400, Free: 9400},
			}}}},
		},
		{
			name:   "options order of a symbol without a pair",
			handle: ex.wsHandleOptionsUserData,
			data:   `{"e":"ORDER_TRADE_UPDATE","E":1791300000001,"T":1791300000000,"o":{"s":"BTC261031C","c":"odd-option","S":"BUY","o":"LIMIT","f":"GTC","q":"1","p":"500","ap":"0","x":"NEW","X":"NEW","i":34,"l":"0","z":"0","L":"0","N":"USDT","n":"0","T":1791300000000,"t":0,"b":"1","a":"0","m":false,"R":false,"ot":"LIMIT","rp":"0","V":"NONE"}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoErrorf(t, tc.handle(t.Context(), nil, []byte(`{"stream":"`+testListenKey+`","data":`+tc.data+`}`)), "handling the %s must not error", tc.name)
			payloads := relayedPayloads(ex)
			normaliseBalanceTimes(t, payloads)
			assert.Equalf(t, tc.exp, payloads, "the %s should be relayed without the entries that have no pair", tc.name)
		})
	}
	t.Run("an order of a symbol without a pair refreshes the margin it holds", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			balances *balanceEvent
			process  func(*Exchange, context.Context, []byte) error
			event    string
		}{
			{
				balances: &balanceEvents[0],
				process: func(ex *Exchange, ctx context.Context, data []byte) error {
					return ex.processFuturesOrderTradeUpdate(ctx, data, asset.USDTMarginedFutures)
				},
				event: `{"e":"ORDER_TRADE_UPDATE","E":1791300000001,"T":1791300000000,"o":{"s":"NEWCOINXYZ","S":"BUY","o":"LIMIT","f":"GTC","q":"2","p":"10","ap":"0","x":"NEW","X":"NEW","i":31,"l":"0","z":"0","L":"0","T":1791300000000}}`,
			},
			{
				balances: &balanceEvents[2],
				process:  (*Exchange).processOptionsOrderTradeUpdate,
				event:    `{"e":"ORDER_TRADE_UPDATE","E":1791300000001,"T":1791300000000,"o":{"s":"BTC261031C","c":"odd-option","S":"BUY","o":"LIMIT","f":"GTC","q":"1","p":"500","ap":"0","x":"NEW","X":"NEW","i":34,"l":"0","z":"0","L":"0","N":"USDT","n":"0","T":1791300000000}}`,
			},
		} {
			t.Run(tc.balances.a.String(), func(t *testing.T) {
				t.Parallel()
				ex, requests := newBalanceRefreshExchange(t, tc.balances, nil)
				running := connectBalanceRefreshes(t, ex)
				require.NoError(t, tc.process(ex, t.Context(), []byte(tc.event)), "processing the order update must not error")
				require.Eventually(t, func() bool { return !running(tc.balances.a) }, 30*time.Second, time.Millisecond, "the refreshes must finish")
				assert.Equal(t, int32(2), requests.Load(), "a new order should refresh the margin held and confirm it")
			})
		}
	})
}

// balanceRefreshReplies are REST balance snapshots, by path, of each derivatives product's USDT or BTC margin asset
var balanceRefreshReplies = map[string]string{
	"/fapi/v3/balance":       `[{"accountAlias":"SgsR","asset":"USDT","balance":"999.96","crossWalletBalance":"999.96","crossUnPnl":"0","availableBalance":"159.96","maxWithdrawAmount":"159.96","marginAvailable":true,"updateTime":1791300000000},{"accountAlias":"SgsR","asset":"BNB","balance":"0.5","crossWalletBalance":"0.5","crossUnPnl":"0","availableBalance":"0.5","maxWithdrawAmount":"0.5","marginAvailable":true,"updateTime":1791200000000}]`,
	"/dapi/v1/account":       `{"assets":[{"asset":"BTC","walletBalance":"1.5","marginBalance":"1.5","availableBalance":"0.4","updateTime":1791300000000},{"asset":"ETH","walletBalance":"2","marginBalance":"2","availableBalance":"2","updateTime":1791200000000}],"positions":[],"canTrade":true,"updateTime":1791300000000}`,
	"/eapi/v1/marginAccount": `{"asset":[{"asset":"USDT","marginBalance":"10099.448","equity":"10094.44662","available":"8725.92524","initialMargin":"1084.52138","maintMargin":"151.00138","unrealizedPNL":"-5.00138"},{"asset":"BTC","marginBalance":"0.1","equity":"0.1","available":"0.1","initialMargin":"0","maintMargin":"0","unrealizedPNL":"0"}],"time":1791300000000}`,
}

// balanceEvent is a user data stream balance event of a derivatives product, with how its handler processes it
type balanceEvent struct {
	a           asset.Item
	code        currency.Code
	path        string
	processedBy func(*Exchange) func(context.Context, []byte) error
	// walletEvent returns the event reporting a wallet balance for code
	walletEvent func(walletBalance float64) []byte
	// eventTotal is a wallet balance the REST snapshot predates
	eventTotal float64
	restTotal  float64
	restFree   float64
	// restOnly is a currency the REST reply has and no event reports, with its wallet balance
	restOnly      currency.Code
	restOnlyTotal float64
	// flatReply is a REST snapshot of the same wallet balance with no margin held, last updated before the events
	flatReply string
	// restOnlyReply is a REST snapshot of restOnly alone, last updated at the time its %d verb takes
	restOnlyReply string
}

// restOnlyEvent returns walletEvent for restOnly, for the tests in which an event reports that currency too
func (e *balanceEvent) restOnlyEvent(walletBalance float64) []byte {
	return []byte(strings.ReplaceAll(string(e.walletEvent(walletBalance)), strconv.Quote(e.code.String()), strconv.Quote(e.restOnly.String())))
}

// walletEventAt returns walletEvent for an update at updateTime, in Unix milliseconds, sent a millisecond later
func (e *balanceEvent) walletEventAt(walletBalance float64, updateTime int64) []byte {
	times := strings.NewReplacer("1791300000000", strconv.FormatInt(updateTime, 10), "1791300000001", strconv.FormatInt(updateTime+1, 10))
	return []byte(times.Replace(string(e.walletEvent(walletBalance))))
}

// walletBalanceEvent returns a function filling a balance event's wallet balance, its %[1]q verbs, in Binance's form
func walletBalanceEvent(format string) func(float64) []byte {
	return func(walletBalance float64) []byte {
		return fmt.Appendf(nil, format, strconv.FormatFloat(walletBalance, 'f', -1, 64))
	}
}

var balanceEvents = []balanceEvent{
	{
		a: asset.USDTMarginedFutures, code: currency.USDT, path: "/fapi/v3/balance",
		walletEvent: walletBalanceEvent(`{"e":"ACCOUNT_UPDATE","E":1791300000001,"T":1791300000000,"a":{"m":"ORDER","B":[{"a":"USDT","wb":%[1]q,"cw":%[1]q,"bc":"0"}],"P":[]}}`),
		processedBy: func(ex *Exchange) func(context.Context, []byte) error {
			return func(ctx context.Context, data []byte) error {
				return ex.processFuturesAccountUpdate(ctx, data, asset.USDTMarginedFutures)
			}
		},
		eventTotal: 1012, restTotal: 999.96, restFree: 159.96, restOnly: currency.BNB, restOnlyTotal: 0.5,
		flatReply:     `[{"accountAlias":"SgsR","asset":"USDT","balance":"999.96","crossWalletBalance":"999.96","crossUnPnl":"0","availableBalance":"999.96","maxWithdrawAmount":"999.96","marginAvailable":true,"updateTime":1791200000000}]`,
		restOnlyReply: `[{"accountAlias":"SgsR","asset":"BNB","balance":"0.5","crossWalletBalance":"0.5","crossUnPnl":"0","availableBalance":"0.5","maxWithdrawAmount":"0.5","marginAvailable":true,"updateTime":%d}]`,
	},
	{
		a: asset.CoinMarginedFutures, code: currency.BTC, path: "/dapi/v1/account",
		walletEvent: walletBalanceEvent(`{"e":"ACCOUNT_UPDATE","E":1791300000001,"T":1791300000000,"i":"SfsR","a":{"m":"ORDER","B":[{"a":"BTC","wb":%[1]q,"cw":%[1]q,"bc":"0"}],"P":[]}}`),
		processedBy: func(ex *Exchange) func(context.Context, []byte) error {
			return func(ctx context.Context, data []byte) error {
				return ex.processFuturesAccountUpdate(ctx, data, asset.CoinMarginedFutures)
			}
		},
		eventTotal: 1.6, restTotal: 1.5, restFree: 0.4, restOnly: currency.ETH, restOnlyTotal: 2,
		flatReply:     `{"assets":[{"asset":"BTC","walletBalance":"1.5","marginBalance":"1.5","availableBalance":"1.5","updateTime":1791200000000}],"positions":[],"canTrade":true,"updateTime":1791200000000}`,
		restOnlyReply: `{"assets":[{"asset":"ETH","walletBalance":"2","marginBalance":"2","availableBalance":"2","updateTime":%d}],"positions":[],"canTrade":true}`,
	},
	{
		a: asset.Options, code: currency.USDT, path: "/eapi/v1/marginAccount",
		walletEvent: walletBalanceEvent(`{"e":"BALANCE_POSITION_UPDATE","E":1791300000001,"T":1791300000000,"m":"ORDER","B":[{"a":"USDT","b":%[1]q,"bc":"0"}],"P":[]}`),
		processedBy: func(ex *Exchange) func(context.Context, []byte) error {
			return ex.processOptionsBalancePositionUpdate
		},
		eventTotal: 9500, restTotal: 10099.448, restFree: 8725.92524, restOnly: currency.BTC, restOnlyTotal: 0.1,
		flatReply:     `{"asset":[{"asset":"USDT","marginBalance":"10099.448","equity":"10099.448","available":"10099.448","initialMargin":"0","maintMargin":"0","unrealizedPNL":"0"}],"time":1791200000000}`,
		restOnlyReply: `{"asset":[{"asset":"BTC","marginBalance":"0.1","equity":"0.1","available":"0.1","initialMargin":"0","maintMargin":"0","unrealizedPNL":"0"}],"time":%d}`,
	},
}

// serveBalanceRefreshReplies answers the REST balance requests with balanceRefreshReplies
func serveBalanceRefreshReplies(t *testing.T) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		reply, ok := balanceRefreshReplies[r.URL.Path]
		if !assert.Truef(t, ok, "%s should not be requested", r.URL.Path) {
			return
		}
		_, err := w.Write([]byte(reply))
		assert.NoError(t, err, "Write should not error")
	}
}

// assertStoredForSigner asserts that a balance of total is stored for the test credentials, which signed the request,
// and nothing for the credentials set while it was answered, which record no snapshot times either
func assertStoredForSigner(t *testing.T, ex *Exchange, a asset.Item, code currency.Code, total float64) {
	t.Helper()
	signer, err := ex.Accounts.GetBalance("", &accounts.Credentials{Key: "test-key", Secret: "test-secret"}, a, code)
	if assert.NoError(t, err, "GetBalance should not error for the account that signed the request") {
		assert.Equal(t, total, signer.Total, "the balance should be stored for the account that signed the request")
	}
	other := &accounts.Credentials{Key: "other-key", Secret: "other-secret"}
	_, err = ex.Accounts.GetBalance("", other, a, code)
	assert.ErrorIs(t, err, accounts.ErrNoBalances, "nothing should be stored for the credentials set while the request was answered")
	ex.balanceRefresh.mu.Lock()
	defer ex.balanceRefresh.mu.Unlock()
	state := ex.balanceRefresh.stateOf(other, a)
	assert.Zero(t, state.snapshotTime, "no snapshot time should be recorded for another account's reply")
	assert.Empty(t, state.currencySnapshotTimes, "no currency snapshot times should be recorded for another account's reply")
}

// storedBalance returns the exchange's stored balance of a currency
func storedBalance(t *testing.T, ex *Exchange, a asset.Item, code currency.Code) accounts.Balance {
	t.Helper()
	creds, err := ex.GetCredentials(t.Context())
	require.NoError(t, err, "GetCredentials must not error")
	balance, err := ex.Accounts.GetBalance("", creds, a, code)
	require.NoError(t, err, "GetBalance must not error")
	return balance
}

// storeAheadOfClock stores a balance of a balance event's currency dated ahead of the clock, all of it available, so that
// the next store of the currency's balance ends in an error
func storeAheadOfClock(t *testing.T, ex *Exchange, tc *balanceEvent, total float64) {
	t.Helper()
	stored := accounts.NewSubAccount(tc.a, "")
	stored.Balances.Set(tc.code, accounts.Balance{Total: total, Free: total, UpdatedAt: time.Now().Add(time.Hour)})
	require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{stored}, true), "Save must not error")
}

func TestStreamBalanceKeepsRESTAvailableBalance(t *testing.T) {
	t.Parallel()
	// A REST snapshot, then a stream event carrying the same balance, leaves the available balance as REST reported it,
	// and a later change of wallet balance keeps the margin REST reported held
	for _, tc := range balanceEvents {
		t.Run(tc.a.String(), func(t *testing.T) {
			t.Parallel()
			ex := newTradingTestExchange(t, serveBalanceRefreshReplies(t))
			_, err := ex.UpdateAccountBalances(t.Context(), tc.a)
			require.NoError(t, err, "UpdateAccountBalances must not error")
			process := tc.processedBy(ex)
			require.NoError(t, process(t.Context(), tc.walletEvent(tc.restTotal)), "processing the balance event must not error")
			stored := storedBalance(t, ex, tc.a, tc.code)
			assert.Equal(t, tc.restTotal, stored.Total, "the stream event should store its balance")
			assert.InDelta(t, tc.restFree, stored.Free, 1e-9, "an unchanged stream balance should leave the free balance REST reported")
			require.NoError(t, process(t.Context(), tc.walletEvent(tc.restTotal+1)), "processing the balance event must not error")
			stored = storedBalance(t, ex, tc.a, tc.code)
			assert.InDelta(t, tc.restTotal+1, stored.Total, 1e-9, "the stream event should store its balance")
			assert.InDelta(t, tc.restFree+1, stored.Free, 1e-9, "a changed stream balance should keep the margin REST reported held")
		})
	}
}

func TestStreamBalanceEventFree(t *testing.T) {
	t.Parallel()
	// The events carry no available balance. An unchanged wallet balance keeps the one stored, which unrealised profit
	// can lift above the wallet balance, and a changed one keeps the margin stored as held
	for _, tc := range balanceEvents {
		for _, c := range []struct {
			name   string
			stored accounts.Balance
			events []float64
			free   []float64 // the free balance after each event
		}{
			{name: "profit above the wallet balance", stored: accounts.Balance{Total: 100, Free: 120}, events: []float64{100}, free: []float64{120}},
			{name: "margin held above the wallet balance", stored: accounts.Balance{Total: 100, Hold: 90, Free: 10}, events: []float64{50, 100}, free: []float64{0, 10}},
		} {
			t.Run(tc.a.String()+" "+c.name, func(t *testing.T) {
				t.Parallel()
				ex := newTradingTestExchange(t, func(_ http.ResponseWriter, r *http.Request) {
					assert.Failf(t, "no request should be sent", "%s was requested", r.URL.Path)
				})
				stored := accounts.NewSubAccount(tc.a, "")
				stored.Balances.Set(tc.code, c.stored)
				require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{stored}, true), "Save must not error")
				for i, walletBalance := range c.events {
					require.NoErrorf(t, tc.processedBy(ex)(t.Context(), tc.walletEvent(walletBalance)), "processing the balance event of %v must not error", walletBalance)
					got := storedBalance(t, ex, tc.a, tc.code)
					assert.Equalf(t, walletBalance, got.Total, "the stream event of %v should store its balance", walletBalance)
					assert.Equalf(t, c.free[i], got.Free, "the stream event of %v should leave the expected free balance", walletBalance)
				}
			})
		}
	}
}

func TestRefreshAvailableBalances(t *testing.T) {
	t.Parallel()
	t.Run("REST snapshot ordering", func(t *testing.T) {
		t.Parallel()
		testRESTBalanceSnapshotOrdering(t, true)
	})
	// A REST snapshot that predates a stream event disagrees with the wallet balance the event reported, so the refresh
	// stores none of it: the event's balance stands, and the margin held stays as the last snapshot that agreed
	for _, tc := range balanceEvents {
		t.Run(tc.a.String(), func(t *testing.T) {
			t.Parallel()
			ex := newTradingTestExchange(t, serveBalanceRefreshReplies(t))
			_, err := ex.UpdateAccountBalances(t.Context(), tc.a)
			require.NoError(t, err, "UpdateAccountBalances must not error")
			require.NoError(t, tc.processedBy(ex)(t.Context(), tc.walletEvent(tc.eventTotal)), "processing the balance event must not error")
			kept := storedBalance(t, ex, tc.a, tc.code)
			lagging, err := ex.refreshAvailableBalances(t.Context(), tc.a)
			require.NoError(t, err, "refreshAvailableBalances must not error")
			assert.True(t, lagging, "the refresh should report a snapshot disagreeing with the stream so that REST is asked again")
			stored := storedBalance(t, ex, tc.a, tc.code)
			assert.Equal(t, kept.UpdatedAt, stored.UpdatedAt, "the refresh should not stamp a balance it keeps as current")
			assert.Equal(t, tc.eventTotal, stored.Total, "the refresh should keep the wallet balance the stream reported")
			assert.InDelta(t, max(tc.eventTotal-(tc.restTotal-tc.restFree), 0), stored.Free, 1e-9, "the refresh should keep the free balance the event left")
			assert.InDelta(t, tc.restTotal-tc.restFree, stored.Hold, 1e-9, "the refresh should keep the margin held the last snapshot reported")
		})
	}
	t.Run("stored during its request", func(t *testing.T) {
		t.Parallel()
		// The refresh's reply shows 80 of 100 available. A poll's reply stored meanwhile may be the later one when it shows
		// other balances at the same update time, and an event stored meanwhile starts a refresh of its own
		const updateTime int64 = 1791300000000
		for i := range balanceEvents {
			tc := &balanceEvents[i]
			for _, c := range []struct {
				name string
				// polled is the balance available in the poll's reply, none when there is no poll, and event has the event stored,
				// after the poll's reply. Both are dated later than the refresh's reply by later milliseconds
				polled  float64
				later   int64
				event   bool
				lagging bool
				exp     float64
			}{
				{name: "a poll's other balances", polled: 60, lagging: true, exp: 60},
				{name: "a poll's same balances", polled: 80, exp: 80},
				{name: "a poll's earlier balances", polled: 60, later: -1, exp: 80},
				{name: "an event's balance", event: true, exp: 100},
				{name: "an earlier event's balance", event: true, later: -1, exp: 100},
				{name: "a later event's balance", event: true, later: 1, lagging: true, exp: 100},
				{name: "a poll's other balances, then an event's", polled: 60, event: true, exp: 60},
			} {
				t.Run(tc.a.String()+" "+c.name, func(t *testing.T) {
					t.Parallel()
					var requests atomic.Int32
					var ex *Exchange
					ex = newTradingTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
						if requests.Add(1) > 1 {
							_, err := w.Write([]byte(balanceReply(tc, 100, c.polled, updateTime)))
							assert.NoError(t, err, "Write should not error for the poll")
							return
						}
						if c.polled != 0 {
							_, err := ex.UpdateAccountBalances(t.Context(), tc.a)
							assert.NoError(t, err, "UpdateAccountBalances should not error")
						}
						if c.event {
							assert.NoError(t, tc.processedBy(ex)(t.Context(), tc.walletEvent(100)), "processing the balance event should not error")
						}
						_, err := w.Write([]byte(balanceReply(tc, 100, 80, updateTime-c.later)))
						assert.NoError(t, err, "Write should not error")
					})
					lagging, err := ex.refreshAvailableBalances(t.Context(), tc.a)
					require.NoError(t, err, "refreshAvailableBalances must not error")
					assert.Equal(t, c.lagging, lagging, "REST should be asked again only when its reply may be the older one")
					stored := storedBalance(t, ex, tc.a, tc.code)
					assert.Equal(t, c.exp, stored.Free, "the available balance known to be the later should be stored")
					assert.Equal(t, 100-c.exp, stored.Hold, "the held balance known to be the later should be stored")
					relayed := relayedBalances(t, ex, tc.a)
					if c.lagging && !c.event {
						assert.Empty(t, relayed, "a balance that may be the older one should not be relayed")
						state := ex.balanceRefresh.stateOf(ex.GetDefaultCredentials(), tc.a)
						assert.Equal(t, uint64(1), max(state.snapshotNumber, state.currencySnapshotNumbers[tc.code.Item]), "the poll's snapshot should stay the latest to store the balance")
						return
					}
					require.Len(t, relayed, 1, "the balance stored must be relayed once")
					assert.Equal(t, accounts.CurrencyBalances{tc.code: stored}, relayed[0], "the balance stored should be relayed")
				})
			}
			t.Run(tc.a.String()+" another currency's event", func(t *testing.T) {
				t.Parallel()
				var ex *Exchange
				ex = newTradingTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
					assert.NoError(t, tc.processedBy(ex)(t.Context(), tc.restOnlyEvent(30)), "processing the other currency's event should not error")
					_, err := w.Write([]byte(balanceReply(tc, 100, 80, updateTime)))
					assert.NoError(t, err, "Write should not error")
				})
				require.NoError(t, tc.processedBy(ex)(t.Context(), tc.walletEvent(100)), "processing the balance event must not error")
				lagging, err := ex.refreshAvailableBalances(t.Context(), tc.a)
				require.NoError(t, err, "refreshAvailableBalances must not error")
				assert.False(t, lagging, "REST should not be asked again for a currency that no event has reported since the request")
				assert.Equal(t, 80.0, storedBalance(t, ex, tc.a, tc.code).Free, "the refresh should store that currency's available balance")
				assert.Equal(t, 30.0, storedBalance(t, ex, tc.a, tc.restOnly).Total, "the event's balance should stand")
			})
			t.Run(tc.a.String()+" a poll's other balance of one currency", func(t *testing.T) {
				t.Parallel()
				var requests atomic.Int32
				var ex *Exchange
				ex = newTradingTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
					reply := balanceRefreshReplies[tc.path]
					if requests.Add(1) == 1 {
						_, err := ex.UpdateAccountBalances(t.Context(), tc.a)
						assert.NoError(t, err, "UpdateAccountBalances should not error")
					} else {
						reply = strings.ReplaceAll(reply, quotedNumber(tc.restOnlyTotal), `"0.25"`)
					}
					_, err := w.Write([]byte(reply))
					assert.NoError(t, err, "Write should not error")
				})
				lagging, err := ex.refreshAvailableBalances(t.Context(), tc.a)
				require.NoError(t, err, "refreshAvailableBalances must not error")
				assert.True(t, lagging, "REST should be asked again for the currency whose later balance is unknown")
				assert.Equal(t, 0.25, storedBalance(t, ex, tc.a, tc.restOnly).Total, "that currency should keep the balance stored")
				refreshed := accounts.NewSubAccount(tc.a, "")
				refreshed.Balances.Set(tc.code, storedBalance(t, ex, tc.a, tc.code))
				assert.Equal(t, []any{accounts.SubAccounts{refreshed}}, relayedPayloads(ex), "the refresh should relay the other currency alone")
			})
		}
	})
	t.Run("stores and relays the whole available balance beside the wallet balance", func(t *testing.T) {
		t.Parallel()
		for _, tc := range balanceEvents {
			for _, c := range []struct {
				name string
				exp  accounts.Balance
				// lower has the reply list the currency in lower case
				lower bool
			}{
				{name: "unrealised profit lifts above it", exp: accounts.Balance{Total: 100, Free: 120}},
				{name: "orders and positions hold all of", exp: accounts.Balance{Total: 100, Hold: 100}},
				{name: "another currency's margin backs", exp: accounts.Balance{Free: 10}},
				{name: "REST lists under a lower-case code", exp: accounts.Balance{Total: 100, Hold: 40, Free: 60}, lower: true},
			} {
				t.Run(tc.a.String()+" "+c.name, func(t *testing.T) {
					t.Parallel()
					listed := tc
					if c.lower {
						listed.code = tc.code.Lower()
					}
					ex := newTradingTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
						_, err := w.Write([]byte(balanceReply(&listed, c.exp.Total, c.exp.Free, 1791300000000)))
						assert.NoError(t, err, "Write should not error")
					})
					_, err := ex.refreshAvailableBalances(t.Context(), tc.a)
					require.NoError(t, err, "refreshAvailableBalances must not error")
					stored := storedBalance(t, ex, tc.a, tc.code)
					assert.True(t, sameBalance(&c.exp, &stored), "the refresh should store what the reply shows")
					assert.Equal(t, map[*currency.Item]uint64{tc.code.Item: 1}, ex.balanceRefresh.stateOf(ex.GetDefaultCredentials(), tc.a).currencySnapshotNumbers, "the reply should be recorded for the balance stored")
					if c.lower {
						stored.Currency = listed.code
					}
					assert.Equal(t, []accounts.CurrencyBalances{{listed.code: stored}}, relayedBalances(t, ex, tc.a), "the refresh should relay the balance it stores, under the code in the reply")
				})
			}
		}
	})
	t.Run("a store that ends in an error", func(t *testing.T) {
		t.Parallel()
		// The error doesn't tell whether the store holds the balance, as it can fail to publish one that it has stored
		for i := range balanceEvents {
			tc := &balanceEvents[i]
			for _, v := range []struct {
				name        string
				held, alone bool
			}{
				{name: "and holds another balance"},
				{name: "and holds the reply's balance", held: true},
				{name: "and holds another balance than the reply's only one", alone: true},
				{name: "and holds the reply's only balance", held: true, alone: true},
			} {
				t.Run(tc.a.String()+" "+v.name, func(t *testing.T) {
					t.Parallel()
					free, reply, recorded := tc.restFree, balanceRefreshReplies[tc.path], make(map[*currency.Item]uint64)
					if v.held {
						free = tc.restTotal
						reply = strings.Replace(reply, quotedNumber(tc.restFree), quotedNumber(free), 1)
						recorded[tc.code.Item] = 1
					}
					if v.alone {
						reply = balanceReply(tc, tc.restTotal, free, 1791300000000)
					} else {
						recorded[tc.restOnly.Item] = 1
					}
					ex := newTradingTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
						_, err := w.Write([]byte(reply))
						assert.NoError(t, err, "Write should not error")
					})
					storeAheadOfClock(t, ex, tc, tc.restTotal)
					_, err := ex.refreshAvailableBalances(t.Context(), tc.a)
					require.ErrorContains(t, err, "out of sequence", "refreshAvailableBalances must return the store's error")
					assert.Equal(t, recorded, ex.balanceRefresh.stateOf(ex.GetDefaultCredentials(), tc.a).currencySnapshotNumbers, "only the balances that the store holds as the reply shows them should be recorded")
					if v.alone {
						assert.Empty(t, relayedPayloads(ex), "nothing should be relayed when no balance is stored without an error")
						return
					}
					refreshed := accounts.NewSubAccount(tc.a, "")
					refreshed.Balances.Set(tc.restOnly, storedBalance(t, ex, tc.a, tc.restOnly))
					assert.Equal(t, []any{accounts.SubAccounts{refreshed}}, relayedPayloads(ex), "the balance stored without an error should be relayed alone")
				})
			}
		}
	})
	t.Run("records the update times of the balances it stores alone", func(t *testing.T) {
		t.Parallel()
		for i := range balanceEvents {
			tc := &balanceEvents[i]
			t.Run(tc.a.String(), func(t *testing.T) {
				t.Parallel()
				// The refresh's reply shows a wallet change whose event is on its way, so that currency isn't stored
				var requests atomic.Int32
				ex := newTradingTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
					reply := balanceRefreshReplies[tc.path]
					if requests.Add(1) > 1 {
						reply = strings.NewReplacer(quotedNumber(tc.restTotal), quotedNumber(tc.eventTotal), "00000000,", "00001000,", "00000000}", "00001000}").Replace(reply)
					}
					_, err := w.Write([]byte(reply))
					assert.NoError(t, err, "Write should not error")
				})
				_, err := ex.UpdateAccountBalances(t.Context(), tc.a)
				require.NoError(t, err, "UpdateAccountBalances must not error")
				creds := ex.GetDefaultCredentials()
				polled, polledAt := maps.Clone(ex.balanceRefresh.stateOf(creds, tc.a).currencySnapshotTimes), ex.balanceSnapshotTime(creds, tc.a)
				_, err = ex.refreshAvailableBalances(t.Context(), tc.a)
				require.NoError(t, err, "refreshAvailableBalances must not error")
				assert.Equal(t, tc.restTotal, storedBalance(t, ex, tc.a, tc.code).Total, "the refresh should leave a wallet balance to its event")
				assert.Equal(t, map[*currency.Item]time.Time{
					tc.code.Item:     polled[tc.code.Item],
					tc.restOnly.Item: polled[tc.restOnly.Item].Add(time.Second),
				}, ex.balanceRefresh.stateOf(creds, tc.a).currencySnapshotTimes, "the refresh should record the update time of the balance it stores alone")
				assert.Equal(t, polledAt, ex.balanceSnapshotTime(creds, tc.a), "the refresh should not date the whole account by the balances it stores")
			})
		}
	})
	t.Run("records a reply showing the balance that an event has stored", func(t *testing.T) {
		t.Parallel()
		// The refresh leaves the event's balance as it is, yet an older reply must not replace what its own reply shows. A
		// reply showing more available is one that the store doesn't hold
		for i := range balanceEvents {
			tc := &balanceEvents[i]
			for name, updateTime := range map[string]int64{"an earlier": 1791299999999, "a later": 1791300000001} {
				for _, c := range []struct {
					name string
					// free is the balance that the reply shows as available, where the event leaves 100
					free  float64
					omits bool
				}{
					{free: 100},
					{name: ", leaving out another stored currency", free: 100, omits: true},
					{name: ", with more available", free: 120},
				} {
					t.Run(fmt.Sprintf("%s %s update time than the event's%s", tc.a, name, c.name), func(t *testing.T) {
						t.Parallel()
						var ex *Exchange
						ex = newTradingTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
							assert.NoError(t, tc.processedBy(ex)(t.Context(), tc.walletEvent(100)), "processing the balance event should not error")
							_, err := w.Write([]byte(balanceReply(tc, 100, c.free, updateTime)))
							assert.NoError(t, err, "Write should not error")
						})
						if c.omits {
							require.NoError(t, tc.processedBy(ex)(t.Context(), tc.restOnlyEvent(tc.restOnlyTotal)), "processing the other currency's event must not error")
						}
						_, err := ex.refreshAvailableBalances(t.Context(), tc.a)
						require.NoError(t, err, "refreshAvailableBalances must not error")
						stored := storedBalance(t, ex, tc.a, tc.code)
						assert.True(t, sameBalance(&accounts.Balance{Total: 100, Free: 100}, &stored), "the event's balance should stand")
						latest, numbers, times := ex.balanceUpdatesRecorded(), map[*currency.Item]uint64{}, map[*currency.Item]time.Time{}
						if c.free == 100 {
							numbers[tc.code.Item], times[tc.code.Item] = latest, time.UnixMilli(updateTime)
						}
						state := ex.balanceRefresh.stateOf(ex.GetDefaultCredentials(), tc.a)
						assert.Equal(t, numbers, state.currencySnapshotNumbers, "the reply should be recorded for the event's balance only when it shows the same")
						assert.Equal(t, times, state.currencySnapshotTimes, "the reply should date the event's balance only when it shows the same")
						assert.Equal(t, numbers[tc.code.Item], state.snapshotNumber, "the reply should be recorded whole only when the store holds all of it")
					})
				}
			}
		}
	})
	t.Run("other account", func(t *testing.T) {
		t.Parallel()
		// Each account's refresh is judged against its own events and snapshots, so another account's stores what REST
		// reports for that account however recent the configured account's snapshot or event
		for i := range balanceEvents {
			tc := &balanceEvents[i]
			t.Run(tc.a.String(), func(t *testing.T) {
				t.Parallel()
				var changed atomic.Bool
				ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					reply := balanceReply(tc, 100, 80, 1791300001000)
					if r.Header.Get("X-MBX-APIKEY") == "other-key" {
						free := 150.0
						if changed.Load() {
							free = 125
						}
						reply = balanceReply(tc, 200, free, 1791300000000)
					}
					_, err := w.Write([]byte(reply))
					assert.NoError(t, err, "Write should not error")
				})
				_, err := ex.UpdateAccountBalances(t.Context(), tc.a)
				require.NoError(t, err, "the configured account's poll must not error")
				newerEvent := tc.walletEventAt(100, 1791300002000)
				require.NoError(t, tc.processedBy(ex)(t.Context(), newerEvent), "the configured account's event must be processed")
				creds := &accounts.Credentials{Key: "other-key", Secret: "other-secret"}
				ctx := accounts.DeployCredentialsToContext(t.Context(), creds)
				_, err = ex.UpdateAccountBalances(ctx, tc.a)
				require.NoError(t, err, "the other account's poll must not error")
				changed.Store(true)
				lagging, err := ex.refreshAvailableBalances(ctx, tc.a)
				require.NoError(t, err, "the other account's refresh must not error")
				assert.False(t, lagging, "the other account's refresh should not be judged against the configured account's snapshot")
				got, err := ex.Accounts.GetBalance("", creds, tc.a, tc.code)
				require.NoError(t, err, "GetBalance must not error for the other account")
				assert.Equal(t, 125.0, got.Free, "the other account's refresh should store its own available balance")
				assert.Equal(t, 100.0, storedBalance(t, ex, tc.a, tc.code).Total, "the configured account's balance should be left as its event stored it")
				require.NoError(t, tc.processedBy(ex)(ctx, newerEvent), "the other account's event must be processed")
				lagging, err = ex.refreshAvailableBalances(ctx, tc.a)
				require.NoError(t, err, "the other account's refresh must not error")
				assert.True(t, lagging, "the other account's refresh should be judged against its own event")
			})
		}
	})
	t.Run("stores the balances for the account that signed the request", func(t *testing.T) {
		t.Parallel()
		for i := range balanceEvents {
			tc := &balanceEvents[i]
			t.Run(tc.a.String(), func(t *testing.T) {
				t.Parallel()
				var ex *Exchange
				ex = newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, "test-key", r.Header.Get("X-MBX-APIKEY"), "the request should be signed with the credentials set as it starts")
					ex.SetCredentials(&accounts.Credentials{Key: "other-key", Secret: "other-secret"})
					serveBalanceRefreshReplies(t)(w, r)
				})
				_, err := ex.refreshAvailableBalances(t.Context(), tc.a)
				require.NoError(t, err, "refreshAvailableBalances must not error")
				assertStoredForSigner(t, ex, tc.a, tc.code, tc.restTotal)
			})
		}
	})
	t.Run("relays the balances it stores", func(t *testing.T) {
		t.Parallel()
		for i := range balanceEvents {
			tc := &balanceEvents[i]
			t.Run(tc.a.String(), func(t *testing.T) {
				t.Parallel()
				ex := newTradingTestExchange(t, serveBalanceRefreshReplies(t))
				storedSubAccounts := func(codes ...currency.Code) []any {
					s := accounts.NewSubAccount(tc.a, "")
					for _, c := range codes {
						s.Balances.Set(c, storedBalance(t, ex, tc.a, c))
					}
					return []any{accounts.SubAccounts{s}}
				}
				_, err := ex.refreshAvailableBalances(t.Context(), tc.a)
				require.NoError(t, err, "refreshAvailableBalances must not error")
				assert.Equal(t, storedSubAccounts(tc.code, tc.restOnly), relayedPayloads(ex), "the refresh should relay the balances it stores")
				require.NoError(t, tc.processedBy(ex)(t.Context(), tc.walletEvent(tc.eventTotal)), "processing the balance event must not error")
				require.Len(t, relayedPayloads(ex), 1, "the event must relay its balances")
				lagging, err := ex.refreshAvailableBalances(t.Context(), tc.a)
				require.NoError(t, err, "refreshAvailableBalances must not error")
				require.True(t, lagging, "the refresh must skip a snapshot disagreeing with the stream")
				assert.Equal(t, storedSubAccounts(tc.restOnly), relayedPayloads(ex), "the refresh should relay only the balances it stores")
			})
		}
	})
	t.Run("relays before an event waiting on the balance store", func(t *testing.T) {
		t.Parallel()
		registerRelayPauseKey()
		for i := range balanceEvents {
			tc := &balanceEvents[i]
			t.Run(tc.a.String(), func(t *testing.T) {
				t.Parallel()
				ex := newTradingTestExchange(t, serveBalanceRefreshReplies(t))
				paused, resume := make(chan struct{}), make(chan struct{})
				ctx := &relayPauseContext{Context: t.Context(), pause: sync.OnceFunc(func() {
					close(paused)
					select {
					case <-resume:
					case <-t.Context().Done():
					}
				})}
				refreshed, processed := make(chan error, 1), make(chan error, 1)
				go func() {
					_, err := ex.refreshAvailableBalances(ctx, tc.a)
					refreshed <- err
				}()
				waitFor(t, paused, "the refresh must start relaying its balances")
				storeHeld := !ex.balanceRefresh.storeMu.TryLock()
				if !storeHeld {
					ex.balanceRefresh.storeMu.Unlock()
				}
				assert.True(t, storeHeld, "the refresh should relay its balances under the balance store lock")
				go func() { processed <- tc.processedBy(ex)(t.Context(), tc.walletEvent(tc.eventTotal)) }()
				if !storeHeld {
					// An event free to store before the refresh's relay is queued relays first too
					receiveNoError(t, processed, "the event must be processed")
				}
				close(resume)
				receiveNoError(t, refreshed, "the refresh must finish")
				if storeHeld {
					receiveNoError(t, processed, "the event must be processed")
				}
				relayed := relayedBalances(t, ex, tc.a)
				require.Len(t, relayed, 2, "the refresh and the event must each relay the balance")
				assert.Equal(t, tc.restTotal, relayed[0][tc.code].Total, "the refresh's balance should be relayed first")
				assert.Equal(t, tc.eventTotal, relayed[1][tc.code].Total, "the event's balance should be relayed after the refresh's")
			})
		}
	})
	t.Run("relays nothing when it stores nothing", func(t *testing.T) {
		t.Parallel()
		for i := range balanceEvents {
			tc := &balanceEvents[i]
			for _, streamed := range []float64{tc.eventTotal, 0} {
				t.Run(fmt.Sprintf("%s wallet balance of %v", tc.a, streamed), func(t *testing.T) {
					t.Parallel()
					ex := newTradingTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
						_, err := w.Write([]byte(balanceReply(tc, tc.restTotal, tc.restFree, 1791300000000)))
						assert.NoError(t, err, "Write should not error")
					})
					require.NoError(t, tc.processedBy(ex)(t.Context(), tc.walletEvent(streamed)), "processing the balance event must not error")
					require.Len(t, relayedPayloads(ex), 1, "the event must relay its balances")
					lagging, err := ex.refreshAvailableBalances(t.Context(), tc.a)
					require.NoError(t, err, "refreshAvailableBalances must not error")
					require.True(t, lagging, "the refresh must skip a snapshot disagreeing with the stream")
					assert.Empty(t, relayedPayloads(ex), "a refresh storing no balance should relay nothing")
					assert.Equal(t, streamed, storedBalance(t, ex, tc.a, tc.code).Total, "the event's wallet balance should stand")
				})
			}
		}
	})
	t.Run("ignores an earlier configured account's snapshot times", func(t *testing.T) {
		t.Parallel()
		for i := range balanceEvents {
			tc := &balanceEvents[i]
			t.Run(tc.a.String(), func(t *testing.T) {
				t.Parallel()
				ex := newTradingTestExchange(t, serveBalanceRefreshReplies(t))
				later := time.UnixMilli(1791300005000)
				ex.recordBalanceSnapshot(t.Context(), tc.a, later, map[*currency.Item]time.Time{tc.code.Item: later}, false)
				creds := &accounts.Credentials{Key: "new-key", Secret: "new-secret"}
				ex.SetCredentials(creds)
				lagging, err := ex.refreshAvailableBalances(t.Context(), tc.a)
				require.NoError(t, err, "refreshAvailableBalances must not error")
				assert.False(t, lagging, "the refresh should not be judged against an earlier configured account's snapshot times")
				got, err := ex.Accounts.GetBalance("", creds, tc.a, tc.code)
				require.NoError(t, err, "GetBalance must not error for the new account")
				assert.Equal(t, tc.restFree, got.Free, "the refresh should store the new account's available balance")
			})
		}
	})
	t.Run("a full DataHandler does not fail the refresh", func(t *testing.T) {
		t.Parallel()
		for i := range balanceEvents {
			tc := &balanceEvents[i]
			t.Run(tc.a.String(), func(t *testing.T) {
				t.Parallel()
				ex := newTradingTestExchange(t, serveBalanceRefreshReplies(t))
				var filled int
				for ex.Websocket.DataHandler.Send(t.Context(), filled) == nil {
					filled++
				}
				_, err := ex.refreshAvailableBalances(t.Context(), tc.a)
				require.NoError(t, err, "refreshAvailableBalances must not error when DataHandler is full")
				assert.Equal(t, tc.restTotal, storedBalance(t, ex, tc.a, tc.code).Total, "the refresh should store the balances DataHandler cannot take")
				assert.Equal(t, uint64(1), ex.balanceRefresh.stateOf(ex.GetDefaultCredentials(), tc.a).snapshotNumber, "the refresh should be recorded whole, as the store has all of its balances")
				assert.Len(t, relayedPayloads(ex), filled, "a full DataHandler should keep only what filled it")
			})
		}
	})
	t.Run("several currencies", func(t *testing.T) {
		t.Parallel()
		// One currency has an event later than the reply, which should start another refresh; half of the others agree
		// with the reply, and half do not though the stream has not reported them
		const at = int64(1791300000000)
		codes := make(currency.Currencies, 33)
		replies := make([]string, len(codes))
		for i := range codes {
			codes[i] = currency.NewCode("COIN" + strconv.Itoa(i))
			replies[i] = fmt.Sprintf(`{"asset":%q,"balance":"2","availableBalance":"1","updateTime":%d}`, codes[i], at)
		}
		// The balances are read in map order, so five rounds make sure that one of them reads others after codes[0]
		for range 5 {
			ex := newTradingTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
				_, err := w.Write([]byte("[" + strings.Join(replies, ",") + "]"))
				assert.NoError(t, err, "Write should not error")
			})
			stored := accounts.NewSubAccount(asset.USDTMarginedFutures, "")
			exp := make(map[string]float64, len(codes))
			for i := range codes {
				total, free := 2.0, 1.0
				if i%2 == 0 {
					total, free = 3, 3
				}
				stored.Balances.Set(codes[i], accounts.Balance{Total: total, Free: total})
				exp[codes[i].String()] = free
			}
			require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{stored}, true), "Save must not error")
			ex.recordBalanceEvent(ex.GetDefaultCredentials(), asset.USDTMarginedFutures, time.UnixMilli(at+1), codes[0])
			lagging, err := ex.refreshAvailableBalances(t.Context(), asset.USDTMarginedFutures)
			require.NoError(t, err, "refreshAvailableBalances must not error")
			assert.True(t, lagging, "a currency behind its event should start another refresh whatever the others show")
			got := make(map[string]float64, len(codes))
			for _, code := range codes {
				got[code.String()] = storedBalance(t, ex, asset.USDTMarginedFutures, code).Free
			}
			assert.Equal(t, exp, got, "each currency that agrees with the reply should take its available balance")
		}
	})
}

func TestRefreshKeepsNewerBalance(t *testing.T) {
	t.Parallel()
	// A REST poll stored while a refresh's request is answered is newer than the refresh's snapshot, though both report
	// the same wallet balance
	for _, tc := range balanceEvents {
		t.Run(tc.a.String(), func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			entered, release := make(chan struct{}), make(chan struct{})
			ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				if !assert.Equal(t, tc.path, r.URL.Path, "only the balance endpoint should be requested") {
					return
				}
				reply := balanceRefreshReplies[tc.path]
				if requests.Add(1) == 1 {
					close(entered)
					select {
					case <-release:
					case <-time.After(30 * time.Second):
						assert.Fail(t, "the refresh's request should be released")
					}
					reply = tc.flatReply
				}
				_, err := w.Write([]byte(reply))
				assert.NoError(t, err, "Write should not error")
			})
			type refresh struct {
				lagging bool
				err     error
			}
			refreshed := make(chan refresh, 1)
			go func() {
				lagging, err := ex.refreshAvailableBalances(t.Context(), tc.a)
				refreshed <- refresh{lagging, err}
			}()
			select {
			case <-entered:
			case <-time.After(30 * time.Second):
				require.FailNow(t, "the refresh must request the balances")
			}
			_, err := ex.UpdateAccountBalances(t.Context(), tc.a)
			require.NoError(t, err, "UpdateAccountBalances must not error")
			polled := storedBalance(t, ex, tc.a, tc.code)
			close(release)
			select {
			case r := <-refreshed:
				require.NoError(t, r.err, "refreshAvailableBalances must not error")
				assert.True(t, r.lagging, "the refresh should ask again when REST answers it with older balances than those stored")
			case <-time.After(30 * time.Second):
				require.FailNow(t, "the refresh must finish")
			}
			stored := storedBalance(t, ex, tc.a, tc.code)
			assert.Equal(t, polled.UpdatedAt, stored.UpdatedAt, "the refresh should leave the newer poll's update time")
			assert.InDelta(t, tc.restFree, stored.Free, 1e-9, "the refresh should keep the newer poll's available balance")
			assert.InDelta(t, tc.restTotal-tc.restFree, stored.Hold, 1e-9, "the refresh should keep the newer poll's margin held")
		})
	}
}

func TestRefreshSkipsSnapshotBeforeEvent(t *testing.T) {
	t.Parallel()
	// A REST snapshot Binance reports as last updated before a stream event predates it, though its wallet balance
	// matches the event's, and so does one from before the wallet held any. A wallet can hold none and have some available
	for i := range balanceEvents {
		tc := &balanceEvents[i]
		emptyReply := balanceReply(tc, 0, 0, 1791200000000)
		for _, c := range []struct {
			name, reply string
			stored      accounts.Balance
		}{
			{"the event's wallet balance", tc.flatReply, accounts.Balance{Total: tc.restTotal, Hold: tc.restTotal - tc.restFree, Free: tc.restFree}},
			{"an empty wallet", emptyReply, accounts.Balance{Total: tc.restTotal, Hold: tc.restTotal - tc.restFree, Free: tc.restFree}},
			{"the event's empty wallet", emptyReply, accounts.Balance{Free: 10}},
		} {
			t.Run(tc.a.String()+" with "+c.name, func(t *testing.T) {
				t.Parallel()
				ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					if !assert.Equal(t, tc.path, r.URL.Path, "only the balance endpoint should be requested") {
						return
					}
					_, err := w.Write([]byte(c.reply))
					assert.NoError(t, err, "Write should not error")
				})
				stored := accounts.NewSubAccount(tc.a, "")
				stored.Balances.Set(tc.code, c.stored)
				require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{stored}, true), "Save must not error")
				require.NoError(t, tc.processedBy(ex)(t.Context(), tc.walletEvent(c.stored.Total)), "processing the balance event must not error")
				lagging, err := ex.refreshAvailableBalances(t.Context(), tc.a)
				require.NoError(t, err, "refreshAvailableBalances must not error")
				assert.True(t, lagging, "the refresh should report a snapshot older than the stream event so that REST is asked again")
				got := storedBalance(t, ex, tc.a, tc.code)
				assert.InDelta(t, c.stored.Free, got.Free, 1e-9, "a snapshot older than the stream event should not replace the available balance")
				assert.InDelta(t, c.stored.Hold, got.Hold, 1e-9, "a snapshot older than the stream event should not replace the margin held")
			})
		}
	}
}

// newBalanceRefreshExchange returns an exchange answering a balance event's REST balance requests, the first once release
// is closed where release is given, with the count of its requests
func newBalanceRefreshExchange(t *testing.T, tc *balanceEvent, release chan struct{}) (*Exchange, *atomic.Int32) {
	t.Helper()
	requests := new(atomic.Int32)
	ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		if !assert.Equal(t, tc.path, r.URL.Path, "only the balance endpoint should be requested") {
			return
		}
		if requests.Add(1) == 1 && release != nil {
			select {
			case <-release:
			case <-time.After(30 * time.Second):
				assert.Fail(t, "the first refresh should be released")
			}
		}
		_, err := w.Write([]byte(balanceRefreshReplies[tc.path]))
		assert.NoError(t, err, "Write should not error")
	})
	return ex, requests
}

func TestRefreshBalances(t *testing.T) {
	t.Parallel()
	for i := range balanceEvents {
		tc := &balanceEvents[i]
		t.Run(tc.a.String(), func(t *testing.T) {
			t.Parallel()
			t.Run("starts nothing while disconnected", func(t *testing.T) {
				t.Parallel()
				ex, requests := newBalanceRefreshExchange(t, tc, nil)
				ex.refreshBalances(t.Context(), tc.a, true)
				ex.balanceRefresh.mu.Lock()
				state := *ex.balanceRefresh.stateOf(ex.GetDefaultCredentials(), tc.a)
				ex.balanceRefresh.mu.Unlock()
				assert.False(t, state.running, "no refresh should start while the websocket is disconnected")
				assert.False(t, state.confirming, "no confirmation should await a refresh while the websocket is disconnected")
				assert.Zero(t, requests.Load(), "no balances should be requested while the websocket is disconnected")
			})
			for _, c := range []struct {
				name      string
				confirm   bool
				refreshes int32
			}{
				{name: "refreshes once", refreshes: 1},
				{name: "confirms once more an interval later", confirm: true, refreshes: 2},
			} {
				t.Run(c.name, func(t *testing.T) {
					t.Parallel()
					ex, requests := newBalanceRefreshExchange(t, tc, nil)
					running := connectBalanceRefreshes(t, ex)
					ex.refreshBalances(t.Context(), tc.a, c.confirm)
					require.Eventually(t, func() bool { return !running(tc.a) }, 30*time.Second, time.Millisecond, "the refreshes must finish")
					assert.Equal(t, c.refreshes, requests.Load(), "a refresh should be confirmed an interval later only when asked to")
				})
			}
			t.Run("confirms a refresh asked for while one runs", func(t *testing.T) {
				t.Parallel()
				release := make(chan struct{})
				ex, requests := newBalanceRefreshExchange(t, tc, release)
				running := connectBalanceRefreshes(t, ex)
				ex.refreshBalances(t.Context(), tc.a, false)
				require.Eventually(t, func() bool { return requests.Load() == 1 }, 30*time.Second, time.Millisecond, "the first refresh must request the balances")
				ex.refreshBalances(t.Context(), tc.a, true)
				close(release)
				require.Eventually(t, func() bool { return !running(tc.a) }, 30*time.Second, time.Millisecond, "the refreshes must finish")
				assert.Equal(t, int32(3), requests.Load(), "a refresh asked for while one runs should be made once more, then confirmed")
			})
			t.Run("refreshes each account", func(t *testing.T) {
				t.Parallel()
				release := make(chan struct{})
				resume := sync.OnceFunc(func() { close(release) })
				// Holds every request capRequests lets through, so that refreshes that never stop fail the wait for them below
				signers := make(chan string, 100)
				ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					signers <- r.Header.Get("X-MBX-APIKEY")
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
					serveBalanceRefreshReplies(t)(w, r)
				})
				// The server closes once its requests are answered, so a failed wait must let them go
				defer resume()
				running := connectBalanceRefreshes(t, ex)
				other := &accounts.Credentials{Key: "other-key", Secret: "other-secret"}
				ex.refreshBalances(t.Context(), tc.a, true)
				ex.refreshBalances(accounts.DeployCredentialsToContext(t.Context(), other), tc.a, false)
				got := make([]string, 2)
				for i := range got {
					select {
					case got[i] = <-signers:
					case <-time.After(30 * time.Second):
						require.FailNow(t, "each account's refresh must request its balances while the other's runs")
					}
				}
				assert.ElementsMatch(t, []string{"test-key", "other-key"}, got, "each account's refresh should sign for that account")
				ex.SetCredentials(other)
				resume()
				require.Eventually(t, func() bool { return !running(tc.a) }, 30*time.Second, time.Millisecond, "the refreshes must finish")
				require.Len(t, signers, 1, "only the refresh asked to confirm must request its balances once more")
				assert.Equal(t, "test-key", <-signers, "a refresh should confirm for its own account when the exchange's credentials have changed")
			})
		})
	}
	t.Run("an interval apart", func(t *testing.T) {
		t.Parallel()
		tc := &balanceEvents[0]
		requested := make(chan time.Time, 2)
		ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			requested <- time.Now()
			serveBalanceRefreshReplies(t)(w, r)
		})
		connectBalanceRefreshes(t, ex)
		// The other cases shorten the interval an exchange has by default
		ex.balanceRefresh.interval = 0
		ex.refreshBalances(t.Context(), tc.a, true)
		require.Eventually(t, func() bool { return len(requested) == 2 }, 30*time.Second, time.Millisecond, "the refresh must be confirmed")
		first, second := <-requested, <-requested
		assert.GreaterOrEqual(t, second.Sub(first), balanceRefreshInterval, "the refresh should be confirmed no sooner than an interval later")
	})
	t.Run("without usable credentials", func(t *testing.T) {
		t.Parallel()
		ex, requests := newBalanceRefreshExchange(t, &balanceEvents[0], nil)
		connectBalanceRefreshes(t, ex)
		ex.SkipAuthCheck = false
		ex.SetCredentials(nil)
		ex.refreshBalances(t.Context(), asset.USDTMarginedFutures, true)
		ex.balanceRefresh.mu.Lock()
		defer ex.balanceRefresh.mu.Unlock()
		assert.Empty(t, ex.balanceRefresh.states, "no refresh should start without an account to refresh")
		assert.Zero(t, requests.Load(), "no balances should be requested without an account to refresh")
	})
}

func TestRunBalanceRefresh(t *testing.T) { //nolint:tparallel // the cases capturing the process-wide logger run alone, before the parallel cases
	t.Run("logs why a refresh failed", func(t *testing.T) {
		for i := range balanceEvents {
			tc := &balanceEvents[i]
			t.Run(tc.a.String(), func(t *testing.T) {
				var requests atomic.Int32
				ex := newTradingTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
					if requests.Add(1) == 1 {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					_, err := w.Write([]byte(balanceRefreshReplies[tc.path]))
					assert.NoError(t, err, "Write should not error")
				})
				connectBalanceRefreshes(t, ex)
				logged := logtest.CaptureText(t, ex.Name+" ")
				ex.runBalanceRefresh(t.Context(), ex.balanceRefresh.stateOf(ex.GetDefaultCredentials(), tc.a), tc.a, time.Millisecond)
				assert.Equal(t, int32(2), requests.Load(), "the refresh should ask again once")
				lines := logged()
				require.Len(t, lines, 1, "the refresh must log the failure alone")
				var reason string
				lines[0].Message, reason, _ = strings.Cut(lines[0].Message, ":")
				assert.Equal(t, []logtest.Line{{Header: "[ERROR]", SubLogger: "WEBSOCKET", Message: ex.Name + " " + tc.a.String() + " balance refresh after a user data stream event failed"}}, lines, "the refresh should log which balances it failed to refresh")
				assert.Contains(t, reason, strconv.Itoa(http.StatusBadRequest), "the refresh should log why it failed")
			})
		}
	})
	for i := range balanceEvents {
		tc := &balanceEvents[i]
		t.Run(tc.a.String(), func(t *testing.T) {
			t.Parallel()
			for _, c := range []struct {
				name         string
				connected    bool
				balanceEvent bool
				// idle starts the refresh with a balance event over a confirmation an earlier refresh left owed
				idle bool
				// replies holds the reply to each request in turn, its last repeating: F fails, L lags the stream, S is current and
				// C is current with one more available. X is current once a poll's reply of the same update time with one less
				// available is stored during its request, and N is later than S, with one more available, once a poll's reply like
				// S is
				replies string
				// during holds the events that arrive during request at, or the first when at is unset, true for an order
				// event and false for a balance event; disconnect then disconnects the websocket
				during     []bool
				at         int32
				disconnect bool
				refreshes  int32
				owed       bool
			}{
				{name: "consumes a confirmation with one more refresh", connected: true, replies: "S", refreshes: 2},
				{name: "keeps a confirmation owed while a refresh fails", connected: true, replies: "FS", refreshes: 3},
				{name: "keeps a confirmation owed while REST lags the stream", connected: true, replies: "LS", refreshes: 3},
				{name: "confirms a refresh that succeeds on its last attempt", connected: true, replies: strings.Repeat("F", balanceRefreshAttempts-1) + "S", refreshes: balanceRefreshAttempts + 1},
				{name: "relays and stores what its confirming refresh reports", connected: true, replies: "SC", refreshes: 2},
				{name: "relays and stores what the confirming refresh after a last-attempt success reports", connected: true, replies: strings.Repeat("F", balanceRefreshAttempts-1) + "SC", refreshes: balanceRefreshAttempts + 1},
				{name: "leaves a confirmation owed when every attempt fails", connected: true, replies: "F", refreshes: balanceRefreshAttempts, owed: true},
				{name: "leaves a confirmation owed when REST lags the stream on every attempt", connected: true, replies: "L", refreshes: balanceRefreshAttempts, owed: true},
				{name: "keeps a confirmation owed while polls contradict it", connected: true, replies: "XXS", refreshes: 4},
				{name: "confirms again once a poll contradicts its confirming refresh", connected: true, replies: "SXC", refreshes: 3},
				{name: "leaves a confirmation owed when a poll contradicts every attempt", connected: true, replies: "X", refreshes: balanceRefreshAttempts, owed: true},
				{name: "confirms with a later reply than a poll stored during its request", connected: true, replies: "SN", refreshes: 2},
				{name: "confirms with a later reply than a poll stored during its request after a refresh failed", connected: true, replies: "FSN", refreshes: 3},
				{name: "leaves a confirmation owed when its confirming refresh fails after the last attempt", connected: true, replies: strings.Repeat("F", balanceRefreshAttempts-1) + "SF", refreshes: balanceRefreshAttempts + 1, owed: true},
				{name: "leaves a confirmation owed when every refresh after a successful one fails", connected: true, replies: "SF", refreshes: balanceRefreshAttempts, owed: true},
				{name: "leaves a confirmation owed when REST lags the stream on every refresh after a successful one", connected: true, replies: "SL", refreshes: balanceRefreshAttempts, owed: true},
				{name: "keeps the confirmation of an order event during a refresh", connected: true, replies: "S", during: []bool{true}, refreshes: 3},
				{name: "keeps a confirmation owed when a balance event arrives during a failed read", connected: true, replies: "FS", during: []bool{false}, refreshes: 3},
				{name: "keeps the confirmation of an order event during a failed balance refresh", connected: true, balanceEvent: true, replies: "FS", during: []bool{true}, refreshes: 3},
				{name: "keeps the confirmation of an order event while another refresh is pending", connected: true, balanceEvent: true, replies: "S", during: []bool{false, true}, refreshes: 3},
				{name: "keeps the confirmation of an order event followed by a balance event during a refresh", connected: true, balanceEvent: true, replies: "S", during: []bool{true, false}, refreshes: 3},
				{name: "confirms with a refresh that succeeds after its confirming refresh fails", connected: true, replies: "SFS", refreshes: 3},
				{name: "leaves a confirmation owed when a balance event arrives during a successful refresh and every later one fails", connected: true, replies: "SF", during: []bool{false}, refreshes: balanceRefreshAttempts + 1, owed: true},
				{name: "retries for an order event that arrives during the last failed attempt", connected: true, replies: "F", during: []bool{true}, at: balanceRefreshAttempts, refreshes: 2 * balanceRefreshAttempts, owed: true},
				{name: "makes a confirmation left owed in the next refresh a balance event starts", connected: true, idle: true, replies: "S", refreshes: 2},
				{name: "drops a confirmation once disconnected", replies: "S"},
				{name: "drops a confirmation when disconnected during a refresh", connected: true, replies: "S", disconnect: true, refreshes: 1},
			} {
				t.Run(c.name, func(t *testing.T) {
					t.Parallel()
					available := func(more float64) string {
						return strings.Replace(balanceRefreshReplies[tc.path], quotedNumber(tc.restFree), quotedNumber(tc.restFree+more), 1)
					}
					var requests atomic.Int32
					var pollReply atomic.Value
					var ex *Exchange
					ex = newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
						if !assert.Equal(t, tc.path, r.URL.Path, "only the balance endpoint should be requested") {
							return
						}
						if reply, ok := pollReply.Swap("").(string); ok && reply != "" {
							_, err := w.Write([]byte(reply))
							assert.NoError(t, err, "Write should not error")
							return
						}
						n := requests.Add(1)
						if n == max(c.at, 1) {
							for _, confirm := range c.during {
								ex.refreshBalances(t.Context(), tc.a, confirm)
							}
							if c.disconnect {
								assert.NoError(t, ex.Websocket.Shutdown(), "Shutdown should not error")
							}
						}
						reply := balanceRefreshReplies[tc.path]
						switch c.replies[min(int(n), len(c.replies))-1] {
						case 'F':
							w.WriteHeader(http.StatusBadRequest)
							reply = `{"code":-1001,"msg":"Internal error; unable to process your request. Please try again."}`
						case 'L':
							reply = tc.flatReply
						case 'C':
							reply = available(1)
						case 'X':
							pollReply.Store(available(-1))
							_, err := ex.UpdateAccountBalances(t.Context(), tc.a)
							assert.NoError(t, err, "UpdateAccountBalances should not error")
						case 'N':
							pollReply.Store(reply)
							_, err := ex.UpdateAccountBalances(t.Context(), tc.a)
							assert.NoError(t, err, "UpdateAccountBalances should not error")
							reply = strings.ReplaceAll(available(1), "1791300000000", "1791300001000")
						}
						_, err := w.Write([]byte(reply))
						assert.NoError(t, err, "Write should not error")
					})
					if c.connected {
						connectBalanceRefreshes(t, ex)
					}
					r := &ex.balanceRefresh
					r.mu.Lock()
					state := r.stateOf(ex.GetDefaultCredentials(), tc.a)
					state.running, state.pending, state.confirming = !c.idle, !c.connected, !c.balanceEvent
					// The stream reported the balance at the current replies' update time, which the flat reply predates
					state.eventTimes[tc.code.Item] = time.UnixMilli(1791300000000)
					r.mu.Unlock()
					if c.idle {
						ex.refreshBalances(t.Context(), tc.a, false)
						require.Eventually(t, func() bool {
							r.mu.Lock()
							defer r.mu.Unlock()
							return !state.running
						}, 30*time.Second, time.Millisecond, "the refresh must finish")
					} else {
						ex.runBalanceRefresh(t.Context(), state, tc.a, time.Millisecond)
					}
					// wantFree holds the available balance each refresh relays, none for one a poll contradicts, which relays the
					// reply's other currencies alone and leaves the poll's balance stored
					var wantFree []float64
					var lastFree float64
					for n := range int(c.refreshes) {
						switch c.replies[min(n, len(c.replies)-1)] {
						case 'S':
							lastFree = tc.restFree
						case 'C', 'N':
							lastFree = tc.restFree + 1
						case 'X':
							wantFree, lastFree = append(wantFree, 0), tc.restFree-1
							continue
						default:
							continue
						}
						wantFree = append(wantFree, lastFree)
					}
					relayed := relayedBalances(t, ex, tc.a)
					if assert.Len(t, relayed, len(wantFree), "each current refresh should relay the balances it stores") {
						for i, balances := range relayed {
							assert.Equal(t, tc.restOnlyTotal, balances[tc.restOnly].Total, "each relay should carry the currency no event reports")
							b, ok := balances[tc.code]
							if wantFree[i] == 0 {
								assert.False(t, ok, "a balance a poll contradicts should not be relayed")
								continue
							}
							assert.Equal(t, tc.restTotal, b.Total, "each relay should carry the wallet balance REST reports")
							assert.Equal(t, wantFree[i], b.Free, "each relay should carry the available balance its refresh reports")
							assert.InDelta(t, tc.restTotal-wantFree[i], b.Hold, 1e-9, "each relay should carry the margin its refresh reports held")
						}
					}
					if len(wantFree) > 0 {
						stored := storedBalance(t, ex, tc.a, tc.code)
						assert.Equal(t, tc.restTotal, stored.Total, "the last current refresh's wallet balance should be stored")
						assert.Equal(t, lastFree, stored.Free, "the last current refresh's available balance should be stored")
						assert.InDelta(t, tc.restTotal-lastFree, stored.Hold, 1e-9, "the last current refresh's held margin should be stored")
					}
					r.mu.Lock()
					defer r.mu.Unlock()
					assert.False(t, state.running, "the refresh should no longer run once it returns")
					assert.False(t, state.pending, "the refresh should leave none pending")
					assert.Equal(t, c.owed, state.confirming, "the refresh should leave a confirmation owed only when it stops without confirming one")
					assert.Equal(t, c.refreshes, requests.Load(), "the refresh should request the balances once more for a confirmation while connected")
				})
			}
		})
	}
}

func TestStreamBalanceRefreshOutlivesEventContext(t *testing.T) {
	t.Parallel()
	// The refresh an event starts carries on for later events after that event's context ends
	tc := balanceEvents[0]
	var requests atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		if !assert.Equal(t, tc.path, r.URL.Path, "only the balance endpoint should be requested") {
			return
		}
		if requests.Add(1) == 1 {
			close(entered)
			select {
			case <-release:
			case <-time.After(30 * time.Second):
				assert.Fail(t, "the first refresh should be released")
			}
		}
		_, err := w.Write([]byte(balanceRefreshReplies[tc.path]))
		assert.NoError(t, err, "Write should not error")
	})
	setup := ex.spotStreamConnectionSetup(ex.Config)
	setup.SubscriptionsNotRequired = true
	useMockWebsocket(t, ex, setup, func(testing.TB, []byte, *gws.Conn) error { return nil })
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	ex.balanceRefresh.interval = 10 * time.Millisecond
	process := tc.processedBy(ex)
	eventCtx, cancel := context.WithCancel(t.Context())
	require.NoError(t, process(eventCtx, tc.walletEvent(tc.eventTotal)), "processing the balance event must not error")
	select {
	case <-entered:
	case <-time.After(30 * time.Second):
		require.FailNow(t, "the refresh must request the balances")
	}
	require.NoError(t, process(t.Context(), tc.walletEvent(tc.eventTotal)), "processing the balance event must not error")
	cancel()
	close(release)
	// REST can still lag the event and cause further retries, so observing exactly two requests depends on scheduling.
	require.Eventually(t, func() bool { return requests.Load() >= 2 }, 30*time.Second, 5*time.Millisecond, "the later event must be refreshed")
	require.Eventually(t, func() bool {
		ex.balanceRefresh.mu.Lock()
		defer ex.balanceRefresh.mu.Unlock()
		return !ex.balanceRefresh.stateOf(ex.GetDefaultCredentials(), tc.a).running
	}, 30*time.Second, 5*time.Millisecond, "the owned refresh must finish before the test returns")
}

func TestStreamBalanceRefresh(t *testing.T) {
	t.Parallel()
	// A stream balance event carries no available balance, which a fill's margin changes, so it starts a REST refresh.
	// Events arriving while a refresh runs are covered by one more, and nothing is refreshed while disconnected
	for _, tc := range balanceEvents {
		t.Run(tc.a.String(), func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var requests int
			release := make(chan struct{})
			ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				if !assert.Equal(t, tc.path, r.URL.Path, "only the balance endpoint should be requested") {
					return
				}
				mu.Lock()
				requests++
				first := requests == 1
				mu.Unlock()
				if first {
					select {
					case <-release:
					case <-time.After(30 * time.Second):
						assert.Fail(t, "the first refresh should be released")
					}
				}
				_, err := w.Write([]byte(balanceRefreshReplies[tc.path]))
				assert.NoError(t, err, "Write should not error")
			})
			process := tc.processedBy(ex)
			running := func() bool {
				ex.balanceRefresh.mu.Lock()
				defer ex.balanceRefresh.mu.Unlock()
				return ex.balanceRefresh.stateOf(ex.GetDefaultCredentials(), tc.a).running
			}
			event := tc.walletEvent(tc.restTotal)
			require.NoError(t, process(t.Context(), event), "processing the balance event must not error")
			assert.False(t, running(), "a balance event should not start a refresh while the websocket is disconnected")

			setup := ex.spotStreamConnectionSetup(ex.Config)
			setup.SubscriptionsNotRequired = true
			useMockWebsocket(t, ex, setup, func(testing.TB, []byte, *gws.Conn) error { return nil })
			require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
			ex.balanceRefresh.interval = 10 * time.Millisecond
			for range 3 {
				require.NoError(t, process(t.Context(), event), "processing the balance event must not error")
			}
			close(release)
			require.Eventually(t, func() bool { return !running() }, 30*time.Second, 5*time.Millisecond, "the refreshes must finish")
			mu.Lock()
			assert.Equal(t, 2, requests, "three events during a refresh should be covered by one more refresh")
			mu.Unlock()
			stored := storedBalance(t, ex, tc.a, tc.code)
			assert.Equal(t, tc.restTotal, stored.Total, "the refresh should keep the wallet balance the stream reported")
			assert.Equal(t, tc.restFree, stored.Free, "the refresh should store the available balance REST reports")
			assert.InDelta(t, tc.restTotal-tc.restFree, stored.Hold, 1e-9, "the refresh should store the margin REST reports held")
			assert.Equal(t, tc.restOnlyTotal, storedBalance(t, ex, tc.a, tc.restOnly).Total, "the refresh should store the wallet balance of a currency without one")
		})
	}
}

func TestStreamBalanceRefreshStopsOnDisconnect(t *testing.T) {
	t.Parallel()
	// A refresh running when the websocket disconnects finishes its request, and the events that arrived meanwhile start
	// no other
	for _, tc := range balanceEvents {
		t.Run(tc.a.String(), func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			release := make(chan struct{})
			ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				if !assert.Equal(t, tc.path, r.URL.Path, "only the balance endpoint should be requested") {
					return
				}
				if requests.Add(1) == 1 {
					select {
					case <-release:
					case <-time.After(30 * time.Second):
						assert.Fail(t, "the first refresh should be released")
					}
				}
				_, err := w.Write([]byte(balanceRefreshReplies[tc.path]))
				assert.NoError(t, err, "Write should not error")
			})
			process := tc.processedBy(ex)
			setup := ex.spotStreamConnectionSetup(ex.Config)
			setup.SubscriptionsNotRequired = true
			useMockWebsocket(t, ex, setup, func(testing.TB, []byte, *gws.Conn) error { return nil })
			require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
			ex.balanceRefresh.interval = 10 * time.Millisecond
			require.NoError(t, process(t.Context(), tc.walletEvent(tc.eventTotal)), "processing the balance event must not error")
			require.Eventually(t, func() bool { return requests.Load() == 1 }, 30*time.Second, 5*time.Millisecond, "the refresh must request the balances")
			require.NoError(t, process(t.Context(), tc.walletEvent(tc.eventTotal)), "processing the balance event must not error")
			require.NoError(t, ex.Websocket.Shutdown(), "Shutdown must not error")
			close(release)
			require.Eventually(t, func() bool {
				ex.balanceRefresh.mu.Lock()
				defer ex.balanceRefresh.mu.Unlock()
				return !ex.balanceRefresh.stateOf(ex.GetDefaultCredentials(), tc.a).running
			}, 30*time.Second, 5*time.Millisecond, "the refresh must finish")
			assert.Equal(t, int32(1), requests.Load(), "no refresh should be requested once the websocket disconnects")
		})
	}
}

// connectBalanceRefreshes connects the exchange's websocket, which balance refreshes run while, and shortens the
// interval between them. running reports whether any account's refresh of an asset runs
func connectBalanceRefreshes(t *testing.T, ex *Exchange) (running func(asset.Item) bool) {
	t.Helper()
	setup := ex.spotStreamConnectionSetup(ex.Config)
	setup.SubscriptionsNotRequired = true
	useMockWebsocket(t, ex, setup, func(testing.TB, []byte, *gws.Conn) error { return nil })
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	ex.balanceRefresh.interval = time.Millisecond
	return func(a asset.Item) bool {
		ex.balanceRefresh.mu.Lock()
		defer ex.balanceRefresh.mu.Unlock()
		for account, state := range ex.balanceRefresh.states {
			if account.asset == a && state.running {
				return true
			}
		}
		return false
	}
}

func TestStreamBalanceRefreshAsksAgainWhileRESTLags(t *testing.T) {
	t.Parallel()
	// REST can lag the stream, reporting a balance as last updated before the event or with another wallet balance, so the
	// refresh asks again after each interval until it reports the event, at most balanceRefreshAttempts times. A currency
	// the stream does not report is not asked about again, as REST cannot catch up with a stream that never reports it
	for _, tc := range balanceEvents {
		for _, c := range []struct {
			name          string
			walletBalance float64 // the event's
			lagging       int32   // the requests answered with the snapshot from before the event
			requests      int32
			exp           accounts.Balance
			// restOnlyStored is the wallet balance stored for the currency no event reports, when not zero
			restOnlyStored float64
		}{
			{
				name:           "snapshot disagreeing over a currency the stream does not report",
				walletBalance:  tc.restTotal,
				requests:       1,
				exp:            accounts.Balance{Total: tc.restTotal, Hold: tc.restTotal - tc.restFree, Free: tc.restFree},
				restOnlyStored: tc.restOnlyTotal + 1,
			},
			{
				name:          "first snapshot before the event",
				walletBalance: tc.restTotal,
				lagging:       1,
				requests:      2,
				exp:           accounts.Balance{Total: tc.restTotal, Hold: tc.restTotal - tc.restFree, Free: tc.restFree},
			},
			{
				name:          "every snapshot before the event",
				walletBalance: tc.restTotal,
				lagging:       math.MaxInt32,
				requests:      balanceRefreshAttempts,
				exp:           accounts.Balance{Total: tc.restTotal, Free: tc.restTotal},
			},
			{
				name:          "every snapshot of another wallet balance",
				walletBalance: tc.eventTotal,
				requests:      balanceRefreshAttempts,
				exp:           accounts.Balance{Total: tc.eventTotal, Free: tc.eventTotal},
			},
		} {
			t.Run(tc.a.String()+" "+c.name, func(t *testing.T) {
				t.Parallel()
				var requests atomic.Int32
				ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					if !assert.Equal(t, tc.path, r.URL.Path, "only the balance endpoint should be requested") {
						return
					}
					reply := balanceRefreshReplies[tc.path]
					if requests.Add(1) <= c.lagging {
						reply = tc.flatReply
					}
					_, err := w.Write([]byte(reply))
					assert.NoError(t, err, "Write should not error")
				})
				running := connectBalanceRefreshes(t, ex)
				stored := accounts.NewSubAccount(tc.a, "")
				stored.Balances.Set(tc.code, accounts.Balance{Total: tc.restTotal + 1, Free: tc.restTotal + 1})
				if c.restOnlyStored != 0 {
					stored.Balances.Set(tc.restOnly, accounts.Balance{Total: c.restOnlyStored, Free: c.restOnlyStored})
				}
				require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{stored}, true), "Save must not error")
				require.NoError(t, tc.processedBy(ex)(t.Context(), tc.walletEvent(c.walletBalance)), "processing the balance event must not error")
				require.Eventually(t, func() bool { return !running(tc.a) }, 30*time.Second, time.Millisecond, "the refreshes must finish")
				assert.Equal(t, c.requests, requests.Load(), "the refresh should ask REST again while it lags the stream, a bounded number of times")
				got := storedBalance(t, ex, tc.a, tc.code)
				assert.InDelta(t, c.exp.Total, got.Total, 1e-9, "the refreshes should leave the expected wallet balance")
				assert.InDelta(t, c.exp.Hold, got.Hold, 1e-9, "the refreshes should leave the expected margin held")
				assert.InDelta(t, c.exp.Free, got.Free, 1e-9, "the refreshes should leave the expected free balance")
			})
		}
	}
}

func TestStreamBalanceRefreshAttemptsPerEvent(t *testing.T) {
	t.Parallel()
	// An event arriving while REST lags has refreshes of its own, rather than the attempts the earlier event left
	tc := balanceEvents[0]
	var requests atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		if !assert.Equal(t, tc.path, r.URL.Path, "only the balance endpoint should be requested") {
			return
		}
		if requests.Add(1) == 3 {
			close(entered)
			select {
			case <-release:
			case <-time.After(30 * time.Second):
				assert.Fail(t, "the third refresh should be released")
			}
		}
		_, err := w.Write([]byte(tc.flatReply))
		assert.NoError(t, err, "Write should not error")
	})
	running := connectBalanceRefreshes(t, ex)
	process := tc.processedBy(ex)
	require.NoError(t, process(t.Context(), tc.walletEvent(tc.restTotal)), "processing the balance event must not error")
	select {
	case <-entered:
	case <-time.After(30 * time.Second):
		require.FailNow(t, "the refresh must ask REST again")
	}
	require.NoError(t, process(t.Context(), tc.walletEvent(tc.restTotal)), "processing the balance event must not error")
	close(release)
	require.Eventually(t, func() bool { return !running(tc.a) }, 30*time.Second, time.Millisecond, "the refreshes must finish")
	assert.Equal(t, int32(3+balanceRefreshAttempts), requests.Load(), "the later event should be refreshed balanceRefreshAttempts times")
}

func TestStreamBalanceRefreshWhileConnecting(t *testing.T) {
	t.Parallel()
	// A private connection streams while the manager dials the connections set up after it, so an event arriving then is
	// refreshed as one arriving once every connection is up
	for _, tc := range balanceEvents {
		t.Run(tc.a.String(), func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				if !assert.Equal(t, tc.path, r.URL.Path, "only the balance endpoint should be requested") {
					return
				}
				requests.Add(1)
				_, err := w.Write([]byte(balanceRefreshReplies[tc.path]))
				assert.NoError(t, err, "Write should not error")
			})
			// A connection whose handshake is held keeps the websocket connecting
			released := make(chan struct{})
			dialling := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				select {
				case <-released:
				case <-time.After(30 * time.Second):
				}
			}))
			t.Cleanup(dialling.Close)
			release := sync.OnceFunc(func() { close(released) })
			t.Cleanup(release)
			setup := ex.spotStreamConnectionSetup(ex.Config)
			setup.SubscriptionsNotRequired = true
			setup.URL = "ws" + strings.TrimPrefix(dialling.URL, "http")
			useWebsocket(t, ex, setup)
			ex.balanceRefresh.interval = time.Millisecond
			connected := make(chan error, 1)
			go func() { connected <- ex.Websocket.Connect(t.Context()) }()
			require.Eventually(t, ex.Websocket.IsConnecting, 30*time.Second, time.Millisecond, "the websocket must be connecting")
			require.NoError(t, tc.processedBy(ex)(t.Context(), tc.walletEvent(tc.restTotal)), "processing the balance event must not error")
			assert.Eventually(t, func() bool { return requests.Load() > 0 }, 30*time.Second, time.Millisecond, "an event arriving while the websocket connects should be refreshed")
			release()
			select {
			case err := <-connected:
				assert.Error(t, err, "Connect should fail for the handshake the server never completes")
			case <-time.After(30 * time.Second):
				assert.Fail(t, "Connect should return once the handshake is released")
			}
		})
	}
}

func TestStreamBalanceRefreshRetriesFailedRequest(t *testing.T) {
	t.Parallel()
	// A refresh whose REST request fails asks again within its attempts, as one REST still lagging does
	for _, tc := range balanceEvents {
		for _, c := range []struct {
			name     string
			failures int32
			requests int32
			expFree  float64
		}{
			{"one failure", 1, 2, tc.restFree},
			{"every request failing", math.MaxInt32, balanceRefreshAttempts, tc.restTotal},
		} {
			t.Run(tc.a.String()+" "+c.name, func(t *testing.T) {
				t.Parallel()
				var requests atomic.Int32
				ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					if !assert.Equal(t, tc.path, r.URL.Path, "only the balance endpoint should be requested") {
						return
					}
					if requests.Add(1) <= c.failures {
						w.WriteHeader(http.StatusBadRequest)
						_, err := w.Write([]byte(`{"code":-1001,"msg":"Internal error; unable to process your request. Please try again."}`))
						assert.NoError(t, err, "Write should not error")
						return
					}
					_, err := w.Write([]byte(balanceRefreshReplies[tc.path]))
					assert.NoError(t, err, "Write should not error")
				})
				running := connectBalanceRefreshes(t, ex)
				require.NoError(t, tc.processedBy(ex)(t.Context(), tc.walletEvent(tc.restTotal)), "processing the balance event must not error")
				require.Eventually(t, func() bool { return !running(tc.a) }, 30*time.Second, time.Millisecond, "the refreshes must finish")
				assert.Equal(t, c.requests, requests.Load(), "a failed refresh should ask again, a bounded number of times")
				assert.InDelta(t, c.expFree, storedBalance(t, ex, tc.a, tc.code).Free, 1e-9, "the refreshes should leave the expected free balance")
			})
		}
	}
}

// storeWatchingExchange is the exchange an accounts store asks for credentials before each store, which lets a test see
// what has happened by the time of one
type storeWatchingExchange struct {
	*Exchange
	beforeStore func()
}

func (s *storeWatchingExchange) GetCredentials(ctx context.Context) (*accounts.Credentials, error) {
	s.beforeStore()
	return s.Exchange.GetCredentials(ctx)
}

func TestStreamBalanceRefreshFollowsEventStores(t *testing.T) {
	t.Parallel()
	// The refresh a fill's event starts requests REST once the event's balances are stored: a refresh sent first would
	// have its snapshot of the fill taken as older than them and skipped
	for _, tc := range balanceEvents {
		t.Run(tc.a.String(), func(t *testing.T) {
			t.Parallel()
			ex := newTradingTestExchange(t, serveBalanceRefreshReplies(t))
			running := connectBalanceRefreshes(t, ex)
			stored := accounts.NewSubAccount(tc.a, "")
			stored.Balances.Set(tc.code, accounts.Balance{Total: tc.restTotal + 1, Free: tc.restTotal + 1})
			require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{stored}, true), "Save must not error")
			var stores atomic.Int32
			ex.Accounts.Exchange = &storeWatchingExchange{Exchange: ex, beforeStore: func() {
				if stores.Add(1) == 1 {
					assert.False(t, running(tc.a), "the refresh should not start before the event's balances are stored")
				}
			}}
			require.NoError(t, tc.processedBy(ex)(t.Context(), tc.walletEvent(tc.restTotal)), "processing the balance event must not error")
			require.Positive(t, stores.Load(), "the balance event must store its balances")
			require.Eventually(t, func() bool { return !running(tc.a) }, 30*time.Second, time.Millisecond, "the refresh must finish")
			assert.InDelta(t, tc.restFree, storedBalance(t, ex, tc.a, tc.code).Free, 1e-9, "the refresh should store the available balance REST reports")
		})
	}
}

func TestUpdateAccountBalancesKeepsLaterStreamedBalance(t *testing.T) {
	t.Parallel()
	// A balance event arriving while a poll's snapshot is being stored waits for it, so the event's balance stands
	for _, tc := range balanceEvents {
		t.Run(tc.a.String(), func(t *testing.T) {
			t.Parallel()
			ex := newTradingTestExchange(t, serveBalanceRefreshReplies(t))
			process := tc.processedBy(ex)
			require.NoError(t, process(t.Context(), tc.walletEvent(tc.restTotal)), "processing the balance event must not error")
			later := make(chan error, 1)
			var stores atomic.Int32
			ex.Accounts.Exchange = &storeWatchingExchange{Exchange: ex, beforeStore: func() {
				// The poll's store is the first
				if stores.Add(1) == 1 {
					go func() { later <- process(t.Context(), tc.walletEvent(tc.restTotal+1)) }()
				}
			}}
			_, err := ex.UpdateAccountBalances(t.Context(), tc.a)
			require.NoError(t, err, "UpdateAccountBalances must not error")
			select {
			case err := <-later:
				require.NoError(t, err, "processing the later balance event must not error")
			case <-time.After(30 * time.Second):
				require.FailNow(t, "the later balance event must be stored")
			}
			assert.Equal(t, tc.restTotal+1, storedBalance(t, ex, tc.a, tc.code).Total, "the later stream event's balance should stand")
		})
	}
}

func TestBalanceStoresHoldTheStoreLock(t *testing.T) {
	t.Parallel()
	// Events store their balances, and refreshes and polls accept REST snapshots, under the balance store lock, so no
	// event is stored between a snapshot's checks and its store
	testStore := func(name string, reply func(*testing.T) http.HandlerFunc, store func(*testing.T, *Exchange) error) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := newTradingTestExchange(t, reply(t))
			var stores atomic.Int32
			ex.Accounts.Exchange = &storeWatchingExchange{Exchange: ex, beforeStore: func() {
				stores.Add(1)
				if ex.balanceRefresh.storeMu.TryLock() {
					ex.balanceRefresh.storeMu.Unlock()
					assert.Fail(t, "a balance should be stored under the balance store lock")
				}
			}}
			require.NoError(t, store(t, ex), "storing the balances must not error")
			assert.Positive(t, stores.Load(), "the balances should be stored")
		})
	}
	testStore("spot poll", func(t *testing.T) http.HandlerFunc {
		t.Helper()
		return func(w http.ResponseWriter, _ *http.Request) {
			_, err := w.Write([]byte(`{"updateTime":1791300000000,"balances":[{"asset":"USDT","free":"2","locked":"0"}]}`))
			assert.NoError(t, err, "Write should not error")
		}
	}, func(t *testing.T, ex *Exchange) error {
		t.Helper()
		_, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
		return err
	})
	for _, tc := range balanceEvents {
		for _, c := range []struct {
			name  string
			store func(*testing.T, *Exchange) error
		}{
			{"balance event", func(t *testing.T, ex *Exchange) error {
				t.Helper()
				return tc.processedBy(ex)(t.Context(), tc.walletEvent(tc.restTotal))
			}},
			{"refresh", func(t *testing.T, ex *Exchange) error {
				t.Helper()
				_, err := ex.refreshAvailableBalances(t.Context(), tc.a)
				return err
			}},
			{"poll", func(t *testing.T, ex *Exchange) error {
				t.Helper()
				_, err := ex.UpdateAccountBalances(t.Context(), tc.a)
				return err
			}},
		} {
			testStore(tc.a.String()+" "+c.name, serveBalanceRefreshReplies, c.store)
		}
	}
}

// credentialsWatchingContext calls onCredentials whenever its context credentials are looked up, as the exchange does
// for each request and store
type credentialsWatchingContext struct {
	context.Context //nolint:containedctx // The context is wrapped to watch its credential lookups
	onCredentials   func()
}

func (c credentialsWatchingContext) Value(key any) any {
	if key == accounts.ContextCredentialsFlag {
		c.onCredentials()
	}
	return c.Context.Value(key)
}

func TestBalanceRequestsOutsideTheStoreLock(t *testing.T) {
	t.Parallel()
	// REST balance requests are made outside the balance store lock, so a slow reply holds up no stream event
	for _, tc := range balanceEvents {
		for _, c := range []struct {
			name    string
			request func(*testing.T, *Exchange) error
		}{
			{"refresh", func(t *testing.T, ex *Exchange) error {
				t.Helper()
				_, err := ex.refreshAvailableBalances(t.Context(), tc.a)
				return err
			}},
			{"poll", func(t *testing.T, ex *Exchange) error {
				t.Helper()
				_, err := ex.UpdateAccountBalances(t.Context(), tc.a)
				return err
			}},
		} {
			t.Run(tc.a.String()+" "+c.name, func(t *testing.T) {
				t.Parallel()
				var ex *Exchange
				var requests atomic.Int32
				ex = newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					if !ex.balanceRefresh.storeMu.TryLock() {
						assert.Fail(t, "a REST balance request should be made outside the balance store lock")
					} else {
						ex.balanceRefresh.storeMu.Unlock()
					}
					serveBalanceRefreshReplies(t)(w, r)
				})
				require.NoError(t, c.request(t, ex), "the balance request must not error")
				assert.Equal(t, int32(1), requests.Load(), "the balances should be requested once")
			})
		}
	}
}

// testOrderUpdateBalanceRefresh tests that a derivatives product's order update changing the margin open orders hold
// refreshes its balances, then once more an interval later, as no balance event reports the change. process returns the
// handler of the product's order updates, and orderUpdate an order update of an execution type and order status
func testOrderUpdateBalanceRefresh(t *testing.T, tc *balanceEvent, process func(*Exchange) func(context.Context, []byte) error, orderUpdate func(executionType, status string) []byte) {
	t.Helper()
	for _, u := range []struct {
		executionType, status string
		refreshes             int32
		// futuresOnly marks an execution type Binance documents for USDⓈ-M and COIN-M orders alone
		futuresOnly bool
	}{
		{executionType: "NEW", status: "NEW", refreshes: 2},
		{executionType: "CANCELED", status: "CANCELED", refreshes: 2},
		{executionType: "EXPIRED", status: "EXPIRED", refreshes: 2},
		{executionType: "AMENDMENT", status: "NEW", refreshes: 2, futuresOnly: true},
		{executionType: "TRADE", status: "PARTIALLY_FILLED"},
		{executionType: "CALCULATED", status: "FILLED", futuresOnly: true},
	} {
		if u.futuresOnly && tc.a == asset.Options {
			continue
		}
		t.Run(u.executionType, func(t *testing.T) {
			t.Parallel()
			ex, requests := newBalanceRefreshExchange(t, tc, nil)
			running := connectBalanceRefreshes(t, ex)
			require.NoError(t, process(ex)(t.Context(), orderUpdate(u.executionType, u.status)), "processing the order update must not error")
			require.Eventually(t, func() bool { return !running(tc.a) }, 30*time.Second, time.Millisecond, "the refreshes must finish")
			assert.Equal(t, u.refreshes, requests.Load(), "an order update should refresh the balances and confirm them only when it changes the margin open orders hold")
		})
	}
}

func TestChangesOpenOrderMargin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		executionType string
		changes       bool
	}{
		{executionType: "NEW", changes: true},
		{executionType: "CANCELED", changes: true},
		{executionType: "EXPIRED", changes: true},
		{executionType: "AMENDMENT", changes: true},
		{executionType: "TRADE"},
		{executionType: "CALCULATED"},
		{executionType: "UNKNOWN"},
	} {
		t.Run(tc.executionType, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.changes, changesOpenOrderMargin(tc.executionType), "changesOpenOrderMargin should report whether the execution changes the margin open orders hold")
		})
	}
}

func TestProcessFuturesOrderTradeUpdate(t *testing.T) {
	t.Parallel()
	t.Run("cost in the quote currency of a pair not quoted in USDT", func(t *testing.T) {
		t.Parallel()
		ex := newDerivativesTestExchange(t)
		pair := currency.NewPair(currency.ETH, currency.BTC)
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.USDTMarginedFutures, currency.Pairs{pair}, false), "StorePairs must not error")
		event := []byte(`{"e":"ORDER_TRADE_UPDATE","E":1791300000001,"T":1791300000000,"o":{"s":"ETHBTC","S":"BUY","o":"LIMIT","f":"GTC","q":"2","p":"0.04","ap":"0.04","x":"TRADE","X":"FILLED","i":31,"l":"2","z":"2","L":"0.04","N":"BNB","n":"0.0001","T":1791300000000,"t":5001}}`)
		require.NoError(t, ex.processFuturesOrderTradeUpdate(t.Context(), event, asset.USDTMarginedFutures), "processFuturesOrderTradeUpdate must not error")
		payloads := relayedPayloads(ex)
		require.Len(t, payloads, 1, "the order must be relayed")
		d, ok := payloads[0].(*order.Detail)
		require.True(t, ok, "the payload must be an order")
		assert.Equal(t, 0.08, d.Cost, "Cost should be what the order traded for")
		assert.Equal(t, currency.BTC, d.CostAsset, "CostAsset should be the pair's quote currency")
		assert.Equal(t, currency.BNB, d.FeeAsset, "FeeAsset should be the commission's")
	})
	t.Run("cost in the margin asset of a delivery contract", func(t *testing.T) {
		t.Parallel()
		ex := newDerivativesTestExchange(t)
		event := []byte(`{"e":"ORDER_TRADE_UPDATE","E":1791300000001,"T":1791300000000,"o":{"s":"BTCUSDT_261225","S":"BUY","o":"LIMIT","f":"GTC","q":"2","p":"86000","ap":"86000","x":"TRADE","X":"FILLED","i":31,"l":"2","z":"2","L":"86000","T":1791300000000}}`)
		require.NoError(t, ex.processFuturesOrderTradeUpdate(t.Context(), event, asset.USDTMarginedFutures), "processFuturesOrderTradeUpdate must not error")
		payloads := relayedPayloads(ex)
		require.Len(t, payloads, 1, "the order must be relayed")
		d, ok := payloads[0].(*order.Detail)
		require.True(t, ok, "the payload must be an order")
		assert.Equal(t, 172000.0, d.Cost, "Cost should be what the order traded for")
		assert.Equal(t, currency.USDT, d.CostAsset, "CostAsset should be the contract's margin asset")
	})
	t.Run("fills", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			a         asset.Item
			symbol    string
			pair      currency.Pair
			feeAsset  currency.Code
			fees      [2]string
			expFees   [2]float64
			expCosts  [2]float64
			costAsset currency.Code
		}{
			{asset.USDTMarginedFutures, "BTCUSDT", testUSDTMarginedFuturesPair, currency.USDT, [2]string{"34.4", "68.8"}, [2]float64{34.4, 68.8}, [2]float64{86000, 258000}, currency.USDT},
			{asset.CoinMarginedFutures, "BTCUSD_PERP", testCoinMarginedFuturesPair, currency.BTC, [2]string{"0.00000047", "0.00000093"}, [2]float64{0.00000047, 0.00000093}, [2]float64{}, currency.EMPTYCODE},
		} {
			t.Run(tc.a.String(), func(t *testing.T) {
				t.Parallel()
				ex := newDerivativesTestExchange(t)
				// A limit buy of 3 is placed, then filled by two trades
				for _, u := range []struct {
					execution, status, last, cumulative, averagePrice, commission string
					tradeID                                                       uint64
					tradeTime                                                     int64
				}{
					{"NEW", "NEW", "0", "0", "0", "0", 0, 1791300000000},
					{"TRADE", "PARTIALLY_FILLED", "1", "1", "86000", tc.fees[0], 5001, 1791300000100},
					{"TRADE", "FILLED", "2", "3", "86000", tc.fees[1], 5002, 1791300000200},
				} {
					frame := fmt.Appendf(nil, `{"stream":%q,"data":{"e":"ORDER_TRADE_UPDATE","E":%d,"T":%d,"o":{"s":%q,"c":"two-fills","S":"BUY","o":"LIMIT","f":"GTC","q":"3","p":"86000","ap":%q,"sp":"0","x":%q,"X":%q,"i":4242,"l":%q,"z":%q,"L":"86000","N":%q,"n":%q,"T":%d,"t":%d,"b":"0","a":"0","m":true,"R":false,"wt":"CONTRACT_PRICE","ot":"LIMIT","ps":"BOTH","cp":false,"rp":"0","pP":false,"V":"NONE","pm":"NONE"}}}`,
						testListenKey, u.tradeTime+1, u.tradeTime, tc.symbol, u.averagePrice, u.execution, u.status, u.last, u.cumulative, tc.feeAsset, u.commission, u.tradeTime, u.tradeID)
					require.NoErrorf(t, ex.handleFuturesUserData(t.Context(), nil, frame, tc.a), "handleFuturesUserData must not error for the %s update", u.status)
				}
				trades := []order.TradeHistory{
					{
						Price: 86000, Amount: 1, Fee: tc.expFees[0], Exchange: ex.Name, TID: "5001", Type: order.Limit, Side: order.Buy,
						Timestamp: time.UnixMilli(1791300000100), IsMaker: true, FeeAsset: tc.feeAsset.String(),
					},
					{
						Price: 86000, Amount: 2, Fee: tc.expFees[1], Exchange: ex.Name, TID: "5002", Type: order.Limit, Side: order.Buy,
						Timestamp: time.UnixMilli(1791300000200), IsMaker: true, FeeAsset: tc.feeAsset.String(),
					},
				}
				exp := []any{
					&order.Detail{
						TimeInForce: order.GoodTillCancel, Price: 86000, Amount: 3, RemainingAmount: 3, CostAsset: tc.costAsset, FeeAsset: tc.feeAsset, Exchange: ex.Name,
						OrderID: "4242", ClientOrderID: "two-fills", Type: order.Limit, Side: order.Buy, Status: order.New, AssetType: tc.a,
						Date: time.UnixMilli(1791300000000), LastUpdated: time.UnixMilli(1791300000000), Pair: tc.pair,
					},
					&order.Detail{
						TimeInForce: order.GoodTillCancel, Price: 86000, Amount: 3, AverageExecutedPrice: 86000, ExecutedAmount: 1, Cost: tc.expCosts[0], CostAsset: tc.costAsset,
						RemainingAmount: 2, Fee: tc.expFees[0], FeeAsset: tc.feeAsset, Exchange: ex.Name, OrderID: "4242", ClientOrderID: "two-fills", Type: order.Limit, Side: order.Buy,
						Status: order.PartiallyFilled, AssetType: tc.a, Date: time.UnixMilli(1791300000100), LastUpdated: time.UnixMilli(1791300000100),
						Pair: tc.pair, Trades: trades[:1],
					},
					&order.Detail{
						TimeInForce: order.GoodTillCancel, Price: 86000, Amount: 3, AverageExecutedPrice: 86000, ExecutedAmount: 3, Cost: tc.expCosts[1], CostAsset: tc.costAsset,
						Fee: tc.expFees[1], FeeAsset: tc.feeAsset, Exchange: ex.Name, OrderID: "4242", ClientOrderID: "two-fills", Type: order.Limit, Side: order.Buy, Status: order.Filled,
						AssetType: tc.a, Date: time.UnixMilli(1791300000200), LastUpdated: time.UnixMilli(1791300000200), CloseTime: time.UnixMilli(1791300000200),
						Pair: tc.pair, Trades: trades[1:],
					},
				}
				payloads := relayedPayloads(ex)
				require.Equal(t, exp, payloads, "handleFuturesUserData must relay each update with its own fill")

				// The engine stores the first detail of an order, merges later ones into it and tracks the merged order's
				// position, which needs the order's date
				details := make([]*order.Detail, len(payloads))
				for i := range payloads {
					var ok bool
					details[i], ok = payloads[i].(*order.Detail)
					require.True(t, ok, "every payload must be an order detail")
				}
				stored := details[0].Copy()
				controller := futures.SetupPositionController()
				require.NoError(t, controller.TrackNewOrder(stored.CopyToPointer()), "TrackNewOrder must accept an order first seen on the stream")
				for _, d := range details[1:] {
					require.NoError(t, stored.UpdateOrderFromDetail(d), "UpdateOrderFromDetail must not error")
					require.NoError(t, controller.TrackNewOrder(stored.CopyToPointer()), "TrackNewOrder must accept the order's updates")
				}
				assert.Equal(t, trades, stored.Trades, "the stored order should keep every fill with its own commission")
				assert.Equal(t, tc.expFees[1], stored.Fee, "the stored order should keep the commission of its latest trade")
				assert.Equal(t, tc.expCosts[1], stored.Cost, "the stored order should keep the cost of its latest update")
				positions, err := controller.GetPositionsForExchange(ex.Name, tc.a, tc.pair)
				require.NoError(t, err, "GetPositionsForExchange must not error")
				require.Len(t, positions, 1, "the order must open one position")
				assert.Equal(t, time.UnixMilli(1791300000000), positions[0].OpeningDate, "the position should open when the order was placed")
			})
		}
	})

	t.Run("liquidation", func(t *testing.T) {
		t.Parallel()
		ex := newDerivativesTestExchange(t)
		// A liquidation closes the position with an order of its own, whose execution is CALCULATED rather than TRADE
		data := `{"e":"ORDER_TRADE_UPDATE","E":1791300000001,"T":1791300000000,"o":{"s":"BTCUSDT","c":"autoclose-1791300000000","S":"SELL","o":"LIQUIDATION","f":"IOC","q":"0.1","p":"84000","ap":"84100","sp":"0","x":"CALCULATED","X":"FILLED","i":8886780,"l":"0.1","z":"0.1","L":"84100","N":"USDT","n":"42.05","T":1791300000000,"t":10200,"b":"0","a":"0","m":false,"R":false,"wt":"CONTRACT_PRICE","ot":"LIQUIDATION","ps":"BOTH","cp":false,"rp":"-190","pP":false,"si":0,"ss":0,"V":"NONE","pm":"NONE","gtd":0,"er":"0"}}`
		require.NoError(t, ex.wsHandleUSDTMarginedFuturesUserData(t.Context(), nil, []byte(`{"stream":"`+testListenKey+`","data":`+data+`}`)), "wsHandleUSDTMarginedFuturesUserData must not error")
		exp := []any{&order.Detail{
			TimeInForce: order.ImmediateOrCancel, Price: 84000, Amount: 0.1, AverageExecutedPrice: 84100, ExecutedAmount: 0.1, Cost: 8410, CostAsset: currency.USDT,
			Fee: 42.05, FeeAsset: currency.USDT, Exchange: ex.Name, OrderID: "8886780", ClientOrderID: "autoclose-1791300000000", Type: order.Liquidation, Side: order.Sell,
			Status: order.Filled, AssetType: asset.USDTMarginedFutures, Date: time.UnixMilli(1791300000000), LastUpdated: time.UnixMilli(1791300000000),
			CloseTime: time.UnixMilli(1791300000000), Pair: testUSDTMarginedFuturesPair,
			Trades: []order.TradeHistory{{
				Price: 84100, Amount: 0.1, Fee: 42.05, Exchange: ex.Name, TID: "10200", Type: order.Liquidation, Side: order.Sell,
				Timestamp: time.UnixMilli(1791300000000), FeeAsset: "USDT",
			}},
		}}
		assert.Equal(t, exp, relayedPayloads(ex), "wsHandleUSDTMarginedFuturesUserData should relay a liquidation's execution as the order's trade")
	})

	t.Run("liquidation filled in parts", func(t *testing.T) {
		t.Parallel()
		ex := newDerivativesTestExchange(t)
		// A Hedge Mode short is liquidated by a buy of 4 that fills 1 and then 2, at a price other than their average,
		// before its remainder expires
		for _, u := range []struct {
			execution, status, last, cumulative, lastPrice, averagePrice, commission, realisedProfit, expiryReason string
			tradeID                                                                                                uint64
			tradeTime                                                                                              int64
		}{
			{"CALCULATED", "PARTIALLY_FILLED", "1", "1", "84100", "84100", "420.5", "-1900", "0", 10210, 1791300000000},
			{"CALCULATED", "PARTIALLY_FILLED", "2", "3", "84250", "84200", "842.5", "-4100", "0", 10211, 1791300000100},
			{"EXPIRED", "EXPIRED", "0", "3", "0", "84200", "0", "0", "2", 0, 1791300000200},
		} {
			frame := fmt.Appendf(nil, `{"stream":%q,"data":{"e":"ORDER_TRADE_UPDATE","E":%d,"T":%d,"o":{"s":"BTCUSDT","c":"autoclose-1791300000000","S":"BUY","o":"LIQUIDATION","f":"IOC","q":"4","p":"84300","ap":%q,"sp":"0","x":%q,"X":%q,"i":8886781,"l":%q,"z":%q,"L":%q,"N":"USDT","n":%q,"T":%d,"t":%d,"b":"0","a":"0","m":false,"R":false,"wt":"CONTRACT_PRICE","ot":"LIQUIDATION","ps":"SHORT","cp":false,"rp":%q,"pP":false,"er":%q}}}`,
				testListenKey, u.tradeTime+1, u.tradeTime, u.averagePrice, u.execution, u.status, u.last, u.cumulative, u.lastPrice, u.commission, u.tradeTime, u.tradeID,
				u.realisedProfit, u.expiryReason)
			require.NoErrorf(t, ex.handleFuturesUserData(t.Context(), nil, frame, asset.USDTMarginedFutures), "handleFuturesUserData must not error for the update at %d", u.tradeTime)
		}
		exp := []any{
			&order.Detail{
				TimeInForce: order.ImmediateOrCancel, Price: 84300, Amount: 4, AverageExecutedPrice: 84100, ExecutedAmount: 1, Cost: 84100, CostAsset: currency.USDT, RemainingAmount: 3,
				Fee: 420.5, FeeAsset: currency.USDT, Exchange: ex.Name, OrderID: "8886781", ClientOrderID: "autoclose-1791300000000", Type: order.Liquidation, Side: order.Buy,
				Status: order.PartiallyFilled, AssetType: asset.USDTMarginedFutures, Date: time.UnixMilli(1791300000000), LastUpdated: time.UnixMilli(1791300000000),
				Pair: testUSDTMarginedFuturesPair,
				Trades: []order.TradeHistory{{
					Price: 84100, Amount: 1, Fee: 420.5, Exchange: ex.Name, TID: "10210", Type: order.Liquidation, Side: order.Buy,
					Timestamp: time.UnixMilli(1791300000000), FeeAsset: "USDT",
				}},
			},
			&order.Detail{
				TimeInForce: order.ImmediateOrCancel, Price: 84300, Amount: 4, AverageExecutedPrice: 84200, ExecutedAmount: 3, Cost: 252600, CostAsset: currency.USDT, RemainingAmount: 1,
				Fee: 842.5, FeeAsset: currency.USDT, Exchange: ex.Name, OrderID: "8886781", ClientOrderID: "autoclose-1791300000000", Type: order.Liquidation, Side: order.Buy,
				Status: order.PartiallyFilled, AssetType: asset.USDTMarginedFutures, Date: time.UnixMilli(1791300000100), LastUpdated: time.UnixMilli(1791300000100),
				Pair: testUSDTMarginedFuturesPair,
				Trades: []order.TradeHistory{{
					Price: 84250, Amount: 2, Fee: 842.5, Exchange: ex.Name, TID: "10211", Type: order.Liquidation, Side: order.Buy,
					Timestamp: time.UnixMilli(1791300000100), FeeAsset: "USDT",
				}},
			},
			&order.Detail{
				TimeInForce: order.ImmediateOrCancel, Price: 84300, Amount: 4, AverageExecutedPrice: 84200, ExecutedAmount: 3, Cost: 252600, CostAsset: currency.USDT, RemainingAmount: 1,
				FeeAsset: currency.USDT, Exchange: ex.Name, OrderID: "8886781", ClientOrderID: "autoclose-1791300000000", Type: order.Liquidation, Side: order.Buy,
				Status: order.Expired, AssetType: asset.USDTMarginedFutures, Date: time.UnixMilli(1791300000200), LastUpdated: time.UnixMilli(1791300000200),
				CloseTime: time.UnixMilli(1791300000200), Pair: testUSDTMarginedFuturesPair,
			},
		}
		assert.Equal(t, exp, relayedPayloads(ex), "handleFuturesUserData should relay each of the liquidation's executions as its own fill and its expiry with none")
	})

	t.Run("refreshes balances", func(t *testing.T) {
		t.Parallel()
		symbols := map[asset.Item]string{asset.USDTMarginedFutures: "BTCUSDT", asset.CoinMarginedFutures: "BTCUSD_PERP"}
		for i := range balanceEvents {
			tc := &balanceEvents[i]
			symbol, ok := symbols[tc.a]
			if !ok {
				continue
			}
			t.Run(tc.a.String(), func(t *testing.T) {
				t.Parallel()
				testOrderUpdateBalanceRefresh(t, tc, func(ex *Exchange) func(context.Context, []byte) error {
					return func(ctx context.Context, data []byte) error {
						return ex.processFuturesOrderTradeUpdate(ctx, data, tc.a)
					}
				}, func(executionType, status string) []byte {
					return fmt.Appendf(nil, `{"e":"ORDER_TRADE_UPDATE","E":1791300000001,"T":1791300000000,"o":{"s":%q,"c":"margin","S":"BUY","o":"LIMIT","f":"GTC","q":"1","p":"80000","x":%q,"X":%q,"i":1,"T":1791300000000}}`, symbol, executionType, status)
				})
			})
		}
	})

	t.Run("OTC time in force", func(t *testing.T) {
		t.Parallel()
		ex := newDerivativesTestExchange(t)
		frame := fmt.Appendf(nil, `{"stream":%q,"data":{"e":"ORDER_TRADE_UPDATE","E":1791300000001,"T":1791300000000,"o":{"s":"BTCUSDT","c":"otc-order","S":"BUY","o":"LIMIT","f":"OTC","q":"0.1","p":"84000","ap":"0","sp":"0","x":"NEW","X":"NEW","i":8886790,"l":"0","z":"0","L":"0","N":"USDT","n":"0","T":1791300000000,"t":0,"b":"8400","a":"0","m":false,"R":false,"wt":"CONTRACT_PRICE","ot":"LIMIT","ps":"BOTH","cp":false,"rp":"0","pP":false}}}`,
			testListenKey)
		require.NoError(t, ex.handleFuturesUserData(t.Context(), nil, frame, asset.USDTMarginedFutures), "handleFuturesUserData must not error for an OTC order")
		payloads := relayedPayloads(ex)
		require.Len(t, payloads, 1, "the update must relay the OTC order")
		d, ok := payloads[0].(*order.Detail)
		require.True(t, ok, "the update must relay an order detail")
		assert.Equal(t, "otc-order", d.ClientOrderID, "the order should keep its client order ID")
		assert.Equal(t, order.New, d.Status, "the order should keep its status")
		assert.Equal(t, order.UnknownTIF, d.TimeInForce, "an OTC order should carry no time in force")
	})

	t.Run("rebate", func(t *testing.T) {
		t.Parallel()
		ex := newDerivativesTestExchange(t)
		event := []byte(`{"e":"ORDER_TRADE_UPDATE","E":1791300000001,"T":1791300000000,"o":{"s":"BTCUSDT","S":"BUY","o":"LIMIT","f":"GTX","q":"2","p":"86000","ap":"86000","x":"TRADE","X":"FILLED","i":31,"l":"2","z":"2","L":"86000","N":"USDT","n":"-8.6","T":1791300000000,"t":5001,"m":true}}`)
		require.NoError(t, ex.processFuturesOrderTradeUpdate(t.Context(), event, asset.USDTMarginedFutures), "processFuturesOrderTradeUpdate must not error")
		payloads := relayedPayloads(ex)
		require.Len(t, payloads, 1, "the order must be relayed")
		d, ok := payloads[0].(*order.Detail)
		require.True(t, ok, "the payload must be an order")
		assert.Equal(t, -8.6, d.Fee, "Fee should be negative for a rebate, as the commission is")
	})

	t.Run("liquidation by client order ID", func(t *testing.T) {
		t.Parallel()
		// Liquidation and ADL orders can arrive as LIMIT, so their client order ID must mark them whatever the execution
		const (
			newOrder  = `"ap":"0","x":"NEW","X":"NEW","l":"0","z":"0","L":"0","n":"0","t":0,"rp":"0"`
			fill      = `"ap":"84100","x":"CALCULATED","X":"FILLED","l":"0.1","z":"0.1","L":"84100","n":"42.05","t":10200,"rp":"-190"`
			tradeFill = `"ap":"84100","x":"TRADE","X":"FILLED","l":"0.1","z":"0.1","L":"84100","n":"42.05","t":10201,"rp":"-190"`
		)
		expiry := func(status, reason string) string {
			return `"ap":"0","x":"EXPIRED","X":"` + status + `","l":"0","z":"0","L":"0","n":"0","t":0,"rp":"0","er":"` + reason + `"`
		}
		timesInForce := map[string]order.TimeInForce{
			"GTC": order.GoodTillCancel, "GTE_GTC": order.GoodTillCancel, "IOC": order.ImmediateOrCancel, "FOK": order.FillOrKill, "GTX": order.PostOnly,
			"GTD": order.GoodTillDay, "RPI": order.PostOnly,
		}
		for _, p := range []struct {
			a        asset.Item
			symbol   string
			pair     currency.Pair
			feeAsset currency.Code
		}{
			{asset.USDTMarginedFutures, "BTCUSDT", testUSDTMarginedFuturesPair, currency.USDT},
			{asset.CoinMarginedFutures, "BTCUSD_PERP", testCoinMarginedFuturesPair, currency.BTC},
		} {
			for _, tc := range []struct {
				name          string
				only          asset.Item
				clientOrderID string
				side          string
				positionSide  string
				orderType     string
				timeInForce   string
				reduceOnly    bool
				maker         bool
				quantity      string
				price         string
				stopPrice     string
				triggerPrice  string
				bidNotional   string
				askNotional   string
				event         string
				lastFilled    float64
				lastPrice     float64
				fee           float64
				tradeID       string
				status        order.Status
				executed      float64
				remaining     float64
				averagePrice  float64
				cost          float64
				exp           order.Type
			}{
				{name: "liquidation new", clientOrderID: "autoclose-1791300000000", status: order.New, remaining: 0.1, event: newOrder, exp: order.Liquidation},
				{name: "liquidation fill", clientOrderID: "autoclose-1791300000000", status: order.Filled, executed: 0.1, averagePrice: 84100, cost: 8410, event: fill, lastFilled: 0.1, fee: 42.05, tradeID: "10200", exp: order.Liquidation},
				{
					name: "reduce-only liquidation fill", only: asset.USDTMarginedFutures, clientOrderID: "autoclose-1791300000000", reduceOnly: true, exp: order.Liquidation,
					status: order.Filled, executed: 0.1, averagePrice: 84100, cost: 8410, lastFilled: 0.1, fee: 42.05, tradeID: "10200", event: fill,
				},
				{
					name: "reduce-only liquidation fill", only: asset.CoinMarginedFutures, clientOrderID: "autoclose-1791300000000", quantity: "1", reduceOnly: true, exp: order.Liquidation,
					status: order.Filled, executed: 1, averagePrice: 84100,
					lastFilled: 1, fee: 0.00000595, tradeID: "10200", event: `"ap":"84100","x":"CALCULATED","X":"FILLED","l":"1","z":"1","L":"84100","n":"0.00000595","t":10200,"rp":"-0.00002627"`,
				},
				{name: "liquidation expired unfilled", clientOrderID: "autoclose-1791300000000", quantity: "1", status: order.Expired, remaining: 1, event: expiry("EXPIRED", "2"), exp: order.Liquidation},
				{name: "auto-deleverage new", clientOrderID: "adl_autoclose", status: order.New, remaining: 0.1, event: newOrder, exp: order.Liquidation},
				{name: "auto-deleverage fill", clientOrderID: "adl_autoclose", status: order.Filled, executed: 0.1, averagePrice: 84100, cost: 8410, event: fill, lastFilled: 0.1, fee: 42.05, tradeID: "10200", exp: order.Liquidation},
				{name: "auto-deleverage trade", clientOrderID: "adl_autoclose", status: order.Filled, executed: 0.1, averagePrice: 84100, cost: 8410, event: tradeFill, lastFilled: 0.1, fee: 42.05, tradeID: "10201", exp: order.Liquidation},
				{name: "settlement new", clientOrderID: "settlement_autoclose-1791300000000", status: order.New, remaining: 0.1, event: newOrder, exp: order.Limit},
				{name: "longer auto-deleverage ID new", clientOrderID: "adl_autoclose-1", status: order.New, remaining: 0.1, event: newOrder, exp: order.Limit},
				{name: "ID ending in the auto-deleverage ID new", clientOrderID: "desk_adl_autoclose", status: order.New, remaining: 0.1, event: newOrder, exp: order.Limit},
				{
					name: "ordinary order expired by self-trade prevention", clientOrderID: "open-1791300000000", timeInForce: "GTC", quantity: "1", price: "90000",
					status: order.Expired, remaining: 1, event: expiry("EXPIRED_IN_MATCH", "1"), exp: order.Limit,
				},
				{name: "ordinary IOC order expired unfilled", clientOrderID: "open-1791300000000", quantity: "1", price: "90000", status: order.Expired, remaining: 1, event: expiry("EXPIRED", "2"), exp: order.Limit},
				{
					name: "ordinary IOC order expired by self-trade prevention", clientOrderID: "open-1791300000000", quantity: "1", price: "90000",
					status: order.Expired, remaining: 1, event: expiry("EXPIRED_IN_MATCH", "3"), exp: order.Limit,
				},
				{
					name: "ordinary reduce-only order knocked out by a higher priority one", clientOrderID: "open-1791300000000", side: "BUY", timeInForce: "GTC",
					reduceOnly: true, quantity: "1", price: "80000", status: order.Expired, remaining: 1, event: expiry("EXPIRED", "4"), exp: order.Limit,
				},
				{
					name: "ordinary order expired as its account was liquidated", clientOrderID: "open-1791300000000", timeInForce: "GTC", quantity: "1", price: "90000",
					status: order.Expired, remaining: 1, event: expiry("EXPIRED", "5"), exp: order.Limit,
				},
				{
					name: "ordinary order expired as its GTE condition went unsatisfied", clientOrderID: "open-1791300000000", timeInForce: "GTE_GTC", reduceOnly: true,
					quantity: "1", price: "90000", status: order.Expired, remaining: 1, event: expiry("EXPIRED", "6"), exp: order.Limit,
				},
				{
					name: "ordinary order expired as its symbol was delisted", clientOrderID: "open-1791300000000", timeInForce: "GTC", quantity: "1", price: "90000",
					status: order.Expired, remaining: 1, event: expiry("EXPIRED", "7"), exp: order.Limit,
				},
				{
					name: "ordinary order expired as its stop order triggered", clientOrderID: "open-1791300000000", timeInForce: "GTC", quantity: "1", price: "90000",
					status: order.Expired, remaining: 1, event: expiry("EXPIRED", "8"), exp: order.Limit,
				},
				{
					name: "ordinary stop order accepted", clientOrderID: "open-1791300000000", orderType: "STOP", timeInForce: "GTC", quantity: "1", stopPrice: "84050",
					status: order.New, remaining: 1, event: newOrder, exp: order.StopLimit,
				},
				{
					name: "ordinary take-profit order accepted", clientOrderID: "open-1791300000000", orderType: "TAKE_PROFIT", timeInForce: "GTC", quantity: "1",
					price: "84500", stopPrice: "84500", status: order.New, remaining: 1, event: newOrder, exp: order.TakeProfitLimit,
				},
				{
					name: "ordinary stop-market order accepted", clientOrderID: "open-1791300000000", orderType: "STOP_MARKET", timeInForce: "GTC", quantity: "1",
					price: "0", stopPrice: "84050", status: order.New, remaining: 1, event: newOrder, exp: order.StopMarket,
				},
				{
					name: "ordinary take-profit-market order accepted", clientOrderID: "open-1791300000000", orderType: "TAKE_PROFIT_MARKET", timeInForce: "GTC",
					quantity: "1", price: "0", stopPrice: "84500", status: order.New, remaining: 1, event: newOrder, exp: order.TakeProfitMarket,
				},
				{
					name: "ordinary take-profit order accepted with a limit below its trigger", only: asset.USDTMarginedFutures, clientOrderID: "open-1791300000000",
					orderType: "TAKE_PROFIT", timeInForce: "GTC", quantity: "1", price: "84480", stopPrice: "84500", status: order.New, remaining: 1, event: newOrder,
					exp: order.TakeProfitLimit,
				},
				{
					name: "ordinary trailing stop order accepted without reduce-only", only: asset.USDTMarginedFutures, clientOrderID: "TEST", positionSide: "LONG",
					orderType: "TRAILING_STOP_MARKET", timeInForce: "GTC", quantity: "0.001", price: "0", stopPrice: "7103.04", triggerPrice: "7476.89",
					status: order.New, remaining: 0.001, exp: order.TrailingStop,
					event: newOrder + `,"AP":"7476.89","cr":"5.0","V":"EXPIRE_TAKER","pm":"OPPONENT","gtd":0,"er":"0"`,
				},
				{
					name: "ordinary IOC order partially filled", only: asset.USDTMarginedFutures, clientOrderID: "open-1791300000000", timeInForce: "IOC", quantity: "0.3",
					status: order.PartiallyFilled, executed: 0.1, remaining: 0.2, averagePrice: 84100, cost: 8410, lastFilled: 0.1, fee: 4.205, tradeID: "10223", exp: order.Limit,
					event: `"ap":"84100","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"84100","n":"4.205","t":10223,"rp":"0","er":"0"`,
				},
				{
					name: "ordinary market order expired unfilled", clientOrderID: "open-1791300000000", orderType: "MARKET", timeInForce: "GTC", quantity: "1", price: "0",
					status: order.Expired, remaining: 1, event: expiry("EXPIRED", "9"), exp: order.Market,
				},
				{
					name: "ordinary FOK order expired unfilled", only: asset.CoinMarginedFutures, clientOrderID: "open-1791300000000", timeInForce: "FOK", quantity: "1",
					price: "90000", status: order.Expired, remaining: 1, event: expiry("EXPIRED", "10"), exp: order.Limit,
				},
				{
					name: "ordinary post-only order expired by its post-only check", only: asset.CoinMarginedFutures, clientOrderID: "open-1791300000000", side: "BUY",
					timeInForce: "GTX", quantity: "1", price: "90000", status: order.Expired, remaining: 1, event: expiry("EXPIRED", "11"), exp: order.Limit,
				},
				{name: "upper-case liquidation ID new", only: asset.USDTMarginedFutures, clientOrderID: "AUTOCLOSE-1596107620040000020", status: order.New, remaining: 0.1, event: newOrder, exp: order.Limit},
				{name: "upper-case liquidation ID new", only: asset.CoinMarginedFutures, clientOrderID: "AUTOCLOSE-1596542005017000006", quantity: "2", status: order.New, remaining: 2, event: newOrder, exp: order.Limit},
				{
					name: "liquidation partial fill of a short position in Hedge Mode", only: asset.USDTMarginedFutures, clientOrderID: "autoclose-1596107620040000020",
					side: "BUY", positionSide: "SHORT", quantity: "0.1", price: "84200", exp: order.Liquidation,
					status: order.PartiallyFilled, executed: 0.05, remaining: 0.05, averagePrice: 84100, cost: 4205,
					lastFilled: 0.05, fee: 21.025, tradeID: "10202", event: `"ap":"84100","x":"CALCULATED","X":"PARTIALLY_FILLED","l":"0.05","z":"0.05","L":"84100","n":"21.025","t":10202,"rp":"-190"`,
				},
				{
					name: "liquidation partial fill of a short position in Hedge Mode", only: asset.CoinMarginedFutures, clientOrderID: "autoclose-1596542005017000006",
					side: "BUY", positionSide: "SHORT", quantity: "2", price: "84200", exp: order.Liquidation,
					status: order.PartiallyFilled, executed: 1, remaining: 1, averagePrice: 84100,
					lastFilled: 1, fee: 0.00000595, tradeID: "10202", event: `"ap":"84100","x":"CALCULATED","X":"PARTIALLY_FILLED","l":"1","z":"1","L":"84100","n":"0.00000595","t":10202,"rp":"-0.00005627"`,
				},
				{
					name: "liquidation final fill of a short position in Hedge Mode", only: asset.USDTMarginedFutures, clientOrderID: "autoclose-1596107620040000020",
					side: "BUY", positionSide: "SHORT", quantity: "0.1", price: "84200", lastPrice: 84150, exp: order.Liquidation,
					status: order.Filled, executed: 0.1, averagePrice: 84125, cost: 8412.5,
					lastFilled: 0.05, fee: 21.0375, tradeID: "10212", event: `"ap":"84125","x":"CALCULATED","X":"FILLED","l":"0.05","z":"0.1","L":"84150","n":"21.0375","t":10212,"rp":"-192.5"`,
				},
				{
					name: "liquidation final fill of a short position in Hedge Mode", only: asset.CoinMarginedFutures, clientOrderID: "autoclose-1596542005017000006",
					side: "BUY", positionSide: "SHORT", quantity: "2", price: "84200", lastPrice: 84150, exp: order.Liquidation,
					status: order.Filled, executed: 2, averagePrice: 84125,
					lastFilled: 1, fee: 0.00000594, tradeID: "10212", event: `"ap":"84125","x":"CALCULATED","X":"FILLED","l":"1","z":"2","L":"84150","n":"0.00000594","t":10212,"rp":"-0.00005698"`,
				},
				{
					name: "liquidation expired after a partial fill", clientOrderID: "autoclose-1791300000000", quantity: "2", exp: order.Liquidation,
					status: order.Expired, executed: 1, remaining: 1, averagePrice: 84100, cost: 84100,
					event: `"ap":"84100","x":"EXPIRED","X":"EXPIRED","l":"0","z":"1","L":"0","n":"0","t":0,"rp":"0","er":"2"`,
				},
				{
					name: "ordinary order amended before a fill", clientOrderID: "open-1791300000000", timeInForce: "GTC", quantity: "2", status: order.New, remaining: 2,
					exp: order.Limit, event: `"ap":"0","x":"AMENDMENT","X":"NEW","M":"44444","l":"0","z":"0","L":"0","n":"0","t":0,"rp":"0"`,
				},
				{
					name: "ordinary reduce-only order amended before a fill", clientOrderID: "close-1791300000000", timeInForce: "GTC", reduceOnly: true, quantity: "2",
					status: order.New, remaining: 2, exp: order.Limit,
					event: `"ap":"0","x":"AMENDMENT","X":"NEW","M":"44444","l":"0","z":"0","L":"0","n":"0","t":0,"rp":"0"`,
				},
				{
					name: "ordinary good-till-date order filled", only: asset.USDTMarginedFutures, clientOrderID: "open-1791300000000", timeInForce: "GTD",
					quantity: "0.1", price: "84100", status: order.Filled, executed: 0.1, averagePrice: 84100, cost: 8410, lastFilled: 0.1, fee: 3.364, tradeID: "10222", exp: order.Limit,
					event: `"ap":"84100","x":"TRADE","X":"FILLED","l":"0.1","z":"0.1","L":"84100","n":"3.364","t":10222,"rp":"0","gtd":1791303600000`,
				},
				{
					name: "ordinary order amended after a partial fill", clientOrderID: "open-1791300000000", timeInForce: "GTC", quantity: "2", status: order.PartiallyFilled,
					executed: 1, remaining: 1, averagePrice: 84100, cost: 84100, exp: order.Limit,
					event: `"ap":"84100","x":"AMENDMENT","X":"PARTIALLY_FILLED","l":"0","z":"1","L":"0","n":"0","t":0,"rp":"0"`,
				},
				{
					name: "ordinary order cancelled before a fill", clientOrderID: "open-1791300000000", timeInForce: "GTC", quantity: "2", status: order.Cancelled, remaining: 2, exp: order.Limit,
					event: `"ap":"0","x":"CANCELED","X":"CANCELED","l":"0","z":"0","L":"0","n":"0","t":0,"rp":"0"`,
				},
				{
					name: "ordinary order cancelled after a partial fill", clientOrderID: "open-1791300000000", timeInForce: "GTC", quantity: "2", status: order.Cancelled,
					executed: 1, remaining: 1, averagePrice: 84100, cost: 84100, exp: order.Limit,
					event: `"ap":"84100","x":"CANCELED","X":"CANCELED","l":"0","z":"1","L":"0","n":"0","t":0,"rp":"0"`,
				},
				{
					name: "ordinary market order expired after a partial fill", clientOrderID: "open-1791300000000", orderType: "MARKET", timeInForce: "GTC",
					quantity: "2", price: "0", status: order.Expired, executed: 1, remaining: 1, averagePrice: 84100, cost: 84100, exp: order.Market,
					event: `"ap":"84100","x":"EXPIRED","X":"EXPIRED","l":"0","z":"1","L":"0","n":"0","t":0,"rp":"0","er":"9"`,
				},
				{
					name: "ordinary order expired by self-trade prevention after a partial fill", clientOrderID: "open-1791300000000", timeInForce: "GTC", quantity: "2",
					status: order.Expired, executed: 1, remaining: 1, averagePrice: 84100, cost: 84100, exp: order.Limit,
					event: `"ap":"84100","x":"EXPIRED","X":"EXPIRED_IN_MATCH","l":"0","z":"1","L":"0","n":"0","t":0,"rp":"0","er":"1"`,
				},
				// Each order's first fill, 0.1 on USDⓈ-M and 1 on COIN-M, sold at 84250, so a later fill taken from the order's limit,
				// average price or cumulative quantity differs from the update's own
				{
					name: "ordinary second fill above the limit price", only: asset.USDTMarginedFutures, clientOrderID: "open-1791300000000", timeInForce: "GTC", quantity: "0.3",
					status: order.PartiallyFilled, executed: 0.2, remaining: 0.1, averagePrice: 84175, cost: 16835, exp: order.Limit,
					lastFilled: 0.1, fee: 4.205, tradeID: "10215", event: `"ap":"84175","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"84100","n":"4.205","t":10215,"rp":"0"`,
				},
				{
					name: "ordinary second fill above the limit price", only: asset.CoinMarginedFutures, clientOrderID: "open-1791300000000", timeInForce: "GTC", quantity: "3",
					status: order.PartiallyFilled, executed: 2, remaining: 1, averagePrice: 84175, exp: order.Limit,
					lastFilled: 1, fee: 0.00000059, tradeID: "10220", event: `"ap":"84175","x":"TRADE","X":"PARTIALLY_FILLED","l":"1","z":"2","L":"84100","n":"0.00000059","t":10220,"rp":"0"`,
				},
				{
					name: "ordinary final fill above the limit price", only: asset.USDTMarginedFutures, clientOrderID: "open-1791300000000", timeInForce: "GTC", quantity: "0.3",
					status: order.Filled, executed: 0.3, averagePrice: 84150, cost: 25245, exp: order.Limit,
					lastFilled: 0.2, fee: 8.41, tradeID: "10213", event: `"ap":"84150","x":"TRADE","X":"FILLED","l":"0.2","z":"0.3","L":"84100","n":"8.41","t":10213,"rp":"0"`,
				},
				{
					name: "ordinary final fill of an immediate-or-cancel order", only: asset.USDTMarginedFutures, clientOrderID: "open-1791300000000", timeInForce: "IOC",
					quantity: "0.3", status: order.Filled, executed: 0.3, averagePrice: 84150, cost: 25245, exp: order.Limit,
					lastFilled: 0.2, fee: 8.41, tradeID: "10216", event: `"ap":"84150","x":"TRADE","X":"FILLED","l":"0.2","z":"0.3","L":"84100","n":"8.41","t":10216,"rp":"0"`,
				},
				{
					name: "ordinary final fill of a fill-or-kill order", only: asset.USDTMarginedFutures, clientOrderID: "open-1791300000000", timeInForce: "FOK", quantity: "0.3",
					status: order.Filled, executed: 0.3, averagePrice: 84150, cost: 25245, exp: order.Limit,
					lastFilled: 0.2, fee: 8.41, tradeID: "10217", event: `"ap":"84150","x":"TRADE","X":"FILLED","l":"0.2","z":"0.3","L":"84100","n":"8.41","t":10217,"rp":"0"`,
				},
				{
					name: "ordinary market order filled in parts", only: asset.USDTMarginedFutures, clientOrderID: "open-1791300000000", orderType: "MARKET", timeInForce: "GTC",
					quantity: "0.3", price: "0", status: order.Filled, executed: 0.3, averagePrice: 84150, cost: 25245, exp: order.Market,
					lastFilled: 0.2, fee: 8.41, tradeID: "10214", event: `"ap":"84150","x":"TRADE","X":"FILLED","l":"0.2","z":"0.3","L":"84100","n":"8.41","t":10214,"rp":"0"`,
				},
				{
					name: "ordinary second fill of a market order", only: asset.USDTMarginedFutures, clientOrderID: "open-1791300000000", orderType: "MARKET", timeInForce: "GTC",
					quantity: "0.3", price: "0", status: order.PartiallyFilled, executed: 0.2, remaining: 0.1, averagePrice: 84175, cost: 16835, exp: order.Market,
					lastFilled: 0.1, fee: 4.205, tradeID: "10218", event: `"ap":"84175","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"84100","n":"4.205","t":10218,"rp":"0"`,
				},
				{
					name: "ordinary fill realising a loss", only: asset.USDTMarginedFutures, clientOrderID: "close-1791300000000", exp: order.Limit,
					status: order.Filled, executed: 0.1, averagePrice: 84100, cost: 8410,
					lastFilled: 0.1, fee: 4.205, tradeID: "10205", event: `"ap":"84100","x":"TRADE","X":"FILLED","l":"0.1","z":"0.1","L":"84100","n":"4.205","t":10205,"rp":"-190","er":"0"`,
				},
				{
					name: "ordinary fill realising a loss", only: asset.CoinMarginedFutures, clientOrderID: "close-1791300000000", quantity: "1", exp: order.Limit,
					status: order.Filled, executed: 1, averagePrice: 84100,
					lastFilled: 1, fee: 0.00000059, tradeID: "10205", event: `"ap":"84100","x":"TRADE","X":"FILLED","l":"1","z":"1","L":"84100","n":"0.00000059","t":10205,"rp":"-0.00002627","er":"0"`,
				},
				{
					name: "ordinary reduce-only fill realising a loss", only: asset.USDTMarginedFutures, clientOrderID: "close-1791300000000", reduceOnly: true, exp: order.Limit,
					status: order.Filled, executed: 0.1, averagePrice: 84100, cost: 8410,
					lastFilled: 0.1, fee: 4.205, tradeID: "10213", event: `"ap":"84100","x":"TRADE","X":"FILLED","l":"0.1","z":"0.1","L":"84100","n":"4.205","t":10213,"rp":"-190","er":"0"`,
				},
				{
					name: "ordinary reduce-only fill realising a loss", only: asset.CoinMarginedFutures, clientOrderID: "close-1791300000000", quantity: "1", reduceOnly: true, exp: order.Limit,
					status: order.Filled, executed: 1, averagePrice: 84100,
					lastFilled: 1, fee: 0.00000059, tradeID: "10213", event: `"ap":"84100","x":"TRADE","X":"FILLED","l":"1","z":"1","L":"84100","n":"0.00000059","t":10213,"rp":"-0.00002627","er":"0"`,
				},
				{
					name: "ordinary reduce-only fill realising a profit", only: asset.USDTMarginedFutures, clientOrderID: "close-1791300000000", reduceOnly: true, exp: order.Limit,
					status: order.Filled, executed: 0.1, averagePrice: 84100, cost: 8410,
					lastFilled: 0.1, fee: 4.205, tradeID: "10208", event: `"ap":"84100","x":"TRADE","X":"FILLED","l":"0.1","z":"0.1","L":"84100","n":"4.205","t":10208,"rp":"190","er":"0"`,
				},
				{
					name: "ordinary reduce-only fill realising a profit", only: asset.CoinMarginedFutures, clientOrderID: "close-1791300000000", quantity: "1", reduceOnly: true, exp: order.Limit,
					status: order.Filled, executed: 1, averagePrice: 84100,
					lastFilled: 1, fee: 0.00000059, tradeID: "10208", event: `"ap":"84100","x":"TRADE","X":"FILLED","l":"1","z":"1","L":"84100","n":"0.00000059","t":10208,"rp":"0.00002748","er":"0"`,
				},
				{
					name: "ordinary buy closing a short position in Hedge Mode", only: asset.USDTMarginedFutures, clientOrderID: "close-1791300000000",
					side: "BUY", positionSide: "SHORT", price: "84200", exp: order.Limit,
					status: order.Filled, executed: 0.1, averagePrice: 84100, cost: 8410,
					lastFilled: 0.1, fee: 4.205, tradeID: "10209", event: `"ap":"84100","x":"TRADE","X":"FILLED","l":"0.1","z":"0.1","L":"84100","n":"4.205","t":10209,"rp":"190","er":"0"`,
				},
				{
					name: "ordinary buy closing a short position in Hedge Mode", only: asset.CoinMarginedFutures, clientOrderID: "close-1791300000000",
					side: "BUY", positionSide: "SHORT", quantity: "1", price: "84200", exp: order.Limit,
					status: order.Filled, executed: 1, averagePrice: 84100,
					lastFilled: 1, fee: 0.00000059, tradeID: "10209", event: `"ap":"84100","x":"TRADE","X":"FILLED","l":"1","z":"1","L":"84100","n":"0.00000059","t":10209,"rp":"0.00002748","er":"0"`,
				},
				{
					name: "ordinary maker fill with no commission", only: asset.USDTMarginedFutures, clientOrderID: "open-1791300000000", timeInForce: "GTC", maker: true,
					price: "84100", exp: order.Limit,
					status: order.Filled, executed: 0.1, averagePrice: 84100, cost: 8410,
					lastFilled: 0.1, fee: 0, tradeID: "10206", event: `"ap":"84100","x":"TRADE","X":"FILLED","l":"0.1","z":"0.1","L":"84100","n":"0","t":10206,"rp":"0","er":"0"`,
				},
				{
					name: "ordinary maker fill with no commission", only: asset.CoinMarginedFutures, clientOrderID: "open-1791300000000", timeInForce: "GTC", maker: true,
					quantity: "1", price: "84100", exp: order.Limit,
					status: order.Filled, executed: 1, averagePrice: 84100,
					lastFilled: 1, fee: 0, tradeID: "10206", event: `"ap":"84100","x":"TRADE","X":"FILLED","l":"1","z":"1","L":"84100","n":"0","t":10206,"rp":"0","er":"0"`,
				},
				{
					name: "ordinary maker fill after an earlier taker fill", only: asset.USDTMarginedFutures, clientOrderID: "open-1791300000000", timeInForce: "GTC",
					maker: true, quantity: "0.3", price: "84100", status: order.Filled, executed: 0.3, averagePrice: 84150, cost: 25245, exp: order.Limit,
					lastFilled: 0.2, fee: 3.364, tradeID: "10219", event: `"ap":"84150","x":"TRADE","X":"FILLED","l":"0.2","z":"0.3","L":"84100","n":"3.364","t":10219,"rp":"0"`,
				},
				// Auto-deleveraging closes a profitable position at the liquidated order's bankruptcy price, charging no fee
				{
					name: "auto-deleverage fill realising a profit", only: asset.USDTMarginedFutures, clientOrderID: "adl_autoclose", price: "84100", exp: order.Liquidation,
					status: order.Filled, executed: 0.1, averagePrice: 84100, cost: 8410,
					lastFilled: 0.1, fee: 0, tradeID: "10203", event: `"ap":"84100","x":"CALCULATED","X":"FILLED","l":"0.1","z":"0.1","L":"84100","n":"0","t":10203,"rp":"190","er":"0"`,
				},
				{
					name: "auto-deleverage fill realising a profit", only: asset.CoinMarginedFutures, clientOrderID: "adl_autoclose", quantity: "1", price: "84100", exp: order.Liquidation,
					status: order.Filled, executed: 1, averagePrice: 84100,
					lastFilled: 1, fee: 0, tradeID: "10203", event: `"ap":"84100","x":"CALCULATED","X":"FILLED","l":"1","z":"1","L":"84100","n":"0","t":10203,"rp":"0.00002748","er":"0"`,
				},
				{
					name: "auto-deleverage trade realising a profit", only: asset.USDTMarginedFutures, clientOrderID: "adl_autoclose", price: "84100", exp: order.Liquidation,
					status: order.Filled, executed: 0.1, averagePrice: 84100, cost: 8410,
					lastFilled: 0.1, fee: 0, tradeID: "10204", event: `"ap":"84100","x":"TRADE","X":"FILLED","l":"0.1","z":"0.1","L":"84100","n":"0","t":10204,"rp":"190","er":"0"`,
				},
				{
					name: "auto-deleverage trade realising a profit", only: asset.CoinMarginedFutures, clientOrderID: "adl_autoclose", quantity: "1", price: "84100", exp: order.Liquidation,
					status: order.Filled, executed: 1, averagePrice: 84100,
					lastFilled: 1, fee: 0, tradeID: "10204", event: `"ap":"84100","x":"TRADE","X":"FILLED","l":"1","z":"1","L":"84100","n":"0","t":10204,"rp":"0.00002748","er":"0"`,
				},
				{
					name: "reduce-only auto-deleverage trade realising a profit", only: asset.USDTMarginedFutures, clientOrderID: "adl_autoclose", reduceOnly: true,
					price: "84100", exp: order.Liquidation,
					status: order.Filled, executed: 0.1, averagePrice: 84100, cost: 8410,
					lastFilled: 0.1, fee: 0, tradeID: "10207", event: `"ap":"84100","x":"TRADE","X":"FILLED","l":"0.1","z":"0.1","L":"84100","n":"0","t":10207,"rp":"190","er":"0"`,
				},
				{
					name: "reduce-only auto-deleverage trade realising a profit", only: asset.CoinMarginedFutures, clientOrderID: "adl_autoclose", reduceOnly: true,
					quantity: "1", price: "84100", exp: order.Liquidation,
					status: order.Filled, executed: 1, averagePrice: 84100,
					lastFilled: 1, fee: 0, tradeID: "10207", event: `"ap":"84100","x":"TRADE","X":"FILLED","l":"1","z":"1","L":"84100","n":"0","t":10207,"rp":"0.00002748","er":"0"`,
				},
				{
					name: "queued price with good till cancel",
					only: asset.USDTMarginedFutures, clientOrderID: "queued", side: "BUY", timeInForce: "GTC", quantity: "0.1", price: "84000",
					status: order.New, remaining: 0.1, event: newOrder + `,"pm":"QUEUE"`, exp: order.Limit,
				},
				{
					name: "new trailing stop with ask notional",
					only: asset.USDTMarginedFutures, clientOrderID: "TEST", positionSide: "LONG",
					orderType: "TRAILING_STOP_MARKET", timeInForce: "GTC", quantity: "0.001", price: "0", stopPrice: "7103.04", triggerPrice: "7476.89",
					askNotional: "9.91", status: order.New, remaining: 0.001, cost: 0, exp: order.TrailingStop,
					event: newOrder + `,"AP":"7476.89","cr":"5.0","V":"EXPIRE_TAKER","pm":"OPPONENT","gtd":0,"er":"0"`,
				},
				{
					name: "live order with good till date",
					only: asset.USDTMarginedFutures, clientOrderID: "live-gtd", side: "BUY", timeInForce: "GTD",
					quantity: "0.1", price: "84100", status: order.New, remaining: 0.1, exp: order.Limit,
					event: newOrder + `,"gtd":1791303600000`,
				},
				{
					name: "good till date order cancelled before its deadline",
					only: asset.USDTMarginedFutures, clientOrderID: "cancel-gtd", side: "BUY", timeInForce: "GTD", quantity: "0.1", price: "84100",
					status: order.Cancelled, remaining: 0.1, exp: order.Limit,
					event: `"ap":"0","x":"CANCELED","X":"CANCELED","l":"0","z":"0","L":"0","n":"0","t":0,"rp":"0","V":"EXPIRE_MAKER","pm":"NONE","gtd":1791303600000,"er":"0"`,
				},
				{
					name: "queued price with good till date",
					only: asset.USDTMarginedFutures, clientOrderID: "queued-gtd", side: "BUY", timeInForce: "GTD", quantity: "0.1", price: "84000",
					status: order.New, remaining: 0.1, exp: order.Limit,
					event: newOrder + `,"V":"EXPIRE_MAKER","pm":"QUEUE","gtd":1791303600000,"er":"0"`,
				},
				{
					name: "new buy with bid notional",
					only: asset.USDTMarginedFutures, clientOrderID: "bid-notional", side: "BUY", timeInForce: "GTC", quantity: "0.1", price: "84000",
					bidNotional: "8400", status: order.New, remaining: 0.1, exp: order.Limit,
					event: newOrder + `,"V":"EXPIRE_MAKER","pm":"NONE","gtd":0,"er":"0"`,
				},
				{
					name: "good till date with queue 5 price match",
					only: asset.USDTMarginedFutures, clientOrderID: "match-queue-5", side: "BUY", timeInForce: "GTD", quantity: "0.1", price: "84000",
					status: order.New, remaining: 0.1, exp: order.Limit,
					event: newOrder + `,"V":"EXPIRE_MAKER","pm":"QUEUE_5","gtd":1791303600000,"er":"0"`,
				},
				{
					name: "good till date with queue 10 price match",
					only: asset.USDTMarginedFutures, clientOrderID: "match-queue-10", side: "BUY", timeInForce: "GTD", quantity: "0.1", price: "84000",
					status: order.New, remaining: 0.1, exp: order.Limit,
					event: newOrder + `,"V":"EXPIRE_MAKER","pm":"QUEUE_10","gtd":1791303600000,"er":"0"`,
				},
				{
					name: "good till date with queue 20 price match",
					only: asset.USDTMarginedFutures, clientOrderID: "match-queue-20", side: "BUY", timeInForce: "GTD", quantity: "0.1", price: "84000",
					status: order.New, remaining: 0.1, exp: order.Limit,
					event: newOrder + `,"V":"EXPIRE_MAKER","pm":"QUEUE_20","gtd":1791303600000,"er":"0"`,
				},
				{
					name: "good till date with opponent 5 price match",
					only: asset.USDTMarginedFutures, clientOrderID: "match-opponent-5", side: "BUY", timeInForce: "GTD", quantity: "0.1", price: "84000",
					status: order.New, remaining: 0.1, exp: order.Limit,
					event: newOrder + `,"V":"EXPIRE_MAKER","pm":"OPPONENT_5","gtd":1791303600000,"er":"0"`,
				},
				{
					name: "good till date with opponent 10 price match",
					only: asset.USDTMarginedFutures, clientOrderID: "match-opponent-10", side: "BUY", timeInForce: "GTD", quantity: "0.1", price: "84000",
					status: order.New, remaining: 0.1, exp: order.Limit,
					event: newOrder + `,"V":"EXPIRE_MAKER","pm":"OPPONENT_10","gtd":1791303600000,"er":"0"`,
				},
				{
					name: "good till date with opponent 20 price match",
					only: asset.USDTMarginedFutures, clientOrderID: "match-opponent-20", side: "BUY", timeInForce: "GTD", quantity: "0.1", price: "84000",
					status: order.New, remaining: 0.1, exp: order.Limit,
					event: newOrder + `,"V":"EXPIRE_MAKER","pm":"OPPONENT_20","gtd":1791303600000,"er":"0"`,
				},
				{
					name: "partial fill before the good till date",
					only: asset.USDTMarginedFutures, clientOrderID: "partial-gtd", side: "BUY", timeInForce: "GTD", quantity: "0.3", price: "84200",
					status: order.PartiallyFilled, executed: 0.1, remaining: 0.2, averagePrice: 84100, cost: 8410, lastFilled: 0.1, fee: 3.364, tradeID: "10230", exp: order.Limit,
					event: `"ap":"84100","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"84100","n":"3.364","t":10230,"rp":"0","V":"EXPIRE_MAKER","pm":"NONE","gtd":1791303600000,"er":"0"`,
				},
				{
					name: "good till date limit amended after a fill",
					only: asset.USDTMarginedFutures, clientOrderID: "amend-gtd", side: "BUY", timeInForce: "GTD", quantity: "0.2", price: "84000",
					status: order.PartiallyFilled, executed: 0.1, remaining: 0.1, averagePrice: 84100, cost: 8410, exp: order.Limit,
					event: `"ap":"84100","x":"AMENDMENT","X":"PARTIALLY_FILLED","M":"44444","l":"0","z":"0.1","L":"0","n":"0","t":0,"rp":"0","V":"EXPIRE_MAKER","pm":"NONE","gtd":1791303600000,"er":"0"`,
				},
				{
					name: "self-trade prevention expires a limit before its good till date",
					only: asset.USDTMarginedFutures, clientOrderID: "stp-gtd", side: "BUY", timeInForce: "GTD", quantity: "0.1", price: "84000",
					status: order.Expired, remaining: 0.1, exp: order.Limit,
					event: expiry("EXPIRED_IN_MATCH", "1") + `,"V":"EXPIRE_TAKER","pm":"NONE","gtd":1791303600000`,
				},
				{
					name: "account liquidation expires a limit before its good till date",
					only: asset.USDTMarginedFutures, clientOrderID: "liquidation-gtd", side: "BUY", timeInForce: "GTD", quantity: "0.1", price: "84000",
					status: order.Expired, remaining: 0.1, exp: order.Limit,
					event: expiry("EXPIRED", "5") + `,"V":"EXPIRE_TAKER","pm":"NONE","gtd":1791303600000`,
				},
				{
					name: "retail price improvement buy accepted without a deadline",
					only: asset.USDTMarginedFutures, clientOrderID: "limit-rpi", side: "BUY", timeInForce: "RPI", quantity: "0.1", price: "84000",
					status: order.New, remaining: 0.1, exp: order.Limit,
					event: newOrder + `,"V":"EXPIRE_MAKER","pm":"NONE","gtd":0,"er":"0"`,
				},
				{
					name: "post-only buy accepted without a deadline",
					only: asset.USDTMarginedFutures, clientOrderID: "limit-gtx", side: "BUY", timeInForce: "GTX", quantity: "0.1", price: "84000",
					status: order.New, remaining: 0.1, exp: order.Limit,
					event: newOrder + `,"V":"EXPIRE_MAKER","pm":"NONE","gtd":0,"er":"0"`,
				},
				{
					name: "maker fill of a queue-priced buy",
					only: asset.USDTMarginedFutures, clientOrderID: "queued-fill", side: "BUY", timeInForce: "GTC", quantity: "0.3", price: "84000", maker: true,
					status: order.PartiallyFilled, executed: 0.1, remaining: 0.2, averagePrice: 84000, cost: 8400, exp: order.Limit,
					lastFilled: 0.1, lastPrice: 84000, fee: 1.68, tradeID: "10231",
					event: `"ap":"84000","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"84000","n":"1.68","t":10231,"rp":"0","V":"EXPIRE_MAKER","pm":"QUEUE","gtd":0,"er":"0"`,
				},
				{
					name: "taker fill of an opponent-priced buy",
					only: asset.USDTMarginedFutures, clientOrderID: "opponent-fill", side: "BUY", timeInForce: "GTC", quantity: "0.1", price: "84100",
					status: order.Filled, executed: 0.1, averagePrice: 84100, cost: 8410, exp: order.Limit,
					lastFilled: 0.1, fee: 3.364, tradeID: "10232",
					event: `"ap":"84100","x":"TRADE","X":"FILLED","l":"0.1","z":"0.1","L":"84100","n":"3.364","t":10232,"rp":"0","V":"EXPIRE_MAKER","pm":"OPPONENT","gtd":0,"er":"0"`,
				},
			} {
				if tc.only != asset.Empty && tc.only != p.a {
					continue
				}
				t.Run(p.a.String()+" "+tc.name, func(t *testing.T) {
					t.Parallel()
					ex := newDerivativesTestExchange(t)
					orderType := cmp.Or(tc.orderType, "LIMIT")
					frame := fmt.Appendf(nil, `{"stream":%q,"data":{"e":"ORDER_TRADE_UPDATE","E":1791300000001,"T":1791300000000,"o":{"s":%q,"c":%q,"S":%q,"o":%q,"f":%q,"q":%q,"p":%q,"sp":%q,%s,"i":8886780,"N":%q,"T":1791300000000,"b":%q,"a":%q,"m":%t,"R":%t,"wt":"CONTRACT_PRICE","ot":%q,"ps":%q,"cp":false,"pP":false}}}`,
						testListenKey, p.symbol, tc.clientOrderID, cmp.Or(tc.side, "SELL"), orderType, cmp.Or(tc.timeInForce, "IOC"), cmp.Or(tc.quantity, "0.1"), cmp.Or(tc.price, "84000"), cmp.Or(tc.stopPrice, "0"), tc.event, p.feeAsset, cmp.Or(tc.bidNotional, "0"), cmp.Or(tc.askNotional, "0"), tc.maker, tc.reduceOnly,
						orderType, cmp.Or(tc.positionSide, "BOTH"))
					require.NoError(t, ex.handleFuturesUserData(t.Context(), nil, frame, p.a), "handleFuturesUserData must not error")
					payloads := relayedPayloads(ex)
					require.Len(t, payloads, 1, "the update must relay one order")
					d, ok := payloads[0].(*order.Detail)
					require.True(t, ok, "the update must relay an order detail")
					sent := make(map[string]float64, 3)
					for _, f := range []struct{ name, value string }{
						{"price", cmp.Or(tc.price, "84000")},
						{"quantity", cmp.Or(tc.quantity, "0.1")},
						{"trigger price", cmp.Or(tc.triggerPrice, tc.stopPrice, "0")},
					} {
						v, err := strconv.ParseFloat(f.value, 64)
						require.NoErrorf(t, err, "the frame's %s must parse", f.name)
						sent[f.name] = v
					}
					side := order.Sell
					if tc.side == "BUY" {
						side = order.Buy
					}
					updated := time.UnixMilli(1791300000000)
					exp := &order.Detail{
						TimeInForce:          timesInForce[cmp.Or(tc.timeInForce, "IOC")],
						ReduceOnly:           tc.reduceOnly,
						Price:                sent["price"],
						Amount:               sent["quantity"],
						TriggerPrice:         sent["trigger price"],
						AverageExecutedPrice: tc.averagePrice,
						ExecutedAmount:       tc.executed,
						RemainingAmount:      tc.remaining,
						FeeAsset:             p.feeAsset,
						Exchange:             ex.Name,
						OrderID:              "8886780",
						ClientOrderID:        tc.clientOrderID,
						Type:                 tc.exp,
						Side:                 side,
						Status:               tc.status,
						AssetType:            p.a,
						Date:                 updated,
						LastUpdated:          updated,
						Pair:                 p.pair,
					}
					if p.a == asset.USDTMarginedFutures {
						exp.Cost, exp.CostAsset = tc.cost, currency.USDT
					}
					if tc.status.IsInactive() {
						exp.CloseTime = updated
					}
					if tc.lastFilled != 0 {
						exp.Fee = tc.fee
						exp.Trades = []order.TradeHistory{{
							Price:     cmp.Or(tc.lastPrice, 84100),
							Amount:    tc.lastFilled,
							Fee:       tc.fee,
							Exchange:  ex.Name,
							TID:       tc.tradeID,
							Type:      tc.exp,
							Side:      side,
							Timestamp: updated,
							IsMaker:   tc.maker,
							FeeAsset:  p.feeAsset.String(),
						}}
					}
					assert.Equal(t, exp, d, "the update should relay its order with its own fill, a liquidation decided by the client order ID alone")
				})
			}
		}
	})

	t.Run("relays each kind of update for each kind of order", func(t *testing.T) {
		t.Parallel()
		// Each order is for 4 with a limit of 84000 where it has one. Takers fill buys below the limit and sells above it,
		// best price first, and at the limit, where makers fill. Each kind of order sends its own price match mode,
		// self-trade prevention mode, position side, working type and close-all and price protection flags, none of which
		// the relayed order has a place for
		const (
			takes = 1 << iota
			rests
			waits
			triggers
			expires
			expiresAfterFill
			prevents
			limited
			improves
			reduces
			lapses
		)
		type update struct {
			name, event, reason string
			needs               int
			maker               bool
			exp                 order.Detail
		}
		const (
			noFill = `"l":"0","L":"0","n":"0","t":0,"rp":"0"`
			// The expiry reasons the kind of order gives its own expiry and its expiry by self-trade prevention
			ownExpiry  = "own"
			prevention = "prevention"
		)
		accepted := update{name: "accepted", event: `"ap":"0","x":"NEW","X":"NEW","z":"0",` + noFill, exp: order.Detail{RemainingAmount: 4, Status: order.New}}
		shared := []update{
			{
				name: "taker fill at the limit", needs: takes | limited,
				event: `"ap":"84000","x":"TRADE","X":"PARTIALLY_FILLED","l":"1","z":"1","L":"84000","n":"33.6","t":707,"rp":"0"`,
				exp: order.Detail{
					AverageExecutedPrice: 84000, ExecutedAmount: 1, RemainingAmount: 3, Cost: 84000, Status: order.PartiallyFilled,
					Trades: []order.TradeHistory{{Price: 84000, Amount: 1, Fee: 33.6, TID: "707"}},
				},
			},
			{
				name: "first maker fill", needs: rests, maker: true,
				event: `"ap":"84000","x":"TRADE","X":"PARTIALLY_FILLED","l":"1","z":"1","L":"84000","n":"16.8","t":704,"rp":"0"`,
				exp: order.Detail{
					AverageExecutedPrice: 84000, ExecutedAmount: 1, RemainingAmount: 3, Cost: 84000, Status: order.PartiallyFilled,
					Trades: []order.TradeHistory{{Price: 84000, Amount: 1, Fee: 16.8, TID: "704"}},
				},
			},
			{
				name: "later maker fill", needs: rests, maker: true,
				event: `"ap":"84000","x":"TRADE","X":"PARTIALLY_FILLED","l":"1","z":"2","L":"84000","n":"16.8","t":705,"rp":"0"`,
				exp: order.Detail{
					AverageExecutedPrice: 84000, ExecutedAmount: 2, RemainingAmount: 2, Cost: 168000, Status: order.PartiallyFilled,
					Trades: []order.TradeHistory{{Price: 84000, Amount: 1, Fee: 16.8, TID: "705"}},
				},
			},
			{
				name: "final maker fill", needs: rests, maker: true,
				event: `"ap":"84000","x":"TRADE","X":"FILLED","l":"2","z":"4","L":"84000","n":"33.6","t":706,"rp":"0"`,
				exp: order.Detail{
					AverageExecutedPrice: 84000, ExecutedAmount: 4, Cost: 336000, Status: order.Filled,
					Trades: []order.TradeHistory{{Price: 84000, Amount: 2, Fee: 33.6, TID: "706"}},
				},
			},
			{
				name: "cancelled before a fill", needs: waits, event: `"ap":"0","x":"CANCELED","X":"CANCELED","z":"0",` + noFill,
				exp: order.Detail{RemainingAmount: 4, Status: order.Cancelled},
			},
			{
				name: "cancelled after a maker fill", needs: rests, event: `"ap":"84000","x":"CANCELED","X":"CANCELED","z":"1",` + noFill,
				exp: order.Detail{AverageExecutedPrice: 84000, ExecutedAmount: 1, RemainingAmount: 3, Cost: 84000, Status: order.Cancelled},
			},
			{
				name: "amended before a fill", needs: rests, event: `"ap":"0","x":"AMENDMENT","X":"NEW","z":"0",` + noFill,
				exp: order.Detail{RemainingAmount: 4, Status: order.New},
			},
			{
				name: "amended after a maker fill", needs: rests, event: `"ap":"84000","x":"AMENDMENT","X":"PARTIALLY_FILLED","z":"1","M":"44444",` + noFill,
				exp: order.Detail{AverageExecutedPrice: 84000, ExecutedAmount: 1, RemainingAmount: 3, Cost: 84000, Status: order.PartiallyFilled},
			},
			{
				name: "expired unfilled", needs: expires, reason: ownExpiry, event: `"ap":"0","x":"EXPIRED","X":"EXPIRED","z":"0",` + noFill,
				exp: order.Detail{RemainingAmount: 4, Status: order.Expired},
			},
			{
				name: "expired by self-trade prevention before a fill", needs: prevents, reason: prevention,
				event: `"ap":"0","x":"EXPIRED","X":"EXPIRED_IN_MATCH","z":"0",` + noFill,
				exp:   order.Detail{RemainingAmount: 4, Status: order.Expired},
			},
			{
				name: "expired by self-trade prevention after a maker fill", needs: rests | prevents, reason: prevention,
				event: `"ap":"84000","x":"EXPIRED","X":"EXPIRED_IN_MATCH","z":"1",` + noFill,
				exp:   order.Detail{AverageExecutedPrice: 84000, ExecutedAmount: 1, RemainingAmount: 3, Cost: 84000, Status: order.Expired},
			},
			{
				name: "expired as its stop order triggered", needs: triggers, reason: "8", event: `"ap":"0","x":"EXPIRED","X":"EXPIRED","z":"0",` + noFill,
				exp: order.Detail{RemainingAmount: 4, Status: order.Expired},
			},
			{
				name: "expired as its account was liquidated", needs: waits, reason: "5", event: `"ap":"0","x":"EXPIRED","X":"EXPIRED","z":"0",` + noFill,
				exp: order.Detail{RemainingAmount: 4, Status: order.Expired},
			},
			{
				name: "expired as its symbol was delisted", needs: waits, reason: "7", event: `"ap":"0","x":"EXPIRED","X":"EXPIRED","z":"0",` + noFill,
				exp: order.Detail{RemainingAmount: 4, Status: order.Expired},
			},
			{
				name: "expired as its account was liquidated after a maker fill", needs: rests, reason: "5",
				event: `"ap":"84000","x":"EXPIRED","X":"EXPIRED","z":"1",` + noFill,
				exp:   order.Detail{AverageExecutedPrice: 84000, ExecutedAmount: 1, RemainingAmount: 3, Cost: 84000, Status: order.Expired},
			},
			{
				name: "expired as its symbol was delisted after a maker fill", needs: rests, reason: "7",
				event: `"ap":"84000","x":"EXPIRED","X":"EXPIRED","z":"1",` + noFill,
				exp:   order.Detail{AverageExecutedPrice: 84000, ExecutedAmount: 1, RemainingAmount: 3, Cost: 84000, Status: order.Expired},
			},
			{
				name: "expired as a higher priority reduce-only order knocked it out", needs: waits | reduces, reason: "4",
				event: `"ap":"0","x":"EXPIRED","X":"EXPIRED","z":"0",` + noFill,
				exp:   order.Detail{RemainingAmount: 4, Status: order.Expired},
			},
			{
				name: "expired as a higher priority reduce-only order knocked it out after a maker fill", needs: rests | reduces, reason: "4",
				event: `"ap":"84000","x":"EXPIRED","X":"EXPIRED","z":"1",` + noFill,
				exp:   order.Detail{AverageExecutedPrice: 84000, ExecutedAmount: 1, RemainingAmount: 3, Cost: 84000, Status: order.Expired},
			},
			{
				name: "expired as its GTE condition went unmet", needs: waits | lapses, reason: "6",
				event: `"ap":"0","x":"EXPIRED","X":"EXPIRED","z":"0",` + noFill,
				exp:   order.Detail{RemainingAmount: 4, Status: order.Expired},
			},
		}
		sides := []struct {
			wire    string
			side    order.Side
			updates []update
		}{
			{
				wire: "BUY", side: order.Buy,
				updates: []update{
					{
						name:  "first taker fill",
						needs: takes | improves, event: `"ap":"83960","x":"TRADE","X":"PARTIALLY_FILLED","l":"1","z":"1","L":"83960","n":"33.584","t":701,"rp":"0"`,
						exp: order.Detail{
							AverageExecutedPrice: 83960, ExecutedAmount: 1, RemainingAmount: 3, Cost: 83960, Status: order.PartiallyFilled,
							Trades: []order.TradeHistory{{Price: 83960, Amount: 1, Fee: 33.584, TID: "701"}},
						},
					},
					{
						name:  "later taker fill",
						needs: takes | improves, event: `"ap":"83965","x":"TRADE","X":"PARTIALLY_FILLED","l":"1","z":"2","L":"83970","n":"33.588","t":702,"rp":"0"`,
						exp: order.Detail{
							AverageExecutedPrice: 83965, ExecutedAmount: 2, RemainingAmount: 2, Cost: 167930, Status: order.PartiallyFilled,
							Trades: []order.TradeHistory{{Price: 83970, Amount: 1, Fee: 33.588, TID: "702"}},
						},
					},
					{
						name:  "final taker fill",
						needs: takes | improves, event: `"ap":"83977.5","x":"TRADE","X":"FILLED","l":"2","z":"4","L":"83990","n":"67.192","t":703,"rp":"0"`,
						exp: order.Detail{
							AverageExecutedPrice: 83977.5, ExecutedAmount: 4, Cost: 335910, Status: order.Filled,
							Trades: []order.TradeHistory{{Price: 83990, Amount: 2, Fee: 67.192, TID: "703"}},
						},
					},
					{
						name: "cancelled after a taker fill", needs: takes | rests | improves, event: `"ap":"83960","x":"CANCELED","X":"CANCELED","z":"1",` + noFill,
						exp: order.Detail{AverageExecutedPrice: 83960, ExecutedAmount: 1, RemainingAmount: 3, Cost: 83960, Status: order.Cancelled},
					},
					{
						name: "expired after a taker fill", needs: takes | expiresAfterFill | improves, reason: ownExpiry,
						event: `"ap":"83960","x":"EXPIRED","X":"EXPIRED","z":"1",` + noFill,
						exp:   order.Detail{AverageExecutedPrice: 83960, ExecutedAmount: 1, RemainingAmount: 3, Cost: 83960, Status: order.Expired},
					},
					{
						name: "expired by self-trade prevention after a taker fill", needs: takes | prevents | improves, reason: prevention,
						event: `"ap":"83960","x":"EXPIRED","X":"EXPIRED_IN_MATCH","z":"1",` + noFill,
						exp:   order.Detail{AverageExecutedPrice: 83960, ExecutedAmount: 1, RemainingAmount: 3, Cost: 83960, Status: order.Expired},
					},
					{
						name: "maker fill after a taker fill", needs: takes | rests | improves, maker: true,
						event: `"ap":"83980","x":"TRADE","X":"PARTIALLY_FILLED","l":"1","z":"2","L":"84000","n":"16.8","t":708,"rp":"0"`,
						exp: order.Detail{
							AverageExecutedPrice: 83980, ExecutedAmount: 2, RemainingAmount: 2, Cost: 167960, Status: order.PartiallyFilled,
							Trades: []order.TradeHistory{{Price: 84000, Amount: 1, Fee: 16.8, TID: "708"}},
						},
					},
					{
						name: "amended after a taker fill", needs: takes | rests | improves, event: `"ap":"83960","x":"AMENDMENT","X":"PARTIALLY_FILLED","z":"1",` + noFill,
						exp: order.Detail{AverageExecutedPrice: 83960, ExecutedAmount: 1, RemainingAmount: 3, Cost: 83960, Status: order.PartiallyFilled},
					},
					{
						name: "expired as its account was liquidated after a taker fill", needs: takes | rests | improves, reason: "5",
						event: `"ap":"83960","x":"EXPIRED","X":"EXPIRED","z":"1",` + noFill,
						exp:   order.Detail{AverageExecutedPrice: 83960, ExecutedAmount: 1, RemainingAmount: 3, Cost: 83960, Status: order.Expired},
					},
					{
						name: "expired as its symbol was delisted after a taker fill", needs: takes | rests | improves, reason: "7",
						event: `"ap":"83960","x":"EXPIRED","X":"EXPIRED","z":"1",` + noFill,
						exp:   order.Detail{AverageExecutedPrice: 83960, ExecutedAmount: 1, RemainingAmount: 3, Cost: 83960, Status: order.Expired},
					},
					{
						name: "expired as a higher priority reduce-only order knocked it out after a taker fill", needs: takes | rests | improves | reduces, reason: "4",
						event: `"ap":"83960","x":"EXPIRED","X":"EXPIRED","z":"1",` + noFill,
						exp:   order.Detail{AverageExecutedPrice: 83960, ExecutedAmount: 1, RemainingAmount: 3, Cost: 83960, Status: order.Expired},
					},
				},
			},
			{
				wire: "SELL", side: order.Sell,
				updates: []update{
					{
						name:  "first taker fill",
						needs: takes | improves, event: `"ap":"84040","x":"TRADE","X":"PARTIALLY_FILLED","l":"1","z":"1","L":"84040","n":"33.616","t":711,"rp":"0"`,
						exp: order.Detail{
							AverageExecutedPrice: 84040, ExecutedAmount: 1, RemainingAmount: 3, Cost: 84040, Status: order.PartiallyFilled,
							Trades: []order.TradeHistory{{Price: 84040, Amount: 1, Fee: 33.616, TID: "711"}},
						},
					},
					{
						name:  "later taker fill",
						needs: takes | improves, event: `"ap":"84035","x":"TRADE","X":"PARTIALLY_FILLED","l":"1","z":"2","L":"84030","n":"33.612","t":712,"rp":"0"`,
						exp: order.Detail{
							AverageExecutedPrice: 84035, ExecutedAmount: 2, RemainingAmount: 2, Cost: 168070, Status: order.PartiallyFilled,
							Trades: []order.TradeHistory{{Price: 84030, Amount: 1, Fee: 33.612, TID: "712"}},
						},
					},
					{
						name:  "final taker fill",
						needs: takes | improves, event: `"ap":"84022.5","x":"TRADE","X":"FILLED","l":"2","z":"4","L":"84010","n":"67.208","t":713,"rp":"0"`,
						exp: order.Detail{
							AverageExecutedPrice: 84022.5, ExecutedAmount: 4, Cost: 336090, Status: order.Filled,
							Trades: []order.TradeHistory{{Price: 84010, Amount: 2, Fee: 67.208, TID: "713"}},
						},
					},
					{
						name: "cancelled after a taker fill", needs: takes | rests | improves, event: `"ap":"84040","x":"CANCELED","X":"CANCELED","z":"1",` + noFill,
						exp: order.Detail{AverageExecutedPrice: 84040, ExecutedAmount: 1, RemainingAmount: 3, Cost: 84040, Status: order.Cancelled},
					},
					{
						name: "expired after a taker fill", needs: takes | expiresAfterFill | improves, reason: ownExpiry,
						event: `"ap":"84040","x":"EXPIRED","X":"EXPIRED","z":"1",` + noFill,
						exp:   order.Detail{AverageExecutedPrice: 84040, ExecutedAmount: 1, RemainingAmount: 3, Cost: 84040, Status: order.Expired},
					},
					{
						name: "expired by self-trade prevention after a taker fill", needs: takes | prevents | improves, reason: prevention,
						event: `"ap":"84040","x":"EXPIRED","X":"EXPIRED_IN_MATCH","z":"1",` + noFill,
						exp:   order.Detail{AverageExecutedPrice: 84040, ExecutedAmount: 1, RemainingAmount: 3, Cost: 84040, Status: order.Expired},
					},
					{
						name: "maker fill after a taker fill", needs: takes | rests | improves, maker: true,
						event: `"ap":"84020","x":"TRADE","X":"PARTIALLY_FILLED","l":"1","z":"2","L":"84000","n":"16.8","t":718,"rp":"0"`,
						exp: order.Detail{
							AverageExecutedPrice: 84020, ExecutedAmount: 2, RemainingAmount: 2, Cost: 168040, Status: order.PartiallyFilled,
							Trades: []order.TradeHistory{{Price: 84000, Amount: 1, Fee: 16.8, TID: "718"}},
						},
					},
					{
						name: "amended after a taker fill", needs: takes | rests | improves, event: `"ap":"84040","x":"AMENDMENT","X":"PARTIALLY_FILLED","z":"1",` + noFill,
						exp: order.Detail{AverageExecutedPrice: 84040, ExecutedAmount: 1, RemainingAmount: 3, Cost: 84040, Status: order.PartiallyFilled},
					},
					{
						name: "expired as its account was liquidated after a taker fill", needs: takes | rests | improves, reason: "5",
						event: `"ap":"84040","x":"EXPIRED","X":"EXPIRED","z":"1",` + noFill,
						exp:   order.Detail{AverageExecutedPrice: 84040, ExecutedAmount: 1, RemainingAmount: 3, Cost: 84040, Status: order.Expired},
					},
					{
						name: "expired as its symbol was delisted after a taker fill", needs: takes | rests | improves, reason: "7",
						event: `"ap":"84040","x":"EXPIRED","X":"EXPIRED","z":"1",` + noFill,
						exp:   order.Detail{AverageExecutedPrice: 84040, ExecutedAmount: 1, RemainingAmount: 3, Cost: 84040, Status: order.Expired},
					},
					{
						name: "expired as a higher priority reduce-only order knocked it out after a taker fill", needs: takes | rests | improves | reduces, reason: "4",
						event: `"ap":"84040","x":"EXPIRED","X":"EXPIRED","z":"1",` + noFill,
						exp:   order.Detail{AverageExecutedPrice: 84040, ExecutedAmount: 1, RemainingAmount: 3, Cost: 84040, Status: order.Expired},
					},
				},
			},
		}
		for _, k := range []struct {
			name, wire, timeInForce, price, stopPrice, workingType, positionSide, priceMatch, selfTradePrevention string
			ownExpiry, preventionExpiry, trailing                                                                 string
			goodTillDate                                                                                          int64
			reduceOnly, closeAll, priceProtected                                                                  bool
			only                                                                                                  asset.Item
			can                                                                                                   int
			typ                                                                                                   order.Type
			trigger                                                                                               float64
		}{
			{name: "limit", wire: "LIMIT", timeInForce: "GTC", selfTradePrevention: "EXPIRE_MAKER", typ: order.Limit, can: takes | rests | waits | prevents | limited},
			{name: "reduce-only limit", wire: "LIMIT", timeInForce: "GTC", selfTradePrevention: "EXPIRE_TAKER", reduceOnly: true, typ: order.Limit, can: takes | rests | waits | prevents | limited},
			{name: "queue price limit", wire: "LIMIT", timeInForce: "GTC", priceMatch: "QUEUE", selfTradePrevention: "EXPIRE_TAKER", typ: order.Limit, can: rests | waits | prevents},
			{name: "queue 5 price limit", wire: "LIMIT", timeInForce: "GTC", priceMatch: "QUEUE_5", selfTradePrevention: "EXPIRE_MAKER", typ: order.Limit, can: rests | waits | prevents},
			{name: "queue 10 price limit", wire: "LIMIT", timeInForce: "GTC", priceMatch: "QUEUE_10", selfTradePrevention: "EXPIRE_BOTH", typ: order.Limit, can: rests | waits | prevents},
			{name: "queue 20 price limit", wire: "LIMIT", timeInForce: "GTC", priceMatch: "QUEUE_20", typ: order.Limit, can: rests | waits},
			{name: "opponent price limit", wire: "LIMIT", timeInForce: "GTC", priceMatch: "OPPONENT", selfTradePrevention: "EXPIRE_BOTH", typ: order.Limit, can: takes | rests | waits | prevents | limited},
			{name: "opponent 5 price limit", wire: "LIMIT", timeInForce: "GTC", priceMatch: "OPPONENT_5", selfTradePrevention: "EXPIRE_TAKER", typ: order.Limit, can: takes | rests | waits | prevents | limited},
			{name: "opponent 10 price limit", wire: "LIMIT", timeInForce: "GTC", priceMatch: "OPPONENT_10", selfTradePrevention: "EXPIRE_MAKER", typ: order.Limit, can: takes | rests | waits | prevents | limited},
			{name: "opponent 20 price limit", wire: "LIMIT", timeInForce: "GTC", priceMatch: "OPPONENT_20", typ: order.Limit, can: takes | rests | waits | limited},
			{name: "immediate-or-cancel limit", wire: "LIMIT", timeInForce: "IOC", selfTradePrevention: "EXPIRE_TAKER", ownExpiry: "2", preventionExpiry: "3", typ: order.Limit, can: takes | expires | expiresAfterFill | prevents | limited},
			{name: "reduce-only immediate-or-cancel limit", wire: "LIMIT", timeInForce: "IOC", selfTradePrevention: "EXPIRE_BOTH", ownExpiry: "2", preventionExpiry: "3", reduceOnly: true, typ: order.Limit, can: takes | expires | expiresAfterFill | prevents | limited},
			// Binance lists the fill-or-kill and post-only expiry reasons for COIN-M alone
			{name: "fill-or-kill limit", wire: "LIMIT", timeInForce: "FOK", ownExpiry: "10", only: asset.CoinMarginedFutures, typ: order.Limit, can: takes | expires | limited},
			{name: "fill-or-kill limit", wire: "LIMIT", timeInForce: "FOK", only: asset.USDTMarginedFutures, typ: order.Limit, can: takes | limited},
			{name: "post-only limit", wire: "LIMIT", timeInForce: "GTX", selfTradePrevention: "EXPIRE_MAKER", ownExpiry: "11", only: asset.CoinMarginedFutures, typ: order.Limit, can: rests | waits | expires},
			{name: "post-only limit", wire: "LIMIT", timeInForce: "GTX", selfTradePrevention: "EXPIRE_MAKER", only: asset.USDTMarginedFutures, typ: order.Limit, can: rests | waits},
			{name: "good-till-date limit", wire: "LIMIT", timeInForce: "GTD", goodTillDate: 1791303600000, selfTradePrevention: "EXPIRE_BOTH", only: asset.USDTMarginedFutures, typ: order.Limit, can: takes | rests | waits | prevents | limited},
			{name: "retail price improvement limit", wire: "LIMIT", timeInForce: "RPI", only: asset.USDTMarginedFutures, typ: order.Limit, can: rests | waits},
			{name: "Hedge Mode long limit", wire: "LIMIT", timeInForce: "GTC", positionSide: "LONG", selfTradePrevention: "EXPIRE_TAKER", typ: order.Limit, can: takes | rests | waits | prevents | limited},
			{name: "Hedge Mode short limit", wire: "LIMIT", timeInForce: "GTC", positionSide: "SHORT", selfTradePrevention: "EXPIRE_MAKER", typ: order.Limit, can: takes | rests | waits | prevents | limited},
			{name: "market", wire: "MARKET", timeInForce: "GTC", price: "0", selfTradePrevention: "EXPIRE_TAKER", ownExpiry: "9", typ: order.Market, can: takes | expires | expiresAfterFill | prevents},
			{name: "Hedge Mode long market", wire: "MARKET", timeInForce: "GTC", price: "0", positionSide: "LONG", selfTradePrevention: "EXPIRE_MAKER", ownExpiry: "9", typ: order.Market, can: takes | expires | expiresAfterFill},
			{name: "Hedge Mode short market", wire: "MARKET", timeInForce: "GTC", price: "0", positionSide: "SHORT", selfTradePrevention: "EXPIRE_BOTH", ownExpiry: "9", typ: order.Market, can: takes | expires | expiresAfterFill | prevents},
			{name: "reduce-only market", wire: "MARKET", timeInForce: "GTC", price: "0", selfTradePrevention: "EXPIRE_BOTH", ownExpiry: "9", reduceOnly: true, typ: order.Market, can: takes | expires | expiresAfterFill | prevents},
			{name: "stop", wire: "STOP", timeInForce: "GTC", stopPrice: "84500", workingType: "MARK_PRICE", priceMatch: "OPPONENT_5", priceProtected: true, typ: order.StopLimit, can: waits | triggers},
			{name: "close-all stop-market", wire: "STOP_MARKET", timeInForce: "GTE_GTC", price: "0", stopPrice: "84500", closeAll: true, typ: order.StopMarket, can: waits | triggers},
			{name: "reduce-only take-profit", wire: "TAKE_PROFIT", timeInForce: "GTC", stopPrice: "83500", priceMatch: "QUEUE_10", reduceOnly: true, typ: order.TakeProfitLimit, can: waits | triggers},
			{name: "take-profit-market", wire: "TAKE_PROFIT_MARKET", timeInForce: "GTC", price: "0", stopPrice: "83500", workingType: "MARK_PRICE", priceProtected: true, typ: order.TakeProfitMarket, can: waits | triggers},
			{name: "trailing stop", wire: "TRAILING_STOP_MARKET", timeInForce: "GTC", price: "0", stopPrice: "84400", trailing: `"AP":"84500","cr":"1.0",`, reduceOnly: true, typ: order.TrailingStop, can: waits | triggers, trigger: 84500},
		} {
			can := k.can
			if k.priceMatch != "OPPONENT" {
				// An order priced at the best opposite price can fill nowhere better than its limit
				can |= improves
			}
			if k.reduceOnly {
				can |= reduces
			}
			if k.timeInForce == "GTE_GTC" {
				can |= lapses
			}
			for _, p := range []struct {
				a        asset.Item
				symbol   string
				pair     currency.Pair
				feeAsset currency.Code
			}{
				{asset.USDTMarginedFutures, "BTCUSDT", testUSDTMarginedFuturesPair, currency.USDT},
				{asset.CoinMarginedFutures, "BTCUSD_PERP", testCoinMarginedFuturesPair, currency.BTC},
			} {
				if k.only != asset.Empty && k.only != p.a {
					continue
				}
				for _, s := range sides {
					for _, u := range append(append([]update{accepted}, s.updates...), shared...) {
						if can&u.needs != u.needs {
							continue
						}
						t.Run(p.a.String()+" "+s.wire+" "+k.name+" "+u.name, func(t *testing.T) {
							t.Parallel()
							ex := newDerivativesTestExchange(t)
							reason := u.reason
							switch reason {
							case ownExpiry:
								reason = k.ownExpiry
							case prevention:
								reason = cmp.Or(k.preventionExpiry, "1")
							}
							assetFields := `"ma":"BTC",`
							if p.a == asset.USDTMarginedFutures {
								assetFields = `"si":0,"ss":0,"gtd":` + strconv.FormatInt(k.goodTillDate, 10) + `,`
							}
							frame := fmt.Appendf(nil, `{"stream":%q,"data":{"e":"ORDER_TRADE_UPDATE","E":1791300000501,"T":1791300000500,"o":{"s":%q,"c":"gct-order","S":%q,"o":%q,"f":%q,"q":"4","p":%q,"sp":%q,%s,"i":8886781,"N":%q,"T":1791300000500,"b":"420000","a":"504000","m":%t,"R":%t,"wt":%q,"ot":%q,"ps":%q,"cp":%t,%s"pP":%t,%s"V":%q,"pm":%q,"er":%q}}}`,
								testListenKey, p.symbol, s.wire, k.wire, k.timeInForce, cmp.Or(k.price, "84000"), cmp.Or(k.stopPrice, "0"), u.event, p.feeAsset, u.maker, k.reduceOnly,
								cmp.Or(k.workingType, "CONTRACT_PRICE"), k.wire, cmp.Or(k.positionSide, "BOTH"), k.closeAll, k.trailing, k.priceProtected, assetFields,
								cmp.Or(k.selfTradePrevention, "NONE"), cmp.Or(k.priceMatch, "NONE"), cmp.Or(reason, "0"))
							require.NoError(t, ex.handleFuturesUserData(t.Context(), nil, frame, p.a), "handleFuturesUserData must not error")
							payloads := relayedPayloads(ex)
							require.Len(t, payloads, 1, "the update must relay one order")
							d, ok := payloads[0].(*order.Detail)
							require.True(t, ok, "the update must relay an order detail")
							exp := u.exp.Copy()
							exp.TimeInForce = map[string]order.TimeInForce{
								"GTC": order.GoodTillCancel, "GTE_GTC": order.GoodTillCancel, "IOC": order.ImmediateOrCancel, "FOK": order.FillOrKill,
								"GTX": order.PostOnly, "GTD": order.GoodTillDay, "RPI": order.PostOnly,
							}[k.timeInForce]
							exp.ReduceOnly = k.reduceOnly
							price, err := strconv.ParseFloat(cmp.Or(k.price, "84000"), 64)
							require.NoError(t, err, "the order's price must parse")
							exp.Price = price
							exp.Amount = 4
							exp.TriggerPrice = k.trigger
							if k.trigger == 0 && k.stopPrice != "" {
								exp.TriggerPrice, err = strconv.ParseFloat(k.stopPrice, 64)
								require.NoError(t, err, "the order's stop price must parse")
							}
							exp.FeeAsset = p.feeAsset
							exp.Exchange = ex.Name
							exp.OrderID = "8886781"
							exp.ClientOrderID = "gct-order"
							exp.Type = k.typ
							exp.Side = s.side
							exp.AssetType = p.a
							exp.Date = time.UnixMilli(1791300000500)
							exp.LastUpdated = exp.Date
							if exp.Status.IsInactive() {
								exp.CloseTime = exp.LastUpdated
							}
							exp.Pair = p.pair
							exp.CostAsset = currency.USDT
							if p.a == asset.CoinMarginedFutures {
								exp.Cost, exp.CostAsset = 0, currency.EMPTYCODE
							}
							for i := range exp.Trades {
								exp.Trades[i].IsMaker = u.maker
								exp.Trades[i].FeeAsset = p.feeAsset.String()
							}
							fillTrades(&exp)
							assert.Equal(t, exp, d.Copy(), "the update should relay its order with its own fill")
						})
					}
				}
			}
		}
	})
}

func TestFuturesOrderTradeUpdateTrailingStop(t *testing.T) { //nolint:tparallel // the cases share ex, so they run in order while the test runs in parallel
	t.Parallel()
	ex := newDerivativesTestExchange(t)
	// The REST conversions of the same trailing stops, which the stream must agree with
	var usdtMarginedOrder USDTMarginedFuturesOrderResponse
	require.NoError(t, json.Unmarshal([]byte(`{"orderId":777,"symbol":"BTCUSDT","status":"NEW","clientOrderId":"trail","price":"0","avgPrice":"0","origQty":"0.3","executedQty":"0","cumQuote":"0","timeInForce":"GTC","type":"TRAILING_STOP_MARKET","origType":"TRAILING_STOP_MARKET","reduceOnly":true,"side":"SELL","positionSide":"BOTH","stopPrice":"86100.1","activatePrice":"86476.8","priceRate":"5.0","time":1791300000000,"updateTime":1791300000000}`), &usdtMarginedOrder), "Unmarshal must not error")
	usdtMarginedDetail, err := ex.usdtMarginedFuturesOrderDetail(&usdtMarginedOrder, testUSDTMarginedFuturesPair)
	require.NoError(t, err, "usdtMarginedFuturesOrderDetail must not error")
	require.Equal(t, 86476.8, usdtMarginedDetail.TriggerPrice, "the REST USDⓈ-M conversion must trigger a trailing stop at its activation price")
	var coinMarginedOrder CoinMarginedFuturesOrderDetailResponse
	require.NoError(t, json.Unmarshal([]byte(`{"orderId":778,"symbol":"BTCUSD_PERP","pair":"BTCUSD","status":"NEW","clientOrderId":"trail","price":"0","avgPrice":"0","origQty":"2","executedQty":"0","cumBase":"0","timeInForce":"GTC","type":"TRAILING_STOP_MARKET","origType":"TRAILING_STOP_MARKET","reduceOnly":true,"side":"SELL","positionSide":"BOTH","stopPrice":"86100.1","activatePrice":"86476.8","priceRate":"5.0","time":1791300000000,"updateTime":1791300000000}`), &coinMarginedOrder), "Unmarshal must not error")
	coinMarginedDetail, err := ex.coinMarginedFuturesOrderDetail(&coinMarginedOrder, testCoinMarginedFuturesPair)
	require.NoError(t, err, "coinMarginedFuturesOrderDetail must not error")
	require.Equal(t, 86476.8, coinMarginedDetail.TriggerPrice, "the REST COIN-M conversion must trigger a trailing stop at its activation price")
	// A triggered trailing stop reports MARKET as its type and keeps its original type
	usdtMarginedOrder.Type, coinMarginedOrder.OrderType = "MARKET", "MARKET"
	usdtMarginedDetail, err = ex.usdtMarginedFuturesOrderDetail(&usdtMarginedOrder, testUSDTMarginedFuturesPair)
	require.NoError(t, err, "usdtMarginedFuturesOrderDetail must not error for a triggered trailing stop")
	require.Equal(t, 86476.8, usdtMarginedDetail.TriggerPrice, "the REST USDⓈ-M conversion must keep a triggered trailing stop's activation price")
	coinMarginedDetail, err = ex.coinMarginedFuturesOrderDetail(&coinMarginedOrder, testCoinMarginedFuturesPair)
	require.NoError(t, err, "coinMarginedFuturesOrderDetail must not error for a triggered trailing stop")
	require.Equal(t, 86476.8, coinMarginedDetail.TriggerPrice, "the REST COIN-M conversion must keep a triggered trailing stop's activation price")

	// The cases share ex, whose relayed payloads each drains, so they run in order
	for _, tc := range []struct {
		name string
		a    asset.Item
		data string
		exp  *order.Detail
	}{
		{
			name: "placed COIN-M trailing stop",
			a:    asset.CoinMarginedFutures,
			data: `{"e":"ORDER_TRADE_UPDATE","E":1791300000001,"T":1791300000000,"i":"SfsR","o":{"s":"BTCUSD_PERP","c":"trail","S":"SELL","o":"TRAILING_STOP_MARKET","f":"GTC","q":"2","p":"0","ap":"0","sp":"86100.1","x":"NEW","X":"NEW","i":778,"l":"0","z":"0","L":"0","ma":"BTC","N":"BTC","n":"0","T":1791300000000,"t":0,"b":"0","a":"0","m":false,"R":true,"wt":"CONTRACT_PRICE","ot":"TRAILING_STOP_MARKET","ps":"BOTH","cp":false,"AP":"86476.8","cr":"5.0","pP":false,"rp":"0","V":"NONE","pm":"NONE"}}`,
			exp: &order.Detail{
				TimeInForce: order.GoodTillCancel, ReduceOnly: true, Amount: 2, TriggerPrice: 86476.8, RemainingAmount: 2, FeeAsset: currency.BTC,
				Exchange: ex.Name, OrderID: "778", ClientOrderID: "trail", Type: order.TrailingStop, Side: order.Sell, Status: order.New,
				AssetType: asset.CoinMarginedFutures, Date: time.UnixMilli(1791300000000), LastUpdated: time.UnixMilli(1791300000000), Pair: testCoinMarginedFuturesPair,
			},
		},
		{
			name: "triggered COIN-M trailing stop",
			a:    asset.CoinMarginedFutures,
			data: `{"e":"ORDER_TRADE_UPDATE","E":1791300000501,"T":1791300000500,"i":"SfsR","o":{"s":"BTCUSD_PERP","c":"trail","S":"SELL","o":"MARKET","f":"GTC","q":"2","p":"0","ap":"86400.5","sp":"86100.1","x":"TRADE","X":"PARTIALLY_FILLED","i":778,"l":"1","z":"1","L":"86400.5","ma":"BTC","N":"BTC","n":"0.00000046","T":1791300000500,"t":9001,"b":"0","a":"0","m":false,"R":true,"wt":"CONTRACT_PRICE","ot":"TRAILING_STOP_MARKET","ps":"BOTH","cp":false,"AP":"86476.8","cr":"5.0","pP":false,"rp":"0","V":"NONE","pm":"NONE"}}`,
			exp: &order.Detail{
				TimeInForce: order.GoodTillCancel, ReduceOnly: true, Amount: 2, TriggerPrice: 86476.8, AverageExecutedPrice: 86400.5, ExecutedAmount: 1,
				RemainingAmount: 1, Fee: 0.00000046, FeeAsset: currency.BTC, Exchange: ex.Name, OrderID: "778", ClientOrderID: "trail", Type: order.Market,
				Side: order.Sell, Status: order.PartiallyFilled, AssetType: asset.CoinMarginedFutures, Date: time.UnixMilli(1791300000500),
				LastUpdated: time.UnixMilli(1791300000500), Pair: testCoinMarginedFuturesPair,
				Trades: []order.TradeHistory{{
					Price: 86400.5, Amount: 1, Fee: 0.00000046, Exchange: ex.Name, TID: "9001", Type: order.Market, Side: order.Sell,
					Timestamp: time.UnixMilli(1791300000500), FeeAsset: "BTC",
				}},
			},
		},
		{
			name: "triggered USDⓈ-M trailing stop",
			a:    asset.USDTMarginedFutures,
			data: `{"e":"ORDER_TRADE_UPDATE","E":1791300000501,"T":1791300000500,"o":{"s":"BTCUSDT","c":"trail","S":"SELL","o":"MARKET","f":"GTC","q":"0.3","p":"0","ap":"86400.5","sp":"86100.1","x":"TRADE","X":"PARTIALLY_FILLED","i":777,"l":"0.1","z":"0.1","L":"86400.5","N":"USDT","n":"3.45602","T":1791300000500,"t":9002,"b":"0","a":"0","m":false,"R":true,"wt":"CONTRACT_PRICE","ot":"TRAILING_STOP_MARKET","ps":"BOTH","cp":false,"AP":"86476.8","cr":"5.0","pP":false,"si":0,"ss":0,"rp":"0","V":"NONE","pm":"NONE","gtd":0,"er":"0"}}`,
			exp: &order.Detail{
				TimeInForce: order.GoodTillCancel, ReduceOnly: true, Amount: 0.3, TriggerPrice: 86476.8, AverageExecutedPrice: 86400.5,
				ExecutedAmount: 0.1, Cost: 8640.05, CostAsset: currency.USDT, RemainingAmount: 0.2, Fee: 3.45602, FeeAsset: currency.USDT, Exchange: ex.Name, OrderID: "777", ClientOrderID: "trail",
				Type: order.Market, Side: order.Sell, Status: order.PartiallyFilled, AssetType: asset.USDTMarginedFutures,
				Date: time.UnixMilli(1791300000500), LastUpdated: time.UnixMilli(1791300000500), Pair: testUSDTMarginedFuturesPair,
				Trades: []order.TradeHistory{{
					Price: 86400.5, Amount: 0.1, Fee: 3.45602, Exchange: ex.Name, TID: "9002", Type: order.Market, Side: order.Sell,
					Timestamp: time.UnixMilli(1791300000500), FeeAsset: "USDT",
				}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoErrorf(t, ex.handleFuturesUserData(t.Context(), nil, []byte(`{"stream":"`+testListenKey+`","data":`+tc.data+`}`), tc.a), "handleFuturesUserData must not error for the %s", tc.name)
			assert.Equalf(t, []any{tc.exp}, relayedPayloads(ex), "the %s should trigger at its activation price", tc.name)
		})
	}
}

func TestProcessFuturesAlgoUpdate(t *testing.T) { //nolint:tparallel // the cases share ex, so they run in order while the test runs in parallel
	t.Parallel()
	ex := newDerivativesTestExchange(t)
	algoUpdate := func(symbol, side, orderType, timeInForce, status, placedOrderID string) []byte {
		return fmt.Appendf(nil, `{"e":"ALGO_UPDATE","T":1791300000000,"E":1791300000006,"o":{"caid":"stop-loss","aid":2148720,"at":"CONDITIONAL","o":%q,"s":%q,"S":%q,"ps":"BOTH","f":%q,"q":"0.01","X":%q,"ai":%q,"tp":"85000","p":"0","V":"EXPIRE_MAKER","wt":"MARK_PRICE","pm":"NONE","cp":false,"pP":true,"R":true,"tt":0,"gtd":0,"rm":"","ia":false}}`,
			orderType, symbol, side, timeInForce, status, placedOrderID)
	}
	require.NoError(t, ex.processFuturesAlgoUpdate(t.Context(), algoUpdate("BTCUSDT", "SELL", "STOP_MARKET", "GTE_GTC", "CANCELED", ""), asset.USDTMarginedFutures), "processFuturesAlgoUpdate must not error")
	payloads := relayedPayloads(ex)
	require.Len(t, payloads, 2, "processFuturesAlgoUpdate must relay the event and its algo order")
	assert.IsType(t, &FuturesAlgoUpdate{}, payloads[0], "processFuturesAlgoUpdate should relay the event first")
	exp := &order.Detail{
		TimeInForce: order.GoodTillCancel, ReduceOnly: true, Amount: 0.01, RemainingAmount: 0.01, TriggerPrice: 85000, Exchange: ex.Name,
		OrderID: "algo-2148720", ClientOrderID: "stop-loss", Type: order.StopMarket, Side: order.Sell, Status: order.Cancelled,
		AssetType: asset.USDTMarginedFutures, Date: time.UnixMilli(1791300000000), LastUpdated: time.UnixMilli(1791300000000),
		CloseTime: time.UnixMilli(1791300000000), Pair: testUSDTMarginedFuturesPair,
	}
	assert.Equal(t, exp, payloads[1], "processFuturesAlgoUpdate should relay the algo order identified by its algo order ID")
	rest, err := ex.algoOrderDetail(asset.USDTMarginedFutures, &USDTMarginedFuturesAlgoOrderResponse{
		AlgoID: 2148720, ClientAlgoID: "stop-loss", AlgoType: "CONDITIONAL", OrderType: "STOP_MARKET", Symbol: "BTCUSDT", Side: "SELL",
		PositionSide: "BOTH", TimeInForce: "GTE_GTC", Quantity: 0.01, AlgoStatus: "CANCELED", TriggerPrice: 85000, ReduceOnly: true,
		CreateTime: types.Time(time.UnixMilli(1791300000000)), UpdateTime: types.Time(time.UnixMilli(1791300000000)),
	}, testUSDTMarginedFuturesPair)
	require.NoError(t, err, "algoOrderDetail must not error")
	assert.Equal(t, &rest, payloads[1], "processFuturesAlgoUpdate should convert the algo order as the REST algo order queries do")

	t.Run("open order", func(t *testing.T) {
		require.NoError(t, ex.processFuturesAlgoUpdate(t.Context(), algoUpdate("BTCUSDT", "SELL", "STOP_MARKET", "GTC", "NEW", ""), asset.USDTMarginedFutures), "processFuturesAlgoUpdate must not error for a new algo order")
		openPayloads := relayedPayloads(ex)
		require.Len(t, openPayloads, 2, "processFuturesAlgoUpdate must relay the event and its algo order")
		d, ok := openPayloads[1].(*order.Detail)
		require.True(t, ok, "the second payload must be an order detail")
		assert.Zero(t, d.CloseTime, "an open algo order should carry no close time")
		assert.Empty(t, d.TriggeredOrderID, "an algo order yet to trigger should carry no placed order ID")
	})

	t.Run("triggered order", func(t *testing.T) {
		require.NoError(t, ex.processFuturesAlgoUpdate(t.Context(), algoUpdate("BTCUSDT", "SELL", "STOP_MARKET", "GTE_GTC", "TRIGGERED", "8886776"), asset.USDTMarginedFutures), "processFuturesAlgoUpdate must not error for a triggered algo order")
		triggeredPayloads := relayedPayloads(ex)
		require.Len(t, triggeredPayloads, 2, "processFuturesAlgoUpdate must relay the event and its algo order")
		d, ok := triggeredPayloads[1].(*order.Detail)
		require.True(t, ok, "the second payload must be an order detail")
		assert.Equal(t, "8886776", d.TriggeredOrderID, "processFuturesAlgoUpdate should relay the order the triggered algo order placed")
	})

	// The order manager holds a conditional order SubmitOrder placed under its algo order ID, so the update reaches it
	update, ok := payloads[1].(*order.Detail)
	require.True(t, ok, "the second payload must be an order detail")
	submitted := order.Detail{
		Amount: 0.01, TriggerPrice: 85000, Exchange: ex.Name, OrderID: "algo-2148720", ClientOrderID: "stop-loss", Type: order.StopMarket,
		Side: order.Sell, Status: order.New, AssetType: asset.USDTMarginedFutures, Date: time.UnixMilli(1791300000000), Pair: testUSDTMarginedFuturesPair,
	}
	require.NoError(t, submitted.UpdateOrderFromDetail(update), "UpdateOrderFromDetail must not error")
	assert.Equal(t, order.Cancelled, submitted.Status, "the submitted conditional order should take the update's status")

	// A triggered order's update reports what it executed, which leaves the rest of its quantity; a close position order
	// is placed without a quantity, so its fills leave nothing. The cases share ex, whose relayed payloads each drains,
	// so they run in order
	for _, tc := range []struct {
		name               string
		quantity, executed string
		exp                float64
	}{
		{"partly executed", "0.01", "0.004", 0.006},
		{"fully executed", "0.01", "0.01", 0},
		{"close position", "0", "0.002", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := fmt.Appendf(nil, `{"e":"ALGO_UPDATE","T":1791300000000,"E":1791300000006,"o":{"caid":"stop-loss","aid":2148720,"at":"CONDITIONAL","o":"STOP_MARKET","s":"BTCUSDT","S":"SELL","ps":"BOTH","f":"GTC","q":%q,"X":"FINISHED","ai":"7","ap":"84990","aq":%q,"act":"MARKET","tp":"85000","p":"0","cp":%t}}`,
				tc.quantity, tc.executed, tc.quantity == "0")
			require.NoErrorf(t, ex.processFuturesAlgoUpdate(t.Context(), data, asset.USDTMarginedFutures), "processFuturesAlgoUpdate must not error for %s of %s executed", tc.executed, tc.quantity)
			payloads = relayedPayloads(ex)
			require.Lenf(t, payloads, 2, "processFuturesAlgoUpdate must relay the event and its algo order for %s of %s executed", tc.executed, tc.quantity)
			d, ok := payloads[1].(*order.Detail)
			require.Truef(t, ok, "the second payload must be an order detail for %s of %s executed", tc.executed, tc.quantity)
			assert.Equalf(t, tc.executed, strconv.FormatFloat(d.ExecutedAmount, 'f', -1, 64), "processFuturesAlgoUpdate should relay the executed amount %s", tc.executed)
			assert.Equalf(t, tc.exp, d.RemainingAmount, "processFuturesAlgoUpdate should relay what remains of %s after %s executed", tc.quantity, tc.executed)
			assert.Equal(t, "7", d.TriggeredOrderID, "processFuturesAlgoUpdate should relay the order the finished algo order placed")
		})
	}

	// The cases share ex, whose relayed payloads each drains, so they run in order
	for _, tc := range []struct {
		name    string
		data    []byte
		wantErr error
	}{
		{"invalid side", algoUpdate("BTCUSDT", "UP", "STOP_MARKET", "GTC", "NEW", ""), order.ErrSideIsInvalid},
		{"unknown order type", algoUpdate("BTCUSDT", "SELL", "ICEBERG", "GTC", "NEW", ""), order.ErrUnrecognisedOrderType},
		{"unknown time in force", algoUpdate("BTCUSDT", "SELL", "STOP_MARKET", "DAY", "NEW", ""), order.ErrInvalidTimeInForce},
		{"unknown status", algoUpdate("BTCUSDT", "SELL", "STOP_MARKET", "GTC", "SUSPENDED", ""), errUnknownOrderStatus},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.ErrorIsf(t, ex.processFuturesAlgoUpdate(t.Context(), tc.data, asset.USDTMarginedFutures), tc.wantErr, "processFuturesAlgoUpdate should reject %s", tc.data)
			payloads = relayedPayloads(ex)
			require.Lenf(t, payloads, 1, "processFuturesAlgoUpdate must relay only the event of %s", tc.data)
			assert.IsTypef(t, &FuturesAlgoUpdate{}, payloads[0], "processFuturesAlgoUpdate should relay the event of %s", tc.data)
		})
	}

	require.NoError(t, ex.processFuturesAlgoUpdate(t.Context(), algoUpdate("NEWCOINXYZ", "SELL", "STOP_MARKET", "GTC", "NEW", ""), asset.USDTMarginedFutures), "processFuturesAlgoUpdate must not error for a symbol without a pair")
	payloads = relayedPayloads(ex)
	require.Len(t, payloads, 1, "processFuturesAlgoUpdate must relay only the event of a symbol without a pair")
	assert.IsType(t, &FuturesAlgoUpdate{}, payloads[0], "processFuturesAlgoUpdate should relay the event of a symbol without a pair")

	assert.Error(t, ex.processFuturesAlgoUpdate(t.Context(), []byte(`{"e":"ALGO_UPDATE","E":"invalid"}`), asset.USDTMarginedFutures), "processFuturesAlgoUpdate should report a decoding error")
	assert.Empty(t, relayedPayloads(ex), "processFuturesAlgoUpdate should relay nothing it cannot decode")

	for len(ex.Websocket.DataHandler.C) < cap(ex.Websocket.DataHandler.C) {
		require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), "backlog"), "DataHandler must accept the backlog")
	}
	assert.Error(t, ex.processFuturesAlgoUpdate(t.Context(), algoUpdate("BTCUSDT", "SELL", "STOP_MARKET", "GTC", "NEW", ""), asset.USDTMarginedFutures), "processFuturesAlgoUpdate should return the error of an event it cannot relay")
}

func TestFuturesPayloadDecoding(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		fixture string
		key     string
		target  any
		exp     any
	}{
		{
			name: "ticker", fixture: "testdata/wsUFuturesMarket.jsonl", key: "btcusdt@ticker", target: new(FuturesTicker),
			exp: &FuturesTicker{
				EventType: "24hrTicker", EventTime: fixtureTime(1791283239234), Symbol: "BTCUSDT", Pair: "BTCUSDT", PriceChange: 9.9, PriceChangePercent: 0.012,
				WeightedAveragePrice: 85685.71, LastPrice: 86026.4, LastQuantity: 0.05, OpenPrice: 86016.5, HighPrice: 86683.9, LowPrice: 84910,
				TotalTradedBaseAssetVolume: 119489.809, TotalTradedQuoteAssetVolume: 10238568766.13, StatisticsOpenTime: fixtureTime(1791196800000),
				StatisticsCloseTime: fixtureTime(1791283239234), FirstTradeID: 8146765064, LastTradeID: 8149534072, TotalNumberOfTrades: 2756829, SymbolType: 1,
			},
		},
		{
			name: "mini ticker", fixture: "testdata/wsCFutures.jsonl", key: "btcusd_perp@miniTicker", target: new(FuturesMiniTicker),
			exp: &FuturesMiniTicker{
				EventType: "24hrMiniTicker", EventTime: fixtureTime(1791283463856), Symbol: "BTCUSD_PERP", Pair: "BTCUSD", ClosePrice: 86137.8,
				OpenPrice: 85973.7, HighPrice: 86664.7, LowPrice: 84911.4, TotalTradedBaseAssetVolume: 7354554, TotalTradedQuoteAssetVolume: 8584, SymbolType: 2,
			},
		},
		{
			name: "aggregate trade", fixture: "testdata/wsUFuturesMarket.jsonl", key: "btcusdt@aggTrade", target: new(FuturesAggregateTrade),
			exp: &FuturesAggregateTrade{
				EventType: "aggTrade", EventTime: fixtureTime(1791283227690), Symbol: "BTCUSDT", AggregateTradeID: 3476465318, Price: 86000, Quantity: 4.577,
				NormalQuantity: 4.571, FirstTradeID: 8149533714, LastTradeID: 8149533773, TradeTime: fixtureTime(1791283227688), IsBuyerMaker: true, SymbolType: 1,
			},
		},
		{
			name: "diff depth", fixture: "testdata/wsCFutures.jsonl", key: "btcusd_perp@depth@100ms", target: new(FuturesDepthUpdate),
			exp: &FuturesDepthUpdate{
				EventType: "depthUpdate", EventTime: fixtureTime(1791283450270), TransactionTime: fixtureTime(1791283450264), Symbol: "BTCUSD_PERP", Pair: "BTCUSD",
				FirstUpdateID: 11747023537518, FinalUpdateID: 11747023543725, PreviousFinalUpdateID: 11747023536504,
				Bids:       orderbook.LevelsArrayPriceAmount{{Price: 86135.3, Amount: 815}, {Price: 86133.6, Amount: 0}},
				Asks:       orderbook.LevelsArrayPriceAmount{{Price: 86135.6, Amount: 858}},
				SymbolType: 2,
			},
		},
		{
			name: "kline", fixture: "testdata/wsUFuturesMarket.jsonl", key: "btcusdt@kline_1m", target: new(FuturesKline),
			exp: &FuturesKline{
				EventType: "kline", EventTime: fixtureTime(1791283227688), Symbol: "BTCUSDT",
				Kline: FuturesCandle{
					StartTime: fixtureTime(1791283200000), CloseTime: fixtureTime(1791283259999), Symbol: "BTCUSDT", Interval: "1m", FirstTradeID: 8149533620,
					LastTradeID: 8149533714, OpenPrice: 85999.9, ClosePrice: 86000, HighPrice: 86000.1, LowPrice: 85999.8, Volume: 5.427, NumberOfTrades: 92,
					IsClosed: true, QuoteAssetVolume: 466721.747, TakerBuyBaseAssetVolume: 2.897, TakerBuyQuoteAssetVolume: 249142, Ignore: 1,
				},
			},
		},
		{
			name: "account update", fixture: "testdata/wsUFuturesUserData.jsonl", key: "ACCOUNT_UPDATE", target: new(FuturesAccountUpdate),
			exp: &FuturesAccountUpdate{
				EventType: "ACCOUNT_UPDATE", EventTime: fixtureTime(1564745798939), TransactionTime: fixtureTime(1564745798938),
				UpdateData: FuturesAccountChange{
					EventReasonType: "FUNDING_FEE",
					Balances: []FuturesAccountUpdateBalance{
						{Asset: currency.USDT, WalletBalance: 122624.12345678, CrossWalletBalance: 100.12345678, BalanceChange: 50.12345678},
						{Asset: currency.BNB, WalletBalance: 1, CrossWalletBalance: 1, BalanceChange: 0.5},
					},
					Positions: []FuturesAccountUpdatePosition{
						{Symbol: "BTCUSDT", PositionAmount: -0.02, EntryPrice: 86100, BreakevenPrice: 86134.44, AccumulatedRealised: 200, UnrealisedPNL: 1.8245, MarginType: "isolated", IsolatedWallet: 86.1, PositionSide: "BOTH"},
						{Symbol: "BTCUSDT", AccumulatedRealised: 12.5, MarginType: "cross", PositionSide: "LONG"},
					},
					Symbol: "BTCUSDT",
				},
			},
		},
		{
			name: "COIN-M account update", fixture: "testdata/wsCFuturesUserData.jsonl", key: "ACCOUNT_UPDATE", target: new(FuturesAccountUpdate),
			exp: &FuturesAccountUpdate{
				EventType: "ACCOUNT_UPDATE", EventTime: fixtureTime(1564745798939), TransactionTime: fixtureTime(1564745798938), AccountAlias: "SfsR",
				UpdateData: FuturesAccountChange{
					EventReasonType: "ORDER",
					Balances:        []FuturesAccountUpdateBalance{{Asset: currency.BTC, WalletBalance: 1.12345678, CrossWalletBalance: 1.00345678, BalanceChange: 0.02345678}},
					Positions: []FuturesAccountUpdatePosition{{
						Symbol: "BTCUSD_PERP", PositionAmount: 20, EntryPrice: 86000, BreakevenPrice: 86012.5, AccumulatedRealised: 0.0002, UnrealisedPNL: 0.00001,
						MarginType: "isolated", IsolatedWallet: 0.00002325, PositionSide: "LONG",
					}},
					Symbol: "BTCUSD_PERP",
				},
			},
		},
		{
			name: "order trade update", fixture: "testdata/wsUFuturesUserData.jsonl", key: "ORDER_TRADE_UPDATE", target: new(FuturesOrderTradeUpdate),
			exp: &FuturesOrderTradeUpdate{
				EventType: "ORDER_TRADE_UPDATE", EventTime: fixtureTime(1568879465651), TransactionTime: fixtureTime(1568879465650),
				Order: FuturesOrderTradeUpdateOrder{
					Symbol: "BTCUSDT", ClientOrderID: "TEST", Side: "SELL", OrderType: "TRAILING_STOP_MARKET", TimeInForce: "GTC", OriginalQuantity: 0.5,
					OriginalPrice: 86100.1, AveragePrice: 86104.2, StopPrice: 86103.04, ExecutionType: "TRADE", OrderStatus: "PARTIALLY_FILLED", OrderID: 8886774,
					ModifyID: "44444", OrderLastFilledQuantity: 0.125, OrderFilledAccumulatedQuantity: 0.25, LastFilledPrice: 86104.2, CommissionAsset: currency.USDT,
					Commission: 0.03444168, OrderTradeTime: fixtureTime(1568879465650), TradeID: 10125, BidsNotional: 172.2, AskNotional: 9.91, IsMaker: true,
					IsReduceOnly: true, StopPriceWorkingType: "CONTRACT_PRICE", OriginalOrderType: "TRAILING_STOP_MARKET", PositionSide: "LONG", IsCloseAll: true,
					ActivationPrice: 86476.89, CallbackRate: 5, IsPriceProtected: true, IgnoreSI: 3, IgnoreSS: 4, RealisedProfit: 0.24,
					SelfTradePreventionMode: "EXPIRE_TAKER", PriceMatchMode: "OPPONENT", GoodTillDate: fixtureTime(1568879965650), ExpiryReason: "1",
				},
			},
		},
		{
			name: "COIN-M order trade update", fixture: "testdata/wsCFuturesUserData.jsonl", key: "ORDER_TRADE_UPDATE", target: new(FuturesOrderTradeUpdate),
			exp: &FuturesOrderTradeUpdate{
				EventType: "ORDER_TRADE_UPDATE", EventTime: fixtureTime(1591274595442), TransactionTime: fixtureTime(1591274595441), AccountAlias: "SfsR",
				Order: FuturesOrderTradeUpdateOrder{
					Symbol: "BTCUSD_PERP", ClientOrderID: "TEST", Side: "BUY", OrderType: "LIMIT", TimeInForce: "GTX", OriginalQuantity: 2, OriginalPrice: 86000.1,
					AveragePrice: 86000.1, StopPrice: 86100.1, ExecutionType: "TRADE", OrderStatus: "FILLED", OrderID: 8888888, ModifyID: "44445",
					OrderLastFilledQuantity: 1, OrderFilledAccumulatedQuantity: 2, LastFilledPrice: 86000.1, MarginAsset: currency.BTC, CommissionAsset: currency.BTC,
					Commission: 0.00000116, OrderTradeTime: fixtureTime(1591274595442), TradeID: 1157454910, BidsNotional: 0.00002325, AskNotional: 0.00001163,
					IsMaker: true, IsReduceOnly: true, StopPriceWorkingType: "MARK_PRICE", OriginalOrderType: "LIMIT", PositionSide: "LONG", IsCloseAll: true,
					ActivationPrice: 86476.8, CallbackRate: 5, IsPriceProtected: true, RealisedProfit: 0.00000005, SelfTradePreventionMode: "EXPIRE_TAKER",
					PriceMatchMode: "OPPONENT", ExpiryReason: "2",
				},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.NoErrorf(t, json.Unmarshal(fixtureFrameData(t, tc.fixture, tc.key), tc.target), "Unmarshal must not error for the %s", tc.name)
			assert.Equalf(t, tc.exp, tc.target, "the %s should decode every field", tc.name)
		})
	}
}

func TestDerivativesStreamsLive(t *testing.T) {
	t.Parallel()
	if mockTests {
		t.Skip("live websocket streams are only tested with -tags mock_test_off")
	}
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.Name = t.Name()
	ex.Features.Enabled.TradeFeed = true
	ex.Websocket.Trade.Setup(true, ex.Websocket.DataHandler)
	// Only the derivatives streams are tested; asset-less subscriptions are spot streams too
	ex.Features.Subscriptions = slices.DeleteFunc(ex.Features.Subscriptions, func(s *subscription.Subscription) bool {
		return s.Asset == asset.Spot || s.Asset == asset.Empty
	})
	for a, p := range map[asset.Item]currency.Pair{
		asset.USDTMarginedFutures: currency.NewBTCUSDT(),
		asset.CoinMarginedFutures: currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter),
	} {
		require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, currency.Pairs{p}, false), "StorePairs must not error for %s", a)
		require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, currency.Pairs{p}, true), "StorePairs must not error for %s", a)
	}
	require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Options, false), "SetAssetEnabled must not error")
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	t.Cleanup(func() {
		// Disabled first, as the connection monitor would otherwise keep reconnecting after the test; the monitor may
		// then shut the websocket down itself
		assert.NoError(t, ex.Websocket.Disable(), "Disable should not error")
		if err := ex.Websocket.Shutdown(); err != nil {
			assert.ErrorIs(t, err, websocket.ErrNotConnected, "Shutdown should only fail once the monitor has shut the websocket down")
		}
	})

	type key struct {
		a    asset.Item
		kind string
	}
	seen := map[key]bool{}
	want := []key{
		{asset.USDTMarginedFutures, "ticker"},
		{asset.USDTMarginedFutures, "kline"},
		{asset.USDTMarginedFutures, "trade"},
		{asset.USDTMarginedFutures, "orderbook"},
		{asset.CoinMarginedFutures, "ticker"},
		{asset.CoinMarginedFutures, "kline"},
		{asset.CoinMarginedFutures, "orderbook"},
	}
	deadline := time.After(time.Minute)
	for {
		complete := true
		for _, k := range want {
			complete = complete && seen[k]
		}
		if complete {
			return
		}
		select {
		case p := <-ex.Websocket.DataHandler.C:
			switch d := p.Data.(type) {
			case *ticker.Price:
				seen[key{d.AssetType, "ticker"}] = true
			case kline.Item:
				seen[key{d.Asset, "kline"}] = true
			case []trade.Data:
				seen[key{d[0].AssetType, "trade"}] = true
			case *orderbook.Depth:
				// A REST synchronised book holds far more levels than one event carries
				if book, err := d.Retrieve(); err == nil && len(book.Bids) > 100 {
					seen[key{book.Asset, "orderbook"}] = true
				}
			case error:
				assert.NoError(t, d, "the live streams should not relay errors")
			}
		case <-deadline:
			require.Failf(t, "live streams must deliver every default stream", "seen %v of %v", seen, want)
		}
	}
}

func TestProcessFuturesAccountUpdate(t *testing.T) {
	t.Parallel()
	for i := range balanceEvents {
		tc := &balanceEvents[i]
		if tc.a == asset.Options {
			continue
		}
		t.Run(tc.a.String(), func(t *testing.T) {
			t.Parallel()
			testBalanceEventOrdering(t, tc)
			t.Run("mixed currency freshness", func(t *testing.T) {
				t.Parallel()
				// An event older than an earlier event of one of its currencies stores only its other currencies
				ex := newTradingTestExchange(t, serveBalanceRefreshReplies(t))
				require.NoError(t, tc.processedBy(ex)(t.Context(), tc.walletEvent(tc.eventTotal)), "the first event must be processed")
				relayedPayloads(ex)
				data := fmt.Appendf(nil, `{"e":"ACCOUNT_UPDATE","T":1791299999000,"a":{"B":[{"a":%q,"wb":"1"},{"a":%q,"wb":"3"}]}}`, tc.code.String(), tc.restOnly.String())
				require.NoError(t, tc.processedBy(ex)(t.Context(), data), "the mixed event must be processed")
				assert.Equal(t, tc.eventTotal, storedBalance(t, ex, tc.a, tc.code).Total, "a currency with a later event should keep that event's balance")
				assert.Equal(t, 3.0, storedBalance(t, ex, tc.a, tc.restOnly).Total, "the current currency should update")
				require.Len(t, ex.Websocket.DataHandler.C, 1, "only one balance payload must be relayed")
				relayed, ok := (<-ex.Websocket.DataHandler.C).Data.(accounts.SubAccounts)
				require.True(t, ok, "the payload must hold balances")
				require.Len(t, relayed, 1, "one sub-account must be relayed")
				assert.Len(t, relayed[0].Balances, 1, "only the current currency should be relayed")
				assert.Contains(t, relayed[0].Balances, tc.restOnly, "the relay should include the current currency")
			})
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
			ex := newTradingTestExchange(t, serveBalanceRefreshReplies(t))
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
		ex := newTradingTestExchange(t, serveBalanceRefreshReplies(t))
		ex.SkipAuthCheck = false
		event := accounts.NewSubAccount(asset.Spot, "")
		event.Balances.Set(currency.BTC, accounts.Balance{Total: 1})
		event.Balances.Set(currency.EMPTYCODE, accounts.Balance{Total: 1})
		err := ex.saveEventBalances(t.Context(), event)
		assert.ErrorIs(t, err, exchange.ErrAuthenticationSupportNotEnabled, "saveEventBalances should return the save's error")
		assert.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "saveEventBalances should return the error of the balance it left out as well")
	})
}

// testRESTBalanceSnapshotOrdering checks that an older REST reply cannot replace a newer accepted snapshot.
func testRESTBalanceSnapshotOrdering(t *testing.T, refresh bool) {
	t.Helper()
	for i := range balanceEvents {
		tc := &balanceEvents[i]
		t.Run(tc.a.String(), func(t *testing.T) {
			t.Parallel()
			var older atomic.Bool
			ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				reply := balanceRefreshReplies[r.URL.Path]
				if older.Load() {
					reply = strings.ReplaceAll(reply, "1791300000000", "1791299999000")
					field := "availableBalance"
					if tc.a == asset.Options {
						field = "available"
					}
					reply = strings.Replace(reply, `"`+field+`":"`+strconv.FormatFloat(tc.restFree, 'f', -1, 64)+`"`, `"`+field+`":"0"`, 1)
				}
				_, err := w.Write([]byte(reply))
				assert.NoError(t, err, "the snapshot should be written")
			})
			_, err := ex.UpdateAccountBalances(t.Context(), tc.a)
			require.NoError(t, err, "the newer snapshot must load")
			before := storedBalance(t, ex, tc.a, tc.code)
			older.Store(true)
			if refresh {
				lagging, err := ex.refreshAvailableBalances(t.Context(), tc.a)
				require.NoError(t, err, "the older refresh must return")
				assert.True(t, lagging, "an older snapshot should trigger another refresh")
			} else {
				_, err := ex.UpdateAccountBalances(t.Context(), tc.a)
				require.NoError(t, err, "the older poll must return")
			}
			assert.Equal(t, before, storedBalance(t, ex, tc.a, tc.code), "the older reply should preserve every stored balance field")
		})
	}
}

func TestStoreBalanceEvent(t *testing.T) {
	t.Parallel()
	base := time.UnixMilli(1791300000000)
	both := map[*currency.Item]bool{currency.BTC.Item: true, currency.ETH.Item: true}
	// An event is held back only by an earlier event of its currency, whose transaction time is on its clock; REST
	// update times are not, so no REST snapshot holds an event back
	for _, tc := range []struct {
		name        string
		snapshot    time.Time
		btc         time.Time
		eth         time.Time
		event       time.Time
		btcPrevious time.Time
		ethPrevious time.Time
		// anotherAccount is the time of another account's event of both currencies
		anotherAccount time.Time
		storeErr       error
		expected       map[*currency.Item]bool
	}{
		{name: "no recorded time", event: base, expected: both},
		{name: "account snapshot newer", snapshot: base.Add(time.Millisecond), event: base, expected: both},
		{name: "currency snapshots newer", btc: base.Add(time.Millisecond), eth: base.Add(time.Millisecond), event: base, expected: both},
		{name: "previous events newer", btcPrevious: base.Add(time.Millisecond), ethPrevious: base.Add(time.Millisecond), event: base},
		{name: "previous event times differ", btcPrevious: base.Add(time.Millisecond), ethPrevious: base.Add(-time.Millisecond), event: base, expected: map[*currency.Item]bool{currency.ETH.Item: true}},
		{name: "same previous millisecond", btcPrevious: base, ethPrevious: base, event: base, expected: both},
		{name: "another account's event newer", anotherAccount: base.Add(time.Millisecond), event: base, expected: both},
		{name: "store error", event: base, storeErr: accounts.ErrNoBalances, expected: both},
	} {
		for _, configured := range []bool{true, false} {
			t.Run(tc.name+map[bool]string{true: ", configured account", false: ", context's account"}[configured], func(t *testing.T) {
				t.Parallel()
				ex := newTradingTestExchange(t, func(_ http.ResponseWriter, _ *http.Request) {
					assert.Fail(t, "no REST request should be needed while disconnected")
				})
				ctx, creds, other := t.Context(), &accounts.Credentials{Key: "test-key", Secret: "test-secret"}, &accounts.Credentials{Key: "other-key", Secret: "other-secret"}
				if configured {
					ex.SetCredentials(creds)
				} else {
					ex.SetCredentials(other)
					ctx = accounts.DeployCredentialsToContext(ctx, creds)
				}
				state := ex.balanceRefresh.stateOf(creds, asset.USDTMarginedFutures)
				state.snapshotTime = tc.snapshot
				state.currencySnapshotTimes = map[*currency.Item]time.Time{currency.BTC.Item: tc.btc, currency.ETH.Item: tc.eth}
				state.eventTimes = map[*currency.Item]time.Time{currency.BTC.Item: tc.btcPrevious, currency.ETH.Item: tc.ethPrevious}
				ex.recordBalanceEvent(other, asset.USDTMarginedFutures, tc.anotherAccount, currency.BTC, currency.ETH)
				var got map[*currency.Item]bool
				err := ex.storeBalanceEvent(ctx, asset.USDTMarginedFutures, tc.event, []currency.Code{currency.BTC, currency.ETH}, func(ctx context.Context, account *accounts.Credentials, accepted map[*currency.Item]bool) error {
					got = accepted
					ex.SetCredentials(other)
					assert.Equal(t, creds, account, "the store should be given the event's account")
					signer, err := ex.GetCredentials(ctx)
					assert.NoError(t, err, "GetCredentials should not error")
					assert.Equal(t, creds, signer, "the store's context should carry the event's account, whichever one is configured since")
					if ex.balanceRefresh.storeMu.TryLock() {
						ex.balanceRefresh.storeMu.Unlock()
						assert.Fail(t, "the store should hold the balance lock")
					}
					return tc.storeErr
				})
				if tc.storeErr != nil {
					require.ErrorIs(t, err, tc.storeErr, "the store error must be returned")
				} else {
					require.NoError(t, err, "storing accepted balances must succeed")
				}
				assert.Equal(t, tc.expected, got, "only current currencies should reach the store")
				times := ex.balanceEventTimes(creds, asset.USDTMarginedFutures)
				previous := map[*currency.Item]time.Time{currency.BTC.Item: tc.btcPrevious, currency.ETH.Item: tc.ethPrevious}
				for _, c := range []currency.Code{currency.BTC, currency.ETH} {
					t.Run(c.String(), func(t *testing.T) {
						t.Parallel()
						expected := previous[c.Item]
						if tc.expected[c.Item] {
							expected = tc.event
						}
						assert.Equal(t, expected, times[c.Item], "only accepted currencies should advance their event time")
					})
				}
			})
		}
	}

	t.Run("no usable credentials", func(t *testing.T) {
		t.Parallel()
		ex := newTradingTestExchange(t, func(http.ResponseWriter, *http.Request) {})
		ex.SkipAuthCheck = false
		err := ex.storeBalanceEvent(t.Context(), asset.USDTMarginedFutures, base, []currency.Code{currency.BTC}, func(context.Context, *accounts.Credentials, map[*currency.Item]bool) error {
			assert.Fail(t, "an event should not be stored without an account to store it for")
			return nil
		})
		assert.ErrorIs(t, err, exchange.ErrAuthenticationSupportNotEnabled, "storeBalanceEvent should return the credentials' error")
	})
}

func TestStateOf(t *testing.T) {
	t.Parallel()
	var r balanceRefresher
	creds := accounts.Credentials{Key: "test-key", Secret: "test-secret"}
	state := r.stateOf(&creds, asset.Options)
	require.NotNil(t, state, "stateOf must add an account's state on first use")
	same := creds
	assert.Same(t, state, r.stateOf(&same, asset.Options), "stateOf should return the state it added")
	other, subAccount := creds, creds
	other.Key, subAccount.SubAccount = "other-key", "sub"
	assert.NotSame(t, state, r.stateOf(&other, asset.Options), "another account should have a state of its own")
	assert.NotSame(t, state, r.stateOf(&subAccount, asset.Options), "a sub-account should have a state of its own")
	assert.NotSame(t, state, r.stateOf(&creds, asset.Spot), "another asset should have a state of its own")
	assert.Same(t, state, r.stateOf(&creds, asset.Options), "stateOf should keep each state")
	assert.Len(t, r.states, 4, "stateOf should add each state once")
	t.Run("callers hold the lock", func(t *testing.T) {
		t.Parallel()
		// Each asset's user data stream has a reader of its own, so two assets' accounts can add their first states at the
		// same time, or one can count the events as the other records one, which the race detector reports of a caller
		// without the lock
		for name, first := range map[string]func(*testing.T, *Exchange){
			"refreshBalances": func(t *testing.T, ex *Exchange) {
				t.Helper()
				ex.refreshBalances(t.Context(), asset.USDTMarginedFutures, true)
			},
			"runBalanceRefresh": func(t *testing.T, ex *Exchange) {
				t.Helper()
				for range 2 { // The second event asks for another refresh as the first one's starts
					ex.refreshBalances(t.Context(), asset.USDTMarginedFutures, true)
				}
			},
			"recordBalanceSnapshot": func(t *testing.T, ex *Exchange) {
				t.Helper()
				ex.recordBalanceSnapshot(t.Context(), asset.USDTMarginedFutures, time.Now(), nil, false)
			},
			"balanceSnapshotTime": func(t *testing.T, ex *Exchange) {
				t.Helper()
				ex.balanceSnapshotTime(ex.GetDefaultCredentials(), asset.USDTMarginedFutures)
			},
			"balanceEventTimes": func(t *testing.T, ex *Exchange) {
				t.Helper()
				ex.balanceEventTimes(ex.GetDefaultCredentials(), asset.USDTMarginedFutures)
			},
			"balanceUpdatesRecorded": func(t *testing.T, ex *Exchange) {
				t.Helper()
				ex.balanceUpdatesRecorded()
			},
			"contradictedBalances": func(t *testing.T, ex *Exchange) {
				t.Helper()
				ex.contradictedBalances(t.Context(), asset.USDTMarginedFutures, accounts.NewSubAccount(asset.USDTMarginedFutures, ""), nil, time.Time{}, 0)
			},
			"recordBalanceEvent": func(t *testing.T, ex *Exchange) {
				t.Helper()
				ex.recordBalanceEvent(ex.GetDefaultCredentials(), asset.USDTMarginedFutures, time.Now(), currency.USDT)
			},
			"keepStreamedSpotBalances": func(t *testing.T, ex *Exchange) {
				t.Helper()
				ex.keepStreamedSpotBalances(t.Context(), accounts.NewSubAccount(asset.Spot, ""), nil, time.Now(), 0)
			},
			"keepStreamedBalances": func(t *testing.T, ex *Exchange) {
				t.Helper()
				ex.keepStreamedBalances(t.Context(), asset.USDTMarginedFutures, accounts.NewSubAccount(asset.USDTMarginedFutures, ""), map[*currency.Item]time.Time{}, time.Time{}, 0)
			},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ex := newTradingTestExchange(t, serveBalanceRefreshReplies(t))
				running := connectBalanceRefreshes(t, ex)
				var worked sync.WaitGroup
				worked.Add(2)
				start := make(chan struct{})
				for _, work := range []func(){
					func() { first(t, ex) },
					func() {
						ex.refreshBalances(t.Context(), asset.CoinMarginedFutures, true)
						ex.recordBalanceEvent(ex.GetDefaultCredentials(), asset.CoinMarginedFutures, time.Now(), currency.BTC)
					},
				} {
					go func() {
						<-start
						work()
						worked.Done()
						worked.Wait() // The race detector can miss what a goroutine wrote once it has ended
					}()
				}
				close(start)
				worked.Wait()
				require.Eventually(t, func() bool { return !running(asset.USDTMarginedFutures) && !running(asset.CoinMarginedFutures) }, 30*time.Second, time.Millisecond, "the refreshes must finish")
			})
		}
		t.Run("refreshAvailableBalances", func(t *testing.T) {
			t.Parallel()
			// It adds its state after its request, so the other asset's is added while the request is answered, by a
			// goroutine that outlives the refresh
			reply := serveBalanceRefreshReplies(t)
			refreshed := make(chan struct{})
			defer close(refreshed)
			var ex *Exchange
			ex = newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				go func() {
					ex.balanceSnapshotTime(ex.GetDefaultCredentials(), asset.CoinMarginedFutures)
					<-refreshed
				}()
				time.Sleep(20 * time.Millisecond)
				reply(w, r)
			})
			_, err := ex.refreshAvailableBalances(t.Context(), asset.USDTMarginedFutures)
			require.NoError(t, err, "refreshAvailableBalances must not error")
		})
	})
}

func TestWithBalanceStore(t *testing.T) {
	t.Parallel()
	held := func(mu *sync.Mutex) bool {
		if !mu.TryLock() {
			return true
		}
		mu.Unlock()
		return false
	}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "stored"},
		{name: "store failure", err: accounts.ErrNoBalances},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			var calls int
			err := ex.withBalanceStore(func() error {
				calls++
				assert.True(t, held(&ex.balanceRefresh.storeMu), "the balance store lock should be held while the balances are stored")
				assert.False(t, held(&ex.balanceRefresh.mu), "the refresher's own lock should be left for the store to take")
				return tc.err
			})
			assert.Equal(t, tc.err, err, "withBalanceStore should return the store's error as it is")
			assert.Equal(t, 1, calls, "withBalanceStore should store once")
			assert.False(t, held(&ex.balanceRefresh.storeMu), "the balance store lock should be let go of once the balances are stored")
		})
	}
	t.Run("panic", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		assert.Panics(t, func() { _ = ex.withBalanceStore(func() error { panic("store failure") }) }, "withBalanceStore should not hide a panic")
		assert.False(t, held(&ex.balanceRefresh.storeMu), "the balance store lock should be let go of after a panic")
	})
	t.Run("one store at a time", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.balanceRefresh.storeMu.Lock()
		stored := make(chan error, 1)
		go func() { stored <- ex.withBalanceStore(func() error { return nil }) }()
		select {
		case <-stored:
			require.FailNow(t, "a store must wait for the one before it")
		case <-time.After(50 * time.Millisecond):
		}
		ex.balanceRefresh.storeMu.Unlock()
		receiveNoError(t, stored, "a store must go ahead once the one before it ends")
	})
	t.Run("exchanges apart", func(t *testing.T) {
		t.Parallel()
		assert.NoError(t, new(Exchange).withBalanceStore(func() error {
			stored := make(chan error, 1)
			go func() { stored <- new(Exchange).withBalanceStore(func() error { return nil }) }()
			receiveNoError(t, stored, "another exchange's store must not wait")
			return nil
		}), "withBalanceStore should not error")
	})
}

func TestRecordBalanceEvent(t *testing.T) { //nolint:tparallel // the cases record events on one exchange, so they run in order while the test runs in parallel
	t.Parallel()
	base := time.UnixMilli(1791300000000)
	ex := new(Exchange)
	creds := &accounts.Credentials{Key: "test-key", Secret: "test-secret"}
	usdtMargined := map[*currency.Item]time.Time{currency.BTC.Item: base, currency.ETH.Item: base.Add(time.Millisecond)}
	usdtMarginedNumbers := map[*currency.Item]uint64{currency.BTC.Item: 2, currency.ETH.Item: 3}
	for _, tc := range []struct {
		name    string
		a       asset.Item
		time    time.Time
		codes   []currency.Code
		times   map[*currency.Item]time.Time
		numbers map[*currency.Item]uint64
	}{
		{
			name: "first event", a: asset.USDTMarginedFutures, time: base, codes: []currency.Code{currency.BTC, currency.ETH},
			times:   map[*currency.Item]time.Time{currency.BTC.Item: base, currency.ETH.Item: base},
			numbers: map[*currency.Item]uint64{currency.BTC.Item: 1, currency.ETH.Item: 1},
		},
		// A second event in a currency's latest millisecond leaves its time as it is but numbers it again, so that a poll
		// can tell the two events apart
		{
			name: "second event in the same millisecond", a: asset.USDTMarginedFutures, time: base, codes: []currency.Code{currency.BTC},
			times:   map[*currency.Item]time.Time{currency.BTC.Item: base, currency.ETH.Item: base},
			numbers: map[*currency.Item]uint64{currency.BTC.Item: 2, currency.ETH.Item: 1},
		},
		{
			name: "later event of one currency", a: asset.USDTMarginedFutures, time: base.Add(time.Millisecond), codes: []currency.Code{currency.ETH},
			times: usdtMargined, numbers: usdtMarginedNumbers,
		},
		{
			name: "another asset's event", a: asset.Options, time: base, codes: []currency.Code{currency.USDT},
			times:   map[*currency.Item]time.Time{currency.USDT.Item: base},
			numbers: map[*currency.Item]uint64{currency.USDT.Item: 4},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex.recordBalanceEvent(creds, tc.a, tc.time, tc.codes...)
			assert.Equal(t, tc.times, ex.balanceEventTimes(creds, tc.a), "each currency should keep its latest event time")
			assert.Equal(t, tc.numbers, ex.balanceRefresh.stateOf(creds, tc.a).eventNumbers, "each currency the event reports should take its number")
		})
	}
	ex.recordBalanceEvent(&accounts.Credentials{Key: "other-key", Secret: "other-secret"}, asset.USDTMarginedFutures, base.Add(time.Second), currency.BTC)
	assert.Equal(t, usdtMargined, ex.balanceEventTimes(creds, asset.USDTMarginedFutures), "another asset's or account's event should leave the first asset's times alone")
	assert.Equal(t, usdtMarginedNumbers, ex.balanceRefresh.stateOf(creds, asset.USDTMarginedFutures).eventNumbers, "another asset's or account's event should leave the first asset's numbers alone")
}

func TestBalanceUpdatesRecorded(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	creds := &accounts.Credentials{Key: "test-key", Secret: "test-secret"}
	assert.Zero(t, ex.balanceUpdatesRecorded(), "nothing should be counted before an event or a snapshot is recorded")
	ex.recordBalanceEvent(creds, asset.USDTMarginedFutures, time.UnixMilli(1791300000000), currency.USDT, currency.BNB)
	assert.Equal(t, uint64(1), ex.balanceUpdatesRecorded(), "an event reporting two currencies should count once")
	ex.recordBalanceEvent(creds, asset.CoinMarginedFutures, time.UnixMilli(1791300000000), currency.BTC)
	assert.Equal(t, uint64(2), ex.balanceUpdatesRecorded(), "each asset's events should count towards the one total")
	ex.SkipAuthCheck = true
	ex.recordBalanceSnapshot(accounts.DeployCredentialsToContext(t.Context(), creds), asset.Margin, time.Time{}, nil, false)
	assert.Equal(t, uint64(3), ex.balanceUpdatesRecorded(), "a snapshot should count like an event")
	// A poll reads the count while the user data streams record events
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			var last uint64
			for range 50 {
				ex.recordBalanceEvent(creds, asset.Options, time.UnixMilli(1791300000000), currency.USDT)
				count := ex.balanceUpdatesRecorded()
				assert.Greater(t, count, last, "the count should rise with each event recorded")
				last = count
			}
		})
	}
	wg.Wait()
	assert.Equal(t, uint64(203), ex.balanceUpdatesRecorded(), "every event recorded beside the reads should be counted")
}

func TestBalanceEventTimes(t *testing.T) {
	t.Parallel()
	base := time.UnixMilli(1791300000000)
	ex, otherExchange := new(Exchange), new(Exchange)
	creds, other := &accounts.Credentials{Key: "test-key", Secret: "test-secret"}, &accounts.Credentials{Key: "other-key", Secret: "other-secret"}
	assert.Empty(t, ex.balanceEventTimes(creds, asset.USDTMarginedFutures), "an asset without events should have no times")
	require.True(t, ex.balanceRefresh.mu.TryLock(), "reading the times must let go of the lock")
	ex.balanceRefresh.mu.Unlock()
	ex.recordBalanceEvent(creds, asset.USDTMarginedFutures, base, currency.BTC, currency.ETH)
	ex.recordBalanceEvent(creds, asset.USDTMarginedFutures, base.Add(time.Second), currency.ETH)
	ex.recordBalanceEvent(creds, asset.USDTMarginedFutures, base.Add(-time.Second), currency.BTC, currency.USDT)
	ex.recordBalanceEvent(creds, asset.CoinMarginedFutures, base.Add(time.Minute), currency.BTC)
	ex.recordBalanceEvent(creds, asset.Options, time.Time{}, currency.USDT)
	ex.recordBalanceEvent(other, asset.USDTMarginedFutures, base.Add(time.Hour), currency.BTC)
	otherExchange.recordBalanceEvent(creds, asset.USDTMarginedFutures, base.Add(time.Hour), currency.BTC)
	usdtMargined := map[*currency.Item]time.Time{currency.BTC.Item: base, currency.ETH.Item: base.Add(time.Second), currency.USDT.Item: base.Add(-time.Second)}
	coinMargined := map[*currency.Item]time.Time{currency.BTC.Item: base.Add(time.Minute)}
	assert.Equal(t, usdtMargined, ex.balanceEventTimes(creds, asset.USDTMarginedFutures), "each currency should have the time of its latest event, which an earlier one leaves as it is")
	assert.Equal(t, coinMargined, ex.balanceEventTimes(creds, asset.CoinMarginedFutures), "each asset should have times of its own")
	assert.Empty(t, ex.balanceEventTimes(creds, asset.Options), "an event without a time should leave its currency without one")
	assert.Empty(t, ex.balanceEventTimes(creds, asset.Margin), "an asset without events should have no times beside those that have")
	assert.Equal(t, map[*currency.Item]time.Time{currency.BTC.Item: base.Add(time.Hour)}, ex.balanceEventTimes(other, asset.USDTMarginedFutures), "another account should have times of its own")
	assert.Equal(t, map[*currency.Item]time.Time{currency.BTC.Item: base.Add(time.Hour)}, otherExchange.balanceEventTimes(creds, asset.USDTMarginedFutures), "another exchange should have times of its own")

	times := ex.balanceEventTimes(creds, asset.USDTMarginedFutures)
	ex.recordBalanceEvent(creds, asset.USDTMarginedFutures, base.Add(time.Hour), currency.BTC, currency.BNB)
	assert.Equal(t, usdtMargined, times, "a later event should not change the times returned before it")
	clear(times)
	assert.Equal(t, map[*currency.Item]time.Time{
		currency.BTC.Item: base.Add(time.Hour), currency.ETH.Item: base.Add(time.Second), currency.USDT.Item: base.Add(-time.Second), currency.BNB.Item: base.Add(time.Hour),
	}, ex.balanceEventTimes(creds, asset.USDTMarginedFutures), "changing the times returned should not change the recorded ones")

	t.Run("beside events being recorded", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.balanceRefresh.mu.Lock()
		read := make(chan map[*currency.Item]time.Time, 1)
		go func() { read <- ex.balanceEventTimes(creds, asset.USDTMarginedFutures) }()
		select {
		case <-read:
			require.FailNow(t, "the times must not be read while an event is recorded")
		case <-time.After(50 * time.Millisecond):
		}
		ex.balanceRefresh.stateOf(creds, asset.USDTMarginedFutures).eventTimes[currency.BTC.Item] = base
		ex.balanceRefresh.mu.Unlock()
		select {
		case times := <-read:
			assert.Equal(t, map[*currency.Item]time.Time{currency.BTC.Item: base}, times, "the times should include the event recorded before they are read")
		case <-time.After(30 * time.Second):
			require.FailNow(t, "the times must be read once the event is recorded")
		}
	})
}

func TestRecordBalanceSnapshot(t *testing.T) {
	t.Parallel()
	base := time.UnixMilli(1791300000000)
	for _, tc := range []struct {
		name           string
		otherAccount   bool
		noCredentials  bool
		contextOnly    bool
		invalidContext bool
	}{
		{name: "configured account"},
		{name: "different account", otherAccount: true},
		{name: "credentials unavailable", noCredentials: true},
		{name: "context credentials without a configured account", noCredentials: true, contextOnly: true},
		{name: "invalid contextual credentials", invalidContext: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTradingTestExchange(t, func(_ http.ResponseWriter, _ *http.Request) {
				assert.Fail(t, "recording a snapshot should send no request")
			})
			ctx := t.Context()
			if tc.otherAccount {
				ctx = accounts.DeployCredentialsToContext(ctx, &accounts.Credentials{Key: "other-key", Secret: "other-secret"})
			}
			if tc.noCredentials {
				ex.SkipAuthCheck = false
				ex.SetCredentials(nil)
				if tc.contextOnly {
					ctx = accounts.DeployCredentialsToContext(ctx, &accounts.Credentials{Key: "context-key", Secret: "context-secret"})
				}
			}
			if tc.invalidContext {
				ctx = context.WithValue(ctx, accounts.ContextCredentialsFlag, "invalid")
			}
			ex.recordBalanceSnapshot(ctx, asset.Options, base, map[*currency.Item]time.Time{currency.BTC.Item: base, currency.ETH.Item: base.Add(time.Millisecond)}, false)
			ex.recordBalanceSnapshot(ctx, asset.Options, base.Add(-time.Millisecond), map[*currency.Item]time.Time{currency.BTC.Item: base.Add(-time.Millisecond)}, false)
			ex.recordBalanceSnapshot(ctx, asset.Options, time.Time{}, nil, false)
			if tc.noCredentials && !tc.contextOnly || tc.invalidContext {
				assert.Empty(t, ex.balanceRefresh.states, "no times should be recorded without an account")
				return
			}
			creds, err := ex.GetCredentials(ctx)
			require.NoError(t, err, "GetCredentials must not error")
			assert.Equal(t, base, ex.balanceSnapshotTime(creds, asset.Options), "an older snapshot should not lower the account watermark")
			assert.Equal(t, map[*currency.Item]time.Time{currency.BTC.Item: base, currency.ETH.Item: base.Add(time.Millisecond)}, ex.balanceRefresh.stateOf(creds, asset.Options).currencySnapshotTimes, "currency watermarks should retain the latest times independently")
			assert.Len(t, ex.balanceRefresh.states, 1, "the times should be recorded for one account")
		})
	}
	t.Run("several currencies", func(t *testing.T) {
		t.Parallel()
		ex := newTradingTestExchange(t, func(_ http.ResponseWriter, _ *http.Request) {
			assert.Fail(t, "recording a snapshot should send no request")
		})
		// The second snapshot shows a later time than the first for half of the currencies and an earlier one for the rest
		first, second, exp := make(map[*currency.Item]time.Time), make(map[*currency.Item]time.Time), make(map[*currency.Item]time.Time)
		for i := range 24 {
			c := currency.NewCode("COIN" + strconv.Itoa(i)).Item
			first[c], second[c], exp[c] = base, base.Add(-time.Second), base
			if i%2 == 0 {
				second[c], exp[c] = base.Add(time.Second), base.Add(time.Second)
			}
		}
		ex.recordBalanceSnapshot(t.Context(), asset.Options, base, first, false)
		ex.recordBalanceSnapshot(t.Context(), asset.Options, base, second, false)
		ex.recordBalanceSnapshot(t.Context(), asset.Options, base.Add(time.Millisecond), nil, false)
		assert.Equal(t, exp, ex.balanceRefresh.stateOf(ex.GetDefaultCredentials(), asset.Options).currencySnapshotTimes, "each currency should keep its latest time")
	})
	t.Run("numbers each account's latest snapshot", func(t *testing.T) {
		t.Parallel()
		ex := newTradingTestExchange(t, func(_ http.ResponseWriter, _ *http.Request) {
			assert.Fail(t, "recording a snapshot should send no request")
		})
		configured, other := ex.GetDefaultCredentials(), &accounts.Credentials{Key: "other-key", Secret: "other-secret"}
		ex.recordBalanceSnapshot(t.Context(), asset.Options, base, nil, false)
		ex.recordBalanceEvent(configured, asset.Options, base, currency.USDT)
		ex.recordBalanceSnapshot(t.Context(), asset.Options, base, nil, false)
		ex.recordBalanceSnapshot(t.Context(), asset.Margin, time.Time{}, nil, false)
		ex.recordBalanceSnapshot(accounts.DeployCredentialsToContext(t.Context(), other), asset.Options, base, nil, false)
		number := func(creds *accounts.Credentials, a asset.Item) uint64 {
			return ex.balanceRefresh.stateOf(creds, a).snapshotNumber
		}
		assert.Equal(t, uint64(3), number(configured, asset.Options), "a snapshot should be numbered after the event before it")
		assert.Equal(t, uint64(4), number(configured, asset.Margin), "a snapshot without a time should be numbered too")
		assert.Equal(t, uint64(5), number(other, asset.Options), "another account's snapshot should number its own")
		assert.Equal(t, map[*currency.Item]uint64{currency.USDT.Item: 2}, ex.balanceRefresh.stateOf(configured, asset.Options).eventNumbers, "an event should be numbered after the snapshot before it")
		ex.recordBalanceSnapshot(t.Context(), asset.Options, base.Add(time.Second), map[*currency.Item]time.Time{currency.BTC.Item: base}, true)
		assert.Equal(t, uint64(3), number(configured, asset.Options), "a snapshot stored in part should not number the account")
		assert.Equal(t, base, ex.balanceSnapshotTime(configured, asset.Options), "a snapshot stored in part should not date the account")
		ex.recordBalanceSnapshot(t.Context(), asset.Options, base, map[*currency.Item]time.Time{currency.ETH.Item: {}}, true)
		assert.Equal(t, map[*currency.Item]uint64{currency.BTC.Item: 6, currency.ETH.Item: 7}, ex.balanceRefresh.stateOf(configured, asset.Options).currencySnapshotNumbers, "a snapshot stored in part should number its own currencies alone, with an update time or without")
	})
	t.Run("leaves out what is older than the snapshot stored", func(t *testing.T) {
		t.Parallel()
		ex := newTradingTestExchange(t, func(_ http.ResponseWriter, _ *http.Request) {
			assert.Fail(t, "recording a snapshot should send no request")
		})
		older, later := base.Add(-time.Second), base.Add(time.Second)
		usdt, btc := currency.USDT.Item, currency.BTC.Item
		// An options reply shows one time for the account, and a USDⓈ-M one each currency's
		ex.recordBalanceSnapshot(t.Context(), asset.Options, base, map[*currency.Item]time.Time{usdt: base}, false)
		ex.recordBalanceSnapshot(t.Context(), asset.Options, older, map[*currency.Item]time.Time{usdt: older, btc: older}, false)
		ex.recordBalanceSnapshot(t.Context(), asset.Options, older, nil, false)
		state := ex.balanceRefresh.stateOf(ex.GetDefaultCredentials(), asset.Options)
		assert.Equal(t, uint64(1), ex.balanceUpdatesRecorded(), "an older snapshot of the account should not be counted")
		assert.Equal(t, uint64(1), state.snapshotNumber, "an older snapshot of the account should not number it")
		assert.Equal(t, base, state.snapshotTime, "an older snapshot of the account should not date it")
		assert.Equal(t, map[*currency.Item]uint64{usdt: 1}, state.currencySnapshotNumbers, "an older snapshot of the account should number no currency")
		assert.Equal(t, map[*currency.Item]time.Time{usdt: base}, state.currencySnapshotTimes, "an older snapshot of the account should date no currency")
		ex.recordBalanceSnapshot(t.Context(), asset.USDTMarginedFutures, time.Time{}, map[*currency.Item]time.Time{usdt: base, btc: base}, false)
		ex.recordBalanceSnapshot(t.Context(), asset.USDTMarginedFutures, time.Time{}, map[*currency.Item]time.Time{usdt: older, btc: later}, false)
		state = ex.balanceRefresh.stateOf(ex.GetDefaultCredentials(), asset.USDTMarginedFutures)
		assert.Equal(t, uint64(3), state.snapshotNumber, "a snapshot with an older balance should number the account")
		assert.Equal(t, map[*currency.Item]uint64{usdt: 2, btc: 3}, state.currencySnapshotNumbers, "a snapshot with an older balance should number the others alone")
		assert.Equal(t, map[*currency.Item]time.Time{usdt: base, btc: later}, state.currencySnapshotTimes, "a snapshot with an older balance should date the others alone")
	})
	t.Run("leaves out a balance older than one stored in part", func(t *testing.T) {
		t.Parallel()
		ex := newTradingTestExchange(t, func(_ http.ResponseWriter, _ *http.Request) {
			assert.Fail(t, "recording a snapshot should send no request")
		})
		usdt, between, later := currency.USDT.Item, base.Add(time.Millisecond), base.Add(time.Second)
		ex.recordBalanceSnapshot(t.Context(), asset.Options, base, map[*currency.Item]time.Time{usdt: base}, false)
		ex.recordBalanceSnapshot(t.Context(), asset.Options, later, map[*currency.Item]time.Time{usdt: later}, true)
		ex.recordBalanceSnapshot(t.Context(), asset.Options, between, map[*currency.Item]time.Time{usdt: between}, false)
		state := ex.balanceRefresh.stateOf(ex.GetDefaultCredentials(), asset.Options)
		assert.Equal(t, uint64(3), state.snapshotNumber, "a snapshot with an older balance should number the account")
		assert.Equal(t, between, state.snapshotTime, "a snapshot with an older balance should date the account")
		assert.Equal(t, map[*currency.Item]uint64{usdt: 2}, state.currencySnapshotNumbers, "a snapshot should not number its older balance")
		assert.Equal(t, map[*currency.Item]time.Time{usdt: later}, state.currencySnapshotTimes, "a snapshot should not date its older balance")
	})
	t.Run("an account configured since has times of its own", func(t *testing.T) {
		t.Parallel()
		ex := newTradingTestExchange(t, func(_ http.ResponseWriter, _ *http.Request) {
			assert.Fail(t, "recording a snapshot should send no request")
		})
		ex.recordBalanceSnapshot(t.Context(), asset.Options, base, map[*currency.Item]time.Time{currency.BTC.Item: base}, false)
		configured, creds := ex.GetDefaultCredentials(), &accounts.Credentials{Key: "new-key", Secret: "new-secret"}
		ex.SetCredentials(creds)
		older := base.Add(-time.Second)
		ex.recordBalanceSnapshot(t.Context(), asset.Options, older, map[*currency.Item]time.Time{currency.ETH.Item: older}, false)
		assert.Equal(t, older, ex.balanceSnapshotTime(creds, asset.Options), "the new account should have a snapshot time of its own")
		assert.Equal(t, map[*currency.Item]time.Time{currency.ETH.Item: older}, ex.balanceRefresh.stateOf(creds, asset.Options).currencySnapshotTimes, "the new account should have currency times of its own")
		assert.Equal(t, base, ex.balanceSnapshotTime(configured, asset.Options), "the earlier account should keep its snapshot time")
	})
}

func TestBalanceSnapshotTime(t *testing.T) {
	t.Parallel()
	snapshotTime := time.UnixMilli(1791300000000)
	for _, tc := range []struct {
		name string
		// configured is the account configured after the snapshot
		configured *accounts.Credentials
		exp        time.Time
	}{
		{name: "the configured account's snapshot", exp: snapshotTime},
		{name: "an account configured since", configured: &accounts.Credentials{Key: "new-key", Secret: "new-secret"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTradingTestExchange(t, func(_ http.ResponseWriter, _ *http.Request) {
				assert.Fail(t, "no REST request should be made")
			})
			ex.recordBalanceSnapshot(t.Context(), asset.Spot, snapshotTime, nil, false)
			if tc.configured != nil {
				ex.SetCredentials(tc.configured)
			}
			assert.Equal(t, tc.exp, ex.balanceSnapshotTime(ex.GetDefaultCredentials(), asset.Spot), "balanceSnapshotTime should return the account's own snapshot time alone")
		})
	}
}

// testBalanceEventOrdering checks that a stream event's balance is stored and relayed whatever the update time of the
// REST snapshot before it, without relying on goroutine scheduling. The transaction time is the matching engine's, and
// REST update times are not documented to keep its clock, while an event older than a snapshot is followed on its
// connection by the event of the later change the snapshot saw (see storeBalanceEvent)
func testBalanceEventOrdering(t *testing.T, event *balanceEvent) {
	t.Helper()
	for _, tc := range []struct {
		name         string
		offset       int64
		refresh      bool
		otherAccount bool
	}{
		{name: "older event after poll", offset: -1000},
		{name: "older event after refresh", offset: -1000, refresh: true},
		{name: "same millisecond event", offset: 0},
		{name: "newer event", offset: 1000},
		{name: "another account's snapshot", offset: -1000, otherAccount: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTradingTestExchange(t, serveBalanceRefreshReplies(t))
			ctx := t.Context()
			if tc.otherAccount {
				ctx = accounts.DeployCredentialsToContext(ctx, &accounts.Credentials{Key: "other-key", Secret: "other-secret"})
			}
			if tc.refresh {
				_, err := ex.refreshAvailableBalances(ctx, event.a)
				require.NoError(t, err, "the snapshot refresh must succeed")
				require.Len(t, relayedPayloads(ex), 1, "the refresh must relay the balances it stores")
			} else {
				_, err := ex.UpdateAccountBalances(ctx, event.a)
				require.NoError(t, err, "the snapshot poll must succeed")
			}
			require.NoError(t, event.processedBy(ex)(t.Context(), event.walletEventAt(event.eventTotal, 1791300000000+tc.offset)), "the event must be handled")
			assert.Equal(t, event.eventTotal, storedBalance(t, ex, event.a, event.code).Total, "the event should store its balance")
			assert.Len(t, ex.Websocket.DataHandler.C, 1, "the event's balances should be relayed")
		})
	}
	for _, tc := range []struct {
		name    string
		unnamed string
		err     error
	}{
		{name: "balances stored together"},
		{name: "balances stored together beside one that names no asset", unnamed: `{"a":"","wb":"1","b":"1"},`, err: currency.ErrCurrencyCodeEmpty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTradingTestExchange(t, serveBalanceRefreshReplies(t))
			// The event is of the context's account, which holds less margin back than the configured one
			other, store := &accounts.Credentials{Key: "other-key", Secret: "other-secret"}, new(accounts.ContextCredentialsStore)
			store.Load(other)
			ctx := context.WithValue(t.Context(), accounts.ContextCredentialsFlag, store)
			for hold, ctx := range map[float64]context.Context{0.5: t.Context(), 0.125: ctx} {
				held := accounts.NewSubAccount(event.a, "")
				held.Balances.Set(event.restOnly, accounts.Balance{Total: 1, Hold: hold, Free: 1 - hold})
				require.NoError(t, ex.Accounts.Save(ctx, accounts.SubAccounts{held}, false), "Save must not error")
			}
			var stores int
			ex.Accounts.Exchange = &storeWatchingExchange{Exchange: ex, beforeStore: func() {
				stores++
				store.Load(ex.GetDefaultCredentials()) // The event's balances are still the first account's
			}}
			payload := strings.Replace(string(event.walletEvent(event.eventTotal)), `"B":[`, `"B":[`+tc.unnamed+fmt.Sprintf(`{"a":%q,"wb":"0.25","b":"0.25"},`, event.restOnly), 1)
			require.ErrorIs(t, event.processedBy(ex)(ctx, []byte(payload)), tc.err, "the event must report an error only for the unnamed balance")
			assert.Equal(t, 1, stores, "the event's balances should be stored together")
			stored, err := ex.Accounts.CurrencyBalances(other, event.a)
			require.NoError(t, err, "CurrencyBalances must not error")
			assert.Equalf(t, event.eventTotal, stored[event.code].Total, "%s should be stored at the event's total", event.code)
			assert.Equalf(t, 0.25, stored[event.restOnly].Total, "%s should be stored at the event's total", event.restOnly)
			assert.Equalf(t, 0.125, stored[event.restOnly].Free, "%s should have the margin its account holds back kept from its free balance", event.restOnly)
		})
	}
	t.Run("relays before a refresh waiting on the balance store", func(t *testing.T) {
		t.Parallel()
		registerRelayPauseKey()
		ex := newTradingTestExchange(t, serveBalanceRefreshReplies(t))
		paused, resume := make(chan struct{}), make(chan struct{})
		ctx := &relayPauseContext{Context: t.Context(), pause: sync.OnceFunc(func() {
			close(paused)
			select {
			case <-resume:
			case <-t.Context().Done():
			}
		})}
		processed, refreshed := make(chan error, 1), make(chan error, 1)
		go func() { processed <- event.processedBy(ex)(ctx, event.walletEvent(event.restTotal)) }()
		waitFor(t, paused, "the event must start relaying its balances")
		storeHeld := !ex.balanceRefresh.storeMu.TryLock()
		if !storeHeld {
			ex.balanceRefresh.storeMu.Unlock()
		}
		assert.True(t, storeHeld, "the event should relay its balances under the balance store lock")
		go func() {
			_, err := ex.refreshAvailableBalances(t.Context(), event.a)
			refreshed <- err
		}()
		if !storeHeld {
			// A refresh free to store before the event's relay is queued relays first too
			receiveNoError(t, refreshed, "the refresh must finish")
		}
		close(resume)
		receiveNoError(t, processed, "the event must be processed")
		if storeHeld {
			receiveNoError(t, refreshed, "the refresh must finish")
		}
		relayed := relayedBalances(t, ex, event.a)
		require.Len(t, relayed, 2, "the event and the refresh must each relay the balance")
		assert.Equal(t, event.restTotal, relayed[0][event.code].Free, "the event's balance should be relayed first")
		assert.Equal(t, event.restFree, relayed[1][event.code].Free, "the refresh's balance should be relayed after the event's")
	})
}

// quotedNumber returns a number as Binance's balance replies show it
func quotedNumber(v float64) string { return strconv.Quote(strconv.FormatFloat(v, 'f', -1, 64)) }

// balanceReply returns a REST balance reply for a balance event's asset holding its currency alone. Margin replies carry
// no update time
func balanceReply(tc *balanceEvent, total, free float64, updateTime int64) string {
	totalValue, freeValue, locked := quotedNumber(total), quotedNumber(free), quotedNumber(total-free)
	switch tc.a {
	case asset.Spot:
		return fmt.Sprintf(`{"updateTime":%d,"balances":[{"asset":%q,"free":%s,"locked":%s}]}`, updateTime, tc.code, freeValue, locked)
	case asset.Margin:
		return fmt.Sprintf(`{"userAssets":[{"asset":%q,"free":%s,"locked":%s}]}`, tc.code, freeValue, locked)
	case asset.USDTMarginedFutures:
		return fmt.Sprintf(`[{"asset":%q,"balance":%s,"availableBalance":%s,"updateTime":%d}]`, tc.code, totalValue, freeValue, updateTime)
	case asset.CoinMarginedFutures:
		return fmt.Sprintf(`{"assets":[{"asset":%q,"walletBalance":%s,"availableBalance":%s,"updateTime":%d}]}`, tc.code, totalValue, freeValue, updateTime)
	default:
		return fmt.Sprintf(`{"asset":[{"asset":%q,"marginBalance":%s,"available":%s}],"time":%d}`, tc.code, totalValue, freeValue, updateTime)
	}
}

// joinBalanceReplies returns a balance reply that lists the currencies of another after its own
func joinBalanceReplies(reply, other string) string {
	end := strings.LastIndex(reply, "]")
	return reply[:end] + "," + other[strings.Index(other, "[")+1:strings.LastIndex(other, "]")] + reply[end:]
}

// emptyBalanceReply returns a REST balance reply for an asset that lists no currency. Only spot and options replies then
// carry an update time
func emptyBalanceReply(a asset.Item, updateTime int64) string {
	switch a {
	case asset.Spot:
		return fmt.Sprintf(`{"updateTime":%d,"balances":[]}`, updateTime)
	case asset.Margin:
		return `{"userAssets":[]}`
	case asset.USDTMarginedFutures:
		return `[]`
	case asset.CoinMarginedFutures:
		return `{"assets":[],"positions":[],"canTrade":true}`
	default:
		return fmt.Sprintf(`{"asset":[],"time":%d}`, updateTime)
	}
}

func TestStoredBalances(t *testing.T) {
	t.Parallel()
	ex := newTradingTestExchange(t, func(_ http.ResponseWriter, _ *http.Request) {
		assert.Fail(t, "reading the stored balances should send no request")
	})
	creds, other := ex.GetDefaultCredentials(), &accounts.Credentials{Key: "other-key", Secret: "other-secret"}
	holding := func(total float64) accounts.CurrencyBalances {
		return accounts.CurrencyBalances{currency.USDT: {Currency: currency.USDT, Total: total, Hold: total, UpdatedAt: time.UnixMilli(1791300000000)}}
	}
	cases := []struct {
		name  string
		creds *accounts.Credentials
		a     asset.Item
		id    string
		// exp is what is stored, nothing when it is nil
		exp accounts.CurrencyBalances
	}{
		{"a sub-account", creds, asset.Options, "sub-account", holding(2)},
		{"a sub-account whose ID differs in case alone", creds, asset.Options, "SUB-ACCOUNT", holding(5)},
		{"an account", creds, asset.Options, "", holding(1)},
		{"another asset", creds, asset.Spot, "", holding(3)},
		{"another account", other, asset.Options, "", holding(4)},
		{"an empty snapshot", creds, asset.Margin, "", accounts.CurrencyBalances{}},
		{"a sub-account without a snapshot", creds, asset.Options, "unknown", nil},
		{"an account without a snapshot of the asset", other, asset.Spot, "", nil},
	}
	for _, tc := range cases {
		assert.Nilf(t, ex.storedBalances(tc.creds, tc.a, tc.id), "%s should have no balances before any are stored for it", tc.name)
		if tc.exp != nil {
			subAccount := accounts.NewSubAccount(tc.a, tc.id)
			maps.Copy(subAccount.Balances, tc.exp)
			require.NoError(t, ex.Accounts.Save(accounts.DeployCredentialsToContext(t.Context(), tc.creds), accounts.SubAccounts{subAccount}, true), "Save must not error")
			assert.Equalf(t, tc.exp, ex.storedBalances(tc.creds, tc.a, tc.id), "%s should have its balances once they are stored", tc.name)
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, ex.storedBalances(tc.creds, tc.a, tc.id), "only the balances stored for the account, asset and sub-account should be returned")
		})
	}
}

func TestSameBalance(t *testing.T) {
	t.Parallel()
	wallet := accounts.Balance{Currency: currency.USDT, Total: 100, Hold: 20, Free: 80, AvailableWithoutBorrow: 70, Borrowed: 10, UpdatedAt: time.UnixMilli(1791300000000)}
	for name, tc := range map[string]struct {
		balance accounts.Balance
		change  func(*accounts.Balance)
		same    bool
	}{
		"same amounts":                 {wallet, func(*accounts.Balance) {}, true},
		"stored at another time":       {wallet, func(b *accounts.Balance) { b.UpdatedAt = time.Now() }, true},
		"without a currency or a time": {wallet, func(b *accounts.Balance) { b.Currency, b.UpdatedAt = currency.Code{}, time.Time{} }, true},
		"total":                        {wallet, func(b *accounts.Balance) { b.Total++ }, false},
		"hold":                         {wallet, func(b *accounts.Balance) { b.Hold++ }, false},
		"free":                         {wallet, func(b *accounts.Balance) { b.Free++ }, false},
		"free in an empty wallet":      {accounts.Balance{Free: 10}, func(b *accounts.Balance) { b.Free-- }, false},
		"free in a wallet below zero":  {accounts.Balance{Total: -10, Free: -3}, func(b *accounts.Balance) { b.Free-- }, false},
		"available without borrowing":  {wallet, func(b *accounts.Balance) { b.AvailableWithoutBorrow++ }, false},
		"borrowed":                     {wallet, func(b *accounts.Balance) { b.Borrowed++ }, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			other := tc.balance
			tc.change(&other)
			assert.Equal(t, tc.same, sameBalance(&tc.balance, &other), "only the amounts should be compared")
			assert.Equal(t, tc.same, sameBalance(&other, &tc.balance), "the order of the two balances should not matter")
		})
	}
}

func TestContradictedBalances(t *testing.T) {
	t.Parallel()
	updateTime := time.UnixMilli(1791300000000)
	earlier, later := updateTime.Add(-time.Millisecond), updateTime.Add(time.Millisecond)
	balance := accounts.Balance{Total: 100, Hold: 20, Free: 80}
	with := func(change func(b *accounts.Balance)) accounts.CurrencyBalances {
		b := balance
		change(&b)
		return accounts.CurrencyBalances{currency.USDT: b}
	}
	stored := accounts.CurrencyBalances{currency.USDT: balance}
	changed := with(func(b *accounts.Balance) { b.Hold, b.Free = 40, 60 })
	borrowing := func(available, borrowed float64) accounts.CurrencyBalances {
		return with(func(b *accounts.Balance) { b.AvailableWithoutBorrow, b.Borrowed = available, borrowed })
	}
	at := func(t time.Time, codes ...currency.Code) map[*currency.Item]time.Time {
		times := make(map[*currency.Item]time.Time, len(codes))
		for _, c := range codes {
			times[c.Item] = t
		}
		return times
	}
	// snapshot is what a REST reply shows: its balances, their update times and the account's. Spot and options replies
	// show the account's for every currency, USDⓈ-M and COIN-M ones each currency's alone, zero for one never updated, and
	// margin ones none, which leaves every currency's zero
	type snapshot struct {
		balances accounts.CurrencyBalances
		updated  map[*currency.Item]time.Time
		asOf     time.Time
	}
	usdt := []currency.Code{currency.USDT}
	none := time.Time{}
	for _, tc := range []struct {
		name          string
		a             asset.Item
		stored, reply snapshot
		exp           []currency.Code
	}{
		{"currency update time", asset.USDTMarginedFutures, snapshot{stored, at(updateTime, usdt...), none}, snapshot{changed, at(updateTime, usdt...), none}, usdt},
		{"account update time", asset.Spot, snapshot{stored, at(updateTime, usdt...), updateTime}, snapshot{changed, at(updateTime, usdt...), updateTime}, usdt},
		{"account update time of a refresh after the stored snapshot", asset.Options, snapshot{stored, at(updateTime, usdt...), earlier}, snapshot{changed, at(updateTime, usdt...), updateTime}, usdt},
		{"no update time", asset.Margin, snapshot{stored, at(none, usdt...), none}, snapshot{changed, at(none, usdt...), none}, usdt},
		{"no update time of the currency", asset.USDTMarginedFutures, snapshot{stored, at(none, usdt...), none}, snapshot{changed, at(none, usdt...), none}, usdt},
		{"later currency update time", asset.USDTMarginedFutures, snapshot{stored, at(updateTime, usdt...), none}, snapshot{changed, at(later, usdt...), none}, nil},
		{"earlier currency update time", asset.USDTMarginedFutures, snapshot{stored, at(updateTime, usdt...), none}, snapshot{changed, at(earlier, usdt...), none}, nil},
		{"later account update time", asset.Spot, snapshot{stored, at(updateTime, usdt...), updateTime}, snapshot{changed, at(later, usdt...), later}, nil},
		{"earlier account update time", asset.Spot, snapshot{stored, at(updateTime, usdt...), updateTime}, snapshot{changed, at(earlier, usdt...), earlier}, nil},
		{"later currency update time than a stored balance of zero", asset.USDTMarginedFutures, snapshot{accounts.CurrencyBalances{currency.USDT: {}}, at(updateTime, usdt...), none}, snapshot{changed, at(later, usdt...), none}, nil},
		{"update time of another currency", asset.USDTMarginedFutures, snapshot{stored, map[*currency.Item]time.Time{currency.USDT.Item: none, currency.BTC.Item: updateTime}, none}, snapshot{changed, at(updateTime, usdt...), none}, nil},
		{"update time in the store alone", asset.USDTMarginedFutures, snapshot{stored, at(updateTime, usdt...), none}, snapshot{changed, at(none, usdt...), none}, nil},
		{"stored balance of a currency the snapshot left out", asset.Options, snapshot{stored, at(updateTime, currency.BTC), updateTime}, snapshot{changed, at(updateTime, usdt...), updateTime}, nil},
		{"same balance", asset.Spot, snapshot{stored, at(updateTime, usdt...), updateTime}, snapshot{maps.Clone(stored), at(updateTime, usdt...), updateTime}, nil},
		{"same balance under another case of its code", asset.Spot, snapshot{stored, at(updateTime, usdt...), updateTime}, snapshot{accounts.CurrencyBalances{currency.NewCode("usdt"): balance}, at(updateTime, usdt...), updateTime}, nil},
		{"another balance under another case of its code", asset.Spot, snapshot{stored, at(updateTime, usdt...), updateTime}, snapshot{accounts.CurrencyBalances{currency.NewCode("usdt"): changed[currency.USDT]}, at(updateTime, usdt...), updateTime}, []currency.Code{currency.NewCode("usdt")}},
		{"total", asset.USDTMarginedFutures, snapshot{stored, at(updateTime, usdt...), none}, snapshot{with(func(b *accounts.Balance) { b.Total++ }), at(updateTime, usdt...), none}, usdt},
		{"hold", asset.USDTMarginedFutures, snapshot{stored, at(updateTime, usdt...), none}, snapshot{with(func(b *accounts.Balance) { b.Hold++ }), at(updateTime, usdt...), none}, usdt},
		{"free", asset.USDTMarginedFutures, snapshot{stored, at(updateTime, usdt...), none}, snapshot{with(func(b *accounts.Balance) { b.Free++ }), at(updateTime, usdt...), none}, usdt},
		{
			"free above the total", asset.USDTMarginedFutures,
			snapshot{with(func(b *accounts.Balance) { b.Hold, b.Free = 0, 120 }), at(updateTime, usdt...), none},
			snapshot{with(func(b *accounts.Balance) { b.Hold, b.Free = 0, 130 }), at(updateTime, usdt...), none},
			usdt,
		},
		{"one unit of the eighth decimal place", asset.Spot, snapshot{stored, at(updateTime, usdt...), updateTime}, snapshot{with(func(b *accounts.Balance) { b.Hold, b.Free = 20.00000001, 79.99999999 }), at(updateTime, usdt...), updateTime}, usdt},
		{"available without borrowing", asset.Margin, snapshot{borrowing(70, 10), at(none, usdt...), none}, snapshot{borrowing(71, 10), at(none, usdt...), none}, usdt},
		{"borrowed", asset.Margin, snapshot{borrowing(70, 10), at(none, usdt...), none}, snapshot{borrowing(70, 11), at(none, usdt...), none}, usdt},
		{"borrowed with no funds left", asset.Margin, snapshot{accounts.CurrencyBalances{currency.USDT: {Borrowed: 10}}, at(none, usdt...), none}, snapshot{accounts.CurrencyBalances{currency.USDT: {Borrowed: 11}}, at(none, usdt...), none}, usdt},
		{"borrowed with no funds left, of a currency the store leaves out", asset.Margin, snapshot{accounts.CurrencyBalances{}, nil, none}, snapshot{accounts.CurrencyBalances{currency.USDT: {Borrowed: 10}}, at(none, usdt...), none}, usdt},
		{"currency the reply leaves out", asset.Spot, snapshot{stored, at(updateTime, usdt...), updateTime}, snapshot{nil, nil, updateTime}, usdt},
		{"currency the store leaves out", asset.Spot, snapshot{accounts.CurrencyBalances{}, at(earlier, usdt...), updateTime}, snapshot{changed, at(updateTime, usdt...), updateTime}, usdt},
		{"currency the store leaves out at an earlier account update time", asset.Spot, snapshot{accounts.CurrencyBalances{}, nil, updateTime}, snapshot{changed, at(later, usdt...), later}, nil},
		{"currency with an update time of its own that the store leaves out", asset.USDTMarginedFutures, snapshot{accounts.CurrencyBalances{}, at(updateTime, currency.BTC), none}, snapshot{changed, at(updateTime, usdt...), none}, usdt},
		{"currency with a later update time of its own than the store left it out by", asset.USDTMarginedFutures, snapshot{accounts.CurrencyBalances{}, at(updateTime, usdt...), none}, snapshot{changed, at(later, usdt...), none}, usdt},
		{"currency without a balance that the reply leaves out", asset.Spot, snapshot{accounts.CurrencyBalances{currency.USDT: {}}, at(updateTime, usdt...), updateTime}, snapshot{nil, nil, updateTime}, nil},
		{"currency without a balance that the store leaves out", asset.Spot, snapshot{accounts.CurrencyBalances{}, nil, updateTime}, snapshot{accounts.CurrencyBalances{currency.USDT: {}}, at(updateTime, usdt...), updateTime}, nil},
		{"currency without a balance but with an update time of its own that the store leaves out", asset.USDTMarginedFutures, snapshot{accounts.CurrencyBalances{}, nil, none}, snapshot{accounts.CurrencyBalances{currency.USDT: {}}, at(updateTime, usdt...), none}, nil},
		{
			"several currencies", asset.USDTMarginedFutures,
			snapshot{accounts.CurrencyBalances{currency.USDT: balance, currency.BTC: balance, currency.ETH: balance, currency.BNB: balance}, at(updateTime, currency.USDT, currency.BTC, currency.ETH, currency.BNB), none},
			snapshot{
				accounts.CurrencyBalances{currency.USDT: changed[currency.USDT], currency.BTC: balance, currency.ETH: changed[currency.USDT], currency.BNB: changed[currency.USDT]},
				map[*currency.Item]time.Time{currency.USDT.Item: updateTime, currency.BTC.Item: updateTime, currency.ETH.Item: later, currency.BNB.Item: updateTime},
				none,
			},
			[]currency.Code{currency.USDT, currency.BNB},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTradingTestExchange(t, func(_ http.ResponseWriter, _ *http.Request) {
				assert.Fail(t, "comparing a reply with the store should send no request")
			})
			contradicted := func(ctx context.Context, a asset.Item, updatesBefore uint64) accounts.CurrencyBalances {
				subAccount := accounts.NewSubAccount(a, "")
				maps.Copy(subAccount.Balances, tc.reply.balances)
				return ex.contradictedBalances(ctx, a, subAccount, tc.reply.updated, tc.reply.asOf, updatesBefore)
			}
			// The account is the context's, not the one configured. Neither an event nor another asset's or account's snapshot
			// contradicts a reply, or hides the snapshot that does
			const otherAsset = asset.CoinMarginedFutures
			creds := &accounts.Credentials{Key: "other-key", Secret: "other-secret"}
			ctx := accounts.DeployCredentialsToContext(t.Context(), creds)
			requested := ex.balanceUpdatesRecorded()
			ex.recordBalanceEvent(creds, tc.a, updateTime, currency.USDT)
			subAccount := accounts.NewSubAccount(tc.a, "")
			maps.Copy(subAccount.Balances, tc.stored.balances)
			require.NoError(t, ex.Accounts.Save(ctx, accounts.SubAccounts{subAccount}, true), "Save must not error")
			ex.recordBalanceSnapshot(ctx, tc.a, tc.stored.asOf, tc.stored.updated, false)
			ex.recordBalanceEvent(creds, otherAsset, updateTime, currency.USDT)
			assert.Empty(t, contradicted(t.Context(), tc.a, requested), "another account's reply should not contradict the snapshot")
			assert.Empty(t, contradicted(ctx, otherAsset, requested), "another asset's reply should not contradict the snapshot")
			ex.recordBalanceSnapshot(t.Context(), tc.a, updateTime, at(updateTime, usdt...), false)
			ex.recordBalanceSnapshot(ctx, otherAsset, updateTime, at(updateTime, usdt...), false)
			exp := make(accounts.CurrencyBalances, len(tc.exp))
			for _, c := range tc.exp {
				exp[c] = ex.storedBalances(creds, tc.a, "")[c.Upper()]
			}
			assert.Equal(t, exp, contradicted(ctx, tc.a, requested), "only another balance that no update time orders should contradict the snapshot stored since the request")
			assert.Empty(t, contradicted(ctx, tc.a, ex.balanceUpdatesRecorded()), "a reply requested once the snapshot was stored should not contradict it")
			ex.SkipAuthCheck = false
			ex.SetCredentials(nil)
			assert.Empty(t, contradicted(t.Context(), tc.a, requested), "a reply without an account should contradict no snapshot")
		})
	}
	for i := range 8 {
		partial, held, recorded := i%2 == 1, i/2%2 == 1, i > 3
		t.Run(fmt.Sprintf("snapshot stored since the request, partial %t, with a currency held %t and recorded %t", partial, held, recorded), func(t *testing.T) {
			t.Parallel()
			ex := newTradingTestExchange(t, func(_ http.ResponseWriter, _ *http.Request) {
				assert.Fail(t, "comparing a reply with the store should send no request")
			})
			subAccount, reply := accounts.NewSubAccount(asset.USDTMarginedFutures, ""), accounts.NewSubAccount(asset.USDTMarginedFutures, "")
			for _, c := range []currency.Code{currency.USDT, currency.BTC} {
				subAccount.Balances.Set(c, balance)
				reply.Balances.Set(c, changed[currency.USDT])
			}
			updated := at(updateTime, currency.USDT, currency.BTC)
			ex.recordBalanceSnapshot(t.Context(), asset.USDTMarginedFutures, none, updated, false)
			requested := ex.balanceUpdatesRecorded()
			if !held {
				delete(subAccount.Balances, currency.USDT)
			}
			require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{subAccount}, true), "Save must not error")
			codes := []currency.Code{currency.BTC}
			if recorded {
				codes = append(codes, currency.USDT)
			}
			ex.recordBalanceSnapshot(t.Context(), asset.USDTMarginedFutures, none, at(updateTime, codes...), partial)
			if !recorded && !held && !partial {
				codes = append(codes, currency.USDT)
			}
			exp, stored := make(accounts.CurrencyBalances), ex.storedBalances(ex.GetDefaultCredentials(), asset.USDTMarginedFutures, "")
			for _, c := range codes {
				exp[c] = stored[c]
			}
			assert.Equal(t, exp, ex.contradictedBalances(t.Context(), asset.USDTMarginedFutures, reply, updated, none, requested), "the snapshot should count for a currency it isn't recorded for only when it is recorded whole and the store doesn't hold the currency")
			exp[currency.USDT] = stored[currency.USDT]
			assert.Equal(t, exp, ex.contradictedBalances(t.Context(), asset.USDTMarginedFutures, reply, updated, none, 0), "the snapshot before it should still count for both currencies in a reply requested before the two")
		})
	}
	for i := range 8 {
		sinceRequest, tc := i%2 == 1, []struct {
			name string
			// zero is the currency, as the reply spells it, and shared the ones that the store and the reply both list
			zero   currency.Code
			shared []currency.Code
			// recorded are the currencies that the snapshot is recorded for
			recorded []currency.Code
		}{
			{"left out", currency.BTC, usdt, usdt},
			{"left out with every other", currency.BTC, nil, nil},
			{"recorded as removed", currency.BTC, usdt, []currency.Code{currency.USDT, currency.BTC}},
			{"left out, in lower case", currency.NewCode("btc"), usdt, usdt},
		}[i/2]
		t.Run(fmt.Sprintf("zero balance of a currency that a snapshot %s, since the request %t", tc.name, sinceRequest), func(t *testing.T) {
			t.Parallel()
			ex := newTradingTestExchange(t, func(_ http.ResponseWriter, _ *http.Request) {
				assert.Fail(t, "comparing a reply with the store should send no request")
			})
			requested := ex.balanceUpdatesRecorded()
			subAccount, reply := accounts.NewSubAccount(asset.USDTMarginedFutures, ""), accounts.NewSubAccount(asset.USDTMarginedFutures, "")
			for _, c := range tc.shared {
				subAccount.Balances.Set(c, balance)
				reply.Balances.Set(c, balance)
			}
			require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{subAccount}, true), "Save must not error")
			ex.recordBalanceSnapshot(t.Context(), asset.USDTMarginedFutures, none, at(updateTime, tc.recorded...), false)
			updated, exp, expUpdated := at(earlier, append([]currency.Code{tc.zero}, tc.shared...)...), maps.Clone(reply.Balances), at(earlier, tc.shared...)
			reply.Balances.Set(tc.zero, accounts.Balance{})
			if !sinceRequest {
				requested = ex.balanceUpdatesRecorded()
				exp, expUpdated = maps.Clone(reply.Balances), maps.Clone(updated)
			}
			assert.Empty(t, ex.contradictedBalances(t.Context(), asset.USDTMarginedFutures, reply, updated, none, requested), "a balance of zero should not contradict a snapshot that leaves the currency out")
			assert.Equal(t, exp, reply.Balances, "only the zero balance of a currency left out since the request should be taken out of the reply")
			assert.Equal(t, expUpdated, updated, "only the zero balance of a currency left out since the request should not be recorded")
		})
	}
}

func TestKeepStreamedBalances(t *testing.T) {
	t.Parallel()
	// Transactions can share a millisecond, so a snapshot showing a currency at its latest event's time may predate the
	// event: the stored balance stands when that event was recorded since the poll's request or the snapshot has another
	// wallet balance, and otherwise the snapshot is taken to include the event. A snapshot is behind the stream when a
	// currency it reports predates its latest event, or shows that event's time in either of those cases
	event := balanceEvents[0]
	eventTime := time.UnixMilli(1791300000000)
	rest := accounts.Balance{Total: event.restTotal, Hold: event.restTotal - event.restFree, Free: event.restFree}
	t.Run("ignores an earlier configured account's snapshot times", func(t *testing.T) {
		t.Parallel()
		ex := newTradingTestExchange(t, func(_ http.ResponseWriter, _ *http.Request) {
			assert.Fail(t, "no REST request should be made")
		})
		ex.recordBalanceSnapshot(t.Context(), event.a, eventTime, map[*currency.Item]time.Time{event.code.Item: eventTime}, false)
		ex.SetCredentials(&accounts.Credentials{Key: "new-key", Secret: "new-secret"})
		stored := accounts.NewSubAccount(event.a, "")
		stored.Balances.Set(event.code, accounts.Balance{Total: 1, Free: 1})
		require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{stored}, true), "Save must not error")
		subAccount := accounts.NewSubAccount(event.a, "")
		subAccount.Balances.Set(event.code, rest)
		snapshot := maps.Clone(subAccount.Balances)
		ex.keepStreamedBalances(t.Context(), event.a, subAccount, map[*currency.Item]time.Time{event.code.Item: eventTime.Add(-time.Second)}, time.Time{}, ex.balanceUpdatesRecorded())
		assert.Equal(t, snapshot, subAccount.Balances, "a snapshot should not be judged against an earlier configured account's snapshot times")
	})
	for _, tc := range []struct {
		name string
		// shown is the snapshot's time for the event's currency: its update time where the snapshot reports it, and
		// otherwise the newest time the snapshot shows, another currency's update time or, with asOf, its own
		shown    time.Time
		reported bool
		asOf     bool
		// sinceRequest records the event after the poll has counted the events recorded before its request. repeated records
		// an earlier event of the same millisecond before the count, and repeatedSince one after it
		sinceRequest, repeated, repeatedSince bool
		// sameWallet makes the snapshot report the stored wallet balance, so a snapshot at the event's time includes it
		sameWallet bool
		// shows is the balance the snapshot reports, rest when nil. sameWallet takes precedence over it
		shows *accounts.Balance
		// accountTime records a refresh whose reply left the currency out after the event, at that time
		accountTime  time.Time
		kept, behind bool
	}{
		{name: "reported at the event's time, recorded since the request", shown: eventTime, reported: true, sinceRequest: true, kept: true, behind: true},
		{name: "reported at the event's time, recorded before the request", shown: eventTime, reported: true, sameWallet: true},
		{name: "reported at the event's time, its millisecond's second event recorded since the request", shown: eventTime, reported: true, sinceRequest: true, repeated: true, kept: true, behind: true},
		{name: "reported at the event's time, both events of its millisecond recorded since the request", shown: eventTime, reported: true, sinceRequest: true, repeatedSince: true, sameWallet: true, kept: true, behind: true},
		{name: "reported at the event's time with another wallet balance, recorded before the request", shown: eventTime, reported: true, kept: true, behind: true},
		{name: "reported before the event", shown: eventTime.Add(-time.Millisecond), reported: true, kept: true, behind: true},
		{name: "reported before two events recorded since the request", shown: eventTime.Add(-time.Millisecond), reported: true, sinceRequest: true, repeatedSince: true, kept: true, behind: true},
		{name: "reported without an update time", reported: true, kept: true, behind: true},
		{name: "reported after the event, recorded since the request", shown: eventTime.Add(time.Millisecond), reported: true, sinceRequest: true},
		{name: "left out at the event's time, recorded since the request", shown: eventTime, sinceRequest: true, kept: true},
		{name: "left out at the event's time, both events of its millisecond recorded since the request", shown: eventTime, sinceRequest: true, repeatedSince: true, kept: true},
		{name: "left out at the event's time, recorded before the request", shown: eventTime},
		{name: "left out after the event, recorded since the request", shown: eventTime.Add(time.Millisecond), sinceRequest: true},
		{name: "left out of a snapshot timed at the event, recorded since the request", shown: eventTime, asOf: true, sinceRequest: true, kept: true},
		{name: "left out of a snapshot timed at the event, recorded before the request", shown: eventTime, asOf: true},
		{name: "left out of a snapshot timed after the event and before a refresh that left it out too", shown: eventTime.Add(time.Millisecond), asOf: true, accountTime: eventTime.Add(2 * time.Millisecond)},
		{name: "reported in a snapshot timed after the event and before a refresh that left it out", shown: eventTime.Add(time.Millisecond), reported: true, asOf: true, accountTime: eventTime.Add(2 * time.Millisecond), kept: true},
		{name: "reported as all held in a snapshot timed after the event and before a refresh that left it out", shown: eventTime.Add(time.Millisecond), reported: true, asOf: true, shows: &accounts.Balance{Total: event.restTotal, Hold: event.restTotal}, accountTime: eventTime.Add(2 * time.Millisecond), kept: true},
		{name: "reported as available without a wallet balance in a snapshot timed after the event and before a refresh that left it out", shown: eventTime.Add(time.Millisecond), reported: true, asOf: true, shows: &accounts.Balance{Free: event.restFree}, accountTime: eventTime.Add(2 * time.Millisecond), kept: true},
		{name: "reported as emptied in a snapshot timed after the event", shown: eventTime.Add(time.Millisecond), reported: true, asOf: true, shows: &accounts.Balance{}},
		{name: "reported as emptied in a snapshot timed after the event and before a refresh that left it out", shown: eventTime.Add(time.Millisecond), reported: true, asOf: true, shows: &accounts.Balance{}, accountTime: eventTime.Add(2 * time.Millisecond)},
		{name: "reported as emptied in a snapshot timed at a refresh that left it out", shown: eventTime.Add(time.Millisecond), reported: true, asOf: true, shows: &accounts.Balance{}, accountTime: eventTime.Add(time.Millisecond)},
		{name: "reported as emptied in a snapshot timed before the event and a refresh that left it out", shown: eventTime.Add(-time.Millisecond), reported: true, asOf: true, shows: &accounts.Balance{}, accountTime: eventTime.Add(2 * time.Millisecond), kept: true, behind: true},
	} {
		// The event counts whatever an earlier snapshot recorded for the currency
		for earlier, recorded := range map[string]map[*currency.Item]time.Time{
			"":                            nil,
			", after an undated snapshot": {event.code.Item: time.Time{}},
			", after an older snapshot":   {event.code.Item: eventTime.Add(-time.Second)},
		} {
			t.Run(tc.name+earlier, func(t *testing.T) {
				t.Parallel()
				ex := newTradingTestExchange(t, func(_ http.ResponseWriter, _ *http.Request) {
					assert.Fail(t, "no REST request should be made")
				})
				ex.recordBalanceSnapshot(t.Context(), event.a, time.Time{}, recorded, true)
				if tc.repeated {
					require.NoError(t, event.processedBy(ex)(t.Context(), event.walletEvent(event.eventTotal-1)), "processing the first balance event must not error")
				}
				updatesBefore := ex.balanceUpdatesRecorded()
				if tc.repeatedSince {
					require.NoError(t, event.processedBy(ex)(t.Context(), event.walletEvent(event.eventTotal-1)), "processing the first balance event must not error")
				}
				require.NoError(t, event.processedBy(ex)(t.Context(), event.walletEvent(event.eventTotal)), "processing the balance event must not error")
				if !tc.sinceRequest {
					updatesBefore = ex.balanceUpdatesRecorded()
				}
				if !tc.accountTime.IsZero() {
					ex.recordBalanceSnapshot(t.Context(), event.a, tc.accountTime, nil, false)
				}
				streamed := storedBalance(t, ex, event.a, event.code)
				require.Equal(t, event.eventTotal, streamed.Total, "the event must store its wallet balance")
				subAccount := accounts.NewSubAccount(event.a, "")
				updated := make(map[*currency.Item]time.Time)
				var asOf time.Time
				var snapshotBalance accounts.Balance
				if tc.asOf {
					asOf = tc.shown
				}
				// A balance of zero is as good as none where a later snapshot has left the currency out
				stands := tc.reported && (tc.shows == nil || *tc.shows != accounts.Balance{} || !tc.shown.Before(tc.accountTime))
				if tc.reported {
					snapshot := rest
					switch {
					case tc.sameWallet:
						snapshot.Total = streamed.Total
					case tc.shows != nil:
						snapshot = *tc.shows
					}
					subAccount.Balances.Set(event.code, snapshot)
					if stands {
						snapshotBalance = subAccount.Balances[event.code]
					}
					updated[event.code.Item] = tc.shown
				}
				if tc.reported || !tc.asOf {
					subAccount.Balances.Set(event.restOnly, accounts.Balance{Total: event.restOnlyTotal, Free: event.restOnlyTotal})
					updated[event.restOnly.Item] = tc.shown
					if tc.reported && !tc.asOf {
						// Another currency updated later is the snapshot's newest, apart from the reported currency's own time
						updated[event.restOnly.Item] = tc.shown.Add(time.Millisecond)
					}
				}
				var behind bool
				require.NoError(t, ex.withBalanceStore(func() error {
					behind = ex.keepStreamedBalances(t.Context(), event.a, subAccount, updated, asOf, updatesBefore)
					return nil
				}), "withBalanceStore must not error")
				assert.Equal(t, tc.behind, behind, "the snapshot should report whether it is behind the stream")
				got, ok := subAccount.Balances[event.code]
				if tc.kept {
					require.True(t, ok, "the snapshot must hold the event's currency")
					assert.Equal(t, streamed, got, "the stored balance should stand")
					if tc.shown.Equal(eventTime) {
						assert.NotContains(t, updated, event.code.Item, "a balance kept at the time the snapshot shows should not be recorded as the snapshot's")
					}
					return
				}
				assert.Equal(t, stands, ok, "the snapshot should hold the event's currency only if it reports a balance that no later one leaves out")
				assert.Equal(t, snapshotBalance, got, "the balance the snapshot reports should stand")
				assert.Equal(t, tc.shown, updated[event.code.Item], "the currency should have the time the snapshot shows, its newest where it leaves the currency out")
			})
		}
	}

	t.Run("several currencies", func(t *testing.T) {
		t.Parallel()
		ex := newTradingTestExchange(t, func(_ http.ResponseWriter, _ *http.Request) {
			assert.Fail(t, "no REST request should be made")
		})
		// The currencies take turns at an event since the request at the time the snapshot shows, such an event before the
		// request with another wallet balance, an event the snapshot is later than, the same with a refresh later still, and
		// an event later than the snapshot of a currency that is no longer stored
		const streamedTotal, restTotal = 0.5, 2.0
		stored, subAccount := accounts.NewSubAccount(event.a, ""), accounts.NewSubAccount(event.a, "")
		updated, refreshed, recorded := make(map[*currency.Item]time.Time), make(map[*currency.Item]time.Time), make(map[*currency.Item]time.Time)
		exp := make(map[string]float64)
		codes := make(currency.Currencies, 30)
		for i := range codes {
			c := currency.NewCode("COIN" + strconv.Itoa(i))
			codes[i] = c
			subAccount.Balances.Set(c, accounts.Balance{Total: restTotal, Free: restTotal})
			updated[c.Item], refreshed[c.Item], exp[c.String()] = eventTime, eventTime.Add(-time.Second), streamedTotal
			switch i % 5 {
			case 2:
				updated[c.Item], exp[c.String()] = eventTime.Add(time.Second), restTotal
			case 3:
				updated[c.Item], refreshed[c.Item] = eventTime.Add(time.Second), eventTime.Add(2*time.Second)
			case 4:
				updated[c.Item] = eventTime.Add(-time.Second)
				delete(exp, c.String())
			}
			if i%5 > 1 {
				recorded[c.Item] = updated[c.Item]
			}
			if i%5 != 0 {
				ex.recordBalanceEvent(ex.GetDefaultCredentials(), event.a, eventTime, c)
			}
			if i%5 != 4 {
				stored.Balances.Set(c, accounts.Balance{Total: streamedTotal, Free: streamedTotal})
			}
		}
		ex.recordBalanceSnapshot(t.Context(), event.a, time.Time{}, refreshed, true)
		updatesBefore := ex.balanceUpdatesRecorded()
		for i := 0; i < len(codes); i += 5 {
			ex.recordBalanceEvent(ex.GetDefaultCredentials(), event.a, eventTime, codes[i])
		}
		require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{stored}, true), "Save must not error")
		require.NoError(t, ex.withBalanceStore(func() error {
			assert.True(t, ex.keepStreamedBalances(t.Context(), event.a, subAccount, updated, time.Time{}, updatesBefore), "the snapshot should be behind the stream")
			return nil
		}), "withBalanceStore must not error")
		assert.Equal(t, refreshed, ex.balanceRefresh.stateOf(ex.GetDefaultCredentials(), event.a).currencySnapshotTimes, "judging a snapshot should record no time")
		assert.Equal(t, exp, balanceTotals(subAccount.Balances), "each currency with an event or a refresh the snapshot may predate should be as stored")
		assert.Equal(t, recorded, updated, "each currency kept at the time the snapshot shows should have no time to record")
	})
	t.Run("reported at the time of two events since the request whose balances were not stored", func(t *testing.T) {
		t.Parallel()
		ex := newTradingTestExchange(t, func(_ http.ResponseWriter, _ *http.Request) {
			assert.Fail(t, "no REST request should be made")
		})
		for range 2 {
			ex.recordBalanceEvent(ex.GetDefaultCredentials(), event.a, eventTime, event.code)
		}
		subAccount := accounts.NewSubAccount(event.a, "")
		subAccount.Balances.Set(event.code, rest)
		snapshot := maps.Clone(subAccount.Balances)
		assert.True(t, ex.keepStreamedBalances(t.Context(), event.a, subAccount, map[*currency.Item]time.Time{event.code.Item: eventTime}, time.Time{}, 0), "a snapshot that may predate the events should be behind the stream")
		assert.Equal(t, snapshot, subAccount.Balances, "the snapshot should keep its balance where none is stored")
	})
	for i := range 4 {
		streamed, shown := i%2 == 0, []int{1, 10}[i/2]
		t.Run(fmt.Sprintf("several currencies left out of a reply that shows %d, some streamed %t", shown, streamed), func(t *testing.T) {
			t.Parallel()
			ex := newTradingTestExchange(t, func(_ http.ResponseWriter, _ *http.Request) {
				assert.Fail(t, "no REST request should be made")
			})
			stored, subAccount := accounts.NewSubAccount(event.a, ""), accounts.NewSubAccount(event.a, "")
			updated, exp := make(map[*currency.Item]time.Time), make(map[string]float64)
			for i := range shown {
				code := currency.NewCode("SHOWN" + strconv.Itoa(i))
				subAccount.Balances.Set(code, accounts.Balance{Total: 2, Free: 2})
				updated[code.Item], exp[code.String()] = eventTime.Add(time.Duration(-i)*time.Millisecond), 2
			}
			// The currencies the snapshot leaves out take turns at an event later than it, an earlier one, and another snapshot
			// that shows no update time for them, with a balance or a loan alone
			undated, recorded := make(map[*currency.Item]time.Time), maps.Clone(updated)
			for i := range 40 {
				code := currency.NewCode("COIN" + strconv.Itoa(i))
				balance := accounts.Balance{Total: 0.5, Free: 0.5}
				switch turn := i % 4; {
				case streamed && turn == 0:
					ex.recordBalanceEvent(ex.GetDefaultCredentials(), event.a, eventTime.Add(time.Second), code)
					exp[code.String()] = 0.5
				case streamed && turn == 1:
					ex.recordBalanceEvent(ex.GetDefaultCredentials(), event.a, eventTime.Add(-time.Second), code)
					recorded[code.Item] = eventTime
				default:
					undated[code.Item], recorded[code.Item] = time.Time{}, time.Time{}
					if turn == 3 {
						balance = accounts.Balance{Borrowed: 0.5}
					}
				}
				stored.Balances.Set(code, balance)
			}
			ex.recordBalanceSnapshot(t.Context(), event.a, time.Time{}, undated, true)
			require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{stored}, true), "Save must not error")
			require.NoError(t, ex.withBalanceStore(func() error {
				ex.keepStreamedBalances(t.Context(), event.a, subAccount, updated, time.Time{}, ex.balanceUpdatesRecorded())
				return nil
			}), "withBalanceStore must not error")
			assert.Equal(t, exp, balanceTotals(subAccount.Balances), "each currency the snapshot leaves out should be kept only where its event is later")
			assert.Equal(t, recorded, updated, "each currency the snapshot removes should be recorded, at the newest time it shows unless the currency never had one")
		})
	}
}

// balanceTotals returns each currency's total balance
func balanceTotals(balances accounts.CurrencyBalances) map[string]float64 {
	totals := make(map[string]float64, len(balances))
	for code, balance := range balances {
		totals[code.String()] = balance.Total
	}
	return totals
}

func TestOlderPollKeepsRefreshedBalance(t *testing.T) {
	t.Parallel()
	// A balance a refresh stores records its REST update time, so a poll answered with an older snapshot keeps it
	for i := range balanceEvents {
		tc := &balanceEvents[i]
		t.Run(tc.a.String(), func(t *testing.T) {
			t.Parallel()
			var older atomic.Bool
			ex := newTradingTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
				reply := balanceReply(tc, 100, 80, 1791300000000)
				if older.Load() {
					reply = balanceReply(tc, 90, 70, 1791299999000)
				}
				_, err := w.Write([]byte(reply))
				assert.NoError(t, err, "Write should not error")
			})
			_, err := ex.refreshAvailableBalances(t.Context(), tc.a)
			require.NoError(t, err, "the refresh must not error")
			require.Equal(t, 100.0, storedBalance(t, ex, tc.a, tc.code).Total, "the refresh must store a balance nothing had stored")
			older.Store(true)
			_, err = ex.UpdateAccountBalances(t.Context(), tc.a)
			require.NoError(t, err, "the older poll must not error")
			got := storedBalance(t, ex, tc.a, tc.code)
			assert.Equal(t, 100.0, got.Total, "an older poll should keep the refreshed total")
			assert.Equal(t, 80.0, got.Free, "an older poll should keep the refreshed free balance")
		})
	}
}

func TestOlderReplyKeepsRemovedCurrencyOut(t *testing.T) {
	t.Parallel()
	// A newer full snapshot that leaves a currency out removes it and records the time it was removed by, so a poll or a
	// refresh answered with an older snapshot that still lists the currency does not bring it back
	for i := range balanceEvents {
		tc := &balanceEvents[i]
		for _, refresh := range []bool{false, true} {
			t.Run(tc.a.String()+map[bool]string{false: " poll", true: " refresh"}[refresh], func(t *testing.T) {
				t.Parallel()
				var stage atomic.Int32
				ex := newTradingTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
					reply := balanceReply(tc, 100, 80, 1791300000000)
					switch stage.Load() {
					case 1:
						reply = fmt.Sprintf(tc.restOnlyReply, int64(1791300001000))
					case 2:
						reply = balanceReply(tc, 90, 70, 1791300000500)
					}
					_, err := w.Write([]byte(reply))
					assert.NoError(t, err, "Write should not error")
				})
				_, err := ex.UpdateAccountBalances(t.Context(), tc.a)
				require.NoError(t, err, "the first poll must not error")
				stage.Store(1)
				_, err = ex.UpdateAccountBalances(t.Context(), tc.a)
				require.NoError(t, err, "the newer poll must not error")
				_, err = ex.Accounts.GetBalance("", ex.GetDefaultCredentials(), tc.a, tc.code)
				require.ErrorIs(t, err, accounts.ErrNoBalances, "the newer full snapshot must remove the currency it leaves out")
				stage.Store(2)
				if refresh {
					lagging, err := ex.refreshAvailableBalances(t.Context(), tc.a)
					require.NoError(t, err, "the older refresh must not error")
					assert.True(t, lagging, "the older refresh should be asked again")
				} else {
					_, err = ex.UpdateAccountBalances(t.Context(), tc.a)
					require.NoError(t, err, "the older poll must not error")
				}
				_, err = ex.Accounts.GetBalance("", ex.GetDefaultCredentials(), tc.a, tc.code)
				assert.ErrorIs(t, err, accounts.ErrNoBalances, "an older reply should not bring back a currency a newer snapshot removed")
			})
			if !refresh {
				t.Run(tc.a.String()+" poll overlapping a refresh whose reply leaves the stored currency out too", func(t *testing.T) {
					t.Parallel()
					var requests atomic.Int32
					var ex *Exchange
					ex = newTradingTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
						reply := fmt.Sprintf(tc.restOnlyReply, int64(1791300000000))
						switch requests.Add(1) {
						case 1:
							reply = strings.ReplaceAll(balanceRefreshReplies[tc.path], "1791200000000", "1791300000000")
						case 2:
							lagging, err := ex.refreshAvailableBalances(t.Context(), tc.a)
							assert.NoError(t, err, "the refresh should not error")
							assert.False(t, lagging, "the refresh should not be asked again")
							assert.Equal(t, tc.restFree, storedBalance(t, ex, tc.a, tc.code).Free, "the refresh should leave the currency's removal to a poll")
						}
						_, err := w.Write([]byte(reply))
						assert.NoError(t, err, "Write should not error")
					})
					for range 2 {
						_, err := ex.UpdateAccountBalances(t.Context(), tc.a)
						require.NoError(t, err, "each poll must not error")
					}
					assert.Equal(t, int32(3), requests.Load(), "the poll should not ask again for a currency that both replies leave out")
					_, err := ex.Accounts.GetBalance("", ex.GetDefaultCredentials(), tc.a, tc.code)
					assert.ErrorIs(t, err, accounts.ErrNoBalances, "the poll should remove the currency")
				})
			}
			// Another snapshot, stored during the request, leaves the currency out and has the other as it is, or shows none. The
			// reply that lists both may be the older one, whatever its update time where the account has none to date the absence by
			for snapshot, stored := range map[string]struct{ refreshed, empty, event bool }{
				"a poll's snapshot":                              {},
				"a refresh's snapshot":                           {refreshed: true},
				"a refresh's snapshot of none":                   {refreshed: true, empty: true},
				"a refresh's snapshot that an event anticipated": {refreshed: true, event: true},
			} {
				if refresh && stored.refreshed {
					// An asset's refreshes run one at a time
					continue
				}
				for name, shown := range map[string]int64{"an earlier": 1791299999999, "the same": 1791300000000, "a later": 1791300000001} {
					if tc.a == asset.Options && (shown > 1791300000000 || stored.event && shown < 1791300000000) {
						continue // The account's update time tells that the reply is the later one, or behind the event
					}
					t.Run(fmt.Sprintf("%s %s of %s update time overlapping %s", tc.a, map[bool]string{false: "poll", true: "refresh"}[refresh], name, snapshot), func(t *testing.T) {
						t.Parallel()
						latest := fmt.Sprintf(tc.restOnlyReply, int64(1791300000000))
						if stored.empty {
							latest = latest[:strings.IndexByte(latest, '[')+1] + latest[strings.IndexByte(latest, ']'):]
						}
						var requests atomic.Int32
						var ex *Exchange
						ex = newTradingTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
							reply := latest
							switch requests.Add(1) {
							case 1:
								var err error
								if stored.refreshed {
									_, err = ex.refreshAvailableBalances(t.Context(), tc.a)
								} else {
									_, err = ex.UpdateAccountBalances(t.Context(), tc.a)
								}
								assert.NoError(t, err, "the other request should not error")
								reply = strings.ReplaceAll(balanceRefreshReplies[tc.path], "1791200000000", "1791300000000")
								reply = strings.Replace(reply, "1791300000000", strconv.FormatInt(shown, 10), 1)
							case 2:
								if stored.event {
									assert.NoError(t, tc.processedBy(ex)(t.Context(), tc.restOnlyEvent(tc.restOnlyTotal)), "processing the balance event should not error")
								}
							case 3:
								_, err := ex.Accounts.GetBalance("", ex.GetDefaultCredentials(), tc.a, tc.code)
								assert.ErrorIs(t, err, accounts.ErrNoBalances, "the poll should not store a currency that it asks again about")
							}
							_, err := w.Write([]byte(reply))
							assert.NoError(t, err, "Write should not error")
						})
						if refresh {
							lagging, err := ex.refreshAvailableBalances(t.Context(), tc.a)
							require.NoError(t, err, "the refresh must not error")
							assert.True(t, lagging, "the refresh should be asked again")
							assert.Equal(t, uint64(1), ex.balanceRefresh.stateOf(ex.GetDefaultCredentials(), tc.a).snapshotNumber, "a refresh that sets a currency aside should be recorded in part")
						} else {
							_, err := ex.UpdateAccountBalances(t.Context(), tc.a)
							require.NoError(t, err, "the poll must not error")
							want := int32(3)
							if tc.a == asset.Options && shown < 1791300000000 {
								want = 2
							}
							assert.Equal(t, want, requests.Load(), "the poll should ask again once, unless the account's update times tell that its reply is the older one")
						}
						_, err := ex.Accounts.GetBalance("", ex.GetDefaultCredentials(), tc.a, tc.code)
						assert.ErrorIs(t, err, accounts.ErrNoBalances, "a reply that may be the older one should not bring back a currency the stored snapshot leaves out")
					})
				}
			}
		}
	}
}

func TestBalanceEventHeldBack(t *testing.T) {
	t.Parallel()
	// An event older than the last event of each of its currencies stores and relays no balance and starts no refresh,
	// while its positions are still processed
	for i := range balanceEvents {
		tc := &balanceEvents[i]
		t.Run(tc.a.String(), func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				_, err := w.Write([]byte(balanceRefreshReplies[r.URL.Path]))
				assert.NoError(t, err, "Write should not error")
			})
			setup := ex.spotStreamConnectionSetup(ex.Config)
			setup.SubscriptionsNotRequired = true
			useMockWebsocket(t, ex, setup, func(testing.TB, []byte, *gws.Conn) error { return nil })
			require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
			ex.balanceRefresh.interval = time.Millisecond
			running := func() bool {
				ex.balanceRefresh.mu.Lock()
				defer ex.balanceRefresh.mu.Unlock()
				return ex.balanceRefresh.stateOf(ex.GetDefaultCredentials(), tc.a).running
			}
			require.NoError(t, tc.processedBy(ex)(t.Context(), tc.walletEvent(tc.restTotal)), "the first event must be processed")
			require.Eventually(t, func() bool { return requests.Load() == 1 && !running() }, 30*time.Second, time.Millisecond, "the first event's refresh must finish")
			relayedPayloads(ex)

			position := `[{"s":"BTCUSDT","pa":"1","ep":"100","cr":"0","up":"0","iw":"0","ps":"BOTH"}]`
			switch tc.a {
			case asset.CoinMarginedFutures:
				position = `[{"s":"BTCUSD_PERP","pa":"1","ep":"100","cr":"0","up":"0","iw":"0","ps":"BOTH"}]`
			case asset.Options:
				position = `[{"s":"BTC-261031-90000-C","c":"1","p":"500","a":"500"}]`
			}
			older := bytes.Replace(tc.walletEventAt(tc.eventTotal, 1791299999000), []byte(`"P":[]`), []byte(`"P":`+position), 1)
			require.NoError(t, tc.processedBy(ex)(t.Context(), older), "the held back event must be processed")
			assert.False(t, running(), "a held back event should not start a refresh")
			assert.Equal(t, int32(1), requests.Load(), "a held back event should send no request")
			assert.Equal(t, tc.restTotal, storedBalance(t, ex, tc.a, tc.code).Total, "a held back event should leave the balance as the later event stored it")
			payloads := relayedPayloads(ex)
			require.Len(t, payloads, 1, "only the held back event's positions must be relayed")
			positions, ok := payloads[0].([]futures.Position)
			require.True(t, ok, "the relayed payload must hold positions")
			assert.Len(t, positions, 1, "the held back event's position should be relayed")
		})
	}
}
