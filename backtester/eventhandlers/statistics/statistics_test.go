package statistics

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/backtester/common"
	"github.com/thrasher-corp/gocryptotrader/backtester/data"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/portfolio"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/portfolio/compliance"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/portfolio/holdings"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/event"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/fill"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/kline"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/order"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/signal"
	"github.com/thrasher-corp/gocryptotrader/backtester/funding"
	gctcommon "github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/engine"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	gctkline "github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	gctorder "github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

const testExchange = "binance"

var (
	eleeg  = decimal.NewFromInt(1336)
	eleet  = decimal.NewFromInt(1337)
	eleeet = decimal.NewFromInt(13337)
	eleeb  = decimal.NewFromInt(1338)
)

func TestReset(t *testing.T) {
	t.Parallel()
	s := &Statistic{
		TotalOrders: 1,
	}
	err := s.Reset()
	assert.NoError(t, err)

	if s.TotalOrders != 0 {
		t.Error("expected 0")
	}

	s = nil
	err = s.Reset()
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)
}

func TestAddDataEventForTime(t *testing.T) {
	t.Parallel()
	tt := time.Now()
	exch := testExchange
	a := asset.Spot
	p := currency.NewBTCUSDT()
	s := Statistic{}
	err := s.SetEventForOffset(nil)
	assert.ErrorIs(t, err, common.ErrNilEvent)

	err = s.SetEventForOffset(&kline.Kline{
		Base: &event.Base{
			Exchange:     exch,
			Time:         tt,
			Interval:     gctkline.OneDay,
			CurrencyPair: p,
			AssetType:    a,
		},
		Open:   eleet,
		Close:  eleet,
		Low:    eleet,
		High:   eleet,
		Volume: eleet,
	})
	assert.NoError(t, err)

	if s.ExchangeAssetPairStatistics == nil {
		t.Error("expected not nil")
	}
	if len(s.ExchangeAssetPairStatistics[key.NewExchangeAssetPair(exch, a, p)].Events) != 1 {
		t.Error("expected 1 event")
	}
}

func TestAddSignalEventForTime(t *testing.T) {
	t.Parallel()
	tt := time.Now()
	exch := testExchange
	a := asset.Spot
	p := currency.NewBTCUSDT()
	s := Statistic{}
	err := s.SetEventForOffset(nil)
	assert.ErrorIs(t, err, common.ErrNilEvent)

	err = s.SetEventForOffset(&signal.Signal{})
	assert.ErrorIs(t, err, common.ErrNilEvent)

	s.ExchangeAssetPairStatistics = make(map[key.ExchangeAssetPair]*CurrencyPairStatistic)
	b := &event.Base{}
	err = s.SetEventForOffset(&signal.Signal{
		Base: b,
	})
	assert.NoError(t, err)

	b.Exchange = exch
	b.Time = tt
	b.Interval = gctkline.OneDay
	b.CurrencyPair = p
	b.AssetType = a
	err = s.SetEventForOffset(&kline.Kline{
		Base:   b,
		Open:   eleet,
		Close:  eleet,
		Low:    eleet,
		High:   eleet,
		Volume: eleet,
	})
	assert.NoError(t, err)

	err = s.SetEventForOffset(&signal.Signal{
		Base:       b,
		ClosePrice: eleet,
		Direction:  gctorder.Buy,
	})
	assert.NoError(t, err)
}

func TestAddExchangeEventForTime(t *testing.T) {
	t.Parallel()
	tt := time.Now()
	exch := testExchange
	a := asset.Spot
	p := currency.NewBTCUSDT()
	s := Statistic{}
	err := s.SetEventForOffset(nil)
	assert.ErrorIs(t, err, common.ErrNilEvent)

	err = s.SetEventForOffset(&order.Order{})
	assert.ErrorIs(t, err, common.ErrNilEvent)

	s.ExchangeAssetPairStatistics = make(map[key.ExchangeAssetPair]*CurrencyPairStatistic)
	b := &event.Base{}

	b.Exchange = exch
	b.Time = tt
	b.Interval = gctkline.OneDay
	b.CurrencyPair = p
	b.AssetType = a
	err = s.SetEventForOffset(&kline.Kline{
		Base:   b,
		Open:   eleet,
		Close:  eleet,
		Low:    eleet,
		High:   eleet,
		Volume: eleet,
	})
	assert.NoError(t, err)

	err = s.SetEventForOffset(&order.Order{
		Base:       b,
		ID:         "elite",
		Direction:  gctorder.Buy,
		Status:     gctorder.New,
		ClosePrice: eleet,
		Amount:     eleet,
		OrderType:  gctorder.Stop,
		Leverage:   eleet,
	})
	assert.NoError(t, err)
}

