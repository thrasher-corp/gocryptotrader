package websocket

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
)

func TestSubscribe(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                  string
		private, login, retry bool
		err                   error
	}{
		{name: "signed subscription refused", private: true, err: request.ErrAuthRequestFailed, retry: true},
		{name: "invalid subscription", private: true, err: subscription.ErrDuplicate},
		{name: "private setup with a separate login", private: true, login: true, err: request.ErrAuthRequestFailed},
		{name: "public setup", err: request.ErrAuthRequestFailed},
		{name: "signed subscription accepted", private: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ws := &websocket{setup: &ConnectionSetup{
				Authenticated: tc.private,
				Subscriber:    func(context.Context, Connection, subscription.List) error { return tc.err },
			}}
			if tc.login {
				ws.setup.Authenticate = func(context.Context, Connection) error { return nil }
			}
			m := NewManager()
			conn := &fakeConnection{}
			m.trackConnection(conn, ws)
			err := m.subscribe(t.Context(), ws, conn, nil)
			assert.ErrorIs(t, err, tc.err, "the original subscription result should be preserved")
			assert.Equal(t, tc.retry, errors.Is(err, errFailedToAuthenticate), "only a refused signed subscription should be an authentication failure")
			assert.Equal(t, tc.retry, ws.retryAuthentication.Load(), "only the refused private setup should be scheduled for retry")
		})
	}
}

func TestHasPendingSignedSubscriptions(t *testing.T) {
	t.Parallel()
	ws := new(websocket)
	assert.False(t, ws.hasPendingSignedSubscriptions(), "a new setup should not owe a retry")
	ws.signedSubscriptionFailures.Add(1)
	assert.True(t, ws.hasPendingSignedSubscriptions(), "a failure should queue a retry")
	ws.handledSignedSubscriptionFailures = ws.signedSubscriptionFailures.Load()
	assert.False(t, ws.hasPendingSignedSubscriptions(), "the handled generation should not be retried")
	ws.signedSubscriptionFailures.Add(1)
	assert.True(t, ws.hasPendingSignedSubscriptions(), "a later failure should remain pending")
}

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

func TestDeferSubscriptionGeneration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                        string
		authenticated, pendingLogin bool
		err                         error
		deferred, retryAuth         bool
	}{
		{name: "private setup waiting for subscriptions", authenticated: true, err: ErrSubscriptionDeferred, deferred: true},
		{
			name: "private setup also waiting for an existing socket login", authenticated: true,
			pendingLogin: true, err: fmt.Errorf("account lookup: %w", ErrSubscriptionDeferred), deferred: true, retryAuth: true,
		},
		{name: "public setup", err: ErrSubscriptionDeferred, retryAuth: true},
		{name: "unrelated private generation error", authenticated: true, err: errDastardlyReason, retryAuth: true},
		{name: "generation succeeded", authenticated: true, retryAuth: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ws := &websocket{setup: &ConnectionSetup{Authenticated: tc.authenticated}}
			ws.retryAuthentication.Store(true)
			if tc.pendingLogin {
				ws.pendingAuthentication = map[Connection]bool{nil: true}
			}
			assert.Equal(t, tc.deferred, ws.deferSubscriptionGeneration(tc.err), "deferral should apply only to private setups with an unavailable prerequisite")
			assert.Equal(t, tc.deferred, ws.retryGeneration, "the monitor should retry deferred subscription generation")
			assert.Equal(t, tc.retryAuth, ws.retryAuthentication.Load(), "an existing socket's login should remain pending until it succeeds")
		})
	}
}

