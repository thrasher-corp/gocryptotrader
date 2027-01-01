package websocket

import (
	"bytes"
	"cmp"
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
	testTrafficTimeout = time.Minute               // Long enough that a test held up on a slow machine keeps its quiet connection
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

// setConnected marks each connection of the setups as up or lost
func setConnected(t *testing.T, connected bool, setups ...*websocket) {
	t.Helper()
	for _, ws := range setups {
		for _, conn := range ws.connections {
			c, ok := conn.(*connection)
			require.Truef(t, ok, "the setup's connection must be a *connection, not %T", conn)
			c.setConnectedStatus(connected)
		}
	}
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

// restoredFilters returns the message filters of the restores relayed so far, failing on any other report
func restoredFilters(t *testing.T, m *Manager) []any {
	t.Helper()
	reports := drainReports(m)
	filters := make([]any, 0, len(reports))
	for _, report := range reports {
		restored, ok := report.(ConnectionRestored)
		require.Truef(t, ok, "report must be a ConnectionRestored, not %#v", report)
		filters = append(filters, restored.MessageFilter)
	}
	return filters
}

// requireAccountRestored returns the one report relayed so far, which must be the account setup's restore
func requireAccountRestored(t *testing.T, m *Manager) ConnectionRestored {
	t.Helper()
	reports := drainReports(m)
	require.Len(t, reports, 1, "the manager must report one restore")
	restored, ok := reports[0].(ConnectionRestored)
	require.Truef(t, ok, "report must be a ConnectionRestored, not %#v", reports[0])
	assert.Equal(t, "account", restored.MessageFilter, "the manager should report the account setup restored")
	return restored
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
		setConnected(t, true, first, second)
		m.reportConnectionsRestored(t.Context())
		drainReports(m)
		setConnected(t, false, second) // The first setup's are still up, as one loss reconnects every setup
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

func TestReportConnectionsRestored(t *testing.T) {
	t.Parallel()

	t.Run("reports each lost setup once it holds connections, with its own downtime", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, idle, first, second := newReportingManager(t)
			setConnected(t, true, first, second)
			m.reportConnectionsRestored(t.Context())
			require.Empty(t, drainReports(m), "setups never lost must not be reported restored")
			setConnected(t, false, first, second)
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

			setConnected(t, true, first, second)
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
			setConnected(t, true, idle)
			time.Sleep(15 * time.Second)
			m.reportConnectionsRestored(t.Context())
			exp = []any{ConnectionRestored{URL: "wss://idle", MessageFilter: "idle", Subscriptions: idle.subscriptions.List(), Downtime: 75 * time.Second}}
			assert.Equal(t, exp, drainReports(m), "a lost setup should be reported restored once it holds connections again")
		})
	})

	for _, tc := range []struct {
		name              string
		connections, lost int // how many the setup has, and the one that is lost
		optional          bool
	}{
		{name: "leaves out a setup while its first connection is lost", connections: 2},
		{name: "leaves out a setup while its last connection is lost", connections: 2, lost: 1},
		{name: "leaves out a setup while a connection between two others is lost", connections: 3, lost: 1},
		{name: "leaves out a setup while its only connection is lost", connections: 1},
		{name: "leaves out an optional setup while its first connection is lost", connections: 2, optional: true},
		{name: "leaves out an optional setup while its last connection is lost", connections: 2, lost: 1, optional: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, _, first, second := newReportingManager(t)
			first.setup.Optional = tc.optional
			first.connections = nil
			for range tc.connections {
				first.connections = append(first.connections, &connection{})
			}
			m.reportConnectionsLost(t.Context(), errDastardlyReason)
			require.Len(t, drainReports(m), 2, "both setups holding connections must be reported lost")
			setConnected(t, true, first, second)
			up, downSince := first.connections[tc.lost], first.downSince
			first.connections[tc.lost] = &connection{}
			m.reportConnectionsRestored(t.Context())
			assert.Equal(t, []any{"second"}, restoredFilters(t, m), "a setup with a lost connection should not be reported restored")
			assert.Equal(t, downSince, first.downSince, "a setup left out should still count as down since it was lost")
			first.connections[tc.lost] = up
			m.reportConnectionsRestored(t.Context())
			assert.Equal(t, []any{"first"}, restoredFilters(t, m), "the setup should be reported restored once none of its connections is lost")
		})
	}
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

func TestIsLost(t *testing.T) {
	t.Parallel()
	type other struct{ *connection }
	connected := new(connection)
	connected.setConnectedStatus(true)
	for _, tc := range []struct {
		name string
		conn Connection
		exp  bool
	}{
		{name: "connected", conn: connected},
		{name: "disconnected", conn: new(connection), exp: true},
		{name: "another type, connected", conn: other{connected}},
		{name: "another type, disconnected", conn: other{new(connection)}, exp: true},
		{name: "another type, without a status", conn: struct{ Connection }{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, isLost(tc.conn), "isLost should report only a connection that is not connected")
		})
	}
}

