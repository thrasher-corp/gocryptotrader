package mexc

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/stream"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/mexc/mexc_proto_types"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"google.golang.org/protobuf/proto"
)

func TestAssetTypeToString(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "spot", assetTypeToString(asset.Spot), "a spot channel should be prefixed spot")
	assert.Empty(t, assetTypeToString(asset.Margin), "an asset without spot channels should take no prefix")
}

func TestChannelName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		asset    asset.Item
		channel  string
		expected string
		venue    string
	}{
		{asset.Spot, subscription.TickerChannel, channelBookTicker, "public.aggre.bookTicker.v3.api.pb"},
		{asset.Spot, subscription.OrderbookChannel, channelLimitDepthV3, "public.limit.depth.v3.api.pb"},
		{asset.Spot, subscription.AllTradesChannel, channelAggregatedDealsV3, "public.aggre.deals.v3.api.pb"},
		{asset.Spot, subscription.CandlesChannel, channelKlineV3, "public.kline.v3.api.pb"},
		{asset.Spot, subscription.MyTradesChannel, channelPrivateDealsV3, "private.deals.v3.api.pb"},
		{asset.Spot, subscription.MyOrdersChannel, channelPrivateOrdersAPI, "private.orders.v3.api.pb"},
		{asset.Spot, subscription.MyAccountChannel, channelAccountV3, "private.account.v3.api.pb"},
		{asset.Spot, subscription.HeartbeatChannel, subscription.HeartbeatChannel, subscription.HeartbeatChannel},
		{asset.Margin, subscription.TickerChannel, subscription.TickerChannel, subscription.TickerChannel},
	} {
		t.Run(tc.asset.String()+" "+tc.channel, func(t *testing.T) {
			t.Parallel()
			name := channelName(&subscription.Subscription{Asset: tc.asset, Channel: tc.channel})
			assert.Equal(t, tc.expected, name, "channelName should name a spot channel as the push handler routes it and pass any other through")
			assert.Equal(t, tc.venue, name, "channelName should name a spot channel as MEXC does and pass any other through")
		})
	}
}

// wsTestSymbol is the only pair the mock exchange enables, so every test frame carries it.
const wsTestSymbol = "BTCUSDT"

// wsPushFrame builds a protobuf push frame the way MEXC sends it: the qualified channel is the
// first field, which is also what WebsocketHandleData routes on.
func wsPushFrame(tb testing.TB, channel string, sendTime int64, body isPushBody) []byte {
	tb.Helper()
	return wsPushFrameForSymbol(tb, wsTestSymbol, channel, sendTime, body)
}

// wsPushFrameForSymbol builds a push frame for an explicit symbol, for the cases where the symbol
// itself is the subject of the test. A nil body leaves the frame without one.
func wsPushFrameForSymbol(tb testing.TB, symbol, channel string, sendTime int64, body isPushBody) []byte {
	tb.Helper()
	w := &mexc_proto_types.PushDataV3ApiWrapper{
		Channel:  channel,
		Symbol:   &symbol,
		SendTime: &sendTime,
	}
	switch b := body.(type) {
	case *mexc_proto_types.PublicAggreBookTickerV3Api:
		w.Body = &mexc_proto_types.PushDataV3ApiWrapper_PublicAggreBookTicker{PublicAggreBookTicker: b}
	case *mexc_proto_types.PublicMiniTickerV3Api:
		w.Body = &mexc_proto_types.PushDataV3ApiWrapper_PublicMiniTicker{PublicMiniTicker: b}
	case *mexc_proto_types.PublicMiniTickersV3Api:
		w.Body = &mexc_proto_types.PushDataV3ApiWrapper_PublicMiniTickers{PublicMiniTickers: b}
	case *mexc_proto_types.PublicAggreDealsV3Api:
		w.Body = &mexc_proto_types.PushDataV3ApiWrapper_PublicAggreDeals{PublicAggreDeals: b}
	case *mexc_proto_types.PublicSpotKlineV3Api:
		w.Body = &mexc_proto_types.PushDataV3ApiWrapper_PublicSpotKline{PublicSpotKline: b}
	case *mexc_proto_types.PublicAggreDepthsV3Api:
		w.Body = &mexc_proto_types.PushDataV3ApiWrapper_PublicAggreDepths{PublicAggreDepths: b}
	case *mexc_proto_types.PublicLimitDepthsV3Api:
		w.Body = &mexc_proto_types.PushDataV3ApiWrapper_PublicLimitDepths{PublicLimitDepths: b}
	case *mexc_proto_types.PublicIncreaseDepthsBatchV3Api:
		w.Body = &mexc_proto_types.PushDataV3ApiWrapper_PublicIncreaseDepthsBatch{PublicIncreaseDepthsBatch: b}
	case *mexc_proto_types.PublicBookTickerBatchV3Api:
		w.Body = &mexc_proto_types.PushDataV3ApiWrapper_PublicBookTickerBatch{PublicBookTickerBatch: b}
	case *mexc_proto_types.PrivateAccountV3Api:
		w.Body = &mexc_proto_types.PushDataV3ApiWrapper_PrivateAccount{PrivateAccount: b}
	case *mexc_proto_types.PrivateDealsV3Api:
		w.Body = &mexc_proto_types.PushDataV3ApiWrapper_PrivateDeals{PrivateDeals: b}
	case *mexc_proto_types.PrivateOrdersV3Api:
		w.Body = &mexc_proto_types.PushDataV3ApiWrapper_PrivateOrders{PrivateOrders: b}
	case nil:
	default:
		tb.Fatalf("unsupported body type %T", body)
	}
	raw, err := proto.Marshal(w)
	require.NoError(tb, err, "proto.Marshal must not error")
	return raw
}

type isPushBody any

// localVenueWait is how long tests wait for a local venue. Its answers can take seconds to be read while many tests run
// at once, as they share the CPUs and sonic, in a sonic_on build, compiles one type's decoder at a time. A connection
// allows less for one reply, as does the release of a listen key, so a test timing either against a local venue on the
// real clock runs apart from the others
const localVenueWait = 20 * time.Second

// newSpotWebsocketTestExchange returns an exchange for a spot websocket handler test, with the pair its frames carry
// enabled
func newSpotWebsocketTestExchange(t *testing.T) *Exchange {
	t.Helper()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.Name = testExchangeName(t)
	require.NoError(t, ex.setEnabledPairs(spotTradablePair), "setEnabledPairs must not error")
	return ex
}

// listenKeyQueryValue matches a listen key in a URL query
var listenKeyQueryValue = regexp.MustCompile(`listenKey=[^&\s"]+`)

// newLiveWebsocketExchange returns a live instance whose websocket connections only the calling test uses, holding the
// shared instance's credentials when access needs them. MEXC closes a spot connection holding no subscription within
// 30 seconds, as SetupWebsocket leaves the private one, and the manager then reconnects all of the instance's
// connections, closing the one a test sharing them writes to
func newLiveWebsocketExchange(t *testing.T, access liveAccess) *Exchange {
	t.Helper()
	shared := liveExchange(t, access)
	ex := newSpotWebsocketTestExchange(t)
	if access == livePublic {
		testexch.SetupWebsocket(t, ex)
	} else {
		creds, err := shared.GetCredentials(t.Context())
		require.NoError(t, err, "GetCredentials must not error")
		sharedtestvalues.SetTestCredentials(ex, creds)
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		// testexch.SetupWebsocket's steps, reporting a failed connect without its URL's listen key
		if !ex.Websocket.IsEnabled() {
			t.Skip("Websocket not enabled")
		}
		ex.Features.Subscriptions = subscription.List{}
		ex.Websocket.SetSubscriptionsNotRequired()
		ex.Websocket.DataHandler = stream.NewRelay(100000)
		if err := ex.Websocket.Connect(context.WithoutCancel(t.Context())); err != nil {
			// Disabled, or the connection monitor retries the connect once the test has stopped
			assert.NoError(t, ex.Websocket.Disable(), "Disable should not error")
			require.FailNow(t, "Connect must not error", listenKeyQueryValue.ReplaceAllString(err.Error(), "listenKey=REDACTED"))
		}
	}
	t.Cleanup(func() {
		// Disabled first, or the connection monitor reconnects to the venue once the connections are shut down
		assert.NoError(t, ex.Websocket.Disable(), "Disable should not error")
		assert.Eventually(t, func() bool {
			return !ex.Websocket.IsConnecting() && (!ex.Websocket.IsConnected() || ex.Websocket.Shutdown() == nil)
		}, 10*time.Second, 50*time.Millisecond, "the websocket should shut down")
	})
	return ex
}

func TestChannelSuffix(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "@"+miniTickerTimezone, channelSuffix(channelMiniTickerV3), "the mini ticker should take the timezone suffix the venue requires")
	assert.Empty(t, channelSuffix(channelBookTicker), "other channels should take no suffix")
}

func TestSubscriptionAccepted(t *testing.T) {
	t.Parallel()
	const ch = "spot@public.miniTicker.v3.api.pb@BTCUSDT@UTC+8"
	assert.True(t, subscriptionAccepted("SUBSCRIPTION", ch, ch), "a subscription whose channel is echoed should be accepted")
	assert.False(t, subscriptionAccepted("SUBSCRIPTION", ch, "Not Subscribed successfully! ["+ch+"].  Reason: Blocked! "), "a rejection carrying code 0 should not count as accepted")
	assert.False(t, subscriptionAccepted("UNSUBSCRIPTION", ch, "no subscription"), "an unsubscribe reply which does not echo the channel should be a rejection")
	assert.True(t, subscriptionAccepted("UNSUBSCRIPTION", ch, ch), "an unsubscribe whose channel is echoed should be accepted")
}

func TestIsSpotSubscription(t *testing.T) {
	t.Parallel()
	for _, a := range []asset.Item{asset.Spot, asset.All, asset.Empty} {
		t.Run(cmp.Or(a.String(), "empty"), func(t *testing.T) {
			t.Parallel()
			assert.Truef(t, isSpotSubscription(&subscription.Subscription{Asset: a}), "a subscription for asset %q should be expanded with the spot template", a)
		})
	}
	assert.False(t, isSpotSubscription(&subscription.Subscription{Asset: asset.Futures}), "a futures subscription should not be expanded with the spot template")
}

func TestIsSymbolChannel(t *testing.T) {
	t.Parallel()
	for channel, perSymbol := range map[string]bool{
		channelBookTicker:       true,
		channelAccountV3:        false,
		channelPrivateDealsV3:   false,
		channelPrivateOrdersAPI: false,
		channelMiniTickersV3:    false,
	} {
		t.Run(channel, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, perSymbol, isSymbolChannel(channel), "only the channels subscribed per symbol should carry one")
		})
	}
}

func TestWebsocketIntervalString(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		channel   string
		interval  kline.Interval
		exp       string
		err       error
		refusedBy string
	}{
		{channel: subscription.TickerChannel, interval: kline.HundredMilliseconds, exp: "100ms"},
		{channel: subscription.AllTradesChannel, interval: kline.FiftyMilliseconds, exp: "50ms"},
		{channel: subscription.TickerChannel, interval: kline.TenMilliseconds, exp: "10ms"},
		{channel: subscription.CandlesChannel, interval: kline.OneMin, exp: "Min1"},
		{channel: subscription.CandlesChannel, interval: kline.FifteenMin, exp: "Min15"},
		{channel: channelKlineV3, interval: kline.OneHour, exp: "Min60"},
		{channel: subscription.TickerChannel, interval: kline.TwentyMilliseconds, err: kline.ErrUnsupportedInterval},
		{channel: subscription.CandlesChannel, interval: kline.SixMonth, err: kline.ErrUnsupportedInterval},
		{channel: subscription.CandlesChannel, interval: kline.FiftyMilliseconds, err: kline.ErrUnsupportedInterval, refusedBy: channelKlineV3},
		{channel: channelKlineV3, interval: kline.HundredMilliseconds, err: kline.ErrUnsupportedInterval, refusedBy: channelKlineV3},
		{channel: subscription.TickerChannel, interval: kline.FifteenMin, err: kline.ErrUnsupportedInterval, refusedBy: channelBookTicker},
		{channel: subscription.AllTradesChannel, interval: kline.OneMin, err: kline.ErrUnsupportedInterval, refusedBy: channelAggregatedDealsV3},
	} {
		t.Run(tc.channel+" at "+tc.interval.Short(), func(t *testing.T) {
			t.Parallel()
			result, err := wsIntervalString(&subscription.Subscription{Asset: asset.Spot, Channel: tc.channel, Interval: tc.interval})
			require.ErrorIs(t, err, tc.err, "wsIntervalString must return the expected error")
			if tc.err != nil {
				assert.ErrorContains(t, err, tc.interval.String(), "wsIntervalString should name the interval it refuses")
			}
			if tc.refusedBy != "" {
				assert.ErrorContains(t, err, " for "+tc.refusedBy, "wsIntervalString should name the channel refusing an interval of the wrong kind")
			}
			assert.Equal(t, tc.exp, result, "wsIntervalString should name the interval as the channel does")
		})
	}
}

