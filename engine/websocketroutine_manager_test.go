package engine

import (
	"context"
	"errors"
	"strconv"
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
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/futures"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/protocol"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
)

type tickerSyncRecorder struct {
	*SyncManager
	synced    []key.ExchangeAssetPair
	syncErrs  []error
	summaries []tickerSummary
}

type tickerSummary struct {
	price    ticker.Price
	protocol string
	err      error
}

func (r *tickerSyncRecorder) WebsocketUpdate(exchangeName string, p currency.Pair, a asset.Item, syncType syncItemType, err error) error {
	r.synced = append(r.synced, key.NewExchangeAssetPair(exchangeName, a, p))
	err = r.SyncManager.WebsocketUpdate(exchangeName, p, a, syncType, err)
	if err != nil {
		r.syncErrs = append(r.syncErrs, err)
	}
	return err
}

func (r *tickerSyncRecorder) PrintTickerSummary(p *ticker.Price, protocolName string, err error) {
	r.summaries = append(r.summaries, tickerSummary{price: *p, protocol: protocolName, err: err})
}

func TestWebsocketRoutineManagerSetup(t *testing.T) {
	_, err := setupWebsocketRoutineManager(nil, nil, nil, nil, false)
	assert.ErrorIs(t, err, errNilExchangeManager)

	_, err = setupWebsocketRoutineManager(NewExchangeManager(), (*OrderManager)(nil), nil, nil, false)
	assert.ErrorIs(t, err, errNilCurrencyPairSyncer)

	_, err = setupWebsocketRoutineManager(NewExchangeManager(), &OrderManager{}, &SyncManager{}, nil, false)
	assert.ErrorIs(t, err, errNilCurrencyConfig)

	_, err = setupWebsocketRoutineManager(NewExchangeManager(), &OrderManager{}, &SyncManager{}, &currency.Config{}, true)
	assert.ErrorIs(t, err, errNilCurrencyPairFormat)

	m, err := setupWebsocketRoutineManager(NewExchangeManager(), &OrderManager{}, &SyncManager{}, &currency.Config{CurrencyPairFormat: &currency.PairFormat{}}, false)
	assert.NoError(t, err)

	if m == nil {
		t.Error("expecting manager")
	}
}

func TestWebsocketRoutineManagerStart(t *testing.T) {
	var m *WebsocketRoutineManager
	err := m.Start(t.Context())
	assert.ErrorIs(t, err, ErrNilSubsystem)

	cfg := &currency.Config{CurrencyPairFormat: &currency.PairFormat{
		Uppercase: false,
		Delimiter: "-",
	}}
	m, err = setupWebsocketRoutineManager(NewExchangeManager(), &OrderManager{}, &SyncManager{}, cfg, true)
	assert.NoError(t, err)

	err = m.Start(t.Context())
	assert.NoError(t, err)

	err = m.Start(t.Context())
	assert.ErrorIs(t, err, ErrSubSystemAlreadyStarted)

	err = m.Stop()
	assert.NoError(t, err)
}

func TestWebsocketRoutineManagerIsRunning(t *testing.T) {
	var m *WebsocketRoutineManager
	if m.IsRunning() {
		t.Error("expected false")
	}

	m, err := setupWebsocketRoutineManager(NewExchangeManager(), &OrderManager{}, &SyncManager{}, &currency.Config{CurrencyPairFormat: &currency.PairFormat{}}, false)
	assert.NoError(t, err)

	if m.IsRunning() {
		t.Error("expected false")
	}

	err = m.Start(t.Context())
	assert.NoError(t, err)

	for m.state.Load() == startingState {
		<-time.After(time.Second / 100)
	}
	if !m.IsRunning() {
		t.Error("expected true")
	}
}

