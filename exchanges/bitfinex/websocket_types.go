package bitfinex

import (
	"fmt"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/buger/jsonparser"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/types"
)

const (
	// wsAuthSignature matches an auth request with its reply, which echoes no request ID; wsSendAuth awaits each reply
	// before it retries
	wsAuthSignature = "auth"

	// wsErrorUnsubscribeInvalid is the error Bitfinex's public websocket returned, when tried, for unsubscribing from a
	// channel no longer subscribed and from an ID it never gave the connection. The docs list 10400 as a generic
	// failure, and 10401, wsErrorNotSubscribed, as not subscribed
	wsErrorUnsubscribeInvalid = 10400
	wsErrorNotSubscribed      = 10401
	// wsErrorDuplicate is the error Bitfinex replies to a connection's second subscription to a channel, naming it
	wsErrorDuplicate = 10301
	// wsErrorAuthNonce is the error Bitfinex replies to an authentication whose nonce it refuses
	wsErrorAuthNonce = 10114

	// marginInfoKeyBase and marginInfoKeySymbol key the account's margin summary and its buying power on a trading pair
	marginInfoKeyBase   = "base"
	marginInfoKeySymbol = "sym"
)

// wsConfRequest configures a connection's flags
type wsConfRequest struct {
	Event string `json:"event"`
	Flags uint64 `json:"flags"`
}

// wsAuthRequest authenticates a connection
type wsAuthRequest struct {
	Event       string `json:"event"`
	APIKey      string `json:"apiKey"`
	AuthPayload string `json:"authPayload"`
	AuthNonce   string `json:"authNonce"`
	AuthSig     string `json:"authSig"`
}

// wsUnsubscribeRequest unsubscribes a channel
type wsUnsubscribeRequest struct {
	Event     string `json:"event"`
	ChannelID uint64 `json:"chanId"`
}

// wsEvent is an object event: a reply to a conf, auth, subscribe or unsubscribe request, an error, or information
type wsEvent struct {
	Event          string `json:"event"`
	Status         string `json:"status"`
	Code           uint64 `json:"code"`
	Message        string `json:"msg"`
	ChannelID      uint64 `json:"chanId"`
	SubscriptionID string `json:"subId"`
}

// PlatformInfoEvent is information Bitfinex sends about the platform: its server restarting, so connections will
// reconnect, or maintenance starting or ending, during which orders can be neither placed nor cancelled
type PlatformInfoEvent struct {
	Code    uint64
	Message string
}

// WebsocketDerivativeStatus is a derivative pair's status, as its status channel streams it
type WebsocketDerivativeStatus struct {
	Pair      currency.Pair
	AssetType asset.Item
	Status    DerivativeStatusResponse
}

// wsDataFrame is a channel event carrying its data alone: [CHANNEL_ID, DATA, TIME]
type wsDataFrame[T any] struct {
	ChannelID uint64     `tuple:"0"`
	Data      T          `tuple:"1"`
	Time      types.Time `tuple:"2"`
}

// UnmarshalJSON decodes a channel event array
func (f *wsDataFrame[T]) UnmarshalJSON(data []byte) error { return json.UnmarshalTuple(data, f) }

// wsTypedFrame is a channel event carrying a type before its data: [CHANNEL_ID, TYPE, DATA, TIME]
type wsTypedFrame[T any] struct {
	ChannelID uint64     `tuple:"0"`
	Type      string     `tuple:"1"`
	Data      T          `tuple:"2"`
	Time      types.Time `tuple:"3"`
}

// UnmarshalJSON decodes a typed channel event array
func (f *wsTypedFrame[T]) UnmarshalJSON(data []byte) error { return json.UnmarshalTuple(data, f) }

// wsChannelKey identifies a channel, which Bitfinex numbers per connection
type wsChannelKey struct {
	conn websocket.Connection
	id   uint64
}

// wsPendingSubscription is a connection's subscription awaiting Bitfinex's confirmation, or its channel's renewal
type wsPendingSubscription struct {
	conn websocket.Connection
	sub  *subscription.Subscription
	// resync is the mark a parked subscription's channel had, naming the resync whose renewal subscribes it again. It is
	// zero if the channel had none, and for a request awaiting its confirmation
	resync uint64
}

// wsMappedChannel is the subscription a channel carries, with the request that mapped the channel to it: the request
// Bitfinex confirmed it for, or one refused as its duplicate that took it over
type wsMappedChannel struct {
	sub   *subscription.Subscription
	subID string
	// resync marks the channel with the latest resync its book has started since Bitfinex confirmed the channel, whose
	// renewal replaces it. It is zero for an unmarked channel, whose book has started none
	resync uint64
}

