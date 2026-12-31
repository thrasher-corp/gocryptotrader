package kline

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
)

// CreateKline creates candles out of trade history data for a set time interval
func CreateKline(trades []order.TradeHistory, interval Interval, pair currency.Pair, a asset.Item, exchName string) (*Item, error) {
	if interval < FifteenSecond {
		return nil, fmt.Errorf("%w: [%s]", ErrInvalidInterval, interval)
	}

	if err := validateData(trades); err != nil {
		return nil, err
	}

	// Assuming the first trade is *actually* the first trade executed via
	// matching engine within this candle. e.g. For a block of trades that takes
	// place from 12:30 to 17:30 UTC, the data will be converted into hourly
	// candles that are aligned with UTC. The resulting candles will have an
	// open time of 12:00 and a close time of 17:59.9999 (17:00 open time). This
	// means that the first and last candles in this 6-hour window will have
	// half an hour of trading activity missing.
	timeSeriesStart := alignIntervalStart(trades[0].Timestamp, interval)

	// Assuming the last trade is *actually* the last trade executed via
	// matching engine within this candle.
	timeSeriesEnd := nextIntervalStart(alignIntervalStart(trades[len(trades)-1].Timestamp, interval), interval)

	count, err := intervalCountAsInt(timeSeriesStart, timeSeriesEnd, interval)
	if err != nil {
		return nil, err
	}

	// Opted to create blanks in memory so that if no trading occurs we don't
	// need to insert a blank candle later.
	candles := make([]Candle, count)

	// Opted for arithmetic operations for trade candle matching. It's not
	// really necessary for NS prec because we are only fitting in >=minute
	// candles but for future custom candles we can open up a <=100ms heartbeat
	// if needed.
	candleWindowNs := interval.Duration().Nanoseconds()
	calendarWindow := calendarIntervalMonths(interval) > 0

	var offset int
	for x := range candles {
		if candles[x].Time.IsZero() {
			candles[x].Time = timeSeriesStart
			timeSeriesStart = nextIntervalStart(timeSeriesStart, interval)
		}
		candleEndNs := candles[x].Time.UnixNano() + candleWindowNs
		if calendarWindow {
			candleEndNs = nextIntervalStart(candles[x].Time, interval).UnixNano()
		}
		for y := offset; y < len(trades); y++ {
			if trades[y].Timestamp.UnixNano() >= candleEndNs {
				// Push forward offset
				offset = y
				break
			}

			if candles[x].Open == 0 {
				candles[x].Open = trades[y].Price
			}
			if candles[x].High < trades[y].Price {
				candles[x].High = trades[y].Price
			}

			if candles[x].Low == 0 || candles[x].Low > trades[y].Price {
				candles[x].Low = trades[y].Price
			}

			candles[x].Close = trades[y].Price
			candles[x].Volume += trades[y].Amount
		}
	}
	return &Item{
		Exchange: exchName,
		Pair:     pair,
		Asset:    a,
		Interval: interval,
		Candles:  candles,
	}, nil
}

// validateData checks for zero values on data and sorts before turning
// converting into OHLC
func validateData(trades []order.TradeHistory) error {
	if len(trades) < 2 {
		return errInsufficientTradeData
	}

	for i := range trades {
		if trades[i].Timestamp.IsZero() || trades[i].Timestamp.Unix() == 0 {
			return fmt.Errorf("timestamp not set for element %d", i)
		}

		if trades[i].Amount <= 0 {
			return fmt.Errorf("amount not set for element %d", i)
		}

		if trades[i].Price == 0 {
			return fmt.Errorf("price not set for element %d", i)
		}
	}

	slices.SortFunc(trades, func(a, b order.TradeHistory) int { return a.Timestamp.Compare(b.Timestamp) })
	return nil
}

// String returns numeric string
func (i Interval) String() string {
	return i.Duration().String()
}

// Word returns text version of Interval
func (i Interval) Word() string {
	return durationToWord(i)
}

// Duration returns interval casted as time.Duration for compatibility
func (i Interval) Duration() time.Duration {
	return time.Duration(i)
}

// IsCalendar reports whether the interval follows calendar months, so that its length depends on the months it spans
func (i Interval) IsCalendar() bool {
	return calendarIntervalMonths(i) != 0
}

