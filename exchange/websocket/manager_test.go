package websocket

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/stream"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/protocol"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/logtest"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
)

const (
	Ping               = "ping"
	useProxyTests      = false                     // Disabled by default. Freely available proxy servers that work all the time are difficult to find
	proxyURL           = "http://212.186.171.4:80" // Replace with a usable proxy server
	testTrafficTimeout = time.Second
)

var errDastardlyReason = errors.New("some dastardly reason")

func noopConnect() error { return nil }

func closeChanNoPanic(ch chan struct{}) {
	if ch == nil {
		return
	}
	defer func() { _ = recover() }()
	close(ch)
}

// requireConnectionReport returns the next report, waiting a bounded time on the test's clock: inside a synctest bubble
// the monitors keep reconnecting, so an unbounded receive never deadlocks and hangs until go test's timeout
func requireConnectionReport[T ConnectionLost | ConnectionRestored](t *testing.T, ws *Manager) T {
	t.Helper()
	var report T
	select {
	case payload := <-ws.DataHandler.C:
		var ok bool
		report, ok = payload.Data.(T)
		require.Truef(t, ok, "websocket report must be a %T, not %#v", report, payload.Data)
	case <-time.After(time.Minute):
		require.FailNowf(t, "websocket report must arrive", "no %T within %s", report, time.Minute)
	}
	return report
}

// drainReports returns every payload relayed so far; the report functions send before they return
func drainReports(m *Manager) []any {
	var reports []any
	for {
		select {
		case payload := <-m.DataHandler.C:
			reports = append(reports, payload.Data)
		default:
			return reports
		}
	}
}

func TestReportConnectionsLost(t *testing.T) {
	t.Parallel()

	t.Run("single connection reports the default URL once until restored", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.defaultURL = "wss://default"
		m.runningURL = "wss://running"
		require.NoError(t, m.subscriptions.Add(&subscription.Subscription{Channel: "trades"}), "Add must not error")
		exp := []any{ConnectionLost{URL: "wss://default", Subscriptions: m.subscriptions.List(), Err: errDastardlyReason}}
		m.reportConnectionsLost(t.Context(), errDastardlyReason)
		m.reportConnectionsLost(t.Context(), errDastardlyReason)
		assert.Equal(t, exp, drainReports(m), "a loss should be reported once with the default URL")
		m.reportConnectionRestored(t.Context())
		drainReports(m)
		m.reportConnectionsLost(t.Context(), errDastardlyReason)
		assert.Equal(t, exp, drainReports(m), "a loss after a restore should be reported again")
	})
}

func TestReportManagedConnectionLost(t *testing.T) {
	t.Parallel()
	m := NewManager()
	ws := &websocket{setup: &ConnectionSetup{URL: "wss://example.com", MessageFilter: "private"}}
	lost := ConnectionLost{Subscriptions: subscription.List{{Channel: "orders"}}, Err: errConnectionFault}
	require.NoError(t, m.reportManagedConnectionLost(t.Context(), ws, lost), "the first loss must be recorded")
	start := ws.downSince
	require.False(t, start.IsZero(), "the outage must have a start time")
	assert.True(t, ws.retry, "the monitor should retry the setup")
	lost.URL, lost.MessageFilter = ws.setup.URL, ws.setup.MessageFilter
	assert.Equal(t, lost, requireConnectionReport[ConnectionLost](t, m), "the report should identify the affected route")

	lost.Subscriptions = subscription.List{{Channel: "orders"}, {Channel: "fills"}}
	require.NoError(t, m.reportManagedConnectionLost(t.Context(), ws, lost), "overlapping losses must be combined")
	assert.Equal(t, start, ws.downSince, "the first loss should determine the downtime")
	assert.ElementsMatch(t, lost.Subscriptions, ws.lostSubscriptions.List(), "each missing feed should be tracked once")
}

func TestMatchLostSubscriptions(t *testing.T) {
	t.Parallel()
	ws := &websocket{setup: &ConnectionSetup{}, subscriptions: subscription.NewStore()}
	configured := &subscription.Subscription{Channel: "orders"}
	lost := &subscription.Subscription{Channel: "orders"}
	desired := subscription.List{configured, {Channel: "new"}}
	assert.Empty(t, ws.matchLostSubscriptions(desired), "a healthy setup should have no losses to match")
	var err error
	ws.lostSubscriptions, err = subscription.NewStoreFromList(subscription.List{lost})
	require.NoError(t, err, "the setup must record the original lost subscription")
	ws.downSince = time.Now()
	matched := ws.matchLostSubscriptions(desired)
	require.Equal(t, map[*subscription.Subscription]*subscription.Subscription{lost: configured}, matched, "the configured replacement must match before the exchange assigns a routing key")
	configured.SetKey("replacement connection")
	require.NoError(t, ws.subscriptions.Add(configured), "the replacement must be registered with its new key")
	conn := &connection{}
	conn.setConnectedStatus(true)
	ws.connections = []Connection{conn}
	m := NewManager()
	m.reportConnectionsRestored(t.Context(), ws, matched, false)
	up := requireConnectionReport[ConnectionRestored](t, m)
	require.Equal(t, subscription.List{configured}, up.Subscriptions, "the report must identify the registered replacement")
}

func TestReportConnectionsRestored(t *testing.T) {
	t.Parallel()

	t.Run("only restored subscriptions are reported after the missing ones return", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m := NewManager()
			all := subscription.List{{Channel: "healthy"}, {Channel: "lost"}, {Channel: "deferred"}}
			desired, removed := all[:2], all[2]
			ws := &websocket{setup: &ConnectionSetup{URL: "wss://orders", MessageFilter: "orders"}, subscriptions: subscription.NewStore()}
			require.NoError(t, ws.subscriptions.Add(desired[0]), "the healthy sibling must be subscribed")
			m.reportConnectionsRestored(t.Context(), ws, ws.matchLostSubscriptions(desired), false)
			require.Empty(t, drainReports(m), "a setup must first be reported lost")
			ws.downSince = time.Now()
			var err error
			ws.lostSubscriptions, err = subscription.NewStoreFromList(subscription.List{desired[1], removed})
			require.NoError(t, err, "the outage must record both lost channels")
			time.Sleep(time.Second)
			m.reportConnectionsRestored(t.Context(), ws, ws.matchLostSubscriptions(desired), false)
			require.Empty(t, drainReports(m), "a setup without connections must stay down")
			route := &connection{}
			route.setConnectedStatus(true)
			ws.connections = []Connection{route}
			m.reportConnectionsRestored(t.Context(), ws, ws.matchLostSubscriptions(desired), false)
			require.Empty(t, drainReports(m), "a healthy sibling alone must not complete recovery")
			require.NoError(t, ws.subscriptions.Add(desired[1]), "the wanted channel must return")
			route.setConnectedStatus(false)
			m.reportConnectionsRestored(t.Context(), ws, ws.matchLostSubscriptions(desired), false)
			require.Empty(t, drainReports(m), "a newly faulted socket must wait for the next repair")
			route.setConnectedStatus(true)
			m.reportConnectionsRestored(t.Context(), ws, ws.matchLostSubscriptions(desired), true)
			m.reportConnectionsRestored(t.Context(), ws, ws.matchLostSubscriptions(desired), true)
			expected := ConnectionRestored{URL: ws.setup.URL, MessageFilter: "orders", Subscriptions: desired[1:], Downtime: time.Second}
			assert.Equal(t, []any{expected}, drainReports(m), "the restored channel should be reported once while the other is unavailable")
			require.NotNil(t, ws.lostSubscriptions.Get(removed), "partial generation must retain the missing channel")
			time.Sleep(time.Second)
			require.NoError(t, ws.subscriptions.Add(removed), "the last lost channel must be restored")
			desired = all
			m.reportConnectionsRestored(t.Context(), ws, ws.matchLostSubscriptions(desired), false)
			m.reportConnectionsRestored(t.Context(), ws, ws.matchLostSubscriptions(desired), false)
			expected.Subscriptions, expected.Downtime = desired[2:], 2*time.Second
			assert.Equal(t, []any{expected}, drainReports(m), "the remaining channel should be reported once when it returns")
		})
	})
}

func TestReportConnectionRestored(t *testing.T) {
	t.Parallel()

	t.Run("reports the default URL once, timed from the first loss, though it holds no subscriptions", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m := NewManager()
			m.defaultURL = "wss://default"
			m.runningURL = "wss://running"
			m.reportConnectionRestored(t.Context())
			require.Empty(t, drainReports(m), "a connection never lost must not be reported restored")
			m.reportConnectionsLost(t.Context(), errDastardlyReason)
			time.Sleep(30 * time.Second)
			m.reportConnectionsLost(t.Context(), errDastardlyReason)
			require.Len(t, drainReports(m), 1, "the loss must be reported once")
			time.Sleep(60 * time.Second)
			m.reportConnectionRestored(t.Context())
			m.reportConnectionRestored(t.Context())
			exp := []any{ConnectionRestored{URL: "wss://default", Subscriptions: m.subscriptions.List(), Downtime: 90 * time.Second}}
			assert.Equal(t, exp, drainReports(m), "the restore should be reported once with the default URL, timed from the first loss")
		})
	})
}

func requireNoConnectionReport(t *testing.T, ws *Manager) {
	t.Helper()
	select {
	case payload := <-ws.DataHandler.C:
		t.Fatalf("unexpected websocket report: %#v", payload.Data)
	default:
	}
}

func restoreShutdownChannel(ws *Manager) {
	if ws == nil {
		return
	}
	ws.m.Lock()
	defer ws.m.Unlock()
	ws.ShutdownC = make(chan struct{})
	for i := range ws.connectionManager {
		for j := range ws.connectionManager[i].connections {
			if conn, ok := ws.connectionManager[i].connections[j].(*connection); ok {
				conn.shutdown = ws.ShutdownC
			}
		}
	}
}

// resetManagerForNextConnectAttempt waits for monitor goroutines to drain during test cleanup.
// It intentionally avoids mutating ShutdownC directly.
func resetManagerForNextConnectAttempt(t *testing.T, ws *Manager) {
	t.Helper()
	if ws == nil {
		return
	}
	waitDone := make(chan struct{})
	go func() {
		defer close(waitDone)
		ws.Wg.Wait()
	}()
	require.Eventually(t, func() bool {
		select {
		case <-waitDone:
			return true
		default:
			return false
		}
	}, 5*time.Second, 20*time.Millisecond, "manager cleanup must wait for monitor goroutines")
}

func cleanupManagerMonitors(t *testing.T, ws *Manager) {
	t.Helper()
	if ws == nil {
		return
	}
	ws.setEnabled(false)
	err := ws.Shutdown()
	if err != nil {
		if errors.Is(err, ErrNotConnected) || errors.Is(err, errAlreadyReconnecting) {
			closeChanNoPanic(ws.ShutdownC)
			resetManagerForNextConnectAttempt(t, ws)
			require.Eventually(t, func() bool {
				return !ws.connectionMonitorRunning.Load()
			}, 5*time.Second, 20*time.Millisecond, "connection monitor must stop during cleanup")
			restoreShutdownChannel(ws)
			return
		}
		t.Fatalf("manager shutdown cleanup failed: %v", err)
	}
	resetManagerForNextConnectAttempt(t, ws)
	require.Eventually(t, func() bool {
		return !ws.connectionMonitorRunning.Load()
	}, 5*time.Second, 20*time.Millisecond, "connection monitor must stop during cleanup")
}

type testStruct struct {
	Error error
	WC    connection
}

type testRequest struct {
	Event        string          `json:"event"`
	RequestID    int64           `json:"reqid,omitempty"`
	Pairs        []string        `json:"pair"`
	Subscription testRequestData `json:"subscription"`
}

// testRequestData contains details on WS channel
type testRequestData struct {
	Name     string `json:"name,omitempty"`
	Interval int64  `json:"interval,omitempty"`
	Depth    int64  `json:"depth,omitempty"`
}

type testResponse struct {
	RequestID int64 `json:"reqid,omitempty"`
}

type testSubKey struct {
	Mood string
}

func newDefaultSetup() *ManagerSetup {
	return &ManagerSetup{
		ExchangeConfig: &config.Exchange{
			Features: &config.FeaturesConfig{
				Enabled: config.FeaturesEnabledConfig{Websocket: true},
			},
			API: config.APIConfig{
				AuthenticatedWebsocketSupport: true,
			},
			WebsocketTrafficTimeout: testTrafficTimeout,
			Name:                    "GTX",
		},
		DefaultURL:   "testDefaultURL",
		RunningURL:   "wss://testRunningURL",
		Connector:    func() error { return nil },
		Subscriber:   func(subscription.List) error { return nil },
		Unsubscriber: func(subscription.List) error { return nil },
		GenerateSubscriptions: func(context.Context) (subscription.List, error) {
			return subscription.List{
				{Channel: "TestSub"},
				{Channel: "TestSub2", Key: "purple"},
				{Channel: "TestSub3", Key: testSubKey{"mauve"}},
				{Channel: "TestSub4", Key: 42},
			}, nil
		},
		Features: &protocol.Features{Subscribe: true, Unsubscribe: true},
	}
}

func TestIsOrderbookConnected(t *testing.T) {
	t.Parallel()
	const sharedDepth = "detail_order_book"
	btc, eth := currency.NewBTCUSD(), currency.NewPair(currency.ETH, currency.USD)
	for _, tc := range []struct {
		name, channel                 string
		queryAsset                    asset.Item
		pair                          currency.Pair
		state                         subscription.State
		connected, establishing, want bool
	}{
		{name: "acknowledged grouped pair", channel: subscription.OrderbookChannel, pair: eth, queryAsset: asset.Spot, state: subscription.SubscribedState, connected: true, want: true},
		{name: "shared depth alias", channel: sharedDepth, pair: eth, queryAsset: asset.Margin, state: subscription.SubscribedState, connected: true, want: true},
		{name: "asset on a different market", channel: sharedDepth, pair: eth, queryAsset: asset.Futures, state: subscription.SubscribedState, connected: true},
		{name: "different pair", channel: sharedDepth, pair: currency.NewBTCUSDT(), queryAsset: asset.Spot, state: subscription.SubscribedState, connected: true},
		{name: "ticker on the same pair", channel: subscription.TickerChannel, pair: eth, queryAsset: asset.Spot, state: subscription.SubscribedState, connected: true},
		{name: "acknowledgement pending", channel: subscription.OrderbookChannel, pair: btc, queryAsset: asset.Spot, state: subscription.SubscribingState, connected: true},
		{name: "unsubscription pending", channel: subscription.OrderbookChannel, pair: btc, queryAsset: asset.Spot, state: subscription.UnsubscribingState, connected: true},
		{name: "owner disconnected", channel: sharedDepth, pair: btc, queryAsset: asset.Spot, state: subscription.SubscribedState},
		{name: "owner establishing", channel: sharedDepth, pair: btc, queryAsset: asset.Spot, state: subscription.SubscribedState, connected: true, establishing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := NewManager()
			setup := newDefaultSetup()
			setup.UseMultiConnectionManagement = true
			setup.OrderbookChannels = map[string]asset.Items{sharedDepth: {asset.Spot, asset.Margin}}
			require.NoError(t, m.Setup(setup), "manager setup must succeed")
			m.setState(connectedState)
			ws := &websocket{setup: &ConnectionSetup{}, subscriptions: subscription.NewStore()}
			c := &connection{subscriptions: subscription.NewStore()}
			c.setConnectedStatus(tc.connected)
			c.establishing.Store(tc.establishing)
			m.trackConnection(c, ws)
			sub := &subscription.Subscription{Asset: asset.Spot, Channel: tc.channel, Pairs: currency.Pairs{btc, eth}}
			require.NoError(t, m.AddSubscriptions(c, sub), "manager must register the subscription")
			if tc.state != subscription.SubscribingState {
				require.NoError(t, sub.SetState(tc.state), "subscription state must be set")
			}
			assert.Equal(t, tc.want, m.IsOrderbookConnected(tc.pair, tc.queryAsset), "coverage should match the live depth feed")
		})
	}
	t.Run("legacy uses manager state", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		assert.False(t, m.IsOrderbookConnected(btc, asset.Spot), "a disconnected manager should allow REST fallback")
		m.setState(connectedState)
		assert.True(t, m.IsOrderbookConnected(btc, asset.Spot), "a legacy connection should cover the exchange")
	})
}

func TestNewManager(t *testing.T) {
	t.Parallel()

	t.Run("defaults", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		require.NotNil(t, m.DataHandler, "NewManager must give the manager a DataHandler")
		assert.Equal(t, jobBuffer, cap(m.DataHandler.C), "NewManager should give the DataHandler the default capacity")
		assert.NotNil(t, m.ShutdownC, "NewManager should make the shutdown channel")
		assert.Equal(t, 1, cap(m.TrafficAlert), "NewManager should buffer one traffic alert")
		assert.Equal(t, 1, cap(m.ReadMessageErrors), "NewManager should buffer one read message error")
		assert.NotNil(t, m.Match, "NewManager should make the response matcher")
		assert.NotNil(t, m.subscriptions, "NewManager should make the subscription store")
		assert.NotNil(t, m.features, "NewManager should make the features")
		assert.NotNil(t, m.connections, "NewManager should make the connection map")
	})

	t.Run("data handler capacity option", func(t *testing.T) {
		t.Parallel()
		m := NewManager(WithDataHandlerCapacity(7))
		require.NotNil(t, m.DataHandler, "NewManager must give the manager a DataHandler")
		assert.Equal(t, 7, cap(m.DataHandler.C), "NewManager should give the DataHandler the capacity an option sets")
	})

	t.Run("zero data handler capacity keeps the default", func(t *testing.T) {
		t.Parallel()
		m := NewManager(WithDataHandlerCapacity(0))
		require.NotNil(t, m.DataHandler, "NewManager must give the manager a DataHandler")
		assert.Equal(t, jobBuffer, cap(m.DataHandler.C), "NewManager should keep the default capacity for a zero capacity")
	})
}

func TestWithDataHandlerCapacity(t *testing.T) {
	t.Parallel()

	t.Run("sets the capacity", func(t *testing.T) {
		t.Parallel()
		m := new(Manager)
		WithDataHandlerCapacity(3)(m)
		require.NotNil(t, m.DataHandler, "WithDataHandlerCapacity must set a DataHandler")
		assert.Equal(t, 3, cap(m.DataHandler.C), "WithDataHandlerCapacity should set the capacity given")
	})

	t.Run("zero leaves the data handler alone", func(t *testing.T) {
		t.Parallel()
		set := stream.NewRelay(2)
		m := &Manager{DataHandler: set}
		WithDataHandlerCapacity(0)(m)
		assert.Same(t, set, m.DataHandler, "WithDataHandlerCapacity should leave the DataHandler alone for a zero capacity")
	})
}

func TestSetup(t *testing.T) {
	t.Parallel()
	var w *Manager
	err := w.Setup(nil)
	assert.ErrorContains(t, err, "nil pointer: *websocket.Manager")

	w = &Manager{DataHandler: stream.NewRelay(1)}
	err = w.Setup(nil)
	assert.ErrorContains(t, err, "nil pointer: *websocket.ManagerSetup")

	websocketSetup := &ManagerSetup{}
	err = w.Setup(websocketSetup)
	assert.ErrorContains(t, err, "nil pointer: ManagerSetup.Exchange")

	websocketSetup.ExchangeConfig = &config.Exchange{}
	err = w.Setup(websocketSetup)
	assert.ErrorContains(t, err, "nil pointer: ManagerSetup.ExchangeConfig.Features")

	websocketSetup.ExchangeConfig.Features = &config.FeaturesConfig{}
	err = w.Setup(websocketSetup)
	assert.ErrorContains(t, err, "nil pointer: ManagerSetup.Features")

	websocketSetup.Features = &protocol.Features{}
	err = w.Setup(websocketSetup)
	assert.ErrorIs(t, err, errExchangeConfigNameEmpty)

	websocketSetup.ExchangeConfig.Name = "testname"
	websocketSetup.Subscriber = func(subscription.List) error { return nil } // kicks off the setup
	err = w.Setup(websocketSetup)
	assert.ErrorIs(t, err, errWebsocketConnectorUnset)
	websocketSetup.Subscriber = nil

	websocketSetup.Connector = func() error { return nil }
	err = w.Setup(websocketSetup)
	assert.ErrorIs(t, err, errWebsocketSubscriberUnset)

	websocketSetup.Subscriber = func(subscription.List) error { return nil }
	w.features.Unsubscribe = true
	err = w.Setup(websocketSetup)
	assert.ErrorIs(t, err, errWebsocketUnsubscriberUnset)

	websocketSetup.Unsubscriber = func(subscription.List) error { return nil }
	err = w.Setup(websocketSetup)
	assert.ErrorIs(t, err, errWebsocketSubscriptionsGeneratorUnset)

	websocketSetup.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return nil, nil }
	err = w.Setup(websocketSetup)
	assert.ErrorIs(t, err, errDefaultURLIsEmpty)

	websocketSetup.DefaultURL = "test"
	err = w.Setup(websocketSetup)
	assert.ErrorIs(t, err, errRunningURLIsEmpty)

	websocketSetup.RunningURL = "http://www.google.com"
	err = w.Setup(websocketSetup)
	assert.ErrorIs(t, err, errInvalidWebsocketURL)

	websocketSetup.RunningURL = "wss://www.google.com"
	websocketSetup.RunningURLAuth = "http://www.google.com"
	err = w.Setup(websocketSetup)
	assert.ErrorIs(t, err, errInvalidWebsocketURL)

	websocketSetup.RunningURLAuth = "wss://www.google.com"
	err = w.Setup(websocketSetup)
	assert.ErrorIs(t, err, errInvalidTrafficTimeout)

	websocketSetup.ExchangeConfig.WebsocketTrafficTimeout = time.Minute
	err = w.Setup(websocketSetup)
	assert.NoError(t, err, "Setup should not error")
	assert.False(t, w.invalidateOrderbooksOnShutdown, "Setup should leave the orderbooks to outlive a shutdown by default")

	w = &Manager{DataHandler: stream.NewRelay(1)}
	websocketSetup.InvalidateOrderbooksOnShutdown = true
	require.NoError(t, w.Setup(websocketSetup), "Setup must not error")
	assert.True(t, w.invalidateOrderbooksOnShutdown, "Setup should keep that the orderbooks are invalidated on shutdown")
}

