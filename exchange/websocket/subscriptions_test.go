package websocket

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
)

func TestSubscribeUnsubscribe(t *testing.T) {
	t.Parallel()
	ws := NewManager()
	assert.NoError(t, ws.Setup(newDefaultSetup()), "WS Setup should not error")

	ws.Subscriber = currySimpleSub(ws)
	ws.Unsubscriber = currySimpleUnsub(ws)

	subs, err := ws.GenerateSubs(t.Context())
	require.NoError(t, err, "Generating test subscriptions must not error")
	assert.ErrorIs(t, new(Manager).UnsubscribeChannels(t.Context(), nil, subs), common.ErrNilPointer, "Should error when unsubscribing with nil unsubscribe function")
	assert.NoError(t, ws.UnsubscribeChannels(t.Context(), nil, nil), "Unsubscribing from nil should not error")
	assert.ErrorIs(t, ws.UnsubscribeChannels(t.Context(), nil, subs), subscription.ErrNotFound, "Unsubscribing should error when not subscribed")
	assert.Nil(t, ws.GetSubscription(42), "GetSubscription on empty internal map should return")
	assert.NoError(t, ws.SubscribeToChannels(t.Context(), nil, subs), "Basic Subscribing should not error")
	assert.Len(t, ws.GetSubscriptions(), 4, "Should have 4 subscriptions")
	bySub := ws.GetSubscription(subscription.Subscription{Channel: "TestSub"})
	if assert.NotNil(t, bySub, "GetSubscription by subscription should find a channel") {
		assert.Equal(t, "TestSub", bySub.Channel, "GetSubscription by default key should return a pointer a copy of the right channel")
		assert.Same(t, bySub, subs[0], "GetSubscription returns the same pointer")
	}
	if assert.NotNil(t, ws.GetSubscription("purple"), "GetSubscription by string key should find a channel") {
		assert.Equal(t, "TestSub2", ws.GetSubscription("purple").Channel, "GetSubscription by string key should return a pointer a copy of the right channel")
	}
	if assert.NotNil(t, ws.GetSubscription(testSubKey{"mauve"}), "GetSubscription by type key should find a channel") {
		assert.Equal(t, "TestSub3", ws.GetSubscription(testSubKey{"mauve"}).Channel, "GetSubscription by type key should return a pointer a copy of the right channel")
	}
	if assert.NotNil(t, ws.GetSubscription(42), "GetSubscription by int key should find a channel") {
		assert.Equal(t, "TestSub4", ws.GetSubscription(42).Channel, "GetSubscription by int key should return a pointer a copy of the right channel")
	}
	assert.Nil(t, ws.GetSubscription(nil), "GetSubscription by nil should return nil")
	assert.Nil(t, ws.GetSubscription(45), "GetSubscription by invalid key should return nil")
	assert.ErrorIs(t, ws.SubscribeToChannels(t.Context(), nil, subs), subscription.ErrDuplicate, "Subscribe should error when already subscribed")
	assert.NoError(t, ws.SubscribeToChannels(t.Context(), nil, nil), "Subscribe to an nil List should not error")
	assert.NoError(t, ws.UnsubscribeChannels(t.Context(), nil, subs), "Unsubscribing should not error")

	ws.Subscriber = func(subscription.List) error { return errDastardlyReason }
	assert.ErrorIs(t, ws.SubscribeToChannels(t.Context(), nil, subs), errDastardlyReason, "Should error correctly when error returned from Subscriber")

	err = ws.SubscribeToChannels(t.Context(), nil, subscription.List{nil})
	assert.ErrorIs(t, err, common.ErrNilPointer, "Should error correctly when list contains a nil subscription")

	multi := NewManager()
	set := newDefaultSetup()
	set.UseMultiConnectionManagement = true
	assert.NoError(t, multi.Setup(set))

	amazingCandidate := &ConnectionSetup{
		URL:                   "AMAZING",
		Connector:             func(context.Context, Connection) error { return nil },
		GenerateSubscriptions: ws.GenerateSubs,
		Subscriber: func(ctx context.Context, c Connection, s subscription.List) error {
			return currySimpleSubConn(multi)(ctx, c, s)
		},
		Unsubscriber: func(ctx context.Context, c Connection, s subscription.List) error {
			return currySimpleUnsubConn(multi)(ctx, c, s)
		},
		Handler: func(context.Context, Connection, []byte) error { return nil },
	}
	require.NoError(t, multi.SetupNewConnection(amazingCandidate))

	amazingConn := multi.createConnectionFromSetup(amazingCandidate)
	multi.connections = map[Connection]*websocket{
		amazingConn: multi.connectionManager[0],
	}

	multiEmpty := NewManager()
	multiEmpty.useMultiConnectionManagement = true

	subs, err = amazingCandidate.GenerateSubscriptions(t.Context())
	require.NoError(t, err, "Generating test subscriptions must not error")
	assert.ErrorIs(t, new(Manager).UnsubscribeChannels(t.Context(), nil, subs), common.ErrNilPointer, "Should error when unsubscribing with nil unsubscribe function")
	assert.ErrorIs(t, new(Manager).UnsubscribeChannels(t.Context(), amazingConn, subs), common.ErrNilPointer, "Should error when unsubscribing with nil unsubscribe function")
	assert.NoError(t, multi.UnsubscribeChannels(t.Context(), amazingConn, nil), "Unsubscribing from nil should not error")
	assert.ErrorIs(t, multi.UnsubscribeChannels(t.Context(), amazingConn, subs), subscription.ErrNotFound, "Unsubscribing should error when not subscribed")
	assert.Nil(t, multi.GetSubscription(42), "GetSubscription on empty internal map should return")

	assert.ErrorIs(t, multi.SubscribeToChannels(t.Context(), nil, subs), common.ErrNilPointer, "If no connection is set, Subscribe should error")
	assert.ErrorIs(t, multi.SubscribeToChannels(t.Context(), amazingConn, subs), common.ErrNilPointer, "Basic Subscribing should error when connection is not present in ws map")

	multi.connectionManager[0].connections = []Connection{amazingConn}
	assert.NoError(t, multi.SubscribeToChannels(t.Context(), amazingConn, subs), "Basic Subscribing should not error")
	assert.Len(t, multi.GetSubscriptions(), 4, "Should have 4 subscriptions")
	bySub = multi.GetSubscription(subscription.Subscription{Channel: "TestSub"})
	if assert.NotNil(t, bySub, "GetSubscription by subscription should find a channel") {
		assert.Equal(t, "TestSub", bySub.Channel, "GetSubscription by default key should return a pointer a copy of the right channel")
		assert.Same(t, bySub, subs[0], "GetSubscription returns the same pointer")
	}
	if assert.NotNil(t, multi.GetSubscription("purple"), "GetSubscription by string key should find a channel") {
		assert.Equal(t, "TestSub2", multi.GetSubscription("purple").Channel, "GetSubscription by string key should return a pointer a copy of the right channel")
	}
	if assert.NotNil(t, multi.GetSubscription(testSubKey{"mauve"}), "GetSubscription by type key should find a channel") {
		assert.Equal(t, "TestSub3", multi.GetSubscription(testSubKey{"mauve"}).Channel, "GetSubscription by type key should return a pointer a copy of the right channel")
	}
	if assert.NotNil(t, multi.GetSubscription(42), "GetSubscription by int key should find a channel") {
		assert.Equal(t, "TestSub4", multi.GetSubscription(42).Channel, "GetSubscription by int key should return a pointer a copy of the right channel")
	}
	assert.Nil(t, multi.GetSubscription(nil), "GetSubscription by nil should return nil")
	assert.Nil(t, multi.GetSubscription(45), "GetSubscription by invalid key should return nil")
	assert.ErrorIs(t, multi.SubscribeToChannels(t.Context(), amazingConn, subs), subscription.ErrDuplicate, "Subscribe should error when already subscribed")
	assert.NoError(t, multi.SubscribeToChannels(t.Context(), amazingConn, nil), "Subscribe to an nil List should not error")
	assert.NoError(t, multi.UnsubscribeChannels(t.Context(), amazingConn, subs), "Unsubscribing should not error")

	amazingCandidate.Subscriber = func(context.Context, Connection, subscription.List) error { return errDastardlyReason }
	assert.ErrorIs(t, multi.SubscribeToChannels(t.Context(), amazingConn, subs), errDastardlyReason, "Should error correctly when error returned from Subscriber")

	err = multi.SubscribeToChannels(t.Context(), amazingConn, subscription.List{nil})
	assert.ErrorIs(t, err, common.ErrNilPointer, "Should error correctly when list contains a nil subscription")

	t.Run("direct calls on a managed connection keep its store and limit", func(t *testing.T) {
		t.Parallel()
		m, conn := newManagedSubscriptionTestManager(t)
		m.MaxSubscriptionsPerConnection = 2
		fromConnect := &subscription.Subscription{Channel: "fromConnect"}
		direct := &subscription.Subscription{Channel: "direct"}
		overLimit := &subscription.Subscription{Channel: "overLimit"}
		_, err := m.subscribeToConnection(t.Context(), conn, subscription.List{fromConnect})
		require.NoError(t, err, "subscribeToConnection must not error")

		require.NoError(t, m.SubscribeToChannels(t.Context(), conn, subscription.List{direct}), "SubscribeToChannels must not error within the limit")
		assert.Same(t, direct, conn.Subscriptions().Get(direct), "direct subscription should be recorded against the connection")

		err = m.SubscribeToChannels(t.Context(), conn, subscription.List{overLimit})
		assert.ErrorIs(t, err, errSubscriptionsExceedsLimit, "SubscribeToChannels should error past the connection's limit")
		assert.Equal(t, 2, conn.Subscriptions().Len(), "connection store should hold two subscriptions")
		assert.Nil(t, m.connections[conn].subscriptions.Get(overLimit), "subscription past the limit should not be subscribed")

		require.NoError(t, m.UnsubscribeChannels(t.Context(), conn, subscription.List{direct}), "UnsubscribeChannels must not error")
		assert.Nil(t, conn.Subscriptions().Get(direct), "direct unsubscription should be removed from the connection store")
		assert.Equal(t, 1, conn.Subscriptions().Len(), "connection store should hold one subscription")
		assert.NoError(t, m.SubscribeToChannels(t.Context(), conn, subscription.List{overLimit}), "SubscribeToChannels should not error once capacity is freed")
	})

	t.Run("direct resubscribe of a subscription held by a managed connection", func(t *testing.T) {
		t.Parallel()
		m, conn := newManagedSubscriptionTestManager(t)
		held := &subscription.Subscription{Channel: "held"}
		require.NoError(t, m.SubscribeToChannels(t.Context(), conn, subscription.List{held}), "SubscribeToChannels must not error")
		// Like Kraken, keep a resubscribing subscription in the store instead of adding it again
		m.connections[conn].setup.Subscriber = func(_ context.Context, conn Connection, subs subscription.List) error {
			for _, s := range subs {
				if s.State() == subscription.ResubscribingState {
					if err := s.SetState(subscription.SubscribedState); err != nil {
						return err
					}
					continue
				}
				if err := m.AddSuccessfulSubscriptions(conn, s); err != nil {
					return err
				}
			}
			return nil
		}

		require.NoError(t, held.SetState(subscription.ResubscribingState), "SetState must not error")
		require.NoError(t, m.SubscribeToChannels(t.Context(), conn, subscription.List{held}), "SubscribeToChannels must not error for a subscription the connection already holds")
		assert.Same(t, held, conn.Subscriptions().Get(held), "connection store should still hold the subscription")
		assert.Equal(t, 1, conn.Subscriptions().Len(), "connection store should hold one subscription")

		equal := &subscription.Subscription{Channel: "held"}
		require.NoError(t, equal.SetState(subscription.ResubscribingState), "SetState must not error")
		assert.ErrorIs(t, m.SubscribeToChannels(t.Context(), conn, subscription.List{equal}), subscription.ErrDuplicate, "SubscribeToChannels should error for an equal subscription with a different instance")
		assert.Same(t, held, conn.Subscriptions().Get(held), "connection store should keep the original subscription")
	})

	t.Run("direct calls on a managed connection without a connection store", func(t *testing.T) {
		t.Parallel()
		m, conn := newManagedSubscriptionTestManager(t)
		sub := &subscription.Subscription{Channel: "noStore"}
		require.NoError(t, m.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
		wsConn, ok := conn.(*connection)
		require.True(t, ok, "connection must be a websocket connection")
		wsConn.subscriptions = nil

		assert.ErrorIs(t, m.SubscribeToChannels(t.Context(), conn, subscription.List{{Channel: "new"}}), common.ErrNilPointer, "SubscribeToChannels should error without a connection store")
		assert.ErrorIs(t, m.UnsubscribeChannels(t.Context(), conn, subscription.List{sub}), common.ErrNilPointer, "UnsubscribeChannels should error without a connection store")
		assert.Same(t, sub, m.connections[conn].subscriptions.Get(sub), "subscription should not be unsubscribed without a connection store")
	})
}

// TestResubscribe tests Resubscribing to existing subscriptions
func TestResubscribe(t *testing.T) {
	t.Parallel()
	ws := NewManager()

	wackedOutSetup := newDefaultSetup()
	wackedOutSetup.MaxWebsocketSubscriptionsPerConnection = -1
	err := ws.Setup(wackedOutSetup)
	assert.ErrorIs(t, err, errInvalidMaxSubscriptions, "Invalid MaxWebsocketSubscriptionsPerConnection should error")

	err = ws.Setup(newDefaultSetup())
	assert.NoError(t, err, "WS Setup should not error")

	ws.Subscriber = currySimpleSub(ws)
	ws.Unsubscriber = currySimpleUnsub(ws)

	channel := subscription.List{{Channel: "resubTest"}}

	assert.ErrorIs(t, ws.ResubscribeToChannel(t.Context(), nil, channel[0]), subscription.ErrNotFound, "Resubscribe should error when channel isn't subscribed yet")
	assert.NoError(t, ws.SubscribeToChannels(t.Context(), nil, channel), "Subscribe should not error")
	assert.NoError(t, ws.ResubscribeToChannel(t.Context(), nil, channel[0]), "Resubscribe should not error now the channel is subscribed")

	t.Run("global store at subscription limit", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		require.NoError(t, m.Setup(newDefaultSetup()), "Setup must not error")
		m.MaxSubscriptionsPerConnection = 1
		m.Subscriber = currySimpleSub(m)
		m.Unsubscriber = currySimpleUnsub(m)
		sub := &subscription.Subscription{Channel: "resubTest"}
		require.NoError(t, m.SubscribeToChannels(t.Context(), nil, subscription.List{sub}), "SubscribeToChannels must not error")

		require.NoError(t, m.ResubscribeToChannel(t.Context(), nil, sub), "ResubscribeToChannel must not error at the subscription limit")
		assert.Same(t, sub, m.subscriptions.Get(sub), "subscription should be back in the manager store")
		assert.Equal(t, subscription.SubscribedState, sub.State(), "subscription should be subscribed")
	})

	t.Run("global store keeping the resubscribing subscription at subscription limit", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		require.NoError(t, m.Setup(newDefaultSetup()), "Setup must not error")
		m.MaxSubscriptionsPerConnection = 1
		// Kraken's unsubscriber does not remove a subscription that is resubscribing, so the store still holds it
		m.Unsubscriber = func(subscription.List) error { return nil }
		m.Subscriber = func(subs subscription.List) error { return subs.SetStates(subscription.SubscribedState) }
		sub := &subscription.Subscription{Channel: "resubTest"}
		require.NoError(t, m.AddSuccessfulSubscriptions(nil, sub), "AddSuccessfulSubscriptions must not error")

		require.NoError(t, m.ResubscribeToChannel(t.Context(), nil, sub), "ResubscribeToChannel must not error at the subscription limit")
		assert.Same(t, sub, m.subscriptions.Get(sub), "subscription should still be in the manager store")
		assert.Equal(t, 1, m.subscriptions.Len(), "manager store should hold one subscription")
	})

	connectionSubscription := func(ctx context.Context, m *Manager, conn Connection, sub *subscription.Subscription) error {
		_, err := m.subscribeToConnection(ctx, conn, subscription.List{sub})
		return err
	}
	directSubscription := func(ctx context.Context, m *Manager, conn Connection, sub *subscription.Subscription) error {
		return m.SubscribeToChannels(ctx, conn, subscription.List{sub})
	}
	for _, tc := range []struct {
		name      string
		subscribe func(context.Context, *Manager, Connection, *subscription.Subscription) error
		retain    bool
		again     bool
	}{
		{name: "connection subscription", subscribe: connectionSubscription},
		{name: "direct subscription", subscribe: directSubscription},
		// Kraken's unsubscriber does not remove a subscription that is resubscribing, so the manager's store still holds it
		{name: "direct subscription and an unsubscriber keeping it in the manager", subscribe: directSubscription, retain: true},
		{name: "connection subscription resubscribed again while it waits on its subscribe", subscribe: connectionSubscription, again: true},
	} {
		t.Run("managed connection at subscription limit with a "+tc.name, func(t *testing.T) {
			t.Parallel()
			m, conn := newManagedSubscriptionTestManager(t)
			m.MaxSubscriptionsPerConnection = 1
			sub := &subscription.Subscription{Channel: "resubTest"}
			require.NoError(t, tc.subscribe(t.Context(), m, conn, sub), "subscribing must not error")
			require.Same(t, sub, conn.Subscriptions().Get(sub), "subscription must be recorded against the connection")
			var calls []string
			setup := m.connections[conn].setup
			setup.Unsubscriber = func(_ context.Context, c Connection, subs subscription.List) error {
				calls = append(calls, "unsubscribe")
				if tc.retain {
					return nil
				}
				return m.RemoveSubscriptions(c, subs...)
			}
			setup.Subscriber = func(ctx context.Context, c Connection, subs subscription.List) error {
				calls = append(calls, "subscribe")
				assert.Same(t, sub, c.Subscriptions().Get(sub), "connection store should hold the subscription while it resubscribes")
				if tc.again {
					assert.ErrorIs(t, m.ResubscribeToChannel(ctx, c, sub), subscription.ErrNotFound, "a second resubscribe should fail once the manager has dropped the subscription")
				}
				if tc.retain {
					return subs.SetStates(subscription.SubscribedState)
				}
				return m.AddSuccessfulSubscriptions(c, subs...)
			}

			require.NoError(t, m.ResubscribeToChannel(t.Context(), conn, sub), "ResubscribeToChannel must not error at the connection's subscription limit")
			assert.Equal(t, []string{"unsubscribe", "subscribe"}, calls, "ResubscribeToChannel should unsubscribe and then subscribe once")
			assert.Same(t, sub, m.connections[conn].subscriptions.Get(sub), "subscription should be back in the manager store")
			assert.Same(t, sub, conn.Subscriptions().Get(sub), "subscription should be back in the connection store")
			assert.Equal(t, 1, conn.Subscriptions().Len(), "connection store should hold one subscription")
			assert.Equal(t, subscription.SubscribedState, sub.State(), "subscription should be subscribed")
		})
	}

	for _, tc := range []struct {
		name           string
		unsubscribeErr error
		subscribeErr   error
		calls          []string
	}{
		// The unsubscriber keeps the subscription in the manager's store, as Kraken's does for one that is resubscribing
		{name: "a refused subscribe while the manager keeps it", subscribeErr: errDastardlyReason, calls: []string{"unsubscribe", "subscribe"}},
		{name: "a refused unsubscribe", unsubscribeErr: errDastardlyReason, calls: []string{"unsubscribe"}},
	} {
		t.Run("managed connection after "+tc.name, func(t *testing.T) {
			t.Parallel()
			m, conn := newManagedSubscriptionTestManager(t)
			sub := &subscription.Subscription{Channel: "resubTest"}
			_, err := m.subscribeToConnection(t.Context(), conn, subscription.List{sub})
			require.NoError(t, err, "subscribeToConnection must not error")
			var calls []string
			setup := m.connections[conn].setup
			setup.Unsubscriber = func(context.Context, Connection, subscription.List) error {
				calls = append(calls, "unsubscribe")
				return tc.unsubscribeErr
			}
			setup.Subscriber = func(context.Context, Connection, subscription.List) error {
				calls = append(calls, "subscribe")
				return tc.subscribeErr
			}

			require.ErrorIs(t, m.ResubscribeToChannel(t.Context(), conn, sub), errDastardlyReason, "ResubscribeToChannel must return the refusal")
			assert.Equal(t, tc.calls, calls, "ResubscribeToChannel should stop at the refusal")
			assert.Same(t, sub, m.connections[conn].subscriptions.Get(sub), "manager store should still hold the subscription")
			assert.Same(t, sub, conn.Subscriptions().Get(sub), "connection store should keep the subscription the manager holds")
		})
	}

	t.Run("managed connection after a refused subscribe while a newer resubscribe waits on its subscribe", func(t *testing.T) {
		t.Parallel()
		m, conn := newManagedSubscriptionTestManager(t)
		older := &subscription.Subscription{Channel: "resubTest"}
		_, err := m.subscribeToConnection(t.Context(), conn, subscription.List{older})
		require.NoError(t, err, "subscribeToConnection must not error")
		newer := &subscription.Subscription{Channel: "resubTest"}
		newerUnsubscribed, olderReturned, newerDone := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		setup := m.connections[conn].setup
		setup.Unsubscriber = func(_ context.Context, c Connection, subs subscription.List) error {
			err := m.RemoveSubscriptions(c, subs...)
			if subs[0] == newer {
				close(newerUnsubscribed)
			}
			return err
		}
		setup.Subscriber = func(ctx context.Context, c Connection, subs subscription.List) error {
			if subs[0] == newer {
				select {
				case <-olderReturned:
					return m.AddSuccessfulSubscriptions(c, subs...)
				case <-time.After(5 * time.Second):
					return context.DeadlineExceeded
				}
			}
			// A flush has subscribed an equal subscription, which the connection's store could not take, and that one resubscribes too
			require.NoError(t, m.AddSuccessfulSubscriptions(c, newer), "AddSuccessfulSubscriptions must not error")
			go func() { newerDone <- m.ResubscribeToChannel(ctx, c, newer) }()
			select {
			case <-newerUnsubscribed:
			case <-time.After(5 * time.Second):
				require.FailNow(t, "the newer resubscribe must unsubscribe")
			}
			return errDastardlyReason
		}

		require.ErrorIs(t, m.ResubscribeToChannel(t.Context(), conn, older), errDastardlyReason, "ResubscribeToChannel must return the refusal")
		close(olderReturned)
		select {
		case err := <-newerDone:
			require.NoError(t, err, "the newer resubscribe must not error")
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the newer resubscribe must return")
		}
		assert.Same(t, newer, m.connections[conn].subscriptions.Get(newer), "manager store should hold the newer subscription")
		assert.NotNil(t, conn.Subscriptions().Get(newer), "connection store should still hold the subscription")
	})
}

// TestSubscriptions tests adding, getting and removing subscriptions
func TestSubscriptions(t *testing.T) {
	t.Parallel()
	w := new(Manager) // Do not use NewManager; We want to exercise w.subs == nil
	assert.ErrorIs(t, (*Manager)(nil).AddSubscriptions(nil), common.ErrNilPointer, "Should error correctly when nil websocket")
	s := &subscription.Subscription{Key: 42, Channel: subscription.TickerChannel}
	require.NoError(t, w.AddSubscriptions(nil, s), "Adding first subscription must not error")
	assert.Same(t, s, w.GetSubscription(42), "Get Subscription should retrieve the same subscription")
	assert.ErrorIs(t, w.AddSubscriptions(nil, s), subscription.ErrDuplicate, "Adding same subscription should return error")
	assert.Equal(t, subscription.SubscribingState, s.State(), "Should set state to Subscribing")

	err := w.RemoveSubscriptions(nil, s)
	require.NoError(t, err, "RemoveSubscriptions must not error")
	assert.Nil(t, w.GetSubscription(42), "Remove should have removed the sub")
	assert.Equal(t, subscription.UnsubscribedState, s.State(), "Should set state to Unsubscribed")

	require.NoError(t, s.SetState(subscription.ResubscribingState), "SetState must not error")
	require.NoError(t, w.AddSubscriptions(nil, s), "Adding first subscription must not error")
	assert.Equal(t, subscription.ResubscribingState, s.State(), "Should not change resubscribing state")
}

// TestSuccessfulSubscriptions tests adding, getting and removing subscriptions
func TestSuccessfulSubscriptions(t *testing.T) {
	t.Parallel()
	w := new(Manager) // Do not use NewManager; We want to exercise w.subs == nil
	assert.ErrorIs(t, (*Manager)(nil).AddSuccessfulSubscriptions(nil, nil), common.ErrNilPointer, "Should error correctly when nil websocket")
	c := &subscription.Subscription{Key: 42, Channel: subscription.TickerChannel}
	require.NoError(t, w.AddSuccessfulSubscriptions(nil, c), "Adding first subscription must not error")
	assert.Same(t, c, w.GetSubscription(42), "Get Subscription should retrieve the same subscription")
	assert.ErrorIs(t, w.AddSuccessfulSubscriptions(nil, c), subscription.ErrInStateAlready, "Adding subscription in same state should return error")
	require.NoError(t, c.SetState(subscription.SubscribingState), "SetState must not error")
	assert.ErrorIs(t, w.AddSuccessfulSubscriptions(nil, c), subscription.ErrDuplicate, "Adding same subscription should return error")

	err := w.RemoveSubscriptions(nil, c)
	require.NoError(t, err, "RemoveSubscriptions must not error")
	assert.Nil(t, w.GetSubscription(42), "Remove should have removed the sub")
	assert.ErrorIs(t, w.RemoveSubscriptions(nil, c), subscription.ErrNotFound, "Should error correctly when not found")
	assert.ErrorIs(t, (*Manager)(nil).RemoveSubscriptions(nil, nil), common.ErrNilPointer, "Should error correctly when nil websocket")
	w.subscriptions = nil
	assert.ErrorIs(t, w.RemoveSubscriptions(nil, c), common.ErrNilPointer, "Should error correctly when nil websocket")
}

// TestGetSubscription logic test
func TestGetSubscription(t *testing.T) {
	t.Parallel()
	assert.Nil(t, (*Manager).GetSubscription(nil, "imaginary"), "GetSubscription on a nil Websocket should return nil")
	assert.Nil(t, (&Manager{}).GetSubscription("empty"), "GetSubscription on a Websocket with no sub store should return nil")
	w := NewManager()
	assert.Nil(t, w.GetSubscription(nil), "GetSubscription with a nil key should return nil")
	s := &subscription.Subscription{Key: 42, Channel: "hello3"}
	require.NoError(t, w.AddSubscriptions(nil, s), "AddSubscriptions must not error")
	assert.Same(t, s, w.GetSubscription(42), "GetSubscription should delegate to the store")
}

// TestGetSubscriptions logic test
func TestGetSubscriptions(t *testing.T) {
	t.Parallel()
	assert.Nil(t, (*Manager).GetSubscriptions(nil), "GetSubscription on a nil Websocket should return nil")
	assert.Nil(t, (&Manager{}).GetSubscriptions(), "GetSubscription on a Websocket with no sub store should return nil")
	w := NewManager()
	s := subscription.List{
		{Key: 42, Channel: "hello3"},
		{Key: 45, Channel: "hello4"},
	}
	err := w.AddSubscriptions(nil, s...)
	require.NoError(t, err, "AddSubscriptions must not error")
	assert.ElementsMatch(t, s, w.GetSubscriptions(), "GetSubscriptions should return the correct channel details")
}