func TestWebsocketRoutineManagerStop(t *testing.T) {
	var m *WebsocketRoutineManager
	err := m.Stop()
	assert.ErrorIs(t, err, ErrNilSubsystem)

	m, err = setupWebsocketRoutineManager(NewExchangeManager(), &OrderManager{}, &SyncManager{}, &currency.Config{CurrencyPairFormat: &currency.PairFormat{}}, false)
	assert.NoError(t, err)

	err = m.Stop()
	assert.ErrorIs(t, err, ErrSubSystemNotStarted)

	err = m.Start(t.Context())
	assert.NoError(t, err)

	err = m.Stop()
	assert.NoError(t, err)

	t.Run("delivers the updates queued in each receiver's relay", func(t *testing.T) {
		manager, err := setupWebsocketRoutineManager(NewExchangeManager(), &OrderManager{}, &SyncManager{}, &currency.Config{CurrencyPairFormat: &currency.PairFormat{}}, false)
		require.NoError(t, err)
		require.NoError(t, manager.Start(t.Context()))
		t.Cleanup(func() {
			if manager.state.Load() != stoppedState {
				stopWebsocketRoutineManager(t, manager)
			}
		})
		var delivered atomic.Int32
		started := make(chan struct{})
		require.NoError(t, manager.setWebsocketDataHandler(func(string, any) error {
			if delivered.Add(1) == 1 {
				close(started)
			}
			return nil
		}))
		var connects atomic.Int32
		ws, err := testWebsocketManager(&connects)
		require.NoError(t, err)
		exch := &websocketTestExchange{name: websocketTestExchangeName, ws: ws, supportsWebsocket: true}
		t.Cleanup(func() { assert.NoError(t, exch.Shutdown(), "Shutdown should not error") })
		const queued = 2000
		for i := range queued {
			require.NoError(t, ws.DataHandler.Send(t.Context(), i), "Send must not error")
		}
		require.NoError(t, manager.registerExchange(t.Context(), exch), "registerExchange must attach the exchange")
		select {
		case <-started:
		case <-time.After(time.Second):
			require.FailNow(t, "receiver must start delivering the backlog")
		}
		stopWebsocketRoutineManager(t, manager)
		require.EqualValues(t, queued, delivered.Load(), "Stop must deliver the updates queued when it stopped the receiver")
	})

	for _, tc := range []struct {
		name    string
		startup bool
	}{
		{name: "start-up receiver runs until Stop once the runtime context ends", startup: true},
		{name: "runtime-loaded receiver runs until Stop once the runtime context ends"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var connects atomic.Int32
			ws, err := testWebsocketManager(&connects)
			require.NoError(t, err)
			exch := &websocketTestExchange{name: websocketTestExchangeName, ws: ws, supportsWebsocket: true}
			t.Cleanup(func() { assert.NoError(t, exch.Shutdown(), "Shutdown should not error") })
			exchangeManager := NewExchangeManager()
			if tc.startup {
				require.NoError(t, exchangeManager.Add(exch), "Add must not error")
			}
			manager, err := setupWebsocketRoutineManager(exchangeManager, &OrderManager{}, &SyncManager{}, &currency.Config{CurrencyPairFormat: &currency.PairFormat{}}, false)
			require.NoError(t, err)
			received := make(chan any, 1)
			require.NoError(t, manager.registerWebsocketDataHandler(func(_ string, data any) error {
				received <- data
				return nil
			}, false))
			runtimeCtx, requestShutdown := context.WithCancel(t.Context())
			require.NoError(t, manager.Start(runtimeCtx))
			t.Cleanup(func() { stopWebsocketRoutineManager(t, manager) })
			require.Eventually(t, manager.IsRunning, time.Second, 10*time.Millisecond, "routine manager must reach the ready state")
			if !tc.startup {
				require.NoError(t, manager.registerExchange(runtimeCtx, exch), "registerExchange must attach the exchange")
			}

			requestShutdown()
			for i := range 5 {
				require.NoError(t, ws.DataHandler.Send(t.Context(), i), "Send must not error")
				select {
				case data := <-received:
					assert.Equal(t, i, data, "receiver should deliver until Stop")
				case <-time.After(time.Second):
					require.FailNowf(t, "receiver stopped early", "update %d must be delivered after the runtime context is cancelled", i)
				}
				// Gives anything reacting to the cancellation asynchronously time to act before the next update.
				time.Sleep(20 * time.Millisecond)
			}
		})
	}

	t.Run("restarted manager delivers the updates of an exchange it starts with", func(t *testing.T) {
		var connects atomic.Int32
		ws, err := testWebsocketManager(&connects)
		require.NoError(t, err)
		exch := &websocketTestExchange{name: websocketTestExchangeName, ws: ws, supportsWebsocket: true}
		t.Cleanup(func() { assert.NoError(t, exch.Shutdown(), "Shutdown should not error") })
		exchangeManager := NewExchangeManager()
		require.NoError(t, exchangeManager.Add(exch), "Add must not error")
		manager, err := setupWebsocketRoutineManager(exchangeManager, &OrderManager{}, &SyncManager{}, &currency.Config{CurrencyPairFormat: &currency.PairFormat{}}, false)
		require.NoError(t, err)
		received := make(chan any, 1)
		require.NoError(t, manager.registerWebsocketDataHandler(func(_ string, data any) error {
			received <- data
			return nil
		}, false))
		require.NoError(t, manager.Start(t.Context()))
		t.Cleanup(func() {
			if manager.state.Load() != stoppedState {
				stopWebsocketRoutineManager(t, manager)
			}
		})
		require.Eventually(t, manager.IsRunning, time.Second, 10*time.Millisecond, "routine manager must reach the ready state")
		stopWebsocketRoutineManager(t, manager)

		require.NoError(t, manager.Start(t.Context()), "Start must restart a stopped routine manager")
		require.Eventually(t, manager.IsRunning, time.Second, 10*time.Millisecond, "restarted routine manager must reach the ready state")
		require.NoError(t, ws.DataHandler.Send(t.Context(), "after restart"), "Send must not error")
		select {
		case data := <-received:
			assert.Equal(t, "after restart", data, "restarted receiver should deliver the update")
		case <-time.After(time.Second):
			require.FailNow(t, "restarted routine manager must deliver the exchange's updates")
		}
	})
}

func TestWebsocketRoutineManagerConcurrentStartStop(t *testing.T) {
	cfg := &currency.Config{CurrencyPairFormat: &currency.PairFormat{}}
	for range 128 {
		m, err := setupWebsocketRoutineManager(NewExchangeManager(), &OrderManager{}, &SyncManager{}, cfg, false)
		require.NoError(t, err)

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = m.Start(t.Context())
		}()
		go func() {
			defer wg.Done()
			_ = m.Stop()
		}()
		wg.Wait()

		if m.state.Load() != stoppedState {
			require.NoError(t, m.Stop())
		}
		assert.Nil(t, m.connectionCancel)
	}
}

