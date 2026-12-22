package bingx

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
)

func TestGetRateLimits(t *testing.T) {
	t.Parallel()
	limits := GetRateLimits()
	for f := systemTimeRate; f <= websocketHeartbeatRate; f++ {
		assert.NotNilf(t, limits[f], "endpoint limit %d should have a definition", f)
	}
	assert.Len(t, limits, int(websocketHeartbeatRate)+1, "GetRateLimits should define the endpoint and websocket budgets alone")
	assert.True(t, limits[spotOrderBookRate].SharesBudgetWith(limits[swapKlinesRate]), "public market data endpoints should share one budget")
	assert.True(t, limits[coinMarginedTickerRate].SharesBudgetWith(limits[systemTimeRate]), "public market data endpoints should share one budget")
	assert.False(t, limits[depositAddressRate].SharesBudgetWith(limits[systemTimeRate]), "the signed deposit address endpoint should keep its own budget")
	assert.InDelta(t, 50, float64(limits[systemTimeRate].Limit()+limits[depositAddressRate].Limit()), 1e-9, "group 1's market data and deposit address budgets should together allow 500 requests each 10 seconds")
	for f := systemTimeRate; f <= websocketHeartbeatRate; f++ {
		if limits[f].SharesBudgetWith(limits[systemTimeRate]) {
			continue
		}
		for other := f + 1; other <= websocketHeartbeatRate; other++ {
			assert.Falsef(t, limits[f].SharesBudgetWith(limits[other]), "endpoint limits %d and %d should have budgets of their own", f, other)
		}
	}
	for _, tc := range []struct {
		name  string
		limit request.EndpointLimit
		exp   float64
	}{
		{"system time", systemTimeRate, 49},
		{"USDT-M place order", swapPlaceOrderRate, 10},
		{"spot cancel order", spotCancelOrderRate, 5},
		{"USDT-M trading schedule", swapTradingScheduleRate, 2},
		{"activity list", activityListRate, 10},
		{"create signal", createSignalRate, 1},
		{"USDT-M trading rules", swapTradingRulesRate, 5.0 / 11},
		{"deposit address", depositAddressRate, 1},
		{"USDT-M multi-assets rules", swapMultiAssetsRulesRate, 5},
		{"sub-account transfer history", subAccountTransferHistoryRate, 5},
		{"sub-account transferable amount", subAccountTransferableAmountRate, 5},
		{"sub-account asset transfer", subAccountAssetTransferRate, 5},
		{"sub-account deposit address creation", createSubAccountDepositAddressRate, 5},
		{"listen key creation", generateListenKeyRate, 5},
		{"listen key extension", extendListenKeyRate, 5},
		{"listen key closing", closeListenKeyRate, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.InDeltaf(t, tc.exp, float64(limits[tc.limit].Limit())/float64(limits[tc.limit].Weight()), 1e-9, "endpoint %d should allow %v requests a second", tc.limit, tc.exp)
		})
	}
	t.Run("USDT-M trading rules admit at most five requests in any 10 seconds", func(t *testing.T) {
		t.Parallel()
		testLimitRealTime(t)
		synctest.Test(t, func(t *testing.T) {
			limiter := GetRateLimits()[swapTradingRulesRate]
			start := time.Now()
			admitted := make([]time.Time, 11)
			for i := range admitted {
				require.NoError(t, limiter.RateLimit(t.Context()), "RateLimit must not error")
				admitted[i] = time.Now()
			}
			assert.Zero(t, admitted[0].Sub(start), "the first request should be admitted at once")
			for i := range len(admitted) - 5 {
				assert.Greaterf(t, admitted[i+5].Sub(admitted[i]), 10*time.Second, "request %d should be admitted more than 10 seconds after request %d", i+5, i)
			}
		})
	})
}
