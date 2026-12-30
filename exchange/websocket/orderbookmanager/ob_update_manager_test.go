package orderbookmanager

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/stream"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
)

func newTestParams() UpdateManagerParams {
	return UpdateManagerParams{
		FetchDeadline:  time.Second,
		FetchOrderbook: fetchOrderbookNotFoundError,
		CheckPendingUpdate: func(_, _ int64, _ *orderbook.Update) (bool, error) {
			return false, nil
		},
		Orderbook: &Orderbook{exchangeName: "TestExchange", ob: make(map[key.PairAsset]*orderbook.Depth), dataHandler: stream.NewRelay(1000), verbose: true},
	}
}

func fetchOrderbookMock(_ context.Context, pair currency.Pair, a asset.Item) (*orderbook.Book, error) {
	return &orderbook.Book{
		Exchange:     "TestExchange",
		Pair:         pair,
		Asset:        a,
		Bids:         []orderbook.Level{{Price: 1, Amount: 1}},
		Asks:         []orderbook.Level{{Price: 1, Amount: 1}},
		LastUpdated:  time.Now(),
		LastPushed:   time.Now(),
		LastUpdateID: 1336,
	}, nil
}

func fetchOrderbookNotFoundError(context.Context, currency.Pair, asset.Item) (*orderbook.Book, error) {
	return nil, orderbook.ErrDepthNotFound
}

func fetchOrderbookFailure(_ context.Context, pair currency.Pair, a asset.Item) (*orderbook.Book, error) {
	return &orderbook.Book{
		Exchange:     "TestExchange",
		Pair:         pair,
		Asset:        a,
		Bids:         []orderbook.Level{{Price: 1, Amount: 1}},
		Asks:         []orderbook.Level{{Price: 1, Amount: 1}},
		LastUpdateID: 1336,
	}, nil
}

func TestNewUpdateManager(t *testing.T) {
	t.Parallel()

	require.Panics(t, func() { NewUpdateManager(nil) })

	params := &UpdateManagerParams{FetchDelay: -time.Second, FetchDeadline: -time.Second}
	require.Panics(t, func() { NewUpdateManager(params) })
	params.FetchDeadline = time.Second
	require.Panics(t, func() { NewUpdateManager(params) })
	params.FetchDelay = time.Second
	require.Panics(t, func() { NewUpdateManager(params) })

	params.FetchOrderbook = func(context.Context, currency.Pair, asset.Item) (*orderbook.Book, error) { return nil, nil }
	params.CheckPendingUpdate = func(_, _ int64, _ *orderbook.Update) (bool, error) {
		return false, nil
	}
	params.Orderbook = &Orderbook{}
	got := NewUpdateManager(params)
	require.NotNil(t, got)
	assert.NotNil(t, got.lookup)
}

func TestProcessOrderbookUpdate(t *testing.T) {
	t.Parallel()
	tp := newTestParams()
	pair := currency.NewPair(currency.BABY, currency.BABYDOGE)
	tp.FetchOrderbook = func(_ context.Context, _ currency.Pair, _ asset.Item) (*orderbook.Book, error) {
		return &orderbook.Book{
			Exchange:     "TestExchange",
			Pair:         pair,
			Asset:        asset.USDTMarginedFutures,
			Bids:         []orderbook.Level{{Price: 1, Amount: 1}},
			Asks:         []orderbook.Level{{Price: 1, Amount: 1}},
			LastUpdated:  time.Now(),
			LastPushed:   time.Now(),
			LastUpdateID: 1336,
		}, nil
	}

	m := NewUpdateManager(&tp)
	err := m.ProcessOrderbookUpdate(t.Context(), 1337, &orderbook.Update{})
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "should error on loadcache method")

	cache, err := m.loadCache(pair, asset.USDTMarginedFutures)
	require.NoError(t, err)
	cache.m.Lock()
	assert.Equal(t, cacheStateInitialised, cache.state, "state should be initialised after first load")
	cache.m.Unlock()

	err = m.ProcessOrderbookUpdate(t.Context(), 1337, &orderbook.Update{
		Pair:       pair,
		Asset:      asset.USDTMarginedFutures,
		AllowEmpty: true,
		UpdateID:   1338,
		UpdateTime: time.Now(),
	})
	require.NoError(t, err, "ProcessOrderbookUpdate must not error on synced orderbook")

	eventuallyCondition := func() bool {
		id, err := tp.Orderbook.LastUpdateID(pair, asset.USDTMarginedFutures)
		return err == nil && id == 1338
	}
	require.Eventually(t, eventuallyCondition, time.Second, time.Millisecond*50, "LastUpdateID must return to snapshot and update applied to state after invalidateCache is processed")

	cache.m.Lock()
	cache.state = cacheStateUninitialised
	cache.m.Unlock()
	err = m.ProcessOrderbookUpdate(t.Context(), 1337, &orderbook.Update{
		Pair:       pair,
		Asset:      asset.USDTMarginedFutures,
		AllowEmpty: true,
		UpdateID:   1338,
		UpdateTime: time.Now(),
	})
	require.ErrorIs(t, err, errUnhandledCacheState, "ProcessOrderbookUpdate must error due to unhandled cache state")

	cache.m.Lock()
	cache.state = cacheStateQueuing
	cache.m.Unlock()
	err = m.ProcessOrderbookUpdate(t.Context(), 1337, &orderbook.Update{
		Pair:       pair,
		Asset:      asset.USDTMarginedFutures,
		AllowEmpty: true,
		UpdateID:   1338,
		UpdateTime: time.Now(),
	})
	require.NoError(t, err, "ProcessOrderbookUpdate must not error when queuing update")
	cache.m.Lock()
	assert.Equal(t, 1, len(cache.updates), "should have one queued update")
	assert.NotEmpty(t, cache.ch)
	cache.m.Unlock()
}