func TestConnectionMessageErrors(t *testing.T) { //nolint:tparallel // top-level parallel is safe; serial subtests limit websocket CI contention
	t.Parallel()

	newSingleManager := func(t *testing.T) *Manager {
		t.Helper()

		ws := NewManager()
		t.Cleanup(func() { cleanupManagerMonitors(t, ws) })
		return ws
	}

	newConfiguredSingleManager := func(t *testing.T) *Manager {
		t.Helper()

		ws := newSingleManager(t)
		err := ws.Setup(newDefaultSetup())
		require.NoError(t, err, "Setup must not error")
		ws.trafficTimeout = time.Minute
		return ws
	}

	newConfiguredMultiManager := func(t *testing.T, connSetup *ConnectionSetup) *Manager {
		t.Helper()

		ws := newSingleManager(t)
		setup := newDefaultSetup()
		setup.UseMultiConnectionManagement = true
		err := ws.Setup(setup)
		require.NoError(t, err, "Setup must not error")
		// Failed connects start the connection monitor, and cleanup waits up to one delay for it to exit
		ws.connectionMonitorDelay = 100 * time.Millisecond
		ws.SetCanUseAuthenticatedEndpoints(true)
		if connSetup != nil {
			ws.connectionManager = []*websocket{{setup: connSetup}}
		}
		return ws
	}

	t.Run("single connection preflight", func(t *testing.T) {
		t.Run("pre-connect hook", func(t *testing.T) {
			ws := newConfiguredSingleManager(t)
			var calls int
			lockFree := true
			ws.preConnect = func(context.Context) {
				calls++
				// Preparation must not hold m.m, or a slow exchange lookup queues order requests behind it.
				if ws.m.TryLock() {
					ws.m.Unlock()
				} else {
					lockFree = false
				}
			}

			require.ErrorIs(t, ws.Connect(t.Context()), ErrSubscriptionsNotAdded, "Connect must continue after preparation")
			assert.Equal(t, 1, calls, "Connect should run preparation before connecting")
			require.NoError(t, ws.Shutdown(), "Shutdown must not error")
			require.ErrorIs(t, ws.Connect(t.Context()), ErrSubscriptionsNotAdded, "Connect must retry after preparation")
			assert.Equal(t, 2, calls, "Connect should retry preparation on a later connection attempt")
			assert.True(t, lockFree, "Connect should run preparation without holding the manager lock")
			require.NoError(t, ws.Shutdown(), "Shutdown must not error")
		})

		t.Run("disabled websocket", func(t *testing.T) {
			ws := newSingleManager(t)
			ws.connector = noopConnect

			err := ws.Connect(t.Context())
			require.ErrorIs(t, err, ErrWebsocketNotEnabled, "Connect must error correctly")
		})

		t.Run("already reconnecting", func(t *testing.T) {
			ws := newSingleManager(t)
			ws.setEnabled(true)
			ws.setState(connectingState)

			err := ws.Connect(t.Context())
			require.ErrorIs(t, err, errAlreadyReconnecting, "Connect must error correctly")
		})

		t.Run("nil subscriptions", func(t *testing.T) {
			ws := newSingleManager(t)
			ws.setEnabled(true)
			ws.setState(disconnectedState)
			ws.connector = noopConnect
			ws.subscriptions = nil

			err := ws.Connect(t.Context())
			require.ErrorIs(t, err, common.ErrNilPointer, "Connect must get a nil pointer error")
			require.ErrorContains(t, err, "subscriptions", "Connect must get a nil pointer error about subscriptions")
		})

		t.Run("connector error", func(t *testing.T) {
			ws := newSingleManager(t)
			ws.setEnabled(true)
			ws.setState(disconnectedState)
			ws.connector = func() error { return errDastardlyReason }

			err := ws.Connect(t.Context())
			require.ErrorIs(t, err, errDastardlyReason, "Connect must error correctly")
		})
	})

	t.Run("single connection requires subscriptions", func(t *testing.T) {
		ws := newConfiguredSingleManager(t)

		require.ErrorIs(t, ws.Connect(t.Context()), ErrSubscriptionsNotAdded)
		require.NoError(t, ws.Shutdown())
	})

	t.Run("single connection forwards read errors to data handler", func(t *testing.T) {
		ws := newConfiguredSingleManager(t)
		ws.Subscriber = func(subs subscription.List) error {
			for _, sub := range subs {
				if err := ws.subscriptions.Add(sub); err != nil {
					return err
				}
			}
			return nil
		}

		require.NoError(t, ws.Connect(t.Context()), "Connect must not error")

		checkToRoutineResult := func(t *testing.T) {
			t.Helper()

			v, ok := <-ws.DataHandler.C
			require.True(t, ok, "ToRoutine must not be closed on us")

			switch err := v.Data.(type) {
			case *gws.CloseError:
				assert.Equal(t, "SpecialText", err.Text, "Should get correct Close Error")
			case error:
				assert.ErrorIs(t, err, errDastardlyReason, "Should get the correct error")
			default:
				assert.Failf(t, "Wrong data type sent to ToRoutine", "Got type: %T", err)
			}
		}

		ws.TrafficAlert <- struct{}{}
		ws.ReadMessageErrors <- errDastardlyReason
		checkToRoutineResult(t)

		ws.ReadMessageErrors <- &gws.CloseError{Code: 1006, Text: "SpecialText"}
		checkToRoutineResult(t)
	})

	t.Run("multi connection", func(t *testing.T) {
		mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
		}))

		mockURL := "ws" + mock.URL[len("http"):] + "/ws"
		dial := func(ctx context.Context, conn Connection) error {
			return conn.Dial(ctx, dialer, nil, nil)
		}
		noopHandler := func(context.Context, Connection, []byte) error { return nil }
		testSubs := subscription.List{{Channel: "test"}}

		t.Run("no pending connections", func(t *testing.T) {
			ws := newConfiguredMultiManager(t, nil)

			err := ws.Connect(t.Context())
			assert.ErrorIs(t, err, errNoPendingConnections, "Connect should error correctly")
			assert.False(t, ws.connectionMonitorRunning.Load(), "connection monitor should not start without pending connections")
		})

		t.Run("missing generate subscriptions", func(t *testing.T) {
			ws := newConfiguredMultiManager(t, &ConnectionSetup{URL: mockURL})

			err := ws.Connect(t.Context())
			require.ErrorIs(t, err, errWebsocketSubscriptionsGeneratorUnset)
		})

		t.Run("generate subscriptions error", func(t *testing.T) {
			ws := newConfiguredMultiManager(t, &ConnectionSetup{
				URL: mockURL,
				GenerateSubscriptions: func(context.Context) (subscription.List, error) {
					return nil, errDastardlyReason
				},
			})

			err := ws.Connect(t.Context())
			require.ErrorIs(t, err, errDastardlyReason)
		})

		t.Run("partial generate subscriptions error", func(t *testing.T) {
			partialSubs := make(subscription.List, 1, 2)
			partialSubs[0] = &subscription.Subscription{Channel: "partial-connect"}
			healthySubs := make(subscription.List, 1, 2)
			healthySubs[0] = &subscription.Subscription{Channel: "healthy-connect"}
			var partialCalls, healthyCalls int
			ws := newConfiguredMultiManager(t, nil)
			partialSetup := &ConnectionSetup{
				URL: mockURL,
				GenerateSubscriptions: func(context.Context) (subscription.List, error) {
					partialCalls++
					return partialSubs, fmt.Errorf("%w: %w", ErrSubscriptionPartial, errDastardlyReason)
				},
				Connector: dial,
				Handler:   noopHandler,
			}
			healthySetup := &ConnectionSetup{
				URL: mockURL,
				GenerateSubscriptions: func(context.Context) (subscription.List, error) {
					healthyCalls++
					return healthySubs, nil
				},
				Connector: dial,
				Handler:   noopHandler,
			}
			subscriber := func(_ context.Context, conn Connection, subs subscription.List) error {
				return ws.AddSuccessfulSubscriptions(conn, subs...)
			}
			partialSetup.Subscriber = subscriber
			healthySetup.Subscriber = subscriber
			ws.connectionManager = []*websocket{{setup: partialSetup}, {setup: healthySetup}}

			err := ws.Connect(t.Context())
			require.ErrorIs(t, err, ErrSubscriptionPartial, "Connect must surface partial subscription generation")
			assert.True(t, ws.IsConnected(), "websocket should remain connected after partial subscription generation")
			require.NotNil(t, ws.connectionManager[0].subscriptions.Get(partialSubs[0]),
				"Connect must retain subscriptions returned with a partial generation error")
			require.NotNil(t, ws.connectionManager[1].subscriptions.Get(healthySubs[0]),
				"Connect must continue through healthy generators after a partial generation error")

			partialRefresh := &subscription.Subscription{Channel: "partial-refresh"}
			healthyRefresh := &subscription.Subscription{Channel: "healthy-refresh"}
			partialSubs = append(partialSubs, partialRefresh)
			healthySubs = append(healthySubs, healthyRefresh)
			err = ws.FlushChannels(t.Context())
			require.ErrorIs(t, err, ErrSubscriptionPartial, "FlushChannels must surface partial subscription generation")
			assert.Equal(t, 2, partialCalls, "partial generator should run during connect and flush")
			assert.Equal(t, 2, healthyCalls, "healthy generator should run during connect and flush")
			require.NotNil(t, ws.connectionManager[0].subscriptions.Get(partialRefresh),
				"FlushChannels must retain subscriptions returned with a partial generation error")
			require.NotNil(t, ws.connectionManager[1].subscriptions.Get(healthyRefresh),
				"FlushChannels must continue through healthy generators after a partial generation error")

			require.NoError(t, ws.Shutdown(), "Shutdown must not error")
		})

		t.Run("missing connector", func(t *testing.T) {
			ws := newConfiguredMultiManager(t, &ConnectionSetup{
				URL: mockURL,
				GenerateSubscriptions: func(context.Context) (subscription.List, error) {
					return testSubs, nil
				},
			})

			err := ws.Connect(t.Context())
			require.ErrorIs(t, err, errNoConnectFunc)
		})

		t.Run("missing handler", func(t *testing.T) {
			ws := newConfiguredMultiManager(t, &ConnectionSetup{
				URL: mockURL,
				GenerateSubscriptions: func(context.Context) (subscription.List, error) {
					return testSubs, nil
				},
				Connector: func(context.Context, Connection) error {
					return errDastardlyReason
				},
			})

			err := ws.Connect(t.Context())
			require.ErrorIs(t, err, errWebsocketDataHandlerUnset)
		})

		t.Run("missing subscriber", func(t *testing.T) {
			ws := newConfiguredMultiManager(t, &ConnectionSetup{
				URL: mockURL,
				GenerateSubscriptions: func(context.Context) (subscription.List, error) {
					return testSubs, nil
				},
				Connector: func(context.Context, Connection) error {
					return errDastardlyReason
				},
				Handler: noopHandler,
			})

			err := ws.Connect(t.Context())
			require.ErrorIs(t, err, errWebsocketSubscriberUnset)
		})

		t.Run("connector error", func(t *testing.T) {
			ws := newConfiguredMultiManager(t, &ConnectionSetup{
				URL: mockURL,
				GenerateSubscriptions: func(context.Context) (subscription.List, error) {
					return testSubs, nil
				},
				Connector: func(context.Context, Connection) error {
					return errDastardlyReason
				},
				Handler:    noopHandler,
				Subscriber: func(context.Context, Connection, subscription.List) error { return nil },
			})

			err := ws.Connect(t.Context())
			require.ErrorIs(t, err, errDastardlyReason)
		})

		t.Run("authenticate error", func(t *testing.T) {
			ws := newConfiguredMultiManager(t, &ConnectionSetup{
				URL: mockURL,
				Authenticate: func(context.Context, Connection) error {
					return errDastardlyReason
				},
				GenerateSubscriptions: func(context.Context) (subscription.List, error) {
					return testSubs, nil
				},
				Connector:  dial,
				Handler:    noopHandler,
				Subscriber: func(context.Context, Connection, subscription.List) error { return nil },
			})

			err := ws.Connect(t.Context())
			require.ErrorIs(t, err, errDastardlyReason)
		})

		t.Run("subscriber error", func(t *testing.T) {
			ws := newConfiguredMultiManager(t, &ConnectionSetup{
				URL: mockURL,
				GenerateSubscriptions: func(context.Context) (subscription.List, error) {
					return testSubs, nil
				},
				Connector: dial,
				Handler:   noopHandler,
				Subscriber: func(context.Context, Connection, subscription.List) error {
					return errDastardlyReason
				},
			})

			err := ws.Connect(t.Context())
			require.ErrorIs(t, err, errDastardlyReason)
			require.NoError(t, ws.Shutdown())
		})

		t.Run("missing recorded subscriptions", func(t *testing.T) {
			ws := newConfiguredMultiManager(t, &ConnectionSetup{
				URL: mockURL,
				GenerateSubscriptions: func(context.Context) (subscription.List, error) {
					return testSubs, nil
				},
				Connector:  dial,
				Handler:    noopHandler,
				Subscriber: func(context.Context, Connection, subscription.List) error { return nil },
			})
			ws.connectionManager[0].subscriptions = subscription.NewStore()

			err := ws.Connect(t.Context())
			require.ErrorIs(t, err, ErrSubscriptionsNotAdded)
			require.NoError(t, ws.Shutdown())
		})

		t.Run("successful connect and send raw message", func(t *testing.T) {
			ws := newConfiguredMultiManager(t, &ConnectionSetup{
				URL: mockURL,
				GenerateSubscriptions: func(context.Context) (subscription.List, error) {
					return testSubs, nil
				},
				Connector: dial,
				Handler:   noopHandler,
			})
			ws.connectionManager[0].subscriptions = subscription.NewStore()
			ws.connectionManager[0].setup.Subscriber = func(context.Context, Connection, subscription.List) error {
				return ws.connectionManager[0].subscriptions.Add(&subscription.Subscription{Channel: "test"})
			}

			err := ws.Connect(t.Context())
			require.NoError(t, err)

			err = ws.connectionManager[0].connections[0].SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("test"))
			require.NoError(t, err)
			require.NoError(t, ws.Shutdown())
		})

		t.Run("subscriptions not required", func(t *testing.T) {
			ws := newConfiguredMultiManager(t, &ConnectionSetup{
				URL:                      mockURL,
				SubscriptionsNotRequired: true,
				Connector:                dial,
				Handler:                  noopHandler,
			})

			err := ws.Connect(t.Context())
			require.NoError(t, err, "must not error when connection when no subscriptions are required")
			require.NoError(t, ws.Shutdown())
		})

		t.Run("authenticated only connection", func(t *testing.T) {
			for _, authenticated := range []bool{false, true} {
				t.Run(strconv.FormatBool(authenticated), func(t *testing.T) {
					var publicDials, authenticatedDials atomic.Int32
					ws := newConfiguredMultiManager(t, nil)
					ws.SetCanUseAuthenticatedEndpoints(authenticated)
					ws.connectionManager = []*websocket{
						{setup: &ConnectionSetup{
							URL:                   mockURL,
							GenerateSubscriptions: func(context.Context) (subscription.List, error) { return testSubs, nil },
							Connector: func(ctx context.Context, conn Connection) error {
								publicDials.Add(1)
								return dial(ctx, conn)
							},
							Handler:    noopHandler,
							Subscriber: func(context.Context, Connection, subscription.List) error { return nil },
						}, subscriptions: subscription.NewStore()},
						{setup: &ConnectionSetup{
							URL:                      mockURL,
							MessageFilter:            "authenticated",
							AuthenticatedOnly:        true,
							SubscriptionsNotRequired: true,
							Connector: func(context.Context, Connection) error {
								authenticatedDials.Add(1)
								return errDastardlyReason
							},
							Handler: noopHandler,
						}, subscriptions: subscription.NewStore()},
					}
					ws.connectionManager[0].setup.Subscriber = func(context.Context, Connection, subscription.List) error {
						return ws.connectionManager[0].subscriptions.Add(testSubs[0])
					}
					err := ws.Connect(t.Context())
					if authenticated {
						require.ErrorIs(t, err, errDastardlyReason, "Connect must dial an authenticated only connection when authenticated")
						assert.Positive(t, authenticatedDials.Load(), "the authenticated only connection should be dialled")
						assert.Same(t, testSubs[0], ws.GetSubscription(testSubs[0]), "a failed private connection should preserve the public subscription")
					} else {
						require.NoError(t, err, "Connect must skip an authenticated only connection without authentication")
						assert.Zero(t, authenticatedDials.Load(), "the authenticated only connection should not be dialled")
					}
					assert.Equal(t, int32(1), publicDials.Load(), "the public connection should be dialled")
					assert.True(t, ws.IsConnected(), "the public connection should stay connected")
					require.NoError(t, ws.Shutdown(), "Shutdown must not error")
				})
			}
		})

		t.Run("authenticated only connection registered first", func(t *testing.T) {
			var publicSubscribes, authenticatedDials atomic.Int32
			ws := newConfiguredMultiManager(t, nil)
			ws.SetCanUseAuthenticatedEndpoints(false)
			ws.trafficTimeout = time.Minute
			// Subscriptions of its own, as subscribing changes their state
			publicSubs := subscription.List{{Channel: "public"}}
			ws.connectionManager = []*websocket{
				{setup: &ConnectionSetup{
					URL:               mockURL,
					MessageFilter:     "authenticated",
					AuthenticatedOnly: true,
					GenerateSubscriptions: func(context.Context) (subscription.List, error) {
						return subscription.List{{Channel: "authenticated", Authenticated: true}}, nil
					},
					Connector: func(ctx context.Context, conn Connection) error {
						authenticatedDials.Add(1)
						return dial(ctx, conn)
					},
					Handler: noopHandler,
					Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
						return ws.AddSuccessfulSubscriptions(conn, subs...)
					},
				}, subscriptions: subscription.NewStore()},
				{setup: &ConnectionSetup{
					URL:                   mockURL,
					GenerateSubscriptions: func(context.Context) (subscription.List, error) { return publicSubs, nil },
					Connector:             dial,
					Handler:               noopHandler,
					Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
						publicSubscribes.Add(1)
						return ws.AddSuccessfulSubscriptions(conn, subs...)
					},
				}, subscriptions: subscription.NewStore()},
			}
			require.NoError(t, ws.Connect(t.Context()), "Connect must skip an authenticated only connection without authentication")
			assert.Equal(t, int32(1), publicSubscribes.Load(), "Connect should subscribe the public connection registered after an authenticated only one")
			publicSubs = subscription.List{publicSubs[0], {Channel: "another"}}
			require.NoError(t, ws.FlushChannels(t.Context()), "FlushChannels must not error without authentication")
			assert.Equal(t, int32(2), publicSubscribes.Load(), "FlushChannels should subscribe the public connection registered after an authenticated only one")
			assert.Zero(t, authenticatedDials.Load(), "the authenticated only connection should not be dialled")
			require.NoError(t, ws.Shutdown(), "Shutdown must not error")
		})

		t.Run("authenticated only connection with subscriptions", func(t *testing.T) {
			var authenticatedDials atomic.Int32
			ws := newConfiguredMultiManager(t, nil)
			ws.SetCanUseAuthenticatedEndpoints(false)
			ws.trafficTimeout = time.Minute
			subscriber := func(_ context.Context, conn Connection, subs subscription.List) error {
				return ws.AddSuccessfulSubscriptions(conn, subs...)
			}
			ws.connectionManager = []*websocket{
				{setup: &ConnectionSetup{
					URL:                   mockURL,
					GenerateSubscriptions: func(context.Context) (subscription.List, error) { return testSubs, nil },
					Connector:             dial,
					Handler:               noopHandler,
					Subscriber:            subscriber,
				}, subscriptions: subscription.NewStore()},
				{setup: &ConnectionSetup{
					URL:               mockURL,
					MessageFilter:     "authenticated",
					AuthenticatedOnly: true,
					GenerateSubscriptions: func(context.Context) (subscription.List, error) {
						return subscription.List{{Channel: "authenticated", Authenticated: true}}, nil
					},
					Connector: func(ctx context.Context, conn Connection) error {
						authenticatedDials.Add(1)
						return dial(ctx, conn)
					},
					Handler:    noopHandler,
					Subscriber: subscriber,
				}, subscriptions: subscription.NewStore()},
			}
			require.NoError(t, ws.Connect(t.Context()), "Connect must skip an authenticated only connection without authentication")
			require.NoError(t, ws.FlushChannels(t.Context()), "FlushChannels must not error without authentication")
			assert.Zero(t, authenticatedDials.Load(), "FlushChannels should not dial an authenticated only connection without authentication")
			ws.SetCanUseAuthenticatedEndpoints(true)
			require.NoError(t, ws.FlushChannels(t.Context()), "FlushChannels must not error with authentication")
			assert.Equal(t, int32(1), authenticatedDials.Load(), "FlushChannels should dial an authenticated only connection with authentication")
			require.NoError(t, ws.Shutdown(), "Shutdown must not error")
		})

		t.Run("subscriptions not required connector failure", func(t *testing.T) {
			ws := newConfiguredMultiManager(t, &ConnectionSetup{
				URL:                      mockURL,
				SubscriptionsNotRequired: true,
				Connector: func(context.Context, Connection) error {
					return errors.New("no connect")
				},
				Handler: noopHandler,
			})

			err := ws.Connect(t.Context())
			require.ErrorIs(t, err, common.ErrFatal, "must error on connect when no subscriptions are required")
		})
	})
}

// TestGenerateSubscriptionsReceivesCallerContext ensures generators run under the context given to Connect and
// FlushChannels, as they may make REST calls that must honour its cancellation and credentials
func TestGenerateSubscriptionsReceivesCallerContext(t *testing.T) {
	t.Parallel()

	type contextKey struct{}
	for _, multi := range []bool{false, true} {
		t.Run(fmt.Sprintf("multi connection %t", multi), func(t *testing.T) {
			t.Parallel()

			ws := NewManager()
			t.Cleanup(func() { cleanupManagerMonitors(t, ws) })
			var seen []any
			generate := func(ctx context.Context) (subscription.List, error) {
				seen = append(seen, ctx.Value(contextKey{}))
				return nil, nil
			}
			setup := newDefaultSetup()
			setup.UseMultiConnectionManagement = multi
			setup.GenerateSubscriptions = generate
			require.NoError(t, ws.Setup(setup), "Setup must not error")
			ws.trafficTimeout = time.Minute
			if multi {
				ws.connectionManager = []*websocket{{setup: &ConnectionSetup{URL: "wss://testConnectionURL", GenerateSubscriptions: generate}}}
			}

			require.NoError(t, ws.Connect(context.WithValue(t.Context(), contextKey{}, "connect")), "Connect must not error")
			require.NoError(t, ws.FlushChannels(context.WithValue(t.Context(), contextKey{}, "flush")), "FlushChannels must not error")
			assert.Equal(t, []any{"connect", "flush"}, seen, "generator should receive the contexts passed to Connect and FlushChannels")
			require.NoError(t, ws.Shutdown(), "Shutdown must not error")
		})
	}
}

func TestConnectTrackOnExistingConnectionManagerRecordsTrackedSubscriptions(t *testing.T) {
	t.Parallel()

	mgr := NewManager()
	setup := newDefaultSetup()
	setup.UseMultiConnectionManagement = true
	require.NoError(t, mgr.Setup(setup))
	trackedSub := &subscription.Subscription{Channel: "tracked-only"}

	require.NoError(t, mgr.SetupNewConnection(&ConnectionSetup{
		URL: "wss://tracked-only.example/ws",
		Connector: func(context.Context, Connection) error {
			return errors.New("connector should not be called for tracked-only batch")
		},
		GenerateSubscriptions: func(context.Context) (subscription.List, error) {
			return subscription.List{trackedSub}, nil
		},
		Subscriber:   func(context.Context, Connection, subscription.List) error { return nil },
		Unsubscriber: func(context.Context, Connection, subscription.List) error { return nil },
		Handler:      func(context.Context, Connection, []byte) error { return nil },
		TrackOnExistingConnection: func(context.Context, Connection, subscription.List) (subscription.List, subscription.List, error) {
			return nil, subscription.List{trackedSub}, nil
		},
	}))

	existingConn := &fakeConnection{subscriptions: subscription.NewStore()}
	mgr.trackConnection(existingConn, mgr.connectionManager[0])

	require.NoError(t, mgr.Connect(t.Context()))
	require.NotNil(t, mgr.connectionManager[0].subscriptions.Get(trackedSub), "tracked subscriptions must be recorded by manager")

	mgr.setEnabled(false)
	require.NoError(t, mgr.Shutdown())
}

func TestCreateConnectAndSubscribe(t *testing.T) {
	t.Parallel()

	mgr := NewManager()
	mgr.MaxSubscriptionsPerConnection = 1

	ws := &websocket{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{}}
	subs := subscription.List{{Channel: "one"}, {Channel: "two"}}
	err := mgr.createConnectAndSubscribe(t.Context(), ws, subs, true)
	require.ErrorIs(t, err, common.ErrFatal, "must return fatal error when exceeding max subscriptions")
	assert.ErrorIs(t, err, errSubscriptionsExceedsLimit, "should return the subscriptions exceeds limit error")

	mgr.MaxSubscriptionsPerConnection = 0
	ws.setup.Connector = func(context.Context, Connection) error { return errConnectionFault }
	err = mgr.createConnectAndSubscribe(t.Context(), ws, subs, true)
	require.ErrorIs(t, err, common.ErrFatal, "must return fatal error when calling ws.setup.Connector")
	assert.ErrorIs(t, err, errConnectionFault, "should return the correct error when calling ws.setup.Connector")

	ws.setup.Connector = func(context.Context, Connection) error { return nil }
	err = mgr.createConnectAndSubscribe(t.Context(), ws, subs, true)
	require.ErrorIs(t, err, common.ErrFatal, "must return fatal error when not connected after a potential failed ws.setup.Connector call")
	assert.ErrorIs(t, err, ErrNotConnected, "should signal connection not established")

	wsURL, dialer, openConnections := newConnectionCountingServer(t)

	ws.setup.URL = wsURL
	ws.setup.Handler = func(context.Context, Connection, []byte) error { return nil }
	ws.setup.Connector = func(ctx context.Context, conn Connection) error {
		return conn.Dial(ctx, dialer, nil, nil)
	}
	ws.setup.Authenticate = func(_ context.Context, conn Connection) error {
		// Keep a handle for cleanup even if retirement forgets to close the socket.
		t.Cleanup(func() { _ = conn.Shutdown() })
		return errConnectionFault
	}
	mgr.SetCanUseAuthenticatedEndpoints(true)

	err = mgr.createConnectAndSubscribe(t.Context(), ws, subs, true)
	require.ErrorIs(t, err, common.ErrFatal, "authenticate failure must be fatal")
	assert.ErrorIs(t, err, errConnectionFault, "should wrap authentication failure reason")
	assert.ErrorIs(t, err, errFailedToAuthenticate, "should wrap authentication failure")
	require.Empty(t, ws.connections, "failed authentication must not leave the connection tracked by websocket")
	require.Empty(t, mgr.connections, "failed authentication must not leave the connection tracked by manager")
	var readersDone atomic.Bool
	go func() {
		mgr.Wg.Wait()
		readersDone.Store(true)
	}()
	require.Eventually(t, func() bool {
		return openConnections.Load() == 0 && readersDone.Load()
	}, 5*time.Second, 10*time.Millisecond, "failed authentication must close the connection and stop its reader")

	ws.setup.Authenticate = func(context.Context, Connection) error { return nil }
	ws.setup.SubscriptionsNotRequired = true
	err = mgr.createConnectAndSubscribe(t.Context(), ws, subs, true)
	require.ErrorIs(t, err, common.ErrFatal, "subscriptions not required must error when subscriptions are provided")
	require.ErrorIs(t, err, ErrSubscriptionFailure, "subscriptions not required must error when subscriptions are provided")
	assert.Empty(t, ws.connections, "a failed socket should be retired")
	assert.Empty(t, mgr.connections, "a failed socket should have no route")
	mgr.Wg.Wait()

	err = mgr.createConnectAndSubscribe(t.Context(), ws, nil, true)
	require.NoError(t, err, "subscriptions not required with no subscriptions must not error")
	require.Len(t, ws.connections, 1, "connection must be tracked by websocket")
	require.Len(t, mgr.connections, 1, "websocket connection association must be tracked by manager")
	require.Equal(t, mgr.connections[ws.connections[0]], ws, "manager connections map must track the websocket owner")
	require.NoError(t, ws.connections[0].Shutdown())
	delete(mgr.connections, ws.connections[0])
	ws.connections = nil
	mgr.Wg.Wait()

	ws.setup.SubscriptionsNotRequired = false
	ws.setup.Subscriber = func(context.Context, Connection, subscription.List) error {
		return errConnectionFault
	}
	err = mgr.createConnectAndSubscribe(t.Context(), ws, subs, true)
	require.ErrorIs(t, err, ErrSubscriptionFailure, "subscriber error must bubble as subscription failure")
	assert.ErrorIs(t, err, errConnectionFault, "should include wrapped error")
	require.Len(t, ws.connections, 1, "connection must be tracked by websocket")
	require.Len(t, mgr.connections, 1, "websocket connection association must be tracked by manager")
	require.Equal(t, mgr.connections[ws.connections[0]], ws, "manager connections map must track the websocket owner")
	require.NoError(t, ws.connections[0].Shutdown())
	delete(mgr.connections, ws.connections[0])
	ws.connections = nil
	mgr.Wg.Wait()

	ws.setup.Subscriber = func(context.Context, Connection, subscription.List) error {
		return nil
	}
	err = mgr.createConnectAndSubscribe(t.Context(), ws, subs, true)
	require.ErrorIs(t, err, ErrSubscriptionFailure, "missing added subscriptions must return subscription failure error")
	require.ErrorIs(t, err, ErrSubscriptionsNotAdded, "missing added subscriptions must return subs not added error")
	require.Len(t, ws.connections, 1, "connection must be tracked by websocket")
	require.Len(t, mgr.connections, 1, "websocket connection association must be tracked by manager")
	require.Equal(t, mgr.connections[ws.connections[0]], ws, "manager connections map must track the websocket owner")
	require.NoError(t, ws.connections[0].Shutdown())
	delete(mgr.connections, ws.connections[0])
	ws.connections = nil
	mgr.Wg.Wait()

	ws.setup.Subscriber = func(context.Context, Connection, subscription.List) error {
		for _, sub := range subs {
			if err := ws.subscriptions.Add(sub); err != nil {
				return err
			}
		}
		return nil
	}
	err = mgr.createConnectAndSubscribe(t.Context(), ws, subs, true)
	require.NoError(t, err, "createConnectAndSubscribe must succeed")
	require.Len(t, ws.connections, 1, "connection must be tracked by websocket")
	require.Len(t, mgr.connections, 1, "websocket connection association must be tracked by manager")
	require.Equal(t, mgr.connections[ws.connections[0]], ws, "manager connections map must track the websocket owner")
	require.Len(t, ws.connections[0].Subscriptions().List(), len(subs), "connection subscription store must mirror websocket store")
	require.NoError(t, ws.connections[0].Shutdown())
	delete(mgr.connections, ws.connections[0])
	ws.connections = nil
	mgr.Wg.Wait()

	t.Run("another connection acquires the book before the subscriber returns", func(t *testing.T) {
		t.Parallel()
		url, dialer, _ := newConnectionCountingServer(t)
		m := newRetryTestManager(t, true, url, dialer)
		ws := m.connectionManager[0]
		t.Cleanup(func() { cleanupManagedConnectionReaders(t, m, ws) })
		other, book := &connection{subscriptions: subscription.NewStore()}, &subscription.Subscription{Channel: "book"}
		m.trackConnection(other, ws)
		ws.setup.Subscriber = func(_ context.Context, conn Connection, subs subscription.List) error {
			err := m.AddSuccessfulSubscriptions(conn, subs...)
			// The new connection starts resubscribing the book, which the other then records
			err = common.AppendError(err, m.RemoveSubscriptions(conn, subs...))
			return common.AppendError(err, m.AddSuccessfulSubscriptions(other, book.Clone()))
		}
		require.NoError(t, m.createConnectAndSubscribe(t.Context(), ws, subscription.List{book}, true), "createConnectAndSubscribe must succeed")
		conns := m.snapshotManagedConnections(ws)
		require.Len(t, conns, 2, "the new connection must be tracked")
		assert.Empty(t, conns[1].Subscriptions().List(), "the new connection should not hold the other's subscription")
		assert.Len(t, other.Subscriptions().List(), 1, "the other connection should keep its subscription")
	})

	t.Run("connection subscription limit overrides manager limit", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.MaxSubscriptionsPerConnection = 1
		ws := &websocket{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{
			MaxSubscriptions: 2,
			Connector:        func(context.Context, Connection) error { return errConnectionFault },
		}}
		err := m.createConnectAndSubscribe(t.Context(), ws, subscription.List{{Channel: "one"}, {Channel: "two"}}, true)
		assert.ErrorIs(t, err, errConnectionFault, "should allow a larger connection limit and reach the connector")

		m.MaxSubscriptionsPerConnection = 0
		ws.setup.MaxSubscriptions = 1
		err = m.createConnectAndSubscribe(t.Context(), ws, subscription.List{{Channel: "one"}, {Channel: "two"}}, true)
		require.ErrorIs(t, err, common.ErrFatal, "must return fatal error when exceeding the connection limit")
		assert.ErrorIs(t, err, errSubscriptionsExceedsLimit, "should enforce the connection limit when the manager has none")
	})

	t.Run("connection subscription limit below manager limit", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.useMultiConnectionManagement = true
		m.MaxSubscriptionsPerConnection = 4
		ws := &websocket{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{
			MaxSubscriptions: 1,
			Connector:        func(context.Context, Connection) error { return errConnectionFault },
		}}
		err := m.createConnectAndSubscribe(t.Context(), ws, subscription.List{{Channel: "one"}, {Channel: "two"}}, true)
		require.ErrorIs(t, err, common.ErrFatal, "must return fatal error when exceeding a connection limit below the manager's")
		assert.ErrorIs(t, err, errSubscriptionsExceedsLimit, "should enforce a connection limit below the manager's")
	})

	removeProxy := func(m *Manager, ctx context.Context) error { return m.SetProxyAddress(ctx, "") }
	for _, tc := range []struct {
		name     string
		open     func(*Manager, context.Context) error
		expires  bool
		tracked  bool
		initial  bool
		replaced bool // has the monitor replace the connection, under the context given to Connect
	}{
		{name: "flush context cancelled", open: (*Manager).FlushChannels, tracked: true},
		{name: "flush context expired", open: (*Manager).FlushChannels, expires: true},
		{name: "proxy change context cancelled", open: removeProxy},
		{name: "proxy change context expired", open: removeProxy, expires: true, tracked: true},
		{name: "connect context cancelled", open: (*Manager).Connect, initial: true},
		{name: "connect context cancelled after a flush", open: (*Manager).FlushChannels, replaced: true},
		{name: "connect context cancelled after a proxy change", open: removeProxy, replaced: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				url, dialer, _ := newConnectionCountingServer(t)
				m := newRetryTestManager(t, true, url, dialer)
				m.invalidateOrderbooksOnShutdown = tc.tracked
				ws := m.connectionManager[0]
				var desired subscription.List
				ws.setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return desired.Clone(), nil }
				type setupCall struct {
					err      func() error
					deadline time.Time
				}
				calls := make(map[string]setupCall)
				record := func(name string, ctx context.Context) {
					deadline, _ := ctx.Deadline()
					calls[name] = setupCall{err: ctx.Err, deadline: deadline}
				}
				ws.setup.Connector = func(ctx context.Context, conn Connection) error {
					record("dial", ctx)
					return conn.Dial(ctx, dialer, nil, nil)
				}
				ws.setup.Authenticate = func(ctx context.Context, _ Connection) error {
					record("login", ctx)
					return nil
				}
				ws.setup.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
					record("subscribe", ctx)
					return m.AddSuccessfulSubscriptions(conn, subs...)
				}
				pair := currency.NewBTCUSDT()
				readers := make(chan context.Context, 1)
				ws.setup.Handler = func(ctx context.Context, _ Connection, _ []byte) error {
					readers <- ctx
					return m.Orderbook.LoadSnapshot(ctx, &orderbook.Book{Exchange: t.Name(), Pair: pair, Asset: asset.Spot, LastUpdated: time.Now(), LastUpdateID: 41, Bids: orderbook.Levels{{Price: 100, Amount: 1}}})
				}
				type valueKey struct{}
				ctx, cancel := context.WithTimeout(context.WithValue(t.Context(), valueKey{}, tc.name), time.Minute)
				defer cancel()
				connectCtx, openCtx := t.Context(), ctx
				if tc.replaced {
					connectCtx, openCtx = openCtx, connectCtx
				}
				if !tc.initial {
					require.NoError(t, m.Connect(connectCtx), "the manager must connect without a subscription")
				}
				desired = subscription.List{{Channel: "book"}}
				require.NoError(t, tc.open(m, openCtx), "the call must open a connection")
				conns := m.snapshotManagedConnections(ws)
				require.Len(t, conns, 1, "one connection must be open")
				if tc.replaced {
					require.NoError(t, conns[0].Shutdown(), "the connection must close")
					time.Sleep(m.connectionMonitorDelay)
					synctest.Wait()
					conns = m.snapshotManagedConnections(ws)
					require.Len(t, conns, 1, "the monitor must replace the connection")
				}
				if tc.expires {
					time.Sleep(time.Minute)
				} else {
					cancel()
				}
				require.NoError(t, conns[0].SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("book")), "the client must send the book frame")
				time.Sleep(time.Second)
				synctest.Wait()
				require.Len(t, readers, 1, "the reader must handle the frame")
				reader := <-readers
				want, _ := ctx.Deadline()
				for _, name := range []string{"dial", "login", "subscribe"} {
					call, ok := calls[name]
					require.Truef(t, ok, "%s must run", name)
					assert.ErrorIsf(t, call.err(), ctx.Err(), "%s should end with the caller", name)
					assert.Equalf(t, want, call.deadline, "%s should keep the caller's deadline", name)
				}
				assert.Equal(t, tc.name, reader.Value(valueKey{}), "the reader should keep the caller's values")
				if tc.initial || tc.replaced {
					assert.ErrorIs(t, reader.Err(), context.Canceled, "the reader's context should end with the one given to Connect")
					return
				}
				require.NoError(t, reader.Err(), "the reader's context must outlive the call's")
				_, hasDeadline := reader.Deadline()
				assert.False(t, hasDeadline, "the reader should outlive the setup deadline")
				id, err := m.Orderbook.LastUpdateID(pair, asset.Spot)
				require.NoError(t, err, "the book must load")
				assert.Equal(t, int64(41), id, "the book should hold the snapshot")

				require.NoError(t, conns[0].Shutdown(), "the connection must close")
				assert.ErrorIs(t, reader.Err(), context.Canceled, "closing the connection should end its reader's context")
				if tc.tracked {
					_, err = m.Orderbook.LastUpdateID(pair, asset.Spot)
					assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "closing the connection should invalidate its book")
				}
			})
		})
	}

	t.Run("subscription resubscribed while the subscriber waits", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.useMultiConnectionManagement = true
		server, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
		}))
		first, second := &subscription.Subscription{Channel: "first"}, &subscription.Subscription{Channel: "second"}
		resubscriber := &midBatchResubscriber{m: m, target: first}
		ws := &websocket{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{
			URL: "ws" + server.URL[len("http"):] + "/ws",
			Connector: func(ctx context.Context, conn Connection) error {
				return conn.Dial(ctx, dialer, nil, nil)
			},
			Subscriber:   resubscriber.subscribe,
			Unsubscriber: resubscriber.unsubscribe,
			Handler:      func(context.Context, Connection, []byte) error { return nil },
		}}
		t.Cleanup(func() { cleanupManagedConnectionReaders(t, m, ws) })

		require.NoError(t, m.createConnectAndSubscribe(t.Context(), ws, subscription.List{first, second}, false), "createConnectAndSubscribe must not error")
		assert.Equal(t, 1, resubscriber.unsubscribes, "the first subscription should be unsubscribed while the subscriber waits")
		assert.Equal(t, 2, resubscriber.subscribes, "the first subscription should be subscribed again while the subscriber waits")
		require.Len(t, ws.connections, 1, "connection must be tracked by websocket")
		for _, s := range []*subscription.Subscription{first, second} {
			assert.Samef(t, s, ws.subscriptions.Get(s), "manager store should hold %s", s.Channel)
			assert.Samef(t, s, ws.connections[0].Subscriptions().Get(s), "connection store should hold %s", s.Channel)
		}
	})
}

