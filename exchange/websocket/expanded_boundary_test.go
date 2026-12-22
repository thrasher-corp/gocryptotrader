package websocket

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
)

// TestToExpandedSubscriptions checks validation without an expander, expander precedence and the
// expanded length.
func TestToExpandedSubscriptions(t *testing.T) {
	t.Parallel()

	t.Run("accepts an already expanded list without replacing instances", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		s := &subscription.Subscription{Channel: "ticker", QualifiedChannel: "ticker-spot"}
		x, err := m.toExpandedSubscriptions(subscription.List{s}, nil)
		require.NoError(t, err, "an expanded list must be accepted")
		require.Equal(t, 1, x.Len())
		assert.Same(t, s, x.List()[0], "the boundary should not replace subscription instances")
	})

	t.Run("rejects an unexpanded list", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		_, err := m.toExpandedSubscriptions(subscription.List{{Channel: "ticker"}}, nil)
		assert.ErrorIs(t, err, subscription.ErrNotExpanded, "an unexpanded list should not reach the boundary")
	})

	t.Run("expands before capacity is counted", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.expandSubscriptions = fanOutExpander(3)
		// One configuration template fans out to three wire subscriptions.
		x, err := m.toExpandedSubscriptions(subscription.List{{Channel: "ticker"}}, nil)
		require.NoError(t, err)
		require.Equal(t, 3, x.Len(), "capacity must be counted after fan-out, not from the template count")
	})

	t.Run("per-connection expander overrides the manager expander", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.expandSubscriptions = fanOutExpander(3)
		expand := func(subscription.List) (subscription.ExpandedList, error) {
			return subscription.NewExpandedList(subscription.List{{Channel: "one", QualifiedChannel: "one"}})
		}
		x, err := m.toExpandedSubscriptions(subscription.List{{Channel: "ticker"}}, expand)
		require.NoError(t, err)
		require.Equal(t, 1, x.Len(), "a per-connection expander must take precedence")
	})

	t.Run("setup adopts the manager expander", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		setup := newDefaultSetup()
		setup.ExpandSubscriptions = fanOutExpander(2)
		require.NoError(t, m.Setup(setup), "Setup must not error")
		x, err := m.toExpandedSubscriptions(subscription.List{{Channel: "x", QualifiedChannel: "x"}}, nil)
		require.NoError(t, err)
		assert.Equal(t, 2, x.Len(), "Setup should adopt the manager-level expander")
	})
}

// fanOutExpander returns an expander which simulates template fan-out by expanding each input
// template into count qualified subscriptions.
func fanOutExpander(count int) func(subscription.List) (subscription.ExpandedList, error) {
	return func(l subscription.List) (subscription.ExpandedList, error) {
		expanded := make(subscription.List, 0, len(l)*count)
		for _, s := range l {
			for i := range count {
				c := s.Clone()
				c.QualifiedChannel = fmt.Sprintf("%s-%d", s.Channel, i)
				expanded = append(expanded, c)
			}
		}
		return subscription.NewExpandedList(expanded)
	}
}