func TestQueuedUpdatesPreserveCallerContext(t *testing.T) {
	type contextKey struct{}
	contextMarker := &contextKey{}
	common.RegisterContextKey(contextMarker)

	fetchStarted := make(chan struct{})
	releaseFetch := make(chan struct{})
	var fetchOnce sync.Once
	params := newTestParams()
	params.FetchOrderbook = func(ctx context.Context, pair currency.Pair, a asset.Item) (*orderbook.Book, error) {
		fetchOnce.Do(func() { close(fetchStarted) })
		select {
		case <-releaseFetch:
			book, err := fetchOrderbookMock(ctx, pair, a)
			if err != nil {
				return nil, err
			}
			book.LastUpdated = time.Now().Add(-time.Minute)
			return book, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	manager := NewUpdateManager(&params)
	newUpdate := func(id int64) *orderbook.Update {
		return &orderbook.Update{
			UpdateID:   id,
			Pair:       currency.NewBTCUSDT(),
			Asset:      asset.USDTMarginedFutures,
			AllowEmpty: true,
			UpdateTime: time.Now(),
		}
	}
	callerContext := func(value string) context.Context {
		return context.WithValue(t.Context(), contextMarker, value)
	}

	require.NoError(t, manager.ProcessOrderbookUpdate(callerContext("first"), 1337, newUpdate(1337)), "first update must start synchronisation")
	select {
	case <-fetchStarted:
	case <-time.After(time.Second):
		require.FailNow(t, "snapshot fetch must start")
	}
	require.NoError(t, manager.ProcessOrderbookUpdate(callerContext("second"), 1338, newUpdate(1338)), "second update must queue during synchronisation")
	close(releaseFetch)

	for _, want := range []string{"first", "first", "second"} {
		select {
		case payload := <-params.Orderbook.dataHandler.C:
			assert.Equal(t, want, payload.Ctx[contextMarker], "relayed message should retain its originating context")
		case <-time.After(time.Second):
			require.FailNow(t, "snapshot and queued updates must be relayed")
		}
	}

	require.NoError(t, manager.ProcessOrderbookUpdate(callerContext("third"), 1339, newUpdate(1339)), "third update must apply after synchronisation")
	select {
	case payload := <-params.Orderbook.dataHandler.C:
		assert.Equal(t, "third", payload.Ctx[contextMarker], "direct update should retain its originating context")
	case <-time.After(time.Second):
		require.FailNow(t, "direct update must be relayed")
	}
}

func TestLoadFallbackSnapshot(t *testing.T) {
	t.Parallel()
	t.Run("invalid input", func(t *testing.T) {
		t.Parallel()
		params := newTestParams()
		m := NewUpdateManager(&params)
		assert.ErrorIs(t, m.LoadFallbackSnapshot(t.Context(), nil, false), common.ErrNilPointer, "a nil book should be rejected")
		assert.ErrorIs(t, m.LoadFallbackSnapshot(t.Context(), &orderbook.Book{}, false), currency.ErrCurrencyPairEmpty, "an empty pair should be rejected")
	})
	for _, tc := range []struct {
		name   string
		active bool
		wantID int64
	}{
		{name: "pending feed takes over after sync", active: true, wantID: 1337},
		{name: "retired feed cannot publish its pending snapshot"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				params := newTestParams()
				params.FetchDelay = time.Second
				params.FetchOrderbook = fetchOrderbookMock
				m := NewUpdateManager(&params)
				pair := currency.NewBTCUSDT()
				fallback := &orderbook.Book{
					Exchange: t.Name(), Pair: pair, Asset: asset.Spot, LastUpdated: time.Now(),
					Bids: orderbook.Levels{{Price: 1, Amount: 2}}, Asks: orderbook.Levels{{Price: 2, Amount: 1}},
				}
				update := &orderbook.Update{Pair: pair, Asset: asset.Spot, UpdateID: 1337, UpdateTime: time.Now(), AllowEmpty: true}
				require.NoError(t, m.ProcessOrderbookUpdate(t.Context(), 1337, update), "the first delta must start a sync")
				synctest.Wait()
				require.NoError(t, m.LoadFallbackSnapshot(t.Context(), fallback, tc.active), "the fallback must load during the delay")
				id, err := params.Orderbook.LastUpdateID(pair, asset.Spot)
				require.NoError(t, err, "the fallback must be readable before sync")
				assert.Zero(t, id, "the fallback should have no incremental sequence")
				time.Sleep(params.FetchDelay)
				synctest.Wait()
				require.NoError(t, m.LoadFallbackSnapshot(t.Context(), fallback, tc.active), "another fallback must be safe after the delay")
				id, err = params.Orderbook.LastUpdateID(pair, asset.Spot)
				require.NoError(t, err, "the book must remain readable")
				assert.Equal(t, tc.wantID, id, "only an active, synced feed should take precedence")
				require.NoError(t, m.LoadFallbackSnapshot(t.Context(), fallback, false), "the fallback must take over after retirement")
				id, err = params.Orderbook.LastUpdateID(pair, asset.Spot)
				require.NoError(t, err, "the book must remain readable after retirement")
				assert.Zero(t, id, "the retired feed should release its sequence")
				require.NoError(t, m.ProcessOrderbookUpdate(t.Context(), 1337, update), "a replacement feed must be able to sync again")
				current, err := params.Orderbook.GetOrderbook(pair, asset.Spot)
				require.NoError(t, err, "the fallback must remain readable while the replacement syncs")
				assert.Zero(t, current.LastUpdateID, "the replacement delta should not advance the fallback sequence")
				assert.Equal(t, fallback.Bids, current.Bids, "the fallback bids should remain unchanged")
				assert.Equal(t, fallback.Asks, current.Asks, "the fallback asks should remain unchanged")
				time.Sleep(params.FetchDelay)
				synctest.Wait()
				id, err = params.Orderbook.LastUpdateID(pair, asset.Spot)
				require.NoError(t, err, "the new book must be available")
				assert.Equal(t, int64(1337), id, "the replacement should own the sequence")
			})
		})
	}
}