func TestConnect(t *testing.T) {
	t.Parallel()

	t.Run("batches each connection setup by its own subscription limit", func(t *testing.T) {
		t.Parallel()
		for _, managerCase := range []struct {
			name           string
			managerLimit   int
			managerDefault []int
		}{
			{"manager limit", 2, []int{2, 1}},
			{"no manager limit", 0, []int{3}},
		} {
			t.Run(managerCase.name, func(t *testing.T) {
				t.Parallel()
				m := NewManager()
				m.exchangeName = "test"
				m.useMultiConnectionManagement = true
				m.MaxSubscriptionsPerConnection = managerCase.managerLimit
				m.trafficTimeout = time.Minute
				m.setEnabled(true)

				srv, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
				}))
				t.Cleanup(func() { cleanupManagerMonitors(t, m) })

				tests := []struct {
					filter           string
					maxSubscriptions int
					subscriptions    int
					want             []int
				}{
					{"larger limit", 5, 5, []int{5}},
					{"smaller limit", 1, 2, []int{1, 1}},
					{"manager default", 0, 3, managerCase.managerDefault},
				}
				for _, tc := range tests {
					require.NoError(t, m.SetupNewConnection(&ConnectionSetup{
						URL:              "ws" + srv.URL[len("http"):] + "/ws",
						MessageFilter:    tc.filter,
						MaxSubscriptions: tc.maxSubscriptions,
						Connector: func(ctx context.Context, conn Connection) error {
							return conn.Dial(ctx, dialer, nil, nil)
						},
						GenerateSubscriptions: func(context.Context) (subscription.List, error) {
							subs := make(subscription.List, tc.subscriptions)
							for i := range subs {
								subs[i] = &subscription.Subscription{Channel: tc.filter + strconv.Itoa(i)}
							}
							return subs, nil
						},
						Subscriber: func(_ context.Context, c Connection, s subscription.List) error {
							return m.AddSuccessfulSubscriptions(c, s...)
						},
						Handler: func(context.Context, Connection, []byte) error { return nil },
					}))
				}

				require.NoError(t, m.Connect(t.Context()))

				// Serial rows check the connections straight after Connect; parallel ones run later, when the traffic monitor may have closed them
				for i, tc := range tests {
					t.Run(tc.filter, func(t *testing.T) {
						var got []int
						for _, conn := range m.snapshotManagedConnections(m.connectionManager[i]) {
							got = append(got, conn.Subscriptions().Len())
						}
						assert.Equal(t, tc.want, got, "connections should be batched by the setup's subscription limit")
					})
				}
			})
		}
	})
}

// newConnectionCountingServer returns a mock server URL and dialer, along with the number of websocket connections the
// server currently holds open, so that tests can tell whether a client socket was released
func newConnectionCountingServer(t *testing.T) (string, *gws.Dialer, *atomic.Int64) {
	t.Helper()
	var open atomic.Int64
	server, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		open.Add(1)
		defer open.Add(-1)
		mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
	}))
	return "ws" + server.URL[len("http"):] + "/ws", dialer, &open
}

func TestConnectReleasesConnectionWhenConnectorFails(t *testing.T) {
	t.Parallel()

	t.Run("single connection", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			wsURL, dialer, openConnections := newConnectionCountingServer(t)
			ws := NewManager()
			t.Cleanup(func() { cleanupManagerMonitors(t, ws) })
			setup := newDefaultSetup()
			setup.RunningURL = wsURL
			require.NoError(t, ws.Setup(setup), "Setup must not error")
			require.NoError(t, ws.SetupNewConnection(&ConnectionSetup{URL: wsURL}), "SetupNewConnection must not error")
			require.NoError(t, ws.SetupNewConnection(&ConnectionSetup{URL: wsURL, Authenticated: true}), "SetupNewConnection must not error for the authenticated connection")

			readerDone := make(chan struct{})
			// Mirrors an exchange whose login on the authenticated socket fails after the public socket and its reader are
			// already running
			ws.connector = func() error {
				if err := ws.Conn.Dial(t.Context(), dialer, http.Header{}, nil); err != nil {
					return err
				}
				ws.Wg.Go(func() {
					defer close(readerDone)
					for {
						if resp := ws.Conn.ReadMessage(); resp.Raw == nil {
							return
						}
					}
				})
				if err := ws.AuthConn.Dial(t.Context(), dialer, http.Header{}, nil); err != nil {
					return err
				}
				return errDastardlyReason
			}

			require.ErrorIs(t, ws.Connect(t.Context()), errDastardlyReason, "Connect must return the connector error")
			assert.False(t, ws.IsConnected(), "IsConnected should return false after a failed connect")
			assert.False(t, ws.IsConnecting(), "IsConnecting should return false after a failed connect")
			select {
			case <-readerDone:
			default:
				assert.Fail(t, "reader should be stopped by the time Connect returns")
			}
			assert.Eventually(t, func() bool { return openConnections.Load() == 0 }, 5*time.Second, 10*time.Millisecond, "server should see both sockets closed")
		})
	})

	t.Run("multiple connections", func(t *testing.T) {
		t.Parallel()
		server, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler) }))
		wsURL := "ws" + server.URL[len("http"):] + "/ws"
		ws := NewManager()
		setup := newDefaultSetup()
		setup.ExchangeConfig.Name = t.Name()
		setup.UseMultiConnectionManagement = true
		setup.InvalidateOrderbooksOnShutdown = true
		require.NoError(t, ws.Setup(setup), "Setup must not error")
		p := currency.NewBTCUSDT()
		loaded := make(chan struct{})
		markLoaded := sync.OnceFunc(func() { close(loaded) })
		require.NoError(t, ws.SetupNewConnection(&ConnectionSetup{
			URL:                   wsURL,
			Connector:             func(ctx context.Context, c Connection) error { return c.Dial(ctx, dialer, nil, nil) },
			GenerateSubscriptions: func(context.Context) (subscription.List, error) { return subscription.List{{Channel: "book"}}, nil },
			Subscriber: func(ctx context.Context, c Connection, subs subscription.List) error {
				// The echo reaches the reader, whose handler loads a book before the next connection fails
				if err := c.SendJSONMessage(ctx, request.Unset, map[string]string{"load": "book"}); err != nil {
					return err
				}
				select {
				case <-loaded:
				case <-time.After(5 * time.Second):
					assert.Fail(t, "the echo should reach the reader while the connection subscribes")
					return context.DeadlineExceeded
				}
				return ws.AddSuccessfulSubscriptions(c, subs...)
			},
			Unsubscriber: func(context.Context, Connection, subscription.List) error { return nil },
			Handler: func(ctx context.Context, _ Connection, _ []byte) error {
				defer markLoaded()
				return ws.Orderbook.LoadSnapshot(ctx, &orderbook.Book{Exchange: t.Name(), Pair: p, Asset: asset.Spot, LastUpdated: time.Now(), Bids: orderbook.Levels{{Price: 1, Amount: 1}}})
			},
		}), "SetupNewConnection must not error")
		// The failing connection also ends the context, so that no connection monitor redials and reloads the book
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		require.NoError(t, ws.SetupNewConnection(&ConnectionSetup{
			URL:                      wsURL + "/fails",
			SubscriptionsNotRequired: true,
			Connector: func(context.Context, Connection) error {
				cancel()
				return context.Canceled
			},
			Handler: func(context.Context, Connection, []byte) error { return nil },
		}), "SetupNewConnection must not error for the failing connection")

		require.ErrorIs(t, ws.Connect(ctx), context.Canceled, "Connect must return the failing connection's error")
		assert.False(t, ws.IsConnected(), "IsConnected should return false after a failed connect")
		_, err := orderbook.Get(t.Name(), p, asset.Spot)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "Connect should invalidate the orderbook an earlier connection loaded, as its reader has stopped")
	})
}

func TestConnectDoesNotStartMonitorWithoutConnector(t *testing.T) {
	t.Parallel()

	ws := NewManager()
	t.Cleanup(func() { cleanupManagerMonitors(t, ws) })
	require.NoError(t, ws.Setup(newDefaultSetup()), "Setup must not error")
	ws.connector = nil // Setup rejects a nil connector, so it is cleared afterwards
	require.ErrorIs(t, ws.Connect(t.Context()), errNoConnectFunc, "Connect must error without a connector")
	assert.False(t, ws.connectionMonitorRunning.Load(), "connection monitor should not start without a connector")
}

func TestConnectDoesNotStartMonitorAfterMultiConnectionAttemptWithEndedContext(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
		}))
		ws := newRetryTestManager(t, true, "ws"+mock.URL[len("http"):]+"/ws", dialer)
		setup := ws.connectionManager[0].setup
		connector := setup.Connector
		// The in-memory dialer does not watch the context, so the connector does, as a network dial would
		setup.Connector = func(ctx context.Context, conn Connection) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return connector(ctx, conn)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		require.ErrorIs(t, ws.Connect(ctx), context.Canceled, "Connect must error once its context has ended")
		assert.False(t, ws.connectionMonitorRunning.Load(), "connection monitor should not start when every retry would dial with an ended context")
	})
}

func TestConnectStartsMonitorAfterMultiConnectionSuccessWithEndedContext(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
		}))
		ws := newRetryTestManager(t, true, "ws"+mock.URL[len("http"):]+"/ws", dialer)
		ws.trafficTimeout = time.Hour // Stops the traffic monitor closing the idle connection on its own
		ctx, cancel := context.WithCancel(t.Context())
		setup := ws.connectionManager[0].setup
		connector := setup.Connector
		// Ends the context once the socket is up, as a deadline expiring late in a successful attempt would
		setup.Connector = func(ctx context.Context, conn Connection) error {
			defer cancel()
			return connector(ctx, conn)
		}

		require.NoError(t, ws.Connect(ctx), "Connect must not error")
		require.NoError(t, ws.Disable(), "Disable must not error")
		time.Sleep(2 * ws.connectionMonitorDelay)
		synctest.Wait()
		assert.False(t, ws.IsConnected(), "IsConnected should return false once the monitor sees the websocket was disabled")
	})
}

func TestConnectRetriesSingleConnectionAfterContextEnds(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var upgradeAttempts atomic.Int64
		mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if upgradeAttempts.Add(1) == 1 {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
		}))
		ws := newRetryTestManager(t, false, "ws"+mock.URL[len("http"):]+"/ws", dialer)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		require.ErrorIs(t, ws.Connect(ctx), gws.ErrBadHandshake, "Connect must error while the server is unavailable")
		time.Sleep(ws.connectionMonitorDelay)
		synctest.Wait()
		// Single connection connectors and subscribers take no context, so the retry can still succeed
		assert.True(t, ws.IsConnected(), "IsConnected should return true once the server is available, though the context has ended")
	})
}

func TestConnectReturnsTeardownError(t *testing.T) {
	t.Parallel()

	ws := NewManager()
	require.NoError(t, ws.Setup(newDefaultSetup()), "Setup must not error")
	// The failed Connect below starts the connection monitor, which retries until the websocket is disabled
	t.Cleanup(func() { assert.NoError(t, ws.Disable(), "Disable should not error") })
	ws.Conn = &struct{ *connection }{&connection{}}
	ws.connector = func() error { return errDastardlyReason }

	err := ws.Connect(t.Context())
	require.ErrorIs(t, err, errDastardlyReason, "Connect must return the connector error")
	assert.ErrorIs(t, err, common.ErrTypeAssertFailure, "Connect should return the teardown error")
}

func TestCreateConnectAndSubscribeClosesUntrackedConnection(t *testing.T) {
	t.Parallel()

	newWebsocket := func(t *testing.T, connector func(context.Context, Connection, *gws.Dialer) error) (*websocket, *atomic.Int64) {
		t.Helper()
		wsURL, dialer, openConnections := newConnectionCountingServer(t)
		return &websocket{
			subscriptions: subscription.NewStore(),
			setup: &ConnectionSetup{
				URL: wsURL,
				Connector: func(ctx context.Context, conn Connection) error {
					return connector(ctx, conn, dialer)
				},
			},
		}, openConnections
	}

	t.Run("connector error after dial", func(t *testing.T) {
		t.Parallel()
		ws, openConnections := newWebsocket(t, func(ctx context.Context, conn Connection, dialer *gws.Dialer) error {
			require.NoError(t, conn.Dial(ctx, dialer, nil, nil), "Dial must not error")
			return errDastardlyReason
		})

		err := NewManager().createConnectAndSubscribe(t.Context(), ws, nil, true)
		require.ErrorIs(t, err, common.ErrFatal, "createConnectAndSubscribe must return a fatal error")
		assert.ErrorIs(t, err, errDastardlyReason, "createConnectAndSubscribe should return the connector error")
		assert.Eventually(t, func() bool { return openConnections.Load() == 0 }, 5*time.Second, 10*time.Millisecond, "server should see the socket closed")
	})

	t.Run("dialled connection no longer connected", func(t *testing.T) {
		t.Parallel()
		ws, openConnections := newWebsocket(t, func(ctx context.Context, conn Connection, dialer *gws.Dialer) error {
			require.NoError(t, conn.Dial(ctx, dialer, nil, nil), "Dial must not error")
			c, ok := conn.(*connection)
			require.True(t, ok, "connection must be a *connection")
			c.setConnectedStatus(false) // As if a read error was seen before the connector returned
			return nil
		})

		err := NewManager().createConnectAndSubscribe(t.Context(), ws, nil, true)
		require.ErrorIs(t, err, common.ErrFatal, "createConnectAndSubscribe must return a fatal error")
		assert.ErrorIs(t, err, ErrNotConnected, "createConnectAndSubscribe should return ErrNotConnected")
		assert.Eventually(t, func() bool { return openConnections.Load() == 0 }, 5*time.Second, 10*time.Millisecond, "server should see the socket closed")
	})
}

func TestConnectStartsTrafficMonitorOnceConnected(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
		}))
		ws := NewManager()
		t.Cleanup(func() { cleanupManagerMonitors(t, ws) })
		setup := newDefaultSetup()
		setup.UseMultiConnectionManagement = true
		// Cleanup gives the connection monitor five seconds to stop, so its cycle must not follow the default
		setup.ExchangeConfig.ConnectionMonitorDelay = time.Second
		require.NoError(t, ws.Setup(setup), "Setup must not error")

		connectorErr := errDastardlyReason
		var dials atomic.Int64
		require.NoError(t, ws.SetupNewConnection(&ConnectionSetup{
			PeerHeartbeatInterval: testTrafficTimeout / 2,
			URL:                   "ws" + mock.URL[len("http"):] + "/ws",
			Connector: func(ctx context.Context, conn Connection) error {
				if connectorErr != nil {
					return connectorErr
				}
				dials.Add(1)
				return conn.Dial(ctx, dialer, nil, nil)
			},
			GenerateSubscriptions: func(context.Context) (subscription.List, error) {
				return subscription.List{{Channel: "test"}}, nil
			},
			Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
				return ws.AddSuccessfulSubscriptions(conn, subs...)
			},
			Unsubscriber: func(context.Context, Connection, subscription.List) error { return nil },
			Handler:      func(context.Context, Connection, []byte) error { return nil },
		}), "SetupNewConnection must not error")

		for range 5 {
			require.ErrorIs(t, ws.Connect(t.Context()), errDastardlyReason, "Connect must return the connector error")
		}
		connectorErr = nil
		require.NoError(t, ws.Connect(t.Context()), "Connect must not error")

		connections := ws.snapshotManagedConnections(ws.connectionManager[0])
		require.Len(t, connections, 1, "the successful attempt must create one socket")
		for range 5 {
			require.NoError(t, connections[0].SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("echo")), "the original socket must accept another message")
			time.Sleep(ws.trafficTimeout * 6 / 10)
		}
		synctest.Wait()
		assert.True(t, ws.IsConnected(), "IsConnected should return true while traffic keeps arriving after failed connection attempts")
		assert.Equal(t, int64(1), dials.Load(), "connection should not be dropped and dialled again")

		// Once traffic stops, the traffic monitor must drop the connection so that it is dialled again
		time.Sleep(3*ws.trafficTimeout + ws.connectionMonitorDelay)
		synctest.Wait()
		assert.Greater(t, dials.Load(), int64(1), "connection should be dropped and dialled again once traffic stops")
	})
}

func TestConnectSingleConnectionTrafficMonitorDropsSilentConnection(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
		}))
		wsURL := "ws" + mock.URL[len("http"):] + "/ws"
		ws := NewManager()
		t.Cleanup(func() { cleanupManagerMonitors(t, ws) })
		setup := newDefaultSetup()
		setup.RunningURL = wsURL
		// Cleanup gives the connection monitor five seconds to stop, so its cycle must not follow the default
		setup.ExchangeConfig.ConnectionMonitorDelay = time.Second
		setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return nil, nil }
		require.NoError(t, ws.Setup(setup), "Setup must not error")
		require.NoError(t, ws.SetupNewConnection(&ConnectionSetup{URL: wsURL}), "SetupNewConnection must not error")

		var dials atomic.Int64
		ws.connector = func() error {
			dials.Add(1)
			if err := ws.Conn.Dial(t.Context(), dialer, http.Header{}, nil); err != nil {
				return err
			}
			ws.Wg.Go(func() {
				for {
					if resp := ws.Conn.ReadMessage(); resp.Raw == nil {
						return
					}
				}
			})
			return nil
		}
		require.NoError(t, ws.Connect(t.Context()), "Connect must not error")

		// No traffic arrives, so the traffic monitor must drop the connection and the connection monitor dial it again
		time.Sleep(3*ws.trafficTimeout + ws.connectionMonitorDelay)
		synctest.Wait()
		assert.Greater(t, dials.Load(), int64(1), "connection should be dropped and dialled again when no traffic arrives")
	})
}

// newRetryTestManager returns a manager that dials wsURL through dialer, using multi connection management if requested
func newRetryTestManager(t *testing.T, multiConnection bool, wsURL string, dialer *gws.Dialer) *Manager {
	t.Helper()
	ws := NewManager()
	t.Cleanup(func() { cleanupManagerMonitors(t, ws) })
	setup := newDefaultSetup()
	setup.RunningURL = wsURL
	setup.UseMultiConnectionManagement = multiConnection
	require.NoError(t, ws.Setup(setup), "Setup must not error")

	if multiConnection {
		require.NoError(t, ws.SetupNewConnection(&ConnectionSetup{
			URL: wsURL,
			Connector: func(ctx context.Context, conn Connection) error {
				return conn.Dial(ctx, dialer, nil, nil)
			},
			GenerateSubscriptions: func(context.Context) (subscription.List, error) {
				return subscription.List{{Channel: "test"}}, nil
			},
			Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
				return ws.AddSuccessfulSubscriptions(conn, subs...)
			},
			Unsubscriber: func(context.Context, Connection, subscription.List) error { return nil },
			Handler:      func(context.Context, Connection, []byte) error { return nil },
		}), "SetupNewConnection must not error")
		return ws
	}

	require.NoError(t, ws.SetupNewConnection(&ConnectionSetup{URL: wsURL}), "SetupNewConnection must not error")
	ws.connector = func() error {
		if err := ws.Conn.Dial(t.Context(), dialer, http.Header{}, nil); err != nil {
			return err
		}
		ws.Wg.Add(1)
		go ws.Reader(t.Context(), ws.Conn, func(context.Context, Connection, []byte) error { return nil })
		return nil
	}
	ws.Subscriber = func(subs subscription.List) error {
		for _, sub := range subs {
			if err := ws.subscriptions.Add(sub); err != nil {
				return err
			}
		}
		return nil
	}
	return ws
}

func TestConnectSetup(t *testing.T) {
	t.Parallel()

	t.Run("healthy route remains available during private login retry", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			url, dialer, _ := newConnectionCountingServer(t)
			m := newRetryTestManager(t, true, url, dialer)
			m.trafficTimeout = time.Hour
			publicSetup := m.connectionManager[0].setup
			publicSetup.MessageFilter = "public"
			private := *publicSetup
			private.MessageFilter = "private"
			private.SubscriptionsNotRequired = true
			var attempts atomic.Int64
			login := make(chan struct{})
			finishLogin := sync.OnceFunc(func() { close(login) })
			t.Cleanup(finishLogin)
			private.Authenticate = func(context.Context, Connection) error {
				if attempts.Add(1) == 1 {
					return errDastardlyReason
				}
				<-login
				return nil
			}
			require.NoError(t, m.SetupNewConnection(&private), "private setup must succeed")
			require.ErrorIs(t, m.Connect(t.Context()), errFailedToAuthenticate, "Connect must report the failed login")
			public, err := m.GetConnection("public")
			require.NoError(t, err, "the public route must survive a private login failure")
			time.Sleep(m.connectionMonitorDelay)
			synctest.Wait()
			current, err := m.GetConnection("public")
			require.NoError(t, err, "public lookup must complete while the private login is pending")
			assert.Same(t, public, current, "the public socket should stay in service")
			_, err = m.GetConnection("private")
			assert.ErrorIs(t, err, ErrNotConnected, "the private route should wait for successful login")
			finishLogin()
			synctest.Wait()
			_, err = m.GetConnection("private")
			assert.NoError(t, err, "the private route should become available after login")
		})
	})
}

