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
	"net/http/httptest"
	"net/url"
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

	t.Run("a setup whose connections are still being made is left out", func(t *testing.T) {
		t.Parallel()
		m, _, first, second := newReportingManager(t)
		first.optionalAttempt = new(optionalAttempt)
		m.reportConnectionsLost(t.Context(), errDastardlyReason)
		exp := []any{ConnectionLost{URL: "wss://second", MessageFilter: "second", Subscriptions: second.subscriptions.List(), Err: errDastardlyReason}}
		assert.Equal(t, exp, drainReports(m), "only the setup whose connections are made should be reported lost")
		assert.Zero(t, first.downSince, "the other setup should not count as down")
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

	t.Run("a setup whose connections are still being made waits until they are", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, _, first, second := newReportingManager(t)
			m.reportConnectionsLost(t.Context(), errDastardlyReason)
			require.Len(t, drainReports(m), 2, "each setup must be reported lost once")
			first.optionalAttempt = new(optionalAttempt)
			time.Sleep(10 * time.Second)
			m.reportConnectionsRestored(t.Context())
			exp := []any{ConnectionRestored{URL: "wss://second", MessageFilter: "second", Subscriptions: second.subscriptions.List(), Downtime: 10 * time.Second}}
			assert.Equal(t, exp, drainReports(m), "only the setup whose connections are made should be reported restored")
			first.optionalAttempt = nil
			time.Sleep(5 * time.Second)
			m.reportConnectionsRestored(t.Context())
			exp = []any{ConnectionRestored{URL: "wss://first", MessageFilter: "first", Subscriptions: first.subscriptions.List(), Downtime: 15 * time.Second}}
			assert.Equal(t, exp, drainReports(m), "the other setup should be reported restored once its connections are made")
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

func TestReportOptionalConnectionLost(t *testing.T) {
	// Captures the process-wide logger, so it runs alone, before the parallel cases
	t.Run("without room to relay a loss", func(t *testing.T) {
		logged := logtest.CaptureText(t, t.Name())
		m, _, first, _ := newReportingManager(t)
		m.exchangeName = t.Name()
		for m.DataHandler.Send(t.Context(), "earlier") == nil { //nolint:revive // each call takes up room
		}
		errFull := m.DataHandler.Send(t.Context(), ConnectionLost{})
		require.Error(t, errFull, "Send must error for a full relay")
		m.reportOptionalConnectionLost(t.Context(), first, errDastardlyReason)
		assert.Equal(t, []logtest.Line{{Header: "[ERROR]", SubLogger: "WEBSOCKET", Message: t.Name() + " websocket: reporting connection down: " + errFull.Error()}}, logged(), "a loss that cannot be relayed should be logged")
		assert.False(t, first.downSince.IsZero(), "the setup should be marked down whether or not its loss is relayed")
	})

	t.Parallel()

	t.Run("reports a setup holding connections once until restored", func(t *testing.T) {
		t.Parallel()
		m, idle, first, second := newReportingManager(t)
		m.setState(connectedState)
		for _, ws := range []*websocket{idle, first, second} {
			ws.setup.Optional, ws.setup.SubscriptionsNotRequired = true, true
		}
		m.reportOptionalConnectionLost(t.Context(), idle, errDastardlyReason)
		require.Empty(t, drainReports(m), "a setup without connections must not be reported lost")
		assert.True(t, idle.downSince.IsZero(), "a setup without connections should not be marked down")
		exp := []any{ConnectionLost{URL: "wss://first", MessageFilter: "first", Subscriptions: first.subscriptions.List(), Err: errDastardlyReason}}
		m.reportOptionalConnectionLost(t.Context(), first, errDastardlyReason)
		m.reportOptionalConnectionLost(t.Context(), first, errDastardlyReason)
		assert.Equal(t, exp, drainReports(m), "a loss should be reported once")
		assert.True(t, second.downSince.IsZero(), "only the setup named should be marked down")
		m.reportConnectionsRestored(t.Context())
		drainReports(m)
		m.reportOptionalConnectionLost(t.Context(), first, errDastardlyReason)
		assert.Equal(t, exp, drainReports(m), "a loss after a restore should be reported again")
	})

	t.Run("leaves a required setup holding subscriptions up", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, idle, first, second := newReportingManager(t)
			m.setState(connectedState)
			// as on Binance, a required setup holding a subscribed connection is registered before an optional one
			// holding one connection and no subscriptions, and connectOptional reports that connection lost once its
			// reader returns with a fault, drops it and reports the restore once a connected replacement is tracked
			first.setup.Optional, first.setup.SubscriptionsNotRequired = true, true
			api, market := &connection{subscriptions: subscription.NewStore()}, &connection{subscriptions: subscription.NewStore()}
			first.connections, first.subscriptions, second.connections = []Connection{api}, subscription.NewStore(), []Connection{market}
			sub := second.subscriptions.List()[0]
			require.NoError(t, sub.SetState(subscription.SubscribedState), "SetState must not error")
			require.NoError(t, market.subscriptions.Add(sub), "Add must not error")
			m.connectionManager = []*websocket{second, idle, first}
			m.connections[api], m.connections[market] = first, second
			market.setConnectedStatus(true)
			othersUp := func(when string) {
				assert.Truef(t, second.downSince.IsZero(), "a required setup should not be marked down %s", when)
				assert.Equalf(t, []Connection{market}, second.connections, "a required setup should keep its connection %s", when)
				assert.Samef(t, second, m.connections[market], "a required setup's connection should stay registered to it %s", when)
				assert.Truef(t, market.IsConnected(), "a required setup's connection should stay connected %s", when)
				assert.Equalf(t, subscription.List{sub}, second.subscriptions.List(), "a required setup should keep its subscription %s", when)
				assert.Equalf(t, subscription.List{sub}, market.subscriptions.List(), "a required setup's connection should keep its subscription %s", when)
				assert.Equalf(t, subscription.SubscribedState, sub.State(), "a required setup's subscription should stay subscribed %s", when)
				assert.Truef(t, idle.downSince.IsZero(), "a setup without connections should not be marked down %s", when)
			}
			lost := []any{ConnectionLost{URL: "wss://first", MessageFilter: "first", Subscriptions: first.subscriptions.List(), Err: errDastardlyReason}}
			m.reportOptionalConnectionLost(t.Context(), first, errDastardlyReason)
			assert.Equal(t, lost, drainReports(m), "the optional setup's loss should be reported")
			othersUp("with an optional one")
			m.m.Lock()
			assert.ErrorIs(t, m.dropOptionalConnection(first, errDastardlyReason), errDastardlyReason, "dropping the lost connection should return its fault")
			m.m.Unlock()
			time.Sleep(time.Minute)
			replacement := &connection{subscriptions: subscription.NewStore()}
			replacement.setConnectedStatus(true)
			m.trackConnection(replacement, first)
			m.reportConnectionsRestored(t.Context())
			exp := []any{ConnectionRestored{URL: "wss://first", MessageFilter: "first", Subscriptions: first.subscriptions.List(), Downtime: time.Minute}}
			assert.Equal(t, exp, drainReports(m), "only the optional setup should be reported restored")
			othersUp("once the optional one is replaced")
			replacement.setConnectedStatus(false)
			m.reportOptionalConnectionLost(t.Context(), first, errDastardlyReason)
			assert.Equal(t, lost, drainReports(m), "a loss after a restore should be reported again")
			othersUp("after a later optional loss")
		})
	})
}

func TestLostConnections(t *testing.T) {
	t.Parallel()
	errFirst, errSecond := errors.New("first fault"), errors.New("second fault")
	conn := func(up bool, faults ...error) *connection {
		c := &connection{readMessageErrors: make(chan error, 1)}
		c.setConnectedStatus(up)
		for _, fault := range faults {
			c.readMessageErrors <- fault
		}
		return c
	}
	for _, tc := range []struct {
		name  string
		conns []Connection
		lost  bool
		want  error
		// left is how many faults are left queued, by the connections not taken as lost
		left int
	}{
		{name: "no connection"},
		{name: "every connection up", conns: []Connection{conn(true), conn(true)}},
		{name: "a connection up with a fault queued", conns: []Connection{conn(true, errFirst)}, left: 1},
		{name: "a connection that cannot tell", conns: []Connection{&fakeConnection{}}},
		{name: "a connection lost after one that is up", conns: []Connection{conn(true, errSecond), conn(false, errFirst)}, lost: true, want: errFirst, left: 1},
		{name: "every connection lost", conns: []Connection{conn(false, errFirst), conn(false, errSecond)}, lost: true, want: common.AppendError(errFirst, errSecond)},
		{name: "a connection shut down without a fault", conns: []Connection{conn(false)}, lost: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lost, faults := lostConnections(tc.conns, func(conn *connection) bool { return !conn.IsConnected() })
			assert.Equal(t, tc.lost, lost, "lostConnections should report whether any connection is lost")
			assert.Equal(t, tc.want, faults, "lostConnections should return the faults of the connections lost")
			left := 0
			for _, managed := range tc.conns {
				if conn, ok := managed.(*connection); ok {
					left += len(conn.readMessageErrors)
				}
			}
			assert.Equal(t, tc.left, left, "only the faults returned should be taken")
		})
	}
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

func TestOptionalConnection(t *testing.T) {
	t.Parallel()

	mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
	}))
	mockURL := "ws" + mock.URL[len("http"):] + "/ws"
	noopHandler := func(context.Context, Connection, []byte) error { return nil }
	errRefused := errors.New("connection refused")

	// newManager returns a manager with a required connection and an optional one, which dials only while it is let
	newManager := func(t *testing.T, monitorDelay time.Duration) (m *Manager, optional *websocket, dialOptional *atomic.Bool) {
		t.Helper()
		m = NewManager()
		setup := newDefaultSetup()
		setup.UseMultiConnectionManagement = true
		setup.ExchangeConfig.ConnectionMonitorDelay = monitorDelay
		setup.ExchangeConfig.WebsocketTrafficTimeout = time.Hour // A reconnection would bring the optional connection up too
		require.NoError(t, m.Setup(setup), "Setup must not error")
		dial := func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) }
		require.NoError(t, m.SetupNewConnection(&ConnectionSetup{URL: mockURL, Connector: dial, Handler: noopHandler, SubscriptionsNotRequired: true}), "SetupNewConnection must not error")
		dialOptional = new(atomic.Bool)
		require.NoError(t, m.SetupNewConnection(&ConnectionSetup{
			URL: mockURL, MessageFilter: "optional", Handler: noopHandler, SubscriptionsNotRequired: true, Optional: true,
			Connector: func(ctx context.Context, conn Connection) error {
				if !dialOptional.Load() {
					return errRefused
				}
				return dial(ctx, conn)
			},
		}), "SetupNewConnection must not error")
		t.Cleanup(func() {
			// Bounded, as a connection monitor pass left waiting holds the lock that shutting the websocket down takes
			disabled, shutDown := make(chan error, 1), make(chan error, 1)
			go func() {
				if m.IsEnabled() {
					disabled <- m.Disable()
				} else {
					disabled <- nil
				}
				shutDown <- m.Shutdown()
			}()
			select {
			case err := <-disabled:
				assert.NoError(t, err, "Disable should not error")
			case <-time.After(5 * time.Second):
				assert.Fail(t, "Disable should not wait on a connection monitor pass")
				return
			}
			select {
			case err := <-shutDown:
				if err != nil {
					assert.ErrorIs(t, err, ErrNotConnected, "Shutdown should only fail once the monitor has shut the websocket down")
				}
			case <-time.After(5 * time.Second):
				assert.Fail(t, "Shutdown should not wait on a connection monitor pass")
			}
		})
		return m, m.connectionManager[1], dialOptional
	}
	// addOptional registers another optional setup and returns it, with the flag that lets it dial the mock server
	addOptional := func(t *testing.T, m *Manager, filter string) (*websocket, *atomic.Bool) {
		t.Helper()
		dial := new(atomic.Bool)
		require.NoError(t, m.SetupNewConnection(&ConnectionSetup{
			URL: mockURL, MessageFilter: filter, Handler: noopHandler, SubscriptionsNotRequired: true, Optional: true,
			Connector: func(ctx context.Context, conn Connection) error {
				if !dial.Load() {
					return errRefused
				}
				return conn.Dial(ctx, dialer, nil, nil)
			},
		}), "SetupNewConnection must not error")
		setups := m.snapshotConnectionManager()
		return setups[len(setups)-1], dial
	}
	connections := func(m *Manager, ws *websocket) int {
		m.connectionManagerMu.RLock()
		defer m.connectionManagerMu.RUnlock()
		return len(ws.connections)
	}
	retryAt := func(m *Manager, ws *websocket) time.Time {
		m.m.Lock()
		defer m.m.Unlock()
		return ws.optionalRetryAt
	}
	retryNow := func(m *Manager, ws *websocket) {
		m.m.Lock()
		defer m.m.Unlock()
		ws.optionalRetryAt = time.Now()
	}
	readerReturned := func(t *testing.T, ws *websocket) {
		t.Helper()
		require.Eventually(t, func() bool { return ws.readers.Load() == 0 }, 5*time.Second, time.Millisecond, "the optional connection's reader must return")
	}
	firstConnection := func(m *Manager, ws *websocket) *connection {
		m.connectionManagerMu.RLock()
		defer m.connectionManagerMu.RUnlock()
		if len(ws.connections) == 0 {
			return nil
		}
		conn, _ := ws.connections[0].(*connection)
		return conn
	}
	// connectOptionalWithin runs a connection monitor pass, failing rather than hanging should the pass wait on a reader
	connectOptionalWithin := func(t *testing.T, m *Manager) {
		t.Helper()
		returned := make(chan error, 1)
		go func() { returned <- tryOptional(t, m) }()
		select {
		case err := <-returned:
			require.NoError(t, err, "connectOptional must not error")
		case <-time.After(5 * time.Second):
			require.FailNow(t, "connectOptional must not wait on a reader")
		}
	}

	t.Run("without multi-connection management", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		require.NoError(t, m.Setup(newDefaultSetup()), "Setup must not error")
		err := m.SetupNewConnection(&ConnectionSetup{URL: mockURL, Optional: true})
		assert.ErrorIs(t, err, errConnSetup, "SetupNewConnection should return a setup error")
		assert.ErrorIs(t, err, errOptionalConnectionUnsupported, "SetupNewConnection should reject an optional connection without multi-connection management")
	})

	t.Run("a required setup without subscriptions is not tried with the optional ones", func(t *testing.T) {
		t.Parallel()
		m, optional, dialOptional := newManager(t, time.Hour)
		var dials atomic.Int32
		require.NoError(t, m.SetupNewConnection(&ConnectionSetup{
			URL: mockURL, MessageFilter: "unsubscribed", Handler: noopHandler,
			Connector: func(ctx context.Context, conn Connection) error {
				dials.Add(1)
				return conn.Dial(ctx, dialer, nil, nil)
			},
			GenerateSubscriptions: func(context.Context) (subscription.List, error) { return nil, nil },
			Subscriber:            func(context.Context, Connection, subscription.List) error { return nil },
			Unsubscriber:          func(context.Context, Connection, subscription.List) error { return nil },
		}), "SetupNewConnection must not error")
		require.ErrorIs(t, m.Connect(t.Context()), errRefused, "Connect must report the optional connection's failure")
		dialOptional.Store(true)
		retryNow(m, optional)
		require.NoError(t, tryOptional(t, m), "connectOptional must not error")
		require.Equal(t, 1, connections(m, optional), "a due attempt must establish the optional connection")
		assert.Zero(t, dials.Load(), "a required setup without subscriptions should not be dialled")
	})

	t.Run("failing to connect leaves the others connected", func(t *testing.T) {
		t.Parallel()
		m, optional, dialOptional := newManager(t, time.Hour)
		err := m.Connect(t.Context())
		require.ErrorIs(t, err, errRefused, "Connect must report the optional connection's failure")
		assert.NotErrorIs(t, err, ErrSubscriptionFailure, "Connect should not report a subscription failure")
		assert.True(t, m.IsConnected(), "the websocket should stay connected")
		assert.Equal(t, 1, connections(m, m.connectionManager[0]), "the required connection should stay up")
		assert.Zero(t, connections(m, optional), "the optional connection should not be kept")
		assert.True(t, retryAt(m, optional).After(time.Now()), "the optional connection should await another attempt")

		require.NoError(t, m.Shutdown(), "Shutdown must not error")
		dialOptional.Store(true)
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		assert.Equal(t, 1, connections(m, optional), "connecting again should not wait for the optional connection's retry")
	})

	t.Run("a connector failing after it dials leaves no socket open", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			fail func(*connection) error
			err  error
		}{
			{"connector error", func(*connection) error { return errRefused }, errRefused},
			{"not connected", func(c *connection) error { c.setConnectedStatus(false); return nil }, ErrNotConnected},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				m, optional, _ := newManager(t, time.Hour)
				var dialled *connection
				optional.setup.Connector = func(ctx context.Context, conn Connection) error {
					if err := conn.Dial(ctx, dialer, nil, nil); err != nil {
						return err
					}
					var ok bool
					if dialled, ok = conn.(*connection); !ok {
						return common.GetTypeAssertError("*connection", conn)
					}
					return tc.fail(dialled)
				}
				require.ErrorIs(t, m.Connect(t.Context()), tc.err, "Connect must report the optional connection's failure")
				require.NotNil(t, dialled, "the connector must dial")
				assert.ErrorIs(t, dialled.Connection.NetConn().Close(), net.ErrClosed, "the dialled socket should be closed")
			})
		}
	})

	t.Run("failing to authenticate a connection already closed reports no close error", func(t *testing.T) {
		t.Parallel()
		m, optional, dialOptional := newManager(t, time.Hour)
		dialOptional.Store(true)
		// As a handler might close the connection on a login refusal before the login reports it
		optional.setup.Authenticate = func(_ context.Context, conn Connection) error {
			return common.AppendError(errRefused, conn.Shutdown())
		}
		m.SetCanUseAuthenticatedEndpoints(true)
		err := m.Connect(t.Context())
		require.ErrorIs(t, err, errFailedToAuthenticate, "Connect must report the optional connection's failed login")
		assert.ErrorIs(t, err, common.ErrFatal, "the optional connection's failed login should be fatal to it")
		assert.ErrorIs(t, err, errRefused, "Connect should keep the login's own error")
		assert.NotErrorIs(t, err, net.ErrClosed, "releasing a connection already closed should report no close error")
		assert.True(t, m.IsConnected(), "the websocket should stay connected")
		assert.Zero(t, connections(m, optional), "the optional connection should be released")
	})

	t.Run("failing to authenticate releases the connection", func(t *testing.T) {
		t.Parallel()
		m, optional, dialOptional := newManager(t, time.Hour)
		dialOptional.Store(true)
		var dialled *connection
		connector := optional.setup.Connector
		optional.setup.Connector = func(ctx context.Context, conn Connection) error {
			if err := connector(ctx, conn); err != nil {
				return err
			}
			var ok bool
			if dialled, ok = conn.(*connection); !ok {
				return common.GetTypeAssertError("*connection", conn)
			}
			conn.SetupPingHandler(request.Unset, PingHandler{MessageType: gws.TextMessage, Message: []byte("ping"), Delay: time.Hour})
			return nil
		}
		optional.setup.Authenticate = func(context.Context, Connection) error { return errFailedToAuthenticate }
		m.SetCanUseAuthenticatedEndpoints(true)
		err := m.Connect(t.Context())
		require.ErrorIs(t, err, errFailedToAuthenticate, "Connect must report the optional connection's failure")
		assert.True(t, m.IsConnected(), "the websocket should stay connected")
		assert.Zero(t, connections(m, optional), "the optional connection should be released")
		m.connectionManagerMu.RLock()
		assert.Len(t, m.connections, 1, "only the required connection should be tracked")
		m.connectionManagerMu.RUnlock()
		require.NotNil(t, dialled, "the optional connection must be dialled")
		select {
		case <-dialled.shutdown:
		default:
			assert.Fail(t, "releasing the optional connection should stop its routines")
			if dialled.stopRoutines != nil {
				dialled.stopRoutines() // Shutting the websocket down waits for the routine
			}
		}

		released := dialled
		readerReturned(t, optional)
		retryNow(m, optional)
		require.ErrorIs(t, tryOptional(t, m), errFailedToAuthenticate, "a retry that fails to authenticate must be returned")
		require.NotSame(t, released, dialled, "a due retry must dial a new connection")
		assert.Zero(t, connections(m, optional), "a retry that fails to authenticate should release its connection")
	})

	t.Run("a retry after failing to authenticate waits for the released connection's reader", func(t *testing.T) {
		t.Parallel()
		// Of the optional setups ahead of the one tested, one is refused, so nothing reads for it, while the other stays
		// connected, so that checking either's reader in place of the released connection's goes wrong one way or the other;
		// the one after it is due a retry, which waiting on the released connection's reader must not hold back
		m, refused, _ := newManager(t, time.Hour)
		live, dialLive := addOptional(t, m, "live")
		dialLive.Store(true)
		entered, release := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		t.Cleanup(unblock) // Shutting the websocket down waits for the reader
		var attempts atomic.Int32
		require.NoError(t, m.SetupNewConnection(&ConnectionSetup{
			URL: mockURL, MessageFilter: "authenticated", SubscriptionsNotRequired: true, Optional: true,
			Connector: func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
			Handler: func(_ context.Context, _ Connection, msg []byte) error {
				if string(msg) == "hold" {
					close(entered)
					<-release
				}
				return nil
			},
			Authenticate: func(ctx context.Context, conn Connection) error {
				if attempts.Add(1) > 1 {
					return nil
				}
				if err := conn.SendRawMessage(ctx, request.Unset, gws.TextMessage, []byte("hold")); err != nil {
					return err
				}
				select {
				case <-entered:
					return errFailedToAuthenticate
				case <-time.After(5 * time.Second):
					return context.DeadlineExceeded
				}
			},
		}), "SetupNewConnection must not error")
		optional := m.snapshotConnectionManager()[3]
		later, dialLater := addOptional(t, m, "later")
		m.SetCanUseAuthenticatedEndpoints(true)
		err := m.Connect(t.Context())
		require.ErrorIs(t, err, errRefused, "Connect must report the refused optional connection")
		require.ErrorIs(t, err, errFailedToAuthenticate, "Connect must report the optional connection that failed to authenticate")
		select {
		case <-entered:
		default:
			require.FailNow(t, "the optional connection's reader must be handling a message as it fails to authenticate")
		}
		require.Zero(t, connections(m, optional), "the connection that failed to authenticate must be released")
		readerReturned(t, refused)
		require.NotNil(t, firstConnection(m, live), "the live optional connection must be established")

		retryNow(m, optional)
		dialLater.Store(true)
		retryNow(m, later)
		connectOptionalWithin(t, m)
		assert.Zero(t, connections(m, optional), "a due retry should wait for the released connection's reader")
		assert.Equal(t, 1, connections(m, later), "a setup due a retry should not wait on another setup's reader")

		unblock()
		require.Eventually(t, func() bool {
			assert.NoError(t, tryOptional(t, m), "connectOptional should not error")
			return connections(m, optional) == 1
		}, 5*time.Second, 10*time.Millisecond, "a retry must follow once the released connection's reader returns")
		assert.Equal(t, int32(2), attempts.Load(), "the retry should authenticate a new connection")
	})

	t.Run("a lost connection is replaced on its own", func(t *testing.T) {
		t.Parallel()
		m, optional, dialOptional := newManager(t, time.Hour)
		dialOptional.Store(true)
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		required, lost := firstConnection(m, m.connectionManager[0]), firstConnection(m, optional)
		require.NotNil(t, lost, "the optional connection must be established")

		// Closing the socket under the connection's reader faults it as the peer going away does
		require.NoError(t, lost.Connection.NetConn().Close(), "closing the optional connection's socket must not error")
		require.Eventually(t, func() bool { return len(lost.readMessageErrors) == 1 }, 5*time.Second, time.Millisecond, "the lost connection must report its fault")
		assert.Empty(t, m.ReadMessageErrors, "the lost optional connection should not reconnect the websocket")
		readerReturned(t, optional)

		lostFrom := time.Now()
		require.NoError(t, tryOptional(t, m), "connectOptional must not error")
		lostBy := time.Now()
		assert.Zero(t, connections(m, optional), "the lost connection should be released")
		down := requireConnectionReport[ConnectionLost](t, m)
		assert.ErrorIs(t, down.Err, errConnectionFault, "the loss should be reported with its fault")
		down.Err = nil
		assert.Equal(t, ConnectionLost{URL: mockURL, MessageFilter: "optional", Subscriptions: optional.subscriptions.List()}, down, "the loss should name the optional setup")
		require.NoError(t, tryOptional(t, m), "connectOptional must not error")
		assert.Zero(t, connections(m, optional), "a connection lost soon after it connected should wait for its retry")
		requireNoConnectionReport(t, m)
		retryNow(m, optional)
		restoredFrom := time.Now()
		require.NoError(t, tryOptional(t, m), "connectOptional must not error")
		restoredBy := time.Now()
		replaced := firstConnection(m, optional)
		require.NotNil(t, replaced, "a due attempt must replace the lost connection")
		assert.NotSame(t, lost, replaced, "the lost connection should be replaced")
		up := requireConnectionReport[ConnectionRestored](t, m)
		assert.Equal(t, ConnectionRestored{URL: mockURL, MessageFilter: "optional", Subscriptions: optional.subscriptions.List(), Downtime: up.Downtime}, up, "the replacement should be reported restored")
		assert.GreaterOrEqual(t, up.Downtime, restoredFrom.Sub(lostBy), "the downtime should run from the reported loss")
		assert.LessOrEqual(t, up.Downtime, restoredBy.Sub(lostFrom), "the downtime should run from the reported loss")

		retryNow(m, optional)
		require.NoError(t, replaced.Shutdown(), "Shutdown must not error")
		readerReturned(t, optional)
		require.NoError(t, tryOptional(t, m), "connectOptional must not error")
		again := firstConnection(m, optional)
		require.NotNil(t, again, "a connection shut down after its retry delay must be replaced once its reader returns")
		assert.NotSame(t, replaced, again, "the connection shut down should be replaced")
		requireNoConnectionReport(t, m) // A connection shut down rather than faulted is replaced unreported
		assert.Same(t, required, firstConnection(m, m.connectionManager[0]), "the required connection should not be reconnected")
		assert.True(t, m.IsConnected(), "the websocket should stay connected")
	})

	t.Run("a connection marked down is classified once its reader returns", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name     string
			shutDown bool
		}{
			{name: "faulted"},
			{name: "shut down after its reader marked it down", shutDown: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				// Of the optional setups ahead of the one tested, one is refused, so nothing reads for it, while the other stays
				// connected, so that checking either's reader in place of the tested connection's goes wrong one way or the
				// other; the one after it is due a retry, which waiting on the tested connection's reader must not hold back
				m, refused, _ := newManager(t, time.Hour)
				live, dialLive := addOptional(t, m, "live")
				optional, dialOptional := addOptional(t, m, "classified")
				later, dialLater := addOptional(t, m, "later")
				dialLive.Store(true)
				dialOptional.Store(true)
				// The reader is kept on a message, so that each step between its connection going down and its return can be
				// checked
				handling, release := make(chan struct{}), make(chan struct{})
				returnReader := sync.OnceFunc(func() { close(release) })
				t.Cleanup(returnReader) // Shutting the websocket down waits for the reader
				optional.setup.Handler = func(context.Context, Connection, []byte) error {
					close(handling)
					<-release
					return nil
				}
				require.ErrorIs(t, m.Connect(t.Context()), errRefused, "Connect must report the refused optional connections")
				readerReturned(t, refused)
				require.NotNil(t, firstConnection(m, live), "the live optional connection must be established")
				conn := firstConnection(m, optional)
				require.NotNil(t, conn, "the optional connection must be established")
				require.NoError(t, conn.SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("hold")), "SendRawMessage must not error")
				select {
				case <-handling:
				case <-time.After(5 * time.Second):
					require.Fail(t, "the optional connection's reader must handle the message")
				}
				// Asserting the connections the same would print them on failure, while the connection's reader may be writing to it
				held := func() bool { return firstConnection(m, optional) == conn }

				conn.setConnectedStatus(false) // As its reader does on a read error, before relaying the fault
				dialLater.Store(true)
				retryNow(m, later)
				connectOptionalWithin(t, m)
				assert.True(t, held(), "a connection whose reader has not returned should not be released")
				assert.Equal(t, 1, connections(m, later), "a setup due a retry should not wait on another setup's reader")
				if tc.shutDown {
					require.NoError(t, conn.Shutdown(), "Shutdown must not error")
					connectOptionalWithin(t, m)
					assert.True(t, held(), "a connection shut down after its reader marked it down should wait for the reader")
				}
				fault := fmt.Errorf("%w: test fault", errConnectionFault)
				select {
				case conn.readMessageErrors <- fault:
				default:
					require.FailNow(t, "the connection's fault queue must take the fault")
				}
				connectOptionalWithin(t, m)
				assert.True(t, held(), "a connection whose fault is relayed should wait for its reader to return")
				requireNoConnectionReport(t, m)

				if !tc.shutDown {
					require.NoError(t, conn.Connection.NetConn().Close(), "closing the optional connection's socket must not error")
				}
				returnReader()
				readerReturned(t, optional)
				connectOptionalWithin(t, m)
				assert.Zero(t, connections(m, optional), "the connection should be released once its reader returns")
				exp := ConnectionLost{URL: mockURL, MessageFilter: "classified", Subscriptions: optional.subscriptions.List(), Err: fault}
				assert.Equal(t, exp, requireConnectionReport[ConnectionLost](t, m), "the fault that marked the connection down should be reported")
			})
		}
	})

	t.Run("a connection whose reader faults is reported lost and replaced", func(t *testing.T) {
		t.Parallel()
		const readLimit = 64
		peer, peerDialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(tb testing.TB, msg []byte, c *gws.Conn) error {
			tb.Helper()
			switch string(msg) {
			case "close":
				return c.Close()
			case "close normally":
				return c.WriteMessage(gws.CloseMessage, gws.FormatCloseMessage(gws.CloseNormalClosure, ""))
			}
			return mockws.EchoHandler(tb, msg, c)
		}))
		peerURL := "ws" + peer.URL[len("http"):] + "/ws"
		send := func(msg string) func(*testing.T, *connection) {
			return func(t *testing.T, conn *connection) {
				t.Helper()
				require.NoError(t, conn.SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte(msg)), "SendRawMessage must not error")
			}
		}
		closeCode := func(code int) func(*testing.T, error) {
			return func(t *testing.T, err error) {
				t.Helper()
				var closeErr *gws.CloseError
				require.ErrorAs(t, err, &closeErr, "the loss must carry the peer's close")
				assert.Equal(t, code, closeErr.Code, "the loss should carry the peer's close code")
			}
		}
		for _, tc := range []struct {
			name  string
			fault func(*testing.T, *connection)
			check func(*testing.T, error)
		}{
			{name: "socket closed by the peer", fault: send("close"), check: closeCode(gws.CloseAbnormalClosure)},
			{name: "closed normally by the peer", fault: send("close normally"), check: closeCode(gws.CloseNormalClosure)},
			{
				name: "read deadline passed",
				fault: func(t *testing.T, conn *connection) {
					t.Helper()
					require.NoError(t, conn.Connection.NetConn().SetReadDeadline(time.Now()), "SetReadDeadline must not error")
				},
				check: func(t *testing.T, err error) {
					t.Helper()
					var netErr net.Error
					require.ErrorAs(t, err, &netErr, "the loss must carry the read's network error")
					assert.True(t, netErr.Timeout(), "the loss should carry the read's timeout")
				},
			},
			{
				name:  "message over the read limit",
				fault: send(strings.Repeat("x", readLimit+1)),
				check: func(t *testing.T, err error) {
					t.Helper()
					assert.ErrorIs(t, err, gws.ErrReadLimit, "the loss should carry the read limit's error")
				},
			},
		} {
			for _, shutDown := range []bool{false, true} {
				name := tc.name
				if shutDown {
					name += ", then shut down"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					m, optional, _ := newManager(t, time.Hour)
					optional.setup.URL = peerURL
					optional.setup.Connector = func(ctx context.Context, conn Connection) error {
						if err := conn.Dial(ctx, peerDialer, nil, nil); err != nil {
							return err
						}
						c, ok := conn.(*connection)
						if !ok {
							return common.GetTypeAssertError("*connection", conn)
						}
						c.Connection.SetReadLimit(readLimit) // The connection's reader, which reads the limit, starts once this returns
						return nil
					}
					require.NoError(t, m.Connect(t.Context()), "Connect must not error")
					faulted := firstConnection(m, optional)
					require.NotNil(t, faulted, "the optional connection must be established")
					tc.fault(t, faulted)
					readerReturned(t, optional)
					if shutDown {
						require.NoError(t, faulted.Shutdown(), "Shutdown must not error")
					}

					retryNow(m, optional)
					connectOptionalWithin(t, m)
					replaced := firstConnection(m, optional)
					require.NotNil(t, replaced, "a due attempt must replace the faulted connection")
					assert.NotSame(t, faulted, replaced, "the faulted connection should be replaced")
					down := requireConnectionReport[ConnectionLost](t, m)
					assert.ErrorIs(t, down.Err, errConnectionFault, "the loss should be reported as a fault")
					tc.check(t, down.Err)
					assert.Equal(t, "optional", requireConnectionReport[ConnectionRestored](t, m).MessageFilter, "the replacement should be reported restored")
				})
			}
		}
	})

	t.Run("a connection lost with the websocket is reported restored once replaced", func(t *testing.T) {
		t.Parallel()
		m, optional, dialOptional := newManager(t, time.Hour)
		required := m.connectionManager[0]
		dialOptional.Store(true)
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		lostFrom := time.Now()
		require.NoError(t, m.shutdownLost(t.Context(), errDastardlyReason), "shutdownLost must not error")
		lostBy := time.Now()
		exp := []any{
			ConnectionLost{URL: mockURL, Subscriptions: required.subscriptions.List(), Err: errDastardlyReason},
			ConnectionLost{URL: mockURL, MessageFilter: "optional", Subscriptions: optional.subscriptions.List(), Err: errDastardlyReason},
		}
		require.Equal(t, exp, drainReports(m), "both setups must be reported lost with the websocket")
		// An hour back tells a downtime run from the loss apart from one restarted when connecting again fails
		m.connectionManagerMu.Lock()
		optional.downSince = optional.downSince.Add(-time.Hour)
		m.connectionManagerMu.Unlock()

		dialOptional.Store(false)
		require.ErrorIs(t, m.Connect(t.Context()), errRefused, "Connect must report the optional connection's failure")
		up := requireConnectionReport[ConnectionRestored](t, m)
		assert.Nil(t, up.MessageFilter, "connecting again should report only the required setup restored")
		requireNoConnectionReport(t, m)
		retryNow(m, optional)
		require.ErrorIs(t, tryOptional(t, m), errRefused, "a refused attempt must be returned")
		assert.Zero(t, connections(m, optional), "a refused attempt should keep no connection")
		requireNoConnectionReport(t, m)

		dialOptional.Store(true)
		retryNow(m, optional)
		restoredFrom := time.Now()
		require.NoError(t, tryOptional(t, m), "connectOptional must not error")
		restoredBy := time.Now()
		require.Equal(t, 1, connections(m, optional), "a due attempt must establish the optional connection")
		up = requireConnectionReport[ConnectionRestored](t, m)
		assert.Equal(t, ConnectionRestored{URL: mockURL, MessageFilter: "optional", Subscriptions: optional.subscriptions.List(), Downtime: up.Downtime}, up, "the optional setup should be reported restored once replaced")
		assert.GreaterOrEqual(t, up.Downtime, time.Hour+restoredFrom.Sub(lostBy), "the downtime should run from the loss with the websocket")
		assert.LessOrEqual(t, up.Downtime, time.Hour+restoredBy.Sub(lostFrom), "the downtime should run from the loss with the websocket")
		requireNoConnectionReport(t, m)
	})

	t.Run("a lost connection is released and replaced once its reader returns", func(t *testing.T) {
		t.Parallel()
		m, optional, dialOptional := newManager(t, time.Hour)
		dialOptional.Store(true)
		entered, release := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		t.Cleanup(unblock) // Shutting the websocket down waits for the reader
		optional.setup.Handler = func(_ context.Context, _ Connection, msg []byte) error {
			if string(msg) == "hold" {
				close(entered)
				<-release
			}
			return nil
		}
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		held := firstConnection(m, optional)
		require.NoError(t, held.SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("hold")), "SendRawMessage must not error")
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			require.Fail(t, "the optional connection's reader must handle the message")
		}

		require.NoError(t, held.Shutdown(), "Shutdown must not error")
		retryNow(m, optional)
		connectOptionalWithin(t, m)
		assert.Same(t, held, firstConnection(m, optional), "the lost connection should be neither released nor replaced before its reader returns")

		unblock()
		require.Eventually(t, func() bool {
			assert.NoError(t, tryOptional(t, m), "connectOptional should not error")
			conn := firstConnection(m, optional)
			return conn != nil && conn != held
		}, 5*time.Second, 10*time.Millisecond, "a replacement must follow once the lost connection's reader returns")
	})

	t.Run("trying again", func(t *testing.T) {
		t.Parallel()
		m, optional, dialOptional := newManager(t, time.Hour)
		require.ErrorIs(t, m.Connect(t.Context()), errRefused, "Connect must report the optional connection's failure")
		scheduled := retryAt(m, optional)

		require.NoError(t, tryOptional(t, m), "connectOptional must not error")
		assert.Equal(t, scheduled, retryAt(m, optional), "an attempt should wait until it is due")

		retryNow(m, optional)
		attempted := time.Now()
		require.ErrorIs(t, tryOptional(t, m), errRefused, "a refused attempt must be returned")
		failed := time.Now()
		assert.Zero(t, connections(m, optional), "a failed attempt should keep no connection")
		assert.WithinRange(t, retryAt(m, optional), attempted.Add(optionalConnectionRetryDelay), failed.Add(optionalConnectionRetryDelay), "a failed attempt should schedule the next a retry delay later")

		dialOptional.Store(true)
		handled := make(chan error, 1)
		optional.setup.Handler = func(ctx context.Context, _ Connection, _ []byte) error {
			handled <- ctx.Err()
			return nil
		}
		retryNow(m, optional)
		require.NoError(t, tryOptional(t, m), "connectOptional must not error")
		require.Equal(t, 1, connections(m, optional), "a due attempt must establish the optional connection")
		// The dial's deadline does not reach the reader, so the connection's messages are read once the attempt is over
		conn := firstConnection(m, optional)
		require.NoError(t, conn.SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("echo")), "SendRawMessage must not error")
		select {
		case err := <-handled:
			assert.NoError(t, err, "the optional connection's messages should be read under the websocket's context")
		case <-time.After(5 * time.Second):
			assert.Fail(t, "the optional connection's messages should be read")
		}

		retryNow(m, optional)
		require.NoError(t, tryOptional(t, m), "connectOptional must not error")
		assert.Same(t, conn, firstConnection(m, optional), "an established connection should not be dialled again")

		require.NoError(t, m.Shutdown(), "Shutdown must not error")
		retryNow(m, optional)
		require.NoError(t, tryOptional(t, m), "connectOptional must not error")
		assert.Zero(t, connections(m, optional), "nothing should be tried while the websocket is disconnected")
	})

	t.Run("only the dial is bounded", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			retry bool
		}{
			{name: "first dial"},
			{name: "retry", retry: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				m, optional, dialOptional := newManager(t, time.Hour)
				if tc.retry {
					require.ErrorIs(t, m.Connect(t.Context()), errRefused, "Connect must report the optional connection's failure")
					retryNow(m, optional)
				}
				dialOptional.Store(true)
				var deadline time.Time
				var dialErr error
				var dialBounded, authenticated, authenticationBounded bool
				connector := optional.setup.Connector
				optional.setup.Connector = func(ctx context.Context, conn Connection) error {
					deadline, dialBounded = ctx.Deadline()
					dialErr = ctx.Err()
					return connector(ctx, conn)
				}
				optional.setup.Authenticate = func(ctx context.Context, _ Connection) error {
					_, authenticationBounded = ctx.Deadline()
					authenticated = true
					return nil
				}
				m.SetCanUseAuthenticatedEndpoints(true)
				called := time.Now()
				if tc.retry {
					require.NoError(t, tryOptional(t, m), "connectOptional must not error")
				} else {
					require.NoError(t, m.Connect(t.Context()), "Connect must not error")
				}
				returned := time.Now()
				require.Equal(t, 1, connections(m, optional), "the optional connection must be established")
				assert.True(t, dialBounded, "the dial should be bounded")
				assert.NoError(t, dialErr, "the dial should start under a live context")
				assert.WithinRange(t, deadline, called.Add(optionalConnectionDialTimeout), returned.Add(optionalConnectionDialTimeout), "the dial should be bounded by the optional dial timeout")
				require.True(t, authenticated, "the optional connection must be authenticated")
				assert.False(t, authenticationBounded, "authentication should wait on its requests' own response limits rather than the dial's")
			})
		}
	})

	t.Run("connection monitor", func(t *testing.T) {
		t.Parallel()
		m, optional, dialOptional := newManager(t, 10*time.Millisecond)
		require.ErrorIs(t, m.Connect(t.Context()), errRefused, "Connect must report the optional connection's failure")
		m.connectionManagerMu.RLock()
		required := m.connectionManager[0].connections[0]
		m.connectionManagerMu.RUnlock()
		dialOptional.Store(true)
		retryNow(m, optional)
		require.Eventually(t, func() bool {
			m.m.Lock()
			defer m.m.Unlock()
			return optional.optionalAttempt == nil && connections(m, optional) == 1
		}, 5*time.Second, 10*time.Millisecond, "the connection monitor must establish the optional connection")
		assert.Same(t, required, firstConnection(m, m.connectionManager[0]), "the required connection should not be reconnected")

		lost := firstConnection(m, optional)
		retryNow(m, optional)
		require.NoError(t, lost.Connection.NetConn().Close(), "closing the optional connection's socket must not error")
		assert.Eventually(t, func() bool {
			conn := firstConnection(m, optional)
			return conn != nil && conn != lost
		}, 5*time.Second, 10*time.Millisecond, "the connection monitor should replace the lost optional connection")
		assert.Same(t, required, firstConnection(m, m.connectionManager[0]), "the required connection should not be reconnected")
		down := requireConnectionReport[ConnectionLost](t, m)
		assert.ErrorIs(t, down.Err, errConnectionFault, "the connection monitor should report the optional connection's fault")
		up := requireConnectionReport[ConnectionRestored](t, m)
		assert.Equal(t, "optional", up.MessageFilter, "the connection monitor should report the replacement restored")
	})
}

