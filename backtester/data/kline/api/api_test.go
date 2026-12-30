package api

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/backtester/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/engine"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	gctkline "github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
)

const testExchange = "binanceus"

// tradeExchange returns a trade at each of its times, whichever dates it is asked for, and keeps those dates
type tradeExchange struct {
	exchange.IBotExchange
	times      []time.Time
	start, end time.Time
}

func (e *tradeExchange) GetHistoricTrades(_ context.Context, p currency.Pair, a asset.Item, start, end time.Time) ([]trade.Data, error) {
	e.start, e.end = start, end
	trades := make([]trade.Data, len(e.times))
	for i := range e.times {
		trades[i] = trade.Data{Exchange: e.GetName(), CurrencyPair: p, AssetType: a, Price: 1337, Amount: 1, Timestamp: e.times[i]}
	}
	return trades, nil
}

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

	end := time.Now().Round(time.Minute)

	t.Run("candles", func(t *testing.T) {
		t.Parallel()
		data, err := LoadData(t.Context(), common.DataCandle, end.Add(-time.Minute), end, time.Minute, exch, cp, asset.Spot)
		require.NoError(t, err, "LoadData must not error")
		assert.Len(t, data.Candles, 1, "LoadData should return only the candle between the dates")
		assert.True(t, data.Pair.Equal(cp), "the candle should be the requested pair's")
	})

	t.Run("trades", func(t *testing.T) {
		t.Parallel()
		data, err := LoadData(t.Context(), common.DataTrade, end.Add(-10*time.Minute), end, time.Minute, exch, cp, asset.Spot)
		if errors.Is(err, trade.ErrNoTradesSupplied) {
			t.Skip("exchange returned no trades for selected window")
		}
		require.NoError(t, err, "LoadData must not error")
		assert.NotEmpty(t, data.Candles, "Candles should not be empty")
		assert.True(t, data.Pair.Equal(cp), "the candles should be the requested pair's")
	})

	for _, interval := range []gctkline.Interval{gctkline.OneMin, gctkline.OneMonth} {
		t.Run("only trades between the dates count for "+interval.Word(), func(t *testing.T) {
			t.Parallel()
			first := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
			second := interval.End(first)
			third := interval.End(second)
			e := &tradeExchange{IBotExchange: exch, times: []time.Time{first.Add(-1), first, second.Add(-1), second, third.Add(-1), third, third.Add(1)}}
			data, err := LoadData(t.Context(), common.DataTrade, first, third, interval.Duration(), e, cp, asset.Spot)
			require.NoError(t, err, "LoadData must not error")
			assert.Equal(t, first, e.start, "LoadData should ask for trades from the start date")
			assert.Equal(t, third, e.end, "LoadData should ask for trades up to the end date")
			require.Len(t, data.Candles, 2, "LoadData must return only the candles between the dates")
			for i, start := range []time.Time{first, second} {
				assert.Equal(t, start, data.Candles[i].Time.UTC(), "each candle should start as expected")
				assert.Equal(t, 2.0, data.Candles[i].Volume, "each candle should hold the trades from its start up to its end")
			}

			e.times = []time.Time{third}
			_, err = LoadData(t.Context(), common.DataTrade, first, third, interval.Duration(), e, cp, asset.Spot)
			assert.ErrorIs(t, err, trade.ErrNoTradesSupplied, "LoadData should refuse dates without trades between them")
		})
	}

	t.Run("invalid data type", func(t *testing.T) {
		t.Parallel()
		_, err := LoadData(t.Context(), -1, end.Add(-time.Minute), end, time.Minute, exch, cp, asset.Spot)
		assert.ErrorIs(t, err, common.ErrInvalidDataType, "LoadData should return the expected error")
	})
}
