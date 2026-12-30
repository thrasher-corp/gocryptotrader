package statistics

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/backtester/data"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/portfolio"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/portfolio/compliance"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/portfolio/holdings"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/event"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/fill"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/kline"
	orderevent "github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/order"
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
	assert.Equal(t, "-33.15", cs.MaxDrawdown.DrawdownPercent.String(), "MaxDrawdown should include the last candle")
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

	t.Run("events without a candle", func(t *testing.T) {
		t.Parallel()
		last := DataAtOffset{Offset: 3, Time: tt2.Add(gctkline.OneDay.Duration()), ClosePrice: decimal.NewFromInt(2674), Holdings: ev2.Holdings, ComplianceSnapshot: ev2.ComplianceSnapshot}
		cs := CurrencyPairStatistic{Asset: a, Events: []DataAtOffset{ev, last, ev2, last}}
		require.NoError(t, cs.CalculateResults(decimal.Zero), "CalculateResults must not error")
		assert.Equal(t, "-33.15", cs.MaxDrawdown.DrawdownPercent.String(), "MaxDrawdown should include the candle after an event without one")
		assert.Equal(t, "33.7", cs.MarketMovement.String(), "MarketMovement should use the event's price")
		require.NotNil(t, cs.ArithmeticRatios, "ArithmeticRatios must be set")
		assert.Equal(t, "-0.2367", cs.ArithmeticRatios.InformationRatio.Round(4).String(), "InformationRatio should count the event's price")
	})
}

func TestCurrencyPairStatisticPrintResults(t *testing.T) {
	t.Parallel()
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
	assert.Equal(t, "1337", cs.EndingClosePrice.Value.String(), "EndingClosePrice should be the candle's price")

	for _, tc := range []struct {
		name     string
		before   []DataAtOffset
		candle   data.Event
		expected string
	}{
		{"the last entry has no candle", []DataAtOffset{ev}, nil, "42"},
		{"the last entry has a candle", []DataAtOffset{ev}, ev2.DataEvent, "1337"},
		{"the last entry has a candle without a price", []DataAtOffset{ev}, &kline.Kline{Base: even2}, "0"},
		{"the only entry has a candle", nil, ev2.DataEvent, "1337"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// a liquidation leaves the entry of another pair with its own time and price, and no signal
			last := DataAtOffset{DataEvent: tc.candle, OrderEvent: &orderevent.Order{LiquidatingPosition: true}, Time: tt2.Add(time.Hour), ClosePrice: decimal.NewFromInt(42), ComplianceSnapshot: ev2.ComplianceSnapshot}
			cs := CurrencyPairStatistic{Events: append(tc.before, last)}
			require.NoError(t, cs.PrintResults(exch, a, p, true), "PrintResults must not error")
			assert.Equal(t, tc.expected, cs.EndingClosePrice.Value.String(), "EndingClosePrice should be the candle's price, or the entry's without a candle")
			assert.Equal(t, last.Time, cs.EndingClosePrice.Time, "EndingClosePrice should be dated at the entry")
		})
	}
}

func TestHasFailedOrder(t *testing.T) {
	t.Parallel()
	now := time.Unix(7200, 1)
	failed := func(sinceLast time.Duration) DataAtOffset {
		// the entry is dated the other way from the last candle, to catch a check that goes by its time instead of its signal's
		return DataAtOffset{Time: now.Add(-sinceLast), SignalEvent: &signal.Signal{Base: &event.Base{Time: now.Add(sinceLast)}}}
	}
	liquidation := func(sinceLast time.Duration) DataAtOffset {
		return DataAtOffset{Time: now.Add(-sinceLast), OrderEvent: &orderevent.Order{Base: &event.Base{Time: now.Add(sinceLast)}, LiquidatingPosition: true}}
	}
	last := DataAtOffset{DataEvent: &kline.Kline{Base: &event.Base{Time: now}}, ComplianceSnapshot: &compliance.Snapshot{}}
	placed, filed, signalled, liquidated, filled := failed(0), failed(0), last, last, last
	placed.OrderEvent, placed.ComplianceSnapshot = liquidation(0).OrderEvent, &compliance.Snapshot{}
	filed.OrderEvent, filed.FillEvent = &orderevent.Order{}, &fill.Fill{}
	signalled.SignalEvent = placed.SignalEvent
	liquidated.OrderEvent = liquidation(0).OrderEvent
	filled.FillEvent = filed.FillEvent
	both := failed(-1)
	both.OrderEvent = liquidation(0).OrderEvent
	for _, tc := range []struct {
		name         string
		failed, last DataAtOffset
		expected     bool
	}{
		{"dated just before the last candle", failed(-1), last, false},
		{"dated at the last candle", failed(0), last, true},
		{"dated just after the last candle", failed(1), last, true},
		{"with an order and a fill", filed, last, true},
		{"a liquidation dated just before the last candle", liquidation(-1), last, false},
		{"a liquidation dated at the last candle", liquidation(0), last, true},
		{"a liquidation dated just after the last candle", liquidation(1), last, true},
		{"a liquidation dated at the last candle, with an earlier signal", both, last, true},
		{"the last candle has a signal", failed(0), signalled, false},
		{"the last candle has a liquidation's order", failed(0), liquidated, false},
		{"the last candle has a fill", failed(0), filled, false},
		{"the last entry has no candle", failed(0), DataAtOffset{ComplianceSnapshot: &compliance.Snapshot{}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cs := CurrencyPairStatistic{Events: []DataAtOffset{placed, tc.failed, failed(-1), {}, tc.last}}
			assert.Equal(t, tc.expected, cs.hasFailedOrder(), "only a signal or order without a snapshot, dated at or after a last candle without a signal, order or fill, should count")
		})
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
