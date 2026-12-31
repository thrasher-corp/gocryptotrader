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
	"os"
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

// newReportingManager returns a multi connection manager whose first setup holds no connection, and whose other two
// hold connections and a subscription of their own
func newReportingManager(t *testing.T) (m *Manager, idle, first, second *websocket) {
	t.Helper()
	newSetup := func(name string, connections int) *websocket {
		ws := &websocket{setup: &ConnectionSetup{URL: "wss://" + name, MessageFilter: name}, subscriptions: subscription.NewStore()}
		for range connections {
			ws.connections = append(ws.connections, &connection{})
		}
		if connections > 0 {
			require.NoError(t, ws.subscriptions.Add(&subscription.Subscription{Channel: name}), "Add must not error")
		}
		return ws
	}
	m = NewManager()
	m.useMultiConnectionManagement = true
	idle, first, second = newSetup("idle", 0), newSetup("first", 2), newSetup("second", 1)
	m.connectionManager = []*websocket{idle, first, second}
	return m, idle, first, second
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

	t.Run("multi connection reports each setup holding connections once until restored", func(t *testing.T) {
		t.Parallel()
		m, _, first, second := newReportingManager(t)
		exp := []any{
			ConnectionLost{URL: "wss://first", MessageFilter: "first", Subscriptions: first.subscriptions.List(), Err: errDastardlyReason},
			ConnectionLost{URL: "wss://second", MessageFilter: "second", Subscriptions: second.subscriptions.List(), Err: errDastardlyReason},
		}
		m.reportConnectionsLost(t.Context(), errDastardlyReason)
		m.reportConnectionsLost(t.Context(), errDastardlyReason)
		assert.Equal(t, exp, drainReports(m), "a loss should be reported once for each setup holding connections")
		m.reportConnectionsRestored(t.Context())
		drainReports(m)
		m.reportConnectionsLost(t.Context(), errDastardlyReason)
		assert.Equal(t, exp, drainReports(m), "a loss after a restore should be reported again")
	})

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

func TestReportSetupLost(t *testing.T) {
	t.Parallel()

	t.Run("reports the setup alone once until restored", func(t *testing.T) {
		t.Parallel()
		m, _, first, second := newReportingManager(t)
		exp := []any{ConnectionLost{URL: "wss://first", MessageFilter: "first", Subscriptions: first.subscriptions.List(), Err: errDastardlyReason}}
		m.reportSetupLost(t.Context(), first, errDastardlyReason)
		m.reportSetupLost(t.Context(), first, errDastardlyReason)
		assert.Equal(t, exp, drainReports(m), "a setup's loss should be reported once")
		assert.False(t, first.downSince.IsZero(), "the setup should be marked down")
		assert.True(t, second.downSince.IsZero(), "another setup should not be marked down")
		m.reportConnectionsRestored(t.Context())
		require.Len(t, drainReports(m), 1, "the setup must be reported restored")
		m.reportSetupLost(t.Context(), first, errDastardlyReason)
		assert.Equal(t, exp, drainReports(m), "a loss after a restore should be reported again")
	})

	t.Run("reports nothing for a setup holding no connections", func(t *testing.T) {
		t.Parallel()
		m, idle, _, _ := newReportingManager(t)
		m.reportSetupLost(t.Context(), idle, errDastardlyReason)
		assert.Empty(t, drainReports(m), "a setup holding no connections should not be reported lost")
		assert.True(t, idle.downSince.IsZero(), "a setup holding no connections should not be marked down")
	})

	t.Run("reports a setup holding connections but no subscriptions", func(t *testing.T) {
		t.Parallel()
		m, _, _, second := newReportingManager(t)
		second.subscriptions.Clear()
		m.reportSetupLost(t.Context(), second, errDastardlyReason)
		exp := []any{ConnectionLost{URL: "wss://second", MessageFilter: "second", Subscriptions: second.subscriptions.List(), Err: errDastardlyReason}}
		assert.Equal(t, exp, drainReports(m), "a setup holding connections without subscriptions should be reported lost")
		assert.False(t, second.downSince.IsZero(), "a setup holding connections without subscriptions should be marked down")
	})

	t.Run("reports a subscription being resubscribed", func(t *testing.T) {
		t.Parallel()
		m, _, first, _ := newReportingManager(t)
		subs := first.subscriptions.List()
		require.Len(t, subs, 1, "the setup must hold a subscription")
		// ResubscribeToChannel sets this state before it unsubscribes, so a connection can drop with a subscription in it
		require.NoError(t, subs[0].SetState(subscription.ResubscribingState), "SetState must not error")
		m.reportSetupLost(t.Context(), first, errDastardlyReason)
		exp := []any{ConnectionLost{URL: "wss://first", MessageFilter: "first", Subscriptions: subs, Err: errDastardlyReason}}
		assert.Equal(t, exp, drainReports(m), "a loss should report a subscription being resubscribed, which the setup still holds")
	})

	t.Run("marks the setup down when the report cannot be relayed", func(t *testing.T) {
		t.Parallel()
		m, _, first, _ := newReportingManager(t)
		m.DataHandler = stream.NewRelay(1)
		require.NoError(t, m.DataHandler.Send(t.Context(), struct{}{}), "DataHandler must accept the saturation payload")
		m.reportSetupLost(t.Context(), first, errDastardlyReason)
		assert.Equal(t, []any{struct{}{}}, drainReports(m), "the full relay should hold only what it held")
		assert.False(t, first.downSince.IsZero(), "the setup should be marked down though its report was dropped")
	})
}

func TestReportConnectionsRestored(t *testing.T) {
	t.Parallel()

	t.Run("reports each lost setup once it holds connections, with its own downtime", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, idle, first, second := newReportingManager(t)
			m.reportConnectionsRestored(t.Context())
			require.Empty(t, drainReports(m), "setups never lost must not be reported restored")
			secondConnections := second.connections
			second.connections = nil
			m.reportConnectionsLost(t.Context(), errDastardlyReason)
			time.Sleep(10 * time.Second)
			second.connections = secondConnections
			m.reportConnectionsLost(t.Context(), errDastardlyReason)
			time.Sleep(20 * time.Second)
			idle.connections = []Connection{&connection{}}
			m.reportConnectionsLost(t.Context(), errDastardlyReason)
			require.Len(t, drainReports(m), 3, "each setup must be reported lost once")

			idle.connections = nil // As if its reconnect generated no subscriptions and left it without a connection
			time.Sleep(60 * time.Second)
			m.reportConnectionsRestored(t.Context())
			m.reportConnectionsRestored(t.Context())
			exp := []any{
				ConnectionRestored{URL: "wss://first", MessageFilter: "first", Subscriptions: first.subscriptions.List(), Downtime: 90 * time.Second},
				ConnectionRestored{URL: "wss://second", MessageFilter: "second", Subscriptions: second.subscriptions.List(), Downtime: 80 * time.Second},
			}
			assert.Equal(t, exp, drainReports(m), "each lost setup holding connections should be reported restored once")

			idle.connections = []Connection{&connection{}}
			time.Sleep(15 * time.Second)
			m.reportConnectionsRestored(t.Context())
			exp = []any{ConnectionRestored{URL: "wss://idle", MessageFilter: "idle", Subscriptions: idle.subscriptions.List(), Downtime: 75 * time.Second}}
			assert.Equal(t, exp, drainReports(m), "a lost setup should be reported restored once it holds connections again")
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
						assert.False(t, ws.IsConnected(), "a failed authenticated only connection should stop the public ones")
						return
					}
					require.NoError(t, err, "Connect must skip an authenticated only connection without authentication")
					assert.Zero(t, authenticatedDials.Load(), "the authenticated only connection should not be dialled")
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
	err := mgr.createConnectAndSubscribe(t.Context(), ws, subs)
	require.ErrorIs(t, err, common.ErrFatal, "must return fatal error when exceeding max subscriptions")
	assert.ErrorIs(t, err, errSubscriptionsExceedsLimit, "should return the subscriptions exceeds limit error")

	mgr.MaxSubscriptionsPerConnection = 0
	ws.setup.Connector = func(context.Context, Connection) error { return errConnectionFault }
	err = mgr.createConnectAndSubscribe(t.Context(), ws, subs)
	require.ErrorIs(t, err, common.ErrFatal, "must return fatal error when calling ws.setup.Connector")
	assert.ErrorIs(t, err, errConnectionFault, "should return the correct error when calling ws.setup.Connector")

	ws.setup.Connector = func(context.Context, Connection) error { return nil }
	err = mgr.createConnectAndSubscribe(t.Context(), ws, subs)
	require.ErrorIs(t, err, common.ErrFatal, "must return fatal error when not connected after a potential failed ws.setup.Connector call")
	assert.ErrorIs(t, err, ErrNotConnected, "should signal connection not established")

	wsURL, dialer, openConnections := newConnectionCountingServer(t)

	ws.setup.URL = wsURL
	ws.setup.Handler = func(context.Context, Connection, []byte) error { return nil }
	ws.setup.Connector = func(ctx context.Context, conn Connection) error {
		return conn.Dial(ctx, dialer, nil, nil)
	}
	ws.setup.Authenticate = func(context.Context, Connection) error { return errConnectionFault }
	mgr.SetCanUseAuthenticatedEndpoints(true)

	err = mgr.createConnectAndSubscribe(t.Context(), ws, subs)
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
	err = mgr.createConnectAndSubscribe(t.Context(), ws, subs)
	require.ErrorIs(t, err, common.ErrFatal, "subscriptions not required must error when subscriptions are provided")
	require.ErrorIs(t, err, ErrSubscriptionFailure, "subscriptions not required must error when subscriptions are provided")
	require.Len(t, ws.connections, 1, "connection must be tracked by websocket")
	require.Len(t, mgr.connections, 1, "websocket connection association must be tracked by manager")
	require.Equal(t, mgr.connections[ws.connections[0]], ws, "manager connections map must track the websocket owner")
	require.NoError(t, ws.connections[0].Shutdown())
	delete(mgr.connections, ws.connections[0])
	ws.connections = nil
	mgr.Wg.Wait()

	err = mgr.createConnectAndSubscribe(t.Context(), ws, nil)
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
	err = mgr.createConnectAndSubscribe(t.Context(), ws, subs)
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
	err = mgr.createConnectAndSubscribe(t.Context(), ws, subs)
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
	err = mgr.createConnectAndSubscribe(t.Context(), ws, subs)
	require.NoError(t, err, "createConnectAndSubscribe must succeed")
	require.Len(t, ws.connections, 1, "connection must be tracked by websocket")
	require.Len(t, mgr.connections, 1, "websocket connection association must be tracked by manager")
	require.Equal(t, mgr.connections[ws.connections[0]], ws, "manager connections map must track the websocket owner")
	require.Len(t, ws.connections[0].Subscriptions().List(), len(subs), "connection subscription store must mirror websocket store")
	require.NoError(t, ws.connections[0].Shutdown())
	delete(mgr.connections, ws.connections[0])
	ws.connections = nil
	mgr.Wg.Wait()

	t.Run("connection subscription limit overrides manager limit", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.MaxSubscriptionsPerConnection = 1
		ws := &websocket{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{
			MaxSubscriptions: 2,
			Connector:        func(context.Context, Connection) error { return errConnectionFault },
		}}
		err := m.createConnectAndSubscribe(t.Context(), ws, subscription.List{{Channel: "one"}, {Channel: "two"}})
		assert.ErrorIs(t, err, errConnectionFault, "should allow a larger connection limit and reach the connector")

		m.MaxSubscriptionsPerConnection = 0
		ws.setup.MaxSubscriptions = 1
		err = m.createConnectAndSubscribe(t.Context(), ws, subscription.List{{Channel: "one"}, {Channel: "two"}})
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
		err := m.createConnectAndSubscribe(t.Context(), ws, subscription.List{{Channel: "one"}, {Channel: "two"}})
		require.ErrorIs(t, err, common.ErrFatal, "must return fatal error when exceeding a connection limit below the manager's")
		assert.ErrorIs(t, err, errSubscriptionsExceedsLimit, "should enforce a connection limit below the manager's")
	})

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

		require.NoError(t, m.createConnectAndSubscribe(t.Context(), ws, subscription.List{first, second}), "createConnectAndSubscribe must not error")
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

	t.Run("authenticated only optional setup", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name          string
			authenticated bool
		}{
			{name: "without authentication"},
			{name: "with authentication", authenticated: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				wsURL, dial := lifecycleTestServer(t)
				var dials, logins atomic.Int32
				var m *Manager
				account := lifecycleTestSetup(&m, wsURL, "account", func(ctx context.Context, conn Connection) error {
					dials.Add(1)
					return dial(ctx, conn)
				}, func(context.Context) (subscription.List, error) {
					return subscription.List{{Channel: "account"}}, nil
				})
				account.Optional, account.AuthenticatedOnly = true, true
				account.Authenticate = func(context.Context, Connection) error {
					logins.Add(1)
					return nil
				}
				m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", dial, func(context.Context) (subscription.List, error) {
					return subscription.List{{Channel: "public"}}, nil
				}), account)
				m.SetCanUseAuthenticatedEndpoints(tc.authenticated)
				optional := m.connectionManager[1]
				dueAt := time.Now().Add(-time.Second)
				optional.retryFailures, optional.retryAt = 2, dueAt

				err, ok := lifecycleWithin(t, func() error { return m.Connect(t.Context()) })
				require.True(t, ok, "Connect must return within five seconds")
				require.NoError(t, err, "Connect must not error")
				assert.Len(t, m.snapshotManagedConnections(m.connectionManager[0]), 1, "Connect should connect the public setup")
				if !tc.authenticated {
					assert.Zero(t, dials.Load(), "Connect should not dial an authenticated only setup without authentication")
					assert.Zero(t, logins.Load(), "Connect should not log in for an authenticated only setup without authentication")
					assert.Empty(t, m.snapshotManagedConnections(optional), "Connect should not connect an authenticated only setup without authentication")
					_, err = lifecycleAccountConnection(t, m)
					assert.ErrorIs(t, err, ErrNotConnected, "GetConnection should not return a connection for an authenticated only setup without authentication")
					assert.Equal(t, 2, optional.retryFailures, "Connect should keep a skipped setup's failures")
					assert.Equal(t, dueAt, optional.retryAt, "Connect should keep a skipped setup's retry time")
					return
				}
				assert.Equal(t, int32(1), dials.Load(), "Connect should dial an authenticated only setup with authentication")
				assert.Equal(t, int32(1), logins.Load(), "Connect should log in on the connection of an authenticated only setup")
				conns := m.snapshotManagedConnections(optional)
				require.Len(t, conns, 1, "Connect must connect an authenticated only setup with authentication")
				conn, err := lifecycleAccountConnection(t, m)
				require.NoError(t, err, "GetConnection must not error for an authenticated only setup connected with authentication")
				assert.Same(t, conns[0], conn, "GetConnection should return the authenticated only setup's connection")
				assert.Zero(t, optional.retryFailures, "Connect should clear the failures of a setup it connected")
				assert.Zero(t, optional.retryAt, "Connect should clear the retry time of a setup it connected")
			})
		}
	})

	// Tracking subscriptions on a setup's existing connections fails, before the setup's subscriptions are batched and
	// for a later batch, which Connect reports as subscription errors
	t.Run("failures to track subscriptions", func(t *testing.T) {
		t.Parallel()
		refuse := func(context.Context, Connection, subscription.List) (remaining, tracked subscription.List, err error) {
			return nil, nil, errDastardlyReason
		}
		t.Run("existing connection", func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleTestServer(t)
			var m *Manager
			setup := lifecycleTestSetup(&m, wsURL, "feeds", dial, func(context.Context) (subscription.List, error) {
				return subscription.List{{Channel: "feeds"}}, nil
			})
			setup.TrackOnExistingConnection = refuse
			m = newLifecycleTestManager(t, setup)
			m.trackConnection(&fakeConnection{subscriptions: subscription.NewStore()}, m.connectionManager[0])

			assert.ErrorIs(t, m.Connect(t.Context()), errDastardlyReason, "Connect should report a failure to track subscriptions on an existing connection")
			assert.True(t, m.IsConnected(), "Connect should stay connected after a subscription error")
			assert.Len(t, m.snapshotManagedConnections(m.connectionManager[0]), 1, "Connect should dial nothing for subscriptions it failed to track")
		})
		t.Run("later batch", func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleTestServer(t)
			first, second := &subscription.Subscription{Channel: "first"}, &subscription.Subscription{Channel: "second"}
			var m *Manager
			setup := lifecycleTestSetup(&m, wsURL, "feeds", dial, func(context.Context) (subscription.List, error) {
				return subscription.List{first, second}, nil
			})
			setup.TrackOnExistingConnection = refuse
			m = newLifecycleTestManager(t, setup)
			m.MaxSubscriptionsPerConnection = 1

			assert.ErrorIs(t, m.Connect(t.Context()), errDastardlyReason, "Connect should report a failure to track a later batch on the first connection")
			assert.True(t, m.IsConnected(), "Connect should stay connected after a subscription error")
			assert.Len(t, m.snapshotManagedConnections(m.connectionManager[0]), 1, "Connect should dial no connection for a batch it failed to track")
			assert.NotNil(t, m.connectionManager[0].subscriptions.Get(first), "Connect should subscribe the first batch")
			assert.Nil(t, m.connectionManager[0].subscriptions.Get(second), "Connect should not subscribe a batch it failed to track")
		})
	})

	t.Run("optional setup retried at its retry time", func(t *testing.T) {
		t.Parallel()
		// The clock stands still in the bubble, so Connect runs at the very time the setup's retry is due
		synctest.Test(t, func(t *testing.T) {
			time.Sleep(250 * time.Millisecond) // Off the whole second a bubble starts on, so a clock cut to one is seen
			var m *Manager
			var dials atomic.Int32
			optional := lifecycleTestSetup(&m, "ws://localhost/unreachable", "account", func(context.Context, Connection) error {
				dials.Add(1)
				return errDastardlyReason
			}, func(context.Context) (subscription.List, error) { return channelSubscriptions("account"), nil })
			optional.Optional = true
			m = newLifecycleTestManager(t, optional)
			ws := m.connectionManager[0]
			ws.retryFailures, ws.retryAt = 1, time.Now()
			require.NoError(t, m.Connect(t.Context()), "Connect must not error for an optional setup's failure")
			assert.Equal(t, int32(1), dials.Load(), "Connect should dial an optional setup at its retry time")
		})
	})

	// The reconnection after a loss would otherwise wait for the setup's host, which may still not answer
	t.Run("optional setup lost before a required one", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleTestServer(t)
		var m *Manager
		var refused string
		dials := make(map[string]int)
		setup := func(filter string, optional bool) *ConnectionSetup {
			s := lifecycleTestSetup(&m, wsURL, filter, func(ctx context.Context, conn Connection) error {
				dials[filter]++
				if filter == refused {
					return errDastardlyReason
				}
				return dial(ctx, conn)
			}, func(context.Context) (subscription.List, error) { return channelSubscriptions(filter), nil })
			s.Optional = optional
			return s
		}
		m = newLifecycleTestManager(t, setup("public", false), setup("lost", true), setup("connected", true))
		connect := func() error {
			m.connectionManager[1].retryAt = time.Time{} // So its retry time never prevents a dial
			return m.Connect(t.Context())
		}
		require.NoError(t, connect(), "Connect must not error")
		lost := m.snapshotManagedConnections(m.connectionManager[1])
		require.Len(t, lost, 1, "Connect must connect the optional setup")
		require.True(t, m.isolateConnectionFault(t.Context(), &connectionFaultError{connection: lost[0], err: errConnectionFault}), "isolateConnectionFault must handle an optional setup's fault")
		require.NoError(t, m.shutdownLost(t.Context(), errTrafficTimeout), "shutdownLost must not error")
		refused = "public"
		require.ErrorIs(t, connect(), errDastardlyReason, "Connect must return a required setup's failure")
		refused = ""
		require.NoError(t, connect(), "Connect must not error once the required setup connects")
		assert.Equal(t, map[string]int{"public": 3, "lost": 1, "connected": 2}, dials, "Connect should leave only the optional setup that had been lost to its retry until the reconnection")

		require.NoError(t, m.Shutdown(), "Shutdown must not error")
		require.NoError(t, connect(), "Connect must not error")
		assert.Equal(t, 2, dials["lost"], "Connect should dial an optional setup due a retry when it is not reconnecting after a loss")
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

		err := NewManager().createConnectAndSubscribe(t.Context(), ws, nil)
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

		err := NewManager().createConnectAndSubscribe(t.Context(), ws, nil)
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
			URL: "ws" + mock.URL[len("http"):] + "/ws",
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

		// Traffic arrives well inside the timeout, which a single traffic monitor accepts indefinitely
		for range 5 {
			time.Sleep(ws.trafficTimeout * 6 / 10)
			select {
			case ws.TrafficAlert <- struct{}{}:
			default:
			}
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

func TestManagerSetProxyAddress(t *testing.T) {
	t.Parallel()

	t.Run("waits for connectMu", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		require.NoError(t, lifecycleAfterConnectMu(t, m, func() error { return m.SetProxyAddress(t.Context(), "https://192.168.0.1:1337") }), "SetProxyAddress must not error")
		assert.Equal(t, "https://192.168.0.1:1337", m.GetProxyAddress(), "SetProxyAddress should set the proxy")
	})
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
			MessageType: gws.TextMessage,
			Message:     []byte(Ping),
			Delay:       200 * time.Millisecond,
		})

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

	t.Run("waits for connectMu", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		require.NoError(t, m.Setup(newDefaultSetup()), "Setup must not error")
		require.NoError(t, lifecycleAfterConnectMu(t, m, func() error { return m.SetupNewConnection(&ConnectionSetup{URL: "urlstring"}) }), "SetupNewConnection must not error")
		assert.NotNil(t, m.Conn, "SetupNewConnection should set the connection")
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
	var unset *connection
	assert.NoError(t, unset.Shutdown(), "Shutdown should not error for a nil connection")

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
		ResponseMaxLimit: time.Second * 5,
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

			// No traffic arrives, so the traffic monitor must report every setup down, and the connection monitor must
			// reconnect and report them up once subscribed again.
			for range filters {
				down := requireConnectionReport[ConnectionLost](t, ws)
				assert.ErrorIs(t, down.Err, errTrafficTimeout, "the down should carry the traffic timeout")
				assert.Equal(t, wsURL, down.URL, "the down should name the setup URL")
			}
			for range filters {
				up := requireConnectionReport[ConnectionRestored](t, ws)
				assert.Equal(t, wsURL, up.URL, "the up should name the same URL as the down")
			}
		})
	})

	t.Run("restored carries current subscriptions", func(t *testing.T) {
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
			ws.ReadMessageErrors <- fmt.Errorf("%w: test fault", errConnectionFault)

			for range 2 {
				requireConnectionReport[ConnectionLost](t, ws)
			}

			restored := make(map[string]ConnectionRestored, 2)
			for range 2 {
				report := requireConnectionReport[ConnectionRestored](t, ws)
				filter, ok := report.MessageFilter.(string)
				require.True(t, ok, "the restored report must carry the setup's message filter")
				restored[filter] = report
			}
			require.Len(t, restored, 2, "the setup that failed its subscription must still be reported restored")
			require.Len(t, restored["working"].Subscriptions, 1, "the working setup must carry its subscription")
			assert.Equal(t, "working", restored["working"].Subscriptions[0].Channel, "the working setup should carry its subscription")
			assert.Empty(t, restored["failing"].Subscriptions, "the restored report should carry only the subscriptions the setup holds now")
			synctest.Wait()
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

	t.Run("optional setup fault reports it alone lost and restored", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			time.Sleep(250 * time.Millisecond) // Off the whole second a bubble starts on, so a clock cut to one is seen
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
			for _, filter := range []string{"required", "optional"} {
				require.NoError(t, ws.SetupNewConnection(&ConnectionSetup{
					URL:           wsURL,
					MessageFilter: filter,
					Optional:      filter == "optional",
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
			required, optional := ws.connectionManager[0], ws.connectionManager[1]
			requiredConnections, optionalConnections := ws.snapshotManagedConnections(required), ws.snapshotManagedConnections(optional)
			require.Len(t, requiredConnections, 1, "Connect must connect the required setup")
			require.Len(t, optionalConnections, 1, "Connect must connect the optional setup")
			ws.ReadMessageErrors <- &connectionFaultError{connection: optionalConnections[0], err: fmt.Errorf("%w: test fault", errConnectionFault)}

			down := requireConnectionReport[ConnectionLost](t, ws)
			assert.Equal(t, "optional", down.MessageFilter, "only the optional setup should be reported lost")
			assert.ErrorIs(t, down.Err, errConnectionFault, "the down should carry the fault")
			require.Len(t, down.Subscriptions, 1, "the down must carry the setup's subscriptions")
			assert.Equal(t, "optional", down.Subscriptions[0].Channel, "the down should carry the setup's channel")

			// The monitor's retry reconnects the optional setup once its first retry delay, the monitor delay, has passed
			up := requireConnectionReport[ConnectionRestored](t, ws)
			assert.Equal(t, "optional", up.MessageFilter, "the optional setup should be reported restored")
			assert.Equal(t, wsURL, up.URL, "the up should name the same URL as the down")
			require.Len(t, up.Subscriptions, 1, "the up must carry the setup's subscriptions")
			assert.Equal(t, "optional", up.Subscriptions[0].Channel, "the up should carry the setup's channel")
			assert.Equal(t, time.Second, up.Downtime, "the up should carry the time from the loss to the retry")
			synctest.Wait()
			requireNoConnectionReport(t, ws)
			assert.Equal(t, requiredConnections, ws.snapshotManagedConnections(required), "the required setup's connection should stay up")
		})
	})
}

func TestMonitorTraffic(t *testing.T) { //nolint:tparallel // top-level parallel is safe; serial subtests limit websocket CI contention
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
	ws.connectionManager[0].connections = []Connection{expected}

	conn, err := ws.GetConnection("testURL")
	require.NoError(t, err)
	assert.Same(t, expected, conn)

	t.Run("setup with several connections", func(t *testing.T) {
		t.Parallel()
		first, second := &connection{}, &connection{}
		m := &Manager{
			useMultiConnectionManagement: true,
			connectionManager: []*websocket{{
				setup:       &ConnectionSetup{MessageFilter: "testURL"},
				connections: []Connection{first, second},
			}},
		}
		m.setState(connectedState)
		second.setConnectedStatus(true)
		_, err := m.GetConnection("testURL")
		assert.ErrorIs(t, err, ErrNotConnected, "GetConnection should return no connection once the setup's first has been lost")
		first.setConnectedStatus(true)
		second.setConnectedStatus(false)
		conn, err := m.GetConnection("testURL")
		require.NoError(t, err, "GetConnection must not error while the setup's first connection is up")
		assert.Same(t, first, conn, "GetConnection should return the setup's first connection")
	})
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
	t.Cleanup(func() { assert.NoError(t, resp.Body.Close(), "handshake response should close") })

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
	t.Cleanup(func() { assert.NoError(t, respAuth.Body.Close(), "handshake response should close") })

	gwsConnUnAuth, respUnAuth, err := dialer.DialContext(t.Context(), wsURL, nil)
	require.NoError(t, err, "DialContext must not error")
	t.Cleanup(func() { assert.NoError(t, respUnAuth.Body.Close(), "handshake response should close") })

	m.connectionManager = nil
	authConn := &connection{Connection: gwsConnAuth, shutdown: m.ShutdownC}
	m.AuthConn = authConn
	unauthConn := &connection{Connection: gwsConnUnAuth, shutdown: m.ShutdownC}
	m.Conn = unauthConn

	m.setState(connectedState)
	require.NoError(t, m.Shutdown(), "Shutdown must not error with good connections")

	require.Equal(t, m.ShutdownC, authConn.shutdown, "shutdown channels must be the same after original shutdown channel is closed")
	require.Equal(t, m.ShutdownC, unauthConn.shutdown, "shutdown channels must be the same after original shutdown channel is closed")

	t.Run("waits for connectMu", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.setState(connectedState)
		require.NoError(t, lifecycleAfterConnectMu(t, m, m.Shutdown), "Shutdown must not error")
		assert.False(t, m.IsConnected(), "Shutdown should shut the websocket down")
	})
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

	t.Run("waits for connectMu", func(t *testing.T) {
		t.Parallel()
		m := newConnected(t)
		require.NoError(t, lifecycleAfterConnectMu(t, m, func() error { return m.shutdownLost(t.Context(), errDastardlyReason) }), "shutdownLost must not error")
		assert.False(t, m.IsConnected(), "shutdownLost should shut the websocket down")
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
	err := mgr.createConnectAndSubscribe(t.Context(), ws, subscription.List{accepted, rejected})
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
	err = mgr.createConnectAndSubscribe(t.Context(), ws, subscription.List{accepted, rejected})
	require.ErrorIs(t, err, ErrSubscriptionFailure, "missing subscriptions must return subscription failure")
	require.ErrorIs(t, err, ErrSubscriptionsNotAdded, "missing subscriptions must return subs not added error")
	require.Len(t, ws.connections, 1, "connection must be tracked by websocket")
	connStore = ws.connections[0].Subscriptions()
	assert.NotNil(t, connStore.Get(accepted), "accepted subscription should be recorded against the connection")
	assert.Nil(t, connStore.Get(rejected), "missing subscription should not be recorded against the connection")
}

// lifecycleTestServer returns an echo server's websocket URL and a connector dialling it. Its handlers are awaited when
// the test ends, as the test server does not wait for upgraded connections; a client still open then is shut down, so its
// handler does not outlive the test
func lifecycleTestServer(t *testing.T) (wsURL string, dial func(context.Context, Connection) error) {
	t.Helper()
	var handlers sync.WaitGroup
	var clientsMu sync.Mutex
	var clients []Connection
	mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handlers.Add(1)
		defer handlers.Done()
		mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
	}))
	handlersReturn := func() bool {
		_, ok := lifecycleWithin(t, func() struct{} { handlers.Wait(); return struct{}{} })
		return ok
	}
	t.Cleanup(func() {
		if handlersReturn() {
			return
		}
		assert.Fail(t, "the server's websocket handlers should return once the test's connections have closed")
		clientsMu.Lock()
		for _, c := range clients {
			_ = c.Shutdown()
		}
		clientsMu.Unlock()
		if !handlersReturn() {
			assert.Fail(t, "the server's websocket handlers should return once their clients are shut down")
		}
	})
	return "ws" + mock.URL[len("http"):] + "/ws", func(ctx context.Context, conn Connection) error {
		if err := conn.Dial(ctx, dialer, nil, nil); err != nil {
			return err
		}
		clientsMu.Lock()
		clients = append(clients, conn)
		clientsMu.Unlock()
		return nil
	}
}