func TestCheckSubscriptions(t *testing.T) {
	t.Parallel()
	ws := Manager{}
	err := ws.checkSubscriptions(nil, nil)
	assert.ErrorIs(t, err, common.ErrNilPointer, "checkSubscriptions should error correctly on nil w.subscriptions")
	assert.ErrorContains(t, err, "Websocket.subscriptions", "checkSubscriptions should error giving context correctly on nil w.subscriptions")

	ws.subscriptions = subscription.NewStore()
	err = ws.checkSubscriptions(nil, nil)
	assert.NoError(t, err, "checkSubscriptions should not error on a nil list")

	ws.MaxSubscriptionsPerConnection = 1

	err = ws.checkSubscriptions(nil, subscription.List{{}})
	assert.NoError(t, err, "checkSubscriptions should not error when subscriptions is empty")

	ws.subscriptions = subscription.NewStore()
	err = ws.checkSubscriptions(nil, subscription.List{{}, {}})
	assert.ErrorIs(t, err, errSubscriptionsExceedsLimit, "checkSubscriptions should error correctly")

	ws.MaxSubscriptionsPerConnection = 2

	ws.subscriptions = subscription.NewStore()
	err = ws.subscriptions.Add(&subscription.Subscription{Key: 42, Channel: "test"})
	require.NoError(t, err, "Add subscription must not error")
	err = ws.checkSubscriptions(nil, subscription.List{{Key: 42, Channel: "test"}})
	assert.ErrorIs(t, err, subscription.ErrDuplicate, "checkSubscriptions should error correctly")

	err = ws.checkSubscriptions(nil, subscription.List{{}})
	assert.NoError(t, err, "checkSubscriptions should not error")

	ws.subscriptions = subscription.NewStore()
	conn := &connection{}
	ws.connections = map[Connection]*websocket{
		conn: {},
	}
	err = ws.checkSubscriptions(conn, subscription.List{{}})
	assert.ErrorContains(t, err, "nil pointer: Websocket.subscriptions", "nil store for a specific connection should error correctly")

	t.Run("effective connection subscription limit", func(t *testing.T) {
		t.Parallel()
		// Each row's limits leave the connection with a limit of 2
		for _, tc := range []struct {
			name             string
			managerLimit     int
			maxSubscriptions int
		}{
			{"setup limit above manager limit", 1, 2},
			{"setup limit below manager limit", 4, 2},
			{"no manager limit", 0, 2},
			{"no setup limit", 2, 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				m := NewManager()
				m.useMultiConnectionManagement = true
				m.MaxSubscriptionsPerConnection = tc.managerLimit
				conn := &fakeConnection{subscriptions: subscription.NewStore()}
				m.trackConnection(conn, &websocket{setup: &ConnectionSetup{MaxSubscriptions: tc.maxSubscriptions}, subscriptions: subscription.NewStore()})

				err := m.checkSubscriptions(conn, subscription.List{{Channel: "one"}, {Channel: "two"}})
				assert.NoError(t, err, "checkSubscriptions should allow up to the connection subscription limit")

				err = m.checkSubscriptions(conn, subscription.List{{Channel: "one"}, {Channel: "two"}, {Channel: "three"}})
				assert.ErrorIs(t, err, errSubscriptionsExceedsLimit, "checkSubscriptions should error past the connection subscription limit")

				require.NoError(t, conn.subscriptions.Add(&subscription.Subscription{Channel: "existing"}), "Add must not error")
				err = m.checkSubscriptions(conn, subscription.List{{Channel: "one"}})
				assert.NoError(t, err, "checkSubscriptions should allow subscriptions filling an occupied connection to its limit")

				err = m.checkSubscriptions(conn, subscription.List{{Channel: "one"}, {Channel: "two"}})
				assert.ErrorIs(t, err, errSubscriptionsExceedsLimit, "checkSubscriptions should count the connection's subscriptions against its limit")
			})
		}
	})

	held := &subscription.Subscription{Key: 42, Channel: "held"}
	require.NoError(t, held.SetState(subscription.ResubscribingState), "SetState must not error")
	equal := &subscription.Subscription{Key: 42, Channel: "held"}
	require.NoError(t, equal.SetState(subscription.ResubscribingState), "SetState must not error")
	for _, tc := range []struct {
		name     string
		subs     subscription.List
		err      error
		contains string
	}{
		{name: "held subscription at the limit", subs: subscription.List{held}},
		{name: "repeated held subscription at the limit", subs: subscription.List{held, held}},
		{name: "equal subscription with another instance above the limit", subs: subscription.List{equal}, err: errSubscriptionsExceedsLimit, contains: "incoming subscriptions: 1"},
		{name: "held and new subscriptions above the limit", subs: subscription.List{held, {Key: 43}}, err: errSubscriptionsExceedsLimit, contains: "incoming subscriptions: 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := Manager{MaxSubscriptionsPerConnection: 1, subscriptions: subscription.NewStore()}
			require.NoError(t, m.subscriptions.Add(held), "Add must not error")
			err := m.checkSubscriptions(nil, tc.subs)
			if tc.err == nil {
				assert.NoError(t, err, "checkSubscriptions should not error")
				return
			}
			assert.ErrorIs(t, err, tc.err, "checkSubscriptions should return the expected error")
			assert.ErrorContains(t, err, tc.contains, "checkSubscriptions should report the incoming count")
		})
	}

	t.Run("subscription held by a managed connection at the limit", func(t *testing.T) {
		t.Parallel()
		m, conn := newManagedSubscriptionTestManager(t)
		m.MaxSubscriptionsPerConnection = 1
		sub := &subscription.Subscription{Key: 42, Channel: "held"}
		require.NoError(t, conn.Subscriptions().Add(sub), "Add must not error")
		assert.NoError(t, m.checkSubscriptions(conn, subscription.List{sub}), "checkSubscriptions should not count a subscription the connection already holds")
		assert.ErrorIs(t, m.checkSubscriptions(conn, subscription.List{{Key: 43}}), errSubscriptionsExceedsLimit, "checkSubscriptions should error for a new subscription")
	})
}

func TestUpdateChannelSubscriptions(t *testing.T) {
	t.Parallel()

	ws := NewManager()
	store := subscription.NewStore()
	err := ws.updateChannelSubscriptions(t.Context(), store, subscription.List{{Channel: "test"}})
	require.ErrorIs(t, err, common.ErrNilPointer)
	require.Zero(t, store.Len())

	ws.Subscriber = func(subs subscription.List) error {
		for _, sub := range subs {
			if err := store.Add(sub); err != nil {
				return err
			}
		}
		return nil
	}

	ws.subscriptions = store
	err = ws.updateChannelSubscriptions(t.Context(), store, subscription.List{{Channel: "test"}})
	require.NoError(t, err)
	require.Equal(t, 1, store.Len())

	err = ws.updateChannelSubscriptions(t.Context(), store, subscription.List{})
	require.ErrorIs(t, err, common.ErrNilPointer)

	ws.Unsubscriber = func(subs subscription.List) error {
		for _, sub := range subs {
			if err := store.Remove(sub); err != nil {
				return err
			}
		}
		return nil
	}

	err = ws.updateChannelSubscriptions(t.Context(), store, subscription.List{})
	require.NoError(t, err)
	require.Zero(t, store.Len())
}

func TestInitSubscriptionStore(t *testing.T) {
	t.Parallel()

	t.Run("GlobalStore", func(t *testing.T) {
		t.Parallel()

		manager := &Manager{}
		store := manager.initSubscriptionStore(nil)

		require.NotNil(t, store, "global subscription store must be initialised")
		assert.Same(t, store, manager.subscriptions, "global subscription store should be retained on the manager")
	})

	t.Run("ManagedConnectionStore", func(t *testing.T) {
		t.Parallel()

		manager, conn := newManagedSubscriptionTestManagerWithStore(t, nil)
		require.Nil(t, manager.connectionManager[0].subscriptions, "managed websocket store must start nil for this test")

		store := manager.initSubscriptionStore(conn)

		require.NotNil(t, store, "managed connection store must be initialised")
		assert.Same(t, store, manager.connectionManager[0].subscriptions, "managed websocket should retain the initialised store")
		assert.NotSame(t, store, manager.subscriptions, "managed connection should keep an isolated subscription store")
	})
}

func currySimpleSub(w *Manager) func(subscription.List) error {
	return func(subs subscription.List) error {
		return w.AddSuccessfulSubscriptions(nil, subs...)
	}
}

func currySimpleSubConn(w *Manager) func(context.Context, Connection, subscription.List) error {
	return func(_ context.Context, conn Connection, subs subscription.List) error {
		return w.AddSuccessfulSubscriptions(conn, subs...)
	}
}

func currySimpleUnsub(w *Manager) func(subscription.List) error {
	return func(unsubs subscription.List) error {
		return w.RemoveSubscriptions(nil, unsubs...)
	}
}

func currySimpleUnsubConn(w *Manager) func(context.Context, Connection, subscription.List) error {
	return func(_ context.Context, conn Connection, unsubs subscription.List) error {
		return w.RemoveSubscriptions(conn, unsubs...)
	}
}

func newManagedSubscriptionTestManagerWithStore(t *testing.T, store *subscription.Store) (*Manager, Connection) {
	t.Helper()

	manager := NewManager()
	setup := newDefaultSetup()
	setup.UseMultiConnectionManagement = true
	require.NoError(t, manager.Setup(setup))

	ws := &websocket{
		setup: &ConnectionSetup{
			URL: "wss://managed-subscriptions.test/ws",
			Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
				return manager.AddSuccessfulSubscriptions(conn, subs...)
			},
			Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
				return manager.RemoveSubscriptions(conn, subs...)
			},
		},
		subscriptions: store,
	}
	conn := &connection{
		URL:           ws.setup.URL,
		subscriptions: subscription.NewStore(),
	}

	manager.connectionManagerMu.Lock()
	manager.connectionManager = append(manager.connectionManager, ws)
	manager.connections[conn] = ws
	ws.connections = []Connection{conn}
	manager.connectionManagerMu.Unlock()

	return manager, conn
}

func newManagedSubscriptionTestManager(t *testing.T) (*Manager, Connection) {
	t.Helper()
	return newManagedSubscriptionTestManagerWithStore(t, subscription.NewStore())
}

func startSubscriptionReaders(manager *Manager) func() {
	done := make(chan struct{})
	var wg sync.WaitGroup
	var once sync.Once
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
					_ = manager.GetSubscription("missing")
					_ = manager.GetSubscriptions()
				}
			}
		})
	}

	return func() {
		once.Do(func() {
			close(done)
			wg.Wait()
		})
	}
}

func runConcurrentSubscriptionOps(t *testing.T, workers int, op func(int) error) {
	t.Helper()

	start := make(chan struct{})
	errs := make(chan error, workers)
	var wg sync.WaitGroup

	for i := range workers {
		wg.Go(func() {
			<-start
			errs <- op(i)
		})
	}

	close(start)
	wg.Wait()
	close(errs)

	for err := range errs {
		require.NoError(t, err)
	}
}

func newConcurrentSubscription(channel string, index int) *subscription.Subscription {
	name := fmt.Sprintf("%s-%d", channel, index)
	return &subscription.Subscription{
		Key:     name,
		Channel: name,
	}
}

func TestExportedManagedSubscriptionFunctionsConcurrent(t *testing.T) {
	t.Parallel()

	const workers = 32

	t.Run("AddSubscriptions", func(t *testing.T) {
		t.Parallel()

		manager, conn := newManagedSubscriptionTestManager(t)
		stopReaders := startSubscriptionReaders(manager)
		defer stopReaders()

		subs := make(subscription.List, workers)
		for i := range workers {
			subs[i] = newConcurrentSubscription("add", i)
		}

		runConcurrentSubscriptionOps(t, workers, func(i int) error {
			return manager.AddSubscriptions(conn, subs[i])
		})

		stopReaders()

		require.Len(t, manager.GetSubscriptions(), workers)
		for _, sub := range subs {
			require.Same(t, sub, manager.GetSubscription(sub))
			assert.Equal(t, subscription.SubscribingState, sub.State())
		}
	})

	t.Run("AddSuccessfulSubscriptions", func(t *testing.T) {
		t.Parallel()

		manager, conn := newManagedSubscriptionTestManager(t)
		stopReaders := startSubscriptionReaders(manager)
		defer stopReaders()

		subs := make(subscription.List, workers)
		for i := range workers {
			subs[i] = newConcurrentSubscription("success", i)
		}

		runConcurrentSubscriptionOps(t, workers, func(i int) error {
			return manager.AddSuccessfulSubscriptions(conn, subs[i])
		})

		stopReaders()

		require.Len(t, manager.GetSubscriptions(), workers)
		for _, sub := range subs {
			require.Same(t, sub, manager.GetSubscription(sub))
			assert.Equal(t, subscription.SubscribedState, sub.State())
		}
	})

	t.Run("RemoveSubscriptions", func(t *testing.T) {
		t.Parallel()

		manager, conn := newManagedSubscriptionTestManager(t)
		subs := make(subscription.List, workers)
		for i := range workers {
			subs[i] = newConcurrentSubscription("remove", i)
		}
		require.NoError(t, manager.AddSuccessfulSubscriptions(conn, subs...))

		stopReaders := startSubscriptionReaders(manager)
		defer stopReaders()

		runConcurrentSubscriptionOps(t, workers, func(i int) error {
			return manager.RemoveSubscriptions(conn, subs[i])
		})

		stopReaders()

		assert.Empty(t, manager.GetSubscriptions())
		for _, sub := range subs {
			assert.Nil(t, manager.GetSubscription(sub))
			assert.Equal(t, subscription.UnsubscribedState, sub.State())
		}
	})

	t.Run("SubscribeToChannels", func(t *testing.T) {
		t.Parallel()

		manager, conn := newManagedSubscriptionTestManager(t)
		stopReaders := startSubscriptionReaders(manager)
		defer stopReaders()

		subs := make(subscription.List, workers)
		for i := range workers {
			subs[i] = newConcurrentSubscription("subscribe", i)
		}

		runConcurrentSubscriptionOps(t, workers, func(i int) error {
			return manager.SubscribeToChannels(t.Context(), conn, subscription.List{subs[i]})
		})

		stopReaders()

		require.Len(t, manager.GetSubscriptions(), workers)
		for _, sub := range subs {
			require.Same(t, sub, manager.GetSubscription(sub))
			assert.Equal(t, subscription.SubscribedState, sub.State())
		}
	})

	t.Run("UnsubscribeChannels", func(t *testing.T) {
		t.Parallel()

		manager, conn := newManagedSubscriptionTestManager(t)
		subs := make(subscription.List, workers)
		for i := range workers {
			subs[i] = newConcurrentSubscription("unsubscribe", i)
		}
		require.NoError(t, manager.AddSuccessfulSubscriptions(conn, subs...))

		stopReaders := startSubscriptionReaders(manager)
		defer stopReaders()

		runConcurrentSubscriptionOps(t, workers, func(i int) error {
			return manager.UnsubscribeChannels(t.Context(), conn, subscription.List{subs[i]})
		})

		stopReaders()

		assert.Empty(t, manager.GetSubscriptions())
		for _, sub := range subs {
			assert.Nil(t, manager.GetSubscription(sub))
			assert.Equal(t, subscription.UnsubscribedState, sub.State())
		}
	})
}

func TestManagedSubscriptionGettersConcurrentStoreInit(t *testing.T) {
	t.Parallel()

	const workers = 32

	manager, conn := newManagedSubscriptionTestManagerWithStore(t, nil)
	stopReaders := startSubscriptionReaders(manager)
	defer stopReaders()

	subs := make(subscription.List, workers)
	for i := range workers {
		subs[i] = newConcurrentSubscription("initialise", i)
	}

	runConcurrentSubscriptionOps(t, workers, func(i int) error {
		return manager.AddSuccessfulSubscriptions(conn, subs[i])
	})

	stopReaders()

	require.Len(t, manager.GetSubscriptions(), workers)
	for _, sub := range subs {
		require.Same(t, sub, manager.GetSubscription(sub))
	}
}

func TestFlushChannelsConcurrentReaders(t *testing.T) {
	t.Parallel()

	manager, conn := newManagedSubscriptionTestManager(t)
	manager.setEnabled(true)
	manager.setState(connectedState)
	manager.MaxSubscriptionsPerConnection = 2

	expected := subscription.List{
		newConcurrentSubscription("flush", 0),
		newConcurrentSubscription("flush", 1),
	}
	manager.connectionManager[0].setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) {
		return expected, nil
	}

	stopReaders := startSubscriptionReaders(manager)
	defer stopReaders()

	runConcurrentSubscriptionOps(t, 8, func(int) error {
		return manager.FlushChannels(t.Context())
	})

	stopReaders()

	require.Len(t, manager.GetSubscriptions(), len(expected))
	require.Len(t, conn.Subscriptions().List(), len(expected))
	for _, sub := range expected {
		require.Same(t, sub, manager.GetSubscription(sub))
	}
}

func TestFlushChannels(t *testing.T) {
	t.Parallel()
	// Enabled pairs/setup system

	dodgyWs := Manager{}
	err := dodgyWs.FlushChannels(t.Context())
	assert.ErrorIs(t, err, ErrWebsocketNotEnabled, "FlushChannels should error correctly")

	dodgyWs.setEnabled(true)
	err = dodgyWs.FlushChannels(t.Context())
	assert.ErrorIs(t, err, ErrNotConnected, "FlushChannels should error correctly")

	newgen := GenSubs{EnabledPairs: []currency.Pair{
		currency.NewPair(currency.BTC, currency.AUD),
		currency.NewBTCUSDT(),
	}}

	w := NewManager()
	var cleanupMonitors sync.Once
	cleanupW := func() {
		cleanupMonitors.Do(func() { cleanupManagerMonitors(t, w) })
	}
	t.Cleanup(cleanupW)
	w.exchangeName = "test"
	w.connector = noopConnect
	w.Subscriber = newgen.SUBME
	w.Unsubscriber = newgen.UNSUBME
	w.trafficTimeout = time.Minute

	w.setEnabled(true)
	w.setState(connectedState)

	// Allow subscribe and unsubscribe feature set, without these the tests will call shutdown and connect.
	w.features.Subscribe = true
	w.features.Unsubscribe = true

	// Disable pair and flush system
	newgen.EnabledPairs = []currency.Pair{currency.NewPair(currency.BTC, currency.AUD)}
	w.GenerateSubs = func(context.Context) (subscription.List, error) { return subscription.List{{Channel: "test"}}, nil }

	require.ErrorIs(t, w.FlushChannels(t.Context()), ErrSubscriptionsNotAdded, "FlushChannels must error correctly on no subscriptions added")

	w.Subscriber = func(subs subscription.List) error {
		for _, sub := range subs {
			if err := w.subscriptions.Add(sub); err != nil {
				return err
			}
		}
		return nil
	}

	require.NoError(t, w.FlushChannels(t.Context()), "FlushChannels must not error")

	w.GenerateSubs = func(context.Context) (subscription.List, error) { return nil, errDastardlyReason } // error on generateSubs
	err = w.FlushChannels(t.Context())                                                                   // error on full subscribeToChannels
	assert.ErrorIs(t, err, errDastardlyReason, "FlushChannels should error correctly on GenerateSubs")

	w.GenerateSubs = func(context.Context) (subscription.List, error) { return nil, nil } // No subs to sub

	require.ErrorIs(t, w.FlushChannels(t.Context()), ErrSubscriptionsNotRemoved)

	w.Unsubscriber = func(subs subscription.List) error {
		for _, sub := range subs {
			if err := w.subscriptions.Remove(sub); err != nil {
				return err
			}
		}
		return nil
	}
	assert.NoError(t, w.FlushChannels(t.Context()), "FlushChannels should not error")

	w.GenerateSubs = newgen.generateSubs
	subs, err := w.GenerateSubs(t.Context())
	require.NoError(t, err, "GenerateSubs must not error")
	require.NoError(t, w.AddSubscriptions(nil, subs...), "AddSubscriptions must not error")
	err = w.FlushChannels(t.Context())
	assert.NoError(t, err, "FlushChannels should not error")

	w.GenerateSubs = newgen.generateSubs
	w.subscriptions = subscription.NewStore()
	err = w.subscriptions.Add(&subscription.Subscription{
		Key:     41,
		Channel: "match channel",
		Pairs:   currency.Pairs{currency.NewPair(currency.BTC, currency.AUD)},
	})
	require.NoError(t, err, "AddSubscription must not error")
	err = w.subscriptions.Add(&subscription.Subscription{
		Key:     42,
		Channel: "unsub channel",
		Pairs:   currency.Pairs{currency.NewPair(currency.THETA, currency.USDT)},
	})
	require.NoError(t, err, "AddSubscription must not error")

	err = w.FlushChannels(t.Context())
	assert.NoError(t, err, "FlushChannels should not error")

	w.setState(connectedState)
	err = w.FlushChannels(t.Context())
	assert.NoError(t, err, "FlushChannels should not error")

	// Multi connection management
	w.useMultiConnectionManagement = true
	mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler) }))
	t.Cleanup(cleanupW)

	w.subscriptions = subscription.NewStore()

	amazingCandidate := &ConnectionSetup{
		URL: "ws" + mock.URL[len("http"):] + "/ws",
		Connector: func(ctx context.Context, conn Connection) error {
			return conn.Dial(ctx, dialer, nil, nil)
		},
		GenerateSubscriptions: newgen.generateSubs,
		Subscriber:            func(context.Context, Connection, subscription.List) error { return nil },
		Unsubscriber:          func(context.Context, Connection, subscription.List) error { return nil },
		Handler:               func(context.Context, Connection, []byte) error { return nil },
	}
	require.NoError(t, w.SetupNewConnection(amazingCandidate))
	require.ErrorIs(t, w.FlushChannels(t.Context()), ErrSubscriptionsNotAdded, "Must error when no subscriptions are added to the subscription store")

	w.connectionManager[0].setup.Subscriber = func(ctx context.Context, c Connection, s subscription.List) error {
		return currySimpleSubConn(w)(ctx, c, s)
	}
	require.NoError(t, w.FlushChannels(t.Context()), "FlushChannels must not error")

	// Forces full connection cycle (shutdown, connect, subscribe). This will also start monitoring routines.
	w.features.Subscribe = false
	require.NoError(t, w.FlushChannels(t.Context()), "FlushChannels must not error")
	// Unsubscribe what's already subscribed. No subscriptions left over, which then forces the shutdown and removal
	// of the connection from management.
	w.features.Subscribe = true
	w.connectionManager[0].setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return nil, nil }
	require.ErrorIs(t, w.FlushChannels(t.Context()), ErrSubscriptionsNotRemoved, "Must error when no subscriptions are removed from subscription store")

	w.connectionManager[0].setup.Unsubscriber = func(ctx context.Context, c Connection, s subscription.List) error {
		return currySimpleUnsubConn(w)(ctx, c, s)
	}
	require.NoError(t, w.FlushChannels(t.Context()), "FlushChannels must not error")

	t.Run("optional setup that fails to connect", func(t *testing.T) {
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

		retryDue(m, optional)
		publicSubs = publicSubs[:1]
		require.NoError(t, m.FlushChannels(t.Context()), "FlushChannels must not fail for a due optional setup's failure")
		assert.Equal(t, int32(2), accountGenerations.Load(), "FlushChannels should retry a due optional setup")
		assert.Nil(t, public.subscriptions.Get(publicSub), "FlushChannels should flush the setups after a failed optional one")
		assert.Equal(t, 2, optional.retryFailures, "FlushChannels should count the optional setup's failure")
		assert.True(t, m.IsConnected(), "FlushChannels should leave the other connections up")

		generationFails.Store(true)
		retryDue(m, optional)
		publicSubs = append(publicSubs, publicSub)
		require.NoError(t, m.FlushChannels(t.Context()), "FlushChannels must not fail for a due optional setup's failure to generate its subscriptions")
		assert.Equal(t, int32(3), accountGenerations.Load(), "FlushChannels should generate a due optional setup's subscriptions")
		assert.NotNil(t, public.subscriptions.Get(publicSub), "FlushChannels should flush the setups after an optional one that failed to generate its subscriptions")
		assert.Equal(t, 3, optional.retryFailures, "FlushChannels should count an optional setup's failure to generate its subscriptions")
	})

	t.Run("connected optional setup", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleTestServer(t)
		errAccountSubscribe, errPublicGeneration := errors.New("account subscribe failed"), errors.New("public generation failed")
		errPublicSubscribe := errors.New("public subscribe failed")
		var accountGenerationErr, publicGenerationErr error
		accountSubs := subscription.List{{Channel: "account"}}
		var m *Manager
		account := lifecycleTestSetup(&m, wsURL, "account", dial, func(context.Context) (subscription.List, error) {
			if accountGenerationErr != nil {
				return nil, accountGenerationErr
			}
			return accountSubs.Clone(), nil
		})
		account.Optional = true
		publicSub, laterPublicSub := &subscription.Subscription{Channel: "public"}, &subscription.Subscription{Channel: "later"}
		var publicSubs subscription.List
		publicSetup := lifecycleTestSetup(&m, wsURL, "public", dial, func(context.Context) (subscription.List, error) {
			return publicSubs.Clone(), publicGenerationErr
		})
		m = newLifecycleTestManager(t, account, publicSetup)
		refuseChannel(m, account, "account two", func() error { return errAccountSubscribe })
		refuseChannel(m, publicSetup, "last", func() error { return errPublicSubscribe })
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

		accountGenerationErr = nil
		accountSubs = subscription.List{{Channel: "account"}, {Channel: "account two"}}
		publicSubs = subscription.List{{Channel: "first"}, publicSub, laterPublicSub}
		assert.ErrorIs(t, m.FlushChannels(t.Context()), errAccountSubscribe, "FlushChannels should report a connected optional setup's failure to subscribe")
		assert.NotNil(t, public.subscriptions.Get(laterPublicSub), "FlushChannels should flush the setups after a connected optional one that failed to subscribe")
		assert.Equal(t, accountConnections, m.snapshotManagedConnections(optional), "FlushChannels should leave a connected optional setup's connections up after a failure to subscribe")

		accountGenerationErr, publicGenerationErr = errDastardlyReason, errPublicGeneration
		err := m.FlushChannels(t.Context())
		assert.ErrorIs(t, err, errPublicGeneration, "FlushChannels should return a required setup's failure to generate its subscriptions")
		assert.ErrorIs(t, err, errDastardlyReason, "FlushChannels should keep an earlier optional setup's failure beside a required setup's failure to generate")

		publicGenerationErr = nil
		publicSubs = subscription.List{{Channel: "first"}, publicSub, laterPublicSub, {Channel: "last"}}
		err = m.FlushChannels(t.Context())
		assert.ErrorIs(t, err, errPublicSubscribe, "FlushChannels should return a required setup's failure to subscribe")
		assert.ErrorIs(t, err, errDastardlyReason, "FlushChannels should keep an earlier optional setup's failure beside a required setup's failure to subscribe")
	})

	t.Run("continues past refused subscriptions", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleTestServer(t)
		errRefused, errOptionalRefused := errors.New("subscriptions refused"), errors.New("optional subscriptions refused")
		var firstSubs, secondSubs, optionalSubs subscription.List
		var firstDialFails atomic.Bool
		var m *Manager
		first := lifecycleTestSetup(&m, wsURL, "first", refusingDial(dial, firstDialFails.Load), func(context.Context) (subscription.List, error) { return firstSubs.Clone(), nil })
		optional := lifecycleTestSetup(&m, wsURL, "optional", dial, func(context.Context) (subscription.List, error) { return optionalSubs.Clone(), nil })
		optional.Optional = true
		m = newLifecycleTestManager(t, first, lifecycleTestSetup(&m, wsURL, "second", dial, func(context.Context) (subscription.List, error) {
			return secondSubs.Clone(), nil
		}), optional)
		refuseChannel(m, first, "first added", func() error { return errRefused })
		refuseChannel(m, optional, "optional added", func() error { return errOptionalRefused })
		firstWs, secondWs := m.connectionManager[0], m.connectionManager[1]
		firstSubs, secondSubs, optionalSubs = channelSubscriptions("first"), channelSubscriptions("second"), channelSubscriptions("optional")
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")

		added := &subscription.Subscription{Channel: "second added"}
		firstSubs, optionalSubs = channelSubscriptions("first", "first added"), channelSubscriptions("optional", "optional added")
		secondSubs = subscription.List{{Channel: "second"}, added}
		err := m.FlushChannels(t.Context())
		assert.ErrorIs(t, err, errRefused, "FlushChannels should return a setup's refused subscriptions")
		assert.ErrorIs(t, err, errOptionalRefused, "FlushChannels should return a later optional setup's refused subscriptions beside an earlier setup's")
		assert.NotNil(t, secondWs.subscriptions.Get(added), "FlushChannels should flush the setups after one whose subscriptions were refused")

		cancelled, cancel := context.WithCancel(t.Context())
		cancel()
		secondSubs = subscription.List{{Channel: "second"}}
		assert.ErrorIs(t, m.FlushChannels(cancelled), context.Canceled, "FlushChannels should return its context's error")
		assert.NotNil(t, secondWs.subscriptions.Get(added), "FlushChannels should leave the setups it has not reached once its context is cancelled")

		firstDialFails.Store(true)
		m.m.Lock()
		require.NoError(t, m.retireConnections(firstWs, m.snapshotManagedConnections(firstWs)), "retireConnections must not error")
		m.m.Unlock()
		later := &subscription.Subscription{Channel: "second later"}
		secondSubs = subscription.List{{Channel: "second"}, added, later}
		err = m.FlushChannels(t.Context())
		assert.ErrorIs(t, err, errDastardlyReason, "FlushChannels should return a setup's failure to connect")
		assert.ErrorIs(t, err, common.ErrFatal, "FlushChannels should report a failure to connect as fatal")
		assert.Nil(t, secondWs.subscriptions.Get(later), "FlushChannels should stop at a setup whose connection cannot be made")
	})

	errLaterGeneration := errors.New("later generation failed")
	for _, tc := range []struct {
		name                 string
		holdsConnection      bool
		generationError      error
		connector            func(context.Context, Connection) error
		failsLogin           bool
		subscriber           func(context.Context, Connection, subscription.List) error
		cancelsFlush         bool
		laterGenerationError error
		wantErrs             []error
		flushesLaterSetups   bool
	}{
		{
			name:               "subscription error carries on to later setups",
			holdsConnection:    true,
			subscriber:         func(context.Context, Connection, subscription.List) error { return errDastardlyReason },
			wantErrs:           []error{errDastardlyReason},
			flushesLaterSetups: true,
		},
		{
			name:               "failed login carries on to later setups",
			generationError:    ErrSubscriptionPartial,
			failsLogin:         true,
			wantErrs:           []error{ErrSubscriptionPartial, errDastardlyReason, errFailedToAuthenticate},
			flushesLaterSetups: true,
		},
		{
			name:            "fatal connection error stops later setups",
			generationError: ErrSubscriptionPartial,
			connector:       func(context.Context, Connection) error { return errDastardlyReason },
			wantErrs:        []error{ErrSubscriptionPartial, errDastardlyReason, common.ErrFatal},
		},
		{
			name:            "failed generation stops later setups",
			generationError: errDastardlyReason,
			wantErrs:        []error{errDastardlyReason},
		},
		{
			name:            "failed generation of a connected setup stops later setups",
			holdsConnection: true,
			generationError: errDastardlyReason,
			wantErrs:        []error{errDastardlyReason},
		},
		{
			name:                 "failed generation keeps earlier errors",
			generationError:      ErrSubscriptionPartial,
			failsLogin:           true,
			laterGenerationError: errLaterGeneration,
			wantErrs:             []error{ErrSubscriptionPartial, errDastardlyReason, errFailedToAuthenticate, errLaterGeneration},
		},
		{
			name:            "cancelled flush stops later setups after a failed subscription",
			holdsConnection: true,
			generationError: ErrSubscriptionPartial,
			subscriber:      func(context.Context, Connection, subscription.List) error { return errDastardlyReason },
			cancelsFlush:    true,
			wantErrs:        []error{ErrSubscriptionPartial, errDastardlyReason, context.Canceled},
		},
		{
			name:            "cancelled flush stops later setups after a successful subscription",
			holdsConnection: true,
			cancelsFlush:    true,
			wantErrs:        []error{context.Canceled},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			m := NewManager()
			m.setEnabled(true)
			m.setState(connectedState)
			m.useMultiConnectionManagement = true
			m.features.Subscribe = true
			m.features.Unsubscribe = true
			m.SetCanUseAuthenticatedEndpoints(true)

			failingSub := &subscription.Subscription{Channel: "failing"}
			healthySub := &subscription.Subscription{Channel: "healthy"}

			failingWS := &websocket{
				setup: &ConnectionSetup{
					URL: "wss://failing.example/ws",
					GenerateSubscriptions: func(context.Context) (subscription.List, error) {
						return subscription.List{failingSub}, tc.generationError
					},
					Connector:  tc.connector,
					Subscriber: tc.subscriber,
				},
				subscriptions: subscription.NewStore(),
			}
			// createConnectAndSubscribe refuses subscriptions without a subscriber before dialling
			if failingWS.setup.Subscriber == nil {
				failingWS.setup.Subscriber = func(_ context.Context, conn Connection, subs subscription.List) error {
					return m.AddSuccessfulSubscriptions(conn, subs...)
				}
			}
			wsURL, dialer, openConnections := newConnectionCountingServer(t)
			if tc.failsLogin {
				failingWS.setup.URL = wsURL
				failingWS.setup.Handler = func(context.Context, Connection, []byte) error { return nil }
				failingWS.setup.Connector = func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) }
				failingWS.setup.Authenticate = func(context.Context, Connection) error { return errDastardlyReason }
			}
			if tc.cancelsFlush {
				failingWS.setup.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
					cancel()
					if tc.subscriber != nil {
						return tc.subscriber(ctx, conn, subs)
					}
					return m.AddSuccessfulSubscriptions(conn, subs...)
				}
			}
			healthyWS := &websocket{
				setup: &ConnectionSetup{
					URL: "wss://healthy.example/ws",
					GenerateSubscriptions: func(context.Context) (subscription.List, error) {
						return subscription.List{healthySub}, tc.laterGenerationError
					},
					Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
						return m.AddSuccessfulSubscriptions(conn, subs...)
					},
				},
				subscriptions: subscription.NewStore(),
			}
			m.connectionManager = []*websocket{failingWS, healthyWS}

			if tc.holdsConnection {
				m.trackConnection(&fakeConnection{subscriptions: subscription.NewStore()}, failingWS)
			}
			healthyConn := &fakeConnection{subscriptions: subscription.NewStore()}
			m.trackConnection(healthyConn, healthyWS)

			err := m.FlushChannels(ctx)
			var readersDone atomic.Bool
			go func() {
				m.Wg.Wait()
				readersDone.Store(true)
			}()
			require.Eventually(t, func() bool {
				return openConnections.Load() == 0 && readersDone.Load()
			}, 5*time.Second, 10*time.Millisecond, "FlushChannels must close a failed login's connection and stop its reader")
			if tc.flushesLaterSetups {
				require.NotNil(t, healthyWS.subscriptions.Get(healthySub), "FlushChannels must continue through healthy setups after a failure")
				require.NotNil(t, healthyConn.Subscriptions().Get(healthySub), "healthy connection must record the subscribed channel")
			} else {
				assert.Nil(t, healthyWS.subscriptions.Get(healthySub), "FlushChannels should not flush later setups")
			}
			for _, want := range tc.wantErrs {
				assert.ErrorIsf(t, err, want, "FlushChannels should return an error wrapping %v", want)
			}
		})
	}

	t.Run("reports a lost setup restored when a flush connects it", func(t *testing.T) {
		t.Parallel()
		// The error rows fail the flush after it has reconnected "dropped", so its report must still go out
		for _, tc := range []struct {
			name          string
			optional      bool  // Makes the reconnected setup optional
			otherGenErr   error // Returned by the later setup's generator during the flush
			droppedGenErr error // Returned with the reconnected setup's subscriptions during the flush
			droppedSubErr error // Returned by the reconnected setup's subscriber during the flush
			errIs         error
		}{
			{name: "clean flush"},
			{name: "a later setup's partial generation error", otherGenErr: ErrSubscriptionPartial, errIs: ErrSubscriptionPartial},
			{name: "a later setup's fatal generation error", otherGenErr: errDastardlyReason, errIs: errDastardlyReason},
			{name: "the reconnected setup's own partial generation error", droppedGenErr: ErrSubscriptionPartial, errIs: ErrSubscriptionPartial},
			{name: "the reconnected setup's subscriber error", droppedSubErr: errDastardlyReason, errIs: errDastardlyReason},
			{name: "the reconnected optional setup's subscriber error", optional: true, droppedSubErr: errDastardlyReason, errIs: errDastardlyReason},
		} {
			t.Run(tc.name, func(t *testing.T) {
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
					var dropped, flushing atomic.Bool
					for _, filter := range []string{"kept", "dropped", "other"} {
						require.NoError(t, ws.SetupNewConnection(&ConnectionSetup{
							URL:           wsURL,
							MessageFilter: filter,
							Optional:      filter == "dropped" && tc.optional,
							Connector:     func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
							GenerateSubscriptions: func(context.Context) (subscription.List, error) {
								if filter == "dropped" && dropped.Load() {
									return nil, nil
								}
								if flushing.Load() {
									switch filter {
									case "other":
										return subscription.List{{Channel: filter}}, tc.otherGenErr
									case "dropped":
										return subscription.List{{Channel: filter}}, tc.droppedGenErr
									}
								}
								return subscription.List{{Channel: filter}}, nil
							},
							Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
								if filter == "dropped" && flushing.Load() && tc.droppedSubErr != nil {
									return tc.droppedSubErr
								}
								return ws.AddSuccessfulSubscriptions(conn, subs...)
							},
							Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
								return ws.RemoveSubscriptions(conn, subs...)
							},
							Handler: func(context.Context, Connection, []byte) error { return nil },
						}), "SetupNewConnection must not error")
					}
					reports := func() (lost, restored []any) {
						synctest.Wait()
						for len(ws.DataHandler.C) != 0 {
							switch report := (<-ws.DataHandler.C).Data.(type) {
							case ConnectionLost:
								lost = append(lost, report.MessageFilter)
							case ConnectionRestored:
								restored = append(restored, report.MessageFilter)
							}
						}
						return lost, restored
					}

					require.NoError(t, ws.Connect(t.Context()), "Connect must not error")
					dropped.Store(true) // Its next connect generates no subscriptions, so the reconnect leaves it without a connection
					ws.ReadMessageErrors <- fmt.Errorf("%w: first fault", errConnectionFault)
					lost, restored := reports()
					require.ElementsMatch(t, []any{"kept", "dropped", "other"}, lost, "every setup must be reported lost")
					require.ElementsMatch(t, []any{"kept", "other"}, restored, "only the setups holding a connection must be reported restored")

					time.Sleep(10 * time.Second)
					dropped.Store(false)
					flushing.Store(true)
					require.ErrorIs(t, ws.FlushChannels(t.Context()), tc.errIs, "FlushChannels must return the expected error")
					flushing.Store(false)
					require.Len(t, ws.DataHandler.C, 1, "one restore must be queued straight after the flush")
					up := requireConnectionReport[ConnectionRestored](t, ws)
					assert.Equal(t, "dropped", up.MessageFilter, "the flush should report the setup it reconnected")
					assert.Equal(t, 10*time.Second, up.Downtime, "the restore should count the time the setup was down")

					ws.ReadMessageErrors <- fmt.Errorf("%w: second fault", errConnectionFault)
					lost, restored = reports()
					assert.ElementsMatch(t, []any{"kept", "dropped", "other"}, lost, "every setup should be reported lost again")
					assert.ElementsMatch(t, []any{"kept", "dropped", "other"}, restored, "every setup should be reported restored again")
				})
			})
		}
	})

	t.Run("flushes an authenticated only setup only while authenticated endpoints can be used", func(t *testing.T) {
		t.Parallel()
		for _, tc := range authenticatedOnlyCases() {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				a, unchanged := tc.start(t)
				dials := a.dials.Load()
				a.adding.Store(true)
				a.m.SetCanUseAuthenticatedEndpoints(tc.authenticated)
				require.NoError(t, a.m.FlushChannels(t.Context()), "FlushChannels must not error")
				assert.ElementsMatch(t, subscribedStates("public", "added"), subscriptionStates(a.public.subscriptions), "FlushChannels should flush the public setup after the private one")
				publicConnections := a.m.snapshotManagedConnections(a.public)
				require.Len(t, publicConnections, 1, "the public setup must keep its connection")
				assert.ElementsMatch(t, subscribedStates("public", "added"), subscriptionStates(publicConnections[0].Subscriptions()), "FlushChannels should hold the public setup's subscriptions on its connection")
				if !tc.authenticated || tc.pending {
					unchanged(t, "FlushChannels without authentication or before the retry is due")
					return
				}
				wantDials := dials
				if !tc.connected {
					wantDials++
				}
				assert.Equal(t, wantDials, a.dials.Load(), "FlushChannels should dial an authenticated only setup with authentication only while it has no connection")
				assert.ElementsMatch(t, subscribedStates("private", "added"), subscriptionStates(a.private.subscriptions), "FlushChannels should subscribe both of the authenticated only setup's channels")
				privateConnections := a.m.snapshotManagedConnections(a.private)
				require.Len(t, privateConnections, 1, "FlushChannels must leave the authenticated only setup one connection")
				assert.ElementsMatch(t, subscribedStates("private", "added"), subscriptionStates(privateConnections[0].Subscriptions()), "FlushChannels should subscribe both of the authenticated only setup's channels on its connection")
				assert.Equal(t, wantAuthentications(tc.hookless), a.authentications.Load(), "the authenticated only setup's connection should be authenticated through its hook")
				assert.Zero(t, a.private.retryFailures, "FlushChannels should clear an authenticated only setup's failures once it connects")
			})
		}
	})

	t.Run("flushes an authenticated only setup by authentication when its turn comes", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name          string
			before, after bool
		}{
			{"authentication lost while flushing an earlier setup", true, false},
			{"authentication gained while flushing an earlier setup", false, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				wsURL, dial := lifecycleTestServer(t)
				var m *Manager
				var flushing atomic.Bool
				var dials, authentications atomic.Int32
				earlier := lifecycleTestSetup(&m, wsURL, "earlier", dial, func(context.Context) (subscription.List, error) {
					if flushing.Load() {
						m.SetCanUseAuthenticatedEndpoints(tc.after)
					}
					return subscription.List{{Channel: "earlier"}}, nil
				})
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
				m.SetCanUseAuthenticatedEndpoints(false)
				require.NoError(t, m.Connect(t.Context()), "Connect must not error")
				m.SetCanUseAuthenticatedEndpoints(tc.before)
				flushing.Store(true)
				require.NoError(t, m.FlushChannels(t.Context()), "FlushChannels must not error")
				if !tc.after {
					assert.Zero(t, dials.Load(), "FlushChannels should not dial an authenticated only setup once authenticated endpoints cannot be used")
					return
				}
				assert.Equal(t, int32(1), dials.Load(), "FlushChannels should dial an authenticated only setup once authenticated endpoints can be used")
				assert.Equal(t, int32(1), authentications.Load(), "FlushChannels should authenticate the authenticated only setup's connection")
			})
		}
	})

	for _, tc := range []struct {
		name string
		// added is whether the flush itself subscribed the resubscribed subscription, recorded whether the setup has it back
		// when the flush ends, copied whether what it has is a copy, and lost whether the connection is lost by then
		added, recorded, copied, lost bool
		err                           error
	}{
		{name: "keeps a connection open while its subscription is resubscribed"},
		{name: "keeps a connection open until its resubscribed subscription is back on it", recorded: true},
		{name: "keeps a connection open while its setup has a copy of its resubscribed subscription", recorded: true, copied: true},
		{name: "keeps a connection it opened open until its resubscribed subscription is back on it", added: true, recorded: true},
		{name: "leaves a connection lost while its subscription is resubscribed to the connection monitor", lost: true, err: errWebsocketIsDisconnected},
		{name: "leaves a connection lost before its resubscribed subscription is back on it to the connection monitor", recorded: true, lost: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleDropServer(t)
			first, second, third := &subscription.Subscription{Channel: "first"}, &subscription.Subscription{Channel: "second"}, &subscription.Subscription{Channel: "third"}
			wanted := subscription.List{first}
			var m *Manager
			var feeds *websocket
			var resubscribed Connection
			var resume func() error
			setup := lifecycleTestSetup(&m, wsURL, "feeds", dial, func(context.Context) (subscription.List, error) { return wanted, nil })
			setup.MaxSubscriptions = 1
			subscribe := setup.Subscriber
			setup.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
				if subs[0] == third && resume == nil {
					connections, i := m.snapshotManagedConnections(feeds), 0
					if tc.added {
						i = 1
					}
					resubscribed = connections[i]
					resume = pauseResubscription(t, m, resubscribed, tc.recorded, resubscribed.Subscriptions().List()...)
					if tc.lost {
						drop(t, resubscribed)
					}
				}
				if tc.copied {
					subs = subs.Clone()
				}
				return subscribe(ctx, conn, subs)
			}
			m = newLifecycleTestManager(t, setup)
			require.NoError(t, m.Connect(t.Context()), "Connect must not error")
			feeds = m.connectionManager[0]
			wanted = subscription.List{first, second, third}
			require.NoError(t, m.FlushChannels(t.Context()), "FlushChannels must not error")
			require.NotNil(t, resume, "FlushChannels must subscribe the added subscriptions")
			assert.Equal(t, tc.lost, isLost(resubscribed), "FlushChannels should leave the connection to the resubscription")
			require.ErrorIs(t, resume(), tc.err, "ResubscribeFromConnection must fail only on a lost connection")
			if tc.lost {
				wanted = channelSubscriptions("first", "second", "third")
				assert.False(t, m.observeConnection(t.Context(), time.NewTimer(time.Hour)), "observeConnection should keep monitoring")
			}
			assert.ElementsMatch(t, subscribedStates("first", "second", "third"), subscriptionStates(feeds.subscriptions), "the setup should hold each subscription")
			connections := m.snapshotManagedConnections(feeds)
			assert.Equal(t, [][]string{{"first"}, {"second"}, {"third"}}, connectionChannels(connections), "each subscription should be recorded on its connection")
			assert.False(t, slices.ContainsFunc(connections, isLost), "each connection should be up")
		})
	}
}

