package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"
	"uuid"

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
	"github.com/thrasher-corp/gocryptotrader/log"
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

// TestPrintOrderbookSummary is not parallel, as it captures the process-wide logger
func TestPrintOrderbookSummary(t *testing.T) {
	logged := captureSyncLogs(t)
	var m *SyncManager
	m.PrintOrderbookSummary(nil, "REST", nil)
	m = &SyncManager{config: config.SyncManagerConfig{SynchronizeOrderbook: true}}
	m.PrintOrderbookSummary(&orderbook.Book{}, "REST", nil)
	m.started.Store(true)
	m.config.SynchronizeOrderbook = false
	m.PrintOrderbookSummary(&orderbook.Book{}, "REST", errors.New("test"))
	m.config.SynchronizeOrderbook = true
	m.PrintOrderbookSummary(&orderbook.Book{}, "REST", nil)
	require.Empty(t, logged(), "PrintOrderbookSummary must not log unless it is started, synchronising orderbooks and logging sync update events or errors")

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
		exp    logLine
	}{
		{name: "error without a result", err: errors.New("test"), exp: logLine{"[ERROR]", "ORDERBOOK", "Failed to get REST orderbook. Error: test"}},
		{name: "not yet implemented", result: result, err: common.ErrNotYetImplemented, exp: logLine{"[WARN]", "ORDERBOOK", "Failed to get REST orderbook for Bitstamp BTCUSD spot. Error: " + common.ErrNotYetImplemented.Error()}},
		{name: "error with a result", result: result, err: errors.New("test"), exp: logLine{"[ERROR]", "ORDERBOOK", "Failed to get REST orderbook for Bitstamp BTCUSD spot. Error: test"}},
		{name: "summary", result: result, exp: logLine{"[INFO]", "SYNC", "Bitstamp REST btcusd SPOT ORDERBOOK: Bids len: 2 Amount: 1.500000 BTC. Total value: 149.5 Asks len: 1 Amount: 2.000000 BTC. Total value: 202"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m.config.LogSyncUpdateEvents = true
			before := len(logged())
			m.PrintOrderbookSummary(tc.result, "REST", tc.err)
			lines := logged()
			require.Len(t, lines, before+1, "PrintOrderbookSummary must log one line")
			assert.Equal(t, tc.exp, lines[before], "PrintOrderbookSummary should log the expected line")
		})
	}
}

// logLine is a line captured from the process-wide logger
type logLine struct {
	header, subLogger, message string
}

// captureSyncLogs sends the process-wide logger's lines to the returned function until the test ends, when logging
// is disabled again, as other tests in the package expect
func captureSyncLogs(t *testing.T) func() []logLine {
	t.Helper()
	var mu sync.Mutex
	var logged []logLine
	require.NoError(t, log.SetGlobalLogConfig(log.GenDefaultSettings()), "SetGlobalLogConfig must not error")
	require.NoError(t, log.SetupGlobalLogger(t.Name(), false), "SetupGlobalLogger must not error")
	log.SetCustomLogHook(func(header, subLogger string, a ...any) bool {
		mu.Lock()
		logged = append(logged, logLine{header, subLogger, fmt.Sprint(a...)})
		mu.Unlock()
		return true
	})
	t.Cleanup(func() {
		log.SetCustomLogHook(nil)
		assert.NoError(t, log.SetGlobalLogConfig(&log.Config{}), "SetGlobalLogConfig should not error")
	})
	return func() []logLine {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(logged)
	}
}

// TestHandleWebsocketDepth is not parallel, as it captures the process-wide logger
func TestHandleWebsocketDepth(t *testing.T) {
	logged := captureSyncLogs(t)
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
		var m *SyncManager
		assert.NoError(t, m.handleWebsocketDepth("Bitstamp", deploy(t, currency.NewBTCUSDT())), "handleWebsocketDepth should accept a depth without a sync manager")
		assert.NoError(t, new(SyncManager).handleWebsocketDepth("Bitstamp", deploy(t, currency.NewBTCUSDT())), "handleWebsocketDepth should accept a depth while stopped")
		assert.Empty(t, logged(), "handleWebsocketDepth should not log while not running")
	})

	t.Run("records the update", func(t *testing.T) {
		m, tracker := newSyncer(false)
		require.NoError(t, m.handleWebsocketDepth("Bitstamp", deploy(t, currency.NewBTCUSDT())), "handleWebsocketDepth must not error")
		assert.True(t, tracker.IsUsingWebsocket, "handleWebsocketDepth should record a websocket orderbook update")
		assert.False(t, tracker.LastUpdated.IsZero(), "handleWebsocketDepth should record when the orderbook updated")
		assert.Empty(t, logged(), "handleWebsocketDepth should not log unless sync update events are logged")
	})

	t.Run("logs the summary", func(t *testing.T) {
		m, _ := newSyncer(true)
		require.NoError(t, m.handleWebsocketDepth("Bitstamp", deploy(t, currency.NewBTCUSDT())), "handleWebsocketDepth must not error")
		exp := logLine{"[INFO]", "SYNC", "Bitstamp websocket btcusdt SPOT ORDERBOOK: Bids len: 2 Amount: 1.500000 BTC. Total value: 149.5 Asks len: 1 Amount: 2.000000 BTC. Total value: 202"}
		assert.Equal(t, []logLine{exp}, logged(), "handleWebsocketDepth should log the depth's summary with its totals")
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
	logged := captureSyncLogs(t)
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
			assert.Equal(t, logLine{"[INFO]", "SYNC", tc.exp}, lines[before], "logOrderbookSummary should log the summary")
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
}