// TestConnectDrivesTheExpandedBoundary ensures Connect validates generated subscriptions at the
// boundary before any connection is opened: an unexpanded list must be refused, an expanded one
// must reach the connector.
func TestConnectDrivesTheExpandedBoundary(t *testing.T) {
	t.Parallel()

	newManager := func(t *testing.T, gen func(context.Context) (subscription.List, error), connected *bool) *Manager {
		t.Helper()
		m := NewManager()
		// Keeps Connect from starting a monitor, which would call the connector again and race with a case's read of connected
		m.connectionMonitorRunning.Store(true)
		setup := newDefaultSetup()
		setup.UseMultiConnectionManagement = true
		require.NoError(t, m.Setup(setup), "Setup must not error")
		require.NoError(t, m.SetupNewConnection(&ConnectionSetup{
			URL:                   "ws://boundary.test",
			Connector:             func(context.Context, Connection) error { *connected = true; return nil },
			Handler:               func(context.Context, Connection, []byte) error { return nil },
			Subscriber:            func(context.Context, Connection, subscription.List) error { return nil },
			Unsubscriber:          func(context.Context, Connection, subscription.List) error { return nil },
			GenerateSubscriptions: gen,
		}), "SetupNewConnection must not error")
		return m
	}

	t.Run("rejects an unexpanded generated list before connecting", func(t *testing.T) {
		t.Parallel()
		var connected bool
		m := newManager(t, func(context.Context) (subscription.List, error) {
			return subscription.List{{Channel: "ticker"}}, nil
		}, &connected)
		err := m.Connect(t.Context())
		require.ErrorIs(t, err, ErrSubscriptionFailure, "an unexpanded list must fail the subscription generation stage")
		require.ErrorIs(t, err, subscription.ErrNotExpanded, "the boundary must report the unexpanded list")
		assert.False(t, connected, "Connect should not open a connection for an unexpanded list")
	})

	t.Run("accepts an expanded generated list and reaches the connector", func(t *testing.T) {
		t.Parallel()
		var connected bool
		m := newManager(t, func(context.Context) (subscription.List, error) {
			return subscription.List{{Channel: "ticker", QualifiedChannel: "ticker-spot"}}, nil
		}, &connected)
		err := m.Connect(t.Context())
		require.NotErrorIs(t, err, subscription.ErrNotExpanded, "an expanded list must pass the boundary")
		assert.True(t, connected, "Connect should reach the connector for an expanded list")
	})
}

// TestFlushChannelsDrivesTheExpandedBoundary ensures a refresh regenerates and validates through
// the same boundary instead of trusting the generator.
func TestFlushChannelsDrivesTheExpandedBoundary(t *testing.T) {
	t.Parallel()

	newManager := func(t *testing.T, gen func(context.Context) (subscription.List, error)) *Manager {
		t.Helper()
		m := NewManager()
		setup := newDefaultSetup()
		setup.UseMultiConnectionManagement = true
		require.NoError(t, m.Setup(setup), "Setup must not error")
		require.NoError(t, m.SetupNewConnection(&ConnectionSetup{
			URL:                   "ws://boundary.test",
			Connector:             func(context.Context, Connection) error { return nil },
			Handler:               func(context.Context, Connection, []byte) error { return nil },
			Subscriber:            func(context.Context, Connection, subscription.List) error { return nil },
			Unsubscriber:          func(context.Context, Connection, subscription.List) error { return nil },
			GenerateSubscriptions: gen,
		}), "SetupNewConnection must not error")
		m.setState(connectedState)
		return m
	}

	t.Run("rejects an unexpanded regenerated list", func(t *testing.T) {
		t.Parallel()
		m := newManager(t, func(context.Context) (subscription.List, error) {
			return subscription.List{{Channel: "ticker"}}, nil
		})
		err := m.FlushChannels(t.Context())
		require.ErrorIs(t, err, subscription.ErrNotExpanded, "FlushChannels must refuse an unexpanded regenerated list")
	})

	t.Run("accepts an expanded regenerated list", func(t *testing.T) {
		t.Parallel()
		m := newManager(t, func(context.Context) (subscription.List, error) {
			return subscription.List{{Channel: "ticker", QualifiedChannel: "ticker-spot"}}, nil
		})
		err := m.FlushChannels(t.Context())
		require.NotErrorIs(t, err, subscription.ErrNotExpanded, "FlushChannels must accept an expanded regenerated list")
	})
}

// TestConnectRejectsUnexpandedSubscriptions ensures an unexpanded list cannot reach the subscriber on connect
func TestConnectRejectsUnexpandedSubscriptions(t *testing.T) {
	t.Parallel()
	for _, multi := range []bool{false, true} {
		t.Run(fmt.Sprintf("multi connection %t", multi), func(t *testing.T) {
			t.Parallel()
			ws, subscribed := newBoundaryManager(t, multi, nil, 0)
			require.ErrorIs(t, ws.Connect(t.Context()), subscription.ErrNotExpanded, "Connect must reject an unexpanded list")
			assert.Empty(t, *subscribed, "an unexpanded list should not reach the subscriber")
		})
	}
}