func TestManagerConnectOptional(t *testing.T) {
	t.Parallel()
	type contextKey struct{}
	errRefused := errors.New("connection refused")

	// relayContext returns a handler that relays the error of the context each message is handled under
	relayContext := func() (handler func(context.Context, Connection, []byte) error, handled <-chan error) {
		relay := make(chan error, 1)
		return func(ctx context.Context, _ Connection, _ []byte) error {
			select {
			case relay <- ctx.Err():
			default:
			}
			return nil
		}, relay
	}
	// requireUsable checks a replacement is connected and sends, and that its reader handles the echo under a live context
	requireUsable := func(t *testing.T, conn Connection, handled <-chan error) {
		t.Helper()
		c, ok := conn.(*connection)
		require.True(t, ok, "the replacement must expose its socket")
		assert.True(t, c.IsConnected(), "the replacement should be connected")
		require.NoError(t, conn.SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("echo")), "the replacement must send")
		select {
		case err := <-handled:
			assert.NoError(t, err, "the replacement's messages should be read under the websocket's context")
		case <-time.After(time.Minute):
			assert.Fail(t, "the replacement's reader should handle the echo")
		}
	}

	for _, tc := range []struct {
		name       string
		wantLogins int32
	}{
		{name: "authenticated-only with a login callback", wantLogins: 1},
		{name: "authenticated-only without a login callback"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				mock, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, mockws.EchoHandler))
				mockURL := "ws" + mock.URL[len("http"):] + "/ws"
				dial := func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) }
				handler := func(context.Context, Connection, []byte) error { return nil }
				m := NewManager()
				setup := newDefaultSetup()
				setup.UseMultiConnectionManagement = true
				setup.ExchangeConfig.ConnectionMonitorDelay = time.Hour
				setup.ExchangeConfig.WebsocketTrafficTimeout = time.Hour
				setup.ExchangeConfig.API.AuthenticatedWebsocketSupport = false
				require.NoError(t, m.Setup(setup), "Setup must not error")
				t.Cleanup(func() {
					assert.NoError(t, m.Disable(), "Disable should not error")
					assert.NoError(t, m.Shutdown(), "Shutdown should not error")
					// The connection monitor exits at its next check, which the bubble must reach before it ends
					time.Sleep(setup.ExchangeConfig.ConnectionMonitorDelay)
				})
				require.NoError(t, m.SetupNewConnection(&ConnectionSetup{URL: mockURL, MessageFilter: "public", Connector: dial, Handler: handler, SubscriptionsNotRequired: true}), "the public setup must register")

				restrictedHandler, handled := relayContext()
				var dials, logins atomic.Int32
				restricted := &ConnectionSetup{
					URL: mockURL, MessageFilter: "restricted", Handler: restrictedHandler, SubscriptionsNotRequired: true, Optional: true, AuthenticatedOnly: true,
					Connector: func(ctx context.Context, conn Connection) error {
						dials.Add(1)
						return dial(ctx, conn)
					},
				}
				if tc.wantLogins != 0 {
					restricted.Authenticate = func(context.Context, Connection) error {
						logins.Add(1)
						return nil
					}
				}
				require.NoError(t, m.SetupNewConnection(restricted), "the restricted setup must register")
				require.NoError(t, m.SetupNewConnection(&ConnectionSetup{
					URL: mockURL, MessageFilter: "ordinary", Handler: handler, Connector: dial, SubscriptionsNotRequired: true, Optional: true,
					Authenticate: func(context.Context, Connection) error { return errDastardlyReason },
				}), "the ordinary optional setup must register")
				require.NoError(t, m.Connect(t.Context()), "Connect must not error")
				get := func(filter string) Connection {
					t.Helper()
					conn, err := m.GetConnection(filter)
					require.NoErrorf(t, err, "%s must have a connection", filter)
					return conn
				}
				public, ordinary := get("public"), get("ordinary")
				assert.Zero(t, dials.Load(), "Connect should skip the restricted setup")
				require.NoError(t, ordinary.Shutdown(), "the ordinary connection must close")
				synctest.Wait()
				require.NoError(t, tryOptional(t, m), "connectOptional must not error")
				time.Sleep(optionalConnectionRetryDelay)
				require.NoError(t, tryOptional(t, m), "connectOptional must not error")
				assert.NotSame(t, ordinary, get("ordinary"), "an eligible setup after the restricted one should reconnect")
				assert.Zero(t, dials.Load(), "connectOptional should skip the restricted setup while authentication is off")
				assert.Zero(t, logins.Load(), "connectOptional should skip login while authentication is off")
				requireNoConnectionReport(t, m)

				m.SetCanUseAuthenticatedEndpoints(true)
				require.NoError(t, tryOptional(t, m), "connectOptional must not error")
				assert.Equal(t, int32(1), dials.Load(), "the restricted setup should dial when authentication becomes available")
				assert.Equal(t, tc.wantLogins, logins.Load(), "the connection should authenticate when a callback is set")
				first, ok := get("restricted").(*connection)
				require.True(t, ok, "the restricted connection must expose its socket")
				require.True(t, first.IsConnected(), "the restricted socket must be live before the fault")

				m.SetCanUseAuthenticatedEndpoints(false)
				require.NoError(t, first.Connection.NetConn().Close(), "closing the restricted socket must not error")
				synctest.Wait()
				require.NoError(t, tryOptional(t, m), "connectOptional must not error")
				_, err := m.GetConnection("restricted")
				assert.ErrorIs(t, err, ErrNotConnected, "no restricted connection should be available after the fault while authentication is off")
				lost := requireConnectionReport[ConnectionLost](t, m)
				assert.Equal(t, "restricted", lost.MessageFilter, "the restricted setup should be reported lost")
				assert.ErrorIs(t, lost.Err, errConnectionFault, "the report should contain the read fault")
				time.Sleep(optionalConnectionRetryDelay)
				require.NoError(t, tryOptional(t, m), "connectOptional must not error")
				assert.Equal(t, int32(1), dials.Load(), "the restricted setup should stay down even when a retry is due")
				requireNoConnectionReport(t, m)

				m.SetCanUseAuthenticatedEndpoints(true)
				require.NoError(t, tryOptional(t, m), "connectOptional must not error")
				assert.NotSame(t, first, get("restricted"), "the restricted setup should have a replacement")
				assert.Equal(t, int32(2), dials.Load(), "connectOptional should dial one replacement")
				assert.Equal(t, 2*tc.wantLogins, logins.Load(), "the replacement should authenticate when a callback is set")
				assert.Equal(t, "restricted", requireConnectionReport[ConnectionRestored](t, m).MessageFilter, "the replacement should be reported restored")
				assert.Same(t, public, get("public"), "the public connection should not be replaced")
				requireNoConnectionReport(t, m)
				requireUsable(t, get("restricted"), handled)
			})
		})
	}

	for _, tc := range []struct {
		name string
		// faultFoundAfter is how long after the restricted connection's dial the pass finding its fault runs
		faultFoundAfter time.Duration
	}{
		{name: "authentication restored before the retry is due"},
		{name: "fault found partway into the retry delay", faultFoundAfter: optionalConnectionRetryDelay / 2},
		{name: "fault found once the retry is due", faultFoundAfter: optionalConnectionRetryDelay},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				mock, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, mockws.EchoHandler))
				mockURL := "ws" + mock.URL[len("http"):] + "/ws"
				dial := func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) }
				handler := func(context.Context, Connection, []byte) error { return nil }
				m := NewManager()
				setup := newDefaultSetup()
				setup.UseMultiConnectionManagement = true
				setup.ExchangeConfig.ConnectionMonitorDelay = time.Hour
				setup.ExchangeConfig.WebsocketTrafficTimeout = time.Hour
				setup.ExchangeConfig.API.AuthenticatedWebsocketSupport = false
				require.NoError(t, m.Setup(setup), "Setup must not error")
				t.Cleanup(func() {
					assert.NoError(t, m.Disable(), "Disable should not error")
					assert.NoError(t, m.Shutdown(), "Shutdown should not error")
					time.Sleep(setup.ExchangeConfig.ConnectionMonitorDelay)
				})
				require.NoError(t, m.SetupNewConnection(&ConnectionSetup{URL: mockURL, MessageFilter: "public", Connector: dial, Handler: handler, SubscriptionsNotRequired: true}), "the public setup must register")
				restrictedHandler, handled := relayContext()
				var dials, logins atomic.Int32
				require.NoError(t, m.SetupNewConnection(&ConnectionSetup{
					URL: mockURL, MessageFilter: "restricted", Handler: restrictedHandler, SubscriptionsNotRequired: true, Optional: true, AuthenticatedOnly: true,
					Connector: func(ctx context.Context, conn Connection) error {
						dials.Add(1)
						return dial(ctx, conn)
					},
					Authenticate: func(context.Context, Connection) error {
						logins.Add(1)
						return nil
					},
				}), "the restricted setup must register")
				require.NoError(t, m.Connect(t.Context()), "Connect must not error")
				get := func(filter string) Connection {
					t.Helper()
					conn, err := m.GetConnection(filter)
					require.NoErrorf(t, err, "%s must have a connection", filter)
					return conn
				}
				m.SetCanUseAuthenticatedEndpoints(true)
				require.NoError(t, tryOptional(t, m), "connectOptional must not error")
				public := get("public")
				first, ok := get("restricted").(*connection)
				require.True(t, ok, "the restricted connection must expose its socket")
				require.Equal(t, int32(1), logins.Load(), "the restricted connection must authenticate")

				time.Sleep(tc.faultFoundAfter)
				m.SetCanUseAuthenticatedEndpoints(false)
				require.NoError(t, first.Connection.NetConn().Close(), "closing the restricted socket must not error")
				synctest.Wait()
				require.NoError(t, tryOptional(t, m), "connectOptional must not error")
				lost := requireConnectionReport[ConnectionLost](t, m)
				assert.Equal(t, "restricted", lost.MessageFilter, "the restricted setup should be reported lost")
				assert.ErrorIs(t, lost.Err, errConnectionFault, "the report should contain the read fault")
				_, err := m.GetConnection("restricted")
				assert.ErrorIs(t, err, ErrNotConnected, "no restricted connection should be available while authentication is off")
				assert.Equal(t, int32(1), dials.Load(), "the restricted setup should not dial while authentication is off")
				requireNoConnectionReport(t, m)

				m.SetCanUseAuthenticatedEndpoints(true)
				if tc.faultFoundAfter < optionalConnectionRetryDelay {
					require.NoError(t, tryOptional(t, m), "connectOptional must not error")
					_, err = m.GetConnection("restricted")
					assert.ErrorIs(t, err, ErrNotConnected, "the restricted setup should wait for its retry once authentication is restored")
					assert.Equal(t, int32(1), dials.Load(), "the restricted setup should not dial before its retry is due")
					requireNoConnectionReport(t, m)
					time.Sleep(optionalConnectionRetryDelay - tc.faultFoundAfter - time.Nanosecond)
					require.NoError(t, tryOptional(t, m), "connectOptional must not error")
					_, err = m.GetConnection("restricted")
					assert.ErrorIs(t, err, ErrNotConnected, "the restricted setup should wait for its retry until it is due")
					assert.Equal(t, int32(1), dials.Load(), "the restricted setup should not dial an instant before its retry is due")
					requireNoConnectionReport(t, m)
					time.Sleep(time.Nanosecond)
				}
				require.NoError(t, tryOptional(t, m), "connectOptional must not error")
				assert.NotSame(t, first, get("restricted"), "the restricted setup should have a replacement")
				assert.Equal(t, int32(2), dials.Load(), "connectOptional should dial one replacement")
				assert.Equal(t, int32(2), logins.Load(), "the replacement should authenticate")
				assert.Equal(t, "restricted", requireConnectionReport[ConnectionRestored](t, m).MessageFilter, "the replacement should be reported restored")
				assert.Same(t, public, get("public"), "the public connection should not be replaced")
				requireNoConnectionReport(t, m)
				requireUsable(t, get("restricted"), handled)
			})
		})
	}

	for _, tc := range []struct {
		name       string
		refuseDial bool
		// refusalTakes is how long the refused replacement's attempt runs before it is refused
		refusalTakes time.Duration
		wantLogins   int32
	}{
		{name: "replacement refused at its dial", refuseDial: true, wantLogins: 2},
		{name: "replacement refused at its login", wantLogins: 3},
		{name: "replacement refused after a slow dial", refuseDial: true, refusalTakes: 5 * time.Second, wantLogins: 2},
		{name: "replacement refused after a slow login", refusalTakes: 5 * time.Second, wantLogins: 3},
	} {
		t.Run(tc.name+" waits a retry delay of its own", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				mock, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, mockws.EchoHandler))
				mockURL := "ws" + mock.URL[len("http"):] + "/ws"
				dial := func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) }
				handler := func(context.Context, Connection, []byte) error { return nil }
				m := NewManager()
				setup := newDefaultSetup()
				setup.UseMultiConnectionManagement = true
				setup.ExchangeConfig.ConnectionMonitorDelay = time.Hour
				setup.ExchangeConfig.WebsocketTrafficTimeout = time.Hour
				require.NoError(t, m.Setup(setup), "Setup must not error")
				t.Cleanup(func() {
					assert.NoError(t, m.Disable(), "Disable should not error")
					assert.NoError(t, m.Shutdown(), "Shutdown should not error")
					time.Sleep(setup.ExchangeConfig.ConnectionMonitorDelay)
				})
				require.NoError(t, m.SetupNewConnection(&ConnectionSetup{URL: mockURL, MessageFilter: "public", Connector: dial, Handler: handler, SubscriptionsNotRequired: true}), "the public setup must register")
				restrictedHandler, handled := relayContext()
				var dials, logins atomic.Int32
				require.NoError(t, m.SetupNewConnection(&ConnectionSetup{
					URL: mockURL, MessageFilter: "restricted", Handler: restrictedHandler, SubscriptionsNotRequired: true, Optional: true, AuthenticatedOnly: true,
					Connector: func(ctx context.Context, conn Connection) error {
						if dials.Add(1) == 2 && tc.refuseDial {
							time.Sleep(tc.refusalTakes)
							return errDastardlyReason
						}
						return dial(ctx, conn)
					},
					Authenticate: func(context.Context, Connection) error {
						if logins.Add(1) == 2 && !tc.refuseDial {
							time.Sleep(tc.refusalTakes)
							return errDastardlyReason
						}
						return nil
					},
				}), "the restricted setup must register")
				require.NoError(t, m.SetupNewConnection(&ConnectionSetup{URL: mockURL, MessageFilter: "later", Connector: dial, Handler: handler, SubscriptionsNotRequired: true, Optional: true}), "the later optional setup must register")
				require.NoError(t, m.SetupNewConnection(&ConnectionSetup{URL: mockURL, MessageFilter: "next", Connector: dial, Handler: handler, SubscriptionsNotRequired: true, Optional: true}), "the next optional setup must register")
				require.NoError(t, m.Connect(t.Context()), "Connect must not error")
				get := func(filter string) Connection {
					t.Helper()
					conn, err := m.GetConnection(filter)
					require.NoErrorf(t, err, "%s must have a connection", filter)
					return conn
				}
				public, later, next := get("public"), get("later"), get("next")
				first, ok := get("restricted").(*connection)
				require.True(t, ok, "the restricted connection must expose its socket")

				time.Sleep(optionalConnectionRetryDelay)
				require.NoError(t, first.Connection.NetConn().Close(), "closing the restricted socket must not error")
				require.NoError(t, next.Shutdown(), "the next connection must close")
				synctest.Wait()
				require.ErrorIs(t, tryOptional(t, m), errDastardlyReason, "the refused replacement must be returned")
				assert.Equal(t, "restricted", requireConnectionReport[ConnectionLost](t, m).MessageFilter, "the restricted setup should be reported lost")
				_, err := m.GetConnection("restricted")
				assert.ErrorIs(t, err, ErrNotConnected, "the refused replacement should leave no restricted connection")
				assert.Equal(t, int32(2), dials.Load(), "the restricted setup should dial a replacement once its retry is due")
				requireNoConnectionReport(t, m)
				nextReplacement, ok := get("next").(*connection)
				require.True(t, ok, "the next connection must expose its socket")
				assert.NotSame(t, next, nextReplacement, "a setup due a retry after the refused one should reconnect in the same pass")
				assert.True(t, nextReplacement.IsConnected(), "the next setup's replacement should be connected")

				require.NoError(t, later.Shutdown(), "the later connection must close")
				synctest.Wait()
				require.NoError(t, tryOptional(t, m), "connectOptional must not error")
				assert.NotSame(t, later, get("later"), "a later setup due a retry should reconnect while the restricted one waits for its own")
				_, err = m.GetConnection("restricted")
				assert.ErrorIs(t, err, ErrNotConnected, "the restricted setup should wait for its retry after the refused replacement")
				assert.Equal(t, int32(2), dials.Load(), "the restricted setup should not dial again straight after the refused replacement")
				time.Sleep(optionalConnectionRetryDelay - tc.refusalTakes - time.Nanosecond)
				require.NoError(t, tryOptional(t, m), "connectOptional must not error")
				assert.Equal(t, int32(2), dials.Load(), "the restricted setup should not dial an instant before its retry is due")
				requireNoConnectionReport(t, m)

				time.Sleep(time.Nanosecond)
				require.NoError(t, tryOptional(t, m), "connectOptional must not error")
				assert.NotSame(t, first, get("restricted"), "the restricted setup should have a replacement once its retry is due")
				assert.Equal(t, int32(3), dials.Load(), "connectOptional should dial one more replacement")
				assert.Equal(t, tc.wantLogins, logins.Load(), "each replacement dialled should authenticate")
				assert.Equal(t, "restricted", requireConnectionReport[ConnectionRestored](t, m).MessageFilter, "the replacement should be reported restored")
				assert.Same(t, public, get("public"), "the public connection should not be replaced")
				requireNoConnectionReport(t, m)
				requireUsable(t, get("restricted"), handled)
			})
		})
	}

	t.Run("returns each failure with its setup's number and URL and connects the setups between them", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, _, _ := newOptionalTestManager(t,
				&ConnectionSetup{MessageFilter: "first", Optional: true, Connector: func(context.Context, Connection) error { return errors.New("refused at its dial") }},
				&ConnectionSetup{MessageFilter: "between", Optional: true},
				&ConnectionSetup{MessageFilter: "last", Optional: true, Authenticate: func(context.Context, Connection) error { return errors.New("refused at its login") }},
			)
			require.NoError(t, connectRequired(t, m), "connect must not error")
			err := tryOptional(t, m)
			require.Error(t, err, "connectOptional must return the failures")
			assert.ErrorContains(t, err, "cannot connect to optional [conn:2] [URL:"+m.connectionManager[1].setup.URL+"]: "+common.ErrFatal.Error()+": refused at its dial", "connectOptional should return the first setup's failure")
			assert.ErrorContains(t, err, "cannot connect to optional [conn:4] [URL:"+m.connectionManager[3].setup.URL+"]: "+common.ErrFatal.Error()+" "+errFailedToAuthenticate.Error()+": refused at its login", "connectOptional should return the last setup's failure")
			assert.NotContains(t, err.Error(), "[conn:3]", "connectOptional should return nothing for a setup it connected")
			assert.True(t, requireManagedConnection(t, m, "between").IsConnected(), "the setup between them should be connected")
			require.NoError(t, tryOptional(t, m), "connectOptional must not error with no attempt due")
		})
	})

	t.Run("returns a connector's own cancellation", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, _, _ := newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true, Connector: func(context.Context, Connection) error { return context.Canceled }})
			require.NoError(t, connectRequired(t, m), "connect must not error")
			err := tryOptional(t, m)
			require.ErrorIs(t, err, context.Canceled, "a cancellation that is not the websocket's shutdown must be returned")
			assert.ErrorContains(t, err, "[conn:2] [URL:"+m.connectionManager[1].setup.URL+"]", "the cancellation should be returned with its setup's number and URL")
		})
	})

	t.Run("authentication switched off by another setup's dial while an authenticated only setup is dialled", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			restrictedDialling, switchedOff := make(chan struct{}), make(chan struct{})
			var m *Manager
			var dial func(context.Context, Connection) error
			var otherDials, restrictedDials, logins atomic.Int32
			m, dial, _ = newOptionalTestManager(t,
				&ConnectionSetup{MessageFilter: "other", Optional: true, Connector: func(ctx context.Context, conn Connection) error {
					if otherDials.Add(1) == 2 {
						if err := awaitAnswer(ctx, restrictedDialling); err != nil {
							return err
						}
						m.SetCanUseAuthenticatedEndpoints(false)
						close(switchedOff)
					}
					return dial(ctx, conn)
				}},
				&ConnectionSetup{MessageFilter: "restricted", Optional: true, AuthenticatedOnly: true, Connector: func(ctx context.Context, conn Connection) error {
					if restrictedDials.Add(1) == 2 {
						close(restrictedDialling)
						if err := awaitAnswer(ctx, switchedOff); err != nil {
							return err
						}
					}
					return dial(ctx, conn)
				}, Authenticate: func(context.Context, Connection) error {
					logins.Add(1)
					return nil
				}},
			)
			m.SetCanUseAuthenticatedEndpoints(true)
			require.NoError(t, connectRequired(t, m), "connect must not error")
			require.NoError(t, tryOptional(t, m), "connectOptional must not error")
			required, other, restricted := requireManagedConnection(t, m, "required"), requireManagedConnection(t, m, "other"), requireManagedConnection(t, m, "restricted")
			time.Sleep(optionalConnectionRetryDelay)
			require.NoError(t, other.Shutdown(), "the other connection must close")
			require.NoError(t, restricted.Connection.NetConn().Close(), "closing the restricted socket must not error")
			synctest.Wait()

			require.NoError(t, tryOptional(t, m), "a setup that cannot log in must not be a failure")
			assert.Equal(t, "restricted", requireConnectionReport[ConnectionLost](t, m).MessageFilter, "the restricted setup should be reported lost")
			requireNoConnectionReport(t, m)
			assert.NotSame(t, other, requireManagedConnection(t, m, "other"), "the other setup should be connected again")
			_, err := m.GetConnection("restricted")
			assert.ErrorIs(t, err, ErrNotConnected, "the restricted setup should keep no connection it cannot log in to")
			assert.Equal(t, int32(2), restrictedDials.Load(), "the restricted setup should be dialled again")
			assert.Equal(t, int32(1), logins.Load(), "the restricted setup should not log in with authentication off")
			assert.Same(t, required, requireManagedConnection(t, m, "required"), "the required connection should be left up")

			m.SetCanUseAuthenticatedEndpoints(true)
			time.Sleep(optionalConnectionRetryDelay)
			require.NoError(t, tryOptional(t, m), "connectOptional must not error")
			assert.True(t, requireManagedConnection(t, m, "restricted").IsConnected(), "the restricted setup should be connected once it can log in")
			assert.Equal(t, int32(2), logins.Load(), "the restricted setup should log in again")
			assert.Equal(t, "restricted", requireConnectionReport[ConnectionRestored](t, m).MessageFilter, "the restricted setup should be reported restored")
		})
	})

	t.Run("leaves alone a required setup without a connection", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, _, _ := newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true})
			require.NoError(t, m.SetupNewConnection(&ConnectionSetup{
				URL: m.connectionManager[0].setup.URL, MessageFilter: "unsubscribed",
				Connector: func(context.Context, Connection) error {
					assert.Fail(t, "a required setup without subscriptions to make should not be dialled")
					return errDastardlyReason
				},
				Handler:               func(context.Context, Connection, []byte) error { return nil },
				GenerateSubscriptions: func(context.Context) (subscription.List, error) { return nil, nil },
				Subscriber:            func(context.Context, Connection, subscription.List) error { return nil },
				Unsubscriber:          func(context.Context, Connection, subscription.List) error { return nil },
			}), "SetupNewConnection must not error")
			require.NoError(t, connectRequired(t, m), "connect must not error")
			require.NoError(t, tryOptional(t, m), "connectOptional must not error")
			assert.True(t, requireManagedConnection(t, m, "optional").IsConnected(), "the optional setup should be connected")
		})
	})

	lost := func(faults ...error) *connection {
		conn := &connection{subscriptions: subscription.NewStore(), readMessageErrors: make(chan error, 1)}
		conn.readerReturned.Store(true)
		for _, fault := range faults {
			conn.readMessageErrors <- fault
		}
		return conn
	}
	fault := fmt.Errorf("%w: test fault", errConnectionFault)
	stillRead := lost(fault)
	stillRead.readerReturned.Store(false)
	for _, tc := range []struct {
		name         string
		required     bool
		disabled     bool
		disconnected bool
		connecting   bool
		// streams has the setup generate a subscription, rather than take requests alone
		streams           bool
		conn              *connection
		readers           int32
		attempting        bool
		authenticatedOnly bool
		canAuthenticate   bool
		// tried has the setup due its next attempt in retryAfter, rather than its first at any time
		tried      bool
		retryAfter time.Duration
		releases   bool
		reports    bool
		dials      bool
	}{
		{name: "required setup", required: true},
		{name: "websocket disabled", disabled: true},
		{name: "websocket disabled with a lost connection", disabled: true, conn: lost(fault)},
		{name: "websocket disconnected", disconnected: true},
		{name: "websocket disconnected with a lost connection", disconnected: true, conn: lost(fault)},
		{name: "websocket connecting", connecting: true},
		{name: "connection still read", conn: stillRead, readers: 1},
		{name: "connection whose reader returned after the loss was looked for", conn: stillRead},
		{name: "no connection while the last one is still read", readers: 1},
		{name: "attempt under way", attempting: true},
		{name: "authentication off for an authenticated only setup", authenticatedOnly: true},
		{name: "retry not yet due", tried: true, retryAfter: time.Nanosecond},
		{name: "lost connection of a setup not due a retry", conn: lost(fault), tried: true, retryAfter: time.Nanosecond, releases: true, reports: true},
		{name: "lost connection with authentication off for an authenticated only setup", conn: lost(fault), authenticatedOnly: true, releases: true, reports: true},
		{name: "first attempt", dials: true},
		{name: "retry due", tried: true, dials: true},
		{name: "retry overdue", tried: true, retryAfter: -time.Second, dials: true},
		{name: "authenticated only setup with authentication on", authenticatedOnly: true, canAuthenticate: true, dials: true},
		{name: "authentication off for a setup that works without it", dials: true},
		{name: "faulted connection of a setup due a retry", conn: lost(fault), releases: true, reports: true, dials: true},
		{name: "connection shut down before a fault, of a setup due a retry", conn: lost(), releases: true, dials: true},
		{name: "streams of a websocket connecting", connecting: true, streams: true, dials: true},
		{name: "streams of a websocket connecting, with their retry not yet due", connecting: true, streams: true, tried: true, retryAfter: time.Hour, dials: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var dials atomic.Int32
				var dialContext any
				m := NewManager()
				m.useMultiConnectionManagement = true
				m.SetCanUseAuthenticatedEndpoints(tc.canAuthenticate)
				m.setEnabled(!tc.disabled)
				switch {
				case tc.connecting:
					m.setState(connectingState)
				case !tc.disconnected:
					m.setState(connectedState)
				}
				ws := &websocket{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{
					URL: "wss://optional", MessageFilter: "optional", Optional: !tc.required, AuthenticatedOnly: tc.authenticatedOnly,
					SubscriptionsNotRequired: !tc.streams, GenerateSubscriptions: generate("stream"),
					Connector: func(ctx context.Context, _ Connection) error {
						dials.Add(1)
						dialContext = ctx.Value(contextKey{})
						return errRefused
					},
					Subscriber: func(context.Context, Connection, subscription.List) error { return nil },
					Handler:    func(context.Context, Connection, []byte) error { return nil },
				}}
				ws.readers.Store(tc.readers)
				m.connectionManager = []*websocket{ws}
				if tc.tried {
					ws.optionalRetryAt = time.Now().Add(tc.retryAfter)
				}
				if tc.attempting {
					ws.optionalAttempt = new(optionalAttempt)
				}
				attempt, retryAt := ws.optionalAttempt, ws.optionalRetryAt
				var conns []Connection
				if tc.conn != nil {
					m.trackConnection(tc.conn, ws)
					conns = []Connection{tc.conn}
				}
				ctx := request.WithHeaders(context.WithValue(t.Context(), contextKey{}, "websocket"), http.Header{"Caller": {"websocket"}})
				var optional common.ErrorCollector
				m.m.Lock()
				attempts := m.connectOptional(ctx, &optional)
				m.m.Unlock()
				err := optional.Collect()
				if tc.dials {
					require.ErrorIs(t, err, errRefused, "the failed attempt must be collected with why it was refused")
					assert.ErrorContains(t, err, "cannot connect to optional [conn:1] [URL:wss://optional]: ", "the failure should name its setup's number and URL")
					assert.Len(t, attempts, 1, "the attempt made should be returned")
					assert.Equal(t, int32(1), dials.Load(), "a setup due an attempt should be dialled once")
					assert.Equal(t, "websocket", dialContext, "the attempt's context should come from the caller's")
					assert.Equal(t, time.Now().Add(optionalConnectionRetryDelay), ws.optionalRetryAt, "the next attempt should be due a retry delay after this one started")
				} else {
					require.NoError(t, err, "connectOptional must not fail without an attempt")
					assert.Empty(t, attempts, "no attempt should be returned")
					assert.Zero(t, dials.Load(), "no attempt should be made")
					assert.Equal(t, retryAt, ws.optionalRetryAt, "the setup's retry should be left alone")
				}
				assert.Same(t, attempt, ws.optionalAttempt, "an attempt already under way should be left alone, and one made here should be over")
				if tc.releases {
					conns = nil
				}
				assert.Equal(t, conns, ws.connections, "only a lost connection should be released")
				if tc.reports {
					exp := ConnectionLost{URL: "wss://optional", MessageFilter: "optional", Subscriptions: ws.subscriptions.List(), Err: fault}
					require.Len(t, m.DataHandler.C, 1, "the loss must be reported once")
					assert.Equal(t, stream.Payload{Ctx: common.FreezeContext(ctx), Data: exp}, <-m.DataHandler.C, "the loss should be reported with its fault under the caller's context")
				}
				requireNoConnectionReport(t, m)
			})
		})
	}

	t.Run("setups due an attempt are tried at the same time", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var dial func(context.Context, Connection) error
			slow := func(ctx context.Context, conn Connection) error {
				time.Sleep(5 * time.Second)
				return dial(ctx, conn)
			}
			m, dial, _ := newOptionalTestManager(t,
				&ConnectionSetup{MessageFilter: "first", Optional: true, Connector: slow},
				&ConnectionSetup{MessageFilter: "second", Optional: true, Connector: slow},
			)
			require.NoError(t, connectRequired(t, m), "connect must not error")
			started := time.Now()
			require.NoError(t, tryOptional(t, m), "connectOptional must not error")
			assert.Equal(t, 5*time.Second, time.Since(started), "neither setup should wait for the other's server")
			assert.True(t, requireManagedConnection(t, m, "first").IsConnected(), "the first setup should be connected")
			assert.True(t, requireManagedConnection(t, m, "second").IsConnected(), "the second setup should be connected")
		})
	})

	for _, during := range []string{"dial", "login"} {
		t.Run("a slow "+during+" leaves the websocket's lock free", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				answer := make(chan struct{})
				var dials, logins atomic.Int32
				var dial func(context.Context, Connection) error
				m, dial, open := newOptionalTestManager(t, &ConnectionSetup{
					MessageFilter: "optional", Optional: true,
					Connector: func(ctx context.Context, conn Connection) error {
						dials.Add(1)
						if during == "dial" {
							if err := awaitAnswer(ctx, answer); err != nil {
								return err
							}
						}
						return dial(ctx, conn)
					},
					Authenticate: func(ctx context.Context, _ Connection) error {
						logins.Add(1)
						if during == "login" {
							return awaitAnswer(ctx, answer)
						}
						return nil
					},
				})
				m.SetCanUseAuthenticatedEndpoints(true)
				require.NoError(t, connectRequired(t, m), "connect must not error")
				ws := m.connectionManager[1]
				result := make(chan error, 1)
				go func() { result <- tryOptional(t, m) }()
				synctest.Wait()
				require.Equal(t, int32(1), dials.Load(), "the attempt must dial")
				require.True(t, lockFree(m), "an attempt must leave the websocket's lock free while its server answers")
				_, err := m.GetConnection("optional")
				require.ErrorIs(t, err, ErrNotConnected, "a connection must not be found before it has logged in")
				ws.optionalRetryAt = time.Time{} // So that only the attempt under way holds another back
				require.NoError(t, tryOptional(t, m), "connectOptional must not error while an attempt is under way")
				assert.Equal(t, int32(1), dials.Load(), "one attempt should run at a time")

				close(answer)
				require.NoError(t, <-result, "the attempt must not error once its server answers")
				conn := requireManagedConnection(t, m, "optional")
				assert.True(t, conn.IsConnected(), "the optional connection should be up")
				assert.Equal(t, int32(1), logins.Load(), "the optional connection should log in once")
				assert.Equal(t, int64(2), open.Load(), "the server should hold the required and the optional connection")
				require.NoError(t, tryOptional(t, m), "connectOptional must not error once the connection is up")
				assert.Same(t, conn, requireManagedConnection(t, m, "optional"), "a connection that is up should be kept")
			})
		})
	}

	for _, tc := range []struct {
		name   string
		during string
		// outlasts is how long the attempt runs on once its context has ended, after which it succeeds
		outlasts time.Duration
	}{
		{name: "dial cut off", during: "dial"},
		{name: "dial answered after its context ended", during: "dial", outlasts: 5 * time.Second},
		{name: "login cut off", during: "login"},
		{name: "login answered after its context ended", during: "login", outlasts: 5 * time.Second},
	} {
		t.Run("shutting the websocket down ends an attempt, "+tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				wait := func(ctx context.Context) error {
					err := awaitAnswer(ctx, nil)
					// Only a shutdown is outlasted, as Shutdown would never return if a dial that reached its own limit were answered
					if tc.outlasts != 0 && errors.Is(err, context.Canceled) {
						time.Sleep(tc.outlasts)
						return nil
					}
					return err
				}
				var dialled atomic.Pointer[connection]
				var dial func(context.Context, Connection) error
				m, dial, open := newOptionalTestManager(t, &ConnectionSetup{
					MessageFilter: "optional", Optional: true,
					Connector: func(ctx context.Context, conn Connection) error {
						if c, ok := conn.(*connection); ok {
							dialled.Store(c)
						}
						if tc.during == "dial" {
							if err := wait(ctx); err != nil {
								return err
							}
						}
						return dial(context.WithoutCancel(ctx), conn)
					},
					Authenticate: func(ctx context.Context, _ Connection) error {
						if tc.during == "login" {
							return wait(ctx)
						}
						return nil
					},
				})
				m.SetCanUseAuthenticatedEndpoints(true)
				require.NoError(t, connectRequired(t, m), "connect must not error")
				ws := m.connectionManager[1]
				ws.downSince = time.Now()
				result := make(chan error, 1)
				go func() { result <- tryOptional(t, m) }()
				synctest.Wait()
				require.Empty(t, result, "the attempt must be waiting for its server")

				started := time.Now()
				require.NoError(t, m.Shutdown(), "Shutdown must not error")
				assert.Equal(t, tc.outlasts, time.Since(started), "shutting down should end the attempt's context, then wait for the attempt")
				assert.Zero(t, ws.readers.Load(), "shutting down should wait for the attempt's reader")
				require.NoError(t, <-result, "an attempt a shutdown ended must not be a failure")
				synctest.Wait()
				assert.Zero(t, open.Load(), "neither connection should be left open")
				conn := dialled.Load()
				require.NotNil(t, conn, "the attempt must have dialled")
				assert.False(t, conn.IsConnected(), "an attempt a shutdown ended should leave its connection down")
				assert.Nil(t, ws.optionalAttempt, "the attempt should be over")
				assert.Empty(t, ws.connections, "an attempt a shutdown ended should keep no connection")
				assert.Empty(t, m.connections, "the manager should track no connection")
				requireNoConnectionReport(t, m)
			})
		})
	}

	t.Run("an attempt a restart ended leaves the next one alone", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			answer := make(chan struct{})
			var logins atomic.Int32
			m, _, open := newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true, Authenticate: func(ctx context.Context, _ Connection) error {
				logins.Add(1)
				return awaitAnswer(ctx, answer)
			}})
			m.SetCanUseAuthenticatedEndpoints(true)
			require.NoError(t, connectRequired(t, m), "connect must not error")
			ws := m.connectionManager[1]
			result := make(chan error, 1)
			go func() { result <- tryOptional(t, m) }()
			synctest.Wait()
			m.m.Lock()
			err := m.restart(t.Context())
			next := ws.optionalAttempt
			m.m.Unlock()
			require.NoError(t, err, "restart must not error")
			require.NotNil(t, next, "restarting the websocket must try the optional setup again at once")
			require.NoError(t, <-result, "an attempt a restart ended must not be a failure")
			synctest.Wait()
			assert.Equal(t, int32(2), logins.Load(), "the next attempt should log in")
			assert.Same(t, next, ws.optionalAttempt, "the attempt that was ended should leave the next one under way")
			close(answer)
			synctest.Wait()
			assert.True(t, requireManagedConnection(t, m, "optional").IsConnected(), "the next attempt should establish the optional connection")
			assert.Equal(t, int64(2), open.Load(), "the server should hold the required and the optional connection")
		})
	})

	for _, login := range []bool{true, false} {
		t.Run("authentication switched off by the dial of an authenticated only setup, with a login "+strconv.FormatBool(login), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var dials, logins atomic.Int32
				var m *Manager
				var dial func(context.Context, Connection) error
				setup := &ConnectionSetup{
					MessageFilter: "optional", Optional: true, AuthenticatedOnly: true,
					Connector: func(ctx context.Context, conn Connection) error {
						if dials.Add(1) == 1 {
							m.SetCanUseAuthenticatedEndpoints(false)
						}
						return dial(ctx, conn)
					},
				}
				if login {
					setup.Authenticate = func(context.Context, Connection) error { logins.Add(1); return nil }
				}
				m, dial, open := newOptionalTestManager(t, setup)
				m.SetCanUseAuthenticatedEndpoints(true)
				require.NoError(t, connectRequired(t, m), "connect must not error")
				ws := m.connectionManager[1]
				ws.downSince = time.Now()
				require.NoError(t, tryOptional(t, m), "a setup that can no longer log in must be left down rather than fail")
				synctest.Wait()
				assert.Equal(t, int64(1), open.Load(), "the connection that can no longer log in should be closed")
				_, err := m.GetConnection("optional")
				assert.ErrorIs(t, err, ErrNotConnected, "no connection should be kept without a login")
				assert.Zero(t, logins.Load(), "nothing should log in once authentication is off")
				requireNoConnectionReport(t, m)

				m.SetCanUseAuthenticatedEndpoints(true)
				require.NoError(t, tryOptional(t, m), "connectOptional must not error")
				assert.Equal(t, int32(1), dials.Load(), "the next attempt should wait for its retry")
				time.Sleep(optionalConnectionRetryDelay)
				require.NoError(t, tryOptional(t, m), "connectOptional must not error")
				assert.True(t, requireManagedConnection(t, m, "optional").IsConnected(), "the setup should connect once authentication is back")
				if login {
					assert.Equal(t, int32(1), logins.Load(), "the connection kept should log in")
				}
				exp := ConnectionRestored{URL: setup.URL, MessageFilter: "optional", Subscriptions: ws.subscriptions.List(), Downtime: optionalConnectionRetryDelay}
				assert.Equal(t, exp, requireConnectionReport[ConnectionRestored](t, m), "the setup should be reported restored once it has a connection")
			})
		})
	}

	errCloseFault := errors.New("close fault")
	for _, tc := range []struct {
		name string
		dial bool
		// readFault has the connection the connector dialled see a read fault, which leaves it not connected
		readFault bool
		connErr   error
		login     func(Connection) error
		closeErr  error
		want      []error
	}{
		{name: "connector failing before it dials", connErr: errRefused, want: []error{common.ErrFatal, errRefused}},
		{name: "connector failing after it dials", dial: true, connErr: errConnectionFault, want: []error{common.ErrFatal, errConnectionFault}},
		{name: "connector returning after a read fault on the connection it dialled", dial: true, readFault: true, want: []error{common.ErrFatal, ErrNotConnected}},
		{name: "login refused", dial: true, login: func(Connection) error { return errConnectionFault }, want: []error{common.ErrFatal, errFailedToAuthenticate, errConnectionFault}},
		{name: "login refused on a connection already closed", dial: true, login: func(conn Connection) error { return common.AppendError(errRefused, conn.Shutdown()) }, want: []error{common.ErrFatal, errFailedToAuthenticate, errRefused}},
		{name: "login refused with a failure to close the connection", dial: true, login: func(Connection) error { return errRefused }, closeErr: errCloseFault, want: []error{common.ErrFatal, errFailedToAuthenticate, errRefused, errCloseFault}},
		{name: "connection shut down during its login", dial: true, login: func(conn Connection) error { return conn.Shutdown() }, want: []error{ErrNotConnected}},
	} {
		t.Run(tc.name+" releases the connection", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				_, dialer, optionalOpen := newConnectionCountingServer(t)
				failToClose(dialer, tc.closeErr)
				var dialled *connection
				optional := &ConnectionSetup{
					MessageFilter: "optional", Optional: true,
					Connector: func(ctx context.Context, conn Connection) error {
						var ok bool
						if dialled, ok = conn.(*connection); !ok {
							return common.GetTypeAssertError("*connection", conn)
						}
						if tc.dial {
							if err := conn.Dial(ctx, dialer, nil, nil); err != nil {
								return err
							}
						}
						if tc.readFault {
							dialled.setConnectedStatus(false)
						}
						return tc.connErr
					},
				}
				if tc.login != nil {
					optional.Authenticate = func(_ context.Context, conn Connection) error { return tc.login(conn) }
				}
				m, _, _ := newOptionalTestManager(t, optional)
				m.SetCanUseAuthenticatedEndpoints(true)
				require.NoError(t, connectRequired(t, m), "connect must not error")
				ws := m.connectionManager[1]
				ws.downSince = time.Now()
				err := tryOptional(t, m)
				for _, want := range tc.want {
					assert.ErrorIs(t, err, want, "connectOptional should return why the connection was not established")
				}
				assert.NotErrorIs(t, err, net.ErrClosed, "connectOptional should not report closing a connection already closed")
				synctest.Wait()
				assert.Zero(t, optionalOpen.Load(), "the connection should be closed")
				require.NotNil(t, dialled, "the attempt must call the connector")
				assert.False(t, dialled.IsConnected(), "the connection should be down")
				select {
				case _, ok := <-dialled.shutdown:
					assert.False(t, ok, "the connection's routines should be stopped")
				default:
					assert.Fail(t, "the connection's routines should be stopped")
				}
				assert.Empty(t, ws.connections, "the setup should track no connection")
				assert.Len(t, m.connections, 1, "the manager should track only the required connection")
				assert.Zero(t, ws.readers.Load(), "the connection should no longer be read")
				assert.True(t, m.IsConnected(), "the websocket should stay connected")
				assert.Empty(t, m.ReadMessageErrors, "the failed attempt should leave the websocket's fault queue empty")
				requireNoConnectionReport(t, m)
			})
		})
	}

	t.Run("authentication switched off as an earlier setup is released holds back a later setup", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			_, dialer, _ := newConnectionCountingServer(t)
			var m *Manager
			dialNet := dialer.NetDialContext
			dialer.NetDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
				conn, err := dialNet(ctx, network, addr)
				return &closeHookConn{Conn: conn, closing: func() { m.SetCanUseAuthenticatedEndpoints(false) }}, err
			}
			var dials atomic.Int32
			var dial func(context.Context, Connection) error
			m, dial, _ = newOptionalTestManager(t,
				&ConnectionSetup{MessageFilter: "earlier", Optional: true, Connector: func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) }},
				&ConnectionSetup{MessageFilter: "later", Optional: true, AuthenticatedOnly: true, Connector: func(ctx context.Context, conn Connection) error {
					dials.Add(1)
					return dial(ctx, conn)
				}},
			)
			m.SetCanUseAuthenticatedEndpoints(true)
			require.NoError(t, m.Connect(t.Context()), "Connect must not error")
			for _, filter := range []string{"earlier", "later"} {
				require.NoErrorf(t, requireManagedConnection(t, m, filter).Connection.NetConn().SetReadDeadline(time.Now()), "SetReadDeadline must not error for %s", filter)
			}
			time.Sleep(optionalConnectionRetryDelay)
			require.True(t, m.CanUseAuthenticatedEndpoints(), "authentication must be on until the earlier connection closes")
			require.NoError(t, tryOptional(t, m), "connectOptional must not error")
			assert.True(t, requireManagedConnection(t, m, "earlier").IsConnected(), "the earlier setup should be connected again")
			assert.Equal(t, int32(1), dials.Load(), "the later setup should not be dialled with authentication off")
		})
	})

	t.Run("a connection faulted during its login fails the attempt with its fault", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var logins atomic.Int32
			m, _, open := newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true, Authenticate: func(_ context.Context, conn Connection) error {
				if logins.Add(1) > 1 {
					return nil
				}
				return faultConnection(conn)
			}})
			m.SetCanUseAuthenticatedEndpoints(true)
			require.NoError(t, connectRequired(t, m), "connect must not error")
			err := tryOptional(t, m)
			require.ErrorIs(t, err, ErrNotConnected, "a connection that did not outlast its login must not count as established")
			assert.ErrorIs(t, err, errConnectionFault, "the failure should tell what dropped the connection")
			_, err = m.GetConnection("optional")
			assert.ErrorIs(t, err, ErrNotConnected, "the faulted connection should not be kept")
			synctest.Wait()
			assert.Equal(t, int64(1), open.Load(), "the server should hold only the required connection")
			assert.Empty(t, m.ReadMessageErrors, "the fault should leave the websocket's fault queue empty")
			time.Sleep(optionalConnectionRetryDelay)
			require.NoError(t, tryOptional(t, m), "connectOptional must not error")
			assert.True(t, requireManagedConnection(t, m, "optional").IsConnected(), "the replacement should be up")
			requireNoConnectionReport(t, m)
		})
	})

	t.Run("a websocket connecting tries only its first stream before its retry is due", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m := NewManager()
			m.useMultiConnectionManagement = true
			m.setEnabled(true)
			m.setState(connectingState)
			dials := make(map[string]int)
			var mu sync.Mutex
			for _, name := range []string{"requests", "idle", "first", "second", "third"} {
				channels := []string{name}
				if name == "idle" {
					channels = nil
				}
				m.connectionManager = append(m.connectionManager, &websocket{subscriptions: subscription.NewStore(), optionalRetryAt: time.Now().Add(optionalConnectionRetryDelay), setup: &ConnectionSetup{
					MessageFilter: name, Optional: true, SubscriptionsNotRequired: name == "requests", GenerateSubscriptions: generate(channels...),
					Connector: func(context.Context, Connection) error {
						mu.Lock()
						defer mu.Unlock()
						dials[name]++
						return errRefused
					},
					Subscriber: func(context.Context, Connection, subscription.List) error { return nil },
					Handler:    func(context.Context, Connection, []byte) error { return nil },
				}})
			}
			// The first is tried as often as a required connection would be, and the others once a retry delay, so that a
			// venue refusing every one of them is not dialled for all of them every time
			require.ErrorIs(t, tryOptional(t, m), errRefused, "the refused stream must be returned")
			assert.Equal(t, map[string]int{"first": 1}, dials, "only the first setup with a stream should be dialled while none is due")
			time.Sleep(2 * time.Second)
			require.ErrorIs(t, tryOptional(t, m), errRefused, "the refused stream must be returned")
			assert.Equal(t, map[string]int{"first": 2}, dials, "only the first stream should be dialled again while none is due")
			time.Sleep(optionalConnectionRetryDelay)
			require.ErrorIs(t, tryOptional(t, m), errRefused, "the refused streams must be returned")
			assert.Equal(t, map[string]int{"first": 3, "second": 1, "third": 1}, dials, "every stream due should be dialled, and no request connection before the websocket is connected")
		})
	})

	// newStreamTestManager returns a manager whose optional setup streams three channels, one to a connection, and the
	// dials its connector has made, which refuse the one refused names. The setup's first connector call is dial one
	newStreamTestManager := func(t *testing.T, refused int32) (m *Manager, ws *websocket, dials *atomic.Int32, open *atomic.Int64) {
		t.Helper()
		dials = new(atomic.Int32)
		var dial func(context.Context, Connection) error
		m, dial, open = newOptionalTestManager(t, &ConnectionSetup{
			MessageFilter: "streams", Optional: true, MaxSubscriptions: 1, GenerateSubscriptions: generate("one", "two", "three"),
			Connector: func(ctx context.Context, conn Connection) error {
				if dials.Add(1) == refused {
					return errRefused
				}
				return dial(ctx, conn)
			},
		})
		require.NoError(t, connectRequired(t, m), "connect must not error")
		return m, m.connectionManager[1], dials, open
	}
	missing := func(m *Manager, channel string) bool {
		return m.MissingSubscription(channel, asset.Futures, currency.NewBTCUSDT())
	}

	t.Run("one of a setup's connections refused releases the others until its retry", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, ws, dials, open := newStreamTestManager(t, 2)
			required := requireManagedConnection(t, m, "required")
			require.ErrorIs(t, tryOptional(t, m), errRefused, "the refused connection must be returned")
			assert.Equal(t, int32(2), dials.Load(), "no connection should be dialled after the one refused")
			assert.Empty(t, ws.connections, "the setup should keep none of its connections")
			assert.Zero(t, ws.subscriptions.Len(), "the setup should hold no subscription")
			synctest.Wait()
			assert.Equal(t, int64(1), open.Load(), "the server should hold only the required connection")
			for _, channel := range []string{"one", "two", "three"} {
				assert.Truef(t, missing(m, channel), "stream %s should be missing", channel)
			}
			time.Sleep(optionalConnectionRetryDelay)
			require.NoError(t, tryOptional(t, m), "connectOptional must not error")
			assert.Len(t, ws.connections, 3, "each stream should have its connection")
			assert.Equal(t, 3, ws.subscriptions.Len(), "every stream should be subscribed")
			for _, channel := range []string{"one", "two", "three"} {
				assert.Falsef(t, missing(m, channel), "stream %s should no longer be missing", channel)
			}
			assert.Same(t, required, requireManagedConnection(t, m, "required"), "the required connection should be left up")
			requireNoConnectionReport(t, m)
		})
	})

	t.Run("one of a setup's connections lost has them all replaced, for the streams it is to have by then", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, ws, dials, open := newStreamTestManager(t, 0)
			required := requireManagedConnection(t, m, "required")
			require.NoError(t, tryOptional(t, m), "connectOptional must not error")
			conns := slices.Clone(ws.connections)
			require.Len(t, conns, 3, "each stream must have its connection")
			require.NoError(t, faultConnection(conns[1]), "faulting the connection must not error")
			subs := ws.subscriptions.List()
			require.NoError(t, tryOptional(t, m), "connectOptional must not error")
			down := requireConnectionReport[ConnectionLost](t, m)
			assert.ErrorIs(t, down.Err, errConnectionFault, "the setup should be reported lost with the connection's fault")
			assert.ElementsMatch(t, subs, down.Subscriptions, "the setup should be reported lost with every stream it held")
			assert.Empty(t, ws.connections, "the setup should keep none of its connections")
			for _, conn := range conns {
				assert.True(t, connectionClosed(conn), "each of the setup's connections should be closed")
			}
			assert.True(t, missing(m, "one") && missing(m, "two") && missing(m, "three"), "every stream of the setup should be missing")
			assert.False(t, missing(m, "four"), "only what the setup streamed should be missing")
			synctest.Wait()
			assert.Equal(t, int64(1), open.Load(), "the server should hold only the required connection")

			ws.setup.GenerateSubscriptions = generate("one", "four")
			time.Sleep(optionalConnectionRetryDelay)
			require.NoError(t, tryOptional(t, m), "connectOptional must not error")
			assert.Equal(t, int32(5), dials.Load(), "a connection should be dialled for each stream the setup has now")
			assert.Len(t, ws.connections, 2, "each stream the setup has now should have its connection")
			up := requireConnectionReport[ConnectionRestored](t, m)
			assert.ElementsMatch(t, ws.subscriptions.List(), up.Subscriptions, "the setup should be reported restored with its streams")
			assert.Len(t, up.Subscriptions, 2, "only the streams the setup has now should be subscribed")
			assert.False(t, missing(m, "one") || missing(m, "two") || missing(m, "four"), "no stream should be missing once the setup is up")
			assert.Same(t, required, requireManagedConnection(t, m, "required"), "the required connection should be left up")
			assert.True(t, required.IsConnected(), "the required connection should stay connected")
			requireNoConnectionReport(t, m)
		})
	})

	t.Run("a refused subscription is returned with its connection kept", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, ws, dials, _ := newStreamTestManager(t, 0)
			subscriber := ws.setup.Subscriber
			ws.setup.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
				if subs[0].Channel == "two" {
					return errDastardlyReason
				}
				return subscriber(ctx, conn, subs)
			}
			err := tryOptional(t, m)
			require.ErrorIs(t, err, errDastardlyReason, "the refused subscription must be returned")
			assert.ErrorIs(t, err, ErrSubscriptionFailure, "the failure should be the subscription's")
			assert.NotErrorIs(t, err, common.ErrFatal, "a refused subscription should not fail the connection")
			assert.ErrorContains(t, err, "subscription error on [conn:2] [URL:"+ws.setup.URL+"]", "the failure should name its setup's number and URL")
			assert.Len(t, ws.connections, 3, "every connection should be kept")
			assert.Equal(t, 2, ws.subscriptions.Len(), "the other streams should be subscribed")
			time.Sleep(optionalConnectionRetryDelay)
			ws.setup.AuthenticatedOnly = true
			for _, enabled := range []bool{false, true} {
				m.SetCanUseAuthenticatedEndpoints(enabled)
				require.NoError(t, tryOptional(t, m), "connectOptional must not error")
				assert.Equal(t, int32(3), dials.Load(), "a setup whose connections are up should not be dialled again")
				assert.Equal(t, enabled, missing(m, "two"), "a refused stream should be missing whenever the setup can log in")
			}
		})
	})

	for _, readFault := range []bool{false, true} {
		t.Run("a connection is tracked, read and logged in under a context that ends with it, a read fault "+strconv.FormatBool(readFault), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				dials, logins, reads := make(chan context.Context, 2), make(chan context.Context, 2), make(chan context.Context, 2)
				var dialConn, loginConn, readConn Connection
				var read string
				var dial func(context.Context, Connection) error
				m, dial, open := newOptionalTestManager(t, &ConnectionSetup{
					MessageFilter: "optional", Optional: true,
					Connector: func(ctx context.Context, conn Connection) error {
						dialConn = conn
						dials <- ctx
						if err := dial(ctx, conn); err != nil {
							return err
						}
						conn.SetupPingHandler(request.Unset, PingHandler{MessageType: gws.TextMessage, Message: []byte("ping"), Delay: 24 * time.Hour})
						return nil
					},
					Authenticate: func(ctx context.Context, conn Connection) error {
						loginConn = conn
						logins <- ctx
						return nil
					},
					Handler: func(ctx context.Context, conn Connection, message []byte) error {
						readConn, read = conn, string(message)
						reads <- ctx
						return nil
					},
				})
				m.SetCanUseAuthenticatedEndpoints(true)
				require.NoError(t, connectRequired(t, m), "connect must not error")
				ws := m.connectionManager[1]
				ws.downSince = time.Now().Add(-time.Minute)
				started := time.Now()
				require.NoError(t, tryOptional(t, m), "connectOptional must not error")
				conn := requireManagedConnection(t, m, "optional")
				assert.Equal(t, []Connection{conn}, ws.connections, "the setup should track the connection")
				assert.Same(t, ws, m.connections[conn], "the manager should track the connection as the setup's")
				assert.Len(t, m.connections, 2, "the manager should track the required and the optional connection")
				assert.Equal(t, time.Minute, requireConnectionReport[ConnectionRestored](t, m).Downtime, "the setup should be reported restored")

				require.Len(t, dials, 1, "the connection must be dialled once")
				require.Len(t, logins, 1, "the connection must log in once")
				dialCtx, loginCtx := <-dials, <-logins
				deadline, bounded := dialCtx.Deadline()
				assert.True(t, bounded, "the dial should be bounded")
				assert.Equal(t, started.Add(optionalConnectionDialTimeout), deadline, "the dial should be bounded by the optional dial timeout")
				_, bounded = loginCtx.Deadline()
				assert.False(t, bounded, "the login should not be bounded by the dial's timeout")
				assert.Same(t, conn, dialConn, "the connector should dial the connection kept")
				assert.Same(t, conn, loginConn, "the login should be the connection kept's")

				require.NoError(t, conn.SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("echo")), "SendRawMessage must not error")
				var readCtx context.Context
				select {
				case readCtx = <-reads:
				case <-time.After(time.Minute):
					require.Fail(t, "the connection's reader must handle the echo")
				}
				assert.Equal(t, "echo", read, "the connection's reader should handle its messages")
				assert.Same(t, conn, readConn, "the connection's reader should handle the connection kept's messages")
				assert.NoError(t, readCtx.Err(), "the reader's context should be live while the connection is up")
				assert.NoError(t, loginCtx.Err(), "the login's context should be live while the connection is up")
				assert.Equal(t, int32(1), ws.readers.Load(), "the connection's reader should be running")
				assert.False(t, conn.readerReturned.Load(), "the connection's reader should not be taken as returned while it runs")
				select {
				case <-conn.shutdown:
					assert.Fail(t, "the connection's routines should run until it is shut down")
				default:
				}

				if readFault {
					require.NoError(t, conn.Connection.NetConn().SetReadDeadline(time.Now().Add(-time.Second)), "SetReadDeadline must not error")
					synctest.Wait()
					assert.True(t, conn.readerReturned.Load(), "the connection's reader should return once its read fails")
					assert.False(t, conn.IsConnected(), "the failed read should leave the connection down")
					require.Len(t, conn.readMessageErrors, 1, "the failed read must leave its fault for the connection monitor")
					assert.ErrorIs(t, <-conn.readMessageErrors, errConnectionFault, "the failed read should leave a connection fault")
					assert.Empty(t, m.ReadMessageErrors, "the failed read should leave the websocket's fault queue empty")
				}
				require.NoError(t, conn.Shutdown(), "Shutdown must not error")
				synctest.Wait()
				assert.True(t, conn.readerReturned.Load(), "the connection's reader should return once it is shut down")
				assert.Zero(t, ws.readers.Load(), "nothing should be read for the setup any longer")
				assert.ErrorIs(t, readCtx.Err(), context.Canceled, "the reader's context should end with the connection")
				assert.ErrorIs(t, loginCtx.Err(), context.Canceled, "the login's context should end with the connection")
				select {
				case _, ok := <-conn.shutdown:
					assert.False(t, ok, "shutting the connection down should stop its routines")
				default:
					assert.Fail(t, "shutting the connection down should stop its routines")
				}
				select {
				case <-m.ShutdownC:
					assert.Fail(t, "shutting the connection down should leave the websocket's routines running")
				default:
				}
				assert.Equal(t, int64(1), open.Load(), "the server should hold only the required connection")
			})
		})
	}
}

