package okx

import (
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	"github.com/thrasher-corp/gocryptotrader/log"
	"github.com/thrasher-corp/gocryptotrader/types"
)

var (
	errInvalidOrderbookSequence  = errors.New("invalid orderbook sequence")
	errOrderbookSnapshotPending  = errors.New("orderbook snapshot pending")
	errOrderbookChecksumMismatch = errors.New("orderbook checksum mismatch")
	errOrderbookSourceChanged    = errors.New("orderbook updated by another channel than its snapshot's")
)

// The channels which keep an instrument's order book, deepest first and, at
// one depth, tick-by-tick before 100 ms pushes and organic before consolidated
// RPI depth. A book is kept by the deepest of them its instrument is
// subscribed or being subscribed to; the pushes of the others are relayed as
// they arrive.
var (
	orderBookDepthChannels       = []string{channelOrderBooksTBT, channelOrderBooks, channelOrderBooksRPI, channelOrderBooks50TBT, channelOrderBooks5, channelBBOTBT}
	spreadOrderBookDepthChannels = []string{channelSpreadOrderBooksTBT, channelSpreadOrderBooks5, channelSpreadBBOTBT}
)

// qualifiedChannelKey finds a subscription by its exact subscription argument
type qualifiedChannelKey string

// Match implements subscription.MatchableKey
func (k qualifiedChannelKey) Match(eachKey subscription.MatchableKey) bool {
	s := eachKey.GetSubscription()
	return s != nil && s.QualifiedChannel == string(k)
}

// GetSubscription implements subscription.MatchableKey
func (k qualifiedChannelKey) GetSubscription() *subscription.Subscription {
	return &subscription.Subscription{QualifiedChannel: string(k)}
}

// String implements subscription.MatchableKey
func (k qualifiedChannelKey) String() string {
	return string(k)
}

// GetQualifiedChannel implements subscription.QualifiedChannelKey, so the
// store looks the argument up in its index
func (k qualifiedChannelKey) GetQualifiedChannel() string {
	return string(k)
}

// keepsOrderBook returns whether a push on an order book channel keeps the
// book of the instrument or spread id, which it does unless a deeper channel of
// depthChannels is subscribed, or being subscribed, for it; idField names id
// in the argument, as instId or sprdId
func (e *Exchange) keepsOrderBook(channel string, depthChannels []string, idField string, id currency.Pair) bool {
	return e.keepingOrderBook(channel, depthChannels, idField, id, true) == channel
}

// keepingOrderBook returns the order book channel whose pushes keep the book
// of the instrument or spread id: the deepest channel of depthChannels
// subscribed for it, or being subscribed when requested is set, or channel
// when none deeper is; idField names id in the argument, as instId or sprdId
func (e *Exchange) keepingOrderBook(channel string, depthChannels []string, idField string, id currency.Pair, requested bool) string {
	// The arguments are built as channelArgument marshals them, since marshalling
	// on every push costs several times the lookups
	argumentEnd := `","` + idField + `":"` + id.String() + `"}`
	for _, deeper := range depthChannels {
		if deeper == channel {
			break
		}
		argument := `{"channel":"` + deeper + argumentEnd
		// A subscription is tracked before its request is released, so the request is looked up first
		if (requested && e.subscriptionRequests.isRequested(argument)) || e.Websocket.GetSubscription(qualifiedChannelKey(argument)) != nil {
			return deeper
		}
	}
	return channel
}

// orderBookArgument returns the subscription argument of an order book channel
// for an instrument or spread id, as channelArgument marshals it
func orderBookArgument(channel string, id currency.Pair) string {
	idField := "instId"
	if strings.HasPrefix(channel, "sprd-") {
		idField = "sprdId"
	}
	return `{"channel":"` + channel + `","` + idField + `":"` + id.String() + `"}`
}

// orderBookSubscription returns the order book argument a subscription
// argument subscribes to, as orderBookArgument builds it from the argument's
// channel and ID, which the requests decode as they send it, whatever the
// argument's other members; an argument of another channel, or naming no ID,
// subscribes to no book
func orderBookSubscription(argument string) string {
	var arg SubscriptionArgument
	if json.Unmarshal([]byte(argument), &arg) != nil {
		return ""
	}
	id := arg.InstrumentID
	switch {
	case slices.Contains(orderBookDepthChannels, arg.Channel):
	case slices.Contains(spreadOrderBookDepthChannels, arg.Channel):
		id = arg.SpreadID
	default:
		return ""
	}
	if id.IsEmpty() {
		return ""
	}
	return orderBookArgument(arg.Channel, id)
}

// orderBookStates holds, by instrument or spread ID, the lock ordering the
// pushes applied to each order book, the channel whose snapshot the book was
// loaded from, a record of each asset's book, the updates applied at the
// books' latest push time, and the order book arguments whose book needs a
// fresh snapshot on their channel's next push finding it without one: their
// recovery waits for their subscription to be tracked on its connection, or
// their snapshot was relayed while a deeper channel kept the book or was
// being subscribed, or reached no enabled asset. It counts the pushes applied
// to the books, so those
// applied to an ID's books are ordered as they were applied. An ID's lock is
// kept while a push holds or awaits it or its book is loaded. It also holds
// the arguments whose subscriptions on a connection a recovery is
// resubscribing.
type orderBookStates struct {
	mu      sync.Mutex
	locks   map[string]*orderBookLock
	sources map[string]string
	// deferred maps each argument whose recovery is deferred to its ID
	deferred   map[string]string
	records    map[string]map[asset.Item]orderBookRecord
	chains     map[string]orderBookChain
	pushes     uint64
	recovering map[recoveryKey]bool
}

// recoveryKey identifies the subscriptions to an order book argument which a
// connection holds
type recoveryKey struct {
	conn     websocket.Connection
	argument string
}

// orderBookRecord records the channel whose snapshot an asset's book was
// loaded from, or the book it was copied from was, the push holding its state
// as counted when it was applied and the time it was pushed at, whether it
// was copied from a REST snapshot, which the store does not mark, whether
// its latest state failed to relay, and whether it missed a push on its
// channel while its asset was disabled, which invalidated it with no recovery
// requested. A book recorded by no push is one left after the ID's records
// were forgotten, of which only a failed relay or a REST snapshot is kept, as
// the store keeps the book.
type orderBookRecord struct {
	channel   string
	push      uint64
	updated   time.Time
	rest      bool
	unrelayed bool
	missed    bool
}

// pushedLater returns whether a record holds the state a channel's pushes
// left, rather than a REST snapshot or another channel's, at a push time after
// a time
func (r orderBookRecord) pushedLater(channel string, t time.Time) bool {
	return r.channel == channel && !r.rest && r.updated.After(t)
}

// orderBookChain maps the sequence ID each update applied to an ID's books at
// a push time continued from to its own, which orders books within the push
// time, as OKX can reset its sequence IDs to a lower value. The updates no
// longer order the books once one returns to a sequence ID they passed, or two
// continue from or to the same sequence ID differently, as a sequence ID then
// names more than one state.
type orderBookChain struct {
	pushed    time.Time
	next      map[int64]int64
	previous  map[int64]int64
	ambiguous bool
}

// orderBookLock orders the pushes applied to an ID's order books
type orderBookLock struct {
	sync.Mutex
	// users counts the pushes holding or awaiting the lock
	users int
}

// lock locks and returns the lock ordering the pushes applied to an ID's order
// books, so that the connections pushing them change a book and the channel
// recorded as its source together
func (s *orderBookStates) lock(id string) *orderBookLock {
	s.mu.Lock()
	if s.locks == nil {
		s.locks = make(map[string]*orderBookLock)
	}
	l, ok := s.locks[id]
	if !ok {
		l = new(orderBookLock)
		s.locks[id] = l
	}
	l.users++
	s.mu.Unlock()
	l.Lock()
	return l
}

// tryLock locks and returns an ID's lock unless a push holds or awaits it
func (s *orderBookStates) tryLock(id string) *orderBookLock {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.locks == nil {
		s.locks = make(map[string]*orderBookLock)
	}
	l, ok := s.locks[id]
	if !ok {
		l = new(orderBookLock)
		s.locks[id] = l
	}
	if l.users != 0 || !l.TryLock() {
		return nil
	}
	l.users++
	return l
}

// unlock unlocks an ID's lock, which is forgotten once no push holds or awaits
// it and no book of the ID is loaded
func (s *orderBookStates) unlock(id string, l *orderBookLock) {
	l.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	l.users--
	if _, loaded := s.sources[id]; l.users == 0 && !loaded && s.locks[id] == l {
		delete(s.locks, id)
	}
}

