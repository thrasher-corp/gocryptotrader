package statistics

import (
	"cmp"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/portfolio"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/portfolio/compliance"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/portfolio/holdings"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/event"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/kline"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/signal"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/futures"
	gctkline "github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

// yearlyCandles returns a pair that starts with the given cash and coins and has a candle a year. A strategy can change the close that is recorded,
// so each candle's own prices are the square of the close given here, which gives them other moves too. A candle with a total of zero got no fill,
// so it has no holdings or snapshot
func yearlyCandles(a asset.Item, cash, coins int64, closes, totals []int64) *CurrencyPairStatistic {
	cs := &CurrencyPairStatistic{Asset: a, Events: make([]DataAtOffset, len(closes))}
	for i := range cs.Events {
		base := &event.Base{
			Exchange:     testExchange,
			Time:         time.Date(2020+i, 1, 1, 0, 0, 0, 0, time.UTC),
			Interval:     gctkline.OneYear,
			CurrencyPair: currency.NewBTCUSDT(),
			AssetType:    a,
			Offset:       int64(i + 1),
		}
		own := decimal.NewFromInt(closes[i] * closes[i])
		cs.Events[i] = DataAtOffset{
			Offset:     base.Offset,
			Time:       base.Time,
			ClosePrice: decimal.NewFromInt(closes[i]),
			DataEvent:  &kline.Kline{Base: base, Open: own, Close: own, Low: own, High: own},
		}
		if totals[i] == 0 {
			continue
		}
		cs.Events[i].ComplianceSnapshot = &compliance.Snapshot{}
		cs.Events[i].Holdings = holdings.Holding{
			Timestamp:                 base.Time,
			BaseInitialFunds:          decimal.NewFromInt(coins),
			QuoteInitialFunds:         decimal.NewFromInt(cash),
			TotalInitialValue:         decimal.NewFromInt(cash + coins*closes[0]),
			TotalValue:                decimal.NewFromInt(totals[i]),
			ChangeInTotalValuePercent: decimal.MustFromFloat(float64(i) / 10),
		}
	}
	return cs
}

func TestCalculateResults(t *testing.T) {
	t.Parallel()
	a := asset.Spot
	cs := CurrencyPairStatistic{
		Asset: a,
	}
	tt1 := time.Now()
	tt2 := time.Now().Add(gctkline.OneDay.Duration())
	exch := testExchange
	p := currency.NewBTCUSDT()
	even := &event.Base{
		Exchange:     exch,
		Time:         tt1,
		Interval:     gctkline.OneDay,
		CurrencyPair: p,
		AssetType:    a,
		Offset:       1,
	}
	ev := DataAtOffset{
		Offset:     1,
		Time:       tt1,
		ClosePrice: decimal.NewFromInt(2000),
		Holdings: holdings.Holding{
			ChangeInTotalValuePercent: decimal.MustFromFloat(0.1333),
			Timestamp:                 tt1,
			QuoteInitialFunds:         decimal.NewFromInt(1337),
		},
		ComplianceSnapshot: &compliance.Snapshot{
			Orders: []compliance.SnapshotOrder{
				{
					ClosePrice:          decimal.NewFromInt(1338),
					VolumeAdjustedPrice: decimal.NewFromInt(1338),
					SlippageRate:        decimal.NewFromInt(1338),
					CostBasis:           decimal.NewFromInt(1338),
					Order:               &order.Detail{Side: order.Buy},
				},
				{
					ClosePrice:          decimal.NewFromInt(1337),
					VolumeAdjustedPrice: decimal.NewFromInt(1337),
					SlippageRate:        decimal.NewFromInt(1337),
					CostBasis:           decimal.NewFromInt(1337),
					Order:               &order.Detail{Side: order.Sell},
				},
			},
		},
		DataEvent: &kline.Kline{
			Base:   even,
			Open:   decimal.NewFromInt(2000),
			Close:  decimal.NewFromInt(2000),
			Low:    decimal.NewFromInt(2000),
			High:   decimal.NewFromInt(2000),
			Volume: decimal.NewFromInt(2000),
		},
		SignalEvent: &signal.Signal{
			Base:       even,
			ClosePrice: decimal.NewFromInt(2000),
		},
	}
	even2 := even
	even2.Time = tt2
	even2.Offset = 2
	ev2 := DataAtOffset{
		Offset:     2,
		Time:       tt2,
		ClosePrice: decimal.NewFromInt(1337),
		Holdings: holdings.Holding{
			ChangeInTotalValuePercent: decimal.MustFromFloat(0.1337),
			Timestamp:                 tt2,
			QuoteInitialFunds:         decimal.NewFromInt(1337),
		},
		ComplianceSnapshot: &compliance.Snapshot{
			Orders: []compliance.SnapshotOrder{
				{
					ClosePrice:          decimal.NewFromInt(1338),
					VolumeAdjustedPrice: decimal.NewFromInt(1338),
					SlippageRate:        decimal.NewFromInt(1338),
					CostBasis:           decimal.NewFromInt(1338),
					Order:               &order.Detail{Side: order.Buy},
				},
				{
					ClosePrice:          decimal.NewFromInt(1337),
					VolumeAdjustedPrice: decimal.NewFromInt(1337),
					SlippageRate:        decimal.NewFromInt(1337),
					CostBasis:           decimal.NewFromInt(1337),
					Order:               &order.Detail{Side: order.Sell},
				},
			},
		},
		DataEvent: &kline.Kline{
			Base:   even2,
			Open:   decimal.NewFromInt(1337),
			Close:  decimal.NewFromInt(1337),
			Low:    decimal.NewFromInt(1337),
			High:   decimal.NewFromInt(1337),
			Volume: decimal.NewFromInt(1337),
		},
		SignalEvent: &signal.Signal{
			Base:       even2,
			ClosePrice: decimal.NewFromInt(1337),
			Direction:  order.MissingData,
		},
	}

	cs.Events = append(cs.Events, ev, ev2)
	err := cs.CalculateResults(decimal.MustFromFloat(0.03))
	assert.NoError(t, err)
	assert.True(t, cs.ShowMissingDataWarning, "a signal that reports missing data should set the warning")

	if !cs.MarketMovement.Equal(decimal.MustFromFloat(-33.15)) {
		t.Errorf("expected -33.15 received '%v'", cs.MarketMovement)
	}
	ev3 := ev2
	ev3.DataEvent = &kline.Kline{
		Base:   even2,
		Open:   decimal.NewFromInt(1339),
		Close:  decimal.NewFromInt(1339),
		Low:    decimal.NewFromInt(1339),
		High:   decimal.NewFromInt(1339),
		Volume: decimal.NewFromInt(1339),
	}
	cs.Events = append(cs.Events, ev, ev3)
	cs.Events[0].DataEvent = &kline.Kline{
		Base: even2,
	}
	err = cs.CalculateResults(decimal.MustFromFloat(0.03))
	assert.NoError(t, err)

	cs.Events[1].DataEvent = &kline.Kline{
		Base: even2,
	}
	err = cs.CalculateResults(decimal.MustFromFloat(0.03))
	assert.NoError(t, err)

	for _, tc := range []struct {
		name            string
		asset           asset.Item
		closes          []int64
		totals          []int64
		funds           int64      // the total held at the start, when the first candle has none to show it
		coins           int64      // held at the start, with the rest in cash
		days            []int      // since the first candle, if the candles are weekly rather than yearly
		signal          order.Side // the second candle's, if it has one
		riskFreeRate    float64    // a year's
		sharpe          float64
		geometricSharpe float64
		information     float64
		growth          float64
	}{
		{
			name:            "a spot candle's return is the change in total value",
			asset:           asset.Spot,
			closes:          []int64{100, 120, 108, 162},
			totals:          []int64{100, 120, 108, 162},
			sharpe:          0.816497,
			geometricSharpe: 0.712231,
			growth:          17.446029,
		},
		{
			name:            "a move over a candle without a price counts once",
			asset:           asset.Spot,
			closes:          []int64{100, 0, 140, 40},
			totals:          []int64{160, 60, 200, 100},
			sharpe:          -0.267261,
			geometricSharpe: -0.465073,
			information:     0.143346,
			growth:          -14.501203,
		},
		{
			name:            "a move over two candles without a price counts once",
			asset:           asset.Spot,
			closes:          []int64{100, 118, 0, 0, 101, 127},
			totals:          []int64{300, 318, 200, 200, 301, 327},
			sharpe:          0.376339,
			geometricSharpe: 0.352058,
			information:     -0.428155,
			growth:          1.738493,
		},
		{
			name:            "a move over two closes below zero counts once",
			asset:           asset.Spot,
			closes:          []int64{100, 110, -10, -1, 121},
			totals:          []int64{205, 225, -15, 3, 247},
			sharpe:          0.999999,
			geometricSharpe: 0.976706,
			information:     -0.997844,
			growth:          4.769718,
		},
		{
			name:            "the first price above zero starts the returns and the benchmark",
			asset:           asset.Spot,
			closes:          []int64{-10, 110, 121, 100},
			totals:          []int64{90, 210, 221, 200},
			coins:           1,
			sharpe:          -0.232973,
			geometricSharpe: -0.264410,
			information:     0.198103,
			growth:          -1.613185,
		},
		{
			name:            "a pair with coins alone returns from its first price",
			asset:           asset.Spot,
			closes:          []int64{0, 110, 121, 100},
			totals:          []int64{0, 110, 121, 100},
			coins:           1,
			sharpe:          -0.216943,
			geometricSharpe: -0.276694,
			growth:          -3.127069,
		},
		{
			name:            "a pair without starting funds returns from its first total",
			asset:           asset.Spot,
			closes:          []int64{100, 110, 121, 100},
			totals:          []int64{0, 110, 121, 100},
			sharpe:          -0.216943,
			geometricSharpe: -0.276694,
			information:     -0.707107,
		},
		{
			name:            "a fee at the first price is a loss on the cash held before it",
			asset:           asset.Spot,
			closes:          []int64{0, 100, 110, 100},
			totals:          []int64{200, 190, 200, 190},
			sharpe:          -0.326357,
			geometricSharpe: -0.350394,
			information:     -0.445456,
			growth:          -1.695243,
		},
		{
			name:            "coins and cash are valued at the first price, even without holdings there",
			asset:           asset.Spot,
			closes:          []int64{0, 0, 110, 121, 100, 0},
			totals:          []int64{100, 100, 0, 216, 195, 95},
			coins:           1,
			sharpe:          -0.317918,
			geometricSharpe: -0.340659,
			information:     0.020979,
			growth:          -1.020622,
		},
		{
			name:            "a pair without holdings on its first candle returns from the coins and cash it started with",
			asset:           asset.Spot,
			closes:          []int64{100, 50, 60, 55},
			totals:          []int64{0, 145, 0, 155},
			funds:           200,
			coins:           1,
			sharpe:          -0.462219,
			geometricSharpe: -0.548208,
			information:     0.318425,
			growth:          -8.145472,
		},
		{
			name:            "a year's risk-free rate counts by the week, with closes below zero at both ends",
			asset:           asset.Spot,
			closes:          []int64{-10, 110, 121, -8},
			totals:          []int64{90, 205, 216, 87},
			coins:           1,
			days:            []int{0, 7, 14, 21},
			riskFreeRate:    0.03,
			sharpe:          0.289337,
			geometricSharpe: 0.273437,
			information:     -1.235843,
			growth:          -44.525196,
		},
		{
			name:            "a last candle without a price shows no move",
			asset:           asset.Spot,
			closes:          []int64{100, 110, 121, 0},
			totals:          []int64{200, 220, 231, 231},
			sharpe:          1.224745,
			geometricSharpe: 1.205290,
			information:     -0.707107,
			growth:          4.920575,
		},
		{
			name:            "a move over a candle without holdings counts once",
			asset:           asset.Spot,
			closes:          []int64{100, 110, 125, 150},
			totals:          []int64{100, 0, 125, 150},
			sharpe:          1.388730,
			geometricSharpe: 1.339794,
			information:     0.052081,
			growth:          14.471424,
		},
		{
			name:            "a futures candle's return is its stored change",
			asset:           asset.USDTMarginedFutures,
			closes:          []int64{100, 120, 108, 162},
			totals:          []int64{100, 120, 108, 162},
			sharpe:          2.449490,
			geometricSharpe: 2.415390,
			growth:          17.446029,
		},
		{
			name:            "a futures candle without a price keeps its stored return",
			asset:           asset.USDTMarginedFutures,
			closes:          []int64{100, 120, 0, -5, 162},
			totals:          []int64{100, 120, 108, 108, 162},
			sharpe:          2.236068,
			geometricSharpe: 2.191141,
			information:     0.742307,
			growth:          12.818093,
		},
		{
			name:            "growth counts a candle that a live run skips",
			asset:           asset.Spot,
			closes:          []int64{100, 120, 108, 162},
			totals:          []int64{100, 120, 108, 162},
			days:            []int{0, 7, 14, 28},
			sharpe:          0.816497,
			geometricSharpe: 0.712231,
			growth:          53749.027958,
		},
		{
			name:            "growth counts two candles within one week",
			asset:           asset.Spot,
			closes:          []int64{100, 120, 108, 162},
			totals:          []int64{100, 120, 108, 162},
			days:            []int{0, 7, 14, 17},
			sharpe:          0.816497,
			geometricSharpe: 0.712231,
			growth:          437997.213486,
		},
		{
			name:            "a signal that reports nothing missing sets no warning",
			asset:           asset.Spot,
			closes:          []int64{100, 120, 108, 162},
			totals:          []int64{100, 120, 108, 162},
			signal:          order.Buy,
			sharpe:          0.816497,
			geometricSharpe: 0.712231,
			growth:          17.446029,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cs := yearlyCandles(tc.asset, cmp.Or(tc.funds, tc.totals[0])-tc.coins*tc.closes[0], tc.coins, tc.closes, tc.totals)
			for i, day := range tc.days {
				base := cs.Events[i].DataEvent.GetBase()
				base.Time, base.Interval = time.Date(2020, 1, 1+day, 0, 0, 0, 0, time.UTC), gctkline.OneWeek
				cs.Events[i].Time, cs.Events[i].Holdings.Timestamp = base.Time, base.Time
			}
			if tc.signal != order.UnknownSide {
				cs.Events[1].SignalEvent = &signal.Signal{Base: cs.Events[1].DataEvent.GetBase(), Direction: tc.signal}
			}
			require.NoError(t, cs.CalculateResults(decimal.MustFromFloat(tc.riskFreeRate)), "CalculateResults must not error")
			assert.InDelta(t, tc.sharpe, cs.ArithmeticRatios.SharpeRatio.InexactFloat64(), 1e-6, "arithmetic Sharpe ratio should be correct")
			assert.InDelta(t, tc.geometricSharpe, cs.GeometricRatios.SharpeRatio.InexactFloat64(), 1e-6, "geometric Sharpe ratio should be correct")
			assert.InDelta(t, tc.information, cs.ArithmeticRatios.InformationRatio.InexactFloat64(), 1e-6, "arithmetic information ratio should be correct")
			assert.Equal(t, slices.Min(tc.closes) <= 0, cs.ShowMissingDataWarning, "only a candle without a price should set the missing data warning")
			assert.InDelta(t, tc.growth, cs.CompoundAnnualGrowthRate.InexactFloat64(), 1e-6, "growth should run from everything held at the start, over every interval from the first close to the last")
		})
	}

	for _, tc := range []struct {
		name        string
		asset       asset.Item
		cash, coins int64
		closes      []int64
		totals      []int64
		initial     int64
		growth      float64
		strategy    float64
		market      float64
		sharpe      float64
	}{
		{name: "coins and cash from before the first price", asset: asset.Spot, cash: 100, coins: 2, closes: []int64{0, 0, 110, 100}, totals: []int64{100, 100, 315, 295}, initial: 320, growth: -2.675090, strategy: -7.812500, market: -9.090909, sharpe: -0.976334},
		{name: "coins alone from before the first price", asset: asset.Spot, coins: 1, closes: []int64{0, 110, 0, 121}, totals: []int64{0, 0, 0, 121}, initial: 110, growth: 3.228012, strategy: 10, market: 10, sharpe: 0.707107},
		{name: "cash alone from before the first price", asset: asset.Spot, cash: 100, closes: []int64{0, 0, 110, 100}, totals: []int64{0, 100, 0, 99}, initial: 100, growth: -0.334451, strategy: -1, market: -9.090909, sharpe: -0.707107},
		{name: "coins and cash from a first close below zero", asset: asset.Spot, cash: 100, coins: 1, closes: []int64{-10, -5, 110, 121}, totals: []int64{90, 95, 210, 221}, initial: 210, growth: 1.716403, strategy: 5.238095, market: 10, sharpe: 0.707107},
		{name: "coins and cash with a price on the last candle alone", asset: asset.Spot, cash: 100, coins: 1, closes: []int64{0, 0, 0, 110}, totals: []int64{100, 100, 100, 210}, initial: 210},
		{name: "coins alone sold at a price on the last candle alone", asset: asset.Spot, coins: 2, closes: []int64{0, 0, 110}, totals: []int64{0, 0, 210}, initial: 220, growth: -2.299158, strategy: -4.545455, sharpe: -1},
		{name: "coins and cash from the first price", asset: asset.Spot, cash: 100, coins: 1, closes: []int64{110, 0, 120, 115}, totals: []int64{200, 90, 210, 205}, initial: 210, growth: -0.800034, strategy: 2.5, market: 4.545455, sharpe: 0.283830},
		{name: "coins and cash without a price at either end", asset: asset.Spot, cash: 100, coins: 1, closes: []int64{0, 110, 110, 0}, totals: []int64{100, 210, 210, 100}, initial: 100},
		{name: "coins and cash without any price", asset: asset.Spot, cash: 100, coins: 1, closes: []int64{0, 0, 0}, totals: []int64{100, 100, 100}, initial: 100},
		{name: "coins and cash with a last close below zero", asset: asset.Spot, cash: 100, coins: 1, closes: []int64{0, 110, 110, -10}, totals: []int64{100, 210, 210, 90}, initial: 100, growth: -3.451062, strategy: -10},
		{name: "a futures pair from before the first price", asset: asset.USDTMarginedFutures, cash: 100, closes: []int64{0, 110, 120, 121}, totals: []int64{100, 100, 104, 105}, initial: 100, growth: 1.639636, strategy: 5, market: 10, sharpe: 2.449490},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cs := yearlyCandles(tc.asset, tc.cash, tc.coins, tc.closes, tc.totals)
			events := slices.Clone(cs.Events)
			cs.InitialHoldings, cs.FinalHoldings = events[0].Holdings, events[len(events)-1].Holdings
			require.NoError(t, cs.CalculateResults(decimal.Zero), "CalculateResults must not error")
			assert.Equal(t, events, cs.Events, "the recorded candles should stay as they were")
			assert.InDelta(t, tc.initial, cs.InitialHoldings.TotalInitialValue.InexactFloat64(), 1e-6, "initial holdings should have the correct initial total")
			assert.InDelta(t, tc.initial, cs.FinalHoldings.TotalInitialValue.InexactFloat64(), 1e-6, "final holdings should have the correct initial total")
			assert.InDelta(t, tc.growth, cs.CompoundAnnualGrowthRate.InexactFloat64(), 1e-6, "growth should be correct")
			assert.InDelta(t, tc.strategy, cs.StrategyMovement.InexactFloat64(), 1e-6, "strategy movement should be correct")
			assert.InDelta(t, tc.market, cs.MarketMovement.InexactFloat64(), 1e-6, "market movement should be correct")
			assert.InDelta(t, tc.sharpe, cs.ArithmeticRatios.SharpeRatio.InexactFloat64(), 1e-6, "arithmetic Sharpe ratio should be correct")
			assert.Equal(t, tc.strategy > 0, cs.IsStrategyProfitable, "only a strategy that gains should be profitable")
			assert.Equal(t, tc.strategy > tc.market, cs.DoesPerformanceBeatTheMarket, "only a strategy that does better than the market should beat it")
		})
	}
}

