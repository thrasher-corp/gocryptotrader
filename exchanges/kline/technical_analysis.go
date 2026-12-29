package kline

import (
	"errors"
	"fmt"
	"math"
	"slices"

	talib "ta-lib.github.io/go"
)

var (
	// ErrInvalidPeriod is returned when an indicator period is out of range
	ErrInvalidPeriod = errors.New("invalid period")
	// ErrNotEnoughData is returned when there is too little data to derive an indicator
	ErrNotEnoughData = errors.New("not enough data to derive signal")
	// ErrInvalidMovingAverageType is returned when an indicator does not support the moving average type
	ErrInvalidMovingAverageType = errors.New("invalid moving average type")
	// ErrInvalidDeviationMultiplier is returned when a Bollinger Bands deviation multiplier is out of range
	ErrInvalidDeviationMultiplier = errors.New("invalid deviation multiplier")

	errNoData                = errors.New("no data")
	errNilOHLC               = errors.New("nil OHLC data")
	errInvalidDataSetLengths = errors.New("invalid data set lengths")
)

// ta keeps TA-Lib's default settings and is never reconfigured, which is what
// makes it safe to share between goroutines.
var ta = talib.NewCore()

// OHLC is a connector for technical analysis usage
type OHLC struct {
	Open   []float64
	High   []float64
	Low    []float64
	Close  []float64
	Volume []float64
}

// GetOHLC returns the entire subset of candles as a friendly type for GCT
// technical analysis usage.
func (k *Item) GetOHLC() *OHLC {
	ohlc := &OHLC{
		Open:   make([]float64, len(k.Candles)),
		High:   make([]float64, len(k.Candles)),
		Low:    make([]float64, len(k.Candles)),
		Close:  make([]float64, len(k.Candles)),
		Volume: make([]float64, len(k.Candles)),
	}
	for x := range k.Candles {
		ohlc.Open[x] = k.Candles[x].Open
		ohlc.High[x] = k.Candles[x].High
		ohlc.Low[x] = k.Candles[x].Low
		ohlc.Close[x] = k.Candles[x].Close
		ohlc.Volume[x] = k.Candles[x].Volume
	}
	return ohlc
}

// alignToCandles moves the values TA-Lib wrote at the start of each output
// onto the candles they belong to, so every output holds one value per candle
// and zero on the candles before the first value.
func alignToCandles(r talib.OutRange, outs ...[]float64) {
	if r.NBElement == 0 {
		return
	}
	for _, out := range outs {
		copy(out[r.BegIdx:], out[:r.NBElement])
		clear(out[:r.BegIdx])
	}
}

// errTALibPeriod wraps an error from TA-Lib as an invalid period: after the
// checks each method makes first, a period above TA-Lib's largest is what it
// still refuses.
func errTALibPeriod(indicator string, err error) error {
	return fmt.Errorf("get %s %w: %w", indicator, ErrInvalidPeriod, err)
}

// GetAverageTrueRange returns the Average True Range for the given period.
func (k *Item) GetAverageTrueRange(period int64) ([]float64, error) {
	return k.GetOHLC().GetAverageTrueRange(period)
}

// GetAverageTrueRange returns the Average True Range for the given period.
func (o *OHLC) GetAverageTrueRange(period int64) ([]float64, error) {
	if o == nil {
		return nil, fmt.Errorf("get average true range %w", errNilOHLC)
	}
	if period <= 0 {
		return nil, fmt.Errorf("get average true range %w", ErrInvalidPeriod)
	}
	if len(o.High) == 0 {
		return nil, fmt.Errorf("get average true range high %w", errNoData)
	}
	if len(o.Low) == 0 {
		return nil, fmt.Errorf("get average true range low %w", errNoData)
	}
	if len(o.Close) == 0 {
		return nil, fmt.Errorf("get average true range close %w", errNoData)
	}
	if len(o.High) != len(o.Close) || len(o.Low) != len(o.Close) {
		return nil, fmt.Errorf("get average true range %w", errInvalidDataSetLengths)
	}
	// Periods above one read the candle after the first full period
	if period > int64(len(o.Close)) || (period > 1 && period == int64(len(o.Close))) {
		return nil, fmt.Errorf("get average true range close %w exceeds data length, please reduce",
			ErrInvalidPeriod)
	}
	out := make([]float64, len(o.Close))
	r, err := ta.ATR(0, len(o.Close)-1, o.High, o.Low, o.Close, int(period), out)
	if err != nil {
		return nil, errTALibPeriod("average true range", err)
	}
	alignToCandles(r, out)
	return out, nil
}