func TestWebsocketDataHandler(t *testing.T) {
	exchName := "Bitstamp"
	var wg sync.WaitGroup
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName(exchName)
	require.NoError(t, err)

	exch.SetDefaults()
	err = em.Add(exch)
	require.NoError(t, err)

	om, err := SetupOrderManager(em, &CommunicationManager{}, &wg, &config.OrderManager{})
	assert.NoError(t, err)

	err = om.Start(t.Context())
	assert.NoError(t, err)

	cfg := &currency.Config{CurrencyPairFormat: &currency.PairFormat{
		Uppercase: false,
		Delimiter: "-",
	}}
	m, err := setupWebsocketRoutineManager(em, om, &SyncManager{}, cfg, true)
	assert.NoError(t, err)

	err = m.Start(t.Context())
	assert.NoError(t, err)

	orderID := "1337"
	err = m.websocketDataHandler(exchName, errors.New("error"))
	if err == nil {
		t.Error("Error not handled correctly")
	}
	// Serial like the rest of this test, which shares one routine manager across its calls
	t.Run("connection lost is returned as an error", func(t *testing.T) {
		err := m.websocketDataHandler(exchName, websocket.ConnectionLost{URL: "wss://ws.bitstamp.net", Err: errExpectedTestError})
		assert.ErrorIs(t, err, errExpectedTestError, "a lost connection should be returned as an error")
	})
	t.Run("connection restored is not an error", func(t *testing.T) {
		err := m.websocketDataHandler(exchName, websocket.ConnectionRestored{URL: "wss://ws.bitstamp.net", Downtime: time.Second})
		assert.NoError(t, err, "a restored connection should not be returned as an error")
	})
	err = m.websocketDataHandler(exchName, websocket.FundingData{})
	if err != nil {
		t.Error(err)
	}
	err = m.websocketDataHandler(exchName, &ticker.Price{
		ExchangeName: exchName,
		Pair:         currency.NewPair(currency.BTC, currency.USDC),
		AssetType:    asset.Spot,
	})
	assert.NoError(t, err)
	testPair := currency.NewPair(currency.NewCode("AAA"), currency.NewCode("BBB"))
	err = m.websocketDataHandler(exchName, &ticker.Price{
		ExchangeName: exchName,
		Pair:         testPair,
		AssetType:    asset.Spot,
	})
	assert.NoError(t, err)
	_, err = ticker.GetTicker(exchName, testPair, asset.Spot)
	assert.ErrorIs(t, err, ticker.ErrTickerNotFound)
	err = m.websocketDataHandler(exchName, []ticker.Price{{
		ExchangeName: exchName,
		Pair:         testPair,
		AssetType:    asset.Spot,
	}})
	assert.NoError(t, err, "websocketDataHandler should accept a ticker batch")
	_, err = ticker.GetTicker(exchName, testPair, asset.Spot)
	assert.ErrorIs(t, err, ticker.ErrTickerNotFound, "websocketDataHandler should not store a ticker batch")

	err = m.websocketDataHandler(exchName, kline.Item{})
	require.NoError(t, err)
	err = m.websocketDataHandler(exchName, []futures.Position{{
		Exchange: exchName,
		Asset:    asset.USDTMarginedFutures,
		Pair:     currency.NewBTCUSDT(),
	}})
	require.NoError(t, err)
	err = m.websocketDataHandler(exchName, accounts.SubAccounts{{
		AssetType: asset.USDTMarginedFutures,
		Balances: accounts.CurrencyBalances{
			currency.USDT: {Total: 42},
		},
	}})
	require.NoError(t, err)
	origOrder := &order.Detail{
		Exchange: exchName,
		OrderID:  orderID,
		Amount:   1337,
		Price:    1337,
	}
	err = m.websocketDataHandler(exchName, origOrder)
	if err != nil {
		t.Error(err)
	}
	// Send it again since it exists now
	err = m.websocketDataHandler(exchName, &order.Detail{
		Exchange: exchName,
		OrderID:  orderID,
		Amount:   1338,
	})
	if err != nil {
		t.Error(err)
	}
	updated, err := m.orderManager.GetByExchangeAndID(origOrder.Exchange, origOrder.OrderID)
	if err != nil {
		t.Error(err)
	}
	if updated.Amount != 1338 {
		t.Error("Bad pipeline")
	}

	err = m.websocketDataHandler(exchName, &order.Detail{
		Exchange: "Bitstamp",
		OrderID:  orderID,
		Status:   order.Active,
	})
	if err != nil {
		t.Error(err)
	}
	updated, err = m.orderManager.GetByExchangeAndID(origOrder.Exchange, origOrder.OrderID)
	if err != nil {
		t.Error(err)
	}
	if updated.Status != order.Active {
		t.Error("Expected order to be modified to Active")
	}

	// Send some gibberish
	err = m.websocketDataHandler(exchName, order.Stop)
	if err != nil {
		t.Error(err)
	}

	err = m.websocketDataHandler(exchName, websocket.UnhandledMessageWarning{
		Message: "there's an issue here's a tissue",
	})
	if err != nil {
		t.Error(err)
	}

	classificationError := order.ClassificationError{
		Exchange: "test",
		OrderID:  "one",
		Err:      errors.New("lol"),
	}
	err = m.websocketDataHandler(exchName, classificationError)
	if err == nil {
		t.Error("Expected error")
	}
	assert.ErrorIs(t, err, classificationError.Err)

	err = m.websocketDataHandler(exchName, &orderbook.Book{
		Exchange: "Bitstamp",
		Pair:     currency.NewBTCUSD(),
	})
	if err != nil {
		t.Error(err)
	}
	err = m.websocketDataHandler(exchName, "this is a test string")
	if err != nil {
		t.Error(err)
	}

	t.Run("orderbook depth", func(t *testing.T) {
		syncer, err := SetupSyncManager(&config.SyncManagerConfig{
			SynchronizeOrderbook: true,
			FiatDisplayCurrency:  currency.USD,
			PairFormatDisplay:    &currency.EMPTYFORMAT,
		}, em, &config.RemoteControlConfig{}, false)
		require.NoError(t, err, "SetupSyncManager must not error")
		syncer.started.Store(true)
		syncer.initSyncStarted.Store(true)
		tracked, untracked := currency.NewBTCUSD(), currency.NewBTCUSDT()
		agent := &currencyPairSyncAgent{
			Pair:     tracked,
			trackers: make([]*syncBase, SyncItemTrade+1),
			locks:    make([]sync.Mutex, SyncItemTrade+1),
		}
		// The tracker already holds data, so this update does not count towards the initial sync this test never started
		agent.trackers[SyncItemOrderbook] = &syncBase{HaveData: true}
		syncer.currencyPairs[key.NewExchangeAssetPair(t.Name(), asset.Spot, tracked)] = agent
		dm := &WebsocketRoutineManager{syncer: syncer}

		deploy := func(p currency.Pair) *orderbook.Depth {
			d, err := orderbook.DeployDepth(t.Name(), p, asset.Spot)
			require.NoError(t, err, "DeployDepth must not error")
			book := &orderbook.Book{
				Exchange:    t.Name(),
				Pair:        p,
				Asset:       asset.Spot,
				LastUpdated: time.Now(),
				Bids:        orderbook.Levels{{Price: 100, Amount: 1}},
				Asks:        orderbook.Levels{{Price: 101, Amount: 1}},
			}
			d.AssignOptions(book)
			require.NoError(t, d.LoadSnapshot(book), "LoadSnapshot must not error")
			return d
		}

		trackedDepth := deploy(tracked)
		require.NoError(t, dm.websocketDataHandler(t.Name(), trackedDepth), "websocketDataHandler must handle a valid depth")
		assert.True(t, agent.trackers[SyncItemOrderbook].IsUsingWebsocket, "websocketDataHandler should record a websocket orderbook update")
		assert.False(t, agent.trackers[SyncItemOrderbook].LastUpdated.IsZero(), "websocketDataHandler should record when the orderbook updated")

		err = dm.websocketDataHandler(t.Name(), deploy(untracked))
		assert.ErrorIs(t, err, errCouldNotSyncNewData, "websocketDataHandler should sync the depth's own pair")

		require.ErrorIs(t, trackedDepth.Invalidate(nil), orderbook.ErrOrderbookInvalid, "Invalidate must invalidate the depth")
		err = dm.websocketDataHandler(t.Name(), trackedDepth)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "websocketDataHandler should return an invalid depth's error")
	})
}