func TestDiscardEmptyConnection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		keepFirstEmpty bool
		peerLive       bool
		peerSubscribed bool
		accepted       bool
		discard        bool
	}{
		{name: "refused static socket", discard: true},
		{name: "partially accepted static socket", accepted: true},
		{name: "first available empty socket", keepFirstEmpty: true},
		{name: "subscribed peer", keepFirstEmpty: true, peerLive: true, peerSubscribed: true},
		{name: "published empty peer", keepFirstEmpty: true, peerLive: true, discard: true},
		{name: "partial acceptance with empty peer", keepFirstEmpty: true, peerLive: true, accepted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := NewManager()
			ws := &websocket{subscriptions: subscription.NewStore()}
			peer := &connection{subscriptions: subscription.NewStore()}
			peer.setConnectedStatus(tc.peerLive)
			m.trackConnection(peer, ws)
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			conn := &connection{subscriptions: subscription.NewStore(), cancel: cancel}
			conn.setConnectedStatus(true)
			m.trackConnection(conn, ws)
			sub := &subscription.Subscription{Channel: "orders"}
			switch {
			case tc.peerSubscribed:
				require.NoError(t, peer.subscriptions.Add(sub), "the peer must hold the subscription")
			case tc.accepted:
				require.NoError(t, conn.subscriptions.Add(sub), "the new socket must hold the accepted subscription")
			}

			require.NoError(t, m.discardEmptyConnection(ws, conn, tc.keepFirstEmpty), "discarding an unused socket must succeed")
			_, tracked := m.managedWebsocket(conn)
			assert.Equal(t, !tc.discard, tracked, "only a retained socket should be registered")
			assert.Equal(t, !tc.discard, conn.IsConnected(), "only a retained socket should stay connected")
			assert.Equal(t, tc.discard, ctx.Err() != nil, "only a discarded socket's worker context should end")
			assert.Contains(t, m.snapshotManagedConnections(ws), Connection(peer), "the older socket should retain its registration")
		})
	}
}

func TestRetireConnection(t *testing.T) {
	t.Parallel()
	m := NewManager()
	ws := &websocket{subscriptions: subscription.NewStore()}
	first := &connection{subscriptions: subscription.NewStore()}
	second := &connection{subscriptions: subscription.NewStore()}
	m.trackConnection(first, ws)
	m.trackConnection(second, ws)
	for channel, conn := range map[string]*connection{"first": first, "second": second} {
		sub := &subscription.Subscription{Channel: channel}
		require.NoError(t, ws.subscriptions.Add(sub), "the endpoint must record its subscription")
		require.NoError(t, conn.Subscriptions().Add(sub), "each connection must record its subscription")
	}
	retired, err := m.retireConnection(ws, first)
	require.NoError(t, err, "retiring the first connection must succeed")
	require.Len(t, retired, 1, "the outage must identify the lost subscription")
	assert.Equal(t, "first", retired[0].Channel, "the retired socket's channel should be reported")
	assert.Empty(t, first.Subscriptions().List(), "the retired socket should release its subscriptions")
	assert.Equal(t, second.Subscriptions().List(), ws.subscriptions.List(), "the endpoint should retain the sibling subscription")
	assert.Equal(t, []Connection{second}, m.snapshotManagedConnections(ws), "the sibling socket should remain tracked")

	t.Run("a reply the reader is dispatching reaches its caller", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			url, dialer, _ := newConnectionCountingServer(t)
			m := newRetryTestManager(t, true, url, dialer)
			ws := m.connectionManager[0]
			ws.setup.ResponseMaxLimit = time.Hour
			dispatching, release := make(chan struct{}), make(chan struct{})
			releaseHandler := sync.OnceFunc(func() { close(release) })
			t.Cleanup(releaseHandler)
			ws.setup.Handler = func(_ context.Context, conn Connection, data []byte) error {
				close(dispatching)
				select {
				case <-release:
				case <-time.After(time.Second):
					assert.Fail(t, "retirement should not wait for the reader's handler")
				}
				return conn.RequireMatchWithData("order", data)
			}
			require.NoError(t, m.createConnectAndSubscribe(t.Context(), ws, subscription.List{{Channel: "test"}}, false), "the socket must connect")
			conn := m.snapshotManagedConnections(ws)[0]
			replies, err := conn.MatchReturnResponses(t.Context(), "order", 1)
			require.NoError(t, err, "the request must register its match")
			require.NoError(t, conn.SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("placed")), "the request must be written")
			select {
			case <-dispatching:
			case <-time.After(time.Second):
				require.Fail(t, "the reader must hand the reply to its handler")
			}
			_, err = m.retireConnection(ws, conn)
			require.NoError(t, err, "retiring the socket must succeed")
			synctest.Wait()
			releaseHandler()
			select {
			case reply := <-replies:
				require.NoError(t, reply.Err, "a reply read before retirement must not be reported as a disconnection")
				assert.Equal(t, [][]byte{[]byte("placed")}, reply.Responses, "the caller should receive the reply")
			case <-time.After(time.Second):
				require.Fail(t, "the caller must be answered")
			}
		})
	})
}

func TestRepairManagedConnections(t *testing.T) {
	t.Parallel()

	for _, dynamic := range []bool{false, true} {
		t.Run(fmt.Sprintf("refused depth backs off beside live ticker with subscribe support %t", dynamic), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				url, dialer, open := newConnectionCountingServer(t)
				m := newRetryTestManager(t, true, url, dialer)
				m.features.Subscribe, m.features.Unsubscribe = dynamic, dynamic
				m.trafficTimeout = time.Hour
				m.connectionMonitorDelay = 2 * time.Second
				ws := m.connectionManager[0]
				desired := subscription.List{{Channel: "ticker"}, {Channel: "depth"}}
				ws.setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return desired.Clone(), nil }
				var dials atomic.Int64
				ws.setup.Connector = func(ctx context.Context, c Connection) error {
					dials.Add(1)
					return c.Dial(ctx, dialer, nil, nil)
				}
				require.NoError(t, m.Connect(t.Context()), "both feeds must initially connect")
				subscribe := ws.setup.Subscriber
				ws.setup.Subscriber = func(ctx context.Context, c Connection, batch subscription.List) error {
					for _, sub := range batch {
						if sub.Channel == "depth" {
							return errSubscriptionRejected
						}
						if err := subscribe(ctx, c, subscription.List{sub}); err != nil {
							return err
						}
					}
					return nil
				}
				fault := func() {
					require.NoError(t, m.snapshotManagedConnections(ws)[0].Shutdown(), "the ticker socket must close")
					m.ReadMessageErrors <- errConnectionFault
					synctest.Wait()
				}
				fault()
				require.Equal(t, int64(2), dials.Load(), "a new fault must trigger immediate repair")
				ticker := ws.subscriptions.Get(desired[0])
				require.NotNil(t, ticker, "the ticker must return on the first attempt")
				for i, delay := range []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, time.Minute, time.Minute} {
					time.Sleep(delay - time.Millisecond)
					synctest.Wait()
					require.EqualValues(t, i+2, dials.Load(), "the monitor must wait for the next retry")
					time.Sleep(time.Millisecond)
					synctest.Wait()
					require.EqualValues(t, i+3, dials.Load(), "the next retry must respect the capped delay")
					assert.Same(t, ticker, ws.subscriptions.Get(desired[0]), "the live feed should keep its socket")
					assert.Equal(t, int64(1), open.Load(), "a refused retry should leave no spare socket beside the ticker")
				}
				fault()
				require.Equal(t, int64(10), dials.Load(), "another fault must bypass the delay")
				m.m.Lock()
				ws.setup.Subscriber = subscribe
				m.m.Unlock()
				time.Sleep(m.connectionMonitorDelay)
				synctest.Wait()
				require.Empty(t, ws.subscriptions.Missing(desired), "the fault must reset the retry delay")
				time.Sleep(time.Minute)
				synctest.Wait()
				assert.Equal(t, int64(11), dials.Load(), "restoration should stop the retries")
			})
		})
	}

	t.Run("static rescale during repair loses a different feed", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			url, dialer, _ := newConnectionCountingServer(t)
			m := newRetryTestManager(t, true, url, dialer)
			m.features.Subscribe, m.features.Unsubscribe = false, false
			m.trafficTimeout = time.Hour
			ws := m.connectionManager[0]
			ws.setup.MaxSubscriptions = 2
			desired := subscription.List{{Channel: "orders"}, {Channel: "obsolete"}, {Channel: "balances"}, {Channel: "fills"}, {Channel: "ticker"}}
			ws.setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return desired.Clone(), nil }
			require.NoError(t, m.Connect(t.Context()), "all three sockets must connect")
			conns := m.snapshotManagedConnections(ws)
			require.Len(t, conns, 3, "ticker must have its own socket")
			desired = slices.Delete(desired, 1, 2)
			refusals := 2
			ws.setup.Subscriber = func(_ context.Context, c Connection, batch subscription.List) error {
				var refused bool
				for _, sub := range batch {
					if sub.Channel == "orders" && refusals > 0 {
						refusals--
						refused = true
						continue
					}
					if err := m.AddSuccessfulSubscriptions(c, sub); err != nil {
						return err
					}
				}
				if refused {
					return errSubscriptionRejected
				}
				return nil
			}
			require.NoError(t, conns[2].Shutdown(), "the ticker socket must close")
			require.ErrorIs(t, m.repairManagedConnections(t.Context(), false), errSubscriptionRejected, "repair must report the orders refusal")
			lost := requireConnectionReport[ConnectionLost](t, m)
			require.Len(t, lost.Subscriptions, 1, "only ticker must be lost initially")
			require.Equal(t, "ticker", lost.Subscriptions[0].Channel, "ticker must be reported lost first")
			up := requireConnectionReport[ConnectionRestored](t, m)
			assert.Equal(t, subscription.List{ws.subscriptions.Get(desired[3])}, up.Subscriptions, "only ticker should be restored")
			lost = requireConnectionReport[ConnectionLost](t, m)
			require.Len(t, lost.Subscriptions, 1, "only the still-wanted order feed must be missing")
			assert.Equal(t, "orders", lost.Subscriptions[0].Channel, "orders should start a separate outage")
			assert.ErrorIs(t, lost.Err, errSubscriptionRejected, "the new loss should explain the refusal")
			time.Sleep(4 * m.connectionMonitorDelay)
			synctest.Wait()
			require.Empty(t, ws.subscriptions.Missing(desired), "orders must recover after repeated refusal")
			up = requireConnectionReport[ConnectionRestored](t, m)
			assert.Equal(t, subscription.List{ws.subscriptions.Get(desired[0])}, up.Subscriptions, "only orders should be restored")
			assert.Empty(t, drainReports(m), "healthy feeds should remain unaffected")
		})
	})

	for _, tc := range []struct {
		name    string
		refresh bool
	}{
		{name: "lost socket"},
		{name: "static refresh removes a shared channel", refresh: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				url, dialer, _ := newConnectionCountingServer(t)
				m := newRetryTestManager(t, true, url, dialer)
				m.features.Subscribe, m.features.Unsubscribe = false, false
				m.trafficTimeout = time.Hour
				ws := m.connectionManager[0]
				peer := *ws.setup
				peer.MessageFilter = "private"
				require.NoError(t, m.SetupNewConnection(&peer), "the private route must be configured")
				desired := subscription.List{{Channel: "ticker"}, {Channel: "depth"}}
				ws.setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return desired.Clone(), nil }
				var attempts int
				ws.setup.Subscriber = func(_ context.Context, c Connection, subs subscription.List) error {
					attempts++
					switch attempts {
					case 1:
						return m.AddSuccessfulSubscriptions(c, subs...)
					case 2:
						return ErrSignatureTimeout
					case 3:
						return errSubscriptionRejected
					case 4:
						if err := m.AddSuccessfulSubscriptions(c, subs[0]); err != nil {
							return err
						}
					}
					return ErrSignatureTimeout
				}
				require.NoError(t, m.Connect(t.Context()), "the original feeds must connect")
				private, err := m.GetConnection("private")
				require.NoError(t, err, "the private connection must be available")
				desired = subscription.List{{Channel: "ticker"}, {Channel: "new"}}
				if tc.refresh {
					require.ErrorIs(t, m.FlushChannels(t.Context()), ErrSignatureTimeout, "the first replacement must time out")
				} else {
					original := m.snapshotManagedConnections(ws)
					require.Len(t, original, 1, "the feeds must initially share a socket")
					require.NoError(t, original[0].Shutdown(), "the original socket must close")
					m.ReadMessageErrors <- errConnectionFault
				}
				synctest.Wait()
				require.Equal(t, 2, attempts, "the first replacement must have been attempted")
				down := requireConnectionReport[ConnectionLost](t, m)
				if tc.refresh {
					require.ErrorIs(t, down.Err, ErrSignatureTimeout, "the failed refresh must explain the loss")
					assert.Len(t, down.Subscriptions, 1, "only the still-wanted feed should be reported lost")
				}
				assert.Empty(t, drainReports(m), "a successful dial alone should not report restoration")
				for range 4 {
					time.Sleep(m.connectionMonitorDelay)
					synctest.Wait()
				}
				assert.Equal(t, 4, attempts, "recovery should stop once only the new channel times out")
				ticker := ws.subscriptions.Get(desired[0])
				require.NotNil(t, ticker, "the ticker must return automatically")
				up := requireConnectionReport[ConnectionRestored](t, m)
				assert.Equal(t, subscription.List{ticker}, up.Subscriptions, "only the recovered ticker should be reported")
				assert.Empty(t, drainReports(m), "the outage should be reported once")
				assert.Nil(t, ws.subscriptions.Get(desired[1]), "the unconfirmed channel should stay absent")
				current, err := m.GetConnection("private")
				require.NoError(t, err, "the private route must remain available")
				assert.Same(t, private, current, "the private connection should survive the public retries")
			})
		})
	}

	t.Run("a sibling fails while preparing recovery", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			url, dialer, _ := newConnectionCountingServer(t)
			m := newRetryTestManager(t, true, url, dialer)
			m.trafficTimeout = time.Hour
			ws := m.connectionManager[0]
			ws.setup.MaxSubscriptions = 1
			desired := subscription.List{{Channel: "orders"}, {Channel: "balances"}, {Channel: "healthy"}}
			ws.setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return desired, nil }
			require.NoError(t, m.Connect(t.Context()), "all three sockets must connect")
			original := m.snapshotManagedConnections(ws)
			require.Len(t, original, 3, "each channel must have a separate socket")
			prepare := make(chan struct{})
			resume := sync.OnceFunc(func() { close(prepare) })
			t.Cleanup(resume)
			m.preConnect = func(context.Context) { <-prepare }
			require.NoError(t, original[0].Shutdown(), "the orders transport must close")
			m.ReadMessageErrors <- errConnectionFault
			synctest.Wait()
			first := requireConnectionReport[ConnectionLost](t, m)
			assert.Equal(t, desired[:1], first.Subscriptions, "the initial loss should identify orders")
			require.NoError(t, original[1].Shutdown(), "balances must lose its socket during preparation")
			m.ReadMessageErrors <- errConnectionFault
			resume()
			synctest.Wait()
			second := requireConnectionReport[ConnectionLost](t, m)
			assert.Equal(t, desired[1:2], second.Subscriptions, "the second loss should precede any restoration")
			up := requireConnectionReport[ConnectionRestored](t, m)
			assert.ElementsMatch(t, desired[:2], up.Subscriptions, "one recovery should report both lost channels")
			assert.Empty(t, drainReports(m), "the queued notification should not repeat the recovery")
			assert.Contains(t, m.snapshotManagedConnections(ws), original[2], "the healthy socket should retain its connection")
		})
	})

	for _, dynamic := range []bool{false, true} {
		t.Run(fmt.Sprintf("reconcile changed configuration with dynamic unsubscription %t", dynamic), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				url, dialer, _ := newConnectionCountingServer(t)
				m := newRetryTestManager(t, true, url, dialer)
				m.trafficTimeout = time.Hour
				m.features.Unsubscribe = dynamic
				ws := m.connectionManager[0]
				ws.setup.MaxSubscriptions = 1
				desired := subscription.List{{Channel: "orders"}, {Channel: "expired"}, {Channel: "healthy"}}
				var genErr error
				ws.setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return desired, genErr }
				ws.setup.Unsubscriber = func(_ context.Context, c Connection, subs subscription.List) error {
					return m.RemoveSubscriptions(c, subs...)
				}
				require.NoError(t, m.Connect(t.Context()), "the original subscriptions must connect")
				original := m.snapshotManagedConnections(ws)
				require.Len(t, original, 3, "each subscription must hold its own socket")
				m.m.Lock()
				dial := ws.setup.Connector
				ws.setup.Connector = func(context.Context, Connection) error { return errDastardlyReason }
				m.m.Unlock()
				require.NoError(t, original[0].Shutdown(), "orders must go offline")
				m.ReadMessageErrors <- errConnectionFault
				synctest.Wait()
				down := requireConnectionReport[ConnectionLost](t, m)
				require.Equal(t, desired[:1], down.Subscriptions, "only orders must be down")
				m.m.Lock()
				expired := desired[1]
				desired[1] = &subscription.Subscription{Channel: "balances"}
				genErr = errDastardlyReason
				m.m.Unlock()
				require.ErrorIs(t, m.FlushChannels(t.Context()), genErr, "the explicit flush must fail during the outage")
				require.NotNil(t, ws.subscriptions.Get(expired), "the refused flush must leave the old subscription intact")
				m.m.Lock()
				genErr, ws.setup.Connector = nil, dial
				m.m.Unlock()
				time.Sleep(m.connectionMonitorDelay)
				synctest.Wait()
				assert.ElementsMatch(t, desired, ws.subscriptions.List(), "repair should apply the full current configuration")
				assert.Nil(t, original[1].Subscriptions().Get(expired), "the retired channel should leave the connection store")
				assert.Contains(t, m.snapshotManagedConnections(ws), original[2], "the healthy socket should remain in service")
				up := requireConnectionReport[ConnectionRestored](t, m)
				assert.Equal(t, down.Subscriptions, up.Subscriptions, "the new and surviving channels should be excluded from restoration")
			})
		})
	}

	t.Run("a deferred subscription is retried while available feeds stay connected", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			url, dialer, _ := newConnectionCountingServer(t)
			m := newRetryTestManager(t, true, url, dialer)
			m.trafficTimeout = time.Hour
			ws := m.connectionManager[0]
			desired := subscription.List{{Channel: "available"}, {Channel: "deferred"}}
			var generations int
			ws.setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) {
				generations++
				if generations < 3 {
					return desired[:1], ErrSubscriptionDeferred
				}
				return desired, nil
			}
			require.ErrorIs(t, m.Connect(t.Context()), ErrSubscriptionPartial, "available subscriptions must be established on partial generation")
			original := m.snapshotManagedConnections(ws)
			require.Len(t, original, 1, "the available feed must have a socket")
			for range 3 {
				time.Sleep(m.connectionMonitorDelay)
				synctest.Wait()
			}
			assert.Equal(t, 3, generations, "the monitor should stop generating subscriptions once the missing feed is restored")
			assert.ElementsMatch(t, desired, ws.subscriptions.List(), "both feeds should be active")
			assert.Contains(t, m.snapshotManagedConnections(ws), original[0], "the available feed should keep its original socket")
		})
	})

	t.Run("refused batches leave one usable empty socket across repairs", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			url, dialer, open := newConnectionCountingServer(t)
			m := newRetryTestManager(t, true, url, dialer)
			m.trafficTimeout = time.Hour
			ws := m.connectionManager[0]
			ws.setup.MaxSubscriptions = 1
			ws.setup.ResponseMaxLimit = time.Hour
			ws.setup.MessageFilter = "orders"
			configured := subscription.List{{Channel: "refused"}, {Channel: "healthy"}, {Channel: "unreachable"}}
			var remainingDials, refusedAttempts int
			var accept, reachable bool
			ws.setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) {
				remainingDials = len(ws.subscriptions.Missing(configured))
				return configured, nil
			}
			ws.setup.Connector = func(ctx context.Context, conn Connection) error {
				remainingDials--
				if remainingDials == 0 && !reachable {
					return errDastardlyReason
				}
				return conn.Dial(ctx, dialer, nil, nil)
			}
			ws.setup.Subscriber = func(_ context.Context, conn Connection, subs subscription.List) error {
				if subs[0] == configured[0] {
					refusedAttempts++
					if !accept {
						return errSubscriptionRejected
					}
				}
				return m.AddSuccessfulSubscriptions(conn, subs...)
			}
			ws.setup.Handler = func(_ context.Context, conn Connection, data []byte) error {
				return conn.RequireMatchWithData("pending", data)
			}
			err := m.Connect(t.Context())
			require.ErrorIs(t, err, errSubscriptionRejected, "the first batch must be refused")
			require.ErrorIs(t, err, errDastardlyReason, "the last batch must fail to dial")
			original, err := m.GetConnection("orders")
			require.NoError(t, err, "the setup must be available for requests")
			require.Empty(t, original.Subscriptions().List(), "the first published route must be the refused socket")
			reply, err := original.MatchReturnResponses(t.Context(), "pending", 1)
			require.NoError(t, err, "the original socket must register the pending reply")

			for i := range 4 {
				if i == 2 {
					configured[0] = &subscription.Subscription{Channel: "changed"}
				}
				err := m.repairManagedConnections(t.Context(), true)
				require.ErrorIs(t, err, errSubscriptionRejected, "the refused or changed channel must be retried")
				require.ErrorIs(t, err, errDastardlyReason, "the unreachable batch must still be tried")
				synctest.Wait()
				require.Len(t, m.snapshotManagedConnections(ws), 2, "repairs must keep only the published empty socket and its healthy peer")
				assert.Equal(t, int64(2), open.Load(), "the venue should see no accumulated empty sockets")
			}
			accept = true
			require.ErrorIs(t, m.repairManagedConnections(t.Context(), true), errDastardlyReason, "only the dial failure must remain")
			require.NotNil(t, ws.subscriptions.Get(configured[0]), "the changed channel must be registered once accepted")
			assert.Equal(t, 6, refusedAttempts, "the refused batch should have been attempted on each repair")
			reachable = true
			require.NoError(t, m.repairManagedConnections(t.Context(), true), "the final batch must recover")
			require.NoError(t, original.SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("reply")), "the original socket must still receive replies")
			select {
			case result := <-reply:
				require.NoError(t, result.Err, "a pending reply must survive subsequent repairs")
				assert.Equal(t, [][]byte{[]byte("reply")}, result.Responses, "the original matcher should receive the reply")
			case <-time.After(time.Second):
				require.FailNow(t, "the original matcher must receive the reply before its deadline")
			}
		})
	})

	t.Run("replacement owns directly subscribed configured feed", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			url, dialer, _ := newConnectionCountingServer(t)
			m := newRetryTestManager(t, true, url, dialer)
			m.trafficTimeout = time.Hour
			ws := m.connectionManager[0]
			configured := subscription.List{{Channel: "original"}, {Channel: "extra"}}
			enabled := configured[:1]
			ws.setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return enabled, nil }
			require.NoError(t, m.Connect(t.Context()))
			conns := m.snapshotManagedConnections(ws)
			require.Len(t, conns, 1, "the setup must initially own one socket")
			initial, ok := conns[0].(*connection)
			require.True(t, ok, "the initial socket must be a managed connection")
			require.NoError(t, m.SubscribeToChannels(t.Context(), initial, configured[1:]))
			enabled = configured
			require.NoError(t, initial.Connection.Close())
			synctest.Wait()
			replacement := m.snapshotManagedConnections(ws)
			require.Len(t, replacement, 1)
			require.NotSame(t, initial, replacement[0])
			require.NotNil(t, replacement[0].Subscriptions().Get(configured[1]), "replacement must own the directly subscribed configured feed")
		})
	})
	t.Run("a second batch loss is observable during failed redial", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			url, dialer, _ := newConnectionCountingServer(t)
			m := newRetryTestManager(t, true, url, dialer)
			m.trafficTimeout = time.Hour
			m.MaxSubscriptionsPerConnection = 1
			ws := m.connectionManager[0]
			subs := subscription.List{{Channel: "first"}, {Channel: "second"}, {Channel: "healthy"}}
			ws.setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return subs, nil }
			require.NoError(t, m.Connect(t.Context()))
			conns := m.snapshotManagedConnections(ws)
			require.Len(t, conns, 3)
			ws.setup.Connector = func(context.Context, Connection) error { return errDastardlyReason }
			started := time.Now()
			for _, idx := range []int{0, 1} {
				socket, ok := conns[idx].(*connection)
				require.True(t, ok, "the test must have a managed socket")
				require.NoError(t, socket.Connection.Close())
				synctest.Wait()
				reports := drainReports(m)
				require.Len(t, reports, 1, "each newly lost batch must reach DataHandler")
				lost, ok := reports[0].(ConnectionLost)
				require.True(t, ok, "the report must identify the lost subscriptions")
				require.Equal(t, subs[idx:idx+1], lost.Subscriptions)
				assert.Equal(t, started, ws.downSince, "downtime should start at the first batch loss")
				time.Sleep(time.Millisecond)
			}
		})
	})

	t.Run("failed batch and later read fault preserve sibling sockets", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			url, dialer, _ := newConnectionCountingServer(t)
			m := newRetryTestManager(t, true, url, dialer)
			m.MaxSubscriptionsPerConnection = 1
			m.trafficTimeout = time.Hour
			ws := m.connectionManager[0]
			configured := subscription.List{{Channel: "first"}, {Channel: "second"}, {Channel: "third"}}
			ws.setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) {
				return configured, nil
			}
			var attempts atomic.Int64
			ws.setup.Connector = func(ctx context.Context, conn Connection) error {
				if attempts.Add(1) == 2 {
					return errDastardlyReason
				}
				return conn.Dial(ctx, dialer, nil, nil)
			}

			require.ErrorIs(t, m.Connect(t.Context()), errDastardlyReason, "Connect must report the failed batch")
			initial := m.snapshotManagedConnections(ws)
			require.Len(t, initial, 2, "both healthy batches must connect")
			require.True(t, m.IsConnected(), "the manager must stay connected")
			time.Sleep(m.connectionMonitorDelay)
			synctest.Wait()
			restored := m.snapshotManagedConnections(ws)
			require.Len(t, restored, 3, "the monitor must restore the missing batch")
			require.Equal(t, int64(4), attempts.Load(), "only the missing batch must be dialled again")
			require.Same(t, initial[0], restored[0], "the first socket must survive")
			require.Same(t, initial[1], restored[1], "the third socket must survive")

			// Closing the transport under the reader exercises the real fault notification.
			conn, ok := restored[0].(*connection)
			require.True(t, ok, "the first batch must use a managed connection")
			require.NoError(t, conn.Connection.Close(), "transport close must succeed")
			synctest.Wait()
			current := m.snapshotManagedConnections(ws)
			require.Len(t, current, 3, "the lost socket must be replaced")
			assert.Equal(t, int64(5), attempts.Load(), "a read fault should redial just its socket")
			assert.Same(t, restored[1], current[0], "the third batch should keep its connection")
			assert.Same(t, restored[2], current[1], "the second batch should keep its connection")
			assert.NotNil(t, current[2].Subscriptions().Get(&subscription.Subscription{Channel: "first"}), "the replacement should own the lost subscription")

			loss := requireConnectionReport[ConnectionLost](t, m)
			require.Len(t, loss.Subscriptions, 1, "the outage must identify only the affected batch")
			assert.Same(t, configured[0], loss.Subscriptions[0], "the outage should carry the lost subscription")
			assert.ErrorIs(t, loss.Err, errConnectionFault, "the report should retain the connection fault")
			up := requireConnectionReport[ConnectionRestored](t, m)
			assert.Equal(t, loss.Subscriptions, up.Subscriptions, "restoration should name only the recovered batch")

			m.ReadMessageErrors <- errConnectionFault
			synctest.Wait()
			assert.Equal(t, int64(5), attempts.Load(), "a late fault should leave the replacements alone")

			// Shutdown marks these sockets disconnected without sending read errors, as when the notification buffer is full.
			require.NoError(t, current[0].Shutdown(), "the third batch must close")
			require.NoError(t, current[1].Shutdown(), "the second batch must close")
			time.Sleep(m.connectionMonitorDelay)
			synctest.Wait()
			recovered := m.snapshotManagedConnections(ws)
			require.Len(t, recovered, 3, "the monitor must restore both sockets without notifications")
			assert.Same(t, current[2], recovered[0], "the active batch should survive both losses")
			assert.Equal(t, int64(7), attempts.Load(), "only the two lost sockets should be redialled")
		})
	})

	t.Run("traffic on a sibling batch does not mask a stalled socket", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			url, dialer, _ := newConnectionCountingServer(t)
			m := newRetryTestManager(t, true, url, dialer)
			m.MaxSubscriptionsPerConnection = 1
			m.connectionMonitorDelay = 100 * time.Millisecond
			ws := m.connectionManager[0]
			ws.setup.PeerHeartbeatInterval = m.trafficTimeout / 2
			subscriptions := subscription.List{{Channel: "active"}, {Channel: "silent"}}
			ws.setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return subscriptions, nil }
			m.invalidateOrderbooksOnShutdown = true
			active, silent := currency.NewBTCUSD(), currency.NewBTCUSDT()
			ws.setup.Handler = func(ctx context.Context, _ Connection, data []byte) error {
				pair := active
				if string(data) == "silent" {
					pair = silent
				}
				return m.Orderbook.LoadSnapshot(ctx, &orderbook.Book{Exchange: t.Name(), Pair: pair, Asset: asset.Spot, LastUpdated: time.Now(), Bids: orderbook.Levels{{Price: 1, Amount: 1}}})
			}
			require.NoError(t, m.Connect(t.Context()), "both batches must connect")
			original := m.snapshotManagedConnections(ws)
			require.Len(t, original, 2, "the setup must own two sockets")
			require.NoError(t, original[1].SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("silent")), "the silent socket must send its initial book")
			require.Eventually(t, func() bool {
				_, err := m.Orderbook.GetOrderbook(silent, asset.Spot)
				return err == nil
			}, m.trafficTimeout, time.Millisecond, "the silent book must be available before the missed heartbeat")
			for range 24 {
				require.NoError(t, original[0].SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("echo")), "the healthy socket must continue to carry traffic")
				time.Sleep(m.trafficTimeout / 4)
				synctest.Wait()
				conns := m.snapshotManagedConnections(ws)
				if len(conns) == 2 && conns[1] != original[1] {
					break
				}
			}
			restored := m.snapshotManagedConnections(ws)
			require.Len(t, restored, 2, "both batches must have a socket after recovery")
			assert.Same(t, original[0], restored[0], "the active sibling should keep its original socket")
			assert.NotSame(t, original[1], restored[1], "the silent sibling should have a replacement socket")
			assert.Same(t, subscriptions[0], original[0].Subscriptions().Get(subscriptions[0]), "the healthy socket should retain its subscription")
			assert.Same(t, subscriptions[1], restored[1].Subscriptions().Get(subscriptions[1]), "the replacement should own the lost subscription")
			_, err := m.Orderbook.GetOrderbook(silent, asset.Spot)
			assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the replacement should await a fresh snapshot")
			_, err = m.Orderbook.GetOrderbook(active, asset.Spot)
			assert.NoError(t, err, "the active socket's book should remain valid")
			assert.Empty(t, original[1].Subscriptions().List(), "the retired socket should release its subscription")
		})
	})

	for _, tc := range []struct {
		name  string
		frame int
	}{
		{name: "server ping", frame: gws.PingMessage},
		{name: "server pong", frame: gws.PongMessage},
	} {
		t.Run(tc.name+" keeps an otherwise quiet socket alive", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				mock, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(_ testing.TB, msg []byte, peer *gws.Conn) error {
					return peer.WriteControl(tc.frame, msg, time.Now().Add(time.Second))
				}))
				m := newRetryTestManager(t, true, "ws"+mock.URL[len("http"):]+"/ws", dialer)
				m.connectionManager[0].setup.PeerHeartbeatInterval = m.trafficTimeout / 2
				require.NoError(t, m.Connect(t.Context()), "the managed socket must connect")
				ws := m.connectionManager[0]
				conns := m.snapshotManagedConnections(ws)
				require.Len(t, conns, 1, "one socket must be available")
				for range 20 {
					require.NoError(t, conns[0].SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("probe")), "the socket must still accept writes")
					time.Sleep(m.trafficTimeout / 4)
					synctest.Wait()
				}
				current := m.snapshotManagedConnections(ws)
				require.Len(t, current, 1, "one socket must still be available")
				assert.Same(t, conns[0], current[0], "control traffic should keep the original socket alive")
			})
		})
	}

	for _, tc := range []struct {
		name        string
		requestOnly bool
		oneWayProbe bool
	}{
		{name: "request-only socket", requestOnly: true},
		{name: "quiet subscribed stream"},
		{name: "one-way application keepalive", oneWayProbe: true},
	} {
		t.Run(tc.name+" tolerates silence and recovers a read fault", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				srv, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(testing.TB, []byte, *gws.Conn) error { return nil }))
				m := newRetryTestManager(t, true, "ws"+srv.URL[len("http"):], dialer)
				ws := m.connectionManager[0]
				ws.setup.SubscriptionsNotRequired = tc.requestOnly
				if tc.oneWayProbe {
					dial := ws.setup.Connector
					ws.setup.Connector = func(ctx context.Context, c Connection) error {
						if err := dial(ctx, c); err != nil {
							return err
						}
						c.SetupPingHandler(request.Unset, PingHandler{Delay: m.trafficTimeout / 2, MessageType: gws.TextMessage, Message: []byte("keepalive")})
						return nil
					}
				}
				require.NoError(t, m.Connect(t.Context()), "the quiet route must connect")
				conns := m.snapshotManagedConnections(ws)
				require.Len(t, conns, 1, "one socket must be available")
				time.Sleep(5*m.trafficTimeout + m.connectionMonitorDelay)
				synctest.Wait()
				current := m.snapshotManagedConnections(ws)
				require.Len(t, current, 1, "the route must remain connected")
				require.Same(t, conns[0], current[0], "absence of events must leave the original socket connected")
				conn, ok := conns[0].(*connection)
				require.True(t, ok, "the route must have a managed connection")
				require.NoError(t, conn.Connection.Close(), "closing the transport must wake the reader")
				synctest.Wait()
				current = m.snapshotManagedConnections(ws)
				require.Len(t, current, 1, "the lost socket must be replaced")
				assert.NotSame(t, conns[0], current[0], "allowing idle traffic should preserve read fault recovery")
			})
		})
	}

	t.Run("request-only socket waits for its heartbeat then detects missing replies", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var silent atomic.Bool
			var unanswered atomic.Int64
			mock, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(_ testing.TB, _ []byte, peer *gws.Conn) error {
				if silent.Load() {
					unanswered.Add(1)
					return nil
				}
				return peer.WriteMessage(gws.TextMessage, []byte("pong"))
			}))
			m := newRetryTestManager(t, true, "ws"+mock.URL[len("http"):]+"/ws", dialer)
			ws := m.connectionManager[0]
			ws.setup.SubscriptionsNotRequired = true
			interval := 3 * m.trafficTimeout
			dial := ws.setup.Connector
			ws.setup.Connector = func(ctx context.Context, c Connection) error {
				if err := dial(ctx, c); err != nil {
					return err
				}
				c.SetupPingHandler(request.Unset, PingHandler{ExpectsResponse: true, Delay: interval, MessageType: gws.TextMessage, Message: []byte("ping")})
				return nil
			}
			require.NoError(t, m.Connect(t.Context()), "the request route must connect")
			conns := m.snapshotManagedConnections(ws)
			require.Len(t, conns, 1, "one request socket must be available")
			time.Sleep(5*interval + m.trafficTimeout/2)
			synctest.Wait()
			current := m.snapshotManagedConnections(ws)
			require.Len(t, current, 1, "the route must remain connected between pongs")
			require.Same(t, conns[0], current[0], "the socket must tolerate a heartbeat interval longer than the traffic timeout")
			silent.Store(true)
			time.Sleep(5*interval + m.connectionMonitorDelay)
			synctest.Wait()
			current = m.snapshotManagedConnections(ws)
			require.Len(t, current, 1, "the request route must recover")
			assert.Positive(t, unanswered.Load(), "the peer should have received probes while withholding replies")
			assert.NotSame(t, conns[0], current[0], "successful outbound probes should not mask missing replies")
		})
	})
}