func TestReportSetupLost(t *testing.T) {
	t.Parallel()

	t.Run("reports a setup holding connections once, leaving the others up", func(t *testing.T) {
		t.Parallel()
		m, _, first, second := newReportingManager(t)
		m.reportSetupLost(t.Context(), first, errDastardlyReason)
		m.reportSetupLost(t.Context(), first, ErrNotConnected)
		exp := []any{ConnectionLost{URL: "wss://first", MessageFilter: "first", Subscriptions: first.subscriptions.List(), Err: errDastardlyReason}}
		assert.Equal(t, exp, drainReports(m), "a loss should be reported once, with the first loss's reason")
		m.reportConnectionsLost(t.Context(), ErrNotConnected)
		exp = []any{ConnectionLost{URL: "wss://second", MessageFilter: "second", Subscriptions: second.subscriptions.List(), Err: ErrNotConnected}}
		assert.Equal(t, exp, drainReports(m), "the other setups should be reported once they are lost")
	})

	t.Run("reports nothing for a setup holding no connections", func(t *testing.T) {
		t.Parallel()
		m, idle, _, _ := newReportingManager(t)
		m.reportSetupLost(t.Context(), idle, errDastardlyReason)
		assert.Empty(t, drainReports(m), "a setup holding no connections should not be reported lost")
		idle.connections = []Connection{&connection{}}
		setConnected(t, true, idle)
		m.reportConnectionsRestored(t.Context())
		assert.Empty(t, drainReports(m), "a setup never reported lost should not be reported restored")
	})

	t.Run("reports a setup holding connections but no subscriptions", func(t *testing.T) {
		t.Parallel()
		m, idle, _, _ := newReportingManager(t)
		idle.connections = []Connection{&connection{}}
		m.reportSetupLost(t.Context(), idle, errDastardlyReason)
		exp := []any{ConnectionLost{URL: "wss://idle", MessageFilter: "idle", Subscriptions: idle.subscriptions.List(), Err: errDastardlyReason}}
		assert.Equal(t, exp, drainReports(m), "a setup holding connections should be reported lost though it holds no subscriptions")
	})

	t.Run("reports the setup's message filter with its type", func(t *testing.T) {
		t.Parallel()
		// SubscribeToSetup finds a setup by its filter's type as well as its value
		type role string
		m, _, first, _ := newReportingManager(t)
		first.setup.MessageFilter = role("first")
		m.reportSetupLost(t.Context(), first, errDastardlyReason)
		exp := []any{ConnectionLost{URL: "wss://first", MessageFilter: role("first"), Subscriptions: first.subscriptions.List(), Err: errDastardlyReason}}
		assert.Equal(t, exp, drainReports(m), "the loss should carry the setup's message filter as the setup holds it")
	})

	t.Run("marks a setup lost though the relay is full", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, _, first, _ := newReportingManager(t)
			m.DataHandler = stream.NewRelay(1)
			require.NoError(t, m.DataHandler.Send(t.Context(), "full"), "Send must fill the relay")
			m.reportSetupLost(t.Context(), first, errDastardlyReason)
			assert.Equal(t, []any{"full"}, drainReports(m), "a loss the relay cannot take should be dropped")
			setConnected(t, true, first)
			time.Sleep(time.Minute)
			m.reportConnectionsRestored(t.Context())
			exp := []any{ConnectionRestored{URL: "wss://first", MessageFilter: "first", Subscriptions: first.subscriptions.List(), Downtime: time.Minute}}
			assert.Equal(t, exp, drainReports(m), "the setup should be reported restored, as it was marked lost")
		})
	})

	t.Run("is reported restored timed from the loss, then lost again", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, _, first, _ := newReportingManager(t)
			m.reportSetupLost(t.Context(), first, errDastardlyReason)
			require.Len(t, drainReports(m), 1, "the loss must be reported")
			setConnected(t, true, first)
			time.Sleep(30 * time.Second)
			m.reportConnectionsRestored(t.Context())
			exp := []any{ConnectionRestored{URL: "wss://first", MessageFilter: "first", Subscriptions: first.subscriptions.List(), Downtime: 30 * time.Second}}
			assert.Equal(t, exp, drainReports(m), "the restore should be timed from the setup's loss")
			m.reportSetupLost(t.Context(), first, errDastardlyReason)
			exp = []any{ConnectionLost{URL: "wss://first", MessageFilter: "first", Subscriptions: first.subscriptions.List(), Err: errDastardlyReason}}
			assert.Equal(t, exp, drainReports(m), "a loss after a restore should be reported again")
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

	t.Run("shortest traffic timeout", func(t *testing.T) {
		t.Parallel()
		ws := NewManager()
		setup := newDefaultSetup()
		setup.ExchangeConfig.WebsocketTrafficTimeout = time.Second
		require.NoError(t, ws.Setup(setup), "Setup must not error")
		assert.Equal(t, time.Second, ws.trafficTimeout, "Setup should keep the traffic timeout it is given")
	})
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

		t.Run("subscriptions not required with a generator", func(t *testing.T) {
			ws := newConfiguredMultiManager(t, &ConnectionSetup{
				URL:                      mockURL,
				SubscriptionsNotRequired: true,
				GenerateSubscriptions:    channelGenerator("optional"),
				Connector:                dial,
				Handler:                  noopHandler,
			})
			ws.connectionManager[0].setup.Subscriber = func(_ context.Context, conn Connection, subs subscription.List) error {
				return ws.AddSuccessfulSubscriptions(conn, subs...)
			}

			require.NoError(t, ws.Connect(t.Context()), "Connect must not error")
			connections := ws.snapshotManagedConnections(ws.connectionManager[0])
			require.Len(t, connections, 1, "Connect must dial one connection")
			assert.Equal(t, 1, connections[0].Subscriptions().Len(), "Connect should subscribe the generated subscriptions of a setup that does not require them")
			require.NoError(t, ws.Shutdown(), "Shutdown must not error")
		})

		t.Run("subscriptions not required with a generator and no subscriber", func(t *testing.T) {
			var dials atomic.Int32
			ws := newConfiguredMultiManager(t, &ConnectionSetup{
				URL:                      mockURL,
				SubscriptionsNotRequired: true,
				GenerateSubscriptions:    func(context.Context) (subscription.List, error) { return nil, nil },
				Connector: func(ctx context.Context, conn Connection) error {
					dials.Add(1)
					return dial(ctx, conn)
				},
				Handler: noopHandler,
			})

			require.ErrorIs(t, ws.Connect(t.Context()), errWebsocketSubscriberUnset, "Connect must refuse generated subscriptions without a subscriber")
			assert.Zero(t, dials.Load(), "Connect should refuse before dialling")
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
	ws.setup.Subscriber = func(context.Context, Connection, subscription.List) error { return errDastardlyReason }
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
	var dials atomic.Int32
	ws.setup.Connector = func(ctx context.Context, conn Connection) error {
		dials.Add(1)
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
	ws.setup.Subscriber = nil
	dialled := dials.Load()
	err = mgr.createConnectAndSubscribe(t.Context(), ws, subs)
	require.ErrorIs(t, err, common.ErrFatal, "subscriptions without a subscriber must be fatal")
	require.ErrorIs(t, err, ErrSubscriptionFailure, "subscriptions without a subscriber must fail")
	require.ErrorIs(t, err, errWebsocketSubscriberUnset, "subscriptions without a subscriber must report the missing subscriber")
	assert.Equal(t, dialled, dials.Load(), "subscriptions without a subscriber should be refused before dialling")
	assert.Empty(t, ws.connections, "subscriptions without a subscriber should leave no connection tracked by websocket")
	assert.Empty(t, mgr.connections, "subscriptions without a subscriber should leave no connection tracked by manager")

	err = mgr.createConnectAndSubscribe(t.Context(), ws, nil)
	require.NoError(t, err, "a connection without subscriptions must not need a subscriber")
	require.Len(t, ws.connections, 1, "connection must be tracked by websocket")
	require.Len(t, mgr.connections, 1, "websocket connection association must be tracked by manager")
	require.Equal(t, mgr.connections[ws.connections[0]], ws, "manager connections map must track the websocket owner")
	require.NoError(t, ws.connections[0].Shutdown())
	delete(mgr.connections, ws.connections[0])
	ws.connections = nil
	mgr.Wg.Wait()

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

	ws.setup.SubscriptionsNotRequired = true
	optionalSubs := subscription.List{{Channel: "optional"}}
	ws.setup.Subscriber = func(_ context.Context, _ Connection, s subscription.List) error {
		for _, sub := range s {
			if err := ws.subscriptions.Add(sub); err != nil {
				return err
			}
		}
		return nil
	}
	err = mgr.createConnectAndSubscribe(t.Context(), ws, optionalSubs)
	require.NoError(t, err, "createConnectAndSubscribe must subscribe a setup that does not require subscriptions")
	require.Len(t, ws.connections, 1, "connection must be tracked by websocket")
	assert.Same(t, optionalSubs[0], ws.connections[0].Subscriptions().Get(optionalSubs[0]), "connection subscription store should hold the subscription")
	require.NoError(t, ws.connections[0].Shutdown())
	delete(mgr.connections, ws.connections[0])
	ws.connections = nil
	resetManagerForNextConnectAttempt(t, mgr)

	subscriptionsNotRequired := func(t *testing.T) (*Manager, *websocket, *atomic.Int32) {
		t.Helper()
		wsURL, dialer, _ := newConnectionCountingServer(t)
		m := NewManager()
		m.SetCanUseAuthenticatedEndpoints(true)
		var dials atomic.Int32
		ws := &websocket{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{
			URL:     wsURL,
			Handler: func(context.Context, Connection, []byte) error { return nil },
			Connector: func(ctx context.Context, conn Connection) error {
				dials.Add(1)
				return conn.Dial(ctx, dialer, nil, nil)
			},
			Authenticate:             func(context.Context, Connection) error { return nil },
			SubscriptionsNotRequired: true,
		}}
		return m, ws, &dials
	}

	t.Run("subscriptions not required without a subscriber refuses subscriptions", func(t *testing.T) {
		t.Parallel()
		m, ws, dials := subscriptionsNotRequired(t)
		err := m.createConnectAndSubscribe(t.Context(), ws, subscription.List{{Channel: "one"}, {Channel: "two"}})
		require.ErrorIs(t, err, common.ErrFatal, "subscriptions not required must error when subscriptions are provided")
		require.ErrorIs(t, err, ErrSubscriptionFailure, "subscriptions not required must error when subscriptions are provided")
		require.ErrorIs(t, err, errWebsocketSubscriberUnset, "subscriptions not required must report the missing subscriber when subscriptions are provided")
		assert.Zero(t, dials.Load(), "subscriptions not required should refuse subscriptions without a subscriber before dialling")
		assert.Empty(t, ws.connections, "subscriptions not required should leave no connection tracked by websocket after refusing subscriptions")
		assert.Empty(t, m.connections, "subscriptions not required should leave no connection tracked by manager after refusing subscriptions")
	})

	t.Run("subscriptions not required without a subscriber connects without subscriptions", func(t *testing.T) {
		t.Parallel()
		m, ws, _ := subscriptionsNotRequired(t)
		err := m.createConnectAndSubscribe(t.Context(), ws, nil)
		require.NoError(t, err, "subscriptions not required with no subscriptions must not error")
		require.Len(t, ws.connections, 1, "connection must be tracked by websocket")
		require.Len(t, m.connections, 1, "websocket connection association must be tracked by manager")
		require.Same(t, ws, m.connections[ws.connections[0]], "manager connections map must track the websocket owner")
		require.NoError(t, ws.connections[0].Shutdown(), "Shutdown must not error")
		resetManagerForNextConnectAttempt(t, m)
	})

	t.Run("connection subscription limit overrides manager limit", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.MaxSubscriptionsPerConnection = 1
		ws := &websocket{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{
			MaxSubscriptions: 2,
			Connector:        func(context.Context, Connection) error { return errConnectionFault },
			Subscriber:       func(context.Context, Connection, subscription.List) error { return nil },
		}}
		err := m.createConnectAndSubscribe(t.Context(), ws, subscription.List{{Channel: "one"}, {Channel: "two"}})
		assert.ErrorIs(t, err, errConnectionFault, "should allow a larger connection limit and reach the connector")

		m.MaxSubscriptionsPerConnection = 0
		ws.setup.MaxSubscriptions = 1
		err = m.createConnectAndSubscribe(t.Context(), ws, subscription.List{{Channel: "one"}, {Channel: "two"}})
		require.ErrorIs(t, err, common.ErrFatal, "must return fatal error when exceeding the connection limit")
		assert.ErrorIs(t, err, errSubscriptionsExceedsLimit, "should enforce the connection limit when the manager has none")
	})

	t.Run("connection subscription limit without a subscriber", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		ws := &websocket{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{
			MaxSubscriptions: 1,
			Connector:        func(context.Context, Connection) error { return errConnectionFault },
		}}
		err := m.createConnectAndSubscribe(t.Context(), ws, subscription.List{{Channel: "one"}, {Channel: "two"}})
		require.ErrorIs(t, err, common.ErrFatal, "must return fatal error when exceeding the connection limit without a subscriber")
		assert.ErrorIs(t, err, errSubscriptionsExceedsLimit, "should enforce the connection limit when the manager has none and the setup has no subscriber")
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

	for _, tc := range []struct {
		name     string
		earlier  subscription.List
		err      error
		lost     bool
		optional bool
		runtime  bool // whether SubscribeToSetup opens the connection rather than FlushChannels
	}{
		{name: "first login unanswered on a lost connection", err: ErrSignatureTimeout, lost: true},
		{name: "later login refused on a lost connection", earlier: subscription.List{{Channel: "orders"}}, err: errDastardlyReason, lost: true},
		{name: "later login unanswered on a lost optional connection", earlier: subscription.List{{Channel: "orders"}}, err: ErrSignatureTimeout, lost: true, optional: true},
		{name: "later login refused on a lost optional connection", earlier: subscription.List{{Channel: "orders"}}, err: errDastardlyReason, lost: true, optional: true},
		{name: "later login refused on a lost connection opened at runtime", earlier: subscription.List{{Channel: "orders"}}, err: errDastardlyReason, lost: true, runtime: true},
		{name: "later login refused on a lost optional connection opened at runtime", earlier: subscription.List{{Channel: "orders"}}, err: errDastardlyReason, lost: true, optional: true, runtime: true},
		{name: "later login unanswered on a live connection", earlier: subscription.List{{Channel: "orders"}}, err: ErrSignatureTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleDropServer(t)
			wanted := tc.earlier
			var fail bool
			var m *Manager
			account := lifecycleTestSetup(&m, wsURL, "account", dial, func(context.Context) (subscription.List, error) { return wanted, nil })
			account.MaxSubscriptions = 1
			account.Optional = tc.optional
			account.Authenticate = func(_ context.Context, conn Connection) error {
				if !fail {
					return nil
				}
				fail = false
				if tc.lost {
					drop(t, conn)
				}
				return tc.err
			}
			m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", dial, channelGenerator("public")), account)
			require.NoError(t, m.Connect(t.Context()), "Connect must not error")
			public := m.snapshotManagedConnections(m.connectionManager[0])
			earlier := m.snapshotManagedConnections(m.connectionManager[1])
			require.Len(t, earlier, len(tc.earlier), "Connect must open a connection for each earlier subscription")

			wanted, fail = subscription.List{{Channel: "orders"}, {Channel: "balances"}}, true
			subscribe := m.FlushChannels
			if tc.runtime {
				subscribe = func(ctx context.Context) error { return m.SubscribeToSetup(ctx, "account", wanted[1:]) }
			}
			err := subscribe(t.Context())
			require.ErrorIs(t, err, errFailedToAuthenticate, "the failed login must be returned")
			assert.ErrorIs(t, err, common.ErrFatal, "the failed login should be returned as fatal")
			assert.ErrorIs(t, err, tc.err, "why the login failed should be returned")
			if !tc.lost {
				assert.Equal(t, earlier, m.snapshotManagedConnections(m.connectionManager[1]), "only the connection whose login failed should be retired")
				assert.Equal(t, public, m.snapshotManagedConnections(m.connectionManager[0]), "the other setup's connection should stay up")
				return
			}
			connections := m.snapshotManagedConnections(m.connectionManager[1])
			require.Len(t, connections, len(earlier)+1, "the lost connection must stay registered beside the setup's others")
			for i, conn := range connections {
				assert.Equalf(t, i == len(earlier), isLost(conn), "only the connection whose login failed should be lost, for connection %d", i)
				ws, managed := m.managedWebsocket(conn)
				assert.Truef(t, managed, "the manager should still know connection %d", i)
				assert.Samef(t, m.connectionManager[1], ws, "the manager should still know the setup of connection %d", i)
			}
			assert.False(t, m.observeConnection(t.Context(), time.NewTimer(time.Hour)), "observeConnection should keep monitoring")
			if tc.optional {
				assert.Equal(t, public, m.snapshotManagedConnections(m.connectionManager[0]), "the other setup's connection should stay up")
				retryDue(m, m.connectionManager[1])
				m.retryOptionalSetups(t.Context())
			}
			connections = m.snapshotManagedConnections(m.connectionManager[1])
			require.Len(t, connections, 2, "the connection monitor must reconnect the setup")
			for i, sub := range wanted {
				assert.NotNilf(t, connections[i].Subscriptions().Get(sub), "the connection monitor should restore %s", sub.Channel)
			}
		})
	}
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

	t.Run("connects an authenticated only setup only while authenticated endpoints can be used", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name                                      string
			optional, failed, hookless, authenticated bool
		}{
			{"required setup without authentication", false, false, false, false},
			{"required setup with authentication", false, false, false, true},
			{"optional setup without authentication", true, false, false, false},
			{"optional setup with authentication", true, false, false, true},
			{"failed optional setup without authentication", true, true, false, false},
			{"failed optional setup with authentication", true, true, false, true},
			{"required setup without an authenticate hook without authentication", false, false, true, false},
			{"required setup without an authenticate hook with authentication", false, false, true, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				a := newAuthenticatedOnlyManager(t, authenticatedOnlyOptions{optional: tc.optional, hookless: tc.hookless})
				var retryAt time.Time
				var failures int
				if tc.failed {
					retryAt, failures = a.failPrivate(t, 2), 2
					require.NoError(t, a.m.Shutdown(), "Shutdown must not error")
				}
				dials, generations := a.dials.Load(), a.generations.Load()
				a.m.SetCanUseAuthenticatedEndpoints(tc.authenticated)
				require.NoError(t, a.m.Connect(t.Context()), "Connect must not error")
				require.Len(t, a.m.snapshotManagedConnections(a.public), 1, "Connect must connect the public setup after the private one")
				if !tc.authenticated {
					assert.Equal(t, dials, a.dials.Load(), "Connect should not dial an authenticated only setup without authentication")
					assert.Equal(t, generations, a.generations.Load(), "Connect should not generate an authenticated only setup's subscriptions without authentication")
					assert.Empty(t, a.m.snapshotManagedConnections(a.private), "Connect should leave an authenticated only setup without connections")
					assert.Zero(t, a.private.subscriptions.Len(), "Connect should not subscribe an authenticated only setup without authentication")
					assert.Equal(t, failures, a.private.retryFailures, "Connect should keep an authenticated only setup's failures")
					assert.Equal(t, retryAt, a.private.retryAt, "Connect should keep an authenticated only setup's retry time")
					return
				}
				assert.Equal(t, dials+1, a.dials.Load(), "Connect should dial an authenticated only setup with authentication")
				assert.Equal(t, wantAuthentications(tc.hookless), a.authentications.Load(), "Connect should authenticate the authenticated only setup's connection through its hook")
				assert.ElementsMatch(t, subscribedStates("private"), subscriptionStates(a.private.subscriptions), "Connect should subscribe the authenticated only setup")
				privateConnections := a.m.snapshotManagedConnections(a.private)
				require.Len(t, privateConnections, 1, "Connect must connect an authenticated only setup with authentication")
				assert.ElementsMatch(t, subscribedStates("private"), subscriptionStates(privateConnections[0].Subscriptions()), "Connect should hold the authenticated only setup's subscription on its connection")
				assert.Zero(t, a.private.retryFailures, "Connect should clear an authenticated only setup's failures once it connects")
			})
		}
	})

	t.Run("reconnects an authenticated only setup lost with the others only while authenticated endpoints can be used", func(t *testing.T) {
		t.Parallel()
		a := newAuthenticatedOnlyManager(t, authenticatedOnlyOptions{})
		a.m.SetCanUseAuthenticatedEndpoints(true)
		require.NoError(t, a.m.Connect(t.Context()), "Connect must not error")
		require.NoError(t, a.m.shutdownLost(t.Context(), errDastardlyReason), "shutdownLost must not error")
		var lost []any
		for _, report := range drainReports(a.m) {
			if l, ok := report.(ConnectionLost); ok {
				lost = append(lost, l.MessageFilter)
			}
		}
		require.ElementsMatch(t, []any{"private", "public"}, lost, "shutdownLost must report both setups lost")
		a.m.SetCanUseAuthenticatedEndpoints(false)
		require.NoError(t, a.m.Connect(t.Context()), "Connect must not error")
		assert.Equal(t, int32(1), a.dials.Load(), "Connect should not redial a lost authenticated only setup without authentication")
		assert.Empty(t, a.m.snapshotManagedConnections(a.private), "Connect should leave a lost authenticated only setup without connections")
		assert.Equal(t, []any{"public"}, restoredFilters(t, a.m), "Connect should report only the public setup restored without authentication")
		a.m.SetCanUseAuthenticatedEndpoints(true)
		require.NoError(t, a.m.FlushChannels(t.Context()), "FlushChannels must not error")
		assert.Equal(t, int32(2), a.dials.Load(), "FlushChannels should redial a lost authenticated only setup with authentication")
		assert.Equal(t, int32(2), a.authentications.Load(), "FlushChannels should authenticate the redialled setup's connection")
		assert.Equal(t, []any{"private"}, restoredFilters(t, a.m), "FlushChannels should report the authenticated only setup restored once it reconnects")
	})

	t.Run("subscribes a setup that keeps its connection once every setup has had its turn", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			// change turns a kept setup of two channels, set up before an optional account's, into the case's
			change func(m *Manager, kept, account *ConnectionSetup)
			// refused is the dial that fails, counted from one
			refused int
			steps   []string
			// held are the kept setup's channels afterwards
			held []string
			// failed is why each setup fails, by the name it has in Connect's error
			failed map[string]error
			down   bool
		}{
			{
				name:  "account connected",
				steps: []string{"dial kept", "dial account", "subscribe orders", "subscribe first", "subscribe second"}, held: []string{"first", "second"},
			},
			{
				name: "account refused", refused: 2,
				steps: []string{"dial kept", "dial account", "subscribe first", "subscribe second"}, held: []string{"first", "second"},
			},
			{
				name: "required account refused", change: func(_ *Manager, _, account *ConnectionSetup) { account.Optional = false }, refused: 2,
				steps: []string{"dial kept", "dial account"}, failed: map[string]error{"[conn:2]": errDastardlyReason}, down: true,
			},
			{name: "kept connection refused", refused: 1, steps: []string{"dial kept"}, failed: map[string]error{"[conn:1]": errDastardlyReason}, down: true},
			{
				name: "channel refused", change: func(m *Manager, kept, _ *ConnectionSetup) {
					refuseChannel(m, kept, "second", func() error { return errDastardlyReason })
				},
				steps: []string{"dial kept", "dial account", "subscribe orders", "subscribe first", "subscribe second"}, held: []string{"first"}, failed: map[string]error{"[conn:1]": errDastardlyReason},
			},
			{
				name: "channel refused for good", change: func(m *Manager, kept, _ *ConnectionSetup) {
					refuseChannel(m, kept, "second", func() error { return fmt.Errorf("%w: %w", common.ErrFatal, errDastardlyReason) })
				},
				steps: []string{"dial kept", "dial account", "subscribe orders", "subscribe first", "subscribe second"}, failed: map[string]error{"[conn:1]": errDastardlyReason}, down: true,
			},
			{
				name: "account's channel refused", change: func(m *Manager, _, account *ConnectionSetup) {
					refuseChannel(m, account, "orders", func() error { return errDastardlyReason })
				},
				steps: []string{"dial kept", "dial account", "subscribe orders", "subscribe first", "subscribe second"}, held: []string{"first", "second"}, failed: map[string]error{"[conn:2]": errDastardlyReason},
			},
			{
				name: "both setups' channels refused", change: func(m *Manager, kept, account *ConnectionSetup) {
					refuseChannel(m, kept, "second", func() error { return subscription.ErrNotSupported })
					refuseChannel(m, account, "orders", func() error { return errDastardlyReason })
				},
				steps: []string{"dial kept", "dial account", "subscribe orders", "subscribe first", "subscribe second"}, held: []string{"first"}, failed: map[string]error{"[conn:1]": subscription.ErrNotSupported, "[conn:2]": errDastardlyReason},
			},
			{
				name: "further connection refused", change: func(_ *Manager, kept, _ *ConnectionSetup) { kept.MaxSubscriptions = 1 }, refused: 3,
				steps: []string{"dial kept", "dial account", "subscribe orders", "subscribe first", "dial kept"}, failed: map[string]error{"[conn:1]": errDastardlyReason}, down: true,
			},
			{
				name: "account's connection kept too and its channel refused", change: func(m *Manager, _, account *ConnectionSetup) {
					account.Optional, account.SubscriptionsNotRequired = false, true
					refuseChannel(m, account, "orders", func() error { return errDastardlyReason })
				},
				steps: []string{"dial kept", "dial account", "subscribe first", "subscribe second", "subscribe orders"}, held: []string{"first", "second"}, failed: map[string]error{"[conn:2]": errDastardlyReason},
			},
			{
				name: "account's connection kept too and nothing generated before it", change: func(_ *Manager, kept, account *ConnectionSetup) {
					account.Optional, account.SubscriptionsNotRequired = false, true
					kept.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return nil, nil }
				},
				steps: []string{"dial kept", "dial account", "subscribe orders"},
			},
			{
				name: "optional", change: func(_ *Manager, kept, _ *ConnectionSetup) { kept.Optional = true },
				steps: []string{"dial kept", "subscribe first", "subscribe second", "dial account", "subscribe orders"}, held: []string{"first", "second"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				wsURL, dial := lifecycleTestServer(t)
				var steps []string
				var dials int
				var m *Manager
				named := func(name string, channels ...string) *ConnectionSetup {
					return lifecycleTestSetup(&m, wsURL, name, func(ctx context.Context, conn Connection) error {
						steps = append(steps, "dial "+name)
						dials++
						if dials == tc.refused {
							return errDastardlyReason
						}
						return dial(ctx, conn)
					}, func(context.Context) (subscription.List, error) { return channelSubscriptions(channels...), nil })
				}
				kept, account := named("kept", "first", "second"), named("account", "orders")
				kept.SubscriptionsNotRequired, account.Optional = true, true
				m = newLifecycleTestManager(t, kept, account)
				if tc.change != nil {
					tc.change(m, kept, account)
				}
				for _, setup := range []*ConnectionSetup{kept, account} {
					subscriber := setup.Subscriber
					setup.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
						for _, s := range subs {
							steps = append(steps, "subscribe "+s.Channel)
						}
						return subscriber(ctx, conn, subs)
					}
				}
				err := m.Connect(t.Context())
				if len(tc.failed) == 0 {
					require.NoError(t, err, "Connect must not error when no required setup or channel fails")
				}
				for name, cause := range tc.failed {
					require.ErrorIs(t, err, cause, "Connect must return what a required setup or a channel failed with")
					assert.ErrorContains(t, err, name+" [URL:"+wsURL+"]", "Connect should name each connection that failed")
				}
				assert.Equal(t, tc.steps, steps, "Connect should subscribe the kept setup after the account's turn")
				assert.Equal(t, !tc.down, m.IsConnected(), "Connect should leave the websocket connected unless a required setup failed")
				assert.ElementsMatch(t, subscribedStates(tc.held...), subscriptionStates(m.connectionManager[0].subscriptions), "Connect should hold the channels the venue took")
			})
		}
	})

	t.Run("connects an authenticated only setup by authentication when its turn comes", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name          string
			before, after bool
		}{
			{"authentication lost while connecting an earlier setup", true, false},
			{"authentication gained while connecting an earlier setup", false, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				wsURL, dial := lifecycleTestServer(t)
				var m *Manager
				var dials, authentications atomic.Int32
				earlier := lifecycleTestSetup(&m, wsURL, "earlier", func(ctx context.Context, conn Connection) error {
					err := dial(ctx, conn)
					m.SetCanUseAuthenticatedEndpoints(tc.after)
					return err
				}, channelGenerator("earlier"))
				private := lifecycleTestSetup(&m, wsURL, "private", func(ctx context.Context, conn Connection) error {
					dials.Add(1)
					return dial(ctx, conn)
				}, channelGenerator("private"))
				private.AuthenticatedOnly = true
				private.Authenticate = func(context.Context, Connection) error {
					authentications.Add(1)
					return nil
				}
				m = newLifecycleTestManager(t, earlier, private)
				m.SetCanUseAuthenticatedEndpoints(tc.before)
				require.NoError(t, m.Connect(t.Context()), "Connect must not error")
				if !tc.after {
					assert.Zero(t, dials.Load(), "Connect should not dial an authenticated only setup once authenticated endpoints cannot be used")
					return
				}
				assert.Equal(t, int32(1), dials.Load(), "Connect should dial an authenticated only setup once authenticated endpoints can be used")
				assert.Equal(t, int32(1), authentications.Load(), "Connect should authenticate the authenticated only setup's connection")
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

		err := NewManager().createConnectAndSubscribe(t.Context(), ws, nil)
		require.ErrorIs(t, err, common.ErrFatal, "createConnectAndSubscribe must return a fatal error")
		assert.ErrorIs(t, err, errDastardlyReason, "createConnectAndSubscribe should return the connector error")
		assert.Eventually(t, func() bool { return openConnections.Load() == 0 }, 5*time.Second, 10*time.Millisecond, "server should see the socket closed")
	})

	for _, tc := range []struct {
		name string
		hook bool
	}{
		{name: "dialled connection no longer connected", hook: true},
		{name: "dialled connection no longer connected without a disconnect hook"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var dialled Connection
			ws, openConnections := newWebsocket(t, func(ctx context.Context, conn Connection, dialer *gws.Dialer) error {
				dialled = conn
				require.NoError(t, conn.Dial(ctx, dialer, nil, nil), "Dial must not error")
				c, ok := conn.(*connection)
				require.True(t, ok, "connection must be a *connection")
				c.setConnectedStatus(false) // As if a read error was seen before the connector returned
				return nil
			})
			var disconnected []Connection
			if tc.hook {
				ws.setup.OnDisconnect = func(_ context.Context, conn Connection) { disconnected = append(disconnected, conn) }
			}

			err := NewManager().createConnectAndSubscribe(t.Context(), ws, nil)
			if tc.hook {
				assert.True(t, slices.Equal([]Connection{dialled}, disconnected), "createConnectAndSubscribe should call the disconnect hook with the connection its connector dialled when no reader will start")
			}
			require.ErrorIs(t, err, common.ErrFatal, "createConnectAndSubscribe must return a fatal error")
			assert.ErrorIs(t, err, ErrNotConnected, "createConnectAndSubscribe should return ErrNotConnected")
			assert.Eventually(t, func() bool { return openConnections.Load() == 0 }, 5*time.Second, 10*time.Millisecond, "server should see the socket closed")
		})
	}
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
		setup.ExchangeConfig.WebsocketTrafficTimeout = time.Second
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
		setup.ExchangeConfig.WebsocketTrafficTimeout = time.Second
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

	generate := channelGenerator("multi")
	for _, tc := range []struct {
		name   string
		setups []*ConnectionSetup
	}{
		{name: "setups without generators", setups: []*ConnectionSetup{nil, {}, {SubscriptionsNotRequired: true}}},
		{name: "setups with generators", setups: []*ConnectionSetup{nil, {GenerateSubscriptions: generate}, {SubscriptionsNotRequired: true, GenerateSubscriptions: generate}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			multiConn := NewManager()
			multiConn.useMultiConnectionManagement = true
			for _, setup := range tc.setups {
				multiConn.connectionManager = append(multiConn.connectionManager, &websocket{setup: setup})
			}

			multiConn.SetSubscriptionsNotRequired()

			for i := range multiConn.connectionManager {
				require.NotNil(t,
					multiConn.connectionManager[i].setup,
					"connection setup must be initialised when missing")
				assert.True(t,
					multiConn.connectionManager[i].setup.SubscriptionsNotRequired,
					"connection setup should not require subscriptions after override")
				assert.Nil(t,
					multiConn.connectionManager[i].setup.GenerateSubscriptions,
					"connection setup should not generate subscriptions after override")
			}
		})
	}
}

