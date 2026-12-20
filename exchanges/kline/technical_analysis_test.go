package kline

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	talib "ta-lib.github.io/go"
)

// risingPrices returns n prices, each one above the last
func risingPrices(n int) []float64 {
	prices := make([]float64, n)
	for i := range prices {
		prices[i] = float64(i + 1)
	}
	return prices
}

func TestGetOHLC(t *testing.T) {
	t.Parallel()
	if (&Item{Candles: []Candle{{Open: 1337}}}).GetOHLC() == nil {
		t.Fatal("unexpected value")
	}
}

func TestGetAverageTrueRange(t *testing.T) {
	t.Parallel()

	var ohlc *OHLC
	_, err := ohlc.GetAverageTrueRange(0)
	require.ErrorIs(t, err, errNilOHLC)

	ohlc = &OHLC{}
	_, err = ohlc.GetAverageTrueRange(0)
	require.ErrorIs(t, err, ErrInvalidPeriod)

	_, err = ohlc.GetAverageTrueRange(9)
	require.ErrorIs(t, err, errNoData)

	ohlc.High = append(ohlc.High, 1337)
	_, err = ohlc.GetAverageTrueRange(9)
	require.ErrorIs(t, err, errNoData)

	ohlc.Low = append(ohlc.Low, 1337)
	_, err = ohlc.GetAverageTrueRange(9)
	require.ErrorIs(t, err, errNoData)

	ohlc.Close = append(ohlc.Close, 1337)
	_, err = ohlc.GetAverageTrueRange(9)
	require.ErrorIs(t, err, ErrInvalidPeriod)

	_, err = ohlc.GetAverageTrueRange(1)
	require.NoError(t, err)

	wrap := Item{Candles: []Candle{{High: 1337, Low: 1337, Close: 1337}}}
	_, err = wrap.GetAverageTrueRange(1)
	require.NoError(t, err)

	t.Run("period equal to the candle count", func(t *testing.T) {
		t.Parallel()
		ohlc := &OHLC{High: []float64{3, 4, 5}, Low: []float64{1, 2, 3}, Close: []float64{2, 3, 4}}
		_, err := ohlc.GetAverageTrueRange(3)
		assert.ErrorIs(t, err, ErrInvalidPeriod, "GetAverageTrueRange should reject a period equal to the candle count")
		_, err = ohlc.GetAverageTrueRange(2)
		assert.NoError(t, err, "GetAverageTrueRange should accept a period below the candle count")
	})

	t.Run("unequal data set lengths", func(t *testing.T) {
		t.Parallel()
		ohlc := &OHLC{High: []float64{3, 4, 5}, Low: []float64{1, 2}, Close: []float64{2, 3, 4}}
		_, err := ohlc.GetAverageTrueRange(2)
		assert.ErrorIs(t, err, errInvalidDataSetLengths, "GetAverageTrueRange should reject lows shorter than closes")
		ohlc = &OHLC{High: []float64{3, 4}, Low: []float64{1, 2, 3}, Close: []float64{2, 3, 4}}
		_, err = ohlc.GetAverageTrueRange(2)
		assert.ErrorIs(t, err, errInvalidDataSetLengths, "GetAverageTrueRange should reject highs shorter than closes")
	})

	t.Run("largest period TA-Lib computes", func(t *testing.T) {
		t.Parallel()
		prices := risingPrices(100_002)
		ohlc := &OHLC{High: prices, Low: prices, Close: prices}
		_, err := ohlc.GetAverageTrueRange(100_000)
		require.NoError(t, err, "GetAverageTrueRange must not error at a period of 100,000")
		_, err = ohlc.GetAverageTrueRange(100_001)
		assert.ErrorIs(t, err, ErrInvalidPeriod, "GetAverageTrueRange should reject a period above 100,000")
	})

	t.Run("values", func(t *testing.T) {
		t.Parallel()
		ohlc := &OHLC{High: []float64{3, 4, 5, 6}, Low: []float64{1, 2, 3, 4}, Close: []float64{2, 3, 4, 5}}
		got, err := ohlc.GetAverageTrueRange(2)
		require.NoError(t, err, "GetAverageTrueRange must not error")
		assert.InDeltaSlice(t, []float64{0, 0, 2, 2}, got, 1e-12, "GetAverageTrueRange should average the true ranges of two from the candle after the first full period")
	})
}