// ids returns the IDs with a book loaded or recorded, or a recovery deferred
func (s *orderBookStates) ids() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make(map[string]struct{}, len(s.sources)+len(s.records)+len(s.deferred))
	for id := range s.sources {
		ids[id] = struct{}{}
	}
	for id := range s.records {
		ids[id] = struct{}{}
	}
	for _, id := range s.deferred {
		ids[id] = struct{}{}
	}
	return slices.Collect(maps.Keys(ids))
}

// forget drops the source, updates and records of an ID's books which no
// subscription keeps, apart from their failed relays and which hold a REST
// snapshot, as the store keeps the books, and the deferred recoveries of the
// arguments no longer subscribed, handing each to keeping, the argument of the
// deepest channel subscribed, when one is; the caller holds the ID's lock
func (s *orderBookStates) forget(id string, kept bool, unsubscribed []string, keeping string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !kept {
		delete(s.sources, id)
		delete(s.chains, id)
		books := s.records[id]
		for a, book := range books {
			if book.rest || book.unrelayed {
				books[a] = orderBookRecord{rest: book.rest, unrelayed: book.unrelayed}
			} else {
				delete(books, a)
			}
		}
		if len(books) == 0 {
			delete(s.records, id)
		}
	}
	for _, argument := range unsubscribed {
		if _, deferred := s.deferred[argument]; deferred && keeping != "" {
			s.deferred[keeping] = id
		}
		delete(s.deferred, argument)
	}
}

// load records the channel whose snapshot an ID's books were loaded from. The
// snapshot leaves no recovery deferred for the channel's argument unless
// deferred, as when it missed a subscribed book the store does not hold.
func (s *orderBookStates) load(id, channel, argument string, deferred bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sources == nil {
		s.sources = make(map[string]string)
	}
	s.sources[id] = channel
	if !deferred {
		delete(s.deferred, argument)
		return
	}
	if s.deferred == nil {
		s.deferred = make(map[string]string)
	}
	s.deferred[argument] = id
}

// handOver records a channel updating a book as the channel it is loaded from,
// and returns the channel whose snapshot the book held, if one is recorded, and
// whether that was another
func (s *orderBookStates) handOver(id, channel string) (source string, changed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	source = s.sources[id]
	if source == "" || source == channel {
		return source, false
	}
	s.sources[id] = channel
	return source, true
}

// record returns an ID's records of its books, which it makes when there are
// none; the caller holds mu
func (s *orderBookStates) record(id string) map[asset.Item]orderBookRecord {
	if s.records == nil {
		s.records = make(map[string]map[asset.Item]orderBookRecord)
	}
	books := s.records[id]
	if books == nil {
		books = make(map[asset.Item]orderBookRecord)
		s.records[id] = books
	}
	return books
}

// loadBooks records that an ID's books of assets were loaded from a snapshot
// pushed on a channel at a time, and that those of unrelayed failed to relay
func (s *orderBookStates) loadBooks(id, channel string, updated time.Time, assets, unrelayed []asset.Item) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pushes++
	books := s.record(id)
	for _, a := range assets {
		books[a] = orderBookRecord{channel: channel, push: s.pushes, updated: updated, unrelayed: slices.Contains(unrelayed, a)}
	}
}

// applyUpdate records an update applied to an ID's books of assets, which
// those of unrelayed failed to relay, as continuing the updates applied at its
// push time; an update pushed at a later time starts them afresh, and one
// pushed at an earlier time continues none
func (s *orderBookStates) applyUpdate(id string, push *orderBookPush, assets, unrelayed []asset.Item) {
	if len(assets) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pushes++
	books := s.record(id)
	for _, a := range assets {
		book := books[a]
		book.push, book.updated, book.rest, book.unrelayed = s.pushes, push.updated, false, slices.Contains(unrelayed, a)
		books[a] = book
	}
	chain, ok := s.chains[id]
	switch {
	case ok && push.updated.Before(chain.pushed):
		return
	case !ok || push.updated.After(chain.pushed):
		chain = orderBookChain{pushed: push.updated, next: make(map[int64]int64), previous: make(map[int64]int64)}
	}
	from, to := push.previousSequenceID, push.sequenceID
	next, continued := chain.next[from]
	_, reached := chain.previous[to]
	switch {
	case chain.ambiguous || (continued && next == to):
	case continued || reached || chain.leads(to, from):
		chain.ambiguous = true
	default:
		chain.next[from], chain.previous[to] = to, from
	}
	if s.chains == nil {
		s.chains = make(map[string]orderBookChain)
	}
	s.chains[id] = chain
}

// current returns whether own, an ID's book of asset a, is as current as
// other, its book of asset b, and whether own's latest state failed to relay.
// A REST snapshot holds no push, so it is behind a book loaded by pushes, and
// of two the later is ahead, then the one the store inserted later. A book
// recorded by no push, as one left after the ID's records were forgotten, is
// behind a recorded one. At the same push time and sequence ID, a book loaded
// from the channel the ID's books are pushed on is ahead of one loaded from
// another, as the updates continue only it, and identical books are the same
// state. Otherwise a later push time is ahead, and within a push time a book
// is behind one whose sequence ID the updates applied at that time lead to
// from its own. When nothing else orders two books, as when the updates at
// their push time return to a sequence ID, the one whose push was applied
// later is ahead, which for books recorded by no push is the one the store
// inserted later. A book of the channel the ID's books are pushed on is not
// preferred to one ahead of it: an update applies to no book loaded from
// another channel, so one ahead is recovered rather than rolled back.
func (s *orderBookStates) current(id string, a, b asset.Item, own, other *orderbook.Book) (current, unrelayed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ownRecord, otherRecord := s.records[id][a], s.records[id][b]
	unrelayed = ownRecord.unrelayed
	ownREST, otherREST := own.RestSnapshot || ownRecord.rest, other.RestSnapshot || otherRecord.rest
	switch {
	case ownREST != otherREST:
		return otherREST, unrelayed
	case ownREST && !own.LastUpdated.Equal(other.LastUpdated):
		return own.LastUpdated.After(other.LastUpdated), unrelayed
	case ownREST:
		return !other.InsertedAt.After(own.InsertedAt), unrelayed
	case (ownRecord.push == 0) != (otherRecord.push == 0):
		return ownRecord.push != 0, unrelayed
	case ownRecord.push != 0 && ownRecord.push == otherRecord.push:
		return true, unrelayed
	}
	if own.LastUpdateID == other.LastUpdateID && own.LastUpdated.Equal(other.LastUpdated) {
		source := s.sources[id]
		if ownSource, otherSource := ownRecord.channel == source, otherRecord.channel == source; ownSource != otherSource {
			return ownSource, unrelayed
		}
		if sameBook(own, other) {
			return true, unrelayed
		}
	}
	switch {
	case !own.LastUpdated.Equal(other.LastUpdated):
		return own.LastUpdated.After(other.LastUpdated), unrelayed
	case ownRecord.push == 0:
		return !other.InsertedAt.After(own.InsertedAt), unrelayed
	}
	chain := s.chains[id]
	if chain.pushed.Equal(own.LastUpdated) {
		if chain.ambiguous {
			return ownRecord.push > otherRecord.push, unrelayed
		}
		switch {
		case chain.leads(own.LastUpdateID, other.LastUpdateID):
			return false, unrelayed
		case chain.leads(other.LastUpdateID, own.LastUpdateID):
			return true, unrelayed
		}
	}
	return ownRecord.push > otherRecord.push, unrelayed
}

// sameBook returns whether two books hold the same sequence ID, push time and
// levels
func sameBook(a, b *orderbook.Book) bool {
	return a.LastUpdateID == b.LastUpdateID && a.LastUpdated.Equal(b.LastUpdated) && slices.Equal(a.Bids, b.Bids) && slices.Equal(a.Asks, b.Asks)
}

// leads returns whether the updates lead from one sequence ID to another
func (c *orderBookChain) leads(from, to int64) bool {
	for range c.next {
		next, ok := c.next[from]
		if !ok {
			return false
		}
		if next == to {
			return true
		}
		from = next
	}
	return false
}

