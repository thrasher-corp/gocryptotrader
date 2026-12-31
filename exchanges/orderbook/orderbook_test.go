package orderbook

import (
	"errors"
	"fmt"
	"log"
	"math"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/dispatch"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestMain(m *testing.M) {
	err := dispatch.Start(dispatch.DefaultMaxWorkers, dispatch.DefaultJobsLimit*10)
	if err != nil {
		log.Fatal(err)
	}
	os.Exit(m.Run())
}

func TestSubscribeToExchangeOrderbooks(t *testing.T) {
	t.Parallel()
	_, err := SubscribeToExchangeOrderbooks("")
	assert.ErrorIs(t, err, ErrOrderbookNotFound)

	p := currency.NewBTCUSD()

	b := Book{
		Pair:     p,
		Asset:    asset.Spot,
		Exchange: "SubscribeToExchangeOrderbooks",
		Bids:     []Level{{Price: 100, Amount: 1}, {Price: 99, Amount: 1}},
	}

	require.NoError(t, b.Process(), "process must not error")

	_, err = SubscribeToExchangeOrderbooks("SubscribeToExchangeOrderbooks")
	assert.NoError(t, err, "SubscribeToExchangeOrderbooks should not error")
}

func TestValidate(t *testing.T) {
	t.Parallel()
	b := Book{
		Exchange:          "TestExchange",
		Asset:             asset.Spot,
		Pair:              currency.NewBTCUSD(),
		ValidateOrderbook: true,
	}

	require.NoError(t, b.Validate())

	b.Asks = []Level{{ID: 1337, Price: 99, Amount: 1}, {ID: 1337, Price: 100, Amount: 1}}
	err := b.Validate()
	require.ErrorIs(t, err, errIDDuplication)

	b.Asks = []Level{{Price: 100, Amount: 1}, {Price: 100, Amount: 1}}
	err = b.Validate()
	require.ErrorIs(t, err, errDuplication)

	b.Asks = []Level{{Price: 100, Amount: 1}, {Price: 99, Amount: 1}}
	b.IsFundingRate = true
	err = b.Validate()
	require.ErrorIs(t, err, errPeriodUnset)

	b.IsFundingRate = false

	err = b.Validate()
	require.ErrorIs(t, err, errPriceOutOfOrder)

	b.Asks = []Level{{Price: 100, Amount: 1}, {Price: 100, Amount: 0}}
	err = b.Validate()
	require.ErrorIs(t, err, errAmountInvalid)

	b.Asks = []Level{{Price: 100, Amount: 1}, {Price: 0, Amount: 100}}
	err = b.Validate()
	require.ErrorIs(t, err, ErrPriceZero)

	b.Bids = []Level{{ID: 1337, Price: 100, Amount: 1}, {ID: 1337, Price: 99, Amount: 1}}
	err = b.Validate()
	require.ErrorIs(t, err, errIDDuplication)

	b.Bids = []Level{{Price: 100, Amount: 1}, {Price: 100, Amount: 1}}
	err = b.Validate()
	require.ErrorIs(t, err, errDuplication)

	b.Bids = []Level{{Price: 99, Amount: 1}, {Price: 100, Amount: 1}}
	b.IsFundingRate = true
	err = b.Validate()
	require.ErrorIs(t, err, errPeriodUnset)

	b.IsFundingRate = false

	err = b.Validate()
	require.ErrorIs(t, err, errPriceOutOfOrder)

	b.Bids = []Level{{Price: 100, Amount: 1}, {Price: 100, Amount: 0}}
	err = b.Validate()
	require.ErrorIs(t, err, errAmountInvalid)

	b.Bids = []Level{{Price: 100, Amount: 1}, {Price: 0, Amount: 100}}
	err = b.Validate()
	require.ErrorIs(t, err, ErrPriceZero)

	t.Run("validate", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name       string
			bids, asks Levels
			err        error
			errText    string
		}{
			{name: "valid", bids: Levels{{Price: 2, Amount: 1}, {Price: 1, Amount: 1}}, asks: Levels{{Price: 3, Amount: 1}, {Price: 4, Amount: 1}}},
			{name: "empty sides"},
			{name: "bids out of order", bids: Levels{{Price: 1, Amount: 1}, {Price: 2, Amount: 1}}, asks: Levels{{Price: 3, Amount: 1}}, err: errPriceOutOfOrder, errText: "for Bids"},
			{name: "asks out of order", bids: Levels{{Price: 2, Amount: 1}}, asks: Levels{{Price: 4, Amount: 1}, {Price: 3, Amount: 1}}, err: errPriceOutOfOrder, errText: "for Asks"},
			{name: "NaN bid price", bids: Levels{{Price: 2, Amount: 1}, {Price: math.NaN(), Amount: 1}}, asks: Levels{{Price: 3, Amount: 1}}, err: errPriceNaN, errText: "for Bids"},
			{name: "NaN ask price", bids: Levels{{Price: 2, Amount: 1}}, asks: Levels{{Price: 3, Amount: 1}, {Price: math.NaN(), Amount: 1}}, err: errPriceNaN, errText: "for Asks"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				err := validate(&Book{Exchange: "test", Pair: currency.NewBTCUSD(), Asset: asset.Spot, Bids: tc.bids, Asks: tc.asks})
				if tc.err == nil {
					assert.NoError(t, err, "validate should accept a valid book")
					return
				}
				assert.ErrorIs(t, err, tc.err, "validate should return the side's error")
				assert.ErrorContains(t, err, tc.errText, "validate should name the side that failed")
			})
		}
	})

	t.Run("NaN price hiding a misordered level", func(t *testing.T) {
		t.Parallel()
		asks := make(Levels, 30)
		for i := range asks {
			asks[i] = Level{Price: float64(i + 1), Amount: 1}
		}
		asks = slices.Insert(asks, 8, Level{Price: 100, Amount: 1}, Level{Price: math.NaN(), Amount: 1})
		bids := slices.Clone(asks)
		for i := range bids {
			bids[i].Price = 200 - bids[i].Price
		}
		for _, tc := range []struct {
			name       string
			bids, asks Levels
			errText    string
		}{
			{name: "asks", bids: Levels{{Price: 0.5, Amount: 1}}, asks: asks, errText: "for Asks"},
			{name: "bids", bids: bids, asks: Levels{{Price: 200, Amount: 1}}, errText: "for Bids"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				b := Book{Exchange: "TestExchange", Asset: asset.Spot, Pair: currency.NewBTCUSD(), Bids: tc.bids, Asks: tc.asks, ValidateOrderbook: true}
				err := b.Validate()
				assert.ErrorIs(t, err, errPriceNaN, "Validate should refuse a NaN price")
				assert.ErrorContains(t, err, tc.errText, "Validate should name the side that failed")
			})
		}
	})
}

func TestTotalBidsAmount(t *testing.T) {
	t.Parallel()
	b := Book{Pair: currency.NewBTCUSD(), Bids: []Level{{Price: 100, Amount: 10}}, LastUpdated: time.Now()}
	ac, total := b.TotalBidsAmount()
	assert.Equal(t, 10.0, ac, "should return amount")
	assert.Equal(t, 1000.0, total, "should return total")
}

