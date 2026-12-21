package orderbookmanager

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/log"
)

// public errors
var (
	ErrOrderbookSnapshotOutdated = errors.New("orderbook snapshot is outdated")
)

// time settings
const (
	DefaultWSOrderbookUpdateTimeDelay = time.Second * 2
	DefaultWSOrderbookUpdateDeadline  = time.Minute * 2
)

var (
	errPendingUpdateKeyMismatch = errors.New("pending update key mismatch")
	errPendingUpdatesNotApplied = errors.New("pending updates not applied")
	errUpdatesNotSupplied       = errors.New("updates not supplied")
	errUnhandledCacheState      = errors.New("unhandled cache state")
)

// UpdateManager manages order book REST snapshots to queued websocket order book updates
// TODO: Directly couple with orderbook struct and optimise locking paths.
type UpdateManager struct {
	lookup   map[key.PairAsset]*updateCache
	lookupMu sync.RWMutex

	deadline           time.Duration
	delay              time.Duration
	fetchOrderbook     func(ctx context.Context, p currency.Pair, a asset.Item) (*orderbook.Book, error)
	checkPendingUpdate func(lastUpdateID, firstUpdateID int64, update *orderbook.Update) (skip bool, err error)
	ob                 *Orderbook
}

type updateCache struct {
	updates    []pendingUpdate
	ch         chan int64
	m          sync.Mutex
	state      cacheState
	cancelSync context.CancelFunc
}

type cacheState uint32

const (
	cacheStateUninitialised cacheState = iota
	cacheStateInitialised
	cacheStateQueuing
	cacheStateSynced
)

type pendingUpdate struct {
	update        *orderbook.Update
	firstUpdateID int64
	ctx           common.FrozenContext
}

// UpdateManagerParams contains parameters used to create a new UpdateManager
type UpdateManagerParams struct {
	// FetchDelay defines the delay before the REST orderbook is retrieved. In some cases REST requests can be behind
	// websocket updates by a large margin, this allows the cache to fill with updates before we fetch the orderbook so
	// they can be correctly applied.
	FetchDelay time.Duration
	// FetchDeadline defines the maximum time to wait for the REST orderbook to be retrieved. This prevents excessive
	// backlogs of pending updates building up while waiting for rate limiter delays.
	FetchDeadline  time.Duration
	FetchOrderbook func(ctx context.Context, p currency.Pair, a asset.Item) (*orderbook.Book, error)
	// CheckPendingUpdate allows custom logic to determine if a pending update added to cache should be skipped or if an
	// error has occurred.
	CheckPendingUpdate func(lastUpdateID, firstUpdateID int64, update *orderbook.Update) (skip bool, err error)
	// Orderbook stores the snapshots and updates managed by UpdateManager.
	Orderbook *Orderbook
}

// NewUpdateManager creates a new websocket orderbook update manager
func NewUpdateManager(params *UpdateManagerParams) *UpdateManager {
	if params.FetchDeadline <= 0 {
		panic("fetch deadline must be greater than zero")
	}
	if params.FetchDelay < 0 {
		panic("fetch delay must be greater than or equal to zero")
	}
	if err := common.NilGuard(params.FetchOrderbook, params.CheckPendingUpdate, params.Orderbook); err != nil {
		panic(err)
	}
	return &UpdateManager{
		lookup:             make(map[key.PairAsset]*updateCache),
		deadline:           params.FetchDeadline,
		delay:              params.FetchDelay,
		fetchOrderbook:     params.FetchOrderbook,
		checkPendingUpdate: params.CheckPendingUpdate,
		ob:                 params.Orderbook,
	}
}

// ProcessOrderbookUpdate processes an orderbook update by syncing snapshot, caching updates and applying them
func (m *UpdateManager) ProcessOrderbookUpdate(ctx context.Context, firstUpdateID int64, update *orderbook.Update) error {
	cache, err := m.loadCache(update.Pair, update.Asset)
	if err != nil {
		return err
	}

	cache.m.Lock()
	defer cache.m.Unlock()
	switch cache.state {
	case cacheStateSynced:
		return m.applyUpdate(ctx, cache, firstUpdateID, update)
	case cacheStateInitialised:
		m.initialiseOrderbookCache(ctx, firstUpdateID, update, cache)
	case cacheStateQueuing:
		cache.updates = append(cache.updates, pendingUpdate{update: update, firstUpdateID: firstUpdateID, ctx: common.FreezeContext(ctx)})
		select {
		case cache.ch <- update.UpdateID: // Wake syncOrderbook to recheck the queue
		default:
		}
	default:
		return fmt.Errorf("%w: %d for %v %v", errUnhandledCacheState, cache.state, update.Pair, update.Asset)
	}
	return nil
}