func TestGetSubscriptionTemplate(t *testing.T) {
	t.Parallel()
	t.Run("no subscription takes the spot template", func(t *testing.T) {
		t.Parallel()
		spot, err := new(Exchange).GetSubscriptionTemplate(&subscription.Subscription{Asset: asset.Spot})
		require.NoError(t, err, "GetSubscriptionTemplate must not error for spot")
		tmpl, err := new(Exchange).GetSubscriptionTemplate(nil)
		require.NoError(t, err, "GetSubscriptionTemplate must not error without a subscription")
		assert.Equal(t, spot.Root.String(), tmpl.Root.String(), "the spot template should be returned")
	})
	t.Run("all-symbols mini tickers take no symbol", func(t *testing.T) {
		t.Parallel()
		subs, err := subscription.List{{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickersV3}}.ExpandTemplates(newSpotWebsocketTestExchange(t))
		require.NoError(t, err, "ExpandTemplates must not error")
		require.Len(t, subs, 1, "the all-symbols channel must expand to a single subscription")
		assert.Equal(t, "spot@"+channelMiniTickersV3+"@"+miniTickerTimezone, subs[0].QualifiedChannel, "the channel should carry no symbol and the timezone suffix")
	})
	for interval, name := range map[kline.Interval]string{kline.HundredMilliseconds: "100ms", kline.FiftyMilliseconds: "50ms", kline.TenMilliseconds: "10ms"} {
		t.Run("ticker and trades at "+name, func(t *testing.T) {
			t.Parallel()
			subs, err := subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel, Interval: interval},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.AllTradesChannel, Interval: interval},
			}.ExpandTemplates(newSpotWebsocketTestExchange(t))
			require.NoError(t, err, "ExpandTemplates must not error")
			qualified := make([]string, 0, len(subs))
			for _, s := range subs {
				qualified = append(qualified, s.QualifiedChannel)
			}
			assert.ElementsMatch(t, []string{"spot@" + channelBookTicker + "@" + name + "@BTCUSDT", "spot@" + channelAggregatedDealsV3 + "@" + name + "@BTCUSDT"}, qualified, "the channels should carry the update interval")
		})
	}
	for _, tc := range []struct {
		channel  string
		interval kline.Interval
	}{
		{channel: subscription.TickerChannel, interval: kline.TwentyMilliseconds},
		{channel: subscription.AllTradesChannel, interval: kline.TwoHundredAndFiftyMilliseconds},
		{channel: subscription.CandlesChannel, interval: kline.TenMin},
		{channel: subscription.CandlesChannel, interval: kline.FiftyMilliseconds},
		{channel: subscription.TickerChannel, interval: kline.FifteenMin},
	} {
		t.Run(tc.channel+" at "+tc.interval.Short()+" is refused", func(t *testing.T) {
			t.Parallel()
			subs, err := subscription.List{{Enabled: true, Asset: asset.Spot, Channel: tc.channel, Interval: tc.interval}}.ExpandTemplates(newSpotWebsocketTestExchange(t))
			require.ErrorIs(t, err, kline.ErrUnsupportedInterval, "ExpandTemplates must refuse an interval the venue doesn't serve")
			assert.Empty(t, subs, "no channel should be subscribed without its interval")
		})
	}
}

func TestWebsocketDial(t *testing.T) { //nolint:tparallel // Other tests running beside it could run out its connections' reply limits, so only its cases run in parallel
	// Connects through the websocket manager to a local venue: the private channels must go over the one
	// connection dialled with a listen key, and the public channels over connections dialled without one.
	t.Run("one listen key for the private channels", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var minted int
		// keyed records, for each channel subscribed, whether each subscription went over a connection with a key
		keyed := make(map[string][]bool)
		var upgrader gws.Upgrader
		ex := newLocalVenueExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "userDataStream") {
				mu.Lock()
				if r.Method == http.MethodPost {
					minted++
				}
				mu.Unlock()
				_, _ = w.Write([]byte(`{"listenKey":"key-1"}`))
				return
			}
			c, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			withKey := r.URL.Query().Get("listenKey") != ""
			go func() {
				defer c.Close()
				for {
					_, msg, err := c.ReadMessage()
					if err != nil {
						return
					}
					var req WebsocketSubscriptionRequest
					if json.Unmarshal(msg, &req) != nil || req.Method != "SUBSCRIPTION" || len(req.Params) != 1 {
						continue
					}
					mu.Lock()
					keyed[req.Params[0]] = append(keyed[req.Params[0]], withKey)
					mu.Unlock()
					resp, err := json.Marshal(&WebsocketSubscriptionResponse{ID: req.ID, Message: req.Params[0]})
					if err != nil || c.WriteMessage(gws.TextMessage, resp) != nil {
						return
					}
				}
			}()
		}), nil)
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.MyOrdersChannel, Authenticated: true},
			// A configured subscription can leave the Authenticated flag out, and the channel still needs the key
			{Enabled: true, Asset: asset.Spot, Channel: subscription.MyTradesChannel},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.MyAccountChannel},
		}
		require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")

		want := map[string][]bool{
			"spot@public.miniTicker.v3.api.pb@BTCUSDT@UTC+8": {false},
			"spot@public.miniTicker.v3.api.pb@ETHUSDT@UTC+8": {false},
			"spot@private.orders.v3.api.pb":                  {true},
			"spot@private.deals.v3.api.pb":                   {true},
			"spot@private.account.v3.api.pb":                 {true},
		}
		subs, err := ex.generateSubscriptions(nil)
		require.NoError(t, err, "generateSubscriptions must not error after connecting")
		regenerated := make(map[string][]bool, len(subs))
		for _, s := range subs {
			regenerated[s.QualifiedChannel] = append(regenerated[s.QualifiedChannel], isPrivateChannel(s))
		}
		assert.Equal(t, want, regenerated, "generateSubscriptions should still give each topic once after connecting, private only for the private channels")
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, 1, minted, "one listen key should be minted, for the private connection")
		assert.Equal(t, want, keyed, "each channel should be subscribed once, over a connection with a listen key only if it is private")
		assert.True(t, ex.Websocket.IsConnected(), "the websocket should stay connected")
	})

	// Connects through the websocket manager to a local venue that refuses every connection dialled without a
	// listen key. The public connections are made first, so the connect fails before a key is minted: a key minted
	// first would be held after the manager rolls the connect back, until its renewer next wakes, and every retry
	// would mint another.
	t.Run("no listen key when a public connection fails", func(t *testing.T) {
		t.Parallel()
		var minted atomic.Int64
		var upgrader gws.Upgrader
		ex := newLocalVenueExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "userDataStream") {
				if r.Method == http.MethodPost {
					minted.Add(1)
				}
				_, _ = w.Write([]byte(`{"listenKey":"key-1"}`))
				return
			}
			if r.URL.Query().Get("listenKey") == "" {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			c, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				for {
					if _, _, err := c.ReadMessage(); err != nil {
						return
					}
				}
			}()
		}), nil)
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.MyOrdersChannel, Authenticated: true},
		}
		require.Error(t, ex.Websocket.Connect(t.Context()), "Connect must fail when the venue refuses the public connection")
		assert.Zero(t, minted.Load(), "no listen key should be minted when a public connection fails")
	})

	// Dialled without a key, the private connection would hold no subscription, and MEXC closes such a connection after
	// 30 seconds, which the manager answers by reconnecting every connection
	t.Run("private connection not dialled while no listen key can be minted", func(t *testing.T) {
		t.Parallel()
		handler, listenKeyRequests := countRequests(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, `{"code":700003,"msg":"listen key limit reached"}`, http.StatusBadRequest)
		})
		ex := newSignedTestExchange(t, handler)
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		first, second := &listenKeyTestConn{url: "wss://private"}, &listenKeyTestConn{url: "wss://private"}
		err := ex.wsDial(t.Context(), first, true)
		require.ErrorIs(t, err, errNoListenKey, "wsDial must refuse to dial the private connection without a listen key")
		refusal, ok := tradeRefusal(err)
		assert.True(t, ok, "the venue's refusal should be returned")
		assert.Equal(t, tradeVenueRefusal{Code: 700003, Message: "listen key limit reached"}, refusal, "the refusal should carry the venue's code and message")
		err = ex.wsDial(t.Context(), second, true)
		require.ErrorIs(t, err, errNoListenKey, "wsDial must refuse to dial the private connection without a listen key")
		assert.ErrorIs(t, err, request.ErrBadStatus, "the next dial should ask for a key again and return the venue's refusal")
		for _, conn := range []*listenKeyTestConn{first, second} {
			assert.Zero(t, conn.dials.Load(), "the private connection should not be dialled")
			assert.Equal(t, "wss://private", conn.url, "the private connection's URL should be left as it was")
		}
		assert.EqualValues(t, 2, listenKeyRequests.Load(), "each dial should ask for a listen key")
		assert.True(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "the authenticated websocket should stay usable, as the private futures channels log in with the API key")
	})

	t.Run("dialled without a listen key while the authenticated websocket can't be used", func(t *testing.T) {
		t.Parallel()
		ex := newUnsentTestExchange(t)
		ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
		conn := &listenKeyTestConn{url: "wss://private"}
		require.NoError(t, ex.wsDial(t.Context(), conn, true), "wsDial must not error")
		assert.Equal(t, int64(1), conn.dials.Load(), "the private connection should be dialled")
		assert.Equal(t, "wss://private", conn.url, "the private connection should be dialled without a listen key")
	})

	// The websocket tests connect every connection without subscriptions, the private one too, and require the connect to
	// succeed
	for _, tc := range []struct {
		name          string
		authenticated bool
		dialled       []string
		minted        int64
	}{
		{"a test connect without subscriptions dials the private connection without a key while the authenticated websocket can't be used", false, []string{"", "", "", ""}, 0},
		{"a test connect without subscriptions dials the private connection with a key while the authenticated websocket can be used", true, []string{"", "", "", "key-1"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var minted, released atomic.Int64
			ex, venue := newListenKeyVenueExchange(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodPost:
					minted.Add(1)
				case http.MethodDelete:
					released.Add(1)
				}
				_, _ = w.Write([]byte(`{"listenKey":"key-1"}`))
			})
			ex.Websocket.SetCanUseAuthenticatedEndpoints(tc.authenticated)
			testexch.SetupWebsocket(t, ex)
			assert.Equal(t, tc.dialled, venue.dialled(), "each connection should be dialled once, in setup order, with a key only for the private channels")
			// A new exchange holds no contract details and the venue serves none, so each futures connection asks for
			// all of them
			contractDetails := http.MethodGet + " /futures/api/v1/contract/detail/country"
			assert.Equal(t, []string{contractDetails, contractDetails}, venue.notFoundRequests(), "each futures connection should ask the venue's futures REST URL for every contract's details")
			assert.Equal(t, tc.minted, minted.Load(), "a listen key should be minted only when the private channels can be used")
			shutDownWebsocket(t, ex)
			assert.Equal(t, tc.minted, released.Load(), "the minted listen key should be released as the websocket shuts down")
		})
	}

	// A connect hands over the key its subscription generator minted, which the connection's renewer then owns
	for _, tc := range []struct{ name, url, dialled string }{
		{"a handed-over listen key is dialled", "wss://private", "wss://private?listenKey=key-handed-over"},
		{"a handed-over listen key joins the URL's own query", "wss://private/ws?route=spot", "wss://private/ws?listenKey=key-handed-over&route=spot"},
		{"a handed-over listen key keeps the URL's escaped query", "wss://private/ws?route=spot%26margin&tag=50%2525", "wss://private/ws?listenKey=key-handed-over&route=spot%26margin&tag=50%2525"},
		{"a handed-over listen key replaces one the URL carries", "wss://private/ws?listenKey=stale&route=spot", "wss://private/ws?listenKey=key-handed-over&route=spot"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, released := newListenKeyReleaseExchange(t)
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			handedOver := "key-handed-over"
			ex.pendingListenKey.Store(&handedOver)
			conn := &listenKeyTestConn{url: tc.url}
			ctx, cancel := context.WithCancel(t.Context())
			require.NoError(t, ex.wsDial(ctx, conn, true), "wsDial must not error")
			assert.Equal(t, int64(1), conn.dials.Load(), "the private connection should be dialled")
			assert.Equal(t, tc.dialled, conn.url, "the private connection should be dialled with the handed-over key")
			assert.Nil(t, ex.pendingListenKey.Load(), "the handed-over key should be taken by the dial")
			cancel()
			require.Eventually(t, func() bool { return len(released()) != 0 }, localVenueWait, 5*time.Millisecond, "the connection's renewer must release the handed-over key when it stops")
			assert.Equal(t, []string{handedOver}, released(), "the connection's renewer should release only the handed-over key")
		})
	}

	// The cause is wrapped, where it is one a caller can name
	for _, tc := range []struct {
		name, url string
		cause     error
	}{
		{"a handed-over listen key is released when the URL can't be parsed", "wss://private/%zz", common.ErrInvalidURL},
		{"a handed-over listen key is released when the URL's query can't be parsed", "wss://private/ws?route=spot;margin", nil},
		{"a handed-over listen key is released when the URL's query can't be unescaped", "wss://private/ws?route=%zz", url.EscapeError("%zz")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, released := newListenKeyReleaseExchange(t)
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			handedOver := "key-handed-over"
			ex.pendingListenKey.Store(&handedOver)
			conn := &listenKeyTestConn{url: tc.url}
			err := ex.wsDial(t.Context(), conn, true)
			require.ErrorContains(t, err, "error parsing the private websocket URL", "wsDial must refuse a URL it can't add the key to")
			assert.NotContains(t, err.Error(), tc.url, "the error should not quote the URL")
			if tc.cause != nil {
				assert.ErrorIs(t, err, tc.cause, "wsDial should wrap the cause")
			}
			assert.Zero(t, conn.dials.Load(), "the private connection should not be dialled")
			assert.Equal(t, tc.url, conn.url, "the private connection's URL should be left as it was")
			assert.Nil(t, ex.pendingListenKey.Load(), "the handed-over key should be taken")
			assert.Equal(t, []string{handedOver}, released(), "the handed-over key should be released")
		})
	}

	t.Run("a public dial leaves a pending listen key to the private connection", func(t *testing.T) {
		t.Parallel()
		ex, released := newListenKeyReleaseExchange(t)
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		pending := "key-pending"
		ex.pendingListenKey.Store(&pending)
		conn := &listenKeyTestConn{url: "wss://public"}
		require.NoError(t, ex.wsDial(t.Context(), conn, false), "wsDial must not error")
		assert.Equal(t, int64(1), conn.dials.Load(), "the public connection should be dialled")
		assert.Equal(t, "wss://public", conn.url, "the public connection should be dialled without a key")
		assert.Same(t, &pending, ex.pendingListenKey.Load(), "the pending key should be left for the private connection")
		assert.Empty(t, released(), "no key should be released")
	})

	// A shutdown closes ShutdownC and then waits for the routines the manager counts, which must include a renewer yet
	// to start
	t.Run("a shutdown as the private connection is dialled waits for its key to be released", func(t *testing.T) {
		t.Parallel()
		ex, released := newListenKeyReleaseExchange(t)
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		handedOver := "key-handed-over"
		ex.pendingListenKey.Store(&handedOver)
		close(ex.Websocket.ShutdownC)
		require.NoError(t, ex.wsDial(t.Context(), &listenKeyTestConn{url: "wss://private"}, true), "wsDial must not error")
		stopped := make(chan struct{})
		go func() {
			ex.Websocket.Wg.Wait()
			close(stopped)
		}()
		select {
		case <-stopped:
		case <-time.After(localVenueWait):
			require.FailNow(t, "the shutdown's wait must end once the renewer stops")
		}
		assert.Equal(t, []string{handedOver}, released(), "the key should be released before the shutdown's wait ends")
	})

	// The manager dials the private connection right after generating its subscriptions, so a websocket disabled in
	// between must not leave the key minted for it held
	t.Run("a handed-over listen key is released when the websocket is disabled", func(t *testing.T) {
		t.Parallel()
		ex, released := newListenKeyReleaseExchange(t)
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		require.NoError(t, ex.Websocket.Disable(), "Disable must not error")
		handedOver := "key-handed-over"
		ex.pendingListenKey.Store(&handedOver)
		conn := &listenKeyTestConn{url: "wss://private"}
		assert.ErrorIs(t, ex.wsDial(t.Context(), conn, true), websocket.ErrWebsocketNotEnabled, "wsDial should not dial while the websocket is disabled")
		assert.Zero(t, conn.dials.Load(), "the private connection should not be dialled")
		assert.Nil(t, ex.pendingListenKey.Load(), "the handed-over key should be taken")
		assert.Equal(t, []string{handedOver}, released(), "the handed-over key should be released")
	})
}