func TestAddFillEventForTime(t *testing.T) {
	t.Parallel()
	tt := time.Now()
	exch := testExchange
	a := asset.Spot
	p := currency.NewBTCUSDT()
	s := Statistic{}
	err := s.SetEventForOffset(nil)
	assert.ErrorIs(t, err, common.ErrNilEvent)

	err = s.SetEventForOffset(&fill.Fill{})
	assert.ErrorIs(t, err, common.ErrNilEvent)

	s.ExchangeAssetPairStatistics = make(map[key.ExchangeAssetPair]*CurrencyPairStatistic)
	b := &event.Base{}
	err = s.SetEventForOffset(&fill.Fill{
		Base: b,
	})
	assert.NoError(t, err)

	b.Exchange = exch
	b.Time = tt
	b.Interval = gctkline.OneDay
	b.CurrencyPair = p
	b.AssetType = a

	err = s.SetEventForOffset(&kline.Kline{
		Base:   b,
		Open:   eleet,
		Close:  eleet,
		Low:    eleet,
		High:   eleet,
		Volume: eleet,
	})
	assert.NoError(t, err)

	err = s.SetEventForOffset(&fill.Fill{
		Base:                b,
		Direction:           gctorder.Buy,
		Amount:              eleet,
		ClosePrice:          eleet,
		VolumeAdjustedPrice: eleet,
		PurchasePrice:       eleet,
		ExchangeFee:         eleet,
		Slippage:            eleet,
	})
	assert.NoError(t, err)
}

func TestApplyEventAtOffset(t *testing.T) {
	t.Parallel()
	candle := &kline.Kline{Base: &event.Base{Time: time.Unix(7200, 0)}}
	for _, tc := range []struct {
		name   string
		ev     common.Event
		signal signal.Event
		order  order.Event
		fill   fill.Event
		err    error
		clears bool
	}{
		{name: "the candle again", ev: candle},
		{name: "a signal", ev: &signal.Signal{Base: candle.Base}, clears: true},
		{name: "a second signal", ev: &signal.Signal{Base: candle.Base, ClosePrice: eleet}, signal: &signal.Signal{}, err: ErrAlreadyProcessed},
		{name: "a signal after a fill", ev: &signal.Signal{Base: candle.Base}, fill: &fill.Fill{}},
		{name: "an order", ev: &order.Order{Base: candle.Base}, clears: true},
		{name: "a second order", ev: &order.Order{Base: candle.Base, ClosePrice: eleet}, order: &order.Order{}, err: ErrAlreadyProcessed},
		{name: "a fill", ev: &fill.Fill{Base: candle.Base}, clears: true},
		{name: "a second fill", ev: &fill.Fill{Base: candle.Base, ClosePrice: eleet}, fill: &fill.Fill{}, err: ErrAlreadyProcessed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for name, snap := range map[string]*compliance.Snapshot{"no orders": {}, "an order": {Orders: []compliance.SnapshotOrder{{}}}} {
				t.Run("a snapshot with "+name, func(t *testing.T) {
					t.Parallel()
					entry := DataAtOffset{DataEvent: candle, SignalEvent: tc.signal, OrderEvent: tc.order, FillEvent: tc.fill, ComplianceSnapshot: snap}
					before := entry
					assert.ErrorIs(t, applyEventAtOffset(tc.ev, &entry), tc.err, "applyEventAtOffset should return the expected error")
					if tc.err == nil {
						assert.Contains(t, []common.Event{entry.DataEvent, entry.SignalEvent, entry.OrderEvent, entry.FillEvent}, tc.ev, "the event should be in its entry")
					} else {
						assert.Equal(t, before, entry, "a refused event should leave its entry as it was")
					}
					if tc.clears {
						assert.Nil(t, entry.ComplianceSnapshot, "a signal, order or fill should clear the snapshot of an entry without a fill")
					} else {
						assert.Same(t, snap, entry.ComplianceSnapshot, "the snapshot should stay")
					}
				})
			}
		})
	}
	t.Run("a first candle that can't be compared", func(t *testing.T) {
		t.Parallel()
		entry := DataAtOffset{ComplianceSnapshot: &compliance.Snapshot{}}
		ev := struct {
			*kline.Kline
			trades []float64
		}{Kline: candle}
		require.NoError(t, applyEventAtOffset(ev, &entry), "applyEventAtOffset must not error")
		assert.Equal(t, ev, entry.DataEvent, "the candle should be in its entry")
		assert.NotNil(t, entry.ComplianceSnapshot, "the snapshot should stay")
	})
}

func TestAddHoldingsForTime(t *testing.T) {
	t.Parallel()
	tt := time.Now()
	exch := testExchange
	a := asset.Spot
	p := currency.NewBTCUSDT()
	s := Statistic{}
	err := s.AddHoldingsForTime(&holdings.Holding{})
	assert.ErrorIs(t, err, errExchangeAssetPairStatsUnset)

	s.ExchangeAssetPairStatistics = make(map[key.ExchangeAssetPair]*CurrencyPairStatistic)
	err = s.AddHoldingsForTime(&holdings.Holding{})
	assert.ErrorIs(t, err, errCurrencyStatisticsUnset)

	err = s.SetEventForOffset(&kline.Kline{
		Base: &event.Base{
			Exchange:     exch,
			Time:         tt,
			Interval:     gctkline.OneDay,
			CurrencyPair: p,
			AssetType:    a,
		},
		Open:   eleet,
		Close:  eleet,
		Low:    eleet,
		High:   eleet,
		Volume: eleet,
	})
	assert.NoError(t, err)

	err = s.AddHoldingsForTime(&holdings.Holding{
		Pair:                         p,
		Asset:                        a,
		Exchange:                     exch,
		Timestamp:                    tt,
		QuoteInitialFunds:            eleet,
		BaseSize:                     eleet,
		BaseValue:                    eleet,
		SoldAmount:                   eleet,
		BoughtAmount:                 eleet,
		QuoteSize:                    eleet,
		TotalValueDifference:         eleet,
		ChangeInTotalValuePercent:    eleet,
		PositionsValueDifference:     eleet,
		TotalValue:                   eleet,
		TotalFees:                    eleet,
		TotalValueLostToVolumeSizing: eleet,
		TotalValueLostToSlippage:     eleet,
		TotalValueLost:               eleet,
	})
	assert.NoError(t, err)
}