func TestTotalAsksAmount(t *testing.T) {
	t.Parallel()
	b := Book{Pair: currency.NewBTCUSD(), Asks: []Level{{Price: 100, Amount: 10}}}
	ac, total := b.TotalAsksAmount()
	assert.Equal(t, 10.0, ac, "should return correct amount")
	assert.Equal(t, 1000.0, total, "should return correct total")
}

func TestGetOrderbook(t *testing.T) {
	t.Parallel()

	pair := currency.NewBTCUSD()
	b := &Book{
		Pair:     pair,
		Asks:     []Level{{Price: 100, Amount: 10}},
		Bids:     []Level{{Price: 200, Amount: 10}},
		Exchange: "Exchange",
		Asset:    asset.Spot,
	}

	require.NoError(t, b.Process(), "Process must not error")

	result, err := Get("Exchange", pair, asset.Spot)
	require.NoError(t, err, "Get must not error")
	assert.True(t, result.Pair.Equal(pair))

	_, err = Get("nonexistent", pair, asset.Spot)
	assert.ErrorIs(t, err, ErrOrderbookNotFound)

	pair.Base = currency.NewCode("blah")
	_, err = Get("Exchange", pair, asset.Spot)
	assert.ErrorIs(t, err, ErrOrderbookNotFound)

	newCurrency := currency.NewPair(currency.BTC, currency.AUD)
	_, err = Get("Exchange", newCurrency, asset.Spot)
	assert.ErrorIs(t, err, ErrOrderbookNotFound)

	b.Pair = newCurrency
	require.NoError(t, b.Process(), "Process must not error")

	got, err := Get("Exchange", newCurrency, asset.Spot)
	require.NoError(t, err, "Get must not error")
	assert.True(t, got.Pair.Equal(newCurrency))
}

func TestGetDepth(t *testing.T) {
	t.Parallel()

	pair := currency.NewBTCUSD()
	b := &Book{
		Pair:     pair,
		Asks:     []Level{{Price: 100, Amount: 10}},
		Bids:     []Level{{Price: 200, Amount: 10}},
		Exchange: "Exchange",
		Asset:    asset.Spot,
	}

	require.NoError(t, b.Process(), "Process must not error")

	result, err := GetDepth("Exchange", pair, asset.Spot)
	require.NoError(t, err, "GetDepth must not error")
	assert.True(t, result.pair.Equal(pair))

	_, err = GetDepth("nonexistent", pair, asset.Spot)
	assert.ErrorIs(t, err, ErrOrderbookNotFound)

	pair.Base = currency.NewCode("blah")
	_, err = GetDepth("Exchange", pair, asset.Spot)
	assert.ErrorIs(t, err, ErrOrderbookNotFound)

	newCurrency := currency.NewPair(currency.BTC, currency.DOGE)
	_, err = GetDepth("Exchange", newCurrency, asset.Futures)
	assert.ErrorIs(t, err, ErrOrderbookNotFound)

	b.Pair = newCurrency
	require.NoError(t, b.Process(), "Process must not error")

	_, err = GetDepth("Exchange", newCurrency, asset.Empty)
	assert.ErrorIs(t, err, ErrOrderbookNotFound)
}

func TestBookGetDepth(t *testing.T) {
	t.Parallel()

	pair := currency.NewPair(currency.BTC, currency.UST)
	b := &Book{
		Pair:     pair,
		Asks:     []Level{{Price: 100, Amount: 10}},
		Bids:     []Level{{Price: 200, Amount: 10}},
		Exchange: "Exchange",
		Asset:    asset.Spot,
	}

	_, err := b.GetDepth()
	assert.ErrorIs(t, err, ErrOrderbookNotFound)

	require.NoError(t, b.Process(), "Process must not error")

	result, err := b.GetDepth()
	require.NoError(t, err, "GetDepth must not error")
	assert.True(t, result.pair.Equal(pair))
}

func TestStoreUpdate(t *testing.T) {
	t.Parallel()
	websocketBook := func(t *testing.T, name string, p currency.Pair) {
		t.Helper()
		d, err := DeployDepth(name, p, asset.Spot)
		require.NoError(t, err, "DeployDepth must not error")
		d.AssignOptions(&Book{Exchange: name, Pair: p, Asset: asset.Spot})
		require.NoError(t, d.LoadSnapshot(&Book{Bids: Levels{{Price: 1, Amount: 1}}, Asks: Levels{{Price: 4, Amount: 1}}, LastUpdated: time.Now(), LastUpdateID: 7}), "LoadSnapshot must load the websocket book")
	}
	for _, tc := range []struct {
		name    string
		prepare func(*testing.T, string, currency.Pair)
		defers  bool
		loaded  bool
	}{
		{name: "no book yet", defers: true, loaded: true},
		{name: "websocket book", prepare: websocketBook, defers: true},
		{name: "invalidated websocket book", prepare: func(t *testing.T, name string, p currency.Pair) {
			t.Helper()
			websocketBook(t, name, p)
			d, err := GetDepth(name, p, asset.Spot)
			require.NoError(t, err, "GetDepth must not error")
			_ = d.Invalidate(errors.New("test"))
		}, defers: true, loaded: true},
		{name: "REST snapshot", prepare: func(t *testing.T, name string, p currency.Pair) {
			t.Helper()
			require.NoError(t, (&Book{Exchange: name, Pair: p, Asset: asset.Spot, Bids: Levels{{Price: 3, Amount: 1}}, LastUpdated: time.Now()}).Process(), "Process must store the REST snapshot")
		}, defers: true, loaded: true},
		{name: "websocket book without deferring", prepare: websocketBook, loaded: true},
		{name: "websocket book not updated within the window", prepare: func(t *testing.T, name string, p currency.Pair) {
			t.Helper()
			websocketBook(t, name, p)
			d, err := GetDepth(name, p, asset.Spot)
			require.NoError(t, err, "GetDepth must not error")
			d.m.Lock()
			d.insertedAt = time.Now().Add(-2 * time.Minute)
			d.m.Unlock()
		}, defers: true, loaded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			name, p := t.Name(), currency.NewBTCUSDT()
			if tc.prepare != nil {
				tc.prepare(t, name, p)
			}
			rest := &Book{Exchange: name, Pair: p, Asset: asset.Spot, Bids: Levels{{Price: 2, Amount: 1}}, Asks: Levels{{Price: 5, Amount: 1}}, LastUpdated: time.Now()}
			if tc.defers {
				rest.DeferToWebsocketWithin = time.Minute
			}
			require.NoError(t, s.Update(rest), "Update must not error")
			assert.True(t, rest.RestSnapshot, "Update should mark the snapshot as REST's")
			got, err := Get(name, p, asset.Spot)
			require.NoError(t, err, "Get must return the stored book")
			if tc.loaded {
				assert.Equal(t, rest.Bids, got.Bids, "Update should store the REST snapshot")
				assert.True(t, got.RestSnapshot, "Update should store the snapshot as REST's")
				return
			}
			assert.Equal(t, Levels{{Price: 1, Amount: 1}}, got.Bids, "Update should leave the websocket book in place")
			assert.False(t, got.RestSnapshot, "Update should leave the websocket book marked as the websocket's")
			assert.Equal(t, int64(7), got.LastUpdateID, "Update should leave the websocket book's last update")
		})
	}
}

