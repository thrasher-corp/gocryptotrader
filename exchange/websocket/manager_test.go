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
	"net/url"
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

	t.Run("reports a setup without a message filter", func(t *testing.T) {
		t.Parallel()
		m, _, first, _ := newReportingManager(t)
		first.setup.MessageFilter = nil
		m.reportSetupLost(t.Context(), first, errDastardlyReason)
		exp := []any{ConnectionLost{URL: "wss://first", Subscriptions: first.subscriptions.List(), Err: errDastardlyReason}}
		assert.Equal(t, exp, drainReports(m), "a setup without a message filter should be reported lost")
	})

	t.Run("reports the setup's URL rather than one its connection dialled, leaving its connections as they are", func(t *testing.T) {
		t.Parallel()
		m, _, first, _ := newReportingManager(t)
		// A setup's URL can hold a query of its own, and a connector can dial another URL, which can hold a token
		first.setup.URL = "wss://first?feed=first"
		conn := &connection{URL: "wss://dialled?token=placeholder", subscriptions: subscription.NewStore()}
		require.NoError(t, conn.subscriptions.Add(&subscription.Subscription{Channel: "first"}), "Add must not error")
		first.connections = []Connection{conn}
		m.reportSetupLost(t.Context(), first, errDastardlyReason)
		exp := []any{ConnectionLost{URL: "wss://first?feed=first", MessageFilter: "first", Subscriptions: first.subscriptions.List(), Err: errDastardlyReason}}
		assert.Equal(t, exp, drainReports(m), "the loss should name the setup's URL as the setup holds it")
		assert.Equal(t, []Connection{conn}, first.connections, "reportSetupLost should leave the setup its connections")
		assert.Equal(t, 1, conn.Subscriptions().Len(), "reportSetupLost should leave the connection its subscriptions")
	})

	t.Run("relays the loss with its caller's context values", func(t *testing.T) {
		t.Parallel()
		m, _, first, _ := newReportingManager(t)
		m.reportSetupLost(context.WithValue(t.Context(), subscribeToSetupCallerKey, "caller"), first, errDastardlyReason)
		require.Len(t, m.DataHandler.C, 1, "the loss must be relayed")
		payload := <-m.DataHandler.C
		assert.Equal(t, "caller", payload.Ctx[subscribeToSetupCallerKey], "the loss should be relayed with its caller's context values")
	})

	t.Run("reports the loss though its caller's context has ended", func(t *testing.T) {
		t.Parallel()
		m, _, first, _ := newReportingManager(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		m.reportSetupLost(ctx, first, errDastardlyReason)
		exp := []any{ConnectionLost{URL: "wss://first", MessageFilter: "first", Subscriptions: first.subscriptions.List(), Err: errDastardlyReason}}
		assert.Equal(t, exp, drainReports(m), "a loss should be reported though its caller's context has ended")
	})

	t.Run("marks a setup lost though the relay is full", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, _, first, _ := newReportingManager(t)
			m.DataHandler = stream.NewRelay(1)
			require.NoError(t, m.DataHandler.Send(t.Context(), "full"), "Send must fill the relay")
			m.reportSetupLost(t.Context(), first, errDastardlyReason)
			assert.Equal(t, []any{"full"}, drainReports(m), "a loss the relay cannot take should be dropped")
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
			time.Sleep(10 * time.Second)
			m.reportSetupLost(t.Context(), first, ErrNotConnected)
			require.Empty(t, drainReports(m), "a setup down already must not be reported lost again")
			time.Sleep(20 * time.Second)
			m.reportConnectionsRestored(t.Context())
			exp := []any{ConnectionRestored{URL: "wss://first", MessageFilter: "first", Subscriptions: first.subscriptions.List(), Downtime: 30 * time.Second}}
			assert.Equal(t, exp, drainReports(m), "the restore should be timed from the setup's first loss")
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
	ws.setup.SubscriptionsNotRequired = true
	dialled := dials.Load()
	err = mgr.createConnectAndSubscribe(t.Context(), ws, subs)
	require.ErrorIs(t, err, common.ErrFatal, "subscriptions not required must error when subscriptions are provided")
	require.ErrorIs(t, err, ErrSubscriptionFailure, "subscriptions not required must error when subscriptions are provided")
	assert.Equal(t, dialled, dials.Load(), "subscriptions not required should be refused before dialling")
	assert.Empty(t, ws.connections, "subscriptions not required should leave no connection tracked by websocket")
	assert.Empty(t, mgr.connections, "subscriptions not required should leave no connection tracked by manager")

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

	t.Run("connects an authenticated only setup only while authenticated endpoints can be used", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name                                                          string
			optional, failed, pending, hookless, requiring, authenticated bool
		}{
			{name: "required setup without authentication"},
			{name: "required setup with authentication", authenticated: true},
			{name: "optional setup without authentication", optional: true},
			{name: "optional setup with authentication", optional: true, authenticated: true},
			{name: "failed optional setup without authentication", optional: true, failed: true},
			{name: "failed optional setup with authentication", optional: true, failed: true, authenticated: true},
			{name: "failed optional setup with a pending retry without authentication", optional: true, failed: true, pending: true},
			{name: "failed optional setup with a pending retry with authentication", optional: true, failed: true, pending: true, authenticated: true},
			{name: "failed optional setup requiring authentication too without authentication", optional: true, failed: true, requiring: true},
			{name: "required setup without an authenticate hook without authentication", hookless: true},
			{name: "required setup without an authenticate hook with authentication", hookless: true, authenticated: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				a := newAuthenticatedOnlyManager(t, authenticatedOnlyOptions{optional: tc.optional, hookless: tc.hookless, requiring: tc.requiring})
				var retryAt time.Time
				var failures int
				if tc.failed {
					retryAt, failures = a.failPrivate(t, 2), 2
					require.NoError(t, a.m.Shutdown(), "Shutdown must not error")
				}
				if tc.pending {
					retryAt = retryLater(a.m, a.private)
				}
				dials, generations := a.dials.Load(), a.generations.Load()
				a.m.SetCanUseAuthenticatedEndpoints(tc.authenticated)
				require.NoError(t, a.m.Connect(t.Context()), "Connect must not error")
				require.Len(t, a.m.snapshotManagedConnections(a.public), 1, "Connect must connect the public setup after the private one")
				if !tc.authenticated || tc.pending {
					assert.Equal(t, dials, a.dials.Load(), "Connect should not dial an authenticated only setup without authentication or before its retry is due")
					assert.Equal(t, generations, a.generations.Load(), "Connect should not generate an authenticated only setup's subscriptions without authentication or before its retry is due")
					assert.Empty(t, a.m.snapshotManagedConnections(a.private), "Connect should leave an authenticated only setup without connections")
					assert.Zero(t, a.private.subscriptions.Len(), "Connect should not subscribe an authenticated only setup without authentication or before its retry is due")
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

	t.Run("clears the failures of an optional setup that only requires authentication while it skips it", func(t *testing.T) {
		t.Parallel()
		a := newAuthenticatedOnlyManager(t, authenticatedOnlyOptions{optional: true, requiring: true})
		a.private.setup.AuthenticatedOnly = false
		a.failPrivate(t, 1)
		require.NoError(t, a.m.Shutdown(), "Shutdown must not error")
		a.m.SetCanUseAuthenticatedEndpoints(false)
		require.NoError(t, a.m.Connect(t.Context()), "Connect must not error")
		assert.Equal(t, int32(1), a.dials.Load(), "Connect should not dial a setup requiring authentication without it")
		assert.Zero(t, a.private.retryFailures, "Connect should clear the failures of a setup requiring authentication, as a retry does")
		assert.Zero(t, a.private.retryAt, "Connect should clear the retry of a setup requiring authentication, as a retry does")
	})

	t.Run("connects an optional setup whose retry time is reached", func(t *testing.T) {
		t.Parallel()
		// The bubble's clock stands still, so the retry time is still the current time when it is checked
		synctest.Test(t, func(t *testing.T) {
			a := newAuthenticatedOnlyManager(t, authenticatedOnlyOptions{optional: true})
			a.failPrivate(t, 1)
			require.NoError(t, a.m.Shutdown(), "Shutdown must not error")
			a.private.retryAt = time.Now()
			require.NoError(t, a.m.Connect(t.Context()), "Connect must not error")
			assert.Equal(t, int32(2), a.dials.Load(), "Connect should dial an optional setup once its retry time is reached")
		})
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
		require.NoError(t, a.m.FlushChannels(t.Context()), "FlushChannels must not error")
		assert.Equal(t, int32(1), a.dials.Load(), "FlushChannels should not redial a lost authenticated only setup without authentication")
		assert.ErrorIs(t, a.m.SubscribeToSetup(t.Context(), "private", subscription.List{{Channel: "runtime"}}), errSetupNeedsAuthentication, "SubscribeToSetup should refuse a lost authenticated only setup without authentication")
		assert.Empty(t, restoredFilters(t, a.m), "a lost authenticated only setup should not be reported restored without authentication")
		a.m.SetCanUseAuthenticatedEndpoints(true)
		require.NoError(t, a.m.FlushChannels(t.Context()), "FlushChannels must not error")
		assert.Equal(t, int32(2), a.dials.Load(), "FlushChannels should redial a lost authenticated only setup with authentication")
		assert.Equal(t, int32(2), a.authentications.Load(), "FlushChannels should authenticate the redialled setup's connection")
		assert.Equal(t, []any{"private"}, restoredFilters(t, a.m), "FlushChannels should report the authenticated only setup restored once it reconnects")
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

	t.Run("dialled connection no longer connected", func(t *testing.T) {
		t.Parallel()
		ws, openConnections := newWebsocket(t, func(ctx context.Context, conn Connection, dialer *gws.Dialer) error {
			require.NoError(t, conn.Dial(ctx, dialer, nil, nil), "Dial must not error")
			c, ok := conn.(*connection)
			require.True(t, ok, "connection must be a *connection")
			c.setConnectedStatus(false) // As if a read error was seen before the connector returned
			return nil
		})
		var disconnected []Connection
		ws.setup.OnDisconnect = func(_ context.Context, conn Connection) { disconnected = append(disconnected, conn) }

		err := NewManager().createConnectAndSubscribe(t.Context(), ws, nil)
		assert.Len(t, disconnected, 1, "createConnectAndSubscribe should call the disconnect hook of a connection its connector dialled when no reader will start")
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
	assert.ErrorContains(t, err, "invalid URI for request", "SetProxyAddress should error correctly")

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
		name                                                                string
		authenticatedOnly, hooked, authenticated, requiring, marked, usable bool
	}{
		{name: "setup without authentication", usable: true},
		{name: "setup with authentication", authenticated: true, usable: true},
		{name: "setup with an authenticate hook without authentication", hooked: true, usable: true},
		{name: "setup with an authenticate hook with authentication", hooked: true, authenticated: true, usable: true},
		{name: "authenticated only setup without authentication", authenticatedOnly: true},
		{name: "authenticated only setup with authentication", authenticatedOnly: true, authenticated: true, usable: true},
		{name: "authenticated only setup with an authenticate hook without authentication", authenticatedOnly: true, hooked: true},
		{name: "authenticated only setup with an authenticate hook with authentication", authenticatedOnly: true, hooked: true, authenticated: true, usable: true},
		{name: "authenticated only setup requiring authentication too without authentication", authenticatedOnly: true, requiring: true},
		{name: "setup requiring authentication without authentication", requiring: true, usable: true},
		{name: "setup marked authenticated for a single connection without authentication", marked: true, usable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := NewManager()
			m.SetCanUseAuthenticatedEndpoints(tc.authenticated)
			setup := &ConnectionSetup{AuthenticatedOnly: tc.authenticatedOnly, RequiresAuthentication: tc.requiring, Authenticated: tc.marked}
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

// readerTestConnection returns its responses in order and then an empty response, which stops the reader
type readerTestConnection struct {
	Connection
	url       string
	responses []Response
}

func (c *readerTestConnection) ReadMessage() Response {
	if len(c.responses) == 0 {
		return Response{}
	}
	resp := c.responses[0]
	c.responses = c.responses[1:]
	return resp
}

func (c *readerTestConnection) GetURL() string {
	return c.url
}

func TestReaderRedactsQuery(t *testing.T) {
	// Not parallel: captureLogs changes process-wide log settings
	logged := captureLogs(t)
	m := &Manager{DataHandler: stream.NewRelay(1)}
	conn := &readerTestConnection{
		url:       "wss://websocketconnection.place/ws?token=secret-token",
		responses: []Response{{Raw: []byte("relayed")}, {Raw: []byte("logged")}},
	}
	m.Wg.Add(1)
	m.Reader(t.Context(), conn, func(context.Context, Connection, []byte) error { return errDastardlyReason })

	require.Len(t, m.DataHandler.C, 1, "Reader must relay the first handler error")
	payload := <-m.DataHandler.C
	err, ok := payload.Data.(error)
	require.True(t, ok, "Reader must relay an error")
	require.ErrorIs(t, err, errDastardlyReason, "Reader must relay the handler error")
	assert.ErrorContains(t, err, "connection URL:[wss://websocketconnection.place/ws]", "Reader should name the connection's URL")
	assert.NotContains(t, err.Error(), "secret-token", "Reader should leave the query out of its error")
	assert.Contains(t, logged(), "connection URL:[wss://websocketconnection.place/ws]", "Reader should log the error it cannot relay")
	assert.NotContains(t, logged(), "secret-token", "Reader should leave the query out of its log")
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

func TestSetWebsocketURL(t *testing.T) {
	// Not parallel: captureLogs changes process-wide log settings
	logged := captureLogs(t)
	const baseURL = "wss://websocketconnection.place/ws"
	const u = baseURL + "?listenKey=secret-key"

	multi := NewManager()
	multi.useMultiConnectionManagement = true
	assert.ErrorIs(t, multi.SetWebsocketURL(u, false, false), errCannotChangeConnectionURL, "SetWebsocketURL should error for multi-connection management")

	m := NewManager()
	m.verbose = true
	m.Conn = &connection{}
	m.AuthConn = &connection{}
	require.NoError(t, m.SetWebsocketURL(u, true, false), "SetWebsocketURL must not error")
	assert.Equal(t, u, m.runningURLAuth, "SetWebsocketURL should keep the query for dialling")
	assert.Equal(t, u, m.AuthConn.GetURL(), "SetWebsocketURL should give the authenticated connection the full URL")
	m.setState(connectedState)
	require.NoError(t, m.SetWebsocketURL(u, false, true), "SetWebsocketURL must not error when flushing the connection")
	assert.Equal(t, u, m.runningURL, "SetWebsocketURL should keep the query for dialling")
	assert.Equal(t, u, m.Conn.GetURL(), "SetWebsocketURL should give the connection the full URL")

	for _, line := range []string{
		"setting authenticated websocket URL: " + baseURL + "\n",
		"setting unauthenticated websocket URL: " + baseURL + "\n",
		"flushing websocket connection to " + baseURL + "\n",
	} {
		assert.Containsf(t, logged(), line, "SetWebsocketURL should log %q", line)
	}
	assert.NotContains(t, logged(), "secret-key", "SetWebsocketURL should leave the query out of its log")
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

	err = checkWebsocketURL("http://www.google.com?key=secret-key")
	require.ErrorIs(t, err, errInvalidWebsocketURL, "checkWebsocketURL must error on wrong proto")
	assert.NotContains(t, err.Error(), "secret-key", "checkWebsocketURL should leave the query out of its error")

	err = checkWebsocketURL("ws://bad host?key=secret-key")
	var urlErr *url.Error
	require.ErrorAs(t, err, &urlErr, "checkWebsocketURL must return the error parsing a malformed URL")
	assert.Equal(t, "ws://bad host", urlErr.URL, "checkWebsocketURL should leave the query out of the parse error's URL")
	assert.NotContains(t, err.Error(), "secret-key", "checkWebsocketURL should leave the query out of a parse error")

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

func TestRemoveURLErrorQueryString(t *testing.T) {
	t.Parallel()
	urlErr := &url.Error{Op: "parse", URL: "ws://websocketconnection.place/ws?token=secret-token", Err: errDastardlyReason}
	removeURLErrorQueryString(urlErr)
	assert.Equal(t, "ws://websocketconnection.place/ws", urlErr.URL, "removeURLErrorQueryString should remove the query from the URL")
	urlErr = &url.Error{Op: "dial", URL: "wss://websocketconnection.place/ws?token=secret-token", Err: errDastardlyReason}
	removeURLErrorQueryString(fmt.Errorf("%w: %w", errDastardlyReason, urlErr))
	assert.Equal(t, "wss://websocketconnection.place/ws", urlErr.URL, "removeURLErrorQueryString should remove the query from the URL of a URL error the error wraps")

	assert.NotPanics(t, func() { removeURLErrorQueryString(nil) }, "removeURLErrorQueryString should accept a nil error")
	var typedNil *url.Error
	assert.NotPanics(t, func() { removeURLErrorQueryString(typedNil) }, "removeURLErrorQueryString should accept a typed-nil *url.Error")
	assert.NotPanics(t, func() { removeURLErrorQueryString(errDastardlyReason) }, "removeURLErrorQueryString should ignore other errors")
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
					URL:           wsURL,
					MessageFilter: filter,
					Optional:      filter == "optional",
					Connector:     dial,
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
			require.Len(t, optionalConnections, 1, "Connect must connect the optional setup")
			require.NoError(t, optionalConnections[0].SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("drop")), "SendRawMessage must not error")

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
	// A traffic check finding a silent connection would shut the manager down under a stalled test
	setup.ExchangeConfig.WebsocketTrafficTimeout = time.Hour
	require.NoError(t, m.Setup(setup), "Setup must not error")
	for _, s := range setups {
		require.NoError(t, m.SetupNewConnection(s), "SetupNewConnection must not error")
	}
	return m
}

// lifecycleWithin returns what call returns, and false once call has not returned within five seconds: a call that
// retires connections waits for their readers while holding the manager's lock, so a reader that never reports it has
// stopped would otherwise block the test until go test's timeout. Call reads whatever the test checks before it returns,
// so the bound gives the manager's goroutines no extra time to change it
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

	m.m.Lock()
	optional.retryAt = time.Now().Add(-time.Second)
	m.m.Unlock()
	m.retryOptionalSetups(t.Context())
	assert.Equal(t, int32(2), accountDials.Load(), "retryOptionalSetups should dial a due optional setup")
	assert.Equal(t, 2, optional.retryFailures, "retryOptionalSetups should count a further failure")
	assert.WithinDuration(t, time.Now().Add(time.Hour), optional.retryAt, time.Minute, "retryOptionalSetups should schedule the next retry")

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
	m.trafficTimeout = time.Minute // A reconnection would also connect the optional setup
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
	fault := func(conn Connection) error {
		return &connectionFaultError{connection: conn, err: fmt.Errorf("%w: %w", errDastardlyReason, errConnectionFault)}
	}

	m.ReadMessageErrors <- fault(accountConnections[0])
	assert.False(t, m.observeConnection(t.Context(), timer), "observeConnection should keep monitoring")
	assert.Empty(t, m.snapshotManagedConnections(optional), "observeConnection should retire the lost connection of an optional setup")
	assert.Equal(t, 1, optional.retryFailures, "observeConnection should retry an optional setup that lost its connection")
	assert.True(t, m.IsConnected(), "observeConnection should leave the manager connected when an optional connection is lost")
	assert.Equal(t, publicConnections, m.snapshotManagedConnections(public), "observeConnection should leave the other setups' connections up")

	m.ReadMessageErrors <- fault(accountConnections[0])
	assert.False(t, m.observeConnection(t.Context(), timer), "observeConnection should keep monitoring")
	assert.Equal(t, 1, optional.retryFailures, "observeConnection should ignore the fault of a connection already retired")
	assert.Equal(t, publicConnections, m.snapshotManagedConnections(public), "observeConnection should not reconnect for a connection already retired")

	m.ReadMessageErrors <- fault(publicConnections[0])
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
	m.trafficTimeout = time.Minute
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
	// An immediate hook shows the connection unregistered once Connect returns, and a slow one that Connect waits for it
	for _, hookDelay := range []time.Duration{0, 20 * time.Millisecond} {
		t.Run(hookDelay.String(), func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleTestServer(t)
			disconnected := make(chan Connection, 1)
			var m *Manager
			account := lifecycleTestSetup(&m, wsURL, "account", dial, func(context.Context) (subscription.List, error) {
				return subscription.List{{Channel: "account"}}, nil
			})
			account.Optional = true
			account.Authenticate = func(context.Context, Connection) error { return errDastardlyReason }
			account.OnDisconnect = func(_ context.Context, conn Connection) {
				time.Sleep(hookDelay)
				disconnected <- conn
			}
			m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", dial, func(context.Context) (subscription.List, error) {
				return subscription.List{{Channel: "public"}}, nil
			}), account)
			m.SetCanUseAuthenticatedEndpoints(true)

			type connected struct {
				err          error
				account      []Connection
				disconnected bool
				registered   int
			}
			got, ok := lifecycleWithin(t, func() connected {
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
			require.True(t, ok, "Connect must return within five seconds")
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
	first := lifecycleTestSetup(&m, wsURL, "first", dial, func(context.Context) (subscription.List, error) {
		return subscription.List{{Channel: "first"}}, nil
	})
	first.OnDisconnect = func(context.Context, Connection) {
		time.Sleep(20 * time.Millisecond) // A reader still handling its connection's end when the connect fails
		disconnected.Add(1)
	}
	m = newLifecycleTestManager(t, first, lifecycleTestSetup(&m, wsURL, "second", func(context.Context, Connection) error {
		return errDastardlyReason
	}, func(context.Context) (subscription.List, error) {
		return subscription.List{{Channel: "second"}}, nil
	}))

	type connected struct {
		err          error
		connected    bool
		connections  []Connection
		disconnected int32
		renewed      bool
	}
	got, ok := lifecycleWithin(t, func() connected {
		err := m.Connect(t.Context())
		got := connected{err: err, connected: m.IsConnected(), connections: m.snapshotManagedConnections(m.connectionManager[0]), disconnected: disconnected.Load(), renewed: true}
		select {
		case <-m.ShutdownC:
			got.renewed = false
		default:
		}
		return got
	})
	require.True(t, ok, "Connect must return within five seconds")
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
	setup := lifecycleTestSetup(&m, wsURL, "only", dial, func(context.Context) (subscription.List, error) {
		return subscription.List{{Channel: "only"}}, nil
	})
	setup.OnDisconnect = func(_ context.Context, conn Connection) { disconnected <- conn }
	m = newLifecycleTestManager(t, setup)
	shutdown := func() {
		t.Helper()
		err, ok := lifecycleWithin(t, m.Shutdown)
		require.True(t, ok, "Shutdown must return within five seconds")
		require.NoError(t, err, "Shutdown must not error")
	}

	require.NoError(t, m.Connect(t.Context()), "Connect must not error")
	connections := m.snapshotManagedConnections(m.connectionManager[0])
	require.Len(t, connections, 1, "Connect must make one connection")
	require.NoError(t, connections[0].Shutdown(), "Shutdown must not error")
	select {
	case conn := <-disconnected:
		assert.Equal(t, connections[0], conn, "OnDisconnect should be called with the closed connection")
	case <-time.After(5 * time.Second):
		require.FailNow(t, "OnDisconnect must be called when a connection's reader stops")
	}

	shutdown()
	require.NoError(t, m.Connect(t.Context()), "Connect must not error")
	connections = m.snapshotManagedConnections(m.connectionManager[0])
	require.Len(t, connections, 1, "Connect must make one connection")
	require.NoError(t, connections[0].SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("drop")), "SendRawMessage must not error")
	select {
	case conn := <-disconnected:
		assert.Equal(t, connections[0], conn, "OnDisconnect should be called with the dropped connection")
	case <-time.After(5 * time.Second):
		require.FailNow(t, "OnDisconnect must be called when the venue drops a connection")
	}

	shutdown()
	require.NoError(t, m.Connect(t.Context()), "Connect must not error")
	connections = m.snapshotManagedConnections(m.connectionManager[0])
	require.Len(t, connections, 1, "Connect must make one connection")
	type shutDown struct {
		err  error
		hook Connection
	}
	got, ok := lifecycleWithin(t, func() shutDown {
		got := shutDown{err: m.Shutdown()}
		select {
		case got.hook = <-disconnected:
		default:
		}
		return got
	})
	require.True(t, ok, "Shutdown must return within five seconds")
	require.NoError(t, got.err, "Shutdown must not error")
	if got.hook == nil {
		assert.Fail(t, "OnDisconnect should be called before Shutdown returns")
	} else {
		assert.Equal(t, connections[0], got.hook, "OnDisconnect should be called with the shut down connection")
	}
	assert.Empty(t, disconnected, "OnDisconnect should be called once for each connection")
}

func TestConnectWithoutSubscriptions(t *testing.T) {
	t.Parallel()
	wsURL, dial := lifecycleTestServer(t)
	var generated subscription.List
	var subscribed atomic.Int32
	var m *Manager
	setup := lifecycleTestSetup(&m, wsURL, "requests", dial, func(context.Context) (subscription.List, error) { return generated.Clone(), nil })
	setup.ConnectWithoutSubscriptions = true
	subscriber := setup.Subscriber
	setup.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
		subscribed.Add(1)
		return subscriber(ctx, conn, subs)
	}
	m = newLifecycleTestManager(t, setup)
	ws := m.connectionManager[0]

	require.NoError(t, m.Connect(t.Context()), "Connect must not error")
	connections := m.snapshotManagedConnections(ws)
	require.Len(t, connections, 1, "Connect must dial a connection without subscriptions")
	assert.Zero(t, subscribed.Load(), "Connect should not call the subscriber without subscriptions")

	added := &subscription.Subscription{Channel: "added"}
	generated = subscription.List{added}
	require.NoError(t, m.FlushChannels(t.Context()), "FlushChannels must not error")
	assert.Equal(t, connections, m.snapshotManagedConnections(ws), "FlushChannels should subscribe on the kept connection")
	assert.NotNil(t, connections[0].Subscriptions().Get(added), "FlushChannels should record the subscription on the kept connection")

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
}

func TestFlushChannelsOptionalSetup(t *testing.T) {
	t.Parallel()
	wsURL, dial := lifecycleTestServer(t)
	var accountGenerations atomic.Int32
	var generationFails atomic.Bool
	var m *Manager
	account := lifecycleTestSetup(&m, wsURL, "account", func(context.Context, Connection) error {
		return errDastardlyReason
	}, func(context.Context) (subscription.List, error) {
		accountGenerations.Add(1)
		if generationFails.Load() {
			return nil, errDastardlyReason
		}
		return subscription.List{{Channel: "account"}}, nil
	})
	account.Optional = true
	publicSub := &subscription.Subscription{Channel: "public"}
	var publicSubs subscription.List
	m = newLifecycleTestManager(t,
		account,
		lifecycleTestSetup(&m, wsURL, "public", dial, func(context.Context) (subscription.List, error) { return publicSubs.Clone(), nil }),
	)
	optional, public := m.connectionManager[0], m.connectionManager[1]
	publicSubs = subscription.List{{Channel: "first"}}

	require.NoError(t, m.Connect(t.Context()), "Connect must not fail for an optional connection's failure")
	require.Equal(t, int32(1), accountGenerations.Load(), "Connect must generate the optional setup's subscriptions")

	publicSubs = append(publicSubs, publicSub)
	require.NoError(t, m.FlushChannels(t.Context()), "FlushChannels must not error while the optional setup's retry is not due")
	assert.Equal(t, int32(1), accountGenerations.Load(), "FlushChannels should leave an optional setup to its retry")
	assert.NotNil(t, public.subscriptions.Get(publicSub), "FlushChannels should flush the other setups")

	m.m.Lock()
	optional.retryAt = time.Now().Add(-time.Second)
	m.m.Unlock()
	publicSubs = publicSubs[:1]
	require.NoError(t, m.FlushChannels(t.Context()), "FlushChannels must not fail for a due optional setup's failure")
	assert.Equal(t, int32(2), accountGenerations.Load(), "FlushChannels should retry a due optional setup")
	assert.Nil(t, public.subscriptions.Get(publicSub), "FlushChannels should flush the setups after a failed optional one")
	assert.Equal(t, 2, optional.retryFailures, "FlushChannels should count the optional setup's failure")
	assert.True(t, m.IsConnected(), "FlushChannels should leave the other connections up")

	generationFails.Store(true)
	m.m.Lock()
	optional.retryAt = time.Now().Add(-time.Second)
	m.m.Unlock()
	publicSubs = append(publicSubs, publicSub)
	require.NoError(t, m.FlushChannels(t.Context()), "FlushChannels must not fail for a due optional setup's failure to generate its subscriptions")
	assert.Equal(t, int32(3), accountGenerations.Load(), "FlushChannels should generate a due optional setup's subscriptions")
	assert.NotNil(t, public.subscriptions.Get(publicSub), "FlushChannels should flush the setups after an optional one that failed to generate its subscriptions")
	assert.Equal(t, 3, optional.retryFailures, "FlushChannels should count an optional setup's failure to generate its subscriptions")
}

func TestFlushChannelsConnectedOptionalSetup(t *testing.T) {
	t.Parallel()
	wsURL, dial := lifecycleTestServer(t)
	errAccountSubscribe, errPublicGeneration := errors.New("account subscribe failed"), errors.New("public generation failed")
	errPublicSubscribe := errors.New("public subscribe failed")
	var accountGenerationErr, accountSubscribeErr, publicGenerationErr, publicSubscribeErr error
	accountSubs := subscription.List{{Channel: "account"}}
	var m *Manager
	account := lifecycleTestSetup(&m, wsURL, "account", dial, func(context.Context) (subscription.List, error) {
		if accountGenerationErr != nil {
			return nil, accountGenerationErr
		}
		return accountSubs.Clone(), nil
	})
	account.Optional = true
	subscriber := account.Subscriber
	account.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
		if accountSubscribeErr != nil {
			return accountSubscribeErr
		}
		return subscriber(ctx, conn, subs)
	}
	publicSub, laterPublicSub := &subscription.Subscription{Channel: "public"}, &subscription.Subscription{Channel: "later"}
	var publicSubs subscription.List
	publicSetup := lifecycleTestSetup(&m, wsURL, "public", dial, func(context.Context) (subscription.List, error) {
		return publicSubs.Clone(), publicGenerationErr
	})
	publicSubscriber := publicSetup.Subscriber
	publicSetup.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
		if publicSubscribeErr != nil {
			return publicSubscribeErr
		}
		return publicSubscriber(ctx, conn, subs)
	}
	m = newLifecycleTestManager(t, account, publicSetup)
	optional, public := m.connectionManager[0], m.connectionManager[1]
	publicSubs = subscription.List{{Channel: "first"}}
	require.NoError(t, m.Connect(t.Context()), "Connect must not error")
	accountConnections := m.snapshotManagedConnections(optional)
	require.Len(t, accountConnections, 1, "Connect must connect the optional setup")

	accountGenerationErr = errDastardlyReason
	publicSubs = subscription.List{{Channel: "first"}, publicSub}
	assert.ErrorIs(t, m.FlushChannels(t.Context()), errDastardlyReason, "FlushChannels should report a connected optional setup's failure to generate its subscriptions")
	assert.NotNil(t, public.subscriptions.Get(publicSub), "FlushChannels should flush the setups after a connected optional one that failed")
	assert.Equal(t, accountConnections, m.snapshotManagedConnections(optional), "FlushChannels should leave a connected optional setup's connections up")
	assert.Zero(t, optional.retryFailures, "FlushChannels should not retry an optional setup that is still connected")

	accountGenerationErr, accountSubscribeErr = nil, errAccountSubscribe
	accountSubs = subscription.List{{Channel: "account"}, {Channel: "account two"}}
	publicSubs = subscription.List{{Channel: "first"}, publicSub, laterPublicSub}
	assert.ErrorIs(t, m.FlushChannels(t.Context()), errAccountSubscribe, "FlushChannels should report a connected optional setup's failure to subscribe")
	assert.NotNil(t, public.subscriptions.Get(laterPublicSub), "FlushChannels should flush the setups after a connected optional one that failed to subscribe")
	assert.Equal(t, accountConnections, m.snapshotManagedConnections(optional), "FlushChannels should leave a connected optional setup's connections up after a failure to subscribe")

	accountGenerationErr, publicGenerationErr = errDastardlyReason, errPublicGeneration
	err := m.FlushChannels(t.Context())
	assert.ErrorIs(t, err, errPublicGeneration, "FlushChannels should return a required setup's failure to generate its subscriptions")
	assert.ErrorIs(t, err, errDastardlyReason, "FlushChannels should keep an earlier optional setup's failure beside a required setup's failure to generate")

	publicGenerationErr, publicSubscribeErr = nil, errPublicSubscribe
	publicSubs = subscription.List{{Channel: "first"}, publicSub, laterPublicSub, {Channel: "last"}}
	err = m.FlushChannels(t.Context())
	assert.ErrorIs(t, err, errPublicSubscribe, "FlushChannels should return a required setup's failure to subscribe")
	assert.ErrorIs(t, err, errDastardlyReason, "FlushChannels should keep an earlier optional setup's failure beside a required setup's failure to subscribe")
}

func TestFlushChannelsContinuesPastRefusedSubscriptions(t *testing.T) {
	t.Parallel()
	wsURL, dial := lifecycleTestServer(t)
	errRefused := errors.New("subscriptions refused")
	var firstSubs, secondSubs subscription.List
	var firstRefuses, firstDialFails atomic.Bool
	var m *Manager
	first := lifecycleTestSetup(&m, wsURL, "first", func(ctx context.Context, conn Connection) error {
		if firstDialFails.Load() {
			return errDastardlyReason
		}
		return dial(ctx, conn)
	}, func(context.Context) (subscription.List, error) { return firstSubs.Clone(), nil })
	subscriber := first.Subscriber
	first.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
		if firstRefuses.Load() {
			return errRefused
		}
		return subscriber(ctx, conn, subs)
	}
	m = newLifecycleTestManager(t, first, lifecycleTestSetup(&m, wsURL, "second", dial, func(context.Context) (subscription.List, error) {
		return secondSubs.Clone(), nil
	}))
	firstWs, secondWs := m.connectionManager[0], m.connectionManager[1]
	firstSubs, secondSubs = subscription.List{{Channel: "first"}}, subscription.List{{Channel: "second"}}
	require.NoError(t, m.Connect(t.Context()), "Connect must not error")

	added := &subscription.Subscription{Channel: "second added"}
	firstSubs = subscription.List{{Channel: "first"}, {Channel: "first added"}}
	secondSubs = subscription.List{{Channel: "second"}, added}
	firstRefuses.Store(true)
	assert.ErrorIs(t, m.FlushChannels(t.Context()), errRefused, "FlushChannels should return a setup's refused subscriptions")
	assert.NotNil(t, secondWs.subscriptions.Get(added), "FlushChannels should flush the setups after one whose subscriptions were refused")

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	secondSubs = subscription.List{{Channel: "second"}}
	assert.ErrorIs(t, m.FlushChannels(cancelled), context.Canceled, "FlushChannels should return its context's error")
	assert.NotNil(t, secondWs.subscriptions.Get(added), "FlushChannels should leave the setups it has not reached once its context is cancelled")

	firstRefuses.Store(false)
	firstDialFails.Store(true)
	m.m.Lock()
	require.NoError(t, m.retireConnections(firstWs, m.snapshotManagedConnections(firstWs)), "retireConnections must not error")
	m.m.Unlock()
	later := &subscription.Subscription{Channel: "second later"}
	secondSubs = subscription.List{{Channel: "second"}, added, later}
	err := m.FlushChannels(t.Context())
	assert.ErrorIs(t, err, errDastardlyReason, "FlushChannels should return a setup's failure to connect")
	assert.ErrorIs(t, err, common.ErrFatal, "FlushChannels should report a failure to connect as fatal")
	assert.Nil(t, secondWs.subscriptions.Get(later), "FlushChannels should stop at a setup whose connection cannot be made")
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
		m := &Manager{connectionMonitorDelay: tc.monitorDelay}
		assert.Equalf(t, tc.exp, m.optionalRetryDelay(tc.failures), "optionalRetryDelay should wait %s after %d failures with a %s monitor delay", tc.exp, tc.failures, tc.monitorDelay)
	}
}

func TestRetiredConnectionHookSeesRegisteredConnection(t *testing.T) {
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
	closed, ok := lifecycleWithin(t, func() shutDown {
		got := shutDown{err: m.Shutdown()}
		select {
		case state := <-states:
			got.state = &state
		default:
		}
		got.held = len(m.GetSubscriptions())
		return got
	})
	require.True(t, ok, "Shutdown must return within five seconds")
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
	got, ok := lifecycleWithin(t, func() flushed {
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
	require.True(t, ok, "FlushChannels must return within five seconds")
	require.NoError(t, got.err, "FlushChannels must not error")
	require.NotNil(t, got.state, "FlushChannels must wait for the disconnect hook of a connection it closes")
	assert.True(t, got.state.managed, "FlushChannels should keep an idle connection registered until its disconnect hook finishes")
	assert.Empty(t, got.connections, "FlushChannels should close a connection left without subscriptions")
	assert.Zero(t, got.readers, "FlushChannels should forget a retired connection's reader")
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

func TestSubscribeToSetupGuards(t *testing.T) {
	t.Parallel()
	wsURL, dial := lifecycleTestServer(t)
	var accountDials atomic.Int32
	var accountUp atomic.Bool
	var accountGenerations atomic.Int32
	var m *Manager
	account := lifecycleTestSetup(&m, wsURL, "account", func(ctx context.Context, conn Connection) error {
		accountDials.Add(1)
		if !accountUp.Load() {
			return errDastardlyReason
		}
		return dial(ctx, conn)
	}, func(context.Context) (subscription.List, error) {
		accountGenerations.Add(1)
		return nil, nil
	})
	account.Optional = true
	m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "feeds", dial, func(context.Context) (subscription.List, error) {
		return subscription.List{{Channel: "held"}}, nil
	}), account)
	// A full connection would pass a held subscription on to a new connection, were it not refused first
	m.MaxSubscriptionsPerConnection = 1
	feeds, optional := m.connectionManager[0], m.connectionManager[1]
	require.NoError(t, m.Connect(t.Context()), "Connect must not error")
	m.retryOptionalSetups(t.Context())
	assert.Equal(t, int32(1), accountGenerations.Load(), "retryOptionalSetups should leave alone an optional setup that has not failed")

	assert.ErrorIs(t, m.SubscribeToSetup(t.Context(), "feeds", subscription.List{{Channel: "held"}}), subscription.ErrDuplicate, "SubscribeToSetup should refuse a held subscription")
	assert.Len(t, m.snapshotManagedConnections(feeds), 1, "SubscribeToSetup should not dial for a refused subscription")

	err := m.SubscribeToSetup(t.Context(), "account", subscription.List{{Channel: "account"}})
	require.ErrorIs(t, err, errDastardlyReason, "SubscribeToSetup must return an optional setup's dial failure")
	assert.Equal(t, 1, optional.retryFailures, "SubscribeToSetup should count an optional setup's failure")
	assert.ErrorIs(t, m.SubscribeToSetup(t.Context(), "account", subscription.List{{Channel: "account"}}), ErrNotConnected, "SubscribeToSetup should refuse an optional setup before its retry is due")
	assert.Equal(t, int32(1), accountDials.Load(), "SubscribeToSetup should not dial an optional setup before its retry is due")

	accountUp.Store(true)
	m.m.Lock()
	optional.retryAt = time.Now().Add(-time.Second)
	m.m.Unlock()
	require.NoError(t, m.SubscribeToSetup(t.Context(), "account", subscription.List{{Channel: "account"}}), "SubscribeToSetup must dial a due optional setup")
	assert.Zero(t, optional.retryFailures, "SubscribeToSetup should clear an optional setup's failures once connected")

	require.NoError(t, m.Disable(), "Disable must not error")
	assert.ErrorIs(t, m.SubscribeToSetup(t.Context(), "feeds", subscription.List{{Channel: "late"}}), ErrWebsocketNotEnabled, "SubscribeToSetup should refuse a disabled manager")
}

// TestSubscribeToSetupReconnectsFailedOptionalSetup subscribes at runtime to an optional setup whose connection failed,
// once its retry is due but before the connection monitor retries it
func TestSubscribeToSetupReconnectsFailedOptionalSetup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                            string
		runtime                         string
		empty, partial, refuse, offline bool
		// overflow puts each subscription on its own connection and fails the runtime subscription's dial
		overflow    bool
		errs        []error
		held        []string
		connections int
		failures    int
		dials       int32
	}{
		{name: "runtime subscription", runtime: "runtime", held: []string{"configured", "runtime"}, connections: 1, dials: 2},
		{name: "runtime subscription the setup generates", runtime: "configured", held: []string{"configured"}, connections: 1, dials: 2},
		{name: "partly generated subscriptions", runtime: "runtime", partial: true, errs: []error{ErrSubscriptionPartial}, held: []string{"configured", "runtime"}, connections: 1, dials: 2},
		{name: "partly generated subscriptions holding the runtime one", runtime: "configured", partial: true, errs: []error{ErrSubscriptionPartial}, held: []string{"configured"}, connections: 1, dials: 2},
		{name: "refused runtime subscription", runtime: "runtime", refuse: true, errs: []error{errDastardlyReason}, held: []string{"configured"}, connections: 1, dials: 2},
		{name: "failed dial for the runtime subscription", runtime: "runtime", overflow: true, errs: []error{errDastardlyReason}, held: []string{"configured"}, connections: 1, dials: 3},
		{name: "failed reconnection", runtime: "runtime", offline: true, errs: []error{errDastardlyReason}, failures: 2, dials: 2},
		{name: "partly generated subscriptions and a failed reconnection", runtime: "runtime", partial: true, offline: true, errs: []error{ErrSubscriptionPartial, errDastardlyReason}, failures: 2, dials: 2},
		{name: "nothing generated and a failed dial for the runtime subscription", runtime: "runtime", empty: true, offline: true, errs: []error{errDastardlyReason}, failures: 2, dials: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleTestServer(t)
			var accountDials atomic.Int32
			var accountUp, empty, partial atomic.Bool
			var m *Manager
			account := lifecycleTestSetup(&m, wsURL, "account", func(ctx context.Context, conn Connection) error {
				if n := accountDials.Add(1); !accountUp.Load() || tc.overflow && n > 2 {
					return errDastardlyReason
				}
				return dial(ctx, conn)
			}, func(context.Context) (subscription.List, error) {
				switch {
				case empty.Load():
					return nil, nil
				case partial.Load():
					return subscription.List{{Channel: "configured"}}, fmt.Errorf("%w: one left out", ErrSubscriptionPartial)
				}
				return subscription.List{{Channel: "configured"}}, nil
			})
			account.Optional = true
			account.Subscriber = func(_ context.Context, conn Connection, subs subscription.List) error {
				for _, s := range subs {
					if tc.refuse && s.Channel == "runtime" {
						return errDastardlyReason
					}
				}
				return m.AddSuccessfulSubscriptions(conn, subs...)
			}
			m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", dial, func(context.Context) (subscription.List, error) {
				return subscription.List{{Channel: "public"}}, nil
			}), account)
			if tc.overflow {
				m.MaxSubscriptionsPerConnection = 1
			}
			optional := m.connectionManager[1]
			require.NoError(t, m.Connect(t.Context()), "Connect must not error for an optional setup's failure")
			require.Equal(t, 1, optional.retryFailures, "Connect must count the optional setup's failure")

			accountUp.Store(!tc.offline)
			empty.Store(tc.empty)
			partial.Store(tc.partial)
			m.m.Lock()
			optional.retryAt = time.Now().Add(-time.Second)
			m.m.Unlock()
			err := m.SubscribeToSetup(t.Context(), "account", subscription.List{{Channel: tc.runtime}})
			if len(tc.errs) == 0 {
				assert.NoError(t, err, "SubscribeToSetup should not error")
			}
			for _, exp := range tc.errs {
				assert.ErrorIs(t, err, exp, "SubscribeToSetup should return each failure")
			}
			// The connection monitor's next tick finds nothing left to retry
			m.retryOptionalSetups(t.Context())
			assert.Equal(t, tc.dials, accountDials.Load(), "SubscribeToSetup should dial the failed setup once more, which the connection monitor should not then dial again")
			held := make([]string, 0, optional.subscriptions.Len())
			for _, s := range optional.subscriptions.List() {
				held = append(held, s.Channel)
			}
			assert.ElementsMatch(t, tc.held, held, "SubscribeToSetup should hold the setup's generated subscriptions beside the runtime ones it subscribed")
			assert.Len(t, m.snapshotManagedConnections(optional), tc.connections, "SubscribeToSetup should keep a reconnected setup's connection")
			assert.Equal(t, tc.failures, optional.retryFailures, "SubscribeToSetup should clear the setup's failures only once it connects")
			if tc.offline {
				assert.True(t, optional.retryAt.After(time.Now()), "SubscribeToSetup should schedule the next retry of a setup that fails again")
			}
		})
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
	// disconnected receives each connection the optional setup's disconnect hook is called with
	disconnected chan Connection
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
		routineDone:  make(chan struct{}),
		release:      make(chan error, 1),
		retried:      make(chan struct{}),
		disconnected: make(chan Connection, 8),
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
	account.OnDisconnect = func(_ context.Context, conn Connection) { h.disconnected <- conn }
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
	// As if an outage took the setup down before Connect, so whatever connects it reports it restored
	h.m.connectionManagerMu.Lock()
	h.optional.downSince = time.Now()
	h.m.connectionManagerMu.Unlock()
	retryDue(h.m, h.optional)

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

// newOptionalReportManager returns a connected manager with a required "public" setup and an optional setup for each
// named, each subscribed to a channel of its name, on a server closing a connection that sends "drop". An optional
// setup's dial fails while down is set for it
func newOptionalReportManager(t *testing.T, down map[string]*atomic.Bool, optional ...string) *Manager {
	t.Helper()
	wsURL, dial := lifecycleDropServer(t)
	var m *Manager
	newSetup := func(name string) *ConnectionSetup {
		return lifecycleTestSetup(&m, wsURL, name, func(ctx context.Context, conn Connection) error {
			if failing, ok := down[name]; ok && failing.Load() {
				return errDastardlyReason
			}
			return dial(ctx, conn)
		}, func(context.Context) (subscription.List, error) {
			return subscription.List{{Channel: name}}, nil
		})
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

// newAccountManager returns a manager with a required setup and an optional account setup whose subscriptions take a
// connection each. While refusing is set, the account's last dial of an attempt is refused, so an attempt needing two
// connections fails after its first is up
func newAccountManager(t *testing.T, connections int32, refusing *atomic.Bool) (*Manager, *websocket) {
	t.Helper()
	wsURL, dial := lifecycleDropServer(t)
	var m *Manager
	var dials atomic.Int32
	account := lifecycleTestSetup(&m, wsURL, "account", func(ctx context.Context, conn Connection) error {
		if dials.Add(1)%connections == 0 && refusing.Load() {
			return errDastardlyReason
		}
		return dial(ctx, conn)
	}, func(context.Context) (subscription.List, error) {
		return subscription.List{{Channel: "first"}, {Channel: "second"}}[:connections], nil
	})
	account.Optional = true
	account.MaxSubscriptions = 1
	m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", dial, func(context.Context) (subscription.List, error) {
		return subscription.List{{Channel: "public"}}, nil
	}), account)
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
// leaves the private setup without an Authenticate hook, requiring has it require authentication too, and publicFirst
// registers the public setup first
type authenticatedOnlyOptions struct {
	optional, hookless, requiring, publicFirst bool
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
	private := lifecycleTestSetup(&a.m, wsURL, "private", func(ctx context.Context, conn Connection) error {
		a.dials.Add(1)
		if a.refusing.Load() {
			return errDastardlyReason
		}
		return dial(ctx, conn)
	}, func(context.Context) (subscription.List, error) {
		a.generations.Add(1)
		return generate("private"), nil
	})
	private.Optional, private.AuthenticatedOnly, private.RequiresAuthentication = opts.optional, true, opts.requiring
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
		accountSetup := lifecycleTestSetup(&m, wsURL, "account", dial, func(context.Context) (subscription.List, error) {
			return subscription.List{{Channel: "account"}}, nil
		})
		accountSetup.Optional = true
		accountSetup.OnDisconnect = func(ctx context.Context, _ Connection) {
			assert.NoError(t, m.DataHandler.Send(ctx, "disconnected"), "the disconnect hook should relay its payload")
		}
		m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", dial, func(context.Context) (subscription.List, error) {
			return subscription.List{{Channel: "public"}}, nil
		}), accountSetup)
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		account := m.connectionManager[1]
		fault := optionalFault(m.snapshotManagedConnections(account)[0])
		type isolated struct {
			handled bool
			reports []any
		}
		got, ok := lifecycleWithin(t, func() isolated {
			handled := m.isolateConnectionFault(t.Context(), fault)
			return isolated{handled: handled, reports: drainReports(m)}
		})
		require.True(t, ok, "isolateConnectionFault must return within five seconds")
		require.True(t, got.handled, "isolateConnectionFault must handle the optional setup's fault")
		reports := got.reports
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

	t.Run("reports another optional setup lost when one of its connections is lost, as all of them are retired", func(t *testing.T) {
		t.Parallel()
		m := newOptionalReportManager(t, nil, "account", "orders")
		account, orders := m.connectionManager[1], m.connectionManager[2]
		account.setup.MaxSubscriptions = 1
		require.NoError(t, m.SubscribeToSetup(t.Context(), "account", subscription.List{{Channel: "second"}}), "SubscribeToSetup must not error")
		connections := m.snapshotManagedConnections(account)
		require.Len(t, connections, 2, "SubscribeToSetup must give the account a second connection")
		accountSubs, ordersSubs := account.subscriptions.List(), orders.subscriptions.List()
		drop(t, connections[1])
		fault := optionalFault(m.snapshotManagedConnections(orders)[0])
		require.True(t, m.isolateConnectionFault(t.Context(), fault), "isolateConnectionFault must handle an optional setup's fault")
		reports := drainReports(m)
		require.Len(t, reports, 2, "isolateConnectionFault must report both optional setups lost")
		lost, ok := reports[0].(ConnectionLost)
		require.True(t, ok, "isolateConnectionFault must report the account lost first")
		assert.Equal(t, "account", lost.MessageFilter, "isolateConnectionFault should report the account lost though one of its connections was still up")
		assert.ErrorIs(t, lost.Err, ErrNotConnected, "the account's loss should carry ErrNotConnected")
		assert.ElementsMatch(t, accountSubs, lost.Subscriptions, "the account's loss should carry the subscriptions of both its connections")
		assert.Equal(t, ConnectionLost{URL: orders.setup.URL, MessageFilter: "orders", Subscriptions: ordersSubs, Err: fault}, reports[1], "isolateConnectionFault should report the orders lost with its fault")
		assert.Empty(t, m.snapshotManagedConnections(account), "isolateConnectionFault should retire both the account's connections")
	})

	t.Run("relays each loss with its caller's context values", func(t *testing.T) {
		t.Parallel()
		m := newOptionalReportManager(t, nil, "account", "orders")
		drop(t, m.snapshotManagedConnections(m.connectionManager[2])[0])
		ctx := context.WithValue(t.Context(), subscribeToSetupCallerKey, "caller")
		require.True(t, m.isolateConnectionFault(ctx, optionalFault(m.snapshotManagedConnections(m.connectionManager[1])[0])), "isolateConnectionFault must handle an optional setup's fault")
		require.Len(t, m.DataHandler.C, 2, "isolateConnectionFault must report both optional setups lost")
		for range 2 {
			payload := <-m.DataHandler.C
			require.IsType(t, ConnectionLost{}, payload.Data, "isolateConnectionFault must report a loss")
			assert.Equal(t, "caller", payload.Ctx[subscribeToSetupCallerKey], "isolateConnectionFault should relay each loss with its caller's context values")
		}
	})

	t.Run("reports nothing for a retired connection's fault", func(t *testing.T) {
		t.Parallel()
		m := newOptionalReportManager(t, nil, "account")
		fault := optionalFault(m.snapshotManagedConnections(m.connectionManager[1])[0])
		require.True(t, m.isolateConnectionFault(t.Context(), fault), "isolateConnectionFault must handle an optional setup's fault")
		require.Len(t, drainReports(m), 1, "isolateConnectionFault must report the optional setup lost")
		assert.True(t, m.isolateConnectionFault(t.Context(), fault), "isolateConnectionFault should handle a retired connection's fault")
		assert.Empty(t, drainReports(m), "isolateConnectionFault should report nothing for a retired connection's fault")
	})

	t.Run("reports another lost optional setup lost as not connected for a retired connection's fault", func(t *testing.T) {
		t.Parallel()
		m := newOptionalReportManager(t, nil, "account", "orders")
		account, orders := m.connectionManager[1], m.connectionManager[2]
		fault := optionalFault(m.snapshotManagedConnections(orders)[0])
		require.True(t, m.isolateConnectionFault(t.Context(), fault), "isolateConnectionFault must handle an optional setup's fault")
		require.Len(t, drainReports(m), 1, "isolateConnectionFault must report the orders lost")
		accountSubs := account.subscriptions.List()
		// As when the retired orders connection's fault still holds the channel, which drops the account's own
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

	t.Run("leaves an optional setup's fault to the reconnection while a required setup is lost, reporting nothing", func(t *testing.T) {
		t.Parallel()
		m := newOptionalReportManager(t, nil, "account")
		public, account := m.connectionManager[0], m.connectionManager[1]
		drop(t, m.snapshotManagedConnections(public)[0])
		assert.False(t, m.isolateConnectionFault(t.Context(), optionalFault(m.snapshotManagedConnections(account)[0])), "isolateConnectionFault should leave the fault to the reconnection when a required setup is lost")
		assert.Empty(t, drainReports(m), "isolateConnectionFault should leave the reports to the reconnection")
		assert.Len(t, m.snapshotManagedConnections(account), 1, "isolateConnectionFault should leave the optional setup to the reconnection")
	})
}

func TestObserveConnection(t *testing.T) {
	t.Parallel()

	t.Run("relays an optional setup's loss with its caller's context values", func(t *testing.T) {
		t.Parallel()
		m := newOptionalReportManager(t, nil, "account")
		m.ReadMessageErrors <- optionalFault(m.snapshotManagedConnections(m.connectionManager[1])[0])
		timer := time.NewTimer(time.Hour)
		defer timer.Stop()
		require.False(t, m.observeConnection(context.WithValue(t.Context(), subscribeToSetupCallerKey, "caller"), timer), "observeConnection must keep monitoring")
		require.Len(t, m.DataHandler.C, 1, "observeConnection must relay only the loss")
		payload := <-m.DataHandler.C
		require.IsType(t, ConnectionLost{}, payload.Data, "observeConnection must report the optional setup lost")
		assert.Equal(t, "caller", payload.Ctx[subscribeToSetupCallerKey], "observeConnection should relay the loss with its caller's context values")
	})
}

func TestOptionalRetryDue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*Manager, *websocket)
		due    bool
	}{
		{name: "optional setup whose retry time has passed", due: true},
		{name: "retry time reached", change: func(_ *Manager, ws *websocket) { ws.retryAt = time.Now() }, due: true},
		{name: "retry time not reached", change: func(_ *Manager, ws *websocket) { ws.retryAt = time.Now().Add(time.Nanosecond) }},
		{name: "manager disabled", change: func(m *Manager, _ *websocket) { m.setEnabled(false) }},
		{name: "manager disconnected", change: func(m *Manager, _ *websocket) { m.setState(disconnectedState) }},
		{name: "required setup", change: func(_ *Manager, ws *websocket) { ws.setup.Optional = false }},
		{name: "no failure counted", change: func(_ *Manager, ws *websocket) { ws.retryFailures = 0 }},
		{name: "setup connected since", change: func(_ *Manager, ws *websocket) { ws.connections = []Connection{&fakeConnection{}} }},
		{name: "authenticated only setup without authentication", change: func(_ *Manager, ws *websocket) { ws.setup.AuthenticatedOnly = true }},
		{name: "authenticated only setup taking no subscriptions without authentication", change: func(_ *Manager, ws *websocket) {
			ws.setup.AuthenticatedOnly, ws.setup.SubscriptionsNotRequired = true, true
		}},
		{name: "authenticated only setup kept without subscriptions without authentication", change: func(_ *Manager, ws *websocket) {
			ws.setup.AuthenticatedOnly, ws.setup.ConnectWithoutSubscriptions = true, true
		}},
		{name: "authenticated only setup requiring authentication too without authentication", change: func(_ *Manager, ws *websocket) {
			ws.setup.AuthenticatedOnly, ws.setup.RequiresAuthentication = true, true
		}},
		{name: "authenticated only setup reported lost without authentication", change: func(_ *Manager, ws *websocket) {
			ws.setup.AuthenticatedOnly, ws.downSince = true, time.Now()
		}},
		{name: "authenticated only setup with authentication", change: func(m *Manager, ws *websocket) {
			ws.setup.AuthenticatedOnly = true
			m.SetCanUseAuthenticatedEndpoints(true)
		}, due: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// The bubble's clock stands still, so a retry time a nanosecond away is still ahead when it is checked
			synctest.Test(t, func(t *testing.T) {
				m := NewManager()
				m.setEnabled(true)
				m.setState(connectedState)
				ws := &websocket{setup: &ConnectionSetup{Optional: true}, retryFailures: 1, retryAt: time.Now().Add(-time.Second)}
				if tc.change != nil {
					tc.change(m, ws)
				}
				m.m.Lock()
				defer m.m.Unlock()
				assert.Equal(t, tc.due, m.optionalRetryDue(ws), "optionalRetryDue should report whether the setup is due to be retried")
			})
		})
	}
}

