package orderbook

import (
	"errors"
	"math"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
)

var (
	id           = uuid.NewV4()
	accuracy10dp = 1 / math.Pow10(10)
)

func TestGetLength(t *testing.T) {
	t.Parallel()
	d := NewDepth(id)
	err := d.Invalidate(nil)
	assert.ErrorIs(t, err, ErrOrderbookInvalid, "Invalidate should error correctly")

	_, err = d.GetAskLength()
	assert.ErrorIs(t, err, ErrOrderbookInvalid, "GetAskLength should error with invalid depth")

	err = d.LoadSnapshot(&Book{Bids: Levels{{Price: 1337}}, LastUpdated: time.Now(), LastPushed: time.Now(), RestSnapshot: true})
	assert.NoError(t, err, "LoadSnapshot should not error")

	askLen, err := d.GetAskLength()
	assert.NoError(t, err, "GetAskLength should not error")
	assert.Zero(t, askLen, "ask length should be zero")

	d.askLevels.load([]Level{{Price: 1337}})

	askLen, err = d.GetAskLength()
	assert.NoError(t, err, "GetAskLength should not error")
	assert.Equal(t, 1, askLen, "Ask Length should be correct")

	d = NewDepth(id)
	err = d.Invalidate(nil)
	assert.ErrorIs(t, err, ErrOrderbookInvalid, "Invalidate should error correctly")

	_, err = d.GetBidLength()
	assert.ErrorIs(t, err, ErrOrderbookInvalid, "GetBidLength should error with invalid depth")

	err = d.LoadSnapshot(&Book{Asks: Levels{{Price: 1337}}, LastUpdated: time.Now(), LastPushed: time.Now(), RestSnapshot: true})
	assert.NoError(t, err, "LoadSnapshot should not error")

	bidLen, err := d.GetBidLength()
	assert.NoError(t, err, "GetBidLength should not error")
	assert.Zero(t, bidLen, "bid length should be zero")

	d.bidLevels.load([]Level{{Price: 1337}})

	bidLen, err = d.GetBidLength()
	assert.NoError(t, err, "GetBidLength should not error")
	assert.Equal(t, 1, bidLen, "Bid Length should be correct")
}

func TestRetrieve(t *testing.T) {
	t.Parallel()
	d := NewDepth(id)
	d.askLevels.load([]Level{{Price: 1337}})
	d.bidLevels.load([]Level{{Price: 1337}})
	d.options = options{
		exchange:               "THE BIG ONE!!!!!!",
		pair:                   currency.NewPair(currency.THETA, currency.USD),
		asset:                  asset.DownsideProfitContract,
		lastUpdated:            time.Now(),
		lastPushed:             time.Now(),
		insertedAt:             time.Now(),
		lastUpdateID:           1337,
		priceDuplication:       true,
		isFundingRate:          true,
		validateOrderbook:      true,
		restSnapshot:           true,
		idAligned:              true,
		maxDepth:               10,
		checksumStringRequired: true,
	}

	// If we add anymore options to the options struct later this will complain
	// generally want to return a full carbon copy
	mirrored := reflect.Indirect(reflect.ValueOf(d.options))
	for n := range mirrored.NumField() {
		structVal := mirrored.Field(n)
		assert.Falsef(t, structVal.IsZero(), "struct field %q not tested", mirrored.Type().Field(n).Name)
	}

	ob, err := d.Retrieve()
	assert.NoError(t, err, "Retrieve should not error")
	assert.Len(t, ob.Asks, 1, "Should have correct Asks")
	assert.Len(t, ob.Bids, 1, "Should have correct Bids")
	assert.Equal(t, "THE BIG ONE!!!!!!", ob.Exchange, "Should have correct Exchange")
	assert.Equal(t, currency.NewPair(currency.THETA, currency.USD), ob.Pair, "Should have correct Pair")
	assert.Equal(t, asset.DownsideProfitContract, ob.Asset, "Should have correct Asset")
	assert.Equal(t, d.options.lastUpdated, ob.LastUpdated, "Should have correct LastUpdated")
	assert.Equal(t, d.options.lastPushed, ob.LastPushed, "Should have correct LastPushed")
	assert.Equal(t, d.options.insertedAt, ob.InsertedAt, "Should have correct InsertedAt")
	assert.EqualValues(t, 1337, ob.LastUpdateID, "Should have correct LastUpdateID")
	assert.True(t, ob.PriceDuplication, "Should have correct PriceDuplication")
	assert.True(t, ob.IsFundingRate, "Should have correct IsFundingRate")
	assert.True(t, ob.ValidateOrderbook, "Should have correct ValidateOrderbook")
	assert.True(t, ob.RestSnapshot, "Should have correct RestSnapshot")
	assert.True(t, ob.IDAlignment, "Should have correct IDAligned")
	assert.Equal(t, 10, ob.MaxDepth, "Should have correct MaxDepth")
	assert.True(t, ob.ChecksumStringRequired, "Should have correct ChecksumStringRequired")
}

func TestSummary(t *testing.T) { //nolint:tparallel // The cases run in turn, as each depth is summarised without and then with totals before and after it is invalidated, so a stale summary fails
	t.Parallel()
	newDepth := func() *Depth {
		d := NewDepth(id)
		d.options = options{
			exchange: "Binance",
			pair:     currency.NewBTCUSDT(),
			asset:    asset.Spot,
		}
		d.bidLevels.load(Levels{{Price: 100, Amount: 2}, {Price: 99, Amount: 3}})
		d.askLevels.load(Levels{{Price: 101, Amount: 4}})
		return d
	}

	// d runs the valid cases, is invalidated below, then runs the first invalid cases, so each case also covers what
	// earlier calls left on it
	d := newDepth()
	withoutTotals := DepthSummary{Exchange: "Binance", Pair: currency.NewBTCUSDT(), Asset: asset.Spot, BidCount: 2, AskCount: 1}
	withTotals := withoutTotals
	withTotals.BidsAmount, withTotals.BidsValue, withTotals.AsksAmount, withTotals.AsksValue = 5, 497, 4, 404
	for _, tc := range []struct {
		name          string
		includeTotals bool
		exp           DepthSummary
	}{
		{name: "valid without totals", exp: withoutTotals},
		{name: "valid with totals", includeTotals: true, exp: withTotals},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := d.Summary(tc.includeTotals)
			require.NoError(t, err, "Summary must not error")
			assert.Equal(t, tc.exp, got, "Summary should return the book's details")
		})
	}
	stored := d.Invalidate(nil)
	require.ErrorIs(t, stored, ErrOrderbookInvalid, "Invalidate must return ErrOrderbookInvalid")

	withReason := newDepth()
	for _, includeTotals := range []bool{false, true} {
		_, err := withReason.Summary(includeTotals)
		require.NoError(t, err, "Summary must not error before the depth is invalidated")
	}
	errReason := errors.New("test reason")
	storedWithReason := withReason.Invalidate(errReason)
	require.ErrorIs(t, storedWithReason, errReason, "Invalidate must keep its reason")
	for _, tc := range []struct {
		name          string
		depth         *Depth
		stored        error
		includeTotals bool
	}{
		{name: "invalid without totals", depth: d, stored: stored},
		{name: "invalid with totals", depth: d, stored: stored, includeTotals: true},
		{name: "invalid with a reason, without totals", depth: withReason, stored: storedWithReason},
		{name: "invalid with a reason, with totals", depth: withReason, stored: storedWithReason, includeTotals: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.depth.Summary(tc.includeTotals)
			assert.ErrorIs(t, err, ErrOrderbookInvalid, "Summary should return an invalid depth's error")
			assert.Same(t, tc.stored, err, "Summary should return the error the depth was invalidated with")
			assert.Zero(t, got, "Summary should return no details for an invalid depth")
		})
	}
}

