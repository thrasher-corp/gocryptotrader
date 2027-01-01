package websocket

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/log"
)

// Public subscription errors
var (
	ErrSubscriptionFailure = errors.New("subscription failure")
	// ErrSubscriptionPartial reports degraded multi-connection generation. Returned
	// subscriptions must remain complete for removals because refresh treats the list as authoritative.
	ErrSubscriptionPartial     = errors.New("partial subscription generation")
	ErrSubscriptionsNotAdded   = errors.New("subscriptions not added")
	ErrSubscriptionsNotRemoved = errors.New("subscriptions not removed")
)

// Public subscription errors
var (
	errSubscriptionsExceedsLimit = errors.New("subscriptions exceeds limit")
	errConnectionNotFound        = errors.New("connection not found")
	errSetupSubscribesNothing    = errors.New("connection setup does not subscribe")
	errSetupUnsubscribesNothing  = errors.New("connection setup does not unsubscribe")
	errSetupNeedsAuthentication  = errors.New("connection setup needs authenticated endpoints")
)

// UnsubscribeChannels unsubscribes from a list of websocket channel
// On a managed connection the subscriptions are also removed from the connection's store
func (m *Manager) UnsubscribeChannels(ctx context.Context, conn Connection, channels subscription.List) error {
	if _, ok := m.managedWebsocket(conn); ok && len(channels) != 0 {
		store := conn.Subscriptions()
		if err := common.NilGuard(store); err != nil {
			return fmt.Errorf("websocket connection %w", err)
		}
		return m.unsubscribeAndRelease(ctx, conn, store, channels)
	}
	return m.unsubscribeWithoutReleasing(ctx, conn, channels)
}

// unsubscribeWithoutReleasing unsubscribes from a list of websocket channels without updating the connection's store
func (m *Manager) unsubscribeWithoutReleasing(ctx context.Context, conn Connection, channels subscription.List) error {
	if len(channels) == 0 {
		return nil // No channels to unsubscribe from is not an error
	}

	if m.useMultiConnectionManagement {
		if err := common.NilGuard(conn); err != nil {
			return err
		}
		ws, ok := m.managedWebsocket(conn)
		if !ok {
			return fmt.Errorf("%w: %q", errConnectionNotFound, conn.GetURL())
		}
		return m.unsubscribe(ws.subscriptions, channels, func(channels subscription.List) error {
			return ws.setup.Unsubscriber(ctx, conn, channels)
		})
	}

	if m.Unsubscriber == nil {
		return fmt.Errorf("%w: Global Unsubscriber not set", common.ErrNilPointer)
	}

	return m.unsubscribe(m.subscriptions, channels, func(channels subscription.List) error {
		return m.Unsubscriber(channels)
	})
}

func (m *Manager) unsubscribe(store *subscription.Store, channels subscription.List, unsub func(channels subscription.List) error) error {
	if store == nil {
		return nil // No channels to unsubscribe from is not an error
	}
	for _, s := range channels {
		if store.Get(s) == nil {
			return fmt.Errorf("%w: %s", subscription.ErrNotFound, s)
		}
	}
	return unsub(channels)
}

func (m *Manager) managedWebsocket(conn Connection) (*websocket, bool) {
	if conn == nil {
		return nil, false
	}
	m.connectionManagerMu.RLock()
	defer m.connectionManagerMu.RUnlock()
	ws := m.connections[conn]
	return ws, ws != nil
}

func (m *Manager) subscriptionStore(conn Connection) *subscription.Store {
	m.connectionManagerMu.RLock()
	defer m.connectionManagerMu.RUnlock()
	if ws, ok := m.connections[conn]; ok && conn != nil {
		return ws.subscriptions
	}
	return m.subscriptions
}

func (m *Manager) initSubscriptionStore(conn Connection) *subscription.Store {
	m.connectionManagerMu.Lock()
	defer m.connectionManagerMu.Unlock()
	if ws, ok := m.connections[conn]; ok && conn != nil {
		if ws.subscriptions == nil {
			ws.subscriptions = subscription.NewStore()
		}
		return ws.subscriptions
	}
	if m.subscriptions == nil {
		m.subscriptions = subscription.NewStore()
	}
	return m.subscriptions
}

// ResubscribeToChannel resubscribes to channel
// Sets state to Resubscribing, and exchanges which want to maintain a lock on it can respect this state and not RemoveSubscription
// Errors if subscription is already subscribing
// Unlike UnsubscribeChannels and SubscribeToChannels, it leaves a managed connection's store as it is, because the subscription stays on that connection,
// even when it fails, as another resubscribe of the subscription can still be waiting on its subscribe
func (m *Manager) ResubscribeToChannel(ctx context.Context, conn Connection, s *subscription.Subscription) error {
	l := subscription.List{s}
	if err := s.SetState(subscription.ResubscribingState); err != nil {
		return fmt.Errorf("%w: %s", err, s)
	}
	if err := m.unsubscribeWithoutReleasing(ctx, conn, l); err != nil {
		return err
	}
	return m.subscribeWithoutRecording(ctx, conn, l)
}