func TestRetryOptionalSetup(t *testing.T) {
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
					m.retryOptionalSetup(t.Context(), 1, account)
					require.Len(t, m.snapshotManagedConnections(account), 1, "retryOptionalSetup must connect the optional setup")
					exp := []any{ConnectionRestored{URL: account.setup.URL, MessageFilter: "account", Subscriptions: account.subscriptions.List(), Downtime: 30 * time.Second}}
					assert.Equal(t, exp, drainReports(m), "retryOptionalSetup should report the optional setup restored, timed from its loss")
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
			refusal       error // how subscribing to the refused channel fails
			cancels       bool  // whether the retry's context ends while the venue's answer is awaited
			accepted      int
		}{
			{"one of its subscriptions refused", subscription.List{{Channel: "account"}, {Channel: "refused"}}, nil, errDastardlyReason, false, 1},
			{"every subscription refused", subscription.List{{Channel: "refused"}}, nil, errDastardlyReason, false, 0},
			{"its subscription timed out", subscription.List{{Channel: "refused"}}, nil, ErrSignatureTimeout, false, 0},
			{"its subscription cancelled as the retry's context ends", subscription.List{{Channel: "refused"}}, nil, context.Canceled, true, 0},
			{"some of its subscriptions not generated", subscription.List{{Channel: "account"}}, fmt.Errorf("%w: %w", ErrSubscriptionPartial, errDastardlyReason), nil, false, 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				m := newOptionalReportManager(t, nil, "account")
				account := m.connectionManager[1]
				require.True(t, m.isolateConnectionFault(t.Context(), optionalFault(m.snapshotManagedConnections(account)[0])), "isolateConnectionFault must handle the optional setup's fault")
				require.Len(t, drainReports(m), 1, "the optional setup must be reported lost")
				account.setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) {
					return tc.generated.Clone(), tc.generationErr
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				refuseChannel(m, account.setup, "refused", func() error {
					if tc.cancels {
						cancel()
					}
					return tc.refusal
				})
				retryDue(m, account)
				m.retryOptionalSetup(ctx, 1, account)
				require.Len(t, m.snapshotManagedConnections(account), 1, "retryOptionalSetup must connect the optional setup")
				require.Equal(t, tc.accepted, account.subscriptions.Len(), "retryOptionalSetup must keep the subscriptions accepted")
				reports := drainReports(m)
				require.Len(t, reports, 1, "retryOptionalSetup must report one restore")
				restored, ok := reports[0].(ConnectionRestored)
				require.True(t, ok, "retryOptionalSetup must report a restore")
				assert.Equal(t, "account", restored.MessageFilter, "retryOptionalSetup should report the optional setup restored")
				assert.Equal(t, account.subscriptions.List(), restored.Subscriptions, "the restore should carry the subscriptions accepted")
			})
		}
	})

	t.Run("reports an optional setup restored once its retry connects it, though the manager stops retrying it while it subscribes", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name              string
			authenticatedOnly bool
			stop              func(m *Manager, cancel context.CancelFunc)
		}{
			{"context ended", false, func(_ *Manager, cancel context.CancelFunc) { cancel() }},
			{"manager disabled", false, func(m *Manager, _ context.CancelFunc) { m.setEnabled(false) }},
			{"authenticated use turned off for an authenticated only setup", true, func(m *Manager, _ context.CancelFunc) {
				m.SetCanUseAuthenticatedEndpoints(false)
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				m := newOptionalReportManager(t, nil, "account")
				m.SetCanUseAuthenticatedEndpoints(true)
				account := m.connectionManager[1]
				account.setup.AuthenticatedOnly = tc.authenticatedOnly
				require.True(t, m.isolateConnectionFault(t.Context(), optionalFault(m.snapshotManagedConnections(account)[0])), "isolateConnectionFault must handle the optional setup's fault")
				require.Len(t, drainReports(m), 1, "the optional setup must be reported lost")
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				subscribe := account.setup.Subscriber
				account.setup.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
					tc.stop(m, cancel)
					return subscribe(ctx, conn, subs)
				}
				retryDue(m, account)
				m.retryOptionalSetup(ctx, 1, account)
				require.Len(t, m.snapshotManagedConnections(account), 1, "retryOptionalSetup must keep the connection it subscribed on")
				assert.Equal(t, []any{"account"}, restoredFilters(t, m), "retryOptionalSetup should report the optional setup restored while it holds the connection")
			})
		}
	})

	t.Run("reports an optional setup lost, then restored once its retry connects it, whatever it connects for", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			kind func(*ConnectionSetup)
		}{
			{"taking no subscriptions and requiring authentication", func(setup *ConnectionSetup) {
				setup.GenerateSubscriptions, setup.Subscriber, setup.Unsubscriber = nil, nil, nil
				setup.SubscriptionsNotRequired, setup.RequiresAuthentication = true, true
			}},
			{"kept without subscriptions", func(setup *ConnectionSetup) {
				setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return nil, nil }
				setup.ConnectWithoutSubscriptions = true
			}},
			{"authenticated only", func(setup *ConnectionSetup) {
				setup.Authenticate = func(context.Context, Connection) error { return nil }
				setup.AuthenticatedOnly = true
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				wsURL, dial := lifecycleDropServer(t)
				var m *Manager
				generate := func(channel string) func(context.Context) (subscription.List, error) {
					return func(context.Context) (subscription.List, error) { return subscription.List{{Channel: channel}}, nil }
				}
				setup := lifecycleTestSetup(&m, wsURL, "account", dial, generate("account"))
				setup.Optional = true
				tc.kind(setup)
				m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", dial, generate("public")), setup)
				m.SetCanUseAuthenticatedEndpoints(true)
				require.NoError(t, m.Connect(t.Context()), "Connect must not error")
				account := m.connectionManager[1]
				connections := m.snapshotManagedConnections(account)
				require.Len(t, connections, 1, "Connect must connect the optional setup")
				subs, fault := account.subscriptions.List(), optionalFault(connections[0])
				require.True(t, m.isolateConnectionFault(t.Context(), fault), "isolateConnectionFault must handle the optional setup's fault")
				exp := []any{ConnectionLost{URL: wsURL, MessageFilter: "account", Subscriptions: subs, Err: fault}}
				assert.Equal(t, exp, drainReports(m), "isolateConnectionFault should report the optional setup lost")
				retryDue(m, account)
				m.retryOptionalSetup(t.Context(), 1, account)
				require.Len(t, m.snapshotManagedConnections(account), 1, "retryOptionalSetup must connect the optional setup")
				assert.Equal(t, []any{"account"}, restoredFilters(t, m), "retryOptionalSetup should report the optional setup restored")
			})
		}
	})

	t.Run("relays the restore with its caller's context values", func(t *testing.T) {
		t.Parallel()
		m := newOptionalReportManager(t, nil, "account")
		account := m.connectionManager[1]
		require.True(t, m.isolateConnectionFault(t.Context(), optionalFault(m.snapshotManagedConnections(account)[0])), "isolateConnectionFault must handle the optional setup's fault")
		require.Len(t, drainReports(m), 1, "the optional setup must be reported lost")
		retryDue(m, account)
		m.retryOptionalSetup(context.WithValue(t.Context(), subscribeToSetupCallerKey, "caller"), 1, account)
		require.Len(t, m.DataHandler.C, 1, "retryOptionalSetup must relay one report")
		payload := <-m.DataHandler.C
		require.IsType(t, ConnectionRestored{}, payload.Data, "retryOptionalSetup must report a restore")
		assert.Equal(t, "caller", payload.Ctx[subscribeToSetupCallerKey], "retryOptionalSetup should relay the restore with its caller's context values")
	})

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
				m.retryOptionalSetup(t.Context(), 1, account)
				require.Len(t, m.snapshotManagedConnections(account), int(refusal.connections), "retryOptionalSetup must connect the optional setup")
				assert.Empty(t, drainReports(m), "retryOptionalSetup should not report a setup restored that was never reported lost")
			})
		}
	})

	t.Run("reports nothing for an optional setup whose retry generates no subscriptions, then the restore once a subscription connects it", func(t *testing.T) {
		t.Parallel()
		m := newOptionalReportManager(t, nil, "account")
		account := m.connectionManager[1]
		require.True(t, m.isolateConnectionFault(t.Context(), optionalFault(m.snapshotManagedConnections(account)[0])), "isolateConnectionFault must handle the optional setup's fault")
		require.Len(t, drainReports(m), 1, "the optional setup must be reported lost")
		account.setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return nil, nil }
		retryDue(m, account)
		m.retryOptionalSetup(t.Context(), 1, account)
		require.Empty(t, m.snapshotManagedConnections(account), "retryOptionalSetup must dial nothing for a setup generating no subscriptions")
		assert.Empty(t, drainReports(m), "retryOptionalSetup should not report a setup restored that it left without connections")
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
					m.retryOptionalSetup(t.Context(), 1, account)
					require.Equal(t, 2, account.retryFailures, "the retry must fail")
					assert.Empty(t, drainReports(m), "a failed retry should report nothing")
					refusing.Store(false)
					time.Sleep(20 * time.Second)
					retryDue(m, account)
					m.retryOptionalSetup(t.Context(), 1, account)
					require.Len(t, m.snapshotManagedConnections(account), int(refusal.connections), "retryOptionalSetup must connect the optional setup")
					reports := drainReports(m)
					require.Len(t, reports, 1, "retryOptionalSetup must report one restore")
					restored, ok := reports[0].(ConnectionRestored)
					require.True(t, ok, "retryOptionalSetup must report a restore")
					assert.Equal(t, "account", restored.MessageFilter, "retryOptionalSetup should report the optional setup restored")
					assert.Equal(t, 30*time.Second, restored.Downtime, "retryOptionalSetup should report the restore timed from the loss")
					assert.ElementsMatch(t, account.subscriptions.List(), restored.Subscriptions, "the restore should carry the setup's subscriptions")
				})
			})
		}
	})
}