func TestPrintResults(t *testing.T) {
	cs := CurrencyPairStatistic{}
	tt1 := time.Now()
	tt2 := time.Now().Add(gctkline.OneDay.Duration())
	exch := testExchange
	a := asset.Spot
	p := currency.NewBTCUSDT()
	even := &event.Base{
		Exchange:     exch,
		Time:         tt1,
		Interval:     gctkline.OneDay,
		CurrencyPair: p,
		AssetType:    a,
	}
	ev := DataAtOffset{
		Holdings: holdings.Holding{
			ChangeInTotalValuePercent: decimal.MustFromFloat(0.1333),
			Timestamp:                 tt1,
			QuoteInitialFunds:         decimal.NewFromInt(1337),
		},
		ComplianceSnapshot: &compliance.Snapshot{
			Orders: []compliance.SnapshotOrder{
				{
					ClosePrice:          decimal.NewFromInt(1338),
					VolumeAdjustedPrice: decimal.NewFromInt(1338),
					SlippageRate:        decimal.NewFromInt(1338),
					CostBasis:           decimal.NewFromInt(1338),
					Order:               &order.Detail{Side: order.Buy},
				},
				{
					ClosePrice:          decimal.NewFromInt(1337),
					VolumeAdjustedPrice: decimal.NewFromInt(1337),
					SlippageRate:        decimal.NewFromInt(1337),
					CostBasis:           decimal.NewFromInt(1337),
					Order:               &order.Detail{Side: order.Sell},
				},
			},
		},
		DataEvent: &kline.Kline{
			Base:   even,
			Open:   decimal.NewFromInt(2000),
			Close:  decimal.NewFromInt(2000),
			Low:    decimal.NewFromInt(2000),
			High:   decimal.NewFromInt(2000),
			Volume: decimal.NewFromInt(2000),
		},
		SignalEvent: &signal.Signal{
			Base:       even,
			ClosePrice: decimal.NewFromInt(2000),
		},
	}
	even2 := even
	even2.Time = tt2
	ev2 := DataAtOffset{
		Holdings: holdings.Holding{
			ChangeInTotalValuePercent: decimal.MustFromFloat(0.1337),
			Timestamp:                 tt2,
			QuoteInitialFunds:         decimal.NewFromInt(1337),
		},
		ComplianceSnapshot: &compliance.Snapshot{
			Orders: []compliance.SnapshotOrder{
				{
					ClosePrice:          decimal.NewFromInt(1338),
					VolumeAdjustedPrice: decimal.NewFromInt(1338),
					SlippageRate:        decimal.NewFromInt(1338),
					CostBasis:           decimal.NewFromInt(1338),
					Order:               &order.Detail{Side: order.Buy},
				},
				{
					ClosePrice:          decimal.NewFromInt(1337),
					VolumeAdjustedPrice: decimal.NewFromInt(1337),
					SlippageRate:        decimal.NewFromInt(1337),
					CostBasis:           decimal.NewFromInt(1337),
					Order:               &order.Detail{Side: order.Sell},
				},
			},
		},
		DataEvent: &kline.Kline{
			Base:   even2,
			Open:   decimal.NewFromInt(1337),
			Close:  decimal.NewFromInt(1337),
			Low:    decimal.NewFromInt(1337),
			High:   decimal.NewFromInt(1337),
			Volume: decimal.NewFromInt(1337),
		},
		SignalEvent: &signal.Signal{
			Base:       even2,
			ClosePrice: decimal.NewFromInt(1337),
		},
	}

	cs.Events = append(cs.Events, ev, ev2)
	err := cs.PrintResults(exch, a, p, true)
	if err != nil {
		t.Error(err)
	}
}