func TestWebsocketDataHandlerTickerBatchSyncsPastUntrackedEntries(t *testing.T) {
	t.Parallel()
	sm := &SyncManager{
		currencyPairs: make(map[key.ExchangeAssetPair]*currencyPairSyncAgent),
		config:        config.SyncManagerConfig{SynchronizeTicker: true},
	}
	sm.started.Store(true)
	sm.initSyncStarted.Store(true)
	sm.initSyncCompleted.Store(true)
	btc, eth := currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)
	tracked := make([]*currencyPairSyncAgent, 0, 2)
	for _, p := range []currency.Pair{btc, eth} {
		c := newCurrencyPairSyncAgent(key.NewExchangeAssetPair(t.Name(), asset.Margin, p))
		c.trackers[SyncItemTicker] = &syncBase{IsUsingREST: true}
		sm.currencyPairs[c.Key] = c
		tracked = append(tracked, c)
	}

	updated := time.UnixMilli(1790000000000)
	batch := []ticker.Price{
		{ExchangeName: t.Name(), Pair: eth, AssetType: asset.Margin},
		{ExchangeName: t.Name(), Pair: btc, AssetType: asset.Spot, Last: 1},
		{
			ExchangeName: t.Name(), Pair: btc, AssetType: asset.Margin, LastUpdated: updated,
			Last: 2, LastSize: 0.2, VolumeWeightedAveragePrice: 1.98, High: 2.2, Low: 1.8, Bid: 1.9, BidSize: 1.1, Ask: 2.1, AskSize: 1.2,
			BaseVolume: 20, QuoteVolume: 40, Open: 1.7, Open24Hour: 1.6, PercentChange24Hour: 25, Close: 1.95,
			OpenInterest: 50, OpenInterestValue: 100, MarkPrice: 2.05, IndexPrice: 2.02,
			FlashReturnRate: 0.01, BidPeriod: 4, AskPeriod: 30, FlashReturnRateAmount: 100,
		},
		{ExchangeName: t.Name(), Pair: eth, AssetType: asset.Spot, Last: 5},
		{ExchangeName: t.Name(), Pair: btc, AssetType: asset.Futures, Last: 3},
		{ExchangeName: t.Name(), Pair: eth, AssetType: asset.Margin, Bid: 3.9, Ask: 4.1, LastUpdated: updated},
		{ExchangeName: t.Name(), Pair: btc, AssetType: asset.Margin, Last: 6, Bid: 5.9, Ask: 6.1, BaseVolume: 60, LastUpdated: updated.Add(time.Second)},
		{ExchangeName: t.Name(), Pair: btc, AssetType: asset.Margin, Last: 7, Bid: 6.9, Ask: 7.1, BaseVolume: 70, LastUpdated: updated.Add(2 * time.Second)},
		{ExchangeName: t.Name(), Pair: btc, AssetType: asset.Margin, Last: 7, Bid: 6.9, Ask: 7.1, BaseVolume: 70, LastUpdated: updated.Add(2 * time.Second)},
	}
	expSynced := make([]key.ExchangeAssetPair, len(batch))
	for i := range batch {
		expSynced[i] = key.NewExchangeAssetPair(t.Name(), batch[i].AssetType, batch[i].Pair)
	}
	accepted := []int{0, 2, 5, 6, 7, 8}
	expSummaries := make([]tickerSummary, len(accepted))
	for i, x := range accepted {
		expSummaries[i] = tickerSummary{price: batch[x], protocol: "websocket"}
	}
	r := &tickerSyncRecorder{SyncManager: sm}
	m := &WebsocketRoutineManager{syncer: r}
	err := m.websocketDataHandler(t.Name(), batch)
	assert.Equal(t, expSynced, r.synced, "websocketDataHandler should sync every entry in order")
	assert.ErrorIs(t, err, errCouldNotSyncNewData, "websocketDataHandler should report the untracked entries")
	var joined interface{ Unwrap() []error }
	require.ErrorAs(t, err, &joined, "websocketDataHandler must join the sync errors")
	require.Len(t, r.syncErrs, 3, "the syncer must reject the three untracked entries")
	children := joined.Unwrap()
	require.Len(t, children, len(r.syncErrs), "websocketDataHandler must report every rejected entry")
	for i := range children {
		assert.Same(t, r.syncErrs[i], children[i], "websocketDataHandler should report each sync error as returned")
	}
	for _, c := range tracked {
		assert.True(t, c.trackers[SyncItemTicker].IsUsingWebsocket, "websocketDataHandler should sync each tracked entry")
		assert.Zero(t, c.trackers[SyncItemTicker].NumErrors, "websocketDataHandler should sync each tracked entry without an error")
	}
	assert.Equal(t, expSummaries, r.summaries, "websocketDataHandler should summarise only the synced entries, unchanged")
}

func TestRegisterWebsocketDataHandlerWithFunctionality(t *testing.T) {
	t.Parallel()
	var m *WebsocketRoutineManager
	err := m.registerWebsocketDataHandler(nil, false)
	require.ErrorIs(t, err, ErrNilSubsystem)

	m = &WebsocketRoutineManager{dataReceivers: make(map[string]context.CancelFunc)}

	err = m.registerWebsocketDataHandler(nil, false)
	require.ErrorIs(t, err, errNilWebsocketDataHandlerFunction)

	// externally defined capture device
	dataChan := make(chan any)
	fn := func(_ string, data any) error {
		switch data.(type) {
		case string:
			dataChan <- data
		default:
		}
		return nil
	}

	err = m.registerWebsocketDataHandler(fn, true)
	require.NoError(t, err)

	if len(m.dataHandlers) != 1 {
		t.Fatal("unexpected data handlers registered")
	}

	mock := websocket.NewManager()
	m.state.Store(readyState)
	err = m.websocketDataReceiver(t.Context(), mock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopWebsocketRoutineManager(t, m) })

	err = mock.DataHandler.Send(t.Context(), nil)
	require.NoError(t, err)
	err = mock.DataHandler.Send(t.Context(), 1336)
	require.NoError(t, err)
	err = mock.DataHandler.Send(t.Context(), "intercepted")
	require.NoError(t, err)

	if r := <-dataChan; r != "intercepted" {
		t.Fatal("unexpected value received")
	}
}

