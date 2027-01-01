package engine

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/protocol"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/logtest"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
)

type syncTickerContextExchange struct {
	exchange.IBotExchange
	updateTickerFn func(context.Context, currency.Pair, asset.Item) (*ticker.Price, error)
}

func (s syncTickerContextExchange) SupportsRESTTickerBatchUpdates() bool {
	return false
}

func (s syncTickerContextExchange) UpdateTicker(ctx context.Context, pair currency.Pair, item asset.Item) (*ticker.Price, error) {
	if s.updateTickerFn != nil {
		return s.updateTickerFn(ctx, pair, item)
	}
	return nil, nil
}

func TestSetupSyncManager(t *testing.T) {
	t.Parallel()
	_, err := SetupSyncManager(nil, nil, nil, false)
	assert.ErrorIs(t, err, common.ErrNilPointer)

	_, err = SetupSyncManager(&config.SyncManagerConfig{}, nil, nil, false)
	assert.ErrorIs(t, err, errNoSyncItemsEnabled)

	_, err = SetupSyncManager(&config.SyncManagerConfig{SynchronizeTrades: true}, nil, nil, false)
	assert.ErrorIs(t, err, errNilExchangeManager)

	_, err = SetupSyncManager(&config.SyncManagerConfig{SynchronizeTrades: true}, &ExchangeManager{}, nil, false)
	assert.ErrorIs(t, err, errNilConfig)

	_, err = SetupSyncManager(&config.SyncManagerConfig{SynchronizeTrades: true}, &ExchangeManager{}, &config.RemoteControlConfig{}, true)
	assert.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)

	_, err = SetupSyncManager(&config.SyncManagerConfig{SynchronizeTrades: true, FiatDisplayCurrency: currency.BTC}, &ExchangeManager{}, &config.RemoteControlConfig{}, true)
	assert.ErrorIs(t, err, currency.ErrFiatDisplayCurrencyIsNotFiat)

	_, err = SetupSyncManager(&config.SyncManagerConfig{SynchronizeTrades: true, FiatDisplayCurrency: currency.USD}, &ExchangeManager{}, &config.RemoteControlConfig{}, true)
	assert.ErrorIs(t, err, common.ErrNilPointer)

	m, err := SetupSyncManager(&config.SyncManagerConfig{SynchronizeTrades: true, FiatDisplayCurrency: currency.USD, PairFormatDisplay: &currency.EMPTYFORMAT}, &ExchangeManager{}, &config.RemoteControlConfig{}, true)
	assert.NoError(t, err)

	if m == nil {
		t.Error("expected manager")
	}
}

func TestSyncManagerStart(t *testing.T) {
	t.Parallel()
	m, err := SetupSyncManager(&config.SyncManagerConfig{SynchronizeTrades: true, FiatDisplayCurrency: currency.USD, PairFormatDisplay: &currency.EMPTYFORMAT}, &ExchangeManager{}, &config.RemoteControlConfig{}, true)
	assert.NoError(t, err)

	em := NewExchangeManager()
	exch, err := em.NewExchangeByName("Bitstamp")
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	err = em.Add(exch)
	require.NoError(t, err)

	m.exchangeManager = em
	m.config.SynchronizeContinuously = true
	err = m.Start(t.Context())
	assert.NoError(t, err)

	err = m.Start(t.Context())
	assert.ErrorIs(t, err, ErrSubSystemAlreadyStarted)

	m = nil
	err = m.Start(t.Context())
	assert.ErrorIs(t, err, ErrNilSubsystem)
}

func TestSyncManagerStop(t *testing.T) {
	t.Parallel()
	var m *SyncManager
	err := m.Stop()
	assert.ErrorIs(t, err, ErrNilSubsystem)

	em := NewExchangeManager()
	exch, err := em.NewExchangeByName("Bitstamp")
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	err = em.Add(exch)
	require.NoError(t, err)

	m, err = SetupSyncManager(&config.SyncManagerConfig{SynchronizeTrades: true, SynchronizeContinuously: true, FiatDisplayCurrency: currency.USD, PairFormatDisplay: &currency.EMPTYFORMAT}, em, &config.RemoteControlConfig{}, false)
	assert.NoError(t, err)

	err = m.Stop()
	assert.ErrorIs(t, err, ErrSubSystemNotStarted)

	err = m.Start(t.Context())
	assert.NoError(t, err)

	err = m.Stop()
	assert.NoError(t, err)
}

type restTickerSyncExchange struct {
	exchange.IBotExchange
	batches, fail                             bool
	slot                                      *atomic.Int64
	requests, requestsHoldingSlot, cacheReads atomic.Int32
}

func (e *restTickerSyncExchange) GetName() string                      { return "Bitstamp" }
func (e *restTickerSyncExchange) SupportsRESTTickerBatchUpdates() bool { return e.batches }

func (e *restTickerSyncExchange) request() error {
	e.requests.Add(1)
	if e.slot.Load() == 1 {
		e.requestsHoldingSlot.Add(1)
	}
	if e.fail {
		return errors.New("request refused")
	}
	return nil
}

func (e *restTickerSyncExchange) UpdateTickers(context.Context, asset.Item) error {
	return e.request()
}

func (e *restTickerSyncExchange) UpdateTicker(_ context.Context, p currency.Pair, a asset.Item) (*ticker.Price, error) {
	if err := e.request(); err != nil {
		return nil, err
	}
	return &ticker.Price{Pair: p, AssetType: a}, nil
}

func (e *restTickerSyncExchange) GetCachedTicker(p currency.Pair, a asset.Item) (*ticker.Price, error) {
	e.cacheReads.Add(1)
	return &ticker.Price{Pair: p, AssetType: a}, nil
}

func TestSyncManagerSyncTicker(t *testing.T) {
	t.Parallel()

	t.Run("returns once the runtime context is cancelled", func(t *testing.T) {
		t.Parallel()
		em := NewExchangeManager()
		exch, err := em.NewExchangeByName("Bitstamp")
		require.NoError(t, err)
		exch.SetDefaults()

		started := make(chan context.Context, 1)
		wrapped := syncTickerContextExchange{
			IBotExchange: exch,
			updateTickerFn: func(ctx context.Context, _ currency.Pair, _ asset.Item) (*ticker.Price, error) {
				started <- ctx
				<-ctx.Done()
				return nil, ctx.Err()
			},
		}

		m, err := SetupSyncManager(&config.SyncManagerConfig{
			SynchronizeTicker:   true,
			FiatDisplayCurrency: currency.USD,
			PairFormatDisplay:   &currency.EMPTYFORMAT,
			TimeoutREST:         time.Millisecond,
			TimeoutWebsocket:    time.Second,
		}, em, &config.RemoteControlConfig{}, false)
		require.NoError(t, err)
		m.started.Store(true)
		m.initSyncCompleted.Store(true)

		runtimeCtx, cancel := context.WithCancel(t.Context())
		defer cancel()

		agent := newCurrencyPairSyncAgent(key.NewExchangeAssetPair(wrapped.GetName(), asset.Spot, currency.NewBTCUSD()))
		agent.trackers[SyncItemTicker] = &syncBase{IsUsingREST: true}

		done := make(chan struct{})
		go func() {
			m.syncTicker(runtimeCtx, agent, wrapped)
			close(done)
		}()

		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("expected update ticker call to start")
		}

		cancel()

		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("expected syncTicker to return after runtime context cancellation")
		}
	})

	for _, tc := range []struct {
		name              string
		batches           bool
		freshBatch        bool
		expiredBatch      bool
		fail              bool
		updatedWhileTaken bool
		requests          int32
		cacheReads        int32
	}{
		{name: "a fresh batch is read from the cache while the REST calls are taken", batches: true, freshBatch: true, updatedWhileTaken: true, cacheReads: 1},
		{name: "a due batch waits for a free REST call", batches: true, requests: 1, cacheReads: 1},
		{name: "an expired batch waits for a free REST call", batches: true, expiredBatch: true, requests: 1, cacheReads: 1},
		{name: "a failed batch releases its REST call", batches: true, fail: true, requests: 1},
		{name: "a single ticker waits for a free REST call", requests: 1},
		{name: "a failed single ticker releases its REST call", fail: true, requests: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, err := SetupSyncManager(&config.SyncManagerConfig{
				SynchronizeTicker:   true,
				NumWorkers:          3,
				TimeoutREST:         time.Minute,
				TimeoutWebsocket:    time.Minute,
				FiatDisplayCurrency: currency.USD,
				PairFormatDisplay:   &currency.EMPTYFORMAT,
			}, NewExchangeManager(), &config.RemoteControlConfig{}, false)
			require.NoError(t, err, "SetupSyncManager must not error")
			m.started.Store(true)
			m.initSyncCompleted.Store(true)
			m.exchangeCount.Store(2)
			held, ok := m.tryAcquireExchangeREST("Bitstamp")
			require.True(t, ok, "an order book sync must take the exchange's only REST call")
			if tc.freshBatch {
				m.getTickerBatchRefreshGuard(key.ExchangeAsset{Exchange: "Bitstamp", Asset: asset.Spot}).lastRequested = time.Now()
			}
			if tc.expiredBatch {
				m.getTickerBatchRefreshGuard(key.ExchangeAsset{Exchange: "Bitstamp", Asset: asset.Spot}).lastRequested = time.Now().Add(-2 * time.Minute)
			}
			c := m.add(key.NewExchangeAssetPair("Bitstamp", asset.Spot, currency.NewBTCUSD()), syncBase{IsUsingREST: true})
			e := &restTickerSyncExchange{batches: tc.batches, fail: tc.fail, slot: held}

			syncWithin(t, m.syncTicker, c, e)
			require.Zero(t, e.requests.Load(), "no REST request must be made while the exchange's REST calls are taken")
			require.Equal(t, tc.updatedWhileTaken, c.trackers[SyncItemTicker].HaveData, "the ticker must only be updated from a fresh batch while the REST calls are taken")

			held.Add(-1)
			syncWithin(t, m.syncTicker, c, e)
			assert.Equal(t, tc.requests, e.requests.Load(), "REST requests should be made once a REST call is free")
			assert.Equal(t, tc.requests, e.requestsHoldingSlot.Load(), "each REST request should hold the exchange's REST call")
			assert.Equal(t, tc.cacheReads, e.cacheReads.Load(), "the batch cache should be read as expected")
			assert.True(t, c.trackers[SyncItemTicker].HaveData, "the ticker should be updated")
			assert.Zero(t, held.Load(), "every REST call should be released")
		})
	}

	t.Run("a ticker whose connection is down is polled once REST would update it", func(t *testing.T) {
		t.Parallel()
		pair := currency.NewBTCUSD()
		e := newStreamTestExchange(t, subscription.TickerChannel, pair, true, false)
		m, c := newQuietPair(t, pair, 30*time.Minute, time.Hour)
		for range 2 {
			m.syncTicker(t.Context(), c, e)
			assert.Equal(t, []key.ExchangeAssetPair{c.Key}, e.tickers, "the ticker should be polled once until it is stale again")
			assert.Empty(t, e.books, "the order book should not be polled for a ticker")
		}
		assert.True(t, c.trackers[SyncItemTicker].IsUsingREST, "the ticker should be marked as using REST")
	})

	testSyncTickerBatchGuard(t)
	testUpdateDuringRequest(t, SyncItemTicker, false)
	testUpdateDuringRequest(t, SyncItemTicker, true)
}