// Start returns when the candle holding t starts, which for a calendar interval is the start of the months holding t
func (i Interval) Start(t time.Time) time.Time {
	return alignIntervalStart(t, i)
}

// End returns when the candle starting at start ends, which for a calendar interval is the end of the months holding start
func (i Interval) End(start time.Time) time.Time {
	return nextIntervalStart(start, i)
}

func calendarIntervalMonths(interval Interval) int {
	switch interval {
	case OneMonth:
		return 1
	case ThreeMonth:
		return 3
	case SixMonth:
		return 6
	case NineMonth:
		return 9
	case OneYear:
		return 12
	default:
		return 0
	}
}

// CanTileInterval reports whether every period of target holds whole candles of i. Calendar periods must fit by month
// boundaries because their nominal durations do not divide evenly into a year.
func (i Interval) CanTileInterval(target Interval) bool {
	if target.IsCalendar() {
		return i.CanTileCalendarInterval(target)
	}
	return i > 0 && !i.IsCalendar() && target%i == 0
}

// CanTileCalendarInterval reports whether every period of a calendar target holds whole candles of i, as whole days and
// whole calendar months do, rather than candles straddling the end of a month
func (i Interval) CanTileCalendarInterval(target Interval) bool {
	if months := calendarIntervalMonths(i); months != 0 {
		return calendarIntervalMonths(target)%months == 0
	}
	return i > 0 && OneDay%i == 0
}

// alignIntervalStart keeps calendar-based intervals pinned to real UTC month
// boundaries instead of Unix epoch duration buckets.
func alignIntervalStart(t time.Time, interval Interval) time.Time {
	t = t.UTC().Round(0)
	months := calendarIntervalMonths(interval)
	if months == 0 {
		return t.Truncate(interval.Duration())
	}

	year, month, _ := t.Date()
	// Months count from year zero rather than from each January, as a year holds no whole number of nine-month periods
	monthIndex := year*12 + int(month) - 1
	monthIndex -= monthIndex % months

	return time.Date(monthIndex/12, time.Month(monthIndex%12+1), 1, 0, 0, 0, 0, time.UTC)
}

func nextIntervalStart(t time.Time, interval Interval) time.Time {
	months := calendarIntervalMonths(interval)
	if months == 0 {
		return t.UTC().Round(0).Add(interval.Duration())
	}
	return alignIntervalStart(t, interval).AddDate(0, months, 0)
}

func intervalCount(start, end time.Time, interval Interval) uint64 {
	if interval <= 0 || !start.Before(end) {
		return 0
	}

	if calendarIntervalMonths(interval) == 0 {
		window := end.Sub(start)
		if window <= 0 {
			return 0
		}
		steps := int64(window) / int64(interval.Duration())
		if steps == 0 {
			return 0
		}
		return uint64(steps) //nolint:gosec // safe conversion; steps is guaranteed positive by checks above
	}

	var count uint64
	for current := start; current.Before(end); current = nextIntervalStart(current, interval) {
		count++
	}
	return count
}

func intervalCountAsInt(start, end time.Time, interval Interval) (int, error) {
	count := intervalCount(start, end, interval)
	if count > uint64(int(^uint(0)>>1)) {
		return 0, fmt.Errorf("interval count exceeds max int: %d", count)
	}
	return int(count), nil
}

// Short returns short string version of interval
func (i Interval) Short() string {
	if i == Raw {
		return "raw"
	}
	s := i.String()
	if strings.HasSuffix(s, "m0s") {
		s = s[:len(s)-2]
	}
	if strings.HasSuffix(s, "h0m") {
		s = s[:len(s)-2]
	}
	return s
}

// UnmarshalJSON implements the json.Unmarshaler interface for Intervals
// An unquoted JSON number is a nanosecond count, which stored strategy configs record and
// which encoding/json would otherwise reject for a type implementing
// encoding.TextUnmarshaler
// A quoted value is treated as duration text. Bare numeric exchange codes,
// such as Bybit's "60" for one hour, are rejected rather than interpreted as nanoseconds
// and must be mapped by the exchange implementation.
func (i *Interval) UnmarshalJSON(text []byte) error {
	if n, err := strconv.ParseInt(string(text), 10, 64); err == nil {
		*i = Interval(n)
		return nil
	}
	return i.UnmarshalText(text)
}

