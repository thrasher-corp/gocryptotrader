package kucoin

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
)

func TestProcessOrderChangeEvent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, kind, status      string
		size, filled, remaining float64
		want                    order.Status
	}{
		{"open", "open", "open", 3, 2, 1, order.Open},
		{"partial maker match", "match", "open", 3, 2, 1, order.PartiallyFilled},
		{"partial taker match", "match", "match", 3, 2, 1, order.PartiallyFilled},
		{"completing maker match", "match", "open", 3, 3, 0, order.Filled},
		{"completing taker match", "match", "match", 3, 3, 0, order.Filled},
		{"match without an order size", "match", "match", 0, 2, 0, order.PartiallyFilled},
		{"filled", "filled", "done", 3, 2, 1, order.Filled},
		{"cancelled", "canceled", "done", 3, 2, 1, order.Cancelled},
		{"cancelled before any fill", "canceled", "done", 3, 0, 0, order.Cancelled},
		{"unfilled part cancelled", "update", "done", 3, 2, 1, order.Cancelled},
		{"partly cancelled", "update", "open", 3, 2, 1, order.Open},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := testInstance(t)
			pair := currency.NewBTCUSDT()
			sharedtestvalues.SetupCurrencyPairsForExchangeAsset(t, ex, asset.Spot, pair)
			require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Margin, false), "margin must be disabled to isolate the spot order")
			payload := fmt.Appendf(nil, `{"symbol":"BTC-USDT","orderId":"1","orderType":"limit","side":"buy","type":%q,"status":%q,"size":"%g","filledSize":"%g","remainSize":"%g","price":"60000","orderTime":1735720637000000000,"ts":1735720638000000000}`, tc.kind, tc.status, tc.size, tc.filled, tc.remaining)
			require.NoError(t, ex.processOrderChangeEvent(t.Context(), payload, "/spotMarket/tradeOrdersV2"), "spot lifecycle event must decode")
			require.Len(t, ex.Websocket.DataHandler.C, 1, "spot lifecycle event must emit one order")
			got, ok := (<-ex.Websocket.DataHandler.C).Data.(*order.Detail)
			require.True(t, ok, "spot event must emit an order detail")
			assert.Equal(t, tc.want, got.Status, "spot status should distinguish cancellation, completion and maker matches")
			assert.Equal(t, tc.filled, got.ExecutedAmount, "spot event should preserve cumulative execution")
		})
	}
}
