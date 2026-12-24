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

func TestAlignToCandles(t *testing.T) {
	t.Parallel()

	t.Run("no values", func(t *testing.T) {
		t.Parallel()
		out := []float64{1, 2, 3}
		alignToCandles(talib.OutRange{BegIdx: 2}, out)
		assert.Equal(t, []float64{1, 2, 3}, out, "alignToCandles should leave an output without values unchanged")
	})

	t.Run("values from a later candle", func(t *testing.T) {
		t.Parallel()
		first, second := []float64{1, 2, 3, 0}, []float64{4, 5, 6, 0}
		alignToCandles(talib.OutRange{BegIdx: 1, NBElement: 3}, first, second)
		assert.Equal(t, []float64{0, 1, 2, 3}, first, "alignToCandles should move the first output's values onto their candles")
		assert.Equal(t, []float64{0, 4, 5, 6}, second, "alignToCandles should move every output's values onto their candles")
	})
}

func TestErrTALibPeriod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		indicator string
		want      string
	}{
		{"money flow index", "get money flow index invalid period: TA_BAD_PARAM"},
		{"relative strength index", "get relative strength index invalid period: TA_BAD_PARAM"},
	} {
		t.Run(tc.indicator, func(t *testing.T) {
			t.Parallel()
			err := errTALibPeriod(tc.indicator, talib.BadParam)
			assert.ErrorIs(t, err, ErrInvalidPeriod, "errTALibPeriod should wrap ErrInvalidPeriod")
			assert.ErrorIs(t, err, talib.BadParam, "errTALibPeriod should keep TA-Lib's error")
			assert.EqualError(t, err, tc.want, "errTALibPeriod should name the indicator, then the invalid period and TA-Lib's error")
		})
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

	t.Run("gaps between candles", func(t *testing.T) {
		t.Parallel()
		// True ranges of 8, 7 and 4 come from a gap up, a gap down and the last candle's own range
		ohlc := &OHLC{High: []float64{3, 10, 3, 4}, Low: []float64{1, 8, 1, 0}, Close: []float64{2, 8, 2, 2}}
		for _, tc := range []struct {
			name   string
			period int64
			want   []float64
		}{
			{"period of one", 1, []float64{0, 8, 7, 4}},
			{"period of two", 2, []float64{0, 0, 7.5, 5.75}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got, err := ohlc.GetAverageTrueRange(tc.period)
				require.NoError(t, err, "GetAverageTrueRange must not error")
				require.Len(t, got, 4, "GetAverageTrueRange must return a value for each candle")
				assert.InDeltaSlice(t, tc.want, got, 1e-12, "GetAverageTrueRange should measure gaps from the previous close")
			})
		}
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
	require.ErrorIs(t, err, ErrInvalidDeviationMultiplier)

	_, err = ohlc.GetBollingerBands(9, 1, 0, 5)
	require.ErrorIs(t, err, ErrInvalidDeviationMultiplier)

	_, err = ohlc.GetBollingerBands(9, 1, 1, 5)
	require.ErrorIs(t, err, errNoData)

	ohlc.Close = append(ohlc.Close, 1337, 1337, 1337, 1337, 1337, 1337, 1337, 1337, 1337)
	_, err = ohlc.GetBollingerBands(10, 1, 1, 5)
	require.ErrorIs(t, err, ErrInvalidPeriod)

	_, err = ohlc.GetBollingerBands(9, 1, 1, 5)
	require.ErrorIs(t, err, ErrInvalidMovingAverageType)

	_, err = ohlc.GetBollingerBands(9, 1, 1, talib.MATypeSMA)
	require.NoError(t, err)

	wrap := Item{Candles: []Candle{{Close: 1337}, {Close: 1337}, {Close: 1337}, {Close: 1337}, {Close: 1337}, {Close: 1337}, {Close: 1337}, {Close: 1337}, {Close: 1337}}}
	_, err = wrap.GetBollingerBands(9, 1, 1, talib.MATypeEMA)
	require.NoError(t, err)

	t.Run("period of one", func(t *testing.T) {
		t.Parallel()
		ohlc := &OHLC{Close: []float64{1337, 1337, 1337, 1337, 1337, 1337, 1337, 1337, 1337}}
		_, err := ohlc.GetBollingerBands(1, 1, 1, talib.MATypeSMA)
		require.ErrorIs(t, err, ErrInvalidPeriod, "GetBollingerBands must reject a period of one")
	})

	t.Run("largest period TA-Lib computes", func(t *testing.T) {
		t.Parallel()
		ohlc := &OHLC{Close: risingPrices(10_001)}
		_, err := ohlc.GetBollingerBands(10_000, 2, 2, talib.MATypeSMA)
		require.NoError(t, err, "GetBollingerBands must not error at a period of 10,000")
		_, err = ohlc.GetBollingerBands(10_001, 2, 2, talib.MATypeSMA)
		assert.ErrorIs(t, err, ErrInvalidPeriod, "GetBollingerBands should reject a period above 10,000")
	})

	t.Run("values", func(t *testing.T) {
		t.Parallel()
		// Every window of two closes has a standard deviation of 1
		for _, tc := range []struct {
			name                 string
			m                    talib.MAType
			upper, middle, lower []float64
		}{
			{"simple moving average", talib.MATypeSMA, []float64{0, 2.5, 2.5, 2.5}, []float64{0, 2, 2, 2}, []float64{0, 0.5, 0.5, 0.5}},
			{"exponential moving average", talib.MATypeEMA, []float64{0, 2.5, 11.0 / 6, 53.0 / 18}, []float64{0, 2, 4.0 / 3, 22.0 / 9}, []float64{0, 0.5, -1.0 / 6, 17.0 / 18}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got, err := (&OHLC{Close: []float64{1, 3, 1, 3}}).GetBollingerBands(2, 0.5, 1.5, tc.m)
				require.NoError(t, err, "GetBollingerBands must not error")
				require.Equal(t, []int{4, 4, 4}, []int{len(got.Upper), len(got.Middle), len(got.Lower)}, "GetBollingerBands must return a value for each close in every band")
				assert.InDeltaSlice(t, tc.upper, got.Upper, 1e-12, "GetBollingerBands upper band should sit half a deviation above the moving average")
				assert.InDeltaSlice(t, tc.middle, got.Middle, 1e-12, "GetBollingerBands middle band should be the moving average")
				assert.InDeltaSlice(t, tc.lower, got.Lower, 1e-12, "GetBollingerBands lower band should sit one and a half deviations below the moving average")
			})
		}
	})

	t.Run("deviation multipliers TA-Lib has no band for", func(t *testing.T) {
		t.Parallel()
		ohlc := &OHLC{Close: []float64{1, 2, 3}}
		for _, tc := range []struct {
			name string
			dev  float64
		}{{"NaN", math.NaN()}, {"positive infinity", math.Inf(1)}, {"largest float64", math.MaxFloat64}} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				_, err := ohlc.GetBollingerBands(2, tc.dev, 2, talib.MATypeSMA)
				assert.ErrorIsf(t, err, ErrInvalidDeviationMultiplier, "GetBollingerBands should reject an upper deviation multiplier of %v", tc.dev)
				_, err = ohlc.GetBollingerBands(2, 2, tc.dev, talib.MATypeSMA)
				assert.ErrorIsf(t, err, ErrInvalidDeviationMultiplier, "GetBollingerBands should reject a lower deviation multiplier of %v", tc.dev)
			})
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
		for _, tc := range []struct {
			name string
			m    talib.MAType
		}{{"simple moving average", talib.MATypeSMA}, {"exponential moving average", talib.MATypeEMA}} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got, err := ohlc.GetBollingerBands(3, 2, 2, tc.m)
				require.NoErrorf(t, err, "GetBollingerBands must not error for moving average type %d", tc.m)
				assert.InDeltaf(t, 0.3, got.Upper[3], 1e-15, "GetBollingerBands upper band should meet the mean for moving average type %d", tc.m)
				assert.InDeltaf(t, 0.3, got.Lower[3], 1e-15, "GetBollingerBands lower band should meet the mean for moving average type %d", tc.m)
			})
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

	for _, tc := range []struct {
		name   string
		period int64
		want   []float64
	}{
		{"period of one", 1, []float64{1, 2, 3, 6}},
		{"uneven steps", 2, []float64{0, 1.5, 2.5, 4.5}},
		{"one full period", 4, []float64{0, 0, 0, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := (&OHLC{}).GetSimpleMovingAverage([]float64{1, 2, 3, 6}, tc.period)
			require.NoError(t, err, "GetSimpleMovingAverage must not error")
			require.Len(t, got, 4, "GetSimpleMovingAverage must return a value for each price")
			assert.InDeltaSlice(t, tc.want, got, 1e-12, "GetSimpleMovingAverage should weight every price in the period equally")
		})
	}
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

	t.Run("period of one", func(t *testing.T) {
		t.Parallel()
		got, err := (&OHLC{}).GetExponentialMovingAverage([]float64{1, 2, 3, 6}, 1)
		require.NoError(t, err, "GetExponentialMovingAverage must not error")
		require.Len(t, got, 4, "GetExponentialMovingAverage must return a value for each price")
		assert.InDeltaSlice(t, []float64{1, 2, 3, 6}, got, 1e-12, "GetExponentialMovingAverage should give each price in full over a period of one")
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

	t.Run("fast period of one", func(t *testing.T) {
		t.Parallel()
		_, err := (&OHLC{}).GetMovingAverageConvergenceDivergence(nil, 1, 2, 1)
		require.ErrorIs(t, err, ErrInvalidPeriod, "GetMovingAverageConvergenceDivergence must reject a fast period of one")
	})

	t.Run("periods too large to add", func(t *testing.T) {
		t.Parallel()
		_, err := (&OHLC{}).GetMovingAverageConvergenceDivergence([]float64{1337, 1337, 1337}, 2, 3, math.MaxInt64)
		assert.ErrorIs(t, err, ErrNotEnoughData, "GetMovingAverageConvergenceDivergence should reject periods whose sum overflows")
	})

	t.Run("one close fewer than the first value needs", func(t *testing.T) {
		t.Parallel()
		// On prices rising by one, MACD is half the gap between the periods from its first value
		for _, tc := range []struct {
			name               string
			fast, slow, signal int64
			want               float64
		}{
			{"12, 26, 9", 12, 26, 9, 7},
			{"signal period of one", 12, 26, 1, 7},
			{"signal period of two", 2, 3, 2, 0.5},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				prices := risingPrices(int(tc.slow + tc.signal - 1))
				_, err := (&OHLC{}).GetMovingAverageConvergenceDivergence(prices[:len(prices)-1], tc.fast, tc.slow, tc.signal)
				require.ErrorIs(t, err, ErrNotEnoughData, "GetMovingAverageConvergenceDivergence must reject closes one short of a value")
				got, err := (&OHLC{}).GetMovingAverageConvergenceDivergence(prices, tc.fast, tc.slow, tc.signal)
				require.NoError(t, err, "GetMovingAverageConvergenceDivergence must not error")
				require.Len(t, got.Results, len(prices), "GetMovingAverageConvergenceDivergence must return a value for each close")
				assert.InDelta(t, tc.want, got.Results[len(prices)-1], 1e-9, "GetMovingAverageConvergenceDivergence should give a value on the last close")
			})
		}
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

	t.Run("doubling closes", func(t *testing.T) {
		t.Parallel()
		// Both averages start on the fifth close, each from the mean of its period, and a signal period of three starts on the seventh, from the mean of the first three MACD values
		for _, tc := range []struct {
			name                           string
			signal                         int64
			results, signalVals, histogram []float64
		}{
			{"signal period of three", 3, []float64{0, 0, 0, 0, 0, 0, 239.0 / 50, 6991.0 / 750}, []float64{0, 0, 0, 0, 0, 0, 143.0 / 50, 2284.0 / 375}, []float64{0, 0, 0, 0, 0, 0, 48.0 / 25, 2423.0 / 750}},
			{"signal period of one", 1, []float64{0, 0, 0, 0, 1.3, 2.5, 239.0 / 50, 6991.0 / 750}, []float64{0, 0, 0, 0, 1.3, 2.5, 239.0 / 50, 6991.0 / 750}, []float64{0, 0, 0, 0, 0, 0, 0, 0}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got, err := (&OHLC{}).GetMovingAverageConvergenceDivergence([]float64{1, 2, 4, 8, 16, 32, 64, 128}, 4, 5, tc.signal)
				require.NoError(t, err, "GetMovingAverageConvergenceDivergence must not error")
				require.Equal(t, []int{8, 8, 8}, []int{len(got.Results), len(got.SignalVals), len(got.Histogram)}, "GetMovingAverageConvergenceDivergence must return a value for each close in every output")
				assert.InDeltaSlice(t, tc.results, got.Results, 1e-12, "GetMovingAverageConvergenceDivergence should give the fast average less the slow one")
				assert.InDeltaSlice(t, tc.signalVals, got.SignalVals, 1e-12, "GetMovingAverageConvergenceDivergence signal should be the exponential moving average of MACD")
				assert.InDeltaSlice(t, tc.histogram, got.Histogram, 1e-12, "GetMovingAverageConvergenceDivergence histogram should be MACD less its signal")
			})
		}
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

	t.Run("period of one", func(t *testing.T) {
		t.Parallel()
		wrap := Item{Candles: []Candle{
			{Close: 1337, High: 1337, Low: 1337, Volume: 1337},
			{Close: 1337, High: 1337, Low: 1337, Volume: 1337},
			{Close: 1337, High: 1337, Low: 1337, Volume: 1337},
		}}
		_, err := wrap.GetMoneyFlowIndex(1)
		require.ErrorIs(t, err, ErrInvalidPeriod, "GetMoneyFlowIndex must reject a period of one")
	})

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

	t.Run("typical prices", func(t *testing.T) {
		t.Parallel()
		// Typical prices of 2, 5, 3 and 6, each differing from its candle's close, give flows of +10, -3 and +12 from the second candle
		ohlc := &OHLC{High: []float64{4, 6, 5, 12}, Low: []float64{1, 3, 2, 3}, Close: []float64{1, 6, 2, 3}, Volume: []float64{1, 2, 1, 2}}
		got, err := ohlc.GetMoneyFlowIndex(2)
		require.NoError(t, err, "GetMoneyFlowIndex must not error")
		require.Len(t, got, 4, "GetMoneyFlowIndex must return a value for each candle")
		assert.InDeltaSlice(t, []float64{0, 0, 1000.0 / 13, 80}, got, 1e-9, "GetMoneyFlowIndex should weigh each volume by the mean of the high, low and close")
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

	wrap := Item{Candles: []Candle{{Close: 1337, Volume: 1337}}}
	_, err = wrap.GetOnBalanceVolume()
	require.NoError(t, err)

	t.Run("as many volumes as closes", func(t *testing.T) {
		t.Parallel()
		ohlc := &OHLC{Close: []float64{1337, 1337, 1337, 1337, 1337, 1337}, Volume: []float64{0.00000001, 1337, 1337, 1337, 1337, 1337}}
		_, err := ohlc.GetOnBalanceVolume()
		require.NoError(t, err, "GetOnBalanceVolume must accept as many volumes as closes")
	})

	t.Run("values", func(t *testing.T) {
		t.Parallel()
		got, err := (&OHLC{Close: []float64{10, 11, 10, 10}, Volume: []float64{5, 3, 2, 4}}).GetOnBalanceVolume()
		require.NoError(t, err, "GetOnBalanceVolume must not error")
		assert.InDeltaSlice(t, []float64{0, 3, 1, 1}, got, 1e-12, "GetOnBalanceVolume should start at zero, add on a rise, subtract on a fall and hold on an equal close")
	})

	t.Run("volumes are left as they were", func(t *testing.T) {
		t.Parallel()
		ohlc := &OHLC{Close: []float64{10, 11, 10}, Volume: []float64{5, 3, 2}}
		_, err := ohlc.GetOnBalanceVolume()
		require.NoError(t, err, "GetOnBalanceVolume must not error")
		assert.Equal(t, []float64{5, 3, 2}, ohlc.Volume, "GetOnBalanceVolume should not change the volumes it reads")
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