func TestConnectRetriesFailedInitialConnection(t *testing.T) {
	t.Parallel()

	testRetry := func(t *testing.T, multiConnection bool) {
		t.Helper()
		synctest.Test(t, func(t *testing.T) {
			var upgradeAttempts atomic.Int64
			mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if upgradeAttempts.Add(1) == 1 {
					http.Error(w, "unavailable", http.StatusServiceUnavailable)
					return
				}
				mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
			}))
			ws := newRetryTestManager(t, multiConnection, "ws"+mock.URL[len("http"):]+"/ws", dialer)

			require.ErrorIs(t, ws.Connect(t.Context()), gws.ErrBadHandshake, "Connect must error while the server is unavailable")
			time.Sleep(ws.connectionMonitorDelay)
			synctest.Wait()
			assert.True(t, ws.IsConnected(), "IsConnected should return true once the server is available, without another Connect call")
			assert.Equal(t, int64(2), upgradeAttempts.Load(), "server should see exactly one retry")
		})
	}

	t.Run("single connection", func(t *testing.T) {
		t.Parallel()
		testRetry(t, false)
	})
	t.Run("multi connection", func(t *testing.T) {
		t.Parallel()
		testRetry(t, true)
	})
}

func TestConnectShutsDownConnectionCompletedAfterDisable(t *testing.T) {
	t.Parallel()

	testDisable := func(t *testing.T, multiConnection bool) {
		t.Helper()
		synctest.Test(t, func(t *testing.T) {
			mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
			}))
			ws := newRetryTestManager(t, multiConnection, "ws"+mock.URL[len("http"):]+"/ws", dialer)
			ws.trafficTimeout = time.Hour // Stops the traffic monitor closing the idle connection on its own
			// Mirrors a slow login that outlasts the connection monitor's first check
			if multiConnection {
				setup := ws.connectionManager[0].setup
				connector := setup.Connector
				setup.Connector = func(ctx context.Context, conn Connection) error {
					time.Sleep(ws.connectionMonitorDelay * 3 / 2)
					return connector(ctx, conn)
				}
			} else {
				connector := ws.connector
				ws.connector = func() error {
					time.Sleep(ws.connectionMonitorDelay * 3 / 2)
					return connector()
				}
			}

			go func() {
				time.Sleep(ws.connectionMonitorDelay / 2)
				assert.NoError(t, ws.Disable(), "Disable should not error")
			}()
			require.NoError(t, ws.Connect(t.Context()), "Connect must not error")
			time.Sleep(2 * ws.connectionMonitorDelay)
			synctest.Wait()
			assert.False(t, ws.IsConnected(), "IsConnected should return false once the monitor sees the websocket was disabled while connecting")
		})
	}

	t.Run("single connection", func(t *testing.T) {
		t.Parallel()
		testDisable(t, false)
	})
	t.Run("multi connection", func(t *testing.T) {
		t.Parallel()
		testDisable(t, true)
	})
}

func TestConnectRetriesStopWhenDisabled(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var upgradeAttempts atomic.Int64
		mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			upgradeAttempts.Add(1)
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}))
		ws := newRetryTestManager(t, false, "ws"+mock.URL[len("http"):]+"/ws", dialer)

		require.ErrorIs(t, ws.Connect(t.Context()), gws.ErrBadHandshake, "Connect must error while the server is unavailable")
		time.Sleep(2 * ws.connectionMonitorDelay)
		synctest.Wait()
		require.Equal(t, int64(3), upgradeAttempts.Load(), "connection monitor must retry once per delay")

		require.NoError(t, ws.Disable(), "Disable must not error")
		time.Sleep(3 * ws.connectionMonitorDelay)
		synctest.Wait()
		assert.Equal(t, int64(3), upgradeAttempts.Load(), "connection monitor should not retry once disabled")
		assert.False(t, ws.connectionMonitorRunning.Load(), "connection monitor should exit once disabled")
	})
}

func TestConnectRetriesReleaseConnectionsWhenConnectorFails(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		wsURL, dialer, openConnections := newConnectionCountingServer(t)
		ws := newRetryTestManager(t, false, wsURL, dialer)
		var attempts atomic.Int64
		connect := ws.connector
		// Mirrors an exchange whose login keeps failing after the socket and its reader are running
		ws.connector = func() error {
			attempts.Add(1)
			if err := connect(); err != nil {
				return err
			}
			return errDastardlyReason
		}

		require.ErrorIs(t, ws.Connect(t.Context()), errDastardlyReason, "Connect must return the connector error")
		time.Sleep(5*ws.connectionMonitorDelay + ws.connectionMonitorDelay/2)
		synctest.Wait()
		assert.Equal(t, int64(6), attempts.Load(), "connection monitor should retry once per delay")
		assert.Zero(t, openConnections.Load(), "server should see every failed attempt's socket closed")
		assert.False(t, ws.IsConnected(), "IsConnected should return false while the connector keeps failing")
	})
}

func TestTrackConnection(t *testing.T) {
	t.Parallel()

	mgr := NewManager()
	conn := &connection{}
	first := &websocket{}
	second := &websocket{}

	mgr.trackConnection(conn, first)
	mgr.trackConnection(conn, first)

	require.Len(t, mgr.connections, 1, "manager connection association must stay deduplicated")
	require.Len(t, first.connections, 1, "websocket connection list must not append duplicates")
	assert.Same(t, first, mgr.connections[conn], "manager connection association should stay with the original websocket")
	assert.Same(t, conn, first.connections[0], "websocket should retain the tracked connection")

	assert.PanicsWithValue(t,
		"trackConnection called with connection already associated with a different websocket",
		func() { mgr.trackConnection(conn, second) },
		"trackConnection should panic when the same connection is associated with a different websocket")
	assert.Same(t, first, mgr.connections[conn], "manager connection association should remain unchanged after panic")
	require.Len(t, first.connections, 1, "original websocket must retain the tracked connection after panic")
	assert.Same(t, conn, first.connections[0], "original websocket should still retain the tracked connection")
	assert.Empty(t, second.connections, "new websocket should not gain the tracked connection after panic")
}

func TestSetSubscriptionsNotRequired(t *testing.T) {
	t.Parallel()

	singleConn := NewManager()
	singleConn.GenerateSubs = func(context.Context) (subscription.List, error) {
		return subscription.List{{Channel: "single"}}, nil
	}

	singleConn.SetSubscriptionsNotRequired()

	subs, err := singleConn.GenerateSubs(t.Context())
	require.NoError(t, err, "GenerateSubs must not error after subscriptions are disabled")
	assert.Empty(t, subs, "GenerateSubs should return no subscriptions after subscriptions are disabled")

	multiConn := NewManager()
	multiConn.useMultiConnectionManagement = true
	multiConn.connectionManager = []*websocket{
		{setup: nil},
		{setup: &ConnectionSetup{}},
		{setup: &ConnectionSetup{SubscriptionsNotRequired: true}},
	}

	multiConn.SetSubscriptionsNotRequired()

	for i := range multiConn.connectionManager {
		require.NotNil(t,
			multiConn.connectionManager[i].setup,
			"connection setup must be initialised when missing")
		assert.True(t,
			multiConn.connectionManager[i].setup.SubscriptionsNotRequired,
			"connection setup should not require subscriptions after override")
	}
}

func TestSetAllConnectionURLs(t *testing.T) {
	t.Parallel()

	singleConn := NewManager()
	singleConn.Conn = &connection{URL: "ws://old-public.example.com"}
	singleConn.AuthConn = &connection{URL: "ws://old-auth.example.com"}

	err := singleConn.SetAllConnectionURLs("ws://mock.example.com/ws")
	require.NoError(t, err, "SetAllConnectionURLs must not error for single-connection managers")
	assert.Equal(t, "ws://mock.example.com/ws", singleConn.runningURL, "runningURL should be updated for single-connection managers")
	assert.Equal(t, "ws://mock.example.com/ws", singleConn.runningURLAuth, "runningURLAuth should be updated for single-connection managers")
	assert.Equal(t, "ws://mock.example.com/ws", singleConn.Conn.GetURL(), "Conn URL should be updated for single-connection managers")
	assert.Equal(t, "ws://mock.example.com/ws", singleConn.AuthConn.GetURL(), "AuthConn URL should be updated for single-connection managers")

	multiConn := NewManager()
	multiConn.useMultiConnectionManagement = true
	multiConn.connectionManager = []*websocket{
		{setup: nil},
		{setup: &ConnectionSetup{URL: "ws://first.example.com"}},
		{setup: &ConnectionSetup{URL: "ws://second.example.com"}, connections: []Connection{&connection{URL: "ws://live.example.com"}}},
	}

	err = multiConn.SetAllConnectionURLs("ws://mock.example.com/ws")
	require.NoError(t, err, "SetAllConnectionURLs must not error for multi-connection managers")

	for i := range multiConn.connectionManager {
		require.NotNil(t,
			multiConn.connectionManager[i].setup,
			"connection setup must be initialised when missing")
		assert.Equal(t,
			"ws://mock.example.com/ws",
			multiConn.connectionManager[i].setup.URL,
			"connection setup URL should be updated for each multi-connection setup")
	}
	assert.Equal(t,
		"ws://live.example.com",
		multiConn.connectionManager[2].connections[0].GetURL(),
		"existing live connection URL should not be mutated by the pre-connect helper")
}

func TestSetAllConnectionURLsErrorsAfterConnect(t *testing.T) {
	t.Parallel()

	ws := NewManager()

	err := ws.SetAllConnectionURLs("ws://mock.example.com/ws")
	require.NoError(t, err, "SetAllConnectionURLs must allow pre-connect configuration")

	ws.setState(connectingState)
	err = ws.SetAllConnectionURLs("ws://mock.example.com/ws")
	require.ErrorIs(t, err, errAlreadyReconnecting, "SetAllConnectionURLs must error once Connect has started")
	require.ErrorContains(t, err, "SetAllConnectionURLs must be called before Connect")

	ws.setState(connectedState)
	err = ws.SetAllConnectionURLs("ws://mock.example.com/ws")
	require.ErrorIs(t, err, errAlreadyConnected, "SetAllConnectionURLs must error after connect")
	require.ErrorContains(t, err, "SetAllConnectionURLs must be called before Connect")
}

func TestManager(t *testing.T) {
	t.Parallel()

	ws := NewManager()

	err := ws.SetProxyAddress(t.Context(), "garbagio")
	assert.ErrorIs(t, err, errInvalidProxyAddress, "SetProxyAddress should error correctly")

	ws.setEnabled(true)
	defaultSetup := newDefaultSetup()
	err = ws.Setup(defaultSetup) // Sets to enabled again
	require.NoError(t, err, "Setup may not error")

	err = ws.Setup(defaultSetup)
	assert.ErrorIs(t, err, errWebsocketAlreadyInitialised, "Setup should error correctly if called twice")

	assert.Equal(t, "GTX", ws.GetName(), "GetName should return correctly")
	assert.True(t, ws.IsEnabled(), "Websocket should be enabled by Setup")

	ws.setEnabled(false)
	assert.False(t, ws.IsEnabled(), "Websocket should be disabled by setEnabled(false)")

	ws.setEnabled(true)
	assert.True(t, ws.IsEnabled(), "Websocket should be enabled by setEnabled(true)")

	err = ws.SetProxyAddress(t.Context(), "https://192.168.0.1:1337")
	assert.NoError(t, err, "SetProxyAddress should not error when not yet connected")

	ws.setState(connectedState)

	ws.connector = func() error { return errDastardlyReason }
	err = ws.SetProxyAddress(t.Context(), "https://192.168.0.1:1336")
	assert.ErrorIs(t, err, errDastardlyReason, "SetProxyAddress should call Connect and error from there")

	err = ws.SetProxyAddress(t.Context(), "https://192.168.0.1:1336")
	assert.ErrorIs(t, err, errSameProxyAddress, "SetProxyAddress should error correctly")

	// removing proxy
	assert.NoError(t, ws.SetProxyAddress(t.Context(), ""))

	ws.setEnabled(true)
	// reinstate proxy
	err = ws.SetProxyAddress(t.Context(), "http://localhost:1337")
	assert.NoError(t, err, "SetProxyAddress should not error")
	assert.Equal(t, "http://localhost:1337", ws.GetProxyAddress(), "GetProxyAddress should return correctly")
	assert.Equal(t, "wss://testRunningURL", ws.GetWebsocketURL(), "GetWebsocketURL should return correctly")
	assert.Equal(t, testTrafficTimeout, ws.trafficTimeout, "trafficTimeout should default correctly")

	assert.ErrorIs(t, ws.Shutdown(), ErrNotConnected)
	ws.setState(connectedState)
	assert.NoError(t, ws.Shutdown())

	ws.connector = func() error { return nil }

	require.ErrorIs(t, ws.Connect(t.Context()), ErrSubscriptionsNotAdded)
	require.NoError(t, ws.Shutdown())

	ws.Subscriber = func(subs subscription.List) error {
		for _, sub := range subs {
			if err := ws.subscriptions.Add(sub); err != nil {
				return err
			}
		}
		return nil
	}
	assert.NoError(t, ws.Connect(t.Context()), "Connect should not error")

	ws.defaultURL = "ws://demos.kaazing.com/echo"
	ws.defaultURLAuth = "ws://demos.kaazing.com/echo"

	err = ws.SetWebsocketURL("", false, false)
	assert.NoError(t, err, "SetWebsocketURL should not error")

	err = ws.SetWebsocketURL("ws://demos.kaazing.com/echo", false, false)
	assert.NoError(t, err, "SetWebsocketURL should not error")

	err = ws.SetWebsocketURL("", true, false)
	assert.NoError(t, err, "SetWebsocketURL should not error")

	err = ws.SetWebsocketURL("ws://demos.kaazing.com/echo", true, false)
	assert.NoError(t, err, "SetWebsocketURL should not error")

	err = ws.SetWebsocketURL("ws://demos.kaazing.com/echo", true, true)
	assert.NoError(t, err, "SetWebsocketURL should not error on reconnect")

	// -- initiate the reconnect which is usually handled by connection monitor
	err = ws.Connect(t.Context())
	assert.NoError(t, err, "ReConnect called manually should not error")

	err = ws.Connect(t.Context())
	assert.ErrorIs(t, err, errAlreadyConnected, "ReConnect should error when already connected")

	err = ws.Shutdown()
	assert.NoError(t, err, "Shutdown should not error")
	ws.Wg.Wait()

	ws.useMultiConnectionManagement = true

	ws.connectionManager = []*websocket{{setup: &ConnectionSetup{URL: "ws://demos.kaazing.com/echo"}, connections: []Connection{&connection{subscriptions: subscription.NewStore()}}}}
	err = ws.SetProxyAddress(t.Context(), "https://192.168.0.1:1337")
	require.NoError(t, err)
}

// TestSetCanUseAuthenticatedEndpoints logic test
func TestSetCanUseAuthenticatedEndpoints(t *testing.T) {
	t.Parallel()
	ws := NewManager()
	assert.False(t, ws.CanUseAuthenticatedEndpoints(), "CanUseAuthenticatedEndpoints should return false")
	ws.SetCanUseAuthenticatedEndpoints(true)
	assert.True(t, ws.CanUseAuthenticatedEndpoints(), "CanUseAuthenticatedEndpoints should return true")
}

// TestDial logic test
func TestDial(t *testing.T) {
	t.Parallel()

	t.Run("invalid proxy address", func(t *testing.T) {
		t.Parallel()
		wc := connection{ExchangeName: "test", ProxyURL: "http://user:pass/word@localhost:1337"}
		err := wc.Dial(t.Context(), new(gws.Dialer), http.Header{}, nil)
		require.ErrorIs(t, err, errInvalidProxyAddress, "Dial must refuse an invalid proxy address")
		assert.ErrorIs(t, err, common.ErrInvalidURL, "the error should wrap ErrInvalidURL")
		assert.EqualError(t, err, "test websocket connection: "+errInvalidProxyAddress.Error(), "the error should say what an address needs")
	})

	mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler) }))

	testCases := []testStruct{
		{
			WC: connection{
				ExchangeName:     "test1",
				Verbose:          true,
				URL:              "ws" + mock.URL[len("http"):] + "/ws",
				RateLimit:        request.NewWeightedRateLimitByDuration(10 * time.Millisecond),
				ResponseMaxLimit: 7000000000,
			},
		},
		{
			Error: errors.New(" Error: malformed ws or wss URL"),
			WC: connection{
				ExchangeName:     "test2",
				Verbose:          true,
				URL:              "",
				ResponseMaxLimit: 7000000000,
			},
		},
		{
			WC: connection{
				ExchangeName:     "test3",
				Verbose:          true,
				URL:              "ws" + mock.URL[len("http"):] + "/ws",
				ProxyURL:         proxyURL,
				ResponseMaxLimit: 7000000000,
			},
		},
	}
	// Mock server rejects parallel connections
	for i := range testCases {
		if testCases[i].WC.ProxyURL != "" && !useProxyTests {
			t.Log("Proxy testing not enabled, skipping")
			continue
		}
		err := testCases[i].WC.Dial(t.Context(), dialer, http.Header{}, nil)
		if err != nil {
			if testCases[i].Error != nil && strings.Contains(err.Error(), testCases[i].Error.Error()) {
				return
			}
			t.Fatal(err)
		}
		shutdownOnCleanup(t, &testCases[i].WC)
	}
}

func TestSetProxyAddress(t *testing.T) {
	// Not parallel: the log hook and log config are process-wide; cleanup removes the hook and disables logging.
	conns := []*connection{{}, {}, {}}
	ws := NewManager()
	ws.exchangeName, ws.Conn, ws.AuthConn = "proxied", conns[0], conns[1]
	ws.connectionManager = []*websocket{{connections: []Connection{conns[2]}}}
	const (
		set     = "proxied websocket: setting websocket proxy: http://localhost:1337"
		same    = "proxied websocket: cannot set proxy address to the same address 'http://localhost:1337'"
		invalid = "proxied websocket: cannot set proxy address: it must be a URL with a scheme and host; special characters such as /, ? and # in its user and password must be escaped, and so must any @ after its host"
	)
	var inUse string
	for _, tc := range []struct {
		address string
		logged  string // empty for an address that must be refused
	}{
		{address: "", logged: "proxied websocket: removing websocket proxy"},
		{address: "http://user:pass/word@localhost:1337"},
		{address: "http://user:password@localhost:1337", logged: set},
		{address: "http://user:pass@word@localhost:1337", logged: set},
		{address: "http://localhost:1337/", logged: set},
		{address: "http://localhost:1337#fragment", logged: set},
		{address: "http://user:pass%2Fword@localhost:1337/a%40b?c=%40#d%40e", logged: set},
		{address: ":invalid"},
		{address: "localhost"},
		{address: "localhost:1337"},
		{address: "//localhost:1337"},
		{address: "http://localhost:1337 "},
		{address: "http://user:pass%word@localhost:1337"},
		{address: "http://user:pass/word@localhost:1337"},
		{address: "http://user:1234/word@localhost:1337"},
		{address: "http://user:1234?word@localhost:1337"},
		{address: "http://user:1234#word@localhost:1337"},
		{address: "http://user:password@localhost:1337/a@b"},
		{address: "", logged: "proxied websocket: removing websocket proxy"},
	} {
		t.Run(fmt.Sprintf("address %q", tc.address), func(t *testing.T) {
			logged := logtest.Capture(t)
			var lines []logtest.Line
			err := ws.SetProxyAddress(t.Context(), tc.address)
			if tc.logged == "" {
				require.ErrorIs(t, err, errInvalidProxyAddress, "SetProxyAddress must refuse an invalid URL")
				assert.ErrorIs(t, err, common.ErrInvalidURL, "the error should wrap ErrInvalidURL")
				assert.EqualError(t, err, invalid, "the error should say what an address needs")
			} else {
				require.NoError(t, err, "SetProxyAddress must accept the address")
				lines = []logtest.Line{{Header: "[DEBUG]", SubLogger: "EXCHANGE", Message: tc.logged}}
				inUse = tc.address
			}
			if inUse != "" {
				err = ws.SetProxyAddress(t.Context(), inUse)
				require.ErrorIs(t, err, errSameProxyAddress, "SetProxyAddress must refuse the address in use")
				assert.EqualError(t, err, same, "the error should name the proxy's origin")
			}
			assert.Equal(t, lines, logged(), "only an accepted address should be logged, by its origin")
			assert.Equal(t, inUse, ws.GetProxyAddress(), "the manager should keep the whole address in use")
			for _, conn := range conns {
				assert.Equal(t, inUse, conn.ProxyURL, "each connection should use the whole address")
			}
		})
	}

	t.Run("removal from a connected manager", func(t *testing.T) {
		ws := NewManager()
		ws.proxyAddr = "http://localhost:1337"
		ws.setEnabled(true)
		ws.setState(connectedState)
		assert.ErrorIs(t, ws.SetProxyAddress(t.Context(), ""), errNoConnectFunc, "SetProxyAddress should shut down and try to reconnect, which fails without a connector")
	})
}

