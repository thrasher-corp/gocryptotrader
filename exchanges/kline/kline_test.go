package kline

import (
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/database"
	"github.com/thrasher-corp/gocryptotrader/database/repository/candle"
	"github.com/thrasher-corp/gocryptotrader/database/repository/exchange"
	"github.com/thrasher-corp/gocryptotrader/database/testhelpers"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/goose"
)

var (
	verbose       = false
	testExchanges = []exchange.Details{{Name: "one"}}
)

func TestRemoveDuplicates(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	k := &Item{Candles: []Candle{
		{Time: start.Add(2 * time.Minute), Open: 5},
		{Time: start, Open: 9},
		{Time: start, Open: 7},
		{Time: start.Add(2 * time.Minute), Open: 1},
		{Time: start.In(time.FixedZone("UTC+10", 10*60*60)), Open: 12}, // Same instant as start
		{Time: start.Add(time.Second), Open: 3},
	}}
	backing := &k.Candles[0]
	k.RemoveDuplicates()
	require.Equal(t, []Candle{
		{Time: start.Add(2 * time.Minute), Open: 5},
		{Time: start, Open: 9},
		{Time: start.Add(time.Second), Open: 3},
	}, k.Candles, "RemoveDuplicates must keep the first candle for each timestamp in its original order")
	assert.Same(t, backing, &k.Candles[0], "RemoveDuplicates should filter the slice in place")

	t.Run("subsecond timestamps", func(t *testing.T) {
		t.Parallel()
		first := start.Add(100 * time.Millisecond)
		second := start.Add(200 * time.Millisecond)
		third := start.Add(300 * time.Millisecond)
		k := &Item{Candles: []Candle{
			{Time: first, Open: 1},
			{Time: second, Open: 2},
			{Time: first, Open: 4},
			{Time: third, Open: 3},
			{Time: second.In(time.FixedZone("UTC+10", 10*60*60)), Open: 5},
		}}
		backing := &k.Candles[0]
		k.RemoveDuplicates()
		require.Equal(t, []Candle{
			{Time: first, Open: 1},
			{Time: second, Open: 2},
			{Time: third, Open: 3},
		}, k.Candles, "RemoveDuplicates must keep the first candle for each distinct subsecond timestamp")
		assert.Same(t, backing, &k.Candles[0], "RemoveDuplicates should filter the slice in place")
	})
}

func TestValidateData(t *testing.T) {
	t.Parallel()
	err := validateData(nil)
	if err == nil {
		t.Error("error cannot be nil")
	}

	var empty []order.TradeHistory
	err = validateData(empty)
	if err == nil {
		t.Error("error cannot be nil")
	}

	tn := time.Now()
	trade1 := []order.TradeHistory{
		{Timestamp: tn.Add(2 * time.Minute), TID: "2"},
		{Timestamp: tn.Add(time.Minute), TID: "1"},
		{Timestamp: tn.Add(3 * time.Minute), TID: "3"},
	}

	err = validateData(trade1)
	if err == nil {
		t.Error("error cannot be nil")
	}

	trade2 := []order.TradeHistory{
		{Timestamp: tn.Add(2 * time.Minute), TID: "2", Amount: 1, Price: 0},
	}

	err = validateData(trade2)
	if err == nil {
		t.Error("error cannot be nil")
	}

	trade3 := []order.TradeHistory{
		{TID: "2", Amount: 1, Price: 0},
	}

	err = validateData(trade3)
	if err == nil {
		t.Error("error cannot be nil")
	}

	trade4 := []order.TradeHistory{
		{Timestamp: tn.Add(2 * time.Minute), TID: "2", Amount: 1, Price: 1000},
		{Timestamp: tn.Add(time.Minute), TID: "1", Amount: 1, Price: 1001},
		{Timestamp: tn.Add(3 * time.Minute), TID: "3", Amount: 1, Price: 1001.5},
	}

	err = validateData(trade4)
	assert.NoError(t, err)

	if trade4[0].TID != "1" || trade4[1].TID != "2" || trade4[2].TID != "3" {
		t.Error("trade history sorted incorrectly")
	}
}

func TestCreateKline(t *testing.T) {
	t.Parallel()

	pair := currency.NewBTCUSD()
	_, err := CreateKline(nil, OneMin, pair, asset.Spot, "Binance")
	require.ErrorIs(t, err, errInsufficientTradeData)

	tradeTotal := 24000
	trades := make([]order.TradeHistory, tradeTotal)
	execution := time.Now()
	for x := range tradeTotal {
		price, rndTime := 1000+float64(rand.IntN(1000)), rand.IntN(10) //nolint:gosec // no need to import crypto/rand for testing
		execution = execution.Add(time.Duration(rndTime) * time.Second)
		trades[x] = order.TradeHistory{
			Timestamp: execution,
			Amount:    1, // Keep as one for counting
			Price:     price,
		}
	}

	_, err = CreateKline(trades, 0, pair, asset.Spot, "Binance")
	require.ErrorIs(t, err, ErrInvalidInterval)

	c, err := CreateKline(trades, OneMin, pair, asset.Spot, "Binance")
	if err != nil {
		t.Fatal(err)
	}

	var amounts float64
	for x := range c.Candles {
		amounts += c.Candles[x].Volume
	}
	if amounts != float64(tradeTotal) {
		t.Fatalf("received: '%v' but expected '%v'", amounts, float64(tradeTotal))
	}
}

func TestCreateKline_OneMonth(t *testing.T) {
	t.Parallel()

	start := time.Date(2024, 1, 15, 12, 0, 0, 0, time.UTC)
	trades := []order.TradeHistory{
		{
			Timestamp: start,
			Amount:    1,
			Price:     10,
		},
		{
			Timestamp: start.AddDate(0, 1, 0),
			Amount:    2,
			Price:     20,
		},
		{
			Timestamp: start.AddDate(0, 1, 10),
			Amount:    3,
			Price:     25,
		},
		{
			Timestamp: time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC),
			Amount:    4,
			Price:     30,
		},
	}

	k, err := CreateKline(trades, OneMonth, currency.NewBTCUSDT(), asset.Spot, "Binance")
	require.NoError(t, err, "CreateKline must not error for month-aligned trades")
	require.Len(t, k.Candles, 3, "CreateKline must return a candle for each covered month")

	assert.Equal(t, time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), k.Candles[0].Time, "First candle time should align to the start of January")
	assert.Equal(t, 10.0, k.Candles[0].Open, "First candle open should reflect the first January trade")
	assert.Equal(t, 1.0, k.Candles[0].Volume, "First candle volume should reflect the January trades")

	assert.Equal(t, time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC), k.Candles[1].Time, "Second candle time should align to the start of February")
	assert.Equal(t, 20.0, k.Candles[1].Open, "Second candle open should reflect the first February trade")
	assert.Equal(t, 25.0, k.Candles[1].Close, "Second candle close should reflect the final February trade")
	assert.Equal(t, 5.0, k.Candles[1].Volume, "Second candle volume should reflect the February trades")

	assert.Equal(t, time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC), k.Candles[2].Time, "Third candle time should align to the start of March")
	assert.Equal(t, 30.0, k.Candles[2].Open, "Third candle open should reflect the March trade")
	assert.Equal(t, 4.0, k.Candles[2].Volume, "Third candle volume should reflect the March trades")
}

func TestIntervalIsCalendar(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		interval Interval
		want     bool
	}{
		{interval: OneMin},
		{interval: OneDay},
		{interval: ThreeWeek},
		{interval: OneMonth, want: true},
		{interval: ThreeMonth, want: true},
		{interval: SixMonth, want: true},
		{interval: NineMonth, want: true},
		{interval: OneYear, want: true},
		{interval: OneMonth + 1},
	} {
		t.Run(tc.interval.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, tc.interval.IsCalendar(), "IsCalendar should report whether the interval follows calendar months")
		})
	}
}

func TestIntervalStart(t *testing.T) {
	t.Parallel()
	at := time.Date(2024, 3, 1, 10, 30, 0, 0, time.FixedZone("AEDT", 11*60*60)) // 29 February in UTC
	for _, tc := range []struct {
		interval Interval
		want     time.Time
	}{
		{interval: OneHour, want: time.Date(2024, 2, 29, 23, 0, 0, 0, time.UTC)},
		{interval: OneWeek, want: time.Date(2024, 2, 26, 0, 0, 0, 0, time.UTC)},
		{interval: OneMonth, want: time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC)},
		{interval: ThreeMonth, want: time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)},
		{interval: SixMonth, want: time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)},
		{interval: NineMonth, want: time.Date(2023, 7, 1, 0, 0, 0, 0, time.UTC)},
		{interval: OneYear, want: time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)},
	} {
		t.Run(tc.interval.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, tc.interval.Start(at), "Start should return when the candle starts")
		})
	}
}

func TestIntervalEnd(t *testing.T) {
	t.Parallel()
	date := func(year int, month time.Month, day int) time.Time {
		return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	}
	for _, tc := range []struct {
		interval Interval
		start    time.Time
		want     time.Time
	}{
		{interval: OneHour, start: date(2025, 1, 1), want: date(2025, 1, 1).Add(time.Hour)},
		{interval: OneWeek, start: date(2025, 1, 6), want: date(2025, 1, 13)},
		{interval: OneMonth, start: date(2025, 2, 1), want: date(2025, 3, 1)},
		{interval: ThreeMonth, start: date(2025, 7, 1), want: date(2025, 10, 1)},
		{interval: SixMonth, start: date(2025, 7, 1), want: date(2026, 1, 1)},
		{interval: NineMonth, start: date(2025, 1, 1), want: date(2025, 10, 1)},
		{interval: OneYear, start: date(2024, 1, 1), want: date(2025, 1, 1)},
	} {
		t.Run(tc.interval.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, tc.interval.End(tc.start), "End should return when the candle ends")
		})
	}
}

func TestAlignIntervalStart(t *testing.T) {
	t.Parallel()

	offset := time.FixedZone("UTC+10", 10*60*60)
	for _, tc := range []struct {
		name     string
		input    time.Time
		interval Interval
		expected time.Time
	}{
		{
			name:     "DurationInterval",
			input:    time.Date(2024, 5, 15, 10, 45, 59, 123, offset),
			interval: OneHour,
			expected: time.Date(2024, 5, 15, 0, 0, 0, 0, time.UTC),
		},
		{
			name:     "OneMonth",
			input:    time.Date(2024, 5, 15, 10, 45, 59, 123, offset),
			interval: OneMonth,
			expected: time.Date(2024, 5, 1, 0, 0, 0, 0, time.UTC),
		},
		{
			name:     "ThreeMonth",
			input:    time.Date(2024, 5, 15, 10, 45, 59, 123, offset),
			interval: ThreeMonth,
			expected: time.Date(2024, 4, 1, 0, 0, 0, 0, time.UTC),
		},
		{
			name:     "SixMonth",
			input:    time.Date(2026, 8, 15, 10, 45, 59, 123, offset),
			interval: SixMonth,
			expected: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
		},
		{
			name:     "NineMonth after a January start",
			input:    time.Date(2026, 8, 15, 10, 45, 59, 123, offset),
			interval: NineMonth,
			expected: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
		},
		{
			name:     "NineMonth a month before a start",
			input:    time.Date(2026, 6, 30, 10, 45, 59, 123, offset),
			interval: NineMonth,
			expected: time.Date(2025, 10, 1, 0, 0, 0, 0, time.UTC),
		},
		{
			name:     "NineMonth across a year end",
			input:    time.Date(2026, 2, 15, 10, 45, 59, 123, offset),
			interval: NineMonth,
			expected: time.Date(2025, 10, 1, 0, 0, 0, 0, time.UTC),
		},
		{
			name:     "NineMonth opening in April",
			input:    time.Date(2027, 5, 15, 10, 45, 59, 123, offset),
			interval: NineMonth,
			expected: time.Date(2027, 4, 1, 0, 0, 0, 0, time.UTC),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.expected, alignIntervalStart(tc.input, tc.interval), "alignIntervalStart should return the expected UTC boundary")
		})
	}
}

func TestNextIntervalStart(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		input    time.Time
		interval Interval
		expected time.Time
	}{
		{
			name:     "DurationInterval",
			input:    time.Date(2024, 5, 15, 0, 0, 0, 0, time.UTC),
			interval: OneHour,
			expected: time.Date(2024, 5, 15, 1, 0, 0, 0, time.UTC),
		},
		{
			name:     "OneMonth",
			input:    time.Date(2024, 5, 15, 10, 45, 59, 0, time.UTC),
			interval: OneMonth,
			expected: time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC),
		},
		{
			name:     "ThreeMonth",
			input:    time.Date(2024, 5, 15, 10, 45, 59, 0, time.UTC),
			interval: ThreeMonth,
			expected: time.Date(2024, 7, 1, 0, 0, 0, 0, time.UTC),
		},
		{
			name:     "NineMonth",
			input:    time.Date(2026, 8, 15, 10, 45, 59, 0, time.UTC),
			interval: NineMonth,
			expected: time.Date(2027, 4, 1, 0, 0, 0, 0, time.UTC),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.expected, nextIntervalStart(tc.input, tc.interval), "nextIntervalStart should return the expected boundary")
		})
	}
}

func TestIntervalCount(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		start    time.Time
		end      time.Time
		interval Interval
		expected uint64
	}{
		{
			name:     "InvalidWindow",
			start:    time.Date(2024, 1, 1, 3, 0, 0, 0, time.UTC),
			end:      time.Date(2024, 1, 1, 3, 0, 0, 0, time.UTC),
			interval: OneHour,
			expected: 0,
		},
		{
			name:     "DurationInterval",
			start:    time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC),
			end:      time.Date(2024, 1, 1, 3, 0, 0, 0, time.UTC),
			interval: OneHour,
			expected: 3,
		},
		{
			name:     "CalendarInterval",
			start:    time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC),
			end:      time.Date(2024, 4, 1, 0, 0, 0, 0, time.UTC),
			interval: OneMonth,
			expected: 3,
		},
		{
			name:     "QuarterlyCalendarInterval",
			start:    time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC),
			end:      time.Date(2024, 10, 1, 0, 0, 0, 0, time.UTC),
			interval: ThreeMonth,
			expected: 3,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.expected, intervalCount(tc.start, tc.end, tc.interval), "intervalCount should return the expected interval total")
		})
	}
}