// lifecycleDropServer returns a server's websocket URL and a connector dialling it; the server closes a connection that
// sends "drop", as a venue dropping it would
func lifecycleDropServer(t *testing.T) (wsURL string, dial func(context.Context, Connection) error) {
	t.Helper()
	mock, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(_ testing.TB, p []byte, c *gws.Conn) error {
		if string(p) == "drop" {
			return c.Close()
		}
		return nil
	}))
	return "ws" + mock.URL[len("http"):] + "/ws", func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) }
}

// newLifecycleTestManager returns a multi-connection manager with the given setups, and an hour's monitor delay and
// traffic timeout. Its connection monitor never starts, so tests drive optional retries themselves, and it shuts down
// when the test ends
func newLifecycleTestManager(t *testing.T, setups ...*ConnectionSetup) *Manager {
	t.Helper()
	m := NewManager()
	m.connectionMonitorRunning.Store(true)
	t.Cleanup(func() {
		m.setEnabled(false)
		// Bounded, as a manager left holding its lock by a failed test would otherwise block the cleanup
		err, ok := lifecycleWithin(t, func() error {
			err := m.Shutdown()
			m.Wg.Wait()
			return err
		})
		if !ok {
			assert.Fail(t, "Shutdown should return within five seconds")
		} else if err != nil {
			assert.ErrorIs(t, err, ErrNotConnected, "Shutdown should succeed or find the manager disconnected")
		}
	})
	setup := newDefaultSetup()
	setup.UseMultiConnectionManagement = true
	setup.ExchangeConfig.ConnectionMonitorDelay = time.Hour
	// A lull in traffic would otherwise shut the manager down mid-test, as newDefaultSetup's traffic timeout is a second
	setup.ExchangeConfig.WebsocketTrafficTimeout = time.Hour
	require.NoError(t, m.Setup(setup), "Setup must not error")
	for _, s := range setups {
		require.NoError(t, m.SetupNewConnection(s), "SetupNewConnection must not error")
	}
	return m
}

// lifecycleWithin returns what call returns, and false once call has not returned within five seconds: shutting the
// manager down waits for its readers while holding the manager's lock, so a reader that never reports it has stopped
// would otherwise block the test until go test's timeout. If the test needs the state as call saw it,
// have call return a snapshot
func lifecycleWithin[T any](t *testing.T, call func() T) (T, bool) {
	t.Helper()
	result := make(chan T, 1)
	go func() { result <- call() }()
	select {
	case r := <-result:
		return r, true
	case <-time.After(5 * time.Second):
		var zero T
		return zero, false
	}
}

// lifecycleLock takes the manager's locks in the order connect's callers do, and returns a function that releases them
func lifecycleLock(m *Manager) (unlock func()) {
	m.connectMu.Lock()
	m.m.Lock()
	return func() {
		m.m.Unlock()
		m.connectMu.Unlock()
	}
}

// lifecycleFree reports whether m.m is free whenever it is tried over some 50 ms, as holding it while waiting for
// connectMu could deadlock
func lifecycleFree(m *Manager) bool {
	for range 50 {
		if !m.m.TryLock() {
			return false
		}
		m.m.Unlock()
		time.Sleep(time.Millisecond)
	}
	return true
}

// lifecycleAfterConnectMu returns what call returns, failing the test unless call waits for connectMu, which a retry or a
// flush holds while it waits for a host, and leaves m.m free for GetConnection meanwhile
func lifecycleAfterConnectMu[T any](t *testing.T, m *Manager, call func() T) T {
	t.Helper()
	m.connectMu.Lock()
	unlock := sync.OnceFunc(m.connectMu.Unlock)
	t.Cleanup(unlock)
	result := make(chan T, 1)
	go func() { result <- call() }()
	require.True(t, lifecycleFree(m), "the call must hold m.m only once it has connectMu")
	require.Empty(t, result, "the call must wait for connectMu")
	unlock()
	r, ok := lifecycleWithin(t, func() T { return <-result })
	require.True(t, ok, "the call must return once it has connectMu")
	return r
}

// lifecycleAccountConnection returns what GetConnection returns for the account setup, failing the test once it has not
// returned within five seconds, as GetConnection takes the manager's lock
func lifecycleAccountConnection(t *testing.T, m *Manager) (Connection, error) {
	t.Helper()
	type lookup struct {
		conn Connection
		err  error
	}
	got, ok := lifecycleWithin(t, func() lookup {
		conn, err := m.GetConnection("account")
		return lookup{conn: conn, err: err}
	})
	require.True(t, ok, "GetConnection must return within five seconds")
	return got.conn, got.err
}

// lifecycleTestSetup returns a connection setup on wsURL subscribing whatever generate returns through the manager's
// stores
func lifecycleTestSetup(m **Manager, wsURL string, filter any, connector func(context.Context, Connection) error, generate func(context.Context) (subscription.List, error)) *ConnectionSetup {
	return &ConnectionSetup{
		URL:                   wsURL,
		MessageFilter:         filter,
		Connector:             connector,
		GenerateSubscriptions: generate,
		Handler:               func(context.Context, Connection, []byte) error { return nil },
		Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
			return (*m).AddSuccessfulSubscriptions(conn, subs...)
		},
		Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
			return (*m).RemoveSubscriptions(conn, subs...)
		},
	}
}

func TestConnectOptionalSetup(t *testing.T) {
	t.Parallel()
	wsURL, dial := lifecycleTestServer(t)
	var accountDials atomic.Int32
	var accountUp atomic.Bool
	accountDial := func(ctx context.Context, conn Connection) error {
		accountDials.Add(1)
		if !accountUp.Load() {
			return errDastardlyReason
		}
		return dial(ctx, conn)
	}
	publicSub := &subscription.Subscription{Channel: "public"}
	accountSub := &subscription.Subscription{Channel: "account"}
	var m *Manager
	account := lifecycleTestSetup(&m, wsURL, "account", accountDial, func(context.Context) (subscription.List, error) { return subscription.List{accountSub.Clone()}, nil })
	account.Optional = true
	m = newLifecycleTestManager(t,
		lifecycleTestSetup(&m, wsURL, "public", dial, func(context.Context) (subscription.List, error) { return subscription.List{publicSub.Clone()}, nil }),
		account,
	)
	public, optional := m.connectionManager[0], m.connectionManager[1]

	start := time.Now()
	require.NoError(t, m.Connect(t.Context()), "Connect must not fail for an optional connection's failure")
	end := time.Now()
	assert.Equal(t, int32(1), accountDials.Load(), "Connect should dial the optional setup")
	assert.True(t, m.IsConnected(), "Connect should leave the required connections up")
	assert.Len(t, m.snapshotManagedConnections(public), 1, "Connect should keep the required connection")
	assert.NotNil(t, public.subscriptions.Get(publicSub), "Connect should keep the required connection's subscriptions")
	assert.Empty(t, m.snapshotManagedConnections(optional), "Connect should not keep a connection for the failed optional setup")
	assert.Equal(t, 1, optional.retryFailures, "Connect should count the optional setup's failure")
	assert.WithinRange(t, optional.retryAt, start.Add(time.Hour), end.Add(time.Hour), "Connect should retry the optional setup after the monitor delay")

	require.NoError(t, m.Shutdown(), "Shutdown must not error")
	require.NoError(t, m.Connect(t.Context()), "Connect must not error while the optional setup's retry is not due")
	assert.Equal(t, int32(1), accountDials.Load(), "Connect should not dial an optional setup before its retry is due")
	assert.Equal(t, 1, optional.retryFailures, "Connect should keep the optional setup's failures across a reconnection")

	m.m.Lock()
	optional.retryAt = time.Now().Add(-time.Second)
	m.m.Unlock()
	start = time.Now()
	m.retryOptionalSetups(t.Context())
	end = time.Now()
	assert.Equal(t, int32(2), accountDials.Load(), "retryOptionalSetups should dial a due optional setup")
	assert.Equal(t, 2, optional.retryFailures, "retryOptionalSetups should count a further failure")
	assert.WithinRange(t, optional.retryAt, start.Add(time.Hour), end.Add(time.Hour), "retryOptionalSetups should schedule the next retry")

	accountUp.Store(true)
	m.retryOptionalSetups(t.Context())
	assert.Equal(t, int32(2), accountDials.Load(), "retryOptionalSetups should not dial before the retry is due")
	m.m.Lock()
	optional.retryAt = time.Now().Add(-time.Second)
	m.m.Unlock()
	m.retryOptionalSetups(t.Context())
	assert.Equal(t, int32(3), accountDials.Load(), "retryOptionalSetups should dial a due optional setup")
	assert.Len(t, m.snapshotManagedConnections(optional), 1, "retryOptionalSetups should connect the optional setup")
	assert.NotNil(t, optional.subscriptions.Get(accountSub), "retryOptionalSetups should subscribe the optional setup")
	assert.Zero(t, optional.retryFailures, "retryOptionalSetups should clear the failures once connected")
	assert.Zero(t, optional.retryAt, "retryOptionalSetups should clear the retry once connected")

	m.retryOptionalSetups(t.Context())
	assert.Equal(t, int32(3), accountDials.Load(), "retryOptionalSetups should leave a connected optional setup alone")
}

func TestConnectionMonitorRetriesOptionalSetup(t *testing.T) {
	t.Parallel()
	wsURL, dial := lifecycleTestServer(t)
	var accountUp atomic.Bool
	var m *Manager
	account := lifecycleTestSetup(&m, wsURL, "account", func(ctx context.Context, conn Connection) error {
		if !accountUp.Load() {
			return errDastardlyReason
		}
		return dial(ctx, conn)
	}, func(context.Context) (subscription.List, error) { return subscription.List{{Channel: "account"}}, nil })
	account.Optional = true
	m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", dial, func(context.Context) (subscription.List, error) {
		return subscription.List{{Channel: "public"}}, nil
	}), account)
	m.connectionMonitorDelay = 10 * time.Millisecond
	m.connectionMonitorRunning.Store(false)
	t.Cleanup(func() {
		m.setEnabled(false)
		assert.Eventually(t, func() bool { return !m.connectionMonitorRunning.Load() }, 5*time.Second, 10*time.Millisecond, "the connection monitor should stop once the manager is disabled")
	})
	public, optional := m.connectionManager[0], m.connectionManager[1]

	require.NoError(t, m.Connect(t.Context()), "Connect must not fail for an optional connection's failure")
	publicConnections := m.snapshotManagedConnections(public)
	accountUp.Store(true)
	assert.Eventually(t, func() bool {
		m.m.Lock()
		defer m.m.Unlock()
		return optional.retryFailures == 0 && len(m.snapshotManagedConnections(optional)) == 1
	}, 5*time.Second, 10*time.Millisecond, "the connection monitor should connect an optional setup once its retry is due")
	assert.Equal(t, publicConnections, m.snapshotManagedConnections(public), "the connection monitor should connect an optional setup without reconnecting the others")
}

func TestObserveConnection(t *testing.T) {
	t.Parallel()

	// connect returns a connected manager with a required setup and, for each connector, an optional one that is due a
	// retry, nil dialling the test server, along with a timer and a function running observeConnection once on that timer
	connect := func(t *testing.T, connectors ...func(context.Context, Connection) error) (m *Manager, timer *time.Timer, observe func()) {
		t.Helper()
		wsURL, dial := lifecycleDropServer(t)
		connectors = append([]func(context.Context, Connection) error{nil}, connectors...)
		setups := make([]*ConnectionSetup, len(connectors))
		for i, connector := range connectors {
			if connector == nil {
				connector = dial
			}
			setups[i] = lifecycleTestSetup(&m, wsURL, i, connector, func(context.Context) (subscription.List, error) {
				return channelSubscriptions(strconv.Itoa(i)), nil
			})
			setups[i].Optional = i != 0
		}
		m = newLifecycleTestManager(t, setups...)
		optional := m.connectionManager[1:]
		for _, ws := range optional {
			ws.retryFailures, ws.retryAt = 1, time.Now().Add(time.Hour) // As a failed dial leaves it
		}
		err, ok := lifecycleWithin(t, func() error { return m.Connect(t.Context()) })
		require.True(t, ok, "Connect must leave the optional setups to their retry times")
		require.NoError(t, err, "Connect must not error")
		for _, ws := range optional {
			ws.retryAt = time.Time{}
		}
		timer = time.NewTimer(time.Hour)
		t.Cleanup(func() { timer.Stop() })
		return m, timer, func() {
			t.Helper()
			_, ok := lifecycleWithin(t, func() bool { return m.observeConnection(t.Context(), timer) })
			require.True(t, ok, "observeConnection must return within five seconds")
		}
	}

	t.Run("retries and handles a fault while a retry's dial goes unanswered", func(t *testing.T) {
		t.Parallel()
		answer := make(chan struct{})
		var dials atomic.Int32
		m, timer, observe := connect(t, func(context.Context, Connection) error {
			dials.Add(1)
			<-answer
			return errDastardlyReason
		}, nil)
		unanswered := m.connectionManager[1]
		t.Cleanup(func() { // Before the manager's own cleanup
			close(answer)
			assert.Eventually(t, func() bool { return !unanswered.retrying.Load() }, 5*time.Second, time.Millisecond, "the retry should return once its dial does")
		})
		// A pass that waits for one optional setup's dial leaves the one behind it to a later cycle's pass
		retried := func() bool {
			return dials.Load() != 0 && len(m.snapshotManagedConnections(m.connectionManager[2])) != 0
		}
		for deadline := time.Now().Add(5 * time.Second); !retried(); time.Sleep(10 * time.Millisecond) {
			require.True(t, time.Now().Before(deadline), "the monitor's cycles must retry the setup that goes unanswered and the one behind it")
			timer.Reset(0)
			observe()
		}

		lost := m.snapshotManagedConnections(m.connectionManager[0])
		require.Len(t, lost, 1, "Connect must connect the required setup")
		require.NoError(t, lost[0].SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("drop")), "SendRawMessage must not error")
		observe()
		reconnected := m.snapshotManagedConnections(m.connectionManager[0])
		require.Len(t, reconnected, 1, "observeConnection must reconnect the required setup")
		assert.NotSame(t, lost[0], reconnected[0], "observeConnection should replace a lost required connection")
		assert.Equal(t, int32(1), dials.Load(), "the monitor should not dial a setup again while its retry goes unanswered")
	})

	// Reconnecting in every cycle would otherwise keep an optional setup from ever being retried
	t.Run("retries after a cycle that reconnects", func(t *testing.T) {
		t.Parallel()
		m, timer, observe := connect(t, nil)
		require.NoError(t, m.shutdownLost(t.Context(), errTrafficTimeout), "shutdownLost must not error")
		timer.Reset(0)
		observe()
		assert.Eventually(t, func() bool { return len(m.snapshotManagedConnections(m.connectionManager[1])) == 1 }, 5*time.Second, 10*time.Millisecond, "observeConnection should retry a due optional setup once it has reconnected the others")
	})
}

func TestObserveConnectionIsolatesFaults(t *testing.T) {
	t.Parallel()
	wsURL, dial := lifecycleTestServer(t)
	var m *Manager
	account := lifecycleTestSetup(&m, wsURL, "account", dial, func(context.Context) (subscription.List, error) {
		return subscription.List{{Channel: "account"}}, nil
	})
	account.Optional = true
	m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", dial, func(context.Context) (subscription.List, error) {
		return subscription.List{{Channel: "public"}}, nil
	}), account)
	public, optional := m.connectionManager[0], m.connectionManager[1]
	require.NoError(t, m.Connect(t.Context()), "Connect must not error")
	publicConnections := m.snapshotManagedConnections(public)
	accountConnections := m.snapshotManagedConnections(optional)
	require.Len(t, accountConnections, 1, "Connect must connect the optional setup")
	timer := time.NewTimer(time.Hour)
	t.Cleanup(func() { timer.Stop() })
	fault := func(conn Connection) {
		t.Helper()
		select {
		case m.ReadMessageErrors <- &connectionFaultError{connection: conn, err: fmt.Errorf("%w: %w", errDastardlyReason, errConnectionFault)}:
		default:
			require.FailNow(t, "the fault channel must have room for the fault")
		}
	}

	fault(accountConnections[0])
	assert.False(t, m.observeConnection(t.Context(), timer), "observeConnection should keep monitoring")
	assert.Empty(t, m.snapshotManagedConnections(optional), "observeConnection should retire the lost connection of an optional setup")
	assert.Equal(t, 1, optional.retryFailures, "observeConnection should retry an optional setup that lost its connection")
	assert.True(t, m.IsConnected(), "observeConnection should leave the manager connected when an optional connection is lost")
	assert.Equal(t, publicConnections, m.snapshotManagedConnections(public), "observeConnection should leave the other setups' connections up")

	fault(accountConnections[0])
	assert.False(t, m.observeConnection(t.Context(), timer), "observeConnection should keep monitoring")
	assert.Equal(t, 1, optional.retryFailures, "observeConnection should ignore the fault of a connection already retired")
	assert.Equal(t, publicConnections, m.snapshotManagedConnections(public), "observeConnection should not reconnect for a connection already retired")

	fault(publicConnections[0])
	assert.False(t, m.observeConnection(t.Context(), timer), "observeConnection should keep monitoring")
	assert.True(t, m.IsConnected(), "observeConnection should reconnect when a required connection is lost")
	assert.NotEqual(t, publicConnections, m.snapshotManagedConnections(public), "observeConnection should replace a lost required connection")
}

func TestObserveConnectionReconcilesDroppedFaults(t *testing.T) {
	t.Parallel()
	wsURL, dial := lifecycleDropServer(t)
	var m *Manager
	account := lifecycleTestSetup(&m, wsURL, "account", dial, func(context.Context) (subscription.List, error) {
		return subscription.List{{Channel: "account"}}, nil
	})
	account.Optional = true
	m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", dial, func(context.Context) (subscription.List, error) {
		return subscription.List{{Channel: "public"}}, nil
	}), account)
	public, optional := m.connectionManager[0], m.connectionManager[1]
	require.NoError(t, m.Connect(t.Context()), "Connect must not error")
	publicConnections, accountConnections := m.snapshotManagedConnections(public), m.snapshotManagedConnections(optional)
	require.Len(t, publicConnections, 1, "Connect must connect the required setup")
	require.Len(t, accountConnections, 1, "Connect must connect the optional setup")
	drop := func(conn Connection) {
		require.NoError(t, conn.SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("drop")), "SendRawMessage must not error")
	}

	// The lost optional connection's fault fills the fault channel, so the required connection's fault is dropped
	drop(accountConnections[0])
	require.Eventually(t, func() bool { return len(m.ReadMessageErrors) == 1 }, 5*time.Second, time.Millisecond, "the lost optional connection must report its fault")
	drop(publicConnections[0])
	required, ok := publicConnections[0].(*connection)
	require.True(t, ok, "the required connection must be a *connection")
	require.Eventually(t, func() bool { return !required.IsConnected() }, 5*time.Second, time.Millisecond, "the required connection must be lost")
	timer := time.NewTimer(time.Hour)
	t.Cleanup(func() { timer.Stop() })
	assert.False(t, m.observeConnection(t.Context(), timer), "observeConnection should keep monitoring")
	assert.True(t, m.IsConnected(), "observeConnection should reconnect")
	assert.NotEqual(t, publicConnections, m.snapshotManagedConnections(public), "observeConnection should replace a lost required connection whose fault was dropped")
}