func TestLoadCache(t *testing.T) {
	t.Parallel()

	t.Run("simultaneous first updates share a single cache", func(t *testing.T) {
		t.Parallel()
		params := newTestParams()
		m := NewUpdateManager(&params)
		var caches [16]*updateCache
		var wg sync.WaitGroup
		for i := range caches {
			wg.Go(func() {
				var err error
				caches[i], err = m.loadCache(currency.NewBTCUSDT(), asset.Spot)
				assert.NoError(t, err, "a valid pair should have a cache")
			})
		}
		wg.Wait()
		for _, cache := range caches[1:] {
			assert.Same(t, caches[0], cache, "all writers should use the same lock")
		}
	})

	tp := newTestParams()
	m := NewUpdateManager(&tp)
	_, err := m.loadCache(currency.EMPTYPAIR, 1336)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	_, err = m.loadCache(currency.NewBTCUSDT(), 1336)
	require.ErrorIs(t, err, asset.ErrInvalidAsset)

	cache, err := m.loadCache(currency.NewBTCUSDT(), asset.USDTMarginedFutures)
	require.NoError(t, err, "LoadCache must not error")
	assert.NotNil(t, cache)
	assert.Len(t, m.lookup, 1)
	assert.Equal(t, cacheStateInitialised, cache.state, "state should be initialised after first load")

	cache2, err := m.loadCache(currency.NewBTCUSDT(), asset.USDTMarginedFutures)
	require.NoError(t, err, "LoadCache must not error")
	assert.Equal(t, cache, cache2, "should be the same cache instance")
}

func TestApplyUpdate(t *testing.T) {
	t.Parallel()

	tp := newTestParams()
	m := NewUpdateManager(&tp)
	m.fetchOrderbook = fetchOrderbookMock
	m.checkPendingUpdate = func(_, firstUpdateID int64, _ *orderbook.Update) (bool, error) {
		return firstUpdateID != 1337, nil
	}
	cache, err := m.loadCache(currency.NewBTCUSDT(), asset.USDTMarginedFutures)
	require.NoError(t, err, "loadCache must not error")

	checkForRoutineRefresh := func() bool {
		id, err := m.ob.LastUpdateID(currency.NewBTCUSDT(), asset.USDTMarginedFutures)
		return err == nil && id == 1338
	}

	goodUpdate := &orderbook.Update{
		UpdateID:   1338,
		Pair:       currency.NewBTCUSDT(),
		Asset:      asset.USDTMarginedFutures,
		AllowEmpty: true,
		UpdateTime: time.Now(),
	}

	cache.m.Lock()
	err = m.applyUpdate(t.Context(), cache, 1337, goodUpdate)
	cache.m.Unlock()
	require.ErrorIs(t, err, orderbook.ErrDepthNotFound, "applyUpdate must error when not initialised")

	require.Eventually(t, checkForRoutineRefresh, time.Second, time.Millisecond*50, "LastUpdateID must return to snapshot and update applied to state after invalidateCache is processed")

	cache.m.Lock()
	err = m.applyUpdate(t.Context(), cache, 1337, goodUpdate)
	cache.m.Unlock()
	require.NoError(t, err, "applyUpdate must not error when in desync and update stored")

	require.Eventually(t, checkForRoutineRefresh, time.Second, time.Millisecond*50, "LastUpdateID must return to snapshot and update applied to state after invalidateCache is processed")

	m.deadline = time.Second * 5
	badUpdate := *goodUpdate
	badUpdate.UpdateTime = time.Time{}
	badUpdate.UpdateID = 1333
	cache.m.Lock()
	err = m.applyUpdate(t.Context(), cache, 1334, &badUpdate)
	cache.m.Unlock()
	require.NoError(t, err, "applyUpdate must not error when applying update fails, this will be filtered because it will be behind last update ID")

	err = m.ProcessOrderbookUpdate(t.Context(), 1337, goodUpdate)
	require.NoError(t, err, "ProcessOrderbookUpdate must not error when queueing good update")
	require.Eventually(t, checkForRoutineRefresh, time.Second, time.Millisecond*50, "LastUpdateID must return to snapshot state after invalidateCache is processed")

	goodUpdate.UpdateID = 1339
	err = m.ProcessOrderbookUpdate(t.Context(), 1339, goodUpdate)
	require.NoError(t, err, "ProcessOrderbookUpdate must not error when applying good update")
	id, err := m.ob.LastUpdateID(currency.NewBTCUSDT(), asset.USDTMarginedFutures)
	require.NoError(t, err, "LastUpdateID must not error after successful update application")
	require.Equal(t, int64(1339), id, "LastUpdateID must match the last applied update ID")
}

