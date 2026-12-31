package engine

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/backtester/common"
	"github.com/thrasher-corp/gocryptotrader/backtester/config"
	"github.com/thrasher-corp/gocryptotrader/backtester/data/kline"
	gctcommon "github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	gctkline "github.com/thrasher-corp/gocryptotrader/exchanges/kline"
)

// checkLoaderErrors has no database or exchange for a loader, which should refuse these settings before it needs either
func checkLoaderErrors(t *testing.T, load func(*config.Config) error) {
	t.Helper()
	start := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 19)
	for _, tc := range []struct {
		name     string
		interval gctkline.Interval
		err      error
	}{
		{name: "no interval", err: errIntervalUnset},
		{name: "dates within one month", interval: gctkline.OneMonth, err: gctcommon.ErrStartEqualsEnd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIs(t, load(&config.Config{DataSettings: config.DataSettings{
				Interval:     tc.interval,
				APIData:      &config.APIData{StartDate: start, EndDate: end},
				DatabaseData: &config.DatabaseData{StartDate: start, EndDate: end},
			}}), tc.err, "loading should return the expected error")
		})
	}
}

func TestLoadDatabaseData(t *testing.T) {
	t.Parallel()
	checkLoaderErrors(t, func(cfg *config.Config) error {
		_, err := loadDatabaseData(cfg, testExchange, currency.NewBTCUSDT(), asset.Spot, common.DataCandle, false)
		return err
	})
}

func TestLoadAPIData(t *testing.T) {
	t.Parallel()
	checkLoaderErrors(t, func(cfg *config.Config) error {
		_, err := loadAPIData(t.Context(), cfg, nil, currency.NewBTCUSDT(), asset.Spot, 0, common.DataCandle)
		return err
	})
}