func TestConnectOptionalSetupRetiresConnections(t *testing.T) {
	t.Parallel()
	wsURL, dial := lifecycleTestServer(t)
	var dialled *connection
	var m *Manager
	account := lifecycleTestSetup(&m, wsURL, "account", func(ctx context.Context, conn Connection) error {
		dialled, _ = conn.(*connection)
		return dial(ctx, conn)
	}, func(context.Context) (subscription.List, error) {
		return subscription.List{{Channel: "account"}}, nil
	})
	account.Optional = true
	account.Authenticate = func(context.Context, Connection) error { return errDastardlyReason }
	m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", dial, func(context.Context) (subscription.List, error) {
		return subscription.List{{Channel: "public"}}, nil
	}), account)
	m.SetCanUseAuthenticatedEndpoints(true)

	type connected struct {
		err        error
		account    []Connection
		registered int
	}
	got, ok := lifecycleWithin(t, func() connected {
		got := connected{err: m.Connect(t.Context()), account: m.snapshotManagedConnections(m.connectionManager[1])}
		m.connectionManagerMu.RLock()
		got.registered = len(m.connections)
		m.connectionManagerMu.RUnlock()
		return got
	})
	require.True(t, ok, "Connect must return within five seconds")
	require.NoError(t, got.err, "Connect must not fail for an optional connection's failure")
	require.NotNil(t, dialled, "Connect must dial the optional setup")
	assert.Empty(t, got.account, "Connect should close the connection of an optional setup that failed after dialling")
	assert.Equal(t, 1, got.registered, "Connect should unregister the closed connection of an optional setup")
	assert.True(t, socketClosed(dialled), "Connect should close the socket of an optional setup that failed after dialling")
	assert.Equal(t, 1, m.connectionManager[1].retryFailures, "Connect should count the failure of an optional setup that failed after dialling")
}

func TestOptionalRetryDelay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		monitorDelay time.Duration
		failures     int
		exp          time.Duration
	}{
		{monitorDelay: 2 * time.Second, failures: 1, exp: 2 * time.Second},
		{monitorDelay: 2 * time.Second, failures: 2, exp: 4 * time.Second},
		{monitorDelay: 2 * time.Second, failures: 5, exp: 32 * time.Second},
		{monitorDelay: 2 * time.Second, failures: 6, exp: time.Minute},
		{monitorDelay: 2 * time.Second, failures: 1000, exp: time.Minute},
		{monitorDelay: 25 * time.Second, failures: 2, exp: 50 * time.Second},
		{monitorDelay: 25 * time.Second, failures: 3, exp: time.Minute},
		{monitorDelay: 90 * time.Second, failures: 1, exp: 90 * time.Second},
		{monitorDelay: 90 * time.Second, failures: 4, exp: 90 * time.Second},
	} {
		t.Run(strconv.Itoa(tc.failures)+" failures with a "+tc.monitorDelay.String()+" monitor delay", func(t *testing.T) {
			t.Parallel()
			m := &Manager{connectionMonitorDelay: tc.monitorDelay}
			assert.Equalf(t, tc.exp, m.optionalRetryDelay(tc.failures), "optionalRetryDelay should wait %s after %d failures with a %s monitor delay", tc.exp, tc.failures, tc.monitorDelay)
		})
	}
}

func TestOptionalSetupFailed(t *testing.T) {
	t.Parallel()
	wsURL, dial := lifecycleTestServer(t)
	var m *Manager
	account := lifecycleTestSetup(&m, wsURL, "account", dial, func(context.Context) (subscription.List, error) {
		return subscription.List{{Channel: "account"}}, nil
	})
	account.Optional = true
	m = newLifecycleTestManager(t, account)
	m.connectionMonitorDelay = 20 * time.Second
	optional := m.connectionManager[0]
	// The cases fail m's optional setup four times in a row, in order, with a monitor delay short of the minute ceiling,
	// so each retry's delay depends on the failures counted before it
	for i, delay := range []time.Duration{20 * time.Second, 40 * time.Second, time.Minute, time.Minute} {
		t.Run("failure "+strconv.Itoa(i+1), func(t *testing.T) {
			unlock := lifecycleLock(m)
			start := time.Now()
			err := m.optionalSetupFailed(0, optional, errDastardlyReason)
			end := time.Now()
			failures, retryAt := optional.retryFailures, optional.retryAt
			unlock()
			assert.ErrorIsf(t, err, errDastardlyReason, "optionalSetupFailed should return the cause of failure %d", i+1)
			assert.ErrorContainsf(t, err, "retried in "+delay.String()+":", "optionalSetupFailed should report the retry it schedules after failure %d", i+1)
			assert.Equalf(t, i+1, failures, "optionalSetupFailed should count failure %d", i+1)
			assert.WithinRangef(t, retryAt, start.Add(delay), end.Add(delay), "optionalSetupFailed should retry %s after failure %d", delay, i+1)
		})
	}

	// An optional setup whose connection is slow to shut down: the delay before its retry counts from no earlier than
	// that shutdown, not from when the call began
	t.Run("retry scheduled after retiring the connection", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleTestServer(t)
		var m *Manager
		account := lifecycleTestSetup(&m, wsURL, "account", dial, func(context.Context) (subscription.List, error) {
			return subscription.List{{Channel: "account"}}, nil
		})
		account.Optional = true
		m = newLifecycleTestManager(t, account)
		optional := m.connectionManager[0]
		conn := &shutdownWaitingConnection{
			fakeConnection: &fakeConnection{subscriptions: subscription.NewStore()},
			shuttingDown:   make(chan struct{}),
			release:        make(chan struct{}),
		}
		release := sync.OnceFunc(func() { close(conn.release) })
		t.Cleanup(release)
		m.trackConnection(conn, optional)
		failed := make(chan error, 1)
		go func() {
			defer lifecycleLock(m)()
			failed <- m.optionalSetupFailed(0, optional, errDastardlyReason)
		}()
		select {
		case <-conn.shuttingDown:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "optionalSetupFailed must shut the optional setup's connection down")
		}
		retired := time.Now()
		release()
		err, ok := lifecycleWithin(t, func() error { return <-failed })
		require.True(t, ok, "optionalSetupFailed must return once the connection has shut down")
		end := time.Now()
		assert.ErrorIs(t, err, errDastardlyReason, "optionalSetupFailed should return the cause")
		assert.Empty(t, m.snapshotManagedConnections(optional), "optionalSetupFailed should retire the optional setup's connection")
		m.m.Lock()
		retryAt := optional.retryAt
		m.m.Unlock()
		assert.WithinRange(t, retryAt, retired.Add(time.Hour), end.Add(time.Hour), "optionalSetupFailed should count the monitor delay from no earlier than the connection's shutdown")
	})
}

// shutdownWaitingConnection is a connection whose Shutdown waits for the test's release, so a test can read the clock
// while an optional setup's connections are being retired
type shutdownWaitingConnection struct {
	*fakeConnection
	shuttingDown, release chan struct{}
}

func (c *shutdownWaitingConnection) Shutdown() error {
	close(c.shuttingDown)
	<-c.release
	return nil
}

func TestConnectionShutdownStopsPingHandler(t *testing.T) {
	t.Parallel()
	mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
	}))
	m := NewManager()
	m.useMultiConnectionManagement = true
	conn := m.createConnectionFromSetup(&ConnectionSetup{URL: "ws" + mock.URL[len("http"):] + "/ws"})
	var pings sync.WaitGroup
	conn.Wg = &pings
	require.NoError(t, conn.Dial(t.Context(), dialer, nil, nil), "Dial must not error")
	conn.SetupPingHandler(request.Unset, PingHandler{MessageType: gws.TextMessage, Message: []byte(Ping), Delay: time.Hour})
	require.NoError(t, conn.Shutdown(), "Shutdown must not error")
	_ = conn.Shutdown() // A repeated shutdown must not close the closed signal again; the socket is already closed
	done := make(chan struct{})
	go func() {
		pings.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "a managed connection's ping work must stop when the connection shuts down")
	}
}

func TestLegacyConnectionPingsAfterRedial(t *testing.T) {
	t.Parallel()
	received := make(chan string, 8)
	mock, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(_ testing.TB, p []byte, _ *gws.Conn) error {
		select {
		case received <- string(p):
		default:
		}
		return nil
	}))
	m := NewManager()
	conn := m.createConnectionFromSetup(&ConnectionSetup{URL: "ws" + mock.URL[len("http"):] + "/ws"})
	var pings sync.WaitGroup
	conn.Wg = &pings
	t.Cleanup(func() {
		close(m.ShutdownC)
		_ = conn.Shutdown()
		pings.Wait()
	})
	// A legacy connection is dialled again on each reconnection, so shutting it down must not stop its later pings
	require.NoError(t, conn.Dial(t.Context(), dialer, nil, nil), "Dial must not error")
	require.NoError(t, conn.Shutdown(), "Shutdown must not error")
	require.NoError(t, conn.Dial(t.Context(), dialer, nil, nil), "Dial must not error after a shutdown")
	conn.SetupPingHandler(request.Unset, PingHandler{MessageType: gws.TextMessage, Message: []byte(Ping), Delay: time.Millisecond})
	select {
	case message := <-received:
		assert.Equal(t, Ping, message, "a legacy connection should ping once dialled again")
	case <-time.After(5 * time.Second):
		require.FailNow(t, "a legacy connection must ping once dialled again after a shutdown")
	}
}

// retryDialTest holds the retry of an optional setup that failed to connect inside its connector, so a test can act on
// the manager while the retry is dialling
type retryDialTest struct {
	m                 *Manager
	public, optional  *websocket
	publicConnections []Connection
	// dialled is the connection the retry's connector dialled, and ownGroup whether the connector ran with a wait group
	// other than the manager's
	dialled  *connection
	ownGroup bool
	// routineDone is closed once the routine the retry's connector started on the connection's wait group finishes
	routineDone chan struct{}
	// release ends the retry's connector with the error it returns, and retried is closed once the retry returns
	release chan error
	retried chan struct{}
	// laterDialsFail fails the dials after the retry's, and generationFails and generatesNothing fail the optional
	// setup's subscriptions to generate or leave it nothing to subscribe
	laterDialsFail, generationFails, generatesNothing atomic.Bool
}

// newRetryDialTest returns a manager whose required setup connected and whose optional setup, adjusted by configure when
// given, failed to, once the optional setup's retry has dialled. The retry's connector then starts a routine on the
// connection's wait group, which finishes a little after the connection closes, and waits to be released
func newRetryDialTest(t *testing.T, configure func(*ConnectionSetup)) *retryDialTest {
	t.Helper()
	wsURL, dial := lifecycleDropServer(t)
	h := &retryDialTest{
		routineDone: make(chan struct{}),
		release:     make(chan error, 1),
		retried:     make(chan struct{}),
	}
	entered := make(chan *connection, 1)
	var dials atomic.Int32
	account := lifecycleTestSetup(&h.m, wsURL, "account", func(ctx context.Context, conn Connection) error {
		switch dials.Add(1) {
		case 1:
			return errDastardlyReason // Connect's dial fails, so the setup is retried
		case 2:
			return h.retryDial(ctx, conn, dial, entered)
		}
		if h.laterDialsFail.Load() {
			return errDastardlyReason
		}
		return dial(ctx, conn)
	}, func(context.Context) (subscription.List, error) {
		switch {
		case h.generationFails.Load():
			return nil, errDastardlyReason
		case h.generatesNothing.Load():
			return nil, nil
		}
		return subscription.List{{Channel: "account"}}, nil
	})
	account.Optional = true
	if configure != nil {
		configure(account)
	}
	h.m = newLifecycleTestManager(t, lifecycleTestSetup(&h.m, wsURL, "public", dial, func(context.Context) (subscription.List, error) {
		return subscription.List{{Channel: "public"}}, nil
	}), account)
	h.public, h.optional = h.m.connectionManager[0], h.m.connectionManager[1]
	require.NoError(t, h.m.Connect(t.Context()), "Connect must not error for an optional setup's failure")
	require.Equal(t, 1, h.optional.retryFailures, "Connect must count the optional setup's failure")
	h.publicConnections = h.m.snapshotManagedConnections(h.public)
	require.Len(t, h.publicConnections, 1, "Connect must connect the required setup")
	h.m.m.Lock()
	h.optional.retryAt = time.Now().Add(-time.Second)
	h.m.m.Unlock()

	// Released here too, so a failed test cannot leave the retry waiting, and awaited before the manager shuts down
	t.Cleanup(func() {
		select {
		case h.release <- nil:
		default:
		}
		select {
		case <-h.retried:
		case <-time.After(5 * time.Second):
			assert.Fail(t, "the retry should return once its connector is released")
		}
	})
	ctx := t.Context()
	go func() {
		defer close(h.retried)
		h.m.retryOptionalSetups(ctx)
	}()
	select {
	case h.dialled = <-entered:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the retry must dial the optional setup")
	}
	return h
}

// retryDial is the retry's connector: it dials, starts a routine on the connection's wait group and waits to be released
func (h *retryDialTest) retryDial(ctx context.Context, conn Connection, dial func(context.Context, Connection) error, entered chan<- *connection) error {
	c, ok := conn.(*connection)
	if !ok {
		return common.GetTypeAssertError("*connection", conn)
	}
	if err := dial(ctx, c); err != nil {
		return err
	}
	h.ownGroup = c.Wg != &h.m.Wg
	c.Wg.Go(func() {
		select {
		case <-c.closed:
		case <-c.shutdown:
		}
		time.Sleep(100 * time.Millisecond) // A routine still finishing after its connection closes
		close(h.routineDone)
	})
	entered <- c
	select {
	case err := <-h.release:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// within returns what call returns, which must be within five seconds while the retry dials
func (h *retryDialTest) within(t *testing.T, name string, call func() error) error {
	t.Helper()
	err, ok := lifecycleWithin(t, call)
	require.Truef(t, ok, "%s must return while the retry dials", name)
	return err
}

func TestRetryOptionalSetups(t *testing.T) {
	t.Parallel()
	t.Run("dials outside the manager's lock", func(t *testing.T) {
		t.Parallel()
		shutdown := func(t *testing.T, h *retryDialTest) {
			t.Helper()
			require.NoError(t, h.within(t, "Shutdown", h.m.Shutdown), "Shutdown must not error")
		}
		for _, tc := range []struct {
			name      string
			configure func(*ConnectionSetup)
			// act runs while the retry dials, and dialErr is what the retry's connector then returns
			act     func(*testing.T, *retryDialTest)
			dialErr error
			// kept is whether the optional setup keeps the retry's connection
			kept                   bool
			connections, failures  int
			rescheduled            bool
			connected, reconnected bool
		}{
			{
				name: "GetConnection meanwhile",
				act: func(t *testing.T, h *retryDialTest) {
					t.Helper()
					type found struct {
						public                Connection
						publicErr, accountErr error
					}
					got, ok := lifecycleWithin(t, func() (f found) {
						f.public, f.publicErr = h.m.GetConnection("public")
						_, f.accountErr = h.m.GetConnection("account")
						return f
					})
					require.True(t, ok, "GetConnection must return while the retry dials")
					require.NoError(t, got.publicErr, "GetConnection must not error for a connected setup")
					assert.Equal(t, h.publicConnections[0], got.public, "GetConnection should return another setup's connection while the retry dials")
					assert.ErrorIs(t, got.accountErr, ErrNotConnected, "GetConnection should not return a connection still being dialled")
				},
				kept: true, connections: 1, connected: true,
			},
			{
				name: "setup without subscriptions",
				configure: func(s *ConnectionSetup) {
					s.SubscriptionsNotRequired, s.GenerateSubscriptions = true, nil
				},
				kept: true, connections: 1, connected: true,
			},
			{
				name: "retryOptionalSetups again meanwhile",
				act: func(t *testing.T, h *retryDialTest) {
					t.Helper()
					_, ok := lifecycleWithin(t, func() struct{} { h.m.retryOptionalSetups(t.Context()); return struct{}{} })
					require.True(t, ok, "retryOptionalSetups must return while a setup's earlier retry dials")
				},
				kept: true, connections: 1, connected: true,
			},
			{
				name:     "Shutdown meanwhile",
				act:      shutdown,
				failures: 1,
			},
			{
				name: "FlushChannels past its deadline meanwhile",
				act: func(t *testing.T, h *retryDialTest) {
					t.Helper()
					ctx, cancel := context.WithDeadline(t.Context(), time.Now())
					defer cancel()
					assert.ErrorIs(t, h.within(t, "FlushChannels", func() error { return h.m.FlushChannels(ctx) }), context.DeadlineExceeded, "FlushChannels should return its context's error")
				},
				kept: true, connections: 1, connected: true,
			},
			{
				name: "SetProxyAddress meanwhile",
				act: func(t *testing.T, h *retryDialTest) {
					t.Helper()
					require.NoError(t, h.within(t, "SetProxyAddress", func() error { return h.m.SetProxyAddress(t.Context(), "") }), "SetProxyAddress must not error")
				},
				connections: 1, connected: true, reconnected: true,
			},
			{
				name: "Disable meanwhile",
				act: func(t *testing.T, h *retryDialTest) {
					t.Helper()
					require.NoError(t, h.m.Disable(), "Disable must not error")
				},
				failures: 1, connected: true,
			},
			{
				name: "FlushChannels connecting the setup meanwhile",
				act: func(t *testing.T, h *retryDialTest) {
					t.Helper()
					require.NoError(t, h.within(t, "FlushChannels", func() error { return h.m.FlushChannels(t.Context()) }), "FlushChannels must not error")
				},
				connections: 1, connected: true,
			},
			{
				name:     "failed dial",
				dialErr:  errDastardlyReason,
				failures: 2, rescheduled: true, connected: true,
			},
			{
				name:     "failed dial after a shutdown meanwhile",
				act:      shutdown,
				dialErr:  errDastardlyReason,
				failures: 1,
			},
			{
				name: "reconnection meanwhile leaving the setup due",
				act: func(t *testing.T, h *retryDialTest) {
					t.Helper()
					shutdown(t, h)
					h.laterDialsFail.Store(true)
					require.NoError(t, h.within(t, "Connect", func() error { return h.m.Connect(t.Context()) }), "Connect must not error for an optional setup's failure")
					h.m.m.Lock()
					failures := h.optional.retryFailures
					h.optional.retryAt = time.Now().Add(-time.Second) // As if the delay before its next retry passed meanwhile
					h.m.m.Unlock()
					require.Equal(t, 2, failures, "Connect must count the optional setup's failure")
				},
				failures: 2, connected: true, reconnected: true,
			},
			{
				name: "connection lost meanwhile",
				act: func(t *testing.T, h *retryDialTest) {
					t.Helper()
					read := make(chan Response, 1)
					go func() { read <- h.dialled.ReadMessage() }()
					require.NoError(t, h.dialled.SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("drop")), "SendRawMessage must not error")
					select {
					case resp := <-read:
						require.Nil(t, resp.Raw, "the connection being dialled must be lost")
					case <-time.After(5 * time.Second):
						require.FailNow(t, "the connection being dialled must be lost")
					}
					timer := time.NewTimer(time.Hour)
					t.Cleanup(func() { timer.Stop() })
					exit, ok := lifecycleWithin(t, func() bool { return h.m.observeConnection(t.Context(), timer) })
					require.True(t, ok, "observeConnection must return while the retry dials")
					assert.False(t, exit, "observeConnection should keep monitoring")
					assert.True(t, h.m.IsConnected(), "observeConnection should leave the manager connected when a connection being dialled is lost")
					assert.Equal(t, h.publicConnections, h.m.snapshotManagedConnections(h.public), "observeConnection should leave the other setups' connections up when a connection being dialled is lost")
				},
				failures: 2, rescheduled: true, connected: true,
			},
			{
				name: "nothing generated once dialled",
				act: func(_ *testing.T, h *retryDialTest) {
					h.generatesNothing.Store(true)
				},
				connected: true,
			},
			{
				name: "generation failing once dialled",
				act: func(_ *testing.T, h *retryDialTest) {
					h.generationFails.Store(true)
				},
				failures: 2, rescheduled: true, connected: true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				h := newRetryDialTest(t, tc.configure)
				assert.True(t, h.ownGroup, "the retry's connector should start routines on a wait group of its own, as a shutdown meanwhile waits on the manager's")
				if tc.act != nil {
					tc.act(t, h)
				}
				h.release <- tc.dialErr
				select {
				case <-h.retried:
				case <-time.After(5 * time.Second):
					require.FailNow(t, "the retry must return once its connector is released")
				}
				assert.False(t, h.optional.retrying.Load(), "the retry should let the next one run once it returns")
				assert.False(t, h.optional.settling, "the retry should let GetConnection return its setup's connection once it returns")

				m := h.m
				assert.Same(t, &m.Wg, h.dialled.Wg, "the retry should leave the routines its connection starts once dialled to the manager's wait group")
				connections := m.snapshotManagedConnections(h.optional)
				assert.Len(t, connections, tc.connections, "the optional setup should hold the connections made for it")
				assert.Equal(t, tc.kept, slices.Contains(connections, Connection(h.dialled)), "the retry should keep its connection only while nothing has changed the manager or the setup")
				_, registered := m.managedWebsocket(h.dialled)
				assert.Equal(t, tc.kept, registered, "the retry should register only a connection it keeps")
				var closed bool
				select {
				case <-h.dialled.closed:
					closed = true
				default:
				}
				assert.Equal(t, !tc.kept, closed, "the retry should shut down a connection it does not keep")
				if !tc.kept {
					// Its socket is closed too, not just the channel its routines stop on
					assert.True(t, socketClosed(h.dialled), "the retry should close the socket of a connection it does not keep")
				}
				if tc.kept && !h.optional.setup.SubscriptionsNotRequired {
					assert.NotNil(t, h.optional.subscriptions.Get(&subscription.Subscription{Channel: "account"}), "the retry should subscribe the optional setup's generated subscriptions")
				}
				m.m.Lock()
				failures, retryAt := h.optional.retryFailures, h.optional.retryAt
				m.m.Unlock()
				assert.Equal(t, tc.failures, failures, "the retry should count a failure only for a connection it would keep")
				assert.Equal(t, tc.rescheduled, retryAt.After(time.Now()), "the retry should schedule the next retry only after a failure it counts")
				if tc.failures == 0 {
					assert.Zero(t, retryAt, "the retry time should be cleared once the setup connects")
				}
				assert.Equal(t, tc.connected, m.IsConnected(), "the manager should be connected only when nothing shut it down")
				if tc.connected && tc.reconnected {
					assert.NotEqual(t, h.publicConnections, m.snapshotManagedConnections(h.public), "the manager should have reconnected the other setups")
				} else if tc.connected {
					assert.Equal(t, h.publicConnections, m.snapshotManagedConnections(h.public), "the retry should leave the other setups' connections up")
				}

				type stopped struct {
					err         error
					routineDone bool
				}
				got, ok := lifecycleWithin(t, func() (s stopped) {
					if m.IsConnected() {
						s.err = m.Shutdown()
					}
					m.Wg.Wait()
					select {
					case <-h.routineDone:
						s.routineDone = true
					default:
					}
					return s
				})
				require.True(t, ok, "the manager must stop within five seconds")
				require.NoError(t, got.err, "Shutdown must not error")
				assert.True(t, got.routineDone, "stopping the manager should wait for the routines the retry's connector started")
			})
		}
	})

	// A flush or a connect can hold connectMu over many of the monitor's cycles
	t.Run("returns while an earlier retry waits for the manager's locks", func(t *testing.T) {
		t.Parallel()
		required, optional := &websocket{setup: &ConnectionSetup{}}, &websocket{setup: &ConnectionSetup{Optional: true}}
		m := NewManager()
		m.connectionManager = []*websocket{required, optional}
		m.connectMu.Lock()
		unlock := sync.OnceFunc(m.connectMu.Unlock)
		t.Cleanup(unlock)
		var earlier sync.WaitGroup
		earlier.Go(func() { m.retryOptionalSetups(t.Context()) })
		require.Eventually(t, optional.retrying.Load, 5*time.Second, time.Millisecond, "the earlier retry must be waiting")
		_, ok := lifecycleWithin(t, func() struct{} { m.retryOptionalSetups(t.Context()); return struct{}{} })
		assert.True(t, ok, "retryOptionalSetups should not wait behind an earlier retry")
		assert.False(t, required.retrying.Load(), "retryOptionalSetups should not retry a required setup")
		assert.True(t, lifecycleFree(m), "a retry should hold m only once it has connectMu")
		unlock()
		_, ok = lifecycleWithin(t, func() struct{} { earlier.Wait(); return struct{}{} })
		assert.True(t, ok, "the earlier retry should return once it has the locks")
	})

	t.Run("waits for the manager's locks once dialled", func(t *testing.T) {
		t.Parallel()
		h := newRetryDialTest(t, nil)
		require.True(t, h.m.connectMu.TryLock(), "a retry must leave connectMu free while it dials")
		h.release <- nil
		assert.True(t, lifecycleFree(h.m), "a retry should hold m only once it has connectMu again")
		select {
		case <-h.retried:
			assert.Fail(t, "a retry should wait for connectMu once dialled")
		default:
		}
		h.m.connectMu.Unlock()
		select {
		case <-h.retried:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the retry must return once it has the locks")
		}
		assert.Len(t, h.m.snapshotManagedConnections(h.optional), 1, "the retry should connect its setup once it has the locks")
	})

	// A host can answer the retry's dial and then neither its login nor its subscriptions
	for name, steps := range map[string][]string{"logged in": {"log in"}, "subscribed": {"subscribe"}, "logged in and subscribed": {"log in", "subscribe"}} {
		t.Run("holds up whatever changes connections, but not GetConnection, until it has "+name, func(t *testing.T) {
			t.Parallel()
			reached, answers := make(chan string, len(steps)), make(chan struct{}, len(steps))
			unanswered := func(step string) func() { return sync.OnceFunc(func() { reached <- step; <-answers }) }
			login, subscribe := unanswered("log in"), unanswered("subscribe")
			h := newRetryDialTest(t, func(s *ConnectionSetup) {
				if slices.Contains(steps, "log in") {
					s.Authenticate = func(context.Context, Connection) error { login(); return nil }
				}
				s.SubscriptionsNotRequired = !slices.Contains(steps, "subscribe")
				subscriber := s.Subscriber
				s.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
					subscribe()
					return subscriber(ctx, conn, subs)
				}
			})
			t.Cleanup(func() { close(answers) }) // Before the harness waits for the retry
			m := h.m
			m.SetCanUseAuthenticatedEndpoints(true)
			h.release <- nil

			changes := map[string]func(context.Context) error{
				"Connect":         m.Connect,
				"FlushChannels":   m.FlushChannels,
				"SetProxyAddress": func(ctx context.Context) error { return m.SetProxyAddress(ctx, "") },
				"SetupNewConnection": func(context.Context) error {
					return m.SetupNewConnection(h.public.setup)
				},
				"Shutdown":     func(context.Context) error { return m.Shutdown() },
				"shutdownLost": func(ctx context.Context) error { return m.shutdownLost(ctx, errConnectionFault) },
				"isolateConnectionFault": func(ctx context.Context) error {
					m.isolateConnectionFault(ctx, &connectionFaultError{err: errConnectionFault})
					return nil
				},
			}
			returned, waiting := make(chan string, len(changes)), len(changes)
			for i, step := range steps {
				select {
				case got := <-reached:
					require.Equal(t, step, got, "the retry must reach each step in turn")
				case <-time.After(5 * time.Second):
					require.FailNowf(t, "retry stopped", "the retry must %s once dialled", step)
				}
				if i == 0 {
					for call, change := range changes {
						go func() {
							_ = change(t.Context())
							returned <- call
						}()
					}
				}
				select {
				case call := <-returned:
					waiting--
					assert.Failf(t, "connections changed", "%s should wait for the retry to %s", call, step)
				case <-time.After(100 * time.Millisecond):
				}
				type lookups struct {
					public                Connection
					publicErr, accountErr error
				}
				got, ok := lifecycleWithin(t, func() (l lookups) {
					l.public, l.publicErr = m.GetConnection("public")
					_, l.accountErr = m.GetConnection("account")
					return l
				})
				require.Truef(t, ok, "GetConnection must return before the retry can %s", step)
				require.NoErrorf(t, got.publicErr, "GetConnection must not error for a connected setup before the retry can %s", step)
				assert.Samef(t, h.publicConnections[0], got.public, "GetConnection should return another setup's connection before the retry can %s", step)
				assert.ErrorIsf(t, got.accountErr, ErrNotConnected, "GetConnection should not return the retry's connection before it can %s", step)
				answers <- struct{}{}
			}
			for range waiting {
				select {
				case <-returned:
				case <-time.After(5 * time.Second):
					require.FailNowf(t, "connections unchanged", "whatever changes connections must return once the retry has %s", name)
				}
			}
		})
	}

	t.Run("settles without dialling", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleTestServer(t)
		var accountDials atomic.Int32
		var generationFails, generatesNothing atomic.Bool
		var m *Manager
		account := lifecycleTestSetup(&m, wsURL, "account", func(context.Context, Connection) error {
			accountDials.Add(1)
			return errDastardlyReason
		}, func(context.Context) (subscription.List, error) {
			switch {
			case generationFails.Load():
				return nil, errDastardlyReason
			case generatesNothing.Load():
				return nil, nil
			}
			return subscription.List{{Channel: "account"}}, nil
		})
		account.Optional = true
		m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", dial, func(context.Context) (subscription.List, error) {
			return subscription.List{{Channel: "public"}}, nil
		}), account)
		optional := m.connectionManager[1]
		require.NoError(t, m.Connect(t.Context()), "Connect must not error for an optional setup's failure")
		require.Equal(t, int32(1), accountDials.Load(), "Connect must dial the optional setup")
		due := func() {
			m.m.Lock()
			optional.retryAt = time.Now().Add(-time.Second)
			m.m.Unlock()
		}

		generationFails.Store(true)
		due()
		m.retryOptionalSetups(t.Context())
		assert.Equal(t, int32(1), accountDials.Load(), "retryOptionalSetups should not dial a setup whose subscriptions fail to generate")
		assert.Equal(t, 2, optional.retryFailures, "retryOptionalSetups should count a setup's failure to generate its subscriptions")
		assert.True(t, optional.retryAt.After(time.Now()), "retryOptionalSetups should schedule the next retry of a setup whose subscriptions fail to generate")

		generationFails.Store(false)
		generatesNothing.Store(true)
		due()
		m.retryOptionalSetups(t.Context())
		assert.Equal(t, int32(1), accountDials.Load(), "retryOptionalSetups should not dial a setup with nothing to subscribe")
		assert.Zero(t, optional.retryFailures, "retryOptionalSetups should clear the failures of a setup with nothing to subscribe")
		assert.Zero(t, optional.retryAt, "retryOptionalSetups should clear the retry of a setup with nothing to subscribe")
	})

	// An optional setup whose connection comes up while its subscriptions are refused: the retry counts as a recovery,
	// keeping the connection and clearing the retry, and the refused subscriptions wait for the next flush or reconnection
	t.Run("keeps a connection whose subscriptions were refused", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleTestServer(t)
		var accountUp atomic.Bool
		var m *Manager
		accountSub := &subscription.Subscription{Channel: "account"}
		account := lifecycleTestSetup(&m, wsURL, "account", func(ctx context.Context, conn Connection) error {
			if !accountUp.Load() {
				return errDastardlyReason
			}
			return dial(ctx, conn)
		}, func(context.Context) (subscription.List, error) { return subscription.List{accountSub}, nil })
		account.Optional = true
		account.Subscriber = func(context.Context, Connection, subscription.List) error { return errDastardlyReason }
		m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", dial, func(context.Context) (subscription.List, error) {
			return subscription.List{{Channel: "public"}}, nil
		}), account)
		optional := m.connectionManager[1]
		require.NoError(t, m.Connect(t.Context()), "Connect must not error for an optional setup's failure")
		require.Equal(t, 1, optional.retryFailures, "Connect must count the optional setup's failure")

		accountUp.Store(true)
		m.m.Lock()
		optional.retryAt = time.Now().Add(-time.Second)
		m.m.Unlock()
		m.retryOptionalSetups(t.Context())
		assert.Len(t, m.snapshotManagedConnections(optional), 1, "retryOptionalSetups should keep a connection whose subscriptions were refused")
		assert.Nil(t, optional.subscriptions.Get(accountSub), "retryOptionalSetups should not store a refused subscription")
		assert.Zero(t, optional.retryFailures, "retryOptionalSetups should clear the failures of a setup whose connection came up")
		assert.Zero(t, optional.retryAt, "retryOptionalSetups should clear the retry of a setup whose connection came up")
	})

	// With verbose logging on, the retry discards a connection whose socket closed while it was dialled and whose
	// manager shut down meanwhile
	t.Run("discards a closed dial", func(t *testing.T) {
		t.Parallel()
		h := newRetryDialTest(t, nil)
		h.m.verbose = true
		require.NoError(t, h.dialled.Connection.NetConn().Close(), "closing the dialled socket must not error")
		require.NoError(t, h.within(t, "Shutdown", h.m.Shutdown), "Shutdown must not error")
		h.release <- nil
		select {
		case <-h.retried:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the retry must return once its connector is released")
		}
		assert.Empty(t, h.m.snapshotManagedConnections(h.optional), "the retry should not keep a connection dialled across a shutdown")
		_, registered := h.m.managedWebsocket(h.dialled)
		assert.False(t, registered, "the retry should not register a connection dialled across a shutdown")
		select {
		case <-h.dialled.closed:
		default:
			assert.Fail(t, "the retry should shut down a connection dialled across a shutdown")
		}
		h.m.m.Lock()
		failures := h.optional.retryFailures
		h.m.m.Unlock()
		assert.Equal(t, 1, failures, "the retry should count no failure for a connection it discards")
	})
}