func TestAddComplianceSnapshotForTime(t *testing.T) {
	t.Parallel()
	tt := time.Now()
	exch := testExchange
	a := asset.Spot
	p := currency.NewBTCUSDT()
	s := Statistic{}

	err := s.AddComplianceSnapshotForTime(nil, nil)
	assert.ErrorIs(t, err, common.ErrNilEvent)

	err = s.AddComplianceSnapshotForTime(nil, &fill.Fill{})
	assert.ErrorIs(t, err, common.ErrNilEvent)

	err = s.AddComplianceSnapshotForTime(&compliance.Snapshot{}, &fill.Fill{})
	assert.ErrorIs(t, err, errExchangeAssetPairStatsUnset)

	s.ExchangeAssetPairStatistics = make(map[key.ExchangeAssetPair]*CurrencyPairStatistic)
	b := &event.Base{}
	err = s.AddComplianceSnapshotForTime(&compliance.Snapshot{}, &fill.Fill{Base: b})
	assert.ErrorIs(t, err, errCurrencyStatisticsUnset)

	b.Exchange = exch
	b.Time = tt
	b.Interval = gctkline.OneDay
	b.CurrencyPair = p
	b.AssetType = a
	err = s.SetEventForOffset(&kline.Kline{
		Base:   b,
		Open:   eleet,
		Close:  eleet,
		Low:    eleet,
		High:   eleet,
		Volume: eleet,
	})
	assert.NoError(t, err)

	err = s.AddComplianceSnapshotForTime(&compliance.Snapshot{
		Timestamp: tt,
	}, &fill.Fill{
		Base: b,
	})
	assert.NoError(t, err)
}

func TestAddUnfilledCandle(t *testing.T) {
	t.Parallel()
	now := time.Unix(7200, 0).UTC()
	candle := &kline.Kline{Base: &event.Base{Exchange: testExchange, AssetType: asset.USDTMarginedFutures, CurrencyPair: currency.NewBTCUSDT(), Offset: 2, Time: now}, Close: decimal.NewFromInt(10)}
	holding := &holdings.Holding{ // valued at a close of 9
		BaseSize:                  decimal.NewFromInt(3),
		BaseValue:                 decimal.NewFromInt(27),
		QuoteSize:                 decimal.NewFromInt(100),
		TotalValue:                decimal.NewFromInt(127),
		TotalFees:                 eleet,
		ChangeInTotalValuePercent: eleet,
	}
	snap := &compliance.Snapshot{Orders: []compliance.SnapshotOrder{{}}}
	for _, tc := range []struct {
		name string
		h    *holdings.Holding
		c    *compliance.Snapshot
		ev   common.Event
		err  error
	}{
		{"nil holdings", nil, snap, candle, gctcommon.ErrNilPointer},
		{"nil snapshot", holding, nil, candle, gctcommon.ErrNilPointer},
		{"nil event", holding, snap, nil, gctcommon.ErrNilPointer},
		{"typed nil event", holding, snap, (*kline.Kline)(nil), gctcommon.ErrNilPointer},
		{"unknown pair", holding, snap, candle, errCurrencyStatisticsUnset},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIs(t, new(Statistic).AddUnfilledCandle(tc.h, tc.c, tc.ev), tc.err, "AddUnfilledCandle should return the expected error")
		})
	}

	same := *candle // a data handler can return a copy of a candle it gave before
	entry := DataAtOffset{Offset: 3, DataEvent: &same}
	closed, exposed, saved, signalled, liquidated, filled, failed := entry, entry, entry, entry, entry, entry, entry
	closed.PNL, closed.Holdings.BaseSize = &portfolio.PNLSummary{}, decimal.NewFromInt(0)
	exposed.PNL, exposed.Holdings.BaseSize = closed.PNL, decimal.NewFromInt(5)
	saved.Holdings.BaseSize, saved.ComplianceSnapshot = decimal.NewFromInt(1), &compliance.Snapshot{}
	signalled.SignalEvent = &signal.Signal{Base: &event.Base{Time: now}}
	liquidated.OrderEvent = &order.Order{LiquidatingPosition: true}
	filled.FillEvent, filled.ComplianceSnapshot = &fill.Fill{}, &compliance.Snapshot{}
	failed.FillEvent = filled.FillEvent
	other := func(sinceCandle time.Duration) DataAtOffset {
		return DataAtOffset{Offset: 3, DataEvent: &kline.Kline{Base: &event.Base{Time: now.Add(sinceCandle)}}}
	}
	for _, tc := range []struct {
		name   string
		events []DataAtOffset
		saved  int64 // the base size saved at the last entry, or -1 when nothing should be saved
	}{
		{"no entries", nil, -1},
		{"a candle without a signal or fill", []DataAtOffset{{Offset: 2}, entry}, 3},
		{"a candle saved before", []DataAtOffset{saved}, 3},
		{"another entry has a signal without a snapshot", []DataAtOffset{{SignalEvent: signalled.SignalEvent}, entry}, 3},
		{"a futures position keeps its exposure", []DataAtOffset{exposed}, 5},
		{"a closed futures position keeps an exposure of 0", []DataAtOffset{closed}, 0},
		{"a candle with a signal", []DataAtOffset{signalled}, -1},
		{"a candle with a liquidation's order", []DataAtOffset{liquidated}, -1},
		{"a candle with a fill", []DataAtOffset{filled}, -1},
		{"a candle with a fill that couldn't be processed", []DataAtOffset{failed}, -1},
		{"another entry follows the candle", []DataAtOffset{entry, {Offset: 4}}, -1},
		{"the last entry has an earlier candle", []DataAtOffset{other(-1)}, -1},
		{"the last entry has a later candle", []DataAtOffset{other(1)}, -1},
	} {
		for number, offset := range map[string]int64{"an earlier": 1, "a later": 5} { // a linked order takes the first pair's number, which can be after the candle's
			t.Run(tc.name+", when the last fill has "+number+" number", func(t *testing.T) {
				t.Parallel()
				stats := &CurrencyPairStatistic{Events: slices.Clone(tc.events)}
				s := Statistic{ExchangeAssetPairStatistics: map[key.ExchangeAssetPair]*CurrencyPairStatistic{key.NewExchangeAssetPair(testExchange, asset.USDTMarginedFutures, currency.NewBTCUSDT()): stats}}
				given, snapshot := *holding, *snap
				given.Offset, snapshot.Offset = offset, offset
				before := given
				require.NoError(t, s.AddUnfilledCandle(&given, &snapshot, candle), "AddUnfilledCandle must not error")
				assert.Equal(t, before, given, "AddUnfilledCandle should not change the holdings it is given")
				expected := slices.Clone(tc.events)
				if tc.saved >= 0 {
					last := &expected[len(expected)-1]
					last.Holdings = holdings.Holding{
						Offset:                   3,
						Timestamp:                now,
						BaseSize:                 decimal.NewFromInt(tc.saved),
						BaseValue:                decimal.NewFromInt(30),
						QuoteSize:                holding.QuoteSize,
						TotalValue:               decimal.NewFromInt(130),
						TotalValueDifference:     decimal.NewFromInt(3),
						PositionsValueDifference: decimal.NewFromInt(3),
						TotalFees:                eleet,
					}
					last.ComplianceSnapshot = &compliance.Snapshot{Offset: offset, Orders: snap.Orders}
				}
				assert.Equal(t, expected, stats.Events, "only the pair's last entry should be saved, and only when it has the candle and no signal, order or fill")
			})
		}
	}
}

