package futures

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fundingrate"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

const testExchange = "test"

// FakePNL implements PNL interface
type FakePNL struct {
	err    error
	result *PNLResult
}

// CalculatePNL returns the error and the result that it was given, or without an error a result that only has the request's
// time, which it rounds in both
func (f *FakePNL) CalculatePNL(_ context.Context, calc *PNLCalculatorRequest) (*PNLResult, error) {
	if f.err != nil {
		return f.result, f.err
	}
	calc.Time = calc.Time.Truncate(time.Millisecond)
	return &PNLResult{Time: calc.Time}, nil
}

// GetCurrencyForRealisedPNL  overrides default pnl calculations
func (f *FakePNL) GetCurrencyForRealisedPNL(realisedAsset asset.Item, realisedPair currency.Pair) (currency.Code, asset.Item, error) {
	if f.err != nil {
		return realisedPair.Base, asset.Empty, f.err
	}
	return realisedPair.Base, realisedAsset, nil
}

// changedPNL calculates as PNLCalculator does, and returns what change makes of each result
type changedPNL struct {
	PNLCalculator
	change func(calc *PNLCalculatorRequest, result *PNLResult) (*PNLResult, error)
}

// CalculatePNL returns PNLCalculator's result after the change
func (c *changedPNL) CalculatePNL(ctx context.Context, calc *PNLCalculatorRequest) (*PNLResult, error) {
	result, err := c.PNLCalculator.CalculatePNL(ctx, calc)
	if err != nil {
		return nil, err
	}
	return c.change(calc, result)
}

// newTestPositionTracker returns a position made of orders, whose IDs are their indexes
func newTestPositionTracker(t *testing.T, orders ...order.Detail) *PositionTracker {
	t.Helper()
	p, err := SetupPositionTracker(&PositionTrackerSetup{Exchange: testExchange, Asset: asset.Futures, Pair: currency.NewBTCUSDT()})
	require.NoError(t, err, "SetupPositionTracker must not error")
	longs := 0
	for i := range orders {
		d := &orders[i]
		d.Exchange, d.AssetType, d.Pair, d.OrderID = testExchange, asset.Futures, currency.NewBTCUSDT(), strconv.Itoa(i)
		require.NoErrorf(t, p.TrackNewOrder(d, i == 0), "TrackNewOrder must not error for order %d", i)
		if !d.Side.IsShort() {
			longs++
		}
	}
	require.Len(t, p.longPositions, longs, "each order on the long side must be stored")
	require.Len(t, p.shortPositions, len(orders)-longs, "each order on the short side must be stored")
	require.GreaterOrEqual(t, len(p.pnlHistory), len(orders), "each order must have an entry in the history")
	return p
}

// describePosition returns all that a tracker tells of its position, except when it and its orders were last updated
func describePosition(p *PositionTracker) string {
	stats := p.GetStats()
	stats.LastUpdated = time.Time{}
	for i := range stats.Orders {
		stats.Orders[i].LastUpdated = time.Time{}
	}
	return fmt.Sprintf("%+v", stats)
}

func TestUpsertPNLEntry(t *testing.T) {
	t.Parallel()
	var results []PNLResult
	result := &PNLResult{
		IsOrder: true,
	}
	_, err := upsertPNLEntry(results, result)
	assert.ErrorIs(t, err, errTimeUnset)

	tt := time.Now()
	result.Time = tt
	results, err = upsertPNLEntry(results, result)
	assert.NoError(t, err)

	if len(results) != 1 {
		t.Errorf("expected 1 received %v", len(results))
	}
	result.Fee = decimal.NewFromInt(1337)
	results, err = upsertPNLEntry(results, result)
	assert.NoError(t, err)

	if len(results) != 1 {
		t.Errorf("expected 1 received %v", len(results))
	}
	if !results[0].Fee.Equal(result.Fee) {
		t.Errorf("expected %v received %v", result.Fee, results[0].Fee)
	}

	d := decimal.NewFromInt
	reading := &PNLResult{Time: tt, Price: d(100)}
	stored := PNLResult{
		Time: tt, Status: order.Open, Price: d(99), Exposure: d(1), Fee: d(2), UnrealisedPNL: d(3), RealisedPNLBeforeFees: d(4), RealisedPNL: d(5),
		Direction: order.Long, IsOrder: true, orderID: "1", FeesDeducted: true,
	}
	exp := stored
	exp.UnrealisedPNL, exp.FeesDeducted = decimal.Zero, false
	for _, tc := range []struct {
		name        string
		stored, exp PNLResult
	}{
		{"an order's entry takes only the unrealised profit of a price reading", stored, exp},
		{"a price reading replaces another one", PNLResult{Time: tt, Price: d(99), UnrealisedPNL: d(7)}, *reading},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			history, err := upsertPNLEntry([]PNLResult{tc.stored}, reading)
			require.NoError(t, err, "upsertPNLEntry must not error")
			assert.Equal(t, []PNLResult{tc.exp}, history, "upsertPNLEntry should keep one entry for the time")
		})
	}

	first, second := PNLResult{Time: tt, Price: d(1)}, PNLResult{Time: tt.Add(2), Price: d(2)}
	for _, tc := range []struct {
		name  string
		entry PNLResult
		exp   func(entry PNLResult) []PNLResult
	}{
		{"before the others", PNLResult{Time: tt.Add(-1), Price: d(3)}, func(entry PNLResult) []PNLResult { return []PNLResult{entry, first, second} }},
		{"between the others", PNLResult{Time: tt.Add(1), Price: d(3)}, func(entry PNLResult) []PNLResult { return []PNLResult{first, entry, second} }},
		{"at another's time", PNLResult{Time: tt, Price: d(3)}, func(entry PNLResult) []PNLResult { return []PNLResult{entry, second} }},
		{"after the others", PNLResult{Time: tt.Add(3), Price: d(3)}, func(entry PNLResult) []PNLResult { return []PNLResult{first, second, entry} }},
	} {
		t.Run("an entry "+tc.name, func(t *testing.T) {
			t.Parallel()
			given := append(make([]PNLResult, 0, 3), first, second)
			history, err := upsertPNLEntry(given, &tc.entry)
			require.NoError(t, err, "upsertPNLEntry must not error")
			assert.Equal(t, tc.exp(tc.entry), history, "upsertPNLEntry should keep the entries in order of time")
			assert.Equal(t, []PNLResult{first, second}, given, "upsertPNLEntry should leave the given entries as they were")
		})
	}
	t.Run("an entry without a time", func(t *testing.T) {
		t.Parallel()
		history, err := upsertPNLEntry([]PNLResult{first, second}, &PNLResult{Price: d(3)})
		require.ErrorIs(t, err, errTimeUnset, "upsertPNLEntry must refuse an entry without a time")
		assert.Equal(t, []PNLResult{first, second}, history, "upsertPNLEntry should keep the entries it has")
	})
}