func TestGetBollingerBands(t *testing.T) {
	t.Parallel()

	var ohlc *OHLC
	_, err := ohlc.GetBollingerBands(0, 0, 0, 5)
	require.ErrorIs(t, err, errNilOHLC)

	ohlc = &OHLC{}
	_, err = ohlc.GetBollingerBands(0, 0, 0, 5)
	require.ErrorIs(t, err, ErrInvalidPeriod)

	_, err = ohlc.GetBollingerBands(9, 0, 0, 5)
	require.ErrorIs(t, err, errInvalidDeviationMultiplier)

	_, err = ohlc.GetBollingerBands(9, 1, 0, 5)
	require.ErrorIs(t, err, errInvalidDeviationMultiplier)

	_, err = ohlc.GetBollingerBands(9, 1, 1, 5)
	require.ErrorIs(t, err, errNoData)

	ohlc.Close = append(ohlc.Close, 1337, 1337, 1337, 1337, 1337, 1337, 1337, 1337, 1337)
	_, err = ohlc.GetBollingerBands(10, 1, 1, 5)
	require.ErrorIs(t, err, ErrInvalidPeriod)

	_, err = ohlc.GetBollingerBands(9, 1, 1, 5)
	require.ErrorIs(t, err, ErrInvalidMovingAverageType)

	_, err = ohlc.GetBollingerBands(9, 1, 1, talib.MATypeSMA)
	require.NoError(t, err)

	_, err = ohlc.GetBollingerBands(1, 1, 1, talib.MATypeSMA)
	require.ErrorIs(t, err, ErrInvalidPeriod, "GetBollingerBands must reject a period of one")

	wrap := Item{Candles: []Candle{{Close: 1337}, {Close: 1337}, {Close: 1337}, {Close: 1337}, {Close: 1337}, {Close: 1337}, {Close: 1337}, {Close: 1337}, {Close: 1337}}}
	_, err = wrap.GetBollingerBands(9, 1, 1, talib.MATypeEMA)
	require.NoError(t, err)

	t.Run("largest period TA-Lib computes", func(t *testing.T) {
		t.Parallel()
		ohlc := &OHLC{Close: risingPrices(10_001)}
		_, err := ohlc.GetBollingerBands(10_000, 2, 2, talib.MATypeSMA)
		require.NoError(t, err, "GetBollingerBands must not error at a period of 10,000")
		_, err = ohlc.GetBollingerBands(10_001, 2, 2, talib.MATypeSMA)
		assert.ErrorIs(t, err, ErrInvalidPeriod, "GetBollingerBands should reject a period above 10,000")
	})

	t.Run("deviation multipliers TA-Lib has no band for", func(t *testing.T) {
		t.Parallel()
		ohlc := &OHLC{Close: []float64{1, 2, 3}}
		for _, dev := range []float64{math.NaN(), math.Inf(1), math.MaxFloat64} {
			_, err := ohlc.GetBollingerBands(2, dev, 2, talib.MATypeSMA)
			assert.ErrorIsf(t, err, errInvalidDeviationMultiplier, "GetBollingerBands should reject an upper deviation multiplier of %v", dev)
			_, err = ohlc.GetBollingerBands(2, 2, dev, talib.MATypeSMA)
			assert.ErrorIsf(t, err, errInvalidDeviationMultiplier, "GetBollingerBands should reject a lower deviation multiplier of %v", dev)
		}
	})

	t.Run("low priced closes", func(t *testing.T) {
		t.Parallel()
		ohlc := &OHLC{Close: []float64{0.0000010, 0.0000011, 0.0000010, 0.0000011}}
		got, err := ohlc.GetBollingerBands(4, 2, 2, talib.MATypeSMA)
		require.NoError(t, err, "GetBollingerBands must not error")
		assert.InDelta(t, 0.00000115, got.Upper[3], 1e-15, "GetBollingerBands upper band should sit two standard deviations of 0.00000005 above the mean")
		assert.InDelta(t, 0.00000105, got.Middle[3], 1e-15, "GetBollingerBands middle band should be the mean")
		assert.InDelta(t, 0.00000095, got.Lower[3], 1e-15, "GetBollingerBands lower band should sit two standard deviations of 0.00000005 below the mean")
		assert.Equal(t, []float64{0, 0, 0}, got.Upper[:3], "GetBollingerBands should leave zero before the first full period")
	})

	t.Run("equal closes", func(t *testing.T) {
		t.Parallel()
		ohlc := &OHLC{Close: []float64{0.3, 0.3, 0.3, 0.3}}
		for _, m := range []talib.MAType{talib.MATypeSMA, talib.MATypeEMA} {
			got, err := ohlc.GetBollingerBands(3, 2, 2, m)
			require.NoErrorf(t, err, "GetBollingerBands must not error for moving average type %d", m)
			assert.InDeltaf(t, 0.3, got.Upper[3], 1e-15, "GetBollingerBands upper band should meet the mean for moving average type %d", m)
			assert.InDeltaf(t, 0.3, got.Lower[3], 1e-15, "GetBollingerBands lower band should meet the mean for moving average type %d", m)
		}
	})
}