// testUpdateDuringRequest has the websocket update an item, and another worker reach it, while a worker requests it
func testUpdateDuringRequest(t *testing.T, item syncItemType, batched bool) {
	t.Helper()
	name := "a websocket update during the request"
	if batched {
		name += " of a batch"
	}
	t.Run(name, func(t *testing.T) {
		t.Parallel()
		m, c := newQuietPair(t, currency.NewBTCUSD(), time.Hour, time.Hour)
		s := c.trackers[item]
		*s = syncBase{IsUsingREST: true}
		syncItem := m.syncTicker
		if item == SyncItemOrderbook {
			syncItem = m.syncOrderbook
		}
		var e exchange.IBotExchange
		requests := 0
		during := func() {
			requests++
			if requests > 1 {
				return
			}
			syncWithin(t, syncItem, c, e)
			for other := range c.polls {
				if syncItemType(other) != item && assert.Truef(t, c.polls[other].TryLock(), "the request should leave the pair's %s to other workers", syncItemType(other)) {
					c.polls[other].Unlock()
				}
			}
			require.True(t, c.locks[item].TryLock(), "the request must leave the item's lock free")
			c.locks[item].Unlock()
			require.NoError(t, m.WebsocketUpdate(c.Key.Exchange, c.Pair, c.Key.Asset, item, nil), "WebsocketUpdate must not error during the request")
			assert.True(t, s.IsUsingWebsocket && s.HaveData, "the websocket's update should be recorded during the request")
			c.locks[item].Lock()
			updated := s.LastUpdated
			time.AfterFunc(20*time.Millisecond, func() {
				assert.Equal(t, updated, s.LastUpdated, "the reply should not be recorded while the item's lock is held")
				c.locks[item].Unlock()
			})
		}
		e = isolatedRESTSyncExchange{
			updateTickerFn: func(context.Context, currency.Pair, asset.Item) (*ticker.Price, error) {
				during()
				return &ticker.Price{}, nil
			},
			updateOrderbookFn: func(context.Context, currency.Pair, asset.Item) (*orderbook.Book, error) {
				during()
				return &orderbook.Book{}, nil
			},
		}
		if batched {
			e = &batchTickerFuncExchange{IBotExchange: e, updateTickers: func(context.Context) error {
				during()
				return nil
			}}
		}
		syncItem(t.Context(), c, e)
		require.Eventually(t, c.locks[item].TryLock, 5*time.Second, time.Millisecond, "the item's lock must be free once the reply is recorded")
		assert.Equal(t, 1, requests, "one worker at a time should request the item")
		assert.True(t, s.IsUsingWebsocket, "the reply should leave the item to the websocket")
	})
}

// streamTestExchange records the pairs whose tickers and order books it is asked for over REST
type streamTestExchange struct {
	websocketTestExchange
	withoutREST    bool
	batched        bool
	tickers, books []key.ExchangeAssetPair
}

func (e *streamTestExchange) SupportsREST() bool { return !e.withoutREST }

func (e *streamTestExchange) SupportsRESTTickerBatchUpdates() bool { return e.batched }

func (e *streamTestExchange) UpdateTicker(_ context.Context, p currency.Pair, a asset.Item) (*ticker.Price, error) {
	e.tickers = append(e.tickers, key.NewExchangeAssetPair(e.name, a, p))
	return &ticker.Price{}, nil
}

func (e *streamTestExchange) UpdateOrderbook(_ context.Context, p currency.Pair, a asset.Item) (*orderbook.Book, error) {
	e.books = append(e.books, key.NewExchangeAssetPair(e.name, a, p))
	return &orderbook.Book{}, nil
}

// newStreamTestExchange returns an exchange whose websocket has one connection up and an optional one to stream a futures
// pair's channel, which is refused if down. Neither is dialled if disconnected
func newStreamTestExchange(t *testing.T, channel string, pair currency.Pair, down, disconnected bool) *streamTestExchange {
	t.Helper()
	ws := websocket.NewManager()
	require.NoError(t, ws.Setup(&websocket.ManagerSetup{
		ExchangeConfig: &config.Exchange{
			Name:                    websocketTestExchangeName,
			Features:                &config.FeaturesConfig{Enabled: config.FeaturesEnabledConfig{Websocket: true}},
			WebsocketTrafficTimeout: time.Hour,
		},
		Features:                     &protocol.Features{},
		UseMultiConnectionManagement: true,
	}), "Setup must not error")
	e := &streamTestExchange{name: websocketTestExchangeName, ws: ws}
	t.Cleanup(func() { assert.NoError(t, e.Shutdown(), "Shutdown should not error") })
	server, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, mockws.EchoHandler))
	for _, optional := range []bool{false, true} {
		require.NoError(t, ws.SetupNewConnection(&websocket.ConnectionSetup{
			URL:                      "ws" + strings.TrimPrefix(server.URL, "http"),
			MessageFilter:            optional,
			Optional:                 optional,
			SubscriptionsNotRequired: !optional,
			Connector: func(ctx context.Context, conn websocket.Connection) error {
				if optional && down {
					return errExpectedTestError
				}
				return conn.Dial(ctx, dialer, nil, nil)
			},
			GenerateSubscriptions: func(context.Context) (subscription.List, error) {
				return subscription.List{{Channel: channel, Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{pair}}}, nil
			},
			Subscriber: func(_ context.Context, conn websocket.Connection, subs subscription.List) error {
				return ws.AddSuccessfulSubscriptions(conn, subs...)
			},
			Unsubscriber: func(context.Context, websocket.Connection, subscription.List) error { return nil },
			Handler:      func(context.Context, websocket.Connection, []byte) error { return nil },
		}), "SetupNewConnection must not error")
	}
	if disconnected {
		return e
	}
	if err := ws.Connect(t.Context()); down {
		require.ErrorIs(t, err, errExpectedTestError, "Connect must return why the optional connection was refused")
	} else {
		require.NoError(t, err, "Connect must not error")
	}
	require.True(t, ws.IsConnected(), "the websocket must be connected")
	return e
}

// newQuietPair returns a sync manager, whose timeout is ten minutes for REST, and a futures pair that was added a day ago
// and that the websocket last updated as long ago as quiet
func newQuietPair(t *testing.T, pair currency.Pair, quiet, timeoutWebsocket time.Duration) (*SyncManager, *currencyPairSyncAgent) {
	t.Helper()
	m, err := SetupSyncManager(&config.SyncManagerConfig{
		SynchronizeTicker:       true,
		SynchronizeOrderbook:    true,
		TimeoutREST:             10 * time.Minute,
		TimeoutWebsocket:        timeoutWebsocket,
		LogSwitchProtocolEvents: true,
		FiatDisplayCurrency:     currency.USD,
		PairFormatDisplay:       &currency.EMPTYFORMAT,
	}, NewExchangeManager(), &config.RemoteControlConfig{}, false)
	require.NoError(t, err, "SetupSyncManager must not error")
	m.started.Store(true)
	m.initSyncStarted.Store(true)
	m.initSyncCompleted.Store(true)
	c := m.add(key.NewExchangeAssetPair(websocketTestExchangeName, asset.USDTMarginedFutures, pair), syncBase{IsUsingWebsocket: true, HaveData: true, LastUpdated: time.Now().Add(-quiet)})
	c.Created = time.Now().Add(-24 * time.Hour)
	return m, c
}