func TestApplyUpdateInvalidateOnUpdateError(t *testing.T) {
	t.Parallel()

	tp := newTestParams()
	m := NewUpdateManager(&tp)
	m.delay = time.Second
	pair, err := currency.NewPairFromStrings("APPLYERR", "SPOT")
	require.NoError(t, err)
	require.NoError(t, m.ob.LoadSnapshot(t.Context(), &orderbook.Book{
		Exchange:     m.ob.exchangeName,
		Pair:         pair,
		Asset:        asset.Spot,
		LastUpdated:  time.Now(),
		LastUpdateID: 1336,
	}), "LoadSnapshot must not error")

	cache, err := m.loadCache(pair, asset.Spot)
	require.NoError(t, err, "loadCache must not error")

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	cache.m.Lock()
	err = m.applyUpdate(ctx, cache, 1337, &orderbook.Update{Pair: pair, Asset: asset.Spot})
	cache.m.Unlock()
	require.NoError(t, err, "applyUpdate must not error when invalidating after update failure")

	cache.m.Lock()
	require.Equal(t, cacheStateQueuing, cache.state, "cache must enter queuing state after invalidation")
	require.NotEmpty(t, cache.updates, "cache must queue the update before sync starts")
	cache.m.Unlock()

	cancel()

	require.Eventually(t, func() bool {
		cache.m.Lock()
		defer cache.m.Unlock()
		return cache.state == cacheStateInitialised && len(cache.updates) == 0
	}, time.Second, time.Millisecond*50, "cancellation must reset the cache and clear pending updates")
}

func TestInitialiseOrderbookCache(t *testing.T) {
	t.Parallel()

	tp := newTestParams()
	m := NewUpdateManager(&tp)
	m.delay = time.Second
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	update := &orderbook.Update{
		Pair:       currency.NewBTCUSDT(),
		Asset:      asset.Spot,
		AllowEmpty: true,
		UpdateID:   1338,
		UpdateTime: time.Now(),
	}
	cache := &updateCache{}
	cache.m.Lock()
	m.initialiseOrderbookCache(ctx, 1337, update, cache)
	require.Equal(t, cacheStateQueuing, cache.state, "state must be queuing")
	require.NotEmpty(t, cache.updates, "updates must have queued update")
	cache.m.Unlock()

	eventuallyCondition := func() bool {
		cache.m.Lock()
		defer cache.m.Unlock()
		return cache.state == cacheStateInitialised && len(cache.updates) == 0
	}
	require.Eventually(t, eventuallyCondition, time.Second, time.Millisecond*50, "cancellation must reset the cache and clear pending updates")
}

func TestInvalidateCache(t *testing.T) {
	t.Parallel()
	tp := newTestParams()
	m := NewUpdateManager(&tp)
	m.delay = time.Second
	cache, err := m.loadCache(currency.NewBTCUSDT(), asset.Spot)
	require.NoError(t, err, "loadCache must not error")

	cache.m.Lock()
	cache.state = cacheStateSynced
	cache.m.Unlock()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	cache.m.Lock()
	err = m.invalidateCache(ctx, 1337, &orderbook.Update{
		Pair:       currency.NewBTCUSDT(),
		Asset:      asset.Spot,
		AllowEmpty: true,
		UpdateID:   1338,
		UpdateTime: time.Now(),
	}, cache)
	require.ErrorIs(t, err, orderbook.ErrDepthNotFound, "invalidateCache must error but still trigger syncOrderbook")

	require.Equal(t, cacheStateQueuing, cache.state, "state must be queuing after invalidateCache")
	require.NotEmpty(t, cache.updates, "updates must not be empty after invalidateCache")
	cache.m.Unlock()

	cancel()

	eventuallyCondition := func() bool {
		cache.m.Lock()
		defer cache.m.Unlock()
		return cache.state == cacheStateInitialised && len(cache.updates) == 0
	}
	require.Eventually(t, eventuallyCondition, time.Second, time.Millisecond*50, "cancellation must reset the cache and clear pending updates")
}

