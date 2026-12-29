package websocket

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/log"
)

// Public subscription errors
var (
	ErrSubscriptionFailure = errors.New("subscription failure")
	// ErrSubscriptionPartial reports degraded multi-connection generation. Returned
	// subscriptions must remain complete for removals because refresh treats the list as authoritative.
	ErrSubscriptionPartial = errors.New("partial subscription generation")
	// ErrSubscriptionDeferred asks the monitor to retry an authenticated setup whose subscriptions are temporarily unavailable.
	ErrSubscriptionDeferred    = errors.New("subscription generation deferred")
	ErrSubscriptionsNotAdded   = errors.New("subscriptions not added")
	ErrSubscriptionsNotRemoved = errors.New("subscriptions not removed")
)

// Public subscription errors
var (
	errSubscriptionsExceedsLimit = errors.New("subscriptions exceeds limit")
	errConnectionNotFound        = errors.New("connection not found")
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
		return m.subscribe(ctx, ws, conn, subs)
	}

	if m.Subscriber == nil {
		return fmt.Errorf("%w: Global Subscriber not set", common.ErrNilPointer)
	}

	if err := m.Subscriber(subs); err != nil {
		return fmt.Errorf("%w: %w", ErrSubscriptionFailure, err)
	}
	return nil
}

// subscribe tracks refused signed channels independently of socket login. A private
// setup that authenticates only by subscription must also withdraw runtime readiness.
func (m *Manager) subscribe(ctx context.Context, ws *websocket, conn Connection, subs subscription.List) error {
	err := ws.setup.Subscriber(ctx, conn, subs)
	if !errors.Is(err, request.ErrAuthRequestFailed) {
		return err
	}
	privateSignedOnly := ws.setup.privateOnly() && ws.setup.Authenticate == nil
	if !privateSignedOnly && !slices.ContainsFunc(subs, func(s *subscription.Subscription) bool { return s.Authenticated }) {
		return err
	}
	m.authenticationStatusMu.Lock()
	defer m.authenticationStatusMu.Unlock()
	// A late refusal from a retired socket must not queue work for its replacement.
	m.connectionManagerMu.RLock()
	defer m.connectionManagerMu.RUnlock()
	if conn != nil && m.connections[conn] == ws {
		ws.signedSubscriptionFailures.Add(1)
		if privateSignedOnly {
			ws.retryAuthentication.Store(true)
			m.authenticationPending.Store(true)
			m.SetCanUseAuthenticatedEndpoints(false)
		}
	}
	if privateSignedOnly {
		return fmt.Errorf("%w: %w", errFailedToAuthenticate, err)
	}
	return err
}

// hasPendingSignedSubscriptions reports a refusal that occurred after the last
// successful generation pass. The caller holds the manager lock.
func (ws *websocket) hasPendingSignedSubscriptions() bool {
	return ws.signedSubscriptionFailures.Load() != ws.handledSignedSubscriptionFailures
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

	defer m.updateAuthenticationStatus()
	// A flush can connect a setup that a reconnect left without connections after an outage
	defer m.reportConnectionsRestored(ctx)

	var subscriptionError error
	var flushAborted bool
	for i, ws := range m.snapshotConnectionManager() {
		if err := ctx.Err(); err != nil {
			return common.AppendError(subscriptionError, err)
		}
		if ws.setup.privateOnly() && !m.CanAttemptAuthentication() {
			subscriptionError = common.AppendError(subscriptionError, m.releaseDisabledPrivateSetup(ctx, ws))
			continue
		}
		// Continue releasing disabled private sockets after a fatal refresh error.
		if flushAborted {
			continue
		}
		// A socket opened without authentication can be reused only after its deferred login.
		// Already failed logins remain the monitor's responsibility.
		if m.CanAttemptAuthentication() && !ws.retryAuthentication.Load() && len(ws.pendingAuthentication) != 0 {
			m.authenticationPending.Store(true)
			if err := m.authenticatePendingConnections(ctx, ws); err != nil {
				ws.retryAuthentication.Store(true)
				subscriptionError = common.AppendError(subscriptionError, err)
			}
		}
		if ws.setup.SubscriptionsNotRequired {
			if ws.setup.privateOnly() && !ws.retryAuthentication.Load() && len(m.snapshotManagedConnections(ws)) == 0 {
				if err := m.createConnectAndSubscribe(ctx, ws, nil); err != nil {
					subscriptionError = common.AppendError(subscriptionError, err)
				}
			}
			continue
		}
		signedFailures := ws.signedSubscriptionFailures.Load()
		newSubs, err := ws.setup.GenerateSubscriptions(ctx)
		if ws.deferSubscriptionGeneration(err) {
			continue
		}
		var fatalErr error
		subscriptionError, fatalErr = collectSubscriptionGenerationError(subscriptionError, err)
		if fatalErr != nil {
			subscriptionError = common.AppendError(subscriptionError, fatalErr)
			flushAborted = true
			continue
		}
		if ws.retryAuthentication.Load() || (ws.hasPendingSignedSubscriptions() && ws.setup.privateOnly() && ws.setup.Authenticate == nil) {
			// The login may keep failing, so only private channels wait for it
			wanted := ws.subscriptions.Contained(newSubs)
			if !ws.setup.privateOnly() {
				// Choose public channels as a refused login does, since some generators select private ones by eligibility
				m.publicOnlyGeneration.Store(true)
				publicSubs, err := ws.setup.GenerateSubscriptions(ctx)
				m.publicOnlyGeneration.Store(false)
				subscriptionError, fatalErr = collectSubscriptionGenerationError(subscriptionError, err)
				if fatalErr != nil {
					subscriptionError = common.AppendError(subscriptionError, fatalErr)
					flushAborted = true
					continue
				}
				generated, err := subscription.NewStoreFromList(newSubs.Public())
				if err != nil {
					subscriptionError = common.AppendError(subscriptionError, err)
					flushAborted = true
					continue
				}
				wanted = append(wanted, ws.subscriptions.Missing(generated.Contained(publicSubs.Public()))...)
			}
			if err := m.scaleConnectionsToSubscriptions(ctx, ws, wanted); err != nil {
				subscriptionError = common.AppendError(subscriptionError, err)
				flushAborted = errors.Is(err, common.ErrFatal) && !errors.Is(err, errFailedToAuthenticate)
				continue
			}
			subscriptionError = common.AppendError(subscriptionError, errFailedToAuthenticate)
			continue
		}

		// Case if there is nothing to unsubscribe from and the connection is nil
		if len(newSubs) == 0 && len(m.snapshotManagedConnections(ws)) == 0 {
			ws.handledSignedSubscriptionFailures = signedFailures
			ws.retryGeneration = false
			continue
		}

		if err := m.scaleConnectionsToSubscriptions(ctx, ws, newSubs); err != nil {
			subscriptionError = common.AppendError(subscriptionError, fmt.Errorf("subscription error on [conn:%d] [URL:%s]: %w", i+1, ws.setup.URL, err))
			// A failed private dial has already scheduled this setup for retry. Visit the
			// remaining setups so newly enabled private connections get their own attempt.
			privateDialPending := ws.setup.privateOnly() && ws.retryAuthentication.Load() && errors.Is(err, ErrNotConnected)
			flushAborted = errors.Is(err, common.ErrFatal) && !privateDialPending && !errors.Is(err, errFailedToAuthenticate)
			continue
		}
		ws.retryGeneration = false
		ws.handledSignedSubscriptionFailures = signedFailures
	}
	return subscriptionError
}

