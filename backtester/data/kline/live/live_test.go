package live

import (
	"context"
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

const testExchange = "okx"

// quietExchange is an exchange on which nobody trades
type quietExchange struct {
	exchange.IBotExchange
}

func (quietExchange) GetHistoricTrades(context.Context, currency.Pair, asset.Item, time.Time, time.Time) ([]trade.Data, error) {
	return []trade.Data{}, nil
}

func TestLoadData(t *testing.T) {
	t.Parallel()
	cp := currency.NewBTCUSDT()
	exch, err := engine.NewExchangeManager().NewExchangeByName(testExchange)
	require.NoError(t, err, "NewExchangeByName must not error")
	exch.SetDefaults()
	sharedtestvalues.SetupCurrencyPairsForExchangeAsset(t, exch, asset.Spot, cp)
	exch = testexch.OfflineIfMocked(exch)

	t.Run("candles", func(t *testing.T) {
		t.Parallel()
		data, err := LoadData(t.Context(), time.Now().Add(-gctkline.OneHour.Duration()*10), exch, common.DataCandle, gctkline.OneHour.Duration(), cp, currency.EMPTYPAIR, asset.Spot, true)
		require.NoError(t, err, "LoadData must not error")
		assert.NotEmpty(t, data.Candles, "Candles should not be empty")
	})
	t.Run("trades", func(t *testing.T) {
		t.Parallel()
		data, err := LoadData(t.Context(), time.Now(), exch, common.DataTrade, gctkline.OneMin.Duration(), cp, currency.EMPTYPAIR, asset.Spot, true)
		require.NoError(t, err, "LoadData must not error")
		assert.NotEmpty(t, data.Candles, "Candles should not be empty")
	})
	t.Run("an interval without trades", func(t *testing.T) {
		t.Parallel()
		underlying := currency.NewBTCUSD()
		data, err := LoadData(t.Context(), time.Now(), quietExchange{exch}, common.DataTrade, gctkline.OneMin.Duration(), cp, underlying, asset.Spot, false)
		require.NoError(t, err, "LoadData must not error")
		formatted, err := exch.GetBase().FormatExchangeCurrency(cp, asset.Spot)
		require.NoError(t, err, "FormatExchangeCurrency must not error")
		assert.Equal(t, &gctkline.Item{Exchange: testExchange, Pair: formatted, UnderlyingPair: underlying, Asset: asset.Spot, Interval: gctkline.OneMin}, data, "LoadData should return an item without candles")
	})
	t.Run("invalid data type", func(t *testing.T) {
		t.Parallel()
		_, err := LoadData(t.Context(), time.Now(), exch, -1, gctkline.OneHour.Duration(), cp, currency.EMPTYPAIR, asset.Spot, true)
		assert.ErrorIs(t, err, common.ErrInvalidDataType, "LoadData should return the expected error")
	})
}