// listenKeyVenue is a local venue for a connect through the websocket manager. It upgrades every websocket request and
// acknowledges each spot subscription to one channel, recording the listen key each connection was dialled with, empty
// for none, and each channel subscribed. listenKeys answers any request whose path names userDataStream, and any other
// request is answered 404 and recorded
type listenKeyVenue struct {
	mu         sync.Mutex
	dials      []string
	channels   []string
	notFound   []string
	listenKeys http.HandlerFunc
}

// dialled returns the listen key each connection was dialled with, in order
func (v *listenKeyVenue) dialled() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.dials)
}

// subscribed returns each channel subscribed, in order
func (v *listenKeyVenue) subscribed() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.channels)
}

// notFoundRequests returns the method and the path with any query of each request the venue answered 404 itself, in
// order
func (v *listenKeyVenue) notFoundRequests() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.notFound)
}

func (v *listenKeyVenue) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.Contains(r.URL.Path, "userDataStream") {
		v.listenKeys(w, r)
		return
	}
	// Not counted as a dial: the futures connections read the contract details over REST before dialling
	if !gws.IsWebSocketUpgrade(r) {
		v.mu.Lock()
		v.notFound = append(v.notFound, r.Method+" "+r.URL.RequestURI())
		v.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	// Recorded before the handshake completes, so that a dial is recorded by the time it returns
	v.mu.Lock()
	v.dials = append(v.dials, r.URL.Query().Get("listenKey"))
	v.mu.Unlock()
	var upgrader gws.Upgrader
	c, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	go func() {
		defer c.Close()
		for {
			_, msg, err := c.ReadMessage()
			if err != nil {
				return
			}
			var req WebsocketSubscriptionRequest
			if json.Unmarshal(msg, &req) != nil || req.Method != "SUBSCRIPTION" || len(req.Params) != 1 {
				continue
			}
			v.mu.Lock()
			v.channels = append(v.channels, req.Params[0])
			v.mu.Unlock()
			resp, err := json.Marshal(&WebsocketSubscriptionResponse{ID: req.ID, Message: req.Params[0]})
			if err != nil || c.WriteMessage(gws.TextMessage, resp) != nil {
				return
			}
		}
	}()
}

// holdUntilClientGivesUp holds a request until its client gives up, failing the test if that takes localVenueWait. Go's
// HTTP/1 server watches for the client going from the start of a request without a body, but on one with a body only
// once the handler has read it to the end, so the body is read first, under a read deadline that, if the read fails,
// also bounds any reading of the rest the server does after the handler. A read that succeeds lifts the deadline,
// which could otherwise cancel a bodyless request as though the client had gone
func holdUntilClientGivesUp(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	deadline := time.Now().Add(localVenueWait)
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(deadline)
	if _, err := io.Copy(io.Discard, r.Body); err == nil {
		_ = controller.SetReadDeadline(time.Time{})
	}
	select {
	case <-r.Context().Done():
	case <-time.After(time.Until(deadline)):
	}
	assert.Truef(t, time.Now().Before(deadline), "the client should give up on a held request within %s", localVenueWait)
}

// newLocalVenueExchange returns an exchange with credentials whose REST and websocket endpoints are a local server answered
// by venue, the futures REST ones under its /futures path, so that a request shows which REST URL it was sent to. The
// websocket is shut down and disabled once the test ends, or a connection monitor, which a failed connect starts too, would
// go on redialling the closed server. configure, if set, edits the test configuration before the exchange is set up with it
func newLocalVenueExchange(t *testing.T, venue http.Handler, configure func(*config.Exchange)) *Exchange {
	t.Helper()
	// Another process still redialling a closed server of its own reaches this one if both were given the same port, so the
	// exchange dials a path nobody else knows
	websocketPath := "/" + rand.Text()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gws.IsWebSocketUpgrade(r) && r.URL.Path != websocketPath {
			http.NotFound(w, r)
			return
		}
		venue.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	ex := new(Exchange)
	require.NoError(t, testexch.SetupWithConfig(ex, configure), "SetupWithConfig must not error")
	ex.Name = testExchangeName(t)
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testCredentialKey, Secret: testCredentialSecret})
	ex.SkipAuthCheck = true
	// The limiters are shared by every instance and the server is local, so a test exchange does not draw on the budget
	// the other tests wait on, behind which a listen key release, which is bounded, can time out unsent
	require.NoError(t, ex.Requester.DisableRateLimiter(), "DisableRateLimiter must not error")
	require.NoError(t, ex.SetHTTPClient(srv.Client()), "SetHTTPClient must not error")
	require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), srv.URL), "SetRunningURL must not error")
	require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestFutures.String(), srv.URL+"/futures"), "SetRunningURL must not error")
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	require.NoError(t, ex.Websocket.SetAllConnectionURLs("ws"+strings.TrimPrefix(srv.URL, "http")+websocketPath), "SetAllConnectionURLs must not error")
	t.Cleanup(func() {
		if ex.Websocket.IsConnected() {
			shutDownWebsocket(t, ex)
		}
		assert.NoError(t, ex.Websocket.Disable(), "Disable should not error")
	})
	return ex
}

// newListenKeyVenueExchange returns an exchange from newLocalVenueExchange on a listenKeyVenue, its listen key requests
// answered by listenKeys
func newListenKeyVenueExchange(t *testing.T, listenKeys http.HandlerFunc) (*Exchange, *listenKeyVenue) {
	t.Helper()
	venue := &listenKeyVenue{listenKeys: listenKeys}
	return newLocalVenueExchange(t, venue, nil), venue
}

// shutDownWebsocket shuts an exchange's websocket down, waiting localVenueWait at most, so that a goroutine missing the
// shutdown fails the test rather than holding it until go test's timeout
func shutDownWebsocket(t *testing.T, ex *Exchange) {
	t.Helper()
	shutdown := make(chan error, 1)
	go func() { shutdown <- ex.Websocket.Shutdown() }()
	select {
	case err := <-shutdown:
		assert.NoError(t, err, "Shutdown should not error")
	case <-time.After(localVenueWait):
		assert.Fail(t, "Shutdown should finish once the connections' goroutines stop")
	}
}

// newListenKeyReleaseExchange returns an exchange whose local venue answers only listen key releases, and a function
// returning the keys released so far
func newListenKeyReleaseExchange(t *testing.T) (ex *Exchange, released func() []string) {
	t.Helper()
	var mu sync.Mutex
	var keys []string
	ex = newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !assert.Equal(t, http.MethodDelete, r.Method, "only a listen key release should be sent") {
			http.Error(w, `{"code":700003,"msg":"listen key limit reached"}`, http.StatusBadRequest)
			return
		}
		mu.Lock()
		keys = append(keys, r.URL.Query().Get("listenKey"))
		mu.Unlock()
		_, _ = w.Write([]byte(`{}`))
	}))
	return ex, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(keys)
	}
}