// UnmarshalText implements the encoding.TextUnmarshaler interface for Intervals
// It does not validate the duration is aligned, only that it is a parsable duration
func (i *Interval) UnmarshalText(text []byte) error {
	s := string(bytes.Trim(text, `"`))
	if s == "raw" {
		*i = Raw
		return nil
	}
	return i.parseDuration(s)
}

// parseDuration parses an interval with a unit suffix, extending time.ParseDuration
// with the day, week and month units that exchanges commonly use
// Units are case-insensitive apart from a bare "M", which exchanges use for month to
// distinguish it from "m" for minute
func (i *Interval) parseDuration(s string) error {
	if d, err := time.ParseDuration(s); err == nil {
		*i = Interval(d)
		return nil
	}

	split := strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' })
	if split <= 0 { // No leading count, so there is nothing to scale the unit by
		return fmt.Errorf("%w: %q", ErrInvalidInterval, s)
	}

	n, err := strconv.ParseInt(s[:split], 10, 64)
	if err != nil {
		return fmt.Errorf("%w: %q", ErrInvalidInterval, s)
	}

	unit := s[split:]
	if unit == "M" { // Resolve month before folding case would make it ambiguous with minute
		unit = "month"
	}

	var scale Interval
	switch strings.ToLower(unit) {
	case "s", "sec", "secs", "second", "seconds":
		scale = Interval(time.Second)
	case "m", "min", "mins", "minute", "minutes":
		scale = OneMin
	case "h", "hr", "hrs", "hour", "hours":
		scale = OneHour
	case "d", "day", "days":
		scale = OneDay
	case "w", "wk", "wks", "week", "weeks":
		scale = OneWeek
	case "mo", "month", "months":
		scale = OneMonth
	default:
		return fmt.Errorf("%w: %q", ErrInvalidInterval, s)
	}

	if n > int64(math.MaxInt64)/int64(scale) { // Interval is int64 nanoseconds, so scaling must not wrap
		return fmt.Errorf("%w: %q overflows", ErrInvalidInterval, s)
	}

	*i = Interval(n) * scale

	return nil
}

// MarshalText implements the TextMarshaler interface for Intervals
func (i Interval) MarshalText() ([]byte, error) {
	return []byte(i.Short()), nil
}

// ParseInterval converts an exchange interval string into an Interval
// Raw is rejected because callers requesting candles require a positive interval
func ParseInterval(text string) (Interval, error) {
	var i Interval
	if err := i.UnmarshalText([]byte(text)); err != nil {
		return 0, err
	}
	if i <= 0 {
		return 0, fmt.Errorf("%w: %q", ErrInvalidInterval, text)
	}
	return i, nil
}

// addPadding inserts padding time aligned when exchanges do not supply all data
// when there is no activity in a certain time interval.
// Start defines the request start and due to potential no activity from this
// point onwards this needs to be specified. ExclusiveEnd defines the end date
// which does not include a candle so everything from start can essentially be
// added with blank spaces.
func (k *Item) addPadding(start, exclusiveEnd time.Time, purgeOnPartial bool) error {
	if k == nil {
		return errNilKline
	}

	if k.Interval <= 0 {
		return ErrInvalidInterval
	}

	window := exclusiveEnd.Sub(start)
	if window <= 0 {
		return errCannotEstablishTimeWindow
	}

	count, err := intervalCountAsInt(start, exclusiveEnd, k.Interval)
	if err != nil {
		return err
	}
	padded := make([]Candle, count)
	var target int
	for x := range padded {
		switch {
		case target >= len(k.Candles):
			padded[x].Time = start
		case !k.Candles[target].Time.Equal(start):
			if k.Candles[target].Time.Before(start) {
				return fmt.Errorf("%w %q should be %q at %q interval",
					errCandleOpenTimeIsNotUTCAligned,
					k.Candles[target].Time,
					nextIntervalStart(start, k.Interval),
					k.Interval)
			}
			padded[x].Time = start
		default:
			padded[x] = k.Candles[target]
			target++
		}
		start = nextIntervalStart(start, k.Interval)
	}

	// NOTE: This checks if the end time exceeds time.Now() and we are capturing
	// a partially created candle. This will only delete an element if it is
	// empty.
	if purgeOnPartial {
		lastElement := padded[len(padded)-1]
		if lastElement.Volume == 0 &&
			lastElement.Open == 0 &&
			lastElement.High == 0 &&
			lastElement.Low == 0 &&
			lastElement.Close == 0 {
			padded = padded[:len(padded)-1]
		}
	}
	k.Candles = padded
	return nil
}