// holds returns whether an ID's book of an asset at lastUpdateID already holds
// a push on a channel, as another connection pushes the same updates: one
// heldBy reports, one pushed before the latest push of the channel the book
// holds, as a connection can deliver its updates after another connection's
// newer ones, or a reset the updates applied at its push time hold, of a book
// which took its state no earlier, as a book whose asset was disabled can miss
// a reset to a sequence ID it took before
func (s *orderBookStates) holds(id, channel string, a asset.Item, push *orderBookPush, lastUpdateID int64) bool {
	if push.heldBy(lastUpdateID) {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch book := s.records[id][a]; {
	case book.pushedLater(channel, push.updated):
		return true
	case push.sequenceID != lastUpdateID || book.updated.Before(push.updated):
		return false
	}
	chain := s.chains[id]
	next, ok := chain.next[push.previousSequenceID]
	return ok && next == push.sequenceID && !chain.ambiguous && chain.pushed.Equal(push.updated)
}

// lineage returns the asset of an ID's books of assets loaded from another
// channel than the one given, and the channel it was loaded from, which is
// empty when it is not recorded
func (s *orderBookStates) lineage(id, channel string, assets []asset.Item) (a asset.Item, loadedFrom string, other bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range assets {
		if book := s.records[id][a]; book.channel != channel {
			return a, book.channel, true
		}
	}
	return asset.Empty, "", false
}

// miss records that an ID's books loaded from a channel whose asset is not
// among those a push on the channel at a push time reaches miss the push,
// unless they hold a state pushed later, as a connection can deliver a push
// after another connection's newer one, and returns the assets of those which
// had missed none
func (s *orderBookStates) miss(id, channel string, assets []asset.Item, updated time.Time) []asset.Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	var missed []asset.Item
	for a, book := range s.records[id] {
		if book.channel == channel && !book.missed && !slices.Contains(assets, a) && !book.updated.After(updated) {
			book.missed = true
			s.records[id][a] = book
			missed = append(missed, a)
		}
	}
	return missed
}

// missed returns whether an ID's book of an asset, found invalid or missing,
// awaits no snapshot of a channel: a book recorded as missing
// a push while its asset was disabled, which no push recovering it reached
// since, or, once a snapshot of the channel loaded the ID's books, a book
// recorded from another channel or none, as one whose records were forgotten,
// as that snapshot reached no book of a disabled asset and the channel holding
// the book leaves another channel's snapshot unloaded
func (s *orderBookStates) missed(id, channel string, a asset.Item) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	book := s.records[id][a]
	return book.missed || (book.channel != channel && s.sources[id] == channel)
}

// awaitsRecovery returns whether an ID's book of an asset, found invalid or
// missing, awaits the snapshot of a recovery of a channel: its record holds
// the channel and no push it missed since
func (s *orderBookStates) awaitsRecovery(id, channel string, a asset.Item) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	book := s.records[id][a]
	return !book.missed && book.channel == channel
}

// awaitRecovery records that an ID's books of the assets the push recovering
// them reached await the snapshot of a recovery requested for a channel, so a
// push finding one before that snapshot does not request another, and the
// snapshot missing one whose asset is disabled by then records it as missing
// the push. A book the push did not reach keeps any miss recorded, as the
// snapshot need not arrive, as when OKX refuses the subscribe.
func (s *orderBookStates) awaitRecovery(id, channel string, assets []asset.Item) {
	if len(assets) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	books := s.record(id)
	for _, a := range assets {
		book := books[a]
		book.channel, book.missed = channel, false
		books[a] = book
	}
}

// unrelayed returns whether the latest state of an ID's book of an asset
// failed to relay
func (s *orderBookStates) unrelayed(id string, a asset.Item) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.records[id][a].unrelayed
}

// pushedFrom returns whether an ID's book of an asset holds the state a
// channel's pushes left, rather than a REST snapshot or another channel's, at
// a push time no earlier than the latest state its book of asset to held, as a
// connection can deliver a snapshot later than another connection's newer push
func (s *orderBookStates) pushedFrom(id string, a, to asset.Item, channel string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	book := s.records[id][a]
	return book.channel == channel && !book.rest && !book.updated.Before(s.records[id][to].updated)
}

// holdsLater returns whether an ID's book of an asset holds the state a
// channel's pushes left, rather than a REST snapshot or another channel's, at
// a push time after a time
func (s *orderBookStates) holdsLater(id string, a asset.Item, channel string, t time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.records[id][a].pushedLater(channel, t)
}

// pushedAfter returns whether an ID's book of an asset was last recorded
// holding a state pushed after a time
func (s *orderBookStates) pushedAfter(id string, a asset.Item, t time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.records[id][a].updated.After(t)
}

// reload records that an ID's book of asset to holds the state of its book of
// asset from, which it was loaded from or is identical to, or which is the same
// book when its state was relayed again, whether that book is a REST snapshot,
// and whether a load failed to relay
func (s *orderBookStates) reload(id string, from, to asset.Item, rest, failed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	book := s.records[id][from]
	book.rest, book.unrelayed = book.rest || rest, failed
	if book == (orderBookRecord{}) {
		delete(s.records[id], to)
		if len(s.records[id]) == 0 {
			delete(s.records, id)
		}
		return
	}
	s.record(id)[to] = book
}

// deferRecovery records that the book of an ID's argument needs a fresh
// snapshot on its channel's next push finding the book without one
func (s *orderBookStates) deferRecovery(id, argument string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deferred == nil {
		s.deferred = make(map[string]string)
	}
	s.deferred[argument] = id
}

// takeDeferredRecovery returns whether the book of an argument needs a
// deferred recovery, which it no longer needs once taken
func (s *orderBookStates) takeDeferredRecovery(argument string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, deferred := s.deferred[argument]
	delete(s.deferred, argument)
	return deferred
}

// beginRecovery records a recovery of the subscriptions to an argument which a
// connection holds and returns the function recording its end, or false while
// another is under way, as the two could each set some of the subscriptions
// resubscribing and fail on the rest before either sent anything
func (s *orderBookStates) beginRecovery(conn websocket.Connection, argument string) (end func(), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := recoveryKey{conn: conn, argument: argument}
	if s.recovering[k] {
		return nil, false
	}
	if s.recovering == nil {
		s.recovering = make(map[recoveryKey]bool)
	}
	s.recovering[k] = true
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.recovering, k)
	}, true
}

// retireOrderBooks forgets the order book state of the instruments and spreads
// whose books no subscription keeps, tracked or being subscribed, once their
// subscriptions end or a shutdown clears them, and hands each deferred recovery
// of an argument no longer subscribed to the deepest channel subscribed for its
// instrument or spread, whose pushes keep the book unless a deeper channel
// being subscribed loads it, or drops it when none is. Unless it waits, the IDs
// whose lock a push holds or awaits are left out, and it returns false if any
// was.
func (e *Exchange) retireOrderBooks(wait bool) bool {
	retired := true
	var tracked map[string]bool
	var trackedReleases uint64
	for _, id := range e.orderBookStates.ids() {
		// A subscription is tracked before its request is released, so one neither tracked when the tracked books are
		// read nor being subscribed when its argument is checked was released in between; a book examined across a
		// release is left to the retirement following each release
		releases := e.subscriptionRequests.released.Load()
		if tracked == nil || releases != trackedReleases {
			tracked, trackedReleases = e.trackedOrderBooks(), releases
		}
		var books *orderBookLock
		if wait {
			books = e.orderBookStates.lock(id)
		} else if books = e.orderBookStates.tryLock(id); books == nil {
			retired = false
			continue
		}
		var kept bool
		var unsubscribed []string
		var keeping string
		for _, depth := range []struct {
			channels []string
			idField  string
		}{{orderBookDepthChannels, "instId"}, {spreadOrderBookDepthChannels, "sprdId"}} {
			for _, channel := range depth.channels {
				argument := `{"channel":"` + channel + `","` + depth.idField + `":"` + id + `"}`
				switch {
				case tracked[argument]:
					kept = true
					if keeping == "" {
						keeping = argument
					}
				case e.subscriptionRequests.isRequested(argument):
					kept = true
				default:
					unsubscribed = append(unsubscribed, argument)
				}
			}
		}
		if e.subscriptionRequests.released.Load() == releases {
			e.orderBookStates.forget(id, kept, unsubscribed, keeping)
		}
		e.orderBookStates.unlock(id, books)
	}
	return retired
}

// trackedOrderBooks returns the order book arguments the tracked subscriptions
// subscribe to, so a subscription is found whatever its key and however its
// argument is spelt
func (e *Exchange) trackedOrderBooks() map[string]bool {
	subs := e.Websocket.GetSubscriptions()
	books := make(map[string]bool, len(subs))
	for _, s := range subs {
		if book := orderBookSubscription(s.QualifiedChannel); book != "" {
			books[book] = true
		}
	}
	return books
}

// pushAssets returns the assets a push is for: the asset of its instrument
// type, or every enabled asset holding its instrument
func (e *Exchange) pushAssets(arg *SubscriptionArgument) ([]asset.Item, error) {
	if arg.InstrumentType != "" {
		a, err := assetTypeFromInstrumentType(arg.InstrumentType)
		if err != nil {
			return nil, err
		}
		return []asset.Item{a}, nil
	}
	return e.getAssetsFromInstrumentID(arg.InstrumentID.String())
}