// TestConnectCountsCapacityAfterExpansion ensures connection capacity is allocated for the expanded
// subscriptions rather than the template they came from
func TestConnectCountsCapacityAfterExpansion(t *testing.T) {
	t.Parallel()
	expand := pairExpander(currency.NewBTCUSD(), currency.NewBTCUSDT())

	t.Run("single connection", func(t *testing.T) {
		t.Parallel()
		ws, _ := newBoundaryManager(t, false, expand, 1)
		require.ErrorIs(t, ws.Connect(t.Context()), errSubscriptionsExceedsLimit, "Connect must count both expanded subscriptions against the limit")
	})

	t.Run("multi connection", func(t *testing.T) {
		t.Parallel()
		ws, subscribed := newBoundaryManager(t, true, expand, 1)
		require.NoError(t, ws.Connect(t.Context()), "Connect must not error")
		assert.Len(t, ws.connectionManager[0].connections, 2, "each expanded subscription should get its own connection")
		assert.Len(t, *subscribed, 2, "the subscriber should receive both expanded subscriptions")
	})
}

// TestFlushChannelsExpandsAtBoundary ensures FlushChannels reconciles the expanded subscriptions and
// rejects an unexpanded list
func TestFlushChannelsExpandsAtBoundary(t *testing.T) {
	t.Parallel()
	for _, multi := range []bool{false, true} {
		t.Run(fmt.Sprintf("multi connection %t", multi), func(t *testing.T) {
			t.Parallel()
			ws, _ := newBoundaryManager(t, multi, pairExpander(currency.NewBTCUSD()), 0)
			require.NoError(t, ws.Connect(t.Context()), "Connect must not error")

			setBoundaryExpander(ws, multi, pairExpander(currency.NewBTCUSD(), currency.NewBTCUSDT()))
			require.NoError(t, ws.FlushChannels(t.Context()), "FlushChannels must not error")
			subs := ws.GetSubscriptions()
			require.Len(t, subs, 2, "FlushChannels must subscribe the expanded subscriptions")
			for _, s := range subs {
				assert.NotEmpty(t, s.QualifiedChannel, "FlushChannels should only store qualified subscriptions")
			}

			setBoundaryExpander(ws, multi, nil)
			require.ErrorIs(t, ws.FlushChannels(t.Context()), subscription.ErrNotExpanded, "FlushChannels must reject an unexpanded list")
		})
	}
}

// newBoundaryManager returns a manager whose generator returns one unexpanded template, and the
// list of subscriptions its subscriber receives
func newBoundaryManager(t *testing.T, multi bool, expand func(subscription.List) (subscription.ExpandedList, error), maxSubs int) (*Manager, *subscription.List) {
	t.Helper()
	ws := NewManager()
	t.Cleanup(func() { cleanupManagerMonitors(t, ws) })
	subscribed := &subscription.List{}
	generate := func(context.Context) (subscription.List, error) { return subscription.List{{Channel: "ticker"}}, nil }
	setup := newDefaultSetup()
	setup.ExchangeConfig.WebsocketTrafficTimeout = time.Minute
	setup.MaxWebsocketSubscriptionsPerConnection = maxSubs
	setup.UseMultiConnectionManagement = multi
	setup.GenerateSubscriptions = generate
	setup.Subscriber = func(l subscription.List) error {
		*subscribed = append(*subscribed, l...)
		return ws.AddSuccessfulSubscriptions(nil, l...)
	}
	setup.Unsubscriber = func(l subscription.List) error { return ws.RemoveSubscriptions(nil, l...) }
	if !multi {
		setup.ExpandSubscriptions = expand
	}
	require.NoError(t, ws.Setup(setup), "Setup must not error")
	if !multi {
		return ws, subscribed
	}
	mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
	}))
	require.NoError(t, ws.SetupNewConnection(&ConnectionSetup{
		URL:                   "ws" + mock.URL[len("http"):] + "/ws",
		Connector:             func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
		GenerateSubscriptions: generate,
		ExpandSubscriptions:   expand,
		Subscriber: func(_ context.Context, conn Connection, l subscription.List) error {
			*subscribed = append(*subscribed, l...)
			return ws.AddSuccessfulSubscriptions(conn, l...)
		},
		Unsubscriber: func(_ context.Context, conn Connection, l subscription.List) error {
			return ws.RemoveSubscriptions(conn, l...)
		},
		Handler: func(context.Context, Connection, []byte) error { return nil },
	}), "SetupNewConnection must not error")
	return ws, subscribed
}