func TestSyncManagerDowngradeToREST(t *testing.T) {
	// Not parallel: the logger captured is process-wide
	pair := currency.NewBTCUSD()
	for _, tc := range []struct {
		name string
		// down has the item's stream refused, disconnected has the websocket not connected at all, and lost has it
		// disconnected since
		down, disconnected, lost bool
		noWebsocket              error
		withoutREST              bool
		// batched has REST update every ticker at once
		batched bool
		onREST  bool
		silent  bool
		// quiet is how long ago the item was updated, never if unset
		quiet time.Duration
		// added is how long ago the pair was added, a day if unset
		added time.Duration
		// timeoutWebsocket is an hour if unset
		timeoutWebsocket time.Duration
		// ticker and book are the timeouts logged as each is switched to REST, and unset if it is left as it is
		ticker, book time.Duration
	}{
		{name: "already on REST", down: true, onREST: true, quiet: 2 * time.Hour},
		{name: "exchange without REST", down: true, withoutREST: true, quiet: 2 * time.Hour},
		{name: "streamed, quiet for less than the websocket timeout", quiet: 30 * time.Minute},
		{name: "streamed, quiet for longer", quiet: 2 * time.Hour, ticker: time.Hour},
		{name: "disconnected, quiet for less than the websocket timeout", disconnected: true, quiet: 30 * time.Minute},
		{name: "disconnected, quiet for longer", disconnected: true, quiet: 2 * time.Hour, ticker: time.Hour, book: time.Hour},
		{name: "disconnected, quiet for longer with its pair added since", disconnected: true, quiet: 2 * time.Hour, added: 30 * time.Minute},
		{name: "disconnected, quiet for longer without logging it", disconnected: true, silent: true, quiet: 2 * time.Hour, ticker: time.Hour, book: time.Hour},
		{name: "no websocket, quiet for longer than its timeout", noWebsocket: errExpectedTestError, quiet: 2 * time.Hour, ticker: time.Hour, book: time.Hour},
		{name: "stream down, quiet for less than the REST timeout", down: true, quiet: 5 * time.Minute},
		{name: "stream down, quiet for longer", down: true, quiet: 30 * time.Minute, ticker: 10 * time.Minute, book: 10 * time.Minute},
		{name: "stream down, quiet for longer on an exchange with batched tickers", down: true, batched: true, quiet: 30 * time.Minute, ticker: 10 * time.Minute, book: 10 * time.Minute},
		{name: "stream down, quiet for longer with its pair added since", down: true, quiet: 30 * time.Minute, added: 5 * time.Minute},
		{name: "stream down, never updated since its pair was added", down: true, added: 30 * time.Minute, ticker: 10 * time.Minute, book: 10 * time.Minute},
		{name: "stream down before the websocket disconnected, quiet for longer", down: true, lost: true, quiet: 30 * time.Minute, ticker: 10 * time.Minute, book: 10 * time.Minute},
		{name: "stream down, quiet for longer than a websocket timeout below the REST one", down: true, quiet: 5 * time.Minute, timeoutWebsocket: time.Minute, ticker: time.Minute, book: time.Minute},
	} {
		for _, item := range []struct {
			item    syncItemType
			channel string
			timeout time.Duration
		}{
			{SyncItemTicker, subscription.TickerChannel, tc.ticker},
			{SyncItemOrderbook, subscription.OrderbookChannel, tc.book},
		} {
			t.Run(tc.name+", "+item.channel, func(t *testing.T) {
				logged := logtest.CaptureText(t, "switching from websocket to rest")
				e := newStreamTestExchange(t, item.channel, pair, tc.down, tc.disconnected)
				if tc.lost {
					require.NoError(t, e.ws.Shutdown(), "Shutdown must not error")
				}
				e.websocketErr, e.withoutREST, e.batched = tc.noWebsocket, tc.withoutREST, tc.batched
				m, c := newQuietPair(t, pair, tc.quiet, cmp.Or(tc.timeoutWebsocket, time.Hour))
				m.config.LogSwitchProtocolEvents = !tc.silent
				if tc.added != 0 {
					c.Created = time.Now().Add(-tc.added)
				}
				s := c.trackers[item.item]
				if tc.quiet == 0 {
					s.LastUpdated, s.HaveData = time.Time{}, false
				}
				s.IsUsingWebsocket, s.IsUsingREST = !tc.onREST, tc.onREST
				m.downgradeToREST(c, e, item.item, item.channel)
				switched := item.timeout != 0
				assert.Equal(t, tc.onREST || switched, s.IsUsingREST, "the item should use REST only once it is switched to it")
				assert.Equal(t, !tc.onREST && !switched, s.IsUsingWebsocket, "the item should use the websocket until it is switched to REST")
				assert.Equal(t, tc.quiet != 0, s.HaveData, "a switch should not count as an update")
				var want []logtest.Line
				if switched && !tc.silent {
					want = []logtest.Line{{Header: "[WARN]", SubLogger: "SYNC", Message: websocketTestExchangeName + " btcusd USDTMARGINEDFUTURES: No " + item.channel + " update after " + item.timeout.String() + ", switching from websocket to rest"}}
				}
				assert.Equal(t, want, logged(), "a switch should be logged once, with the timeout that ran out")
			})
		}
	}
}

func TestNewCurrencyPairSyncAgent(t *testing.T) {
	t.Parallel()
	started := time.Now()
	k := key.NewExchangeAssetPair(websocketTestExchangeName, asset.Spot, currency.NewBTCUSD())
	c := newCurrencyPairSyncAgent(k)
	assert.Equal(t, k, c.Key, "newCurrencyPairSyncAgent should keep the key")
	assert.Equal(t, currency.NewBTCUSD(), c.Pair, "newCurrencyPairSyncAgent should take the pair from the key")
	assert.WithinRange(t, c.Created, started, time.Now(), "newCurrencyPairSyncAgent should date the agent now")
	for _, item := range []syncItemType{SyncItemTicker, SyncItemOrderbook, SyncItemTrade} {
		assert.Nilf(t, c.trackers[item], "newCurrencyPairSyncAgent should leave %s without a tracker", item)
		assert.Truef(t, c.locks[item].TryLock() && c.polls[item].TryLock(), "newCurrencyPairSyncAgent should give %s its own locks", item)
	}
}

func TestSyncManagerPollDue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		onREST bool
		quiet  time.Duration
		due    bool
	}{
		{name: "on REST, quiet for less than its timeout", onREST: true, quiet: 5 * time.Minute},
		{name: "on REST, quiet for longer", onREST: true, quiet: 15 * time.Minute, due: true},
		{name: "streamed, quiet for less than the websocket timeout", quiet: 30 * time.Minute},
		{name: "streamed, quiet for longer", quiet: 2 * time.Hour, due: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, c := newQuietPair(t, currency.NewBTCUSD(), tc.quiet, time.Hour)
			s := c.trackers[SyncItemTicker]
			s.IsUsingWebsocket, s.IsUsingREST = !tc.onREST, tc.onREST
			e := &streamTestExchange{websocketErr: errExpectedTestError}
			var due bool
			waitOnLock(t, &c.locks[SyncItemTicker], func() {
				due = m.pollDue(c, e, SyncItemTicker, subscription.TickerChannel)
			})()
			assert.Equal(t, tc.due, due, "pollDue should report whether the item is due a request")
			assert.Equal(t, tc.onREST || tc.due, s.IsUsingREST, "pollDue should switch an item to REST once its stream has stopped")
			assert.True(t, c.locks[SyncItemTicker].TryLock(), "pollDue should release the item's lock")
		})
	}
}

func TestSyncManagerSyncOrderbook(t *testing.T) {
	t.Parallel()
	testUpdateDuringRequest(t, SyncItemOrderbook, false)
	pair := currency.NewBTCUSD()
	for _, tc := range []struct {
		name string
		// channel and pair are what the websocket's optional connection is to stream, and down has it refused
		channel      string
		pair         currency.Pair
		down         bool
		disconnected bool
		quiet        time.Duration
		polled       bool
	}{
		{name: "a quiet book is left to the connection streaming it", channel: subscription.OrderbookChannel, pair: pair, quiet: 2 * time.Hour},
		{name: "a book is polled while the connection to stream it is down", channel: subscription.OrderbookChannel, pair: pair, down: true, quiet: 2 * time.Hour, polled: true},
		{name: "a book whose connection is down is polled once REST would update it", channel: subscription.OrderbookChannel, pair: pair, down: true, quiet: 30 * time.Minute, polled: true},
		{name: "a book is not polled while the connection to stream another is down", channel: subscription.OrderbookChannel, pair: currency.NewBTCUSDT(), down: true, quiet: 2 * time.Hour},
		{name: "a book whose subscription is switched off is not polled", channel: subscription.TickerChannel, pair: pair, down: true, quiet: 2 * time.Hour},
		{name: "a book is polled while the websocket is disconnected", channel: subscription.OrderbookChannel, pair: pair, disconnected: true, quiet: 2 * time.Hour, polled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newStreamTestExchange(t, tc.channel, tc.pair, tc.down, tc.disconnected)
			m, c := newQuietPair(t, pair, tc.quiet, time.Hour)
			var polled []key.ExchangeAssetPair
			if tc.polled {
				polled = append(polled, c.Key)
			}
			for range 2 {
				m.syncOrderbook(t.Context(), c, e)
				assert.Equal(t, polled, e.books, "a stale book should be polled once until it is stale again, and only without its stream")
				assert.Empty(t, e.tickers, "the ticker should not be polled for a book")
			}
			book := c.trackers[SyncItemOrderbook]
			assert.Equal(t, tc.polled, book.IsUsingREST, "only a polled book should be marked as using REST")
			require.NoError(t, m.WebsocketUpdate(websocketTestExchangeName, pair, asset.USDTMarginedFutures, SyncItemOrderbook, nil), "WebsocketUpdate must not error")
			assert.True(t, book.IsUsingWebsocket && !book.IsUsingREST, "an update should return the book to its stream")
		})
	}
}