// BenchmarkSummary summarises a depth of 1,000 levels a side, as the engine does for each websocket orderbook update
func BenchmarkSummary(b *testing.B) {
	bids := make(Levels, 1000)
	asks := make(Levels, 1000)
	for i := range 1000 {
		bids[i] = Level{Price: 50000 - float64(i), Amount: 1}
		asks[i] = Level{Price: 50001 + float64(i), Amount: 1}
	}
	d := NewDepth(id)
	d.options = options{exchange: "Binance", pair: currency.NewBTCUSDT(), asset: asset.Spot}
	d.bidLevels.load(bids)
	d.askLevels.load(asks)
	for _, includeTotals := range []bool{false, true} {
		b.Run("includeTotals="+strconv.FormatBool(includeTotals), func(b *testing.B) {
			for b.Loop() {
				if _, err := d.Summary(includeTotals); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestTotalAmounts(t *testing.T) {
	t.Parallel()
	d := NewDepth(id)

	err := d.Invalidate(nil)
	assert.ErrorIs(t, err, ErrOrderbookInvalid, "Invalidate should error correctly")
	_, _, err = d.TotalBidAmounts()
	assert.ErrorIs(t, err, ErrOrderbookInvalid, "TotalBidAmounts should error correctly")

	d.validationError = nil
	liquidity, value, err := d.TotalBidAmounts()
	assert.NoError(t, err, "TotalBidAmounts should not error")
	assert.Zero(t, liquidity, "total bid liquidity should be zero")
	assert.Zero(t, value, "total bid value should be zero")

	err = d.Invalidate(nil)
	assert.ErrorIs(t, err, ErrOrderbookInvalid, "Invalidate should error correctly")

	_, _, err = d.TotalAskAmounts()
	assert.ErrorIs(t, err, ErrOrderbookInvalid, "TotalAskAmounts should error correctly")

	d.validationError = nil

	liquidity, value, err = d.TotalAskAmounts()
	assert.NoError(t, err, "TotalAskAmounts should not error")
	assert.Zero(t, liquidity, "total ask liquidity should be zero")
	assert.Zero(t, value, "total ask value should be zero")

	d.askLevels.load([]Level{{Price: 1337, Amount: 1}})
	d.bidLevels.load([]Level{{Price: 1337, Amount: 10}})

	liquidity, value, err = d.TotalBidAmounts()
	assert.NoError(t, err, "TotalBidAmounts should not error")
	assert.Equal(t, 10.0, liquidity, "total bid liquidity should be correct")
	assert.Equal(t, 13370.0, value, "total bid value should be correct")

	liquidity, value, err = d.TotalAskAmounts()
	assert.NoError(t, err, "TotalAskAmounts should not error")
	assert.Equal(t, 1.0, liquidity, "total ask liquidity should be correct")
	assert.Equal(t, 1337.0, value, "total ask value should be correct")
}

func TestLoadSnapshot(t *testing.T) {
	t.Parallel()
	d := NewDepth(id)
	err := d.LoadSnapshot(&Book{Bids: Levels{{Price: 1337, Amount: 1}}, Asks: Levels{{Price: 1337, Amount: 10}}, LastPushed: time.Now()})
	assert.ErrorIs(t, err, ErrLastUpdatedNotSet, "LoadSnapshot should error correctly")

	err = d.LoadSnapshot(&Book{Bids: Levels{{Price: 1337, Amount: 2}}, Asks: Levels{{Price: 1338, Amount: 10}}, LastUpdated: time.Now(), LastPushed: time.Now()})
	assert.NoError(t, err, "LoadSnapshot should not error")

	ob, err := d.Retrieve()
	assert.NoError(t, err, "Retrieve should not error")

	assert.Equal(t, 1338.0, ob.Asks[0].Price, "Top ask price should be correct")
	assert.Equal(t, 10.0, ob.Asks[0].Amount, "Top ask amount should be correct")
	assert.Equal(t, 1337.0, ob.Bids[0].Price, "Top bid price should be correct")
	assert.Equal(t, 2.0, ob.Bids[0].Amount, "Top bid amount should be correct")
}

func TestLoadSnapshotWithOptions(t *testing.T) {
	t.Parallel()
	pair := currency.NewBTCUSD()
	first := &Book{
		Bids:              Levels{{Price: 100, Amount: 1}, {Price: 99, Amount: 1}},
		Asks:              Levels{{Price: 101, Amount: 1}, {Price: 102, Amount: 1}},
		Exchange:          "test",
		Pair:              pair,
		Asset:             asset.Spot,
		LastUpdated:       time.Unix(1, 0),
		LastPushed:        time.Unix(2, 0),
		LastUpdateID:      1,
		ValidateOrderbook: true,
		MaxDepth:          2,
	}
	// Every option but the depth's exchange, pair and asset differs from the first snapshot's
	second := &Book{
		Bids:                   Levels{{Price: 200, Amount: 2, StrPrice: "200", StrAmount: "2", ID: 2}, {Price: 200, Amount: 3, StrPrice: "200", StrAmount: "3", ID: 3}},
		Asks:                   Levels{{Price: 201, Amount: 2, StrPrice: "201", StrAmount: "2", ID: 4}},
		Exchange:               "test",
		Pair:                   pair,
		Asset:                  asset.Spot,
		LastUpdated:            time.Unix(3, 0),
		LastPushed:             time.Unix(4, 0),
		LastUpdateID:           2,
		PriceDuplication:       true,
		IsFundingRate:          true,
		RestSnapshot:           true,
		IDAlignment:            true,
		MaxDepth:               25,
		ChecksumStringRequired: true,
	}
	d := NewDepth(id)
	// load loads a snapshot with method, returning the book retrieved after it and the book expected: exp with the time
	// the snapshot was inserted at, which must be within the call
	load := func(method func(*Book) error, b, exp *Book) (got, want *Book) {
		t.Helper()
		before := time.Now()
		require.NoError(t, method(b), "loading a snapshot must not error")
		after := time.Now()
		got, err := d.Retrieve()
		require.NoError(t, err, "Retrieve must not error")
		assert.WithinRange(t, got.InsertedAt, before, after, "a snapshot should be inserted when it is loaded")
		inserted := *exp
		inserted.InsertedAt = got.InsertedAt
		return got, &inserted
	}

	got, exp := load(d.LoadSnapshotWithOptions, first, first)
	assert.Equal(t, exp, got, "LoadSnapshotWithOptions should load a snapshot with its options")

	noTime := *second
	noTime.LastUpdated = time.Time{}
	assert.ErrorIs(t, d.LoadSnapshotWithOptions(&noTime), ErrLastUpdatedNotSet, "LoadSnapshotWithOptions should refuse a snapshot without a time")
	unchanged, err := d.Retrieve()
	require.NoError(t, err, "Retrieve must not error")
	assert.Equal(t, exp, unchanged, "a snapshot without a time should change neither the levels nor the options")

	got, exp = load(d.LoadSnapshotWithOptions, second, second)
	assert.Equal(t, exp, got, "LoadSnapshotWithOptions should replace the levels and the options together")

	// LoadSnapshot takes a snapshot's levels and times but keeps the depth's options
	kept := *second
	kept.Bids, kept.Asks = first.Bids, first.Asks
	kept.LastUpdated, kept.LastPushed, kept.LastUpdateID, kept.RestSnapshot = first.LastUpdated, first.LastPushed, first.LastUpdateID, first.RestSnapshot
	got, exp = load(d.LoadSnapshot, first, &kept)
	assert.Equal(t, exp, got, "LoadSnapshot should keep the options LoadSnapshotWithOptions replaced")
}

func TestApplySnapshot(t *testing.T) {
	t.Parallel()
	// Each returns a new book, so that changing the levels of one submitted cannot change those expected
	held := func() *Book {
		return &Book{
			Bids:              Levels{{Price: 100, Amount: 1}},
			Asks:              Levels{{Price: 101, Amount: 1}},
			Exchange:          "test",
			Pair:              currency.NewBTCUSD(),
			Asset:             asset.Spot,
			LastUpdated:       time.Unix(1, 0),
			LastPushed:        time.Unix(2, 0),
			LastUpdateID:      1,
			ValidateOrderbook: true,
			MaxDepth:          10,
		}
	}
	incoming := func() *Book {
		return &Book{
			Bids:             Levels{{Price: 200, Amount: 2}, {Price: 200, Amount: 3}},
			Asks:             Levels{{Price: 201, Amount: 4}, {Price: 202, Amount: 5}, {Price: 203, Amount: 6}},
			Exchange:         "test",
			Pair:             currency.NewBTCUSD(),
			Asset:            asset.Spot,
			LastUpdated:      time.Unix(3, 0),
			LastPushed:       time.Unix(4, 0),
			LastUpdateID:     2,
			PriceDuplication: true,
			MaxDepth:         25,
		}
	}
	// At the held book's max depth, so that only the other options change
	sameDepth := func() *Book {
		b := incoming()
		b.MaxDepth = held().MaxDepth
		return b
	}
	// An empty book's snapshot, whose missing update ID and push time replace the held book's as its missing levels do
	empty := func() *Book {
		return &Book{
			Bids:        Levels{},
			Asks:        Levels{},
			Exchange:    "test",
			Pair:        currency.NewBTCUSD(),
			Asset:       asset.Spot,
			LastUpdated: time.Unix(3, 0),
		}
	}
	for _, tc := range []struct {
		name           string
		snapshot       func() *Book
		replaceOptions bool
		restSnapshot   bool
		invalid        bool
	}{
		{name: "options kept", snapshot: incoming, restSnapshot: true},
		{name: "options replaced", snapshot: incoming, replaceOptions: true},
		{name: "options replaced at the same max depth", snapshot: sameDepth, replaceOptions: true},
		{name: "options kept over an invalid book", snapshot: incoming, invalid: true},
		{name: "options replaced over an invalid book", snapshot: incoming, replaceOptions: true, restSnapshot: true, invalid: true},
		{name: "empty with options kept", snapshot: empty},
		{name: "empty with options replaced over an invalid book", snapshot: empty, replaceOptions: true, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := NewDepth(id)
			require.NoError(t, d.LoadSnapshotWithOptions(held()), "LoadSnapshotWithOptions must not error")
			if tc.invalid {
				require.ErrorIs(t, d.Invalidate(nil), ErrOrderbookInvalid, "Invalidate must return the depth's error")
			}
			apply := func(b *Book) error {
				d.m.Lock()
				defer d.m.Unlock()
				return d.applySnapshot(b, tc.replaceOptions)
			}

			before, beforeErr := d.Retrieve()
			beforeOptions := d.options
			noTime := tc.snapshot()
			noTime.LastUpdated = time.Time{}
			require.ErrorIs(t, apply(noTime), ErrLastUpdatedNotSet, "applySnapshot must refuse a snapshot without a time")
			after, afterErr := d.Retrieve()
			assert.Equal(t, beforeErr, afterErr, "a refused snapshot should leave a book as valid as it was")
			assert.Equal(t, before, after, "a refused snapshot should not change the levels")
			assert.Equal(t, beforeOptions, d.options, "a refused snapshot should not change the options")

			snapshot, exp := tc.snapshot(), tc.snapshot()
			snapshot.RestSnapshot, exp.RestSnapshot = tc.restSnapshot, tc.restSnapshot
			if !tc.replaceOptions {
				exp.PriceDuplication, exp.ValidateOrderbook, exp.MaxDepth = held().PriceDuplication, held().ValidateOrderbook, held().MaxDepth
			}
			changed, start := d.Wait(nil), time.Now()
			require.NoError(t, apply(snapshot), "applySnapshot must not error")
			// A caller may reuse the levels it submitted
			clear(snapshot.Bids)
			clear(snapshot.Asks)
			select {
			case <-changed:
			case <-time.After(5 * time.Second):
				assert.Fail(t, "applySnapshot should alert a routine waiting for a change")
			}
			got, err := d.Retrieve()
			require.NoError(t, err, "applySnapshot must leave the book valid")
			assert.WithinRange(t, got.InsertedAt, start, time.Now(), "applySnapshot should record when the snapshot is loaded")
			exp.InsertedAt = got.InsertedAt
			assert.Equal(t, exp, got, "applySnapshot should load the snapshot, with its options only when replacing them")
		})
	}
}

func TestLoadUnlessStreamed(t *testing.T) {
	t.Parallel()
	websocketBook := &Book{Bids: Levels{{Price: 1, Amount: 1}}, LastUpdated: time.Now(), LastUpdateID: 5}
	restBook := &Book{Bids: Levels{{Price: 2, Amount: 1}}, LastUpdated: time.Now(), RestSnapshot: true, DeferToWebsocketWithin: time.Minute}
	for _, tc := range []struct {
		name     string
		prepare  func(*testing.T, *Depth)
		incoming *Book
		loaded   bool
	}{
		{name: "snapshot", incoming: websocketBook, loaded: true},
		{name: "deferring snapshot into an empty depth", incoming: restBook, loaded: true},
		{name: "deferring snapshot over a websocket book", prepare: func(t *testing.T, d *Depth) {
			t.Helper()
			require.NoError(t, d.LoadSnapshot(websocketBook), "LoadSnapshot must load the websocket book")
		}, incoming: restBook},
		{name: "deferring snapshot over a websocket book not updated within its window", prepare: func(t *testing.T, d *Depth) {
			t.Helper()
			require.NoError(t, d.LoadSnapshot(websocketBook), "LoadSnapshot must load the websocket book")
			d.insertedAt = time.Now().Add(-2 * time.Minute)
		}, incoming: restBook, loaded: true},
		{name: "deferring snapshot over an invalid websocket book", prepare: func(t *testing.T, d *Depth) {
			t.Helper()
			require.NoError(t, d.LoadSnapshot(websocketBook), "LoadSnapshot must load the websocket book")
			_ = d.Invalidate(errors.New("test"))
		}, incoming: restBook, loaded: true},
		{name: "deferring snapshot over a REST snapshot", prepare: func(t *testing.T, d *Depth) {
			t.Helper()
			require.NoError(t, d.LoadSnapshot(&Book{Bids: Levels{{Price: 3, Amount: 1}}, LastUpdated: time.Now(), RestSnapshot: true}), "LoadSnapshot must load the REST snapshot")
		}, incoming: restBook, loaded: true},
		{name: "snapshot not deferring over a websocket book", prepare: func(t *testing.T, d *Depth) {
			t.Helper()
			require.NoError(t, d.LoadSnapshot(websocketBook), "LoadSnapshot must load the websocket book")
		}, incoming: &Book{Bids: Levels{{Price: 2, Amount: 1}}, LastUpdated: time.Now(), RestSnapshot: true}, loaded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := NewDepth(id)
			if tc.prepare != nil {
				tc.prepare(t, d)
			}
			before, _ := d.Retrieve()
			loaded, err := d.loadUnlessStreamed(tc.incoming)
			require.NoError(t, err, "loadUnlessStreamed must not error")
			assert.Equal(t, tc.loaded, loaded, "loadUnlessStreamed should report whether it loaded the snapshot")
			got, err := d.Retrieve()
			require.NoError(t, err, "Retrieve must not error")
			if !tc.loaded {
				assert.Equal(t, before, got, "loadUnlessStreamed should leave the websocket book as it was")
				return
			}
			assert.Equal(t, tc.incoming.Bids, got.Bids, "loadUnlessStreamed should load the snapshot's bids")
			assert.Equal(t, tc.incoming.RestSnapshot, got.RestSnapshot, "loadUnlessStreamed should record whether the snapshot came from REST")
		})
	}
	t.Run("deferring snapshot over a websocket book updated exactly its window ago", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d := NewDepth(id)
			require.NoError(t, d.LoadSnapshot(&Book{Bids: Levels{{Price: 1, Amount: 1}}, LastUpdated: time.Now(), LastUpdateID: 5}), "LoadSnapshot must load the websocket book")
			time.Sleep(time.Minute)
			loaded, err := d.loadUnlessStreamed(&Book{Bids: Levels{{Price: 2, Amount: 1}}, LastUpdated: time.Now(), RestSnapshot: true, DeferToWebsocketWithin: time.Minute})
			require.NoError(t, err, "loadUnlessStreamed must not error")
			assert.True(t, loaded, "loadUnlessStreamed should load a snapshot once the websocket book was updated its window ago")
		})
	})
	t.Run("snapshot without a time", func(t *testing.T) {
		t.Parallel()
		loaded, err := NewDepth(id).loadUnlessStreamed(&Book{Bids: Levels{{Price: 1, Amount: 1}}})
		assert.ErrorIs(t, err, ErrLastUpdatedNotSet, "loadUnlessStreamed should refuse a snapshot without a time")
		assert.False(t, loaded, "loadUnlessStreamed should report a refused snapshot unloaded")
	})
}

