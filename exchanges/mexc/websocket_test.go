package mexc

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/mexc/mexc_proto_types"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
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
	}{
		{asset.Spot, subscription.TickerChannel, channelBookTiker},
		{asset.Spot, subscription.OrderbookChannel, channelLimitDepthV3},
		{asset.Spot, subscription.AllTradesChannel, channelAggreDealsV3},
		{asset.Spot, subscription.CandlesChannel, channelKlineV3},
		{asset.Spot, subscription.MyTradesChannel, channelPrivateDealsV3},
		{asset.Spot, subscription.MyOrdersChannel, channelPrivateOrdersAPI},
		{asset.Spot, subscription.MyAccountChannel, channelAccountV3},
		{asset.Spot, subscription.HeartbeatChannel, subscription.HeartbeatChannel},
		{asset.Margin, subscription.TickerChannel, subscription.TickerChannel},
	} {
		t.Run(tc.asset.String()+" "+tc.channel, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.expected, channelName(&subscription.Subscription{Asset: tc.asset, Channel: tc.channel}),
				"channelName should name the venue's channel for a spot subscription and pass any other through")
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
// itself is the subject of the test.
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
	default:
		tb.Fatalf("unsupported body type %T", body)
	}
	raw, err := proto.Marshal(w)
	require.NoError(tb, err, "proto.Marshal must not error")
	return raw
}

type isPushBody any

// spotWebsocketTestExchanges numbers the exchanges newSpotWebsocketTestExchange returns
var spotWebsocketTestExchanges atomic.Uint64

// newSpotWebsocketTestExchange returns an exchange for a spot websocket handler test, with the pair its frames carry
// enabled. The tickers and books its handlers store are kept by its name for the life of the test binary, so the name
// is numbered as well as the test's, or a run with -count would read the stores the last run left
func newSpotWebsocketTestExchange(t *testing.T) *Exchange {
	t.Helper()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.Name = t.Name() + "#" + strconv.FormatUint(spotWebsocketTestExchanges.Add(1), 10)
	require.NoError(t, ex.setEnabledPairs(spotTradablePair), "setEnabledPairs must not error")
	return ex
}

// newLiveWebsocketExchange returns a live instance whose websocket connections only the calling test uses, holding the
// shared instance's credentials when access needs them. MEXC closes a spot connection holding no subscription within
// 30 seconds, as SetupWebsocket leaves the private one, and the manager then reconnects all of the instance's
// connections, closing the one a test sharing them writes to
func newLiveWebsocketExchange(t *testing.T, access liveAccess) *Exchange {
	t.Helper()
	shared := liveExchange(t, access)
	ex := newSpotWebsocketTestExchange(t)
	if access != livePublic {
		creds, err := shared.GetCredentials(t.Context())
		require.NoError(t, err, "GetCredentials must not error")
		ex.API.AuthenticatedSupport = true
		ex.API.AuthenticatedWebsocketSupport = true
		ex.SetCredentials(creds)
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	}
	testexch.SetupWebsocket(t, ex)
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
	assert.Empty(t, channelSuffix(channelBookTiker), "other channels should take no suffix")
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
		channelBookTiker:        true,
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
	assert.Equal(t, "Min15", wsIntervalString(&subscription.Subscription{Interval: kline.FifteenMin}), "a served interval should be named as the venue names it")
	assert.Empty(t, wsIntervalString(&subscription.Subscription{Interval: kline.SixMonth}), "an interval the venue doesn't serve should be named by none")
}

func TestGetSubscriptionTemplate(t *testing.T) {
	t.Parallel()
	t.Run("all-symbols mini tickers take no symbol", func(t *testing.T) {
		t.Parallel()
		subs, err := subscription.List{{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickersV3}}.ExpandTemplates(newSpotWebsocketTestExchange(t))
		require.NoError(t, err, "ExpandTemplates must not error")
		require.Len(t, subs, 1, "the all-symbols channel must expand to a single subscription")
		assert.Equal(t, "spot@"+channelMiniTickersV3+"@"+miniTickerTimezone, subs[0].QualifiedChannel, "the channel should carry no symbol and the timezone suffix")
	})
}