// wsProcessTickers processes tickers into the ticker store and relays those
// which processed; a pre-open instrument's ticker may quote its best ask
// below its best bid
func (e *Exchange) wsProcessTickers(ctx context.Context, data []byte) error {
	var resp WebsocketTickersPush
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	tickerPrices := make([]ticker.Price, 0, len(resp.Data))
	for i := range resp.Data {
		assets, err := e.pushAssets(&resp.Argument)
		if err != nil {
			return err
		}
		preOpen := e.instrumentPreOpen(resp.Data[i].InstrumentID.String(), resp.Data[i].TickerDataGenerationTime.Time())
		for _, a := range assets {
			baseVolume, quoteVolume := tickerVolumes(&resp.Data[i], a)
			tickerPrices = append(tickerPrices, ticker.Price{
				ExchangeName: e.Name,
				Open:         resp.Data[i].OpenPrice24Hour.Float64(),
				BaseVolume:   baseVolume,
				QuoteVolume:  quoteVolume,
				High:         resp.Data[i].HighestPrice24Hour.Float64(),
				Low:          resp.Data[i].LowestPrice24Hour.Float64(),
				Bid:          resp.Data[i].BestBidPrice.Float64(),
				Ask:          resp.Data[i].BestAskPrice.Float64(),
				BidSize:      resp.Data[i].BestBidSize.Float64(),
				AskSize:      resp.Data[i].BestAskSize.Float64(),
				Last:         resp.Data[i].LastTradePrice.Float64(),
				AssetType:    a,
				Pair:         resp.Data[i].InstrumentID,
				LastUpdated:  resp.Data[i].TickerDataGenerationTime.Time(),
				PreOpen:      preOpen,
			})
		}
	}
	processed, err := ticker.ProcessBatch(tickerPrices)
	if len(processed) == 0 {
		return err
	}
	return common.AppendError(err, e.Websocket.DataHandler.Send(ctx, processed))
}