// SubscribeToChannels subscribes to websocket channels using the exchange specific Subscriber method
// Errors are returned for duplicates or exceeding max Subscriptions
// On a managed connection the subscriptions are also added to the connection's store, which counts against its limit
func (m *Manager) SubscribeToChannels(ctx context.Context, conn Connection, subs subscription.List) error {
	if _, ok := m.managedWebsocket(conn); ok {
		store := conn.Subscriptions()
		if err := common.NilGuard(store); err != nil {
			return fmt.Errorf("websocket connection %w", err)
		}
		return m.subscribeAndRecord(ctx, conn, store, subs)
	}
	return m.subscribeWithoutRecording(ctx, conn, subs)
}

// subscribeWithoutRecording subscribes to websocket channels without updating the connection's store
func (m *Manager) subscribeWithoutRecording(ctx context.Context, conn Connection, subs subscription.List) error {
	if slices.Contains(subs, nil) {
		return fmt.Errorf("%w: List parameter contains an nil element", common.ErrNilPointer)
	}
	if err := m.checkSubscriptions(conn, subs); err != nil {
		return err
	}

	if ws, ok := m.managedWebsocket(conn); ok {
		return ws.setup.Subscriber(ctx, conn, subs)
	}

	if m.Subscriber == nil {
		return fmt.Errorf("%w: Global Subscriber not set", common.ErrNilPointer)
	}

	if err := m.Subscriber(subs); err != nil {
		return fmt.Errorf("%w: %w", ErrSubscriptionFailure, err)
	}
	return nil
}

// AddSubscriptions adds subscriptions to the subscription store
// Sets state to Subscribing unless the state is already set
func (m *Manager) AddSubscriptions(conn Connection, subs ...*subscription.Subscription) error {
	if m == nil {
		return fmt.Errorf("%w: AddSubscriptions called on nil Websocket", common.ErrNilPointer)
	}
	subscriptionStore := m.initSubscriptionStore(conn)
	var errs error
	for _, s := range subs {
		if s.State() == subscription.InactiveState {
			if err := s.SetState(subscription.SubscribingState); err != nil {
				errs = common.AppendError(errs, fmt.Errorf("%w: %s", err, s))
			}
		}
		if err := subscriptionStore.Add(s); err != nil {
			errs = common.AppendError(errs, err)
		}
	}
	return errs
}

// AddSuccessfulSubscriptions marks subscriptions as subscribed and adds them to the subscription store
func (m *Manager) AddSuccessfulSubscriptions(conn Connection, subs ...*subscription.Subscription) error {
	if m == nil {
		return fmt.Errorf("%w: AddSuccessfulSubscriptions called on nil Websocket", common.ErrNilPointer)
	}
	subscriptionStore := m.initSubscriptionStore(conn)

	var errs error
	for _, s := range subs {
		if err := s.SetState(subscription.SubscribedState); err != nil {
			errs = common.AppendError(errs, fmt.Errorf("%w: %s", err, s))
		}
		if err := subscriptionStore.Add(s); err != nil {
			errs = common.AppendError(errs, err)
		}
	}
	return errs
}

// RemoveSubscriptions removes subscriptions from the subscription list and sets the status to Unsubscribed
func (m *Manager) RemoveSubscriptions(conn Connection, subs ...*subscription.Subscription) error {
	if m == nil {
		return fmt.Errorf("%w: RemoveSubscriptions called on nil Websocket", common.ErrNilPointer)
	}
	subscriptionStore := m.subscriptionStore(conn)

	if subscriptionStore == nil {
		return fmt.Errorf("%w: RemoveSubscriptions called on uninitialised Websocket", common.ErrNilPointer)
	}

	var errs error
	for _, s := range subs {
		if err := s.SetState(subscription.UnsubscribedState); err != nil {
			errs = common.AppendError(errs, fmt.Errorf("%w: %s", err, s))
		}
		if err := subscriptionStore.Remove(s); err != nil {
			errs = common.AppendError(errs, err)
		}
	}
	return errs
}

// GetSubscription returns a subscription at the key provided
// returns nil if no subscription is at that key or the key is nil
// Keys can implement subscription.MatchableKey in order to provide custom matching logic
func (m *Manager) GetSubscription(key any) *subscription.Subscription {
	if m == nil || key == nil {
		return nil
	}
	for _, ws := range m.snapshotConnectionManager() {
		m.connectionManagerMu.RLock()
		store := ws.subscriptions
		var sub *subscription.Subscription
		if store != nil {
			sub = store.Get(key)
		}
		m.connectionManagerMu.RUnlock()
		if sub != nil {
			return sub
		}
	}
	if store := m.subscriptionStore(nil); store != nil {
		return store.Get(key)
	}
	return nil
}

// GetSubscriptions returns a new slice of the subscriptions
func (m *Manager) GetSubscriptions() subscription.List {
	if m == nil {
		return nil
	}
	var subs subscription.List
	for _, ws := range m.snapshotConnectionManager() {
		m.connectionManagerMu.RLock()
		store := ws.subscriptions
		if store != nil {
			subs = append(subs, store.List()...)
		}
		m.connectionManagerMu.RUnlock()
	}
	if store := m.subscriptionStore(nil); store != nil {
		subs = append(subs, store.List()...)
	}
	return subs
}