// GetBollingerBands returns Bollinger Bands for the given period.
func (k *Item) GetBollingerBands(period int64, nbDevUp, nbDevDown float64, m talib.MAType) (*Bollinger, error) {
	return k.GetOHLC().GetBollingerBands(period, nbDevUp, nbDevDown, m)
}

// Bollinger defines a return type for the bollinger bands
type Bollinger struct {
	Upper  []float64
	Middle []float64
	Lower  []float64
}

// GetBollingerBands returns Bollinger Bands for the given period.
func (o *OHLC) GetBollingerBands(period int64, nbDevUp, nbDevDown float64, m talib.MAType) (*Bollinger, error) {
	if o == nil {
		return nil, fmt.Errorf("get bollinger bands %w", errNilOHLC)
	}
	if period <= 1 {
		return nil, fmt.Errorf("get bollinger bands %w cannot be equal or below 1", ErrInvalidPeriod)
	}
	if math.IsNaN(nbDevUp) || nbDevUp <= 0 || nbDevUp > talib.RealMax {
		return nil, fmt.Errorf("get bollinger bands %w upper limit", ErrInvalidDeviationMultiplier)
	}
	if math.IsNaN(nbDevDown) || nbDevDown <= 0 || nbDevDown > talib.RealMax {
		return nil, fmt.Errorf("get bollinger bands %w lower limit", ErrInvalidDeviationMultiplier)
	}
	if len(o.Close) == 0 {
		return nil, fmt.Errorf("get bollinger bands close %w", errNoData)
	}
	// BBANDS needs at least period closes for its first standard deviation
	if period > int64(len(o.Close)) {
		return nil, fmt.Errorf("get bollinger bands %w '%v' should not exceed close data length '%v'",
			ErrInvalidPeriod, period, len(o.Close))
	}
	if m != talib.MATypeSMA && m != talib.MATypeEMA {
		return nil, fmt.Errorf("get bollinger bands %w %d", ErrInvalidMovingAverageType, m)
	}
	bands := Bollinger{
		Upper:  make([]float64, len(o.Close)),
		Middle: make([]float64, len(o.Close)),
		Lower:  make([]float64, len(o.Close)),
	}
	r, err := ta.BBANDS(0, len(o.Close)-1, o.Close, int(period), nbDevUp, nbDevDown, m, bands.Upper, bands.Middle, bands.Lower)
	if err != nil {
		return nil, errTALibPeriod("bollinger bands", err)
	}
	alignToCandles(r, bands.Upper, bands.Middle, bands.Lower)
	return &bands, nil
}

// GetCorrelationCoefficient returns GetCorrelation Coefficient against another
// candle data set for the given period.
func (k *Item) GetCorrelationCoefficient(other *Item, period int64) ([]float64, error) {
	return k.GetOHLC().GetCorrelationCoefficient(other.GetOHLC(), period)
}

// GetCorrelationCoefficient returns GetCorrelation Coefficient against another
// candle data set for the given period. A window in which either set's closes
// do not move has no defined correlation and gives 0.
func (o *OHLC) GetCorrelationCoefficient(other *OHLC, period int64) ([]float64, error) {
	if o == nil {
		return nil, fmt.Errorf("get correlation coefficient %w", errNilOHLC)
	}
	if period <= 0 {
		return nil, fmt.Errorf("get correlation coefficient %w", ErrInvalidPeriod)
	}
	if period == 1 {
		return nil, fmt.Errorf("get correlation coefficient %w a window of one close has no correlation",
			ErrInvalidPeriod)
	}
	if other == nil {
		return nil, fmt.Errorf("get correlation coefficient %w", errNilOHLC)
	}

	if len(o.Close) == 0 {
		return nil, fmt.Errorf("get correlation coefficient close %w", errNoData)
	}
	if len(other.Close) == 0 {
		return nil, fmt.Errorf("get correlation coefficient comparison close %w", errNoData)
	}
	if period > int64(len(o.Close)) || period > int64(len(other.Close)) {
		return nil, fmt.Errorf("get correlation coefficient %w exceeds data length, please reduce",
			ErrInvalidPeriod)
	}
	if len(o.Close) != len(other.Close) {
		return nil,
			fmt.Errorf("get correlation coefficient comparison close %w between data sets",
				errInvalidDataSetLengths)
	}
	out := make([]float64, len(o.Close))
	r, err := ta.CORREL(0, len(o.Close)-1, o.Close, other.Close, int(period), out)
	if err != nil {
		return nil, errTALibPeriod("correlation coefficient", err)
	}
	alignToCandles(r, out)
	return out, nil
}

// GetSimpleMovingAverageOnClose returns MA the close prices set for the given
// period.
func (k *Item) GetSimpleMovingAverageOnClose(period int64) ([]float64, error) {
	ohlc := k.GetOHLC()
	return ohlc.GetSimpleMovingAverage(ohlc.Close, period)
}