// RemoveDuplicates removes any duplicate candles. NOTE: Filter-in-place is used
// in this function for optimisation and to keep the slice reference pointer the
// same, if changed ExtendedRequest ConvertCandles functionality will break.
func (k *Item) RemoveDuplicates() {
	lookup := make(common.Seen[time.Time])
	target := 0
	for _, keep := range k.Candles {
		if !lookup.CheckAndRecord(keep.Time.UTC()) {
			k.Candles[target] = keep
			target++
		}
	}
	k.Candles = k.Candles[:target]
}

// RemoveOutsideRange removes any candles outside the start and end date.
// NOTE: Filter-in-place is used in this function for optimisation and to keep
// the slice reference pointer the same, if changed ExtendedRequest
// ConvertCandles functionality will break.
func (k *Item) RemoveOutsideRange(start, end time.Time) {
	target := 0
	for _, keep := range k.Candles {
		if keep.Time.Equal(start) || (keep.Time.After(start) && keep.Time.Before(end)) {
			k.Candles[target] = keep
			target++
		}
	}
	k.Candles = k.Candles[:target]
}

// SortCandlesByTimestamp sorts candles by timestamp
func (k *Item) SortCandlesByTimestamp(desc bool) {
	if desc {
		slices.SortFunc(k.Candles, func(a, b Candle) int { return b.Time.Compare(a.Time) })
		return
	}
	slices.SortFunc(k.Candles, func(a, b Candle) int { return a.Time.Compare(b.Time) })
}

// FormatDates converts all dates to UTC time
func (k *Item) FormatDates() {
	for x := range k.Candles {
		k.Candles[x].Time = k.Candles[x].Time.UTC()
	}
}

// durationToWord returns english version of interval
func durationToWord(in Interval) string {
	switch in {
	case Raw:
		return "raw"
	case TenMilliseconds:
		return "tenmillisec"
	case TwentyMilliseconds:
		return "twentymillisec"
	case HundredMilliseconds:
		return "hundredmillisec"
	case TwoHundredAndFiftyMilliseconds:
		return "twohundredfiftymillisec"
	case ThousandMilliseconds:
		return "thousandmillisec"
	case TenSecond:
		return "tensec"
	case FifteenSecond:
		return "fifteensecond"
	case ThirtySecond:
		return "thirtysecond"
	case OneMin:
		return "onemin"
	case ThreeMin:
		return "threemin"
	case FiveMin:
		return "fivemin"
	case TenMin:
		return "tenmin"
	case FifteenMin:
		return "fifteenmin"
	case ThirtyMin:
		return "thirtymin"
	case OneHour:
		return "onehour"
	case TwoHour:
		return "twohour"
	case ThreeHour:
		return "threehour"
	case FourHour:
		return "fourhour"
	case SixHour:
		return "sixhour"
	case SevenHour:
		return "sevenhour"
	case EightHour:
		return "eighthour"
	case TwelveHour:
		return "twelvehour"
	case OneDay:
		return "oneday"
	case TwoDay:
		return "twoday"
	case ThreeDay:
		return "threeday"
	case FiveDay:
		return "fiveday"
	case FifteenDay:
		return "fifteenday"
	case OneWeek:
		return "oneweek"
	case TwoWeek:
		return "twoweek"
	case ThreeWeek:
		return "threeweek"
	case OneMonth:
		return "onemonth"
	case ThreeMonth:
		return "threemonth"
	case SixMonth:
		return "sixmonth"
	case NineMonth:
		return "ninemonth"
	case OneYear:
		return "oneyear"
	default:
		return "notfound"
	}
}