func TestStoreTrack(t *testing.T) {
	t.Parallel()
	b := &Book{Exchange: t.Name(), Pair: currency.NewBTCUSDT(), Asset: asset.Spot}
	first, err := s.track(b)
	require.NoError(t, err, "track must not error")
	again, err := s.track(b)
	require.NoError(t, err, "track must not error for a book tracked already")
	assert.Same(t, first.Depth, again.Depth, "track should return the depth the store holds for a book tracked already")
	assert.Equal(t, first.RouterID, again.RouterID, "track should return the router the store holds for a book tracked already")
	stored, err := GetDepth(b.Exchange, b.Pair, b.Asset)
	require.NoError(t, err, "GetDepth must not error")
	assert.Same(t, first.Depth, stored, "track should leave the store holding the first depth")
}

func TestDeployDepth(t *testing.T) {
	pair := currency.NewBTCUSD()
	_, err := DeployDepth("", pair, asset.Spot)
	require.ErrorIs(t, err, common.ErrExchangeNameNotSet)
	_, err = DeployDepth("test", currency.EMPTYPAIR, asset.Spot)
	require.ErrorIs(t, err, errPairNotSet)
	_, err = DeployDepth("test", pair, asset.Empty)
	require.ErrorIs(t, err, errAssetTypeNotSet)
	d, err := DeployDepth("test", pair, asset.Spot)
	require.NoError(t, err)
	require.NotNil(t, d)
	_, err = DeployDepth("test", pair, asset.Spot)
	require.NoError(t, err)
}

func TestProcessOrderbook(t *testing.T) {
	b := Book{
		Asks:     []Level{{Price: 100, Amount: 10}},
		Bids:     []Level{{Price: 200, Amount: 10}},
		Exchange: "ProcessOrderbook",
	}

	// test for empty pair
	err := b.Process()
	assert.ErrorIs(t, err, errPairNotSet)

	// test for empty asset type
	pair := currency.NewBTCUSD()
	b.Pair = pair
	err = b.Process()
	require.ErrorIs(t, err, errAssetTypeNotSet)

	// now process a valid orderbook
	b.Asset = asset.Spot
	require.NoError(t, b.Process(), "Process must not error")

	result, err := Get("ProcessOrderbook", currency.NewBTCUSD(), asset.Spot)
	require.NoError(t, err, "Get must not error")
	assert.True(t, result.Pair.Equal(pair))

	// now test for processing a pair with a different quote currency
	pair, err = currency.NewPairFromStrings("BTC", "GBP")
	require.NoError(t, err)

	b.Pair = pair
	require.NoError(t, b.Process(), "Process must not error")

	result, err = Get("ProcessOrderbook", pair, asset.Spot)
	require.NoError(t, err, "Get must not error")
	assert.True(t, result.Pair.Equal(pair))

	// now test for processing a pair which has a different base currency
	pair, err = currency.NewPairFromStrings("LTC", "GBP")
	require.NoError(t, err, "NewPairFromStrings must not error")

	b.Pair = pair
	require.NoError(t, b.Process(), "Process must not error")

	result, err = Get("ProcessOrderbook", pair, asset.Spot)
	require.NoError(t, err, "Get must not error")
	assert.True(t, result.Pair.Equal(pair))

	b.Asks = []Level{{Price: 200, Amount: 200}}
	b.Asset = asset.Spot
	require.NoError(t, b.Process(), "Process must not error")

	result, err = Get("ProcessOrderbook", pair, asset.Spot)
	require.NoError(t, err, "Get must not error")

	ac, total := result.TotalAsksAmount()
	assert.Equal(t, 200.0, ac, "TotalAsksAmount should return 200")
	assert.Equal(t, 40000.0, total, "TotalAsksAmount should return 40000")

	b.Bids = []Level{{Price: 420, Amount: 200}}
	b.Exchange = "Blah"
	b.Asset = asset.CoinMarginedFutures

	require.NoError(t, b.Process(), "Process must not error")

	result, err = Get("Blah", pair, asset.CoinMarginedFutures)
	require.NoError(t, err, "Get must not error")

	ac, total = result.TotalBidsAmount()
	assert.Equal(t, 200.0, ac, "TotalBidsAmount should return 200")
	assert.Equal(t, 84000.0, total, "TotalBidsAmount should return 84000")

	type quick struct {
		Name string
		P    currency.Pair
		Bids []Level
		Asks []Level
	}

	var testArray []quick

	var wg sync.WaitGroup
	var m sync.Mutex

	var catastrophicFailure bool

	for range 500 {
		m.Lock()
		if catastrophicFailure {
			m.Unlock()
			break
		}
		m.Unlock()
		wg.Go(func() {
			newName := "Exchange" + strconv.FormatInt(rand.Int64(), 10) //nolint:gosec // no need to import crypto/rand for testing
			newPairs := currency.NewPair(currency.NewCode("BTC"+strconv.FormatInt(rand.Int64(), 10)),
				currency.NewCode("USD"+strconv.FormatInt(rand.Int64(), 10))) //nolint:gosec // no need to import crypto/rand for testing

			asks := []Level{{Price: rand.Float64(), Amount: rand.Float64()}} //nolint:gosec // no need to import crypto/rand for testing
			bids := []Level{{Price: rand.Float64(), Amount: rand.Float64()}} //nolint:gosec // no need to import crypto/rand for testing
			b := &Book{
				Pair:     newPairs,
				Asks:     asks,
				Bids:     bids,
				Exchange: newName,
				Asset:    asset.Spot,
			}

			m.Lock()
			err = b.Process()
			if err != nil {
				t.Error(err)
				catastrophicFailure = true
				m.Unlock()
				return
			}
			testArray = append(testArray, quick{Name: newName, P: newPairs, Bids: bids, Asks: asks})
			m.Unlock()
		})
	}

	wg.Wait()
	if catastrophicFailure {
		t.Fatal("Process() error", err)
	}

	var collector common.ErrorCollector
	for _, test := range testArray {
		collector.Go(func() error {
			result, err := Get(test.Name, test.P, asset.Spot)
			if err != nil {
				return fmt.Errorf("TestProcessOrderbook failed to retrieve new orderbook: %w", err)
			}

			if result.Asks[0] != test.Asks[0] {
				return errors.New("TestProcessOrderbook failed bad ask values")
			}

			if result.Bids[0] != test.Bids[0] {
				return errors.New("TestProcessOrderbook failed bad bid values")
			}
			return nil
		})
	}
	require.NoError(t, collector.Collect())
}

func levelsFixtureRandom() Levels {
	lvls := make([]Level, 1000)
	for x := range 1000 {
		lvls[x] = Level{Amount: 1, Price: rand.Float64(), ID: rand.Int64()} //nolint:gosec // Not needed in tests
	}
	return lvls
}

func TestSorting(t *testing.T) {
	var b Book
	b.ValidateOrderbook = true

	b.Asks = levelsFixtureRandom()
	err := b.Validate()
	require.ErrorIs(t, err, errPriceOutOfOrder)

	b.Asks.SortAsks()
	err = b.Validate()
	require.NoError(t, err)

	b.Bids = levelsFixtureRandom()
	err = b.Validate()
	require.ErrorIs(t, err, errPriceOutOfOrder)

	b.Bids.SortBids()
	err = b.Validate()
	require.NoError(t, err)
}