func TestSetWebsocketDataHandler(t *testing.T) {
	t.Parallel()
	var m *WebsocketRoutineManager
	err := m.setWebsocketDataHandler(nil)
	require.ErrorIs(t, err, ErrNilSubsystem)

	m = &WebsocketRoutineManager{dataReceivers: make(map[string]context.CancelFunc)}

	err = m.setWebsocketDataHandler(nil)
	require.ErrorIs(t, err, errNilWebsocketDataHandlerFunction)

	err = m.registerWebsocketDataHandler(m.websocketDataHandler, false)
	require.NoError(t, err)

	err = m.registerWebsocketDataHandler(m.websocketDataHandler, false)
	require.NoError(t, err)

	err = m.registerWebsocketDataHandler(m.websocketDataHandler, false)
	require.NoError(t, err)

	if len(m.dataHandlers) != 3 {
		t.Fatal("unexpected data handler count")
	}

	err = m.setWebsocketDataHandler(m.websocketDataHandler)
	require.NoError(t, err)

	if len(m.dataHandlers) != 1 {
		t.Fatal("unexpected data handler count")
	}
}

// TestWebsocketDataHandlerOrderFees streams #2456's order updates through the websocket data handler, singly and in a
// batch: a second currency replaces the stored single fee, an update without fees keeps the stored ones even when it
// carries a single fee, a fill streamed again replaces its own fees rather than adding a fill, and an empty snapshot
// clears the order's fees
func TestWebsocketDataHandlerOrderFees(t *testing.T) {
	t.Parallel()
	exchName := "Bitstamp"
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName(exchName)
	require.NoError(t, err, "NewExchangeByName must not error")
	exch.SetDefaults()
	require.NoError(t, em.Add(exch), "Add must not error")
	var wg sync.WaitGroup
	om, err := SetupOrderManager(em, &CommunicationManager{}, &wg, &config.OrderManager{})
	require.NoError(t, err, "SetupOrderManager must not error")
	om.started.Store(true)
	m, err := setupWebsocketRoutineManager(em, om, &SyncManager{}, &currency.Config{CurrencyPairFormat: &currency.PairFormat{Delimiter: "-"}}, false)
	require.NoError(t, err, "setupWebsocketRoutineManager must not error")

	btc := newTestFees(t, order.FeeAmount{Currency: currency.BTC, Amount: 0.001})
	btcUSDT := newTestFees(t, order.FeeAmount{Currency: currency.BTC, Amount: 0.001}, order.FeeAmount{Currency: currency.USDT, Amount: 0.2})
	fillFees := newTestFees(t, order.FeeAmount{Currency: currency.USDT, Amount: 0.2})
	newerFillFees := newTestFees(t, order.FeeAmount{Currency: currency.NewCode("GT"), Amount: 0.01}, order.FeeAmount{Currency: currency.USDT, Amount: 0.2})
	first := &order.Detail{Exchange: exchName, OrderID: "1", Status: order.PartiallyFilled}
	first.SetFees(btc)
	require.NoError(t, m.websocketDataHandler(exchName, first), "websocketDataHandler must not error adding the order")
	stored, err := om.GetByExchangeAndID(exchName, "1")
	require.NoError(t, err, "GetByExchangeAndID must not error")
	assert.Equal(t, btc, stored.Fees, "the order should store its fee in one currency")
	assert.Equal(t, 0.001, stored.Fee, "the order should store its single fee")

	batch := []order.Detail{{Exchange: exchName, OrderID: "1", Trades: []order.TradeHistory{{TID: "1"}}}}
	batch[0].SetFees(btcUSDT)
	batch[0].Trades[0].SetFees(fillFees)
	require.NoError(t, m.websocketDataHandler(exchName, batch), "websocketDataHandler must not error for a batch")
	stored, err = om.GetByExchangeAndID(exchName, "1")
	require.NoError(t, err, "GetByExchangeAndID must not error")
	require.Len(t, stored.Trades, 1, "the order must keep the fill")
	assert.Equal(t, fillFees, stored.Trades[0].Fees, "the fill should keep its own fees")

	fill := &order.Detail{Exchange: exchName, OrderID: "1", Fee: 0.3, FeeAsset: currency.USDT, Trades: []order.TradeHistory{{TID: "1"}}}
	fill.Trades[0].SetFees(newerFillFees)
	require.NoError(t, m.websocketDataHandler(exchName, fill), "websocketDataHandler must not error for a fill")
	stored, err = om.GetByExchangeAndID(exchName, "1")
	require.NoError(t, err, "GetByExchangeAndID must not error")
	assert.Equal(t, btcUSDT, stored.Fees, "the order should keep its fees in both currencies")
	assert.Zero(t, stored.Fee, "the order should not keep a single fee for fees in two currencies")
	assert.True(t, stored.FeeAsset.IsEmpty(), "the order should not keep a single fee asset for fees in two currencies")
	require.Len(t, stored.Trades, 1, "the order must keep the fill once")
	assert.Equal(t, newerFillFees, stored.Trades[0].Fees, "the fill should replace its fees with the newer ones")

	none := &order.Detail{Exchange: exchName, OrderID: "1"}
	none.SetFees(newTestFees(t))
	require.NoError(t, m.websocketDataHandler(exchName, none), "websocketDataHandler must not error for no fees")
	stored, err = om.GetByExchangeAndID(exchName, "1")
	require.NoError(t, err, "GetByExchangeAndID must not error")
	assert.Equal(t, newTestFees(t), stored.Fees, "an empty snapshot should clear the order's fees")
	require.Len(t, stored.Trades, 1, "the order must keep the fill")
	assert.Equal(t, newerFillFees, stored.Trades[0].Fees, "an empty snapshot should not clear the fill's fees")
}

const websocketTestExchangeName = "WebsocketTest"

// websocketTestExchange is a custom exchange with a real websocket manager
// whose connector does not dial, so runtime loading can be exercised offline.
type websocketTestExchange struct {
	sharedtestvalues.CustomEx
	name              string
	ws                *websocket.Manager
	websocketErr      error
	supportsWebsocket bool
}

// GetBase returns the exchange's embedded base
func (e *websocketTestExchange) GetBase() *exchange.Base { return &e.Base }

// GetName returns the exchange's name
func (e *websocketTestExchange) GetName() string { return e.name }

// SupportsWebsocket returns whether the exchange supports websockets
func (e *websocketTestExchange) SupportsWebsocket() bool { return e.supportsWebsocket }

// IsWebsocketEnabled returns whether the exchange's websocket is enabled
func (e *websocketTestExchange) IsWebsocketEnabled() bool {
	if e.ws == nil {
		return false
	}
	return e.ws.IsEnabled()
}

// GetWebsocket returns the exchange's websocket manager
func (e *websocketTestExchange) GetWebsocket() (*websocket.Manager, error) {
	return e.ws, e.websocketErr
}