func TestSerialise(t *testing.T) {
	t.Parallel()
	s := Statistic{}
	if _, err := s.Serialise(); err != nil {
		t.Error(err)
	}
}

func TestSetStrategyName(t *testing.T) {
	t.Parallel()
	s := Statistic{}
	s.SetStrategyName("test")
	if s.StrategyName != "test" {
		t.Error("expected test")
	}
}

func TestPrintTotalResults(t *testing.T) {
	t.Parallel()
	s := Statistic{
		FundingStatistics: &FundingStatistics{},
	}
	s.BiggestDrawdown = s.GetTheBiggestDrawdownAcrossCurrencies([]FinalResultsHolder{
		{
			Exchange: "test",
			MaxDrawdown: Swing{
				DrawdownPercent: eleet,
			},
		},
	})
	s.BestStrategyResults = s.GetBestStrategyPerformer([]FinalResultsHolder{
		{
			Exchange:         "test",
			Asset:            asset.Spot,
			Pair:             currency.NewPair(currency.BTC, currency.DOGE),
			MaxDrawdown:      Swing{},
			MarketMovement:   eleet,
			StrategyMovement: eleet,
		},
	})
	s.BestMarketMovement = s.GetBestMarketPerformer([]FinalResultsHolder{
		{
			Exchange:       "test",
			MarketMovement: eleet,
		},
	})
	s.PrintTotalResults()
}

func TestGetBestStrategyPerformer(t *testing.T) {
	t.Parallel()
	s := Statistic{}
	resp := s.GetBestStrategyPerformer(nil)
	if resp.Exchange != "" {
		t.Error("expected unset details")
	}

	resp = s.GetBestStrategyPerformer([]FinalResultsHolder{
		{
			Exchange:         "test",
			Asset:            asset.Spot,
			Pair:             currency.NewPair(currency.BTC, currency.DOGE),
			MaxDrawdown:      Swing{},
			MarketMovement:   eleet,
			StrategyMovement: eleet,
		},
		{
			Exchange:         "test2",
			Asset:            asset.Spot,
			Pair:             currency.NewPair(currency.BTC, currency.DOGE),
			MaxDrawdown:      Swing{},
			MarketMovement:   eleeb,
			StrategyMovement: eleeb,
		},
	})

	if resp.Exchange != "test2" {
		t.Error("expected test2")
	}
}

func TestGetTheBiggestDrawdownAcrossCurrencies(t *testing.T) {
	t.Parallel()
	s := Statistic{}
	result := s.GetTheBiggestDrawdownAcrossCurrencies(nil)
	if result.Exchange != "" {
		t.Error("expected empty")
	}

	result = s.GetTheBiggestDrawdownAcrossCurrencies([]FinalResultsHolder{
		{
			Exchange: "test",
			MaxDrawdown: Swing{
				DrawdownPercent: eleet,
			},
		},
		{
			Exchange: "test2",
			MaxDrawdown: Swing{
				DrawdownPercent: eleeb,
			},
		},
	})
	if result.Exchange != "test2" {
		t.Error("expected test2")
	}
}