func TestSetSubscriptionsNotRequiredSkipsGeneration(t *testing.T) {
	t.Parallel()
	wsURL, dial := lifecycleTestServer(t)
	var generations atomic.Int32
	var m *Manager
	m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "feeds", dial, func(context.Context) (subscription.List, error) {
		generations.Add(1)
		return subscription.List{{Channel: "generated"}}, nil
	}))
	ws := m.connectionManager[0]
	m.SetSubscriptionsNotRequired()

	require.NoError(t, m.Connect(t.Context()), "Connect must not error")
	connections := m.snapshotManagedConnections(ws)
	require.Len(t, connections, 1, "Connect must dial the setup without subscriptions")
	require.NoError(t, m.FlushChannels(t.Context()), "FlushChannels must not error")
	assert.Equal(t, connections, m.snapshotManagedConnections(ws), "FlushChannels should keep the setup's connection")
	assert.Zero(t, generations.Load(), "Connect and FlushChannels should not generate subscriptions")
	assert.Zero(t, ws.subscriptions.Len(), "the setup should hold no subscriptions")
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

func TestCanUseSetup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                             string
		authenticatedOnly, hooked, authenticated, usable bool
	}{
		{"setup without authentication", false, false, false, true},
		{"setup with authentication", false, false, true, true},
		{"setup with an authenticate hook without authentication", false, true, false, true},
		{"setup with an authenticate hook with authentication", false, true, true, true},
		{"authenticated only setup without authentication", true, false, false, false},
		{"authenticated only setup with authentication", true, false, true, true},
		{"authenticated only setup with an authenticate hook without authentication", true, true, false, false},
		{"authenticated only setup with an authenticate hook with authentication", true, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := NewManager()
			m.SetCanUseAuthenticatedEndpoints(tc.authenticated)
			setup := &ConnectionSetup{AuthenticatedOnly: tc.authenticatedOnly}
			if tc.hooked {
				setup.Authenticate = func(context.Context, Connection) error { return nil }
			}
			assert.Equal(t, tc.usable, m.canUseSetup(setup), "canUseSetup should refuse only an authenticated only setup without authentication")
		})
	}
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

	requestsOnly := &ConnectionSetup{
		URL:                      "urlstring",
		MessageFilter:            "requests only",
		Connector:                func(context.Context, Connection) error { return nil },
		Handler:                  func(context.Context, Connection, []byte) error { return nil },
		SubscriptionsNotRequired: true,
	}
	require.NoError(t, multi.SetupNewConnection(requestsOnly), "SetupNewConnection must accept a setup without subscriptions or their callbacks")
	generated := &ConnectionSetup{
		URL:                      "urlstring",
		MessageFilter:            "generated",
		Connector:                requestsOnly.Connector,
		Handler:                  requestsOnly.Handler,
		GenerateSubscriptions:    func(context.Context) (subscription.List, error) { return nil, nil },
		SubscriptionsNotRequired: true,
	}
	require.ErrorIs(t, multi.SetupNewConnection(generated), errWebsocketSubscriberUnset, "SetupNewConnection must require a subscriber for generated subscriptions")
	generated.Subscriber = connSetup.Subscriber
	require.ErrorIs(t, multi.SetupNewConnection(generated), errWebsocketUnsubscriberUnset, "SetupNewConnection must require an unsubscriber for generated subscriptions")
	generated.Unsubscriber = connSetup.Unsubscriber
	require.NoError(t, multi.SetupNewConnection(generated), "SetupNewConnection must accept generated subscriptions that are not required")
	subscriberOnly := &ConnectionSetup{
		URL:                      "urlstring",
		MessageFilter:            "subscriber only",
		Connector:                requestsOnly.Connector,
		Handler:                  requestsOnly.Handler,
		Subscriber:               connSetup.Subscriber,
		SubscriptionsNotRequired: true,
	}
	require.NoError(t, multi.SetupNewConnection(subscriberOnly), "SetupNewConnection must not require an unsubscriber without generated subscriptions")
	assert.Len(t, multi.connectionManager, 4, "SetupNewConnection should add each setup it accepts")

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
			setup.ExchangeConfig.WebsocketTrafficTimeout = time.Second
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

	t.Run("optional setup fault reports it lost and its retry restored", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			wsURL, dial := lifecycleDropServer(t)
			ws := NewManager()
			t.Cleanup(func() { cleanupManagerMonitors(t, ws) })
			setup := newDefaultSetup()
			setup.UseMultiConnectionManagement = true
			setup.ExchangeConfig.ConnectionMonitorDelay = time.Second
			require.NoError(t, ws.Setup(setup), "Setup must not error")
			ws.trafficTimeout = time.Hour

			for _, filter := range []string{"required", "optional"} {
				require.NoError(t, ws.SetupNewConnection(&ConnectionSetup{
					URL:                   wsURL,
					MessageFilter:         filter,
					Optional:              filter == "optional",
					Connector:             dial,
					GenerateSubscriptions: channelGenerator(filter),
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
			require.Len(t, optionalConnections, 1, "Connect must connect the optional setup")
			drop(t, optionalConnections[0])

			down := requireConnectionReport[ConnectionLost](t, ws)
			assert.Equal(t, "optional", down.MessageFilter, "only the optional setup should be reported lost")
			assert.Equal(t, wsURL, down.URL, "the down should name the setup URL")
			assert.ErrorIs(t, down.Err, errConnectionFault, "the down should carry the fault")
			require.Len(t, down.Subscriptions, 1, "the down must carry the setup's subscriptions")
			assert.Equal(t, "optional", down.Subscriptions[0].Channel, "the down should carry the setup's channel")

			up := requireConnectionReport[ConnectionRestored](t, ws)
			assert.Equal(t, "optional", up.MessageFilter, "the optional setup should be reported restored once its retry connects it")
			assert.Equal(t, wsURL, up.URL, "the up should name the same URL as the down")
			require.Len(t, up.Subscriptions, 1, "the up must carry the setup's subscriptions")
			assert.Equal(t, "optional", up.Subscriptions[0].Channel, "the up should carry the setup's channel")
			assert.GreaterOrEqual(t, up.Downtime, time.Second, "the up should wait for the optional setup's retry delay")
			synctest.Wait()
			requireNoConnectionReport(t, ws)
			assert.Equal(t, requiredConnections, ws.snapshotManagedConnections(required), "the required setup should stay connected throughout")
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
	ws.connectionManager[0].connections = []Connection{expected}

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
	t.Run("a managed connection that fails to shut down", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		ws := &websocket{subscriptions: subscription.NewStore()}
		m.connectionManager = []*websocket{ws}
		failing, last := &fakeConnection{subscriptions: subscription.NewStore(), shutdownErr: errDastardlyReason}, &fakeConnection{subscriptions: subscription.NewStore()}
		m.trackConnection(failing, ws)
		m.trackConnection(last, ws)
		m.m.Lock()
		nonFatal, err := m.teardown()
		m.m.Unlock()
		require.NoError(t, err, "teardown must not error")
		assert.ErrorIs(t, nonFatal, errDastardlyReason, "teardown should return a connection's shutdown error as a non-fatal one")
		assert.True(t, last.shutdownCalled, "teardown should shut down the other connections too")
		assert.Empty(t, m.snapshotManagedConnections(ws), "teardown should forget every connection")
	})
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

// lifecycleTestServer returns an echo server's websocket URL and a connector dialling it
func lifecycleTestServer(t *testing.T) (wsURL string, dial func(context.Context, Connection) error) {
	t.Helper()
	mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
	}))
	return "ws" + mock.URL[len("http"):] + "/ws", func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) }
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

// refusingDial returns a connector that fails with errDastardlyReason when refuse reports true, and otherwise dials
func refusingDial(dial func(context.Context, Connection) error, refuse func() bool) func(context.Context, Connection) error {
	return func(ctx context.Context, conn Connection) error {
		if refuse() {
			return errDastardlyReason
		}
		return dial(ctx, conn)
	}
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
		stopped := make(chan error, 1)
		go func() {
			err := m.Shutdown()
			m.Wg.Wait()
			stopped <- err
		}()
		// Bounded, as a manager left holding its lock by a failed test would otherwise block the cleanup. FailNow here
		// would drop every failure of a test with parallel subtests from the report
		select {
		case err := <-stopped:
			if err != nil {
				assert.ErrorIs(t, err, ErrNotConnected, "Shutdown should succeed or find the manager disconnected")
			}
		case <-time.After(5 * time.Second):
			assert.Fail(t, "Shutdown should return within five seconds")
		}
	})
	setup := newDefaultSetup()
	setup.UseMultiConnectionManagement = true
	setup.ExchangeConfig.ConnectionMonitorDelay = time.Hour
	// A traffic check finding a silent connection would shut the manager down under a stalled test
	setup.ExchangeConfig.WebsocketTrafficTimeout = time.Hour
	require.NoError(t, m.Setup(setup), "Setup must not error")
	for _, s := range setups {
		require.NoError(t, m.SetupNewConnection(s), "SetupNewConnection must not error")
	}
	return m
}

// receiveWithin returns what c sends, or the zero value once c closes, and fails the test with failure once neither has
// happened within five seconds
func receiveWithin[T any](t *testing.T, c <-chan T, failure string) (value T) {
	t.Helper()
	select {
	case value = <-c:
	case <-time.After(5 * time.Second):
		require.FailNow(t, failure)
	}
	return value
}

// waitWithin waits for wg, and fails the test with failure once it has not finished within five seconds
func waitWithin(t *testing.T, wg *sync.WaitGroup, failure string) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	receiveWithin(t, done, failure)
}

// lifecycleWithin returns what call returns, and fails the test once call has not returned within five seconds: a call
// that retires connections waits for their readers while holding the manager's lock, so a reader that never reports it
// has stopped would otherwise block the test until go test's timeout. Call reads whatever the test checks before it
// returns, so the bound gives the manager's goroutines no extra time to change it
func lifecycleWithin[T any](t *testing.T, name string, call func() T) T {
	t.Helper()
	result := make(chan T, 1)
	go func() { result <- call() }()
	return receiveWithin(t, result, name+" must return within five seconds")
}