// fakeConnection is a minimal Connection implementation used in cleanup tests.
type fakeConnection struct {
	Connection
	subscriptions     *subscription.Store
	subscriptionsHook func()
	shutdownHook      func()
	shutdownCalled    bool
	shutdownErr       error
}

func (f *fakeConnection) Shutdown() error {
	f.shutdownCalled = true
	if f.shutdownHook != nil {
		f.shutdownHook()
	}
	return f.shutdownErr
}

func (f *fakeConnection) Subscriptions() *subscription.Store {
	if f.subscriptionsHook != nil {
		f.subscriptionsHook()
	}
	return f.subscriptions
}

func cleanupManagedConnectionReaders(t *testing.T, m *Manager, ws *websocket) {
	t.Helper()
	if m == nil || ws == nil {
		return
	}
	for _, conn := range m.snapshotManagedConnections(ws) {
		_ = conn.Shutdown()
	}
	resetManagerForNextConnectAttempt(t, m)
}

func TestApplyTrackedSubscriptions(t *testing.T) {
	t.Parallel()

	t.Run("NoTrackedSubscriptionsNoOp", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		conn := &fakeConnection{}
		require.NoError(t, m.applyTrackedSubscriptions(conn, nil))
	})

	t.Run("RecordsInManagerAndConnectionStores", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		sub := &subscription.Subscription{Channel: "tracked"}
		conn := &fakeConnection{subscriptions: subscription.NewStore()}
		ws := &websocket{setup: &ConnectionSetup{}, subscriptions: subscription.NewStore()}
		m.trackConnection(conn, ws)

		require.NoError(t, m.applyTrackedSubscriptions(conn, subscription.List{sub}))
		require.NotNil(t, ws.subscriptions.Get(sub), "tracked subscription must be recorded in websocket store")
		require.NotNil(t, conn.subscriptions.Get(sub), "tracked subscription must be recorded in connection store")
		assert.Equal(t, subscription.SubscribedState, sub.State())
	})

	t.Run("ErrorsWhenConnectionStoreIsNil", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		sub := &subscription.Subscription{Channel: "tracked"}
		conn := &fakeConnection{}
		ws := &websocket{setup: &ConnectionSetup{}, subscriptions: subscription.NewStore()}
		m.trackConnection(conn, ws)

		err := m.applyTrackedSubscriptions(conn, subscription.List{sub})
		require.ErrorIs(t, err, common.ErrNilPointer)
	})
}

func TestAbsorbSubscriptionsAndValidate(t *testing.T) {
	t.Parallel()

	t.Run("PassThroughWithoutTrackHook", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		subs := subscription.List{{Channel: "A"}}
		ws := &websocket{
			setup:         &ConnectionSetup{},
			subscriptions: subscription.NewStore(),
			connections:   []Connection{&fakeConnection{subscriptions: subscription.NewStore()}},
		}

		remaining, err := m.absorbTrackableSubscriptionsAndValidate(t.Context(), ws, subs)
		require.NoError(t, err)
		assert.Equal(t, subs, remaining)
	})

	t.Run("PropagatesTrackError", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		expectedErr := errors.New("track failed")
		ws := &websocket{
			setup: &ConnectionSetup{
				TrackOnExistingConnection: func(context.Context, Connection, subscription.List) (subscription.List, subscription.List, error) {
					return nil, nil, expectedErr
				},
			},
			subscriptions: subscription.NewStore(),
			connections:   []Connection{&fakeConnection{subscriptions: subscription.NewStore()}},
		}

		remaining, err := m.absorbTrackableSubscriptionsAndValidate(t.Context(), ws, subscription.List{{Channel: "A"}})
		require.ErrorIs(t, err, expectedErr)
		assert.Nil(t, remaining)
	})

	t.Run("ErrorsWhenTrackedSubsNotRecordedOnWebsocketStore", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		trackedSub := &subscription.Subscription{Channel: "tracked"}
		conn := &fakeConnection{subscriptions: subscription.NewStore()}
		ws := &websocket{
			setup: &ConnectionSetup{
				TrackOnExistingConnection: func(context.Context, Connection, subscription.List) (subscription.List, subscription.List, error) {
					return nil, subscription.List{trackedSub}, nil
				},
			},
			subscriptions: subscription.NewStore(),
			connections:   []Connection{conn},
		}

		// Intentionally do not map conn -> ws; manager-level tracking goes to
		// the global store, allowing validation to detect missing websocket state.
		remaining, err := m.absorbTrackableSubscriptionsAndValidate(t.Context(), ws, subscription.List{trackedSub})
		require.ErrorIs(t, err, ErrSubscriptionFailure)
		require.ErrorIs(t, err, ErrSubscriptionsNotAdded)
		assert.Nil(t, remaining)
	})

	t.Run("ReturnsRemainingAndRecordsTracked", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		trackedSub := &subscription.Subscription{Channel: "tracked"}
		remainingSub := &subscription.Subscription{Channel: "remaining"}
		conn := &fakeConnection{subscriptions: subscription.NewStore()}
		ws := &websocket{
			setup: &ConnectionSetup{
				TrackOnExistingConnection: func(_ context.Context, _ Connection, _ subscription.List) (subscription.List, subscription.List, error) {
					return subscription.List{remainingSub}, subscription.List{trackedSub}, nil
				},
			},
			subscriptions: subscription.NewStore(),
			connections:   []Connection{conn},
		}
		m.trackConnection(conn, ws)

		remaining, err := m.absorbTrackableSubscriptionsAndValidate(t.Context(), ws, subscription.List{trackedSub, remainingSub})
		require.NoError(t, err)
		require.Len(t, remaining, 1)
		assert.Same(t, remainingSub, remaining[0])
		require.NotNil(t, ws.subscriptions.Get(trackedSub))
		require.NotNil(t, conn.subscriptions.Get(trackedSub))
	})
}

func TestAbsorbTrackedSubscriptions(t *testing.T) {
	t.Parallel()

	t.Run("PassthroughWithoutTrackHook", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		subs := subscription.List{{Channel: "A"}}
		ws := &websocket{
			setup:       &ConnectionSetup{},
			connections: []Connection{&fakeConnection{subscriptions: subscription.NewStore()}},
		}

		remaining, tracked, err := m.absorbTrackedSubscriptions(t.Context(), ws, subs)
		require.NoError(t, err)
		assert.Equal(t, subs, remaining)
		assert.Empty(t, tracked)
	})

	t.Run("TracksAcrossConnectionsUntilEmpty", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		tracked := &subscription.Subscription{Channel: "tracked"}
		conn0 := &fakeConnection{subscriptions: subscription.NewStore()}
		conn1 := &fakeConnection{subscriptions: subscription.NewStore()}
		ws := &websocket{
			setup: &ConnectionSetup{
				TrackOnExistingConnection: func(_ context.Context, conn Connection, subs subscription.List) (subscription.List, subscription.List, error) {
					if conn != conn1 {
						return subs, nil, nil
					}
					return nil, subscription.List{tracked}, nil
				},
			},
			subscriptions: subscription.NewStore(),
			connections:   []Connection{conn0, conn1},
		}
		m.connections[conn0] = ws
		m.connections[conn1] = ws

		remaining, trackedSubs, err := m.absorbTrackedSubscriptions(t.Context(), ws, subscription.List{tracked})
		require.NoError(t, err)
		require.Nil(t, remaining)
		require.Len(t, trackedSubs, 1)
		require.Same(t, tracked, trackedSubs[0])
		require.NotNil(t, ws.subscriptions.Get(tracked))
		require.NotNil(t, conn1.subscriptions.Get(tracked))
		assert.Nil(t, conn0.subscriptions.Get(tracked))
	})

	t.Run("PropagatesErrors", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		expectedErr := errors.New("track failed")
		ws := &websocket{
			setup: &ConnectionSetup{
				TrackOnExistingConnection: func(context.Context, Connection, subscription.List) (subscription.List, subscription.List, error) {
					return nil, nil, expectedErr
				},
			},
			connections: []Connection{&fakeConnection{subscriptions: subscription.NewStore()}},
		}

		remaining, tracked, err := m.absorbTrackedSubscriptions(t.Context(), ws, subscription.List{{Channel: "A"}})
		require.ErrorIs(t, err, expectedErr)
		assert.Nil(t, remaining)
		assert.Nil(t, tracked)
	})
}