// socketClosed reports whether a connection's socket is closed: a read then fails at once rather than waiting out its
// deadline
func socketClosed(c *connection) bool {
	netConn := c.Connection.NetConn()
	if err := netConn.SetReadDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		return true
	}
	_, err := netConn.Read(make([]byte, 1))
	switch {
	case err == nil, errors.Is(err, os.ErrDeadlineExceeded):
		return false
	default:
		return true
	}
}

// TestConnectVerboseSetups connects, with verbose logging on, a setup split into two batches whose second is tracked on
// the first batch's connection, a setup without subscriptions, one generating none, one whose subscriptions are all
// tracked on a connection it already has, and an optional setup whose retry is not due
func TestConnectVerboseSetups(t *testing.T) {
	t.Parallel()
	wsURL, dial := lifecycleTestServer(t)
	first, second := &subscription.Subscription{Channel: "first"}, &subscription.Subscription{Channel: "second"}
	var m *Manager
	batched := lifecycleTestSetup(&m, wsURL, "batched", dial, func(context.Context) (subscription.List, error) {
		return subscription.List{first, second}, nil
	})
	batched.TrackOnExistingConnection = func(_ context.Context, _ Connection, subs subscription.List) (remaining, tracked subscription.List, err error) {
		return nil, subs, nil
	}
	requests := lifecycleTestSetup(&m, wsURL, "requests", dial, nil)
	requests.SubscriptionsNotRequired = true
	empty := lifecycleTestSetup(&m, wsURL, "empty", dial, func(context.Context) (subscription.List, error) { return nil, nil })
	trackedSub := &subscription.Subscription{Channel: "tracked"}
	tracked := lifecycleTestSetup(&m, wsURL, "tracked", func(context.Context, Connection) error {
		return errors.New("a setup whose subscriptions are all tracked should not be dialled")
	}, func(context.Context) (subscription.List, error) { return subscription.List{trackedSub}, nil })
	tracked.TrackOnExistingConnection = batched.TrackOnExistingConnection
	optional := lifecycleTestSetup(&m, wsURL, "optional", dial, func(context.Context) (subscription.List, error) {
		return subscription.List{{Channel: "optional"}}, nil
	})
	optional.Optional = true
	m = newLifecycleTestManager(t, batched, requests, empty, tracked, optional)
	m.verbose = true
	m.MaxSubscriptionsPerConnection = 1
	existing := &fakeConnection{subscriptions: subscription.NewStore()}
	m.trackConnection(existing, m.connectionManager[3])
	m.connectionManager[4].retryFailures, m.connectionManager[4].retryAt = 1, time.Now().Add(time.Hour)

	require.NoError(t, m.Connect(t.Context()), "Connect must not error")
	batchedConnections := m.snapshotManagedConnections(m.connectionManager[0])
	require.Len(t, batchedConnections, 1, "Connect must dial one connection for a batch tracked on the first")
	assert.NotNil(t, batchedConnections[0].Subscriptions().Get(second), "Connect should track the second batch on the first connection")
	assert.Len(t, m.snapshotManagedConnections(m.connectionManager[1]), 1, "Connect should connect a setup without subscriptions")
	assert.Empty(t, m.snapshotManagedConnections(m.connectionManager[2]), "Connect should skip a setup generating no subscriptions")
	assert.NotNil(t, m.connectionManager[3].subscriptions.Get(trackedSub), "Connect should track the subscriptions of a setup on its existing connection")
	assert.Empty(t, m.snapshotManagedConnections(m.connectionManager[4]), "Connect should skip an optional setup whose retry is not due")
	assert.Equal(t, 1, m.connectionManager[4].retryFailures, "Connect should keep the failures of an optional setup whose retry is not due")
}

func TestRetireConnections(t *testing.T) {
	t.Parallel()
	// Connections whose sockets are already closed, retired by a rollback and directly: the shutdown errors are reported
	// and the connections still unregistered
	t.Run("connections already closed", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleTestServer(t)
		var m *Manager
		failing := lifecycleTestSetup(&m, wsURL, "failing", func(context.Context, Connection) error {
			// The first setup's connection is closed under the rollback, so retiring it fails to shut it down
			for _, conn := range m.snapshotManagedConnections(m.connectionManager[0]) {
				if err := conn.Shutdown(); err != nil {
					return err
				}
			}
			return errDastardlyReason
		}, func(context.Context) (subscription.List, error) { return subscription.List{{Channel: "failing"}}, nil })
		m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "first", dial, func(context.Context) (subscription.List, error) {
			return subscription.List{{Channel: "first"}}, nil
		}), failing)

		assert.ErrorIs(t, m.Connect(t.Context()), errDastardlyReason, "Connect should return the required setup's failure")
		assert.False(t, m.IsConnected(), "Connect should leave the manager disconnected")
		assert.Empty(t, m.snapshotManagedConnections(m.connectionManager[0]), "Connect should unregister a connection whose shutdown fails during the rollback")
		m.connectionManagerMu.RLock()
		registered := len(m.connections)
		m.connectionManagerMu.RUnlock()
		assert.Zero(t, registered, "Connect should leave no connection registered after the rollback")

		m.connectionManager[1].setup.Connector = dial
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		ws := m.connectionManager[0]
		connections := m.snapshotManagedConnections(ws)
		require.Len(t, connections, 1, "Connect must connect the first setup")
		require.NoError(t, connections[0].Shutdown(), "Shutdown must not error")
		unlock := lifecycleLock(m)
		err := m.retireConnections(ws, connections)
		unlock()
		assert.ErrorIs(t, err, net.ErrClosed, "retireConnections should report a connection it fails to shut down")
		assert.Empty(t, m.snapshotManagedConnections(ws), "retireConnections should unregister a connection it fails to shut down")
		_, stillRegistered := m.managedWebsocket(connections[0])
		assert.False(t, stillRegistered, "retireConnections should remove a connection it fails to shut down from the manager")
	})
}

// TestObserveConnectionRetiresOtherLostOptionalSetups loses the connections of two optional setups: the fault channel
// holds the first's fault and drops the second's, so the second is found lost and retired with the first
func TestObserveConnectionRetiresOtherLostOptionalSetups(t *testing.T) {
	t.Parallel()
	wsURL, dial := lifecycleDropServer(t)
	var m *Manager
	optionalSetup := func(filter string) *ConnectionSetup {
		s := lifecycleTestSetup(&m, wsURL, filter, dial, func(context.Context) (subscription.List, error) {
			return subscription.List{{Channel: filter}}, nil
		})
		s.Optional = true
		return s
	}
	m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", dial, func(context.Context) (subscription.List, error) {
		return subscription.List{{Channel: "public"}}, nil
	}), optionalSetup("first"), optionalSetup("second"))
	public, first, second := m.connectionManager[0], m.connectionManager[1], m.connectionManager[2]
	require.NoError(t, m.Connect(t.Context()), "Connect must not error")
	publicConnections := m.snapshotManagedConnections(public)
	firstConnections, secondConnections := m.snapshotManagedConnections(first), m.snapshotManagedConnections(second)
	require.Len(t, firstConnections, 1, "Connect must connect the first optional setup")
	require.Len(t, secondConnections, 1, "Connect must connect the second optional setup")
	require.Equal(t, 1, firstConnections[0].Subscriptions().Len(), "Connect must store the first optional connection's subscription")
	require.Equal(t, 1, secondConnections[0].Subscriptions().Len(), "Connect must store the second optional connection's subscription")
	drop := func(conn Connection) {
		require.NoError(t, conn.SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("drop")), "SendRawMessage must not error")
	}

	drop(firstConnections[0])
	require.Eventually(t, func() bool { return len(m.ReadMessageErrors) == 1 }, 5*time.Second, time.Millisecond, "the first lost connection must report its fault")
	drop(secondConnections[0])
	lost, ok := secondConnections[0].(*connection)
	require.True(t, ok, "the second optional connection must be a *connection")
	require.Eventually(t, func() bool { return !lost.IsConnected() }, 5*time.Second, time.Millisecond, "the second optional connection must be lost")
	timer := time.NewTimer(time.Hour)
	t.Cleanup(func() { timer.Stop() })
	assert.False(t, m.observeConnection(t.Context(), timer), "observeConnection should keep monitoring")
	assert.True(t, m.IsConnected(), "observeConnection should leave the manager connected")
	assert.Equal(t, publicConnections, m.snapshotManagedConnections(public), "observeConnection should leave the required connection up")
	assert.Empty(t, m.snapshotManagedConnections(first), "observeConnection should retire the optional connection whose fault it read")
	assert.Empty(t, m.snapshotManagedConnections(second), "observeConnection should retire an optional connection whose fault was dropped")
	assert.Equal(t, 1, first.retryFailures, "observeConnection should retry the optional setup whose fault it read")
	assert.Equal(t, 1, second.retryFailures, "observeConnection should retry the optional setup whose fault was dropped")
	// A caller can still hold a retired connection, which lists no subscriptions once retired
	assert.Zero(t, firstConnections[0].Subscriptions().Len(), "observeConnection should clear the store of the optional connection whose fault it read")
	assert.Zero(t, secondConnections[0].Subscriptions().Len(), "observeConnection should clear the store of an optional connection whose fault was dropped")
}

func TestConnectionLost(t *testing.T) {
	t.Parallel()
	conn := &connection{}
	assert.True(t, connectionLost(conn), "connectionLost should be true for a connection that is not connected")
	assert.False(t, connectionLost(struct{ Connection }{conn}), "connectionLost should be false for a connection that does not report its status")
	conn.setConnectedStatus(true)
	assert.False(t, connectionLost(conn), "connectionLost should be false for a connected connection")
}