func TestPrintCurrencyFormat(t *testing.T) {
	t.Parallel()
	c := printCurrencyFormat(1337, currency.BTC)
	if c == "" {
		t.Error("expected formatted currency")
	}
}

func TestPrintConvertCurrencyFormat(t *testing.T) {
	t.Parallel()
	c := printConvertCurrencyFormat(1337, currency.BTC, currency.USD)
	if c == "" {
		t.Error("expected formatted currency")
	}
}

func TestPrintTickerSummary(t *testing.T) {
	t.Parallel()
	var m *SyncManager
	m.PrintTickerSummary(&ticker.Price{}, "REST", nil)

	em := NewExchangeManager()
	exch, err := em.NewExchangeByName("Bitstamp")
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	err = em.Add(exch)
	require.NoError(t, err)

	m, err = SetupSyncManager(&config.SyncManagerConfig{SynchronizeTrades: true, SynchronizeContinuously: true, FiatDisplayCurrency: currency.USD, PairFormatDisplay: &currency.EMPTYFORMAT}, em, &config.RemoteControlConfig{}, false)
	assert.NoError(t, err)

	m.started.Store(true)
	m.PrintTickerSummary(&ticker.Price{
		Pair: currency.NewBTCUSDT(),
	}, "REST", nil)
	m.fiatDisplayCurrency = currency.USD
	m.PrintTickerSummary(&ticker.Price{
		Pair: currency.NewPair(currency.AUD, currency.USD),
	}, "REST", nil)

	m.fiatDisplayCurrency = currency.JPY
	m.PrintTickerSummary(&ticker.Price{
		Pair: currency.NewPair(currency.AUD, currency.USD),
	}, "REST", nil)

	m.PrintTickerSummary(&ticker.Price{
		Pair: currency.NewPair(currency.AUD, currency.USD),
	}, "REST", errors.New("test"))

	m.PrintTickerSummary(&ticker.Price{
		Pair: currency.NewPair(currency.AUD, currency.USD),
	}, "REST", common.ErrNotYetImplemented)
}

// TestPrintOrderbookSummary is not parallel, as it captures the process-wide logger
func TestPrintOrderbookSummary(t *testing.T) {
	logged := logtest.Capture(t)
	silent := func(t *testing.T, m *SyncManager, result *orderbook.Book, err error) {
		t.Helper()
		before := len(logged())
		m.PrintOrderbookSummary(result, "REST", err)
		assert.Len(t, logged(), before, "PrintOrderbookSummary should not log")
	}

	// The cases on m run in turn, with m changed between some of them, so later cases also cover what earlier calls left
	// on it
	var m *SyncManager
	t.Run("nil manager", func(t *testing.T) { silent(t, m, nil, nil) })

	m = &SyncManager{config: config.SyncManagerConfig{SynchronizeOrderbook: true}}
	t.Run("stopped", func(t *testing.T) { silent(t, m, &orderbook.Book{}, nil) })
	t.Run("stopped while logging sync update events", func(t *testing.T) {
		silent(t, &SyncManager{config: config.SyncManagerConfig{SynchronizeOrderbook: true, LogSyncUpdateEvents: true}}, &orderbook.Book{}, nil)
	})

	m.started.Store(true)
	m.config.SynchronizeOrderbook = false
	t.Run("not synchronising orderbooks", func(t *testing.T) { silent(t, m, &orderbook.Book{}, errors.New("test")) })

	m.config.SynchronizeOrderbook = true
	t.Run("not logging sync update events", func(t *testing.T) { silent(t, m, &orderbook.Book{}, nil) })

	m.config.LogSyncUpdateEvents = true
	result := &orderbook.Book{
		Exchange: "Bitstamp",
		Pair:     currency.NewBTCUSD(),
		Asset:    asset.Spot,
		Bids:     orderbook.Levels{{Price: 100, Amount: 1}, {Price: 99, Amount: 0.5}},
		Asks:     orderbook.Levels{{Price: 101, Amount: 2}},
	}
	for _, tc := range []struct {
		name   string
		result *orderbook.Book
		err    error
		exp    logtest.Line
	}{
		{name: "error without a result", err: errors.New("test"), exp: logtest.Line{Header: "[ERROR]", SubLogger: "ORDERBOOK", Message: "Failed to get REST orderbook. Error: test"}},
		{name: "not yet implemented", result: result, err: common.ErrNotYetImplemented, exp: logtest.Line{Header: "[WARN]", SubLogger: "ORDERBOOK", Message: "Failed to get REST orderbook for Bitstamp BTCUSD spot. Error: " + common.ErrNotYetImplemented.Error()}},
		{name: "error with a result", result: result, err: errors.New("test"), exp: logtest.Line{Header: "[ERROR]", SubLogger: "ORDERBOOK", Message: "Failed to get REST orderbook for Bitstamp BTCUSD spot. Error: test"}},
		{name: "summary", result: result, exp: logtest.Line{Header: "[INFO]", SubLogger: "SYNC", Message: "Bitstamp REST btcusd SPOT ORDERBOOK: Bids len: 2 Amount: 1.500000 BTC. Total value: 149.5 Asks len: 1 Amount: 2.000000 BTC. Total value: 202"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(logged())
			m.PrintOrderbookSummary(tc.result, "REST", tc.err)
			lines := logged()
			require.Len(t, lines, before+1, "PrintOrderbookSummary must log one line")
			assert.Equal(t, tc.exp, lines[before], "PrintOrderbookSummary should log the expected line")
		})
	}
}

// TestHandleWebsocketDepth is not parallel, as it captures the process-wide logger
func TestHandleWebsocketDepth(t *testing.T) {
	logged := logtest.Capture(t)
	deploy := func(t *testing.T, p currency.Pair) *orderbook.Depth {
		t.Helper()
		snapshot := &orderbook.Book{
			Exchange:    "Bitstamp",
			Pair:        p,
			Asset:       asset.Spot,
			LastUpdated: time.Now(),
			Bids:        orderbook.Levels{{Price: 100, Amount: 1}, {Price: 99, Amount: 0.5}},
			Asks:        orderbook.Levels{{Price: 101, Amount: 2}},
		}
		d := orderbook.NewDepth(uuid.NewV4())
		d.AssignOptions(snapshot)
		require.NoError(t, d.LoadSnapshot(snapshot), "LoadSnapshot must not error")
		return d
	}
	newSyncer := func(events bool) (*SyncManager, *syncBase) {
		m := &SyncManager{
			config:        config.SyncManagerConfig{SynchronizeOrderbook: true, LogSyncUpdateEvents: events},
			currencyPairs: make(map[key.ExchangeAssetPair]*currencyPairSyncAgent),
		}
		m.started.Store(true)
		m.initSyncStarted.Store(true)
		tracker := &syncBase{HaveData: true} // already holding data, so the update does not count towards an initial sync
		agent := &currencyPairSyncAgent{Pair: currency.NewBTCUSDT(), trackers: make([]*syncBase, SyncItemTrade+1), locks: make([]sync.Mutex, SyncItemTrade+1)}
		agent.trackers[SyncItemOrderbook] = tracker
		m.currencyPairs[key.NewExchangeAssetPair("Bitstamp", asset.Spot, currency.NewBTCUSDT())] = agent
		return m, tracker
	}

	t.Run("not running", func(t *testing.T) {
		before := len(logged())
		var m *SyncManager
		assert.NoError(t, m.handleWebsocketDepth("Bitstamp", deploy(t, currency.NewBTCUSDT())), "handleWebsocketDepth should accept a depth without a sync manager")
		assert.NoError(t, new(SyncManager).handleWebsocketDepth("Bitstamp", deploy(t, currency.NewBTCUSDT())), "handleWebsocketDepth should accept a depth while stopped")
		assert.Len(t, logged(), before, "handleWebsocketDepth should not log while not running")
	})

	for _, tc := range []struct {
		name   string
		adjust func(*SyncManager)
	}{
		{name: "configured but stopped", adjust: func(m *SyncManager) { m.started.Store(false) }},
		{name: "ticker sync only", adjust: func(m *SyncManager) { m.config.SynchronizeOrderbook, m.config.SynchronizeTicker = false, true }},
		{name: "trade sync only", adjust: func(m *SyncManager) { m.config.SynchronizeOrderbook, m.config.SynchronizeTrades = false, true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := newSyncer(true)
			tc.adjust(m)
			before := len(logged())
			require.NoError(t, m.handleWebsocketDepth("Bitstamp", deploy(t, currency.NewBTCUSDT())), "handleWebsocketDepth must not error")
			assert.Len(t, logged(), before, "handleWebsocketDepth should not log the depth")
		})
	}

	t.Run("records the update", func(t *testing.T) {
		m, tracker := newSyncer(false)
		before := len(logged())
		require.NoError(t, m.handleWebsocketDepth("Bitstamp", deploy(t, currency.NewBTCUSDT())), "handleWebsocketDepth must not error")
		assert.True(t, tracker.IsUsingWebsocket, "handleWebsocketDepth should record a websocket orderbook update")
		assert.False(t, tracker.LastUpdated.IsZero(), "handleWebsocketDepth should record when the orderbook updated")
		assert.Len(t, logged(), before, "handleWebsocketDepth should not log unless sync update events are logged")
	})

	t.Run("logs the summary", func(t *testing.T) {
		m, _ := newSyncer(true)
		before := len(logged())
		require.NoError(t, m.handleWebsocketDepth("Bitstamp", deploy(t, currency.NewBTCUSDT())), "handleWebsocketDepth must not error")
		exp := logtest.Line{Header: "[INFO]", SubLogger: "SYNC", Message: "Bitstamp websocket btcusdt SPOT ORDERBOOK: Bids len: 2 Amount: 1.500000 BTC. Total value: 149.5 Asks len: 1 Amount: 2.000000 BTC. Total value: 202"}
		assert.Equal(t, []logtest.Line{exp}, logged()[before:], "handleWebsocketDepth should log the depth's summary with its totals")
	})

	t.Run("untracked pair", func(t *testing.T) {
		m, _ := newSyncer(true)
		before := len(logged())
		err := m.handleWebsocketDepth("Bitstamp", deploy(t, currency.NewBTCUSD()))
		assert.ErrorIs(t, err, errCouldNotSyncNewData, "handleWebsocketDepth should sync the depth's own pair")
		assert.Len(t, logged(), before, "handleWebsocketDepth should not log an update it could not record")
	})

	t.Run("invalid depth", func(t *testing.T) {
		d := deploy(t, currency.NewBTCUSDT())
		require.ErrorIs(t, d.Invalidate(nil), orderbook.ErrOrderbookInvalid, "Invalidate must invalidate the depth")
		var m *SyncManager
		assert.ErrorIs(t, m.handleWebsocketDepth("Bitstamp", d), orderbook.ErrOrderbookInvalid, "handleWebsocketDepth should return an invalid depth's error")
	})
}