func TestGetCorrelationCoefficient(t *testing.T) {
	t.Parallel()

	var ohlc *OHLC
	_, err := ohlc.GetCorrelationCoefficient(nil, 0)
	require.ErrorIs(t, err, errNilOHLC)

	ohlc = &OHLC{}
	_, err = ohlc.GetCorrelationCoefficient(nil, 0)
	require.ErrorIs(t, err, ErrInvalidPeriod)

	_, err = ohlc.GetCorrelationCoefficient(nil, 1)
	require.ErrorIs(t, err, ErrInvalidPeriod)

	_, err = ohlc.GetCorrelationCoefficient(nil, 2)
	require.ErrorIs(t, err, errNilOHLC)

	_, err = ohlc.GetCorrelationCoefficient(&OHLC{}, 9)
	require.ErrorIs(t, err, errNoData)

	ohlc.Close = append(ohlc.Close, 1337, 1337)

	_, err = ohlc.GetCorrelationCoefficient(&OHLC{}, 9)
	require.ErrorIs(t, err, errNoData)

	_, err = ohlc.GetCorrelationCoefficient(&OHLC{Close: []float64{1337}}, 2)
	require.ErrorIs(t, err, ErrInvalidPeriod)

	ohlc.Close = append(ohlc.Close, 1337)
	_, err = ohlc.GetCorrelationCoefficient(&OHLC{Close: []float64{1337, 1337}}, 2)
	require.ErrorIs(t, err, errInvalidDataSetLengths)

	_, err = ohlc.GetCorrelationCoefficient(&OHLC{Close: []float64{1337, 1337, 1337}}, 2)
	require.NoError(t, err)

	wrap := Item{Candles: []Candle{{Close: 1337}, {Close: 1337}, {Close: 1337}}}
	_, err = wrap.GetCorrelationCoefficient(&Item{Candles: []Candle{{Close: 1337}, {Close: 1337}, {Close: 1337}}}, 2)
	require.NoError(t, err)

	t.Run("largest period TA-Lib computes", func(t *testing.T) {
		t.Parallel()
		prices := risingPrices(100_001)
		_, err := (&OHLC{Close: prices}).GetCorrelationCoefficient(&OHLC{Close: prices}, 100_000)
		require.NoError(t, err, "GetCorrelationCoefficient must not error at a period of 100,000")
		_, err = (&OHLC{Close: prices}).GetCorrelationCoefficient(&OHLC{Close: prices}, 100_001)
		assert.ErrorIs(t, err, ErrInvalidPeriod, "GetCorrelationCoefficient should reject a period above 100,000")
	})

	t.Run("closes that move little", func(t *testing.T) {
		t.Parallel()
		ohlc := &OHLC{Close: []float64{60000, 60000.01}}
		got, err := ohlc.GetCorrelationCoefficient(&OHLC{Close: []float64{60000, 60000.5}}, 2)
		require.NoError(t, err, "GetCorrelationCoefficient must not error")
		assert.InDelta(t, 1.0, got[1], 1e-9, "GetCorrelationCoefficient should give 1 for two closes rising in both sets")
		got, err = ohlc.GetCorrelationCoefficient(&OHLC{Close: []float64{60000.5, 60000}}, 2)
		require.NoError(t, err, "GetCorrelationCoefficient must not error")
		assert.InDelta(t, -1.0, got[1], 1e-9, "GetCorrelationCoefficient should give -1 for two closes moving in opposite directions")
	})

	t.Run("window without movement", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			closes      []float64
			otherCloses []float64
			period      int64
		}{
			{name: "0.1 against rising", closes: []float64{0.1, 0.1, 0.1}, otherCloses: []float64{100, 101, 102}, period: 3},
			{name: "0.3 against rising", closes: []float64{0.3, 0.3, 0.3}, otherCloses: []float64{100, 101, 102}, period: 3},
			{name: "60000.01 against rising", closes: []float64{60000.01, 60000.01, 60000.01}, otherCloses: []float64{100, 101, 102}, period: 3},
			{name: "60000 against rising", closes: []float64{60000, 60000, 60000}, otherCloses: []float64{100, 101, 102}, period: 3},
			{name: "rising against 1.0001", closes: []float64{100, 101}, otherCloses: []float64{1.0001, 1.0001}, period: 2},
			{name: "both flat", closes: []float64{0.1, 0.1, 0.1}, otherCloses: []float64{0.3, 0.3, 0.3}, period: 3},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got, err := (&OHLC{Close: tc.closes}).GetCorrelationCoefficient(&OHLC{Close: tc.otherCloses}, tc.period)
				require.NoError(t, err, "GetCorrelationCoefficient must not error")
				assert.Zero(t, got[len(got)-1], "GetCorrelationCoefficient should give 0 where a set's closes do not move")
			})
		}
	})
}