func TestPositionTrackerTrackNewOrder(t *testing.T) {
	t.Parallel()
	exch := testExchange
	item := asset.Futures
	pair, err := currency.NewPairFromStrings("BTC", "1231")
	assert.NoError(t, err)

	setup := &PositionTrackerSetup{
		Exchange: exch,
		Asset:    item,
		Pair:     pair,
	}
	c, err := SetupPositionTracker(setup)
	assert.NoError(t, err)

	err = c.TrackNewOrder(nil, false)
	assert.ErrorIs(t, err, common.ErrNilPointer)

	err = c.TrackNewOrder(&order.Detail{}, false)
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	od := &order.Detail{
		Exchange:  exch,
		AssetType: item,
		Pair:      pair,
		OrderID:   "1",
		Price:     1337,
	}
	err = c.TrackNewOrder(od, false)
	assert.ErrorIs(t, err, order.ErrSideIsInvalid)

	od.Side = order.Long
	od.Amount = 1
	od.OrderID = "2"
	err = c.TrackNewOrder(od, false)
	assert.ErrorIs(t, err, errTimeUnset)

	c.openingDirection = order.Long
	od.Date = time.Now()
	err = c.TrackNewOrder(od, false)
	assert.NoError(t, err)

	if !c.openingPrice.Equal(decimal.NewFromInt(1337)) {
		t.Errorf("expected 1337, received %v", c.openingPrice)
	}
	if len(c.longPositions) != 1 {
		t.Error("expected a long")
	}
	if c.latestDirection != order.Long {
		t.Error("expected recognition that its long")
	}
	if c.exposure.InexactFloat64() != od.Amount {
		t.Error("expected 1")
	}

	od.Date = od.Date.Add(1)
	od.Amount = 0.4
	od.Side = order.Short
	od.OrderID = "3"
	err = c.TrackNewOrder(od, false)
	assert.NoError(t, err)

	if len(c.shortPositions) != 1 {
		t.Error("expected a short")
	}
	if c.latestDirection != order.Long {
		t.Error("expected recognition that its long")
	}
	if c.exposure.InexactFloat64() != 0.6 {
		t.Error("expected 0.6")
	}

	od.Date = od.Date.Add(1)
	od.Amount = 0.8
	od.Side = order.Short
	od.OrderID = "4"
	od.Fee = 0.1
	err = c.TrackNewOrder(od, false)
	assert.NoError(t, err)

	if c.latestDirection != order.Short {
		t.Error("expected recognition that its short")
	}
	if !c.exposure.Equal(decimal.MustFromFloat(0.2)) {
		t.Errorf("expected %v received %v", 0.2, c.exposure)
	}

	od.Date = od.Date.Add(1)
	od.OrderID = "5"
	od.Side = order.Long
	od.Amount = 0.2
	err = c.TrackNewOrder(od, false)
	assert.NoError(t, err)

	if c.latestDirection != order.ClosePosition {
		t.Errorf("expected recognition that its closed, received '%v'", c.latestDirection)
	}
	if c.status != order.Closed {
		t.Errorf("expected recognition that its closed, received '%v'", c.status)
	}

	err = c.TrackNewOrder(od, false)
	assert.NoError(t, err)

	od.OrderID = "hellomoto"
	err = c.TrackNewOrder(od, false)
	assert.ErrorIs(t, err, ErrPositionClosed)

	if c.latestDirection != order.ClosePosition {
		t.Errorf("expected recognition that its closed, received '%v'", c.latestDirection)
	}
	if c.status != order.Closed {
		t.Errorf("expected recognition that its closed, received '%v'", c.status)
	}

	err = c.TrackNewOrder(od, true)
	assert.ErrorIs(t, err, errCannotTrackInvalidParams)

	c, err = SetupPositionTracker(setup)
	assert.NoError(t, err)

	err = c.TrackNewOrder(od, true)
	assert.NoError(t, err)

	var ptp *PositionTracker
	err = ptp.TrackNewOrder(nil, false)
	assert.ErrorIs(t, err, common.ErrNilPointer)

	for side, other := range map[order.Side]order.Side{order.Long: order.Short, order.Short: order.Long} {
		t.Run("each order is counted once in a "+side.Lower()+" position", func(t *testing.T) {
			t.Parallel()
			c, err := SetupPositionTracker(&PositionTrackerSetup{Exchange: exch, Asset: item, Pair: pair})
			require.NoError(t, err, "SetupPositionTracker must not error")
			start, gain := time.UnixMilli(1791200000123), 1.0
			if side == order.Short {
				gain = -1
			}
			for i, r := range []struct {
				orderID            string
				side               order.Side
				amount, move, fee  float64
				date, priceAt      time.Duration
				expSize, expProfit float64
			}{
				{"1", side, 3, 0, 0, 10, 0, 3, 0},
				{"1", side, 3, 0, 0.5, 10, 0, 3, -0.5},
				{"2", side, 1, 0, 0, 10, 10, 4, 0},
				{"2", side, 1, 0, 0.5, 10, 0, 4, 0}, // the calculator takes no fees off a profit of zero
				{"3", other, 2, 10, 0, 5, 5, 2, 19},
				{"2", side, 1, 0, 19.5, 1, 0, 2, 0}, // the fees are as much as the profit
				{"1", side, 3, 0, 1, 0, 0, 2, -0.5},
				{"2", side, 1, 0, -0.5, 1, 0, 2, 19.5}, // a rebate
				{"1", side, 3, 0, 1.5, 30, 0, 2, 19},
				{"1", side, 3, 0, 0, -time.Hour, 0, 2, 19},
				{"3", other, 2, 12, 0, 5, 0, 2, 23},
				{"3", other, 2, 12, 0.5, 5, 12, 2, 2}, // a price reading's profit leaves fees out
				{"4", side, 1, 11, 0, 5, 50, 3, -4.5},
				{"4", side, 1, 11, 1, 5, 0, 3, -5.5},
				{"4", side, 1, 11, 1.5, 5, 16, 3, 3},
				{"5", other, 5, 20, 5, 40, 0, 2, 0},  // reverses the position
				{"5", other, 0, 20, 3, 3, 0, 2, 0},   // leaves its amount out, with the fee that its first entry had
				{"6", other, 1, 17, 0, 42, 43, 3, 3}, // takes the price reading's entry
				{"6", other, 2, 17, 0, 42, 0, 4, -4}, // counted again, with the price reading after it
				{"6", other, 2, 17, 0.5, 42, 0, 4, -4},
			} {
				if r.priceAt != 0 {
					require.NoErrorf(t, c.TrackPNLByTime(start.Add(r.priceAt), 100+gain), "TrackPNLByTime must not error before report %d", i)
				}
				d := &order.Detail{Exchange: exch, AssetType: item, Pair: pair, OrderID: r.orderID, Side: r.side, Amount: r.amount, Price: 100 + gain*r.move, Fee: r.fee, Date: start.Add(r.date)}
				require.NoErrorf(t, c.TrackNewOrder(d, i == 0), "TrackNewOrder must not error for report %d", i)
				stats := c.GetStats()
				assert.Equalf(t, r.expSize, stats.LatestSize.InexactFloat64(), "LatestSize should count each order once after report %d", i)
				assert.Equalf(t, r.expProfit, stats.UnrealisedPNL.InexactFloat64(), "UnrealisedPNL should count each order once after report %d", i)
			}
			stats := c.GetStats()
			dates := make(map[string]time.Duration)
			for i := range stats.Orders {
				dates[stats.Orders[i].OrderID] = stats.Orders[i].Date.Sub(start)
			}
			assert.Equal(t, map[string]time.Duration{"1": -time.Hour, "2": 1, "3": 5, "4": 5, "5": 3, "6": 42}, dates, "each order should have the earliest date it was reported with")
			assert.Equal(t, start.Add(10), stats.OpeningDate, "OpeningDate should stay the date that the first order was first reported with")
			assert.Equal(t, 44.5, c.GetRealisedPNL().InexactFloat64(), "GetRealisedPNL should take off each order's last fee")
			type entry struct {
				at                          time.Duration
				move, exposure, fee, profit float64
			}
			entries := make([]entry, len(stats.PNLHistory))
			for i, r := range stats.PNLHistory {
				assert.Equalf(t, order.Open, r.Status, "entry %d should have the position's status", i)
				entries[i] = entry{r.Time.Sub(start), gain * (r.Price.InexactFloat64() - 100), r.Exposure.InexactFloat64(), r.Fee.InexactFloat64(), r.UnrealisedPNL.InexactFloat64()}
			}
			exp := []entry{{5, 1, 4, 0, 4}, {10, 0, 3, 1.5, 3}, {12, 0, 4, -0.5, 2}, {14, 12, 2, 0.5, 22.5}, {16, 11, 3, 1.5, 3}, {40, 20, 0, 1.8, 0}, {41, 20, 2, 1.2, 0}, {43, 17, 4, 0.5, 5.5}, {50, 1, 4, 0, -4}}
			assert.Equal(t, exp, entries, "PNLHistory should have each order's entries in the order they were first reported, and the price readings'")
		})
	}

	t.Run("an order that reversed the position changes its price", func(t *testing.T) {
		t.Parallel()
		c, err := SetupPositionTracker(&PositionTrackerSetup{Exchange: exch, Asset: item, Pair: pair})
		require.NoError(t, err, "SetupPositionTracker must not error")
		for i, r := range []struct {
			orderID       string
			side          order.Side
			amount, price float64
		}{{"1", order.Long, 2, 100}, {"2", order.Short, 4, 110}, {"2", order.Short, 4, 115}, {"3", order.Long, 1, 105}, {"4", order.Short, 1, 110}, {"4", order.Short, 0, 110}, {"4", order.Short, 1, 0}} {
			d := &order.Detail{Exchange: exch, AssetType: item, Pair: pair, OrderID: r.orderID, Side: r.side, Amount: r.amount, Price: r.price, Date: time.UnixMilli(1791200000123)}
			c.lastUpdated = time.Time{}
			require.NoErrorf(t, c.TrackNewOrder(d, i == 0), "TrackNewOrder must not error for report %d", i)
		}
		stats := c.GetStats()
		assert.NotZero(t, stats.LastUpdated, "LastUpdated should be set by a repeated report")
		assert.Equal(t, 2.0, stats.LatestSize.InexactFloat64(), "LatestSize should count each order once")
		assert.Equal(t, -10.0, stats.UnrealisedPNL.InexactFloat64(), "UnrealisedPNL should count each order once after the next orders")
	})

	date := time.UnixMilli(1791200000123)
	for _, tc := range []struct {
		name          string
		changed       order.Detail
		fails, part   int64 // the price of the order that the calculator can't work out, and how much of that order
		err, returned error // the calculator's error for it, and the one that the report should get
	}{
		{"a new order", order.Detail{OrderID: "3", Side: order.Long, Amount: 2, Price: 103}, 103, 2, ErrNilPNLCalculator, ErrNilPNLCalculator},
		{"the first part of an order that reverses the position", order.Detail{OrderID: "3", Side: order.Short, Amount: 5, Price: 103}, 103, 4, ErrNilPNLCalculator, ErrNilPNLCalculator},
		{"the second part of an order that reverses the position", order.Detail{OrderID: "3", Side: order.Short, Amount: 5, Price: 103}, 103, 1, ErrNilPNLCalculator, ErrNilPNLCalculator},
		{"an order after the one that changed", order.Detail{OrderID: "0", Side: order.Long, Amount: 1, Price: 101, Trades: []order.TradeHistory{{Price: 99}}}, 102, 1, ErrNilPNLCalculator, ErrNilPNLCalculator},
		{"an order before the last, where it liquidates the position", order.Detail{OrderID: "0", Side: order.Long, Amount: 2, Price: 99}, 101, 1, ErrPositionLiquidated, ErrPositionClosed},
	} {
		t.Run("a calculator that returns an error for a while for "+tc.name, func(t *testing.T) {
			t.Parallel()
			orders := []order.Detail{{Side: order.Long, Amount: 2, Price: 100, Date: date, Trades: []order.TradeHistory{{Price: 100}}}, {Side: order.Long, Amount: 1, Price: 101, Date: date}, {Side: order.Long, Amount: 1, Price: 102, Date: date}}
			p, exp := newTestPositionTracker(t, orders...), newTestPositionTracker(t, orders...)
			d := tc.changed
			d.Exchange, d.AssetType, d.Pair, d.Date = testExchange, asset.Futures, currency.NewBTCUSDT(), date
			require.NoError(t, exp.TrackNewOrder(&d, false), "TrackNewOrder must not error without the calculator's error")
			calculator, state, former := p.PNLCalculation, p.positionState, p.GetStats()
			p.PNLCalculation = &changedPNL{change: func(calc *PNLCalculatorRequest, result *PNLResult) (*PNLResult, error) {
				if calc.CurrentPrice.Equal(decimal.NewFromInt(tc.fails)) && calc.Amount.Equal(decimal.NewFromInt(tc.part)) {
					return result, tc.err
				}
				return result, nil
			}}
			require.ErrorIs(t, p.TrackNewOrder(&d, false), tc.returned, "TrackNewOrder must return the error that the calculator's leads to")
			assert.Equal(t, state, p.positionState, "the tracker's own figures should stay as they were")
			require.Equal(t, former, p.GetStats(), "the position must stay as it was")
			assert.Equal(t, 100.0, p.longPositions[0].Trades[0].Price, "the changed order's trade should stay as it was")
			p.PNLCalculation = calculator
			require.NoError(t, p.TrackNewOrder(&d, false), "TrackNewOrder must not error for the same report once the calculator recovers")
			assert.Equal(t, describePosition(exp), describePosition(p), "the position should be as if the calculator had not failed")
		})
	}

	for i, part := range []string{"first", "second"} {
		t.Run("a calculator that keeps the history of an order whose "+part+" part it refuses", func(t *testing.T) {
			t.Parallel()
			p := newTestPositionTracker(t, order.Detail{Side: order.Long, Amount: 1, Price: 100, Date: date})
			p.pnlHistory = slices.Grow(p.pnlHistory, 2)
			var given, exp []PNLResult
			p.PNLCalculation = &changedPNL{change: func(calc *PNLCalculatorRequest, result *PNLResult) (*PNLResult, error) {
				given, exp = calc.PNLHistory, slices.Clone(calc.PNLHistory)
				if len(given) == i+1 {
					return nil, ErrNilPNLCalculator
				}
				return result, nil
			}}
			d := &order.Detail{Exchange: testExchange, AssetType: asset.Futures, Pair: currency.NewBTCUSDT(), OrderID: "1", Side: order.Short, Amount: 2, Price: 103, Date: date}
			require.ErrorIs(t, p.TrackNewOrder(d, false), ErrNilPNLCalculator, "TrackNewOrder must return the calculator's error")
			require.NoError(t, p.TrackPNLByTime(date.Add(time.Minute), 104), "TrackPNLByTime must not error")
			assert.Equal(t, exp, given, "the history that the calculator was given should stay as it was")
		})
	}

	t.Run("a first order that the caller does not call the first", func(t *testing.T) {
		t.Parallel()
		p := newTestPositionTracker(t)
		d := &order.Detail{Exchange: testExchange, AssetType: asset.Futures, Pair: currency.NewBTCUSDT(), OrderID: "1", Side: order.Short, Amount: 3, Price: 100, Fee: 1, Date: date}
		require.NoError(t, p.TrackNewOrder(d, false), "TrackNewOrder must not error")
		stats := p.GetStats()
		assert.Equal(t, order.Short, stats.OpeningDirection, "OpeningDirection should be the order's")
		assert.Equal(t, -1.0, stats.UnrealisedPNL.InexactFloat64(), "UnrealisedPNL should only have the order's fee")
	})

	t.Run("an order reported on the other side", func(t *testing.T) {
		t.Parallel()
		p := newTestPositionTracker(t, order.Detail{Side: order.Buy, Amount: 2, Price: 100, Date: date}, order.Detail{Side: order.Sell, Amount: 1, Price: 110, Date: date})
		d := p.longPositions[0].Copy()
		for _, r := range []struct {
			side         order.Side
			size, profit float64
		}{{order.Sell, 3, -30}, {order.Long, 1, 10}, {order.Short, 3, -30}, {order.Buy, 1, 10}} {
			d.Side = r.side
			require.NoErrorf(t, p.TrackNewOrder(&d, false), "TrackNewOrder must not error for side %s", r.side)
			stats := p.GetStats()
			assert.Equalf(t, r.size, stats.LatestSize.InexactFloat64(), "LatestSize should have the order on side %s", r.side)
			assert.Equalf(t, r.profit, stats.UnrealisedPNL.InexactFloat64(), "UnrealisedPNL should have the order on side %s", r.side)
			assert.Equalf(t, r.side, stats.OpeningDirection, "OpeningDirection should be side %s", r.side)
		}
	})

	t.Run("an order reported again as it was, or without a fee, price or amount", func(t *testing.T) {
		t.Parallel()
		p := newTestPositionTracker(t, order.Detail{Side: order.Buy, Amount: 2, Price: 100, Fee: 1, Date: date})
		former, d := p.GetStats(), p.longPositions[0].Copy()
		for i, r := range []struct {
			side               order.Side
			amount, price, fee float64
		}{{order.Buy, 2, 100, 1}, {order.Long, 2, 100, 1}, {order.Buy, 2, 100, 0}, {order.Buy, 2, 0, 1}, {order.Buy, 0, 100, 1}} {
			d.Side, d.Amount, d.Price, d.Fee = r.side, r.amount, r.price, r.fee
			require.NoErrorf(t, p.TrackNewOrder(&d, false), "TrackNewOrder must not error for report %d", i)
			stats := p.GetStats()
			require.Equalf(t, former.PNLHistory, stats.PNLHistory, "PNLHistory must stay as it was after report %d", i)
			assert.Samef(t, &former.PNLHistory[0], &stats.PNLHistory[0], "PNLHistory should not be copied for report %d", i)
		}
	})

	t.Run("an order whose fee turns into a rebate", func(t *testing.T) {
		t.Parallel()
		p := newTestPositionTracker(t, order.Detail{Side: order.Buy, Amount: 2, Price: 100, Fee: 1, Date: date, LastUpdated: date})
		given, d := p.GetStats().PNLHistory, p.longPositions[0].Copy()
		former := slices.Clone(given)
		d.Fee, d.LastUpdated = -1, date.Add(time.Minute)
		exp := []order.Detail{d.Copy()}
		for range 2 {
			require.NoError(t, p.TrackNewOrder(&d, false), "TrackNewOrder must not error")
			stats := p.GetStats()
			assert.Equal(t, exp, stats.Orders, "Orders should have the rebate, and the time of the first report that had it")
			assert.Equal(t, 1.0, stats.UnrealisedPNL.InexactFloat64(), "UnrealisedPNL should have the rebate in place of the fee")
			d.LastUpdated = date.Add(time.Hour)
		}
		assert.Equal(t, former, given, "PNLHistory should stay as GetStats returned it before the rebate")
		for i, updated := range []time.Time{{}, time.Time{}.Local()} {
			d.Fee, d.LastUpdated = float64(-2-i), updated
			before := time.Now()
			require.NoErrorf(t, p.TrackNewOrder(&d, false), "TrackNewOrder must not error for report %d without the time of its update", i)
			orders := p.GetStats().Orders
			require.Len(t, orders, 1, "Orders must still have the one order")
			assert.Equalf(t, d.Fee, orders[0].Fee, "Fee should be the rebate of report %d", i)
			assert.WithinRangef(t, orders[0].LastUpdated, before, time.Now(), "LastUpdated should be the time of report %d", i)
		}
	})

	t.Run("a calculator that rounds each Time and leaves out IsOrder", func(t *testing.T) {
		t.Parallel()
		c, err := SetupPositionTracker(&PositionTrackerSetup{Exchange: exch, Asset: item, Pair: pair, UseExchangePNLCalculation: true, PNLCalculator: new(FakePNL)})
		require.NoError(t, err, "SetupPositionTracker must not error")
		for i, side := range []order.Side{order.Long, order.Short, order.Short, order.Long} {
			d := &order.Detail{Exchange: exch, AssetType: item, Pair: pair, OrderID: strconv.Itoa(i), Side: side, Amount: float64(i + 1), Price: 100, Date: date}
			require.NoErrorf(t, c.TrackNewOrder(d, i == 0), "TrackNewOrder must not error for order %d", i)
		}
		history := c.GetStats().PNLHistory
		require.Len(t, history, 5, "PNLHistory must have an entry for each order, and two for the one that reversed the position")
		for i, at := range []time.Duration{0, 2, 3, 5, 7} {
			assert.Equalf(t, at, history[i].Time.Sub(date), "entry %d should have a time of its own", i)
			assert.Truef(t, history[i].IsOrder, "entry %d should be marked as an order's", i)
			assert.Equalf(t, i == 4, history[i].closed, "entry %d should only be marked as the one that closed the position if it is the last", i)
		}
	})

	wrapped := fmt.Errorf("out of margin: %w", ErrPositionLiquidated)
	for _, tc := range []struct {
		name          string
		result        *PNLResult
		reported, err error // the calculator's error, and the one that TrackNewOrder should return
		status        order.Status
		closed        time.Time
		fee, profit   float64 // each order's fee, and what a later price leaves open
	}{
		{"without a result", nil, ErrPositionLiquidated, ErrPositionLiquidated, order.Open, time.Time{}, 0, 6},
		{"without a time", &PNLResult{Time: time.Time{}.Local()}, ErrPositionLiquidated, nil, order.Closed, date, 0, 0},
		{"with an earlier time", &PNLResult{Time: date.Add(-time.Second)}, ErrPositionLiquidated, nil, order.Closed, date.Add(-time.Second), 0, 0},
		{"with a later time", &PNLResult{Time: date.Add(time.Second)}, ErrPositionLiquidated, nil, order.Closed, date.Add(time.Second), 0, 0},
		{"inside another error, without a result", nil, wrapped, ErrPositionLiquidated, order.Open, time.Time{}, 0, 6},
		{"inside another error, for orders with a fee", new(PNLResult), wrapped, nil, order.Closed, date, 1, 0},
	} {
		t.Run("a calculator that reports a liquidation "+tc.name, func(t *testing.T) {
			t.Parallel()
			c, err := SetupPositionTracker(&PositionTrackerSetup{Exchange: exch, Asset: item, Pair: pair, UseExchangePNLCalculation: true, PNLCalculator: &FakePNL{err: tc.reported, result: tc.result}})
			require.NoError(t, err, "SetupPositionTracker must not error")
			d := &order.Detail{Exchange: exch, AssetType: item, Pair: pair, OrderID: "1", Side: order.Long, Amount: 2, Price: 100, Fee: tc.fee, Date: date}
			require.NoError(t, c.TrackNewOrder(d, true), "TrackNewOrder must not error for the first order")
			d.OrderID = "2"
			assert.ErrorIs(t, c.TrackNewOrder(d, false), tc.err, "TrackNewOrder should only return the error if it comes without a result")
			stats := c.GetStats()
			assert.Equal(t, tc.status, stats.Status, "Status should be closed by a liquidation with a result")
			require.NotEmpty(t, stats.PNLHistory, "PNLHistory must have the first order")
			assert.Equal(t, tc.status, stats.PNLHistory[len(stats.PNLHistory)-1].Status, "Status should be the position's in the last entry too")
			assert.Equal(t, tc.closed, stats.CloseDate, "CloseDate should be the result's time, or else the order's date")
			require.NoError(t, c.TrackPNLByTime(date.Add(time.Minute), 103), "TrackPNLByTime must not error")
			assert.Equal(t, tc.profit, c.GetStats().UnrealisedPNL.InexactFloat64(), "UnrealisedPNL should be zero for a liquidated position, whose size stays")
		})
	}
}