func TestRetryOptionalSetups(t *testing.T) {
	t.Parallel()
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
				private := lifecycleTestSetup(&m, wsURL, "private", func(ctx context.Context, conn Connection) error {
					dials.Add(1)
					if refusing.Load() {
						return errDastardlyReason
					}
					return dial(ctx, conn)
				}, channelGenerator("private"))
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
		connector := func(ctx context.Context, conn Connection) error {
			if refusing.Load() {
				return errDastardlyReason
			}
			return dial(ctx, conn)
		}
		private := lifecycleTestSetup(&m, wsURL, "private", connector, channelGenerator("private"))
		private.Optional, private.AuthenticatedOnly = true, true
		account := lifecycleTestSetup(&m, wsURL, "account", connector, channelGenerator("account"))
		account.Optional = true
		// An Authenticate hook alone does not make a setup authenticated only
		account.Authenticate = func(context.Context, Connection) error { return nil }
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

func TestRetryOptionalSetupsDialsOutsideLock(t *testing.T) {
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
		// kept is whether the optional setup keeps the retry's connection, and disconnects how often the disconnect hook
		// is called with it
		kept                               bool
		connections, failures, disconnects int
		rescheduled                        bool
		connected, reconnected             bool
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
			name:     "Shutdown meanwhile",
			act:      shutdown,
			failures: 1, disconnects: 1,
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
			connections: 1, disconnects: 1, connected: true, reconnected: true,
		},
		{
			name: "Disable meanwhile",
			act: func(t *testing.T, h *retryDialTest) {
				t.Helper()
				require.NoError(t, h.m.Disable(), "Disable must not error")
			},
			failures: 1, disconnects: 1, connected: true,
		},
		{
			name: "FlushChannels connecting the setup meanwhile",
			act: func(t *testing.T, h *retryDialTest) {
				t.Helper()
				require.NoError(t, h.within(t, "FlushChannels", func() error { return h.m.FlushChannels(t.Context()) }), "FlushChannels must not error")
			},
			connections: 1, disconnects: 1, connected: true,
		},
		{
			name: "SubscribeToSetup connecting the setup meanwhile",
			act: func(t *testing.T, h *retryDialTest) {
				t.Helper()
				require.NoError(t, h.within(t, "SubscribeToSetup", func() error {
					return h.m.SubscribeToSetup(t.Context(), "account", subscription.List{{Channel: "runtime"}})
				}), "SubscribeToSetup must not error")
			},
			connections: 1, disconnects: 1, connected: true,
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
			failures: 2, disconnects: 1, connected: true, reconnected: true,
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
			failures: 2, rescheduled: true, disconnects: 1, connected: true,
		},
		{
			name: "nothing generated once dialled",
			act: func(_ *testing.T, h *retryDialTest) {
				h.generatesNothing.Store(true)
			},
			disconnects: 1, connected: true,
		},
		{
			name: "generation failing once dialled",
			act: func(_ *testing.T, h *retryDialTest) {
				h.generationFails.Store(true)
			},
			failures: 2, rescheduled: true, disconnects: 1, connected: true,
		},
		{
			name: "authenticated use turned off meanwhile",
			configure: func(s *ConnectionSetup) {
				s.RequiresAuthentication = true
			},
			act: func(_ *testing.T, h *retryDialTest) {
				h.m.SetCanUseAuthenticatedEndpoints(false)
			},
			disconnects: 1, connected: true,
		},
		{
			name: "authenticated use turned off meanwhile for an authenticated only setup",
			configure: func(s *ConnectionSetup) {
				s.AuthenticatedOnly = true
			},
			act: func(_ *testing.T, h *retryDialTest) {
				h.m.SetCanUseAuthenticatedEndpoints(false)
			},
			failures: 1, disconnects: 1, connected: true,
		},
		{
			name: "failed dial with authenticated use turned off meanwhile for an authenticated only setup",
			configure: func(s *ConnectionSetup) {
				s.AuthenticatedOnly = true
			},
			act: func(_ *testing.T, h *retryDialTest) {
				h.m.SetCanUseAuthenticatedEndpoints(false)
			},
			dialErr:  errDastardlyReason,
			failures: 1, connected: true,
		},
		{
			name: "authenticated use turned off after FlushChannels fails to connect an authenticated only setup meanwhile",
			configure: func(s *ConnectionSetup) {
				s.AuthenticatedOnly = true
			},
			act: func(t *testing.T, h *retryDialTest) {
				t.Helper()
				h.laterDialsFail.Store(true)
				require.NoError(t, h.within(t, "FlushChannels", func() error { return h.m.FlushChannels(t.Context()) }), "FlushChannels must not error for an optional setup's failure")
				h.m.SetCanUseAuthenticatedEndpoints(false)
			},
			failures: 2, rescheduled: true, disconnects: 1, connected: true,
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

			m := h.m
			assert.Same(t, &m.Wg, h.dialled.Wg, "the retry should leave the routines its connection starts once dialled to the manager's wait group")
			connections := m.snapshotManagedConnections(h.optional)
			assert.Len(t, connections, tc.connections, "the optional setup should hold the connections made for it")
			assert.Len(t, restoredFilters(t, m), tc.connections, "the optional setup should be reported restored once, by the call that connects it")
			assert.Equal(t, tc.kept, slices.Contains(connections, Connection(h.dialled)), "the retry should keep its connection only while nothing has changed the manager or the setup")
			_, registered := m.managedWebsocket(h.dialled)
			m.connectionManagerMu.RLock()
			_, reading := m.readersDone[h.dialled]
			m.connectionManagerMu.RUnlock()
			assert.Equal(t, tc.kept, registered, "the retry should register only a connection it keeps")
			assert.Equal(t, tc.kept, reading, "the retry should start a reader only for a connection it keeps")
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
			var disconnects int
			for len(h.disconnected) != 0 {
				assert.Equal(t, Connection(h.dialled), <-h.disconnected, "the disconnect hook should only be called with the retry's connection")
				disconnects++
			}
			assert.Equal(t, tc.disconnects, disconnects, "the disconnect hook should be called once for a dialled connection the retry closes before its reader starts")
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
}

func TestRetryOptionalSetupsSettlesWithoutDialling(t *testing.T) {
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
	m.trafficTimeout = time.Hour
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
}

func TestConnectSetupRequiringAuthentication(t *testing.T) {
	t.Parallel()
	wsURL, dial := lifecycleTestServer(t)
	var orderDials, tradeDials atomic.Int32
	var orderUp atomic.Bool
	var m *Manager
	// Setups that only carry requests, whose connectors sign in with the account's keys: an optional one, failing until
	// orderUp, and a required one
	order := lifecycleTestSetup(&m, wsURL, "order", func(ctx context.Context, conn Connection) error {
		orderDials.Add(1)
		if !orderUp.Load() {
			return errDastardlyReason
		}
		return dial(ctx, conn)
	}, nil)
	order.SubscriptionsNotRequired, order.Optional, order.RequiresAuthentication = true, true, true
	trade := lifecycleTestSetup(&m, wsURL, "trade", func(ctx context.Context, conn Connection) error {
		tradeDials.Add(1)
		return dial(ctx, conn)
	}, nil)
	trade.SubscriptionsNotRequired, trade.RequiresAuthentication = true, true
	m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", dial, func(context.Context) (subscription.List, error) {
		return subscription.List{{Channel: "public"}}, nil
	}), order, trade)
	m.trafficTimeout = time.Hour
	public, optional, required := m.connectionManager[0], m.connectionManager[1], m.connectionManager[2]
	reconnect := func(msg string) {
		t.Helper()
		require.NoError(t, m.Shutdown(), "Shutdown must not error")
		require.NoError(t, m.Connect(t.Context()), msg)
	}

	require.NoError(t, m.Connect(t.Context()), "Connect must not error for an optional setup's failure")
	require.Equal(t, int32(1), orderDials.Load(), "Connect must dial an optional setup requiring authentication while authenticated use is on")
	require.Equal(t, 1, optional.retryFailures, "Connect must count the optional setup's failure")
	require.Equal(t, int32(1), tradeDials.Load(), "Connect must dial a required setup requiring authentication while authenticated use is on")

	m.SetCanUseAuthenticatedEndpoints(false)
	m.m.Lock()
	optional.retryAt = time.Now().Add(-time.Second)
	m.m.Unlock()
	m.retryOptionalSetups(t.Context())
	assert.Equal(t, int32(1), orderDials.Load(), "retryOptionalSetups should not dial a setup requiring authentication while authenticated use is off")
	assert.Zero(t, optional.retryFailures, "retryOptionalSetups should clear the failures of a setup requiring authentication while authenticated use is off")
	assert.Zero(t, optional.retryAt, "retryOptionalSetups should clear the retry of a setup requiring authentication while authenticated use is off")

	reconnect("Connect must not error while authenticated use is off")
	assert.Equal(t, int32(1), orderDials.Load(), "Connect should not dial an optional setup requiring authentication while authenticated use is off")
	assert.Equal(t, int32(1), tradeDials.Load(), "Connect should not dial a required setup requiring authentication while authenticated use is off")
	assert.Zero(t, optional.retryFailures, "Connect should not count a failure for a setup requiring authentication while authenticated use is off")
	assert.Empty(t, m.snapshotManagedConnections(optional), "Connect should leave an optional setup requiring authentication unconnected while authenticated use is off")
	assert.Empty(t, m.snapshotManagedConnections(required), "Connect should leave a required setup requiring authentication unconnected while authenticated use is off")
	assert.Len(t, m.snapshotManagedConnections(public), 1, "Connect should connect the setups not requiring authentication")

	orderUp.Store(true)
	m.SetCanUseAuthenticatedEndpoints(true)
	m.retryOptionalSetups(t.Context())
	require.NoError(t, m.FlushChannels(t.Context()), "FlushChannels must not error")
	assert.Equal(t, int32(1), orderDials.Load(), "turning authenticated use back on should not connect an optional setup straight away")
	assert.Equal(t, int32(1), tradeDials.Load(), "turning authenticated use back on should not connect a required setup straight away")

	reconnect("Connect must not error once authenticated use is back on")
	assert.Equal(t, int32(2), orderDials.Load(), "the manager's next connection should dial an optional setup requiring authentication")
	assert.Len(t, m.snapshotManagedConnections(optional), 1, "the manager's next connection should connect an optional setup requiring authentication")
	assert.Equal(t, int32(2), tradeDials.Load(), "the manager's next connection should dial a required setup requiring authentication")
	assert.Len(t, m.snapshotManagedConnections(required), 1, "the manager's next connection should connect a required setup requiring authentication")
}