func TestSortAsks(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		levels Levels
	}{
		{name: "nil"},
		{name: "empty", levels: Levels{}},
		{name: "singleton", levels: Levels{{Price: 1, Amount: 2, ID: 1}}},
		{name: "ordered duplicates", levels: Levels{{Price: 1, ID: 1}, {Price: 2, ID: 2}, {Price: 2, ID: 3}, {Price: 3, ID: 4}}},
		{name: "long ordered duplicates", levels: Levels{{Price: 1, ID: 1}, {Price: 1, ID: 2}, {Price: 2, ID: 3}, {Price: 2, ID: 4}, {Price: 3, ID: 5}, {Price: 3, ID: 6}, {Price: 4, ID: 7}, {Price: 4, ID: 8}, {Price: 5, ID: 9}, {Price: 5, ID: 10}, {Price: 6, ID: 11}, {Price: 6, ID: 12}, {Price: 7, ID: 13}, {Price: 7, ID: 14}, {Price: 8, ID: 15}, {Price: 8, ID: 16}, {Price: 9, ID: 17}, {Price: 9, ID: 18}, {Price: 10, ID: 19}, {Price: 10, ID: 20}}},
		{
			name: "long scattered duplicates",
			levels: func() Levels {
				rng := rand.New(rand.NewPCG(1, 1)) //nolint:gosec // Deterministic test fixture.
				levels := make(Levels, 100)
				for i := range levels {
					levels[i] = Level{Price: float64(rng.IntN(16) + 1), ID: int64(i + 1)}
				}
				return levels
			}(),
		},
		{name: "final inversion", levels: Levels{{Price: 1, ID: 1}, {Price: 2, ID: 2}, {Price: 2, ID: 3}, {Price: 0.5, ID: 4}}},
		{name: "reverse ordered", levels: Levels{{Price: 3, ID: 1}, {Price: 2, ID: 2}, {Price: 1, ID: 3}}},
		{name: "infinities", levels: Levels{{Price: math.Inf(1), ID: 1}, {Price: 0, ID: 2}, {Price: math.Inf(-1), ID: 3}}},
		{name: "signed zero ordered", levels: Levels{{Price: -1, ID: 1}, {Price: math.Copysign(0, -1), ID: 2}, {Price: 0, ID: 3}, {Price: 1, ID: 4}}},
		{name: "signed zero after inversion", levels: Levels{{Price: 1, ID: 1}, {Price: math.Copysign(0, -1), ID: 2}, {Price: 0, ID: 3}, {Price: -1, ID: 4}}},
		{name: "NaN first", levels: Levels{{Price: math.NaN(), ID: 1}, {Price: 1, ID: 2}, {Price: 2, ID: 3}}},
		{name: "NaN final", levels: Levels{{Price: 1, ID: 1}, {Price: 2, ID: 2}, {Price: math.NaN(), ID: 3}}},
		{name: "NaN after inversion", levels: Levels{{Price: 2, ID: 1}, {Price: 1, ID: 2}, {Price: math.NaN(), ID: 3}}},
		{name: "multiple NaNs", levels: Levels{{Price: 3, ID: 1}, {Price: math.NaN(), ID: 2}, {Price: 1, ID: 3}, {Price: math.NaN(), ID: 4}, {Price: 2, ID: 5}}},
		{
			name: "NaN masks non-adjacent inversion",
			levels: Levels{
				{Price: 1, ID: 1},
				{Price: 2, ID: 2},
				{Price: 3, ID: 3},
				{Price: 4, ID: 4},
				{Price: 10, ID: 5},
				{Price: math.NaN(), ID: 6},
				{Price: math.NaN(), ID: 7},
				{Price: math.NaN(), ID: 8},
				{Price: 5, ID: 9},
				{Price: 6, ID: 10},
				{Price: 7, ID: 11},
				{Price: math.NaN(), ID: 12},
				{Price: 1, ID: 13},
				{Price: 2, ID: 14},
				{Price: 3, ID: 15},
				{Price: 4, ID: 16},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			expected := slices.Clone(tc.levels)
			sort.Slice(expected, func(i, j int) bool { return expected[i].Price < expected[j].Price })
			actual := slices.Clone(tc.levels)
			actual.SortAsks()
			if !slices.ContainsFunc(tc.levels, func(level Level) bool { return math.IsNaN(level.Price) }) {
				assert.Equal(t, expected, actual, "SortAsks should preserve legacy ordering")
				return
			}

			expectedIDs := make([]int64, len(expected))
			actualIDs := make([]int64, len(actual))
			for i := range expected {
				expectedIDs[i] = expected[i].ID
				actualIDs[i] = actual[i].ID
			}
			assert.Equal(t, expectedIDs, actualIDs, "SortAsks should preserve legacy NaN ordering")
		})
	}
}