func TestRecountFrom(t *testing.T) {
	t.Parallel()
	type report struct {
		orderID           string
		other             bool // whether it is on the opposite side to the position's first order
		amount, move, fee float64
	}
	date := time.UnixMilli(1791200000123)
	for side, other := range map[order.Side]order.Side{order.Buy: order.Sell, order.Sell: order.Buy} {
		// The orders are gap apart, with a price reading after each of them, or all have one date
		track := func(t *testing.T, reports []report, gap time.Duration) string {
			t.Helper()
			p, gain := newTestPositionTracker(t), 1.0
			if side == order.Sell {
				gain = -1
			}
			dates := make(map[string]time.Time)
			for i, r := range reports {
				orderDate, reported := dates[r.orderID]
				if !reported {
					orderDate = date.Add(time.Duration(len(dates)) * gap)
					dates[r.orderID] = orderDate
				}
				d := &order.Detail{Exchange: testExchange, AssetType: asset.Futures, Pair: currency.NewBTCUSDT(), OrderID: r.orderID, Side: side, Amount: r.amount, Price: 100 + gain*r.move, Fee: r.fee, Date: orderDate}
				if r.other {
					d.Side = other
				}
				require.NoErrorf(t, p.TrackNewOrder(d, i == 0), "TrackNewOrder must not error for report %d", i)
				if !reported && gap != 0 {
					require.NoErrorf(t, p.TrackPNLByTime(orderDate.Add(gap/2), 100+gain*5), "TrackPNLByTime must not error after report %d", i)
				}
			}
			return describePosition(p)
		}
		for _, tc := range []struct {
			name         string
			reports, now []report // the last report changes an order that is counted already
		}{
			{"the only order, resized", []report{{"1", false, 2, 0, 0}, {"1", false, 3, 0, 0}}, []report{{"1", false, 3, 0, 0}}},
			{"the only order, repriced without its fee", []report{{"1", false, 2, 0, 1}, {"1", false, 2, -2, 0}}, []report{{"1", false, 2, -2, 1}}},
			{"the only order, resized after a rebate", []report{{"1", false, 2, 0, 1}, {"1", false, 2, 0, -1}, {"1", false, 3, 0, 0}}, []report{{"1", false, 3, 0, -1}}},
			{"the last order, reducing the position by more", []report{{"1", false, 3, 0, 0}, {"2", true, 1, -2, 0}, {"2", true, 2, -2, 0}}, []report{{"1", false, 3, 0, 0}, {"2", true, 2, -2, 0}}},
			{"the last order, reversing the position at another price", []report{{"1", false, 1, 0, 0}, {"2", true, 4, -2, 0}, {"2", true, 4, -3, 0}}, []report{{"1", false, 1, 0, 0}, {"2", true, 4, -3, 0}}},
			{"the last order, closing the position that it reversed", []report{{"1", false, 1, 0, 0}, {"2", true, 4, -2, 0}, {"2", true, 1, -2, 0}}, []report{{"1", false, 1, 0, 0}, {"2", true, 1, -2, 0}}},
			{"the first order, so that the next reverses the position", []report{{"1", false, 3, 0, 1}, {"2", true, 2, -2, 1}, {"1", false, 1, 0, 0}}, []report{{"1", false, 1, 0, 1}, {"2", true, 2, -2, 1}}},
			{"the first order, resized with another fee", []report{{"1", false, 2, 0, 1}, {"2", true, 1, 1, 0}, {"1", false, 3, 0, 2}}, []report{{"1", false, 3, 0, 2}, {"2", true, 1, 1, 0}}},
			{"an order before two others", []report{{"1", false, 1, 0, 0}, {"2", false, 1, 1, 0}, {"3", true, 1, 3, 0}, {"4", false, 1, 2, 0}, {"2", false, 2, 1, 0}}, []report{{"1", false, 1, 0, 0}, {"2", false, 2, 1, 0}, {"3", true, 1, 3, 0}, {"4", false, 1, 2, 0}}},
			{"an order that closed the position for a while", []report{{"1", false, 3, 0, 0}, {"2", true, 1, 2, 0}, {"3", false, 1, -1, 0}, {"2", true, 3, 2, 0}, {"2", true, 1, 2, 0}}, []report{{"1", false, 3, 0, 0}, {"2", true, 1, 2, 0}, {"3", false, 1, -1, 0}}},
			{"an order after two at one price", []report{{"1", false, 1, 0, 0}, {"2", false, 1, 0, 0}, {"3", false, 1, 1, 0}, {"3", false, 2, 1, 0}}, []report{{"1", false, 1, 0, 0}, {"2", false, 1, 0, 0}, {"3", false, 2, 1, 0}}},
			{"an order after two that reversed the position", []report{{"1", false, 1, 0, 0}, {"2", true, 2, 1, 0}, {"3", false, 2, 2, 0}, {"4", false, 1, 3, 0}, {"4", false, 2, 3, 0}}, []report{{"1", false, 1, 0, 0}, {"2", true, 2, 1, 0}, {"3", false, 2, 2, 0}, {"4", false, 2, 3, 0}}},
			{"an order two after the one that reversed the position", []report{{"1", false, 1, 0, 0}, {"2", true, 3, 2, 0}, {"3", true, 1, 3, 0}, {"4", false, 1, 1, 0}, {"4", false, 1, 0, 0}}, []report{{"1", false, 1, 0, 0}, {"2", true, 3, 2, 0}, {"3", true, 1, 3, 0}, {"4", false, 1, 0, 0}}},
		} {
			for _, gap := range []time.Duration{0, time.Minute} {
				t.Run(fmt.Sprintf("%s, in a position opened by a %s, with orders %s apart", tc.name, side.Lower(), gap), func(t *testing.T) {
					t.Parallel()
					assert.Equal(t, track(t, tc.now, gap), track(t, tc.reports, gap), "the position should be as if each order had only been reported as it is now")
				})
			}
		}
	}

	t.Run("the first order before price readings and another order", func(t *testing.T) {
		t.Parallel()
		p := newTestPositionTracker(t, order.Detail{Side: order.Long, Amount: 2, Price: 100, Date: date}, order.Detail{Side: order.Long, Amount: 1, Price: 104, Date: date.Add(2 * time.Minute)})
		require.NoError(t, p.TrackPNLByTime(date.Add(time.Minute), 102), "TrackPNLByTime must not error between the orders")
		require.NoError(t, p.TrackPNLByTime(date.Add(3*time.Minute), 110), "TrackPNLByTime must not error after the orders")
		p.PNLCalculation = &changedPNL{change: func(calc *PNLCalculatorRequest, result *PNLResult) (*PNLResult, error) {
			assert.Equal(t, "102", calc.PreviousPrice.String(), "the calculator should be given the price before the order that it works out")
			assert.Len(t, calc.PNLHistory, 2, "the calculator should be given the entries before the order that it works out")
			return result, nil
		}}
		d := p.longPositions[0].Copy()
		d.Amount = 3
		require.NoError(t, p.recountFrom(&d, 0), "recountFrom must not error")
		type entry struct {
			at               time.Duration
			size, unrealised float64
		}
		stats := p.GetStats()
		entries := make([]entry, len(stats.PNLHistory))
		for i, r := range stats.PNLHistory {
			entries[i] = entry{r.Time.Sub(date), r.Exposure.InexactFloat64(), r.UnrealisedPNL.InexactFloat64()}
		}
		assert.Equal(t, []entry{{0, 3, 0}, {time.Minute, 3, 6}, {2 * time.Minute, 4, 16}, {3 * time.Minute, 4, 40}}, entries, "recountFrom should work out each entry again at its own time")
		assert.Equal(t, 40.0, stats.UnrealisedPNL.InexactFloat64(), "UnrealisedPNL should be that of the last price reading")
		assert.Len(t, stats.Orders, 2, "Orders should have each order once")
	})

	t.Run("orders that add up to nothing before the last", func(t *testing.T) {
		t.Parallel()
		p := newTestPositionTracker(t, order.Detail{Side: order.Long, Amount: 3, Price: 100, Fee: 1, Date: date}, order.Detail{Side: order.Short, Amount: 2, Price: 98, Date: date}, order.Detail{Side: order.Long, Amount: 1, Price: 98, Date: date}, order.Detail{Side: order.Buy, Amount: 1, Price: 99, Date: date.Add(time.Minute)})
		d := p.longPositions[0].Copy()
		d.Amount, d.Date = 1, date.Add(-time.Second)
		for _, at := range []time.Time{d.Date, date.Add(time.Second), date.Add(time.Hour)} {
			require.NoError(t, p.TrackPNLByTime(at, 101), "TrackPNLByTime must not error")
		}
		require.NoError(t, p.TrackNewOrder(&d, false), "TrackNewOrder must not error")
		stats := p.GetStats()
		assert.Equal(t, order.Open, stats.Status, "Status should be open, as the last order opens the position again")
		assert.Zero(t, stats.CloseDate, "CloseDate should be unset")
		assert.Equal(t, order.Long, stats.LatestDirection, "LatestDirection should be the last order's")
		assert.Equal(t, 1.0, stats.LatestSize.InexactFloat64(), "LatestSize should be the last order's")
		assert.Equal(t, 1.0, stats.OpeningSize.InexactFloat64(), "OpeningSize should be the last order's")
		assert.Equal(t, 99.0, stats.OpeningPrice.InexactFloat64(), "OpeningPrice should be the last order's")
		assert.Equal(t, date, stats.OpeningDate, "OpeningDate should stay the date that the first order was first reported with")
		assert.Equal(t, 2.0, stats.UnrealisedPNL.InexactFloat64(), "UnrealisedPNL should be the last order's at the last price")
		assert.Zero(t, stats.RealisedPNL.InexactFloat64(), "RealisedPNL should be zero until the position closes")
		require.Len(t, p.longPositions, 3, "each order on the long side must be stored")
		closing := p.longPositions[1].Copy()
		for _, r := range []struct {
			d             order.Detail
			fee, realised float64
		}{{d, 1, -3}, {d, 3, -5}, {closing, 2, -7}, {closing, 1, -6}, {d, -2, -1}} {
			r.d.Fee = r.fee
			require.NoErrorf(t, p.TrackNewOrder(&r.d, false), "TrackNewOrder must not error for a fee of %v", r.fee)
			assert.Equal(t, r.realised, p.GetRealisedPNL().InexactFloat64(), "GetRealisedPNL should keep the loss and fees of the orders before the last")
			history := p.GetStats().PNLHistory
			require.Len(t, history, 8, "PNLHistory must have five entries of orders, as one reversed the position, and the three price readings")
			for i, exp := range map[int][2]float64{0: {0, 3}, 4: {r.realised, 0}, 5: {r.realised, 0}, 7: {0, 2}} {
				assert.Equalf(t, exp, [2]float64{history[i].RealisedPNL.InexactFloat64(), history[i].UnrealisedPNL.InexactFloat64()}, "entry %d should have the realised profit only while the position was closed, and the open profit at its price", i)
				assert.Equalf(t, i == 4, history[i].IsOrder, "entry %d should only be an order's if it closed the position", i)
			}
		}

		for _, amount := range []float64{1, 2} {
			d = order.Detail{Exchange: testExchange, AssetType: asset.Futures, Pair: currency.NewBTCUSDT(), OrderID: "4", Side: order.Long, Amount: amount, Price: 97, Date: date.Add(time.Hour)}
			require.NoErrorf(t, p.TrackNewOrder(&d, false), "TrackNewOrder must not error for an order of %v", amount)
			stats = p.GetStats()
			assert.Equal(t, order.Buy, stats.OpeningDirection, "OpeningDirection should stay that of the order that opened the position again")
			assert.Equal(t, 1.0, stats.OpeningSize.InexactFloat64(), "OpeningSize should stay that of the order that opened the position again")
			assert.Equal(t, 99.0, stats.OpeningPrice.InexactFloat64(), "OpeningPrice should stay that of the order that opened the position again")
			assert.Equal(t, -2*(1+amount), stats.UnrealisedPNL.InexactFloat64(), "UnrealisedPNL should leave out the fee paid before the position closed")
		}
		first, calculator := p.longPositions[0].Copy(), p.PNLCalculation
		p.PNLCalculation = &FakePNL{err: ErrNilPNLCalculator}
		d.Fee = 1
		require.NoError(t, p.TrackNewOrder(&d, false), "TrackNewOrder must not need the calculator for the fee of an order after the last close")
		require.NoError(t, p.TrackNewOrder(&first, false), "TrackNewOrder must not need the calculator for an order reported again as it was")
		assert.Equal(t, -7.0, p.GetStats().UnrealisedPNL.InexactFloat64(), "UnrealisedPNL should have the new fee taken off")
		p.PNLCalculation = calculator
		d.OrderID, d.Side, d.Amount = "5", order.Sell, 5
		require.NoError(t, p.TrackNewOrder(&d, false), "TrackNewOrder must not error for an order that reverses the position")
		assert.Len(t, p.GetStats().PNLHistory, 10, "PNLHistory should keep the entries from before the position closed")
	})

	t.Run("an order that reverses the position for a while", func(t *testing.T) {
		t.Parallel()
		p := newTestPositionTracker(t, order.Detail{Side: order.Buy, Amount: 3, Price: 100, Date: date}, order.Detail{Side: order.Sell, Amount: 1, Price: 101, Date: date}, order.Detail{Side: order.Sell, Amount: 1, Price: 102, Date: date})
		require.NoError(t, p.TrackPNLByTime(date.Add(5), 107), "TrackPNLByTime must not error")
		d := p.shortPositions[0].Copy()
		for _, r := range []struct {
			amount, profit float64
			at             []time.Duration
		}{{4, -14, []time.Duration{0, 2, 3, 4, 5}}, {1, 7, []time.Duration{0, 2, 4, 5}}} {
			d.Amount = r.amount
			require.NoErrorf(t, p.TrackNewOrder(&d, false), "TrackNewOrder must not error for an amount of %v", r.amount)
			stats := p.GetStats()
			at := make([]time.Duration, len(stats.PNLHistory))
			for i := range stats.PNLHistory {
				at[i] = stats.PNLHistory[i].Time.Sub(date)
			}
			assert.Equalf(t, r.at, at, "the entries after the order should keep their times for an amount of %v", r.amount)
			assert.Equalf(t, r.profit, stats.UnrealisedPNL.InexactFloat64(), "UnrealisedPNL should be that of the price reading for an amount of %v", r.amount)
		}
	})

	t.Run("an order reported with an earlier date, after price readings", func(t *testing.T) {
		t.Parallel()
		p := newTestPositionTracker(t, order.Detail{Side: order.Buy, Amount: 3, Price: 100, Date: date}, order.Detail{Side: order.Sell, Amount: 1, Price: 105, Date: date.Add(time.Minute)}, order.Detail{Side: order.Buy, Amount: 1, Price: 104, Date: date.Add(time.Hour)})
		for _, at := range []time.Time{date, date.Add(time.Second), date.Add(2 * time.Second)} {
			require.NoErrorf(t, p.TrackPNLByTime(at, 101), "TrackPNLByTime must not error at %s", at)
		}
		d := p.longPositions[1].Copy()
		d.Amount, d.Date = 2, date.Add(-time.Second)
		require.NoError(t, p.TrackNewOrder(&d, false), "TrackNewOrder must not error")
		stats := p.GetStats()
		assert.Equal(t, order.Buy, stats.OpeningDirection, "OpeningDirection should stay the first order's")
		assert.Equal(t, 3.0, stats.OpeningSize.InexactFloat64(), "OpeningSize should stay the first order's")
		assert.Equal(t, 100.0, stats.OpeningPrice.InexactFloat64(), "OpeningPrice should stay the first order's")
		require.Len(t, stats.PNLHistory, 5, "PNLHistory must have each order once and the price readings between them")
		assert.Equal(t, date.Add(time.Hour), stats.PNLHistory[4].Time, "Time should stay that of the changed order's entry")
	})

	t.Run("a calculator that says of every entry that it closed the position", func(t *testing.T) {
		t.Parallel()
		p := newTestPositionTracker(t)
		var entries []int
		p.PNLCalculation = &changedPNL{change: func(calc *PNLCalculatorRequest, result *PNLResult) (*PNLResult, error) {
			entries = append(entries, len(calc.PNLHistory))
			result.Direction, result.closed = order.ClosePosition, true
			return result, nil
		}}
		for i, r := range []struct {
			orderID                    string
			side                       order.Side
			amount, price, fee, profit float64
			entries                    []int // how many entries the calculator should be given for each part that it works out
		}{
			{"1", order.Buy, 1, 100, 0, 0, nil},
			{"2", order.Sell, 2, 101, 0, 0, []int{1, 2}},
			{"3", order.Sell, 1, 102, 0, -2, []int{3}},
			{"3", order.Sell, 1, 110, 0, -18, []int{3}},
			{"2", order.Sell, 1, 101, 0, 0, []int{1}},
			{"4", order.Buy, 3, 108, 0, 0, []int{1, 2}},
			{"3", order.Sell, 1, 110, 1, 0, nil},
		} {
			entries = nil
			d := &order.Detail{Exchange: testExchange, AssetType: asset.Futures, Pair: currency.NewBTCUSDT(), OrderID: r.orderID, Side: r.side, Amount: r.amount, Price: r.price, Fee: r.fee, Date: date}
			require.NoErrorf(t, p.TrackNewOrder(d, i == 0), "TrackNewOrder must not error for report %d", i)
			stats := p.GetStats()
			assert.Equalf(t, r.profit, stats.UnrealisedPNL.InexactFloat64(), "UnrealisedPNL should be right after report %d", i)
			assert.Equalf(t, stats.LatestDirection.IsLong(), stats.OpeningDirection.IsLong(), "OpeningDirection should be that of the position after report %d", i)
			assert.Equalf(t, r.entries, entries, "the calculator should be given the entries since the position last closed for report %d", i)
			assert.Truef(t, slices.ContainsFunc(stats.PNLHistory, func(e PNLResult) bool { return e.orderID == r.orderID && e.Fee.InexactFloat64() == r.fee }), "the order's entry should have its fee after report %d", i)
		}
	})
}

func TestSinceClosed(t *testing.T) {
	t.Parallel()
	opened, closed := PNLResult{IsOrder: true}, PNLResult{IsOrder: true, closed: true}
	for _, tc := range []struct {
		name    string
		history []PNLResult
		exp     int // how many of the last entries should be returned
	}{
		{"no entries", nil, 0},
		{"a position that has not closed", []PNLResult{opened, opened}, 2},
		{"a closed position", []PNLResult{opened, closed}, 0},
		{"a position opened again after two closes", []PNLResult{opened, closed, opened, closed, opened, opened}, 2},
		{"a reversal whose first entry has the direction of a close", []PNLResult{opened, {IsOrder: true, Direction: order.ClosePosition}, opened}, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			history := append(make([]PNLResult, 0, 10), tc.history...)
			entries := sinceClosed(history)
			assert.Equal(t, append([]PNLResult{}, tc.history[len(tc.history)-tc.exp:]...), entries, "sinceClosed should return the entries after the last close")
			assert.Equal(t, tc.exp, cap(entries), "sinceClosed should leave no room to add to the history")
		})
	}
}

func TestAddOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		latest, side      order.Side
		size, amount, exp float64
		expDirection      order.Side
	}{
		{"a first buy", order.Buy, order.Buy, 0, 2, 2, order.Long},
		{"a first sell", order.Sell, order.Sell, 0, 2, 2, order.Short},
		{"a buy on a long position", order.Long, order.Buy, 0.1, 0.2, 0.3, order.Long},
		{"a sell on a short position", order.Short, order.Sell, 0.1, 0.2, 0.3, order.Short},
		{"a sell that reduces a long position", order.Long, order.Sell, 3, 1, 2, order.Long},
		{"a buy that reduces a short position", order.Short, order.Buy, 3, 1, 2, order.Short},
		{"a sell that reverses a long position", order.Long, order.Sell, 1, 3, 2, order.Short},
		{"a buy that reverses a short position", order.Short, order.Buy, 1, 3, 2, order.Long},
		{"a sell that closes a long position", order.Long, order.Sell, 3, 3, 0, order.ClosePosition},
		{"a buy that closes a short position", order.Short, order.Buy, 3, 3, 0, order.ClosePosition},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			former := order.Detail{OrderID: "former"}
			p := &PositionTracker{exposure: decimal.MustFromFloat(tc.size), latestDirection: tc.latest, longPositions: []order.Detail{former}, shortPositions: []order.Detail{former}}
			d := &order.Detail{Side: tc.side, Amount: tc.amount, Trades: []order.TradeHistory{{Price: 100}}}
			p.addOrder(d)
			assert.Equal(t, tc.exp, p.exposure.InexactFloat64(), "addOrder should add the amount on the order's side")
			assert.Equal(t, tc.expDirection, p.latestDirection, "addOrder should set the direction of the net size")
			stored, other := p.longPositions, p.shortPositions
			if tc.side.IsShort() {
				stored, other = other, stored
			}
			assert.Equal(t, []order.Detail{former}, other, "addOrder should leave the other side's orders")
			require.Equal(t, []order.Detail{former, *d}, stored, "addOrder must store the order after the others on its side")
			d.Trades[0].Price = 1
			assert.Equal(t, 100.0, stored[1].Trades[0].Price, "addOrder should store a copy of the order")
		})
	}
}