// checkSubscriptions checks subscriptions against the max subscription limit and if the subscription already exists
// The subscription state is not considered when counting existing subscriptions
func (m *Manager) checkSubscriptions(conn Connection, subs subscription.List) error {
	var subscriptionStore, capacityStore *subscription.Store
	maxSubs := m.MaxSubscriptionsPerConnection
	if ws, ok := m.managedWebsocket(conn); ok {
		if ws.subscriptions == nil {
			return fmt.Errorf("%w: Websocket.subscriptions", common.ErrNilPointer)
		}
		var connSubStore *subscription.Store
		for _, c := range m.snapshotManagedConnections(ws) { // ensure connection is actually managed
			if c == conn {
				connSubStore = c.Subscriptions()
				break
			}
		}
		if connSubStore == nil {
			return fmt.Errorf("%w: connection subscription store not found", common.ErrNilPointer)
		}
		subscriptionStore = ws.subscriptions
		capacityStore = connSubStore
		maxSubs = m.maxSubscriptions(ws)
	} else {
		subscriptionStore = m.subscriptionStore(nil)
		if subscriptionStore == nil {
			return fmt.Errorf("%w: Websocket.subscriptions", common.ErrNilPointer)
		}
		capacityStore = subscriptionStore
	}

	if maxSubs > 0 {
		usedCapacity, incoming := capacityStore.Len(), len(subs)
		if usedCapacity+incoming > maxSubs {
			// A resubscribe can leave the subscription in the store that is counted, so it already takes up capacity
			incoming = 0
			for _, s := range subs {
				if capacityStore.Get(s) != s {
					incoming++
				}
			}
		}
		if usedCapacity+incoming > maxSubs {
			return fmt.Errorf("%w: current subscriptions: %v, incoming subscriptions: %v, max subscriptions per connection: %v",
				errSubscriptionsExceedsLimit,
				usedCapacity,
				incoming,
				maxSubs)
		}
	}

	for _, s := range subs {
		if s.State() == subscription.ResubscribingState {
			continue
		}
		if found := subscriptionStore.Get(s); found != nil {
			return fmt.Errorf("%w: %s", subscription.ErrDuplicate, s)
		}
	}

	return nil
}

// FlushChannels flushes channel subscriptions when there is a pair/asset change
func (m *Manager) FlushChannels(ctx context.Context) error {
	m.m.Lock()
	defer m.m.Unlock()
	return m.flushChannels(ctx)
}

func (m *Manager) flushChannels(ctx context.Context) error {
	if !m.IsEnabled() {
		return fmt.Errorf("%s %w", m.exchangeName, ErrWebsocketNotEnabled)
	}

	if !m.IsConnected() {
		return fmt.Errorf("%s %w", m.exchangeName, ErrNotConnected)
	}

	// If the exchange does not support subscribing and or unsubscribing the full connection needs to be flushed to
	// maintain consistency.
	if !m.features.Subscribe || !m.features.Unsubscribe {
		if err := m.shutdown(); err != nil {
			return err
		}
		return m.connect(ctx)
	}

	if !m.useMultiConnectionManagement {
		newSubs, err := m.GenerateSubs(ctx)
		if err != nil {
			return err
		}
		return m.updateChannelSubscriptions(ctx, m.subscriptions, newSubs)
	}

	// A flush can connect a setup that a reconnect left without connections after an outage
	defer m.reportConnectionsRestored(ctx)

	var subscriptionError error
	for i, ws := range m.snapshotConnectionManager() {
		// A cancelled flush leaves the setups it has not reached as they are
		if err := ctx.Err(); err != nil {
			return common.AppendError(subscriptionError, err)
		}
		if ws.setup.GenerateSubscriptions == nil || !m.canUseSetup(ws.setup) {
			continue
		}
		unconnected := len(m.snapshotManagedConnections(ws)) == 0
		if ws.setup.Optional && unconnected && time.Now().Before(ws.retryAt) {
			continue // The connection monitor retries it when due
		}

		newSubs, err := ws.setup.GenerateSubscriptions(ctx)
		var fatalErr error
		subscriptionError, fatalErr = collectSubscriptionGenerationError(subscriptionError, err)
		if fatalErr != nil {
			if !ws.setup.Optional {
				return common.AppendError(subscriptionError, fatalErr)
			}
			// The other setups are flushed whatever becomes of an optional one
			if unconnected {
				log.Warnln(log.WebsocketMgr, m.optionalSetupFailed(i, ws, fatalErr))
			} else {
				subscriptionError = common.AppendError(subscriptionError, fatalErr)
			}
			continue
		}

		// Case if there is nothing to unsubscribe from and the connection is nil
		if len(newSubs) == 0 && unconnected && !ws.setup.SubscriptionsNotRequired {
			continue
		}

		err = m.scaleConnectionsToSubscriptions(ctx, ws, newSubs)
		if !ws.setup.Optional {
			if err == nil {
				continue
			}
			// A failed login must not stop later setups from flushing
			if errors.Is(err, errFailedToAuthenticate) {
				subscriptionError = common.AppendError(subscriptionError, err)
				continue
			}
			// Subscriptions refused on one setup's connections leave the other setups to flush, as setups can share a
			// venue's subscription limit; a fatal error, such as a connection that cannot be made, ends the flush
			if errors.Is(err, common.ErrFatal) {
				return common.AppendError(subscriptionError, err)
			}
			subscriptionError = common.AppendError(subscriptionError, fmt.Errorf("subscription error on [conn:%d] [URL:%s]: %w ", i+1, ws.setup.URL, err))
			continue
		}
		if unconnected && errors.Is(err, common.ErrFatal) {
			log.Warnln(log.WebsocketMgr, m.optionalSetupFailed(i, ws, err))
			continue
		}
		if unconnected && len(m.snapshotManagedConnections(ws)) != 0 {
			ws.retryFailures, ws.retryAt = 0, time.Time{}
		}
		subscriptionError = common.AppendError(subscriptionError, err)
	}
	return subscriptionError
}