func TestGetSimpleMovingAverage(t *testing.T) {
	t.Parallel()

	var ohlc *OHLC
	_, err := ohlc.GetSimpleMovingAverage(nil, 0)
	require.ErrorIs(t, err, errNilOHLC)

	ohlc = &OHLC{}
	_, err = ohlc.GetSimpleMovingAverage(nil, 0)
	require.ErrorIs(t, err, ErrInvalidPeriod)

	_, err = ohlc.GetSimpleMovingAverage(nil, 9)
	require.ErrorIs(t, err, errNoData)

	_, err = ohlc.GetSimpleMovingAverage([]float64{1337}, 9)
	require.ErrorIs(t, err, ErrInvalidPeriod)

	_, err = ohlc.GetSimpleMovingAverage([]float64{1337, 1337}, 2)
	require.NoError(t, err)

	wrap := Item{Candles: []Candle{{Close: 1337}, {Close: 1337}}}
	_, err = wrap.GetSimpleMovingAverageOnClose(2)
	require.NoError(t, err)

	t.Run("largest period TA-Lib computes", func(t *testing.T) {
		t.Parallel()
		prices := risingPrices(100_001)
		_, err := (&OHLC{}).GetSimpleMovingAverage(prices, 100_000)
		require.NoError(t, err, "GetSimpleMovingAverage must not error at a period of 100,000")
		_, err = (&OHLC{}).GetSimpleMovingAverage(prices, 100_001)
		assert.ErrorIs(t, err, ErrInvalidPeriod, "GetSimpleMovingAverage should reject a period above 100,000")
	})

	t.Run("values", func(t *testing.T) {
		t.Parallel()
		got, err := (&OHLC{}).GetSimpleMovingAverage([]float64{1, 2, 3, 4}, 2)
		require.NoError(t, err, "GetSimpleMovingAverage must not error")
		assert.InDeltaSlice(t, []float64{0, 1.5, 2.5, 3.5}, got, 1e-12, "GetSimpleMovingAverage should average each pair from the first full period")
	})
}

