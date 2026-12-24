package websocket

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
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
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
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
		weight    func(*subscription.Subscription) int
		retain    bool
		again     bool
	}{
		{name: "connection subscription", subscribe: connectionSubscription},
		{name: "connection subscription without a topic that its setup weighs", subscribe: connectionSubscription, weight: func(*subscription.Subscription) int { return 1 }},
		{name: "direct subscription", subscribe: directSubscription},
		// Kraken's unsubscriber does not remove a subscription that is resubscribing, so the manager's store still holds it
		{name: "direct subscription and an unsubscriber keeping it in the manager", subscribe: directSubscription, retain: true},
		{name: "connection subscription resubscribed again while it waits on its subscribe", subscribe: connectionSubscription, again: true},
	} {
		t.Run("managed connection at subscription limit with a "+tc.name, func(t *testing.T) {
			t.Parallel()
			m, conn := newManagedSubscriptionTestManager(t)
			m.MaxSubscriptionsPerConnection = 1
			setup := m.connections[conn].setup
			setup.SubscriptionWeight = tc.weight
			sub := &subscription.Subscription{Channel: "resubTest"}
			require.NoError(t, tc.subscribe(t.Context(), m, conn, sub), "subscribing must not error")
			require.Same(t, sub, conn.Subscriptions().Get(sub), "subscription must be recorded against the connection")
			var calls []string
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

				err = m.checkSubscriptions(conn, subscription.List{{Channel: "one", QualifiedChannel: "t"}, {Channel: "two", QualifiedChannel: "t"}, {Channel: "three", QualifiedChannel: "t"}})
				assert.ErrorIs(t, err, errSubscriptionsExceedsLimit, "checkSubscriptions should count each subscription sharing a topic against the connection subscription limit")

				require.NoError(t, conn.subscriptions.Add(&subscription.Subscription{Channel: "existing"}), "Add must not error")
				err = m.checkSubscriptions(conn, subscription.List{{Channel: "one"}})
				assert.NoError(t, err, "checkSubscriptions should allow subscriptions filling an occupied connection to its limit")

				err = m.checkSubscriptions(conn, subscription.List{{Channel: "one"}, {Channel: "two"}})
				assert.ErrorIs(t, err, errSubscriptionsExceedsLimit, "checkSubscriptions should count the connection's subscriptions against its limit")
			})
		}
	})

	t.Run("weighted connection subscription limit", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.useMultiConnectionManagement = true
		conn := &fakeConnection{subscriptions: subscription.NewStore()}
		wide := &fakeConnection{subscriptions: subscription.NewStore()}
		weight := func(s *subscription.Subscription) int {
			switch s.Channel {
			case "huge":
				return math.MaxInt
			case "rest":
				return math.MaxInt - 4
			}
			return topicLength(s)
		}
		byLength := &websocket{setup: &ConnectionSetup{MaxSubscriptions: 10, SubscriptionWeight: weight}, subscriptions: subscription.NewStore()}
		unlimited := &websocket{setup: &ConnectionSetup{MaxSubscriptions: math.MaxInt, SubscriptionWeight: weight}, subscriptions: subscription.NewStore()}
		peer := &fakeConnection{subscriptions: subscription.NewStore()}
		empty := &fakeConnection{subscriptions: subscription.NewStore()}
		unconfirmed := &fakeConnection{subscriptions: subscription.NewStore()}
		unrecorded := &fakeConnection{subscriptions: subscription.NewStore()}
		unrecordedWide := &fakeConnection{subscriptions: subscription.NewStore()}
		m.trackConnection(conn, byLength)
		m.trackConnection(peer, byLength)
		m.trackConnection(empty, byLength)
		m.trackConnection(unconfirmed, byLength)
		m.trackConnection(wide, unlimited)
		// Rows not on unrecorded or unrecordedWide also run on a manager without them, so those on byLength's connections keep wide as the only connection outside their setup
		earlier := NewManager()
		earlier.useMultiConnectionManagement = true
		for c, ws := range map[*fakeConnection]*websocket{conn: byLength, peer: byLength, empty: byLength, unconfirmed: byLength, wide: unlimited} {
			earlier.trackConnection(c, ws)
		}
		m.trackConnection(unrecorded, &websocket{setup: &ConnectionSetup{MaxSubscriptions: 10, SubscriptionWeight: weight}, subscriptions: subscription.NewStore()})
		m.trackConnection(unrecordedWide, &websocket{setup: &ConnectionSetup{MaxSubscriptions: math.MaxInt, SubscriptionWeight: weight}, subscriptions: subscription.NewStore()})
		for _, c := range []*fakeConnection{conn, wide, unrecorded, unrecordedWide} {
			require.NoError(t, c.subscriptions.Add(&subscription.Subscription{Channel: "held", QualifiedChannel: "aaaa"}), "Add must not error")
		}
		spare := &subscription.Subscription{Channel: "spare", QualifiedChannel: "ee"}
		for _, s := range []*subscription.Subscription{{Channel: "elsewhere", QualifiedChannel: "ddddddd"}, spare} {
			require.NoError(t, peer.subscriptions.Add(s), "Add must not error")
		}
		for state, s := range map[subscription.State]*subscription.Subscription{
			subscription.SubscribingState:   {Channel: "subscribing", QualifiedChannel: "ffff"},
			subscription.ResubscribingState: {Channel: "resubscribing", QualifiedChannel: "gg"},
		} {
			require.NoError(t, s.SetState(state), "SetState must not error")
			require.NoError(t, unconfirmed.subscriptions.Add(s), "Add must not error")
		}
		for c, ws := range map[*fakeConnection]*websocket{conn: byLength, peer: byLength, unconfirmed: byLength, wide: unlimited} {
			for _, s := range c.subscriptions.List() {
				require.NoError(t, ws.subscriptions.Add(s), "Add must not error")
			}
		}
		twice := &subscription.Subscription{Channel: "twice", QualifiedChannel: "bbbbbbb"}
		for _, tc := range []struct {
			name  string
			conn  *fakeConnection
			subs  subscription.List
			err   string
			errIs error
		}{
			{name: "a topic filling the connection to its limit", conn: conn, subs: topicSubscriptions("bbbbbb")},
			{name: "a topic taking the connection one over its limit", conn: conn, subs: topicSubscriptions("bbbbbbb"), err: "current subscriptions: 4, incoming subscriptions: 7, max subscriptions per connection: 10"},
			{name: "a subscription needing authentication taking the connection one over its limit", conn: conn, subs: subscription.List{{Channel: "private", Authenticated: true, QualifiedChannel: "bbbbbbb"}}, err: "current subscriptions: 4, incoming subscriptions: 7, max subscriptions per connection: 10"},
			{name: "a topic the connection holds beside one filling it", conn: conn, subs: subscription.List{{Channel: "alias", QualifiedChannel: "aaaa"}, {Channel: "other", QualifiedChannel: "bbbbbb"}}},
			{name: "two subscriptions to a new topic either side of another filling the connection to its limit", conn: conn, subs: subscription.List{{Channel: "book", QualifiedChannel: "bbbb"}, {Channel: "trade", QualifiedChannel: "cc"}, {Channel: "book", Levels: 50, QualifiedChannel: "bbbb"}}},
			{name: "two subscriptions to a new topic before another taking the connection one over its limit", conn: conn, subs: topicSubscriptions("bbbb", "bbbb", "ccc"), err: "current subscriptions: 4, incoming subscriptions: 7, max subscriptions per connection: 10"},
			{name: "a subscription named twice taking the connection one over its limit", conn: conn, subs: subscription.List{twice, twice}, err: "current subscriptions: 4, incoming subscriptions: 7, max subscriptions per connection: 10"},
			{name: "a topic filling the connection to its limit before another taking it one over", conn: conn, subs: topicSubscriptions("bbbbbb", "c"), err: "current subscriptions: 4, incoming subscriptions: 7, max subscriptions per connection: 10"},
			{name: "a topic another of the setup's connections holds taking the connection one over its limit", conn: conn, subs: topicSubscriptions("ddddddd"), err: "current subscriptions: 4, incoming subscriptions: 7, max subscriptions per connection: 10"},
			{name: "a topic another of the setup's connections holds on an empty connection", conn: empty, subs: subscription.List{{Channel: "alias", QualifiedChannel: "ddddddd"}}},
			{name: "a repeat of a subscription the connection holds after an alias of its topic", conn: conn, subs: subscription.List{{Channel: "alias", QualifiedChannel: "aaaa"}, {Channel: "held", QualifiedChannel: "aaaa"}}, errIs: subscription.ErrDuplicate},
			{name: "a repeat of a subscription the connection holds before an alias of its topic", conn: conn, subs: subscription.List{{Channel: "held", QualifiedChannel: "aaaa"}, {Channel: "alias", QualifiedChannel: "aaaa"}}, errIs: subscription.ErrDuplicate},
			{name: "a repeat of a subscription another of the setup's connections holds", conn: conn, subs: subscription.List{{Channel: "spare", QualifiedChannel: "ee"}}, errIs: subscription.ErrDuplicate},
			{name: "a repeat of a subscription the connection holds without its topic", conn: conn, subs: subscription.List{{Channel: "held"}}, errIs: subscription.ErrDuplicate},
			{name: "a repeat of a subscription the connection holds with another topic", conn: conn, subs: subscription.List{{Channel: "held", QualifiedChannel: "zzzz"}}, errIs: subscription.ErrDuplicate},
			{name: "a repeat of a subscription the connection holds", conn: conn, subs: subscription.List{{Channel: "held", QualifiedChannel: "aaaa"}}, errIs: subscription.ErrDuplicate},
			{name: "a repeat of a subscription another of the setup's connections holds on an empty connection", conn: empty, subs: subscription.List{{Channel: "spare", QualifiedChannel: "ee"}}, errIs: subscription.ErrDuplicate},
			{name: "the subscription another of the setup's connections holds on an empty connection", conn: empty, subs: subscription.List{spare}, errIs: subscription.ErrDuplicate},
			{name: "a repeat of a subscription another of the setup's connections holds taking the connection one over its limit", conn: conn, subs: subscription.List{{Channel: "elsewhere", QualifiedChannel: "ddddddd"}}, err: "current subscriptions: 4, incoming subscriptions: 7, max subscriptions per connection: 10"},
			{name: "a repeat of a subscription another of the setup's connections holds beside a topic filling the connection to its limit", conn: conn, subs: subscription.List{{Channel: "spare", QualifiedChannel: "ee"}, {Channel: "other", QualifiedChannel: "bbbb"}}, errIs: subscription.ErrDuplicate},
			{name: "a repeat of a subscription the connection holds before a topic taking it one over its limit", conn: conn, subs: subscription.List{{Channel: "held", QualifiedChannel: "aaaa"}, {Channel: "other", QualifiedChannel: "bbbbbbb"}}, err: "current subscriptions: 4, incoming subscriptions: 7, max subscriptions per connection: 10"},
			{name: "two aliases of a topic the connection holds beside a topic taking it one over its limit", conn: conn, subs: subscription.List{{Channel: "alias", QualifiedChannel: "aaaa"}, {Channel: "alias", Levels: 50, QualifiedChannel: "aaaa"}, {Channel: "other", QualifiedChannel: "bbbbbbb"}}, err: "current subscriptions: 4, incoming subscriptions: 7, max subscriptions per connection: 10"},
			{name: "a topic filling an empty connection to its limit", conn: empty, subs: topicSubscriptions("bbbbbbbbbb")},
			{name: "a topic taking an empty connection one over its limit", conn: empty, subs: topicSubscriptions("bbbbbbbbbbb"), err: "current subscriptions: 0, incoming subscriptions: 11, max subscriptions per connection: 10"},
			{name: "topics differing only in case taking an empty connection one over its limit", conn: empty, subs: subscription.List{{Channel: "lower", QualifiedChannel: "book"}, {Channel: "upper", QualifiedChannel: "BOOK"}, {Channel: "other", QualifiedChannel: "abc"}}, err: "current subscriptions: 0, incoming subscriptions: 11, max subscriptions per connection: 10"},
			{name: "more subscriptions than the limit to one topic on an empty connection whose setup holds other subscriptions", conn: empty, subs: topicSubscriptions(slices.Repeat([]string{"z"}, 11)...)},
			{name: "a topic filling the connection to its limit on a setup that has not recorded the topic it holds", conn: unrecorded, subs: topicSubscriptions("bbbbbb")},
			{name: "a topic taking the connection one over its limit on a setup that has not recorded the topic it holds", conn: unrecorded, subs: topicSubscriptions("bbbbbbb"), err: "current subscriptions: 4, incoming subscriptions: 7, max subscriptions per connection: 10"},
			{name: "a topic the connection holds beside one filling it on a setup that has not recorded that topic", conn: unrecorded, subs: subscription.List{{Channel: "alias", QualifiedChannel: "aaaa"}, {Channel: "other", QualifiedChannel: "bbbbbb"}}},
			{name: "a topic weighing the largest int on a setup that has not recorded the topic the connection holds", conn: unrecorded, subs: subscription.List{{Channel: "huge", QualifiedChannel: "z"}}, err: fmt.Sprintf("current subscriptions: 4, incoming subscriptions: %d, max subscriptions per connection: 10", math.MaxInt)},
			{name: "more subscriptions than the limit to a topic fitting beside the held one on a setup that has not recorded it", conn: unrecorded, subs: topicSubscriptions(slices.Repeat([]string{"z"}, 11)...)},
			{name: "a topic taking a connection one over its limit beside subscriptions still subscribing or resubscribing", conn: unconfirmed, subs: topicSubscriptions("hhhhh"), err: "current subscriptions: 6, incoming subscriptions: 5, max subscriptions per connection: 10"},
			{name: "a topic weighing the largest int", conn: conn, subs: subscription.List{{Channel: "huge", QualifiedChannel: "z"}}, err: fmt.Sprintf("current subscriptions: 4, incoming subscriptions: %d, max subscriptions per connection: 10", math.MaxInt)},
			{name: "a topic filling a connection to a limit of the largest int", conn: wide, subs: subscription.List{{Channel: "rest", QualifiedChannel: "z"}}},
			{name: "a topic taking a connection past a limit of the largest int", conn: wide, subs: subscription.List{{Channel: "huge", QualifiedChannel: "z"}}, err: fmt.Sprintf("current subscriptions: 4, incoming subscriptions: %d, max subscriptions per connection: %d", math.MaxInt, math.MaxInt)},
			{name: "a topic filling a connection to a limit of the largest int on a setup that has not recorded the topic it holds", conn: unrecordedWide, subs: subscription.List{{Channel: "rest", QualifiedChannel: "z"}}},
			{name: "a topic taking a connection past a limit of the largest int on a setup that has not recorded the topic it holds", conn: unrecordedWide, subs: subscription.List{{Channel: "huge", QualifiedChannel: "z"}}, err: fmt.Sprintf("current subscriptions: 4, incoming subscriptions: %d, max subscriptions per connection: %d", math.MaxInt, math.MaxInt)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				managers := []*Manager{m}
				if tc.conn != unrecorded && tc.conn != unrecordedWide {
					managers = append(managers, earlier)
				}
				for _, manager := range managers {
					err := manager.checkSubscriptions(tc.conn, tc.subs)
					switch {
					case tc.errIs != nil:
						assert.ErrorIs(t, err, tc.errIs, "checkSubscriptions should refuse a repeat of a subscription the setup holds")
					case tc.err == "":
						assert.NoError(t, err, "checkSubscriptions should allow topics within the weighted limit")
					default:
						require.ErrorIs(t, err, errSubscriptionsExceedsLimit, "checkSubscriptions must refuse topics past the weighted limit")
						assert.ErrorContains(t, err, tc.err, "checkSubscriptions should report the weights of the held and incoming topics")
					}
				}
			})
		}
	})

	t.Run("weighted connection subscription limit by what each store holds", func(t *testing.T) {
		t.Parallel()
		ethUSDT := currency.NewPair(currency.ETH, currency.USDT)
		for _, tc := range []struct {
			name         string
			managerLimit int
			weights      map[string]int
			held         subscription.List
			peers        []subscription.List
			unrecorded   []string
			recorded     subscription.List
			otherSetup   subscription.List
			states       map[string]subscription.State
			subs         subscription.List
			err          string
			errIs        error
		}{
			{name: "a topic filling the connection on a setup that has recorded only some of its topics", held: topicSubscriptions("aaaa", "bb"), peers: []subscription.List{topicSubscriptions("ddddddd")}, unrecorded: []string{"aaaa"}, subs: topicSubscriptions("bbbb")},
			{name: "a topic taking the connection one over its limit on a setup that has recorded only some of its topics", held: topicSubscriptions("aaaa", "bb"), peers: []subscription.List{topicSubscriptions("ddddddd")}, unrecorded: []string{"aaaa"}, subs: topicSubscriptions("ccccc"), err: "current subscriptions: 6, incoming subscriptions: 5, max subscriptions per connection: 10"},
			{name: "a topic taking the only connection of a setup holding nothing one over its limit", subs: topicSubscriptions("bbbbbbbbbbb"), err: "current subscriptions: 0, incoming subscriptions: 11, max subscriptions per connection: 10"},
			{name: "a topic taking the only connection of a setup holding nothing one over its limit below the manager's", managerLimit: 15, subs: topicSubscriptions("bbbbbbbbbbb"), err: "current subscriptions: 0, incoming subscriptions: 11, max subscriptions per connection: 10"},
			{name: "two topics, each fitting alone, taking an empty connection one over its limit on a setup holding nothing", peers: []subscription.List{{}}, subs: topicSubscriptions("bbbbbb", "ccccc"), err: "current subscriptions: 0, incoming subscriptions: 11, max subscriptions per connection: 10"},
			{name: "an alias of the only topic the setup holds on its only connection", held: topicSubscriptions("aaaaaa"), subs: subscription.List{{Channel: "alias", QualifiedChannel: "aaaaaa"}}},
			{name: "a topic filling a connection holding three subscriptions to one topic", held: topicSubscriptions("a", "a", "a"), subs: topicSubscriptions("bbbbbbbbb")},
			{name: "a topic on an empty connection beside one holding as many subscriptions as the limit", peers: []subscription.List{topicSubscriptions(slices.Repeat([]string{"u"}, 10)...)}, subs: topicSubscriptions("bbb")},
			{name: "a topic filling the only connection of a setup that has recorded only some of its topics", held: topicSubscriptions("aaaa", "bb"), unrecorded: []string{"aaaa"}, subs: topicSubscriptions("bbbb")},
			{name: "a topic taking the only connection of a setup that has recorded only some of its topics one over its limit", held: topicSubscriptions("aaaa", "bb"), unrecorded: []string{"aaaa"}, subs: topicSubscriptions("ccccc"), err: "current subscriptions: 6, incoming subscriptions: 5, max subscriptions per connection: 10"},
			{name: "a topic taking the connection one over its limit on a setup that has recorded only its peer's topics", held: topicSubscriptions("aaaa"), peers: []subscription.List{topicSubscriptions("ddddddd")}, unrecorded: []string{"aaaa"}, subs: topicSubscriptions("bbbbbbb"), err: "current subscriptions: 4, incoming subscriptions: 7, max subscriptions per connection: 10"},
			{name: "a topic taking the connection one over its limit on a setup that has recorded only its peer's two topics", held: topicSubscriptions("aaaa"), peers: []subscription.List{topicSubscriptions("dd", "eeeee")}, unrecorded: []string{"aaaa"}, subs: topicSubscriptions("bbbbbbb"), err: "current subscriptions: 4, incoming subscriptions: 7, max subscriptions per connection: 10"},
			{name: "a topic taking the connection one over its limit beside an empty peer on a setup that has recorded nothing", held: topicSubscriptions("aaaa"), peers: []subscription.List{{}}, unrecorded: []string{"aaaa"}, subs: topicSubscriptions("bbbbbbb"), err: "current subscriptions: 4, incoming subscriptions: 7, max subscriptions per connection: 10"},
			{name: "an alias of a topic the setup has not recorded beside a topic filling the connection", held: topicSubscriptions("aaaa", "bb"), unrecorded: []string{"aaaa"}, subs: subscription.List{{Channel: "alias", QualifiedChannel: "aaaa"}, {Channel: "other", QualifiedChannel: "bbbb"}}},
			{name: "an alias of the topic the connection holds beside a topic filling it on a setup that has recorded only its peer's topics", held: topicSubscriptions("aaaa"), peers: []subscription.List{topicSubscriptions("ddddddd")}, unrecorded: []string{"aaaa"}, subs: subscription.List{{Channel: "alias", QualifiedChannel: "aaaa"}, {Channel: "other", QualifiedChannel: "bbbbbb"}}},
			{name: "a topic filling a connection holding as many subscriptions to one topic as the limit", held: topicSubscriptions(slices.Repeat([]string{"u"}, 10)...), subs: topicSubscriptions("bbbbbbbbb")},
			{name: "a topic filling a connection holding more subscriptions to one topic than the limit", held: topicSubscriptions(slices.Repeat([]string{"u"}, 11)...), subs: topicSubscriptions("bbbbbbbbb")},
			{name: "a topic filling an empty connection to its limit beside a peer holding a topic", peers: []subscription.List{topicSubscriptions("ddddddd")}, subs: topicSubscriptions("bbbbbbbbbb")},
			{name: "a topic filling an empty connection to its limit beside a peer holding more subscriptions to one topic than the limit", peers: []subscription.List{topicSubscriptions(slices.Repeat([]string{"u"}, 11)...)}, subs: topicSubscriptions("bbbbbbbbbb")},
			{name: "a topic a peer holds beside another taking an empty connection one over its limit", peers: []subscription.List{topicSubscriptions("ddddddd")}, subs: subscription.List{{Channel: "alias", QualifiedChannel: "ddddddd"}, {Channel: "other", QualifiedChannel: "bbbb"}}, err: "current subscriptions: 0, incoming subscriptions: 11, max subscriptions per connection: 10"},
			{name: "more subscriptions than the limit to one topic on an empty connection", subs: topicSubscriptions(slices.Repeat([]string{"z"}, 11)...)},
			{name: "a topic taking the only connection one over its limit on a setup that has recorded only a lighter subscription than it holds", held: topicSubscriptions("aaaaaa"), unrecorded: []string{"aaaaaa"}, recorded: topicSubscriptions("bb"), subs: topicSubscriptions("ccccc"), err: "current subscriptions: 6, incoming subscriptions: 5, max subscriptions per connection: 10"},
			{name: "an alias of a subscription the setup has recorded but no connection holds beside a topic taking the only connection one over its limit", recorded: subscription.List{{Channel: "book", QualifiedChannel: "bbbb"}}, subs: subscription.List{{Channel: "alias", QualifiedChannel: "bbbb"}, {Channel: "other", QualifiedChannel: "ccccccc"}}, err: "current subscriptions: 0, incoming subscriptions: 11, max subscriptions per connection: 10"},
			{name: "a repeat of a subscription the setup has recorded but no connection holds on its only connection", recorded: subscription.List{{Channel: "book", QualifiedChannel: "bbbb"}}, subs: subscription.List{{Channel: "book", QualifiedChannel: "bbbb"}}, errIs: subscription.ErrDuplicate},
			{name: "a repeat of a subscription for an asset the setup has recorded but no connection holds on its only connection", recorded: subscription.List{{Channel: "book", Asset: asset.Spot, QualifiedChannel: "bbbb"}}, subs: subscription.List{{Channel: "book", Asset: asset.Spot, QualifiedChannel: "bbbb"}}, errIs: subscription.ErrDuplicate},
			{name: "a topic taking the connection one over its limit on a setup that has recorded another subscription to the topic it holds but not its own", held: topicSubscriptions("aaaa"), unrecorded: []string{"aaaa"}, recorded: subscription.List{{Channel: "alias", QualifiedChannel: "aaaa"}}, subs: topicSubscriptions("bbbbbbb"), err: "current subscriptions: 4, incoming subscriptions: 7, max subscriptions per connection: 10"},
			{name: "a topic filling the connection on a setup that has recorded a peer's subscription to a heavier topic under the key of the one it holds", held: subscription.List{{Channel: "held", QualifiedChannel: "aaaa"}}, peers: []subscription.List{{{Channel: "held", QualifiedChannel: "bbbbbbbb"}}}, unrecorded: []string{"aaaa"}, subs: topicSubscriptions("cccccc")},
			{name: "a topic filling a connection holding two subscriptions to one topic on a setup that has recorded only one", held: subscription.List{{Channel: "held", QualifiedChannel: "aaaa"}, {Channel: "alias", QualifiedChannel: "aaaa"}}, unrecorded: []string{"aaaa"}, recorded: subscription.List{{Channel: "alias", QualifiedChannel: "aaaa"}}, subs: topicSubscriptions("bbbbbb")},
			{name: "an alias of a topic the setup has recorded beside a topic filling a connection holding one it has not", held: topicSubscriptions("aaaa", "bb"), unrecorded: []string{"bb"}, subs: subscription.List{{Channel: "alias", QualifiedChannel: "aaaa"}, {Channel: "other", QualifiedChannel: "bbbb"}}},
			{name: "a repeat of a subscription a peer holds to the topic the connection holds beside a new topic", held: subscription.List{{Channel: "alias", QualifiedChannel: "aaaa"}}, peers: []subscription.List{{{Channel: "book", QualifiedChannel: "aaaa"}}}, subs: subscription.List{{Channel: "book", QualifiedChannel: "aaaa"}, {Channel: "other", QualifiedChannel: "bb"}}, errIs: subscription.ErrDuplicate},
			{name: "a topic taking the connection one over its limit beside an unsubscribed subscription the setup has not recorded", held: subscription.List{{Channel: "unsubscribed", QualifiedChannel: "aaaa"}}, unrecorded: []string{"aaaa"}, states: map[string]subscription.State{"unsubscribed": subscription.UnsubscribedState}, subs: topicSubscriptions("bbbbbbb"), err: "current subscriptions: 4, incoming subscriptions: 7, max subscriptions per connection: 10"},
			{name: "a topic taking the connection one over its limit beside a subscription still subscribing that the setup has not recorded", held: subscription.List{{Channel: "subscribing", QualifiedChannel: "aaaa"}, {Channel: "other", QualifiedChannel: "bb"}}, unrecorded: []string{"aaaa"}, states: map[string]subscription.State{"subscribing": subscription.SubscribingState}, subs: topicSubscriptions("ccccc"), err: "current subscriptions: 6, incoming subscriptions: 5, max subscriptions per connection: 10"},
			{name: "topics resubscribing, subscribed or subscribing taking the connection past its limit", held: topicSubscriptions("aaaa"), states: map[string]subscription.State{"resubscribing": subscription.ResubscribingState, "subscribed": subscription.SubscribedState, "subscribing": subscription.SubscribingState}, subs: subscription.List{{Channel: "resubscribing", QualifiedChannel: "bbb"}, {Channel: "subscribed", QualifiedChannel: "ccc"}, {Channel: "subscribing", QualifiedChannel: "ddd"}}, err: "current subscriptions: 4, incoming subscriptions: 9, max subscriptions per connection: 10"},
			{name: "a topic taking a connection holding a subscription needing authentication one over its limit", held: subscription.List{{Channel: "private", Authenticated: true, QualifiedChannel: "aaaa"}}, subs: topicSubscriptions("bbbbbbb"), err: "current subscriptions: 4, incoming subscriptions: 7, max subscriptions per connection: 10"},
			{name: "subscriptions without a topic taking an empty connection one over its limit", subs: subscription.List{{Channel: "bundle"}, {Channel: "trade"}}, err: "current subscriptions: 0, incoming subscriptions: 11, max subscriptions per connection: 10"},
			{name: "a topic taking a connection holding a subscription without a topic one over its limit", held: subscription.List{{Channel: "bundle"}}, subs: topicSubscriptions("ccccc"), err: "current subscriptions: 6, incoming subscriptions: 5, max subscriptions per connection: 10"},
			{name: "a subscription without a topic for two pairs filling the connection", held: topicSubscriptions("aaaa"), subs: subscription.List{{Channel: "bundle", Pairs: currency.Pairs{currency.NewBTCUSDT(), ethUSDT}}}},
			{name: "subscriptions to one channel for two pairs, each with its own topic, taking an empty connection one over its limit", subs: subscription.List{{Channel: "ticker", Pairs: currency.Pairs{currency.NewBTCUSDT()}, QualifiedChannel: "bbbbbb"}, {Channel: "ticker", Pairs: currency.Pairs{ethUSDT}, QualifiedChannel: "ccccc"}}, err: "current subscriptions: 0, incoming subscriptions: 11, max subscriptions per connection: 10"},
			{name: "a topic taking a connection holding subscriptions to one channel for two pairs one over its limit", held: subscription.List{{Channel: "ticker", Pairs: currency.Pairs{currency.NewBTCUSDT()}, QualifiedChannel: "aaaa"}, {Channel: "ticker", Pairs: currency.Pairs{ethUSDT}, QualifiedChannel: "bbbb"}}, subs: topicSubscriptions("ccc"), err: "current subscriptions: 8, incoming subscriptions: 3, max subscriptions per connection: 10"},
			{name: "a subscription to a channel the connection holds for another pair", held: subscription.List{{Channel: "ticker", Pairs: currency.Pairs{currency.NewBTCUSDT()}, QualifiedChannel: "aaaa"}}, subs: subscription.List{{Channel: "ticker", Pairs: currency.Pairs{ethUSDT}, QualifiedChannel: "bbbb"}}},
			{name: "a subscription to a channel the connection holds for another pair taking it one over its limit", held: subscription.List{{Channel: "ticker", Pairs: currency.Pairs{currency.NewBTCUSDT()}, QualifiedChannel: "aaaa"}}, subs: subscription.List{{Channel: "ticker", Pairs: currency.Pairs{ethUSDT}, QualifiedChannel: "bbbbbbb"}}, err: "current subscriptions: 4, incoming subscriptions: 7, max subscriptions per connection: 10"},
			{name: "two subscriptions to a topic at different intervals filling the connection", held: topicSubscriptions("aaaa"), subs: subscription.List{{Channel: "candles", Interval: kline.OneMin, QualifiedChannel: "bbbbbb"}, {Channel: "candles", Interval: kline.FiveMin, QualifiedChannel: "bbbbbb"}}},
			{name: "a repeat of a subscription the setup has recorded under a key of its own on its only connection", recorded: subscription.List{{Key: 42, Channel: "keyed", QualifiedChannel: "kk"}}, subs: subscription.List{{Key: 42, Channel: "keyed", QualifiedChannel: "kk"}}, errIs: subscription.ErrDuplicate},
			{name: "a subscription another setup holds on the only connection of a setup holding nothing", otherSetup: subscription.List{{Channel: "depth", QualifiedChannel: "book"}}, subs: subscription.List{{Channel: "depth", QualifiedChannel: "book"}}},
			{name: "a subscription another setup holds taking the only connection of a setup holding nothing one over its limit", otherSetup: subscription.List{{Channel: "depth", QualifiedChannel: "bbbbbbbbbbb"}}, subs: subscription.List{{Channel: "depth", QualifiedChannel: "bbbbbbbbbbb"}}, err: "current subscriptions: 0, incoming subscriptions: 11, max subscriptions per connection: 10"},
			{name: "a topic taking the connection one over its limit beside a subscription weighing more than the length of its topic", weights: map[string]int{"depth": 7}, held: subscription.List{{Channel: "depth", QualifiedChannel: "book"}}, subs: topicSubscriptions("rate"), err: "current subscriptions: 7, incoming subscriptions: 4, max subscriptions per connection: 10"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				// A subscription without a topic weighs what the topics it expands into would, here its channel's length
				weight := func(s *subscription.Subscription) int {
					if w, ok := tc.weights[s.Channel]; ok {
						return w
					}
					return len(cmp.Or(s.QualifiedChannel, s.Channel))
				}
				one := func(*subscription.Subscription) int { return 1 }
				const sharedURL = "wss://shared.example/public"
				// The ends of the surrounding layout neither weigh nor share the limit, hiding a check that takes another setup at an end of the URL's list only when it does, so each row also runs beside other alone
				for _, layout := range []struct {
					name       string
					surrounded bool
				}{
					{name: "beside other alone"},
					{name: "among setups unlike the one under test", surrounded: true},
				} {
					t.Run(layout.name, func(t *testing.T) {
						// The layouts share the row's subscriptions, so they run in turn
						setStates := func(subs subscription.List) {
							for _, s := range subs {
								if state, ok := tc.states[s.Channel]; ok && s.State() != state {
									require.NoError(t, s.SetState(state), "SetState must not error")
								}
							}
						}
						m := NewManager()
						m.useMultiConnectionManagement = true
						m.MaxSubscriptionsPerConnection = cmp.Or(tc.managerLimit, 5) // The setup's limit applies above or below the manager's
						ws := &websocket{setup: &ConnectionSetup{URL: sharedURL, MaxSubscriptions: 10, SubscriptionWeight: weight}, subscriptions: subscription.NewStore()}
						other := &websocket{setup: &ConnectionSetup{URL: sharedURL, MaxSubscriptions: 10, SubscriptionWeight: weight}, subscriptions: subscription.NewStore()}
						m.connectionManager = []*websocket{ws, other}
						if layout.surrounded {
							// Setups unlike the one under test surround it, so a lookup by URL, position, limit or weighting can take another setup for its own, and each holds a copy of other's subscriptions, so a store taken that way holds what other does
							m.connectionManager = []*websocket{
								{setup: &ConnectionSetup{URL: sharedURL, MaxSubscriptions: 20}, subscriptions: subscription.NewStore()},
								{setup: &ConnectionSetup{URL: sharedURL, MaxSubscriptions: 10, SubscriptionWeight: one}, subscriptions: subscription.NewStore()},
								ws, other,
								{setup: &ConnectionSetup{URL: sharedURL, MaxSubscriptions: 10, SubscriptionWeight: one}, subscriptions: subscription.NewStore()},
								{setup: &ConnectionSetup{URL: sharedURL, MaxSubscriptions: 20}, subscriptions: subscription.NewStore()},
							}
						}
						track := func(setup *websocket, subs subscription.List) *fakeConnection {
							c := &fakeConnection{subscriptions: subscription.NewStore()}
							m.trackConnection(c, setup)
							setStates(subs)
							for _, s := range subs {
								require.NoError(t, c.subscriptions.Add(s), "Add must not error")
								if !slices.Contains(tc.unrecorded, s.QualifiedChannel) {
									require.NoError(t, setup.subscriptions.Add(s), "Add must not error")
								}
							}
							return c
						}
						conn := track(ws, tc.held)
						for _, held := range tc.peers {
							track(ws, held)
						}
						for _, setup := range m.connectionManager {
							if setup != ws && setup != other {
								track(setup, tc.otherSetup.Clone())
							}
						}
						track(other, tc.otherSetup)
						for _, s := range tc.recorded {
							require.NoError(t, ws.subscriptions.Add(s), "Add must not error")
						}
						setStates(tc.subs)
						err := m.checkSubscriptions(conn, tc.subs)
						switch {
						case tc.errIs != nil:
							assert.ErrorIs(t, err, tc.errIs, "checkSubscriptions should refuse a repeat of a subscription the setup holds")
						case tc.err == "":
							assert.NoError(t, err, "checkSubscriptions should allow topics within the weighted limit")
						default:
							require.ErrorIs(t, err, errSubscriptionsExceedsLimit, "checkSubscriptions must refuse topics past the weighted limit")
							assert.ErrorContains(t, err, tc.err, "checkSubscriptions should report the weights of the held and incoming topics")
						}
					})
				}
			})
		}
	})

	t.Run("weighted connection subscription limit below the manager's limit", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.useMultiConnectionManagement = true
		m.MaxSubscriptionsPerConnection = 15
		conn := &fakeConnection{subscriptions: subscription.NewStore()}
		ws := &websocket{setup: &ConnectionSetup{MaxSubscriptions: 10, SubscriptionWeight: topicLength}, subscriptions: subscription.NewStore()}
		m.trackConnection(conn, ws)
		held := &subscription.Subscription{Channel: "held", QualifiedChannel: "aaaa"}
		require.NoError(t, conn.subscriptions.Add(held), "Add must not error")
		require.NoError(t, ws.subscriptions.Add(held), "Add must not error")

		assert.NoError(t, m.checkSubscriptions(conn, topicSubscriptions("bbbbbb")), "checkSubscriptions should allow topics filling the setup's limit")
		err := m.checkSubscriptions(conn, topicSubscriptions("bbbbbbb"))
		require.ErrorIs(t, err, errSubscriptionsExceedsLimit, "checkSubscriptions must refuse topics past the setup's limit")
		assert.ErrorContains(t, err, "current subscriptions: 4, incoming subscriptions: 7, max subscriptions per connection: 10", "checkSubscriptions should report the setup's limit rather than the manager's")
	})

	t.Run("connection subscription limit beside another registered setup", func(t *testing.T) {
		t.Parallel()
		one := func(*subscription.Subscription) int { return 1 }
		spotTicker := func() *subscription.Subscription {
			return &subscription.Subscription{Channel: "ticker", Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}, QualifiedChannel: "ticker.BTCUSDT"}
		}
		linearTicker := func() *subscription.Subscription {
			return &subscription.Subscription{Channel: "ticker", Asset: asset.USDCMarginedFutures, Pairs: currency.Pairs{currency.NewPair(currency.BTC, currency.USDC)}, QualifiedChannel: "tickers.BTCUSDC"}
		}
		subscribedTicker := func(a asset.Item, pair currency.Pair) *subscription.Subscription {
			s := &subscription.Subscription{Channel: "ticker", Enabled: true, Asset: a, Pairs: currency.Pairs{pair}, QualifiedChannel: "tickers." + pair.Base.Upper().String() + pair.Quote.Upper().String()}
			require.NoError(t, s.SetState(subscription.SubscribedState), "SetState must not error")
			return s
		}
		linearBook := func() *subscription.Subscription {
			return &subscription.Subscription{Channel: "orderbook", Asset: asset.USDCMarginedFutures, Pairs: currency.Pairs{currency.NewPair(currency.BTC, currency.USDC)}, Levels: 1, QualifiedChannel: "orderbook.1.BTCUSDC"}
		}
		type registration struct {
			url           string
			filter        any
			limit         int
			weight        func(*subscription.Subscription) int
			authenticated bool
			held, sibling subscription.List
		}
		for _, tc := range []struct {
			name         string
			other, owner registration
			managerHeld  subscription.List
			sub          *subscription.Subscription
			err          string
			errIs        error
		}{
			{name: "a repeat of a subscription the setup holds beside a setup with another message filter", other: registration{filter: asset.USDTMarginedFutures, limit: 32, weight: topicLength}, owner: registration{filter: asset.USDCMarginedFutures, limit: 32, weight: topicLength, held: subscription.List{linearTicker()}}, sub: linearTicker(), errIs: subscription.ErrDuplicate},
			{name: "a repeat of a USDC-margined ticker the setup holds beside a USDT-margined setup holding a ticker of its own", other: registration{filter: asset.USDTMarginedFutures, limit: 32, weight: topicLength, held: subscription.List{{Channel: "ticker", Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{currency.NewBTCUSDT()}, QualifiedChannel: "tickers.BTCUSDT"}}}, owner: registration{filter: asset.USDCMarginedFutures, limit: 32, weight: topicLength, held: subscription.List{linearTicker()}}, sub: linearTicker(), errIs: subscription.ErrDuplicate},
			{name: "a repeat of a subscription for an asset the setup holds beside a setup filtered by that asset", other: registration{filter: asset.Spot, limit: 32, weight: topicLength}, owner: registration{limit: 32, weight: topicLength, held: subscription.List{spotTicker()}}, sub: spotTicker(), errIs: subscription.ErrDuplicate},
			{name: "a repeat of a subscription the setup holds beside a setup holding another channel for its pair", other: registration{filter: "trades", limit: 32, weight: topicLength, held: subscription.List{{Channel: "trade", Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}, QualifiedChannel: "trade.BTCUSDT"}}}, owner: registration{filter: "tickers", limit: 32, weight: topicLength, held: subscription.List{spotTicker()}}, sub: spotTicker(), errIs: subscription.ErrDuplicate},
			{name: "a repeat of a subscription needing authentication the setup holds beside an authenticated setup without a message filter", other: registration{limit: 32, weight: topicLength, authenticated: true}, owner: registration{filter: "private-b", limit: 32, weight: topicLength, authenticated: true, held: subscription.List{{Channel: "orders", Authenticated: true, QualifiedChannel: "orders.BTCUSDT"}}}, sub: &subscription.Subscription{Channel: "orders", Authenticated: true, QualifiedChannel: "orders.BTCUSDT"}, errIs: subscription.ErrDuplicate},
			{name: "a repeat of a subscription the setup holds on a setup that does not weigh beside one that does", other: registration{filter: "topic", limit: 32, weight: topicLength}, owner: registration{filter: "count", limit: 32, held: subscription.List{spotTicker()}}, sub: spotTicker(), errIs: subscription.ErrDuplicate},
			{name: "a repeat of a subscription the setup holds beside a setup whose message filter is the subscription's channel and the setup's own in lower case", other: registration{filter: "ticker", limit: 32, weight: topicLength}, owner: registration{filter: "TICKER", limit: 32, weight: topicLength, held: subscription.List{spotTicker()}}, sub: spotTicker(), errIs: subscription.ErrDuplicate},
			{name: "a subscription a setup with another message filter holds", other: registration{filter: "other", limit: 32, weight: topicLength, held: subscription.List{spotTicker()}}, owner: registration{filter: "owner", limit: 32, weight: topicLength}, sub: spotTicker()},
			{name: "a subscription a setup on another URL with the same message filter holds", other: registration{url: "wss://shared.example/private", filter: asset.Spot, limit: 32, weight: topicLength, held: subscription.List{spotTicker()}}, owner: registration{filter: asset.Spot, limit: 32, weight: topicLength}, sub: spotTicker()},
			{name: "a subscription within the setup's limit beside a setup filtered by its pair that holds it and weighs it past that limit", other: registration{filter: currency.NewBTCUSDT(), limit: 32, weight: topicLength, held: subscription.List{spotTicker()}}, owner: registration{filter: asset.Spot, limit: 12, weight: one}, sub: spotTicker()},
			{name: "a subscription within the setup's limit beside a setup with the same message filter on its URL without the query that holds it and weighs it past that limit", other: registration{filter: asset.Spot, limit: 32, weight: topicLength, held: subscription.List{spotTicker()}}, owner: registration{url: "wss://shared.example/public?market=spot", filter: asset.Spot, limit: 12, weight: one}, sub: spotTicker()},
			{name: "a subscription within the setup's limit beside a setup filtered by all assets that holds it and weighs it past that limit", other: registration{filter: asset.All, limit: 32, weight: topicLength, held: subscription.List{spotTicker()}}, owner: registration{filter: asset.Spot, limit: 12, weight: one}, sub: spotTicker()},
			{name: "a USDC-margined ticker filling an occupied connection to its setup's limit beside a USDT-margined setup holding that limit's worth", other: registration{filter: asset.USDTMarginedFutures, limit: 30, weight: topicLength, held: subscription.List{subscribedTicker(asset.USDTMarginedFutures, currency.NewBTCUSDT()), subscribedTicker(asset.USDTMarginedFutures, currency.NewPair(currency.ETH, currency.USDT))}}, owner: registration{filter: asset.USDCMarginedFutures, limit: 30, weight: topicLength, held: subscription.List{subscribedTicker(asset.USDCMarginedFutures, currency.NewPair(currency.ETH, currency.USDC))}}, sub: linearTicker()},
			{name: "a USDC-margined ticker on an empty connection within its setup's limit beside a USDT-margined setup holding that limit's worth", other: registration{filter: asset.USDTMarginedFutures, limit: 30, weight: topicLength, held: subscription.List{subscribedTicker(asset.USDTMarginedFutures, currency.NewBTCUSDT()), subscribedTicker(asset.USDTMarginedFutures, currency.NewPair(currency.ETH, currency.USDT))}}, owner: registration{filter: asset.USDCMarginedFutures, limit: 30, weight: topicLength}, sub: linearTicker()},
			{name: "a USDC-margined order book filling an empty connection to its setup's limit beside a USDT-margined setup with room left holding a ticker", other: registration{filter: asset.USDTMarginedFutures, limit: 19, weight: topicLength, held: subscription.List{subscribedTicker(asset.USDTMarginedFutures, currency.NewBTCUSDT())}}, owner: registration{filter: asset.USDCMarginedFutures, limit: 19, weight: topicLength}, sub: linearBook()},
			{name: "a USDC-margined ticker filling an occupied connection to its setup's limit beside a USDT-margined setup holding a ticker on each of two connections", other: registration{filter: asset.USDTMarginedFutures, limit: 30, weight: topicLength, held: subscription.List{subscribedTicker(asset.USDTMarginedFutures, currency.NewBTCUSDT())}, sibling: subscription.List{subscribedTicker(asset.USDTMarginedFutures, currency.NewPair(currency.ETH, currency.USDT))}}, owner: registration{filter: asset.USDCMarginedFutures, limit: 30, weight: topicLength, held: subscription.List{subscribedTicker(asset.USDCMarginedFutures, currency.NewPair(currency.ETH, currency.USDC))}}, sub: linearTicker()},
			{name: "a USDC-margined ticker filling an occupied connection to its setup's limit beside a USDT-margined setup on another URL holding that limit's worth", other: registration{url: "wss://other.example/public", filter: asset.USDTMarginedFutures, limit: 30, weight: topicLength, held: subscription.List{subscribedTicker(asset.USDTMarginedFutures, currency.NewBTCUSDT()), subscribedTicker(asset.USDTMarginedFutures, currency.NewPair(currency.ETH, currency.USDT))}}, owner: registration{filter: asset.USDCMarginedFutures, limit: 30, weight: topicLength, held: subscription.List{subscribedTicker(asset.USDCMarginedFutures, currency.NewPair(currency.ETH, currency.USDC))}}, sub: linearTicker()},
			{name: "a USDC-margined ticker filling an occupied connection to its setup's limit while the manager's own store holds that limit's worth", other: registration{filter: asset.USDTMarginedFutures, limit: 30, weight: topicLength}, owner: registration{filter: asset.USDCMarginedFutures, limit: 30, weight: topicLength, held: subscription.List{subscribedTicker(asset.USDCMarginedFutures, currency.NewPair(currency.ETH, currency.USDC))}}, managerHeld: subscription.List{subscribedTicker(asset.USDTMarginedFutures, currency.NewBTCUSDT()), subscribedTicker(asset.USDTMarginedFutures, currency.NewPair(currency.ETH, currency.USDT))}, sub: linearTicker()},
			{name: "a USDC-margined ticker on an empty connection within its setup's limit while the manager's own store holds that limit's worth", other: registration{filter: asset.USDTMarginedFutures, limit: 30, weight: topicLength}, owner: registration{filter: asset.USDCMarginedFutures, limit: 30, weight: topicLength}, managerHeld: subscription.List{subscribedTicker(asset.USDTMarginedFutures, currency.NewBTCUSDT()), subscribedTicker(asset.USDTMarginedFutures, currency.NewPair(currency.ETH, currency.USDT))}, sub: linearTicker()},
			{name: "a USDC-margined ticker filling an occupied connection to its setup's limit beside a USDC-margined setup on another path of its URL's host holding that limit's worth", other: registration{url: "wss://shared.example/spot", filter: asset.USDCMarginedFutures, limit: 30, weight: topicLength, held: subscription.List{subscribedTicker(asset.USDCMarginedFutures, currency.NewPair(currency.SOL, currency.USDC)), subscribedTicker(asset.USDCMarginedFutures, currency.NewPair(currency.XRP, currency.USDC))}}, owner: registration{filter: asset.USDCMarginedFutures, limit: 30, weight: topicLength, held: subscription.List{subscribedTicker(asset.USDCMarginedFutures, currency.NewPair(currency.ETH, currency.USDC))}}, sub: linearTicker()},
			{name: "a topic taking the connection past its setup's limit beside a setup with a higher limit", other: registration{filter: "broad", limit: 32, weight: topicLength}, owner: registration{filter: "narrow", limit: 12, weight: topicLength}, sub: &subscription.Subscription{Channel: "ticker", QualifiedChannel: "ticker.BTCUSDT"}, err: "current subscriptions: 0, incoming subscriptions: 14, max subscriptions per connection: 12"},
			{name: "a USDC-margined ticker taking the connection past its setup's limit beside a USDT-margined setup with a higher limit weighing each subscription as one", other: registration{filter: asset.USDTMarginedFutures, limit: 32, weight: one}, owner: registration{filter: asset.USDCMarginedFutures, limit: 12, weight: topicLength}, sub: linearTicker(), err: "current subscriptions: 0, incoming subscriptions: 15, max subscriptions per connection: 12"},
			{name: "a topic for an asset taking the connection past its setup's limit beside a setup filtered by that asset with a higher limit, weighing each subscription as one and holding another channel for its pair", other: registration{filter: asset.Spot, limit: 32, weight: one, held: subscription.List{{Channel: "trade", Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}, QualifiedChannel: "trade.BTCUSDT"}}}, owner: registration{limit: 12, weight: topicLength}, sub: spotTicker(), err: "current subscriptions: 0, incoming subscriptions: 14, max subscriptions per connection: 12"},
			{name: "a topic taking the connection past its setup's limit beside a setup whose message filter is the subscription's channel and the setup's own in lower case, with a higher limit, weighing each subscription as one and holding another subscription to the topic", other: registration{filter: "ticker", limit: 32, weight: one, held: subscription.List{{Channel: "bestBid", Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}, QualifiedChannel: "ticker.BTCUSDT"}}}, owner: registration{filter: "TICKER", limit: 12, weight: topicLength}, sub: spotTicker(), err: "current subscriptions: 0, incoming subscriptions: 14, max subscriptions per connection: 12"},
			{name: "a topic taking the connection past its setup's limit beside a setup on another path of its URL's host with a higher limit", other: registration{url: "wss://shared.example/other", limit: 32, weight: topicLength}, owner: registration{limit: 12, weight: topicLength}, sub: spotTicker(), err: "current subscriptions: 0, incoming subscriptions: 14, max subscriptions per connection: 12"},
			{name: "a topic within the setup's limit beside a setup without a message filter that has a lower limit", other: registration{limit: 12, weight: topicLength}, owner: registration{filter: "broad", limit: 32, weight: topicLength}, sub: &subscription.Subscription{Channel: "ticker", QualifiedChannel: "ticker.BTCUSDT"}},
			{name: "a topic for an asset taking the connection past its setup's limit beside a setup without a message filter weighing each subscription as one", other: registration{limit: 12, weight: one}, owner: registration{filter: asset.Spot, limit: 12, weight: topicLength}, sub: spotTicker(), err: "current subscriptions: 0, incoming subscriptions: 14, max subscriptions per connection: 12"},
			{name: "a topic for an asset taking the connection past its setup's limit beside a setup without a message filter that does not weigh", other: registration{limit: 12}, owner: registration{filter: asset.Spot, limit: 12, weight: topicLength}, sub: spotTicker(), err: "current subscriptions: 0, incoming subscriptions: 14, max subscriptions per connection: 12"},
			{name: "a USDC-margined ticker taking the connection past its setup's limit beside a USDT-margined setup that does not weigh", other: registration{filter: asset.USDTMarginedFutures, limit: 12}, owner: registration{filter: asset.USDCMarginedFutures, limit: 12, weight: topicLength}, sub: linearTicker(), err: "current subscriptions: 0, incoming subscriptions: 15, max subscriptions per connection: 12"},
			{name: "a topic taking the connection past its setup's limit beside a setup that does not weigh whose message filter is the subscription's channel and the setup's own in lower case", other: registration{filter: "ticker", limit: 12}, owner: registration{filter: "TICKER", limit: 12, weight: topicLength}, sub: spotTicker(), err: "current subscriptions: 0, incoming subscriptions: 14, max subscriptions per connection: 12"},
			{name: "a topic taking the connection past its setup's limit beside a setup filtered by its pair with a higher limit that does not weigh", other: registration{filter: currency.NewBTCUSDT(), limit: 32}, owner: registration{filter: asset.Spot, limit: 12, weight: topicLength}, sub: spotTicker(), err: "current subscriptions: 0, incoming subscriptions: 14, max subscriptions per connection: 12"},
			{name: "a topic taking the connection past its setup's limit beside a setup with the same message filter on its URL without the query with a higher limit that does not weigh", other: registration{filter: asset.Spot, limit: 32}, owner: registration{url: "wss://shared.example/public?market=spot", filter: asset.Spot, limit: 12, weight: topicLength}, sub: spotTicker(), err: "current subscriptions: 0, incoming subscriptions: 14, max subscriptions per connection: 12"},
			{name: "a topic taking the connection past its setup's limit beside a setup filtered by all assets with a higher limit that does not weigh", other: registration{filter: asset.All, limit: 32}, owner: registration{filter: asset.Spot, limit: 12, weight: topicLength}, sub: spotTicker(), err: "current subscriptions: 0, incoming subscriptions: 14, max subscriptions per connection: 12"},
			{name: "a topic taking the connection past its setup's limit beside a setup weighing each subscription as one that holds the topic the connection holds", other: registration{filter: "fast", limit: 12, weight: one, held: subscription.List{{Channel: "book", QualifiedChannel: "orderbook"}}}, owner: registration{filter: "slow", limit: 12, weight: topicLength, held: subscription.List{{Channel: "book", QualifiedChannel: "orderbook"}}}, sub: &subscription.Subscription{Channel: "trade", QualifiedChannel: "trade"}, err: "current subscriptions: 9, incoming subscriptions: 5, max subscriptions per connection: 12"},
			{name: "a subscription needing authentication taking the connection past its setup's limit beside an authenticated setup that does not weigh", other: registration{filter: "private-a", limit: 12, authenticated: true}, owner: registration{filter: "private-b", limit: 12, weight: topicLength, authenticated: true}, sub: &subscription.Subscription{Channel: "orders", Authenticated: true, QualifiedChannel: "orders.BTCUSDT"}, err: "current subscriptions: 0, incoming subscriptions: 14, max subscriptions per connection: 12"},
			{name: "a subscription taking a full connection past the limit of a setup that does not weigh beside a setup that does", other: registration{filter: "topic", limit: 12, weight: topicLength}, owner: registration{filter: "count", limit: 1, held: subscription.List{{Channel: "book", QualifiedChannel: "orderbook"}}}, sub: spotTicker(), err: "current subscriptions: 1, incoming subscriptions: 1, max subscriptions per connection: 1"},
			{name: "a second subscription on the connection of a setup without a limit beside a setup limited to one", other: registration{filter: "bounded", limit: 1}, owner: registration{filter: "unbounded", held: subscription.List{{Channel: "book", QualifiedChannel: "orderbook"}}}, sub: spotTicker()},
			{name: "a topic on a setup that does not weigh beside a setup that does", other: registration{filter: "topic", limit: 12, weight: topicLength}, owner: registration{filter: "count", limit: 12}, sub: &subscription.Subscription{Channel: "ticker", QualifiedChannel: "ticker.BTCUSDT"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				for _, order := range []struct {
					name       string
					otherFirst bool
				}{
					{name: "registered after the other setup", otherFirst: true},
					{name: "registered before the other setup"},
				} {
					t.Run(order.name, func(t *testing.T) {
						// The orders share the case's subscriptions, so they run in turn
						m := NewManager()
						set := newDefaultSetup()
						set.UseMultiConnectionManagement = true
						require.NoError(t, m.Setup(set), "Setup must not error")
						register := func(r registration) *fakeConnection {
							setup := &ConnectionSetup{
								URL:                   cmp.Or(r.url, "wss://shared.example/public"),
								MessageFilter:         r.filter,
								MaxSubscriptions:      r.limit,
								SubscriptionWeight:    r.weight,
								Connector:             func(context.Context, Connection) error { return nil },
								GenerateSubscriptions: func(context.Context) (subscription.List, error) { return nil, nil },
								Subscriber:            func(context.Context, Connection, subscription.List) error { return nil },
								Unsubscriber:          func(context.Context, Connection, subscription.List) error { return nil },
								Handler:               func(context.Context, Connection, []byte) error { return nil },
							}
							if r.authenticated {
								setup.Authenticate = func(context.Context, Connection) error { return nil }
							}
							require.NoError(t, m.SetupNewConnection(setup), "SetupNewConnection must not error")
							ws := m.connectionManager[len(m.connectionManager)-1]
							track := func(held subscription.List) *fakeConnection {
								c := &fakeConnection{subscriptions: subscription.NewStore()}
								m.trackConnection(c, ws)
								for _, s := range held {
									require.NoError(t, c.subscriptions.Add(s), "Add must not error")
									require.NoError(t, ws.subscriptions.Add(s), "Add must not error")
								}
								return c
							}
							c := track(r.held)
							if r.sibling != nil {
								track(r.sibling)
							}
							return c
						}
						if order.otherFirst {
							register(tc.other)
						}
						conn := register(tc.owner)
						if !order.otherFirst {
							register(tc.other)
						}
						if tc.managerHeld != nil {
							require.NoError(t, m.AddSubscriptions(nil, tc.managerHeld...), "AddSubscriptions must not error")
						}
						err := m.checkSubscriptions(conn, subscription.List{tc.sub})
						switch {
						case tc.errIs != nil:
							assert.ErrorIs(t, err, tc.errIs, "checkSubscriptions should refuse a repeat of a subscription the connection's setup holds")
						case tc.err == "":
							assert.NoError(t, err, "checkSubscriptions should allow a subscription within the connection's setup's limit")
						default:
							require.ErrorIs(t, err, errSubscriptionsExceedsLimit, "checkSubscriptions must refuse a subscription past the connection's setup's limit")
							assert.ErrorContains(t, err, tc.err, "checkSubscriptions should report the connection's weight and its setup's limit")
						}
					})
				}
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

	bundle := &subscription.Subscription{Channel: "bundle"}
	for _, tc := range []struct {
		name string
		subs subscription.List
		err  string
	}{
		{name: "held subscription", subs: subscription.List{bundle}},
		{name: "repeated held subscription", subs: subscription.List{bundle, bundle}},
		{name: "equal subscription with another instance", subs: subscription.List{{Channel: "bundle"}}, err: "current subscriptions: 6, incoming subscriptions: 6, max subscriptions per connection: 10"},
		{name: "held subscription and a new one", subs: subscription.List{bundle, {Channel: "trade"}}, err: "current subscriptions: 6, incoming subscriptions: 5, max subscriptions per connection: 10"},
	} {
		t.Run(tc.name+" without a topic on a weighted connection", func(t *testing.T) {
			t.Parallel()
			m, conn := newManagedSubscriptionTestManager(t)
			setup := m.connections[conn].setup
			setup.MaxSubscriptions, setup.SubscriptionWeight = 10, func(s *subscription.Subscription) int { return len(s.Channel) }
			require.NoError(t, conn.Subscriptions().Add(bundle), "Add must not error")
			err := m.checkSubscriptions(conn, tc.subs)
			if tc.err == "" {
				assert.NoError(t, err, "checkSubscriptions should not weigh a subscription the connection holds again")
				return
			}
			require.ErrorIs(t, err, errSubscriptionsExceedsLimit, "checkSubscriptions must refuse a subscription past the weighted limit")
			assert.ErrorContains(t, err, tc.err, "checkSubscriptions should report the weights held and incoming")
		})
	}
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

	t.Run("skips setups and stops on generation error", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.useMultiConnectionManagement = true
		m.features.Subscribe = true
		m.features.Unsubscribe = true
		m.setEnabled(true)
		m.setState(connectedState)
		var generated []string
		generate := func(name string, err error) func(context.Context) (subscription.List, error) {
			return func(context.Context) (subscription.List, error) {
				generated = append(generated, name)
				return nil, err
			}
		}
		m.connectionManager = []*websocket{
			{setup: &ConnectionSetup{SubscriptionsNotRequired: true, GenerateSubscriptions: generate("not required", nil)}, subscriptions: subscription.NewStore()},
			{setup: &ConnectionSetup{GenerateSubscriptions: generate("nothing", nil)}, subscriptions: subscription.NewStore()},
			{setup: &ConnectionSetup{GenerateSubscriptions: generate("failing", errDastardlyReason)}, subscriptions: subscription.NewStore()},
			{setup: &ConnectionSetup{GenerateSubscriptions: generate("after", nil)}, subscriptions: subscription.NewStore()},
		}
		require.ErrorIs(t, m.flushChannels(t.Context()), errDastardlyReason, "flushChannels must stop on a generation error that is not partial")
		assert.Equal(t, []string{"nothing", "failing"}, generated, "flushChannels should skip a setup that needs no subscriptions and stop at the generation error")
	})

	t.Run("keeps scaling errors on generation error", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		s := newDefaultSetup()
		s.UseMultiConnectionManagement = true
		require.NoError(t, m.Setup(s), "Setup must not error")
		m.setState(connectedState)
		// The first setup's connection refuses its subscription and the second, flushed after it, fails to generate its
		// subscriptions
		for _, setup := range []struct {
			name                      string
			subscribeErr, generateErr error
		}{
			{name: "scaling", subscribeErr: errDastardlyReason},
			{name: "generation", generateErr: errSubscriptionRejected},
		} {
			require.NoErrorf(t, m.SetupNewConnection(&ConnectionSetup{
				URL:       "wss://" + setup.name + ".invalid",
				Connector: func(context.Context, Connection) error { return nil },
				GenerateSubscriptions: func(context.Context) (subscription.List, error) {
					return subscription.List{{Channel: setup.name, QualifiedChannel: setup.name}}, setup.generateErr
				},
				Subscriber:   func(context.Context, Connection, subscription.List) error { return setup.subscribeErr },
				Unsubscriber: func(context.Context, Connection, subscription.List) error { return nil },
				Handler:      func(context.Context, Connection, []byte) error { return nil },
			}), "SetupNewConnection must not error for %s", setup.name)
		}
		m.trackConnection(&fakeConnection{subscriptions: subscription.NewStore()}, m.connectionManager[0])
		err := m.flushChannels(t.Context())
		require.ErrorIs(t, err, errSubscriptionRejected, "flushChannels must report the generation error")
		assert.ErrorIs(t, err, errDastardlyReason, "flushChannels should keep the scaling error of a connection flushed before the generation error")
	})

	t.Run("returns shutdown error", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.setEnabled(true)
		m.setState(connectedState)
		conn := &fakeConnection{subscriptions: subscription.NewStore()}
		m.Conn = conn
		require.ErrorIs(t, m.flushChannels(t.Context()), common.ErrTypeAssertFailure, "flushChannels must return the error shutting down to reconnect")
		assert.True(t, conn.shutdownCalled, "flushChannels should shut the connection down when the exchange cannot subscribe and unsubscribe")
	})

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
}

