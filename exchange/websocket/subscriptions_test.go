package websocket

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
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
}

// TestResubscribe tests Resubscribing to existing subscriptions
func TestReserveSubscriptions(t *testing.T) {
	t.Parallel()

	t.Run("partial acknowledgements reserve only outstanding capacity", func(t *testing.T) {
		t.Parallel()
		m, conn := newManagedSubscriptionTestManager(t)
		m.MaxSubscriptionsPerConnection = 3
		ws := m.connectionManager[0]
		batch := subscription.List{{Channel: "book"}, {Channel: "ticker"}}
		release, err := m.reserveSubscriptions(ws, conn, batch)
		require.NoError(t, err, "the batch must reserve two slots")
		defer release()
		require.NoError(t, m.AddSuccessfulSubscriptions(conn, batch[0]), "the book must be acknowledged")
		require.NoError(t, m.SubscribeToChannels(t.Context(), conn, subscription.List{{Channel: "trades"}}), "the book must only count once")
		err = m.SubscribeToChannels(t.Context(), conn, subscription.List{{Channel: "orders"}})
		assert.ErrorIs(t, err, errSubscriptionInProgress, "the ticker should keep its slot")
		require.NoError(t, m.ResubscribeFromConnection(t.Context(), conn, batch[:1]), "the book must be able to resynchronise before the ticker arrives")
		require.NoError(t, m.AddSuccessfulSubscriptions(conn, batch[1]), "the ticker must still fit")
		assert.Equal(t, 3, conn.Subscriptions().Len(), "the socket should be full")
	})

	t.Run("a duplicate within a request preserves partial acceptance", func(t *testing.T) {
		t.Parallel()
		m, conn := newManagedSubscriptionTestManager(t)
		subs := subscription.List{{Channel: "book"}, {Channel: "book"}, {Channel: "ticker"}}
		err := m.SubscribeToChannels(t.Context(), conn, subs)
		assert.ErrorIs(t, err, subscription.ErrDuplicate, "the duplicate should still be reported")
		assert.Same(t, subs[0], conn.Subscriptions().Get(subs[0]), "the first book should be accepted")
		assert.Same(t, subs[2], conn.Subscriptions().Get(subs[2]), "the independent ticker should be accepted")
	})

	t.Run("retirement releases a pending channel before its callback returns", func(t *testing.T) {
		t.Parallel()
		m, first := newManagedSubscriptionTestManager(t)
		ws := m.connectionManager[0]
		second := &connection{subscriptions: subscription.NewStore()}
		m.trackConnection(second, ws)
		book := subscription.List{{Channel: "book"}}
		release, err := m.reserveSubscriptions(ws, first, book)
		require.NoError(t, err, "the first socket must reserve the book")
		_, err = m.reserveSubscriptions(ws, second, book.Clone())
		assert.ErrorIs(t, err, errSubscriptionInProgress, "an equivalent key should be reserved")
		assert.NotErrorIs(t, err, subscription.ErrDuplicate, "a pending request should not stop retries after rejection")
		require.NoError(t, m.SubscribeToChannels(t.Context(), second, subscription.List{{Channel: "ticker"}}), "a different feed must remain available")
		_, err = m.retireConnection(ws, first)
		require.NoError(t, err, "the original connection must retire")
		releaseSecond, err := m.reserveSubscriptions(ws, second, book.Clone())
		require.NoError(t, err, "the replacement must not wait for the retired callback")
		release()
		_, err = m.reserveSubscriptions(ws, second, book)
		assert.ErrorIs(t, err, errSubscriptionInProgress, "the late release should preserve the new reservation")
		releaseSecond()
		require.NoError(t, m.SubscribeToChannels(t.Context(), second, book), "the released key must be available again")
		_, err = m.reserveSubscriptions(ws, first, book)
		assert.ErrorIs(t, err, errConnectionNotFound, "a retired socket should not reserve another batch")
	})

	t.Run("replacement is waiting when a direct retry starts", func(t *testing.T) {
		t.Parallel()
		url, dialer, _ := newConnectionCountingServer(t)
		m := newRetryTestManager(t, true, url, dialer)
		ws := m.connectionManager[0]
		t.Cleanup(func() { cleanupManagedConnectionReaders(t, m, ws) })
		original := &connection{subscriptions: subscription.NewStore()}
		m.trackConnection(original, ws)
		book := subscription.List{{Channel: "book"}}
		var sends int
		ws.setup.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
			sends++
			if conn != original {
				err := m.SubscribeToChannels(ctx, original, book.Clone())
				assert.ErrorIs(t, err, errSubscriptionInProgress, "the retry should defer to the outstanding replacement")
			}
			return m.AddSuccessfulSubscriptions(conn, subs...)
		}
		require.NoError(t, m.createConnectAndSubscribe(t.Context(), ws, book, true), "the replacement must acquire the book")
		assert.Equal(t, 1, sends, "only the replacement should send a subscribe request")
		assert.Empty(t, original.Subscriptions().List(), "the original connection should have no ownership")
		assert.ErrorIs(t, m.SubscribeToChannels(t.Context(), original, book.Clone()), subscription.ErrDuplicate, "a retry after acceptance should stop")
	})
}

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

	t.Run("refresh during a direct retry", func(t *testing.T) {
		t.Parallel()
		m, conn := newManagedSubscriptionTestManager(t)
		m.setState(connectedState)
		ws := m.connectionManager[0]
		book := subscription.List{{Channel: "book"}}
		ws.setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return book.Clone(), nil }
		var sends int
		ws.setup.Subscriber = func(ctx context.Context, c Connection, subs subscription.List) error {
			sends++
			if sends == 1 {
				assert.ErrorIs(t, m.FlushChannels(ctx), errSubscriptionInProgress, "the refresh should defer the pending request")
				assert.True(t, ws.retry, "the monitor should recheck the feed in case of rejection")
			}
			return m.AddSuccessfulSubscriptions(c, subs...)
		}
		require.NoError(t, m.SubscribeToChannels(t.Context(), conn, book), "the direct retry must finish")
		require.NoError(t, m.FlushChannels(t.Context()), "a later refresh must see the acknowledgement")
		assert.Equal(t, 1, sends, "refresh should not send or undo a duplicate subscription")
		assert.Same(t, book[0], conn.Subscriptions().Get(book[0]), "the retrying connection should keep the book")
		assert.False(t, ws.retry, "the later refresh should clear the retry")
	})

	for _, flush := range []bool{false, true} {
		t.Run(fmt.Sprintf("all lost channels disabled with explicit flush %t", flush), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				url, dialer, _ := newConnectionCountingServer(t)
				m := newRetryTestManager(t, true, url, dialer)
				m.features.Subscribe, m.features.Unsubscribe = false, false
				ws := m.connectionManager[0]
				desired := subscription.List{{Channel: "orders"}, {Channel: "remove"}}
				ws.setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return desired.Clone(), nil }
				require.NoError(t, m.Connect(t.Context()), "both channels must connect")
				subscribe := ws.setup.Subscriber
				ws.setup.Subscriber = func(context.Context, Connection, subscription.List) error { return errSubscriptionRejected }
				desired = desired[:1]
				require.ErrorIs(t, m.FlushChannels(t.Context()), errSubscriptionRejected, "orders must fail to return")
				requireConnectionReport[ConnectionLost](t, m)
				require.Empty(t, m.snapshotManagedConnections(ws), "the failed refresh must leave no sockets")
				m.m.Lock()
				desired = nil
				m.m.Unlock()
				if flush {
					require.NoError(t, m.FlushChannels(t.Context()), "an empty refresh must succeed")
				} else {
					time.Sleep(m.connectionMonitorDelay)
					synctest.Wait()
				}
				assert.True(t, ws.downSince.IsZero(), "the abandoned outage should end")
				assert.False(t, ws.retry, "there should be no pending retry")
				ws.setup.Subscriber = subscribe
				desired = subscription.List{{Channel: "unrelated"}}
				require.NoError(t, m.FlushChannels(t.Context()), "the new channel must connect")
				assert.Empty(t, drainReports(m), "an unrelated feed should not report a restoration")
			})
		})
	}

	for _, tc := range []struct {
		name          string
		acceptPartial bool
		wantSockets   int
	}{
		{name: "rejecting an added static subscription repeatedly", wantSockets: 1},
		{name: "partly accepted static batch", acceptPartial: true, wantSockets: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				url, dialer, _ := newConnectionCountingServer(t)
				m := newRetryTestManager(t, true, url, dialer)
				m.trafficTimeout = time.Hour
				m.MaxSubscriptionsPerConnection = 2
				m.features.Subscribe, m.features.Unsubscribe = false, false
				ws := m.connectionManager[0]
				require.NoError(t, m.Connect(t.Context()), "the original channel must connect")
				initial := m.snapshotManagedConnections(ws)
				require.Len(t, initial, 1, "one original socket must be available")

				accepted := &subscription.Subscription{Channel: "accepted"}
				desired := subscription.List{{Channel: "test"}, {Channel: "rejected"}}
				if tc.acceptPartial {
					desired = append(desired, accepted)
				}
				ws.setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return desired, nil }
				var attempts []Connection
				ws.setup.Subscriber = func(_ context.Context, conn Connection, batch subscription.List) error {
					attempts = append(attempts, conn)
					if slices.Contains(batch, accepted) {
						if err := m.AddSuccessfulSubscriptions(conn, accepted); err != nil {
							return err
						}
					}
					return errSubscriptionRejected
				}
				for range 2 {
					require.ErrorIs(t, m.FlushChannels(t.Context()), errSubscriptionRejected, "each refresh must report the rejected channel")
				}
				current := m.snapshotManagedConnections(ws)
				require.Len(t, current, tc.wantSockets, "only sockets with accepted channels must remain")
				assert.Same(t, initial[0], current[0], "the original socket should survive")
				require.Len(t, attempts, 2, "each static refresh must attempt one new socket")
				if tc.acceptPartial {
					assert.Same(t, attempts[0], current[1], "the first batch should retain its socket")
					assert.Same(t, accepted, current[1].Subscriptions().Get(accepted), "the first batch should own its accepted channel")
				}
				rejected, ok := attempts[1].(*connection)
				require.True(t, ok, "the second attempt must use a managed socket")
				assert.False(t, rejected.IsConnected(), "the fully rejected socket should be shut down")
			})
		})
	}

	for _, tc := range []struct {
		name        string
		subscribe   bool
		unsubscribe bool
	}{
		{name: "static subscriptions"},
		{name: "dynamic additions", subscribe: true},
		{name: "dynamic removals", unsubscribe: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				url, dialer, _ := newConnectionCountingServer(t)
				m := newRetryTestManager(t, true, url, dialer)
				m.MaxSubscriptionsPerConnection = 2
				m.trafficTimeout = time.Hour
				m.features.Subscribe, m.features.Unsubscribe = tc.subscribe, tc.unsubscribe
				ws := m.connectionManager[0]
				desired := subscription.List{{Channel: "A"}, {Channel: "B"}, {Channel: "C"}}
				ws.setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return desired, nil }
				ws.setup.Unsubscriber = func(_ context.Context, c Connection, subs subscription.List) error {
					require.True(t, tc.unsubscribe, "dynamic removal must be supported when sending an unsubscribe")
					return m.RemoveSubscriptions(c, subs...)
				}
				var refuseDial atomic.Bool
				dial := ws.setup.Connector
				ws.setup.Connector = func(ctx context.Context, c Connection) error {
					if refuseDial.Swap(false) {
						return errDastardlyReason
					}
					return dial(ctx, c)
				}
				requests := *ws.setup
				requests.SubscriptionsNotRequired, requests.MessageFilter = true, "requests"
				require.NoError(t, m.SetupNewConnection(&requests), "request route setup must succeed")
				require.NoError(t, m.Connect(t.Context()), "initial batches must connect")
				requestConn, err := m.GetConnection("requests")
				require.NoError(t, err, "the request route must be available")
				initial := m.snapshotManagedConnections(ws)
				require.Len(t, initial, 2, "the endpoint must start with two batches")
				require.NoError(t, m.FlushChannels(t.Context()), "an identical configuration must refresh successfully")
				after := m.snapshotManagedConnections(ws)
				require.Len(t, after, len(initial), "an identical refresh must keep the same number of sockets")
				for i := range initial {
					require.Same(t, initial[i], after[i], "an identical refresh must preserve each socket")
				}

				good := initial[1]
				desired = subscription.List{desired[0], desired[2], {Channel: "D"}}
				refuseDial.Store(true)
				require.ErrorIs(t, m.FlushChannels(t.Context()), errDastardlyReason, "refresh must report the failed new batch")
				assert.Equal(t, tc.unsubscribe, slices.Contains(m.snapshotManagedConnections(ws), initial[0]), "the socket owning B should survive only when dynamic removal is supported")
				assert.Same(t, desired[1], good.Subscriptions().Get(desired[1]), "the healthy batch should retain its subscription")
				assert.Equal(t, tc.subscribe, good.Subscriptions().Get(desired[0]) != nil, "only a route supporting dynamic additions should fill spare capacity")

				time.Sleep(m.connectionMonitorDelay)
				synctest.Wait()
				assert.Empty(t, ws.subscriptions.Missing(desired), "the monitor should retry the missing batch")
				assert.Equal(t, len(desired), ws.subscriptions.Len(), "the refreshed route should hold exactly the desired subscriptions")
				current, err := m.GetConnection("requests")
				require.NoError(t, err, "the request route must remain available")
				assert.Same(t, requestConn, current, "the request-only socket should survive the refresh and retry")
				assert.True(t, slices.Contains(m.snapshotManagedConnections(ws), good), "the healthy sibling socket should survive the refresh and retry")
			})
		})
	}

	t.Run("earlier setup failures leave later refreshes available", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.useMultiConnectionManagement = true
		m.features.Subscribe, m.features.Unsubscribe = true, true
		m.setEnabled(true)
		m.setState(connectedState)
		seen := false
		live := &subscription.Subscription{Channel: "live"}
		generator := &websocket{setup: &ConnectionSetup{GenerateSubscriptions: func(context.Context) (subscription.List, error) {
			return nil, errDastardlyReason
		}}, subscriptions: subscription.NewStore()}
		require.NoError(t, generator.subscriptions.Add(live), "the failed generator must start with an active subscription")
		dial := &websocket{setup: &ConnectionSetup{
			GenerateSubscriptions: func(context.Context) (subscription.List, error) { return subscription.List{{Channel: "new"}}, nil },
			Connector:             func(context.Context, Connection) error { return ErrNotConnected },
		}, subscriptions: subscription.NewStore()}
		healthy := &websocket{setup: &ConnectionSetup{GenerateSubscriptions: func(context.Context) (subscription.List, error) {
			seen = true
			return nil, nil
		}}}
		m.connectionManager = []*websocket{generator, dial, healthy}
		err := m.FlushChannels(t.Context())
		assert.ErrorIs(t, err, errDastardlyReason, "the generator error should be reported")
		assert.ErrorIs(t, err, ErrNotConnected, "the failed dial should also be reported")
		assert.Same(t, live, generator.subscriptions.Get(live), "a failed generator should preserve the active subscription")
		assert.True(t, seen, "the later healthy setup should still refresh")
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

	// An unchanged subscription set needs no dial when dynamic additions are unavailable.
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
			name:               "fatal connection error is isolated to its setup",
			generationError:    ErrSubscriptionPartial,
			connector:          func(context.Context, Connection) error { return errDastardlyReason },
			wantErrs:           []error{ErrSubscriptionPartial, errDastardlyReason, common.ErrFatal},
			flushesLaterSetups: true,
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
			name              string
			refuseReplacement bool
			otherGenErr       error // Returned by the later setup's generator during the flush
			droppedGenErr     error // Returned with the reconnected setup's subscriptions during the flush
			droppedSubErr     error // Returned by the reconnected setup's subscriber during the flush
			errIs             error
		}{
			{name: "clean flush"},
			{name: "flush recovers a pending dial", refuseReplacement: true},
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
							Connector: func(ctx context.Context, conn Connection) error {
								if filter == "dropped" && tc.refuseReplacement && dropped.Load() {
									return errDastardlyReason
								}
								return conn.Dial(ctx, dialer, nil, nil)
							},
							GenerateSubscriptions: func(context.Context) (subscription.List, error) {
								if filter == "dropped" && dropped.Load() && !tc.refuseReplacement {
									// A complete empty list would remove the feed and end the outage.
									return nil, ErrSubscriptionPartial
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
					dropped.Store(true) // Leave this setup without a connection until the flush.
					dropSocket := func() {
						conn, err := ws.GetConnection("dropped")
						require.NoError(t, err, "the route must have an active socket before the fault")
						socket, ok := conn.(*connection)
						require.True(t, ok, "the route must use a managed connection")
						require.NoError(t, socket.Connection.Close(), "closing the transport must fault the reader")
					}
					dropSocket()
					lost, restored := reports()
					require.ElementsMatch(t, []any{"dropped"}, lost, "only the disconnected setup must be reported lost")
					require.Empty(t, restored, "a setup without a replacement must stay down")

					time.Sleep(10 * time.Second)
					dropped.Store(false)
					flushing.Store(true)
					require.ErrorIs(t, ws.FlushChannels(t.Context()), tc.errIs, "FlushChannels must return the expected error")
					flushing.Store(false)
					if tc.droppedSubErr != nil {
						assert.Empty(t, drainReports(ws), "a refused subscription should remain down")
						require.NoError(t, ws.FlushChannels(t.Context()), "the next flush must restore the missing subscription")
					}
					require.Len(t, ws.DataHandler.C, 1, "one restore must be queued straight after the flush")
					up := requireConnectionReport[ConnectionRestored](t, ws)
					assert.Equal(t, "dropped", up.MessageFilter, "the flush should report the setup it reconnected")
					assert.Equal(t, 10*time.Second, up.Downtime, "the restore should count the time the setup was down")

					dropSocket()
					lost, restored = reports()
					assert.ElementsMatch(t, []any{"dropped"}, lost, "only the disconnected setup should be reported lost again")
					assert.ElementsMatch(t, []any{"dropped"}, restored, "only the recovered setup should be reported restored again")
				})
			})
		}
	})
}