// TestLogOrderbookSummary is not parallel, as it captures the process-wide logger
func TestLogOrderbookSummary(t *testing.T) {
	logged := logtest.Capture(t)
	summary := orderbook.DepthSummary{
		Exchange:   "Bitstamp",
		Asset:      asset.Spot,
		BidCount:   2,
		AskCount:   3,
		BidsAmount: 1.5,
		BidsValue:  150,
		AsksAmount: 2.5,
		AsksValue:  250,
	}
	for _, tc := range []struct {
		name        string
		displayFiat currency.Code
		pair        currency.Pair
		exp         string
	}{
		{name: "crypto quote", pair: currency.NewBTCUSDT(), exp: "Bitstamp websocket btcusdt SPOT ORDERBOOK: Bids len: 2 Amount: 1.500000 BTC. Total value: 150 Asks len: 3 Amount: 2.500000 BTC. Total value: 250"},
		{name: "quote is the display currency", displayFiat: currency.USD, pair: currency.NewBTCUSD(), exp: "Bitstamp websocket btcusd SPOT ORDERBOOK: Bids len: 2 Amount: 1.500000 BTC. Total value: $150.00000000 Asks len: 3 Amount: 2.500000 BTC. Total value: $250.00000000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &SyncManager{fiatDisplayCurrency: tc.displayFiat}
			m.started.Store(true)
			before := len(logged())
			s := summary
			s.Pair = tc.pair
			m.logOrderbookSummary(&s, "websocket")
			lines := logged()
			require.Len(t, lines, before+1, "logOrderbookSummary must log one line")
			assert.Equal(t, logtest.Line{Header: "[INFO]", SubLogger: "SYNC", Message: tc.exp}, lines[before], "logOrderbookSummary should log the summary")
		})
	}
}

func TestWaitForInitialSync(t *testing.T) {
	var m *SyncManager
	err := m.WaitForInitialSync()
	require.ErrorIs(t, err, ErrNilSubsystem)

	m = &SyncManager{}
	err = m.WaitForInitialSync()
	require.ErrorIs(t, err, ErrSubSystemNotStarted)

	m.started.Store(true)
	err = m.WaitForInitialSync()
	require.NoError(t, err)
}

func TestSyncManagerWebsocketUpdate(t *testing.T) {
	t.Parallel()
	var m *SyncManager
	err := m.WebsocketUpdate("", currency.EMPTYPAIR, 1, 47, nil)
	require.ErrorIs(t, err, ErrNilSubsystem)

	m = &SyncManager{}
	err = m.WebsocketUpdate("", currency.EMPTYPAIR, 1, 47, nil)
	require.ErrorIs(t, err, ErrSubSystemNotStarted)

	m.started.Store(true)
	// not started initial sync
	err = m.WebsocketUpdate("", currency.EMPTYPAIR, 1, 47, nil)
	require.NoError(t, err)

	m.initSyncStarted.Store(true)
	// orderbook not enabled
	err = m.WebsocketUpdate("", currency.EMPTYPAIR, asset.Spot, SyncItemOrderbook, nil)
	require.NoError(t, err)

	m.config.SynchronizeOrderbook = true
	// ticker not enabled
	err = m.WebsocketUpdate("", currency.EMPTYPAIR, asset.Spot, SyncItemTicker, nil)
	require.NoError(t, err)

	m.config.SynchronizeTicker = true
	// trades not enabled
	err = m.WebsocketUpdate("", currency.EMPTYPAIR, asset.Spot, SyncItemTrade, nil)
	require.NoError(t, err)

	m.config.SynchronizeTrades = true
	err = m.WebsocketUpdate("", currency.EMPTYPAIR, asset.Spot, 1336, nil)
	require.ErrorIs(t, err, errUnknownSyncItem)

	err = m.WebsocketUpdate("", currency.EMPTYPAIR, asset.Spot, SyncItemOrderbook, nil)
	require.ErrorIs(t, err, errCouldNotSyncNewData)

	m.add(key.NewExchangeAssetPair("", asset.Spot, currency.EMPTYPAIR), syncBase{})
	m.initSyncWG.Add(3)
	// orderbook match
	err = m.WebsocketUpdate("", currency.EMPTYPAIR, asset.Spot, SyncItemOrderbook, errors.New("test"))
	require.NoError(t, err)

	// ticker match
	err = m.WebsocketUpdate("", currency.EMPTYPAIR, asset.Spot, SyncItemTicker, errors.New("test"))
	require.NoError(t, err)

	// trades match
	err = m.WebsocketUpdate("", currency.EMPTYPAIR, asset.Spot, SyncItemTrade, errors.New("test"))
	require.NoError(t, err)

	t.Run("concurrent add", func(t *testing.T) {
		t.Parallel()
		m, err := SetupSyncManager(&config.SyncManagerConfig{
			SynchronizeTicker:   true,
			FiatDisplayCurrency: currency.USD,
			PairFormatDisplay:   &currency.EMPTYFORMAT,
			TimeoutREST:         time.Second,
			TimeoutWebsocket:    time.Second,
		}, &ExchangeManager{}, &config.RemoteControlConfig{}, false)
		require.NoError(t, err, "SetupSyncManager must not error")
		m.started.Store(true)
		m.initSyncStarted.Store(true)
		m.initSyncCompleted.Store(true)

		pair := currency.NewBTCUSDT()
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			for i := range 200 {
				p := currency.NewPair(currency.NewCode("BTC"), currency.NewCode("USD"+string(rune('A'+i%26))))
				m.add(key.NewExchangeAssetPair("Binance", asset.Spot, p), syncBase{IsUsingWebsocket: true})
			}
		}()
		go func() {
			defer wg.Done()
			for range 200 {
				_ = m.WebsocketUpdate("Binance", pair, asset.Spot, SyncItemTicker, nil)
			}
		}()
		finished := make(chan struct{})
		go func() {
			wg.Wait()
			close(finished)
		}()
		waitForClose(t, finished, "adds and updates must finish")
	})

	t.Run("waits for a worker that holds the item's lock", func(t *testing.T) {
		t.Parallel()
		m, c := newQuietPair(t, currency.NewBTCUSD(), time.Hour, time.Hour)
		var err error
		release := waitOnLock(t, &c.locks[SyncItemOrderbook], func() {
			err = m.WebsocketUpdate(c.Key.Exchange, c.Pair, c.Key.Asset, SyncItemOrderbook, nil)
		})
		require.Eventually(t, m.mux.TryLock, 5*time.Second, time.Millisecond, "an update that waits must leave the manager's lock to the workers")
		m.mux.Unlock()
		release()
		require.NoError(t, err, "WebsocketUpdate must not error once the lock is free")
		assert.WithinDuration(t, time.Now(), c.trackers[SyncItemOrderbook].LastUpdated, time.Minute, "the update should be recorded")
	})
}

type isolatedRESTSyncExchange struct {
	exchange.IBotExchange
	name              string
	pairs             currency.Pairs
	updateTickerFn    func(context.Context, currency.Pair, asset.Item) (*ticker.Price, error)
	updateOrderbookFn func(context.Context, currency.Pair, asset.Item) (*orderbook.Book, error)
}

func (e isolatedRESTSyncExchange) GetName() string                           { return e.name }
func (e isolatedRESTSyncExchange) SupportsWebsocket() bool                   { return false }
func (e isolatedRESTSyncExchange) SupportsREST() bool                        { return true }
func (e isolatedRESTSyncExchange) SupportsRESTTickerBatchUpdates() bool      { return false }
func (e isolatedRESTSyncExchange) IsAssetWebsocketSupported(asset.Item) bool { return false }

