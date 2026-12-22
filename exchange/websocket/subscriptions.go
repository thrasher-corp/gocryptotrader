package websocket

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/log"
)

// Public subscription errors
var (
	ErrSubscriptionFailure = errors.New("subscription failure")
	// ErrSubscriptionPartial reports degraded multi-connection generation. Returned
	// subscriptions must remain complete for removals because refresh treats the list as authoritative.
	ErrSubscriptionPartial = errors.New("partial subscription generation")
	// ErrSubscriptionDeferred requests another preparation and generation pass for a managed setup.
	ErrSubscriptionDeferred    = fmt.Errorf("%w: subscriptions awaiting preparation", ErrSubscriptionPartial)
	ErrSubscriptionsNotAdded   = errors.New("subscriptions not added")
	ErrSubscriptionsNotRemoved = errors.New("subscriptions not removed")
)

// Public subscription errors
var (
	errSubscriptionsExceedsLimit = errors.New("subscriptions exceeds limit")
	errSubscriptionInProgress    = errors.New("subscription in progress")
	errConnectionNotFound        = errors.New("connection not found")
	errUpgradeRefused            = errors.New("websocket upgrade refused")
)

// UnsubscribeChannels unsubscribes from a list of websocket channel
func (m *Manager) UnsubscribeChannels(ctx context.Context, conn Connection, channels subscription.List) error {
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
		return m.unsubscribe(conn.Subscriptions(), channels, func(channels subscription.List) error {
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
func (m *Manager) ResubscribeToChannel(ctx context.Context, conn Connection, s *subscription.Subscription) error {
	l := subscription.List{s}
	if err := s.SetState(subscription.ResubscribingState); err != nil {
		return fmt.Errorf("%w: %s", err, s)
	}
	if err := m.UnsubscribeChannels(ctx, conn, l); err != nil {
		return err
	}
	return m.SubscribeToChannels(ctx, conn, l)
}

// SubscribeToChannels subscribes to websocket channels using the exchange specific Subscriber method
// Errors are returned for duplicates or exceeding max Subscriptions
func (m *Manager) SubscribeToChannels(ctx context.Context, conn Connection, subs subscription.List) error {
	if slices.Contains(subs, nil) {
		return fmt.Errorf("%w: List parameter contains an nil element", common.ErrNilPointer)
	}
	if err := m.checkSubscriptions(conn, subs); err != nil {
		return err
	}

	if ws, ok := m.managedWebsocket(conn); ok {
		release, err := m.reserveSubscriptions(ws, conn, subs)
		if err != nil {
			return err
		}
		defer release()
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

// reserveSubscriptions prevents a repair, refresh or direct retry from sending the
// same request twice before either acknowledgement reaches the subscription stores.
// Never hold the registration lock while waiting for the exchange.
func (m *Manager) reserveSubscriptions(ws *websocket, conn Connection, subs subscription.List) (func(), error) {
	batch := subscription.NewStore()
	for _, sub := range subs {
		// Reserve a key once. The exchange still handles duplicates within
		// its own batch and can accept the other channels independently.
		if err := batch.Add(sub); err != nil && !errors.Is(err, subscription.ErrDuplicate) {
			return nil, err
		}
	}
	store := conn.Subscriptions()
	m.connectionManagerMu.Lock()
	defer m.connectionManagerMu.Unlock()
	if m.connections[conn] != ws {
		return nil, errConnectionNotFound
	}
	for _, sub := range subs {
		if held := ws.subscriptions.Get(sub); held != nil && (sub.State() != subscription.ResubscribingState || store.Get(sub) != held) {
			return nil, fmt.Errorf("%w: %w: %s", errSubscriptionInProgress, subscription.ErrDuplicate, sub)
		}
	}
	limit := m.maxSubscriptions(ws)
	used := store.Len() + len(subs)
	for pending, owner := range ws.subscribing {
		if m.connections[owner] != ws {
			continue
		}
		if overlap := pending.Contained(subs); len(overlap) != 0 {
			return nil, fmt.Errorf("%w: %s", errSubscriptionInProgress, overlap[0])
		}
		if owner == conn && limit > 0 {
			// A refresh must leave room for acknowledgements still to arrive.
			used += len(store.Missing(pending.List()))
			if used > limit {
				return nil, fmt.Errorf("%w: %w", errSubscriptionInProgress, errSubscriptionsExceedsLimit)
			}
		}
	}
	if ws.subscribing == nil {
		ws.subscribing = make(map[*subscription.Store]Connection)
	}
	ws.subscribing[batch] = conn
	return func() {
		m.connectionManagerMu.Lock()
		delete(ws.subscribing, batch)
		m.connectionManagerMu.Unlock()
	}, nil
}

// AddSubscriptions adds subscriptions to the subscription store
// Sets state to Subscribing unless the state is already set
func (m *Manager) AddSubscriptions(conn Connection, subs ...*subscription.Subscription) error {
	if m == nil {
		return fmt.Errorf("%w: AddSubscriptions called on nil Websocket", common.ErrNilPointer)
	}
	if managed, err := m.updateManagedSubscriptions(conn, subscription.SubscribingState, subs); managed {
		return err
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
	if managed, err := m.updateManagedSubscriptions(conn, subscription.SubscribedState, subs); managed {
		return err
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
	if managed, err := m.updateManagedSubscriptions(conn, subscription.UnsubscribedState, subs); managed {
		return err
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

// updateManagedSubscriptions records acknowledgements in both stores under the registration lock.
// A callback finishing after its socket is retired cannot modify a replacement or the legacy store.
func (m *Manager) updateManagedSubscriptions(conn Connection, state subscription.State, subs subscription.List) (managed bool, err error) {
	if conn == nil || !m.useMultiConnectionManagement {
		return false, nil
	}
	ws, tracked := m.managedWebsocket(conn)
	if !tracked {
		if c, ok := conn.(*connection); ok && c != nil && c.cancel != nil {
			return true, errConnectionNotFound
		}
		return false, nil
	}

	owner := conn.Subscriptions()
	if err := common.NilGuard(owner); err != nil {
		return true, fmt.Errorf("websocket connection %w", err)
	}
	m.connectionManagerMu.Lock()
	defer m.connectionManagerMu.Unlock()
	if m.connections[conn] != ws {
		return true, errConnectionNotFound
	}
	if ws.subscriptions == nil {
		if state == subscription.UnsubscribedState {
			return true, fmt.Errorf("%w: websocket subscriptions", common.ErrNilPointer)
		}
		ws.subscriptions = subscription.NewStore()
	}
	var errs error
	for _, s := range subs {
		if s == nil {
			errs = common.AppendError(errs, fmt.Errorf("%w: subscription", common.ErrNilPointer))
			continue
		}
		if state == subscription.UnsubscribedState {
			// The acknowledgement may carry an equivalent key. Only the owning socket can remove the held instance.
			held := owner.Get(s)
			if held == nil || ws.subscriptions.Get(s) != held {
				errs = common.AppendError(errs, fmt.Errorf("%w: %s", subscription.ErrNotFound, s))
				continue
			}
			errs = common.AppendError(errs, owner.Remove(held))
			errs = common.AppendError(errs, ws.subscriptions.Remove(held))
			// A book may already need a fresh snapshot while its original
			// subscriber is still waiting for the rest of the batch.
			for pending, c := range ws.subscribing {
				if c == conn && pending.Get(held) != nil {
					errs = common.AppendError(errs, pending.Remove(held))
				}
			}
			s = held
		} else if err := ws.subscriptions.Add(s); err != nil {
			errs = common.AppendError(errs, err)
			if owner.Get(s) != s {
				continue
			}
		} else if err := owner.Add(s); err != nil {
			errs = common.AppendError(errs, common.AppendError(err, ws.subscriptions.Remove(s)))
			continue
		}
		if state != subscription.SubscribingState || s.State() == subscription.InactiveState {
			if err := s.SetState(state); err != nil {
				errs = common.AppendError(errs, fmt.Errorf("%w: %s", err, s))
			}
		}
	}
	return true, errs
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
	var subscriptionStore *subscription.Store
	var usedCapacity int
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
		usedCapacity = connSubStore.Len()
		maxSubs = m.maxSubscriptions(ws)
	} else {
		subscriptionStore = m.subscriptionStore(nil)
		if subscriptionStore == nil {
			return fmt.Errorf("%w: Websocket.subscriptions", common.ErrNilPointer)
		}
		usedCapacity = subscriptionStore.Len()
	}

	if maxSubs > 0 && usedCapacity+len(subs) > maxSubs {
		return fmt.Errorf("%w: current subscriptions: %v, incoming subscriptions: %v, max subscriptions per connection: %v",
			errSubscriptionsExceedsLimit,
			usedCapacity,
			len(subs),
			maxSubs)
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
	m.detachReaders = true
	defer func() { m.detachReaders = false }()
	return m.flushChannels(ctx)
}

func (m *Manager) flushChannels(ctx context.Context) error {
	if !m.IsEnabled() {
		return fmt.Errorf("%s %w", m.exchangeName, ErrWebsocketNotEnabled)
	}

	if !m.IsConnected() {
		return fmt.Errorf("%s %w", m.exchangeName, ErrNotConnected)
	}

	if !m.useMultiConnectionManagement {
		if !m.features.Subscribe || !m.features.Unsubscribe {
			if err := m.shutdown(); err != nil {
				return err
			}
			return m.connect(ctx)
		}
		newSubs, err := m.GenerateSubs(ctx)
		if err != nil {
			return err
		}
		return m.updateChannelSubscriptions(ctx, m.subscriptions, newSubs)
	}

	var subscriptionError error
	// Each managed setup has its own recovery, so refresh the other setups even when one fails.
	for i, ws := range m.snapshotConnectionManager() {
		if err := ctx.Err(); err != nil {
			return common.AppendError(subscriptionError, err)
		}
		if ws.setup.SubscriptionsNotRequired || (ws.setup.AuthenticatedOnly && !m.CanUseAuthenticatedEndpoints()) {
			continue
		}

		newSubs, err := ws.setup.GenerateSubscriptions(ctx)
		deferred := errors.Is(err, ErrSubscriptionDeferred)
		ws.retry = ws.retry || deferred
		if err != nil {
			subscriptionError = common.AppendError(subscriptionError, fmt.Errorf("[%s]: %w", ws.setup.URL, err))
			if !errors.Is(err, ErrSubscriptionPartial) {
				continue
			}
		}

		if scaleErr := m.refreshManagedSubscriptions(ctx, ws, newSubs, err != nil); scaleErr != nil {
			ws.retry = ws.retry || errors.Is(scaleErr, common.ErrFatal) || errors.Is(scaleErr, errSubscriptionInProgress)
			subscriptionError = common.AppendError(subscriptionError, fmt.Errorf("subscription error on [conn:%d] [URL:%s]: %w", i+1, ws.setup.URL, scaleErr))
			continue
		}
		ws.retry = deferred // A successful refresh can complete a pending recovery before the next monitor cycle.
	}
	return subscriptionError
}

// refreshManagedSubscriptions accounts for feeds restored and lost by the same rescale.
func (m *Manager) refreshManagedSubscriptions(ctx context.Context, ws *websocket, desired subscription.List, partial bool) error {
	// Removing a static channel also retires still-wanted feeds sharing its socket.
	var live subscription.List
	if !m.features.Unsubscribe {
		live = ws.subscriptions.Contained(desired)
	}
	recovering := ws.matchLostSubscriptions(desired)
	err := m.scaleConnectionsToSubscriptions(ctx, ws, desired)
	// Finish the previous outage before recording any losses caused by this attempt.
	m.reportConnectionsRestored(ctx, ws, recovering, partial)
	if err != nil {
		if missing := ws.subscriptions.Missing(live); len(missing) > 0 {
			return common.AppendError(err, m.reportManagedConnectionLost(ctx, ws, ConnectionLost{Subscriptions: missing, Err: err}))
		}
	}
	return err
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
		if len(connTracked) != 0 {
			if err := m.AddSuccessfulSubscriptions(conn, connTracked...); err != nil {
				return nil, nil, err
			}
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
	if !m.features.Unsubscribe && len(unsubs) > 0 {
		for _, conn := range m.snapshotManagedConnections(ws) {
			if len(conn.Subscriptions().Contained(unsubs)) == 0 {
				continue
			}
			if _, err := m.retireConnection(ws, conn); err != nil {
				log.Warnf(log.WebsocketMgr, "%s websocket: closing connection for subscription refresh: %v", m.exchangeName, err)
			}
		}
		// Recreate still-wanted subscriptions that shared a socket with a removed one.
		subs, unsubs = ws.subscriptions.Diff(incoming)
	}
	if len(unsubs) != 0 {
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
	}
	if len(subs) != 0 {
		if ws.repackPending {
			if repacked, err := m.repackStaticConnections(ctx, ws, incoming); repacked {
				return err
			}
		}
		// First, absorb subscriptions that should be tracked on existing
		// connections (e.g. OKX spot/margin equivalents) before the
		// generic capacity-based routing can misplace them.
		currentSubs, err := m.absorbTrackableSubscriptionsAndValidate(ctx, ws, subs)
		if err != nil {
			return err
		}

		if m.features.Subscribe {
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
		}

		// Spawn new connections if there are still subscriptions left to process
		var errs error
		for _, batch := range common.Batch(currentSubs, m.maxSubscriptions(ws)) {
			toConnect, err := m.absorbTrackableSubscriptionsAndValidate(ctx, ws, batch)
			if err != nil {
				return common.AppendError(errs, err)
			}
			if len(toConnect) == 0 {
				continue
			}
			if err := m.createConnectAndSubscribe(ctx, ws, toConnect, m.features.Subscribe); err != nil {
				if !m.features.Subscribe && errs == nil && ctx.Err() == nil && errors.Is(err, errUpgradeRefused) {
					if repacked, packErr := m.repackStaticConnections(ctx, ws, incoming); repacked {
						return packErr
					}
				}
				errs = common.AppendError(errs, err)
				// Without subscribe support a refresh stands in for a reconnect, which carries on past a refused batch
				if m.features.Subscribe || errors.Is(err, common.ErrFatal) {
					return errs
				}
			}
		}
		if errs != nil {
			return errs
		}

		if missing := ws.subscriptions.Missing(subs); len(missing) > 0 {
			return fmt.Errorf("%v %w %q", m.exchangeName, ErrSubscriptionsNotAdded, missing)
		}
	}

	ws.repackPending = false
	m.closeEmptyConnections(ws)
	return nil
}

// repackStaticConnections tries a denser layout when the venue refuses an extra socket.
// Release one slot to test the replacement. The other underfilled sockets keep serving
// until it has connected and authenticated. Full sockets and empty request routes stay live.
func (m *Manager) repackStaticConnections(ctx context.Context, ws *websocket, desired subscription.List) (bool, error) {
	limit := m.maxSubscriptions(ws)
	var retiring subscription.List
	var underfilled []Connection
	for _, conn := range m.snapshotManagedConnections(ws) {
		held := conn.Subscriptions().List()
		if len(held) == 0 || (limit > 0 && len(held) >= limit) {
			continue
		}
		underfilled = append(underfilled, conn)
		retiring = append(retiring, held...)
	}
	// A subscriber can stop at the first acknowledgement that doesn't come, so the live channels go first.
	pending := slices.Concat(retiring, ws.subscriptions.Missing(desired))
	slots := len(underfilled)
	if ws.repackPending {
		slots++ // The previous attempt already released one slot.
	}
	if len(underfilled) == 0 || (limit > 0 && (len(pending)-1)/slots >= limit) {
		ws.repackPending = false
		return false, nil
	}
	peers := underfilled
	if !ws.repackPending {
		ws.repackPending = true
		if _, err := m.retireConnection(ws, underfilled[0]); err != nil {
			return true, fmt.Errorf("%w: %w", common.ErrFatal, err)
		}
		peers = underfilled[1:]
	}
	var errs error
	for _, batch := range common.Batch(pending, limit) {
		err := m.createConnectAndSubscribe(ctx, ws, batch, false, peers...)
		peers = nil
		if err != nil {
			errs = common.AppendError(errs, err)
			if errors.Is(err, common.ErrFatal) {
				return true, errs
			}
		}
		ws.repackPending = false
	}
	// The monitor retries what the retired sockets carried when their replacement could not take it over.
	ws.retry = ws.retry || len(ws.subscriptions.Missing(retiring)) > 0
	return true, errs
}

// closeEmptyConnections removes empty sockets from this setup and closes their transports.
func (m *Manager) closeEmptyConnections(ws *websocket) {
	connections := m.snapshotManagedConnections(ws)
	if len(connections) == 0 {
		return
	}
	stores := make(map[Connection]*subscription.Store, len(connections))
	for _, conn := range connections {
		stores[conn] = conn.Subscriptions()
	}

	// Check ownership under the same lock as acknowledgements. A socket can gain a
	// subscription while another connection is returning its store.
	var stale []Connection
	m.connectionManagerMu.Lock()
	ws.connections = slices.DeleteFunc(ws.connections, func(conn Connection) bool {
		store, inspected := stores[conn]
		if !inspected || store.Len() != 0 {
			return false
		}
		delete(m.connections, conn)
		stale = append(stale, conn)
		return true
	})
	m.connectionManagerMu.Unlock()

	for _, conn := range stale {
		if err := conn.Shutdown(); err != nil {
			log.Warnf(log.WebsocketMgr, "%v websocket: failed to shutdown connection: %v", m.exchangeName, err)
		}
	}
}

// ResubscribeFromConnection unsubscribes and resubscribes to a subscription on a connection
func (m *Manager) ResubscribeFromConnection(ctx context.Context, conn Connection, subs subscription.List) error {
	if err := common.NilGuard(conn, subs); err != nil {
		return err
	}
	if err := subs.SetStates(subscription.ResubscribingState); err != nil {
		return err
	}
	missing, err := m.unsubscribeFromConnection(ctx, conn, subs)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return fmt.Errorf("%w: %q", ErrSubscriptionsNotRemoved, missing)
	}
	remaining, err := m.subscribeToConnection(ctx, conn, subs)
	if err != nil {
		return err
	}
	if len(remaining) > 0 {
		return fmt.Errorf("%w: %q", ErrSubscriptionsNotAdded, remaining)
	}
	return nil
}

// unsubscribeFromConnection unsubscribes for a connection and removes subscriptions from the connection's store
// On error, subscriptions the unsubscriber removed from the manager's store are also removed from the connection's store, because flushing uses it to decide whether the connection is still in use
func (m *Manager) unsubscribeFromConnection(ctx context.Context, conn Connection, subs subscription.List) (subscription.List, error) {
	store := conn.Subscriptions()
	if err := common.NilGuard(store); err != nil {
		return nil, fmt.Errorf("websocket connection %w", err)
	}

	remove := store.Contained(subs)
	if len(remove) == 0 {
		return subs, nil
	}

	managerStore := m.subscriptionStore(conn)
	held := managerStore.Contained(remove)
	ws, managed := m.managedWebsocket(conn)
	var missing subscription.List
	if managed {
		missing = store.Missing(subs)
	}
	err := m.UnsubscribeChannels(ctx, conn, remove)
	if managed {
		m.connectionManagerMu.Lock()
		defer m.connectionManagerMu.Unlock()
		if m.connections[conn] != ws {
			return nil, common.AppendError(err, errConnectionNotFound)
		}
		// A managed acknowledgement may have released ownership before the unsubscriber returned.
		held = store.Contained(held)
		remove = store.Contained(remove)
	} else {
		missing = store.Missing(subs)
	}
	if err != nil {
		return nil, common.AppendError(err, releaseConnectionSubscriptions(store, managerStore, held))
	}

	for _, r := range remove {
		if err := store.Remove(r); err != nil {
			return nil, err
		}
	}
	return missing, nil
}

// subscribeToConnection subscribes for a connection and adds subscriptions to the connection's store
// On error, subscriptions the subscriber added to the manager's store are still added to the connection's store, because flushing uses it to decide whether the connection is still in use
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

	toSubscribe := subs[:availableCap]
	managerStore := m.subscriptionStore(conn)
	pending, err := unheldSubscriptions(managerStore, toSubscribe)
	if err != nil {
		return nil, err
	}
	err = m.SubscribeToChannels(ctx, conn, toSubscribe)
	if ws != nil {
		m.connectionManagerMu.Lock()
		defer m.connectionManagerMu.Unlock()
		if m.connections[conn] != ws {
			return nil, common.AppendError(err, errConnectionNotFound)
		}
		// Managed acknowledgements already recorded their accepted subscriptions.
		pending = store.Missing(pending)
		toSubscribe = store.Missing(toSubscribe)
	}
	if err != nil {
		return nil, common.AppendError(err, recordConnectionSubscriptions(store, managerStore, pending))
	}

	for _, s := range toSubscribe {
		if ws != nil {
			// A sibling may have taken ownership before the subscriber returned.
			if held := managerStore.Get(s); held != nil && held != s {
				continue
			}
		}
		if err := store.Add(s); err != nil {
			return nil, err
		}
	}

	return subs[availableCap:], nil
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