func TestSortBids(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		levels Levels
	}{
		{name: "nil"},
		{name: "empty", levels: Levels{}},
		{name: "singleton", levels: Levels{{Price: 1, Amount: 2, ID: 1}}},
		{name: "ordered duplicates", levels: Levels{{Price: 3, ID: 1}, {Price: 2, ID: 2}, {Price: 2, ID: 3}, {Price: 1, ID: 4}}},
		{name: "long ordered duplicates", levels: Levels{{Price: 10, ID: 1}, {Price: 10, ID: 2}, {Price: 9, ID: 3}, {Price: 9, ID: 4}, {Price: 8, ID: 5}, {Price: 8, ID: 6}, {Price: 7, ID: 7}, {Price: 7, ID: 8}, {Price: 6, ID: 9}, {Price: 6, ID: 10}, {Price: 5, ID: 11}, {Price: 5, ID: 12}, {Price: 4, ID: 13}, {Price: 4, ID: 14}, {Price: 3, ID: 15}, {Price: 3, ID: 16}, {Price: 2, ID: 17}, {Price: 2, ID: 18}, {Price: 1, ID: 19}, {Price: 1, ID: 20}}},
		{
			name: "long scattered duplicates",
			levels: func() Levels {
				rng := rand.New(rand.NewPCG(2, 2)) //nolint:gosec // Deterministic test fixture.
				levels := make(Levels, 100)
				for i := range levels {
					levels[i] = Level{Price: float64(rng.IntN(16) + 1), ID: int64(i + 1)}
				}
				return levels
			}(),
		},
		{name: "final inversion", levels: Levels{{Price: 3, ID: 1}, {Price: 2, ID: 2}, {Price: 2, ID: 3}, {Price: 4, ID: 4}}},
		{name: "reverse ordered", levels: Levels{{Price: 1, ID: 1}, {Price: 2, ID: 2}, {Price: 3, ID: 3}}},
		{name: "infinities", levels: Levels{{Price: math.Inf(-1), ID: 1}, {Price: 0, ID: 2}, {Price: math.Inf(1), ID: 3}}},
		{name: "signed zero ordered", levels: Levels{{Price: 1, ID: 1}, {Price: 0, ID: 2}, {Price: math.Copysign(0, -1), ID: 3}, {Price: -1, ID: 4}}},
		{name: "signed zero after inversion", levels: Levels{{Price: -1, ID: 1}, {Price: 0, ID: 2}, {Price: math.Copysign(0, -1), ID: 3}, {Price: 1, ID: 4}}},
		{name: "NaN first", levels: Levels{{Price: math.NaN(), ID: 1}, {Price: 2, ID: 2}, {Price: 1, ID: 3}}},
		{name: "NaN final", levels: Levels{{Price: 2, ID: 1}, {Price: 1, ID: 2}, {Price: math.NaN(), ID: 3}}},
		{name: "NaN after inversion", levels: Levels{{Price: 1, ID: 1}, {Price: 2, ID: 2}, {Price: math.NaN(), ID: 3}}},
		{name: "multiple NaNs", levels: Levels{{Price: 1, ID: 1}, {Price: math.NaN(), ID: 2}, {Price: 3, ID: 3}, {Price: math.NaN(), ID: 4}, {Price: 2, ID: 5}}},
		{
			name: "NaN masks non-adjacent inversion",
			levels: Levels{
				{Price: 10, ID: 1},
				{Price: 9, ID: 2},
				{Price: 8, ID: 3},
				{Price: 7, ID: 4},
				{Price: 1, ID: 5},
				{Price: math.NaN(), ID: 6},
				{Price: math.NaN(), ID: 7},
				{Price: math.NaN(), ID: 8},
				{Price: 6, ID: 9},
				{Price: 5, ID: 10},
				{Price: 4, ID: 11},
				{Price: math.NaN(), ID: 12},
				{Price: 10, ID: 13},
				{Price: 9, ID: 14},
				{Price: 8, ID: 15},
				{Price: 7, ID: 16},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			expected := slices.Clone(tc.levels)
			sort.Slice(expected, func(i, j int) bool { return expected[i].Price > expected[j].Price })
			actual := slices.Clone(tc.levels)
			actual.SortBids()
			if !slices.ContainsFunc(tc.levels, func(level Level) bool { return math.IsNaN(level.Price) }) {
				assert.Equal(t, expected, actual, "SortBids should preserve legacy ordering")
				return
			}

			expectedIDs := make([]int64, len(expected))
			actualIDs := make([]int64, len(actual))
			for i := range expected {
				expectedIDs[i] = expected[i].ID
				actualIDs[i] = actual[i].ID
			}
			assert.Equal(t, expectedIDs, actualIDs, "SortBids should preserve legacy NaN ordering")
		})
	}
}

func levelsFixture() Levels {
	lvls := make(Levels, 1000)
	for i := range 1000 {
		lvls[i] = Level{Amount: 1, Price: float64(i + 1), ID: rand.Int64()} //nolint:gosec // Not needed in tests
	}
	return lvls
}

func TestReverse(t *testing.T) {
	b := Book{ValidateOrderbook: true, Bids: levelsFixture()}
	assert.ErrorIs(t, b.Validate(), errPriceOutOfOrder)

	b.Bids.Reverse()
	assert.NoError(t, b.Validate())

	b.Asks = slices.Clone(b.Bids)
	assert.ErrorIs(t, b.Validate(), errPriceOutOfOrder)

	b.Asks.Reverse()
	assert.NoError(t, b.Validate())
}