func TestWebsocketDial(t *testing.T) {
	t.Parallel()
	// Connects through the websocket manager to a local venue: the private channels must go over the one
	// connection dialled with a listen key, and the public channels over connections dialled without one.
	t.Run("one listen key for the private channels", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var minted int
		// keyed records, for each channel subscribed, whether each subscription went over a connection with a key
		keyed := make(map[string][]bool)
		var upgrader gws.Upgrader
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		}))
		t.Cleanup(srv.Close)

		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		ex.SetCredentials(&accounts.Credentials{Key: testCredentialKey, Secret: testCredentialSecret})
		ex.SkipAuthCheck = true
		require.NoError(t, ex.SetHTTPClient(srv.Client()), "SetHTTPClient must not error")
		require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), srv.URL), "SetRunningURL must not error")
		ex.API.AuthenticatedWebsocketSupport = true
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		require.NoError(t, ex.Websocket.SetAllConnectionURLs("ws"+strings.TrimPrefix(srv.URL, "http")), "SetAllConnectionURLs must not error")
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.MyOrdersChannel, Authenticated: true},
			// A configured subscription can leave the Authenticated flag out, and the channel still needs the key
			{Enabled: true, Asset: asset.Spot, Channel: subscription.MyTradesChannel},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.MyAccountChannel},
		}
		require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
		t.Cleanup(func() {
			assert.NoError(t, ex.Websocket.Shutdown(), "Shutdown should not error")
			// Disabled too, or the connection monitor goes on redialling the closed venue after the test
			assert.NoError(t, ex.Websocket.Disable(), "Disable should not error")
		})

		subs, err := ex.generateSubscriptions(nil)
		require.NoError(t, err, "generateSubscriptions must not error")
		want := make(map[string][]bool, len(subs))
		for _, s := range subs {
			want[s.QualifiedChannel] = []bool{strings.Contains(s.QualifiedChannel, "@private.")}
		}
		for _, channel := range []string{channelPrivateOrdersAPI, channelPrivateDealsV3, channelAccountV3} {
			require.Containsf(t, want, "spot@"+channel, "the %s channel must be configured", channel)
		}
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, 1, minted, "one listen key should be minted, for the private connection")
		assert.Equal(t, want, keyed, "each channel should be subscribed once, over a connection with a listen key only if it is private")
	})

	// Connects through the websocket manager to a local venue that refuses every connection dialled without a
	// listen key. The public connections are made first, so the connect fails before a key is minted: a key minted
	// first would be held after the manager rolls the connect back, until its renewer next wakes, and every retry
	// would mint another.
	t.Run("no listen key when a public connection fails", func(t *testing.T) {
		t.Parallel()
		var minted atomic.Int64
		var upgrader gws.Upgrader
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		}))
		t.Cleanup(srv.Close)

		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		ex.SetCredentials(&accounts.Credentials{Key: testCredentialKey, Secret: testCredentialSecret})
		ex.SkipAuthCheck = true
		require.NoError(t, ex.SetHTTPClient(srv.Client()), "SetHTTPClient must not error")
		require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), srv.URL), "SetRunningURL must not error")
		ex.API.AuthenticatedWebsocketSupport = true
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		require.NoError(t, ex.Websocket.SetAllConnectionURLs("ws"+strings.TrimPrefix(srv.URL, "http")), "SetAllConnectionURLs must not error")
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.MyOrdersChannel, Authenticated: true},
		}
		// The failed Connect below starts the connection monitor, which retries until the websocket is disabled
		t.Cleanup(func() { assert.NoError(t, ex.Websocket.Disable(), "Disable should not error") })
		require.Error(t, ex.Websocket.Connect(t.Context()), "Connect must fail when the venue refuses the public connection")
		assert.Zero(t, minted.Load(), "no listen key should be minted when a public connection fails")
	})

	// Connects through the websocket manager to a local venue whose listen key endpoint refuses, as it does once
	// an account holds its 60 keys. The public connections are made first and the manager rolls them back when a
	// later one fails, so the market data must not depend on the key.
	t.Run("market data kept when no listen key can be minted", func(t *testing.T) {
		t.Parallel()
		var publicSubscribed, listenKeyRequests atomic.Int64
		var upgrader gws.Upgrader
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "userDataStream") {
				listenKeyRequests.Add(1)
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":700003,"msg":"listen key limit reached"}`))
				return
			}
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
					if !strings.Contains(req.Params[0], "@private.") {
						publicSubscribed.Add(1)
					}
					resp, err := json.Marshal(&WebsocketSubscriptionResponse{ID: req.ID, Message: req.Params[0]})
					if err != nil || c.WriteMessage(gws.TextMessage, resp) != nil {
						return
					}
				}
			}()
		}))
		t.Cleanup(srv.Close)

		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		ex.SetCredentials(&accounts.Credentials{Key: testCredentialKey, Secret: testCredentialSecret})
		ex.SkipAuthCheck = true
		require.NoError(t, ex.SetHTTPClient(srv.Client()), "SetHTTPClient must not error")
		require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), srv.URL), "SetRunningURL must not error")
		ex.API.AuthenticatedWebsocketSupport = true
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		require.NoError(t, ex.Websocket.SetAllConnectionURLs("ws"+strings.TrimPrefix(srv.URL, "http")), "SetAllConnectionURLs must not error")
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.MyOrdersChannel, Authenticated: true},
		}
		err := ex.Websocket.Connect(t.Context())
		t.Cleanup(func() {
			if ex.Websocket.IsConnected() {
				assert.NoError(t, ex.Websocket.Shutdown(), "Shutdown should not error")
			}
			assert.NoError(t, ex.Websocket.Disable(), "Disable should not error")
		})
		assert.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "the private channels should be reported as not subscribed")
		assert.ErrorIs(t, err, errNoListenKey, "the missing listen key should be named")
		require.True(t, ex.Websocket.IsConnected(), "the websocket must stay connected for the market data")
		public, err := ex.generatePublicSubscriptions(t.Context())
		require.NoError(t, err, "generatePublicSubscriptions must not error")
		assert.Equal(t, int64(len(public)), publicSubscribed.Load(), "every public channel should be subscribed")
		private, err := ex.generatePrivateSubscriptions(t.Context())
		require.NoError(t, err, "generatePrivateSubscriptions must not error")
		assert.Empty(t, private, "the private channels should be left out of later connects")

		// A flush reconnects under the manager's lock, where the connection monitor can't redial first as it can between a
		// Shutdown and a Connect
		require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error, as it leaves the private channels out")
		assert.Equal(t, 2*int64(len(public)), publicSubscribed.Load(), "every public channel should be subscribed again")
		assert.Equal(t, int64(1), listenKeyRequests.Load(), "a refused listen key should not be asked for again")
	})

	var listenKeyRequests atomic.Int64
	ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		listenKeyRequests.Add(1)
		http.Error(w, `{"code":700003,"msg":"listen key limit reached"}`, http.StatusBadRequest)
	}))
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	for range 2 {
		conn := &listenKeyTestConn{url: "wss://private"}
		require.NoError(t, ex.wsDial(t.Context(), conn, true), "wsDial must dial the private connection without a listen key")
		assert.Equal(t, int64(1), conn.dials.Load(), "the private connection should be dialled")
		assert.Equal(t, "wss://private", conn.url, "the private connection should be dialled without a listen key")
	}
	assert.Equal(t, int64(1), listenKeyRequests.Load(), "a refused listen key should not be asked for again")
	assert.True(t, ex.spotListenKeyRefused.Load(), "the refusal should be recorded")
	assert.True(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "the authenticated websocket should stay usable, as the private futures channels log in with the API key")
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

	for _, tc := range []struct {
		name    string
		refused bool
	}{
		{name: "private channels subscribed while they can be used"},
		{name: "private channels refused once a listen key is refused", refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newPrivateTestExchange(t, func(_ http.ResponseWriter, r *http.Request) {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			})
			ex.Features.Subscriptions = defaultSubscriptions.Clone()
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			public, err := ex.generatePublicSubscriptions(t.Context())
			require.NoError(t, err, "generatePublicSubscriptions must not error")
			require.NotEmpty(t, public, "the public spot channels must be generated")
			private, err := ex.generatePrivateSubscriptions(t.Context())
			require.NoError(t, err, "generatePrivateSubscriptions must not error")
			require.NotEmpty(t, private, "the private spot channels must be generated")
			replies := make(map[string]string)
			for _, s := range append(subscription.List{public[0]}, private...) {
				replies[s.QualifiedChannel] = `{"id":0,"code":0,"msg":"` + s.QualifiedChannel + `"}`
			}
			conn := &subscriptionTestConn{replies: replies}
			ex.spotListenKeyRefused.Store(tc.refused)
			require.NoError(t, ex.Subscribe(t.Context(), conn, public[:1]), "Subscribe must subscribe a public spot channel")
			err = ex.Subscribe(t.Context(), conn, private)
			want := append(subscription.List{public[0]}, private...)
			if tc.refused {
				assert.ErrorIs(t, err, errNoListenKey, "the private spot channels should be refused without a listen key")
				want = want[:1]
			} else {
				assert.NoError(t, err, "the private spot channels should be subscribed")
			}
			sent := make([]string, 0, len(want))
			for _, s := range want {
				sent = append(sent, s.QualifiedChannel)
			}
			assert.ElementsMatch(t, sent, conn.sent, "only the channels subscribed should be sent")
			assert.ElementsMatch(t, want, ex.Websocket.GetSubscriptions(), "only the channels subscribed should be stored")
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
}

func TestSpotPrivateChannelsUsable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                   string
		authenticated, refused bool
		usable                 bool
	}{
		{name: "authenticated", authenticated: true, usable: true},
		{name: "authenticated, listen key refused", authenticated: true, refused: true},
		{name: "unauthenticated, listen key refused", refused: true},
		{name: "unauthenticated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := &Exchange{Websocket: new(websocket.Manager)}
			ex.Websocket.SetCanUseAuthenticatedEndpoints(tc.authenticated)
			ex.spotListenKeyRefused.Store(tc.refused)
			assert.Equal(t, tc.usable, ex.spotPrivateChannelsUsable(), "the private spot channels should be usable only with the authenticated websocket and no listen key refused")
		})
	}
}