func TestSubscribe(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := newLiveWebsocketExchange(t, livePublic)
		conn, err := ex.Websocket.GetConnection(asset.Spot)
		require.NoError(t, err, "GetConnection must not error")
		subs, err := subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Pairs: currency.Pairs{spotTradablePair}, Interval: kline.ThirtyMin}}.ExpandTemplates(ex)
		require.NoError(t, err, "ExpandTemplates must not error")
		require.Len(t, subs, 1, "the candles of one pair must expand to one subscription")
		require.NoError(t, ex.Subscribe(t.Context(), conn, subs), "Subscribe must not error")
		assert.Equal(t, "spot@"+channelKlineV3+"@BTCUSDT@Min30", subs[0].QualifiedChannel, "the channel should be named as the venue names it")
		assert.Equal(t, subscription.SubscribedState, subs[0].State(), "the venue's acknowledgement should mark the channel subscribed")
		assert.Same(t, subs[0], ex.Websocket.GetSubscription(subs[0]), "the subscribed channel should be stored")
	})

	// A batch holding a private channel is refused whole on a connection without a listen key, as the guard goes by the
	// qualified channel: neither the Authenticated flag, nor the name a channel is configured by, nor where the channel
	// sits in the batch lets a private one through, and a public channel's flag refuses nothing
	type batchKind struct {
		name    string
		private bool
		batch   func(t *testing.T, public, private subscription.List) subscription.List
	}
	channels := []string{subscription.MyTradesChannel, subscription.MyOrdersChannel, subscription.MyAccountChannel}
	kinds := make([]batchKind, 0, 3+3*len(channels))
	kinds = append(kinds,
		batchKind{"the private channels alone", true, func(_ *testing.T, _, private subscription.List) subscription.List { return private }},
		batchKind{"the private channels behind a public one, the last without the Authenticated flag", true, func(_ *testing.T, public, private subscription.List) subscription.List {
			private[len(private)-1].Authenticated = false
			return append(subscription.List{public[1]}, private...)
		}},
		batchKind{"a public channel with the Authenticated flag", false, func(_ *testing.T, public, _ subscription.List) subscription.List {
			public[1].Authenticated = true
			return subscription.List{public[1]}
		}},
	)
	pick := func(t *testing.T, private subscription.List, channel string) *subscription.Subscription {
		t.Helper()
		i := slices.IndexFunc(private, func(s *subscription.Subscription) bool { return s.Channel == channel })
		require.NotEqualf(t, -1, i, "the private %s channel must be generated", channel)
		return private[i]
	}
	for _, channel := range channels {
		kinds = append(kinds,
			batchKind{channel + " with the Authenticated flag between public ones", true, func(t *testing.T, public, private subscription.List) subscription.List {
				t.Helper()
				return subscription.List{public[1], pick(t, private, channel), public[2]}
			}},
			batchKind{channel + " without the Authenticated flag between public ones", true, func(t *testing.T, public, private subscription.List) subscription.List {
				t.Helper()
				s := pick(t, private, channel)
				s.Authenticated = false
				return subscription.List{public[1], s, public[2]}
			}},
			batchKind{channel + " named as the venue names it between public ones", true, func(t *testing.T, public, private subscription.List) subscription.List {
				t.Helper()
				s := pick(t, private, channel)
				s.Channel = channelName(s)
				return subscription.List{public[1], s, public[2]}
			}},
		)
	}
	for _, conn := range []struct {
		name          string
		authenticated bool
		url           string
		refuses       bool
	}{
		{name: "on a connection with a listen key", authenticated: true, url: "wss://wbs-api.mexc.com/ws?listenKey=key-minted"},
		{name: "while the authenticated websocket can't be used", url: "wss://wbs-api.mexc.com/ws?listenKey=key-minted", refuses: true},
		{name: "on a connection without a listen key", authenticated: true, url: "wss://wbs-api.mexc.com/ws", refuses: true},
		{name: "on a connection with an empty listen key", authenticated: true, url: "wss://wbs-api.mexc.com/ws?listenKey=", refuses: true},
	} {
		for _, kind := range kinds {
			refused := conn.refuses && kind.private
			outcome := " subscribed "
			if refused {
				outcome = " refused "
			}
			t.Run(kind.name+outcome+conn.name, func(t *testing.T) {
				t.Parallel()
				ex := newPrivateTestExchange(t, func(_ http.ResponseWriter, r *http.Request) {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				})
				ex.Features.Subscriptions = defaultSubscriptions.Clone()
				ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
				public, err := ex.generatePublicSubscriptions(t.Context())
				require.NoError(t, err, "generatePublicSubscriptions must not error")
				require.GreaterOrEqual(t, len(public), 3, "the public spot channels must be generated")
				private, err := ex.generatePrivateSubscriptions(t.Context())
				require.NoError(t, err, "generatePrivateSubscriptions must not error")
				require.NotEmpty(t, private, "the private spot channels must be generated")
				require.False(t, slices.ContainsFunc(private, func(s *subscription.Subscription) bool { return !s.Authenticated }),
					"the private spot channels must be generated with the Authenticated flag")
				batch := kind.batch(t, public, private)
				replies := make(map[string]string)
				for _, s := range append(subscription.List{public[0]}, batch...) {
					replies[s.QualifiedChannel] = `{"id":0,"code":0,"msg":"` + s.QualifiedChannel + `"}`
				}
				c := &subscriptionTestConn{replies: replies, url: conn.url}
				ex.Websocket.SetCanUseAuthenticatedEndpoints(conn.authenticated)
				require.NoError(t, ex.Subscribe(t.Context(), c, public[:1]), "Subscribe must subscribe a public spot channel")
				err = ex.Subscribe(t.Context(), c, batch)
				want := append(subscription.List{public[0]}, batch...)
				if refused {
					assert.ErrorIs(t, err, errNoListenKey, "a batch holding a private spot channel should be refused")
					want = want[:1]
				} else {
					assert.NoError(t, err, "the batch should be subscribed")
				}
				sent := make([]string, 0, len(want))
				for _, s := range want {
					sent = append(sent, s.QualifiedChannel)
				}
				assert.ElementsMatch(t, sent, c.sent, "only the channels subscribed should be sent")
				assert.ElementsMatch(t, want, ex.Websocket.GetSubscriptions(), "only the channels subscribed should be stored")
			})
		}
	}
}

func TestHasListenKey(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, url string
		want      bool
	}{
		{name: "a listen key", url: "wss://wbs-api.mexc.com/ws?listenKey=key-minted", want: true},
		{name: "a listen key after another parameter", url: "wss://wbs-api.mexc.com/ws?region=1&listenKey=key-minted", want: true},
		{name: "no query", url: "wss://wbs-api.mexc.com/ws"},
		{name: "an empty listen key", url: "wss://wbs-api.mexc.com/ws?listenKey="},
		{name: "a parameter named in another case", url: "wss://wbs-api.mexc.com/ws?listenkey=key-minted"},
		{name: "a listen key in the fragment", url: "wss://wbs-api.mexc.com/ws#listenKey=key-minted"},
		{name: "a URL that can't be parsed", url: "://wbs-api.mexc.com/ws?listenKey=key-minted"},
		{name: "a listen key after an empty one", url: "wss://wbs-api.mexc.com/ws?listenKey=&listenKey=key-minted"},
		{name: "a listen key beside a parameter that can't be decoded", url: "wss://wbs-api.mexc.com/ws?region=%QQ&listenKey=key-minted", want: true},
		{name: "a listen key whose name is percent-encoded", url: "wss://wbs-api.mexc.com/ws?listen%4Bey=key-minted", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, hasListenKey(&subscriptionTestConn{url: tc.url}), "hasListenKey should report whether the URL carries a listen key")
		})
	}
}

func TestUnsubscribe(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := newLiveWebsocketExchange(t, livePublic)
		conn, err := ex.Websocket.GetConnection(asset.Spot)
		require.NoError(t, err, "GetConnection must not error")
		subs, err := subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Pairs: currency.Pairs{spotTradablePair}, Interval: kline.FiveMin}}.ExpandTemplates(ex)
		require.NoError(t, err, "ExpandTemplates must not error")
		require.NoError(t, ex.Subscribe(t.Context(), conn, subs), "Subscribe must not error")
		require.NotNil(t, ex.Websocket.GetSubscription(subs[0]), "the channel must be active after Subscribe")
		require.NoError(t, ex.Unsubscribe(t.Context(), conn, subs), "Unsubscribe must not error")
		assert.Nil(t, ex.Websocket.GetSubscription(subs[0]), "the venue's acknowledgement should remove the channel, not add it back")
	})

	ex := newSpotWebsocketTestExchange(t)
	subs := subscription.List{
		{Channel: channelKlineV3, Asset: asset.Spot, Pairs: currency.Pairs{spotTradablePair}, Interval: kline.FiveMin, QualifiedChannel: "spot@public.kline.v3.api.pb@BTCUSDT@Min5"},
		{Channel: channelLimitDepthV3, Asset: asset.Spot, Pairs: currency.Pairs{spotTradablePair}, Levels: 5, QualifiedChannel: "spot@public.limit.depth.v3.api.pb@BTCUSDT@5"},
	}
	replies := make(map[string]string, len(subs))
	for _, s := range subs {
		replies[s.QualifiedChannel] = `{"id":0,"code":0,"msg":"` + s.QualifiedChannel + `"}`
	}
	conn := &subscriptionTestConn{replies: replies}
	require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, subs...), "AddSuccessfulSubscriptions must not error")
	require.NoError(t, ex.Unsubscribe(t.Context(), conn, subs), "Unsubscribe must not error")
	assert.Equal(t, []string{"UNSUBSCRIPTION", "UNSUBSCRIPTION"}, conn.methods, "each channel should be unsubscribed")
	assert.Equal(t, []string{subs[0].QualifiedChannel, subs[1].QualifiedChannel}, conn.sent, "each channel should be named in its own request")
	assert.Empty(t, ex.Websocket.GetSubscriptions(), "the unsubscribed channels should be removed")

	for _, tc := range []struct {
		name, channel, qualified string
		filter                   any
	}{
		{"public", channelKlineV3, "spot@public.kline.v3.api.pb@BTCUSDT@Min5", asset.Spot},
		{"private", subscription.MyAccountChannel, "spot@private.account.v3.api.pb", privateConnection},
	} {
		t.Run("by the manager on the "+tc.name+" connection", func(t *testing.T) {
			t.Parallel()
			ex := newSpotWebsocketTestExchange(t)
			managed, err := ex.Websocket.CreateTestConnection(tc.filter)
			require.NoError(t, err, "CreateTestConnection must not error")
			conn := &subscriptionTestConn{Connection: managed, replies: map[string]string{tc.qualified: `{"id":0,"code":0,"msg":"` + tc.qualified + `"}`}}
			require.NoError(t, ex.Websocket.TrackTestConnection(tc.filter, conn), "TrackTestConnection must not error")
			sub := &subscription.Subscription{Asset: asset.Spot, Channel: tc.channel, QualifiedChannel: tc.qualified}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
			require.NoError(t, ex.Websocket.UnsubscribeChannels(t.Context(), conn, subscription.List{sub}), "the manager must use spot's unsubscriber")
			assert.Equal(t, []string{"UNSUBSCRIPTION"}, conn.methods, "the channel should be unsubscribed once")
			assert.Equal(t, []string{tc.qualified}, conn.sent, "the channel should be named in the request")
		})
	}
}

// spotPrivateRows returns n subscriptions to the private spot channels in turn, each naming a pair of its own
func spotPrivateRows(n int) subscription.List {
	channels := []string{subscription.MyAccountChannel, subscription.MyTradesChannel, subscription.MyOrdersChannel}
	rows := make(subscription.List, 0, n)
	for i := range n {
		rows = append(rows, &subscription.Subscription{
			Enabled: true, Asset: asset.Spot, Channel: channels[i%len(channels)], Authenticated: true,
			Pairs: currency.Pairs{currency.NewPair(currency.NewCode("COIN"+strconv.Itoa(i)), currency.USDT)},
		})
	}
	return rows
}

func coinPairs(n int) currency.Pairs {
	pairs := make(currency.Pairs, 0, n)
	for i := range n {
		pairs = append(pairs, currency.NewPair(currency.NewCode("COIN"+strconv.Itoa(i)), currency.USDT))
	}
	return pairs
}

// configuredFields holds the fields that tell which configured row a subscription was kept from, as the rows for one
// channel share its topic
type configuredFields struct {
	Enabled, Authenticated bool
	Channel                string
	Pairs                  currency.Pairs
	Levels                 int
	Interval               kline.Interval
	Params                 map[string]any
}

func keptAsConfigured(subs subscription.List) []configuredFields {
	fields := make([]configuredFields, 0, len(subs))
	for _, s := range subs {
		fields = append(fields, configuredFields{s.Enabled, s.Authenticated, s.Channel, s.Pairs, s.Levels, s.Interval, s.Params})
	}
	return fields
}