func TestRefreshManagedSubscriptions(t *testing.T) {
	t.Parallel()
	for _, partial := range []bool{true, false} {
		t.Run(fmt.Sprintf("lost feed omitted from partial list %t", partial), func(t *testing.T) {
			t.Parallel()
			m := NewManager()
			ws := &websocket{setup: &ConnectionSetup{}, subscriptions: subscription.NewStore()}
			lost := subscription.List{{Channel: "orders"}}
			require.NoError(t, m.reportManagedConnectionLost(t.Context(), ws, ConnectionLost{Subscriptions: lost, Err: errConnectionFault}), "loss must be recorded")
			requireConnectionReport[ConnectionLost](t, m)
			require.NoError(t, m.refreshManagedSubscriptions(t.Context(), ws, nil, partial), "empty refresh must succeed")
			assert.Equal(t, partial, !ws.downSince.IsZero(), "only an incomplete list should leave the outage open")
			assert.Equal(t, partial, ws.lostSubscriptions.Get(lost[0]) != nil, "only an incomplete list should retain the missing feed")
			assert.Empty(t, drainReports(m), "a removed or unavailable feed should not be reported restored")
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

func TestUpdateManagedSubscriptions(t *testing.T) {
	t.Parallel()

	t.Run("direct acknowledgements release and reassign ownership", func(t *testing.T) {
		t.Parallel()
		m, first := newManagedSubscriptionTestManager(t)
		ws := m.connectionManager[0]
		second := &connection{subscriptions: subscription.NewStore()}
		m.trackConnection(second, ws)
		sub := &subscription.Subscription{Channel: "orders"}
		require.ErrorIs(t, m.AddSubscriptions(first, nil, sub), common.ErrNilPointer, "a nil entry must be reported")
		require.Same(t, sub, first.Subscriptions().Get(sub), "the valid entry must still acquire ownership")
		assert.Equal(t, subscription.SubscribingState, sub.State(), "the valid entry should be subscribing")
		require.ErrorIs(t, m.RemoveSubscriptions(second, sub), subscription.ErrNotFound, "a sibling must not remove the first socket's feed")
		require.Same(t, sub, ws.subscriptions.Get(sub), "the subscription must still be held")
		key := &subscription.Subscription{Channel: sub.Channel}
		require.NoError(t, m.UnsubscribeChannels(t.Context(), first, subscription.List{key}), "removal with an equivalent key must succeed")
		assert.Equal(t, subscription.UnsubscribedState, sub.State(), "the held instance should be marked unsubscribed")
		assert.Empty(t, first.Subscriptions().List(), "the socket should release its slot")
		assert.Empty(t, ws.subscriptions.List(), "the setup should release the subscription")
		require.NoError(t, m.SubscribeToChannels(t.Context(), second, subscription.List{sub}), "the feed must be available for subscription on another socket")
		require.Same(t, sub, second.Subscriptions().Get(sub), "the new socket must own the feed")
		assert.Same(t, sub, ws.subscriptions.Get(sub), "the setup should hold the new socket's feed")
	})

	t.Run("late acknowledgements leave the replacement unchanged", func(t *testing.T) {
		t.Parallel()
		m, conn := newManagedSubscriptionTestManager(t)
		original, ok := conn.(*connection)
		require.True(t, ok, "the original socket must be a managed connection")
		original.cancel = func() {}
		ws := m.connectionManager[0]
		sub := &subscription.Subscription{Channel: "orders"}
		require.NoError(t, m.AddSuccessfulSubscriptions(conn, sub), "the original socket must own the subscription")
		_, err := m.retireConnection(ws, conn)
		require.NoError(t, err, "the original socket must retire")
		replacement := &connection{subscriptions: subscription.NewStore()}
		m.trackConnection(replacement, ws)
		require.NoError(t, m.AddSuccessfulSubscriptions(replacement, sub), "the replacement must own the subscription")
		require.ErrorIs(t, m.RemoveSubscriptions(conn, sub), errConnectionNotFound, "a late removal must fail")
		require.ErrorIs(t, m.AddSuccessfulSubscriptions(conn, sub), errConnectionNotFound, "a late addition must fail")
		assert.Equal(t, subscription.SubscribedState, sub.State(), "late acknowledgements should preserve the replacement's state")
		assert.Same(t, sub, ws.subscriptions.Get(sub), "the setup should retain the replacement's subscription")
		assert.Empty(t, m.subscriptions.List(), "late acknowledgements should leave the legacy store empty")
	})

	t.Run("unmanaged acknowledgements use the legacy store", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		conn := &connection{subscriptions: subscription.NewStore()}
		first := &subscription.Subscription{Channel: "orders"}
		second := &subscription.Subscription{Channel: "trades"}
		require.NoError(t, m.AddSuccessfulSubscriptions(conn, first), "an unregistered connection must use the legacy store")
		err := m.AddSuccessfulSubscriptions(conn, first, second)
		assert.ErrorIs(t, err, subscription.ErrDuplicate, "the original duplicate error should be preserved")
		assert.ErrorIs(t, err, subscription.ErrInStateAlready, "the original state error should be preserved")
		assert.Same(t, second, m.subscriptions.Get(second), "legacy registration should continue after a rejected entry")
		assert.Empty(t, conn.Subscriptions().List(), "a legacy socket should leave its own store empty")
	})

	t.Run("NoTrackedSubscriptionsNoOp", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		conn := &fakeConnection{}
		require.NoError(t, m.AddSuccessfulSubscriptions(conn))
	})

	t.Run("RecordsInManagerAndConnectionStores", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.useMultiConnectionManagement = true
		sub := &subscription.Subscription{Channel: "tracked"}
		conn := &fakeConnection{subscriptions: subscription.NewStore()}
		ws := &websocket{setup: &ConnectionSetup{}, subscriptions: subscription.NewStore()}
		m.trackConnection(conn, ws)

		require.NoError(t, m.AddSuccessfulSubscriptions(conn, sub))
		require.NotNil(t, ws.subscriptions.Get(sub), "tracked subscription must be recorded in websocket store")
		require.NotNil(t, conn.subscriptions.Get(sub), "tracked subscription must be recorded in connection store")
		assert.Equal(t, subscription.SubscribedState, sub.State())
	})

	t.Run("ErrorsWhenConnectionStoreIsNil", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.useMultiConnectionManagement = true
		sub := &subscription.Subscription{Channel: "tracked"}
		conn := &fakeConnection{}
		ws := &websocket{setup: &ConnectionSetup{}, subscriptions: subscription.NewStore()}
		m.trackConnection(conn, ws)

		err := m.AddSuccessfulSubscriptions(conn, sub)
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
		m.useMultiConnectionManagement = true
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
		m.useMultiConnectionManagement = true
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

func TestRepackStaticConnections(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		status  int
		delayed bool
	}{
		{status: http.StatusTooManyRequests},
		{status: http.StatusTooManyRequests, delayed: true},
		{status: http.StatusServiceUnavailable},
		{status: http.StatusUnauthorized},
		{status: http.StatusForbidden},
	} {
		t.Run(fmt.Sprintf("upgrade returns %d with delayed slot release %t", tc.status, tc.delayed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var live, rejected atomic.Int64
				free := make(chan struct{})
				release := sync.OnceFunc(func() { close(free) })
				srv, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if rejected.Load() == 1 {
						if tc.delayed {
							rejected.Add(1)
							w.WriteHeader(http.StatusTooManyRequests)
							return
						}
						// The immediate-release venue observes the retired peer before processing its replacement.
						select {
						case <-free:
						case <-time.After(time.Second):
						}
					}
					if live.Load() >= 2 {
						rejected.Add(1)
						w.WriteHeader(tc.status)
						return
					}
					live.Add(1)
					defer func() {
						live.Add(-1)
						release()
					}()
					mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
				}))
				m := newRetryTestManager(t, true, "ws"+srv.URL[len("http"):], dialer)
				m.features.Subscribe = false
				m.trafficTimeout = time.Hour
				ws := m.connectionManager[0]
				ws.setup.MaxSubscriptions = 4
				channels := subscription.List{{Channel: "one"}, {Channel: "two"}, {Channel: "three"}}
				desired := channels[:1]
				ws.setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return desired, nil }
				require.NoError(t, m.Connect(t.Context()), "the first channel must connect")
				desired = channels[:2]
				require.NoError(t, m.FlushChannels(t.Context()), "the second channel must connect")
				desired = channels
				err := m.FlushChannels(t.Context())
				if tc.status != http.StatusTooManyRequests {
					require.ErrorIs(t, err, gws.ErrBadHandshake, "the refresh must report the handshake failure")
					assert.NotErrorIs(t, err, errUpgradeRefused, "the failure should not indicate a socket limit")
					assert.Empty(t, ws.subscriptions.Missing(channels[:2]), "both original feeds should stay live")
					assert.Equal(t, int64(1), rejected.Load(), "the refresh should not attempt a replacement")
					assert.Empty(t, drainReports(m), "no working socket should be retired")
					return
				}
				expectedRejections := 1
				if tc.delayed {
					expectedRejections++
					require.ErrorIs(t, err, errUpgradeRefused, "the venue must refuse the first replacement")
					assert.NotNil(t, ws.subscriptions.Get(channels[1]), "the sibling should keep serving during the refusal")
					time.Sleep(m.connectionMonitorDelay)
					synctest.Wait()
				} else {
					require.NoError(t, err, "the replacement must be admitted after the slot is released")
				}
				conns := m.snapshotManagedConnections(ws)
				require.Len(t, conns, 1, "all three channels must fit on one replacement socket")
				assert.Empty(t, conns[0].Subscriptions().Missing(desired), "the replacement should own all three channels")
				assert.EqualValues(t, expectedRejections, rejected.Load(), "recovery should finish once the venue releases a slot")
				require.NoError(t, m.FlushChannels(t.Context()), "the packed configuration must be stable")
				assert.Same(t, conns[0], m.snapshotManagedConnections(ws)[0], "an identical refresh should preserve the replacement")
			})
		})
	}

	oneEach := [][]string{{"one"}, {"two"}}
	for _, tc := range []struct {
		name       string
		limit      int
		layout     [][]string
		added      []string
		admitted   bool
		unanswered string
		persistent bool
		wantErr    error
		wantHeld   [][]string
		wantRetry  bool
	}{
		{name: "full sockets stay live", limit: 1, layout: oneEach, added: []string{"three"}, wantHeld: [][]string{{"one"}, {"two"}}},
		{name: "another refused upgrade leaves siblings live", limit: 4, layout: oneEach, added: []string{"three"}, persistent: true, wantErr: errUpgradeRefused, wantHeld: [][]string{{"two"}}},
		{name: "an unanswered new channel leaves the live channels on the replacement", limit: 4, layout: oneEach, added: []string{"three"}, admitted: true, unanswered: "three", persistent: true, wantErr: errDastardlyReason, wantHeld: [][]string{{"one", "two"}}},
		{name: "an unanswered live channel is left to the monitor", limit: 4, layout: oneEach, added: []string{"three"}, admitted: true, unanswered: "one", persistent: true, wantErr: errDastardlyReason, wantRetry: true},
		{name: "an unanswered channel of a later retired socket is left to the monitor", limit: 4, layout: oneEach, added: []string{"three"}, admitted: true, unanswered: "two", persistent: true, wantErr: errDastardlyReason, wantHeld: [][]string{{"one"}}, wantRetry: true},
		{name: "a full socket keeps its channels out of the replacement", limit: 4, layout: [][]string{{"four", "five", "six", "seven"}, {"one"}}, added: []string{"two", "three"}, admitted: true, persistent: true, wantHeld: [][]string{{"four", "five", "six", "seven"}, {"one", "two", "three"}}},
		{name: "an exactly full layout is repacked", limit: 3, layout: [][]string{{"one", "two"}, {"three"}}, added: []string{"four", "five", "six"}, admitted: true, persistent: true, wantHeld: [][]string{{"one", "two", "three"}, {"four", "five", "six"}}},
		{name: "an unanswered batch does not stop the batches after it", limit: 2, layout: oneEach, added: []string{"three", "four"}, admitted: true, unanswered: "one", persistent: true, wantErr: errDastardlyReason, wantHeld: [][]string{{"three", "four"}}, wantRetry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				url, dialer, _ := newConnectionCountingServer(t)
				m := newRetryTestManager(t, true, url, dialer)
				ws := m.connectionManager[0]
				ws.setup.MaxSubscriptions = tc.limit
				var desired subscription.List
				for _, channels := range tc.layout {
					var subs subscription.List
					for _, channel := range channels {
						subs = append(subs, &subscription.Subscription{Channel: channel})
					}
					require.NoError(t, m.createConnectAndSubscribe(t.Context(), ws, subs, false), "the original socket must connect")
					desired = append(desired, subs...)
				}
				for _, channel := range tc.added {
					desired = append(desired, &subscription.Subscription{Channel: channel})
				}
				defer cleanupManagedConnectionReaders(t, m, ws)
				var full []Connection
				for _, conn := range m.snapshotManagedConnections(ws) {
					if len(conn.Subscriptions().List()) >= tc.limit {
						full = append(full, conn)
					}
				}
				if tc.admitted {
					ws.setup.Subscriber = func(_ context.Context, conn Connection, subs subscription.List) error {
						for _, sub := range subs {
							if sub.Channel == tc.unanswered {
								return errDastardlyReason
							}
							if err := m.AddSuccessfulSubscriptions(conn, sub); err != nil {
								return err
							}
						}
						return nil
					}
				} else {
					ws.setup.Connector = func(context.Context, Connection) error { return errUpgradeRefused }
				}
				repacked, err := m.repackStaticConnections(t.Context(), ws, desired)
				assert.Equal(t, tc.persistent, repacked, "only a feasible repack may release a socket")
				if tc.wantErr == nil {
					require.NoError(t, err, "a repack the venue accepts or does not need must not error")
				} else {
					require.ErrorIs(t, err, tc.wantErr, "the venue's refusal must reach the caller")
				}
				conns := m.snapshotManagedConnections(ws)
				for _, conn := range full {
					assert.Contains(t, conns, conn, "a full socket should stay live")
				}
				held := make([][]string, 0, len(conns))
				for _, conn := range conns {
					var channels []string
					for _, sub := range conn.Subscriptions().List() {
						channels = append(channels, sub.Channel)
					}
					slices.Sort(channels)
					held = append(held, channels)
				}
				wantHeld := make([][]string, 0, len(tc.wantHeld))
				for _, channels := range tc.wantHeld {
					wantHeld = append(wantHeld, slices.Sorted(slices.Values(channels)))
				}
				assert.ElementsMatch(t, wantHeld, held, "each remaining socket should hold the channels the repack left on it")
				subs := ws.subscriptions.List()
				tracked := make([]string, 0, len(subs))
				for _, sub := range subs {
					tracked = append(tracked, sub.Channel)
				}
				assert.ElementsMatch(t, slices.Concat(tc.wantHeld...), tracked, "the manager should track exactly the channels its sockets hold")
				assert.Equal(t, tc.wantRetry, ws.retry, "the repack should ask the monitor to retry only when a retired channel is missing")
			})
		})
	}
}