func TestScaleConnectionsToSubscriptions(t *testing.T) {
	t.Parallel()

	// Common setup helper
	setup := func(t *testing.T, isMultiConn bool) (*Manager, *websocket) {
		t.Helper()
		m := NewManager()
		m.MaxSubscriptionsPerConnection = 2
		m.useMultiConnectionManagement = isMultiConn

		// Mock server for dialing
		srv, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
		}))

		ws := &websocket{
			setup: &ConnectionSetup{
				URL: "ws" + srv.URL[len("http"):] + "/ws",
				Connector: func(ctx context.Context, c Connection) error {
					return c.Dial(ctx, dialer, nil, nil)
				},
				Subscriber: func(_ context.Context, c Connection, s subscription.List) error {
					return m.AddSuccessfulSubscriptions(c, s...)
				},
				Unsubscriber: func(_ context.Context, c Connection, s subscription.List) error {
					return m.RemoveSubscriptions(c, s...)
				},
				Handler: func(context.Context, Connection, []byte) error { return nil },
			},
			subscriptions: subscription.NewStore(),
		}
		t.Cleanup(func() { cleanupManagedConnectionReaders(t, m, ws) })
		return m, ws
	}

	t.Run("Nil ws", func(t *testing.T) {
		t.Parallel()
		m, _ := setup(t, false)
		err := m.scaleConnectionsToSubscriptions(t.Context(), nil, nil)
		require.ErrorIs(t, err, common.ErrNilPointer)
	})

	t.Run("No Changes", func(t *testing.T) {
		t.Parallel()
		m, ws := setup(t, false)
		err := m.scaleConnectionsToSubscriptions(t.Context(), ws, nil)
		require.NoError(t, err)
	})

	t.Run("Scale Up (Add Subs)", func(t *testing.T) {
		t.Parallel()
		m, ws := setup(t, false)

		subs := subscription.List{{Channel: "A"}, {Channel: "B"}, {Channel: "C"}}
		err := m.scaleConnectionsToSubscriptions(t.Context(), ws, subs)
		require.NoError(t, err)

		assert.Equal(t, 3, ws.subscriptions.Len())
		assert.Len(t, ws.connections, 2) // 2 per conn -> 2 conns
	})

	t.Run("Scale Up uses connection subscription limit", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name         string
			managerLimit int
		}{
			{"setup limit above manager limit", 2},
			{"setup limit below manager limit", 5},
			{"no manager limit", 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				m, ws := setup(t, true)
				m.MaxSubscriptionsPerConnection = tc.managerLimit
				ws.setup.MaxSubscriptions = 3

				subs := subscription.List{{Channel: "A"}, {Channel: "B"}, {Channel: "C"}, {Channel: "D"}, {Channel: "E"}, {Channel: "F"}}
				require.NoError(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, subs[:5]))
				require.Len(t, ws.connections, 2, "new connections must be batched by the connection subscription limit")
				assert.Equal(t, 3, ws.connections[0].Subscriptions().Len(), "first connection should be filled to the connection subscription limit")

				require.NoError(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, subs))
				require.Len(t, ws.connections, 2, "existing connections must be filled to the connection subscription limit before connecting")
				assert.Equal(t, 3, ws.connections[1].Subscriptions().Len(), "second connection should take the new subscription")
			})
		}
	})

	t.Run("Direct subscriptions keep their connection", func(t *testing.T) {
		t.Parallel()
		m, conn := newManagedSubscriptionTestManager(t)
		ws := m.connections[conn]
		sub := &subscription.Subscription{Channel: "direct"}
		require.NoError(t, m.SubscribeToChannels(t.Context(), conn, subscription.List{sub}), "SubscribeToChannels must not error")

		require.NoError(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, subscription.List{sub}), "scaleConnectionsToSubscriptions must not error")
		assert.Equal(t, []Connection{conn}, ws.connections, "connection carrying direct subscriptions should not be retired")
		assert.Contains(t, m.connections, conn, "connection carrying direct subscriptions should stay managed")
	})

	t.Run("Direct subscriptions are unsubscribed before their connection is retired", func(t *testing.T) {
		t.Parallel()
		m, conn := newManagedSubscriptionTestManager(t)
		ws := m.connections[conn]
		sub := &subscription.Subscription{Channel: "direct"}
		require.NoError(t, m.SubscribeToChannels(t.Context(), conn, subscription.List{sub}), "SubscribeToChannels must not error")

		require.NoError(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, nil), "scaleConnectionsToSubscriptions must not error")
		assert.Equal(t, subscription.UnsubscribedState, sub.State(), "direct subscription should be unsubscribed through the unsubscriber")
		assert.Nil(t, ws.subscriptions.Get(sub), "direct subscription should be removed from the manager store")
		assert.Empty(t, ws.connections, "empty connection should be retired")
	})

	t.Run("Scale Down (Remove Subs)", func(t *testing.T) {
		t.Parallel()
		m, ws := setup(t, true)

		// Add subs first
		subs := subscription.List{{Channel: "A"}, {Channel: "B"}}
		err := m.scaleConnectionsToSubscriptions(t.Context(), ws, subs)
		require.NoError(t, err)
		require.Equal(t, 2, ws.subscriptions.Len())

		// Remove all
		err = m.scaleConnectionsToSubscriptions(t.Context(), ws, nil)
		require.NoError(t, err)
		assert.Equal(t, 0, ws.subscriptions.Len())
		assert.Empty(t, ws.connections)
	})

	t.Run("Unsubscribe Error", func(t *testing.T) {
		t.Parallel()
		m, ws := setup(t, true)

		// Add sub first
		sub := subscription.List{{Channel: "A"}}
		require.NoError(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, sub))

		// Now set error and remove
		ws.setup.Unsubscriber = func(context.Context, Connection, subscription.List) error {
			return errors.New("unsub fail")
		}
		err := m.scaleConnectionsToSubscriptions(t.Context(), ws, nil)
		require.ErrorContains(t, err, "unsub fail")
	})

	t.Run("Subscribe Error (Existing Connection)", func(t *testing.T) {
		t.Parallel()
		m, ws := setup(t, false)

		// Add one sub (capacity 2)
		require.NoError(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, subscription.List{{Channel: "A"}}))

		// Set error
		ws.setup.Subscriber = func(context.Context, Connection, subscription.List) error {
			return errors.New("sub fail")
		}

		// Add another sub (should use existing connection)
		err := m.scaleConnectionsToSubscriptions(t.Context(), ws, subscription.List{{Channel: "A"}, {Channel: "B"}})
		require.ErrorContains(t, err, "sub fail")
	})

	t.Run("Subscribe Error (New Connection)", func(t *testing.T) {
		m, ws := setup(t, false)

		// Set connector error
		ws.setup.Connector = func(context.Context, Connection) error {
			return errors.New("connect fail")
		}

		err := m.scaleConnectionsToSubscriptions(t.Context(), ws, subscription.List{{Channel: "A"}})
		require.ErrorContains(t, err, "connect fail")
	})

	t.Run("Connect Error (Subscriptions Not Required)", func(t *testing.T) {
		t.Parallel()
		m, ws := setup(t, true)
		ws.setup.SubscriptionsNotRequired = true
		ws.setup.Connector = func(context.Context, Connection) error { return errDastardlyReason }
		require.ErrorIs(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, nil), errDastardlyReason, "scaleConnectionsToSubscriptions must return a refused dial's error")
	})

	t.Run("Global Unsubscribe Fallback Success", func(t *testing.T) {
		t.Parallel()
		m, ws := setup(t, false)

		s1 := &subscription.Subscription{Channel: "A"}
		s2 := &subscription.Subscription{Channel: "B"}
		require.NoError(t, ws.subscriptions.Add(s1))
		require.NoError(t, ws.subscriptions.Add(s2))
		// empty incoming subscriptions will remove existing subs
		in := subscription.List{}
		require.NoError(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, in))
		assert.Equal(t, 0, ws.subscriptions.Len())
	})

	t.Run("Missing Subscriptions After Subscribe", func(t *testing.T) {
		t.Parallel()
		m, ws := setup(t, false)

		s1 := &subscription.Subscription{Channel: "A"}
		s2 := &subscription.Subscription{Channel: "B"}
		require.NoError(t, ws.subscriptions.Add(s1))

		in := subscription.List{s1, s2}
		err := m.scaleConnectionsToSubscriptions(t.Context(), ws, in)
		require.NoError(t, err)

		// After scaling, both subs should be present in the store
		assert.NotNil(t, ws.subscriptions.Get(s1))
		assert.NotNil(t, ws.subscriptions.Get(s2))
	})

	t.Run("Multi-batch ConnectAndSubscribe Success", func(t *testing.T) {
		t.Parallel()
		m, ws := setup(t, false)

		m.MaxSubscriptionsPerConnection = 2

		in := subscription.List{{Channel: "A"}, {Channel: "B"}, {Channel: "C"}, {Channel: "D"}, {Channel: "E"}}
		require.NoError(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, in))

		// With max 2 subs per connection and 5 total, we expect 3 connections
		assert.Len(t, ws.connections, 3)
	})

	t.Run("Track On Existing Connection Prevents New Connection", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.MaxSubscriptionsPerConnection = 1
		m.connections = make(map[Connection]*websocket)

		existing := &subscription.Subscription{Channel: "A"}
		logical := &subscription.Subscription{Channel: "B"}
		activeConn := &fakeConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, activeConn.subscriptions.Add(existing))

		ws := &websocket{
			setup: &ConnectionSetup{
				Connector: func(context.Context, Connection) error {
					return errors.New("should not create a new connection")
				},
				TrackOnExistingConnection: func(_ context.Context, _ Connection, subs subscription.List) (subscription.List, subscription.List, error) {
					if len(subs) != 1 || subs[0].Channel != logical.Channel {
						return subs, nil, nil
					}
					return nil, subscription.List{logical}, nil
				},
			},
			subscriptions: subscription.NewStore(),
			connections:   []Connection{activeConn},
		}
		require.NoError(t, ws.subscriptions.Add(existing))
		m.connections[activeConn] = ws

		incoming := subscription.List{existing, logical}
		require.NoError(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, incoming))
		assert.Len(t, ws.connections, 1)
		assert.Equal(t, 2, ws.subscriptions.Len())
		assert.Equal(t, 2, activeConn.subscriptions.Len())
	})

	t.Run("Track On Existing Connection Targets Owning Connection", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.MaxSubscriptionsPerConnection = 1
		m.connections = make(map[Connection]*websocket)

		// conn0 owns subA, conn1 owns subB. A logical sub "C" whose inverse
		// lives on conn1 must be tracked on conn1, not conn0.
		subA := &subscription.Subscription{Channel: "A"}
		subB := &subscription.Subscription{Channel: "B"}
		logical := &subscription.Subscription{Channel: "C"}

		conn0 := &fakeConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, conn0.subscriptions.Add(subA))

		conn1 := &fakeConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, conn1.subscriptions.Add(subB))

		var trackedOnConn Connection
		ws := &websocket{
			setup: &ConnectionSetup{
				Connector: func(context.Context, Connection) error {
					return errors.New("should not create a new connection")
				},
				TrackOnExistingConnection: func(_ context.Context, conn Connection, subs subscription.List) (subscription.List, subscription.List, error) {
					// Only track when the connection owns subB (the inverse).
					if conn.Subscriptions().Get(subB) == nil {
						return subs, nil, nil
					}
					trackedOnConn = conn
					return nil, subscription.List{logical}, nil
				},
			},
			subscriptions: subscription.NewStore(),
			connections:   []Connection{conn0, conn1},
		}
		require.NoError(t, ws.subscriptions.Add(subA))
		require.NoError(t, ws.subscriptions.Add(subB))
		m.connections[conn0] = ws
		m.connections[conn1] = ws

		incoming := subscription.List{subA, subB, logical}
		require.NoError(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, incoming))

		assert.Len(t, ws.connections, 2, "no new connections should be created")
		assert.Same(t, conn1, trackedOnConn, "logical sub should be tracked on the connection owning the inverse, not connections[0]")
		assert.Equal(t, 1, conn0.subscriptions.Len(), "conn0 should not gain the logical sub")
		assert.Equal(t, 2, conn1.subscriptions.Len(), "conn1 should own both subB and logical")
	})

	t.Run("Track Before Generic Subscribe Prevents Misrouting", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.MaxSubscriptionsPerConnection = 2
		m.connections = make(map[Connection]*websocket)

		// conn0 has subA and spare capacity (max=2, used=1).
		// conn1 has subB (the inverse of logical sub C).
		// Without the pre-subscribe tracking pass, the generic
		// subscribeToConnection loop would route C to conn0 because
		// it has capacity. The fix ensures absorbTrackedSubscriptions
		// runs first, absorbing C onto conn1.
		subA := &subscription.Subscription{Channel: "A"}
		subB := &subscription.Subscription{Channel: "B"}
		logical := &subscription.Subscription{Channel: "C"}

		conn0 := &fakeConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, conn0.subscriptions.Add(subA))

		conn1 := &fakeConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, conn1.subscriptions.Add(subB))

		var trackedOnConn Connection
		ws := &websocket{
			setup: &ConnectionSetup{
				Subscriber: func(_ context.Context, c Connection, s subscription.List) error {
					return m.AddSuccessfulSubscriptions(c, s...)
				},
				Connector: func(context.Context, Connection) error {
					return errors.New("should not create a new connection")
				},
				TrackOnExistingConnection: func(_ context.Context, conn Connection, subs subscription.List) (subscription.List, subscription.List, error) {
					// Only track when the connection owns subB (the inverse).
					if conn.Subscriptions().Get(subB) == nil {
						return subs, nil, nil
					}
					var remaining subscription.List
					var tracked subscription.List
					for _, s := range subs {
						if s.Channel != logical.Channel {
							remaining = append(remaining, s)
							continue
						}
						trackedOnConn = conn
						tracked = append(tracked, s)
					}
					return remaining, tracked, nil
				},
				Handler: func(context.Context, Connection, []byte) error { return nil },
			},
			subscriptions: subscription.NewStore(),
			connections:   []Connection{conn0, conn1},
		}
		require.NoError(t, ws.subscriptions.Add(subA))
		require.NoError(t, ws.subscriptions.Add(subB))
		m.connections[conn0] = ws
		m.connections[conn1] = ws

		incoming := subscription.List{subA, subB, logical}
		require.NoError(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, incoming))

		assert.Len(t, ws.connections, 2, "no new connections should be created")
		assert.Same(t, conn1, trackedOnConn, "logical sub should be tracked on the connection owning the inverse, not conn0 which has spare capacity")
		assert.Equal(t, 1, conn0.subscriptions.Len(), "conn0 should not gain the logical sub")
		assert.Equal(t, 2, conn1.subscriptions.Len(), "conn1 should own both subB and logical")
	})

	t.Run("Cleanup Removes Empty Connections", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.MaxSubscriptionsPerConnection = 2
		m.connections = make(map[Connection]*websocket)

		ws := &websocket{
			setup:         &ConnectionSetup{},
			subscriptions: subscription.NewStore(),
		}

		// One connection with zero subs, one with non-zero
		emptyConn := &fakeConnection{subscriptions: subscription.NewStore()}
		activeConn := &fakeConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, activeConn.subscriptions.Add(&subscription.Subscription{Channel: "A"}))

		ws.connections = []Connection{emptyConn, activeConn}

		m.connections[emptyConn] = ws
		m.connections[activeConn] = ws

		// No incoming/sub changes; trigger only cleanup logic
		require.NoError(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, nil))

		assert.True(t, emptyConn.shutdownCalled)
		assert.False(t, activeConn.shutdownCalled)
		assert.Len(t, ws.connections, 1)
		assert.Same(t, activeConn, ws.connections[0])
	})

	t.Run("Cleanup Keeps Freshly Added Connections", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.MaxSubscriptionsPerConnection = 2
		m.connections = make(map[Connection]*websocket)

		ws := &websocket{
			setup:         &ConnectionSetup{},
			subscriptions: subscription.NewStore(),
		}

		emptyConn := &fakeConnection{subscriptions: subscription.NewStore()}
		activeConn := &fakeConnection{subscriptions: subscription.NewStore()}
		freshConn := &fakeConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, activeConn.subscriptions.Add(&subscription.Subscription{Channel: "A"}))
		require.NoError(t, freshConn.subscriptions.Add(&subscription.Subscription{Channel: "B"}))

		var addFreshOnce sync.Once
		emptyConn.subscriptionsHook = func() {
			addFreshOnce.Do(func() {
				m.connectionManagerMu.Lock()
				m.connections[freshConn] = ws
				ws.connections = append(ws.connections, freshConn)
				m.connectionManagerMu.Unlock()
			})
		}

		ws.connections = []Connection{emptyConn, activeConn}
		m.connections[emptyConn] = ws
		m.connections[activeConn] = ws

		require.NoError(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, nil))

		assert.True(t, emptyConn.shutdownCalled)
		assert.False(t, activeConn.shutdownCalled)
		assert.False(t, freshConn.shutdownCalled)
		assert.Len(t, ws.connections, 2)

		var haveActive, haveFresh bool
		for _, conn := range ws.connections {
			if conn == activeConn {
				haveActive = true
			}
			if conn == freshConn {
				haveFresh = true
			}
		}
		assert.True(t, haveActive)
		assert.True(t, haveFresh)
		assert.NotContains(t, m.connections, emptyConn)
		assert.Same(t, ws, m.connections[freshConn])
	})

	for _, tc := range []struct {
		name string
		// resubscribing lists the subscriptions being resubscribed on a connection, held those of them that the setup holds,
		// old those of which its other connection has an old record, wanted those that incoming has, and subscribed those
		// that are then subscribed on the other
		resubscribing, held, old, wanted, subscribed []string
		kept                                         bool
	}{
		{name: "Cleanup Keeps Connection Whose Resubscribed Subscription Is Left As It Was", resubscribing: []string{"second"}, held: []string{"second"}, wanted: []string{"second"}, kept: true},
		{name: "Cleanup Keeps Connection Whose Resubscribed Subscription Another Has An Old Record Of", resubscribing: []string{"second"}, held: []string{"second"}, old: []string{"second"}, wanted: []string{"second"}, kept: true},
		{name: "Cleanup Removes Connection Whose Resubscribed Subscription Is Subscribed On Another", resubscribing: []string{"second"}, wanted: []string{"second"}, subscribed: []string{"second"}},
		{name: "Cleanup Removes Connection Whose Resubscribed Subscription Is Dropped", resubscribing: []string{"second"}, held: []string{"second"}},
		{name: "Cleanup Removes Connection Whose Resubscribed Subscription Is Not Wanted", resubscribing: []string{"second"}},
		{name: "Cleanup Keeps Connection With One Left As It Was After One Subscribed On Another", resubscribing: []string{"second", "third"}, held: []string{"third"}, wanted: []string{"second", "third"}, subscribed: []string{"second"}, kept: true},
		{name: "Cleanup Keeps Connection With One Left As It Was Beside One Dropped", resubscribing: []string{"second", "third"}, held: []string{"second", "third"}, wanted: []string{"second"}, kept: true},
		{name: "Cleanup Removes Connection With One Subscribed On Another Beside One Not Wanted", resubscribing: []string{"second", "third"}, wanted: []string{"second"}, subscribed: []string{"second"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, ws := setup(t, true)
			active, resubscribed := &fakeConnection{subscriptions: subscription.NewStore()}, &fakeConnection{subscriptions: subscription.NewStore()}
			m.trackConnection(active, ws)
			m.trackConnection(resubscribed, ws)
			require.NoError(t, m.SubscribeToChannels(t.Context(), active, subscription.List{{Channel: "first"}}), "SubscribeToChannels must not error")
			resubscribing, err := subscription.NewStoreFromList(channelSubscriptions(tc.resubscribing...))
			require.NoError(t, err, "NewStoreFromList must not error")
			for _, sub := range resubscribing.Contained(channelSubscriptions(tc.held...)) {
				require.NoError(t, ws.subscriptions.Add(sub), "Add must not error")
			}
			for _, sub := range channelSubscriptions(tc.old...) {
				require.NoError(t, active.subscriptions.Add(sub), "Add must not error")
			}
			defer m.trackResubscription(resubscribed, resubscribing)()
			wanted := append([]string{"first"}, tc.wanted...)
			require.NoError(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, channelSubscriptions(wanted...)), "scaleConnectionsToSubscriptions must not error")
			assert.ElementsMatch(t, wanted, channelNames(ws.subscriptions.List()), "scaleConnectionsToSubscriptions should leave the setup with the wanted subscriptions")
			assert.ElementsMatch(t, slices.Concat([]string{"first"}, tc.old, tc.subscribed), channelNames(active.subscriptions.List()), "scaleConnectionsToSubscriptions should subscribe a wanted subscription only if the setup doesn't hold it")
			assert.Equal(t, tc.kept, !resubscribed.shutdownCalled, "scaleConnectionsToSubscriptions should keep the connection only for a wanted subscription that it left as it was")
			assert.False(t, active.shutdownCalled, "scaleConnectionsToSubscriptions should keep the connection in use")
		})
	}
}

func TestConnectTracksOnExistingConnectionBeforeNewConnection(t *testing.T) {
	t.Parallel()

	m := NewManager()
	m.exchangeName = "test"
	m.useMultiConnectionManagement = true
	m.MaxSubscriptionsPerConnection = 1
	m.trafficTimeout = time.Minute
	m.setEnabled(true)

	srv, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
	}))
	t.Cleanup(func() { cleanupManagerMonitors(t, m) })

	subA := &subscription.Subscription{Channel: "A"}
	subB := &subscription.Subscription{Channel: "B"}
	var connectorCalls int
	var trackCalls int
	require.NoError(t, m.SetupNewConnection(&ConnectionSetup{
		URL: "ws" + srv.URL[len("http"):] + "/ws",
		Connector: func(ctx context.Context, conn Connection) error {
			connectorCalls++
			return conn.Dial(ctx, dialer, nil, nil)
		},
		GenerateSubscriptions: func(context.Context) (subscription.List, error) {
			return subscription.List{subA, subB}, nil
		},
		Subscriber: func(_ context.Context, c Connection, s subscription.List) error {
			return m.AddSuccessfulSubscriptions(c, s...)
		},
		TrackOnExistingConnection: func(_ context.Context, _ Connection, subs subscription.List) (subscription.List, subscription.List, error) {
			if len(subs) != 1 || subs[0] != subB {
				return subs, nil, nil
			}
			trackCalls++
			return nil, subscription.List{subB}, nil
		},
		Handler: func(context.Context, Connection, []byte) error { return nil },
	}))

	require.NoError(t, m.Connect(t.Context()))

	require.Len(t, m.connectionManager, 1)
	assert.Equal(t, 1, connectorCalls, "connect path should only dial once when later subscriptions are tracked on the existing connection")
	assert.Equal(t, 1, trackCalls, "later subscription batch should be handled by TrackOnExistingConnection")
	assert.NotNil(t, m.connectionManager[0].subscriptions.Get(subA), "first subscription should be tracked logically")
	assert.NotNil(t, m.connectionManager[0].subscriptions.Get(subB), "later tracked subscription should be tracked logically")
}

func TestConnectReducesTrackedSubscriptionsBeforeBatching(t *testing.T) {
	t.Parallel()

	m := NewManager()
	m.exchangeName = "test"
	m.useMultiConnectionManagement = true
	m.MaxSubscriptionsPerConnection = 2
	m.trafficTimeout = time.Minute
	m.setEnabled(true)

	srv, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
	}))
	t.Cleanup(func() { cleanupManagerMonitors(t, m) })

	realA := &subscription.Subscription{Channel: "real-A"}
	trackedA := &subscription.Subscription{Channel: "tracked-A"}
	realB := &subscription.Subscription{Channel: "real-B"}
	trackedB := &subscription.Subscription{Channel: "tracked-B"}
	trackable := map[*subscription.Subscription]bool{
		trackedA: true,
		trackedB: true,
	}

	var connectorCalls int
	var trackBatchLens []int
	require.NoError(t, m.SetupNewConnection(&ConnectionSetup{
		URL: "ws" + srv.URL[len("http"):] + "/ws",
		Connector: func(ctx context.Context, conn Connection) error {
			connectorCalls++
			return conn.Dial(ctx, dialer, nil, nil)
		},
		GenerateSubscriptions: func(context.Context) (subscription.List, error) {
			return subscription.List{realA, trackedA, realB, trackedB}, nil
		},
		Subscriber: func(_ context.Context, c Connection, s subscription.List) error {
			return m.AddSuccessfulSubscriptions(c, s...)
		},
		TrackOnExistingConnection: func(_ context.Context, _ Connection, subs subscription.List) (subscription.List, subscription.List, error) {
			trackBatchLens = append(trackBatchLens, len(subs))
			remaining := make(subscription.List, 0, len(subs))
			tracked := make(subscription.List, 0, len(subs))
			for _, sub := range subs {
				if !trackable[sub] {
					remaining = append(remaining, sub)
					continue
				}
				tracked = append(tracked, sub)
			}
			if len(tracked) == 0 {
				return subs, nil, nil
			}
			return remaining, tracked, nil
		},
		Handler: func(context.Context, Connection, []byte) error { return nil },
	}))

	ws := m.connectionManager[0]
	existingConn := &fakeConnection{subscriptions: subscription.NewStore()}
	m.trackConnection(existingConn, ws)

	require.NoError(t, m.Connect(t.Context()))

	assert.Equal(t, 1, connectorCalls, "pre-batch tracking reduces the real subscriptions to a single connection")
	assert.Equal(t, []int{4, 2}, trackBatchLens, "Connect reduces against existing connections before batching and still re-checks reduced batches")
	assert.NotNil(t, ws.subscriptions.Get(trackedA), "tracked-A is tracked logically before batching")
	assert.NotNil(t, ws.subscriptions.Get(trackedB), "tracked-B is tracked logically before batching")
	assert.NotNil(t, ws.subscriptions.Get(realA), "real-A is tracked logically")
	assert.NotNil(t, ws.subscriptions.Get(realB), "real-B is tracked logically")
}

func TestConnectPreBatchTrackedSubscriptionsAutoRecordState(t *testing.T) {
	t.Parallel()

	m := NewManager()
	m.exchangeName = "test"
	m.useMultiConnectionManagement = true
	m.MaxSubscriptionsPerConnection = 2
	m.trafficTimeout = time.Minute
	m.setEnabled(true)

	srv, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
	}))
	t.Cleanup(func() { cleanupManagerMonitors(t, m) })

	realSub := &subscription.Subscription{Channel: "real"}
	trackedSub := &subscription.Subscription{Channel: "tracked"}
	require.NoError(t, m.SetupNewConnection(&ConnectionSetup{
		URL: "ws" + srv.URL[len("http"):] + "/ws",
		Connector: func(ctx context.Context, conn Connection) error {
			return conn.Dial(ctx, dialer, nil, nil)
		},
		GenerateSubscriptions: func(context.Context) (subscription.List, error) {
			return subscription.List{realSub, trackedSub}, nil
		},
		Subscriber: func(_ context.Context, c Connection, s subscription.List) error {
			return m.AddSuccessfulSubscriptions(c, s...)
		},
		TrackOnExistingConnection: func(_ context.Context, _ Connection, subs subscription.List) (subscription.List, subscription.List, error) {
			remaining := make(subscription.List, 0, len(subs))
			tracked := make(subscription.List, 0, len(subs))
			for _, sub := range subs {
				if sub == trackedSub {
					tracked = append(tracked, sub)
					continue
				}
				remaining = append(remaining, sub)
			}
			return remaining, tracked, nil
		},
		Handler: func(context.Context, Connection, []byte) error { return nil },
	}))

	ws := m.connectionManager[0]
	m.trackConnection(&fakeConnection{subscriptions: subscription.NewStore()}, ws)

	require.NoError(t, m.Connect(t.Context()))
	require.NotNil(t, ws.subscriptions.Get(trackedSub), "tracked subscriptions must be recorded by the manager")
}

func TestResubscribeFromConnection(t *testing.T) {
	t.Parallel()

	t.Run("Success", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.subscriptions = subscription.NewStore()
		m.Unsubscriber = func(subscription.List) error { return nil }
		m.Subscriber = func(subscription.List) error { return nil }
		sub1 := &subscription.Subscription{Channel: "sub1"}
		sub2 := &subscription.Subscription{Channel: "sub2"}
		store := subscription.NewStore()
		require.NoError(t, store.Add(sub1))
		require.NoError(t, store.Add(sub2))
		m.subscriptions = store
		conn := &connection{subscriptions: store}

		err := m.ResubscribeFromConnection(t.Context(), conn, subscription.List{sub1})
		require.NoError(t, err)
		require.Contains(t, m.subscriptions.List(), sub1, "sub1 must still be in global store")
		require.Contains(t, conn.subscriptions.List(), sub1, "sub1 must still be in global store")
	})
	t.Run("NilConnection", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		err := m.ResubscribeFromConnection(t.Context(), nil, nil)
		require.ErrorIs(t, err, common.ErrNilPointer)
	})
	t.Run("Bad state", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.subscriptions = subscription.NewStore()
		m.Unsubscriber = func(subscription.List) error { return nil }
		m.Subscriber = func(subscription.List) error { return nil }
		sub1 := &subscription.Subscription{Channel: "sub1"}
		require.NoError(t, sub1.SetState(subscription.ResubscribingState), "sub1 must be in unsubscribed state for this test")
		store := subscription.NewStore()
		require.NoError(t, store.Add(sub1))
		m.subscriptions = store
		conn := &connection{subscriptions: store}

		err := m.ResubscribeFromConnection(t.Context(), conn, subscription.List{sub1})
		require.ErrorIs(t, err, subscription.ErrInStateAlready, "must error when subscription is not in unsubscribed state")
	})
	t.Run("Bad unsub", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.subscriptions = subscription.NewStore()
		m.Unsubscriber = func(subscription.List) error { return errAlreadyConnected }
		m.Subscriber = func(subscription.List) error { return nil }
		sub1 := &subscription.Subscription{Channel: "sub1"}
		store := subscription.NewStore()
		require.NoError(t, store.Add(sub1))
		m.subscriptions = store
		conn := &connection{subscriptions: store}

		err := m.ResubscribeFromConnection(t.Context(), conn, subscription.List{sub1})
		require.ErrorIs(t, err, errAlreadyConnected, "must error")
	})
	t.Run("Bad sub", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.subscriptions = subscription.NewStore()
		m.Unsubscriber = func(subscription.List) error { return nil }
		m.Subscriber = func(subscription.List) error { return errAlreadyConnected }
		sub1 := &subscription.Subscription{Channel: "sub1"}
		store := subscription.NewStore()
		require.NoError(t, store.Add(sub1))
		m.subscriptions = store
		conn := &connection{subscriptions: store}

		err := m.ResubscribeFromConnection(t.Context(), conn, subscription.List{sub1})
		require.ErrorIs(t, err, errAlreadyConnected, "must error")
	})
	t.Run("Missing connection subscription", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.subscriptions = subscription.NewStore()
		sub := &subscription.Subscription{Channel: "sub"}
		require.NoError(t, m.subscriptions.Add(sub), "subscription must be added to the manager store")
		conn := &connection{subscriptions: subscription.NewStore()}
		subscriberCalled := false
		m.Subscriber = func(subscription.List) error {
			subscriberCalled = true
			return nil
		}

		err := m.ResubscribeFromConnection(t.Context(), conn, subscription.List{sub})
		require.ErrorIs(t, err, ErrSubscriptionsNotRemoved, "must error when the subscription is not owned by the connection")
		assert.False(t, subscriberCalled, "subscriber should not be called for a subscription owned by another connection")
		assert.Empty(t, m.resubscribing, "ResubscribeFromConnection should track nothing once it returns")
	})
	t.Run("Capacity consumed during unsubscribe", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.MaxSubscriptionsPerConnection = 1
		m.subscriptions = subscription.NewStore()
		connStore := subscription.NewStore()
		sub := &subscription.Subscription{Channel: "sub"}
		other := &subscription.Subscription{Channel: "other"}
		require.NoError(t, m.subscriptions.Add(sub), "subscription must be added to the manager store")
		require.NoError(t, connStore.Add(sub), "subscription must be added to the connection store")
		m.Unsubscriber = func(subscription.List) error {
			return connStore.Add(other)
		}
		subscriberCalled := false
		m.Subscriber = func(subscription.List) error {
			subscriberCalled = true
			return nil
		}
		conn := &connection{subscriptions: connStore}

		err := m.ResubscribeFromConnection(t.Context(), conn, subscription.List{sub})
		require.ErrorIs(t, err, ErrSubscriptionsNotAdded, "must error when connection capacity is consumed during resubscription")
		assert.False(t, subscriberCalled, "subscriber should not be called when the connection has no capacity")
		assert.Empty(t, m.resubscribing, "ResubscribeFromConnection should track nothing once it returns")
	})

	for _, tc := range []struct {
		name     string
		accepted int // how many of the two subscriptions the exchange accepts
		moved    int // how many of them the flush makes on another connection, where the setup's generator returns the same ones again
		err      error
	}{
		{name: "Leaves nothing with the setup when a flush closes its connection", accepted: 2},
		{name: "Leaves nothing with the setup when a flush closes its connection and one is refused", accepted: 1, err: errDastardlyReason},
		{name: "Leaves the setup those that a flush makes on another connection when it closes its own", moved: 2, err: errDastardlyReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, _ := newManagedSubscriptionTestManager(t)
			m.setState(connectedState)
			ws, conn := m.connectionManager[0], &fakeConnection{subscriptions: subscription.NewStore()}
			m.trackConnection(conn, ws)
			subs := channelSubscriptions("first", "second")
			require.NoError(t, m.SubscribeToChannels(t.Context(), conn, subs), "SubscribeToChannels must not error")
			ws.setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return subs[:tc.moved], nil }
			subscriber := ws.setup.Subscriber
			ws.setup.Subscriber = func(ctx context.Context, c Connection, subs subscription.List) error {
				if c != conn {
					return subscriber(ctx, c, subs)
				}
				// A flush closes the connection between the exchange's answer and the setup's record of it
				conn.shutdownHook = func() {
					assert.NoError(t, subscriber(ctx, conn, subs[:tc.accepted]), "Subscriber should not error")
				}
				return common.AppendError(m.FlushChannels(ctx), tc.err)
			}
			err := m.ResubscribeFromConnection(t.Context(), conn, subs)
			require.ErrorIs(t, err, errWebsocketIsDisconnected, "ResubscribeFromConnection must fail once its connection is closed")
			if tc.err != nil {
				assert.ErrorIs(t, err, tc.err, "ResubscribeFromConnection should return the exchange's error too")
			}
			assert.True(t, conn.shutdownCalled, "FlushChannels should close the connection")
			assert.ElementsMatch(t, subscribedStates(channelNames(subs[:tc.moved])...), subscriptionStates(ws.subscriptions), "the setup should not hold a closed connection's subscriptions, as a later flush would leave them off")
		})
	}

	for _, tc := range []struct {
		name string
		last func(subs subscription.List) *subscription.Subscription // listed after the connection's two subscriptions
		err  error
	}{
		{name: "Refuses a list with a nil subscription", last: func(subscription.List) *subscription.Subscription { return nil }, err: common.ErrNilPointer},
		{name: "Refuses a subscription listed twice", last: func(subs subscription.List) *subscription.Subscription { return subs[1] }, err: subscription.ErrDuplicate},
		{name: "Refuses two instances of a subscription", last: func(subscription.List) *subscription.Subscription { return channelSubscriptions("first")[0] }, err: subscription.ErrDuplicate},
		{name: "Refuses a subscription and a copy of it", last: func(subs subscription.List) *subscription.Subscription { return subs[0].Clone() }, err: subscription.ErrDuplicate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, conn := newManagedSubscriptionTestManager(t)
			subs := channelSubscriptions("first", "second")
			require.NoError(t, m.SubscribeToChannels(t.Context(), conn, subs), "SubscribeToChannels must not error")
			require.ErrorIs(t, m.ResubscribeFromConnection(t.Context(), conn, append(subs, tc.last(subs))), tc.err, "ResubscribeFromConnection must refuse the list")
			for _, store := range []*subscription.Store{conn.Subscriptions(), m.connections[conn].subscriptions} {
				assert.ElementsMatch(t, subscribedStates("first", "second"), subscriptionStates(store), "ResubscribeFromConnection should leave the connection's subscriptions as they were")
			}
			assert.Empty(t, m.resubscribing, "ResubscribeFromConnection should track nothing for a list it refuses")
		})
	}

	for _, tc := range []struct {
		name                              string
		alone                             bool // whether the connection has no other subscription
		resubscribing                     bool // whether the subscriptions already are, for another call
		unsubscribeErr, subscribeErr, err error
		tracked                           []bool // whether the subscriptions are recorded as being resubscribed on their connection at each request
	}{
		{name: "Tracks its subscriptions until they are back", tracked: []bool{true, true}},
		{name: "Tracks all of a connection's subscriptions until they are back", alone: true, tracked: []bool{true, true}},
		{name: "Tracks its subscriptions until the unsubscribe is refused", unsubscribeErr: errDastardlyReason, err: errDastardlyReason, tracked: []bool{true}},
		{name: "Tracks its subscriptions until the subscribe is refused", subscribeErr: errDastardlyReason, err: errDastardlyReason, tracked: []bool{true, true}},
		{name: "Doesn't track subscriptions that are already being resubscribed", resubscribing: true, err: subscription.ErrInStateAlready},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, conn := newManagedSubscriptionTestManager(t)
			subs := channelSubscriptions("first", "second")
			require.NoError(t, m.SubscribeToChannels(t.Context(), conn, subs), "SubscribeToChannels must not error")
			if !tc.alone {
				require.NoError(t, m.SubscribeToChannels(t.Context(), conn, channelSubscriptions("third")), "SubscribeToChannels must not error")
			}
			if tc.resubscribing {
				require.NoError(t, subs.SetStates(subscription.ResubscribingState), "SetStates must not error")
			}
			var tracked []bool
			watched := func(send func(context.Context, Connection, subscription.List) error, refusal error) func(context.Context, Connection, subscription.List) error {
				return func(ctx context.Context, conn Connection, list subscription.List) error {
					assert.True(t, slices.Equal(subs, list), "ResubscribeFromConnection should send its subscriptions together")
					found := false
					m.resubscribingMu.Lock()
					for resubscribing, on := range m.resubscribing {
						found = found || on == conn && resubscribing.Len() == len(subs) && slices.Equal(subs, resubscribing.Contained(subs))
					}
					m.resubscribingMu.Unlock()
					tracked = append(tracked, found)
					if refusal != nil {
						return refusal
					}
					return send(ctx, conn, list)
				}
			}
			ws := m.connections[conn]
			ws.setup.Unsubscriber, ws.setup.Subscriber = watched(ws.setup.Unsubscriber, tc.unsubscribeErr), watched(ws.setup.Subscriber, tc.subscribeErr)
			require.ErrorIs(t, m.ResubscribeFromConnection(t.Context(), conn, subs), tc.err, "ResubscribeFromConnection must return why it failed")
			assert.Equal(t, tc.tracked, tracked, "ResubscribeFromConnection should track its subscriptions before its first request")
			assert.ElementsMatch(t, subscriptionStates(ws.subscriptions), subscriptionStates(conn.Subscriptions()), "the connection should hold what its setup does")
			assert.Empty(t, m.resubscribing, "ResubscribeFromConnection should track nothing once it returns")
		})
	}
}

