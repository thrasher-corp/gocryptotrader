package timeperiods

import (
	"errors"
	"math"
	"math/bits"
	"slices"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
)

const (
	stackBitWords = 128 // 1 KiB stack bitset covers up to 8,192 periods without heap allocation or stack growth.
)

var (
	errInvalidStartTime = errors.New("invalid start time")
	errInvalidEndTime   = errors.New("invalid end time")
	errInvalidPeriod    = errors.New("invalid period")
)

// FindTimeRangesContainingData will break the start and end into time periods using the provided period
// it will then check whether any comparisonTimes are within those periods and concatenate them
// eg if no comparisonTimes match, you will receive 1 TimeRange of Start End with dataInRange = false
// eg2 if 1 comparisonTime matches in the middle of start and end, you will receive three ranges
func FindTimeRangesContainingData(start, end time.Time, period time.Duration, comparisonTimes []time.Time) ([]TimeRange, error) {
	var errs error
	if start.IsZero() {
		errs = common.AppendError(errs, errInvalidStartTime)
	}
	if end.IsZero() {
		errs = common.AppendError(errs, errInvalidEndTime)
	}
	if err := validatePeriod(period); err != nil {
		errs = common.AppendError(errs, err)
	}
	if errs != nil {
		return nil, errs
	}

	startTrunc := start.Truncate(period)
	endTrunc := end.Truncate(period)
	if startTrunc.IsZero() || endTrunc.IsZero() || !startTrunc.Before(endTrunc) {
		return nil, nil
	}

	dSec := int64(period / time.Second)
	startUnix := startTrunc.Unix()
	endUnix := endTrunc.Unix()
	spanSec := endUnix - startUnix
	periodCount := spanSec / dSec

	if len(comparisonTimes) == 0 {
		return []TimeRange{{StartOfRange: startTrunc, EndOfRange: endTrunc}}, nil
	}

	if periodCount <= stackBitWords*64 {
		return findRangesBitset(startTrunc, endTrunc, startUnix, endUnix, spanSec, period, dSec, periodCount, comparisonTimes), nil
	}
	return findRangesSorted(startTrunc, endTrunc, startUnix, endUnix, period, dSec, periodCount, comparisonTimes), nil
}

func periodIndexFromUnix(delta int64, period time.Duration) int64 {
	switch period {
	case time.Minute:
		return delta / 60
	case time.Hour:
		return delta / 3600
	case 24 * time.Hour:
		return delta / 86400
	default:
		return delta
	}
}

func findRangesBitset(startTrunc, endTrunc time.Time, startUnix, endUnix, spanSec int64, period time.Duration, dSec, periodCount int64, comparisonTimes []time.Time) []TimeRange {
	endLimit := endUnix + dSec
	useFastCheck := spanSec <= math.MaxInt64-dSec

	var bitset [stackBitWords]uint64
	words := int((periodCount + 63) / 64)
	clear(bitset[:words])

	hasMatch := false
	if useFastCheck {
		for _, ct := range comparisonTimes {
			s := ct.Unix()
			if s < startUnix || s >= endLimit {
				continue
			}
			idx := periodIndexFromUnix(s-startUnix, period)
			bitset[idx>>6] |= 1 << (idx & 63)
			hasMatch = true
		}
	} else {
		for _, ct := range comparisonTimes {
			s := ct.Unix()
			if s < startUnix || (s >= endUnix && s-endUnix >= dSec) {
				continue
			}
			idx := periodIndexFromUnix(s-startUnix, period)
			bitset[idx>>6] |= 1 << (idx & 63)
			hasMatch = true
		}
	}
	if !hasMatch {
		return []TimeRange{{StartOfRange: startTrunc, EndOfRange: endTrunc}}
	}

	// Mask trailing bits beyond periodCount in the final word.
	if rem := periodCount & 63; rem != 0 {
		bitset[words-1] &= (uint64(1) << rem) - 1
	}

	// Count 0->1 rising edges in one popcnt per word; total ranges = 2*starts + 1 - firstBit - lastBit.
	rangeCount := countBitsetRanges(bitset[:words], periodCount)
	ranges := make([]TimeRange, rangeCount)
	out := 0

	loc := startTrunc.Location()
	maxDirectIdx := math.MaxInt64 / int64(period)
	var mergedEnd int64
	prevEnd := startTrunc
	inData := false

	for wIdx, word := range bitset[:words] {
		base := int64(wIdx) << 6
		if word == ^uint64(0) {
			if !inData {
				if base > mergedEnd {
					gapEnd := bucketTime(startTrunc, loc, startUnix, period, dSec, maxDirectIdx, base)
					ranges[out] = TimeRange{
						StartOfRange: prevEnd,
						EndOfRange:   gapEnd,
					}
					out++
					prevEnd = gapEnd
				}
				inData = true
			}
			continue
		}
		if word == 0 {
			if inData {
				endOfData := bucketTime(startTrunc, loc, startUnix, period, dSec, maxDirectIdx, base)
				ranges[out] = TimeRange{
					StartOfRange:   prevEnd,
					EndOfRange:     endOfData,
					HasDataInRange: true,
				}
				out++
				prevEnd = endOfData
				mergedEnd = base
				inData = false
			}
			continue
		}
		for word != 0 {
			tz := int64(bits.TrailingZeros64(word))
			pos := base + tz
			shifted := word >> tz
			if !inData && shifted&1 != 0 && tz+1 < 64 && shifted&2 == 0 {
				// Common sparse case: an isolated single-period run emits its preceding gap and data run together.
				word &= ^(uint64(3) << tz)
				endPos := pos + 1
				if pos > mergedEnd {
					gapEnd := bucketTime(startTrunc, loc, startUnix, period, dSec, maxDirectIdx, pos)
					endOfData := bucketTime(startTrunc, loc, startUnix, period, dSec, maxDirectIdx, endPos)
					ranges[out] = TimeRange{
						StartOfRange: prevEnd,
						EndOfRange:   gapEnd,
					}
					ranges[out+1] = TimeRange{
						StartOfRange:   gapEnd,
						EndOfRange:     endOfData,
						HasDataInRange: true,
					}
					out += 2
					prevEnd = endOfData
					mergedEnd = endPos
					continue
				}
			}
			if !inData {
				if pos > mergedEnd {
					gapEnd := bucketTime(startTrunc, loc, startUnix, period, dSec, maxDirectIdx, pos)
					ranges[out] = TimeRange{
						StartOfRange: prevEnd,
						EndOfRange:   gapEnd,
					}
					out++
					prevEnd = gapEnd
				}
				inData = true
			}
			ones := int64(bits.TrailingZeros64(^shifted))
			endBit := tz + ones
			if endBit < 64 {
				word &= ^uint64(0) << endBit
				endPos := pos + ones
				endOfData := bucketTime(startTrunc, loc, startUnix, period, dSec, maxDirectIdx, endPos)
				ranges[out] = TimeRange{
					StartOfRange:   prevEnd,
					EndOfRange:     endOfData,
					HasDataInRange: true,
				}
				out++
				prevEnd = endOfData
				mergedEnd = endPos
				inData = false
			} else {
				break
			}
		}
	}
	if inData {
		ranges[out] = TimeRange{
			StartOfRange:   prevEnd,
			EndOfRange:     endTrunc,
			HasDataInRange: true,
		}
		return ranges
	}
	if mergedEnd < periodCount {
		ranges[out] = TimeRange{
			StartOfRange: prevEnd,
			EndOfRange:   endTrunc,
		}
	}
	return ranges
}