func TestSyncOrderbook(t *testing.T) {
	t.Parallel()

	cache := &updateCache{}
	tp := newTestParams()
	m := NewUpdateManager(&tp)
	pair := currency.NewPair(currency.ETH, currency.USDT)

	ctxCancel, cancel := context.WithCancel(t.Context())
	cancel()
	m.delay = time.Millisecond * 10
	err := m.syncOrderbook(ctxCancel, cache, pair, asset.Spot)
	require.ErrorIs(t, err, context.Canceled, "must error due to context cancellation on select case")

	m.fetchOrderbook = fetchOrderbookNotFoundError
	err = m.syncOrderbook(t.Context(), cache, currency.NewBTCUSD(), asset.Spot)
	require.ErrorIs(t, err, orderbook.ErrDepthNotFound, "must error due to depth not found when calling fetch orderbook")

	m.deadline = time.Millisecond * 10
	m.fetchOrderbook = fetchOrderbookFailure
	cache.updates = []pendingUpdate{{update: &orderbook.Update{Pair: pair, Asset: asset.Spot}}}
	err = m.syncOrderbook(t.Context(), cache, pair, asset.Spot)
	require.ErrorIs(t, err, context.DeadlineExceeded, "must error due to deadline exceeded when waiting for update")

	cache.updates = []pendingUpdate{{update: &orderbook.Update{Pair: pair, Asset: asset.Spot, UpdateID: 1337}}}
	err = m.syncOrderbook(t.Context(), cache, pair, asset.Spot)
	require.ErrorIs(t, err, orderbook.ErrLastUpdatedNotSet, "must error due to orderbook invalid when loading snapshot")

	m.fetchOrderbook = fetchOrderbookMock
	cache.updates = []pendingUpdate{{update: &orderbook.Update{Pair: pair, Asset: asset.USDTMarginedFutures, UpdateID: 1337, AllowEmpty: true, UpdateTime: time.Now()}}}
	err = m.syncOrderbook(t.Context(), cache, pair, asset.USDTMarginedFutures)
	require.NoError(t, err)

	t.Run("a new socket can sync after cancellation during the fetch delay", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			params := newTestParams()
			params.FetchOrderbook = fetchOrderbookMock
			params.FetchDelay = time.Second
			m := NewUpdateManager(&params)
			pair := currency.NewPair(currency.LTC, currency.USDT)
			update := func(id int64) *orderbook.Update {
				return &orderbook.Update{Pair: pair, Asset: asset.Spot, UpdateID: id, AllowEmpty: true, UpdateTime: time.Now()}
			}
			ctx, retire := context.WithCancel(t.Context())
			require.NoError(t, m.ProcessOrderbookUpdate(ctx, 1336, update(1336)), "the first update must start a sync")
			synctest.Wait()
			retire()
			synctest.Wait()

			require.NoError(t, m.ProcessOrderbookUpdate(t.Context(), 1337, update(1337)), "the replacement socket's update must be accepted")
			time.Sleep(params.FetchDelay)
			synctest.Wait()
			id, err := params.Orderbook.LastUpdateID(pair, asset.Spot)
			require.NoError(t, err, "the replacement socket must sync the book")
			assert.Equal(t, int64(1337), id, "the book should include the replacement socket's update")
		})
	})
}

func TestSyncOrderbookApplyPendingUpdatesFailure(t *testing.T) {
	t.Parallel()

	tp := newTestParams()
	m := NewUpdateManager(&tp)
	m.fetchOrderbook = fetchOrderbookMock
	m.checkPendingUpdate = func(_, _ int64, _ *orderbook.Update) (bool, error) {
		return true, nil
	}
	pair, err := currency.NewPairFromStrings("SYNCFAIL", "BTC")
	require.NoError(t, err)
	cache := &updateCache{
		updates: []pendingUpdate{{
			firstUpdateID: 1337,
			update:        &orderbook.Update{Pair: pair, Asset: asset.USDTMarginedFutures, UpdateID: 1337, AllowEmpty: true, UpdateTime: time.Now()},
		}},
		state: cacheStateQueuing,
	}

	err = m.syncOrderbook(t.Context(), cache, pair, asset.USDTMarginedFutures)
	require.ErrorIs(t, err, errPendingUpdatesNotApplied, "syncOrderbook must surface applyPendingUpdates errors")
	assert.Equal(t, cacheStateInitialised, cache.state, "syncOrderbook should reset cache state on pending update failures")
	assert.Empty(t, cache.updates, "syncOrderbook should clear pending updates after failure")
}