func TestGeneratePrivateSubscriptions(t *testing.T) { //nolint:tparallel // Other tests running beside it could run out its connections' reply limits, so only its cases run in parallel
	for _, tc := range []struct {
		name          string
		authenticated bool
		// enabled holds the spot pairs enabled when the case names them, stored as available with availableNotEnabled
		enabled             currency.Pairs
		availableNotEnabled currency.Pairs
		// subs is nil for the defaults
		subs     subscription.List
		channels []string
		// pairs holds the pairs each channel is generated with, when the case names them
		pairs map[string]currency.Pairs
		want  subscription.List
	}{
		{name: "authenticated", authenticated: true, channels: []string{channelAccountV3, channelPrivateDealsV3, channelPrivateOrdersAPI}},
		{name: "unauthenticated"},
		{
			name: "31 rows once per channel, as first configured", authenticated: true, subs: spotPrivateRows(31),
			channels: []string{channelAccountV3, channelPrivateDealsV3, channelPrivateOrdersAPI},
			pairs: map[string]currency.Pairs{
				channelAccountV3:        {currency.NewPair(currency.NewCode("COIN0"), currency.USDT)},
				channelPrivateDealsV3:   {currency.NewPair(currency.NewCode("COIN1"), currency.USDT)},
				channelPrivateOrdersAPI: {currency.NewPair(currency.NewCode("COIN2"), currency.USDT)},
			},
		},
		{
			name: "the first row for each channel kept as configured, whichever name and flag it has", authenticated: true,
			subs: subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: channelAccountV3, Pairs: coinPairs(2), Levels: 7, Interval: kline.FifteenMin, Params: map[string]any{"row": 1, "scope": "pair"}},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.MyAccountChannel, Authenticated: true, Pairs: coinPairs(1), Params: map[string]any{"row": 2, "scope": "pair", "book": "main"}},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.MyAccountChannel, Authenticated: true, Pairs: coinPairs(3)},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.MyOrdersChannel, Pairs: coinPairs(2)},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.MyTradesChannel, Authenticated: true, Pairs: slices.Concat(coinPairs(2), coinPairs(1))},
				{Enabled: true, Asset: asset.Spot, Channel: channelPrivateDealsV3, Pairs: coinPairs(1), Params: map[string]any{"user": "123"}},
				{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3, Authenticated: true},
			},
			channels: []string{channelAccountV3, channelPrivateOrdersAPI, channelPrivateDealsV3},
			want: subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: channelAccountV3, Pairs: coinPairs(2), Levels: 7, Interval: kline.FifteenMin, Params: map[string]any{"row": 1, "scope": "pair"}},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.MyOrdersChannel, Pairs: coinPairs(2)},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.MyTradesChannel, Authenticated: true, Pairs: slices.Concat(coinPairs(2), coinPairs(1))},
			},
		},
		{
			name: "rows for one channel apart kept once, as first configured", authenticated: true,
			subs: subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: subscription.MyAccountChannel, Authenticated: true, Pairs: slices.Concat(coinPairs(1), coinPairs(2))},
				{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3, Authenticated: true},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.MyAccountChannel, Authenticated: true, Pairs: coinPairs(2), Levels: 10},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyAccountChannel, Authenticated: true},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.MyAccountChannel, Authenticated: true, Pairs: coinPairs(3)},
			},
			channels: []string{channelAccountV3},
			want: subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: subscription.MyAccountChannel, Authenticated: true, Pairs: slices.Concat(coinPairs(1), coinPairs(2))},
			},
		},
		{
			name: "an unflagged order row alone", authenticated: true,
			subs:     subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.MyOrdersChannel, Pairs: coinPairs(1)}},
			channels: []string{channelPrivateOrdersAPI},
			want:     subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.MyOrdersChannel, Pairs: coinPairs(1)}},
		},
		{
			name: "an unflagged private channel while unauthenticated",
			subs: subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.MyOrdersChannel}},
		},
		{
			name: "venue channel names kept as first configured", authenticated: true,
			subs: subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: channelPrivateOrdersAPI, Authenticated: true, Pairs: coinPairs(2)},
				{Enabled: true, Asset: asset.Spot, Channel: channelPrivateDealsV3, Authenticated: true, Pairs: coinPairs(2)},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.MyOrdersChannel, Authenticated: true, Pairs: coinPairs(1)},
			},
			channels: []string{channelPrivateOrdersAPI, channelPrivateDealsV3},
			want: subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: channelPrivateOrdersAPI, Authenticated: true, Pairs: coinPairs(2)},
				{Enabled: true, Asset: asset.Spot, Channel: channelPrivateDealsV3, Authenticated: true, Pairs: coinPairs(2)},
			},
		},
		{
			name: "a channel named both ways once, as first configured", authenticated: true,
			subs: subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: subscription.MyAccountChannel, Authenticated: true, Pairs: currency.Pairs{currency.NewPair(currency.NewCode("COIN0"), currency.USDT)}},
				{Enabled: true, Asset: asset.Spot, Channel: channelAccountV3, Pairs: currency.Pairs{currency.NewPair(currency.NewCode("COIN1"), currency.USDT)}},
				{Enabled: true, Asset: asset.Spot, Channel: channelAccountV3, Authenticated: true},
			},
			channels: []string{channelAccountV3},
			pairs:    map[string]currency.Pairs{channelAccountV3: {currency.NewPair(currency.NewCode("COIN0"), currency.USDT)}},
		},
		{
			name: "the defaults with fewer public subscriptions than one connection holds", authenticated: true, enabled: coinPairs(5),
			channels: []string{channelAccountV3, channelPrivateDealsV3, channelPrivateOrdersAPI},
		},
		{
			name: "the defaults with as many public subscriptions as one connection holds", authenticated: true, enabled: coinPairs(6),
			channels: []string{channelAccountV3, channelPrivateDealsV3, channelPrivateOrdersAPI},
		},
		{
			name: "the defaults with more public subscriptions than one connection holds", authenticated: true, enabled: coinPairs(7),
			channels: []string{channelAccountV3, channelPrivateDealsV3, channelPrivateOrdersAPI},
		},
		{
			name: "the defaults with no pair enabled", authenticated: true, enabled: currency.Pairs{},
			availableNotEnabled: currency.Pairs{currency.NewPair(currency.XRP, currency.USDT)},
		},
		{
			name: "the defaults for two enabled pairs with different quotes", authenticated: true,
			enabled:             currency.Pairs{currency.NewPair(currency.BTC, currency.USDC), currency.NewPair(currency.ETH, currency.USDT)},
			availableNotEnabled: currency.Pairs{currency.NewPair(currency.XRP, currency.USDT)},
			channels:            []string{channelAccountV3, channelPrivateDealsV3, channelPrivateOrdersAPI},
		},
		{
			name: "the defaults for one enabled pair quoted in BTC", authenticated: true,
			enabled:             currency.Pairs{currency.NewPair(currency.ETH, currency.BTC)},
			availableNotEnabled: currency.Pairs{currency.NewPair(currency.XRP, currency.USDT)},
			channels:            []string{channelAccountV3, channelPrivateDealsV3, channelPrivateOrdersAPI},
		},
		{
			name: "the defaults for two enabled pairs sharing a base", authenticated: true,
			enabled:             currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.BTC, currency.USDC)},
			availableNotEnabled: currency.Pairs{currency.NewPair(currency.XRP, currency.USDT)},
			channels:            []string{channelAccountV3, channelPrivateDealsV3, channelPrivateOrdersAPI},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Outside a connect nothing is dialled, so no listen key is asked for
			ex := newUnsentTestExchange(t)
			require.NoError(t, ex.setEnabledPairs(spotTradablePair), "setEnabledPairs must not error")
			if tc.enabled != nil {
				available := append(slices.Clone(tc.enabled), tc.availableNotEnabled...)
				require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, available, false), "storing the available spot pairs must not error")
				require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, tc.enabled, true), "storing the enabled spot pairs must not error")
			}
			configured := tc.subs
			if configured == nil {
				configured = defaultSubscriptions
			}
			ex.Features.Subscriptions = configured.Clone()
			ex.Websocket.SetCanUseAuthenticatedEndpoints(tc.authenticated)
			subs, err := ex.generatePrivateSubscriptions(t.Context())
			require.NoError(t, err, "generatePrivateSubscriptions must not error")
			channels := make([]string, 0, len(subs))
			for _, s := range subs {
				assert.Equalf(t, asset.Spot, s.Asset, "%s should be a spot channel", s.QualifiedChannel)
				assert.Equalf(t, "spot@"+channelName(s), s.QualifiedChannel, "%s should use the bare private topic", s.Channel)
				channel := wsChannelName(s.QualifiedChannel)
				channels = append(channels, channel)
				if tc.pairs != nil {
					assert.Equalf(t, tc.pairs[channel], s.Pairs, "%s should be generated as first configured", s.QualifiedChannel)
				}
			}
			assert.ElementsMatch(t, tc.channels, channels, "each private spot channel should be generated once, only while the authenticated websocket can be used")
			if tc.want != nil {
				assert.ElementsMatch(t, keptAsConfigured(tc.want), keptAsConfigured(subs), "the first row for each channel should be kept with its configured fields")
			}
			assert.Nil(t, ex.pendingListenKey.Load(), "no listen key should be minted outside a connect")
		})
	}

	// The mock echoes any topic, so using the generator for expectations would hide a missing pair or timezone suffix.
	miniTickers := []string{
		"spot@public.miniTicker.v3.api.pb@BTCUSDT@UTC+8",
		"spot@public.miniTicker.v3.api.pb@ETHUSDT@UTC+8",
	}
	for _, tc := range []struct {
		name            string
		subs            subscription.List
		refused         bool
		errs            []error
		dialled         []string
		private, public []string
		listenKeys      int64
	}{
		{
			// MEXC pushes a private channel to each connection subscribed to it, so a second private connection would relay
			// the channels it shares with the first twice, and hold a listen key of its own
			name: "31 rows share one private connection and its listen key", subs: spotPrivateRows(31),
			dialled:    []string{"key-minted"},
			private:    []string{"spot@" + channelAccountV3, "spot@" + channelPrivateDealsV3, "spot@" + channelPrivateOrdersAPI},
			listenKeys: 1,
		},
		{
			name:       "an unflagged order row alone subscribed with a listen key",
			subs:       subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.MyOrdersChannel}},
			dialled:    []string{"key-minted"},
			private:    []string{"spot@" + channelPrivateOrdersAPI},
			listenKeys: 1,
		},
		{
			name:    "a flagged mini ticker alone subscribed without a listen key",
			subs:    subscription.List{{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3, Authenticated: true}},
			dialled: []string{""},
			public:  miniTickers,
		},
		{
			name: "unflagged orders for two portfolios subscribed once beside a flagged account",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: subscription.MyOrdersChannel, Pairs: currency.Pairs{spotTradablePair}, Params: map[string]any{"portfolio": "A"}},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.MyOrdersChannel, Pairs: currency.Pairs{currency.NewPair(currency.ETH, currency.USDT)}, Params: map[string]any{"portfolio": "B"}},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.MyAccountChannel, Authenticated: true},
			},
			dialled:    []string{"key-minted"},
			private:    []string{"spot@" + channelPrivateOrdersAPI, "spot@" + channelAccountV3},
			listenKeys: 1,
		},
		{
			name: "an unflagged order channel subscribed with a listen key when a flagged interval is unsupported",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Authenticated: true, Interval: kline.FiftyMilliseconds},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.MyOrdersChannel},
			},
			errs:       []error{websocket.ErrSubscriptionPartial, kline.ErrUnsupportedInterval},
			dialled:    []string{"key-minted"},
			private:    []string{"spot@" + channelPrivateOrdersAPI},
			listenKeys: 1,
		},
		{
			name: "no listen key requested when a flagged interval is unsupported and no private row is configured",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Authenticated: true, Interval: kline.FiftyMilliseconds},
			},
			errs:    []error{websocket.ErrSubscriptionPartial, kline.ErrUnsupportedInterval},
			dialled: []string{""},
			public:  miniTickers,
		},
		{
			name: "market data kept when a flagged interval is unsupported and the listen key is refused",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Authenticated: true, Interval: kline.FiftyMilliseconds},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.MyOrdersChannel},
			},
			refused:    true,
			errs:       []error{websocket.ErrSubscriptionPartial, kline.ErrUnsupportedInterval, errNoListenKey, request.ErrBadStatus},
			dialled:    []string{""},
			public:     miniTickers,
			listenKeys: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var listenKeyRequests, listenKeyReleases atomic.Int64
			ex, venue := newListenKeyVenueExchange(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete {
					listenKeyReleases.Add(1)
					_, _ = w.Write([]byte(`{}`))
					return
				}
				listenKeyRequests.Add(1)
				if tc.refused {
					http.Error(w, `{"code":700003,"msg":"listen key limit reached"}`, http.StatusBadRequest)
					return
				}
				_, _ = w.Write([]byte(`{"listenKey":"key-minted"}`))
			})
			ex.Features.Subscriptions = tc.subs
			err := ex.Websocket.Connect(t.Context())
			if len(tc.errs) == 0 {
				require.NoError(t, err, "Connect must not error")
			}
			for _, want := range tc.errs {
				assert.ErrorIs(t, err, want, "Connect should report why a subscription was left out")
			}
			require.True(t, ex.Websocket.IsConnected(), "the websocket must stay connected")
			assert.Equal(t, tc.dialled, venue.dialled(), "the private connection should be dialled only with a listen key")
			assert.Equal(t, tc.listenKeys, listenKeyRequests.Load(), "a listen key should be requested once, only for private channels")
			assert.Zero(t, listenKeyReleases.Load(), "no listen key should be released during the connect")
			public, err := ex.generatePublicSubscriptions(t.Context())
			require.NoError(t, err, "generatePublicSubscriptions must not error")
			assert.ElementsMatch(t, tc.public, public.QualifiedChannels(), "the public generator should keep the configured spot topics after connect")
			assert.ElementsMatch(t, slices.Concat(tc.private, tc.public), venue.subscribed(), "each public channel and each private channel kept should be subscribed once")
			for filter, channels := range map[any][]string{asset.Spot: tc.public, privateConnection: tc.private} {
				if len(channels) == 0 {
					continue
				}
				conn, err := ex.Websocket.GetConnection(filter)
				require.NoErrorf(t, err, "GetConnection must not error for the %v connection", filter)
				assert.Truef(t, conn.IsConnected(), "the %v connection should stay open", filter)
				held := make([]string, 0, len(channels))
				for _, s := range conn.Subscriptions().List() {
					held = append(held, s.QualifiedChannel)
				}
				assert.ElementsMatchf(t, channels, held, "the %v connection should hold each of its subscriptions", filter)
			}
		})
	}

	// Connects through the websocket manager to a local venue whose listen key endpoint fails twice, refusing as it does
	// once an account holds its 60 keys or failing otherwise, and then mints one. MEXC closes a connection holding no
	// subscription after 30 seconds, and the manager then reconnects every connection, so the private connection must be
	// left undialled rather than dialled without a key, and each connect asks for one again
	t.Run("market data kept when no listen key can be minted", func(t *testing.T) {
		t.Parallel()
		for _, failure := range []struct {
			name    string
			respond func(*testing.T, http.ResponseWriter, *http.Request)
			err     error
		}{
			{"refused", func(_ *testing.T, w http.ResponseWriter, _ *http.Request) {
				http.Error(w, `{"code":700003,"msg":"listen key limit reached"}`, http.StatusBadRequest)
			}, request.ErrBadStatus},
			{"answered 503 without a body", func(_ *testing.T, w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusServiceUnavailable)
			}, request.ErrBadStatus},
			{"connection dropped", func(t *testing.T, w http.ResponseWriter, _ *http.Request) {
				t.Helper()
				hijacker, ok := w.(http.Hijacker)
				if !assert.True(t, ok, "the test server should let a handler take its connection") {
					return
				}
				if conn, _, err := hijacker.Hijack(); assert.NoError(t, err, "Hijack should not error") {
					// Unchecked: the test server stops waiting on a hijacked connection, so a report here could outlive the case
					_ = conn.Close()
				}
			}, io.EOF},
			{"timed out", func(_ *testing.T, w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"listenKey":"key-lost"}`))
			}, context.DeadlineExceeded},
			{"answered without a key", func(_ *testing.T, w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) }, errEmptyListenKey},
		} {
			t.Run(failure.name, func(t *testing.T) {
				t.Parallel()
				var listenKeyRequests atomic.Int64
				ex, venue := newListenKeyVenueExchange(t, func(w http.ResponseWriter, r *http.Request) {
					switch {
					case r.Method == http.MethodDelete:
						_, _ = w.Write([]byte(`{}`))
					case listenKeyRequests.Add(1) <= 2:
						failure.respond(t, w, r)
					default:
						_, _ = w.Write([]byte(`{"listenKey":"key-minted"}`))
					}
				})
				if failure.err == context.DeadlineExceeded {
					// Dropped in transit rather than left to a client timeout, which can run out before the venue reads the request
					require.NoError(t, ex.SetHTTPClient(&http.Client{Transport: &dropAnswerTransport{next: new(http.Transport), drops: 2, err: clientTimeoutError{}}}), "SetHTTPClient must not error")
				}
				ex.Features.Subscriptions = subscription.List{
					{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3},
					{Enabled: true, Asset: asset.Spot, Channel: subscription.MyOrdersChannel, Authenticated: true},
				}
				err := ex.Websocket.Connect(t.Context())
				assert.ErrorIs(t, err, websocket.ErrSubscriptionPartial, "the private channels should be reported as left out")
				assert.ErrorIs(t, err, errNoListenKey, "the missing listen key should be named")
				assert.ErrorIs(t, err, failure.err, "why the key couldn't be minted should be returned")
				require.True(t, ex.Websocket.IsConnected(), "the websocket must stay connected for the market data")
				assert.Equal(t, []string{""}, venue.dialled(), "only the public connection should be dialled")
				_, err = ex.Websocket.GetConnection(privateConnection)
				assert.ErrorIs(t, err, websocket.ErrNotConnected, "no private connection should be held")
				public, err := ex.generatePublicSubscriptions(t.Context())
				require.NoError(t, err, "generatePublicSubscriptions must not error")
				require.NotEmpty(t, public, "the public channels must be generated")
				assert.ElementsMatch(t, miniTickers, public.QualifiedChannels(), "the public generator should keep both mini tickers after a listen key failure")
				assert.ElementsMatch(t, miniTickers, venue.subscribed(), "every public channel should be subscribed")
				private, err := ex.generatePrivateSubscriptions(t.Context())
				require.NoError(t, err, "generatePrivateSubscriptions must not error")
				assert.NotEmpty(t, private, "the private channels should be generated for the next connect")

				// A flush reconnects under the manager's lock, where the connection monitor can't redial first as it can
				// between a Shutdown and a Connect
				err = ex.Websocket.FlushChannels(t.Context())
				assert.ErrorIs(t, err, errNoListenKey, "the flush should ask for a listen key again and report why it couldn't be minted")
				assert.ErrorIs(t, err, failure.err, "why the key couldn't be minted should be returned")
				assert.Equal(t, []string{"", ""}, venue.dialled(), "the flush should dial the public connection again, and the private one still not")
				want := slices.Concat(miniTickers, miniTickers)
				assert.ElementsMatch(t, want, venue.subscribed(), "both mini tickers should be subscribed again after the first flush")
				require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error once a listen key is minted")
				assert.Equal(t, []string{"", "", "", "key-minted"}, venue.dialled(), "the flush should dial the private connection with the key minted")
				want = append(append(want, miniTickers...), "spot@"+channelPrivateOrdersAPI)
				assert.ElementsMatch(t, want, venue.subscribed(), "every public channel should be subscribed at each connect, and the private channel once it has a key")
				assert.Equal(t, int64(3), listenKeyRequests.Load(), "each connect should ask for a listen key until one is minted")
			})
		}
	})

	// A key minted for no private channel would never be dialled with
	t.Run("no listen key minted for a connect without private channels", func(t *testing.T) {
		t.Parallel()
		handler, listenKeyRequests := countRequests(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"listenKey":"key-minted"}`))
		})
		ex, venue := newListenKeyVenueExchange(t, handler)
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3}}
		require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
		assert.Equal(t, []string{""}, venue.dialled(), "only the public connection should be dialled")
		assert.Zero(t, listenKeyRequests.Load(), "no listen key should be asked for")
		assert.Nil(t, ex.pendingListenKey.Load(), "no key should be left pending")
	})

	// The manager dials the private connection right after generating its subscriptions, but a key left from an earlier
	// connect would otherwise be held until it expires, and MEXC caps the keys an account holds, so it is released before
	// another is asked for, whether MEXC mints that one or not
	for _, tc := range []struct {
		name    string
		refused bool
	}{
		{name: "a listen key left from an earlier connect is released"},
		{name: "a listen key left from an earlier connect is released when the next is refused", refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var requests []string
			ex, venue := newListenKeyVenueExchange(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				requests = append(requests, strings.TrimSpace(r.Method+" "+r.URL.Query().Get("listenKey")))
				switch {
				case r.Method == http.MethodPost && !tc.refused:
					_, _ = w.Write([]byte(`{"listenKey":"key-minted"}`))
				case r.Method == http.MethodDelete:
					_, _ = w.Write([]byte(`{}`))
				default:
					http.Error(w, `{"code":700003,"msg":"listen key limit reached"}`, http.StatusBadRequest)
				}
			})
			ex.Features.Subscriptions = subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: subscription.MyOrdersChannel, Authenticated: true},
			}
			left := "key-left"
			ex.pendingListenKey.Store(&left)
			err := ex.Websocket.Connect(t.Context())
			if tc.refused {
				require.ErrorIs(t, err, errNoListenKey, "Connect must report the refused listen key")
				assert.Empty(t, venue.dialled(), "the private connection should not be dialled")
				assert.Empty(t, venue.subscribed(), "the private channel should not be subscribed")
			} else {
				require.NoError(t, err, "Connect must not error")
				assert.Equal(t, []string{"key-minted"}, venue.dialled(), "the private connection should be dialled with the key minted for it")
				assert.Equal(t, []string{"spot@" + channelPrivateOrdersAPI}, venue.subscribed(), "the private channel should be subscribed")
			}
			assert.Nil(t, ex.pendingListenKey.Load(), "no key should be left pending")
			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, []string{http.MethodDelete + " " + left, http.MethodPost}, requests, "the key left over should be released before another is asked for")
		})
	}
}