// TestSendMessage logic test
func TestSendMessage(t *testing.T) {
	t.Parallel()

	mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler) }))

	testCases := []testStruct{
		{
			WC: connection{
				ExchangeName:     "test1",
				Verbose:          true,
				URL:              "ws" + mock.URL[len("http"):] + "/ws",
				RateLimit:        request.NewWeightedRateLimitByDuration(10 * time.Millisecond),
				ResponseMaxLimit: 7000000000,
			},
		},
		{
			Error: errors.New(" Error: malformed ws or wss URL"),
			WC: connection{
				ExchangeName:     "test2",
				Verbose:          true,
				URL:              "",
				ResponseMaxLimit: 7000000000,
			},
		},
		{
			WC: connection{
				ExchangeName:     "test3",
				Verbose:          true,
				URL:              "ws" + mock.URL[len("http"):] + "/ws",
				ProxyURL:         proxyURL,
				ResponseMaxLimit: 7000000000,
			},
		},
	}
	// Mock server rejects parallel connections
	for x := range testCases {
		if testCases[x].WC.ProxyURL != "" && !useProxyTests {
			t.Log("Proxy testing not enabled, skipping")
			continue
		}
		err := testCases[x].WC.Dial(t.Context(), dialer, http.Header{}, nil)
		if err != nil {
			if testCases[x].Error != nil && strings.Contains(err.Error(), testCases[x].Error.Error()) {
				return
			}
			t.Fatal(err)
		}
		shutdownOnCleanup(t, &testCases[x].WC)
		err = testCases[x].WC.SendJSONMessage(t.Context(), request.Unset, Ping)
		require.NoError(t, err)
		err = testCases[x].WC.SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte(Ping))
		require.NoError(t, err)
	}
}

func TestSendMessageReturnResponse(t *testing.T) {
	t.Parallel()

	mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler) }))

	wc := &connection{
		Verbose:          true,
		URL:              "ws" + mock.URL[len("http"):] + "/ws",
		ResponseMaxLimit: time.Second * 5,
		Match:            NewMatch(),
	}
	if wc.ProxyURL != "" && !useProxyTests {
		t.Skip("Proxy testing not enabled, skipping")
	}

	err := wc.Dial(t.Context(), dialer, http.Header{}, nil)
	if err != nil {
		t.Fatal(err)
	}

	readUntilShutdown(t, wc)

	req := testRequest{
		Event: "subscribe",
		Pairs: []string{currency.NewPairWithDelimiter("XBT", "USD", "/").String()},
		Subscription: testRequestData{
			Name: "ticker",
		},
		RequestID: 12345,
	}

	_, err = wc.SendMessageReturnResponse(t.Context(), request.Unset, req.RequestID, req)
	if err != nil {
		t.Error(err)
	}

	cancelledCtx, fn := context.WithDeadline(t.Context(), time.Now())
	fn()
	_, err = wc.SendMessageReturnResponse(cancelledCtx, request.Unset, "123", req)
	assert.ErrorIs(t, err, context.DeadlineExceeded)

	// with timeout
	wc.ResponseMaxLimit = 1
	_, err = wc.SendMessageReturnResponse(t.Context(), request.Unset, "123", req)
	assert.ErrorIs(t, err, ErrSignatureTimeout, "SendMessageReturnResponse should error when request ID not found")

	_, err = wc.SendMessageReturnResponsesWithInspector(t.Context(), request.Unset, "123", req, 1, inspection{})
	assert.ErrorIs(t, err, ErrSignatureTimeout, "SendMessageReturnResponse should error when request ID not found")
}

func TestWaitForResponses(t *testing.T) {
	t.Parallel()
	dummy := &connection{
		ResponseMaxLimit: time.Nanosecond,
		Match:            NewMatch(),
	}
	_, err := dummy.waitForResponses(t.Context(), "silly", nil, 1, inspection{})
	require.ErrorIs(t, err, ErrSignatureTimeout)

	dummy.ResponseMaxLimit = time.Second
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = dummy.waitForResponses(ctx, "silly", nil, 1, inspection{})
	require.ErrorIs(t, err, context.Canceled)

	// test break early and hit verbose path
	ch := make(chan []byte, 1)
	ch <- []byte("hello")
	ctx = request.WithVerbose(t.Context())

	got, err := dummy.waitForResponses(ctx, "silly", ch, 2, inspection{breakEarly: true})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "hello", string(got[0]))

	t.Run("responses received before a timeout are returned with it", func(t *testing.T) {
		t.Parallel()
		conn := &connection{ResponseMaxLimit: 100 * time.Millisecond, Match: NewMatch()}
		ch := make(chan []byte, 1)
		ch <- []byte("first")
		got, err := conn.waitForResponses(t.Context(), "partial", ch, 2, nil)
		require.ErrorIs(t, err, ErrSignatureTimeout, "waitForResponses must time out waiting for the second response")
		assert.Equal(t, [][]byte{[]byte("first")}, got, "waitForResponses should return the response received before the timeout")
	})
	t.Run("responses received before a cancellation are returned with it", func(t *testing.T) {
		t.Parallel()
		conn := &connection{ResponseMaxLimit: time.Minute, Match: NewMatch()}
		ch := make(chan []byte)
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			ch <- []byte("first")
			cancel()
		}()
		got, err := conn.waitForResponses(ctx, "partial", ch, 2, nil)
		require.ErrorIs(t, err, context.Canceled, "waitForResponses must return the cancellation")
		assert.Equal(t, [][]byte{[]byte("first")}, got, "waitForResponses should return the response received before the cancellation")
	})
	t.Run("responses queued before a stop", func(t *testing.T) {
		t.Parallel()
		first, second := []byte("first"), []byte("second")
		for _, tc := range []struct {
			name      string
			maxLimit  time.Duration
			cancel    bool
			expected  int
			queued    [][]byte
			inspector Inspector
			exp       [][]byte
			err       error
		}{
			{name: "partial sequence on cancellation", maxLimit: time.Minute, cancel: true, expected: 2, queued: [][]byte{first}, exp: [][]byte{first}, err: context.Canceled},
			{name: "partial sequence on timeout", maxLimit: time.Nanosecond, expected: 2, queued: [][]byte{first}, exp: [][]byte{first}, err: ErrSignatureTimeout},
			{name: "whole sequence on cancellation", maxLimit: time.Minute, cancel: true, expected: 2, queued: [][]byte{first, second}, exp: [][]byte{first, second}},
			{name: "whole sequence on timeout", maxLimit: time.Nanosecond, expected: 2, queued: [][]byte{first, second}, exp: [][]byte{first, second}},
			{name: "final response on cancellation", maxLimit: time.Minute, cancel: true, expected: 3, queued: [][]byte{first, second}, inspector: inspection{breakEarly: true}, exp: [][]byte{first}},
			{name: "final response on timeout", maxLimit: time.Nanosecond, expected: 3, queued: [][]byte{first, second}, inspector: inspection{breakEarly: true}, exp: [][]byte{first}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				// select chooses between a queued response and the stop at random, so the runs give each order a chance
				for range 64 {
					conn := &connection{ResponseMaxLimit: tc.maxLimit, Match: NewMatch()}
					ch, err := conn.Match.Set("queued", tc.expected)
					require.NoError(t, err, "Set must not error")
					for _, resp := range tc.queued {
						require.True(t, conn.Match.IncomingWithData("queued", resp), "IncomingWithData must queue the response")
					}
					ctx := t.Context()
					if tc.cancel {
						var cancel context.CancelFunc
						ctx, cancel = context.WithCancel(ctx)
						cancel()
					}
					got, err := conn.waitForResponses(ctx, "queued", ch, tc.expected, tc.inspector)
					if tc.err != nil {
						require.ErrorIs(t, err, tc.err, "waitForResponses must return the stop for a partial sequence")
					} else {
						require.NoError(t, err, "waitForResponses must not error for a sequence the queued responses complete")
					}
					require.Equal(t, tc.exp, got, "waitForResponses must return every response queued up to the end of the sequence")
					assert.False(t, conn.Match.IncomingWithData("queued", []byte("late")), "waitForResponses should leave the signature unregistered")
				}
			})
		}
	})
}

// newEchoTestConnection returns a connection to a local websocket server that echoes each request, routing the first
// echo with a request ID to its matcher; a wait for responses on it lasts responseMaxLimit for each response expected
func newEchoTestConnection(t *testing.T, responseMaxLimit time.Duration) *connection {
	t.Helper()
	mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler) }))
	wc := &connection{
		URL:              "ws" + mock.URL[len("http"):] + "/ws",
		ResponseMaxLimit: responseMaxLimit,
		Match:            NewMatch(),
	}
	require.NoError(t, wc.Dial(t.Context(), dialer, http.Header{}, nil), "Dial must not error")
	readUntilShutdown(t, wc)
	return wc
}

func TestConnectionSendMessageReturnResponses(t *testing.T) {
	t.Parallel()
	t.Run("answered", func(t *testing.T) {
		t.Parallel()
		wc := newEchoTestConnection(t, 5*time.Second)
		req := testRequest{Event: "subscribe", RequestID: 12344}
		got, err := wc.SendMessageReturnResponses(t.Context(), request.Unset, req.RequestID, req, 1)
		require.NoError(t, err, "SendMessageReturnResponses must not error")
		require.Len(t, got, 1, "SendMessageReturnResponses must return the response")
		assert.Contains(t, string(got[0]), `"reqid":12344`, "the echoed request should be returned")
	})
	t.Run("partial responses on a timeout", func(t *testing.T) {
		t.Parallel()
		wc := newEchoTestConnection(t, time.Second)
		req := testRequest{Event: "subscribe", RequestID: 12345}
		got, err := wc.SendMessageReturnResponses(t.Context(), request.Unset, req.RequestID, req, 2)
		require.ErrorIs(t, err, ErrSignatureTimeout, "SendMessageReturnResponses must time out waiting for the second response")
		require.Len(t, got, 1, "SendMessageReturnResponses must return the response received before the timeout")
		assert.Contains(t, string(got[0]), `"reqid":12345`, "the echoed request should be returned")
	})
}

func TestConnectionSendMessageReturnResponsesWithInspector(t *testing.T) {
	t.Parallel()
	t.Run("final response", func(t *testing.T) {
		t.Parallel()
		wc := newEchoTestConnection(t, 5*time.Second)
		req := testRequest{Event: "subscribe", RequestID: 12346}
		got, err := wc.SendMessageReturnResponsesWithInspector(t.Context(), request.Unset, req.RequestID, req, 2, inspection{breakEarly: true})
		require.NoError(t, err, "SendMessageReturnResponsesWithInspector must not error once the inspector finds the final response")
		require.Len(t, got, 1, "SendMessageReturnResponsesWithInspector must return the final response")
		assert.Contains(t, string(got[0]), `"reqid":12346`, "the echoed request should be returned")
	})
	t.Run("partial responses on a timeout", func(t *testing.T) {
		t.Parallel()
		wc := newEchoTestConnection(t, time.Second)
		req := testRequest{Event: "subscribe", RequestID: 12347}
		got, err := wc.SendMessageReturnResponsesWithInspector(t.Context(), request.Unset, req.RequestID, req, 2, nil)
		require.ErrorIs(t, err, ErrSignatureTimeout, "SendMessageReturnResponsesWithInspector must time out waiting for the second response")
		require.Len(t, got, 1, "SendMessageReturnResponsesWithInspector must return the response received before the timeout")
		assert.Contains(t, string(got[0]), `"reqid":12347`, "the echoed request should be returned")
	})
}

type inspection struct {
	breakEarly bool
}

func (i inspection) IsFinal([]byte) bool { return i.breakEarly }

type reporter struct {
	name string
	msg  []byte
	t    time.Duration
}

func (r *reporter) Latency(name string, payload []byte, t time.Duration) {
	r.name = name
	r.msg = payload
	r.t = t
}

// shutdownOnCleanup shuts c down when the test ends, so the mock server's handler stops reading from it
func shutdownOnCleanup(t *testing.T, c *connection) {
	t.Helper()
	t.Cleanup(func() { assert.NoError(t, c.Shutdown(), "Shutdown should not error") })
}

// readUntilShutdown runs readMessages, then shuts wc down when the test ends and waits for the reader to return
func readUntilShutdown(t *testing.T, wc *connection) {
	t.Helper()
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		readMessages(t, wc)
	}()
	t.Cleanup(func() {
		assert.NoError(t, wc.Shutdown(), "Shutdown should not error")
		select {
		case <-readDone:
		case <-time.After(time.Second * 5):
			assert.Fail(t, "readMessages should return once the connection shuts down")
		}
	})
}

func readMessages(t *testing.T, wc *connection) {
	t.Helper()
	timer := time.NewTimer(20 * time.Second)
	for {
		select {
		case <-timer.C:
			return
		default:
			resp := wc.ReadMessage()
			if resp.Raw == nil {
				t.Error("connection has closed")
				return
			}
			var incoming testResponse
			err := json.Unmarshal(resp.Raw, &incoming)
			if err != nil {
				t.Error(err)
				return
			}
			if incoming.RequestID > 0 {
				wc.Match.IncomingWithData(incoming.RequestID, resp.Raw)
				return
			}
		}
	}
}

// TestSetupPingHandler logic test
func TestSetupPingHandler(t *testing.T) {
	t.Parallel()

	t.Run("protocol ping expects a pong without adapter configuration", func(t *testing.T) {
		t.Parallel()
		c := &connection{Wg: &sync.WaitGroup{}, shutdown: make(chan struct{})}
		c.cancel = func() { close(c.shutdown) }
		c.SetupPingHandler(request.Unset, PingHandler{MessageType: gws.PingMessage, Delay: time.Hour})
		assert.Equal(t, 2*time.Hour, c.trafficCheckInterval(&ConnectionSetup{}, time.Second), "a protocol ping should enable the heartbeat monitor")
		require.NoError(t, c.Shutdown(), "the ping worker must shut down")
		stopped := make(chan struct{})
		go func() {
			c.Wg.Wait()
			close(stopped)
		}()
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the ping worker must stop after shutdown")
		}
	})

	synctest.Test(t, func(t *testing.T) {
		var pings atomic.Int64
		mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mockws.WsMockUpgrader(t, w, r, func(_ testing.TB, msg []byte, _ *gws.Conn) error {
				assert.Equal(t, Ping, string(msg), "mock server should only receive the configured ping message")
				pings.Add(1)
				return nil
			})
		}))

		wc := &connection{
			URL:              "ws" + mock.URL[len("http"):] + "/ws",
			ResponseMaxLimit: time.Second * 5,
			Match:            NewMatch(),
			Wg:               &sync.WaitGroup{},
		}

		if wc.ProxyURL != "" && !useProxyTests {
			t.Skip("Proxy testing not enabled, skipping")
		}
		wc.shutdown = make(chan struct{})
		require.NoError(t, wc.Dial(t.Context(), dialer, http.Header{}, nil), "Dial must not error")
		first := wc.Connection
		// the bubble waits for every goroutine, including the mock server's handler, which only returns once the connection closes
		t.Cleanup(func() {
			close(wc.shutdown)
			wc.Wg.Wait()
			// the test closes the first connection itself, which is still current only if the second dial failed
			if wc.Connection != first {
				assert.NoError(t, wc.Connection.Close(), "Close should not error")
			}
		})

		wc.SetupPingHandler(request.Unset, PingHandler{
			UseGorillaHandler: true,
			MessageType:       gws.PingMessage,
			Delay:             100 * time.Millisecond,
		})
		require.NoError(t, wc.Connection.Close(), "Close must not error")

		require.NoError(t, wc.Dial(t.Context(), dialer, http.Header{}, nil), "Dial must not error")
		wc.SetupPingHandler(request.Unset, PingHandler{
			ExpectsResponse: true,
			MessageType:     gws.TextMessage,
			Message:         []byte(Ping),
			Delay:           200 * time.Millisecond,
		})
		assert.Zero(t, wc.probeInterval.Load(), "a legacy ping handler should leave liveness to the shared traffic monitor")

		// the ping handler wakes at the same instant, and Sleep also waits for its ping to reach the server
		for sent := range int64(3) {
			synctest.Sleep(200*time.Millisecond - time.Nanosecond)
			assert.Equal(t, sent, pings.Load(), "ping handler should not send before its delay elapses")
			synctest.Sleep(time.Nanosecond)
			assert.Equal(t, sent+1, pings.Load(), "ping handler should send one ping each time its delay elapses")
		}
	})
}

// TestParseBinaryResponse logic test
func TestParseBinaryResponse(t *testing.T) {
	t.Parallel()

	var gzipBuffer bytes.Buffer
	g := gzip.NewWriter(&gzipBuffer)
	_, err := g.Write([]byte("hello"))
	require.NoError(t, err, "gzip.Write must not error")
	require.NoError(t, g.Close(), "gzip.Close must not error")
	corruptGZIPPayload := bytes.Clone(gzipBuffer.Bytes())
	corruptGZIPPayload[len(corruptGZIPPayload)-1] ^= 0xff
	var emptyGZIP bytes.Buffer
	require.NoError(t, gzip.NewWriter(&emptyGZIP).Close(), "gzip.Close must not error")

	// Captured from MEXC's public spot websocket for
	// spot@public.aggre.bookTicker.v3.api.pb@100ms@KASUSDT.
	mexcFrame, err := hex.DecodeString("0a3473706f74407075626c69632e61676772652e626f6f6b5469636b657" +
		"22e76332e6170692e7062403130306d73404b4153555344541a074b41535553445430d4d882c2fc33da1335" +
		"0a08302e3032363239331204313430371a08302e30323633353722053237372e352a0b3133303438393134" +
		"3133393090d482c2fc33")
	require.NoError(t, err, "captured MEXC frame must decode")

	testCases := []struct {
		name   string
		input  []byte
		expect []byte
		err    error
	}{
		{name: "gzip", input: gzipBuffer.Bytes(), expect: []byte("hello")},
		{name: "empty gzip payload", input: emptyGZIP.Bytes(), expect: []byte{}},
		{name: "uncompressed MEXC protobuf", input: mexcFrame, expect: bytes.Clone(mexcFrame)},
		{name: "unrecognised binary", input: []byte{0x01, 0x02, 0x03}, expect: []byte{0x01, 0x02, 0x03}},
		{name: "nil"},
		{name: "empty frame", input: []byte{}, expect: []byte{}},
		{name: "single byte", input: []byte{0x1f}, expect: []byte{0x1f}},
		{name: "partial gzip magic", input: []byte{0x1f, 0x00}, expect: []byte{0x1f, 0x00}},
		{name: "corrupt gzip header", input: []byte{0x1f, 0x8b, 0x08}, err: io.ErrUnexpectedEOF},
		{name: "corrupt gzip payload", input: corruptGZIPPayload, err: gzip.ErrChecksum},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp, err := parseBinaryResponse(tc.input)
			if tc.err != nil {
				assert.ErrorIs(t, err, tc.err, "parseBinaryResponse should return the expected error")
				assert.Nil(t, resp, "parseBinaryResponse should not return a payload with an error")
				return
			}
			require.NoError(t, err, "parseBinaryResponse must not error")
			assert.Equal(t, tc.expect, resp, "parseBinaryResponse should return the expected response")
			if tc.expect != nil {
				assert.NotNil(t, resp, "parseBinaryResponse should not return a nil payload, which the reader takes as a closed connection")
			}
		})
	}

	t.Run("a decoded frame does not change when later frames are decoded", func(t *testing.T) {
		t.Parallel()
		var other bytes.Buffer
		g := gzip.NewWriter(&other)
		_, err := g.Write([]byte("world!"))
		require.NoError(t, err, "gzip.Write must not error")
		require.NoError(t, g.Close(), "gzip.Close must not error")
		first, err := parseBinaryResponse(gzipBuffer.Bytes())
		require.NoError(t, err, "parseBinaryResponse must not error")
		for range 4 {
			_, err = parseBinaryResponse(other.Bytes())
			require.NoError(t, err, "parseBinaryResponse must not error")
		}
		assert.Equal(t, []byte("hello"), first, "an earlier decoded frame should not change when later frames are decoded")
	})
}

// TestReadMessageBinary ensures binary frames reach the caller as the exchange handler expects
func TestReadMessageBinary(t *testing.T) {
	// Subtests share the one connection and write then read in order, so neither this test nor its subtests call t.Parallel.
	mock, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(_ testing.TB, p []byte, c *gws.Conn) error {
		return c.WriteMessage(gws.BinaryMessage, p)
	}))

	wc := &connection{
		ExchangeName:     "test",
		URL:              "ws" + mock.URL[len("http"):],
		ResponseMaxLimit: time.Second * 5,
		Match:            NewMatch(),
	}
	require.NoError(t, wc.Dial(t.Context(), dialer, http.Header{}, nil), "Dial must not error")
	defer func() { assert.NoError(t, wc.Connection.Close(), "Close should not error") }()

	var gzipBuffer bytes.Buffer
	g := gzip.NewWriter(&gzipBuffer)
	_, err := g.Write([]byte("hello"))
	require.NoError(t, err, "gzip.Write must not error")
	require.NoError(t, g.Close(), "gzip.Close must not error")

	mexcFrame, err := hex.DecodeString("0a3473706f74407075626c69632e61676772652e626f6f6b5469636b657" +
		"22e76332e6170692e7062403130306d73404b4153555344541a074b41535553445430d4d882c2fc33da1335" +
		"0a08302e3032363239331204313430371a08302e30323633353722053237372e352a0b3133303438393134" +
		"3133393090d482c2fc33")
	require.NoError(t, err, "captured MEXC frame must decode")

	for _, tc := range []struct {
		name   string
		send   []byte
		expect []byte
	}{
		{name: "gzip is decompressed", send: gzipBuffer.Bytes(), expect: []byte("hello")},
		{name: "uncompressed protobuf is preserved", send: mexcFrame, expect: mexcFrame},
		{name: "malformed gzip yields an empty non-nil response", send: []byte{0x1f, 0x8b, 0x08}, expect: []byte("")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, wc.Connection.WriteMessage(gws.BinaryMessage, tc.send), "WriteMessage must not error")
			resp := wc.ReadMessage()
			require.NotNil(t, resp.Raw, "Raw must not be nil; a nil response stops the reader")
			assert.Equal(t, tc.expect, resp.Raw, "ReadMessage should return the expected payload")
		})
	}
}

// TestCanUseAuthenticatedWebsocketForWrapper logic test
func TestCanUseAuthenticatedWebsocketForWrapper(t *testing.T) {
	t.Parallel()
	ws := &Manager{}
	assert.False(t, ws.CanUseAuthenticatedWebsocketForWrapper(), "CanUseAuthenticatedWebsocketForWrapper should return false")

	ws.setState(connectedState)
	require.True(t, ws.IsConnected(), "IsConnected must return true")
	assert.False(t, ws.CanUseAuthenticatedWebsocketForWrapper(), "CanUseAuthenticatedWebsocketForWrapper should return false")

	ws.SetCanUseAuthenticatedEndpoints(true)
	assert.True(t, ws.CanUseAuthenticatedWebsocketForWrapper(), "CanUseAuthenticatedWebsocketForWrapper should return true")
}

func TestCanUseAuthenticatedRoute(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		enabled bool
		private bool
		want    bool
	}{
		{name: "private route ready", enabled: true, private: true, want: true},
		{name: "private route disconnected", enabled: true},
		{name: "authenticated requests disabled", private: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := NewManager()
			m.setState(connectedState)
			m.useMultiConnectionManagement = true
			m.SetCanUseAuthenticatedEndpoints(tc.enabled)
			public, private := &connection{}, &connection{}
			public.setConnectedStatus(true)
			private.setConnectedStatus(tc.private)
			m.connectionManager = []*websocket{
				{setup: &ConnectionSetup{MessageFilter: "public"}, connections: []Connection{public}},
				{setup: &ConnectionSetup{MessageFilter: "private"}, connections: []Connection{private}},
			}
			assert.Equal(t, tc.want, m.CanUseAuthenticatedRoute("private"), "the decision should reflect the requested route")
		})
	}
}

func TestCheckWebsocketURL(t *testing.T) {
	err := checkWebsocketURL("")
	assert.ErrorIs(t, err, errInvalidWebsocketURL, "checkWebsocketURL should error correctly on empty string")

	err = checkWebsocketURL("wowowow:wowowowo")
	assert.ErrorIs(t, err, errInvalidWebsocketURL, "checkWebsocketURL should error correctly on bad format")

	err = checkWebsocketURL("://")
	assert.ErrorContains(t, err, "missing protocol scheme", "checkWebsocketURL should error correctly on bad proto")

	err = checkWebsocketURL("http://www.google.com")
	assert.ErrorIs(t, err, errInvalidWebsocketURL, "checkWebsocketURL should error correctly on wrong proto")

	err = checkWebsocketURL("wss://websocketconnection.place")
	assert.NoError(t, err, "checkWebsocketURL should not error")

	err = checkWebsocketURL("ws://websocketconnection.place")
	assert.NoError(t, err, "checkWebsocketURL should not error")
}

// GenSubs defines a theoretical exchange with pair management
type GenSubs struct {
	EnabledPairs currency.Pairs
	subscribos   subscription.List
	unsubscribos subscription.List
}

// generateSubs default subs created from the enabled pairs list
func (g *GenSubs) generateSubs(context.Context) (subscription.List, error) {
	superduperchannelsubs := make(subscription.List, len(g.EnabledPairs))
	for i := range g.EnabledPairs {
		superduperchannelsubs[i] = &subscription.Subscription{
			Channel: "TEST:" + strconv.FormatInt(int64(i), 10),
			Pairs:   currency.Pairs{g.EnabledPairs[i]},
		}
	}
	return superduperchannelsubs, nil
}

func (g *GenSubs) SUBME(subs subscription.List) error {
	if len(subs) == 0 {
		return errors.New("WOW")
	}
	g.subscribos = subs
	return nil
}

func (g *GenSubs) UNSUBME(unsubs subscription.List) error {
	if len(unsubs) == 0 {
		return errors.New("WOW")
	}
	g.unsubscribos = unsubs
	return nil
}

func TestDisable(t *testing.T) {
	t.Parallel()
	w := NewManager()
	w.setEnabled(true)
	w.setState(connectedState)
	require.NoError(t, w.Disable(), "Disable must not error")
	assert.ErrorIs(t, w.Disable(), ErrAlreadyDisabled, "Disable should error correctly")
}

func TestEnable(t *testing.T) {
	t.Parallel()
	w := NewManager()
	t.Cleanup(func() { cleanupManagerMonitors(t, w) })
	w.connector = noopConnect
	w.Subscriber = func(subscription.List) error { return nil }
	w.Unsubscriber = func(subscription.List) error { return nil }
	w.GenerateSubs = func(context.Context) (subscription.List, error) { return nil, nil }
	require.NoError(t, w.Enable(t.Context()), "Enable must not error")
	assert.ErrorIs(t, w.Enable(t.Context()), ErrWebsocketAlreadyEnabled, "Enable should error correctly")
}