// TestConnectSetupAuthenticatedUseTurnedOffWhileDialling turns authenticated use off while a setup requiring it is
// dialled, which must not leave it connected without signing in, whether the manager connects it or retries it
func TestConnectSetupAuthenticatedUseTurnedOffWhileDialling(t *testing.T) {
	t.Parallel()
	for _, retry := range []bool{false, true} {
		name := "connect"
		if retry {
			name = "retry"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleTestServer(t)
			var m *Manager
			var dials, signIns, disconnects atomic.Int32
			var dialled atomic.Pointer[connection]
			trade := lifecycleTestSetup(&m, wsURL, "trade", func(ctx context.Context, conn Connection) error {
				if dials.Add(1) == 1 && retry {
					return errDastardlyReason // Connect's dial fails, so the setup is retried
				}
				if err := dial(ctx, conn); err != nil {
					return err
				}
				if c, ok := conn.(*connection); ok {
					dialled.Store(c)
				}
				m.SetCanUseAuthenticatedEndpoints(false)
				return nil
			}, nil)
			trade.SubscriptionsNotRequired, trade.Optional, trade.RequiresAuthentication = true, true, true
			trade.Authenticate = func(context.Context, Connection) error {
				signIns.Add(1)
				return nil
			}
			trade.OnDisconnect = func(context.Context, Connection) { disconnects.Add(1) }
			m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", dial, func(context.Context) (subscription.List, error) {
				return subscription.List{{Channel: "public"}}, nil
			}), trade)
			m.trafficTimeout = time.Hour
			optional := m.connectionManager[1]
			require.NoError(t, m.Connect(t.Context()), "Connect must not error for an optional setup's failure")
			failures := 1
			if retry {
				m.m.Lock()
				optional.retryAt = time.Now().Add(-time.Second)
				m.m.Unlock()
				m.retryOptionalSetups(t.Context())
				// The retry prepares the setup again once dialled, finding nothing to connect for
				failures = 0
			}
			wantDials := int32(1)
			if retry {
				wantDials = 2
			}
			require.Equal(t, wantDials, dials.Load(), "the setup must be dialled")
			_, err := m.GetConnection("trade")
			assert.ErrorIs(t, err, ErrNotConnected, "a setup requiring authentication should not be kept connected once authenticated use is off")
			assert.Zero(t, signIns.Load(), "the setup should not be signed in once authenticated use is off")
			assert.Equal(t, int32(1), disconnects.Load(), "the disconnect hook should be called once for the connection not kept")
			if c := dialled.Load(); assert.NotNil(t, c, "the setup should have been dialled") {
				assert.True(t, socketClosed(c), "the connection not kept should have its socket closed")
			}
			m.m.Lock()
			assert.Equal(t, failures, optional.retryFailures, "only Connect should count the setup's failure, which the next retry clears")
			m.m.Unlock()
		})
	}
}