func TestGetExponentialMovingAverage(t *testing.T) {
	t.Parallel()

	var ohlc *OHLC
	_, err := ohlc.GetExponentialMovingAverage(nil, 0)
	require.ErrorIs(t, err, errNilOHLC)

	ohlc = &OHLC{}
	_, err = ohlc.GetExponentialMovingAverage(nil, 0)
	require.ErrorIs(t, err, ErrInvalidPeriod)

	_, err = ohlc.GetExponentialMovingAverage(nil, 9)
	require.ErrorIs(t, err, errNoData)

	_, err = ohlc.GetExponentialMovingAverage([]float64{1337}, 9)
	require.ErrorIs(t, err, ErrInvalidPeriod)

	_, err = ohlc.GetExponentialMovingAverage([]float64{1337, 1337, 1337}, 2)
	require.NoError(t, err)

	wrap := Item{Candles: []Candle{{Close: 1337}, {Close: 1337}, {Close: 1337}}}
	_, err = wrap.GetExponentialMovingAverageOnClose(2)
	require.NoError(t, err)

	t.Run("largest period TA-Lib computes", func(t *testing.T) {
		t.Parallel()
		prices := risingPrices(100_001)
		_, err := (&OHLC{}).GetExponentialMovingAverage(prices, 100_000)
		require.NoError(t, err, "GetExponentialMovingAverage must not error at a period of 100,000")
		_, err = (&OHLC{}).GetExponentialMovingAverage(prices, 100_001)
		assert.ErrorIs(t, err, ErrInvalidPeriod, "GetExponentialMovingAverage should reject a period above 100,000")
	})

	t.Run("values", func(t *testing.T) {
		t.Parallel()
		got, err := (&OHLC{}).GetExponentialMovingAverage([]float64{1, 2, 3, 6}, 2)
		require.NoError(t, err, "GetExponentialMovingAverage must not error")
		assert.InDeltaSlice(t, []float64{0, 1.5, 2.5, 29.0 / 6}, got, 1e-12, "GetExponentialMovingAverage should start from the first period's mean and weight each later price by two thirds")
	})
}