// lifecycleTestSetup returns a connection setup on url subscribing whatever generate returns through the manager's
// stores
func lifecycleTestSetup(m **Manager, url string, filter any, connector func(context.Context, Connection) error, generate func(context.Context) (subscription.List, error)) *ConnectionSetup {
	return &ConnectionSetup{
		URL:                   url,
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
	accountDial := refusingDial(dial, func() bool { accountDials.Add(1); return !accountUp.Load() })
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

	require.NoError(t, m.Connect(t.Context()), "Connect must not fail for an optional connection's failure")
	assert.Equal(t, int32(1), accountDials.Load(), "Connect should dial the optional setup")
	assert.True(t, m.IsConnected(), "Connect should leave the required connections up")
	assert.Len(t, m.snapshotManagedConnections(public), 1, "Connect should keep the required connection")
	assert.NotNil(t, public.subscriptions.Get(publicSub), "Connect should keep the required connection's subscriptions")
	assert.Empty(t, m.snapshotManagedConnections(optional), "Connect should not keep a connection for the failed optional setup")
	assert.Equal(t, 1, optional.retryFailures, "Connect should count the optional setup's failure")
	assert.WithinDuration(t, time.Now().Add(time.Hour), optional.retryAt, time.Minute, "Connect should retry the optional setup after the monitor delay")

	require.NoError(t, m.Shutdown(), "Shutdown must not error")
	require.NoError(t, m.Connect(t.Context()), "Connect must not error while the optional setup's retry is not due")
	assert.Equal(t, int32(1), accountDials.Load(), "Connect should not dial an optional setup before its retry is due")
	assert.Equal(t, 1, optional.retryFailures, "Connect should keep the optional setup's failures across a reconnection")

	retryDue(m, optional)
	m.retryOptionalSetups(t.Context())
	assert.Equal(t, int32(2), accountDials.Load(), "retryOptionalSetups should dial a due optional setup")
	assert.Equal(t, 2, optional.retryFailures, "retryOptionalSetups should count a further failure")
	assert.WithinDuration(t, time.Now().Add(time.Hour), optional.retryAt, time.Minute, "retryOptionalSetups should schedule the next retry")

	accountUp.Store(true)
	m.retryOptionalSetups(t.Context())
	assert.Equal(t, int32(2), accountDials.Load(), "retryOptionalSetups should not dial before the retry is due")
	retryDue(m, optional)
	m.retryOptionalSetups(t.Context())
	assert.Equal(t, int32(3), accountDials.Load(), "retryOptionalSetups should dial a due optional setup")
	assert.Len(t, m.snapshotManagedConnections(optional), 1, "retryOptionalSetups should connect the optional setup")
	assert.NotNil(t, optional.subscriptions.Get(accountSub), "retryOptionalSetups should subscribe the optional setup")
	assert.Zero(t, optional.retryFailures, "retryOptionalSetups should clear the failures once connected")
	assert.Zero(t, optional.retryAt, "retryOptionalSetups should clear the retry once connected")

	m.retryOptionalSetups(t.Context())
	assert.Equal(t, int32(3), accountDials.Load(), "retryOptionalSetups should leave a connected optional setup alone")

	t.Run("a setup listed after an optional one whose retry is not due", func(t *testing.T) {
		t.Parallel()
		m := newOptionalReportManager(t, nil, "account", "orders")
		account, orders := m.connectionManager[1], m.connectionManager[2]
		require.True(t, m.isolateConnectionFault(t.Context(), optionalFault(m.snapshotManagedConnections(account)[0])), "isolateConnectionFault must handle the optional setup's fault")
		require.NoError(t, m.Shutdown(), "Shutdown must not error")
		require.NoError(t, m.Connect(t.Context()), "Connect must not error while an optional setup's retry is not due")
		assert.Empty(t, m.snapshotManagedConnections(account), "Connect should not connect an optional setup before its retry is due")
		assert.Len(t, m.snapshotManagedConnections(orders), 1, "Connect should connect a setup listed after one that it leaves out")
		assert.Len(t, m.readersDone, 2, "Connect should track the reader of each connection")
	})

	t.Run("an optional setup listed after a required one that fails", func(t *testing.T) {
		t.Parallel()
		var m *Manager
		public := lifecycleTestSetup(&m, wsURL, "public", func(context.Context, Connection) error { return errDastardlyReason }, channelGenerator("public"))
		account := lifecycleTestSetup(&m, wsURL, "account", func(context.Context, Connection) error {
			assert.Fail(t, "Connect should not dial an optional setup after a required one has failed")
			return ErrNotConnected
		}, channelGenerator("account"))
		account.Optional = true
		m = newLifecycleTestManager(t, public, account)
		assert.ErrorIs(t, m.Connect(t.Context()), errDastardlyReason, "Connect should return the required setup's error")
	})
}

func TestConnectSetup(t *testing.T) {
	t.Parallel()
	generate := func(err error, channels ...string) func(context.Context) (subscription.List, error) {
		return func(context.Context) (subscription.List, error) { return channelSubscriptions(channels...), err }
	}
	for _, tc := range []struct {
		name string
		// change turns a setup generating two channels into the case's
		change           func(m *Manager, setup *ConnectionSetup)
		refused          bool
		subscriptionErrs []error
		fatalErr         error
		// message is what the error returned names the setup by
		message     string
		dials       int32
		connections int
		subscribed  []string
		// deferred are the channels returned for Connect to subscribe
		deferred subscription.List
	}{
		{name: "subscribes the generated channels on one connection", dials: 1, connections: 1, subscribed: []string{"first", "second"}},
		{
			name:   "subscribes channels past a connection's limit on another connection",
			change: func(_ *Manager, setup *ConnectionSetup) { setup.MaxSubscriptions = 1 },
			dials:  2, connections: 2, subscribed: []string{"first", "second"},
		},
		{
			name:   "leaves a setup generating nothing unconnected",
			change: func(_ *Manager, setup *ConnectionSetup) { setup.GenerateSubscriptions = generate(nil) },
		},
		{
			name: "connects a setup generating nothing whose subscriptions are not required",
			change: func(_ *Manager, setup *ConnectionSetup) {
				setup.GenerateSubscriptions, setup.SubscriptionsNotRequired = generate(nil), true
			},
			dials: 1, connections: 1, deferred: subscription.List{},
		},
		{
			name:   "returns the channels of a setup whose subscriptions are not required",
			change: func(_ *Manager, setup *ConnectionSetup) { setup.SubscriptionsNotRequired = true },
			dials:  1, connections: 1, deferred: channelSubscriptions("first", "second"),
		},
		{
			name: "returns the channels of a partial generation whose subscriptions are not required and reports it",
			change: func(_ *Manager, setup *ConnectionSetup) {
				setup.GenerateSubscriptions, setup.SubscriptionsNotRequired = generate(ErrSubscriptionPartial, "first"), true
			},
			subscriptionErrs: []error{ErrSubscriptionPartial}, message: "[conn:3]", dials: 1, connections: 1, deferred: channelSubscriptions("first"),
		},
		{
			name: "subscribes the channels of an optional setup whose subscriptions are not required",
			change: func(_ *Manager, setup *ConnectionSetup) {
				setup.Optional, setup.SubscriptionsNotRequired = true, true
			},
			dials: 1, connections: 1, subscribed: []string{"first", "second"},
		},
		{
			name: "connects an optional setup generating nothing whose subscriptions are not required",
			change: func(_ *Manager, setup *ConnectionSetup) {
				setup.GenerateSubscriptions, setup.Optional, setup.SubscriptionsNotRequired = generate(nil), true, true
			},
			dials: 1, connections: 1, deferred: subscription.List{},
		},
		{
			name: "connects a setup without a generator whose subscriptions are not required",
			change: func(_ *Manager, setup *ConnectionSetup) {
				setup.GenerateSubscriptions, setup.Subscriber, setup.SubscriptionsNotRequired = nil, nil, true
			},
			dials: 1, connections: 1,
		},
		{
			name: "subscribes the channels of a partial generation and reports it",
			change: func(_ *Manager, setup *ConnectionSetup) {
				setup.GenerateSubscriptions = generate(ErrSubscriptionPartial, "first")
			},
			subscriptionErrs: []error{ErrSubscriptionPartial}, message: "[conn:3]", dials: 1, connections: 1, subscribed: []string{"first"},
		},
		{
			name: "reports a partial generation of nothing",
			change: func(_ *Manager, setup *ConnectionSetup) {
				setup.GenerateSubscriptions = generate(ErrSubscriptionPartial)
			},
			subscriptionErrs: []error{ErrSubscriptionPartial}, message: "[conn:3]",
		},
		{
			name: "keeps the connection of a channel refused and reports it",
			change: func(m *Manager, setup *ConnectionSetup) {
				refuseChannel(m, setup, "second", func() error { return errDastardlyReason })
			},
			subscriptionErrs: []error{errDastardlyReason}, message: "[conn:3]", dials: 1, connections: 1, subscribed: []string{"first"},
		},
		{
			name: "subscribes the channels after one refused and reports every error",
			change: func(m *Manager, setup *ConnectionSetup) {
				setup.GenerateSubscriptions, setup.MaxSubscriptions = generate(ErrSubscriptionPartial, "first", "second", "third"), 1
				refuseChannel(m, setup, "second", func() error { return errDastardlyReason })
			},
			subscriptionErrs: []error{ErrSubscriptionPartial, errDastardlyReason}, message: "[conn:3]", dials: 3, connections: 3, subscribed: []string{"first", "third"},
		},
		{
			name: "subscribes a copy of a channel that is being resubscribed",
			change: func(m *Manager, setup *ConnectionSetup) {
				subs, resubscribing := channelSubscriptions("first", "second"), subscription.NewStore()
				require.NoError(t, resubscribing.Add(subs[0]), "Add must not error")
				m.trackResubscription(new(fakeConnection), resubscribing)
				setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return subs, nil }
			},
			dials: 1, connections: 1, subscribed: []string{"first", "second"},
		},
		{
			name:     "fails without a generator",
			change:   func(_ *Manager, setup *ConnectionSetup) { setup.GenerateSubscriptions = nil },
			fatalErr: errWebsocketSubscriptionsGeneratorUnset, message: "[conn:3]",
		},
		{
			name: "fails when generation fails",
			change: func(_ *Manager, setup *ConnectionSetup) {
				setup.GenerateSubscriptions = generate(errDastardlyReason, "first")
			},
			fatalErr: ErrSubscriptionFailure, message: errDastardlyReason.Error(),
		},
		{
			name: "fails when generation fails before it dials a connection that needs no subscriptions",
			change: func(_ *Manager, setup *ConnectionSetup) {
				setup.GenerateSubscriptions, setup.SubscriptionsNotRequired = generate(errDastardlyReason, "first"), true
			},
			fatalErr: ErrSubscriptionFailure, message: errDastardlyReason.Error(),
		},
		{
			name:     "fails without a connector",
			change:   func(_ *Manager, setup *ConnectionSetup) { setup.Connector = nil },
			fatalErr: errNoConnectFunc, message: "[conn:3]",
		},
		{
			name:     "fails without a handler",
			change:   func(_ *Manager, setup *ConnectionSetup) { setup.Handler = nil },
			fatalErr: errWebsocketDataHandlerUnset, message: "[conn:3]",
		},
		{
			name:     "fails without a subscriber for what it generates",
			change:   func(_ *Manager, setup *ConnectionSetup) { setup.Subscriber = nil },
			fatalErr: errWebsocketSubscriberUnset, message: "[conn:3]",
		},
		{name: "fails when its dial is refused", refused: true, fatalErr: errDastardlyReason, message: "[conn:3]", dials: 1},
		{
			name: "fails when the dial of a setup whose subscriptions are not required is refused",
			change: func(_ *Manager, setup *ConnectionSetup) {
				setup.GenerateSubscriptions, setup.SubscriptionsNotRequired = nil, true
			},
			refused: true, fatalErr: errDastardlyReason, message: "[conn:3]", dials: 1,
		},
		{
			name: "fails when the dial of a setup whose subscriptions are not required is refused and reports its partial generation",
			change: func(_ *Manager, setup *ConnectionSetup) {
				setup.GenerateSubscriptions, setup.SubscriptionsNotRequired = generate(ErrSubscriptionPartial, "first"), true
			},
			refused: true, subscriptionErrs: []error{ErrSubscriptionPartial}, fatalErr: errDastardlyReason, message: "[conn:3]", dials: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleTestServer(t)
			var dials atomic.Int32
			var m *Manager
			m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "feeds", refusingDial(dial, func() bool { dials.Add(1); return tc.refused }), generate(nil, "first", "second")))
			ws := m.connectionManager[0]
			if tc.change != nil {
				tc.change(m, ws.setup)
			}
			m.setState(connectedState) // As the retry of an optional setup finds it, and so the test's end closes what is dialled
			m.m.Lock()
			deferred, subscriptionErr, fatalErr := m.connectSetup(t.Context(), 2, ws)
			m.m.Unlock()
			require.ErrorIs(t, fatalErr, tc.fatalErr, "connectSetup must return a fatal error only when the setup cannot be connected")
			for _, err := range tc.subscriptionErrs {
				require.ErrorIs(t, subscriptionErr, err, "connectSetup must return each subscription error apart from a fatal one")
			}
			if len(tc.subscriptionErrs) == 0 {
				require.NoError(t, subscriptionErr, "connectSetup must return no subscription error when the venue refuses nothing")
			}
			if err := common.AppendError(subscriptionErr, fatalErr); err != nil {
				assert.ErrorContains(t, err, tc.message, "connectSetup should say which connection failed or why")
			}
			assert.Equal(t, tc.dials, dials.Load(), "connectSetup should dial only the connections it needs")
			assert.Len(t, m.snapshotManagedConnections(ws), tc.connections, "connectSetup should leave the connections it made up")
			assert.ElementsMatch(t, subscribedStates(tc.subscribed...), subscriptionStates(ws.subscriptions), "connectSetup should hold the channels subscribed")
			assert.Equal(t, tc.deferred, deferred, "connectSetup should return the channels it leaves to its caller")
			for resubscribing := range m.resubscribing {
				assert.NotSame(t, resubscribing.List()[0], ws.subscriptions.Get(resubscribing.List()[0]), "connectSetup should tell the channels it subscribes from ones being resubscribed")
			}
		})
	}
}

func TestSubscribeGenerated(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// kept is whether the setup has a connection without subscriptions already, and down whether it can't dial another
		kept, down bool
		// limit is how many channels a connection holds, one unless it is set, and inherited whether the manager sets it
		limit     int
		inherited bool
		// channels are those generated, first and second unless they are set
		channels []string
		// tracked are the channels the setup's connections carry without subscribing them, which asking a connection finds
		// one at a time, and trackErr is what asking fails with
		tracked  []string
		trackErr error
		// refused are the venue's answers for the channels it doesn't take
		refused map[string]error
		dials   int
		// held are the channels of each connection
		held             [][]string
		subscriptionErrs []error
		fatalErr         error
	}{
		{name: "a connection for each batch", dials: 2, held: [][]string{{"first"}, {"second"}}},
		{name: "the first batch on a connection without subscriptions", kept: true, dials: 2, held: [][]string{{"first"}, {"second"}}},
		{name: "a batch after one refused", kept: true, refused: map[string]error{"first": errDastardlyReason}, dials: 2, held: [][]string{{}, {"second"}}, subscriptionErrs: []error{ErrSubscriptionFailure, errDastardlyReason}},
		{name: "every batch refused", kept: true, refused: map[string]error{"first": errDastardlyReason, "second": subscription.ErrNotSupported}, dials: 2, held: [][]string{{}, {}}, subscriptionErrs: []error{errDastardlyReason, subscription.ErrNotSupported}},
		{name: "a batch refused for good", kept: true, refused: map[string]error{"first": common.ErrFatal}, dials: 1, held: [][]string{{}}, fatalErr: common.ErrFatal},
		{name: "a further connection refused", kept: true, down: true, dials: 2, held: [][]string{{"first"}}, fatalErr: errDastardlyReason},
		{name: "a batch beside a tracked channel", kept: true, limit: 2, inherited: true, tracked: []string{"first"}, dials: 1, held: [][]string{{"first", "second"}}},
		{name: "a batch with a channel tracked beside another", kept: true, limit: 3, channels: []string{"first", "second", "third"}, tracked: []string{"first", "second"}, dials: 1, held: [][]string{{"first", "second", "third"}}},
		{name: "a batch without room beside a tracked channel", kept: true, limit: 2, channels: []string{"first", "second", "third", "fourth"}, tracked: []string{"first"}, dials: 2, held: [][]string{{"first", "fourth"}, {"second", "third"}}},
		{name: "a batch with a channel tracked on the connection before it", limit: 2, channels: []string{"first", "second", "third", "fourth"}, tracked: []string{"third"}, dials: 2, held: [][]string{{"first", "second", "third"}, {"fourth"}}},
		{name: "a channel that can't be tracked", kept: true, trackErr: errDastardlyReason, dials: 1, held: [][]string{{}}, subscriptionErrs: []error{errDastardlyReason}},
		{name: "a channel that can't be tracked after a batch refused", refused: map[string]error{"first": subscription.ErrNotSupported}, trackErr: errDastardlyReason, dials: 1, held: [][]string{{}}, subscriptionErrs: []error{subscription.ErrNotSupported, errDastardlyReason}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleTestServer(t)
			var dials int
			var m *Manager
			m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "feeds", refusingDial(dial, func() bool { dials++; return tc.down && dials > 1 }), channelGenerator("feeds")))
			ws := m.connectionManager[0]
			ws.setup.MaxSubscriptions = cmp.Or(tc.limit, 1)
			if tc.inherited {
				m.MaxSubscriptionsPerConnection, ws.setup.MaxSubscriptions = ws.setup.MaxSubscriptions, 0
			}
			var sent []string
			subscriber := ws.setup.Subscriber
			ws.setup.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
				sent = append(sent, channelNames(subs)...)
				if err := tc.refused[subs[0].Channel]; err != nil {
					return err
				}
				return subscriber(ctx, conn, subs)
			}
			ws.setup.TrackOnExistingConnection = func(_ context.Context, _ Connection, incoming subscription.List) (remaining, tracked subscription.List, err error) {
				for _, s := range incoming {
					if len(tracked) == 0 && slices.Contains(tc.tracked, s.Channel) {
						tracked = append(tracked, s)
					} else {
						remaining = append(remaining, s)
					}
				}
				return remaining, tracked, tc.trackErr
			}
			m.setState(connectedState) // So the test's end closes what is dialled
			if tc.kept {
				require.NoError(t, m.createConnectAndSubscribe(t.Context(), ws, nil), "createConnectAndSubscribe must not error")
			}
			channels := tc.channels
			if channels == nil {
				channels = []string{"first", "second"}
			}
			subscriptionErr, fatalErr := m.subscribeGenerated(t.Context(), 2, ws, channelSubscriptions(channels...), m.snapshotManagedConnections(ws))
			require.ErrorIs(t, fatalErr, tc.fatalErr, "subscribeGenerated must return a fatal error only when a connection cannot be made")
			for _, err := range tc.subscriptionErrs {
				require.ErrorIs(t, subscriptionErr, err, "subscribeGenerated must return why each channel isn't held")
			}
			if len(tc.subscriptionErrs) == 0 {
				require.NoError(t, subscriptionErr, "subscribeGenerated must not return a subscription error when no channel is refused")
			}
			if err := common.AppendError(subscriptionErr, fatalErr); err != nil {
				assert.ErrorContains(t, err, "[conn:3]", "subscribeGenerated should name the setup that failed")
			}
			assert.Equal(t, tc.held, connectionChannels(m.snapshotManagedConnections(ws)), "subscribeGenerated should put each batch on a connection with room for it")
			assert.Equal(t, tc.dials, dials, "subscribeGenerated should dial only the connections the setup lacks")
			for _, channel := range tc.tracked {
				assert.NotContains(t, sent, channel, "subscribeGenerated should not subscribe a channel tracked on a connection")
			}
		})
	}
}

func TestSubscribeNewConnection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// leftOut is the channel the venue doesn't take, and refusal what it answers for it
		leftOut string
		refusal error
		// recorded are the channels the connection's store holds already
		recorded subscription.List
		held     []string
		errs     []error
	}{
		{name: "every channel taken", held: []string{"first", "second"}},
		{name: "a channel refused", leftOut: "second", refusal: errDastardlyReason, held: []string{"first"}, errs: []error{ErrSubscriptionFailure, errDastardlyReason}},
		{name: "a channel left out without an error", leftOut: "second", held: []string{"first"}, errs: []error{ErrSubscriptionFailure, ErrSubscriptionsNotAdded}},
		{name: "a channel the connection's store holds already", recorded: channelSubscriptions("second"), held: []string{"first", "second"}, errs: []error{ErrSubscriptionFailure, subscription.ErrDuplicate}},
		{name: "a channel refused beside one the connection's store holds already", leftOut: "second", refusal: errDastardlyReason, recorded: channelSubscriptions("first"), held: []string{"first"}, errs: []error{errDastardlyReason, subscription.ErrDuplicate}},
		{name: "a channel left out beside one the connection's store holds already", leftOut: "second", recorded: channelSubscriptions("first"), held: []string{"first"}, errs: []error{ErrSubscriptionsNotAdded, subscription.ErrDuplicate}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, conn := NewManager(), &fakeConnection{subscriptions: subscription.NewStore()}
			ws := &websocket{subscriptions: subscription.NewStore(), setup: new(ConnectionSetup)}
			m.trackConnection(conn, ws)
			for _, s := range tc.recorded {
				require.NoError(t, conn.Subscriptions().Add(s), "Add must not error")
			}
			refuseChannel(m, ws.setup, tc.leftOut, func() error { return tc.refusal })
			err := m.subscribeNewConnection(t.Context(), ws, conn, channelSubscriptions("first", "second"))
			for _, exp := range tc.errs {
				require.ErrorIs(t, err, exp, "subscribeNewConnection must return why a channel isn't held")
			}
			if len(tc.errs) == 0 {
				require.NoError(t, err, "subscribeNewConnection must not error when the venue takes every channel")
			}
			assert.ElementsMatch(t, tc.held, channelNames(ws.subscriptions.List()), "subscribeNewConnection should hold the channels taken")
			assert.ElementsMatch(t, tc.held, channelNames(conn.Subscriptions().List()), "subscribeNewConnection should record the channels taken on the connection")
		})
	}
}

func TestConnectionMonitorRetriesOptionalSetup(t *testing.T) {
	t.Parallel()
	wsURL, dial := lifecycleTestServer(t)
	var accountDials atomic.Int32
	var m *Manager
	account := lifecycleTestSetup(&m, wsURL, "account", refusingDial(dial, func() bool {
		// Only Connect's dial fails, as retries failing under a stalled test would back off past the bound below
		return accountDials.Add(1) == 1
	}), channelGenerator("account"))
	account.Optional = true
	var publicDials atomic.Int32
	m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", func(ctx context.Context, conn Connection) error {
		publicDials.Add(1)
		return dial(ctx, conn)
	}, channelGenerator("public")), account)
	m.connectionMonitorDelay = 10 * time.Millisecond
	m.connectionMonitorRunning.Store(false)
	t.Cleanup(func() {
		m.setEnabled(false)
		assert.Eventually(t, func() bool { return !m.connectionMonitorRunning.Load() }, 5*time.Second, 10*time.Millisecond, "the connection monitor should stop once the manager is disabled")
	})
	public, optional := m.connectionManager[0], m.connectionManager[1]

	require.NoError(t, m.Connect(t.Context()), "Connect must not fail for an optional connection's failure")
	assert.Eventually(t, func() bool {
		m.m.Lock()
		defer m.m.Unlock()
		return optional.retryFailures == 0 && len(m.snapshotManagedConnections(optional)) == 1
	}, 5*time.Second, 10*time.Millisecond, "the connection monitor should connect an optional setup once its retry is due")
	assert.Equal(t, int32(1), publicDials.Load(), "the connection monitor should connect an optional setup without reconnecting the others")
	assert.Len(t, m.snapshotManagedConnections(public), 1, "the connection monitor should leave the other setups' connections up")
}