func TestGetBestMarketPerformer(t *testing.T) {
	t.Parallel()
	s := Statistic{}
	result := s.GetBestMarketPerformer(nil)
	if result.Exchange != "" {
		t.Error("expected empty")
	}

	result = s.GetBestMarketPerformer([]FinalResultsHolder{
		{
			Exchange:       "test",
			MarketMovement: eleet,
		},
		{
			Exchange:       "test2",
			MarketMovement: eleeg,
		},
	})
	if result.Exchange != "test" {
		t.Error("expected test")
	}
}

func TestPrintAllEventsChronologically(t *testing.T) {
	t.Parallel()
	s := Statistic{}
	s.PrintAllEventsChronologically()
	tt := time.Now()
	exch := testExchange
	a := asset.Spot
	p := currency.NewBTCUSDT()
	err := s.SetEventForOffset(nil)
	assert.ErrorIs(t, err, common.ErrNilEvent)

	err = s.SetEventForOffset(&kline.Kline{
		Base: &event.Base{
			Exchange:     exch,
			Time:         tt,
			Interval:     gctkline.OneDay,
			CurrencyPair: p,
			AssetType:    a,
		},
		Open:   eleet,
		Close:  eleet,
		Low:    eleet,
		High:   eleet,
		Volume: eleet,
	})
	assert.NoError(t, err)

	err = s.SetEventForOffset(&fill.Fill{
		Base: &event.Base{
			Exchange:     exch,
			Time:         tt,
			Interval:     gctkline.OneDay,
			CurrencyPair: p,
			AssetType:    a,
		},
		Direction:           gctorder.Buy,
		Amount:              eleet,
		ClosePrice:          eleet,
		VolumeAdjustedPrice: eleet,
		PurchasePrice:       eleet,
		ExchangeFee:         eleet,
		Slippage:            eleet,
	})
	assert.NoError(t, err)

	err = s.SetEventForOffset(&signal.Signal{
		Base: &event.Base{
			Exchange:     exch,
			Time:         tt,
			Interval:     gctkline.OneDay,
			CurrencyPair: p,
			AssetType:    a,
		},
		ClosePrice: eleet,
		Direction:  gctorder.Buy,
	})
	assert.NoError(t, err)

	s.PrintAllEventsChronologically()
}

