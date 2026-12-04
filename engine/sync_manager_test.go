package engine

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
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

func TestSyncManagerSyncTickerUsesRuntimeContextCancellation(t *testing.T) {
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

	pair := currency.NewBTCUSD()
	agent := &currencyPairSyncAgent{
		Key:      key.NewExchangeAssetPair(wrapped.GetName(), asset.Spot, pair),
		Pair:     pair,
		Created:  time.Now().Add(-time.Minute),
		trackers: make([]*syncBase, 3),
		locks:    make([]sync.Mutex, 3),
	}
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

func TestPrintOrderbookSummary(t *testing.T) {
	t.Parallel()
	var m *SyncManager
	m.PrintOrderbookSummary(nil, "REST", nil)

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
	m.PrintOrderbookSummary(&orderbook.Book{
		Pair: currency.NewPair(currency.AUD, currency.USD),
	}, "REST", nil)

	m.fiatDisplayCurrency = currency.USD
	m.PrintOrderbookSummary(&orderbook.Book{
		Pair: currency.NewPair(currency.AUD, currency.USD),
	}, "REST", nil)

	m.fiatDisplayCurrency = currency.JPY
	m.PrintOrderbookSummary(&orderbook.Book{
		Pair: currency.NewPair(currency.AUD, currency.USD),
	}, "REST", nil)

	m.PrintOrderbookSummary(&orderbook.Book{
		Pair: currency.NewPair(currency.AUD, currency.USD),
	}, "REST", common.ErrNotYetImplemented)

	m.PrintOrderbookSummary(&orderbook.Book{
		Pair: currency.NewPair(currency.AUD, currency.USD),
	}, "REST", errors.New("test"))

	m.PrintOrderbookSummary(nil, "REST", errors.New("test"))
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

type contentionMutex struct {
	sync.Mutex
	contended chan struct{}
	once      sync.Once
}

func (m *contentionMutex) Lock() {
	if m.Mutex.TryLock() {
		return
	}
	m.once.Do(func() { close(m.contended) })
	m.Mutex.Lock()
}

func TestSyncManagerSyncTicker(t *testing.T) {
	t.Parallel()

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

	t.Run("batch request does not block another exchange's lookup", func(t *testing.T) {
		t.Parallel()
		m := newManager(t, time.Millisecond)
		batching := newBatching(exch)
		pair := currency.NewBTCUSDT()
		done := syncTicker(t, m, newAgent(batching.GetName(), asset.Spot, pair), batching)
		waitForClose(t, batching.started, "batch request must start")

		looked := make(chan struct{})
		go func() {
			m.get(key.NewExchangeAssetPair("Kraken", asset.Spot, pair))
			close(looked)
		}()
		select {
		case <-looked:
		case <-time.After(5 * time.Second):
			t.Error("another exchange's sync lookup should not wait for this exchange's batch request")
		}
		close(batching.release)
		waitForClose(t, looked, "lookup must finish once the batch request returns")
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
		lock := &contentionMutex{contended: make(chan struct{})}
		m.getTickerBatchRefreshGuard(key.ExchangeAsset{Exchange: exch.GetName(), Asset: asset.Spot}).mux = lock
		first := syncTicker(t, m, newAgent(exch.GetName(), asset.Spot, currency.NewBTCUSDT()), batching)
		waitForClose(t, batching.started, "batch request must start")
		second := syncTicker(t, m, newAgent(exch.GetName(), asset.Spot, currency.NewPair(currency.ETH, currency.USDT)), batching)
		waitForClose(t, lock.contended, "second worker must encounter the held batch lock")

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

	t.Run("a websocket update waiting on the pair leaves the batch path free", func(t *testing.T) {
		t.Parallel()
		m := newManager(t, time.Minute)
		m.initSyncStarted.Store(true)
		pair := currency.NewBTCUSDT()
		agent := m.add(key.NewExchangeAssetPair(exch.GetName(), asset.Spot, pair), syncBase{IsUsingREST: true})
		entered, gate := make(chan struct{}), make(chan struct{})
		var opened sync.Once
		openGate := func() { opened.Do(func() { close(gate) }) }
		t.Cleanup(openGate)
		gated := &batchTickerFuncExchange{IBotExchange: exch, entered: entered, gate: gate, updateTickers: func(context.Context) error { return nil }}
		done := syncTicker(t, m, agent, gated)
		waitForClose(t, entered, "syncTicker must reach the batch path holding the pair's lock")
		updated := make(chan error, 1)
		go func() {
			updated <- m.WebsocketUpdate(exch.GetName(), pair, asset.Spot, SyncItemTicker, nil)
		}()
		// Gives the update time to reach the pair's lock before the worker moves on to the batch refresh guard.
		time.Sleep(20 * time.Millisecond)
		openGate()
		waitForClose(t, done, "syncTicker must return while a websocket update waits on its pair")
		select {
		case err := <-updated:
			assert.NoError(t, err, "WebsocketUpdate should not error for a registered pair")
		case <-time.After(5 * time.Second):
			require.FailNow(t, "WebsocketUpdate must return once the worker releases the pair")
		}
	})
}

type batchTickerFuncExchange struct {
	exchange.IBotExchange
	updateTickers func(context.Context) error
	cacheErr      error
	entered, gate chan struct{}
	enter         sync.Once
}

func (b *batchTickerFuncExchange) SupportsRESTTickerBatchUpdates() bool {
	if b.gate != nil {
		b.enter.Do(func() { close(b.entered) })
		<-b.gate
	}
	return true
}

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
			m := &SyncManager{}
			var first, second, again *tickerBatchRefreshGuard
			done := make(chan struct{})
			go func() {
				defer close(done)
				first = m.getTickerBatchRefreshGuard(spot)
				second = m.getTickerBatchRefreshGuard(tc.other)
				again = m.getTickerBatchRefreshGuard(spot)
			}()
			waitForClose(t, done, "getTickerBatchRefreshGuard must return")
			require.NotNil(t, first, "getTickerBatchRefreshGuard must return a guard for a manager without one")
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
			m := &SyncManager{}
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