func TestGetMovingAverageConvergenceDivergence(t *testing.T) {
	t.Parallel()

	var ohlc *OHLC
	_, err := ohlc.GetMovingAverageConvergenceDivergence(nil, 0, 0, 0)
	require.ErrorIs(t, err, errNilOHLC)

	ohlc = &OHLC{}
	_, err = ohlc.GetMovingAverageConvergenceDivergence(nil, 0, 0, 0)
	require.ErrorIs(t, err, ErrInvalidPeriod)

	_, err = ohlc.GetMovingAverageConvergenceDivergence(nil, 1, 2, 1)
	require.ErrorIs(t, err, ErrInvalidPeriod)

	_, err = ohlc.GetMovingAverageConvergenceDivergence(nil, 2, 0, 0)
	require.ErrorIs(t, err, ErrInvalidPeriod)

	_, err = ohlc.GetMovingAverageConvergenceDivergence(nil, 2, 2, 0)
	require.ErrorIs(t, err, ErrInvalidPeriod)

	_, err = ohlc.GetMovingAverageConvergenceDivergence(nil, 2, 3, 0)
	require.ErrorIs(t, err, ErrInvalidPeriod)

	_, err = ohlc.GetMovingAverageConvergenceDivergence(nil, 2, 3, 1)
	require.ErrorIs(t, err, errNoData)

	_, err = ohlc.GetMovingAverageConvergenceDivergence([]float64{1337}, 2, 3, 2)
	require.ErrorIs(t, err, ErrNotEnoughData)

	_, err = ohlc.GetMovingAverageConvergenceDivergence([]float64{1337, 1337, 1337, 1337, 1337, 1337, 1337, 1337}, 2, 3, 1)
	require.NoError(t, err)

	wrap := Item{Candles: []Candle{{Close: 1337}, {Close: 1337}, {Close: 1337}, {Close: 1337}, {Close: 1337}, {Close: 1337}, {Close: 1337}, {Close: 1337}}}
	_, err = wrap.GetMovingAverageConvergenceDivergenceOnClose(2, 3, 1)
	require.NoError(t, err)

	t.Run("periods too large to add", func(t *testing.T) {
		t.Parallel()
		_, err := (&OHLC{}).GetMovingAverageConvergenceDivergence([]float64{1337, 1337, 1337}, 2, 3, math.MaxInt64)
		assert.ErrorIs(t, err, ErrNotEnoughData, "GetMovingAverageConvergenceDivergence should reject periods whose sum overflows")
	})

	t.Run("largest period TA-Lib computes", func(t *testing.T) {
		t.Parallel()
		prices := risingPrices(100_001)
		_, err := (&OHLC{}).GetMovingAverageConvergenceDivergence(prices, 2, 100_000, 1)
		require.NoError(t, err, "GetMovingAverageConvergenceDivergence must not error at a slow period of 100,000")
		_, err = (&OHLC{}).GetMovingAverageConvergenceDivergence(prices, 2, 100_001, 1)
		assert.ErrorIs(t, err, ErrInvalidPeriod, "GetMovingAverageConvergenceDivergence should reject a slow period above 100,000")
	})

	t.Run("values", func(t *testing.T) {
		t.Parallel()
		// On prices rising by one a moving average of n trails the price by (n-1)/2
		got, err := (&OHLC{}).GetMovingAverageConvergenceDivergence([]float64{1, 2, 3, 4, 5, 6, 7, 8}, 2, 4, 2)
		require.NoError(t, err, "GetMovingAverageConvergenceDivergence must not error")
		assert.InDeltaSlice(t, []float64{0, 0, 0, 0, 1, 1, 1, 1}, got.Results, 1e-12, "GetMovingAverageConvergenceDivergence should give the gap between the averages from the candle the signal is ready")
		assert.InDeltaSlice(t, []float64{0, 0, 0, 0, 1, 1, 1, 1}, got.SignalVals, 1e-12, "GetMovingAverageConvergenceDivergence signal should follow a constant MACD")
		assert.InDeltaSlice(t, []float64{0, 0, 0, 0, 0, 0, 0, 0}, got.Histogram, 1e-12, "GetMovingAverageConvergenceDivergence histogram should be zero where MACD equals its signal")
	})
}

