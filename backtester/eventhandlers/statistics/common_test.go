package statistics

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	gctcommon "github.com/thrasher-corp/gocryptotrader/common"
	gctkline "github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

func TestNewSwing(t *testing.T) {
	t.Parallel()
	start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name        string
		interval    gctkline.Interval
		high        int64
		lowTime     time.Time
		wantLowTime time.Time
		wantCandles int64
		wantPercent int64
		err         error
	}{
		{name: "low two days after the high", interval: gctkline.OneDay, high: 100, lowTime: start.AddDate(0, 0, 2), wantLowTime: start.AddDate(0, 0, 2), wantCandles: 2, wantPercent: -50},
		{name: "low two months after the high", interval: gctkline.OneMonth, high: 100, lowTime: start.AddDate(0, 2, 0), wantLowTime: start.AddDate(0, 2, 0), wantCandles: 2, wantPercent: -50},
		{name: "low on the high's own day", interval: gctkline.OneDay, high: 100, lowTime: start, wantLowTime: start.AddDate(0, 0, 1).Add(-time.Nanosecond), wantCandles: 1, wantPercent: -50},
		{name: "low in the high's own month", interval: gctkline.OneMonth, high: 100, lowTime: start, wantLowTime: start.AddDate(0, 1, 0).Add(-time.Nanosecond), wantCandles: 1, wantPercent: -50},
		{name: "low in the high's own leap year", interval: gctkline.OneYear, high: 100, lowTime: start, wantLowTime: start.AddDate(1, 0, 0).Add(-time.Nanosecond), wantCandles: 1, wantPercent: -50},
		{name: "a high of zero has no percentage", interval: gctkline.OneDay, lowTime: start.AddDate(0, 0, 1), wantLowTime: start.AddDate(0, 0, 1), wantCandles: 1},
		{name: "a high below zero has no percentage", interval: gctkline.OneDay, high: -100, lowTime: start.AddDate(0, 0, 1), wantLowTime: start.AddDate(0, 0, 1), wantCandles: 1},
		{name: "low six years after the high", interval: gctkline.OneMonth, high: 100, lowTime: start.AddDate(6, 0, 0), wantLowTime: start.AddDate(6, 0, 0), wantCandles: 72, wantPercent: -50},
		{name: "low less than a candle after the high", interval: gctkline.OneDay, high: 100, lowTime: start.Add(time.Hour), err: gctcommon.ErrStartEqualsEnd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			high := ValueAtTime{Time: start, Value: decimal.NewFromInt(tc.high)}
			low := ValueAtTime{Time: tc.lowTime, Value: decimal.NewFromInt(tc.high / 2)}
			swing, err := newSwing(high, low, tc.interval)
			require.ErrorIs(t, err, tc.err, "newSwing must return the expected error")
			if tc.err != nil {
				return
			}
			assert.Equal(t, high, swing.Highest, "the high should be kept")
			assert.Equal(t, ValueAtTime{Time: tc.wantLowTime, Value: low.Value}, swing.Lowest, "the low should come after the high")
			assert.Equal(t, tc.wantCandles, swing.IntervalDuration, "the swing should count its candles")
			assert.Truef(t, swing.DrawdownPercent.Equal(decimal.NewFromInt(tc.wantPercent)), "drawdown percent should be %d, got %s", tc.wantPercent, swing.DrawdownPercent)
		})
	}
}