func TestCountOrder(t *testing.T) {
	t.Parallel()
	p, date := newTestPositionTracker(t), time.UnixMilli(1791200000123)
	var calculated []time.Duration
	p.PNLCalculation = &changedPNL{change: func(calc *PNLCalculatorRequest, result *PNLResult) (*PNLResult, error) {
		calculated = append(calculated, calc.Time.Sub(date))
		return result, nil
	}}
	for i, r := range []struct {
		side                                order.Side
		amount, price, size, opened, profit float64
		direction                           order.Side
		closed                              time.Time
	}{
		{order.Buy, 2, 100, 2, 100, 0, order.Long, time.Time{}},
		{order.Sell, 1, 110, 1, 100, 10, order.Long, time.Time{}},
		{order.Sell, 3, 120, 2, 100, 0, order.Short, time.Time{}},
		{order.Buy, 2, 115, 0, 100, 0, order.ClosePosition, date},
		{order.Buy, 1, 90, 1, 90, 0, order.Long, time.Time{}},
	} {
		d := &order.Detail{OrderID: strconv.Itoa(i), Side: r.side, Amount: r.amount, Price: r.price, Date: date}
		require.NoErrorf(t, p.countOrder(d, date.Add(time.Duration(3*i))), "countOrder must not error for order %d", i)
		stats := p.GetStats()
		assert.Equalf(t, r.size, stats.LatestSize.InexactFloat64(), "LatestSize should have order %d added", i)
		assert.Equalf(t, r.direction, stats.LatestDirection, "LatestDirection should be right after order %d", i)
		assert.Equalf(t, r.profit, stats.UnrealisedPNL.InexactFloat64(), "UnrealisedPNL should be right after order %d", i)
		assert.Equalf(t, r.opened, stats.OpeningPrice.InexactFloat64(), "OpeningPrice should be that of the order that opened the position, after order %d", i)
		assert.Equalf(t, r.closed, stats.CloseDate, "CloseDate should only be set while the position is closed, after order %d", i)
		assert.Equalf(t, r.size == 0, stats.Status == order.Closed, "Status should only be closed while there is no position, after order %d", i)
	}
	assert.Equal(t, [2]int{3, 2}, [2]int{len(p.longPositions), len(p.shortPositions)}, "each order should be stored on its side")
	stats := p.GetStats()
	assert.Equal(t, 1.0, stats.OpeningSize.InexactFloat64(), "OpeningSize should be that of the order that opened the position again")
	assert.Equal(t, date, stats.OpeningDate, "OpeningDate should be the first order's")
	at, directions := make([]time.Duration, len(stats.PNLHistory)), make([]order.Side, len(stats.PNLHistory))
	for i := range stats.PNLHistory {
		at[i], directions[i] = stats.PNLHistory[i].Time.Sub(date), stats.PNLHistory[i].Direction
	}
	assert.Equal(t, []time.Duration{0, 3, 6, 7, 9, 12}, at, "each order's entry should be at the time given for it, and the order that reversed the position should have a second one right after it")
	assert.Equal(t, []time.Duration{3, 6, 7, 9}, calculated, "the calculator should be given the time of each entry but those of the orders that opened the position")
	assert.Equal(t, []order.Side{order.Buy, order.Long, order.Long, order.Short, order.ClosePosition, order.Buy}, directions, "an entry should have the direction of the position that its order opened, changed or reversed, or ClosePosition if the order closed it")

	t.Run("a close before the last price readings, with a calculator that leaves an open profit and size", func(t *testing.T) {
		t.Parallel()
		p := newTestPositionTracker(t, order.Detail{Side: order.Long, Amount: 2, Price: 100, Date: date})
		for i := range 2 {
			require.NoErrorf(t, p.TrackPNLByTime(date.Add(time.Duration(i+1)*time.Hour), 103), "TrackPNLByTime must not error for reading %d", i)
		}
		p.PNLCalculation = &changedPNL{change: func(_ *PNLCalculatorRequest, result *PNLResult) (*PNLResult, error) {
			result.UnrealisedPNL, result.Exposure = decimal.NewFromInt(9), decimal.NewFromInt(1)
			return result, nil
		}}
		require.NoError(t, p.countOrder(&order.Detail{OrderID: "1", Side: order.Short, Amount: 2, Price: 105, Date: date}, date.Add(time.Minute)), "countOrder must not error")
		stats := p.GetStats()
		require.Len(t, stats.PNLHistory, 4, "PNLHistory must have both orders and the price readings")
		assert.Equal(t, order.Long, stats.PNLHistory[0].Direction, "Direction should stay that of the order that opened the position")
		assert.Equal(t, order.Open, stats.PNLHistory[0].Status, "Status should stay open before the close")
		for i, r := range stats.PNLHistory[1:] {
			assert.Equalf(t, order.ClosePosition, r.Direction, "Direction should be that of a closed position in entry %d from the close on", i)
			assert.Equalf(t, order.Closed, r.Status, "Status should be closed in entry %d from the close on", i)
			assert.Equalf(t, [3]float64{10, 0, 0}, [3]float64{r.RealisedPNL.InexactFloat64(), r.UnrealisedPNL.InexactFloat64(), r.Exposure.InexactFloat64()}, "the profit should be realised and nothing be left open in entry %d from the close on", i)
			assert.Equalf(t, i == 0, r.closed, "only the closing order should be marked, in entry %d from the close on", i)
		}
	})

	for _, tc := range []struct {
		name   string
		amount float64
		err    error
	}{
		{"reduces the position", 1, nil},
		{"reverses the position", 3, nil},
		{"finds the position liquidated", 1, ErrPositionLiquidated},
	} {
		t.Run("a calculator that returns an entry of the history that it was given, for an order that "+tc.name, func(t *testing.T) {
			t.Parallel()
			p := newTestPositionTracker(t, order.Detail{Side: order.Long, Amount: 2, Price: 100, Date: date})
			for i := range 2 {
				require.NoErrorf(t, p.TrackPNLByTime(date.Add(time.Duration(i+1)*time.Second), 103), "TrackPNLByTime must not error for reading %d", i)
			}
			var given []PNLResult
			p.PNLCalculation = &changedPNL{change: func(calc *PNLCalculatorRequest, _ *PNLResult) (*PNLResult, error) {
				if given == nil {
					given = calc.PNLHistory
				}
				require.Greater(t, len(calc.PNLHistory), 1, "the calculator must be given the entries before the order")
				return &calc.PNLHistory[1], tc.err
			}}
			exp := slices.Clone(p.pnlHistory)
			require.NoError(t, p.countOrder(&order.Detail{OrderID: "1", Side: order.Short, Amount: tc.amount, Price: 105, Date: date.Add(time.Minute)}, date.Add(time.Minute)), "countOrder must not error")
			assert.Equal(t, exp, given, "the history that the calculator was given should stay as it was")
			exp = slices.Clone(p.pnlHistory)
			given = append(given, PNLResult{})
			require.Len(t, given, 4, "the calculator must be able to add to the history that it was given")
			assert.Equal(t, exp, p.pnlHistory, "the position's own history should not take what the calculator adds")
		})
	}

	for _, amount := range []float64{1, 3} {
		t.Run(fmt.Sprintf("an entry without a time, for an order of %v that follows one of 2", amount), func(t *testing.T) {
			t.Parallel()
			p := newTestPositionTracker(t, order.Detail{Side: order.Long, Amount: 2, Price: 100, Date: date})
			assert.ErrorIs(t, p.countOrder(&order.Detail{OrderID: "1", Side: order.Short, Amount: amount, Price: 105, Date: date}, time.Time{}), errTimeUnset, "countOrder should refuse an entry without a time")
		})
	}

	t.Run("an order after a liquidation", func(t *testing.T) {
		t.Parallel()
		p := newTestPositionTracker(t, order.Detail{Side: order.Long, Amount: 2, Price: 100, Date: date})
		p.status, p.closingDate = order.Closed, date
		err := p.countOrder(&order.Detail{OrderID: "1", Side: order.Long, Amount: 1, Price: 101, Date: date}, date)
		require.ErrorIs(t, err, ErrPositionClosed, "countOrder must refuse an order that belongs to another position")
		assert.ErrorContains(t, err, "cannot process new order 1", "countOrder should name the order that it refuses")
		stats := p.GetStats()
		assert.Equal(t, 2.0, stats.LatestSize.InexactFloat64(), "LatestSize should leave the order out")
		assert.Equal(t, date, stats.CloseDate, "CloseDate should stay the liquidation's")
	})
}

func TestUpdateFee(t *testing.T) {
	t.Parallel()
	d := decimal.NewFromInt
	reading, uneven := PNLResult{UnrealisedPNL: d(7)}, d(1).Div(d(3e8))
	for _, tc := range []struct {
		name        string
		amount, fee int64
		entries     []PNLResult
		exp         [][2]float64 // each entry's fee and profit
		expProfit   float64
	}{
		{
			"an order with one entry", 3, -2,
			[]PNLResult{{orderID: "1", Fee: d(1), UnrealisedPNL: d(9), FeesDeducted: true}, reading},
			[][2]float64{{-2, 12}, {0, 7}},
			12,
		},
		{
			"a rebate on an order that reversed the position", 5, -20,
			[]PNLResult{
				{orderID: "1", Fee: d(4), UnrealisedPNL: d(9), FeesDeducted: true},
				{orderID: "1", Fee: d(6), Exposure: d(3), UnrealisedPNL: d(9), FeesDeducted: true},
				{orderID: "2", UnrealisedPNL: d(9), FeesDeducted: true},
				reading,
			},
			[][2]float64{{-8, 21}, {-12, 39}, {0, 39}, {0, 7}},
			39,
		},
		{
			"an unchanged fee that a reversal does not split evenly", 3e8, 1,
			[]PNLResult{{orderID: "1", Fee: uneven.Mul(d(2e8))}, {orderID: "1", Fee: uneven.Mul(d(1e8)), Exposure: d(1e8), UnrealisedPNL: d(9), FeesDeducted: true}},
			[][2]float64{{uneven.Mul(d(2e8)).InexactFloat64(), 0}, {uneven.Mul(d(1e8)).InexactFloat64(), 9}},
			9,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := &PositionTracker{unrealisedPNL: d(9), feesDeducted: true}
			p.updateFee(tc.entries, d(tc.amount), d(tc.fee))
			got := make([][2]float64, len(tc.entries))
			for i, r := range tc.entries {
				got[i] = [2]float64{r.Fee.InexactFloat64(), r.UnrealisedPNL.InexactFloat64()}
			}
			assert.Equal(t, tc.exp, got, "updateFee should change the order's fee and each profit with the fees taken off")
			assert.Equal(t, tc.expProfit, p.unrealisedPNL.InexactFloat64(), "updateFee should take the change off the position's profit")
		})
	}
}

func TestSetupMultiPositionTracker(t *testing.T) {
	t.Parallel()

	_, err := SetupMultiPositionTracker(nil)
	assert.ErrorIs(t, err, errNilSetup)

	setup := &MultiPositionTrackerSetup{}
	_, err = SetupMultiPositionTracker(setup)
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	setup.Exchange = testExchange
	_, err = SetupMultiPositionTracker(setup)
	assert.ErrorIs(t, err, ErrNotFuturesAsset)

	setup.Asset = asset.Futures
	_, err = SetupMultiPositionTracker(setup)
	assert.ErrorIs(t, err, order.ErrPairIsEmpty)

	setup.Pair = currency.NewBTCUSDT()
	_, err = SetupMultiPositionTracker(setup)
	assert.ErrorIs(t, err, errEmptyUnderlying)

	setup.Underlying = currency.BTC
	_, err = SetupMultiPositionTracker(setup)
	assert.NoError(t, err)

	setup.UseExchangePNLCalculation = true
	_, err = SetupMultiPositionTracker(setup)
	assert.ErrorIs(t, err, errMissingPNLCalculationFunctions)

	setup.ExchangePNLCalculation = &FakePNL{}
	resp, err := SetupMultiPositionTracker(setup)
	assert.NoError(t, err)

	if resp.exchange != testExchange {
		t.Errorf("expected 'test' received %v", resp.exchange)
	}
}

func TestMultiPositionTrackerTrackNewOrder(t *testing.T) {
	t.Parallel()
	exch := testExchange
	item := asset.Futures
	pair := currency.NewBTCUSDT()
	setup := &MultiPositionTrackerSetup{
		Asset:                  item,
		Pair:                   pair,
		Underlying:             pair.Base,
		ExchangePNLCalculation: &FakePNL{},
	}
	_, err := SetupMultiPositionTracker(setup)
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	setup.Exchange = testExchange
	resp, err := SetupMultiPositionTracker(setup)
	assert.NoError(t, err)

	tt := time.Now()
	err = resp.TrackNewOrder(&order.Detail{
		Date:      tt,
		AssetType: item,
		Pair:      pair,
		Side:      order.Short,
		OrderID:   "1",
		Amount:    1,
	})
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	err = resp.TrackNewOrder(&order.Detail{
		Date:      tt,
		Exchange:  exch,
		AssetType: item,
		Pair:      pair,
		Side:      order.Short,
		OrderID:   "1",
		Amount:    1,
	})
	assert.NoError(t, err)

	if len(resp.positions) != 1 {
		t.Errorf("expected '1' received %v", len(resp.positions))
	}

	err = resp.TrackNewOrder(&order.Detail{
		Date:      tt,
		Exchange:  exch,
		AssetType: item,
		Pair:      pair,
		Side:      order.Short,
		OrderID:   "2",
		Amount:    1,
	})
	assert.NoError(t, err)

	if len(resp.positions) != 1 {
		t.Errorf("expected '1' received %v", len(resp.positions))
	}

	err = resp.TrackNewOrder(&order.Detail{
		Date:      tt,
		Exchange:  exch,
		AssetType: item,
		Pair:      pair,
		Side:      order.Long,
		OrderID:   "3",
		Amount:    2,
	})
	assert.NoError(t, err)

	if len(resp.positions) != 1 {
		t.Errorf("expected '1' received %v", len(resp.positions))
	}
	if resp.positions[0].status != order.Closed {
		t.Errorf("expected 'closed' received %v", resp.positions[0].status)
	}
	resp.positions[0].status = order.Open
	resp.positions = append(resp.positions, resp.positions...)
	err = resp.TrackNewOrder(&order.Detail{
		Date:      tt,
		Exchange:  exch,
		AssetType: item,
		Pair:      pair,
		Side:      order.Long,
		OrderID:   "4",
		Amount:    2,
	})
	assert.ErrorIs(t, err, errPositionDiscrepancy)

	resp.positions = []*PositionTracker{resp.positions[0]}
	resp.positions[0].status = order.Closed
	err = resp.TrackNewOrder(&order.Detail{
		Date:      tt,
		Exchange:  exch,
		AssetType: item,
		Pair:      pair,
		Side:      order.Long,
		OrderID:   "4",
		Amount:    2,
	})
	assert.NoError(t, err)

	if len(resp.positions) != 2 {
		t.Errorf("expected '2' received %v", len(resp.positions))
	}

	err = resp.TrackNewOrder(&order.Detail{
		Date:      tt,
		Exchange:  exch,
		AssetType: item,
		Pair:      pair,
		Side:      order.Long,
		OrderID:   "4",
		Amount:    2,
	})
	assert.NoError(t, err)

	if len(resp.positions) != 2 {
		t.Errorf("expected '2' received %v", len(resp.positions))
	}

	resp.positions[0].status = order.Closed
	err = resp.TrackNewOrder(&order.Detail{
		Date:      tt,
		Exchange:  exch,
		Pair:      pair,
		AssetType: asset.USDTMarginedFutures,
		Side:      order.Long,
		OrderID:   "5",
		Amount:    2,
	})
	assert.ErrorIs(t, err, errAssetMismatch)

	err = resp.TrackNewOrder(nil)
	assert.ErrorIs(t, err, common.ErrNilPointer)

	resp = nil
	err = resp.TrackNewOrder(&order.Detail{
		Date:      tt,
		Exchange:  exch,
		Pair:      pair,
		AssetType: asset.USDTMarginedFutures,
		Side:      order.Long,
		OrderID:   "5",
		Amount:    2,
	})
	assert.ErrorIs(t, err, common.ErrNilPointer)

	t.Run("a first order without a date, which a later report has", func(t *testing.T) {
		t.Parallel()
		m, err := SetupMultiPositionTracker(&MultiPositionTrackerSetup{Exchange: exch, Asset: item, Pair: pair, Underlying: pair.Base})
		require.NoError(t, err, "SetupMultiPositionTracker must not error")
		d := &order.Detail{Exchange: exch, AssetType: item, Pair: pair, OrderID: "1", Side: order.Long, Amount: 3, Price: 100, Fee: 1}
		require.ErrorIs(t, m.TrackNewOrder(d), errTimeUnset, "TrackNewOrder must refuse an order without a date")
		assert.Empty(t, m.GetPositions(), "an order that is refused should not open a position")
		d.Date = tt
		require.NoError(t, m.TrackNewOrder(d), "TrackNewOrder must not error for an order with a date")
		positions := m.GetPositions()
		require.Len(t, positions, 1, "the order must open a position")
		assert.Equal(t, -1.0, positions[0].UnrealisedPNL.InexactFloat64(), "UnrealisedPNL should only have the order's fee")
	})
}

func TestSetupPositionControllerReal(t *testing.T) {
	t.Parallel()
	pc := SetupPositionController()
	if pc.multiPositionTrackers == nil {
		t.Error("unexpected nil")
	}
}

