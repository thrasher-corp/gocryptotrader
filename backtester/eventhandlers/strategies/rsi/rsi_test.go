package rsi

import (
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/backtester/common"
	"github.com/thrasher-corp/gocryptotrader/backtester/data"
	"github.com/thrasher-corp/gocryptotrader/backtester/data/kline"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/strategies/base"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/event"
	eventkline "github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/kline"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/signal"
	"github.com/thrasher-corp/gocryptotrader/currency"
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

func TestSetCustomSettings(t *testing.T) {
	t.Parallel()
	s := Strategy{}
	err := s.SetCustomSettings(nil)
	assert.NoError(t, err)

	float14 := float64(14)
	mappalopalous := make(map[string]any)
	mappalopalous[rsiPeriodKey] = float14
	mappalopalous[rsiLowKey] = float14
	mappalopalous[rsiHighKey] = float14

	err = s.SetCustomSettings(mappalopalous)
	assert.NoError(t, err)

	mappalopalous[rsiPeriodKey] = "14"
	err = s.SetCustomSettings(mappalopalous)
	assert.ErrorIs(t, err, base.ErrInvalidCustomSettings)

	mappalopalous[rsiPeriodKey] = float14
	mappalopalous[rsiLowKey] = "14"
	err = s.SetCustomSettings(mappalopalous)
	assert.ErrorIs(t, err, base.ErrInvalidCustomSettings)

	mappalopalous[rsiLowKey] = float14
	mappalopalous[rsiHighKey] = "14"
	err = s.SetCustomSettings(mappalopalous)
	assert.ErrorIs(t, err, base.ErrInvalidCustomSettings)

	mappalopalous[rsiHighKey] = float14
	mappalopalous["lol"] = float14
	err = s.SetCustomSettings(mappalopalous)
	assert.ErrorIs(t, err, base.ErrInvalidCustomSettings)

	t.Run("period bounds", func(t *testing.T) {
		t.Parallel()
		for _, period := range []float64{0, 1, 1.9, 100_000.5, 100_001, math.Inf(1), math.NaN()} {
			t.Run("rejects "+strconv.FormatFloat(period, 'g', -1, 64), func(t *testing.T) {
				t.Parallel()
				err := (&Strategy{}).SetCustomSettings(map[string]any{rsiPeriodKey: period})
				assert.ErrorIs(t, err, base.ErrInvalidCustomSettings, "SetCustomSettings should reject the rsi-period")
			})
		}
		for _, period := range []float64{2, 2.5, 100_000} {
			t.Run("accepts "+strconv.FormatFloat(period, 'g', -1, 64), func(t *testing.T) {
				t.Parallel()
				err := (&Strategy{}).SetCustomSettings(map[string]any{rsiPeriodKey: period})
				assert.NoError(t, err, "SetCustomSettings should accept the rsi-period")
			})
		}
	})
}

func TestOnSignal(t *testing.T) {
	t.Parallel()
	s := Strategy{}
	_, err := s.OnSignal(nil, nil, nil)
	assert.ErrorIs(t, err, common.ErrNilEvent)

	dStart := time.Date(2020, 1, 0, 0, 0, 0, 0, time.UTC)
	dEnd := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	exch := "binance"
	a := asset.Spot
	p := currency.NewBTCUSDT()
	d := &data.Base{}
	err = d.SetStream([]data.Event{&eventkline.Kline{
		Base: &event.Base{
			Offset:       3,
			Exchange:     exch,
			Time:         dStart,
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
	var resp signal.Event
	_, err = s.OnSignal(da, nil, nil)
	require.ErrorIs(t, err, base.ErrTooMuchBadData)

	s.rsiPeriod = decimal.NewFromInt(1)
	_, err = s.OnSignal(da, nil, nil)
	assert.NoError(t, err)

	da.Item = &gctkline.Item{
		Exchange: exch,
		Pair:     p,
		Asset:    a,
		Interval: gctkline.OneDay,
		Candles: []gctkline.Candle{
			{
				Time:   dStart,
				Open:   1337,
				High:   1337,
				Low:    1337,
				Close:  1337,
				Volume: 1337,
			},
		},
	}
	err = da.Load()
	assert.NoError(t, err)

	ranger, err := gctkline.CalculateCandleDateRanges(dStart, dEnd, gctkline.OneDay, 100000)
	assert.NoError(t, err)

	da.RangeHolder = ranger
	err = da.RangeHolder.SetHasDataFromCandles(da.Item.Candles)
	assert.NoError(t, err)

	resp, err = s.OnSignal(da, nil, nil)
	assert.NoError(t, err)

	if resp.GetDirection() != order.DoNothing {
		t.Error("expected do nothing")
	}

	t.Run("unchanged prices", func(t *testing.T) {
		t.Parallel()
		candles := make([]gctkline.Candle, 20)
		for i := range candles {
			candles[i] = gctkline.Candle{
				Time:   dStart.Add(time.Duration(i) * gctkline.OneDay.Duration()),
				Open:   1337,
				High:   1337,
				Low:    1337,
				Close:  1337,
				Volume: 1337,
			}
		}
		flat := &kline.DataFromKline{
			Item: &gctkline.Item{Exchange: exch, Pair: p, Asset: a, Interval: gctkline.OneDay, Candles: candles},
			Base: &data.Base{},
		}
		require.NoError(t, flat.Load(), "Load must not error")
		ranges, err := gctkline.CalculateCandleDateRanges(dStart, candles[len(candles)-1].Time.Add(gctkline.OneDay.Duration()), gctkline.OneDay, 100000)
		require.NoError(t, err, "CalculateCandleDateRanges must not error")
		flat.RangeHolder = ranges
		require.NoError(t, flat.RangeHolder.SetHasDataFromCandles(candles), "SetHasDataFromCandles must not error")
		for range candles {
			_, err = flat.Next()
			require.NoError(t, err, "Next must not error")
		}

		flatStrategy := Strategy{}
		flatStrategy.SetDefaults()
		resp, err := flatStrategy.OnSignal(flat, nil, nil)
		require.NoError(t, err, "OnSignal must not error")
		assert.Equal(t, order.DoNothing, resp.GetDirection(), "OnSignal should not trade on prices that have not moved")
	})
}

func TestOnSignals(t *testing.T) {
	t.Parallel()
	s := Strategy{}
	_, err := s.OnSignal(nil, nil, nil)
	assert.ErrorIs(t, err, common.ErrNilEvent)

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
	if !strings.Contains(err.Error(), base.ErrTooMuchBadData.Error()) {
		// common.Errs type doesn't keep type
		t.Errorf("received: %v, expected: %v", err, base.ErrTooMuchBadData)
	}
}

func TestSetDefaults(t *testing.T) {
	t.Parallel()
	s := Strategy{}
	s.SetDefaults()
	if !s.rsiHigh.Equal(decimal.NewFromInt(70)) {
		t.Error("expected 70")
	}
	if !s.rsiLow.Equal(decimal.NewFromInt(30)) {
		t.Error("expected 30")
	}
	if !s.rsiPeriod.Equal(decimal.NewFromInt(14)) {
		t.Error("expected 14")
	}
}