func TestIntervalCountAsInt(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		start    time.Time
		end      time.Time
		interval Interval
		expected int
	}{
		{
			name:     "InvalidWindow",
			start:    time.Date(2024, 1, 1, 3, 0, 0, 0, time.UTC),
			end:      time.Date(2024, 1, 1, 3, 0, 0, 0, time.UTC),
			interval: OneHour,
			expected: 0,
		},
		{
			name:     "DurationInterval",
			start:    time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC),
			end:      time.Date(2024, 1, 1, 3, 0, 0, 0, time.UTC),
			interval: OneHour,
			expected: 3,
		},
		{
			name:     "CalendarInterval",
			start:    time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC),
			end:      time.Date(2024, 4, 1, 0, 0, 0, 0, time.UTC),
			interval: OneMonth,
			expected: 3,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			count, err := intervalCountAsInt(tc.start, tc.end, tc.interval)

			require.NoError(t, err, "intervalCountAsInt must not error for supported ranges")
			assert.Equal(t, tc.expected, count, "intervalCountAsInt should return the expected interval total")
		})
	}
}

func TestKlineWord(t *testing.T) {
	t.Parallel()
	if OneDay.Word() != "oneday" {
		t.Fatalf("unexpected result: %v", OneDay.Word())
	}
}

func TestKlineDuration(t *testing.T) {
	t.Parallel()
	if OneDay.Duration() != time.Hour*24 {
		t.Fatalf("unexpected result: %v", OneDay.Duration())
	}
}

func TestKlineShort(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "24h", OneDay.Short(), "One day should show as 24h")
	assert.Equal(t, "1h", OneHour.Short(), "One hour should truncate 0m0s suffix")
	assert.Equal(t, "raw", Raw.Short(), "Raw should return raw")
}

func TestDurationToWord(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		interval Interval
	}{
		{"raw", Raw},
		{"tenmillisec", TenMilliseconds},
		{"twentymillisec", TwentyMilliseconds},
		{"hundredmillisec", HundredMilliseconds},
		{"twohundredfiftymillisec", TwoHundredAndFiftyMilliseconds},
		{"thousandmillisec", ThousandMilliseconds},
		{"tensec", TenSecond},
		{"fifteensecond", FifteenSecond},
		{"thirtysecond", ThirtySecond},
		{"onemin", OneMin},
		{"threemin", ThreeMin},
		{"fivemin", FiveMin},
		{"tenmin", TenMin},
		{"fifteenmin", FifteenMin},
		{"thirtymin", ThirtyMin},
		{"onehour", OneHour},
		{"twohour", TwoHour},
		{"threehour", ThreeHour},
		{"fourhour", FourHour},
		{"sixhour", SixHour},
		{"sevenhour", SevenHour},
		{"eighthour", OneHour * 8},
		{"twelvehour", TwelveHour},
		{"oneday", OneDay},
		{"twoday", TwoDay},
		{"threeday", ThreeDay},
		{"fiveday", FiveDay},
		{"fifteenday", FifteenDay},
		{"oneweek", OneWeek},
		{"twoweek", TwoWeek},
		{"threeweek", ThreeWeek},
		{"onemonth", OneMonth},
		{"threemonth", ThreeMonth},
		{"sixmonth", SixMonth},
		{"ninemonth", NineMonth},
		{"oneyear", OneYear},
		{"notfound", Interval(time.Hour * 1337)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.name, tc.interval.Word(), "interval word should match the expected spelling")
		})
	}
}

func TestTotalCandlesPerInterval(t *testing.T) {
	t.Parallel()

	tmNow := time.Now()
	assert.Equal(t, uint64(0), TotalCandlesPerInterval(tmNow.AddDate(0, 0, 1), tmNow, OneMin))

	start := time.Date(2019, 1, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		interval Interval
		expected uint64
	}{
		{
			FifteenSecond,
			2102400,
		},
		{
			OneMin,
			525600,
		},
		{
			ThreeMin,
			175200,
		},
		{
			FiveMin,
			105120,
		},
		{
			TenMin,
			52560,
		},
		{
			FifteenMin,
			35040,
		},
		{
			ThirtyMin,
			17520,
		},
		{
			OneHour,
			8760,
		},
		{
			TwoHour,
			4380,
		},
		{
			FourHour,
			2190,
		},
		{
			SixHour,
			1460,
		},
		{
			OneHour * 8,
			1095,
		},
		{
			TwelveHour,
			730,
		},
		{
			OneDay,
			365,
		},
		{
			ThreeDay,
			121,
		},
		{
			FiveDay,
			73,
		},
		{
			FifteenDay,
			24,
		},
		{
			OneWeek,
			52,
		},
		{
			TwoWeek,
			26,
		},
		{
			OneMonth,
			12,
		},
		{
			OneYear,
			1,
		},
	} {
		t.Run(tc.interval.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.expected, TotalCandlesPerInterval(start, end, tc.interval))
		})
	}
}

func TestCalculateCandleDateRanges(t *testing.T) {
	t.Parallel()
	pt := time.Date(2019, 1, 1, 0, 0, 0, 0, time.UTC)
	ft := time.Date(2222, 1, 1, 0, 0, 0, 0, time.UTC)
	et := time.Date(2020, 1, 1, 1, 0, 0, 0, time.UTC)

	_, err := CalculateCandleDateRanges(time.Time{}, time.Time{}, OneMin, 300)
	assert.ErrorIs(t, err, common.ErrDateUnset)

	_, err = CalculateCandleDateRanges(et, pt, OneMin, 300)
	assert.ErrorIs(t, err, common.ErrStartAfterEnd)

	_, err = CalculateCandleDateRanges(et, ft, 0, 300)
	assert.ErrorIs(t, err, ErrInvalidInterval)

	_, err = CalculateCandleDateRanges(et, et, OneMin, 300)
	assert.ErrorIs(t, err, common.ErrStartEqualsEnd)

	v, err := CalculateCandleDateRanges(pt, et, OneWeek, 300)
	require.NoError(t, err)
	assert.Equal(t, int64(1_546_214_400_000_000_000), v.Ranges[0].Start.Ticks, "weekly start should be in Unix nanoseconds")

	v, err = CalculateCandleDateRanges(pt, et, OneWeek, 100)
	require.NoError(t, err)
	assert.Equal(t, 1, len(v.Ranges))
	assert.Equal(t, 52, len(v.Ranges[0].Intervals))

	monthStart := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	v, err = CalculateCandleDateRanges(monthStart, monthStart.AddDate(0, 3, 0), OneMonth, 10)
	require.NoError(t, err)
	require.Len(t, v.Ranges, 1)
	require.Len(t, v.Ranges[0].Intervals, 3)

	assert.Equal(t, monthStart, v.Ranges[0].Intervals[0].Start.Time)
	assert.Equal(t, monthStart.AddDate(0, 1, 0), v.Ranges[0].Intervals[1].Start.Time)
	assert.Equal(t, monthStart.AddDate(0, 2, 0), v.Ranges[0].Intervals[2].Start.Time)

	v, err = CalculateCandleDateRanges(et, ft, OneWeek, 5)
	require.NoError(t, err)
	assert.Equal(t, 2108, len(v.Ranges))
	assert.Equal(t, 5, len(v.Ranges[0].Intervals))
	lenRanges := len(v.Ranges) - 1
	lenIntervals := len(v.Ranges[lenRanges].Intervals) - 1
	assert.True(t, v.Ranges[lenRanges].Intervals[lenIntervals].End.Equal(ft.Round(OneWeek.Duration())))

	start := time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	v, err = CalculateCandleDateRanges(start, end, OneDay, 0)
	require.NoError(t, err)
	assert.Equal(t, uint64(1), v.Limit)

	t.Run("limit above the interval count gives one range", func(t *testing.T) {
		t.Parallel()
		v, err := CalculateCandleDateRanges(pt, et, OneWeek, math.MaxUint64)
		require.NoError(t, err, "CalculateCandleDateRanges must not error")
		require.Len(t, v.Ranges, 1, "CalculateCandleDateRanges must return one range")
		assert.Len(t, v.Ranges[0].Intervals, 52, "the range should hold every interval")
	})
}

func TestItem_SortCandlesByTimestamp(t *testing.T) {
	t.Parallel()
	tempKline := Item{
		Exchange: "testExchange",
		Pair:     currency.NewBTCUSDT(),
		Asset:    asset.Spot,
		Interval: OneDay,
	}

	for x := range 100 {
		y := rand.Float64() //nolint:gosec // used for generating test data, no need to import crypto/rand
		tempKline.Candles = append(tempKline.Candles,
			Candle{
				Time:   time.Now().AddDate(0, 0, -x),
				Open:   y,
				High:   y + float64(x),
				Low:    y - float64(x),
				Close:  y,
				Volume: y,
			})
	}

	tempKline.SortCandlesByTimestamp(false)
	if tempKline.Candles[0].Time.After(tempKline.Candles[1].Time) {
		t.Fatal("expected kline.Candles to be in descending order")
	}

	tempKline.SortCandlesByTimestamp(true)
	if tempKline.Candles[0].Time.Before(tempKline.Candles[1].Time) {
		t.Fatal("expected kline.Candles to be in ascending order")
	}
}

func setupTest(t *testing.T) {
	t.Helper()
	if verbose {
		err := testhelpers.EnableVerboseTestOutput()
		require.NoError(t, err, "EnableVerboseTestOutput must not error")
	}

	testhelpers.MigrationDir = filepath.Join("..", "..", "database", "migrations")
	testhelpers.PostgresTestDatabase = testhelpers.GetConnectionDetails()
	testhelpers.TempDir = t.TempDir()
}

func TestStoreInDatabase(t *testing.T) {
	setupTest(t)

	for _, tc := range []struct {
		name   string
		config *database.Config
		seedDB func(bool) error
		runner func(t *testing.T)
		closer func(dbConn *database.Instance) error
	}{
		{
			name:   "postgresql",
			config: testhelpers.PostgresTestDatabase,
			seedDB: seedDB,
		},
		{
			name: "SQLite",
			config: &database.Config{
				Driver:   database.DBSQLite3,
				Database: "./testdb",
			},
			seedDB: seedDB,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !testhelpers.CheckValidConfig(&tc.config.ConnectionDetails) {
				t.Skip("database not configured skipping test")
			}

			dbConn, err := testhelpers.ConnectToDatabase(tc.config)
			require.NoError(t, err)

			if tc.seedDB != nil {
				require.NoError(t, tc.seedDB(false))
			}

			_, ohlcvData, err := genOHCLVData()
			require.NoError(t, err)
			r, err := StoreInDatabase(&ohlcvData, false)
			require.NoError(t, err)
			assert.Equal(t, uint64(365), r)

			r, err = StoreInDatabase(&ohlcvData, true)
			require.NoError(t, err)
			assert.Equal(t, uint64(365), r)

			err = testhelpers.CloseDatabase(dbConn)
			assert.NoError(t, err)
		})
	}

	err := os.RemoveAll(testhelpers.TempDir)
	if err != nil {
		t.Fatalf("Failed to remove temp db file: %v", err)
	}
}

func TestStoreInDatabase_OneMonthAlignment(t *testing.T) {
	setupTest(t)

	config := &database.Config{
		Driver:   database.DBSQLite3,
		Database: "./testdb",
	}
	dbConn, err := testhelpers.ConnectToDatabase(config)
	require.NoError(t, err, "ConnectToDatabase must not error for SQLite")
	t.Cleanup(func() {
		assert.NoError(t, testhelpers.CloseDatabase(dbConn), "CloseDatabase should not error for SQLite")
		assert.NoError(t, os.RemoveAll(testhelpers.TempDir), "Removing the temporary database should not error")
	})

	require.NoError(t, seedDB(false), "seedDB must not error for SQLite")

	in := &Item{
		Exchange: testExchanges[0].Name,
		Pair:     currency.NewBTCUSDT(),
		Asset:    asset.Spot,
		Interval: OneMonth,
		Candles: []Candle{
			{
				Time:   time.Date(2024, 1, 15, 12, 0, 0, 0, time.UTC),
				Open:   1,
				High:   2,
				Low:    0.5,
				Close:  1.5,
				Volume: 10,
			},
			{
				Time:   time.Date(2024, 2, 20, 12, 0, 0, 0, time.UTC),
				Open:   2,
				High:   3,
				Low:    1.5,
				Close:  2.5,
				Volume: 20,
			},
		},
	}

	_, err = StoreInDatabase(in, false)
	require.NoError(t, err, "StoreInDatabase must not error for month-based data")

	loaded, err := LoadFromDatabase(testExchanges[0].Name, currency.NewBTCUSDT(), asset.Spot, OneMonth, time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC))
	require.NoError(t, err, "LoadFromDatabase must not error for stored month-based data")
	require.Len(t, loaded.Candles, 2, "LoadFromDatabase must return the stored month-based candles")

	assert.Equal(t, time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), loaded.Candles[0].Time, "First stored candle time should align to the start of January")
	assert.Equal(t, time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC), loaded.Candles[1].Time, "Second stored candle time should align to the start of February")
}

