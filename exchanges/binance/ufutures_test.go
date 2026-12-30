package binance

import (
	"cmp"
	"context"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestUSDTMarginedFuturesAccountInformationV2(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.USDTMarginedFuturesAccountInformationV2(t.Context())
	require.NoError(t, err, "USDTMarginedFuturesAccountInformationV2 must not error")
	if mockTests && !e.HTTPRecording {
		exp := &USDTMarginedFuturesAccountInformationV2Response{
			FeeTier:                     1,
			FeeBurn:                     true,
			CanTrade:                    true,
			CanDeposit:                  true,
			CanWithdraw:                 true,
			UpdateTime:                  types.Time(time.UnixMilli(1625474304765)),
			MultiAssetsMargin:           true,
			TradeGroupID:                -1,
			TotalInitialMargin:          0.33683,
			TotalMaintenanceMargin:      0.02695,
			TotalWalletBalance:          126.72469206,
			TotalUnrealisedProfit:       0.00211,
			TotalMarginBalance:          126.72680206,
			TotalPositionInitialMargin:  0.33683,
			TotalOpenOrderInitialMargin: 0.125,
			TotalCrossWalletBalance:     126.72469206,
			TotalCrossUnrealisedPNL:     0.00211,
			AvailableBalance:            126.26497206,
			MaxWithdrawAmount:           126.26497206,
			Assets: []USDTMarginedFuturesAsset{
				{
					Asset:                  currency.USDT,
					WalletBalance:          23.72469206,
					UnrealisedProfit:       0.00211,
					MarginBalance:          23.72680206,
					MaintenanceMargin:      0.02695,
					InitialMargin:          0.46183,
					PositionInitialMargin:  0.33683,
					OpenOrderInitialMargin: 0.125,
					CrossWalletBalance:     23.72469206,
					CrossUnrealisedPNL:     0.00211,
					AvailableBalance:       23.26497206,
					MaxWithdrawAmount:      23.26497206,
					MarginAvailable:        true,
					UpdateTime:             types.Time(time.UnixMilli(1625474304765)),
				},
			},
			Positions: []USDTMarginedFuturesPosition{
				{
					Symbol:                 "BTCUSDT",
					InitialMargin:          0.33683,
					MaintenanceMargin:      0.02695,
					UnrealisedProfit:       0.00211,
					PositionInitialMargin:  0.33683,
					OpenOrderInitialMargin: 0.125,
					Leverage:               100,
					Isolated:               true,
					EntryPrice:             33681.1,
					MaxNotional:            250000,
					BidNotional:            12.5,
					AskNotional:            6.25,
					PositionSide:           "BOTH",
					PositionAmount:         0.001,
					UpdateTime:             types.Time(time.UnixMilli(1625474304765)),
				},
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesAccountInformationV2 should decode every field")
		return
	}
	assert.NotNil(t, result, "USDTMarginedFuturesAccountInformationV2 should return account information")
}

func TestUSDTMarginedFuturesAccountInformationV3(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.USDTMarginedFuturesAccountInformationV3(t.Context())
	require.NoError(t, err, "USDTMarginedFuturesAccountInformationV3 must not error")
	if mockTests && !e.HTTPRecording {
		exp := &USDTMarginedFuturesAccountInformationV3Response{
			TotalInitialMargin:          0.33683,
			TotalMaintenanceMargin:      0.02695,
			TotalWalletBalance:          126.72469206,
			TotalUnrealisedProfit:       0.00211,
			TotalMarginBalance:          126.72680206,
			TotalPositionInitialMargin:  0.33683,
			TotalOpenOrderInitialMargin: 0.125,
			TotalCrossWalletBalance:     126.72469206,
			TotalCrossUnrealisedPNL:     0.00211,
			AvailableBalance:            126.26497206,
			MaxWithdrawAmount:           126.26497206,
			Assets: []USDTMarginedFuturesAssetV3{
				{
					Asset:                  currency.USDT,
					WalletBalance:          23.72469206,
					UnrealisedProfit:       0.00211,
					MarginBalance:          23.72680206,
					MaintenanceMargin:      0.02695,
					InitialMargin:          0.46183,
					PositionInitialMargin:  0.33683,
					OpenOrderInitialMargin: 0.125,
					CrossWalletBalance:     23.72469206,
					CrossUnrealisedPNL:     0.00211,
					AvailableBalance:       23.26497206,
					MaxWithdrawAmount:      23.26497206,
					UpdateTime:             types.Time(time.UnixMilli(1625474304765)),
				},
			},
			Positions: []USDTMarginedFuturesPositionV3{
				{
					Symbol:            "BTCUSDT",
					PositionSide:      "BOTH",
					PositionAmount:    0.001,
					UnrealisedProfit:  0.00211,
					IsolatedMargin:    0.33894,
					Notional:          33.68321,
					IsolatedWallet:    0.33683,
					InitialMargin:     0.33683,
					MaintenanceMargin: 0.02695,
					UpdateTime:        types.Time(time.UnixMilli(1625474304765)),
				},
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesAccountInformationV3 should decode every field")
		return
	}
	assert.NotNil(t, result, "USDTMarginedFuturesAccountInformationV3 should return account information")
}

func TestUSDTMarginedFuturesAccountBalanceV3(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.USDTMarginedFuturesAccountBalanceV3(t.Context())
	require.NoError(t, err, "USDTMarginedFuturesAccountBalanceV3 must not error")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesAccountBalanceResponse{
			{
				AccountAlias:       "SgsR",
				Asset:              currency.USDT,
				Balance:            122607.35137903,
				CrossWalletBalance: 23.72469206,
				CrossUnrealisedPNL: -0.00211,
				AvailableBalance:   23.72469206,
				MaxWithdrawAmount:  23.72469206,
				MarginAvailable:    true,
				UpdateTime:         types.Time(time.UnixMilli(1617939110373)),
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesAccountBalanceV3 should decode every field")
		return
	}
	assert.NotEmpty(t, result, "USDTMarginedFuturesAccountBalanceV3 should return balances")
}

func TestUSDTMarginedFuturesTradingQuantitativeRulesIndicators(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.USDTMarginedFuturesTradingQuantitativeRulesIndicators(t.Context(), currency.NewBTCUSDT())
	require.NoError(t, err, "USDTMarginedFuturesTradingQuantitativeRulesIndicators must not error for a symbol")
	if mockTests && !e.HTTPRecording {
		exp := &TradingQuantitativeRulesIndicatorsResponse{
			Indicators: map[string][]TradingQuantitativeRulesIndicator{
				"ACCOUNT": {
					{
						IsLocked:           true,
						PlannedRecoverTime: types.Time(time.Unix(1644919865, 0)),
						Indicator:          "TMV",
						Value:              10,
						TriggerValue:       1,
					},
				},
				"BTCUSDT": {
					{
						IsLocked:           true,
						PlannedRecoverTime: types.Time(time.Unix(1545741270, 0)),
						Indicator:          "UFR",
						Value:              0.05,
						TriggerValue:       0.995,
					},
				},
			},
			UpdateTime: types.Time(time.UnixMilli(1644913304748)),
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesTradingQuantitativeRulesIndicators should decode every field for a symbol")
	}
	result, err = e.USDTMarginedFuturesTradingQuantitativeRulesIndicators(t.Context(), currency.EMPTYPAIR)
	require.NoError(t, err, "USDTMarginedFuturesTradingQuantitativeRulesIndicators must not error for every symbol")
	if mockTests && !e.HTTPRecording {
		exp := &TradingQuantitativeRulesIndicatorsResponse{
			Indicators: map[string][]TradingQuantitativeRulesIndicator{
				"ACCOUNT": {
					{
						IsLocked:           true,
						PlannedRecoverTime: types.Time(time.Unix(1644919865, 0)),
						Indicator:          "TMV",
						Value:              10,
						TriggerValue:       1,
					},
				},
				"BTCUSDT": {
					{
						IsLocked:           true,
						PlannedRecoverTime: types.Time(time.Unix(1545741270, 0)),
						Indicator:          "UFR",
						Value:              0.05,
						TriggerValue:       0.995,
					},
				},
				"ETHUSDT": {
					{
						IsLocked:           true,
						PlannedRecoverTime: types.Time(time.Unix(1545741270, 0)),
						Indicator:          "IFER",
						Value:              0.99,
						TriggerValue:       0.99,
					},
				},
			},
			UpdateTime: types.Time(time.UnixMilli(1644913304748)),
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesTradingQuantitativeRulesIndicators should decode every field for every symbol")
		return
	}
	assert.NotNil(t, result, "USDTMarginedFuturesTradingQuantitativeRulesIndicators should return indicators")
}

func TestGetUSDTMarginedFuturesAssetsMode(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetUSDTMarginedFuturesAssetsMode(t.Context())
	require.NoError(t, err, "GetUSDTMarginedFuturesAssetsMode must not error")
	if mockTests && !e.HTTPRecording {
		assert.True(t, result, "GetUSDTMarginedFuturesAssetsMode should report Multi-Assets Mode")
	}
}

func TestGetUSDTMarginedFuturesCurrentPositionMode(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetUSDTMarginedFuturesCurrentPositionMode(t.Context())
	require.NoError(t, err, "GetUSDTMarginedFuturesCurrentPositionMode must not error")
	if mockTests && !e.HTTPRecording {
		exp := &USDTMarginedFuturesPositionModeResponse{
			DualSidePosition: true,
		}
		assert.Equal(t, exp, result, "GetUSDTMarginedFuturesCurrentPositionMode should decode every field")
		return
	}
	assert.NotNil(t, result, "GetUSDTMarginedFuturesCurrentPositionMode should return the position mode")
}

func TestGetCurrentPositionMode(t *testing.T) {
	t.Parallel()
	// Get Current Position Mode draws on the IP pool, and the lookup a Long or Short order makes on the cancel pool
	pools := []struct {
		name  string
		limit request.EndpointLimit
	}{
		{"lookup on the IP pool", usdtMarginedFuturesPositionModeRate},
		{"lookup on the cancel pool", usdtMarginedFuturesPositionModeLookupRate},
	}
	for _, tc := range pools {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, mode := range []struct {
				name, reply string
				exp         *USDTMarginedFuturesPositionModeResponse
			}{
				{"Hedge Mode", `{"dualSidePosition":true}`, &USDTMarginedFuturesPositionModeResponse{DualSidePosition: true}},
				{"One-way Mode", `{"dualSidePosition":false}`, &USDTMarginedFuturesPositionModeResponse{DualSidePosition: false}},
			} {
				t.Run(mode.name, func(t *testing.T) {
					t.Parallel()
					ex, sent := newCancelStepsExchange(t, []cancelStep{{http.MethodGet, "/fapi/v1/positionSide/dual", map[string]string{"dualSidePosition": ""}, mode.reply}})
					limitRequestsTo(t, ex, tc.limit)
					result, err := ex.getCurrentPositionMode(t.Context(), tc.limit)
					require.NoError(t, err, "getCurrentPositionMode must not error")
					assert.Equal(t, mode.exp, result, "getCurrentPositionMode should decode the position mode")
					assert.Equal(t, 1, sent(), "getCurrentPositionMode should send one request")
				})
			}
		})
	}
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		for _, tc := range pools {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				result, err := e.getCurrentPositionMode(t.Context(), tc.limit)
				require.NoError(t, err, "getCurrentPositionMode must not error")
				if mockTests && !e.HTTPRecording {
					assert.Equal(t, &USDTMarginedFuturesPositionModeResponse{DualSidePosition: true}, result, "getCurrentPositionMode should decode every field")
					return
				}
				assert.NotNil(t, result, "getCurrentPositionMode should return the position mode")
			})
		}
	})
}

// positionModeCacheContents returns copies of c's cached modes and generations, empty rather than nil when c holds
// none, so tests can compare them whole
func positionModeCacheContents(c *positionModeCache) (hedgeModes map[string]bool, generations map[string]uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	hedgeModes, generations = make(map[string]bool, len(c.hedgeMode)), make(map[string]uint64, len(c.generations))
	maps.Copy(hedgeModes, c.hedgeMode)
	maps.Copy(generations, c.generations)
	return hedgeModes, generations
}

func TestPositionModeCacheGet(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		cache         *positionModeCache
		hedgeMode, ok bool
		generation    uint64
	}{
		{name: "nothing cached", cache: &positionModeCache{}},
		{name: "hedge mode cached", cache: &positionModeCache{hedgeMode: map[string]bool{"test-key": true}}, hedgeMode: true, ok: true},
		{name: "one-way mode cached", cache: &positionModeCache{hedgeMode: map[string]bool{"test-key": false}}, ok: true},
		{name: "another account's mode cached", cache: &positionModeCache{hedgeMode: map[string]bool{"other-key": true}, generations: map[string]uint64{"other-key": 1}}},
		{name: "mode forgotten", cache: &positionModeCache{generations: map[string]uint64{"test-key": 2}}, generation: 2},
		{name: "mode cached after a forget", cache: &positionModeCache{hedgeMode: map[string]bool{"test-key": true}, generations: map[string]uint64{"test-key": 2}}, hedgeMode: true, ok: true, generation: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			hedgeMode, ok, generation := tc.cache.get("test-key")
			assert.Equal(t, tc.hedgeMode, hedgeMode, "get should return the account's cached mode")
			assert.Equal(t, tc.ok, ok, "get should report whether the account's mode is cached")
			assert.Equal(t, tc.generation, generation, "get should return the account's generation")
		})
	}
}

func TestPositionModeCacheSet(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		cache          *positionModeCache
		generation     uint64
		hedgeMode      bool
		expHedgeModes  map[string]bool
		expGenerations map[string]uint64
	}{
		{"hedge mode into an empty cache", &positionModeCache{}, 0, true, map[string]bool{"test-key": true}, map[string]uint64{}},
		{"one-way mode into an empty cache", &positionModeCache{}, 0, false, map[string]bool{"test-key": false}, map[string]uint64{}},
		{"a later lookup's mode", &positionModeCache{hedgeMode: map[string]bool{"test-key": true}}, 0, false, map[string]bool{"test-key": false}, map[string]uint64{}},
		{"a lookup started before a forget", &positionModeCache{generations: map[string]uint64{"test-key": 1}}, 0, true, map[string]bool{}, map[string]uint64{"test-key": 1}},
		{"a lookup started after a forget", &positionModeCache{generations: map[string]uint64{"test-key": 1}}, 1, true, map[string]bool{"test-key": true}, map[string]uint64{"test-key": 1}},
		{"a lookup alongside another account's forget", &positionModeCache{generations: map[string]uint64{"other-key": 1}}, 0, true, map[string]bool{"test-key": true}, map[string]uint64{"other-key": 1}},
		{"a mode beside another account's", &positionModeCache{hedgeMode: map[string]bool{"other-key": false}}, 0, true, map[string]bool{"other-key": false, "test-key": true}, map[string]uint64{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.cache.set("test-key", tc.generation, tc.hedgeMode)
			hedgeModes, generations := positionModeCacheContents(tc.cache)
			assert.Equal(t, tc.expHedgeModes, hedgeModes, "set should keep the mode only of a lookup the account's mode was not forgotten during")
			assert.Equal(t, tc.expGenerations, generations, "set should leave the generations unchanged")
		})
	}
}

func TestPositionModeCacheForget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		cache          *positionModeCache
		expHedgeModes  map[string]bool
		expGenerations map[string]uint64
	}{
		{"an empty cache", &positionModeCache{}, map[string]bool{}, map[string]uint64{"test-key": 1}},
		{"a cached mode", &positionModeCache{hedgeMode: map[string]bool{"test-key": true}}, map[string]bool{}, map[string]uint64{"test-key": 1}},
		{"a mode cached after an earlier forget", &positionModeCache{hedgeMode: map[string]bool{"test-key": false}, generations: map[string]uint64{"test-key": 1}}, map[string]bool{}, map[string]uint64{"test-key": 2}},
		{"another account's mode", &positionModeCache{hedgeMode: map[string]bool{"other-key": true}, generations: map[string]uint64{"other-key": 1}}, map[string]bool{"other-key": true}, map[string]uint64{"other-key": 1, "test-key": 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.cache.forget("test-key")
			hedgeModes, generations := positionModeCacheContents(tc.cache)
			assert.Equal(t, tc.expHedgeModes, hedgeModes, "forget should drop the account's mode alone")
			assert.Equal(t, tc.expGenerations, generations, "forget should advance the account's generation alone")
		})
	}
	t.Run("a lookup in flight", func(t *testing.T) {
		t.Parallel()
		var c positionModeCache
		_, _, generation := c.get("test-key")
		c.forget("test-key")
		c.set("test-key", generation, true)
		hedgeModes, generations := positionModeCacheContents(&c)
		assert.Equal(t, map[string]bool{}, hedgeModes, "forget should keep a lookup in flight from caching its mode")
		assert.Equal(t, map[string]uint64{"test-key": 1}, generations, "forget should advance the account's generation")
	})
	t.Run("a lookup in flight across a second forget", func(t *testing.T) {
		t.Parallel()
		// A change of mode forgets the mode before and after it, so a lookup started between the two, while no mode is
		// cached, must not keep the mode it read
		var c positionModeCache
		c.forget("test-key")
		_, _, stale := c.get("test-key")
		c.forget("test-key")
		c.set("test-key", stale, true)
		hedgeModes, generations := positionModeCacheContents(&c)
		assert.Equal(t, map[string]bool{}, hedgeModes, "forget should keep a lookup in flight across it from caching its mode")
		assert.Equal(t, map[string]uint64{"test-key": 2}, generations, "forget should advance the account's generation each time")
		_, ok, generation := c.get("test-key")
		assert.False(t, ok, "get should leave the account's mode to be looked up afresh")
		assert.Equal(t, uint64(2), generation, "get should return the generation of the second forget")
		c.set("test-key", generation, false)
		hedgeModes, _ = positionModeCacheContents(&c)
		assert.Equal(t, map[string]bool{"test-key": false}, hedgeModes, "set should keep the mode of a lookup started after the second forget")
	})
	t.Run("a lookup in flight across forgets of its account and another", func(t *testing.T) {
		t.Parallel()
		var c positionModeCache
		_, _, stale := c.get("test-key")
		c.forget("test-key")
		c.forget("other-key")
		c.set("test-key", stale, true)
		hedgeModes, generations := positionModeCacheContents(&c)
		assert.Equal(t, map[string]bool{}, hedgeModes, "another account's forget should not let a lookup the account's mode was forgotten during keep its mode")
		assert.Equal(t, map[string]uint64{"other-key": 1, "test-key": 1}, generations, "forget should keep the generation of each account forgotten")
	})
	t.Run("two accounts' modes across a forget", func(t *testing.T) {
		t.Parallel()
		var c positionModeCache
		_, ok, generation := c.get("a")
		assert.False(t, ok, "get should report no mode before a lookup")
		c.set("a", generation, true)
		hedgeMode, ok, _ := c.get("a")
		assert.True(t, ok && hedgeMode, "get should return the mode a lookup set")
		_, ok, generation = c.get("b")
		assert.False(t, ok, "get should keep each account's mode apart")
		c.set("b", generation, false)
		hedgeMode, ok, _ = c.get("b")
		assert.True(t, ok && !hedgeMode, "get should return each account's own mode")

		// A lookup in flight when the mode is forgotten, as one overlapping a change of mode, sets nothing
		_, _, stale := c.get("a")
		c.forget("a")
		c.set("a", stale, true)
		_, ok, generation = c.get("a")
		assert.False(t, ok, "set should not keep the mode of a lookup the account's mode was forgotten during")
		c.set("a", generation, false)
		hedgeMode, ok, _ = c.get("a")
		assert.True(t, ok && !hedgeMode, "set should keep the mode of a lookup started after the account's mode was forgotten")
		_, ok, _ = c.get("b")
		assert.True(t, ok, "forget should leave another account's mode")
		hedgeModes, generations := positionModeCacheContents(&c)
		assert.Equal(t, map[string]bool{"a": false, "b": false}, hedgeModes, "forget should leave another account's mode and the mode looked up after it")
		assert.Equal(t, map[string]uint64{"a": 1}, generations, "forget should advance the forgotten account's generation alone")
	})
}

func TestPositionMode(t *testing.T) {
	t.Parallel()
	t.Run("credentials the context cannot give", func(t *testing.T) {
		t.Parallel()
		_, err := new(Exchange).positionMode(context.WithValue(t.Context(), accounts.ContextCredentialsFlag, "invalid"))
		require.ErrorIs(t, err, common.ErrTypeAssertFailure, "positionMode must return the error getting the credentials")
	})
	for _, tc := range []struct {
		name       string
		venueModes map[string]bool
		cached     map[string]bool
		contextKey string // the API key of the context's credentials, or "" for the exchange's own
		exp        bool
		expLookups map[string]int
		expCached  map[string]bool
	}{
		{"a cached hedge mode", map[string]bool{"test-key": false}, map[string]bool{"test-key": true}, "", true, nil, map[string]bool{"test-key": true}},
		{"a cached one-way mode", map[string]bool{"test-key": true}, map[string]bool{"test-key": false}, "", false, nil, map[string]bool{"test-key": false}},
		{"an uncached hedge mode", map[string]bool{"test-key": true}, nil, "", true, map[string]int{"test-key": 1}, map[string]bool{"test-key": true}},
		{"an uncached one-way mode", map[string]bool{"test-key": false}, nil, "", false, map[string]int{"test-key": 1}, map[string]bool{"test-key": false}},
		{"the context's account's cached mode", map[string]bool{"context-key": false}, map[string]bool{"test-key": false, "context-key": true}, "context-key", true, nil, map[string]bool{"test-key": false, "context-key": true}},
		{"the context's account's uncached mode", map[string]bool{"test-key": true, "context-key": false}, map[string]bool{"test-key": true}, "context-key", false, map[string]int{"context-key": 1}, map[string]bool{"test-key": true, "context-key": false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			venue := &positionModeVenue{hedge: maps.Clone(tc.venueModes)}
			ex := newTradingTestExchange(t, venue.serve(t))
			ex.positionModes.hedgeMode = maps.Clone(tc.cached)
			ctx := t.Context()
			if tc.contextKey != "" {
				ctx = accounts.DeployCredentialsToContext(ctx, &accounts.Credentials{Key: tc.contextKey, Secret: "context-secret"})
			}
			for range 2 {
				hedgeMode, err := ex.positionMode(ctx)
				require.NoError(t, err, "positionMode must not error")
				assert.Equal(t, tc.exp, hedgeMode, "positionMode should return the account's mode")
			}
			assert.Equal(t, tc.expLookups, venue.lookupCounts(), "positionMode should look up only a mode it has not cached")
			hedgeModes, generations := positionModeCacheContents(&ex.positionModes)
			assert.Equal(t, tc.expCached, hedgeModes, "positionMode should cache the account's mode")
			assert.Equal(t, map[string]uint64{}, generations, "positionMode should forget no mode")
		})
	}
	t.Run("a refused lookup", func(t *testing.T) {
		t.Parallel()
		ex := newTradingTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, err := w.Write([]byte(`{"code":-1021,"msg":"Timestamp for this request is outside of the recvWindow."}`))
			assert.NoError(t, err, "Write should not error")
		})
		hedgeMode, err := ex.positionMode(t.Context())
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "positionMode must return the refusal")
		assert.Equal(t, &APIError{Code: -1021, Message: "Timestamp for this request is outside of the recvWindow."}, apiErr, "positionMode should return the refusal as sent")
		assert.False(t, hedgeMode, "positionMode should not report Hedge Mode")
		hedgeModes, generations := positionModeCacheContents(&ex.positionModes)
		assert.Equal(t, map[string]bool{}, hedgeModes, "positionMode should cache no mode")
		assert.Equal(t, map[string]uint64{}, generations, "positionMode should forget no mode")
	})
	t.Run("a lookup the account's mode is forgotten during", func(t *testing.T) {
		t.Parallel()
		var ex *Exchange
		ex = newTradingTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			ex.forgetPositionMode(t.Context())
			_, err := w.Write([]byte(`{"dualSidePosition":true}`))
			assert.NoError(t, err, "Write should not error")
		})
		hedgeMode, err := ex.positionMode(t.Context())
		require.NoError(t, err, "positionMode must not error")
		assert.True(t, hedgeMode, "positionMode should return the mode it looked up")
		hedgeModes, generations := positionModeCacheContents(&ex.positionModes)
		assert.Equal(t, map[string]bool{}, hedgeModes, "positionMode should not cache a mode forgotten during its lookup")
		assert.Equal(t, map[string]uint64{"test-key": 1}, generations, "positionMode should leave the forget's generation")
	})
	t.Run("a lookup after the account's mode is forgotten", func(t *testing.T) {
		t.Parallel()
		venue := &positionModeVenue{hedge: map[string]bool{"test-key": true}}
		ex := newTradingTestExchange(t, venue.serve(t))
		ex.forgetPositionMode(t.Context())
		for range 2 {
			hedgeMode, err := ex.positionMode(t.Context())
			require.NoError(t, err, "positionMode must not error")
			assert.True(t, hedgeMode, "positionMode should return the account's mode")
		}
		assert.Equal(t, map[string]int{"test-key": 1}, venue.lookupCounts(), "positionMode should look up only a mode it has not cached since the forget")
		hedgeModes, generations := positionModeCacheContents(&ex.positionModes)
		assert.Equal(t, map[string]bool{"test-key": true}, hedgeModes, "positionMode should cache the mode it looked up after the forget")
		assert.Equal(t, map[string]uint64{"test-key": 1}, generations, "positionMode should leave the forget's generation")
	})
	t.Run("a lookup the cancel pool's share takes at once", func(t *testing.T) {
		t.Parallel()
		venue := &positionModeVenue{hedge: map[string]bool{"test-key": true}}
		ex := newTradingTestExchange(t, venue.serve(t))
		limitRequestsTo(t, ex, usdtMarginedFuturesPositionModeLookupRate)
		hedgeMode, err := ex.positionMode(t.Context())
		require.NoError(t, err, "positionMode must look the mode up on the cancel pool's share")
		assert.True(t, hedgeMode, "positionMode should return the account's mode")
		assert.Equal(t, map[string]int{"test-key": 1}, venue.lookupCounts(), "positionMode should look the mode up once")
	})
	t.Run("a lookup the cancel pool's share cannot take at once", func(t *testing.T) {
		t.Parallel()
		venue := &positionModeVenue{hedge: map[string]bool{"test-key": true}}
		ex := newTradingTestExchange(t, venue.serve(t))
		require.NoError(t, ex.EnableRateLimiter(), "EnableRateLimiter must not error")
		exhausted := request.NewRateLimitWithWeight(time.Hour, 1, 1)
		require.NoError(t, exhausted.RateLimit(t.Context()), "RateLimit must take the limiter's only token")
		request.WithLimiter(request.RateLimitDefinitions{
			usdtMarginedFuturesPositionModeLookupRate: exhausted,
			usdtMarginedFuturesPositionModeRate:       request.NewRateLimitWithWeight(time.Minute, 0, 1),
		})(ex.Requester)
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		hedgeMode, err := ex.positionMode(ctx)
		require.NoError(t, err, "positionMode must look the mode up on the IP pool")
		assert.True(t, hedgeMode, "positionMode should return the account's mode")
		assert.Equal(t, map[string]int{"test-key": 1}, venue.lookupCounts(), "positionMode should look the mode up once")
	})
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
		creds, err := ex.GetCredentials(t.Context())
		require.NoError(t, err, "GetCredentials must not error")
		hedgeMode, err := ex.positionMode(t.Context())
		require.NoError(t, err, "positionMode must not error")
		if mockTests && !ex.HTTPRecording {
			assert.True(t, hedgeMode, "positionMode should report the recorded Hedge Mode")
		}
		hedgeModes, generations := positionModeCacheContents(&ex.positionModes)
		assert.Equal(t, map[string]bool{creds.Key: hedgeMode}, hedgeModes, "positionMode should cache the account's mode")
		assert.Equal(t, map[string]uint64{}, generations, "positionMode should forget no mode")
	})
}

func TestForgetPositionMode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		withCredentials func(context.Context) context.Context // nil leaves the exchange's own credentials
		expHedgeModes   map[string]bool
		expGenerations  map[string]uint64
	}{
		{"the exchange's account", nil, map[string]bool{"context-key": false}, map[string]uint64{"test-key": 1}},
		{
			"the context's account",
			func(ctx context.Context) context.Context {
				return accounts.DeployCredentialsToContext(ctx, &accounts.Credentials{Key: "context-key", Secret: "context-secret"})
			},
			map[string]bool{"test-key": true},
			map[string]uint64{"context-key": 1},
		},
		{
			"credentials the context cannot give",
			func(ctx context.Context) context.Context {
				return context.WithValue(ctx, accounts.ContextCredentialsFlag, "invalid")
			},
			map[string]bool{"test-key": true, "context-key": false},
			map[string]uint64{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newSilentTestExchange(t)
			ex.positionModes.hedgeMode = map[string]bool{"test-key": true, "context-key": false}
			ctx := t.Context()
			if tc.withCredentials != nil {
				ctx = tc.withCredentials(ctx)
			}
			ex.forgetPositionMode(ctx)
			hedgeModes, generations := positionModeCacheContents(&ex.positionModes)
			assert.Equal(t, tc.expHedgeModes, hedgeModes, "forgetPositionMode should drop the mode of the context's account alone")
			assert.Equal(t, tc.expGenerations, generations, "forgetPositionMode should advance the generation of the context's account alone")
		})
	}
	t.Run("the next lookup after a change of mode", func(t *testing.T) {
		t.Parallel()
		venue := &positionModeVenue{hedge: map[string]bool{"test-key": true}}
		ex := newTradingTestExchange(t, venue.serve(t))
		hedgeMode, err := ex.positionMode(t.Context())
		require.NoError(t, err, "positionMode must not error")
		require.True(t, hedgeMode, "positionMode must return the account's mode")
		venue.setHedgeMode("test-key", false)
		ex.forgetPositionMode(t.Context())
		hedgeMode, err = ex.positionMode(t.Context())
		require.NoError(t, err, "positionMode must not error")
		assert.False(t, hedgeMode, "positionMode should return the account's changed mode")
		assert.Equal(t, map[string]int{"test-key": 2}, venue.lookupCounts(), "forgetPositionMode should have the account's mode looked up again")
	})
}

// testUSDTMarginedFuturesDownloadID runs the cases of a USDⓈ-M request for a download ID
func testUSDTMarginedFuturesDownloadID(t *testing.T, fn func(*testing.T, time.Time, time.Time) (*USDTMarginedFuturesDownloadIDResponse, error)) {
	t.Helper()
	startTime, endTime := getTime()
	_, err := fn(t, time.Time{}, endTime)
	require.ErrorIs(t, err, common.ErrDateUnset, "must reject a missing start time")
	_, err = fn(t, endTime, startTime)
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := fn(t, startTime, endTime)
	require.NoError(t, err, "must not error")
	if mockTests && !e.HTTPRecording {
		exp := &USDTMarginedFuturesDownloadIDResponse{
			AverageDownloadTimeOfLast30Days: types.DurationMilliseconds(7241837 * time.Millisecond),
			DownloadID:                      "546975389218332672",
		}
		assert.Equal(t, exp, result, "should decode every field")
		return
	}
	assert.NotEmpty(t, result.DownloadID, "should return a download ID")
}

func TestUSDTMarginedFuturesOrderHistoryDownloadID(t *testing.T) {
	t.Parallel()
	testUSDTMarginedFuturesDownloadID(t, func(t *testing.T, start, end time.Time) (*USDTMarginedFuturesDownloadIDResponse, error) {
		t.Helper()
		return e.USDTMarginedFuturesOrderHistoryDownloadID(t.Context(), start, end)
	})
}

func TestUSDTMarginedFuturesTradeHistoryDownloadID(t *testing.T) {
	t.Parallel()
	testUSDTMarginedFuturesDownloadID(t, func(t *testing.T, start, end time.Time) (*USDTMarginedFuturesDownloadIDResponse, error) {
		t.Helper()
		return e.USDTMarginedFuturesTradeHistoryDownloadID(t.Context(), start, end)
	})
}

func TestUSDTMarginedFuturesTransactionHistoryDownloadID(t *testing.T) {
	t.Parallel()
	testUSDTMarginedFuturesDownloadID(t, func(t *testing.T, start, end time.Time) (*USDTMarginedFuturesDownloadIDResponse, error) {
		t.Helper()
		return e.USDTMarginedFuturesTransactionHistoryDownloadID(t.Context(), start, end)
	})
}

func TestUSDTMarginedFuturesDownloadID(t *testing.T) {
	t.Parallel()
	histories := []struct{ name, path string }{
		{"order history", "/fapi/v1/order/asyn"},
		{"trade history", "/fapi/v1/trade/asyn"},
		{"transaction history", "/fapi/v1/income/asyn"},
	}
	for _, tc := range histories {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newCancelStepsExchange(t, []cancelStep{
				{http.MethodGet, tc.path, map[string]string{"startTime": "1744103854944", "endTime": "1744190254944"}, `{"avgCostTimestampOfLast30d":7241837,"downloadId":"546975389218332672"}`},
			})
			limitRequestsTo(t, ex, usdtMarginedFuturesDownloadIDRate)
			result, err := ex.usdtMarginedFuturesDownloadID(t.Context(), tc.path, time.UnixMilli(1744103854944), time.UnixMilli(1744190254944))
			require.NoErrorf(t, err, "usdtMarginedFuturesDownloadID must not error for the %s", tc.name)
			exp := &USDTMarginedFuturesDownloadIDResponse{
				AverageDownloadTimeOfLast30Days: types.DurationMilliseconds(7241837 * time.Millisecond),
				DownloadID:                      "546975389218332672",
			}
			assert.Equalf(t, exp, result, "usdtMarginedFuturesDownloadID should decode the %s's download ID", tc.name)
			assert.Equal(t, 1, sent(), "usdtMarginedFuturesDownloadID should send one request")
		})
	}
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		for _, tc := range histories {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testUSDTMarginedFuturesDownloadID(t, func(t *testing.T, start, end time.Time) (*USDTMarginedFuturesDownloadIDResponse, error) {
					t.Helper()
					return e.usdtMarginedFuturesDownloadID(t.Context(), tc.path, start, end)
				})
			})
		}
	})
}