func TestIsolateConnectionFault(t *testing.T) {
	t.Parallel()
	fault := func(conn Connection) error {
		return &connectionFaultError{connection: conn, err: fmt.Errorf("%w: %w", errDastardlyReason, errConnectionFault)}
	}
	isolate := func(t *testing.T, m *Manager, err error) bool {
		t.Helper()
		handled, ok := lifecycleWithin(t, func() bool { return m.isolateConnectionFault(t.Context(), err) })
		require.True(t, ok, "isolateConnectionFault must return within five seconds")
		return handled
	}
	drop := func(t *testing.T, conn Connection) {
		t.Helper()
		lost, ok := conn.(*connection)
		require.True(t, ok, "the connection must be a *connection")
		sendErr, sent := lifecycleWithin(t, func() error {
			return lost.SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("drop"))
		})
		require.True(t, sent, "SendRawMessage must return within five seconds")
		require.NoError(t, sendErr, "SendRawMessage must not error")
		require.Eventually(t, func() bool { return !lost.IsConnected() }, 5*time.Second, time.Millisecond, "the connection must be lost")
	}
	setup := func(m **Manager, wsURL string, dial func(context.Context, Connection) error, filter string, optional bool, channels ...string) *ConnectionSetup {
		if len(channels) == 0 {
			channels = []string{filter}
		}
		s := lifecycleTestSetup(m, wsURL, filter, dial, func(context.Context) (subscription.List, error) {
			subs := make(subscription.List, len(channels))
			for i, channel := range channels {
				subs[i] = &subscription.Subscription{Channel: channel}
			}
			return subs, nil
		})
		s.Optional = optional
		return s
	}

	t.Run("waits for connectMu", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.useMultiConnectionManagement = true
		handled := lifecycleAfterConnectMu(t, m, func() bool { return m.isolateConnectionFault(t.Context(), fault(&connection{})) })
		assert.True(t, handled, "isolateConnectionFault should handle the fault of a connection that is not registered")
	})

	t.Run("reports an optional setup lost before retiring it", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleTestServer(t)
		var m *Manager
		// An optional setup is typically an account's, so its report must carry authenticated subscriptions too
		account := lifecycleTestSetup(&m, wsURL, "account", dial, func(context.Context) (subscription.List, error) {
			return subscription.List{{Channel: "account", Authenticated: true}}, nil
		})
		account.Optional = true
		m = newLifecycleTestManager(t, setup(&m, wsURL, dial, "public", false), account)
		public, optional := m.connectionManager[0], m.connectionManager[1]
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		require.Empty(t, drainReports(m), "Connect must report nothing")
		publicConnections, accountConnections := m.snapshotManagedConnections(public), m.snapshotManagedConnections(optional)
		require.Len(t, publicConnections, 1, "Connect must connect the required setup")
		require.Len(t, accountConnections, 1, "Connect must connect the optional setup")
		subs := optional.subscriptions.List()
		require.Len(t, subs, 1, "Connect must subscribe the optional setup")

		err := fault(accountConnections[0])
		assert.True(t, isolate(t, m, err), "isolateConnectionFault should handle an optional setup's fault")
		assert.Equal(t, []any{ConnectionLost{URL: wsURL, MessageFilter: "account", Subscriptions: subs, Err: err}}, drainReports(m), "isolateConnectionFault should report the optional setup alone lost, with the subscriptions it held")
		assert.Empty(t, m.snapshotManagedConnections(optional), "isolateConnectionFault should retire the optional setup's connection")
		assert.True(t, public.downSince.IsZero(), "isolateConnectionFault should not mark the other setups down")

		assert.True(t, isolate(t, m, err), "isolateConnectionFault should handle the fault of a connection already retired")
		assert.Empty(t, drainReports(m), "isolateConnectionFault should not report the fault of a connection already retired")
		assert.False(t, isolate(t, m, fault(publicConnections[0])), "isolateConnectionFault should leave a required setup's fault to the reconnection")
		assert.Empty(t, drainReports(m), "isolateConnectionFault should leave a required setup's report to the reconnection")
	})

	for _, tc := range []struct {
		name              string
		faultFirst        bool
		secondRequestOnly bool
	}{
		{name: "reports a lost optional setup registered after the faulted one", faultFirst: true},
		{name: "reports a lost optional setup registered before the faulted one", faultFirst: false},
		{name: "reports a lost request-only optional setup registered after the faulted one", faultFirst: true, secondRequestOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleDropServer(t)
			// In-memory test servers share one URL, so the second setup's gets a path of its own, as a venue's private
			// endpoint differs from its public one
			otherURL, otherDial := lifecycleDropServer(t)
			otherURL += "/private"
			var m *Manager
			secondSetup := setup(&m, otherURL, otherDial, "second", true)
			if tc.secondRequestOnly {
				secondSetup.SubscriptionsNotRequired = true
				secondSetup.GenerateSubscriptions, secondSetup.Subscriber, secondSetup.Unsubscriber = nil, nil, nil
			}
			m = newLifecycleTestManager(t, setup(&m, wsURL, dial, "public", false), setup(&m, wsURL, dial, "first", true), secondSetup)
			first, second := m.connectionManager[1], m.connectionManager[2]
			require.NoError(t, m.Connect(t.Context()), "Connect must not error")
			firstConnections, secondConnections := m.snapshotManagedConnections(first), m.snapshotManagedConnections(second)
			require.Len(t, firstConnections, 1, "Connect must connect the first optional setup")
			require.Len(t, secondConnections, 1, "Connect must connect the second optional setup")
			firstSubs, secondSubs := first.subscriptions.List(), second.subscriptions.List()
			faulted, dropped := firstConnections[0], secondConnections[0]
			if !tc.faultFirst {
				faulted, dropped = dropped, faulted
			}
			drop(t, dropped)

			err := fault(faulted)
			firstErr, secondErr := err, ErrNotConnected
			if !tc.faultFirst {
				firstErr, secondErr = secondErr, firstErr
			}
			assert.True(t, isolate(t, m, err), "isolateConnectionFault should handle an optional setup's fault")
			assert.ElementsMatch(t, []any{
				ConnectionLost{URL: wsURL, MessageFilter: "first", Subscriptions: firstSubs, Err: firstErr},
				ConnectionLost{URL: otherURL, MessageFilter: "second", Subscriptions: secondSubs, Err: secondErr},
			}, drainReports(m), "isolateConnectionFault should report each optional setup it retires lost")
			assert.Empty(t, m.snapshotManagedConnections(first), "isolateConnectionFault should retire the first optional setup")
			assert.Empty(t, m.snapshotManagedConnections(second), "isolateConnectionFault should retire the second optional setup")
			assert.False(t, first.downSince.IsZero(), "isolateConnectionFault should mark the first optional setup down")
			assert.False(t, second.downSince.IsZero(), "isolateConnectionFault should mark the second optional setup down")
		})
	}

	for _, tc := range []struct {
		name           string
		optional       bool
		lostConnection int
		splitFault     bool
	}{
		{name: "reports an optional setup found lost on its first connection", optional: true, lostConnection: 0},
		{name: "reports an optional setup found lost on its middle connection", optional: true, lostConnection: 1},
		{name: "reports an optional setup found lost on its last connection", optional: true, lostConnection: 2},
		{name: "leaves a required setup registered after the faulted one and lost on its first connection to the reconnection", lostConnection: 0},
		{name: "leaves a required setup registered after the faulted one and lost on its middle connection to the reconnection", lostConnection: 1},
		{name: "leaves a required setup registered after the faulted one and lost on its last connection to the reconnection", lostConnection: 2},
		{name: "reports every subscription of an optional setup with its middle connection's fault though its first is lost too", optional: true, lostConnection: 1, splitFault: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleDropServer(t)
			splitURL, splitDial := lifecycleDropServer(t)
			splitURL += "/split"
			var m *Manager
			splitSetup := setup(&m, splitURL, splitDial, "split", tc.optional, "one", "two", "three")
			splitSetup.MaxSubscriptions = 1
			m = newLifecycleTestManager(t, setup(&m, wsURL, dial, "public", false), setup(&m, wsURL, dial, "owner", true), splitSetup)
			owner, split := m.connectionManager[1], m.connectionManager[2]
			require.NoError(t, m.Connect(t.Context()), "Connect must not error")
			ownerConnections, splitConnections := m.snapshotManagedConnections(owner), m.snapshotManagedConnections(split)
			require.Len(t, ownerConnections, 1, "Connect must connect the optional setup")
			require.Len(t, splitConnections, 3, "Connect must connect the split setup on a connection for each subscription")
			// A setup's store lists its subscriptions in no set order
			byChannel := func(a, b *subscription.Subscription) int { return strings.Compare(a.Channel, b.Channel) }
			ownerSubs, splitSubs := owner.subscriptions.List(), split.subscriptions.List()
			slices.SortFunc(splitSubs, byChannel)

			drop(t, splitConnections[tc.lostConnection])
			err := fault(ownerConnections[0])
			var cause error
			if tc.splitFault {
				select {
				case err = <-m.ReadMessageErrors:
				case <-time.After(5 * time.Second):
					require.FailNow(t, "the lost connection's reader must queue its fault")
				}
				var lostFault *connectionFaultError
				require.ErrorAs(t, err, &lostFault, "the queued fault must be a connection fault")
				require.Same(t, splitConnections[tc.lostConnection], lostFault.connection, "the queued fault must be the lost connection's")
				cause = lostFault.err
				drop(t, splitConnections[0])
			}
			handled := isolate(t, m, err)
			reports := drainReports(m)
			if !tc.optional {
				assert.False(t, handled, "isolateConnectionFault should leave a required setup's lost connection to the reconnection")
				assert.Empty(t, reports, "isolateConnectionFault should leave the reports to the reconnection")
				assert.Len(t, m.snapshotManagedConnections(owner), 1, "isolateConnectionFault should leave the faulted optional setup to the reconnection")
				assert.Len(t, m.snapshotManagedConnections(split), len(splitConnections), "isolateConnectionFault should leave the required setup's connections to the reconnection")
				for i, conn := range splitConnections {
					if i == tc.lostConnection {
						continue
					}
					up, ok := conn.(*connection)
					require.True(t, ok, "the split setup's connection must be a *connection")
					assert.Truef(t, up.IsConnected(), "isolateConnectionFault should leave the required setup's connection %d up for the reconnection", i)
				}
				subs := split.subscriptions.List()
				slices.SortFunc(subs, byChannel)
				assert.Equal(t, splitSubs, subs, "isolateConnectionFault should leave the required setup's subscriptions for the reconnection's report")
				return
			}
			for _, report := range reports {
				if lost, ok := report.(ConnectionLost); ok {
					slices.SortFunc(lost.Subscriptions, byChannel)
				}
			}
			want := []any{ConnectionLost{URL: splitURL, MessageFilter: "split", Subscriptions: splitSubs, Err: err}}
			if !tc.splitFault {
				want = []any{
					ConnectionLost{URL: wsURL, MessageFilter: "owner", Subscriptions: ownerSubs, Err: err},
					ConnectionLost{URL: splitURL, MessageFilter: "split", Subscriptions: splitSubs, Err: ErrNotConnected},
				}
			}
			assert.True(t, handled, "isolateConnectionFault should handle an optional setup's fault")
			assert.ElementsMatch(t, want, reports, "isolateConnectionFault should report each optional setup it retires lost, with every subscription it held")
			if tc.splitFault {
				// The expected report holds the fault handed over, so only its cause shows whether that fault was rewritten
				assert.ErrorIs(t, err, cause, "isolateConnectionFault should report the lost connection's own cause")
			}
			assert.Empty(t, m.snapshotManagedConnections(split), "isolateConnectionFault should retire every connection of the split setup")
			assert.Equal(t, tc.splitFault, len(m.snapshotManagedConnections(owner)) == 1, "isolateConnectionFault should retire the owner only on its own fault")
		})
	}

	t.Run("leaves a required request-only setup found lost to the reconnection", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleDropServer(t)
		var m *Manager
		requestSetup := setup(&m, wsURL, dial, "requests", false)
		requestSetup.SubscriptionsNotRequired = true
		requestSetup.GenerateSubscriptions, requestSetup.Subscriber, requestSetup.Unsubscriber = nil, nil, nil
		m = newLifecycleTestManager(t, setup(&m, wsURL, dial, "public", false), setup(&m, wsURL, dial, "owner", true), requestSetup)
		owner, requests := m.connectionManager[1], m.connectionManager[2]
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		ownerConnections, requestConnections := m.snapshotManagedConnections(owner), m.snapshotManagedConnections(requests)
		require.Len(t, ownerConnections, 1, "Connect must connect the optional setup")
		require.Len(t, requestConnections, 1, "Connect must connect the request-only setup")

		drop(t, requestConnections[0])
		assert.False(t, isolate(t, m, fault(ownerConnections[0])), "isolateConnectionFault should leave a required request-only setup found lost to the reconnection")
		assert.Empty(t, drainReports(m), "isolateConnectionFault should leave the reports to the reconnection")
		assert.Len(t, m.snapshotManagedConnections(owner), 1, "isolateConnectionFault should leave the faulted optional setup to the reconnection")
		assert.Len(t, m.snapshotManagedConnections(requests), 1, "isolateConnectionFault should leave the request-only setup's connection to the reconnection")
	})

	for _, tc := range []struct {
		name         string
		siblingLost  bool
		retiredFault bool
	}{
		{name: "leaves a fault it did not read to the monitor"},
		{name: "leaves a fault it did not read to the monitor once it finds another setup lost", siblingLost: true},
		{name: "leaves a fault it did not read to the monitor on the fault of a connection already retired", retiredFault: true},
		{name: "leaves a fault it did not read to the monitor on the fault of a connection already retired once it finds another setup lost", siblingLost: true, retiredFault: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleDropServer(t)
			var m *Manager
			m = newLifecycleTestManager(t, setup(&m, wsURL, dial, "public", false), setup(&m, wsURL, dial, "first", true), setup(&m, wsURL, dial, "second", true))
			public, first, second := m.connectionManager[0], m.connectionManager[1], m.connectionManager[2]
			require.NoError(t, m.Connect(t.Context()), "Connect must not error")
			publicConnections, firstConnections, secondConnections := m.snapshotManagedConnections(public), m.snapshotManagedConnections(first), m.snapshotManagedConnections(second)
			require.Len(t, publicConnections, 1, "Connect must connect the required setup")
			require.Len(t, firstConnections, 1, "Connect must connect the first optional setup")
			require.Len(t, secondConnections, 1, "Connect must connect the second optional setup")
			err := fault(firstConnections[0])
			if tc.retiredFault {
				require.True(t, isolate(t, m, err), "isolateConnectionFault must handle the first optional setup's fault")
				require.Len(t, drainReports(m), 1, "the first optional setup must be reported lost")
			}

			// A reader can queue its fault while the scan runs, and a required connection's fault needs the monitor's reconnection
			queued := fault(publicConnections[0])
			select {
			case m.ReadMessageErrors <- queued:
			default:
				require.FailNow(t, "the fault channel must have room for the queued fault")
			}
			if tc.siblingLost {
				// The channel is full when the second optional setup's connection drops, so the scan must find that loss itself
				drop(t, secondConnections[0])
			}
			assert.True(t, isolate(t, m, err), "isolateConnectionFault should handle an optional setup's fault")
			var lostSetups int
			if !tc.retiredFault {
				lostSetups++
			}
			if tc.siblingLost {
				lostSetups++
			}
			assert.Len(t, drainReports(m), lostSetups, "isolateConnectionFault should report each optional setup it retires lost")
			require.Len(t, m.ReadMessageErrors, 1, "isolateConnectionFault must leave the queued fault in the channel")
			assert.Equal(t, queued, <-m.ReadMessageErrors, "isolateConnectionFault should leave a fault it did not read to the monitor")
		})
	}

	t.Run("checks the other connections on the fault of a connection already retired", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleDropServer(t)
		var m *Manager
		m = newLifecycleTestManager(t, setup(&m, wsURL, dial, "public", false), setup(&m, wsURL, dial, "first", true), setup(&m, wsURL, dial, "second", true), setup(&m, wsURL, dial, "third", true))
		public, first, second, third := m.connectionManager[0], m.connectionManager[1], m.connectionManager[2], m.connectionManager[3]
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		publicConnections, firstConnections, secondConnections := m.snapshotManagedConnections(public), m.snapshotManagedConnections(first), m.snapshotManagedConnections(second)
		require.Len(t, publicConnections, 1, "Connect must connect the required setup")
		require.Len(t, firstConnections, 1, "Connect must connect the first optional setup")
		require.Len(t, secondConnections, 1, "Connect must connect the second optional setup")
		thirdConnections := m.snapshotManagedConnections(third)
		require.Len(t, thirdConnections, 1, "Connect must connect the third optional setup")
		secondSubs, thirdSubs := second.subscriptions.List(), third.subscriptions.List()
		retired := fault(firstConnections[0])
		require.True(t, isolate(t, m, retired), "isolateConnectionFault must handle the first optional setup's fault")
		require.Len(t, drainReports(m), 1, "the first optional setup must be reported lost")

		// The fault channel holds one fault, so a retired connection's fault can be all that reports other losses
		drop(t, secondConnections[0])
		drop(t, thirdConnections[0])
		assert.True(t, isolate(t, m, retired), "isolateConnectionFault should handle the fault of a connection already retired")
		assert.Equal(t, []any{
			ConnectionLost{URL: wsURL, MessageFilter: "second", Subscriptions: secondSubs, Err: ErrNotConnected},
			ConnectionLost{URL: wsURL, MessageFilter: "third", Subscriptions: thirdSubs, Err: ErrNotConnected},
		}, drainReports(m), "isolateConnectionFault should report each optional setup it finds lost on the fault of a connection already retired")
		assert.Empty(t, m.snapshotManagedConnections(second), "isolateConnectionFault should retire an optional setup it finds lost on the fault of a connection already retired")
		assert.Empty(t, m.snapshotManagedConnections(third), "isolateConnectionFault should retire every optional setup it finds lost, not only the first")

		drop(t, publicConnections[0])
		assert.False(t, isolate(t, m, retired), "isolateConnectionFault should leave a required setup it finds lost on the fault of a connection already retired to the reconnection")
		assert.Empty(t, drainReports(m), "isolateConnectionFault should leave that required setup's report to the reconnection")
	})
}

func TestRetryOptionalSetup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// lost is whether the optional setup connects and is then reported lost, rather than failing to connect
		lost            bool
		retryFails      bool
		generationFails bool
		// partial is whether the retry generates the setup's subscriptions with ErrSubscriptionPartial
		partial bool
		// refused is whether the retry's subscriber refuses every subscription, leaving the setup connected without any
		refused   bool
		foundLost bool
		// empty is whether the retry generates no subscriptions, leaving it nothing to dial, so a flush reconnects the setup
		empty bool
		// discarded is whether the setup generates no subscriptions once the retry has dialled, so the retry discards its
		// connection and a flush reconnects the setup
		discarded                  bool
		generationFailsOnceDialled bool
		secondDialFails            bool
		notDue                     bool
		requestOnly                bool
		restored                   bool
	}{
		{name: "reports a lost setup restored once it reconnects", lost: true, restored: true},
		{name: "reports a lost setup restored once it reconnects with a partial subscription error", lost: true, partial: true, restored: true},
		{name: "reports a lost setup restored once it reconnects though every subscription is refused", lost: true, refused: true, restored: true},
		{name: "reports a setup restored without subscriptions lost again once a retired connection's fault finds it lost", lost: true, refused: true, foundLost: true, restored: true},
		{name: "reports a lost setup restored once a flush reconnects it after a retry with nothing to dial", lost: true, empty: true, restored: true},
		{name: "reports a lost setup restored once a flush reconnects it after a retry with nothing to dial and a partial subscription error", lost: true, empty: true, partial: true, restored: true},
		{name: "reports a lost setup restored once a flush reconnects it after a retry discards its connection", lost: true, discarded: true, restored: true},
		{name: "reports a lost request-only setup restored once it reconnects", lost: true, requestOnly: true, restored: true},
		{name: "reports nothing for a setup never reported lost"},
		{name: "reports nothing while a lost setup's retry fails", lost: true, retryFails: true},
		{name: "reports nothing while a lost setup's retry fails to generate its subscriptions", lost: true, generationFails: true},
		{name: "reports nothing while a lost setup's retry fails to generate its subscriptions once dialled", lost: true, generationFailsOnceDialled: true},
		{name: "reports nothing while a lost setup's retry fails to dial its second connection", lost: true, secondDialFails: true},
		{name: "reports nothing while a lost setup's retry is not yet due", lost: true, notDue: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleTestServer(t)
			var accountUp, partial, refused, empty, vanish, failOnceDialled, generationFails atomic.Bool
			var dials, failFrom atomic.Int32
			accountUp.Store(tc.lost)
			var m *Manager
			account := lifecycleTestSetup(&m, wsURL, "account", func(ctx context.Context, conn Connection) error {
				if !accountUp.Load() {
					return errDastardlyReason
				}
				if from := failFrom.Load(); from != 0 && dials.Add(1) >= from {
					return errDastardlyReason
				}
				if vanish.Load() {
					empty.Store(true)
				}
				if failOnceDialled.Load() {
					generationFails.Store(true)
				}
				return dial(ctx, conn)
			}, func(context.Context) (subscription.List, error) {
				if generationFails.Load() {
					return nil, errDastardlyReason
				}
				var subs subscription.List
				if !empty.Load() {
					subs = subscription.List{{Channel: "account"}}
					if tc.secondDialFails {
						subs = append(subs, &subscription.Subscription{Channel: "orders"})
					}
				}
				if partial.Load() {
					return subs, ErrSubscriptionPartial
				}
				return subs, nil
			})
			account.Optional = true
			wantConnections := 1
			if tc.secondDialFails {
				account.MaxSubscriptions, wantConnections = 1, 2
			}
			subscribe := account.Subscriber
			account.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
				if refused.Load() {
					return errDastardlyReason
				}
				return subscribe(ctx, conn, subs)
			}
			if tc.requestOnly {
				account.SubscriptionsNotRequired = true
				account.GenerateSubscriptions, account.Subscriber, account.Unsubscriber = nil, nil, nil
			}
			m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", dial, func(context.Context) (subscription.List, error) {
				return subscription.List{{Channel: "public"}}, nil
			}), account)
			optional := m.connectionManager[1]
			require.NoError(t, m.Connect(t.Context()), "Connect must not error for an optional setup's failure")
			var retired Connection
			var lossAt time.Time
			if tc.lost {
				connections := m.snapshotManagedConnections(optional)
				require.Len(t, connections, wantConnections, "Connect must connect the optional setup")
				retired = connections[0]
				require.True(t, m.isolateConnectionFault(t.Context(), &connectionFaultError{connection: connections[0], err: errConnectionFault}), "isolateConnectionFault must handle the optional setup's fault")
				require.Len(t, drainReports(m), 1, "the optional setup must be reported lost")
				lossAt = optional.downSince
				// Windows' clock can give the loss and the restore the same reading, so wait for a later reading before the retry
				afterLoss := time.Now()
				require.Eventually(t, func() bool { return time.Since(afterLoss) > 0 }, time.Minute, time.Microsecond, "the clock must move past the loss")
			}
			if tc.requestOnly {
				// A flush skips a request-only setup, which only a retry reconnects
				flushErr, flushed := lifecycleWithin(t, func() error { return m.FlushChannels(t.Context()) })
				require.True(t, flushed, "FlushChannels must return within five seconds")
				require.NoError(t, flushErr, "FlushChannels must not error")
				assert.Empty(t, drainReports(m), "FlushChannels should report nothing for a lost request-only setup")
				assert.Equal(t, lossAt, optional.downSince, "FlushChannels should leave a lost request-only setup marked down since its loss")
			}
			accountUp.Store(!tc.retryFails)
			partial.Store(tc.partial)
			refused.Store(tc.refused)
			empty.Store(tc.empty)
			vanish.Store(tc.discarded)
			failOnceDialled.Store(tc.generationFailsOnceDialled)
			generationFails.Store(tc.generationFails)
			if tc.secondDialFails {
				failFrom.Store(2)
			}
			if !tc.notDue {
				m.m.Lock()
				optional.retryAt = time.Now().Add(-time.Second)
				m.m.Unlock()
			}

			m.retryOptionalSetup(t.Context(), 1, optional)
			settled := tc.empty || tc.discarded
			connects := !settled && !tc.retryFails && !tc.generationFails && !tc.generationFailsOnceDialled && !tc.secondDialFails && !tc.notDue
			assert.Equal(t, connects, len(m.snapshotManagedConnections(optional)) == 1, "retryOptionalSetup should connect the setup unless it is not yet due, fails or has nothing to connect")
			reports := drainReports(m)
			if settled {
				assert.Empty(t, reports, "retryOptionalSetup should report nothing while it has nothing to connect")
				assert.Equal(t, lossAt, optional.downSince, "retryOptionalSetup should leave a lost setup marked down since its loss while it has nothing to connect")
				empty.Store(false)
				vanish.Store(false)
				partial.Store(false)
				flushErr, flushed := lifecycleWithin(t, func() error { return m.FlushChannels(t.Context()) })
				require.True(t, flushed, "FlushChannels must return within five seconds")
				require.NoError(t, flushErr, "FlushChannels must not error")
				reports = drainReports(m)
			}
			if !tc.restored {
				assert.Empty(t, reports, "retryOptionalSetup should report a setup restored only once it reconnects after being reported lost")
				assert.Equal(t, lossAt, optional.downSince, "retryOptionalSetup should leave a lost setup marked down since its loss until it reconnects")
				return
			}
			require.Len(t, reports, 1, "the setup must be reported restored once it reconnects")
			restored, ok := reports[0].(ConnectionRestored)
			require.True(t, ok, "the report must be a ConnectionRestored")
			assert.Equal(t, tc.refused || tc.requestOnly, optional.subscriptions.Len() == 0, "the setup should hold its subscriptions again unless they were refused or it needs none")
			assert.Equal(t, wsURL, restored.URL, "the restored report should name the setup's URL")
			assert.Equal(t, "account", restored.MessageFilter, "the restored report should carry the setup's message filter")
			assert.Equal(t, optional.subscriptions.List(), restored.Subscriptions, "the restored report should carry the subscriptions the setup holds again")
			assert.Positive(t, restored.Downtime, "the restored report should carry the time since the loss")
			assert.True(t, optional.downSince.IsZero(), "the setup's down time should be cleared once it is reported restored")

			connections := m.snapshotManagedConnections(optional)
			require.Len(t, connections, 1, "the setup must be connected once it is reported restored")
			subs := optional.subscriptions.List()
			fault := &connectionFaultError{connection: connections[0], err: errConnectionFault}
			var reason error = fault
			if tc.foundLost {
				var restoredConnection *connection
				restoredConnection, ok = connections[0].(*connection)
				require.True(t, ok, "the setup's connection must be a *connection")
				require.NoError(t, restoredConnection.Connection.NetConn().Close(), "closing the setup's socket must not error")
				require.Eventually(t, func() bool { return !restoredConnection.IsConnected() }, 5*time.Second, time.Millisecond, "the setup's connection must be lost")
				fault.connection, reason = retired, ErrNotConnected
			}
			// Bounded, as a retry that left the manager's lock held would otherwise block the test until go test's timeout
			handled, ok := lifecycleWithin(t, func() bool { return m.isolateConnectionFault(t.Context(), fault) })
			require.True(t, ok, "isolateConnectionFault must return within five seconds")
			require.True(t, handled, "isolateConnectionFault must handle the fault")
			assert.Equal(t, []any{ConnectionLost{URL: wsURL, MessageFilter: "account", Subscriptions: subs, Err: reason}}, drainReports(m), "isolateConnectionFault should report the restored setup lost again, with the subscriptions it holds")
		})
	}
	t.Run("authenticated only setup retried only with authentication", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleTestServer(t)
		var accountUp atomic.Bool
		var dials, logins atomic.Int32
		var m *Manager
		account := lifecycleTestSetup(&m, wsURL, "account", func(ctx context.Context, conn Connection) error {
			dials.Add(1)
			if !accountUp.Load() {
				return errDastardlyReason
			}
			return dial(ctx, conn)
		}, func(context.Context) (subscription.List, error) {
			return subscription.List{{Channel: "account"}}, nil
		})
		account.Optional, account.AuthenticatedOnly = true, true
		account.Authenticate = func(context.Context, Connection) error {
			logins.Add(1)
			return nil
		}
		m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", dial, func(context.Context) (subscription.List, error) {
			return subscription.List{{Channel: "public"}}, nil
		}), account)
		m.SetCanUseAuthenticatedEndpoints(true)
		optional := m.connectionManager[1]
		err, ok := lifecycleWithin(t, func() error { return m.Connect(t.Context()) })
		require.True(t, ok, "Connect must return within five seconds")
		require.NoError(t, err, "Connect must not error for an optional setup's failure")
		require.Equal(t, 1, optional.retryFailures, "Connect must count the optional setup's failure")
		accountUp.Store(true)
		dueAt := time.Now().Add(-time.Second)
		_, ok = lifecycleWithin(t, func() struct{} {
			m.m.Lock()
			optional.retryAt = dueAt
			m.m.Unlock()
			return struct{}{}
		})
		require.True(t, ok, "the manager's lock must be free within five seconds of Connect returning")
		retry := func() bool {
			_, ok := lifecycleWithin(t, func() struct{} { m.retryOptionalSetup(t.Context(), 1, optional); return struct{}{} })
			return ok
		}

		m.SetCanUseAuthenticatedEndpoints(false)
		require.True(t, retry(), "retryOptionalSetup must return within five seconds")
		assert.Equal(t, int32(1), dials.Load(), "retryOptionalSetup should not dial an authenticated only setup without authentication")
		assert.Zero(t, logins.Load(), "retryOptionalSetup should not log in for an authenticated only setup without authentication")
		assert.Empty(t, m.snapshotManagedConnections(optional), "retryOptionalSetup should not connect an authenticated only setup without authentication")
		_, err = lifecycleAccountConnection(t, m)
		assert.ErrorIs(t, err, ErrNotConnected, "GetConnection should not return a connection for an authenticated only setup without authentication")
		assert.Equal(t, 1, optional.retryFailures, "retryOptionalSetup should keep an authenticated only setup's failures without authentication")
		assert.Equal(t, dueAt, optional.retryAt, "retryOptionalSetup should keep an authenticated only setup's retry time without authentication")

		m.SetCanUseAuthenticatedEndpoints(true)
		require.True(t, retry(), "retryOptionalSetup must return within five seconds")
		assert.Equal(t, int32(2), dials.Load(), "retryOptionalSetup should dial an authenticated only setup with authentication")
		assert.Equal(t, int32(1), logins.Load(), "retryOptionalSetup should log in on the connection of an authenticated only setup")
		conns := m.snapshotManagedConnections(optional)
		require.Len(t, conns, 1, "retryOptionalSetup must connect an authenticated only setup with authentication")
		conn, err := lifecycleAccountConnection(t, m)
		require.NoError(t, err, "GetConnection must not error for an authenticated only setup connected with authentication")
		assert.Same(t, conns[0], conn, "GetConnection should return the authenticated only setup's connection")
		assert.Zero(t, optional.retryFailures, "retryOptionalSetup should clear the failures of a setup it connects")
		assert.Zero(t, optional.retryAt, "retryOptionalSetup should clear the retry time of a setup it connects")
	})
}

func TestManagerSetupEligible(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                             string
		authenticatedOnly, authenticated bool
		eligible                         bool
	}{
		{name: "setup without authentication", eligible: true},
		{name: "setup with authentication", authenticated: true, eligible: true},
		{name: "authenticated only setup without authentication", authenticatedOnly: true},
		{name: "authenticated only setup with authentication", authenticatedOnly: true, authenticated: true, eligible: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := NewManager()
			m.SetCanUseAuthenticatedEndpoints(tc.authenticated)
			ws := &websocket{setup: &ConnectionSetup{AuthenticatedOnly: tc.authenticatedOnly}}
			assert.Equal(t, tc.eligible, m.setupEligible(ws), "setupEligible should report whether the setup may be connected")
		})
	}
}