func TestOptionalConnectionFirstDialBounded(t *testing.T) {
	t.Parallel()
	// A host that accepts an optional connection and stalls its handshake must not hold the connections set up after it
	// back for a whole handshake timeout, so the first dial is bounded as the connection monitor's retries are
	m := NewManager()
	setup := newDefaultSetup()
	setup.UseMultiConnectionManagement = true
	setup.ExchangeConfig.ConnectionMonitorDelay = time.Hour
	require.NoError(t, m.Setup(setup), "Setup must not error")
	errStalled := errors.New("handshake stalled")
	var deadline time.Time
	var bounded bool
	require.NoError(t, m.SetupNewConnection(&ConnectionSetup{
		URL: "wss://optional.invalid", MessageFilter: "optional", Optional: true, SubscriptionsNotRequired: true,
		Handler: func(context.Context, Connection, []byte) error { return nil },
		Connector: func(ctx context.Context, _ Connection) error {
			deadline, bounded = ctx.Deadline()
			return errStalled
		},
	}), "SetupNewConnection must not error")
	t.Cleanup(func() {
		if m.IsEnabled() {
			assert.NoError(t, m.Disable(), "Disable should not error")
		}
		if err := m.Shutdown(); err != nil {
			assert.ErrorIs(t, err, ErrNotConnected, "Shutdown should only fail once the monitor has shut the websocket down")
		}
	})
	called := time.Now()
	err := m.Connect(t.Context())
	returned := time.Now()
	assert.ErrorIs(t, err, errStalled, "Connect should report the optional connection's failure")
	require.True(t, bounded, "the optional connection's first dial must have a deadline")
	assert.WithinRange(t, deadline, called.Add(optionalConnectionDialTimeout), returned.Add(optionalConnectionDialTimeout), "the first dial should be bounded as the retries are")
	assert.Less(t, deadline.Sub(called), defaultHandshakeTimeout, "the first dial should end before a whole handshake timeout")
}

// newOptionalTestManager returns a manager with a required setup, then the given optional ones, along with the connector
// that dials their echo server, which a setup without one of its own is given, and the number of connections the server
// holds open. Only a setup that generates subscriptions takes any, which it subscribes unless it has a subscriber of its
// own. It must be called in a synctest bubble, whose cleanup outlasts the connection monitor
func newOptionalTestManager(t *testing.T, optional ...*ConnectionSetup) (m *Manager, dial func(context.Context, Connection) error, open *atomic.Int64) {
	t.Helper()
	mockURL, dialer, open := newConnectionCountingServer(t)
	dial = func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) }
	m = NewManager()
	setup := newDefaultSetup()
	setup.UseMultiConnectionManagement = true
	setup.ExchangeConfig.ConnectionMonitorDelay = 24 * time.Hour
	setup.ExchangeConfig.WebsocketTrafficTimeout = 24 * time.Hour
	require.NoError(t, m.Setup(setup), "Setup must not error")
	t.Cleanup(func() {
		m.setEnabled(false)
		if err := m.Shutdown(); err != nil {
			assert.ErrorIs(t, err, ErrNotConnected, "Shutdown should only fail with the websocket disconnected")
		}
		// The connection monitor exits at its next check, which the bubble must reach before it ends
		time.Sleep(2 * setup.ExchangeConfig.ConnectionMonitorDelay)
		assert.Zero(t, open.Load(), "every connection the case dialled should close")
	})
	for _, s := range append([]*ConnectionSetup{{MessageFilter: "required"}}, optional...) {
		s.URL, s.SubscriptionsNotRequired = fmt.Sprintf("%s?setup=%v", mockURL, s.MessageFilter), s.GenerateSubscriptions == nil
		if s.Subscriber == nil {
			s.Subscriber = func(_ context.Context, conn Connection, subs subscription.List) error {
				return m.AddSuccessfulSubscriptions(conn, subs...)
			}
		}
		s.Unsubscriber = func(_ context.Context, conn Connection, subs subscription.List) error {
			return m.RemoveSubscriptions(conn, subs...)
		}
		if s.Connector == nil {
			s.Connector = dial
		}
		if s.Handler == nil {
			s.Handler = func(context.Context, Connection, []byte) error { return nil }
		}
		require.NoErrorf(t, m.SetupNewConnection(s), "SetupNewConnection must not error for %v", s.MessageFilter)
	}
	return m, dial, open
}

// newRefusedOptionalTestManager returns a manager whose one optional connection is always refused with
// errDastardlyReason, along with the number of times it is dialled. It must be called in a synctest bubble
func newRefusedOptionalTestManager(t *testing.T) (m *Manager, dials *atomic.Int32) {
	t.Helper()
	dials = new(atomic.Int32)
	m, _, _ = newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true, Connector: func(context.Context, Connection) error {
		dials.Add(1)
		return errDastardlyReason
	}})
	return m, dials
}

// awaitAnswer stands in for a server that answers once answer is closed. It gives up when ctx ends or after an hour, so
// that a case waiting for it in error fails: the connection monitor keeps a bubble's clock moving, so nothing else
// would
func awaitAnswer(ctx context.Context, answer <-chan struct{}) error {
	select {
	case <-answer:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Hour):
		return errors.New("server did not answer")
	}
}

// watchedKey is an ExactKey that runs seen as another key is compared with it, while the store that has it is locked
type watchedKey struct {
	subscription.ExactKey
	seen func()
}

func (k *watchedKey) GetSubscription() *subscription.Subscription {
	k.seen()
	return k.Subscription
}

// watched returns a subscription whose key runs seen the first time that another is compared with it
func watched(seen func()) *subscription.Subscription {
	s := &subscription.Subscription{Channel: "watched"}
	s.SetKey(&watchedKey{Subscription: s, seen: sync.OnceFunc(seen)})
	return s
}

func requireManagedConnection(t *testing.T, m *Manager, filter string) *connection {
	t.Helper()
	found, err := m.GetConnection(filter)
	require.NoErrorf(t, err, "GetConnection must find a connection for %s", filter)
	conn, ok := found.(*connection)
	require.Truef(t, ok, "GetConnection must return a managed connection for %s", filter)
	return conn
}

func generate(channels ...string) func(context.Context) (subscription.List, error) {
	return func(context.Context) (subscription.List, error) {
		subs := make(subscription.List, len(channels))
		for i, channel := range channels {
			subs[i] = &subscription.Subscription{Channel: channel, Asset: asset.Futures}
		}
		return subs, nil
	}
}

// withoutRequired leaves m's required setup nothing to stream, so that only its optional ones connect
func withoutRequired(m *Manager) {
	setup := m.connectionManager[0].setup
	setup.SubscriptionsNotRequired, setup.GenerateSubscriptions = false, generate()
}

// connectRequired connects m, whose required setup makes a connection, without trying its optional setups
func connectRequired(t *testing.T, m *Manager) error {
	t.Helper()
	m.m.Lock()
	defer m.m.Unlock()
	return m.connect(t.Context(), t.Context(), new(common.ErrorCollector))
}

// tryOptional tries the optional setups that are due an attempt and returns their failures once every attempt is over
func tryOptional(t *testing.T, m *Manager) error {
	t.Helper()
	var optional common.ErrorCollector
	m.m.Lock()
	m.connectOptional(t.Context(), &optional)
	m.m.Unlock()
	return optional.Collect()
}

type callerKey struct{}

// callerContext returns a context with a value and a deadline, which is short of the limit on an optional dial, and
// inherits, which reports whether another context has both
func callerContext(t *testing.T) (ctx context.Context, inherits func(context.Context) bool) {
	t.Helper()
	deadline := time.Now().Add(optionalConnectionDialTimeout / 2)
	ctx, cancel := context.WithDeadline(context.WithValue(t.Context(), callerKey{}, "caller"), deadline)
	t.Cleanup(cancel)
	return ctx, func(other context.Context) bool {
		got, ok := other.Deadline()
		return ok && got.Equal(deadline) && fromCaller(other)
	}
}

// fromCaller reports whether ctx has the value of callerContext's context, which is all that an optional connection's
// inherits, as the connection outlives the call that makes it
func fromCaller(ctx context.Context) bool {
	return ctx.Value(callerKey{}) == "caller"
}

// faultConnection closes a managed connection's socket, as its peer going away does, and waits for its reader to relay
// the fault. Its caller must be in a synctest bubble
func faultConnection(managed Connection) error {
	conn, ok := managed.(*connection)
	if !ok {
		return common.GetTypeAssertError("*connection", managed)
	}
	err := conn.Connection.NetConn().Close()
	synctest.Wait()
	return err
}

// connectionClosed reports whether a managed connection is down with its socket closed
func connectionClosed(managed Connection) bool {
	conn, ok := managed.(*connection)
	return ok && !conn.IsConnected() && errors.Is(conn.Connection.NetConn().Close(), net.ErrClosed)
}