func TestObserveConnection(t *testing.T) {
	t.Parallel()
	t.Run("isolates the faults of optional and retired connections", func(t *testing.T) {
		t.Parallel()
		m := newOptionalReportManager(t, nil, "account")
		public, optional := m.connectionManager[0], m.connectionManager[1]
		publicConnections := m.snapshotManagedConnections(public)
		accountConnections := m.snapshotManagedConnections(optional)
		require.Len(t, publicConnections, 1, "Connect must connect the required setup")
		require.Len(t, accountConnections, 1, "Connect must connect the optional setup")
		timer := time.NewTimer(time.Hour)
		t.Cleanup(func() { timer.Stop() })
		sendFault := func(conn Connection) {
			t.Helper()
			select {
			case m.ReadMessageErrors <- optionalFault(conn):
			default:
				require.FailNow(t, "ReadMessageErrors must have room for the next fault")
			}
		}

		sendFault(accountConnections[0])
		assert.False(t, m.observeConnection(t.Context(), timer), "observeConnection should keep monitoring")
		assert.Empty(t, m.snapshotManagedConnections(optional), "observeConnection should retire the lost connection of an optional setup")
		assert.Equal(t, 1, optional.retryFailures, "observeConnection should retry an optional setup that lost its connection")
		assert.True(t, m.IsConnected(), "observeConnection should leave the manager connected when an optional connection is lost")
		assert.Equal(t, publicConnections, m.snapshotManagedConnections(public), "observeConnection should leave the other setups' connections up")

		sendFault(accountConnections[0])
		assert.False(t, m.observeConnection(t.Context(), timer), "observeConnection should keep monitoring")
		assert.Equal(t, 1, optional.retryFailures, "observeConnection should ignore the fault of a connection already retired")
		assert.Equal(t, publicConnections, m.snapshotManagedConnections(public), "observeConnection should not reconnect for a connection already retired")

		sendFault(publicConnections[0])
		assert.False(t, m.observeConnection(t.Context(), timer), "observeConnection should keep monitoring")
		assert.True(t, m.IsConnected(), "observeConnection should reconnect when a required connection is lost")
		assert.NotEqual(t, publicConnections, m.snapshotManagedConnections(public), "observeConnection should replace a lost required connection")
	})
}

func TestObserveConnectionReconcilesDroppedFaults(t *testing.T) {
	t.Parallel()
	m := newOptionalReportManager(t, nil, "account")
	public, optional := m.connectionManager[0], m.connectionManager[1]
	publicConnections, accountConnections := m.snapshotManagedConnections(public), m.snapshotManagedConnections(optional)
	require.Len(t, publicConnections, 1, "Connect must connect the required setup")
	require.Len(t, accountConnections, 1, "Connect must connect the optional setup")

	// The lost optional connection's fault fills the fault channel, so the required connection's fault is dropped
	drop(t, accountConnections[0])
	require.Eventually(t, func() bool { return len(m.ReadMessageErrors) == 1 }, 5*time.Second, time.Millisecond, "the lost optional connection must report its fault")
	drop(t, publicConnections[0])
	timer := time.NewTimer(time.Hour)
	t.Cleanup(func() { timer.Stop() })
	assert.False(t, m.observeConnection(t.Context(), timer), "observeConnection should keep monitoring")
	assert.True(t, m.IsConnected(), "observeConnection should reconnect")
	assert.NotEqual(t, publicConnections, m.snapshotManagedConnections(public), "observeConnection should replace a lost required connection whose fault was dropped")
}

// newOptionalReportManager returns a connected manager with a required "public" setup and an optional setup for each
// named, each subscribed to a channel of its name, on a server closing a connection that sends "drop". An optional
// setup's dial fails while down is set for it
func newOptionalReportManager(t *testing.T, down map[string]*atomic.Bool, optional ...string) *Manager {
	t.Helper()
	wsURL, dial := lifecycleDropServer(t)
	var m *Manager
	newSetup := func(name string) *ConnectionSetup {
		return lifecycleTestSetup(&m, wsURL, name, refusingDial(dial, func() bool { failing, ok := down[name]; return ok && failing.Load() }), channelGenerator(name))
	}
	setups := make([]*ConnectionSetup, 0, 1+len(optional))
	setups = append(setups, newSetup("public"))
	for _, name := range optional {
		setup := newSetup(name)
		setup.Optional = true
		setups = append(setups, setup)
	}
	m = newLifecycleTestManager(t, setups...)
	require.NoError(t, m.Connect(t.Context()), "Connect must not error")
	require.Empty(t, drainReports(m), "Connect must report nothing")
	return m
}

// newLostAccountManager returns a connected manager and its optional account setup, lost and retired alone, and drains the
// loss's report. The account's dials fail while refusing is set
func newLostAccountManager(t *testing.T, refusing *atomic.Bool) (*Manager, *websocket) {
	t.Helper()
	m := newOptionalReportManager(t, map[string]*atomic.Bool{"account": refusing}, "account")
	account := m.connectionManager[1]
	require.True(t, m.isolateConnectionFault(t.Context(), optionalFault(m.snapshotManagedConnections(account)[0])), "isolateConnectionFault must handle the optional setup's fault")
	require.Len(t, drainReports(m), 1, "the optional setup must be reported lost")
	return m, account
}

// newAccountManager returns a manager with a required setup and an optional account setup whose subscriptions take a
// connection each. While refusing is set, the account's last dial of an attempt is refused, so an attempt needing two
// connections fails after its first is up
func newAccountManager(t *testing.T, connections int32, refusing *atomic.Bool) (*Manager, *websocket) {
	t.Helper()
	wsURL, dial := lifecycleDropServer(t)
	var m *Manager
	var dials atomic.Int32
	account := lifecycleTestSetup(&m, wsURL, "account", refusingDial(dial, func() bool { return dials.Add(1)%connections == 0 && refusing.Load() }), func(context.Context) (subscription.List, error) {
		return subscription.List{{Channel: "first"}, {Channel: "second"}}[:connections], nil
	})
	account.Optional = true
	account.MaxSubscriptions = 1
	m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", dial, channelGenerator("public")), account)
	return m, m.connectionManager[1]
}

// optionalFault returns the fault a connection reports when it is lost
func optionalFault(conn Connection) error {
	return &connectionFaultError{connection: conn, err: fmt.Errorf("%w: %w", errDastardlyReason, errConnectionFault)}
}

// drop has a lifecycleDropServer close a connection, and waits until the connection is lost
func drop(t *testing.T, conn Connection) {
	t.Helper()
	require.NoError(t, conn.SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("drop")), "SendRawMessage must not error")
	lost, ok := conn.(*connection)
	require.True(t, ok, "the connection must be a *connection")
	require.Eventually(t, func() bool { return !lost.IsConnected() }, 5*time.Second, time.Millisecond, "the connection must be lost")
}

// pauseResubscription starts resubscribing to subscriptions of a connection and returns once they are off the
// connection: before they are requested again or, if recorded, once the setup has them back. The function returned lets
// the resubscription end and returns its error
func pauseResubscription(t *testing.T, m *Manager, conn Connection, recorded bool, subs ...*subscription.Subscription) (resume func() error) {
	t.Helper()
	ws, managed := m.managedWebsocket(conn)
	require.True(t, managed, "the connection must be managed")
	paused, resumed, result := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	pause := func() {
		close(paused)
		<-resumed
	}
	subscribe := ws.setup.Subscriber
	ws.setup.Subscriber = func(ctx context.Context, c Connection, subs subscription.List) error {
		if c != conn {
			return subscribe(ctx, c, subs)
		}
		if !recorded {
			pause()
		}
		if err := c.SendRawMessage(ctx, request.Unset, gws.TextMessage, []byte("subscribe")); err != nil {
			return err
		}
		err := subscribe(ctx, c, subs)
		if recorded {
			pause()
		}
		return err
	}
	go func() { result <- m.ResubscribeFromConnection(t.Context(), conn, subs) }()
	<-paused
	return func() error {
		close(resumed)
		return <-result
	}
}

// retryDue makes an optional setup's retry due, as its delay passing would
func retryDue(m *Manager, ws *websocket) {
	m.m.Lock()
	ws.retryAt = time.Now().Add(-time.Second)
	m.m.Unlock()
}

// retryLater puts an optional setup's retry an hour away, as a retry not yet due, returning the retry time
func retryLater(m *Manager, ws *websocket) time.Time {
	m.m.Lock()
	defer m.m.Unlock()
	ws.retryAt = time.Now().Add(time.Hour)
	return ws.retryAt
}

// subscriptionState is a subscription's key fields, those an ExactKey matches, and its state as recorded
type subscriptionState struct {
	channel, pairs string
	asset          asset.Item
	interval       time.Duration
	levels         int
	state          subscription.State
}

// subscriptionStates records the key fields and states of a store's subscriptions, which later changes to the store or
// its subscriptions leave as recorded
func subscriptionStates(s *subscription.Store) []subscriptionState {
	list := s.List()
	states := make([]subscriptionState, len(list))
	for i, sub := range list {
		states[i] = subscriptionState{
			channel:  sub.Channel,
			pairs:    sub.Pairs.Join(),
			asset:    sub.Asset,
			interval: time.Duration(sub.Interval),
			levels:   sub.Levels,
			state:    sub.State(),
		}
	}
	return states
}

// subscribedStates returns the states of subscribed subscriptions to channels with no other key fields
func subscribedStates(channels ...string) []subscriptionState {
	states := make([]subscriptionState, len(channels))
	for i, channel := range channels {
		states[i] = subscriptionState{channel: channel, state: subscription.SubscribedState}
	}
	return states
}

// channelSubscriptions returns a new subscription to each channel, as a subscription generator does
func channelSubscriptions(channels ...string) subscription.List {
	subs := make(subscription.List, len(channels))
	for i, channel := range channels {
		subs[i] = &subscription.Subscription{Channel: channel}
	}
	return subs
}

// channelNames returns the channel of each subscription
func channelNames(subs subscription.List) []string {
	names := make([]string, len(subs))
	for i, s := range subs {
		names[i] = s.Channel
	}
	return names
}

// connectionChannels returns the channels of each connection's subscriptions, sorted
func connectionChannels(connections []Connection) [][]string {
	names := make([][]string, len(connections))
	for i, conn := range connections {
		names[i] = channelNames(conn.Subscriptions().List())
		slices.Sort(names[i])
	}
	return names
}

// channelGenerator returns a subscription generator for one channel
func channelGenerator(channel string) func(context.Context) (subscription.List, error) {
	return func(context.Context) (subscription.List, error) {
		return subscription.List{{Channel: channel}}, nil
	}
}

// authenticatedOnlyManager holds a manager with an authenticated only "private" setup and a required "public" setup
// sharing its URL, each subscribing a channel of its name, and counts the private setup's dials, authentications,
// subscription generations and subscriber calls
type authenticatedOnlyManager struct {
	m                                               *Manager
	private, public                                 *websocket
	dials, authentications, generations, subscribes atomic.Int32
	// refusing refuses the private setup's dials
	refusing atomic.Bool
	// adding has both setups generate an "added" channel too
	adding atomic.Bool
}

// authenticatedOnlyOptions shapes an authenticatedOnlyManager: optional makes its private setup optional, hookless
// leaves the private setup without an Authenticate hook, and publicFirst registers the public setup first
type authenticatedOnlyOptions struct {
	optional, hookless, publicFirst bool
}

// newAuthenticatedOnlyManager returns an authenticatedOnlyManager shaped by opts. The private setup comes first unless
// publicFirst is set, so that the public setup shows whether skipping it stops the setups after it
func newAuthenticatedOnlyManager(t *testing.T, opts authenticatedOnlyOptions) *authenticatedOnlyManager {
	t.Helper()
	wsURL, dial := lifecycleTestServer(t)
	a := new(authenticatedOnlyManager)
	generate := func(channel string) subscription.List {
		if a.adding.Load() {
			return subscription.List{{Channel: channel}, {Channel: "added"}}
		}
		return subscription.List{{Channel: channel}}
	}
	private := lifecycleTestSetup(&a.m, wsURL, "private", refusingDial(dial, func() bool { a.dials.Add(1); return a.refusing.Load() }), func(context.Context) (subscription.List, error) {
		a.generations.Add(1)
		return generate("private"), nil
	})
	private.Optional, private.AuthenticatedOnly = opts.optional, true
	if !opts.hookless {
		private.Authenticate = func(context.Context, Connection) error {
			a.authentications.Add(1)
			return nil
		}
	}
	subscribe := private.Subscriber
	private.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
		a.subscribes.Add(1)
		return subscribe(ctx, conn, subs)
	}
	public := lifecycleTestSetup(&a.m, wsURL, "public", dial, func(context.Context) (subscription.List, error) {
		return generate("public"), nil
	})
	// An Authenticate hook alone does not make a setup authenticated only
	public.Authenticate = func(context.Context, Connection) error { return nil }
	setups := []*ConnectionSetup{private, public}
	if opts.publicFirst {
		setups = []*ConnectionSetup{public, private}
	}
	a.m = newLifecycleTestManager(t, setups...)
	for _, ws := range a.m.connectionManager {
		if ws.setup.MessageFilter == "private" {
			a.private = ws
		} else {
			a.public = ws
		}
	}
	return a
}

// failPrivate connects the manager with authentication while the private setup's dial is refused, and retries it until
// the optional private setup counts failures, checking each schedules a retry, then lets its dial through and makes
// its retry due, returning the retry time
func (a *authenticatedOnlyManager) failPrivate(t *testing.T, failures int) time.Time {
	t.Helper()
	a.m.SetCanUseAuthenticatedEndpoints(true)
	a.refusing.Store(true)
	require.NoError(t, a.m.Connect(t.Context()), "Connect must not error for an optional setup's failure")
	for i := range failures {
		if i != 0 {
			retryDue(a.m, a.private)
			a.m.retryOptionalSetups(t.Context())
		}
		require.Truef(t, a.private.retryAt.After(time.Now()), "refused dial %d must schedule the private setup's retry", i+1)
	}
	require.Equal(t, failures, int(a.dials.Load()), "Connect and each retry must dial the private setup")
	require.Equal(t, failures, a.private.retryFailures, "each refused dial must count a failure")
	a.refusing.Store(false)
	retryDue(a.m, a.private)
	return a.private.retryAt
}

// authenticatedOnlyCase is a state a call finds an authenticated only setup in, and whether the call comes with
// authentication; a failed setup's retry is due unless it is pending
type authenticatedOnlyCase struct {
	name                                                          string
	optional, failed, pending, connected, hookless, authenticated bool
}

// authenticatedOnlyCases returns the cases to test a call that subscribes setups in
func authenticatedOnlyCases() []authenticatedOnlyCase {
	return []authenticatedOnlyCase{
		{"unconnected setup without authentication", false, false, false, false, false, false},
		{"unconnected setup with authentication", false, false, false, false, false, true},
		{"connected setup without authentication", false, false, false, true, false, false},
		{"connected setup with authentication", false, false, false, true, false, true},
		{"unconnected optional setup without authentication", true, false, false, false, false, false},
		{"unconnected optional setup with authentication", true, false, false, false, false, true},
		{"failed optional setup without authentication", true, true, false, false, false, false},
		{"failed optional setup with authentication", true, true, false, false, false, true},
		{"failed optional setup with a pending retry without authentication", true, true, true, false, false, false},
		{"failed optional setup with a pending retry with authentication", true, true, true, false, false, true},
		{"connected optional setup without authentication", true, false, false, true, false, false},
		{"connected optional setup with authentication", true, false, false, true, false, true},
		{"unconnected setup without an authenticate hook without authentication", false, false, false, false, true, false},
		{"unconnected setup without an authenticate hook with authentication", false, false, false, false, true, true},
	}
}

// start returns a manager whose private setup is in the case's state, and a function that checks that call left that setup
// as it was
func (tc *authenticatedOnlyCase) start(t *testing.T) (a *authenticatedOnlyManager, unchanged func(t *testing.T, call string)) {
	t.Helper()
	a = newAuthenticatedOnlyManager(t, authenticatedOnlyOptions{optional: tc.optional, hookless: tc.hookless})
	var retryAt time.Time
	if tc.failed {
		retryAt = a.failPrivate(t, 2)
		if tc.pending {
			retryAt = retryLater(a.m, a.private)
		}
	} else {
		a.m.SetCanUseAuthenticatedEndpoints(tc.connected)
		require.NoError(t, a.m.Connect(t.Context()), "Connect must not error")
	}
	connections := a.m.snapshotManagedConnections(a.private)
	var connectionStates []subscriptionState
	if tc.connected {
		require.Len(t, connections, 1, "Connect must connect the private setup with authentication")
		connectionStates = subscriptionStates(connections[0].Subscriptions())
	} else {
		require.Empty(t, connections, "the private setup must start without connections")
	}
	dials, generations, subscribes := a.dials.Load(), a.generations.Load(), a.subscribes.Load()
	failures, states := a.private.retryFailures, subscriptionStates(a.private.subscriptions)
	return a, func(t *testing.T, call string) {
		t.Helper()
		assert.Equalf(t, dials, a.dials.Load(), "%s should not dial the authenticated only setup", call)
		assert.Equalf(t, generations, a.generations.Load(), "%s should not generate the authenticated only setup's subscriptions", call)
		assert.Equalf(t, subscribes, a.subscribes.Load(), "%s should not call the authenticated only setup's subscriber", call)
		assert.Truef(t, slices.Equal(connections, a.m.snapshotManagedConnections(a.private)), "%s should leave the authenticated only setup's connections as they are", call)
		assert.ElementsMatchf(t, states, subscriptionStates(a.private.subscriptions), "%s should not change the authenticated only setup's subscriptions", call)
		if tc.connected {
			held, ok := connections[0].(*connection)
			require.True(t, ok, "the private setup's connection must be a *connection")
			assert.Truef(t, held.IsConnected(), "%s should leave the authenticated only setup's connection open", call)
			assert.ElementsMatchf(t, connectionStates, subscriptionStates(connections[0].Subscriptions()), "%s should not change the subscriptions on the authenticated only setup's connection", call)
		}
		assert.Equalf(t, failures, a.private.retryFailures, "%s should keep the authenticated only setup's failures", call)
		assert.Equalf(t, retryAt, a.private.retryAt, "%s should keep the authenticated only setup's retry time", call)
	}
}

// wantAuthentications returns how many times a private setup connected once authenticates
func wantAuthentications(hookless bool) int32 {
	if hookless {
		return 0
	}
	return 1
}