func TestInvalidateWebsocketSnapshot(t *testing.T) {
	t.Parallel()
	reason := errors.New("websocket gone")
	t.Run("websocket book", func(t *testing.T) {
		t.Parallel()
		d := NewDepth(id)
		require.NoError(t, d.LoadSnapshot(&Book{Bids: Levels{{Price: 1, Amount: 1}}, LastUpdated: time.Now()}), "LoadSnapshot must not error")
		d.InvalidateWebsocketSnapshot(reason)
		_, err := d.Retrieve()
		assert.ErrorIs(t, err, ErrOrderbookInvalid, "InvalidateWebsocketSnapshot should invalidate a book a websocket loaded")
		assert.ErrorIs(t, err, reason, "InvalidateWebsocketSnapshot should give the reason")
	})
	t.Run("REST snapshot", func(t *testing.T) {
		t.Parallel()
		d := NewDepth(id)
		require.NoError(t, d.LoadSnapshot(&Book{Bids: Levels{{Price: 1, Amount: 1}}, LastUpdated: time.Now(), RestSnapshot: true}), "LoadSnapshot must not error")
		d.InvalidateWebsocketSnapshot(reason)
		assert.True(t, d.IsValid(), "InvalidateWebsocketSnapshot should leave a REST snapshot valid")
	})
	t.Run("already invalid", func(t *testing.T) {
		t.Parallel()
		d := NewDepth(id)
		require.NoError(t, d.LoadSnapshot(&Book{Bids: Levels{{Price: 1, Amount: 1}}, LastUpdated: time.Now()}), "LoadSnapshot must not error")
		first := errors.New("first reason")
		_ = d.Invalidate(first)
		d.InvalidateWebsocketSnapshot(reason)
		_, err := d.Retrieve()
		assert.ErrorIs(t, err, first, "InvalidateWebsocketSnapshot should keep the reason an invalid book has")
		assert.NotErrorIs(t, err, reason, "InvalidateWebsocketSnapshot should not replace the reason an invalid book has")
	})
}