// Shutdown disables and shuts down the exchange's websocket manager, as
// exchange.Base.Shutdown does, tolerating an already disabled or disconnected
// websocket so cleanups do not race the connection monitor
func (e *websocketTestExchange) Shutdown() error {
	err := e.ws.Disable()
	if errors.Is(err, websocket.ErrAlreadyDisabled) {
		err = nil
	}
	if err != nil {
		return err
	}
	err = e.ws.Shutdown()
	if errors.Is(err, websocket.ErrNotConnected) {
		err = nil
	}
	return err
}

func testWebsocketManager(connects *atomic.Int32) (*websocket.Manager, error) {
	ws := websocket.NewManager()
	err := ws.Setup(&websocket.ManagerSetup{
		ExchangeConfig: &config.Exchange{
			Name: websocketTestExchangeName,
			Features: &config.FeaturesConfig{
				Enabled: config.FeaturesEnabledConfig{Websocket: true},
			},
			WebsocketTrafficTimeout: time.Hour,
		},
		Features: &protocol.Features{},
		Connector: func() error {
			connects.Add(1)
			return nil
		},
		Subscriber:            func(subscription.List) error { return nil },
		GenerateSubscriptions: func(context.Context) (subscription.List, error) { return nil, nil },
		DefaultURL:            "wss://example.com",
		RunningURL:            "wss://example.com",
	})
	if err != nil {
		return nil, err
	}
	return ws, nil
}

// stopWebsocketRoutineManager stops m, failing the test rather than hanging it when a receiver is never cancelled
func stopWebsocketRoutineManager(t *testing.T, m *WebsocketRoutineManager) {
	t.Helper()
	stopped := make(chan error, 1)
	go func() { stopped <- m.Stop() }()
	select {
	case err := <-stopped:
		assert.NoError(t, err, "Stop should not error")
	case <-time.After(time.Second):
		assert.Fail(t, "Stop should cancel every receiver")
	}
}

func TestWebsocketRoutineManagerRegisterExchange(t *testing.T) {
	t.Parallel()
	m, err := setupWebsocketRoutineManager(NewExchangeManager(), &OrderManager{}, &SyncManager{}, &currency.Config{CurrencyPairFormat: &currency.PairFormat{}}, false)
	require.NoError(t, err)

	var nilManager *WebsocketRoutineManager
	require.ErrorIs(t, nilManager.registerExchange(t.Context(), nil), ErrNilSubsystem, "registerExchange must reject a nil manager")
	require.ErrorIs(t, m.registerExchange(t.Context(), nil), errExchangeIsNil, "registerExchange must reject a nil exchange")
	require.ErrorIs(t, m.registerExchange(t.Context(), (*websocketTestExchange)(nil)), errExchangeIsNil, "registerExchange must reject a typed-nil exchange")
	require.ErrorIs(t, nilManager.unregisterExchange(websocketTestExchangeName), ErrNilSubsystem, "unregisterExchange must reject a nil manager")
	require.ErrorIs(t, m.unregisterExchange(""), common.ErrExchangeNameNotSet, "unregisterExchange must reject an empty name")
	m.receiversMu.Lock()
	m.dataReceivers["missingcancel"] = nil
	m.receiversMu.Unlock()
	require.ErrorContains(t, m.unregisterExchange("missingcancel"), "no cancel function found for exchange", "unregisterExchange must reject a nil cancel entry")

	var connects atomic.Int32
	ws, err := testWebsocketManager(&connects)
	require.NoError(t, err)
	exch := &websocketTestExchange{name: websocketTestExchangeName, ws: ws, supportsWebsocket: true}
	t.Cleanup(func() { assert.NoError(t, exch.Shutdown(), "Shutdown should not error") })

	require.ErrorIs(t, m.registerExchange(t.Context(), exch), errRoutineManagerNotStarted, "registerExchange must reject a stopped routine manager")
	assert.False(t, ws.IsConnected(), "websocket should stay disconnected before the routine manager starts")

	require.NoError(t, m.Start(t.Context()))
	t.Cleanup(func() { stopWebsocketRoutineManager(t, m) })
	require.Eventually(t, m.IsRunning, time.Second, 10*time.Millisecond, "routine manager must reach the ready state")
	require.ErrorIs(t, m.registerExchange(t.Context(), &websocketTestExchange{name: websocketTestExchangeName, supportsWebsocket: true}), errNilWebsocket, "registerExchange must reject a nil websocket")
	require.ErrorIs(t, m.registerExchange(t.Context(), &websocketTestExchange{name: websocketTestExchangeName, supportsWebsocket: true, websocketErr: common.ErrFunctionNotSupported}), common.ErrFunctionNotSupported, "registerExchange must return the GetWebsocket error")
	errNoWebsocket := errors.New("no websocket manager")
	require.ErrorIs(t, m.registerExchange(t.Context(), &websocketTestExchange{name: websocketTestExchangeName, ws: ws, supportsWebsocket: true, websocketErr: errNoWebsocket}), errNoWebsocket, "registerExchange must return the GetWebsocket error beside a websocket")

	received := make(chan any, 4)
	require.NoError(t, m.registerWebsocketDataHandler(func(_ string, data any) error {
		received <- data
		return nil
	}, false))

	require.NoError(t, m.registerExchange(t.Context(), exch), "registerExchange must attach the exchange")
	assert.True(t, ws.IsConnected(), "replacement websocket should connect")
	assert.EqualValues(t, 1, connects.Load(), "connector should be called once")

	require.NoError(t, ws.DataHandler.Send(t.Context(), "runtime load"))
	select {
	case data := <-received:
		assert.Equal(t, "runtime load", data, "receiver should deliver the payload")
	case <-time.After(time.Second):
		t.Fatal("receiver did not deliver the payload")
	}

	var replacementConnects atomic.Int32
	replacement, err := testWebsocketManager(&replacementConnects)
	require.NoError(t, err)
	sendReplacement := &websocketTestExchange{name: websocketTestExchangeName, ws: replacement, supportsWebsocket: true}
	t.Cleanup(func() { assert.NoError(t, sendReplacement.Shutdown(), "Shutdown should not error") })
	require.NoError(t, m.registerExchange(t.Context(), sendReplacement), "registerExchange must replace the receiver")
	assert.True(t, replacement.IsConnected(), "replacement websocket should connect")

	require.NoError(t, replacement.DataHandler.Send(t.Context(), "replacement"))
	select {
	case data := <-received:
		assert.Equal(t, "replacement", data, "replacement receiver should deliver the payload")
	case <-time.After(time.Second):
		t.Fatal("replacement receiver did not deliver the payload")
	}

	require.NoError(t, ws.DataHandler.Send(t.Context(), "old instance"))
	select {
	case data := <-received:
		t.Fatalf("replaced receiver should not deliver %v", data)
	case <-time.After(50 * time.Millisecond):
	}

	require.NoError(t, m.unregisterExchange(websocketTestExchangeName))
	require.NoError(t, replacement.DataHandler.Send(t.Context(), "after unload"))
	select {
	case data := <-received:
		t.Fatalf("unregistered receiver should not deliver %v", data)
	case <-time.After(50 * time.Millisecond):
	}

	var disabled atomic.Int32
	disabledWS, err := testWebsocketManager(&disabled)
	require.NoError(t, err)
	require.NoError(t, disabledWS.Disable())
	require.NoError(t, m.registerExchange(t.Context(), &websocketTestExchange{name: websocketTestExchangeName, ws: disabledWS, supportsWebsocket: true}), "registerExchange must ignore a disabled websocket")
	assert.Zero(t, disabled.Load(), "connector should not be called for a disabled websocket")

	noWebsocket, err := testWebsocketManager(&disabled)
	require.NoError(t, err)
	require.NoError(t, m.registerExchange(t.Context(), &websocketTestExchange{name: websocketTestExchangeName, ws: noWebsocket}), "registerExchange must ignore an exchange without websocket support")
	assert.Zero(t, disabled.Load(), "connector should not be called without websocket support")

	errRefused := errors.New("refused")
	for _, tc := range []struct {
		name          string
		connector     func() error
		subscriber    func(subscription.List) error
		subscriptions subscription.List
		connected     bool
	}{
		{
			name:          "subscription refused while connected",
			connector:     func() error { return nil },
			subscriber:    func(subscription.List) error { return errRefused },
			subscriptions: subscription.List{{Channel: subscription.TickerChannel}},
			connected:     true,
		},
		{
			name:       "dial refused",
			connector:  func() error { return errRefused },
			subscriber: func(subscription.List) error { return nil },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rm, err := setupWebsocketRoutineManager(NewExchangeManager(), &OrderManager{}, &SyncManager{}, &currency.Config{CurrencyPairFormat: &currency.PairFormat{}}, false)
			require.NoError(t, err)
			require.NoError(t, rm.Start(t.Context()))
			t.Cleanup(func() { stopWebsocketRoutineManager(t, rm) })
			connectReceived := make(chan any, 1)
			require.NoError(t, rm.registerWebsocketDataHandler(func(_ string, data any) error {
				connectReceived <- data
				return nil
			}, false))

			connectWS := websocket.NewManager()
			require.NoError(t, connectWS.Setup(&websocket.ManagerSetup{
				ExchangeConfig: &config.Exchange{
					Name:                    websocketTestExchangeName,
					Features:                &config.FeaturesConfig{Enabled: config.FeaturesEnabledConfig{Websocket: true}},
					WebsocketTrafficTimeout: time.Hour,
				},
				Features:              &protocol.Features{},
				Connector:             tc.connector,
				Subscriber:            tc.subscriber,
				GenerateSubscriptions: func(context.Context) (subscription.List, error) { return tc.subscriptions, nil },
				DefaultURL:            "wss://example.com",
				RunningURL:            "wss://example.com",
			}))
			connectExch := &websocketTestExchange{name: websocketTestExchangeName, ws: connectWS, supportsWebsocket: true}
			t.Cleanup(func() { _ = connectExch.Shutdown() })

			require.ErrorIs(t, rm.registerExchange(t.Context(), connectExch), errRefused, "registerExchange must return the connect error")
			assert.Equal(t, tc.connected, connectWS.IsConnected(), "connection state should match the failure")
			require.NoError(t, connectWS.DataHandler.Send(t.Context(), tc.name))
			select {
			case data := <-connectReceived:
				assert.Equal(t, tc.name, data, "receiver should deliver after a connect error")
			case <-time.After(time.Second):
				require.FailNow(t, "receiver must stay registered after a connect error")
			}
		})
	}
}