// SubscribeToSetup subscribes to subscriptions on the connections of the setup with the given message filter, using
// their spare capacity before dialling new connections, for subscriptions made at runtime under multi-connection
// management. Expand subscription templates before calling it: when a subscriber returns an error for a connection,
// copies the subscriber registered in place of the subscriptions passed in can be left off that connection. An
// AuthenticatedOnly setup is refused while authenticated endpoints cannot be used
func (m *Manager) SubscribeToSetup(ctx context.Context, messageFilter any, subs subscription.List) error {
	if slices.Contains(subs, nil) {
		return fmt.Errorf("%w: List parameter contains an nil element", common.ErrNilPointer)
	}
	m.m.Lock()
	defer m.m.Unlock()
	ws, err := m.connectedSetup(messageFilter)
	if err != nil {
		return err
	}
	// Subscribing can connect a setup that was reported lost, as a flush can
	defer m.reportConnectionsRestored(ctx)
	if ws.setup.Subscriber == nil {
		return fmt.Errorf("%s: %w: message filter '%v'", m.exchangeName, errSetupSubscribesNothing, messageFilter)
	}
	if !m.canUseSetup(ws.setup) {
		return fmt.Errorf("%s: %w: message filter '%v'", m.exchangeName, errSetupNeedsAuthentication, messageFilter)
	}
	if len(subs) == 0 {
		return nil
	}
	// Refused before any is sent, as a connection may be dialled for them
	if _, err := subscription.NewStoreFromList(subs); err != nil {
		return err
	}
	for _, s := range subs {
		if ws.subscriptions.Get(s) != nil {
			return fmt.Errorf("%w: %s", subscription.ErrDuplicate, s)
		}
	}
	unconnected := len(m.snapshotManagedConnections(ws)) == 0
	if ws.setup.Optional && unconnected && time.Now().Before(ws.retryAt) {
		return fmt.Errorf("%s websocket: %w: optional connection [URL:%s] is retried at %s", m.exchangeName, ErrNotConnected, ws.setup.URL, ws.retryAt)
	}
	i := slices.Index(m.snapshotConnectionManager(), ws)
	var recoveryErr error
	if ws.setup.Optional && unconnected && ws.retryFailures != 0 {
		// A failed setup is reconnected with its generated subscriptions, as the connection monitor's retry would; the
		// monitor retries only a setup without connections, so it would not add them once a connection is dialled here
		var fatalErr error
		if _, recoveryErr, fatalErr = m.connectSetup(ctx, i, ws); fatalErr != nil {
			return common.AppendError(recoveryErr, m.optionalSetupFailed(i, ws, fatalErr))
		}
		if len(m.snapshotManagedConnections(ws)) != 0 {
			ws.retryFailures, ws.retryAt = 0, time.Time{}
		}
		subs = slices.DeleteFunc(slices.Clone(subs), func(s *subscription.Subscription) bool { return ws.subscriptions.Get(s) != nil })
		if len(subs) == 0 {
			return recoveryErr
		}
		unconnected = len(m.snapshotManagedConnections(ws)) == 0
	}
	err = m.subscribeToSetup(ctx, ws, subs)
	if ws.setup.Optional && unconnected {
		if errors.Is(err, common.ErrFatal) {
			return common.AppendError(recoveryErr, m.optionalSetupFailed(i, ws, err))
		}
		if len(m.snapshotManagedConnections(ws)) != 0 {
			ws.retryFailures, ws.retryAt = 0, time.Time{}
		}
	}
	return common.AppendError(recoveryErr, err)
}

// UnsubscribeFromSetup unsubscribes from subscriptions held by the setup with the given message filter, for
// subscriptions removed at runtime under multi-connection management. Connections that are idle then are closed, but a
// setup whose subscriptions are not required keeps one. None is closed if one that already had no subscriptions is lost
func (m *Manager) UnsubscribeFromSetup(ctx context.Context, messageFilter any, subs subscription.List) error {
	if slices.Contains(subs, nil) {
		return fmt.Errorf("%w: List parameter contains an nil element", common.ErrNilPointer)
	}
	m.m.Lock()
	defer m.m.Unlock()
	ws, err := m.connectedSetup(messageFilter)
	if err != nil {
		return err
	}
	if ws.setup.Unsubscriber == nil {
		return fmt.Errorf("%s: %w: message filter '%v'", m.exchangeName, errSetupUnsubscribesNothing, messageFilter)
	}
	if len(subs) == 0 {
		return nil
	}
	// Refused before any is sent
	if _, err := subscription.NewStoreFromList(subs); err != nil {
		return err
	}
	for _, s := range subs {
		if ws.subscriptions.Get(s) == nil {
			return fmt.Errorf("%w: %s", subscription.ErrNotFound, s)
		}
	}
	idle := slices.DeleteFunc(m.snapshotManagedConnections(ws), func(conn Connection) bool { return conn.Subscriptions().Len() != 0 })
	if err := m.unsubscribeFromSetup(ctx, ws, subs); err != nil {
		return err
	}
	// A lost connection that was already idle may never have got the subscriptions it was dialled for. The connection
	// monitor reconnects its setup, but ignores the loss of a connection closed here
	if slices.ContainsFunc(idle, isLost) {
		return nil
	}
	// Closing a lost connection can restore a setup that was reported lost
	defer m.reportConnectionsRestored(ctx)
	return m.closeIdleConnections(ctx, ws, func(resubscribing *subscription.Store) subscription.List {
		_, others := resubscribing.Diff(subs)
		return others
	})
}