func (e isolatedRESTSyncExchange) GetAssetTypes(bool) asset.Items {
	return asset.Items{asset.Spot}
}

func (e isolatedRESTSyncExchange) GetEnabledPairs(asset.Item) (currency.Pairs, error) {
	return e.pairs, nil
}

func (e isolatedRESTSyncExchange) UpdateTicker(ctx context.Context, pair currency.Pair, item asset.Item) (*ticker.Price, error) {
	return e.updateTickerFn(ctx, pair, item)
}

func (e isolatedRESTSyncExchange) UpdateOrderbook(ctx context.Context, pair currency.Pair, item asset.Item) (*orderbook.Book, error) {
	return e.updateOrderbookFn(ctx, pair, item)
}

func TestSyncManagerSlowExchangeDoesNotStarveOtherExchanges(t *testing.T) {
	t.Parallel()
	em := NewExchangeManager()

	baseSlow, err := em.NewExchangeByName("Bitstamp")
	require.NoError(t, err)
	baseSlow.SetDefaults()

	baseFast, err := em.NewExchangeByName("Bitstamp")
	require.NoError(t, err)
	baseFast.SetDefaults()

	slowPairs := currency.Pairs{
		currency.NewBTCUSD(),
		currency.NewPair(currency.ETH, currency.USD),
		currency.NewPair(currency.LTC, currency.USD),
		currency.NewPair(currency.XRP, currency.USD),
	}
	fastPairs := currency.Pairs{currency.NewBTCUSD()}

	var slowInFlight, slowMaxInFlight atomic.Int32
	var fastTickers, fastOrderbooks atomic.Int32
	blockCh := make(chan struct{})
	defer close(blockCh)

	recordSlow := func(ctx context.Context) error {
		cur := slowInFlight.Add(1)
		defer slowInFlight.Add(-1)
		for {
			prev := slowMaxInFlight.Load()
			if cur <= prev || slowMaxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		select {
		case <-blockCh:
		case <-ctx.Done():
		}
		return ctx.Err()
	}

	require.NoError(t, em.Add(isolatedRESTSyncExchange{
		IBotExchange: baseSlow,
		name:         "SlowExchange",
		pairs:        slowPairs,
		updateTickerFn: func(ctx context.Context, _ currency.Pair, _ asset.Item) (*ticker.Price, error) {
			return nil, recordSlow(ctx)
		},
		updateOrderbookFn: func(ctx context.Context, _ currency.Pair, _ asset.Item) (*orderbook.Book, error) {
			return nil, recordSlow(ctx)
		},
	}))
	require.NoError(t, em.Add(isolatedRESTSyncExchange{
		IBotExchange: baseFast,
		name:         "FastExchange",
		pairs:        fastPairs,
		updateTickerFn: func(_ context.Context, p currency.Pair, _ asset.Item) (*ticker.Price, error) {
			fastTickers.Add(1)
			return &ticker.Price{Pair: p}, nil
		},
		updateOrderbookFn: func(_ context.Context, p currency.Pair, _ asset.Item) (*orderbook.Book, error) {
			fastOrderbooks.Add(1)
			return &orderbook.Book{Pair: p}, nil
		},
	}))

	m, err := SetupSyncManager(&config.SyncManagerConfig{
		SynchronizeContinuously: true,
		SynchronizeTicker:       true,
		SynchronizeOrderbook:    true,
		NumWorkers:              3,
		TimeoutREST:             40 * time.Millisecond,
		TimeoutWebsocket:        40 * time.Millisecond,
		FiatDisplayCurrency:     currency.USD,
		PairFormatDisplay:       &currency.EMPTYFORMAT,
	}, em, &config.RemoteControlConfig{}, false)
	require.NoError(t, err)
	m.initSyncCompleted.Store(true)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	require.NoError(t, m.Start(ctx))
	defer func() {
		cancel()
		_ = m.Stop()
	}()

	require.Eventually(t, func() bool {
		return slowMaxInFlight.Load() >= 1 && fastTickers.Load() >= 3 && fastOrderbooks.Load() >= 3
	}, 2*time.Second, 20*time.Millisecond, "slow exchange must hold a REST worker while the fast exchange ticker and orderbook keep refreshing")

	assert.Equal(t, int32(1), slowMaxInFlight.Load(), "slow exchange should hold exactly its one REST worker")
}

func TestSyncManagerWorker(t *testing.T) {
	t.Parallel()

	t.Run("an exchange loaded at run time joins the share", func(t *testing.T) {
		t.Parallel()
		em := NewExchangeManager()
		require.NoError(t, em.Add(isolatedRESTSyncExchange{name: "FirstExchange"}), "Add must not error")
		m, err := SetupSyncManager(&config.SyncManagerConfig{
			SynchronizeTicker:   true,
			NumWorkers:          3,
			TimeoutREST:         10 * time.Millisecond,
			TimeoutWebsocket:    10 * time.Millisecond,
			FiatDisplayCurrency: currency.USD,
			PairFormatDisplay:   &currency.EMPTYFORMAT,
		}, em, &config.RemoteControlConfig{}, false)
		require.NoError(t, err, "SetupSyncManager must not error")
		m.started.Store(true)
		m.shutdown = make(chan bool)
		stopped := make(chan struct{})
		go func() {
			m.worker(t.Context())
			close(stopped)
		}()
		t.Cleanup(func() {
			close(m.shutdown)
			select {
			case <-stopped:
			case <-time.After(5 * time.Second):
				t.Error("worker should stop once shut down")
			}
		})

		require.Eventually(t, func() bool { return m.exchangeCount.Load() == 1 }, 5*time.Second, 10*time.Millisecond, "the worker must count the loaded exchange")
		require.NoError(t, em.Add(isolatedRESTSyncExchange{name: "SecondExchange"}), "Add must not error")
		assert.Eventually(t, func() bool { return m.exchangeCount.Load() == 2 }, 5*time.Second, 10*time.Millisecond, "the worker should count an exchange loaded at run time")
	})
}

func TestSyncManagerTryAcquireExchangeREST(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		workers   int
		exchanges int64
		admitted  int
	}{
		{name: "exchange count not yet stored admits every worker", workers: 15, exchanges: 0, admitted: 15},
		{name: "one exchange may use every worker", workers: 15, exchanges: 1, admitted: 15},
		{name: "one worker is always admitted", workers: 1, exchanges: 2, admitted: 1},
		{name: "workers are shared between exchanges", workers: 15, exchanges: 2, admitted: 7},
		{name: "a sixth of the workers when many exchanges are loaded", workers: 15, exchanges: 23, admitted: 2},
		{name: "share rounds down", workers: 3, exchanges: 2, admitted: 1},
		{name: "more exchanges than workers still admits one", workers: 3, exchanges: 5, admitted: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := &SyncManager{config: config.SyncManagerConfig{NumWorkers: tc.workers}}
			m.exchangeCount.Store(tc.exchanges)
			var admitted int
			for range tc.workers {
				if _, ok := m.tryAcquireExchangeREST("Bitstamp"); ok {
					admitted++
				}
			}
			assert.Equal(t, tc.admitted, admitted, "tryAcquireExchangeREST should admit the exchange's share of workers")
		})
	}

	t.Run("a call admitted with one exchange loaded still counts once a second loads", func(t *testing.T) {
		t.Parallel()
		m := &SyncManager{config: config.SyncManagerConfig{NumWorkers: 2}}
		m.exchangeCount.Store(1)
		_, ok := m.tryAcquireExchangeREST("Bitstamp")
		require.True(t, ok, "first call must be admitted")
		m.exchangeCount.Store(2)
		_, ok = m.tryAcquireExchangeREST("Bitstamp")
		assert.False(t, ok, "the first call should already fill a share of one")
	})

	t.Run("a released slot is admitted again and exchanges are capped apart", func(t *testing.T) {
		t.Parallel()
		m := &SyncManager{config: config.SyncManagerConfig{NumWorkers: 3}}
		m.exchangeCount.Store(2)
		counter, ok := m.tryAcquireExchangeREST("Bitstamp")
		require.True(t, ok, "first slot must be admitted")
		require.NotNil(t, counter, "a capped slot must return its counter")
		_, ok = m.tryAcquireExchangeREST("Bitstamp")
		assert.False(t, ok, "a full exchange should refuse another slot")
		_, ok = m.tryAcquireExchangeREST("Kraken")
		assert.True(t, ok, "another exchange should keep its own slot")
		counter.Add(-1)
		_, ok = m.tryAcquireExchangeREST("Bitstamp")
		assert.True(t, ok, "a released slot should be admitted again")
	})
}

func TestSyncManagerGetExchangeRESTCounter(t *testing.T) {
	t.Parallel()
	m := &SyncManager{}
	counter := m.getExchangeRESTCounter("Bitstamp")
	require.NotNil(t, counter, "a new exchange must get a counter")
	assert.Same(t, counter, m.getExchangeRESTCounter("Bitstamp"), "the same exchange should get the same counter")
	assert.NotSame(t, counter, m.getExchangeRESTCounter("Kraken"), "another exchange should get its own counter")

	for _, tc := range []struct {
		name     string
		existing bool
	}{
		{name: "a new counter does not wait for the lock a ticker batch holds"},
		{name: "an existing counter does not wait for the lock a ticker batch holds", existing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := &SyncManager{}
			if tc.existing {
				m.getExchangeRESTCounter("Bitstamp")
			}
			m.mux.Lock()
			got := make(chan *atomic.Int64, 1)
			go func() { got <- m.getExchangeRESTCounter("Bitstamp") }()
			select {
			case gotCounter := <-got:
				m.mux.Unlock()
				assert.NotNil(t, gotCounter, "a counter should be returned while m.mux is held")
			case <-time.After(5 * time.Second):
				m.mux.Unlock()
				require.Fail(t, "getExchangeRESTCounter must not wait for m.mux")
			}
		})
	}
}