func TestPositionControllerTrackNewOrder(t *testing.T) {
	t.Parallel()
	pc := SetupPositionController()
	err := pc.TrackNewOrder(nil)
	assert.ErrorIs(t, err, errNilOrder)

	err = pc.TrackNewOrder(&order.Detail{
		Date:      time.Now(),
		Exchange:  "hi",
		Pair:      currency.NewBTCUSDT(),
		AssetType: asset.Spot,
		Side:      order.Long,
		OrderID:   "lol",
	})
	assert.ErrorIs(t, err, ErrNotFuturesAsset)

	err = pc.TrackNewOrder(&order.Detail{
		Date:      time.Now(),
		Pair:      currency.NewBTCUSDT(),
		AssetType: asset.Futures,
		Side:      order.Long,
		OrderID:   "lol",
	})
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	err = pc.TrackNewOrder(&order.Detail{
		Exchange:  testExchange,
		Date:      time.Now(),
		Pair:      currency.NewBTCUSDT(),
		AssetType: asset.Futures,
		Side:      order.Long,
		OrderID:   "lol",
	})
	assert.NoError(t, err)

	for missing, tc := range map[string]struct {
		d   order.Detail
		err error
	}{
		"exchange order ID": {order.Detail{Date: time.Now(), Side: order.Long}, order.ErrOrderIDNotSet},
		"side":              {order.Detail{Date: time.Now(), OrderID: "lol"}, order.ErrSideIsInvalid},
		"date":              {order.Detail{Side: order.Long, OrderID: "lol"}, errTimeUnset},
	} {
		t.Run("an order without an amount or "+missing, func(t *testing.T) {
			t.Parallel()
			pc := SetupPositionController()
			tc.d.Exchange, tc.d.Pair, tc.d.AssetType = testExchange, currency.NewBTCUSDT(), asset.Futures
			assert.ErrorIs(t, pc.TrackNewOrder(&tc.d), tc.err, "an order without an amount should still need an ID, a side and a date")
		})
	}

	var pcp *PositionController
	err = pcp.TrackNewOrder(nil)
	assert.ErrorIs(t, err, common.ErrNilPointer)

	conditional := []order.Type{order.Stop, order.StopLimit, order.StopMarket, order.TakeProfit, order.TakeProfitLimit, order.TakeProfitMarket, order.TrailingStop, order.TrailingStopLimit}
	unconditional := []order.Type{order.Limit, order.Market, order.Bracket}
	for _, tc := range []struct {
		name     string
		types    []order.Type
		status   order.Status
		executed float64
		// size is the size of the position the order opens, or nothing when it opens none
		size string
		// dated is how long after the order's creation the position opens
		dated  time.Duration
		change func(*order.Detail)
		err    error
	}{
		{name: "resting", types: conditional, status: order.New},
		{name: "resting on the long side", types: conditional, status: order.New, change: func(d *order.Detail) { d.Side = order.Long }},
		{name: "resting on the sell side", types: conditional, status: order.New, change: func(d *order.Detail) { d.Side = order.Sell }},
		{name: "resting on the buy side", types: conditional, status: order.New, change: func(d *order.Detail) { d.Side = order.Buy }},
		{name: "resting without a side", types: conditional, status: order.New, change: func(d *order.Detail) { d.Side = order.UnknownSide }, err: order.ErrSideIsInvalid},
		{name: "resting without an exchange order ID", types: conditional, status: order.New, change: func(d *order.Detail) { d.OrderID, d.ClientOrderID = "", d.OrderID }, err: order.ErrOrderIDNotSet},
		{name: "resting without a date", types: conditional, status: order.New, change: func(d *order.Detail) { d.Date = time.Time{} }, err: errTimeUnset},
		{name: "triggered", types: conditional, status: order.Active, change: func(d *order.Detail) { d.TriggeredOrderID = "901" }},
		{name: "cancelled", types: conditional, status: order.Cancelled},
		{name: "closed without executions", types: conditional, status: order.Closed, change: func(d *order.Detail) { d.TriggeredOrderID = "901" }},
		{name: "partly executed", types: conditional, status: order.PartiallyFilled, executed: .5, size: "4"},
		{name: "triggered and partly executed by the order it placed", types: conditional, status: order.Active, executed: .5, change: func(d *order.Detail) { d.TriggeredOrderID = "901" }},
		{name: "triggered and partly executed by the order it placed, without its creation date", types: conditional, status: order.Active, executed: .5, change: func(d *order.Detail) { d.TriggeredOrderID, d.Date = "901", time.Time{} }},
		{name: "triggered and partly executed by the order it placed, which is being cancelled", types: conditional, status: order.PendingCancel, executed: .5, change: func(d *order.Detail) { d.TriggeredOrderID = "901" }},
		{name: "triggered and executed in full by the order it placed", types: conditional, status: order.Active, executed: 4, size: "4", dated: 2 * time.Hour, change: func(d *order.Detail) { d.TriggeredOrderID = "901" }},
		{name: "triggered and executed beyond its amount by the order it placed", types: conditional, status: order.Active, executed: 5, size: "5", dated: 2 * time.Hour, change: func(d *order.Detail) { d.TriggeredOrderID = "901" }},
		{name: "triggered for a whole position and partly executed by the order it placed", types: conditional, status: order.Active, executed: .5, change: func(d *order.Detail) { d.TriggeredOrderID, d.Amount = "901", 0 }},
		{name: "partly executed by the order it placed", types: conditional, status: order.PartiallyFilled, executed: .5, change: func(d *order.Detail) { d.TriggeredOrderID = "901" }},
		{name: "partly executed by the order it placed, without a side", types: conditional, status: order.PartiallyFilled, executed: .5, change: func(d *order.Detail) { d.TriggeredOrderID, d.Side = "901", order.UnknownSide }, err: order.ErrSideIsInvalid},
		{name: "partly executed by the order it placed, which has its number", types: conditional, status: order.PartiallyFilled, executed: .5, change: func(d *order.Detail) { d.TriggeredOrderID = d.OrderID }},
		{name: "cancelled after executing in part", types: conditional, status: order.Cancelled, executed: .5, size: "4"},
		{name: "cancelled after the order it placed executed in part", types: conditional, status: order.Cancelled, executed: .5, size: "0.5", dated: time.Hour, change: func(d *order.Detail) { d.TriggeredOrderID = "901" }},
		{name: "cancelled after the order it placed, which has its number, executed in part", types: conditional, status: order.Cancelled, executed: .5, size: "0.5", dated: time.Hour, change: func(d *order.Detail) { d.TriggeredOrderID = d.OrderID }},
		{name: "closed with executions", types: conditional, status: order.Closed, executed: 4, size: "4"},
		{name: "filled by the order it placed", types: conditional, status: order.Filled, executed: 4, size: "4", dated: time.Hour, change: func(d *order.Detail) { d.TriggeredOrderID = "901" }},
		{name: "filled by the order it placed, without a close time", types: conditional, status: order.Filled, executed: 4, size: "4", dated: 2 * time.Hour, change: func(d *order.Detail) { d.TriggeredOrderID, d.CloseTime = "901", time.Time{} }},
		{name: "partly filled without an executed amount", types: conditional, status: order.PartiallyFilled, size: "4"},
		{name: "filled without an executed amount", types: conditional, status: order.Filled, size: "4", dated: time.Hour, change: func(d *order.Detail) { d.TriggeredOrderID = "901" }},
		{name: "filled without any time but its creation", types: conditional, status: order.Filled, size: "4", change: func(d *order.Detail) {
			d.TriggeredOrderID, d.CloseTime, d.LastUpdated = "901", time.Time{}, time.Time{}
		}},
		{name: "resting", types: unconditional, status: order.New, size: "4"},
		{name: "cancelled without an executed or remaining amount", types: unconditional, status: order.Cancelled, size: "4"},
		{name: "cancelled with its whole amount remaining", types: unconditional, status: order.Cancelled, size: "4", change: func(d *order.Detail) { d.RemainingAmount = 4 }},
	} {
		for _, oType := range tc.types {
			t.Run(tc.name+" "+oType.Lower(), func(t *testing.T) {
				t.Parallel()
				pc := SetupPositionController()
				created := time.Now()
				d := &order.Detail{Exchange: testExchange, Date: created, LastUpdated: created.Add(2 * time.Hour), Pair: currency.NewBTCUSDT(), AssetType: asset.Futures, Side: order.Short, OrderID: "900", ClientOrderID: "client-900", Type: oType, Status: tc.status, Amount: 4, ExecutedAmount: tc.executed}
				if tc.status.IsInactive() {
					d.CloseTime = created.Add(time.Hour)
				}
				if tc.change != nil {
					tc.change(d)
				}
				given := d.CopyToPointer()
				require.ErrorIs(t, pc.TrackNewOrder(d), tc.err, "TrackNewOrder must refuse only an order whose executions it could not track")
				assert.Equal(t, given, d, "the caller's order should be left as it was")
				positions, err := pc.GetPositionsForExchange(testExchange, asset.Futures, currency.NewBTCUSDT())
				if tc.size == "" {
					require.ErrorIs(t, err, ErrPositionNotFound, "an order that does not count yet must open no position")
					return
				}
				require.NoError(t, err, "GetPositionsForExchange must not error")
				require.Len(t, positions, 1, "a tracked order must open a position")
				assert.Equal(t, tc.size, positions[0].LatestSize.String(), "the position should have the size of the order, or what the one it placed executed")
				assert.Equal(t, tc.size, positions[0].OpeningSize.String(), "the position should open with that size")
				assert.Equal(t, created.Add(tc.dated), positions[0].OpeningDate, "the position should open when the stop ends or was last updated, if another order executes it")
				require.Len(t, positions[0].Orders, 1, "the position must have the order")
				tracked := positions[0].Orders[0]
				assert.Equal(t, positions[0].OpeningDate, tracked.Date, "the tracked order should have the date on which the position opened")
				assert.Equal(t, cmp.Or(given.TriggeredOrderID, "900"), tracked.OrderID, "an order that placed another should be tracked by the ID of the one it placed")
				assert.Equal(t, given.TriggeredOrderID, tracked.TriggeredOrderID, "the tracked order should name the one it placed")
				assert.Equal(t, "client-900", tracked.ClientOrderID, "the tracked order should keep its client order ID")
				assert.Equal(t, oType, tracked.Type, "the tracked order should keep its type")
				assert.Equal(t, tc.status, tracked.Status, "the tracked order should keep its status")
				assert.Equal(t, tc.executed, tracked.ExecutedAmount, "the tracked order should keep its executed amount")
			})
		}
	}

	for _, tc := range []struct {
		name       string
		stopType   order.Type
		stopAmount float64
		stopFirst  bool
	}{
		{name: "the placed order reported first", stopType: order.StopMarket, stopAmount: 4},
		{name: "the stop reported first", stopType: order.StopMarket, stopAmount: 4, stopFirst: true},
		{name: "a stop for the whole position reported last", stopType: order.StopMarket},
		{name: "a stop for the whole position reported first", stopType: order.StopMarket, stopFirst: true},
		{name: "a take profit reported first", stopType: order.TakeProfitMarket, stopAmount: 4, stopFirst: true},
		{name: "a trailing stop reported first", stopType: order.TrailingStop, stopAmount: 4, stopFirst: true},
	} {
		t.Run("a stop and the order it placed close one position, "+tc.name, func(t *testing.T) {
			t.Parallel()
			pc := SetupPositionController()
			entry := order.Detail{Exchange: testExchange, Date: time.Now(), Pair: currency.NewBTCUSDT(), AssetType: asset.Futures, Side: order.Long, OrderID: "900", Type: order.Limit, Status: order.Filled, Price: 100, Amount: 4, ExecutedAmount: 4}
			stop := entry
			stop.OrderID, stop.Type, stop.Side, stop.Status, stop.Price, stop.Amount, stop.ExecutedAmount = "algo-7", tc.stopType, order.Short, order.New, 0, tc.stopAmount, 0
			finished := stop
			finished.TriggeredOrderID, finished.Status, finished.ExecutedAmount, finished.CloseTime = "901", order.Closed, 4, entry.Date.Add(time.Hour)
			placed := entry
			placed.OrderID, placed.Type, placed.Side, placed.Date = "901", order.Market, order.Short, entry.Date.Add(time.Minute)
			closed := placed.Date
			if tc.stopFirst {
				closed = finished.CloseTime
			}
			require.NoError(t, pc.TrackNewOrder(&entry), "TrackNewOrder must not error for the order that opens the position")
			require.NoError(t, pc.TrackNewOrder(&stop), "TrackNewOrder must not error for the resting stop")
			positions, err := pc.GetPositionsForExchange(testExchange, asset.Futures, currency.NewBTCUSDT())
			require.NoError(t, err, "GetPositionsForExchange must not error")
			require.Len(t, positions, 1, "the resting stop must open no position")
			assert.Equal(t, order.Open, positions[0].Status, "the resting stop should leave the position open")
			assert.Equal(t, "4", positions[0].LatestSize.String(), "the resting stop should leave the position's size")
			assert.Len(t, positions[0].Orders, 1, "the resting stop should not count among the position's orders")

			reports := []*order.Detail{&placed, &finished}
			if tc.stopFirst {
				slices.Reverse(reports)
			}
			for _, d := range reports {
				require.NoError(t, pc.TrackNewOrder(d), "TrackNewOrder must not error once the stop executes")
				positions, err = pc.GetPositionsForExchange(testExchange, asset.Futures, currency.NewBTCUSDT())
				require.NoError(t, err, "GetPositionsForExchange must not error")
				require.Len(t, positions, 1, "the stop's executions must count once")
				assert.Equal(t, order.Closed, positions[0].Status, "the stop's executions should close the position")
				assert.Equal(t, closed, positions[0].CloseDate, "the position should close on the date of the placed order or of the stop's end, whichever is reported first")
			}
			assert.Equal(t, "algo-7", finished.OrderID, "the caller's order should keep its ID")
			assert.Equal(t, tc.stopAmount, finished.Amount, "the caller's order should keep its amount")
		})
	}

	for _, tc := range []struct {
		name string
		next order.Detail
	}{
		{name: "the order it placed", next: order.Detail{OrderID: "901", Type: order.Limit, Status: order.PartiallyFilled, ExecutedAmount: 5}},
		{name: "its own end", next: order.Detail{OrderID: "algo-7", TriggeredOrderID: "901", Type: order.StopLimit, Status: order.Closed, ExecutedAmount: 8}},
	} {
		t.Run("a stop that has executed as much as the position so far still reverses it, followed by "+tc.name, func(t *testing.T) {
			t.Parallel()
			pc := SetupPositionController()
			for _, d := range []order.Detail{
				{OrderID: "900", Type: order.Limit, Side: order.Long, Status: order.Filled, Amount: 4, ExecutedAmount: 4},
				{OrderID: "algo-7", TriggeredOrderID: "901", Type: order.StopLimit, Side: order.Short, Status: order.Active, Amount: 8, ExecutedAmount: 4},
			} {
				d.Exchange, d.AssetType, d.Pair, d.Price, d.Date = testExchange, asset.Futures, currency.NewBTCUSDT(), 100, time.Now()
				require.NoError(t, pc.TrackNewOrder(&d), "TrackNewOrder must not error")
			}
			d := tc.next
			d.Exchange, d.AssetType, d.Pair, d.Side, d.Amount, d.Price, d.Date = testExchange, asset.Futures, currency.NewBTCUSDT(), order.Short, 8, 100, time.Now()
			require.NoError(t, pc.TrackNewOrder(&d), "TrackNewOrder must not error for the next report")
			p, err := pc.GetOpenPosition(testExchange, asset.Futures, currency.NewBTCUSDT())
			require.NoError(t, err, "GetOpenPosition must find the reversed position")
			assert.Equal(t, order.Short, p.LatestDirection, "the position should be short")
			assert.Equal(t, "4", p.LatestSize.String(), "the position should have what the sell of 8 leaves of the long position of 4")
		})
	}

	for _, tc := range []struct {
		name    string
		reports []order.Detail
	}{
		{name: "an order that fills although its cancellation was accepted", reports: []order.Detail{
			{OrderID: "900", Side: order.Long, Status: order.New, Amount: 4, RemainingAmount: 4},
			{OrderID: "900", Side: order.Long, Status: order.Cancelled, Amount: 4, RemainingAmount: 4},
			{OrderID: "900", Side: order.Long, Status: order.Filled, Amount: 4, ExecutedAmount: 4},
		}},
		{name: "a cancelled order beside one resting on the other side", reports: []order.Detail{
			{OrderID: "900", Side: order.Long, Status: order.Filled, Amount: 4, ExecutedAmount: 4},
			{OrderID: "901", Side: order.Long, Status: order.New, Amount: 4, RemainingAmount: 4},
			{OrderID: "902", Side: order.Short, Status: order.New, Amount: 4, RemainingAmount: 4},
			{OrderID: "901", Side: order.Long, Status: order.Cancelled, Amount: 4, RemainingAmount: 4},
		}},
		{name: "orders on both sides amended to smaller amounts", reports: []order.Detail{
			{OrderID: "900", Side: order.Long, Status: order.New, Amount: 10, RemainingAmount: 10},
			{OrderID: "901", Side: order.Short, Status: order.New, Amount: 6, RemainingAmount: 6},
			{OrderID: "900", Side: order.Long, Status: order.New, Amount: 8, RemainingAmount: 8},
			{OrderID: "901", Side: order.Short, Status: order.New, Amount: 4, RemainingAmount: 4},
		}},
		{name: "an order that has no amount before it executes", reports: []order.Detail{
			{OrderID: "900", Side: order.Long, Status: order.New, RemainingAmount: 4},
			{OrderID: "900", Side: order.Long, Status: order.Filled, Amount: 4, ExecutedAmount: 4},
		}},
		{name: "an order that has no amount before it executes, beside a position that then closed", reports: []order.Detail{
			{OrderID: "900", Side: order.Long, Status: order.Filled, Amount: 4, ExecutedAmount: 4},
			{OrderID: "901", Side: order.Long, Status: order.New, RemainingAmount: 4},
			{OrderID: "902", Side: order.Short, Status: order.Filled, Amount: 4, ExecutedAmount: 4},
			{OrderID: "901", Side: order.Long, Status: order.Filled, Amount: 4, ExecutedAmount: 4},
		}},
		{name: "an order whose first report has executed but has no amount", reports: []order.Detail{
			{OrderID: "900", Side: order.Long, Status: order.Filled, ExecutedAmount: 4},
			{OrderID: "900", Side: order.Long, Status: order.Filled, Amount: 4, ExecutedAmount: 4},
		}},
		{name: "a later report that has no amount", reports: []order.Detail{
			{OrderID: "900", Side: order.Long, Status: order.New, Amount: 4, RemainingAmount: 4},
			{OrderID: "900", Side: order.Long, Status: order.Filled, ExecutedAmount: 4},
		}},
	} {
		t.Run("a position stays open with "+tc.name, func(t *testing.T) {
			t.Parallel()
			pc := SetupPositionController()
			for i := range tc.reports {
				d := &tc.reports[i]
				d.Exchange, d.AssetType, d.Pair, d.Type, d.Price, d.Date = testExchange, asset.Futures, currency.NewBTCUSDT(), order.Limit, 100, time.Now()
				require.NoErrorf(t, pc.TrackNewOrder(d), "TrackNewOrder must not error for report %d", i)
			}
			p, err := pc.GetOpenPosition(testExchange, asset.Futures, currency.NewBTCUSDT())
			require.NoError(t, err, "GetOpenPosition must not error")
			assert.Equal(t, "4", p.LatestSize.String(), "the position should have the 4 held")
			assert.Equal(t, order.Long, p.LatestDirection, "the position should be long")
			last := tc.reports[len(tc.reports)-1]
			assert.True(t, slices.ContainsFunc(p.Orders, func(o order.Detail) bool {
				return o.OrderID == last.OrderID && o.Status == last.Status && o.Amount == 4 && o.ExecutedAmount == last.ExecutedAmount
			}), "the position should have the last report's order with its amount, latest execution and latest status")
		})
	}

	for _, tc := range []struct {
		entry, exit order.Side
		exitPrice   float64
	}{
		{order.Long, order.Short, 110},
		{order.Short, order.Long, 90},
	} {
		for _, status := range []order.Status{order.Cancelled, order.PartiallyCancelled, order.PartiallyFilledCancelled, order.Expired, order.Rejected, order.InsufficientBalance, order.MarketUnavailable, order.STP} {
			t.Run(fmt.Sprintf("a %s order closes a %s position by its whole amount", status, tc.entry), func(t *testing.T) {
				t.Parallel()
				pc := SetupPositionController()
				entry := order.Detail{Exchange: testExchange, Date: time.Now(), Pair: currency.NewBTCUSDT(), AssetType: asset.Futures, Side: tc.entry, OrderID: "900", Type: order.Limit, Status: order.Filled, Price: 100, Amount: 4, ExecutedAmount: 4}
				exit := entry
				exit.OrderID, exit.Side, exit.Status, exit.Price, exit.ExecutedAmount, exit.RemainingAmount, exit.Date = "901", tc.exit, status, tc.exitPrice, 1, 3, entry.Date.Add(time.Second)
				require.NoError(t, pc.TrackNewOrder(&entry), "TrackNewOrder must not error for the order that opens the position")
				require.NoError(t, pc.TrackNewOrder(&exit), "TrackNewOrder must not error for the order that closes it")
				positions, err := pc.GetPositionsForExchange(testExchange, asset.Futures, currency.NewBTCUSDT())
				require.NoError(t, err, "GetPositionsForExchange must not error")
				require.Len(t, positions, 1, "the closing order must open no position")
				p := &positions[0]
				require.NotEmpty(t, p.PNLHistory, "the position must have a history")
				assert.Equal(t, order.Closed, p.Status, "the position should be closed")
				assert.Equal(t, []string{"0", "0", "40"}, []string{p.LatestSize.String(), p.PNLHistory[len(p.PNLHistory)-1].Exposure.String(), p.RealisedPNL.String()}, "the position should have no size or exposure left, and the profit on all 4")
			})
		}
	}

	for _, tc := range []struct {
		name   string
		stop   order.Type
		amount float64
		// executed has what each report says the stop has executed or, as a negative or zero, what the order it placed has
		executed []float64
		sizes    []string
	}{
		{name: "only the stop reported", stop: order.StopLimit, amount: 4, executed: []float64{1, 1, 3}, sizes: []string{"3", "3", "1"}},
		{name: "the stop reported first", stop: order.TakeProfitLimit, amount: 6, executed: []float64{1, -1, 1, -1}, sizes: []string{"5", "2", "2", "2"}},
		{name: "the placed order reported first", stop: order.TrailingStopLimit, amount: 6, executed: []float64{0, 1, -1, 1}, sizes: []string{"2", "2", "2", "2"}},
		{name: "the placed order reported first, filled in full", stop: order.StopLimit, amount: 6, executed: []float64{-4, 4}, sizes: []string{"2", "2"}},
	} {
		for entrySide, exitSide := range map[order.Side]order.Side{order.Long: order.Short, order.Short: order.Long} {
			t.Run("a stop reduces a "+entrySide.Lower()+" position once, "+tc.name, func(t *testing.T) {
				t.Parallel()
				pc := SetupPositionController()
				entry := order.Detail{Exchange: testExchange, Date: time.Now(), Pair: currency.NewBTCUSDT(), AssetType: asset.Futures, Side: entrySide, OrderID: "900", Type: order.Limit, Status: order.Filled, Price: 100, Amount: tc.amount, ExecutedAmount: tc.amount}
				require.NoError(t, pc.TrackNewOrder(&entry), "TrackNewOrder must not error for the order that opens the position")
				var last Position
				for i, executed := range tc.executed {
					d := entry
					d.OrderID, d.Side, d.Amount, d.ExecutedAmount, d.Date = "901", exitSide, 4, math.Abs(executed), entry.Date.Add(time.Duration(i+1)*time.Second)
					switch {
					case executed > 0:
						d.OrderID, d.TriggeredOrderID, d.Type, d.Status = "algo-7", "901", tc.stop, order.Closed
					case executed == 0:
						d.Status = order.New
					case d.ExecutedAmount < d.Amount:
						d.Status = order.Cancelled
					}
					require.NoErrorf(t, pc.TrackNewOrder(&d), "TrackNewOrder must not error for report %d", i)
					positions, err := pc.GetPositionsForExchange(testExchange, asset.Futures, currency.NewBTCUSDT())
					require.NoErrorf(t, err, "GetPositionsForExchange must not error after report %d", i)
					require.Lenf(t, positions, 1, "report %d must open no position", i)
					p := positions[0]
					assert.Equalf(t, order.Open, p.Status, "the position should stay open after report %d", i)
					assert.Equalf(t, tc.sizes[i], p.LatestSize.String(), "the position should lose what the stop executed after report %d, or the placed order's amount once that is reported", i)
					assert.Equalf(t, entrySide, p.LatestDirection, "the position should keep its side after report %d", i)
					if i > 0 && executed > 0 && tc.sizes[i] == tc.sizes[i-1] {
						assert.Equalf(t, last, p, "report %d, of a stop that executed no more than is counted, should change nothing, the profit's history included", i)
					}
					last = p
					last.PNLHistory = slices.Clone(p.PNLHistory)
				}
			})
		}
	}
}