func TestGeneratePrivateSubscriptions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                   string
		authenticated, refused bool
		channels               []string
	}{
		{name: "authenticated", authenticated: true, channels: []string{channelAccountV3, channelPrivateDealsV3, channelPrivateOrdersAPI}},
		{name: "listen key refused", authenticated: true, refused: true},
		{name: "unauthenticated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			require.NoError(t, ex.setEnabledPairs(spotTradablePair), "setEnabledPairs must not error")
			ex.Features.Subscriptions = defaultSubscriptions.Clone()
			ex.Websocket.SetCanUseAuthenticatedEndpoints(tc.authenticated)
			ex.spotListenKeyRefused.Store(tc.refused)
			subs, err := ex.generatePrivateSubscriptions(t.Context())
			require.NoError(t, err, "generatePrivateSubscriptions must not error")
			channels := make([]string, 0, len(subs))
			for _, s := range subs {
				assert.Equalf(t, asset.Spot, s.Asset, "%s should be a spot channel", s.QualifiedChannel)
				channels = append(channels, wsChannelName(s.QualifiedChannel))
			}
			assert.ElementsMatch(t, tc.channels, channels, "the private spot channels should be generated only while they can be used")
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
			bid, bidQty, ask, askQty := "100", "4", "", ""
			if !tc.missingAsk {
				bid, bidQty, ask, askQty = "", "", "102", "5"
				exp.Bid, exp.BidSize, exp.Ask, exp.AskSize = 0, 0, 102, 5
			}
			channel := "spot@" + channelBookTiker + "@BTCUSDT"
			var body isPushBody = &mexc_proto_types.PublicAggreBookTickerV3Api{
				BidPrice: bid, BidQuantity: bidQty, AskPrice: ask, AskQuantity: askQty,
			}
			if tc.batch {
				channel = "spot@" + channelBookTickerBatch + "@BTCUSDT"
				body = &mexc_proto_types.PublicBookTickerBatchV3Api{Items: []*mexc_proto_types.PublicBookTickerV3Api{
					{BidPrice: bid, BidQuantity: bidQty, AskPrice: ask, AskQuantity: askQty},
				}}
			}
			require.NoError(t, ex.WebsocketHandleData(t.Context(), nil, wsPushFrame(t, channel, sendTime, body)), "WebsocketHandleData must not error")
			assert.Equal(t, []any{exp}, drainData(t, ex), "the frame's side should be applied and the other cleared")
			stored, err := ex.GetCachedTicker(spotTradablePair, asset.Spot)
			require.NoError(t, err, "GetCachedTicker must not error")
			assert.Equal(t, exp, stored, "the relayed ticker should be the stored one")
		})
	}

	// Each channel's handler reports a frame it cannot read through WebsocketHandleData
	t.Run("a handler's error is returned", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			channel string
			body    isPushBody
		}{
			{"spot@" + channelBookTiker + "@BTCUSDT", &mexc_proto_types.PublicAggreBookTickerV3Api{BidPrice: "x"}},
			{"spot@" + channelMiniTickerV3 + "@BTCUSDT@UTC+8", &mexc_proto_types.PublicMiniTickerV3Api{Symbol: wsTestSymbol, Price: "x"}},
			{"spot@" + channelMiniTickersV3 + "@UTC+8", &mexc_proto_types.PublicMiniTickersV3Api{Items: []*mexc_proto_types.PublicMiniTickerV3Api{{Symbol: wsTestSymbol, Price: "x"}}}},
			{"spot@" + channelAggreDealsV3 + "@100ms@BTCUSDT", &mexc_proto_types.PublicAggreDealsV3Api{Deals: []*mexc_proto_types.PublicAggreDealsV3ApiItem{{Price: "x", Quantity: "1"}}}},
			{"spot@" + channelKlineV3 + "@BTCUSDT@Min15", &mexc_proto_types.PublicSpotKlineV3Api{Interval: "Min15", Volume: "x"}},
			{"spot@" + channelLimitDepthV3 + "@BTCUSDT@5", &mexc_proto_types.PublicLimitDepthsV3Api{Asks: []*mexc_proto_types.PublicLimitDepthV3ApiItem{{Price: "x", Quantity: "1"}}}},
			{"spot@" + channelBookTickerBatch + "@BTCUSDT", &mexc_proto_types.PublicBookTickerBatchV3Api{Items: []*mexc_proto_types.PublicBookTickerV3Api{{BidPrice: "x"}}}},
			{"spot@" + channelAccountV3, &mexc_proto_types.PrivateAccountV3Api{VcoinName: "USDT", BalanceAmount: "x"}},
			{"spot@" + channelPrivateDealsV3, &mexc_proto_types.PrivateDealsV3Api{Price: "x"}},
			{"spot@" + channelPrivateOrdersAPI, &mexc_proto_types.PrivateOrdersV3Api{OrderType: 1, Status: 1, Price: "x"}},
		} {
			t.Run(wsChannelName(tc.channel), func(t *testing.T) {
				t.Parallel()
				ex := newSpotWebsocketTestExchange(t)
				ex.SetTradeFeedStatus(true)
				err := ex.WebsocketHandleData(t.Context(), nil, wsPushFrame(t, tc.channel, time.Now().UnixMilli(), tc.body))
				assert.ErrorIs(t, err, strconv.ErrSyntax, "WebsocketHandleData should return the handler's error")
			})
		}
	})

	t.Run("an undecodable frame is reported", func(t *testing.T) {
		t.Parallel()
		ex := newSpotWebsocketTestExchange(t)
		assert.ErrorIs(t, ex.WebsocketHandleData(t.Context(), nil, []byte("no-separator-here")), proto.Error, "a frame which is not a push frame should be reported as a decode error")
	})

	t.Run("an unknown channel is relayed as unhandled", func(t *testing.T) {
		t.Parallel()
		ex := newSpotWebsocketTestExchange(t)
		raw := wsPushFrame(t, "spot@public.not.a.real.channel@100ms@BTCUSDT", 1,
			&mexc_proto_types.PublicAggreBookTickerV3Api{BidPrice: "1", BidQuantity: "1", AskPrice: "1", AskQuantity: "1"})
		require.NoError(t, ex.WebsocketHandleData(t.Context(), nil, raw), "WebsocketHandleData must not error")
		exp := websocket.UnhandledMessageWarning{Message: string(raw) + websocket.UnhandledMessage}
		assert.Equal(t, []any{exp}, drainData(t, ex), "the frame should be relayed as unhandled")
	})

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