func TestIsolateConnectionFault(t *testing.T) {
	t.Parallel()

	t.Run("reports a faulted optional setup lost with its fault", func(t *testing.T) {
		t.Parallel()
		m := newOptionalReportManager(t, nil, "account")
		public, account := m.connectionManager[0], m.connectionManager[1]
		publicConnections := m.snapshotManagedConnections(public)
		subs := account.subscriptions.List()
		fault := optionalFault(m.snapshotManagedConnections(account)[0])
		require.True(t, m.isolateConnectionFault(t.Context(), fault), "isolateConnectionFault must handle an optional setup's fault")
		exp := []any{ConnectionLost{URL: account.setup.URL, MessageFilter: "account", Subscriptions: subs, Err: fault}}
		assert.Equal(t, exp, drainReports(m), "isolateConnectionFault should report only the optional setup lost, with its fault")
		assert.Empty(t, m.snapshotManagedConnections(account), "isolateConnectionFault should retire the optional setup's connections")
		assert.Equal(t, publicConnections, m.snapshotManagedConnections(public), "isolateConnectionFault should leave the required setup's connections up")
	})

	t.Run("reports a faulted optional setup lost with the subscriptions of each of its connections", func(t *testing.T) {
		t.Parallel()
		m, account := newAccountManager(t, 2, new(atomic.Bool))
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		connections := m.snapshotManagedConnections(account)
		require.Len(t, connections, 2, "Connect must give each of the optional setup's subscriptions a connection")
		subs := account.subscriptions.List()
		require.True(t, m.isolateConnectionFault(t.Context(), optionalFault(connections[0])), "isolateConnectionFault must handle the optional setup's fault")
		reports := drainReports(m)
		require.Len(t, reports, 1, "isolateConnectionFault must report the optional setup lost")
		lost, ok := reports[0].(ConnectionLost)
		require.True(t, ok, "isolateConnectionFault must report a loss")
		assert.ElementsMatch(t, subs, lost.Subscriptions, "the loss should carry the subscriptions of every connection the setup held")
	})

	t.Run("reports a faulted optional setup lost before retiring it runs its disconnect hook", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleDropServer(t)
		var m *Manager
		accountSetup := lifecycleTestSetup(&m, wsURL, "account", dial, channelGenerator("account"))
		accountSetup.Optional = true
		accountSetup.OnDisconnect = func(ctx context.Context, _ Connection) {
			assert.NoError(t, m.DataHandler.Send(ctx, "disconnected"), "the disconnect hook should relay its payload")
		}
		m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", dial, channelGenerator("public")), accountSetup)
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		account := m.connectionManager[1]
		fault := optionalFault(m.snapshotManagedConnections(account)[0])
		require.True(t, m.isolateConnectionFault(t.Context(), fault), "isolateConnectionFault must handle the optional setup's fault")
		reports := drainReports(m)
		require.Len(t, reports, 2, "the loss and the disconnect hook's payload must be relayed")
		assert.IsType(t, ConnectionLost{}, reports[0], "isolateConnectionFault should report the setup lost before its disconnect hook runs")
		assert.Equal(t, "disconnected", reports[1], "the disconnect hook should run as the setup is retired")
	})

	t.Run("reports another lost optional setup lost as not connected", func(t *testing.T) {
		t.Parallel()
		// Each setup takes a turn at the fault, so registration order cannot stand in for the fault's owner
		for _, tc := range []struct{ faulted, dropped string }{{"account", "orders"}, {"orders", "account"}} {
			t.Run(tc.faulted+" faulted, "+tc.dropped+" dropped", func(t *testing.T) {
				t.Parallel()
				m := newOptionalReportManager(t, nil, "account", "orders")
				setups := map[string]*websocket{"account": m.connectionManager[1], "orders": m.connectionManager[2]}
				accountSubs, ordersSubs := setups["account"].subscriptions.List(), setups["orders"].subscriptions.List()
				drop(t, m.snapshotManagedConnections(setups[tc.dropped])[0])
				fault := optionalFault(m.snapshotManagedConnections(setups[tc.faulted])[0])
				require.True(t, m.isolateConnectionFault(t.Context(), fault), "isolateConnectionFault must handle an optional setup's fault")
				reasons := map[string]error{tc.faulted: fault, tc.dropped: ErrNotConnected}
				exp := []any{
					ConnectionLost{URL: setups["account"].setup.URL, MessageFilter: "account", Subscriptions: accountSubs, Err: reasons["account"]},
					ConnectionLost{URL: setups["orders"].setup.URL, MessageFilter: "orders", Subscriptions: ordersSubs, Err: reasons["orders"]},
				}
				assert.Equal(t, exp, drainReports(m), "isolateConnectionFault should report each lost optional setup lost in registration order, the faulted one with its fault")
				assert.Empty(t, m.snapshotManagedConnections(setups[tc.dropped]), "isolateConnectionFault should retire every lost optional setup's connections")
			})
		}
	})

	for name, channels := range map[string][]string{"the last of its two connections": {"second"}, "one of its three connections": {"second", "third"}} {
		t.Run("reports another optional setup lost when "+name+" is lost, as all of them are retired", func(t *testing.T) {
			t.Parallel()
			m := newOptionalReportManager(t, nil, "account", "orders")
			account, orders := m.connectionManager[1], m.connectionManager[2]
			account.setup.MaxSubscriptions = 1
			require.NoError(t, m.SubscribeToSetup(t.Context(), "account", channelSubscriptions(channels...)), "SubscribeToSetup must not error")
			connections := m.snapshotManagedConnections(account)
			require.Len(t, connections, 1+len(channels), "SubscribeToSetup must give the account a connection for each subscription")
			accountSubs, ordersSubs := account.subscriptions.List(), orders.subscriptions.List()
			drop(t, connections[1])
			fault := optionalFault(m.snapshotManagedConnections(orders)[0])
			require.True(t, m.isolateConnectionFault(t.Context(), fault), "isolateConnectionFault must handle an optional setup's fault")
			reports := drainReports(m)
			require.Len(t, reports, 2, "isolateConnectionFault must report both optional setups lost")
			lost, ok := reports[0].(ConnectionLost)
			require.True(t, ok, "isolateConnectionFault must report the account lost first")
			assert.Equal(t, "account", lost.MessageFilter, "isolateConnectionFault should report the account lost though its other connections were still up")
			assert.ErrorIs(t, lost.Err, ErrNotConnected, "the account's loss should carry ErrNotConnected")
			assert.ElementsMatch(t, accountSubs, lost.Subscriptions, "the account's loss should carry the subscriptions of all its connections")
			assert.Equal(t, ConnectionLost{URL: orders.setup.URL, MessageFilter: "orders", Subscriptions: ordersSubs, Err: fault}, reports[1], "isolateConnectionFault should report the orders lost with its fault")
			assert.Empty(t, m.snapshotManagedConnections(account), "isolateConnectionFault should retire all the account's connections")
		})
	}

	t.Run("reports nothing for a retired connection's fault", func(t *testing.T) {
		t.Parallel()
		m := newOptionalReportManager(t, nil, "account")
		fault := optionalFault(m.snapshotManagedConnections(m.connectionManager[1])[0])
		require.True(t, m.isolateConnectionFault(t.Context(), fault), "isolateConnectionFault must handle an optional setup's fault")
		require.Len(t, drainReports(m), 1, "isolateConnectionFault must report the optional setup lost")
		assert.True(t, m.isolateConnectionFault(t.Context(), fault), "isolateConnectionFault should handle a retired connection's fault")
		assert.Empty(t, drainReports(m), "isolateConnectionFault should report nothing for a retired connection's fault")
		// As when the channel, which holds one fault, holds this one and drops a required setup's own
		drop(t, m.snapshotManagedConnections(m.connectionManager[0])[0])
		assert.False(t, m.isolateConnectionFault(t.Context(), fault), "isolateConnectionFault should leave a retired connection's fault to the reconnection when a required setup is lost")
	})

	t.Run("reports another lost optional setup lost as not connected for a retired connection's fault", func(t *testing.T) {
		t.Parallel()
		m := newOptionalReportManager(t, nil, "account", "orders")
		account, orders := m.connectionManager[1], m.connectionManager[2]
		fault := optionalFault(m.snapshotManagedConnections(orders)[0])
		require.True(t, m.isolateConnectionFault(t.Context(), fault), "isolateConnectionFault must handle an optional setup's fault")
		require.Len(t, drainReports(m), 1, "isolateConnectionFault must report the orders lost")
		accountSubs := account.subscriptions.List()
		// The account's own fault is dropped while the retired orders connection's fault holds the channel
		drop(t, m.snapshotManagedConnections(account)[0])
		require.True(t, m.isolateConnectionFault(t.Context(), fault), "isolateConnectionFault must handle a retired connection's fault")
		exp := []any{ConnectionLost{URL: account.setup.URL, MessageFilter: "account", Subscriptions: accountSubs, Err: ErrNotConnected}}
		assert.Equal(t, exp, drainReports(m), "isolateConnectionFault should report another lost optional setup lost for a retired connection's fault")
		assert.Empty(t, m.snapshotManagedConnections(account), "isolateConnectionFault should retire the lost optional setup's connections")
	})

	t.Run("leaves a required setup's fault to the reconnection, reporting nothing", func(t *testing.T) {
		t.Parallel()
		m := newOptionalReportManager(t, nil, "account")
		assert.False(t, m.isolateConnectionFault(t.Context(), optionalFault(m.snapshotManagedConnections(m.connectionManager[0])[0])), "isolateConnectionFault should leave a required setup's fault to the reconnection")
		assert.Empty(t, drainReports(m), "isolateConnectionFault should leave a required setup's report to the reconnection")
	})

	for _, tc := range []struct {
		name     string
		optional []string
		lost     int
		channels []string
	}{
		{"a required setup", []string{"account"}, 0, nil},
		{"one of a required setup's connections", []string{"account"}, 0, []string{"second", "third"}},
		{"one of a later required setup's connections", []string{"account", "orders"}, 2, []string{"second", "third"}},
	} {
		t.Run("leaves an optional setup's fault to the reconnection while "+tc.name+" is lost, reporting nothing", func(t *testing.T) {
			t.Parallel()
			m := newOptionalReportManager(t, nil, tc.optional...)
			lost, account := m.connectionManager[tc.lost], m.connectionManager[1]
			lost.setup.Optional, lost.setup.MaxSubscriptions = false, min(1, len(tc.channels))
			require.NoError(t, m.SubscribeToSetup(t.Context(), lost.setup.MessageFilter, channelSubscriptions(tc.channels...)), "SubscribeToSetup must not error")
			connections := m.snapshotManagedConnections(lost)
			require.Len(t, connections, 1+len(tc.channels), "SubscribeToSetup must give the setup a connection for each subscription")
			drop(t, connections[len(connections)/2])
			assert.False(t, m.isolateConnectionFault(t.Context(), optionalFault(m.snapshotManagedConnections(account)[0])), "isolateConnectionFault should leave the fault to the reconnection when a required setup is lost")
			assert.Empty(t, drainReports(m), "isolateConnectionFault should leave the reports to the reconnection")
			assert.Len(t, m.snapshotManagedConnections(account), 1, "isolateConnectionFault should leave the optional setup to the reconnection")
		})
	}

	t.Run("leaves to the reconnection a required setup lost while an optional one is retired", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleTestServer(t)
		var m *Manager
		var public Connection
		account := lifecycleTestSetup(&m, wsURL, "account", dial, channelGenerator("account"))
		account.Optional = true
		account.OnDisconnect = func(context.Context, Connection) { assert.NoError(t, public.Shutdown(), "Shutdown should not error") }
		m = newLifecycleTestManager(t, account, lifecycleTestSetup(&m, wsURL, "public", dial, channelGenerator("public")))
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		connections := m.snapshotManagedConnections(m.connectionManager[1])
		public = connections[0]
		m.isolateConnectionFault(t.Context(), optionalFault(m.snapshotManagedConnections(m.connectionManager[0])[0]))
		assert.Equal(t, connections, m.snapshotManagedConnections(m.connectionManager[1]), "isolateConnectionFault should leave the required setup's connection for the reconnection to find lost")
	})

	t.Run("leaves the fault to the reconnection without multi-connection management", func(t *testing.T) {
		t.Parallel()
		assert.False(t, NewManager().isolateConnectionFault(t.Context(), optionalFault(&connection{})), "isolateConnectionFault should leave a single connection's fault to the reconnection")
	})
}