func TestSetupNewConnection(t *testing.T) {
	t.Parallel()
	t.Run("legacy sockets share traffic and shutdown signals", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		require.NoError(t, m.Setup(newDefaultSetup()), "legacy manager setup must succeed")
		for _, private := range []bool{false, true} {
			require.NoError(t, m.SetupNewConnection(&ConnectionSetup{
				URL:                   "wss://example.invalid",
				Authenticated:         private,
				PeerHeartbeatInterval: time.Minute,
			}), "legacy socket setup must succeed")
		}
		for _, conn := range []Connection{m.Conn, m.AuthConn} {
			c, ok := conn.(*connection)
			require.True(t, ok, "setup must create the legacy socket")
			assert.Equal(t, m.TrafficAlert, c.Traffic, "both sockets should signal the exchange traffic monitor")
			assert.Equal(t, m.ShutdownC, c.shutdown, "both sockets should share the exchange lifecycle")
			assert.Nil(t, c.cancel, "the legacy connector should own socket shutdown")
		}
	})

	var nonsenseWebsock *Manager
	err := nonsenseWebsock.SetupNewConnection(&ConnectionSetup{URL: "urlstring"})
	assert.ErrorContains(t, err, "nil pointer: *websocket.Manager")

	nonsenseWebsock = &Manager{}
	err = nonsenseWebsock.SetupNewConnection(&ConnectionSetup{})
	assert.ErrorIs(t, err, errExchangeConfigEmpty, "SetupNewConnection should error on an empty connection setup")

	err = nonsenseWebsock.SetupNewConnection(&ConnectionSetup{URL: "urlstring"})
	assert.ErrorIs(t, err, errExchangeConfigNameEmpty, "SetupNewConnection should error correctly")

	nonsenseWebsock = &Manager{exchangeName: "test"}
	err = nonsenseWebsock.SetupNewConnection(&ConnectionSetup{URL: "urlstring"})
	assert.ErrorIs(t, err, errTrafficAlertNil, "SetupNewConnection should error correctly")

	nonsenseWebsock.TrafficAlert = make(chan struct{}, 1)
	err = nonsenseWebsock.SetupNewConnection(&ConnectionSetup{URL: "urlstring"})
	assert.ErrorIs(t, err, errReadMessageErrorsNil, "SetupNewConnection should error correctly")

	web := NewManager()

	err = web.Setup(newDefaultSetup())
	assert.NoError(t, err, "Setup should not error")

	err = web.SetupNewConnection(&ConnectionSetup{URL: "urlstring"})
	assert.NoError(t, err, "SetupNewConnection should not error")

	err = web.SetupNewConnection(&ConnectionSetup{URL: "urlstring", Authenticated: true})
	assert.NoError(t, err, "SetupNewConnection should not error")

	// Test connection candidates for multi connection tracking.
	multi := NewManager()
	set := newDefaultSetup()
	set.UseMultiConnectionManagement = true
	require.NoError(t, multi.Setup(set))

	err = multi.SetupNewConnection(nil)
	assert.ErrorContains(t, err, "nil pointer: *websocket.ConnectionSetup")

	connSetup := &ConnectionSetup{ResponseCheckTimeout: time.Millisecond}
	err = multi.SetupNewConnection(connSetup)
	require.ErrorIs(t, err, errDefaultURLIsEmpty)

	connSetup.URL = "urlstring"
	err = multi.SetupNewConnection(connSetup)
	require.ErrorIs(t, err, errWebsocketConnectorUnset)

	connSetup.Connector = func(context.Context, Connection) error { return nil }
	err = multi.SetupNewConnection(connSetup)
	require.ErrorIs(t, err, errWebsocketSubscriptionsGeneratorUnset)

	connSetup.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return nil, nil }
	err = multi.SetupNewConnection(connSetup)
	require.ErrorIs(t, err, errWebsocketSubscriberUnset)

	connSetup.Subscriber = func(context.Context, Connection, subscription.List) error { return nil }
	err = multi.SetupNewConnection(connSetup)
	require.ErrorIs(t, err, errWebsocketUnsubscriberUnset)

	connSetup.Unsubscriber = func(context.Context, Connection, subscription.List) error { return nil }
	err = multi.SetupNewConnection(connSetup)
	require.ErrorIs(t, err, errWebsocketDataHandlerUnset)

	connSetup.Handler = func(context.Context, Connection, []byte) error { return nil }
	connSetup.MessageFilter = []string{"slices are super naughty and not comparable"}
	err = multi.SetupNewConnection(connSetup)
	require.ErrorIs(t, err, errMessageFilterNotComparable)

	connSetup.MessageFilter = "comparable string signature"
	err = multi.SetupNewConnection(connSetup)
	require.NoError(t, err)

	require.Len(t, multi.connectionManager, 1)

	require.Nil(t, multi.AuthConn)
	require.Nil(t, multi.Conn)

	err = multi.SetupNewConnection(connSetup)
	require.ErrorIs(t, err, errDuplicateConnectionSetup)

	t.Run("negative connection limit is rejected", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		set := newDefaultSetup()
		set.UseMultiConnectionManagement = true
		require.NoError(t, m.Setup(set), "Setup must not error")
		err := m.SetupNewConnection(&ConnectionSetup{
			URL:                   "urlstring",
			MaxSubscriptions:      -1,
			Connector:             func(context.Context, Connection) error { return nil },
			GenerateSubscriptions: func(context.Context) (subscription.List, error) { return nil, nil },
			Subscriber:            func(context.Context, Connection, subscription.List) error { return nil },
			Unsubscriber:          func(context.Context, Connection, subscription.List) error { return nil },
			Handler:               func(context.Context, Connection, []byte) error { return nil },
		})
		require.ErrorIs(t, err, errInvalidMaxSubscriptions, "SetupNewConnection must reject a negative connection limit")
		assert.Empty(t, m.connectionManager, "rejected setup should not be added to the connection manager")
	})

	t.Run("negative connection limit without multi-connection management is rejected", func(t *testing.T) {
		t.Parallel()
		for _, authenticated := range []bool{false, true} {
			t.Run("authenticated "+strconv.FormatBool(authenticated), func(t *testing.T) {
				t.Parallel()
				m := NewManager()
				require.NoError(t, m.Setup(newDefaultSetup()), "Setup must not error")
				err := m.SetupNewConnection(&ConnectionSetup{URL: "urlstring", MaxSubscriptions: -1, Authenticated: authenticated})
				require.ErrorIs(t, err, errInvalidMaxSubscriptions, "SetupNewConnection must reject a negative connection limit")
				assert.Nil(t, m.Conn, "rejected setup should not set the connection")
				assert.Nil(t, m.AuthConn, "rejected setup should not set the authenticated connection")
			})
		}
	})

	t.Run("connection limit without multi-connection management is rejected", func(t *testing.T) {
		t.Parallel()
		for _, authenticated := range []bool{false, true} {
			t.Run("authenticated "+strconv.FormatBool(authenticated), func(t *testing.T) {
				t.Parallel()
				m := NewManager()
				require.NoError(t, m.Setup(newDefaultSetup()), "Setup must not error")
				err := m.SetupNewConnection(&ConnectionSetup{URL: "urlstring", MaxSubscriptions: 1, Authenticated: authenticated})
				require.ErrorIs(t, err, errMaxSubscriptionsNeedsMultiConnection, "SetupNewConnection must reject a connection limit without multi-connection management")
				assert.Nil(t, m.Conn, "rejected setup should not set the connection")
				assert.Nil(t, m.AuthConn, "rejected setup should not set the authenticated connection")
			})
		}
	})
}

func TestGetConfiguredWebsocketURLs(t *testing.T) {
	t.Parallel()

	var nilManager *Manager
	urls, err := nilManager.GetConfiguredWebsocketURLs()
	assert.ErrorIs(t, err, common.ErrNilPointer)
	assert.Nil(t, urls)

	single := NewManager()
	require.NoError(t, single.Setup(newDefaultSetup()))
	single.runningURL = "wss://single-running"
	urls, err = single.GetConfiguredWebsocketURLs()
	require.NoError(t, err)
	assert.Equal(t, []string{"wss://single-running"}, urls)

	single.runningURL = ""
	urls, err = single.GetConfiguredWebsocketURLs()
	require.NoError(t, err)
	assert.Equal(t, []string{single.defaultURL}, urls)

	single.defaultURL = ""
	urls, err = single.GetConfiguredWebsocketURLs()
	require.NoError(t, err)
	assert.Nil(t, urls, "Configured websocket URLs should be nil when no URLs are set")

	multi := NewManager()
	setup := newDefaultSetup()
	setup.UseMultiConnectionManagement = true
	require.NoError(t, multi.Setup(setup))

	connSetupOne := &ConnectionSetup{
		URL:                   "wss://one.example/ws",
		Connector:             func(context.Context, Connection) error { return nil },
		GenerateSubscriptions: func(context.Context) (subscription.List, error) { return nil, nil },
		Subscriber:            func(context.Context, Connection, subscription.List) error { return nil },
		Unsubscriber:          func(context.Context, Connection, subscription.List) error { return nil },
		Handler:               func(context.Context, Connection, []byte) error { return nil },
		MessageFilter:         "one",
	}
	require.NoError(t, multi.SetupNewConnection(connSetupOne))

	connSetupTwo := &ConnectionSetup{
		URL:                   "wss://two.example/ws",
		Connector:             func(context.Context, Connection) error { return nil },
		GenerateSubscriptions: func(context.Context) (subscription.List, error) { return nil, nil },
		Subscriber:            func(context.Context, Connection, subscription.List) error { return nil },
		Unsubscriber:          func(context.Context, Connection, subscription.List) error { return nil },
		Handler:               func(context.Context, Connection, []byte) error { return nil },
		MessageFilter:         "two",
	}
	require.NoError(t, multi.SetupNewConnection(connSetupTwo))

	urls, err = multi.GetConfiguredWebsocketURLs()
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"wss://one.example/ws", "wss://two.example/ws"}, urls)

	connSetupThree := *connSetupOne
	connSetupThree.MessageFilter = "three"
	require.NoError(t, multi.SetupNewConnection(&connSetupThree), "SetupNewConnection must accept a shared URL under another message filter")
	urls, err = multi.GetConfiguredWebsocketURLs()
	require.NoError(t, err, "GetConfiguredWebsocketURLs must not error")
	assert.ElementsMatch(t, []string{"wss://one.example/ws", "wss://two.example/ws"}, urls, "GetConfiguredWebsocketURLs should list a shared URL once")
}

func TestConnectionShutdown(t *testing.T) {
	t.Parallel()
	wc := connection{shutdown: make(chan struct{})}
	err := wc.Shutdown()
	assert.NoError(t, err, "Shutdown should not error when connection.Connection is nil")

	err = wc.Dial(t.Context(), &gws.Dialer{}, nil, nil)
	assert.ErrorContains(t, err, "malformed ws or wss URL", "Dial should error correctly")

	mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler) }))

	wc.URL = "ws" + mock.URL[len("http"):] + "/ws"

	err = wc.Dial(t.Context(), dialer, nil, nil)
	require.NoError(t, err, "Dial must not error")

	err = wc.Shutdown()
	require.NoError(t, err, "Shutdown must not error")
}

// stalledWriteConn simulates a peer which has stopped reading; once stalled, writes block until the connection is
// closed, as they do once the socket send buffer is full
type stalledWriteConn struct {
	net.Conn
	stalled   atomic.Bool
	blocked   chan struct{}
	closed    chan struct{}
	closeOnce sync.Once
}

func (c *stalledWriteConn) Write(b []byte) (int, error) {
	if !c.stalled.Load() {
		return c.Conn.Write(b)
	}
	select {
	case c.blocked <- struct{}{}:
	default:
	}
	<-c.closed
	return 0, net.ErrClosed
}

func (c *stalledWriteConn) Close() error {
	err := net.ErrClosed
	c.closeOnce.Do(func() {
		close(c.closed)
		err = c.Conn.Close()
	})
	return err
}

// dialStalledWriteConn dials a connection to an echo server through a stalledWriteConn, beneath TLS if useTLS is set
func dialStalledWriteConn(t *testing.T, useTLS bool) (*connection, *stalledWriteConn) {
	t.Helper()
	mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler) }))
	conn := &stalledWriteConn{blocked: make(chan struct{}, 1), closed: make(chan struct{})}
	dialContext, scheme := dialer.NetDialContext, "ws"
	if useTLS {
		tr, ok := mock.Client().Transport.(*http.Transport)
		require.True(t, ok, "test server client transport must be an *http.Transport")
		dialer.TLSClientConfig, scheme = tr.TLSClientConfig, "wss"
		// The in-memory TLS dial returns its client before the handshake, so its connection can be stalled beneath TLS
		dialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := tr.DialTLSContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			tlsConn, ok := c.(*tls.Conn)
			if !ok {
				return nil, fmt.Errorf("DialTLSContext returned %T, not *tls.Conn", c)
			}
			return tlsConn.NetConn(), nil
		}
	}
	dialer.NetDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		var err error
		conn.Conn, err = dialContext(ctx, network, addr)
		return conn, err
	}

	wc := &connection{URL: scheme + mock.URL[len("http"):] + "/ws"}
	require.NoError(t, wc.Dial(t.Context(), dialer, nil, nil), "Dial must not error")
	t.Cleanup(func() { _ = conn.Close() }) // Releases the write and Shutdown if Shutdown fails to close the connection
	return wc, conn
}

func TestConnectionShutdownWithStalledWrite(t *testing.T) {
	t.Parallel()

	wc, conn := dialStalledWriteConn(t, false)
	conn.stalled.Store(true)
	writeErr := make(chan error, 1)
	go func() { writeErr <- wc.SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("test")) }()
	select {
	case <-conn.blocked:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "SendRawMessage must reach the stalled write")
	}

	shutdownErr := make(chan error, 1)
	go func() { shutdownErr <- wc.Shutdown() }()
	select {
	case err := <-shutdownErr:
		require.NoError(t, err, "Shutdown must not error")
	case <-time.After(5 * time.Second):
		require.FailNow(t, "Shutdown must not wait for a stalled write")
	}
	select {
	case err := <-writeErr:
		assert.ErrorIs(t, err, net.ErrClosed, "stalled write should error once the connection is closed")
	case <-time.After(5 * time.Second):
		require.FailNow(t, "stalled write must return once the connection is closed")
	}
}

func TestConnectionShutdownTLSWithStalledPeer(t *testing.T) {
	t.Parallel()

	wc, conn := dialStalledWriteConn(t, true)
	conn.stalled.Store(true) // The peer has stopped reading, and no write is in progress
	shutdownErr := make(chan error, 1)
	go func() { shutdownErr <- wc.Shutdown() }()
	select {
	case err := <-shutdownErr:
		require.NoError(t, err, "Shutdown must not error")
	case <-time.After(5 * time.Second):
		require.FailNow(t, "Shutdown must not write to a peer which has stopped reading")
	}
	select {
	case <-conn.closed:
	default:
		assert.Fail(t, "Shutdown should close the connection beneath TLS before returning")
	}
}

func TestConnectionShutdownWaitsForWriteInProgress(t *testing.T) {
	t.Parallel()

	for _, useTLS := range []bool{false, true} {
		t.Run(fmt.Sprintf("tls=%t", useTLS), func(t *testing.T) {
			t.Parallel()

			wc, conn := dialStalledWriteConn(t, useTLS)
			conn.stalled.Store(true) // The peer has stopped reading, so a TLS close_notify would block
			// Holding writeControl stands in for a write in progress, which a reconnect must not be able to overtake
			wc.writeControl.Lock()
			shutdownErr := make(chan error, 1)
			go func() { shutdownErr <- wc.Shutdown() }()
			select {
			case <-conn.closed:
			case <-time.After(5 * time.Second):
				wc.writeControl.Unlock()
				require.FailNow(t, "Shutdown must close the connection without waiting for writeControl")
			}
			select {
			case <-shutdownErr:
				wc.writeControl.Unlock()
				require.FailNow(t, "Shutdown must not return while a write holds writeControl")
			case <-time.After(100 * time.Millisecond):
			}
			wc.writeControl.Unlock()
			select {
			case err := <-shutdownErr:
				require.NoError(t, err, "Shutdown must not error")
			case <-time.After(5 * time.Second):
				require.FailNow(t, "Shutdown must return once writeControl is released")
			}
		})
	}
}

// TestLatency logic test
func TestLatency(t *testing.T) {
	t.Parallel()

	mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler) }))

	r := &reporter{}
	exch := "Kraken"
	wc := &connection{
		ExchangeName:     exch,
		Verbose:          true,
		URL:              "ws" + mock.URL[len("http"):] + "/ws",
		ResponseMaxLimit: time.Second * 1,
		Match:            NewMatch(),
		Reporter:         r,
	}
	if wc.ProxyURL != "" && !useProxyTests {
		t.Skip("Proxy testing not enabled, skipping")
	}

	err := wc.Dial(t.Context(), dialer, http.Header{}, nil)
	require.NoError(t, err)

	readUntilShutdown(t, wc)

	req := testRequest{
		Event:        "subscribe",
		Pairs:        []string{currency.NewPairWithDelimiter("XBT", "USD", "/").String()},
		Subscription: testRequestData{Name: "ticker"},
		RequestID:    12346,
	}

	_, err = wc.SendMessageReturnResponse(t.Context(), request.Unset, req.RequestID, req)
	require.NoError(t, err)
	require.NotEmpty(t, r.t, "Latency must have a duration")
	require.Equal(t, exch, r.name, "Latency must have the correct exchange name")
}

func TestRemoveURLQueryString(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "https://www.google.com", removeURLQueryString("https://www.google.com?test=1"), "removeURLQueryString should remove query string")
	assert.Equal(t, "https://www.google.com", removeURLQueryString("https://www.google.com"), "removeURLQueryString should not change URL")
	assert.Empty(t, removeURLQueryString(""), "removeURLQueryString should be empty")
}

func TestWriteToConn(t *testing.T) {
	t.Parallel()
	wc := connection{}
	require.ErrorIs(t, wc.writeToConn(t.Context(), request.Unset, func() error { return nil }), errWebsocketIsDisconnected)
	wc.setConnectedStatus(true)
	// No rate limits set
	require.NoError(t, wc.writeToConn(t.Context(), request.Unset, func() error { return nil }))
	// connection rate limit set
	// Use a longer interval so the second call always requires delay and hits ctx deadline checks deterministically.
	wc.RateLimit = request.NewWeightedRateLimitByDuration(time.Second)
	require.NoError(t, wc.writeToConn(t.Context(), request.Unset, func() error { return nil }))
	ctx, cancel := context.WithTimeout(t.Context(), 0) // deadline exceeded
	cancel()
	require.ErrorIs(t, wc.writeToConn(ctx, request.Unset, func() error { return nil }), context.DeadlineExceeded)
	wc.RateLimit = request.NewWeightedRateLimitByDuration(time.Millisecond)
	// definitions set but with fallover
	wc.RateLimitDefinitions = request.RateLimitDefinitions{
		request.Auth: request.NewWeightedRateLimitByDuration(time.Millisecond),
	}
	require.NoError(t, wc.writeToConn(t.Context(), request.Unset, func() error { return nil }))
	// match with global rate limit
	require.NoError(t, wc.writeToConn(t.Context(), request.Auth, func() error { return nil }))
	// definitions set but connection rate limiter not set
	wc.RateLimit = nil
	require.ErrorIs(t, wc.writeToConn(ctx, request.Unset, func() error { return nil }), errRateLimitNotFound)
}

func TestWriteToConnRateLimitBarrierWithoutLimiter(t *testing.T) {
	t.Parallel()
	wc := connection{}
	wc.setConnectedStatus(true)
	contexts, err := request.NewRateLimitBarrierContexts(t.Context(), 2)
	require.NoError(t, err)
	errs := make(chan error, 2)
	writes := make(chan struct{}, 2)
	go func() {
		errs <- wc.writeToConn(contexts[0], request.Unset, func() error {
			writes <- struct{}{}
			return nil
		})
	}()
	require.Never(t, func() bool { return len(writes) != 0 }, 10*time.Millisecond, time.Millisecond, "first participant must not write before its peer arrives")
	go func() {
		errs <- wc.writeToConn(contexts[1], request.Unset, func() error {
			writes <- struct{}{}
			return nil
		})
	}()
	require.NoError(t, <-errs)
	require.NoError(t, <-errs)
	require.Len(t, writes, 2)
}

func TestSendMessageBarrierRejectionRemovesSignature(t *testing.T) {
	t.Parallel()
	wc := connection{Match: NewMatch()}
	wc.setConnectedStatus(true)
	contexts, err := request.NewRateLimitBarrierContexts(t.Context(), 2)
	require.NoError(t, err)
	request.AbortRateLimitBarrier(contexts[1])
	_, err = wc.SendMessageReturnResponse(contexts[0], request.Unset, "signature", struct{}{})
	require.ErrorIs(t, err, request.ErrRateLimitBarrierRejected)
	_, err = wc.Match.Set("signature", 1)
	require.NoError(t, err)
}

func TestDrain(t *testing.T) {
	t.Parallel()
	drain(nil)
	ch := make(chan error)
	drain(ch)
	require.Empty(t, ch, "Drain must empty the channel")
	ch = make(chan error, 10)
	for range 10 {
		ch <- errors.New("test")
	}
	drain(ch)
	require.Empty(t, ch, "Drain must empty the channel")
}

func TestMonitorFrame(t *testing.T) {
	t.Parallel()
	ws := Manager{}
	require.Panics(t, func() { ws.monitorFrame(t.Context(), nil, nil) }, "monitorFrame must panic on nil frame")
	require.Panics(t, func() { ws.monitorFrame(t.Context(), nil, func(context.Context) func() bool { return nil }) }, "monitorFrame must panic on nil function")
	ws.Wg.Add(1)
	ws.monitorFrame(t.Context(), &ws.Wg, func(context.Context) func() bool { return func() bool { return true } })
	ws.Wg.Wait()
}

func TestMonitorConnection(t *testing.T) {
	t.Parallel()
	ws := Manager{verbose: true, ReadMessageErrors: make(chan error, 1), ShutdownC: make(chan struct{})}
	// Handle timer expired and websocket disabled, shutdown everything.
	timer := time.NewTimer(0)
	ws.setState(connectedState)
	ws.connectionMonitorRunning.Store(true)
	require.True(t, ws.observeConnection(t.Context(), timer))
	require.False(t, ws.connectionMonitorRunning.Load())
	require.Equal(t, disconnectedState, ws.state.Load())
	// Handle timer expired and everything is great, reset the timer.
	ws.setEnabled(true)
	ws.setState(connectedState)
	ws.connectionMonitorRunning.Store(true)
	timer = time.NewTimer(0)
	require.False(t, ws.observeConnection(t.Context(), timer)) // Not shutting down
	// Handle timer expired and for reason its not connected, so lets happily connect again.
	ws.setState(disconnectedState)
	require.False(t, ws.observeConnection(t.Context(), timer)) // Connect is intentionally erroring
	// Handle error from a connection which will then trigger a reconnect
	ws.setState(connectedState)
	ws.defaultURL = "testDefaultURL"
	ws.DataHandler = stream.NewRelay(1)
	ws.ReadMessageErrors <- errConnectionFault
	timer = time.NewTimer(time.Second)
	require.False(t, ws.observeConnection(t.Context(), timer))
	down := requireConnectionReport[ConnectionLost](t, &ws)
	require.ErrorIs(t, down.Err, errConnectionFault, "the down must carry the fault")
	assert.Equal(t, "testDefaultURL", down.URL, "the down should name the default URL")

	// Handle error while still in connecting state; state should be reset so reconnect can proceed.
	ws.setState(connectingState)
	ws.ReadMessageErrors <- errConnectionFault
	timer = time.NewTimer(time.Second)
	require.False(t, ws.observeConnection(t.Context(), timer))
	require.Equal(t, disconnectedState, ws.state.Load())

	// Handle outta closure shell
	innerShell := ws.monitorConnection(t.Context())
	ws.setState(connectedState)
	ws.ReadMessageErrors <- errConnectionFault
	require.False(t, innerShell())

	for _, tc := range []struct {
		name   string
		holder func(*Manager) error // What the lock's holder does before it releases m.m
		lost   bool
	}{
		{name: "reports a fault lost only once it holds m.m", holder: func(*Manager) error { return nil }, lost: true},
		{name: "reports nothing for a fault after a shutdown made while it waits", holder: func(m *Manager) error { return m.shutdown() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := NewManager()
			m.defaultURL = "wss://default"
			require.NoError(t, m.subscriptions.Add(&subscription.Subscription{Channel: "trades"}), "Add must not error")
			m.setState(connectedState)
			fault := fmt.Errorf("%w: %w", errDastardlyReason, errConnectionFault)
			var exp []any
			if tc.lost {
				exp = []any{ConnectionLost{URL: "wss://default", Subscriptions: m.subscriptions.List(), Err: fault}}
			}
			m.ReadMessageErrors <- fault
			m.m.Lock()
			unlock := sync.OnceFunc(m.m.Unlock)
			t.Cleanup(unlock) // Frees the observer if an assertion below ends the test while m.m is held
			done := make(chan bool, 1)
			go func() { done <- m.observeConnection(t.Context(), time.NewTimer(time.Hour)) }()
			require.Eventually(t, func() bool { return len(m.ReadMessageErrors) == 0 }, time.Minute, time.Millisecond, "observeConnection must read the fault")
			assert.Never(t, func() bool { return len(m.DataHandler.C) != 0 }, 100*time.Millisecond, time.Millisecond, "nothing should be reported while m.m is held")
			require.NoError(t, tc.holder(m), "the lock's holder must not error")
			unlock()
			select {
			case exit := <-done:
				assert.False(t, exit, "observeConnection should keep monitoring after a fault")
			case <-time.After(time.Minute):
				require.FailNow(t, "observeConnection must return once m.m is released")
			}
			assert.Equal(t, exp, drainReports(m), "only what the observer finds once it holds m.m should be reported, with the fault's cause")
			assert.False(t, m.IsConnected(), "the websocket should be shut down")
		})
	}
}

