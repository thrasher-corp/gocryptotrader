package bithumb

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	testsubs "github.com/thrasher-corp/gocryptotrader/internal/testing/subscriptions"
)

var (
	wsTickerResp    = []byte(`{"type":"ticker","content":{"tickType":"24H","date":"20210811","time":"132017","openPrice":"33400","closePrice":"34010","lowPrice":"32660","highPrice":"34510","value":"45741663716.89916828275244531","volume":"1359398.496892086826189907","sellVolume":"198021.237915860451480504","buyVolume":"1161377.258976226374709403","prevClosePrice":"33530","chgRate":"1.83","chgAmt":"610","volumePower":"500","symbol":"UNI_KRW"}}`)
	wsTransResp     = []byte(`{"type":"transaction","content":{"list":[{"buySellGb":"1","contPrice":"1166","contQty":"125.2400","contAmt":"146029.8400","contDtm":"2021-08-13 15:23:42.911273","updn":"dn","symbol":"DAI_KRW"}]}}`)
	wsOrderbookResp = []byte(`{"type":"orderbookdepth","content":{"list":[{"symbol":"XLM_KRW","orderType":"ask","price":"401.2","quantity":"0","total":"0"},{"symbol":"XLM_KRW","orderType":"ask","price":"401.6","quantity":"21277.735","total":"1"},{"symbol":"XLM_KRW","orderType":"ask","price":"403.3","quantity":"4000","total":"1"},{"symbol":"XLM_KRW","orderType":"bid","price":"399.5","quantity":"0","total":"0"},{"symbol":"XLM_KRW","orderType":"bid","price":"398.2","quantity":"0","total":"0"},{"symbol":"XLM_KRW","orderType":"bid","price":"399.8","quantity":"31416.8779","total":"1"},{"symbol":"XLM_KRW","orderType":"bid","price":"398.5","quantity":"34328.387","total":"1"}],"datetime":"1628835823604483"}}`)
)

func TestWsHandleData(t *testing.T) {
	t.Parallel()

	pairs := currency.Pairs{currency.NewBTCUSDT()}

	dummy := Exchange{
		location: time.Local,
		Name:     "dummy",
		Features: exchange.Features{
			Enabled: exchange.FeaturesEnabled{SaveTradeData: true},
		},
		CurrencyPairs: currency.PairsManager{
			Pairs: map[asset.Item]*currency.PairStore{
				asset.Spot: {
					Available: pairs,
					Enabled:   pairs,
					ConfigFormat: &currency.PairFormat{
						Uppercase: true,
						Delimiter: currency.DashDelimiter,
					},
				},
			},
		},
		Websocket: websocket.NewManager(),
	}

	t.Cleanup(func() {
		assert.True(t, waitForWorkers(&dummy.Websocket.Wg), "orderbook workers should stop once their socket retires")
	})
	dummy.API.Endpoints = e.NewEndpoints()

	welcomeMsg := []byte(`{"status":"0000","resmsg":"Connected Successfully"}`)
	err := dummy.wsHandleData(t.Context(), nil, welcomeMsg)
	require.NoError(t, err, "wsHandleData must not error for the welcome message")

	err = dummy.wsHandleData(t.Context(), nil, []byte(`{"status":"1336","resmsg":"Failed"}`))
	require.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "wsHandleData must return a subscription failure for a failed status")

	err = dummy.wsHandleData(t.Context(), nil, wsTransResp)
	require.NoError(t, err, "wsHandleData must not error for a transaction")

	err = dummy.wsHandleData(t.Context(), nil, wsOrderbookResp)
	require.NoError(t, err, "wsHandleData must not error for an orderbook")

	err = dummy.wsHandleData(t.Context(), nil, wsTickerResp)
	require.NoError(t, err, "wsHandleData must not error for a ticker")
	tick, ok := (<-dummy.Websocket.DataHandler.C).Data.(*ticker.Price)
	require.True(t, ok, "ticker must send a price to the DataHandler")
	assert.Equal(t, 34010.0, tick.Last, "Last should be the latest close rather than the previous day's")
}