func TestManagerOptionalRetryDue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*Manager, *websocket)
		due    bool
	}{
		{name: "optional setup whose retry time has passed", due: true},
		{name: "optional setup with no retry time", change: func(_ *Manager, ws *websocket) { ws.retryAt = time.Time{} }, due: true},
		{name: "several failures counted", change: func(_ *Manager, ws *websocket) { ws.retryFailures = 5 }, due: true},
		{name: "manager disabled", change: func(m *Manager, _ *websocket) { m.setEnabled(false) }},
		{name: "manager disconnected", change: func(m *Manager, _ *websocket) { m.setState(disconnectedState) }},
		{name: "manager connecting", change: func(m *Manager, _ *websocket) { m.setState(connectingState) }},
		{name: "required setup", change: func(_ *Manager, ws *websocket) { ws.setup.Optional = false }},
		{name: "no failure counted", change: func(_ *Manager, ws *websocket) { ws.retryFailures = 0 }},
		{name: "retry time not yet reached", change: func(_ *Manager, ws *websocket) { ws.retryAt = time.Now().Add(time.Hour) }},
		{name: "retry time half a second away", change: func(_ *Manager, ws *websocket) { ws.retryAt = time.Now().Add(500 * time.Millisecond) }},
		{name: "retry time half a millisecond away", change: func(_ *Manager, ws *websocket) { ws.retryAt = time.Now().Add(500 * time.Microsecond) }},
		{name: "retry time reached", change: func(_ *Manager, ws *websocket) { ws.retryAt = time.Now() }, due: true},
		{name: "setup connected meanwhile", change: func(_ *Manager, ws *websocket) { ws.connections = []Connection{&fakeConnection{}} }},
		{name: "setup holding two connections", change: func(_ *Manager, ws *websocket) { ws.connections = []Connection{&fakeConnection{}, &fakeConnection{}} }},
		{name: "authenticated only setup without authentication", change: func(_ *Manager, ws *websocket) { ws.setup.AuthenticatedOnly = true }},
		{name: "authenticated only setup with authentication", change: func(m *Manager, ws *websocket) {
			ws.setup.AuthenticatedOnly = true
			m.SetCanUseAuthenticatedEndpoints(true)
		}, due: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// The clock stands still in the bubble, so a retry time moments away is still ahead when it is checked
			synctest.Test(t, func(t *testing.T) {
				time.Sleep(250 * time.Millisecond) // Off the whole second a bubble starts on, so a clock cut to one is seen
				m := NewManager()
				m.setEnabled(true)
				m.setState(connectedState)
				ws := &websocket{setup: &ConnectionSetup{Optional: true}, retryFailures: 1, retryAt: time.Now().Add(-time.Second)}
				if tc.change != nil {
					tc.change(m, ws)
				}
				m.m.Lock()
				due := m.optionalRetryDue(ws)
				m.m.Unlock()
				assert.Equal(t, tc.due, due, "optionalRetryDue should report whether the setup's retry is due")
			})
		})
	}
}

func TestManagerDiscardDialled(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// dial is whether the connection is dialled first, and lose whether its socket is then closed under it
		dial, lose bool
		dialErr    error
	}{
		{name: "dialled connection", dial: true, dialErr: errDastardlyReason},
		{name: "connection never dialled", dialErr: errDastardlyReason},
		{name: "dialled connection already lost", dial: true, lose: true, dialErr: errDastardlyReason},
		{name: "dialled connection whose connector succeeded", dial: true},
		{name: "connection never dialled whose connector returned no error"},
		{name: "dialled connection already lost whose connector succeeded", dial: true, lose: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleTestServer(t)
			m := newLifecycleTestManager(t)
			conn := m.createConnectionFromSetup(&ConnectionSetup{URL: wsURL})
			if tc.dial {
				require.NoError(t, dial(t.Context(), conn), "dial must not error")
				require.True(t, conn.IsConnected(), "the connection must be connected once dialled")
			}
			if tc.lose {
				require.NoError(t, conn.Connection.NetConn().Close(), "closing the connection's socket must not error")
			}
			dialled := &dialledConnection{conn: conn, err: tc.dialErr}
			exp := *dialled
			_, ok := lifecycleWithin(t, func() struct{} {
				m.m.Lock()
				defer m.m.Unlock()
				m.discardDialled(dialled)
				return struct{}{}
			})
			require.True(t, ok, "discardDialled must return within five seconds")
			assert.Equal(t, exp, *dialled, "discardDialled should leave the dialled connection's record as it was")
			assert.False(t, conn.IsConnected(), "discardDialled should leave the connection disconnected")
			select {
			case <-conn.closed:
			default:
				assert.Fail(t, "discardDialled should close the connection's closed channel")
			}
			if tc.dial {
				_, err := conn.Connection.NetConn().Write([]byte("after discard"))
				assert.ErrorIs(t, err, net.ErrClosed, "discardDialled should close the connection's socket")
			}
			assert.Empty(t, m.connections, "discardDialled should track no connection")
		})
	}
}

func TestManagerDialUnlocked(t *testing.T) {
	t.Parallel()
	shutDownAndReconnect := func(t *testing.T, m *Manager, _ *websocket) {
		t.Helper()
		assert.NoError(t, m.Shutdown(), "Shutdown should not error")
		m.setState(connectedState)
	}
	for _, tc := range []struct {
		name string
		// meanwhile runs in the connector, once it has dialled, while dialUnlocked has released the manager's lock
		meanwhile func(*testing.T, *Manager, *websocket)
		// noSocket is whether the connector returns without dialling, as one failing before it reaches the host does
		noSocket          bool
		dialErr           error
		authenticatedOnly bool
		// cancelled cancels the caller's context first, and the connector returns its error rather than dialling
		cancelled bool
		kept      bool
		failures  int
	}{
		{name: "connector dials", kept: true, failures: 1},
		{name: "connector errors before it dials", noSocket: true, dialErr: errDastardlyReason, kept: true, failures: 1},
		{name: "connector dials an authenticated only setup with authentication", authenticatedOnly: true, kept: true, failures: 1},
		{
			name:              "authentication turned off meanwhile for an authenticated only setup",
			meanwhile:         func(_ *testing.T, m *Manager, _ *websocket) { m.SetCanUseAuthenticatedEndpoints(false) },
			authenticatedOnly: true,
			failures:          1,
		},
		{
			name:      "authentication turned off meanwhile for another setup",
			meanwhile: func(_ *testing.T, m *Manager, _ *websocket) { m.SetCanUseAuthenticatedEndpoints(false) },
			kept:      true,
			failures:  1,
		},
		{name: "connector errors", dialErr: errDastardlyReason, kept: true, failures: 1},
		{name: "manager shut down and reconnected meanwhile", meanwhile: shutDownAndReconnect, failures: 1},
		{
			name:      "connector errors once the manager is shut down and reconnected meanwhile",
			meanwhile: shutDownAndReconnect,
			dialErr:   errDastardlyReason,
			failures:  1,
		},
		{
			name: "retry rescheduled meanwhile",
			meanwhile: func(_ *testing.T, m *Manager, ws *websocket) {
				m.m.Lock()
				ws.retryFailures++
				ws.retryAt = time.Now().Add(time.Hour)
				m.m.Unlock()
			},
			failures: 2,
		},
		{
			name: "setup connected meanwhile",
			meanwhile: func(_ *testing.T, m *Manager, ws *websocket) {
				m.m.Lock()
				m.trackConnection(&fakeConnection{subscriptions: subscription.NewStore()}, ws)
				m.m.Unlock()
			},
			failures: 1,
		},
		{
			name:      "manager disabled meanwhile",
			meanwhile: func(_ *testing.T, m *Manager, _ *websocket) { m.setEnabled(false) },
			failures:  1,
		},
		{
			name: "connector errors once the retry is rescheduled meanwhile",
			meanwhile: func(_ *testing.T, m *Manager, ws *websocket) {
				m.m.Lock()
				ws.retryFailures++
				ws.retryAt = time.Now().Add(time.Hour)
				m.m.Unlock()
			},
			dialErr:  errDastardlyReason,
			failures: 2,
		},
		{
			name: "connector errors once the setup is connected meanwhile",
			meanwhile: func(_ *testing.T, m *Manager, ws *websocket) {
				m.m.Lock()
				m.trackConnection(&fakeConnection{subscriptions: subscription.NewStore()}, ws)
				m.m.Unlock()
			},
			dialErr:  errDastardlyReason,
			failures: 1,
		},
		{
			name:      "connector errors once the manager is disabled meanwhile",
			meanwhile: func(_ *testing.T, m *Manager, _ *websocket) { m.setEnabled(false) },
			dialErr:   errDastardlyReason,
			failures:  1,
		},
		{name: "connector given the caller's cancelled context", cancelled: true, noSocket: true, dialErr: context.Canceled, kept: true, failures: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleTestServer(t)
			var m *Manager
			var dialledConn *connection
			var lockFree, ownGroup bool
			var retryAtDialled time.Time
			release := make(chan struct{})
			var releaseOnce sync.Once
			releaseRoutines := func() { releaseOnce.Do(func() { close(release) }) }
			setup := lifecycleTestSetup(&m, wsURL, "account", func(ctx context.Context, conn Connection) error {
				c, ok := conn.(*connection)
				if !ok {
					return common.GetTypeAssertError("*connection", conn)
				}
				dialledConn = c
				if lockFree = m.connectMu.TryLock(); lockFree {
					if lockFree = m.m.TryLock(); lockFree {
						m.m.Unlock()
					}
					m.connectMu.Unlock()
				}
				ownGroup = c.Wg != &m.Wg
				c.Wg.Go(func() { <-release })
				defer func() {
					m.m.Lock()
					retryAtDialled = m.connectionManager[0].retryAt
					m.m.Unlock()
				}()
				if tc.cancelled {
					return ctx.Err()
				}
				if tc.noSocket {
					return tc.dialErr
				}
				if err := dial(ctx, c); err != nil {
					return err
				}
				if tc.meanwhile != nil {
					tc.meanwhile(t, m, m.connectionManager[0])
				}
				return tc.dialErr
			}, func(context.Context) (subscription.List, error) {
				return subscription.List{{Channel: "account"}}, nil
			})
			setup.Optional, setup.AuthenticatedOnly = true, tc.authenticatedOnly
			m = newLifecycleTestManager(t, setup)
			m.SetCanUseAuthenticatedEndpoints(true)
			t.Cleanup(releaseRoutines)
			ws := m.connectionManager[0]
			ws.retryFailures, ws.retryAt = 1, time.Now().Add(-time.Second)
			m.setState(connectedState)

			type result struct {
				dialled *dialledConnection
				held    bool
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			got, ok := lifecycleWithin(t, func() result {
				m.connectMu.Lock()
				m.m.Lock()
				dialled := m.dialUnlocked(ctx, 0, ws)
				connectMuFree, mFree := m.connectMu.TryLock(), m.m.TryLock()
				m.m.Unlock()
				m.connectMu.Unlock()
				return result{dialled: dialled, held: !connectMuFree && !mFree}
			})
			require.True(t, ok, "dialUnlocked must return within five seconds")
			require.NotNil(t, dialledConn, "dialUnlocked must run the setup's connector on a new connection")
			assert.True(t, got.held, "dialUnlocked should return holding the manager's locks")
			assert.True(t, lockFree, "dialUnlocked should release the manager's locks while the connector runs")
			assert.True(t, ownGroup, "the connector's routines should join a group of their own while it runs")
			assert.Same(t, &m.Wg, dialledConn.Wg, "the connection's later routines should join the manager's wait group")
			if tc.kept {
				require.NotNil(t, got.dialled, "dialUnlocked must return the connection it keeps")
				assert.Equal(t, &dialledConnection{conn: dialledConn, err: tc.dialErr}, got.dialled, "dialUnlocked should return the connection and the connector's error")
				assert.ErrorIs(t, got.dialled.err, tc.dialErr, "dialUnlocked should return the connector's own error")
				assert.Equal(t, !tc.noSocket, dialledConn.IsConnected(), "dialUnlocked should leave a kept connection as the connector left it")
				t.Cleanup(func() { assert.NoError(t, dialledConn.Shutdown(), "Shutdown should not error") })
			} else {
				assert.Nil(t, got.dialled, "dialUnlocked should return nothing once the manager or the setup changed meanwhile")
				assert.False(t, dialledConn.IsConnected(), "dialUnlocked should shut down a connection it discards")
			}
			m.m.Lock()
			assert.Equal(t, tc.failures, ws.retryFailures, "dialUnlocked should count no failure")
			assert.Equal(t, retryAtDialled, ws.retryAt, "dialUnlocked should leave the setup's retry time as it was once the connector returned")
			m.m.Unlock()

			waited := make(chan struct{})
			go func() {
				m.Wg.Wait()
				close(waited)
			}()
			assert.Never(t, func() bool {
				select {
				case <-waited:
					return true
				default:
					return false
				}
			}, 100*time.Millisecond, 10*time.Millisecond, "the manager's wait group should wait for the routines the connector started")
			releaseRoutines()
			select {
			case <-waited:
			case <-time.After(5 * time.Second):
				assert.Fail(t, "the manager's wait group should be done once the connector's routines are")
			}
		})
	}
}

func TestManagerPrepareSetup(t *testing.T) {
	t.Parallel()
	const wsURL = "wss://example.com/ws"
	trades := func() subscription.List { return subscription.List{{Channel: "trades"}} }
	depths := func() subscription.List {
		return subscription.List{{Channel: "book", Levels: 5}, {Channel: "book", Levels: 10}}
	}
	generate := func(subs subscription.List, err error) func(context.Context) (subscription.List, error) {
		return func(context.Context) (subscription.List, error) { return subs, err }
	}
	partial := fmt.Errorf("%w: %w", ErrSubscriptionPartial, errDastardlyReason)
	const partialText = "subscription error on [conn:3] [URL:" + wsURL + "]: partial subscription generation: some dastardly reason "
	resubscribing := func() subscription.List {
		subs := trades()
		require.NoError(t, subs[0].SetState(subscription.ResubscribingState), "SetState must not error")
		return subs
	}
	for _, tc := range []struct {
		name    string
		change  func(*ConnectionSetup)
		subs    subscription.List
		dial    bool
		subErr  string
		subIs   []error
		fatal   string
		fatalIs []error
	}{
		{name: "subscriptions generated", subs: trades(), dial: true},
		{
			name:   "subscriptions to one channel at two depths",
			change: func(s *ConnectionSetup) { s.GenerateSubscriptions = generate(depths(), nil) },
			subs:   depths(), dial: true,
		},
		{
			name:   "subscriptions generated in part",
			change: func(s *ConnectionSetup) { s.GenerateSubscriptions = generate(trades(), partial) },
			subs:   trades(), dial: true,
			subErr: partialText, subIs: []error{ErrSubscriptionPartial, errDastardlyReason},
		},
		{
			name:   "subscription an earlier connection left resubscribing",
			change: func(s *ConnectionSetup) { s.GenerateSubscriptions = generate(resubscribing(), nil) },
			subs:   resubscribing(), dial: true,
		},
		{
			name:   "nothing generated in part",
			change: func(s *ConnectionSetup) { s.GenerateSubscriptions = generate(nil, partial) },
			subErr: partialText, subIs: []error{ErrSubscriptionPartial, errDastardlyReason},
		},
		{name: "nothing generated", change: func(s *ConnectionSetup) { s.GenerateSubscriptions = generate(nil, nil) }},
		{
			name:   "generation fails",
			change: func(s *ConnectionSetup) { s.GenerateSubscriptions = generate(trades(), errDastardlyReason) },
			fatal:  "GTX websocket: subscription failure, some dastardly reason", fatalIs: []error{ErrSubscriptionFailure, errDastardlyReason},
		},
		{
			name:   "no subscription generator",
			change: func(s *ConnectionSetup) { s.GenerateSubscriptions = nil },
			fatal:  "cannot connect to [conn:3] [URL:" + wsURL + "]: websocket subscriptions generator function needs to be set ", fatalIs: []error{errWebsocketSubscriptionsGeneratorUnset},
		},
		{
			name:   "no connector",
			change: func(s *ConnectionSetup) { s.Connector = nil },
			fatal:  "cannot connect to [conn:3] [URL:" + wsURL + "]: websocket connect func not set ", fatalIs: []error{errNoConnectFunc},
		},
		{
			name: "no connector once subscriptions are generated in part",
			change: func(s *ConnectionSetup) {
				s.Connector, s.GenerateSubscriptions = nil, generate(trades(), partial)
			},
			subErr: partialText, subIs: []error{ErrSubscriptionPartial, errDastardlyReason},
			fatal: "cannot connect to [conn:3] [URL:" + wsURL + "]: websocket connect func not set ", fatalIs: []error{errNoConnectFunc},
		},
		{
			name:   "no handler",
			change: func(s *ConnectionSetup) { s.Handler = nil },
			fatal:  "cannot connect to [conn:3] [URL:" + wsURL + "]: websocket data handler not set ", fatalIs: []error{errWebsocketDataHandlerUnset},
		},
		{
			name:   "no handler once subscriptions are generated in part",
			change: func(s *ConnectionSetup) { s.Handler, s.GenerateSubscriptions = nil, generate(trades(), partial) },
			subErr: partialText, subIs: []error{ErrSubscriptionPartial, errDastardlyReason},
			fatal: "cannot connect to [conn:3] [URL:" + wsURL + "]: websocket data handler not set ", fatalIs: []error{errWebsocketDataHandlerUnset},
		},
		{
			name:   "no subscriber",
			change: func(s *ConnectionSetup) { s.Subscriber = nil },
			fatal:  "cannot connect to [conn:3] [URL:" + wsURL + "]: websocket subscriber function needs to be set ", fatalIs: []error{errWebsocketSubscriberUnset},
		},
		{
			name:   "no subscriber once subscriptions are generated in part",
			change: func(s *ConnectionSetup) { s.Subscriber, s.GenerateSubscriptions = nil, generate(trades(), partial) },
			subErr: partialText, subIs: []error{ErrSubscriptionPartial, errDastardlyReason},
			fatal: "cannot connect to [conn:3] [URL:" + wsURL + "]: websocket subscriber function needs to be set ", fatalIs: []error{errWebsocketSubscriberUnset},
		},
		{
			name: "subscriptions not required",
			change: func(s *ConnectionSetup) {
				s.SubscriptionsNotRequired, s.Subscriber = true, nil
				s.GenerateSubscriptions = func(context.Context) (subscription.List, error) {
					return nil, errors.New("a setup without subscriptions should not generate any")
				}
			},
			dial: true,
		},
		{
			name: "subscriptions not required without a connector",
			change: func(s *ConnectionSetup) {
				s.SubscriptionsNotRequired, s.Subscriber, s.GenerateSubscriptions, s.Connector = true, nil, nil, nil
			},
			fatal: "cannot connect to [conn:3] [URL:" + wsURL + "]: websocket connect func not set ", fatalIs: []error{errNoConnectFunc},
		},
		{
			name: "subscriptions not required without a handler",
			change: func(s *ConnectionSetup) {
				s.SubscriptionsNotRequired, s.Subscriber, s.GenerateSubscriptions, s.Handler = true, nil, nil, nil
			},
			fatal: "cannot connect to [conn:3] [URL:" + wsURL + "]: websocket data handler not set ", fatalIs: []error{errWebsocketDataHandlerUnset},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := NewManager()
			m.exchangeName = "GTX"
			setup := &ConnectionSetup{
				URL:                   wsURL,
				Connector:             func(context.Context, Connection) error { return nil },
				Handler:               func(context.Context, Connection, []byte) error { return nil },
				Subscriber:            func(context.Context, Connection, subscription.List) error { return nil },
				GenerateSubscriptions: generate(trades(), nil),
			}
			if tc.change != nil {
				tc.change(setup)
			}
			ws := &websocket{setup: setup, subscriptions: subscription.NewStore()}
			unlock := lifecycleLock(m)
			subs, dial, subErr, fatal := m.prepareSetup(t.Context(), 2, ws)
			unlock()
			assert.Equal(t, tc.subs, subs, "prepareSetup should return the subscriptions generated")
			assert.Equal(t, tc.dial, dial, "prepareSetup should report whether the setup is dialled")
			if tc.subErr == "" {
				assert.NoError(t, subErr, "prepareSetup should not return a subscription error")
			} else {
				assert.EqualError(t, subErr, tc.subErr, "prepareSetup should return the subscription error")
			}
			for _, target := range tc.subIs {
				assert.ErrorIsf(t, subErr, target, "the subscription error should match %v", target)
			}
			if tc.fatal == "" {
				assert.NoError(t, fatal, "prepareSetup should not return a fatal error")
			} else {
				assert.EqualError(t, fatal, tc.fatal, "prepareSetup should return the fatal error")
			}
			for _, target := range tc.fatalIs {
				assert.ErrorIsf(t, fatal, target, "the fatal error should match %v", target)
			}
			assert.Empty(t, m.snapshotManagedConnections(ws), "prepareSetup should not connect the setup")
		})
	}

	t.Run("generator receives the caller's context", func(t *testing.T) {
		t.Parallel()
		type contextKey struct{}
		var seen any
		ws := &websocket{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{
			URL:        wsURL,
			Connector:  func(context.Context, Connection) error { return nil },
			Handler:    func(context.Context, Connection, []byte) error { return nil },
			Subscriber: func(context.Context, Connection, subscription.List) error { return nil },
			GenerateSubscriptions: func(ctx context.Context) (subscription.List, error) {
				seen = ctx.Value(contextKey{})
				return trades(), nil
			},
		}}
		m := NewManager()
		unlock := lifecycleLock(m)
		_, _, _, err := m.prepareSetup(context.WithValue(t.Context(), contextKey{}, "caller"), 0, ws)
		unlock()
		require.NoError(t, err, "prepareSetup must not error")
		assert.Equal(t, "caller", seen, "the setup's generator should receive the caller's context")
	})

	t.Run("generator receives the caller's cancellation", func(t *testing.T) {
		t.Parallel()
		ws := &websocket{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{
			URL:        wsURL,
			Connector:  func(context.Context, Connection) error { return nil },
			Handler:    func(context.Context, Connection, []byte) error { return nil },
			Subscriber: func(context.Context, Connection, subscription.List) error { return nil },
			GenerateSubscriptions: func(ctx context.Context) (subscription.List, error) {
				return trades(), ctx.Err()
			},
		}}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		m := NewManager()
		unlock := lifecycleLock(m)
		subs, dial, _, err := m.prepareSetup(ctx, 0, ws)
		unlock()
		assert.ErrorIs(t, err, context.Canceled, "prepareSetup should return the generator's cancellation as a fatal error")
		assert.Empty(t, subs, "prepareSetup should return no subscriptions once generation is cancelled")
		assert.False(t, dial, "prepareSetup should not dial once generation is cancelled")
	})
}