func TestCheckAlignment(t *testing.T) {
	t.Parallel()
	withStrings := func(l Level) Level {
		l.StrAmount, l.StrPrice = "1337.0000000", "1337.0000000"
		return l
	}
	nan := math.NaN()
	misorderedAsks := make(Levels, 30)
	for i := range misorderedAsks {
		misorderedAsks[i] = Level{Price: float64(i + 1), Amount: 1}
	}
	misorderedAsks = slices.Insert(misorderedAsks, 8, Level{Price: 100, Amount: 1}, Level{Price: nan, Amount: 1})
	misorderedBids := slices.Clone(misorderedAsks)
	for i := range misorderedBids {
		misorderedBids[i].Price = 200 - misorderedBids[i].Price
	}
	for _, tc := range []struct {
		name                                                     string
		depth                                                    Levels
		fundingRate, priceDuplication, idAligned, checksumString bool
		ascending                                                bool
		exch                                                     string
		err                                                      error
	}{
		{name: "zero funding rate on Bitfinex", depth: Levels{{Amount: 1337, Period: 1337}}, fundingRate: true, priceDuplication: true, exch: "Bitfinex"},
		{name: "zero price on Bitfinex", depth: Levels{{Amount: 1337, Period: 1337}}, priceDuplication: true, exch: "Bitfinex", err: ErrPriceZero},
		{name: "zero funding rate elsewhere", depth: Levels{{Amount: 1337, Period: 1337}}, fundingRate: true, priceDuplication: true, exch: "Binance", err: ErrPriceZero},
		{name: "checksum strings missing", depth: Levels{{Price: 1337, Amount: 1337, Period: 1337}}, fundingRate: true, priceDuplication: true, checksumString: true, exch: "Binance", err: errChecksumStringNotSet},
		{name: "checksum strings set", depth: Levels{withStrings(Level{Price: 1337, Amount: 1337, Period: 1337})}, fundingRate: true, priceDuplication: true, checksumString: true, exch: "Binance"},
		{name: "checksum price string missing", depth: Levels{{Price: 1337, Amount: 1337, StrAmount: "1337"}}, checksumString: true, err: errChecksumStringNotSet},
		{name: "checksum amount string missing", depth: Levels{{Price: 1337, Amount: 1337, StrPrice: "1337"}}, checksumString: true, err: errChecksumStringNotSet},
		{name: "amount not positive", depth: Levels{{Price: 1}}, err: errAmountInvalid},
		{name: "funding rate period unset", depth: Levels{{Price: 1, Amount: 1}}, fundingRate: true, err: errPeriodUnset},
		{name: "asks in order", depth: Levels{{Price: 1, Amount: 1}, {Price: 2, Amount: 1}}, ascending: true},
		{name: "asks out of order", depth: Levels{{Price: 2, Amount: 1}, {Price: 1, Amount: 1}}, ascending: true, err: errPriceOutOfOrder},
		{name: "bids in order", depth: Levels{{Price: 2, Amount: 1}, {Price: 1, Amount: 1}}},
		{name: "bids out of order", depth: Levels{{Price: 1, Amount: 1}, {Price: 2, Amount: 1}}, err: errPriceOutOfOrder},
		{name: "IDs out of order", depth: Levels{{Price: 1, Amount: 1, ID: 2}, {Price: 2, Amount: 1, ID: 1}}, idAligned: true, ascending: true, err: errIDOutOfOrder},
		{name: "duplicate price", depth: Levels{{Price: 1, Amount: 1}, {Price: 1, Amount: 1}}, ascending: true, err: errDuplication},
		{name: "duplicate price allowed", depth: Levels{{Price: 1, Amount: 1, ID: 1}, {Price: 1, Amount: 1, ID: 2}}, priceDuplication: true, ascending: true},
		{name: "duplicate ID", depth: Levels{{Price: 1, Amount: 1, ID: 1}, {Price: 2, Amount: 1, ID: 1}}, ascending: true, err: errIDDuplication},
		{name: "NaN ask price alone", depth: Levels{{Price: nan, Amount: 1}}, ascending: true, err: errPriceNaN},
		{name: "NaN ask price first", depth: Levels{{Price: nan, Amount: 1}, {Price: 1, Amount: 1}, {Price: 2, Amount: 1}}, ascending: true, err: errPriceNaN},
		{name: "NaN ask price in the middle", depth: Levels{{Price: 1, Amount: 1}, {Price: nan, Amount: 1}, {Price: 2, Amount: 1}}, ascending: true, err: errPriceNaN},
		{name: "NaN ask price last", depth: Levels{{Price: 1, Amount: 1}, {Price: 2, Amount: 1}, {Price: nan, Amount: 1}}, ascending: true, err: errPriceNaN},
		{name: "NaN ask price hiding a misordered ask", depth: misorderedAsks, ascending: true, err: errPriceNaN},
		{name: "NaN bid price alone", depth: Levels{{Price: nan, Amount: 1}}, err: errPriceNaN},
		{name: "NaN bid price first", depth: Levels{{Price: nan, Amount: 1}, {Price: 2, Amount: 1}, {Price: 1, Amount: 1}}, err: errPriceNaN},
		{name: "NaN bid price in the middle", depth: Levels{{Price: 2, Amount: 1}, {Price: nan, Amount: 1}, {Price: 1, Amount: 1}}, err: errPriceNaN},
		{name: "NaN bid price last", depth: Levels{{Price: 2, Amount: 1}, {Price: 1, Amount: 1}, {Price: nan, Amount: 1}}, err: errPriceNaN},
		{name: "NaN bid price hiding a misordered bid", depth: misorderedBids, err: errPriceNaN},
		{name: "NaN funding rate on Bitfinex", depth: Levels{{Price: nan, Amount: 1337, Period: 1337}}, fundingRate: true, priceDuplication: true, exch: "Bitfinex", err: errPriceNaN},
		{name: "NaN price reported before the level's other errors", depth: Levels{{Price: nan}}, fundingRate: true, checksumString: true, err: errPriceNaN},
		{name: "NaN price reported before a later level's other errors", depth: Levels{{Price: 1, Amount: 1, ID: 2}, {Price: nan, Amount: -1, ID: 1}}, idAligned: true, ascending: true, err: errPriceNaN},
		{name: "NaN price reported before a duplicate ID", depth: Levels{{Price: 1, Amount: 1, ID: 7}, {Price: nan, Amount: 1, ID: 7}}, ascending: true, err: errPriceNaN},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := checkAlignment(tc.depth, tc.fundingRate, tc.priceDuplication, tc.idAligned, tc.checksumString, tc.ascending, tc.exch)
			assert.ErrorIs(t, err, tc.err, "checkAlignment should return the expected error")
		})
	}

	t.Run("NaN prices at every index under every option", func(t *testing.T) {
		t.Parallel()
		newSide := func(levels int, ascending, withIDs bool) Levels {
			side := make(Levels, levels)
			for i := range side {
				price := float64(i + 1)
				if !ascending {
					price = float64(levels - i)
				}
				side[i] = withStrings(Level{Price: price, Amount: 1, Period: 1})
				if withIDs {
					side[i].ID = int64(i + 1)
				}
			}
			return side
		}
		for _, tc := range []struct {
			name string
			bits uint64
		}{
			{name: "math.NaN", bits: math.Float64bits(math.NaN())},
			{name: "sign bit set", bits: 0xfff8000000000000},
			{name: "signalling with a low payload", bits: 0x7ff0000000000001},
			{name: "signalling with a high payload", bits: 0x7ff0000100000000},
			{name: "quiet with another payload", bits: 0x7ff8000000000042},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				nan := math.Float64frombits(tc.bits)
				for _, exch := range []string{"Bitfinex", "Binance"} {
					for opts := range 1 << 6 {
						fundingRate, priceDuplication, idAligned, checksumString, ascending, withIDs := opts&1 != 0, opts&2 != 0, opts&4 != 0, opts&8 != 0, opts&16 != 0, opts&32 != 0
						for _, levels := range []int{1, 2, 30} {
							side := newSide(levels, ascending, withIDs)
							for _, nanCount := range []int{1, 2} {
								prices := make([]float64, nanCount)
								for first := range levels - nanCount + 1 {
									for i := range prices {
										prices[i] = side[first+i].Price
										side[first+i].Price = nan
									}
									err := checkAlignment(side, fundingRate, priceDuplication, idAligned, checksumString, ascending, exch)
									for i, price := range prices {
										side[first+i].Price = price
									}
									assert.ErrorIsf(t, err, errPriceNaN, "checkAlignment should refuse %d NaN prices from index %d of %d on %s with options %06b", nanCount, first, levels, exch, opts)
								}
							}
						}
					}
				}
			})
		}
	})
}

func TestLevelsArrayPriceAmountUnmarshalJSON(t *testing.T) {
	t.Parallel()

	var asks LevelsArrayPriceAmount
	err := asks.UnmarshalJSON([]byte(`[[1,2],["3","4"]]`))
	require.NoError(t, err)
	assert.Len(t, asks, 2)
	assert.Equal(t, 1.0, asks[0].Price)
	assert.Equal(t, 2.0, asks[0].Amount)
	assert.Equal(t, 3.0, asks[1].Price)
	assert.Equal(t, 4.0, asks[1].Amount)
	assert.Equal(t, 2, len(asks.Levels()))

	err = asks.UnmarshalJSON([]byte(`invalid`))
	assert.Error(t, err)

	for _, tc := range []struct {
		name, data string
		exp        LevelsArrayPriceAmount
	}{
		{"spaces", ` [ ["1", "2"], [3, 4] ] `, LevelsArrayPriceAmount{{Price: 1, Amount: 2}, {Price: 3, Amount: 4}}},
		{"a level without an amount", `[["1"],[3,4]]`, LevelsArrayPriceAmount{{Price: 1}, {Price: 3, Amount: 4}}},
		{"a level with a value after its amount", `[["1","2","9"],[3,4]]`, LevelsArrayPriceAmount{{Price: 1, Amount: 2}, {Price: 3, Amount: 4}}},
		{"an empty level", `[[],[3,4]]`, LevelsArrayPriceAmount{{}, {Price: 3, Amount: 4}}},
		{"null and empty values", `[[null,""],[3,4]]`, LevelsArrayPriceAmount{{}, {Price: 3, Amount: 4}}},
		{"no levels", `[]`, LevelsArrayPriceAmount{}},
		{"null", `null`, LevelsArrayPriceAmount{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			levels := LevelsArrayPriceAmount{{Price: 91, Amount: 9}}
			require.NoError(t, levels.UnmarshalJSON([]byte(tc.data)), "UnmarshalJSON must not error")
			assert.Equal(t, tc.exp, levels, "UnmarshalJSON should decode every level")
		})
	}
	for _, data := range []string{`[[1,"x"]]`, `[[1,[2]]]`, `[[1,true]]`, `[{"p":1}]`} {
		// Serial, so that each decodes into what the refusal before it leaves
		t.Run("refuses "+data, func(t *testing.T) {
			assert.Error(t, asks.UnmarshalJSON([]byte(data)), "UnmarshalJSON should refuse the level")
		})
	}
}