// TotalCandlesPerInterval returns the total number of candle intervals between the start and end date
func TotalCandlesPerInterval(start, end time.Time, interval Interval) uint64 {
	if interval <= 0 {
		return 0
	}

	if start.After(end) {
		return 0
	}

	return intervalCount(start, end, interval)
}

// IntervalsPerYear helps determine the number of intervals in a year
// used in CAGR calculation to know the amount of time of an interval in a year
func (i Interval) IntervalsPerYear() float64 {
	if i == 0 {
		return 0
	}
	if months := calendarIntervalMonths(i); months != 0 {
		return 12 / float64(months)
	}
	return oneYearDurationInNano / float64(i)
}

// ConvertToNewInterval allows the scaling of candles to larger candles
// e.g. Convert OneDay candles to ThreeDay candles, if there are adequate
// candles. Incomplete candles are NOT converted e.g. 4 OneDay candles will
// convert to one ThreeDay candle, skipping the fourth.
func (k *Item) ConvertToNewInterval(newInterval Interval) (*Item, error) {
	if k == nil {
		return nil, errNilKline
	}
	if k.Interval <= 0 {
		return nil, fmt.Errorf("%w for old candle", ErrInvalidInterval)
	}
	if newInterval <= 0 {
		return nil, fmt.Errorf("%w for new candle", ErrInvalidInterval)
	}
	if newInterval <= k.Interval {
		return nil, fmt.Errorf("%w %s is less than or equal to %s", ErrCanOnlyUpscaleCandles, newInterval, k.Interval)
	}
	if !k.Interval.CanTileInterval(newInterval) {
		return nil, fmt.Errorf("%s %w %s", k.Interval, ErrWholeNumberScaling, newInterval)
	}

	if len(k.Candles) == 0 {
		return nil, fmt.Errorf("%w to %v no candle data", ErrInsufficientCandleData, newInterval)
	}

	for i := 1; i < len(k.Candles); i++ {
		expected := nextIntervalStart(k.Candles[i-1].Time, k.Interval)
		if !k.Candles[i].Time.Equal(expected) {
			return nil, fmt.Errorf("%w at index %d: expected %s, got %s", errCandleDataNotPadded, i, expected, k.Candles[i].Time.UTC())
		}
	}

	var candles []Candle
	if calendarIntervalMonths(newInterval) == 0 {
		oldIntervalsPerNewCandle := int(newInterval / k.Interval)
		count := len(k.Candles) / oldIntervalsPerNewCandle
		if count == 0 {
			return nil, fmt.Errorf("%w to %v no candle data", ErrInsufficientCandleData, newInterval)
		}
		candles = make([]Candle, 0, count)
		for i := range count {
			group := k.Candles[i*oldIntervalsPerNewCandle : (i+1)*oldIntervalsPerNewCandle]
			candles = append(candles, mergePeriodCandles(group[0].Time, group))
		}
	} else {
		i := 0
		for i < len(k.Candles) && !k.Candles[i].Time.Equal(alignIntervalStart(k.Candles[i].Time, newInterval)) {
			i++
		}
		for i < len(k.Candles) {
			periodStart := k.Candles[i].Time
			periodEnd := nextIntervalStart(periodStart, newInterval)
			j := i
			for j < len(k.Candles) && k.Candles[j].Time.Before(periodEnd) {
				j++
			}
			if j == i || nextIntervalStart(k.Candles[j-1].Time, k.Interval).Before(periodEnd) {
				break
			}
			candles = append(candles, mergePeriodCandles(periodStart, k.Candles[i:j]))
			i = j
		}
		if len(candles) == 0 {
			return nil, fmt.Errorf("%w to %v no candle data", ErrInsufficientCandleData, newInterval)
		}
	}
	return &Item{
		Exchange: k.Exchange,
		Pair:     k.Pair,
		Asset:    k.Asset,
		Interval: newInterval,
		Candles:  candles,
	}, nil
}