// wsChannelRegistry maps each connection's channel IDs to the subscriptions they carry. Subscriptions keep their own
// keys, which the manager matches when it compares the subscriptions it wants with those it has
type wsChannelRegistry struct {
	mu       sync.RWMutex
	channels map[wsChannelKey]wsMappedChannel
	pending  map[string]wsPendingSubscription
	// awaited holds the requests whose subscribers still await their confirmation, as the manager records a
	// subscription only once its subscriber hears
	awaited map[string]struct{}
	// parked holds the subscriptions whose channels Bitfinex has unsubscribed and not replaced: a renewal has yet to
	// subscribe them again, or the unsubscription was confirmed after its request stopped waiting
	parked []wsPendingSubscription
	// dropped holds the requests no longer wanted before Bitfinex confirmed them, as their subscriptions were
	// unsubscribed or their waits failed, and draining the channels such a confirmation brought, or an abandoned request
	// had mapped, which are unsubscribed in turn
	dropped  map[string]struct{}
	draining map[wsChannelKey]struct{}
}

// newWebsocketChannelRegistry returns an empty channel registry
func newWebsocketChannelRegistry() *wsChannelRegistry {
	return &wsChannelRegistry{
		channels: make(map[wsChannelKey]wsMappedChannel),
		pending:  make(map[string]wsPendingSubscription),
		awaited:  make(map[string]struct{}),
		dropped:  make(map[string]struct{}),
		draining: make(map[wsChannelKey]struct{}),
	}
}

// addPending records a subscription sent with a request ID
func (r *wsChannelRegistry) addPending(subID string, conn websocket.Connection, s *subscription.Subscription) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pending[subID] = wsPendingSubscription{conn: conn, sub: s}
}

// await records a request whose subscriber awaits its confirmation, until settle or abandon is called with it
func (r *wsChannelRegistry) await(subID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.awaited[subID] = struct{}{}
}

// settle forgets an awaited request, as its subscriber has heard Bitfinex confirm it
func (r *wsChannelRegistry) settle(subID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.awaited, subID)
}

// markFailed marks the connection's channel carrying the subscription itself as failed, for the renewal of the resync
// its book has started to replace, taking over from an earlier resync's
func (r *wsChannelRegistry) markFailed(conn websocket.Connection, s *subscription.Subscription, resync uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, c := range r.channels {
		if k.conn == conn && c.sub == s {
			c.resync = resync
			r.channels[k] = c
		}
	}
}

// renewable decides, in one look, how a resync's renewal of the connection's channel carrying the subscription itself
// proceeds. The channel marked for the resync is unsubscribed and subscribed again, and its ID returned, or only
// subscribed again once unsubscribed. A channel with another mark, or none, has been renewed since, which its ID cannot
// tell, as Bitfinex reuses them. One whose request is awaited waits, as the request's subscriber abandons it should the
// wait fail. Any other has been dropped, or unsubscribed for a later resync's renewal to subscribe again. A
// subscriber's request is abandoned only while awaited, and a renewal's request is never awaited
func (r *wsChannelRegistry) renewable(conn websocket.Connection, s *subscription.Subscription, resync uint64) (channelID uint64, mapped bool, err error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for k, c := range r.channels {
		if k.conn == conn && c.sub == s {
			if _, ok := r.awaited[c.subID]; ok {
				return 0, false, errWebsocketChannelAwaited
			}
			if c.resync != resync {
				return 0, false, errWebsocketChannelRenewed
			}
			return k.id, true, nil
		}
	}
	if slices.Contains(r.parked, wsPendingSubscription{conn: conn, sub: s, resync: resync}) {
		return 0, false, nil
	}
	return 0, false, errWebsocketChannelDropped
}

// removePending forgets a subscription request, as Bitfinex has replied to it or never received it
func (r *wsChannelRegistry) removePending(subID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.pending, subID)
	delete(r.dropped, subID)
}

// dropPending marks the requests of a connection's subscriptions equal to s as no longer wanted, so that a confirmation
// still to come is unsubscribed rather than mapped
func (r *wsChannelRegistry) dropPending(conn websocket.Connection, s *subscription.Subscription) {
	r.mu.Lock()
	defer r.mu.Unlock()
	match := parkedMatch(conn, s)
	for subID, p := range r.pending {
		if match(p) {
			r.dropped[subID] = struct{}{}
		}
	}
}