func TestGetLatestPNLSnapshot(t *testing.T) {
	t.Parallel()
	pt := PositionTracker{}
	_, err := pt.GetLatestPNLSnapshot()
	assert.ErrorIs(t, err, errNoPNLHistory)

	pnl := PNLResult{
		Time:                  time.Now(),
		UnrealisedPNL:         decimal.NewFromInt(1337),
		RealisedPNLBeforeFees: decimal.NewFromInt(1337),
	}
	pt.pnlHistory = append(pt.pnlHistory, pnl)

	result, err := pt.GetLatestPNLSnapshot()
	assert.NoError(t, err)

	if result != pt.pnlHistory[0] {
		t.Error("unexpected result")
	}
}

func TestGetRealisedPNL(t *testing.T) {
	t.Parallel()
	p := PositionTracker{}
	result := p.GetRealisedPNL()
	if !result.IsZero() {
		t.Error("expected zero")
	}
}

func TestGetStats(t *testing.T) {
	t.Parallel()

	p := &PositionTracker{}
	stats := p.GetStats()
	if len(stats.Orders) != 0 {
		t.Error("expected 0")
	}

	p.exchange = testExchange
	p.fundingRateDetails = &fundingrate.HistoricalRates{
		FundingRates: []fundingrate.Rate{
			{},
		},
	}

	stats = p.GetStats()
	if stats.Exchange != p.exchange {
		t.Errorf("expected '%v' received '%v'", p.exchange, stats.Exchange)
	}

	p = nil
	stats = p.GetStats()
	if stats != nil {
		t.Errorf("expected '%v' received '%v'", nil, stats)
	}

	date := time.Now()
	for _, tc := range []struct {
		name   string
		fee    float64 // the order's, before the change
		change func(p *PositionTracker, d *order.Detail) error
	}{
		{"the order's first fee", 0, func(p *PositionTracker, d *order.Detail) error { d.Fee = 2; return p.TrackNewOrder(d, false) }},
		{"the order's first rebate", 0, func(p *PositionTracker, d *order.Detail) error { d.Fee = -1; return p.TrackNewOrder(d, false) }},
		{"the order's fee", 1, func(p *PositionTracker, d *order.Detail) error { d.Fee = -1; return p.TrackNewOrder(d, false) }},
		{"the order's amount", 1, func(p *PositionTracker, d *order.Detail) error { d.Amount = 3; return p.TrackNewOrder(d, false) }},
		{"an order that closes the position", 1, func(p *PositionTracker, d *order.Detail) error {
			d.OrderID, d.Side, d.Date = "2", order.Short, date.Add(time.Minute)
			return p.TrackNewOrder(d, false)
		}},
		{"a price at the time of the order", 1, func(p *PositionTracker, _ *order.Detail) error { return p.TrackPNLByTime(date, 110) }},
		{"an earlier price", 1, func(p *PositionTracker, _ *order.Detail) error { return p.TrackPNLByTime(date.Add(time.Minute), 110) }},
		{"a later price", 1, func(p *PositionTracker, _ *order.Detail) error { return p.TrackPNLByTime(date.Add(3*time.Hour), 110) }},
		{"a liquidation", 1, func(p *PositionTracker, _ *order.Detail) error {
			return p.Liquidate(decimal.NewFromInt(50), date.Add(2*time.Hour))
		}},
	} {
		t.Run("a position's history stays as it was given after "+tc.name, func(t *testing.T) {
			t.Parallel()
			p, err := SetupPositionTracker(&PositionTrackerSetup{Exchange: testExchange, Asset: asset.Futures, Pair: currency.NewBTCUSDT(), Side: order.Long})
			require.NoError(t, err, "SetupPositionTracker must not error")
			d := &order.Detail{Exchange: testExchange, AssetType: asset.Futures, Pair: currency.NewBTCUSDT(), OrderID: "1", Side: order.Long, Amount: 2, Price: 100, Fee: tc.fee, Date: date}
			require.NoError(t, p.TrackNewOrder(d, true), "TrackNewOrder must not error")
			for i := range 2 {
				require.NoError(t, p.TrackPNLByTime(date.Add(time.Duration(i+1)*time.Hour), 105), "TrackPNLByTime must not error")
			}
			given := p.GetStats().PNLHistory
			exp := slices.Clone(given)
			require.NoError(t, tc.change(p, d), "the change must not error")
			assert.Equal(t, exp, given, "PNLHistory should stay as GetStats returned it")
			changed := p.GetStats().PNLHistory
			require.NotEqual(t, exp, changed, "the change must reach the position's own history")
			exp = slices.Clone(changed)
			given = append(given, PNLResult{Price: decimal.NewFromInt(1)})
			require.Len(t, given, 4, "the caller's history must take another entry")
			assert.Equal(t, exp, p.GetStats().PNLHistory, "the position's own history should not take what a caller adds to the one it was given")
		})
	}
}

func TestGetPositions(t *testing.T) {
	t.Parallel()
	p := &MultiPositionTracker{}
	positions := p.GetPositions()
	if len(positions) > 0 {
		t.Error("expected 0")
	}

	p.positions = append(p.positions, &PositionTracker{
		exchange: testExchange,
	})
	positions = p.GetPositions()
	if len(positions) != 1 {
		t.Fatal("expected 1")
	}
	if positions[0].Exchange != testExchange {
		t.Error("expected 'test'")
	}

	p = nil
	positions = p.GetPositions()
	if len(positions) > 0 {
		t.Error("expected 0")
	}
}

func TestGetPositionsForExchange(t *testing.T) {
	t.Parallel()
	c := &PositionController{}
	p := currency.NewBTCUSDT()

	_, err := c.GetPositionsForExchange("", asset.Futures, p)
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	pos, err := c.GetPositionsForExchange(testExchange, asset.Futures, p)
	assert.ErrorIs(t, err, ErrPositionNotFound)

	if len(pos) != 0 {
		t.Error("expected zero")
	}
	c.multiPositionTrackers = make(map[key.ExchangeAssetPair]*MultiPositionTracker)
	c.multiPositionTrackers[key.NewExchangeAssetPair(testExchange, asset.Futures, p)] = nil
	_, err = c.GetPositionsForExchange(testExchange, asset.Futures, p)
	require.ErrorIs(t, err, ErrPositionNotFound, "GetPositionsForExchange must return ErrPositionNotFound")

	c.multiPositionTrackers[key.NewExchangeAssetPair(testExchange, asset.Futures, p)] = nil
	_, err = c.GetPositionsForExchange(testExchange, asset.Futures, p)
	assert.ErrorIs(t, err, ErrPositionNotFound)

	_, err = c.GetPositionsForExchange(testExchange, asset.Spot, p)
	assert.ErrorIs(t, err, ErrNotFuturesAsset)

	c.multiPositionTrackers[key.NewExchangeAssetPair(testExchange, asset.Futures, p)] = &MultiPositionTracker{
		exchange: testExchange,
	}

	pos, err = c.GetPositionsForExchange(testExchange, asset.Futures, p)
	assert.NoError(t, err)

	if len(pos) != 0 {
		t.Fatal("expected zero")
	}
	c.multiPositionTrackers[key.NewExchangeAssetPair(testExchange, asset.Futures, p)] = &MultiPositionTracker{
		exchange: testExchange,
		positions: []*PositionTracker{
			{
				exchange: testExchange,
			},
		},
	}
	pos, err = c.GetPositionsForExchange(testExchange, asset.Futures, p)
	assert.NoError(t, err)

	if len(pos) != 1 {
		t.Fatal("expected 1")
	}
	if pos[0].Exchange != testExchange {
		t.Error("expected test")
	}
	c = nil
	_, err = c.GetPositionsForExchange(testExchange, asset.Futures, p)
	assert.ErrorIs(t, err, common.ErrNilPointer)
}

func TestClearPositionsForExchange(t *testing.T) {
	t.Parallel()
	c := &PositionController{}
	p := currency.NewBTCUSDT()
	err := c.ClearPositionsForExchange("", asset.Futures, p)
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	err = c.ClearPositionsForExchange(testExchange, asset.Futures, p)
	assert.ErrorIs(t, err, ErrPositionNotFound)

	c.multiPositionTrackers = make(map[key.ExchangeAssetPair]*MultiPositionTracker)
	err = c.ClearPositionsForExchange(testExchange, asset.Futures, p)
	assert.ErrorIs(t, err, ErrPositionNotFound)

	err = c.ClearPositionsForExchange(testExchange, asset.Spot, p)
	assert.ErrorIs(t, err, ErrNotFuturesAsset)

	c.multiPositionTrackers[key.NewExchangeAssetPair(testExchange, asset.Futures, p)] = &MultiPositionTracker{
		exchange:   testExchange,
		underlying: currency.DOGE,
		positions: []*PositionTracker{
			{
				exchange: testExchange,
			},
		},
	}
	err = c.ClearPositionsForExchange(testExchange, asset.Futures, p)
	require.NoError(t, err, "ClearPositionsForExchange must not error")
	if len(c.multiPositionTrackers[key.NewExchangeAssetPair(testExchange, asset.Futures, p)].positions) != 0 {
		t.Fatal("expected 0")
	}
	c = nil
	_, err = c.GetPositionsForExchange(testExchange, asset.Futures, p)
	assert.ErrorIs(t, err, common.ErrNilPointer)
}