func TestReleaseIfClosed(t *testing.T) {
	t.Parallel()
	for _, closed := range []bool{false, true} {
		t.Run("closed "+strconv.FormatBool(closed), func(t *testing.T) {
			t.Parallel()
			m, setupStore := NewManager(), subscription.NewStore()
			subs := channelSubscriptions("held", "moved", "refused")
			subs[0].SetKey("held")
			resubscribing, err := subscription.NewStoreFromList(subs)
			require.NoError(t, err, "NewStoreFromList must not error")
			// The setup has the moved subscription from another connection
			for _, s := range append(channelSubscriptions("moved", "other"), subs[0]) {
				require.NoError(t, common.AppendError(s.SetState(subscription.SubscribedState), setupStore.Add(s)), "the setup must hold the subscription")
			}
			m.trackResubscription(new(fakeConnection), resubscribing)
			if !closed {
				require.NoError(t, m.releaseIfClosed(setupStore, resubscribing), "releaseIfClosed must not error for an open connection")
				assert.ElementsMatch(t, subscribedStates("held", "moved", "other"), subscriptionStates(setupStore), "releaseIfClosed should leave the setup an open connection's subscriptions")
				return
			}
			m.resubscribing[resubscribing] = nil
			assert.Equal(t, errWebsocketIsDisconnected, m.releaseIfClosed(setupStore, resubscribing), "releaseIfClosed should return only that the connection is disconnected")
			assert.ElementsMatch(t, subscribedStates("moved", "other"), subscriptionStates(setupStore), "releaseIfClosed should take only the closed connection's subscriptions out of the setup's store")
			assert.Equal(t, subscription.UnsubscribedState, subs[0].State(), "releaseIfClosed should set the state of a subscription it takes out")
		})
	}

	t.Run("while idle connections are being closed", func(t *testing.T) {
		t.Parallel()
		m, resubscribing := NewManager(), subscription.NewStore()
		m.trackResubscription(new(fakeConnection), resubscribing)
		m.resubscribingMu.Lock()
		result := make(chan error, 1)
		go func() { result <- m.releaseIfClosed(subscription.NewStore(), resubscribing) }()
		m.resubscribing[resubscribing] = nil
		m.resubscribingMu.Unlock()
		assert.ErrorIs(t, <-result, errWebsocketIsDisconnected, "releaseIfClosed should wait to learn whether its connection is closed")
	})

	t.Run("closed with subscriptions whose state is unsubscribed already", func(t *testing.T) {
		t.Parallel()
		subs := channelSubscriptions("first", "second")
		require.NoError(t, subs.SetStates(subscription.UnsubscribedState), "SetStates must not error")
		setupStore, err := subscription.NewStoreFromList(subs)
		require.NoError(t, err, "NewStoreFromList must not error")
		err = NewManager().releaseIfClosed(setupStore, setupStore)
		require.ErrorIs(t, err, errWebsocketIsDisconnected, "releaseIfClosed must return that the connection is disconnected")
		require.ErrorIs(t, err, subscription.ErrInStateAlready, "releaseIfClosed must return that the state is the same")
		assert.Empty(t, setupStore.List(), "releaseIfClosed should take each subscription out of the setup's store")
	})
}

func TestUnsubscribeFromConnection(t *testing.T) {
	t.Parallel()
	m := NewManager()

	_, err := m.unsubscribeFromConnection(t.Context(), &connection{}, nil)
	require.ErrorContains(t, err, "websocket connection nil pointer: *subscription.Store")

	m.subscriptions = subscription.NewStore()

	store := subscription.NewStore()
	sub1 := &subscription.Subscription{Channel: "sub1"}
	subs := subscription.List{sub1}

	remaining, err := m.unsubscribeFromConnection(t.Context(), &connection{subscriptions: store}, subs)
	require.NoError(t, err, "unsubscribeFromConnection must not error when no subs in store")
	assert.Equal(t, subs, remaining, "remaining should equal input subs when none removed")

	require.NoError(t, store.Add(sub1))
	m.Unsubscriber = func(subscription.List) error { return nil }
	_, err = m.unsubscribeFromConnection(t.Context(), &connection{subscriptions: store}, subs)
	require.ErrorIs(t, err, subscription.ErrNotFound, "must error if sub not in manager store")

	require.NoError(t, m.subscriptions.Add(sub1))
	m.Unsubscriber = func(subscription.List) error {
		return errors.New("unsub failed")
	}
	_, err = m.unsubscribeFromConnection(t.Context(), &connection{subscriptions: store}, subs)
	require.ErrorContains(t, err, "unsub failed")

	m.Unsubscriber = func(subscription.List) error { return nil }
	sub2 := &subscription.Subscription{Channel: "sub2"}
	subs = subscription.List{sub1, sub2}

	remaining, err = m.unsubscribeFromConnection(t.Context(), &connection{subscriptions: store}, subs)
	require.NoError(t, err, "unsubscribeFromConnection must not error when unsubscribing existing subs")

	assert.Nil(t, store.Get(sub1), "sub1 should be removed from store")
	assert.NotNil(t, m.subscriptions.Get(sub1), "sub1 should still be in global store")

	assert.Len(t, remaining, 1)
	assert.Equal(t, "sub2", remaining[0].Channel)

	t.Run("subscription recorded on the connection while unsubscribing", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.subscriptions = subscription.NewStore()
		store := subscription.NewStore()
		removed := &subscription.Subscription{Channel: "removed"}
		recorded := &subscription.Subscription{Channel: "recorded"}
		require.NoError(t, m.subscriptions.Add(removed), "subscription must be added to the manager store")
		require.NoError(t, store.Add(removed), "subscription must be added to the connection store")
		m.Unsubscriber = func(subscription.List) error { return store.Add(recorded) }

		missing, err := m.unsubscribeFromConnection(t.Context(), &connection{subscriptions: store}, subscription.List{removed, recorded})
		require.NoError(t, err, "unsubscribeFromConnection must not error")
		assert.Empty(t, missing, "a subscription the connection holds once the unsubscriber returns should not be missing")
		assert.Same(t, recorded, store.Get(recorded), "connection store should keep the subscription recorded while unsubscribing")
		assert.Nil(t, store.Get(removed), "connection store should release the unsubscribed subscription")
	})
}

func TestSubscribeToConnection(t *testing.T) {
	t.Parallel()
	m := NewManager()

	_, err := m.subscribeToConnection(t.Context(), &connection{}, nil)
	require.ErrorContains(t, err, "websocket connection nil pointer: *subscription.Store")

	m.subscriptions = subscription.NewStore()
	m.Subscriber = func(subscription.List) error { return nil }

	store := subscription.NewStore()
	sub1 := &subscription.Subscription{Channel: "sub1"}
	sub2 := &subscription.Subscription{Channel: "sub2"}
	sub3 := &subscription.Subscription{Channel: "sub3"}
	subs := subscription.List{sub1, sub2, sub3}

	m.MaxSubscriptionsPerConnection = 1
	require.NoError(t, store.Add(&subscription.Subscription{Channel: "existing"}))

	remaining, err := m.subscribeToConnection(t.Context(), &connection{subscriptions: store}, subs)
	require.NoError(t, err, "subscribeToConnection must not error when full capacity")
	assert.Equal(t, subs, remaining, "remaining should equal input subs when capacity full")

	m = NewManager()
	m.subscriptions = subscription.NewStore()
	m.Subscriber = func(subscription.List) error { return nil }
	store = subscription.NewStore()
	require.NoError(t, store.Add(&subscription.Subscription{Channel: "existing-1"}))
	require.NoError(t, store.Add(&subscription.Subscription{Channel: "existing-2"}))
	m.MaxSubscriptionsPerConnection = 1

	remaining, err = m.subscribeToConnection(t.Context(), &connection{subscriptions: store}, subs)
	require.NoError(t, err, "subscribeToConnection must not error when connection is already over logical capacity")
	assert.Equal(t, subs, remaining, "remaining should equal input subs when used capacity exceeds the limit")

	m = NewManager()
	m.subscriptions = subscription.NewStore()
	m.Subscriber = func(subscription.List) error { return nil }
	store = subscription.NewStore()
	require.NoError(t, store.Add(&subscription.Subscription{Channel: "existing"}))
	m.MaxSubscriptionsPerConnection = 3

	// subs has 3 items. Capacity is 3. Used is 1. Available is 2.
	// Should subscribe to sub1, sub2. Return sub3.
	remaining, err = m.subscribeToConnection(t.Context(), &connection{subscriptions: store}, subs)
	require.NoError(t, err)
	assert.Len(t, remaining, 1, "should return 1 remaining subscription")
	assert.Equal(t, sub3, remaining[0], "should return sub3")

	assert.NotNil(t, store.Get(sub1), "sub1 should be added to store")
	assert.NotNil(t, store.Get(sub2), "sub2 should be added to store")
	assert.Nil(t, store.Get(sub3), "sub3 should not be added to store")

	m = NewManager()
	m.subscriptions = subscription.NewStore()
	m.Subscriber = func(subscription.List) error { return nil }
	store = subscription.NewStore()
	m.MaxSubscriptionsPerConnection = 0

	remaining, err = m.subscribeToConnection(t.Context(), &connection{subscriptions: store}, subs)
	require.NoError(t, err)
	assert.Empty(t, remaining, "should return no remaining subscriptions with no capacity limit")
	assert.Equal(t, 3, store.Len(), "store should have 3 subscriptions when no capacity limit")

	m = NewManager()
	m.subscriptions = subscription.NewStore()
	m.Subscriber = func(subscription.List) error { return errors.New("sub failed") }
	store = subscription.NewStore()

	_, err = m.subscribeToConnection(t.Context(), &connection{subscriptions: store}, subs)
	require.ErrorContains(t, err, "sub failed")

	m = NewManager()
	m.subscriptions = subscription.NewStore()
	m.Subscriber = func(subscription.List) error { return nil }
	store = subscription.NewStore()
	require.NoError(t, store.Add(sub1)) // sub1 already in store

	_, err = m.subscribeToConnection(t.Context(), &connection{subscriptions: store}, subs)
	require.ErrorIs(t, err, subscription.ErrDuplicate, "must error when subscription already in store")

	m = NewManager()
	m.MaxSubscriptionsPerConnection = 50
	m.subscriptions = subscription.NewStore()
	m.Subscriber = func(subscription.List) error { return nil }
	store = subscription.NewStore()

	_, err = m.subscribeToConnection(t.Context(), &connection{subscriptions: store}, subs)
	require.NoError(t, err, "must not error when all subscriptions can be added, this exercises the path where available > len(subs)")

	t.Run("effective connection subscription limit", func(t *testing.T) {
		t.Parallel()
		// Each row's limits leave the connection with a limit of 3
		for _, tc := range []struct {
			name             string
			managerLimit     int
			maxSubscriptions int
		}{
			{"setup limit above manager limit", 1, 3},
			{"setup limit below manager limit", 5, 3},
			{"no manager limit", 0, 3},
			{"no setup limit", 3, 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				m := NewManager()
				m.useMultiConnectionManagement = true
				m.MaxSubscriptionsPerConnection = tc.managerLimit
				var subscribed []subscription.List
				ws := &websocket{
					setup: &ConnectionSetup{
						MaxSubscriptions: tc.maxSubscriptions,
						Subscriber: func(_ context.Context, _ Connection, s subscription.List) error {
							subscribed = append(subscribed, s)
							return nil
						},
					},
					subscriptions: subscription.NewStore(),
				}
				store := subscription.NewStore()
				require.NoError(t, store.Add(&subscription.Subscription{Channel: "existing"}), "Add must not error")
				conn := &fakeConnection{subscriptions: store}
				m.trackConnection(conn, ws)

				a, b, last := &subscription.Subscription{Channel: "A"}, &subscription.Subscription{Channel: "B"}, &subscription.Subscription{Channel: "C"}
				remaining, err := m.subscribeToConnection(t.Context(), conn, subscription.List{a, b, last})
				require.NoError(t, err, "subscribeToConnection must not error within the connection subscription limit")
				assert.Equal(t, subscription.List{last}, remaining, "should return subscriptions past the connection subscription limit")
				assert.Equal(t, 3, store.Len(), "store should be filled to the connection subscription limit")
				assert.Equal(t, []subscription.List{{a, b}}, subscribed, "should send only the subscriptions that fit")

				remaining, err = m.subscribeToConnection(t.Context(), conn, subscription.List{last})
				require.NoError(t, err, "subscribeToConnection must not error on a full connection")
				assert.Equal(t, subscription.List{last}, remaining, "should return every subscription when the connection is full")
				assert.Len(t, subscribed, 1, "should not call the subscriber once the connection is full")
			})
		}
	})
}

var errSubscriptionRejected = errors.New("subscription rejected")

// partialSubscriber accepts the first subscription of each batch and rejects the rest, as an exchange does when the
// venue refuses part of a batch
func partialSubscriber(m *Manager) func(context.Context, Connection, subscription.List) error {
	return func(_ context.Context, c Connection, subs subscription.List) error {
		if len(subs) == 0 {
			return nil
		}
		if err := m.AddSuccessfulSubscriptions(c, subs[0]); err != nil {
			return err
		}
		if len(subs) == 1 {
			return nil
		}
		return fmt.Errorf("%w: %s", errSubscriptionRejected, subs[1:])
	}
}

// partialUnsubscriber removes the first subscription of each batch and fails on the rest
func partialUnsubscriber(m *Manager) func(context.Context, Connection, subscription.List) error {
	return func(_ context.Context, c Connection, subs subscription.List) error {
		if len(subs) == 0 {
			return nil
		}
		if err := m.RemoveSubscriptions(c, subs[0]); err != nil {
			return err
		}
		if len(subs) == 1 {
			return nil
		}
		return fmt.Errorf("%w: %s", errSubscriptionRejected, subs[1:])
	}
}

// midBatchResubscriber records a batch one subscription at a time, as a subscriber does when each reply arrives, and
// resubscribes the target once it is recorded, before the rest of the batch is, as an exchange's reader does when an order
// book misses an update
type midBatchResubscriber struct {
	m            *Manager
	target       *subscription.Subscription
	subscribes   int
	unsubscribes int
}

func (r *midBatchResubscriber) subscribe(ctx context.Context, conn Connection, subs subscription.List) error {
	for _, s := range subs {
		if err := r.m.AddSuccessfulSubscriptions(conn, s); err != nil {
			return err
		}
		if s != r.target {
			continue
		}
		r.subscribes++
		if r.subscribes == 1 {
			if err := r.m.ResubscribeToChannel(ctx, conn, s); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *midBatchResubscriber) unsubscribe(_ context.Context, conn Connection, subs subscription.List) error {
	r.unsubscribes++
	return r.m.RemoveSubscriptions(conn, subs...)
}

func TestSubscribeAndRecord(t *testing.T) {
	t.Parallel()

	t.Run("subscription resubscribed while the subscriber waits", func(t *testing.T) {
		t.Parallel()
		m, conn := newManagedSubscriptionTestManager(t)
		first, second := &subscription.Subscription{Channel: "first"}, &subscription.Subscription{Channel: "second"}
		resubscriber := &midBatchResubscriber{m: m, target: first}
		m.connections[conn].setup.Subscriber = resubscriber.subscribe
		m.connections[conn].setup.Unsubscriber = resubscriber.unsubscribe

		require.NoError(t, m.subscribeAndRecord(t.Context(), conn, conn.Subscriptions(), subscription.List{first, second}), "subscribeAndRecord must not error")
		assert.Equal(t, 1, resubscriber.unsubscribes, "the first subscription should be unsubscribed while the subscriber waits")
		assert.Equal(t, 2, resubscriber.subscribes, "the first subscription should be subscribed again while the subscriber waits")
		for _, s := range []*subscription.Subscription{first, second} {
			assert.Samef(t, s, m.connections[conn].subscriptions.Get(s), "manager store should hold %s", s.Channel)
			assert.Samef(t, s, conn.Subscriptions().Get(s), "connection store should hold %s", s.Channel)
		}
	})
}

func TestSubscribeToConnectionRecordsPartialSubscriptions(t *testing.T) {
	t.Parallel()

	t.Run("Managed connection", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.useMultiConnectionManagement = true
		ws := &websocket{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{Subscriber: partialSubscriber(m)}}
		conn := &fakeConnection{subscriptions: subscription.NewStore()}
		m.trackConnection(conn, ws)

		accepted := &subscription.Subscription{Channel: "accepted"}
		rejected := &subscription.Subscription{Channel: "rejected"}
		remaining, err := m.subscribeToConnection(t.Context(), conn, subscription.List{accepted, rejected})
		require.ErrorIs(t, err, errSubscriptionRejected, "subscribeToConnection must return the subscriber error")
		assert.Nil(t, remaining, "remaining should be nil on error")
		require.NotNil(t, ws.subscriptions.Get(accepted), "accepted subscription must be in the websocket store")
		assert.NotNil(t, conn.subscriptions.Get(accepted), "accepted subscription should be recorded against the connection")
		assert.Nil(t, conn.subscriptions.Get(rejected), "rejected subscription should not be recorded against the connection")
		assert.Equal(t, 1, conn.subscriptions.Len(), "connection store should only hold the accepted subscription")
	})

	t.Run("Global subscriber", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.subscriptions = subscription.NewStore()
		m.Subscriber = func(subs subscription.List) error {
			if err := m.AddSuccessfulSubscriptions(nil, subs[0]); err != nil {
				return err
			}
			return errSubscriptionRejected
		}
		store := subscription.NewStore()

		accepted := &subscription.Subscription{Channel: "accepted"}
		rejected := &subscription.Subscription{Channel: "rejected"}
		_, err := m.subscribeToConnection(t.Context(), &connection{subscriptions: store}, subscription.List{accepted, rejected})
		require.ErrorIs(t, err, ErrSubscriptionFailure, "subscribeToConnection must return a subscription failure")
		require.ErrorIs(t, err, errSubscriptionRejected, "subscribeToConnection must wrap the subscriber error")
		assert.NotNil(t, store.Get(accepted), "accepted subscription should be recorded against the connection")
		assert.Nil(t, store.Get(rejected), "rejected subscription should not be recorded against the connection")
	})

	t.Run("Subscription held before the call", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.subscriptions = subscription.NewStore()
		subscriberCalled := false
		m.Subscriber = func(subscription.List) error {
			subscriberCalled = true
			return nil
		}
		held := &subscription.Subscription{Channel: "held"}
		require.NoError(t, m.subscriptions.Add(held), "subscription must be added to the manager store")
		store := subscription.NewStore()

		_, err := m.subscribeToConnection(t.Context(), &connection{subscriptions: store}, subscription.List{held})
		require.ErrorIs(t, err, subscription.ErrDuplicate, "subscribeToConnection must error on a subscription the manager already holds")
		assert.False(t, subscriberCalled, "subscriber should not be called for a duplicate subscription")
		assert.Zero(t, store.Len(), "a subscription held before the call should not be recorded against the connection")
	})

	t.Run("Nil subscription", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.subscriptions = subscription.NewStore()
		m.Subscriber = func(subscription.List) error { return nil }
		store := subscription.NewStore()

		_, err := m.subscribeToConnection(t.Context(), &connection{subscriptions: store}, subscription.List{{Channel: "one"}, nil})
		require.ErrorIs(t, err, common.ErrNilPointer, "subscribeToConnection must error on a nil subscription")
		assert.Zero(t, store.Len(), "nothing should be recorded against the connection")
	})
}

func TestUnsubscribeFromConnectionReleasesPartialUnsubscriptions(t *testing.T) {
	t.Parallel()

	m := NewManager()
	m.useMultiConnectionManagement = true
	ws := &websocket{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{Unsubscriber: partialUnsubscriber(m)}}
	conn := &fakeConnection{subscriptions: subscription.NewStore()}
	m.trackConnection(conn, ws)

	removed := &subscription.Subscription{Channel: "removed"}
	kept := &subscription.Subscription{Channel: "kept"}
	for _, s := range []*subscription.Subscription{removed, kept} {
		require.NoError(t, ws.subscriptions.Add(s), "subscription must be added to the websocket store")
		require.NoError(t, conn.subscriptions.Add(s), "subscription must be added to the connection store")
	}

	missing, err := m.unsubscribeFromConnection(t.Context(), conn, subscription.List{removed, kept})
	require.ErrorIs(t, err, errSubscriptionRejected, "unsubscribeFromConnection must return the unsubscriber error")
	assert.Nil(t, missing, "missing should be nil on error")
	require.Nil(t, ws.subscriptions.Get(removed), "removed subscription must be gone from the websocket store")
	assert.Nil(t, conn.subscriptions.Get(removed), "removed subscription should be released from the connection")
	assert.NotNil(t, conn.subscriptions.Get(kept), "subscription still held should remain on the connection")
	assert.NotNil(t, ws.subscriptions.Get(kept), "subscription still held should remain in the websocket store")
}

func TestUnsubscribeFromConnectionKeepsSubscriptionsOnFailure(t *testing.T) {
	t.Parallel()

	m := NewManager()
	m.subscriptions = subscription.NewStore()
	m.Unsubscriber = func(subscription.List) error { return errSubscriptionRejected }
	store := subscription.NewStore()
	sub := &subscription.Subscription{Channel: "sub"}
	require.NoError(t, m.subscriptions.Add(sub), "subscription must be added to the manager store")
	require.NoError(t, store.Add(sub), "subscription must be added to the connection store")

	_, err := m.unsubscribeFromConnection(t.Context(), &connection{subscriptions: store}, subscription.List{sub})
	require.ErrorIs(t, err, errSubscriptionRejected, "unsubscribeFromConnection must return the unsubscriber error")
	assert.NotNil(t, store.Get(sub), "a subscription the manager still holds should remain on the connection")
}

func TestFlushChannelsKeepsConnectionWithPartialSubscriptions(t *testing.T) {
	t.Parallel()

	m := NewManager()
	m.exchangeName = "test"
	m.useMultiConnectionManagement = true
	m.features.Subscribe = true
	m.features.Unsubscribe = true
	m.trafficTimeout = time.Minute
	m.setEnabled(true)

	srv, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
	}))
	t.Cleanup(func() { cleanupManagerMonitors(t, m) })

	accepted := &subscription.Subscription{Channel: "accepted"}
	rejected := &subscription.Subscription{Channel: "rejected"}
	var enabledMu sync.Mutex
	enabled := subscription.List{accepted, rejected}
	require.NoError(t, m.SetupNewConnection(&ConnectionSetup{
		URL: "ws" + srv.URL[len("http"):] + "/ws",
		Connector: func(ctx context.Context, conn Connection) error {
			return conn.Dial(ctx, dialer, nil, nil)
		},
		GenerateSubscriptions: func(context.Context) (subscription.List, error) {
			enabledMu.Lock()
			defer enabledMu.Unlock()
			return enabled, nil
		},
		Subscriber:   partialSubscriber(m),
		Unsubscriber: partialUnsubscriber(m),
		Handler:      func(context.Context, Connection, []byte) error { return nil },
	}))

	err := m.Connect(t.Context())
	require.ErrorIs(t, err, ErrSubscriptionFailure, "Connect must report the rejected subscription")
	require.ErrorIs(t, err, errSubscriptionRejected, "Connect must wrap the subscriber error")
	require.Len(t, m.connectionManager, 1, "must have one connection setup")
	ws := m.connectionManager[0]
	require.Len(t, ws.connections, 1, "connection must be established despite the rejected subscription")
	conn := ws.connections[0]

	enabledMu.Lock()
	enabled = subscription.List{accepted}
	enabledMu.Unlock()

	require.NoError(t, m.FlushChannels(t.Context()), "FlushChannels must not error")
	require.Len(t, ws.connections, 1, "connection holding the accepted subscription must not be flushed as stale")
	assert.Same(t, conn, ws.connections[0], "the original connection should be kept")
	wsConn, ok := conn.(*connection)
	require.True(t, ok, "connection must be a websocket connection")
	assert.True(t, wsConn.IsConnected(), "connection should remain connected")
	assert.NotNil(t, conn.Subscriptions().Get(accepted), "accepted subscription should remain recorded against the connection")
	assert.NotNil(t, ws.subscriptions.Get(accepted), "accepted subscription should remain in the websocket store")
}

func TestUnheldSubscriptions(t *testing.T) {
	t.Parallel()
	sub := &subscription.Subscription{Channel: "sub"}

	_, err := unheldSubscriptions(nil, subscription.List{sub})
	assert.ErrorIs(t, err, common.ErrNilPointer, "unheldSubscriptions should error without a manager store")

	_, err = unheldSubscriptions(subscription.NewStore(), subscription.List{sub, nil})
	assert.ErrorIs(t, err, common.ErrNilPointer, "unheldSubscriptions should error on a nil subscription")

	managerStore := subscription.NewStore()
	require.NoError(t, managerStore.Add(sub), "subscription must be added to the manager store")
	equivalent := &subscription.Subscription{Channel: "sub"}
	other := &subscription.Subscription{Channel: "other"}
	unheld, err := unheldSubscriptions(managerStore, subscription.List{sub, equivalent, other})
	require.NoError(t, err, "unheldSubscriptions must not error")
	assert.Equal(t, subscription.List{equivalent, other}, unheld, "unheldSubscriptions should return everything but the exact instance held")
}

func TestRecordConnectionSubscriptions(t *testing.T) {
	t.Parallel()
	sub := &subscription.Subscription{Channel: "sub"}
	managerStore := subscription.NewStore()
	require.NoError(t, managerStore.Add(sub), "subscription must be added to the manager store")
	connStore := subscription.NewStore()
	require.NoError(t, connStore.Add(sub), "subscription must be added to the connection store")

	err := recordConnectionSubscriptions(nil, managerStore, nil)
	assert.ErrorIs(t, err, common.ErrNilPointer, "recordConnectionSubscriptions should error without a connection store")

	err = recordConnectionSubscriptions(connStore, nil, subscription.List{sub})
	assert.ErrorIs(t, err, common.ErrNilPointer, "recordConnectionSubscriptions should error without a manager store")

	err = recordConnectionSubscriptions(connStore, managerStore, subscription.List{nil, sub})
	assert.ErrorIs(t, err, common.ErrNilPointer, "recordConnectionSubscriptions should error on a nil subscription")

	err = recordConnectionSubscriptions(connStore, managerStore, subscription.List{sub})
	assert.ErrorIs(t, err, ErrSubscriptionFailure, "recordConnectionSubscriptions should wrap a failed add as a subscription failure")
	assert.ErrorIs(t, err, subscription.ErrDuplicate, "recordConnectionSubscriptions should return the connection store error")
}