func mergePeriodCandles(periodStart time.Time, group []Candle) Candle {
	out := Candle{Time: periodStart}
	// Venues carry the last price through untraded candles at zero volume, and build a longer candle from its traded ones
	traded := slices.ContainsFunc(group, func(c Candle) bool { return c.Volume != 0 })
	hasData := false
	for i := range group {
		c := group[i]
		if (traded && c.Volume == 0) || (c.Open == 0 && c.High == 0 && c.Low == 0 && c.Close == 0 && c.Volume == 0) {
			continue
		}
		if !hasData {
			out.Open = c.Open
			out.High = c.High
			out.Low = c.Low
			out.Close = c.Close
			out.Volume = c.Volume
			out.QuoteVolume = c.QuoteVolume
			hasData = true
			continue
		}
		if c.High > out.High {
			out.High = c.High
		}
		if c.Low < out.Low {
			out.Low = c.Low
		}
		out.Close = c.Close
		out.Volume += c.Volume
		out.QuoteVolume += c.QuoteVolume
	}
	return out
}

// CalculateCandleDateRanges will calculate the expected candle data in intervals in a date range
// If an API is limited in the amount of candles it can make in a request, it will automatically separate
// ranges into the limit
func CalculateCandleDateRanges(start, end time.Time, interval Interval, limit uint64) (*IntervalRangeHolder, error) {
	if err := common.StartEndTimeCheck(start, end); err != nil && !errors.Is(err, common.ErrStartAfterTimeNow) {
		return nil, err
	}
	if interval <= 0 {
		return nil, ErrInvalidInterval
	}

	if calendarIntervalMonths(interval) == 0 {
		start = start.Round(interval.Duration())
		end = end.Round(interval.Duration())
	} else {
		start = alignIntervalStart(start, interval)
		end = alignIntervalStart(end, interval)
	}

	count := intervalCount(start, end, interval)
	if count == 0 {
		return nil, common.ErrStartEqualsEnd
	}

	intervals := make([]IntervalData, 0, count)
	for iStart := start; iStart.Before(end); iStart = nextIntervalStart(iStart, interval) {
		intervalEnd := nextIntervalStart(iStart, interval)
		intervals = append(intervals, IntervalData{
			Start: CreateIntervalTime(iStart),
			End:   CreateIntervalTime(intervalEnd),
		})
	}

	if limit == 0 {
		limit = count
	}

	batchSize := len(intervals)
	if limit < uint64(batchSize) {
		batchSize = int(limit) //nolint:gosec // limit is below len(intervals) here
	}

	h := &IntervalRangeHolder{
		Start:  CreateIntervalTime(start),
		End:    CreateIntervalTime(end),
		Limit:  limit,
		Ranges: make([]IntervalRange, 0, (len(intervals)+batchSize-1)/batchSize),
	}

	// intervals is not used again, so its chunks need no defensive copy
	for b := range slices.Chunk(intervals, batchSize) {
		h.Ranges = append(h.Ranges, IntervalRange{
			Start:     b[0].Start,
			End:       b[len(b)-1].End,
			Intervals: b,
		})
	}

	return h, nil
}

// HasDataAtDate reports whether the interval containing t has data.
func (h *IntervalRangeHolder) HasDataAtDate(t time.Time) bool {
	if t.Before(h.Start.Time) || !t.Before(h.End.Time) {
		return false
	}
	ticks := t.UnixNano()
	for i := range h.Ranges {
		// Compare Time here, as a range can end after 2262, where Unix nanoseconds overflow
		if t.Before(h.Ranges[i].Start.Time) || !t.Before(h.Ranges[i].End.Time) {
			continue
		}

		for j := range h.Ranges[i].Intervals {
			interval := &h.Ranges[i].Intervals[j]
			if ticks >= interval.Start.Ticks && ticks < interval.End.Ticks {
				return interval.HasData
			}
		}
	}
	return false
}

// GetClosePriceAtTime returns the close price of a candle
// at a given time
func (k *Item) GetClosePriceAtTime(t time.Time) (float64, error) {
	for i := range k.Candles {
		if k.Candles[i].Time.Equal(t) {
			return k.Candles[i].Close, nil
		}
	}
	return -1, fmt.Errorf("%w at %v", ErrNotFoundAtTime, t)
}