// hasReturned reports whether done, closed as a routine returns, has been closed
func hasReturned(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

func lockFree(m *Manager) bool {
	if !m.m.TryLock() {
		return false
	}
	m.m.Unlock()
	return true
}

// returnAtOnce calls fn, checks that it returns without waiting and gives its result. Its caller must be in a synctest
// bubble. fn has a goroutine of its own, as a call that waits for an optional connection's attempt while the websocket's
// lock is held never returns
func returnAtOnce[T any](t *testing.T, fn func() T) <-chan T {
	t.Helper()
	result := make(chan T, 1)
	go func() { result <- fn() }()
	synctest.Wait()
	assert.Len(t, result, 1, "the call should not wait for the optional connection")
	return result
}

func TestManagerRetryOptional(t *testing.T) {
	// Not parallel: the logger captured is process-wide
	// newLockedManager returns a manager marked connected with one setup, whose dials it counts, and with its lock held
	// until unlock is called. No test using it may be in a synctest bubble, which cannot wait on a lock
	newLockedManager := func(t *testing.T, optional bool) (m *Manager, dials *atomic.Int32, unlock func()) {
		t.Helper()
		dials = new(atomic.Int32)
		m = NewManager()
		m.useMultiConnectionManagement = true
		m.setEnabled(true)
		m.setState(connectedState)
		m.connectionManager = []*websocket{{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{
			Optional: optional, SubscriptionsNotRequired: true, Handler: func(context.Context, Connection, []byte) error { return nil },
			Connector: func(context.Context, Connection) error {
				dials.Add(1)
				return errDastardlyReason
			},
		}}}
		m.m.Lock()
		unlock = sync.OnceFunc(m.m.Unlock)
		t.Cleanup(unlock)
		return m, dials, unlock
	}

	t.Run("a websocket without optional connections leaves its lock alone", func(t *testing.T) {
		m, dials, _ := newLockedManager(t, false)
		returned := make(chan struct{})
		go func() {
			m.retryOptional(t.Context())
			close(returned)
		}()
		select {
		case <-returned:
			assert.Zero(t, dials.Load(), "a required connection should not be dialled")
		case <-time.After(5 * time.Second):
			assert.Fail(t, "retryOptional should not wait on the websocket's lock")
		}
	})

	t.Run("a websocket with an optional connection waits for its lock", func(t *testing.T) {
		m, dials, unlock := newLockedManager(t, true)
		returned := make(chan struct{})
		go func() {
			m.retryOptional(t.Context())
			close(returned)
		}()
		assert.Never(t, func() bool { return dials.Load() != 0 }, 50*time.Millisecond, 5*time.Millisecond, "nothing should be dialled while the websocket's lock is held")
		unlock()
		select {
		case <-returned:
		case <-time.After(5 * time.Second):
			require.Fail(t, "retryOptional must return once the websocket's lock is free")
		}
		assert.Eventually(t, func() bool { return dials.Load() == 1 }, 5*time.Second, 5*time.Millisecond, "the optional connection should be dialled once the lock is free")
	})

	for _, verbose := range []bool{false, true} {
		t.Run("a slow server that refuses a connection, verbose "+strconv.FormatBool(verbose), func(t *testing.T) {
			logged := logtest.CaptureText(t, t.Name())
			synctest.Test(t, func(t *testing.T) {
				answer := make(chan struct{})
				ctx, _ := callerContext(t)
				var dials atomic.Int32
				m, _, _ := newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true, Connector: func(ctx context.Context, _ Connection) error {
					dials.Add(1)
					assert.True(t, fromCaller(ctx), "the attempt's context should come from the caller's")
					return common.AppendError(awaitAnswer(ctx, answer), errDastardlyReason)
				}})
				m.exchangeName, m.verbose = t.Name(), verbose
				require.NoError(t, connectRequired(t, m), "connect must not error")
				connecting := len(logged()) // What connecting logs when verbose
				require.True(t, <-returnAtOnce(t, func() bool {
					m.retryOptional(ctx)
					return lockFree(m)
				}), "retryOptional must release the websocket's lock")
				require.Equal(t, int32(1), dials.Load(), "the optional connection must be dialled")
				assert.Len(t, logged(), connecting, "nothing should be logged while the attempt is under way")
				close(answer)
				synctest.Wait()
				var want []logtest.Line
				if verbose {
					want = []logtest.Line{{Header: "[DEBUG]", SubLogger: "WEBSOCKET", Message: t.Name() + " websocket: cannot connect to optional [conn:2] [URL:" + m.connectionManager[1].setup.URL + "]: " + common.ErrFatal.Error() + ": " + errDastardlyReason.Error() + ", retrying in 30s"}}
				}
				assert.Equal(t, want, logged()[connecting:], "a failed retry should be logged only when verbose")
			})
		})
	}

	t.Run("a lost connection is released and reported though the context has ended", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			m, _, _ := newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true})
			require.NoError(t, m.Connect(t.Context()), "Connect must not error")
			require.NoError(t, requireManagedConnection(t, m, "optional").Connection.NetConn().Close(), "closing the optional connection's socket must not error")
			synctest.Wait()
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			m.retryOptional(ctx)
			_, err := m.GetConnection("optional")
			assert.ErrorIs(t, err, ErrNotConnected, "the lost connection should no longer be found")
			assert.Equal(t, "optional", requireConnectionReport[ConnectionLost](t, m).MessageFilter, "the connection should be reported lost")
			requireNoConnectionReport(t, m)
		})
	})

	t.Run("a connection established logs no failure", func(t *testing.T) {
		logged := logtest.CaptureText(t, t.Name())
		synctest.Test(t, func(t *testing.T) {
			m, _, _ := newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true})
			m.exchangeName, m.verbose = t.Name(), true
			require.NoError(t, connectRequired(t, m), "connect must not error")
			m.retryOptional(t.Context())
			synctest.Wait()
			conn := requireManagedConnection(t, m, "optional")
			assert.True(t, conn.IsConnected(), "the optional connection should be up")
			for _, line := range logged() {
				assert.NotContains(t, line.Message, "retrying in", "no retry should be logged for a connection that is up")
			}
		})
	})

	for _, tc := range []struct {
		name string
		// refused has the server refuse the subscription, and partial has the exchange fail to generate all of them, or
		// any if there is nothing left to stream
		refused, partial, nothing bool
		// lines is how often two tries at the setup log the failure, which one that leaves its connection up does once
		lines int
	}{
		{name: "a subscription refused", refused: true, lines: 1},
		{name: "a subscription not generated", partial: true, lines: 1},
		{name: "no subscription generated", partial: true, nothing: true, lines: 2},
	} {
		t.Run(tc.name+" is logged though not verbose", func(t *testing.T) {
			logged := logtest.CaptureText(t, t.Name())
			failure := fmt.Errorf("%w: %s", ErrSubscriptionPartial, t.Name())
			if tc.refused {
				failure = errors.New("refused " + t.Name())
			}
			synctest.Test(t, func(t *testing.T) {
				var m *Manager
				m, _, _ = newOptionalTestManager(t, &ConnectionSetup{
					MessageFilter: "optional", Optional: true,
					GenerateSubscriptions: func(ctx context.Context) (subscription.List, error) {
						subs, err := generate("one")(ctx)
						if tc.nothing {
							subs = nil
						}
						if tc.partial {
							err = failure
						}
						return subs, err
					},
					Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
						if tc.refused {
							return failure
						}
						return m.AddSuccessfulSubscriptions(conn, subs...)
					},
				})
				require.NoError(t, connectRequired(t, m), "connect must not error")
				for range 2 {
					m.retryOptional(t.Context())
					time.Sleep(optionalConnectionRetryDelay)
				}
				if tc.nothing {
					_, err := m.GetConnection("optional")
					assert.ErrorIs(t, err, ErrNotConnected, "a setup with nothing to stream should have no connection")
				} else {
					assert.True(t, requireManagedConnection(t, m, "optional").IsConnected(), "the connection should be kept")
				}
				assert.Equal(t, tc.refused, m.MissingSubscription("one", asset.Futures, currency.NewBTCUSDT()), "only a subscription refused should be missing")
				message := "subscription error on [conn:2] [URL:" + m.connectionManager[1].setup.URL + "]: " + failure.Error() + " "
				if tc.refused {
					message = "subscription error on [conn:2] [URL:" + m.connectionManager[1].setup.URL + "]: " + ErrSubscriptionFailure.Error() + ": " + failure.Error() + " "
				}
				assert.Equal(t, slices.Repeat([]logtest.Line{{Header: "[ERROR]", SubLogger: "WEBSOCKET", Message: message}}, tc.lines), logged(), "the failure should be logged by each try that meets it")
			})
		})
	}

	for _, due := range []bool{false, true} {
		t.Run("a websocket whose last stream can no longer log in stays connected without it, with a retry due "+strconv.FormatBool(due), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m, _, _ := newOptionalTestManager(t, &ConnectionSetup{
					MessageFilter: "private", Optional: true, AuthenticatedOnly: true, GenerateSubscriptions: generate("account"),
					Authenticate: func(context.Context, Connection) error { return nil },
				})
				withoutRequired(m)
				m.SetCanUseAuthenticatedEndpoints(true)
				require.NoError(t, m.Connect(t.Context()), "Connect must not error")
				missing := func() bool { return m.MissingSubscription("account", asset.Futures, currency.NewBTCUSDT()) }
				m.SetCanUseAuthenticatedEndpoints(false)
				require.NoError(t, faultConnection(requireManagedConnection(t, m, "private")), "faulting the connection must not error")
				if due {
					time.Sleep(optionalConnectionRetryDelay)
				}
				for range 2 {
					m.retryOptional(t.Context())
					assert.True(t, m.IsConnected(), "a websocket without a stream it could have should stay connected")
					assert.False(t, missing(), "a stream it cannot have should not be missing")
				}
				m.SetCanUseAuthenticatedEndpoints(true)
				assert.True(t, missing(), "a stream it can have again should be missing")
				m.retryOptional(t.Context())
				synctest.Wait()
				assert.Equal(t, due, m.IsConnected(), "a websocket without its only stream should be disconnected until the monitor tries it")
				assert.Equal(t, !due, missing(), "the stream should be missing until it is connected")
			})
		})
	}

	for _, tc := range []struct {
		name string
		// requests has a connection for requests stay up beside the streams lost, and due has the streams due their retry
		// as they are found lost
		requests, due bool
		connected     bool
	}{
		{name: "nothing else connected"},
		{name: "nothing else connected and a retry due", due: true, connected: true},
		{name: "a connection for requests up", requests: true, connected: true},
	} {
		t.Run("a websocket that lost its streams, with "+tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var held atomic.Bool
				var dial func(context.Context, Connection) error
				connector := func(ctx context.Context, conn Connection) error {
					if held.Load() {
						return awaitAnswer(ctx, nil)
					}
					return dial(ctx, conn)
				}
				setups := []*ConnectionSetup{
					{MessageFilter: "first", Optional: true, GenerateSubscriptions: generate("one"), Connector: connector},
					{MessageFilter: "second", Optional: true, GenerateSubscriptions: generate("two"), Connector: connector},
					{MessageFilter: "idle", Optional: true, GenerateSubscriptions: generate(), Connector: connector},
				}
				if tc.requests {
					setups = append(setups, &ConnectionSetup{MessageFilter: "requests", Optional: true})
				}
				m, dial, _ := newOptionalTestManager(t, setups...)
				withoutRequired(m)
				require.NoError(t, m.Connect(t.Context()), "Connect must not error")
				retryAt := time.Now().Add(optionalConnectionRetryDelay)
				if tc.due {
					time.Sleep(optionalConnectionRetryDelay)
				}
				held.Store(true)
				first := requireManagedConnection(t, m, "first")
				require.NoError(t, faultConnection(first), "faulting the first connection must not error")
				m.retryOptional(t.Context())
				require.True(t, m.IsConnected(), "the websocket must stay connected while one of its streams is up")
				require.NoError(t, faultConnection(requireManagedConnection(t, m, "second")), "faulting the second connection must not error")
				m.retryOptional(t.Context())
				assert.Equal(t, tc.connected, m.IsConnected(), "the websocket should be disconnected once nothing is connected and nothing is being tried")
				assert.Len(t, drainReports(m), 2, "each setup should be reported lost once")
				if tc.connected {
					m.retryOptional(t.Context())
					assert.True(t, m.IsConnected(), "the websocket should stay connected while its streams are being tried")
					return
				}
				for _, ws := range m.connectionManager[1:] {
					assert.Equal(t, retryAt, ws.optionalRetryAt, "the setups' retries should be left alone")
				}
				shutdownC := m.ShutdownC
				m.retryOptional(t.Context())
				assert.Equal(t, shutdownC, m.ShutdownC, "a websocket disconnected by then should not be disconnected again")
				held.Store(false)
				m.reconnect(t.Context())
				synctest.Wait()
				assert.True(t, m.IsConnected(), "the websocket should be connected again with its first stream")
				assert.True(t, requireManagedConnection(t, m, "first").IsConnected(), "the first stream should be tried at once")
				_, err := m.GetConnection("second")
				assert.ErrorIs(t, err, ErrNotConnected, "the others should wait for their own retry")
				assert.False(t, m.MissingSubscription("one", asset.Futures, currency.NewBTCUSDT()), "the first stream should no longer be missing")
				assert.True(t, m.MissingSubscription("two", asset.Futures, currency.NewBTCUSDT()), "a stream that waits for its retry should still be missing")
				time.Sleep(time.Until(retryAt))
				m.retryOptional(t.Context())
				synctest.Wait()
				assert.True(t, requireManagedConnection(t, m, "second").IsConnected(), "the others should be connected once their retry is due")
			})
		})
	}

	t.Run("a websocket with nothing to stream stays connected", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			m, _, _ := newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true, GenerateSubscriptions: generate()})
			withoutRequired(m)
			require.NoError(t, m.Connect(t.Context()), "Connect must not error")
			m.retryOptional(t.Context())
			assert.True(t, m.IsConnected(), "a websocket missing nothing should stay connected")
		})
	})

	t.Run("a failure to disconnect a websocket that lost its streams is logged", func(t *testing.T) {
		m := NewManager()
		m.exchangeName = t.Name()
		m.useMultiConnectionManagement = true
		m.setEnabled(true)
		m.setState(connectedState)
		logged := logtest.CaptureText(t, t.Name())
		m.connectionManager = []*websocket{{subscriptions: subscription.NewStore(), missing: subscription.List{{Channel: "one"}}, optionalRetryAt: time.Now().Add(time.Hour), setup: &ConnectionSetup{Optional: true}}}
		m.Conn = &struct{ *connection }{new(connection)}
		m.retryOptional(t.Context())
		require.Len(t, logged(), 1, "the failure must be logged once")
		assert.Contains(t, logged()[0].Message, common.ErrTypeAssertFailure.Error(), "the failure should be logged with its reason")
	})
}

func TestManagerReleaseLostOptional(t *testing.T) {
	// Not parallel: the logger captured is process-wide
	errCloseFault := errors.New("close fault")
	fault := fmt.Errorf("%w: test fault", errConnectionFault)
	for _, tc := range []struct {
		name string
		// connection has the setup hold a connection no longer read, unless stillRead, and beside has it hold another
		// that is read and up
		connection, stillRead, beside bool
		fault                         error
		closeErr                      error
		// downSince has the setup already reported lost
		downSince bool
		reported  bool
		logged    string
	}{
		{name: "no connection"},
		{name: "connection up", beside: true},
		{name: "faulted connection still read", connection: true, stillRead: true, fault: fault},
		{name: "faulted connection", connection: true, fault: fault, reported: true, logged: "optional connection lost: " + fault.Error()},
		{name: "faulted connection beside one that is up", connection: true, beside: true, fault: fault, reported: true, logged: "optional connection lost: " + fault.Error()},
		{name: "faulted connection failing to close", connection: true, fault: fault, closeErr: errCloseFault, reported: true, logged: "optional connection lost: " + fault.Error() + ", " + errCloseFault.Error()},
		{name: "faulted connection of a setup already reported lost", connection: true, fault: fault, downSince: true, logged: "optional connection lost: " + fault.Error()},
		{name: "connection shut down before a fault", connection: true, logged: "optional connection lost"},
		{name: "connection shut down before a fault, failing to close", connection: true, closeErr: errCloseFault, logged: "optional connection lost: " + errCloseFault.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logged := logtest.CaptureText(t, t.Name())
			wsURL, dialer, open := newConnectionCountingServer(t)
			failToClose(dialer, tc.closeErr)
			m := NewManager()
			m.exchangeName = t.Name()
			m.useMultiConnectionManagement = true
			ws := &websocket{setup: &ConnectionSetup{URL: wsURL, MessageFilter: "optional", Optional: true}, subscriptions: subscription.NewStore()}
			var downSince time.Time
			if tc.downSince {
				downSince = time.Now().Add(-time.Hour)
			}
			retryAt := time.Now().Add(time.Hour)
			ws.downSince, ws.optionalRetryAt = downSince, retryAt
			addConnection := func(returned bool, fault error) {
				t.Helper()
				conn := m.createConnectionFromSetup(ws.setup)
				conn.readMessageErrors = make(chan error, 1)
				require.NoError(t, conn.Dial(t.Context(), dialer, nil, nil), "Dial must not error")
				t.Cleanup(func() { _ = conn.Shutdown() }) // Already closed once released, where closing the socket a second time errors
				conn.readerReturned.Store(returned)
				if fault != nil {
					conn.readMessageErrors <- fault
				}
				m.trackConnection(conn, ws)
			}
			if tc.beside {
				addConnection(false, nil)
			}
			if tc.connection {
				addConnection(!tc.stillRead, tc.fault)
			}
			held := slices.Clone(ws.connections)
			sub, refused := &subscription.Subscription{Channel: "stream"}, &subscription.Subscription{Channel: "refused"}
			require.NoError(t, ws.subscriptions.Add(sub), "Add must not error")
			ws.missing = subscription.List{refused}
			ctx := request.WithHeaders(t.Context(), http.Header{"Caller": {"release"}})
			m.releaseLostOptional(ctx, ws)
			assert.Equal(t, retryAt, ws.optionalRetryAt, "the setup's retry should be left alone")
			if tc.logged == "" {
				assert.Equal(t, held, ws.connections, "a setup that lost no connection should keep those it has")
				assert.Equal(t, subscription.List{sub}, ws.subscriptions.List(), "a setup that lost no connection should keep its subscriptions")
				assert.Equal(t, subscription.List{refused}, ws.missing, "only what the setup was refused should be missing without a loss")
				assert.Empty(t, logged(), "nothing should be logged without a loss")
				requireNoConnectionReport(t, m)
				return
			}
			assert.Empty(t, ws.connections, "the setup should hold no connection")
			assert.Empty(t, m.connections, "the manager should track no connection")
			assert.Zero(t, ws.subscriptions.Len(), "the setup should hold no subscription")
			assert.Equal(t, subscription.List{refused, sub}, ws.missing, "what the setup streamed should be missing beside what it was refused")
			assert.Eventually(t, func() bool { return open.Load() == 0 }, 5*time.Second, 10*time.Millisecond, "every connection of the setup should be closed")
			if tc.reported {
				exp := ConnectionLost{URL: wsURL, MessageFilter: "optional", Subscriptions: subscription.List{sub}, Err: tc.fault}
				require.Len(t, m.DataHandler.C, 1, "the loss must be reported once")
				assert.Equal(t, stream.Payload{Ctx: common.FreezeContext(ctx), Data: exp}, <-m.DataHandler.C, "the loss should be reported with its fault under the caller's context")
				assert.NotZero(t, ws.downSince, "the setup should be marked down")
			} else {
				assert.Equal(t, downSince, ws.downSince, "the setup's outage should be left alone")
			}
			requireNoConnectionReport(t, m)
			want := []logtest.Line{{Header: "[WARN]", SubLogger: "WEBSOCKET", Message: t.Name() + " websocket: [URL:" + wsURL + "] " + tc.logged}}
			assert.Equal(t, want, logged(), "a setup released should be logged once, with its fault and any failure to close it")
		})
	}
}

func TestManagerStartOptional(t *testing.T) {
	t.Parallel()
	// start starts an attempt at m's only optional setup, along with the failures it is to collect
	start := func(ctx context.Context, m *Manager) (*optionalAttempt, *common.ErrorCollector) {
		var optional common.ErrorCollector
		m.m.Lock()
		defer m.m.Unlock()
		return m.startOptional(ctx, 1, m.connectionManager[1], &optional), &optional
	}
	missing := func(m *Manager) bool { return m.MissingSubscription("one", asset.Futures, currency.NewBTCUSDT()) }

	for _, tc := range []struct {
		name     string
		loginErr error
	}{
		{name: "established"},
		{name: "refused", loginErr: errDastardlyReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				answer := make(chan struct{})
				ctx, _ := callerContext(t)
				ctx = request.WithHeaders(ctx, http.Header{"Caller": {"start"}})
				var dialled Connection
				var dial func(context.Context, Connection) error
				m, dial, open := newOptionalTestManager(t, &ConnectionSetup{
					MessageFilter: "optional", Optional: true,
					GenerateSubscriptions: func(ctx context.Context) (subscription.List, error) {
						assert.True(t, fromCaller(ctx), "subscriptions should be generated under the caller's context")
						return generate("one")(ctx)
					},
					Connector: func(ctx context.Context, conn Connection) error {
						dialled = conn
						assert.True(t, fromCaller(ctx), "the attempt's context should come from the caller's")
						if err := awaitAnswer(ctx, answer); err != nil {
							return err
						}
						return dial(ctx, conn)
					},
					Authenticate: func(context.Context, Connection) error { return tc.loginErr },
				})
				m.SetCanUseAuthenticatedEndpoints(true)
				require.NoError(t, connectRequired(t, m), "connect must not error")
				ws, downSince := m.connectionManager[1], time.Now()
				ws.downSince = downSince
				attempt, optional := start(ctx, m)
				require.NotNil(t, attempt, "the attempt must be returned")
				assert.Same(t, attempt, ws.optionalAttempt, "the setup should have the attempt under way")
				assert.Equal(t, time.Now().Add(optionalConnectionRetryDelay), ws.optionalRetryAt, "the next attempt should be due a retry delay after this one started")
				assert.True(t, missing(m), "the setup's stream should be missing until it is up")
				synctest.Wait()
				require.NotNil(t, dialled, "the attempt must dial")
				assert.True(t, lockFree(m), "the attempt should leave the websocket's lock free")
				assert.False(t, hasReturned(attempt.done), "the attempt should be under way until its server answers")

				close(answer)
				err := optional.Collect()
				assert.True(t, hasReturned(attempt.done), "the attempt should be over")
				assert.Nil(t, ws.optionalAttempt, "the setup should have no attempt under way")
				if tc.loginErr != nil {
					require.ErrorIs(t, err, tc.loginErr, "the attempt must return why it failed")
					assert.ErrorContains(t, err, "cannot connect to optional [conn:2] [URL:"+ws.setup.URL+"]: ", "the failure should name its setup's number and URL")
					assert.Equal(t, err, attempt.err, "the attempt should tell why it failed")
					synctest.Wait()
					assert.Empty(t, ws.connections, "a failed attempt should keep no connection")
					assert.True(t, missing(m), "the setup's stream should still be missing")
					assert.Equal(t, downSince, ws.downSince, "a failed attempt should leave the setup's outage alone")
					assert.Equal(t, int64(1), open.Load(), "a failed attempt should close its connection")
					return
				}
				require.NoError(t, err, "the attempt must not error")
				assert.NoError(t, attempt.err, "the attempt should tell of no failure")
				conn := requireManagedConnection(t, m, "optional")
				assert.Same(t, conn, dialled, "the setup should keep the connection dialled")
				assert.True(t, conn.IsConnected(), "the connection should be up")
				assert.False(t, missing(m), "the setup's stream should no longer be missing")
				assert.Equal(t, ws.subscriptions.List(), conn.Subscriptions().List(), "the setup's stream should be subscribed on the connection")
				require.Len(t, m.DataHandler.C, 1, "the setup must be reported restored once")
				payload := <-m.DataHandler.C
				assert.Equal(t, common.FreezeContext(ctx), payload.Ctx, "the setup should be reported restored under the caller's context")
				assert.IsType(t, ConnectionRestored{}, payload.Data, "the setup should be reported restored")
			})
		})
	}

	errGeneration := errors.New("generation failed")
	for _, tc := range []struct {
		name string
		subs subscription.List
		err  error
		// missing is whether the stream is still missing, as it was before the attempt
		missing bool
		want    []error
	}{
		{name: "nothing to stream"},
		{name: "nothing to stream, with some of it not generated", err: ErrSubscriptionPartial, want: []error{ErrSubscriptionPartial}},
		{name: "subscriptions that cannot be generated", err: errGeneration, missing: true, want: []error{ErrSubscriptionFailure, errGeneration}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m, _, _ := newOptionalTestManager(t, &ConnectionSetup{
					MessageFilter: "optional", Optional: true,
					GenerateSubscriptions: func(context.Context) (subscription.List, error) { return tc.subs, tc.err },
					Connector: func(context.Context, Connection) error {
						assert.Fail(t, "nothing should be dialled without a subscription to make")
						return errDastardlyReason
					},
				})
				require.NoError(t, connectRequired(t, m), "connect must not error")
				ws := m.connectionManager[1]
				was, err := generate("one")(t.Context())
				require.NoError(t, err, "generate must not error")
				ws.missing = was
				attempt, optional := start(t.Context(), m)
				assert.Equal(t, tc.missing, attempt != nil, "only a setup that failed to say what it streams should have made an attempt")
				err = optional.Collect()
				if len(tc.want) == 0 {
					require.NoError(t, err, "a setup with nothing to stream must not be a failure")
				}
				for _, want := range tc.want {
					assert.ErrorIs(t, err, want, "why nothing is subscribed should be collected")
				}
				assert.Equal(t, tc.missing, missing(m), "what the setup streamed should be missing until it is known to stream nothing")
				assert.Nil(t, ws.optionalAttempt, "the setup should have no attempt under way")
				assert.Equal(t, time.Now().Add(optionalConnectionRetryDelay), ws.optionalRetryAt, "the setup should be asked again a retry delay later")
			})
		})
	}

	for _, refused := range []string{"dial", "login"} {
		t.Run("each reason an attempt fails for is told once, with its second "+refused+" refused", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				errRefused := errors.New("subscription refused")
				steps := make(map[string]int)
				step := func(name string) error {
					steps[name]++
					if name == refused && steps[name] == 2 {
						return errDastardlyReason
					}
					return nil
				}
				var dial func(context.Context, Connection) error
				m, dial, _ := newOptionalTestManager(t, &ConnectionSetup{
					MessageFilter: "optional", Optional: true, MaxSubscriptions: 1,
					GenerateSubscriptions: func(ctx context.Context) (subscription.List, error) {
						subs, err := generate("one", "two")(ctx)
						return subs, common.AppendError(err, fmt.Errorf("%w: %w", ErrSubscriptionPartial, errGeneration))
					},
					Connector: func(ctx context.Context, conn Connection) error {
						if err := step("dial"); err != nil {
							return err
						}
						return dial(ctx, conn)
					},
					Authenticate: func(context.Context, Connection) error { return step("login") },
					Subscriber:   func(context.Context, Connection, subscription.List) error { return errRefused },
				})
				m.SetCanUseAuthenticatedEndpoints(true)
				require.NoError(t, connectRequired(t, m), "connect must not error")
				_, optional := start(t.Context(), m)
				err := optional.Collect()
				for _, reason := range []error{errGeneration, errRefused, errDastardlyReason} {
					require.ErrorIs(t, err, reason, "the failure must tell every reason")
					assert.Equal(t, 1, strings.Count(err.Error(), reason.Error()), "the failure should tell each reason once")
				}
			})
		})
	}

	t.Run("a connection lost as it subscribes fails the attempt with its fault", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, _, open := newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true, GenerateSubscriptions: generate("one"), Subscriber: func(_ context.Context, conn Connection, _ subscription.List) error {
				return common.AppendError(faultConnection(conn), errDastardlyReason)
			}})
			require.NoError(t, connectRequired(t, m), "connect must not error")
			attempt, optional := start(t.Context(), m)
			err := optional.Collect()
			require.ErrorIs(t, err, ErrNotConnected, "a connection lost during its attempt must not count as established")
			assert.ErrorIs(t, err, errConnectionFault, "the failure should tell what dropped the connection")
			assert.ErrorIs(t, err, errDastardlyReason, "the failure should keep why the subscription failed")
			assert.Equal(t, err, attempt.err, "the attempt should tell why it failed")
			synctest.Wait()
			assert.Equal(t, int64(1), open.Load(), "the server should hold only the required connection")
			requireNoConnectionReport(t, m)
		})
	})

	t.Run("a caller's context ending fails the attempt while it is made, and leaves the connection it made alone", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var m *Manager
			ended, end := context.WithCancel(t.Context())
			m, _, open := newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true, MaxSubscriptions: 1, GenerateSubscriptions: generate("one", "two"), Subscriber: func(ctx context.Context, conn Connection, subs subscription.List) error {
				if subs[0].Channel == "two" && ended.Err() == nil {
					end()
					return awaitAnswer(ctx, nil)
				}
				return m.AddSuccessfulSubscriptions(conn, subs...)
			}})
			require.NoError(t, connectRequired(t, m), "connect must not error")
			attempt, optional := start(ended, m)
			err := optional.Collect()
			require.ErrorIs(t, err, context.Canceled, "an attempt whose context ended must fail")
			require.ErrorIs(t, err, ErrNotConnected, "the attempt must fail, though its first connection was made")
			assert.Equal(t, err, attempt.err, "the attempt should tell why it failed")
			synctest.Wait()
			assert.Equal(t, int64(1), open.Load(), "the server should hold only the required connection")

			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			_, optional = start(ctx, m)
			require.NoError(t, optional.Collect(), "the attempt must not error")
			time.Sleep(time.Hour)
			assert.True(t, requireManagedConnection(t, m, "optional").IsConnected(), "a connection made should outlive the caller's context")
		})
	})
}

func TestManagerSettleOptional(t *testing.T) {
	// Not parallel: the logger captured is process-wide
	errSubscription := errors.New("subscription refused")
	// Each case has errors of its own, as appending to one changes it
	failure := func() error { return common.AppendError(errSubscription, errDastardlyReason) }
	streamed, refused := &subscription.Subscription{Channel: "stream"}, &subscription.Subscription{Channel: "refused"}
	for _, tc := range []struct {
		name string
		// ended has a shutdown or a flush end the attempt first, and next has another started since
		ended, next bool
		// connection is whether the attempt made one, which it doesn't when authentication is switched off as it dials
		connection      bool
		err             error
		subscriptionErr error
		downSince       bool
		want            error
		kept            bool
	}{
		{name: "established", connection: true, kept: true},
		{name: "established for a setup reported lost", connection: true, downSince: true, kept: true},
		{name: "established without a subscription", connection: true, subscriptionErr: errSubscription, want: errSubscription, kept: true},
		{name: "established without a subscription for a setup reported lost", connection: true, subscriptionErr: errSubscription, downSince: true, want: errSubscription, kept: true},
		{name: "failed", connection: true, err: errDastardlyReason, want: errDastardlyReason},
		{name: "failed for a setup reported lost", connection: true, err: errDastardlyReason, downSince: true, want: errDastardlyReason},
		{name: "failed after a refused subscription", connection: true, err: failure(), subscriptionErr: errSubscription, want: failure()},
		{name: "authentication switched off", downSince: true},
		{name: "established as a shutdown ended it", ended: true, connection: true},
		{name: "failed as a shutdown ended it", ended: true, connection: true, err: failure(), subscriptionErr: errSubscription},
		{name: "established for a setup reported lost, with another attempt started since", ended: true, next: true, connection: true, downSince: true},
		{name: "failed with another attempt started since", ended: true, next: true, connection: true, err: errDastardlyReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logged := logtest.CaptureText(t, t.Name())
			m := NewManager()
			m.exchangeName = t.Name()
			m.useMultiConnectionManagement = true
			attempt, next := &optionalAttempt{err: tc.err}, new(optionalAttempt)
			missing, left := subscription.List{streamed}, subscription.List(nil)
			if tc.subscriptionErr != nil {
				missing, left = subscription.List{streamed, refused}, subscription.List{refused}
			}
			ws := &websocket{setup: &ConnectionSetup{URL: "wss://optional", MessageFilter: "optional", Optional: true, AuthenticatedOnly: !tc.connection}, subscriptions: subscription.NewStore(), missing: slices.Clone(missing)}
			m.connectionManager = []*websocket{ws}
			var under *optionalAttempt
			switch {
			case tc.next:
				under = next
			case !tc.ended:
				under = attempt
			}
			ws.optionalAttempt = under
			if tc.downSince {
				ws.downSince = time.Now().Add(-time.Hour)
			}
			ws.optionalRetryAt = time.Now().Add(time.Hour)
			downSince, retryAt := ws.downSince, ws.optionalRetryAt
			conn := &connection{subscriptions: subscription.NewStore()}
			var conns []Connection
			if tc.connection {
				m.trackConnection(conn, ws)
				conns = []Connection{conn}
				require.NoError(t, ws.subscriptions.Add(streamed), "Add must not error")
			}
			ctx := request.WithHeaders(t.Context(), http.Header{"Caller": {"settle"}})
			err := m.settleOptional(ctx, ws, attempt, tc.subscriptionErr)
			require.True(t, lockFree(m), "settleOptional must release the websocket's lock")
			assert.Equal(t, retryAt, ws.optionalRetryAt, "the setup's retry should be left alone")
			if tc.ended {
				require.NoError(t, err, "an attempt already ended must not be a failure")
				assert.Same(t, next, map[bool]*optionalAttempt{true: ws.optionalAttempt, false: next}[tc.next], "the next attempt should be left under way")
				assert.Equal(t, conns, ws.connections, "the connections should be left to what ended the attempt")
				assert.Equal(t, missing, ws.missing, "what is missing should be left alone")
				assert.Equal(t, downSince, ws.downSince, "the setup's outage should be left alone")
				requireNoConnectionReport(t, m)
				assert.Empty(t, logged(), "nothing should be logged for an attempt already ended")
				return
			}
			assert.Nil(t, ws.optionalAttempt, "the setup should have no attempt under way")
			assert.Equal(t, tc.want, err, "settleOptional should return why the attempt failed or what is not subscribed")
			if !tc.kept {
				assert.Equal(t, missing, ws.missing, "what the setup streams should be missing without a connection")
				assert.Empty(t, ws.connections, "the setup should track no connection")
				assert.Empty(t, m.connections, "the manager should track no connection")
				assert.Equal(t, downSince, ws.downSince, "the setup's outage should be left alone until it has a connection")
				requireNoConnectionReport(t, m)
				assert.Empty(t, logged(), "nothing should be logged without a connection")
				return
			}
			assert.Equal(t, left, ws.missing, "only what the connection was refused should be missing once the attempt has succeeded")
			assert.Equal(t, conns, ws.connections, "the setup should keep the connection")
			assert.Equal(t, map[Connection]*websocket{conn: ws}, m.connections, "the manager should track the connection as the setup's")
			assert.Equal(t, []logtest.Line{{Header: "[INFO]", SubLogger: "WEBSOCKET", Message: t.Name() + " websocket: [URL:wss://optional] optional connection established"}}, logged(), "the connection should be logged once")
			if tc.downSince {
				require.Len(t, m.DataHandler.C, 1, "the setup must be reported restored once")
				payload := <-m.DataHandler.C
				assert.Equal(t, common.FreezeContext(ctx), payload.Ctx, "the setup should be reported restored under the caller's context")
				up, ok := payload.Data.(ConnectionRestored)
				require.Truef(t, ok, "the setup must be reported restored, not %#v", payload.Data)
				assert.GreaterOrEqual(t, up.Downtime, time.Hour, "the downtime should run from the loss")
				up.Downtime = 0
				assert.Equal(t, ConnectionRestored{URL: "wss://optional", MessageFilter: "optional", Subscriptions: ws.subscriptions.List()}, up, "the setup should be reported restored")
				assert.Zero(t, ws.downSince, "the setup should no longer be down")
			}
			requireNoConnectionReport(t, m)
		})
	}

	t.Run("waits for the websocket's lock", func(t *testing.T) {
		m := NewManager()
		attempt := new(optionalAttempt)
		ws := &websocket{setup: new(ConnectionSetup), subscriptions: subscription.NewStore(), missing: subscription.List{streamed}, optionalAttempt: attempt}
		m.m.Lock()
		unlock := sync.OnceFunc(m.m.Unlock)
		t.Cleanup(unlock)
		result := make(chan error, 1)
		go func() { result <- m.settleOptional(t.Context(), ws, attempt, nil) }()
		select {
		case <-result:
			require.Fail(t, "nothing must be settled while the websocket's lock is held")
		case <-time.After(50 * time.Millisecond):
		}
		assert.Same(t, attempt, ws.optionalAttempt, "the attempt should stay under way while the websocket's lock is held")
		unlock()
		select {
		case err := <-result:
			assert.NoError(t, err, "settleOptional should not error")
		case <-time.After(5 * time.Second):
			require.Fail(t, "settleOptional must return once the lock is free")
		}
		assert.Nil(t, ws.optionalAttempt, "the attempt should be over once the lock is free")
	})
}

func TestEndOptionalAttempts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var ended atomic.Int32
		attempting := func(takes time.Duration) *websocket {
			ctx, cancel := context.WithCancel(t.Context())
			attempt := &optionalAttempt{cancel: cancel, done: make(chan struct{})}
			go func() {
				<-ctx.Done()
				time.Sleep(takes)
				ended.Add(1)
				close(attempt.done)
			}()
			return &websocket{optionalAttempt: attempt}
		}
		setups := []*websocket{attempting(2 * time.Second), new(websocket), attempting(time.Second)}
		started := time.Now()
		endOptionalAttempts(setups...)
		assert.Equal(t, 2*time.Second, time.Since(started), "the attempts should be ended together, then waited for")
		assert.Equal(t, int32(2), ended.Load(), "every attempt should be over")
		for _, ws := range setups {
			assert.Nil(t, ws.optionalAttempt, "no setup should have an attempt under way")
		}
	})
}