func TestInvalidate(t *testing.T) {
	t.Parallel()
	d := NewDepth(id)
	d.exchange = "testexchange"
	d.pair = currency.NewPair(currency.BTC, currency.WABI)
	d.asset = asset.Spot

	err := d.LoadSnapshot(&Book{Bids: Levels{{Price: 1337, Amount: 1}}, Asks: Levels{{Price: 1337, Amount: 10}}, LastUpdated: time.Now(), LastPushed: time.Now()})
	assert.NoError(t, err, "LoadSnapshot should not error")

	ob, err := d.Retrieve()
	assert.NoError(t, err, "Retrieve should not error")
	assert.NotNil(t, ob, "ob should not be nil")

	testReason := errors.New("random reason")

	err = d.Invalidate(testReason)
	assert.ErrorIs(t, err, ErrOrderbookInvalid, "Invalidate should error correctly")

	_, err = d.Retrieve()
	assert.ErrorIs(t, err, ErrOrderbookInvalid, "Retrieve should error correctly")
	assert.ErrorIs(t, err, testReason, "Invalidate should error correctly")

	d.validationError = nil

	ob, err = d.Retrieve()
	assert.NoError(t, err, "Retrieve should not error")

	assert.Empty(t, ob.Asks, "Orderbook Asks should be flushed")
	assert.Empty(t, ob.Bids, "Orderbook Bids should be flushed")
}

func TestAssignOptions(t *testing.T) {
	t.Parallel()
	d := Depth{}
	cp := currency.NewPair(currency.LINK, currency.BTC)
	tn := time.Now()
	d.AssignOptions(&Book{
		Exchange:          "test",
		Pair:              cp,
		Asset:             asset.Spot,
		LastUpdated:       tn,
		LastUpdateID:      1337,
		PriceDuplication:  true,
		IsFundingRate:     true,
		ValidateOrderbook: true,
		RestSnapshot:      true,
		IDAlignment:       true,
	})

	assert.Equal(t, "test", d.exchange, "exchange should be correct")
	assert.Equal(t, cp, d.pair, "pair should be correct")
	assert.Equal(t, asset.Spot, d.asset, "asset should be correct")
	assert.Equal(t, tn, d.lastUpdated, "lastUpdated should be correct")
	assert.EqualValues(t, 1337, d.lastUpdateID, "lastUpdatedID should be correct")
	assert.True(t, d.priceDuplication, "priceDuplication should be correct")
	assert.True(t, d.IsFundingRate(), "IsFundingRate should be correct")
	assert.True(t, d.ValidateOrderbook(), "ValidateOrderbook should be correct")
	assert.True(t, d.restSnapshot, "restSnapshot should be correct")
	assert.True(t, d.idAligned, "idAligned should be correct")
}