func TestManagerConnectAndSubscribe(t *testing.T) {
	t.Parallel()
	const (
		noDialled = iota
		dialledUnused
		dialledUsed
		dialledFailed
		dialledNotConnected
		dialledLost
		dialledRefused
	)
	feeds := subscription.List{{Channel: "trades"}, {Channel: "book"}}
	pendingFeeds := feeds.Clone()
	for _, sub := range pendingFeeds {
		require.NoError(t, sub.SetState(subscription.SubscribingState), "SetState must not error")
	}
	refuseAuthentication := func(s *ConnectionSetup) {
		s.Authenticate = func(context.Context, Connection) error { return errDastardlyReason }
	}
	subscribeThen := func(pick func(subscription.List) subscription.List, after func(Connection, subscription.List) error) func(*ConnectionSetup) {
		return func(s *ConnectionSetup) {
			subscribe := s.Subscriber
			s.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
				picked := pick(subs)
				if err := subscribe(ctx, conn, picked); err != nil {
					return err
				}
				return after(conn, picked)
			}
		}
	}
	all := func(subs subscription.List) subscription.List { return subs }
	second := func(subs subscription.List) subscription.List { return subs[1:] }
	refuse := func(Connection, subscription.List) error { return errDastardlyReason }
	accept := func(Connection, subscription.List) error { return nil }
	recordOnConnection := func(conn Connection, subs subscription.List) error {
		for _, sub := range subs {
			if err := conn.Subscriptions().Add(sub); err != nil {
				return err
			}
		}
		return nil
	}
	recordAndRefuse := func(conn Connection, subs subscription.List) error {
		return common.AppendError(recordOnConnection(conn, subs), errDastardlyReason)
	}
	for _, tc := range []struct {
		name      string
		dialled   int
		configure func(*ConnectionSetup)
		canAuth   bool
		dialErr   error
		// socketClosed closes the connection's socket once dialled, so shutting the connection down fails
		socketClosed bool
		// noSocket is whether the connector returns without dialling, as one failing before it reaches the host does
		noSocket bool
		// existing gives the setup another connection, holding existingHolds, which connectAndSubscribe must leave as it is
		existing      bool
		existingHolds []string
		// registerPending makes the subscriber register the subscriptions pending confirmation, then return what it returns
		registerPending func(Connection, subscription.List) error
		// cancelled cancels the caller's context before connectAndSubscribe runs
		cancelled      bool
		subs           subscription.List
		errIs          []error
		fatal          bool
		dials          int32
		used, shutDown bool
		// tracked is how many connections the setup holds, the existing one first; trackedDialled is whether the next is
		// the dialled one
		tracked        int
		trackedDialled bool
		subscribed     subscription.List
	}{
		{name: "dials a connection", subs: feeds, dials: 1, tracked: 1, subscribed: feeds},
		{name: "takes the connection dialled", dialled: dialledUnused, subs: feeds, used: true, tracked: 1, trackedDialled: true, subscribed: feeds},
		{name: "dials a connection once the dialled one is taken", dialled: dialledUsed, subs: feeds, dials: 1, used: true, tracked: 1, subscribed: feeds},
		{name: "dialled connection's error", dialled: dialledFailed, subs: feeds, errIs: []error{common.ErrFatal, errDastardlyReason}, fatal: true, used: true, shutDown: true},
		{name: "dialled connection's error once its socket is closed", dialled: dialledFailed, socketClosed: true, subs: feeds, errIs: []error{common.ErrFatal, errDastardlyReason, net.ErrClosed}, fatal: true, used: true, shutDown: true},
		{name: "dialled connection not connected", dialled: dialledNotConnected, subs: feeds, errIs: []error{common.ErrFatal, ErrNotConnected}, fatal: true, used: true, shutDown: true},
		{name: "dialled connection lost before it is taken", dialled: dialledLost, subs: feeds, errIs: []error{common.ErrFatal, ErrNotConnected, net.ErrClosed}, fatal: true, used: true, shutDown: true},
		{name: "dialled connection's error before it reached the host", dialled: dialledRefused, subs: feeds, errIs: []error{common.ErrFatal, errDastardlyReason}, fatal: true, used: true, shutDown: true},
		{name: "connector error", subs: feeds, dialErr: errDastardlyReason, errIs: []error{common.ErrFatal, errDastardlyReason}, fatal: true, dials: 1},
		{name: "connector error once its socket is closed", subs: feeds, dialErr: errDastardlyReason, socketClosed: true, errIs: []error{common.ErrFatal, errDastardlyReason, net.ErrClosed}, fatal: true, dials: 1},
		{name: "connector error before it dials", subs: feeds, noSocket: true, dialErr: errDastardlyReason, errIs: []error{common.ErrFatal, errDastardlyReason}, fatal: true, dials: 1},
		{name: "connector returns without dialling", subs: feeds, noSocket: true, errIs: []error{common.ErrFatal, ErrNotConnected}, fatal: true, dials: 1},
		{
			name:      "more subscriptions than a connection takes",
			dialled:   dialledUnused,
			configure: func(s *ConnectionSetup) { s.MaxSubscriptions = 1 },
			subs:      feeds,
			errIs:     []error{common.ErrFatal, errSubscriptionsExceedsLimit},
			fatal:     true,
		},
		{
			name:      "authentication fails",
			dialled:   dialledUnused,
			configure: refuseAuthentication,
			canAuth:   true,
			subs:      feeds,
			errIs:     []error{common.ErrFatal, errFailedToAuthenticate, errDastardlyReason},
			fatal:     true,
			used:      true, shutDown: true,
		},
		{
			name:    "authentication fails as the socket closes, before the reader sees it",
			dialled: dialledUnused,
			configure: func(s *ConnectionSetup) {
				// A connection its reader has seen lost stays registered, so the reader is kept on a message
				reading := make(chan struct{})
				s.Handler = func(ctx context.Context, _ Connection, _ []byte) error {
					close(reading)
					<-ctx.Done()
					return nil
				}
				s.Authenticate = func(ctx context.Context, conn Connection) error {
					c, ok := conn.(*connection)
					if !ok {
						return common.GetTypeAssertError("*connection", conn)
					}
					if err := c.SendRawMessage(ctx, request.Unset, gws.TextMessage, []byte("login")); err != nil {
						return err
					}
					<-reading
					return common.AppendError(errDastardlyReason, c.Connection.NetConn().Close())
				}
			},
			canAuth: true,
			subs:    feeds,
			errIs:   []error{common.ErrFatal, errFailedToAuthenticate, errDastardlyReason, net.ErrClosed},
			fatal:   true,
			used:    true, shutDown: true,
		},
		{
			name:      "authentication fails beside the setup's other connection",
			dialled:   dialledUnused,
			configure: refuseAuthentication,
			canAuth:   true,
			existing:  true,
			subs:      feeds,
			errIs:     []error{common.ErrFatal, errFailedToAuthenticate, errDastardlyReason},
			fatal:     true,
			used:      true, shutDown: true,
			tracked: 1,
		},
		{
			name:    "authentication fails on an optional setup's dialled connection",
			dialled: dialledUnused,
			configure: func(s *ConnectionSetup) {
				refuseAuthentication(s)
				s.Optional = true
			},
			canAuth: true,
			subs:    feeds,
			errIs:   []error{common.ErrFatal, errFailedToAuthenticate, errDastardlyReason},
			fatal:   true,
			used:    true, shutDown: true,
		},
		{
			name:    "authentication fails on a setup without subscriptions",
			dialled: dialledUnused,
			configure: func(s *ConnectionSetup) {
				refuseAuthentication(s)
				s.SubscriptionsNotRequired = true
			},
			canAuth: true,
			errIs:   []error{common.ErrFatal, errFailedToAuthenticate, errDastardlyReason},
			fatal:   true,
			used:    true, shutDown: true,
		},
		{
			name:      "authentication skipped while authenticated endpoints cannot be used",
			dialled:   dialledUnused,
			configure: refuseAuthentication,
			subs:      feeds, used: true, tracked: 1, trackedDialled: true, subscribed: feeds,
		},
		{
			name:    "authentication skipped while authenticated endpoints cannot be used, for a setup marked authenticated",
			dialled: dialledUnused,
			configure: func(s *ConnectionSetup) {
				refuseAuthentication(s)
				s.Authenticated = true
			},
			subs: feeds, used: true, tracked: 1, trackedDialled: true, subscribed: feeds,
		},
		{
			name:    "authenticated",
			dialled: dialledUnused,
			configure: func(s *ConnectionSetup) {
				s.Authenticate = func(context.Context, Connection) error { return nil }
			},
			canAuth: true,
			subs:    feeds, used: true, tracked: 1, trackedDialled: true, subscribed: feeds,
		},
		{
			name:    "authentication given the caller's cancelled context",
			dialled: dialledUnused,
			configure: func(s *ConnectionSetup) {
				s.Authenticate = func(ctx context.Context, _ Connection) error { return ctx.Err() }
			},
			canAuth:   true,
			cancelled: true,
			subs:      feeds,
			errIs:     []error{common.ErrFatal, errFailedToAuthenticate, context.Canceled},
			fatal:     true,
			used:      true, shutDown: true,
		},
		{
			name:    "subscriber given the caller's cancelled context",
			dialled: dialledUnused,
			configure: func(s *ConnectionSetup) {
				subscribe := s.Subscriber
				s.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
					if err := ctx.Err(); err != nil {
						return err
					}
					return subscribe(ctx, conn, subs)
				}
			},
			cancelled: true,
			subs:      feeds,
			errIs:     []error{ErrSubscriptionFailure, context.Canceled},
			used:      true, tracked: 1, trackedDialled: true,
		},
		{
			name:    "subscriber refuses",
			dialled: dialledUnused,
			configure: func(s *ConnectionSetup) {
				s.Subscriber = func(context.Context, Connection, subscription.List) error { return errDastardlyReason }
			},
			subs:  feeds,
			errIs: []error{ErrSubscriptionFailure, errDastardlyReason},
			used:  true, tracked: 1, trackedDialled: true,
		},
		{
			name:      "subscriber accepts the second subscription and refuses",
			dialled:   dialledUnused,
			configure: subscribeThen(second, refuse),
			subs:      feeds,
			errIs:     []error{ErrSubscriptionFailure, errDastardlyReason},
			used:      true, tracked: 1, trackedDialled: true,
			subscribed: subscription.List{{Channel: "book"}},
		},
		{
			name:    "subscriber adds nothing",
			dialled: dialledUnused,
			configure: func(s *ConnectionSetup) {
				s.Subscriber = func(context.Context, Connection, subscription.List) error { return nil }
			},
			subs:  feeds,
			errIs: []error{ErrSubscriptionFailure, ErrSubscriptionsNotAdded},
			used:  true, tracked: 1, trackedDialled: true,
		},
		{
			name:    "subscriber adds nothing while another connection holds a subscription",
			dialled: dialledUnused,
			configure: func(s *ConnectionSetup) {
				s.Subscriber = func(context.Context, Connection, subscription.List) error { return nil }
			},
			existing:      true,
			existingHolds: []string{"trades"},
			subs:          feeds,
			errIs:         []error{ErrSubscriptionFailure, ErrSubscriptionsNotAdded},
			used:          true, tracked: 2, trackedDialled: true,
		},
		{
			name:      "subscriber adds the second subscription alone",
			dialled:   dialledUnused,
			configure: subscribeThen(second, accept),
			subs:      feeds,
			errIs:     []error{ErrSubscriptionFailure, ErrSubscriptionsNotAdded},
			used:      true, tracked: 1, trackedDialled: true,
			subscribed: subscription.List{{Channel: "book"}},
		},
		{
			name:      "subscriber registers its own copies",
			dialled:   dialledUnused,
			configure: subscribeThen(subscription.List.Clone, accept),
			subs:      feeds, used: true, tracked: 1, trackedDialled: true, subscribed: feeds,
		},
		{
			name:            "subscriber registers the subscriptions pending confirmation",
			dialled:         dialledUnused,
			registerPending: accept,
			subs:            feeds, used: true, tracked: 1, trackedDialled: true, subscribed: feeds,
		},
		{
			name:            "subscriptions an earlier connection left pending confirmation",
			dialled:         dialledUnused,
			registerPending: accept,
			subs:            pendingFeeds, used: true, tracked: 1, trackedDialled: true, subscribed: feeds,
		},
		{
			name:            "subscriber registers the subscriptions pending confirmation and refuses",
			dialled:         dialledUnused,
			registerPending: refuse,
			subs:            feeds,
			errIs:           []error{ErrSubscriptionFailure, errDastardlyReason},
			used:            true, tracked: 1, trackedDialled: true, subscribed: feeds,
		},
		{
			name:      "subscriber records the subscriptions on the connection and refuses",
			dialled:   dialledUnused,
			configure: subscribeThen(all, recordAndRefuse),
			subs:      feeds,
			errIs:     []error{ErrSubscriptionFailure, errDastardlyReason, subscription.ErrDuplicate},
			used:      true, tracked: 1, trackedDialled: true, subscribed: feeds,
		},
		{
			name:      "subscriber records the second subscription on the connection alone",
			dialled:   dialledUnused,
			configure: subscribeThen(second, recordOnConnection),
			subs:      feeds,
			errIs:     []error{ErrSubscriptionFailure, ErrSubscriptionsNotAdded, subscription.ErrDuplicate},
			used:      true, tracked: 1, trackedDialled: true,
			subscribed: subscription.List{{Channel: "book"}},
		},
		{
			name:      "subscriber records the subscriptions on the connection",
			dialled:   dialledUnused,
			configure: subscribeThen(all, recordOnConnection),
			subs:      feeds,
			errIs:     []error{ErrSubscriptionFailure, subscription.ErrDuplicate},
			used:      true, tracked: 1, trackedDialled: true, subscribed: feeds,
		},
		{
			name:    "subscriber records the subscriptions on an optional setup's connection",
			dialled: dialledUnused,
			configure: func(s *ConnectionSetup) {
				subscribeThen(all, recordOnConnection)(s)
				s.Optional = true
			},
			subs:  feeds,
			errIs: []error{ErrSubscriptionFailure, subscription.ErrDuplicate},
			used:  true, tracked: 1, trackedDialled: true, subscribed: feeds,
		},
		{
			name:      "subscriptions not required",
			dialled:   dialledUnused,
			configure: func(s *ConnectionSetup) { s.SubscriptionsNotRequired = true },
			used:      true, tracked: 1, trackedDialled: true,
		},
		{
			name:      "subscriptions given though not required",
			dialled:   dialledUnused,
			configure: func(s *ConnectionSetup) { s.SubscriptionsNotRequired = true },
			subs:      feeds,
			errIs:     []error{common.ErrFatal, ErrSubscriptionFailure},
			fatal:     true,
			used:      true, tracked: 1, trackedDialled: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleTestServer(t)
			closeSocket := func(c *connection) {
				require.NoError(t, c.Connection.NetConn().Close(), "closing the connection's socket must not error")
			}
			var m *Manager
			var dials atomic.Int32
			var made *connection
			setup := lifecycleTestSetup(&m, wsURL, "feeds", func(ctx context.Context, conn Connection) error {
				dials.Add(1)
				c, ok := conn.(*connection)
				if !ok {
					return common.GetTypeAssertError("*connection", conn)
				}
				made = c
				if tc.noSocket {
					return tc.dialErr
				}
				if err := dial(ctx, conn); err != nil {
					return err
				}
				if tc.socketClosed {
					assert.NoError(t, c.Connection.NetConn().Close(), "closing the connection's socket should not error")
				}
				return tc.dialErr
			}, func(context.Context) (subscription.List, error) { return feeds.Clone(), nil })
			if tc.configure != nil {
				tc.configure(setup)
			}
			if tc.registerPending != nil {
				setup.Subscriber = func(_ context.Context, conn Connection, subs subscription.List) error {
					if err := m.AddSubscriptions(conn, subs...); err != nil {
						return err
					}
					return tc.registerPending(conn, subs)
				}
			}
			m = newLifecycleTestManager(t, setup)
			m.setState(connectedState)
			m.SetCanUseAuthenticatedEndpoints(tc.canAuth)
			ws := m.connectionManager[0]
			var existing *fakeConnection
			if tc.existing {
				existing = &fakeConnection{subscriptions: subscription.NewStore()}
				m.trackConnection(existing, ws)
				require.NoError(t, m.applyTrackedSubscriptions(existing, channelSubscriptions(tc.existingHolds...)), "applyTrackedSubscriptions must not error")
			}

			var dialled *dialledConnection
			if tc.dialled != noDialled {
				conn := m.createConnectionFromSetup(setup)
				if tc.dialled != dialledNotConnected && tc.dialled != dialledRefused {
					require.NoError(t, dial(t.Context(), conn), "dial must not error")
				}
				if tc.socketClosed || tc.dialled == dialledLost {
					closeSocket(conn)
				}
				if tc.dialled == dialledLost {
					conn.setConnectedStatus(false)
				}
				dialled = &dialledConnection{conn: conn, used: tc.dialled == dialledUsed}
				if tc.dialled == dialledFailed || tc.dialled == dialledRefused {
					dialled.err = errDastardlyReason
				}
				t.Cleanup(func() {
					if conn.IsConnected() {
						assert.NoError(t, conn.Shutdown(), "Shutdown should not error")
					}
				})
			}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			err, ok := lifecycleWithin(t, func() error {
				m.m.Lock()
				defer m.m.Unlock()
				return m.connectAndSubscribe(ctx, ws, tc.subs.Clone(), dialled)
			})
			require.True(t, ok, "connectAndSubscribe must return within five seconds")
			if len(tc.errIs) == 0 {
				assert.NoError(t, err, "connectAndSubscribe should not error")
			}
			for _, target := range tc.errIs {
				assert.ErrorIsf(t, err, target, "connectAndSubscribe should return an error matching %v", target)
			}
			if !tc.fatal {
				assert.NotErrorIs(t, err, common.ErrFatal, "connectAndSubscribe should not return a fatal error")
			}
			assert.Equal(t, tc.dials, dials.Load(), "connectAndSubscribe should run the setup's connector only without a dialled connection to take")
			if dialled != nil {
				assert.Equal(t, tc.used, dialled.used, "connectAndSubscribe should mark the dialled connection taken when it takes it")
				assert.Equal(t, !tc.shutDown, dialled.conn.IsConnected(), "connectAndSubscribe should shut down only a dialled connection it takes and cannot keep")
				select {
				case <-dialled.conn.closed:
					assert.True(t, tc.shutDown, "connectAndSubscribe should shut down only a dialled connection it takes and cannot keep")
				default:
					assert.False(t, tc.shutDown, "connectAndSubscribe should shut down a dialled connection it takes and cannot keep, even one never connected")
				}
			}
			connections := m.snapshotManagedConnections(ws)
			require.Len(t, connections, tc.tracked, "connectAndSubscribe must leave the setup holding the expected connections")
			m.connectionManagerMu.RLock()
			assert.Len(t, m.connections, tc.tracked, "the manager should track each of the setup's connections")
			m.connectionManagerMu.RUnlock()
			if made != nil {
				select {
				case <-made.closed:
					assert.NotContains(t, connections, Connection(made), "connectAndSubscribe should not shut down a connection it keeps")
				default:
					assert.Contains(t, connections, Connection(made), "connectAndSubscribe should shut down a connection it makes and does not keep")
				}
			}
			if existing != nil {
				assert.Same(t, existing, connections[0], "connectAndSubscribe should keep the setup's other connection")
				assert.Equal(t, subscribedChannels(channelSubscriptions(tc.existingHolds...)), subscribedChannels(existing.Subscriptions().List()), "the setup's other connection should keep its subscriptions")
				connections = connections[1:]
			}
			if len(connections) == 0 {
				return
			}
			if tc.trackedDialled {
				assert.Same(t, dialled.conn, connections[0], "connectAndSubscribe should keep the dialled connection it takes")
			} else if dialled != nil {
				assert.NotSame(t, dialled.conn, connections[0], "connectAndSubscribe should not keep a dialled connection already taken")
			}
			assert.Equal(t, subscribedChannels(slices.Concat(channelSubscriptions(tc.existingHolds...), tc.subscribed)), subscribedChannels(ws.subscriptions.List()), "the setup should hold the subscriptions made")
			held := connections[0].Subscriptions().List()
			assert.Equal(t, subscribedChannels(tc.subscribed), subscribedChannels(held), "the connection should hold the subscriptions made on it")
			state := subscription.SubscribedState
			if tc.registerPending != nil {
				state = subscription.SubscribingState
			}
			for _, sub := range held {
				assert.Samef(t, ws.subscriptions.Get(sub), sub, "the connection should hold the setup's own %s subscription", sub.Channel)
				assert.Equalf(t, state, sub.State(), "the connection's %s subscription should be in the state the subscriber left it", sub.Channel)
			}
		})
	}

	t.Run("login reply handled by the connection's reader once the connection is registered", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleTestServer(t)
		var m *Manager
		replies := make(chan bool, 1)
		var answered, registered bool
		setup := lifecycleTestSetup(&m, wsURL, "account", dial, nil)
		setup.SubscriptionsNotRequired, setup.Subscriber = true, nil
		setup.Handler = func(_ context.Context, conn Connection, _ []byte) error {
			_, ok := m.managedWebsocket(conn)
			select {
			case replies <- ok:
			default:
			}
			return nil
		}
		setup.Authenticate = func(ctx context.Context, conn Connection) error {
			if err := conn.SendJSONMessage(ctx, request.Unset, map[string]string{"event": "login"}); err != nil {
				return err
			}
			select {
			case registered = <-replies:
				answered = true
			case <-time.After(3 * time.Second):
			}
			return nil
		}
		m = newLifecycleTestManager(t, setup)
		m.setState(connectedState)
		m.SetCanUseAuthenticatedEndpoints(true)
		ws := m.connectionManager[0]
		err, ok := lifecycleWithin(t, func() error {
			m.m.Lock()
			defer m.m.Unlock()
			return m.connectAndSubscribe(t.Context(), ws, nil, nil)
		})
		require.True(t, ok, "connectAndSubscribe must return within five seconds")
		require.NoError(t, err, "connectAndSubscribe must not error")
		assert.True(t, answered, "the connection's reader should handle the login reply while the setup logs in")
		assert.True(t, registered, "the connection should be registered to its setup before the setup logs in")
		assert.Len(t, m.snapshotManagedConnections(ws), 1, "connectAndSubscribe should keep the connection it logged in on")
	})
}

func TestManagerConnectSetup(t *testing.T) {
	t.Parallel()
	partial := fmt.Errorf("%w: %w", ErrSubscriptionPartial, errDastardlyReason)
	for _, tc := range []struct {
		name      string
		configure func(*ConnectionSetup)
		// registered changes the setup once the manager accepts it, for a setup the manager would refuse
		registered func(*ConnectionSetup)
		generated  subscription.List
		genErr     error
		// dialFailsFrom is the setup connector's first call to fail, counting from one; zero never fails
		dialFailsFrom int32
		// subErr and fatal are the errors' texts with {url} for the setup's URL
		subErr, fatal  string
		subIs, fatalIs []error
		connections    int
		dials          int32
		subscribed     []string
	}{
		{
			name:        "subscriptions on a connection it dials",
			generated:   channelSubscriptions("trades", "book"),
			connections: 1, dials: 1,
			subscribed: []string{"book", "trades"},
		},
		{
			name:      "subscriptions generated in part",
			generated: channelSubscriptions("trades"),
			genErr:    partial,
			subErr:    "subscription error on [conn:3] [URL:{url}]: partial subscription generation: some dastardly reason ", subIs: []error{ErrSubscriptionPartial, errDastardlyReason},
			connections: 1, dials: 1,
			subscribed: []string{"trades"},
		},
		{
			name:      "optional setup's subscriptions generated in part",
			configure: func(s *ConnectionSetup) { s.Optional = true },
			generated: channelSubscriptions("trades"),
			genErr:    partial,
			subErr:    "subscription error on [conn:3] [URL:{url}]: partial subscription generation: some dastardly reason ", subIs: []error{ErrSubscriptionPartial, errDastardlyReason},
			connections: 1, dials: 1,
			subscribed: []string{"trades"},
		},
		{
			name:          "connector fails",
			generated:     channelSubscriptions("trades"),
			dialFailsFrom: 1,
			fatal:         "cannot connect to [conn:3] [URL:{url}]: fatal error: some dastardly reason ", fatalIs: []error{common.ErrFatal, errDastardlyReason},
			dials: 1,
		},
		{
			name:       "setup cannot be dialled",
			registered: func(s *ConnectionSetup) { s.GenerateSubscriptions = nil },
			fatal:      "cannot connect to [conn:3] [URL:{url}]: websocket subscriptions generator function needs to be set ", fatalIs: []error{errWebsocketSubscriptionsGeneratorUnset},
		},
		{
			name: "setup without subscriptions",
			configure: func(s *ConnectionSetup) {
				s.SubscriptionsNotRequired, s.Subscriber, s.GenerateSubscriptions = true, nil, nil
			},
			connections: 1, dials: 1,
		},
		{
			name:          "subscription error kept with a fatal error",
			configure:     func(s *ConnectionSetup) { s.MaxSubscriptions = 1 },
			generated:     channelSubscriptions("a", "b"),
			genErr:        partial,
			dialFailsFrom: 2,
			subErr:        "subscription error on [conn:3] [URL:{url}]: partial subscription generation: some dastardly reason ", subIs: []error{ErrSubscriptionPartial, errDastardlyReason},
			fatal: "cannot connect to [conn:3] [URL:{url}]: fatal error: some dastardly reason ", fatalIs: []error{common.ErrFatal, errDastardlyReason},
			connections: 1, dials: 2,
			subscribed: []string{"a"},
		},
		{
			name: "optional setup's subscription error kept with a fatal error",
			configure: func(s *ConnectionSetup) {
				s.Optional, s.MaxSubscriptions = true, 1
			},
			generated:     channelSubscriptions("a", "b"),
			genErr:        partial,
			dialFailsFrom: 2,
			subErr:        "subscription error on [conn:3] [URL:{url}]: partial subscription generation: some dastardly reason ", subIs: []error{ErrSubscriptionPartial, errDastardlyReason},
			fatal: "cannot connect to [conn:3] [URL:{url}]: fatal error: some dastardly reason ", fatalIs: []error{common.ErrFatal, errDastardlyReason},
			connections: 1, dials: 2,
			subscribed: []string{"a"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleTestServer(t)
			var m *Manager
			var dials atomic.Int32
			setup := lifecycleTestSetup(&m, wsURL, "feeds", func(ctx context.Context, conn Connection) error {
				if n := dials.Add(1); tc.dialFailsFrom != 0 && n >= tc.dialFailsFrom {
					return errDastardlyReason
				}
				return dial(ctx, conn)
			}, func(context.Context) (subscription.List, error) { return tc.generated.Clone(), tc.genErr })
			if tc.configure != nil {
				tc.configure(setup)
			}
			m = newLifecycleTestManager(t, setup)
			m.setState(connectedState)
			ws := m.connectionManager[0]
			if tc.registered != nil {
				tc.registered(ws.setup)
			}

			type result struct{ subErr, fatal error }
			got, ok := lifecycleWithin(t, func() result {
				defer lifecycleLock(m)()
				subErr, fatal := m.connectSetup(t.Context(), 2, ws)
				return result{subErr: subErr, fatal: fatal}
			})
			require.True(t, ok, "connectSetup must return within five seconds")
			subErr, fatal := got.subErr, got.fatal
			if tc.subErr == "" {
				assert.NoError(t, subErr, "connectSetup should not return a subscription error")
			} else {
				assert.EqualError(t, subErr, strings.ReplaceAll(tc.subErr, "{url}", wsURL), "connectSetup should return the subscription error")
			}
			for _, target := range tc.subIs {
				assert.ErrorIsf(t, subErr, target, "the subscription error should match %v", target)
			}
			if tc.fatal == "" {
				assert.NoError(t, fatal, "connectSetup should not return a fatal error")
			} else {
				assert.EqualError(t, fatal, strings.ReplaceAll(tc.fatal, "{url}", wsURL), "connectSetup should return the fatal error")
			}
			for _, target := range tc.fatalIs {
				assert.ErrorIsf(t, fatal, target, "the fatal error should match %v", target)
			}
			assert.Equal(t, tc.dials, dials.Load(), "connectSetup should dial each connection the setup needs")
			assert.Len(t, m.snapshotManagedConnections(ws), tc.connections, "the setup should hold the connections made")
			if tc.subscribed == nil {
				tc.subscribed = []string{}
			}
			assert.Equal(t, tc.subscribed, subscribedChannels(ws.subscriptions.List()), "the setup should hold the subscriptions made")
		})
	}

	t.Run("generator and connector receive the caller's context", func(t *testing.T) {
		t.Parallel()
		type contextKey struct{}
		wsURL, dial := lifecycleTestServer(t)
		var m *Manager
		var generated, dialled any
		setup := lifecycleTestSetup(&m, wsURL, "feeds", func(ctx context.Context, conn Connection) error {
			dialled = ctx.Value(contextKey{})
			return dial(ctx, conn)
		}, func(ctx context.Context) (subscription.List, error) {
			generated = ctx.Value(contextKey{})
			return channelSubscriptions("trades"), nil
		})
		m = newLifecycleTestManager(t, setup)
		m.setState(connectedState)
		type result struct{ subErr, fatal error }
		got, ok := lifecycleWithin(t, func() result {
			defer lifecycleLock(m)()
			subErr, fatal := m.connectSetup(context.WithValue(t.Context(), contextKey{}, "caller"), 0, m.connectionManager[0])
			return result{subErr: subErr, fatal: fatal}
		})
		require.True(t, ok, "connectSetup must return within five seconds")
		require.NoError(t, got.subErr, "connectSetup must not return a subscription error")
		require.NoError(t, got.fatal, "connectSetup must not return a fatal error")
		assert.Equal(t, "caller", generated, "the setup's generator should receive the caller's context")
		assert.Equal(t, "caller", dialled, "the setup's connector should receive the caller's context")
	})
}