// confirm maps the channel ID Bitfinex gave a subscription request to its subscription, however late the confirmation,
// reporting whether it did: the channel of a request dropped meanwhile drains instead
func (r *wsChannelRegistry) confirm(subID string, conn websocket.Connection, channelID uint64) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.pending[subID]
	if !ok || p.conn != conn {
		return false, fmt.Errorf("%w: subscription %q confirmed as channel %d", errWebsocketChannelUnknown, subID, channelID)
	}
	delete(r.pending, subID)
	k := wsChannelKey{conn: conn, id: channelID}
	if _, ok := r.dropped[subID]; ok {
		delete(r.dropped, subID)
		r.draining[k] = struct{}{}
		return false, nil
	}
	r.channels[k] = wsMappedChannel{sub: p.sub, subID: subID}
	r.parked = slices.DeleteFunc(r.parked, func(parked wsPendingSubscription) bool { return parked.conn == conn && parked.sub == p.sub })
	return true, nil
}

// abandon forgets an awaited request whose wait for its confirmation failed, as the manager records no subscription for
// it, returning the ID of a channel its confirmation has already mapped, which drains until Bitfinex unsubscribes it. A
// confirmation still to come drains in turn. A channel another request has taken over since is left to it, as the
// manager may record that request's subscription. No renewal can have replaced the channel, as one is renewed only once
// the request that mapped it is no longer awaited
func (r *wsChannelRegistry) abandon(subID string) (uint64, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.awaited, subID)
	if _, ok := r.pending[subID]; ok {
		r.dropped[subID] = struct{}{}
		return 0, false
	}
	for k, c := range r.channels {
		if c.subID == subID {
			delete(r.channels, k)
			r.draining[k] = struct{}{}
			return k.id, true
		}
	}
	return 0, false
}

// isDraining reports whether a connection's channel is draining, its request no longer wanted
func (r *wsChannelRegistry) isDraining(conn websocket.Connection, channelID uint64) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.draining[wsChannelKey{conn: conn, id: channelID}]
	return ok
}

// drained forgets a draining channel Bitfinex has unsubscribed, reporting whether it was draining
func (r *wsChannelRegistry) drained(conn websocket.Connection, channelID uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := wsChannelKey{conn: conn, id: channelID}
	_, ok := r.draining[k]
	delete(r.draining, k)
	return ok
}

// adopt maps a connection's channel to s, for the request subID refused as its duplicate, when it carries a subscription
// equal to s, reporting whether it does: Bitfinex refuses a second subscription to a channel it confirmed after the
// first's request stopped waiting. The channel's book failed or not as before, so its mark is kept
func (r *wsChannelRegistry) adopt(conn websocket.Connection, channelID uint64, s *subscription.Subscription, subID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := wsChannelKey{conn: conn, id: channelID}
	carried, ok := r.channels[k]
	if !ok || !(subscription.ExactKey{Subscription: s}).Match(subscription.ExactKey{Subscription: carried.sub}) {
		return false
	}
	r.channels[k] = wsMappedChannel{sub: s, subID: subID, resync: carried.resync}
	r.parked = slices.DeleteFunc(r.parked, func(parked wsPendingSubscription) bool { return parked.conn == conn && parked.sub == s })
	return true
}

// get returns the subscription a connection's channel carries, or nil
func (r *wsChannelRegistry) get(conn websocket.Connection, channelID uint64) *subscription.Subscription {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.channels[wsChannelKey{conn: conn, id: channelID}].sub
}

// idOf returns the ID of the connection's channel carrying a subscription
func (r *wsChannelRegistry) idOf(conn websocket.Connection, s *subscription.Subscription) (uint64, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	key := subscription.ExactKey{Subscription: s}
	for k, c := range r.channels {
		if k.conn == conn && key.Match(subscription.ExactKey{Subscription: c.sub}) {
			return k.id, true
		}
	}
	return 0, false
}

// withBooks calls fn with the order book subscriptions the channels of open connections carry, holding the registry
// until it returns, so that no channel is mapped meanwhile
func (r *wsChannelRegistry) withBooks(fn func([]*subscription.Subscription)) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	books := make([]*subscription.Subscription, 0, len(r.channels))
	for k, c := range r.channels {
		if c.sub.Channel == subscription.OrderbookChannel && !isConnectionClosed(k.conn) {
			books = append(books, c.sub)
		}
	}
	fn(books)
}

// remove forgets a connection's channel
func (r *wsChannelRegistry) remove(conn websocket.Connection, channelID uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.channels, wsChannelKey{conn: conn, id: channelID})
}