// testUSDTMarginedFuturesDownloadLink runs the cases of a USDⓈ-M request for a download link
func testUSDTMarginedFuturesDownloadLink(t *testing.T, fn func(*testing.T, string) (*USDTMarginedFuturesDownloadLinkResponse, error)) {
	t.Helper()
	_, err := fn(t, "")
	require.ErrorIs(t, err, errDownloadIDRequired, "must reject an empty download ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := fn(t, "546975389218332672")
	require.NoError(t, err, "must not error")
	if mockTests && !e.HTTPRecording {
		exp := &USDTMarginedFuturesDownloadLinkResponse{
			DownloadID:          "546975389218332672",
			Status:              "completed",
			URL:                 "https://bin-prod-user-rebate-bucket.s3.amazonaws.com/future-order-history/example.csv",
			Notified:            true,
			ExpirationTimestamp: 1645009771000,
			IsExpired:           true,
		}
		assert.Equal(t, exp, result, "should decode every field")
		return
	}
	assert.NotEmpty(t, result.Status, "should return the download status")
}

func TestUSDTMarginedFuturesOrderHistoryDownloadLink(t *testing.T) {
	t.Parallel()
	testUSDTMarginedFuturesDownloadLink(t, func(t *testing.T, id string) (*USDTMarginedFuturesDownloadLinkResponse, error) {
		t.Helper()
		return e.USDTMarginedFuturesOrderHistoryDownloadLink(t.Context(), id)
	})
}

func TestUSDTMarginedFuturesTradeHistoryDownloadLink(t *testing.T) {
	t.Parallel()
	testUSDTMarginedFuturesDownloadLink(t, func(t *testing.T, id string) (*USDTMarginedFuturesDownloadLinkResponse, error) {
		t.Helper()
		return e.USDTMarginedFuturesTradeHistoryDownloadLink(t.Context(), id)
	})
}

func TestUSDTMarginedFuturesTransactionHistoryDownloadLink(t *testing.T) {
	t.Parallel()
	testUSDTMarginedFuturesDownloadLink(t, func(t *testing.T, id string) (*USDTMarginedFuturesDownloadLinkResponse, error) {
		t.Helper()
		return e.USDTMarginedFuturesTransactionHistoryDownloadLink(t.Context(), id)
	})
}

func TestUSDTMarginedFuturesDownloadLink(t *testing.T) {
	t.Parallel()
	histories := []struct{ name, path string }{
		{"order history", "/fapi/v1/order/asyn/id"},
		{"trade history", "/fapi/v1/trade/asyn/id"},
		{"transaction history", "/fapi/v1/income/asyn/id"},
	}
	for _, tc := range histories {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newCancelStepsExchange(t, []cancelStep{
				{http.MethodGet, tc.path, map[string]string{"downloadId": "546975389218332672"}, `{"downloadId":"546975389218332672","status":"completed","url":"https://bin-prod-user-rebate-bucket.s3.amazonaws.com/future-order-history/example.csv","notified":true,"expirationTimestamp":1645009771000,"isExpired":true}`},
			})
			limitRequestsTo(t, ex, usdtMarginedFuturesDownloadLinkRate)
			result, err := ex.usdtMarginedFuturesDownloadLink(t.Context(), tc.path, "546975389218332672")
			require.NoErrorf(t, err, "usdtMarginedFuturesDownloadLink must not error for the %s", tc.name)
			exp := &USDTMarginedFuturesDownloadLinkResponse{
				DownloadID:          "546975389218332672",
				Status:              "completed",
				URL:                 "https://bin-prod-user-rebate-bucket.s3.amazonaws.com/future-order-history/example.csv",
				Notified:            true,
				ExpirationTimestamp: 1645009771000,
				IsExpired:           true,
			}
			assert.Equalf(t, exp, result, "usdtMarginedFuturesDownloadLink should decode the %s's download link", tc.name)
			assert.Equal(t, 1, sent(), "usdtMarginedFuturesDownloadLink should send one request")
		})
	}
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		for _, tc := range histories {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testUSDTMarginedFuturesDownloadLink(t, func(t *testing.T, id string) (*USDTMarginedFuturesDownloadLinkResponse, error) {
					t.Helper()
					return e.usdtMarginedFuturesDownloadLink(t.Context(), tc.path, id)
				})
			})
		}
	})
}

func TestUSDTMarginedFuturesAccountIncomeHistory(t *testing.T) {
	t.Parallel()
	_, err := e.USDTMarginedFuturesAccountIncomeHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "USDTMarginedFuturesAccountIncomeHistory must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.USDTMarginedFuturesAccountIncomeHistory(t.Context(), &USDTMarginedFuturesIncomeHistoryRequest{StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "USDTMarginedFuturesAccountIncomeHistory must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.USDTMarginedFuturesAccountIncomeHistory(t.Context(), &USDTMarginedFuturesIncomeHistoryRequest{
		Symbol:     currency.NewBTCUSDT(),
		IncomeType: "REALIZED_PNL",
		StartTime:  startTime,
		EndTime:    endTime,
		Limit:      5,
	})
	require.NoError(t, err, "USDTMarginedFuturesAccountIncomeHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesAccountIncomeHistoryResponse{
			{
				Symbol:        "BTCUSDT",
				IncomeType:    "REALIZED_PNL",
				Income:        -0.375,
				Asset:         currency.USDT,
				Info:          "REALIZED_PNL",
				Time:          types.Time(time.Unix(1744118400, 0)),
				TransactionID: 9689322392,
				TradeID:       "2059192",
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesAccountIncomeHistory should decode every field")
	}
}

func TestUSDTMarginedFuturesGetNotionalAndLeverageBrackets(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.USDTMarginedFuturesGetNotionalAndLeverageBrackets(t.Context(), currency.NewBTCUSDT())
	require.NoError(t, err, "USDTMarginedFuturesGetNotionalAndLeverageBrackets must not error for a symbol")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesNotionalLeverageAndBracketsResponse{
			{
				Symbol:              "BTCUSDT",
				NotionalCoefficient: 1.5,
				Brackets: []USDTMarginedFuturesNotionalBracket{
					{
						Bracket:                1,
						InitialLeverage:        75,
						NotionalCap:            10000,
						NotionalFloor:          5000,
						MaintenanceMarginRatio: 0.0065,
						Cumulative:             0.5,
					},
				},
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesGetNotionalAndLeverageBrackets should decode the single symbol object")
	}
	result, err = e.USDTMarginedFuturesGetNotionalAndLeverageBrackets(t.Context(), currency.EMPTYPAIR)
	require.NoError(t, err, "USDTMarginedFuturesGetNotionalAndLeverageBrackets must not error for every symbol")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesNotionalLeverageAndBracketsResponse{
			{
				Symbol:              "BTCUSDT",
				NotionalCoefficient: 1.5,
				Brackets: []USDTMarginedFuturesNotionalBracket{
					{
						Bracket:                1,
						InitialLeverage:        75,
						NotionalCap:            10000,
						NotionalFloor:          5000,
						MaintenanceMarginRatio: 0.0065,
						Cumulative:             0.5,
					},
				},
			},
			{
				Symbol:              "ETHUSDT",
				NotionalCoefficient: 1.5,
				Brackets: []USDTMarginedFuturesNotionalBracket{
					{
						Bracket:                2,
						InitialLeverage:        50,
						NotionalCap:            50000,
						NotionalFloor:          10000,
						MaintenanceMarginRatio: 0.01,
						Cumulative:             7.5,
					},
				},
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesGetNotionalAndLeverageBrackets should decode every symbol")
		return
	}
	assert.NotEmpty(t, result, "USDTMarginedFuturesGetNotionalAndLeverageBrackets should return brackets")
}

func TestGetUSDTMarginedFuturesUserRateLimits(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetUSDTMarginedFuturesUserRateLimits(t.Context())
	require.NoError(t, err, "GetUSDTMarginedFuturesUserRateLimits must not error")
	if mockTests && !e.HTTPRecording {
		exp := []RateLimitInfoResponse{
			{
				RateLimitType:  "ORDERS",
				Interval:       "SECOND",
				IntervalNumber: 10,
				Limit:          300,
			},
			{
				RateLimitType:  "ORDERS",
				Interval:       "MINUTE",
				IntervalNumber: 1,
				Limit:          1200,
			},
		}
		assert.Equal(t, exp, result, "GetUSDTMarginedFuturesUserRateLimits should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetUSDTMarginedFuturesUserRateLimits should return rate limits")
}

func TestUSDTMarginedFuturesGetCommissionRates(t *testing.T) {
	t.Parallel()
	_, err := e.USDTMarginedFuturesGetCommissionRates(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "USDTMarginedFuturesGetCommissionRates must reject an empty symbol")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.USDTMarginedFuturesGetCommissionRates(t.Context(), currency.NewBTCUSDT())
	require.NoError(t, err, "USDTMarginedFuturesGetCommissionRates must not error")
	if mockTests && !e.HTTPRecording {
		exp := &USDTMarginedFuturesCommissionRateResponse{
			Symbol:                               "BTCUSDT",
			MakerCommissionRate:                  0.0002,
			TakerCommissionRate:                  0.0004,
			RetailPriceImprovementCommissionRate: 0.00005,
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesGetCommissionRates should decode every field")
		return
	}
	assert.Equal(t, "BTCUSDT", result.Symbol, "USDTMarginedFuturesGetCommissionRates should return the requested symbol")
}

func TestGetUSDTMarginedFuturesBasis(t *testing.T) {
	t.Parallel()
	_, err := e.GetUSDTMarginedFuturesBasis(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetUSDTMarginedFuturesBasis must reject a nil request")
	arg := &USDTMarginedFuturesBasisRequest{ContractType: "CURRENT_QUARTER", Period: kline.FifteenMin}
	_, err = e.GetUSDTMarginedFuturesBasis(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetUSDTMarginedFuturesBasis must reject an empty pair")
	arg.Pair = currency.NewBTCUSDT()
	arg.ContractType = ""
	_, err = e.GetUSDTMarginedFuturesBasis(t.Context(), arg)
	require.ErrorIs(t, err, errContractTypeIsRequired, "GetUSDTMarginedFuturesBasis must reject an empty contract type")
	arg.ContractType = "CURRENT_QUARTER"
	arg.Period = 0
	_, err = e.GetUSDTMarginedFuturesBasis(t.Context(), arg)
	require.ErrorIs(t, err, errPeriodRequired, "GetUSDTMarginedFuturesBasis must reject an empty period")
	arg.Period = kline.FifteenMin
	startTime, endTime := getTime()
	arg.StartTime, arg.EndTime = endTime, startTime
	_, err = e.GetUSDTMarginedFuturesBasis(t.Context(), arg)
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetUSDTMarginedFuturesBasis must reject a start time after the end time")
	_, err = new(Exchange).GetUSDTMarginedFuturesBasis(t.Context(), &USDTMarginedFuturesBasisRequest{Pair: currency.NewBTCUSDT(), ContractType: "CURRENT_QUARTER", Period: kline.FifteenMin})
	require.ErrorIs(t, err, currency.ErrPairManagerNotInitialised, "GetUSDTMarginedFuturesBasis must return the error formatting the pair")

	t.Run("sends the period as Binance writes it", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			period kline.Interval
			exp    string
		}{
			{kline.FiveMin, "5m"},
			{kline.FifteenMin, "15m"},
			{kline.ThirtyMin, "30m"},
			{kline.OneHour, "1h"},
			{kline.TwoHour, "2h"},
			{kline.FourHour, "4h"},
			{kline.SixHour, "6h"},
			{kline.TwelveHour, "12h"},
			{kline.OneDay, "1d"},
		} {
			t.Run(tc.exp, func(t *testing.T) {
				t.Parallel()
				ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, "/futures/data/basis", r.URL.Path, "GetUSDTMarginedFuturesBasis should request the basis path")
					assert.Equal(t, url.Values{"pair": {"BTCUSDT"}, "contractType": {"PERPETUAL"}, "period": {tc.exp}}, r.URL.Query(), "GetUSDTMarginedFuturesBasis should send the period as Binance writes it")
					_, err := w.Write([]byte(`[]`))
					assert.NoError(t, err, "Write should not error")
				})
				_, err := ex.GetUSDTMarginedFuturesBasis(t.Context(), &USDTMarginedFuturesBasisRequest{Pair: currency.NewBTCUSDT(), ContractType: ContractTypePerpetual, Period: tc.period})
				assert.NoError(t, err, "GetUSDTMarginedFuturesBasis should not error")
			})
		}
	})

	arg.StartTime, arg.EndTime, arg.Limit = startTime, endTime, 20
	result, err := e.GetUSDTMarginedFuturesBasis(t.Context(), arg)
	require.NoError(t, err, "GetUSDTMarginedFuturesBasis must not error")
	if mockTests && !e.HTTPRecording {
		exp := []BasisInfoResponse{
			{
				IndexPrice:          86002.56086957,
				ContractType:        "CURRENT_QUARTER",
				BasisRate:           0.0108,
				FuturesPrice:        86928.7,
				AnnualisedBasisRate: 0.0493,
				Basis:               926.13913043,
				Pair:                "BTCUSDT",
				Timestamp:           types.Time(time.Unix(1791280800, 0)),
			},
			{
				IndexPrice:          86159.96913043,
				ContractType:        "CURRENT_QUARTER",
				BasisRate:           0.0108,
				FuturesPrice:        87087.9,
				AnnualisedBasisRate: 0.0493,
				Basis:               927.93086957,
				Pair:                "BTCUSDT",
				Timestamp:           types.Time(time.Unix(1791281700, 0)),
			},
		}
		assert.Equal(t, exp, result, "GetUSDTMarginedFuturesBasis should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetUSDTMarginedFuturesBasis should return basis records")
}

func TestUSDTMarginedFuturesServerTime(t *testing.T) {
	t.Parallel()
	result, err := e.USDTMarginedFuturesServerTime(t.Context())
	require.NoError(t, err, "USDTMarginedFuturesServerTime must not error")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, time.UnixMilli(1791283479731), result, "USDTMarginedFuturesServerTime should decode the server time")
		return
	}
	assert.WithinDuration(t, time.Now(), result, time.Minute, "USDTMarginedFuturesServerTime should return the current time")
}

func TestUSDTMarginedFuturesCompositeIndexInfo(t *testing.T) {
	t.Parallel()
	result, err := e.USDTMarginedFuturesCompositeIndexInfo(t.Context(), currency.NewPair(currency.NewCode("SMALL"), currency.USDT))
	require.NoError(t, err, "USDTMarginedFuturesCompositeIndexInfo must not error for a symbol")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesCompositeIndexResponse{
			{
				Symbol:    "SMALLUSDT",
				Time:      types.Time(time.UnixMilli(1791283544001)),
				Component: "baseAsset",
				BaseAssetList: []USDTMarginedFuturesCompositeIndexBaseAsset{
					{
						BaseAsset:          currency.NewCode("1000CAT"),
						QuoteAsset:         currency.USDT,
						WeightInQuantity:   5.42858919,
						WeightInPercentage: 0.01,
					},
					{
						BaseAsset:          currency.NewCode("4"),
						QuoteAsset:         currency.USDT,
						WeightInQuantity:   0.6687129,
						WeightInPercentage: 0.01,
					},
				},
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesCompositeIndexInfo should decode the single symbol object")
	}
	result, err = e.USDTMarginedFuturesCompositeIndexInfo(t.Context(), currency.EMPTYPAIR)
	require.NoError(t, err, "USDTMarginedFuturesCompositeIndexInfo must not error for every symbol")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesCompositeIndexResponse{
			{
				Symbol:    "ALLUSDT",
				Time:      types.Time(time.Unix(1791283499, 0)),
				Component: "baseAsset",
				BaseAssetList: []USDTMarginedFuturesCompositeIndexBaseAsset{
					{
						BaseAsset:          currency.NewCode("0G"),
						QuoteAsset:         currency.USDT,
						WeightInQuantity:   0.0043106,
						WeightInPercentage: 0.00191571,
					},
					{
						BaseAsset:          currency.NewCode("1000000MOG"),
						QuoteAsset:         currency.USDT,
						WeightInQuantity:   0.01101495,
						WeightInPercentage: 0.00191571,
					},
				},
			},
			{
				Symbol:    "BTCDOMUSDT",
				Time:      types.Time(time.Unix(1791283499, 0)),
				Component: "quoteAsset",
				BaseAssetList: []USDTMarginedFuturesCompositeIndexBaseAsset{
					{
						BaseAsset:          currency.BTC,
						QuoteAsset:         currency.NewCode("AAVE"),
						WeightInQuantity:   0.03389094,
						WeightInPercentage: 0.003359,
					},
					{
						BaseAsset:          currency.BTC,
						QuoteAsset:         currency.ADA,
						WeightInQuantity:   0.0001888,
						WeightInPercentage: 0.012384,
					},
				},
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesCompositeIndexInfo should decode every symbol")
		return
	}
	assert.NotEmpty(t, result, "USDTMarginedFuturesCompositeIndexInfo should return composite indexes")
}

func TestUSDTMarginedFuturesCompressedTrades(t *testing.T) {
	t.Parallel()
	_, err := e.USDTMarginedFuturesCompressedTrades(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "USDTMarginedFuturesCompressedTrades must reject a nil request")
	_, err = e.USDTMarginedFuturesCompressedTrades(t.Context(), &USDTMarginedFuturesCompressedTradesRequest{Limit: 5})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "USDTMarginedFuturesCompressedTrades must reject an empty symbol")
	startTime, endTime := getTime(true)
	_, err = e.USDTMarginedFuturesCompressedTrades(t.Context(), &USDTMarginedFuturesCompressedTradesRequest{Symbol: currency.NewBTCUSDT(), StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "USDTMarginedFuturesCompressedTrades must reject a start time after the end time")

	if !mockTests {
		// Binance only serves the last 48 hours, and a window must be shorter than an hour
		endTime = time.Now()
		startTime = endTime.Add(-30 * time.Minute)
	}
	result, err := e.USDTMarginedFuturesCompressedTrades(t.Context(), &USDTMarginedFuturesCompressedTradesRequest{Symbol: currency.NewBTCUSDT(), StartTime: startTime, EndTime: endTime, Limit: 5})
	require.NoError(t, err, "USDTMarginedFuturesCompressedTrades must not error for a time window")
	require.NotEmpty(t, result, "USDTMarginedFuturesCompressedTrades must return trades")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesCompressedTradeResponse{
			{
				AggregateTradeID: 3476467420,
				Price:            86163.1,
				Quantity:         0.009,
				NormalQuantity:   0.009,
				FirstTradeID:     8149539168,
				LastTradeID:      8149539168,
				Timestamp:        types.Time(time.UnixMilli(1791283482175)),
			},
			{
				AggregateTradeID: 3476467421,
				Price:            86163.1,
				Quantity:         0.35,
				NormalQuantity:   0.35,
				FirstTradeID:     8149539169,
				LastTradeID:      8149539175,
				Timestamp:        types.Time(time.UnixMilli(1791283482359)),
				IsBuyerMaker:     true,
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesCompressedTrades should decode every field")
	}
	_, err = e.USDTMarginedFuturesCompressedTrades(t.Context(), &USDTMarginedFuturesCompressedTradesRequest{Symbol: currency.NewBTCUSDT(), FromID: result[0].AggregateTradeID, Limit: 5})
	assert.NoError(t, err, "USDTMarginedFuturesCompressedTrades should not error from a trade ID")
}

func TestGetUSDTMarginedFuturesContinuousKlineData(t *testing.T) {
	t.Parallel()
	_, err := e.GetUSDTMarginedFuturesContinuousKlineData(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetUSDTMarginedFuturesContinuousKlineData must reject a nil request")
	arg := &USDTMarginedFuturesContinuousKlineRequest{ContractType: "PERPETUAL", Interval: kline.OneDay}
	_, err = e.GetUSDTMarginedFuturesContinuousKlineData(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetUSDTMarginedFuturesContinuousKlineData must reject an empty pair")
	arg.Pair = currency.NewBTCUSDT()
	arg.ContractType = ""
	_, err = e.GetUSDTMarginedFuturesContinuousKlineData(t.Context(), arg)
	require.ErrorIs(t, err, errContractTypeIsRequired, "GetUSDTMarginedFuturesContinuousKlineData must reject an empty contract type")
	arg.ContractType = "PERPETUAL"
	arg.Interval = 0
	_, err = e.GetUSDTMarginedFuturesContinuousKlineData(t.Context(), arg)
	require.ErrorIs(t, err, kline.ErrInvalidInterval, "GetUSDTMarginedFuturesContinuousKlineData must reject an empty interval")
	arg.Interval = kline.OneDay
	startTime, endTime := getTime()
	arg.StartTime, arg.EndTime = endTime, startTime
	_, err = e.GetUSDTMarginedFuturesContinuousKlineData(t.Context(), arg)
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetUSDTMarginedFuturesContinuousKlineData must reject a start time after the end time")

	arg.StartTime, arg.EndTime, arg.Limit = startTime, endTime, 10
	result, err := e.GetUSDTMarginedFuturesContinuousKlineData(t.Context(), arg)
	require.NoError(t, err, "GetUSDTMarginedFuturesContinuousKlineData must not error")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesKlineResponse{
			{
				OpenTime:                 types.Time(time.Unix(1744156800, 0)),
				Open:                     76298,
				High:                     83554.9,
				Low:                      74578.5,
				Close:                    82588,
				Volume:                   560649.862,
				CloseTime:                types.Time(time.UnixMilli(1744243199999)),
				QuoteAssetVolume:         44072322884.0975,
				NumberOfTrades:           8799174,
				TakerBuyBaseAssetVolume:  279060.371,
				TakerBuyQuoteAssetVolume: 21941548090.1517,
			},
		}
		assert.Equal(t, exp, result, "GetUSDTMarginedFuturesContinuousKlineData should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetUSDTMarginedFuturesContinuousKlineData should return klines")
}

func TestUSDTMarginedFuturesExchangeInfo(t *testing.T) {
	t.Parallel()
	result, err := e.USDTMarginedFuturesExchangeInfo(t.Context())
	require.NoError(t, err, "USDTMarginedFuturesExchangeInfo must not error")
	if mockTests && !e.HTTPRecording {
		exp := &USDTMarginedFuturesExchangeInfoResponse{
			Timezone:    "UTC",
			ServerTime:  types.Time(time.UnixMilli(1791278101115)),
			FuturesType: "U_MARGINED",
			RateLimits: []RateLimitInfoResponse{
				{
					RateLimitType:  "REQUEST_WEIGHT",
					Interval:       "MINUTE",
					IntervalNumber: 1,
					Limit:          2400,
				},
				{
					RateLimitType:  "ORDERS",
					Interval:       "MINUTE",
					IntervalNumber: 1,
					Limit:          1200,
				},
				{
					RateLimitType:  "ORDERS",
					Interval:       "SECOND",
					IntervalNumber: 10,
					Limit:          300,
				},
			},
			ExchangeFilters: []string{},
			Assets: []USDTMarginedFuturesExchangeInfoAsset{
				{
					Asset:             currency.USDT,
					MarginAvailable:   true,
					AutoAssetExchange: -10000,
				},
				{
					Asset:             currency.BTC,
					MarginAvailable:   true,
					AutoAssetExchange: -0.1,
				},
			},
			Symbols: []USDTMarginedFuturesSymbolInfo{
				{
					Symbol:                   "BTCUSDT",
					Pair:                     "BTCUSDT",
					ContractType:             "PERPETUAL",
					DeliveryDate:             types.Time(time.Unix(4133404800, 0)),
					OnboardDate:              types.Time(time.Unix(1567965300, 0)),
					Status:                   "TRADING",
					MaintenanceMarginPercent: 2.5,
					RequiredMarginPercent:    5,
					BaseAsset:                currency.BTC,
					QuoteAsset:               currency.USDT,
					MarginAsset:              currency.USDT,
					PricePrecision:           2,
					QuantityPrecision:        3,
					BaseAssetPrecision:       8,
					QuotePrecision:           8,
					UnderlyingType:           "COIN",
					UnderlyingSubType: []string{
						"PoW",
						"Crypto",
					},
					TriggerProtect:    0.05,
					LiquidationFee:    0.0125,
					MarketTakeBound:   0.05,
					MaxMoveOrderLimit: 10000,
					Filters: []USDTMarginedFuturesSymbolFilter{
						{
							FilterType: "PRICE_FILTER",
							MinPrice:   556.8,
							MaxPrice:   4529764,
							TickSize:   0.1,
						},
						{
							FilterType:  "LOT_SIZE",
							MinQuantity: 0.001,
							MaxQuantity: 1000,
							StepSize:    0.001,
						},
						{
							FilterType:  "MARKET_LOT_SIZE",
							MinQuantity: 0.001,
							MaxQuantity: 120,
							StepSize:    0.001,
						},
						{
							FilterType: "MAX_NUM_ORDERS",
							Limit:      200,
						},
						{
							FilterType: "MIN_NOTIONAL",
							Notional:   50,
						},
						{
							FilterType:        "PERCENT_PRICE",
							MultiplierUp:      1.05,
							MultiplierDown:    0.95,
							MultiplierDecimal: 4,
						},
						{
							FilterType:          "POSITION_RISK_CONTROL",
							PositionControlSide: "BOTH",
						},
					},
					OrderTypes: []OrderType{
						"LIMIT",
						"MARKET",
						"STOP",
						"STOP_MARKET",
						"TAKE_PROFIT",
						"TAKE_PROFIT_MARKET",
						"TRAILING_STOP_MARKET",
					},
					TimeInForce: []TimeInForce{
						"GTC",
						"IOC",
						"FOK",
						"GTX",
						"GTD",
					},
					PermissionSets: []string{
						"GRID",
						"COPY",
						"DCA",
						"PSB",
					},
				},
				{
					Symbol:                   "BTCUSDT_261225",
					Pair:                     "BTCUSDT",
					ContractType:             "CURRENT_QUARTER",
					DeliveryDate:             types.Time(time.Unix(1798185600, 0)),
					OnboardDate:              types.Time(time.Unix(1782460800, 0)),
					Status:                   "TRADING",
					MaintenanceMarginPercent: 2.5,
					RequiredMarginPercent:    5,
					BaseAsset:                currency.BTC,
					QuoteAsset:               currency.USDT,
					MarginAsset:              currency.USDT,
					PricePrecision:           1,
					QuantityPrecision:        3,
					BaseAssetPrecision:       8,
					QuotePrecision:           8,
					UnderlyingType:           "COIN",
					UnderlyingSubType:        []string{},
					TriggerProtect:           0.05,
					LiquidationFee:           0.0125,
					MarketTakeBound:          0.05,
					MaxMoveOrderLimit:        10000,
					Filters: []USDTMarginedFuturesSymbolFilter{
						{
							FilterType: "PRICE_FILTER",
							MinPrice:   576.3,
							MaxPrice:   1000000,
							TickSize:   0.1,
						},
						{
							FilterType:  "LOT_SIZE",
							MinQuantity: 0.001,
							MaxQuantity: 500,
							StepSize:    0.001,
						},
						{
							FilterType:  "MARKET_LOT_SIZE",
							MinQuantity: 0.001,
							MaxQuantity: 1,
							StepSize:    0.001,
						},
						{
							FilterType: "MAX_NUM_ORDERS",
							Limit:      200,
						},
						{
							FilterType: "MIN_NOTIONAL",
							Notional:   5,
						},
						{
							FilterType:        "PERCENT_PRICE",
							MultiplierUp:      1.05,
							MultiplierDown:    0.95,
							MultiplierDecimal: 4,
						},
						{
							FilterType:          "POSITION_RISK_CONTROL",
							PositionControlSide: "BOTH",
						},
					},
					OrderTypes: []OrderType{
						"LIMIT",
						"MARKET",
						"STOP",
						"STOP_MARKET",
						"TAKE_PROFIT",
						"TAKE_PROFIT_MARKET",
						"TRAILING_STOP_MARKET",
					},
					TimeInForce: []TimeInForce{
						"GTC",
						"IOC",
						"FOK",
						"GTX",
						"GTD",
					},
					PermissionSets: []string{
						"GRID",
						"COPY",
						"DCA",
					},
				},
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesExchangeInfo should decode every field")
		return
	}
	assert.NotEmpty(t, result.Symbols, "USDTMarginedFuturesExchangeInfo should return symbols")
}

func TestUSDTMarginedFuturesGetFundingHistory(t *testing.T) {
	t.Parallel()
	startTime, endTime := getTime()
	_, err := e.USDTMarginedFuturesGetFundingHistory(t.Context(), currency.NewBTCUSDT(), endTime, startTime, 1000)
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "USDTMarginedFuturesGetFundingHistory must reject a start time after the end time")

	for _, tc := range []struct {
		limit   uint64
		query   string
		drawsOn request.EndpointLimit
	}{
		{0, "symbol=BTCUSDT", usdtMarginedFuturesFundingRateHistoryRate},
		{1, "limit=1&symbol=BTCUSDT", usdtMarginedFuturesFundingRateHistoryRate},
		{200, "limit=200&symbol=BTCUSDT", usdtMarginedFuturesFundingRateHistoryRate},
		{201, "limit=201&symbol=BTCUSDT", usdtMarginedFuturesLargeFundingRateHistoryRate},
		{1000, "limit=1000&symbol=BTCUSDT", usdtMarginedFuturesLargeFundingRateHistoryRate},
	} {
		t.Run("rate limit of "+strconv.FormatUint(tc.limit, 10)+" records", func(t *testing.T) {
			t.Parallel()
			ex, sent := newExactRequestsExchange(t, exactRequest{"GET fapi.test/fapi/v1/fundingRate?" + tc.query, "[]"})
			limitRequestsTo(t, ex, tc.drawsOn)
			_, err := ex.USDTMarginedFuturesGetFundingHistory(t.Context(), currency.NewBTCUSDT(), time.Time{}, time.Time{}, tc.limit)
			assert.NoError(t, err, "USDTMarginedFuturesGetFundingHistory should draw on its size's rate limit")
			assert.Equal(t, 1, sent(), "USDTMarginedFuturesGetFundingHistory should send one request")
		})
	}

	result, err := e.USDTMarginedFuturesGetFundingHistory(t.Context(), currency.NewBTCUSDT(), startTime, endTime, 1000)
	require.NoError(t, err, "USDTMarginedFuturesGetFundingHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := []FundingRateHistoryResponse{
			{
				Symbol:      "BTCUSDT",
				FundingRate: 0.00003134,
				FundingTime: types.Time(time.Unix(1744128000, 0)),
				MarkPrice:   78462.8292963,
				RateType:    "Regular",
			},
			{
				Symbol:      "BTCUSDT",
				FundingRate: 0.00009568,
				FundingTime: types.Time(time.Unix(1744156800, 0)),
				MarkPrice:   76297.9,
				RateType:    "Regular",
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesGetFundingHistory should decode every field")
		return
	}
	assert.NotEmpty(t, result, "USDTMarginedFuturesGetFundingHistory should return funding rates")
}

func TestUSDTMarginedFuturesGetFundingRateInfo(t *testing.T) {
	t.Parallel()
	result, err := e.USDTMarginedFuturesGetFundingRateInfo(t.Context())
	require.NoError(t, err, "USDTMarginedFuturesGetFundingRateInfo must not error")
	if mockTests && !e.HTTPRecording {
		exp := []FundingRateInfoResponse{
			{
				Symbol:                   "GTCUSDT",
				AdjustedFundingRateCap:   0.02,
				AdjustedFundingRateFloor: -0.02,
				FundingIntervalHours:     8,
				UpdateTime:               types.Time(time.UnixMilli(1758377721362)),
			},
			{
				Symbol:                   "TRXUSDT",
				AdjustedFundingRateCap:   0.004875,
				AdjustedFundingRateFloor: -0.004875,
				FundingIntervalHours:     8,
				Disclaimer:               true,
				UpdateTime:               types.Time(time.UnixMilli(1758377721362)),
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesGetFundingRateInfo should decode every field")
		return
	}
	assert.NotEmpty(t, result, "USDTMarginedFuturesGetFundingRateInfo should return funding rate info")
}

func TestGetUSDTMarginedFuturesIndexPriceKlineCandlesticks(t *testing.T) {
	t.Parallel()
	_, err := e.GetUSDTMarginedFuturesIndexPriceKlineCandlesticks(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetUSDTMarginedFuturesIndexPriceKlineCandlesticks must reject a nil request")
	arg := &USDTMarginedFuturesIndexPriceKlineRequest{Interval: kline.OneDay}
	_, err = e.GetUSDTMarginedFuturesIndexPriceKlineCandlesticks(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetUSDTMarginedFuturesIndexPriceKlineCandlesticks must reject an empty pair")
	arg.Pair = currency.NewBTCUSDT()
	arg.Interval = 0
	_, err = e.GetUSDTMarginedFuturesIndexPriceKlineCandlesticks(t.Context(), arg)
	require.ErrorIs(t, err, kline.ErrInvalidInterval, "GetUSDTMarginedFuturesIndexPriceKlineCandlesticks must reject an empty interval")
	arg.Interval = kline.OneDay
	startTime, endTime := getTime()
	arg.StartTime, arg.EndTime = endTime, startTime
	_, err = e.GetUSDTMarginedFuturesIndexPriceKlineCandlesticks(t.Context(), arg)
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetUSDTMarginedFuturesIndexPriceKlineCandlesticks must reject a start time after the end time")

	arg.StartTime, arg.EndTime, arg.Limit = startTime, endTime, 100
	result, err := e.GetUSDTMarginedFuturesIndexPriceKlineCandlesticks(t.Context(), arg)
	require.NoError(t, err, "GetUSDTMarginedFuturesIndexPriceKlineCandlesticks must not error")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesPriceKlineResponse{
			{
				OpenTime:  types.Time(time.Unix(1744156800, 0)),
				Open:      76322.968,
				High:      83567.47466667,
				Low:       74626.60222222,
				Close:     82611.44511111,
				CloseTime: types.Time(time.UnixMilli(1744243199999)),
			},
		}
		assert.Equal(t, exp, result, "GetUSDTMarginedFuturesIndexPriceKlineCandlesticks should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetUSDTMarginedFuturesIndexPriceKlineCandlesticks should return klines")
}

func TestUSDTMarginedFuturesKlineData(t *testing.T) {
	t.Parallel()
	_, err := e.USDTMarginedFuturesKlineData(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "USDTMarginedFuturesKlineData must reject a nil request")
	_, err = e.USDTMarginedFuturesKlineData(t.Context(), &USDTMarginedFuturesKlineRequest{Interval: kline.OneDay, Limit: 5})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "USDTMarginedFuturesKlineData must reject an empty symbol")
	_, err = e.USDTMarginedFuturesKlineData(t.Context(), &USDTMarginedFuturesKlineRequest{Symbol: currency.NewBTCUSDT(), Limit: 5})
	require.ErrorIs(t, err, kline.ErrInvalidInterval, "USDTMarginedFuturesKlineData must reject an empty interval")
	startTime, endTime := getTime()
	_, err = e.USDTMarginedFuturesKlineData(t.Context(), &USDTMarginedFuturesKlineRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.FiveMin, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "USDTMarginedFuturesKlineData must reject a start time after the end time")

	result, err := e.USDTMarginedFuturesKlineData(t.Context(), &USDTMarginedFuturesKlineRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.OneDay, StartTime: startTime, EndTime: endTime, Limit: 5})
	require.NoError(t, err, "USDTMarginedFuturesKlineData must not error for a limit")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesKlineResponse{
			{
				OpenTime:                 types.Time(time.Unix(1744156800, 0)),
				Open:                     76298,
				High:                     83554.9,
				Low:                      74578.5,
				Close:                    82588,
				Volume:                   560649.862,
				CloseTime:                types.Time(time.UnixMilli(1744243199999)),
				QuoteAssetVolume:         44072322884.0975,
				NumberOfTrades:           8799174,
				TakerBuyBaseAssetVolume:  279060.371,
				TakerBuyQuoteAssetVolume: 21941548090.1517,
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesKlineData should decode every field")
	}
	result, err = e.USDTMarginedFuturesKlineData(t.Context(), &USDTMarginedFuturesKlineRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.FiveMin, StartTime: startTime, EndTime: endTime})
	require.NoError(t, err, "USDTMarginedFuturesKlineData must not error without a limit")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesKlineResponse{
			{
				OpenTime:                 types.Time(time.Unix(1744104000, 0)),
				Open:                     78966.3,
				High:                     79061.6,
				Low:                      78964.1,
				Close:                    79014.4,
				Volume:                   324.734,
				CloseTime:                types.Time(time.UnixMilli(1744104299999)),
				QuoteAssetVolume:         25659455.7241,
				NumberOfTrades:           9663,
				TakerBuyBaseAssetVolume:  167.358,
				TakerBuyQuoteAssetVolume: 13223691.0953,
			},
			{
				OpenTime:                 types.Time(time.Unix(1744104300, 0)),
				Open:                     79014.3,
				High:                     79014.3,
				Low:                      78841.6,
				Close:                    78848.6,
				Volume:                   731.011,
				CloseTime:                types.Time(time.UnixMilli(1744104599999)),
				QuoteAssetVolume:         57669955.9255,
				NumberOfTrades:           13569,
				TakerBuyBaseAssetVolume:  299.749,
				TakerBuyQuoteAssetVolume: 23646539.9461,
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesKlineData should decode every field without a limit")
		return
	}
	assert.NotEmpty(t, result, "USDTMarginedFuturesKlineData should return klines")
}

func TestUSDTMarginedFuturesSymbolKlineData(t *testing.T) {
	t.Parallel()
	startTime, endTime := getTime()
	refusing, _ := newCancelStepsExchange(t, nil)
	for _, tc := range []struct {
		name string
		ex   *Exchange
		arg  *USDTMarginedFuturesKlineRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "empty symbol", arg: &USDTMarginedFuturesKlineRequest{Interval: kline.OneDay}, err: currency.ErrCurrencyPairEmpty},
		{name: "symbol without a pair format", ex: new(Exchange), arg: &USDTMarginedFuturesKlineRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.OneDay}, err: currency.ErrPairManagerNotInitialised},
		{name: "empty interval", arg: &USDTMarginedFuturesKlineRequest{Symbol: currency.NewBTCUSDT()}, err: kline.ErrInvalidInterval},
		{name: "start time after the end time", arg: &USDTMarginedFuturesKlineRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.OneDay, StartTime: endTime, EndTime: startTime}, err: common.ErrStartAfterEnd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var result []USDTMarginedFuturesKlineResponse
			err := cmp.Or(tc.ex, refusing).usdtMarginedFuturesSymbolKlineData(t.Context(), "/fapi/v1/klines", tc.arg, &result)
			require.ErrorIs(t, err, tc.err, "usdtMarginedFuturesSymbolKlineData must return the expected error")
			assert.Nil(t, result, "usdtMarginedFuturesSymbolKlineData should decode no klines")
		})
	}

	const (
		klinesReply             = `[[1744156800000,"76298.00","83554.90","74578.50","82588.00","560649.862",1744243199999,"44072322884.09750",8799174,"279060.371","21941548090.15170","0"]]`
		markPriceKlinesReply    = `[[1744156800000,"76297.90000000","83553.40000000","74588.10000000","82587.90000000","0",1744243199999,"0",86398,"0","0","0"]]`
		premiumIndexKlinesReply = `[[1744156800000,"-0.00032714","0.00180625","-0.00253650","-0.00028604","0",1744243199999,"0",17279,"0","0","0"]]`
	)
	klines := &[]USDTMarginedFuturesKlineResponse{
		{
			OpenTime:                 types.Time(time.Unix(1744156800, 0)),
			Open:                     76298,
			High:                     83554.9,
			Low:                      74578.5,
			Close:                    82588,
			Volume:                   560649.862,
			CloseTime:                types.Time(time.UnixMilli(1744243199999)),
			QuoteAssetVolume:         44072322884.0975,
			NumberOfTrades:           8799174,
			TakerBuyBaseAssetVolume:  279060.371,
			TakerBuyQuoteAssetVolume: 21941548090.1517,
		},
	}
	markPriceKlines := &[]USDTMarginedFuturesPriceKlineResponse{
		{
			OpenTime:  types.Time(time.Unix(1744156800, 0)),
			Open:      76297.9,
			High:      83553.4,
			Low:       74588.1,
			Close:     82587.9,
			CloseTime: types.Time(time.UnixMilli(1744243199999)),
		},
	}
	premiumIndexKlines := &[]USDTMarginedFuturesPriceKlineResponse{
		{
			OpenTime:  types.Time(time.Unix(1744156800, 0)),
			Open:      -0.00032714,
			High:      0.00180625,
			Low:       -0.0025365,
			Close:     -0.00028604,
			CloseTime: types.Time(time.UnixMilli(1744243199999)),
		},
	}
	newKlines := func() any { return new([]USDTMarginedFuturesKlineResponse) }
	newPriceKlines := func() any { return new([]USDTMarginedFuturesPriceKlineResponse) }
	symbol := currency.NewPairWithDelimiter("btc", "usdt", currency.DashDelimiter)
	for _, tc := range []struct {
		name      string
		path      string
		arg       *USDTMarginedFuturesKlineRequest
		params    map[string]string
		drawsOn   request.EndpointLimit
		reply     string
		newResult func() any
		exp       any
	}{
		{
			name:      "klines with every parameter",
			path:      "/fapi/v1/klines",
			arg:       &USDTMarginedFuturesKlineRequest{Symbol: symbol, Interval: kline.OneDay, StartTime: time.UnixMilli(1744103854944), EndTime: time.UnixMilli(1744190254944), Limit: 5},
			params:    map[string]string{"symbol": "BTCUSDT", "interval": "1d", "startTime": "1744103854944", "endTime": "1744190254944", "limit": "5"},
			drawsOn:   usdtMarginedFuturesKline100Rate,
			reply:     klinesReply,
			newResult: newKlines,
			exp:       klines,
		},
		{
			name:      "klines for a symbol and interval alone",
			path:      "/fapi/v1/klines",
			arg:       &USDTMarginedFuturesKlineRequest{Symbol: symbol, Interval: kline.OneDay},
			params:    map[string]string{"symbol": "BTCUSDT", "interval": "1d", "startTime": "", "endTime": "", "limit": ""},
			drawsOn:   usdtMarginedFuturesKline1000Rate,
			reply:     klinesReply,
			newResult: newKlines,
			exp:       klines,
		},
		{
			name:      "klines with a limit alone",
			path:      "/fapi/v1/klines",
			arg:       &USDTMarginedFuturesKlineRequest{Symbol: symbol, Interval: kline.OneDay, Limit: 5},
			params:    map[string]string{"symbol": "BTCUSDT", "interval": "1d", "startTime": "", "endTime": "", "limit": "5"},
			drawsOn:   usdtMarginedFuturesKline100Rate,
			reply:     klinesReply,
			newResult: newKlines,
			exp:       klines,
		},
		{
			name:      "klines with a limit above the default",
			path:      "/fapi/v1/klines",
			arg:       &USDTMarginedFuturesKlineRequest{Symbol: symbol, Interval: kline.OneDay, Limit: 1000},
			params:    map[string]string{"symbol": "BTCUSDT", "interval": "1d", "startTime": "", "endTime": "", "limit": "1000"},
			drawsOn:   usdtMarginedFuturesKline1000Rate,
			reply:     klinesReply,
			newResult: newKlines,
			exp:       klines,
		},
		{
			name:      "klines from a start time alone",
			path:      "/fapi/v1/klines",
			arg:       &USDTMarginedFuturesKlineRequest{Symbol: symbol, Interval: kline.OneDay, StartTime: time.UnixMilli(1744103854944)},
			params:    map[string]string{"symbol": "BTCUSDT", "interval": "1d", "startTime": "1744103854944", "endTime": "", "limit": ""},
			drawsOn:   usdtMarginedFuturesKline1000Rate,
			reply:     klinesReply,
			newResult: newKlines,
			exp:       klines,
		},
		{
			name:      "klines to an end time alone",
			path:      "/fapi/v1/klines",
			arg:       &USDTMarginedFuturesKlineRequest{Symbol: symbol, Interval: kline.OneDay, EndTime: time.UnixMilli(1744190254944)},
			params:    map[string]string{"symbol": "BTCUSDT", "interval": "1d", "startTime": "", "endTime": "1744190254944", "limit": ""},
			drawsOn:   usdtMarginedFuturesKline1000Rate,
			reply:     klinesReply,
			newResult: newKlines,
			exp:       klines,
		},
		{
			name:      "klines for a delivery contract",
			path:      "/fapi/v1/klines",
			arg:       &USDTMarginedFuturesKlineRequest{Symbol: currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("261225")), Interval: kline.OneDay},
			params:    map[string]string{"symbol": "BTCUSDT_261225", "pair": "", "interval": "1d", "startTime": "", "endTime": "", "limit": ""},
			drawsOn:   usdtMarginedFuturesKline1000Rate,
			reply:     klinesReply,
			newResult: newKlines,
			exp:       klines,
		},
		{
			name:      "mark price klines",
			path:      "/fapi/v1/markPriceKlines",
			arg:       &USDTMarginedFuturesKlineRequest{Symbol: symbol, Interval: kline.OneDay, StartTime: time.UnixMilli(1744103854944), EndTime: time.UnixMilli(1744190254944), Limit: 10},
			params:    map[string]string{"symbol": "BTCUSDT", "interval": "1d", "startTime": "1744103854944", "endTime": "1744190254944", "limit": "10"},
			drawsOn:   usdtMarginedFuturesKline100Rate,
			reply:     markPriceKlinesReply,
			newResult: newPriceKlines,
			exp:       markPriceKlines,
		},
		{
			name:      "mark price klines for a delivery contract",
			path:      "/fapi/v1/markPriceKlines",
			arg:       &USDTMarginedFuturesKlineRequest{Symbol: currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("261225")), Interval: kline.OneDay},
			params:    map[string]string{"symbol": "BTCUSDT_261225", "pair": "", "interval": "1d", "startTime": "", "endTime": "", "limit": ""},
			drawsOn:   usdtMarginedFuturesKline1000Rate,
			reply:     markPriceKlinesReply,
			newResult: newPriceKlines,
			exp:       markPriceKlines,
		},
		{
			name:      "premium index klines",
			path:      "/fapi/v1/premiumIndexKlines",
			arg:       &USDTMarginedFuturesKlineRequest{Symbol: symbol, Interval: kline.OneDay, StartTime: time.UnixMilli(1744103854944), EndTime: time.UnixMilli(1744190254944), Limit: 10},
			params:    map[string]string{"symbol": "BTCUSDT", "interval": "1d", "startTime": "1744103854944", "endTime": "1744190254944", "limit": "10"},
			drawsOn:   usdtMarginedFuturesKline100Rate,
			reply:     premiumIndexKlinesReply,
			newResult: newPriceKlines,
			exp:       premiumIndexKlines,
		},
		{
			name:      "premium index klines for a delivery contract",
			path:      "/fapi/v1/premiumIndexKlines",
			arg:       &USDTMarginedFuturesKlineRequest{Symbol: currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("261225")), Interval: kline.OneDay},
			params:    map[string]string{"symbol": "BTCUSDT_261225", "pair": "", "interval": "1d", "startTime": "", "endTime": "", "limit": ""},
			drawsOn:   usdtMarginedFuturesKline1000Rate,
			reply:     premiumIndexKlinesReply,
			newResult: newPriceKlines,
			exp:       premiumIndexKlines,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newCancelStepsExchange(t, []cancelStep{{http.MethodGet, tc.path, tc.params, tc.reply}})
			limitRequestsTo(t, ex, tc.drawsOn)
			result := tc.newResult()
			require.NoError(t, ex.usdtMarginedFuturesSymbolKlineData(t.Context(), tc.path, tc.arg, result), "usdtMarginedFuturesSymbolKlineData must not error")
			assert.Equal(t, tc.exp, result, "usdtMarginedFuturesSymbolKlineData should decode the klines")
			assert.Equal(t, 1, sent(), "usdtMarginedFuturesSymbolKlineData should send one request")
		})
	}
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name      string
			path      string
			limit     uint64
			newResult func() any
			exp       any
		}{
			{"klines", "/fapi/v1/klines", 5, newKlines, klines},
			{"mark price klines", "/fapi/v1/markPriceKlines", 10, newPriceKlines, markPriceKlines},
			{"premium index klines", "/fapi/v1/premiumIndexKlines", 10, newPriceKlines, premiumIndexKlines},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				result := tc.newResult()
				err := e.usdtMarginedFuturesSymbolKlineData(t.Context(), tc.path, &USDTMarginedFuturesKlineRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.OneDay, StartTime: startTime, EndTime: endTime, Limit: tc.limit}, result)
				require.NoError(t, err, "usdtMarginedFuturesSymbolKlineData must not error")
				if mockTests && !e.HTTPRecording {
					assert.Equal(t, tc.exp, result, "usdtMarginedFuturesSymbolKlineData should decode every field")
					return
				}
				assert.NotEmpty(t, result, "usdtMarginedFuturesSymbolKlineData should return klines")
			})
		}
	})
}