func TestManagerConnectSetupWith(t *testing.T) {
	t.Parallel()
	const (
		noDialled = iota
		dialledUnused
		dialledFailed
	)
	trackAll := func(_ context.Context, _ Connection, subs subscription.List) (remaining, tracked subscription.List, err error) {
		return nil, subs, nil
	}
	trackChannel := func(channel string) func(context.Context, Connection, subscription.List) (subscription.List, subscription.List, error) {
		return func(_ context.Context, _ Connection, subs subscription.List) (remaining, tracked subscription.List, err error) {
			for _, s := range subs {
				if s.Channel == channel {
					tracked = append(tracked, s)
				} else {
					remaining = append(remaining, s)
				}
			}
			return remaining, tracked, nil
		}
	}
	refuseTracking := func(context.Context, Connection, subscription.List) (remaining, tracked subscription.List, err error) {
		return nil, nil, errDastardlyReason
	}
	partial := fmt.Errorf("%w: %w", ErrSubscriptionPartial, errDastardlyReason)
	for _, tc := range []struct {
		name      string
		configure func(*ConnectionSetup)
		// registered changes the setup once the manager accepts it, for a setup the manager would refuse
		registered func(*ConnectionSetup)
		generated  subscription.List
		genErr     error
		// existing gives the setup a connection for TrackOnExistingConnection to track subscriptions on, and dialled is the
		// connection passed in, as retryOptionalSetup dials one before connecting the setup
		existing bool
		dialled  int
		// dialFailsFrom is the setup connector's first call to fail, counting from one; zero never fails
		dialFailsFrom int32
		// cancelled cancels the caller's context before connectSetupWith runs
		cancelled bool
		// subErr and fatal are the errors' texts with {url} for the setup's URL
		subErr, fatal  string
		subIs, fatalIs []error
		// connections is how many connections the setup holds, the existing one included, keptDialled whether the
		// dialled connection is one of them, used whether it is taken and dials how often the setup's connector runs
		connections       int
		keptDialled, used bool
		dials             int32
		subscribed        []string
		// held is the channels each of the setup's connections holds, in the order the setup holds them
		held [][]string
	}{
		{name: "nothing to connect", dialled: dialledUnused},
		{
			name:       "setup cannot be dialled",
			registered: func(s *ConnectionSetup) { s.Handler = nil },
			generated:  channelSubscriptions("trades"),
			dialled:    dialledUnused,
			fatal:      "cannot connect to [conn:2] [URL:{url}]: websocket data handler not set ", fatalIs: []error{errWebsocketDataHandlerUnset},
		},
		{
			name:       "setup cannot be dialled once subscriptions are generated in part",
			registered: func(s *ConnectionSetup) { s.Handler = nil },
			generated:  channelSubscriptions("trades"),
			genErr:     partial,
			dialled:    dialledUnused,
			subErr:     "subscription error on [conn:2] [URL:{url}]: partial subscription generation: some dastardly reason ", subIs: []error{ErrSubscriptionPartial, errDastardlyReason},
			fatal: "cannot connect to [conn:2] [URL:{url}]: websocket data handler not set ", fatalIs: []error{errWebsocketDataHandlerUnset},
		},
		{
			name:    "nothing generated in part",
			genErr:  partial,
			dialled: dialledUnused,
			subErr:  "subscription error on [conn:2] [URL:{url}]: partial subscription generation: some dastardly reason ", subIs: []error{ErrSubscriptionPartial, errDastardlyReason},
		},
		{
			name:        "subscriptions on the connection dialled",
			generated:   channelSubscriptions("trades", "book"),
			dialled:     dialledUnused,
			connections: 1, keptDialled: true, used: true,
			subscribed: []string{"book", "trades"},
			held:       [][]string{{"book", "trades"}},
		},
		{
			name:        "subscriptions on a connection it dials",
			generated:   channelSubscriptions("trades", "book"),
			connections: 1, dials: 1,
			subscribed: []string{"book", "trades"},
			held:       [][]string{{"book", "trades"}},
		},
		{
			name:      "subscriptions generated in part",
			generated: channelSubscriptions("trades"),
			genErr:    partial,
			dialled:   dialledUnused,
			subErr:    "subscription error on [conn:2] [URL:{url}]: partial subscription generation: some dastardly reason ", subIs: []error{ErrSubscriptionPartial, errDastardlyReason},
			connections: 1, keptDialled: true, used: true,
			subscribed: []string{"trades"},
			held:       [][]string{{"trades"}},
		},
		{
			name:        "subscriptions beyond a connection's limit",
			configure:   func(s *ConnectionSetup) { s.MaxSubscriptions = 1 },
			generated:   channelSubscriptions("a", "b", "c"),
			dialled:     dialledUnused,
			connections: 3, keptDialled: true, used: true, dials: 2,
			subscribed: []string{"a", "b", "c"},
			held:       [][]string{{"a"}, {"b"}, {"c"}},
		},
		{
			name:          "a later connection fails to dial",
			configure:     func(s *ConnectionSetup) { s.MaxSubscriptions = 1 },
			generated:     channelSubscriptions("a", "b"),
			dialled:       dialledUnused,
			dialFailsFrom: 1,
			fatal:         "cannot connect to [conn:2] [URL:{url}]: fatal error: some dastardly reason ", fatalIs: []error{common.ErrFatal, errDastardlyReason},
			connections: 1, keptDialled: true, used: true, dials: 1,
			subscribed: []string{"a"},
			held:       [][]string{{"a"}},
		},
		{
			name: "an optional setup's later connection fails to dial",
			configure: func(s *ConnectionSetup) {
				s.Optional, s.MaxSubscriptions = true, 1
			},
			generated:     channelSubscriptions("a", "b"),
			dialled:       dialledUnused,
			dialFailsFrom: 1,
			fatal:         "cannot connect to [conn:2] [URL:{url}]: fatal error: some dastardly reason ", fatalIs: []error{common.ErrFatal, errDastardlyReason},
			connections: 1, keptDialled: true, used: true, dials: 1,
			subscribed: []string{"a"},
			held:       [][]string{{"a"}},
		},
		{
			name: "a connection's subscriptions refused",
			configure: func(s *ConnectionSetup) {
				subscribe := s.Subscriber
				s.MaxSubscriptions = 1
				s.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
					if subs[0].Channel == "a" {
						return errDastardlyReason
					}
					return subscribe(ctx, conn, subs)
				}
			},
			generated: channelSubscriptions("a", "b"),
			dialled:   dialledUnused,
			subErr:    "subscription error on [conn:2] [URL:{url}]: subscription failure: some dastardly reason ", subIs: []error{ErrSubscriptionFailure, errDastardlyReason},
			connections: 2, keptDialled: true, used: true, dials: 1,
			subscribed: []string{"b"},
			held:       [][]string{{}, {"b"}},
		},
		{
			name: "subscription errors kept when a later connection fails to dial",
			configure: func(s *ConnectionSetup) {
				subscribe := s.Subscriber
				s.MaxSubscriptions = 1
				s.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
					if subs[0].Channel == "a" {
						return errDastardlyReason
					}
					return subscribe(ctx, conn, subs)
				}
			},
			generated:     channelSubscriptions("a", "b", "c"),
			genErr:        partial,
			dialled:       dialledUnused,
			dialFailsFrom: 1,
			subErr:        "subscription error on [conn:2] [URL:{url}]: partial subscription generation: some dastardly reason , subscription error on [conn:2] [URL:{url}]: subscription failure: some dastardly reason ", subIs: []error{ErrSubscriptionPartial, ErrSubscriptionFailure, errDastardlyReason},
			fatal: "cannot connect to [conn:2] [URL:{url}]: fatal error: some dastardly reason ", fatalIs: []error{common.ErrFatal, errDastardlyReason},
			connections: 1, keptDialled: true, used: true, dials: 1,
			held: [][]string{{}},
		},
		{
			name: "setup without subscriptions",
			configure: func(s *ConnectionSetup) {
				s.SubscriptionsNotRequired, s.Subscriber, s.GenerateSubscriptions = true, nil, nil
			},
			dialled:     dialledUnused,
			connections: 1, keptDialled: true, used: true,
			held: [][]string{{}},
		},
		{
			name: "setup without subscriptions fails to connect",
			configure: func(s *ConnectionSetup) {
				s.SubscriptionsNotRequired, s.Subscriber, s.GenerateSubscriptions = true, nil, nil
			},
			dialled: dialledFailed,
			fatal:   "cannot connect to [conn:2] [URL:{url}]: fatal error: some dastardly reason ", fatalIs: []error{common.ErrFatal, errDastardlyReason},
			used: true,
		},
		{
			name: "setup without subscriptions dialled with the caller's cancelled context",
			configure: func(s *ConnectionSetup) {
				s.SubscriptionsNotRequired, s.Subscriber, s.GenerateSubscriptions = true, nil, nil
			},
			cancelled: true,
			fatal:     "cannot connect to [conn:2] [URL:{url}]: fatal error: context canceled ", fatalIs: []error{common.ErrFatal, context.Canceled},
			dials: 1,
		},
		{
			name:        "subscriptions tracked on the existing connection",
			configure:   func(s *ConnectionSetup) { s.TrackOnExistingConnection = trackAll },
			generated:   channelSubscriptions("trades", "book"),
			existing:    true,
			dialled:     dialledUnused,
			connections: 1,
			subscribed:  []string{"book", "trades"},
			held:        [][]string{{"book", "trades"}},
		},
		{
			name:      "subscriptions tracked on the existing connection, after subscriptions generated in part",
			configure: func(s *ConnectionSetup) { s.TrackOnExistingConnection = trackAll },
			generated: channelSubscriptions("trades"),
			genErr:    partial,
			existing:  true,
			dialled:   dialledUnused,
			subErr:    "subscription error on [conn:2] [URL:{url}]: partial subscription generation: some dastardly reason ", subIs: []error{ErrSubscriptionPartial, errDastardlyReason},
			connections: 1,
			subscribed:  []string{"trades"},
			held:        [][]string{{"trades"}},
		},
		{
			name:      "tracking on the existing connection refused",
			configure: func(s *ConnectionSetup) { s.TrackOnExistingConnection = refuseTracking },
			generated: channelSubscriptions("trades"),
			existing:  true,
			dialled:   dialledUnused,
			subErr:    "subscription error on [conn:2] [URL:{url}]: some dastardly reason ", subIs: []error{errDastardlyReason},
			connections: 1,
			held:        [][]string{{}},
		},
		{
			name:      "tracking on the existing connection refused, after subscriptions generated in part",
			configure: func(s *ConnectionSetup) { s.TrackOnExistingConnection = refuseTracking },
			generated: channelSubscriptions("trades"),
			genErr:    partial,
			existing:  true,
			dialled:   dialledUnused,
			subErr:    "subscription error on [conn:2] [URL:{url}]: partial subscription generation: some dastardly reason , subscription error on [conn:2] [URL:{url}]: some dastardly reason ", subIs: []error{ErrSubscriptionPartial, errDastardlyReason},
			connections: 1,
			held:        [][]string{{}},
		},
		{
			name: "tracking on the existing connection given the caller's cancelled context",
			configure: func(s *ConnectionSetup) {
				s.TrackOnExistingConnection = func(ctx context.Context, conn Connection, subs subscription.List) (remaining, tracked subscription.List, err error) {
					if err := ctx.Err(); err != nil {
						return nil, nil, err
					}
					return trackAll(ctx, conn, subs)
				}
			},
			generated: channelSubscriptions("trades"),
			existing:  true,
			dialled:   dialledUnused,
			cancelled: true,
			subErr:    "subscription error on [conn:2] [URL:{url}]: context canceled ", subIs: []error{context.Canceled},
			connections: 1,
			held:        [][]string{{}},
		},
		{
			name: "tracking a batch given the caller's cancelled context",
			configure: func(s *ConnectionSetup) {
				var calls int
				s.TrackOnExistingConnection = func(ctx context.Context, conn Connection, subs subscription.List) (remaining, tracked subscription.List, err error) {
					calls++
					if calls == 1 {
						return subs, nil, nil
					}
					if err := ctx.Err(); err != nil {
						return nil, nil, err
					}
					return trackAll(ctx, conn, subs)
				}
			},
			generated: channelSubscriptions("trades"),
			existing:  true,
			dialled:   dialledUnused,
			cancelled: true,
			subErr:    "subscription error on [conn:2] [URL:{url}]: context canceled ", subIs: []error{context.Canceled},
			connections: 1,
			held:        [][]string{{}},
		},
		{
			name:        "subscriptions tracked in part on the existing connection",
			configure:   func(s *ConnectionSetup) { s.TrackOnExistingConnection = trackChannel("trades") },
			generated:   channelSubscriptions("trades", "book"),
			existing:    true,
			dialled:     dialledUnused,
			connections: 2, keptDialled: true, used: true,
			subscribed: []string{"book", "trades"},
			held:       [][]string{{"trades"}, {"book"}},
		},
		{
			name: "tracking refused for one batch of several",
			configure: func(s *ConnectionSetup) {
				s.MaxSubscriptions = 1
				s.TrackOnExistingConnection = func(_ context.Context, _ Connection, subs subscription.List) (remaining, tracked subscription.List, err error) {
					if subs[0].Channel == "b" {
						return nil, nil, errDastardlyReason
					}
					return subs, nil, nil
				}
			},
			generated: channelSubscriptions("a", "b", "c"),
			dialled:   dialledUnused,
			subErr:    "subscription error on [conn:2] [URL:{url}]: some dastardly reason ", subIs: []error{errDastardlyReason},
			connections: 2, keptDialled: true, used: true, dials: 1,
			subscribed: []string{"a", "c"},
			held:       [][]string{{"a"}, {"c"}},
		},
		{
			name: "tracking refused for one batch of several, after subscriptions generated in part",
			configure: func(s *ConnectionSetup) {
				s.MaxSubscriptions = 1
				s.TrackOnExistingConnection = func(_ context.Context, _ Connection, subs subscription.List) (remaining, tracked subscription.List, err error) {
					if subs[0].Channel == "b" {
						return nil, nil, errDastardlyReason
					}
					return subs, nil, nil
				}
			},
			generated: channelSubscriptions("a", "b", "c"),
			genErr:    partial,
			dialled:   dialledUnused,
			subErr:    "subscription error on [conn:2] [URL:{url}]: partial subscription generation: some dastardly reason , subscription error on [conn:2] [URL:{url}]: some dastardly reason ", subIs: []error{ErrSubscriptionPartial, errDastardlyReason},
			connections: 2, keptDialled: true, used: true, dials: 1,
			subscribed: []string{"a", "c"},
			held:       [][]string{{"a"}, {"c"}},
		},
		{
			name: "subscriptions tracked on a connection an earlier batch made",
			configure: func(s *ConnectionSetup) {
				s.MaxSubscriptions, s.TrackOnExistingConnection = 1, trackChannel("b")
			},
			generated:   channelSubscriptions("a", "b"),
			dialled:     dialledUnused,
			connections: 1, keptDialled: true, used: true,
			subscribed: []string{"a", "b"},
			held:       [][]string{{"a", "b"}},
		},
		{
			name: "subscriptions tracked on a connection an earlier batch made, before a later batch",
			configure: func(s *ConnectionSetup) {
				s.MaxSubscriptions, s.TrackOnExistingConnection = 1, trackChannel("b")
			},
			generated:   channelSubscriptions("a", "b", "c"),
			dialled:     dialledUnused,
			connections: 2, keptDialled: true, used: true, dials: 1,
			subscribed: []string{"a", "b", "c"},
			held:       [][]string{{"a", "b"}, {"c"}},
		},
		{
			name: "a batch tracked in part on a connection an earlier batch made",
			configure: func(s *ConnectionSetup) {
				s.MaxSubscriptions, s.TrackOnExistingConnection = 2, trackChannel("c")
			},
			generated:   channelSubscriptions("a", "b", "c", "d"),
			dialled:     dialledUnused,
			connections: 2, keptDialled: true, used: true, dials: 1,
			subscribed: []string{"a", "b", "c", "d"},
			held:       [][]string{{"a", "b", "c"}, {"d"}},
		},
		{
			name: "tracking on a connection an earlier batch made refused",
			configure: func(s *ConnectionSetup) {
				s.MaxSubscriptions, s.TrackOnExistingConnection = 1, refuseTracking
			},
			generated: channelSubscriptions("a", "b"),
			dialled:   dialledUnused,
			subErr:    "subscription error on [conn:2] [URL:{url}]: some dastardly reason ", subIs: []error{errDastardlyReason},
			connections: 1, keptDialled: true, used: true,
			subscribed: []string{"a"},
			held:       [][]string{{"a"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleTestServer(t)
			var m *Manager
			var dials atomic.Int32
			setup := lifecycleTestSetup(&m, wsURL, "feeds", func(ctx context.Context, conn Connection) error {
				if n := dials.Add(1); tc.dialFailsFrom != 0 && n >= tc.dialFailsFrom {
					return errDastardlyReason
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				return dial(ctx, conn)
			}, func(context.Context) (subscription.List, error) { return tc.generated.Clone(), tc.genErr })
			if tc.configure != nil {
				tc.configure(setup)
			}
			m = newLifecycleTestManager(t, setup)
			m.setState(connectedState)
			ws := m.connectionManager[0]
			if tc.registered != nil {
				tc.registered(ws.setup)
			}
			if tc.existing {
				m.trackConnection(&fakeConnection{subscriptions: subscription.NewStore()}, ws)
			}
			var dialled *dialledConnection
			if tc.dialled != noDialled {
				conn := m.createConnectionFromSetup(setup)
				require.NoError(t, dial(t.Context(), conn), "dial must not error")
				dialled = &dialledConnection{conn: conn}
				if tc.dialled == dialledFailed {
					dialled.err = errDastardlyReason
				}
				t.Cleanup(func() {
					if conn.IsConnected() {
						assert.NoError(t, conn.Shutdown(), "Shutdown should not error")
					}
				})
			}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			type result struct{ subErr, fatal error }
			got, ok := lifecycleWithin(t, func() result {
				defer lifecycleLock(m)()
				subErr, fatal := m.connectSetupWith(ctx, 1, ws, dialled)
				return result{subErr: subErr, fatal: fatal}
			})
			require.True(t, ok, "connectSetupWith must return within five seconds")
			subErr, fatal := got.subErr, got.fatal
			if tc.subErr == "" {
				assert.NoError(t, subErr, "connectSetupWith should not return a subscription error")
			} else {
				assert.EqualError(t, subErr, strings.ReplaceAll(tc.subErr, "{url}", wsURL), "connectSetupWith should return the subscription error")
			}
			for _, target := range tc.subIs {
				assert.ErrorIsf(t, subErr, target, "the subscription error should match %v", target)
			}
			if tc.fatal == "" {
				assert.NoError(t, fatal, "connectSetupWith should not return a fatal error")
			} else {
				assert.EqualError(t, fatal, strings.ReplaceAll(tc.fatal, "{url}", wsURL), "connectSetupWith should return the fatal error")
			}
			for _, target := range tc.fatalIs {
				assert.ErrorIsf(t, fatal, target, "the fatal error should match %v", target)
			}
			assert.Equal(t, tc.dials, dials.Load(), "connectSetupWith should dial only the connections the dialled one does not provide")
			connections := m.snapshotManagedConnections(ws)
			assert.Len(t, connections, tc.connections, "the setup should hold the connections made")
			if dialled != nil {
				assert.Equal(t, tc.used, dialled.used, "connectSetupWith should take the dialled connection only for the setup's first connection")
				assert.Equal(t, tc.keptDialled, slices.Contains(connections, Connection(dialled.conn)), "the setup should hold the dialled connection once it takes it")
				assert.Equal(t, tc.keptDialled || !tc.used, dialled.conn.IsConnected(), "connectSetupWith should leave the dialled connection connected unless it takes it and cannot keep it")
			}
			if tc.subscribed == nil {
				tc.subscribed = []string{}
			}
			assert.Equal(t, tc.subscribed, subscribedChannels(ws.subscriptions.List()), "the setup should hold the subscriptions made")
			held := make([][]string, 0, len(connections))
			for _, c := range connections {
				held = append(held, subscribedChannels(c.Subscriptions().List()))
			}
			if tc.held == nil {
				tc.held = [][]string{}
			}
			assert.Equal(t, tc.held, held, "each of the setup's connections should hold the subscriptions made on it")
		})
	}

	for _, tc := range []struct {
		name  string
		state subscription.State
	}{
		{name: "subscription an earlier connection left pending confirmation", state: subscription.SubscribingState},
		{name: "subscription an earlier connection left subscribed", state: subscription.SubscribedState},
		{name: "subscription an earlier connection left resubscribing", state: subscription.ResubscribingState},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleTestServer(t)
			var m *Manager
			left := &subscription.Subscription{Channel: "orders"}
			require.NoError(t, left.SetState(tc.state), "SetState must not error")
			var received subscription.List
			setup := lifecycleTestSetup(&m, wsURL, "orders", dial, func(context.Context) (subscription.List, error) {
				return subscription.List{left}, nil
			})
			setup.Subscriber = func(_ context.Context, conn Connection, subs subscription.List) error {
				received = append(received, subs...)
				return m.AddSubscriptions(conn, subs...)
			}
			m = newLifecycleTestManager(t, setup)
			m.setState(connectedState)
			ws := m.connectionManager[0]
			type result struct{ subErr, fatal error }
			got, ok := lifecycleWithin(t, func() result {
				defer lifecycleLock(m)()
				subErr, fatal := m.connectSetupWith(t.Context(), 0, ws, nil)
				return result{subErr: subErr, fatal: fatal}
			})
			require.True(t, ok, "connectSetupWith must return within five seconds")
			assert.NoError(t, got.subErr, "connectSetupWith should not return a subscription error")
			assert.NoError(t, got.fatal, "connectSetupWith should not return a fatal error")
			assert.Equal(t, subscription.List{left}, received, "connectSetupWith should subscribe a generated subscription whatever state an earlier connection left it in")
			assert.Same(t, left, ws.subscriptions.Get(left), "the setup should hold the subscription")
		})
	}
}

func channelSubscriptions(names ...string) subscription.List {
	subs := make(subscription.List, 0, len(names))
	for _, name := range names {
		subs = append(subs, &subscription.Subscription{Channel: name})
	}
	return subs
}

// subscribedChannels returns the sorted channel names of subs, as subscription stores list them in no set order
func subscribedChannels(subs subscription.List) []string {
	names := make([]string, 0, len(subs))
	for _, s := range subs {
		names = append(names, s.Channel)
	}
	slices.Sort(names)
	return names
}