func TestWebsocketRoutineManagerUnregisterExchange(t *testing.T) {
	t.Parallel()

	t.Run("updates queued behind a busy handler", func(t *testing.T) {
		t.Parallel()
		m, err := setupWebsocketRoutineManager(NewExchangeManager(), &OrderManager{}, &SyncManager{}, &currency.Config{CurrencyPairFormat: &currency.PairFormat{}}, false)
		require.NoError(t, err)
		require.NoError(t, m.Start(t.Context()))
		t.Cleanup(func() { stopWebsocketRoutineManager(t, m) })
		release := make(chan struct{})
		releaseOnce := sync.OnceFunc(func() { close(release) })
		t.Cleanup(releaseOnce)
		behind := make(chan any, 4)
		require.NoError(t, m.registerWebsocketDataHandler(func(_ string, data any) error {
			behind <- data
			return nil
		}, false))
		received := make(chan any, 4)
		require.NoError(t, m.registerWebsocketDataHandler(func(_ string, data any) error {
			if data == "busy" {
				select {
				case <-release:
				case <-time.After(5 * time.Second):
				}
			}
			received <- data
			return nil
		}, false))
		var connects atomic.Int32
		ws, err := testWebsocketManager(&connects)
		require.NoError(t, err)
		exch := &websocketTestExchange{name: websocketTestExchangeName, ws: ws, supportsWebsocket: true}
		t.Cleanup(func() { assert.NoError(t, exch.Shutdown(), "Shutdown should not error") })
		require.NoError(t, m.registerExchange(t.Context(), exch), "registerExchange must attach the exchange")

		sent := []string{"busy", "order fill", "balance update"}
		for _, data := range sent {
			require.NoError(t, ws.DataHandler.Send(t.Context(), data), "Send must not error")
		}
		require.Eventually(t, func() bool { return len(ws.DataHandler.C) == len(sent)-1 }, time.Second, time.Millisecond, "receiver must hold the first update in a handler")
		require.NoError(t, exch.Shutdown(), "Shutdown must not error")
		require.NoError(t, m.unregisterExchange(websocketTestExchangeName), "unregisterExchange must not error")
		require.NoError(t, ws.DataHandler.Send(t.Context(), "after unregistering"), "Send must not error")
		releaseOnce()
		for _, exp := range sent {
			select {
			case data := <-received:
				assert.Equal(t, exp, data, "updates queued before unregistering should be delivered in order")
			case <-time.After(time.Second):
				require.FailNowf(t, "queued update dropped", "%s must be delivered after unregistering", exp)
			}
		}
		for _, exp := range sent {
			select {
			case data := <-behind:
				assert.Equal(t, exp, data, "every handler should get the queued updates in order")
			case <-time.After(time.Second):
				require.FailNowf(t, "queued update missed a handler", "%s must reach every registered handler", exp)
			}
		}
		select {
		case data := <-received:
			assert.Failf(t, "unregistered receiver delivered", "%v should not be delivered after unregistering", data)
		case <-time.After(50 * time.Millisecond):
		}
	})

	t.Run("backlog the receiver is working through", func(t *testing.T) {
		t.Parallel()
		const queued = 2000
		for range 20 {
			m, err := setupWebsocketRoutineManager(NewExchangeManager(), &OrderManager{}, &SyncManager{}, &currency.Config{CurrencyPairFormat: &currency.PairFormat{}}, false)
			require.NoError(t, err)
			require.NoError(t, m.Start(t.Context()))
			t.Cleanup(func() {
				if m.state.Load() != stoppedState {
					stopWebsocketRoutineManager(t, m)
				}
			})
			var delivered atomic.Int32
			started := make(chan struct{})
			require.NoError(t, m.setWebsocketDataHandler(func(string, any) error {
				if delivered.Add(1) == 1 {
					close(started)
				}
				return nil
			}))
			var connects atomic.Int32
			ws, err := testWebsocketManager(&connects)
			require.NoError(t, err)
			exch := &websocketTestExchange{name: websocketTestExchangeName, ws: ws, supportsWebsocket: true}
			t.Cleanup(func() { assert.NoError(t, exch.Shutdown(), "Shutdown should not error") })
			for i := range queued {
				require.NoError(t, ws.DataHandler.Send(t.Context(), i), "Send must not error")
			}
			require.NoError(t, m.registerExchange(t.Context(), exch), "registerExchange must attach the exchange")
			select {
			case <-started:
			case <-time.After(time.Second):
				require.FailNow(t, "receiver must start delivering the backlog")
			}
			require.NoError(t, exch.Shutdown(), "Shutdown must not error")
			require.NoError(t, m.unregisterExchange(websocketTestExchangeName), "unregisterExchange must not error")
			stopWebsocketRoutineManager(t, m)
			require.EqualValues(t, queued, delivered.Load(), "every update queued before unregistering must be delivered")
		}
	})

	t.Run("reload from a handler", func(t *testing.T) {
		t.Parallel()
		m, err := setupWebsocketRoutineManager(NewExchangeManager(), &OrderManager{}, &SyncManager{}, &currency.Config{CurrencyPairFormat: &currency.PairFormat{}}, false)
		require.NoError(t, err)
		require.NoError(t, m.Start(t.Context()))
		t.Cleanup(func() { stopWebsocketRoutineManager(t, m) })
		var connects atomic.Int32
		ws, err := testWebsocketManager(&connects)
		require.NoError(t, err)
		exch := &websocketTestExchange{name: websocketTestExchangeName, ws: ws, supportsWebsocket: true}
		t.Cleanup(func() { assert.NoError(t, exch.Shutdown(), "Shutdown should not error") })
		replacementWS, err := testWebsocketManager(&connects)
		require.NoError(t, err)
		replacement := &websocketTestExchange{name: websocketTestExchangeName, ws: replacementWS, supportsWebsocket: true}
		t.Cleanup(func() { assert.NoError(t, replacement.Shutdown(), "Shutdown should not error") })
		returned := make(chan error, 1)
		require.NoError(t, m.registerWebsocketDataHandler(func(_ string, data any) error {
			if data == "reload from a handler" {
				reloadErr := m.unregisterExchange(websocketTestExchangeName)
				if reloadErr == nil {
					reloadErr = m.registerExchange(t.Context(), replacement)
				}
				returned <- reloadErr
			}
			return nil
		}, false))
		require.NoError(t, m.registerExchange(t.Context(), exch))
		require.NoError(t, ws.DataHandler.Send(t.Context(), "reload from a handler"))
		select {
		case err := <-returned:
			require.NoError(t, err, "registerExchange must not error from a data handler")
		case <-time.After(time.Second):
			require.FailNow(t, "reloading an exchange from a data handler must not wait on the handler lock")
		}
	})
}