func TestApplyPendingUpdates(t *testing.T) {
	t.Parallel()

	tp := newTestParams()
	m := NewUpdateManager(&tp)
	pair := currency.NewPair(currency.LTC, currency.USDT)

	err := m.applyPendingUpdates(&updateCache{})
	require.ErrorIs(t, err, errUpdatesNotSupplied, "applyPendingUpdates must error when the pending-update queue is empty")

	err = m.applyPendingUpdates(&updateCache{updates: []pendingUpdate{
		{update: &orderbook.Update{Asset: asset.Spot}},
	}})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "applyPendingUpdates must error when the currency pair is empty")

	err = m.applyPendingUpdates(&updateCache{updates: []pendingUpdate{
		{update: &orderbook.Update{Pair: pair}},
	}})
	require.ErrorIs(t, err, asset.ErrInvalidAsset, "applyPendingUpdates must error when the asset is invalid")

	err = m.applyPendingUpdates(&updateCache{updates: []pendingUpdate{
		{update: &orderbook.Update{Pair: pair, Asset: asset.Spot}},
	}})
	require.ErrorIs(t, err, orderbook.ErrDepthNotFound, "applyPendingUpdates must error when the orderbook depth is not found")

	err = m.ob.LoadSnapshot(t.Context(), &orderbook.Book{Pair: pair, Asset: asset.Spot, Exchange: m.ob.exchangeName, LastUpdated: time.Now()})
	require.NoError(t, err, "LoadSnapshot must not error")

	expectedErr := errors.New("test error")
	m.checkPendingUpdate = func(_, _ int64, _ *orderbook.Update) (bool, error) {
		return false, expectedErr
	}
	err = m.applyPendingUpdates(&updateCache{updates: []pendingUpdate{
		{update: &orderbook.Update{Pair: pair, Asset: asset.Spot}},
	}})
	require.ErrorIs(t, err, expectedErr, "applyPendingUpdates must return the pending-update check error")

	m.checkPendingUpdate = func(_, _ int64, _ *orderbook.Update) (bool, error) {
		return true, nil
	}
	err = m.applyPendingUpdates(&updateCache{updates: []pendingUpdate{
		{update: &orderbook.Update{Pair: pair, Asset: asset.Spot}},
	}})
	require.ErrorIs(t, err, errPendingUpdatesNotApplied, "applyPendingUpdates must error when every pending update is skipped")

	m.checkPendingUpdate = func(_, _ int64, _ *orderbook.Update) (bool, error) {
		return false, nil
	}
	err = m.applyPendingUpdates(&updateCache{updates: []pendingUpdate{
		{update: &orderbook.Update{Pair: pair, Asset: asset.Spot}},
	}})
	require.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "applyPendingUpdates must error when update application invalidates the orderbook")

	err = m.ob.LoadSnapshot(t.Context(), &orderbook.Book{Pair: pair, Asset: asset.Spot, Exchange: m.ob.exchangeName, LastUpdated: time.Now()})
	require.NoError(t, err, "LoadSnapshot must not error after orderbook invalidation")

	cache := &updateCache{updates: []pendingUpdate{
		{update: &orderbook.Update{Pair: pair, Asset: asset.Spot, AllowEmpty: true, UpdateTime: time.Now()}},
	}}
	err = m.applyPendingUpdates(cache)
	require.NoError(t, err, "applyPendingUpdates must not error when update application succeeds")
	assert.Equal(t, cacheStateSynced, cache.state, "applyPendingUpdates should set the cache state to synced")

	pair, err = currency.NewPairFromStrings("PENDSEQ", "USDT")
	require.NoError(t, err, "NewPairFromStrings must not error")
	err = m.ob.LoadSnapshot(t.Context(), &orderbook.Book{Pair: pair, Asset: asset.Spot, Exchange: m.ob.exchangeName, LastUpdated: time.Now(), LastUpdateID: 1336})
	require.NoError(t, err, "LoadSnapshot must not error for the pending-sequence orderbook")

	err = m.applyPendingUpdates(&updateCache{updates: []pendingUpdate{
		{firstUpdateID: 1337, update: &orderbook.Update{Pair: pair, Asset: asset.Spot, UpdateID: 1337, AllowEmpty: true, UpdateTime: time.Now()}},
		{firstUpdateID: 1339, update: &orderbook.Update{Pair: pair, Asset: asset.Spot, UpdateID: 1339, AllowEmpty: true, UpdateTime: time.Now()}},
	}})
	require.ErrorIs(t, err, ErrOrderbookSnapshotOutdated, "applyPendingUpdates must error when a later pending update is out of sequence")
}