// connectedSetup returns the setup with the given message filter while the manager is connected; the caller must hold
// m.m
func (m *Manager) connectedSetup(messageFilter any) (*websocket, error) {
	if !m.useMultiConnectionManagement {
		return nil, fmt.Errorf("%s: multi connection management not enabled %w", m.exchangeName, errCannotObtainOutboundConnection)
	}
	if !m.IsEnabled() {
		return nil, fmt.Errorf("%s %w", m.exchangeName, ErrWebsocketNotEnabled)
	}
	if !m.IsConnected() {
		return nil, ErrNotConnected
	}
	for _, ws := range m.snapshotConnectionManager() {
		if ws.setup.MessageFilter == messageFilter {
			return ws, nil
		}
	}
	return nil, fmt.Errorf("%s: %w associated with message filter: '%v'", m.exchangeName, ErrRequestRouteNotFound, messageFilter)
}

func collectSubscriptionGenerationError(subscriptionError, generationError error) (updatedSubscriptionError, fatalError error) {
	if generationError == nil {
		return subscriptionError, nil
	}
	if errors.Is(generationError, ErrSubscriptionPartial) {
		return common.AppendError(subscriptionError, generationError), nil
	}
	return subscriptionError, generationError
}

// updateChannelSubscriptions subscribes or unsubscribes from channels and checks that the correct number of channels
// have been subscribed to or unsubscribed from.
func (m *Manager) updateChannelSubscriptions(ctx context.Context, store *subscription.Store, incoming subscription.List) error {
	subs, unsubs := store.Diff(incoming)
	if len(unsubs) != 0 {
		if err := m.UnsubscribeChannels(ctx, nil, unsubs); err != nil {
			return err
		}

		if contained := store.Contained(unsubs); len(contained) > 0 {
			return fmt.Errorf("%v %w %q", m.exchangeName, ErrSubscriptionsNotRemoved, contained)
		}
	}
	if len(subs) != 0 {
		if err := m.SubscribeToChannels(ctx, nil, subs); err != nil {
			return err
		}

		if missing := store.Missing(subs); len(missing) > 0 {
			return fmt.Errorf("%v %w %q", m.exchangeName, ErrSubscriptionsNotAdded, missing)
		}
	}
	return nil
}

// applyTrackedSubscriptions records tracked subscriptions in both manager-level and connection-level stores for the provided connection.
func (m *Manager) applyTrackedSubscriptions(conn Connection, tracked subscription.List) error {
	if len(tracked) == 0 {
		return nil
	}
	if err := m.AddSuccessfulSubscriptions(conn, tracked...); err != nil {
		return err
	}
	store := conn.Subscriptions()
	if err := common.NilGuard(store); err != nil {
		return fmt.Errorf("websocket connection %w", err)
	}
	for _, sub := range tracked {
		if err := store.Add(sub); err != nil {
			return err
		}
	}
	return nil
}

// absorbTrackedSubscriptions asks each managed connection whether a subset of subs can be logically tracked on that existing connection.
// It applies tracked subscriptions to manager and connection stores and returns the remaining subscriptions that still need outbound subscribe traffic/new capacity plus the list that were tracked.
func (m *Manager) absorbTrackedSubscriptions(ctx context.Context, ws *websocket, subs subscription.List) (remaining, tracked subscription.List, err error) {
	if len(subs) == 0 || ws == nil || ws.setup == nil || ws.setup.TrackOnExistingConnection == nil {
		return subs, nil, nil
	}
	connections := m.snapshotManagedConnections(ws)
	if len(connections) == 0 {
		return subs, nil, nil
	}

	remaining = subs
	tracked = make(subscription.List, 0, len(subs))
	for _, conn := range connections {
		connRemaining, connTracked, err := ws.setup.TrackOnExistingConnection(ctx, conn, remaining)
		if err != nil {
			return nil, nil, err
		}
		if err := m.applyTrackedSubscriptions(conn, connTracked); err != nil {
			return nil, nil, err
		}
		if len(connTracked) != 0 {
			tracked = append(tracked, connTracked...)
		}
		remaining = connRemaining
		if len(remaining) == 0 {
			return nil, tracked, nil
		}
	}
	return remaining, tracked, nil
}

// absorbTrackableSubscriptionsAndValidate absorbs trackable subscriptions onto existing connections and verifies that tracked subscriptions were recorded in the websocket-level subscription store.
func (m *Manager) absorbTrackableSubscriptionsAndValidate(ctx context.Context, ws *websocket, subs subscription.List) (subscription.List, error) {
	remaining, tracked, err := m.absorbTrackedSubscriptions(ctx, ws, subs)
	if err != nil {
		return nil, err
	}
	if len(tracked) == 0 {
		return remaining, nil
	}
	if missing := ws.subscriptions.Missing(tracked); len(missing) > 0 {
		return nil, fmt.Errorf("%w: %w %q", ErrSubscriptionFailure, ErrSubscriptionsNotAdded, missing)
	}
	return remaining, nil
}