func TestGetMoneyFlowIndex(t *testing.T) {
	t.Parallel()

	var ohlc *OHLC
	_, err := ohlc.GetMoneyFlowIndex(0)
	require.ErrorIs(t, err, errNilOHLC)

	ohlc = &OHLC{}
	_, err = ohlc.GetMoneyFlowIndex(0)
	require.ErrorIs(t, err, ErrInvalidPeriod)

	_, err = ohlc.GetMoneyFlowIndex(9)
	require.ErrorIs(t, err, errNoData)

	ohlc.High = append(ohlc.High, 1337, 1337, 1337, 1337, 1337, 1337)
	_, err = ohlc.GetMoneyFlowIndex(9)
	require.ErrorIs(t, err, errNoData)

	ohlc.Low = append(ohlc.Low, 1337, 1337, 1337, 1337, 1337, 1337)
	_, err = ohlc.GetMoneyFlowIndex(9)
	require.ErrorIs(t, err, errNoData)

	ohlc.Close = append(ohlc.Close, 1337, 1337, 1337, 1337, 1337, 1337)
	_, err = ohlc.GetMoneyFlowIndex(9)
	require.ErrorIs(t, err, errNoData)

	ohlc.Volume = append(ohlc.Volume, 1337, 1337, 1337, 1337, 1337)
	_, err = ohlc.GetMoneyFlowIndex(5)
	require.ErrorIs(t, err, errInvalidDataSetLengths)

	ohlc.Volume = append(ohlc.Volume, 1337)
	_, err = ohlc.GetMoneyFlowIndex(6)
	require.ErrorIs(t, err, ErrInvalidPeriod)

	_, err = ohlc.GetMoneyFlowIndex(3)
	require.NoError(t, err)

	wrap := Item{Candles: []Candle{
		{Close: 1337, High: 1337, Low: 1337, Volume: 1337},
		{Close: 1337, High: 1337, Low: 1337, Volume: 1337},
		{Close: 1337, High: 1337, Low: 1337, Volume: 1337},
	}}
	_, err = wrap.GetMoneyFlowIndex(2)
	require.NoError(t, err)

	_, err = wrap.GetMoneyFlowIndex(1)
	require.ErrorIs(t, err, ErrInvalidPeriod, "GetMoneyFlowIndex must reject a period of one")

	t.Run("largest period TA-Lib computes", func(t *testing.T) {
		t.Parallel()
		prices := risingPrices(100_002)
		ohlc := &OHLC{High: prices, Low: prices, Close: prices, Volume: prices}
		_, err := ohlc.GetMoneyFlowIndex(100_000)
		require.NoError(t, err, "GetMoneyFlowIndex must not error at a period of 100,000")
		_, err = ohlc.GetMoneyFlowIndex(100_001)
		assert.ErrorIs(t, err, ErrInvalidPeriod, "GetMoneyFlowIndex should reject a period above 100,000")
	})

	t.Run("first window money flow below one", func(t *testing.T) {
		t.Parallel()
		prices := []float64{0.0001, 0.0002, 0.0003, 0.0002, 0.0003, 0.0004, 0.0003}
		ohlc := &OHLC{High: prices, Low: prices, Close: prices, Volume: []float64{50, 50, 50, 50000, 50000, 50000, 50000}}
		got, err := ohlc.GetMoneyFlowIndex(2)
		require.NoError(t, err, "GetMoneyFlowIndex must not error")
		// Flows per candle from the second: +0.01, +0.015, -10, +15, +20, -15
		assert.InDeltaSlice(t, []float64{0, 0, 100, 1.5 / 10.015, 60, 100, 400.0 / 7}, got, 1e-9, "GetMoneyFlowIndex should keep every value on its own candle after a first window of little flow")
	})

	t.Run("money flow below one", func(t *testing.T) {
		t.Parallel()
		prices := []float64{0.0001, 0.0002, 0.0003, 0.0002}
		ohlc := &OHLC{High: prices, Low: prices, Close: prices, Volume: []float64{50, 50, 50, 50}}
		got, err := ohlc.GetMoneyFlowIndex(2)
		require.NoError(t, err, "GetMoneyFlowIndex must not error")
		assert.InDeltaSlice(t, []float64{0, 0, 100, 60}, got, 1e-9, "GetMoneyFlowIndex should weigh a rising flow of 0.015 against a falling flow of 0.01 on the last candle")
	})
}

func TestGetOnBalanceVolume(t *testing.T) {
	t.Parallel()

	var ohlc *OHLC
	_, err := ohlc.GetOnBalanceVolume()
	require.ErrorIs(t, err, errNilOHLC)

	ohlc = &OHLC{}
	_, err = ohlc.GetOnBalanceVolume()
	require.ErrorIs(t, err, errNoData)

	ohlc.Close = append(ohlc.Close, 1337, 1337, 1337, 1337, 1337, 1337)
	_, err = ohlc.GetOnBalanceVolume()
	require.ErrorIs(t, err, errNoData)

	ohlc.Volume = append(ohlc.Volume, 0.00000001)
	_, err = ohlc.GetOnBalanceVolume()
	require.ErrorIs(t, err, errInvalidDataSetLengths, "GetOnBalanceVolume must reject volumes shorter than closes")

	ohlc.Volume = append(ohlc.Volume, 1337, 1337, 1337, 1337, 1337)
	_, err = ohlc.GetOnBalanceVolume()
	require.NoError(t, err)

	wrap := Item{Candles: []Candle{{Close: 1337, Volume: 1337}}}
	_, err = wrap.GetOnBalanceVolume()
	require.NoError(t, err)

	t.Run("values", func(t *testing.T) {
		t.Parallel()
		got, err := (&OHLC{Close: []float64{10, 11, 10, 10}, Volume: []float64{5, 3, 2, 4}}).GetOnBalanceVolume()
		require.NoError(t, err, "GetOnBalanceVolume must not error")
		assert.InDeltaSlice(t, []float64{5, 8, 6, 6}, got, 1e-12, "GetOnBalanceVolume should start at the first volume, add on a rise, subtract on a fall and hold on an equal close")
	})
}