func TestCalculateHighestCommittedFunds(t *testing.T) {
	t.Parallel()
	c := CurrencyPairStatistic{
		Asset: asset.Spot,
	}
	err := c.calculateHighestCommittedFunds()
	assert.NoError(t, err)

	if !c.HighestCommittedFunds.Time.IsZero() {
		t.Error("expected no time with not committed funds")
	}
	tt1 := time.Date(2021, 1, 1, 0, 0, 0, 0, time.UTC)
	tt2 := time.Date(2021, 2, 1, 0, 0, 0, 0, time.UTC)
	tt3 := time.Date(2021, 3, 1, 0, 0, 0, 0, time.UTC)
	c.Events = append(c.Events,
		DataAtOffset{DataEvent: &kline.Kline{Close: decimal.NewFromInt(1337)}, Time: tt1, Holdings: holdings.Holding{Timestamp: tt1, CommittedFunds: decimal.NewFromInt(10), BaseSize: decimal.NewFromInt(10)}},
		DataAtOffset{DataEvent: &kline.Kline{Close: decimal.NewFromInt(1338)}, Time: tt2, Holdings: holdings.Holding{Timestamp: tt2, CommittedFunds: decimal.NewFromInt(1337), BaseSize: decimal.NewFromInt(1337)}},
		DataAtOffset{DataEvent: &kline.Kline{Close: decimal.NewFromInt(1339)}, Time: tt3, Holdings: holdings.Holding{Timestamp: tt3, CommittedFunds: decimal.NewFromInt(11), BaseSize: decimal.NewFromInt(11)}},
	)
	err = c.calculateHighestCommittedFunds()
	assert.NoError(t, err)

	if c.HighestCommittedFunds.Time != tt2 {
		t.Errorf("expected %v, received %v", tt2, c.HighestCommittedFunds.Time)
	}

	c.Asset = asset.Futures
	c.HighestCommittedFunds = ValueAtTime{}
	err = c.calculateHighestCommittedFunds()
	assert.NoError(t, err)

	c.Asset = asset.Binary
	err = c.calculateHighestCommittedFunds()
	assert.ErrorIs(t, err, asset.ErrNotSupported)
}