func TestApplyPendingUpdatesKeyMismatch(t *testing.T) {
	t.Parallel()

	pairMismatchKey, err := currency.NewPairFromStrings("PENDKEYPAIR", "USDT")
	require.NoError(t, err, "NewPairFromStrings must not error for the pair-mismatch pending-update key")
	assetMismatchKey, err := currency.NewPairFromStrings("PENDKEYASSET", "USDT")
	require.NoError(t, err, "NewPairFromStrings must not error for the asset-mismatch pending-update key")
	otherPair, err := currency.NewPairFromStrings("PENDOTHER", "BTC")
	require.NoError(t, err, "NewPairFromStrings must not error for the mismatched pending-update key")

	for _, tc := range []struct {
		name        string
		pendingPair currency.Pair
		updatePair  currency.Pair
		updateAsset asset.Item
		wantContext string
	}{
		{name: "pair", pendingPair: pairMismatchKey, updatePair: otherPair, updateAsset: asset.Spot, wantContext: otherPair.String()},
		{name: "asset", pendingPair: assetMismatchKey, updatePair: assetMismatchKey, updateAsset: asset.Futures, wantContext: asset.Futures.String()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tp := newTestParams()
			m := NewUpdateManager(&tp)
			err := m.ob.LoadSnapshot(t.Context(), &orderbook.Book{Pair: tc.pendingPair, Asset: asset.Spot, Exchange: m.ob.exchangeName, LastUpdated: time.Now(), LastUpdateID: 10})
			require.NoError(t, err, "LoadSnapshot must not error for the pending-update key")
			<-m.ob.dataHandler.C
			cache := &updateCache{
				state: cacheStateQueuing,
				updates: []pendingUpdate{
					{firstUpdateID: 11, update: &orderbook.Update{Pair: tc.pendingPair, Asset: asset.Spot, UpdateID: 11, AllowEmpty: true, UpdateTime: time.Now()}},
					{firstUpdateID: 12, update: &orderbook.Update{Pair: tc.updatePair, Asset: tc.updateAsset, UpdateID: 12, AllowEmpty: true, UpdateTime: time.Now()}},
				},
			}

			err = m.applyPendingUpdates(cache)
			require.ErrorIs(t, err, errPendingUpdateKeyMismatch, "applyPendingUpdates must error when pending update keys differ")
			assert.Contains(t, err.Error(), tc.wantContext, "applyPendingUpdates error should identify the mismatched pending-update key")
			lastUpdateID, lastUpdateErr := m.ob.LastUpdateID(tc.pendingPair, asset.Spot)
			require.NoError(t, lastUpdateErr, "LastUpdateID must not error after rejecting mismatched pending updates")
			assert.Equal(t, int64(10), lastUpdateID, "applyPendingUpdates should reject a mismatched queue before applying an update")
			assert.Empty(t, m.ob.dataHandler.C, "applyPendingUpdates should reject a mismatched queue before publishing an update")
			assert.Equal(t, cacheStateQueuing, cache.state, "applyPendingUpdates should not sync pending updates with different keys")
		})
	}
}

func TestApplyPendingUpdatesCachedDepthAfterSkip(t *testing.T) {
	t.Parallel()

	tp := newTestParams()
	m := NewUpdateManager(&tp)
	pair, err := currency.NewPairFromStrings("PENDSKIP", "USDT")
	require.NoError(t, err, "NewPairFromStrings must not error")
	err = m.ob.LoadSnapshot(t.Context(), &orderbook.Book{Pair: pair, Asset: asset.Spot, Exchange: m.ob.exchangeName, LastUpdated: time.Now(), LastUpdateID: 10})
	require.NoError(t, err, "LoadSnapshot must not error for the skipped-update orderbook")
	m.checkPendingUpdate = func(_, _ int64, update *orderbook.Update) (bool, error) {
		return update.UpdateID == 10, nil
	}

	cache := &updateCache{updates: []pendingUpdate{
		{firstUpdateID: 10, update: &orderbook.Update{Pair: pair, Asset: asset.Spot, UpdateID: 10, AllowEmpty: true, UpdateTime: time.Now()}},
		{firstUpdateID: 11, update: &orderbook.Update{Pair: pair, Asset: asset.Spot, UpdateID: 11, AllowEmpty: true, UpdateTime: time.Now()}},
	}}
	err = m.applyPendingUpdates(cache)
	require.NoError(t, err, "applyPendingUpdates must not error after skipping an outdated pending update")
	assert.Equal(t, cacheStateSynced, cache.state, "applyPendingUpdates should sync after skipping an outdated pending update")
	lastUpdateID, err := m.ob.LastUpdateID(pair, asset.Spot)
	require.NoError(t, err, "LastUpdateID must not error for the skipped-update orderbook")
	assert.Equal(t, int64(11), lastUpdateID, "LastUpdateID should return the applied update ID after a skip")
}

func TestApplyPendingUpdatesCachedDepthAdvances(t *testing.T) {
	t.Parallel()

	tp := newTestParams()
	m := NewUpdateManager(&tp)
	pair, err := currency.NewPairFromStrings("PENDADVANCE", "USDT")
	require.NoError(t, err, "NewPairFromStrings must not error")
	err = m.ob.LoadSnapshot(t.Context(), &orderbook.Book{Pair: pair, Asset: asset.Spot, Exchange: m.ob.exchangeName, LastUpdated: time.Now(), LastUpdateID: 10})
	require.NoError(t, err, "LoadSnapshot must not error for the advancing orderbook")

	cache := &updateCache{updates: []pendingUpdate{
		{firstUpdateID: 11, update: &orderbook.Update{Pair: pair, Asset: asset.Spot, UpdateID: 11, AllowEmpty: true, UpdateTime: time.Now()}},
		{firstUpdateID: 12, update: &orderbook.Update{Pair: pair, Asset: asset.Spot, UpdateID: 12, AllowEmpty: true, UpdateTime: time.Now()}},
	}}
	err = m.applyPendingUpdates(cache)
	require.NoError(t, err, "applyPendingUpdates must not error for consecutive in-sequence updates")
	assert.Equal(t, cacheStateSynced, cache.state, "applyPendingUpdates should sync consecutive in-sequence updates")
	lastUpdateID, err := m.ob.LastUpdateID(pair, asset.Spot)
	require.NoError(t, err, "LastUpdateID must not error for the advancing orderbook")
	assert.Equal(t, int64(12), lastUpdateID, "LastUpdateID should advance to the final applied update ID")
}

