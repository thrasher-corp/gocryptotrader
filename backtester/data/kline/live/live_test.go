package live

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/backtester/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/engine"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	gctkline "github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
)

const testExchange = "okx"

func TestLoadData(t *testing.T) {
	t.Parallel()
	cp := currency.NewBTCUSDT()
	exch, err := engine.NewExchangeManager().NewExchangeByName(testExchange)
	require.NoError(t, err, "NewExchangeByName must not error")
	// testexch.Setup would read testdata/configtest.json, which cmd/exchange_template's test rewrites while other packages' tests run
	exch.SetDefaults()
	// The pairs around the requested one share its base or its quote, so that a loader asking for the wrong one fails
	sharedtestvalues.SetupCurrencyPairsForExchangeAsset(t, exch, asset.Spot,
		currency.NewPair(currency.BTC, currency.USDC), currency.NewPair(currency.ETH, currency.USDT), cp, currency.NewPair(currency.LTC, currency.USDT))
	exch = testexch.OfflineIfMocked(exch)

	now := time.Now().UTC()
	for _, tc := range []struct {
		name     string
		dataType int64
		interval gctkline.Interval
		at       time.Time
		want     time.Time
		err      error
	}{
		{name: "candles", dataType: common.DataCandle, interval: gctkline.OneHour, at: now.Add(-10 * time.Hour), want: now.Truncate(time.Hour).Add(-11 * time.Hour)},
		{name: "trades", dataType: common.DataTrade, interval: gctkline.OneMin, at: now, want: now.Truncate(time.Minute).Add(-time.Minute)},
		{name: "monthly candles", dataType: common.DataCandle, interval: gctkline.OneMonth, at: time.Date(2024, 3, 15, 12, 0, 0, 0, time.UTC), want: time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC)},
		{name: "monthly candles as a month starts", dataType: common.DataCandle, interval: gctkline.OneMonth, at: time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC), want: time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC)},
		{name: "monthly candles as a month ends", dataType: common.DataCandle, interval: gctkline.OneMonth, at: time.Date(2021, 3, 31, 23, 59, 59, 999999999, time.UTC), want: time.Date(2021, 2, 1, 0, 0, 0, 0, time.UTC)},
		{name: "invalid data type", dataType: -1, interval: gctkline.OneHour, at: now, err: common.ErrInvalidDataType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			data, err := LoadData(t.Context(), tc.at, exch, tc.dataType, tc.interval.Duration(), cp, currency.EMPTYPAIR, asset.Spot, true)
			require.ErrorIs(t, err, tc.err, "LoadData must return the expected error")
			if tc.err != nil {
				return
			}
			require.Len(t, data.Candles, 1, "LoadData must return only the last finished candle")
			assert.True(t, data.Pair.Equal(cp), "the candle should be the requested pair's")
			assert.Equal(t, tc.want, data.Candles[0].Time.UTC(), "the candle should start as expected")
		})
	}
}