// GetSimpleMovingAverage returns MA for the supplied price set for the given
// period.
func (o *OHLC) GetSimpleMovingAverage(option []float64, period int64) ([]float64, error) {
	if o == nil {
		return nil, fmt.Errorf("get simple moving average %w", errNilOHLC)
	}
	if period <= 0 {
		return nil, fmt.Errorf("get simple moving average %w", ErrInvalidPeriod)
	}
	if len(option) == 0 {
		return nil, fmt.Errorf("get simple moving average %w", errNoData)
	}
	if period > int64(len(option)) {
		return nil, fmt.Errorf("get simple moving average %w exceeds data length, please reduce",
			ErrInvalidPeriod)
	}
	out := make([]float64, len(option))
	r, err := ta.SMA(0, len(option)-1, option, int(period), out)
	if err != nil {
		return nil, errTALibPeriod("simple moving average", err)
	}
	alignToCandles(r, out)
	return out, nil
}

// GetExponentialMovingAverageOnClose returns the EMA on the close price set for
// the given period.
func (k *Item) GetExponentialMovingAverageOnClose(period int64) ([]float64, error) {
	ohlc := k.GetOHLC()
	return ohlc.GetExponentialMovingAverage(ohlc.Close, period)
}

// GetExponentialMovingAverage returns the EMA on the supplied price set for the
// given period.
func (o *OHLC) GetExponentialMovingAverage(option []float64, period int64) ([]float64, error) {
	if o == nil {
		return nil, fmt.Errorf("get exponential moving average %w", errNilOHLC)
	}
	if period <= 0 {
		return nil, fmt.Errorf("get exponential moving average %w", ErrInvalidPeriod)
	}
	if len(option) == 0 {
		return nil, fmt.Errorf("get exponential moving average %w", errNoData)
	}
	if period > int64(len(option)) {
		return nil, fmt.Errorf("get exponential moving average %w exceeds data length, please reduce",
			ErrInvalidPeriod)
	}
	out := make([]float64, len(option))
	r, err := ta.EMA(0, len(option)-1, option, int(period), out)
	if err != nil {
		return nil, errTALibPeriod("exponential moving average", err)
	}
	alignToCandles(r, out)
	return out, nil
}

// MACD defines MACD values
type MACD struct {
	Results    []float64
	SignalVals []float64
	Histogram  []float64
}

// GetMovingAverageConvergenceDivergenceOnClose returns the
// MACD (macd, signal period vals, histogram) for the given price
// set and the parameters fast, slow signal time periods.
func (k *Item) GetMovingAverageConvergenceDivergenceOnClose(fast, slow, signal int64) (*MACD, error) {
	ohlc := k.GetOHLC()
	return ohlc.GetMovingAverageConvergenceDivergence(ohlc.Close, fast, slow, signal)
}

// GetMovingAverageConvergenceDivergence returns the
// MACD (macd, signal period vals, histogram) for the given price
// set and the parameters fast, slow signal time periods.
func (o *OHLC) GetMovingAverageConvergenceDivergence(option []float64, fast, slow, signal int64) (*MACD, error) {
	if o == nil {
		return nil, fmt.Errorf("get macd %w", errNilOHLC)
	}
	if fast <= 1 {
		return nil, fmt.Errorf("get macd %w fast cannot be equal or below 1", ErrInvalidPeriod)
	}
	if slow <= 0 {
		return nil, fmt.Errorf("get macd %w slow", ErrInvalidPeriod)
	}
	if fast >= slow {
		return nil, fmt.Errorf("get macd %w fast should not be equal or exceed slow", ErrInvalidPeriod)
	}
	if signal <= 0 {
		return nil, fmt.Errorf("get macd %w signal", ErrInvalidPeriod)
	}
	if len(option) == 0 {
		return nil, fmt.Errorf("get macd %w", errNoData)
	}

	if slow > int64(len(option)) || signal > int64(len(option)) || int64(len(option)) < slow+signal-1 {
		return nil, fmt.Errorf("get macd %w %v data points are fewer than the slow period %v and signal period %v need, increase end date or scale down granularity",
			ErrNotEnoughData,
			len(option),
			slow,
			signal)
	}
	macd := MACD{
		Results:    make([]float64, len(option)),
		SignalVals: make([]float64, len(option)),
		Histogram:  make([]float64, len(option)),
	}
	r, err := ta.MACD(0, len(option)-1, option, int(fast), int(slow), int(signal), macd.Results, macd.SignalVals, macd.Histogram)
	if err != nil {
		return nil, errTALibPeriod("macd", err)
	}
	alignToCandles(r, macd.Results, macd.SignalVals, macd.Histogram)
	return &macd, nil
}