func TestWebsocketHandleData(t *testing.T) {
	t.Parallel()
	// Both book ticker formats keep the documented empty side: a frame carrying one side applies it and clears the other
	for _, tc := range []struct {
		name              string
		batch, missingAsk bool
	}{
		{"single missing ask", false, true},
		{"single missing bid", false, false},
		{"batch missing ask", true, true},
		{"batch missing bid", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newSpotWebsocketTestExchange(t)
			require.NoError(t, ex.wsUpdateSpotTicker(t.Context(), spotTradablePair, time.Now(), func(p *ticker.Price) {
				p.Bid, p.BidSize, p.Ask, p.AskSize = 99, 2, 101, 3
			}), "seeding the ticker must not error")
			drainData(t, ex)
			const sendTime = 1736412092433
			exp := &ticker.Price{Bid: 100, BidSize: 4, Pair: spotTradablePair, ExchangeName: ex.Name, AssetType: asset.Spot, LastUpdated: time.UnixMilli(sendTime)}
			bid, bidQuantity, ask, askQuantity := "100", "4", "", ""
			if !tc.missingAsk {
				bid, bidQuantity, ask, askQuantity = "", "", "102", "5"
				exp.Bid, exp.BidSize, exp.Ask, exp.AskSize = 0, 0, 102, 5
			}
			channel := "spot@" + channelBookTicker + "@BTCUSDT"
			var body isPushBody = &mexc_proto_types.PublicAggreBookTickerV3Api{
				BidPrice: bid, BidQuantity: bidQuantity, AskPrice: ask, AskQuantity: askQuantity,
			}
			if tc.batch {
				channel = "spot@" + channelBookTickerBatch + "@BTCUSDT"
				body = &mexc_proto_types.PublicBookTickerBatchV3Api{Items: []*mexc_proto_types.PublicBookTickerV3Api{
					{BidPrice: bid, BidQuantity: bidQuantity, AskPrice: ask, AskQuantity: askQuantity},
				}}
			}
			require.NoError(t, ex.WebsocketHandleData(t.Context(), nil, wsPushFrame(t, channel, sendTime, body)), "WebsocketHandleData must not error")
			assert.Equal(t, []any{exp}, drainData(t, ex), "the frame's side should be applied and the other cleared")
			stored, err := ex.GetCachedTicker(spotTradablePair, asset.Spot)
			require.NoError(t, err, "GetCachedTicker must not error")
			assert.Equal(t, exp, stored, "the relayed ticker should be the stored one")
		})
	}

	// WebsocketHandleData returns what each channel's handler reports of a frame it cannot read. MEXC sends numbers as text,
	// so each malformed body holds text which isn't one. The numbers sent as text in the other bodies count up from 71, which
	// their frames have nowhere else, so that each can be malformed in its place
	triggerPrice := "78"
	for _, tc := range []struct {
		channel         string
		malformed, body isPushBody
		// pairless marks a push whose handler reads no pair, or skips one it doesn't know
		pairless bool
	}{
		{
			channel:   "spot@" + channelBookTicker + "@BTCUSDT",
			malformed: &mexc_proto_types.PublicAggreBookTickerV3Api{BidPrice: "x"},
			body:      &mexc_proto_types.PublicAggreBookTickerV3Api{BidPrice: "71", BidQuantity: "72", AskPrice: "73", AskQuantity: "74"},
		},
		{
			channel:   "spot@" + channelMiniTickerV3 + "@BTCUSDT@UTC+8",
			malformed: &mexc_proto_types.PublicMiniTickerV3Api{Symbol: wsTestSymbol, Price: "x"},
			body:      &mexc_proto_types.PublicMiniTickerV3Api{Symbol: wsTestSymbol, Price: "71", High: "72", Low: "73", Volume: "74", Quantity: "75"},
		},
		{
			channel: "spot@" + channelMiniTickersV3 + "@UTC+8", pairless: true,
			malformed: &mexc_proto_types.PublicMiniTickersV3Api{Items: []*mexc_proto_types.PublicMiniTickerV3Api{{Symbol: wsTestSymbol, Price: "x"}}},
			body:      &mexc_proto_types.PublicMiniTickersV3Api{Items: []*mexc_proto_types.PublicMiniTickerV3Api{{Symbol: wsTestSymbol, Price: "71", High: "72", Low: "73", Volume: "74", Quantity: "75"}}},
		},
		{
			channel:   "spot@" + channelAggregatedDealsV3 + "@100ms@BTCUSDT",
			malformed: &mexc_proto_types.PublicAggreDealsV3Api{Deals: []*mexc_proto_types.PublicAggreDealsV3ApiItem{{Price: "x", Quantity: "1"}}},
			body:      &mexc_proto_types.PublicAggreDealsV3Api{Deals: []*mexc_proto_types.PublicAggreDealsV3ApiItem{{Price: "71", Quantity: "72"}}},
		},
		{
			channel:   "spot@" + channelKlineV3 + "@BTCUSDT@Min15",
			malformed: &mexc_proto_types.PublicSpotKlineV3Api{Interval: "Min15", Volume: "x"},
			body:      &mexc_proto_types.PublicSpotKlineV3Api{Interval: "Min15", OpeningPrice: "71", ClosingPrice: "72", HighestPrice: "73", LowestPrice: "74", Volume: "75"},
		},
		{
			channel:   "spot@" + channelLimitDepthV3 + "@BTCUSDT@5",
			malformed: &mexc_proto_types.PublicLimitDepthsV3Api{Asks: []*mexc_proto_types.PublicLimitDepthV3ApiItem{{Price: "x", Quantity: "1"}}},
			body: &mexc_proto_types.PublicLimitDepthsV3Api{
				Bids:    []*mexc_proto_types.PublicLimitDepthV3ApiItem{{Price: "71", Quantity: "72"}},
				Asks:    []*mexc_proto_types.PublicLimitDepthV3ApiItem{{Price: "73", Quantity: "74"}},
				Version: "75",
			},
		},
		{
			channel:   "spot@" + channelBookTickerBatch + "@BTCUSDT",
			malformed: &mexc_proto_types.PublicBookTickerBatchV3Api{Items: []*mexc_proto_types.PublicBookTickerV3Api{{BidPrice: "x"}}},
			body:      &mexc_proto_types.PublicBookTickerBatchV3Api{Items: []*mexc_proto_types.PublicBookTickerV3Api{{BidPrice: "71", BidQuantity: "72", AskPrice: "73", AskQuantity: "74"}}},
		},
		{
			channel: "spot@" + channelAccountV3, pairless: true,
			malformed: &mexc_proto_types.PrivateAccountV3Api{VcoinName: "USDT", BalanceAmount: "x"},
			body:      &mexc_proto_types.PrivateAccountV3Api{VcoinName: "USDT", BalanceAmount: "71", FrozenAmount: "72"},
		},
		{
			channel:   "spot@" + channelPrivateDealsV3,
			malformed: &mexc_proto_types.PrivateDealsV3Api{Price: "x"},
			body:      &mexc_proto_types.PrivateDealsV3Api{Price: "71", Quantity: "72"},
		},
		{
			channel:   "spot@" + channelPrivateOrdersAPI,
			malformed: &mexc_proto_types.PrivateOrdersV3Api{OrderType: 1, Status: 1, Price: "x"},
			body: &mexc_proto_types.PrivateOrdersV3Api{
				OrderType: 1, Status: 1, Price: "71", AvgPrice: "72", Quantity: "73", RemainQuantity: "74", Amount: "75", CumulativeQuantity: "76", CumulativeAmount: "77", TriggerPrice: &triggerPrice,
			},
		},
	} {
		t.Run(wsChannelName(tc.channel)+" refuses what it cannot read", func(t *testing.T) {
			t.Parallel()
			ex := newSpotWebsocketTestExchange(t)
			ex.SetTradeFeedStatus(true)
			err := ex.WebsocketHandleData(t.Context(), nil, wsPushFrame(t, tc.channel, time.Now().UnixMilli(), tc.malformed))
			assert.ErrorIs(t, err, strconv.ErrSyntax, "WebsocketHandleData should return the handler's error")

			sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testCredentialKey, Secret: testCredentialSecret})
			frame := wsPushFrame(t, tc.channel, 1, tc.body)
			require.NoError(t, ex.WebsocketHandleData(t.Context(), nil, frame), "WebsocketHandleData must not error on a frame it can read")
			require.Len(t, drainData(t, ex), 1, "only the frame it can read must be relayed")

			for n := 71; bytes.Contains(frame, []byte(strconv.Itoa(n))); n++ {
				err := ex.WebsocketHandleData(t.Context(), nil, bytes.Replace(frame, []byte(strconv.Itoa(n)), []byte("7x"), 1))
				assert.ErrorIsf(t, err, strconv.ErrSyntax, "WebsocketHandleData should refuse a frame whose %d is malformed", n)
			}
			assert.Empty(t, drainData(t, ex), "no malformed frame should be relayed")

			empty := wsPushFrame(t, tc.channel, 1, nil)
			require.NoError(t, ex.WebsocketHandleData(t.Context(), nil, empty), "WebsocketHandleData must not error on a frame without a body")
			assert.Equal(t, []any{websocket.UnhandledMessageWarning{Message: string(empty) + websocket.UnhandledMessage}}, drainData(t, ex), "a frame without a body should be relayed as unhandled")

			if !tc.pairless {
				require.NoError(t, ex.setEnabledPairs(currency.NewPair(currency.ETH, currency.USDT)), "setEnabledPairs must not error")
				assert.ErrorIs(t, ex.WebsocketHandleData(t.Context(), nil, frame), currency.ErrPairNotFound, "a push for a pair not held as available should be refused")
				assert.Empty(t, drainData(t, ex), "a push for a pair not held as available should not be relayed")
			}
		})

		t.Run(wsChannelName(tc.channel)+" refused by a full relay and relayed once it has room", func(t *testing.T) {
			t.Parallel()
			ex := newSpotWebsocketTestExchange(t)
			ex.SetTradeFeedStatus(true)
			sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testCredentialKey, Secret: testCredentialSecret})
			for _, body := range []isPushBody{tc.body, nil} {
				frame := wsPushFrame(t, tc.channel, 1, body)
				assertRelayRefusalReturned(t, ex, func() error { return ex.WebsocketHandleData(t.Context(), nil, frame) })
			}
		})
	}

	t.Run("an undecodable frame is reported", func(t *testing.T) {
		t.Parallel()
		ex := newSpotWebsocketTestExchange(t)
		assert.ErrorIs(t, ex.WebsocketHandleData(t.Context(), nil, []byte("no-separator-here")), proto.Error, "a frame which is not a push frame should be reported as a decode error")
	})

	for name, tc := range map[string]struct {
		conn    websocket.Connection
		message string
	}{
		"an unknown channel": {message: string(wsPushFrame(t, "spot@public.not.a.real.channel@100ms@BTCUSDT", 1,
			&mexc_proto_types.PublicAggreBookTickerV3Api{BidPrice: "1", BidQuantity: "1", AskPrice: "1", AskQuantity: "1"}))},
		// The connection matches no reply to a request
		"a reply no request waits for": {new(futuresReplyConnection), `{"id":7,"code":0,"msg":"spot@public.aggre.bookTicker.v3.api.pb@100ms@BTCUSDT"}`},
	} {
		t.Run(name+" is relayed as unhandled", func(t *testing.T) {
			t.Parallel()
			ex := newSpotWebsocketTestExchange(t)
			handle := func() error { return ex.WebsocketHandleData(t.Context(), tc.conn, []byte(tc.message)) }
			require.NoError(t, handle(), "WebsocketHandleData must not error")
			assert.Equal(t, []any{websocket.UnhandledMessageWarning{Message: tc.message + websocket.UnhandledMessage}}, drainData(t, ex), "the message should be relayed as unhandled")
			assertRelayRefusalReturned(t, ex, handle)
		})
	}

	// The acknowledgement of a PING carries id 0, which matches no pending request
	t.Run("a pong is consumed", func(t *testing.T) {
		t.Parallel()
		ex := newSpotWebsocketTestExchange(t)
		require.NoError(t, ex.WebsocketHandleData(t.Context(), nil, []byte(`{"id":0,"code":0,"msg":"PONG"}`)), "a pong must not error")
		assert.Empty(t, drainData(t, ex), "a pong should not be relayed")
	})

	t.Run("a JSON frame without an id is ignored", func(t *testing.T) {
		t.Parallel()
		ex := newSpotWebsocketTestExchange(t)
		require.NoError(t, ex.WebsocketHandleData(t.Context(), nil, []byte(`{"code":0,"msg":"no id here"}`)), "an id-less frame must not error")
		assert.Empty(t, drainData(t, ex), "an id-less JSON frame should not be relayed")
	})
}

