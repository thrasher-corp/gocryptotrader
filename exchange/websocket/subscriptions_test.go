package websocket

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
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
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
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

func TestResubscribeToChannel(t *testing.T) {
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

	t.Run("a connection the manager doesn't hold", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.useMultiConnectionManagement = true
		s := &subscription.Subscription{Channel: "resubTest"}
		require.NoError(t, m.AddSuccessfulSubscriptions(nil, s), "AddSuccessfulSubscriptions must not error")
		assert.ErrorIs(t, m.ResubscribeToChannel(t.Context(), &connection{}, s), errConnectionNotFound, "ResubscribeToChannel should error for a connection the manager doesn't hold")
		assert.Equal(t, subscription.SubscribedState, s.State(), "ResubscribeToChannel should leave the subscription's state, as another connection can now hold it")
	})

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
	// Keep enough headroom for FlushChannels connection cycles without leaving long-lived monitor goroutines behind.
	w.trafficTimeout = time.Second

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

	t.Run("optional setup failing to connect", func(t *testing.T) {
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
	})

	t.Run("connected optional setup failing", func(t *testing.T) {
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
	})

	// A connected setup, required or optional, whose new subscription needs another connection, which fails to
	// authenticate. The flush retires that connection, so the next flush dials and authenticates another rather than
	// subscribing on a connection that never signed in
	t.Run("connection failing to authenticate", func(t *testing.T) {
		t.Parallel()
		for _, optional := range []bool{false, true} {
			t.Run(fmt.Sprintf("optional %t", optional), func(t *testing.T) {
				t.Parallel()
				wsURL, dial := lifecycleTestServer(t)
				errRefused, errNotSignedIn := errors.New("authentication refused"), errors.New("connection never signed in")
				first, second := &subscription.Subscription{Channel: "first"}, &subscription.Subscription{Channel: "second"}
				wanted := subscription.List{first}
				var m *Manager
				setup := lifecycleTestSetup(&m, wsURL, "account", dial, func(context.Context) (subscription.List, error) { return slices.Clone(wanted), nil })
				setup.Optional = optional
				var authentications int
				signedIn := make(map[Connection]bool)
				setup.Authenticate = func(_ context.Context, conn Connection) error {
					authentications++
					if authentications == 2 {
						return errRefused
					}
					signedIn[conn] = true
					return nil
				}
				subscriber := setup.Subscriber
				setup.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
					if !signedIn[conn] {
						return errNotSignedIn
					}
					return subscriber(ctx, conn, subs)
				}
				m = newLifecycleTestManager(t, setup)
				m.MaxSubscriptionsPerConnection = 1
				m.SetCanUseAuthenticatedEndpoints(true)
				require.NoError(t, m.Connect(t.Context()), "Connect must not error")
				ws := m.connectionManager[0]
				connected := m.snapshotManagedConnections(ws)
				require.Len(t, connected, 1, "Connect must connect the setup")

				wanted = subscription.List{first, second}
				assert.ErrorIs(t, m.FlushChannels(t.Context()), errRefused, "FlushChannels should report the failure to authenticate")
				assert.Equal(t, connected, m.snapshotManagedConnections(ws), "FlushChannels should retire the connection failing to authenticate")
				assert.NoError(t, m.FlushChannels(t.Context()), "FlushChannels should not error once another connection authenticates")
				assert.Equal(t, 3, authentications, "FlushChannels should authenticate another connection")
				assert.NotNil(t, ws.subscriptions.Get(second), "FlushChannels should subscribe on the connection that authenticated")
				assert.Zero(t, ws.retryFailures, "FlushChannels should count no failure for a setup that stayed connected")
			})
		}
	})

	// A connected optional setup whose new subscription needs another connection, which fails to dial: the setup keeps
	// the connection it has and counts no failure, as only an optional setup left without connections is retried
	t.Run("connected optional setup failing to dial another connection", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleTestServer(t)
		var dials atomic.Int32
		first, second := &subscription.Subscription{Channel: "first"}, &subscription.Subscription{Channel: "second"}
		wanted := subscription.List{first}
		var m *Manager
		account := lifecycleTestSetup(&m, wsURL, "account", func(ctx context.Context, conn Connection) error {
			if dials.Add(1) > 1 {
				return errDastardlyReason
			}
			return dial(ctx, conn)
		}, func(context.Context) (subscription.List, error) { return slices.Clone(wanted), nil })
		account.Optional = true
		m = newLifecycleTestManager(t, account)
		m.MaxSubscriptionsPerConnection = 1
		optional := m.connectionManager[0]
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		connected := m.snapshotManagedConnections(optional)
		require.Len(t, connected, 1, "Connect must connect the optional setup")

		wanted = subscription.List{first, second}
		err := m.FlushChannels(t.Context())
		assert.ErrorIs(t, err, errDastardlyReason, "FlushChannels should report the failed dial of another connection")
		assert.ErrorIs(t, err, common.ErrFatal, "FlushChannels should report the failed dial as fatal")
		assert.Equal(t, int32(2), dials.Load(), "FlushChannels should dial another connection for the new subscription")
		assert.Equal(t, connected, m.snapshotManagedConnections(optional), "FlushChannels should keep the connection a connected optional setup has")
		assert.NotNil(t, optional.subscriptions.Get(first), "FlushChannels should keep the subscription the kept connection holds")
		assert.Zero(t, optional.retryFailures, "FlushChannels should count no failure for an optional setup that stayed connected")
		assert.True(t, m.IsConnected(), "FlushChannels should leave the manager connected")
	})

	// The flush's context ends while the first setup's subscriptions are generated, partly: the flush stops before the
	// second setup and returns the partial error with the context's
	t.Run("context ending mid-flush", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleTestServer(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var cancelling atomic.Bool
		var secondGenerations atomic.Int32
		var m *Manager
		first := lifecycleTestSetup(&m, wsURL, "first", dial, func(context.Context) (subscription.List, error) {
			if cancelling.Load() {
				cancel()
				return subscription.List{{Channel: "first"}}, fmt.Errorf("%w: one left out", ErrSubscriptionPartial)
			}
			return subscription.List{{Channel: "first"}}, nil
		})
		m = newLifecycleTestManager(t, first, lifecycleTestSetup(&m, wsURL, "second", dial, func(context.Context) (subscription.List, error) {
			secondGenerations.Add(1)
			return subscription.List{{Channel: "second"}}, nil
		}))
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		require.Equal(t, int32(1), secondGenerations.Load(), "Connect must generate the second setup's subscriptions")

		cancelling.Store(true)
		err := m.FlushChannels(ctx)
		assert.ErrorIs(t, err, ErrSubscriptionPartial, "FlushChannels should keep the error gathered before its context ended")
		assert.ErrorIs(t, err, context.Canceled, "FlushChannels should return its context's error")
		require.Error(t, err, "FlushChannels must return an error")
		assert.Equal(t, 1, strings.Count(err.Error(), "one left out"), "FlushChannels should report the gathered error once")
		assert.Equal(t, 1, strings.Count(err.Error(), context.Canceled.Error()), "FlushChannels should report its context's error once")
		assert.Equal(t, int32(1), secondGenerations.Load(), "FlushChannels should not generate a setup's subscriptions once its context has ended")
	})

	// While an incremental flush waits for a setup's host, GetConnection, which exchanges call to send an order, must not
	// wait for it, nor return a connection the flush is bringing up or closing
	for _, tc := range []struct {
		name             string
		optional         bool
		maxSubscriptions int
		tracked          string // The channel TrackOnExistingConnection gives to a connection that has another
		exp              []string
	}{
		{
			name: "a required setup with one connection",
			exp: []string{
				"dial: not connected", "subscribe first: not connected", "flushed: connected",
				"subscribe second: connected", "flushed: connected",
				"unsubscribe first: connected", "subscribe third: connected", "flushed: connected",
				"unsubscribe third: connected", "flushed: connected",
				"unsubscribe second: not connected", "flushed: not connected",
			},
		},
		{
			name: "an optional setup that logs in, with a connection for each subscription", optional: true, maxSubscriptions: 1,
			exp: []string{
				"dial: not connected", "log in: not connected", "subscribe first: not connected", "flushed: connected",
				"dial: connected", "log in: connected", "subscribe second: connected", "flushed: connected",
				"unsubscribe first: connected", "subscribe third: connected", "flushed: connected",
				"unsubscribe third: not connected", "flushed: connected",
				"unsubscribe second: not connected", "flushed: not connected",
			},
		},
		{
			name: "a setup that tracks a subscription on its second connection", maxSubscriptions: 1, tracked: "third",
			exp: []string{
				"dial: not connected", "subscribe first: not connected", "flushed: connected",
				"dial: connected", "subscribe second: connected", "flushed: connected",
				"unsubscribe first: not connected", "track third: not connected", "flushed: connected",
				"unsubscribe third: connected", "flushed: connected",
				"unsubscribe second: not connected", "flushed: not connected",
			},
		},
	} {
		t.Run("leaves GetConnection free while it flushes "+tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleTestServer(t)
			var m *Manager
			state := func() string {
				if _, err := m.GetConnection("public"); err != nil {
					return "public " + err.Error()
				}
				_, err := m.GetConnection("account")
				switch {
				case err == nil:
					return "connected"
				case errors.Is(err, ErrNotConnected):
					return "not connected"
				}
				return err.Error()
			}
			var got, channels []string
			during := func(step string) {
				if m.connectMu.TryLock() {
					m.connectMu.Unlock()
					step += " with connectMu free"
				}
				got = append(got, step+": "+state())
			}
			account := lifecycleTestSetup(&m, wsURL, "account", func(ctx context.Context, conn Connection) error {
				during("dial")
				return dial(ctx, conn)
			}, func(context.Context) (subscription.List, error) { return channelSubscriptions(channels...), nil })
			account.Optional, account.MaxSubscriptions = tc.optional, tc.maxSubscriptions
			if tc.optional {
				account.Authenticate = func(context.Context, Connection) error { during("log in"); return nil }
			}
			if tc.tracked != "" {
				account.TrackOnExistingConnection = func(_ context.Context, conn Connection, subs subscription.List) (remaining, tracked subscription.List, err error) {
					if subs[0].Channel != tc.tracked || conn.Subscriptions().Len() == 0 {
						return subs, nil, nil
					}
					during("track " + tc.tracked)
					return nil, subs, nil
				}
			}
			subscriber, unsubscriber := account.Subscriber, account.Unsubscriber
			account.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
				for _, s := range subs {
					during("subscribe " + s.Channel)
				}
				return subscriber(ctx, conn, subs)
			}
			account.Unsubscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
				during("unsubscribe " + subs[0].Channel)
				return unsubscriber(ctx, conn, subs)
			}
			m = newLifecycleTestManager(t, account, lifecycleTestSetup(&m, wsURL, "public", dial, func(context.Context) (subscription.List, error) {
				return channelSubscriptions("public"), nil
			}))
			m.SetCanUseAuthenticatedEndpoints(true)
			require.NoError(t, m.Connect(t.Context()), "Connect must not error")
			if tc.optional {
				m.connectionManager[0].retryFailures = 1 // As after a failed dial whose retry is due
			}

			for _, channels = range [][]string{{"first"}, {"first", "second"}, {"second", "third"}, {"second"}, nil} {
				err, ok := lifecycleWithin(t, func() error { return m.FlushChannels(t.Context()) })
				require.Truef(t, ok, "FlushChannels must not hold up GetConnection for channels %q", channels)
				require.NoErrorf(t, err, "FlushChannels must not error for channels %q", channels)
				got = append(got, "flushed: "+state())
			}
			assert.Equal(t, tc.exp, got, "GetConnection should find the setup connected only while its first connection has subscribed and stays")
		})
	}

	// Resubscribing takes a subscription out of its connection's store until the subscriber returns. A flush that ends
	// meanwhile must keep the connection, as GetConnection can have returned it and the subscription is coming back
	for _, tc := range []struct {
		name           string
		before, after  []string // The channels the flush changes, two a connection
		dropped, added string   // The one the flush waits to unsubscribe, or to subscribe on another connection
		resubscribed   []string // Those of the connection meanwhile
		connection     int
	}{
		{
			name: "the first connection", before: []string{"first", "second"}, after: []string{"first"},
			dropped: "second", resubscribed: []string{"first"},
		},
		{
			name: "a later connection", before: []string{"first", "second", "third", "fourth"}, after: []string{"first", "second", "third"},
			dropped: "fourth", resubscribed: []string{"third"}, connection: 1,
		},
		{
			name: "the first connection it refills", before: []string{"old"}, after: []string{"first", "second", "third"},
			added: "third", resubscribed: []string{"first", "second"},
		},
	} {
		t.Run("keeps "+tc.name+" while its subscriptions are resubscribed", func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleTestServer(t)
			var m *Manager
			channels := tc.before
			account := lifecycleTestSetup(&m, wsURL, "account", dial, func(context.Context) (subscription.List, error) {
				return channelSubscriptions(channels...), nil
			})
			account.MaxSubscriptions = 2
			var resubscribing atomic.Bool
			flushWaits, resubscriptionWaits := make(chan struct{}, 1), make(chan struct{}, 1)
			flushAnswered, resubscriptionAnswered := make(chan struct{}), make(chan struct{})
			subscriber, unsubscriber := account.Subscriber, account.Unsubscriber
			account.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
				err := subscriber(ctx, conn, subs)
				switch {
				case resubscribing.Load():
					resubscriptionWaits <- struct{}{}
					<-resubscriptionAnswered
				case subs[0].Channel == tc.added:
					flushWaits <- struct{}{}
					<-flushAnswered
				}
				return err
			}
			account.Unsubscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
				if subs[0].Channel == tc.dropped {
					flushWaits <- struct{}{}
					<-flushAnswered
				}
				return unsubscriber(ctx, conn, subs)
			}
			m = newLifecycleTestManager(t, account)
			answerFlush := sync.OnceFunc(func() { close(flushAnswered) })
			answerResubscription := sync.OnceFunc(func() { close(resubscriptionAnswered) })
			t.Cleanup(func() { answerFlush(); answerResubscription() })
			require.NoError(t, m.Connect(t.Context()), "Connect must not error")
			connections := m.snapshotManagedConnections(m.connectionManager[0])
			require.Greater(t, len(connections), tc.connection, "Connect must make the connection")
			conn := connections[tc.connection]

			channels = tc.after
			flushed, resubscribed := make(chan error, 1), make(chan error, 1)
			go func() { flushed <- m.FlushChannels(t.Context()) }()
			_, ok := lifecycleWithin(t, func() struct{} { return <-flushWaits })
			require.True(t, ok, "FlushChannels must unsubscribe or subscribe the channel it waits for")
			subs := conn.Subscriptions().Contained(channelSubscriptions(tc.resubscribed...))
			require.Len(t, subs, len(tc.resubscribed), "the connection must hold the subscriptions to resubscribe")
			resubscribing.Store(true)
			go func() { resubscribed <- m.ResubscribeFromConnection(t.Context(), conn, subs) }()
			_, ok = lifecycleWithin(t, func() struct{} { return <-resubscriptionWaits })
			require.True(t, ok, "ResubscribeFromConnection must subscribe again")
			var found Connection
			err, ok := lifecycleWithin(t, func() (err error) {
				found, err = m.GetConnection("account")
				return err
			})
			require.True(t, ok, "GetConnection must not wait for the flush")
			require.NoError(t, err, "GetConnection must find the setup connected")
			assert.Same(t, connections[0], found, "GetConnection should return the first connection")

			answerFlush()
			err, ok = lifecycleWithin(t, func() error { return <-flushed })
			require.True(t, ok, "FlushChannels must return once its host answers")
			require.NoError(t, err, "FlushChannels must not error")
			for i, c := range connections {
				_, managed := m.managedWebsocket(c)
				assert.Truef(t, managed, "FlushChannels should keep connection %d", i)
				assert.Falsef(t, connectionLost(c), "FlushChannels should leave connection %d up", i)
			}

			answerResubscription()
			err, ok = lifecycleWithin(t, func() error { return <-resubscribed })
			require.True(t, ok, "ResubscribeFromConnection must return once its host answers")
			require.NoError(t, err, "ResubscribeFromConnection must not error")
			assert.Equal(t, tc.resubscribed, subscribedChannels(conn.Subscriptions().List()), "the connection should hold its subscriptions again")
		})
	}

	t.Run("closes a later connection left without subscriptions as it refills the first", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleTestServer(t)
		var m *Manager
		channels := []string{"first", "second"}
		account := lifecycleTestSetup(&m, wsURL, "account", dial, func(context.Context) (subscription.List, error) {
			return channelSubscriptions(channels...), nil
		})
		account.MaxSubscriptions = 1
		m = newLifecycleTestManager(t, account)
		require.NoError(t, m.Connect(t.Context()), "Connect must not error")
		connections := m.snapshotManagedConnections(m.connectionManager[0])
		require.Len(t, connections, 2, "Connect must make a connection for each subscription")

		channels = []string{"third"}
		require.NoError(t, m.FlushChannels(t.Context()), "FlushChannels must not error")
		left := m.snapshotManagedConnections(m.connectionManager[0])
		require.Len(t, left, 1, "FlushChannels must keep one connection")
		assert.Same(t, connections[0], left[0], "FlushChannels should keep the first connection")
		assert.True(t, connectionLost(connections[1]), "FlushChannels should close the connection left without subscriptions")
	})

	// An optional setup whose retry is due, so the flush dials it: once its connection comes up the flush keeps it and
	// clears the retry, as a retry would, whether its subscription is accepted or refused, and reports a refusal
	t.Run("due optional setup connected", func(t *testing.T) {
		t.Parallel()
		for _, refused := range []bool{false, true} {
			t.Run(fmt.Sprintf("subscription refused %t", refused), func(t *testing.T) {
				t.Parallel()
				wsURL, dial := lifecycleTestServer(t)
				errRefused := errors.New("subscription refused")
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
				subscriber := account.Subscriber
				account.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
					if refused {
						return errRefused
					}
					return subscriber(ctx, conn, subs)
				}
				m = newLifecycleTestManager(t, account)
				optional := m.connectionManager[0]
				require.NoError(t, m.Connect(t.Context()), "Connect must not error for an optional setup's failure")
				require.Equal(t, 1, optional.retryFailures, "Connect must count the optional setup's failure")

				accountUp.Store(true)
				m.m.Lock()
				optional.retryAt = time.Now().Add(-time.Second)
				m.m.Unlock()
				err := m.FlushChannels(t.Context())
				if refused {
					assert.ErrorIs(t, err, errRefused, "FlushChannels should report a subscription refused once the setup connected")
				} else {
					assert.NoError(t, err, "FlushChannels should not error once the setup connected")
				}
				assert.Len(t, m.snapshotManagedConnections(optional), 1, "FlushChannels should keep the connection it dialled for the setup")
				assert.Equal(t, !refused, optional.subscriptions.Get(accountSub) != nil, "FlushChannels should store only an accepted subscription")
				assert.Zero(t, optional.retryFailures, "FlushChannels should clear the failures of a setup it connected")
				assert.Zero(t, optional.retryAt, "FlushChannels should clear the retry of a setup it connected")
			})
		}
	})

	t.Run("due authenticated only optional setup connected only with authentication", func(t *testing.T) {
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
		}, func(context.Context) (subscription.List, error) { return subscription.List{{Channel: "account"}}, nil })
		account.Optional, account.AuthenticatedOnly = true, true
		account.Authenticate = func(context.Context, Connection) error {
			logins.Add(1)
			return nil
		}
		m = newLifecycleTestManager(t, account)
		m.SetCanUseAuthenticatedEndpoints(true)
		optional := m.connectionManager[0]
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

		m.SetCanUseAuthenticatedEndpoints(false)
		err, ok = lifecycleWithin(t, func() error { return m.FlushChannels(t.Context()) })
		require.True(t, ok, "FlushChannels must return within five seconds")
		require.NoError(t, err, "FlushChannels must not error without authentication")
		assert.Equal(t, int32(1), dials.Load(), "FlushChannels should not dial an authenticated only setup without authentication")
		assert.Zero(t, logins.Load(), "FlushChannels should not log in for an authenticated only setup without authentication")
		assert.Empty(t, m.snapshotManagedConnections(optional), "FlushChannels should not connect an authenticated only setup without authentication")
		_, err = lifecycleAccountConnection(t, m)
		assert.ErrorIs(t, err, ErrNotConnected, "GetConnection should not return a connection for an authenticated only setup without authentication")
		assert.Zero(t, optional.subscriptions.Len(), "FlushChannels should not subscribe an authenticated only setup without authentication")
		assert.Equal(t, 1, optional.retryFailures, "FlushChannels should keep an authenticated only setup's failures without authentication")
		assert.Equal(t, dueAt, optional.retryAt, "FlushChannels should keep an authenticated only setup's retry time without authentication")

		m.SetCanUseAuthenticatedEndpoints(true)
		err, ok = lifecycleWithin(t, func() error { return m.FlushChannels(t.Context()) })
		require.True(t, ok, "FlushChannels must return within five seconds")
		require.NoError(t, err, "FlushChannels must not error with authentication")
		assert.Equal(t, int32(2), dials.Load(), "FlushChannels should dial an authenticated only setup with authentication")
		assert.Equal(t, int32(1), logins.Load(), "FlushChannels should log in on the connection of an authenticated only setup")
		conns := m.snapshotManagedConnections(optional)
		require.Len(t, conns, 1, "FlushChannels must connect an authenticated only setup with authentication")
		conn, err := lifecycleAccountConnection(t, m)
		require.NoError(t, err, "GetConnection must not error for an authenticated only setup connected with authentication")
		assert.Same(t, conns[0], conn, "GetConnection should return the authenticated only setup's connection")
		assert.Equal(t, 1, optional.subscriptions.Len(), "FlushChannels should subscribe an authenticated only setup with authentication")
		assert.Zero(t, optional.retryFailures, "FlushChannels should clear the failures of a setup it connected")
	})

	// An optional setup whose retry is due and whose subscriptions need two connections, the second failing to dial: the
	// setup is retired whole and retried later, as Connect leaves it, rather than kept on its first connection
	t.Run("due optional setup partly connected", func(t *testing.T) {
		t.Parallel()
		wsURL, dial := lifecycleTestServer(t)
		var dials atomic.Int32
		var m *Manager
		account := lifecycleTestSetup(&m, wsURL, "account", func(ctx context.Context, conn Connection) error {
			if dials.Add(1) != 2 {
				return errDastardlyReason
			}
			return dial(ctx, conn)
		}, func(context.Context) (subscription.List, error) {
			return subscription.List{{Channel: "first"}, {Channel: "second"}}, nil
		})
		account.Optional = true
		m = newLifecycleTestManager(t, account)
		m.MaxSubscriptionsPerConnection = 1
		optional := m.connectionManager[0]
		require.NoError(t, m.Connect(t.Context()), "Connect must not error for an optional setup's failure")
		require.Equal(t, 1, optional.retryFailures, "Connect must count the optional setup's failure")

		m.m.Lock()
		optional.retryAt = time.Now().Add(-time.Second)
		m.m.Unlock()
		assert.NoError(t, m.FlushChannels(t.Context()), "FlushChannels should not return an optional setup's failure to connect")
		assert.Equal(t, int32(3), dials.Load(), "FlushChannels should dial a connection for each subscription")
		assert.Empty(t, m.snapshotManagedConnections(optional), "FlushChannels should retire the first connection once the second fails to dial")
		assert.Zero(t, optional.subscriptions.Len(), "FlushChannels should clear the subscriptions of a setup it retired")
		assert.Equal(t, 2, optional.retryFailures, "FlushChannels should count the setup's failure to connect")
		assert.True(t, optional.retryAt.After(time.Now()), "FlushChannels should schedule the setup's next retry")
	})

	// An optional setup lost while the others stay up: a flush that leaves it unconnected keeps it marked down since its
	// loss, so the flush that connects it reports the whole outage
	t.Run("keeps a lost optional setup marked down until a flush connects it", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			empty   bool
			partial bool
			// failFrom is the first of the first flush's two dials to fail, or zero when none fails
			failFrom        int32
			generationFails bool
			notDue          bool
		}{
			{name: "nothing to subscribe", empty: true},
			{name: "nothing to subscribe with a partial subscription error", empty: true, partial: true},
			{name: "a failed dial", failFrom: 1},
			{name: "a partly failed dial", failFrom: 2},
			{name: "a failed generation", generationFails: true},
			{name: "a retry not yet due", notDue: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				wsURL, dial := lifecycleTestServer(t)
				var dials, failFrom atomic.Int32
				var empty, partial, generationFails atomic.Bool
				var m *Manager
				account := lifecycleTestSetup(&m, wsURL, "account", func(ctx context.Context, conn Connection) error {
					if from := failFrom.Load(); from != 0 && dials.Add(1) >= from {
						return errDastardlyReason
					}
					return dial(ctx, conn)
				}, func(context.Context) (subscription.List, error) {
					if generationFails.Load() {
						return nil, errDastardlyReason
					}
					if empty.Load() {
						if partial.Load() {
							return nil, ErrSubscriptionPartial
						}
						return nil, nil
					}
					return subscription.List{{Channel: "one"}, {Channel: "two"}}, nil
				})
				account.Optional, account.MaxSubscriptions = true, 1
				m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", dial, func(context.Context) (subscription.List, error) {
					return subscription.List{{Channel: "public"}}, nil
				}), account)
				optional := m.connectionManager[1]
				require.NoError(t, m.Connect(t.Context()), "Connect must not error")
				connections := m.snapshotManagedConnections(optional)
				require.Len(t, connections, 2, "Connect must connect the optional setup on a connection for each subscription")
				handled, returned := lifecycleWithin(t, func() bool {
					return m.isolateConnectionFault(t.Context(), &connectionFaultError{connection: connections[0], err: errConnectionFault})
				})
				require.True(t, returned, "isolateConnectionFault must return within five seconds")
				require.True(t, handled, "isolateConnectionFault must handle the optional setup's fault")
				require.Len(t, drainReports(m), 1, "the optional setup must be reported lost")
				lossAt := optional.downSince
				flush := func(due bool) error {
					t.Helper()
					flushErr, flushed := lifecycleWithin(t, func() error {
						if due {
							m.m.Lock()
							optional.retryAt = time.Now().Add(-time.Second)
							m.m.Unlock()
						}
						return m.FlushChannels(t.Context())
					})
					require.True(t, flushed, "FlushChannels must return within five seconds")
					return flushErr
				}

				empty.Store(tc.empty)
				partial.Store(tc.partial)
				failFrom.Store(tc.failFrom)
				generationFails.Store(tc.generationFails)
				if flushErr := flush(!tc.notDue); tc.partial {
					require.ErrorIs(t, flushErr, ErrSubscriptionPartial, "FlushChannels must return the partial subscription error")
				} else {
					require.NoError(t, flushErr, "FlushChannels must not error for an optional setup it leaves unconnected")
				}
				assert.Empty(t, drainReports(m), "FlushChannels should report nothing for a setup it leaves unconnected")
				assert.Empty(t, m.snapshotManagedConnections(optional), "FlushChannels should leave the setup unconnected")
				assert.Equal(t, lossAt, optional.downSince, "FlushChannels should keep a setup it leaves unconnected marked down since its loss")

				empty.Store(false)
				partial.Store(false)
				failFrom.Store(0)
				generationFails.Store(false)
				earliest := time.Since(lossAt)
				require.NoError(t, flush(true), "FlushChannels must not error")
				reports := drainReports(m)
				require.Len(t, reports, 1, "FlushChannels must report the setup restored once it connects it")
				restored, ok := reports[0].(ConnectionRestored)
				require.True(t, ok, "the report must be a ConnectionRestored")
				assert.Equal(t, "account", restored.MessageFilter, "the restored report should carry the setup's message filter")
				assert.GreaterOrEqual(t, restored.Downtime, earliest, "the restored report should count the time since the loss")
				assert.True(t, optional.downSince.IsZero(), "the setup's down time should be cleared once it is reported restored")
				assert.Len(t, m.snapshotManagedConnections(optional), 2, "FlushChannels should connect the setup on a connection for each subscription")
			})
		}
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

	t.Run("optional setup connected at its retry time", func(t *testing.T) {
		t.Parallel()
		// The clock stands still in the bubble, so FlushChannels runs at the very time the setup's retry is due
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
			m.setState(connectedState)
			ws := m.connectionManager[0]
			ws.retryFailures, ws.retryAt = 1, time.Now()
			require.NoError(t, m.FlushChannels(t.Context()), "FlushChannels must not error for an optional setup's failure")
			assert.Equal(t, int32(1), dials.Load(), "FlushChannels should dial an optional setup at its retry time")
		})
	})

	for _, tc := range []struct {
		name           string
		earlier        subscription.List
		err            error
		optional, lost bool
	}{
		{name: "first login unanswered as its connection is lost", err: ErrSignatureTimeout, lost: true},
		{name: "later login refused as its connection is lost", earlier: subscription.List{{Channel: "orders"}}, err: errDastardlyReason, lost: true},
		{name: "optional setup's later login refused as its connection is lost", earlier: subscription.List{{Channel: "orders"}}, err: errDastardlyReason, optional: true, lost: true},
		{name: "later login unanswered on a connection that stays up", earlier: subscription.List{{Channel: "orders"}}, err: ErrSignatureTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsURL, dial := lifecycleDropServer(t)
			wanted, fail := tc.earlier, false
			var m *Manager
			account := lifecycleTestSetup(&m, wsURL, "account", dial, func(context.Context) (subscription.List, error) { return wanted, nil })
			account.MaxSubscriptions, account.Optional = 1, tc.optional
			account.Authenticate = func(ctx context.Context, conn Connection) error {
				if !fail {
					return nil
				}
				fail = false
				if tc.lost {
					// A require here would have FlushChannels unlock a mutex it has already released, which ends the whole test run
					assert.NoError(t, conn.SendRawMessage(ctx, request.Unset, gws.TextMessage, []byte("drop")), "SendRawMessage should not error")
					assert.Eventually(t, func() bool { return connectionLost(conn) }, 5*time.Second, time.Millisecond, "the connection should be lost")
				}
				return tc.err
			}
			m = newLifecycleTestManager(t, lifecycleTestSetup(&m, wsURL, "public", dial, func(context.Context) (subscription.List, error) {
				return subscription.List{{Channel: "public"}}, nil
			}), account)
			m.SetCanUseAuthenticatedEndpoints(true)
			require.NoError(t, m.Connect(t.Context()), "Connect must not error")
			public, ws := m.connectionManager[0], m.connectionManager[1]
			up, earlier := m.snapshotManagedConnections(public), m.snapshotManagedConnections(ws)
			require.Len(t, earlier, len(tc.earlier), "Connect must open a connection for each earlier subscription")

			wanted, fail = subscription.List{{Channel: "orders"}, {Channel: "balances"}}, true
			err := m.FlushChannels(t.Context())
			require.ErrorIs(t, err, errFailedToAuthenticate, "FlushChannels must report the failed login")
			assert.ErrorIs(t, err, tc.err, "FlushChannels should report why the login failed")
			assert.ErrorIs(t, err, common.ErrFatal, "FlushChannels should report a failed login as fatal")
			if !tc.lost {
				assert.Equal(t, earlier, m.snapshotManagedConnections(ws), "FlushChannels should retire only the connection whose login failed")
				assert.Equal(t, up, m.snapshotManagedConnections(public), "FlushChannels should leave the other setup's connection up")
				return
			}
			timer := time.NewTimer(time.Hour)
			t.Cleanup(func() { timer.Stop() })
			exit, ok := lifecycleWithin(t, func() bool { return m.observeConnection(t.Context(), timer) })
			require.True(t, ok, "observeConnection must return within five seconds")
			assert.False(t, exit, "observeConnection should keep monitoring")
			if tc.optional {
				assert.Equal(t, 1, ws.retryFailures, "the connection monitor should leave an optional setup to its retries")
				return
			}
			connections := m.snapshotManagedConnections(ws)
			require.Len(t, connections, 2, "the connection monitor must reconnect the setup")
			for i, sub := range wanted {
				assert.NotNilf(t, connections[i].Subscriptions().Get(sub), "the connection monitor should restore %s", sub.Channel)
			}
		})
	}
}

// fakeConnection is a minimal Connection implementation used in cleanup tests.
type fakeConnection struct {
	Connection
	subscriptions     *subscription.Store
	subscriptionsHook func()
	shutdownCalled    bool
}

func (f *fakeConnection) Shutdown() error {
	f.shutdownCalled = true
	return nil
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