func TestSubToReq(t *testing.T) {
	t.Parallel()
	p := currency.Pairs{currency.NewPairWithDelimiter("BTC", "KRW", "_"), currency.NewPairWithDelimiter("ETH", "KRW", "_")}
	r, err := subToReq(&subscription.Subscription{Channel: subscription.AllTradesChannel}, p)
	require.NoError(t, err, "trade request must be supported")
	assert.Equal(t, "transaction", r.Type)
	assert.True(t, p.Equal(r.Symbols))
	r, err = subToReq(&subscription.Subscription{Channel: subscription.OrderbookChannel}, p)
	require.NoError(t, err, "orderbook request must be supported")
	assert.Equal(t, "orderbookdepth", r.Type)
	assert.True(t, p.Equal(r.Symbols))
	r, err = subToReq(&subscription.Subscription{Channel: subscription.TickerChannel, Interval: kline.OneHour}, p)
	require.NoError(t, err, "ticker request must be supported")
	assert.Equal(t, "ticker", r.Type)
	assert.True(t, p.Equal(r.Symbols))
	assert.Equal(t, []string{"1H"}, r.TickTypes)
	t.Run("unsupported channel", func(t *testing.T) {
		t.Parallel()
		_, err := subToReq(&subscription.Subscription{Channel: subscription.MyTradesChannel}, p)
		assert.ErrorIs(t, err, subscription.ErrNotSupported, "unsupported channel should return its sentinel")
	})
}

func TestGenerateSubscriptions(t *testing.T) {
	t.Parallel()
	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "Test instance Setup must not error")
	p := currency.Pairs{currency.NewPairWithDelimiter("BTC", "KRW", "_"), currency.NewPairWithDelimiter("ETH", "KRW", "_")}
	require.NoError(t, e.CurrencyPairs.StorePairs(asset.Spot, p, false))
	require.NoError(t, e.CurrencyPairs.StorePairs(asset.Spot, p, true))
	subs, err := e.generateSubscriptions(t.Context())
	require.NoError(t, err)
	exp := subscription.List{
		{Asset: asset.Spot, Channel: subscription.AllTradesChannel, Pairs: p, QualifiedChannel: `{"type":"transaction","symbols":["BTC_KRW","ETH_KRW"]}`},
		{Asset: asset.Spot, Channel: subscription.OrderbookChannel, Pairs: p, QualifiedChannel: `{"type":"orderbookdepth","symbols":["BTC_KRW","ETH_KRW"]}`},
		{
			Asset: asset.Spot, Channel: subscription.TickerChannel, Pairs: p, Interval: kline.ThirtyMin,
			QualifiedChannel: `{"type":"ticker","symbols":["BTC_KRW","ETH_KRW"],"tickTypes":["30M"]}`,
		},
	}
	testsubs.EqualLists(t, exp, subs)
	t.Run("unsupported channel", func(t *testing.T) {
		t.Parallel()
		_, err := subscription.List{{Channel: subscription.MyTradesChannel, Asset: asset.Spot, Pairs: p}}.ExpandTemplates(e)
		assert.ErrorIs(t, err, subscription.ErrNotSupported, "template expansion should preserve the unsupported channel error")
	})
}

type migrationTestConnection struct {
	websocket.Connection
	err     error
	payload []byte
	ping    websocket.PingHandler
}

func (c *migrationTestConnection) Dial(context.Context, *gws.Dialer, http.Header, url.Values) error {
	return c.err
}

func (c *migrationTestConnection) SetupPingHandler(_ request.EndpointLimit, handler websocket.PingHandler) {
	c.ping = handler
}

func (c *migrationTestConnection) SendJSONMessage(_ context.Context, _ request.EndpointLimit, payload any) error {
	c.payload, _ = json.Marshal(payload)
	return c.err
}