func TestRetryOptionalSetups(t *testing.T) {
	t.Parallel()
	// refusals are how an optional setup's attempt fails: at its only dial, or after its first connection is up
	refusals := []struct {
		name        string
		connections int32
	}{{"refused at its dial", 1}, {"refused after its first connection", 2}}

	t.Run("reports an optional setup restored once its retry connects it, timed from its loss", func(t *testing.T) {
		t.Parallel()
		for _, origin := range []struct {
			name string
			lose func(t *testing.T, m *Manager, accountDown *atomic.Bool)
		}{
			{"lost alone", func(t *testing.T, m *Manager, _ *atomic.Bool) {
				t.Helper()
				require.True(t, m.isolateConnectionFault(t.Context(), optionalFault(m.snapshotManagedConnections(m.connectionManager[1])[0])), "isolateConnectionFault must handle the optional setup's fault")
				require.Len(t, drainReports(m), 1, "the optional setup must be reported lost")
			}},
			{"lost in an outage", func(t *testing.T, m *Manager, accountDown *atomic.Bool) {
				t.Helper()
				require.NoError(t, m.shutdownLost(t.Context(), errDastardlyReason), "shutdownLost must not error")
				require.Len(t, drainReports(m), 2, "every setup must be reported lost")
				accountDown.Store(true)
				require.NoError(t, m.Connect(t.Context()), "Connect must not error for an optional setup's failure")
				require.Equal(t, []any{"public"}, restoredFilters(t, m), "Connect must report only the required setup restored")
				accountDown.Store(false)
			}},
		} {
			t.Run(origin.name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					accountDown := new(atomic.Bool)
					m := newOptionalReportManager(t, map[string]*atomic.Bool{"account": accountDown}, "account")
					account := m.connectionManager[1]
					origin.lose(t, m, accountDown)
					time.Sleep(30 * time.Second)
					retryDue(m, account)
					m.retryOptionalSetups(t.Context())
					require.Len(t, m.snapshotManagedConnections(account), 1, "retryOptionalSetups must connect the optional setup")
					exp := []any{ConnectionRestored{URL: account.setup.URL, MessageFilter: "account", Subscriptions: account.subscriptions.List(), Downtime: 30 * time.Second}}
					assert.Equal(t, exp, drainReports(m), "retryOptionalSetups should report the optional setup restored, timed from its loss")
				})
			})
		}
	})

	t.Run("reports an optional setup restored once its retry connects it, though subscriptions fail", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name          string
			generated     subscription.List
			generationErr error // what generating the subscriptions returns with them
			accepted      int
		}{
			{"one of its subscriptions refused", subscription.List{{Channel: "account"}, {Channel: "refused"}}, nil, 1},
			{"every subscription refused", subscription.List{{Channel: "refused"}}, nil, 0},
			{"some of its subscriptions not generated", subscription.List{{Channel: "account"}}, fmt.Errorf("%w: %w", ErrSubscriptionPartial, errDastardlyReason), 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				m, account := newLostAccountManager(t, new(atomic.Bool))
				account.setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) {
					return tc.generated.Clone(), tc.generationErr
				}
				refuseChannel(m, account.setup, "refused", func() error { return errDastardlyReason })
				retryDue(m, account)
				m.retryOptionalSetups(t.Context())
				require.Len(t, m.snapshotManagedConnections(account), 1, "retryOptionalSetups must connect the optional setup")
				require.Equal(t, tc.accepted, account.subscriptions.Len(), "retryOptionalSetups must keep the subscriptions accepted")
				assert.Equal(t, account.subscriptions.List(), requireAccountRestored(t, m).Subscriptions, "the restore should carry the subscriptions accepted")
			})
		}
	})

	t.Run("reports each optional setup restored as its retry connects it", func(t *testing.T) {
		t.Parallel()
		m := newOptionalReportManager(t, nil, "account", "orders")
		account, orders := m.connectionManager[1], m.connectionManager[2]
		for _, ws := range []*websocket{account, orders} {
			require.True(t, m.isolateConnectionFault(t.Context(), optionalFault(m.snapshotManagedConnections(ws)[0])), "isolateConnectionFault must handle each optional setup's fault")
			retryDue(m, ws)
		}
		require.Len(t, drainReports(m), 2, "each optional setup must be reported lost")
		var beforeOrders []any
		subscribe := orders.setup.Subscriber
		orders.setup.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
			beforeOrders = restoredFilters(t, m)
			return subscribe(ctx, conn, subs)
		}
		m.retryOptionalSetups(t.Context())
		require.Len(t, m.snapshotManagedConnections(orders), 1, "retryOptionalSetups must connect each optional setup")
		assert.Equal(t, []any{"account"}, beforeOrders, "retryOptionalSetups should report the account restored before it retries the orders")
		assert.Equal(t, []any{"orders"}, restoredFilters(t, m), "retryOptionalSetups should report the orders restored once its retry connects it")
	})

	for name, due := range map[string]bool{"fails again": true, "is not due": false} {
		t.Run("connects an optional setup listed after one that "+name, func(t *testing.T) {
			t.Parallel()
			accountDown := new(atomic.Bool)
			m := newOptionalReportManager(t, map[string]*atomic.Bool{"account": accountDown}, "account", "orders")
			account, orders := m.connectionManager[1], m.connectionManager[2]
			for _, ws := range []*websocket{account, orders} {
				require.True(t, m.isolateConnectionFault(t.Context(), optionalFault(m.snapshotManagedConnections(ws)[0])), "isolateConnectionFault must handle each optional setup's fault")
				if ws == orders || due {
					retryDue(m, ws)
				}
			}
			// A setup that is not due could connect, so it stays down only if it is not tried
			accountDown.Store(due)
			m.retryOptionalSetups(t.Context())
			assert.Emptyf(t, m.snapshotManagedConnections(account), "retryOptionalSetups should not connect an optional setup that %s", name)
			assert.Truef(t, account.retryAt.After(time.Now()), "retryOptionalSetups should leave a wait before the next retry of an optional setup that %s", name)
			assert.Lenf(t, m.snapshotManagedConnections(orders), 1, "retryOptionalSetups should connect an optional setup listed after one that %s", name)
		})
	}

	for name, stop := range map[string]func(*Manager) error{"disabled": (*Manager).Disable, "shut down": (*Manager).Shutdown} {
		t.Run("retries nothing once the manager is "+name, func(t *testing.T) {
			t.Parallel()
			m, account := newLostAccountManager(t, new(atomic.Bool))
			retryDue(m, account)
			require.NoErrorf(t, stop(m), "the manager must be %s", name)
			m.retryOptionalSetups(t.Context())
			assert.Emptyf(t, m.snapshotManagedConnections(account), "retryOptionalSetups should connect nothing for a manager that is %s", name)
		})
	}

	t.Run("reports nothing for an optional setup that has not connected before", func(t *testing.T) {
		t.Parallel()
		for _, refusal := range refusals {
			t.Run(refusal.name, func(t *testing.T) {
				t.Parallel()
				refusing := new(atomic.Bool)
				refusing.Store(true)
				m, account := newAccountManager(t, refusal.connections, refusing)
				require.NoError(t, m.Connect(t.Context()), "Connect must not error for an optional setup's failure")
				require.Empty(t, m.snapshotManagedConnections(account), "Connect must leave the optional setup without connections")
				assert.Empty(t, drainReports(m), "Connect should report nothing for an optional setup it could not connect")
				refusing.Store(false)
				retryDue(m, account)
				m.retryOptionalSetups(t.Context())
				require.Len(t, m.snapshotManagedConnections(account), int(refusal.connections), "retryOptionalSetups must connect the optional setup")
				assert.Empty(t, drainReports(m), "retryOptionalSetups should not report a setup restored that was never reported lost")
			})
		}
	})

	t.Run("reports nothing for an optional setup whose retry generates no subscriptions, then the restore once a subscription connects it", func(t *testing.T) {
		t.Parallel()
		m, account := newLostAccountManager(t, new(atomic.Bool))
		account.setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return nil, nil }
		retryDue(m, account)
		m.retryOptionalSetups(t.Context())
		require.Empty(t, m.snapshotManagedConnections(account), "retryOptionalSetups must dial nothing for a setup generating no subscriptions")
		assert.Empty(t, drainReports(m), "retryOptionalSetups should not report a setup restored that it left without connections")
		require.NoError(t, m.SubscribeToSetup(t.Context(), "account", subscription.List{{Channel: "runtime"}}), "SubscribeToSetup must not error")
		require.Len(t, m.snapshotManagedConnections(account), 1, "SubscribeToSetup must connect the optional setup")
		assert.Equal(t, []any{"account"}, restoredFilters(t, m), "SubscribeToSetup should report the optional setup restored once it connects it")
	})

	t.Run("reports nothing when a retry fails, then the restore timed from the loss", func(t *testing.T) {
		t.Parallel()
		for _, refusal := range refusals {
			t.Run(refusal.name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					refusing := new(atomic.Bool)
					m, account := newAccountManager(t, refusal.connections, refusing)
					require.NoError(t, m.Connect(t.Context()), "Connect must not error")
					require.Empty(t, drainReports(m), "Connect must report nothing")
					require.True(t, m.isolateConnectionFault(t.Context(), optionalFault(m.snapshotManagedConnections(account)[0])), "isolateConnectionFault must handle the optional setup's fault")
					require.Len(t, drainReports(m), 1, "the optional setup must be reported lost")
					refusing.Store(true)
					time.Sleep(10 * time.Second)
					retryDue(m, account)
					m.retryOptionalSetups(t.Context())
					require.Equal(t, 2, account.retryFailures, "the retry must fail")
					assert.Empty(t, drainReports(m), "a failed retry should report nothing")
					refusing.Store(false)
					time.Sleep(20 * time.Second)
					retryDue(m, account)
					m.retryOptionalSetups(t.Context())
					require.Len(t, m.snapshotManagedConnections(account), int(refusal.connections), "retryOptionalSetups must connect the optional setup")
					restored := requireAccountRestored(t, m)
					assert.Equal(t, 30*time.Second, restored.Downtime, "retryOptionalSetups should report the restore timed from the loss")
					assert.ElementsMatch(t, account.subscriptions.List(), restored.Subscriptions, "the restore should carry the setup's subscriptions")
				})
			})
		}
	})

	t.Run("retries an authenticated only setup only while authenticated endpoints can be used", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name                             string
			failures                         int
			pending, hookless, authenticated bool
		}{
			{"one failure without authentication", 1, false, false, false},
			{"one failure with authentication", 1, false, false, true},
			{"two failures without authentication", 2, false, false, false},
			{"two failures with authentication", 2, false, false, true},
			{"pending retry without authentication", 1, true, false, false},
			{"pending retry with authentication", 1, true, false, true},
			{"one failure without an authenticate hook without authentication", 1, false, true, false},
			{"one failure without an authenticate hook with authentication", 1, false, true, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				a := newAuthenticatedOnlyManager(t, authenticatedOnlyOptions{optional: true, hookless: tc.hookless})
				retryAt := a.failPrivate(t, tc.failures)
				if tc.pending {
					retryAt = retryLater(a.m, a.private)
				}
				dials, generations := a.dials.Load(), a.generations.Load()
				a.m.SetCanUseAuthenticatedEndpoints(tc.authenticated)
				a.m.retryOptionalSetups(t.Context())
				conn, err := a.m.GetConnection("private")
				if !tc.authenticated || tc.pending {
					assert.Equal(t, dials, a.dials.Load(), "retryOptionalSetups should not dial an authenticated only setup without authentication or before its retry is due")
					assert.Equal(t, generations, a.generations.Load(), "retryOptionalSetups should not generate an authenticated only setup's subscriptions without authentication or before its retry is due")
					assert.ErrorIs(t, err, ErrNotConnected, "GetConnection should find no connection for the authenticated only setup")
					assert.Zero(t, a.private.subscriptions.Len(), "retryOptionalSetups should not subscribe an authenticated only setup without authentication or before its retry is due")
					assert.Equal(t, tc.failures, a.private.retryFailures, "retryOptionalSetups should keep an authenticated only setup's failures")
					assert.Equal(t, retryAt, a.private.retryAt, "retryOptionalSetups should keep an authenticated only setup's retry time")
					return
				}
				assert.Equal(t, dials+1, a.dials.Load(), "retryOptionalSetups should dial a due authenticated only setup with authentication")
				require.NoError(t, err, "GetConnection must find the authenticated only setup's connection")
				assert.Equal(t, wantAuthentications(tc.hookless), a.authentications.Load(), "retryOptionalSetups should authenticate the authenticated only setup's connection through its hook")
				assert.ElementsMatch(t, subscribedStates("private"), subscriptionStates(a.private.subscriptions), "retryOptionalSetups should subscribe the authenticated only setup")
				assert.ElementsMatch(t, subscribedStates("private"), subscriptionStates(conn.Subscriptions()), "retryOptionalSetups should hold the authenticated only setup's subscription on its connection")
				assert.Zero(t, a.private.retryFailures, "retryOptionalSetups should clear an authenticated only setup's failures once it connects")
			})
		}
	})

	t.Run("retries an authenticated only setup by authentication when its turn comes", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name          string
			before, after bool
		}{
			{"authentication lost while retrying an earlier setup", true, false},
			{"authentication gained while retrying an earlier setup", false, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				wsURL, dial := lifecycleTestServer(t)
				var m *Manager
				var refusing atomic.Bool
				var dials, authentications atomic.Int32
				earlier := lifecycleTestSetup(&m, wsURL, "earlier", func(ctx context.Context, conn Connection) error {
					if refusing.Load() {
						return errDastardlyReason
					}
					err := dial(ctx, conn)
					m.SetCanUseAuthenticatedEndpoints(tc.after)
					return err
				}, channelGenerator("earlier"))
				earlier.Optional = true
				private := lifecycleTestSetup(&m, wsURL, "private", refusingDial(dial, func() bool { dials.Add(1); return refusing.Load() }), channelGenerator("private"))
				private.Optional, private.AuthenticatedOnly = true, true
				private.Authenticate = func(context.Context, Connection) error {
					authentications.Add(1)
					return nil
				}
				m = newLifecycleTestManager(t, earlier, private, lifecycleTestSetup(&m, wsURL, "public", dial, channelGenerator("public")))
				m.SetCanUseAuthenticatedEndpoints(true)
				refusing.Store(true)
				require.NoError(t, m.Connect(t.Context()), "Connect must not error for optional setups' failures")
				refusing.Store(false)
				for _, ws := range m.connectionManager[:2] {
					require.Equalf(t, 1, ws.retryFailures, "Connect must count a failure for optional setup %v", ws.setup.MessageFilter)
					retryDue(m, ws)
				}
				m.SetCanUseAuthenticatedEndpoints(tc.before)
				m.retryOptionalSetups(t.Context())
				require.Len(t, m.snapshotManagedConnections(m.connectionManager[0]), 1, "retryOptionalSetups must retry the earlier optional setup")
				if !tc.after {
					assert.Equal(t, int32(1), dials.Load(), "retryOptionalSetups should not dial an authenticated only setup once authenticated endpoints cannot be used")
					assert.Equal(t, 1, m.connectionManager[1].retryFailures, "retryOptionalSetups should keep the authenticated only setup's failure")
					return
				}
				assert.Equal(t, int32(2), dials.Load(), "retryOptionalSetups should dial an authenticated only setup once authenticated endpoints can be used")
				assert.Equal(t, int32(1), authentications.Load(), "retryOptionalSetups should authenticate the authenticated only setup's connection")
			})
		}
	})

	t.Run("retries the optional setups after an authenticated only setup it skips", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleTestServer(t)
		var m *Manager
		var refusing atomic.Bool
		connector := refusingDial(dial, refusing.Load)
		private := lifecycleTestSetup(&m, wsURL, "private", connector, channelGenerator("private"))
		private.Optional, private.AuthenticatedOnly = true, true
		account := lifecycleTestSetup(&m, wsURL, "account", connector, channelGenerator("account"))
		account.Optional = true
		m = newLifecycleTestManager(t, private, account, lifecycleTestSetup(&m, wsURL, "public", dial, channelGenerator("public")))
		m.SetCanUseAuthenticatedEndpoints(true)
		refusing.Store(true)
		require.NoError(t, m.Connect(t.Context()), "Connect must not error for optional setups' failures")
		refusing.Store(false)
		for _, ws := range m.connectionManager[:2] {
			require.Equalf(t, 1, ws.retryFailures, "Connect must count a failure for optional setup %v", ws.setup.MessageFilter)
			retryDue(m, ws)
		}
		m.SetCanUseAuthenticatedEndpoints(false)
		m.retryOptionalSetups(t.Context())
		assert.Empty(t, m.snapshotManagedConnections(m.connectionManager[0]), "retryOptionalSetups should skip the authenticated only setup without authentication")
		assert.Len(t, m.snapshotManagedConnections(m.connectionManager[1]), 1, "retryOptionalSetups should retry the optional setup after the one it skips")
	})
}

// refuseChannel has a setup's subscriptions to channel fail with what refuse returns, as a venue refusing them would,
// and accepts the others
func refuseChannel(m *Manager, setup *ConnectionSetup, channel string, refuse func() error) {
	setup.Subscriber = func(_ context.Context, conn Connection, subs subscription.List) error {
		var err error
		for _, s := range subs {
			if s.Channel == channel {
				err = common.AppendError(err, refuse())
				continue
			}
			err = common.AppendError(err, m.AddSuccessfulSubscriptions(conn, s))
		}
		return err
	}
}

func TestConnectOptionalSetupRetiresConnections(t *testing.T) {
	t.Parallel()
	// An immediate hook shows the connection unregistered once Connect returns, and a slow one that Connect waits for it
	for _, hookDelay := range []time.Duration{0, 20 * time.Millisecond} {
		t.Run(hookDelay.String(), func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleTestServer(t)
			disconnected := make(chan Connection, 1)
			var m *Manager
			account := lifecycleTestSetup(&m, wsURL, "account", dial, channelGenerator("account"))
			account.Optional = true
			account.Authenticate = func(context.Context, Connection) error { return errDastardlyReason }
			account.OnDisconnect = func(_ context.Context, conn Connection) {
				time.Sleep(hookDelay)
				disconnected <- conn
			}
			m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", dial, channelGenerator("public")), account)
			m.SetCanUseAuthenticatedEndpoints(true)

			type connected struct {
				err          error
				account      []Connection
				disconnected bool
				registered   int
			}
			got := lifecycleWithin(t, "Connect", func() connected {
				got := connected{err: m.Connect(t.Context()), account: m.snapshotManagedConnections(m.connectionManager[1])}
				select {
				case <-disconnected:
					got.disconnected = true
				default:
				}
				m.connectionManagerMu.RLock()
				got.registered = len(m.connections)
				m.connectionManagerMu.RUnlock()
				return got
			})
			require.NoError(t, got.err, "Connect must not fail for an optional connection's failure")
			assert.Empty(t, got.account, "Connect should close the connection of an optional setup that failed after dialling")
			assert.True(t, got.disconnected, "Connect should wait for the reader of an optional setup's closed connection")
			assert.Equal(t, 1, got.registered, "Connect should unregister the closed connection of an optional setup")
		})
	}
}

func TestConnectRequiredSetupFailureWaitsForReaders(t *testing.T) {
	t.Parallel()
	wsURL, dial := lifecycleTestServer(t)
	var disconnected atomic.Int32
	var m *Manager
	first := lifecycleTestSetup(&m, wsURL, "first", dial, channelGenerator("first"))
	first.OnDisconnect = func(context.Context, Connection) {
		time.Sleep(20 * time.Millisecond) // A reader still handling its connection's end when the connect fails
		disconnected.Add(1)
	}
	m = newLifecycleTestManager(t, first, lifecycleTestSetup(&m, wsURL, "second", func(context.Context, Connection) error {
		return errDastardlyReason
	}, channelGenerator("second")))

	type connected struct {
		err          error
		connected    bool
		connections  []Connection
		disconnected int32
		renewed      bool
	}
	got := lifecycleWithin(t, "Connect", func() connected {
		err := m.Connect(t.Context())
		got := connected{err: err, connected: m.IsConnected(), connections: m.snapshotManagedConnections(m.connectionManager[0]), disconnected: disconnected.Load(), renewed: true}
		select {
		case <-m.ShutdownC:
			got.renewed = false
		default:
		}
		return got
	})
	require.ErrorIs(t, got.err, errDastardlyReason, "Connect must return the required connection's failure")
	require.ErrorIs(t, got.err, common.ErrFatal, "Connect must report the failure as fatal")
	assert.False(t, got.connected, "Connect should not leave the manager connected")
	assert.Empty(t, got.connections, "Connect should close the connections it made")
	assert.Equal(t, int32(1), got.disconnected, "Connect should return only once the closed connection's reader has stopped")
	assert.True(t, got.renewed, "Connect should renew the shutdown channel after closing its connections")
}

func TestOnDisconnect(t *testing.T) {
	t.Parallel()
	wsURL, dial := lifecycleDropServer(t)
	disconnected := make(chan Connection, 2)
	var m *Manager
	setup := lifecycleTestSetup(&m, wsURL, "only", dial, channelGenerator("only"))
	var overflow atomic.Bool
	t.Cleanup(func() { assert.False(t, overflow.Load(), "OnDisconnect should be called once for each connection") })
	setup.OnDisconnect = func(_ context.Context, conn Connection) {
		select {
		case disconnected <- conn:
		default:
			overflow.Store(true)
		}
	}
	m = newLifecycleTestManager(t, setup)
	connect := func() Connection {
		t.Helper()
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		connections := m.snapshotManagedConnections(m.connectionManager[0])
		require.Len(t, connections, 1, "Connect must make one connection")
		return connections[0]
	}

	conn := connect()
	require.NoError(t, conn.Shutdown(), "Shutdown must not error")
	disconnection := receiveWithin(t, disconnected, "OnDisconnect must be called when a connection's reader stops")
	assert.Equal(t, conn, disconnection, "OnDisconnect should be called with the closed connection")

	require.NoError(t, m.Shutdown(), "Shutdown must not error")
	conn = connect()
	drop(t, conn)
	disconnection = receiveWithin(t, disconnected, "OnDisconnect must be called when the venue drops a connection")
	assert.Equal(t, conn, disconnection, "OnDisconnect should be called with the dropped connection")

	require.NoError(t, m.Shutdown(), "Shutdown must not error")
	conn = connect()
	disconnection = nil
	err := lifecycleWithin(t, "Shutdown", func() error {
		err := m.Shutdown()
		select {
		case disconnection = <-disconnected:
		default:
		}
		return err
	})
	require.NoError(t, err, "Shutdown must not error")
	assert.Equal(t, conn, disconnection, "OnDisconnect should be called with the shut down connection before Shutdown returns")
	assert.Empty(t, disconnected, "OnDisconnect should be called once for each connection")

	t.Run("sees the retired connection still registered", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleTestServer(t)
		var generated subscription.List
		type hookState struct {
			managed bool
			held    int
		}
		states := make(chan hookState, 4)
		var m *Manager
		setup := lifecycleTestSetup(&m, wsURL, "feeds", dial, func(context.Context) (subscription.List, error) { return generated.Clone(), nil })
		setup.OnDisconnect = func(_ context.Context, conn Connection) {
			time.Sleep(20 * time.Millisecond) // A hook still running when the reader would otherwise report it has stopped
			_, managed := m.managedWebsocket(conn)
			states <- hookState{managed: managed, held: len(m.GetSubscriptions())}
		}
		m = newLifecycleTestManager(t, setup)

		generated = subscription.List{{Channel: "one"}}
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		type shutDown struct {
			err   error
			state *hookState
			held  int
		}
		closed := lifecycleWithin(t, "Shutdown", func() shutDown {
			got := shutDown{err: m.Shutdown()}
			select {
			case state := <-states:
				got.state = &state
			default:
			}
			got.held = len(m.GetSubscriptions())
			return got
		})
		require.NoError(t, closed.err, "Shutdown must not error")
		require.NotNil(t, closed.state, "OnDisconnect must be called before Shutdown returns")
		assert.True(t, closed.state.managed, "Shutdown should keep a connection registered until its disconnect hook finishes")
		assert.Equal(t, 1, closed.state.held, "Shutdown should keep the subscriptions until the disconnect hook finishes")
		assert.Zero(t, closed.held, "Shutdown should clear the subscriptions once the readers finish")

		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		generated = nil
		type flushed struct {
			err         error
			state       *hookState
			connections []Connection
			readers     int
		}
		got := lifecycleWithin(t, "FlushChannels", func() flushed {
			got := flushed{err: m.FlushChannels(t.Context())}
			select {
			case state := <-states:
				got.state = &state
			default:
			}
			got.connections = m.snapshotManagedConnections(m.connectionManager[0])
			m.connectionManagerMu.RLock()
			got.readers = len(m.readersDone)
			m.connectionManagerMu.RUnlock()
			return got
		})
		require.NoError(t, got.err, "FlushChannels must not error")
		require.NotNil(t, got.state, "FlushChannels must wait for the disconnect hook of a connection it closes")
		assert.True(t, got.state.managed, "FlushChannels should keep an idle connection registered until its disconnect hook finishes")
		assert.Empty(t, got.connections, "FlushChannels should close a connection left without subscriptions")
		assert.Zero(t, got.readers, "FlushChannels should forget a retired connection's reader")
	})
}