func TestCalculateAllResults(t *testing.T) {
	t.Parallel()
	s := Statistic{}
	err := s.CalculateAllResults()
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)

	tt := time.Now().Add(-gctkline.OneDay.Duration() * 7)
	tt2 := time.Now().Add(-gctkline.OneDay.Duration() * 6)
	exch := testExchange
	a := asset.Spot
	p := currency.NewBTCUSDT()
	p2 := currency.NewPair(currency.XRP, currency.DOGE)
	err = s.SetEventForOffset(nil)
	assert.ErrorIs(t, err, common.ErrNilEvent)

	err = s.SetEventForOffset(&kline.Kline{
		Base: &event.Base{
			Exchange:     exch,
			Time:         tt,
			Interval:     gctkline.OneDay,
			CurrencyPair: p,
			AssetType:    a,
			Offset:       1,
		},
		Open:   eleet,
		Close:  eleet,
		Low:    eleet,
		High:   eleet,
		Volume: eleet,
	})
	assert.NoError(t, err)

	err = s.SetEventForOffset(&signal.Signal{
		Base: &event.Base{
			Exchange:     exch,
			Time:         tt,
			Interval:     gctkline.OneDay,
			CurrencyPair: p,
			AssetType:    a,
			Offset:       1,
		},
		OpenPrice:  eleet,
		HighPrice:  eleet,
		LowPrice:   eleet,
		ClosePrice: eleet,
		Volume:     eleet,
		Direction:  gctorder.Buy,
	})
	assert.NoError(t, err)

	err = s.SetEventForOffset(&kline.Kline{
		Base: &event.Base{
			Exchange:     exch,
			Time:         tt,
			Interval:     gctkline.OneDay,
			CurrencyPair: p2,
			AssetType:    a,
			Offset:       2,
		},
		Open:   eleeb,
		Close:  eleeb,
		Low:    eleeb,
		High:   eleeb,
		Volume: eleeb,
	})
	assert.NoError(t, err)

	err = s.SetEventForOffset(&signal.Signal{
		Base: &event.Base{
			Exchange:     exch,
			Time:         tt,
			Interval:     gctkline.OneDay,
			CurrencyPair: p2,
			AssetType:    a,
			Offset:       2,
		},
		OpenPrice:  eleet,
		HighPrice:  eleet,
		LowPrice:   eleet,
		ClosePrice: eleet,
		Volume:     eleet,
		Direction:  gctorder.Buy,
	})
	assert.NoError(t, err)

	err = s.SetEventForOffset(&kline.Kline{
		Base: &event.Base{
			Exchange:     exch,
			Time:         tt2,
			Interval:     gctkline.OneDay,
			CurrencyPair: p,
			AssetType:    a,
			Offset:       3,
		},
		Open:   eleeb,
		Close:  eleeb,
		Low:    eleeb,
		High:   eleeb,
		Volume: eleeb,
	})
	assert.NoError(t, err)

	err = s.SetEventForOffset(&signal.Signal{
		Base: &event.Base{
			Exchange:     exch,
			Time:         tt2,
			Interval:     gctkline.OneDay,
			CurrencyPair: p,
			AssetType:    a,
			Offset:       3,
		},
		OpenPrice:  eleeb,
		HighPrice:  eleeb,
		LowPrice:   eleeb,
		ClosePrice: eleeb,
		Volume:     eleeb,
		Direction:  gctorder.Buy,
	})
	assert.NoError(t, err)

	err = s.SetEventForOffset(&kline.Kline{
		Base: &event.Base{
			Exchange:     exch,
			Time:         tt2,
			Interval:     gctkline.OneDay,
			CurrencyPair: p2,
			AssetType:    a,
			Offset:       4,
		},
		Open:   eleeb,
		Close:  eleeb,
		Low:    eleeb,
		High:   eleeb,
		Volume: eleeb,
	})
	assert.NoError(t, err)

	signal4 := &signal.Signal{
		Base: &event.Base{
			Exchange:     exch,
			Time:         tt2,
			Interval:     gctkline.OneDay,
			CurrencyPair: p2,
			AssetType:    a,
			Offset:       4,
		},
		OpenPrice:  eleeb,
		HighPrice:  eleeb,
		LowPrice:   eleeb,
		ClosePrice: eleeb,
		Volume:     eleeb,
		Direction:  gctorder.Buy,
	}
	err = s.SetEventForOffset(signal4)
	assert.NoError(t, err)

	mapKey1 := key.NewExchangeAssetPair(exch, a, p)
	mapKey2 := key.NewExchangeAssetPair(exch, a, p2)
	s.ExchangeAssetPairStatistics[mapKey1].Events[1].Holdings.QuoteInitialFunds = eleet
	s.ExchangeAssetPairStatistics[mapKey1].Events[1].Holdings.TotalValue = eleeet
	s.ExchangeAssetPairStatistics[mapKey2].Events[1].Holdings.QuoteInitialFunds = eleet
	s.ExchangeAssetPairStatistics[mapKey2].Events[1].Holdings.TotalValue = eleeet

	funds, err := funding.SetupFundingManager(&engine.ExchangeManager{}, false, false, false)
	assert.NoError(t, err)

	pBase, err := funding.CreateItem(exch, a, p.Base, eleeet, decimal.Zero)
	assert.NoError(t, err)

	pQuote, err := funding.CreateItem(exch, a, p.Quote, eleeet, decimal.Zero)
	assert.NoError(t, err)

	pair, err := funding.CreatePair(pBase, pQuote)
	assert.NoError(t, err)

	err = funds.AddPair(pair)
	assert.NoError(t, err)

	pBase2, err := funding.CreateItem(exch, a, p2.Base, eleeet, decimal.Zero)
	assert.NoError(t, err)

	pQuote2, err := funding.CreateItem(exch, a, p2.Quote, eleeet, decimal.Zero)
	assert.NoError(t, err)

	pair2, err := funding.CreatePair(pBase2, pQuote2)
	assert.NoError(t, err)

	err = funds.AddPair(pair2)
	assert.NoError(t, err)

	s.FundManager = funds
	err = s.CalculateAllResults()
	assert.ErrorIs(t, err, errMissingSnapshots)

	err = s.CalculateAllResults()
	assert.ErrorIs(t, err, errMissingSnapshots)

	funds, err = funding.SetupFundingManager(&engine.ExchangeManager{}, false, true, false)
	assert.NoError(t, err)

	err = funds.AddPair(pair)
	assert.NoError(t, err)

	err = funds.AddPair(pair2)
	assert.NoError(t, err)

	s.FundManager = funds
	err = s.CalculateAllResults()
	assert.ErrorIs(t, err, errMissingSnapshots)

	err = s.AddComplianceSnapshotForTime(&compliance.Snapshot{Timestamp: tt2}, signal4)
	assert.NoError(t, err)

	for _, tc := range []struct {
		name  string
		dated time.Time
		err   error
	}{
		{"a signal dated before the last candle has no snapshot", tt, nil},
		{"a signal dated at the last candle has no snapshot", tt2, errMissingSnapshots},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			funds, err := funding.SetupFundingManager(&engine.ExchangeManager{}, false, true, false)
			require.NoError(t, err, "SetupFundingManager must not error")
			s := Statistic{FundManager: funds}
			base := func(offset int64, tt time.Time) *event.Base {
				return &event.Base{Exchange: exch, AssetType: a, CurrencyPair: p, Interval: gctkline.OneDay, Offset: offset, Time: tt}
			}
			last := &kline.Kline{Base: base(3, tt2), Close: eleeb}
			for _, candle := range []*kline.Kline{{Base: base(1, tt), Close: eleet}, {Base: base(2, tt.Add(time.Hour)), Close: eleet}, last} {
				require.NoError(t, s.SetEventForOffset(candle), "SetEventForOffset must not error")
			}
			snap := &compliance.Snapshot{Orders: []compliance.SnapshotOrder{{Order: &gctorder.Detail{Side: gctorder.Buy}}}}
			require.NoError(t, s.AddUnfilledCandle(&holdings.Holding{}, snap, last), "AddUnfilledCandle must not error")
			// in a live run, a later order can fail after the last candle was saved, with its signal filed under an earlier candle's number
			require.NoError(t, s.SetEventForOffset(&signal.Signal{Base: base(1, tc.dated), ClosePrice: eleet}), "SetEventForOffset must not error")
			assert.ErrorIs(t, s.CalculateAllResults(), tc.err, "only a signal dated at the last candle or later should end the run with an error")
			assert.NotNil(t, s.ExchangeAssetPairStatistics[mapKey1].ArithmeticRatios, "the pair's results should be calculated")
		})
	}
}