func TestSubscribe(t *testing.T) {
	t.Parallel()
	for _, fail := range []bool{false, true} {
		name := "success"
		if fail {
			name = "send failure"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must succeed")
			base, err := ex.Websocket.CreateTestConnection(asset.Spot)
			require.NoError(t, err, "managed connection must be configured")
			conn := &migrationTestConnection{Connection: base}
			require.NoError(t, ex.Websocket.TrackTestConnection(asset.Spot, conn), "connection must be tracked")
			if fail {
				conn.err = errors.New("send failed")
			}
			sub := &subscription.Subscription{Asset: asset.Spot, Channel: subscription.TickerChannel, QualifiedChannel: `{"type":"ticker","symbols":["BTC_KRW"],"tickTypes":["30M"]}`}
			err = ex.Subscribe(t.Context(), conn, subscription.List{sub})
			assert.JSONEq(t, sub.QualifiedChannel, string(conn.payload), "wire request should retain the qualified payload")
			if fail {
				assert.ErrorIs(t, err, conn.err, "send failure should propagate")
				assert.Nil(t, ex.Websocket.GetSubscription(sub), "failed subscription should not be registered")
			} else {
				require.NoError(t, err, "subscription must succeed")
				assert.Same(t, sub, ex.Websocket.GetSubscription(sub), "successful subscription should be registered")
				assert.Equal(t, subscription.SubscribedState, sub.State(), "subscription should be active")
			}
		})
	}
}