func TestCalculateRealisedPNL(t *testing.T) {
	t.Parallel()
	result := calculateRealisedPNL(nil)
	if !result.IsZero() {
		t.Errorf("received '%v' expected '0'", result)
	}
	result = calculateRealisedPNL([]PNLResult{
		{
			IsOrder:               true,
			RealisedPNLBeforeFees: decimal.NewFromInt(1337),
		},
	})
	if !result.Equal(decimal.NewFromInt(1337)) {
		t.Errorf("received '%v' expected '1337'", result)
	}

	result = calculateRealisedPNL([]PNLResult{
		{
			IsOrder:               true,
			RealisedPNLBeforeFees: decimal.NewFromInt(1339),
			Fee:                   decimal.NewFromInt(2),
		},
		{
			IsOrder:               true,
			RealisedPNLBeforeFees: decimal.NewFromInt(2),
			Fee:                   decimal.NewFromInt(2),
		},
	})
	if !result.Equal(decimal.NewFromInt(1337)) {
		t.Errorf("received '%v' expected '1337'", result)
	}
}

func TestSetupPositionTracker(t *testing.T) {
	t.Parallel()
	p, err := SetupPositionTracker(nil)
	assert.ErrorIs(t, err, errNilSetup)

	if p != nil {
		t.Error("expected nil")
	}
	p, err = SetupPositionTracker(&PositionTrackerSetup{
		Asset: asset.Spot,
	})
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	if p != nil {
		t.Error("expected nil")
	}

	p, err = SetupPositionTracker(&PositionTrackerSetup{
		Exchange: testExchange,
		Asset:    asset.Spot,
	})
	assert.ErrorIs(t, err, ErrNotFuturesAsset)

	if p != nil {
		t.Error("expected nil")
	}

	p, err = SetupPositionTracker(&PositionTrackerSetup{
		Exchange: testExchange,
		Asset:    asset.Futures,
	})
	assert.ErrorIs(t, err, order.ErrPairIsEmpty)

	if p != nil {
		t.Error("expected nil")
	}

	cp := currency.NewBTCUSDT()
	p, err = SetupPositionTracker(&PositionTrackerSetup{
		Exchange: testExchange,
		Asset:    asset.Futures,
		Pair:     cp,
	})
	require.NoError(t, err)

	if p == nil { //nolint:staticcheck,nolintlint // SA5011 Ignore the nil warnings
		t.Fatal("expected not nil")
	}
	if p.exchange != testExchange { //nolint:staticcheck,nolintlint // SA5011 Ignore the nil warnings
		t.Error("expected test")
	}

	_, err = SetupPositionTracker(&PositionTrackerSetup{
		Exchange:                  testExchange,
		Asset:                     asset.Futures,
		Pair:                      cp,
		UseExchangePNLCalculation: true,
	})
	assert.ErrorIs(t, err, ErrNilPNLCalculator)

	p, err = SetupPositionTracker(&PositionTrackerSetup{
		Exchange:                  testExchange,
		Asset:                     asset.Futures,
		Pair:                      cp,
		UseExchangePNLCalculation: true,
		PNLCalculator:             &PNLCalculator{},
	})
	assert.NoError(t, err)

	if !p.useExchangePNLCalculation {
		t.Error("expected true")
	}
}

func TestCalculatePNL(t *testing.T) {
	t.Parallel()
	p := &PNLCalculator{}
	_, err := p.CalculatePNL(t.Context(), nil)
	assert.ErrorIs(t, err, ErrNilPNLCalculator)

	_, err = p.CalculatePNL(t.Context(), &PNLCalculatorRequest{})
	assert.ErrorIs(t, err, errCannotCalculateUnrealisedPNL)

	_, err = p.CalculatePNL(t.Context(),
		&PNLCalculatorRequest{
			OrderDirection:   order.Short,
			CurrentDirection: order.Long,
		})
	assert.ErrorIs(t, err, errCannotCalculateUnrealisedPNL)

	for _, tc := range []struct {
		name            string
		price, fee, exp int64
		expFeesDeducted bool
	}{
		{"no profit", 100, 1, 0, false},
		{"a profit without fees", 110, 0, 20, true},
		{"a profit that the fees use up", 110, 20, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := decimal.NewFromInt
			result, err := new(PNLCalculator).CalculatePNL(t.Context(), &PNLCalculatorRequest{
				OpeningDirection: order.Long, OrderDirection: order.Long, Time: time.UnixMilli(1791200000123), Amount: d(1), CurrentPrice: d(tc.price), Fee: d(tc.fee),
				PNLHistory: []PNLResult{{IsOrder: true, Price: d(100), Exposure: d(1)}},
			})
			require.NoError(t, err, "CalculatePNL must not error")
			assert.Equal(t, float64(tc.exp), result.UnrealisedPNL.InexactFloat64(), "UnrealisedPNL should be the profit without the fees")
			assert.Equal(t, tc.expFeesDeducted, result.FeesDeducted, "FeesDeducted should say whether the fees were taken off")
		})
	}
}

func TestTrackPNLByTime(t *testing.T) {
	t.Parallel()
	p := &PositionTracker{}
	err := p.TrackPNLByTime(time.Now(), 1)
	assert.NoError(t, err)

	err = p.TrackPNLByTime(time.Now(), 2)
	assert.NoError(t, err)

	if !p.latestPrice.Equal(decimal.NewFromInt(2)) {
		t.Error("expected 2")
	}
	assert.ErrorIs(t, p.TrackPNLByTime(time.Time{}, 3), errTimeUnset, "TrackPNLByTime should refuse a price without a time")
	p = nil
	err = p.TrackPNLByTime(time.Now(), 2)
	assert.ErrorIs(t, err, common.ErrNilPointer)

	date := time.UnixMilli(1791200000123)
	for _, tc := range []struct {
		name string
		sold float64
		at   time.Duration
		exp  []float64 // each entry's unrealised profit
	}{
		{"at the date of two orders", 1, 0, []float64{0, -10}},
		{"at the date of an order that reversed the position", 3, 0, []float64{0, 10, 0}},
		{"after the orders", 1, time.Millisecond, []float64{0, 10, -10}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newTestPositionTracker(t, order.Detail{Side: order.Long, Amount: 2, Price: 100, Date: date}, order.Detail{Side: order.Short, Amount: tc.sold, Price: 110, Date: date})
			require.NoError(t, c.TrackPNLByTime(date.Add(tc.at), 90), "TrackPNLByTime must not error")
			history := c.GetStats().PNLHistory
			profits := make([]float64, len(history))
			for i := range history {
				profits[i] = history[i].UnrealisedPNL.InexactFloat64()
			}
			assert.Equal(t, tc.exp, profits, "TrackPNLByTime should put the profit on the last order's entry at the order's date, and on one of its own at another time")
			assert.False(t, c.feesDeducted, "the position's profit should have no fees taken off")
		})
	}

	t.Run("at a time with a monotonic clock reading", func(t *testing.T) {
		t.Parallel()
		now := time.Now()
		later := now.Add(time.Second)
		c := newTestPositionTracker(t, order.Detail{Side: order.Long, Amount: 1, Price: 100, Date: now})
		require.NoError(t, c.TrackPNLByTime(later, 90), "TrackPNLByTime must not error")
		history := c.GetStats().PNLHistory
		require.Len(t, history, 2, "PNLHistory must have the order and the price")
		assert.Equal(t, [2]time.Time{now.Round(0), later.Round(0)}, [2]time.Time{history[0].Time, history[1].Time}, "PNLHistory should only keep the dates, which are in one order")
	})
}

func TestAddReading(t *testing.T) {
	t.Parallel()
	date := time.UnixMilli(1791200000123)
	for side, profit := range map[order.Side]float64{order.Long: -20, order.Short: 20} {
		t.Run(side.String(), func(t *testing.T) {
			t.Parallel()
			p := newTestPositionTracker(t, order.Detail{Side: side, Amount: 2, Price: 100, Date: date})
			last := &p.pnlHistory[0]
			last.RealisedPNL, last.RealisedPNLBeforeFees, last.IsLiquidated = decimal.NewFromInt(3), decimal.NewFromInt(4), true
			p.latestPrice, p.lastUpdated = decimal.NewFromInt(95), time.Time{}
			require.NoError(t, p.addReading(date.Add(time.Minute), decimal.NewFromInt(90)), "addReading must not error")
			assert.NotZero(t, p.lastUpdated, "addReading should update the position's time")
			for _, price := range []int64{95, 96} {
				require.ErrorIsf(t, p.addReading(time.Time{}, decimal.NewFromInt(price)), errTimeUnset, "addReading must refuse a reading of %d without a time", price)
			}
			require.Len(t, p.pnlHistory, 2, "the history must have the order and the reading with a time")
			reading := p.pnlHistory[1]
			assert.Equal(t, date.Add(time.Minute), reading.Time, "the reading should have its own time")
			assert.Equal(t, [3]float64{90, 2, profit}, [3]float64{reading.Price.InexactFloat64(), reading.Exposure.InexactFloat64(), reading.UnrealisedPNL.InexactFloat64()}, "the reading should have the position's size and its profit at the price")
			assert.Equal(t, [2]float64{3, 4}, [2]float64{reading.RealisedPNL.InexactFloat64(), reading.RealisedPNLBeforeFees.InexactFloat64()}, "the reading should have the realised profit of the entry before it")
			assert.True(t, reading.IsLiquidated, "the reading should be marked as liquidated if the entry before it is")
			assert.Equal(t, side, reading.Direction, "the reading should have the position's direction")
			assert.Equal(t, 95.0, p.latestPrice.InexactFloat64(), "addReading should leave the latest price, as it can add an earlier reading again")
		})
	}

	t.Run("after orders that are older than the last reading", func(t *testing.T) {
		t.Parallel()
		p := newTestPositionTracker(t, order.Detail{Side: order.Long, Amount: 1, Price: 100, Date: date})
		require.NoError(t, p.addReading(date.Add(time.Minute), decimal.NewFromInt(120)), "addReading must not error before the orders")
		for i, r := range []struct {
			side, direction      order.Side
			amount, size, profit float64
		}{{order.Short, order.Short, 3, 2, -32}, {order.Long, order.ClosePosition, 2, 0, 0}} {
			d := &order.Detail{OrderID: strconv.Itoa(i + 1), Side: r.side, Amount: r.amount, Price: 110, Date: date}
			require.NoErrorf(t, p.countOrder(d, date.Add(time.Duration(i+1)*time.Second)), "countOrder must not error for order %d", i)
			require.NoErrorf(t, p.addReading(date.Add(time.Duration(i+2)*time.Minute), decimal.NewFromInt(116)), "addReading must not error after order %d", i)
			reading := p.pnlHistory[len(p.pnlHistory)-1]
			assert.Equalf(t, r.direction, reading.Direction, "the reading should have the direction that order %d left", i)
			assert.Equalf(t, [2]float64{r.size, r.profit}, [2]float64{reading.Exposure.InexactFloat64(), reading.UnrealisedPNL.InexactFloat64()}, "the reading should have the size that order %d left, and its profit at the price", i)
		}
	})
}

func TestIsLastOrderDate(t *testing.T) {
	t.Parallel()
	date := time.UnixMilli(1791200000123)
	for _, side := range []order.Side{order.Long, order.Short} {
		t.Run(side.String(), func(t *testing.T) {
			t.Parallel()
			former := date.Add(time.Second)
			p := newTestPositionTracker(t, order.Detail{Side: order.Long, Amount: 2, Price: 100, Date: former}, order.Detail{Side: side, Amount: 1, Price: 100, Date: date})
			assert.True(t, p.isLastOrderDate(date.UTC()), "isLastOrderDate should be true for the last order's date")
			assert.False(t, p.isLastOrderDate(former), "isLastOrderDate should be false for the former order's date")
			assert.False(t, p.isLastOrderDate(former.Add(2)), "isLastOrderDate should be false for the time of the last order's entry")
			require.NoError(t, p.TrackPNLByTime(date.Add(time.Minute), 100), "TrackPNLByTime must not error")
			assert.False(t, p.isLastOrderDate(date), "isLastOrderDate should be false once a price reading is the last entry")
		})
	}
}

func TestUpdateOpenPositionUnrealisedPNL(t *testing.T) {
	t.Parallel()
	pc := SetupPositionController()

	_, err := pc.UpdateOpenPositionUnrealisedPNL("", asset.Futures, currency.NewBTCUSDT(), 2, time.Now())
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	_, err = pc.UpdateOpenPositionUnrealisedPNL("hi", asset.Futures, currency.NewBTCUSDT(), 2, time.Now())
	assert.ErrorIs(t, err, ErrPositionNotFound)

	_, err = pc.UpdateOpenPositionUnrealisedPNL("hi", asset.Spot, currency.NewBTCUSDT(), 2, time.Now())
	assert.ErrorIs(t, err, ErrNotFuturesAsset)

	err = pc.TrackNewOrder(&order.Detail{
		Date:      time.Now(),
		Exchange:  "hi",
		Pair:      currency.NewBTCUSDT(),
		AssetType: asset.Futures,
		Side:      order.Long,
		OrderID:   "lol",
		Price:     1,
		Amount:    1,
	})
	assert.NoError(t, err)

	_, err = pc.UpdateOpenPositionUnrealisedPNL("hi2", asset.Futures, currency.NewBTCUSDT(), 2, time.Now())
	assert.ErrorIs(t, err, ErrPositionNotFound)

	_, err = pc.UpdateOpenPositionUnrealisedPNL("hi", asset.PerpetualSwap, currency.NewBTCUSDT(), 2, time.Now())
	assert.ErrorIs(t, err, ErrPositionNotFound)

	_, err = pc.UpdateOpenPositionUnrealisedPNL("hi", asset.Futures, currency.NewPair(currency.BTC, currency.DOGE), 2, time.Now())
	assert.ErrorIs(t, err, ErrPositionNotFound)

	pnl, err := pc.UpdateOpenPositionUnrealisedPNL("hi", asset.Futures, currency.NewBTCUSDT(), 2, time.Now())
	assert.NoError(t, err)

	if !pnl.Equal(decimal.NewFromInt(1)) {
		t.Errorf("received '%v' expected '%v", pnl, 1)
	}

	var nilPC *PositionController
	_, err = nilPC.UpdateOpenPositionUnrealisedPNL("hi", asset.Futures, currency.NewBTCUSDT(), 2, time.Now())
	assert.ErrorIs(t, err, common.ErrNilPointer)
}

func TestSetCollateralCurrency(t *testing.T) {
	t.Parallel()
	pc := SetupPositionController()
	err := pc.SetCollateralCurrency("", asset.Spot, currency.EMPTYPAIR, currency.Code{})
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	err = pc.SetCollateralCurrency("hi", asset.Spot, currency.EMPTYPAIR, currency.Code{})
	assert.ErrorIs(t, err, ErrNotFuturesAsset)

	p := currency.NewBTCUSDT()
	pc.multiPositionTrackers = make(map[key.ExchangeAssetPair]*MultiPositionTracker)
	err = pc.SetCollateralCurrency("hi", asset.Futures, p, currency.DOGE)
	require.ErrorIs(t, err, ErrPositionNotFound)

	err = pc.SetCollateralCurrency("hi", asset.Futures, p, currency.DOGE)
	require.ErrorIs(t, err, ErrPositionNotFound)

	mapKey := key.NewExchangeAssetPair("hi", asset.Futures, p)
	pc.multiPositionTrackers[mapKey] = &MultiPositionTracker{
		exchange:       "hi",
		asset:          asset.Futures,
		pair:           p,
		orderPositions: make(map[string]*PositionTracker),
	}
	err = pc.TrackNewOrder(&order.Detail{
		Date:      time.Now(),
		Exchange:  "hi",
		Pair:      p,
		AssetType: asset.Futures,
		Side:      order.Long,
		OrderID:   "lol",
		Price:     1,
		Amount:    1,
	})
	require.NoError(t, err)

	err = pc.SetCollateralCurrency("hi", asset.Futures, p, currency.DOGE)
	require.NoError(t, err)

	if !pc.multiPositionTrackers[mapKey].collateralCurrency.Equal(currency.DOGE) {
		t.Errorf("received '%v' expected '%v'", pc.multiPositionTrackers[mapKey].collateralCurrency, currency.DOGE)
	}

	if !pc.multiPositionTrackers[mapKey].positions[0].collateralCurrency.Equal(currency.DOGE) {
		t.Errorf("received '%v' expected '%v'", pc.multiPositionTrackers[mapKey].positions[0].collateralCurrency, currency.DOGE)
	}

	var nilPC *PositionController
	err = nilPC.SetCollateralCurrency("hi", asset.Spot, currency.EMPTYPAIR, currency.Code{})
	assert.ErrorIs(t, err, common.ErrNilPointer)
}

func TestMPTUpdateOpenPositionUnrealisedPNL(t *testing.T) {
	t.Parallel()
	p := currency.NewBTCUSDT()
	pc := SetupPositionController()
	err := pc.TrackNewOrder(&order.Detail{
		Date:      time.Now(),
		Exchange:  "hi",
		Pair:      p,
		AssetType: asset.Futures,
		Side:      order.Long,
		OrderID:   "lol",
		Price:     1,
		Amount:    1,
	})
	require.NoError(t, err)

	mapKey := key.NewExchangeAssetPair("hi", asset.Futures, p)
	result, err := pc.multiPositionTrackers[mapKey].UpdateOpenPositionUnrealisedPNL(1337, time.Now())
	require.NoError(t, err)

	if result.Equal(decimal.NewFromInt(1337)) {
		t.Error("")
	}

	pc.multiPositionTrackers[mapKey].positions[0].status = order.Closed
	_, err = pc.multiPositionTrackers[mapKey].UpdateOpenPositionUnrealisedPNL(1337, time.Now())
	require.ErrorIs(t, err, ErrPositionClosed)

	pc.multiPositionTrackers[mapKey].positions = nil
	_, err = pc.multiPositionTrackers[mapKey].UpdateOpenPositionUnrealisedPNL(1337, time.Now())
	require.ErrorIs(t, err, ErrPositionNotFound)
}