// scriptedConnection serves its messages to a reader, then reads as closed
type scriptedConnection struct {
	Connection
	messages []string
}

func (s *scriptedConnection) GetURL() string {
	return "wss://scripted"
}

func (s *scriptedConnection) ReadMessage() Response {
	if len(s.messages) == 0 {
		return Response{}
	}
	message := s.messages[0]
	s.messages = s.messages[1:]
	return Response{Raw: []byte(message)}
}

// isClosed reports whether a channel nothing is sent on has been closed
func isClosed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

func TestManagedReader(t *testing.T) {
	t.Parallel()
	for _, hooked := range []bool{false, true} {
		t.Run("with a disconnect hook "+strconv.FormatBool(hooked), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m := NewManager()
				conn := &scriptedConnection{messages: []string{"first", "last"}}
				var handled []string
				var disconnected []Connection
				setup := &ConnectionSetup{Handler: func(ctx context.Context, _ Connection, message []byte) error {
					assert.Same(t, t.Context(), ctx, "managedReader should hand the setup's handler its context")
					handled = append(handled, string(message))
					return nil
				}}
				hookReturns := make(chan struct{})
				if hooked {
					setup.OnDisconnect = func(ctx context.Context, conn Connection) {
						assert.Same(t, t.Context(), ctx, "managedReader should call the disconnect hook with its context")
						disconnected = append(disconnected, conn)
						<-hookReturns
					}
				}
				done, released := make(chan struct{}), make(chan struct{})
				m.Wg.Add(1)
				go m.managedReader(t.Context(), conn, setup, done)
				go func() {
					m.Wg.Wait()
					close(released)
				}()
				synctest.Wait()
				assert.Equal(t, []string{"first", "last"}, handled, "managedReader should hand the setup's handler each message until the connection closes")
				if hooked {
					require.Len(t, disconnected, 1, "managedReader must call the disconnect hook once")
					assert.Same(t, conn, disconnected[0], "managedReader should call the disconnect hook with its connection")
					assert.False(t, isClosed(done), "managedReader should report the reader stopped only once the disconnect hook has returned")
					assert.False(t, isClosed(released), "managedReader should release the wait group only once the disconnect hook has returned")
					close(hookReturns)
					synctest.Wait()
				}
				assert.True(t, isClosed(done), "managedReader should report the reader stopped")
				assert.True(t, isClosed(released), "managedReader should release the wait group")
			})
		})
	}
}

func TestRetireConnections(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                   string
		hooked, lastStopsFirst bool
	}{
		{name: "without a disconnect hook"},
		{name: "with a disconnect hook, the first reader stopping first", hooked: true},
		{name: "with a disconnect hook, the last reader stopping first", hooked: true, lastStopsFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m := NewManager()
				ws := &websocket{setup: new(ConnectionSetup), subscriptions: subscription.NewStore()}
				if tc.hooked {
					ws.setup.OnDisconnect = func(context.Context, Connection) {}
				}
				errFirst, errLast := errors.New("first shutdown failed"), errors.New("last shutdown failed")
				first, readerless, kept, last := &fakeConnection{shutdownErr: errFirst}, new(fakeConnection), new(fakeConnection), &fakeConnection{shutdownErr: errLast}
				for _, conn := range []*fakeConnection{first, readerless, kept, last} {
					conn.shutdownHook = func() {
						assert.Len(t, m.snapshotManagedConnections(ws), 4, "retireConnections should keep the connections known until each is shut down")
					}
					m.trackConnection(conn, ws)
				}
				firstReader, lastReader, keptReader := make(chan struct{}), make(chan struct{}), make(chan struct{})
				m.readersDone = map[Connection]chan struct{}{first: firstReader, last: lastReader, kept: keptReader}
				result := make(chan error, 1)
				go func() {
					m.m.Lock()
					defer m.m.Unlock()
					result <- m.retireConnections(ws, []Connection{first, readerless, last})
				}()
				synctest.Wait()
				for _, conn := range []*fakeConnection{first, readerless, last} {
					assert.True(t, conn.shutdownCalled, "retireConnections should shut down each connection, whether or not another failed to")
				}
				assert.False(t, kept.shutdownCalled, "retireConnections should leave the setup's other connections up")
				if tc.hooked {
					stopping := []chan struct{}{firstReader, lastReader}
					if tc.lastStopsFirst {
						slices.Reverse(stopping)
					}
					close(stopping[0])
					synctest.Wait()
					assert.Empty(t, result, "retireConnections should wait for each reader of a setup with a disconnect hook")
					assert.Len(t, m.snapshotManagedConnections(ws), 4, "retireConnections should keep the connections known until their readers have stopped")
					close(stopping[1])
					synctest.Wait()
				}
				require.Len(t, result, 1, "retireConnections must wait only for the readers of a setup with a disconnect hook")
				err := <-result
				assert.ErrorIs(t, err, errFirst, "retireConnections should return the first connection's shutdown error")
				assert.ErrorIs(t, err, errLast, "retireConnections should return the last connection's shutdown error")
				remaining := m.snapshotManagedConnections(ws)
				require.Len(t, remaining, 1, "retireConnections must drop the retired connections from their setup")
				assert.Same(t, kept, remaining[0], "retireConnections should keep the setup's other connection")
				assert.Equal(t, map[Connection]*websocket{kept: ws}, m.connections, "retireConnections should unregister only the retired connections")
				assert.Equal(t, map[Connection]chan struct{}{kept: keptReader}, m.readersDone, "retireConnections should forget only the retired connections' readers")
			})
		})
	}
}

func TestShutdownConnections(t *testing.T) {
	t.Parallel()
	errFirst, errLast := errors.New("first shutdown failed"), errors.New("last shutdown failed")
	first, second, last := &fakeConnection{shutdownErr: errFirst}, new(fakeConnection), &fakeConnection{shutdownErr: errLast}
	err := shutdownConnections([]Connection{first, second, last})
	for _, conn := range []*fakeConnection{first, second, last} {
		assert.True(t, conn.shutdownCalled, "shutdownConnections should shut down each connection, whether or not another failed to")
	}
	assert.ErrorIs(t, err, errFirst, "shutdownConnections should return the first connection's shutdown error")
	assert.ErrorIs(t, err, errLast, "shutdownConnections should return the last connection's shutdown error")
	assert.NoError(t, shutdownConnections([]Connection{second}), "shutdownConnections should return no error when none failed")
}

func TestUnregisterConnections(t *testing.T) {
	t.Parallel()
	m, ws := NewManager(), &websocket{setup: new(ConnectionSetup)}
	closed, kept, keptReader := new(fakeConnection), new(fakeConnection), make(chan struct{})
	for _, conn := range []Connection{closed, kept} {
		m.trackConnection(conn, ws)
	}
	m.readersDone = map[Connection]chan struct{}{closed: make(chan struct{}), kept: keptReader}
	m.m.Lock()
	m.unregisterConnections(ws, []Connection{closed})
	m.m.Unlock()
	assert.False(t, closed.shutdownCalled, "unregisterConnections should leave shutting a connection down to its caller")
	assert.Equal(t, []Connection{kept}, ws.connections, "unregisterConnections should drop only the connections it is passed from their setup")
	assert.Equal(t, map[Connection]*websocket{kept: ws}, m.connections, "unregisterConnections should forget only the connections it is passed")
	assert.Equal(t, map[Connection]chan struct{}{kept: keptReader}, m.readersDone, "unregisterConnections should forget only those connections' readers")
}

func TestRead(t *testing.T) {
	t.Parallel()
	m := NewManager(WithDataHandlerCapacity(1))
	// An undecodable binary frame reads as an empty message, which does not close the connection
	messages := []string{"first", "", "refused", "refused again", "last"}
	conn := &scriptedConnection{messages: slices.Clone(messages)}
	var handled []string
	m.read(t.Context(), conn, func(ctx context.Context, c Connection, message []byte) error {
		assert.Same(t, t.Context(), ctx, "read should hand the handler its context")
		assert.Same(t, conn, c, "read should hand the handler its connection")
		handled = append(handled, string(message))
		if strings.HasPrefix(string(message), "refused") {
			return fmt.Errorf("%w: %s", errDastardlyReason, message)
		}
		return nil
	})
	assert.Equal(t, messages, handled, "read should hand the handler each message until the connection closes, though one fails or its error cannot be relayed")
	reports := drainReports(m)
	require.Len(t, reports, 1, "read must relay a handler error while the relay has room")
	err, ok := reports[0].(error)
	require.Truef(t, ok, "read must relay an error, not %#v", reports[0])
	assert.ErrorIs(t, err, errDastardlyReason, "read should relay the handler's error")
	assert.EqualError(t, err, "connection URL:[wss://scripted] error: some dastardly reason: refused", "read should name the connection the error came from")
}

func TestSubscriptionsNotRequiredKeepsConnection(t *testing.T) {
	t.Parallel()
	wsURL, dial := lifecycleTestServer(t)
	var generated subscription.List
	var subscribed atomic.Int32
	var m *Manager
	setup := lifecycleTestSetup(&m, wsURL, "feeds", dial, func(context.Context) (subscription.List, error) { return generated.Clone(), nil })
	setup.SubscriptionsNotRequired = true
	subscriber := setup.Subscriber
	setup.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
		subscribed.Add(1)
		return subscriber(ctx, conn, subs)
	}
	m = newLifecycleTestManager(t, setup, &ConnectionSetup{
		URL:                      wsURL,
		MessageFilter:            "requests only",
		Connector:                dial,
		Handler:                  func(context.Context, Connection, []byte) error { return nil },
		SubscriptionsNotRequired: true,
	})
	ws, requests := m.connectionManager[0], m.connectionManager[1]

	require.NoError(t, m.Connect(t.Context()), "Connect must not error")
	connections := m.snapshotManagedConnections(ws)
	require.Len(t, connections, 1, "Connect must dial a connection without subscriptions")
	assert.Zero(t, subscribed.Load(), "Connect should not call the subscriber without subscriptions")
	requestConnections := m.snapshotManagedConnections(requests)
	require.Len(t, requestConnections, 1, "Connect must dial a connection without a subscription generator")

	added := &subscription.Subscription{Channel: "added"}
	generated = subscription.List{added}
	require.NoError(t, m.FlushChannels(t.Context()), "FlushChannels must not error")
	assert.Equal(t, connections, m.snapshotManagedConnections(ws), "FlushChannels should subscribe on the kept connection")
	assert.NotNil(t, connections[0].Subscriptions().Get(added), "FlushChannels should record the subscription on the kept connection")
	assert.Equal(t, requestConnections, m.snapshotManagedConnections(requests), "FlushChannels should leave a setup without a subscription generator alone")

	generated = nil
	require.NoError(t, m.FlushChannels(t.Context()), "FlushChannels must not error")
	assert.Equal(t, connections, m.snapshotManagedConnections(ws), "FlushChannels should keep the connection once its subscriptions are removed")
	assert.Zero(t, connections[0].Subscriptions().Len(), "FlushChannels should remove the subscription from the kept connection")

	m.m.Lock()
	m.connectionManagerMu.Lock()
	delete(m.connections, connections[0])
	ws.connections = nil
	m.connectionManagerMu.Unlock()
	m.m.Unlock()
	require.NoError(t, connections[0].Shutdown(), "Shutdown must not error")
	require.NoError(t, m.FlushChannels(t.Context()), "FlushChannels must not error")
	assert.Len(t, m.snapshotManagedConnections(ws), 1, "FlushChannels should dial a connection for a setup left without one")
	assert.Equal(t, requestConnections, m.snapshotManagedConnections(requests), "FlushChannels should leave a setup without a subscription generator alone")

	m.m.Lock()
	m.connectionManagerMu.Lock()
	delete(m.connections, requestConnections[0])
	requests.connections = nil
	m.connectionManagerMu.Unlock()
	err := m.closeIdleConnections(t.Context(), requests, nil)
	m.m.Unlock()
	require.NoError(t, err, "closeIdleConnections must not error")
	require.NoError(t, requestConnections[0].Shutdown(), "Shutdown must not error")
	assert.Len(t, m.snapshotManagedConnections(requests), 1, "closeIdleConnections should dial a connection for a setup without a subscription generator left without one")
}

func TestOptionalSetupFailed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m := NewManager()
		m.exchangeName = "test"
		m.connectionMonitorDelay = 2 * time.Second
		public := &websocket{setup: &ConnectionSetup{URL: "wss://public"}, subscriptions: subscription.NewStore()}
		account := &websocket{setup: &ConnectionSetup{URL: "wss://account", Optional: true}, subscriptions: subscription.NewStore()}
		connect := func(ws *websocket, channel string, shutdownErr error) *fakeConnection {
			t.Helper()
			conn := &fakeConnection{subscriptions: subscription.NewStore(), shutdownErr: shutdownErr}
			sub := &subscription.Subscription{Channel: channel}
			require.NoError(t, ws.subscriptions.Add(sub), "Add must not error for the setup's store")
			require.NoError(t, conn.subscriptions.Add(sub), "Add must not error for the connection's store")
			m.trackConnection(conn, ws)
			return conn
		}
		errShutdown := errors.New("shutdown failed")
		kept, orders, fills := connect(public, "trades", nil), connect(account, "orders", nil), connect(account, "fills", errShutdown)
		// Closing a connection waits for the setup's disconnect hook, which can read the setup's subscriptions
		var held int
		fills.shutdownHook = func() {
			held = account.subscriptions.Len()
			time.Sleep(time.Minute)
		}

		fail := func(failures int, delay time.Duration) error {
			t.Helper()
			m.m.Lock()
			defer m.m.Unlock()
			err := m.optionalSetupFailed(1, account, errDastardlyReason)
			require.ErrorIs(t, err, errDastardlyReason, "optionalSetupFailed must return why the setup failed")
			assert.ErrorContains(t, err, "test websocket: optional connection [conn:2] [URL:wss://account] retried in "+delay.String(), "optionalSetupFailed should say which setup failed and when it is retried")
			assert.Equal(t, failures, account.retryFailures, "optionalSetupFailed should count the failure")
			assert.Equal(t, time.Now().Add(delay), account.retryAt, "optionalSetupFailed should schedule the setup's retry from when its connections have closed")
			return err
		}
		assert.ErrorIs(t, fail(1, 2*time.Second), errShutdown, "optionalSetupFailed should return a connection's shutdown error too")
		assert.Equal(t, 2, held, "optionalSetupFailed should keep the setup's subscriptions until its connections have closed")
		for _, conn := range []*fakeConnection{orders, fills} {
			assert.True(t, conn.shutdownCalled, "optionalSetupFailed should close each of the setup's connections")
			assert.Zero(t, conn.subscriptions.Len(), "optionalSetupFailed should clear each closed connection's subscriptions")
		}
		assert.Empty(t, m.snapshotManagedConnections(account), "optionalSetupFailed should leave the setup without connections")
		assert.Zero(t, account.subscriptions.Len(), "optionalSetupFailed should clear the setup's subscriptions, as its retry generates them again")
		assert.False(t, kept.shutdownCalled, "optionalSetupFailed should leave the other setups' connections up")
		assert.Equal(t, 1, public.subscriptions.Len(), "optionalSetupFailed should leave the other setups' subscriptions")
		assert.NotErrorIs(t, fail(2, 4*time.Second), errShutdown, "optionalSetupFailed should close nothing for a setup that failed before connecting")
	})
}

func TestOptionalRetryDelay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		monitorDelay time.Duration
		failures     int
		exp          time.Duration
	}{
		{name: "first failure waits the monitor delay", monitorDelay: 2 * time.Second, failures: 1, exp: 2 * time.Second},
		{name: "second failure doubles the delay", monitorDelay: 2 * time.Second, failures: 2, exp: 4 * time.Second},
		{name: "fifth failure doubles it four times", monitorDelay: 2 * time.Second, failures: 5, exp: 32 * time.Second},
		{name: "sixth failure reaches the one-minute ceiling", monitorDelay: 2 * time.Second, failures: 6, exp: time.Minute},
		{name: "a thousand failures stay at the ceiling", monitorDelay: 2 * time.Second, failures: 1000, exp: time.Minute},
		{name: "longer monitor delay doubles", monitorDelay: 25 * time.Second, failures: 2, exp: 50 * time.Second},
		{name: "longer monitor delay reaches the ceiling", monitorDelay: 25 * time.Second, failures: 3, exp: time.Minute},
		{name: "monitor delay over a minute", monitorDelay: 90 * time.Second, failures: 1, exp: 90 * time.Second},
		{name: "monitor delay over a minute is the ceiling", monitorDelay: 90 * time.Second, failures: 4, exp: 90 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := &Manager{connectionMonitorDelay: tc.monitorDelay}
			assert.Equalf(t, tc.exp, m.optionalRetryDelay(tc.failures), "optionalRetryDelay should wait %s after %d failures with a %s monitor delay", tc.exp, tc.failures, tc.monitorDelay)
		})
	}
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
	waitWithin(t, &pings, "a managed connection's ping work must stop when the connection shuts down")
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
		waitWithin(t, &pings, "a legacy connection's ping work must stop once the manager shuts down")
	})
	// A legacy connection is dialled again on each reconnection, so shutting it down must not stop its later pings
	require.NoError(t, conn.Dial(t.Context(), dialer, nil, nil), "Dial must not error")
	require.NoError(t, conn.Shutdown(), "Shutdown must not error")
	require.NoError(t, conn.Dial(t.Context(), dialer, nil, nil), "Dial must not error after a shutdown")
	conn.SetupPingHandler(request.Unset, PingHandler{MessageType: gws.TextMessage, Message: []byte(Ping), Delay: time.Millisecond})
	ping := receiveWithin(t, received, "a legacy connection must ping once dialled again after a shutdown")
	assert.Equal(t, Ping, ping, "a legacy connection should ping once dialled again")
}