func countBitsetRanges(bitset []uint64, periodCount int64) int {
	var starts int
	var prevHigh uint64
	for _, word := range bitset {
		starts += bits.OnesCount64(word &^ (word<<1 | prevHigh))
		prevHigh = word >> 63
	}
	firstBit := int(bitset[0] & 1)
	lastBit := int((bitset[len(bitset)-1] >> ((periodCount - 1) & 63)) & 1)
	return 2*starts + 1 - firstBit - lastBit
}

func findRangesSorted(startTrunc, endTrunc time.Time, startUnix, endUnix int64, period time.Duration, dSec, periodCount int64, comparisonTimes []time.Time) []TimeRange {
	var idxBuf [256]int64
	matched := idxBuf[:0]
	sorted := true
	var prev int64
	for i := range comparisonTimes {
		s := comparisonTimes[i].Unix()
		if s < startUnix || (s >= endUnix && s-endUnix >= dSec) {
			continue
		}
		idx := periodIndexFromUnix(s-startUnix, period)
		if len(matched) > 0 && idx < prev {
			sorted = false
		}
		prev = idx
		matched = append(matched, idx)
	}
	if len(matched) == 0 {
		return []TimeRange{{StartOfRange: startTrunc, EndOfRange: endTrunc}}
	}
	if !sorted {
		slices.Sort(matched)
	}

	loc := startTrunc.Location()
	maxDirectIdx := math.MaxInt64 / int64(period)
	var ranges []TimeRange
	var mergedEnd int64
	prevEnd := startTrunc

	for i := 0; i < len(matched); {
		runStart := matched[i]
		runEnd := runStart
		for i++; i < len(matched) && matched[i] <= runEnd+1; i++ {
			runEnd = matched[i]
		}
		if runStart > mergedEnd {
			gapEnd := bucketTime(startTrunc, loc, startUnix, period, dSec, maxDirectIdx, runStart)
			ranges = append(ranges, TimeRange{
				StartOfRange: prevEnd,
				EndOfRange:   gapEnd,
			})
			prevEnd = gapEnd
		}
		endOfData := endTrunc
		if runEnd < periodCount-1 {
			endOfData = bucketTime(startTrunc, loc, startUnix, period, dSec, maxDirectIdx, runEnd+1)
		}
		ranges = append(ranges, TimeRange{
			StartOfRange:   prevEnd,
			EndOfRange:     endOfData,
			HasDataInRange: true,
		})
		prevEnd = endOfData
		mergedEnd = runEnd + 1
	}
	if mergedEnd < periodCount {
		ranges = append(ranges, TimeRange{
			StartOfRange: prevEnd,
			EndOfRange:   endTrunc,
		})
	}
	return ranges
}