// drainData returns everything an exchange's websocket has relayed so far
func drainData(tb testing.TB, ex *Exchange) []any {
	tb.Helper()
	var out []any
	for {
		select {
		case p := <-ex.Websocket.DataHandler.C:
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
		{"spot@" + channelBookTiker + "@100ms@BTCUSDT", channelBookTiker},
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

func TestWebsocketConnectPrivate(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := newLiveWebsocketExchange(t, liveReadOnly)
		conn, err := ex.Websocket.GetConnection(privateConnection)
		require.NoError(t, err, "GetConnection must not error")
		dialled, listenKey, found := strings.Cut(conn.GetURL(), "?listenKey=")
		require.True(t, found, "the private connection must be dialled with a listen key")
		assert.Equal(t, spotWebsocketURL, dialled, "the private connection should dial the spot websocket")
		assert.Contains(t, websocketLiveListenKeys(t.Context(), t, ex), listenKey, "the private connection's listen key should be valid")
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
	})
}

// listenKeyTestConn stands in for a manager connection: a connector dials it, and its renewer asks whether
// it is still connected.
type listenKeyTestConn struct {
	websocket.Connection
	url    string
	closed atomic.Bool
	dials  atomic.Int64
}

func (c *listenKeyTestConn) SetURL(u string) { c.url = u }

func (c *listenKeyTestConn) GetURL() string { return c.url }

func (c *listenKeyTestConn) Dial(context.Context, *gws.Dialer, http.Header, url.Values) error {
	c.dials.Add(1)
	return nil
}

func (c *listenKeyTestConn) SetupPingHandler(request.EndpointLimit, websocket.PingHandler) {}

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
// request's method and channel
type subscriptionTestConn struct {
	websocket.Connection
	replies map[string]string
	mu      sync.Mutex
	methods []string
	sent    []string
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
	return []byte(c.replies[p.Params[0]]), nil
}