var drawdownTests = []struct {
	name    string
	closes  []int64
	highest int64
	lowest  int64
	percent int64
}{
	{name: "final close returns to the close before the last high", closes: []int64{80, 90, 100, 90}, highest: 100, lowest: 90, percent: -10},
	{name: "final close returns to an earlier swing low", closes: []int64{100, 50, 200, 50}, highest: 200, lowest: 50, percent: -75},
	{name: "final close is a new high", closes: []int64{100, 50, 200}, highest: 100, lowest: 50, percent: -50},
	{name: "no new high after the first close", closes: []int64{100, 90, 80}, highest: 100, lowest: 80, percent: -20},
}

func TestCalculateBiggestEventDrawdown(t *testing.T) {
	t.Parallel()
	tt1 := time.Now().Add(-gctkline.OneDay.Duration() * 7).Round(gctkline.OneDay.Duration())
	exch := testExchange
	a := asset.Spot
	p := currency.NewBTCUSDT()
	var events []data.Event
	for i := range int64(100) {
		tt1 = tt1.Add(gctkline.OneDay.Duration())
		even := &event.Base{
			Exchange:     exch,
			Time:         tt1,
			Interval:     gctkline.OneDay,
			CurrencyPair: p,
			AssetType:    a,
		}
		if i == 50 {
			// throw in a wrench, a spike in price
			events = append(events, &kline.Kline{
				Base:  even,
				Close: decimal.NewFromInt(1336),
				High:  decimal.NewFromInt(1336),
				Low:   decimal.NewFromInt(1336),
			})
		} else {
			events = append(events, &kline.Kline{
				Base:  even,
				Close: decimal.NewFromInt(1337).Sub(decimal.NewFromInt(i)),
				High:  decimal.NewFromInt(1337).Sub(decimal.NewFromInt(i)),
				Low:   decimal.NewFromInt(1337).Sub(decimal.NewFromInt(i)),
			})
		}
	}

	tt1 = tt1.Add(gctkline.OneDay.Duration())
	even := &event.Base{
		Exchange:     exch,
		Time:         tt1,
		Interval:     gctkline.OneDay,
		CurrencyPair: p,
		AssetType:    a,
	}
	events = append(events, &kline.Kline{
		Base:  even,
		Close: decimal.NewFromInt(1338),
		High:  decimal.NewFromInt(1338),
		Low:   decimal.NewFromInt(1338),
	})

	tt1 = tt1.Add(gctkline.OneDay.Duration())
	even = &event.Base{
		Exchange:     exch,
		Time:         tt1,
		Interval:     gctkline.OneDay,
		CurrencyPair: p,
		AssetType:    a,
	}
	events = append(events, &kline.Kline{
		Base:  even,
		Close: decimal.NewFromInt(1337),
		High:  decimal.NewFromInt(1337),
		Low:   decimal.NewFromInt(1337),
	})

	tt1 = tt1.Add(gctkline.OneDay.Duration())
	even = &event.Base{
		Exchange:     exch,
		Time:         tt1,
		Interval:     gctkline.OneDay,
		CurrencyPair: p,
		AssetType:    a,
	}
	events = append(events, &kline.Kline{
		Base:  even,
		Close: decimal.NewFromInt(1339),
		High:  decimal.NewFromInt(1339),
		Low:   decimal.NewFromInt(1339),
	})

	_, err := CalculateBiggestEventDrawdown(nil)
	assert.ErrorIs(t, err, errReceivedNoData)

	resp, err := CalculateBiggestEventDrawdown(events)
	assert.NoError(t, err)

	if resp.Highest.Value != decimal.NewFromInt(1337) && !resp.Lowest.Value.Equal(decimal.NewFromInt(1238)) {
		t.Error("unexpected max drawdown")
	}

	// bogus scenario
	bogusEvent := []data.Event{
		&kline.Kline{
			Base: &event.Base{
				Exchange:     exch,
				CurrencyPair: p,
				AssetType:    a,
			},
			Close: decimal.NewFromInt(1339),
			High:  decimal.NewFromInt(1339),
			Low:   decimal.NewFromInt(1339),
		},
	}
	_, err = CalculateBiggestEventDrawdown(bogusEvent)
	assert.ErrorIs(t, err, gctcommon.ErrDateUnset)

	start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range drawdownTests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			closes := make([]data.Event, len(tc.closes))
			for i, c := range tc.closes {
				price := decimal.NewFromInt(c)
				closes[i] = &kline.Kline{
					Base: &event.Base{
						Exchange:     exch,
						Time:         start.Add(gctkline.OneDay.Duration() * time.Duration(i)),
						Interval:     gctkline.OneDay,
						CurrencyPair: p,
						AssetType:    a,
					},
					Close: price,
					High:  price,
					Low:   price,
				}
			}
			resp, err := CalculateBiggestEventDrawdown(closes)
			require.NoError(t, err, "CalculateBiggestEventDrawdown must not error")
			assert.Truef(t, resp.Highest.Value.Equal(decimal.NewFromInt(tc.highest)), "highest value should be %d, got %s", tc.highest, resp.Highest.Value)
			assert.Truef(t, resp.Lowest.Value.Equal(decimal.NewFromInt(tc.lowest)), "lowest value should be %d, got %s", tc.lowest, resp.Lowest.Value)
			assert.Truef(t, resp.DrawdownPercent.Equal(decimal.NewFromInt(tc.percent)), "drawdown percent should be %d, got %s", tc.percent, resp.DrawdownPercent)
		})
	}

	t.Run("final candle sets a new high and a new low", func(t *testing.T) {
		t.Parallel()
		candles := []data.Event{
			&kline.Kline{
				Base: &event.Base{
					Exchange:     exch,
					Time:         start,
					Interval:     gctkline.OneDay,
					CurrencyPair: p,
					AssetType:    a,
				},
				Close: decimal.NewFromInt(100),
				High:  decimal.NewFromInt(100),
				Low:   decimal.NewFromInt(100),
			},
			&kline.Kline{
				Base: &event.Base{
					Exchange:     exch,
					Time:         start.Add(gctkline.OneDay.Duration()),
					Interval:     gctkline.OneDay,
					CurrencyPair: p,
					AssetType:    a,
				},
				Close: decimal.NewFromInt(150),
				High:  decimal.NewFromInt(200),
				Low:   decimal.NewFromInt(50),
			},
		}
		resp, err := CalculateBiggestEventDrawdown(candles)
		require.NoError(t, err, "CalculateBiggestEventDrawdown must not error")
		assert.Truef(t, resp.Highest.Value.Equal(decimal.NewFromInt(200)), "highest value should be 200, got %s", resp.Highest.Value)
		assert.Truef(t, resp.Lowest.Value.Equal(decimal.NewFromInt(50)), "lowest value should be 50, got %s", resp.Lowest.Value)
		assert.Truef(t, resp.DrawdownPercent.Equal(decimal.NewFromInt(-75)), "drawdown percent should be -75, got %s", resp.DrawdownPercent)
	})
}