func TestRemoveBuiltLongCandlesMigration(t *testing.T) {
	// No t.Parallel, as the database tests here share database.DB and the settings in testhelpers
	setupTest(t)
	dbConn, err := testhelpers.ConnectToDatabase(&database.Config{Driver: database.DBSQLite3, Database: "./testdb"})
	require.NoError(t, err, "ConnectToDatabase must not error for SQLite")
	t.Cleanup(func() {
		assert.NoError(t, testhelpers.CloseDatabase(dbConn), "CloseDatabase should not error for SQLite")
	})
	require.NoError(t, seedDB(false), "seedDB must not error for SQLite")

	// ConnectToDatabase has already migrated the empty database. Save the candles a version back, so that only up can remove them
	require.NoError(t, goose.Run("down-to", dbConn.SQL, database.DBSQLite3, testhelpers.MigrationDir, "20261228000000"), "down-to must not error")

	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	// Months were 31 days until January 2023
	removed := []Interval{OneMonth, ThreeMonth, SixMonth, NineMonth, OneYear, 31 * OneDay, 93 * OneDay, 186 * OneDay}
	intervals := append([]Interval{OneMin, OneHour, OneDay, OneWeek, FifteenDay, ThreeWeek}, removed...)
	for _, interval := range intervals {
		_, err = StoreInDatabase(&Item{
			Exchange: testExchanges[0].Name,
			Pair:     currency.NewBTCUSDT(),
			Asset:    asset.Spot,
			Interval: interval,
			Candles:  []Candle{{Time: start, Open: 1, High: 1, Low: 1, Close: 1, Volume: 1}},
		}, false)
		require.NoErrorf(t, err, "StoreInDatabase must not error for %s candles", interval)
	}

	require.NoError(t, goose.Run("up", dbConn.SQL, database.DBSQLite3, testhelpers.MigrationDir), "up must not error")
	for _, interval := range intervals {
		t.Run(interval.String(), func(t *testing.T) {
			_, err := LoadFromDatabase(testExchanges[0].Name, currency.NewBTCUSDT(), asset.Spot, interval, start.AddDate(-1, 0, 0), start.AddDate(1, 0, 0))
			if slices.Contains(removed, interval) {
				assert.ErrorIs(t, err, candle.ErrNoCandleDataFound, "the update should remove the candles")
			} else {
				assert.NoError(t, err, "the update should keep the candles")
			}
		})
	}
}

func TestLoadFromDatabase(t *testing.T) {
	setupTest(t)

	for _, tc := range []struct {
		name   string
		config *database.Config
		seedDB func(bool) error
		runner func(t *testing.T)
		closer func(dbConn *database.Instance) error
	}{
		{
			name:   "postgresql",
			config: testhelpers.PostgresTestDatabase,
			seedDB: seedDB,
		},
		{
			name: "SQLite",
			config: &database.Config{
				Driver:   database.DBSQLite3,
				Database: "./testdb",
			},
			seedDB: seedDB,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !testhelpers.CheckValidConfig(&tc.config.ConnectionDetails) {
				t.Skip("database not configured skipping test")
			}

			dbConn, err := testhelpers.ConnectToDatabase(tc.config)
			require.NoError(t, err)

			if tc.seedDB != nil {
				require.NoError(t, tc.seedDB(true))
			}
			start := time.Date(2019, 1, 1, 0, 0, 0, 0, time.UTC)
			end := start.AddDate(1, 0, 0)
			ret, err := LoadFromDatabase(testExchanges[0].Name, currency.NewBTCUSDT(), asset.Spot, OneDay, start, end)
			require.NoError(t, err)
			assert.Equal(t, ret.Exchange, testExchanges[0].Name)

			err = testhelpers.CloseDatabase(dbConn)
			assert.NoError(t, err)
		})
	}

	err := os.RemoveAll(testhelpers.TempDir)
	if err != nil {
		t.Fatalf("Failed to remove temp db file: %v", err)
	}
}

// seedDB seeds test data into the database
// TODO: find a better way to handle this to remove duplication between candle test
func seedDB(includeOHLCVData bool) error {
	err := exchange.InsertMany(testExchanges)
	if err != nil {
		return err
	}

	if includeOHLCVData {
		data, _, err := genOHCLVData()
		if err != nil {
			return err
		}
		_, err = candle.Insert(&data)
		return err
	}
	return nil
}

func genOHCLVData() (out candle.Item, outItem Item, err error) {
	exchangeUUID, err := exchange.UUIDByName(testExchanges[0].Name)
	if err != nil {
		return out, outItem, err
	}

	out.ExchangeID = exchangeUUID.String()
	out.Base = currency.BTC.String()
	out.Quote = currency.USDT.String()
	out.Interval = 86400
	out.Asset = "spot"

	start := time.Date(2019, 1, 1, 0, 0, 0, 0, time.UTC)
	for x := range 365 {
		out.Candles = append(out.Candles, candle.Candle{
			Timestamp: start.Add(time.Hour * 24 * time.Duration(x)),
			Open:      1000,
			High:      1000,
			Low:       1000,
			Close:     1000,
			Volume:    1000,
		})
	}

	outItem.Interval = OneDay
	outItem.Asset = asset.Spot
	outItem.Pair = currency.NewBTCUSDT()
	outItem.Exchange = testExchanges[0].Name

	for x := range 365 {
		outItem.Candles = append(outItem.Candles, Candle{
			Time:   start.Add(time.Hour * 24 * time.Duration(x)),
			Open:   1000,
			High:   1000,
			Low:    1000,
			Close:  1000,
			Volume: 1000,
		})
	}

	return out, outItem, nil
}

func TestVerifyResultsHaveData(t *testing.T) {
	t.Parallel()
	tt1 := time.Now().Round(OneDay.Duration())
	tt2 := tt1.Add(OneDay.Duration())
	tt3 := tt2.Add(OneDay.Duration()) // end date no longer inclusive
	dateRanges, err := CalculateCandleDateRanges(tt1, tt3, OneDay, 0)
	assert.NoError(t, err)

	if dateRanges.HasDataAtDate(tt1) {
		t.Error("unexpected true value")
	}
	err = dateRanges.SetHasDataFromCandles([]Candle{
		{
			Time: tt1,
			Low:  1337,
		},
		{
			Time: tt2,
		},
	})
	assert.NoError(t, err)

	if !dateRanges.HasDataAtDate(tt1) {
		t.Error("expected true")
	}
	err = dateRanges.SetHasDataFromCandles([]Candle{
		{
			Time: tt1,
		},
		{
			Time: tt2,
			Low:  1337,
		},
	})
	assert.NoError(t, err)

	if dateRanges.HasDataAtDate(tt1) {
		t.Error("expected false")
	}
}

func TestDataSummary(t *testing.T) {
	t.Parallel()
	tt1 := time.Now().Add(-time.Hour * 24).Round(OneDay.Duration())
	tt2 := time.Now().Round(OneDay.Duration())
	tt3 := time.Now().Add(time.Hour * 24).Round(OneDay.Duration())
	dateRanges, err := CalculateCandleDateRanges(tt1, tt2, OneDay, 0)
	assert.NoError(t, err)

	result := dateRanges.DataSummary(false)
	if len(result) != 1 {
		t.Errorf("expected %v received %v", 1, len(result))
	}
	dateRanges, err = CalculateCandleDateRanges(tt1, tt3, OneDay, 0)
	assert.NoError(t, err)

	dateRanges.Ranges[0].Intervals[0].HasData = true
	result = dateRanges.DataSummary(true)
	if len(result) != 2 {
		t.Errorf("expected %v received %v", 2, len(result))
	}
	result = dateRanges.DataSummary(false)
	if len(result) != 1 {
		t.Errorf("expected %v received %v", 1, len(result))
	}
}

func TestIntervalsWithoutData(t *testing.T) {
	t.Parallel()
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name        string
		hasData     []bool
		wantMissing uint64
	}{
		{name: "no data", hasData: []bool{false, false, false}, wantMissing: 3},
		{name: "every interval", hasData: []bool{true, true, true}},
		{name: "one interval in a later range", hasData: []bool{true, true, false}, wantMissing: 1},
		{name: "one interval in the first range", hasData: []bool{false, true, true}, wantMissing: 1},
		{name: "one interval between intervals with data", hasData: []bool{true, false, true}, wantMissing: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, err := CalculateCandleDateRanges(start, start.Add(15*time.Minute), FiveMin, 2)
			require.NoError(t, err, "CalculateCandleDateRanges must not error")
			require.Len(t, h.Ranges, 2, "CalculateCandleDateRanges must split the intervals into two ranges")
			var i int
			for x := range h.Ranges {
				for y := range h.Ranges[x].Intervals {
					h.Ranges[x].Intervals[y].HasData = tc.hasData[i]
					i++
				}
			}
			missing, total := h.IntervalsWithoutData()
			assert.Equal(t, tc.wantMissing, missing, "IntervalsWithoutData should count the intervals without data")
			assert.Equal(t, uint64(3), total, "IntervalsWithoutData should count every interval")
		})
	}

	t.Run("no ranges", func(t *testing.T) {
		t.Parallel()
		missing, total := new(IntervalRangeHolder).IntervalsWithoutData()
		assert.Zero(t, missing, "IntervalsWithoutData should count no missing intervals without ranges")
		assert.Zero(t, total, "IntervalsWithoutData should count no intervals without ranges")
	})
}

func TestIntervalTimeEqual(t *testing.T) {
	t.Parallel()
	start := time.Unix(1_700_000_000, 123)
	interval := CreateIntervalTime(start)
	assert.True(t, interval.Equal(start.UTC()), "the same instant should match across time zones")
	assert.False(t, interval.Equal(start.Add(time.Nanosecond)), "instants one nanosecond apart should differ")
}

func TestHasDataAtDate(t *testing.T) {
	t.Parallel()
	tt1 := time.Now().Round(OneDay.Duration())
	tt2 := tt1.Add(OneDay.Duration())
	tt3 := tt2.Add(OneDay.Duration()) // end date no longer inclusive
	dateRanges, err := CalculateCandleDateRanges(tt1, tt3, OneDay, 0)
	assert.NoError(t, err)

	if dateRanges.HasDataAtDate(tt2) {
		t.Error("unexpected true value")
	}

	err = dateRanges.SetHasDataFromCandles([]Candle{
		{
			Time:  tt1,
			Close: 1337,
		},
		{
			Time:  tt2,
			Close: 1337,
		},
	})
	assert.NoError(t, err)

	if !dateRanges.HasDataAtDate(tt2) {
		t.Error("unexpected false value")
	}

	if dateRanges.HasDataAtDate(tt2.Add(time.Hour * 24)) {
		t.Error("should not have data")
	}

	start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		start    time.Time
		interval Interval
		slots    int
		limit    uint64
		withData []int
	}{
		{name: "sub-second interval", start: start, interval: HundredMilliseconds, slots: 20, withData: []int{3, 19}},
		{name: "partial final second", start: start, interval: HundredMilliseconds, slots: 15, withData: []int{2, 12}},
		{name: "start and end within one second", start: start.Add(300 * time.Millisecond), interval: HundredMilliseconds, slots: 4, withData: []int{0, 2}},
		{name: "ranges split within a second", start: start, interval: HundredMilliseconds, slots: 20, limit: 7, withData: []int{3, 6, 7, 19}},
		{name: "data on one side of each split", start: start, interval: HundredMilliseconds, slots: 20, limit: 7, withData: []int{6, 14}},
		{name: "interval of a second and a half", start: start, interval: Interval(1500 * time.Millisecond), slots: 4, withData: []int{1, 2}},
		{name: "whole-second interval", start: start, interval: OneMin, slots: 5, limit: 2, withData: []int{1, 4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			end := tc.start.Add(tc.interval.Duration() * time.Duration(tc.slots))
			ranges, err := CalculateCandleDateRanges(tc.start, end, tc.interval, tc.limit)
			require.NoError(t, err, "CalculateCandleDateRanges must not error")
			candles := make([]Candle, tc.slots)
			for i := range candles {
				candles[i].Time = tc.start.Add(tc.interval.Duration() * time.Duration(i))
				if slices.Contains(tc.withData, i) {
					candles[i].Close = 1337
				}
			}
			require.NoError(t, ranges.SetHasDataFromCandles(candles), "SetHasDataFromCandles must not error")

			for i := range candles {
				opens := candles[i].Time
				expected := slices.Contains(tc.withData, i)
				assert.Equalf(t, expected, ranges.HasDataAtDate(opens), "HasDataAtDate should be correct at the start of slot %d", i)
				assert.Equalf(t, expected, ranges.HasDataAtDate(opens.Add(tc.interval.Duration()-1)), "HasDataAtDate should be correct at the last nanosecond of slot %d", i)
				assert.Equalf(t, expected, ranges.HasDataAtDate(opens.In(time.FixedZone("", 34200))), "HasDataAtDate should be correct in another time zone for slot %d", i)
			}
			assert.False(t, ranges.HasDataAtDate(tc.start.Add(-1)), "HasDataAtDate should be false before the start")
			assert.False(t, ranges.HasDataAtDate(end), "HasDataAtDate should be false at the end")
			assert.False(t, ranges.HasDataAtDate(end.Add(1)), "HasDataAtDate should be false after the end")
		})
	}

	t.Run("range ending after 2262", func(t *testing.T) {
		t.Parallel()
		ranges, err := CalculateCandleDateRanges(start, time.Date(2300, 1, 1, 0, 0, 0, 0, time.UTC), OneYear, 0)
		require.NoError(t, err, "CalculateCandleDateRanges must not error")
		require.NoError(t, ranges.SetHasDataFromCandles([]Candle{{Time: start, Close: 1337}}), "SetHasDataFromCandles must not error")
		assert.True(t, ranges.HasDataAtDate(start), "HasDataAtDate should find data when Unix nanoseconds cannot hold the range's end")
	})
}

func TestIntervalsPerYear(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		interval Interval
		want     float64
	}{
		{interval: 0, want: 0},
		{interval: OneYear, want: 1},
		{interval: OneDay, want: 365},
		{interval: OneHour, want: 8760},
		{interval: TwoHour, want: 4380},
		{interval: TwoHour + FifteenSecond, want: 4370.893970893971},
		{interval: HundredMilliseconds, want: 315360000},
		{interval: OneMonth, want: 12},
		{interval: ThreeMonth, want: 4},
		{interval: SixMonth, want: 2},
		{interval: NineMonth, want: 4.0 / 3},
	} {
		t.Run(tc.interval.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, tc.interval.IntervalsPerYear(), "IntervalsPerYear should return how many fit in a year")
		})
	}
}