func TestReleaseConnectionSubscriptions(t *testing.T) {
	t.Parallel()
	sub := &subscription.Subscription{Channel: "sub"}

	err := releaseConnectionSubscriptions(nil, subscription.NewStore(), nil)
	assert.ErrorIs(t, err, common.ErrNilPointer, "releaseConnectionSubscriptions should error without a connection store")

	err = releaseConnectionSubscriptions(subscription.NewStore(), nil, subscription.List{sub})
	assert.ErrorIs(t, err, common.ErrNilPointer, "releaseConnectionSubscriptions should error without a manager store")

	err = releaseConnectionSubscriptions(subscription.NewStore(), subscription.NewStore(), subscription.List{nil, sub})
	assert.ErrorIs(t, err, common.ErrNilPointer, "releaseConnectionSubscriptions should error on a nil subscription")

	err = releaseConnectionSubscriptions(subscription.NewStore(), subscription.NewStore(), subscription.List{sub})
	assert.ErrorIs(t, err, subscription.ErrNotFound, "releaseConnectionSubscriptions should return the connection store error")
}

func TestScaleConnectionsToSubscriptionsDuplicateAcrossBatches(t *testing.T) {
	t.Parallel()

	m := NewManager()
	m.MaxSubscriptionsPerConnection = 1
	m.useMultiConnectionManagement = true
	srv, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
	}))
	ws := &websocket{
		setup: &ConnectionSetup{
			URL: "ws" + srv.URL[len("http"):] + "/ws",
			Connector: func(ctx context.Context, c Connection) error {
				return c.Dial(ctx, dialer, nil, nil)
			},
			Subscriber: func(_ context.Context, c Connection, s subscription.List) error {
				return m.AddSuccessfulSubscriptions(c, s...)
			},
			Unsubscriber: func(_ context.Context, c Connection, s subscription.List) error {
				return m.RemoveSubscriptions(c, s...)
			},
			Handler: func(context.Context, Connection, []byte) error { return nil },
		},
		subscriptions: subscription.NewStore(),
	}
	t.Cleanup(func() { cleanupManagedConnectionReaders(t, m, ws) })

	a := &subscription.Subscription{Channel: "a"}
	aDup := &subscription.Subscription{Channel: "a"}
	err := m.scaleConnectionsToSubscriptions(t.Context(), ws, subscription.List{a, aDup})
	require.ErrorIs(t, err, ErrSubscriptionFailure, "a duplicate in a later batch must fail its subscriber")
	require.ErrorIs(t, err, subscription.ErrDuplicate, "must return the duplicate subscription error")
	require.Len(t, ws.connections, 2, "each batch must get its own connection")
	assert.Same(t, a, ws.connections[0].Subscriptions().Get(a), "the first connection should hold the subscription it registered")
	assert.Zero(t, ws.connections[1].Subscriptions().Len(), "the duplicate's connection should not record the first connection's subscription")

	require.NoError(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, nil), "removing all subscriptions must not error")
	assert.Zero(t, ws.subscriptions.Len(), "manager store should be empty")
	assert.Empty(t, ws.connections, "no connection should be left open once every subscription is removed")
}

func TestCreateConnectAndSubscribeRecordsEquivalentSubscriptions(t *testing.T) {
	t.Parallel()

	mgr := NewManager()
	mgr.useMultiConnectionManagement = true
	srv, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
	}))
	ws := &websocket{subscriptions: subscription.NewStore(), setup: &ConnectionSetup{
		URL: "ws" + srv.URL[len("http"):] + "/ws",
		Connector: func(ctx context.Context, conn Connection) error {
			return conn.Dial(ctx, dialer, nil, nil)
		},
		Subscriber: func(_ context.Context, c Connection, subs subscription.List) error {
			for _, s := range subs {
				if err := mgr.AddSuccessfulSubscriptions(c, &subscription.Subscription{Channel: s.Channel}); err != nil {
					return err
				}
			}
			return nil
		},
		Handler: func(context.Context, Connection, []byte) error { return nil },
	}}
	t.Cleanup(func() { cleanupManagedConnectionReaders(t, mgr, ws) })

	subs := subscription.List{{Channel: "one"}, {Channel: "two"}}
	require.NoError(t, mgr.createConnectAndSubscribe(t.Context(), ws, subs), "createConnectAndSubscribe must succeed when the subscriber registers copies")
	require.Len(t, ws.connections, 1, "connection must be tracked by websocket")
	assert.Equal(t, len(subs), ws.connections[0].Subscriptions().Len(), "connection store should record the copies the subscriber registered")
}

func TestUnsubscribeAndRelease(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		partial bool
	}{
		{name: "success releases only the requested channel"},
		{name: "partial failure releases only the confirmed channel", partial: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, conn := newManagedSubscriptionTestManager(t)
			ws := m.connections[conn]
			removed := &subscription.Subscription{Channel: "book"}
			kept := &subscription.Subscription{Channel: "trades"}
			subs := subscription.List{removed, kept}
			require.NoError(t, m.AddSuccessfulSubscriptions(conn, subs...), "manager must hold both subscriptions")
			for _, sub := range subs {
				require.NoError(t, conn.Subscriptions().Add(sub), "connection must hold each subscription")
			}

			if tc.partial {
				ws.setup.Unsubscriber = partialUnsubscriber(m)
				err := m.unsubscribeAndRelease(t.Context(), conn, conn.Subscriptions(), subs)
				require.ErrorIs(t, err, errSubscriptionRejected, "unsubscriber error must be returned")
			} else {
				require.NoError(t, m.unsubscribeAndRelease(t.Context(), conn, conn.Subscriptions(), subs[:1]), "unsubscribe must succeed")
			}

			assert.Nil(t, ws.subscriptions.Get(removed), "manager should remove the confirmed channel")
			assert.Nil(t, conn.Subscriptions().Get(removed), "connection should release the confirmed channel")
			assert.Same(t, kept, ws.subscriptions.Get(kept), "manager should keep the other channel")
			assert.Same(t, kept, conn.Subscriptions().Get(kept), "connection should keep the other channel")
		})
	}

	t.Run("connection loses the channel while unsubscribing", func(t *testing.T) {
		t.Parallel()
		m, conn := newManagedSubscriptionTestManager(t)
		ws := m.connections[conn]
		sub := &subscription.Subscription{Channel: "book"}
		require.NoError(t, m.AddSuccessfulSubscriptions(conn, sub), "manager must hold the channel")
		require.NoError(t, conn.Subscriptions().Add(sub), "connection must hold the channel")
		ws.setup.Unsubscriber = func(_ context.Context, c Connection, subs subscription.List) error {
			require.NoError(t, m.RemoveSubscriptions(c, subs...), "manager must confirm the unsubscribe")
			require.NoError(t, c.Subscriptions().Remove(sub), "connection must release the channel before the callback returns")
			return nil
		}

		err := m.unsubscribeAndRelease(t.Context(), conn, conn.Subscriptions(), subscription.List{sub})
		assert.ErrorIs(t, err, subscription.ErrNotFound, "release should report that the channel is already gone")
		assert.Nil(t, ws.subscriptions.Get(sub), "manager should keep the channel removed")
		assert.Nil(t, conn.Subscriptions().Get(sub), "connection should keep the channel removed")
	})
}

func TestUnsubscribeWithoutReleasing(t *testing.T) {
	t.Parallel()

	t.Run("empty list needs no connection", func(t *testing.T) {
		t.Parallel()
		m, _ := newManagedSubscriptionTestManager(t)
		assert.NoError(t, m.unsubscribeWithoutReleasing(t.Context(), nil, nil), "an empty unsubscribe should do nothing")
	})

	for _, tc := range []struct {
		name string
		conn Connection
		want error
	}{
		{name: "missing managed connection", want: common.ErrNilPointer},
		{name: "unknown connection", conn: &connection{URL: "wss://unknown.test/ws"}, want: errConnectionNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, _ := newManagedSubscriptionTestManager(t)
			err := m.unsubscribeWithoutReleasing(t.Context(), tc.conn, subscription.List{{Channel: "book"}})
			assert.ErrorIs(t, err, tc.want, "an invalid connection should return the expected error")
		})
	}

	t.Run("missing global unsubscriber", func(t *testing.T) {
		t.Parallel()
		err := NewManager().unsubscribeWithoutReleasing(t.Context(), nil, subscription.List{{Channel: "book"}})
		assert.ErrorIs(t, err, common.ErrNilPointer, "a missing unsubscriber should return a nil pointer error")
	})

	t.Run("global unsubscriber removes the channel", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.Unsubscriber = currySimpleUnsub(m)
		sub := &subscription.Subscription{Channel: "book"}
		require.NoError(t, m.AddSuccessfulSubscriptions(nil, sub), "global store must hold the subscription")

		require.NoError(t, m.unsubscribeWithoutReleasing(t.Context(), nil, subscription.List{sub}), "global unsubscribe must succeed")
		assert.Nil(t, m.subscriptions.Get(sub), "global store should release the channel")
		assert.Equal(t, subscription.UnsubscribedState, sub.State(), "unsubscriber should confirm removal")
	})

	t.Run("successful unsubscribe keeps the connection slot", func(t *testing.T) {
		t.Parallel()
		m, conn := newManagedSubscriptionTestManager(t)
		sub := &subscription.Subscription{Channel: "book"}
		require.NoError(t, m.AddSuccessfulSubscriptions(conn, sub), "manager must hold the subscription")
		require.NoError(t, conn.Subscriptions().Add(sub), "connection must hold the subscription")

		require.NoError(t, m.unsubscribeWithoutReleasing(t.Context(), conn, subscription.List{sub}), "unsubscribe must succeed")
		assert.Nil(t, m.connections[conn].subscriptions.Get(sub), "manager should remove the subscription")
		assert.Same(t, sub, conn.Subscriptions().Get(sub), "connection should retain the slot for resubscription")
	})

	t.Run("partial failure keeps both connection slots", func(t *testing.T) {
		t.Parallel()
		m, conn := newManagedSubscriptionTestManager(t)
		ws := m.connections[conn]
		ws.setup.Unsubscriber = partialUnsubscriber(m)
		removed := &subscription.Subscription{Channel: "book"}
		kept := &subscription.Subscription{Channel: "trades"}
		subs := subscription.List{removed, kept}
		require.NoError(t, m.AddSuccessfulSubscriptions(conn, subs...), "manager must hold both subscriptions")
		for _, sub := range subs {
			require.NoError(t, conn.Subscriptions().Add(sub), "connection must hold each subscription")
		}

		err := m.unsubscribeWithoutReleasing(t.Context(), conn, subs)
		require.ErrorIs(t, err, errSubscriptionRejected, "unsubscriber error must be returned")
		assert.Nil(t, ws.subscriptions.Get(removed), "manager should remove the first channel")
		assert.Same(t, kept, ws.subscriptions.Get(kept), "manager should retain the second channel")
		for _, sub := range subs {
			assert.Samef(t, sub, conn.Subscriptions().Get(sub), "connection should retain %s", sub.Channel)
		}
	})
}

func TestSubscribeWithoutRecording(t *testing.T) {
	t.Parallel()

	t.Run("nil entry rejects the whole batch", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.Subscriber = currySimpleSub(m)
		err := m.subscribeWithoutRecording(t.Context(), nil, subscription.List{{Channel: "book"}, nil})
		assert.ErrorIs(t, err, common.ErrNilPointer, "a nil entry should reject the batch")
		assert.Empty(t, m.subscriptions.List(), "the valid channel should not be added")
	})

	t.Run("missing global subscriber", func(t *testing.T) {
		t.Parallel()
		err := NewManager().subscribeWithoutRecording(t.Context(), nil, subscription.List{{Channel: "book"}})
		assert.ErrorIs(t, err, common.ErrNilPointer, "a missing subscriber should return a nil pointer error")
	})

	t.Run("global subscriber accepts the channel", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.Subscriber = currySimpleSub(m)
		sub := &subscription.Subscription{Channel: "book"}

		require.NoError(t, m.subscribeWithoutRecording(t.Context(), nil, subscription.List{sub}), "global subscription must succeed")
		assert.Same(t, sub, m.subscriptions.Get(sub), "global store should hold the accepted channel")
	})

	t.Run("global subscriber rejection preserves the cause", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.Subscriber = func(subscription.List) error { return errSubscriptionRejected }

		err := m.subscribeWithoutRecording(t.Context(), nil, subscription.List{{Channel: "book"}})
		assert.ErrorIs(t, err, ErrSubscriptionFailure, "subscriber errors should be reported as subscription failures")
		assert.ErrorIs(t, err, errSubscriptionRejected, "the original rejection should be preserved")
	})

	t.Run("accepted channel stays out of the connection store", func(t *testing.T) {
		t.Parallel()
		m, conn := newManagedSubscriptionTestManager(t)
		sub := &subscription.Subscription{Channel: "book"}

		require.NoError(t, m.subscribeWithoutRecording(t.Context(), conn, subscription.List{sub}), "subscribe must succeed")
		assert.Same(t, sub, m.connections[conn].subscriptions.Get(sub), "manager should hold the accepted channel")
		assert.Empty(t, conn.Subscriptions().List(), "connection should not record the accepted channel")
	})

	t.Run("resubscribe at capacity keeps the existing slot", func(t *testing.T) {
		t.Parallel()
		m, conn := newManagedSubscriptionTestManager(t)
		m.MaxSubscriptionsPerConnection = 1
		sub := &subscription.Subscription{Channel: "book"}
		require.NoError(t, conn.Subscriptions().Add(sub), "connection must already hold the subscription")
		require.NoError(t, sub.SetState(subscription.ResubscribingState), "subscription must be resubscribing")

		require.NoError(t, m.subscribeWithoutRecording(t.Context(), conn, subscription.List{sub}), "resubscription must succeed at capacity")
		assert.Same(t, sub, m.connections[conn].subscriptions.Get(sub), "manager should hold the accepted subscription")
		assert.Equal(t, subscription.SubscribedState, sub.State(), "subscriber should confirm the subscription")
		assert.Same(t, sub, conn.Subscriptions().Get(sub), "connection should retain the original subscription")

		extra := &subscription.Subscription{Channel: "trades"}
		err := m.subscribeWithoutRecording(t.Context(), conn, subscription.List{extra})
		assert.ErrorIs(t, err, errSubscriptionsExceedsLimit, "a new channel should exceed capacity")
		assert.Nil(t, m.connections[conn].subscriptions.Get(extra), "manager should not receive the extra channel")
	})

	t.Run("partial acceptance updates only the manager", func(t *testing.T) {
		t.Parallel()
		m, conn := newManagedSubscriptionTestManager(t)
		ws := m.connections[conn]
		ws.setup.Subscriber = partialSubscriber(m)
		accepted := &subscription.Subscription{Channel: "book"}
		rejected := &subscription.Subscription{Channel: "trades"}

		err := m.subscribeWithoutRecording(t.Context(), conn, subscription.List{accepted, rejected})
		require.ErrorIs(t, err, errSubscriptionRejected, "subscriber error must be returned")
		assert.Same(t, accepted, ws.subscriptions.Get(accepted), "manager should hold the accepted channel")
		assert.Nil(t, ws.subscriptions.Get(rejected), "manager should omit the rejected channel")
		assert.Empty(t, conn.Subscriptions().List(), "connection should not record either channel")
	})
}

func TestUnsubscribeFromSetup(t *testing.T) {
	t.Parallel()
	t.Run("refuses a setup without an unsubscriber", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleTestServer(t)
		m := newLifecycleTestManager(t)
		// A setup needs no unsubscriber when unsubscribing is not supported
		m.features.Unsubscribe = false
		setup := lifecycleTestSetup(&m, wsURL, "feeds", dial, channelGenerator("held"))
		setup.Unsubscriber = nil
		require.NoError(t, m.SetupNewConnection(setup), "SetupNewConnection must not error")
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		assert.ErrorIs(t, m.UnsubscribeFromSetup(t.Context(), "feeds", subscription.List{{Channel: "held"}}), errSetupUnsubscribesNothing, "UnsubscribeFromSetup should refuse a setup without an unsubscriber")
	})

	t.Run("unsubscribes on each connection holding one of its subscriptions", func(t *testing.T) {
		t.Parallel()
		type request struct {
			connection int
			channel    string
		}
		wsURL, dial := lifecycleTestServer(t)
		var m *Manager
		var connections []Connection
		var requests []request
		setup := lifecycleTestSetup(&m, wsURL, "feeds", dial, func(context.Context) (subscription.List, error) {
			return subscription.List{{Channel: "first"}, {Channel: "second"}, {Channel: "third"}}, nil
		})
		setup.Unsubscriber = func(_ context.Context, conn Connection, subs subscription.List) error {
			if !assert.False(t, m.m.TryLock(), "UnsubscribeFromSetup should hold the manager's lock while it unsubscribes") {
				m.m.Unlock()
			}
			for _, s := range subs {
				requests = append(requests, request{connection: slices.Index(connections, conn), channel: s.Channel})
			}
			return m.RemoveSubscriptions(conn, subs...)
		}
		m = newLifecycleTestManager(t, setup)
		m.MaxSubscriptionsPerConnection = 1
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		feeds := m.connectionManager[0]
		connections = m.snapshotManagedConnections(feeds)
		require.Len(t, connections, 3, "Connect must subscribe each feed on a connection of its own")
		require.NoError(t, m.UnsubscribeFromSetup(t.Context(), "feeds", subscription.List{{Channel: "third"}, {Channel: "first"}}), "UnsubscribeFromSetup must not error")
		assert.Equal(t, []request{{0, "first"}, {2, "third"}}, requests, "UnsubscribeFromSetup should unsubscribe each subscription once, on the connection holding it")
		assert.Equal(t, subscribedStates("second"), subscriptionStates(feeds.subscriptions), "UnsubscribeFromSetup should leave the setup its other subscription")
		assert.True(t, slices.Equal(connections[1:2], m.snapshotManagedConnections(feeds)), "UnsubscribeFromSetup should keep only the connection that still holds a subscription")
		for i, conn := range connections {
			held, ok := conn.(*connection)
			require.True(t, ok, "each of the setup's connections must be a *connection")
			assert.Equalf(t, i == 1, held.IsConnected(), "UnsubscribeFromSetup should close only a connection left without subscriptions, for connection %d", i)
		}
	})

	for _, tc := range []struct {
		name, lostDuring string
		optional, empty  bool
	}{
		{name: "keeps an idle connection when given an empty list", empty: true},
		{name: "leaves an idle connection lost while subscribing to the connection monitor", lostDuring: "subscribing"},
		{name: "leaves an idle connection lost while unsubscribing to the connection monitor", lostDuring: "unsubscribing"},
		{name: "leaves an optional setup's idle connection lost while subscribing to the connection monitor", lostDuring: "subscribing", optional: true},
		{name: "closes an idle connection that is still up"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleDropServer(t)
			wanted := subscription.List{{Channel: "first"}}
			var m *Manager
			var idle Connection
			setup := lifecycleTestSetup(&m, wsURL, "feeds", dial, func(context.Context) (subscription.List, error) { return wanted, nil })
			setup.MaxSubscriptions, setup.Optional = 1, tc.optional
			subscribe, unsubscribe := setup.Subscriber, setup.Unsubscriber
			setup.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
				if idle != nil || subs[0].Channel != "second" {
					return subscribe(ctx, conn, subs)
				}
				idle = conn
				if tc.lostDuring == "subscribing" {
					drop(t, idle)
				}
				return errDastardlyReason
			}
			setup.Unsubscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
				if tc.lostDuring == "unsubscribing" {
					drop(t, idle)
				}
				return unsubscribe(ctx, conn, subs)
			}
			m = newLifecycleTestManager(t, setup)
			require.NoError(t, m.Connect(t.Context()), "Connect must not error")
			wanted = subscription.List{{Channel: "first"}, {Channel: "second"}}
			require.ErrorIs(t, m.FlushChannels(t.Context()), errDastardlyReason, "FlushChannels must return the refused subscription")
			feeds := m.connectionManager[0]
			connections := m.snapshotManagedConnections(feeds)
			require.Len(t, connections, 2, "FlushChannels must keep the connection whose subscription is refused")
			if tc.empty {
				require.NoError(t, m.UnsubscribeFromSetup(t.Context(), "feeds", nil), "UnsubscribeFromSetup must accept an empty list")
				assert.True(t, slices.Equal(connections, m.snapshotManagedConnections(feeds)), "UnsubscribeFromSetup should close no connection for an empty list")
				return
			}
			require.NoError(t, m.UnsubscribeFromSetup(t.Context(), "feeds", subscription.List{{Channel: "first"}}), "UnsubscribeFromSetup must not error")
			assert.Zero(t, feeds.subscriptions.Len(), "UnsubscribeFromSetup should remove the subscription")
			if tc.lostDuring == "" {
				assert.Empty(t, m.snapshotManagedConnections(feeds), "UnsubscribeFromSetup should close both connections")
				return
			}
			assert.True(t, slices.Equal(connections, m.snapshotManagedConnections(feeds)), "UnsubscribeFromSetup should leave both connections to the connection monitor")
			assert.False(t, m.observeConnection(t.Context(), time.NewTimer(time.Hour)), "observeConnection should keep monitoring")
			if tc.optional {
				retryDue(m, feeds)
				m.retryOptionalSetups(t.Context())
			}
			assert.ElementsMatch(t, subscribedStates("first", "second"), subscriptionStates(feeds.subscriptions), "the connection monitor should reconnect the setup")
		})
	}

	t.Run("leaves every connection to the connection monitor when one of several idle ones is lost", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleDropServer(t)
		held := subscription.List{{Channel: "first"}, {Channel: "second"}, {Channel: "third"}, {Channel: "fourth"}, {Channel: "fifth"}}
		var m *Manager
		setup := lifecycleTestSetup(&m, wsURL, "feeds", dial, func(context.Context) (subscription.List, error) { return held, nil })
		setup.MaxSubscriptions = 1
		m = newLifecycleTestManager(t, setup)
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		connections := m.snapshotManagedConnections(m.connectionManager[0])
		require.Len(t, connections, len(held), "Connect must subscribe each feed on a connection of its own")
		for i := range 3 {
			_, err := m.unsubscribeFromConnection(t.Context(), connections[i], held[i:i+1])
			require.NoError(t, err, "unsubscribeFromConnection must not error")
		}
		drop(t, connections[1])
		require.NoError(t, m.UnsubscribeFromSetup(t.Context(), "feeds", held[3:4]), "UnsubscribeFromSetup must not error")
		assert.True(t, slices.Equal(connections, m.snapshotManagedConnections(m.connectionManager[0])), "UnsubscribeFromSetup should keep each of the setup's connections")
		for i, conn := range connections {
			assert.Equalf(t, i == 1, isLost(conn), "UnsubscribeFromSetup should close none of them, for connection %d", i)
		}
	})

	for _, tc := range []struct {
		name string
		// during and ended are whether the resubscription starts and ends during the call, and kept counts the connections
		// left registered
		during, lost, ended bool
		kept                int
		err                 error
	}{
		{name: "keeps a connection open whose subscription is already being resubscribed", kept: 1},
		{name: "keeps a connection open whose subscription is resubscribed during the call", during: true, kept: 1},
		{name: "leaves a connection lost while its subscription is resubscribed to the connection monitor", during: true, lost: true, kept: 1, err: errWebsocketIsDisconnected},
		{name: "leaves every connection to the connection monitor when a lost one's resubscription fails during the call", lost: true, ended: true, kept: 2, err: errWebsocketIsDisconnected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleDropServer(t)
			first, second := &subscription.Subscription{Channel: "first"}, &subscription.Subscription{Channel: "second"}
			wanted := subscription.List{first, second}
			var m *Manager
			var connections []Connection
			var resume func() error
			setup := lifecycleTestSetup(&m, wsURL, "feeds", dial, func(context.Context) (subscription.List, error) { return wanted, nil })
			setup.MaxSubscriptions = 1
			resubscribe := func() {
				resume = pauseResubscription(t, m, connections[0], false, first)
				if tc.lost {
					drop(t, connections[0])
				}
			}
			end := func() {
				require.ErrorIs(t, resume(), tc.err, "ResubscribeFromConnection must fail only on a lost connection")
			}
			unsubscribe := setup.Unsubscriber
			setup.Unsubscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
				if subs[0] == second && tc.during {
					resubscribe()
				}
				if subs[0] == second && tc.ended {
					end()
				}
				return unsubscribe(ctx, conn, subs)
			}
			m = newLifecycleTestManager(t, setup)
			require.NoError(t, m.Connect(t.Context()), "Connect must not error")
			feeds := m.connectionManager[0]
			connections = m.snapshotManagedConnections(feeds)
			require.Len(t, connections, 2, "Connect must subscribe each feed on a connection of its own")
			if !tc.during {
				resubscribe()
			}
			wanted = subscription.List{first}
			require.NoError(t, m.UnsubscribeFromSetup(t.Context(), "feeds", subscription.List{second}), "UnsubscribeFromSetup must not error")
			assert.True(t, slices.Equal(connections[:tc.kept], m.snapshotManagedConnections(feeds)), "UnsubscribeFromSetup should keep the connection of the resubscribed subscription")
			assert.Equal(t, tc.lost, isLost(connections[0]), "UnsubscribeFromSetup should leave the connection to the resubscription")
			if !tc.ended {
				end()
			}
			if tc.lost {
				assert.False(t, m.observeConnection(t.Context(), time.NewTimer(time.Hour)), "observeConnection should keep monitoring")
			}
			assert.Equal(t, subscribedStates("first"), subscriptionStates(feeds.subscriptions), "the setup should hold the resubscribed subscription")
			connections = m.snapshotManagedConnections(feeds)
			assert.Len(t, connections, 1, "the resubscribed subscription should have its connection")
			assert.Equal(t, [][]string{{"first"}}, connectionChannels(connections), "the resubscribed subscription should be recorded on its connection")
			assert.False(t, slices.ContainsFunc(connections, isLost), "the connection should be up")
		})
	}

	for _, tc := range []struct {
		name string
		// unsubscribed counts how many of the two subscriptions being resubscribed the call unsubscribes, and kept indexes the
		// first connection it leaves registered
		unsubscribed, kept int
		own                bool  // whether the call is passed the setup's own subscriptions, rather than new ones
		err                error // what the resubscription returns
	}{
		{name: "keeps a connection open that is resubscribing another subscription than it unsubscribes", unsubscribed: 1},
		{name: "closes a connection whose resubscribed subscriptions it unsubscribes", unsubscribed: 2, kept: 1, err: errWebsocketIsDisconnected},
		{name: "closes a connection whose own resubscribed subscriptions it is passed", unsubscribed: 2, kept: 1, own: true, err: errWebsocketIsDisconnected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleTestServer(t)
			var m *Manager
			subs := channelSubscriptions("first", "second", "third")
			setup := lifecycleTestSetup(&m, wsURL, "feeds", dial, func(context.Context) (subscription.List, error) { return subs, nil })
			setup.MaxSubscriptions = 2
			m = newLifecycleTestManager(t, setup)
			require.NoError(t, m.Connect(t.Context()), "Connect must not error")
			feeds := m.connectionManager[0]
			connections := m.snapshotManagedConnections(feeds)
			require.Len(t, connections, 2, "Connect must subscribe two of the feeds on one connection and the third on another")
			resume := pauseResubscription(t, m, connections[0], true, subs[:2]...)
			unsubs := subs[:tc.unsubscribed]
			if !tc.own {
				unsubs = channelSubscriptions(channelNames(unsubs)...)
			}
			require.NoError(t, m.UnsubscribeFromSetup(t.Context(), "feeds", unsubs), "UnsubscribeFromSetup must not error")
			assert.True(t, slices.Equal(connections[tc.kept:], m.snapshotManagedConnections(feeds)), "UnsubscribeFromSetup should close only a connection left with none of its subscriptions")
			require.ErrorIs(t, resume(), tc.err, "ResubscribeFromConnection must fail only once its connection is closed")
			assert.ElementsMatch(t, subscribedStates(channelNames(subs[tc.unsubscribed:])...), subscriptionStates(feeds.subscriptions), "the setup should hold the subscriptions left to it")
		})
	}

	for _, tc := range []struct {
		name       string
		lostBefore bool
	}{
		{name: "closes a connection lost before it is emptied, which restores the setup", lostBefore: true},
		{name: "closes a connection lost as it is emptied, which restores the setup"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleDropServer(t)
			var m *Manager
			setup := lifecycleTestSetup(&m, wsURL, "feeds", dial, func(context.Context) (subscription.List, error) {
				return subscription.List{{Channel: "first"}, {Channel: "second"}}, nil
			})
			setup.MaxSubscriptions = 1
			unsubscribe := setup.Unsubscriber
			setup.Unsubscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
				if !tc.lostBefore {
					drop(t, conn)
				}
				return unsubscribe(ctx, conn, subs)
			}
			m = newLifecycleTestManager(t, setup)
			require.NoError(t, m.Connect(t.Context()), "Connect must not error")
			connections := m.snapshotManagedConnections(m.connectionManager[0])
			require.Len(t, connections, 2, "Connect must subscribe each feed on a connection of its own")
			m.reportConnectionsLost(t.Context(), errDastardlyReason)
			require.Len(t, drainReports(m), 1, "the setup must be reported lost")
			if tc.lostBefore {
				drop(t, connections[0])
			}
			require.NoError(t, m.UnsubscribeFromSetup(t.Context(), "feeds", subscription.List{{Channel: "first"}}), "UnsubscribeFromSetup must not error")
			assert.Equal(t, []any{"feeds"}, restoredFilters(t, m), "UnsubscribeFromSetup should report the setup restored, as its other connection is up")
			assert.False(t, m.observeConnection(t.Context(), time.NewTimer(time.Hour)), "observeConnection should keep monitoring")
			assert.True(t, slices.Equal(connections[1:], m.snapshotManagedConnections(m.connectionManager[0])), "the connection monitor should leave the setup's other connection up")
		})
	}

	type role string
	filters := []any{"feeds", role("feeds"), nil}
	for i, name := range []string{"unsubscribes from the setup with a string message filter", "unsubscribes from the setup with a message filter of another type and the same text", "unsubscribes from the setup with a nil message filter"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleTestServer(t)
			var m *Manager
			setups := make([]*ConnectionSetup, len(filters))
			for j, filter := range filters {
				setups[j] = lifecycleTestSetup(&m, wsURL, filter, dial, channelGenerator("held"))
			}
			m = newLifecycleTestManager(t, setups...)
			require.NoError(t, m.Connect(t.Context()), "Connect must not error")
			require.NoError(t, m.UnsubscribeFromSetup(t.Context(), filters[i], subscription.List{{Channel: "held"}}), "UnsubscribeFromSetup must not error")
			var holding []any
			for _, ws := range m.connectionManager {
				if ws.subscriptions.Len() != 0 {
					holding = append(holding, ws.setup.MessageFilter)
				}
			}
			assert.Equal(t, slices.Delete(slices.Clone(filters), i, i+1), holding, "UnsubscribeFromSetup should unsubscribe only from the setup with the message filter")
		})
	}

	t.Run("sends nothing from a list it refuses and passes on its caller's context", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleTestServer(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		requests := 0
		var m *Manager
		setup := lifecycleTestSetup(&m, wsURL, "feeds", dial, channelGenerator("held"))
		setup.Unsubscriber = func(ctx context.Context, _ Connection, _ subscription.List) error {
			requests++
			cancel()
			return ctx.Err()
		}
		m = newLifecycleTestManager(t, setup)
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		assert.ErrorIs(t, m.UnsubscribeFromSetup(ctx, "feeds", subscription.List{{Channel: "held"}, {Channel: "held"}}), subscription.ErrDuplicate, "UnsubscribeFromSetup should refuse a list holding a subscription twice")
		assert.ErrorIs(t, m.UnsubscribeFromSetup(ctx, "feeds", subscription.List{{Channel: "held"}, {Channel: "unknown"}}), subscription.ErrNotFound, "UnsubscribeFromSetup should refuse a list holding a subscription the setup does not hold")
		assert.Zero(t, requests, "UnsubscribeFromSetup should send nothing from a list it refuses")
		assert.ErrorIs(t, m.UnsubscribeFromSetup(ctx, "feeds", subscription.List{{Channel: "held"}}), context.Canceled, "UnsubscribeFromSetup should return its unsubscriber's error, here the cancellation of its caller's context")
		assert.Equal(t, 1, requests, "UnsubscribeFromSetup should call the unsubscriber once")
		assert.Equal(t, subscribedStates("held"), subscriptionStates(m.connectionManager[0].subscriptions), "UnsubscribeFromSetup should keep a subscription whose unsubscribe fails")
	})

	removeAll := func(m *Manager, conn Connection, subs subscription.List) error {
		return m.RemoveSubscriptions(conn, subs...)
	}
	for _, tc := range []struct {
		name        string
		channels    []string // unsubscribed from: the setup's connection holds "held", and the setup alone "stray" and "adrift"
		unsubscribe func(*Manager, Connection, subscription.List) error
		err         error
		requests    int
		left        []string
	}{
		{name: "removes one its connection holds", channels: []string{"held"}, unsubscribe: removeAll, requests: 1, left: []string{"stray", "adrift"}},
		{name: "keeps one whose unsubscribe is refused", channels: []string{"held"}, unsubscribe: func(*Manager, Connection, subscription.List) error {
			return errDastardlyReason
		}, err: errDastardlyReason, requests: 1, left: []string{"held", "stray", "adrift"}},
		{name: "reports one its unsubscriber leaves held", channels: []string{"held"}, unsubscribe: func(*Manager, Connection, subscription.List) error {
			return nil
		}, err: ErrSubscriptionsNotRemoved, requests: 1, left: []string{"held", "stray", "adrift"}},
		{name: "removes one on none of its connections", channels: []string{"stray"}, left: []string{"held", "adrift"}},
		{name: "removes several on none of its connections", channels: []string{"stray", "adrift"}, left: []string{"held"}},
		{name: "removes one its connection holds and one on none", channels: []string{"stray", "held"}, unsubscribe: removeAll, requests: 1, left: []string{"adrift"}},
		{name: "refuses one it does not hold", channels: []string{"unknown"}, err: subscription.ErrNotFound, left: []string{"held", "stray", "adrift"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleTestServer(t)
			requests := 0
			var m *Manager
			setup := lifecycleTestSetup(&m, wsURL, "feeds", dial, channelGenerator("held"))
			setup.Unsubscriber = func(_ context.Context, conn Connection, subs subscription.List) error {
				requests++
				return tc.unsubscribe(m, conn, subs)
			}
			m = newLifecycleTestManager(t, setup)
			require.NoError(t, m.Connect(t.Context()), "Connect must not error")
			feeds := m.connectionManager[0]
			for _, channel := range []string{"stray", "adrift"} {
				require.NoError(t, feeds.subscriptions.Add(&subscription.Subscription{Channel: channel}), "Add must not error")
			}
			m.m.Lock()
			err := m.unsubscribeFromSetup(t.Context(), feeds, channelSubscriptions(tc.channels...))
			m.m.Unlock()
			assert.ErrorIs(t, err, tc.err, "unsubscribeFromSetup should return the expected error")
			assert.Equal(t, tc.requests, requests, "unsubscribeFromSetup should call the unsubscriber only for a subscription a connection holds")
			assert.ElementsMatch(t, tc.left, channelNames(feeds.subscriptions.List()), "unsubscribeFromSetup should remove only a subscription it unsubscribes")
		})
	}
}