// HasData reports whether the candle carries market data: the empty candles addPadding inserts for intervals an
// exchange did not supply have no price or volume above zero
func (c *Candle) HasData() bool {
	// Negated rather than an OR of > 0 checks, so that a NaN value, for which both <= 0 and > 0 are false, counts as data
	return !(c.Low <= 0 && c.High <= 0 && c.Close <= 0 && c.Open <= 0 && c.Volume <= 0)
}

// SetHasDataFromCandles will calculate whether there is data in each candle
// allowing any missing data from an API request to be highlighted
func (h *IntervalRangeHolder) SetHasDataFromCandles(incoming []Candle) error {
	var offset int
	for x := range h.Ranges {
		for y := range h.Ranges[x].Intervals {
			if offset >= len(incoming) {
				return nil
			}
			if !h.Ranges[x].Intervals[y].Start.Time.Equal(incoming[offset].Time) {
				return fmt.Errorf("%w '%v' expected '%v'", errCandleTimeMismatch, incoming[offset].Time.UTC(), h.Ranges[x].Intervals[y].Start.Time.UTC())
			}
			h.Ranges[x].Intervals[y].HasData = incoming[offset].HasData()
			offset++
		}
	}
	return nil
}

// SetHasDataByCandleTime sets HasData for each interval of the ranges given that a candle starts, from whether that
// candle has data, and leaves the intervals no candle starts as they were. Unlike SetHasDataFromCandles, which matches
// candles in order from a holder's first interval, it accepts gaps, candles away from an interval's start and any
// subset of a holder's ranges. It returns ErrDuplicateCandleTime, and changes no interval, when two candles start at
// the same time.
func SetHasDataByCandleTime(ranges []IntervalRange, candles []Candle) error {
	// UTC time keys match wall clock instants in any location and ignore monotonic clock readings
	starts := make(map[time.Time]bool, len(candles))
	for i := range candles {
		start := candles[i].Time.UTC()
		if _, ok := starts[start]; ok {
			return fmt.Errorf("%w '%v'", ErrDuplicateCandleTime, start)
		}
		starts[start] = candles[i].HasData()
	}
	for x := range ranges {
		for y := range ranges[x].Intervals {
			if hasData, ok := starts[ranges[x].Intervals[y].Start.Time.UTC()]; ok {
				ranges[x].Intervals[y].HasData = hasData
			}
		}
	}
	return nil
}

// IntervalsWithoutData returns how many intervals of the holder have no data, and how many intervals it holds
func (h *IntervalRangeHolder) IntervalsWithoutData() (missing, total uint64) {
	for x := range h.Ranges {
		for y := range h.Ranges[x].Intervals {
			total++
			if !h.Ranges[x].Intervals[y].HasData {
				missing++
			}
		}
	}
	return missing, total
}

// DataSummary returns a summary of a data range to highlight where data is missing
func (h *IntervalRangeHolder) DataSummary(includeHasData bool) []string {
	var (
		rangeStart, rangeEnd, prevStart, prevEnd time.Time
		rangeHasData                             bool
		rangeTexts                               []string
	)
	rangeStart = h.Start.Time
	for i := range h.Ranges {
		for j := range h.Ranges[i].Intervals {
			if h.Ranges[i].Intervals[j].HasData {
				if !rangeHasData && !rangeEnd.IsZero() {
					rangeTexts = append(rangeTexts, h.createDateSummaryRange(rangeStart, rangeEnd, rangeHasData))
					prevStart = rangeStart
					prevEnd = rangeEnd
					rangeStart = h.Ranges[i].Intervals[j].Start.Time
				}
				rangeHasData = true
			} else {
				if rangeHasData && !rangeEnd.IsZero() {
					if includeHasData {
						rangeTexts = append(rangeTexts, h.createDateSummaryRange(rangeStart, rangeEnd, rangeHasData))
					}
					prevStart = rangeStart
					prevEnd = rangeEnd
					rangeStart = h.Ranges[i].Intervals[j].Start.Time
				}
				rangeHasData = false
			}
			rangeEnd = h.Ranges[i].Intervals[j].End.Time
		}
	}
	if !rangeStart.Equal(prevStart) || !rangeEnd.Equal(prevEnd) {
		if (rangeHasData && includeHasData) || !rangeHasData {
			rangeTexts = append(rangeTexts, h.createDateSummaryRange(rangeStart, rangeEnd, rangeHasData))
		}
	}
	return rangeTexts
}