func TestLevelsFormatDecode(t *testing.T) {
	t.Parallel()
	objects := LevelsFormat{Open: `[{"p":`, Value: `,"s":`, Level: `},{"p":`, End: `}]`}
	for _, tc := range []struct {
		name    string
		format  LevelsFormat
		data    string
		columns int
		exp     Levels // nil for levels left to json.Unmarshal
	}{
		{"arrays", levelArrays, `[["1.5","2"],[3,4]]`, 2, Levels{{Price: 1.5, Amount: 2}, {Price: 3, Amount: 4}}},
		{"arrays with an order count", levelArrays, `[["1.5","2","7"],[3,4,8]]`, 3, Levels{{Price: 1.5, Amount: 2, OrderCount: 7}, {Price: 3, Amount: 4, OrderCount: 8}}},
		{"arrays with a value past the columns", levelArrays, `[["1.5","2","7"]]`, 2, Levels{{Price: 1.5, Amount: 2}}},
		{"arrays with two values past the columns", levelArrays, `[["1.5","2","0","13"]]`, 2, Levels{{Price: 1.5, Amount: 2}}},
		{"arrays with more columns than a level holds", levelArrays, `[["1.5","2","7","9"]]`, 4, Levels{{Price: 1.5, Amount: 2, OrderCount: 7}}},
		{"arrays missing a value", levelArrays, `[["1.5"],[3,4]]`, 2, Levels{{Price: 1.5}, {Price: 3, Amount: 4}}},
		{"arrays missing a value after a whole level", levelArrays, `[[3,4],["1.5"]]`, 2, Levels{{Price: 3, Amount: 4}, {Price: 1.5}}},
		{"objects", objects, `[{"p":"1.5","s":2},{"p":"3","s":4}]`, 2, Levels{{Price: 1.5, Amount: 2}, {Price: 3, Amount: 4}}},
		{"no levels", objects, `[]`, 2, Levels{}},
		{"spaces between levels", levelArrays, `[[1,2], [3,4]]`, 2, nil},
		{"spaces between values", levelArrays, `[[1, 2]]`, 2, nil},
		{"an empty level", levelArrays, `[[]]`, 2, nil},
		{"an empty value", levelArrays, `[[1,]]`, 2, nil},
		{"a nested array", levelArrays, `[[1,[2]]]`, 2, nil},
		{"a value that is not a number", levelArrays, `[[1,"x"]]`, 2, nil},
		{"no end", levelArrays, `[[1,2]`, 2, nil},
		{"a number", levelArrays, `1`, 2, nil},
		{"null before a line break", levelArrays, "[[1,null\n],[3,4]]", 2, nil},
		{"null", levelArrays, `null`, 2, nil},
		{"objects with their keys the other way around", objects, `[{"s":2,"p":"1.5"}]`, 2, nil},
		{"objects with another key", objects, `[{"p":"1.5","s":2,"n":1}]`, 2, nil},
		{"objects with a key twice", objects, `[{"p":"1.5","s":2,"s":0}]`, 2, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			levels, ok := tc.format.Decode([]byte(tc.data), tc.columns)
			assert.Equal(t, tc.exp != nil, ok, "Decode should report whether it knows how the levels are written")
			assert.Equal(t, tc.exp, levels, "Decode should return every level")
		})
	}
}

func TestLevelsArrayPriceAmountOrderCountUnmarshalJSON(t *testing.T) {
	t.Parallel()
	held := func() LevelsArrayPriceAmountOrderCount {
		return LevelsArrayPriceAmountOrderCount{{Price: 91, Amount: 9, OrderCount: 9}, {Price: 81, Amount: 8, OrderCount: 8}, {Price: 71, Amount: 7, OrderCount: 7}}
	}
	type into struct {
		name   string
		levels LevelsArrayPriceAmountOrderCount
	}
	intos := func() []into {
		return []into{{"into no levels", nil}, {"into levels held", held()}}
	}
	fiftyOne := make([]string, 51)
	fiftyOneLevels := make(LevelsArrayPriceAmountOrderCount, 51)
	for i := range fiftyOne {
		fiftyOne[i] = `["` + strconv.Itoa(i+1) + `","1","` + strconv.Itoa(i+2) + `"]`
		fiftyOneLevels[i] = Level{Price: float64(i + 1), Amount: 1, OrderCount: int64(i + 2)}
	}
	for _, tc := range []struct {
		name string
		data string
		exp  LevelsArrayPriceAmountOrderCount
	}{
		{"quoted values", `[["80775.54","0.82815","11"],["80779.94","0","0"]]`, LevelsArrayPriceAmountOrderCount{{Price: 80775.54, Amount: 0.82815, OrderCount: 11}, {Price: 80779.94}}},
		{"numbers", `[[1,2,3],[4.5,6.25,7]]`, LevelsArrayPriceAmountOrderCount{{Price: 1, Amount: 2, OrderCount: 3}, {Price: 4.5, Amount: 6.25, OrderCount: 7}}},
		{"numbers in descending price order", `[[4.5,6.25,7],[1,2,3]]`, LevelsArrayPriceAmountOrderCount{{Price: 4.5, Amount: 6.25, OrderCount: 7}, {Price: 1, Amount: 2, OrderCount: 3}}},
		{"levels at one price", `[["7","10","1"],["7","20","2"]]`, LevelsArrayPriceAmountOrderCount{{Price: 7, Amount: 10, OrderCount: 1}, {Price: 7, Amount: 20, OrderCount: 2}}},
		{"as many levels as are held", `[["1","1","1"],["2","2","2"],["3","3","3"]]`, LevelsArrayPriceAmountOrderCount{{Price: 1, Amount: 1, OrderCount: 1}, {Price: 2, Amount: 2, OrderCount: 2}, {Price: 3, Amount: 3, OrderCount: 3}}},
		{"more levels than are held", `[["1","1","1"],["2","2","2"],["3","3","3"],["4","4","4"]]`, LevelsArrayPriceAmountOrderCount{{Price: 1, Amount: 1, OrderCount: 1}, {Price: 2, Amount: 2, OrderCount: 2}, {Price: 3, Amount: 3, OrderCount: 3}, {Price: 4, Amount: 4, OrderCount: 4}}},
		{"fifty-one levels", "[" + strings.Join(fiftyOne, ",") + "]", fiftyOneLevels},
		{"an order count over 32 bits", `[["1","2","4294967297"]]`, LevelsArrayPriceAmountOrderCount{{Price: 1, Amount: 2, OrderCount: 4294967297}}},
		{"a level without an order count", `[["1","2"]]`, LevelsArrayPriceAmountOrderCount{{Price: 1, Amount: 2}}},
		{"a level with a value after its order count", `[["1","2","3","4"]]`, LevelsArrayPriceAmountOrderCount{{Price: 1, Amount: 2, OrderCount: 3}}},
		{"spaces", ` [ ["1", "2", "3"], [4, 5, 6] ] `, LevelsArrayPriceAmountOrderCount{{Price: 1, Amount: 2, OrderCount: 3}, {Price: 4, Amount: 5, OrderCount: 6}}},
		{"no levels", `[]`, LevelsArrayPriceAmountOrderCount{}},
		{"null", `null`, LevelsArrayPriceAmountOrderCount{}},
	} {
		for _, in := range intos() {
			t.Run(tc.name+" "+in.name, func(t *testing.T) {
				t.Parallel()
				before := slices.Clone(in.levels)
				levels := in.levels
				require.NoError(t, levels.UnmarshalJSON([]byte(tc.data)), "UnmarshalJSON must not error")
				assert.Equal(t, tc.exp, levels, "UnmarshalJSON should replace the levels with each level's price, amount and order count")
				assert.Equal(t, before, in.levels, "UnmarshalJSON should leave the levels it replaces as they were")
				clear(levels[:cap(levels)])
				assert.Equal(t, before, in.levels, "UnmarshalJSON should return levels that share no storage with those it replaces")
			})
		}
	}
	// types.Number's error for a value it cannot decode is not exported
	var number types.Number
	errInvalidNumber := errors.Unwrap(number.UnmarshalJSON([]byte(`"x"`)))
	require.Error(t, errInvalidNumber, "types.Number must refuse a value it cannot decode")
	for _, tc := range []struct {
		name string
		data string
		err  error
	}{
		{"a level it cannot decode", `[["x","1","1"]]`, errInvalidNumber},
		{"a last level it cannot decode", `[["1","1","1"],["2","2","2"],["3","x","3"]]`, errInvalidNumber},
		{"an order count it cannot decode", `[["1","1","1"],["2","2","x"]]`, errInvalidNumber},
		{"a level that is not an array", `["1"]`, nil},
		{"levels that are not an array", `{}`, nil},
	} {
		for _, in := range intos() {
			t.Run("errors for "+tc.name+" "+in.name, func(t *testing.T) {
				t.Parallel()
				var decoded [][3]types.Number
				decodeErr := json.Unmarshal([]byte(tc.data), &decoded)
				require.Error(t, decodeErr, "Unmarshal must error for the levels")
				levels := slices.Clone(in.levels)
				err := levels.UnmarshalJSON([]byte(tc.data))
				assert.ErrorContains(t, err, decodeErr.Error(), "UnmarshalJSON should return the error decoding the levels")
				assert.ErrorAs(t, err, reflect.New(reflect.TypeOf(decodeErr)).Interface(), "UnmarshalJSON should return an error of the type decoding the levels gives")
				if tc.err != nil {
					assert.ErrorIs(t, err, tc.err, "UnmarshalJSON should return the error decoding a value")
				}
				assert.Equal(t, in.levels, levels, "UnmarshalJSON should leave the levels as they were when it errors")
			})
		}
	}
}