func TestConvertToNewInterval(t *testing.T) {
	t.Parallel()
	_, err := (*Item)(nil).ConvertToNewInterval(OneMin)
	assert.ErrorIs(t, err, errNilKline)

	_, err = (&Item{}).ConvertToNewInterval(OneMin)
	assert.ErrorIs(t, err, ErrInvalidInterval)

	now := time.Now().UTC()
	old := &Item{
		Exchange: "lol",
		Pair:     currency.NewBTCUSDT(),
		Asset:    asset.Spot,
		Interval: OneDay,
		Candles: []Candle{
			{
				Time:   now,
				Open:   1337,
				High:   1339,
				Low:    1336,
				Close:  1338,
				Volume: 1337,
			},
			{
				Time:   now.AddDate(0, 0, 1),
				Open:   1338,
				High:   2000,
				Low:    1332,
				Close:  1696,
				Volume: 6420,
			},
			{
				Time:   now.AddDate(0, 0, 2),
				Open:   1696,
				High:   1998,
				Low:    1337,
				Close:  6969,
				Volume: 2520,
			},
		},
	}

	_, err = old.ConvertToNewInterval(0)
	assert.ErrorIs(t, err, ErrInvalidInterval)

	_, err = old.ConvertToNewInterval(OneMin)
	assert.ErrorIs(t, err, ErrCanOnlyUpscaleCandles)

	old.Interval = ThreeDay
	_, err = old.ConvertToNewInterval(OneWeek)
	assert.ErrorIs(t, err, ErrWholeNumberScaling)

	old.Interval = OneDay
	newInterval := ThreeDay
	newCandle, err := old.ConvertToNewInterval(newInterval)
	require.NoError(t, err)

	if len(newCandle.Candles) != 1 {
		t.Error("expected one candle")
	}
	if newCandle.Candles[0].Open != 1337 &&
		newCandle.Candles[0].High != 2000 &&
		newCandle.Candles[0].Low != 1332 &&
		newCandle.Candles[0].Close != 6969 &&
		newCandle.Candles[0].Volume != (2520+6420+1337) {
		t.Error("unexpected updoot")
	}

	old.Candles = append(old.Candles, Candle{
		Time:   now.AddDate(0, 0, 3),
		Open:   6969,
		High:   1998,
		Low:    2342,
		Close:  7777,
		Volume: 111,
	})
	newCandle, err = old.ConvertToNewInterval(newInterval)
	assert.NoError(t, err)

	if len(newCandle.Candles) != 1 {
		t.Error("expected one candle")
	}

	_, err = old.ConvertToNewInterval(OneMonth)
	assert.ErrorIs(t, err, ErrInsufficientCandleData)

	tn := now.Truncate(OneDay.Duration())

	// Test incorrectly padded candles
	old.Candles = []Candle{
		{
			Time:   tn,
			Open:   1337,
			High:   1339,
			Low:    1336,
			Close:  1338,
			Volume: 1337,
		},
		{
			Time:   tn.AddDate(0, 0, 1),
			Open:   1338,
			High:   2000,
			Low:    1332,
			Close:  1696,
			Volume: 6420,
		},
		{
			Time:   tn.AddDate(0, 0, 2),
			Open:   1696,
			High:   1998,
			Low:    1337,
			Close:  6969,
			Volume: 2520,
		},
		// empty candle should be here <---
		// aaaand empty candle should be here <---
		{
			Time:   tn.AddDate(0, 0, 5),
			Open:   6969,
			High:   8888,
			Low:    1111,
			Close:  5555,
			Volume: 2520,
		},
		{
			Time: tn.AddDate(0, 0, 6),
			// Empty end padding
		},
		{
			Time: tn.AddDate(0, 0, 7),
			// Empty end padding
		},
		{
			Time: tn.AddDate(0, 0, 8),
			// Empty end padding
		},
	}

	_, err = old.ConvertToNewInterval(newInterval)
	assert.ErrorIs(t, err, errCandleDataNotPadded)

	err = old.addPadding(tn, tn.AddDate(0, 0, 9), false)
	require.NoError(t, err)

	newCandle, err = old.ConvertToNewInterval(newInterval)
	require.NoError(t, err)

	if len(newCandle.Candles) != 3 {
		t.Errorf("received '%v' expected '%v'", len(newCandle.Candles), 3)
	}

	makeDaily := func(start time.Time, days int, fn func(day int, ts time.Time) Candle) *Item {
		candles := make([]Candle, days)
		for i := range days {
			ts := start.AddDate(0, 0, i)
			candles[i] = fn(i, ts)
			candles[i].Time = ts
		}
		return &Item{
			Exchange: "test",
			Pair:     currency.NewBTCUSDT(),
			Asset:    asset.Spot,
			Interval: OneDay,
			Candles:  candles,
		}
	}

	t.Run("flat zero-volume candles dated at period start", func(t *testing.T) {
		t.Parallel()
		start := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
		src := makeDaily(start, 14, func(day int, _ time.Time) Candle {
			switch day {
			case 5: // Tue Nov 10
				return Candle{Open: 100, High: 110, Low: 95, Close: 105, Volume: 10}
			case 6: // Wed Nov 11
				return Candle{Open: 105, High: 112, Low: 102, Close: 108, Volume: 12}
			default:
				return Candle{Open: 99, High: 99, Low: 99, Close: 99, Volume: 0}
			}
		})
		got, err := src.ConvertToNewInterval(OneWeek)
		require.NoError(t, err)
		require.Len(t, got.Candles, 2)
		assert.Equal(t, start, got.Candles[0].Time)
		assert.InDelta(t, 100, got.Candles[0].Open, 1e-9)
		assert.InDelta(t, 112, got.Candles[0].High, 1e-9)
		assert.InDelta(t, 95, got.Candles[0].Low, 1e-9)
		assert.InDelta(t, 108, got.Candles[0].Close, 1e-9)
		assert.InDelta(t, 22, got.Candles[0].Volume, 1e-9)

		assert.Equal(t, start.AddDate(0, 0, 7), got.Candles[1].Time)
		assert.InDelta(t, 99, got.Candles[1].Open, 1e-9)
		assert.InDelta(t, 0, got.Candles[1].Volume, 1e-9)
	})

	t.Run("flat zero-volume candles carrying a price outside the traded range", func(t *testing.T) {
		t.Parallel()
		start := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
		src := makeDaily(start, 21, func(day int, _ time.Time) Candle {
			switch day {
			case 2:
				return Candle{Open: 100, High: 110, Low: 95, Close: 105, Volume: 10}
			case 4:
				return Candle{Open: 105, High: 112, Low: 102, Close: 108, Volume: 12}
			case 10:
				return Candle{Open: 115, High: 118, Low: 113, Close: 116, Volume: 5}
			case 14, 15:
				return Candle{}
			}
			// Untraded days carry the last close: 120 from the week before, then each traded day's
			price := 120.0
			switch {
			case day > 10:
				price = 116
			case day > 4:
				price = 108
			case day > 2:
				price = 105
			}
			return Candle{Open: price, High: price, Low: price, Close: price}
		})
		got, err := src.ConvertToNewInterval(OneWeek)
		require.NoError(t, err, "ConvertToNewInterval must not error")
		assert.Equal(t, []Candle{
			{Time: start, Open: 100, High: 112, Low: 95, Close: 108, Volume: 22},
			{Time: start.AddDate(0, 0, 7), Open: 115, High: 118, Low: 113, Close: 116, Volume: 5},
			{Time: start.AddDate(0, 0, 14), Open: 116, High: 116, Low: 116, Close: 116},
		}, got.Candles, "ConvertToNewInterval should build each week from its traded days, or from its untraded ones without padding")
	})

	t.Run("zero-volume candles at moving prices", func(t *testing.T) {
		t.Parallel()
		start := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
		src := makeDaily(start, 7, func(day int, _ time.Time) Candle {
			return Candle{Open: float64(10 + day), High: float64(12 + day), Low: float64(9 + day), Close: float64(11 + day)}
		})
		got, err := src.ConvertToNewInterval(OneWeek)
		require.NoError(t, err, "ConvertToNewInterval must not error")
		assert.Equal(t, []Candle{{Time: start, Open: 10, High: 18, Low: 9, Close: 17}}, got.Candles, "ConvertToNewInterval should build a week without trades from all of its candles")
	})

	t.Run("leading zero padding keeps period start date", func(t *testing.T) {
		t.Parallel()
		start := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
		src := makeDaily(start, 14, func(day int, _ time.Time) Candle {
			if day == 0 || day == 1 || day == 7 {
				return Candle{}
			}
			return Candle{Open: float64(100 + day), High: float64(110 + day), Low: float64(90 + day), Close: float64(105 + day), Volume: 5}
		})
		got, err := src.ConvertToNewInterval(OneWeek)
		require.NoError(t, err)
		require.Len(t, got.Candles, 2)
		assert.Equal(t, start, got.Candles[0].Time)
		assert.InDelta(t, 102, got.Candles[0].Open, 1e-9)
		assert.Equal(t, start.AddDate(0, 0, 7), got.Candles[1].Time)
		assert.InDelta(t, 108, got.Candles[1].Open, 1e-9)
	})

	t.Run("all-padding period keeps period start date", func(t *testing.T) {
		t.Parallel()
		start := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
		src := makeDaily(start, 7, func(_ int, _ time.Time) Candle { return Candle{} })
		got, err := src.ConvertToNewInterval(OneWeek)
		require.NoError(t, err)
		require.Len(t, got.Candles, 1)
		assert.Equal(t, start, got.Candles[0].Time)
		assert.False(t, got.Candles[0].Time.IsZero())
	})

	t.Run("sources straddling calendar months", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			source, target Interval
		}{
			{source: ThreeDay, target: OneMonth},
			{source: FifteenDay, target: ThreeMonth},
		} {
			t.Run(tc.source.Word()+" into "+tc.target.Word(), func(t *testing.T) {
				t.Parallel()
				src := &Item{Exchange: "test", Pair: currency.NewBTCUSDT(), Asset: asset.Spot, Interval: tc.source}
				for ts := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC); ts.Before(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)); ts = ts.Add(tc.source.Duration()) {
					src.Candles = append(src.Candles, Candle{Time: ts, Open: 1, High: 2, Low: 1, Close: 1, Volume: 1})
				}
				_, err := src.ConvertToNewInterval(tc.target)
				assert.ErrorIs(t, err, ErrWholeNumberScaling, "ConvertToNewInterval should refuse candles that straddle calendar months")
			})
		}
	})

	t.Run("negative and zero prices", func(t *testing.T) {
		t.Parallel()
		start := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
		neg := makeDaily(start, 2, func(day int, _ time.Time) Candle {
			if day == 0 {
				return Candle{Open: -5, High: -3, Low: -6, Close: -4, Volume: 10}
			}
			return Candle{Open: -4, High: -3.5, Low: -5.5, Close: -4.5, Volume: 15}
		})
		gotNeg, err := neg.ConvertToNewInterval(TwoDay)
		require.NoError(t, err)
		require.Len(t, gotNeg.Candles, 1)
		assert.InDelta(t, -3, gotNeg.Candles[0].High, 1e-9)
		assert.InDelta(t, -6, gotNeg.Candles[0].Low, 1e-9)

		zeroHigh := makeDaily(start, 2, func(day int, _ time.Time) Candle {
			if day == 0 {
				return Candle{Open: 1, High: 2, Low: 0.5, Close: 1.5, Volume: 10}
			}
			return Candle{Open: -1, High: 0, Low: -2, Close: -0.5, Volume: 20}
		})
		gotZero, err := zeroHigh.ConvertToNewInterval(TwoDay)
		require.NoError(t, err)
		require.Len(t, gotZero.Candles, 1)
		assert.InDelta(t, -0.5, gotZero.Candles[0].Close, 1e-9)
		assert.InDelta(t, 30, gotZero.Candles[0].Volume, 1e-9)
	})

	t.Run("traded candles touching zero", func(t *testing.T) {
		t.Parallel()
		start := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
		src := makeDaily(start, 7, func(day int, _ time.Time) Candle {
			switch day {
			case 0:
				return Candle{Open: 0, High: 2, Low: 0, Close: 1, Volume: 3}
			case 1:
				return Candle{Open: 1, High: 3, Low: 0.5, Close: 2, Volume: 4}
			case 2:
				return Candle{Open: 0, High: 0, Low: 0, Close: 0, Volume: 5}
			case 3:
				return Candle{Open: 0.5, High: 1, Low: 0.25, Close: 0, Volume: 6}
			}
			return Candle{}
		})
		got, err := src.ConvertToNewInterval(OneWeek)
		require.NoError(t, err, "ConvertToNewInterval must not error")
		assert.Equal(t, []Candle{{Time: start, Open: 0, High: 3, Low: 0, Close: 0, Volume: 18}}, got.Candles, "ConvertToNewInterval should keep every traded candle, whichever of its prices are zero")
	})

	t.Run("padding after the last trade and through a whole period", func(t *testing.T) {
		t.Parallel()
		start := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
		src := makeDaily(start, 21, func(day int, _ time.Time) Candle {
			switch day {
			case 0:
				return Candle{Open: 10, High: 12, Low: 9, Close: 11, Volume: 1}
			case 1:
				return Candle{Open: 11, High: 13, Low: 10, Close: 12, Volume: 2}
			case 16:
				return Candle{Open: 12, High: 14, Low: 11, Close: 13, Volume: 3}
			}
			return Candle{}
		})
		got, err := src.ConvertToNewInterval(OneWeek)
		require.NoError(t, err, "ConvertToNewInterval must not error")
		assert.Equal(t, []Candle{
			{Time: start, Open: 10, High: 13, Low: 9, Close: 12, Volume: 3},
			{Time: start.AddDate(0, 0, 7)},
			{Time: start.AddDate(0, 0, 14), Open: 12, High: 14, Low: 11, Close: 13, Volume: 3},
		}, got.Candles, "ConvertToNewInterval should close each period on its last real candle and leave a period of padding without prices")
	})

	t.Run("untraded week at a negative price", func(t *testing.T) {
		t.Parallel()
		start := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
		src := makeDaily(start, 7, func(int, time.Time) Candle {
			return Candle{Open: -5, High: -5, Low: -5, Close: -5}
		})
		got, err := src.ConvertToNewInterval(OneWeek)
		require.NoError(t, err, "ConvertToNewInterval must not error")
		assert.Equal(t, []Candle{{Time: start, Open: -5, High: -5, Low: -5, Close: -5}}, got.Candles, "ConvertToNewInterval should keep an untraded period's negative price")
	})

	sydney, err := time.LoadLocation("Australia/Sydney")
	require.NoError(t, err, "LoadLocation must not error")
	minute := func(m int) time.Time { return time.Date(2025, 1, 1, 0, m, 0, 0, time.UTC) }
	month := func(m time.Month) time.Time { return time.Date(2025, m, 1, 0, 0, 0, 0, time.UTC) }
	// Gate's candles decode in the local zone beside padding in UTC, and Sydney's clocks went back an hour on 6 April 2025
	inSydney := func(first time.Time, step Interval, count int) []time.Time {
		opens := make([]time.Time, count)
		for i := range opens {
			opens[i] = first.Add(time.Duration(i) * step.Duration()).In(sydney)
		}
		return opens
	}
	days := inSydney(time.Date(2025, time.April, 1, 0, 0, 0, 0, time.UTC), OneDay, 30)
	days[9] = days[9].UTC()
	for _, tc := range []struct {
		name           string
		source, target Interval
		opens          []time.Time
		want           error
	}{
		{name: "duplicate masking a missing minute", source: OneMin, target: FiveMin, opens: []time.Time{minute(0), minute(1), minute(1), minute(3), minute(4)}, want: errCandleDataNotPadded},
		{name: "minutes out of order", source: OneMin, target: FiveMin, opens: []time.Time{minute(0), minute(2), minute(1), minute(3), minute(4)}, want: errCandleDataNotPadded},
		{name: "months with the last repeated", source: OneMonth, target: ThreeMonth, opens: []time.Time{month(time.January), month(time.February), month(time.March), month(time.March)}, want: errCandleDataNotPadded},
		{name: "hours across a clock change", source: OneHour, target: FourHour, opens: inSydney(time.Date(2025, time.April, 5, 12, 0, 0, 0, time.UTC), OneHour, 8)},
		{name: "days with a padded day across a clock change", source: OneDay, target: OneMonth, opens: days},
		{name: "weeks across a clock change", source: OneWeek, target: 2 * OneWeek, opens: inSydney(time.Date(2025, time.March, 31, 0, 0, 0, 0, time.UTC), OneWeek, 2)},
		{name: "quarters across a clock change", source: ThreeMonth, target: OneYear, opens: []time.Time{month(time.January).In(sydney), month(time.April).In(sydney), month(time.July).In(sydney), month(time.October).In(sydney)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src := Item{Interval: tc.source}
			for _, open := range tc.opens {
				src.Candles = append(src.Candles, Candle{Time: open})
			}
			_, err := src.ConvertToNewInterval(tc.target)
			assert.ErrorIs(t, err, tc.want, "ConvertToNewInterval should return the expected error")
		})
	}

	t.Run("item without candles", func(t *testing.T) {
		t.Parallel()
		src := &Item{Exchange: "test", Pair: currency.NewBTCUSDT(), Asset: asset.Spot, Interval: OneDay}
		_, err := src.ConvertToNewInterval(OneWeek)
		assert.ErrorIs(t, err, ErrInsufficientCandleData, "ConvertToNewInterval should reject an item with no candles")
	})

	t.Run("calendar periods from shorter candles", func(t *testing.T) {
		t.Parallel()
		tenHours := time.FixedZone("UTC+10", 10*60*60)
		for _, tc := range []struct {
			name     string
			interval Interval
			source   Interval
			from, to time.Time
			location *time.Location
			padding  []time.Time
			want     []Candle
		}{
			{
				name: "daily candles into quarters", interval: ThreeMonth, source: OneDay,
				from: time.Date(2025, 4, 1, 0, 0, 0, 0, time.UTC), to: time.Date(2025, 10, 1, 0, 0, 0, 0, time.UTC),
				want: []Candle{
					{Time: time.Date(2025, 4, 1, 0, 0, 0, 0, time.UTC), Open: 1, High: 92, Low: 1, Close: 91, Volume: 91},
					{Time: time.Date(2025, 7, 1, 0, 0, 0, 0, time.UTC), Open: 92, High: 184, Low: 92, Close: 183, Volume: 92},
				},
			},
			{
				name: "hourly candles into months, an hour short of the second", interval: OneMonth, source: OneHour,
				from: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), to: time.Date(2026, 11, 30, 23, 0, 0, 0, time.UTC),
				want: []Candle{
					{Time: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), Open: 1, High: 745, Low: 1, Close: 744, Volume: 744},
				},
			},
			{
				name: "February alone from mid-January to a day short of April", interval: OneMonth, source: OneDay,
				from: time.Date(2024, 1, 16, 0, 0, 0, 0, time.UTC), to: time.Date(2024, 3, 31, 0, 0, 0, 0, time.UTC),
				padding: []time.Time{time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC)},
				want: []Candle{
					{Time: time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC), Open: 18, High: 46, Low: 18, Close: 45, Volume: 28},
				},
			},
			{
				name: "daily candles in another time zone", interval: OneMonth, source: OneDay,
				from: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), to: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
				location: tenHours,
				want: []Candle{
					{Time: time.Date(2026, 10, 1, 10, 0, 0, 0, tenHours), Open: 1, High: 32, Low: 1, Close: 31, Volume: 31},
					{Time: time.Date(2026, 11, 1, 10, 0, 0, 0, tenHours), Open: 32, High: 62, Low: 32, Close: 61, Volume: 30},
				},
			},
			{
				name: "two years of daily candles", interval: OneYear, source: OneDay,
				from: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), to: time.Date(2029, 1, 1, 0, 0, 0, 0, time.UTC),
				want: []Candle{
					{Time: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), Open: 1, High: 366, Low: 1, Close: 365, Volume: 365},
					{Time: time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC), Open: 366, High: 732, Low: 366, Close: 731, Volume: 366},
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				src := &Item{Exchange: "test", Pair: currency.NewBTCUSDT(), Asset: asset.Spot, Interval: tc.source}
				for ts := tc.from; ts.Before(tc.to); ts = ts.Add(tc.source.Duration()) {
					c := Candle{Time: ts}
					if tc.location != nil {
						c.Time = ts.In(tc.location)
					}
					if !slices.Contains(tc.padding, ts) {
						v := float64(len(src.Candles) + 1)
						c.Open, c.High, c.Low, c.Close, c.Volume = v, v+1, v, v, 1
					}
					src.Candles = append(src.Candles, c)
				}
				got, err := src.ConvertToNewInterval(tc.interval)
				require.NoError(t, err, "ConvertToNewInterval must not error")
				assert.Equal(t, tc.want, got.Candles, "ConvertToNewInterval should build each whole calendar period from its own candles")
			})
		}
	})

	t.Run("calendar months and leap year", func(t *testing.T) {
		t.Parallel()

		octNov := makeDaily(time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), 61, func(day int, _ time.Time) Candle {
			return Candle{Open: float64(day + 1), High: float64(day + 2), Low: float64(day + 1), Close: float64(day + 1), Volume: 1}
		})
		gotOctNov, err := octNov.ConvertToNewInterval(OneMonth)
		require.NoError(t, err)
		require.Len(t, gotOctNov.Candles, 2)
		assert.Equal(t, time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), gotOctNov.Candles[0].Time)
		assert.InDelta(t, 31, gotOctNov.Candles[0].Close, 1e-9)
		assert.InDelta(t, 31, gotOctNov.Candles[0].Volume, 1e-9)
		assert.Equal(t, time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), gotOctNov.Candles[1].Time)
		assert.InDelta(t, 61, gotOctNov.Candles[1].Close, 1e-9)
		assert.InDelta(t, 30, gotOctNov.Candles[1].Volume, 1e-9)

		feb := makeDaily(time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC), 28, func(day int, _ time.Time) Candle {
			return Candle{Open: 10, High: 12, Low: 9, Close: float64(day + 1), Volume: 2}
		})
		gotFeb, err := feb.ConvertToNewInterval(OneMonth)
		require.NoError(t, err)
		require.Len(t, gotFeb.Candles, 1)
		assert.Equal(t, time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC), gotFeb.Candles[0].Time)
		assert.InDelta(t, 56, gotFeb.Candles[0].Volume, 1e-9)

		febMar := makeDaily(time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC), 59, func(day int, _ time.Time) Candle {
			return Candle{Open: float64(day + 1), High: float64(day + 1), Low: float64(day + 1), Close: float64(day + 1), Volume: 1}
		})
		gotFebMar, err := febMar.ConvertToNewInterval(OneMonth)
		require.NoError(t, err)
		require.Len(t, gotFebMar.Candles, 2)
		assert.Equal(t, time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC), gotFebMar.Candles[0].Time)
		assert.Equal(t, time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC), gotFebMar.Candles[1].Time)
		assert.InDelta(t, 31, gotFebMar.Candles[1].Volume, 1e-9)

		leap := makeDaily(time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC), 366, func(day int, _ time.Time) Candle {
			return Candle{Open: 1, High: 2, Low: 1, Close: float64(day + 1), Volume: 1}
		})
		gotLeap, err := leap.ConvertToNewInterval(OneYear)
		require.NoError(t, err)
		require.Len(t, gotLeap.Candles, 1)
		assert.Equal(t, time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC), gotLeap.Candles[0].Time)
		assert.InDelta(t, 366, gotLeap.Candles[0].Close, 1e-9)
		assert.InDelta(t, 366, gotLeap.Candles[0].Volume, 1e-9)
	})

	t.Run("calendar candles into longer calendar periods", func(t *testing.T) {
		t.Parallel()
		minusFive := time.FixedZone("UTC-5", -5*60*60)
		quarters := []Candle{
			{Time: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), Open: 1, High: 4, Low: 0, Close: 3.5, Volume: 6},
			{Time: time.Date(2025, 4, 1, 0, 0, 0, 0, time.UTC), Open: 4, High: 7, Low: 3, Close: 6.5, Volume: 15},
			{Time: time.Date(2025, 7, 1, 0, 0, 0, 0, time.UTC), Open: 7, High: 10, Low: 6, Close: 9.5, Volume: 24},
			{Time: time.Date(2025, 10, 1, 0, 0, 0, 0, time.UTC), Open: 10, High: 13, Low: 9, Close: 12.5, Volume: 33},
		}
		quartersFiveHoursBehind := make([]Candle, len(quarters))
		for i := range quarters {
			quartersFiveHoursBehind[i] = quarters[i]
			quartersFiveHoursBehind[i].Time = quarters[i].Time.In(minusFive)
		}
		for _, tc := range []struct {
			name     string
			source   Interval
			count    int
			location *time.Location
			interval Interval
			want     []Candle
		}{
			{name: "monthly into years", source: OneMonth, count: 12, interval: OneYear, want: []Candle{
				{Time: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), Open: 1, High: 13, Low: 0, Close: 12.5, Volume: 78},
			}},
			{name: "quarterly into years", source: ThreeMonth, count: 4, interval: OneYear, want: []Candle{
				{Time: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), Open: 1, High: 5, Low: 0, Close: 4.5, Volume: 10},
			}},
			{name: "half-yearly into years", source: SixMonth, count: 2, interval: OneYear, want: []Candle{
				{Time: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), Open: 1, High: 3, Low: 0, Close: 2.5, Volume: 3},
			}},
			{name: "monthly for one quarter", source: OneMonth, count: 3, interval: ThreeMonth, want: quarters[:1]},
			{name: "monthly to a February into years", source: OneMonth, count: 14, interval: OneYear, want: []Candle{
				{Time: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), Open: 1, High: 13, Low: 0, Close: 12.5, Volume: 78},
			}},
			{name: "six years of monthly candles into years", source: OneMonth, count: 72, interval: OneYear, want: []Candle{
				{Time: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), Open: 1, High: 13, Low: 0, Close: 12.5, Volume: 78},
				{Time: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Open: 13, High: 25, Low: 12, Close: 24.5, Volume: 222},
				{Time: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), Open: 25, High: 37, Low: 24, Close: 36.5, Volume: 366},
				{Time: time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC), Open: 37, High: 49, Low: 36, Close: 48.5, Volume: 510},
				{Time: time.Date(2029, 1, 1, 0, 0, 0, 0, time.UTC), Open: 49, High: 61, Low: 48, Close: 60.5, Volume: 654},
				{Time: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC), Open: 61, High: 73, Low: 60, Close: 72.5, Volume: 798},
			}},
			{name: "monthly into quarters", source: OneMonth, count: 12, interval: ThreeMonth, want: quarters},
			{name: "monthly into quarters without the incomplete last", source: OneMonth, count: 11, interval: ThreeMonth, want: quarters[:3]},
			{name: "monthly into half years", source: OneMonth, count: 12, interval: SixMonth, want: []Candle{
				{Time: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), Open: 1, High: 7, Low: 0, Close: 6.5, Volume: 21},
				{Time: time.Date(2025, 7, 1, 0, 0, 0, 0, time.UTC), Open: 7, High: 13, Low: 6, Close: 12.5, Volume: 57},
			}},
			{name: "monthly five hours behind UTC into quarters", source: OneMonth, count: 12, location: minusFive, interval: ThreeMonth, want: quartersFiveHoursBehind},
			{name: "quarterly into half years without the incomplete last", source: ThreeMonth, count: 3, interval: SixMonth, want: []Candle{
				{Time: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), Open: 1, High: 3, Low: 0, Close: 2.5, Volume: 3},
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				src := &Item{Exchange: "test", Pair: currency.NewBTCUSDT(), Asset: asset.Spot, Interval: tc.source}
				for i := range tc.count {
					v := float64(i + 1)
					open := time.Date(2025, time.Month(1+i*calendarIntervalMonths(tc.source)), 1, 0, 0, 0, 0, time.UTC)
					if tc.location != nil {
						open = open.In(tc.location)
					}
					src.Candles = append(src.Candles, Candle{Time: open, Open: v, High: v + 1, Low: v - 1, Close: v + 0.5, Volume: v})
				}
				got, err := src.ConvertToNewInterval(tc.interval)
				require.NoError(t, err, "ConvertToNewInterval must not error")
				assert.Equal(t, tc.want, got.Candles, "ConvertToNewInterval should build each whole period from its calendar candles")
			})
		}
	})
}

