package engine

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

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

type syncOrderbookExchange struct {
	websocketTestExchange
	restReads []key.ExchangeAssetPair
}

func (e *syncOrderbookExchange) SupportsREST() bool { return true }

func (e *syncOrderbookExchange) UpdateOrderbook(_ context.Context, p currency.Pair, a asset.Item) (*orderbook.Book, error) {
	e.restReads = append(e.restReads, key.NewExchangeAssetPair(e.name, a, p))
	return &orderbook.Book{Pair: p, Asset: a}, nil
}

func TestSyncOrderbook(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                             string
		refuseDepth, dropDepth, wantREST bool
	}{
		{name: "quiet subscribed book"},
		{name: "depth dial refused with account connected", refuseDepth: true, wantREST: true},
		{name: "depth socket lost with account connected", dropDepth: true, wantREST: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ws := websocket.NewManager()
			ex := &syncOrderbookExchange{name: "DepthTest", ws: ws, supportsWebsocket: true}
			cfg := &config.Exchange{Name: ex.name, WebsocketTrafficTimeout: time.Minute, ConnectionMonitorDelay: time.Second, Features: &config.FeaturesConfig{Enabled: config.FeaturesEnabledConfig{Websocket: true}}}
			require.NoError(t, ws.Setup(&websocket.ManagerSetup{ExchangeConfig: cfg, UseMultiConnectionManagement: true, Features: &protocol.Features{}}), "manager must initialise")
			server, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/depth" && tc.refuseDepth {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
			}))
			p := currency.NewBTCUSD()
			for _, route := range []string{"account", "depth"} {
				channel := subscription.MyOrdersChannel
				if route == "depth" {
					channel = subscription.OrderbookChannel
				}
				require.NoError(t, ws.SetupNewConnection(&websocket.ConnectionSetup{
					URL:           "ws" + strings.TrimPrefix(server.URL, "http") + "/" + route,
					MessageFilter: route,
					Connector:     func(ctx context.Context, conn websocket.Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
					GenerateSubscriptions: func(context.Context) (subscription.List, error) {
						return subscription.List{{Channel: channel, Asset: asset.Spot, Pairs: currency.Pairs{p}}}, nil
					},
					Subscriber: func(_ context.Context, conn websocket.Connection, subs subscription.List) error {
						return ws.AddSuccessfulSubscriptions(conn, subs...)
					},
					Handler: func(context.Context, websocket.Connection, []byte) error { return nil },
				}), "route must register")
			}
			t.Cleanup(func() {
				assert.NoError(t, ws.Disable(), "manager should disable")
				if err := ws.Shutdown(); err != nil {
					assert.ErrorIs(t, err, websocket.ErrNotConnected, "manager should shut down")
				}
			})
			err := ws.Connect(t.Context())
			if tc.refuseDepth {
				require.ErrorIs(t, err, common.ErrFatal, "a rejected depth dial must report an error")
			} else {
				require.NoError(t, err, "both routes must connect")
			}
			if tc.dropDepth {
				conn, err := ws.GetConnection("depth")
				require.NoError(t, err, "depth route must exist")
				require.NoError(t, conn.Shutdown(), "depth socket must disconnect")
			}
			_, err = ws.GetConnection("account")
			require.NoError(t, err, "account route must remain available")
			m := &SyncManager{config: config.SyncManagerConfig{SynchronizeOrderbook: true, TimeoutWebsocket: time.Minute, TimeoutREST: time.Minute}}
			m.started.Store(true)
			m.initSyncStarted.Store(true)
			m.initSyncCompleted.Store(true)
			k := key.NewExchangeAssetPair(ex.name, asset.Spot, p)
			book := &syncBase{IsUsingWebsocket: true}
			c := &currencyPairSyncAgent{Key: k, Pair: p, Created: time.Now().Add(-time.Hour), locks: make([]sync.Mutex, 3), trackers: make([]*syncBase, 3)}
			c.trackers[SyncItemOrderbook] = book
			m.currencyPairs = map[key.ExchangeAssetPair]*currencyPairSyncAgent{k: c}
			for range 3 {
				m.syncOrderbook(t.Context(), c, ex)
			}
			assert.Equal(t, tc.wantREST, book.IsUsingREST, "stale book should use REST only while its depth feed is unavailable")
			if tc.wantREST {
				assert.Equal(t, []key.ExchangeAssetPair{k}, ex.restReads, "REST should refresh only the affected book once")
			} else {
				assert.Empty(t, ex.restReads, "a quiet connected depth feed should stay on websocket")
			}
			require.NoError(t, m.WebsocketUpdate(ex.name, p, asset.Spot, SyncItemOrderbook, nil), "a book update must restore websocket mode")
			assert.True(t, book.IsUsingWebsocket, "a new depth update should select websocket")
			assert.False(t, book.IsUsingREST, "a new depth update should end REST polling")
		})
	}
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
}