func TestScaleConnectionsToSubscriptions(t *testing.T) {
	t.Parallel()

	// Common setup helper
	setup := func(t *testing.T, isMultiConn bool) (*Manager, *websocket) {
		t.Helper()
		m := NewManager()
		m.features.Subscribe, m.features.Unsubscribe = true, true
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

	channelsOf := func(subs subscription.List) []string {
		channels := make([]string, 0, len(subs))
		for _, sub := range subs {
			channels = append(channels, sub.Channel)
		}
		return channels
	}

	t.Run("static refresh subscribes the batches after a refused one", func(t *testing.T) {
		t.Parallel()
		m, ws := setup(t, true)
		m.features.Subscribe, m.features.Unsubscribe = false, false
		m.MaxSubscriptionsPerConnection = 1
		errFirstRefusal, errSecondRefusal := errors.New("first refusal"), errors.New("second refusal")
		refusals := map[string]error{"refused-1": errFirstRefusal, "refused-2": errSecondRefusal}
		ws.setup.Subscriber = func(_ context.Context, c Connection, s subscription.List) error {
			if err := refusals[s[0].Channel]; err != nil {
				return err
			}
			return m.AddSuccessfulSubscriptions(c, s...)
		}
		subs := subscription.List{{Channel: "refused-1"}, {Channel: "refused-2"}, {Channel: "later"}}
		err := m.scaleConnectionsToSubscriptions(t.Context(), ws, subs)
		assert.ErrorIs(t, err, errFirstRefusal, "the first refusal should be reported")
		assert.ErrorIs(t, err, errSecondRefusal, "the second refusal should be reported")
		assert.Equal(t, []string{"later"}, channelsOf(ws.subscriptions.List()), "the batch after the refused ones should still subscribe")
		require.Len(t, ws.connections, 1, "only the later batch's socket must stay open")
		conn, ok := ws.connections[0].(*connection)
		require.True(t, ok, "the later batch's socket must be a managed connection")
		assert.True(t, conn.IsConnected(), "the later batch's socket should stay connected")
		assert.Equal(t, []string{"later"}, channelsOf(conn.Subscriptions().List()), "the remaining socket should carry the later batch")
	})

	t.Run("a static refusal preserves a response pending on an existing empty socket", func(t *testing.T) {
		t.Parallel()
		m, ws := setup(t, true)
		m.features.Subscribe, m.features.Unsubscribe = false, false
		ws.setup.ResponseMaxLimit = 5 * time.Second
		subs := subscription.List{{Channel: "refused"}}
		ws.setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return subs, nil }
		ws.setup.Subscriber = func(context.Context, Connection, subscription.List) error { return errDastardlyReason }
		ws.setup.Handler = func(_ context.Context, c Connection, data []byte) error {
			return c.RequireMatchWithData("pending", data)
		}
		require.ErrorIs(t, m.connectSetup(t.Context(), ws), errDastardlyReason, "the first batch must be refused")
		require.Len(t, ws.connections, 1, "the initial connection must remain available for requests")
		original := ws.connections[0]
		reply, err := original.MatchReturnResponses(t.Context(), "pending", 1)
		require.NoError(t, err, "the original connection must register the pending reply")

		require.ErrorIs(t, m.scaleConnectionsToSubscriptions(t.Context(), ws, subs), errDastardlyReason, "the refresh must report the new refusal")
		current := m.snapshotManagedConnections(ws)
		require.Len(t, current, 1, "only the original socket must remain")
		require.Same(t, original, current[0], "the pending reply must retain its socket")
		require.NoError(t, original.SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("reply")), "the original socket must still accept traffic")
		res := <-reply // MatchReturnResponses enforces ResponseMaxLimit.
		require.NoError(t, res.Err, "the pending match must complete on the original socket")
		assert.Equal(t, [][]byte{[]byte("reply")}, res.Responses, "the caller should receive the peer's response")
	})

	t.Run("static refresh subscribes the batches after a partly refused one", func(t *testing.T) {
		t.Parallel()
		m, ws := setup(t, true)
		m.features.Subscribe, m.features.Unsubscribe = false, false
		m.MaxSubscriptionsPerConnection = 2
		errRefusal := errors.New("refusal")
		ws.setup.Subscriber = func(_ context.Context, c Connection, s subscription.List) error {
			var errs error
			for _, sub := range s {
				if sub.Channel == "refused" {
					errs = common.AppendError(errs, errRefusal)
					continue
				}
				errs = common.AppendError(errs, m.AddSuccessfulSubscriptions(c, sub))
			}
			return errs
		}
		err := m.scaleConnectionsToSubscriptions(t.Context(), ws, subscription.List{{Channel: "accepted"}, {Channel: "refused"}, {Channel: "later"}})
		assert.ErrorIs(t, err, errRefusal, "the refusal should be reported")
		assert.ElementsMatch(t, []string{"accepted", "later"}, channelsOf(ws.subscriptions.List()), "the batch after the partly refused one should still subscribe")
		assert.Len(t, ws.connections, 2, "the partly accepted batch's socket should stay beside the later batch's")
		connected := make(map[string]bool)
		for _, c := range ws.connections {
			conn, ok := c.(*connection)
			require.True(t, ok, "each socket must be a managed connection")
			for _, sub := range conn.Subscriptions().List() {
				connected[sub.Channel] = conn.IsConnected()
			}
		}
		assert.Equal(t, map[string]bool{"accepted": true, "later": true}, connected, "each accepted channel should stay on a connected socket")
	})

	t.Run("static refresh stops at a failed dial", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			size int
		}{{"one channel a socket", 1}, {"two channels a socket", 2}} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				m, ws := setup(t, true)
				m.features.Subscribe, m.features.Unsubscribe = false, false
				m.MaxSubscriptionsPerConnection = tc.size
				connect := ws.setup.Connector
				var dials int
				var refused *connection
				ws.setup.Connector = func(ctx context.Context, c Connection) error {
					dials++
					if dials == 1 {
						refused, _ = c.(*connection)
						return connect(ctx, c)
					}
					if assert.NotNil(t, refused, "the first dial should be a managed connection") {
						err := refused.Connection.WriteControl(gws.PingMessage, nil, time.Time{})
						assert.ErrorIs(t, err, net.ErrClosed, "the refused batch's socket should be closed before the next dial")
					}
					return errDastardlyReason
				}
				errRefusal := errors.New("refusal")
				ws.setup.Subscriber = func(context.Context, Connection, subscription.List) error {
					return errRefusal
				}
				channels := []string{"refused", "undialled", "never dialled"}
				subs := make(subscription.List, 0, len(channels)*tc.size)
				for _, channel := range channels {
					for i := range tc.size {
						subs = append(subs, &subscription.Subscription{Channel: fmt.Sprintf("%s %d", channel, i)})
					}
				}
				err := m.scaleConnectionsToSubscriptions(t.Context(), ws, subs)
				assert.ErrorIs(t, err, common.ErrFatal, "the failed dial should be reported as fatal")
				assert.ErrorIs(t, err, errDastardlyReason, "the failed dial's cause should be reported")
				assert.ErrorIs(t, err, errRefusal, "the refusal before the failed dial should be reported")
				assert.Equal(t, 2, dials, "no batch should be dialled after a failed dial")
				assert.Empty(t, ws.connections, "no socket should be left registered")
				assert.Zero(t, ws.subscriptions.Len(), "no subscription should be recorded")
			})
		}
	})

	t.Run("refresh with subscribe support stops at a refused batch", func(t *testing.T) {
		t.Parallel()
		m, ws := setup(t, true)
		m.MaxSubscriptionsPerConnection = 1
		var attempts []string
		ws.setup.Subscriber = func(_ context.Context, c Connection, s subscription.List) error {
			attempts = append(attempts, s[0].Channel)
			if s[0].Channel == "refused" {
				return errDastardlyReason
			}
			return m.AddSuccessfulSubscriptions(c, s...)
		}
		err := m.scaleConnectionsToSubscriptions(t.Context(), ws, subscription.List{{Channel: "refused"}, {Channel: "later"}})
		assert.ErrorIs(t, err, errDastardlyReason, "the refusal should be reported")
		assert.Equal(t, []string{"refused"}, attempts, "no batch should be subscribed after the refused one")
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
		m.useMultiConnectionManagement = true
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
		m.useMultiConnectionManagement = true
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
		m.useMultiConnectionManagement = true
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
}

func TestCloseEmptyConnections(t *testing.T) {
	t.Parallel()

	t.Run("acknowledgement during cleanup retains its socket", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		m.useMultiConnectionManagement = true
		ws := &websocket{subscriptions: subscription.NewStore()}
		first := &fakeConnection{subscriptions: subscription.NewStore()}
		second := &fakeConnection{subscriptions: subscription.NewStore()}
		m.trackConnection(first, ws)
		m.trackConnection(second, ws)
		accepted := &subscription.Subscription{Channel: "accepted"}
		second.subscriptionsHook = func() {
			require.NoError(t, m.AddSuccessfulSubscriptions(first, accepted), "the first socket must accept its channel")
		}

		m.closeEmptyConnections(ws)

		require.Equal(t, []Connection{first}, ws.connections, "the acknowledged socket must remain managed")
		assert.False(t, first.shutdownCalled, "the acknowledged socket should remain open")
		assert.True(t, second.shutdownCalled, "the empty socket should close")
		assert.Same(t, ws, m.connections[first], "the acknowledged socket should remain registered")
		assert.Same(t, accepted, first.subscriptions.Get(accepted), "the acknowledged socket should retain its channel")
		assert.Same(t, accepted, ws.subscriptions.Get(accepted), "the setup should retain the acknowledged channel")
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

		m.closeEmptyConnections(ws)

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

		m.closeEmptyConnections(ws)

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

	for _, rejected := range []bool{false, true} {
		t.Run(fmt.Sprintf("sibling fails during book request with rejection %t", rejected), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				url, dialer, _ := newConnectionCountingServer(t)
				m := newRetryTestManager(t, true, url, dialer)
				m.MaxSubscriptionsPerConnection = 1
				ws := m.connectionManager[0]
				desired := subscription.List{{Channel: "book"}, {Channel: "ticker"}}
				ws.setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) { return desired.Clone(), nil }
				ws.setup.Unsubscriber = func(_ context.Context, conn Connection, subs subscription.List) error {
					return m.RemoveSubscriptions(conn, subs...)
				}
				require.NoError(t, m.Connect(t.Context()), "both connections must open")
				conns := m.snapshotManagedConnections(ws)
				require.Len(t, conns, 2, "each feed must have its own connection")
				book := conns[0].Subscriptions().Get(desired[0])
				require.NotNil(t, book, "the first socket must own the book")
				var requests []Connection
				ws.setup.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
					if subs[0].Channel == "book" {
						requests = append(requests, conn)
					}
					if conn == conns[0] {
						// The book request has been sent but its acknowledgement has not arrived.
						sibling, ok := conns[1].(*connection)
						require.True(t, ok, "the ticker must use a managed connection")
						sibling.connected.Store(false)
						require.NoError(t, m.repairManagedConnections(ctx, false), "repair must restore the ticker independently")
						assert.NotNil(t, ws.subscriptions.Get(desired[1]), "the ticker should already be restored")
						assert.Len(t, requests, 1, "repair should not send a second book request")
						if rejected {
							return errSubscriptionRejected
						}
					}
					return m.AddSuccessfulSubscriptions(conn, subs...)
				}
				err := m.ResubscribeFromConnection(t.Context(), conns[0], subscription.List{book})
				if rejected {
					require.ErrorIs(t, err, errSubscriptionRejected, "the rejection must reach the caller")
				} else {
					require.NoError(t, err, "the original socket must complete its request")
				}
				require.NoError(t, m.repairManagedConnections(t.Context(), true), "the monitor must recheck the deferred book")
				require.NotEmpty(t, requests, "the book must have been requested")
				if rejected {
					require.Len(t, requests, 2, "a rejected book must be retried")
				} else {
					assert.Len(t, requests, 1, "an accepted book should stay on its original socket")
				}
				held := ws.subscriptions.Get(desired[0])
				require.NotNil(t, held, "the book must be restored")
				assert.Same(t, held, requests[len(requests)-1].Subscriptions().Get(desired[0]), "only the successful socket should own the book")
				assert.False(t, ws.retry, "the setup should have no work left")
			})
		})
	}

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
}