func TestAwaitFirstOptional(t *testing.T) {
	t.Parallel()
	errFirst, errSecond, errThird, errEnded := errors.New("first refused"), errors.New("second refused"), errors.New("third refused"), errors.New("ended")
	refused := []error{errFirst, errDastardlyReason}
	combined := func(errs []error) (err error) {
		for _, e := range errs {
			err = common.AppendError(err, e)
		}
		return err
	}
	type outcome struct {
		after time.Duration
		errs  []error
	}
	for _, tc := range []struct {
		name     string
		outcomes []outcome
		takes    time.Duration
		want     []error
	}{
		{name: "no attempt"},
		{name: "the first up before another fails", outcomes: []outcome{{after: time.Second}, {2 * time.Second, []error{errSecond}}}, takes: time.Second},
		{name: "the first up and another still being made as the caller's context ends", outcomes: []outcome{{after: time.Second}, {after: 10 * time.Second}}, takes: time.Second},
		{name: "none up before the caller's context ends", outcomes: []outcome{{time.Second, refused}, {after: 10 * time.Second}}, takes: 4 * time.Second, want: append(slices.Clone(refused), errEnded)},
		{name: "one up after two others failed", outcomes: []outcome{{time.Second, refused}, {2 * time.Second, []error{errSecond}}, {after: 3 * time.Second}}, takes: 3 * time.Second},
		{name: "none up", outcomes: []outcome{{2 * time.Second, refused}, {time.Second, []error{errSecond}}, {3 * time.Second, []error{errThird}}}, takes: 3 * time.Second, want: append(slices.Clone(refused), errSecond, errThird)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				attempts := make([]*optionalAttempt, len(tc.outcomes))
				for i, o := range tc.outcomes {
					attemptCtx, cancel := context.WithCancel(t.Context())
					attempts[i] = &optionalAttempt{cancel: cancel, done: make(chan struct{})}
					go func() {
						select {
						case <-time.After(o.after):
							attempts[i].err = combined(o.errs)
						case <-attemptCtx.Done():
							attempts[i].err = errEnded
						}
						close(attempts[i].done)
					}()
				}
				ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
				defer cancel()
				started := time.Now()
				assert.Equal(t, combined(tc.want), awaitFirstOptional(ctx, attempts), "awaitFirstOptional should fail only when every attempt does")
				assert.Equal(t, tc.takes, time.Since(started), "awaitFirstOptional should return with the first attempt that succeeds, or with the last to fail")
				for i, o := range tc.outcomes {
					<-attempts[i].done
					if tc.want == nil {
						assert.Equal(t, combined(o.errs), attempts[i].err, "an attempt should outlive the caller's context once a stream is up, and keep its own error")
					}
				}
			})
		})
	}
}

func TestLacksAuthentication(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                    string
		usable, needsLogin, exp bool
	}{
		{name: "login needed but unavailable", needsLogin: true, exp: true},
		{name: "login needed and available", usable: true, needsLogin: true},
		{name: "login neither needed nor available"},
		{name: "login available but not needed", usable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := NewManager()
			m.SetCanUseAuthenticatedEndpoints(tc.usable)
			assert.Equal(t, tc.exp, m.lacksAuthentication(&websocket{setup: &ConnectionSetup{AuthenticatedOnly: tc.needsLogin}}), "only a setup that needs a login should go without connections, and only while there is none")
		})
	}
}

func TestManagerMissingSubscription(t *testing.T) {
	t.Parallel()
	btc, eth := currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)
	m := NewManager()
	assert.False(t, m.MissingSubscription("book", asset.Futures, btc), "a websocket without setups should miss nothing")
	public := &ConnectionSetup{Optional: true}
	m.connectionManager = []*websocket{
		{setup: public},
		{setup: public, missing: subscription.List{
			{Channel: "trades", Asset: asset.Spot, Pairs: currency.Pairs{btc}},
			{Channel: "book", Asset: asset.Futures, Pairs: currency.Pairs{eth, btc.Format(currency.PairFormat{Delimiter: "-"})}},
		}},
		{setup: public, missing: subscription.List{{Channel: "liquidations", Asset: asset.Futures}, {Channel: "funding", Asset: asset.Futures, Pairs: currency.Pairs{}}}},
		{setup: &ConnectionSetup{Optional: true, AuthenticatedOnly: true}, missing: subscription.List{{Channel: "account", Asset: asset.Futures}}},
	}
	loggedIn := NewManager()
	loggedIn.SetCanUseAuthenticatedEndpoints(true)
	loggedIn.connectionManager = m.connectionManager
	assert.True(t, loggedIn.MissingSubscription("account", asset.Futures, btc), "a subscription should be missing from a setup that can log in")
	for _, tc := range []struct {
		name    string
		channel string
		asset   asset.Item
		pair    currency.Pair
		want    bool
	}{
		{name: "missing for the pair", channel: "book", asset: asset.Futures, pair: btc, want: true},
		{name: "missing for another pair", channel: "book", asset: asset.Futures, pair: currency.NewPair(currency.SOL, currency.USDT)},
		{name: "missing for the reciprocal pair", channel: "book", asset: asset.Futures, pair: currency.NewPair(currency.USDT, currency.BTC)},
		{name: "missing for another asset", channel: "book", asset: asset.Spot, pair: btc},
		{name: "another channel missing for the pair", channel: "trades", asset: asset.Futures, pair: btc},
		{name: "missing for every pair", channel: "liquidations", asset: asset.Futures, pair: btc, want: true},
		{name: "missing for every pair with an empty list of them", channel: "funding", asset: asset.Futures, pair: btc, want: true},
		{name: "missing from a setup that cannot log in", channel: "account", asset: asset.Futures, pair: btc},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, m.MissingSubscription(tc.channel, tc.asset, tc.pair), "MissingSubscription should report only a subscription that an optional setup lacks")
		})
	}
}

func TestManagerSetMissing(t *testing.T) {
	t.Parallel()
	ws := &websocket{setup: &ConnectionSetup{Optional: true}}
	m := NewManager()
	m.connectionManager = []*websocket{ws}
	missing := func() bool { return m.MissingSubscription("stream", asset.Futures, currency.NewBTCUSDT()) }
	// Set while it is read, for the race detector to check
	go m.setMissing(ws, subscription.List{{Channel: "stream", Asset: asset.Futures}})
	require.Eventually(t, missing, 10*time.Second, time.Millisecond, "the subscription set must be reported missing")
	m.setMissing(ws, nil)
	assert.False(t, missing(), "nothing should be missing once cleared")
}

func TestManagerHasConnections(t *testing.T) {
	t.Parallel()
	m := NewManager()
	ws := &websocket{setup: new(ConnectionSetup), subscriptions: subscription.NewStore()}
	m.connectionManager = []*websocket{ws}
	assert.False(t, m.hasConnections(), "a websocket without a connection should be told apart")
	m.trackConnection(&connection{subscriptions: subscription.NewStore()}, ws)
	assert.True(t, m.hasConnections(), "a connection should be found")
	require.NoError(t, m.dropOptionalConnection(ws, nil), "dropOptionalConnection must not error")
	assert.False(t, m.hasConnections(), "a connection released should no longer be found")
}

func TestManagerPrepareSetup(t *testing.T) {
	// Not parallel: the logger captured is process-wide
	errGeneration := errors.New("generation failed")
	noop := func(context.Context, Connection, []byte) error { return nil }
	partial := func(channels ...string) func(context.Context) (subscription.List, error) {
		return func(ctx context.Context) (subscription.List, error) {
			subs, err := generate(channels...)(ctx)
			return subs, common.AppendError(err, ErrSubscriptionPartial)
		}
	}
	dial := func(context.Context, Connection) error {
		return errors.New("prepareSetup should not dial")
	}
	subscribe := func(context.Context, Connection, subscription.List) error {
		return errors.New("prepareSetup should not subscribe")
	}
	for _, tc := range []struct {
		name            string
		setup           ConnectionSetup
		channels        int
		dial            bool
		subscriptionErr error
		want            []error
	}{
		{name: "streams", setup: ConnectionSetup{Connector: dial, Handler: noop, Subscriber: subscribe, GenerateSubscriptions: generate("one", "two")}, channels: 2, dial: true},
		{name: "streams not all generated", setup: ConnectionSetup{Connector: dial, Handler: noop, Subscriber: subscribe, GenerateSubscriptions: partial("one")}, channels: 1, dial: true, subscriptionErr: ErrSubscriptionPartial},
		{name: "nothing to stream", setup: ConnectionSetup{Connector: dial, Handler: noop, Subscriber: subscribe, GenerateSubscriptions: generate()}},
		{name: "nothing generated of what there is to stream", setup: ConnectionSetup{Connector: dial, Handler: noop, Subscriber: subscribe, GenerateSubscriptions: partial()}, subscriptionErr: ErrSubscriptionPartial},
		{name: "requests alone", setup: ConnectionSetup{Connector: dial, Handler: noop, SubscriptionsNotRequired: true}, dial: true},
		{name: "no generator", setup: ConnectionSetup{Connector: dial, Handler: noop, Subscriber: subscribe}, want: []error{errWebsocketSubscriptionsGeneratorUnset}},
		{name: "failed generation", setup: ConnectionSetup{Connector: dial, Handler: noop, Subscriber: subscribe, GenerateSubscriptions: func(context.Context) (subscription.List, error) { return nil, errGeneration }}, want: []error{ErrSubscriptionFailure, errGeneration}},
		{name: "no connector", setup: ConnectionSetup{Handler: noop, SubscriptionsNotRequired: true}, want: []error{errNoConnectFunc}},
		{name: "no handler", setup: ConnectionSetup{Connector: dial, SubscriptionsNotRequired: true}, want: []error{errWebsocketDataHandlerUnset}},
		{name: "no subscriber", setup: ConnectionSetup{Connector: dial, Handler: noop, GenerateSubscriptions: generate("one")}, channels: 1, want: []error{errWebsocketSubscriberUnset}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logged := logtest.CaptureText(t, t.Name())
			m := NewManager()
			m.exchangeName, m.verbose = t.Name(), true
			tc.setup.URL = "wss://setup"
			subs, dial, subscriptionErr, err := m.prepareSetup(t.Context(), 1, &websocket{setup: &tc.setup, subscriptions: subscription.NewStore()})
			assert.Len(t, subs, tc.channels, "every subscription generated should be returned")
			assert.Equal(t, tc.dial, dial, "prepareSetup should report whether there is a connection to make")
			if tc.subscriptionErr == nil {
				require.NoError(t, subscriptionErr, "prepareSetup must report no subscription missing")
			} else {
				require.ErrorIs(t, subscriptionErr, tc.subscriptionErr, "prepareSetup must report why subscriptions are missing")
				assert.ErrorContains(t, subscriptionErr, "subscription error on [conn:2] [URL:wss://setup]: ", "the subscription error should name the setup's number and URL")
			}
			if len(tc.want) == 0 {
				require.NoError(t, err, "prepareSetup must not error")
			}
			for _, want := range tc.want {
				assert.ErrorIs(t, err, want, "prepareSetup should return why the setup cannot be connected")
			}
			var skipped []logtest.Line
			if !tc.dial && len(tc.want) == 0 {
				skipped = []logtest.Line{{Header: "[DEBUG]", SubLogger: "WEBSOCKET", Message: t.Name() + " websocket: no subscriptions generated for [conn:2] [URL:wss://setup], skipping"}}
			}
			assert.Equal(t, skipped, logged(), "only a setup with nothing to stream should be logged as skipped")
		})
	}
}

func TestManagerConnectSetup(t *testing.T) {
	// Not parallel: the logger captured is process-wide
	for _, tc := range []struct {
		name     string
		channels []string
		// tracked is how many of the subscriptions a connection of the setup's takes without subscribing, which it already
		// has unless unconnected
		tracked     int
		unconnected bool
		// dials gives each dial's outcome, and subscribes each subscription's, in order
		dials, subscribes []error
		// switchesOff has the last dial switch authentication off
		switchesOff bool
		connections int
		// subscriptionErrs and want are the errors returned as subscriptions' and as the setup's
		subscriptionErrs, want []error
		logged                 []string
	}{
		{name: "requests alone", dials: []error{nil}, connections: 1, logged: []string{"connected"}},
		{name: "requests alone, refused", dials: []error{errDastardlyReason}, want: []error{common.ErrFatal, errDastardlyReason}},
		{name: "requests alone, with authentication switched off", dials: []error{nil}, switchesOff: true},
		{name: "a connection for each batch of streams", channels: []string{"one", "two", "three"}, dials: []error{nil, nil, nil}, subscribes: []error{nil, nil, nil}, connections: 3, logged: slices.Repeat([]string{"connected. [Total Subs: 3] [Subscribed: 1]"}, 3)},
		{name: "a refused subscription carries on to the next batch", channels: []string{"one", "two"}, dials: []error{nil, nil}, subscribes: []error{errDastardlyReason, nil}, connections: 2, subscriptionErrs: []error{ErrSubscriptionFailure, errDastardlyReason}, logged: []string{"connected. [Total Subs: 2] [Subscribed: 1]"}},
		{name: "a refused connection stops at its batch and keeps earlier errors", channels: []string{"one", "two", "three"}, dials: []error{nil, errConnectionFault}, subscribes: []error{errDastardlyReason}, connections: 1, subscriptionErrs: []error{errDastardlyReason}, want: []error{common.ErrFatal, errConnectionFault}},
		{name: "authentication switched off by a later dial keeps the connections made", channels: []string{"one", "two", "three"}, dials: []error{nil, nil}, subscribes: []error{nil}, switchesOff: true, connections: 1, logged: []string{"connected. [Total Subs: 3] [Subscribed: 1]"}},
		{name: "streams already on a connection", channels: []string{"one", "two"}, tracked: 2, connections: 1, logged: []string{"tracked logical subscriptions on existing connection. [Total Subs: 2] [Tracked: 2]"}},
		{name: "one stream already on a connection", channels: []string{"one", "two"}, tracked: 1, dials: []error{nil}, subscribes: []error{nil}, connections: 2, logged: []string{"connected. [Total Subs: 2] [Subscribed: 1]"}},
		{name: "a batch the first batch's connection takes", channels: []string{"one", "two"}, tracked: 2, unconnected: true, dials: []error{nil}, subscribes: []error{nil}, connections: 1, logged: []string{"connected. [Total Subs: 2] [Subscribed: 1]", "tracked logical subscriptions on existing connection. [Total Subs: 2] [Tracked: 1]"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logged := logtest.CaptureText(t, t.Name()+" websocket: ") // Dial's own line spells it Websocket
			synctest.Test(t, func(t *testing.T) {
				var dials, subscribes int
				var dial func(context.Context, Connection) error
				var m *Manager
				m, dial, _ = newOptionalTestManager(t, &ConnectionSetup{
					MessageFilter: "optional", Optional: true, AuthenticatedOnly: true, MaxSubscriptions: 1,
					Connector: func(ctx context.Context, conn Connection) error {
						require.Less(t, dials, len(tc.dials), "no connection must be dialled beyond those expected")
						dials++
						if tc.switchesOff && dials == len(tc.dials) {
							m.SetCanUseAuthenticatedEndpoints(false)
						}
						return common.AppendError(tc.dials[dials-1], dial(ctx, conn))
					},
					Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
						require.Less(t, subscribes, len(tc.subscribes), "nothing must be subscribed beyond what is expected")
						subscribes++
						if err := tc.subscribes[subscribes-1]; err != nil {
							return err
						}
						return m.AddSuccessfulSubscriptions(conn, subs...)
					},
				})
				m.exchangeName, m.verbose = t.Name(), true
				m.SetCanUseAuthenticatedEndpoints(true)
				ws := m.connectionManager[1]
				ws.setup.SubscriptionsNotRequired = len(tc.channels) == 0
				if tc.tracked != 0 {
					if !tc.unconnected {
						m.trackConnection(&connection{subscriptions: subscription.NewStore()}, ws)
					}
					ws.setup.TrackOnExistingConnection = func(_ context.Context, _ Connection, subs subscription.List) (remaining, tracked subscription.List, err error) {
						for _, sub := range subs {
							if slices.Index(tc.channels, sub.Channel) < tc.tracked {
								tracked = append(tracked, sub)
							} else {
								remaining = append(remaining, sub)
							}
						}
						return remaining, tracked, nil
					}
				}
				subs, err := generate(tc.channels...)(t.Context())
				require.NoError(t, err, "generate must not error")
				subscriptionErr, err := m.connectSetup(t.Context(), 1, ws, subs)
				if len(tc.want) == 0 {
					require.NoError(t, err, "connectSetup must not error")
				}
				for _, want := range tc.want {
					assert.ErrorIs(t, err, want, "connectSetup should return why a connection was not made")
				}
				if len(tc.subscriptionErrs) == 0 {
					require.NoError(t, subscriptionErr, "connectSetup must return no subscription error")
				} else {
					assert.ErrorContains(t, subscriptionErr, "subscription error on [conn:2] [URL:"+ws.setup.URL+"]: ", "a subscription error should name the setup's number and URL")
				}
				for _, want := range tc.subscriptionErrs {
					assert.ErrorIs(t, subscriptionErr, want, "connectSetup should return why a subscription was refused")
				}
				assert.Equal(t, len(tc.dials), dials, "every connection expected should be dialled")
				assert.Equal(t, len(tc.subscribes), subscribes, "every batch expected should be subscribed")
				assert.Len(t, ws.connections, tc.connections, "the setup should keep the connections it made")
				m.setState(connectedState) // For the cleanup to shut the connections down
				lines := logged()
				require.Len(t, lines, len(tc.logged), "each connection made or used must be logged")
				for i, message := range tc.logged {
					assert.Equal(t, logtest.Line{Header: "[DEBUG]", SubLogger: "WEBSOCKET", Message: t.Name() + " websocket: [URL:" + ws.setup.URL + "] " + message}, lines[i], "the log should say how the setup's subscriptions are carried")
				}
			})
		})
	}

	t.Run("a stream that cannot be tracked is a subscription error", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			m, _, _ := newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true, GenerateSubscriptions: generate("one"), Connector: func(context.Context, Connection) error {
				assert.Fail(t, "nothing should be dialled for a stream whose tracking failed")
				return errDastardlyReason
			}})
			ws := m.connectionManager[1]
			m.trackConnection(&connection{subscriptions: subscription.NewStore()}, ws)
			ws.setup.TrackOnExistingConnection = func(context.Context, Connection, subscription.List) (remaining, tracked subscription.List, err error) {
				return nil, nil, errDastardlyReason
			}
			subscriptionErr, err := m.connectSetup(t.Context(), 1, ws, subscription.List{{Channel: "one"}})
			require.NoError(t, err, "a stream that cannot be tracked must not fail the setup")
			assert.ErrorIs(t, subscriptionErr, errDastardlyReason, "why the stream cannot be tracked should be returned")
			m.setState(connectedState) // For the cleanup to shut the connection down
		})
	})
}

func TestManagerStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		state    uint32
		disabled bool
		// authenticatedOnly has the optional setup need authenticated endpoints, which can be used
		authenticatedOnly bool
		want              error
		names             string
	}{
		{name: "disconnected", state: disconnectedState},
		{name: "disconnected, with an authenticated only optional setup", state: disconnectedState, authenticatedOnly: true},
		{name: "never connected", state: uninitialisedState},
		{name: "disabled", state: disconnectedState, disabled: true, want: ErrWebsocketNotEnabled},
		{name: "disabled but not yet shut down", state: connectedState, disabled: true, want: ErrWebsocketNotEnabled},
		{name: "connecting", state: connectingState, want: errAlreadyReconnecting, names: "GTX "},
		{name: "connected", state: connectedState, want: errAlreadyConnected, names: "GTX "},
	} {
		t.Run("websocket "+tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				answer := make(chan struct{})
				ctx, inherits := callerContext(t)
				var requiredDials, optionalDials, prepared atomic.Int32
				m, dial, _ := newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true, AuthenticatedOnly: tc.authenticatedOnly, Connector: func(ctx context.Context, _ Connection) error {
					optionalDials.Add(1)
					assert.True(t, fromCaller(ctx), "the optional connection's context should come from the caller's")
					return common.AppendError(awaitAnswer(ctx, answer), errDastardlyReason)
				}})
				m.connectionManager[0].setup.Connector = func(ctx context.Context, conn Connection) error {
					requiredDials.Add(1)
					assert.True(t, inherits(ctx), "the required connection should be dialled under the caller's context")
					assert.False(t, lockFree(m), "the required connection should be dialled with the websocket's lock held")
					return dial(ctx, conn)
				}
				retryAt := time.Now().Add(-time.Second) // Overdue, which shows any attempt
				m.connectionManager[1].optionalRetryAt = retryAt
				m.SetCanUseAuthenticatedEndpoints(true)
				m.preConnect = func(ctx context.Context) {
					prepared.Add(1)
					assert.True(t, inherits(ctx), "the exchange should prepare under the caller's context")
					assert.True(t, lockFree(m), "the exchange should prepare without the websocket's lock")
				}
				m.setEnabled(!tc.disabled)
				m.setState(tc.state)
				var optional common.ErrorCollector
				var err error
				require.True(t, <-returnAtOnce(t, func() bool {
					err = m.start(ctx, &optional)
					return lockFree(m)
				}), "start must release the websocket's lock")
				if tc.want != nil {
					require.ErrorIs(t, err, tc.want, "start must return why it did not connect")
					assert.EqualError(t, err, tc.names+tc.want.Error(), "start should name the exchange of a websocket already connecting or connected")
					assert.Equal(t, retryAt, m.connectionManager[1].optionalRetryAt, "start should leave the optional connection's retry alone")
					assert.Zero(t, prepared.Load(), "the exchange should prepare only for a connection attempt")
					assert.Zero(t, requiredDials.Load(), "start should not dial the required connection")
					assert.Zero(t, optionalDials.Load(), "start should not dial the optional connection")
					m.setState(disconnectedState) // Nothing is connected, so there is nothing for the cleanup to shut down
					return
				}
				require.NoError(t, err, "start must not error")
				assert.Equal(t, int32(1), prepared.Load(), "the exchange should prepare once")
				assert.Equal(t, int32(1), requiredDials.Load(), "the required connection should be dialled once")
				assert.True(t, requireManagedConnection(t, m, "required").IsConnected(), "the required connection should be up")
				require.Equal(t, int32(1), optionalDials.Load(), "the optional connection must be dialled once")
				close(answer)
				assert.ErrorIs(t, optional.Collect(), errDastardlyReason, "the optional connection's failure should be collected")
				assert.True(t, m.IsConnected(), "the optional connection's failure should leave the websocket connected")
			})
		})
	}

	t.Run("waits for the websocket's lock", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.setEnabled(true)
		dialled := make(chan struct{})
		m.connector = func() error { close(dialled); return errDastardlyReason }
		m.connectionMonitorRunning.Store(true) // Nothing is connected, so there is nothing to monitor
		m.m.Lock()
		unlock := sync.OnceFunc(m.m.Unlock)
		t.Cleanup(unlock)
		result := make(chan error, 1)
		go func() { result <- m.start(t.Context(), new(common.ErrorCollector)) }()
		select {
		case <-dialled:
			require.Fail(t, "start must not dial while another routine holds the websocket's lock")
		case <-time.After(50 * time.Millisecond):
		}
		unlock()
		select {
		case err := <-result:
			assert.ErrorIs(t, err, errDastardlyReason, "start should connect once the lock is released")
		case <-time.After(5 * time.Second):
			assert.Fail(t, "start should connect once the lock is released")
		}
	})

	t.Run("required connection refused", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, dials := newRefusedOptionalTestManager(t)
			errRefused := errors.New("connection refused")
			m.connectionManager[0].setup.Connector = func(context.Context, Connection) error { return errRefused }
			var optional common.ErrorCollector
			err := m.start(t.Context(), &optional)
			require.ErrorIs(t, err, errRefused, "start must return the required connection's failure")
			assert.ErrorIs(t, err, common.ErrFatal, "the required connection's failure should be fatal")
			assert.False(t, m.IsConnected(), "the websocket should be disconnected")
			assert.NoError(t, optional.Collect(), "no optional connection should fail")
			assert.Zero(t, dials.Load(), "no optional connection should be dialled for a disconnected websocket")
		})
	})

	t.Run("subscription refused", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, _, _ := newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true})
			refuseSubscription(m.connectionManager[0].setup, errDastardlyReason)
			var optional common.ErrorCollector
			require.ErrorIs(t, m.start(t.Context(), &optional), errDastardlyReason, "start must return the refused subscription")
			assert.True(t, m.IsConnected(), "a refused subscription should leave the websocket connected")
			require.NoError(t, optional.Collect(), "the optional connection must not fail")
			assert.True(t, requireManagedConnection(t, m, "optional").IsConnected(), "the optional connection should be up")
		})
	})

	t.Run("authenticated only optional setup due once authentication is back", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, _, _ := newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true, AuthenticatedOnly: true})
			m.SetCanUseAuthenticatedEndpoints(true)
			require.NoError(t, m.Connect(t.Context()), "Connect must not error")
			require.NoError(t, m.Shutdown(), "Shutdown must not error")
			m.SetCanUseAuthenticatedEndpoints(false)
			var optional common.ErrorCollector
			require.NoError(t, m.start(t.Context(), &optional), "start must not error")
			require.NoError(t, optional.Collect(), "a setup skipped must not be a failure")
			_, err := m.GetConnection("optional")
			require.ErrorIs(t, err, ErrNotConnected, "the optional connection must not be dialled without authentication")
			m.SetCanUseAuthenticatedEndpoints(true)
			require.NoError(t, tryOptional(t, m), "connectOptional must not error")
			assert.True(t, requireManagedConnection(t, m, "optional").IsConnected(), "the optional connection should not wait for the retry of an attempt made before the websocket connected")
		})
	})
}

// refuseSubscription has setup make a subscription that its server refuses with err
func refuseSubscription(setup *ConnectionSetup, err error) {
	setup.SubscriptionsNotRequired = false
	setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return subscription.List{{Channel: "refused"}}, nil }
	setup.Subscriber = func(context.Context, Connection, subscription.List) error { return err }
}

func TestManagerRestart(t *testing.T) {
	// Not parallel: the logger captured is process-wide
	type contextKey struct{}

	// newRestartTestManager returns a manager whose optional connection, once held, waits for answer and is then refused
	// with optionalErr if set. The optional connection's dials give the value their context has
	newRestartTestManager := func(t *testing.T, optionalErr error) (m *Manager, held *atomic.Bool, answer chan struct{}, dials chan any) {
		t.Helper()
		held, answer, dials = new(atomic.Bool), make(chan struct{}), make(chan any, 4)
		var dial func(context.Context, Connection) error
		m, dial, _ = newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true, Connector: func(ctx context.Context, conn Connection) error {
			dials <- ctx.Value(contextKey{})
			if held.Load() {
				if err := awaitAnswer(ctx, answer); err != nil {
					return err
				}
				if optionalErr != nil {
					return optionalErr
				}
			}
			return dial(ctx, conn)
		}})
		return m, held, answer, dials
	}
	restart := func(ctx context.Context, m *Manager) error {
		m.m.Lock()
		defer m.m.Unlock()
		return m.restart(ctx)
	}

	t.Run("disconnected websocket", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			m, _, _, dials := newRestartTestManager(t, nil)
			err := restart(t.Context(), m)
			require.ErrorIs(t, err, errCannotShutdown, "restart must return that the websocket cannot be shut down")
			assert.ErrorIs(t, err, ErrNotConnected, "restart should return why the websocket cannot be shut down")
			synctest.Wait()
			assert.False(t, m.IsConnected(), "restart should not connect a websocket it could not shut down")
			assert.Empty(t, dials, "restart should dial no optional connection for a websocket it could not shut down")
		})
	})

	for _, tc := range []struct {
		name        string
		optionalErr error
	}{
		{name: "optional connection established"},
		{name: "optional connection refused", optionalErr: errDastardlyReason},
	} {
		t.Run("connected websocket, "+tc.name, func(t *testing.T) {
			logged := logtest.CaptureText(t, "cannot connect")
			synctest.Test(t, func(t *testing.T) {
				m, held, answer, dials := newRestartTestManager(t, tc.optionalErr)
				require.NoError(t, m.Connect(t.Context()), "Connect must not error")
				require.Len(t, dials, 1, "the optional connection must be dialled")
				<-dials
				required, optional := requireManagedConnection(t, m, "required"), requireManagedConnection(t, m, "optional")
				held.Store(true)
				m.preConnect = func(context.Context) {
					assert.Fail(t, "the exchange should not prepare with the websocket's lock held")
				}
				ctx, cancel := context.WithTimeout(context.WithValue(t.Context(), contextKey{}, "caller"), time.Second)
				defer cancel()
				connector := m.connectionManager[0].setup.Connector
				m.connectionManager[0].setup.Connector = func(requiredContext context.Context, conn Connection) error {
					assert.Equal(t, "caller", requiredContext.Value(contextKey{}), "the required connection's context should carry the caller's values")
					assert.Equal(t, ctx.Done(), requiredContext.Done(), "the required connection's context should end with the caller's")
					return connector(requiredContext, conn)
				}
				m.m.Lock()
				restarted := returnAtOnce(t, func() error { return m.restart(ctx) })
				m.m.Unlock()
				require.NoError(t, <-restarted, "restart must not error")
				assert.False(t, required.IsConnected(), "restart should shut the required connection down")
				assert.False(t, optional.IsConnected(), "restart should shut the optional connection down")
				assert.True(t, m.IsConnected(), "the websocket should be connected again")
				replacement := requireManagedConnection(t, m, "required")
				assert.NotSame(t, required, replacement, "the required connection should be dialled again")
				assert.True(t, replacement.IsConnected(), "the required connection should be up again")
				cancel() // As the caller's context ends once its call returns
				time.Sleep(2 * time.Second)
				synctest.Wait()
				require.Len(t, dials, 1, "the optional connection must be dialled again")
				assert.Equal(t, "caller", <-dials, "the optional connection's context should carry the caller's values")
				_, err := m.GetConnection("optional")
				require.ErrorIs(t, err, ErrNotConnected, "the optional connection must not be found while its server is slow")
				assert.Empty(t, logged(), "nothing should be logged while the attempt is under way")
				close(answer)
				synctest.Wait()
				if tc.optionalErr == nil {
					assert.True(t, requireManagedConnection(t, m, "optional").IsConnected(), "the optional connection should be up again, though the caller's context has ended")
					assert.Empty(t, logged(), "no failure should be logged")
					return
				}
				_, err = m.GetConnection("optional")
				assert.ErrorIs(t, err, ErrNotConnected, "a refused optional connection should not be kept")
				assert.Equal(t, []logtest.Line{{Header: "[ERROR]", SubLogger: "WEBSOCKET", Message: "cannot connect to optional [conn:2] [URL:" + m.connectionManager[1].setup.URL + "]: " + common.ErrFatal.Error() + ": " + errDastardlyReason.Error()}}, logged(), "the optional connection's failure should be logged once")
			})
		})
	}

	t.Run("optional streams alone", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var slow atomic.Bool
			answer := make(chan struct{})
			var dial func(context.Context, Connection) error
			m, dial, _ := newOptionalTestManager(t,
				&ConnectionSetup{MessageFilter: "first", Optional: true, GenerateSubscriptions: generate("one")},
				&ConnectionSetup{MessageFilter: "second", Optional: true, GenerateSubscriptions: generate("two"), Connector: func(ctx context.Context, conn Connection) error {
					if slow.Load() {
						if err := awaitAnswer(ctx, answer); err != nil {
							return err
						}
					}
					return dial(ctx, conn)
				}},
			)
			withoutRequired(m)
			require.NoError(t, m.Connect(t.Context()), "Connect must not error")
			replaced := requireManagedConnection(t, m, "first")
			slow.Store(true)
			ctx, cancel := context.WithCancel(t.Context())
			require.NoError(t, restart(ctx, m), "restart must not error once a stream is up")
			cancel() // As the caller's context ends once its call returns
			synctest.Wait()
			assert.True(t, m.IsConnected(), "the websocket should be connected with its first stream")
			assert.NotSame(t, replaced, requireManagedConnection(t, m, "first"), "the first stream should be dialled again")
			close(answer)
			synctest.Wait()
			assert.True(t, requireManagedConnection(t, m, "second").IsConnected(), "the slower stream should be up too, though the caller's context has ended")
		})
	})

	t.Run("optional streams alone, none up before the caller's context ends", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var slow atomic.Bool
			var dial func(context.Context, Connection) error
			m, dial, open := newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true, GenerateSubscriptions: generate("one"), Connector: func(ctx context.Context, conn Connection) error {
				if slow.Load() {
					return awaitAnswer(ctx, nil)
				}
				return dial(ctx, conn)
			}})
			withoutRequired(m)
			require.NoError(t, m.Connect(t.Context()), "Connect must not error")
			slow.Store(true)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			started := time.Now()
			require.ErrorIs(t, restart(ctx, m), context.Canceled, "restart must return that its wait was cut off")
			assert.Equal(t, time.Second, time.Since(started), "restart should wait no longer than its caller")
			assert.False(t, m.IsConnected(), "a websocket without a connection should be disconnected")
			synctest.Wait()
			assert.Zero(t, open.Load(), "every connection should be closed")
		})
	})

	t.Run("required connection refused", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			m, _, _, dials := newRestartTestManager(t, nil)
			require.NoError(t, m.Connect(t.Context()), "Connect must not error")
			require.Len(t, dials, 1, "the optional connection must be dialled")
			<-dials
			m.connectionManager[0].setup.Connector = func(context.Context, Connection) error { return errDastardlyReason }
			require.ErrorIs(t, restart(t.Context(), m), errDastardlyReason, "restart must return the required connection's failure")
			synctest.Wait()
			assert.False(t, m.IsConnected(), "the websocket should be left disconnected")
			assert.Empty(t, dials, "the optional connection should not be dialled for a disconnected websocket")
		})
	})

	t.Run("subscription refused", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			m, _, _, _ := newRestartTestManager(t, nil)
			require.NoError(t, m.Connect(t.Context()), "Connect must not error")
			refuseSubscription(m.connectionManager[0].setup, errDastardlyReason)
			require.ErrorIs(t, restart(t.Context(), m), errDastardlyReason, "restart must return the refused subscription")
			synctest.Wait()
			assert.True(t, requireManagedConnection(t, m, "optional").IsConnected(), "the optional connection should be up again")
		})
	})
}

func TestManagerReconnect(t *testing.T) {
	// Not parallel: the logger captured is process-wide
	for _, tc := range []struct {
		name            string
		requiredErr     error
		subscriptionErr error
		optionalErr     error
	}{
		{name: "every connection established"},
		{name: "required connection refused", requiredErr: errDastardlyReason},
		{name: "optional connection refused", optionalErr: errDastardlyReason},
		{name: "subscription and optional connection refused", subscriptionErr: errors.New("subscription refused"), optionalErr: errDastardlyReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logged := logtest.CaptureText(t, "[conn:")
			synctest.Test(t, func(t *testing.T) {
				answer := make(chan struct{})
				ctx, inherits := callerContext(t)
				var dials, prepared atomic.Int32
				var dial func(context.Context, Connection) error
				m, dial, _ := newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true, Connector: func(ctx context.Context, conn Connection) error {
					dials.Add(1)
					assert.True(t, fromCaller(ctx), "the optional connection's context should come from the caller's")
					if err := awaitAnswer(ctx, answer); err != nil {
						return err
					}
					if tc.optionalErr != nil {
						return tc.optionalErr
					}
					return dial(ctx, conn)
				}})
				if tc.requiredErr != nil {
					m.connectionManager[0].setup.Connector = func(context.Context, Connection) error { return tc.requiredErr }
				}
				if tc.subscriptionErr != nil {
					refuseSubscription(m.connectionManager[0].setup, tc.subscriptionErr)
				}
				m.preConnect = func(ctx context.Context) {
					prepared.Add(1)
					assert.True(t, inherits(ctx), "the exchange should prepare under the caller's context")
				}
				refused := 0
				if tc.optionalErr != nil {
					refused = 1
				}
				failure := " [URL:" + m.connectionManager[refused].setup.URL + "]: " + common.ErrFatal.Error() + ": " + errDastardlyReason.Error()
				started := time.Now()
				m.reconnect(ctx)
				assert.Zero(t, time.Since(started), "reconnect should not wait for the optional connection")
				assert.Equal(t, int32(1), prepared.Load(), "the exchange should prepare for the reconnection")
				synctest.Wait()
				if tc.requiredErr != nil {
					assert.False(t, m.IsConnected(), "the websocket should stay disconnected")
					assert.Zero(t, dials.Load(), "the optional connection should not be dialled for a disconnected websocket")
					assert.Equal(t, []logtest.Line{{Header: "[ERROR]", SubLogger: "WEBSOCKET", Message: "cannot connect to [conn:1]" + failure + " "}}, logged(), "the required connection's failure should be logged once")
					return
				}
				assert.True(t, requireManagedConnection(t, m, "required").IsConnected(), "the required connection should be up")
				assert.Equal(t, int32(1), dials.Load(), "the optional connection should be dialled once")
				var want []logtest.Line
				if tc.subscriptionErr != nil {
					want = []logtest.Line{{Header: "[ERROR]", SubLogger: "WEBSOCKET", Message: "subscription error on [conn:1] [URL:" + m.connectionManager[0].setup.URL + "]: " + ErrSubscriptionFailure.Error() + ": " + tc.subscriptionErr.Error() + " "}}
				}
				assert.Equal(t, want, logged(), "only a refused subscription should be logged while the attempt is under way")
				close(answer)
				synctest.Wait()
				if tc.optionalErr != nil {
					want = append(want, logtest.Line{Header: "[ERROR]", SubLogger: "WEBSOCKET", Message: "cannot connect to optional [conn:2]" + failure})
					assert.Equal(t, want, logged(), "the optional connection's failure should be logged once")
					return
				}
				assert.True(t, requireManagedConnection(t, m, "optional").IsConnected(), "the optional connection should be up once its server answers")
				assert.Empty(t, logged(), "no failure should be logged")
			})
		})
	}
}

func TestLogOptionalFailures(t *testing.T) {
	// Not parallel: the logger captured is process-wide
	for _, tc := range []struct {
		name string
		errs []error // the result of each attempt, which take a minute more each
		want []logtest.Line
	}{
		{name: "no attempt failed", errs: []error{nil}},
		{name: "an attempt failed", errs: []error{errDastardlyReason}, want: []logtest.Line{{Header: "[ERROR]", SubLogger: "WEBSOCKET", Message: errDastardlyReason.Error()}}},
		{name: "an attempt was cancelled", errs: []error{context.Canceled}, want: []logtest.Line{{Header: "[ERROR]", SubLogger: "WEBSOCKET", Message: context.Canceled.Error()}}},
		{
			name: "two attempts failed", errs: []error{errDastardlyReason, nil, errConnectionFault},
			want: []logtest.Line{{Header: "[ERROR]", SubLogger: "WEBSOCKET", Message: common.AppendError(errDastardlyReason, errConnectionFault).Error()}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logged := logtest.Capture(t)
			synctest.Test(t, func(t *testing.T) {
				var optional common.ErrorCollector
				for i, err := range tc.errs {
					optional.Go(func() error {
						time.Sleep(time.Duration(i+1) * time.Minute)
						return err
					})
				}
				started := time.Now()
				logOptionalFailures(&optional)
				assert.Equal(t, time.Duration(len(tc.errs))*time.Minute, time.Since(started), "logOptionalFailures should wait for the attempts")
				assert.Equal(t, tc.want, logged(), "each failure should be logged")
			})
		})
	}
}

