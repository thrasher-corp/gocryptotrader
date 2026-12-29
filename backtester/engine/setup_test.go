package engine

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/backtester/data/kline"
	gctkline "github.com/thrasher-corp/gocryptotrader/exchanges/kline"
)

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