func TestSendUSDTMarginedFuturesKlineRequest(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1744103854944), time.UnixMilli(1744190254945)
	for _, tc := range []struct {
		name       string
		interval   kline.Interval
		start, end time.Time
		err        error
	}{
		{"empty interval", 0, startTime, endTime, kline.ErrInvalidInterval},
		{"start time after the end time", kline.OneMin, endTime, startTime, common.ErrStartAfterEnd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newExactRequestsExchange(t)
			var result []USDTMarginedFuturesKlineResponse
			err := ex.sendUSDTMarginedFuturesKlineRequest(t.Context(), "/fapi/v1/klines", url.Values{"symbol": {"BTCUSDT"}}, tc.interval, tc.start, tc.end, 0, &result)
			require.ErrorIs(t, err, tc.err, "sendUSDTMarginedFuturesKlineRequest must return the expected error")
			assert.Nil(t, result, "sendUSDTMarginedFuturesKlineRequest should decode no klines")
			assert.Zero(t, sent(), "sendUSDTMarginedFuturesKlineRequest should send nothing")
		})
	}

	// Listed with the later kline first, so that sorting the reply changes it
	const reply = `[[1744104300000,"79014.30","79014.30","78841.60","78848.60","731.011",1744104599999,"57669955.92550",13569,"299.749","23646539.94610","0"],` +
		`[1744104000000,"78966.30","79061.60","78964.10","79014.40","324.734",1744104299999,"25659455.72410",9663,"167.358","13223691.09530","0"]]`
	exp := []USDTMarginedFuturesKlineResponse{
		{
			OpenTime: types.Time(time.UnixMilli(1744104300000)), Open: 79014.3, High: 79014.3, Low: 78841.6, Close: 78848.6, Volume: 731.011,
			CloseTime: types.Time(time.UnixMilli(1744104599999)), QuoteAssetVolume: 57669955.9255, NumberOfTrades: 13569,
			TakerBuyBaseAssetVolume: 299.749, TakerBuyQuoteAssetVolume: 23646539.9461,
		},
		{
			OpenTime: types.Time(time.UnixMilli(1744104000000)), Open: 78966.3, High: 79061.6, Low: 78964.1, Close: 79014.4, Volume: 324.734,
			CloseTime: types.Time(time.UnixMilli(1744104299999)), QuoteAssetVolume: 25659455.7241, NumberOfTrades: 9663,
			TakerBuyBaseAssetVolume: 167.358, TakerBuyQuoteAssetVolume: 13223691.0953,
		},
	}
	for _, tc := range []struct {
		name, path string
		instrument url.Values
		interval   kline.Interval
		start, end time.Time
		limit      uint64
		drawsOn    request.EndpointLimit
		query      string
	}{
		{"a symbol's by interval alone", "/fapi/v1/klines", url.Values{"symbol": {"BTCUSDT"}}, kline.OneMin, time.Time{}, time.Time{}, 0, usdtMarginedFuturesKline1000Rate, "interval=1m&symbol=BTCUSDT"},
		{"a symbol's by month", "/fapi/v1/klines", url.Values{"symbol": {"BTCUSDT"}}, kline.OneMonth, time.Time{}, time.Time{}, 1, usdtMarginedFuturesKline100Rate, "interval=1M&limit=1&symbol=BTCUSDT"},
		{"a pair's between two times", "/fapi/v1/indexPriceKlines", url.Values{"pair": {"BTCUSDT"}}, kline.FiveMin, startTime, endTime, 499, usdtMarginedFuturesKline500Rate, "endTime=1744190254945&interval=5m&limit=499&pair=BTCUSDT&startTime=1744103854944"},
		{"a contract's since a time", "/fapi/v1/continuousKlines", url.Values{"pair": {"BTCUSDT"}, "contractType": {"PERPETUAL"}}, kline.OneDay, startTime, time.Time{}, 1000, usdtMarginedFuturesKline1000Rate, "contractType=PERPETUAL&interval=1d&limit=1000&pair=BTCUSDT&startTime=1744103854944"},
		{"a contract's until a time", "/fapi/v1/continuousKlines", url.Values{"pair": {"BTCUSDT"}, "contractType": {"CURRENT_QUARTER"}}, kline.OneHour, time.Time{}, endTime, 1500, usdtMarginedFuturesKlineMaxRate, "contractType=CURRENT_QUARTER&endTime=1744190254945&interval=1h&limit=1500&pair=BTCUSDT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newExactRequestsExchange(t, exactRequest{"GET fapi.test" + tc.path + "?" + tc.query, reply})
			limitRequestsTo(t, ex, tc.drawsOn)
			var result []USDTMarginedFuturesKlineResponse
			require.NoError(t, ex.sendUSDTMarginedFuturesKlineRequest(t.Context(), tc.path, tc.instrument, tc.interval, tc.start, tc.end, tc.limit, &result), "sendUSDTMarginedFuturesKlineRequest must not error")
			assert.Equal(t, exp, result, "sendUSDTMarginedFuturesKlineRequest should decode each kline in the order sent")
			assert.Equal(t, 1, sent(), "sendUSDTMarginedFuturesKlineRequest should send one request")
		})
	}
	t.Run("a request refused for its symbol", func(t *testing.T) {
		t.Parallel()
		ex, _ := newExactRequestsExchange(t, exactRequest{"GET fapi.test/fapi/v1/klines?interval=1m&symbol=BTCUSDT", `{"code":-1121,"msg":"Invalid symbol."}`})
		var result []USDTMarginedFuturesKlineResponse
		err := ex.sendUSDTMarginedFuturesKlineRequest(t.Context(), "/fapi/v1/klines", url.Values{"symbol": {"BTCUSDT"}}, kline.OneMin, time.Time{}, time.Time{}, 0, &result)
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "sendUSDTMarginedFuturesKlineRequest must return the refusal")
		assert.Equal(t, &APIError{Code: -1121, Message: "Invalid symbol."}, apiErr, "sendUSDTMarginedFuturesKlineRequest should return the refusal as sent")
		assert.ErrorIs(t, err, request.ErrBadStatus, "sendUSDTMarginedFuturesKlineRequest should return the refusal's HTTP status")
		assert.Nil(t, result, "sendUSDTMarginedFuturesKlineRequest should decode no klines")
	})

	t.Run("mocked or live", func(t *testing.T) {
		t.Parallel()
		start, end := getTime()
		var result []USDTMarginedFuturesKlineResponse
		err := e.sendUSDTMarginedFuturesKlineRequest(t.Context(), "/fapi/v1/klines", url.Values{"symbol": {"BTCUSDT"}}, kline.OneDay, start, end, 5, &result)
		require.NoError(t, err, "sendUSDTMarginedFuturesKlineRequest must not error")
		if mockTests && !e.HTTPRecording {
			assert.Equal(t, []USDTMarginedFuturesKlineResponse{{
				OpenTime: types.Time(time.UnixMilli(1744156800000)), Open: 76298, High: 83554.9, Low: 74578.5, Close: 82588, Volume: 560649.862,
				CloseTime: types.Time(time.UnixMilli(1744243199999)), QuoteAssetVolume: 44072322884.0975, NumberOfTrades: 8799174,
				TakerBuyBaseAssetVolume: 279060.371, TakerBuyQuoteAssetVolume: 21941548090.1517,
			}}, result, "sendUSDTMarginedFuturesKlineRequest should decode every field")
			return
		}
		assert.NotEmpty(t, result, "sendUSDTMarginedFuturesKlineRequest should return klines")
	})
}

func TestUSDTMarginedFuturesGlobalLongShortRatio(t *testing.T) {
	t.Parallel()
	testUSDTMarginedFuturesDataValidation(t, e.USDTMarginedFuturesGlobalLongShortRatio)
	startTime, endTime := getTime()
	result, err := e.USDTMarginedFuturesGlobalLongShortRatio(t.Context(), &USDTMarginedFuturesDataRequest{Symbol: currency.NewBTCUSDT(), Period: kline.FiveMin, StartTime: startTime, EndTime: endTime, Limit: 3})
	require.NoError(t, err, "USDTMarginedFuturesGlobalLongShortRatio must not error")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesLongShortRatioResponse{
			{
				Symbol:         "BTCUSDT",
				LongShortRatio: 1.0593,
				LongAccount:    0.5144,
				ShortAccount:   0.4856,
				Timestamp:      types.Time(time.Unix(1791282900, 0)),
			},
			{
				Symbol:         "BTCUSDT",
				LongShortRatio: 1.0563,
				LongAccount:    0.5137,
				ShortAccount:   0.4863,
				Timestamp:      types.Time(time.Unix(1791283200, 0)),
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesGlobalLongShortRatio should decode every field")
		return
	}
	assert.NotEmpty(t, result, "USDTMarginedFuturesGlobalLongShortRatio should return ratios")
}

func TestUSDTMarginedFuturesData(t *testing.T) {
	t.Parallel()
	var resp []any
	err := e.usdtMarginedFuturesData(t.Context(), "/futures/data/openInterestHist", nil, &resp)
	require.ErrorIs(t, err, common.ErrNilPointer, "usdtMarginedFuturesData must reject a nil request")
	err = e.usdtMarginedFuturesData(t.Context(), "/futures/data/openInterestHist", &USDTMarginedFuturesDataRequest{Period: kline.FiveMin}, &resp)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "usdtMarginedFuturesData must reject an empty symbol")
	err = e.usdtMarginedFuturesData(t.Context(), "/futures/data/openInterestHist", &USDTMarginedFuturesDataRequest{Symbol: currency.NewBTCUSDT()}, &resp)
	require.ErrorIs(t, err, errPeriodRequired, "usdtMarginedFuturesData must reject an empty period")
	startTime, endTime := getTime()
	err = e.usdtMarginedFuturesData(t.Context(), "/futures/data/openInterestHist", &USDTMarginedFuturesDataRequest{Symbol: currency.NewBTCUSDT(), Period: kline.FiveMin, StartTime: endTime, EndTime: startTime}, &resp)
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "usdtMarginedFuturesData must reject a start time after the end time")
	err = new(Exchange).usdtMarginedFuturesData(t.Context(), "/futures/data/openInterestHist", &USDTMarginedFuturesDataRequest{Symbol: currency.NewBTCUSDT(), Period: kline.FiveMin}, &resp)
	require.ErrorIs(t, err, currency.ErrPairManagerNotInitialised, "usdtMarginedFuturesData must return the error formatting the symbol")

	for _, tc := range []struct {
		name   string
		period kline.Interval
		limit  uint64
		exp    url.Values
	}{
		{"five minutes with a limit", kline.FiveMin, 3, url.Values{"symbol": {"BTCUSDT"}, "period": {"5m"}, "limit": {"3"}}},
		{"one day without a limit", kline.OneDay, 0, url.Values{"symbol": {"BTCUSDT"}, "period": {"1d"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/futures/data/openInterestHist", r.URL.Path, "usdtMarginedFuturesData should request the given path")
				assert.Equal(t, tc.exp, r.URL.Query(), "usdtMarginedFuturesData should send the symbol, the period as Binance writes it and any limit")
				_, err := w.Write([]byte(`[]`))
				assert.NoError(t, err, "Write should not error")
			})
			var result []any
			require.NoError(t, ex.usdtMarginedFuturesData(t.Context(), "/futures/data/openInterestHist", &USDTMarginedFuturesDataRequest{Symbol: currency.NewBTCUSDT(), Period: tc.period, Limit: tc.limit}, &result), "usdtMarginedFuturesData must not error")
		})
	}
}

// testUSDTMarginedFuturesDataValidation checks the request validation the /futures/data statistics endpoints share
func testUSDTMarginedFuturesDataValidation[T any](t *testing.T, fn func(context.Context, *USDTMarginedFuturesDataRequest) ([]T, error)) {
	t.Helper()
	_, err := fn(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "must reject a nil request")
	_, err = fn(t.Context(), &USDTMarginedFuturesDataRequest{Period: kline.FiveMin})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "must reject an empty symbol")
	_, err = fn(t.Context(), &USDTMarginedFuturesDataRequest{Symbol: currency.NewBTCUSDT()})
	require.ErrorIs(t, err, errPeriodRequired, "must reject an empty period")
	startTime, endTime := getTime()
	_, err = fn(t.Context(), &USDTMarginedFuturesDataRequest{Symbol: currency.NewBTCUSDT(), Period: kline.FiveMin, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "must reject a start time after the end time")
}