func TestHandleSubscription(t *testing.T) {
	t.Parallel()
	// The rejected subscription was never stored, so removing it must not keep the accepted ones from being added
	t.Run("accepted kept when one is rejected", func(t *testing.T) {
		t.Parallel()
		ex := newSignedTestExchange(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		accepted := &subscription.Subscription{Channel: channelLimitDepthV3, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}, Levels: 5, QualifiedChannel: "spot@public.limit.depth.v3.api.pb@BTCUSDT@5"}
		refused := &subscription.Subscription{Channel: channelLimitDepthV3, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewPair(currency.ETH, currency.USDT)}, Levels: 50, QualifiedChannel: "spot@public.limit.depth.v3.api.pb@ETHUSDT@50"}
		conn := &subscriptionTestConn{replies: map[string]string{
			accepted.QualifiedChannel: `{"id":0,"code":0,"msg":"` + accepted.QualifiedChannel + `"}`,
			refused.QualifiedChannel:  `{"id":0,"code":0,"msg":"Not Subscribed successfully! [` + refused.QualifiedChannel + `]. Reason: Blocked!"}`,
		}}
		err := ex.handleSubscription(t.Context(), conn, "SUBSCRIPTION", subscription.List{accepted, refused})
		require.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "a rejected subscription must be reported")
		assert.ErrorContains(t, err, "ETH/USDT", "the error should name the rejected subscription")
		assert.NotContains(t, err.Error(), "BTC/USDT", "the error should not name the accepted subscription")
		assert.Equal(t, subscription.List{accepted}, ex.Websocket.GetSubscriptions(), "only the accepted subscription should be stored")
		assert.Equal(t, subscription.SubscribedState, accepted.State(), "the accepted subscription should be marked subscribed")
	})

	const cutShort = `{"id":1,"code":0`
	errCutShort := json.Unmarshal([]byte(cutShort), new(WebsocketSubscriptionResponse))
	require.Error(t, errCutShort, "Unmarshal must refuse a reply cut short")
	errSendFailed := errors.New("websocket connection: cannot send message")
	for _, tc := range []struct {
		name string
		conn *subscriptionTestConn
		err  error
	}{
		{name: "a subscription that can't be sent", conn: &subscriptionTestConn{err: errSendFailed}, err: errSendFailed},
		{name: "a subscription answered by a reply cut short", conn: &subscriptionTestConn{replies: map[string]string{"spot@" + channelBookTicker + "@100ms@BTCUSDT": cutShort}}, err: errCutShort},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newSpotWebsocketTestExchange(t)
			sub := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{spotTradablePair}, QualifiedChannel: "spot@" + channelBookTicker + "@100ms@BTCUSDT"}
			err := ex.handleSubscription(t.Context(), tc.conn, "SUBSCRIPTION", subscription.List{sub})
			assert.ErrorContains(t, err, tc.err.Error(), "handleSubscription should return why the subscription failed")
			if tc.conn.err != nil {
				assert.ErrorIs(t, err, tc.conn.err, "handleSubscription should return the connection's error")
			}
			assert.Empty(t, ex.Websocket.GetSubscriptions(), "the subscription should not be stored")
		})
	}

	// A rejected unsubscribe keeps its channel and surfaces the failure, while the accepted one is removed
	for _, tc := range []struct{ name, reply string }{
		{"non-zero code", `{"code":1,"msg":"rejected"}`},
		{"zero code without channel echo", `{"code":0,"msg":"Not Unsubscribed successfully!"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newSignedTestExchange(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			accepted := &subscription.Subscription{Channel: channelLimitDepthV3, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}, Levels: 5, QualifiedChannel: "spot@public.limit.depth.v3.api.pb@BTCUSDT@5"}
			refused := &subscription.Subscription{Channel: channelLimitDepthV3, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewPair(currency.ETH, currency.USDT)}, Levels: 5, QualifiedChannel: "spot@public.limit.depth.v3.api.pb@ETHUSDT@5"}
			conn := &subscriptionTestConn{replies: map[string]string{
				accepted.QualifiedChannel: `{"code":0,"msg":"` + accepted.QualifiedChannel + `"}`,
				refused.QualifiedChannel:  tc.reply,
			}}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, accepted, refused), "AddSuccessfulSubscriptions must not error")
			err := ex.handleSubscription(t.Context(), conn, "UNSUBSCRIPTION", subscription.List{accepted, refused})
			require.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "a rejected unsubscription must be reported")
			assert.Equal(t, subscription.List{refused}, ex.Websocket.GetSubscriptions(), "only the refused unsubscription should stay stored")
			assert.Equal(t, subscription.SubscribedState, refused.State(), "the refused unsubscription should stay subscribed")
		})
	}
}

// drainData returns everything an exchange's websocket has relayed so far, with a book's key in place of its depth, as a
// failed comparison dumps what it compares and the dump of a depth can panic
func drainData(tb testing.TB, ex *Exchange) []any {
	tb.Helper()
	var out []any
	for {
		select {
		case p := <-ex.Websocket.DataHandler.C:
			if depth, ok := p.Data.(*orderbook.Depth); ok {
				out = append(out, depth.Key())
				continue
			}
			out = append(out, p.Data)
		default:
			return out
		}
	}
}

// TestWebsocketChannelName reads the channel name from the decoded channel field. A private channel is qualified as
// "spot@<name>" with nothing after the name, so the name has to survive being the last element
func TestWebsocketChannelName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ qualified, expected string }{
		{"spot@" + channelBookTicker + "@100ms@BTCUSDT", channelBookTicker},
		{"spot@" + channelKlineV3 + "@BTCUSDT@Min15", channelKlineV3},
		{"spot@" + channelLimitDepthV3 + "@BTCUSDT@5", channelLimitDepthV3},
		{"spot@" + channelMiniTickerV3 + "@BTCUSDT@UTC+8", channelMiniTickerV3},
		{"spot@" + channelAccountV3, channelAccountV3},
		{"spot@" + channelPrivateDealsV3, channelPrivateDealsV3},
		{"spot@" + channelPrivateOrdersAPI, channelPrivateOrdersAPI},
		{"spot", ""},
		{"", ""},
	} {
		t.Run(cmp.Or(tc.qualified, "empty"), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.expected, wsChannelName(tc.qualified), "wsChannelName should return the element after the asset")
		})
	}
}

func TestGenerateSubscriptions(t *testing.T) {
	t.Parallel()
	t.Run("mini ticker is included", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		require.NoError(t, ex.setEnabledPairs(spotTradablePair), "setEnabledPairs must not error")
		subs, err := ex.generateSubscriptions(nil)
		require.NoError(t, err, "generateSubscriptions must not error")
		var found bool
		for _, s := range subs {
			assert.NotEqual(t, channelMiniTickersV3, s.Channel, "the all-symbols mini tickers should not be subscribed by default")
			if s.Channel != channelMiniTickerV3 {
				continue
			}
			found = true
			assert.Equal(t, "spot@"+channelMiniTickerV3+"@BTCUSDT@"+miniTickerTimezone, s.QualifiedChannel, "miniTicker should carry the mandatory timezone suffix; MEXC blocks the subscription without it")
		}
		assert.True(t, found, "the spot miniTicker channel should be subscribed")
	})

	// generateSubscriptions expands the configured subscription list rather than a hardcoded default: clearing the
	// configured list yields none, where returning the package defaults would still yield some.
	t.Run("configured list is expanded", func(t *testing.T) {
		t.Parallel()
		ex := newSignedTestExchange(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		ex.Features.Subscriptions = subscription.List{}
		subs, err := ex.generateSubscriptions(nil)
		require.NoError(t, err, "generateSubscriptions must not error")
		assert.Empty(t, subs, "an empty configured list should expand to no subscriptions, not the hardcoded defaults")
	})

	t.Run("every failure is reported without a filter", func(t *testing.T) {
		t.Parallel()
		ex := newSpotWebsocketTestExchange(t)
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Interval: kline.TenMin},
			{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickersV3},
		}
		subs, err := ex.generateSubscriptions(nil)
		require.ErrorIs(t, err, websocket.ErrSubscriptionPartial, "generateSubscriptions must report a subscription left out")
		assert.ErrorIs(t, err, kline.ErrUnsupportedInterval, "generateSubscriptions should report why it was left out")
		assert.Len(t, subs, 1, "the other subscription should be returned")
	})

	// Puts the private channels on the connection that takes the listen key and the public ones on the connections
	// that take none.
	t.Run("private channels are split out", func(t *testing.T) {
		t.Parallel()
		ex := newSignedTestExchange(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		all, err := ex.generateSubscriptions(nil)
		require.NoError(t, err, "generateSubscriptions must not error")
		public, err := ex.generatePublicSubscriptions(t.Context())
		require.NoError(t, err, "generatePublicSubscriptions must not error")
		private, err := ex.generatePrivateSubscriptions(t.Context())
		require.NoError(t, err, "generatePrivateSubscriptions must not error")
		futuresPublic, err := ex.generateFuturesPublicSubscriptions(t.Context())
		require.NoError(t, err, "generateFuturesPublicSubscriptions must not error")
		futuresPrivate, err := ex.generateFuturesPrivateSubscriptions(t.Context())
		require.NoError(t, err, "generateFuturesPrivateSubscriptions must not error")
		require.NotEmpty(t, public, "the public channels must be subscribed")
		require.NotEmpty(t, private, "the private channels must be subscribed")
		require.NotEmpty(t, futuresPublic, "the public futures channels must be subscribed")
		require.NotEmpty(t, futuresPrivate, "the private futures channels must be subscribed")
		assert.ElementsMatch(t, []string{
			"spot@private.orders.v3.api.pb",
			"spot@private.deals.v3.api.pb",
			"spot@private.account.v3.api.pb",
		}, private.QualifiedChannels(), "each private spot topic should be present once")
		assert.Len(t, all, len(public)+len(private)+len(futuresPublic)+len(futuresPrivate), "every channel should be on one connection")
		for _, s := range public {
			assert.Falsef(t, isPrivateChannel(s), "%s should be public to go on a public connection", s.QualifiedChannel)
			assert.Equalf(t, asset.Spot, s.Asset, "%s should be spot to go on a spot connection", s.QualifiedChannel)
		}
		for _, s := range private {
			assert.Truef(t, isPrivateChannel(s), "%s should be private to go on the private connection", s.QualifiedChannel)
			assert.Equalf(t, asset.Spot, s.Asset, "%s should be spot to go on a spot connection", s.QualifiedChannel)
		}

		ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
		private, err = ex.generatePrivateSubscriptions(t.Context())
		require.NoError(t, err, "generatePrivateSubscriptions must not error")
		assert.Empty(t, private, "no private channel should be subscribed without the authenticated websocket")
	})

	// A private channel is only served with the key, however it is configured: by its generic name or the venue's,
	// already expanded, and without the Authenticated flag
	for _, tc := range []struct {
		configured *subscription.Subscription
		qualified  string
	}{
		{&subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.MyOrdersChannel}, "spot@" + channelPrivateOrdersAPI},
		{&subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.MyTradesChannel}, "spot@" + channelPrivateDealsV3},
		{&subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.MyAccountChannel}, "spot@" + channelAccountV3},
		{&subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: channelPrivateOrdersAPI}, "spot@" + channelPrivateOrdersAPI},
		{&subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: channelPrivateDealsV3}, "spot@" + channelPrivateDealsV3},
		{&subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: channelAccountV3}, "spot@" + channelAccountV3},
		{&subscription.Subscription{Enabled: true, Asset: asset.Spot, QualifiedChannel: "spot@" + channelPrivateOrdersAPI}, "spot@" + channelPrivateOrdersAPI},
		{&subscription.Subscription{Enabled: true, Asset: asset.Spot, QualifiedChannel: "spot@" + channelPrivateDealsV3}, "spot@" + channelPrivateDealsV3},
		{&subscription.Subscription{Enabled: true, Asset: asset.Spot, QualifiedChannel: "spot@" + channelAccountV3}, "spot@" + channelAccountV3},
	} {
		t.Run("private "+tc.configured.Channel+tc.configured.QualifiedChannel, func(t *testing.T) {
			t.Parallel()
			ex := newSignedTestExchange(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			ex.Features.Subscriptions = subscription.List{tc.configured}
			private, err := ex.generatePrivateSubscriptions(t.Context())
			require.NoError(t, err, "generatePrivateSubscriptions must not error")
			public, err := ex.generatePublicSubscriptions(t.Context())
			require.NoError(t, err, "generatePublicSubscriptions must not error")
			qualified := make([]string, 0, len(private))
			for _, s := range private {
				qualified = append(qualified, s.QualifiedChannel)
			}
			assert.Equal(t, []string{tc.qualified}, qualified, "the channel should be on the private connection")
			assert.Empty(t, public, "the channel should not be on a public connection")
		})
	}
}

func TestWebsocketConnectPrivate(t *testing.T) { //nolint:tparallel // Other tests running beside it could run out its listen key releases' limit, so only its cases run in parallel
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := newLiveWebsocketExchange(t, liveReadOnly)
		conn, err := ex.Websocket.GetConnection(privateConnection)
		require.NoError(t, err, "GetConnection must not error")
		dialled, listenKey, found := strings.Cut(conn.GetURL(), "?listenKey=")
		require.True(t, found, "the private connection must be dialled with a listen key")
		assert.Equal(t, spotWebsocketURL, dialled, "the private connection should dial the spot websocket")
		assert.True(t, slices.Contains(websocketLiveListenKeys(t.Context(), t, ex), listenKey), "the private connection's listen key should be valid")
	})

	// Releases the listen key minted for a connection whose dial fails: no renewer owns it yet, and the monitor
	// retries a failed connect every few seconds.
	t.Run("listen key is released on a failed dial", func(t *testing.T) {
		t.Parallel()
		keys := []string{"KEY_A", "KEY_B", "KEY_C"}
		var mu sync.Mutex
		var minted, closed []string
		ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			switch r.Method {
			case http.MethodPost:
				key := keys[len(minted)]
				minted = append(minted, key)
				_, _ = w.Write([]byte(`{"listenKey":"` + key + `"}`))
			case http.MethodDelete:
				closed = append(closed, r.URL.Query().Get("listenKey"))
				_, _ = w.Write([]byte(`{}`))
			}
		}))
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		for range 3 {
			assert.Error(t, ex.wsConnectPrivate(t.Context(), &failingDialConn{url: spotWebsocketURL}), "wsConnectPrivate should report the failed dial")
		}
		mu.Lock()
		defer mu.Unlock()
		require.Len(t, minted, 3, "each attempt must mint a listen key")
		assert.Equal(t, minted, closed, "each minted listen key should be released when its dial fails")
	})
}

func TestWebsocketConnect(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := newLiveWebsocketExchange(t, livePublic)
		conn, err := ex.Websocket.GetConnection(asset.Spot)
		require.NoError(t, err, "GetConnection must not error")
		assert.True(t, ex.Websocket.IsConnected(), "the websocket should be connected")
		assert.Equal(t, spotWebsocketURL, conn.GetURL(), "a public connection should dial the spot websocket without a listen key")
	})

	// Dials a public connection without a listen key. The venue holds 60 keys per account, so a key minted for
	// every connection ran out once the subscriptions needed more than 60 connections, and no connection could
	// then be made.
	t.Run("public connections take no listen key", func(t *testing.T) {
		t.Parallel()
		var minted atomic.Int64
		ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				minted.Add(1)
			}
			_, _ = w.Write([]byte(`{"listenKey":"key-1"}`))
		}))
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		conn := &listenKeyTestConn{url: "wss://one"}
		require.NoError(t, ex.WebsocketConnect(t.Context(), conn), "WebsocketConnect must not error")
		assert.Equal(t, "wss://one", conn.url, "a public connection should dial without a listen key")
		assert.Zero(t, minted.Load(), "a public connection should not mint a listen key")
		exp := []websocket.PingHandler{{MessageType: gws.TextMessage, Message: []byte(`{"method": "PING"}`), Delay: 20 * time.Second}}
		assert.Equal(t, exp, conn.pings, "the connection should send the venue's ping every 20 seconds")
	})

	t.Run("a failed dial is returned", func(t *testing.T) {
		t.Parallel()
		err := newUnsentTestExchange(t).WebsocketConnect(t.Context(), &failingDialConn{url: "wss://public"})
		assert.EqualError(t, err, "dial refused", "WebsocketConnect should return why the dial failed")
	})
}

// listenKeyTestConn stands in for a manager connection: a connector dials it, and its renewer asks whether
// it is still connected.
type listenKeyTestConn struct {
	websocket.Connection
	url    string
	closed atomic.Bool
	dials  atomic.Int64
	pings  []websocket.PingHandler
}

func (c *listenKeyTestConn) SetURL(u string) { c.url = u }

func (c *listenKeyTestConn) GetURL() string { return c.url }

func (c *listenKeyTestConn) Dial(context.Context, *gws.Dialer, http.Header, url.Values) error {
	c.dials.Add(1)
	return nil
}

func (c *listenKeyTestConn) SetupPingHandler(_ request.EndpointLimit, handler websocket.PingHandler) {
	c.pings = append(c.pings, handler)
}

func (c *listenKeyTestConn) IsConnected() bool { return !c.closed.Load() }

// failingDialConn is a connection whose dial always fails
type failingDialConn struct {
	websocket.Connection
	url string
}

func (c *failingDialConn) GetURL() string { return c.url }

func (c *failingDialConn) SetURL(u string) { c.url = u }

func (c *failingDialConn) Dial(context.Context, *gws.Dialer, http.Header, url.Values) error {
	return errors.New("dial refused")
}

// subscriptionTestConn answers each subscription request with the reply configured for its channel, recording the
// request's method and channel, or fails to send it with err
type subscriptionTestConn struct {
	websocket.Connection
	replies map[string]string
	err     error
	url     string
	mu      sync.Mutex
	methods []string
	sent    []string
}

func (c *subscriptionTestConn) GetURL() string {
	return c.url
}

func (c *subscriptionTestConn) SendMessageReturnResponse(_ context.Context, _ request.EndpointLimit, _, req any) ([]byte, error) {
	p, ok := req.(*WebsocketSubscriptionRequest)
	if !ok || len(p.Params) != 1 {
		return nil, errors.New("unexpected subscription payload")
	}
	c.mu.Lock()
	c.methods = append(c.methods, p.Method)
	c.sent = append(c.sent, p.Params[0])
	c.mu.Unlock()
	if c.err != nil {
		return nil, c.err
	}
	return []byte(c.replies[p.Params[0]]), nil
}