// scaleConnectionsToSubscriptions scales connections to subscriptions based off current subscription list and subscription limit
func (m *Manager) scaleConnectionsToSubscriptions(ctx context.Context, ws *websocket, incoming subscription.List) error {
	if err := common.NilGuard(ws); err != nil {
		return err
	}
	subs, unsubs := ws.subscriptions.Diff(incoming)
	if len(unsubs) != 0 {
		if err := m.unsubscribeFromSetup(ctx, ws, unsubs); err != nil {
			return err
		}
	}
	if len(subs) != 0 {
		if err := m.subscribeToSetup(ctx, ws, subs); err != nil {
			return err
		}
	}
	return m.closeIdleConnections(ctx, ws, func(resubscribing *subscription.Store) subscription.List {
		return resubscribing.Contained(incoming)
	})
}

// unsubscribeFromSetup unsubscribes from subscriptions held by a setup across its connections
func (m *Manager) unsubscribeFromSetup(ctx context.Context, ws *websocket, unsubs subscription.List) error {
	currentUnsubs := slices.Clone(unsubs)
	// Unsubscribe first to free up capacity on existing connections
	for _, conn := range m.snapshotManagedConnections(ws) {
		leftOver, err := m.unsubscribeFromConnection(ctx, conn, currentUnsubs)
		if err != nil {
			return err
		}
		currentUnsubs = leftOver
		if len(currentUnsubs) == 0 {
			break
		}
	}

	if len(currentUnsubs) != 0 {
		log.Warnf(log.WebsocketMgr, "%v websocket: unable to find all subscriptions to remove on existing connections, attempting global unsubscribe for %v", m.exchangeName, currentUnsubs)
		for _, s := range currentUnsubs {
			if err := ws.subscriptions.Remove(s); err != nil {
				return err
			}
		}
	}
	if contained := ws.subscriptions.Contained(unsubs); len(contained) > 0 {
		return fmt.Errorf("%v %w %q", m.exchangeName, ErrSubscriptionsNotRemoved, contained)
	}
	return nil
}

// subscribeToSetup subscribes to subscriptions on a setup's existing connections, then on new connections
func (m *Manager) subscribeToSetup(ctx context.Context, ws *websocket, subs subscription.List) error {
	subs = m.copyResubscribing(subs)
	// First, absorb subscriptions that should be tracked on existing
	// connections (e.g. OKX spot/margin equivalents) before the
	// generic capacity-based routing can misplace them.
	currentSubs, err := m.absorbTrackableSubscriptionsAndValidate(ctx, ws, subs)
	if err != nil {
		return err
	}

	// Subscribe to existing connections to use up existing capacity
	for _, conn := range m.snapshotManagedConnections(ws) {
		leftOver, err := m.subscribeToConnection(ctx, conn, currentSubs)
		if err != nil {
			return err
		}
		currentSubs = leftOver
		if len(currentSubs) == 0 {
			break
		}
	}

	// Spawn new connections if there are still subscriptions left to process
	for _, batch := range common.Batch(currentSubs, m.maxSubscriptions(ws)) {
		toConnect, err := m.absorbTrackableSubscriptionsAndValidate(ctx, ws, batch)
		if err != nil {
			return err
		}
		if len(toConnect) == 0 {
			continue
		}
		if err := m.createConnectAndSubscribe(ctx, ws, toConnect); err != nil {
			return err
		}
	}

	if missing := ws.subscriptions.Missing(subs); len(missing) > 0 {
		return fmt.Errorf("%v %w %q", m.exchangeName, ErrSubscriptionsNotAdded, missing)
	}
	return nil
}

// closeIdleConnections closes a setup's idle connections, to reduce resource usage; a setup whose subscriptions are not
// required keeps one, and gets one if it has none and may be connected. wanted returns which of the subscriptions being
// resubscribed on a connection the setup is to keep
func (m *Manager) closeIdleConnections(ctx context.Context, ws *websocket, wanted func(resubscribing *subscription.Store) subscription.List) error {
	connections := m.snapshotManagedConnections(ws)
	if len(connections) == 0 {
		if ws.setup.SubscriptionsNotRequired && m.canUseSetup(ws.setup) {
			return m.createConnectAndSubscribe(ctx, ws, nil)
		}
		return nil
	}
	// Held until the idle connections are shut down, so a resubscription that starts or ends on one meanwhile finds it closed.
	// Their readers aren't awaited under it, as one may be waiting for it
	m.resubscribingMu.Lock()
	stale := make([]Connection, 0, len(connections))
	for _, conn := range connections {
		if m.isIdle(ws, connections, conn, wanted) {
			stale = append(stale, conn)
		}
	}
	if ws.setup.SubscriptionsNotRequired && len(stale) == len(connections) {
		stale = stale[1:]
	}
	err := shutdownConnections(stale)
	for resubscribing, conn := range m.resubscribing {
		if slices.Contains(stale, conn) {
			m.resubscribing[resubscribing] = nil
		}
	}
	m.resubscribingMu.Unlock()
	if err != nil {
		log.Warnf(log.WebsocketMgr, "%v websocket: failed to shutdown connection: %v", m.exchangeName, err)
	}
	m.unregisterConnections(ws, stale)
	return nil
}