func TestUSDTMarginedFuturesGetMarkPrice(t *testing.T) {
	t.Parallel()
	result, err := e.USDTMarginedFuturesGetMarkPrice(t.Context(), currency.NewBTCUSDT())
	require.NoError(t, err, "USDTMarginedFuturesGetMarkPrice must not error for a symbol")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesMarkPriceResponse{
			{
				Symbol:               "BTCUSDT",
				MarkPrice:            86163,
				IndexPrice:           86197.90478261,
				EstimatedSettlePrice: 86090.15774908,
				LastFundingRate:      -0.0000349,
				InterestRate:         0.0001,
				NextFundingTime:      types.Time(time.Unix(1791302400, 0)),
				Time:                 types.Time(time.Unix(1791283486, 0)),
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesGetMarkPrice should decode the single symbol object")
	}
	result, err = e.USDTMarginedFuturesGetMarkPrice(t.Context(), currency.EMPTYPAIR)
	require.NoError(t, err, "USDTMarginedFuturesGetMarkPrice must not error for every symbol")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesMarkPriceResponse{
			{
				Symbol:               "BTCUSDT",
				MarkPrice:            86163,
				IndexPrice:           86197.90478261,
				EstimatedSettlePrice: 86090.11913599,
				LastFundingRate:      -0.0000349,
				InterestRate:         0.0001,
				NextFundingTime:      types.Time(time.Unix(1791302400, 0)),
				Time:                 types.Time(time.Unix(1791283487, 0)),
			},
			{
				Symbol:               "ETHUSDT",
				MarkPrice:            2716.49264341,
				IndexPrice:           2717.38325581,
				EstimatedSettlePrice: 2714.68348075,
				LastFundingRate:      -0.00001222,
				InterestRate:         0.0001,
				NextFundingTime:      types.Time(time.Unix(1791302400, 0)),
				Time:                 types.Time(time.Unix(1791283487, 0)),
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesGetMarkPrice should decode every symbol")
		return
	}
	assert.NotEmpty(t, result, "USDTMarginedFuturesGetMarkPrice should return mark prices")
}

func TestGetUSDTMarginedFuturesMarkPriceKlineCandlesticks(t *testing.T) {
	t.Parallel()
	_, err := e.GetUSDTMarginedFuturesMarkPriceKlineCandlesticks(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetUSDTMarginedFuturesMarkPriceKlineCandlesticks must reject a nil request")
	_, err = e.GetUSDTMarginedFuturesMarkPriceKlineCandlesticks(t.Context(), &USDTMarginedFuturesKlineRequest{Interval: kline.OneDay})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetUSDTMarginedFuturesMarkPriceKlineCandlesticks must reject an empty symbol")
	_, err = e.GetUSDTMarginedFuturesMarkPriceKlineCandlesticks(t.Context(), &USDTMarginedFuturesKlineRequest{Symbol: currency.NewBTCUSDT()})
	require.ErrorIs(t, err, kline.ErrInvalidInterval, "GetUSDTMarginedFuturesMarkPriceKlineCandlesticks must reject an empty interval")
	startTime, endTime := getTime()
	_, err = e.GetUSDTMarginedFuturesMarkPriceKlineCandlesticks(t.Context(), &USDTMarginedFuturesKlineRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.OneDay, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetUSDTMarginedFuturesMarkPriceKlineCandlesticks must reject a start time after the end time")

	result, err := e.GetUSDTMarginedFuturesMarkPriceKlineCandlesticks(t.Context(), &USDTMarginedFuturesKlineRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.OneDay, StartTime: startTime, EndTime: endTime, Limit: 10})
	require.NoError(t, err, "GetUSDTMarginedFuturesMarkPriceKlineCandlesticks must not error")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesPriceKlineResponse{
			{
				OpenTime:  types.Time(time.Unix(1744156800, 0)),
				Open:      76297.9,
				High:      83553.4,
				Low:       74588.1,
				Close:     82587.9,
				CloseTime: types.Time(time.UnixMilli(1744243199999)),
			},
		}
		assert.Equal(t, exp, result, "GetUSDTMarginedFuturesMarkPriceKlineCandlesticks should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetUSDTMarginedFuturesMarkPriceKlineCandlesticks should return klines")
}

func TestGetUSDTMarginedFuturesMultiAssetModeAssetIndex(t *testing.T) {
	t.Parallel()
	result, err := e.GetUSDTMarginedFuturesMultiAssetModeAssetIndex(t.Context(), currency.NewBTCUSD())
	require.NoError(t, err, "GetUSDTMarginedFuturesMultiAssetModeAssetIndex must not error for a symbol")
	if mockTests && !e.HTTPRecording {
		exp := []AssetIndexResponse{
			{
				Symbol:                "BTCUSD",
				Time:                  types.Time(time.UnixMilli(1791283500001)),
				Index:                 86168.37311999,
				BidBuffer:             0.05,
				AskBuffer:             0.05,
				BidRate:               81859.95446399,
				AskRate:               90476.79177599,
				AutoExchangeBidBuffer: 0.025,
				AutoExchangeAskBuffer: 0.025,
				AutoExchangeBidRate:   84014.16379199,
				AutoExchangeAskRate:   88322.58244799,
			},
		}
		assert.Equal(t, exp, result, "GetUSDTMarginedFuturesMultiAssetModeAssetIndex should decode the single symbol object")
	}
	result, err = e.GetUSDTMarginedFuturesMultiAssetModeAssetIndex(t.Context(), currency.EMPTYPAIR)
	require.NoError(t, err, "GetUSDTMarginedFuturesMultiAssetModeAssetIndex must not error for every symbol")
	if mockTests && !e.HTTPRecording {
		exp := []AssetIndexResponse{
			{
				Symbol:                "BTCUSD",
				Time:                  types.Time(time.UnixMilli(1791283500001)),
				Index:                 86168.37311999,
				BidBuffer:             0.05,
				AskBuffer:             0.05,
				BidRate:               81859.95446399,
				AskRate:               90476.79177599,
				AutoExchangeBidBuffer: 0.025,
				AutoExchangeAskBuffer: 0.025,
				AutoExchangeBidRate:   84014.16379199,
				AutoExchangeAskRate:   88322.58244799,
			},
			{
				Symbol:              "SUIUSD",
				Time:                types.Time(time.UnixMilli(1791283500001)),
				Index:               1.20147365,
				BidRate:             1.20147365,
				AskRate:             1.20147365,
				AutoExchangeBidRate: 1.20147365,
				AutoExchangeAskRate: 1.20147365,
			},
		}
		assert.Equal(t, exp, result, "GetUSDTMarginedFuturesMultiAssetModeAssetIndex should decode every symbol")
		return
	}
	assert.NotEmpty(t, result, "GetUSDTMarginedFuturesMultiAssetModeAssetIndex should return asset indexes")
}

func TestUSDTMarginedFuturesHistoricalTrades(t *testing.T) { //nolint:tparallel // the cases share e, so they run in order while the test runs in parallel
	t.Parallel()
	_, err := e.USDTMarginedFuturesHistoricalTrades(t.Context(), currency.EMPTYPAIR, 0, 5)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "USDTMarginedFuturesHistoricalTrades must reject an empty symbol")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	// The cases share e in order, so each also checks that a request keeps nothing from the last
	for _, fromID := range []uint64{0, 8149534980} {
		t.Run(strconv.FormatUint(fromID, 10), func(t *testing.T) {
			result, err := e.USDTMarginedFuturesHistoricalTrades(t.Context(), currency.NewBTCUSDT(), fromID, 5)
			require.NoErrorf(t, err, "USDTMarginedFuturesHistoricalTrades must not error from trade ID %d", fromID)
			if mockTests && !e.HTTPRecording {
				exp := []USDTMarginedFuturesPublicTradesResponse{
					{
						ID:            8149534980,
						Price:         86065.5,
						Quantity:      0.001,
						QuoteQuantity: 86.06,
						Time:          types.Time(time.UnixMilli(1791283323016)),
						IsBuyerMaker:  true,
					},
					{
						ID:                            8149534981,
						Price:                         86065.4,
						Quantity:                      0.059,
						QuoteQuantity:                 5077.86,
						Time:                          types.Time(time.UnixMilli(1791283323999)),
						IsRetailPriceImprovementTrade: true,
					},
				}
				assert.Equal(t, exp, result, "USDTMarginedFuturesHistoricalTrades should decode every field")
				return
			}
			assert.NotEmptyf(t, result, "USDTMarginedFuturesHistoricalTrades should return trades from trade ID %d", fromID)
		})
	}
}

func TestUSDTMarginedFuturesOpenInterest(t *testing.T) {
	t.Parallel()
	_, err := e.USDTMarginedFuturesOpenInterest(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "USDTMarginedFuturesOpenInterest must reject an empty symbol")

	result, err := e.USDTMarginedFuturesOpenInterest(t.Context(), currency.NewBTCUSDT())
	require.NoError(t, err, "USDTMarginedFuturesOpenInterest must not error")
	if mockTests && !e.HTTPRecording {
		exp := &USDTMarginedFuturesOpenInterestResponse{
			OpenInterest: 94598.71,
			Symbol:       "BTCUSDT",
			Time:         types.Time(time.UnixMilli(1791283485477)),
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesOpenInterest should decode every field")
		return
	}
	assert.Positive(t, result.OpenInterest.Float64(), "USDTMarginedFuturesOpenInterest should return open interest")
}

func TestUSDTMarginedFuturesOpenInterestStats(t *testing.T) {
	t.Parallel()
	testUSDTMarginedFuturesDataValidation(t, e.USDTMarginedFuturesOpenInterestStats)
	startTime, endTime := getTime()
	result, err := e.USDTMarginedFuturesOpenInterestStats(t.Context(), &USDTMarginedFuturesDataRequest{Symbol: currency.NewBTCUSDT(), Period: kline.FiveMin, StartTime: startTime, EndTime: endTime, Limit: 1})
	require.NoError(t, err, "USDTMarginedFuturesOpenInterestStats must not error")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesOpenInterestStatsResponse{
			{
				Symbol:               "BTCUSDT",
				SumOpenInterest:      94576.939,
				SumOpenInterestValue: 8134776100.048762,
				CMCCirculatingSupply: 20094037,
				Timestamp:            types.Time(time.Unix(1791282900, 0)),
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesOpenInterestStats should decode every field")
		return
	}
	assert.NotEmpty(t, result, "USDTMarginedFuturesOpenInterestStats should return statistics")
}

func TestUSDTMarginedFuturesOrderbook(t *testing.T) {
	t.Parallel()
	_, err := e.USDTMarginedFuturesOrderbook(t.Context(), currency.EMPTYPAIR, 1000)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "USDTMarginedFuturesOrderbook must reject an empty symbol")

	result, err := e.USDTMarginedFuturesOrderbook(t.Context(), currency.NewBTCUSDT(), 1000)
	require.NoError(t, err, "USDTMarginedFuturesOrderbook must not error")
	if mockTests && !e.HTTPRecording {
		exp := &USDTMarginedFuturesOrderBookResponse{
			LastUpdateID:      11747025852863,
			MessageOutputTime: types.Time(time.UnixMilli(1791283481760)),
			TransactionTime:   types.Time(time.UnixMilli(1791283481757)),
			Bids: []orderbook.Level{
				{
					Amount: 13.582,
					Price:  86163,
				},
				{
					Amount: 0.021,
					Price:  86162.9,
				},
				{
					Amount: 0.034,
					Price:  86162.8,
				},
			},
			Asks: []orderbook.Level{
				{
					Amount: 5.38,
					Price:  86163.1,
				},
				{
					Amount: 0.957,
					Price:  86163.2,
				},
				{
					Amount: 0.041,
					Price:  86163.3,
				},
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesOrderbook should decode every field")
		return
	}
	assert.NotEmpty(t, result.Bids, "USDTMarginedFuturesOrderbook should return bids")
}

func TestGetUSDTMarginedFuturesPremiumIndexKlineCandlesticks(t *testing.T) {
	t.Parallel()
	_, err := e.GetUSDTMarginedFuturesPremiumIndexKlineCandlesticks(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetUSDTMarginedFuturesPremiumIndexKlineCandlesticks must reject a nil request")
	_, err = e.GetUSDTMarginedFuturesPremiumIndexKlineCandlesticks(t.Context(), &USDTMarginedFuturesKlineRequest{Interval: kline.OneDay})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetUSDTMarginedFuturesPremiumIndexKlineCandlesticks must reject an empty symbol")
	_, err = e.GetUSDTMarginedFuturesPremiumIndexKlineCandlesticks(t.Context(), &USDTMarginedFuturesKlineRequest{Symbol: currency.NewBTCUSDT()})
	require.ErrorIs(t, err, kline.ErrInvalidInterval, "GetUSDTMarginedFuturesPremiumIndexKlineCandlesticks must reject an empty interval")
	startTime, endTime := getTime()
	_, err = e.GetUSDTMarginedFuturesPremiumIndexKlineCandlesticks(t.Context(), &USDTMarginedFuturesKlineRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.OneDay, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetUSDTMarginedFuturesPremiumIndexKlineCandlesticks must reject a start time after the end time")

	result, err := e.GetUSDTMarginedFuturesPremiumIndexKlineCandlesticks(t.Context(), &USDTMarginedFuturesKlineRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.OneDay, StartTime: startTime, EndTime: endTime, Limit: 10})
	require.NoError(t, err, "GetUSDTMarginedFuturesPremiumIndexKlineCandlesticks must not error")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesPriceKlineResponse{
			{
				OpenTime:  types.Time(time.Unix(1744156800, 0)),
				Open:      -0.00032714,
				High:      0.00180625,
				Low:       -0.0025365,
				Close:     -0.00028604,
				CloseTime: types.Time(time.UnixMilli(1744243199999)),
			},
		}
		assert.Equal(t, exp, result, "GetUSDTMarginedFuturesPremiumIndexKlineCandlesticks should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetUSDTMarginedFuturesPremiumIndexKlineCandlesticks should return klines")
}

func TestGetUSDTMarginedFuturesQuarterlyContractSettlementPrice(t *testing.T) {
	t.Parallel()
	_, err := e.GetUSDTMarginedFuturesQuarterlyContractSettlementPrice(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetUSDTMarginedFuturesQuarterlyContractSettlementPrice must reject an empty pair")

	result, err := e.GetUSDTMarginedFuturesQuarterlyContractSettlementPrice(t.Context(), currency.NewBTCUSDT())
	require.NoError(t, err, "GetUSDTMarginedFuturesQuarterlyContractSettlementPrice must not error")
	if mockTests && !e.HTTPRecording {
		exp := []SettlementPriceResponse{
			{
				DeliveryTime:  types.Time(time.Unix(1782432000, 0)),
				DeliveryPrice: 60608.3,
			},
			{
				DeliveryTime:  types.Time(time.Unix(1774569600, 0)),
				DeliveryPrice: 68656.7,
			},
		}
		assert.Equal(t, exp, result, "GetUSDTMarginedFuturesQuarterlyContractSettlementPrice should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetUSDTMarginedFuturesQuarterlyContractSettlementPrice should return settlement prices")
}

func TestGetUSDTMarginedFuturesIndexPriceConstituents(t *testing.T) {
	t.Parallel()
	_, err := e.GetUSDTMarginedFuturesIndexPriceConstituents(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetUSDTMarginedFuturesIndexPriceConstituents must reject an empty symbol")

	result, err := e.GetUSDTMarginedFuturesIndexPriceConstituents(t.Context(), currency.NewBTCUSDT())
	require.NoError(t, err, "GetUSDTMarginedFuturesIndexPriceConstituents must not error")
	if mockTests && !e.HTTPRecording {
		exp := &USDTMarginedFuturesIndexPriceConstituentsResponse{
			Symbol: "BTCUSDT",
			Time:   types.Time(time.UnixMilli(1791283487198)),
			Constituents: []USDTMarginedFuturesIndexPriceConstituent{
				{
					Exchange: "binance",
					Symbol:   "BTCUSDT",
					Price:    86199.99,
					Weight:   0.43478261,
				},
				{
					Exchange: "okex",
					Symbol:   "BTC-USDT",
					Price:    86207.6,
					Weight:   0.13043478,
				},
			},
		}
		assert.Equal(t, exp, result, "GetUSDTMarginedFuturesIndexPriceConstituents should decode every field")
		return
	}
	assert.NotEmpty(t, result.Constituents, "GetUSDTMarginedFuturesIndexPriceConstituents should return constituents")
}

func TestUSDTMarginedFuturesRecentTrades(t *testing.T) {
	t.Parallel()
	_, err := e.USDTMarginedFuturesRecentTrades(t.Context(), currency.EMPTYPAIR, 1000)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "USDTMarginedFuturesRecentTrades must reject an empty symbol")

	result, err := e.USDTMarginedFuturesRecentTrades(t.Context(), currency.NewBTCUSDT(), 1000)
	require.NoError(t, err, "USDTMarginedFuturesRecentTrades must not error")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesPublicTradesResponse{
			{
				ID:            8149534980,
				Price:         86065.5,
				Quantity:      0.001,
				QuoteQuantity: 86.06,
				Time:          types.Time(time.UnixMilli(1791283323016)),
				IsBuyerMaker:  true,
			},
			{
				ID:                            8149534982,
				Price:                         86065.6,
				Quantity:                      0.001,
				QuoteQuantity:                 86.06,
				Time:                          types.Time(time.UnixMilli(1791283324072)),
				IsRetailPriceImprovementTrade: true,
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesRecentTrades should decode every field")
		return
	}
	assert.NotEmpty(t, result, "USDTMarginedFuturesRecentTrades should return trades")
}

func TestGetUSDTMarginedFuturesRetailPriceImprovementOrderbook(t *testing.T) {
	t.Parallel()
	_, err := e.GetUSDTMarginedFuturesRetailPriceImprovementOrderbook(t.Context(), currency.EMPTYPAIR, 1000)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetUSDTMarginedFuturesRetailPriceImprovementOrderbook must reject an empty symbol")

	result, err := e.GetUSDTMarginedFuturesRetailPriceImprovementOrderbook(t.Context(), currency.NewBTCUSDT(), 1000)
	require.NoError(t, err, "GetUSDTMarginedFuturesRetailPriceImprovementOrderbook must not error")
	if mockTests && !e.HTTPRecording {
		exp := &USDTMarginedFuturesOrderBookResponse{
			LastUpdateID:      11747025896572,
			MessageOutputTime: types.Time(time.UnixMilli(1791283482433)),
			TransactionTime:   types.Time(time.UnixMilli(1791283482430)),
			Bids: []orderbook.Level{
				{
					Amount: 13.315,
					Price:  86163,
				},
				{
					Amount: 0.021,
					Price:  86162.9,
				},
				{
					Amount: 0.034,
					Price:  86162.8,
				},
			},
			Asks: []orderbook.Level{
				{
					Amount: 6.399,
					Price:  86163.1,
				},
				{
					Amount: 0.957,
					Price:  86163.2,
				},
				{
					Amount: 0.013,
					Price:  86163.3,
				},
			},
		}
		assert.Equal(t, exp, result, "GetUSDTMarginedFuturesRetailPriceImprovementOrderbook should decode every field")
		return
	}
	assert.NotEmpty(t, result.Bids, "GetUSDTMarginedFuturesRetailPriceImprovementOrderbook should return bids")
}

func TestUSDTMarginedFuturesSymbolOrderbookTicker(t *testing.T) {
	t.Parallel()
	result, err := e.USDTMarginedFuturesSymbolOrderbookTicker(t.Context(), currency.NewBTCUSDT())
	require.NoError(t, err, "USDTMarginedFuturesSymbolOrderbookTicker must not error for a symbol")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesSymbolOrderbookTickerResponse{
			{
				Symbol:       "BTCUSDT",
				BidPrice:     86163,
				BidQuantity:  8.219,
				AskPrice:     86163.1,
				AskQuantity:  6.55,
				Time:         types.Time(time.UnixMilli(1791283492295)),
				LastUpdateID: 11747026548280,
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesSymbolOrderbookTicker should decode the single symbol object")
	}
	result, err = e.USDTMarginedFuturesSymbolOrderbookTicker(t.Context(), currency.EMPTYPAIR)
	require.NoError(t, err, "USDTMarginedFuturesSymbolOrderbookTicker must not error for every symbol")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesSymbolOrderbookTickerResponse{
			{
				Symbol:       "BTCUSDT",
				BidPrice:     86163,
				BidQuantity:  10.241,
				AskPrice:     86163.1,
				AskQuantity:  6.343,
				Time:         types.Time(time.UnixMilli(1791283492916)),
				LastUpdateID: 11747026591165,
			},
			{
				Symbol:       "ETHUSDT",
				BidPrice:     2716.46,
				BidQuantity:  184.555,
				AskPrice:     2716.47,
				AskQuantity:  257.508,
				Time:         types.Time(time.UnixMilli(1791283493059)),
				LastUpdateID: 11747026600753,
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesSymbolOrderbookTicker should decode every symbol")
		return
	}
	assert.NotEmpty(t, result, "USDTMarginedFuturesSymbolOrderbookTicker should return tickers")
}

func TestUSDTMarginedFuturesSymbolPriceTickerV2(t *testing.T) {
	t.Parallel()
	result, err := e.USDTMarginedFuturesSymbolPriceTickerV2(t.Context(), currency.NewBTCUSDT())
	require.NoError(t, err, "USDTMarginedFuturesSymbolPriceTickerV2 must not error for a symbol")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesSymbolPriceTickerResponse{
			{
				Symbol: "BTCUSDT",
				Price:  86163,
				Time:   types.Time(time.UnixMilli(1791283491172)),
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesSymbolPriceTickerV2 should decode the single symbol object")
	}
	result, err = e.USDTMarginedFuturesSymbolPriceTickerV2(t.Context(), currency.EMPTYPAIR)
	require.NoError(t, err, "USDTMarginedFuturesSymbolPriceTickerV2 must not error for every symbol")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesSymbolPriceTickerResponse{
			{
				Symbol: "HUSDT",
				Price:  0.06884,
				Time:   types.Time(time.UnixMilli(1791283460503)),
			},
			{
				Symbol: "VTHOUSDT",
				Price:  0.0007297,
				Time:   types.Time(time.UnixMilli(1791283491196)),
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesSymbolPriceTickerV2 should decode every symbol")
		return
	}
	assert.NotEmpty(t, result, "USDTMarginedFuturesSymbolPriceTickerV2 should return prices")
}

func TestUSDTMarginedFuturesTakerBuySellVolume(t *testing.T) {
	t.Parallel()
	testUSDTMarginedFuturesDataValidation(t, e.USDTMarginedFuturesTakerBuySellVolume)
	startTime, endTime := getTime()
	result, err := e.USDTMarginedFuturesTakerBuySellVolume(t.Context(), &USDTMarginedFuturesDataRequest{Symbol: currency.NewBTCUSDT(), Period: kline.FiveMin, StartTime: startTime, EndTime: endTime, Limit: 10})
	require.NoError(t, err, "USDTMarginedFuturesTakerBuySellVolume must not error")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesTakerVolumeResponse{
			{
				BuySellRatio: 0.5069,
				BuyVolume:    63.747,
				SellVolume:   125.768,
				Timestamp:    types.Time(time.Unix(1791282600, 0)),
			},
			{
				BuySellRatio: 0.742,
				BuyVolume:    81.352,
				SellVolume:   109.638,
				Timestamp:    types.Time(time.Unix(1791282900, 0)),
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesTakerBuySellVolume should decode every field")
		return
	}
	assert.NotEmpty(t, result, "USDTMarginedFuturesTakerBuySellVolume should return volumes")
}

func TestUSDTMarginedFutures24HourTickerPriceChangeStats(t *testing.T) {
	t.Parallel()
	result, err := e.USDTMarginedFutures24HourTickerPriceChangeStats(t.Context(), currency.NewBTCUSDT())
	require.NoError(t, err, "USDTMarginedFutures24HourTickerPriceChangeStats must not error for a symbol")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFutures24HourPriceChangeStatsResponse{
			{
				Symbol:               "BTCUSDT",
				PriceChange:          169.2,
				PriceChangePercent:   0.197,
				WeightedAveragePrice: 85686.16,
				LastPrice:            86163,
				LastQuantity:         0.013,
				OpenPrice:            85993.8,
				HighPrice:            86683.9,
				LowPrice:             84910,
				Volume:               119574.386,
				QuoteVolume:          10245870317.88,
				OpenTime:             types.Time(time.Unix(1791197040, 0)),
				CloseTime:            types.Time(time.UnixMilli(1791283483051)),
				FirstID:              8146769003,
				LastID:               8149539182,
				Count:                2758000,
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFutures24HourTickerPriceChangeStats should decode the single symbol object")
	}
	result, err = e.USDTMarginedFutures24HourTickerPriceChangeStats(t.Context(), currency.EMPTYPAIR)
	require.NoError(t, err, "USDTMarginedFutures24HourTickerPriceChangeStats must not error for every symbol")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFutures24HourPriceChangeStatsResponse{
			{
				Symbol:               "BTCUSDT",
				PriceChange:          169.3,
				PriceChangePercent:   0.197,
				WeightedAveragePrice: 85686.17,
				LastPrice:            86163.1,
				LastQuantity:         0.11,
				OpenPrice:            85993.8,
				HighPrice:            86683.9,
				LowPrice:             84910,
				Volume:               119575.491,
				QuoteVolume:          10245965528.02,
				OpenTime:             types.Time(time.Unix(1791197040, 0)),
				CloseTime:            types.Time(time.UnixMilli(1791283486974)),
				FirstID:              8146769003,
				LastID:               8149539204,
				Count:                2758022,
			},
			{
				Symbol:               "ETHUSDT",
				PriceChange:          2.72,
				PriceChangePercent:   0.1,
				WeightedAveragePrice: 2704.81,
				LastPrice:            2716.47,
				LastQuantity:         0.156,
				OpenPrice:            2713.75,
				HighPrice:            2729.89,
				LowPrice:             2676.97,
				Volume:               2409044.784,
				QuoteVolume:          6516006786.4,
				OpenTime:             types.Time(time.Unix(1791197040, 0)),
				CloseTime:            types.Time(time.UnixMilli(1791283487484)),
				FirstID:              8820450476,
				LastID:               8823224129,
				Count:                2763052,
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFutures24HourTickerPriceChangeStats should decode every symbol")
		return
	}
	assert.NotEmpty(t, result, "USDTMarginedFutures24HourTickerPriceChangeStats should return statistics")
}

func TestUSDTMarginedFuturesTopAccountsLongShortRatio(t *testing.T) {
	t.Parallel()
	testUSDTMarginedFuturesDataValidation(t, e.USDTMarginedFuturesTopAccountsLongShortRatio)
	startTime, endTime := getTime()
	result, err := e.USDTMarginedFuturesTopAccountsLongShortRatio(t.Context(), &USDTMarginedFuturesDataRequest{Symbol: currency.NewBTCUSDT(), Period: kline.FiveMin, StartTime: startTime, EndTime: endTime, Limit: 2})
	require.NoError(t, err, "USDTMarginedFuturesTopAccountsLongShortRatio must not error")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesLongShortRatioResponse{
			{
				Symbol:         "BTCUSDT",
				LongShortRatio: 1.124,
				LongAccount:    0.5292,
				ShortAccount:   0.4708,
				Timestamp:      types.Time(time.Unix(1791282900, 0)),
			},
			{
				Symbol:         "BTCUSDT",
				LongShortRatio: 1.1222,
				LongAccount:    0.5288,
				ShortAccount:   0.4712,
				Timestamp:      types.Time(time.Unix(1791283200, 0)),
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesTopAccountsLongShortRatio should decode every field")
		return
	}
	assert.NotEmpty(t, result, "USDTMarginedFuturesTopAccountsLongShortRatio should return ratios")
}

func TestUSDTMarginedFuturesTopPositionsLongShortRatio(t *testing.T) {
	t.Parallel()
	testUSDTMarginedFuturesDataValidation(t, e.USDTMarginedFuturesTopPositionsLongShortRatio)
	startTime, endTime := getTime()
	result, err := e.USDTMarginedFuturesTopPositionsLongShortRatio(t.Context(), &USDTMarginedFuturesDataRequest{Symbol: currency.NewBTCUSDT(), Period: kline.FiveMin, StartTime: startTime, EndTime: endTime, Limit: 3})
	require.NoError(t, err, "USDTMarginedFuturesTopPositionsLongShortRatio must not error")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesLongShortRatioResponse{
			{
				Symbol:         "BTCUSDT",
				LongShortRatio: 1.6782,
				LongAccount:    0.6266,
				ShortAccount:   0.3734,
				Timestamp:      types.Time(time.Unix(1791282900, 0)),
			},
			{
				Symbol:         "BTCUSDT",
				LongShortRatio: 1.6768,
				LongAccount:    0.6264,
				ShortAccount:   0.3736,
				Timestamp:      types.Time(time.Unix(1791283200, 0)),
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesTopPositionsLongShortRatio should decode every field")
		return
	}
	assert.NotEmpty(t, result, "USDTMarginedFuturesTopPositionsLongShortRatio should return ratios")
}

func TestUSDTMarginedFuturesSetAssetsMode(t *testing.T) {
	t.Parallel()
	testRequestFields(t, exactRequest{"signed POST fapi.test/fapi/v1/multiAssetsMargin?multiAssetsMargin=true", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return nil, ex.USDTMarginedFuturesSetAssetsMode(ctx, true)
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	assert.NoError(t, e.USDTMarginedFuturesSetAssetsMode(t.Context(), true), "USDTMarginedFuturesSetAssetsMode should not error")
}

func TestUSDTMarginedFuturesChangePositionMode(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if !mockTests {
		// The position mode, which COIN-M shares, decides the position side the live COIN-M orders are placed with
		liveCoinMarginedOrders.Lock()
		defer liveCoinMarginedOrders.Unlock()
	}
	assert.NoError(t, e.USDTMarginedFuturesChangePositionMode(t.Context(), false), "USDTMarginedFuturesChangePositionMode should not error")
}

func TestUSDTMarginedFuturesAccountTradesHistory(t *testing.T) {
	t.Parallel()
	_, err := e.USDTMarginedFuturesAccountTradesHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "USDTMarginedFuturesAccountTradesHistory must reject a nil request")
	_, err = e.USDTMarginedFuturesAccountTradesHistory(t.Context(), &USDTMarginedFuturesAccountTradeListRequest{Limit: 5})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "USDTMarginedFuturesAccountTradesHistory must reject an empty symbol")
	startTime, endTime := getTime()
	_, err = e.USDTMarginedFuturesAccountTradesHistory(t.Context(), &USDTMarginedFuturesAccountTradeListRequest{Symbol: currency.NewBTCUSDT(), FromID: 698759, StartTime: startTime})
	require.ErrorIs(t, err, errFromIDWithTimeWindow, "USDTMarginedFuturesAccountTradesHistory must reject a from ID with a start time")
	_, err = e.USDTMarginedFuturesAccountTradesHistory(t.Context(), &USDTMarginedFuturesAccountTradeListRequest{Symbol: currency.NewBTCUSDT(), StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "USDTMarginedFuturesAccountTradesHistory must reject a start time after the end time")

	testRequestFields(t, exactRequest{"signed GET fapi.test/fapi/v1/userTrades?fromId=1234&limit=5&orderId=678&symbol=BTCUSDT", "[]"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.USDTMarginedFuturesAccountTradesHistory(ctx, &USDTMarginedFuturesAccountTradeListRequest{Symbol: currency.NewBTCUSDT(), OrderID: 678, FromID: 1234, Limit: 5})
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.USDTMarginedFuturesAccountTradesHistory(t.Context(), &USDTMarginedFuturesAccountTradeListRequest{Symbol: currency.NewBTCUSDT(), StartTime: startTime, EndTime: endTime, Limit: 5})
	require.NoError(t, err, "USDTMarginedFuturesAccountTradesHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesAccountTradeHistoryResponse{
			{
				Buyer:           true,
				Commission:      -0.0781901,
				CommissionAsset: currency.USDT,
				ID:              698759,
				Maker:           true,
				OrderID:         25851813,
				Price:           7819.01,
				Quantity:        0.002,
				QuoteQuantity:   15.63802,
				BaseQuantity:    0.00025578,
				MarginAsset:     currency.USDT,
				RealisedPNL:     -0.91539999,
				Side:            "BUY",
				PositionSide:    "SHORT",
				Symbol:          "BTCUSDT",
				Pair:            "BTCUSDT",
				Time:            types.Time(time.Unix(1744118400, 0)),
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesAccountTradesHistory should decode every field")
	}
}

func TestUSDTMarginedFuturesAllAccountOrders(t *testing.T) { //nolint:tparallel // the cases share e, so they run in order while the test runs in parallel
	t.Parallel()
	_, err := e.USDTMarginedFuturesAllAccountOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "USDTMarginedFuturesAllAccountOrders must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.USDTMarginedFuturesAllAccountOrders(t.Context(), &USDTMarginedFuturesAllOrdersRequest{StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "USDTMarginedFuturesAllAccountOrders must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	// The cases share e in order, so each also checks that a request keeps nothing from the last
	for _, tc := range []*USDTMarginedFuturesAllOrdersRequest{
		{StartTime: startTime, EndTime: endTime},
		{Symbol: currency.NewBTCUSDT(), StartTime: startTime, EndTime: endTime, Limit: 5},
	} {
		t.Run(subtestName(tc.Symbol.String()), func(t *testing.T) {
			result, err := e.USDTMarginedFuturesAllAccountOrders(t.Context(), tc)
			require.NoErrorf(t, err, "USDTMarginedFuturesAllAccountOrders must not error for symbol %q", tc.Symbol)
			if mockTests && !e.HTTPRecording {
				exp := []USDTMarginedFuturesAllOrdersResponse{
					{
						ClientOrderID:           "testOrder",
						ExecutedQuantity:        0.001,
						OrderID:                 22542179,
						OriginalQuantity:        0.002,
						Price:                   80000,
						ReduceOnly:              true,
						Side:                    "BUY",
						PositionSide:            "LONG",
						Status:                  "PARTIALLY_FILLED",
						StopPrice:               79000,
						ClosePosition:           true,
						Symbol:                  "BTCUSDT",
						TimeInForce:             "GTD",
						Type:                    "LIMIT",
						OriginalType:            "TAKE_PROFIT",
						UpdateTime:              types.Time(time.Unix(1744118400, 0)),
						WorkingType:             "MARK_PRICE",
						PriceProtect:            true,
						PriceMatch:              "QUEUE",
						SelfTradePreventionMode: "EXPIRE_MAKER",
						GoodTillDate:            types.Time(time.Unix(1744300800, 0)),
						AveragePrice:            80000,
						CumulativeQuote:         80,
						Time:                    types.Time(time.Unix(1744118000, 0)),
						ActivatePrice:           79500,
						PriceRate:               0.3,
						CumulativeBase:          0.001,
						Pair:                    "BTCUSDT",
					},
				}
				assert.Equal(t, exp, result, "USDTMarginedFuturesAllAccountOrders should decode every field")
			}
		})
	}
}

func TestUSDTMarginedFuturesAutoCancelAllOpenOrders(t *testing.T) {
	t.Parallel()
	_, err := e.USDTMarginedFuturesAutoCancelAllOpenOrders(t.Context(), currency.EMPTYPAIR, 30*time.Second)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "USDTMarginedFuturesAutoCancelAllOpenOrders must reject an empty symbol")
	t.Run("a countdown that would be sent as 0", func(t *testing.T) {
		t.Parallel()
		ctx, ex := newVenueStepsExchange(t, false)
		_, err := ex.USDTMarginedFuturesAutoCancelAllOpenOrders(ctx, currency.NewBTCUSDT(), 30000)
		assert.ErrorIs(t, err, errDurationTooShort, "USDTMarginedFuturesAutoCancelAllOpenOrders should refuse the countdown")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.USDTMarginedFuturesAutoCancelAllOpenOrders(t.Context(), currency.NewBTCUSDT(), 30*time.Second)
	require.NoError(t, err, "USDTMarginedFuturesAutoCancelAllOpenOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := &USDTMarginedFuturesAutoCancelAllOpenOrdersResponse{
			Symbol:        "BTCUSDT",
			CountdownTime: types.DurationMilliseconds(30 * time.Second),
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesAutoCancelAllOpenOrders should decode every field")
	}
}

func TestUSDTMarginedFuturesQueryAlgoOrder(t *testing.T) {
	t.Parallel()
	_, err := e.USDTMarginedFuturesQueryAlgoOrder(t.Context(), 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "USDTMarginedFuturesQueryAlgoOrder must reject a missing algo ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.USDTMarginedFuturesQueryAlgoOrder(t.Context(), 2146760, "")
	require.NoError(t, err, "USDTMarginedFuturesQueryAlgoOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &USDTMarginedFuturesAlgoOrderResponse{
			AlgoID:                  2146760,
			ClientAlgoID:            "6B2I9XVcJpCjqPAJ4YoFX7",
			AlgoType:                "CONDITIONAL",
			OrderType:               "TAKE_PROFIT",
			Symbol:                  "BTCUSDT",
			Side:                    "SELL",
			PositionSide:            "LONG",
			TimeInForce:             "GTC",
			Quantity:                0.01,
			AlgoStatus:              "FINISHED",
			TriggerPrice:            90000,
			Price:                   90000,
			IcebergQuantity:         "null",
			SelfTradePreventionMode: "EXPIRE_MAKER",
			WorkingType:             "MARK_PRICE",
			PriceMatch:              "QUEUE",
			ClosePosition:           true,
			PriceProtect:            true,
			ReduceOnly:              true,
			CreateTime:              types.Time(time.UnixMilli(1750485492076)),
			UpdateTime:              types.Time(time.UnixMilli(1750485492076)),
			TriggerTime:             types.Time(time.UnixMilli(1750514545091)),
			GoodTillDate:            types.Time(time.Unix(1750550400, 0)),
			ActualOrderID:           "20072994037",
			ActualPrice:             90000,
			ActualType:              "LIMIT",
			ActualQuantity:          0.01,
			TakeProfitOrderType:     "LIMIT",
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesQueryAlgoOrder should decode every field")
	}
}

func TestUSDTMarginedFuturesQueryAlgoOrderAtRate(t *testing.T) {
	t.Parallel()
	t.Run("neither ID", func(t *testing.T) {
		t.Parallel()
		ex, sent := newExactRequestsExchange(t)
		result, err := ex.usdtMarginedFuturesQueryAlgoOrderAtRate(t.Context(), 0, "", usdtMarginedFuturesDefaultRate)
		require.ErrorIs(t, err, order.ErrOrderIDNotSet, "usdtMarginedFuturesQueryAlgoOrderAtRate must require an algo ID or a client algo ID")
		assert.Nil(t, result, "usdtMarginedFuturesQueryAlgoOrderAtRate should return no algo order")
		assert.Zero(t, sent(), "usdtMarginedFuturesQueryAlgoOrderAtRate should send nothing")
	})

	// USDTMarginedFuturesQueryAlgoOrder looks an algo order up on the IP pool, and a cancellation on the cancel pool
	for _, tc := range []struct {
		name         string
		algoID       uint64
		clientAlgoID string
		limit        request.EndpointLimit
		query        string
	}{
		{"algo ID", 2146760, "", usdtMarginedFuturesDefaultRate, "algoId=2146760"},
		{"algo ID for a cancellation", 2146760, "", usdtMarginedFuturesCancelRate, "algoId=2146760"},
		{"largest algo ID", 18446744073709551615, "", usdtMarginedFuturesDefaultRate, "algoId=18446744073709551615"},
		{"client algo ID", 0, "gct-1", usdtMarginedFuturesDefaultRate, "clientAlgoId=gct-1"},
		{"client algo ID with capitals and a slash for a cancellation", 0, "Desk/A:B", usdtMarginedFuturesCancelRate, "clientAlgoId=Desk%2FA%3AB"},
		{"both IDs", 2146760, "gct-1", usdtMarginedFuturesDefaultRate, "algoId=2146760"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exp := &USDTMarginedFuturesAlgoOrderResponse{
				AlgoID: 2146760, ClientAlgoID: cmp.Or(tc.clientAlgoID, "gct-2"), AlgoType: AlgoTypeConditional, OrderType: "STOP", Symbol: "ETHUSDT",
				Side: SideSell, Quantity: 0.01, AlgoStatus: "NEW", TriggerPrice: 2700.5, Price: 2700.00000001,
				CreateTime: types.Time(time.UnixMilli(1750485492076)), ActualOrderID: "20072994037", TakeProfitTriggerPrice: 2900,
			}
			if tc.algoID != 0 {
				exp.AlgoID = tc.algoID
			}
			reply := `{"algoId":` + strconv.FormatUint(exp.AlgoID, 10) + `,"clientAlgoId":"` + exp.ClientAlgoID + `","algoType":"CONDITIONAL","orderType":"STOP","symbol":"ETHUSDT","side":"SELL","quantity":"0.01","algoStatus":"NEW","triggerPrice":"2700.5","price":"2700.00000001","createTime":1750485492076,"actualOrderId":"20072994037","tpTriggerPrice":"2900"}`
			ex, sent := newExactRequestsExchange(t, exactRequest{"signed GET fapi.test/fapi/v1/algoOrder?" + tc.query, reply})
			limitRequestsTo(t, ex, tc.limit)
			result, err := ex.usdtMarginedFuturesQueryAlgoOrderAtRate(t.Context(), tc.algoID, tc.clientAlgoID, tc.limit)
			require.NoError(t, err, "usdtMarginedFuturesQueryAlgoOrderAtRate must not error")
			assert.Equal(t, exp, result, "usdtMarginedFuturesQueryAlgoOrderAtRate should return the algo order asked for")
			assert.Equal(t, 1, sent(), "usdtMarginedFuturesQueryAlgoOrderAtRate should send one request")
		})
	}
	for _, tc := range []struct {
		name     string
		reply    string
		refusal  *APIError
		notFound bool
	}{
		{"an algo order refused as not existing", `{"code":-2013,"msg":"Order does not exist."}`, &APIError{Code: -2013, Message: "Order does not exist."}, true},
		{"a lookup refused for its timestamp", `{"code":-1021,"msg":"Timestamp for this request is outside of the recvWindow."}`, &APIError{Code: -1021, Message: "Timestamp for this request is outside of the recvWindow."}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, _ := newExactRequestsExchange(t, exactRequest{"signed GET fapi.test/fapi/v1/algoOrder?algoId=1", tc.reply})
			result, err := ex.usdtMarginedFuturesQueryAlgoOrderAtRate(t.Context(), 1, "", usdtMarginedFuturesDefaultRate)
			var apiErr *APIError
			require.ErrorAs(t, err, &apiErr, "usdtMarginedFuturesQueryAlgoOrderAtRate must return the refusal")
			assert.Equal(t, tc.refusal, apiErr, "usdtMarginedFuturesQueryAlgoOrderAtRate should return the refusal as sent")
			assert.ErrorIs(t, err, request.ErrBadStatus, "usdtMarginedFuturesQueryAlgoOrderAtRate should return the refusal's HTTP status")
			if tc.notFound {
				assert.ErrorIs(t, err, order.ErrOrderNotFound, "usdtMarginedFuturesQueryAlgoOrderAtRate should report the algo order as not found")
			} else {
				assert.NotErrorIs(t, err, order.ErrOrderNotFound, "usdtMarginedFuturesQueryAlgoOrderAtRate should not report the algo order as not found")
			}
			assert.Nil(t, result, "usdtMarginedFuturesQueryAlgoOrderAtRate should return no algo order")
		})
	}

	t.Run("mocked or live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		if mockTests && !e.HTTPRecording {
			result, err := e.usdtMarginedFuturesQueryAlgoOrderAtRate(t.Context(), 2146760, "", usdtMarginedFuturesCancelRate)
			require.NoError(t, err, "usdtMarginedFuturesQueryAlgoOrderAtRate must not error")
			exp := &USDTMarginedFuturesAlgoOrderResponse{
				AlgoID: 2146760, ClientAlgoID: "6B2I9XVcJpCjqPAJ4YoFX7", AlgoType: AlgoTypeConditional, OrderType: "TAKE_PROFIT",
				Symbol: "BTCUSDT", Side: SideSell, PositionSide: "LONG", TimeInForce: "GTC", Quantity: 0.01, AlgoStatus: "FINISHED",
				TriggerPrice: 90000, Price: 90000, IcebergQuantity: "null", SelfTradePreventionMode: "EXPIRE_MAKER",
				WorkingType: "MARK_PRICE", PriceMatch: "QUEUE", ClosePosition: true, PriceProtect: true, ReduceOnly: true,
				CreateTime: types.Time(time.UnixMilli(1750485492076)), UpdateTime: types.Time(time.UnixMilli(1750485492076)),
				TriggerTime: types.Time(time.UnixMilli(1750514545091)), GoodTillDate: types.Time(time.UnixMilli(1750550400000)),
				ActualOrderID: "20072994037", ActualPrice: 90000, ActualType: OrderTypeLimit, ActualQuantity: 0.01, TakeProfitOrderType: OrderTypeLimit,
			}
			assert.Equal(t, exp, result, "usdtMarginedFuturesQueryAlgoOrderAtRate should decode every field")
			return
		}
		// liveTestAlgoID is the algo ID of a USDⓈ-M algo order of the account's. Please supply your own for live testing
		liveTestAlgoID := uint64(0)
		if liveTestAlgoID == 0 {
			t.Skip("liveTestAlgoID names no algo order of the account's to look up")
		}
		result, err := e.usdtMarginedFuturesQueryAlgoOrderAtRate(t.Context(), liveTestAlgoID, "", usdtMarginedFuturesCancelRate)
		require.NoError(t, err, "usdtMarginedFuturesQueryAlgoOrderAtRate must not error")
		require.NotNil(t, result, "usdtMarginedFuturesQueryAlgoOrderAtRate must return the algo order")
		assert.Equal(t, liveTestAlgoID, result.AlgoID, "usdtMarginedFuturesQueryAlgoOrderAtRate should return the algo order asked for")
		assert.NotEmpty(t, result.AlgoStatus, "usdtMarginedFuturesQueryAlgoOrderAtRate should return the algo order's status")
	})
	t.Run("an algo order Binance does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.usdtMarginedFuturesQueryAlgoOrderAtRate(t.Context(), 1, "", usdtMarginedFuturesDefaultRate)
		require.ErrorIs(t, err, order.ErrOrderNotFound, "usdtMarginedFuturesQueryAlgoOrderAtRate must report the algo order as not found")
		assert.Nil(t, result, "usdtMarginedFuturesQueryAlgoOrderAtRate should return no algo order")
	})
}

func TestUSDTMarginedFuturesNewAlgoOrder(t *testing.T) { //nolint:tparallel // the cases share e, so they run in order while the test runs in parallel
	t.Parallel()
	_, err := e.USDTMarginedFuturesNewAlgoOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "USDTMarginedFuturesNewAlgoOrder must reject a nil request")
	arg := &USDTMarginedFuturesNewAlgoOrderRequest{}
	_, err = e.USDTMarginedFuturesNewAlgoOrder(t.Context(), arg)
	require.ErrorIs(t, err, errAlgoTypeRequired, "USDTMarginedFuturesNewAlgoOrder must reject an empty algo type")
	arg.AlgoType = "CONDITIONAL"
	_, err = e.USDTMarginedFuturesNewAlgoOrder(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "USDTMarginedFuturesNewAlgoOrder must reject an empty symbol")
	arg.Symbol = currency.NewBTCUSDT()
	_, err = e.USDTMarginedFuturesNewAlgoOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "USDTMarginedFuturesNewAlgoOrder must reject an empty side")
	arg.Side = SideSell
	_, err = e.USDTMarginedFuturesNewAlgoOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrTypeIsInvalid, "USDTMarginedFuturesNewAlgoOrder must reject an empty order type")
	arg.OrderType = "STOP"
	arg.Price = 80000
	arg.PriceMatch = "QUEUE"
	_, err = e.USDTMarginedFuturesNewAlgoOrder(t.Context(), arg)
	require.ErrorIs(t, err, errPriceMatchWithPrice, "USDTMarginedFuturesNewAlgoOrder must reject a price match with a price")
	arg.PriceMatch = ""
	arg.ClosePosition = true
	arg.Quantity = 0.01
	_, err = e.USDTMarginedFuturesNewAlgoOrder(t.Context(), arg)
	require.ErrorIs(t, err, errClosePositionWithQuantity, "USDTMarginedFuturesNewAlgoOrder must reject a close position with a quantity")
	arg.Quantity = 0
	arg.ReduceOnly = true
	_, err = e.USDTMarginedFuturesNewAlgoOrder(t.Context(), arg)
	require.ErrorIs(t, err, errClosePositionWithQuantity, "USDTMarginedFuturesNewAlgoOrder must reject a close position with reduce only")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	// The cases share e in order, so each also checks that a request keeps nothing from the last
	for _, tc := range []*USDTMarginedFuturesNewAlgoOrderRequest{
		{
			AlgoType: "CONDITIONAL", Symbol: currency.NewBTCUSDT(), Side: "SELL", PositionSide: "LONG", OrderType: "TAKE_PROFIT",
			TimeInForce: "GTD", Quantity: 0.01, TriggerPrice: 90000, WorkingType: "MARK_PRICE", PriceMatch: "QUEUE",
			PriceProtect: true, ClientAlgoID: "6B2I9XVcJpCjqPAJ4YoFX7", NewOrderResponseType: "RESULT",
			SelfTradePreventionMode: "EXPIRE_MAKER", GoodTillDate: time.UnixMilli(1750550400000),
		},
		{
			AlgoType: "CONDITIONAL", Symbol: currency.NewBTCUSDT(), Side: "SELL", OrderType: "TRAILING_STOP_MARKET",
			Quantity: 0.01, ReduceOnly: true, ActivatePrice: 89500, CallbackRate: 0.5,
		},
		{AlgoType: "CONDITIONAL", Symbol: currency.NewBTCUSDT(), Side: "SELL", OrderType: "STOP_MARKET", TriggerPrice: 80000, ClosePosition: true},
		{AlgoType: "CONDITIONAL", Symbol: currency.NewBTCUSDT(), Side: "SELL", OrderType: "STOP", Quantity: 0.01, Price: 80000, TriggerPrice: 80500},
	} {
		t.Run(subtestName(string(tc.OrderType)), func(t *testing.T) {
			result, err := e.USDTMarginedFuturesNewAlgoOrder(t.Context(), tc)
			require.NoErrorf(t, err, "USDTMarginedFuturesNewAlgoOrder must not error for order type %s", tc.OrderType)
			if mockTests && !e.HTTPRecording {
				exp := &USDTMarginedFuturesNewAlgoOrderResponse{
					AlgoID:                  2146760,
					ClientAlgoID:            "6B2I9XVcJpCjqPAJ4YoFX7",
					AlgoType:                "CONDITIONAL",
					OrderType:               "TAKE_PROFIT",
					Symbol:                  "BTCUSDT",
					Side:                    "SELL",
					PositionSide:            "LONG",
					TimeInForce:             "GTD",
					Quantity:                0.01,
					AlgoStatus:              "NEW",
					TriggerPrice:            90000,
					Price:                   90000,
					IcebergQuantity:         "null",
					SelfTradePreventionMode: "EXPIRE_MAKER",
					WorkingType:             "MARK_PRICE",
					PriceMatch:              "QUEUE",
					ClosePosition:           true,
					PriceProtect:            true,
					ReduceOnly:              true,
					CreateTime:              types.Time(time.UnixMilli(1750485492076)),
					UpdateTime:              types.Time(time.UnixMilli(1750485492076)),
					TriggerTime:             types.Time(time.UnixMilli(1750514545091)),
					GoodTillDate:            types.Time(time.Unix(1750550400, 0)),
					ActivatePrice:           89500,
					CallbackRate:            0.5,
				}
				assert.Equal(t, exp, result, "USDTMarginedFuturesNewAlgoOrder should decode every field")
			}
		})
	}
}

func TestNewAlgoOrderParams(t *testing.T) {
	t.Parallel()
	conditional := func(orderType OrderType) *USDTMarginedFuturesNewAlgoOrderRequest {
		return &USDTMarginedFuturesNewAlgoOrderRequest{AlgoType: AlgoTypeConditional, Symbol: currency.NewBTCUSDT(), Side: SideSell, OrderType: orderType}
	}
	withPriceMatch := conditional(OrderTypeStop)
	withPriceMatch.Price, withPriceMatch.TriggerPrice, withPriceMatch.PriceMatch = 80000, 80500, PriceMatchQueue
	goodTillDate := conditional(OrderTypeStop)
	goodTillDate.Price, goodTillDate.TriggerPrice, goodTillDate.TimeInForce = 80000, 80500, TimeInForceGoodTillDate
	matchedGoodTillDate := conditional(OrderTypeTakeProfit)
	matchedGoodTillDate.TriggerPrice, matchedGoodTillDate.PriceMatch, matchedGoodTillDate.TimeInForce = 80500, PriceMatchQueue, TimeInForceGoodTillDate
	closeWithQuantity := conditional(OrderTypeStopMarket)
	closeWithQuantity.TriggerPrice, closeWithQuantity.ClosePosition, closeWithQuantity.Quantity = 80000, true, 0.01
	closeReduceOnly := conditional(OrderTypeStopMarket)
	closeReduceOnly.TriggerPrice, closeReduceOnly.ClosePosition, closeReduceOnly.ReduceOnly = 80000, true, true
	for _, tc := range []struct {
		name string
		ex   *Exchange
		a    asset.Item // asset.USDTMarginedFutures when unset
		arg  *USDTMarginedFuturesNewAlgoOrderRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "empty algo type", arg: &USDTMarginedFuturesNewAlgoOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, OrderType: OrderTypeStopMarket}, err: errAlgoTypeRequired},
		{name: "empty symbol", arg: &USDTMarginedFuturesNewAlgoOrderRequest{AlgoType: AlgoTypeConditional, Side: SideSell, OrderType: OrderTypeStopMarket}, err: currency.ErrCurrencyPairEmpty},
		{name: "empty side", arg: &USDTMarginedFuturesNewAlgoOrderRequest{AlgoType: AlgoTypeConditional, Symbol: currency.NewBTCUSDT(), OrderType: OrderTypeStopMarket}, err: order.ErrSideIsInvalid},
		{name: "empty order type", arg: conditional(""), err: order.ErrTypeIsInvalid},
		{name: "price match with a price", arg: withPriceMatch, err: errPriceMatchWithPrice},
		{name: "good till date without a date", arg: goodTillDate, err: common.ErrDateUnset},
		{name: "COIN-margined good till date at a price match without a date", a: asset.CoinMarginedFutures, arg: matchedGoodTillDate, err: common.ErrDateUnset},
		{name: "close position with a quantity", arg: closeWithQuantity, err: errClosePositionWithQuantity},
		{name: "close position with reduce only", arg: closeReduceOnly, err: errClosePositionWithQuantity},
		{name: "symbol without a pair format", ex: new(Exchange), arg: conditional(OrderTypeStopMarket), err: currency.ErrPairManagerNotInitialised},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := cmp.Or(tc.ex, e).newAlgoOrderParams(tc.arg, cmp.Or(tc.a, asset.USDTMarginedFutures))
			require.ErrorIs(t, err, tc.err, "newAlgoOrderParams must return the expected error")
			assert.Nil(t, params, "newAlgoOrderParams should return no parameters")
		})
	}

	for _, tc := range []struct {
		name string
		a    asset.Item
		arg  *USDTMarginedFuturesNewAlgoOrderRequest
		exp  url.Values
	}{
		{
			name: "USDT-margined take profit at a price match",
			a:    asset.USDTMarginedFutures,
			arg: &USDTMarginedFuturesNewAlgoOrderRequest{
				AlgoType: AlgoTypeConditional, Symbol: currency.NewPairWithDelimiter("btc", "usdt", currency.DashDelimiter), Side: SideSell,
				PositionSide: PositionSideLong, OrderType: OrderTypeTakeProfit, TimeInForce: TimeInForceGoodTillDate, Quantity: 0.01,
				TriggerPrice: 90000, WorkingType: WorkingTypeMarkPrice, PriceMatch: PriceMatchQueue, PriceProtect: true,
				ClientAlgoID: "6B2I9XVcJpCjqPAJ4YoFX7", NewOrderResponseType: NewOrderResponseTypeResult,
				SelfTradePreventionMode: SelfTradePreventionModeExpireMaker, GoodTillDate: time.UnixMilli(1750550400000),
			},
			exp: url.Values{
				"algoType": {"CONDITIONAL"}, "symbol": {"BTCUSDT"}, "side": {"SELL"}, "positionSide": {"LONG"}, "type": {"TAKE_PROFIT"},
				"timeInForce": {"GTD"}, "quantity": {"0.01"}, "triggerPrice": {"90000"}, "workingType": {"MARK_PRICE"}, "priceMatch": {"QUEUE"},
				"priceProtect": {"true"}, "clientAlgoId": {"6B2I9XVcJpCjqPAJ4YoFX7"}, "newOrderRespType": {"RESULT"},
				"selfTradePreventionMode": {"EXPIRE_MAKER"}, "goodTillDate": {"1750550400000"},
			},
		},
		{
			name: "USDT-margined reduce only trailing stop",
			a:    asset.USDTMarginedFutures,
			arg: &USDTMarginedFuturesNewAlgoOrderRequest{
				AlgoType: AlgoTypeConditional, Symbol: currency.NewBTCUSDT(), Side: SideSell, OrderType: OrderTypeTrailingStopMarket,
				Quantity: 0.01, ReduceOnly: true, ActivatePrice: 89500, CallbackRate: 0.5,
			},
			exp: url.Values{
				"algoType": {"CONDITIONAL"}, "symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"TRAILING_STOP_MARKET"}, "quantity": {"0.01"},
				"reduceOnly": {"true"}, "activatePrice": {"89500"}, "callbackRate": {"0.5"},
			},
		},
		{
			name: "USDT-margined stop market closing the position",
			a:    asset.USDTMarginedFutures,
			arg: &USDTMarginedFuturesNewAlgoOrderRequest{
				AlgoType: AlgoTypeConditional, Symbol: currency.NewBTCUSDT(), Side: SideSell, OrderType: OrderTypeStopMarket, TriggerPrice: 80000,
				ClosePosition: true,
			},
			exp: url.Values{"algoType": {"CONDITIONAL"}, "symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"STOP_MARKET"}, "triggerPrice": {"80000"}, "closePosition": {"true"}},
		},
		{
			name: "USDT-margined stop market closing the position at a fractional trigger price",
			a:    asset.USDTMarginedFutures,
			arg: &USDTMarginedFuturesNewAlgoOrderRequest{
				AlgoType: AlgoTypeConditional, Symbol: currency.NewBTCUSDT(), Side: SideSell, OrderType: OrderTypeStopMarket, TriggerPrice: 80000.4,
				ClosePosition: true,
			},
			exp: url.Values{"algoType": {"CONDITIONAL"}, "symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"STOP_MARKET"}, "triggerPrice": {"80000.4"}, "closePosition": {"true"}},
		},
		{
			name: "USDT-margined stop with price protection at a fractional price",
			a:    asset.USDTMarginedFutures,
			arg: &USDTMarginedFuturesNewAlgoOrderRequest{
				AlgoType: AlgoTypeConditional, Symbol: currency.NewBTCUSDT(), Side: SideBuy, OrderType: OrderTypeStop, TimeInForce: TimeInForceGoodTillCancel,
				Quantity: 0.01, Price: 80000.5, TriggerPrice: 79500, PriceProtect: true,
			},
			exp: url.Values{
				"algoType": {"CONDITIONAL"}, "symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"STOP"}, "timeInForce": {"GTC"}, "quantity": {"0.01"},
				"price": {"80000.5"}, "triggerPrice": {"79500"}, "priceProtect": {"true"},
			},
		},
		{
			name: "USDT-margined trailing stop at a fractional activation price",
			a:    asset.USDTMarginedFutures,
			arg: &USDTMarginedFuturesNewAlgoOrderRequest{
				AlgoType: AlgoTypeConditional, Symbol: currency.NewBTCUSDT(), Side: SideSell, OrderType: OrderTypeTrailingStopMarket, Quantity: 0.01,
				ActivatePrice: 89500.4, CallbackRate: 0.5,
			},
			exp: url.Values{
				"algoType": {"CONDITIONAL"}, "symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"TRAILING_STOP_MARKET"}, "quantity": {"0.01"},
				"activatePrice": {"89500.4"}, "callbackRate": {"0.5"},
			},
		},
		{
			name: "USDT-margined delivery contract reduce only stop at a price match",
			a:    asset.USDTMarginedFutures,
			arg: &USDTMarginedFuturesNewAlgoOrderRequest{
				AlgoType: AlgoTypeConditional, Symbol: currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("261225")), Side: SideSell,
				OrderType: OrderTypeStop, TimeInForce: TimeInForceGoodTillCancel, Quantity: 0.01, TriggerPrice: 80500, PriceMatch: PriceMatchOpponent,
				ReduceOnly: true,
			},
			exp: url.Values{
				"algoType": {"CONDITIONAL"}, "symbol": {"BTCUSDT_261225"}, "side": {"SELL"}, "type": {"STOP"}, "timeInForce": {"GTC"}, "quantity": {"0.01"},
				"triggerPrice": {"80500"}, "priceMatch": {"OPPONENT"}, "reduceOnly": {"true"},
			},
		},
		{
			name: "coin-margined stop at a price",
			a:    asset.CoinMarginedFutures,
			arg: &USDTMarginedFuturesNewAlgoOrderRequest{
				AlgoType: AlgoTypeConditional, Symbol: currency.NewPairWithDelimiter("btcusd", "perp", currency.UnderscoreDelimiter), Side: SideBuy,
				PositionSide: PositionSideShort, OrderType: OrderTypeStop, TimeInForce: TimeInForceGoodTillCancel, Quantity: 1, Price: 80000,
				TriggerPrice: 79500, WorkingType: WorkingTypeContractPrice, ClientAlgoID: "gct-cm-stop",
			},
			exp: url.Values{
				"algoType": {"CONDITIONAL"}, "symbol": {"BTCUSD_PERP"}, "side": {"BUY"}, "positionSide": {"SHORT"}, "type": {"STOP"},
				"timeInForce": {"GTC"}, "quantity": {"1"}, "price": {"80000"}, "triggerPrice": {"79500"}, "workingType": {"CONTRACT_PRICE"},
				"clientAlgoId": {"gct-cm-stop"},
			},
		},
		{
			name: "coin-margined delivery contract stop market",
			a:    asset.CoinMarginedFutures,
			arg: &USDTMarginedFuturesNewAlgoOrderRequest{
				AlgoType: AlgoTypeConditional, Symbol: currency.NewPair(currency.NewCode("BTCUSD"), currency.NewCode("261225")), Side: SideSell,
				OrderType: OrderTypeStopMarket, Quantity: 1, TriggerPrice: 70000,
			},
			exp: url.Values{"algoType": {"CONDITIONAL"}, "symbol": {"BTCUSD_261225"}, "side": {"SELL"}, "type": {"STOP_MARKET"}, "quantity": {"1"}, "triggerPrice": {"70000"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := e.newAlgoOrderParams(tc.arg, tc.a)
			require.NoErrorf(t, err, "newAlgoOrderParams must not error for a %s", tc.name)
			assert.Equalf(t, tc.exp, params, "newAlgoOrderParams should build the parameters of a %s", tc.name)
		})
	}

	// Each option beside only what its order type requires, on either side, so that no option is sent only with another
	// or only on one side
	for _, tc := range []struct {
		name string
		arg  USDTMarginedFuturesNewAlgoOrderRequest // without its algo type, symbol and side
		exp  url.Values                             // without them too
	}{
		{
			"stop market with a position side alone",
			USDTMarginedFuturesNewAlgoOrderRequest{OrderType: OrderTypeStopMarket, Quantity: 0.002, TriggerPrice: 70000, PositionSide: PositionSideLong},
			url.Values{"type": {"STOP_MARKET"}, "quantity": {"0.002"}, "triggerPrice": {"70000"}, "positionSide": {"LONG"}},
		},
		{
			"stop market triggered by the mark price alone",
			USDTMarginedFuturesNewAlgoOrderRequest{OrderType: OrderTypeStopMarket, Quantity: 0.002, TriggerPrice: 70000, WorkingType: WorkingTypeMarkPrice},
			url.Values{"type": {"STOP_MARKET"}, "quantity": {"0.002"}, "triggerPrice": {"70000"}, "workingType": {"MARK_PRICE"}},
		},
		{
			"stop market with price protection alone",
			USDTMarginedFuturesNewAlgoOrderRequest{OrderType: OrderTypeStopMarket, Quantity: 0.002, TriggerPrice: 70000, PriceProtect: true},
			url.Values{"type": {"STOP_MARKET"}, "quantity": {"0.002"}, "triggerPrice": {"70000"}, "priceProtect": {"true"}},
		},
		{
			"stop market with reduce only alone",
			USDTMarginedFuturesNewAlgoOrderRequest{OrderType: OrderTypeStopMarket, Quantity: 0.002, TriggerPrice: 70000, ReduceOnly: true},
			url.Values{"type": {"STOP_MARKET"}, "quantity": {"0.002"}, "triggerPrice": {"70000"}, "reduceOnly": {"true"}},
		},
		{
			"stop market with a client algo ID alone",
			USDTMarginedFuturesNewAlgoOrderRequest{OrderType: OrderTypeStopMarket, Quantity: 0.002, TriggerPrice: 70000, ClientAlgoID: "gct-um-stop"},
			url.Values{"type": {"STOP_MARKET"}, "quantity": {"0.002"}, "triggerPrice": {"70000"}, "clientAlgoId": {"gct-um-stop"}},
		},
		{
			"stop market with a response type alone",
			USDTMarginedFuturesNewAlgoOrderRequest{OrderType: OrderTypeStopMarket, Quantity: 0.002, TriggerPrice: 70000, NewOrderResponseType: NewOrderResponseTypeResult},
			url.Values{"type": {"STOP_MARKET"}, "quantity": {"0.002"}, "triggerPrice": {"70000"}, "newOrderRespType": {"RESULT"}},
		},
		{
			"stop market closing the position alone",
			USDTMarginedFuturesNewAlgoOrderRequest{OrderType: OrderTypeStopMarket, TriggerPrice: 70000, ClosePosition: true},
			url.Values{"type": {"STOP_MARKET"}, "triggerPrice": {"70000"}, "closePosition": {"true"}},
		},
		{
			"take profit market closing the position alone",
			USDTMarginedFuturesNewAlgoOrderRequest{OrderType: OrderTypeTakeProfitMarket, TriggerPrice: 90000, ClosePosition: true},
			url.Values{"type": {"TAKE_PROFIT_MARKET"}, "triggerPrice": {"90000"}, "closePosition": {"true"}},
		},
		{
			"stop market closing the position with price protection alone",
			USDTMarginedFuturesNewAlgoOrderRequest{OrderType: OrderTypeStopMarket, TriggerPrice: 70000, ClosePosition: true, PriceProtect: true},
			url.Values{"type": {"STOP_MARKET"}, "triggerPrice": {"70000"}, "closePosition": {"true"}, "priceProtect": {"true"}},
		},
		{
			"stop at a price alone",
			USDTMarginedFuturesNewAlgoOrderRequest{OrderType: OrderTypeStop, Quantity: 0.01, Price: 80000, TriggerPrice: 80500},
			url.Values{"type": {"STOP"}, "quantity": {"0.01"}, "price": {"80000"}, "triggerPrice": {"80500"}},
		},
		{
			"stop at a price match alone",
			USDTMarginedFuturesNewAlgoOrderRequest{OrderType: OrderTypeStop, Quantity: 0.01, TriggerPrice: 80500, PriceMatch: PriceMatchQueue},
			url.Values{"type": {"STOP"}, "quantity": {"0.01"}, "triggerPrice": {"80500"}, "priceMatch": {"QUEUE"}},
		},
		{
			"stop with a time in force alone",
			USDTMarginedFuturesNewAlgoOrderRequest{OrderType: OrderTypeStop, Quantity: 0.01, Price: 80000, TriggerPrice: 80500, TimeInForce: TimeInForceGoodTillCancel},
			url.Values{"type": {"STOP"}, "quantity": {"0.01"}, "price": {"80000"}, "triggerPrice": {"80500"}, "timeInForce": {"GTC"}},
		},
		{
			"stop with self-trade prevention alone",
			USDTMarginedFuturesNewAlgoOrderRequest{OrderType: OrderTypeStop, Quantity: 0.01, Price: 80000, TriggerPrice: 80500, SelfTradePreventionMode: SelfTradePreventionModeExpireMaker},
			url.Values{"type": {"STOP"}, "quantity": {"0.01"}, "price": {"80000"}, "triggerPrice": {"80500"}, "selfTradePreventionMode": {"EXPIRE_MAKER"}},
		},
		{
			"stop good till a date alone",
			USDTMarginedFuturesNewAlgoOrderRequest{
				OrderType: OrderTypeStop, Quantity: 0.01, Price: 80000, TriggerPrice: 80500, TimeInForce: TimeInForceGoodTillDate, GoodTillDate: time.UnixMilli(1750550400000),
			},
			url.Values{"type": {"STOP"}, "quantity": {"0.01"}, "price": {"80000"}, "triggerPrice": {"80500"}, "timeInForce": {"GTD"}, "goodTillDate": {"1750550400000"}},
		},
		{
			"trailing stop at a callback rate alone",
			USDTMarginedFuturesNewAlgoOrderRequest{OrderType: OrderTypeTrailingStopMarket, Quantity: 0.002, CallbackRate: 1.5},
			url.Values{"type": {"TRAILING_STOP_MARKET"}, "quantity": {"0.002"}, "callbackRate": {"1.5"}},
		},
		{
			"trailing stop with an activation price alone",
			USDTMarginedFuturesNewAlgoOrderRequest{OrderType: OrderTypeTrailingStopMarket, Quantity: 0.002, CallbackRate: 1.5, ActivatePrice: 92000},
			url.Values{"type": {"TRAILING_STOP_MARKET"}, "quantity": {"0.002"}, "callbackRate": {"1.5"}, "activatePrice": {"92000"}},
		},
		{
			"trailing stop triggered by the mark price alone",
			USDTMarginedFuturesNewAlgoOrderRequest{OrderType: OrderTypeTrailingStopMarket, Quantity: 0.002, CallbackRate: 1.5, WorkingType: WorkingTypeMarkPrice},
			url.Values{"type": {"TRAILING_STOP_MARKET"}, "quantity": {"0.002"}, "callbackRate": {"1.5"}, "workingType": {"MARK_PRICE"}},
		},
	} {
		for _, side := range []Side{SideBuy, SideSell} {
			t.Run(string(side)+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				arg := tc.arg
				arg.AlgoType, arg.Symbol, arg.Side = AlgoTypeConditional, currency.NewBTCUSDT(), side
				exp := url.Values{"algoType": {"CONDITIONAL"}, "symbol": {"BTCUSDT"}, "side": {string(side)}}
				maps.Copy(exp, tc.exp)
				params, err := e.newAlgoOrderParams(&arg, asset.USDTMarginedFutures)
				require.NoErrorf(t, err, "newAlgoOrderParams must not error for a %s %s", side, tc.name)
				assert.Equalf(t, exp, params, "newAlgoOrderParams should build the parameters of a %s %s", side, tc.name)
			})
		}
	}
}

func TestUSDTMarginedFuturesCancelAlgoOrder(t *testing.T) {
	t.Parallel()
	_, err := e.USDTMarginedFuturesCancelAlgoOrder(t.Context(), 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "USDTMarginedFuturesCancelAlgoOrder must reject a missing algo ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.USDTMarginedFuturesCancelAlgoOrder(t.Context(), 2146760, "")
	require.NoError(t, err, "USDTMarginedFuturesCancelAlgoOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &USDTMarginedFuturesCancelAlgoOrderResponse{
			AlgoID:       2146760,
			ClientAlgoID: "6B2I9XVcJpCjqPAJ4YoFX7",
			Code:         200,
			Message:      "success",
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesCancelAlgoOrder should decode every field")
	}
}

func TestAlgoOrderIDParams(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		algoID       uint64
		clientAlgoID string
		exp          url.Values
		err          error
	}{
		{name: "no ID", err: order.ErrOrderIDNotSet},
		{name: "algo ID", algoID: 3000000123, exp: url.Values{"algoId": {"3000000123"}}},
		{name: "algo ID wider than 32 bits", algoID: 20072994037, exp: url.Values{"algoId": {"20072994037"}}},
		{name: "client algo ID", clientAlgoID: "gct-algo", exp: url.Values{"clientAlgoId": {"gct-algo"}}},
		{name: "both IDs", algoID: 3000000123, clientAlgoID: "gct-algo", exp: url.Values{"algoId": {"3000000123"}}},
		{name: "client algo ID with a slash and a colon", clientAlgoID: "Desk/A:B", exp: url.Values{"clientAlgoId": {"Desk/A:B"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := algoOrderIDParams(tc.algoID, tc.clientAlgoID)
			require.ErrorIs(t, err, tc.err, "algoOrderIDParams must return the expected error")
			assert.Equal(t, tc.exp, params, "algoOrderIDParams should identify the algo order by its algo ID, or else its client algo ID")
		})
	}
}

func TestUSDTMarginedFuturesCancelAllAlgoOpenOrders(t *testing.T) {
	t.Parallel()
	err := e.USDTMarginedFuturesCancelAllAlgoOpenOrders(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "USDTMarginedFuturesCancelAllAlgoOpenOrders must reject an empty symbol")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	assert.NoError(t, e.USDTMarginedFuturesCancelAllAlgoOpenOrders(t.Context(), currency.NewBTCUSDT()), "USDTMarginedFuturesCancelAllAlgoOpenOrders should not error")
}

func TestUSDTMarginedFuturesCancelAllOpenOrders(t *testing.T) {
	t.Parallel()
	err := e.USDTMarginedFuturesCancelAllOpenOrders(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "USDTMarginedFuturesCancelAllOpenOrders must reject an empty symbol")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	assert.NoError(t, e.USDTMarginedFuturesCancelAllOpenOrders(t.Context(), currency.NewBTCUSDT()), "USDTMarginedFuturesCancelAllOpenOrders should not error")
}

func TestUSDTMarginedFuturesModifyMultipleOrders(t *testing.T) {
	t.Parallel()
	_, err := e.USDTMarginedFuturesModifyMultipleOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrEmptyParams, "USDTMarginedFuturesModifyMultipleOrders must reject an empty batch")
	_, err = e.USDTMarginedFuturesModifyMultipleOrders(t.Context(), []USDTMarginedFuturesModifyOrderRequest{{}})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "USDTMarginedFuturesModifyMultipleOrders must validate every order")
	_, err = e.USDTMarginedFuturesModifyMultipleOrders(t.Context(), []USDTMarginedFuturesModifyOrderRequest{{OrderID: 1, ReduceOnly: true}})
	require.ErrorIs(t, err, errBatchModifyReduceOnly, "USDTMarginedFuturesModifyMultipleOrders must reject reduce only")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.USDTMarginedFuturesModifyMultipleOrders(t.Context(), []USDTMarginedFuturesModifyOrderRequest{
		{OrderID: 20072994037, Symbol: currency.NewBTCUSDT(), Side: "BUY", Quantity: 1, Price: 30005, ModifyID: 1},
		{OrigClientOrderID: "myOrder1", Symbol: currency.NewBTCUSDT(), Side: "SELL", Quantity: 0.5, PriceMatch: "QUEUE"},
	})
	require.NoError(t, err, "USDTMarginedFuturesModifyMultipleOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesModifyBatchOrderResponse{
			{
				ClientOrderID:           "LJ9R4QZDihCaS8UAOOLpgW",
				ExecutedQuantity:        0.5,
				OrderID:                 20072994037,
				OriginalQuantity:        1,
				Price:                   30005,
				ReduceOnly:              true,
				Side:                    "BUY",
				PositionSide:            "LONG",
				Status:                  "PARTIALLY_FILLED",
				StopPrice:               79000,
				ClosePosition:           true,
				Symbol:                  "BTCUSDT",
				TimeInForce:             "GTD",
				Type:                    "LIMIT",
				OriginalType:            "TAKE_PROFIT",
				UpdateTime:              types.Time(time.Unix(1744118400, 0)),
				WorkingType:             "MARK_PRICE",
				PriceProtect:            true,
				PriceMatch:              "QUEUE",
				SelfTradePreventionMode: "EXPIRE_MAKER",
				GoodTillDate:            types.Time(time.Unix(1744300800, 0)),
				CumulativeQuantity:      0.5,
				Pair:                    "BTCUSDT",
				ModifyID:                1,
			},
			{
				Code:    -2022,
				Message: "ReduceOnly Order is rejected.",
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesModifyMultipleOrders should decode every field")
	}
}

func TestUSDTMarginedFuturesPlaceBatchOrders(t *testing.T) {
	t.Parallel()
	_, err := e.USDTMarginedFuturesPlaceBatchOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrEmptyParams, "USDTMarginedFuturesPlaceBatchOrders must reject an empty batch")
	_, err = e.USDTMarginedFuturesPlaceBatchOrders(t.Context(), []USDTMarginedFuturesNewOrderRequest{{}})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "USDTMarginedFuturesPlaceBatchOrders must validate every order")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.USDTMarginedFuturesPlaceBatchOrders(t.Context(), []USDTMarginedFuturesNewOrderRequest{
		{Symbol: currency.NewBTCUSDT(), Side: "BUY", OrderType: "LIMIT", TimeInForce: "GTC", Quantity: 0.002, Price: 80000, NewClientOrderID: "testOrder"},
		{Symbol: currency.NewBTCUSDT(), Side: "SELL", OrderType: "MARKET", Quantity: 0.002, ReduceOnly: true},
	})
	require.NoError(t, err, "USDTMarginedFuturesPlaceBatchOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesPlaceBatchOrderResponse{
			{
				ClientOrderID:           "testOrder",
				ExecutedQuantity:        0.001,
				OrderID:                 22542179,
				OriginalQuantity:        0.002,
				Price:                   80000,
				ReduceOnly:              true,
				Side:                    "BUY",
				PositionSide:            "LONG",
				Status:                  "PARTIALLY_FILLED",
				StopPrice:               79000,
				ClosePosition:           true,
				Symbol:                  "BTCUSDT",
				TimeInForce:             "GTD",
				Type:                    "LIMIT",
				OriginalType:            "TAKE_PROFIT",
				UpdateTime:              types.Time(time.Unix(1744118400, 0)),
				WorkingType:             "MARK_PRICE",
				PriceProtect:            true,
				PriceMatch:              "QUEUE",
				SelfTradePreventionMode: "EXPIRE_MAKER",
				GoodTillDate:            types.Time(time.Unix(1744300800, 0)),
				CumulativeQuantity:      0.001,
			},
			{
				Code:    -2022,
				Message: "ReduceOnly Order is rejected.",
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesPlaceBatchOrders should decode every field")
	}
}

func TestUSDTMarginedFuturesBatchItem(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		params url.Values
		exp    map[string]string
	}{
		{"no parameters", nil, map[string]string{}},
		{
			"a limit order's parameters",
			url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "timeInForce": {"GTC"}, "quantity": {"0.002"}, "price": {"80000"}, "newClientOrderId": {"testOrder"}},
			map[string]string{"symbol": "BTCUSDT", "side": "BUY", "type": "LIMIT", "timeInForce": "GTC", "quantity": "0.002", "price": "80000", "newClientOrderId": "testOrder"},
		},
		{
			"a reduce only market order's parameters",
			url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"MARKET"}, "reduceOnly": {"true"}, "quantity": {"0.002"}},
			map[string]string{"symbol": "BTCUSDT", "side": "SELL", "type": "MARKET", "reduceOnly": "true", "quantity": "0.002"},
		},
		{
			"a modification's parameters",
			url.Values{"origClientOrderId": {"myOrder1"}, "symbol": {"BTCUSDT"}, "side": {"SELL"}, "quantity": {"0.5"}, "priceMatch": {"QUEUE"}},
			map[string]string{"origClientOrderId": "myOrder1", "symbol": "BTCUSDT", "side": "SELL", "quantity": "0.5", "priceMatch": "QUEUE"},
		},
		{
			"a modification's parameters by order ID",
			url.Values{"orderId": {"20072994037"}, "symbol": {"BTCUSDT"}, "side": {"BUY"}, "quantity": {"1"}, "price": {"30005"}, "modifyId": {"1"}},
			map[string]string{"orderId": "20072994037", "symbol": "BTCUSDT", "side": "BUY", "quantity": "1", "price": "30005", "modifyId": "1"},
		},
		{
			"a reduce only limit order's parameters at a price match",
			url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"LIMIT"}, "timeInForce": {"GTC"}, "reduceOnly": {"true"}, "quantity": {"0.002"}, "priceMatch": {"QUEUE"}},
			map[string]string{"symbol": "BTCUSDT", "side": "SELL", "type": "LIMIT", "timeInForce": "GTC", "reduceOnly": "true", "quantity": "0.002", "priceMatch": "QUEUE"},
		},
		{
			"a good till date limit order's parameters",
			url.Values{
				"symbol": {"BTCUSDT"}, "side": {"BUY"}, "positionSide": {"LONG"}, "type": {"LIMIT"}, "timeInForce": {"GTD"}, "quantity": {"0.002"}, "price": {"80000"},
				"newClientOrderId": {"testOrder"}, "newOrderRespType": {"RESULT"}, "selfTradePreventionMode": {"EXPIRE_MAKER"}, "goodTillDate": {"1744300800000"},
			},
			map[string]string{
				"symbol": "BTCUSDT", "side": "BUY", "positionSide": "LONG", "type": "LIMIT", "timeInForce": "GTD", "quantity": "0.002", "price": "80000",
				"newClientOrderId": "testOrder", "newOrderRespType": "RESULT", "selfTradePreventionMode": "EXPIRE_MAKER", "goodTillDate": "1744300800000",
			},
		},
		{
			"a limit order's parameters at a fractional price",
			url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"LIMIT"}, "timeInForce": {"GTC"}, "quantity": {"0.002"}, "price": {"80000.4"}},
			map[string]string{"symbol": "BTCUSDT", "side": "SELL", "type": "LIMIT", "timeInForce": "GTC", "quantity": "0.002", "price": "80000.4"},
		},
		{
			"a hedge mode market order's parameters",
			url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "positionSide": {"LONG"}, "type": {"MARKET"}, "quantity": {"0.002"}},
			map[string]string{"symbol": "BTCUSDT", "side": "SELL", "positionSide": "LONG", "type": "MARKET", "quantity": "0.002"},
		},
		{
			"a modification's parameters by order ID at a price match",
			url.Values{"orderId": {"20072994037"}, "symbol": {"BTCUSDT"}, "side": {"SELL"}, "quantity": {"0.002"}, "priceMatch": {"QUEUE"}},
			map[string]string{"orderId": "20072994037", "symbol": "BTCUSDT", "side": "SELL", "quantity": "0.002", "priceMatch": "QUEUE"},
		},
		{
			"a reduce only limit order's parameters at a price",
			url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"LIMIT"}, "timeInForce": {"GTC"}, "reduceOnly": {"true"}, "quantity": {"0.002"}, "price": {"80000.4"}},
			map[string]string{"symbol": "BTCUSDT", "side": "SELL", "type": "LIMIT", "timeInForce": "GTC", "reduceOnly": "true", "quantity": "0.002", "price": "80000.4"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, usdtMarginedFuturesBatchItem(tc.params), "usdtMarginedFuturesBatchItem should carry every parameter as a string")
		})
	}
}