func TestAnalysePNLGrowth(t *testing.T) {
	t.Parallel()
	c := CurrencyPairStatistic{}
	c.analysePNLGrowth()
	if !c.HighestUnrealisedPNL.Value.IsZero() ||
		!c.LowestUnrealisedPNL.Value.IsZero() ||
		!c.LowestRealisedPNL.Value.IsZero() ||
		!c.HighestRealisedPNL.Value.IsZero() {
		t.Error("expected unset")
	}

	e := testExchange
	a := asset.Futures
	p := currency.NewBTCUSDT()
	c.Asset = asset.Futures
	c.Events = append(c.Events,
		DataAtOffset{PNL: &portfolio.PNLSummary{
			Exchange: e,
			Asset:    a,
			Pair:     p,
			Result: futures.PNLResult{
				Time:          time.Now(),
				UnrealisedPNL: decimal.NewFromInt(1),
				RealisedPNL:   decimal.NewFromInt(2),
			},
		}},
	)

	c.analysePNLGrowth()
	if !c.HighestRealisedPNL.Value.Equal(decimal.NewFromInt(2)) {
		t.Errorf("received %v expected 2", c.HighestRealisedPNL.Value)
	}
	if !c.LowestUnrealisedPNL.Value.Equal(decimal.NewFromInt(1)) {
		t.Errorf("received %v expected 1", c.LowestUnrealisedPNL.Value)
	}

	c.Events = append(c.Events,
		DataAtOffset{PNL: &portfolio.PNLSummary{
			Exchange: e,
			Asset:    a,
			Pair:     p,
			Result: futures.PNLResult{
				Time:          time.Now(),
				UnrealisedPNL: decimal.MustFromFloat(0.5),
				RealisedPNL:   decimal.NewFromInt(1),
			},
		}},
	)

	c.analysePNLGrowth()
	if !c.HighestRealisedPNL.Value.Equal(decimal.NewFromInt(2)) {
		t.Errorf("received %v expected 2", c.HighestRealisedPNL.Value)
	}
	if !c.LowestUnrealisedPNL.Value.Equal(decimal.MustFromFloat(0.5)) {
		t.Errorf("received %v expected 0.5", c.LowestUnrealisedPNL.Value)
	}
}