func TestManagerDialConnection(t *testing.T) {
	// Not parallel: the logger captured is process-wide
	errCloseFault := errors.New("close fault")
	on, off := true, false

	for _, tc := range []struct {
		name              string
		authenticatedOnly bool
		login             bool
		canAuthenticate   bool
		// switched is what the dial switches the use of authenticated endpoints to, when set
		switched *bool
		want     bool
	}{
		{name: "setup with a login", login: true, canAuthenticate: true, want: true},
		{name: "setup with a login while authentication is off", login: true},
		{name: "setup without a login", canAuthenticate: true},
		{name: "setup without a login while authentication is off"},
		{name: "authenticated only setup with a login", authenticatedOnly: true, login: true, canAuthenticate: true, want: true},
		{name: "authenticated only setup without a login", authenticatedOnly: true, canAuthenticate: true},
		{name: "authentication switched off by the dial of a setup that works without it", login: true, canAuthenticate: true, switched: &off},
		{name: "authentication switched on by the dial of a setup that works without it", login: true, switched: &on, want: true},
		{name: "authentication switched on by the dial of an authenticated only setup", authenticatedOnly: true, login: true, switched: &on, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wsURL, dialer, open := newConnectionCountingServer(t)
			m := NewManager()
			m.SetCanUseAuthenticatedEndpoints(tc.canAuthenticate)
			ctx, inherits := callerContext(t)
			var dialled Connection
			setup := &ConnectionSetup{
				URL: wsURL, AuthenticatedOnly: tc.authenticatedOnly,
				Connector: func(ctx context.Context, conn Connection) error {
					dialled = conn
					assert.True(t, inherits(ctx), "the connector should dial under the context given")
					if tc.switched != nil {
						m.SetCanUseAuthenticatedEndpoints(*tc.switched)
					}
					return conn.Dial(ctx, dialer, nil, nil)
				},
			}
			if tc.login {
				setup.Authenticate = func(context.Context, Connection) error {
					assert.Fail(t, "dialConnection should leave the login to its caller")
					return nil
				}
			}
			conn := m.createConnectionFromSetup(setup)
			authenticate, err := m.dialConnection(ctx, conn, setup)
			require.NoError(t, err, "dialConnection must not error")
			assert.Equal(t, tc.want, authenticate, "dialConnection should report whether the connection is to log in")
			assert.True(t, conn.IsConnected(), "the connection should be up")
			assert.Same(t, conn, dialled, "the connector should dial the connection given")
			assert.Empty(t, m.connections, "dialConnection should leave tracking the connection to its caller")
			require.NoError(t, conn.Shutdown(), "Shutdown must not error")
			require.Eventually(t, func() bool { return open.Load() == 0 }, 5*time.Second, 10*time.Millisecond, "the connection must close")
		})
	}

	for _, tc := range []struct {
		name string
		dial bool
		// readFault has the connection the connector dialled see a read fault, which leaves it not connected
		readFault bool
		connErr   error
		closeErr  error
		// authenticatedOnly has the dial switch the use of authenticated endpoints off for a setup that needs them
		authenticatedOnly bool
		withoutLogin      bool
		want              []error
	}{
		{name: "connector failing before it dials", connErr: errConnectionFault, want: []error{common.ErrFatal, errConnectionFault}},
		{name: "connector failing after it dials", dial: true, connErr: errConnectionFault, want: []error{common.ErrFatal, errConnectionFault}},
		{name: "connector failing after it dials with a failure to close the connection", dial: true, connErr: errConnectionFault, closeErr: errCloseFault, want: []error{common.ErrFatal, errConnectionFault, errCloseFault}},
		{name: "connector returning without a connection", want: []error{common.ErrFatal, ErrNotConnected}},
		{name: "connector returning after a read fault", dial: true, readFault: true, want: []error{common.ErrFatal, ErrNotConnected}},
		{name: "connector returning after a read fault with a failure to close the connection", dial: true, readFault: true, closeErr: errCloseFault, want: []error{common.ErrFatal, ErrNotConnected, errCloseFault}},
		{name: "connector of an authenticated only setup failing as authentication is switched off", authenticatedOnly: true, dial: true, connErr: errConnectionFault, want: []error{common.ErrFatal, errConnectionFault}},
		{name: "connector of an authenticated only setup returning without a connection as authentication is switched off", authenticatedOnly: true, want: []error{common.ErrFatal, ErrNotConnected}},
		{name: "authentication switched off by the dial of an authenticated only setup", authenticatedOnly: true, dial: true},
		{name: "authentication switched off by the dial of an authenticated only setup without a login", authenticatedOnly: true, withoutLogin: true, dial: true},
		{name: "authentication switched off by the dial of an authenticated only setup with a failure to close the connection", authenticatedOnly: true, dial: true, closeErr: errCloseFault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wsURL, dialer, open := newConnectionCountingServer(t)
			failToClose(dialer, tc.closeErr)
			logged := logtest.CaptureText(t, t.Name())
			m := NewManager()
			m.exchangeName = t.Name()
			m.SetCanUseAuthenticatedEndpoints(true)
			setup := &ConnectionSetup{
				URL: wsURL, AuthenticatedOnly: tc.authenticatedOnly,
				Authenticate: func(context.Context, Connection) error { return nil },
				Connector: func(ctx context.Context, conn Connection) error {
					m.SetCanUseAuthenticatedEndpoints(!tc.authenticatedOnly)
					if tc.dial {
						if err := conn.Dial(ctx, dialer, nil, nil); err != nil {
							return err
						}
					}
					if c, ok := conn.(*connection); ok && tc.readFault {
						c.setConnectedStatus(false)
					}
					return tc.connErr
				},
			}
			if tc.withoutLogin {
				setup.Authenticate = nil
			}
			conn := m.createConnectionFromSetup(setup)
			t.Cleanup(func() { _ = conn.Shutdown() }) // Already closed on the passing path, where closing the socket a second time errors
			authenticate, err := m.dialConnection(t.Context(), conn, setup)
			assert.False(t, authenticate, "a connection dialConnection closed should not log in")
			var warnings []logtest.Line
			if tc.want == nil {
				require.ErrorIs(t, err, errAuthenticatedEndpointsUnavailable, "dialConnection must return that authentication cannot be used")
				assert.Equal(t, errAuthenticatedEndpointsUnavailable, err, "dialConnection should return nothing else, as the setup is left as it was before the dial")
				if tc.closeErr != nil {
					warnings = []logtest.Line{{Header: "[WARN]", SubLogger: "WEBSOCKET", Message: t.Name() + " websocket: [URL:" + wsURL + "] failed to close a connection that cannot be authenticated: " + tc.closeErr.Error()}}
				}
			}
			assert.Equal(t, warnings, logged(), "a failure to close the connection should be logged when it is not returned")
			for _, want := range tc.want {
				assert.ErrorIs(t, err, want, "dialConnection should return why the connection was not established")
			}
			if tc.want != nil {
				assert.NotErrorIs(t, err, errAuthenticatedEndpointsUnavailable, "a failed dial should not be taken for one that cannot log in")
			}
			assert.False(t, conn.IsConnected(), "the connection should be down")
			require.Eventually(t, func() bool { return open.Load() == 0 }, 5*time.Second, 10*time.Millisecond, "dialConnection must close a connection the connector dialled")
		})
	}
}

func TestAuthenticateConnection(t *testing.T) {
	t.Parallel()
	errCloseFault := errors.New("close fault")
	refused := func(Connection) error { return errConnectionFault }
	for _, tc := range []struct {
		name     string
		login    func(Connection) error
		closeErr error
		want     []error
		// closed has the login itself fail with net.ErrClosed, which closing the connection must not hide
		closed bool
	}{
		{name: "login accepted", login: func(Connection) error { return nil }},
		{name: "login refused", login: refused, want: []error{errConnectionFault}},
		{name: "login refused on a connection already closed", login: func(conn Connection) error { return common.AppendError(errConnectionFault, conn.Shutdown()) }, want: []error{errConnectionFault}},
		{name: "login cancelled", login: func(Connection) error { return context.Canceled }, want: []error{context.Canceled}},
		{name: "login cut off by its socket closing", login: func(Connection) error { return net.ErrClosed }, want: []error{net.ErrClosed}, closed: true},
		{name: "login refused with a failure to close the connection", login: refused, closeErr: errCloseFault, want: []error{errConnectionFault, errCloseFault}},
		{name: "login refused with a failure to close the connection joined with its socket being closed", login: refused, closeErr: common.AppendError(net.ErrClosed, errCloseFault), want: []error{errConnectionFault, errCloseFault}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dialer, open := newConnectionCountingServer(t)
			failToClose(dialer, tc.closeErr)
			caller, inherits := callerContext(t)
			ctx, cancel := context.WithCancel(caller)
			var loginConn Connection
			var logins int
			setup := &ConnectionSetup{URL: wsURL, Authenticate: func(ctx context.Context, conn Connection) error {
				loginConn = conn
				logins++
				assert.True(t, inherits(ctx), "the login should run under the context given")
				cancel() // The login's own result decides, even once its context has ended
				return tc.login(conn)
			}}
			conn := NewManager().createConnectionFromSetup(setup)
			require.NoError(t, conn.Dial(t.Context(), dialer, nil, nil), "Dial must not error")
			t.Cleanup(func() { _ = conn.Shutdown() }) // Already closed after a refused login, where closing the socket a second time errors
			err := authenticateConnection(ctx, conn, setup)
			assert.Same(t, conn, loginConn, "the login should be for the connection given")
			assert.Equal(t, 1, logins, "the connection should log in once")
			if tc.want == nil {
				require.NoError(t, err, "authenticateConnection must not error")
				assert.True(t, conn.IsConnected(), "the connection should stay up")
				return
			}
			for _, want := range append([]error{common.ErrFatal, errFailedToAuthenticate}, tc.want...) {
				assert.ErrorIs(t, err, want, "authenticateConnection should return the failed login and any failure to close the connection")
			}
			if !tc.closed {
				assert.NotErrorIs(t, err, net.ErrClosed, "authenticateConnection should not report closing a connection already closed")
			}
			assert.False(t, conn.IsConnected(), "the connection should be shut down")
			require.Eventually(t, func() bool { return open.Load() == 0 }, 5*time.Second, 10*time.Millisecond, "a refused login must close the connection")
		})
	}
}

func TestManagerDropOptionalConnection(t *testing.T) {
	t.Parallel()
	errCloseFault := errors.New("close fault")
	errTransportClose := &net.OpError{Op: "close", Net: "tcp", Err: errCloseFault}
	errCancelled := fmt.Errorf("%w: %w", common.ErrFatal, context.Canceled)
	errTimedOut := fmt.Errorf("%w: %w", common.ErrFatal, context.DeadlineExceeded)
	reportedDown := time.Now().Add(-time.Minute)
	for _, tc := range []struct {
		name        string
		connections int
		err         error
		closeFirst  bool
		// readFault fails the first connection's read before the drop, which is given the fault the read queued, as the
		// connection monitor drops a lost connection only once its reader has returned
		readFault bool
		// holdReader keeps the first connection's reader handling a message until after the drop
		holdReader bool
		closeErr   error
		downSince  time.Time
		want       []error
	}{
		{name: "lost connection", connections: 1, err: errConnectionFault, want: []error{errConnectionFault}},
		{name: "lost connection of a setup already reported down", connections: 1, err: errConnectionFault, downSince: reportedDown, want: []error{errConnectionFault}},
		{name: "shut down connection", connections: 1},
		{name: "connection already closed", connections: 1, err: errConnectionFault, closeFirst: true, want: []error{errConnectionFault}},
		{name: "connection whose read failed", connections: 1, readFault: true, want: []error{errConnectionFault}},
		{name: "connection whose reader is still handling a message", connections: 1, err: errConnectionFault, holdReader: true, want: []error{errConnectionFault}},
		{name: "connection failing to close", connections: 1, err: errConnectionFault, closeErr: errCloseFault, want: []error{errConnectionFault, errCloseFault}},
		{name: "connection failing to close with a transport error", connections: 1, err: errConnectionFault, closeErr: errTransportClose, want: []error{errConnectionFault, errTransportClose, errCloseFault}},
		{name: "connection failing to close with a fault joined with its socket being closed", connections: 1, err: errConnectionFault, closeErr: common.AppendError(net.ErrClosed, errCloseFault), want: []error{errConnectionFault, errCloseFault}},
		{name: "connection failing to close after a shutdown", connections: 1, closeErr: errCloseFault, want: []error{errCloseFault}},
		{name: "every connection of the setup", connections: 2, err: errConnectionFault, want: []error{errConnectionFault}},
		{name: "setup without a connection", err: errConnectionFault, want: []error{errConnectionFault}},
		{name: "failed retry of a setup already reported down", err: errConnectionFault, downSince: reportedDown, want: []error{errConnectionFault}},
		{name: "attempt cancelled", err: errCancelled, want: []error{common.ErrFatal, context.Canceled}},
		{name: "attempt timed out", err: errTimedOut, want: []error{common.ErrFatal, context.DeadlineExceeded}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dialer, openConnections := newConnectionCountingServer(t)
			closingDialer := *dialer
			failToClose(&closingDialer, tc.closeErr)
			m := NewManager()
			var dropping atomic.Bool
			dialNet := closingDialer.NetDialContext
			closingDialer.NetDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
				conn, err := dialNet(ctx, network, addr)
				return &closeHookConn{Conn: conn, closing: sync.OnceFunc(func() {
					if dropping.Load() {
						assert.False(t, m.connectionManagerMu.TryRLock(), "no connection should be found while the setup's are released")
					}
				})}, err
			}
			held, release := make(chan struct{}, 1), make(chan struct{})
			releaseReader := sync.OnceFunc(func() { close(release) })
			var dialled []Connection
			t.Cleanup(func() {
				releaseReader()
				for _, conn := range dialled {
					// Shut down again on the passing path, where closing the socket a second time errors
					_ = conn.Shutdown()
				}
				resetManagerForNextConnectAttempt(t, m)
				assert.Eventually(t, func() bool { return openConnections.Load() == 0 }, 5*time.Second, 10*time.Millisecond, "every connection the case dialled should close")
			})
			newSetup := func(d *gws.Dialer) *websocket {
				return &websocket{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{
					URL: wsURL, Optional: true, SubscriptionsNotRequired: true,
					Handler: func(_ context.Context, _ Connection, message []byte) error {
						if string(message) == "hold" {
							held <- struct{}{}
							<-release
						}
						return nil
					},
					Connector: func(ctx context.Context, conn Connection) error {
						dialled = append(dialled, conn)
						return conn.Dial(ctx, d, nil, nil)
					},
				}}
			}
			ws, other := newSetup(&closingDialer), newSetup(dialer)
			m.setEnabled(true)
			m.setState(connectedState)
			connect := func(ws *websocket) *connection {
				t.Helper()
				require.NoError(t, m.createConnectAndSubscribe(t.Context(), ws, nil), "createConnectAndSubscribe must not error")
				conn, ok := ws.connections[len(ws.connections)-1].(*connection)
				require.True(t, ok, "createConnectAndSubscribe must make a managed connection")
				return conn
			}
			otherConn := connect(other)
			require.NoError(t, otherConn.Subscriptions().Add(&subscription.Subscription{Channel: "other"}), "Add must not error for the other connection")
			require.NoError(t, other.subscriptions.Add(&subscription.Subscription{Channel: "other"}), "Add must not error for the other setup")
			conns := make([]*connection, 0, tc.connections)
			for i := range tc.connections {
				c := connect(ws)
				require.NoError(t, c.Subscriptions().Add(&subscription.Subscription{Channel: "dropped" + strconv.Itoa(i)}), "Add must not error for the connection")
				require.NoError(t, ws.subscriptions.Add(&subscription.Subscription{Channel: "dropped" + strconv.Itoa(i)}), "Add must not error for the setup")
				conns = append(conns, c)
			}
			require.Eventually(t, func() bool { return openConnections.Load() == int64(tc.connections+1) }, 5*time.Second, 10*time.Millisecond, "the server must hold every connection")
			if tc.closeFirst {
				require.NoError(t, conns[0].Shutdown(), "Shutdown must not error")
			}
			dropErr := tc.err
			if tc.readFault {
				require.NoError(t, conns[0].Connection.NetConn().SetReadDeadline(time.Now().Add(-time.Second)), "SetReadDeadline must not error")
				require.Eventually(t, conns[0].readerReturned.Load, 5*time.Second, 10*time.Millisecond, "the reader must return once its read fails")
				require.False(t, conns[0].IsConnected(), "the failed read must leave the connection disconnected")
				select {
				case dropErr = <-conns[0].readMessageErrors:
				default:
					require.Fail(t, "the failed read must leave a fault for the connection monitor")
				}
			}
			if tc.holdReader {
				require.NoError(t, conns[0].SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("hold")), "SendRawMessage must not error")
				select {
				case <-held:
				case <-time.After(5 * time.Second):
					require.Fail(t, "the reader must handle the held message")
				}
			}
			ws.downSince = tc.downSince
			dropping.Store(true)
			err := m.dropOptionalConnection(ws, dropErr)
			dropping.Store(false)
			select {
			case payload := <-m.DataHandler.C:
				assert.Failf(t, "dropOptionalConnection should leave reporting a loss to its caller", "relayed %#v", payload.Data)
			default:
			}
			assert.Equal(t, tc.downSince, ws.downSince, "dropOptionalConnection should leave the setup's outage time to its caller")
			if tc.closeErr == nil {
				assert.Equal(t, dropErr, err, "dropOptionalConnection should return the error it was given")
			}
			for _, want := range tc.want {
				assert.ErrorIs(t, err, want, "dropOptionalConnection should return the error it was given and any failure to close")
			}
			assert.NotErrorIs(t, err, net.ErrClosed, "dropOptionalConnection should not report closing a connection already closed")
			assert.Nil(t, ws.connections, "the setup should hold no connection")
			assert.Zero(t, ws.subscriptions.Len(), "the setup's subscriptions should be cleared")
			for _, conn := range conns {
				assert.False(t, conn.IsConnected(), "each connection should be shut down")
				assert.Zero(t, conn.Subscriptions().Len(), "each connection's subscriptions should be cleared")
				select {
				case _, ok := <-conn.shutdown:
					assert.False(t, ok, "each connection's routines should be stopped")
				default:
					assert.Fail(t, "each connection's routines should be stopped")
				}
			}
			select {
			case <-m.ShutdownC:
				assert.Fail(t, "dropOptionalConnection should leave the websocket's routines running")
			default:
			}
			if tc.holdReader {
				assert.False(t, conns[0].readerReturned.Load(), "a reader still handling a message should not be reported returned")
				assert.Equal(t, int32(1), ws.readers.Load(), "a reader still handling a message should be counted for its setup")
				releaseReader()
				require.Eventually(t, func() bool { return ws.readers.Load() == 0 && conns[0].readerReturned.Load() }, 5*time.Second, 10*time.Millisecond, "the reader must report returning once released")
			}
			assert.Equal(t, map[Connection]*websocket{otherConn: other}, m.connections, "the manager should track only the other setup's connection")
			assert.Equal(t, []Connection{otherConn}, other.connections, "the other setup should keep its connection")
			assert.Equal(t, 1, other.subscriptions.Len(), "the other setup should keep its subscriptions")
			assert.Equal(t, 1, otherConn.Subscriptions().Len(), "the other connection should keep its subscriptions")
			assert.True(t, otherConn.IsConnected(), "the other connection should stay up")
			require.Eventually(t, func() bool { return openConnections.Load() == 1 }, 5*time.Second, 10*time.Millisecond, "the server must hold only the other connection")
			require.NoError(t, otherConn.Shutdown(), "Shutdown must not error for the other connection")
			resetManagerForNextConnectAttempt(t, m)
		})
	}
}