func TestFlushChannels(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{false, true} {
		name := "successful new login during refresh"
		if refused {
			name = "refused new login during refresh"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newHandDrivenRecoveryManager(t)
			m.SetAuthenticatedWebsocketSupport(false)
			url, dialer, _ := newConnectionCountingServer(t)
			publicSetup := &ConnectionSetup{
				URL: url, MessageFilter: "public",
				Connector:             func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
				GenerateSubscriptions: func(context.Context) (subscription.List, error) { return subscription.List{{Channel: "ticker"}}, nil },
				Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
					return m.AddSuccessfulSubscriptions(conn, subs...)
				},
				Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
					return m.RemoveSubscriptions(conn, subs...)
				},
				Handler: func(context.Context, Connection, []byte) error { return nil },
			}
			require.NoError(t, m.SetupNewConnection(publicSetup), "public setup must register")
			privateSetup := *publicSetup
			privateSetup.MessageFilter = "private"
			privateSetup.Authenticated = true
			privateSetup.GenerateSubscriptions = func(context.Context) (subscription.List, error) {
				return subscription.List{{Channel: "orders", Authenticated: true}}, nil
			}
			logins := 0
			privateSetup.Authenticate = func(context.Context, Connection) error {
				logins++
				assert.True(t, m.CanAttemptAuthentication(), "the callback should retain configured permission")
				assert.False(t, m.CanUseAuthenticatedEndpoints(), "requests should remain gated until the refreshed login completes")
				if refused {
					return errDastardlyReason
				}
				return nil
			}
			require.NoError(t, m.SetupNewConnection(&privateSetup), "private setup must register")
			require.NoError(t, m.Connect(t.Context()), "public-only manager must connect")
			assert.Zero(t, logins, "disabled support should not log in")
			public, err := m.GetConnection("public")
			require.NoError(t, err, "public connection must be present")
			m.SetAuthenticatedWebsocketSupport(true)
			err = m.FlushChannels(t.Context())
			if refused {
				require.ErrorIs(t, err, errDastardlyReason, "refresh must report refused login")
			} else {
				require.NoError(t, err, "refresh must complete")
			}
			assert.Equal(t, 1, logins, "refresh should log in once")
			assert.Equal(t, !refused, m.CanUseAuthenticatedEndpoints(), "readiness should reflect the login result")
			current, err := m.GetConnection("public")
			require.NoError(t, err, "public connection must remain present")
			assert.Same(t, public, current, "refresh should preserve the public socket")
		})
	}
	t.Run("re-enabling authentication on an existing mixed socket", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name             string
			monitor, refused bool
		}{
			{name: "refresh succeeds"},
			{name: "refresh fails then monitor recovers", refused: true},
			{name: "monitor succeeds without refresh", monitor: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				m := newHandDrivenRecoveryManager(t)
				m.SetAuthenticatedWebsocketSupport(false)
				url, dialer, _ := newConnectionCountingServer(t)
				refused := tc.refused
				logins := 0
				require.NoError(t, m.SetupNewConnection(&ConnectionSetup{
					URL:           url,
					MessageFilter: "mixed",
					Connector:     func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
					Authenticate: func(context.Context, Connection) error {
						logins++
						assert.True(t, m.CanAttemptAuthentication(), "login should have configured permission")
						assert.False(t, m.CanUseAuthenticatedEndpoints(), "requests should wait until login succeeds")
						if refused {
							return errDastardlyReason
						}
						return nil
					},
					GenerateSubscriptions: func(context.Context) (subscription.List, error) {
						subs := subscription.List{{Channel: "ticker"}}
						if m.CanGenerateAuthenticatedSubscriptions() {
							subs = append(subs, &subscription.Subscription{Channel: "orders", Authenticated: true})
						}
						return subs, nil
					},
					Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
						for _, sub := range subs {
							if sub.Authenticated {
								assert.Positive(t, logins, "private subscription should follow login")
								assert.False(t, refused, "private subscription should never follow refused login")
							}
						}
						return m.AddSuccessfulSubscriptions(conn, subs...)
					},
					Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
						return m.RemoveSubscriptions(conn, subs...)
					},
					Handler: func(context.Context, Connection, []byte) error { return nil },
				}), "mixed setup must register")
				require.NoError(t, m.Connect(t.Context()), "public-only use must connect")
				require.NoError(t, m.retryAuthentication(t.Context()), "disabled monitor must not attempt login")
				assert.Zero(t, logins, "disabled support should skip login")
				socket, err := m.GetConnection("mixed")
				require.NoError(t, err, "mixed socket must exist")
				m.SetAuthenticatedWebsocketSupport(true)
				assert.False(t, m.CanUseAuthenticatedEndpoints(), "re-enabling should not advertise readiness before login")
				if tc.monitor {
					err = m.retryAuthentication(t.Context())
				} else {
					err = m.FlushChannels(t.Context())
				}
				if tc.refused {
					require.ErrorIs(t, err, errDastardlyReason, "refresh must report refused login")
					assert.False(t, m.CanUseAuthenticatedEndpoints(), "failed login should keep requests gated")
					assert.Nil(t, socket.Subscriptions().Get(&subscription.Subscription{Channel: "orders", Authenticated: true}), "private subscription should not be sent")
					refused = false
					require.NoError(t, m.retryAuthentication(t.Context()), "monitor must recover refused login")
					assert.Equal(t, 2, logins, "one refused and one successful login should run")
				} else {
					require.NoError(t, err, "re-enabled login must succeed")
					assert.Equal(t, 1, logins, "existing socket should log in once")
				}
				assert.True(t, m.CanUseAuthenticatedEndpoints(), "successful login should grant readiness")
				assert.NotNil(t, socket.Subscriptions().Get(&subscription.Subscription{Channel: "orders", Authenticated: true}), "private subscription should be restored")
				current, err := m.GetConnection("mixed")
				require.NoError(t, err, "mixed socket must stay available")
				assert.Same(t, socket, current, "login should not replace the public socket")
				require.NoError(t, m.retryAuthentication(t.Context()), "idle monitor tick must succeed")
				if tc.refused {
					assert.Equal(t, 2, logins, "idle tick should not repeat login")
				} else {
					assert.Equal(t, 1, logins, "idle tick should not repeat login")
				}
			})
		}
	})

	t.Run("removing the last deferred channel cancels its retry", func(t *testing.T) {
		t.Parallel()
		m := newHandDrivenRecoveryManager(t)
		m.setState(connectedState)
		calls := 0
		ws := &websocket{
			retryGeneration: true,
			subscriptions:   subscription.NewStore(),
			setup: &ConnectionSetup{
				Authenticated: true,
				GenerateSubscriptions: func(context.Context) (subscription.List, error) {
					calls++
					return nil, nil
				},
			},
		}
		m.connectionManager = []*websocket{ws}
		m.m.Lock()
		err := m.flushChannels(t.Context())
		m.m.Unlock()
		require.NoError(t, err, "a refresh with no remaining channels must succeed")
		require.NoError(t, m.retryAuthentication(t.Context()), "an idle retry must succeed")
		assert.Equal(t, 1, calls, "only the refresh should regenerate subscriptions")
		assert.True(t, m.CanUseAuthenticatedEndpoints(), "removing a deferred channel should leave trading available")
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

	t.Run("disabling support releases an authenticated setup", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name                              string
			gated, pending, refuseUnsubscribe bool
		}{
			{name: "generator gated on eligibility", gated: true},
			{name: "generator not gated on eligibility"},
			{name: "refused unsubscribe still closes private sockets", refuseUnsubscribe: true},
			{name: "setup awaiting a refused login", gated: true, pending: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				server, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler) }))
				manager := newHandDrivenRecoveryManager(t)
				if tc.pending {
					manager.MaxSubscriptionsPerConnection = 1
				}
				var logins, privateUnsubscribes atomic.Int64
				for _, filter := range []string{"private", "public"} {
					setup := &ConnectionSetup{
						URL:           "ws" + server.URL[len("http"):],
						MessageFilter: filter,
						Authenticated: filter == "private",
						Connector:     func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
						GenerateSubscriptions: func(context.Context) (subscription.List, error) {
							if filter == "public" {
								if !manager.CanAttemptAuthentication() {
									return subscription.List{{Channel: "ticker"}, {Channel: "book"}}, nil
								}
								return subscription.List{{Channel: "ticker"}}, nil
							}
							if tc.gated && !manager.CanGenerateAuthenticatedSubscriptions() {
								return nil, nil
							}
							subs := subscription.List{{Channel: "orders", Authenticated: true}}
							if tc.pending {
								subs = append(subs, &subscription.Subscription{Channel: "wallet", Authenticated: true})
							}
							return subs, nil
						},
						Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
							return manager.AddSuccessfulSubscriptions(conn, subs...)
						},
						Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
							if filter == "private" {
								privateUnsubscribes.Add(int64(len(subs)))
								if tc.refuseUnsubscribe {
									return errDastardlyReason
								}
							}
							return manager.RemoveSubscriptions(conn, subs...)
						},
						Handler: func(context.Context, Connection, []byte) error { return nil },
					}
					if tc.pending && filter == "private" {
						setup.Authenticate = func(context.Context, Connection) error {
							if logins.Add(1) == 2 {
								return errDastardlyReason
							}
							return nil
						}
					}
					require.NoError(t, manager.SetupNewConnection(setup), "connection registration must succeed")
				}
				if err := manager.Connect(t.Context()); tc.pending {
					require.ErrorIs(t, err, errDastardlyReason, "Connect must report the refused login")
				} else {
					require.NoError(t, err, "Connect must succeed")
				}
				require.NotNil(t, manager.GetSubscription(&subscription.Subscription{Channel: "orders"}), "private subscription must be held before support is disabled")
				manager.SetAuthenticatedWebsocketSupport(false)
				flushErr := manager.FlushChannels(t.Context())
				if tc.refuseUnsubscribe {
					require.ErrorIs(t, flushErr, errDastardlyReason, "flush must return the refused unsubscribe")
				} else {
					require.NoError(t, flushErr, "flush must succeed when the venue accepts the unsubscribe")
				}
				assert.NotNil(t, manager.GetSubscription(&subscription.Subscription{Channel: "book"}), "flush should update the later public setup")
				assert.EqualValues(t, 1, privateUnsubscribes.Load(), "private subscription should be unsubscribed")
				assert.Nil(t, manager.GetSubscription(&subscription.Subscription{Channel: "orders"}), "private subscription should be released")
				_, err := manager.GetConnection("private")
				assert.ErrorIs(t, err, ErrNotConnected, "private setup should hold no connection")
				assert.NotNil(t, manager.GetSubscription(&subscription.Subscription{Channel: "ticker"}), "public subscription should be kept")
				require.NoError(t, manager.FlushChannels(t.Context()), "a later flush must not error")
				assert.EqualValues(t, 1, privateUnsubscribes.Load(), "a later flush should send no further unsubscribes")
				manager.SetAuthenticatedWebsocketSupport(true)
				require.NoError(t, manager.FlushChannels(t.Context()), "FlushChannels must succeed once support is re-enabled")
				assert.NotNil(t, manager.GetSubscription(&subscription.Subscription{Channel: "orders"}), "private subscription should return once support is re-enabled")
			})
		}
	})

	t.Run("re-enabling private sockets schedules each refused connection", func(t *testing.T) {
		t.Parallel()
		server, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, mockws.EchoHandler))
		m := newHandDrivenRecoveryManager(t)
		m.SetAuthenticatedWebsocketSupport(false)
		var refuse atomic.Bool
		refuse.Store(true)
		for _, channel := range []string{"ticker", "orders", "fills"} {
			private := channel != "ticker"
			require.NoError(t, m.SetupNewConnection(&ConnectionSetup{
				URL:           "ws" + server.URL[len("http"):],
				MessageFilter: channel,
				Authenticated: private,
				Connector: func(ctx context.Context, conn Connection) error {
					if private && refuse.Load() {
						return errDastardlyReason
					}
					return conn.Dial(ctx, dialer, nil, nil)
				},
				GenerateSubscriptions: func(context.Context) (subscription.List, error) {
					return subscription.List{{Channel: channel, Authenticated: private}}, nil
				},
				Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
					return m.AddSuccessfulSubscriptions(conn, subs...)
				},
				Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
					return m.RemoveSubscriptions(conn, subs...)
				},
				Handler: func(context.Context, Connection, []byte) error { return nil },
			}), "each setup must be registered")
		}
		require.NoError(t, m.Connect(t.Context()), "the public connection must start with private support disabled")
		public, err := m.GetConnection("ticker")
		require.NoError(t, err, "the public socket must exist")
		m.SetAuthenticatedWebsocketSupport(true)
		err = m.FlushChannels(t.Context())
		require.ErrorIs(t, err, ErrNotConnected, "flush must report the refused private dial")
		assert.NotErrorIs(t, err, errFailedToAuthenticate, "a refused dial should retain its error classification")
		refuse.Store(false)
		require.NoError(t, m.retryAuthentication(t.Context()), "a single retry must restore both enabled private setups")
		for _, channel := range []string{"orders", "fills"} {
			assert.NotNil(t, m.GetSubscription(&subscription.Subscription{Channel: channel}), "each private setup should recover")
		}
		current, err := m.GetConnection("ticker")
		require.NoError(t, err, "the public socket must still exist")
		assert.Same(t, public, current, "the public socket should stay connected")
	})

	t.Run("failed public refresh still releases later private sockets", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name                          string
			awaitLogin, refuseUnsubscribe bool
			generate                      func(publicOnly bool) (subscription.List, error)
			err                           error
		}{
			{name: "refused unsubscribe", refuseUnsubscribe: true, err: errDastardlyReason},
			{name: "failed generation", generate: func(bool) (subscription.List, error) { return nil, errDastardlyReason }, err: errDastardlyReason},
			{name: "setup awaiting a login refuses an unsubscribe", awaitLogin: true, refuseUnsubscribe: true, err: errDastardlyReason},
			{
				name:       "setup awaiting a login fails public-only generation",
				awaitLogin: true,
				generate: func(publicOnly bool) (subscription.List, error) {
					if publicOnly {
						return nil, errDastardlyReason
					}
					return subscription.List{{Channel: "ticker"}}, nil
				},
				err: errDastardlyReason,
			},
			{
				name:       "setup awaiting a login generates a duplicate",
				awaitLogin: true,
				generate: func(publicOnly bool) (subscription.List, error) {
					if publicOnly {
						return subscription.List{{Channel: "ticker"}}, nil
					}
					return subscription.List{{Channel: "ticker"}, {Channel: "ticker"}}, nil
				},
				err: subscription.ErrDuplicate,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				server, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, mockws.EchoHandler))
				manager := newHandDrivenRecoveryManager(t)
				var laterPublicRefreshes atomic.Int64
				for _, filter := range []string{"public", "private", "later-public"} {
					setup := &ConnectionSetup{
						URL:           "ws" + server.URL[len("http"):],
						MessageFilter: filter,
						Authenticated: filter == "private",
						Connector:     func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
						GenerateSubscriptions: func(context.Context) (subscription.List, error) {
							switch filter {
							case "private":
								return subscription.List{{Channel: "orders", Authenticated: true}}, nil
							case "later-public":
								if !manager.CanAttemptAuthentication() {
									laterPublicRefreshes.Add(1)
								}
								return subscription.List{{Channel: "trades"}}, nil
							default:
								if manager.CanAttemptAuthentication() {
									return subscription.List{{Channel: "ticker"}, {Channel: "book"}}, nil
								}
								if tc.generate != nil {
									return tc.generate(manager.publicOnlyGeneration.Load())
								}
								return subscription.List{{Channel: "ticker"}}, nil
							}
						},
						Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
							return manager.AddSuccessfulSubscriptions(conn, subs...)
						},
						Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
							if filter == "public" && tc.refuseUnsubscribe {
								return errDastardlyReason
							}
							return manager.RemoveSubscriptions(conn, subs...)
						},
						Handler: func(context.Context, Connection, []byte) error { return nil },
					}
					if filter == "public" && tc.awaitLogin {
						setup.Authenticate = func(context.Context, Connection) error { return errDastardlyReason }
					}
					require.NoError(t, manager.SetupNewConnection(setup), "connection registration must succeed")
				}
				if err := manager.Connect(t.Context()); tc.awaitLogin {
					require.ErrorIs(t, err, errDastardlyReason, "Connect must report the refused login")
				} else {
					require.NoError(t, err, "Connect must succeed before support is disabled")
				}
				_, err := manager.GetConnection("private")
				require.NoError(t, err, "private socket must be present before support is disabled")
				require.NotNil(t, manager.GetSubscription(&subscription.Subscription{Channel: "orders"}), "private subscription must exist before support is disabled")
				require.NotNil(t, manager.GetSubscription(&subscription.Subscription{Channel: "book"}), "public book must exist before the failed refresh")

				manager.SetAuthenticatedWebsocketSupport(false)
				require.ErrorIs(t, manager.FlushChannels(t.Context()), tc.err, "FlushChannels must report the failed public refresh")
				_, err = manager.GetConnection("private")
				assert.ErrorIs(t, err, ErrNotConnected, "private socket should be released despite the public error")
				assert.Nil(t, manager.GetSubscription(&subscription.Subscription{Channel: "orders"}), "private subscriptions should be released with the socket")
				assert.NotNil(t, manager.GetSubscription(&subscription.Subscription{Channel: "book"}), "the failed public refresh should leave its subscription in place")
				if tc.refuseUnsubscribe {
					assert.EqualValues(t, 1, laterPublicRefreshes.Load(), "a non-fatal unsubscribe error should allow later public refreshes")
				} else {
					assert.Zero(t, laterPublicRefreshes.Load(), "a fatal generation error should stop later public refreshes")
				}
			})
		}
	})

	t.Run("disabling and re-enabling a private request socket", func(t *testing.T) {
		t.Parallel()
		server, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, mockws.EchoHandler))
		m := newHandDrivenRecoveryManager(t)
		for _, name := range []string{"public", "private"} {
			require.NoError(t, m.SetupNewConnection(&ConnectionSetup{
				URL: "ws" + server.URL[len("http"):], MessageFilter: name,
				Authenticated: name == "private", SubscriptionsNotRequired: true,
				Connector: func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
				Handler:   func(context.Context, Connection, []byte) error { return nil },
			}), "setup must register")
		}
		require.NoError(t, m.Connect(t.Context()), "request sockets must connect")
		initial, err := m.GetConnection("private")
		require.NoError(t, err, "private requests must have a connection")
		m.SetAuthenticatedWebsocketSupport(false)
		require.NoError(t, m.FlushChannels(t.Context()), "flush must release the private socket")
		_, err = m.GetConnection("private")
		require.ErrorIs(t, err, ErrNotConnected, "disabled private setup must have no route")
		m.SetAuthenticatedWebsocketSupport(true)
		require.NoError(t, m.FlushChannels(t.Context()), "flush must reconnect the enabled private socket")
		next, err := m.GetConnection("private")
		require.NoError(t, err, "private requests must have a route again")
		assert.NotSame(t, initial, next, "new requests should use a fresh connection")
	})

	t.Run("setup awaiting a login drops channels no longer wanted", func(t *testing.T) {
		t.Parallel()
		server, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler) }))
		manager := newHandDrivenRecoveryManager(t)
		manager.MaxSubscriptionsPerConnection = 2
		var logins, unsubscribes atomic.Int64
		var stage atomic.Int32
		require.NoError(t, manager.SetupNewConnection(&ConnectionSetup{
			URL:       "ws" + server.URL[len("http"):],
			Connector: func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
			Authenticate: func(context.Context, Connection) error {
				if logins.Add(1) > 1 {
					return errDastardlyReason
				}
				return nil
			},
			GenerateSubscriptions: func(context.Context) (subscription.List, error) {
				subs := subscription.List{{Channel: "orders", Authenticated: true}}
				switch stage.Load() {
				case 0:
					subs = append(subs, &subscription.Subscription{Channel: "wallet", Authenticated: true})
				case 1:
					subs = append(subs, &subscription.Subscription{Channel: "wallet", Authenticated: true}, &subscription.Subscription{Channel: "ticker"})
				}
				return subs, nil
			},
			Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
				return manager.AddSuccessfulSubscriptions(conn, subs...)
			},
			Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
				unsubscribes.Add(int64(len(subs)))
				return manager.RemoveSubscriptions(conn, subs...)
			},
			Handler: func(context.Context, Connection, []byte) error { return nil },
		}), "connection registration must succeed")
		require.NoError(t, manager.Connect(t.Context()), "Connect must succeed")
		stage.Store(1)
		require.ErrorIs(t, manager.FlushChannels(t.Context()), errDastardlyReason, "FlushChannels must report the refused login")
		require.NotNil(t, manager.GetSubscription(&subscription.Subscription{Channel: "ticker"}), "public subscription must be held by the socket awaiting a login")
		stage.Store(2)
		require.ErrorIs(t, manager.FlushChannels(t.Context()), errFailedToAuthenticate, "FlushChannels must report the setup awaiting a login")
		assert.EqualValues(t, 2, unsubscribes.Load(), "channels no longer wanted should be unsubscribed")
		assert.Nil(t, manager.GetSubscription(&subscription.Subscription{Channel: "wallet"}), "removed private subscription should be released")
		assert.Nil(t, manager.GetSubscription(&subscription.Subscription{Channel: "ticker"}), "removed public subscription should be released")
		assert.NotNil(t, manager.GetSubscription(&subscription.Subscription{Channel: "orders"}), "wanted private subscription should be kept")
	})

	t.Run("setup awaiting a login subscribes public channels added meanwhile", func(t *testing.T) {
		t.Parallel()
		server, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler) }))
		manager := newHandDrivenRecoveryManager(t)
		var refuse atomic.Bool
		var unsubscribes atomic.Int64
		var stage atomic.Int32
		refuse.Store(true)
		require.NoError(t, manager.SetupNewConnection(&ConnectionSetup{
			URL:       "ws" + server.URL[len("http"):],
			Connector: func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
			Authenticate: func(context.Context, Connection) error {
				if refuse.Load() {
					return errDastardlyReason
				}
				return nil
			},
			GenerateSubscriptions: func(context.Context) (subscription.List, error) {
				subs := subscription.List{{Channel: "orders", Authenticated: true}, {Channel: "ticker"}}
				if stage.Load() == 1 {
					subs = append(subs, &subscription.Subscription{Channel: "trades"}, &subscription.Subscription{Channel: "fills", Authenticated: true})
					if !manager.CanGenerateAuthenticatedSubscriptions() {
						return subs, ErrSubscriptionPartial
					}
					subs = append(subs, &subscription.Subscription{Channel: "spread orders"})
				}
				return subs, nil
			},
			Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
				return manager.AddSuccessfulSubscriptions(conn, subs...)
			},
			Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
				unsubscribes.Add(int64(len(subs)))
				return manager.RemoveSubscriptions(conn, subs...)
			},
			Handler: func(context.Context, Connection, []byte) error { return nil },
		}), "connection registration must succeed")
		require.ErrorIs(t, manager.Connect(t.Context()), errDastardlyReason, "Connect must report the refused login")
		require.NotNil(t, manager.GetSubscription(&subscription.Subscription{Channel: "ticker"}), "public subscription must be held by the socket awaiting a login")
		stage.Store(1)
		err := manager.FlushChannels(t.Context())
		require.ErrorIs(t, err, errFailedToAuthenticate, "FlushChannels must report the setup awaiting a login")
		assert.ErrorIs(t, err, ErrSubscriptionPartial, "FlushChannels should report the partial public generation")
		assert.NotNil(t, manager.GetSubscription(&subscription.Subscription{Channel: "trades"}), "public channel added while the login is refused should be subscribed")
		assert.Nil(t, manager.GetSubscription(&subscription.Subscription{Channel: "fills", Authenticated: true}), "private channel should wait for a login")
		assert.Nil(t, manager.GetSubscription(&subscription.Subscription{Channel: "spread orders"}), "channel generated only for authenticated use should wait for a login")
		assert.NotNil(t, manager.GetSubscription(&subscription.Subscription{Channel: "ticker"}), "public subscription still wanted should be kept")
		assert.Zero(t, unsubscribes.Load(), "nothing should be unsubscribed")
		refuse.Store(false)
		require.NoError(t, manager.retryAuthentication(t.Context()), "login retry must succeed")
		assert.NotNil(t, manager.GetSubscription(&subscription.Subscription{Channel: "fills", Authenticated: true}), "private channel should follow the login")
		assert.NotNil(t, manager.GetSubscription(&subscription.Subscription{Channel: "spread orders"}), "channel generated only for authenticated use should follow the login")
	})

	t.Run("flush carries on past logins refused on the sockets it opens", func(t *testing.T) {
		t.Parallel()
		server, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler) }))
		manager := newHandDrivenRecoveryManager(t)
		manager.MaxSubscriptionsPerConnection = 1
		var stage atomic.Int32
		var loggedIn atomic.Bool
		for _, filter := range []string{"awaiting", "logged in", "public"} {
			setup := &ConnectionSetup{
				URL:           "ws" + server.URL[len("http"):],
				MessageFilter: filter,
				Connector:     func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
				GenerateSubscriptions: func(context.Context) (subscription.List, error) {
					subs := subscription.List{{Channel: filter + " orders", Authenticated: true}}
					if filter == "public" {
						subs = subscription.List{{Channel: "public ticker"}}
					}
					if stage.Load() > 0 {
						subs = append(subs, &subscription.Subscription{Channel: filter + " trades"})
					}
					if (stage.Load() > 0 && filter == "awaiting") || (stage.Load() > 1 && filter == "logged in") {
						subs = append(subs, &subscription.Subscription{Channel: filter + " ticker"})
					}
					return subs, nil
				},
				Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
					return manager.AddSuccessfulSubscriptions(conn, subs...)
				},
				Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
					return manager.RemoveSubscriptions(conn, subs...)
				},
				Handler: func(context.Context, Connection, []byte) error { return nil },
			}
			switch filter {
			case "awaiting":
				setup.Authenticate = func(context.Context, Connection) error { return errDastardlyReason }
			case "logged in":
				setup.Authenticate = func(context.Context, Connection) error {
					if loggedIn.CompareAndSwap(false, true) {
						return nil
					}
					return errDastardlyReason
				}
			}
			require.NoError(t, manager.SetupNewConnection(setup), "connection registration must succeed")
		}
		require.ErrorIs(t, manager.Connect(t.Context()), errDastardlyReason, "Connect must report the refused login")
		_, err := manager.GetConnection("awaiting")
		require.ErrorIs(t, err, ErrNotConnected, "setup awaiting a login must be left without a socket")
		stage.Store(1)
		require.ErrorIs(t, manager.FlushChannels(t.Context()), errFailedToAuthenticate, "FlushChannels must report the refused logins")
		for _, channel := range []string{"awaiting trades", "awaiting ticker", "logged in trades", "public trades"} {
			assert.NotNilf(t, manager.GetSubscription(&subscription.Subscription{Channel: channel}), "%s should be subscribed despite the refused logins", channel)
		}
		stage.Store(2)
		require.ErrorIs(t, manager.FlushChannels(t.Context()), errFailedToAuthenticate, "FlushChannels must report the logins still refused")
		assert.NotNil(t, manager.GetSubscription(&subscription.Subscription{Channel: "logged in ticker"}), "public channel added beside a logged-in socket should be subscribed")
		assert.NotNil(t, manager.GetSubscription(&subscription.Subscription{Channel: "logged in orders"}), "logged-in socket's private channel should be kept")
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
			m.SetAuthenticatedWebsocketSupport(true)

			failingSub := &subscription.Subscription{Channel: "failing", Authenticated: tc.failsLogin}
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

	t.Run("later batches still connect after a refused login", func(t *testing.T) {
		t.Parallel()
		m, ws := setup(t, true)
		m.MaxSubscriptionsPerConnection = 1
		m.SetAuthenticatedWebsocketSupport(true)
		ws.setup.Authenticate = func(context.Context, Connection) error { return errDastardlyReason }
		err := m.scaleConnectionsToSubscriptions(t.Context(), ws, subscription.List{{Channel: "A"}, {Channel: "B"}})
		require.ErrorIs(t, err, errFailedToAuthenticate, "scaleConnectionsToSubscriptions must report the refused logins")
		assert.Len(t, ws.connections, 2, "each batch should get its own connection")
		assert.Equal(t, 2, ws.subscriptions.Len(), "each batch should keep its public subscriptions")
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

	t.Run("support disabled on pending setup", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		ws := &websocket{}
		ws.retryAuthentication.Store(true)
		conn := &connection{}
		m.trackConnection(conn, ws)
		subs := subscription.List{{Channel: "private"}}
		remaining, err := m.subscribeToConnection(t.Context(), conn, subs)
		require.ErrorIs(t, err, errFailedToAuthenticate, "subscribe must reject a pending login when support is off")
		assert.Equal(t, subs, remaining, "all subscriptions should remain pending")
	})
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

func TestReleaseDisabledPrivateSetup(t *testing.T) {
	t.Parallel()
	m := NewManager()
	ws := &websocket{
		setup:                 &ConnectionSetup{Authenticated: true},
		subscriptions:         subscription.NewStore(),
		retryGeneration:       true,
		pendingAuthentication: map[Connection]bool{&connection{}: true},
	}
	ws.retryAuthentication.Store(true)
	require.NoError(t, m.releaseDisabledPrivateSetup(t.Context(), ws), "a disconnected private setup must be released")
	assert.False(t, ws.retryAuthentication.Load(), "authentication retry should be cleared")
	assert.False(t, ws.retryGeneration, "generation retry should be cleared")
	assert.Empty(t, ws.pendingAuthentication, "removed sockets should not await a login")
}