func TestCanTileInterval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		source, target Interval
		want           bool
	}{
		{name: "zero into fixed", source: 0, target: OneHour, want: false},
		{name: "raw into fixed", source: Raw, target: OneHour, want: false},
		{name: "fixed into fixed divisor", source: OneMin, target: FiveMin, want: true},
		{name: "fixed into fixed non-divisor", source: ThreeMin, target: FiveMin, want: false},
		{name: "fixed into custom two-minute span", source: OneMin, target: 2 * OneMin, want: true},
		{name: "fixed into custom two-month span", source: OneDay, target: 2 * OneMonth, want: true},
		{name: "month into custom two-month span", source: OneMonth, target: 2 * OneMonth, want: false},
		{name: "half year into custom twelve-month span", source: SixMonth, target: 2 * SixMonth, want: false},
		{name: "year into custom two-year span", source: OneYear, target: 2 * OneYear, want: false},
		{name: "quarter into custom twelve-month span", source: ThreeMonth, target: 4 * ThreeMonth, want: false},
		{name: "nine months into custom eighteen-month span", source: NineMonth, target: 2 * NineMonth, want: false},
		{name: "custom two-month span into custom four-month span", source: 2 * OneMonth, target: 4 * OneMonth, want: true},
		{name: "calendar quarter into calendar nine months", source: ThreeMonth, target: NineMonth, want: true},
		{name: "three days into calendar month", source: ThreeDay, target: OneMonth, want: false},
		{name: "calendar month into calendar year", source: OneMonth, target: OneYear, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, tc.source.CanTileInterval(tc.target), "CanTileInterval should report whether source candles tile target")
		})
	}
}