func TestSetOptions(t *testing.T) {
	t.Parallel()
	pair := currency.NewBTCUSD().Format(currency.PairFormat{Uppercase: true, Delimiter: currency.ForwardSlashDelimiter})
	for _, tc := range []struct {
		name string
		book Book
		exp  options
	}{
		{
			name: "identity, update and depth",
			book: Book{
				Exchange:     "test",
				Pair:         pair,
				Asset:        asset.Futures,
				LastUpdated:  time.Unix(4, 0),
				LastPushed:   time.Unix(5, 0),
				InsertedAt:   time.Unix(6, 0),
				LastUpdateID: 1337,
				MaxDepth:     25,
			},
			exp: options{
				exchange:     "test",
				pair:         pair,
				asset:        asset.Futures,
				lastUpdated:  time.Unix(4, 0),
				lastUpdateID: 1337,
				maxDepth:     25,
			},
		},
		// Each flag is set alone, so that none can come from another's field
		{name: "price duplication", book: Book{PriceDuplication: true}, exp: options{priceDuplication: true}},
		{name: "funding rate", book: Book{IsFundingRate: true}, exp: options{isFundingRate: true}},
		{name: "validation", book: Book{ValidateOrderbook: true}, exp: options{validateOrderbook: true}},
		{name: "REST snapshot", book: Book{RestSnapshot: true}, exp: options{restSnapshot: true}},
		{name: "ID alignment", book: Book{IDAlignment: true}, exp: options{idAligned: true}},
		{name: "checksum strings", book: Book{ChecksumStringRequired: true}, exp: options{checksumStringRequired: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := NewDepth(id)
			d.options = options{
				exchange:               "previous",
				pair:                   currency.NewBTCUSDT(),
				asset:                  asset.Spot,
				lastUpdated:            time.Unix(1, 0),
				lastPushed:             time.Unix(2, 0),
				insertedAt:             time.Unix(3, 0),
				lastUpdateID:           1,
				priceDuplication:       true,
				isFundingRate:          true,
				validateOrderbook:      true,
				restSnapshot:           true,
				idAligned:              true,
				checksumStringRequired: true,
				maxDepth:               10,
			}
			d.m.Lock()
			d.setOptions(&tc.book)
			d.m.Unlock()
			assert.Equal(t, tc.exp, d.options, "setOptions should replace every option, clearing those the book leaves unset")
		})
	}
}

func TestGetName(t *testing.T) {
	t.Parallel()
	d := Depth{
		exchange: "test",
	}
	assert.Equal(t, "test", d.GetName(), "GetName should return correct value")
}

func TestIsRestSnapshot(t *testing.T) {
	t.Parallel()
	d := Depth{
		restSnapshot: true,
	}
	err := d.Invalidate(nil)
	assert.ErrorIs(t, err, ErrOrderbookInvalid, "Invalidate should error correctly")
	_, err = d.IsRESTSnapshot()
	assert.ErrorIs(t, err, ErrOrderbookInvalid, "IsRESTSnapshot should error correctly")

	d.validationError = nil
	b, err := d.IsRESTSnapshot()
	assert.NoError(t, err, "IsRESTSnapshot should not error")
	assert.True(t, b, "IsRESTSnapshot should return correct value")
}

func TestLastUpdateID(t *testing.T) {
	t.Parallel()
	d := Depth{}
	err := d.Invalidate(nil)
	assert.ErrorIs(t, err, ErrOrderbookInvalid, "Invalidate should error correctly")

	_, err = d.LastUpdateID()
	assert.ErrorIs(t, err, ErrOrderbookInvalid, "LastUpdateID should error correctly")

	d.validationError = nil
	d.lastUpdateID = 1337
	id, err := d.LastUpdateID()
	assert.NoError(t, err, "LastUpdateID should not error")

	assert.EqualValues(t, 1337, id, "LastUpdateID should return correct value")
}

func TestIsFundingRate(t *testing.T) {
	t.Parallel()
	d := Depth{
		isFundingRate: true,
	}
	assert.True(t, d.IsFundingRate(), "IsFundingRate should return true")
}

func TestPublish(t *testing.T) {
	t.Parallel()
	d := Depth{}
	err := d.Invalidate(nil)
	assert.ErrorIs(t, err, ErrOrderbookInvalid, "Invalidate should error correctly")
	d.Publish()
	d.validationError = nil
	d.Publish()
}

func TestIsValid(t *testing.T) {
	t.Parallel()
	d := Depth{}
	assert.True(t, d.IsValid(), "IsValid should return correct value")
	err := d.Invalidate(nil)
	assert.ErrorIs(t, err, ErrOrderbookInvalid, "Invalidate should error correctly")
	assert.False(t, d.IsValid(), "IsValid should return correct value after Invalidate")
}

func TestGetMidPrice(t *testing.T) {
	t.Parallel()
	_, err := getInvalidDepth().GetMidPrice()
	assert.ErrorIs(t, err, ErrOrderbookInvalid, "GetMidPrice should error correctly")

	depth := NewDepth(id)
	_, err = depth.GetMidPrice()
	assert.ErrorIs(t, err, errNoLiquidity, "GetMidPrice should error correctly")

	err = depth.LoadSnapshot(&Book{Bids: bid, Asks: ask, LastUpdated: time.Now(), LastPushed: time.Now(), RestSnapshot: true})
	assert.NoError(t, err, "LoadSnapshot should not error")

	mid, err := depth.GetMidPrice()
	assert.NoError(t, err, "GetMidPrice should not error")
	assert.Equal(t, 1336.5, mid, "Mid price should be correct")
}

func TestGetMidPriceNoLock(t *testing.T) {
	t.Parallel()
	depth := NewDepth(id)
	_, err := depth.getMidPriceNoLock()
	assert.ErrorIs(t, err, errNoLiquidity, "getMidPriceNoLock should error correctly")

	err = depth.LoadSnapshot(&Book{Bids: bid, LastUpdated: time.Now(), LastPushed: time.Now(), RestSnapshot: true})
	assert.NoError(t, err, "LoadSnapshot should not error")

	_, err = depth.getMidPriceNoLock()
	assert.ErrorIs(t, err, errNoLiquidity, "getMidPriceNoLock should error correctly")

	err = depth.LoadSnapshot(&Book{Bids: bid, Asks: ask, LastUpdated: time.Now(), LastPushed: time.Now(), RestSnapshot: true})
	assert.NoError(t, err, "LoadSnapshot should not error")

	mid, err := depth.getMidPriceNoLock()
	assert.NoError(t, err, "getMidPriceNoLock should not error")
	assert.Equal(t, 1336.5, mid, "Mid price should be correct")
}

func TestGetBestBid(t *testing.T) {
	t.Parallel()
	_, err := getInvalidDepth().GetBestBid()
	assert.ErrorIs(t, err, ErrOrderbookInvalid, "GetBestBid should error for an invalid depth")

	depth := NewDepth(id)
	_, err = depth.GetBestBid()
	assert.ErrorIs(t, err, errNoLiquidity, "GetBestBid should error correctly")

	err = depth.LoadSnapshot(&Book{Bids: bid, Asks: ask, LastUpdated: time.Now(), LastPushed: time.Now(), RestSnapshot: true})
	require.NoError(t, err, "LoadSnapshot must not error")

	price, err := depth.GetBestBid()
	assert.NoError(t, err, "GetBestBid should not error")
	assert.Equal(t, 1336.0, price, "GetBestBid should return the best bid price")
}

func TestGetBestAsk(t *testing.T) {
	t.Parallel()
	_, err := getInvalidDepth().GetBestAsk()
	assert.ErrorIs(t, err, ErrOrderbookInvalid, "GetBestAsk should error for an invalid depth")

	depth := NewDepth(id)
	_, err = depth.GetBestAsk()
	assert.ErrorIs(t, err, errNoLiquidity, "GetBestAsk should error correctly")

	err = depth.LoadSnapshot(&Book{Bids: bid, Asks: ask, LastUpdated: time.Now(), LastPushed: time.Now(), RestSnapshot: true})
	require.NoError(t, err, "LoadSnapshot must not error")

	price, err := depth.GetBestAsk()
	assert.NoError(t, err, "GetBestAsk should not error")
	assert.Equal(t, 1337.0, price, "GetBestAsk should return the best ask price")
}