func TestConnectedSetup(t *testing.T) {
	t.Parallel()
	type role string
	for _, tc := range []struct {
		name                           string
		legacy, disabled, disconnected bool
		messageFilter                  any
		// exp indexes the setup returned
		exp int
		err error
	}{
		{name: "first setup", messageFilter: "public"},
		{name: "later setup", messageFilter: "account", exp: 2},
		{name: "message filter of another type with the same text", messageFilter: role("account"), exp: 1},
		{name: "nil message filter", exp: 3},
		{name: "unknown message filter", messageFilter: "orders", err: ErrRequestRouteNotFound},
		{name: "single connection", legacy: true, messageFilter: "account", err: errCannotObtainOutboundConnection},
		{name: "disabled websocket", disabled: true, messageFilter: "account", err: ErrWebsocketNotEnabled},
		{name: "disconnected websocket", disconnected: true, messageFilter: "account", err: ErrNotConnected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := NewManager()
			m.useMultiConnectionManagement = !tc.legacy
			m.setEnabled(!tc.disabled)
			if !tc.disconnected {
				m.setState(connectedState)
			}
			for _, filter := range []any{"public", role("account"), "account", nil} {
				m.connectionManager = append(m.connectionManager, &websocket{setup: &ConnectionSetup{MessageFilter: filter}})
			}
			m.m.Lock()
			ws, err := m.connectedSetup(tc.messageFilter)
			m.m.Unlock()
			require.ErrorIs(t, err, tc.err, "connectedSetup must return a setup only while the manager is connected")
			if tc.err != nil {
				assert.Nil(t, ws, "connectedSetup should return no setup with an error")
				return
			}
			assert.Same(t, m.connectionManager[tc.exp], ws, "connectedSetup should return the setup with the message filter")
		})
	}
}

type subscribeToSetupContextKey string

const subscribeToSetupCallerKey subscribeToSetupContextKey = "subscribe-to-setup"

// The context key registry is process-wide, so the key is registered before any test runs
func init() {
	common.RegisterContextKey(subscribeToSetupCallerKey)
}

// resubscriptionsHeld returns a hook that checks that no resubscription can start or end when it is called
func resubscriptionsHeld(t *testing.T, m *Manager) func() {
	t.Helper()
	return func() {
		if !assert.False(t, m.resubscribingMu.TryLock(), "no resubscription should start or end until the idle connections are shut down") {
			m.resubscribingMu.Unlock()
		}
	}
}

func TestCloseIdleConnections(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                               string
		subscriptionsRequired, authenticatedOnly, optional bool
		authenticated, stray, refused                      bool
		dials, authentications                             int32
		err                                                error
	}{
		{name: "authenticated only setup without authentication", authenticatedOnly: true},
		{name: "optional authenticated only setup without authentication", authenticatedOnly: true, optional: true},
		{name: "authenticated only setup with authentication", authenticatedOnly: true, authenticated: true, dials: 1, authentications: 1},
		{name: "setup without authentication", dials: 1},
		{name: "optional setup", optional: true, dials: 1},
		{name: "setup that holds a stray subscription", stray: true, dials: 1},
		{name: "setup whose subscriptions are required", subscriptionsRequired: true, authenticated: true},
		{name: "authenticated only setup whose subscriptions are required", subscriptionsRequired: true, authenticatedOnly: true, authenticated: true},
		{name: "setup whose dial is refused", refused: true, dials: 1, err: errDastardlyReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := newAuthenticatedOnlyManager(t, authenticatedOnlyOptions{})
			a.m.SetCanUseAuthenticatedEndpoints(false)
			require.NoError(t, a.m.Connect(t.Context()), "Connect must not error")
			require.Zero(t, a.dials.Load(), "Connect must skip the private setup without authentication")
			a.private.setup.SubscriptionsNotRequired, a.private.setup.AuthenticatedOnly, a.private.setup.Optional = !tc.subscriptionsRequired, tc.authenticatedOnly, tc.optional
			a.m.SetCanUseAuthenticatedEndpoints(tc.authenticated)
			if tc.stray {
				require.NoError(t, a.private.subscriptions.Add(&subscription.Subscription{Channel: "stray"}), "Add must not error")
			}
			a.refusing.Store(tc.refused)
			a.m.m.Lock()
			err := a.m.closeIdleConnections(t.Context(), a.private, nil)
			a.m.m.Unlock()
			require.ErrorIs(t, err, tc.err, "closeIdleConnections must return a refused dial's error, and nil otherwise")
			assert.Equal(t, tc.dials, a.dials.Load(), "closeIdleConnections should connect a setup left without connections only when its subscriptions are not required and it may be connected")
			assert.Equal(t, tc.authentications, a.authentications.Load(), "closeIdleConnections should authenticate only with authentication")
		})
	}

	for _, tc := range []struct {
		name                                                  string
		subscriptionsNotRequired, authenticatedOnly, optional bool
		// held counts each connection's subscriptions, and kept indexes the connections left up
		held, kept []int
		// resubscribing indexes the connections with subscriptions being resubscribed, and says whether each is wanted
		resubscribing map[int][]bool
	}{
		{name: "closes each idle connection", held: []int{0, 1, 0}, kept: []int{1}},
		{name: "closes every connection when all are idle", held: []int{0, 0}},
		{name: "keeps one of a setup whose subscriptions are not required when all are idle", subscriptionsNotRequired: true, held: []int{0, 0}, kept: []int{0}},
		{name: "keeps one of an authenticated only setup left without authentication", subscriptionsNotRequired: true, authenticatedOnly: true, held: []int{0}, kept: []int{0}},
		{name: "keeps one of an optional setup whose subscriptions are not required", subscriptionsNotRequired: true, optional: true, held: []int{0}, kept: []int{0}},
		{name: "closes the idle ones of a setup whose subscriptions are not required beside one in use", subscriptionsNotRequired: true, held: []int{0, 2, 0}, kept: []int{1}},
		{name: "closes nothing when every connection is in use", held: []int{1, 1}, kept: []int{0, 1}},
		{name: "closes the idle one beside one whose subscription is being resubscribed", held: []int{0, 0, 1}, resubscribing: map[int][]bool{1: {true}}, kept: []int{1, 2}},
		{name: "closes the idle one of a setup whose subscriptions are not required beside one whose subscription is being resubscribed", subscriptionsNotRequired: true, held: []int{0, 0}, resubscribing: map[int][]bool{1: {true}}, kept: []int{1}},
		{name: "closes one whose resubscribed subscriptions are not wanted", held: []int{0, 0}, resubscribing: map[int][]bool{0: {false, false}, 1: {true, false}}, kept: []int{1}},
		{name: "keeps one whose resubscribed subscription is not wanted when a setup is to keep one", subscriptionsNotRequired: true, held: []int{0, 0}, resubscribing: map[int][]bool{0: {false}}, kept: []int{0}},
	} {
		test := func(t *testing.T, setupHolds subscription.List) {
			t.Helper()
			t.Parallel()
			m := NewManager()
			ws := &websocket{setup: &ConnectionSetup{SubscriptionsNotRequired: tc.subscriptionsNotRequired, AuthenticatedOnly: tc.authenticatedOnly, Optional: tc.optional}, subscriptions: subscription.NewStore()}
			for _, s := range setupHolds {
				require.NoError(t, ws.subscriptions.Add(s), "Add must not error")
			}
			connections := make([]*fakeConnection, len(tc.held))
			for i, held := range tc.held {
				connections[i] = &fakeConnection{subscriptions: subscription.NewStore(), subscriptionsHook: resubscriptionsHeld(t, m), shutdownHook: resubscriptionsHeld(t, m), shutdownErr: errDastardlyReason}
				for j := range held {
					require.NoError(t, connections[i].subscriptions.Add(&subscription.Subscription{Channel: strconv.Itoa(j)}), "Add must not error")
				}
				m.trackConnection(connections[i], ws)
			}
			resubscribing := map[*subscription.Store]Connection{}
			for i, calls := range tc.resubscribing {
				for _, wanted := range calls {
					subs, err := subscription.NewStoreFromList(subscription.List{{Channel: "resubscribed", Authenticated: wanted}})
					require.NoError(t, err, "NewStoreFromList must not error")
					m.trackResubscription(connections[i], subs)
					resubscribing[subs] = nil
					if slices.Contains(tc.kept, i) {
						resubscribing[subs] = connections[i]
					}
				}
			}
			m.m.Lock()
			err := m.closeIdleConnections(t.Context(), ws, func(resubscribing *subscription.Store) subscription.List { return resubscribing.List().Private() })
			m.m.Unlock()
			require.NoError(t, err, "closeIdleConnections must not return an idle connection's shutdown error")
			assert.True(t, m.resubscribingMu.TryLock(), "closeIdleConnections should let resubscriptions start again")
			assert.True(t, maps.Equal(resubscribing, m.resubscribing), "closeIdleConnections should mark as closed only the resubscriptions on the connections it closes")
			var kept []int
			var up []Connection
			for i, conn := range connections {
				if !conn.shutdownCalled {
					kept, up = append(kept, i), append(up, conn)
				}
			}
			assert.Equal(t, tc.kept, kept, "closeIdleConnections should close only connections without subscriptions, keeping one when a setup does not require any")
			assert.ElementsMatch(t, up, m.snapshotManagedConnections(ws), "closeIdleConnections should forget the connections it closes, and no others")
		}
		// A subscription that the setup has on no connection changes nothing
		t.Run(tc.name, func(t *testing.T) { test(t, nil) })
		t.Run(tc.name+" when the setup holds a stray subscription", func(t *testing.T) { test(t, subscription.List{{Channel: "stray"}}) })
	}

	t.Run("lets resubscriptions start while it waits for a disconnect hook", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m := NewManager()
			ws := &websocket{setup: &ConnectionSetup{OnDisconnect: func(context.Context, Connection) {}}, subscriptions: subscription.NewStore()}
			conn, reader := &fakeConnection{subscriptions: subscription.NewStore()}, make(chan struct{})
			m.trackConnection(conn, ws)
			m.readersDone = map[Connection]chan struct{}{conn: reader}
			result := make(chan error, 1)
			go func() {
				m.m.Lock()
				defer m.m.Unlock()
				result <- m.closeIdleConnections(t.Context(), ws, nil)
			}()
			synctest.Wait()
			assert.True(t, conn.shutdownCalled, "closeIdleConnections should close the idle connection")
			assert.Empty(t, result, "closeIdleConnections should wait for the reader of the connection it closes")
			assert.True(t, m.resubscribingMu.TryLock(), "closeIdleConnections should let a resubscription start, as the reader may be waiting for it")
			close(reader)
			synctest.Wait()
			require.Len(t, result, 1, "closeIdleConnections must return once the reader has stopped")
			assert.NoError(t, <-result, "closeIdleConnections should not error")
		})
	})
}

func TestIsIdle(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// held lists the channels of the connection's subscriptions, back those that the setup has on no connection, and old
		// those of which the first of two other connections has a record that isn't the setup's
		held, back, old []string
		elsewhere       [2][]string // the channels of the other connections' subscriptions
		// resubscribing lists the channels of each resubscription in progress on the connection, and beside of those on the
		// first of the others: "first" and "second" are wanted
		resubscribing, beside [][]string
		idle                  bool
	}{
		{name: "connection without subscriptions", idle: true},
		{name: "connection with a subscription", held: []string{"first"}},
		{name: "connection whose wanted subscription is off", resubscribing: [][]string{{"first"}}},
		{name: "connection whose wanted subscription the setup has back", resubscribing: [][]string{{"first"}}, back: []string{"first"}},
		{name: "connection whose wanted subscription is back", held: []string{"first"}, resubscribing: [][]string{{"first"}}},
		{name: "connection whose wanted subscription another has", resubscribing: [][]string{{"first"}}, elsewhere: [2][]string{1: {"first"}}, idle: true},
		{name: "connection whose wanted subscriptions two others have", resubscribing: [][]string{{"first", "second"}}, elsewhere: [2][]string{{"first"}, {"second"}}, idle: true},
		{name: "connection whose wanted subscription another has an old record of", resubscribing: [][]string{{"first"}}, old: []string{"first"}},
		{name: "connection whose wanted subscription the setup has back while another has an old record of it", resubscribing: [][]string{{"first"}}, back: []string{"first"}, old: []string{"first"}},
		{name: "connection whose wanted subscription another has while a third has an old record of it", resubscribing: [][]string{{"first"}}, elsewhere: [2][]string{1: {"first"}}, old: []string{"first"}, idle: true},
		{name: "connection whose resubscribed subscription is not wanted", resubscribing: [][]string{{"third"}}, idle: true},
		{name: "connection with none to wait for in a resubscription of several", resubscribing: [][]string{{"first", "third"}}, elsewhere: [2][]string{1: {"first"}}, idle: true},
		{name: "connection with none to wait for among several resubscriptions", resubscribing: [][]string{{"first"}, {"third"}}, elsewhere: [2][]string{1: {"first"}}, idle: true},
		{name: "connection with one to wait for in a resubscription of several", resubscribing: [][]string{{"first", "second", "third"}}, elsewhere: [2][]string{1: {"first"}}},
		{name: "connection with one to wait for among several resubscriptions", resubscribing: [][]string{{"first"}, {"second"}, {"third"}}, elsewhere: [2][]string{1: {"second"}}},
		{name: "connection with a subscription beside one not to wait for", held: []string{"second"}, resubscribing: [][]string{{"third"}}},
		{name: "connection with a subscription beside one that another has", held: []string{"second"}, resubscribing: [][]string{{"first"}}, elsewhere: [2][]string{1: {"first"}}},
		{name: "connection without subscriptions while another waits for one", beside: [][]string{{"first"}}, idle: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, ws := NewManager(), &websocket{subscriptions: subscription.NewStore()}
			conn, others := &fakeConnection{subscriptions: subscription.NewStore()}, [2]*fakeConnection{{subscriptions: subscription.NewStore()}, {subscriptions: subscription.NewStore()}}
			add := func(channels []string, stores ...*subscription.Store) {
				for _, sub := range channelSubscriptions(channels...) {
					for _, store := range stores {
						require.NoError(t, store.Add(sub), "Add must not error")
					}
				}
			}
			add(tc.held, ws.subscriptions, conn.subscriptions)
			add(tc.back, ws.subscriptions)
			add(tc.old, others[0].subscriptions)
			for i, channels := range tc.elsewhere {
				add(channels, ws.subscriptions, others[i].subscriptions)
			}
			for c, resubscriptions := range map[*fakeConnection][][]string{conn: tc.resubscribing, others[0]: tc.beside, others[1]: nil} {
				c.subscriptionsHook = resubscriptionsHeld(t, m)
				for _, channels := range resubscriptions {
					resubscribing, err := subscription.NewStoreFromList(channelSubscriptions(channels...))
					require.NoError(t, err, "NewStoreFromList must not error")
					m.trackResubscription(c, resubscribing)
				}
			}
			m.resubscribingMu.Lock()
			defer m.resubscribingMu.Unlock()
			asked := 0
			assert.Equal(t, tc.idle, m.isIdle(ws, []Connection{conn, others[0], others[1]}, conn, func(resubscribing *subscription.Store) subscription.List {
				asked++
				return resubscribing.Contained(channelSubscriptions("second", "first"))
			}), "isIdle should report a connection idle only without subscriptions, held or to wait for")
			if tc.idle {
				assert.Equal(t, len(tc.resubscribing), asked, "isIdle should look at each resubscription of a connection it reports idle")
			}
		})
	}

	t.Run("connection whose wanted subscription returns once it was found empty", func(t *testing.T) {
		t.Parallel()
		m, ws := NewManager(), &websocket{subscriptions: subscription.NewStore()}
		subs := channelSubscriptions("first")
		require.NoError(t, ws.subscriptions.Add(subs[0]), "Add must not error")
		conn, reads := &fakeConnection{subscriptions: subscription.NewStore()}, 0
		conn.subscriptionsHook = func() {
			reads++
			if reads == 2 {
				assert.NoError(t, conn.subscriptions.Add(subs[0]), "Add should not error")
			}
		}
		resubscribing, err := subscription.NewStoreFromList(subs)
		require.NoError(t, err, "NewStoreFromList must not error")
		m.trackResubscription(conn, resubscribing)
		m.resubscribingMu.Lock()
		defer m.resubscribingMu.Unlock()
		assert.False(t, m.isIdle(ws, []Connection{conn}, conn, (*subscription.Store).List), "isIdle should not take a subscription back on its connection for one that another has")
	})
}

func TestCopyResubscribing(t *testing.T) {
	t.Parallel()
	m := NewManager()
	subs := channelSubscriptions("open", "closed", "keyed", "equal", "other")
	subs[2].SetKey("keyed")
	for i, resubscribed := range []subscription.List{{subs[0], subs[2]}, {subs[1]}, channelSubscriptions("equal")} {
		require.NoError(t, resubscribed.SetStates(subscription.ResubscribingState), "SetStates must not error")
		resubscribing, err := subscription.NewStoreFromList(resubscribed)
		require.NoError(t, err, "NewStoreFromList must not error")
		m.trackResubscription(new(fakeConnection), resubscribing)
		if i == 1 {
			m.resubscribing[resubscribing] = nil
		}
	}
	passed := slices.Clone(subs)
	copied := m.copyResubscribing(passed)
	assert.True(t, slices.Equal(subs, passed), "copyResubscribing should leave the list it is passed as it is")
	require.Len(t, copied, len(subs), "copyResubscribing must return every subscription")
	for i, s := range copied {
		if i > 2 {
			assert.Samef(t, subs[i], s, "copyResubscribing should return %s itself, as it isn't being resubscribed", s)
			continue
		}
		assert.NotSamef(t, subs[i], s, "copyResubscribing should copy %s, whether its resubscription's connection is open or closed", s)
		assert.Equalf(t, subscription.InactiveState, s.State(), "copyResubscribing should return a copy of %s that isn't being resubscribed", s)
		assert.Equalf(t, subscription.ResubscribingState, subs[i].State(), "copyResubscribing should leave the state of %s as it is", s)
	}
	store, err := subscription.NewStoreFromList(copied)
	require.NoError(t, err, "NewStoreFromList must not error")
	assert.Empty(t, store.Missing(subs), "copyResubscribing should leave each copy found by the subscription it stands in for")

	var calls sync.WaitGroup
	for range 10 { // The race detector reports copies made while a resubscription starts or ends
		calls.Go(func() { m.trackResubscription(new(fakeConnection), subscription.NewStore())() })
		calls.Go(func() { m.copyResubscribing(subs) })
	}
	calls.Wait()
}

func TestTrackResubscription(t *testing.T) {
	t.Parallel()
	m := NewManager()
	conn, other := &fakeConnection{subscriptions: subscription.NewStore()}, &fakeConnection{subscriptions: subscription.NewStore()}
	first, second, third := subscription.NewStore(), subscription.NewStore(), subscription.NewStore()
	endFirst := m.trackResubscription(conn, first)
	m.trackResubscription(conn, second)
	m.trackResubscription(other, third)
	require.Len(t, m.resubscribing, 3, "trackResubscription must record each resubscription")
	assert.Same(t, conn, m.resubscribing[first], "trackResubscription should record a resubscription's connection")
	assert.Same(t, other, m.resubscribing[third], "trackResubscription should record another connection's resubscription")
	m.resubscribing[first] = nil
	endFirst()
	require.Len(t, m.resubscribing, 2, "only the resubscription that has ended must be forgotten, though its connection was closed")
	assert.Same(t, conn, m.resubscribing[second], "the connection's other resubscription should stay recorded")

	var resubscriptions sync.WaitGroup
	for range 10 {
		resubscriptions.Go(func() { m.trackResubscription(conn, subscription.NewStore())() })
	}
	resubscriptions.Wait()
	assert.Len(t, m.resubscribing, 2, "resubscriptions that end side by side should leave only the others recorded")
}