func TestCanTileCalendarInterval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		source, target Interval
		want           bool
	}{
		{source: Raw, target: OneMonth, want: false},
		{source: 0, target: OneMonth, want: false},
		{source: OneHour, target: OneMonth, want: true},
		{source: SevenHour, target: OneMonth, want: false},
		{source: OneDay, target: OneYear, want: true},
		{source: TwoDay, target: OneMonth, want: false},
		{source: ThreeDay, target: OneMonth, want: false},
		{source: FiveDay, target: OneYear, want: false},
		{source: FifteenDay, target: ThreeMonth, want: false},
		{source: OneMonth, target: ThreeMonth, want: true},
		{source: ThreeMonth, target: NineMonth, want: true},
		{source: ThreeMonth, target: OneYear, want: true},
		{source: ThreeMonth, target: OneMonth, want: false},
		{source: SixMonth, target: NineMonth, want: false},
	} {
		t.Run(tc.source.Word()+" into "+tc.target.Word(), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, tc.source.CanTileCalendarInterval(tc.target), "CanTileCalendarInterval should report whether the source fits whole in each period")
		})
	}
}

func TestMergePeriodCandles(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		group []Candle
		want  Candle
	}{
		{
			name: "highest high and lowest low on later candles",
			group: []Candle{
				{Open: 10, High: 12, Low: 9, Close: 11, Volume: 1},
				{Open: 11, High: 15, Low: 10, Close: 14, Volume: 2},
				{Open: 14, High: 14, Low: 7, Close: 8, Volume: 3},
			},
			want: Candle{Time: start, Open: 10, High: 15, Low: 7, Close: 8, Volume: 6},
		},
		{
			name: "one candle setting a new high and a zero low",
			group: []Candle{
				{Open: 10, High: 12, Low: 9, Close: 11, Volume: 1},
				{Open: 11, High: 15, Low: 0, Close: 5, Volume: 2},
			},
			want: Candle{Time: start, Open: 10, High: 15, Low: 0, Close: 5, Volume: 3},
		},
		{
			name: "low falling without trades",
			group: []Candle{
				{Open: 10, High: 12, Low: 9, Close: 11},
				{Open: 11, High: 11, Low: 6, Close: 7},
			},
			want: Candle{Time: start, Open: 10, High: 12, Low: 6, Close: 7},
		},
		{
			name: "moving untraded candle before a fractional trade",
			group: []Candle{
				{Open: 10, High: 20, Low: 5, Close: 15},
				{Open: 12, High: 14, Low: 11, Close: 13, Volume: 0.25},
			},
			want: Candle{Time: start, Open: 12, High: 14, Low: 11, Close: 13, Volume: 0.25},
		},
		{
			name: "quote volume summed beside the volume",
			group: []Candle{
				{},
				{Open: 10, High: 12, Low: 9, Close: 11, Volume: 1, QuoteVolume: 10.5},
				{Open: 11, High: 15, Low: 10, Close: 14, Volume: 2, QuoteVolume: 25},
			},
			want: Candle{Time: start, Open: 10, High: 15, Low: 9, Close: 14, Volume: 3, QuoteVolume: 35.5},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, mergePeriodCandles(start, tc.group), "mergePeriodCandles should combine the period candles")
		})
	}
}

func TestAddPadding(t *testing.T) {
	t.Parallel()

	tn := time.Now().Truncate(time.Duration(OneDay))

	var k *Item
	err := k.addPadding(tn, tn.AddDate(0, 0, 5), false)
	require.ErrorIs(t, err, errNilKline)

	k = &Item{}
	k.Candles = []Candle{
		{
			Time:   tn,
			Open:   1337,
			High:   1339,
			Low:    1336,
			Close:  1338,
			Volume: 1337,
		},
	}
	err = k.addPadding(tn, tn.AddDate(0, 0, 5), false)
	require.ErrorIs(t, err, ErrInvalidInterval)

	k.Interval = OneDay
	k.Candles = []Candle{
		{
			Time:   tn.AddDate(0, 0, 1),
			Open:   1338,
			High:   2000,
			Low:    1332,
			Close:  1696,
			Volume: 6420,
		},
		{
			Time:   tn,
			Open:   1337,
			High:   1339,
			Low:    1336,
			Close:  1338,
			Volume: 1337,
		},
	}
	err = k.addPadding(tn.AddDate(0, 0, 5), tn, false)
	require.ErrorIs(t, err, errCannotEstablishTimeWindow)

	k.Candles = []Candle{
		{
			Time:   tn.Add(time.Hour * 8),
			Open:   1337,
			High:   1339,
			Low:    1336,
			Close:  1338,
			Volume: 1337,
		},
		{
			Time:   tn.AddDate(0, 0, 1).Add(time.Hour * 8),
			Open:   1338,
			High:   2000,
			Low:    1332,
			Close:  1696,
			Volume: 6420,
		},
		{
			Time:   tn.AddDate(0, 0, 2).Add(time.Hour * 8),
			Open:   1696,
			High:   1998,
			Low:    1337,
			Close:  6969,
			Volume: 2520,
		},
	}

	err = k.addPadding(tn, tn.AddDate(0, 0, 3), false)
	require.ErrorIs(t, err, errCandleOpenTimeIsNotUTCAligned)

	k.Candles = []Candle{
		{
			Time:   tn,
			Open:   1337,
			High:   1339,
			Low:    1336,
			Close:  1338,
			Volume: 1337,
		},
		{
			Time:   tn.AddDate(0, 0, 1),
			Open:   1338,
			High:   2000,
			Low:    1332,
			Close:  1696,
			Volume: 6420,
		},
		{
			Time:   tn.AddDate(0, 0, 2),
			Open:   1696,
			High:   1998,
			Low:    1337,
			Close:  6969,
			Volume: 2520,
		},
	}

	err = k.addPadding(tn, tn.AddDate(0, 0, 3), false)
	require.NoError(t, err)

	if len(k.Candles) != 3 {
		t.Fatalf("received '%v' expected '%v'", len(k.Candles), 3)
	}

	k.Candles = append(k.Candles, Candle{
		Time:   tn.AddDate(0, 0, 5),
		Open:   6969,
		High:   8888,
		Low:    1111,
		Close:  5555,
		Volume: 2520,
	})

	err = k.addPadding(tn, tn.AddDate(0, 0, 6), false)
	require.NoError(t, err)

	if len(k.Candles) != 6 {
		t.Fatalf("received '%v' expected '%v'", len(k.Candles), 6)
	}

	// No candles test when there is zero activity for that period
	k.Candles = nil

	err = k.addPadding(tn, tn.AddDate(0, 0, 6), false)
	assert.NoError(t, err)

	if len(k.Candles) != 6 {
		t.Errorf("received '%v' expected '%v'", len(k.Candles), 6)
	}
}

func TestAddPadding_OneMonth(t *testing.T) {
	t.Parallel()

	start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	k := &Item{
		Interval: OneMonth,
		Candles: []Candle{
			{
				Time:  start,
				Close: 1,
			},
			{
				Time:  start.AddDate(0, 2, 0),
				Close: 3,
			},
		},
	}

	err := k.addPadding(start, start.AddDate(0, 3, 0), false)
	require.NoError(t, err)
	require.Len(t, k.Candles, 3)

	assert.Equal(t, start, k.Candles[0].Time)
	assert.Equal(t, start.AddDate(0, 1, 0), k.Candles[1].Time)
	assert.Equal(t, start.AddDate(0, 2, 0), k.Candles[2].Time)

	februaryStart := time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC)
	k = &Item{
		Interval: OneMonth,
		Candles: []Candle{
			{
				Time:  februaryStart,
				Close: 1,
			},
		},
	}

	err = k.addPadding(februaryStart, februaryStart.AddDate(0, 1, 0), false)
	require.NoError(t, err)
	require.Len(t, k.Candles, 1)
	assert.Equal(t, februaryStart, k.Candles[0].Time)
}

func TestGetClosePriceAtTime(t *testing.T) {
	t.Parallel()
	tt := time.Now()
	k := Item{
		Candles: []Candle{
			{
				Time:  tt,
				Close: 1337,
			},
			{
				Time:  tt.Add(time.Hour),
				Close: 1338,
			},
		},
	}
	price, err := k.GetClosePriceAtTime(tt)
	assert.NoError(t, err)

	if price != 1337 {
		t.Errorf("received '%v' expected '%v'", price, 1337)
	}
	_, err = k.GetClosePriceAtTime(tt.Add(time.Minute))
	assert.ErrorIs(t, err, ErrNotFoundAtTime)
}

func TestDeployExchangeIntervals(t *testing.T) {
	t.Parallel()
	exchangeIntervals := DeployExchangeIntervals()
	if exchangeIntervals.ExchangeSupported(OneWeek) {
		t.Errorf("received '%v' expected '%v'", exchangeIntervals.ExchangeSupported(OneWeek), false)
	}

	exchangeIntervals = DeployExchangeIntervals(IntervalCapacity{Interval: OneWeek})
	if !exchangeIntervals.ExchangeSupported(OneWeek) {
		t.Errorf("received '%v' expected '%v'", exchangeIntervals.ExchangeSupported(OneWeek), true)
	}

	_, err := exchangeIntervals.Construct(0)
	assert.ErrorIs(t, err, ErrInvalidInterval)

	_, err = exchangeIntervals.Construct(OneMin)
	assert.ErrorIs(t, err, ErrCannotConstructInterval)

	request, err := exchangeIntervals.Construct(OneWeek)
	assert.NoError(t, err)

	if request != OneWeek {
		t.Errorf("received '%v' expected '%v'", request, OneWeek)
	}

	exchangeIntervals = DeployExchangeIntervals(IntervalCapacity{Interval: OneWeek}, IntervalCapacity{Interval: OneDay})

	request, err = exchangeIntervals.Construct(OneMonth)
	assert.NoError(t, err)

	if request != OneDay {
		t.Errorf("received '%v' expected '%v'", request, OneDay)
	}
}