func (h *IntervalRangeHolder) createDateSummaryRange(start, end time.Time, hasData bool) string {
	dataString := "missing"
	if hasData {
		dataString = "has"
	}

	return fmt.Sprintf("%s data between %s and %s",
		dataString,
		start.Format(time.DateTime),
		end.Format(time.DateTime))
}

// CreateIntervalTime caches Unix nanoseconds for interval lookups.
func CreateIntervalTime(tt time.Time) IntervalTime {
	return IntervalTime{Time: tt, Ticks: tt.UnixNano()}
}

// Equal reports whether tt represents the same instant.
func (i *IntervalTime) Equal(tt time.Time) bool {
	return tt.UnixNano() == i.Ticks
}

// EqualSource checks whether two sets of candles
// come from the same data source
func (k *Item) EqualSource(i *Item) error {
	if k == nil || i == nil {
		return common.ErrNilPointer
	}
	if k.Exchange != i.Exchange ||
		k.Asset != i.Asset ||
		!k.Pair.Equal(i.Pair) {
		return fmt.Errorf("%v %v %v %w %v %v %v", k.Exchange, k.Asset, k.Pair, ErrItemNotEqual, i.Exchange, i.Asset, i.Pair)
	}
	if !k.UnderlyingPair.IsEmpty() && !i.UnderlyingPair.IsEmpty() && !k.UnderlyingPair.Equal(i.UnderlyingPair) {
		return fmt.Errorf("%w %v %v", ErrItemUnderlyingNotEqual, k.UnderlyingPair, i.UnderlyingPair)
	}
	return nil
}

// DeployExchangeIntervals aligns and stores supported intervals for an exchange
// for future matching.
func DeployExchangeIntervals(enabled ...IntervalCapacity) ExchangeIntervals {
	slices.SortFunc(enabled, func(a, b IntervalCapacity) int { return cmp.Compare(a.Interval, b.Interval) })

	supported := make(map[Interval]uint64)
	for x := range enabled {
		supported[enabled[x].Interval] = enabled[x].Capacity
	}
	return ExchangeIntervals{supported: supported, aligned: enabled}
}

// ExchangeSupported returns if the exchange directly supports the interval. In
// future this might be able to be deprecated because we can construct custom
// intervals from the supported list.
func (e *ExchangeIntervals) ExchangeSupported(in Interval) bool {
	_, ok := e.supported[in]
	return ok
}

// Construct fetches supported interval that can construct the required interval
// e.g. 1 hour interval candles can be made from 2 * 30 minute interval candles.
func (e *ExchangeIntervals) Construct(required Interval) (Interval, error) {
	if required <= 0 {
		return 0, ErrInvalidInterval
	}

	if _, ok := e.supported[required]; ok {
		// Directly supported by exchange can return.
		return required, nil
	}

	// Keep exchange requests on exact duration divisors. Gate advertises
	// six-month candles but its REST API rejects that interval.
	for _, supported := range slices.Backward(e.aligned) {
		source := supported.Interval
		if source <= 0 {
			return 0, fmt.Errorf("%w: supported interval %d", ErrInvalidInterval, source)
		}
		if source < required && required%source == 0 && source.CanTileInterval(required) {
			return source, nil
		}
	}
	return 0, ErrCannotConstructInterval
}

// GetIntervalResultLimit returns the maximum amount of candles that can be
// returned for a specific interval. If the individual interval limit is not set,
// it will be ignored and the global result limit will be returned.
func (e *ExchangeCapabilitiesEnabled) GetIntervalResultLimit(interval Interval) (uint64, error) {
	if e == nil {
		return 0, errExchangeCapabilitiesEnabledIsNil
	}

	val, ok := e.Intervals.supported[interval]
	if !ok {
		return 0, fmt.Errorf("[%s] %w", interval, errIntervalNotSupported)
	}

	if val > 0 {
		return val, nil
	}

	if e.GlobalResultLimit == 0 {
		return 0, fmt.Errorf("%w there is no global result limit set", errCannotFetchIntervalLimit)
	}

	return e.GlobalResultLimit, nil
}