func TestGetRelativeStrengthIndex(t *testing.T) {
	t.Parallel()

	var ohlc *OHLC
	_, err := ohlc.GetRelativeStrengthIndex(nil, 0)
	require.ErrorIs(t, err, errNilOHLC)

	ohlc = &OHLC{}
	_, err = ohlc.GetRelativeStrengthIndex(nil, 0)
	require.ErrorIs(t, err, ErrInvalidPeriod)

	_, err = ohlc.GetRelativeStrengthIndex(nil, 9)
	require.ErrorIs(t, err, ErrNotEnoughData)

	_, err = ohlc.GetRelativeStrengthIndex([]float64{1337, 1337, 1337}, 9)
	require.ErrorIs(t, err, ErrInvalidPeriod)

	wrap := Item{Candles: []Candle{{Close: 1337}, {Close: 1337}, {Close: 1337}}}
	_, err = wrap.GetRelativeStrengthIndexOnClose(2)
	require.NoError(t, err)

	t.Run("period equal to the data length", func(t *testing.T) {
		t.Parallel()
		_, err := (&OHLC{}).GetRelativeStrengthIndex([]float64{1, 2, 3}, 3)
		assert.ErrorIs(t, err, ErrInvalidPeriod, "GetRelativeStrengthIndex should reject a period equal to the data length")
	})

	t.Run("largest period TA-Lib computes", func(t *testing.T) {
		t.Parallel()
		prices := risingPrices(100_002)
		_, err := (&OHLC{}).GetRelativeStrengthIndex(prices, 100_000)
		require.NoError(t, err, "GetRelativeStrengthIndex must not error at a period of 100,000")
		_, err = (&OHLC{}).GetRelativeStrengthIndex(prices, 100_001)
		assert.ErrorIs(t, err, ErrInvalidPeriod, "GetRelativeStrengthIndex should reject a period above 100,000")
	})

	t.Run("values", func(t *testing.T) {
		t.Parallel()
		got, err := (&OHLC{}).GetRelativeStrengthIndex([]float64{1, 2, 3, 2}, 2)
		require.NoError(t, err, "GetRelativeStrengthIndex must not error")
		assert.InDeltaSlice(t, []float64{0, 0, 100, 50}, got, 1e-12, "GetRelativeStrengthIndex should give 100 after two rises and 50 once the smoothed fall equals the smoothed rise")
	})

	t.Run("unchanged prices", func(t *testing.T) {
		t.Parallel()
		prices := make([]float64, 30)
		for i := range prices {
			prices[i] = 1.0001
		}
		got, err := (&OHLC{}).GetRelativeStrengthIndex(prices, 14)
		require.NoError(t, err, "GetRelativeStrengthIndex must not error")
		assert.InDelta(t, 50.0, got[len(got)-1], 1e-12, "GetRelativeStrengthIndex should be neutral where prices have neither risen nor fallen")
	})

	t.Run("long flat stretch", func(t *testing.T) {
		t.Parallel()
		// RSI is 75 on the fifth close, which the 100 candles after it repeat
		const flatFrom = 4
		prices := make([]float64, flatFrom+101)
		copy(prices, []float64{0.000001, 0.000002, 0.000003, 0.000002})
		for i := flatFrom; i < len(prices); i++ {
			prices[i] = 0.000003
		}
		got, err := (&OHLC{}).GetRelativeStrengthIndex(prices, 2)
		require.NoError(t, err, "GetRelativeStrengthIndex must not error")
		want := make([]float64, len(got)-flatFrom)
		for i := range want {
			want[i] = 75
		}
		assert.InDeltaSlice(t, want, got[flatFrom:], 1e-12, "GetRelativeStrengthIndex should hold its value through 100 candles of unmoved prices")
	})
}