// fakeConnection is a minimal Connection implementation used in cleanup tests.
type fakeConnection struct {
	Connection
	subscriptions     *subscription.Store
	subscriptionsHook func()
	shutdownCalled    bool
	shutdownErr       error
}

func (f *fakeConnection) Shutdown() error {
	f.shutdownCalled = true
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
	// heldTopics returns the sorted topics each of ws's connections holds
	heldTopics := func(m *Manager, ws *websocket) [][]string {
		conns := m.snapshotManagedConnections(ws)
		held := make([][]string, 0, len(conns))
		for _, conn := range conns {
			subs := conn.Subscriptions().List()
			topics := make([]string, 0, len(subs))
			for _, s := range subs {
				topics = append(topics, s.QualifiedChannel)
			}
			slices.Sort(topics)
			held = append(held, topics)
		}
		return held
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

	t.Run("Scale Up weighs the topics of a weighted setup", func(t *testing.T) {
		t.Parallel()
		m, ws := setup(t, true)
		ws.setup.MaxSubscriptions = 10
		ws.setup.SubscriptionWeight = topicLength

		subs := topicSubscriptions("aaaa", "bbbbb", "ccc")
		require.NoError(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, subs), "scaleConnectionsToSubscriptions must not error")
		assert.Equal(t, [][]string{{"aaaa", "bbbbb"}, {"ccc"}}, heldTopics(m, ws), "new connections should be batched by the weight of their topics")

		// Dropping the first topic leaves room on the first connection for an alias of the topic the second holds
		alias := &subscription.Subscription{Channel: "alias", QualifiedChannel: "ccc"}
		require.NoError(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, subscription.List{subs[1], subs[2], alias}), "scaleConnectionsToSubscriptions must not error")
		assert.Equal(t, [][]string{{"bbbbb"}, {"ccc", "ccc"}}, heldTopics(m, ws), "a subscription sharing a topic should join the connection holding it")

		heavy := &subscription.Subscription{Channel: "heavy", QualifiedChannel: strings.Repeat("x", 11)}
		err := m.scaleConnectionsToSubscriptions(t.Context(), ws, subscription.List{subs[1], subs[2], alias, heavy})
		require.ErrorIs(t, err, errSubscriptionsExceedsLimit, "scaleConnectionsToSubscriptions must report a subscription too heavy for a connection")
		assert.Equal(t, [][]string{{"bbbbb"}, {"ccc", "ccc"}}, heldTopics(m, ws), "a subscription too heavy for a connection should be left out")
	})

	t.Run("Scale Up keeps aliases with a full connection beyond an emptied one", func(t *testing.T) {
		t.Parallel()
		m, ws := setup(t, true)
		ws.setup.MaxSubscriptions = 10
		ws.setup.SubscriptionWeight = topicLength

		subs := topicSubscriptions("a", "bbbbbbbbb", "cccccccccc", "dddd", "eeeeee")
		require.NoError(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, subs), "scaleConnectionsToSubscriptions must not error")
		require.Equal(t, [][]string{{"a", "bbbbbbbbb"}, {"cccccccccc"}, {"dddd", "eeeeee"}}, heldTopics(m, ws), "the last connection must start full")

		next := slices.Concat(subscription.List{subs[0], subs[3], subs[4]}, topicSubscriptions("dddd", "dddd", "eeeeee"))
		require.NoError(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, next), "scaleConnectionsToSubscriptions must not error")
		assert.Equal(t, [][]string{{"a"}, {"dddd", "dddd", "dddd", "eeeeee", "eeeeee"}}, heldTopics(m, ws), "subscriptions sharing a full connection's topics should join it")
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

	t.Run("Global Unsubscribe Fallback Remove Error", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.useMultiConnectionManagement = true
		m.connections = make(map[Connection]*websocket)
		held := &subscription.Subscription{Channel: "A"}
		orphan := &subscription.Subscription{Channel: "B"} // Stored for the setup but on no connection
		conn := &fakeConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, conn.subscriptions.Add(held))
		ws := &websocket{subscriptions: subscription.NewStore(), connections: []Connection{conn}}
		ws.setup = &ConnectionSetup{
			// An unsubscriber that also drops a subscription it was not given leaves the fallback nothing to remove
			Unsubscriber: func(_ context.Context, c Connection, subs subscription.List) error {
				return common.AppendError(m.RemoveSubscriptions(c, subs...), ws.subscriptions.Remove(orphan))
			},
		}
		require.NoError(t, ws.subscriptions.Add(held))
		require.NoError(t, ws.subscriptions.Add(orphan))
		m.connections[conn] = ws
		err := m.scaleConnectionsToSubscriptions(t.Context(), ws, nil)
		require.ErrorIs(t, err, subscription.ErrNotFound, "scaleConnectionsToSubscriptions must return the fallback's failure to remove a subscription")
	})

	t.Run("Unsubscriber Leaving The Subscription Stored", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.useMultiConnectionManagement = true
		m.connections = make(map[Connection]*websocket)
		held := &subscription.Subscription{Channel: "A"}
		conn := &fakeConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, conn.subscriptions.Add(held))
		ws := &websocket{
			setup:         &ConnectionSetup{Unsubscriber: func(context.Context, Connection, subscription.List) error { return nil }},
			subscriptions: subscription.NewStore(),
			connections:   []Connection{conn},
		}
		require.NoError(t, ws.subscriptions.Add(held))
		m.connections[conn] = ws
		err := m.scaleConnectionsToSubscriptions(t.Context(), ws, nil)
		require.ErrorIs(t, err, ErrSubscriptionsNotRemoved, "scaleConnectionsToSubscriptions must report a subscription its unsubscriber left stored")
	})

	// trackingSetup returns a websocket with one full connection, whose TrackOnExistingConnection answers its second
	// call with second, and whose Connector refuses to dial
	trackingSetup := func(t *testing.T, second func(Connection, subscription.List) (subscription.List, subscription.List, error)) (*Manager, *websocket, *subscription.Subscription) {
		t.Helper()
		m := NewManager()
		m.MaxSubscriptionsPerConnection = 1
		m.connections = make(map[Connection]*websocket)
		existing := &subscription.Subscription{Channel: "A"}
		conn := &fakeConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, conn.subscriptions.Add(existing))
		var calls int
		ws := &websocket{
			setup: &ConnectionSetup{
				Connector: func(context.Context, Connection) error { return errDastardlyReason },
				TrackOnExistingConnection: func(_ context.Context, c Connection, subs subscription.List) (subscription.List, subscription.List, error) {
					calls++
					if calls == 1 {
						return subs, nil, nil
					}
					return second(c, subs)
				},
			},
			subscriptions: subscription.NewStore(),
			connections:   []Connection{conn},
		}
		require.NoError(t, ws.subscriptions.Add(existing))
		m.connections[conn] = ws
		return m, ws, existing
	}

	t.Run("Track On Existing Connection Error", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.connections = make(map[Connection]*websocket)
		conn := &fakeConnection{subscriptions: subscription.NewStore()}
		ws := &websocket{
			setup: &ConnectionSetup{
				TrackOnExistingConnection: func(context.Context, Connection, subscription.List) (subscription.List, subscription.List, error) {
					return nil, nil, errDastardlyReason
				},
			},
			subscriptions: subscription.NewStore(),
			connections:   []Connection{conn},
		}
		m.connections[conn] = ws
		err := m.scaleConnectionsToSubscriptions(t.Context(), ws, subscription.List{{Channel: "A"}})
		require.ErrorIs(t, err, errDastardlyReason, "scaleConnectionsToSubscriptions must return the tracking error")
	})

	t.Run("Track On Existing Connection Error For A New Batch", func(t *testing.T) {
		t.Parallel()
		m, ws, existing := trackingSetup(t, func(Connection, subscription.List) (subscription.List, subscription.List, error) {
			return nil, nil, errSubscriptionRejected
		})
		err := m.scaleConnectionsToSubscriptions(t.Context(), ws, subscription.List{existing, {Channel: "B"}})
		require.ErrorIs(t, err, errSubscriptionRejected, "scaleConnectionsToSubscriptions must return the tracking error for a batch needing a new connection")
		assert.Len(t, ws.connections, 1, "scaleConnectionsToSubscriptions should not connect after the tracking error")
	})

	t.Run("New Batch Tracked On Existing Connection", func(t *testing.T) {
		t.Parallel()
		m, ws, existing := trackingSetup(t, func(_ Connection, subs subscription.List) (subscription.List, subscription.List, error) {
			return nil, subs, nil
		})
		logical := &subscription.Subscription{Channel: "B"}
		require.NoError(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, subscription.List{existing, logical}), "scaleConnectionsToSubscriptions must not connect for a batch tracked on an existing connection")
		assert.Len(t, ws.connections, 1, "scaleConnectionsToSubscriptions should not add a connection for a tracked batch")
		assert.Same(t, logical, ws.subscriptions.Get(logical), "scaleConnectionsToSubscriptions should store the tracked subscription")
	})

	t.Run("Subscriber Storing Nothing On An Existing Connection", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.connections = make(map[Connection]*websocket)
		conn := &fakeConnection{subscriptions: subscription.NewStore()}
		ws := &websocket{
			setup: &ConnectionSetup{
				Subscriber: func(context.Context, Connection, subscription.List) error { return nil },
			},
			subscriptions: subscription.NewStore(),
			connections:   []Connection{conn},
		}
		m.connections[conn] = ws
		err := m.scaleConnectionsToSubscriptions(t.Context(), ws, subscription.List{{Channel: "A"}})
		require.ErrorIs(t, err, ErrSubscriptionsNotAdded, "scaleConnectionsToSubscriptions must report a subscription its subscriber did not store")
	})

	// A connection refusing a subscription, wherever it falls, does not stop those after it, which other connections take.
	// A connection left with nothing takes the next batch, so that refusals leave at most one connection empty
	for _, tc := range []struct {
		name    string
		refused []int
		loads   []int
	}{
		{name: "On An Existing Connection", refused: []int{0}, loads: []int{1, 2, 2, 2}},
		{name: "On A New Connection", refused: []int{1}, loads: []int{2, 1, 2, 2}},
		{name: "On Every Connection", refused: []int{0, 1, 2, 3, 4, 5, 6}, loads: []int{1, 0}},
	} {
		t.Run("Refused Subscription "+tc.name, func(t *testing.T) {
			t.Parallel()
			m, ws := setup(t, true)
			held := &subscription.Subscription{Channel: "held"}
			require.NoError(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, subscription.List{held}), "scaleConnectionsToSubscriptions must not error")
			incoming := make(subscription.List, 7)
			refused := make(subscription.List, 0, len(tc.refused))
			for i := range incoming {
				incoming[i] = &subscription.Subscription{Channel: fmt.Sprint("incoming-", i)}
				if slices.Contains(tc.refused, i) {
					refused = append(refused, incoming[i])
				}
			}
			ws.setup.Subscriber = func(_ context.Context, c Connection, subs subscription.List) error {
				var errs error
				for _, s := range subs {
					if slices.Contains(refused, s) {
						errs = common.AppendError(errs, fmt.Errorf("%w: %s", errSubscriptionRejected, s.Channel))
						continue
					}
					errs = common.AppendError(errs, m.AddSuccessfulSubscriptions(c, s))
				}
				return errs
			}
			for range 2 { // A flush while the subscription is still refused changes nothing
				err := m.scaleConnectionsToSubscriptions(t.Context(), ws, append(subscription.List{held}, incoming...))
				require.ErrorIs(t, err, errSubscriptionRejected, "scaleConnectionsToSubscriptions must report the refused subscription")
				for _, s := range incoming {
					if slices.Contains(refused, s) {
						assert.Nilf(t, ws.subscriptions.Get(s), "refused %s should not be stored", s.Channel)
						assert.ErrorContainsf(t, err, s.Channel, "scaleConnectionsToSubscriptions should report refused %s", s.Channel)
					} else {
						assert.Samef(t, s, ws.subscriptions.Get(s), "%s should be subscribed despite the refused subscription", s.Channel)
					}
				}
				conns := m.snapshotManagedConnections(ws)
				loads := make([]int, 0, len(conns))
				for _, conn := range conns {
					loads = append(loads, conn.Subscriptions().Len())
				}
				assert.Equal(t, tc.loads, loads, "each connection should hold the subscriptions it took")
			}
		})
	}

	t.Run("Refused Subscription On A Weighted Setup", func(t *testing.T) {
		t.Parallel()
		m, ws := setup(t, true)
		ws.setup.MaxSubscriptions = 10
		ws.setup.SubscriptionWeight = topicLength
		subs := topicSubscriptions(strings.Repeat("r", 10), strings.Repeat("a", 10), strings.Repeat("b", 10))
		ws.setup.Subscriber = func(_ context.Context, c Connection, l subscription.List) error {
			var errs error
			for _, s := range l {
				if s == subs[0] {
					errs = common.AppendError(errs, fmt.Errorf("%w: %s", errSubscriptionRejected, s.Channel))
					continue
				}
				errs = common.AppendError(errs, m.AddSuccessfulSubscriptions(c, s))
			}
			return errs
		}
		err := m.scaleConnectionsToSubscriptions(t.Context(), ws, subs)
		require.ErrorIs(t, err, errSubscriptionRejected, "scaleConnectionsToSubscriptions must report the refused subscription")
		assert.Nil(t, ws.subscriptions.Get(subs[0]), "the refused subscription should not be stored")
		assert.Equal(t, [][]string{{strings.Repeat("a", 10)}, {strings.Repeat("b", 10)}}, heldTopics(m, ws), "the connection a refused batch left empty should take the next batch")
	})

	// A flush whose context ends sends nothing more, to an existing connection or a new one
	for _, tc := range []struct {
		name string
		held int
		kept []int
	}{
		{name: "With Room On Two Existing Connections", held: 4, kept: []int{0, 2}},
		{name: "With Only New Connections", held: 2, kept: []int{0, 1}},
	} {
		t.Run("Context Ending During A Subscribe "+tc.name, func(t *testing.T) {
			t.Parallel()
			m, ws := setup(t, true)
			held := make(subscription.List, tc.held)
			for i := range held {
				held[i] = &subscription.Subscription{Channel: fmt.Sprint("held-", i)}
			}
			require.NoError(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, held), "scaleConnectionsToSubscriptions must not error")
			kept := make(subscription.List, 0, len(tc.kept))
			for _, i := range tc.kept {
				kept = append(kept, held[i])
			}
			require.NoError(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, kept), "scaleConnectionsToSubscriptions must not error")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var subscribes, tracks int
			ws.setup.Subscriber = func(context.Context, Connection, subscription.List) error {
				subscribes++
				cancel()
				return errSubscriptionRejected
			}
			// Tracking can send requests of its own, so it stops with the context too
			ws.setup.TrackOnExistingConnection = func(_ context.Context, _ Connection, subs subscription.List) (subscription.List, subscription.List, error) {
				tracks++
				return subs, nil, nil
			}
			incoming := append(slices.Clone(kept), &subscription.Subscription{Channel: "A"}, &subscription.Subscription{Channel: "B"}, &subscription.Subscription{Channel: "C"}, &subscription.Subscription{Channel: "D"})
			err := m.scaleConnectionsToSubscriptions(ctx, ws, incoming)
			require.ErrorIs(t, err, errSubscriptionRejected, "scaleConnectionsToSubscriptions must report the subscribe that failed")
			require.ErrorIs(t, err, context.Canceled, "scaleConnectionsToSubscriptions must report the context ending")
			assert.Equal(t, 1, subscribes, "scaleConnectionsToSubscriptions should send nothing after the context ends")
			assert.Equal(t, 2, tracks, "scaleConnectionsToSubscriptions should track nothing after the context ends")
		})
	}

	for _, tc := range []struct {
		name    string
		tracked bool
	}{
		{name: "With A Batch Left To Send"},
		{name: "Which Took The Last Batch", tracked: true},
	} {
		t.Run("Context Ending During Tracking "+tc.name, func(t *testing.T) {
			t.Parallel()
			m, ws := setup(t, true)
			var subscribes int
			ws.setup.Subscriber = func(context.Context, Connection, subscription.List) error {
				subscribes++
				return errSubscriptionRejected
			}
			a := &subscription.Subscription{Channel: "A"}
			require.ErrorIs(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, subscription.List{a}), errSubscriptionRejected, "scaleConnectionsToSubscriptions must leave a connection empty")
			require.Len(t, m.snapshotManagedConnections(ws), 1, "scaleConnectionsToSubscriptions must leave one connection")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var tracks int
			ws.setup.TrackOnExistingConnection = func(_ context.Context, _ Connection, subs subscription.List) (subscription.List, subscription.List, error) {
				tracks++
				if tracks != 2 {
					return subs, nil, nil
				}
				cancel()
				if tc.tracked {
					return nil, subs, nil
				}
				return subs, nil, nil
			}
			subscribes = 0
			err := m.scaleConnectionsToSubscriptions(ctx, ws, subscription.List{a, {Channel: "B"}, {Channel: "C"}, {Channel: "D"}})
			require.ErrorIs(t, err, errSubscriptionRejected, "scaleConnectionsToSubscriptions must report the subscribe that failed")
			require.ErrorIs(t, err, context.Canceled, "scaleConnectionsToSubscriptions must report the context ending")
			assert.Equal(t, 1, subscribes, "scaleConnectionsToSubscriptions should send nothing after the context ends")
		})
	}

	t.Run("Connection Failure After A Refused Subscription", func(t *testing.T) {
		t.Parallel()
		m, ws := setup(t, true)
		connect := ws.setup.Connector
		var dials int
		ws.setup.Connector = func(ctx context.Context, c Connection) error {
			dials++
			if dials > 1 {
				return errDastardlyReason
			}
			return connect(ctx, c)
		}
		refused := &subscription.Subscription{Channel: "refused"}
		ws.setup.Subscriber = func(_ context.Context, c Connection, subs subscription.List) error {
			var errs error
			for _, s := range subs {
				if s == refused {
					errs = common.AppendError(errs, errSubscriptionRejected)
					continue
				}
				errs = common.AppendError(errs, m.AddSuccessfulSubscriptions(c, s))
			}
			return errs
		}
		err := m.scaleConnectionsToSubscriptions(t.Context(), ws, subscription.List{refused, {Channel: "A"}, {Channel: "B"}, {Channel: "C"}})
		require.ErrorIs(t, err, errSubscriptionRejected, "scaleConnectionsToSubscriptions must keep the earlier refusal")
		require.ErrorIs(t, err, errDastardlyReason, "scaleConnectionsToSubscriptions must report the connection failure")
		assert.Equal(t, 2, dials, "scaleConnectionsToSubscriptions should not dial again after a connection failure")
	})

	t.Run("Tracking Failure After A Refused Subscription", func(t *testing.T) {
		t.Parallel()
		m, ws := setup(t, true)
		held := &subscription.Subscription{Channel: "held"}
		require.NoError(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, subscription.List{held}), "scaleConnectionsToSubscriptions must not error")
		var tracks int
		ws.setup.TrackOnExistingConnection = func(_ context.Context, _ Connection, subs subscription.List) (subscription.List, subscription.List, error) {
			tracks++
			if tracks > 1 {
				return nil, nil, errDastardlyReason
			}
			return subs, nil, nil
		}
		ws.setup.Subscriber = func(context.Context, Connection, subscription.List) error {
			return errSubscriptionRejected
		}
		err := m.scaleConnectionsToSubscriptions(t.Context(), ws, subscription.List{held, {Channel: "A"}, {Channel: "B"}, {Channel: "C"}})
		require.ErrorIs(t, err, errSubscriptionRejected, "scaleConnectionsToSubscriptions must keep the earlier refusal")
		require.ErrorIs(t, err, errDastardlyReason, "scaleConnectionsToSubscriptions must report the tracking failure")
		assert.Len(t, m.snapshotManagedConnections(ws), 1, "scaleConnectionsToSubscriptions should open no connection after a tracking failure")
	})

	t.Run("Connection Failure Stops Later Connections", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.MaxSubscriptionsPerConnection = 1
		var dials int
		ws := &websocket{
			setup: &ConnectionSetup{
				Connector: func(context.Context, Connection) error {
					dials++
					return errDastardlyReason
				},
			},
			subscriptions: subscription.NewStore(),
		}
		err := m.scaleConnectionsToSubscriptions(t.Context(), ws, subscription.List{{Channel: "A"}, {Channel: "B"}, {Channel: "C"}})
		require.ErrorIs(t, err, common.ErrFatal, "scaleConnectionsToSubscriptions must return a connection failure as fatal")
		require.ErrorIs(t, err, errDastardlyReason, "scaleConnectionsToSubscriptions must keep the connection failure's cause")
		assert.Equal(t, 1, dials, "scaleConnectionsToSubscriptions should not dial again after a connection failure")
	})

	t.Run("Stale Connection Shutdown Error", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.connections = make(map[Connection]*websocket)
		conn := &fakeConnection{subscriptions: subscription.NewStore(), shutdownErr: errDastardlyReason}
		ws := &websocket{setup: &ConnectionSetup{}, subscriptions: subscription.NewStore(), connections: []Connection{conn}}
		m.connections[conn] = ws
		require.NoError(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, nil), "scaleConnectionsToSubscriptions must not fail because a stale connection fails to shut down")
		assert.True(t, conn.shutdownCalled, "scaleConnectionsToSubscriptions should shut the stale connection down")
		assert.Empty(t, ws.connections, "scaleConnectionsToSubscriptions should drop the stale connection")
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

	managed, conn := newManagedSubscriptionTestManager(t)
	dropped := &subscription.Subscription{Channel: "dropped"}
	require.NoError(t, managed.SubscribeToChannels(t.Context(), conn, subscription.List{dropped}), "SubscribeToChannels must not error")
	managed.connections[conn].setup.Unsubscriber = func(_ context.Context, c Connection, subs subscription.List) error {
		return common.AppendError(managed.RemoveSubscriptions(c, subs...), c.Subscriptions().Remove(subs[0]))
	}
	_, err = managed.unsubscribeFromConnection(t.Context(), conn, subscription.List{dropped})
	require.ErrorIs(t, err, subscription.ErrNotFound, "unsubscribeFromConnection must report a connection record the unsubscriber already dropped")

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

	t.Run("weighted connection subscription limit", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.useMultiConnectionManagement = true
		var subscribed []subscription.List
		ws := &websocket{
			setup: &ConnectionSetup{
				MaxSubscriptions:   10,
				SubscriptionWeight: topicLength,
				Subscriber: func(_ context.Context, _ Connection, s subscription.List) error {
					subscribed = append(subscribed, s)
					return nil
				},
			},
			subscriptions: subscription.NewStore(),
		}
		store := subscription.NewStore()
		require.NoError(t, store.Add(&subscription.Subscription{Channel: "held", QualifiedChannel: "aaaa"}), "Add must not error")
		conn := &fakeConnection{subscriptions: store}
		m.trackConnection(conn, ws)
		other := &fakeConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, other.subscriptions.Add(&subscription.Subscription{Channel: "held elsewhere", QualifiedChannel: "zz"}), "Add must not error")
		m.trackConnection(other, ws)

		// The connection holds 4 of its 10: the alias shares that topic, the third topic is another connection's and the
		// fourth would take it past its limit, which the fifth fills
		subs := append(subscription.List{{Channel: "alias", QualifiedChannel: "aaaa"}}, topicSubscriptions("bbbb", "zz", "ccc", "dd")...)
		remaining, err := m.subscribeToConnection(t.Context(), conn, subs)
		require.NoError(t, err, "subscribeToConnection must not error within the weighted limit")
		assert.Equal(t, subs[2:4], remaining, "should return a topic another connection holds and one past the weighted limit")
		assert.Equal(t, []subscription.List{{subs[0], subs[1], subs[4]}}, subscribed, "should send the subscriptions sharing a held topic or fitting the weighted limit")
		assert.Equal(t, 4, store.Len(), "store should record the subscriptions sent")

		sharing := &subscription.Subscription{Channel: "alias too", QualifiedChannel: "aaaa"}
		remaining, err = m.subscribeToConnection(t.Context(), conn, subscription.List{subs[3], sharing})
		require.NoError(t, err, "subscribeToConnection must not error on a full connection")
		assert.Equal(t, subs[3:4], remaining, "should return a topic past the weighted limit of a full connection")
		require.Len(t, subscribed, 2, "must call the subscriber for a topic a full connection holds")
		assert.Equal(t, subscription.List{sharing}, subscribed[1], "should send a subscription sharing a topic a full connection holds")

		remaining, err = m.subscribeToConnection(t.Context(), conn, subs[3:4])
		require.NoError(t, err, "subscribeToConnection must not error on a full connection")
		assert.Equal(t, subs[3:4], remaining, "should return every subscription when nothing fits the weighted limit")
		assert.Len(t, subscribed, 2, "should not call the subscriber when nothing fits the weighted limit")
	})

	t.Run("weighted connection subscription too heavy for any connection", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.useMultiConnectionManagement = true
		var subscribed []subscription.List
		ws := &websocket{
			setup: &ConnectionSetup{
				MaxSubscriptions:   10,
				SubscriptionWeight: topicLength,
				Subscriber: func(_ context.Context, _ Connection, s subscription.List) error {
					subscribed = append(subscribed, s)
					return nil
				},
			},
			subscriptions: subscription.NewStore(),
		}
		conn := &fakeConnection{subscriptions: subscription.NewStore()}
		m.trackConnection(conn, ws)

		subs := topicSubscriptions("ee", strings.Repeat("x", 11), "f")
		remaining, err := m.subscribeToConnection(t.Context(), conn, subs)
		require.NoError(t, err, "subscribeToConnection must not error on a subscription too heavy for any connection")
		assert.Equal(t, subs[1:2], remaining, "should return a subscription too heavy for any connection")
		assert.Equal(t, []subscription.List{{subs[0], subs[2]}}, subscribed, "should send the subscriptions either side of one too heavy for any connection")
		assert.Equal(t, 2, conn.subscriptions.Len(), "store should record the subscriptions sent")
	})

	t.Run("weighted connection filled by a subscription still resubscribing", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.useMultiConnectionManagement = true
		var subscribed []subscription.List
		ws := &websocket{
			setup: &ConnectionSetup{
				MaxSubscriptions:   10,
				SubscriptionWeight: topicLength,
				Subscriber: func(_ context.Context, _ Connection, s subscription.List) error {
					subscribed = append(subscribed, s)
					return nil
				},
			},
			subscriptions: subscription.NewStore(),
		}
		resubscribing := &subscription.Subscription{Channel: "resubscribing", QualifiedChannel: "aaaaaa"}
		require.NoError(t, resubscribing.SetState(subscription.ResubscribingState), "SetState must not error")
		conn := &fakeConnection{subscriptions: subscription.NewStore()}
		for _, s := range []*subscription.Subscription{resubscribing, {Channel: "held", QualifiedChannel: "bbbb"}} {
			require.NoError(t, conn.subscriptions.Add(s), "Add must not error")
		}
		m.trackConnection(conn, ws)

		subs := topicSubscriptions("cc")
		remaining, err := m.subscribeToConnection(t.Context(), conn, subs)
		require.NoError(t, err, "subscribeToConnection must not error on a full connection")
		assert.Equal(t, subs, remaining, "should return a topic past the weighted limit of a connection a resubscribing subscription helps fill")
		assert.Empty(t, subscribed, "should not call the subscriber when nothing fits the weighted limit")
	})

	t.Run("weighted connection beside another weighted setup", func(t *testing.T) {
		t.Parallel()
		subscribed := func(subs ...*subscription.Subscription) subscription.List {
			for _, s := range subs {
				require.NoError(t, s.SetState(subscription.SubscribedState), "SetState must not error")
			}
			return subs
		}
		linear := func(channel string, a asset.Item, pair currency.Pair) *subscription.Subscription {
			topic := "tickers."
			if channel == "orderbook" {
				topic = "orderbook.1."
			}
			return &subscription.Subscription{Channel: channel, Enabled: true, Asset: a, Pairs: currency.Pairs{pair}, QualifiedChannel: topic + pair.Base.Upper().String() + pair.Quote.Upper().String()}
		}
		usdt, usdc := asset.USDTMarginedFutures, asset.USDCMarginedFutures
		ethUSDT, btcUSDC, ethUSDC, solUSDC := currency.NewPair(currency.ETH, currency.USDT), currency.NewPair(currency.BTC, currency.USDC), currency.NewPair(currency.ETH, currency.USDC), currency.NewPair(currency.SOL, currency.USDC)
		byTicker := weightsByChannel(map[string]int{"ticker": 1})
		for _, tc := range []struct {
			name                                     string
			limit, otherLimit                        int
			weight                                   func(*subscription.Subscription) int
			otherURL                                 string
			otherFilter                              asset.Item
			otherFirst, full                         bool
			other, otherSibling, held, sibling, subs subscription.List
			managerHeld                              subscription.List
		}{
			{name: "a ticker filling an occupied connection beside a setup on its URL holding its limit's worth, registered after it", limit: 30, otherFirst: true, other: subscribed(linear("ticker", usdt, currency.NewBTCUSDT()), linear("ticker", usdt, ethUSDT)), held: subscribed(linear("ticker", usdc, ethUSDC)), sibling: subscribed(linear("ticker", usdc, solUSDC)), subs: subscription.List{linear("ticker", usdc, btcUSDC)}},
			{name: "a ticker filling an occupied connection beside a setup on its URL holding its limit's worth, registered before it", limit: 30, other: subscribed(linear("ticker", usdt, currency.NewBTCUSDT()), linear("ticker", usdt, ethUSDT)), held: subscribed(linear("ticker", usdc, ethUSDC)), sibling: subscribed(linear("ticker", usdc, solUSDC)), subs: subscription.List{linear("ticker", usdc, btcUSDC)}},
			{name: "a ticker on an empty connection of a setup holding nothing else beside a setup on its URL holding its limit's worth, registered after it", limit: 30, otherFirst: true, other: subscribed(linear("ticker", usdt, currency.NewBTCUSDT()), linear("ticker", usdt, ethUSDT)), subs: subscription.List{linear("ticker", usdc, btcUSDC)}},
			{name: "a ticker on an empty connection of a setup holding nothing else beside a setup on its URL holding its limit's worth, registered before it", limit: 30, other: subscribed(linear("ticker", usdt, currency.NewBTCUSDT()), linear("ticker", usdt, ethUSDT)), subs: subscription.List{linear("ticker", usdc, btcUSDC)}},
			{name: "an order book filling an empty connection beside a setup on its URL with room left holding a ticker, registered after it", limit: 19, otherFirst: true, other: subscribed(linear("ticker", usdt, currency.NewBTCUSDT())), sibling: subscribed(linear("ticker", usdc, solUSDC)), subs: subscription.List{linear("orderbook", usdc, btcUSDC)}},
			{name: "an order book filling an empty connection beside a setup on its URL with room left holding a ticker, registered before it", limit: 19, other: subscribed(linear("ticker", usdt, currency.NewBTCUSDT())), sibling: subscribed(linear("ticker", usdc, solUSDC)), subs: subscription.List{linear("orderbook", usdc, btcUSDC)}},
			{name: "a ticker filling an occupied connection beside a setup on its URL holding a ticker on each of two connections, registered after it", limit: 30, otherFirst: true, other: subscribed(linear("ticker", usdt, currency.NewBTCUSDT())), otherSibling: subscribed(linear("ticker", usdt, ethUSDT)), held: subscribed(linear("ticker", usdc, ethUSDC)), sibling: subscribed(linear("ticker", usdc, solUSDC)), subs: subscription.List{linear("ticker", usdc, btcUSDC)}},
			{name: "a ticker filling an occupied connection beside a setup on its URL holding a ticker on each of two connections, registered before it", limit: 30, other: subscribed(linear("ticker", usdt, currency.NewBTCUSDT())), otherSibling: subscribed(linear("ticker", usdt, ethUSDT)), held: subscribed(linear("ticker", usdc, ethUSDC)), sibling: subscribed(linear("ticker", usdc, solUSDC)), subs: subscription.List{linear("ticker", usdc, btcUSDC)}},
			{name: "a ticker filling an occupied connection beside a setup on another URL holding its limit's worth, registered after it", limit: 30, otherURL: "wss://other.example/public", otherFirst: true, other: subscribed(linear("ticker", usdt, currency.NewBTCUSDT()), linear("ticker", usdt, ethUSDT)), held: subscribed(linear("ticker", usdc, ethUSDC)), sibling: subscribed(linear("ticker", usdc, solUSDC)), subs: subscription.List{linear("ticker", usdc, btcUSDC)}},
			{name: "a ticker filling an occupied connection beside a setup on another URL holding its limit's worth, registered before it", limit: 30, otherURL: "wss://other.example/public", other: subscribed(linear("ticker", usdt, currency.NewBTCUSDT()), linear("ticker", usdt, ethUSDT)), held: subscribed(linear("ticker", usdc, ethUSDC)), sibling: subscribed(linear("ticker", usdc, solUSDC)), subs: subscription.List{linear("ticker", usdc, btcUSDC)}},
			{name: "a ticker filling an occupied connection beside a setup on its URL with a lower limit holding a ticker, registered after it", limit: 30, otherLimit: 29, otherFirst: true, other: subscribed(linear("ticker", usdt, currency.NewBTCUSDT())), held: subscribed(linear("ticker", usdc, ethUSDC)), sibling: subscribed(linear("ticker", usdc, solUSDC)), subs: subscription.List{linear("ticker", usdc, btcUSDC)}},
			{name: "a ticker filling an occupied connection beside a setup on its URL with a lower limit holding a ticker, registered before it", limit: 30, otherLimit: 29, other: subscribed(linear("ticker", usdt, currency.NewBTCUSDT())), held: subscribed(linear("ticker", usdc, ethUSDC)), sibling: subscribed(linear("ticker", usdc, solUSDC)), subs: subscription.List{linear("ticker", usdc, btcUSDC)}},
			{name: "a ticker filling an occupied connection of a setup weighing each ticker as one beside a setup on its URL weighing topics by length, registered after it", limit: 2, otherLimit: 30, weight: byTicker, otherFirst: true, other: subscribed(linear("ticker", usdt, currency.NewBTCUSDT())), held: subscribed(linear("ticker", usdc, ethUSDC)), sibling: subscribed(linear("ticker", usdc, solUSDC)), subs: subscription.List{linear("ticker", usdc, btcUSDC)}},
			{name: "a ticker filling an occupied connection of a setup weighing each ticker as one beside a setup on its URL weighing topics by length, registered before it", limit: 2, otherLimit: 30, weight: byTicker, other: subscribed(linear("ticker", usdt, currency.NewBTCUSDT())), held: subscribed(linear("ticker", usdc, ethUSDC)), sibling: subscribed(linear("ticker", usdc, solUSDC)), subs: subscription.List{linear("ticker", usdc, btcUSDC)}},
			{name: "a ticker filling an occupied connection while the manager's own store holds its limit's worth", limit: 30, held: subscribed(linear("ticker", usdc, ethUSDC)), sibling: subscribed(linear("ticker", usdc, solUSDC)), subs: subscription.List{linear("ticker", usdc, btcUSDC)}, managerHeld: subscribed(linear("ticker", usdt, currency.NewBTCUSDT()), linear("ticker", usdt, ethUSDT))},
			{name: "a ticker on an empty connection of a setup holding nothing else while the manager's own store holds its limit's worth", limit: 30, subs: subscription.List{linear("ticker", usdc, btcUSDC)}, managerHeld: subscribed(linear("ticker", usdt, currency.NewBTCUSDT()), linear("ticker", usdt, ethUSDT))},
			{name: "a ticker filling an occupied connection beside a setup on another path of its URL's host holding its limit's worth, registered after it", limit: 30, otherURL: "wss://shared.example/spot", otherFirst: true, other: subscribed(linear("ticker", usdt, currency.NewBTCUSDT()), linear("ticker", usdt, ethUSDT)), held: subscribed(linear("ticker", usdc, ethUSDC)), sibling: subscribed(linear("ticker", usdc, solUSDC)), subs: subscription.List{linear("ticker", usdc, btcUSDC)}},
			{name: "a ticker filling an occupied connection beside a setup on another path of its URL's host holding its limit's worth, registered before it", limit: 30, otherURL: "wss://shared.example/spot", other: subscribed(linear("ticker", usdt, currency.NewBTCUSDT()), linear("ticker", usdt, ethUSDT)), held: subscribed(linear("ticker", usdc, ethUSDC)), sibling: subscribed(linear("ticker", usdc, solUSDC)), subs: subscription.List{linear("ticker", usdc, btcUSDC)}},
			{name: "a ticker filling an occupied connection whose topic a spot setup on another path of its URL's host holds, registered after it", limit: 30, otherURL: "wss://shared.example/spot", otherFilter: asset.Spot, otherFirst: true, other: subscribed(linear("ticker", asset.Spot, btcUSDC)), held: subscribed(linear("ticker", usdc, ethUSDC)), sibling: subscribed(linear("ticker", usdc, solUSDC)), subs: subscription.List{linear("ticker", usdc, btcUSDC)}},
			{name: "a ticker filling an occupied connection whose topic a spot setup on another path of its URL's host holds, registered before it", limit: 30, otherURL: "wss://shared.example/spot", otherFilter: asset.Spot, other: subscribed(linear("ticker", asset.Spot, btcUSDC)), held: subscribed(linear("ticker", usdc, ethUSDC)), sibling: subscribed(linear("ticker", usdc, solUSDC)), subs: subscription.List{linear("ticker", usdc, btcUSDC)}},
			{name: "a ticker past the limit of a connection its setup fills beside a setup on its URL with a higher limit, registered after it", limit: 15, otherLimit: 30, otherFirst: true, held: subscribed(linear("ticker", usdc, ethUSDC)), sibling: subscribed(linear("ticker", usdc, solUSDC)), subs: subscription.List{linear("ticker", usdc, btcUSDC)}, full: true},
			{name: "a ticker past the limit of a connection its setup fills beside a setup on its URL with a higher limit, registered before it", limit: 15, otherLimit: 30, held: subscribed(linear("ticker", usdc, ethUSDC)), sibling: subscribed(linear("ticker", usdc, solUSDC)), subs: subscription.List{linear("ticker", usdc, btcUSDC)}, full: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				m := NewManager()
				m.useMultiConnectionManagement = true
				var sent []subscription.List
				newSetup := func(url string, filter asset.Item, limit int, weight func(*subscription.Subscription) int) *websocket {
					return &websocket{
						setup: &ConnectionSetup{
							URL:                url,
							MessageFilter:      filter,
							MaxSubscriptions:   limit,
							SubscriptionWeight: weight,
							Subscriber: func(_ context.Context, _ Connection, s subscription.List) error {
								sent = append(sent, s)
								return nil
							},
						},
						subscriptions: subscription.NewStore(),
					}
				}
				weight := tc.weight
				if weight == nil {
					weight = topicLength
				}
				ws, other := newSetup("wss://shared.example/public", usdc, tc.limit, weight), newSetup(cmp.Or(tc.otherURL, "wss://shared.example/public"), cmp.Or(tc.otherFilter, usdt), cmp.Or(tc.otherLimit, tc.limit), topicLength)
				m.connectionManager = []*websocket{ws, other}
				if tc.otherFirst {
					m.connectionManager = []*websocket{other, ws}
				}
				track := func(setup *websocket, subs subscription.List) *fakeConnection {
					c := &fakeConnection{subscriptions: subscription.NewStore()}
					m.trackConnection(c, setup)
					for _, s := range subs {
						require.NoError(t, c.subscriptions.Add(s), "Add must not error")
						require.NoError(t, setup.subscriptions.Add(s), "Add must not error")
					}
					return c
				}
				track(other, tc.other)
				if tc.otherSibling != nil {
					track(other, tc.otherSibling)
				}
				conn := track(ws, tc.held)
				if tc.sibling != nil {
					track(ws, tc.sibling)
				}
				if tc.managerHeld != nil {
					require.NoError(t, m.AddSubscriptions(nil, tc.managerHeld...), "AddSubscriptions must not error")
				}

				remaining, err := m.subscribeToConnection(t.Context(), conn, tc.subs)
				require.NoError(t, err, "subscribeToConnection must not error within the connection's weighted limit")
				if tc.full {
					assert.Equal(t, tc.subs, remaining, "should return subscriptions past the limit of the connection's own setup")
					assert.Empty(t, sent, "should not send subscriptions past the limit of the connection's own setup")
					assert.Equal(t, len(tc.held), conn.subscriptions.Len(), "store should record nothing past the limit of the connection's own setup")
					return
				}
				assert.Empty(t, remaining, "should return nothing when the subscriptions fit the connection's weighted limit")
				assert.Equal(t, []subscription.List{tc.subs}, sent, "should send subscriptions within the limit and by the weight of the connection's own setup, whatever its other connection and another setup hold")
				assert.Equal(t, len(tc.held)+len(tc.subs), conn.subscriptions.Len(), "store should record the subscriptions sent")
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

func TestEmptyConnection(t *testing.T) {
	t.Parallel()
	m := NewManager()
	ws := &websocket{}
	assert.Nil(t, m.emptyConnection(ws), "emptyConnection should return nothing when there are no connections")
	holding := &fakeConnection{subscriptions: subscription.NewStore()}
	require.NoError(t, holding.subscriptions.Add(&subscription.Subscription{Channel: "held"}), "Add must not error")
	m.trackConnection(holding, ws)
	assert.Nil(t, m.emptyConnection(ws), "emptyConnection should return nothing when each connection holds subscriptions")
	empty := &fakeConnection{subscriptions: subscription.NewStore()}
	m.trackConnection(empty, ws)
	assert.Same(t, empty, m.emptyConnection(ws), "emptyConnection should return the connection holding no subscriptions")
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
		assert.Empty(t, remaining, "remaining should hold only what was not attempted")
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

// topicTestKey matches a subscription with the same channel and wire topic, as an exchange keying its subscriptions by
// topic does, so a store can hold subscriptions alike in every field the default key compares
type topicTestKey struct {
	*subscription.Subscription
}

// Match returns whether eachKey has k's channel and wire topic
func (k topicTestKey) Match(eachKey subscription.MatchableKey) bool {
	s := eachKey.GetSubscription()
	return s != nil && s.Channel == k.Channel && s.QualifiedChannel == k.QualifiedChannel
}

// GetSubscription returns the subscription k keys
func (k topicTestKey) GetSubscription() *subscription.Subscription {
	return k.Subscription
}

// String returns k's channel and wire topic
func (k topicTestKey) String() string {
	return k.Channel + " " + k.QualifiedChannel
}

// repeatTestSubscriptions returns subscriptions by letter for naming one twice among others: b differs from a only in
// depth and c shares a's wire topic, so taking each once by a key ignoring depth drops one of them, and d and e, keyed
// by topic as two contracts' orderbooks can be, differ only in their topics, so taking each once by the default key
// drops one of them
func repeatTestSubscriptions() map[rune]*subscription.Subscription {
	subs := map[rune]*subscription.Subscription{
		'a': {Channel: "a", QualifiedChannel: "t", Levels: 25},
		'b': {Channel: "a", QualifiedChannel: "t", Levels: 50},
		'c': {Channel: "c", QualifiedChannel: "t"},
		'd': {Channel: "d", QualifiedChannel: "t1"},
		'e': {Channel: "d", QualifiedChannel: "t2"},
		'z': {Channel: "z"},
	}
	for _, l := range "de" {
		subs[l].SetKey(topicTestKey{subs[l]})
	}
	return subs
}

// repeatTestCauses returns which of ErrDuplicate, ErrInStateAlready, ErrNotFound, ErrSubscriptionFailure and
// errSubscriptionRejected err wraps, in that order
func repeatTestCauses(err error) []error {
	var causes []error
	for _, cause := range []error{subscription.ErrDuplicate, subscription.ErrInStateAlready, subscription.ErrNotFound, ErrSubscriptionFailure, errSubscriptionRejected} {
		if errors.Is(err, cause) {
			causes = append(causes, cause)
		}
	}
	return causes
}

// repeatTestErrorCount returns how many errors err joins, counting an error wrapping one other as that one, so an error
// wrapped for context counts as itself
func repeatTestErrorCount(err error) int {
	switch e := err.(type) {
	case nil:
		return 0
	case interface{ Unwrap() []error }:
		var count int
		for _, joined := range e.Unwrap() {
			count += repeatTestErrorCount(joined)
		}
		return count
	case interface{ Unwrap() error }:
		if wrapped := e.Unwrap(); wrapped != nil {
			return repeatTestErrorCount(wrapped)
		}
	}
	return 1
}

func TestSubscribeToChannels(t *testing.T) {
	t.Parallel()

	t.Run("UnmanagedConnection", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		require.NoError(t, m.Setup(newDefaultSetup()), "Setup must not error")
		m.Subscriber = currySimpleSub(m)
		sub := &subscription.Subscription{Channel: "unmanaged"}
		require.NoError(t, m.SubscribeToChannels(t.Context(), nil, subscription.List{sub}), "SubscribeToChannels must not error")
		assert.Same(t, sub, m.GetSubscription(sub), "SubscribeToChannels should subscribe through the global subscriber")
	})

	t.Run("ManagedConnectionRecordsSubscriptions", func(t *testing.T) {
		t.Parallel()
		m, conn := newManagedSubscriptionTestManager(t)
		subs := subscription.List{{Channel: "a"}, {Channel: "b"}}
		require.NoError(t, m.SubscribeToChannels(t.Context(), conn, subs), "SubscribeToChannels must not error")
		assert.ElementsMatch(t, subs, conn.Subscriptions().List(), "SubscribeToChannels should record the subscriptions against the connection")
		missing, err := m.unsubscribeFromConnection(t.Context(), conn, subs)
		require.NoError(t, err, "unsubscribeFromConnection must not error")
		assert.Empty(t, missing, "a flush should find every subscription made with SubscribeToChannels on the connection")
		assert.Empty(t, m.GetSubscriptions(), "a flush should unsubscribe every subscription made with SubscribeToChannels")
	})

	t.Run("ManagedConnectionRecordsWhatTheSubscriberAdded", func(t *testing.T) {
		t.Parallel()
		m, conn := newManagedSubscriptionTestManager(t)
		m.connections[conn].setup.Subscriber = partialSubscriber(m)
		subs := subscription.List{{Channel: "accepted"}, {Channel: "rejected"}}
		err := m.SubscribeToChannels(t.Context(), conn, subs)
		require.ErrorIs(t, err, errSubscriptionRejected, "SubscribeToChannels must return the subscriber's error")
		assert.Equal(t, subs[:1], conn.Subscriptions().List(), "SubscribeToChannels should record the subscription the subscriber added before failing")
	})

	t.Run("ManagedConnectionWithoutStore", func(t *testing.T) {
		t.Parallel()
		m, conn := newManagedSubscriptionTestManagerWithStore(t, nil)
		err := m.SubscribeToChannels(t.Context(), conn, subscription.List{{Channel: "a"}})
		require.ErrorIs(t, err, common.ErrNilPointer, "SubscribeToChannels must error without the manager's store")
		assert.Zero(t, conn.Subscriptions().Len(), "SubscribeToChannels should record nothing when it cannot subscribe")
	})

	t.Run("ManagedConnectionAlreadyRecorded", func(t *testing.T) {
		t.Parallel()
		m, conn := newManagedSubscriptionTestManager(t)
		sub := &subscription.Subscription{Channel: "a"}
		require.NoError(t, conn.Subscriptions().Add(sub), "Add must not error")
		err := m.SubscribeToChannels(t.Context(), conn, subscription.List{sub})
		require.ErrorIs(t, err, subscription.ErrDuplicate, "SubscribeToChannels must report a subscription the connection already records")
		assert.Same(t, sub, m.GetSubscription(sub), "SubscribeToChannels should still subscribe")
	})

	t.Run("ManagedConnectionRecordsASubscriptionNamedTwiceOnce", func(t *testing.T) {
		t.Parallel()
		for _, names := range []struct {
			name    string
			letters string
		}{
			{name: "itself next to it", letters: "aabcde"},
			{name: "itself after the others", letters: "abcdea"},
			{name: "a copy next to it", letters: "aAbcde"},
			{name: "a copy after the others", letters: "abcdeA"},
		} {
			for _, tc := range []struct {
				name      string
				subscribe func(m *Manager, c Connection, subs subscription.List) error
				err       error
				adds      []error
				keepsCopy bool
			}{
				{
					name: "a subscriber adding each as named",
					subscribe: func(m *Manager, c Connection, subs subscription.List) error {
						return m.AddSuccessfulSubscriptions(c, subs...)
					},
					err: subscription.ErrDuplicate,
				},
				{
					// A copy added in place of the subscription it copies is the one the manager holds, and so the one to record
					name: "a subscriber rejecting the first and adding the rest",
					subscribe: func(m *Manager, c Connection, subs subscription.List) error {
						return common.AppendError(m.AddSuccessfulSubscriptions(c, subs[1:]...), fmt.Errorf("%w: %s", errSubscriptionRejected, subs[0]))
					},
					err:       errSubscriptionRejected,
					keepsCopy: true,
				},
				{
					// Recording each subscription as named then fails for the repeat, which the call reports
					name: "a subscriber adding each once and accepting the call",
					subscribe: func(m *Manager, c Connection, subs subscription.List) error {
						for _, s := range subs {
							if m.subscriptionStore(c).Get(s) != nil {
								continue
							}
							if err := m.AddSuccessfulSubscriptions(c, s); err != nil {
								return err
							}
						}
						return nil
					},
					err:  subscription.ErrDuplicate,
					adds: []error{subscription.ErrDuplicate},
				},
			} {
				t.Run(names.name+" with "+tc.name, func(t *testing.T) {
					t.Parallel()
					m, conn := newManagedSubscriptionTestManager(t)
					subs := repeatTestSubscriptions()
					require.NoError(t, m.SubscribeToChannels(t.Context(), conn, subscription.List{subs['z']}), "SubscribeToChannels must not error")
					subs['A'] = subs['a'].Clone()
					named := make(subscription.List, 0, len(names.letters))
					for _, l := range names.letters {
						named = append(named, subs[l])
					}
					want := slices.Clone(named)
					var received subscription.List
					var count int
					var causes []error
					m.connections[conn].setup.Subscriber = func(_ context.Context, c Connection, l subscription.List) error {
						received = slices.Clone(l)
						err := tc.subscribe(m, c, l)
						count, causes = repeatTestErrorCount(err), repeatTestCauses(err)
						return err
					}
					err := m.SubscribeToChannels(t.Context(), conn, named)
					assert.True(t, slices.Equal(want, received), "SubscribeToChannels should give the subscriber the subscriptions as named")
					assert.ErrorIs(t, err, tc.err, "SubscribeToChannels should return the expected error")
					assert.Equal(t, append(causes, tc.adds...), repeatTestCauses(err), "SubscribeToChannels should keep the subscriber's causes and add only the expected ones")
					assert.Equal(t, count+len(tc.adds), repeatTestErrorCount(err), "SubscribeToChannels should add only the expected errors to the subscriber's")
					held := "abcdez"
					if tc.keepsCopy && slices.Contains([]rune(names.letters), 'A') {
						held = "Abcdez"
					}
					for _, l := range held {
						assert.Samef(t, subs[l], m.GetSubscription(subs[l]), "the subscriber should add %c to the manager's store", l)
						assert.Samef(t, subs[l], conn.Subscriptions().Get(subs[l]), "SubscribeToChannels should record %c in the connection's store", l)
					}
					assert.Len(t, m.GetSubscriptions(), len(held), "the subscriber should add nothing else to the manager's store")
					assert.Equal(t, len(held), conn.Subscriptions().Len(), "SubscribeToChannels should record nothing else in the connection's store")
				})
			}
		}
	})
}

func TestUnsubscribeChannels(t *testing.T) {
	t.Parallel()

	t.Run("ManagedConnectionDropsSubscriptions", func(t *testing.T) {
		t.Parallel()
		m, conn := newManagedSubscriptionTestManager(t)
		subs := subscription.List{{Channel: "a"}, {Channel: "b"}}
		require.NoError(t, m.SubscribeToChannels(t.Context(), conn, subs), "SubscribeToChannels must not error")
		require.NoError(t, m.UnsubscribeChannels(t.Context(), conn, subs[:1]), "UnsubscribeChannels must not error")
		assert.Equal(t, subs[1:], conn.Subscriptions().List(), "UnsubscribeChannels should drop the subscription from the connection's store")
		assert.Equal(t, subs[1:], m.GetSubscriptions(), "UnsubscribeChannels should unsubscribe the subscription")
	})

	t.Run("ManagedConnectionReleasesWhatTheUnsubscriberRemoved", func(t *testing.T) {
		t.Parallel()
		m, conn := newManagedSubscriptionTestManager(t)
		subs := subscription.List{{Channel: "removed"}, {Channel: "kept"}}
		require.NoError(t, m.SubscribeToChannels(t.Context(), conn, subs), "SubscribeToChannels must not error")
		m.connections[conn].setup.Unsubscriber = partialUnsubscriber(m)
		err := m.UnsubscribeChannels(t.Context(), conn, subs)
		require.ErrorIs(t, err, errSubscriptionRejected, "UnsubscribeChannels must return the unsubscriber's error")
		assert.Equal(t, subs[1:], conn.Subscriptions().List(), "UnsubscribeChannels should drop only what the unsubscriber removed from the connection's store")
	})

	t.Run("ManagedConnectionDropsASubscriptionNamedTwiceOnce", func(t *testing.T) {
		t.Parallel()
		removeEachOnce := func(m *Manager, c Connection, subs subscription.List) error {
			return m.RemoveSubscriptions(c, slices.DeleteFunc(m.subscriptionStore(c).Contained(subs), make(common.Seen[*subscription.Subscription]).CheckAndRecord)...)
		}
		for _, names := range []struct {
			name    string
			letters string
		}{
			{name: "a copy next to it", letters: "aAbcde"},
			{name: "a copy between the others", letters: "abAcde"},
			{name: "a copy after the others", letters: "abcdeA"},
			{name: "itself next to it", letters: "aabcde"},
			{name: "itself after the others", letters: "abcdea"},
		} {
			for _, tc := range []struct {
				name        string
				unsubscribe func(m *Manager, c Connection, subs subscription.List) error
				err         error
				kept        string
			}{
				{
					name: "an unsubscriber removing each as named",
					unsubscribe: func(m *Manager, c Connection, subs subscription.List) error {
						return m.RemoveSubscriptions(c, subs...)
					},
					err:  subscription.ErrNotFound,
					kept: "z",
				},
				{name: "an unsubscriber removing each once", unsubscribe: removeEachOnce, kept: "z"},
				{
					name: "an unsubscriber removing each once and rejecting the call",
					unsubscribe: func(m *Manager, c Connection, subs subscription.List) error {
						return common.AppendError(removeEachOnce(m, c, subs), errSubscriptionRejected)
					},
					err:  errSubscriptionRejected,
					kept: "z",
				},
				{
					name: "an unsubscriber removing the first twice and rejecting the rest",
					unsubscribe: func(m *Manager, c Connection, subs subscription.List) error {
						return common.AppendError(m.RemoveSubscriptions(c, subs[0], subs[0]), fmt.Errorf("%w: %s", errSubscriptionRejected, subs[1:]))
					},
					err:  errSubscriptionRejected,
					kept: "bcdez",
				},
			} {
				t.Run(names.name+" with "+tc.name, func(t *testing.T) {
					t.Parallel()
					m, conn := newManagedSubscriptionTestManager(t)
					held := repeatTestSubscriptions()
					require.NoError(t, m.SubscribeToChannels(t.Context(), conn, subscription.List{held['a'], held['b'], held['c'], held['d'], held['e'], held['z']}), "SubscribeToChannels must not error")
					held['A'] = held['a'].Clone()
					channels := make(subscription.List, 0, len(names.letters))
					for _, l := range names.letters {
						channels = append(channels, held[l])
					}
					want := slices.Clone(channels)
					var received subscription.List
					var count int
					var causes []error
					m.connections[conn].setup.Unsubscriber = func(_ context.Context, c Connection, subs subscription.List) error {
						received = slices.Clone(subs)
						err := tc.unsubscribe(m, c, subs)
						count, causes = repeatTestErrorCount(err), repeatTestCauses(err)
						return err
					}
					err := m.UnsubscribeChannels(t.Context(), conn, channels)
					assert.True(t, slices.Equal(want, received), "UnsubscribeChannels should give the unsubscriber the channels as named")
					if tc.err == nil {
						assert.NoError(t, err, "UnsubscribeChannels should not error when the unsubscriber does not")
					} else {
						assert.ErrorIs(t, err, tc.err, "UnsubscribeChannels should return the unsubscriber's error")
					}
					assert.Equal(t, causes, repeatTestCauses(err), "UnsubscribeChannels should keep the unsubscriber's causes and add none")
					assert.Equal(t, count, repeatTestErrorCount(err), "UnsubscribeChannels should add no error to the unsubscriber's")
					for _, l := range tc.kept {
						assert.Samef(t, held[l], m.GetSubscription(held[l]), "the unsubscriber should leave %c in the manager's store", l)
						assert.Samef(t, held[l], conn.Subscriptions().Get(held[l]), "UnsubscribeChannels should leave %c in the connection's store", l)
					}
					assert.Len(t, m.GetSubscriptions(), len(tc.kept), "the unsubscriber should remove the rest from the manager's store")
					assert.Equal(t, len(tc.kept), conn.Subscriptions().Len(), "UnsubscribeChannels should drop the rest from the connection's store")
				})
			}
		}
	})
}

func TestFlushChannelsFlushesEveryConnection(t *testing.T) {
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

	var mu sync.Mutex
	generated := map[string]subscription.List{
		"failing":   {{Channel: "failing-1", QualifiedChannel: "failing-1"}},
		"working":   {{Channel: "working-1", QualifiedChannel: "working-1"}},
		"rejecting": {{Channel: "rejecting-1", QualifiedChannel: "rejecting-1"}},
	}
	refusals := map[string]error{"failing": errDastardlyReason, "rejecting": errSubscriptionRejected}
	refuse := false
	for _, name := range []string{"failing", "working", "rejecting"} {
		require.NoError(t, m.SetupNewConnection(&ConnectionSetup{
			URL: "ws" + srv.URL[len("http"):] + "/" + name,
			Connector: func(ctx context.Context, conn Connection) error {
				return conn.Dial(ctx, dialer, nil, nil)
			},
			GenerateSubscriptions: func(context.Context) (subscription.List, error) {
				mu.Lock()
				defer mu.Unlock()
				return generated[name], nil
			},
			Subscriber: func(ctx context.Context, conn Connection, subs subscription.List) error {
				mu.Lock()
				refused := refuse
				mu.Unlock()
				if err := refusals[name]; refused && err != nil {
					return err
				}
				return currySimpleSubConn(m)(ctx, conn, subs)
			},
			Unsubscriber: currySimpleUnsubConn(m),
			Handler:      func(context.Context, Connection, []byte) error { return nil },
		}), "SetupNewConnection must not error for %s", name)
	}
	require.NoError(t, m.Connect(t.Context()), "Connect must not error")

	mu.Lock()
	refuse = true
	generated["failing"] = subscription.List{{Channel: "failing-2", QualifiedChannel: "failing-2"}}
	generated["working"] = subscription.List{{Channel: "working-2", QualifiedChannel: "working-2"}}
	generated["rejecting"] = subscription.List{{Channel: "rejecting-2", QualifiedChannel: "rejecting-2"}}
	mu.Unlock()
	err := m.flushChannels(t.Context())
	require.ErrorIs(t, err, errDastardlyReason, "flushChannels must report the first connection that failed")
	require.ErrorIs(t, err, errSubscriptionRejected, "flushChannels must report every connection that failed")

	require.Len(t, m.connectionManager, 3, "must have every connection setup")
	working := m.connectionManager[1]
	require.Equal(t, "working", working.setup.URL[len(working.setup.URL)-len("working"):], "the second setup must be the working one")
	channels := make([]string, 0, working.subscriptions.Len())
	for _, s := range working.subscriptions.List() {
		channels = append(channels, s.Channel)
	}
	assert.Equal(t, []string{"working-2"}, channels, "flushChannels should flush the connections after one that fails")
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
		sub, other := &subscription.Subscription{Channel: "book"}, &subscription.Subscription{Channel: "trades"}
		for _, s := range (subscription.List{sub, other}) {
			require.NoError(t, m.AddSuccessfulSubscriptions(conn, s), "manager must hold the channel")
			require.NoError(t, conn.Subscriptions().Add(s), "connection must hold the channel")
		}
		ws.setup.Unsubscriber = func(_ context.Context, c Connection, subs subscription.List) error {
			require.NoError(t, m.RemoveSubscriptions(c, subs...), "manager must confirm the unsubscribe")
			require.NoError(t, c.Subscriptions().Remove(sub), "connection must release the channel before the callback returns")
			return nil
		}

		err := m.unsubscribeAndRelease(t.Context(), conn, conn.Subscriptions(), subscription.List{sub, other})
		assert.ErrorIs(t, err, subscription.ErrNotFound, "release should report that the channel is already gone")
		assert.Zero(t, ws.subscriptions.Len(), "manager should keep both channels removed")
		assert.Nil(t, conn.Subscriptions().Get(sub), "connection should keep the channel removed")
		assert.Nil(t, conn.Subscriptions().Get(other), "connection should release the other channel all the same")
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