// wsProcessCandles relays each candlestick of a candlestick push for every
// asset its instrument is enabled for
func (e *Exchange) wsProcessCandles(ctx context.Context, respRaw []byte) error {
	var resp WebsocketCandlesticksPush
	if err := json.Unmarshal(respRaw, &resp); err != nil {
		return err
	}
	if len(resp.Data) == 0 {
		return kline.ErrNoTimeSeriesDataToConvert
	}
	interval, err := candleChannelInterval(resp.Argument.Channel, channelCandle)
	if err != nil {
		return err
	}
	assets, err := e.pushAssets(&resp.Argument)
	if err != nil {
		return err
	}
	for i := range resp.Data {
		for _, a := range assets {
			if err := e.Websocket.DataHandler.Send(ctx, kline.Item{
				Pair:     resp.Argument.InstrumentID,
				Asset:    a,
				Exchange: e.Name,
				Interval: interval,
				Candles: []kline.Candle{{
					Time:   resp.Data[i].Timestamp.Time(),
					Open:   resp.Data[i].OpenPrice.Float64(),
					High:   resp.Data[i].HighestPrice.Float64(),
					Low:    resp.Data[i].LowestPrice.Float64(),
					Close:  resp.Data[i].ClosePrice.Float64(),
					Volume: candleVolume(resp.Data[i].Volume, resp.Data[i].VolumeCurrency, a),
				}},
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

// relayTrades relays trades to the trade feed and saves them, as the exchange
// is configured to; a relay which cannot deliver does not stop them saving.
// The trades are relayed first because saving normalises them in place.
func (e *Exchange) relayTrades(ctx context.Context, trades []trade.Data) error {
	var relayErr error
	if e.IsTradeFeedEnabled() {
		for i := range trades {
			if relayErr = e.Websocket.DataHandler.Send(ctx, trades[i]); relayErr != nil {
				break
			}
		}
	}
	if !e.IsSaveTradeDataEnabled() {
		return relayErr
	}
	return common.AppendError(relayErr, trade.AddTradesToBuffer(trades...))
}

// wsProcessTrades processes a trades or trades-all push
func (e *Exchange) wsProcessTrades(ctx context.Context, data []byte) error {
	if !e.IsSaveTradeDataEnabled() && !e.IsTradeFeedEnabled() {
		return nil
	}
	var resp WebsocketTradesPush
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	assets, err := e.pushAssets(&resp.Argument)
	if err != nil {
		return err
	}
	trades := make([]trade.Data, 0, len(resp.Data)*len(assets))
	for i := range resp.Data {
		for _, a := range assets {
			trades = append(trades, trade.Data{
				Amount:       resp.Data[i].Size.Float64(),
				AssetType:    a,
				CurrencyPair: resp.Data[i].InstrumentID,
				Exchange:     e.Name,
				Side:         resp.Data[i].Side,
				Timestamp:    resp.Data[i].Timestamp.Time().UTC(),
				TID:          resp.Data[i].TradeID,
				Price:        resp.Data[i].Price.Float64(),
			})
		}
	}
	return e.relayTrades(ctx, trades)
}

// wsProcessOptionTrades processes an option-trades push
func (e *Exchange) wsProcessOptionTrades(ctx context.Context, data []byte) error {
	if !e.IsSaveTradeDataEnabled() && !e.IsTradeFeedEnabled() {
		return nil
	}
	var resp WebsocketOptionTradesPush
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	trades := make([]trade.Data, len(resp.Data))
	for i := range resp.Data {
		trades[i] = trade.Data{
			Amount:       resp.Data[i].Size.Float64(),
			AssetType:    asset.Options,
			CurrencyPair: resp.Data[i].InstrumentID,
			Exchange:     e.Name,
			Side:         resp.Data[i].Side,
			Timestamp:    resp.Data[i].Timestamp.Time(),
			TID:          resp.Data[i].TradeID,
			Price:        resp.Data[i].Price.Float64(),
		}
	}
	return e.relayTrades(ctx, trades)
}

// wsProcessPublicBlockTrades processes a public-block-trades push, whose
// trades OKX pushes 15 minutes after execution
func (e *Exchange) wsProcessPublicBlockTrades(ctx context.Context, data []byte) error {
	if !e.IsSaveTradeDataEnabled() && !e.IsTradeFeedEnabled() {
		return nil
	}
	var resp WebsocketPublicBlockTradesPush
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	assets, err := e.pushAssets(&resp.Argument)
	if err != nil {
		return err
	}
	trades := make([]trade.Data, 0, len(resp.Data)*len(assets))
	for i := range resp.Data {
		for _, a := range assets {
			trades = append(trades, trade.Data{
				Amount:       resp.Data[i].Size.Float64(),
				AssetType:    a,
				CurrencyPair: resp.Data[i].InstrumentID,
				Exchange:     e.Name,
				Side:         resp.Data[i].Side,
				Timestamp:    resp.Data[i].Timestamp.Time(),
				TID:          resp.Data[i].TradeID,
				Price:        resp.Data[i].Price.Float64(),
			})
		}
	}
	return e.relayTrades(ctx, trades)
}

// orderBookPush holds the levels, sequence and checksum of an order book push;
// the checksum is OKX's signed CRC32 as its bits, and zero when OKX sends none
type orderBookPush struct {
	asks, bids         orderbook.Levels
	updated            time.Time
	previousSequenceID int64
	sequenceID         int64
	checksum           uint32
}

// heldBy returns whether a book at lastUpdateID already holds the push: a stale
// update, or a keep-alive, which OKX pushes with an unchanged sequence ID
func (p *orderBookPush) heldBy(lastUpdateID int64) bool {
	return p.sequenceID == lastUpdateID && p.previousSequenceID <= lastUpdateID
}

// keepAlive returns whether an update is the keep-alive OKX pushes for a book
// which has not changed, repeating its sequence ID without levels
func (p *orderBookPush) keepAlive() bool {
	return p.previousSequenceID == p.sequenceID && len(p.asks) == 0 && len(p.bids) == 0
}

func newOrderBookPush(data *WebsocketOrderBook) *orderBookPush {
	return &orderBookPush{
		asks:               orderBookLevels(data.Asks),
		bids:               orderBookLevels(data.Bids),
		updated:            data.Timestamp.Time(),
		previousSequenceID: data.PreviousSequenceID,
		sequenceID:         data.SequenceID,
	}
}

// orderBookChecksum returns the CRC32 checksum OKX documents for an order book:
// the price and size, as sent, of its first 25 bids and asks, alternating from
// the best bid and joined by colons
func orderBookChecksum(b *orderbook.Book) uint32 {
	var s strings.Builder
	for i := range 25 {
		for _, levels := range [2]orderbook.Levels{b.Bids, b.Asks} {
			if i >= len(levels) {
				continue
			}
			if s.Len() != 0 {
				s.WriteByte(':')
			}
			s.WriteString(levels[i].StrPrice)
			s.WriteByte(':')
			s.WriteString(levels[i].StrAmount)
		}
	}
	return crc32.ChecksumIEEE([]byte(s.String()))
}

// orderBookLevels converts order book levels of price, size, a deprecated or
// RPI size, and order count
func orderBookLevels(levels [][4]types.Number) orderbook.Levels {
	l := make(orderbook.Levels, len(levels))
	for i := range levels {
		l[i] = orderbook.Level{Price: levels[i][0].Float64(), Amount: levels[i][1].Float64(), OrderCount: levels[i][3].Int64()}
	}
	return l
}

// spreadOrderBookLevels converts spread order book levels of price, size and
// order count, keeping the price and size as sent, which the checksum is
// calculated from
func spreadOrderBookLevels(levels [][3]types.PreciseNumber) orderbook.Levels {
	l := make(orderbook.Levels, len(levels))
	for i := range levels {
		l[i] = orderbook.Level{
			Price:      levels[i][0].Float64(),
			StrPrice:   levels[i][0].String(),
			Amount:     levels[i][1].Float64(),
			StrAmount:  levels[i][1].String(),
			OrderCount: levels[i][2].Int64(),
		}
	}
	return l
}

// wsProcessOrderBooks processes an instrument's order book push: books5 and
// bbo-tbt push snapshots without an action, the other order book channels a
// snapshot followed by updates. A push for an instrument no asset is enabled
// for misses the books loaded from its channel, as missOrderBooks handles,
// and a snapshot of a channel with updates defers the channel's recovery, as
// it was the replacement any of its books awaited.
func (e *Exchange) wsProcessOrderBooks(ctx context.Context, conn websocket.Connection, data []byte) error {
	var resp WebsocketOrderBookPush
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	snapshotOnly := resp.Argument.Channel == channelOrderBooks5 || resp.Argument.Channel == channelBBOTBT
	if (snapshotOnly && resp.Action != "" && resp.Action != wsOrderbookSnapshot) ||
		(!snapshotOnly && resp.Action != wsOrderbookUpdate && resp.Action != wsOrderbookSnapshot) {
		return fmt.Errorf("%w, %s", orderbook.ErrInvalidAction, resp.Action)
	}
	if !resp.Argument.InstrumentID.IsPopulated() {
		return currency.ErrCurrencyPairsEmpty
	}
	assets, err := e.pushAssets(&resp.Argument)
	if err != nil && !errors.Is(err, asset.ErrNotEnabled) {
		return err
	}
	pair := resp.Argument.InstrumentID
	pair.Delimiter = currency.DashDelimiter
	id := pair.String()
	books := e.orderBookStates.lock(id)
	defer e.orderBookStates.unlock(id, books)
	snapshot := snapshotOnly || resp.Action == wsOrderbookSnapshot
	if err != nil {
		for i := range resp.Data {
			e.missOrderBooks(pair, resp.Argument.Channel, nil, newOrderBookPush(&resp.Data[i]), snapshot)
		}
		if !snapshotOnly && resp.Action == wsOrderbookSnapshot {
			e.orderBookStates.deferRecovery(id, orderBookArgument(resp.Argument.Channel, pair))
		}
		return err
	}
	if !e.keepsOrderBook(resp.Argument.Channel, orderBookDepthChannels, "instId", pair) {
		if !snapshotOnly && resp.Action == wsOrderbookSnapshot {
			e.orderBookStates.deferRecovery(id, orderBookArgument(resp.Argument.Channel, pair))
		}
		return e.Websocket.DataHandler.Send(ctx, &resp)
	}
	for i := range resp.Data {
		if err := e.applyOrderBookPush(ctx, conn, resp.Argument.Channel, pair, assets, newOrderBookPush(&resp.Data[i]), snapshot); err != nil {
			return err
		}
	}
	return nil
}

// wsProcessSpreadOrderBooks processes a spread's order book push: sprd-books5
// and sprd-bbo-tbt push snapshots without an action, sprd-books-l2-tbt a
// snapshot followed by updates
func (e *Exchange) wsProcessSpreadOrderBooks(ctx context.Context, conn websocket.Connection, data []byte) error {
	var resp WebsocketSpreadOrderBookPush
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	snapshotOnly := resp.Argument.Channel != channelSpreadOrderBooksTBT
	if (snapshotOnly && resp.Action != "" && resp.Action != wsOrderbookSnapshot) ||
		(!snapshotOnly && resp.Action != wsOrderbookUpdate && resp.Action != wsOrderbookSnapshot) {
		return fmt.Errorf("%w, %s", orderbook.ErrInvalidAction, resp.Action)
	}
	if !resp.Argument.SpreadID.IsPopulated() {
		return currency.ErrCurrencyPairsEmpty
	}
	id := resp.Argument.SpreadID.String()
	books := e.orderBookStates.lock(id)
	defer e.orderBookStates.unlock(id, books)
	if !e.keepsOrderBook(resp.Argument.Channel, spreadOrderBookDepthChannels, "sprdId", resp.Argument.SpreadID) {
		return e.Websocket.DataHandler.Send(ctx, &resp)
	}
	for i := range resp.Data {
		push := &orderBookPush{
			asks:               spreadOrderBookLevels(resp.Data[i].Asks),
			bids:               spreadOrderBookLevels(resp.Data[i].Bids),
			updated:            resp.Data[i].Timestamp.Time(),
			previousSequenceID: resp.Data[i].PreviousSequenceID,
			sequenceID:         resp.Data[i].SequenceID,
			checksum:           uint32(resp.Data[i].Checksum), //nolint:gosec // The signed CRC32 keeps its 32 bits
		}
		if err := e.applyOrderBookPush(ctx, conn, resp.Argument.Channel, resp.Argument.SpreadID, []asset.Item{asset.Spread}, push, snapshotOnly || resp.Action == wsOrderbookSnapshot); err != nil {
			return err
		}
	}
	return nil
}

// applyOrderBookPush loads a snapshot or applies an update to the order books
// of a pair's assets, once the books loaded from the channel whose asset the
// push does not reach are invalidated, as missOrderBooks does, which for an
// update follows its invalid books taking their equivalents', as
// wsProcessUpdateOrderBook does. A sequence gap, an invalid book or an update
// from another channel than the one whose snapshot the book holds, or to a
// valid book holding no recorded channel's snapshot, resubscribes the channel
// for a fresh snapshot, and the errors relaying the books updated are returned
// beside it. A channel's snapshot which does not load leaves the books as they
// were, unless they hold another channel's snapshot: then they are invalidated
// and the channel resubscribed. A recovery deferred, as one whose subscription
// is not yet tracked on the connection, runs on the channel's next push finding
// a book without one, an update which applies to the other books included. A
// snapshot loaded leaves no recovery deferred unless it missed a subscribed
// spot or margin book the store does not hold.
func (e *Exchange) applyOrderBookPush(ctx context.Context, conn websocket.Connection, channel string, pair currency.Pair, assets []asset.Item, push *orderBookPush, snapshot bool) error {
	argument := orderBookArgument(channel, pair)
	var dispatchErr, err error
	if snapshot {
		e.missOrderBooks(pair, channel, assets, push, snapshot)
		if dispatchErr, err = e.wsProcessSnapshotOrderBook(ctx, channel, push, pair, assets); err == nil {
			e.orderBookStates.load(pair.String(), channel, argument, e.unloadedEquivalentOrderbook(conn, channel, pair, assets))
			return dispatchErr
		}
		if _, changed := e.orderBookStates.handOver(pair.String(), channel); changed && !errors.Is(err, orderbook.ErrOrderbookInvalid) {
			err = e.invalidateOrderbooks(pair, assets, err)
			return common.AppendError(err, e.recoverOrderBook(ctx, conn, channel, pair, assets, err))
		}
	} else if source, changed := e.orderBookStates.handOver(pair.String(), channel); changed {
		e.missOrderBooks(pair, channel, assets, push, snapshot)
		err = e.invalidateOrderbooks(pair, assets, fmt.Errorf("%w: %v loaded from %s, updated by %s", errOrderbookSourceChanged, pair, source, channel))
	} else {
		dispatchErr, err = e.wsProcessUpdateOrderBook(ctx, channel, push, pair, assets)
	}
	switch {
	case err == nil:
		return dispatchErr
	case errors.Is(err, errOrderbookSnapshotPending), errors.Is(err, orderbook.ErrDepthNotFound):
		if !e.orderBookStates.takeDeferredRecovery(argument) {
			if errors.Is(err, errOrderbookSnapshotPending) {
				return dispatchErr
			}
			return common.AppendError(dispatchErr, err)
		}
	case !errors.Is(err, errInvalidOrderbookSequence) && !errors.Is(err, orderbook.ErrOrderbookInvalid) && !errors.Is(err, errOrderbookSourceChanged):
		return common.AppendError(dispatchErr, err)
	}
	if recoverErr := e.recoverOrderBook(ctx, conn, channel, pair, assets, err); recoverErr != nil {
		// A book which cannot be recovered stays invalid, so the reason it was invalidated is returned too
		return common.AppendError(dispatchErr, common.AppendError(err, recoverErr))
	}
	return dispatchErr
}

// unloadedEquivalentOrderbook returns whether a snapshot on a channel which
// pushes updates, reaching one of a pair's spot and margin books alone, missed
// the other while a subscription of its asset to the pair's book on the channel,
// or on a shallower one, which the channel keeps, is tracked or being subscribed
// on conn and the store holds no book for it. Its asset was disabled when the
// snapshot arrived, and nothing requests another once it is enabled again: a
// subscription sharing an outbound one, or whose recovery the snapshot answered,
// awaits no snapshot of its own, and a shallower channel's pushes are relayed
// alone while the channel keeps the book.
func (e *Exchange) unloadedEquivalentOrderbook(conn websocket.Connection, channel string, pair currency.Pair, assets []asset.Item) bool {
	if channel == channelOrderBooks5 || channel == channelBBOTBT || len(assets) != 1 {
		return false
	}
	var missed asset.Item
	switch assets[0] {
	case asset.Spot:
		missed = asset.Margin
	case asset.Margin:
		missed = asset.Spot
	default:
		return false
	}
	if _, err := e.Websocket.Orderbook.LastUpdateID(pair, missed); !errors.Is(err, orderbook.ErrDepthNotFound) {
		return false
	}
	kept := make(map[string]bool, len(orderBookDepthChannels))
	for i := slices.Index(orderBookDepthChannels, channel); i >= 0 && i < len(orderBookDepthChannels); i++ {
		kept[orderBookArgument(orderBookDepthChannels[i], pair)] = true
	}
	keeps := func(sub *subscription.Subscription) bool {
		return sub.Asset == missed && kept[orderBookSubscription(sub.QualifiedChannel)]
	}
	// Requests are read first: a subscription is tracked before its request settles, so either read finds one being subscribed
	if common.NilGuard(conn) == nil && len(e.subscriptionRequests.subscribing(conn, keeps)) != 0 {
		return true
	}
	return slices.ContainsFunc(e.Websocket.GetSubscriptions(), keeps)
}

// recoverOrderBook resubscribes the subscriptions to an order book channel for
// a pair which conn holds and the manager tracks, for a fresh snapshot of the
// book, which any recovery deferred for the channel's argument awaits too, as
// do the books of the assets the push recovering it reached. A
// recovery whose subscription is being subscribed on conn is deferred to the
// channel's next push, as is one whose subscription is still resubscribing,
// which the manager refuses to resubscribe until that ends, and one while
// another recovery of the argument on conn is under way. One whose
// subscription is tracked but not for conn is deferred too, as the connection
// may not hold it yet or holds one no longer tracked, and is reported as not
// found. A resubscription whose unsubscribe OKX leaves unacknowledged
// subscribes again, as subscribeAgain does, those still resubscribing which
// both stores hold once conn's turn is taken, as OKX may have ended the feed
// or kept it without a snapshot. If the repeat fails or carries no
// subscriptions, those it leaves resubscribing which both stores still hold
// are marked subscribed again, so a gap after a later snapshot can recover
// the book.
func (e *Exchange) recoverOrderBook(ctx context.Context, conn websocket.Connection, channel string, pair currency.Pair, assets []asset.Item, cause error) error {
	argument := orderBookArgument(channel, pair)
	matches := func(sub *subscription.Subscription) bool {
		// A Params-only subscription can have no pairs
		if orderBookSubscription(sub.QualifiedChannel) == argument {
			return true
		}
		name, err := channelName(sub, sub.Asset)
		return err == nil && name == channel && sub.Pairs.Contains(pair, true)
	}
	var resubscribe subscription.List
	if common.NilGuard(conn) == nil {
		tracked := e.trackedSubscriptions()
		for _, sub := range conn.Subscriptions().List() {
			if matches(sub) && tracked[sub] {
				resubscribe = append(resubscribe, sub)
			}
		}
	}
	if slices.ContainsFunc(resubscribe, func(s *subscription.Subscription) bool { return s.State() == subscription.ResubscribingState }) {
		e.orderBookStates.deferRecovery(pair.String(), argument)
		return nil
	}
	if len(resubscribe) == 0 {
		subscribing := len(e.subscriptionRequests.subscribing(conn, matches)) != 0
		if subscribing || e.trackedOrderBooks()[argument] {
			e.orderBookStates.deferRecovery(pair.String(), argument)
		}
		if !subscribing {
			return fmt.Errorf("%w: %s %s", subscription.ErrNotFound, channel, pair)
		}
		return nil
	}
	endRecovery, ok := e.orderBookStates.beginRecovery(conn, argument)
	if !ok {
		e.orderBookStates.deferRecovery(pair.String(), argument)
		return nil
	}
	e.orderBookStates.takeDeferredRecovery(argument)
	e.orderBookStates.awaitRecovery(pair.String(), channel, assets)
	if e.Verbose {
		log.Debugf(log.ExchangeSys, "Resubscribing to %v due to orderbook error: %v", resubscribe.Strings(), cause)
	}
	go func() {
		defer endRecovery()
		err := e.Websocket.ResubscribeFromConnection(ctx, conn, resubscribe)
		if errors.Is(err, errSubscriptionNotAcknowledged) {
			again, againErr := e.subscribeAgain(ctx, conn, func() subscription.List {
				// Searched by pointer, as a broader key can find a neighbour
				tracked, held := e.trackedSubscriptions(), conn.Subscriptions().List()
				return slices.DeleteFunc(slices.Clone(resubscribe), func(s *subscription.Subscription) bool {
					return s.State() != subscription.ResubscribingState || !slices.Contains(held, s) || !tracked[s]
				})
			})
			if againErr == nil && len(again) != 0 {
				return
			}
			err = common.AppendError(err, againErr)
			tracked, held := e.trackedSubscriptions(), conn.Subscriptions().List()
			for _, s := range resubscribe {
				if s.State() == subscription.ResubscribingState && tracked[s] && slices.Contains(held, s) {
					err = common.AppendError(err, s.SetState(subscription.SubscribedState))
				}
			}
		}
		if err != nil {
			log.Errorf(log.ExchangeSys, "Failed to resubscribe %v: %v", resubscribe.Strings(), err)
		}
	}()
	return nil
}

// wsProcessSnapshotOrderBook loads an order book snapshot pushed on a channel
// for each asset, once the snapshot matches its checksum when it has one and
// books are validated, and returns the errors relaying the books loaded apart
// from the error which left every book unloaded. A valid book holding a state
// the channel pushed after the snapshot is left as it is, as a connection can
// deliver a snapshot after another connection's newer push. The snapshot is
// first checked as loading checks a book, so a book fails to load only before
// any does, and every asset loads even when one fails to relay.
func (e *Exchange) wsProcessSnapshotOrderBook(ctx context.Context, channel string, push *orderBookPush, pair currency.Pair, assets []asset.Item) (dispatchErr, err error) {
	if push.checksum != 0 && e.ValidateOrderbook {
		if checksum := orderBookChecksum(&orderbook.Book{Bids: push.bids, Asks: push.asks}); checksum != push.checksum {
			return nil, e.invalidateOrderbooks(pair, assets, fmt.Errorf("%w: %w %v: pushed %d, calculated %d", orderbook.ErrOrderbookInvalid, errOrderbookChecksumMismatch, pair, push.checksum, checksum))
		}
	}
	if push.updated.IsZero() {
		return nil, fmt.Errorf("%w: %v snapshot", orderbook.ErrLastUpdatedNotSet, pair)
	}
	id := pair.String()
	books := make([]*orderbook.Book, 0, len(assets))
	loaded := make([]asset.Item, 0, len(assets))
	for _, a := range assets {
		if _, err := e.Websocket.Orderbook.LastUpdateID(pair, a); err == nil && e.orderBookStates.holdsLater(id, a, channel, push.updated) {
			continue
		}
		book := &orderbook.Book{
			LastUpdateID:      push.sequenceID,
			Asset:             a,
			Asks:              push.asks,
			Bids:              push.bids,
			LastUpdated:       push.updated,
			Pair:              pair,
			Exchange:          e.Name,
			ValidateOrderbook: e.ValidateOrderbook,
		}
		if err := book.Validate(); err != nil {
			return nil, err
		}
		books, loaded = append(books, book), append(loaded, a)
	}
	var unrelayed []asset.Item
	for _, b := range books {
		if err := e.Websocket.Orderbook.LoadSnapshot(ctx, b); err != nil {
			dispatchErr = common.AppendError(dispatchErr, err)
			unrelayed = append(unrelayed, b.Asset)
		}
	}
	e.orderBookStates.loadBooks(id, channel, push.updated, loaded, unrelayed)
	return dispatchErr, nil
}

// wsProcessUpdateOrderBook applies an order book update pushed on a channel to
// each asset's book, returning the errors relaying the books it updated apart
// from the error applying it. A book loaded from another channel's snapshot, or
// from none recorded, as one kept after its subscription ended, cannot be
// continued by the update. An asset with no book, as one enabled since the
// snapshot, is skipped, the update returning that it awaits its subscription's
// refresh or a snapshot, unless no asset has a book, when the first missing
// book is returned. An invalid spot or margin book first takes its equivalent's
// book, as takeEquivalentOrderbooks does, before the books loaded from the
// channel which the update does not reach are invalidated, as missOrderBooks
// does, so a book can take the state an equivalent the update does not reach
// held before it. OKX can reset sequence IDs to a lower value while retaining
// continuity through prevSeqId; see
// https://www.okx.com/docs-v5/en/#order-book-trading-market-data-ws-order-book-channel
func (e *Exchange) wsProcessUpdateOrderBook(ctx context.Context, channel string, push *orderBookPush, pair currency.Pair, assets []asset.Item) (dispatchErr, err error) {
	dispatchErr = e.takeEquivalentOrderbooks(ctx, channel, pair, assets)
	e.missOrderBooks(pair, channel, assets, push, false)
	// A push without instType can map one instrument to several assets, such
	// as spot and margin, so every book is checked before any is changed.
	lastUpdateIDs := make([]int64, 0, len(assets))
	loaded := make([]asset.Item, 0, len(assets))
	id := pair.String()
	var invalid, missing error
	var missed bool
	for _, a := range assets {
		lastUpdateID, err := e.Websocket.Orderbook.LastUpdateID(pair, a)
		switch {
		case err == nil:
			lastUpdateIDs, loaded = append(lastUpdateIDs, lastUpdateID), append(loaded, a)
		case errors.Is(err, orderbook.ErrDepthNotFound):
			if missing == nil {
				missing = err
			}
		case !errors.Is(err, orderbook.ErrOrderbookInvalid):
			return dispatchErr, e.invalidateOrderbooks(pair, assets, err)
		default:
			if invalid == nil {
				invalid = fmt.Errorf("%v %v: %w", pair, a, err)
			}
			missed = missed || e.orderBookStates.missed(id, channel, a)
		}
	}
	switch {
	case invalid != nil:
		// An invalid book awaits the snapshot recovering it unless another book of the push is loaded, as that snapshot
		// can load while the invalid book's asset is disabled, or it awaits no snapshot of the channel, having missed a
		// push or snapshot while its asset was disabled or held another channel's; a recovery in flight is then
		// repeated rather than missed
		if len(loaded) == 0 && !missed {
			invalid = fmt.Errorf("%w %w", errOrderbookSnapshotPending, invalid)
		}
		return dispatchErr, e.invalidateOrderbooks(pair, assets, invalid)
	case len(loaded) == 0:
		return dispatchErr, missing
	}
	assets = loaded
	if a, loadedFrom, other := e.orderBookStates.lineage(id, channel, assets); other {
		return dispatchErr, e.invalidateOrderbooks(pair, assets, fmt.Errorf("%w: %v %v loaded from %q, updated by %s", errOrderbookSourceChanged, pair, a, loadedFrom, channel))
	}
	for i, a := range assets {
		if !e.orderBookStates.holds(id, channel, a, push, lastUpdateIDs[i]) && push.previousSequenceID != lastUpdateIDs[i] {
			return dispatchErr, e.invalidateOrderbooks(pair, assets, fmt.Errorf("%w %v %v: previous sequence ID %d, last update ID %d", errInvalidOrderbookSequence, pair, a, push.previousSequenceID, lastUpdateIDs[i]))
		}
	}
	updated := make([]asset.Item, 0, len(assets))
	var unrelayed []asset.Item
	for i, a := range assets {
		if e.orderBookStates.holds(id, channel, a, push, lastUpdateIDs[i]) {
			continue
		}
		if err := e.Websocket.Orderbook.Update(ctx, &orderbook.Update{
			UpdateID:         push.sequenceID,
			Pair:             pair,
			Asset:            a,
			UpdateTime:       push.updated,
			LastPushed:       push.updated,
			Asks:             push.asks,
			Bids:             push.bids,
			ExpectedChecksum: push.checksum,
			GenerateChecksum: orderBookChecksum,
			AllowEmpty:       true, // An update without levels still advances the sequence
		}); err != nil {
			if errors.Is(err, orderbook.ErrOrderbookInvalid) {
				return dispatchErr, e.invalidateOrderbooks(pair, assets, err)
			}
			dispatchErr = common.AppendError(dispatchErr, err)
			unrelayed = append(unrelayed, a)
		}
		updated = append(updated, a)
	}
	e.orderBookStates.applyUpdate(id, push, updated, unrelayed)
	if missing != nil {
		return dispatchErr, fmt.Errorf("%w %w", errOrderbookSnapshotPending, missing)
	}
	return dispatchErr, nil
}

// takeEquivalentOrderbooks loads each invalid spot or margin book an update on
// a channel reaches with its equivalent's book, which OKX pushes the same
// updates to, when that book holds the state the channel's pushes left no
// earlier than the invalid book's, so the update continues both rather than
// recovering a book its equivalent holds, as one which missed a push while its
// asset was disabled. It returns the errors relaying the books loaded.
func (e *Exchange) takeEquivalentOrderbooks(ctx context.Context, channel string, pair currency.Pair, assets []asset.Item) error {
	id := pair.String()
	var dispatchErr error
	for _, a := range assets {
		var equivalent asset.Item
		switch a {
		case asset.Spot:
			equivalent = asset.Margin
		case asset.Margin:
			equivalent = asset.Spot
		default:
			continue
		}
		if !e.orderBookStates.pushedFrom(id, equivalent, a, channel) {
			continue
		}
		if _, err := e.Websocket.Orderbook.LastUpdateID(pair, a); !errors.Is(err, orderbook.ErrOrderbookInvalid) {
			continue
		}
		book, err := e.Websocket.Orderbook.GetOrderbook(pair, equivalent)
		if err != nil || book.RestSnapshot {
			continue
		}
		cloned := *book
		cloned.Asset = a
		err = e.Websocket.Orderbook.LoadSnapshot(ctx, &cloned)
		e.orderBookStates.reload(id, equivalent, a, false, err != nil)
		dispatchErr = common.AppendError(dispatchErr, err)
	}
	return dispatchErr
}

// missOrderBooks invalidates a pair's books loaded from a channel which a push
// on the channel does not reach, as their asset is disabled, so a book missing
// the channel's pushes is not continued from a state the venue left once its
// asset returns: it takes its equivalent's book, when its subscription is
// refreshed or the next push finding it finds that book loaded from the
// channel, or is recovered by that push, as no recovery reached it. A
// keep-alive changes no book, so a book it does not reach misses nothing, nor
// does a book holding a state pushed after the push.
func (e *Exchange) missOrderBooks(pair currency.Pair, channel string, assets []asset.Item, push *orderBookPush, snapshot bool) {
	if !snapshot && push.keepAlive() {
		return
	}
	for _, a := range e.orderBookStates.miss(pair.String(), channel, assets, push.updated) {
		// Invalidating fails only for a book the store does not hold, which needs none
		_ = e.Websocket.Orderbook.InvalidateOrderbook(pair, a)
	}
}

// invalidateOrderbooks invalidates a pair's book for each asset which has one,
// so no stale depth stays in service, and returns err with any failure to
// invalidate appended
func (e *Exchange) invalidateOrderbooks(pair currency.Pair, assets []asset.Item, err error) error {
	for _, a := range assets {
		if invalidateErr := e.Websocket.Orderbook.InvalidateOrderbook(pair, a); !errors.Is(invalidateErr, orderbook.ErrDepthNotFound) {
			err = common.AppendError(err, invalidateErr)
		}
	}
	return err
}

// refreshEquivalentOrderbookSnapshot copies the order book of a spot or margin
// subscription's equivalent asset to the subscription's asset, in order with
// the pushes applied to the instrument's books, unless the asset's own book is
// valid and as current as the equivalent's, or is invalid after holding a state
// pushed later than the equivalent's, which is recovered rather than rolled
// back. The subscription shares its equivalent's outbound subscription, or its
// channel's pushes are relayed alone while a deeper channel keeps the book, so
// no snapshot reaches it. A book misses the pushes while its pair is disabled,
// and a push applied later on another connection can hold an earlier book. An
// own book whose latest state failed to relay, as when its copy did, is relayed
// again when it is kept, as it is when no equivalent book is valid to copy. An
// own book identical to the equivalent's it is behind is not relayed again, but
// takes the equivalent's record, so the updates the equivalent takes continue
// it. The subscription's argument names its order book channel and instrument.
// An equivalent book which cannot be read, as one awaiting a snapshot, is not
// copied. An own book the store does not hold is recovered by the next push of
// the deepest channel subscribed for the instrument finding it unless either
// book awaits a recovery of that channel, as the channel can leave before its
// first snapshot. A deeper channel still being subscribed is left out, as its
// snapshot loads the book unless OKX refuses it.
func (e *Exchange) refreshEquivalentOrderbookSnapshot(ctx context.Context, sub *subscription.Subscription) error {
	inverse, ok := inverseSpotMarginSubscription(sub)
	if !ok {
		return nil
	}
	channel, pair, ok := instrumentOrderBookSubscription(sub)
	if !ok {
		return nil
	}
	id := pair.String()
	books := e.orderBookStates.lock(id)
	defer e.orderBookStates.unlock(id, books)
	own, ownErr := e.Websocket.Orderbook.GetOrderbook(pair, sub.Asset)
	book, err := e.Websocket.Orderbook.GetOrderbook(pair, inverse.Asset)
	from := inverse.Asset
	switch {
	case err != nil:
		if errors.Is(ownErr, orderbook.ErrDepthNotFound) {
			keeping := e.keepingOrderBook(channel, orderBookDepthChannels, "instId", pair, false)
			if !e.orderBookStates.awaitsRecovery(id, keeping, sub.Asset) && !e.orderBookStates.awaitsRecovery(id, keeping, inverse.Asset) {
				e.orderBookStates.deferRecovery(id, orderBookArgument(keeping, pair))
			}
		}
		if ownErr != nil || !e.orderBookStates.unrelayed(id, sub.Asset) {
			return nil
		}
		book, from = own, sub.Asset
	case ownErr == nil:
		current, unrelayed := e.orderBookStates.current(id, sub.Asset, inverse.Asset, own, book)
		switch {
		case current && !unrelayed:
			return nil
		case current:
			book, from = own, sub.Asset
		case !unrelayed && sameBook(own, book):
			e.orderBookStates.reload(id, from, sub.Asset, book.RestSnapshot, false)
			return nil
		}
	case e.orderBookStates.pushedAfter(id, sub.Asset, book.LastUpdated):
		return nil
	}
	cloned := *book
	cloned.Asset = sub.Asset
	err = e.Websocket.Orderbook.LoadSnapshot(ctx, &cloned)
	e.orderBookStates.reload(id, from, sub.Asset, book.RestSnapshot, err != nil)
	return err
}

// refreshRelayedOrderbooks refreshes the order books of the spot and margin
// subscriptions to an instrument's order book channel which no snapshot
// reaches from their equivalent asset's book, as
// refreshEquivalentOrderbookSnapshot does: those whose pushes are relayed
// alone, as a deeper channel keeps the book, and those whose argument served
// holds, as their connection kept it subscribed for another subscription and
// sent no request for them
func (e *Exchange) refreshRelayedOrderbooks(ctx context.Context, subs subscription.List, served map[SubscriptionArgument]bool) error {
	var errs error
	for _, sub := range subs {
		if _, ok := inverseSpotMarginSubscription(sub); !ok {
			continue
		}
		channel, pair, ok := instrumentOrderBookSubscription(sub)
		if !ok {
			continue
		}
		var arg SubscriptionArgument
		if (json.Unmarshal([]byte(sub.QualifiedChannel), &arg) == nil && served[arg]) || !e.keepsOrderBook(channel, orderBookDepthChannels, "instId", pair) {
			errs = common.AppendError(errs, e.refreshEquivalentOrderbookSnapshot(ctx, sub))
		}
	}
	return errs
}

// instrumentOrderBookSubscription returns the order book channel and the
// instrument a subscription's argument names, and whether it names both
func instrumentOrderBookSubscription(sub *subscription.Subscription) (channel string, pair currency.Pair, ok bool) {
	var arg SubscriptionArgument
	if err := json.Unmarshal([]byte(sub.QualifiedChannel), &arg); err != nil || !slices.Contains(orderBookDepthChannels, arg.Channel) || !arg.InstrumentID.IsPopulated() {
		return "", currency.EMPTYPAIR, false
	}
	pair = arg.InstrumentID
	pair.Delimiter = currency.DashDelimiter
	return arg.Channel, pair, true
}

// wsProcessSpreadPublicTrades processes a sprd-public-trades push
func (e *Exchange) wsProcessSpreadPublicTrades(ctx context.Context, respRaw []byte) error {
	if !e.IsSaveTradeDataEnabled() && !e.IsTradeFeedEnabled() {
		return nil
	}
	var resp WebsocketSpreadPublicTradesPush
	if err := json.Unmarshal(respRaw, &resp); err != nil {
		return err
	}
	trades := make([]trade.Data, len(resp.Data))
	for i := range resp.Data {
		trades[i] = trade.Data{
			TID:          resp.Data[i].TradeID,
			Exchange:     e.Name,
			CurrencyPair: resp.Data[i].SpreadID,
			AssetType:    asset.Spread,
			Side:         resp.Data[i].Side,
			Price:        resp.Data[i].Price.Float64(),
			Amount:       resp.Data[i].Size.Float64(),
			Timestamp:    resp.Data[i].Timestamp.Time(),
		}
	}
	return e.relayTrades(ctx, trades)
}

// wsProcessSpreadTickers processes spread tickers into the ticker store and
// relays those which processed
func (e *Exchange) wsProcessSpreadTickers(ctx context.Context, respRaw []byte) error {
	var resp WebsocketSpreadTickersPush
	if err := json.Unmarshal(respRaw, &resp); err != nil {
		return err
	}
	tickers := make([]ticker.Price, len(resp.Data))
	for i := range resp.Data {
		// vol24h is deliberately not mapped: OKX reports it in USD on an
		// inverse spread, so it is not a base volume, mirroring the REST path.
		tickers[i] = ticker.Price{
			Last:         resp.Data[i].LastPrice.Float64(),
			Bid:          resp.Data[i].BestBidPrice.Float64(),
			BidSize:      resp.Data[i].BestBidSize.Float64(),
			Ask:          resp.Data[i].BestAskPrice.Float64(),
			AskSize:      resp.Data[i].BestAskSize.Float64(),
			Open:         resp.Data[i].OpenPrice24Hour.Float64(),
			High:         resp.Data[i].HighestPrice24Hour.Float64(),
			Low:          resp.Data[i].LowestPrice24Hour.Float64(),
			Pair:         resp.Data[i].SpreadID,
			ExchangeName: e.Name,
			AssetType:    asset.Spread,
			LastUpdated:  resp.Data[i].Timestamp.Time(),
		}
	}
	processed, err := ticker.ProcessBatch(tickers)
	if len(processed) == 0 {
		return err
	}
	return common.AppendError(err, e.Websocket.DataHandler.Send(ctx, processed))
}

// wsProcessSpreadCandles relays each candlestick of a spread candlestick push.
// The volume is in the spread's size currency, which the spread's listing read
// when its candles were subscribed gives, so the candles of a spread whose
// listing was not read are not relayed.
func (e *Exchange) wsProcessSpreadCandles(ctx context.Context, respRaw []byte) error {
	var resp WebsocketSpreadCandlesticksPush
	if err := json.Unmarshal(respRaw, &resp); err != nil {
		return err
	}
	if len(resp.Data) == 0 {
		return kline.ErrNoTimeSeriesDataToConvert
	}
	interval, err := candleChannelInterval(resp.Argument.Channel, channelSpreadCandle)
	if err != nil {
		return err
	}
	currencies, ok := e.cachedSpread(resp.Argument.SpreadID.String())
	if !ok {
		return fmt.Errorf("%w: %s", errSpreadListingNotRead, resp.Argument.SpreadID)
	}
	for i := range resp.Data {
		candle := kline.Candle{
			Time:  resp.Data[i].Timestamp.Time(),
			Open:  resp.Data[i].OpenPrice.Float64(),
			High:  resp.Data[i].HighestPrice.Float64(),
			Low:   resp.Data[i].LowestPrice.Float64(),
			Close: resp.Data[i].ClosePrice.Float64(),
		}
		candle.Volume, candle.QuoteVolume = currencies.candleVolume(resp.Data[i].Volume.Float64())
		if err := e.Websocket.DataHandler.Send(ctx, kline.Item{
			Pair:     resp.Argument.SpreadID,
			Asset:    asset.Spread,
			Exchange: e.Name,
			Interval: interval,
			Candles:  []kline.Candle{candle},
		}); err != nil {
			return err
		}
	}
	return nil
}

// wsProcessInstruments caches the instrument ID codes and pre-open states of
// an instruments push and relays it. The cache updates first, so a relay which
// cannot deliver leaves no stale code for the websocket order operations to
// send.
func (e *Exchange) wsProcessInstruments(ctx context.Context, respRaw []byte) error {
	var resp WebsocketInstrumentsPush
	if err := json.Unmarshal(respRaw, &resp); err != nil {
		return err
	}
	e.cacheInstrumentPush(resp.Data)
	return e.Websocket.DataHandler.Send(ctx, &resp)
}
