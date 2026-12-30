package statistics

import (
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
		sharpe          float64
		geometricSharpe float64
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
			growth:          -14.501203,
		},
		{
			name:            "a move over a candle without holdings counts once",
			asset:           asset.Spot,
			closes:          []int64{100, 110, 125, 150},
			totals:          []int64{100, 0, 125, 150},
			sharpe:          1.388730,
			geometricSharpe: 1.339794,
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cs := CurrencyPairStatistic{Asset: tc.asset, Events: make([]DataAtOffset, len(tc.closes))}
			for i := range cs.Events {
				base := &event.Base{
					Exchange:     testExchange,
					Time:         time.Date(2020+i, 1, 1, 0, 0, 0, 0, time.UTC),
					Interval:     gctkline.OneYear,
					CurrencyPair: p,
					AssetType:    tc.asset,
					Offset:       int64(i + 1),
				}
				price := decimal.NewFromInt(tc.closes[i])
				cs.Events[i] = DataAtOffset{
					Offset:             base.Offset,
					Time:               base.Time,
					ClosePrice:         price,
					ComplianceSnapshot: &compliance.Snapshot{},
					DataEvent:          &kline.Kline{Base: base, Open: price, Close: price, Low: price, High: price},
				}
				if tc.totals[i] == 0 {
					continue
				}
				cs.Events[i].Holdings = holdings.Holding{
					Timestamp:                 base.Time,
					QuoteInitialFunds:         decimal.NewFromInt(20),
					TotalInitialValue:         decimal.NewFromInt(tc.totals[0]),
					TotalValue:                decimal.NewFromInt(tc.totals[i]),
					ChangeInTotalValuePercent: decimal.MustFromFloat(float64(i) / 10),
				}
			}
			require.NoError(t, cs.CalculateResults(decimal.Zero), "CalculateResults must not error")
			assert.InDelta(t, tc.sharpe, cs.ArithmeticRatios.SharpeRatio.InexactFloat64(), 1e-6, "arithmetic Sharpe ratio should be correct")
			assert.InDelta(t, tc.geometricSharpe, cs.GeometricRatios.SharpeRatio.InexactFloat64(), 1e-6, "geometric Sharpe ratio should be correct")
			assert.InDelta(t, tc.growth, cs.CompoundAnnualGrowthRate.InexactFloat64(), 1e-6, "growth should run from everything held at the start, over the time between the first close and the last")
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