func TestCalculateBiggestValueAtTimeDrawdown(t *testing.T) {
	t.Parallel()
	var interval gctkline.Interval
	_, err := CalculateBiggestValueAtTimeDrawdown(nil, interval)
	assert.ErrorIs(t, err, errReceivedNoData)

	_, err = CalculateBiggestValueAtTimeDrawdown(nil, interval)
	assert.ErrorIs(t, err, errReceivedNoData)

	start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	_, err = CalculateBiggestValueAtTimeDrawdown([]ValueAtTime{
		{Time: start, Value: decimal.NewFromInt(100)},
		{Time: start.Add(time.Hour), Value: decimal.NewFromInt(50)},
	}, gctkline.OneDay)
	assert.ErrorIs(t, err, gctcommon.ErrStartEqualsEnd)

	_, err = CalculateBiggestValueAtTimeDrawdown([]ValueAtTime{
		{Time: start, Value: decimal.NewFromInt(100)},
		{Time: start.Add(gctkline.OneDay.Duration() * 2), Value: decimal.NewFromInt(50)},
	}, 0)
	assert.ErrorIs(t, err, gctkline.ErrInvalidInterval)

	for _, tc := range drawdownTests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			values := make([]ValueAtTime, len(tc.closes))
			for i, c := range tc.closes {
				values[i] = ValueAtTime{
					Time:  start.Add(gctkline.OneDay.Duration() * time.Duration(i)),
					Value: decimal.NewFromInt(c),
				}
			}
			resp, err := CalculateBiggestValueAtTimeDrawdown(values, gctkline.OneDay)
			require.NoError(t, err, "CalculateBiggestValueAtTimeDrawdown must not error")
			assert.Truef(t, resp.Highest.Value.Equal(decimal.NewFromInt(tc.highest)), "highest value should be %d, got %s", tc.highest, resp.Highest.Value)
			assert.Truef(t, resp.Lowest.Value.Equal(decimal.NewFromInt(tc.lowest)), "lowest value should be %d, got %s", tc.lowest, resp.Lowest.Value)
			assert.Truef(t, resp.DrawdownPercent.Equal(decimal.NewFromInt(tc.percent)), "drawdown percent should be %d, got %s", tc.percent, resp.DrawdownPercent)
		})
	}
}

func TestAddPNLForTime(t *testing.T) {
	t.Parallel()
	s := &Statistic{}
	err := s.AddPNLForTime(nil)
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)

	sum := &portfolio.PNLSummary{}
	err = s.AddPNLForTime(sum)
	assert.ErrorIs(t, err, errExchangeAssetPairStatsUnset)

	tt := time.Now().Add(-gctkline.OneDay.Duration() * 7)
	exch := testExchange
	a := asset.Spot
	p := currency.NewBTCUSDT()
	err = s.SetEventForOffset(&kline.Kline{
		Base: &event.Base{
			Exchange:     exch,
			Time:         tt,
			Interval:     gctkline.OneDay,
			CurrencyPair: p,
			AssetType:    a,
			Offset:       1,
		},
		Open:   eleet,
		Close:  eleet,
		Low:    eleet,
		High:   eleet,
		Volume: eleet,
	})
	assert.NoError(t, err)

	err = s.AddPNLForTime(sum)
	assert.ErrorIs(t, err, errCurrencyStatisticsUnset)

	sum.Exchange = exch
	sum.Asset = a
	sum.Pair = p
	err = s.AddPNLForTime(sum)
	assert.ErrorIs(t, err, errNoDataAtOffset)

	sum.Offset = 1
	err = s.AddPNLForTime(sum)
	assert.NoError(t, err)
}