func TestApplyPendingUpdatesCachedDepthInvalidated(t *testing.T) {
	t.Parallel()

	tp := newTestParams()
	m := NewUpdateManager(&tp)
	pair, err := currency.NewPairFromStrings("PENDINVALID", "USDT")
	require.NoError(t, err, "NewPairFromStrings must not error")
	err = m.ob.LoadSnapshot(t.Context(), &orderbook.Book{Pair: pair, Asset: asset.Spot, Exchange: m.ob.exchangeName, LastUpdated: time.Now(), LastUpdateID: 10})
	require.NoError(t, err, "LoadSnapshot must not error for the invalidation orderbook")

	var invalidationErr error
	m.checkPendingUpdate = func(_, _ int64, _ *orderbook.Update) (bool, error) {
		invalidationErr = m.ob.InvalidateOrderbook(pair, asset.Spot)
		return true, nil
	}
	err = m.applyPendingUpdates(&updateCache{updates: []pendingUpdate{
		{firstUpdateID: 10, update: &orderbook.Update{Pair: pair, Asset: asset.Spot, UpdateID: 10, AllowEmpty: true, UpdateTime: time.Now()}},
		{firstUpdateID: 11, update: &orderbook.Update{Pair: pair, Asset: asset.Spot, UpdateID: 11, AllowEmpty: true, UpdateTime: time.Now()}},
	}})
	assert.NoError(t, invalidationErr, "InvalidateOrderbook should not error")
	require.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "applyPendingUpdates must return the cached depth invalidation error")
}

func TestWaitForUpdate(t *testing.T) {
	t.Parallel()

	cache := &updateCache{
		updates: []pendingUpdate{
			{update: &orderbook.Update{Pair: currency.NewBTCUSD(), Asset: asset.Spot, UpdateID: 1337, AllowEmpty: true, UpdateTime: time.Now()}},
		},
	}

	err := cache.waitForUpdate(t.Context(), 1337)
	require.NoError(t, err)

	ctx, cancel := context.WithDeadline(t.Context(), time.Now())
	defer cancel()
	err = cache.waitForUpdate(ctx, 1338)
	require.ErrorIs(t, err, context.DeadlineExceeded)

	cache.ch = make(chan int64, 1)
	var wg sync.WaitGroup
	wg.Go(func() {
		err = cache.waitForUpdate(t.Context(), 1338)
	})
	cache.m.Lock()
	cache.updates = append(cache.updates, pendingUpdate{update: &orderbook.Update{UpdateID: 1338}})
	cache.m.Unlock()
	cache.ch <- 1338
	wg.Wait()
	assert.NoError(t, err)
}

func TestWaitForUpdateRechecksQueue(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cache := &updateCache{ch: make(chan int64, 1), updates: []pendingUpdate{{update: &orderbook.Update{UpdateID: 1337}}}}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		errCh := make(chan error, 1)
		go func() { errCh <- cache.waitForUpdate(ctx, 1339) }()
		synctest.Wait()

		cache.ch <- 1337 // A stale notification must not end the wait.
		synctest.Wait()
		require.Empty(t, errCh, "waitForUpdate must keep waiting after a stale notification")

		cache.m.Lock()
		cache.updates = append(cache.updates, pendingUpdate{update: &orderbook.Update{UpdateID: 1338}})
		cache.m.Unlock()
		cache.ch <- 1338
		synctest.Wait()
		require.Empty(t, errCh, "waitForUpdate must keep waiting until the queue reaches the update")

		cache.m.Lock()
		cache.updates = append(cache.updates, pendingUpdate{update: &orderbook.Update{UpdateID: 1340}})
		cache.m.Unlock()
		cache.ch <- 1337 // A stale notification must not hide the latest queued update.
		assert.NoError(t, <-errCh, "waitForUpdate should observe the latest queued update despite a stale notification")
	})
}

func TestClearWithLock(t *testing.T) {
	t.Parallel()
	cache := &updateCache{
		updates: []pendingUpdate{{update: &orderbook.Update{}}},
		state:   cacheStateQueuing,
	}
	cache.clearWithLock()
	assert.Empty(t, cache.updates, "pending updates should be cleared")
	assert.Equal(t, cacheStateInitialised, cache.state, "the cache should be ready to sync again")
}

func TestClearNoLock(t *testing.T) {
	t.Parallel()
	cache := &updateCache{updates: []pendingUpdate{{update: &orderbook.Update{}}}}
	cache.clearNoLock()
	require.Empty(t, cache.updates)
}