// TestSubscribingToSetupRequiringAuthentication checks FlushChannels and SubscribeToSetup dial a setup requiring
// authenticated use while it is off, keeping the connection only if it is on once the connector returns, and that a
// connection not kept fails them, but for FlushChannels on an optional setup without a connection, which records the
// failure for a retry
func TestSubscribingToSetupRequiringAuthentication(t *testing.T) {
	t.Parallel()
	for _, optional := range []bool{false, true} {
		for _, flush := range []bool{false, true} {
			for _, turnedOn := range []bool{false, true} {
				t.Run(fmt.Sprintf("optional %t flush %t turned on while dialling %t", optional, flush, turnedOn), func(t *testing.T) {
					t.Parallel()
					wsURL, dial := lifecycleTestServer(t)
					var m *Manager
					var dials, signIns, disconnects atomic.Int32
					trade := lifecycleTestSetup(&m, wsURL, "trade", func(ctx context.Context, conn Connection) error {
						dials.Add(1)
						err := dial(ctx, conn)
						if turnedOn {
							m.SetCanUseAuthenticatedEndpoints(true)
						}
						return err
					}, func(context.Context) (subscription.List, error) {
						return subscription.List{{Channel: "generated"}}, nil
					})
					trade.Optional, trade.RequiresAuthentication = optional, true
					trade.Authenticate = func(context.Context, Connection) error {
						signIns.Add(1)
						return nil
					}
					trade.OnDisconnect = func(context.Context, Connection) { disconnects.Add(1) }
					m = newLifecycleTestManager(t, trade)
					m.trafficTimeout = time.Hour
					m.SetCanUseAuthenticatedEndpoints(false)
					require.NoError(t, m.Connect(t.Context()), "Connect must not error while it skips the setup")
					require.Zero(t, dials.Load(), "Connect must not dial the setup while authenticated use is off")
					var err error
					if flush {
						err = m.FlushChannels(t.Context())
					} else {
						err = m.SubscribeToSetup(t.Context(), "trade", subscription.List{{Channel: "runtime"}})
					}
					require.Equal(t, int32(1), dials.Load(), "the setup must be dialled for its subscriptions")
					connections := m.snapshotManagedConnections(m.connectionManager[0])
					if turnedOn {
						assert.NoError(t, err, "a connection finding authenticated use on once dialled should be subscribed")
						assert.Len(t, connections, 1, "a connection finding authenticated use on once dialled should be kept")
						assert.Equal(t, int32(1), signIns.Load(), "the connection kept should sign in")
						return
					}
					assert.Empty(t, connections, "a connection finding authenticated use off once dialled should not be kept")
					assert.Equal(t, int32(1), disconnects.Load(), "the disconnect hook should be called once for the connection not kept")
					assert.Zero(t, signIns.Load(), "the connection not kept should not sign in")
					m.m.Lock()
					failures := m.connectionManager[0].retryFailures
					m.m.Unlock()
					if optional && flush {
						assert.NoError(t, err, "FlushChannels should record an optional setup's failure rather than return it")
						assert.Equal(t, 1, failures, "FlushChannels should record the optional setup's failure for a retry")
						return
					}
					assert.ErrorIs(t, err, common.ErrFatal, "the connection not kept should fail the call")
					assert.ErrorIs(t, err, errAuthenticatedUseOff, "the call should fail for authenticated use being off")
				})
			}
		}
	}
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

func TestConnectSetupLogsAuthenticationSkip(t *testing.T) {
	// Not parallel: captureLogs changes process-wide log settings
	logged := captureLogs(t)
	var dials int
	m := &Manager{exchangeName: "GTX", verbose: true}
	ws := &websocket{setup: &ConnectionSetup{
		URL:                      "wss://order.example/ws",
		SubscriptionsNotRequired: true,
		RequiresAuthentication:   true,
		Connector: func(context.Context, Connection) error {
			dials++
			return errDastardlyReason
		},
	}}
	subscriptionError, fatalErr := m.connectSetup(t.Context(), 1, ws)
	assert.NoError(t, subscriptionError, "connectSetup should not report a subscription error for a skipped setup")
	assert.NoError(t, fatalErr, "connectSetup should not fail a setup requiring authentication while authenticated use is off")
	assert.Zero(t, dials, "connectSetup should not dial a setup requiring authentication while authenticated use is off")
	assert.Contains(t, logged(), "GTX websocket: [conn:2] [URL:wss://order.example/ws] requires authenticated use, which is off, skipping", "connectSetup should log the skipped setup when verbose")
}