func TestSubscribeToSetup(t *testing.T) {
	t.Parallel()
	legacy := NewManager()
	require.NoError(t, legacy.Setup(newDefaultSetup()), "Setup must not error")
	assert.ErrorIs(t, legacy.SubscribeToSetup(t.Context(), "feeds", nil), errCannotObtainOutboundConnection, "SubscribeToSetup should require multi-connection management")
	assert.ErrorIs(t, legacy.UnsubscribeFromSetup(t.Context(), "feeds", nil), errCannotObtainOutboundConnection, "UnsubscribeFromSetup should require multi-connection management")

	wsURL, dial := lifecycleTestServer(t)
	var m *Manager
	none := func(context.Context) (subscription.List, error) { return nil, nil }
	idle := lifecycleTestSetup(&m, wsURL, "idle", dial, none)
	idle.SubscriptionsNotRequired = true
	requestsOnly := &ConnectionSetup{
		URL:                      wsURL,
		MessageFilter:            "requests only",
		Connector:                dial,
		Handler:                  func(context.Context, Connection, []byte) error { return nil },
		SubscriptionsNotRequired: true,
	}
	manual := lifecycleTestSetup(&m, wsURL, "manual", dial, nil)
	manual.SubscriptionsNotRequired = true
	m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "feeds", dial, none), idle, requestsOnly, manual)
	feeds, requests, manualSetup := m.connectionManager[0], m.connectionManager[1], m.connectionManager[3]
	sub := &subscription.Subscription{Channel: "runtime"}

	require.ErrorIs(t, m.SubscribeToSetup(t.Context(), "feeds", subscription.List{sub}), ErrNotConnected, "SubscribeToSetup must require a connected manager")
	require.ErrorIs(t, m.UnsubscribeFromSetup(t.Context(), "feeds", subscription.List{sub}), ErrNotConnected, "UnsubscribeFromSetup must require a connected manager")
	require.NoError(t, m.Connect(t.Context()), "Connect must not error")
	require.Empty(t, m.snapshotManagedConnections(feeds), "Connect must not dial a setup without subscriptions")
	requestConnections := m.snapshotManagedConnections(requests)
	require.Len(t, requestConnections, 1, "Connect must dial a setup kept without subscriptions")
	manualConnections := m.snapshotManagedConnections(manualSetup)
	require.Len(t, manualConnections, 1, "Connect must dial a setup kept without a subscription generator")

	assert.ErrorIs(t, m.SubscribeToSetup(t.Context(), "unknown", subscription.List{sub}), ErrRequestRouteNotFound, "SubscribeToSetup should reject an unknown filter")
	assert.ErrorIs(t, m.SubscribeToSetup(t.Context(), "feeds", subscription.List{nil}), common.ErrNilPointer, "SubscribeToSetup should reject a nil subscription")
	assert.ErrorIs(t, m.UnsubscribeFromSetup(t.Context(), "feeds", subscription.List{nil}), common.ErrNilPointer, "UnsubscribeFromSetup should reject a nil subscription")
	assert.NoError(t, m.SubscribeToSetup(t.Context(), "feeds", nil), "SubscribeToSetup should accept an empty list")
	assert.Empty(t, m.snapshotManagedConnections(feeds), "SubscribeToSetup should not dial for an empty list")
	assert.ErrorIs(t, m.SubscribeToSetup(t.Context(), "feeds", subscription.List{sub, sub.Clone()}), subscription.ErrDuplicate, "SubscribeToSetup should refuse a list holding a subscription twice")
	assert.Empty(t, m.snapshotManagedConnections(feeds), "SubscribeToSetup should not dial for a list it refuses")
	assert.Nil(t, feeds.subscriptions.Get(sub), "SubscribeToSetup should hold nothing from a list it refuses")
	assert.ErrorIs(t, m.SubscribeToSetup(t.Context(), "requests only", subscription.List{sub}), errSetupSubscribesNothing, "SubscribeToSetup should refuse a setup without a subscriber")
	assert.ErrorIs(t, m.UnsubscribeFromSetup(t.Context(), "requests only", subscription.List{sub}), errSetupUnsubscribesNothing, "UnsubscribeFromSetup should refuse a setup without an unsubscriber")

	require.NoError(t, m.SubscribeToSetup(t.Context(), "feeds", subscription.List{sub}), "SubscribeToSetup must not error")
	feedConnections := m.snapshotManagedConnections(feeds)
	require.Len(t, feedConnections, 1, "SubscribeToSetup must dial a connection for a setup without one")
	assert.Same(t, sub, feeds.subscriptions.Get(sub), "SubscribeToSetup should record the subscription for the setup")
	assert.Same(t, sub, feedConnections[0].Subscriptions().Get(sub), "SubscribeToSetup should record the subscription for its connection")
	assert.ErrorIs(t, m.SubscribeToSetup(t.Context(), "feeds", subscription.List{sub.Clone()}), subscription.ErrDuplicate, "SubscribeToSetup should refuse a held subscription")

	request := &subscription.Subscription{Channel: "request"}
	require.NoError(t, m.SubscribeToSetup(t.Context(), "idle", subscription.List{request}), "SubscribeToSetup must not error")
	assert.Equal(t, requestConnections, m.snapshotManagedConnections(requests), "SubscribeToSetup should use the setup's connection")
	assert.Same(t, request, requestConnections[0].Subscriptions().Get(request), "SubscribeToSetup should record the subscription for the existing connection")

	assert.ErrorIs(t, m.UnsubscribeFromSetup(t.Context(), "feeds", subscription.List{request}), subscription.ErrNotFound, "UnsubscribeFromSetup should reject a subscription the setup does not hold")
	// Serial, as the cases share the held subscription that the calls after them remove
	for name, list := range map[string]subscription.List{"after": {sub, request}, "before": {request, sub}} {
		t.Run("unsubscribe of one that is not held, listed "+name+" one that is", func(t *testing.T) {
			assert.ErrorIs(t, m.UnsubscribeFromSetup(t.Context(), "feeds", list), subscription.ErrNotFound, "UnsubscribeFromSetup should reject a list holding a subscription the setup does not hold")
			assert.Same(t, sub, feeds.subscriptions.Get(sub), "UnsubscribeFromSetup should keep the held subscriptions of a list it rejects")
		})
	}
	assert.ErrorIs(t, m.UnsubscribeFromSetup(t.Context(), "feeds", subscription.List{sub, sub.Clone()}), subscription.ErrDuplicate, "UnsubscribeFromSetup should refuse a list holding a subscription twice")
	assert.Same(t, sub, feeds.subscriptions.Get(sub), "UnsubscribeFromSetup should keep the subscriptions of a list it refuses")
	require.NoError(t, m.UnsubscribeFromSetup(t.Context(), "feeds", subscription.List{sub}), "UnsubscribeFromSetup must not error")
	assert.Nil(t, feeds.subscriptions.Get(sub), "UnsubscribeFromSetup should remove the subscription from the setup")
	assert.Empty(t, m.snapshotManagedConnections(feeds), "UnsubscribeFromSetup should close a connection left without subscriptions")
	require.NoError(t, m.UnsubscribeFromSetup(t.Context(), "idle", subscription.List{request}), "UnsubscribeFromSetup must not error")
	assert.Nil(t, requestConnections[0].Subscriptions().Get(request), "UnsubscribeFromSetup should remove the subscription from its connection")
	assert.Equal(t, requestConnections, m.snapshotManagedConnections(requests), "UnsubscribeFromSetup should keep the connection of a setup kept without subscriptions")

	manualSub := &subscription.Subscription{Channel: "manual"}
	require.NoError(t, m.SubscribeToSetup(t.Context(), "manual", subscription.List{manualSub}), "SubscribeToSetup must accept a setup with a subscriber and no subscription generator")
	assert.Equal(t, manualConnections, m.snapshotManagedConnections(manualSetup), "SubscribeToSetup should use the setup's connection")
	assert.Same(t, manualSub, manualConnections[0].Subscriptions().Get(manualSub), "SubscribeToSetup should record the subscription for the existing connection")
	require.NoError(t, m.UnsubscribeFromSetup(t.Context(), "manual", subscription.List{manualSub}), "UnsubscribeFromSetup must accept a setup with an unsubscriber and no subscription generator")
	assert.Nil(t, manualSetup.subscriptions.Get(manualSub), "UnsubscribeFromSetup should remove the subscription from the setup")
	assert.Equal(t, manualConnections, m.snapshotManagedConnections(manualSetup), "UnsubscribeFromSetup should keep the connection of a setup kept without a subscription generator")

	t.Run("a setup without an unsubscriber", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleTestServer(t)
		var m *Manager
		subscribeOnly := lifecycleTestSetup(&m, wsURL, "subscribe only", dial, nil)
		subscribeOnly.SubscriptionsNotRequired, subscribeOnly.Unsubscriber = true, nil
		m = newLifecycleTestManager(t, subscribeOnly)
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		subs := channelSubscriptions("runtime")
		require.NoError(t, m.SubscribeToSetup(t.Context(), "subscribe only", subs), "SubscribeToSetup must accept a setup that cannot unsubscribe")
		assert.NotNil(t, m.GetSubscription(subs[0]), "SubscribeToSetup should hold the subscription")
	})

	t.Run("guards held subscriptions, optional setup retries and a disabled manager", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleTestServer(t)
		var accountDials atomic.Int32
		var accountUp atomic.Bool
		var accountGenerations atomic.Int32
		var m *Manager
		account := lifecycleTestSetup(&m, wsURL, "account", refusingDial(dial, func() bool { accountDials.Add(1); return !accountUp.Load() }), func(context.Context) (subscription.List, error) {
			accountGenerations.Add(1)
			return nil, nil
		})
		account.Optional = true
		m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "feeds", dial, channelGenerator("held")), account)
		// A full connection would pass a held subscription on to a new connection, were it not refused first
		m.MaxSubscriptionsPerConnection = 1
		feeds, optional := m.connectionManager[0], m.connectionManager[1]
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		m.retryOptionalSetups(t.Context())
		assert.Equal(t, int32(1), accountGenerations.Load(), "retryOptionalSetups should leave alone an optional setup that has not failed")

		// Serial, as the cases share the full connection
		for name, channels := range map[string][]string{"alone": {"held"}, "first": {"held", "unheld"}, "last": {"unheld", "held"}} {
			t.Run("subscribe of a held one, listed "+name, func(t *testing.T) {
				assert.ErrorIs(t, m.SubscribeToSetup(t.Context(), "feeds", channelSubscriptions(channels...)), subscription.ErrDuplicate, "SubscribeToSetup should refuse a held subscription")
				assert.Len(t, m.snapshotManagedConnections(feeds), 1, "SubscribeToSetup should not dial for a refused subscription")
			})
		}

		err := m.SubscribeToSetup(t.Context(), "account", subscription.List{{Channel: "account"}})
		require.ErrorIs(t, err, errDastardlyReason, "SubscribeToSetup must return an optional setup's dial failure")
		assert.Equal(t, 1, optional.retryFailures, "SubscribeToSetup should count an optional setup's failure")
		assert.ErrorIs(t, m.SubscribeToSetup(t.Context(), "account", subscription.List{{Channel: "account"}}), ErrNotConnected, "SubscribeToSetup should refuse an optional setup before its retry is due")
		assert.Equal(t, int32(1), accountDials.Load(), "SubscribeToSetup should not dial an optional setup before its retry is due")

		accountUp.Store(true)
		retryDue(m, optional)
		require.NoError(t, m.SubscribeToSetup(t.Context(), "account", subscription.List{{Channel: "account"}}), "SubscribeToSetup must dial a due optional setup")
		assert.Zero(t, optional.retryFailures, "SubscribeToSetup should clear an optional setup's failures once connected")

		require.NoError(t, m.Disable(), "Disable must not error")
		assert.ErrorIs(t, m.SubscribeToSetup(t.Context(), "feeds", subscription.List{{Channel: "late"}}), ErrWebsocketNotEnabled, "SubscribeToSetup should refuse a disabled manager")
	})

	t.Run("keeps a required setup's connection when its next one is refused", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleTestServer(t)
		var dials atomic.Int32
		var m *Manager
		m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "feeds", refusingDial(dial, func() bool { return dials.Add(1) > 1 }), none))
		m.MaxSubscriptionsPerConnection = 1
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		require.ErrorIs(t, m.SubscribeToSetup(t.Context(), "feeds", channelSubscriptions("first", "second")), errDastardlyReason, "SubscribeToSetup must return the refused connection's error")
		assert.Equal(t, []string{"first"}, channelNames(m.connectionManager[0].subscriptions.List()), "SubscribeToSetup should hold what it subscribed before the refusal")
		assert.Len(t, m.snapshotManagedConnections(m.connectionManager[0]), 1, "SubscribeToSetup should keep the connection it dialled before the refusal")
	})

	// Each case subscribes at runtime to an optional setup whose connection failed, once its retry is due but before
	// the connection monitor retries it
	t.Run("reconnects a failed optional setup", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name                            string
			runtime                         string // The channels subscribed to at runtime, separated by spaces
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
			{name: "runtime subscriptions, the first of which the setup generates", runtime: "configured runtime", held: []string{"configured", "runtime"}, connections: 1, dials: 2},
			{name: "runtime subscriptions, the last of which the setup generates", runtime: "runtime configured", held: []string{"configured", "runtime"}, connections: 1, dials: 2},
			{name: "partly generated subscriptions", runtime: "runtime", partial: true, errs: []error{ErrSubscriptionPartial}, held: []string{"configured", "runtime"}, connections: 1, dials: 2},
			{name: "partly generated subscriptions holding the runtime one", runtime: "configured", partial: true, errs: []error{ErrSubscriptionPartial}, held: []string{"configured"}, connections: 1, dials: 2},
			{name: "refused runtime subscription", runtime: "runtime", refuse: true, errs: []error{errDastardlyReason}, held: []string{"configured"}, connections: 1, dials: 2},
			{name: "failed dial for the runtime subscription", runtime: "runtime", overflow: true, errs: []error{errDastardlyReason}, held: []string{"configured"}, connections: 1, dials: 3},
			{name: "failed reconnection", runtime: "runtime", offline: true, errs: []error{errDastardlyReason}, failures: 2, dials: 2},
			{name: "partly generated subscriptions and a failed reconnection", runtime: "runtime", partial: true, offline: true, errs: []error{ErrSubscriptionPartial, errDastardlyReason}, failures: 2, dials: 2},
			{name: "nothing generated and a failed dial for the runtime subscription", runtime: "runtime", empty: true, offline: true, errs: []error{errDastardlyReason}, failures: 2, dials: 2},
			{name: "nothing generated for an error and a failed dial for the runtime subscription", runtime: "runtime", empty: true, partial: true, offline: true, errs: []error{ErrSubscriptionPartial, errDastardlyReason}, failures: 2, dials: 2},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				wsURL, dial := lifecycleTestServer(t)
				var accountDials atomic.Int32
				var accountUp, empty, partial atomic.Bool
				var m *Manager
				account := lifecycleTestSetup(&m, wsURL, "account", refusingDial(dial, func() bool { n := accountDials.Add(1); return !accountUp.Load() || tc.overflow && n > 2 }), func(context.Context) (subscription.List, error) {
					var subs subscription.List
					if !empty.Load() {
						subs = channelSubscriptions("configured")
					}
					if partial.Load() {
						return subs, fmt.Errorf("%w: one left out", ErrSubscriptionPartial)
					}
					return subs, nil
				})
				account.Optional = true
				account.Subscriber = func(_ context.Context, conn Connection, subs subscription.List) error {
					if !assert.False(t, m.m.TryLock(), "SubscribeToSetup should hold the manager's lock while it subscribes") {
						m.m.Unlock()
					}
					assert.NotEmpty(t, subs, "SubscribeToSetup should call the subscriber only for subscriptions")
					for _, s := range subs {
						if tc.refuse && s.Channel == "runtime" {
							return errDastardlyReason
						}
					}
					return m.AddSuccessfulSubscriptions(conn, subs...)
				}
				m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", dial, channelGenerator("public")), account)
				if tc.overflow {
					m.MaxSubscriptionsPerConnection = 1
				}
				optional := m.connectionManager[1]
				require.NoError(t, m.Connect(t.Context()), "Connect must not error for an optional setup's failure")
				require.Equal(t, 1, optional.retryFailures, "Connect must count the optional setup's failure")

				accountUp.Store(!tc.offline)
				empty.Store(tc.empty)
				partial.Store(tc.partial)
				retryDue(m, optional)
				runtime := channelSubscriptions(strings.Fields(tc.runtime)...)
				given := slices.Clone(runtime)
				err := m.SubscribeToSetup(t.Context(), "account", given)
				assert.True(t, slices.Equal(runtime, given), "SubscribeToSetup should leave its caller's list as it was")
				if len(tc.errs) == 0 {
					assert.NoError(t, err, "SubscribeToSetup should not error")
				}
				for _, exp := range tc.errs {
					assert.ErrorIs(t, err, exp, "SubscribeToSetup should return each failure")
				}
				// No retry is due straight after, whether the setup connected or failed again
				m.retryOptionalSetups(t.Context())
				assert.Equal(t, tc.dials, accountDials.Load(), "SubscribeToSetup should dial the failed setup once more, which the connection monitor should not then dial again")
				assert.ElementsMatch(t, tc.held, channelNames(optional.subscriptions.List()), "SubscribeToSetup should hold the setup's generated subscriptions beside the runtime ones it subscribed")
				assert.Len(t, m.snapshotManagedConnections(optional), tc.connections, "SubscribeToSetup should keep a reconnected setup's connection")
				assert.Equal(t, tc.failures, optional.retryFailures, "SubscribeToSetup should clear the setup's failures only once it connects")
				if tc.offline {
					assert.True(t, optional.retryAt.After(time.Now()), "SubscribeToSetup should schedule the next retry of a setup that fails again")
				}
			})
		}
	})

	t.Run("reports a lost setup restored once it connects it", func(t *testing.T) {
		t.Parallel()

		t.Run("optional setup retired alone", func(t *testing.T) {
			t.Parallel()
			m, account := newLostAccountManager(t, new(atomic.Bool))
			runtime := &subscription.Subscription{Channel: "runtime"}
			require.ErrorIs(t, m.SubscribeToSetup(t.Context(), "account", subscription.List{runtime}), ErrNotConnected, "SubscribeToSetup must refuse the optional setup before its retry is due")
			assert.Empty(t, drainReports(m), "SubscribeToSetup should report nothing when it connects nothing")
			retryDue(m, account)
			require.NoError(t, m.SubscribeToSetup(t.Context(), "account", subscription.List{runtime}), "SubscribeToSetup must reconnect the optional setup")
			restored := requireAccountRestored(t, m)
			assert.Equal(t, account.setup.URL, restored.URL, "the restore should name the setup URL")
			require.Len(t, restored.Subscriptions, 2, "the restore must carry the setup's subscriptions")
			assert.ElementsMatch(t, account.subscriptions.List(), restored.Subscriptions, "the restore should carry the generated and runtime subscriptions")
		})

		for _, tc := range []struct {
			name          string
			refused       string // the channel whose subscription fails
			refusal       error  // how it fails
			cancels       bool   // whether the caller cancels while the venue's answer is awaited
			request       string // the channel subscribed at runtime
			err           error  // what SubscribeToSetup returns
			generationErr error  // what generating the setup's subscriptions returns with them
		}{
			{"optional setup retired alone, its generated subscriptions holding the request", "runtime", errDastardlyReason, false, "account", nil, nil},
			{"optional setup retired alone, its runtime subscription refused", "runtime", errDastardlyReason, false, "runtime", errDastardlyReason, nil},
			{"optional setup retired alone, its runtime subscription timed out", "runtime", ErrSignatureTimeout, false, "runtime", ErrSignatureTimeout, nil},
			{"optional setup retired alone, its runtime subscription cancelled by its caller", "runtime", context.Canceled, true, "runtime", context.Canceled, nil},
			{"optional setup retired alone, its generated subscription refused", "account", errDastardlyReason, false, "runtime", errDastardlyReason, nil},
			{"optional setup retired alone, some of its subscriptions not generated", "", nil, false, "runtime", ErrSubscriptionPartial, fmt.Errorf("%w: %w", ErrSubscriptionPartial, errDastardlyReason)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				m, account := newLostAccountManager(t, new(atomic.Bool))
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				account.setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) {
					return subscription.List{{Channel: "account"}}, tc.generationErr
				}
				refuseChannel(m, account.setup, tc.refused, func() error {
					if tc.cancels {
						cancel()
					}
					return tc.refusal
				})
				retryDue(m, account)
				require.ErrorIs(t, m.SubscribeToSetup(ctx, "account", subscription.List{{Channel: tc.request}}), tc.err, "SubscribeToSetup must return the expected error")
				require.Len(t, m.snapshotManagedConnections(account), 1, "SubscribeToSetup must reconnect the optional setup")
				assert.Equal(t, []any{"account"}, restoredFilters(t, m), "SubscribeToSetup should report the optional setup restored once it connects it")
			})
		}

		t.Run("optional setup retired alone, the connection for its runtime subscription refused", func(t *testing.T) {
			t.Parallel()
			refusing := new(atomic.Bool)
			m, account := newLostAccountManager(t, refusing)
			account.setup.MaxSubscriptions = 1
			subscribe := account.setup.Subscriber
			account.setup.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
				// Once the reconnected setup's connection is up, the one dialled for the runtime subscription is refused
				refusing.Store(true)
				return subscribe(ctx, conn, subs)
			}
			retryDue(m, account)
			require.ErrorIs(t, m.SubscribeToSetup(t.Context(), "account", subscription.List{{Channel: "runtime"}}), common.ErrFatal, "SubscribeToSetup must return the refused connection's error")
			require.Len(t, m.snapshotManagedConnections(account), 1, "SubscribeToSetup must keep the connection it reconnected the setup with")
			assert.Equal(t, []any{"account"}, restoredFilters(t, m), "SubscribeToSetup should report the optional setup restored once it connects it, though a further connection is refused")
		})

		t.Run("optional setup retired alone, its restore relayed with its caller's context values", func(t *testing.T) {
			t.Parallel()
			m, account := newLostAccountManager(t, new(atomic.Bool))
			retryDue(m, account)
			require.NoError(t, m.SubscribeToSetup(context.WithValue(t.Context(), subscribeToSetupCallerKey, "caller"), "account", subscription.List{{Channel: "runtime"}}), "SubscribeToSetup must reconnect the optional setup")
			require.Len(t, m.DataHandler.C, 1, "SubscribeToSetup must relay one report")
			payload := <-m.DataHandler.C
			require.IsType(t, ConnectionRestored{}, payload.Data, "SubscribeToSetup must report a restore")
			assert.Equal(t, "caller", payload.Ctx[subscribeToSetupCallerKey], "SubscribeToSetup should relay the restore with its caller's context values")
		})

		t.Run("setup a reconnect left without connections", func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleTestServer(t)
			var m *Manager
			m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", dial, channelGenerator("public")), lifecycleTestSetup(&m, wsURL, "feeds", dial, func(context.Context) (subscription.List, error) {
				return nil, nil
			}))
			feedsSetup := m.connectionManager[1]
			require.NoError(t, m.Connect(t.Context()), "Connect must not error")
			require.Empty(t, m.snapshotManagedConnections(feedsSetup), "Connect must leave a setup generating nothing without connections")
			require.NoError(t, m.SubscribeToSetup(t.Context(), "feeds", subscription.List{{Channel: "feeds"}}), "SubscribeToSetup must dial the setup")
			require.Len(t, m.snapshotManagedConnections(feedsSetup), 1, "SubscribeToSetup must connect the setup")
			require.Empty(t, drainReports(m), "SubscribeToSetup must not report a setup never lost")
			require.NoError(t, m.shutdownLost(t.Context(), errDastardlyReason), "shutdownLost must not error")
			require.Len(t, drainReports(m), 2, "every setup holding connections must be reported lost")
			require.NoError(t, m.Connect(t.Context()), "Connect must not error")
			assert.Equal(t, []any{"public"}, restoredFilters(t, m), "Connect should report only the setup it connected restored")
			require.Empty(t, m.snapshotManagedConnections(feedsSetup), "Connect must leave a setup generating nothing without connections")
			require.NoError(t, m.SubscribeToSetup(t.Context(), "feeds", subscription.List{{Channel: "feeds"}}), "SubscribeToSetup must dial the setup again")
			assert.Equal(t, []any{"feeds"}, restoredFilters(t, m), "SubscribeToSetup should report the setup restored once it connects it")
		})
	})

	t.Run("reports nothing for a call it refuses while a lost optional setup is retired", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleDropServer(t)
		var m *Manager
		accountSetup := lifecycleTestSetup(&m, wsURL, "account", dial, channelGenerator("account"))
		accountSetup.Optional = true
		release := make(chan struct{})
		accountSetup.OnDisconnect = func(context.Context, Connection) { <-release }
		m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", dial, channelGenerator("public")), accountSetup)
		// Runs before the manager's cleanup, so a failure before the release cannot leave the shutdown waiting on the hook
		t.Cleanup(func() { closeChanNoPanic(release) })
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		account := m.connectionManager[1]
		drop(t, m.snapshotManagedConnections(account)[0])
		timer := time.NewTimer(time.Hour)
		defer timer.Stop()
		observed := make(chan bool, 1)
		go func() { observed <- m.observeConnection(t.Context(), timer) }()
		// The setup is reported lost before its retirement waits on the disconnect hook, so it still holds its connection
		lost := requireConnectionReport[ConnectionLost](t, m)
		require.Equal(t, "account", lost.MessageFilter, "the optional setup must be reported lost")
		refused := make(chan error, 1)
		go func() { refused <- m.SubscribeToSetup(t.Context(), "public", subscription.List{nil}) }()
		require.ErrorIs(t, receiveWithin(t, refused, "SubscribeToSetup must refuse a nil subscription without waiting on the retirement"), common.ErrNilPointer, "SubscribeToSetup must refuse a nil subscription")
		assert.Empty(t, drainReports(m), "SubscribeToSetup should report nothing for a call it refuses")
		close(release)
		require.False(t, receiveWithin(t, observed, "observeConnection must return once the disconnect hook returns"), "observeConnection must keep monitoring")
		retryDue(m, account)
		m.retryOptionalSetups(t.Context())
		assert.Equal(t, []any{"account"}, restoredFilters(t, m), "retryOptionalSetups should report the optional setup restored once its retry connects it")
	})

	t.Run("subscribes an authenticated only setup only while authenticated endpoints can be used", func(t *testing.T) {
		t.Parallel()
		for _, tc := range authenticatedOnlyCases() {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				a, unchanged := tc.start(t)
				a.m.SetCanUseAuthenticatedEndpoints(tc.authenticated)
				// Serial, as both lists go to the row's manager before its runtime subscription
				for _, empty := range []struct {
					name string
					subs subscription.List
				}{
					{"nil list", nil},
					{"empty list", subscription.List{}},
				} {
					t.Run(empty.name, func(t *testing.T) {
						err := a.m.SubscribeToSetup(t.Context(), "private", empty.subs)
						if tc.authenticated {
							assert.NoError(t, err, "SubscribeToSetup should accept no subscriptions for an authenticated only setup with authentication")
						} else {
							assert.ErrorIs(t, err, errSetupNeedsAuthentication, "SubscribeToSetup should refuse no subscriptions for an authenticated only setup without authentication")
						}
						unchanged(t, "SubscribeToSetup with no subscriptions")
					})
				}
				runtime := &subscription.Subscription{Channel: "runtime"}
				err := a.m.SubscribeToSetup(t.Context(), "private", subscription.List{runtime})
				if !tc.authenticated {
					assert.ErrorIs(t, err, errSetupNeedsAuthentication, "SubscribeToSetup should refuse an authenticated only setup without authentication")
					err = a.m.SubscribeToSetup(t.Context(), "private", subscription.List{runtime, runtime})
					assert.ErrorIs(t, err, errSetupNeedsAuthentication, "SubscribeToSetup should refuse an authenticated only setup without authentication before checking its list")
					unchanged(t, "SubscribeToSetup without authentication")
					return
				}
				if tc.pending {
					assert.ErrorIs(t, err, ErrNotConnected, "SubscribeToSetup should refuse an authenticated only setup with authentication before its retry is due")
					unchanged(t, "SubscribeToSetup before the retry is due")
					return
				}
				require.NoError(t, err, "SubscribeToSetup must subscribe an authenticated only setup with authentication")
				// A failed setup is reconnected with its generated subscriptions before the runtime one
				want := subscribedStates("runtime")
				if tc.connected || tc.failed {
					want = append(want, subscribedStates("private")...)
				}
				assert.ElementsMatch(t, want, subscriptionStates(a.private.subscriptions), "SubscribeToSetup should add the runtime subscription to the authenticated only setup's")
				assert.Same(t, runtime, a.private.subscriptions.Get(runtime), "SubscribeToSetup should store the runtime subscription it was given")
				assert.Equal(t, subscription.SubscribedState, runtime.State(), "SubscribeToSetup should mark the runtime subscription it was given subscribed")
				privateConnections := a.m.snapshotManagedConnections(a.private)
				require.Len(t, privateConnections, 1, "SubscribeToSetup must leave the authenticated only setup one connection")
				assert.ElementsMatch(t, want, subscriptionStates(privateConnections[0].Subscriptions()), "SubscribeToSetup should hold the authenticated only setup's subscriptions on its connection")
				assert.Same(t, runtime, privateConnections[0].Subscriptions().Get(runtime), "SubscribeToSetup should hold the runtime subscription it was given on the connection")
				assert.Equal(t, wantAuthentications(tc.hookless), a.authentications.Load(), "the authenticated only setup's connection should be authenticated through its hook")
				assert.Zero(t, a.private.retryFailures, "SubscribeToSetup should clear an authenticated only setup's failures once it connects")
			})
		}
	})

	t.Run("subscribes the requested setup whichever setup sharing its URL comes first", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			publicFirst bool
		}{
			{"private setup registered first", false},
			{"public setup registered first", true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				a := newAuthenticatedOnlyManager(t, authenticatedOnlyOptions{publicFirst: tc.publicFirst})
				a.m.SetCanUseAuthenticatedEndpoints(false)
				require.NoError(t, a.m.Connect(t.Context()), "Connect must not error")
				err := a.m.SubscribeToSetup(t.Context(), "private", subscription.List{{Channel: "runtime"}})
				assert.ErrorIs(t, err, errSetupNeedsAuthentication, "SubscribeToSetup should refuse the authenticated only setup without authentication")
				assert.Zero(t, a.dials.Load(), "SubscribeToSetup should not dial the authenticated only setup without authentication")
				runtime := &subscription.Subscription{Channel: "runtime"}
				require.NoError(t, a.m.SubscribeToSetup(t.Context(), "public", subscription.List{runtime}), "SubscribeToSetup must subscribe the public setup without authentication")
				assert.Same(t, runtime, a.public.subscriptions.Get(runtime), "SubscribeToSetup should subscribe the public setup without authentication")
			})
		}
	})

	for _, tc := range []struct {
		name         string
		refused      string // the channel whose subscription fails with refusal, or is left out when that is nil
		refusal, err error
		filled       []string // held before a connection is dialled
		dialled      []string // held by the connection dialled
	}{
		{name: "fills a connection with room before dialling", filled: []string{"held", "first"}, dialled: []string{"second", "third"}},
		{name: "keeps the subscriptions accepted beside a refused one", refused: "third", refusal: errDastardlyReason, err: errDastardlyReason, filled: []string{"held", "first"}, dialled: []string{"second"}},
		{name: "reports one its subscriber leaves out", refused: "first", err: ErrSubscriptionsNotAdded, filled: []string{"held"}, dialled: []string{"second", "third"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleTestServer(t)
			var m *Manager
			var beforeDial []string
			m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "feeds", func(ctx context.Context, conn Connection) error {
				beforeDial = channelNames(m.GetSubscriptions())
				return dial(ctx, conn)
			}, channelGenerator("held")))
			m.MaxSubscriptionsPerConnection = 2
			feeds := m.connectionManager[0]
			refuseChannel(m, feeds.setup, tc.refused, func() error { return tc.refusal })
			require.NoError(t, m.Connect(t.Context()), "Connect must not error")
			m.m.Lock()
			err := m.subscribeToSetup(t.Context(), feeds, subscription.List{{Channel: "first"}, {Channel: "second"}, {Channel: "third"}})
			m.m.Unlock()
			assert.ErrorIs(t, err, tc.err, "subscribeToSetup should return the expected error")
			assert.ElementsMatch(t, subscribedStates(slices.Concat(tc.filled, tc.dialled)...), subscriptionStates(feeds.subscriptions), "subscribeToSetup should hold only the subscriptions its subscriber accepts")
			assert.ElementsMatch(t, tc.filled, beforeDial, "subscribeToSetup should fill its connection before it dials")
			connections := m.snapshotManagedConnections(feeds)
			require.Len(t, connections, 2, "subscribeToSetup must dial only for the subscriptions its connection has no room for")
			assert.ElementsMatch(t, tc.dialled, channelNames(connections[1].Subscriptions().List()), "subscribeToSetup should record the accepted subscriptions for the connection it dials")
		})
	}

	t.Run("accepts another key that its subscriber gives the copy of one being resubscribed", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleTestServer(t)
		var m *Manager
		m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "feeds", dial, channelGenerator("held")))
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		feeds := m.connectionManager[0]
		feeds.setup.Subscriber = func(_ context.Context, conn Connection, subs subscription.List) error {
			subs[0].SetKey("another key")
			return m.AddSuccessfulSubscriptions(conn, subs...)
		}
		subs := channelSubscriptions("resubscribed")
		resubscribing, err := subscription.NewStoreFromList(subs)
		require.NoError(t, err, "NewStoreFromList must not error")
		m.trackResubscription(new(fakeConnection), resubscribing)
		m.m.Lock()
		defer m.m.Unlock()
		require.NoError(t, m.subscribeToSetup(t.Context(), feeds, subs), "subscribeToSetup must find the copy by its own key")
		assert.ElementsMatch(t, subscribedStates("held", "resubscribed"), subscriptionStates(feeds.subscriptions), "subscribeToSetup should hold the copy")
	})
}
