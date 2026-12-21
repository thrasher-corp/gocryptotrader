package top2bottom2

import (
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/backtester/data"
	"github.com/thrasher-corp/gocryptotrader/backtester/data/kline"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/strategies/base"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/event"
	eventkline "github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/kline"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/signal"
	"github.com/thrasher-corp/gocryptotrader/backtester/funding"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/engine"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	gctkline "github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

func TestName(t *testing.T) {
	t.Parallel()
	d := Strategy{}
	if n := d.Name(); n != Name {
		t.Errorf("expected %v", Name)
	}
}

func TestSupportsSimultaneousProcessing(t *testing.T) {
	t.Parallel()
	s := Strategy{}
	if !s.SupportsSimultaneousProcessing() {
		t.Error("expected true")
	}
}

func TestDescription(t *testing.T) {
	t.Parallel()
	s := Strategy{}
	if s.Description() != description {
		t.Error("unexpected description")
	}
}

func TestSetCustomSettings(t *testing.T) {
	t.Parallel()
	s := Strategy{}
	err := s.SetCustomSettings(nil)
	assert.NoError(t, err)

	float14 := float64(14)
	mappalopalous := make(map[string]any)
	mappalopalous[mfiPeriodKey] = float14
	mappalopalous[mfiLowKey] = float14
	mappalopalous[mfiHighKey] = float14

	err = s.SetCustomSettings(mappalopalous)
	assert.NoError(t, err)

	mappalopalous[mfiPeriodKey] = "14"
	err = s.SetCustomSettings(mappalopalous)
	assert.ErrorIs(t, err, base.ErrInvalidCustomSettings)

	mappalopalous[mfiPeriodKey] = float14
	mappalopalous[mfiLowKey] = "14"
	err = s.SetCustomSettings(mappalopalous)
	assert.ErrorIs(t, err, base.ErrInvalidCustomSettings)

	mappalopalous[mfiLowKey] = float14
	mappalopalous[mfiHighKey] = "14"
	err = s.SetCustomSettings(mappalopalous)
	assert.ErrorIs(t, err, base.ErrInvalidCustomSettings)

	mappalopalous[mfiHighKey] = float14
	mappalopalous["lol"] = float14
	err = s.SetCustomSettings(mappalopalous)
	assert.ErrorIs(t, err, base.ErrInvalidCustomSettings)

	t.Run("period bounds", func(t *testing.T) {
		t.Parallel()
		for _, period := range []float64{0, 1, 1.9, 100_000.5, 100_001, math.Inf(1), math.NaN()} {
			t.Run("rejects "+strconv.FormatFloat(period, 'g', -1, 64), func(t *testing.T) {
				t.Parallel()
				err := (&Strategy{}).SetCustomSettings(map[string]any{mfiPeriodKey: period})
				assert.ErrorIs(t, err, base.ErrInvalidCustomSettings, "SetCustomSettings should reject the mfi-period")
			})
		}
		for _, period := range []float64{2, 2.5, 100_000} {
			t.Run("accepts "+strconv.FormatFloat(period, 'g', -1, 64), func(t *testing.T) {
				t.Parallel()
				err := (&Strategy{}).SetCustomSettings(map[string]any{mfiPeriodKey: period})
				assert.NoError(t, err, "SetCustomSettings should accept the mfi-period")
			})
		}
	})
}

func TestOnSignal(t *testing.T) {
	t.Parallel()
	s := Strategy{}
	_, err := s.OnSignal(nil, nil, nil)
	assert.ErrorIs(t, err, errStrategyOnlySupportsSimultaneousProcessing)
}

func TestOnSignals(t *testing.T) {
	t.Parallel()
	s := Strategy{}
	_, err := s.OnSignal(nil, nil, nil)
	assert.ErrorIs(t, err, errStrategyOnlySupportsSimultaneousProcessing)

	dInsert := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	exch := "binance"
	a := asset.Spot
	p := currency.NewBTCUSDT()
	d := &data.Base{}
	err = d.SetStream([]data.Event{&eventkline.Kline{
		Base: &event.Base{
			Exchange:     exch,
			Time:         dInsert,
			Interval:     gctkline.OneDay,
			CurrencyPair: p,
			AssetType:    a,
		},
		Open:   decimal.NewFromInt(1337),
		Close:  decimal.NewFromInt(1337),
		Low:    decimal.NewFromInt(1337),
		High:   decimal.NewFromInt(1337),
		Volume: decimal.NewFromInt(1337),
	}})
	assert.NoError(t, err)

	_, err = d.Next()
	assert.NoError(t, err)

	da := &kline.DataFromKline{
		Item:        &gctkline.Item{},
		Base:        d,
		RangeHolder: &gctkline.IntervalRangeHolder{},
	}
	_, err = s.OnSimultaneousSignals([]data.Handler{da}, nil, nil)
	if !strings.Contains(err.Error(), errStrategyCurrencyRequirements.Error()) {
		// common.Errs type doesn't keep type
		t.Errorf("received: %v, expected: %v", err, errStrategyCurrencyRequirements)
	}

	_, err = s.OnSimultaneousSignals([]data.Handler{da, da, da, da}, nil, nil)
	if !strings.Contains(err.Error(), base.ErrTooMuchBadData.Error()) {
		// common.Errs type doesn't keep type
		t.Errorf("received: %v, expected: %v", err, base.ErrTooMuchBadData)
	}

	t.Run("ranks on the last candle's MFI", func(t *testing.T) {
		t.Parallel()
		markets := []struct {
			pair    currency.Pair
			prices  []float64
			volumes []float64
			want    order.Side
		}{
			{
				// Rising throughout: MFI 100, the highest
				pair:    currency.NewBTCUSDT(),
				prices:  []float64{1, 2, 3, 4, 5, 6, 7},
				volumes: []float64{1000, 1000, 1000, 1000, 1000, 1000, 1000},
				want:    order.Sell,
			},
			{
				// Falling throughout: MFI 0, the lowest
				pair:    currency.NewPair(currency.ETH, currency.USDT),
				prices:  []float64{7, 6, 5, 4, 3, 2, 1},
				volumes: []float64{1000, 1000, 1000, 1000, 1000, 1000, 1000},
				want:    order.Buy,
			},
			{
				// Last two flows of +5000 and -1000: MFI 250/3, the second highest
				pair:    currency.NewPair(currency.LTC, currency.USDT),
				prices:  []float64{1, 2, 1, 2, 1, 5, 1},
				volumes: []float64{1000, 1000, 1000, 1000, 1000, 1000, 1000},
				want:    order.Sell,
			},
			{
				// First window's money flow below one, last two flows of +20 and -6: MFI 1000/13,
				// above mfi-high but only the third highest
				pair:    currency.NewPair(currency.XRP, currency.USDT),
				prices:  []float64{0.0001, 0.0002, 0.0003, 0.0002, 0.0003, 0.0004, 0.0003},
				volumes: []float64{50, 50, 50, 50000, 50000, 50000, 20000},
				want:    order.DoNothing,
			},
		}

		funds, err := funding.SetupFundingManager(&engine.ExchangeManager{}, false, true, false)
		require.NoError(t, err, "SetupFundingManager must not error")
		handlers := make([]data.Handler, len(markets))
		for i, m := range markets {
			candles := make([]gctkline.Candle, len(m.prices))
			for j := range candles {
				candles[j] = gctkline.Candle{
					Time:   dInsert.Add(time.Duration(j) * gctkline.OneDay.Duration()),
					Open:   m.prices[j],
					High:   m.prices[j],
					Low:    m.prices[j],
					Close:  m.prices[j],
					Volume: m.volumes[j],
				}
			}
			h := &kline.DataFromKline{
				Item: &gctkline.Item{Exchange: exch, Pair: m.pair, Asset: a, Interval: gctkline.OneDay, Candles: candles},
				Base: &data.Base{},
			}
			require.NoError(t, h.Load(), "Load must not error")
			ranges, err := gctkline.CalculateCandleDateRanges(dInsert, candles[len(candles)-1].Time.Add(gctkline.OneDay.Duration()), gctkline.OneDay, 100000)
			require.NoError(t, err, "CalculateCandleDateRanges must not error")
			h.RangeHolder = ranges
			require.NoError(t, h.RangeHolder.SetHasDataFromCandles(candles), "SetHasDataFromCandles must not error")
			for range candles {
				_, err = h.Next()
				require.NoError(t, err, "Next must not error")
			}
			handlers[i] = h

			baseFunds, err := funding.CreateItem(exch, a, m.pair.Base, decimal.Zero, decimal.Zero)
			require.NoError(t, err, "CreateItem must not error")
			quoteFunds, err := funding.CreateItem(exch, a, m.pair.Quote, decimal.NewFromInt(1000), decimal.Zero)
			require.NoError(t, err, "CreateItem must not error")
			pairFunds, err := funding.CreatePair(baseFunds, quoteFunds)
			require.NoError(t, err, "CreatePair must not error")
			require.NoError(t, funds.AddPair(pairFunds), "AddPair must not error")
		}

		ranking := Strategy{}
		ranking.SetDefaults()
		require.NoError(t, ranking.SetCustomSettings(map[string]any{mfiPeriodKey: float64(2)}), "SetCustomSettings must not error")
		resp, err := ranking.OnSimultaneousSignals(handlers, funds, nil)
		require.NoError(t, err, "OnSimultaneousSignals must not error")
		require.Len(t, resp, len(markets), "OnSimultaneousSignals must return one signal per market")
		got := make(map[currency.Pair]order.Side, len(resp))
		for _, ev := range resp {
			got[ev.Pair()] = ev.GetDirection()
		}
		for _, m := range markets {
			assert.Equalf(t, m.want, got[m.pair], "OnSimultaneousSignals should rank %s on its last candle's MFI", m.pair)
		}
	})
}

func TestSetDefaults(t *testing.T) {
	t.Parallel()
	s := Strategy{}
	s.SetDefaults()
	if !s.mfiHigh.Equal(decimal.NewFromInt(70)) {
		t.Error("expected 70")
	}
	if !s.mfiLow.Equal(decimal.NewFromInt(30)) {
		t.Error("expected 30")
	}
	if !s.mfiPeriod.Equal(decimal.NewFromInt(14)) {
		t.Error("expected 14")
	}
}

func TestSelectTopAndBottomPerformers(t *testing.T) {
	t.Parallel()
	s := Strategy{}
	s.SetDefaults()
	_, err := s.selectTopAndBottomPerformers(nil, nil)
	assert.NoError(t, err)

	b := &event.Base{}
	fundEvents := []mfiFundEvent{
		{
			event: &signal.Signal{
				Base:       b,
				ClosePrice: decimal.NewFromInt(99),
				Direction:  order.DoNothing,
			},
			mfi: decimal.NewFromInt(99),
		},
		{
			event: &signal.Signal{
				Base:       b,
				ClosePrice: decimal.NewFromInt(98),
				Direction:  order.DoNothing,
			},
			mfi: decimal.NewFromInt(98),
		},
		{
			event: &signal.Signal{
				Base:       b,
				ClosePrice: decimal.NewFromInt(1),
				Direction:  order.DoNothing,
			},
			mfi: decimal.NewFromInt(1),
		},
		{
			event: &signal.Signal{
				Base:       b,
				ClosePrice: decimal.NewFromInt(2),
				Direction:  order.DoNothing,
			},
			mfi: decimal.NewFromInt(2),
		},
		{
			event: &signal.Signal{
				Base:       b,
				ClosePrice: decimal.NewFromInt(50),
				Direction:  order.DoNothing,
			},
			mfi: decimal.NewFromInt(50),
		},
	}
	resp, err := s.selectTopAndBottomPerformers(fundEvents, nil)
	assert.NoError(t, err)

	if len(resp) != 5 {
		t.Error("expected 5 events")
	}
	for i := range resp {
		switch resp[i].GetDirection() {
		case order.Buy:
			if !resp[i].GetClosePrice().Equal(decimal.NewFromInt(1)) && !resp[i].GetClosePrice().Equal(decimal.NewFromInt(2)) {
				t.Error("expected 1 or 2")
			}
		case order.Sell:
			if !resp[i].GetClosePrice().Equal(decimal.NewFromInt(99)) && !resp[i].GetClosePrice().Equal(decimal.NewFromInt(98)) {
				t.Error("expected 99 or 98")
			}
		case order.DoNothing:
			if !resp[i].GetClosePrice().Equal(decimal.NewFromInt(50)) {
				t.Error("expected 50")
			}
		}
	}
}