func TestUSDTMarginedFuturesCancelBatchOrders(t *testing.T) {
	t.Parallel()
	_, err := e.USDTMarginedFuturesCancelBatchOrders(t.Context(), currency.EMPTYPAIR, []uint64{283194212}, nil)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "USDTMarginedFuturesCancelBatchOrders must reject an empty symbol")
	_, err = e.USDTMarginedFuturesCancelBatchOrders(t.Context(), currency.NewBTCUSDT(), nil, nil)
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "USDTMarginedFuturesCancelBatchOrders must reject an empty ID list")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.USDTMarginedFuturesCancelBatchOrders(t.Context(), currency.NewBTCUSDT(), []uint64{283194212}, []string{"myOrder2"})
	require.NoError(t, err, "USDTMarginedFuturesCancelBatchOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesCancelBatchOrderResponse{
			{
				ClientOrderID:           "myOrder1",
				ExecutedQuantity:        0.001,
				OrderID:                 283194212,
				OriginalQuantity:        0.002,
				Price:                   80000,
				ReduceOnly:              true,
				Side:                    "BUY",
				PositionSide:            "LONG",
				Status:                  "CANCELED",
				StopPrice:               79000,
				ClosePosition:           true,
				Symbol:                  "BTCUSDT",
				TimeInForce:             "GTD",
				Type:                    "LIMIT",
				OriginalType:            "TAKE_PROFIT",
				UpdateTime:              types.Time(time.Unix(1744118400, 0)),
				WorkingType:             "MARK_PRICE",
				PriceProtect:            true,
				PriceMatch:              "QUEUE",
				SelfTradePreventionMode: "EXPIRE_MAKER",
				GoodTillDate:            types.Time(time.Unix(1744300800, 0)),
				CumulativeQuantity:      0.001,
				ActivatePrice:           79500,
				PriceRate:               0.3,
			},
			{
				Code:    -2011,
				Message: "Unknown order sent.",
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesCancelBatchOrders should decode every field")
	}
}