type blockingBatchExchange struct {
	exchange.IBotExchange
	started     chan struct{}
	release     chan struct{}
	startOnce   sync.Once
	updateCount atomic.Int32
}

func (b *blockingBatchExchange) SupportsRESTTickerBatchUpdates() bool { return true }

func (b *blockingBatchExchange) UpdateTickers(ctx context.Context, _ asset.Item) error {
	b.updateCount.Add(1)
	b.startOnce.Do(func() { close(b.started) })
	select {
	case <-b.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (b *blockingBatchExchange) GetCachedTicker(currency.Pair, asset.Item) (*ticker.Price, error) {
	return &ticker.Price{}, nil
}

func waitForClose(t *testing.T, ch <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		require.FailNow(t, msg)
	}
}

// waitOnLock holds lock, checks that fn waits for it, and returns a function that frees it and waits for fn to return
func waitOnLock(t *testing.T, lock sync.Locker, fn func()) (release func()) {
	t.Helper()
	lock.Lock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
		assert.Fail(t, "the lock should be waited for")
	case <-time.After(20 * time.Millisecond): // Gives fn time to reach the lock
	}
	return func() {
		t.Helper()
		lock.Unlock()
		waitForClose(t, done, "the call must return once the lock is free")
	}
}

// syncWithin runs a worker's pass over an item and fails the test if it has not returned within waitForClose's bound
func syncWithin(t *testing.T, syncItem func(context.Context, *currencyPairSyncAgent, exchange.IBotExchange), c *currencyPairSyncAgent, e exchange.IBotExchange) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		syncItem(t.Context(), c, e)
	}()
	waitForClose(t, done, "the worker's pass over the item must return")
}

func testSyncTickerBatchGuard(t *testing.T) {
	t.Helper()
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName("Binance")
	require.NoError(t, err, "NewExchangeByName must not error")
	exch.SetDefaults()

	newManager := func(t *testing.T, timeoutREST time.Duration) *SyncManager {
		t.Helper()
		m, err := SetupSyncManager(&config.SyncManagerConfig{
			SynchronizeTicker:   true,
			FiatDisplayCurrency: currency.USD,
			PairFormatDisplay:   &currency.EMPTYFORMAT,
			TimeoutREST:         timeoutREST,
			TimeoutWebsocket:    time.Second,
		}, em, &config.RemoteControlConfig{}, false)
		require.NoError(t, err, "SetupSyncManager must not error")
		m.started.Store(true)
		m.initSyncCompleted.Store(true)
		return m
	}
	newAgent := func(exchangeName string, a asset.Item, pair currency.Pair) *currencyPairSyncAgent {
		agent := newCurrencyPairSyncAgent(key.NewExchangeAssetPair(exchangeName, a, pair))
		agent.trackers[SyncItemTicker] = &syncBase{IsUsingREST: true}
		return agent
	}
	newBatching := func(e exchange.IBotExchange) *blockingBatchExchange {
		return &blockingBatchExchange{
			IBotExchange: e,
			started:      make(chan struct{}),
			release:      make(chan struct{}),
		}
	}
	syncTicker := func(t *testing.T, m *SyncManager, agent *currencyPairSyncAgent, e exchange.IBotExchange) <-chan struct{} {
		t.Helper()
		done := make(chan struct{})
		go func() {
			m.syncTicker(t.Context(), agent, e)
			close(done)
		}()
		return done
	}

	t.Run("a held batch guard does not block manager lookups", func(t *testing.T) {
		t.Parallel()
		m := newManager(t, time.Millisecond)
		batching := newBatching(exch)
		batchKey := key.ExchangeAsset{Exchange: batching.GetName(), Asset: asset.Spot}
		heldGuard := m.getTickerBatchRefreshGuard(batchKey)
		pair := currency.NewBTCUSDT()
		done := syncTicker(t, m, newAgent(batching.GetName(), asset.Spot, pair), batching)
		waitForClose(t, batching.started, "batch request must start")

		if heldGuard.mux.TryLock() {
			heldGuard.mux.Unlock()
			t.Error("the batch request should hold its refresh guard")
		}

		looked := make(chan *tickerBatchRefreshGuard, 1)
		go func() {
			guard := m.getTickerBatchRefreshGuard(batchKey)
			m.get(key.NewExchangeAssetPair("Kraken", asset.Spot, pair))
			looked <- guard
		}()
		select {
		case got := <-looked:
			assert.Same(t, heldGuard, got, "lookup should return the existing guard while it is held")
		case <-time.After(5 * time.Second):
			t.Error("manager lookups should finish while the batch request is in flight")
		}
		close(batching.release)
		waitForClose(t, done, "syncTicker must return once the batch request returns")
	})

	t.Run("a worker started during the batch request syncs without requesting it again", func(t *testing.T) {
		t.Parallel()
		m := newManager(t, time.Minute)
		batching := newBatching(exch)
		done1 := syncTicker(t, m, newAgent(batching.GetName(), asset.Spot, currency.NewBTCUSDT()), batching)
		waitForClose(t, batching.started, "batch request must start")
		second := newAgent(batching.GetName(), asset.Spot, currency.NewPair(currency.ETH, currency.USDT))
		done2 := syncTicker(t, m, second, batching)

		close(batching.release)
		waitForClose(t, done1, "first worker must return once the batch request returns")
		waitForClose(t, done2, "second worker must return once the batch request returns")
		assert.True(t, second.trackers[SyncItemTicker].HaveData, "second worker should sync its ticker from the batch cache")
		assert.Zero(t, second.trackers[SyncItemTicker].NumErrors, "second worker should read the batch cache without error")
		require.Equal(t, int32(1), batching.updateCount.Load(), "concurrent workers for the same exchange and asset must only send one batch request")
	})

	t.Run("a worker refused a REST call does not wait for the batch request in flight", func(t *testing.T) {
		t.Parallel()
		m := newManager(t, time.Minute)
		m.config.NumWorkers = 3
		m.exchangeCount.Store(2)
		batching := newBatching(exch)
		done := syncTicker(t, m, newAgent(batching.GetName(), asset.Spot, currency.NewBTCUSDT()), batching)
		waitForClose(t, batching.started, "batch request must start")

		refused := newAgent(batching.GetName(), asset.Spot, currency.NewPair(currency.ETH, currency.USDT))
		syncWithin(t, m.syncTicker, refused, batching)
		assert.False(t, refused.trackers[SyncItemTicker].HaveData, "a refused worker should leave its ticker to a later pass")

		close(batching.release)
		waitForClose(t, done, "first worker must return once the batch request returns")
		syncWithin(t, m.syncTicker, refused, batching)
		assert.True(t, refused.trackers[SyncItemTicker].HaveData, "a later pass should sync the ticker from the batch cache")
		assert.Zero(t, refused.trackers[SyncItemTicker].NumErrors, "a later pass should read the batch cache without error")
		assert.Equal(t, int32(1), batching.updateCount.Load(), "one batch request should cover both pairs")
	})

	kraken, err := em.NewExchangeByName("Kraken")
	require.NoError(t, err, "NewExchangeByName must not error")
	kraken.SetDefaults()
	for _, tc := range []struct {
		name       string
		heldAsset  asset.Item
		other      exchange.IBotExchange
		otherAsset asset.Item
	}{
		{name: "another exchange's batch is requested while one is in flight", heldAsset: asset.Spot, other: kraken, otherAsset: asset.Spot},
		{name: "another asset's batch is requested while one is in flight", heldAsset: asset.Spot, other: exch, otherAsset: asset.Margin},
		{name: "another futures asset's batch is requested while one is in flight", heldAsset: asset.USDTMarginedFutures, other: exch, otherAsset: asset.CoinMarginedFutures},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newManager(t, time.Minute)
			held := newBatching(exch)
			heldDone := syncTicker(t, m, newAgent(exch.GetName(), tc.heldAsset, currency.NewBTCUSDT()), held)
			waitForClose(t, held.started, "held batch request must start")

			other := newBatching(tc.other)
			close(other.release)
			otherDone := syncTicker(t, m, newAgent(tc.other.GetName(), tc.otherAsset, currency.NewBTCUSDT()), other)
			waitForClose(t, otherDone, "other batch must not wait for the held one")
			assert.Equal(t, int32(1), other.updateCount.Load(), "other batch should be requested while the held one is in flight")

			close(held.release)
			waitForClose(t, heldDone, "held worker must return once its batch request returns")
			assert.Equal(t, int32(1), held.updateCount.Load(), "held batch should be requested once")
		})
	}

	t.Run("a worker queued behind the batch request does not block another exchange's lookup", func(t *testing.T) {
		t.Parallel()
		m := newManager(t, time.Minute)
		batching := newBatching(exch)
		first := syncTicker(t, m, newAgent(exch.GetName(), asset.Spot, currency.NewBTCUSDT()), batching)
		waitForClose(t, batching.started, "batch request must start")
		second := syncTicker(t, m, newAgent(exch.GetName(), asset.Spot, currency.NewPair(currency.ETH, currency.USDT)), batching)
		// Gives the second worker time to queue behind the batch request.
		time.Sleep(20 * time.Millisecond)

		looked := make(chan struct{})
		go func() {
			m.get(key.NewExchangeAssetPair("Kraken", asset.Spot, currency.NewBTCUSDT()))
			close(looked)
		}()
		waitForClose(t, looked, "another exchange's lookup must not wait for a worker queued behind the batch request")
		close(batching.release)
		waitForClose(t, first, "first worker must return once the batch request returns")
		waitForClose(t, second, "second worker must return once the batch request returns")
	})

	t.Run("later workers read the batch cache and release its lock", func(t *testing.T) {
		t.Parallel()
		m := newManager(t, time.Minute)
		// Far below the REST timeout, so a stamp compared with the websocket timeout would expire at once.
		m.config.TimeoutWebsocket = time.Nanosecond
		batching := newBatching(exch)
		close(batching.release)
		for _, pair := range []currency.Pair{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT), currency.NewPair(currency.LTC, currency.USDT)} {
			agent := newAgent(exch.GetName(), asset.Spot, pair)
			waitForClose(t, syncTicker(t, m, agent, batching), "syncTicker must return")
			assert.Truef(t, agent.trackers[SyncItemTicker].HaveData, "%s ticker should be synced", pair)
			assert.Zerof(t, agent.trackers[SyncItemTicker].NumErrors, "%s ticker should sync without error", pair)
		}
		assert.Equal(t, int32(1), batching.updateCount.Load(), "later workers should read the batch cache")
	})

	for _, tc := range []struct {
		name         string
		updateErr    error
		cacheErr     error
		cancelFirst  bool
		cacheErrored bool
	}{
		{name: "a failed batch request releases its lock and counts as requested", updateErr: errors.New("batch request failed")},
		{name: "a failed cache read releases the batch lock and counts as requested", cacheErr: ticker.ErrTickerNotFound, cacheErrored: true},
		{name: "a cancelled worker releases the batch lock and counts as requested", cancelFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newManager(t, time.Minute)
			var requests atomic.Int32
			failing := &batchTickerFuncExchange{IBotExchange: exch, cacheErr: tc.cacheErr, updateTickers: func(ctx context.Context) error {
				requests.Add(1)
				if tc.updateErr != nil {
					return tc.updateErr
				}
				return ctx.Err()
			}}
			for i, pair := range []currency.Pair{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT), currency.NewPair(currency.LTC, currency.USDT)} {
				ctx, cancel := context.WithCancel(t.Context())
				if i == 0 && tc.cancelFirst {
					cancel()
				}
				agent := newAgent(exch.GetName(), asset.Spot, pair)
				done := make(chan struct{})
				go func() {
					defer close(done)
					m.syncTicker(ctx, agent, failing)
				}()
				waitForClose(t, done, "syncTicker must return")
				cancel()
				assert.Truef(t, agent.trackers[SyncItemTicker].HaveData, "%s ticker sync should be recorded", pair)
				wantErrors := 0
				if i == 0 || tc.cacheErrored {
					wantErrors = 1
				}
				assert.Equalf(t, wantErrors, agent.trackers[SyncItemTicker].NumErrors, "%s ticker should record %d errors", pair, wantErrors)
			}
			assert.Equal(t, int32(1), requests.Load(), "batch should not be requested again within the REST timeout")
		})
	}

	t.Run("a batch older than the REST timeout is requested again after cache reads", func(t *testing.T) {
		t.Parallel()
		m := newManager(t, 100*time.Millisecond)
		batching := newBatching(exch)
		close(batching.release)
		for i, pair := range []currency.Pair{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT), currency.NewPair(currency.LTC, currency.USDT)} {
			if i > 0 {
				time.Sleep(60 * time.Millisecond)
			}
			waitForClose(t, syncTicker(t, m, newAgent(exch.GetName(), asset.Spot, pair), batching), "syncTicker must return")
		}
		assert.GreaterOrEqual(t, batching.updateCount.Load(), int32(2), "batch should be requested again once older than the REST timeout")
	})

	contended := []currency.Code{currency.BTC, currency.ETH, currency.LTC, currency.XRP, currency.BCH, currency.ADA, currency.DOT, currency.SOL, currency.DOGE, currency.TRX, currency.LINK, currency.UNI, currency.ATOM, currency.XLM, currency.ETC, currency.FIL}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "a batch is not requested again within the REST timeout of its last return"},
		{name: "a failed batch is not requested again within the REST timeout of its last return", err: errors.New("batch request failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const timeoutREST = 250 * time.Microsecond
			m := newManager(t, timeoutREST)
			epoch := time.Now()
			var requests, inFlight, overlapping, early atomic.Int32
			var lastReturn atomic.Int64
			slow := &batchTickerFuncExchange{IBotExchange: exch, updateTickers: func(context.Context) error {
				requests.Add(1)
				if inFlight.Add(1) > 1 {
					overlapping.Add(1)
				}
				defer inFlight.Add(-1)
				if last := lastReturn.Load(); last != 0 && time.Since(epoch)-time.Duration(last) <= timeoutREST {
					early.Add(1)
				}
				// Holding each request lets other workers find the batch due and queue behind it.
				time.Sleep(2 * time.Millisecond)
				lastReturn.Store(int64(time.Since(epoch)))
				return tc.err
			}}
			deadline := time.Now().Add(time.Second)
			var wg sync.WaitGroup
			for _, base := range contended {
				agent := newAgent(exch.GetName(), asset.Spot, currency.NewPair(base, currency.USDT))
				wg.Go(func() {
					for requests.Load() < 20 && time.Now().Before(deadline) {
						m.syncTicker(t.Context(), agent, slow)
					}
				})
			}
			finished := make(chan struct{})
			go func() {
				wg.Wait()
				close(finished)
			}()
			// Each queued worker still takes the batch lock once after the deadline, so a slow scheduler can need longer than the usual bound to drain them.
			select {
			case <-finished:
			case <-time.After(20 * time.Second):
				require.FailNow(t, "workers must return")
			}
			assert.Zero(t, overlapping.Load(), "batch requests should not overlap")
			assert.Zero(t, early.Load(), "batch should not be requested again within the REST timeout of its last return")
		})
	}
}