func TestGetSpreadAmount(t *testing.T) {
	t.Parallel()
	_, err := getInvalidDepth().GetSpreadAmount()
	assert.ErrorIs(t, err, ErrOrderbookInvalid, "GetSpreadAmount should error correctly")

	depth := NewDepth(id)

	_, err = depth.GetSpreadAmount()
	assert.ErrorIs(t, err, errNoLiquidity, "GetSpreadAmount should error correctly")

	err = depth.LoadSnapshot(&Book{Asks: ask, LastUpdated: time.Now(), LastPushed: time.Now(), RestSnapshot: true})
	assert.NoError(t, err, "LoadSnapshot should not error")

	_, err = depth.GetSpreadAmount()
	assert.ErrorIs(t, err, errNoLiquidity, "GetSpreadAmount should error correctly")

	err = depth.LoadSnapshot(&Book{Bids: bid, Asks: ask, LastUpdated: time.Now(), LastPushed: time.Now(), RestSnapshot: true})
	assert.NoError(t, err, "LoadSnapshot should not error")

	spread, err := depth.GetSpreadAmount()
	assert.NoError(t, err, "GetSpreadAmount should not error")
	assert.Equal(t, 1.0, spread, "spread should be correct")
}

func TestGetSpreadPercentage(t *testing.T) {
	t.Parallel()
	_, err := getInvalidDepth().GetSpreadPercentage()
	assert.ErrorIs(t, err, ErrOrderbookInvalid, "GetSpreadPercentage should error correctly")

	depth := NewDepth(id)

	_, err = depth.GetSpreadPercentage()
	assert.ErrorIs(t, err, errNoLiquidity, "GetSpreadPercentage should error correctly")

	err = depth.LoadSnapshot(&Book{Asks: ask, LastUpdated: time.Now(), LastPushed: time.Now(), RestSnapshot: true})
	assert.NoError(t, err, "LoadSnapshot should not error")

	_, err = depth.GetSpreadPercentage()
	assert.ErrorIs(t, err, errNoLiquidity, "GetSpreadPercentage should error correctly")

	err = depth.LoadSnapshot(&Book{Bids: bid, Asks: ask, LastUpdated: time.Now(), LastPushed: time.Now(), RestSnapshot: true})
	assert.NoError(t, err, "LoadSnapshot should not error")

	spread, err := depth.GetSpreadPercentage()
	assert.NoError(t, err, "GetSpreadPercentage should not error")
	assert.Equal(t, 0.07479431563201197, spread, "spread should be correct")
}

func TestGetImbalance(t *testing.T) {
	t.Parallel()
	_, err := getInvalidDepth().GetImbalance()
	assert.ErrorIs(t, err, ErrOrderbookInvalid, "GetImbalance should error correctly")

	depth := NewDepth(id)

	_, err = depth.GetImbalance()
	assert.ErrorIs(t, err, errNoLiquidity, "GetImbalance should error correctly")

	err = depth.LoadSnapshot(&Book{Asks: ask, LastUpdated: time.Now(), LastPushed: time.Now(), RestSnapshot: true})
	assert.NoError(t, err, "LoadSnapshot should not error")

	_, err = depth.GetImbalance()
	assert.ErrorIs(t, err, errNoLiquidity, "GetImbalance should error correctly")

	err = depth.LoadSnapshot(&Book{Bids: bid, Asks: ask, LastUpdated: time.Now(), LastPushed: time.Now(), RestSnapshot: true})
	assert.NoError(t, err, "LoadSnapshot should not error")

	imbalance, err := depth.GetImbalance()
	assert.NoError(t, err, "GetImbalance should not error")
	assert.Zero(t, imbalance, "imbalance should be correct")
}

func TestGetLevels(t *testing.T) {
	t.Parallel()
	_, _, err := getInvalidDepth().GetLevels(0)
	assert.ErrorIs(t, err, ErrOrderbookInvalid, "GetLevels should error correctly")

	depth := NewDepth(id)

	_, _, err = depth.GetLevels(-1)
	assert.ErrorIs(t, err, errInvalidBookDepth, "GetLevels should error correctly")

	askL, bidL, err := depth.GetLevels(0)
	assert.NoError(t, err, "GetLevels should not error")
	assert.Empty(t, askL, "Ask level should be empty")
	assert.Empty(t, bidL, "Bid level should be empty")

	err = depth.LoadSnapshot(&Book{Bids: bid, Asks: ask, LastUpdated: time.Now(), LastPushed: time.Now(), RestSnapshot: true})
	assert.NoError(t, err, "LoadSnapshot should not error")

	askL, bidL, err = depth.GetLevels(0)
	assert.NoError(t, err, "GetLevels should not error")
	assert.Len(t, askL, 20, "asks should have correct number of Levels")
	assert.Len(t, bidL, 20, "bids should have correct number of Levels")

	askL, bidL, err = depth.GetLevels(5)
	assert.NoError(t, err, "GetLevels should not error")
	assert.Len(t, askL, 5, "asks should have correct number of Levels")
	assert.Len(t, bidL, 5, "bids should have correct number of Levels")
}

func getInvalidDepth() *Depth {
	depth := NewDepth(id)
	_ = depth.Invalidate(errors.New("invalid reasoning"))
	return depth
}

func TestMovementMethods(t *testing.T) {
	t.Parallel()

	callMethod := func(i any, name string, args []any) (*Movement, error) {
		m := reflect.ValueOf(i).MethodByName(name)
		valueArgs := make([]reflect.Value, len(args))
		for i, v := range args {
			valueArgs[i] = reflect.ValueOf(v)
		}
		r := m.Call(valueArgs)
		movement, ok := reflect.TypeAssert[*Movement](r[0])
		assert.True(t, ok, "Should return an Movement type")
		if err, ok := reflect.TypeAssert[error](r[1]); ok {
			return movement, err
		}
		return movement, nil
	}

	for _, tt := range movementTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			depth := NewDepth(id)
			methodName, _, _ := strings.Cut(tt.name, "_")

			_, err := callMethod(getInvalidDepth(), methodName, tt.tests[0].inputs)
			assert.ErrorIsf(t, err, ErrOrderbookInvalid, "should error correctly with an invalid orderbook")

			_, err = callMethod(depth, methodName, tt.tests[0].inputs)
			assert.ErrorIs(t, err, errNoLiquidity, "should error correctly with no liquidity")

			err = depth.LoadSnapshot(&Book{Bids: bid, Asks: ask, LastUpdated: time.Now(), LastPushed: time.Now(), RestSnapshot: true})
			assert.NoError(t, err, "LoadSnapshot should not error")

			for i, subT := range tt.tests {
				move, err := callMethod(depth, methodName, subT.inputs)
				assert.NoErrorf(t, err, "sub test %d should not error", i)
				meta := reflect.Indirect(reflect.ValueOf(move))
				metaExpect := reflect.Indirect(reflect.ValueOf(subT.expect))
				for j := range metaExpect.NumField() {
					field := meta.Field(j)
					expect := metaExpect.Field(j)
					if field.CanFloat() && !expect.IsZero() {
						assert.InDeltaf(t, field.Float(), expect.Float(), accuracy10dp, "sub test %d movement %s should be correct", i, meta.Type().Field(j).Name)
					}
				}
				assert.Equalf(t, subT.expect.FullBookSideConsumed, move.FullBookSideConsumed, "sub test %d movement FullBookSideConsumed should be correct", i)
			}
		})
	}
}

type movementTest struct {
	inputs []any
	expect Movement
}

var zero = accuracy10dp // Hack to allow testing of 0 values when we want without testing other fields we haven't specified