func TestUSDTMarginedFuturesGetOrderData(t *testing.T) {
	t.Parallel()
	_, err := e.USDTMarginedFuturesGetOrderData(t.Context(), currency.EMPTYPAIR, 123, "")
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "USDTMarginedFuturesGetOrderData must reject an empty symbol")
	_, err = e.USDTMarginedFuturesGetOrderData(t.Context(), currency.NewBTCUSDT(), 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "USDTMarginedFuturesGetOrderData must reject a missing order ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.USDTMarginedFuturesGetOrderData(t.Context(), currency.NewBTCUSDT(), 123, "")
	require.NoError(t, err, "USDTMarginedFuturesGetOrderData must not error")
	if mockTests && !e.HTTPRecording {
		exp := &USDTMarginedFuturesOrderResponse{
			ClientOrderID:           "testOrder",
			ExecutedQuantity:        0.001,
			OrderID:                 123,
			OriginalQuantity:        0.002,
			Price:                   80000,
			ReduceOnly:              true,
			Side:                    "BUY",
			PositionSide:            "LONG",
			Status:                  "PARTIALLY_FILLED",
			StopPrice:               79000,
			ClosePosition:           true,
			Symbol:                  "BTCUSDT",
			TimeInForce:             "GTD",
			Type:                    "LIMIT",
			OriginalType:            "TAKE_PROFIT",
			UpdateTime:              types.Time(time.Unix(1744118400, 0)),
			WorkingType:             "MARK_PRICE",
			PriceProtect:            true,
			PriceMatch:              "QUEUE",
			SelfTradePreventionMode: "EXPIRE_MAKER",
			GoodTillDate:            types.Time(time.Unix(1744300800, 0)),
			AveragePrice:            80000,
			CumulativeQuote:         80,
			Time:                    types.Time(time.Unix(1744118000, 0)),
			ActivatePrice:           79500,
			PriceRate:               0.3,
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesGetOrderData should decode every field")
	}
}

func TestUSDTMarginedFuturesGetOrderDataAtRate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		ex            *Exchange
		symbol        currency.Pair
		orderID       uint64
		clientOrderID string
		err           error
	}{
		{"empty symbol", e, currency.EMPTYPAIR, 123, "gct-1", currency.ErrCurrencyPairEmpty},
		{"neither ID", e, currency.NewBTCUSDT(), 0, "", order.ErrOrderIDNotSet},
		{"symbol without a pair format", new(Exchange), currency.NewBTCUSDT(), 123, "gct-1", currency.ErrPairManagerNotInitialised},
		{"neither ID nor a pair format", new(Exchange), currency.NewBTCUSDT(), 0, "", currency.ErrPairManagerNotInitialised},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := tc.ex.usdtMarginedFuturesGetOrderDataAtRate(t.Context(), tc.symbol, tc.orderID, tc.clientOrderID, usdtMarginedFuturesDefaultRate)
			require.ErrorIs(t, err, tc.err, "usdtMarginedFuturesGetOrderDataAtRate must return the expected error")
			assert.Nil(t, result, "usdtMarginedFuturesGetOrderDataAtRate should return no order")
		})
	}

	// USDTMarginedFuturesGetOrderData looks an order up on the IP pool, and an untyped cancellation or modification on the
	// cancel pool
	for _, tc := range []struct {
		name          string
		symbol        currency.Pair
		orderID       uint64
		clientOrderID string
		limit         request.EndpointLimit
		query         string
		exp           USDTMarginedFuturesOrderResponse
	}{
		{"order ID", currency.NewBTCUSDT(), 123, "", usdtMarginedFuturesDefaultRate, "orderId=123&symbol=BTCUSDT", USDTMarginedFuturesOrderResponse{OrderID: 123, Symbol: "BTCUSDT"}},
		{"order ID for a cancellation", currency.NewBTCUSDT(), 123, "", usdtMarginedFuturesCancelRate, "orderId=123&symbol=BTCUSDT", USDTMarginedFuturesOrderResponse{OrderID: 123, Symbol: "BTCUSDT"}},
		{"largest order ID", currency.NewBTCUSDT(), 18446744073709551615, "", usdtMarginedFuturesDefaultRate, "orderId=18446744073709551615&symbol=BTCUSDT", USDTMarginedFuturesOrderResponse{OrderID: 18446744073709551615, Symbol: "BTCUSDT"}},
		{"client order ID", currency.NewPairWithDelimiter("btc", "usdt", currency.DashDelimiter), 0, "gct-1", usdtMarginedFuturesDefaultRate, "origClientOrderId=gct-1&symbol=BTCUSDT", USDTMarginedFuturesOrderResponse{OrderID: 123, Symbol: "BTCUSDT"}},
		{"client order ID for a cancellation", currency.NewBTCUSDT(), 0, "gct-1", usdtMarginedFuturesCancelRate, "origClientOrderId=gct-1&symbol=BTCUSDT", USDTMarginedFuturesOrderResponse{OrderID: 123, Symbol: "BTCUSDT"}},
		{"client order ID with a slash and a colon", currency.NewBTCUSDT(), 0, "Desk/A:B", usdtMarginedFuturesDefaultRate, "origClientOrderId=Desk%2FA%3AB&symbol=BTCUSDT", USDTMarginedFuturesOrderResponse{OrderID: 123, Symbol: "BTCUSDT"}},
		{"both IDs of a delivery contract's order", currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("261225")), 123, "gct-1", usdtMarginedFuturesDefaultRate, "orderId=123&origClientOrderId=gct-1&symbol=BTCUSDT_261225", USDTMarginedFuturesOrderResponse{OrderID: 123, Symbol: "BTCUSDT_261225"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clientOrderID := cmp.Or(tc.clientOrderID, "gct-1")
			reply := `{"symbol":"` + tc.exp.Symbol + `","orderId":` + strconv.FormatUint(tc.exp.OrderID, 10) + `,"clientOrderId":"` + clientOrderID + `","price":"80000.1","avgPrice":"80000.05","origQty":"0.002","executedQty":"0.001","cumQuote":"80.00005","side":"SELL","positionSide":"SHORT","status":"PARTIALLY_FILLED","time":1744118000000,"updateTime":1744118400000}`
			ex, sent := newExactRequestsExchange(t, exactRequest{"signed GET fapi.test/fapi/v1/order?" + tc.query, reply})
			limitRequestsTo(t, ex, tc.limit)
			result, err := ex.usdtMarginedFuturesGetOrderDataAtRate(t.Context(), tc.symbol, tc.orderID, tc.clientOrderID, tc.limit)
			require.NoError(t, err, "usdtMarginedFuturesGetOrderDataAtRate must not error")
			exp := tc.exp
			exp.ClientOrderID, exp.Price, exp.AveragePrice, exp.OriginalQuantity, exp.ExecutedQuantity, exp.CumulativeQuote = clientOrderID, 80000.1, 80000.05, 0.002, 0.001, 80.00005
			exp.Side, exp.PositionSide, exp.Status = SideSell, "SHORT", "PARTIALLY_FILLED"
			exp.Time, exp.UpdateTime = types.Time(time.UnixMilli(1744118000000)), types.Time(time.UnixMilli(1744118400000))
			assert.Equal(t, &exp, result, "usdtMarginedFuturesGetOrderDataAtRate should return the order asked for")
			assert.Equal(t, 1, sent(), "usdtMarginedFuturesGetOrderDataAtRate should send one request")
		})
	}
	for _, tc := range []struct {
		name     string
		reply    string
		refusal  *APIError
		notFound bool
	}{
		{"an order refused as not existing", `{"code":-2013,"msg":"Order does not exist."}`, &APIError{Code: -2013, Message: "Order does not exist."}, true},
		{"a lookup refused for its timestamp", `{"code":-1021,"msg":"Timestamp for this request is outside of the recvWindow."}`, &APIError{Code: -1021, Message: "Timestamp for this request is outside of the recvWindow."}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, _ := newExactRequestsExchange(t, exactRequest{"signed GET fapi.test/fapi/v1/order?orderId=1&symbol=BTCUSDT", tc.reply})
			result, err := ex.usdtMarginedFuturesGetOrderDataAtRate(t.Context(), currency.NewBTCUSDT(), 1, "", usdtMarginedFuturesDefaultRate)
			var apiErr *APIError
			require.ErrorAs(t, err, &apiErr, "usdtMarginedFuturesGetOrderDataAtRate must return the refusal")
			assert.Equal(t, tc.refusal, apiErr, "usdtMarginedFuturesGetOrderDataAtRate should return the refusal as sent")
			assert.ErrorIs(t, err, request.ErrBadStatus, "usdtMarginedFuturesGetOrderDataAtRate should return the refusal's HTTP status")
			if tc.notFound {
				assert.ErrorIs(t, err, order.ErrOrderNotFound, "usdtMarginedFuturesGetOrderDataAtRate should report the order as not found")
			} else {
				assert.NotErrorIs(t, err, order.ErrOrderNotFound, "usdtMarginedFuturesGetOrderDataAtRate should not report the order as not found")
			}
			assert.Nil(t, result, "usdtMarginedFuturesGetOrderDataAtRate should return no order")
		})
	}

	t.Run("mocked or live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		if mockTests && !e.HTTPRecording {
			result, err := e.usdtMarginedFuturesGetOrderDataAtRate(t.Context(), currency.NewBTCUSDT(), 123, "", usdtMarginedFuturesCancelRate)
			require.NoError(t, err, "usdtMarginedFuturesGetOrderDataAtRate must not error")
			exp := &USDTMarginedFuturesOrderResponse{
				ClientOrderID: "testOrder", ExecutedQuantity: 0.001, OrderID: 123, OriginalQuantity: 0.002, Price: 80000, ReduceOnly: true,
				Side: SideBuy, PositionSide: "LONG", Status: "PARTIALLY_FILLED", StopPrice: 79000, ClosePosition: true, Symbol: "BTCUSDT",
				TimeInForce: "GTD", Type: OrderTypeLimit, OriginalType: "TAKE_PROFIT", UpdateTime: types.Time(time.UnixMilli(1744118400000)),
				WorkingType: "MARK_PRICE", PriceProtect: true, PriceMatch: "QUEUE", SelfTradePreventionMode: "EXPIRE_MAKER",
				GoodTillDate: types.Time(time.UnixMilli(1744300800000)), AveragePrice: 80000, CumulativeQuote: 80,
				Time: types.Time(time.UnixMilli(1744118000000)), ActivatePrice: 79500, PriceRate: 0.3,
			}
			assert.Equal(t, exp, result, "usdtMarginedFuturesGetOrderDataAtRate should decode every field")
			return
		}
		// liveTestOrderID is the order ID of a USDⓈ-M order of the account's on BTCUSDT. Please supply your own for live
		// testing
		liveTestOrderID := uint64(0)
		if liveTestOrderID == 0 {
			t.Skip("liveTestOrderID names no order of the account's to look up")
		}
		result, err := e.usdtMarginedFuturesGetOrderDataAtRate(t.Context(), currency.NewBTCUSDT(), liveTestOrderID, "", usdtMarginedFuturesCancelRate)
		require.NoError(t, err, "usdtMarginedFuturesGetOrderDataAtRate must not error")
		require.NotNil(t, result, "usdtMarginedFuturesGetOrderDataAtRate must return the order")
		assert.Equal(t, liveTestOrderID, result.OrderID, "usdtMarginedFuturesGetOrderDataAtRate should return the order asked for")
		assert.NotEmpty(t, result.Status, "usdtMarginedFuturesGetOrderDataAtRate should return the order's status")
	})
	t.Run("an order Binance does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.usdtMarginedFuturesGetOrderDataAtRate(t.Context(), currency.NewBTCUSDT(), 1, "", usdtMarginedFuturesDefaultRate)
		require.ErrorIs(t, err, order.ErrOrderNotFound, "usdtMarginedFuturesGetOrderDataAtRate must report the order as not found")
		assert.Nil(t, result, "usdtMarginedFuturesGetOrderDataAtRate should return no order")
	})
}

func TestUSDTMarginedFuturesOrderIDParams(t *testing.T) {
	t.Parallel()
	symbol := currency.NewPairWithDelimiter("btc", "usdt", currency.DashDelimiter)
	for _, tc := range []struct {
		name              string
		ex                *Exchange
		symbol            currency.Pair
		orderID           uint64
		origClientOrderID string
		exp               url.Values
		err               error
	}{
		{name: "empty symbol", orderID: 123, err: currency.ErrCurrencyPairEmpty},
		{name: "no ID", symbol: symbol, err: order.ErrOrderIDNotSet},
		{name: "symbol without a pair format", ex: new(Exchange), symbol: symbol, orderID: 123, err: currency.ErrPairManagerNotInitialised},
		{name: "order ID", symbol: symbol, orderID: 123, exp: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"123"}}},
		{name: "order ID wider than 32 bits", symbol: symbol, orderID: 20072994037, exp: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"20072994037"}}},
		{name: "client order ID", symbol: symbol, origClientOrderID: "myOrder1", exp: url.Values{"symbol": {"BTCUSDT"}, "origClientOrderId": {"myOrder1"}}},
		{name: "both IDs", symbol: symbol, orderID: 123, origClientOrderID: "myOrder1", exp: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"123"}, "origClientOrderId": {"myOrder1"}}},
		{name: "client order ID with a slash and a colon", symbol: symbol, origClientOrderID: "Desk/A:B", exp: url.Values{"symbol": {"BTCUSDT"}, "origClientOrderId": {"Desk/A:B"}}},
		{
			name: "order ID of a delivery contract", symbol: currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("261225")), orderID: 123,
			exp: url.Values{"symbol": {"BTCUSDT_261225"}, "orderId": {"123"}},
		},
		{
			name: "client order ID of a delivery contract", symbol: currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("261225")), origClientOrderID: "myOrder1",
			exp: url.Values{"symbol": {"BTCUSDT_261225"}, "origClientOrderId": {"myOrder1"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := cmp.Or(tc.ex, e).usdtMarginedFuturesOrderIDParams(tc.symbol, tc.orderID, tc.origClientOrderID)
			require.ErrorIs(t, err, tc.err, "usdtMarginedFuturesOrderIDParams must return the expected error")
			assert.Equal(t, tc.exp, params, "usdtMarginedFuturesOrderIDParams should identify the order by its symbol and every ID given")
		})
	}
}

func TestUSDTMarginedFuturesModifyOrder(t *testing.T) {
	t.Parallel()
	_, err := e.USDTMarginedFuturesModifyOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "USDTMarginedFuturesModifyOrder must reject a nil request")
	arg := &USDTMarginedFuturesModifyOrderRequest{}
	_, err = e.USDTMarginedFuturesModifyOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "USDTMarginedFuturesModifyOrder must reject a missing order ID")
	arg.OrderID = 20072994037
	_, err = e.USDTMarginedFuturesModifyOrder(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "USDTMarginedFuturesModifyOrder must reject an empty symbol")
	arg.Symbol = currency.NewBTCUSDT()
	_, err = e.USDTMarginedFuturesModifyOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "USDTMarginedFuturesModifyOrder must reject an empty side")
	arg.Side = SideBuy
	_, err = e.USDTMarginedFuturesModifyOrder(t.Context(), arg)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "USDTMarginedFuturesModifyOrder must reject an empty quantity")
	arg.Quantity = 1
	_, err = e.USDTMarginedFuturesModifyOrder(t.Context(), arg)
	require.ErrorIs(t, err, limits.ErrPriceBelowMin, "USDTMarginedFuturesModifyOrder must reject an empty price without a price match")
	arg.Price = 30005
	arg.PriceMatch = "QUEUE"
	_, err = e.USDTMarginedFuturesModifyOrder(t.Context(), arg)
	require.ErrorIs(t, err, errPriceMatchWithPrice, "USDTMarginedFuturesModifyOrder must reject a price match with a price")
	arg.PriceMatch = ""

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	arg.ModifyID = 1
	arg.ReduceOnly = true
	result, err := e.USDTMarginedFuturesModifyOrder(t.Context(), arg)
	require.NoError(t, err, "USDTMarginedFuturesModifyOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &USDTMarginedFuturesModifyOrderResponse{
			ClientOrderID:           "LJ9R4QZDihCaS8UAOOLpgW",
			ExecutedQuantity:        0.5,
			OrderID:                 20072994037,
			OriginalQuantity:        1,
			Price:                   30005,
			ReduceOnly:              true,
			Side:                    "BUY",
			PositionSide:            "LONG",
			Status:                  "PARTIALLY_FILLED",
			StopPrice:               79000,
			ClosePosition:           true,
			Symbol:                  "BTCUSDT",
			TimeInForce:             "GTD",
			Type:                    "LIMIT",
			OriginalType:            "TAKE_PROFIT",
			UpdateTime:              types.Time(time.Unix(1744118400, 0)),
			WorkingType:             "MARK_PRICE",
			PriceProtect:            true,
			PriceMatch:              "QUEUE",
			SelfTradePreventionMode: "EXPIRE_MAKER",
			GoodTillDate:            types.Time(time.Unix(1744300800, 0)),
			CumulativeQuantity:      0.5,
			Pair:                    "BTCUSDT",
			ModifyID:                1,
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesModifyOrder should decode every field")
	}
}

func TestUSDTMarginedFuturesModifyOrderParams(t *testing.T) {
	t.Parallel()
	limit := func(quantity, price float64) *USDTMarginedFuturesModifyOrderRequest {
		return &USDTMarginedFuturesModifyOrderRequest{OrderID: 20072994037, Symbol: currency.NewBTCUSDT(), Side: SideBuy, Quantity: quantity, Price: price}
	}
	withPriceMatch := limit(1, 30005)
	withPriceMatch.PriceMatch = PriceMatchQueue
	for _, tc := range []struct {
		name string
		ex   *Exchange
		arg  *USDTMarginedFuturesModifyOrderRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "no ID", arg: &USDTMarginedFuturesModifyOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Quantity: 1, Price: 30005}, err: order.ErrOrderIDNotSet},
		{name: "empty symbol", arg: &USDTMarginedFuturesModifyOrderRequest{OrderID: 20072994037, Side: SideBuy, Quantity: 1, Price: 30005}, err: currency.ErrCurrencyPairEmpty},
		{name: "empty side", arg: &USDTMarginedFuturesModifyOrderRequest{OrderID: 20072994037, Symbol: currency.NewBTCUSDT(), Quantity: 1, Price: 30005}, err: order.ErrSideIsInvalid},
		{name: "zero quantity", arg: limit(0, 30005), err: limits.ErrAmountBelowMin},
		{name: "negative quantity", arg: limit(-1, 30005), err: limits.ErrAmountBelowMin},
		{name: "price match with a price", arg: withPriceMatch, err: errPriceMatchWithPrice},
		{name: "zero price without a price match", arg: limit(1, 0), err: limits.ErrPriceBelowMin},
		{name: "negative price without a price match", arg: limit(1, -30005), err: limits.ErrPriceBelowMin},
		{name: "symbol without a pair format", ex: new(Exchange), arg: limit(1, 30005), err: currency.ErrPairManagerNotInitialised},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := cmp.Or(tc.ex, e).usdtMarginedFuturesModifyOrderParams(tc.arg)
			require.ErrorIs(t, err, tc.err, "usdtMarginedFuturesModifyOrderParams must return the expected error")
			assert.Nil(t, params, "usdtMarginedFuturesModifyOrderParams should return no parameters")
		})
	}

	for _, tc := range []struct {
		name string
		arg  *USDTMarginedFuturesModifyOrderRequest
		exp  url.Values
	}{
		{
			name: "order ID at a price",
			arg: &USDTMarginedFuturesModifyOrderRequest{
				OrderID: 20072994037, Symbol: currency.NewPairWithDelimiter("btc", "usdt", currency.DashDelimiter), Side: SideBuy, Quantity: 1,
				Price: 30005, ModifyID: 1, ReduceOnly: true,
			},
			exp: url.Values{
				"orderId": {"20072994037"}, "symbol": {"BTCUSDT"}, "side": {"BUY"}, "quantity": {"1"}, "price": {"30005"}, "modifyId": {"1"},
				"reduceOnly": {"true"},
			},
		},
		{
			name: "client order ID at a price match",
			arg:  &USDTMarginedFuturesModifyOrderRequest{OrigClientOrderID: "myOrder1", Symbol: currency.NewBTCUSDT(), Side: SideSell, Quantity: 0.5, PriceMatch: PriceMatchQueue},
			exp:  url.Values{"origClientOrderId": {"myOrder1"}, "symbol": {"BTCUSDT"}, "side": {"SELL"}, "quantity": {"0.5"}, "priceMatch": {"QUEUE"}},
		},
		{
			name: "both IDs",
			arg:  &USDTMarginedFuturesModifyOrderRequest{OrderID: 20072994037, OrigClientOrderID: "myOrder1", Symbol: currency.NewBTCUSDT(), Side: SideBuy, Quantity: 1, Price: 30005},
			exp:  url.Values{"orderId": {"20072994037"}, "origClientOrderId": {"myOrder1"}, "symbol": {"BTCUSDT"}, "side": {"BUY"}, "quantity": {"1"}, "price": {"30005"}},
		},
		{
			name: "reduce only order ID at a fractional price",
			arg:  &USDTMarginedFuturesModifyOrderRequest{OrderID: 20072994037, Symbol: currency.NewBTCUSDT(), Side: SideBuy, Quantity: 1, Price: 30005.4, ReduceOnly: true},
			exp:  url.Values{"orderId": {"20072994037"}, "symbol": {"BTCUSDT"}, "side": {"BUY"}, "quantity": {"1"}, "price": {"30005.4"}, "reduceOnly": {"true"}},
		},
		{
			name: "order ID of a delivery contract",
			arg: &USDTMarginedFuturesModifyOrderRequest{
				OrderID: 20072994037, Symbol: currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("261225")), Side: SideBuy, Quantity: 1, Price: 30005,
			},
			exp: url.Values{"orderId": {"20072994037"}, "symbol": {"BTCUSDT_261225"}, "side": {"BUY"}, "quantity": {"1"}, "price": {"30005"}},
		},
		{
			name: "client order ID of a delivery contract",
			arg: &USDTMarginedFuturesModifyOrderRequest{
				OrigClientOrderID: "myOrder1", Symbol: currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("261225")), Side: SideBuy, Quantity: 1, Price: 30005,
			},
			exp: url.Values{"origClientOrderId": {"myOrder1"}, "symbol": {"BTCUSDT_261225"}, "side": {"BUY"}, "quantity": {"1"}, "price": {"30005"}},
		},
		{
			name: "client order ID at a price with a modify ID wider than 32 bits",
			arg:  &USDTMarginedFuturesModifyOrderRequest{OrigClientOrderID: "myOrder1", Symbol: currency.NewBTCUSDT(), Side: SideSell, Quantity: 1, Price: 30005, ModifyID: 20072994037},
			exp:  url.Values{"origClientOrderId": {"myOrder1"}, "symbol": {"BTCUSDT"}, "side": {"SELL"}, "quantity": {"1"}, "price": {"30005"}, "modifyId": {"20072994037"}},
		},
		{
			name: "order ID at a price for a quantity of three decimal places",
			arg:  &USDTMarginedFuturesModifyOrderRequest{OrderID: 20072994037, Symbol: currency.NewBTCUSDT(), Side: SideSell, Quantity: 0.123, Price: 30005},
			exp:  url.Values{"orderId": {"20072994037"}, "symbol": {"BTCUSDT"}, "side": {"SELL"}, "quantity": {"0.123"}, "price": {"30005"}},
		},
		{
			name: "order ID at the OPPONENT_5 price match",
			arg:  &USDTMarginedFuturesModifyOrderRequest{OrderID: 20072994037, Symbol: currency.NewBTCUSDT(), Side: SideSell, Quantity: 1, PriceMatch: PriceMatchOpponent5},
			exp:  url.Values{"orderId": {"20072994037"}, "symbol": {"BTCUSDT"}, "side": {"SELL"}, "quantity": {"1"}, "priceMatch": {"OPPONENT_5"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := e.usdtMarginedFuturesModifyOrderParams(tc.arg)
			require.NoErrorf(t, err, "usdtMarginedFuturesModifyOrderParams must not error for the %s", tc.name)
			assert.Equalf(t, tc.exp, params, "usdtMarginedFuturesModifyOrderParams should build the parameters of the %s", tc.name)
		})
	}

	// Each ID, price and option beside only what a modification requires, on either side, so that none is sent only with
	// another or only on one side
	for _, tc := range []struct {
		name string
		arg  USDTMarginedFuturesModifyOrderRequest // without its symbol, side and quantity
		exp  url.Values                            // without them too
	}{
		{"modification by order ID at a price alone", USDTMarginedFuturesModifyOrderRequest{OrderID: 20072994037, Price: 30005}, url.Values{"orderId": {"20072994037"}, "price": {"30005"}}},
		{"modification by client order ID at a price alone", USDTMarginedFuturesModifyOrderRequest{OrigClientOrderID: "myOrder1", Price: 30005}, url.Values{"origClientOrderId": {"myOrder1"}, "price": {"30005"}}},
		{"modification by order ID at a price match alone", USDTMarginedFuturesModifyOrderRequest{OrderID: 20072994037, PriceMatch: PriceMatchQueue}, url.Values{"orderId": {"20072994037"}, "priceMatch": {"QUEUE"}}},
		{"modification by client order ID at a price match alone", USDTMarginedFuturesModifyOrderRequest{OrigClientOrderID: "myOrder1", PriceMatch: PriceMatchQueue}, url.Values{"origClientOrderId": {"myOrder1"}, "priceMatch": {"QUEUE"}}},
		{
			"modification by order ID at a price with a modify ID alone",
			USDTMarginedFuturesModifyOrderRequest{OrderID: 20072994037, Price: 30005, ModifyID: 1},
			url.Values{"orderId": {"20072994037"}, "price": {"30005"}, "modifyId": {"1"}},
		},
		{
			"modification by client order ID at a price match with a modify ID alone",
			USDTMarginedFuturesModifyOrderRequest{OrigClientOrderID: "myOrder1", PriceMatch: PriceMatchQueue, ModifyID: 1},
			url.Values{"origClientOrderId": {"myOrder1"}, "priceMatch": {"QUEUE"}, "modifyId": {"1"}},
		},
		{
			"modification by order ID at a price match with reduce only alone",
			USDTMarginedFuturesModifyOrderRequest{OrderID: 20072994037, PriceMatch: PriceMatchQueue, ReduceOnly: true},
			url.Values{"orderId": {"20072994037"}, "priceMatch": {"QUEUE"}, "reduceOnly": {"true"}},
		},
		{
			"modification by client order ID at a price with reduce only alone",
			USDTMarginedFuturesModifyOrderRequest{OrigClientOrderID: "myOrder1", Price: 30005, ReduceOnly: true},
			url.Values{"origClientOrderId": {"myOrder1"}, "price": {"30005"}, "reduceOnly": {"true"}},
		},
	} {
		for _, side := range []Side{SideBuy, SideSell} {
			t.Run(string(side)+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				arg := tc.arg
				arg.Symbol, arg.Side, arg.Quantity = currency.NewBTCUSDT(), side, 1
				exp := url.Values{"symbol": {"BTCUSDT"}, "side": {string(side)}, "quantity": {"1"}}
				maps.Copy(exp, tc.exp)
				params, err := e.usdtMarginedFuturesModifyOrderParams(&arg)
				require.NoErrorf(t, err, "usdtMarginedFuturesModifyOrderParams must not error for a %s %s", side, tc.name)
				assert.Equalf(t, exp, params, "usdtMarginedFuturesModifyOrderParams should build the parameters of a %s %s", side, tc.name)
			})
		}
	}
}