func TestDateRange(t *testing.T) {
	t.Parallel()
	date := func(month time.Month, day, hour, offset int) time.Time {
		return time.Date(2022, month, day, hour, 0, 0, 0, time.FixedZone("", offset*60*60))
	}
	kathmandu := time.FixedZone("", (5*60+45)*60)
	for _, tc := range []struct {
		name               string
		interval           gctkline.Interval
		start, end         time.Time
		inclusive          bool
		wantStart, wantEnd time.Time
		err                error
	}{
		{name: "hours go to the nearest, end date included", interval: gctkline.OneHour, start: date(6, 1, 0, 10).Add(40 * time.Minute), end: date(6, 1, 3, 10).Add(40 * time.Minute), inclusive: true, wantStart: date(6, 1, 1, 10), wantEnd: date(6, 1, 5, 10)},
		{name: "days dated in Sydney", interval: gctkline.OneDay, start: date(8, 1, 0, 10), end: date(12, 1, 0, 11), wantStart: date(8, 1, 0, 0), wantEnd: date(12, 1, 0, 0)},
		{name: "days between evenings", interval: gctkline.OneDay, start: date(1, 3, 18, 0), end: date(1, 6, 18, 0), wantStart: date(1, 4, 0, 0), wantEnd: date(1, 7, 0, 0)},
		{name: "months dated in Sydney but sent in UTC, end date included", interval: gctkline.OneMonth, start: date(8, 1, 0, 10).UTC(), end: date(12, 1, 0, 11).UTC(), inclusive: true, wantStart: date(8, 1, 0, 0), wantEnd: date(13, 1, 0, 0)},
		{name: "months dated at UTC+14, end date included", interval: gctkline.OneMonth, start: date(8, 1, 0, 14), end: date(12, 1, 0, 14), inclusive: true, wantStart: date(8, 1, 0, 0), wantEnd: date(13, 1, 0, 0)},
		{name: "months from the 20th to the 31st at UTC-12, end date included", interval: gctkline.OneMonth, start: date(8, 20, 0, -12), end: date(10, 31, 0, -12), inclusive: true, wantStart: date(8, 1, 0, 0), wantEnd: date(11, 1, 0, 0)},
		{name: "quarters from the 20th to the 31st, end date included", interval: gctkline.ThreeMonth, start: date(5, 20, 0, 0), end: date(8, 31, 0, 0), inclusive: true, wantStart: date(4, 1, 0, 0), wantEnd: date(10, 1, 0, 0)},
		{name: "months between mornings of their last days", interval: gctkline.OneMonth, start: date(6, 30, 11, 0), end: date(9, 30, 11, 0), wantStart: date(6, 1, 0, 0), wantEnd: date(9, 1, 0, 0)},
		{name: "months between noons of their last days", interval: gctkline.OneMonth, start: date(6, 30, 12, 12), end: date(9, 30, 12, 0), wantStart: date(7, 1, 0, 0), wantEnd: date(10, 1, 0, 0)},
		{name: "months between noon and 11:59 of their last days in Kathmandu", interval: gctkline.OneMonth, start: time.Date(2022, 6, 30, 12, 0, 0, 0, kathmandu), end: time.Date(2022, 9, 30, 11, 59, 0, 0, kathmandu), wantStart: date(7, 1, 0, 0), wantEnd: date(9, 1, 0, 0)},
		{name: "months up to the last second of November", interval: gctkline.OneMonth, start: date(8, 1, 0, 0).UTC(), end: date(12, 1, 0, 0).Add(-time.Second).UTC(), wantStart: date(8, 1, 0, 0), wantEnd: date(12, 1, 0, 0)},
		{name: "dates in one month, end date included", interval: gctkline.OneMonth, start: date(8, 3, 0, 0), end: date(8, 20, 0, 0), inclusive: true, wantStart: date(8, 1, 0, 0), wantEnd: date(9, 1, 0, 0)},
		{name: "dates in one month", interval: gctkline.OneMonth, start: date(8, 1, 0, 0), end: date(8, 20, 0, 0), err: gctcommon.ErrStartEqualsEnd},
		{name: "months without a start date", interval: gctkline.OneMonth, end: date(8, 20, 0, 0), err: gctcommon.ErrDateUnset},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dates, err := dateRange(tc.start, tc.end, tc.inclusive, tc.interval, 0)
			require.ErrorIs(t, err, tc.err, "dateRange must return the expected error")
			if tc.err != nil {
				return
			}
			assert.Equal(t, tc.wantStart.UTC(), dates.Start.Time.UTC(), "the first candle should start as expected")
			assert.Equal(t, tc.wantEnd.UTC(), dates.End.Time.UTC(), "the last candle should end as expected")
		})
	}

	midnight := func(year, offset int) time.Time {
		return time.Date(year, 1, 1, 0, 0, 0, 0, time.FixedZone("", offset*60*60))
	}
	for interval, candles := range map[gctkline.Interval]uint64{gctkline.OneMonth: 36, gctkline.ThreeMonth: 12, gctkline.SixMonth: 6, gctkline.NineMonth: 4, gctkline.OneYear: 3} {
		for _, offsets := range [][2]int{{0, 14}, {14, 0}, {-12, 14}} {
			t.Run(fmt.Sprintf("%s from midnight at UTC%+d to midnight at UTC%+d", interval.Word(), offsets[0], offsets[1]), func(t *testing.T) {
				t.Parallel()
				dates, err := dateRange(midnight(2022, offsets[0]), midnight(2025, offsets[1]), false, interval, 2)
				require.NoError(t, err, "dateRange must not error")
				assert.Equal(t, uint64(2), dates.Limit, "the range should keep the limit of candles for each request")
				assert.Equal(t, midnight(2022, 0).UTC(), dates.Start.Time.UTC(), "the first candle should start as expected")
				assert.Equal(t, midnight(2025, 0).UTC(), dates.End.Time.UTC(), "the last candle should end at the end date")
				_, total := dates.IntervalsWithoutData()
				assert.Equal(t, candles, total, "the range should hold a candle for each interval")
			})
		}
	}
}

func TestSetRange(t *testing.T) {
	t.Parallel()
	start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	load := func(at time.Time) (*kline.DataFromKline, error) {
		dates, err := gctkline.CalculateCandleDateRanges(start, start.Add(2*time.Hour), gctkline.OneHour, 0)
		require.NoError(t, err, "CalculateCandleDateRanges must not error")
		return setRange(&kline.DataFromKline{Item: &gctkline.Item{
			Candles: []gctkline.Candle{{Time: at, Open: 1, High: 1, Low: 1, Close: 1, Volume: 1}},
		}}, dates)
	}

	d, err := load(start)
	require.NoError(t, err, "setRange must not error")
	assert.True(t, d.RangeHolder.HasDataAtDate(start), "the loaded hour should have data")
	assert.False(t, d.RangeHolder.HasDataAtDate(start.Add(time.Hour)), "the hour without a candle should not have data")

	_, err = load(start.Add(time.Minute))
	assert.ErrorContains(t, err, "candle time does not match its interval start", "setRange should refuse a candle which starts within an hour")
}