func TestMPTLiquidate(t *testing.T) {
	t.Parallel()
	item := asset.Futures
	pair, err := currency.NewPairFromStrings("BTC", "1231")
	assert.NoError(t, err)

	e := &MultiPositionTracker{
		exchange:               testExchange,
		exchangePNLCalculation: &FakePNL{},
		asset:                  item,
		orderPositions:         make(map[string]*PositionTracker),
	}

	err = e.Liquidate(decimal.Zero, time.Time{})
	assert.ErrorIs(t, err, ErrPositionNotFound)

	setup := &PositionTrackerSetup{
		Pair:  pair,
		Asset: item,
	}
	_, err = SetupPositionTracker(setup)
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	setup.Exchange = "exch"
	_, err = SetupPositionTracker(setup)
	assert.NoError(t, err)

	tt := time.Now()
	err = e.TrackNewOrder(&order.Detail{
		Date:      tt,
		Exchange:  testExchange,
		Pair:      pair,
		AssetType: item,
		Side:      order.Long,
		OrderID:   "lol",
		Price:     1,
		Amount:    1,
	})
	assert.NoError(t, err)

	err = e.Liquidate(decimal.Zero, time.Time{})
	assert.ErrorIs(t, err, order.ErrCannotLiquidate)

	err = e.Liquidate(decimal.Zero, tt)
	assert.NoError(t, err)

	if e.positions[0].status != order.Liquidated {
		t.Errorf("received '%v' expected '%v'", e.positions[0].status, order.Liquidated)
	}
	if !e.positions[0].exposure.IsZero() {
		t.Errorf("received '%v' expected '%v'", e.positions[0].exposure, 0)
	}

	e = nil
	err = e.Liquidate(decimal.Zero, tt)
	assert.ErrorIs(t, err, common.ErrNilPointer)
}

func TestPositionLiquidate(t *testing.T) {
	t.Parallel()
	item := asset.Futures
	pair, err := currency.NewPairFromStrings("BTC", "1231")
	assert.NoError(t, err)

	p := &PositionTracker{
		contractPair:     pair,
		asset:            item,
		exchange:         testExchange,
		PNLCalculation:   &PNLCalculator{},
		status:           order.Open,
		openingDirection: order.Long,
	}

	tt := time.Now()
	err = p.TrackNewOrder(&order.Detail{
		Date:      tt,
		Exchange:  testExchange,
		Pair:      pair,
		AssetType: item,
		Side:      order.Long,
		OrderID:   "lol",
		Price:     1,
		Amount:    1,
	}, false)
	assert.NoError(t, err)

	err = p.Liquidate(decimal.Zero, time.Time{})
	assert.ErrorIs(t, err, order.ErrCannotLiquidate)

	err = p.Liquidate(decimal.Zero, tt)
	assert.NoError(t, err)

	if p.status != order.Liquidated {
		t.Errorf("received '%v' expected '%v'", p.status, order.Liquidated)
	}
	if !p.exposure.IsZero() {
		t.Errorf("received '%v' expected '%v'", p.exposure, 0)
	}

	p = nil
	err = p.Liquidate(decimal.Zero, tt)
	assert.ErrorIs(t, err, common.ErrNilPointer)

	date := time.UnixMilli(1791200000123)
	for _, tc := range []struct {
		name        string
		side        order.Side
		reading, at time.Duration
	}{
		{"long orders of the same date", order.Long, 0, 0},
		{"short orders of the same date", order.Short, 0, 0},
		{"the last order's entry", order.Long, 0, 2},
		{"a price reading after the orders", order.Long, time.Millisecond, time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := order.Detail{Side: tc.side, Amount: 1, Price: 100, Date: date}
			former := o
			former.Date = date.Add(-time.Millisecond)
			c, entries := newTestPositionTracker(t, former, o, o), 3
			if tc.reading != 0 {
				require.NoError(t, c.TrackPNLByTime(date.Add(tc.reading), 100), "TrackPNLByTime must not error")
				entries++
			}
			for _, other := range []time.Duration{-time.Millisecond, -1, 1} {
				assert.ErrorIsf(t, c.Liquidate(decimal.Zero, date.Add(tc.at+other)), order.ErrCannotLiquidate, "Liquidate should refuse a time %s from the latest one", other)
			}
			require.NoError(t, c.Liquidate(decimal.Zero, date.Add(tc.at).UTC()), "Liquidate must not error for the latest time")
			history := c.GetStats().PNLHistory
			require.Len(t, history, entries, "PNLHistory must have an entry for each order and price reading")
			assert.True(t, history[entries-1].IsLiquidated, "Liquidate should mark the last entry")
		})
	}
}

func TestGetOpenPosition(t *testing.T) {
	t.Parallel()
	pc := SetupPositionController()
	cp := currency.NewPair(currency.BTC, currency.PERP)
	tn := time.Now()

	_, err := pc.GetOpenPosition("", asset.Futures, cp)
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	_, err = pc.GetOpenPosition(testExchange, asset.Futures, cp)
	assert.ErrorIs(t, err, ErrPositionNotFound)

	err = pc.TrackNewOrder(&order.Detail{
		Date:      tn,
		Exchange:  testExchange,
		Pair:      cp,
		AssetType: asset.Futures,
		Side:      order.Long,
		OrderID:   "lol",
		Price:     1337,
		Amount:    1337,
	})
	assert.NoError(t, err)

	_, err = pc.GetOpenPosition(testExchange, asset.Futures, cp)
	assert.NoError(t, err)
}

func TestGetAllOpenPositions(t *testing.T) {
	t.Parallel()
	pc := SetupPositionController()

	_, err := pc.GetAllOpenPositions()
	assert.ErrorIs(t, err, ErrNoPositionsFound)

	cp := currency.NewPair(currency.BTC, currency.PERP)
	tn := time.Now()
	err = pc.TrackNewOrder(&order.Detail{
		Date:      tn,
		Exchange:  testExchange,
		Pair:      cp,
		AssetType: asset.Futures,
		Side:      order.Long,
		OrderID:   "lol",
		Price:     1337,
		Amount:    1337,
	})
	assert.NoError(t, err)

	_, err = pc.GetAllOpenPositions()
	assert.NoError(t, err)
}

func TestPCTrackFundingDetails(t *testing.T) {
	t.Parallel()
	pc := SetupPositionController()
	err := pc.TrackFundingDetails(nil)
	assert.ErrorIs(t, err, common.ErrNilPointer)

	p := currency.NewPair(currency.BTC, currency.PERP)
	rates := &fundingrate.HistoricalRates{
		Asset: asset.Futures,
		Pair:  p,
	}
	err = pc.TrackFundingDetails(rates)
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	rates.Exchange = testExchange
	err = pc.TrackFundingDetails(rates)
	assert.ErrorIs(t, err, ErrPositionNotFound)

	tn := time.Now()
	err = pc.TrackNewOrder(&order.Detail{
		Date:      tn,
		Exchange:  testExchange,
		Pair:      p,
		AssetType: asset.Futures,
		Side:      order.Long,
		OrderID:   "lol",
		Price:     1337,
		Amount:    1337,
	})
	assert.NoError(t, err)

	rates.StartDate = tn.Add(-time.Hour)
	rates.EndDate = tn
	rates.FundingRates = []fundingrate.Rate{
		{
			Time:    tn,
			Rate:    decimal.NewFromInt(1337),
			Payment: decimal.NewFromInt(1337),
		},
	}

	mapKey := key.NewExchangeAssetPair(testExchange, asset.Futures, p)
	pc.multiPositionTrackers[mapKey].orderPositions["lol"].openingDate = tn.Add(-time.Hour)
	pc.multiPositionTrackers[mapKey].orderPositions["lol"].lastUpdated = tn
	err = pc.TrackFundingDetails(rates)
	assert.NoError(t, err)
}

func TestMPTTrackFundingDetails(t *testing.T) {
	t.Parallel()
	mpt := &MultiPositionTracker{
		orderPositions: make(map[string]*PositionTracker),
	}

	err := mpt.TrackFundingDetails(nil)
	assert.ErrorIs(t, err, common.ErrNilPointer)

	cp := currency.NewPair(currency.BTC, currency.PERP)
	rates := &fundingrate.HistoricalRates{
		Asset: asset.Futures,
		Pair:  cp,
	}
	err = mpt.TrackFundingDetails(rates)
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	mpt.exchange = testExchange
	rates = &fundingrate.HistoricalRates{
		Exchange: testExchange,
		Asset:    asset.Futures,
		Pair:     cp,
	}
	err = mpt.TrackFundingDetails(rates)
	assert.ErrorIs(t, err, errAssetMismatch)

	mpt.asset = rates.Asset
	mpt.pair = cp
	err = mpt.TrackFundingDetails(rates)
	assert.ErrorIs(t, err, ErrPositionNotFound)

	tn := time.Now()
	err = mpt.TrackNewOrder(&order.Detail{
		Date:      tn,
		Exchange:  testExchange,
		Pair:      cp,
		AssetType: asset.Futures,
		Side:      order.Long,
		OrderID:   "lol",
		Price:     1337,
		Amount:    1337,
	})
	assert.NoError(t, err)

	rates.StartDate = tn.Add(-time.Hour)
	rates.EndDate = tn
	rates.FundingRates = []fundingrate.Rate{
		{
			Time:    tn,
			Rate:    decimal.NewFromInt(1337),
			Payment: decimal.NewFromInt(1337),
		},
	}
	mpt.orderPositions["lol"].openingDate = tn.Add(-time.Hour)
	mpt.orderPositions["lol"].lastUpdated = tn
	rates.Exchange = "lol"
	err = mpt.TrackFundingDetails(rates)
	assert.ErrorIs(t, err, errExchangeNameMismatch)
}

func TestPTTrackFundingDetails(t *testing.T) {
	t.Parallel()
	p := &PositionTracker{}
	err := p.TrackFundingDetails(nil)
	assert.ErrorIs(t, err, common.ErrNilPointer)

	cp := currency.NewPair(currency.BTC, currency.PERP)
	rates := &fundingrate.HistoricalRates{
		Exchange: testExchange,
		Asset:    asset.Futures,
		Pair:     cp,
	}
	err = p.TrackFundingDetails(rates)
	assert.ErrorIs(t, err, errDoesntMatch)

	p.exchange = testExchange
	p.asset = asset.Futures
	p.contractPair = cp
	err = p.TrackFundingDetails(rates)
	assert.ErrorIs(t, err, common.ErrDateUnset)

	rates.StartDate = time.Now().Add(-time.Hour)
	rates.EndDate = time.Now()
	p.openingDate = rates.StartDate
	err = p.TrackFundingDetails(rates)
	assert.ErrorIs(t, err, ErrNoPositionsFound)

	p.pnlHistory = append(p.pnlHistory, PNLResult{
		Time:                  rates.EndDate,
		UnrealisedPNL:         decimal.NewFromInt(1337),
		RealisedPNLBeforeFees: decimal.NewFromInt(1337),
		Price:                 decimal.NewFromInt(1337),
		Exposure:              decimal.NewFromInt(1337),
		Fee:                   decimal.NewFromInt(1337),
	})
	err = p.TrackFundingDetails(rates)
	assert.NoError(t, err)

	rates.FundingRates = []fundingrate.Rate{
		{
			Time:    rates.StartDate,
			Rate:    decimal.NewFromInt(1337),
			Payment: decimal.NewFromInt(1337),
		},
	}
	err = p.TrackFundingDetails(rates)
	assert.NoError(t, err)

	err = p.TrackFundingDetails(rates)
	assert.NoError(t, err)

	rates.StartDate = rates.StartDate.Add(-time.Hour)
	err = p.TrackFundingDetails(rates)
	assert.NoError(t, err)

	rates.Exchange = ""
	err = p.TrackFundingDetails(rates)
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	p = nil
	err = p.TrackFundingDetails(rates)
	assert.ErrorIs(t, err, common.ErrNilPointer)
}

func TestCheckFundingRatePrerequisites(t *testing.T) {
	t.Parallel()
	err := CheckFundingRatePrerequisites(false, false, false)
	assert.NoError(t, err)

	err = CheckFundingRatePrerequisites(true, false, false)
	assert.NoError(t, err)

	err = CheckFundingRatePrerequisites(true, true, false)
	assert.NoError(t, err)

	err = CheckFundingRatePrerequisites(true, true, true)
	assert.NoError(t, err)

	err = CheckFundingRatePrerequisites(true, false, true)
	assert.NoError(t, err)

	err = CheckFundingRatePrerequisites(false, false, true)
	assert.ErrorIs(t, err, ErrGetFundingDataRequired)

	err = CheckFundingRatePrerequisites(false, true, true)
	assert.ErrorIs(t, err, ErrGetFundingDataRequired)

	err = CheckFundingRatePrerequisites(false, true, false)
	assert.ErrorIs(t, err, ErrGetFundingDataRequired)

	t.Run("refusal names the rates requested", func(t *testing.T) {
		t.Parallel()
		assert.ErrorContains(t, CheckFundingRatePrerequisites(false, false, true), "to get full funding rates", "CheckFundingRatePrerequisites should name full funding rates when only they are requested")
		assert.ErrorContains(t, CheckFundingRatePrerequisites(false, true, false), "to get predicted funding rates", "CheckFundingRatePrerequisites should name predicted funding rates when only they are requested")
	})
}

func TestLastUpdated(t *testing.T) {
	t.Parallel()
	p := &PositionController{}
	tm, err := p.LastUpdated()
	assert.NoError(t, err)

	if !tm.IsZero() {
		t.Errorf("received '%v' expected '%v", tm, time.Time{})
	}
	p.updated = time.Now()
	tm, err = p.LastUpdated()
	assert.NoError(t, err)

	if !tm.Equal(p.updated) {
		t.Errorf("received '%v' expected '%v", tm, p.updated)
	}
	p = nil
	_, err = p.LastUpdated()
	assert.ErrorIs(t, err, common.ErrNilPointer)
}

func TestGetCurrencyForRealisedPNL(t *testing.T) {
	p := PNLCalculator{}
	code, a, err := p.GetCurrencyForRealisedPNL(asset.Spot, currency.NewPair(currency.DOGE, currency.XRP))
	if err != nil {
		t.Error(err)
	}
	if !code.Equal(currency.DOGE) {
		t.Errorf("received '%v' expected '%v", code, currency.DOGE)
	}
	if a != asset.Spot {
		t.Errorf("received '%v' expected '%v", a, asset.Spot)
	}
}

func TestCheckTrackerPrerequisitesLowerExchange(t *testing.T) {
	t.Parallel()
	_, err := checkTrackerPrerequisitesLowerExchange("", asset.Spot, currency.EMPTYPAIR)
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	upperExch := "IM UPPERCASE"
	_, err = checkTrackerPrerequisitesLowerExchange(upperExch, asset.Spot, currency.EMPTYPAIR)
	assert.ErrorIs(t, err, ErrNotFuturesAsset)

	_, err = checkTrackerPrerequisitesLowerExchange(upperExch, asset.Futures, currency.EMPTYPAIR)
	assert.ErrorIs(t, err, order.ErrPairIsEmpty)

	lowerExch, err := checkTrackerPrerequisitesLowerExchange(upperExch, asset.Futures, currency.NewBTCUSDT())
	assert.NoError(t, err)

	if lowerExch != "im uppercase" {
		t.Error("expected lowercase")
	}
}

func TestCheckOrderTrackable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		d    order.Detail
		err  error
		text string
	}{
		{name: "complete short", d: order.Detail{Side: order.Short, OrderID: "900", Date: time.Now()}},
		{name: "complete buy", d: order.Detail{Side: order.Buy, OrderID: "900", Date: time.Now()}},
		{name: "complete sell", d: order.Detail{Side: order.Sell, OrderID: "900", Date: time.Now()}},
		{name: "without a side, an exchange order ID or a date", d: order.Detail{ClientOrderID: "900"}, err: order.ErrSideIsInvalid},
		{name: "without an exchange order ID or a date", d: order.Detail{Side: order.Short, ClientOrderID: "900"}, err: order.ErrOrderIDNotSet},
		{name: "buy without an exchange order ID", d: order.Detail{Side: order.Buy, Date: time.Now()}, err: order.ErrOrderIDNotSet},
		{name: "without an exchange order ID of its own", d: order.Detail{Side: order.Short, TriggeredOrderID: "901", Date: time.Now()}, err: order.ErrOrderIDNotSet},
		{name: "without a date", d: order.Detail{Exchange: testExchange, AssetType: asset.Futures, Pair: currency.NewBTCUSDT(), Side: order.Short, OrderID: "900", ClientOrderID: "client-900", LastUpdated: time.Now()}, err: errTimeUnset, text: "for " + testExchange + " futures BTCUSDT order ID: 900 unset"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := checkOrderTrackable(&tc.d)
			require.ErrorIs(t, err, tc.err, "checkOrderTrackable must name the first thing the order lacks")
			if tc.text != "" {
				assert.ErrorContains(t, err, tc.text, "checkOrderTrackable should name the order by its exchange, asset, pair and exchange order ID")
			}
		})
	}
}