func TestStoreUpdatePublication(t *testing.T) {
	// Not parallel: a subscriber queues every publication on the global dispatcher
	name, p := t.Name(), currency.NewBTCUSDT()
	d, err := DeployDepth(name, p, asset.Spot)
	require.NoError(t, err, "DeployDepth must not error")
	d.AssignOptions(&Book{Exchange: name, Pair: p, Asset: asset.Spot})
	require.NoError(t, d.LoadSnapshot(&Book{Bids: Levels{{Price: 1, Amount: 1}}, Asks: Levels{{Price: 4, Amount: 1}}, LastUpdated: time.Now(), LastUpdateID: 7}), "LoadSnapshot must load the websocket book")
	pipe, err := SubscribeToExchangeOrderbooks(name)
	require.NoError(t, err, "SubscribeToExchangeOrderbooks must not error")
	t.Cleanup(func() { assert.NoError(t, pipe.Release(), "Release should not error") })
	d.Publish()
	select {
	case <-pipe.Channel():
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the websocket book's publication must reach the subscriber")
	}
	require.NoError(t, s.Update(&Book{Exchange: name, Pair: p, Asset: asset.Spot, Bids: Levels{{Price: 2, Amount: 1}}, Asks: Levels{{Price: 5, Amount: 1}}, LastUpdated: time.Now(), DeferToWebsocketWithin: time.Minute}), "Update must not error")
	select {
	case <-pipe.Channel():
		assert.Fail(t, "Update should not publish a REST snapshot it leaves unloaded")
	case <-time.After(100 * time.Millisecond):
	}
	published := func(t *testing.T, msg string) {
		t.Helper()
		select {
		case <-pipe.Channel():
		case <-time.After(5 * time.Second):
			require.FailNow(t, msg)
		}
	}
	t.Run("deferring snapshot over an invalidated websocket book", func(t *testing.T) {
		d.InvalidateWebsocketSnapshot(errors.New("test"))
		require.NoError(t, s.Update(&Book{Exchange: name, Pair: p, Asset: asset.Spot, Bids: Levels{{Price: 2, Amount: 1}}, Asks: Levels{{Price: 5, Amount: 1}}, LastUpdated: time.Now(), DeferToWebsocketWithin: time.Minute}), "Update must not error")
		published(t, "Update must publish a REST snapshot it loads")
	})
	t.Run("deferring snapshot over a websocket book not updated within the window", func(t *testing.T) {
		require.NoError(t, d.LoadSnapshot(&Book{Bids: Levels{{Price: 1, Amount: 1}}, Asks: Levels{{Price: 4, Amount: 1}}, LastUpdated: time.Now(), LastUpdateID: 8}), "LoadSnapshot must load the websocket book")
		d.m.Lock()
		d.insertedAt = time.Now().Add(-2 * time.Minute)
		d.m.Unlock()
		require.NoError(t, s.Update(&Book{Exchange: name, Pair: p, Asset: asset.Spot, Bids: Levels{{Price: 2, Amount: 1}}, Asks: Levels{{Price: 5, Amount: 1}}, LastUpdated: time.Now(), DeferToWebsocketWithin: time.Minute}), "Update must not error")
		published(t, "Update must publish a REST snapshot it loads")
	})
	t.Run("deferring snapshot over a REST snapshot", func(t *testing.T) {
		require.NoError(t, s.Update(&Book{Exchange: name, Pair: p, Asset: asset.Spot, Bids: Levels{{Price: 3, Amount: 1}}, Asks: Levels{{Price: 6, Amount: 1}}, LastUpdated: time.Now()}), "Update must not error for a snapshot without deferring")
		published(t, "Update must publish a REST snapshot without deferring")
		require.NoError(t, s.Update(&Book{Exchange: name, Pair: p, Asset: asset.Spot, Bids: Levels{{Price: 2, Amount: 1}}, Asks: Levels{{Price: 5, Amount: 1}}, LastUpdated: time.Now(), DeferToWebsocketWithin: time.Minute}), "Update must not error")
		published(t, "Update must publish a REST snapshot it loads")
	})
	t.Run("deferring snapshot with no book yet", func(t *testing.T) {
		require.NoError(t, s.Update(&Book{Exchange: name, Pair: currency.NewBTCUSD(), Asset: asset.Spot, Bids: Levels{{Price: 2, Amount: 1}}, Asks: Levels{{Price: 5, Amount: 1}}, LastUpdated: time.Now(), DeferToWebsocketWithin: time.Minute}), "Update must not error")
		published(t, "Update must publish a REST snapshot it loads")
	})
}