// LoadFallbackSnapshot publishes a shallower book while the incremental feed is unavailable.
// Once that feed ends, its pending REST snapshot must not overwrite the replacement.
func (m *UpdateManager) LoadFallbackSnapshot(ctx context.Context, book *orderbook.Book, incrementalActive bool) error {
	if err := common.NilGuard(book); err != nil {
		return err
	}
	cache, err := m.loadCache(book.Pair, book.Asset)
	if err != nil {
		return err
	}
	cache.m.Lock()
	defer cache.m.Unlock()
	if incrementalActive && cache.state == cacheStateSynced {
		return nil
	}
	if !incrementalActive {
		if cache.cancelSync != nil {
			cache.cancelSync()
		}
		if cache.state == cacheStateSynced {
			cache.resetStateNoLock()
		}
	}
	return m.ob.LoadSnapshot(ctx, book)
}

// loadCache loads the cache for the given pair and asset. If the cache does not exist, it creates a new one.
func (m *UpdateManager) loadCache(p currency.Pair, a asset.Item) (*updateCache, error) {
	if p.IsEmpty() {
		return nil, currency.ErrCurrencyPairEmpty
	}
	if !a.IsValid() {
		return nil, fmt.Errorf("%w: %q", asset.ErrInvalidAsset, a)
	}
	k := key.PairAsset{Base: p.Base.Item, Quote: p.Quote.Item, Asset: a}
	m.lookupMu.RLock()
	cache, ok := m.lookup[k]
	m.lookupMu.RUnlock()
	if !ok {
		m.lookupMu.Lock()
		if cache, ok = m.lookup[k]; !ok {
			cache = &updateCache{ch: make(chan int64, 1), state: cacheStateInitialised}
			m.lookup[k] = cache
		}
		m.lookupMu.Unlock()
	}
	return cache, nil
}

// applyUpdate verifies and applies an orderbook update
// Invalidates the cache on error
// assumes lock already active on cache
func (m *UpdateManager) applyUpdate(ctx context.Context, cache *updateCache, firstUpdateID int64, update *orderbook.Update) error {
	lastUpdateID, err := m.ob.LastUpdateID(update.Pair, update.Asset)
	if err != nil {
		log.Errorf(log.ExchangeSys, "%s websocket orderbook manager: failed to sync orderbook for %v %v: %v", m.ob.exchangeName, update.Pair, update.Asset, err)
		return m.invalidateCache(ctx, firstUpdateID, update, cache)
	}
	if lastUpdateID+1 != firstUpdateID {
		if m.ob.verbose { // disconnection will pollute logs
			log.Warnf(log.ExchangeSys, "%s websocket orderbook manager: failed to sync orderbook for %v %v: desync detected", m.ob.exchangeName, update.Pair, update.Asset)
		}
		return m.invalidateCache(ctx, firstUpdateID, update, cache)
	}
	if err := m.ob.Update(ctx, update); err != nil {
		log.Errorf(log.ExchangeSys, "%s websocket orderbook manager: failed to sync orderbook for %v %v: %v", m.ob.exchangeName, update.Pair, update.Asset, err)
		return m.invalidateCache(ctx, firstUpdateID, update, cache)
	}
	return nil
}

// initialiseOrderbookCache sets the cache state to queuing, appends the update to the cache and spawns a goroutine
// to fetch and synchronise the orderbook snapshot
// assumes lock already active on cache
func (m *UpdateManager) initialiseOrderbookCache(ctx context.Context, firstUpdateID int64, update *orderbook.Update, cache *updateCache) {
	cache.state = cacheStateQueuing
	ctx, cancel := context.WithCancel(ctx)
	cache.cancelSync = cancel
	cache.updates = append(cache.updates, pendingUpdate{update: update, firstUpdateID: firstUpdateID, ctx: common.FreezeContext(ctx)})
	go func() {
		defer cancel()
		if err := m.syncOrderbook(ctx, cache, update.Pair, update.Asset); err != nil {
			log.Errorf(log.ExchangeSys, "%s websocket orderbook manager: failed to sync orderbook for %v %v: %v", m.ob.exchangeName, update.Pair, update.Asset, err)
		}
	}()
}

// invalidateCache invalidates the existing orderbook, clears the update queue and reinitialises the orderbook cache
// assumes lock already active on cache
func (m *UpdateManager) invalidateCache(ctx context.Context, firstUpdateID int64, update *orderbook.Update, cache *updateCache) error {
	err := m.ob.InvalidateOrderbook(update.Pair, update.Asset)
	m.initialiseOrderbookCache(ctx, firstUpdateID, update, cache)
	return err
}