func TestExchangeIntervalsConstruct(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		supported []Interval
		required  Interval
		want      Interval
		wantErr   error
	}{
		{name: "months from days rather than three or fifteen days", supported: []Interval{OneDay, ThreeDay, FifteenDay}, required: OneMonth, want: OneDay},
		{name: "months from days rather than two days", supported: []Interval{OneDay, TwoDay}, required: OneMonth, want: OneDay},
		{name: "months from four-hour candles", supported: []Interval{OneHour, FourHour}, required: OneMonth, want: FourHour},
		{name: "half years from days rather than fifteen days", supported: []Interval{OneDay, FifteenDay}, required: SixMonth, want: OneDay},
		{name: "years from days rather than five days", supported: []Interval{OneDay, FiveDay}, required: OneYear, want: OneDay},
		{name: "zero interval", supported: []Interval{0}, required: OneHour, wantErr: ErrInvalidInterval},
		{name: "raw alongside an interval too long to use", supported: []Interval{Raw, OneDay}, required: OneHour, wantErr: ErrInvalidInterval},
		{name: "zero alongside minutes", supported: []Interval{0, OneMin}, required: FiveMin, want: OneMin},
		{name: "years from days rather than calendar intervals", supported: []Interval{OneDay, OneMonth, ThreeMonth, SixMonth}, required: OneYear, want: OneDay},
		{name: "years from calendar intervals alone", supported: []Interval{OneMonth, ThreeMonth, SixMonth, NineMonth}, required: OneYear, wantErr: ErrCannotConstructInterval},
		{name: "quarters from months", supported: []Interval{OneDay, ThreeDay, FifteenDay, OneMonth}, required: ThreeMonth, want: OneMonth},
		{name: "fixed spans from the longest divisor", supported: []Interval{OneDay, ThreeDay, FifteenDay}, required: 3 * FifteenDay, want: FifteenDay},
		{name: "custom two-month span from days rather than months", supported: []Interval{OneDay, OneMonth}, required: 2 * OneMonth, want: OneDay},
		{name: "custom two-minute span from minutes", supported: []Interval{OneMin}, required: 2 * OneMin, want: OneMin},
		{name: "months from three days alone", supported: []Interval{ThreeDay}, required: OneMonth, wantErr: ErrCannotConstructInterval},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			capacities := make([]IntervalCapacity, len(tc.supported))
			for i, interval := range tc.supported {
				capacities[i] = IntervalCapacity{Interval: interval}
			}
			intervals := DeployExchangeIntervals(capacities...)
			got, err := intervals.Construct(tc.required)
			require.ErrorIs(t, err, tc.wantErr, "Construct must return the expected error")
			assert.Equal(t, tc.want, got, "Construct should pick the longest supported interval whose candles fit whole in each period")
		})
	}
}

func TestSetHasDataFromCandles(t *testing.T) {
	t.Parallel()
	ohc := getOneHour()
	localEnd := ohc[len(ohc)-1].Time.Add(OneHour.Duration())
	i, err := CalculateCandleDateRanges(ohc[0].Time, localEnd, OneHour, 100000)
	assert.NoError(t, err)

	err = i.SetHasDataFromCandles(ohc)
	assert.NoError(t, err)

	if !i.Start.Equal(ohc[0].Time) {
		t.Errorf("received '%v' expected '%v'", i.Start.Time, ohc[0].Time)
	}
	if !i.End.Equal(localEnd) {
		t.Errorf("received '%v' expected '%v'", i.End.Time, ohc[len(ohc)-1].Time)
	}

	k := Item{
		Interval: OneHour,
		Candles:  ohc[2:],
	}
	err = k.addPadding(i.Start.Time, i.End.Time, false)
	assert.NoError(t, err)

	err = i.SetHasDataFromCandles(k.Candles)
	assert.NoError(t, err)

	if !i.Start.Equal(k.Candles[0].Time) {
		t.Errorf("received '%v' expected '%v'", i.Start.Time, k.Candles[0].Time)
	}
	if i.HasDataAtDate(k.Candles[0].Time) {
		t.Errorf("received '%v' expected '%v'", false, true)
	}
	if !i.HasDataAtDate(k.Candles[len(k.Candles)-1].Time) {
		t.Errorf("received '%v' expected '%v'", true, false)
	}

	t.Run("candle away from its interval start", func(t *testing.T) {
		t.Parallel()
		start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
		ranges, err := CalculateCandleDateRanges(start, start.Add(2*time.Hour), OneHour, 0)
		require.NoError(t, err, "CalculateCandleDateRanges must not error")
		err = ranges.SetHasDataFromCandles([]Candle{{Time: start}, {Time: start.Add(OneHour.Duration() + time.Minute)}})
		assert.ErrorIs(t, err, errCandleTimeMismatch, "SetHasDataFromCandles should reject a candle away from its interval start")
	})
}

func TestSetHasDataByCandleTime(t *testing.T) {
	t.Parallel()
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	zone := time.FixedZone("UTC+10", 10*60*60)
	sydney, err := time.LoadLocation("Australia/Sydney")
	require.NoError(t, err, "LoadLocation must not error")
	withData := func(offset time.Duration) Candle {
		return Candle{Time: start.Add(offset), Open: 1, High: 1, Low: 1, Close: 1, Volume: 1}
	}
	sharedStart := func(offset time.Duration) string {
		return "'" + start.Add(offset).String() + "'"
	}
	for _, tc := range []struct {
		name        string
		candles     []Candle
		want        []bool
		wantErr     error
		wantErrText string
	}{
		{name: "no candles", want: []bool{false, false, false}},
		{name: "every interval", candles: []Candle{withData(0), withData(5 * time.Minute), withData(10 * time.Minute)}, want: []bool{true, true, true}},
		{name: "gap before later candles", candles: []Candle{withData(5 * time.Minute), withData(10 * time.Minute)}, want: []bool{false, true, true}},
		{name: "candle away from an interval start", candles: []Candle{withData(2 * time.Minute)}, want: []bool{false, false, false}},
		{name: "candle a nanosecond after an interval start", candles: []Candle{withData(time.Nanosecond)}, want: []bool{false, false, false}},
		{name: "candle 2^64 nanoseconds before an interval start", candles: []Candle{{Time: start.Add(-math.MaxInt64).Add(-math.MaxInt64).Add(-2), Open: 1}}, want: []bool{false, false, false}},
		{name: "candles 2^64 nanoseconds apart", candles: []Candle{withData(0), {Time: start.Add(-math.MaxInt64).Add(-math.MaxInt64).Add(-2), Open: 1}}, want: []bool{true, false, false}},
		{name: "candle at an interval start in another time zone", candles: []Candle{{Time: start.In(zone), Open: 1}}, want: []bool{true, false, false}},
		{name: "candles at the same wall clock time in different time zones", candles: []Candle{withData(0), {Time: time.Date(2025, 1, 1, 0, 0, 0, 0, zone), Open: 1}}, want: []bool{true, false, false}},
		// Sydney's clocks went back from 03:00 to 02:00 on 6 April 2025, so 02:30 came twice, an hour apart
		{name: "candles at the same wall clock time either side of a daylight saving change", candles: []Candle{{Time: time.Date(2025, 4, 5, 15, 30, 0, 0, time.UTC).In(sydney), Open: 1}, {Time: time.Date(2025, 4, 5, 16, 30, 0, 0, time.UTC).In(sydney), Open: 1}}, want: []bool{false, false, false}},
		{name: "starts shared by candles with and without data", candles: []Candle{{Time: start}, withData(0), withData(5 * time.Minute), {Time: start.Add(5 * time.Minute)}}, want: []bool{false, false, false}, wantErr: ErrDuplicateCandleTime, wantErrText: sharedStart(0)},
		{name: "start shared by candles with and without data in different time zones", candles: []Candle{withData(0), {Time: start.In(zone)}}, want: []bool{false, false, false}, wantErr: ErrDuplicateCandleTime, wantErrText: sharedStart(0)},
		{name: "start shared by candles with data", candles: []Candle{withData(0), withData(0)}, want: []bool{false, false, false}, wantErr: ErrDuplicateCandleTime, wantErrText: sharedStart(0)},
		{name: "start shared by candles without data", candles: []Candle{{Time: start}, {Time: start}}, want: []bool{false, false, false}, wantErr: ErrDuplicateCandleTime, wantErrText: sharedStart(0)},
		{name: "start shared by candles after the last interval", candles: []Candle{withData(0), withData(15 * time.Minute), withData(15 * time.Minute)}, want: []bool{false, false, false}, wantErr: ErrDuplicateCandleTime, wantErrText: sharedStart(15 * time.Minute)},
		{name: "start shared by candles before the first interval", candles: []Candle{withData(-5 * time.Minute), withData(-5 * time.Minute), withData(0)}, want: []bool{false, false, false}, wantErr: ErrDuplicateCandleTime, wantErrText: sharedStart(-5 * time.Minute)},
		{name: "start shared by candles long after the last interval", candles: []Candle{withData(0), withData(30 * time.Minute), withData(30 * time.Minute)}, want: []bool{false, false, false}, wantErr: ErrDuplicateCandleTime, wantErrText: sharedStart(30 * time.Minute)},
		{name: "sub-second start shared by candles", candles: []Candle{withData(500 * time.Millisecond), {Time: start.Add(500 * time.Millisecond)}}, want: []bool{false, false, false}, wantErr: ErrDuplicateCandleTime, wantErrText: sharedStart(500 * time.Millisecond)},
		{name: "start a nanosecond after an interval start shared by candles", candles: []Candle{withData(time.Nanosecond), withData(time.Nanosecond)}, want: []bool{false, false, false}, wantErr: ErrDuplicateCandleTime, wantErrText: sharedStart(time.Nanosecond)},
		{name: "start shared by candles with different validation notes", candles: []Candle{{Time: start, Open: 1, ValidationIssues: "first"}, {Time: start, Open: 1, ValidationIssues: "second"}}, want: []bool{false, false, false}, wantErr: ErrDuplicateCandleTime, wantErrText: sharedStart(0)},
		{name: "candles a nanosecond apart", candles: []Candle{withData(0), {Time: start.Add(time.Nanosecond)}}, want: []bool{true, false, false}},
		{name: "candles at the same time of day on different days", candles: []Candle{withData(0), {Time: start.AddDate(0, 0, 1), Open: 1}}, want: []bool{true, false, false}},
		{name: "candle after the last interval", candles: []Candle{withData(15 * time.Minute)}, want: []bool{false, false, false}},
		{name: "candle without data", candles: []Candle{{Time: start, Open: -1, High: -1, Low: -1, Close: -1}}, want: []bool{false, false, false}},
		{name: "not a number", candles: []Candle{{Time: start, Open: math.NaN(), High: -1, Low: -1, Close: -1}}, want: []bool{true, false, false}},
		{name: "open only", candles: []Candle{{Time: start, Open: 1}}, want: []bool{true, false, false}},
		{name: "high only", candles: []Candle{{Time: start, High: 1}}, want: []bool{true, false, false}},
		{name: "low only", candles: []Candle{{Time: start, Low: 1}}, want: []bool{true, false, false}},
		{name: "close only", candles: []Candle{{Time: start, Close: 1}}, want: []bool{true, false, false}},
		{name: "volume only", candles: []Candle{{Time: start, Volume: 1}}, want: []bool{true, false, false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, err := CalculateCandleDateRanges(start, start.Add(15*time.Minute), FiveMin, 2)
			require.NoError(t, err, "CalculateCandleDateRanges must not error")
			err = SetHasDataByCandleTime(h.Ranges, tc.candles)
			assert.ErrorIs(t, err, tc.wantErr, "SetHasDataByCandleTime should return an error only for candles sharing a start time")
			if tc.wantErr != nil {
				assert.ErrorContains(t, err, tc.wantErrText, "SetHasDataByCandleTime should name, in UTC, a start two candles share")
			}
			var got []bool
			for _, r := range h.Ranges {
				for _, interval := range r.Intervals {
					got = append(got, interval.HasData)
				}
			}
			assert.Equal(t, tc.want, got, "each interval's HasData should match the candle starting it, and stay as it was after an error")
		})
	}

	t.Run("only the ranges given", func(t *testing.T) {
		t.Parallel()
		h, err := CalculateCandleDateRanges(start, start.Add(20*time.Minute), FiveMin, 1)
		require.NoError(t, err, "CalculateCandleDateRanges must not error")
		h.Ranges[1].Intervals[0].HasData = true
		h.Ranges[2].Intervals[0].HasData = true
		require.NoError(t, SetHasDataByCandleTime(h.Ranges[1:], []Candle{withData(0), {Time: start.Add(5 * time.Minute)}, withData(15 * time.Minute)}), "SetHasDataByCandleTime must not error")
		assert.Equal(t, [][]bool{{false}, {false}, {true}, {true}}, rangesHasData(h), "SetHasDataByCandleTime should set each interval of the ranges given that a candle starts and leave the rest as they were")
	})

	t.Run("ranges in another time zone", func(t *testing.T) {
		t.Parallel()
		h, err := CalculateCandleDateRanges(start.In(zone), start.Add(15*time.Minute).In(zone), FiveMin, 2)
		require.NoError(t, err, "CalculateCandleDateRanges must not error")
		require.Equal(t, zone, h.Ranges[0].Intervals[0].Start.Time.Location(), "CalculateCandleDateRanges must keep the first interval in the time zone it is given")
		require.NoError(t, SetHasDataByCandleTime(h.Ranges, []Candle{withData(0), withData(5 * time.Minute)}), "SetHasDataByCandleTime must not error")
		assert.Equal(t, [][]bool{{true, true}, {false}}, rangesHasData(h), "SetHasDataByCandleTime should match each candle to the interval it starts whatever their time zones")
	})

	t.Run("sub-second interval starts either side of the Unix epoch", func(t *testing.T) {
		t.Parallel()
		epoch := time.Unix(0, 0).UTC()
		h, err := CalculateCandleDateRanges(epoch.Add(-200*time.Millisecond), epoch.Add(200*time.Millisecond), HundredMilliseconds, 0)
		require.NoError(t, err, "CalculateCandleDateRanges must not error")
		require.NoError(t, SetHasDataByCandleTime(h.Ranges, []Candle{{Time: epoch.Add(-100 * time.Millisecond), Open: 1}, {Time: epoch.Add(100 * time.Millisecond), Open: 1}}), "SetHasDataByCandleTime must not error")
		assert.Equal(t, [][]bool{{false, true, false, true}}, rangesHasData(h), "SetHasDataByCandleTime should match each candle to the sub-second interval it starts")
	})

	t.Run("interval starts a nanosecond apart", func(t *testing.T) {
		t.Parallel()
		h, err := CalculateCandleDateRanges(start, start.Add(4*time.Nanosecond), Interval(time.Nanosecond), 0)
		require.NoError(t, err, "CalculateCandleDateRanges must not error")
		require.NoError(t, SetHasDataByCandleTime(h.Ranges, []Candle{withData(0), withData(3 * time.Nanosecond)}), "SetHasDataByCandleTime must not error")
		assert.Equal(t, [][]bool{{true, false, false, true}}, rangesHasData(h), "SetHasDataByCandleTime should match each candle to the interval starting at its exact nanosecond")
	})

	t.Run("ranges 2^64 nanoseconds before a candle", func(t *testing.T) {
		t.Parallel()
		past := time.Date(1440, 6, 13, 0, 25, 0, 0, time.UTC)
		h, err := CalculateCandleDateRanges(past, past.Add(15*time.Minute), FiveMin, 2)
		require.NoError(t, err, "CalculateCandleDateRanges must not error")
		require.NoError(t, SetHasDataByCandleTime(h.Ranges, []Candle{{Time: past.Add(math.MaxInt64).Add(math.MaxInt64).Add(2), Open: 1}}), "SetHasDataByCandleTime must not error")
		assert.Equal(t, [][]bool{{false, false}, {false}}, rangesHasData(h), "SetHasDataByCandleTime should leave the intervals no candle starts as they were")
	})

	t.Run("ranges sharing interval starts", func(t *testing.T) {
		t.Parallel()
		first, err := CalculateCandleDateRanges(start, start.Add(15*time.Minute), FiveMin, 2)
		require.NoError(t, err, "CalculateCandleDateRanges must not error")
		second, err := CalculateCandleDateRanges(start, start.Add(15*time.Minute), FiveMin, 2)
		require.NoError(t, err, "CalculateCandleDateRanges must not error")
		require.NoError(t, SetHasDataByCandleTime(slices.Concat(first.Ranges, second.Ranges), []Candle{withData(0)}), "SetHasDataByCandleTime must not error")
		assert.Equal(t, [][]bool{{true, false}, {false}}, rangesHasData(first), "SetHasDataByCandleTime should set the first holder's interval the candle starts")
		assert.Equal(t, [][]bool{{true, false}, {false}}, rangesHasData(second), "SetHasDataByCandleTime should set the second holder's interval the candle starts")
	})

	t.Run("candles sharing a start leave every interval as it was", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			candles []Candle
		}{
			{name: "one with data", candles: []Candle{{Time: start}, withData(5 * time.Minute), {Time: start.Add(10 * time.Minute)}, {Time: start.Add(5 * time.Minute)}}},
			{name: "neither with data", candles: []Candle{{Time: start}, {Time: start.Add(5 * time.Minute)}, {Time: start.Add(5 * time.Minute)}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				h, err := CalculateCandleDateRanges(start, start.Add(15*time.Minute), FiveMin, 2)
				require.NoError(t, err, "CalculateCandleDateRanges must not error")
				for x := range h.Ranges {
					for y := range h.Ranges[x].Intervals {
						h.Ranges[x].Intervals[y].HasData = true
					}
				}
				err = SetHasDataByCandleTime(h.Ranges, tc.candles)
				assert.ErrorIs(t, err, ErrDuplicateCandleTime, "SetHasDataByCandleTime should return ErrDuplicateCandleTime for candles sharing a start time")
				assert.Equal(t, [][]bool{{true, true}, {true}}, rangesHasData(h), "SetHasDataByCandleTime should change no interval when candles share a start time")
			})
		}
	})

	t.Run("candles sharing a start with no ranges given", func(t *testing.T) {
		t.Parallel()
		assert.ErrorIs(t, SetHasDataByCandleTime(nil, []Candle{withData(0), withData(0)}), ErrDuplicateCandleTime, "SetHasDataByCandleTime should return ErrDuplicateCandleTime for candles sharing a start time whatever the ranges")
	})
}