func TestConnectionReports(t *testing.T) {
	t.Parallel()

	t.Run("fault reports each setup lost and restored", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
			}))
			wsURL := "ws" + mock.URL[len("http"):] + "/ws"
			ws := NewManager()
			t.Cleanup(func() { cleanupManagerMonitors(t, ws) })
			setup := newDefaultSetup()
			setup.UseMultiConnectionManagement = true
			setup.ExchangeConfig.ConnectionMonitorDelay = time.Second
			require.NoError(t, ws.Setup(setup), "Setup must not error")
			ws.trafficTimeout = time.Hour

			filters := []string{"report-one", "report-two"}
			for _, filter := range filters {
				require.NoError(t, ws.SetupNewConnection(&ConnectionSetup{
					URL:           wsURL,
					MessageFilter: filter,
					Connector: func(ctx context.Context, conn Connection) error {
						return conn.Dial(ctx, dialer, nil, nil)
					},
					GenerateSubscriptions: func(context.Context) (subscription.List, error) {
						return subscription.List{{Channel: filter}}, nil
					},
					Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
						return ws.AddSuccessfulSubscriptions(conn, subs...)
					},
					Unsubscriber: func(context.Context, Connection, subscription.List) error { return nil },
					Handler:      func(context.Context, Connection, []byte) error { return nil },
				}), "SetupNewConnection must not error")
			}

			require.NoError(t, ws.Connect(t.Context()), "Connect must not error")
			requireNoConnectionReport(t, ws)

			fault := fmt.Errorf("%w: test fault", errConnectionFault)
			for _, setup := range ws.snapshotConnectionManager() {
				for _, conn := range ws.snapshotManagedConnections(setup) {
					require.NoError(t, conn.Shutdown(), "each test transport must be disconnected before notifying the monitor")
				}
			}
			ws.ReadMessageErrors <- fault

			downs := make(map[string]ConnectionLost, len(filters))
			for range filters {
				down := requireConnectionReport[ConnectionLost](t, ws)
				filter, ok := down.MessageFilter.(string)
				require.True(t, ok, "the down must carry the setup's message filter")
				downs[filter] = down
			}
			require.Len(t, downs, len(filters), "every delivering setup must be reported down")
			for _, filter := range filters {
				down, ok := downs[filter]
				require.True(t, ok, "each setup must be reported down")
				assert.Equal(t, wsURL, down.URL, "the down should name the setup URL")
				assert.ErrorIs(t, down.Err, errConnectionFault, "the down should carry the fault")
				require.Len(t, down.Subscriptions, 1, "the down must carry the setup's subscriptions")
				assert.Equal(t, filter, down.Subscriptions[0].Channel, "the down should carry the setup's channel")
			}

			ups := make(map[string]ConnectionRestored, len(filters))
			for range filters {
				up := requireConnectionReport[ConnectionRestored](t, ws)
				filter, ok := up.MessageFilter.(string)
				require.True(t, ok, "the up must carry the setup's message filter")
				ups[filter] = up
			}
			require.Len(t, ups, len(filters), "every reconnected setup must be reported up")
			for _, filter := range filters {
				up, ok := ups[filter]
				require.True(t, ok, "each setup must be reported up")
				assert.Equal(t, wsURL, up.URL, "the up should name the same URL as the down")
				require.Len(t, up.Subscriptions, 1, "the up must carry the setup's subscriptions")
				assert.Equal(t, filter, up.Subscriptions[0].Channel, "the up should carry the setup's channel")
				assert.GreaterOrEqual(t, up.Downtime, time.Duration(0), "the up should carry its downtime")
			}
			synctest.Wait()
			requireNoConnectionReport(t, ws)
		})
	})

	t.Run("traffic timeout reports each setup lost and restored", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
			}))
			wsURL := "ws" + mock.URL[len("http"):] + "/ws"
			ws := NewManager()
			t.Cleanup(func() { cleanupManagerMonitors(t, ws) })
			setup := newDefaultSetup()
			setup.UseMultiConnectionManagement = true
			setup.ExchangeConfig.ConnectionMonitorDelay = time.Second
			require.NoError(t, ws.Setup(setup), "Setup must not error")

			filters := []string{"timeout-one", "timeout-two"}
			for _, filter := range filters {
				require.NoError(t, ws.SetupNewConnection(&ConnectionSetup{
					PeerHeartbeatInterval: testTrafficTimeout / 2,
					URL:                   wsURL,
					MessageFilter:         filter,
					Connector: func(ctx context.Context, conn Connection) error {
						return conn.Dial(ctx, dialer, nil, nil)
					},
					GenerateSubscriptions: func(context.Context) (subscription.List, error) {
						return subscription.List{{Channel: filter}}, nil
					},
					Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
						return ws.AddSuccessfulSubscriptions(conn, subs...)
					},
					Unsubscriber: func(context.Context, Connection, subscription.List) error { return nil },
					Handler:      func(context.Context, Connection, []byte) error { return nil },
				}), "SetupNewConnection must not error")
			}

			require.NoError(t, ws.Connect(t.Context()), "Connect must not error")
			requireNoConnectionReport(t, ws)

			// Socket monitors may report their outages in different cycles. Each restoration must
			// follow the matching loss, independent of when the other setup times out.
			lost := make(map[any]bool)
			restored := make(map[any]bool)
			for range 2 * len(filters) {
				select {
				case payload := <-ws.DataHandler.C:
					switch report := payload.Data.(type) {
					case ConnectionLost:
						assert.ErrorIs(t, report.Err, errTrafficTimeout, "the loss should carry the traffic timeout")
						assert.Equal(t, wsURL, report.URL, "the loss should identify the setup URL")
						lost[report.MessageFilter] = true
					case ConnectionRestored:
						assert.True(t, lost[report.MessageFilter], "the loss should precede the matching restoration")
						assert.Equal(t, wsURL, report.URL, "the restoration should identify the setup URL")
						restored[report.MessageFilter] = true
					default:
						require.FailNowf(t, "unexpected report", "got %T", report)
					}
				case <-time.After(time.Minute):
					require.FailNow(t, "the timeout reports must arrive")
				}
			}
			for _, filter := range filters {
				assert.True(t, restored[filter], "each silent setup should be restored")
			}
		})
	})

	t.Run("restored waits for the lost subscriptions to return", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
			}))
			wsURL := "ws" + mock.URL[len("http"):] + "/ws"
			ws := NewManager()
			t.Cleanup(func() { cleanupManagerMonitors(t, ws) })
			setup := newDefaultSetup()
			setup.UseMultiConnectionManagement = true
			setup.ExchangeConfig.ConnectionMonitorDelay = time.Second
			require.NoError(t, ws.Setup(setup), "Setup must not error")
			ws.trafficTimeout = time.Hour

			failSubscriptions := &atomic.Bool{}
			addSetup := func(filter string, subscribe func(context.Context, Connection, subscription.List) error) {
				t.Helper()
				require.NoError(t, ws.SetupNewConnection(&ConnectionSetup{
					URL:           wsURL,
					MessageFilter: filter,
					Connector: func(ctx context.Context, conn Connection) error {
						return conn.Dial(ctx, dialer, nil, nil)
					},
					GenerateSubscriptions: func(context.Context) (subscription.List, error) {
						return subscription.List{{Channel: filter}}, nil
					},
					Subscriber:   subscribe,
					Unsubscriber: func(context.Context, Connection, subscription.List) error { return nil },
					Handler:      func(context.Context, Connection, []byte) error { return nil },
				}), "SetupNewConnection must not error")
			}
			addSetup("working", func(_ context.Context, conn Connection, subs subscription.List) error {
				return ws.AddSuccessfulSubscriptions(conn, subs...)
			})
			addSetup("failing", func(_ context.Context, conn Connection, subs subscription.List) error {
				if failSubscriptions.Load() {
					return errDastardlyReason
				}
				return ws.AddSuccessfulSubscriptions(conn, subs...)
			})

			require.NoError(t, ws.Connect(t.Context()), "Connect must not error")
			requireNoConnectionReport(t, ws)
			failSubscriptions.Store(true)
			for _, setup := range ws.snapshotConnectionManager() {
				for _, conn := range ws.snapshotManagedConnections(setup) {
					require.NoError(t, conn.Shutdown(), "each test transport must be disconnected before notifying the monitor")
				}
			}
			ws.ReadMessageErrors <- fmt.Errorf("%w: test fault", errConnectionFault)

			for range 2 {
				requireConnectionReport[ConnectionLost](t, ws)
			}

			working := requireConnectionReport[ConnectionRestored](t, ws)
			require.Equal(t, "working", working.MessageFilter, "only the setup with acknowledged subscriptions must be restored")
			require.Len(t, working.Subscriptions, 1, "the working setup must carry its subscription")
			assert.Equal(t, "working", working.Subscriptions[0].Channel, "the working setup should carry its original channel")
			synctest.Wait()
			requireNoConnectionReport(t, ws)

			failSubscriptions.Store(false)
			require.NoError(t, ws.FlushChannels(t.Context()), "the next flush must subscribe to the failed channel")
			recovered := requireConnectionReport[ConnectionRestored](t, ws)
			require.Equal(t, "failing", recovered.MessageFilter, "the later report must identify the recovered setup")
			require.Len(t, recovered.Subscriptions, 1, "the report must carry the recovered subscription")
			assert.Equal(t, "failing", recovered.Subscriptions[0].Channel, "the replacement should carry the original channel")
			requireNoConnectionReport(t, ws)
		})
	})

	t.Run("deliberate connect and shutdown report nothing", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
			}))
			wsURL := "ws" + mock.URL[len("http"):] + "/ws"
			ws := NewManager()
			t.Cleanup(func() { cleanupManagerMonitors(t, ws) })
			setup := newDefaultSetup()
			setup.UseMultiConnectionManagement = true
			setup.ExchangeConfig.ConnectionMonitorDelay = time.Second
			require.NoError(t, ws.Setup(setup), "Setup must not error")
			ws.trafficTimeout = time.Hour
			require.NoError(t, ws.SetupNewConnection(&ConnectionSetup{
				URL:           wsURL,
				MessageFilter: "deliberate",
				Connector: func(ctx context.Context, conn Connection) error {
					return conn.Dial(ctx, dialer, nil, nil)
				},
				GenerateSubscriptions: func(context.Context) (subscription.List, error) {
					return subscription.List{{Channel: "deliberate"}}, nil
				},
				Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
					return ws.AddSuccessfulSubscriptions(conn, subs...)
				},
				Unsubscriber: func(context.Context, Connection, subscription.List) error { return nil },
				Handler:      func(context.Context, Connection, []byte) error { return nil },
			}), "SetupNewConnection must not error")

			require.NoError(t, ws.Connect(t.Context()), "Connect must not error")
			requireNoConnectionReport(t, ws)
			require.NoError(t, ws.Shutdown(), "Shutdown must not error")
			requireNoConnectionReport(t, ws)
			require.NoError(t, ws.Connect(t.Context()), "Connect must not error after a deliberate shutdown")
			requireNoConnectionReport(t, ws)
		})
	})

	t.Run("single connection reports lost and restored", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
			}))
			wsURL := "ws" + mock.URL[len("http"):] + "/ws"
			const defaultURL = "wss://default.example/ws"
			ws := NewManager()
			t.Cleanup(func() { cleanupManagerMonitors(t, ws) })
			setup := newDefaultSetup()
			setup.DefaultURL = defaultURL
			setup.RunningURL = wsURL
			setup.ExchangeConfig.ConnectionMonitorDelay = time.Second
			setup.Subscriber = func(subs subscription.List) error {
				for _, sub := range subs {
					if err := ws.subscriptions.Add(sub); err != nil {
						return err
					}
				}
				return nil
			}
			require.NoError(t, ws.Setup(setup), "Setup must not error")
			ws.trafficTimeout = time.Hour
			require.NoError(t, ws.SetupNewConnection(&ConnectionSetup{URL: wsURL}), "SetupNewConnection must not error")

			var dials atomic.Int64
			ws.connector = func() error {
				if dials.Add(1) > 1 {
					if err := ws.SetWebsocketURL(wsURL+"?reconnect=1", false, false); err != nil {
						return err
					}
				}
				if err := ws.Conn.Dial(t.Context(), dialer, http.Header{}, nil); err != nil {
					return err
				}
				ws.Wg.Add(1)
				go ws.Reader(t.Context(), ws.Conn, func(context.Context, Connection, []byte) error { return nil })
				return nil
			}

			require.NoError(t, ws.Connect(t.Context()), "Connect must not error")
			requireNoConnectionReport(t, ws)
			ws.ReadMessageErrors <- fmt.Errorf("%w: test fault", errConnectionFault)

			down := requireConnectionReport[ConnectionLost](t, ws)
			assert.Equal(t, defaultURL, down.URL, "the down should name the default URL, not the running URL")
			assert.Nil(t, down.MessageFilter, "single-connection mode has no message filter")

			up := requireConnectionReport[ConnectionRestored](t, ws)
			assert.Equal(t, down.URL, up.URL, "the up should name the same connection as the down")
			assert.NotEqual(t, ws.GetWebsocketURL(), up.URL, "the running URL changed between the reports")
			require.Len(t, up.Subscriptions, 4, "the restored report must carry the subscriptions it holds")
			channels := make([]string, 0, len(up.Subscriptions))
			for _, sub := range up.Subscriptions {
				channels = append(channels, sub.Channel)
			}
			assert.ElementsMatch(t, []string{"TestSub", "TestSub2", "TestSub3", "TestSub4"}, channels, "the restored report should carry the subscriptions it holds")
			synctest.Wait()
			requireNoConnectionReport(t, ws)
		})
	})

	t.Run("single connection stalled subscription reports restored", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
			}))
			wsURL := "ws" + mock.URL[len("http"):] + "/ws"
			ws := NewManager()
			t.Cleanup(func() { cleanupManagerMonitors(t, ws) })
			setup := newDefaultSetup()
			setup.RunningURL = wsURL
			setup.ExchangeConfig.ConnectionMonitorDelay = time.Second
			stall := &atomic.Bool{}
			entered := make(chan struct{})
			release := make(chan struct{})
			releaseStall := sync.OnceFunc(func() { close(release) })
			t.Cleanup(releaseStall) // Runs before the manager cleanup registered above, as that waits for the stalled connect
			setup.Subscriber = func(subs subscription.List) error {
				if stall.CompareAndSwap(true, false) {
					close(entered)
					<-release
				}
				for _, sub := range subs {
					if err := ws.subscriptions.Add(sub); err != nil {
						return err
					}
				}
				return nil
			}
			require.NoError(t, ws.Setup(setup), "Setup must not error")
			ws.trafficTimeout = time.Second
			require.NoError(t, ws.SetupNewConnection(&ConnectionSetup{URL: wsURL}), "SetupNewConnection must not error")
			ws.connector = func() error {
				if err := ws.Conn.Dial(t.Context(), dialer, http.Header{}, nil); err != nil {
					return err
				}
				ws.Wg.Add(1)
				go ws.Reader(t.Context(), ws.Conn, func(context.Context, Connection, []byte) error { return nil })
				return nil
			}

			require.NoError(t, ws.Connect(t.Context()), "Connect must not error")
			requireNoConnectionReport(t, ws)
			stall.Store(true)
			ws.ReadMessageErrors <- fmt.Errorf("%w: test fault", errConnectionFault)

			requireConnectionReport[ConnectionLost](t, ws)

			select {
			case <-entered:
			case <-time.After(30 * time.Second):
				require.Fail(t, "the reconnect must reach its subscriber")
			}
			time.Sleep(2 * ws.trafficTimeout)
			requireNoConnectionReport(t, ws)

			releaseStall()
			restored := requireConnectionReport[ConnectionRestored](t, ws)
			assert.Equal(t, setup.DefaultURL, restored.URL, "the restored report should name the default URL")
			synctest.Wait()
			assert.True(t, ws.IsConnected(), "the restored websocket should not be shut down by a timeout from its stall")
			requireNoConnectionReport(t, ws)
		})
	})
}

func TestManagerMonitorTraffic(t *testing.T) { //nolint:tparallel // top-level parallel is safe; serial subtests limit websocket CI contention
	t.Parallel()

	newTimeoutSignal := func() <-chan time.Time {
		ch := make(chan time.Time, 1)
		ch <- time.Now()
		return ch
	}

	newManager := func() *Manager {
		return &Manager{
			verbose:      true,
			ShutdownC:    make(chan struct{}),
			TrafficAlert: make(chan struct{}, 1),
		}
	}

	t.Run("shutdown signal exits", func(t *testing.T) {
		ws := newManager()
		close(ws.ShutdownC)

		require.True(t, ws.observeTraffic(make(chan time.Time), nil))
	})

	t.Run("connecting keeps monitor alive", func(t *testing.T) {
		ws := newManager()
		ws.setState(connectingState)

		require.False(t, ws.observeTraffic(newTimeoutSignal(), nil))
	})

	t.Run("traffic keeps monitor alive", func(t *testing.T) {
		ws := newManager()
		ws.setState(connectedState)
		ws.TrafficAlert <- struct{}{}

		require.False(t, ws.observeTraffic(newTimeoutSignal(), nil))
	})

	t.Run("timeout invokes shutdown handler", func(t *testing.T) {
		ws := newManager()
		ws.setState(connectedState)

		shutdownCalled := false
		require.True(t, ws.observeTraffic(newTimeoutSignal(), func() {
			shutdownCalled = true
			ws.setState(disconnectedState)
		}))
		require.True(t, shutdownCalled, "timeout handler must be called when traffic is missing")
		require.Equal(t, disconnectedState, ws.state.Load())
	})

	t.Run("monitor traffic shell", func(t *testing.T) {
		ws := newManager()
		ws.trafficTimeout = time.Hour
		close(ws.ShutdownC)

		innerShell := ws.monitorTraffic(t.Context())
		require.True(t, innerShell())
	})

	for _, tc := range []struct {
		name   string
		holder func(*Manager) error // What the lock's holder does before it releases m.m
		lost   bool
	}{
		{name: "timeout reports the loss only once it holds m.m", holder: func(*Manager) error { return nil }, lost: true},
		{name: "timeout reports nothing after a shutdown made while it waits", holder: func(m *Manager) error { return m.shutdown() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := NewManager()
			m.defaultURL = "wss://default"
			require.NoError(t, m.subscriptions.Add(&subscription.Subscription{Channel: "trades"}), "Add must not error")
			m.setState(connectedState)
			var exp []any
			if tc.lost {
				exp = []any{ConnectionLost{URL: "wss://default", Subscriptions: m.subscriptions.List(), Err: errTrafficTimeout}}
			}
			m.m.Lock()
			unlock := sync.OnceFunc(m.m.Unlock)
			t.Cleanup(unlock) // Frees the timeout's shutdown if an assertion below ends the test while m.m is held
			require.True(t, m.monitorTraffic(t.Context())(), "a traffic timeout must end the traffic monitor")
			assert.Never(t, func() bool { return len(m.DataHandler.C) != 0 }, 100*time.Millisecond, time.Millisecond, "nothing should be reported while m.m is held")
			require.NoError(t, tc.holder(m), "the lock's holder must not error")
			unlock()
			if tc.lost {
				require.Eventually(t, func() bool { return !m.IsConnected() }, time.Minute, time.Millisecond, "the timeout must shut the websocket down")
			} else {
				assert.Never(t, func() bool { return len(m.DataHandler.C) != 0 }, 100*time.Millisecond, time.Millisecond, "nothing should be reported after the shutdown")
			}
			assert.Equal(t, exp, drainReports(m), "only what the timeout finds once it holds m.m should be reported")
		})
	}
}

func TestGetConnection(t *testing.T) {
	t.Parallel()
	var ws *Manager
	_, err := ws.GetConnection(nil)
	require.ErrorIs(t, err, common.ErrNilPointer)
	require.ErrorContains(t, err, fmt.Sprintf("%T", ws))

	ws = &Manager{}

	_, err = ws.GetConnection(nil)
	require.ErrorIs(t, err, common.ErrNilPointer)
	require.ErrorContains(t, err, "messageFilter")

	_, err = ws.GetConnection("testURL")
	require.ErrorIs(t, err, errCannotObtainOutboundConnection)

	ws.useMultiConnectionManagement = true

	_, err = ws.GetConnection("testURL")
	require.ErrorIs(t, err, ErrNotConnected)

	ws.setState(connectedState)

	_, err = ws.GetConnection("testURL")
	require.ErrorIs(t, err, ErrRequestRouteNotFound)

	ws.connectionManager = []*websocket{{
		setup: &ConnectionSetup{MessageFilter: "testURL", URL: "testURL"},
	}}

	_, err = ws.GetConnection("testURL")
	require.ErrorIs(t, err, ErrNotConnected)

	expected := &connection{subscriptions: subscription.NewStore()}
	expected.setConnectedStatus(true)
	ws.connectionManager[0].connections = []Connection{&connection{}, expected}

	conn, err := ws.GetConnection("testURL")
	require.NoError(t, err)
	assert.Same(t, expected, conn)
}

func TestTeardown(t *testing.T) {
	t.Parallel()
	for _, invalidate := range []bool{false, true} {
		t.Run("invalidate orderbooks "+strconv.FormatBool(invalidate), func(t *testing.T) {
			t.Parallel()
			m := NewManager()
			require.NoError(t, m.Orderbook.Setup(t.Name(), m.DataHandler, false), "Orderbook.Setup must not error")
			m.invalidateOrderbooksOnShutdown = invalidate
			p := currency.NewBTCUSDT()
			require.NoError(t, m.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{Exchange: t.Name(), Pair: p, Asset: asset.Spot, Bids: orderbook.Levels{{Price: 1, Amount: 1}}, LastUpdated: time.Now()}), "LoadSnapshot must not error")
			m.m.Lock()
			_, err := m.teardown()
			m.m.Unlock()
			require.NoError(t, err, "teardown must not error")
			_, err = m.Orderbook.GetOrderbook(p, asset.Spot)
			if invalidate {
				assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "teardown should invalidate the orderbooks the websocket loaded")
			} else {
				assert.NoError(t, err, "teardown should leave the orderbooks valid unless set to invalidate them")
			}
		})
	}
	t.Run("a snapshot a reader loads while teardown waits for it", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		require.NoError(t, m.Orderbook.Setup(t.Name(), m.DataHandler, false), "Orderbook.Setup must not error")
		m.invalidateOrderbooksOnShutdown = true
		m.setState(connectedState)
		p := currency.NewBTCUSDT()
		reading := make(chan struct{})
		release := sync.OnceFunc(func() { close(reading) })
		t.Cleanup(release)
		m.Wg.Go(func() {
			<-reading
			assert.NoError(t, m.Orderbook.LoadSnapshot(context.Background(), &orderbook.Book{Exchange: t.Name(), Pair: p, Asset: asset.Spot, Bids: orderbook.Levels{{Price: 1, Amount: 1}}, LastUpdated: time.Now()}), "the reader's snapshot should load")
		})
		torn := make(chan error, 1)
		go func() {
			m.m.Lock()
			_, err := m.teardown()
			m.m.Unlock()
			torn <- err
		}()
		// Teardown marks the manager disconnected once it has told its readers to stop, and then waits for them
		require.Eventually(t, func() bool { return !m.IsConnected() }, 5*time.Second, time.Millisecond, "teardown must disconnect the manager")
		release()
		select {
		case err := <-torn:
			require.NoError(t, err, "teardown must not error")
		case <-time.After(5 * time.Second):
			require.FailNow(t, "teardown must return once its reader has")
		}
		_, err := m.Orderbook.GetOrderbook(p, asset.Spot)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "teardown should invalidate a snapshot its reader loaded while it waited")
	})
}

func TestShutdown(t *testing.T) {
	t.Parallel()
	m := Manager{}
	m.setState(connectingState)
	require.ErrorIs(t, m.Shutdown(), errAlreadyReconnecting, "Shutdown must error correctly")
	m.setState(disconnectedState)
	require.ErrorIs(t, m.Shutdown(), ErrNotConnected, "Shutdown must error correctly")
	m.setState(connectedState)
	require.Panics(t, func() { _ = m.Shutdown() }, "Shutdown must panic on nil shutdown channel")
	m.ShutdownC = make(chan struct{})
	require.NoError(t, m.Shutdown(), "Shutdown must not error with no connections")
	m.setState(connectedState)
	m.Conn = &struct{ *connection }{&connection{}}
	m.AuthConn = &struct{ *connection }{&connection{}}
	require.ErrorIs(t, m.Shutdown(), common.ErrTypeAssertFailure, "Shutdown must error with unhandled connection type")

	mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler) }))

	wsURL := "ws" + mock.URL[len("http"):] + "/ws"
	conn, resp, err := dialer.DialContext(t.Context(), wsURL, nil)
	require.NoError(t, err, "DialContext must not error")
	defer resp.Body.Close()

	m.AuthConn = nil
	m.Conn = nil
	m.connectionManager = []*websocket{
		{connections: []Connection{&connection{Connection: nil, subscriptions: subscription.NewStore()}}},
		{connections: []Connection{&connection{Connection: conn, subscriptions: subscription.NewStore()}}},
	}
	m.setState(connectedState)
	require.NoError(t, m.Shutdown(), "Shutdown must not error with faulty connection in connectionManager")

	gwsConnAuth, respAuth, err := dialer.DialContext(t.Context(), wsURL, nil)
	require.NoError(t, err, "DialContext must not error")
	defer respAuth.Body.Close()

	gwsConnUnAuth, respUnAuth, err := dialer.DialContext(t.Context(), wsURL, nil)
	require.NoError(t, err, "DialContext must not error")
	defer respUnAuth.Body.Close()

	m.connectionManager = nil
	authConn := &connection{Connection: gwsConnAuth, shutdown: m.ShutdownC}
	m.AuthConn = authConn
	unauthConn := &connection{Connection: gwsConnUnAuth, shutdown: m.ShutdownC}
	m.Conn = unauthConn

	m.setState(connectedState)
	require.NoError(t, m.Shutdown(), "Shutdown must not error with good connections")

	require.Equal(t, m.ShutdownC, authConn.shutdown, "shutdown channels must be the same after original shutdown channel is closed")
	require.Equal(t, m.ShutdownC, unauthConn.shutdown, "shutdown channels must be the same after original shutdown channel is closed")
}

func TestShutdownLost(t *testing.T) {
	t.Parallel()

	newConnected := func(t *testing.T) *Manager {
		t.Helper()
		m := NewManager()
		m.defaultURL = "wss://default"
		require.NoError(t, m.subscriptions.Add(&subscription.Subscription{Channel: "trades"}), "Add must not error")
		m.setState(connectedState)
		return m
	}

	t.Run("reports the loss, then shuts down", func(t *testing.T) {
		t.Parallel()
		m := newConnected(t)
		exp := []any{ConnectionLost{URL: "wss://default", Subscriptions: m.subscriptions.List(), Err: errDastardlyReason}}
		require.NoError(t, m.shutdownLost(t.Context(), errDastardlyReason), "shutdownLost must not error")
		assert.Equal(t, exp, drainReports(m), "the loss should be reported with the subscriptions held before the shutdown")
		assert.False(t, m.IsConnected(), "shutdownLost should shut the websocket down")
	})

	t.Run("reports nothing when not connected", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		require.ErrorIs(t, m.shutdownLost(t.Context(), errDastardlyReason), ErrNotConnected, "shutdownLost must error when not connected")
		assert.Empty(t, drainReports(m), "shutdownLost should report nothing when not connected")
	})

	// A Connect holds m.m while it subscribes, then reports any loss restored. A loss reported outside the lock would land
	// at once, so a short wait is enough to catch it, and it can never land while the lock is held
	for _, tc := range []struct {
		name   string
		holder func(context.Context, *Manager) error // What the lock's holder does before it releases m.m
		lost   bool
		err    error
	}{
		{
			name: "waits for a Connect holding m.m",
			holder: func(ctx context.Context, m *Manager) error {
				m.reportConnectionRestored(ctx)
				return nil
			},
			lost: true,
		},
		{
			name:   "reports nothing after a Shutdown made while it waits",
			holder: func(_ context.Context, m *Manager) error { return m.shutdown() },
			err:    ErrNotConnected,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newConnected(t)
			var exp []any
			if tc.lost {
				exp = []any{ConnectionLost{URL: "wss://default", Subscriptions: m.subscriptions.List(), Err: errDastardlyReason}}
			}
			m.m.Lock()
			done := make(chan error, 1)
			go func() { done <- m.shutdownLost(t.Context(), errDastardlyReason) }()
			assert.Never(t, func() bool { return len(m.DataHandler.C) != 0 }, 100*time.Millisecond, time.Millisecond, "nothing should be reported while m.m is held")
			assert.NoError(t, tc.holder(t.Context(), m), "the lock's holder should not error")
			m.m.Unlock()
			select {
			case err := <-done:
				assert.ErrorIs(t, err, tc.err, "shutdownLost should return the expected error")
			case <-time.After(time.Minute):
				require.FailNow(t, "shutdownLost must return once m.m is released")
			}
			assert.Equal(t, exp, drainReports(m), "only what shutdownLost finds once it holds m.m should be reported")
			assert.False(t, m.IsConnected(), "the websocket should be shut down")
		})
	}
}

func TestCreateConnectAndSubscribeRecordsPartialSubscriptions(t *testing.T) {
	t.Parallel()

	mgr := NewManager()
	mgr.useMultiConnectionManagement = true
	server, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
	}))

	ws := &websocket{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{
		URL: "ws" + server.URL[len("http"):] + "/ws",
		Connector: func(ctx context.Context, conn Connection) error {
			return conn.Dial(ctx, dialer, nil, nil)
		},
		Subscriber: partialSubscriber(mgr),
		Handler:    func(context.Context, Connection, []byte) error { return nil },
	}}
	t.Cleanup(func() { cleanupManagedConnectionReaders(t, mgr, ws) })

	accepted := &subscription.Subscription{Channel: "accepted"}
	rejected := &subscription.Subscription{Channel: "rejected"}
	err := mgr.createConnectAndSubscribe(t.Context(), ws, subscription.List{accepted, rejected}, true)
	require.ErrorIs(t, err, ErrSubscriptionFailure, "subscriber error must bubble as subscription failure")
	require.ErrorIs(t, err, errSubscriptionRejected, "must include wrapped subscriber error")
	require.Len(t, ws.connections, 1, "connection must be tracked by websocket")
	connStore := ws.connections[0].Subscriptions()
	assert.NotNil(t, connStore.Get(accepted), "accepted subscription should be recorded against the connection")
	assert.Nil(t, connStore.Get(rejected), "rejected subscription should not be recorded against the connection")
	assert.Equal(t, 1, connStore.Len(), "connection store should only hold the accepted subscription")

	require.NoError(t, ws.connections[0].Shutdown())
	delete(mgr.connections, ws.connections[0])
	ws.connections = nil
	mgr.Wg.Wait()

	accepted = &subscription.Subscription{Channel: "accepted-again"}
	rejected = &subscription.Subscription{Channel: "missing"}
	ws.setup.Subscriber = func(_ context.Context, c Connection, subs subscription.List) error {
		return mgr.AddSuccessfulSubscriptions(c, subs[0])
	}
	err = mgr.createConnectAndSubscribe(t.Context(), ws, subscription.List{accepted, rejected}, true)
	require.ErrorIs(t, err, ErrSubscriptionFailure, "missing subscriptions must return subscription failure")
	require.ErrorIs(t, err, ErrSubscriptionsNotAdded, "missing subscriptions must return subs not added error")
	require.Len(t, ws.connections, 1, "connection must be tracked by websocket")
	connStore = ws.connections[0].Subscriptions()
	assert.NotNil(t, connStore.Get(accepted), "accepted subscription should be recorded against the connection")
	assert.Nil(t, connStore.Get(rejected), "missing subscription should not be recorded against the connection")
}