// isIdle reports whether one of a setup's connections holds no subscriptions and waits for none. A resubscription takes
// its subscriptions off their connection until they are back, so an empty connection waits for those that wanted returns,
// but not for one that the setup has on another connection meanwhile. The caller must hold m.resubscribingMu
func (m *Manager) isIdle(ws *websocket, connections []Connection, conn Connection, wanted func(resubscribing *subscription.Store) subscription.List) bool {
	if conn.Subscriptions().Len() != 0 {
		return false
	}
	for subs, on := range m.resubscribing {
		if on != conn {
			continue
		}
		for _, s := range wanted(subs) {
			// A failed removal can leave an old record on another connection, which isn't what the setup holds
			held := ws.subscriptions.Get(s)
			if held == nil || !slices.ContainsFunc(connections, func(other Connection) bool { return other != conn && other.Subscriptions().Get(s) == held }) {
				return false
			}
		}
	}
	return true
}

// copyResubscribing returns subscriptions with a copy in place of each one that is being resubscribed. A generator can return
// the same instances each time, and only the instance tells what a resubscription has made from what the caller makes
func (m *Manager) copyResubscribing(subs subscription.List) subscription.List {
	m.resubscribingMu.Lock()
	defer m.resubscribingMu.Unlock()
	subs = slices.Clone(subs)
	for resubscribing := range m.resubscribing {
		held := resubscribing.List()
		for i, s := range subs {
			if slices.Contains(held, s) {
				subs[i] = s.Clone()
				subs[i].SetKey(s.EnsureKeyed())
				_ = subs[i].SetState(subscription.InactiveState) // Clone copies the state
			}
		}
	}
	return subs
}

// trackResubscription records that subscriptions are being resubscribed on a connection until done is called
func (m *Manager) trackResubscription(conn Connection, subs *subscription.Store) (done func()) {
	m.resubscribingMu.Lock()
	defer m.resubscribingMu.Unlock()
	if m.resubscribing == nil {
		m.resubscribing = make(map[*subscription.Store]Connection)
	}
	m.resubscribing[subs] = conn
	return func() {
		m.resubscribingMu.Lock()
		defer m.resubscribingMu.Unlock()
		delete(m.resubscribing, subs)
	}
}

// ResubscribeFromConnection unsubscribes and resubscribes to a subscription on a connection, which isn't closed as idle
// meanwhile if the subscription is still wanted and no other connection has it. It fails if the connection is closed
func (m *Manager) ResubscribeFromConnection(ctx context.Context, conn Connection, subs subscription.List) error {
	if err := common.NilGuard(conn, subs); err != nil {
		return err
	}
	resubscribing, err := subscription.NewStoreFromList(subs)
	if err != nil {
		return err
	}
	if err := subs.SetStates(subscription.ResubscribingState); err != nil {
		return err
	}
	defer m.trackResubscription(conn, resubscribing)()
	setupStore := m.subscriptionStore(conn)
	missing, err := m.unsubscribeFromConnection(ctx, conn, subs)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return fmt.Errorf("%w: %q", ErrSubscriptionsNotRemoved, missing)
	}
	remaining, err := m.subscribeToConnection(ctx, conn, subs)
	if err := common.AppendError(err, m.releaseIfClosed(setupStore, resubscribing)); err != nil {
		return err
	}
	if len(remaining) > 0 {
		return fmt.Errorf("%w: %q", ErrSubscriptionsNotAdded, remaining)
	}
	return nil
}

// releaseIfClosed returns an error if a resubscription's connection was closed as idle, once it has taken the subscriptions
// made on it out of the setup's store, which the next flush would otherwise take for ones that are on
func (m *Manager) releaseIfClosed(setupStore, resubscribing *subscription.Store) error {
	m.resubscribingMu.Lock()
	open := m.resubscribing[resubscribing] != nil
	m.resubscribingMu.Unlock()
	if open {
		return nil
	}
	err := errWebsocketIsDisconnected
	for _, s := range resubscribing.List() {
		if setupStore.Get(s) == s {
			err = common.AppendError(err, common.AppendError(s.SetState(subscription.UnsubscribedState), setupStore.Remove(s)))
		}
	}
	return err
}

// unsubscribeFromConnection unsubscribes for a connection and removes subscriptions from the connection's store
func (m *Manager) unsubscribeFromConnection(ctx context.Context, conn Connection, subs subscription.List) (subscription.List, error) {
	store := conn.Subscriptions()
	if err := common.NilGuard(store); err != nil {
		return nil, fmt.Errorf("websocket connection %w", err)
	}

	remove := store.Contained(subs)
	if len(remove) == 0 {
		return subs, nil
	}

	missing := store.Missing(subs)
	if err := m.unsubscribeAndRelease(ctx, conn, store, remove); err != nil {
		return nil, err
	}
	// A resubscribe may record one of the missing subscriptions on this connection while the unsubscriber runs
	return store.Missing(missing), nil
}