// rangesHasData returns the HasData of each range's intervals
func rangesHasData(h *IntervalRangeHolder) [][]bool {
	hasData := make([][]bool, len(h.Ranges))
	for i := range h.Ranges {
		for _, interval := range h.Ranges[i].Intervals {
			hasData[i] = append(hasData[i], interval.HasData)
		}
	}
	return hasData
}

func TestCandleHasData(t *testing.T) {
	t.Parallel()
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	padding := Item{Interval: OneMin, Candles: []Candle{{Time: start.Add(time.Minute), Open: 1, High: 1, Low: 1, Close: 1, Volume: 1}}}
	require.NoError(t, padding.addPadding(start, start.Add(2*time.Minute), false), "addPadding must not error")
	require.Len(t, padding.Candles, 2, "addPadding must insert a candle for the missing interval")
	for _, tc := range []struct {
		name   string
		candle Candle
		want   bool
	}{
		{name: "padding", candle: padding.Candles[0], want: false},
		{name: "every value", candle: padding.Candles[1], want: true},
		{name: "nothing above zero", candle: Candle{Time: start, Open: -1, High: -1, Low: -1, Close: -1, Volume: -1}, want: false},
		{name: "price without volume", candle: Candle{Time: start, Open: 1, High: 1, Low: 1, Close: 1}, want: true},
		{name: "open only", candle: Candle{Time: start, Open: 1}, want: true},
		{name: "high only", candle: Candle{Time: start, High: 1}, want: true},
		{name: "low only", candle: Candle{Time: start, Low: 1}, want: true},
		{name: "close only", candle: Candle{Time: start, Close: 1}, want: true},
		{name: "volume only", candle: Candle{Time: start, Volume: 1}, want: true},
		{name: "not a number", candle: Candle{Time: start, Open: math.NaN(), High: -1, Low: -1, Close: -1}, want: true},
		{name: "high not a number", candle: Candle{Time: start, Open: -1, High: math.NaN(), Low: -1, Close: -1}, want: true},
		{name: "low not a number", candle: Candle{Time: start, Open: -1, High: -1, Low: math.NaN(), Close: -1}, want: true},
		{name: "close not a number", candle: Candle{Time: start, Open: -1, High: -1, Low: -1, Close: math.NaN()}, want: true},
		{name: "volume not a number", candle: Candle{Time: start, Open: -1, High: -1, Low: -1, Close: -1, Volume: math.NaN()}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, tc.candle.HasData(), "HasData should report whether the candle has a price or volume above zero")
		})
	}
}

func TestGetIntervalResultLimit(t *testing.T) {
	t.Parallel()

	var e *ExchangeCapabilitiesEnabled
	_, err := e.GetIntervalResultLimit(OneMin)
	assert.ErrorIs(t, err, errExchangeCapabilitiesEnabledIsNil)

	e = &ExchangeCapabilitiesEnabled{}
	e.Intervals = ExchangeIntervals{}
	_, err = e.GetIntervalResultLimit(OneDay)
	assert.ErrorIs(t, err, errIntervalNotSupported)

	e.Intervals = ExchangeIntervals{
		supported: map[Interval]uint64{
			OneDay: 100000,
			OneMin: 0,
		},
	}

	_, err = e.GetIntervalResultLimit(OneMin)
	assert.ErrorIs(t, err, errCannotFetchIntervalLimit)

	limit, err := e.GetIntervalResultLimit(OneDay)
	assert.NoError(t, err)

	if limit != 100000 {
		t.Errorf("received '%v' expected '%v'", limit, 100000)
	}

	e.GlobalResultLimit = 1337
	limit, err = e.GetIntervalResultLimit(OneMin)
	assert.NoError(t, err)

	if limit != 1337 {
		t.Errorf("received '%v' expected '%v'", limit, 1337)
	}
}

func TestUnmarshalText(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		in  string
		exp Interval
	}{
		{`"3m"`, ThreeMin},
		{`"15s"`, FifteenSecond},
		{`"30sec"`, ThirtySecond},
		{`"10seconds"`, TenSecond},
		{`"-1ns"`, Raw},
		{`"raw"`, Raw},
		{`"1h"`, OneHour},
		{`"1h30m"`, OneHour + ThirtyMin},
		{`"1d"`, OneDay},
		{`"1w"`, OneWeek},
		{`"7days"`, OneWeek},
		{`"1M"`, OneMonth},
		{`"2mo"`, 2 * OneMonth},
		{`"1m"`, OneMin},
		{`"5MIN"`, 5 * OneMin},
		{`"12Hours"`, TwelveHour},
	} {
		var i Interval
		require.NoErrorf(t, i.UnmarshalText([]byte(tt.in)), "UnmarshalText must not error on %q", tt.in)
		assert.Equalf(t, tt.exp, i, "UnmarshalText should parse %q correctly", tt.in)
	}
}

func TestUnmarshalTextError(t *testing.T) {
	t.Parallel()
	for _, in := range []string{
		``, `""`, `"m"`, `"hedgehogs"`, `"6hedgehogs"`, `"1x"`, `"99999999999999999999"`,
		// Bare counts are exchange interval codes, not nanoseconds; only UnmarshalJSON accepts them
		`"60"`, `"720000000000"`,
		// Scaling these would wrap int64 nanoseconds
		`"106752d"`, `"2147483647d"`, `"15251w"`, `"9223372036854775807mo"`,
	} {
		var i Interval
		err := i.UnmarshalText([]byte(in))
		assert.ErrorIsf(t, err, ErrInvalidInterval, "UnmarshalText should error on %q", in)
	}
}

// TestParseIntervalRejectsExchangeCodes covers bare exchange interval codes, which must not
// be mistaken for a nanosecond count; Bybit uses "60" for one hour and "D"/"W"/"M" for the
// longer intervals
func TestParseIntervalRejectsExchangeCodes(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"60", "120", "240", "D", "W"} {
		_, err := ParseInterval(in)
		assert.ErrorIsf(t, err, ErrInvalidInterval, "ParseInterval should error on the bare exchange code %q", in)
	}
}

// TestParseIntervalOverflow ensures unit scaling that would wrap int64 nanoseconds is
// rejected rather than yielding a wrapped interval, which for some inputs stays positive
// and so would pass the non-positive check
func TestParseIntervalOverflow(t *testing.T) {
	t.Parallel()
	// The last count exceeds int64 itself, failing before it reaches the scaling guard
	for _, in := range []string{"106752d", "2147483647d", "15251w", "3559mo", "9223372036854775807mo", "99999999999999999999d"} {
		_, err := ParseInterval(in)
		assert.ErrorIsf(t, err, ErrInvalidInterval, "ParseInterval should error on overflowing input %q", in)
	}

	// The largest day count that still fits is accepted
	i, err := ParseInterval("106751d")
	require.NoError(t, err, "ParseInterval must not error on the largest representable day count")
	assert.Equal(t, 106751*OneDay, i, "ParseInterval should parse the largest representable day count")
}

func TestParseInterval(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		in  string
		exp Interval
	}{{"1m", OneMin}, {"1M", OneMonth}, {"4h", FourHour}, {"1d", OneDay}} {
		i, err := ParseInterval(tt.in)
		require.NoErrorf(t, err, "ParseInterval must not error on %q", tt.in)
		assert.Equalf(t, tt.exp, i, "ParseInterval should parse %q correctly", tt.in)
	}

	// Raw and other non-positive intervals are not valid candle intervals
	for _, in := range []string{"raw", "-1ns", "0", "hedgehogs"} {
		_, err := ParseInterval(in)
		assert.ErrorIsf(t, err, ErrInvalidInterval, "ParseInterval should error on %q", in)
	}
}

// TestIntervalJSON ensures Interval still round-trips through encoding/json now that it
// also implements TextUnmarshaler, in particular the bare nanosecond counts that stored
// strategy configs record
func TestIntervalJSON(t *testing.T) {
	t.Parallel()
	var s struct {
		Interval Interval `json:"interval"`
	}

	require.NoError(t, json.Unmarshal([]byte(`{"interval":"1M"}`), &s), "Unmarshal must not error on a quoted interval")
	assert.Equal(t, OneMonth, s.Interval, "Unmarshal should parse a quoted interval")

	require.NoError(t, json.Unmarshal([]byte(`{"interval":720000000000}`), &s), "Unmarshal must not error on a bare nanosecond count")
	assert.Equal(t, OneMin*12, s.Interval, "Unmarshal should parse a bare nanosecond count")

	// Quoted values are interval text, never a nanosecond count; exchanges quote their own
	// numeric interval codes, such as Bybit's "60" for one hour
	for _, in := range []string{`{"interval":"60"}`, `{"interval":"5"}`, `{"interval":"720000000000"}`} {
		assert.ErrorIsf(t, json.Unmarshal([]byte(in), &s), ErrInvalidInterval, "Unmarshal should error on the quoted numeric code in %s", in)
	}

	s.Interval = FourHour
	b, err := json.Marshal(&s)
	require.NoError(t, err, "Marshal must not error")
	assert.JSONEq(t, `{"interval":"4h"}`, string(b), "Marshal should emit the short form")

	require.NoError(t, json.Unmarshal(b, &s), "Unmarshal must not error on marshalled output")
	assert.Equal(t, FourHour, s.Interval, "Interval should round-trip through JSON")
}

func TestSupportedIntervals(t *testing.T) {
	t.Parallel()
	assert.IsIncreasing(t, SupportedIntervals, "SupportedIntervals should run from the shortest interval to the longest")
	seen := make(common.Seen[Interval], len(SupportedIntervals))
	words := make(common.Seen[string], len(SupportedIntervals))
	for _, interval := range SupportedIntervals {
		word := interval.Word()
		assert.Falsef(t, seen.CheckAndRecord(interval), "interval %s should only be listed once", word)
		assert.NotEqualf(t, "notfound", word, "interval %s should have a word for the config builder's menu", interval)
		assert.Falsef(t, words.CheckAndRecord(word), "word %s should only appear once in the config builder's menu", word)
	}
	for _, interval := range []Interval{ThirtySecond, TwoDay, ThreeWeek} {
		t.Run(interval.Word(), func(t *testing.T) {
			t.Parallel()
			assert.Contains(t, SupportedIntervals, interval, "interval should be supported")
		})
	}
	t.Run("ninemonth not listed", func(t *testing.T) {
		t.Parallel()
		assert.NotContains(t, SupportedIntervals, NineMonth, "NineMonth should not be listed, as no exchange supports it")
	})
}