// syncOrderbook fetches and synchronises an orderbook snapshot so that pending updates can be applied to the orderbook.
func (m *UpdateManager) syncOrderbook(ctx context.Context, cache *updateCache, pair currency.Pair, a asset.Item) error {
	// REST requests can be behind websocket updates by a large margin, so we wait here to allow the cache to fill with
	// updates before we fetch the orderbook snapshot.
	select {
	case <-ctx.Done():
		// The socket can retire during the delay. Its replacement must be able to start a new sync.
		cache.clearWithLock()
		return ctx.Err()
	case <-time.After(m.delay):
	}

	// Setting deadline to error out instead of waiting for rate limiter delay which excessively builds a backlog of
	// pending updates.
	ctx, cancel := context.WithDeadline(ctx, time.Now().Add(m.deadline))
	defer cancel()

	book, err := m.fetchOrderbook(ctx, pair, a)
	if err != nil {
		cache.clearWithLock()
		return err
	}

	if err := cache.waitForUpdate(ctx, book.LastUpdateID+1); err != nil {
		cache.clearWithLock()
		return err
	}

	// Serialise publication with fallback snapshots. A fetch can finish after
	// cancellation with enough queued updates to satisfy waitForUpdate.
	cache.m.Lock()
	defer func() {
		cache.clearNoLock()
		cache.m.Unlock()
	}()

	if err := ctx.Err(); err != nil {
		cache.resetStateNoLock()
		return err
	}
	if err := m.ob.LoadSnapshot(ctx, book); err != nil {
		cache.resetStateNoLock()
		return err
	}
	if err := m.applyPendingUpdates(cache); err != nil {
		cache.resetStateNoLock()
		return common.AppendError(err, m.ob.InvalidateOrderbook(pair, a))
	}

	return nil
}

// applyPendingUpdates applies all pending updates to the orderbook
// assumes lock already active on cache
func (m *UpdateManager) applyPendingUpdates(cache *updateCache) error {
	if len(cache.updates) == 0 {
		return errUpdatesNotSupplied
	}

	firstUpdate := cache.updates[0].update
	if firstUpdate.Pair.IsEmpty() {
		return currency.ErrCurrencyPairEmpty
	}
	if !firstUpdate.Asset.IsValid() {
		return asset.ErrInvalidAsset
	}

	pendingKey := key.PairAsset{Base: firstUpdate.Pair.Base.Item, Quote: firstUpdate.Pair.Quote.Item, Asset: firstUpdate.Asset}
	for _, data := range cache.updates[1:] {
		currentKey := key.PairAsset{Base: data.update.Pair.Base.Item, Quote: data.update.Pair.Quote.Item, Asset: data.update.Asset}
		if currentKey != pendingKey {
			return fmt.Errorf("%w: expected %s.%s, got %s.%s", errPendingUpdateKeyMismatch, pendingKey.Asset, pendingKey.Pair(), currentKey.Asset, currentKey.Pair())
		}
	}

	m.ob.m.RLock()
	depth, ok := m.ob.ob[pendingKey]
	m.ob.m.RUnlock()
	if !ok {
		return fmt.Errorf("%s %w: %s.%s", m.ob.exchangeName, orderbook.ErrDepthNotFound, firstUpdate.Asset, firstUpdate.Pair)
	}

	var updated bool
	for _, data := range cache.updates {
		bookLastUpdateID, err := depth.LastUpdateID()
		if err != nil {
			return err
		}

		if !updated {
			skip, err := m.checkPendingUpdate(bookLastUpdateID, data.firstUpdateID, data.update)
			if err != nil {
				return err
			}
			if skip {
				continue
			}
		} else if bookLastUpdateID+1 != data.firstUpdateID {
			return fmt.Errorf("apply pending updates %w: last update ID %d, first update ID %d", ErrOrderbookSnapshotOutdated, bookLastUpdateID, data.firstUpdateID)
		}

		if err := m.ob.updateDepth(common.ThawContext(data.ctx), depth, data.update); err != nil {
			return err
		}

		updated = true
	}

	if !updated {
		return errPendingUpdatesNotApplied
	}
	cache.state = cacheStateSynced
	return nil
}

// waitForUpdate waits for an update with an ID >= nextUpdateID
func (c *updateCache) waitForUpdate(ctx context.Context, nextUpdateID int64) error {
	for {
		c.m.Lock()
		updateListLastUpdateID := c.updates[len(c.updates)-1].update.UpdateID
		c.m.Unlock()
		if updateListLastUpdateID >= nextUpdateID {
			return nil
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.ch:
		}
	}
}

func (c *updateCache) clearWithLock() {
	c.m.Lock()
	defer c.m.Unlock()
	c.resetStateNoLock()
	c.clearNoLock()
}

func (c *updateCache) clearNoLock() {
	c.updates = nil
	c.cancelSync = nil
}

func (c *updateCache) resetStateNoLock() {
	c.state = cacheStateInitialised
}