func TestUSDTMarginedFuturesNewOrder(t *testing.T) { //nolint:tparallel // the cases share e, so they run in order while the test runs in parallel
	t.Parallel()
	_, err := e.USDTMarginedFuturesNewOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "USDTMarginedFuturesNewOrder must reject a nil request")
	arg := &USDTMarginedFuturesNewOrderRequest{}
	_, err = e.USDTMarginedFuturesNewOrder(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "USDTMarginedFuturesNewOrder must reject an empty symbol")
	arg.Symbol = currency.NewBTCUSDT()
	_, err = e.USDTMarginedFuturesNewOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "USDTMarginedFuturesNewOrder must reject an empty side")
	arg.Side = SideBuy
	_, err = e.USDTMarginedFuturesNewOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrTypeIsInvalid, "USDTMarginedFuturesNewOrder must reject an empty order type")
	arg.OrderType = OrderTypeLimit
	arg.Price = 80000
	arg.PriceMatch = "QUEUE"
	_, err = e.USDTMarginedFuturesNewOrder(t.Context(), arg)
	require.ErrorIs(t, err, errPriceMatchWithPrice, "USDTMarginedFuturesNewOrder must reject a price match with a price")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	// The cases share e in order, so each also checks that a request keeps nothing from the last
	for _, tc := range []*USDTMarginedFuturesNewOrderRequest{
		{
			Symbol: currency.NewBTCUSDT(), Side: "BUY", PositionSide: "LONG", OrderType: "LIMIT", TimeInForce: "GTD", Quantity: 0.002,
			Price: 80000, NewClientOrderID: "testOrder", NewOrderResponseType: "RESULT", SelfTradePreventionMode: "EXPIRE_MAKER",
			GoodTillDate: time.UnixMilli(1744300800000),
		},
		{Symbol: currency.NewBTCUSDT(), Side: "SELL", OrderType: "LIMIT", TimeInForce: "GTC", ReduceOnly: true, Quantity: 0.002, PriceMatch: "QUEUE"},
	} {
		t.Run(subtestName(string(tc.Side)), func(t *testing.T) {
			result, err := e.USDTMarginedFuturesNewOrder(t.Context(), tc)
			require.NoErrorf(t, err, "USDTMarginedFuturesNewOrder must not error for side %s", tc.Side)
			if mockTests && !e.HTTPRecording {
				exp := &USDTMarginedFuturesNewOrderResponse{
					ClientOrderID:           "testOrder",
					ExecutedQuantity:        0.001,
					OrderID:                 22542179,
					OriginalQuantity:        0.002,
					Price:                   80000,
					ReduceOnly:              true,
					Side:                    "BUY",
					PositionSide:            "LONG",
					Status:                  "PARTIALLY_FILLED",
					StopPrice:               79000,
					ClosePosition:           true,
					Symbol:                  "BTCUSDT",
					TimeInForce:             "GTD",
					Type:                    "LIMIT",
					OriginalType:            "TAKE_PROFIT",
					UpdateTime:              types.Time(time.Unix(1744118400, 0)),
					WorkingType:             "MARK_PRICE",
					PriceProtect:            true,
					PriceMatch:              "QUEUE",
					SelfTradePreventionMode: "EXPIRE_MAKER",
					GoodTillDate:            types.Time(time.Unix(1744300800, 0)),
					CumulativeQuantity:      0.001,
				}
				assert.Equal(t, exp, result, "USDTMarginedFuturesNewOrder should decode every field")
			}
		})
	}
}

func TestUSDTMarginedFuturesNewOrderParams(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ex   *Exchange
		arg  *USDTMarginedFuturesNewOrderRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "empty symbol", arg: &USDTMarginedFuturesNewOrderRequest{Side: SideBuy, OrderType: OrderTypeMarket, Quantity: 0.002}, err: currency.ErrCurrencyPairEmpty},
		{name: "empty side", arg: &USDTMarginedFuturesNewOrderRequest{Symbol: currency.NewBTCUSDT(), OrderType: OrderTypeMarket, Quantity: 0.002}, err: order.ErrSideIsInvalid},
		{name: "empty order type", arg: &USDTMarginedFuturesNewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Quantity: 0.002}, err: order.ErrTypeIsInvalid},
		{
			name: "price match with a price",
			arg: &USDTMarginedFuturesNewOrderRequest{
				Symbol: currency.NewBTCUSDT(), Side: SideBuy, OrderType: OrderTypeLimit, TimeInForce: TimeInForceGoodTillCancel, Quantity: 0.002,
				Price: 80000, PriceMatch: PriceMatchQueue,
			},
			err: errPriceMatchWithPrice,
		},
		{
			name: "good till date without a date",
			arg: &USDTMarginedFuturesNewOrderRequest{
				Symbol: currency.NewBTCUSDT(), Side: SideBuy, OrderType: OrderTypeLimit, TimeInForce: TimeInForceGoodTillDate, Quantity: 0.002, Price: 80000,
			},
			err: common.ErrDateUnset,
		},
		{
			name: "good till date at a price match without a date",
			arg: &USDTMarginedFuturesNewOrderRequest{
				Symbol: currency.NewBTCUSDT(), Side: SideBuy, OrderType: OrderTypeLimit, TimeInForce: TimeInForceGoodTillDate, Quantity: 0.002, PriceMatch: PriceMatchQueue,
			},
			err: common.ErrDateUnset,
		},
		{name: "symbol without a pair format", ex: new(Exchange), arg: &USDTMarginedFuturesNewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, OrderType: OrderTypeMarket, Quantity: 0.002}, err: currency.ErrPairManagerNotInitialised},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := cmp.Or(tc.ex, e).usdtMarginedFuturesNewOrderParams(tc.arg)
			require.ErrorIs(t, err, tc.err, "usdtMarginedFuturesNewOrderParams must return the expected error")
			assert.Nil(t, params, "usdtMarginedFuturesNewOrderParams should return no parameters")
		})
	}

	for _, tc := range []struct {
		name string
		arg  *USDTMarginedFuturesNewOrderRequest
		exp  url.Values
	}{
		{
			name: "good till date limit order at a price",
			arg: &USDTMarginedFuturesNewOrderRequest{
				Symbol: currency.NewPairWithDelimiter("btc", "usdt", currency.DashDelimiter), Side: SideBuy, PositionSide: PositionSideLong,
				OrderType: OrderTypeLimit, TimeInForce: TimeInForceGoodTillDate, Quantity: 0.002, Price: 80000, NewClientOrderID: "testOrder",
				NewOrderResponseType: NewOrderResponseTypeResult, SelfTradePreventionMode: SelfTradePreventionModeExpireMaker,
				GoodTillDate: time.UnixMilli(1744300800000),
			},
			exp: url.Values{
				"symbol": {"BTCUSDT"}, "side": {"BUY"}, "positionSide": {"LONG"}, "type": {"LIMIT"}, "timeInForce": {"GTD"}, "quantity": {"0.002"},
				"price": {"80000"}, "newClientOrderId": {"testOrder"}, "newOrderRespType": {"RESULT"}, "selfTradePreventionMode": {"EXPIRE_MAKER"},
				"goodTillDate": {"1744300800000"},
			},
		},
		{
			name: "reduce only limit order at a price match",
			arg: &USDTMarginedFuturesNewOrderRequest{
				Symbol: currency.NewBTCUSDT(), Side: SideSell, OrderType: OrderTypeLimit, TimeInForce: TimeInForceGoodTillCancel, ReduceOnly: true,
				Quantity: 0.002, PriceMatch: PriceMatchQueue,
			},
			exp: url.Values{
				"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"LIMIT"}, "timeInForce": {"GTC"}, "reduceOnly": {"true"}, "quantity": {"0.002"},
				"priceMatch": {"QUEUE"},
			},
		},
		{
			name: "market order",
			arg:  &USDTMarginedFuturesNewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, OrderType: OrderTypeMarket, Quantity: 0.002},
			exp:  url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"MARKET"}, "quantity": {"0.002"}},
		},
		{
			name: "market order without a quantity",
			arg:  &USDTMarginedFuturesNewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, OrderType: OrderTypeMarket},
			exp:  url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"MARKET"}},
		},
		{
			name: "reduce only market order",
			arg:  &USDTMarginedFuturesNewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, OrderType: OrderTypeMarket, Quantity: 0.002, ReduceOnly: true},
			exp:  url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"MARKET"}, "reduceOnly": {"true"}, "quantity": {"0.002"}},
		},
		{
			name: "limit order at a fractional price",
			arg: &USDTMarginedFuturesNewOrderRequest{
				Symbol: currency.NewBTCUSDT(), Side: SideBuy, OrderType: OrderTypeLimit, TimeInForce: TimeInForceGoodTillCancel, Quantity: 0.002, Price: 80000.4,
			},
			exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "timeInForce": {"GTC"}, "quantity": {"0.002"}, "price": {"80000.4"}},
		},
		{
			name: "market order for a delivery contract",
			arg:  &USDTMarginedFuturesNewOrderRequest{Symbol: currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("261225")), Side: SideBuy, OrderType: OrderTypeMarket, Quantity: 0.002},
			exp:  url.Values{"symbol": {"BTCUSDT_261225"}, "side": {"BUY"}, "type": {"MARKET"}, "quantity": {"0.002"}},
		},
		{
			name: "limit order at a price to fill immediately or cancel",
			arg:  &USDTMarginedFuturesNewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, OrderType: OrderTypeLimit, TimeInForce: TimeInForceImmediateOrCancel, Quantity: 0.002, Price: 80000},
			exp:  url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"LIMIT"}, "timeInForce": {"IOC"}, "quantity": {"0.002"}, "price": {"80000"}},
		},
		{
			name: "reduce only limit order at a price",
			arg: &USDTMarginedFuturesNewOrderRequest{
				Symbol: currency.NewBTCUSDT(), Side: SideSell, OrderType: OrderTypeLimit, TimeInForce: TimeInForceGoodTillCancel, ReduceOnly: true, Quantity: 0.002, Price: 80000.4,
			},
			exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"LIMIT"}, "timeInForce": {"GTC"}, "reduceOnly": {"true"}, "quantity": {"0.002"}, "price": {"80000.4"}},
		},
		{
			name: "market order for the short position",
			arg:  &USDTMarginedFuturesNewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, PositionSide: PositionSideShort, OrderType: OrderTypeMarket, Quantity: 0.002},
			exp:  url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "positionSide": {"SHORT"}, "type": {"MARKET"}, "quantity": {"0.002"}},
		},
		{
			name: "limit order expiring the taker of a self-trade",
			arg: &USDTMarginedFuturesNewOrderRequest{
				Symbol: currency.NewBTCUSDT(), Side: SideSell, OrderType: OrderTypeLimit, TimeInForce: TimeInForceGoodTillCancel, Quantity: 0.002, Price: 80000,
				SelfTradePreventionMode: SelfTradePreventionModeExpireTaker,
			},
			exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"LIMIT"}, "timeInForce": {"GTC"}, "quantity": {"0.002"}, "price": {"80000"}, "selfTradePreventionMode": {"EXPIRE_TAKER"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := e.usdtMarginedFuturesNewOrderParams(tc.arg)
			require.NoErrorf(t, err, "usdtMarginedFuturesNewOrderParams must not error for a %s", tc.name)
			assert.Equalf(t, tc.exp, params, "usdtMarginedFuturesNewOrderParams should build the parameters of a %s", tc.name)
		})
	}

	// Each option beside only what its order type requires, on either side, so that no option is sent only with another
	// or only on one side
	for _, tc := range []struct {
		name string
		arg  USDTMarginedFuturesNewOrderRequest // without its symbol and side
		exp  url.Values                         // without them too
	}{
		{
			"market order with a position side alone",
			USDTMarginedFuturesNewOrderRequest{OrderType: OrderTypeMarket, Quantity: 0.002, PositionSide: PositionSideLong},
			url.Values{"type": {"MARKET"}, "quantity": {"0.002"}, "positionSide": {"LONG"}},
		},
		{
			"market order with reduce only alone",
			USDTMarginedFuturesNewOrderRequest{OrderType: OrderTypeMarket, Quantity: 0.002, ReduceOnly: true},
			url.Values{"type": {"MARKET"}, "quantity": {"0.002"}, "reduceOnly": {"true"}},
		},
		{
			"market order with a client order ID alone",
			USDTMarginedFuturesNewOrderRequest{OrderType: OrderTypeMarket, Quantity: 0.002, NewClientOrderID: "testOrder"},
			url.Values{"type": {"MARKET"}, "quantity": {"0.002"}, "newClientOrderId": {"testOrder"}},
		},
		{
			"market order with a response type alone",
			USDTMarginedFuturesNewOrderRequest{OrderType: OrderTypeMarket, Quantity: 0.002, NewOrderResponseType: NewOrderResponseTypeResult},
			url.Values{"type": {"MARKET"}, "quantity": {"0.002"}, "newOrderRespType": {"RESULT"}},
		},
		{
			"limit order at a price alone",
			USDTMarginedFuturesNewOrderRequest{OrderType: OrderTypeLimit, TimeInForce: TimeInForceGoodTillCancel, Quantity: 0.002, Price: 80000},
			url.Values{"type": {"LIMIT"}, "timeInForce": {"GTC"}, "quantity": {"0.002"}, "price": {"80000"}},
		},
		{
			"limit order at a price match alone",
			USDTMarginedFuturesNewOrderRequest{OrderType: OrderTypeLimit, TimeInForce: TimeInForceGoodTillCancel, Quantity: 0.002, PriceMatch: PriceMatchOpponent},
			url.Values{"type": {"LIMIT"}, "timeInForce": {"GTC"}, "quantity": {"0.002"}, "priceMatch": {"OPPONENT"}},
		},
		{
			"limit order with self-trade prevention alone",
			USDTMarginedFuturesNewOrderRequest{
				OrderType: OrderTypeLimit, TimeInForce: TimeInForceGoodTillCancel, Quantity: 0.002, Price: 80000, SelfTradePreventionMode: SelfTradePreventionModeExpireMaker,
			},
			url.Values{"type": {"LIMIT"}, "timeInForce": {"GTC"}, "quantity": {"0.002"}, "price": {"80000"}, "selfTradePreventionMode": {"EXPIRE_MAKER"}},
		},
		{
			"limit order good till a date alone",
			USDTMarginedFuturesNewOrderRequest{
				OrderType: OrderTypeLimit, TimeInForce: TimeInForceGoodTillDate, Quantity: 0.002, Price: 80000, GoodTillDate: time.UnixMilli(1744300800000),
			},
			url.Values{"type": {"LIMIT"}, "timeInForce": {"GTD"}, "quantity": {"0.002"}, "price": {"80000"}, "goodTillDate": {"1744300800000"}},
		},
	} {
		for _, side := range []Side{SideBuy, SideSell} {
			t.Run(string(side)+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				arg := tc.arg
				arg.Symbol, arg.Side = currency.NewBTCUSDT(), side
				exp := url.Values{"symbol": {"BTCUSDT"}, "side": {string(side)}}
				maps.Copy(exp, tc.exp)
				params, err := e.usdtMarginedFuturesNewOrderParams(&arg)
				require.NoErrorf(t, err, "usdtMarginedFuturesNewOrderParams must not error for a %s %s", side, tc.name)
				assert.Equalf(t, exp, params, "usdtMarginedFuturesNewOrderParams should build the parameters of a %s %s", side, tc.name)
			})
		}
	}
}

func TestUSDTMarginedFuturesCancelOrder(t *testing.T) {
	t.Parallel()
	_, err := e.USDTMarginedFuturesCancelOrder(t.Context(), currency.EMPTYPAIR, 123, "")
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "USDTMarginedFuturesCancelOrder must reject an empty symbol")
	_, err = e.USDTMarginedFuturesCancelOrder(t.Context(), currency.NewBTCUSDT(), 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "USDTMarginedFuturesCancelOrder must reject a missing order ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.USDTMarginedFuturesCancelOrder(t.Context(), currency.NewBTCUSDT(), 123, "")
	require.NoError(t, err, "USDTMarginedFuturesCancelOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &USDTMarginedFuturesCancelOrderResponse{
			ClientOrderID:           "myOrder1",
			ExecutedQuantity:        0.001,
			OrderID:                 123,
			OriginalQuantity:        0.002,
			Price:                   80000,
			ReduceOnly:              true,
			Side:                    "BUY",
			PositionSide:            "LONG",
			Status:                  "CANCELED",
			StopPrice:               79000,
			ClosePosition:           true,
			Symbol:                  "BTCUSDT",
			TimeInForce:             "GTD",
			Type:                    "LIMIT",
			OriginalType:            "TAKE_PROFIT",
			UpdateTime:              types.Time(time.Unix(1744118400, 0)),
			WorkingType:             "MARK_PRICE",
			PriceProtect:            true,
			PriceMatch:              "QUEUE",
			SelfTradePreventionMode: "EXPIRE_MAKER",
			GoodTillDate:            types.Time(time.Unix(1744300800, 0)),
			CumulativeQuantity:      0.001,
			ActivatePrice:           79500,
			PriceRate:               0.3,
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesCancelOrder should decode every field")
	}
}

func TestUSDTMarginedFuturesChangeInitialLeverageRequest(t *testing.T) {
	t.Parallel()
	_, err := e.USDTMarginedFuturesChangeInitialLeverageRequest(t.Context(), currency.EMPTYPAIR, 2)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "USDTMarginedFuturesChangeInitialLeverageRequest must reject an empty symbol")
	_, err = e.USDTMarginedFuturesChangeInitialLeverageRequest(t.Context(), currency.NewBTCUSDT(), 0)
	require.ErrorIs(t, err, errInvalidLeverage, "USDTMarginedFuturesChangeInitialLeverageRequest must reject zero leverage")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.USDTMarginedFuturesChangeInitialLeverageRequest(t.Context(), currency.NewBTCUSDT(), 2)
	require.NoError(t, err, "USDTMarginedFuturesChangeInitialLeverageRequest must not error")
	if mockTests && !e.HTTPRecording {
		exp := &USDTMarginedFuturesChangeInitialLeverageResponse{
			Leverage:         2,
			MaxNotionalValue: 1000000,
			Symbol:           "BTCUSDT",
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesChangeInitialLeverageRequest should decode every field")
	}
}

func TestUSDTMarginedFuturesChangeInitialMarginType(t *testing.T) {
	t.Parallel()
	testRequestFields(t, exactRequest{"signed POST fapi.test/fapi/v1/marginType?marginType=ISOLATED&symbol=BTCUSDT", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return nil, ex.USDTMarginedFuturesChangeInitialMarginType(ctx, currency.NewBTCUSDT(), "ISOLATED")
	})
	err := e.USDTMarginedFuturesChangeInitialMarginType(t.Context(), currency.EMPTYPAIR, "ISOLATED")
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "USDTMarginedFuturesChangeInitialMarginType must reject an empty symbol")
	err = e.USDTMarginedFuturesChangeInitialMarginType(t.Context(), currency.NewBTCUSDT(), "")
	require.ErrorIs(t, err, margin.ErrInvalidMarginType, "USDTMarginedFuturesChangeInitialMarginType must reject an empty margin type")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	assert.NoError(t, e.USDTMarginedFuturesChangeInitialMarginType(t.Context(), currency.NewBTCUSDT(), "ISOLATED"), "USDTMarginedFuturesChangeInitialMarginType should not error")
}

func TestUSDTMarginedFuturesCurrentAllAlgoOpenOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.USDTMarginedFuturesCurrentAllAlgoOpenOrders(t.Context(), "CONDITIONAL", currency.NewBTCUSDT(), 2146760)
	require.NoError(t, err, "USDTMarginedFuturesCurrentAllAlgoOpenOrders must not error for a symbol")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesAlgoOrderResponse{
			{
				AlgoID:                  2146760,
				ClientAlgoID:            "6B2I9XVcJpCjqPAJ4YoFX7",
				AlgoType:                "CONDITIONAL",
				OrderType:               "TAKE_PROFIT",
				Symbol:                  "BTCUSDT",
				Side:                    "SELL",
				PositionSide:            "LONG",
				TimeInForce:             "GTC",
				Quantity:                0.01,
				AlgoStatus:              "NEW",
				TriggerPrice:            90000,
				Price:                   90000,
				IcebergQuantity:         "null",
				SelfTradePreventionMode: "EXPIRE_MAKER",
				WorkingType:             "MARK_PRICE",
				PriceMatch:              "QUEUE",
				ClosePosition:           true,
				PriceProtect:            true,
				ReduceOnly:              true,
				CreateTime:              types.Time(time.UnixMilli(1750485492076)),
				UpdateTime:              types.Time(time.UnixMilli(1750485492076)),
				TriggerTime:             types.Time(time.UnixMilli(1750514545091)),
				GoodTillDate:            types.Time(time.Unix(1750550400, 0)),
				ActualOrderID:           "20072994037",
				ActualPrice:             90000,
				TakeProfitTriggerPrice:  91000,
				TakeProfitPrice:         91000,
				StopLossTriggerPrice:    85000,
				StopLossPrice:           85000,
				TakeProfitOrderType:     "LIMIT",
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesCurrentAllAlgoOpenOrders should decode every field")
	}
	result, err = e.USDTMarginedFuturesCurrentAllAlgoOpenOrders(t.Context(), "", currency.EMPTYPAIR, 0)
	require.NoError(t, err, "USDTMarginedFuturesCurrentAllAlgoOpenOrders must not error for every symbol")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesAlgoOrderResponse{
			{
				AlgoID:                  2146760,
				ClientAlgoID:            "6B2I9XVcJpCjqPAJ4YoFX7",
				AlgoType:                "CONDITIONAL",
				OrderType:               "TAKE_PROFIT",
				Symbol:                  "BTCUSDT",
				Side:                    "SELL",
				PositionSide:            "LONG",
				TimeInForce:             "GTC",
				Quantity:                0.01,
				AlgoStatus:              "NEW",
				TriggerPrice:            90000,
				Price:                   90000,
				IcebergQuantity:         "null",
				SelfTradePreventionMode: "EXPIRE_MAKER",
				WorkingType:             "MARK_PRICE",
				PriceMatch:              "QUEUE",
				ClosePosition:           true,
				PriceProtect:            true,
				ReduceOnly:              true,
				CreateTime:              types.Time(time.UnixMilli(1750485492076)),
				UpdateTime:              types.Time(time.UnixMilli(1750485492076)),
				TriggerTime:             types.Time(time.UnixMilli(1750514545091)),
				GoodTillDate:            types.Time(time.Unix(1750550400, 0)),
				ActualOrderID:           "20072994037",
				ActualPrice:             90000,
				TakeProfitTriggerPrice:  91000,
				TakeProfitPrice:         91000,
				StopLossTriggerPrice:    85000,
				StopLossPrice:           85000,
				TakeProfitOrderType:     "LIMIT",
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesCurrentAllAlgoOpenOrders should decode every field for every symbol")
	}
}

func TestUSDTMarginedFuturesCurrentAllAlgoOpenOrdersAtRate(t *testing.T) {
	t.Parallel()
	t.Run("symbol without a pair format", func(t *testing.T) {
		t.Parallel()
		result, err := new(Exchange).usdtMarginedFuturesCurrentAllAlgoOpenOrdersAtRate(t.Context(), "", currency.NewBTCUSDT(), 0, usdtMarginedFuturesOpenAlgoOrdersAllRate)
		require.ErrorIs(t, err, currency.ErrPairManagerNotInitialised, "usdtMarginedFuturesCurrentAllAlgoOpenOrdersAtRate must return the error formatting the symbol")
		assert.Nil(t, result, "usdtMarginedFuturesCurrentAllAlgoOpenOrdersAtRate should return no algo orders")
	})

	// Listed with the greater symbol, algo ID and client algo ID first, so that sorting a listing changes it
	const (
		ethOrder    = `{"algoId":18446744073709551615,"clientAlgoId":"gct-3","algoType":"CONDITIONAL","orderType":"STOP","symbol":"ETHUSDT","side":"SELL","price":"2700.00000001","createTime":1750485493000}`
		btcOrder    = `{"algoId":2146761,"clientAlgoId":"gct-2","algoType":"CONDITIONAL","orderType":"TAKE_PROFIT","symbol":"BTCUSDT","side":"BUY","price":"80000.5","createTime":1750485492000}`
		oldBTCOrder = `{"algoId":2146760,"clientAlgoId":"gct-1","algoType":"CONDITIONAL","orderType":"STOP","symbol":"BTCUSDT","side":"SELL","price":"79000","createTime":1750485491000}`
	)
	eth := USDTMarginedFuturesAlgoOrderResponse{AlgoID: 18446744073709551615, ClientAlgoID: "gct-3", AlgoType: AlgoTypeConditional, OrderType: "STOP", Symbol: "ETHUSDT", Side: SideSell, Price: 2700.00000001, CreateTime: types.Time(time.UnixMilli(1750485493000))}
	btc := USDTMarginedFuturesAlgoOrderResponse{AlgoID: 2146761, ClientAlgoID: "gct-2", AlgoType: AlgoTypeConditional, OrderType: "TAKE_PROFIT", Symbol: "BTCUSDT", Side: SideBuy, Price: 80000.5, CreateTime: types.Time(time.UnixMilli(1750485492000))}
	oldBTC := USDTMarginedFuturesAlgoOrderResponse{AlgoID: 2146760, ClientAlgoID: "gct-1", AlgoType: AlgoTypeConditional, OrderType: "STOP", Symbol: "BTCUSDT", Side: SideSell, Price: 79000, CreateTime: types.Time(time.UnixMilli(1750485491000))}
	// USDTMarginedFuturesCurrentAllAlgoOpenOrders lists every symbol's algo orders on the IP pool, and a cancellation of
	// every symbol's orders on the cancel pool, while one symbol's listing always draws the IP pool's single weight
	for _, tc := range []struct {
		name                string
		algoType            AlgoType
		symbol              currency.Pair
		algoID              uint64
		allSymbols, drawsOn request.EndpointLimit
		query, reply        string
		exp                 []USDTMarginedFuturesAlgoOrderResponse
	}{
		{"every symbol's", "", currency.EMPTYPAIR, 0, usdtMarginedFuturesOpenAlgoOrdersAllRate, usdtMarginedFuturesOpenAlgoOrdersAllRate, "", "[" + ethOrder + "," + btcOrder + "]", []USDTMarginedFuturesAlgoOrderResponse{eth, btc}},
		{"every symbol's for a cancellation", "", currency.EMPTYPAIR, 0, usdtMarginedFuturesCancelAllListingRate, usdtMarginedFuturesCancelAllListingRate, "", "[" + ethOrder + "," + btcOrder + "]", []USDTMarginedFuturesAlgoOrderResponse{eth, btc}},
		{"every symbol's with none open", "", currency.EMPTYPAIR, 0, usdtMarginedFuturesOpenAlgoOrdersAllRate, usdtMarginedFuturesOpenAlgoOrdersAllRate, "", "[]", []USDTMarginedFuturesAlgoOrderResponse{}},
		{"every symbol's of an algo type", AlgoTypeConditional, currency.EMPTYPAIR, 0, usdtMarginedFuturesOpenAlgoOrdersAllRate, usdtMarginedFuturesOpenAlgoOrdersAllRate, "?algoType=CONDITIONAL", "[" + ethOrder + "," + btcOrder + "]", []USDTMarginedFuturesAlgoOrderResponse{eth, btc}},
		{"every symbol's of the largest algo ID", "", currency.EMPTYPAIR, 18446744073709551615, usdtMarginedFuturesOpenAlgoOrdersAllRate, usdtMarginedFuturesOpenAlgoOrdersAllRate, "?algoId=18446744073709551615", "[" + ethOrder + "]", []USDTMarginedFuturesAlgoOrderResponse{eth}},
		{"every symbol's of the smallest algo ID, which is not open", "", currency.EMPTYPAIR, 1, usdtMarginedFuturesOpenAlgoOrdersAllRate, usdtMarginedFuturesOpenAlgoOrdersAllRate, "?algoId=1", "[]", []USDTMarginedFuturesAlgoOrderResponse{}},
		{"a symbol's", "", currency.NewBTCUSDT(), 0, usdtMarginedFuturesOpenAlgoOrdersAllRate, usdtMarginedFuturesDefaultRate, "?symbol=BTCUSDT", "[" + btcOrder + "," + oldBTCOrder + "]", []USDTMarginedFuturesAlgoOrderResponse{btc, oldBTC}},
		{"a symbol's for a cancellation", "", currency.NewPairWithDelimiter("eth", "usdt", currency.DashDelimiter), 0, usdtMarginedFuturesCancelAllListingRate, usdtMarginedFuturesDefaultRate, "?symbol=ETHUSDT", "[" + ethOrder + "]", []USDTMarginedFuturesAlgoOrderResponse{eth}},
		{"a symbol's of an algo type and algo ID", AlgoTypeConditional, currency.NewBTCUSDT(), 2146761, usdtMarginedFuturesOpenAlgoOrdersAllRate, usdtMarginedFuturesDefaultRate, "?algoId=2146761&algoType=CONDITIONAL&symbol=BTCUSDT", "[" + btcOrder + "]", []USDTMarginedFuturesAlgoOrderResponse{btc}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newExactRequestsExchange(t, exactRequest{"signed GET fapi.test/fapi/v1/openAlgoOrders" + tc.query, tc.reply})
			limitRequestsTo(t, ex, tc.drawsOn)
			result, err := ex.usdtMarginedFuturesCurrentAllAlgoOpenOrdersAtRate(t.Context(), tc.algoType, tc.symbol, tc.algoID, tc.allSymbols)
			require.NoError(t, err, "usdtMarginedFuturesCurrentAllAlgoOpenOrdersAtRate must not error")
			assert.Equal(t, tc.exp, result, "usdtMarginedFuturesCurrentAllAlgoOpenOrdersAtRate should return each algo order in the order listed")
			assert.Equal(t, 1, sent(), "usdtMarginedFuturesCurrentAllAlgoOpenOrdersAtRate should send one request")
		})
	}
	t.Run("a listing refused for its symbol", func(t *testing.T) {
		t.Parallel()
		ex, _ := newExactRequestsExchange(t, exactRequest{"signed GET fapi.test/fapi/v1/openAlgoOrders?symbol=BTCUSDT", `{"code":-1121,"msg":"Invalid symbol."}`})
		result, err := ex.usdtMarginedFuturesCurrentAllAlgoOpenOrdersAtRate(t.Context(), "", currency.NewBTCUSDT(), 0, usdtMarginedFuturesOpenAlgoOrdersAllRate)
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "usdtMarginedFuturesCurrentAllAlgoOpenOrdersAtRate must return the refusal")
		assert.Equal(t, &APIError{Code: -1121, Message: "Invalid symbol."}, apiErr, "usdtMarginedFuturesCurrentAllAlgoOpenOrdersAtRate should return the refusal as sent")
		assert.ErrorIs(t, err, request.ErrBadStatus, "usdtMarginedFuturesCurrentAllAlgoOpenOrdersAtRate should return the refusal's HTTP status")
		assert.Nil(t, result, "usdtMarginedFuturesCurrentAllAlgoOpenOrdersAtRate should return no algo orders")
	})

	for _, tc := range []struct {
		name       string
		symbol     currency.Pair
		allSymbols request.EndpointLimit
		exp        USDTMarginedFuturesAlgoOrderResponse
	}{
		{
			"every symbol's, mocked or live", currency.EMPTYPAIR, usdtMarginedFuturesCancelAllListingRate,
			USDTMarginedFuturesAlgoOrderResponse{
				AlgoID: 2146760, ClientAlgoID: "6B2I9XVcJpCjqPAJ4YoFX7", AlgoType: AlgoTypeConditional, OrderType: "TAKE_PROFIT",
				Symbol: "BTCUSDT", Side: SideSell, PositionSide: "LONG", TimeInForce: "GTC", Quantity: 0.01, AlgoStatus: "NEW",
				TriggerPrice: 90000, Price: 90000, IcebergQuantity: "null", SelfTradePreventionMode: "EXPIRE_MAKER",
				WorkingType: "MARK_PRICE", PriceMatch: "QUEUE", ClosePosition: true, PriceProtect: true, ReduceOnly: true,
				CreateTime: types.Time(time.UnixMilli(1750485492076)), UpdateTime: types.Time(time.UnixMilli(1750485492076)),
				TriggerTime: types.Time(time.UnixMilli(1750514545091)), GoodTillDate: types.Time(time.UnixMilli(1750550400000)),
				ActualOrderID: "20072994037", ActualPrice: 90000, TakeProfitTriggerPrice: 91000, TakeProfitPrice: 91000,
				StopLossTriggerPrice: 85000, StopLossPrice: 85000, TakeProfitOrderType: OrderTypeLimit,
			},
		},
		{
			"a symbol's, mocked or live", currency.NewBTCUSDT(), usdtMarginedFuturesOpenAlgoOrdersAllRate,
			USDTMarginedFuturesAlgoOrderResponse{
				AlgoID: 2146764, ClientAlgoID: "gct-um-take-profit", AlgoType: AlgoTypeConditional, OrderType: "TAKE_PROFIT", Symbol: "BTCUSDT",
				Side: SideSell, PositionSide: "BOTH", TimeInForce: "GTC", Quantity: 0.002, AlgoStatus: "TRIGGERED", TriggerPrice: 94000,
				Price: 95000, IcebergQuantity: "null", SelfTradePreventionMode: "EXPIRE_MAKER", WorkingType: "CONTRACT_PRICE",
				PriceMatch: "NONE", ReduceOnly: true, CreateTime: types.Time(time.UnixMilli(1750485496000)),
				UpdateTime: types.Time(time.UnixMilli(1750485497000)), TriggerTime: types.Time(time.UnixMilli(1750485497000)),
				ActualOrderID: "20072994038",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
			result, err := e.usdtMarginedFuturesCurrentAllAlgoOpenOrdersAtRate(t.Context(), "", tc.symbol, 0, tc.allSymbols)
			require.NoError(t, err, "usdtMarginedFuturesCurrentAllAlgoOpenOrdersAtRate must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, []USDTMarginedFuturesAlgoOrderResponse{tc.exp}, result, "usdtMarginedFuturesCurrentAllAlgoOpenOrdersAtRate should decode every field")
				return
			}
			assert.NotNil(t, result, "usdtMarginedFuturesCurrentAllAlgoOpenOrdersAtRate should return the open algo orders")
		})
	}
}