// unsubscribeAndRelease unsubscribes for a connection and removes the subscriptions from the connection's store
// On error, subscriptions the unsubscriber removed from the manager's store are also removed from the connection's store, because flushing uses it to decide whether the connection is still in use
// The caller passes the connection's store it has already looked up, so that it is looked up once per call
func (m *Manager) unsubscribeAndRelease(ctx context.Context, conn Connection, store *subscription.Store, subs subscription.List) error {
	remove := store.Contained(subs)
	managerStore := m.subscriptionStore(conn)
	held := managerStore.Contained(remove)
	if err := m.unsubscribeWithoutReleasing(ctx, conn, subs); err != nil {
		return common.AppendError(err, releaseConnectionSubscriptions(store, managerStore, held))
	}

	for _, r := range remove {
		if err := store.Remove(r); err != nil {
			return err
		}
	}
	return nil
}

// subscribeToConnection subscribes for a connection and adds subscriptions to the connection's store
func (m *Manager) subscribeToConnection(ctx context.Context, conn Connection, subs subscription.List) (subscription.List, error) {
	store := conn.Subscriptions()
	if err := common.NilGuard(store); err != nil {
		return nil, fmt.Errorf("websocket connection %w", err)
	}

	ws, _ := m.managedWebsocket(conn)
	maxSubs := m.maxSubscriptions(ws)
	usedCap := store.Len()
	if maxSubs > 0 && usedCap >= maxSubs {
		return subs, nil // No capacity left for this connection
	}

	availableCap := len(subs)
	if maxSubs > 0 {
		availableCap = maxSubs - usedCap
	}

	if availableCap > len(subs) {
		availableCap = len(subs)
	}

	if err := m.subscribeAndRecord(ctx, conn, store, subs[:availableCap]); err != nil {
		return nil, err
	}
	return subs[availableCap:], nil
}

// subscribeAndRecord subscribes for a connection and adds the subscriptions to the connection's store
// On error, subscriptions the subscriber added to the manager's store are still added to the connection's store, because flushing uses it to decide whether the connection is still in use
// The caller passes the connection's store it has already looked up, so that it is looked up once per call
func (m *Manager) subscribeAndRecord(ctx context.Context, conn Connection, store *subscription.Store, subs subscription.List) error {
	managerStore := m.subscriptionStore(conn)
	pending, err := unheldSubscriptions(managerStore, subs)
	if err != nil {
		return err
	}
	// A resubscribing subscription can still be held by this connection, so it is not added again
	// Its state is read before subscribing, as the subscriber may change it
	resubscribing := make(map[*subscription.Subscription]bool)
	for _, s := range subs {
		if s.State() == subscription.ResubscribingState && store.Get(s) == s {
			resubscribing[s] = true
		}
	}
	if err := m.subscribeWithoutRecording(ctx, conn, subs); err != nil {
		return common.AppendError(err, recordConnectionSubscriptions(store, managerStore, pending))
	}

	for _, s := range subs {
		if resubscribing[s] {
			continue
		}
		if err := store.Add(s); err != nil {
			return err
		}
	}
	return nil
}

// unheldSubscriptions returns the subscriptions in subs that the manager's store does not hold as the exact instance
func unheldSubscriptions(managerStore *subscription.Store, subs subscription.List) (subscription.List, error) {
	if err := common.NilGuard(managerStore); err != nil {
		return nil, fmt.Errorf("websocket manager %w", err)
	}
	if slices.Contains(subs, nil) {
		return nil, fmt.Errorf("%w: List parameter contains a nil element", common.ErrNilPointer)
	}
	unheld := make(subscription.List, 0, len(subs))
	for _, s := range subs {
		if managerStore.Get(s) != s {
			unheld = append(unheld, s)
		}
	}
	return unheld, nil
}

// recordConnectionSubscriptions adds the subscriptions in subs that the manager's store holds as the exact instance to the connection's store
// An equivalent subscription held by the manager may belong to another connection, so it is not recorded here
func recordConnectionSubscriptions(connStore, managerStore *subscription.Store, subs subscription.List) error {
	if err := common.NilGuard(connStore); err != nil {
		return fmt.Errorf("websocket connection %w", err)
	}
	if err := common.NilGuard(managerStore); err != nil {
		return fmt.Errorf("websocket manager %w", err)
	}
	if slices.Contains(subs, nil) {
		return fmt.Errorf("%w: List parameter contains a nil element", common.ErrNilPointer)
	}
	for _, s := range subs {
		if managerStore.Get(s) != s {
			continue
		}
		// Store subscription against this specific connection for tracking
		if err := connStore.Add(s); err != nil {
			return fmt.Errorf("%w: adding subscriptions to the specific connection subscription store: %w", ErrSubscriptionFailure, err)
		}
	}
	return nil
}

// releaseConnectionSubscriptions removes the subscriptions in subs that the manager's store no longer holds from the connection's store
func releaseConnectionSubscriptions(connStore, managerStore *subscription.Store, subs subscription.List) error {
	if err := common.NilGuard(connStore); err != nil {
		return fmt.Errorf("websocket connection %w", err)
	}
	if err := common.NilGuard(managerStore); err != nil {
		return fmt.Errorf("websocket manager %w", err)
	}
	if slices.Contains(subs, nil) {
		return fmt.Errorf("%w: List parameter contains a nil element", common.ErrNilPointer)
	}
	for _, s := range subs {
		if managerStore.Get(s) != nil {
			continue
		}
		if err := connStore.Remove(s); err != nil {
			return fmt.Errorf("removing subscriptions from the specific connection subscription store: %w", err)
		}
	}
	return nil
}