func TestSubscribeToConnection(t *testing.T) {
	t.Parallel()

	t.Run("a sibling takes the feed before the subscriber returns", func(t *testing.T) {
		t.Parallel()
		m, conn := newManagedSubscriptionTestManager(t)
		ws := m.connectionManager[0]
		other := &connection{subscriptions: subscription.NewStore()}
		m.trackConnection(other, ws)
		ws.setup.Subscriber = func(_ context.Context, c Connection, subs subscription.List) error {
			require.NoError(t, m.AddSuccessfulSubscriptions(c, subs...), "the first socket must take the feed")
			require.NoError(t, m.RemoveSubscriptions(c, subs...), "the first socket must release the feed")
			return m.AddSuccessfulSubscriptions(other, subs.Clone()...)
		}
		_, err := m.subscribeToConnection(t.Context(), conn, subscription.List{{Channel: "book"}})
		require.NoError(t, err, "the subscriber must complete")
		assert.Empty(t, conn.Subscriptions().List(), "the callback should not reclaim the book")
		assert.Len(t, other.Subscriptions().List(), 1, "the sibling should keep the book")
	})

	t.Run("retirement after acknowledgement preserves the empty socket store", func(t *testing.T) {
		t.Parallel()
		m, conn := newManagedSubscriptionTestManager(t)
		ws := m.connectionManager[0]
		ws.setup.Subscriber = func(_ context.Context, conn Connection, subs subscription.List) error {
			if err := m.AddSuccessfulSubscriptions(conn, subs...); err != nil {
				return err
			}
			_, err := m.retireConnection(ws, conn)
			return err
		}
		_, err := m.subscribeToConnection(t.Context(), conn, subscription.List{{Channel: "orders"}})
		require.ErrorIs(t, err, errConnectionNotFound, "a subscription on a retired socket must fail")
		assert.Empty(t, conn.Subscriptions().List(), "returning from the subscriber should not recreate the retired ownership")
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
	m.features.Subscribe, m.features.Unsubscribe = true, true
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
	require.NoError(t, mgr.createConnectAndSubscribe(t.Context(), ws, subs, true), "createConnectAndSubscribe must succeed when the subscriber registers copies")
	require.Len(t, ws.connections, 1, "connection must be tracked by websocket")
	assert.Equal(t, len(subs), ws.connections[0].Subscriptions().Len(), "connection store should record the copies the subscriber registered")
}