// GetMoneyFlowIndex returns Money Flow Index for the given period.
func (k *Item) GetMoneyFlowIndex(period int64) ([]float64, error) {
	return k.GetOHLC().GetMoneyFlowIndex(period)
}

// GetMoneyFlowIndex returns Money Flow Index for the given period.
func (o *OHLC) GetMoneyFlowIndex(period int64) ([]float64, error) {
	if o == nil {
		return nil, fmt.Errorf("get money flow index %w", errNilOHLC)
	}
	if period <= 1 {
		return nil, fmt.Errorf("get money flow index %w cannot be equal or below 1", ErrInvalidPeriod)
	}
	highLen := len(o.High)
	if highLen == 0 {
		return nil, fmt.Errorf("get money flow index %w for high", errNoData)
	}
	lowLen := len(o.Low)
	if lowLen == 0 {
		return nil, fmt.Errorf("get money flow index %w for low", errNoData)
	}
	closeLen := len(o.Close)
	if closeLen == 0 {
		return nil, fmt.Errorf("get money flow index %w for close", errNoData)
	}
	volLen := len(o.Volume)
	if volLen == 0 {
		return nil, fmt.Errorf("get money flow index %w for volume", errNoData)
	}
	if highLen != closeLen || lowLen != closeLen || volLen != closeLen {
		return nil, fmt.Errorf("get money flow index %w", errInvalidDataSetLengths)
	}

	if period >= int64(len(o.Close)) {
		return nil, fmt.Errorf("get money flow index %w '%v' should not exceed or equal close data length '%v'",
			ErrInvalidPeriod, period, len(o.Close))
	}
	out := make([]float64, len(o.Close))
	r, err := ta.MFI(0, len(o.Close)-1, o.High, o.Low, o.Close, o.Volume, int(period), out)
	if err != nil {
		return nil, errTALibPeriod("money flow index", err)
	}
	alignToCandles(r, out)
	return out, nil
}

// GetOnBalanceVolume returns On Balance Volume.
func (k *Item) GetOnBalanceVolume() ([]float64, error) {
	return k.GetOHLC().GetOnBalanceVolume()
}

// GetOnBalanceVolume returns On Balance Volume, which starts at zero on the
// first candle.
func (o *OHLC) GetOnBalanceVolume() ([]float64, error) {
	if o == nil {
		return nil, fmt.Errorf("get on balance volume %w", errNilOHLC)
	}
	if len(o.Close) == 0 {
		return nil, fmt.Errorf("get on balance volume %w for close", errNoData)
	}
	if len(o.Volume) == 0 {
		return nil, fmt.Errorf("get on balance volume %w for volume", errNoData)
	}
	if len(o.Volume) != len(o.Close) {
		return nil, fmt.Errorf("get on balance volume %w", errInvalidDataSetLengths)
	}
	// TA-Lib starts at the first candle's volume, so give that candle none
	out := slices.Clone(o.Volume)
	out[0] = 0
	r, err := ta.OBV(0, len(o.Close)-1, o.Close, out, out)
	if err != nil {
		return nil, fmt.Errorf("get on balance volume: %w", err)
	}
	alignToCandles(r, out)
	return out, nil
}

// GetRelativeStrengthIndexOnClose returns the relative strength index from the
// given price set and period.
func (k *Item) GetRelativeStrengthIndexOnClose(period int64) ([]float64, error) {
	ohlc := k.GetOHLC()
	return ohlc.GetRelativeStrengthIndex(ohlc.Close, period)
}

// GetRelativeStrengthIndex returns the relative strength index from the
// given price set and period. Prices that have not moved since the first one
// give the neutral 50.
func (o *OHLC) GetRelativeStrengthIndex(option []float64, period int64) ([]float64, error) {
	if o == nil {
		return nil, fmt.Errorf("get relative strength index %w", errNilOHLC)
	}
	if period <= 1 {
		return nil, fmt.Errorf("get relative strength index %w cannot be equal or below 1", ErrInvalidPeriod)
	}
	if len(option) <= 2 {
		return nil, fmt.Errorf("get relative strength index %w, requires at least 3 data points", ErrNotEnoughData)
	}
	if period >= int64(len(option)) {
		return nil, fmt.Errorf("get relative strength index %w must be less than data length, please reduce",
			ErrInvalidPeriod)
	}
	out := make([]float64, len(option))
	r, err := ta.RSI(0, len(option)-1, option, int(period), out)
	if err != nil {
		return nil, errTALibPeriod("relative strength index", err)
	}
	alignToCandles(r, out)
	return out, nil
}