var movementTests = []struct {
	name  string
	tests []movementTest
}{
	{
		"HitTheBidsByImpactSlippage",
		[]movementTest{
			{[]any{0.7485029940119761, 1336.0}, Movement{Sold: 10}}, // First and second price from best bid - price level target 1326 (which should be kept)
			{[]any{1.4221556886227544, 1336.0}, Movement{Sold: 19}}, // All the way up to the last price from best bid price
		},
	},
	{
		"HitTheBidsByImpactSlippageFromMid",
		[]movementTest{
			{[]any{0.7485029940119761}, Movement{Sold: 10.0}}, // First and second price from mid - price level target 1326 (which should be kept)
			{[]any{1.4221556886227544}, Movement{Sold: 19.0}}, // All the way up to the last price from best bid price
		},
	},
	{
		"HitTheBidsByNominalSlippageFromMid",
		[]movementTest{
			{[]any{0.03741114852226}, Movement{Sold: 1.0}},  // First price from mid point
			{[]any{0.74822297044519}, Movement{Sold: 20.0}}, // All the way up to the last price from mid price
		},
	},
	{
		"HitTheBidsByNominalSlippageFromBest",
		[]movementTest{
			{[]any{0.037425149700599}, Movement{Sold: 2.0}},                             // First and second price from best bid
			{[]any{0.71107784431138}, Movement{Sold: 20.0, FullBookSideConsumed: true}}, // All the way up to the last price from best bid price
		},
	},
	{
		"LiftTheAsksByNominalSlippage",
		[]movementTest{
			{[]any{0.037397157816006, 1337.0}, Movement{Sold: 2675.0}}, // First and second price
			{[]any{0.71054599850411, 1337.0}, Movement{Sold: 26930.0}}, // All the way up to the last price
		},
	},
	{
		"LiftTheAsksByNominalSlippageFromMid",
		[]movementTest{
			{[]any{0.074822297044519}, Movement{Sold: 2675.0}}, // First price from mid point
			{[]any{0.74822297044519}, Movement{Sold: 26930.0}}, // All the way up to the last price from mid price
		},
	},
	{
		"LiftTheAsksByNominalSlippageFromBest",
		[]movementTest{
			{[]any{0.037397157816006}, Movement{Sold: 2675.0}}, // First and second price from best bid
			{[]any{0.71054599850411}, Movement{Sold: 26930.0}}, // All the way up to the last price from best bid price
		},
	},
	{
		"HitTheBidsByImpactSlippageFromBest",
		[]movementTest{
			{[]any{0.7485029940119761}, Movement{Sold: 10.0}}, // First and second price from mid - price level target 1326 (which should be kept)
			{[]any{1.4221556886227544}, Movement{Sold: 19.0}}, // All the way up to the last price from best bid price
		},
	},
	{
		"LiftTheAsksByImpactSlippage",
		[]movementTest{
			{[]any{0.7479431563201197, 1337.0}, Movement{Sold: 13415.0}}, // First and second price from best bid - price level target 1326 (which should be kept)
			{[]any{1.4210919970082274, 1337.0}, Movement{Sold: 25574.0}}, // All the way up to the last price from best bid price
		},
	},
	{
		"LiftTheAsksByImpactSlippageFromMid",
		[]movementTest{
			{[]any{0.7485029940119761}, Movement{Sold: 13415.0}}, // First and second price from mid - price level target 1326 (which should be kept)
			{[]any{1.4221556886227544}, Movement{Sold: 25574.0}}, // All the way up to the last price from best bid price
		},
	},
	{
		"LiftTheAsksByImpactSlippageFromBest",
		[]movementTest{
			{[]any{0.7479431563201197}, Movement{Sold: 13415.0}}, // First and second price from mid - price level target 1326 (which should be kept)
			// All the way up to the last price from best bid price
			// This goes to price 1356, it will not count that Levels' volume as it is needed to sustain the slippage.
			{[]any{1.4210919970082274}, Movement{Sold: 25574.0}},
		},
	},
	{
		"HitTheBidsByNominalSlippage",
		[]movementTest{
			{[]any{0.0, 1336.0}, Movement{Sold: 1.0, NominalPercentage: 0.0, StartPrice: 1336.0, EndPrice: 1336.0}},                                                          // 1st
			{[]any{0.037425149700598806, 1336.0}, Movement{Sold: 2.0, NominalPercentage: 0.037425149700598806, StartPrice: 1336.0, EndPrice: 1335.0}},                        // 2nd
			{[]any{0.02495009980039353, 1336.0}, Movement{Sold: 1.5, NominalPercentage: 0.02495009980039353, StartPrice: 1336.0, EndPrice: 1335.0}},                          // 1.5ish
			{[]any{0.7110778443113772, 1336.0}, Movement{Sold: 20, NominalPercentage: 0.7110778443113772, StartPrice: 1336.0, EndPrice: 1317.0, FullBookSideConsumed: true}}, // All
		},
	},
	{
		"HitTheBids",
		[]movementTest{
			{[]any{20.1, 1336.0, false}, Movement{Sold: 20.0, FullBookSideConsumed: true}},
			{[]any{1.0, 1336.0, false}, Movement{ImpactPercentage: 0.07485029940119761, NominalPercentage: zero, SlippageCost: zero}},
			{[]any{19.5, 1336.0, false}, Movement{NominalPercentage: 0.692845079072617, ImpactPercentage: 1.4221556886227544, SlippageCost: 180.5}},
			{[]any{20.0, 1336.0, false}, Movement{NominalPercentage: 0.7110778443113772, ImpactPercentage: FullLiquidityExhaustedPercentage, SlippageCost: 190.0, FullBookSideConsumed: true}},
		},
	},
	{
		"HitTheBids_QuotationRequired",
		[]movementTest{
			{[]any{26531.0, 1336.0, true}, Movement{Sold: 20.0, FullBookSideConsumed: true}},
			{[]any{1336.0, 1336.0, true}, Movement{ImpactPercentage: 0.07485029940119761, NominalPercentage: zero, SlippageCost: zero}},
			{[]any{25871.5, 1336.0, true}, Movement{NominalPercentage: 0.692845079072617, ImpactPercentage: 1.4221556886227544, SlippageCost: 180.5}},
			{[]any{26530.0, 1336.0, true}, Movement{NominalPercentage: 0.7110778443113772, ImpactPercentage: FullLiquidityExhaustedPercentage, SlippageCost: 190.0, FullBookSideConsumed: true}},
		},
	},
	{
		"HitTheBidsFromMid",
		[]movementTest{
			{[]any{20.1, false}, Movement{Sold: 20.0, FullBookSideConsumed: true}},
			{[]any{1.0, false}, Movement{ImpactPercentage: 0.11223344556677892, NominalPercentage: 0.03741114852225963, SlippageCost: zero}}, // mid price 1336.5 -> 1335
			{[]any{19.5, false}, Movement{NominalPercentage: 0.7299970262933156, ImpactPercentage: 1.4590347923681257, SlippageCost: 180.5}},
			{[]any{20.0, false}, Movement{NominalPercentage: 0.7482229704451926, ImpactPercentage: FullLiquidityExhaustedPercentage, SlippageCost: 190.0, FullBookSideConsumed: true}},
		},
	},
	{
		"HitTheBidsFromMid_QuotationRequired",
		[]movementTest{
			{[]any{26531.0, true}, Movement{Sold: 20.0, FullBookSideConsumed: true}},
			{[]any{1336.0, true}, Movement{ImpactPercentage: 0.11223344556677892, NominalPercentage: 0.03741114852225963, SlippageCost: zero}}, // mid price 1336.5 -> 1335
			{[]any{25871.5, true}, Movement{NominalPercentage: 0.7299970262933156, ImpactPercentage: 1.4590347923681257, SlippageCost: 180.5}},
			{[]any{26530.0, true}, Movement{NominalPercentage: 0.7482229704451926, ImpactPercentage: FullLiquidityExhaustedPercentage, SlippageCost: 190.0, FullBookSideConsumed: true}},
		},
	},
	{
		"HitTheBidsFromBest",
		[]movementTest{
			{[]any{20.1, false}, Movement{Sold: 20.0, FullBookSideConsumed: true}},
			{[]any{1.0, false}, Movement{ImpactPercentage: 0.07485029940119761, NominalPercentage: zero, SlippageCost: zero}},
			{[]any{19.5, false}, Movement{NominalPercentage: 0.692845079072617, ImpactPercentage: 1.4221556886227544, SlippageCost: 180.5}},
			{[]any{20.0, false}, Movement{NominalPercentage: 0.7110778443113772, ImpactPercentage: FullLiquidityExhaustedPercentage, SlippageCost: 190.0, FullBookSideConsumed: true}},
		},
	},
	{
		"HitTheBidsFromBest_QuotationRequired",
		[]movementTest{
			{[]any{26531.0, true}, Movement{Sold: 20.0, FullBookSideConsumed: true}},
			{[]any{1336.0, true}, Movement{ImpactPercentage: 0.07485029940119761, NominalPercentage: zero, SlippageCost: zero}},
			{[]any{25871.5, true}, Movement{NominalPercentage: 0.692845079072617, ImpactPercentage: 1.4221556886227544, SlippageCost: 180.5}},
			{[]any{26530.0, true}, Movement{NominalPercentage: 0.7110778443113772, ImpactPercentage: FullLiquidityExhaustedPercentage, SlippageCost: 190.0, FullBookSideConsumed: true}},
		},
	},
	{
		"LiftTheAsks",
		[]movementTest{
			{[]any{26931.0, 1337.0, false}, Movement{Sold: 26930.0, FullBookSideConsumed: true}},
			{[]any{1337.0, 1337.0, false}, Movement{ImpactPercentage: 0.07479431563201197, NominalPercentage: zero, SlippageCost: zero}},
			{[]any{26900.0, 1337.0, false}, Movement{NominalPercentage: 0.7097591258590459, ImpactPercentage: 1.4210919970082274, SlippageCost: 189.57964601770072}},
			{[]any{26930.0, 1336.0, false}, Movement{NominalPercentage: 0.7859281437125748, ImpactPercentage: FullLiquidityExhaustedPercentage, SlippageCost: 190.0, FullBookSideConsumed: true}},
		},
	},
	{
		"LiftTheAsks_BaseRequired",
		[]movementTest{
			{[]any{21.0, 1337.0, true}, Movement{Sold: 26930.0, FullBookSideConsumed: true}},
			{[]any{1.0, 1337.0, true}, Movement{ImpactPercentage: 0.07479431563201197, NominalPercentage: zero, SlippageCost: zero}},
			{[]any{19.97787610619469, 1337.0, true}, Movement{NominalPercentage: 0.7097591258590459, ImpactPercentage: 1.4210919970082274, SlippageCost: 189.57964601770072}},
			{[]any{20.0, 1336.0, true}, Movement{NominalPercentage: 0.7859281437125748, ImpactPercentage: FullLiquidityExhaustedPercentage, SlippageCost: 190.0, FullBookSideConsumed: true}},
		},
	},
	{
		"LiftTheAsksFromMid",
		[]movementTest{
			{[]any{26931.0, false}, Movement{Sold: 26930.0, FullBookSideConsumed: true}},
			{[]any{1337.0, false}, Movement{NominalPercentage: 0.03741114852225963, ImpactPercentage: 0.11223344556677892, SlippageCost: zero}},
			{[]any{26900.0, false}, Movement{NominalPercentage: 0.747435803422031, ImpactPercentage: 1.4590347923681257, SlippageCost: 189.57964601770072}},
			{[]any{26930.0, false}, Movement{NominalPercentage: 0.7482229704451926, ImpactPercentage: FullLiquidityExhaustedPercentage, SlippageCost: 190.0, FullBookSideConsumed: true}},
		},
	},
	{
		"LiftTheAsksFromMid_BaseRequired",
		[]movementTest{
			{[]any{21.0, true}, Movement{Sold: 26930.0, FullBookSideConsumed: true}},
			{[]any{1.0, true}, Movement{NominalPercentage: 0.03741114852225963, ImpactPercentage: 0.11223344556677892, SlippageCost: zero}},
			{[]any{19.97787610619469, true}, Movement{NominalPercentage: 0.7474358034220139, ImpactPercentage: 1.4590347923681257, SlippageCost: 189.5796460176971}},
			{[]any{20.0, true}, Movement{NominalPercentage: 0.7482229704451926, ImpactPercentage: FullLiquidityExhaustedPercentage, SlippageCost: 190.0, FullBookSideConsumed: true}},
		},
	},
	{
		"LiftTheAsksFromBest",
		[]movementTest{
			{[]any{26931.0, false}, Movement{Sold: 26930.0, FullBookSideConsumed: true}},
			{[]any{1337.0, false}, Movement{NominalPercentage: zero, ImpactPercentage: 0.07479431563201197, SlippageCost: zero}},
			{[]any{26900.0, false}, Movement{NominalPercentage: 0.7097591258590459, ImpactPercentage: 1.4210919970082274, SlippageCost: 189.579646017701}},
			{[]any{26930.0, false}, Movement{NominalPercentage: 0.7105459985041137, ImpactPercentage: FullLiquidityExhaustedPercentage, SlippageCost: 190.0, FullBookSideConsumed: true}},
		},
	},
	{
		"LiftTheAsksFromBest_BaseRequired",
		[]movementTest{
			{[]any{21.0, true}, Movement{Sold: 26930.0, FullBookSideConsumed: true}},
			{[]any{1.0, true}, Movement{NominalPercentage: zero, ImpactPercentage: 0.07479431563201197, SlippageCost: zero}},
			{[]any{19.97787610619469, true}, Movement{NominalPercentage: 0.7097591258590459, ImpactPercentage: 1.4210919970082274, SlippageCost: 189.579646017701}},
			{[]any{20.0, true}, Movement{NominalPercentage: 0.7105459985041137, ImpactPercentage: FullLiquidityExhaustedPercentage, SlippageCost: 190.0, FullBookSideConsumed: true}},
		},
	},
}

func TestPair(t *testing.T) {
	t.Parallel()
	depth := NewDepth(id)
	require.Empty(t, depth.Pair())
	depth.pair = currency.NewPair(currency.BTC, currency.WABI)
	require.Equal(t, depth.pair, depth.Pair())
}

func TestAsset(t *testing.T) {
	t.Parallel()
	depth := NewDepth(id)
	require.Empty(t, depth.Asset())
	depth.asset = asset.Spot
	require.Equal(t, depth.asset, depth.Asset())
}

func TestExchange(t *testing.T) {
	t.Parallel()
	depth := NewDepth(id)
	require.Empty(t, depth.Exchange())
	depth.exchange = "test"
	require.Equal(t, depth.exchange, depth.Exchange())
}

func TestKey(t *testing.T) {
	t.Parallel()
	depth := NewDepth(id)
	require.Empty(t, depth.Key())
	depth.exchange = "test"
	depth.pair = currency.NewPair(currency.BTC, currency.WABI)
	depth.asset = asset.Spot
	require.Equal(t,
		key.NewExchangeAssetPair(depth.exchange, depth.asset, depth.pair),
		depth.Key())
}