// setBoundaryExpander replaces the expander the boundary uses for the manager's only generator
func setBoundaryExpander(ws *Manager, multi bool, expand func(subscription.List) (subscription.ExpandedList, error)) {
	if multi {
		ws.connectionManager[0].setup.ExpandSubscriptions = expand
		return
	}
	ws.expandSubscriptions = expand
}

// pairExpander returns an expander which, like template expansion, fans each template out to one
// qualified subscription per pair, so every expanded subscription keeps its own key
func pairExpander(pairs ...currency.Pair) func(subscription.List) (subscription.ExpandedList, error) {
	return func(l subscription.List) (subscription.ExpandedList, error) {
		expanded := make(subscription.List, 0, len(l)*len(pairs))
		for _, s := range l {
			for _, p := range pairs {
				c := s.Clone()
				c.Pairs = currency.Pairs{p}
				c.QualifiedChannel = s.Channel + "." + p.String()
				expanded = append(expanded, c)
			}
		}
		return subscription.NewExpandedList(expanded)
	}
}

// TestConnectExpandsPartialSubscriptions ensures a partial generator result still passes through
// the boundary before the subscriber sees it
func TestConnectExpandsPartialSubscriptions(t *testing.T) {
	t.Parallel()
	ws, subscribed := newBoundaryManager(t, true, pairExpander(currency.NewBTCUSD(), currency.NewBTCUSDT()), 0)
	ws.connectionManager[0].setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) {
		return subscription.List{{Channel: "ticker"}}, fmt.Errorf("%w: partial", ErrSubscriptionPartial)
	}
	require.ErrorIs(t, ws.Connect(t.Context()), ErrSubscriptionPartial, "Connect must report the partial generation error")
	require.Len(t, *subscribed, 2, "the subscriber must receive both expanded subscriptions")
	for _, s := range *subscribed {
		assert.NotEmpty(t, s.QualifiedChannel, "subscriptions reaching the subscriber should be qualified")
	}
}

// TestFlushChannelsExpandsPartialSubscriptions ensures a partial generator result is expanded and
// reconciled rather than replacing expanded subscriptions with the raw template
func TestFlushChannelsExpandsPartialSubscriptions(t *testing.T) {
	t.Parallel()
	ws, _ := newBoundaryManager(t, true, pairExpander(currency.NewBTCUSD()), 0)
	require.NoError(t, ws.Connect(t.Context()), "Connect must not error")
	require.Len(t, ws.GetSubscriptions(), 1)

	setBoundaryExpander(ws, true, pairExpander(currency.NewBTCUSD(), currency.NewBTCUSDT()))
	ws.connectionManager[0].setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) {
		return subscription.List{{Channel: "ticker"}}, fmt.Errorf("%w: partial", ErrSubscriptionPartial)
	}
	require.ErrorIs(t, ws.FlushChannels(t.Context()), ErrSubscriptionPartial, "FlushChannels must carry the partial error")
	subs := ws.GetSubscriptions()
	require.Len(t, subs, 2, "FlushChannels must reconcile the expanded partial result")
	for _, s := range subs {
		assert.NotEmpty(t, s.QualifiedChannel, "FlushChannels should only store qualified subscriptions")
	}
}

// TestFlushChannelsKeepsStoredSubscriptionsWhenExpansionFails ensures a failed expansion leaves the
// connection's stored subscriptions untouched
func TestFlushChannelsKeepsStoredSubscriptionsWhenExpansionFails(t *testing.T) {
	t.Parallel()
	ws, _ := newBoundaryManager(t, true, pairExpander(currency.NewBTCUSD()), 0)
	require.NoError(t, ws.Connect(t.Context()), "Connect must not error")
	require.Len(t, ws.GetSubscriptions(), 1)

	setBoundaryExpander(ws, true, func(subscription.List) (subscription.ExpandedList, error) {
		return subscription.ExpandedList{}, fmt.Errorf("%w: partial", ErrSubscriptionPartial)
	})
	require.ErrorIs(t, ws.FlushChannels(t.Context()), ErrSubscriptionPartial, "FlushChannels must report the partial expansion error")
	require.Len(t, ws.GetSubscriptions(), 1, "an existing expanded subscription must survive a failed refresh")
}