type batchTickerFuncExchange struct {
	exchange.IBotExchange
	updateTickers func(context.Context) error
	cacheErr      error
}

func (b *batchTickerFuncExchange) SupportsRESTTickerBatchUpdates() bool { return true }

func (b *batchTickerFuncExchange) UpdateTickers(ctx context.Context, _ asset.Item) error {
	return b.updateTickers(ctx)
}

func (b *batchTickerFuncExchange) GetCachedTicker(currency.Pair, asset.Item) (*ticker.Price, error) {
	if b.cacheErr != nil {
		return nil, b.cacheErr
	}
	return &ticker.Price{}, nil
}

func TestSyncManagerGetTickerBatchRefreshGuard(t *testing.T) {
	t.Parallel()
	spot := key.ExchangeAsset{Exchange: "Binance", Asset: asset.Spot}
	for _, tc := range []struct {
		name  string
		other key.ExchangeAsset
		same  bool
	}{
		{name: "same exchange and asset", other: spot, same: true},
		{name: "another exchange", other: key.ExchangeAsset{Exchange: "Kraken", Asset: asset.Spot}},
		{name: "another asset", other: key.ExchangeAsset{Exchange: "Binance", Asset: asset.Margin}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := &SyncManager{tickerBatchRefreshGuards: map[key.ExchangeAsset]*tickerBatchRefreshGuard{}}
			var first, second, again *tickerBatchRefreshGuard
			done := make(chan struct{})
			go func() {
				defer close(done)
				first = m.getTickerBatchRefreshGuard(spot)
				second = m.getTickerBatchRefreshGuard(tc.other)
				again = m.getTickerBatchRefreshGuard(spot)
			}()
			waitForClose(t, done, "getTickerBatchRefreshGuard must return")
			require.NotNil(t, first, "getTickerBatchRefreshGuard must return a guard when none is stored")
			require.NotNil(t, second, "getTickerBatchRefreshGuard must return a guard for every exchange and asset")
			if tc.same {
				assert.Same(t, first, second, "getTickerBatchRefreshGuard should return the stored guard")
			} else {
				assert.NotSame(t, first, second, "getTickerBatchRefreshGuard should keep each exchange and asset apart")
			}
			assert.Same(t, first, again, "getTickerBatchRefreshGuard should keep a guard once another is stored")
		})
	}

	t.Run("concurrent first callers share one guard", func(t *testing.T) {
		t.Parallel()
		for round := range 64 {
			m := &SyncManager{tickerBatchRefreshGuards: map[key.ExchangeAsset]*tickerBatchRefreshGuard{}}
			guards := make([]*tickerBatchRefreshGuard, 16)
			start := make(chan struct{})
			var wg sync.WaitGroup
			for i := range guards {
				wg.Go(func() {
					<-start
					guards[i] = m.getTickerBatchRefreshGuard(spot)
				})
			}
			close(start)
			finished := make(chan struct{})
			go func() {
				wg.Wait()
				close(finished)
			}()
			waitForClose(t, finished, "getTickerBatchRefreshGuard must return")
			require.NotNilf(t, guards[0], "round %d must return a guard", round)
			for i := range guards {
				if !assert.Samef(t, guards[0], guards[i], "round %d caller %d should share the first caller's guard", round, i) {
					return
				}
			}
		}
	})
}