func TestManagerCreateConnection(t *testing.T) {
	t.Parallel()
	handler := func(context.Context, Connection, []byte) error { return nil }
	errCloseFault := errors.New("close fault")

	for _, tc := range []struct {
		name string
		dial bool
		// readFault has the connection the connector dialled see a read fault, which leaves it not connected
		readFault bool
		connErr   error
		closeErr  error
		want      error
	}{
		{name: "connector failing before it dials", connErr: errConnectionFault, want: errConnectionFault},
		{name: "connector failing after it dials", dial: true, connErr: errConnectionFault, want: errConnectionFault},
		{name: "connector failing after it dials with a failure to close the connection", dial: true, connErr: errConnectionFault, closeErr: errCloseFault, want: errConnectionFault},
		{name: "connector returning without a connection", want: ErrNotConnected},
		{name: "connector returning after a read fault on the connection it dialled", dial: true, readFault: true, want: ErrNotConnected},
		{name: "connector returning after a read fault with a failure to close the connection", dial: true, readFault: true, closeErr: errCloseFault, want: ErrNotConnected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dialer, openConnections := newConnectionCountingServer(t)
			failToClose(dialer, tc.closeErr)
			m := NewManager()
			var dialled *connection
			t.Cleanup(func() {
				if dialled != nil {
					// Shut down again on the passing path, where closing the socket a second time errors
					_ = dialled.Shutdown()
				}
				assert.Eventually(t, func() bool { return openConnections.Load() == 0 }, 5*time.Second, 10*time.Millisecond, "every connection the case dialled should close")
			})
			ws := &websocket{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{
				URL:     wsURL,
				Handler: handler,
				Connector: func(ctx context.Context, conn Connection) error {
					var ok bool
					dialled, ok = conn.(*connection)
					require.True(t, ok, "the connector must be given a managed connection")
					if tc.dial {
						if err := conn.Dial(ctx, dialer, nil, nil); err != nil {
							return err
						}
					}
					if tc.readFault {
						require.True(t, dialled.setConnectedStatus(false), "the read fault must disconnect the connection the connector dialled")
					}
					return tc.connErr
				},
			}}
			conn, err := m.createConnection(t.Context(), nil, ws)
			require.ErrorIs(t, err, common.ErrFatal, "createConnection must return a fatal error")
			assert.ErrorIs(t, err, tc.want, "createConnection should return why the connection was not established")
			if tc.closeErr != nil {
				assert.ErrorIs(t, err, tc.closeErr, "createConnection should report a failure to close the connection")
			}
			assert.Nil(t, conn, "createConnection should return no connection")
			assert.Empty(t, ws.connections, "the websocket should track no connection")
			assert.Empty(t, m.connections, "the manager should track no connection")
			require.Eventually(t, func() bool { return openConnections.Load() == 0 }, 5*time.Second, 10*time.Millisecond, "createConnection must close a connection the connector dialled")
			resetManagerForNextConnectAttempt(t, m) // Nothing is left to wait for
		})
	}

	t.Run("a refused login waits for the connections to be read before it releases its own", func(t *testing.T) {
		t.Parallel()
		wsURL, dialer, _ := newConnectionCountingServer(t)
		m := NewManager()
		m.SetCanUseAuthenticatedEndpoints(true)
		refusing, result := make(chan struct{}), make(chan error, 1)
		ws := &websocket{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{
			URL: wsURL, Handler: handler,
			Connector: func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
			Authenticate: func(context.Context, Connection) error {
				m.connectionManagerMu.RLock()
				close(refusing)
				return errDastardlyReason
			},
		}}
		go func() {
			_, err := m.createConnection(t.Context(), nil, ws)
			result <- err
		}()
		select {
		case <-refusing:
		case <-time.After(5 * time.Second):
			require.Fail(t, "createConnection must log in")
		}
		select {
		case <-result:
			assert.Fail(t, "createConnection should wait for the lock the connections are read under")
		case <-time.After(50 * time.Millisecond):
		}
		assert.Len(t, ws.connections, 1, "the connection should stay tracked while the connections are read")
		m.connectionManagerMu.RUnlock()
		select {
		case err := <-result:
			require.ErrorIs(t, err, errDastardlyReason, "createConnection must return why the login was refused")
		case <-time.After(5 * time.Second):
			require.Fail(t, "createConnection must return once the lock is free")
		}
		assert.Empty(t, ws.connections, "the connection should be released")
		resetManagerForNextConnectAttempt(t, m)
	})

	t.Run("a connection is tracked, read and authenticated under one context", func(t *testing.T) {
		t.Parallel()
		wsURL, dialer, openConnections := newConnectionCountingServer(t)
		m := NewManager()
		var dialled Connection
		t.Cleanup(func() {
			if dialled != nil {
				// Shut down again on the passing path, where closing the socket a second time errors
				_ = dialled.Shutdown()
			}
			resetManagerForNextConnectAttempt(t, m)
			assert.Eventually(t, func() bool { return openConnections.Load() == 0 }, 5*time.Second, 10*time.Millisecond, "the connection the case dialled should close")
		})
		m.SetCanUseAuthenticatedEndpoints(true)
		ctx, inherits := callerContext(t)
		var loginConn Connection
		var logins int
		type handledMessage struct {
			inherits bool
			conn     Connection
			tracked  []Connection
		}
		handled := make(chan handledMessage, 1)
		var got handledMessage
		var ws *websocket
		ws = &websocket{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{
			URL: wsURL,
			Connector: func(ctx context.Context, conn Connection) error {
				dialled = conn
				assert.True(t, inherits(ctx), "the connector should dial under the connection's context")
				if err := conn.Dial(ctx, dialer, nil, nil); err != nil {
					return err
				}
				return conn.SendRawMessage(ctx, request.Unset, gws.TextMessage, []byte("echo"))
			},
			Authenticate: func(ctx context.Context, conn Connection) error {
				loginConn = conn
				logins++
				assert.True(t, inherits(ctx), "the login should run under the connection's context")
				select {
				case got = <-handled: // A login needs the connection's reader for its answer
					return nil
				case <-time.After(5 * time.Second):
					return errors.New("message not handled")
				}
			},
			Handler: func(ctx context.Context, conn Connection, _ []byte) error {
				select {
				case handled <- handledMessage{inherits: inherits(ctx), conn: conn, tracked: m.snapshotManagedConnections(ws)}:
				default:
				}
				return nil
			},
		}}
		conn, err := m.createConnection(ctx, nil, ws)
		require.NoError(t, err, "createConnection must not error")
		require.NotNil(t, conn, "createConnection must return the connection")
		assert.Equal(t, []Connection{conn}, ws.connections, "the websocket should track the connection")
		assert.Equal(t, map[Connection]*websocket{conn: ws}, m.connections, "the manager should track the connection as the websocket's")
		assert.Equal(t, 1, logins, "createConnection should authenticate the connection once")
		assert.Same(t, conn, dialled, "the connector should dial the connection created")
		assert.Same(t, conn, loginConn, "the login should authenticate the connection created")
		c, ok := conn.(*connection)
		require.True(t, ok, "createConnection must return a managed connection")
		assert.Equal(t, []Connection{conn}, got.tracked, "the connection should be tracked before its first message is handled")
		assert.True(t, got.inherits, "the reader should handle messages under the connection's context")
		assert.Same(t, conn, got.conn, "the reader should handle the messages of the connection created")
		assert.Zero(t, ws.optionalRetryAt, "a connection that is not optional should have no retry time")
		assert.Equal(t, m.ReadMessageErrors, c.readMessageErrors, "a connection that is not optional should report its faults to the websocket")
		assert.Equal(t, int32(1), ws.readers.Load(), "the connection should be counted as read for its setup")
		assert.Equal(t, m.ShutdownC, c.shutdown, "a connection that is not optional should stop with the websocket's routines")
		require.NoError(t, conn.Shutdown(), "Shutdown must not error")
		select {
		case <-m.ShutdownC:
			assert.Fail(t, "shutting a connection down should leave the websocket's routines running")
		default:
		}
		resetManagerForNextConnectAttempt(t, m)
		require.Eventually(t, func() bool { return openConnections.Load() == 0 }, 5*time.Second, 10*time.Millisecond, "the connection must close")
	})

	t.Run("authentication switched off by the dial of an authenticated only setup keeps no connection", func(t *testing.T) {
		t.Parallel()
		wsURL, dialer, openConnections := newConnectionCountingServer(t)
		m := NewManager()
		m.SetCanUseAuthenticatedEndpoints(true)
		var dialled Connection
		t.Cleanup(func() {
			if dialled != nil {
				// Shut down again on the passing path, where closing the socket a second time errors
				_ = dialled.Shutdown()
			}
			resetManagerForNextConnectAttempt(t, m)
		})
		ws := &websocket{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{
			URL: wsURL, Handler: handler, AuthenticatedOnly: true,
			Connector: func(ctx context.Context, conn Connection) error {
				dialled = conn
				m.SetCanUseAuthenticatedEndpoints(false)
				return conn.Dial(ctx, dialer, nil, nil)
			},
			Authenticate: func(context.Context, Connection) error {
				assert.Fail(t, "createConnection should not log in once authentication is off")
				return nil
			},
		}}
		conn, err := m.createConnection(t.Context(), nil, ws)
		require.ErrorIs(t, err, errAuthenticatedEndpointsUnavailable, "createConnection must report that the connection could not log in")
		assert.NotErrorIs(t, err, common.ErrFatal, "a setup left unconnected should not be fatal to the others")
		assert.Nil(t, conn, "createConnection should return no connection")
		assert.Empty(t, ws.connections, "the websocket should track no connection")
		assert.Empty(t, m.connections, "the manager should track no connection")
		m.Wg.Wait() // No reader is left behind
		require.Eventually(t, func() bool { return openConnections.Load() == 0 }, 5*time.Second, 10*time.Millisecond, "createConnection must close the connection")
	})

	for _, tc := range []struct {
		name            string
		canAuthenticate bool
		login           bool
	}{
		{name: "login skipped while authenticated endpoints cannot be used", login: true},
		{name: "login skipped without a login callback", canAuthenticate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dialer, _ := newConnectionCountingServer(t)
			m := NewManager()
			m.SetCanUseAuthenticatedEndpoints(tc.canAuthenticate)
			var logins int
			var dialled Connection
			// Released even when a check fails, so no reader outlives the row
			t.Cleanup(func() {
				if dialled != nil {
					require.NoError(t, dialled.Shutdown(), "Shutdown must not error")
					resetManagerForNextConnectAttempt(t, m)
				}
			})
			handled := make(chan string, 1)
			ws := &websocket{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{
				URL:     wsURL,
				Handler: func(_ context.Context, _ Connection, message []byte) error { handled <- string(message); return nil },
				Connector: func(ctx context.Context, conn Connection) error {
					dialled = conn
					return conn.Dial(ctx, dialer, nil, nil)
				},
			}}
			if tc.login {
				ws.setup.Authenticate = func(context.Context, Connection) error { logins++; return nil }
			}
			var conn Connection
			var err error
			require.NotPanics(t, func() { conn, err = m.createConnection(t.Context(), nil, ws) }, "createConnection must not panic")
			require.NoError(t, err, "createConnection must not error")
			require.NotNil(t, conn, "createConnection must return the connection")
			assert.Same(t, dialled, conn, "createConnection should return the connection it dialled")
			if tc.login {
				assert.Zero(t, logins, "createConnection should not log in")
			}
			assert.Equal(t, []Connection{conn}, ws.connections, "the websocket should track the connection")
			require.NoError(t, conn.SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("echo")), "SendRawMessage must not error")
			select {
			case message := <-handled:
				assert.Equal(t, "echo", message, "the connection should be read without a login")
			case <-time.After(5 * time.Second):
				assert.Fail(t, "the connection should be read without a login")
			}
		})
	}

	for _, tc := range []struct {
		name     string
		sibling  bool
		login    func(Connection) error
		closeErr error
	}{
		{name: "failed login", login: func(Connection) error { return errConnectionFault }},
		{name: "failed login on a connection already closed", login: func(conn Connection) error { return common.AppendError(errConnectionFault, conn.Shutdown()) }},
		{name: "failed login with a failure to close the connection", login: func(Connection) error { return errConnectionFault }, closeErr: errCloseFault},
		{name: "failed login with a failure to close the connection joined with its socket being closed", login: func(Connection) error { return errConnectionFault }, closeErr: common.AppendError(net.ErrClosed, errCloseFault)},
		{name: "failed login beside another connection of the setup", sibling: true, login: func(Connection) error { return errConnectionFault }},
	} {
		t.Run(tc.name+" releases the connection", func(t *testing.T) {
			t.Parallel()
			wsURL, dialer, openConnections := newConnectionCountingServer(t)
			failToClose(dialer, tc.closeErr)
			m := NewManager()
			var dialledConns []Connection
			t.Cleanup(func() {
				for _, conn := range dialledConns {
					// Shut down again on the passing path, where closing the socket a second time errors
					_ = conn.Shutdown()
				}
				resetManagerForNextConnectAttempt(t, m)
				assert.Eventually(t, func() bool { return openConnections.Load() == 0 }, 5*time.Second, 10*time.Millisecond, "every connection the case dialled should close")
			})
			var dialled *connection
			var loginConn Connection
			ws := &websocket{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{
				URL:     wsURL,
				Handler: handler,
				Connector: func(ctx context.Context, conn Connection) error {
					dialledConns = append(dialledConns, conn)
					var ok bool
					dialled, ok = conn.(*connection)
					require.True(t, ok, "the connector must be given a managed connection")
					return conn.Dial(ctx, dialer, nil, nil)
				},
				Authenticate: func(_ context.Context, conn Connection) error {
					loginConn = conn
					return tc.login(conn)
				},
			}}
			var others []*connection
			var wantSubs subscription.List
			if tc.sibling {
				// Established while authenticated endpoints cannot be used, so that only the next connection logs in
				sibling, err := m.createConnection(t.Context(), nil, ws)
				require.NoError(t, err, "createConnection must not error for the setup's other connection")
				other, ok := sibling.(*connection)
				require.True(t, ok, "createConnection must return a managed connection for the setup's other connection")
				others = append(others, other)
				sub := &subscription.Subscription{Channel: "sibling"}
				require.NoError(t, sub.SetState(subscription.SubscribedState), "SetState must not error for the setup's other subscription")
				require.NoError(t, other.Subscriptions().Add(sub), "Add must not error for the setup's other connection")
				require.NoError(t, ws.subscriptions.Add(sub), "Add must not error for the setup")
				wantSubs = subscription.List{sub}
			}
			m.SetCanUseAuthenticatedEndpoints(true)
			conn, err := m.createConnection(t.Context(), nil, ws)
			require.ErrorIs(t, err, errFailedToAuthenticate, "createConnection must report the failed login")
			assert.ErrorIs(t, err, common.ErrFatal, "a failed login should be fatal")
			assert.ErrorIs(t, err, errConnectionFault, "createConnection should keep the login's own error")
			assert.NotErrorIs(t, err, net.ErrClosed, "releasing the connection should not report closing a connection already closed")
			if tc.closeErr != nil {
				assert.ErrorIs(t, err, errCloseFault, "releasing the connection should report a failure to close it")
			}
			assert.Nil(t, conn, "createConnection should return no connection")
			require.NotNil(t, dialled, "createConnection must dial the connection")
			assert.Same(t, dialled, loginConn, "the login should be for the connection being created")
			assert.ElementsMatch(t, others, ws.connections, "the websocket should track only its other connections")
			tracked := make(map[Connection]*websocket, len(others))
			for _, other := range others {
				tracked[other] = ws
			}
			assert.Equal(t, tracked, m.connections, "the manager should track only the setup's other connections")
			assert.ElementsMatch(t, wantSubs, ws.subscriptions.List(), "the setup should keep its other connections' subscriptions")
			for _, sub := range ws.subscriptions.List() {
				assert.Equal(t, subscription.SubscribedState, sub.State(), "the setup's other subscriptions should stay subscribed")
			}
			require.Eventually(t, func() bool { return openConnections.Load() == int64(len(others)) }, 5*time.Second, 10*time.Millisecond, "the failed login must close its own connection")
			assert.Eventually(t, func() bool { return int(ws.readers.Load()) == len(others) }, 5*time.Second, 10*time.Millisecond, "only the setup's other connections should be counted as read")
			for _, other := range others {
				assert.True(t, other.IsConnected(), "the setup's other connection should stay connected")
				assert.ElementsMatch(t, wantSubs, other.Subscriptions().List(), "the setup's other connection should keep its subscriptions")
				for _, sub := range other.Subscriptions().List() {
					assert.Equal(t, subscription.SubscribedState, sub.State(), "the setup's other connection's subscriptions should stay subscribed")
				}
				require.NoError(t, other.Shutdown(), "Shutdown must not error for the setup's other connection")
			}
			resetManagerForNextConnectAttempt(t, m)
			require.Eventually(t, func() bool { return openConnections.Load() == 0 }, 5*time.Second, 10*time.Millisecond, "the failed login must close the connection")
		})
	}

	t.Run("an optional connection has a fault queue, routines and a context of its own", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			limiter := request.NewRateLimitWithWeight(time.Second, 1, 1)
			dials, logins := make(chan context.Context, 1), make(chan context.Context, 1)
			var dial func(context.Context, Connection) error
			m, dial, open := newOptionalTestManager(t, &ConnectionSetup{
				MessageFilter: "optional", Optional: true, ResponseMaxLimit: time.Minute, RateLimit: limiter,
				Connector: func(ctx context.Context, conn Connection) error {
					dials <- ctx
					return dial(ctx, conn)
				},
				Authenticate: func(ctx context.Context, _ Connection) error {
					logins <- ctx
					time.Sleep(2 * optionalConnectionDialTimeout) // A login waits on its requests' own limits
					return ctx.Err()
				},
			})
			m.SetCanUseAuthenticatedEndpoints(true)
			m.setState(connectedState) // For the cleanup to shut the connection down
			ws := m.connectionManager[1]
			ctx, end := context.WithCancel(t.Context())
			started := time.Now()
			created, err := m.createConnection(ctx, end, ws)
			require.NoError(t, err, "createConnection must not error")
			conn, ok := created.(*connection)
			require.True(t, ok, "createConnection must return a managed connection")
			dialCtx, loginCtx := <-dials, <-logins
			deadline, bounded := dialCtx.Deadline()
			assert.True(t, bounded, "the dial should be bounded")
			assert.Equal(t, started.Add(optionalConnectionDialTimeout), deadline, "the dial should be bounded by the optional dial timeout")
			require.Error(t, dialCtx.Err(), "the dial's context must have ended")
			_, bounded = loginCtx.Deadline()
			assert.False(t, bounded, "the login should not be bounded as the dial is")
			assert.Equal(t, time.Minute, conn.ResponseMaxLimit, "the connection should have the setup's response limit")
			assert.Same(t, limiter, conn.RateLimit, "the connection should have the setup's rate limiter")
			assert.NotEqual(t, m.ReadMessageErrors, conn.readMessageErrors, "the connection should report its faults apart from the websocket's")
			assert.Equal(t, 1, cap(conn.readMessageErrors), "the connection's reader should not wait to report its fault")
			assert.Equal(t, int32(1), ws.readers.Load(), "the connection should be read")
			assert.False(t, hasReturned(conn.shutdown), "the connection's routines should run until it is shut down")

			require.NoError(t, conn.Shutdown(), "Shutdown must not error")
			assert.True(t, hasReturned(conn.shutdown), "shutting the connection down should stop its routines")
			require.ErrorIs(t, ctx.Err(), context.Canceled, "shutting the connection down must end its context")
			assert.False(t, hasReturned(m.ShutdownC), "shutting the connection down should leave the websocket's routines running")
			assert.NotPanics(t, func() {
				assert.ErrorIs(t, conn.Shutdown(), net.ErrClosed, "Shutdown should error on a socket already closed")
			}, "shutting the connection down again should not stop its routines twice")
			synctest.Wait()
			assert.Zero(t, ws.readers.Load(), "the connection should be read no longer")
			assert.True(t, conn.readerReturned.Load(), "the connection's reader should be known to have returned")
			assert.Zero(t, open.Load(), "the connection should be closed")

			ctx, end = context.WithCancel(t.Context())
			created, err = m.createConnection(ctx, end, ws)
			require.NoError(t, err, "createConnection must not error")
			end()
			synctest.Wait()
			assert.True(t, connectionClosed(created), "a connection should be shut down as its context ends")
		})
	})

	t.Run("an optional connection whose dial is not answered is given up at the dial's limit", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, _, _ := newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true, Connector: func(ctx context.Context, _ Connection) error { return awaitAnswer(ctx, nil) }})
			ctx, end := context.WithCancel(t.Context())
			started := time.Now()
			_, err := m.createConnection(ctx, end, m.connectionManager[1])
			require.ErrorIs(t, err, context.DeadlineExceeded, "createConnection must return that the dial took too long")
			assert.Equal(t, optionalConnectionDialTimeout, time.Since(started), "the dial should be given up at its limit")
			assert.ErrorIs(t, ctx.Err(), context.Canceled, "the context of a connection not made should be released")
			assert.Zero(t, m.connectionManager[1].readers.Load(), "nothing should be read")
		})
	})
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

	for _, duplicate := range []bool{false, true} {
		t.Run("subscribes once under the caller's context, a subscription already the connection's "+strconv.FormatBool(duplicate), func(t *testing.T) {
			t.Parallel()
			m := NewManager()
			m.useMultiConnectionManagement = true
			wsURL, dialer, _ := newConnectionCountingServer(t)
			ctx, inherits := callerContext(t)
			subs := subscription.List{{Channel: "one"}, {Channel: "two"}}
			var subscribes int
			ws := &websocket{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{
				URL:     wsURL,
				Handler: func(context.Context, Connection, []byte) error { return nil },
				Connector: func(ctx context.Context, conn Connection) error {
					assert.True(t, inherits(ctx), "the connection should be dialled under the caller's context")
					return conn.Dial(ctx, dialer, nil, nil)
				},
			}}
			t.Cleanup(func() { cleanupManagedConnectionReaders(t, m, ws) })
			ws.setup.Subscriber = func(ctx context.Context, conn Connection, got subscription.List) error {
				subscribes++
				assert.True(t, inherits(ctx), "the subscriber should run under the caller's context")
				assert.Equal(t, []Connection{conn}, ws.connections, "the subscriber should be given the connection made")
				assert.Equal(t, subs, got, "the subscriber should be given the subscriptions")
				if duplicate {
					require.NoError(t, conn.Subscriptions().Add(got[0]), "Add must not error for the connection")
				}
				return common.AppendError(ws.subscriptions.Add(got[0]), ws.subscriptions.Add(got[1]))
			}
			err := m.createConnectAndSubscribe(ctx, ws, subs)
			assert.Equal(t, 1, subscribes, "the connection should subscribe once")
			if duplicate {
				require.ErrorIs(t, err, subscription.ErrDuplicate, "createConnectAndSubscribe must return why a subscription was not recorded")
				assert.ErrorIs(t, err, ErrSubscriptionFailure, "a subscription that was not recorded should be a subscription failure")
				return
			}
			require.NoError(t, err, "createConnectAndSubscribe must not error")
			assert.ElementsMatch(t, subs, ws.connections[0].Subscriptions().List(), "the connection should hold its subscriptions")
		})
	}

	t.Run("authentication switched off by the dial of an authenticated only setup subscribes nothing", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		wsURL, dialer, openConnections := newConnectionCountingServer(t)
		m.SetCanUseAuthenticatedEndpoints(true)
		ws := &websocket{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{
			URL:               wsURL,
			AuthenticatedOnly: true,
			Handler:           func(context.Context, Connection, []byte) error { return nil },
			Connector: func(ctx context.Context, conn Connection) error {
				m.SetCanUseAuthenticatedEndpoints(false)
				return conn.Dial(ctx, dialer, nil, nil)
			},
			Subscriber: func(context.Context, Connection, subscription.List) error {
				assert.Fail(t, "nothing should be subscribed without a connection")
				return nil
			},
		}}
		err := m.createConnectAndSubscribe(t.Context(), ws, subscription.List{{Channel: "one"}})
		require.ErrorIs(t, err, errAuthenticatedEndpointsUnavailable, "createConnectAndSubscribe must return that the connection could not log in")
		assert.NotErrorIs(t, err, common.ErrFatal, "a setup left unconnected should not be fatal to the others")
		assert.NotErrorIs(t, err, ErrSubscriptionFailure, "a setup left unconnected should not be a subscription failure")
		assert.Empty(t, ws.connections, "the websocket should track no connection")
		assert.Zero(t, ws.subscriptions.Len(), "the setup should hold no subscription")
		m.Wg.Wait() // No reader is left behind
		require.Eventually(t, func() bool { return openConnections.Load() == 0 }, 5*time.Second, 10*time.Millisecond, "the connection must close")
	})

	errCloseFault := errors.New("close fault")
	for _, tc := range []struct {
		name     string
		login    func(Connection) error
		closeErr error
	}{
		{
			name: "failing to authenticate a connection already closed reports no close error",
			// As a handler might close the connection on a login refusal before the login reports it
			login: func(conn Connection) error { return common.AppendError(errConnectionFault, conn.Shutdown()) },
		},
		{
			name:     "failing to authenticate reports a failure to close the connection",
			login:    func(Connection) error { return errConnectionFault },
			closeErr: errCloseFault,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := NewManager()
			wsURL, dialer, openConnections := newConnectionCountingServer(t)
			failToClose(dialer, tc.closeErr)
			ws := &websocket{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{
				URL:          wsURL,
				Handler:      func(context.Context, Connection, []byte) error { return nil },
				Connector:    func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
				Authenticate: func(_ context.Context, conn Connection) error { return tc.login(conn) },
			}}
			m.SetCanUseAuthenticatedEndpoints(true)
			err := m.createConnectAndSubscribe(t.Context(), ws, nil)
			require.ErrorIs(t, err, errFailedToAuthenticate, "createConnectAndSubscribe must report the failed login")
			assert.ErrorIs(t, err, common.ErrFatal, "a failed login should be fatal")
			assert.ErrorIs(t, err, errConnectionFault, "createConnectAndSubscribe should keep the login's own error")
			assert.NotErrorIs(t, err, net.ErrClosed, "releasing the connection should not report closing a connection already closed")
			if tc.closeErr != nil {
				assert.ErrorIs(t, err, tc.closeErr, "releasing the connection should report a failure to close it")
			}
			assert.Empty(t, ws.connections, "failed authentication should not leave the connection tracked by websocket")
			var readersDone atomic.Bool
			go func() {
				m.Wg.Wait()
				readersDone.Store(true)
			}()
			require.Eventually(t, func() bool {
				return openConnections.Load() == 0 && readersDone.Load()
			}, 5*time.Second, 10*time.Millisecond, "failed authentication must close the connection and stop its reader")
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

		require.NoError(t, m.createConnectAndSubscribe(t.Context(), ws, subscription.List{first, second}), "createConnectAndSubscribe must not error")
		assert.Equal(t, 1, resubscriber.unsubscribes, "the first subscription should be unsubscribed while the subscriber waits")
		assert.Equal(t, 2, resubscriber.subscribes, "the first subscription should be subscribed again while the subscriber waits")
		require.Len(t, ws.connections, 1, "connection must be tracked by websocket")
		for _, s := range []*subscription.Subscription{first, second} {
			assert.Samef(t, s, ws.subscriptions.Get(s), "manager store should hold %s", s.Channel)
			assert.Samef(t, s, ws.connections[0].Subscriptions().Get(s), "connection store should hold %s", s.Channel)
		}
	})

	t.Run("an optional connection cut off while it records what its handler subscribed to", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.useMultiConnectionManagement = true
		server, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
		}))
		caller, cutOff := context.WithCancel(t.Context())
		defer cutOff()
		asked := subscription.List{{Channel: "first"}, {Channel: "second"}, {Channel: "third"}}
		handled := subscription.List{asked[0].Clone(), asked[1].Clone(), asked[2].Clone()}
		own := watched(func() {
			cutOff()
			time.Sleep(50 * time.Millisecond) // For the release to be next to read the connection's list, with only the first in it
		})
		var handler sync.WaitGroup
		ws := &websocket{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{
			Optional: true,
			URL:      "ws" + server.URL[len("http"):] + "/ws",
			Connector: func(ctx context.Context, conn Connection) error {
				return conn.Dial(ctx, dialer, nil, nil)
			},
			Subscriber: func(ctx context.Context, conn Connection, subs subscription.List) error {
				if subs[0] == handled[0] {
					return m.AddSuccessfulSubscriptions(conn, subs...)
				}
				require.NoError(t, conn.Subscriptions().Add(own), "Add must not error")
				handler.Go(func() {
					defer cutOff()
					assert.NoError(t, m.SubscribeToChannels(ctx, conn, handled), "SubscribeToChannels should not error")
				})
				<-ctx.Done()
				return ctx.Err()
			},
			Handler: func(context.Context, Connection, []byte) error { return nil },
		}}
		t.Cleanup(func() { cleanupManagedConnectionReaders(t, m, ws) })

		require.ErrorIs(t, m.createConnectAndSubscribe(caller, ws, asked), context.Canceled, "createConnectAndSubscribe must return why it was cut off")
		handler.Wait()
		assert.Empty(t, ws.subscriptions.List(), "every subscription should be released")
	})

	for _, tc := range []struct {
		name, during string
		// answered has the server answer as the context ends, cancelled has the context cancelled, not timed out, taken has
		// the setup's other connection subscribe one of the two streams meanwhile, and the login's, waiting has the first one
		// recorded before its answer comes, copied has an equivalent of its subscription recorded, again has it be one that
		// was unsubscribed before, and late has it recorded as the second one is released
		answered, cancelled, taken, waiting, copied, again, late bool
	}{
		{name: "dial", during: "dial"},
		{name: "login", during: "login"},
		{name: "subscription", during: "subscription"},
		{name: "subscription, cancelled", during: "subscription", cancelled: true},
		{name: "subscription, answered as it ends", during: "subscription", answered: true},
		{name: "subscription, recorded as a copy", during: "subscription", copied: true},
		{name: "subscription, recorded as a copy and answered as it ends", during: "subscription", copied: true, answered: true},
		{name: "subscription, which another connection has made", during: "subscription", taken: true},
		{name: "subscription, which another connection has made, answered as it ends", during: "subscription", taken: true, answered: true},
		{name: "subscription, which another connection has asked for", during: "subscription", taken: true, waiting: true},
		{name: "subscription, a copy of which another connection has made", during: "subscription", taken: true, copied: true},
		{name: "subscription, a copy of which another connection has made, answered as it ends", during: "subscription", taken: true, copied: true, answered: true},
		{name: "subscription, a copy of which another connection has made again", during: "subscription", taken: true, copied: true, again: true},
		{name: "subscription, recorded as it is released", during: "subscription", late: true},
		{name: "subscription, still waiting after it was unsubscribed", during: "subscription", waiting: true, again: true},
	} {
		t.Run("an optional connection whose caller's context ends during its "+tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var contexts []context.Context
				// As a server that never answers would, each step runs until its context ends
				step := func(ctx context.Context, name string) error {
					assert.Truef(t, fromCaller(ctx), "the %s's context should come from the caller's", name)
					contexts = append(contexts, ctx)
					if name == tc.during {
						if err := awaitAnswer(ctx, nil); !tc.answered {
							return err
						}
					}
					return nil
				}
				var m *Manager
				var dial func(context.Context, Connection) error
				idle, other := &connection{subscriptions: subscription.NewStore()}, &connection{subscriptions: subscription.NewStore()}
				held, wanted := &subscription.Subscription{Channel: "held"}, &subscription.Subscription{Channel: "one"}
				own, byLogin := &subscription.Subscription{Channel: "own"}, &subscription.Subscription{Channel: "login"}
				asked, recorded, left, released := wanted, wanted, subscription.List{held}, subscription.List{own, byLogin}
				var others subscription.List
				states := func(subs subscription.List) (states []subscription.State) {
					for _, s := range subs {
						states = append(states, s.State())
					}
					return states
				}
				var before []subscription.State
				if tc.copied {
					asked, recorded = &subscription.Subscription{Channel: "one"}, &subscription.Subscription{Channel: "one"}
				}
				if tc.again {
					require.NoError(t, asked.SetState(subscription.UnsubscribedState), "SetState must not error")
				}
				if tc.taken {
					left, others, released = append(left, recorded, byLogin), subscription.List{asked, byLogin}, subscription.List{own}
				} else if !tc.late {
					released = append(released, recorded)
				}
				m, dial, open := newOptionalTestManager(t, &ConnectionSetup{
					MessageFilter: "optional", Optional: true, GenerateSubscriptions: generate("one"),
					Connector: func(ctx context.Context, conn Connection) error {
						return common.AppendError(step(ctx, "dial"), dial(context.WithoutCancel(ctx), conn))
					},
					Authenticate: func(ctx context.Context, conn Connection) error {
						if tc.during == "subscription" {
							require.NoError(t, m.SubscribeToChannels(ctx, conn, subscription.List{byLogin}), "SubscribeToChannels must not error")
						}
						return step(ctx, "login")
					},
					Subscriber: func(ctx context.Context, conn Connection, subs subscription.List) error {
						add := m.AddSuccessfulSubscriptions
						if tc.waiting {
							add = m.AddSubscriptions
						}
						switch {
						case conn == other:
							return add(conn, recorded, byLogin)
						case subs[0] == byLogin:
							return m.AddSuccessfulSubscriptions(conn, byLogin)
						}
						assert.Equal(t, subscription.List{wanted, own}, subs, "the connection should be asked for every subscription")
						require.NoError(t, m.AddSuccessfulSubscriptions(conn, own), "AddSuccessfulSubscriptions must not error")
						record := func() { require.NoError(t, add(conn, recorded), "the subscription must be recorded") }
						switch {
						case tc.taken:
							// The connection still lists the login's, as after a resubscription that failed
							require.NoError(t, m.RemoveSubscriptions(conn, byLogin), "RemoveSubscriptions must not error")
							require.NoError(t, m.SubscribeToChannels(ctx, other, others), "SubscribeToChannels must not error")
						case tc.late:
							others = subscription.List{watched(record)}
							require.NoError(t, other.subscriptions.Add(others[0]), "Add must not error")
						default:
							record()
						}
						before = states(slices.Concat(left, others))
						return step(ctx, "subscription")
					},
				})
				m.SetCanUseAuthenticatedEndpoints(true)
				m.setState(connectedState) // For the cleanup to shut the connection down
				ws := m.connectionManager[1]
				m.trackConnection(idle, ws)
				m.trackConnection(other, ws)
				require.NoError(t, ws.subscriptions.Add(held), "Add must not error")
				caller, _ := callerContext(t)
				ctx, cancel := context.WithTimeout(caller, time.Second)
				defer cancel()
				want := context.DeadlineExceeded
				if tc.cancelled {
					ctx, cancel = context.WithCancel(caller)
					defer time.AfterFunc(time.Second, cancel).Stop()
					want = context.Canceled
				}
				started := time.Now()
				err := m.createConnectAndSubscribe(ctx, ws, subscription.List{wanted, own})
				require.ErrorIs(t, err, want, "createConnectAndSubscribe must return why it was cut off")
				assert.Equal(t, 1, strings.Count(err.Error(), want.Error()), "createConnectAndSubscribe should tell so once")
				assert.NotErrorIs(t, err, subscription.ErrNotFound, "each subscription should be released once")
				assert.Equal(t, time.Second, time.Since(started), "a connection being made should end with the caller's context")
				for _, ctx := range contexts {
					assert.ErrorIs(t, ctx.Err(), context.Canceled, "every context the connection was given should have ended")
				}
				synctest.Wait()
				assert.Zero(t, open.Load(), "the connection should be closed")
				assert.Equal(t, []Connection{idle, other}, ws.connections, "only the setup's other connections should be left")
				assert.Equal(t, map[Connection]*websocket{idle: ws, other: ws}, m.connections, "the manager should track only the setup's other connections")
				assert.ElementsMatch(t, left, ws.subscriptions.List(), "only the setup's other subscriptions should be left")
				assert.ElementsMatch(t, others, other.subscriptions.List(), "the other connection should still list its own")
				if tc.during == "subscription" {
					assert.Equal(t, before, states(slices.Concat(left, others)), "the setup's other subscriptions should stay as they were")
					if tc.again && !tc.taken {
						assert.ErrorIs(t, err, subscription.ErrInStateAlready, "one that was unsubscribed already should be reported")
					} else {
						assert.NotErrorIs(t, err, subscription.ErrInStateAlready, "one still subscribed should not be reported as unsubscribed already")
					}
					for _, s := range released {
						assert.Equalf(t, subscription.UnsubscribedState, s.State(), "the connection closed should not stay subscribed to %s", s.Channel)
					}
				}
			})
		})
	}

	t.Run("an optional connection outlives the caller's context", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			subscribes, reads := make(chan context.Context, 1), make(chan context.Context, 1)
			var m *Manager
			m, _, _ = newOptionalTestManager(t, &ConnectionSetup{
				MessageFilter: "optional", Optional: true, GenerateSubscriptions: generate("one"),
				Subscriber: func(ctx context.Context, conn Connection, subs subscription.List) error {
					subscribes <- ctx
					return m.AddSuccessfulSubscriptions(conn, subs...)
				},
				Handler: func(ctx context.Context, _ Connection, _ []byte) error {
					reads <- ctx
					return nil
				},
			})
			m.setState(connectedState) // For the cleanup to shut the connection down
			ws := m.connectionManager[1]
			ctx, _ := callerContext(t)
			subs := subscription.List{{Channel: "one"}}
			require.NoError(t, m.createConnectAndSubscribe(ctx, ws, subs), "createConnectAndSubscribe must not error")
			subscribeCtx := <-subscribes
			_, bounded := subscribeCtx.Deadline()
			assert.False(t, bounded, "a connection should not take on its caller's deadline")
			assert.True(t, fromCaller(subscribeCtx), "a connection should keep its caller's values")
			time.Sleep(time.Hour) // Well past the end of the caller's context
			require.Error(t, ctx.Err(), "the caller's context must have ended")
			conn := requireManagedConnection(t, m, "optional")
			require.True(t, conn.IsConnected(), "the connection must stay up")
			require.NoError(t, conn.SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("echo")), "SendRawMessage must not error")
			select {
			case readCtx := <-reads:
				assert.NoError(t, readCtx.Err(), "the connection's messages should be read under a live context")
				assert.True(t, fromCaller(readCtx), "the connection's messages should be read under a context from the caller's")
			case <-time.After(time.Minute):
				require.Fail(t, "the connection's messages must still be read")
			}
			assert.Equal(t, subs, ws.subscriptions.List(), "the subscription should be recorded for the setup")
			assert.Equal(t, subs, conn.Subscriptions().List(), "the subscription should be recorded for the connection")
		})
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

	t.Run("an optional connection leaves the websocket connected and its lock free while its server is slow", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			answer := make(chan struct{})
			answerNow := sync.OnceFunc(func() { close(answer) })
			defer answerNow()
			m, _, _ := newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true, Connector: func(ctx context.Context, _ Connection) error {
				return common.AppendError(awaitAnswer(ctx, answer), errDastardlyReason)
			}})
			result := make(chan error, 1)
			go func() { result <- m.Connect(t.Context()) }()
			synctest.Wait()
			assert.True(t, m.IsConnected(), "the websocket should count as connected")
			require.True(t, m.m.TryLock(), "Connect must leave the websocket's lock free")
			m.m.Unlock()
			required := requireManagedConnection(t, m, "required")
			assert.Empty(t, result, "Connect should wait for the optional connection's first attempt")
			answerNow()
			assert.ErrorIs(t, <-result, errDastardlyReason, "Connect should return why the optional connection was not established")
			assert.True(t, m.IsConnected(), "the websocket should stay connected")
			assert.True(t, required.IsConnected(), "the required connection should stay up")
		})
	})

	t.Run("an optional connection's failure is returned with the others' subscription failures", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, dial, _ := newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true, Connector: func(context.Context, Connection) error { return errDastardlyReason }})
			errRefused := errors.New("subscription refused")
			require.NoError(t, m.SetupNewConnection(&ConnectionSetup{
				URL: m.connectionManager[0].setup.URL, MessageFilter: "subscribed", Connector: dial,
				Handler:               func(context.Context, Connection, []byte) error { return nil },
				GenerateSubscriptions: func(context.Context) (subscription.List, error) { return subscription.List{{Channel: "one"}}, nil },
				Subscriber:            func(context.Context, Connection, subscription.List) error { return errRefused },
				Unsubscriber:          func(context.Context, Connection, subscription.List) error { return nil },
			}), "SetupNewConnection must not error")
			err := m.Connect(t.Context())
			assert.ErrorIs(t, err, errRefused, "Connect should return why the subscription failed")
			assert.ErrorIs(t, err, errDastardlyReason, "Connect should return why the optional connection was not established")
			assert.True(t, m.IsConnected(), "neither failure should disconnect the websocket")
		})
	})

	t.Run("each connection is dialled under the caller's context", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ctx, inherits := callerContext(t)
			var dials atomic.Int32
			var dial func(context.Context, Connection) error
			connector := func(from func(context.Context) bool) func(context.Context, Connection) error {
				return func(ctx context.Context, conn Connection) error {
					dials.Add(1)
					assert.True(t, from(ctx), "the connection's context should come from the caller's")
					return dial(ctx, conn)
				}
			}
			m, dial, _ := newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true, Connector: connector(fromCaller)})
			m.connectionManager[0].setup.Connector = connector(inherits)
			require.NoError(t, m.Connect(ctx), "Connect must not error")
			assert.Equal(t, int32(2), dials.Load(), "the required and the optional connection should be dialled")
			assert.True(t, requireManagedConnection(t, m, "optional").IsConnected(), "the optional connection should be up once Connect returns")
		})
	})

	t.Run("a websocket already connected leaves its optional connection alone", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, dials := newRefusedOptionalTestManager(t)
			require.ErrorIs(t, m.Connect(t.Context()), errDastardlyReason, "Connect must return why the optional connection was not established")
			time.Sleep(optionalConnectionRetryDelay)
			err := m.Connect(t.Context())
			require.ErrorIs(t, err, errAlreadyConnected, "Connect must refuse a websocket already connected")
			assert.NotErrorIs(t, err, errDastardlyReason, "Connect should not try the optional connection of a websocket already connected")
			assert.Equal(t, int32(1), dials.Load(), "Connect should not dial for a websocket already connected")
		})
	})

	t.Run("a websocket disabled but not yet shut down leaves its optional connection alone", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, dials := newRefusedOptionalTestManager(t)
			require.ErrorIs(t, m.Connect(t.Context()), errDastardlyReason, "Connect must return why the optional connection was not established")
			require.NoError(t, m.Disable(), "Disable must not error")
			time.Sleep(optionalConnectionRetryDelay)
			err := m.Connect(t.Context())
			require.ErrorIs(t, err, ErrWebsocketNotEnabled, "Connect must refuse a disabled websocket")
			assert.NotErrorIs(t, err, errDastardlyReason, "Connect should not try the optional connection of a disabled websocket")
			assert.Equal(t, int32(1), dials.Load(), "Connect should not dial for a disabled websocket")
		})
	})

	t.Run("a required connection's failure leaves the optional one undialled", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, _, _ := newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true, Connector: func(context.Context, Connection) error {
				assert.Fail(t, "an optional connection should not be dialled for a disconnected websocket")
				return nil
			}})
			m.connectionManager[0].setup.Connector = func(context.Context, Connection) error { return errDastardlyReason }
			err := m.Connect(t.Context())
			require.ErrorIs(t, err, errDastardlyReason, "Connect must return the required connection's failure")
			assert.False(t, m.IsConnected(), "the websocket should be disconnected")
		})
	})

	for _, tc := range []struct {
		name string
		// subscriptions is how many the authenticated only setup generates, one to a connection, or none for a setup
		// that needs no subscriptions
		subscriptions int
		// switchesOn is the dial that switches authentication off
		switchesOn  int32
		connections int
	}{
		{name: "setup without subscriptions", switchesOn: 1},
		{name: "first of a setup's connections", subscriptions: 3, switchesOn: 1},
		{name: "second of a setup's connections", subscriptions: 3, switchesOn: 2, connections: 1},
	} {
		t.Run("authentication switched off by the dial of an authenticated only "+tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var dials atomic.Int32
				m, dial, open := newOptionalTestManager(t)
				connector := func(ctx context.Context, conn Connection) error {
					if dials.Add(1) == tc.switchesOn {
						m.SetCanUseAuthenticatedEndpoints(false)
					}
					return dial(ctx, conn)
				}
				handler := func(context.Context, Connection, []byte) error { return nil }
				subs := make(subscription.List, tc.subscriptions)
				for i := range subs {
					subs[i] = &subscription.Subscription{Channel: strconv.Itoa(i), Authenticated: true}
				}
				wsURL := m.connectionManager[0].setup.URL
				require.NoError(t, m.SetupNewConnection(&ConnectionSetup{
					URL: wsURL, MessageFilter: "authenticated", AuthenticatedOnly: true, MaxSubscriptions: 1, SubscriptionsNotRequired: tc.subscriptions == 0, Connector: connector, Handler: handler,
					GenerateSubscriptions: func(context.Context) (subscription.List, error) { return subs, nil },
					Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
						return m.AddSuccessfulSubscriptions(conn, subs...)
					},
					Unsubscriber: func(context.Context, Connection, subscription.List) error { return nil },
				}), "SetupNewConnection must not error for the authenticated only setup")
				require.NoError(t, m.SetupNewConnection(&ConnectionSetup{URL: wsURL, MessageFilter: "later", SubscriptionsNotRequired: true, Connector: dial, Handler: handler}), "SetupNewConnection must not error for the later setup")
				refuseSubscription(m.connectionManager[0].setup, errDastardlyReason)
				m.SetCanUseAuthenticatedEndpoints(true)
				err := m.Connect(t.Context())
				require.ErrorIs(t, err, errDastardlyReason, "Connect must keep an earlier setup's subscription failure")
				assert.NotErrorIs(t, err, errAuthenticatedEndpointsUnavailable, "Connect should leave a setup that can no longer log in unconnected rather than fail")
				assert.NotErrorIs(t, err, common.ErrFatal, "a setup left unconnected should not be fatal to the others")
				assert.True(t, m.IsConnected(), "the websocket should be connected")
				assert.True(t, requireManagedConnection(t, m, "required").IsConnected(), "the connection before it should stay up")
				assert.True(t, requireManagedConnection(t, m, "later").IsConnected(), "the connection after it should be up")
				assert.Equal(t, tc.switchesOn, dials.Load(), "nothing more should be dialled for the setup once authentication is off")
				assert.Len(t, m.connectionManager[1].connections, tc.connections, "the setup should keep the connections made before authentication was switched off")
				assert.Equal(t, tc.connections, m.connectionManager[1].subscriptions.Len(), "the setup should hold the subscriptions of the connections it keeps")
				synctest.Wait()
				assert.Equal(t, int64(2+tc.connections), open.Load(), "the server should hold only the connections kept")
			})
		})
	}

	for _, tc := range []struct {
		name  string
		unset func(*ConnectionSetup)
		want  error
	}{
		{name: "connector", unset: func(setup *ConnectionSetup) { setup.Connector = nil }, want: errNoConnectFunc},
		{name: "handler", unset: func(setup *ConnectionSetup) { setup.Handler = nil }, want: errWebsocketDataHandlerUnset},
	} {
		t.Run("an optional setup without a "+tc.name+" leaves the others connected", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m, _, _ := newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true})
				tc.unset(m.connectionManager[1].setup)
				require.ErrorIs(t, m.Connect(t.Context()), tc.want, "Connect must return what the setup lacks")
				assert.True(t, m.IsConnected(), "the websocket should be connected without the setup")
				assert.True(t, requireManagedConnection(t, m, "required").IsConnected(), "the required connection should be up")
			})
		})
	}

	t.Run("a websocket with only optional streams", func(t *testing.T) {
		t.Parallel()
		// connectStreams connects a websocket whose required setup has nothing to stream, with an optional connection for
		// requests and two optional streams, whose dials end as outcomes says
		connectStreams := func(t *testing.T, outcomes ...func(context.Context) error) (m *Manager, dials *[2]int, err error) {
			t.Helper()
			dials = new([2]int)
			var mu sync.Mutex
			var dial func(context.Context, Connection) error
			streams := make([]*ConnectionSetup, len(outcomes))
			for i, outcome := range outcomes {
				name := "stream" + strconv.Itoa(i)
				streams[i] = &ConnectionSetup{MessageFilter: name, Optional: true, GenerateSubscriptions: generate(name), Connector: func(ctx context.Context, conn Connection) error {
					mu.Lock()
					dials[i]++
					mu.Unlock()
					if err := outcome(ctx); err != nil {
						return err
					}
					return dial(ctx, conn)
				}}
			}
			m, dial, _ = newOptionalTestManager(t, append([]*ConnectionSetup{{MessageFilter: "requests", Optional: true}}, streams...)...)
			withoutRequired(m)
			return m, dials, m.Connect(t.Context())
		}
		up := func(context.Context) error { return nil }
		refuse := func(context.Context) error { return errDastardlyReason }

		t.Run("is connected once one is up", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				refused := make(chan struct{})
				m, dials, err := connectStreams(t,
					func(ctx context.Context) error { close(refused); return refuse(ctx) },
					func(ctx context.Context) error { return awaitAnswer(ctx, refused) },
				)
				require.ErrorIs(t, err, errDastardlyReason, "Connect must return why the other stream was refused")
				assert.True(t, m.IsConnected(), "the websocket should be connected with one of its streams")
				assert.True(t, requireManagedConnection(t, m, "stream1").IsConnected(), "the stream should be up")
				assert.True(t, requireManagedConnection(t, m, "requests").IsConnected(), "the connection for requests should be up once the websocket is connected")
				assert.True(t, m.MissingSubscription("stream0", asset.Futures, currency.NewBTCUSDT()), "the refused stream should be missing")
				assert.Equal(t, [2]int{1, 1}, *dials, "each stream should be dialled once")
			})
		})

		t.Run("stays disconnected while every one is refused", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var refused atomic.Bool
				refused.Store(true)
				first := func(ctx context.Context) error {
					if refused.Load() {
						return refuse(ctx)
					}
					return nil
				}
				m, dials, err := connectStreams(t, first, refuse)
				for i := range 2 {
					assert.ErrorContains(t, err, "cannot connect to optional [conn:"+strconv.Itoa(3+i)+"] [URL:"+m.connectionManager[2+i].setup.URL+"]: "+common.ErrFatal.Error()+": "+errDastardlyReason.Error(), "Connect should name each stream refused with why")
				}
				assert.Equal(t, 2, strings.Count(err.Error(), errDastardlyReason.Error()), "each stream's refusal should be returned once")
				assert.False(t, m.IsConnected(), "the websocket should be disconnected")
				assert.False(t, m.IsConnecting(), "the websocket should no longer be connecting")
				_, err = m.GetConnection("requests")
				assert.ErrorIs(t, err, ErrNotConnected, "the connection for requests should not be up while the websocket is disconnected")

				require.ErrorIs(t, m.Connect(t.Context()), errDastardlyReason, "Connect must return why the first stream was refused")
				assert.Equal(t, [2]int{2, 1}, *dials, "only the first stream should be dialled again before the others' retry is due")
				refused.Store(false)
				require.NoError(t, m.Connect(t.Context()), "Connect must not error once a stream is up")
				assert.True(t, m.IsConnected(), "the websocket should be connected once a stream is up")
				assert.True(t, requireManagedConnection(t, m, "stream0").IsConnected(), "the stream should be up")
				assert.True(t, requireManagedConnection(t, m, "requests").IsConnected(), "the connection for requests should be up")
			})
		})

		t.Run("is disconnected by its monitor and connected again after losing them", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m, _, err := connectStreams(t, slices.Repeat([]func(context.Context) error{up}, 2)...)
				require.NoError(t, err, "Connect must not error")
				require.NoError(t, requireManagedConnection(t, m, "requests").Shutdown(), "Shutdown must not error for the connection for requests")
				for _, name := range []string{"stream0", "stream1"} {
					require.NoErrorf(t, faultConnection(requireManagedConnection(t, m, name)), "faulting the connection of %s must not error", name)
				}
				m.retryOptional(t.Context())
				assert.False(t, m.IsConnected(), "a websocket left with nothing connected should be disconnected")
				m.reconnect(t.Context())
				assert.True(t, m.IsConnected(), "the websocket should be connected again")
			})
		})
	})

	t.Run("a refused batch disconnects the websocket", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, _, _ := newOptionalTestManager(t)
			// The connection made before the refused one fails to close
			wsURL, dialer, open := newConnectionCountingServer(t)
			failToClose(dialer, errConnectionFault)
			required := m.connectionManager[0].setup
			required.URL = wsURL
			required.Connector = func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) }
			require.NoError(t, m.SetupNewConnection(&ConnectionSetup{
				URL: wsURL, MessageFilter: "refused",
				Connector:             func(context.Context, Connection) error { return errDastardlyReason },
				Handler:               func(context.Context, Connection, []byte) error { return nil },
				GenerateSubscriptions: func(context.Context) (subscription.List, error) { return subscription.List{{Channel: "one"}}, nil },
				Subscriber:            func(context.Context, Connection, subscription.List) error { return nil },
				Unsubscriber:          func(context.Context, Connection, subscription.List) error { return nil },
			}), "SetupNewConnection must not error")
			err := m.Connect(t.Context())
			require.ErrorIs(t, err, errDastardlyReason, "Connect must return why the connection was refused")
			assert.ErrorIs(t, err, common.ErrFatal, "a refused connection should be fatal")
			assert.NotErrorIs(t, err, errConnectionFault, "a failure to close the connection made before it should not be returned")
			assert.False(t, m.IsConnected(), "the websocket should be left disconnected")
			synctest.Wait()
			assert.Zero(t, open.Load(), "the connection made before it should be closed")
		})
	})

	t.Run("a single connection keeps why its subscriptions could not be generated", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.connector = noopConnect
		m.GenerateSubs = func(context.Context) (subscription.List, error) { return nil, errDastardlyReason }
		m.trafficTimeout, m.connectionMonitorDelay = time.Minute, time.Hour
		m.connectionMonitorRunning.Store(true) // Nothing reconnects the websocket
		m.setEnabled(true)
		t.Cleanup(func() { assert.NoError(t, m.Shutdown(), "Shutdown should not error") })
		err := m.Connect(t.Context())
		require.ErrorIs(t, err, ErrSubscriptionFailure, "Connect must return a subscription failure")
		assert.ErrorIs(t, err, errDastardlyReason, "Connect should return why it could not generate subscriptions")
		assert.True(t, m.IsConnected(), "the websocket should stay connected")
	})
}