func TestUSDTMarginedFuturesAllAccountOpenOrders(t *testing.T) { //nolint:tparallel // the cases share e, so they run in order while the test runs in parallel
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	// The cases share e in order, so each also checks that a request keeps nothing from the last
	for _, symbol := range []currency.Pair{currency.NewBTCUSDT(), currency.EMPTYPAIR} {
		t.Run(subtestName(symbol.String()), func(t *testing.T) {
			result, err := e.USDTMarginedFuturesAllAccountOpenOrders(t.Context(), symbol)
			require.NoErrorf(t, err, "USDTMarginedFuturesAllAccountOpenOrders must not error for symbol %q", symbol)
			if mockTests && !e.HTTPRecording {
				exp := []USDTMarginedFuturesOrderResponse{
					{
						ClientOrderID:           "testOrder",
						ExecutedQuantity:        0.001,
						OrderID:                 22542179,
						OriginalQuantity:        0.002,
						Price:                   80000,
						ReduceOnly:              true,
						Side:                    "BUY",
						PositionSide:            "LONG",
						Status:                  "PARTIALLY_FILLED",
						StopPrice:               79000,
						ClosePosition:           true,
						Symbol:                  "BTCUSDT",
						TimeInForce:             "GTD",
						Type:                    "LIMIT",
						OriginalType:            "TAKE_PROFIT",
						UpdateTime:              types.Time(time.Unix(1744118400, 0)),
						WorkingType:             "MARK_PRICE",
						PriceProtect:            true,
						PriceMatch:              "QUEUE",
						SelfTradePreventionMode: "EXPIRE_MAKER",
						GoodTillDate:            types.Time(time.Unix(1744300800, 0)),
						AveragePrice:            80000,
						CumulativeQuote:         80,
						Time:                    types.Time(time.Unix(1744118000, 0)),
						ActivatePrice:           79500,
						PriceRate:               0.3,
					},
				}
				assert.Equal(t, exp, result, "USDTMarginedFuturesAllAccountOpenOrders should decode every field")
			}
		})
	}
}

func TestUSDTMarginedFuturesAllAccountOpenOrdersAtRate(t *testing.T) {
	t.Parallel()
	t.Run("symbol without a pair format", func(t *testing.T) {
		t.Parallel()
		result, err := new(Exchange).usdtMarginedFuturesAllAccountOpenOrdersAtRate(t.Context(), currency.NewBTCUSDT(), usdtMarginedFuturesGetAllOpenOrdersRate)
		require.ErrorIs(t, err, currency.ErrPairManagerNotInitialised, "usdtMarginedFuturesAllAccountOpenOrdersAtRate must return the error formatting the symbol")
		assert.Nil(t, result, "usdtMarginedFuturesAllAccountOpenOrdersAtRate should return no orders")
	})

	// Listed with the greater symbol, order ID and client order ID first, so that sorting a listing changes it
	const (
		ethOrder    = `{"orderId":18446744073709551615,"clientOrderId":"gct-3","symbol":"ETHUSDT","side":"SELL","price":"2700.00000001","avgPrice":"0","time":1744118002000}`
		btcOrder    = `{"orderId":22542180,"clientOrderId":"gct-2","symbol":"BTCUSDT","side":"BUY","price":"80000.5","avgPrice":"80000.25","time":1744118001000}`
		oldBTCOrder = `{"orderId":22542179,"clientOrderId":"gct-1","symbol":"BTCUSDT","side":"SELL","price":"81000","avgPrice":"0","time":1744118000000}`
	)
	eth := USDTMarginedFuturesOrderResponse{OrderID: 18446744073709551615, ClientOrderID: "gct-3", Symbol: "ETHUSDT", Side: SideSell, Price: 2700.00000001, Time: types.Time(time.UnixMilli(1744118002000))}
	btc := USDTMarginedFuturesOrderResponse{OrderID: 22542180, ClientOrderID: "gct-2", Symbol: "BTCUSDT", Side: SideBuy, Price: 80000.5, AveragePrice: 80000.25, Time: types.Time(time.UnixMilli(1744118001000))}
	oldBTC := USDTMarginedFuturesOrderResponse{OrderID: 22542179, ClientOrderID: "gct-1", Symbol: "BTCUSDT", Side: SideSell, Price: 81000, Time: types.Time(time.UnixMilli(1744118000000))}
	// USDTMarginedFuturesAllAccountOpenOrders lists every symbol's orders on the IP pool, and a cancellation of every
	// symbol's on the cancel pool, while one symbol's listing always draws the IP pool's single weight
	for _, tc := range []struct {
		name                string
		symbol              currency.Pair
		allSymbols, drawsOn request.EndpointLimit
		query, reply        string
		exp                 []USDTMarginedFuturesOrderResponse
	}{
		{"every symbol's", currency.EMPTYPAIR, usdtMarginedFuturesGetAllOpenOrdersRate, usdtMarginedFuturesGetAllOpenOrdersRate, "", "[" + ethOrder + "," + btcOrder + "]", []USDTMarginedFuturesOrderResponse{eth, btc}},
		{"every symbol's for a cancellation", currency.EMPTYPAIR, usdtMarginedFuturesCancelAllListingRate, usdtMarginedFuturesCancelAllListingRate, "", "[" + ethOrder + "," + btcOrder + "]", []USDTMarginedFuturesOrderResponse{eth, btc}},
		{"every symbol's with none open", currency.EMPTYPAIR, usdtMarginedFuturesGetAllOpenOrdersRate, usdtMarginedFuturesGetAllOpenOrdersRate, "", "[]", []USDTMarginedFuturesOrderResponse{}},
		{"a symbol's", currency.NewBTCUSDT(), usdtMarginedFuturesGetAllOpenOrdersRate, usdtMarginedFuturesDefaultRate, "?symbol=BTCUSDT", "[" + btcOrder + "," + oldBTCOrder + "]", []USDTMarginedFuturesOrderResponse{btc, oldBTC}},
		{"a symbol's for a cancellation", currency.NewPairWithDelimiter("eth", "usdt", currency.DashDelimiter), usdtMarginedFuturesCancelAllListingRate, usdtMarginedFuturesDefaultRate, "?symbol=ETHUSDT", "[" + ethOrder + "]", []USDTMarginedFuturesOrderResponse{eth}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newExactRequestsExchange(t, exactRequest{"signed GET fapi.test/fapi/v1/openOrders" + tc.query, tc.reply})
			limitRequestsTo(t, ex, tc.drawsOn)
			result, err := ex.usdtMarginedFuturesAllAccountOpenOrdersAtRate(t.Context(), tc.symbol, tc.allSymbols)
			require.NoError(t, err, "usdtMarginedFuturesAllAccountOpenOrdersAtRate must not error")
			assert.Equal(t, tc.exp, result, "usdtMarginedFuturesAllAccountOpenOrdersAtRate should return each order in the order listed")
			assert.Equal(t, 1, sent(), "usdtMarginedFuturesAllAccountOpenOrdersAtRate should send one request")
		})
	}
	t.Run("a listing refused for its symbol", func(t *testing.T) {
		t.Parallel()
		ex, _ := newExactRequestsExchange(t, exactRequest{"signed GET fapi.test/fapi/v1/openOrders?symbol=BTCUSDT", `{"code":-1121,"msg":"Invalid symbol."}`})
		result, err := ex.usdtMarginedFuturesAllAccountOpenOrdersAtRate(t.Context(), currency.NewBTCUSDT(), usdtMarginedFuturesGetAllOpenOrdersRate)
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "usdtMarginedFuturesAllAccountOpenOrdersAtRate must return the refusal")
		assert.Equal(t, &APIError{Code: -1121, Message: "Invalid symbol."}, apiErr, "usdtMarginedFuturesAllAccountOpenOrdersAtRate should return the refusal as sent")
		assert.ErrorIs(t, err, request.ErrBadStatus, "usdtMarginedFuturesAllAccountOpenOrdersAtRate should return the refusal's HTTP status")
		assert.Nil(t, result, "usdtMarginedFuturesAllAccountOpenOrdersAtRate should return no orders")
	})

	for _, tc := range []struct {
		name       string
		symbol     currency.Pair
		allSymbols request.EndpointLimit
	}{
		{"every symbol's, mocked or live", currency.EMPTYPAIR, usdtMarginedFuturesCancelAllListingRate},
		{"a symbol's, mocked or live", currency.NewBTCUSDT(), usdtMarginedFuturesGetAllOpenOrdersRate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
			result, err := e.usdtMarginedFuturesAllAccountOpenOrdersAtRate(t.Context(), tc.symbol, tc.allSymbols)
			require.NoError(t, err, "usdtMarginedFuturesAllAccountOpenOrdersAtRate must not error")
			if mockTests && !e.HTTPRecording {
				exp := []USDTMarginedFuturesOrderResponse{
					{
						ClientOrderID: "testOrder", ExecutedQuantity: 0.001, OrderID: 22542179, OriginalQuantity: 0.002, Price: 80000, ReduceOnly: true,
						Side: SideBuy, PositionSide: "LONG", Status: "PARTIALLY_FILLED", StopPrice: 79000, ClosePosition: true, Symbol: "BTCUSDT",
						TimeInForce: "GTD", Type: OrderTypeLimit, OriginalType: "TAKE_PROFIT", UpdateTime: types.Time(time.UnixMilli(1744118400000)),
						WorkingType: "MARK_PRICE", PriceProtect: true, PriceMatch: "QUEUE", SelfTradePreventionMode: "EXPIRE_MAKER",
						GoodTillDate: types.Time(time.UnixMilli(1744300800000)), AveragePrice: 80000, CumulativeQuote: 80,
						Time: types.Time(time.UnixMilli(1744118000000)), ActivatePrice: 79500, PriceRate: 0.3,
					},
				}
				assert.Equal(t, exp, result, "usdtMarginedFuturesAllAccountOpenOrdersAtRate should decode every field")
				return
			}
			assert.NotNil(t, result, "usdtMarginedFuturesAllAccountOpenOrdersAtRate should return the open orders")
		})
	}
}

func TestGetUSDTMarginedFuturesOrderModifyHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetUSDTMarginedFuturesOrderModifyHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetUSDTMarginedFuturesOrderModifyHistory must reject a nil request")
	_, err = e.GetUSDTMarginedFuturesOrderModifyHistory(t.Context(), &USDTMarginedFuturesOrderModifyHistoryRequest{OrderID: 20072994037})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetUSDTMarginedFuturesOrderModifyHistory must reject an empty symbol")
	_, err = e.GetUSDTMarginedFuturesOrderModifyHistory(t.Context(), &USDTMarginedFuturesOrderModifyHistoryRequest{Symbol: currency.NewBTCUSDT()})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetUSDTMarginedFuturesOrderModifyHistory must reject a missing order ID")
	startTime, endTime := getTime()
	_, err = e.GetUSDTMarginedFuturesOrderModifyHistory(t.Context(), &USDTMarginedFuturesOrderModifyHistoryRequest{Symbol: currency.NewBTCUSDT(), OrderID: 20072994037, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetUSDTMarginedFuturesOrderModifyHistory must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetUSDTMarginedFuturesOrderModifyHistory(t.Context(), &USDTMarginedFuturesOrderModifyHistoryRequest{Symbol: currency.NewBTCUSDT(), OrderID: 20072994037, StartTime: startTime, EndTime: endTime, Limit: 10})
	require.NoError(t, err, "GetUSDTMarginedFuturesOrderModifyHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := []FuturesOrderAmendmentResponse{
			{
				AmendmentID:   5363,
				Symbol:        "BTCUSDT",
				Pair:          "BTCUSDT",
				OrderID:       20072994037,
				ClientOrderID: "LJ9R4QZDihCaS8UAOOLpgW",
				Time:          types.Time(time.Unix(1744118400, 0)),
				Amendment: OrderAmendment{
					Price: AmendmentChange{
						Before: 30004,
						After:  30003.2,
					},
					OriginalQuantity: AmendmentChange{
						Before: 1,
						After:  2,
					},
					Count:    3,
					ModifyID: 123,
				},
			},
		}
		assert.Equal(t, exp, result, "GetUSDTMarginedFuturesOrderModifyHistory should decode every field")
	}
}

func TestUSDTMarginedFuturesPositionMarginChangeHistory(t *testing.T) {
	t.Parallel()
	_, err := e.USDTMarginedFuturesPositionMarginChangeHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "USDTMarginedFuturesPositionMarginChangeHistory must reject a nil request")
	_, err = e.USDTMarginedFuturesPositionMarginChangeHistory(t.Context(), &USDTMarginedFuturesPositionMarginChangeHistoryRequest{Type: 1})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "USDTMarginedFuturesPositionMarginChangeHistory must reject an empty symbol")
	startTime, endTime := getTime()
	_, err = e.USDTMarginedFuturesPositionMarginChangeHistory(t.Context(), &USDTMarginedFuturesPositionMarginChangeHistoryRequest{Symbol: currency.NewBTCUSDT(), Type: 1, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "USDTMarginedFuturesPositionMarginChangeHistory must reject a start time after the end time")
	_, err = new(Exchange).USDTMarginedFuturesPositionMarginChangeHistory(t.Context(), &USDTMarginedFuturesPositionMarginChangeHistoryRequest{Symbol: currency.NewBTCUSDT(), Type: 1})
	require.ErrorIs(t, err, currency.ErrPairManagerNotInitialised, "USDTMarginedFuturesPositionMarginChangeHistory must return the error formatting the symbol")

	t.Run("returns the margin change history", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.USDTMarginedFuturesPositionMarginChangeHistory(t.Context(), &USDTMarginedFuturesPositionMarginChangeHistoryRequest{Symbol: currency.NewBTCUSDT(), Type: 1, StartTime: startTime, EndTime: endTime, Limit: 5})
		require.NoError(t, err, "USDTMarginedFuturesPositionMarginChangeHistory must not error")
		if mockTests && !e.HTTPRecording {
			exp := []USDTMarginedFuturesPositionMarginChangeResponse{
				{
					Symbol:       "BTCUSDT",
					Type:         1,
					DeltaType:    "USER_ADJUST",
					Amount:       23.36332311,
					Asset:        currency.USDT,
					Time:         types.Time(time.Unix(1744118400, 0)),
					PositionSide: "LONG",
				},
			}
			assert.Equal(t, exp, result, "USDTMarginedFuturesPositionMarginChangeHistory should decode every field")
		}
	})

	t.Run("sends the type only when it is set", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name       string
			changeType uint64
			exp        url.Values
		}{
			{"both directions", 0, url.Values{"symbol": {"BTCUSDT"}}},
			{"added", 1, url.Values{"symbol": {"BTCUSDT"}, "type": {"1"}}},
			{"reduced", 2, url.Values{"symbol": {"BTCUSDT"}, "type": {"2"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, "/fapi/v1/positionMargin/history", r.URL.Path, "USDTMarginedFuturesPositionMarginChangeHistory should request the history path")
					query := r.URL.Query()
					for _, signed := range []string{"recvWindow", "signature", "timestamp"} {
						query.Del(signed)
					}
					assert.Equal(t, tc.exp, query, "USDTMarginedFuturesPositionMarginChangeHistory should send the type only when it is set")
					_, err := w.Write([]byte(`[]`))
					assert.NoError(t, err, "Write should not error")
				})
				_, err := ex.USDTMarginedFuturesPositionMarginChangeHistory(t.Context(), &USDTMarginedFuturesPositionMarginChangeHistoryRequest{Symbol: currency.NewBTCUSDT(), Type: tc.changeType})
				require.NoError(t, err, "USDTMarginedFuturesPositionMarginChangeHistory must not error")
			})
		}
	})
}

func TestUSDTMarginedFuturesModifyIsolatedPositionMarginRequest(t *testing.T) {
	t.Parallel()
	_, err := e.USDTMarginedFuturesModifyIsolatedPositionMarginRequest(t.Context(), currency.EMPTYPAIR, "LONG", 1, 5)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "USDTMarginedFuturesModifyIsolatedPositionMarginRequest must reject an empty symbol")
	_, err = e.USDTMarginedFuturesModifyIsolatedPositionMarginRequest(t.Context(), currency.NewBTCUSDT(), "LONG", 0, 5)
	require.ErrorIs(t, err, errMarginChangeTypeInvalid, "USDTMarginedFuturesModifyIsolatedPositionMarginRequest must reject an empty change type")
	_, err = e.USDTMarginedFuturesModifyIsolatedPositionMarginRequest(t.Context(), currency.NewBTCUSDT(), "LONG", 1, 0)
	require.ErrorIs(t, err, errMarginAmountRequired, "USDTMarginedFuturesModifyIsolatedPositionMarginRequest must reject a zero amount")
	_, err = new(Exchange).USDTMarginedFuturesModifyIsolatedPositionMarginRequest(t.Context(), currency.NewBTCUSDT(), "LONG", 1, 5)
	require.ErrorIs(t, err, currency.ErrPairManagerNotInitialised, "USDTMarginedFuturesModifyIsolatedPositionMarginRequest must return the error formatting the symbol")

	testRequestFields(t, exactRequest{"signed POST fapi.test/fapi/v1/positionMargin?amount=0.5&symbol=BTCUSDT&type=2", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.USDTMarginedFuturesModifyIsolatedPositionMarginRequest(ctx, currency.NewBTCUSDT(), "", 2, 0.5)
	})
	t.Run("modifies the position margin", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		result, err := e.USDTMarginedFuturesModifyIsolatedPositionMarginRequest(t.Context(), currency.NewBTCUSDT(), "LONG", 1, 5)
		require.NoError(t, err, "USDTMarginedFuturesModifyIsolatedPositionMarginRequest must not error")
		if mockTests && !e.HTTPRecording {
			exp := &USDTMarginedFuturesModifyIsolatedPositionMarginResponse{
				Amount:  5,
				Code:    200,
				Message: "Successfully modify position margin.",
				Type:    1,
			}
			assert.Equal(t, exp, result, "USDTMarginedFuturesModifyIsolatedPositionMarginRequest should decode every field")
		}
	})

	t.Run("sends the type as given", func(t *testing.T) {
		t.Parallel()
		for _, changeType := range []uint64{1, 2} {
			t.Run(strconv.FormatUint(changeType, 10), func(t *testing.T) {
				t.Parallel()
				ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, "/fapi/v1/positionMargin", r.URL.Path, "USDTMarginedFuturesModifyIsolatedPositionMarginRequest should request the position margin path")
					assert.NoError(t, r.ParseForm(), "ParseForm should not error")
					assert.Equal(t, strconv.FormatUint(changeType, 10), r.Form.Get("type"), "USDTMarginedFuturesModifyIsolatedPositionMarginRequest should send the type as given")
					_, err := w.Write([]byte(`{"amount":5,"code":200,"msg":"Successfully modify position margin.","type":` + strconv.FormatUint(changeType, 10) + `}`))
					assert.NoError(t, err, "Write should not error")
				})
				_, err := ex.USDTMarginedFuturesModifyIsolatedPositionMarginRequest(t.Context(), currency.NewBTCUSDT(), "LONG", changeType, 5)
				require.NoError(t, err, "USDTMarginedFuturesModifyIsolatedPositionMarginRequest must not error")
			})
		}
	})
}

func TestUSDTMarginedFuturesPositionsAutoDeleveragingEstimate(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.USDTMarginedFuturesPositionsAutoDeleveragingEstimate(t.Context(), currency.NewBTCUSDT())
	require.NoError(t, err, "USDTMarginedFuturesPositionsAutoDeleveragingEstimate must not error")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesPositionAutoDeleveragingQuantileResponse{
			{
				Symbol: "BTCUSDT",
				AutoDeleveragingQuantile: USDTMarginedFuturesAutoDeleveragingQuantile{
					Long:  3,
					Short: 2,
					Hedge: 1,
					Both:  4,
				},
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesPositionsAutoDeleveragingEstimate should decode every field")
	}
}

func TestUSDTMarginedFuturesPositionsInfoV2(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.USDTMarginedFuturesPositionsInfoV2(t.Context(), currency.NewBTCUSDT())
	require.NoError(t, err, "USDTMarginedFuturesPositionsInfoV2 must not error")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesPositionInformationV2Response{
			{
				Symbol:           "BTCUSDT",
				PositionAmount:   0.001,
				EntryPrice:       80000,
				BreakEvenPrice:   80032,
				MarkPrice:        81000,
				UnrealisedProfit: 1,
				LiquidationPrice: 72400.5,
				Leverage:         10,
				MaxNotionalValue: 20000000,
				MarginType:       "isolated",
				IsolatedMargin:   8.1,
				IsAutoAddMargin:  true,
				PositionSide:     "BOTH",
				Notional:         81,
				IsolatedWallet:   8,
				UpdateTime:       types.Time(time.UnixMilli(1625474304765)),
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesPositionsInfoV2 should decode every field")
	}
}

func TestUSDTMarginedFuturesPositionsInfoV3(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.USDTMarginedFuturesPositionsInfoV3(t.Context(), currency.NewBTCUSDT())
	require.NoError(t, err, "USDTMarginedFuturesPositionsInfoV3 must not error")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesPositionInformationV3Response{
			{
				Symbol:                  "BTCUSDT",
				PositionSide:            "BOTH",
				PositionAmount:          0.001,
				EntryPrice:              80000,
				BreakEvenPrice:          80032,
				MarkPrice:               81000,
				UnrealisedProfit:        1,
				LiquidationPrice:        72400.5,
				IsolatedMargin:          8.1,
				Notional:                81,
				MarginAsset:             currency.USDT,
				IsolatedWallet:          8,
				InitialMargin:           8.1,
				MaintenanceMargin:       0.405,
				PositionInitialMargin:   8.1,
				OpenOrderInitialMargin:  1.25,
				AutoDeleveragingRanking: 2,
				BidNotional:             12.5,
				AskNotional:             6.25,
				UpdateTime:              types.Time(time.UnixMilli(1720736417660)),
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesPositionsInfoV3 should decode every field")
	}
}

func TestUSDTMarginedFuturesQueryAllAlgoOrders(t *testing.T) {
	t.Parallel()
	_, err := e.USDTMarginedFuturesQueryAllAlgoOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "USDTMarginedFuturesQueryAllAlgoOrders must reject a nil request")
	_, err = e.USDTMarginedFuturesQueryAllAlgoOrders(t.Context(), &USDTMarginedFuturesAllAlgoOrdersRequest{Limit: 10})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "USDTMarginedFuturesQueryAllAlgoOrders must reject an empty symbol")
	startTime, endTime := getTime()
	_, err = e.USDTMarginedFuturesQueryAllAlgoOrders(t.Context(), &USDTMarginedFuturesAllAlgoOrdersRequest{Symbol: currency.NewBTCUSDT(), StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "USDTMarginedFuturesQueryAllAlgoOrders must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.USDTMarginedFuturesQueryAllAlgoOrders(t.Context(), &USDTMarginedFuturesAllAlgoOrdersRequest{Symbol: currency.NewBTCUSDT(), StartTime: startTime, EndTime: endTime, Limit: 10})
	require.NoError(t, err, "USDTMarginedFuturesQueryAllAlgoOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesAlgoOrderResponse{
			{
				AlgoID:                  2146760,
				ClientAlgoID:            "6B2I9XVcJpCjqPAJ4YoFX7",
				AlgoType:                "CONDITIONAL",
				OrderType:               "TAKE_PROFIT",
				Symbol:                  "BTCUSDT",
				Side:                    "SELL",
				PositionSide:            "LONG",
				TimeInForce:             "GTC",
				Quantity:                0.01,
				AlgoStatus:              "NEW",
				TriggerPrice:            90000,
				Price:                   90000,
				IcebergQuantity:         "null",
				SelfTradePreventionMode: "EXPIRE_MAKER",
				WorkingType:             "MARK_PRICE",
				PriceMatch:              "QUEUE",
				ClosePosition:           true,
				PriceProtect:            true,
				ReduceOnly:              true,
				CreateTime:              types.Time(time.UnixMilli(1750485492076)),
				UpdateTime:              types.Time(time.UnixMilli(1750485492076)),
				TriggerTime:             types.Time(time.UnixMilli(1750514545091)),
				GoodTillDate:            types.Time(time.Unix(1750550400, 0)),
				ActualOrderID:           "20072994037",
				ActualPrice:             90000,
				TakeProfitTriggerPrice:  91000,
				TakeProfitPrice:         91000,
				StopLossTriggerPrice:    85000,
				StopLossPrice:           85000,
				TakeProfitOrderType:     "LIMIT",
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesQueryAllAlgoOrders should decode every field")
	}
}

func TestUSDTMarginedFuturesFetchOpenOrder(t *testing.T) {
	t.Parallel()
	_, err := e.USDTMarginedFuturesFetchOpenOrder(t.Context(), currency.EMPTYPAIR, 123, "")
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "USDTMarginedFuturesFetchOpenOrder must reject an empty symbol")
	_, err = e.USDTMarginedFuturesFetchOpenOrder(t.Context(), currency.NewBTCUSDT(), 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "USDTMarginedFuturesFetchOpenOrder must reject a missing order ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.USDTMarginedFuturesFetchOpenOrder(t.Context(), currency.NewBTCUSDT(), 123, "")
	require.NoError(t, err, "USDTMarginedFuturesFetchOpenOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &USDTMarginedFuturesOrderResponse{
			ClientOrderID:           "testOrder",
			ExecutedQuantity:        0.001,
			OrderID:                 123,
			OriginalQuantity:        0.002,
			Price:                   80000,
			ReduceOnly:              true,
			Side:                    "BUY",
			PositionSide:            "LONG",
			Status:                  "PARTIALLY_FILLED",
			StopPrice:               79000,
			ClosePosition:           true,
			Symbol:                  "BTCUSDT",
			TimeInForce:             "GTD",
			Type:                    "LIMIT",
			OriginalType:            "TAKE_PROFIT",
			UpdateTime:              types.Time(time.Unix(1744118400, 0)),
			WorkingType:             "MARK_PRICE",
			PriceProtect:            true,
			PriceMatch:              "QUEUE",
			SelfTradePreventionMode: "EXPIRE_MAKER",
			GoodTillDate:            types.Time(time.Unix(1744300800, 0)),
			AveragePrice:            80000,
			CumulativeQuote:         80,
			Time:                    types.Time(time.Unix(1744118000, 0)),
			ActivatePrice:           79500,
			PriceRate:               0.3,
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesFetchOpenOrder should decode every field")
	}
}

func TestUSDTMarginedFuturesAccountForcedOrders(t *testing.T) {
	t.Parallel()
	_, err := e.USDTMarginedFuturesAccountForcedOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "USDTMarginedFuturesAccountForcedOrders must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.USDTMarginedFuturesAccountForcedOrders(t.Context(), &USDTMarginedFuturesForceOrdersRequest{Symbol: currency.NewBTCUSDT(), StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "USDTMarginedFuturesAccountForcedOrders must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.USDTMarginedFuturesAccountForcedOrders(t.Context(), &USDTMarginedFuturesForceOrdersRequest{Symbol: currency.NewBTCUSDT(), AutoCloseType: "ADL", StartTime: startTime, EndTime: endTime, Limit: 5})
	require.NoError(t, err, "USDTMarginedFuturesAccountForcedOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []USDTMarginedFuturesForceOrderResponse{
			{
				OrderID:          6071832819,
				Symbol:           "BTCUSDT",
				Pair:             "BTCUSDT",
				Status:           "FILLED",
				ClientOrderID:    "autoclose-1596107620040000020",
				Price:            10871.09,
				AveragePrice:     10913.21,
				OriginalQuantity: 0.001,
				ExecutedQuantity: 0.001,
				CumulativeQuote:  10.91321,
				CumulativeBase:   0.001,
				TimeInForce:      "IOC",
				Type:             "LIMIT",
				ReduceOnly:       true,
				ClosePosition:    true,
				Side:             "SELL",
				PositionSide:     "BOTH",
				StopPrice:        10800,
				WorkingType:      "CONTRACT_PRICE",
				OriginalType:     "LIMIT",
				Time:             types.Time(time.UnixMilli(1744118400044)),
				UpdateTime:       types.Time(time.UnixMilli(1744118400087)),
			},
		}
		assert.Equal(t, exp, result, "USDTMarginedFuturesAccountForcedOrders should decode every field")
	}
}

func TestKeepaliveUSDTMarginedFuturesUserDataStream(t *testing.T) {
	t.Parallel()
	if e.HTTPRecording {
		t.Skip("recording would write the account's listen key into the fixtures")
	}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	if !mockTests {
		// Keeps the close tests from invalidating the listen key between its start and keepalive
		liveListenKeys.RLock()
		defer liveListenKeys.RUnlock()
		_, err := e.StartUSDTMarginedFuturesUserDataStream(t.Context())
		require.NoError(t, err, "StartUSDTMarginedFuturesUserDataStream must not error")
	}
	result, err := e.KeepaliveUSDTMarginedFuturesUserDataStream(t.Context())
	require.NoError(t, err, "KeepaliveUSDTMarginedFuturesUserDataStream must not error")
	if mockTests {
		exp := &FuturesListenKeyResponse{ListenKey: "pqia91ma19a5s61cv6a81va65sdf19v8a65a1a5s61cv6a81va65sdf19v8a65a1"}
		assert.Equal(t, exp, result, "KeepaliveUSDTMarginedFuturesUserDataStream should decode every field")
		return
	}
	assert.NotEmpty(t, result.ListenKey, "KeepaliveUSDTMarginedFuturesUserDataStream should return the listen key")
}

func TestStartUSDTMarginedFuturesUserDataStream(t *testing.T) {
	t.Parallel()
	if e.HTTPRecording {
		t.Skip("recording would write the account's listen key into the fixtures")
	}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.StartUSDTMarginedFuturesUserDataStream(t.Context())
	require.NoError(t, err, "StartUSDTMarginedFuturesUserDataStream must not error")
	if mockTests {
		exp := &FuturesListenKeyResponse{ListenKey: "pqia91ma19a5s61cv6a81va65sdf19v8a65a1a5s61cv6a81va65sdf19v8a65a1"}
		assert.Equal(t, exp, result, "StartUSDTMarginedFuturesUserDataStream should decode every field")
		return
	}
	assert.NotEmpty(t, result.ListenKey, "StartUSDTMarginedFuturesUserDataStream should return a listen key")
}

func TestCloseUSDTMarginedFuturesUserDataStream(t *testing.T) {
	t.Parallel()
	// Closing invalidates the listen key every client of the account shares
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if !mockTests {
		liveListenKeys.Lock()
		defer liveListenKeys.Unlock()
	}
	assert.NoError(t, e.CloseUSDTMarginedFuturesUserDataStream(t.Context()), "CloseUSDTMarginedFuturesUserDataStream should not error")
}