func bucketTime(startTrunc time.Time, loc *time.Location, startUnix int64, period time.Duration, dSec, maxDirectIdx, idx int64) time.Time {
	if idx <= maxDirectIdx {
		return startTrunc.Add(time.Duration(idx) * period)
	}
	return time.Unix(startUnix+idx*dSec, 0).In(loc)
}

func validatePeriod(period time.Duration) error {
	if period != time.Hour &&
		period != time.Second &&
		period != time.Minute &&
		period != time.Hour*24 {
		return errInvalidPeriod
	}
	return nil
}

// CalculateTimePeriodsInRange can break down start and end times into time periods
// eg 1 hourly intervals
func CalculateTimePeriodsInRange(start, end time.Time, period time.Duration) ([]TimePeriod, error) {
	var errs error
	if start.IsZero() {
		errs = common.AppendError(errs, errInvalidStartTime)
	}
	if end.IsZero() {
		errs = common.AppendError(errs, errInvalidEndTime)
	}
	if err := validatePeriod(period); err != nil {
		errs = common.AppendError(errs, err)
	}
	if errs != nil {
		return nil, errs
	}

	var t TimePeriodCalculator
	t.periodDuration = period
	t.start = start.Truncate(period)
	t.end = end.Truncate(period)

	t.calculatePeriods()

	return t.TimePeriods, nil
}

func periodCountForRange(start, end time.Time, period time.Duration) int64 {
	if start.IsZero() || end.IsZero() || !start.Before(end) {
		return 0
	}
	if period >= time.Second && period%time.Second == 0 {
		dSec := int64(period / time.Second)
		return (end.Unix() - start.Unix()) / dSec
	}
	var count int64
	for iterateDateMate := start; iterateDateMate.Before(end); iterateDateMate = iterateDateMate.Add(period) {
		count++
	}
	return count
}

func (t *TimePeriodCalculator) calculatePeriods() {
	count := periodCountForRange(t.start, t.end, t.periodDuration)
	if count == 0 {
		return
	}
	total := int64(len(t.TimePeriods)) + count
	if total <= int64(cap(t.TimePeriods)) {
		t.TimePeriods = t.TimePeriods[:total]
	} else {
		grown := make([]TimePeriod, total)
		copy(grown, t.TimePeriods)
		t.TimePeriods = grown
	}
	periods := t.TimePeriods[total-count : total]
	iterateDateMate := t.start
	for i := range periods {
		periods[i] = TimePeriod{Time: iterateDateMate}
		iterateDateMate = iterateDateMate.Add(t.periodDuration)
	}
}

func matchPeriodIndex(t, base time.Time, baseUnix int64, period time.Duration, count int) (int, bool) {
	if count <= 0 {
		return 0, false
	}
	if period >= time.Second && period%time.Second == 0 {
		dSec := int64(period / time.Second)
		s := t.Unix()
		if s < baseUnix {
			return 0, false
		}
		idx := (s - baseUnix) / dSec
		if idx >= int64(count) {
			return 0, false
		}
		return int(idx), true
	}
	comparisonTime := t.Truncate(period)
	if comparisonTime.Before(base) {
		return 0, false
	}
	offset := comparisonTime.Sub(base)
	if offset%period != 0 {
		return 0, false
	}
	idx := int(offset / period)
	if idx < 0 || idx >= count {
		return 0, false
	}
	return idx, true
}

// setTimePeriodExists compares loaded comparisonTimes
// against calculated TimePeriods to determine whether
// there is existing data within the time period
func (t *TimePeriodCalculator) setTimePeriodExists() {
	periodOffset := len(t.TimePeriods)
	t.calculatePeriods()
	if len(t.TimePeriods) == 0 {
		return
	}
	newPeriods := t.TimePeriods[periodOffset:]
	var newBase time.Time
	var newBaseUnix int64
	if len(newPeriods) > 0 {
		newBase = newPeriods[0].Time
		newBaseUnix = newBase.Unix()
	}
	// Check every period retained from earlier calls because the same
	// timestamp may appear in more than one previously appended range.
	for i := range t.comparisonTimes {
		comparisonTime := t.comparisonTimes[i]
		for j := range periodOffset {
			if t.TimePeriods[j].Time.Truncate(t.periodDuration).Equal(comparisonTime.Truncate(t.periodDuration)) {
				t.TimePeriods[j].dataInRange = true
			}
		}
		if len(newPeriods) > 0 {
			if idx, ok := matchPeriodIndex(comparisonTime, newBase, newBaseUnix, t.periodDuration, len(newPeriods)); ok {
				newPeriods[idx].dataInRange = true
			}
		}
	}
}

// Sort will sort the time period asc or desc
func (t *TimePeriodCalculator) Sort(desc bool) {
	slices.SortFunc(t.TimePeriods, func(a, b TimePeriod) int {
		if desc {
			return b.Time.Compare(a.Time)
		}
		return a.Time.Compare(b.Time)
	})
}