// closeFailureConn closes the connection it wraps but reports err, as a transport can fail to release a connection
type closeFailureConn struct {
	net.Conn
	err error
}

func (c *closeFailureConn) Close() error {
	return common.AppendError(c.Conn.Close(), c.err)
}

// closeHookConn calls closing before it closes the connection it wraps
type closeHookConn struct {
	net.Conn
	closing func()
}

func (c *closeHookConn) Close() error {
	c.closing()
	return c.Conn.Close()
}

// failToClose has the connections dialer opens report err as they close, or leaves dialer alone when err is nil
func failToClose(dialer *gws.Dialer, err error) {
	if err == nil {
		return
	}
	dial := dialer.NetDialContext
	dialer.NetDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, dialErr := dial(ctx, network, addr)
		if dialErr != nil {
			return nil, dialErr
		}
		return &closeFailureConn{Conn: conn, err: err}, nil
	}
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

func TestUntrackConnection(t *testing.T) {
	t.Parallel()
	m := NewManager()
	first, second := new(websocket), new(websocket)
	conn, sibling, other := &connection{URL: "conn"}, &connection{URL: "sibling"}, &connection{URL: "other"}
	m.trackConnection(conn, first)
	m.trackConnection(sibling, first)
	m.trackConnection(other, second)
	for range 2 {
		m.untrackConnection(conn, first)
		assert.Equal(t, []Connection{sibling}, first.connections, "the setup should keep its other connection")
		assert.Equal(t, []Connection{other}, second.connections, "another setup should keep its connection")
		assert.Equal(t, map[Connection]*websocket{sibling: first, other: second}, m.connections, "the manager should track every connection but the one released")
	}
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
	t.Cleanup(func() { cleanupManagerMonitors(t, ws) })

	err := ws.SetProxyAddress(t.Context(), "garbagio")
	assert.ErrorIs(t, err, errInvalidProxyAddress, "SetProxyAddress should error correctly")

	ws.setEnabled(true)
	defaultSetup := newDefaultSetup()
	err = ws.Setup(defaultSetup) // Sets to enabled again
	require.NoError(t, err, "Setup must not error")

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

func TestGetProxyAddress(t *testing.T) {
	t.Parallel()
	const proxy = "http://127.0.0.1:1337"
	m := NewManager()
	assert.Empty(t, m.GetProxyAddress(), "GetProxyAddress should return no address before one is set")
	var reader sync.WaitGroup
	reader.Go(func() { m.GetProxyAddress() }) // Read during the change, for the race detector to check
	require.NoError(t, m.SetProxyAddress(t.Context(), proxy), "SetProxyAddress must not error")
	reader.Wait()
	assert.Equal(t, proxy, m.GetProxyAddress(), "GetProxyAddress should return the address set")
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

	testCases := []struct {
		name string
		testStruct
	}{
		{
			name: "connection with a rate limit",
			WC: connection{
				ExchangeName:     "test1",
				Verbose:          true,
				URL:              "ws" + mock.URL[len("http"):] + "/ws",
				RateLimit:        request.NewWeightedRateLimitByDuration(10 * time.Millisecond),
				ResponseMaxLimit: 7000000000,
			},
		},
		{
			name:  "no URL",
			Error: errors.New(" Error: malformed ws or wss URL"),
			WC: connection{
				ExchangeName:     "test2",
				Verbose:          true,
				URL:              "",
				ResponseMaxLimit: 7000000000,
			},
		},
		{
			name: "connection through a proxy",
			WC: connection{
				ExchangeName:     "test3",
				Verbose:          true,
				URL:              "ws" + mock.URL[len("http"):] + "/ws",
				ProxyURL:         proxyURL,
				ResponseMaxLimit: 7000000000,
			},
		},
	}
	for i := range testCases {
		// Not parallel: the mock server rejects parallel connections
		t.Run(testCases[i].name, func(t *testing.T) {
			tc := &testCases[i]
			if tc.WC.ProxyURL != "" && !useProxyTests {
				t.Skip("Proxy testing not enabled, skipping")
			}
			err := tc.WC.Dial(t.Context(), dialer, http.Header{}, nil)
			if tc.Error != nil {
				require.ErrorContains(t, err, tc.Error.Error(), "Dial must return the expected error")
				return
			}
			require.NoError(t, err, "Dial must not error")
			shutdownOnCleanup(t, &tc.WC)
		})
	}

	t.Run("sends the query and headers given", func(t *testing.T) {
		t.Parallel()
		requests := make(chan *http.Request, 1)
		server, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests <- r
			mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
		}))
		conn := &connection{URL: "ws" + server.URL[len("http"):] + "/ws"}
		require.NoError(t, conn.Dial(t.Context(), dialer, http.Header{"Caller": {"dial"}}, url.Values{"key": {"value"}}), "Dial must not error")
		shutdownOnCleanup(t, conn)
		require.Len(t, requests, 1, "Dial must send one request")
		r := <-requests
		assert.Equal(t, "/ws?key=value", r.URL.RequestURI(), "Dial should send the query given")
		assert.Equal(t, []string{"dial"}, r.Header["Caller"], "Dial should send the headers given")
	})

	t.Run("a dialer without a dial function uses the network", func(t *testing.T) {
		t.Parallel()
		server := httptest.NewServer(mockws.CurryWsMockUpgrader(t, mockws.EchoHandler))
		t.Cleanup(server.Close)
		conn := &connection{URL: "ws" + server.URL[len("http"):]}
		require.NoError(t, conn.Dial(t.Context(), new(gws.Dialer), nil, nil), "Dial must not error")
		assert.True(t, conn.IsConnected(), "the connection should be up")
		require.NoError(t, conn.Shutdown(), "Shutdown must not error")
	})

	t.Run("a dialer's NetDialContext is given the context, and preferred to its NetDial", func(t *testing.T) {
		t.Parallel()
		wsURL, dialer, _ := newConnectionCountingServer(t)
		ctx, inherits := callerContext(t)
		dial := dialer.NetDialContext
		dialer.NetDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			assert.True(t, inherits(ctx), "the network connection should be dialled under the caller's context")
			return dial(ctx, network, addr)
		}
		dialer.NetDial = func(string, string) (net.Conn, error) { return nil, errDastardlyReason }
		conn := &connection{URL: wsURL}
		require.NoError(t, conn.Dial(ctx, dialer, nil, nil), "Dial must not error")
		require.NoError(t, conn.Shutdown(), "Shutdown must not error")
	})

	for _, cancelled := range []bool{false, true} {
		t.Run("a refused network connection, its context cancelled "+strconv.FormatBool(cancelled), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				conn := &connection{URL: "ws://server.invalid"}
				err := conn.Dial(ctx, &gws.Dialer{NetDialContext: func(context.Context, string, string) (net.Conn, error) {
					if cancelled {
						cancel()
					}
					return nil, errDastardlyReason
				}}, nil, nil)
				require.ErrorIs(t, err, errDastardlyReason, "Dial must return why the network connection was refused")
				assert.False(t, conn.IsConnected(), "the connection should be down")
				synctest.Wait() // Anything left running would close a connection that was never made
			})
		})
	}

	unanswered := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	for _, tc := range []struct {
		name     string
		proxyURL string
		// netDial has the dialer set NetDial, which takes no context, in place of NetDialContext
		netDial bool
		// netDialTLS has the dialer set NetDialTLSContext, which makes the TLS handshake itself, in place of NetDialContext
		netDialTLS bool
	}{
		{name: "server"},
		{name: "server dialled without a context", netDial: true},
		{name: "server whose TLS handshake the dialer made", netDialTLS: true},
		{name: "proxy", proxyURL: "http://proxy.invalid"},
	} {
		t.Run("a cancelled context ends the wait for the answer of a "+tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				server, dialer := mockws.NewTestServer(t, unanswered)
				dial, scheme := dialer.NetDialContext, "ws"
				if tc.netDial {
					dialer = &gws.Dialer{NetDial: func(network, addr string) (net.Conn, error) { return dial(t.Context(), network, addr) }}
				}
				if tc.netDialTLS {
					dialer, scheme = &gws.Dialer{NetDialTLSContext: dial}, "wss"
				}
				conn := &connection{URL: scheme + server.URL[len("http"):], ProxyURL: tc.proxyURL}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				result := make(chan error, 1)
				go func() { result <- conn.Dial(ctx, dialer, nil, nil) }()
				synctest.Wait()
				require.Empty(t, result, "Dial must be waiting for the answer")
				started := time.Now()
				cancel()
				require.ErrorIs(t, <-result, context.Canceled, "Dial must return that its context was cancelled")
				assert.Zero(t, time.Since(started), "Dial should return as soon as its context is cancelled")
				assert.False(t, conn.IsConnected(), "the connection should be down")
			})
		})
	}

	t.Run("a context's deadline ends the wait for an answer", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			server, dialer := mockws.NewTestServer(t, unanswered)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			started := time.Now()
			err := (&connection{URL: "ws" + server.URL[len("http"):]}).Dial(ctx, dialer, nil, nil)
			assert.Equal(t, time.Second, time.Since(started), "Dial should return at its context's deadline")
			var netErr net.Error
			require.ErrorAs(t, err, &netErr, "Dial must return a timeout")
			assert.True(t, netErr.Timeout(), "Dial should return a timeout")
		})
	})

	t.Run("a context cancelled as the server answers leaves no connection", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			wsURL, dialer, open := newConnectionCountingServer(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			dial := dialer.NetDialContext
			dialer.NetDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
				netConn, err := dial(ctx, network, addr)
				return &readHookConn{Conn: netConn, read: cancel}, err
			}
			conn := &connection{URL: wsURL}
			require.ErrorIs(t, conn.Dial(ctx, dialer, nil, nil), context.Canceled, "Dial must return that its context was cancelled")
			assert.False(t, conn.IsConnected(), "the connection should be down")
			synctest.Wait()
			assert.Zero(t, open.Load(), "the network connection should be closed")
		})
	})

	t.Run("a context cancelled after the dial leaves the connection up", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			wsURL, dialer, _ := newConnectionCountingServer(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			conn := &connection{URL: wsURL}
			require.NoError(t, conn.Dial(ctx, dialer, nil, nil), "Dial must not error")
			cancel()
			synctest.Wait()
			assert.True(t, conn.IsConnected(), "the connection should stay up")
			require.NoError(t, conn.SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("echo")), "SendRawMessage must not error")
			assert.Equal(t, "echo", string(conn.ReadMessage().Raw), "the connection should be read")
			require.NoError(t, conn.Shutdown(), "Shutdown must not error")
		})
	})
}

// readHookConn calls read each time the connection it wraps has been read
type readHookConn struct {
	net.Conn
	read func()
}

func (c *readHookConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.read()
	return n, err
}

func TestSetProxyAddress(t *testing.T) { //nolint:tparallel // the cases that capture the log run one at a time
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

	const proxy = "http://127.0.0.1:1337"

	for _, tc := range []struct {
		name    string
		address string
		err     error
	}{
		{name: "an invalid address", address: "garbagio", err: errInvalidProxyAddress},
		{name: "the address already set", address: proxy, err: errSameProxyAddress},
	} {
		t.Run("connected websocket given "+tc.name, func(t *testing.T) {
			t.Parallel()
			m := NewManager()
			conn := &connection{ProxyURL: proxy}
			m.proxyAddr, m.Conn = proxy, conn
			m.setState(connectedState)
			assert.ErrorIs(t, m.SetProxyAddress(t.Context(), tc.address), tc.err, "SetProxyAddress should refuse the address")
			assert.Equal(t, proxy, m.GetProxyAddress(), "the websocket's proxy should be left alone")
			assert.Equal(t, proxy, conn.ProxyURL, "the connection's proxy should be left alone")
			assert.True(t, m.IsConnected(), "the websocket should not reconnect")
		})
	}

	for _, tc := range []struct {
		name           string
		from, to       string
		withoutPublic  bool
		withoutPrivate bool
	}{
		{name: "given a new address", from: "http://127.0.0.1:1", to: proxy},
		{name: "given no address", from: "http://127.0.0.1:1"},
		{name: "given no address again"},
		{name: "with only an authenticated connection", to: proxy, withoutPublic: true},
		{name: "with only a public connection", to: proxy, withoutPrivate: true},
	} {
		t.Run("disconnected websocket "+tc.name, func(t *testing.T) {
			t.Parallel()
			m := NewManager()
			m.proxyAddr = tc.from
			conns := make([]*connection, 5)
			for i := range conns {
				conns[i] = &connection{ProxyURL: tc.from}
			}
			m.connectionManager = []*websocket{{connections: []Connection{conns[0], conns[1]}}, {connections: []Connection{conns[2]}}}
			m.Conn, m.AuthConn = conns[3], conns[4]
			if tc.withoutPublic {
				m.Conn, conns = nil, slices.Delete(conns, 3, 4)
			}
			if tc.withoutPrivate {
				m.AuthConn, conns = nil, conns[:4]
			}
			m.setState(disconnectedState)
			require.NoError(t, m.SetProxyAddress(t.Context(), tc.to), "SetProxyAddress must not error")
			assert.Equal(t, tc.to, m.GetProxyAddress(), "the websocket's next connections should use the address")
			for _, conn := range conns {
				assert.Equal(t, tc.to, conn.ProxyURL, "each connection should use the address for its next dial")
			}
			assert.False(t, m.IsConnected(), "the websocket should stay disconnected")
		})
	}

	t.Run("waits for the websocket's lock", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.m.Lock()
		unlock := sync.OnceFunc(m.m.Unlock)
		t.Cleanup(unlock)
		result := make(chan error, 1)
		go func() { result <- m.SetProxyAddress(t.Context(), proxy) }()
		assert.Never(t, func() bool { return len(result) != 0 }, 50*time.Millisecond, 5*time.Millisecond, "SetProxyAddress should not return while another routine holds the websocket's lock")
		unlock()
		select {
		case err := <-result:
			require.NoError(t, err, "SetProxyAddress must not error")
		case <-time.After(5 * time.Second):
			require.Fail(t, "SetProxyAddress must return once the lock is free")
		}
		assert.Equal(t, proxy, m.GetProxyAddress(), "the address should be set once the lock is free")
	})

	t.Run("connected websocket given no address", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ctx, inherits := callerContext(t)
			var dials atomic.Int32
			var dial func(context.Context, Connection) error
			m, dial, _ := newOptionalTestManager(t)
			require.NoError(t, m.Connect(t.Context()), "Connect must not error")
			first := requireManagedConnection(t, m, "required")
			m.proxyAddr = proxy
			m.connectionManager[0].setup.Connector = func(ctx context.Context, conn Connection) error {
				dials.Add(1)
				assert.True(t, inherits(ctx), "the websocket should reconnect under the caller's context")
				return dial(ctx, conn)
			}
			require.NoError(t, m.SetProxyAddress(ctx, ""), "SetProxyAddress must not error")
			assert.Equal(t, int32(1), dials.Load(), "the websocket should reconnect without the proxy")
			second := requireManagedConnection(t, m, "required")
			assert.NotSame(t, first, second, "the connection made through the proxy should be replaced")
			assert.Empty(t, second.ProxyURL, "the replacement should use no proxy")
		})
	})

	for _, tc := range []struct {
		name        string
		requiredErr error
		optionalErr error
	}{
		{name: "connected websocket"},
		{name: "connected websocket whose optional connection is refused", optionalErr: errDastardlyReason},
		{name: "connected websocket whose required connection is refused", requiredErr: errDastardlyReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				answer := make(chan struct{})
				proxied := new(atomic.Bool)
				var dial func(context.Context, Connection) error
				// Each connector notes the proxy it is given and dials without it, as the server has none
				connector := func(filter string, err error) func(context.Context, Connection) error {
					return func(ctx context.Context, conn Connection) error {
						c, ok := conn.(*connection)
						if !ok {
							return common.GetTypeAssertError("*connection", conn)
						}
						if c.ProxyURL != "" {
							assert.Equalf(t, proxy, c.ProxyURL, "%s should be dialled through the proxy", filter)
							proxied.Store(true)
							if filter == "optional" {
								if err := awaitAnswer(ctx, answer); err != nil {
									return err
								}
							}
							if err != nil {
								return err
							}
						}
						conn.SetProxy("")
						return dial(ctx, conn)
					}
				}
				m, dial, _ := newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true, Connector: connector("optional", tc.optionalErr)})
				m.connectionManager[0].setup.Connector = connector("required", tc.requiredErr)
				require.NoError(t, m.Connect(t.Context()), "Connect must not error")
				require.False(t, proxied.Load(), "no connection must be dialled through a proxy before one is set")
				required := requireManagedConnection(t, m, "required")
				err := <-returnAtOnce(t, func() error { return m.SetProxyAddress(t.Context(), proxy) })
				assert.Equal(t, proxy, m.GetProxyAddress(), "the websocket should keep the address")
				assert.True(t, proxied.Load(), "the required connection should be dialled through the proxy")
				assert.False(t, required.IsConnected(), "the connections made without the proxy should be shut down")
				close(answer)
				synctest.Wait()
				if tc.requiredErr != nil {
					require.ErrorIs(t, err, tc.requiredErr, "SetProxyAddress must return why the websocket could not reconnect")
					assert.False(t, m.IsConnected(), "the websocket should be left disconnected")
					return
				}
				require.NoError(t, err, "SetProxyAddress must not error")
				assert.True(t, requireManagedConnection(t, m, "required").IsConnected(), "the websocket should reconnect")
				_, err = m.GetConnection("optional")
				if tc.optionalErr != nil {
					assert.ErrorIs(t, err, ErrNotConnected, "a refused optional connection should not be kept")
				} else {
					assert.NoError(t, err, "the optional connection should follow in the background")
				}
			})
		})
	}

	t.Run("connected websocket whose optional connection is being made", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var dials atomic.Int32
			var dial func(context.Context, Connection) error
			direct := func(ctx context.Context, conn Connection) error {
				conn.SetProxy("") // The server has none
				return dial(ctx, conn)
			}
			m, dial, _ := newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true, Connector: func(ctx context.Context, conn Connection) error {
				if dials.Add(1) == 1 {
					<-ctx.Done()
					return ctx.Err()
				}
				return direct(ctx, conn)
			}})
			m.connectionManager[0].setup.Connector = direct
			require.NoError(t, connectRequired(t, m), "connect must not error")
			var optional common.ErrorCollector
			m.m.Lock()
			m.connectOptional(t.Context(), &optional)
			m.m.Unlock()
			// The attempt has read the address without m.m by then. Unlike synctest.Wait, sleeping has the race detector check
			// that the read and the change are synchronised
			time.Sleep(time.Millisecond)
			require.NoError(t, m.SetProxyAddress(t.Context(), proxy), "SetProxyAddress must not error")
			require.NoError(t, optional.Collect(), "an attempt the change ended must not be a failure")
			synctest.Wait()
			assert.True(t, requireManagedConnection(t, m, "optional").IsConnected(), "the optional connection should be made again")
		})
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

	for _, tc := range []struct {
		name             string
		maxSubscriptions int
		optional         bool
		err              error
	}{
		{name: "negative connection limit is rejected", maxSubscriptions: -1, err: errInvalidMaxSubscriptions},
		{name: "optional connection with subscriptions is accepted", optional: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := NewManager()
			set := newDefaultSetup()
			set.UseMultiConnectionManagement = true
			require.NoError(t, m.Setup(set), "Setup must not error")
			err := m.SetupNewConnection(&ConnectionSetup{
				URL:                   "urlstring",
				MaxSubscriptions:      tc.maxSubscriptions,
				Optional:              tc.optional,
				Connector:             func(context.Context, Connection) error { return nil },
				GenerateSubscriptions: func(context.Context) (subscription.List, error) { return nil, nil },
				Subscriber:            func(context.Context, Connection, subscription.List) error { return nil },
				Unsubscriber:          func(context.Context, Connection, subscription.List) error { return nil },
				Handler:               func(context.Context, Connection, []byte) error { return nil },
			})
			require.ErrorIs(t, err, tc.err, "SetupNewConnection must return the expected error")
			if tc.err != nil {
				assert.Empty(t, m.connectionManager, "rejected setup should not be added to the connection manager")
				return
			}
			assert.Len(t, m.connectionManager, 1, "accepted setup should be added to the connection manager")
		})
	}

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

	t.Run("nil connection", func(t *testing.T) {
		t.Parallel()
		assert.NoError(t, (*connection)(nil).Shutdown(), "Shutdown should not error")
	})

	for _, dialled := range []bool{false, true} {
		t.Run("stops the connection's own routines last, dialled "+strconv.FormatBool(dialled), func(t *testing.T) {
			t.Parallel()
			var stops int
			wc := &connection{URL: wc.URL}
			wc.stopRoutines = func() {
				stops++
				if dialled {
					assert.False(t, wc.IsConnected(), "the connection should be marked down before its routines stop")
					assert.ErrorIs(t, wc.Connection.NetConn().Close(), net.ErrClosed, "the socket should be closed before the connection's routines stop")
				}
			}
			if dialled {
				require.NoError(t, wc.Dial(t.Context(), dialer, nil, nil), "Dial must not error")
			}
			require.NoError(t, wc.Shutdown(), "Shutdown must not error")
			assert.Equal(t, 1, stops, "Shutdown should stop the connection's routines")
		})
	}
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
}

func TestManagerObserveConnection(t *testing.T) {
	// Not parallel: the logger captured is process-wide
	for _, tc := range []struct {
		name   string
		holder func(*Manager) error // What the lock's holder does before it releases m.m
		lost   bool
	}{
		{name: "reports a fault lost only once it holds m.m", holder: func(*Manager) error { return nil }, lost: true},
		{name: "reports nothing for a fault after a shutdown made while it waits", holder: func(m *Manager) error { return m.shutdown() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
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

	for _, during := range []string{"dial", "login"} {
		t.Run("a slow "+during+" of an optional connection holds back neither a check nor a fault", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var attempts atomic.Int32
				answered := new(atomic.Bool)
				wait := func(ctx context.Context) error {
					attempts.Add(1)
					if answered.Load() {
						return nil
					}
					return awaitAnswer(ctx, nil)
				}
				var dial func(context.Context, Connection) error
				m, dial, _ := newOptionalTestManager(t, &ConnectionSetup{
					MessageFilter: "optional", Optional: true,
					Connector: func(ctx context.Context, conn Connection) error {
						if during == "dial" {
							if err := wait(ctx); err != nil {
								return err
							}
						}
						return dial(ctx, conn)
					},
					Authenticate: func(ctx context.Context, _ Connection) error {
						if during == "login" {
							return wait(ctx)
						}
						return nil
					},
				})
				m.SetCanUseAuthenticatedEndpoints(true)
				m.connectionMonitorRunning.Store(true) // The test observes the connection in place of the monitor
				require.NoError(t, connectRequired(t, m), "connect must not error")
				required := requireManagedConnection(t, m, "required")
				timer := time.NewTimer(0)
				observe := func() bool { return m.observeConnection(t.Context(), timer) }
				assert.False(t, <-returnAtOnce(t, observe), "a check should keep monitoring")
				require.Equal(t, int32(1), attempts.Load(), "a check must try the optional connection")

				require.NoError(t, required.Connection.NetConn().Close(), "closing the required connection's socket must not error")
				assert.True(t, <-returnAtOnce(t, func() bool { return !observe() && m.IsConnected() }), "a fault should keep monitoring, with the websocket connected again")
				replacement := requireManagedConnection(t, m, "required")
				assert.NotSame(t, required, replacement, "the lost connection should be replaced")
				assert.True(t, replacement.IsConnected(), "the replacement should be up")
				assert.ErrorIs(t, requireConnectionReport[ConnectionLost](t, m).Err, errConnectionFault, "the loss should be reported with its fault")
				assert.Equal(t, "required", requireConnectionReport[ConnectionRestored](t, m).MessageFilter, "the replacement should be reported restored")

				answered.Store(true)
				time.Sleep(24 * time.Hour) // Until the next check, past any attempt's limits
				assert.False(t, m.observeConnection(t.Context(), timer), "a check should keep monitoring")
				synctest.Wait()
				assert.True(t, requireManagedConnection(t, m, "optional").IsConnected(), "a later check should establish the optional connection")
				assert.Same(t, replacement, requireManagedConnection(t, m, "required"), "the required connection should be left up")
			})
		})
	}

	for _, tc := range []struct {
		name string
		// state is the websocket's before the check or error, and connected has it connected first instead
		state     uint32
		connected bool
		disabled  bool
		err       error
		exit      bool
		// up has the websocket connected afterwards, and connecting has it left alone as it was
		up         bool
		connecting bool
		// triesOptional has the optional connection, whose server never answers, tried in the background
		triesOptional bool
		relayed       []any
	}{
		{name: "a check of a disconnected websocket connects it", state: disconnectedState, up: true, triesOptional: true},
		{name: "a check of a connected websocket leaves it up", connected: true, up: true, triesOptional: true},
		{name: "a check of a connecting websocket leaves it alone", state: connectingState, connecting: true},
		{name: "a check of a disabled websocket shuts it down and ends the monitor", connected: true, disabled: true, exit: true},
		{name: "a check of a disabled websocket already down ends the monitor", state: disconnectedState, disabled: true, exit: true},
		{name: "a fault connects a disconnected websocket", state: disconnectedState, err: errConnectionFault, up: true, triesOptional: true},
		{name: "a fault of a connecting websocket connects it again", state: connectingState, err: errConnectionFault, up: true, triesOptional: true},
		{name: "a fault leaves a disabled websocket down", state: disconnectedState, disabled: true, err: errConnectionFault},
		{name: "an error that is no fault leaves a connecting websocket alone", state: connectingState, err: errDastardlyReason, connecting: true, relayed: []any{errDastardlyReason}},
		{name: "an error that is no fault is relayed", connected: true, err: errDastardlyReason, up: true, relayed: []any{errDastardlyReason}},
		{name: "an error that is no fault is relayed for a disabled websocket", connected: true, disabled: true, err: errDastardlyReason, up: true, relayed: []any{errDastardlyReason}},
		{name: "an error that is no fault connects a disconnected websocket", state: disconnectedState, err: errDastardlyReason, up: true, triesOptional: true, relayed: []any{errDastardlyReason}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logged := logtest.CaptureText(t, "")
			synctest.Test(t, func(t *testing.T) {
				ctx, inherits := callerContext(t)
				var attempts atomic.Int32
				m, dial, _ := newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true, Connector: func(ctx context.Context, _ Connection) error {
					attempts.Add(1)
					assert.True(t, fromCaller(ctx), "the optional connection's context should come from the monitor's")
					return awaitAnswer(ctx, nil)
				}})
				m.connectionMonitorRunning.Store(true) // The test observes the connection in place of the monitor
				var first *connection
				if tc.connected {
					require.NoError(t, connectRequired(t, m), "connect must not error")
					first = requireManagedConnection(t, m, "required")
				} else {
					m.setState(tc.state)
				}
				m.connectionManager[0].setup.Connector = func(ctx context.Context, conn Connection) error {
					assert.True(t, inherits(ctx), "the websocket should reconnect under the monitor's context")
					return dial(ctx, conn)
				}
				m.setEnabled(!tc.disabled)
				timer := time.NewTimer(0)
				if tc.err != nil {
					timer.Reset(time.Hour)
					m.ReadMessageErrors <- tc.err
				}
				ctx = request.WithHeaders(ctx, http.Header{"Caller": {"monitor"}})
				started := time.Now()
				assert.Equal(t, tc.exit, <-returnAtOnce(t, func() bool {
					exit := m.observeConnection(ctx, timer)
					assert.Equal(t, tc.up, m.IsConnected(), "the websocket should be left as expected when observeConnection returns")
					return exit
				}), "observeConnection should report whether the monitor ends")
				var wantAttempts int32
				if tc.triesOptional {
					wantAttempts = 1
				}
				assert.Equal(t, wantAttempts, attempts.Load(), "the optional connection should be tried once with the websocket connected, and not without")
				assert.Equal(t, !tc.exit, m.connectionMonitorRunning.Load(), "the monitor should be marked stopped once it ends")
				assert.Equal(t, tc.connecting, m.IsConnecting(), "only a websocket left alone should still be connecting")
				for _, line := range logged() {
					assert.NotEqual(t, "[ERROR]", line.Header, "nothing should fail")
				}
				var relayed []any
				for len(m.DataHandler.C) != 0 {
					payload := <-m.DataHandler.C
					assert.Equal(t, common.FreezeContext(ctx), payload.Ctx, "an error should be relayed under the monitor's context")
					relayed = append(relayed, payload.Data)
				}
				assert.Equal(t, tc.relayed, relayed, "only an error that is no fault should be relayed")
				if tc.connected && tc.up {
					assert.Same(t, first, requireManagedConnection(t, m, "required"), "the connection should be left up")
				}
				if tc.exit {
					assert.False(t, timer.Stop(), "no check should be due once the monitor ends")
				} else {
					due := m.connectionMonitorDelay
					if tc.err != nil {
						due = time.Hour
					}
					select {
					case at := <-timer.C:
						assert.Equal(t, due, at.Sub(started), "the next check should be due the monitor's delay after a check, and an error should leave it due when it was")
					case <-time.After(2 * m.connectionMonitorDelay):
						assert.Fail(t, "another check should be due")
					}
				}
				if !tc.up {
					m.setState(disconnectedState) // Nothing is connected, so there is nothing for the cleanup to shut down
				}
			})
		})
	}

	t.Run("an error that is no fault without room to relay it is logged", func(t *testing.T) {
		logged := logtest.CaptureText(t, t.Name())
		m := NewManager()
		m.exchangeName = t.Name()
		for m.DataHandler.Send(t.Context(), "earlier") == nil { //nolint:revive // each call takes up room
		}
		errFull := m.DataHandler.Send(t.Context(), errDastardlyReason)
		require.Error(t, errFull, "Send must error for a full relay")
		m.ReadMessageErrors <- errDastardlyReason
		assert.False(t, m.observeConnection(t.Context(), time.NewTimer(time.Hour)), "the monitor should carry on")
		assert.Equal(t, []logtest.Line{{Header: "[ERROR]", SubLogger: "WEBSOCKET", Message: t.Name() + " websocket: connectionMonitor data handler err: " + errFull.Error()}}, logged(), "an error that cannot be relayed should be logged")
	})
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

	t.Run("a connection still being made is not found until it is", func(t *testing.T) {
		t.Parallel()
		m, _, first, _ := newReportingManager(t)
		m.setState(connectedState)
		first.optionalAttempt = new(optionalAttempt)
		_, err := m.GetConnection("first")
		require.ErrorIs(t, err, ErrNotConnected, "GetConnection must not find a connection that may not be logged in and subscribed yet")
		first.optionalAttempt = nil
		conn, err := m.GetConnection("first")
		require.NoError(t, err, "GetConnection must not error once the connection is made")
		assert.Same(t, first.connections[0], conn, "GetConnection should find the connection once it is made")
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
	t.Run("every connection is closed and its failure to close returned", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.useMultiConnectionManagement = true
		m.setState(connectedState)
		dial := func(name string) (*connection, error) {
			wsURL, dialer, open := newConnectionCountingServer(t)
			closeErr := errors.New(name + " failed to close")
			failToClose(dialer, closeErr)
			conn := m.createConnectionFromSetup(&ConnectionSetup{URL: wsURL})
			require.NoErrorf(t, conn.Dial(t.Context(), dialer, nil, nil), "Dial must not error for the %s connection", name)
			require.NoErrorf(t, conn.Subscriptions().Add(&subscription.Subscription{Channel: name}), "Add must not error for the %s connection", name)
			t.Cleanup(func() {
				_ = conn.Shutdown() // Shut down again on the passing path, where closing the socket a second time errors
				assert.Eventuallyf(t, func() bool { return open.Load() == 0 }, 5*time.Second, 10*time.Millisecond, "the %s connection should close", name)
			})
			return conn, closeErr
		}
		conns, closeErrs := make([]*connection, 5), make([]error, 5)
		for i, name := range []string{"first", "second", "later", "public", "private"} {
			conns[i], closeErrs[i] = dial(name)
		}
		setup := func(conns ...Connection) *websocket {
			ws := &websocket{setup: new(ConnectionSetup), subscriptions: subscription.NewStore()}
			for _, conn := range conns {
				m.trackConnection(conn, ws)
			}
			require.NoError(t, ws.subscriptions.Add(&subscription.Subscription{Channel: "managed"}), "Add must not error for the setup")
			return ws
		}
		m.connectionManager = []*websocket{setup(conns[0], conns[1]), setup(conns[2])}
		m.Conn, m.AuthConn = conns[3], conns[4]
		require.NoError(t, m.subscriptions.Add(&subscription.Subscription{Channel: "public"}), "Add must not error")
		m.ReadMessageErrors <- errConnectionFault
		shutdown := m.ShutdownC

		m.m.Lock()
		nonFatal, err := m.teardown()
		m.m.Unlock()
		require.NoError(t, err, "teardown must not error")
		for i, conn := range conns {
			assert.False(t, conn.IsConnected(), "every connection should be shut down")
			assert.ErrorIs(t, nonFatal, closeErrs[i], "every failure to close a connection should be returned as one that is not fatal")
		}
		for _, conn := range conns[:3] {
			assert.Zero(t, conn.Subscriptions().Len(), "every managed connection's subscriptions should be cleared")
		}
		for _, ws := range m.connectionManager {
			assert.Empty(t, ws.connections, "no setup should track a connection")
			assert.Zero(t, ws.subscriptions.Len(), "no setup should hold a subscription")
		}
		assert.Empty(t, m.connections, "the manager should track no connection")
		assert.Zero(t, m.subscriptions.Len(), "the websocket should hold no subscription")
		assert.False(t, m.IsConnected(), "the websocket should be disconnected")
		assert.Empty(t, m.ReadMessageErrors, "a fault of a connection shut down should be dropped")
		select {
		case <-shutdown:
		default:
			assert.Fail(t, "the websocket's routines should be stopped")
		}
		select {
		case <-m.ShutdownC:
			assert.Fail(t, "the next connections' routines should run")
		default:
		}
		for _, conn := range conns[3:] {
			assert.Equal(t, m.ShutdownC, conn.shutdown, "a connection dialled again should stop with the websocket's next routines")
		}
	})

	t.Run("attempts at optional connections are ended", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, _, open := newOptionalTestManager(t, &ConnectionSetup{MessageFilter: "optional", Optional: true, GenerateSubscriptions: generate("one"), Subscriber: func(ctx context.Context, _ Connection, _ subscription.List) error {
				return awaitAnswer(ctx, nil)
			}})
			require.NoError(t, connectRequired(t, m), "connect must not error")
			result := make(chan error, 1)
			go func() { result <- tryOptional(t, m) }()
			synctest.Wait()
			ws := m.connectionManager[1]
			require.NotNil(t, ws.optionalAttempt, "the setup must have an attempt under way")
			missing := slices.Clone(ws.missing)
			require.Len(t, missing, 1, "the setup's stream must be missing")
			m.m.Lock()
			nonFatal, err := m.teardown()
			assert.Nil(t, ws.optionalAttempt, "teardown should leave no attempt under way")
			assert.Empty(t, ws.connections, "teardown should release the connection the attempt made")
			m.m.Unlock()
			require.NoError(t, err, "teardown must not error")
			assert.NoError(t, nonFatal, "an attempt ended should leave no connection that fails to close")
			assert.Equal(t, missing, ws.missing, "the setup's stream should still be missing, for a reconnection that does not try it yet")
			require.NoError(t, <-result, "an attempt teardown ended must not be a failure")
			synctest.Wait()
			assert.Zero(t, open.Load(), "every connection should be closed")
		})
	})
	t.Run("waits for the websocket's routines", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m := NewManager()
			running, torn := make(chan struct{}), make(chan struct{})
			m.Wg.Go(func() { <-running })
			go func() {
				defer close(torn)
				m.m.Lock()
				defer m.m.Unlock()
				_, err := m.teardown()
				assert.NoError(t, err, "teardown should not error")
			}()
			synctest.Wait()
			assert.False(t, hasReturned(torn), "teardown should wait for a routine still running")
			close(running)
			synctest.Wait()
			assert.True(t, hasReturned(torn), "teardown should return once no routine is running")
		})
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
	t.Cleanup(func() { resp.Body.Close() })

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
	t.Cleanup(func() { respAuth.Body.Close() })

	gwsConnUnAuth, respUnAuth, err := dialer.DialContext(t.Context(), wsURL, nil)
	require.NoError(t, err, "DialContext must not error")
	t.Cleanup(func() { respUnAuth.Body.Close() })

	m.connectionManager = nil
	authConn := &connection{Connection: gwsConnAuth, shutdown: m.ShutdownC}
	m.AuthConn = authConn
	unauthConn := &connection{Connection: gwsConnUnAuth, shutdown: m.ShutdownC}
	m.Conn = unauthConn

	m.setState(connectedState)
	require.NoError(t, m.Shutdown(), "Shutdown must not error with good connections")

	require.Equal(t, m.ShutdownC, authConn.shutdown, "shutdown channels must be the same after original shutdown channel is closed")
	require.Equal(t, m.ShutdownC, unauthConn.shutdown, "shutdown channels must be the same after original shutdown channel is closed")

	t.Run("a refused optional connection is tried at once when the websocket next connects", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, dials := newRefusedOptionalTestManager(t)
			for i := range int32(2) {
				require.ErrorIs(t, m.Connect(t.Context()), errDastardlyReason, "Connect must return why the optional connection was refused")
				require.Equal(t, i+1, dials.Load(), "Connect must try the optional connection")
				require.NoError(t, m.Shutdown(), "Shutdown must not error")
			}
		})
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