// BenchmarkWebsocketDataHandler handles a 1000 level websocket orderbook with and without sync update events logged;
// the process logger stays disabled, so the logged case prepares each summary line without writing it
func BenchmarkWebsocketDataHandler(b *testing.B) {
	b.Run("orderbook", func(b *testing.B) {
		pair := currency.NewBTCUSDT()
		bids := make(orderbook.Levels, 1000)
		asks := make(orderbook.Levels, 1000)
		for i := range 1000 {
			bids[i] = orderbook.Level{Price: 50000 - float64(i), Amount: 1}
			asks[i] = orderbook.Level{Price: 50001 + float64(i), Amount: 1}
		}
		snapshot := &orderbook.Book{Exchange: "Binance", Pair: pair, Asset: asset.Spot, LastUpdated: time.Unix(1, 0), Bids: bids, Asks: asks}
		d := orderbook.NewDepth(uuid.NewV4())
		d.AssignOptions(snapshot)
		require.NoError(b, d.LoadSnapshot(snapshot), "LoadSnapshot must not error")

		for _, logged := range []bool{false, true} {
			b.Run("LogSyncUpdateEvents="+strconv.FormatBool(logged), func(b *testing.B) {
				syncer, err := SetupSyncManager(&config.SyncManagerConfig{
					SynchronizeOrderbook: true,
					LogSyncUpdateEvents:  logged,
					FiatDisplayCurrency:  currency.USD,
					PairFormatDisplay:    &currency.EMPTYFORMAT,
				}, NewExchangeManager(), &config.RemoteControlConfig{}, false)
				require.NoError(b, err, "SetupSyncManager must not error")
				syncer.started.Store(true)
				syncer.initSyncStarted.Store(true)
				agent := &currencyPairSyncAgent{trackers: make([]*syncBase, SyncItemTrade+1), locks: make([]sync.Mutex, SyncItemTrade+1)}
				agent.trackers[SyncItemOrderbook] = &syncBase{HaveData: true, IsUsingWebsocket: true}
				syncer.currencyPairs[key.NewExchangeAssetPair("Binance", asset.Spot, pair)] = agent
				m := &WebsocketRoutineManager{syncer: syncer}
				b.ReportAllocs()
				for b.Loop() {
					if err := m.websocketDataHandler("Binance", d); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	})
}