// park forgets a connection's channel, which Bitfinex has unsubscribed, keeping its subscription for a renewal to
// subscribe again
func (r *wsChannelRegistry) park(conn websocket.Connection, channelID uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := wsChannelKey{conn: conn, id: channelID}
	if c, ok := r.channels[k]; ok {
		delete(r.channels, k)
		r.parked = append(r.parked, wsPendingSubscription{conn: conn, sub: c.sub, resync: c.resync})
	}
}

// unpark forgets the subscriptions equal to s whose channels Bitfinex has unsubscribed, as they are no longer wanted
func (r *wsChannelRegistry) unpark(conn websocket.Connection, s *subscription.Subscription) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.parked = slices.DeleteFunc(r.parked, parkedMatch(conn, s))
}

// parkedMatch matches a parked subscription of a connection equal to s
func parkedMatch(conn websocket.Connection, s *subscription.Subscription) func(wsPendingSubscription) bool {
	key := subscription.ExactKey{Subscription: s}
	return func(p wsPendingSubscription) bool {
		return p.conn == conn && key.Match(subscription.ExactKey{Subscription: p.sub})
	}
}

// pruneClosed forgets the channels and requests of closed connections, whose replacements Bitfinex numbers afresh
func (r *wsChannelRegistry) pruneClosed() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k := range r.channels {
		if isConnectionClosed(k.conn) {
			delete(r.channels, k)
		}
	}
	for subID, p := range r.pending {
		if isConnectionClosed(p.conn) {
			delete(r.pending, subID)
			delete(r.dropped, subID)
		}
	}
	for k := range r.draining {
		if isConnectionClosed(k.conn) {
			delete(r.draining, k)
		}
	}
	r.parked = slices.DeleteFunc(r.parked, func(p wsPendingSubscription) bool { return isConnectionClosed(p.conn) })
}

// wsSharedChannels holds the spot subscriptions whose channels carry margin's data too, by their requests: spot and
// margin trade the same markets, so one channel serves both when they ask for the same one
type wsSharedChannels struct {
	requests atomic.Pointer[map[string]*subscription.Subscription]
}

// set replaces the shared channels with those the subscriptions were last generated with, returning the spot
// subscriptions whose channels no longer carry margin's data
func (w *wsSharedChannels) set(requests map[string]*subscription.Subscription) []*subscription.Subscription {
	previous := w.requests.Swap(&requests)
	if previous == nil {
		return nil
	}
	dropped := make([]*subscription.Subscription, 0, len(*previous))
	for request, s := range *previous {
		if _, ok := requests[request]; !ok {
			dropped = append(dropped, s)
		}
	}
	return dropped
}

// carriesMargin reports whether a subscription's channel carries margin's data as well as spot's
func (w *wsSharedChannels) carriesMargin(s *subscription.Subscription) bool {
	if s.Asset != asset.Spot {
		return false
	}
	requests := w.requests.Load()
	if requests == nil {
		return false
	}
	_, ok := (*requests)[s.QualifiedChannel]
	return ok
}

// BalanceInfo is the value of the account's assets, which the websocket sends as it changes
type BalanceInfo struct {
	AssetsUnderManagement float64 `tuple:"0"`
	// NetAssetsUnderManagement is AssetsUnderManagement less the account's liabilities
	NetAssetsUnderManagement float64 `tuple:"1"`
}

// UnmarshalJSON decodes a balance info array
func (b *BalanceInfo) UnmarshalJSON(data []byte) error { return json.UnmarshalTuple(data, b) }

// wsNotificationSignature returns the signature matching a notification with the input request it answers, from the
// ID of the order or offer it carries, or the client order ID a new order is placed with. A request whose
// notification identifies none is sent alone, and matched by the notification's type
func wsNotificationSignature(n *Notification[json.RawMessage]) string {
	var position string
	switch n.Type {
	case wsOrderNewRequest:
		position = "[2]"
	case wsOrderUpdateRequest, wsOrderCancelRequest, wsFundingOfferCancelRequest:
		position = "[0]"
	case wsOrderCancelMultiRequest, wsFundingOfferNewRequest:
		return n.Type
	default:
		return ""
	}
	id, err := jsonparser.GetInt(n.Data, position)
	if err != nil {
		return ""
	}
	return wsInputSignature(n.Type, strconv.FormatInt(id, 10))
}

// wsInputSignature returns the signature matching an input request with its notification
func wsInputSignature(notificationType, id string) string {
	return notificationType + ":" + id
}