func TestDialWebsocket(t *testing.T) {
	t.Parallel()
	errDial := errors.New("dial failed")
	for _, tc := range []struct {
		name             string
		exchangeEnabled  bool
		websocketEnabled bool
		wantErr          error
	}{
		{name: "disabled exchange", websocketEnabled: true, wantErr: websocket.ErrWebsocketNotEnabled},
		{name: "disabled websocket", exchangeEnabled: true, wantErr: websocket.ErrWebsocketNotEnabled},
		{name: "dial failure", exchangeEnabled: true, websocketEnabled: true, wantErr: errDial},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.SetupWithConfig(ex, func(cfg *config.Exchange) {
				cfg.Features.Enabled.Websocket = tc.websocketEnabled
			}), "exchange setup must succeed")
			ex.SetEnabled(tc.exchangeEnabled)
			conn := &migrationTestConnection{err: errDial}
			err := ex.dialWebsocket(t.Context(), conn)
			assert.ErrorIs(t, err, tc.wantErr, "only an enabled exchange and websocket should reach the dialler")
			assert.Nil(t, ex.obm.feeds, "failed dial should not start orderbook workers")
			assert.Zero(t, conn.ping, "failed dial should not start a ping")
		})
	}

	t.Run("successful dial configures a protocol ping", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.SetupWithConfig(ex, func(cfg *config.Exchange) {
			cfg.Features.Enabled.Websocket = true
		}), "exchange setup must succeed")
		conn := new(migrationTestConnection)
		require.NoError(t, ex.dialWebsocket(t.Context(), conn), "dial must succeed")
		assert.Nil(t, ex.obm.feeds, "a dial alone should not start depth workers")
		assert.Equal(t, websocket.PingHandler{MessageType: gws.PingMessage, Delay: 10 * time.Second}, conn.ping, "connector should send a protocol ping every 10 seconds")
	})

	t.Run("managed reconnect", func(t *testing.T) {
		t.Parallel()
		var connections atomic.Int32
		requests := make(chan []byte, 2)
		server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := (&gws.Upgrader{}).Upgrade(w, r, nil)
			if !assert.NoError(t, err, "server should upgrade the connection") {
				return
			}
			defer conn.Close()
			connections.Add(1)
			for {
				_, payload, err := conn.ReadMessage()
				if err != nil {
					return
				}
				requests <- payload
				if err := conn.WriteMessage(gws.TextMessage, wsTickerResp); err != nil {
					return
				}
			}
		}))
		server.Start()
		ex := new(Exchange)
		websocketURL := "ws" + strings.TrimPrefix(server.URL, "http")
		require.NoError(t, testexch.SetupWithConfig(ex, func(cfg *config.Exchange) {
			cfg.API.Endpoints = map[string]string{exchange.WebsocketSpot.String(): websocketURL}
			cfg.Features.Enabled.Websocket = true
			cfg.ConnectionMonitorDelay = time.Hour
		}), "exchange must use the test websocket")
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel, Interval: kline.ThirtyMin}}
		t.Cleanup(func() { _ = ex.Websocket.Disable(); _ = ex.Websocket.Shutdown() })
		for i := range 2 {
			require.NoError(t, ex.Websocket.Connect(t.Context()), "managed connection must connect")
			conn, err := ex.Websocket.GetConnection(asset.Spot)
			require.NoError(t, err, "spot route must exist")
			assert.Equal(t, websocketURL, conn.GetURL(), "managed route should use configured endpoint")
			select {
			case payload := <-requests:
				var subscribeRequest WsSubscribe
				require.NoError(t, json.Unmarshal(payload, &subscribeRequest), "subscription request must decode")
				assert.Equal(t, "ticker", subscribeRequest.Type, "request should preserve the ticker channel")
				assert.Equal(t, []string{"30M"}, subscribeRequest.TickTypes, "request should preserve the interval")
			case <-time.After(5 * time.Second):
				t.Fatal("subscription must reach server")
			}
			select {
			case msg := <-ex.Websocket.DataHandler.C:
				assert.IsType(t, &ticker.Price{}, msg.Data, "manager reader should deliver the ticker")
			case <-time.After(5 * time.Second):
				t.Fatal("manager reader must deliver data")
			}
			require.NoError(t, ex.Websocket.Shutdown(), "shutdown must stop the reader and orderbook workers")
			assert.EqualValues(t, i+1, connections.Load(), "each lifecycle should establish one connection")
		}
	})

	t.Run("depth keeps seeding after a separate ticker socket retires", func(t *testing.T) {
		t.Parallel()
		depth := make(chan *gws.Conn, 1)
		tickerClosed := make(chan struct{})
		server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !gws.IsWebSocketUpgrade(r) {
				_, err := w.Write([]byte(testDepthSeed))
				assert.NoError(t, err, "server should send the seed")
				return
			}
			conn, err := (&gws.Upgrader{}).Upgrade(w, r, nil)
			if !assert.NoError(t, err, "server should upgrade the connection") {
				return
			}
			defer conn.Close()
			var sub WsSubscribe
			if !assert.NoError(t, conn.ReadJSON(&sub), "each socket should receive a subscription") {
				return
			}
			switch sub.Type {
			case "orderbookdepth":
				select {
				case depth <- conn:
				case <-time.After(5 * time.Second):
					assert.Fail(t, "the test should receive the depth socket")
					return
				}
			case "ticker":
				defer close(tickerClosed)
			default:
				assert.Failf(t, "unexpected subscription", "got %s", sub.Type)
			}
			_, _, _ = conn.ReadMessage()
		}))
		server.Start()
		ex := new(Exchange)
		require.NoError(t, testexch.SetupWithConfig(ex, func(cfg *config.Exchange) {
			cfg.API.Endpoints = map[string]string{
				exchange.RestSpot.String():      server.URL,
				exchange.WebsocketSpot.String(): "ws" + strings.TrimPrefix(server.URL, "http"),
			}
			cfg.Features.Enabled.Websocket = true
		}), "exchange must use the test endpoints")
		ex.Name = t.Name()
		t.Cleanup(func() {
			_ = ex.Websocket.Disable()
			_ = ex.Websocket.Shutdown()
		})
		// Force the same split as a partial subscription retry without relying on a failed write.
		ex.Websocket.MaxSubscriptionsPerConnection = 1
		pairs := currency.Pairs{currency.NewPairWithDelimiter("XLM", "KRW", "_"), currency.NewPairWithDelimiter("XRP", "KRW", "_")}
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, pairs, true), "both pairs must be enabled")
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel}}
		require.NoError(t, ex.Websocket.Connect(t.Context()), "depth must connect")
		var socket *gws.Conn
		select {
		case socket = <-depth:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the depth subscription must reach the server")
		}
		sendDepth := func(pair currency.Pair) {
			t.Helper()
			frame := strings.ReplaceAll(string(wsOrderbookResp), "XLM_KRW", pair.String())
			require.NoError(t, socket.WriteMessage(gws.TextMessage, []byte(frame)), "the original depth socket must accept the update")
			require.Eventuallyf(t, func() bool {
				book, err := ex.Websocket.Orderbook.GetOrderbook(pair, asset.Spot)
				return err == nil && len(book.Bids) > 0 && book.Bids[0].Price == 398
			}, 5*time.Second, 10*time.Millisecond, "the depth socket must seed %s", pair)
		}
		sendDepth(pairs[0])
		ex.Features.Subscriptions = append(ex.Features.Subscriptions, &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel, Interval: kline.ThirtyMin})
		require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "ticker must connect separately")
		ex.Features.Subscriptions = ex.Features.Subscriptions[:1]
		require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "only the ticker socket must retire")
		select {
		case <-tickerClosed:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the ticker socket must close")
		}
		sendDepth(pairs[1])
	})

	t.Run("order book reseeds after each dial", func(t *testing.T) {
		t.Parallel()
		// Both seeds postdate wsOrderbookResp, so its buffered update is dropped and each book is its dial's seed
		seeds := map[int32]string{
			1: testDepthSeed,
			2: `{"status":"0000","data":{"timestamp":"1628835823605","bids":[{"price":"399","quantity":"2"}],"asks":[{"price":"402","quantity":"1"}]}}`,
		}
		pair := currency.NewPairWithDelimiter("XLM", "KRW", "_")
		var dials, updates atomic.Int32
		server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !gws.IsWebSocketUpgrade(r) {
				assert.Equal(t, "/public/orderbook/XLM_KRW", r.URL.Path, "server should be asked for the pair's order book")
				assert.Equal(t, dials.Load(), updates.Load(), "order book seed should be requested only after the dial's update")
				_, err := w.Write([]byte(seeds[dials.Load()]))
				assert.NoError(t, err, "server should send the order book seed")
				return
			}
			conn, err := (&gws.Upgrader{}).Upgrade(w, r, nil)
			if !assert.NoError(t, err, "server should upgrade the connection") {
				return
			}
			defer conn.Close()
			dials.Add(1)
			for {
				_, payload, err := conn.ReadMessage()
				if err != nil {
					return
				}
				var subscribeRequest WsSubscribe
				if json.Unmarshal(payload, &subscribeRequest) == nil && subscribeRequest.Type == "orderbookdepth" && currency.Pairs(subscribeRequest.Symbols).Contains(pair, true) {
					updates.Add(1)
					if !assert.NoError(t, conn.WriteMessage(gws.TextMessage, wsOrderbookResp), "server should send the order book update") {
						return
					}
				}
			}
		}))
		server.Start()
		ex := new(Exchange)
		require.NoError(t, testexch.SetupWithConfig(ex, func(cfg *config.Exchange) {
			cfg.API.Endpoints = map[string]string{
				exchange.RestSpot.String():      server.URL,
				exchange.WebsocketSpot.String(): "ws" + strings.TrimPrefix(server.URL, "http"),
			}
			cfg.Features.Enabled.Websocket = false
		}), "exchange must use the test REST and websocket endpoints")
		ex.Name = t.Name()
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{pair}, true), "order book pair must be enabled")
		t.Cleanup(func() {
			_ = ex.Websocket.Disable()
			_ = ex.Websocket.Shutdown()
		})
		for i, dial := range []struct {
			subscriptions subscription.List
			bid           float64
		}{
			{subscriptions: defaultSubscriptions.Clone(), bid: 398},
			{subscriptions: subscription.List{{Enabled: true, Asset: asset.All, Channel: subscription.OrderbookChannel}}, bid: 399},
		} {
			ex.Features.Subscriptions = dial.subscriptions
			require.NoError(t, ex.Websocket.Enable(t.Context()), "enabling the manager must dial the configured websocket")
			assert.Eventuallyf(t, func() bool {
				book, err := ex.Websocket.Orderbook.GetOrderbook(pair, asset.Spot)
				return err == nil && len(book.Bids) != 0 && book.Bids[0].Price == dial.bid
			}, 5*time.Second, 10*time.Millisecond, "dial %d should serve the order book from its own REST seed", i+1)
			// Keep the monitor from redialling while the next subscription set is installed.
			require.NoError(t, ex.Websocket.Disable(), "the monitor must stop retrying the connection")
			if err := ex.Websocket.Shutdown(); err != nil {
				require.ErrorIs(t, err, websocket.ErrNotConnected, "shutdown must succeed unless the connection is already closed")
			}
		}
	})
}