// releaseDisabledPrivateSetup releases all private subscriptions and sockets when configured permission is withdrawn.
// The caller holds the manager lock.
func (m *Manager) releaseDisabledPrivateSetup(ctx context.Context, ws *websocket) error {
	var err error
	if ws.subscriptions.Len() != 0 {
		err = m.scaleConnectionsToSubscriptions(ctx, ws, nil)
	}
	// A refused unsubscribe must not leave a logged-in socket serving after permission is withdrawn.
	for _, conn := range m.snapshotManagedConnections(ws) {
		err = common.AppendError(err, m.removeFailedAuthenticationConnection(ctx, ws, conn, nil))
	}
	ws.subscriptions.Clear()
	ws.retryAuthentication.Store(false)
	ws.retryGeneration = false
	ws.handledSignedSubscriptionFailures = ws.signedSubscriptionFailures.Load()
	clear(ws.pendingAuthentication)
	return err
}

// deferSubscriptionGeneration queues a private setup's subscriptions without marking its authentication failed.
// The caller must hold the manager lock.
func (ws *websocket) deferSubscriptionGeneration(err error) bool {
	if !ws.setup.privateOnly() || !errors.Is(err, ErrSubscriptionDeferred) {
		return false
	}
	ws.retryGeneration = true
	if len(ws.pendingAuthentication) == 0 {
		ws.retryAuthentication.Store(false)
	}
	return true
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
		var loginErr error
		for _, batch := range common.Batch(currentSubs, m.maxSubscriptions(ws)) {
			toConnect, err := m.absorbTrackableSubscriptionsAndValidate(ctx, ws, batch)
			if err != nil {
				return err
			}
			if len(toConnect) == 0 {
				continue
			}
			if err := m.createConnectAndSubscribe(ctx, ws, toConnect); err != nil {
				if !errors.Is(err, errFailedToAuthenticate) {
					return err
				}
				// The refused socket keeps its public channels, and later batches still need sockets of their own
				loginErr = common.AppendError(loginErr, err)
			}
		}
		if loginErr != nil {
			return loginErr
		}

		if missing := ws.subscriptions.Missing(subs); len(missing) > 0 {
			return fmt.Errorf("%v %w %q", m.exchangeName, ErrSubscriptionsNotAdded, missing)
		}
	}

	// Clean up any connections that have no subscriptions left to reduce resource usage
	connections := m.snapshotManagedConnections(ws)
	clean := make([]Connection, 0, len(connections))
	stale := make([]Connection, 0, len(connections))
	for _, conn := range connections {
		if conn.Subscriptions().Len() != 0 {
			clean = append(clean, conn)
			continue
		}
		stale = append(stale, conn)
	}
	if len(stale) == 0 {
		return nil
	}
	staleSet := make(map[Connection]struct{}, len(stale))
	for _, conn := range stale {
		staleSet[conn] = struct{}{}
	}
	m.connectionManagerMu.Lock()
	for _, conn := range stale {
		delete(ws.pendingAuthentication, conn)
		delete(m.connections, conn)
	}
	clean = clean[:0]
	for _, conn := range ws.connections {
		if _, ok := staleSet[conn]; ok {
			continue
		}
		clean = append(clean, conn)
	}
	ws.connections = clean
	m.connectionManagerMu.Unlock()
	for _, conn := range stale {
		if err := conn.Shutdown(); err != nil {
			log.Warnf(log.WebsocketMgr, "%v websocket: failed to shutdown connection: %v", m.exchangeName, err)
		}
	}
	return nil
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
	if ws, managed := m.managedWebsocket(conn); managed && ws.retryAuthentication.Load() && !m.CanAttemptAuthentication() {
		return subs, errFailedToAuthenticate
	}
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
