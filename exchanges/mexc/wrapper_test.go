package mexc

import (
	"bytes"
	"cmp"
	"context"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/core"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/deposit"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fundingrate"
	"github.com/thrasher-corp/gocryptotrader/exchanges/futures"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/portfolio/withdraw"
	"github.com/thrasher-corp/gocryptotrader/types"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

// futuresContractsReply holds the venue's details of a linear and an inverse contract, trimmed to the fields read
const futuresContractsReply = `[{"symbol":"BTC_USDT","baseCoin":"BTC","quoteCoin":"USDT","settleCoin":"USDT",` +
	`"contractSize":0.0001,"minLeverage":1,"maxLeverage":500,"priceUnit":0.1,"volUnit":1,"minVol":1,"maxVol":400000,` +
	`"limitMaxVol":2500000,"state":0,"apiAllowed":true,"futureType":1,"createTime":1591242684000},{"symbol":"BTC_USD",` +
	`"baseCoin":"BTC","quoteCoin":"USD","settleCoin":"BTC","contractSize":100,"minLeverage":1,"maxLeverage":125,` +
	`"priceUnit":0.1,"volUnit":1,"minVol":1,"maxVol":2800,"limitMaxVol":2800,"state":0,"apiAllowed":true,"futureType":1,` +
	`"createTime":1608718223000}]`

// futuresContractsRoute serves the contract details the wrapper reads contract sizes and settlement currencies from
var futuresContractsRoute = futuresRoute{method: http.MethodGet, path: "contract/detail/country", data: futuresContractsReply}

// futuresFilledOrderReply is a filled isolated market order opening a long position
const futuresFilledOrderReply = `{"orderId":"739106551624717312","symbol":"BTC_USDT","positionId":1109973831,` +
	`"price":109777.5,"priceStr":"109777.500000000000000000","vol":5,"leverage":2,"side":1,"category":1,"orderType":5,` +
	`"dealAvgPrice":109777.5,"dealAvgPriceStr":"109777.500000000000000000","dealVol":5,"orderMargin":27.444375,` +
	`"takerFee":0.0329,"makerFee":0,"profit":0,"feeCurrency":"USDT","openType":1,"state":3,"externalOid":"gct-1",` +
	`"errorCode":0,"usedMargin":27.444375,"createTime":1761887134000,"updateTime":1761887135000,"positionMode":1,` +
	`"version":2,"showCancelReason":0,"showProfitRateShare":0,"bboTypeNum":0,"totalFee":0.0329,` +
	`"zeroSaveTotalFeeBinance":0,"zeroTradeTotalFeeBinance":0.0329}`

// futuresFilledOrder returns futuresFilledOrderReply as it decodes
func futuresFilledOrder() *FuturesOrderResponse {
	return &FuturesOrderResponse{
		OrderID:                  "739106551624717312",
		Symbol:                   "BTC_USDT",
		PositionID:               "1109973831",
		Price:                    109777.5,
		PriceExact:               109777.5,
		Volume:                   5,
		Leverage:                 2,
		Side:                     FuturesSideOpenLong,
		Category:                 FuturesOrderCategoryLimit,
		OrderType:                FuturesOrderTypeMarket,
		DealAveragePrice:         109777.5,
		DealAveragePriceExact:    109777.5,
		DealVolume:               5,
		OrderMargin:              27.444375,
		UsedMargin:               27.444375,
		TakerFee:                 0.0329,
		FeeCurrency:              currency.USDT,
		OpenType:                 FuturesOpenTypeIsolated,
		State:                    FuturesOrderStateFilled,
		ExternalOrderID:          "gct-1",
		CreateTime:               types.Time(time.UnixMilli(1761887134000)),
		UpdateTime:               types.Time(time.UnixMilli(1761887135000)),
		PositionMode:             FuturesPositionModeHedge,
		Version:                  2,
		TotalFee:                 0.0329,
		ZeroTradeTotalFeeBinance: 0.0329,
	}
}

// futuresFilledOrderDetail returns futuresFilledOrderReply as an exchange's wrapper maps it
func futuresFilledOrderDetail(exchangeName string) *order.Detail {
	return &order.Detail{
		Leverage:             2,
		Price:                109777.5,
		Amount:               5,
		ContractAmount:       5,
		AverageExecutedPrice: 109777.5,
		ExecutedAmount:       5,
		Cost:                 54.88875,
		CostAsset:            currency.USDT,
		Fee:                  0.0329,
		FeeAsset:             currency.USDT,
		Exchange:             exchangeName,
		OrderID:              "739106551624717312",
		ClientOrderID:        "gct-1",
		Type:                 order.Market,
		Side:                 order.Buy,
		Status:               order.Filled,
		AssetType:            asset.Futures,
		Date:                 time.UnixMilli(1761887134000),
		LastUpdated:          time.UnixMilli(1761887135000),
		Pair:                 futuresTradablePair,
		MarginType:           margin.Isolated,
	}
}

// futuresOpenPositionReply is an isolated long position
const futuresOpenPositionReply = `{"positionId":1109973831,"symbol":"BTC_USDT","positionType":1,"openType":1,"state":1,` +
	`"holdVol":5,"holdAvgPrice":109777.5,"openAvgPrice":109777.5,"liquidatePrice":55020.5,"oim":27.444375,"im":27.444375,` +
	`"realised":-0.0329,"leverage":2,"createTime":1761887133854,"updateTime":1761887133854,"version":1,"unRealizedPnl":-0.0039}`

func TestGetFuturesContractDetails(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesContractDetails(t.Context(), asset.Spot)
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset)
	_, err = e.GetFuturesContractDetails(t.Context(), asset.USDTMarginedFutures)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	result, err := e.GetFuturesContractDetails(t.Context(), asset.Futures)
	require.NoError(t, err, "GetFuturesContractDetails must not error")
	if mockTests {
		// HOOKED_USDT is closed to API trading, so it is listed but not active
		exp := []futures.Contract{
			{
				Exchange:           "MEXC",
				Name:               futuresTradablePair,
				Underlying:         currency.NewBTCUSDT(),
				Asset:              asset.Futures,
				StartDate:          time.Unix(1591242684, 0),
				IsActive:           true,
				Status:             "enabled",
				Type:               futures.Perpetual,
				SettlementType:     futures.Linear,
				SettlementCurrency: currency.USDT,
				MarginCurrency:     currency.USDT,
				Multiplier:         0.0001,
				MaxLeverage:        500,
			},
			{
				Exchange:           "MEXC",
				Name:               currency.NewPairWithDelimiter("ETH", "USDT", currency.UnderscoreDelimiter),
				Underlying:         currency.NewPair(currency.ETH, currency.USDT),
				Asset:              asset.Futures,
				StartDate:          time.Unix(1591243107, 0),
				IsActive:           true,
				Status:             "enabled",
				Type:               futures.Perpetual,
				SettlementType:     futures.Linear,
				SettlementCurrency: currency.USDT,
				MarginCurrency:     currency.USDT,
				Multiplier:         0.01,
				MaxLeverage:        500,
			},
			{
				Exchange:           "MEXC",
				Name:               futuresInversePair,
				Underlying:         currency.NewBTCUSD(),
				Asset:              asset.Futures,
				StartDate:          time.Unix(1608718223, 0),
				IsActive:           true,
				Status:             "enabled",
				Type:               futures.Perpetual,
				SettlementType:     futures.Inverse,
				SettlementCurrency: currency.BTC,
				MarginCurrency:     currency.BTC,
				Multiplier:         100,
				MaxLeverage:        125,
			},
			{
				Exchange:           "MEXC",
				Name:               currency.NewPairWithDelimiter("HOOKED", "USDT", currency.UnderscoreDelimiter),
				Underlying:         currency.NewPair(currency.NewCode("HOOKED"), currency.USDT),
				Asset:              asset.Futures,
				StartDate:          time.Unix(1791098820, 0),
				Status:             "enabled",
				Type:               futures.Perpetual,
				SettlementType:     futures.Linear,
				SettlementCurrency: currency.USDT,
				MarginCurrency:     currency.USDT,
				Multiplier:         10,
				MaxLeverage:        20,
			},
		}
		assert.Equal(t, exp, result, "every recorded contract should be mapped")
		return
	}
	contracts := make(map[string]futures.Contract, len(result))
	for i := range result {
		contracts[result[i].Name.String()] = result[i]
	}
	linear, ok := contracts[futuresTradablePair.String()]
	require.True(t, ok, "the linear contract must be listed")
	assert.Equal(t, futures.Perpetual, linear.Type, "the linear contract should be perpetual")
	assert.Equal(t, futures.Linear, linear.SettlementType, "a USDT margined contract should be linear")
	assert.Equal(t, currency.USDT, linear.SettlementCurrency, "the linear contract should settle in USDT")
	assert.True(t, linear.IsActive, "the linear contract should be active")
	assert.Positive(t, linear.Multiplier, "the linear contract should carry its size")
	inverse, ok := contracts[futuresInversePair.String()]
	require.True(t, ok, "the inverse contract must be listed")
	assert.Equal(t, futures.Inverse, inverse.SettlementType, "a coin margined contract should be inverse")
	assert.Equal(t, currency.BTC, inverse.SettlementCurrency, "the inverse contract should settle in its base currency")
}

func TestFuturesContractStatus(t *testing.T) {
	t.Parallel()
	for state, exp := range map[uint8]string{
		FuturesContractStateEnabled:   "enabled",
		FuturesContractStateDelivery:  "delivery",
		FuturesContractStateDelivered: "delivered",
		FuturesContractStateOffline:   "offline",
		FuturesContractStatePaused:    "paused",
		9:                             "unknown",
	} {
		t.Run("state "+strconv.Itoa(int(state)), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, futuresContractStatus(state), "state %d should be named", state)
		})
	}
}

func TestGetLatestFundingRates(t *testing.T) {
	t.Parallel()
	_, err := e.GetLatestFundingRates(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer)
	_, err = e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Spot, Pair: spotTradablePair})
	require.ErrorIs(t, err, futures.ErrNotPerpetualFuture)

	result, err := e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Futures, Pair: futuresTradablePair, IncludePredictedRate: true})
	require.NoError(t, err, "GetLatestFundingRates must not error")
	require.Len(t, result, 1, "the contract's rate must be returned")
	if mockTests {
		assert.False(t, result[0].TimeChecked.IsZero(), "the rate should record when it was checked")
		result[0].TimeChecked = time.Time{}
		// The latest rate is the current funding period's, from the start of its eight hour cycle, and the venue
		// publishes no rate for the period after
		exp := fundingrate.LatestRateResponse{
			Exchange:       "MEXC",
			Asset:          asset.Futures,
			Pair:           futuresTradablePair,
			LatestRate:     fundingrate.Rate{Time: time.Unix(1792828800, 0), Rate: decimal.MustFromFloat(0.000034)},
			TimeOfNextRate: time.Unix(1792857600, 0),
		}
		assert.Equal(t, exp, result[0], "the current funding period's rate should be mapped")
	} else {
		assert.False(t, result[0].LatestRate.Time.IsZero(), "the current funding period's rate should carry its start")
		assert.True(t, result[0].TimeOfNextRate.After(result[0].LatestRate.Time), "the next funding should follow the period's start")
		assert.Zero(t, result[0].PredictedUpcomingRate, "no rate should be predicted, as the venue publishes none for the period after")
	}

	result, err = e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Futures})
	require.NoError(t, err, "GetLatestFundingRates must not error for the enabled pairs")
	require.Len(t, result, 2, "every enabled contract's rate must be returned")
	if mockTests {
		for i := range result {
			assert.Falsef(t, result[i].TimeChecked.IsZero(), "rate %d should record when it was checked", i)
			result[i].TimeChecked = time.Time{}
		}
		exp := []fundingrate.LatestRateResponse{
			{
				Exchange:       "MEXC",
				Asset:          asset.Futures,
				Pair:           futuresTradablePair,
				LatestRate:     fundingrate.Rate{Time: time.Unix(1792828800, 0), Rate: decimal.MustFromFloat(0.000034)},
				TimeOfNextRate: time.Unix(1792857600, 0),
			},
			{
				Exchange:       "MEXC",
				Asset:          asset.Futures,
				Pair:           futuresInversePair,
				LatestRate:     fundingrate.Rate{Time: time.Unix(1792828800, 0), Rate: decimal.MustFromFloat(0.000076)},
				TimeOfNextRate: time.Unix(1792857600, 0),
			},
		}
		assert.Equal(t, exp, result, "every enabled contract's rate should be mapped")
	}

	// The enabled contracts' rates are read in one request, and a rate's period starts its cycle before the next
	// funding; without a cycle or a next funding time, the period's start is unknown
	for name, tc := range map[string]struct {
		cycle string
		next  string
		start time.Time
	}{
		"eight hour cycle":       {cycle: "8", next: "1792857600000", start: time.Unix(1792828800, 0)},
		"one hour cycle":         {cycle: "1", next: "1792857600000", start: time.Unix(1792854000, 0)},
		"no cycle":               {cycle: "0", next: "1792857600000"},
		"no next funding":        {cycle: "8", next: "0"},
		"cycle beyond durations": {cycle: "18446744073709551615", next: "1792857600000"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rate := func(symbol string) string {
				return `{"symbol":"` + symbol + `","fundingRate":0.0001,"collectCycle":` + tc.cycle + `,"nextSettleTime":` + tc.next + `}`
			}
			handler, requests := countRequests(futuresHandler(t, futuresRoute{
				method: http.MethodGet,
				path:   "contract/funding_rate",
				data:   "[" + rate("BTC_USDT") + "," + rate("ETH_USDT") + "," + rate("BTC_USD") + "]",
			}))
			ex := testExchangeFor(t, handler, liveUnavailable)
			result, err := ex.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Futures, IncludePredictedRate: true})
			require.NoError(t, err, "GetLatestFundingRates must not error for the enabled pairs")
			assert.EqualValues(t, 1, requests.Load(), "the enabled contracts' rates should be read in one request")
			require.Len(t, result, 2, "every enabled contract's rate must be returned")
			for i, pair := range []currency.Pair{futuresTradablePair, futuresInversePair} {
				assert.Truef(t, result[i].Pair.Equal(pair), "rate %d should be %s's", i, pair)
				assert.Equalf(t, tc.start, result[i].LatestRate.Time, "%s's rate should be timed at its period's start", pair)
				assert.Truef(t, decimal.MustFromFloat(0.0001).Equal(result[i].LatestRate.Rate), "%s's rate should be its current one", pair)
				assert.Zerof(t, result[i].PredictedUpcomingRate, "%s should have no predicted rate", pair)
			}
		})
	}

	t.Run("request for the pairs asked for", func(t *testing.T) {
		t.Parallel()
		rate := func(symbol, fundingRate string) string {
			return `{"symbol":"` + symbol + `","fundingRate":` + fundingRate + `,"collectCycle":8,"nextSettleTime":1792857600000}`
		}
		ethUSDT := currency.NewPairWithDelimiter("ETH", "USDT", currency.UnderscoreDelimiter)
		for _, tc := range []struct {
			name string
			// available, where set, replaces the contracts offered
			available currency.Pairs
			enabled   currency.Pairs
			pair      currency.Pair
			path      string
			data      string
			exp       currency.Pair
			rate      float64
			// missing is the contract without a rate, which the error names alone
			missing string
			// refused has the venue refuse the rates read in its reply
			refused bool
		}{
			{
				name: "no pair named reads every contract's rate", enabled: currency.Pairs{futuresTradablePair},
				path: "contract/funding_rate", data: "[" + rate("ETH_USDT", "0.0007") + "," + rate("BTC_USDT", "0.0001") + "]",
				exp: futuresTradablePair, rate: 0.0001,
			},
			{
				name: "pair named reads its contract's rate", enabled: currency.Pairs{futuresTradablePair, futuresInversePair}, pair: currency.NewBTCUSD(),
				path: "contract/funding_rate/BTC_USD", data: rate("BTC_USD", "0.0002"),
				exp: futuresInversePair, rate: 0.0002,
			},
			{
				name: "pair named but not enabled reads its contract's rate", enabled: currency.Pairs{futuresTradablePair}, pair: currency.NewBTCUSD(),
				path: "contract/funding_rate/BTC_USD", data: rate("BTC_USD", "0.0002"),
				exp: futuresInversePair, rate: 0.0002,
			},
			{
				name:      "no pair named and the first enabled contract's rate missing",
				available: currency.Pairs{futuresTradablePair, ethUSDT}, enabled: currency.Pairs{futuresTradablePair, ethUSDT},
				path: "contract/funding_rate", data: "[" + rate("ETH_USDT", "0.0007") + "]", missing: "BTC_USDT",
			},
			{
				name:      "no pair named and the second enabled contract's rate missing",
				available: currency.Pairs{futuresTradablePair, ethUSDT}, enabled: currency.Pairs{futuresTradablePair, ethUSDT},
				path: "contract/funding_rate", data: "[" + rate("BTC_USDT", "0.0001") + "]", missing: "ETH_USDT",
			},
			{
				name: "no pair named and no rate listed", enabled: currency.Pairs{futuresTradablePair},
				path: "contract/funding_rate", data: "[]", missing: "BTC_USDT",
			},
			{
				name: "no pair named with a null rate listed first", enabled: currency.Pairs{futuresTradablePair},
				path: "contract/funding_rate", data: "[null," + rate("BTC_USDT", "0.0001") + "]",
				exp: futuresTradablePair, rate: 0.0001,
			},
			{
				name: "pair named without a rate", enabled: currency.Pairs{futuresTradablePair}, pair: futuresTradablePair,
				path: "contract/funding_rate/BTC_USDT", data: "null", missing: "BTC_USDT",
			},
			{
				name: "pair named with no rate listed", enabled: currency.Pairs{futuresTradablePair}, pair: futuresTradablePair,
				path: "contract/funding_rate/BTC_USDT", data: "[]", missing: "BTC_USDT",
			},
			{
				name: "pair named with a null rate", enabled: currency.Pairs{futuresTradablePair}, pair: futuresTradablePair,
				path: "contract/funding_rate/BTC_USDT", data: "[null]", missing: "BTC_USDT",
			},
			{
				name: "pair named answered with another contract's rate", enabled: currency.Pairs{futuresTradablePair}, pair: futuresTradablePair,
				path: "contract/funding_rate/BTC_USDT", data: rate("ETH_USDT", "0.0007"), missing: "BTC_USDT",
			},
			{name: "no pair named and the rates read refused", enabled: currency.Pairs{futuresTradablePair}, path: "contract/funding_rate", refused: true},
			{name: "pair named and its rate read refused", enabled: currency.Pairs{futuresTradablePair}, pair: futuresTradablePair, path: "contract/funding_rate/BTC_USDT", refused: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				handler, requests := countRequests(futuresHandler(t, futuresRoute{method: http.MethodGet, path: tc.path, data: tc.data}))
				if tc.refused {
					handler, requests = countRequests(func(w http.ResponseWriter, r *http.Request) {
						assert.Equal(t, http.MethodGet, r.Method, "the rates should be read with a GET")
						assert.Equal(t, "/api/v1/"+tc.path, r.URL.Path, "the rates should be read from the path expected")
						w.Header().Set("Content-Type", "application/json")
						_, _ = w.Write([]byte(`{"success":false,"code":510,"message":"Requests are too frequent, please try again later"}`))
					})
				}
				ex := testExchangeFor(t, handler, liveUnavailable)
				if tc.available != nil {
					require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, tc.available, false), "StorePairs must not error")
				}
				require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, tc.enabled, true), "StorePairs must not error")
				result, err := ex.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Futures, Pair: tc.pair})
				if tc.refused {
					if assert.ErrorIs(t, err, errFuturesRequestFailed, "GetLatestFundingRates should return the venue's refusal") {
						assert.ErrorContains(t, err, "510", "the error should carry the refusal's code")
					}
					assert.Nil(t, result, "no rates should be returned with an error")
					assert.EqualValues(t, 1, requests.Load(), "the rates should be read in one request")
					return
				}
				if tc.missing != "" {
					if assert.ErrorIs(t, err, fundingrate.ErrNoFundingRatesFound, "GetLatestFundingRates should return the error expected") {
						assert.EqualError(t, err, fundingrate.ErrNoFundingRatesFound.Error()+": "+tc.missing, "the error should name the contract without a rate alone")
					}
					assert.Nil(t, result, "no rates should be returned with an error")
					assert.EqualValues(t, 1, requests.Load(), "the rates should be read in one request")
					return
				}
				require.NoError(t, err, "GetLatestFundingRates must not error")
				assert.EqualValues(t, 1, requests.Load(), "the rate should be read in one request")
				require.Len(t, result, 1, "the rate asked for must be returned")
				assert.Equal(t, tc.exp, result[0].Pair, "the rate should be the pair asked for")
				assert.True(t, decimal.MustFromFloat(tc.rate).Equal(result[0].LatestRate.Rate), "the rate should be the pair's own")
			})
		}
	})
}

func TestGetHistoricalFundingRates(t *testing.T) {
	t.Parallel()
	t.Run("pages", func(t *testing.T) {
		t.Parallel()
		newest := time.UnixMilli(1792800000000).UTC()
		settled := func(i int) time.Time { return newest.Add(-time.Duration(i) * 8 * time.Hour) }
		page := func(n int, data string) futuresRoute {
			return futuresRoute{method: http.MethodGet, path: "contract/funding_rate/history", query: "page_num=" + strconv.Itoa(n) + "&page_size=1000&symbol=BTC_USDT", data: data}
		}
		// rates returns the rates settled from the oldest to the newest given, oldest first
		rates := func(oldest, latest int, rate float64) []fundingrate.Rate {
			r := make([]fundingrate.Rate, 0, oldest-latest+1)
			for i := oldest; i >= latest; i-- {
				r = append(r, fundingrate.Rate{Time: settled(i), Rate: decimal.MustFromFloat(rate)})
			}
			return r
		}
		for name, tc := range map[string]struct {
			start, end time.Time
			routes     []futuresRoute
			// refusedPage, where set, is the page whose read the venue refuses in its reply
			refusedPage int
			exp         []fundingrate.Rate
			err         error
		}{
			// The venue lists no settlement for a contract without one, such as one not listed
			"no rate settled": {
				routes: []futuresRoute{page(1, fundingRatePage(newest, 0, 0, 0.0001))},
				err:    fundingrate.ErrNoFundingRatesFound,
			},
			"the only rate settled after the window": {
				end:    settled(0).Add(-time.Hour),
				routes: []futuresRoute{page(1, fundingRatePage(newest, 0, 1, 0.0001))},
				err:    fundingrate.ErrNoFundingRatesFound,
			},
			"the only rate settled before the window": {
				start:  settled(0).Add(time.Hour),
				routes: []futuresRoute{page(1, fundingRatePage(newest, 0, 1, 0.0001))},
				err:    fundingrate.ErrNoFundingRatesFound,
			},
			"no history": {
				routes: []futuresRoute{page(1, "null")},
				err:    fundingrate.ErrNoFundingRatesFound,
			},
			"the first page read refused": {
				refusedPage: 1,
				err:         errFuturesRequestFailed,
			},
			"a later page read refused": {
				start:       settled(1500),
				routes:      []futuresRoute{page(1, fundingRatePage(newest, 0, 1000, 0.0001))},
				refusedPage: 2,
				err:         errFuturesRequestFailed,
			},
			"one rate settled": {
				routes: []futuresRoute{page(1, fundingRatePage(newest, 0, 1, 0.0001))},
				exp:    rates(0, 0, 0.0001),
			},
			"latest": {
				routes: []futuresRoute{page(1, fundingRatePage(newest, 0, 1000, 0.0001))},
				exp:    rates(999, 0, 0.0001),
			},
			"start on the second page": {
				start: settled(1500), end: settled(0),
				routes: []futuresRoute{page(1, fundingRatePage(newest, 0, 1000, 0.0001)), page(2, fundingRatePage(newest, 1000, 1000, 0.0001))},
				exp:    rates(1500, 0, 0.0001),
			},
			"end on the second page": {
				end: settled(1200),
				routes: []futuresRoute{
					page(1, fundingRatePage(newest, 0, 1000, 0.0001)), page(2, fundingRatePage(newest, 1000, 1000, 0.0001)), page(3, fundingRatePage(newest, 2000, 0, 0.0001)),
				},
				exp: rates(1999, 1200, 0.0001),
			},
			"end before a full page": {
				end:    settled(500),
				routes: []futuresRoute{page(1, fundingRatePage(newest, 0, 1000, 0.0001)), page(2, fundingRatePage(newest, 1000, 1000, 0.0001))},
				exp:    rates(1499, 500, 0.0001),
			},
			// A page number the venue ignores serves the first page again, which must end the paging
			"repeated page": {
				start: settled(1500), end: settled(0),
				routes: []futuresRoute{page(1, fundingRatePage(newest, 0, 1000, 0.0001)), page(2, fundingRatePage(newest, 0, 1000, 0.0001))},
				exp:    rates(999, 0, 0.0001),
			},
			// Rates settled while paging push the end of the first page onto the next, which repeats them; the repeats carry
			// another rate to show that each settlement is returned once, as first listed
			"overlapping page": {
				start: settled(1500), end: settled(0),
				routes: []futuresRoute{page(1, fundingRatePage(newest, 0, 1000, 0.0001)), page(2, fundingRatePage(newest, 990, 1000, 0.0002))},
				exp:    append(rates(1500, 1000, 0.0002), rates(999, 0, 0.0001)...),
			},
			"start in a last page of one rate": {
				start:  settled(1000),
				routes: []futuresRoute{page(1, fundingRatePage(newest, 0, 1000, 0.0001)), page(2, fundingRatePage(newest, 1000, 1, 0.0001))},
				exp:    rates(1000, 0, 0.0001),
			},
			"a page without data after a full page": {
				start:  settled(1500),
				routes: []futuresRoute{page(1, fundingRatePage(newest, 0, 1000, 0.0001)), page(2, "null")},
				exp:    rates(999, 0, 0.0001),
			},
			"start a nanosecond after a settlement": {
				start:  settled(1).Add(time.Nanosecond),
				routes: []futuresRoute{page(1, fundingRatePage(newest, 0, 1000, 0.0001))},
				exp:    rates(0, 0, 0.0001),
			},
			"end a nanosecond before a settlement": {
				end:    settled(0).Add(-time.Nanosecond),
				routes: []futuresRoute{page(1, fundingRatePage(newest, 0, 1000, 0.0001)), page(2, fundingRatePage(newest, 1000, 1, 0.0001))},
				exp:    rates(1000, 1, 0.0001),
			},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				handler := futuresHandler(t, tc.routes...)
				refused := page(tc.refusedPage, "")
				var mu sync.Mutex
				var pagesRead []string
				ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					pagesRead = append(pagesRead, r.URL.Query().Get("page_num"))
					mu.Unlock()
					if tc.refusedPage != 0 && refused.matches(t, r, nil) {
						w.Header().Set("Content-Type", "application/json")
						_, _ = w.Write([]byte(`{"success":false,"code":510,"message":"Requests are too frequent, please try again later"}`))
						return
					}
					handler(w, r)
				}, liveUnavailable)
				result, err := ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.Futures, Pair: futuresTradablePair, StartDate: tc.start, EndDate: tc.end})
				if tc.err != nil {
					assert.ErrorIs(t, err, tc.err, "GetHistoricalFundingRates should return the error expected")
					assert.Nil(t, result, "no rates should be returned with an error")
					if tc.refusedPage != 0 {
						assert.ErrorContains(t, err, "510", "the error should carry the refusal's code")
						expPages := make([]string, tc.refusedPage)
						for i := range expPages {
							expPages[i] = strconv.Itoa(i + 1)
						}
						mu.Lock()
						defer mu.Unlock()
						assert.Equal(t, expPages, pagesRead, "the pages should be read in order up to the refused one")
					}
					return
				}
				require.NoError(t, err, "GetHistoricalFundingRates must not error")
				// Settle times are read in the local time zone
				result.StartDate, result.EndDate, result.LatestRate.Time = result.StartDate.UTC(), result.EndDate.UTC(), result.LatestRate.Time.UTC()
				for i := range result.FundingRates {
					result.FundingRates[i].Time = result.FundingRates[i].Time.UTC()
				}
				latest := tc.exp[len(tc.exp)-1]
				assert.Equal(t, &fundingrate.HistoricalRates{
					Exchange:     "MEXC",
					Asset:        asset.Futures,
					Pair:         futuresTradablePair,
					StartDate:    tc.exp[0].Time,
					EndDate:      latest.Time,
					LatestRate:   latest,
					FundingRates: tc.exp,
				}, result, "every rate asked for should be returned once, as first listed, oldest first")
			})
		}
	})

	t.Run("the predicted rate asked for", func(t *testing.T) {
		t.Parallel()
		current := func(symbol string) string {
			return `{"symbol":"` + symbol + `","fundingRate":0.0002,"collectCycle":8,"nextSettleTime":1792828800000}`
		}
		for _, tc := range []struct {
			name string
			// settlements counts the rates the history lists
			settlements int
			end         time.Time
			// reply answers the current rate read, which a window without a settled rate leaves unread
			reply   string
			reads   int32
			err     error
			mention string
		}{
			{name: "no current rate", settlements: 1, reply: `{"success":true,"code":0,"data":null}`, reads: 1, err: fundingrate.ErrNoFundingRatesFound, mention: "BTC_USDT"},
			{name: "no current rate listed", settlements: 1, reply: `{"success":true,"code":0,"data":[]}`, reads: 1, err: fundingrate.ErrNoFundingRatesFound, mention: "BTC_USDT"},
			{name: "a null current rate", settlements: 1, reply: `{"success":true,"code":0,"data":[null]}`, reads: 1, err: fundingrate.ErrNoFundingRatesFound, mention: "BTC_USDT"},
			{name: "the contract's current rate and another", settlements: 1, reply: `{"success":true,"code":0,"data":[` + current("BTC_USDT") + `,` + current("ETH_USDT") + `]}`, reads: 1, err: fundingrate.ErrNoFundingRatesFound, mention: "BTC_USDT"},
			{name: "another contract's current rate and the contract's", settlements: 1, reply: `{"success":true,"code":0,"data":[` + current("ETH_USDT") + `,` + current("BTC_USDT") + `]}`, reads: 1, err: fundingrate.ErrNoFundingRatesFound, mention: "BTC_USDT"},
			{name: "the current rate read refused", settlements: 1, reply: `{"success":false,"code":510,"message":"Requests are too frequent, please try again later"}`, reads: 1, err: errFuturesRequestFailed, mention: "510"},
			{name: "no rate settled", err: fundingrate.ErrNoFundingRatesFound},
			{name: "the only rate settled after the window", settlements: 1, end: time.UnixMilli(1792800000000).Add(-time.Hour), err: fundingrate.ErrNoFundingRatesFound},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				history := futuresHandler(t, futuresRoute{
					method: http.MethodGet,
					path:   "contract/funding_rate/history",
					query:  "page_num=1&page_size=1000&symbol=BTC_USDT",
					data:   fundingRatePage(time.UnixMilli(1792800000000), 0, tc.settlements, 0.0001),
				})
				var reads atomic.Int32
				ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/api/v1/contract/funding_rate/BTC_USDT" {
						history(w, r)
						return
					}
					reads.Add(1)
					assert.Equal(t, http.MethodGet, r.Method, "the current rate should be read with a GET")
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(tc.reply))
				}, liveUnavailable)
				result, err := ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.Futures, Pair: futuresTradablePair, EndDate: tc.end, IncludePredictedRate: true})
				if assert.ErrorIs(t, err, tc.err, "GetHistoricalFundingRates should return the error expected") && tc.mention != "" {
					assert.ErrorContains(t, err, tc.mention, "the error should carry the contract or the refusal")
				}
				assert.Nil(t, result, "no rates should be returned with an error")
				assert.Equal(t, tc.reads, reads.Load(), "the current rate should be read once a rate has settled within the window, and only then")
			})
		}
	})

	_, err := e.GetHistoricalFundingRates(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer)
	_, err = e.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.Spot, Pair: spotTradablePair})
	require.ErrorIs(t, err, futures.ErrNotPerpetualFuture)
	_, err = e.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.Futures})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)
	_, err = e.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.Futures, Pair: futuresTradablePair, IncludePayments: true})
	require.ErrorIs(t, err, common.ErrFunctionNotSupported)
	start, end := futuresWindow()
	_, err = e.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.Futures, Pair: futuresTradablePair, StartDate: end, EndDate: start})
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	result, err := e.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.Futures, Pair: futuresTradablePair, IncludePredictedRate: true})
	require.NoError(t, err, "GetHistoricalFundingRates must not error")
	// The recorded page of settled rates is trimmed to its newest five
	rate := func(settled int64, value float64) fundingrate.Rate {
		return fundingrate.Rate{Time: time.Unix(settled, 0), Rate: decimal.MustFromFloat(value)}
	}
	recorded := []fundingrate.Rate{
		rate(1792713600, 0.000052), rate(1792742400, 0.000072), rate(1792771200, 0.0001), rate(1792800000, 0.000039), rate(1792828800, 0.000035),
	}
	if mockTests {
		exp := &fundingrate.HistoricalRates{
			Exchange:              "MEXC",
			Asset:                 asset.Futures,
			Pair:                  futuresTradablePair,
			StartDate:             time.Unix(1792713600, 0),
			EndDate:               time.Unix(1792828800, 0),
			LatestRate:            recorded[4],
			PredictedUpcomingRate: rate(1792857600, 0.000034),
			FundingRates:          recorded,
			TimeOfNextRate:        time.Unix(1792857600, 0),
		}
		assert.Equal(t, exp, result, "the settled rates should be mapped oldest first, with the predicted rate")
	} else {
		require.NotEmpty(t, result.FundingRates, "settled rates must be returned")
		for i := 1; i < len(result.FundingRates); i++ {
			assert.Truef(t, result.FundingRates[i].Time.After(result.FundingRates[i-1].Time), "rate %d should follow the one before it", i)
		}
		assert.Equal(t, result.FundingRates[len(result.FundingRates)-1], result.LatestRate, "the latest rate should be the newest settled")
		assert.True(t, result.TimeOfNextRate.After(result.LatestRate.Time), "the next funding should follow the latest")
	}

	start = start.Add(-7 * 24 * time.Hour)
	result, err = e.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.Futures, Pair: futuresTradablePair, StartDate: start, EndDate: end})
	require.NoError(t, err, "GetHistoricalFundingRates must not error within a window")
	if mockTests {
		// The window ends before the newest recorded rate, and its dates are those of the rates returned
		exp := &fundingrate.HistoricalRates{
			Exchange:     "MEXC",
			Asset:        asset.Futures,
			Pair:         futuresTradablePair,
			StartDate:    time.Unix(1792713600, 0),
			EndDate:      time.Unix(1792800000, 0),
			LatestRate:   recorded[3],
			FundingRates: recorded[:4],
		}
		assert.Equal(t, exp, result, "the window's rates should be mapped")
		return
	}
	require.NotEmpty(t, result.FundingRates, "the window's rates must be returned")
	for i := range result.FundingRates {
		assert.Falsef(t, result.FundingRates[i].Time.Before(start), "rate %d should not precede the window", i)
		assert.Falsef(t, result.FundingRates[i].Time.After(end), "rate %d should not follow the window", i)
	}
}

func TestIsPerpetualFutureCurrency(t *testing.T) {
	t.Parallel()
	is, err := e.IsPerpetualFutureCurrency(asset.Futures, futuresTradablePair)
	require.NoError(t, err, "IsPerpetualFutureCurrency must not error")
	assert.True(t, is, "every futures contract should be perpetual")
	is, err = e.IsPerpetualFutureCurrency(asset.Spot, spotTradablePair)
	require.NoError(t, err, "IsPerpetualFutureCurrency must not error")
	assert.False(t, is, "a spot pair should not be perpetual")
}

//nolint:tparallel // the cases share ex and the contracts it read, in order
func TestGetCollateralCurrencyForContract(t *testing.T) {
	t.Parallel()
	_, _, err := e.GetCollateralCurrencyForContract(asset.Spot, spotTradablePair)
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset)
	_, _, err = e.GetCollateralCurrencyForContract(asset.Futures, currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	ex := newPrivateTestExchange(t, futuresHandler(t, futuresContractsRoute))
	_, _, err = ex.GetCollateralCurrencyForContract(asset.Futures, futuresTradablePair)
	require.ErrorIs(t, err, errContractNotFound, "an unread contract must not be guessed")

	_, err = ex.GetFuturesContracts(t.Context(), currency.EMPTYPAIR)
	require.NoError(t, err, "GetFuturesContracts must not error")
	// The cases share ex and the contracts it read, in order, so each also checks that a call keeps nothing from the last
	for p, exp := range map[currency.Pair]currency.Code{futuresTradablePair: currency.USDT, futuresInversePair: currency.BTC} {
		t.Run(p.String(), func(t *testing.T) {
			code, a, err := ex.GetCollateralCurrencyForContract(asset.Futures, p)
			require.NoErrorf(t, err, "GetCollateralCurrencyForContract must not error for %s", p)
			assert.Equalf(t, exp, code, "%s should settle in %s", p, exp)
			assert.Equalf(t, asset.Futures, a, "%s collateral should be held in the futures account", p)
		})
	}
}

func TestGetOpenInterest(t *testing.T) {
	t.Parallel()
	_, err := e.GetOpenInterest(t.Context(), key.PairAsset{Base: spotTradablePair.Base.Item, Quote: spotTradablePair.Quote.Item, Asset: asset.Spot})
	require.ErrorIs(t, err, asset.ErrNotSupported)

	linear := key.PairAsset{Base: futuresTradablePair.Base.Item, Quote: futuresTradablePair.Quote.Item, Asset: asset.Futures}
	inverse := key.PairAsset{Base: futuresInversePair.Base.Item, Quote: futuresInversePair.Quote.Item, Asset: asset.Futures}
	// MEXC lists ETH_USDT and ETH_USD, but neither is among the test exchange's available futures pairs
	notHeld := key.PairAsset{Base: currency.ETH.Item, Quote: currency.USDT.Item, Asset: asset.Futures}
	notHeldInverse := key.PairAsset{Base: currency.ETH.Item, Quote: currency.USD.Item, Asset: asset.Futures}
	spot := key.PairAsset{Base: linear.Base, Quote: linear.Quote, Asset: asset.Spot}
	type refusal struct {
		name     string
		keys     []key.PairAsset
		err      error
		requests int32
	}
	refusals := []refusal{
		{"a key holding nothing asked for", []key.PairAsset{{}}, asset.ErrNotSupported, 0},
		{"a spot pair and a contract asked for", []key.PairAsset{spot, linear}, asset.ErrNotSupported, 0},
		{"a contract and a spot pair asked for", []key.PairAsset{linear, spot}, asset.ErrNotSupported, 0},
		{"a spot pair between 2 contracts asked for", []key.PairAsset{linear, spot, inverse}, asset.ErrNotSupported, 0},
		{"a contract and an options pair not held asked for", []key.PairAsset{linear, {Base: currency.ETH.Item, Quote: currency.USDT.Item, Asset: asset.Options}}, asset.ErrNotSupported, 0},
		{"a contract and an options quote asked for", []key.PairAsset{linear, {Quote: currency.USDT.Item, Asset: asset.Options}}, asset.ErrNotSupported, 0},
		{"a futures key naming no pair asked for", []key.PairAsset{{Asset: asset.Futures}}, currency.ErrCurrencyPairEmpty, 0},
		{"0 contracts asked for and refused by the venue", nil, request.ErrBadStatus, 1},
		{"a contract asked for and refused by the venue", []key.PairAsset{linear}, request.ErrBadStatus, 1},
		{"a contract not held asked for and refused by the venue", []key.PairAsset{notHeld}, request.ErrBadStatus, 1},
		{"2 contracts asked for and refused by the venue", []key.PairAsset{linear, inverse}, request.ErrBadStatus, 1},
	}
	for _, a := range append(asset.Supported(), asset.Empty, asset.All) {
		if a != asset.Futures {
			refusals = append(refusals, refusal{"a pair of asset " + strconv.Quote(a.String()) + " asked for", []key.PairAsset{{Base: linear.Base, Quote: linear.Quote, Asset: a}}, asset.ErrNotSupported, 0})
		}
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, requests := newRefusingTestExchange(t)
			result, err := ex.GetOpenInterest(t.Context(), tc.keys...)
			assert.ErrorIsf(t, err, tc.err, "GetOpenInterest should return the error expected for %s", tc.name)
			assert.Emptyf(t, result, "no open interest should be returned for %s", tc.name)
			assert.Equalf(t, tc.requests, requests.Load(), "the requests expected should be sent for %s", tc.name)
		})
	}
	t.Run("2 contracts asked for after the call is cancelled", func(t *testing.T) {
		t.Parallel()
		ex, requests := newRefusingTestExchange(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		result, err := ex.GetOpenInterest(ctx, linear, inverse)
		assert.ErrorIs(t, err, context.Canceled, "GetOpenInterest should return the cancellation")
		assert.Empty(t, result, "no open interest should be returned once cancelled")
		assert.Zero(t, requests.Load(), "nothing should be sent once cancelled")
	})
	t.Run("a contract asked for and refused in the venue's reply", func(t *testing.T) {
		t.Parallel()
		ex := newPrivateTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":false,"code":1001,"message":"Contract does not exist"}`))
		})
		result, err := ex.GetOpenInterest(t.Context(), linear)
		assert.ErrorIs(t, err, errFuturesRequestFailed, "GetOpenInterest should return the venue's refusal")
		assert.Empty(t, result, "no open interest should be returned with the refusal")
	})
	for _, tc := range []struct {
		name       string
		keys       []key.PairAsset
		refused    bool
		readBefore []string
	}{
		{"0 contracts asked for, the venue giving no details of BTC_USDT", nil, false, nil},
		{"BTC_USDT asked for alone, the venue giving no details of it", []key.PairAsset{linear}, false, nil},
		{"2 contracts asked for, the venue giving no details of BTC_USDT", []key.PairAsset{linear, inverse}, false, nil},
		{"0 contracts asked for, the venue refusing its catalogue", nil, true, nil},
		{"BTC_USDT asked for alone, the venue refusing its catalogue", []key.PairAsset{linear}, true, nil},
		{"2 contracts asked for, the venue refusing its catalogue", []key.PairAsset{linear, inverse}, true, nil},
		{"2 contracts asked for, BTC_USDT read before and the venue refusing its catalogue", []key.PairAsset{linear, inverse}, true, []string{"BTC_USDT"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			details := futuresHandler(t,
				futuresRoute{method: http.MethodGet, path: "contract/ticker", query: "symbol=BTC_USDT", data: `{"symbol":"BTC_USDT","holdVol":490217124}`},
				futuresRoute{method: http.MethodGet, path: "contract/ticker", data: `[{"symbol":"BTC_USD","holdVol":1724933},{"symbol":"BTC_USDT","holdVol":490217124}]`},
				futuresRoute{method: http.MethodGet, path: "contract/detail/country", data: `[{"symbol":"BTC_USD","baseCoin":"BTC","quoteCoin":"USD","settleCoin":"BTC","contractSize":100,"state":0,"apiAllowed":true}]`},
			)
			venue, reads := countCatalogueReads(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.refused && r.URL.Path == "/api/v1/contract/detail/country" {
					http.Error(w, "refused", http.StatusTeapot)
					return
				}
				details(w, r)
			})
			ex := newPrivateTestExchange(t, venue)
			for _, symbol := range tc.readBefore {
				ex.storeFuturesContracts([]*FuturesContractResponse{{Symbol: symbol, ContractSize: 0.0001}})
			}
			result, err := ex.GetOpenInterest(t.Context(), tc.keys...)
			if tc.refused {
				assert.ErrorIsf(t, err, request.ErrBadStatus, "GetOpenInterest should return the venue's refusal for %s", tc.name)
				assert.ErrorContainsf(t, err, "418", "the venue's status should be kept in the error for %s", tc.name)
			} else {
				assert.ErrorIsf(t, err, errContractNotFound, "GetOpenInterest should not guess a contract's size for %s", tc.name)
				assert.ErrorContainsf(t, err, "BTC_USDT", "the error should name the contract without details for %s", tc.name)
			}
			assert.Emptyf(t, result, "no open interest should be returned with the error for %s", tc.name)
			assert.Equalf(t, int32(1), reads.Load(), "the contract catalogue should be read once for %s", tc.name)
		})
	}
	t.Run("a venue's open interest changing between calls", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		details := futuresHandler(t, futuresContractsRoute)
		ex := newPrivateTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/contract/ticker" {
				details(w, r)
				return
			}
			hold := strconv.Itoa(int(calls.Add(1)))
			data := `[{"symbol":"BTC_USDT","holdVol":` + hold + `},{"symbol":"BTC_USD","holdVol":` + hold + `}]`
			if r.URL.Query().Get("symbol") == "BTC_USDT" {
				data = `{"symbol":"BTC_USDT","holdVol":` + hold + `}`
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":true,"code":0,"data":` + data + `}`))
		})
		held := func(hold float64) futures.OpenInterest {
			return futures.OpenInterest{Key: key.NewExchangeAssetPair("MEXC", asset.Futures, futuresTradablePair), OpenInterest: hold * 0.0001}
		}
		heldInverse := func(hold float64) futures.OpenInterest {
			return futures.OpenInterest{Key: key.NewExchangeAssetPair("MEXC", asset.Futures, futuresInversePair), OpenInterest: hold * 100}
		}
		exp := [][]futures.OpenInterest{{held(1), heldInverse(1)}, {held(2), heldInverse(2)}, {held(3)}, {held(4)}, {heldInverse(5)}}
		results := make([][]futures.OpenInterest, 0, len(exp))
		for call, keys := range [][]key.PairAsset{nil, nil, {linear}, {linear}, nil} {
			if call == len(exp)-1 {
				require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, currency.Pairs{futuresInversePair}, true), "StorePairs must not error")
			}
			result, err := ex.GetOpenInterest(t.Context(), keys...)
			require.NoErrorf(t, err, "GetOpenInterest must not error for call %d", call+1)
			results = append(results, result)
		}
		for i := range exp {
			assert.ElementsMatchf(t, exp[i], results[i], "call %d should keep the open interest the venue held then", i+1)
		}
	})
	t.Run("contracts not held or listed without details beside one asked for", func(t *testing.T) {
		t.Parallel()
		venue, reads := countCatalogueReads(t, futuresHandler(t,
			futuresRoute{method: http.MethodGet, path: "contract/ticker", query: "symbol=ETH_USDT", data: `{"contractId":11,"symbol":"ETH_USDT","lastPrice":1673.19,"bid1":1673.19,"ask1":1673.2,"volume24":60110586,"holdVol":42844344,"timestamp":1795808103890}`},
			futuresRoute{method: http.MethodGet, path: "contract/ticker", data: `[{"symbol":"BTC_USDT","holdVol":490217124},{"symbol":"ETH_USDT","holdVol":42844344},{"symbol":"TON_USDT","holdVol":0}]`},
			futuresContractsRoute,
		))
		ex := newPrivateTestExchange(t, venue)
		for _, keys := range [][]key.PairAsset{{notHeld}, {notHeld, notHeldInverse}} {
			result, err := ex.GetOpenInterest(t.Context(), keys...)
			require.NoErrorf(t, err, "GetOpenInterest must not error for %d contracts not held", len(keys))
			assert.Emptyf(t, result, "no open interest should be returned for %d contracts not held", len(keys))
		}
		assert.Zero(t, reads.Load(), "no contract details should be read for contracts the exchange does not hold")
		exp := []futures.OpenInterest{{Key: key.NewExchangeAssetPair("MEXC", asset.Futures, futuresTradablePair), OpenInterest: 49021.712400000004}}
		for i, keys := range [][]key.PairAsset{nil, {linear, inverse}, nil} {
			result, err := ex.GetOpenInterest(t.Context(), keys...)
			require.NoErrorf(t, err, "GetOpenInterest must not error for call %d", i+1)
			assert.Equalf(t, exp, result, "the contract held should be returned for call %d", i+1)
		}
		assert.Equal(t, int32(1), reads.Load(), "the contract catalogue should be read once, not for contracts nobody asked for")
	})
	t.Run("a contract and one held but not listed asked for twice", func(t *testing.T) {
		t.Parallel()
		venue, reads := countCatalogueReads(t, futuresHandler(t,
			futuresRoute{method: http.MethodGet, path: "contract/ticker", data: `[{"symbol":"BTC_USDT","holdVol":490217124},{"symbol":"BTC_USD","holdVol":1724933}]`},
			futuresContractsRoute,
		))
		ex := newPrivateTestExchange(t, venue)
		unlisted := currency.NewPairWithDelimiter("HOOKED", "USDT", currency.UnderscoreDelimiter)
		held := currency.Pairs{futuresTradablePair, futuresInversePair, unlisted}
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, held, false), "StorePairs must not error")
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, held, true), "StorePairs must not error")
		exp := []futures.OpenInterest{{Key: key.NewExchangeAssetPair("MEXC", asset.Futures, futuresTradablePair), OpenInterest: 49021.712400000004}}
		for call := range 2 {
			result, err := ex.GetOpenInterest(t.Context(), linear, key.PairAsset{Base: unlisted.Base.Item, Quote: unlisted.Quote.Item, Asset: asset.Futures})
			require.NoErrorf(t, err, "GetOpenInterest must not error for call %d", call+1)
			assert.Equalf(t, exp, result, "the contract the venue lists should be returned for call %d", call+1)
		}
		assert.Equal(t, int32(1), reads.Load(), "the contract catalogue should be read once, not for the contract the venue does not list")
	})

	result, err := e.GetOpenInterest(t.Context(), linear)
	require.NoError(t, err, "GetOpenInterest must not error for a contract")
	require.Len(t, result, 1, "the contract's open interest must be returned")
	// The open interest is the contracts held times each contract's size, in the base currency of a linear contract
	// and the quote currency of an inverse one
	if mockTests {
		exp := []futures.OpenInterest{{Key: key.NewExchangeAssetPair("MEXC", asset.Futures, futuresTradablePair), OpenInterest: 48989.418000000005}}
		assert.Equal(t, exp, result, "the contract's open interest should be mapped")
	} else {
		assert.Equal(t, key.NewExchangeAssetPair("MEXC", asset.Futures, futuresTradablePair), result[0].Key, "the contract asked for should be returned")
		assert.Positive(t, result[0].OpenInterest, "the open interest should be positive")
	}

	reversed := key.PairAsset{Base: currency.USDT.Item, Quote: currency.BTC.Item, Asset: asset.Futures}
	linearInterest := futures.OpenInterest{Key: key.NewExchangeAssetPair("MEXC", asset.Futures, futuresTradablePair), OpenInterest: 49021.712400000004}
	inverseInterest := futures.OpenInterest{Key: key.NewExchangeAssetPair("MEXC", asset.Futures, futuresInversePair), OpenInterest: 172493300}
	ethUSDT := currency.NewPairWithDelimiter("ETH", "USDT", currency.UnderscoreDelimiter)
	eth := key.PairAsset{Base: ethUSDT.Base.Item, Quote: ethUSDT.Quote.Item, Asset: asset.Futures}

	// e enables every futures pair it holds, so mixed enables BTC_USDT and ETH_USDT and holds BTC_USD without enabling it;
	// it stores ETH_USDT in lower case, as a pair is the same pair whatever its case
	mixed := newIsolatedTestExchange(t)
	lowerETHUSDT := currency.NewPairWithDelimiter("eth", "usdt", currency.UnderscoreDelimiter)
	require.NoError(t, mixed.CurrencyPairs.StorePairs(asset.Futures, currency.Pairs{futuresTradablePair, lowerETHUSDT, futuresInversePair}, false), "StorePairs must not error")
	require.NoError(t, mixed.CurrencyPairs.StorePairs(asset.Futures, currency.Pairs{futuresTradablePair, lowerETHUSDT}, true), "StorePairs must not error")
	mixedLinear := futures.OpenInterest{Key: key.NewExchangeAssetPair(mixed.Name, asset.Futures, futuresTradablePair), OpenInterest: 49021.712400000004}
	mixedETH := futures.OpenInterest{Key: key.NewExchangeAssetPair(mixed.Name, asset.Futures, ethUSDT), OpenInterest: 1292265.95}
	mixedInverse := futures.OpenInterest{Key: key.NewExchangeAssetPair(mixed.Name, asset.Futures, futuresInversePair), OpenInterest: 172493300}

	// noneEnabled and assetDisabled each leave the contracts they hold out of a request naming none, the one with no
	// pair enabled and the other with the futures asset disabled and its pairs still listed as enabled
	noneEnabled := newIsolatedTestExchange(t)
	require.NoError(t, noneEnabled.CurrencyPairs.StorePairs(asset.Futures, currency.Pairs{futuresTradablePair, ethUSDT, futuresInversePair}, false), "StorePairs must not error")
	require.NoError(t, noneEnabled.CurrencyPairs.StorePairs(asset.Futures, nil, true), "StorePairs must not error")
	noneEnabledLinear := futures.OpenInterest{Key: key.NewExchangeAssetPair(noneEnabled.Name, asset.Futures, futuresTradablePair), OpenInterest: 49021.712400000004}
	noneEnabledETH := futures.OpenInterest{Key: key.NewExchangeAssetPair(noneEnabled.Name, asset.Futures, ethUSDT), OpenInterest: 1292265.95}
	assetDisabled := newIsolatedTestExchange(t)
	require.NoError(t, assetDisabled.CurrencyPairs.SetAssetEnabled(asset.Futures, false), "SetAssetEnabled must not error")
	assetDisabledLinearAlone := futures.OpenInterest{Key: key.NewExchangeAssetPair(assetDisabled.Name, asset.Futures, futuresTradablePair), OpenInterest: 48989.418000000005}
	assetDisabledLinear := futures.OpenInterest{Key: key.NewExchangeAssetPair(assetDisabled.Name, asset.Futures, futuresTradablePair), OpenInterest: 49021.712400000004}

	silent := newPrivateTestExchange(t, futuresHandler(t, futuresRoute{method: http.MethodGet, path: "contract/ticker", data: "[]"}))

	// MEXC's recording holds three open contracts, so unrecorded's venue serves kinds its live lists hold too: a hold past
	// 32 bits (ONE_USDT's, given to BTC_USD), a second inverse contract, a USDC contract closed to API trading, a contract
	// without open positions, contracts its exchange doesn't hold and one its exchange holds that the venue doesn't list,
	// with IDs, prices and sizes from live captures; it adds a null ticker and trading beside no open positions
	linearTicker := `{"contractId":10,"symbol":"BTC_USDT","lastPrice":59859.1,"holdVol":0,"volume24":40,"amount24":240}`
	notHeldTicker := `{"contractId":11,"symbol":"ETH_USDT","lastPrice":1673.19,"fairPrice":1673.12,"indexPrice":1673.74,"holdVol":42844344,"volume24":60110586,"amount24":1019553142.453,"timestamp":1795808103890}`
	notHeldInverseTicker := `{"contractId":87,"symbol":"XRP_USD","lastPrice":0.9504,"holdVol":1539380,"volume24":715752,"amount24":7491338.120431873}`
	unrecordedTickers := "[" + linearTicker + ",null," + notHeldTicker + `,{"contractId":77,"symbol":"BTC_USD","lastPrice":59792.8,"holdVol":7149673884,"volume24":422315},` +
		`{"contractId":78,"symbol":"ETH_USD","lastPrice":1668.53,"holdVol":16956407,"volume24":2561949},` + notHeldInverseTicker +
		`,{"contractId":1104,"symbol":"BTC_USDC","lastPrice":59798.5,"holdVol":30817658,"volume24":11420803}]`
	unrecordedDetails := strings.TrimSuffix(futuresContractsReply, "]") +
		`,{"id":11,"symbol":"ETH_USDT","baseCoin":"ETH","quoteCoin":"USDT","settleCoin":"USDT","contractSize":0.01,"state":0,"apiAllowed":true,"type":1}` +
		`,{"id":78,"symbol":"ETH_USD","baseCoin":"ETH","quoteCoin":"USD","settleCoin":"ETH","contractSize":10,"state":0,"apiAllowed":true,"type":1}` +
		`,{"id":87,"symbol":"XRP_USD","baseCoin":"XRP","quoteCoin":"USD","settleCoin":"XRP","contractSize":10,"state":0,"apiAllowed":true,"type":1}` +
		`,{"id":1104,"symbol":"BTC_USDC","baseCoin":"BTC","quoteCoin":"USDC","settleCoin":"USDC","contractSize":0.0001,"state":0,"apiAllowed":false,"type":1}]`
	unrecorded := newPrivateTestExchange(t, futuresHandler(t,
		futuresRoute{method: http.MethodGet, path: "contract/ticker", query: "symbol=BTC_USDT", data: linearTicker},
		futuresRoute{method: http.MethodGet, path: "contract/ticker", query: "symbol=ETH_USDT", data: notHeldTicker},
		futuresRoute{method: http.MethodGet, path: "contract/ticker", query: "symbol=XRP_USD", data: notHeldInverseTicker},
		futuresRoute{method: http.MethodGet, path: "contract/ticker", data: unrecordedTickers},
		futuresRoute{method: http.MethodGet, path: "contract/detail/country", data: unrecordedDetails},
	))
	ethUSD := currency.NewPairWithDelimiter("ETH", "USD", currency.UnderscoreDelimiter)
	btcUSDC := currency.NewPairWithDelimiter("BTC", "USDC", currency.UnderscoreDelimiter)
	unlisted := currency.NewPairWithDelimiter("HOOKED", "USDT", currency.UnderscoreDelimiter)
	unrecordedPairs := currency.Pairs{futuresTradablePair, futuresInversePair, ethUSD, btcUSDC, unlisted}
	require.NoError(t, unrecorded.CurrencyPairs.StorePairs(asset.Futures, unrecordedPairs, false), "StorePairs must not error")
	require.NoError(t, unrecorded.CurrencyPairs.StorePairs(asset.Futures, unrecordedPairs, true), "StorePairs must not error")
	heldInverse := key.PairAsset{Base: ethUSD.Base.Item, Quote: ethUSD.Quote.Item, Asset: asset.Futures}
	usdc := key.PairAsset{Base: btcUSDC.Base.Item, Quote: btcUSDC.Quote.Item, Asset: asset.Futures}
	notHeldXRP := key.PairAsset{Base: currency.XRP.Item, Quote: currency.USD.Item, Asset: asset.Futures}
	unrecordedLinear := futures.OpenInterest{Key: linearInterest.Key}
	unrecordedInverse := futures.OpenInterest{Key: inverseInterest.Key, OpenInterest: 714967388400}
	unrecordedOtherInverse := futures.OpenInterest{Key: key.NewExchangeAssetPair("MEXC", asset.Futures, ethUSD), OpenInterest: 169564070}
	unrecordedUSDC := futures.OpenInterest{Key: key.NewExchangeAssetPair("MEXC", asset.Futures, btcUSDC), OpenInterest: 3081.7658}

	// keysOf returns the contracts an answer names, as a live answer's amounts change from call to call
	keysOf := func(interests []futures.OpenInterest) []key.ExchangeAssetPair {
		keys := make([]key.ExchangeAssetPair, len(interests))
		for i := range interests {
			keys[i] = interests[i].Key
		}
		return keys
	}
	// Each exchange's cases run in order, so a change of selection from one case to the next can show a call keeping
	// contracts from the last
	for _, tc := range []struct {
		name string
		ex   *Exchange
		keys []key.PairAsset
		exp  []futures.OpenInterest
	}{
		{"2 contracts asked for", e, []key.PairAsset{linear, inverse}, []futures.OpenInterest{linearInterest, inverseInterest}},
		{"a contract and one not held asked for", e, []key.PairAsset{inverse, notHeld}, []futures.OpenInterest{inverseInterest}},
		{"the other contract and one not held asked for", e, []key.PairAsset{linear, notHeld}, []futures.OpenInterest{linearInterest}},
		{"a contract and the other one reversed asked for", e, []key.PairAsset{inverse, reversed}, []futures.OpenInterest{inverseInterest}},
		{"0 contracts asked for in an empty list", e, []key.PairAsset{}, []futures.OpenInterest{linearInterest, inverseInterest}},
		{"a contract asked for twice", e, []key.PairAsset{linear, linear}, []futures.OpenInterest{linearInterest}},
		{"0 contracts asked for", e, nil, []futures.OpenInterest{linearInterest, inverseInterest}},
		{"the inverse contract asked for alone", e, []key.PairAsset{inverse}, []futures.OpenInterest{inverseInterest}},
		{"2 contracts asked for, the inverse one first", e, []key.PairAsset{inverse, linear}, []futures.OpenInterest{linearInterest, inverseInterest}},
		{"a contract, a base without a quote and a quote without a base asked for", e, []key.PairAsset{inverse, {Base: currency.BTC.Item, Asset: asset.Futures}, {Quote: currency.USDT.Item, Asset: asset.Futures}}, []futures.OpenInterest{inverseInterest}},
		{"a contract after one not held and one reversed asked for", e, []key.PairAsset{notHeld, reversed, linear}, []futures.OpenInterest{linearInterest}},
		{"2 not held asked for", e, []key.PairAsset{notHeld, notHeldInverse}, nil},
		{"a contract, the other and the first again asked for", e, []key.PairAsset{linear, inverse, linear}, []futures.OpenInterest{linearInterest, inverseInterest}},
		{"BT_CUSD and one not held asked for", e, []key.PairAsset{{Base: currency.NewCode("BT").Item, Quote: currency.NewCode("CUSD").Item, Asset: asset.Futures}, notHeld}, nil},
		{"0 contracts asked for, one held but not enabled", mixed, nil, []futures.OpenInterest{mixedLinear, mixedETH}},
		{"2 contracts asked for, one not enabled", mixed, []key.PairAsset{linear, inverse}, []futures.OpenInterest{mixedLinear, mixedInverse}},
		{"0 contracts asked for in an empty list, one held but not enabled", mixed, []key.PairAsset{}, []futures.OpenInterest{mixedLinear, mixedETH}},
		{"a contract not enabled asked for alone", mixed, []key.PairAsset{inverse}, []futures.OpenInterest{mixedInverse}},
		{"2 enabled contracts with one quote asked for", mixed, []key.PairAsset{linear, eth}, []futures.OpenInterest{mixedLinear, mixedETH}},
		{"3 contracts asked for, one not enabled", mixed, []key.PairAsset{linear, eth, inverse}, []futures.OpenInterest{mixedLinear, mixedETH, mixedInverse}},
		{"an enabled contract and one not held asked for, one held but not enabled", mixed, []key.PairAsset{linear, notHeldInverse}, []futures.OpenInterest{mixedLinear}},
		{"a contract not enabled and one not held asked for", mixed, []key.PairAsset{inverse, notHeldInverse}, []futures.OpenInterest{mixedInverse}},
		{"0 contracts asked for, none enabled", noneEnabled, nil, nil},
		{"2 contracts with one quote asked for, none enabled", noneEnabled, []key.PairAsset{linear, eth}, []futures.OpenInterest{noneEnabledLinear, noneEnabledETH}},
		{"0 contracts asked for, the futures asset disabled", assetDisabled, nil, nil},
		{"a contract asked for alone, the futures asset disabled", assetDisabled, []key.PairAsset{linear}, []futures.OpenInterest{assetDisabledLinearAlone}},
		{"a contract and one not held asked for, the futures asset disabled", assetDisabled, []key.PairAsset{linear, eth}, []futures.OpenInterest{assetDisabledLinear}},
		{"0 contracts asked for, the venue listing none", silent, nil, nil},
		{"0 contracts asked for, the reply holding a null ticker", unrecorded, nil, []futures.OpenInterest{unrecordedLinear, unrecordedInverse, unrecordedOtherInverse, unrecordedUSDC}},
		{"one not held asked for alone", unrecorded, []key.PairAsset{notHeld}, nil},
		{"2 contracts asked for, one without open positions", unrecorded, []key.PairAsset{linear, inverse}, []futures.OpenInterest{unrecordedLinear, unrecordedInverse}},
		{"a contract without open positions asked for alone", unrecorded, []key.PairAsset{linear}, []futures.OpenInterest{unrecordedLinear}},
		{"2 not held asked for, both listed", unrecorded, []key.PairAsset{notHeld, notHeldXRP}, nil},
		{"a contract and one held but not listed asked for", unrecorded, []key.PairAsset{linear, {Base: unlisted.Base.Item, Quote: unlisted.Quote.Item, Asset: asset.Futures}}, []futures.OpenInterest{unrecordedLinear}},
		{"2 inverse contracts and one closed to API trading asked for", unrecorded, []key.PairAsset{inverse, heldInverse, usdc}, []futures.OpenInterest{unrecordedInverse, unrecordedOtherInverse, unrecordedUSDC}},
		{"an inverse contract not held asked for alone", unrecorded, []key.PairAsset{notHeldXRP}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err = tc.ex.GetOpenInterest(t.Context(), tc.keys...)
			require.NoErrorf(t, err, "GetOpenInterest must not error for %s", tc.name)
			// A caller can look a contract up by its key, so each key must hold the shared currency items, not copies
			for _, interest := range result {
				assert.Truef(t, slices.ContainsFunc(tc.exp, func(exp futures.OpenInterest) bool { return exp.Key == interest.Key }), "%v should be keyed as expected for %s", interest.Key, tc.name)
			}
			if !mockTests {
				assert.ElementsMatchf(t, keysOf(tc.exp), keysOf(result), "GetOpenInterest should return the contracts selected for %s", tc.name)
				return
			}
			assert.ElementsMatchf(t, tc.exp, result, "GetOpenInterest should return each selected contract's open interest for %s", tc.name)
		})
	}
}

func TestFuturesVolumes(t *testing.T) {
	t.Parallel()
	linear := &FuturesContractResponse{BaseCoin: currency.BTC, QuoteCoin: currency.USDT, SettleCoin: currency.USDT, ContractSize: 0.0001}
	base, quote := futuresVolumes(linear, 1000, 5000)
	assert.InDelta(t, 0.1, base, 1e-12, "a linear contract's base volume should be its contracts times its size")
	assert.Equal(t, 5000.0, quote, "a linear contract's quote volume should be its turnover")

	inverse := &FuturesContractResponse{BaseCoin: currency.BTC, QuoteCoin: currency.USD, SettleCoin: currency.BTC, ContractSize: 100}
	base, quote = futuresVolumes(inverse, 10, 0.02)
	assert.Equal(t, 0.02, base, "an inverse contract's base volume should be its turnover")
	assert.Equal(t, 1000.0, quote, "an inverse contract's quote volume should be its contracts times its size")
}

func TestFuturesCost(t *testing.T) {
	t.Parallel()
	cost := futuresCost(&FuturesContractResponse{BaseCoin: currency.BTC, QuoteCoin: currency.USDT, SettleCoin: currency.USDT, ContractSize: 0.0001}, 5, 100000)
	assert.InDelta(t, 50.0, cost, 1e-9, "a linear contract should be worth its contracts times its size and price in its settlement currency")

	cost = futuresCost(&FuturesContractResponse{BaseCoin: currency.BTC, QuoteCoin: currency.USD, SettleCoin: currency.BTC, ContractSize: 100}, 5, 100000)
	assert.InDelta(t, 0.005, cost, 1e-12, "an inverse contract should be worth its contracts times its size over the price in its settlement currency")
}

func TestFuturesQuoteCost(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		contract *FuturesContractResponse
		exp      float64
	}{
		{&FuturesContractResponse{BaseCoin: currency.BTC, QuoteCoin: currency.USDT, SettleCoin: currency.USDT, ContractSize: 0.0001}, 50},
		{&FuturesContractResponse{BaseCoin: currency.BTC, QuoteCoin: currency.USDC, SettleCoin: currency.USDC, ContractSize: 0.0001}, 50},
		{&FuturesContractResponse{BaseCoin: currency.BTC, QuoteCoin: currency.USD, SettleCoin: currency.BTC, ContractSize: 100}, 500},
	} {
		t.Run(tc.contract.SettleCoin.String()+" margined", func(t *testing.T) {
			t.Parallel()
			assert.InDeltaf(t, tc.exp, futuresQuoteCost(tc.contract, 5, 100000), 1e-9, "five %s margined contracts at 100000 should cost %v %s", tc.contract.SettleCoin, tc.exp, tc.contract.QuoteCoin)
		})
	}
}

func TestFuturesContractsFor(t *testing.T) {
	t.Parallel()
	linear := &FuturesTickerResponse{Symbol: "BTC_USDT"}
	inverse := &FuturesTickerResponse{Symbol: "BTC_USD"}
	// MEXC lists a TON_USDT ticker which its catalogue leaves out
	unlisted := &FuturesTickerResponse{Symbol: "TON_USDT"}
	// Sizes read before differ from the venue's, so a contract taken from what was read before can be told from one read
	// again
	readBefore := map[string]float64{"BTC_USDT": 1, "BTC_USD": 2}
	read := map[string]float64{"BTC_USDT": 0.0001, "BTC_USD": 100}
	inverseOnly := `[{"symbol":"BTC_USD","baseCoin":"BTC","quoteCoin":"USD","settleCoin":"BTC","contractSize":100,"state":0,"apiAllowed":true}]`
	for _, tc := range []struct {
		name        string
		known       []string
		askedBefore []*FuturesTickerResponse
		tickers     []*FuturesTickerResponse
		// catalogue is the venue's catalogue when it differs from futuresContractsReply
		catalogue string
		// refusal is the venue's reply to a catalogue read it refuses, with its status
		refusal string
		status  int
		err     error
		// message is the part of the refusal the error should keep
		message string
		reads   int32
		exp     map[string]float64
	}{
		{name: "every contract read before", known: []string{"BTC_USDT", "BTC_USD"}, tickers: []*FuturesTickerResponse{linear, inverse}, exp: readBefore},
		{name: "no contract read before", tickers: []*FuturesTickerResponse{linear, inverse}, reads: 1, exp: read},
		{name: "one contract read before", known: []string{"BTC_USDT"}, tickers: []*FuturesTickerResponse{linear, inverse}, reads: 1, exp: read},
		{name: "a contract read with another asked for before", askedBefore: []*FuturesTickerResponse{linear}, tickers: []*FuturesTickerResponse{inverse}, reads: 1, exp: map[string]float64{"BTC_USD": 100}},
		{name: "a contract read before which the catalogue now leaves out", known: []string{"BTC_USDT"}, tickers: []*FuturesTickerResponse{linear, inverse}, catalogue: inverseOnly, reads: 1, exp: map[string]float64{"BTC_USDT": 1, "BTC_USD": 100}},
		{name: "a contract the catalogue leaves out", known: []string{"BTC_USDT", "BTC_USD"}, tickers: []*FuturesTickerResponse{linear, unlisted}, reads: 1, exp: map[string]float64{"BTC_USDT": 0.0001}},
		{name: "a null ticker beside a contract read before", known: []string{"BTC_USDT"}, tickers: []*FuturesTickerResponse{nil, linear}, exp: map[string]float64{"BTC_USDT": 1}},
		{name: "no tickers", exp: map[string]float64{}},
		{name: "the catalogue read refused", known: []string{"BTC_USDT"}, tickers: []*FuturesTickerResponse{linear, inverse}, refusal: "refused", status: http.StatusTeapot, err: request.ErrBadStatus, message: "418", reads: 1},
		{name: "the catalogue read refused in the venue's reply", known: []string{"BTC_USDT"}, tickers: []*FuturesTickerResponse{linear, inverse}, refusal: `{"success":false,"code":510,"message":"Requests are too frequent, please try again later"}`, status: http.StatusOK, err: errFuturesRequestFailed, message: "Requests are too frequent, please try again later", reads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			route := futuresContractsRoute
			if tc.catalogue != "" {
				route.data = tc.catalogue
			}
			venue := futuresHandler(t, route)
			if tc.refusal != "" {
				venue = func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.refusal))
				}
			}
			handler, reads := countCatalogueReads(t, venue)
			ex := newPrivateTestExchange(t, handler)
			for _, symbol := range tc.known {
				ex.storeFuturesContracts([]*FuturesContractResponse{{Symbol: symbol, ContractSize: readBefore[symbol]}})
			}
			if tc.askedBefore != nil {
				before, err := ex.futuresContractsFor(t.Context(), tc.askedBefore)
				require.NoError(t, err, "futuresContractsFor must not error for the contracts asked for before")
				assert.Equal(t, int32(1), reads.Load(), "the catalogue should be read for the contracts asked for before")
				for _, asked := range tc.askedBefore {
					if c := before[asked.Symbol]; assert.NotNilf(t, c, "the details of %s should be returned when first asked for", asked.Symbol) {
						assert.Equalf(t, read[asked.Symbol], c.ContractSize, "the size of %s should be read from the catalogue", asked.Symbol)
					}
				}
			}
			contracts, err := ex.futuresContractsFor(t.Context(), tc.tickers)
			assert.Equal(t, tc.reads, reads.Load(), "the catalogue should be read only when a contract is not yet known")
			if tc.err != nil {
				assert.ErrorIs(t, err, tc.err, "futuresContractsFor should return the venue's refusal")
				assert.ErrorContains(t, err, tc.message, "the venue's refusal should be kept in the error")
				assert.Nil(t, contracts, "no contracts should be returned with the refusal")
				return
			}
			require.NoError(t, err, "futuresContractsFor must not error")
			sizes := make(map[string]float64, len(contracts))
			for symbol, c := range contracts {
				if assert.NotNilf(t, c, "the details returned for %s should not be nil", symbol) {
					sizes[symbol] = c.ContractSize
				}
			}
			assert.Equal(t, tc.exp, sizes, "the details of each contract behind the tickers should be returned")
		})
	}
	t.Run("the call cancelled while the catalogue is read", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		details := futuresHandler(t, futuresContractsRoute)
		ex := newPrivateTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			cancel()
			select {
			case <-r.Context().Done():
			case <-time.After(time.Second):
				details(w, r)
			}
		})
		contracts, err := ex.futuresContractsFor(ctx, []*FuturesTickerResponse{linear, inverse})
		assert.ErrorIs(t, err, context.Canceled, "futuresContractsFor should return the cancellation")
		assert.Nil(t, contracts, "no contracts should be returned once cancelled")
	})
	t.Run("contracts read from the venue", func(t *testing.T) {
		t.Parallel()
		ex := newIsolatedTestExchange(t)
		contracts, err := ex.futuresContractsFor(t.Context(), []*FuturesTickerResponse{linear, inverse})
		require.NoError(t, err, "futuresContractsFor must not error")
		assert.Len(t, contracts, len(read), "only the contracts behind the tickers should be returned")
		for symbol, size := range read {
			c, ok := contracts[symbol]
			require.Truef(t, ok && c != nil, "the details of %s must be returned", symbol)
			if mockTests {
				assert.Equalf(t, size, c.ContractSize, "the recorded size of %s should be returned", symbol)
				continue
			}
			assert.Positivef(t, c.ContractSize, "the size of %s should be positive", symbol)
		}
	})
}

func TestFuturesOrderDetail(t *testing.T) {
	t.Parallel()
	t.Run("inverse cost", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		o := futuresFilledOrder()
		o.Symbol = "BTC_USD"
		o.Price, o.Volume, o.DealVolume, o.DealAveragePrice, o.State = 51000, 10, 4, 50000, FuturesOrderStateUnfilled
		o.FeeCurrency = currency.BTC
		detail, err := ex.futuresOrderDetail(t.Context(), o, currency.EMPTYPAIR)
		require.NoError(t, err, "futuresOrderDetail must not error")
		// Four of ten contracts of 100 USD each cost 400 USD, whatever the price they filled at
		exp := futuresFilledOrderDetail(ex.Name)
		exp.Pair = futuresInversePair
		exp.Price, exp.Amount, exp.ContractAmount, exp.ExecutedAmount, exp.RemainingAmount = 51000, 10, 10, 4, 6
		exp.AverageExecutedPrice, exp.Cost, exp.CostAsset = 50000, 400, currency.USD
		exp.Status, exp.FeeAsset = order.PartiallyFilled, currency.BTC
		assert.Equal(t, exp, &detail, "a partly filled inverse order should cost its filled contracts' value in its quote currency")
	})

	t.Run("unlisted symbol", func(t *testing.T) {
		t.Parallel()
		unformatted := new(Exchange)
		unformatted.CurrencyPairs.UseGlobalFormat = true
		o := futuresFilledOrder()
		o.DealVolume = 0
		_, err := unformatted.futuresOrderDetail(t.Context(), o, currency.EMPTYPAIR)
		require.ErrorIs(t, err, currency.ErrPairFormatIsNil, "futuresOrderDetail must return why a symbol has no pair without a fallback pair")

		ex := newFuturesWebsocketTestExchange(t)
		o.Symbol = "UNLISTED"
		_, err = ex.futuresOrderDetail(t.Context(), o, currency.EMPTYPAIR)
		require.ErrorContains(t, err, "delimiter not found", "futuresOrderDetail must return why a symbol which names no pair has none")
		detail, err := ex.futuresOrderDetail(t.Context(), o, futuresTradablePair)
		require.NoError(t, err, "futuresOrderDetail must not error with a fallback pair")
		assert.Equal(t, futuresTradablePair, detail.Pair, "a symbol which names no pair should take the fallback pair")

		ex = testExchangeFor(t, futuresHandler(t, futuresContractsRoute), liveUnavailable)
		o = futuresFilledOrder()
		o.Symbol = "ETH_USDT"
		detail, err = ex.futuresOrderDetail(t.Context(), o, currency.EMPTYPAIR)
		require.NoError(t, err, "futuresOrderDetail must not error for a contract the venue no longer lists")
		exp := futuresFilledOrderDetail(ex.Name)
		exp.Pair = currency.NewPairWithDelimiter("ETH", "USDT", currency.UnderscoreDelimiter)
		exp.Cost, exp.CostAsset = 0, currency.EMPTYCODE
		assert.Equal(t, exp, &detail, "an order on a contract the venue no longer lists should be reported without its cost")
	})
}

//nolint:tparallel // the cases share ex and its handler, in order
func TestFuturesCurrentLeverage(t *testing.T) {
	t.Parallel()
	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/position/leverage",
		query:  "symbol=BTC_USDT",
		data: `[{"positionType":1,"openType":1,"leverage":2},{"positionType":2,"openType":1,"leverage":3},` +
			`{"positionType":1,"openType":2,"leverage":5},{"positionType":2,"openType":2,"leverage":0}]`,
	}), liveUnavailable)
	// The cases share ex and its handler in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		side, openType uint8
		exp            uint64
		err            error
	}{
		{FuturesSideOpenLong, FuturesOpenTypeIsolated, 2, nil},
		{FuturesSideOpenShort, FuturesOpenTypeIsolated, 3, nil},
		{FuturesSideOpenLong, FuturesOpenTypeCross, 5, nil},
		{FuturesSideOpenShort, FuturesOpenTypeCross, 0, errInvalidLeverage},
	} {
		t.Run("side "+strconv.Itoa(int(tc.side))+" open type "+strconv.Itoa(int(tc.openType)), func(t *testing.T) {
			leverage, err := ex.futuresCurrentLeverage(t.Context(), futuresTradablePair, tc.side, tc.openType)
			require.ErrorIsf(t, err, tc.err, "futuresCurrentLeverage must return the expected error for side %d and open type %d", tc.side, tc.openType)
			assert.Equalf(t, tc.exp, leverage, "side %d and open type %d should take the leverage of their positions", tc.side, tc.openType)
		})
	}

	ex = testExchangeFor(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"success":false,"code":401,"message":"Not logged in"}`))
	}, liveUnavailable)
	_, err := ex.futuresCurrentLeverage(t.Context(), futuresTradablePair, FuturesSideOpenLong, FuturesOpenTypeIsolated)
	assert.ErrorIs(t, err, errFuturesRequestFailed, "futuresCurrentLeverage should return a refused leverage request")
}

func TestFuturesContractResponseIsInverse(t *testing.T) {
	t.Parallel()
	assert.False(t, (&FuturesContractResponse{BaseCoin: currency.BTC, QuoteCoin: currency.USDT, SettleCoin: currency.USDT}).IsInverse(), "a contract settled in its quote currency should be linear")
	assert.True(t, (&FuturesContractResponse{BaseCoin: currency.BTC, QuoteCoin: currency.USD, SettleCoin: currency.BTC}).IsInverse(), "a contract settled in its base currency should be inverse")
	assert.False(t, (&FuturesContractResponse{BaseCoin: currency.BTC, QuoteCoin: currency.USD}).IsInverse(), "a contract without a settlement currency should not be inverse")
}

//nolint:tparallel // the cases run straight after now is read, as their windows are placed around it
func TestFuturesHistoryWindows(t *testing.T) {
	t.Parallel()
	start := time.UnixMilli(1750000000000)
	assert.Equal(t, []historyWindow{{start: start}}, futuresHistoryWindows(start, time.Time{}), "an open window should be sent as it is")
	assert.Equal(t, []historyWindow{{}}, futuresHistoryWindows(time.Time{}, time.Time{}), "an unset window should be sent as it is")

	end := start.Add(200 * 24 * time.Hour)
	exp := []historyWindow{
		{start: start, end: start.Add(futuresHistoryWindow)},
		{start: start.Add(futuresHistoryWindow), end: start.Add(2 * futuresHistoryWindow)},
		{start: start.Add(2 * futuresHistoryWindow), end: end},
	}
	assert.Equal(t, exp, futuresHistoryWindows(start, end), "a 200 day window should be read in parts of at most 90 days, each following on from the one before")

	now := time.Now()
	day := 24 * time.Hour
	// The windows are placed around now, so the cases run straight after it is read rather than when a parallel slot frees
	for _, tc := range []struct {
		name       string
		start, end time.Time
		parts      int
	}{
		{name: "a window ending in the future", start: now.Add(-30 * day), end: now.Add(61 * day), parts: 1},
		{name: "a later part starting before now and ending after it", start: now.Add(-100 * day), end: now.Add(100 * day), parts: 2},
		{name: "a later part starting a minute before now", start: now.Add(-futuresHistoryWindow - time.Minute), end: now.Add(10 * day), parts: 2},
		{name: "a later part starting a minute after now", start: now.Add(-futuresHistoryWindow + time.Minute), end: now.Add(10 * day), parts: 1},
		{name: "a window starting after now, for the request to refuse", start: now.Add(day), end: now.Add(2 * day), parts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exp := make([]historyWindow, tc.parts)
			for i := range exp {
				from := tc.start.Add(time.Duration(i) * futuresHistoryWindow)
				to := from.Add(futuresHistoryWindow)
				if to.After(tc.end) {
					to = tc.end
				}
				exp[i] = historyWindow{start: from, end: to}
			}
			assert.Equalf(t, exp, futuresHistoryWindows(tc.start, tc.end), "%s should be read in its parts starting before now", tc.name)
		})
	}
}

func TestFuturesOrderSide(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		side       order.Side
		reduceOnly bool
		exp        uint8
	}{
		{order.Buy, false, FuturesSideOpenLong},
		{order.Long, false, FuturesSideOpenLong},
		{order.Buy, true, FuturesSideCloseShort},
		{order.Sell, false, FuturesSideOpenShort},
		{order.Short, false, FuturesSideOpenShort},
		{order.Sell, true, FuturesSideCloseLong},
	} {
		t.Run(tc.side.String()+" reducing "+strconv.FormatBool(tc.reduceOnly), func(t *testing.T) {
			t.Parallel()
			side, err := futuresOrderSide(tc.side, tc.reduceOnly)
			require.NoErrorf(t, err, "futuresOrderSide must not error for %s", tc.side)
			assert.Equalf(t, tc.exp, side, "%s reducing %t should map to side %d", tc.side, tc.reduceOnly, tc.exp)
			back, reduceOnly := orderSideFromFuturesSide(side)
			assert.Equalf(t, tc.side.IsLong(), back.IsLong(), "side %d should map back to the same direction", side)
			assert.Equalf(t, tc.reduceOnly, reduceOnly, "side %d should map back to the same reduction", side)
		})
	}
	_, err := futuresOrderSide(order.AnySide, false)
	assert.ErrorIs(t, err, order.ErrSideIsInvalid)
}

func TestOrderSideFromFuturesSide(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		futuresSide uint8
		side        order.Side
		reduceOnly  bool
	}{
		"open long":    {FuturesSideOpenLong, order.Buy, false},
		"close short":  {FuturesSideCloseShort, order.Buy, true},
		"open short":   {FuturesSideOpenShort, order.Sell, false},
		"close long":   {FuturesSideCloseLong, order.Sell, true},
		"unknown side": {9, order.UnknownSide, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			side, reduceOnly := orderSideFromFuturesSide(tc.futuresSide)
			assert.Equalf(t, tc.side, side, "side %d should map to %s", tc.futuresSide, tc.side)
			assert.Equalf(t, tc.reduceOnly, reduceOnly, "side %d should map to reducing %t", tc.futuresSide, tc.reduceOnly)
		})
	}
}

func TestFuturesSideType(t *testing.T) {
	t.Parallel()
	for side, exp := range map[uint8]string{
		FuturesSideOpenLong:   FuturesSideTypeBuy,
		FuturesSideCloseShort: FuturesSideTypeBuy,
		FuturesSideOpenShort:  FuturesSideTypeSell,
		FuturesSideCloseLong:  FuturesSideTypeSell,
		0:                     "",
		5:                     "",
	} {
		t.Run("side "+strconv.Itoa(int(side)), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, futuresSideType(side), "side %d should have side type %q", side, exp)
		})
	}
}

func TestFuturesPositionSide(t *testing.T) {
	t.Parallel()
	assert.Equal(t, order.Long, futuresPositionSide(FuturesPositionTypeLong), "a long position should be long")
	assert.Equal(t, order.Short, futuresPositionSide(FuturesPositionTypeShort), "a short position should be short")
	assert.Equal(t, order.UnknownSide, futuresPositionSide(0), "an unknown position type should not be guessed")
}

func TestFuturesTradeSide(t *testing.T) {
	t.Parallel()
	assert.Equal(t, order.Buy, futuresTradeSide(1), "a taker buy should be a buy")
	assert.Equal(t, order.Sell, futuresTradeSide(2), "a taker sell should be a sell")
	assert.Equal(t, order.UnknownSide, futuresTradeSide(0), "an unknown side should not be guessed")
}

func TestFuturesPositionTypes(t *testing.T) {
	t.Parallel()
	for side, exp := range map[order.Side][]uint8{
		order.UnknownSide: {FuturesPositionTypeLong, FuturesPositionTypeShort},
		order.Buy:         {FuturesPositionTypeLong},
		order.Long:        {FuturesPositionTypeLong},
		order.Sell:        {FuturesPositionTypeShort},
		order.Short:       {FuturesPositionTypeShort},
	} {
		t.Run(side.String(), func(t *testing.T) {
			t.Parallel()
			positionTypes, err := futuresPositionTypes(side)
			require.NoErrorf(t, err, "futuresPositionTypes must not error for %s", side)
			assert.Equalf(t, exp, positionTypes, "%s should name its position types", side)
		})
	}
	_, err := futuresPositionTypes(order.ClosePosition)
	assert.ErrorIs(t, err, order.ErrSideIsInvalid)
}

func TestFuturesOrderTypeFromOrderTypeAndTimeInForce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		oType order.Type
		tif   order.TimeInForce
		exp   uint8
	}{
		{order.Limit, order.UnknownTIF, FuturesOrderTypeLimit},
		{order.Limit, order.GoodTillCancel, FuturesOrderTypeLimit},
		{order.Limit, order.PostOnly, FuturesOrderTypePostOnly},
		{order.Limit, order.GoodTillCancel | order.PostOnly, FuturesOrderTypePostOnly},
		{order.Limit, order.ImmediateOrCancel, FuturesOrderTypeImmediateOrCancel},
		{order.Limit, order.FillOrKill, FuturesOrderTypeFillOrKill},
		{order.Market, order.UnknownTIF, FuturesOrderTypeMarket},
		{order.Market, order.ImmediateOrCancel, FuturesOrderTypeMarket},
	} {
		t.Run(tc.oType.String()+" "+cmp.Or(tc.tif.String(), "empty"), func(t *testing.T) {
			t.Parallel()
			oType, err := futuresOrderTypeFromOrderTypeAndTimeInForce(tc.oType, tc.tif)
			require.NoErrorf(t, err, "futuresOrderTypeFromOrderTypeAndTimeInForce must not error for %s %s", tc.oType, tc.tif)
			assert.Equalf(t, tc.exp, oType, "%s %s should map to type %d", tc.oType, tc.tif, tc.exp)
		})
	}
	_, err := futuresOrderTypeFromOrderTypeAndTimeInForce(order.Limit, order.GoodTillTime)
	assert.ErrorIs(t, err, order.ErrUnsupportedTimeInForce)
	_, err = futuresOrderTypeFromOrderTypeAndTimeInForce(order.Market, order.FillOrKill)
	assert.ErrorIs(t, err, order.ErrUnsupportedTimeInForce)
	_, err = futuresOrderTypeFromOrderTypeAndTimeInForce(order.Stop, order.UnknownTIF)
	assert.ErrorIs(t, err, order.ErrUnsupportedOrderType)
}

func TestOrderTypeFromFuturesOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		orderType, category uint8
		oType               order.Type
		tif                 order.TimeInForce
	}{
		{FuturesOrderTypeLimit, FuturesOrderCategoryLimit, order.Limit, order.GoodTillCancel},
		{FuturesOrderTypePostOnly, FuturesOrderCategoryLimit, order.Limit, order.PostOnly},
		{FuturesOrderTypeImmediateOrCancel, FuturesOrderCategoryLimit, order.Limit, order.ImmediateOrCancel},
		{FuturesOrderTypeFillOrKill, FuturesOrderCategoryLimit, order.Limit, order.FillOrKill},
		{FuturesOrderTypeMarket, FuturesOrderCategoryLimit, order.Market, order.UnknownTIF},
		{FuturesOrderTypeMarketToLimit, FuturesOrderCategoryLimit, order.Market, order.UnknownTIF},
		{FuturesOrderTypeLimit, FuturesOrderCategoryLiquidationCustody, order.Liquidation, order.UnknownTIF},
		{FuturesOrderTypeMarket, FuturesOrderCategoryCustodyClose, order.Liquidation, order.UnknownTIF},
		{FuturesOrderTypeLimit, FuturesOrderCategoryLiquidationReduction, order.Liquidation, order.UnknownTIF},
		{FuturesOrderTypeLimit, FuturesOrderCategoryAutoDeleverage, order.Limit, order.GoodTillCancel},
		{9, FuturesOrderCategoryLimit, order.UnknownType, order.UnknownTIF},
	} {
		t.Run("type "+strconv.Itoa(int(tc.orderType))+" category "+strconv.Itoa(int(tc.category)), func(t *testing.T) {
			t.Parallel()
			oType, tif := orderTypeFromFuturesOrder(tc.orderType, tc.category)
			assert.Equalf(t, tc.oType, oType, "type %d in category %d should map to %s", tc.orderType, tc.category, tc.oType)
			assert.Equalf(t, tc.tif, tif, "type %d in category %d should map to %s", tc.orderType, tc.category, tc.tif)
		})
	}
}

func TestOrderStatusFromFuturesState(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state  uint8
		filled float64
		exp    order.Status
	}{
		{FuturesOrderStatePending, 0, order.New},
		{FuturesOrderStateUnfilled, 0, order.New},
		{FuturesOrderStateUnfilled, 1, order.PartiallyFilled},
		{FuturesOrderStateFilled, 5, order.Filled},
		{FuturesOrderStateCancelled, 0, order.Cancelled},
		{FuturesOrderStateCancelled, 1, order.PartiallyCancelled},
		{FuturesOrderStateInvalid, 0, order.Rejected},
		{9, 0, order.UnknownStatus},
	} {
		t.Run("state "+strconv.Itoa(int(tc.state))+" filled "+strconv.FormatFloat(tc.filled, 'f', -1, 64), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, orderStatusFromFuturesState(tc.state, tc.filled), "state %d with %v filled should map to %s", tc.state, tc.filled, tc.exp)
		})
	}
}

func TestFuturesOpenTypeFromMarginType(t *testing.T) {
	t.Parallel()
	for m, exp := range map[margin.Type]uint8{margin.Unset: FuturesOpenTypeIsolated, margin.Isolated: FuturesOpenTypeIsolated, margin.Multi: FuturesOpenTypeCross} {
		t.Run(cmp.Or(m.String(), "empty"), func(t *testing.T) {
			t.Parallel()
			openType, err := futuresOpenTypeFromMarginType(m)
			require.NoErrorf(t, err, "futuresOpenTypeFromMarginType must not error for %s", m)
			assert.Equalf(t, exp, openType, "%s should map to open type %d", m, exp)
		})
	}
	_, err := futuresOpenTypeFromMarginType(margin.SpotIsolated)
	assert.ErrorIs(t, err, margin.ErrMarginTypeUnsupported)
}

func TestFuturesMarginType(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		openType uint8
		exp      margin.Type
	}{
		"isolated":          {FuturesOpenTypeIsolated, margin.Isolated},
		"cross":             {FuturesOpenTypeCross, margin.Multi},
		"unknown open type": {0, margin.Unset},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, futuresMarginType(tc.openType), "open type %d should map to margin type %q", tc.openType, tc.exp)
		})
	}
}

func TestFuturesBalance(t *testing.T) {
	t.Parallel()
	// Frozen funds and position margin are held, and the total is what is free and held
	assert.Equal(t, accounts.Balance{Total: 13.5, Hold: 3.5, Free: 10}, futuresBalance(10, 2, 1.5), "futuresBalance should count margin as held")
}

func TestFuturesMarginChange(t *testing.T) {
	t.Parallel()
	documented := 27.444375
	ulpsAbove := func(x float64, n int) float64 {
		for range n {
			x = math.Nextafter(x, math.Inf(1))
		}
		return x
	}
	for _, tc := range []struct {
		newMargin, currentMargin, exp float64
	}{
		{30, documented, 2.555625},
		{25, documented, -2.444375},
		{documented + 0.1, documented, 0.1},
		{documented + 64, documented, 64},
		{0.004, 0.003125, 0.000875},
		{100.1, 0.2, 99.9},
		{0.2, 100.1, -99.9},
		{1000000.3, 0.1, 1000000.2},
		{10000000.00390625, 10000000, 0.00390625},
		{30, 27.5, 2.5},
		{documented, documented, 0},
		{ulpsAbove(documented, 1), documented, 0},
		{ulpsAbove(documented, 2), documented, 0},
		{ulpsAbove(documented, 3), documented, 1e-14},
	} {
		t.Run(strconv.FormatFloat(tc.currentMargin, 'f', -1, 64)+" to "+strconv.FormatFloat(tc.newMargin, 'f', -1, 64), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, futuresMarginChange(tc.newMargin, tc.currentMargin), "moving a margin of %v to %v should change it by %v", tc.currentMargin, tc.newMargin, tc.exp)
		})
	}
	assert.True(t, math.IsNaN(futuresMarginChange(math.NaN(), documented)), "a new margin which is not a number should give no change amount")
}

func TestSelectFuturesPosition(t *testing.T) {
	t.Parallel()
	crossLong := &FuturesPositionResponse{PositionID: "1", Symbol: "BTC_USDT", PositionType: FuturesPositionTypeLong, OpenType: FuturesOpenTypeCross}
	isolatedLong := &FuturesPositionResponse{PositionID: "2", Symbol: "BTC_USDT", PositionType: FuturesPositionTypeLong, OpenType: FuturesOpenTypeIsolated}
	short := &FuturesPositionResponse{PositionID: "3", Symbol: "BTC_USDT", PositionType: FuturesPositionTypeShort, OpenType: FuturesOpenTypeCross}
	closed := &FuturesPositionResponse{PositionID: "4", Symbol: "BTC_USDT", PositionType: FuturesPositionTypeShort, State: FuturesPositionStateClosed}
	other := &FuturesPositionResponse{PositionID: "5", Symbol: "ETH_USDT", PositionType: FuturesPositionTypeShort}

	pos, err := selectFuturesPosition([]*FuturesPositionResponse{crossLong, isolatedLong, closed, other, nil}, "BTC_USDT", order.UnknownSide)
	require.NoError(t, err, "selectFuturesPosition must not error with one side open")
	assert.Equal(t, isolatedLong, pos, "the isolated position should be preferred")

	_, err = selectFuturesPosition([]*FuturesPositionResponse{crossLong, short}, "BTC_USDT", order.UnknownSide)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "both sides open must need a direction")
	pos, err = selectFuturesPosition([]*FuturesPositionResponse{crossLong, short}, "BTC_USDT", order.Short)
	require.NoError(t, err, "selectFuturesPosition must not error with a direction")
	assert.Equal(t, short, pos, "the side named should be selected")

	_, err = selectFuturesPosition([]*FuturesPositionResponse{closed, other}, "BTC_USDT", order.UnknownSide)
	assert.ErrorIs(t, err, futures.ErrNoPositionsFound)
}

func TestRecordFuturesCancelOutcomes(t *testing.T) {
	t.Parallel()
	// The last order is requested with leading zeros, which the venue's echo of its ID drops
	requested := []order.Cancel{{OrderID: "101716841474621953"}, {OrderID: "108885377779302912"}, {OrderID: "108886241042563584"}, {OrderID: "0108886241042563585"}}
	requestIDs := []uint64{101716841474621953, 108885377779302912, 108886241042563584, 108886241042563585}
	resp := &order.CancelBatchResponse{Status: make(map[string]string)}
	err := recordFuturesCancelOutcomes(resp, requested, requestIDs, []*FuturesCancelOrderResponse{
		{OrderID: "101716841474621953", ErrorCode: 2040, ErrorMessage: "order not exist"},
		{OrderID: "108886241042563584", ErrorMessage: "success"},
		{OrderID: "108886241042563585", ErrorMessage: "success"},
	}, nil)
	require.ErrorIs(t, err, errCancelOutcomeMissing, "an order without an outcome must be reported")
	assert.Equal(t, map[string]string{
		"101716841474621953":  "order not exist",
		"108885377779302912":  errCancelOutcomeMissing.Error(),
		"108886241042563584":  order.Cancelled.String(),
		"0108886241042563585": order.Cancelled.String(),
	}, resp.Status, "every requested order should carry its outcome under the ID it was requested by")

	resp = &order.CancelBatchResponse{Status: make(map[string]string)}
	err = recordFuturesCancelOutcomes(resp, requested[:1], requestIDs[:1], nil, errFuturesRequestFailed)
	require.ErrorIs(t, err, errFuturesRequestFailed, "a failed request must be returned")
	assert.Equal(t, errFuturesRequestFailed.Error(), resp.Status["101716841474621953"], "a failed request should be reported against its orders")
}

func TestSubmitFuturesOrder(t *testing.T) {
	t.Parallel()
	submit := func(ex *Exchange, s order.Submit) (*order.SubmitResponse, error) {
		s.Exchange, s.AssetType, s.Pair, s.Amount = ex.Name, asset.Futures, futuresTradablePair, 1
		if s.Type == order.Limit {
			s.Price = 100.5
		}
		return ex.submitFuturesOrder(t.Context(), &s)
	}
	const placed = `{"orderId":"739113577038255618","ts":1761888808841}`
	const (
		readMode      = "GET private/position/position_mode"
		readPositions = "GET private/position/open_positions"
		place         = "POST private/order/create"
	)
	// record passes each request to next, and returns the requests it received, as method and path, and the body of the
	// last order placement
	record := func(next http.HandlerFunc) (http.HandlerFunc, func() ([]string, []byte)) {
		var mu sync.Mutex
		var requests []string
		var body []byte
		return func(w http.ResponseWriter, r *http.Request) {
				sent, err := io.ReadAll(r.Body)
				assert.NoError(t, err, "reading the request body should not error")
				r.Body = io.NopCloser(bytes.NewReader(sent))
				mu.Lock()
				requests = append(requests, r.Method+" "+strings.TrimPrefix(r.URL.Path, "/api/v1/"))
				if r.URL.Path == "/api/v1/private/order/create" {
					body = sent
				}
				mu.Unlock()
				next(w, r)
			}, func() ([]string, []byte) {
				mu.Lock()
				defer mu.Unlock()
				return append([]string(nil), requests...), body
			}
	}
	// refuse answers requests to path as the venue refuses one, and passes the rest to next
	refuse := func(path string, next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/"+path {
				next(w, r)
				return
			}
			_, _ = w.Write([]byte(`{"success":false,"code":510,"message":"Requests are too frequent, please try again later"}`))
		}
	}

	// An opening order names its side type, buy to open a long and sell to open a short, and carries the account's
	// position mode, read before it is placed, but is never sent reduce-only
	for _, tc := range []struct {
		name string
		s    order.Submit
		body string
	}{
		{
			name: "cross market long", s: order.Submit{Side: order.Buy, Type: order.Market, MarginType: margin.Multi},
			body: `{"symbol":"BTC_USDT","vol":1,"side":1,"sideType":"buy","type":5,"openType":2,"stpMode":0}`,
		},
		{
			name: "cross market short", s: order.Submit{Side: order.Sell, Type: order.Market, MarginType: margin.Multi},
			body: `{"symbol":"BTC_USDT","vol":1,"side":3,"sideType":"sell","type":5,"openType":2,"stpMode":0}`,
		},
		{
			name: "cross limit long", s: order.Submit{Side: order.Buy, Type: order.Limit, MarginType: margin.Multi},
			body: `{"symbol":"BTC_USDT","price":100.5,"vol":1,"side":1,"sideType":"buy","type":1,"openType":2,"stpMode":0}`,
		},
		{
			name: "cross limit short", s: order.Submit{Side: order.Sell, Type: order.Limit, MarginType: margin.Multi},
			body: `{"symbol":"BTC_USDT","price":100.5,"vol":1,"side":3,"sideType":"sell","type":1,"openType":2,"stpMode":0}`,
		},
		{
			name: "isolated market long", s: order.Submit{Side: order.Buy, Type: order.Market, MarginType: margin.Isolated, Leverage: 5},
			body: `{"symbol":"BTC_USDT","vol":1,"leverage":5,"side":1,"sideType":"buy","type":5,"openType":1,"stpMode":0}`,
		},
		{
			name: "isolated market short", s: order.Submit{Side: order.Sell, Type: order.Market, MarginType: margin.Isolated, Leverage: 5},
			body: `{"symbol":"BTC_USDT","vol":1,"leverage":5,"side":3,"sideType":"sell","type":5,"openType":1,"stpMode":0}`,
		},
	} {
		for _, positionMode := range []string{"1", "2"} {
			t.Run("position mode "+positionMode+" open "+tc.name, func(t *testing.T) {
				t.Parallel()
				body := strings.Replace(tc.body, `"stpMode":0}`, `"positionMode":`+positionMode+`,"stpMode":0}`, 1)
				handler, requests := record(futuresHandler(t,
					futuresRoute{method: http.MethodGet, path: "private/position/position_mode", data: positionMode},
					futuresRoute{method: http.MethodPost, path: "private/order/create", body: body, data: placed},
				))
				ex := testExchangeFor(t, handler, liveUnavailable)
				resp, err := submit(ex, tc.s)
				require.NoError(t, err, "submitFuturesOrder must not error")
				assert.Equal(t, "739113577038255618", resp.OrderID, "submitFuturesOrder should return the placed order's ID")
				sent, _ := requests()
				assert.Equal(t, []string{readMode, place}, sent, "an opening order should read the position mode once, then be placed")
			})
		}
	}

	// A reducing order reads the account's position mode once, then the position it closes. On a hedge account its body
	// is the one listed with positionMode 1; on a one-way account it carries positionMode 2 and reduceOnly
	position := func(id, positionType, openType string) string {
		return strings.NewReplacer(`"positionId":1109973831`, `"positionId":`+id, `"positionType":1`, `"positionType":`+positionType, `"openType":1`, `"openType":`+openType).Replace(futuresOpenPositionReply)
	}
	isolatedLong, crossLong := position("1109973831", "1", "1"), position("1109973832", "1", "2")
	isolatedShort, crossShort := position("1109973833", "2", "1"), position("1109973834", "2", "2")
	for _, tc := range []struct {
		name      string
		side      order.Side
		orderType order.Type
		positions string
		body      string
	}{
		{
			name: "market close of no short", side: order.Buy, orderType: order.Market, positions: "[]",
			body: `{"symbol":"BTC_USDT","vol":1,"side":2,"sideType":"buy","type":5,"openType":1,"stpMode":0}`,
		},
		{
			name: "market close of an isolated short", side: order.Buy, orderType: order.Market, positions: "[" + isolatedShort + "]",
			body: `{"symbol":"BTC_USDT","vol":1,"side":2,"sideType":"buy","type":5,"openType":1,"positionId":1109973833,"stpMode":0}`,
		},
		{
			name: "market close of a cross short", side: order.Buy, orderType: order.Market, positions: "[" + crossShort + "]",
			body: `{"symbol":"BTC_USDT","vol":1,"side":2,"sideType":"buy","type":5,"openType":2,"positionId":1109973834,"stpMode":0}`,
		},
		{
			name: "limit close of no short", side: order.Buy, orderType: order.Limit, positions: "[]",
			body: `{"symbol":"BTC_USDT","price":100.5,"vol":1,"side":2,"sideType":"buy","type":1,"openType":1,"stpMode":0}`,
		},
		{
			name: "limit close of an isolated short", side: order.Buy, orderType: order.Limit, positions: "[" + isolatedShort + "]",
			body: `{"symbol":"BTC_USDT","price":100.5,"vol":1,"side":2,"sideType":"buy","type":1,"openType":1,"positionId":1109973833,"stpMode":0}`,
		},
		{
			name: "limit close of a cross short", side: order.Buy, orderType: order.Limit, positions: "[" + crossShort + "]",
			body: `{"symbol":"BTC_USDT","price":100.5,"vol":1,"side":2,"sideType":"buy","type":1,"openType":2,"positionId":1109973834,"stpMode":0}`,
		},
		{
			name: "market close of no long", side: order.Sell, orderType: order.Market, positions: "[]",
			body: `{"symbol":"BTC_USDT","vol":1,"side":4,"sideType":"sell","type":5,"openType":1,"stpMode":0}`,
		},
		{
			name: "market close of an isolated long", side: order.Sell, orderType: order.Market, positions: "[" + isolatedLong + "]",
			body: `{"symbol":"BTC_USDT","vol":1,"side":4,"sideType":"sell","type":5,"openType":1,"positionId":1109973831,"stpMode":0}`,
		},
		{
			name: "market close of a cross long", side: order.Sell, orderType: order.Market, positions: "[" + crossLong + "]",
			body: `{"symbol":"BTC_USDT","vol":1,"side":4,"sideType":"sell","type":5,"openType":2,"positionId":1109973832,"stpMode":0}`,
		},
		{
			name: "limit close of no long", side: order.Sell, orderType: order.Limit, positions: "[]",
			body: `{"symbol":"BTC_USDT","price":100.5,"vol":1,"side":4,"sideType":"sell","type":1,"openType":1,"stpMode":0}`,
		},
		{
			name: "limit close of an isolated long", side: order.Sell, orderType: order.Limit, positions: "[" + isolatedLong + "]",
			body: `{"symbol":"BTC_USDT","price":100.5,"vol":1,"side":4,"sideType":"sell","type":1,"openType":1,"positionId":1109973831,"stpMode":0}`,
		},
		{
			name: "limit close of a cross long", side: order.Sell, orderType: order.Limit, positions: "[" + crossLong + "]",
			body: `{"symbol":"BTC_USDT","price":100.5,"vol":1,"side":4,"sideType":"sell","type":1,"openType":2,"positionId":1109973832,"stpMode":0}`,
		},
	} {
		for positionMode, body := range map[string]string{
			"1": strings.Replace(tc.body, `"stpMode":0}`, `"positionMode":1,"stpMode":0}`, 1),
			"2": strings.Replace(tc.body, `"stpMode":0}`, `"positionMode":2,"reduceOnly":true,"stpMode":0}`, 1),
		} {
			t.Run("position mode "+positionMode+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				handler, requests := record(futuresHandler(t,
					futuresRoute{method: http.MethodGet, path: "private/position/position_mode", data: positionMode},
					futuresRoute{method: http.MethodGet, path: "private/position/open_positions", query: "symbol=BTC_USDT", data: tc.positions},
					futuresRoute{method: http.MethodPost, path: "private/order/create", body: body, data: placed},
				))
				ex := testExchangeFor(t, handler, liveUnavailable)
				resp, err := submit(ex, order.Submit{Side: tc.side, Type: tc.orderType, ReduceOnly: true})
				require.NoError(t, err, "submitFuturesOrder must not error")
				assert.Equal(t, "739113577038255618", resp.OrderID, "submitFuturesOrder should return the placed order's ID")
				sent, _ := requests()
				assert.Equal(t, []string{readMode, readPositions, place}, sent, "a reducing order should read the position mode once, then its position, before it is placed")
			})
		}
	}

	// Whatever else a reducing order names, both position modes send it with its own type, side, price and closing
	// position, the hedge body adding positionMode 1 and the one-way body positionMode 2 and reduceOnly, and both fail
	// it alike. One exchange serves
	// each subtest's submissions in turn, as one for each would double the package's race run
	for _, side := range []order.Side{order.Buy, order.Sell} {
		isolatedID, crossID, wantSide, wantSideType := "1109973831", "1109973832", "4", "sell"
		closing, other := isolatedLong, crossLong
		if side == order.Buy {
			isolatedID, crossID, wantSide, wantSideType = "1109973833", "1109973834", "2", "buy"
			closing, other = isolatedShort, crossShort
		}
		for _, kind := range []struct {
			name        string
			orderType   order.Type
			timeInForce order.TimeInForce
			wantType    string
		}{
			{"market", order.Market, order.UnknownTIF, "5"},
			{"limit", order.Limit, order.UnknownTIF, "1"},
			{"post-only", order.Limit, order.PostOnly, "2"},
			{"immediate-or-cancel", order.Limit, order.ImmediateOrCancel, "3"},
			{"fill-or-kill", order.Limit, order.FillOrKill, "4"},
		} {
			for marginName, marginType := range map[string]margin.Type{"unnamed margin": margin.Unset, "isolated": margin.Isolated, "cross": margin.Multi} {
				t.Run("position modes agree "+side.String()+" "+kind.name+" "+marginName, func(t *testing.T) {
					t.Parallel()
					var serving atomic.Pointer[http.HandlerFunc]
					ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) { (*serving.Load())(w, r) }, liveUnavailable)
					// The cases share ex in order, so each also checks that a submission keeps nothing from the last
					for _, venue := range []struct {
						name      string
						positions string
						held      string
						refuse    string
					}{
						{name: "no position", positions: "[]"},
						{name: "isolated position", positions: "[" + closing + "]", held: "isolated"},
						{name: "cross position", positions: "[" + other + "]", held: "cross"},
						{name: "positions refused", refuse: "private/position/open_positions"},
						{name: "placement refused", positions: "[]", refuse: "private/order/create"},
					} {
						t.Run(venue.name, func(t *testing.T) {
							send := func(positionMode string) ([]string, []byte, error) {
								handler := futuresHandler(t,
									futuresRoute{method: http.MethodGet, path: "private/position/position_mode", data: positionMode},
									futuresRoute{method: http.MethodGet, path: "private/position/open_positions", query: "symbol=BTC_USDT", data: venue.positions},
									futuresRoute{method: http.MethodPost, path: "private/order/create", data: placed},
								)
								if venue.refuse != "" {
									handler = refuse(venue.refuse, handler)
								}
								handler, requests := record(handler)
								serving.Store(&handler)
								_, err := submit(ex, order.Submit{Side: side, Type: kind.orderType, TimeInForce: kind.timeInForce, MarginType: marginType, ReduceOnly: true})
								sent, body := requests()
								return sent, body, err
							}
							hedgeRequests, hedgeBody, hedgeErr := send("1")
							oneWayRequests, oneWayBody, oneWayErr := send("2")
							wantRequests := []string{readMode, readPositions, place}
							if venue.refuse != "" {
								require.ErrorIsf(t, hedgeErr, errFuturesRequestFailed, "with %s, the refusal must be returned in hedge mode", venue.name)
								require.ErrorIsf(t, oneWayErr, errFuturesRequestFailed, "with %s, the refusal must be returned in one-way mode", venue.name)
								assert.Equalf(t, hedgeErr.Error(), oneWayErr.Error(), "with %s, both position modes should return the same error", venue.name)
								if venue.refuse == "private/position/open_positions" {
									wantRequests = wantRequests[:2]
								}
							} else {
								require.NoErrorf(t, hedgeErr, "with %s, submitFuturesOrder must not error in hedge mode", venue.name)
								require.NoErrorf(t, oneWayErr, "with %s, submitFuturesOrder must not error in one-way mode", venue.name)
							}
							assert.Equalf(t, wantRequests, hedgeRequests, "with %s, a hedge mode reducing order should read the mode, then its position, before it is placed", venue.name)
							assert.Equalf(t, wantRequests, oneWayRequests, "with %s, a one-way mode reducing order should read the mode, then its position, before it is placed", venue.name)
							if venue.refuse == "private/position/open_positions" {
								return
							}
							// A position of the margin type named, or of either when none is, is named and lends its margin type
							openType := map[margin.Type]string{margin.Unset: "1", margin.Isolated: "1", margin.Multi: "2"}[marginType]
							positionID := ""
							switch {
							case venue.held == "isolated" && marginType != margin.Multi:
								openType, positionID = "1", isolatedID
							case venue.held == "cross" && marginType != margin.Isolated:
								openType, positionID = "2", crossID
							}
							exp := map[string]any{
								"symbol":   "BTC_USDT",
								"vol":      exactNumber("1"),
								"side":     exactNumber(wantSide),
								"sideType": wantSideType,
								"type":     exactNumber(kind.wantType),
								"openType": exactNumber(openType),
								"stpMode":  exactNumber("0"),
							}
							if kind.orderType == order.Limit {
								exp["price"] = exactNumber("201/2")
							}
							if positionID != "" {
								exp["positionId"] = exactNumber(positionID)
							}
							exp["positionMode"] = exactNumber("1")
							hedge, err := exactJSON(hedgeBody)
							require.NoErrorf(t, err, "with %s, the hedge mode body must be JSON", venue.name)
							assert.Equalf(t, exp, hedge, "with %s, the hedge mode body should add positionMode 1", venue.name)
							exp["positionMode"], exp["reduceOnly"] = exactNumber("2"), true
							oneWay, err := exactJSON(oneWayBody)
							require.NoErrorf(t, err, "with %s, the one-way mode body must be JSON", venue.name)
							assert.Equalf(t, exp, oneWay, "with %s, the one-way mode body should add positionMode 2 and reduceOnly", venue.name)
						})
					}
				})
			}
		}
	}

	// An order, opening or reducing, makes no other request where the position mode can't be read or is neither hedge
	// nor one-way
	for positionMode, exp := range map[string]error{
		"refused": errFuturesRequestFailed,
		"0":       errInvalidPositionMode,
		"3":       errInvalidPositionMode,
		"4":       errInvalidPositionMode,
		"255":     errInvalidPositionMode,
		"null":    errInvalidPositionMode,
	} {
		t.Run("position mode "+positionMode, func(t *testing.T) {
			t.Parallel()
			handler := futuresHandler(t, futuresRoute{method: http.MethodGet, path: "private/position/position_mode", data: positionMode})
			if positionMode == "refused" {
				handler = refuse("private/position/position_mode", futuresHandler(t))
			}
			var serving atomic.Pointer[http.HandlerFunc]
			ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) { (*serving.Load())(w, r) }, liveUnavailable)
			// The cases share ex and handler in order, so each also checks that a submission keeps nothing from the last
			for _, side := range []order.Side{order.Buy, order.Sell} {
				t.Run(side.String(), func(t *testing.T) {
					for _, orderType := range []order.Type{order.Market, order.Limit} {
						t.Run(orderType.String(), func(t *testing.T) {
							for marginName, marginType := range map[string]margin.Type{"unnamed margin": margin.Unset, "isolated": margin.Isolated, "cross": margin.Multi} {
								for _, reduceOnly := range []bool{false, true} {
									t.Run(marginName+" reduce-only "+strconv.FormatBool(reduceOnly), func(t *testing.T) {
										recorded, requests := record(handler)
										serving.Store(&recorded)
										_, err := submit(ex, order.Submit{Side: side, Type: orderType, MarginType: marginType, ReduceOnly: reduceOnly})
										assert.ErrorIsf(t, err, exp, "a %s %s order with %s, reduce-only %t, should be stopped by the position mode", side, orderType, marginName, reduceOnly)
										sent, _ := requests()
										assert.Equalf(t, []string{readMode}, sent, "a %s %s order with %s, reduce-only %t, should make no request after the position mode stops it", side, orderType, marginName, reduceOnly)
									})
								}
							}
						})
					}
				})
			}
		})
	}

	// A reducing order is not sent in either position mode when its matching position has no ID or two positions match
	// it. The venue holds one margin type a side (its error 2027), so the isolated and cross positions are a reply it
	// shouldn't send
	for _, positionMode := range []string{"1", "2"} {
		for _, tc := range []struct {
			name      string
			positions string
			err       error
		}{
			{name: "position without an ID", positions: "[" + position("0", "1", "2") + "]", err: errInvalidFuturesID},
			{name: "isolated and cross positions", positions: "[" + isolatedLong + "," + crossLong + "]", err: errMarginTypeAmbiguous},
		} {
			t.Run("position mode "+positionMode+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				handler, requests := record(futuresHandler(t,
					futuresRoute{method: http.MethodGet, path: "private/position/position_mode", data: positionMode},
					futuresRoute{method: http.MethodGet, path: "private/position/open_positions", query: "symbol=BTC_USDT", data: tc.positions},
				))
				ex := testExchangeFor(t, handler, liveUnavailable)
				_, err := submit(ex, order.Submit{Side: order.Sell, Type: order.Market, ReduceOnly: true})
				assert.ErrorIs(t, err, tc.err, "submitFuturesOrder should return why the closing position stops the order")
				sent, _ := requests()
				assert.Equal(t, []string{readMode, readPositions}, sent, "a reducing order should not be placed when its position can't be named")
			})
		}
	}

	for _, tc := range []struct {
		name    string
		side    order.Side
		handler func(*testing.T) http.HandlerFunc
		err     error
	}{
		{
			name:    "unknown side",
			side:    order.AnySide,
			handler: func(t *testing.T) http.HandlerFunc { t.Helper(); return futuresHandler(t) },
			err:     order.ErrSideIsInvalid,
		},
		{
			name: "order refused",
			side: order.Buy,
			handler: func(t *testing.T) http.HandlerFunc {
				t.Helper()
				return refuse("private/order/create", futuresHandler(t, futuresRoute{method: http.MethodGet, path: "private/position/position_mode", data: "1"}))
			},
			err: errFuturesRequestFailed,
		},
		{
			name: "order without an ID",
			side: order.Buy,
			handler: func(t *testing.T) http.HandlerFunc {
				t.Helper()
				return futuresHandler(t,
					futuresRoute{method: http.MethodGet, path: "private/position/position_mode", data: "1"},
					futuresRoute{method: http.MethodPost, path: "private/order/create", data: `{}`},
				)
			},
			err: common.ErrNoResponse,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, tc.handler(t), liveUnavailable)
			_, err := submit(ex, order.Submit{Side: tc.side, Type: order.Market, MarginType: margin.Multi})
			assert.ErrorIs(t, err, tc.err, "submitFuturesOrder should return why the order was not placed")
		})
	}
}

func TestCancelBatchOrders(t *testing.T) {
	t.Parallel()
	// futuresOrders returns n futures orders with consecutive IDs from 1000 and no pair
	futuresOrders := func(n int) []order.Cancel {
		orders := make([]order.Cancel, n)
		for i := range orders {
			orders[i] = order.Cancel{OrderID: strconv.Itoa(1000 + i), AssetType: asset.Futures}
		}
		return orders
	}

	t.Run("futures live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		// The IDs the mock case sends, 1000 to 1049; MEXC's order IDs are far longer
		orders := make([]order.Cancel, futuresBatchLimit)
		ids := make([]string, len(orders))
		for i := range orders {
			ids[i] = strconv.Itoa(1000 + i)
			orders[i] = order.Cancel{OrderID: ids[i], AssetType: asset.Futures, Pair: futuresTradablePair}
		}
		resp, err := ex.CancelBatchOrders(t.Context(), orders)
		require.NoError(t, answeredOnMerits(err), "CancelBatchOrders must be answered on its merits")
		require.NotNil(t, resp, "a batch sent must return its orders' statuses")
		assert.ElementsMatch(t, ids, slices.Collect(maps.Keys(resp.Status)), "every order sent should have a status")
	})

	t.Run("futures", func(t *testing.T) {
		t.Parallel()
		_, err := e.CancelBatchOrders(t.Context(), nil)
		require.ErrorIs(t, err, order.ErrCancelOrderIsNil)
		_, err = e.CancelBatchOrders(t.Context(), []order.Cancel{{AssetType: asset.Futures, OrderID: "x"}})
		require.ErrorIs(t, err, errInvalidFuturesID)

		// One request carries orders of two contracts and of any type, as it names orders by ID alone. The 50th order is
		// requested as 0001049, which is sent and echoed as 1049, and the reply lists its outcome first, so outcomes are
		// matched by ID
		orders := make([]order.Cancel, 2*futuresBatchLimit)
		ids := make([]string, futuresBatchLimit)
		outcomes := []string{`{"orderId":1049,"errorCode":2041,"errorMsg":"order state cannot be cancelled"}`}
		for i := range orders {
			id := strconv.Itoa(1000 + i)
			orders[i] = order.Cancel{OrderID: id, AssetType: asset.Futures, Pair: futuresTradablePair}
			if i < futuresBatchLimit {
				ids[i] = id
			}
			if i < futuresBatchLimit-1 {
				outcomes = append(outcomes, `{"orderId":`+id+`,"errorCode":0}`)
			}
		}
		orders[1].Pair = futuresInversePair
		orders[2].Type = order.StopLimit
		orders[futuresBatchLimit-1].OrderID = "0001049"
		var requests atomic.Int32
		replay := futuresHandler(t, futuresRoute{
			method: http.MethodPost,
			path:   "private/order/cancel",
			body:   "[" + strings.Join(ids, ",") + "]",
			data:   "[" + strings.Join(outcomes, ",") + "]",
		})
		ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			replay(w, r)
		}, liveUnavailable)
		repeated := slices.Clone(orders[:futuresBatchLimit+1])
		repeated[futuresBatchLimit].OrderID = repeated[futuresBatchLimit-1].OrderID
		// No batch of spot orders can be cancelled, so a long one is refused as unsupported rather than as too long
		spot := slices.Clone(orders[:futuresBatchLimit+1])
		for i := range spot {
			spot[i].AssetType = asset.Spot
		}
		endingInSpot := slices.Clone(orders[:futuresBatchLimit+1])
		endingInSpot[futuresBatchLimit].AssetType = asset.Spot
		for _, tc := range []struct {
			name   string
			orders []order.Cancel
			err    error
			text   string
		}{
			{name: "51 orders", orders: orders[:futuresBatchLimit+1], err: errTooManyOrders, text: "51 orders, at most 50"},
			{name: "100 orders", orders: orders, err: errTooManyOrders, text: "100 orders, at most 50"},
			{name: "51 orders with an ID repeated", orders: repeated, err: errTooManyOrders, text: "51 orders, at most 50"},
			{name: "51 spot orders", orders: spot, err: common.ErrFunctionNotSupported},
			{name: "a spot order after 50 futures orders", orders: endingInSpot, err: common.ErrFunctionNotSupported},
			{
				name:   "a spot order after 51 futures orders",
				orders: append(slices.Clone(orders[:futuresBatchLimit+1]), order.Cancel{OrderID: "1051", AssetType: asset.Spot}),
				err:    common.ErrFunctionNotSupported,
			},
		} {
			// Serial: these rows share ex and its request count, which is checked after them, before the batch is sent
			t.Run(tc.name+" refused", func(t *testing.T) {
				resp, err := ex.CancelBatchOrders(t.Context(), tc.orders)
				require.ErrorIs(t, err, tc.err, "CancelBatchOrders must refuse the list")
				if tc.text != "" {
					assert.EqualError(t, err, errTooManyOrders.Error()+": "+tc.text, "the refusal should give the count and the limit")
				}
				assert.Nil(t, resp, "a refused batch should report no outcomes")
			})
		}
		assert.Zero(t, requests.Load(), "a refused batch should send nothing")

		resp, err := ex.CancelBatchOrders(t.Context(), orders[:futuresBatchLimit])
		require.NoError(t, err, "a refused cancellation must be reported in its status, not as an error")
		assert.EqualValues(t, 1, requests.Load(), "the 50 orders should be sent in one request")
		// A refused order carries the venue's reason, under the ID it was requested by
		exp := &order.CancelBatchResponse{Status: map[string]string{"0001049": "order state cannot be cancelled"}}
		for _, id := range ids[:futuresBatchLimit-1] {
			exp.Status[id] = order.Cancelled.String()
		}
		assert.Equal(t, exp, resp, "every order should carry its outcome")
	})

	t.Run("futures outcomes not cancelled", func(t *testing.T) {
		t.Parallel()
		// Requested out of numeric order, so each outcome must stay with its own order
		orders := []order.Cancel{{OrderID: "1001", AssetType: asset.Futures}, {OrderID: "1000", AssetType: asset.Futures}}
		refused := errFuturesRequestFailed.Error() + ": code 602: Signature verification failed!"
		for name, tc := range map[string]struct {
			reply  string
			err    error
			text   string
			status map[string]string
		}{
			"empty successful reply": {
				reply:  `{"success":true,"code":0,"data":[]}`,
				err:    errCancelOutcomeMissing,
				status: map[string]string{"1000": errCancelOutcomeMissing.Error(), "1001": errCancelOutcomeMissing.Error()},
			},
			"every order refused": {
				reply:  `{"success":true,"code":0,"data":[{"orderId":1000,"errorCode":2040,"errorMsg":"order not exist"},{"orderId":1001,"errorCode":2041,"errorMsg":"order state cannot be cancelled"}]}`,
				status: map[string]string{"1000": "order not exist", "1001": "order state cannot be cancelled"},
			},
			"an order the reply leaves out": {
				reply:  `{"success":true,"code":0,"data":[{"orderId":1001,"errorCode":0}]}`,
				err:    errCancelOutcomeMissing,
				status: map[string]string{"1000": errCancelOutcomeMissing.Error(), "1001": order.Cancelled.String()},
			},
			"a request the venue refuses": {
				reply:  `{"success":false,"code":602,"message":"Signature verification failed!"}`,
				err:    errFuturesRequestFailed,
				text:   "error cancelling orders [1001 1000]: " + refused,
				status: map[string]string{"1000": refused, "1001": refused},
			},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				handler, requests := countRequests(func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, http.MethodPost+" /api/v1/private/order/cancel", r.Method+" "+r.URL.Path, "the batch should go to the order cancel endpoint")
					var sent []uint64
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&sent), "the request should carry a list of order IDs")
					assert.ElementsMatch(t, []uint64{1000, 1001}, sent, "every order should be sent")
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(tc.reply))
				})
				ex := testExchangeFor(t, handler, liveUnavailable)
				resp, err := ex.CancelBatchOrders(t.Context(), orders)
				assert.EqualValues(t, 1, requests.Load(), "the batch should make one request even on failure")
				require.ErrorIs(t, err, tc.err, "CancelBatchOrders must return the expected batch error")
				if tc.text != "" {
					assert.EqualError(t, err, tc.text, "the error should name the orders the request carried")
				}
				require.NotNil(t, resp, "CancelBatchOrders must return a response")
				assert.Equal(t, tc.status, resp.Status, "every order should carry its outcome")
			})
		}
	})

	t.Run("futures single order requested with leading zeros", func(t *testing.T) {
		t.Parallel()
		handler, requests := countRequests(futuresHandler(t, futuresRoute{
			method: http.MethodPost, path: "private/order/cancel", body: "[7]", data: `[{"orderId":7,"errorCode":0}]`,
		}))
		ex := testExchangeFor(t, handler, liveUnavailable)
		resp, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{{AssetType: asset.Futures, OrderID: "0007"}})
		assert.EqualValues(t, 1, requests.Load(), "the order should be sent in one request")
		require.NoError(t, err, "a successful cancellation must return no error")
		require.NotNil(t, resp, "a single cancellation must return a batch response")
		assert.Equal(t, map[string]string{"0007": order.Cancelled.String()}, resp.Status, "the status should use the caller's ID")
	})

	t.Run("futures documented reply with full-length IDs", func(t *testing.T) {
		t.Parallel()
		// MEXC's order IDs exceed the integers a float64 holds exactly; these are its Cancel Orders example's
		ids := []string{"101716841474621953", "108885377779302912", "108886241042563584"}
		handler, requests := countRequests(futuresHandler(t, futuresRoute{
			method: http.MethodPost,
			path:   "private/order/cancel",
			body:   "[" + strings.Join(ids, ",") + "]",
			data: `[{"orderId":101716841474621953,"errorCode":2040,"errorMsg":"order not exist"},` +
				`{"orderId":108885377779302912,"errorCode":2041,"errorMsg":"order state cannot be cancelled"},` +
				`{"orderId":108886241042563584,"errorCode":0,"errorMsg":"success"}]`,
		}))
		ex := testExchangeFor(t, handler, liveUnavailable)
		orders := make([]order.Cancel, len(ids))
		for i, id := range ids {
			orders[i] = order.Cancel{OrderID: id, AssetType: asset.Futures}
		}
		resp, err := ex.CancelBatchOrders(t.Context(), orders)
		assert.EqualValues(t, 1, requests.Load(), "the orders should be sent in one request")
		require.NoError(t, err, "a refused cancellation must be reported in its status, not as an error")
		require.NotNil(t, resp, "CancelBatchOrders must return a response")
		exp := map[string]string{
			"101716841474621953": "order not exist",
			"108885377779302912": "order state cannot be cancelled",
			"108886241042563584": order.Cancelled.String(),
		}
		assert.Equal(t, exp, resp.Status, "every order should carry its outcome")
	})

	t.Run("futures cancelled context", func(t *testing.T) {
		t.Parallel()
		ex, requests := newRefusingTestExchange(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		resp, err := ex.CancelBatchOrders(ctx, []order.Cancel{{AssetType: asset.Futures, OrderID: "7"}})
		assert.Zero(t, requests.Load(), "a cancelled context should send no request")
		require.ErrorIs(t, err, context.Canceled, "the batch must return the context error")
		require.NotNil(t, resp, "the response must report the failed request")
		assert.Contains(t, resp.Status["7"], context.Canceled.Error(), "the order should carry the cancellation")
	})

	t.Run("futures orders refused", func(t *testing.T) {
		t.Parallel()
		for name, tc := range map[string]struct {
			orders []order.Cancel
			err    error
		}{
			"no orders": {
				err: order.ErrCancelOrderIsNil,
			},
			"an empty list": {
				orders: []order.Cancel{},
				err:    order.ErrCancelOrderIsNil,
			},
			"a spot order": {
				orders: []order.Cancel{{OrderID: "7", AssetType: asset.Spot}},
				err:    common.ErrFunctionNotSupported,
			},
			"a spot order without an ID": {
				orders: []order.Cancel{{AssetType: asset.Spot}},
				err:    common.ErrFunctionNotSupported,
			},
			"a margin order": {
				orders: []order.Cancel{{OrderID: "7", AssetType: asset.Margin}},
				err:    common.ErrFunctionNotSupported,
			},
			"a USDT-margined futures order": {
				orders: []order.Cancel{{OrderID: "7", AssetType: asset.USDTMarginedFutures}},
				err:    common.ErrFunctionNotSupported,
			},
			"an order without an asset": {
				orders: []order.Cancel{{OrderID: "7"}},
				err:    common.ErrFunctionNotSupported,
			},
			"an ID with a space": {
				orders: []order.Cancel{{OrderID: " 7", AssetType: asset.Futures}},
				err:    errInvalidFuturesID,
			},
			"an order without an ID after 50 futures orders": {
				orders: append(futuresOrders(futuresBatchLimit), order.Cancel{AssetType: asset.Futures}),
				err:    order.ErrOrderIDNotSet,
			},
			"an invalid ID after 50 futures orders": {
				orders: append(futuresOrders(futuresBatchLimit), order.Cancel{OrderID: "x", AssetType: asset.Futures}),
				err:    errInvalidFuturesID,
			},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ex, requests := newRefusingTestExchange(t)
				resp, err := ex.CancelBatchOrders(t.Context(), tc.orders)
				require.ErrorIs(t, err, tc.err, "CancelBatchOrders must return the refusal of the first check the batch fails")
				assert.Nil(t, resp, "a refused batch should report no outcomes")
				assert.Zero(t, requests.Load(), "a refused batch should send nothing")
			})
		}
	})

	t.Run("futures order named twice", func(t *testing.T) {
		t.Parallel()
		outcomes := map[uint64]string{
			7: `{"orderId":7,"errorCode":0}`,
			8: `{"orderId":8,"errorCode":2040,"errorMsg":"order not exist"}`,
		}
		// The reply holds an outcome for each order received, the last received first
		handler, requests := countRequests(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodPost+" /api/v1/private/order/cancel", r.Method+" "+r.URL.Path, "the batch should go to the order cancel endpoint")
			var sent []uint64
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&sent), "the request should carry a list of order IDs")
			// MEXC doesn't document an ID sent twice, so the request may carry it once or twice
			assert.Equal(t, []uint64{7, 8}, slices.Compact(slices.Sorted(slices.Values(sent))), "each order should be sent, and no other")
			data := make([]string, 0, len(sent))
			for _, id := range slices.Backward(sent) {
				if outcome, ok := outcomes[id]; ok && !slices.Contains(data, outcome) {
					data = append(data, outcome)
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":true,"code":0,"data":[` + strings.Join(data, ",") + `]}`))
		})
		ex := testExchangeFor(t, handler, liveUnavailable)
		orders := []order.Cancel{{OrderID: "7", AssetType: asset.Futures}, {OrderID: "0007", AssetType: asset.Futures}, {OrderID: "8", AssetType: asset.Futures}}
		resp, err := ex.CancelBatchOrders(t.Context(), orders)
		require.NoError(t, err, "a refused cancellation must be reported in its status, not as an error")
		assert.EqualValues(t, 1, requests.Load(), "the orders should be sent in one request")
		require.NotNil(t, resp, "CancelBatchOrders must return a response")
		exp := map[string]string{"7": order.Cancelled.String(), "0007": order.Cancelled.String(), "8": "order not exist"}
		assert.Equal(t, exp, resp.Status, "both IDs of the one order should carry its outcome, and the other order its own")
	})
}

// futuresOrderPage returns a page of open orders with consecutive IDs at a price
func futuresOrderPage(firstID, n int, price float64) string {
	page := make([]string, n)
	for i := range page {
		page[i] = `{"orderId":"` + strconv.Itoa(firstID+i) + `","symbol":"BTC_USDT","price":` + strconv.FormatFloat(price, 'f', -1, 64) +
			`,"vol":1,"side":1,"category":1,"orderType":1,"openType":2,"state":2,"createTime":1758000000000}`
	}
	return "[" + strings.Join(page, ",") + "]"
}

// futuresOrderPageDetails returns the details of the orders futuresOrderPage lists: unfilled cross limit buys of one
// contract, resting until cancelled
func futuresOrderPageDetails(firstID, n int, price float64) []order.Detail {
	details := make([]order.Detail, n)
	for i := range details {
		details[i] = order.Detail{
			TimeInForce:     order.GoodTillCancel,
			Price:           price,
			Amount:          1,
			ContractAmount:  1,
			RemainingAmount: 1,
			Exchange:        "MEXC",
			OrderID:         strconv.Itoa(firstID + i),
			Type:            order.Limit,
			Side:            order.Buy,
			Status:          order.New,
			AssetType:       asset.Futures,
			Date:            time.UnixMilli(1758000000000),
			LastUpdated:     time.UnixMilli(1758000000000),
			Pair:            futuresTradablePair,
			MarginType:      margin.Multi,
		}
	}
	return details
}

// fundingRatePage returns a page of funding rates, newest first, settled 8 hours apart from the newest
func fundingRatePage(newest time.Time, first, n int, rate float64) string {
	rates := make([]string, n)
	for i := range rates {
		rates[i] = `{"symbol":"BTC_USDT","fundingRate":` + strconv.FormatFloat(rate, 'f', -1, 64) + `,"collectCycle":8,"settleTime":` +
			strconv.FormatInt(newest.Add(-time.Duration(first+i)*8*time.Hour).UnixMilli(), 10) + `}`
	}
	return `{"pageSize":1000,"currentPage":1,"resultList":[` + strings.Join(rates, ",") + `]}`
}

func TestGetOrderHistory(t *testing.T) {
	t.Parallel()
	// The REST listing mapper reports stopPrice as the trigger price, the same as GetOrderInfo, so a stop order
	// does not lose its trigger over the listing.
	t.Run("trigger price", func(t *testing.T) {
		t.Parallel()
		kas := currency.NewPair(currency.NewCode("KAS"), currency.USDT)
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`[{"symbol":"KASUSDT","orderId":"1","price":"0.035","origQty":"100","executedQty":"0","stopPrice":"0.03","type":"LIMIT","side":"SELL","status":"NEW","time":1736409765000}]`))
		}))
		require.NoError(t, e.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{kas}, false), "storing available pairs must not error")
		require.NoError(t, e.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{kas}, true), "storing enabled pairs must not error")
		orders, err := e.GetOrderHistory(t.Context(), &order.MultiOrderRequest{
			AssetType: asset.Spot, Pairs: currency.Pairs{kas}, Side: order.AnySide, Type: order.AnyType,
		})
		require.NoError(t, err, "GetOrderHistory must not error")
		require.Len(t, orders, 1, "the order must be returned")
		assert.Equal(t, 0.03, orders[0].TriggerPrice, "the REST listing mapper should report stopPrice as the trigger price")
	})

	// Asks the venue for its largest page of orders: All Orders returns 500 orders unless asked for up to 1000,
	// and a pair's orders beyond the page are dropped without an error.
	t.Run("asks for a full page", func(t *testing.T) {
		t.Parallel()
		var pageSizes []string
		var mu sync.Mutex
		ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			pageSizes = append(pageSizes, r.URL.Query().Get("limit"))
			mu.Unlock()
			_, _ = w.Write([]byte(`[]`))
		}))
		_, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetOrderHistory must not error")
		assert.Equal(t, []string{"1000"}, pageSizes, "GetOrderHistory should ask for the venue's largest page")
	})

	// Fills the pair and the order's real timestamps, and parses the MEXC-specific IMMEDIATE_OR_CANCEL type
	// instead of failing the whole query.
	t.Run("pair and timestamps", func(t *testing.T) {
		t.Parallel()
		const (
			created = 1704067200000
			updated = 1704067260000
		)
		ex := testExchangeFor(t, jsonHandler(t, map[string]string{
			"allOrders": `[{"symbol":"BTCUSDT","orderId":"111","price":"50000","origQty":"0.5",` +
				`"executedQty":"0.2","cummulativeQuoteQty":"10000","type":"IMMEDIATE_OR_CANCEL",` +
				`"side":"BUY","status":"PARTIALLY_FILLED","time":1704067200000,"updateTime":1704067260000}]`,
		}), liveReadOnly)
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{
			AssetType: asset.Spot,
			Pairs:     currency.Pairs{spotTradablePair},
			Side:      order.AnySide,
			Type:      order.AnyType,
		})
		require.NoError(t, err, "GetOrderHistory must not error on an IMMEDIATE_OR_CANCEL order")
		if !mockTests {
			for i := range orders {
				assert.Truef(t, orders[i].Pair.Equal(spotTradablePair), "order %s should carry the requested pair", orders[i].OrderID)
				assert.Falsef(t, orders[i].Date.IsZero(), "order %s should carry its creation time", orders[i].OrderID)
			}
			return
		}
		require.Len(t, orders, 1, "the single order must be relayed")
		assert.Equal(t, spotTradablePair, orders[0].Pair, "the pair should be filled in")
		assert.False(t, orders[0].Date.IsZero(), "the creation time should be set")
		assert.Equal(t, int64(created), orders[0].Date.UnixMilli(), "Date should come from time")
		assert.Equal(t, int64(updated), orders[0].LastUpdated.UnixMilli(), "LastUpdated should come from updateTime")
		assert.Equal(t, order.ImmediateOrCancel, orders[0].TimeInForce, "the IOC time-in-force should be preserved")
	})

	// GetOrderHistory queries every requested pair, not only the first, and rejects an empty pair set instead of
	// querying across all symbols.
	t.Run("multiple pairs", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
			symbol := r.URL.Query().Get("symbol")
			// The mock reflects the requested symbol so the order id identifies which pair was queried;
			// it is a test double, not a live response.
			_, _ = w.Write([]byte(`[{"symbol":"` + symbol + `","orderId":"` + symbol + `-1","price":"1","origQty":"1","executedQty":"0","type":"LIMIT","side":"BUY","status":"NEW","time":1704067200000}]`)) //nolint:gosec // test mock reflecting the request
		}, liveReadOnly)
		btc := currency.NewBTCUSDT()
		eth := currency.NewPair(currency.ETH, currency.USDT)

		_, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
		require.ErrorIs(t, err, currency.ErrCurrencyPairsEmpty, "an empty pair set must be rejected")

		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{btc, eth}, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetOrderHistory must not error")
		if !mockTests {
			for i := range orders {
				assert.Truef(t, orders[i].Pair.Equal(btc) || orders[i].Pair.Equal(eth), "order %s should belong to a requested pair", orders[i].OrderID)
			}
			return
		}
		require.Len(t, orders, 2, "one order per requested pair must be returned")
		ids := []string{orders[0].OrderID, orders[1].OrderID}
		assert.Contains(t, ids, "BTCUSDT-1", "the BTCUSDT pair should be queried")
		assert.Contains(t, ids, "ETHUSDT-1", "the ETHUSDT pair should be queried, not only the first pair")
	})

	t.Run("request is validated and orders filtered", func(t *testing.T) {
		t.Parallel()
		testOrderListingValidatesAndFilters(t, func(e *Exchange, r *order.MultiOrderRequest) (order.FilteredOrders, error) {
			return e.GetOrderHistory(t.Context(), r)
		})
	})

	t.Run("futures live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		end := time.Now().UTC()
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{
			AssetType: asset.Futures,
			Pairs:     currency.Pairs{futuresTradablePair},
			Side:      order.AnySide,
			Type:      order.AnyType,
			StartTime: end.Add(-7 * 24 * time.Hour),
			EndTime:   end,
		})
		require.NoError(t, err, "GetOrderHistory must not error for the futures pair's last seven days")
		for i := range orders {
			assert.Equalf(t, asset.Futures, orders[i].AssetType, "order %s should be a futures order", orders[i].OrderID)
			assert.Truef(t, orders[i].Pair.Equal(futuresTradablePair), "order %s should be on the pair asked for", orders[i].OrderID)
		}
	})

	t.Run("futures", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType})
		require.ErrorIs(t, err, currency.ErrCurrencyPairsEmpty)

		// A 100 day window is read as 90 days and 10, and an order on the boundary is returned once
		const start, middle, end int64 = 1750000000000, 1757776000000, 1758640000000
		window := func(from, to int64) string {
			return "end_time=" + strconv.FormatInt(to, 10) + "&page_num=1&page_size=100&start_time=" + strconv.FormatInt(from, 10) + "&states=3%2C4%2C5&symbol=BTC_USDT"
		}
		boundary := `{"orderId":"739211854408619008","symbol":"BTC_USDT","price":0,"vol":1,"side":3,"category":1,"orderType":5,` +
			`"dealAvgPrice":100000,"dealVol":1,"openType":1,"state":3,"createTime":1757776000000,"updateTime":1757776000000}`
		ex := testExchangeFor(t, futuresHandler(t, futuresContractsRoute, futuresRoute{
			method: http.MethodGet,
			path:   "private/order/list/history_orders",
			query:  window(start, middle),
			data:   "[" + boundary + "]",
		}, futuresRoute{
			method: http.MethodGet,
			path:   "private/order/list/history_orders",
			query:  window(middle, end),
			data: "[" + boundary + `,{"orderId":"739211257974395392","symbol":"BTC_USDT","price":90000,"vol":1,"side":2,` +
				`"category":1,"orderType":1,"dealVol":0,"openType":1,"state":4,"createTime":1758000000000,"updateTime":1758000001000}]`,
		}), liveUnavailable)
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{
			AssetType: asset.Futures,
			Pairs:     currency.Pairs{futuresTradablePair},
			Side:      order.AnySide,
			Type:      order.AnyType,
			StartTime: time.UnixMilli(start),
			EndTime:   time.UnixMilli(end),
		})
		require.NoError(t, err, "GetOrderHistory must not error for futures")
		// An opening short is a sell, and a closing order reduces only
		exp := order.FilteredOrders{
			{
				Amount:               1,
				ContractAmount:       1,
				AverageExecutedPrice: 100000,
				ExecutedAmount:       1,
				Cost:                 10,
				CostAsset:            currency.USDT,
				Exchange:             ex.Name,
				OrderID:              "739211854408619008",
				Type:                 order.Market,
				Side:                 order.Sell,
				Status:               order.Filled,
				AssetType:            asset.Futures,
				Date:                 time.UnixMilli(1757776000000),
				LastUpdated:          time.UnixMilli(1757776000000),
				Pair:                 futuresTradablePair,
				MarginType:           margin.Isolated,
			},
			{
				TimeInForce:     order.GoodTillCancel,
				ReduceOnly:      true,
				Price:           90000,
				Amount:          1,
				ContractAmount:  1,
				RemainingAmount: 1,
				Exchange:        ex.Name,
				OrderID:         "739211257974395392",
				Type:            order.Limit,
				Side:            order.Buy,
				Status:          order.Cancelled,
				AssetType:       asset.Futures,
				Date:            time.UnixMilli(1758000000000),
				LastUpdated:     time.UnixMilli(1758000001000),
				Pair:            futuresTradablePair,
				MarginType:      margin.Isolated,
			},
		}
		assert.Equal(t, exp, orders, "each order should be mapped once")
	})

	t.Run("futures pages", func(t *testing.T) {
		t.Parallel()
		const start, end int64 = 1757900000000, 1758100000000
		query := func(page int) string {
			return "end_time=" + strconv.FormatInt(end, 10) + "&page_num=" + strconv.Itoa(page) + "&page_size=100&start_time=" + strconv.FormatInt(start, 10) + "&states=3%2C4%2C5&symbol=BTC_USDT"
		}
		for name, tc := range map[string]struct {
			second string
			exp    order.FilteredOrders
		}{
			"next page": {
				second: futuresOrderPage(6000, 1, 80000),
				exp:    append(futuresOrderPageDetails(5000, futuresDefaultPageSizeLimit, 80000), futuresOrderPageDetails(6000, 1, 80000)...),
			},
			// A page number the venue ignores serves the first page again, which must end the paging
			"repeated page": {
				second: futuresOrderPage(5000, futuresDefaultPageSizeLimit, 80000),
				exp:    futuresOrderPageDetails(5000, futuresDefaultPageSizeLimit, 80000),
			},
			// Orders ending while paging push the end of the first page onto the next, which repeats them; the repeats are
			// priced differently to show that each order is returned once, as first listed
			"overlapping page": {
				second: futuresOrderPage(5090, 20, 81000),
				exp:    append(futuresOrderPageDetails(5000, futuresDefaultPageSizeLimit, 80000), futuresOrderPageDetails(5100, 10, 81000)...),
			},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
					method: http.MethodGet, path: "private/order/list/history_orders", query: query(1), data: futuresOrderPage(5000, futuresDefaultPageSizeLimit, 80000),
				}, futuresRoute{
					method: http.MethodGet, path: "private/order/list/history_orders", query: query(2), data: tc.second,
				}), liveUnavailable)
				// A call knows none of the orders an earlier call read
				for call := 1; call <= 2; call++ {
					orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{
						AssetType: asset.Futures,
						Pairs:     currency.Pairs{futuresTradablePair},
						Side:      order.AnySide,
						Type:      order.AnyType,
						StartTime: time.UnixMilli(start),
						EndTime:   time.UnixMilli(end),
					})
					require.NoErrorf(t, err, "GetOrderHistory call %d must not error", call)
					assert.Equalf(t, tc.exp, orders, "call %d should return every order once, as first listed", call)
				}
			})
		}
	})

	t.Run("futures repeated pair", func(t *testing.T) {
		t.Parallel()
		// A pair asked for in two of its forms can be read twice; an order the second read lists again, changed, is
		// returned once, as first listed
		var reads atomic.Int64
		ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
			price := 80000.0
			if reads.Add(1) > 1 {
				price = 81000
			}
			futuresHandler(t, futuresRoute{
				method: http.MethodGet, path: "private/order/list/history_orders", query: "page_num=1&page_size=100&states=3%2C4%2C5&symbol=BTC_USDT", data: futuresOrderPage(5000, 1, price),
			})(w, r)
		}, liveUnavailable)
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{
			AssetType: asset.Futures,
			Pairs:     currency.Pairs{futuresTradablePair, futuresTradablePair.Lower()},
			Side:      order.AnySide,
			Type:      order.AnyType,
		})
		require.NoError(t, err, "GetOrderHistory must not error")
		assert.Equal(t, order.FilteredOrders(futuresOrderPageDetails(5000, 1, 80000)), orders, "an order read for each form of a pair should be returned once, as first listed")
	})
}

func TestSetLeverage(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		leverage, err := ex.GetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.Isolated, order.Buy)
		require.NoError(t, err, "GetLeverage must read the isolated long leverage")
		// The leverage just read, so the setting is left as it was
		require.NoError(t, answeredOnMerits(ex.SetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.Isolated, leverage, order.Buy)), "SetLeverage must be answered on its merits")
	})

	require.ErrorIs(t, e.SetLeverage(t.Context(), asset.Spot, spotTradablePair, margin.Isolated, 2, order.Buy), futures.ErrNotFuturesAsset)
	require.ErrorIs(t, e.SetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.Isolated, 0, order.Buy), errInvalidLeverage)
	require.ErrorIs(t, e.SetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.Isolated, 2.5, order.Buy), errInvalidLeverage)
	require.ErrorIs(t, e.SetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.SpotIsolated, 2, order.Buy), margin.ErrMarginTypeUnsupported)
	require.ErrorIs(t, e.SetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.Isolated, 2, order.ClosePosition), order.ErrSideIsInvalid)

	// The venue asks for an open position to be named by its ID; a side without one has its leverage set by contract
	positions := `[` + futuresOpenPositionReply + `,` + strings.NewReplacer(`"positionId":1109973831`, `"positionId":1109973832`, `"openType":1`, `"openType":2`).Replace(futuresOpenPositionReply) + `]`
	for name, tc := range map[string]struct {
		marginType margin.Type
		side       order.Side
		bodies     []string
	}{
		"isolated long position": {margin.Isolated, order.Buy, []string{`{"positionId":1109973831,"leverage":5}`}},
		"isolated sides":         {margin.Isolated, order.UnknownSide, []string{`{"positionId":1109973831,"leverage":5}`, `{"leverage":5,"openType":1,"symbol":"BTC_USDT","positionType":2}`}},
		"cross long position":    {margin.Multi, order.Long, []string{`{"positionId":1109973832,"leverage":5}`}},
		"cross short":            {margin.Multi, order.Sell, []string{`{"leverage":5,"openType":2,"symbol":"BTC_USDT","positionType":2}`}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var sent []string
			routes := []futuresRoute{{method: http.MethodGet, path: "private/position/open_positions", query: "symbol=BTC_USDT", data: positions}}
			for _, body := range tc.bodies {
				routes = append(routes, futuresRoute{method: http.MethodPost, path: "private/position/change_leverage", body: body})
			}
			replay := futuresHandler(t, routes...)
			ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					body, err := io.ReadAll(r.Body)
					assert.NoError(t, err, "reading the request body should not error")
					r.Body = io.NopCloser(bytes.NewReader(body))
					mu.Lock()
					sent = append(sent, string(body))
					mu.Unlock()
				}
				replay(w, r)
			}, liveUnavailable)
			require.NoError(t, ex.SetLeverage(t.Context(), asset.Futures, futuresTradablePair, tc.marginType, 5, tc.side), "SetLeverage must not error")
			assert.Len(t, sent, len(tc.bodies), "each side named should have its leverage set once")
		})
	}

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/position/open_positions",
		data:   `[` + strings.Replace(futuresOpenPositionReply, `"positionId":1109973831`, `"positionId":0`, 1) + `]`,
	}), liveUnavailable)
	assert.ErrorIs(t, ex.SetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.Isolated, 5, order.Buy), errInvalidFuturesID, "a position without an ID should not be guessed")
}

func TestGetLeverage(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		leverage, err := ex.GetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.Isolated, order.Buy)
		require.NoError(t, err, "GetLeverage must not error for the isolated long positions")
		assert.Positive(t, leverage, "the isolated long leverage should be positive")
	})

	_, err := e.GetLeverage(t.Context(), asset.Spot, spotTradablePair, margin.Isolated, order.Buy)
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset)
	_, err = e.GetLeverage(t.Context(), asset.Futures, currency.EMPTYPAIR, margin.Isolated, order.Buy)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/position/leverage",
		query:  "symbol=BTC_USDT",
		data: `[{"positionType":1,"openType":1,"leverage":20},{"positionType":2,"openType":1,"leverage":10},` +
			`{"positionType":1,"openType":2,"leverage":5},{"positionType":2,"openType":2,"leverage":5}]`,
	}), liveUnavailable)
	// The cases share ex and its handler in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		marginType margin.Type
		side       order.Side
		exp        float64
	}{
		{margin.Isolated, order.Buy, 20},
		{margin.Isolated, order.Short, 10},
		{margin.Multi, order.UnknownSide, 5},
	} {
		t.Run(tc.marginType.String()+" "+tc.side.String(), func(t *testing.T) {
			leverage, err := ex.GetLeverage(t.Context(), asset.Futures, futuresTradablePair, tc.marginType, tc.side)
			require.NoErrorf(t, err, "GetLeverage must not error for %s %s", tc.marginType, tc.side)
			assert.Equalf(t, tc.exp, leverage, "%s %s should have its own leverage", tc.marginType, tc.side)
		})
	}
	_, err = ex.GetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.Isolated, order.UnknownSide)
	assert.ErrorIs(t, err, errInvalidLeverage, "sides of different leverage should need a side named")
}

func TestGetFuturesPositionSummary(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		// A direction is named, so that a hedge account holding both sides is summarised too
		summary, err := ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Futures, Pair: futuresTradablePair, Direction: order.Long})
		if err != nil {
			require.ErrorIs(t, err, futures.ErrNoPositionsFound, "GetFuturesPositionSummary must summarise a long position or report that none is held")
			return
		}
		assert.Equal(t, futuresTradablePair, summary.Pair, "the summary should be of the pair asked for")
		assert.True(t, summary.CurrentSize.IsPositive(), "a long position's size should be positive")
		assert.True(t, summary.MarkPrice.IsPositive(), "the mark price should be the contract's fair price")
		assert.True(t, summary.NotionalSize.IsPositive(), "the notional size should be the position's value at the mark price")
	})

	_, err := e.GetFuturesPositionSummary(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer)
	_, err = e.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Spot, Pair: spotTradablePair})
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset)
	_, err = e.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Futures})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)
	unformatted := new(Exchange)
	unformatted.CurrencyPairs.UseGlobalFormat = true
	_, err = unformatted.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Futures, Pair: futuresTradablePair})
	require.ErrorIs(t, err, currency.ErrPairFormatIsNil, "GetFuturesPositionSummary must refuse a pair it cannot format")

	ex := testExchangeFor(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"success":false,"code":401,"message":"Not logged in"}`))
	}, liveUnavailable)
	_, err = ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Futures, Pair: futuresTradablePair})
	require.ErrorIs(t, err, errFuturesRequestFailed, "GetFuturesPositionSummary must return a refused positions request")

	ex = testExchangeFor(t, futuresHandler(t, futuresContractsRoute, futuresRoute{
		method: http.MethodGet,
		path:   "private/position/open_positions",
		query:  "symbol=ETH_USDT",
		data:   "[" + strings.Replace(futuresOpenPositionReply, `"symbol":"BTC_USDT"`, `"symbol":"ETH_USDT"`, 1) + "]",
	}), liveUnavailable)
	_, err = ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Futures, Pair: currency.NewPairWithDelimiter("ETH", "USDT", currency.UnderscoreDelimiter)})
	require.ErrorIs(t, err, errContractNotFound, "GetFuturesPositionSummary must refuse a position on a contract the venue does not list")

	// The positions are read, then the contract's details and its fair price, the venue's mark price
	held := strings.Replace(futuresOpenPositionReply, `"leverage":2,`, `"leverage":2,"marginRatio":0.0027,`, 1)
	fairPrice := futuresRoute{method: http.MethodGet, path: "contract/fair_price/BTC_USDT", data: `{"symbol":"BTC_USDT","fairPrice":110000,"timestamp":1761887140000}`}
	// A position is not summarised without a usable fair price, of a linear or an inverse contract, whose value divides
	// by it
	inverseHeld := `{"positionId":1109973840,"symbol":"BTC_USD","positionType":1,"openType":1,"state":1,"holdVol":5,` +
		`"holdAvgPrice":50000,"openAvgPrice":50000,"liquidatePrice":33500,"oim":0.005,"im":0.005,"realised":-0.000003,` +
		`"leverage":2,"marginRatio":0.0041,"createTime":1761887133854,"updateTime":1761887133854,"version":1,"unRealizedPnl":0.0000012}`
	for _, contract := range []struct {
		pair     currency.Pair
		symbol   string
		position string
	}{
		{futuresTradablePair, "BTC_USDT", held},
		{futuresInversePair, "BTC_USD", inverseHeld},
	} {
		for name, tc := range map[string]struct {
			fairPrice string
			err       error
		}{
			"fair price refused":   {fairPrice: `{"success":false,"code":1001,"message":"Contract does not exist"}`, err: errFuturesRequestFailed},
			"fair price not given": {fairPrice: `{"success":true,"code":0,"data":null}`, err: common.ErrNoResponse},
			"fair price left out":  {fairPrice: `{"success":true,"code":0,"data":{"symbol":"` + contract.symbol + `"}}`, err: errInvalidFairPrice},
			"fair price zero":      {fairPrice: `{"success":true,"code":0,"data":{"symbol":"` + contract.symbol + `","fairPrice":0}}`, err: errInvalidFairPrice},
			"fair price negative":  {fairPrice: `{"success":true,"code":0,"data":{"symbol":"` + contract.symbol + `","fairPrice":-1}}`, err: errInvalidFairPrice},
		} {
			t.Run(contract.symbol+" "+name, func(t *testing.T) {
				t.Parallel()
				others := futuresHandler(t, futuresContractsRoute, futuresRoute{
					method: http.MethodGet,
					path:   "private/position/open_positions",
					query:  "symbol=" + contract.symbol,
					data:   "[" + contract.position + "]",
				})
				unpriced := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/api/v1/contract/fair_price/"+contract.symbol {
						_, _ = w.Write([]byte(tc.fairPrice))
						return
					}
					others(w, r)
				}, liveUnavailable)
				summary, err := unpriced.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Futures, Pair: contract.pair})
				assert.ErrorIsf(t, err, tc.err, "GetFuturesPositionSummary should not summarise a %s position without a usable fair price", contract.symbol)
				assert.Nil(t, summary, "no summary should be returned")
			})
		}
	}

	ex = testExchangeFor(t, futuresHandler(t, futuresContractsRoute, fairPrice, futuresRoute{
		method: http.MethodGet,
		path:   "private/position/open_positions",
		query:  "symbol=BTC_USDT",
		data:   "[" + held + "]",
	}), liveUnavailable)
	summary, err := ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Futures, Pair: futuresTradablePair})
	require.NoError(t, err, "GetFuturesPositionSummary must not error")
	// A long position's size is positive, its notional size is its value at the mark price, five contracts of 0.0001 BTC
	// at 110000, its margin ratio is its maintenance margin fraction, and an isolated position reports its margin
	exp := &futures.PositionSummary{
		Pair:                      futuresTradablePair,
		Asset:                     asset.Futures,
		MarginType:                margin.Isolated,
		Currency:                  currency.USDT,
		IsolatedMargin:            decimal.MustFromFloat(27.444375),
		NotionalSize:              decimal.MustFromFloat(55),
		Leverage:                  decimal.NewFromInt(2),
		EstimatedLiquidationPrice: decimal.MustFromFloat(55020.5),
		CollateralUsed:            decimal.MustFromFloat(27.444375),
		MarkPrice:                 decimal.MustFromFloat(110000),
		CurrentSize:               decimal.MustFromFloat(5),
		ContractSize:              decimal.MustFromFloat(0.0001),
		ContractMultiplier:        decimal.MustFromFloat(0.0001),
		ContractSettlementType:    futures.Linear,
		AverageOpenPrice:          decimal.MustFromFloat(109777.5),
		UnrealisedPNL:             decimal.MustFromFloat(-0.0039),
		RealisedPNL:               decimal.MustFromFloat(-0.0329),
		MaintenanceMarginFraction: decimal.MustFromFloat(0.0027),
	}
	assert.Equal(t, exp, summary, "the position should be summarised")

	ex = testExchangeFor(t, futuresHandler(t, futuresContractsRoute, fairPrice, futuresRoute{
		method: http.MethodGet,
		path:   "private/position/open_positions",
		query:  "symbol=BTC_USDT",
		data:   "[" + held + "," + strings.Replace(held, `"positionType":1`, `"positionType":2`, 1) + "]",
	}), liveUnavailable)
	_, err = ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Futures, Pair: futuresTradablePair})
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "both sides open must need a direction")
	summary, err = ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Futures, Pair: futuresTradablePair, Direction: order.Short})
	require.NoError(t, err, "GetFuturesPositionSummary must not error with a direction")
	exp.CurrentSize = decimal.MustFromFloat(-5)
	assert.Equal(t, exp, summary, "a short position's size should be negative")

	ex = testExchangeFor(t, futuresHandler(t, futuresContractsRoute, futuresRoute{
		method: http.MethodGet,
		path:   "contract/fair_price/BTC_USD",
		data:   `{"symbol":"BTC_USD","fairPrice":40000,"timestamp":1761887140000}`,
	}, futuresRoute{
		method: http.MethodGet,
		path:   "private/position/open_positions",
		query:  "symbol=BTC_USD",
		data: `[{"positionId":1109973840,"symbol":"BTC_USD","positionType":1,"openType":1,"state":1,"holdVol":5,` +
			`"holdAvgPrice":50000,"openAvgPrice":50000,"liquidatePrice":33500,"oim":0.005,"im":0.005,"realised":-0.000003,` +
			`"leverage":2,"marginRatio":0.0041,"createTime":1761887133854,"updateTime":1761887133854,"version":1,"unRealizedPnl":0.0000012}]`,
	}), liveUnavailable)
	summary, err = ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Futures, Pair: futuresInversePair})
	require.NoError(t, err, "GetFuturesPositionSummary must not error for an inverse contract")
	// Five contracts of 100 USD at a mark price of 40000 are worth 0.0125 BTC, the settlement currency the summary is in
	exp = &futures.PositionSummary{
		Pair:                      futuresInversePair,
		Asset:                     asset.Futures,
		MarginType:                margin.Isolated,
		Currency:                  currency.BTC,
		IsolatedMargin:            decimal.MustFromFloat(0.005),
		NotionalSize:              decimal.MustFromFloat(0.0125),
		Leverage:                  decimal.NewFromInt(2),
		EstimatedLiquidationPrice: decimal.MustFromFloat(33500),
		CollateralUsed:            decimal.MustFromFloat(0.005),
		MarkPrice:                 decimal.MustFromFloat(40000),
		CurrentSize:               decimal.MustFromFloat(5),
		ContractSize:              decimal.MustFromFloat(100),
		ContractMultiplier:        decimal.MustFromFloat(100),
		ContractSettlementType:    futures.Inverse,
		AverageOpenPrice:          decimal.MustFromFloat(50000),
		UnrealisedPNL:             decimal.MustFromFloat(0.0000012),
		RealisedPNL:               decimal.MustFromFloat(-0.000003),
		MaintenanceMarginFraction: decimal.MustFromFloat(0.0041),
	}
	assert.Equal(t, exp, summary, "an inverse position should be summarised in its settlement currency")
}

func TestGetFuturesPositionOrders(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		end := time.Now().UTC()
		resp, err := ex.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.Futures, Pairs: currency.Pairs{futuresTradablePair}, StartDate: end.Add(-7 * 24 * time.Hour), EndDate: end})
		require.NoError(t, err, "GetFuturesPositionOrders must not error for the pair's last seven days")
		require.Len(t, resp, 1, "the pair's orders must be returned")
		assert.Equal(t, futuresTradablePair, resp[0].Pair, "the orders should be for the pair asked for")
	})

	_, err := e.GetFuturesPositionOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer)
	_, err = e.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.Spot})
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset)
	_, err = e.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.Futures})
	require.ErrorIs(t, err, currency.ErrCurrencyPairsEmpty)
	start := time.UnixMilli(1761850000000)
	_, err = e.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.Futures, Pairs: currency.Pairs{futuresTradablePair}, StartDate: start, EndDate: start.Add(-time.Hour)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	ex := testExchangeFor(t, futuresHandler(t, futuresContractsRoute, futuresRoute{
		method: http.MethodGet,
		path:   "private/order/list/history_orders",
		query:  "end_time=1761936400000&page_num=1&page_size=100&start_time=1761850000000&states=3%2C4%2C5&symbol=BTC_USDT",
		data:   "[" + futuresFilledOrderReply + "]",
	}), liveUnavailable)
	resp, err := ex.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.Futures, Pairs: currency.Pairs{futuresTradablePair}, StartDate: start, EndDate: start.Add(24 * time.Hour)})
	require.NoError(t, err, "GetFuturesPositionOrders must not error")
	exp := []futures.PositionResponse{{
		Pair:                   futuresTradablePair,
		Asset:                  asset.Futures,
		ContractSettlementType: futures.Linear,
		Orders:                 []order.Detail{*futuresFilledOrderDetail(ex.Name)},
	}}
	assert.Equal(t, exp, resp, "the contract's orders should be mapped")
}

func TestChangePositionMargin(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		positions, err := ex.GetFuturesOpenPositions(t.Context(), futuresTradablePair, "")
		require.NoError(t, err, "GetFuturesOpenPositions must not error")
		if len(positions) != 0 {
			t.Skip("the account holds BTC_USDT positions, whose margin this would change")
		}
		_, err = ex.ChangePositionMargin(t.Context(), &margin.PositionChangeRequest{Exchange: ex.Name, Asset: asset.Futures, Pair: futuresTradablePair, MarginType: margin.Isolated, NewAllocatedMargin: 30})
		assert.ErrorIs(t, err, futures.ErrNoPositionsFound, "ChangePositionMargin should refuse a pair without a position")
	})

	_, err := e.ChangePositionMargin(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer)
	_, err = e.ChangePositionMargin(t.Context(), &margin.PositionChangeRequest{Asset: asset.Spot, Pair: spotTradablePair})
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset)
	_, err = e.ChangePositionMargin(t.Context(), &margin.PositionChangeRequest{Asset: asset.Futures})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)
	_, err = e.ChangePositionMargin(t.Context(), &margin.PositionChangeRequest{Asset: asset.Futures, Pair: futuresTradablePair, MarginType: margin.Multi, NewAllocatedMargin: 1})
	require.ErrorIs(t, err, margin.ErrMarginTypeUnsupported)
	_, err = e.ChangePositionMargin(t.Context(), &margin.PositionChangeRequest{Asset: asset.Futures, Pair: futuresTradablePair, MarginType: margin.Isolated})
	require.ErrorIs(t, err, margin.ErrNewAllocatedMarginRequired)
	unformatted := new(Exchange)
	unformatted.CurrencyPairs.UseGlobalFormat = true
	_, err = unformatted.ChangePositionMargin(t.Context(), &margin.PositionChangeRequest{Asset: asset.Futures, Pair: futuresTradablePair, MarginType: margin.Isolated, NewAllocatedMargin: 1})
	require.ErrorIs(t, err, currency.ErrPairFormatIsNil, "ChangePositionMargin must refuse a pair it cannot format")

	const (
		add               = `{"positionId":1109973831,"amount":2.555625,"type":"ADD"}`
		addShort          = `{"positionId":1109973832,"amount":2.555625,"type":"ADD"}`
		notLoggedIn       = `{"success":false,"code":401,"message":"Not logged in"}`
		precisionRejected = `{"success":false,"code":2015,"message":"Price or quantity precision error"}`
	)
	bothSides := futuresOpenPositionReply + "," + strings.NewReplacer(`"positionId":1109973831`, `"positionId":1109973832`, `"positionType":1`, `"positionType":2`).Replace(futuresOpenPositionReply)
	for name, tc := range map[string]struct {
		newMargin  float64
		marginSide string
		position   string
		body       string
		refusals   map[string]string
		err        error
		allocated  float64
	}{
		"add":                  {newMargin: 30, position: futuresOpenPositionReply, body: add, allocated: 30},
		"subtract":             {newMargin: 25, position: futuresOpenPositionReply, body: `{"positionId":1109973831,"amount":2.444375,"type":"SUB"}`, allocated: 25},
		"unchanged":            {newMargin: 27.444375, position: futuresOpenPositionReply, allocated: 27.444375},
		"within float64 error": {newMargin: math.Nextafter(27.444375, 30), position: futuresOpenPositionReply, allocated: 27.444375},
		"buy side":             {newMargin: 30, marginSide: "Buy", position: futuresOpenPositionReply, body: add, allocated: 30},
		"long side":            {newMargin: 30, marginSide: "LONG", position: futuresOpenPositionReply, body: add, allocated: 30},
		"short side":           {newMargin: 30, marginSide: "short", position: futuresOpenPositionReply, err: futures.ErrNoPositionsFound},
		"misspelt side":        {newMargin: 30, marginSide: "shrot", err: order.ErrSideIsInvalid},
		"both open, short":     {newMargin: 30, marginSide: "short", position: bothSides, body: addShort, allocated: 30},
		"both open, sell":      {newMargin: 30, marginSide: "Sell", position: bothSides, body: addShort, allocated: 30},
		"both open, buy":       {newMargin: 30, marginSide: "buy", position: bothSides, body: add, allocated: 30},
		"both open, no side":   {newMargin: 30, position: bothSides, err: order.ErrSideIsInvalid},
		"both open, any side":  {newMargin: 30, marginSide: "any", position: bothSides, err: order.ErrSideIsInvalid},
		"position without id":  {newMargin: 30, position: strings.Replace(futuresOpenPositionReply, `"positionId":1109973831`, `"positionId":0`, 1), err: errInvalidFuturesID},
		"positions refused":    {newMargin: 30, refusals: map[string]string{"private/position/open_positions": notLoggedIn}, err: errFuturesRequestFailed},
		"change refused": {
			newMargin: 30, position: futuresOpenPositionReply, body: add,
			refusals: map[string]string{"private/position/change_margin": precisionRejected}, err: errFuturesRequestFailed,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var routes []futuresRoute
			if tc.position != "" {
				routes = append(routes, futuresRoute{method: http.MethodGet, path: "private/position/open_positions", query: "symbol=BTC_USDT", data: "[" + tc.position + "]"})
			}
			if tc.body != "" {
				routes = append(routes, futuresRoute{method: http.MethodPost, path: "private/position/change_margin", body: tc.body})
			}
			serve := futuresHandler(t, routes...)
			var changes atomic.Int32
			ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/private/position/change_margin" {
					changes.Add(1)
				}
				if refusal, ok := tc.refusals[strings.TrimPrefix(r.URL.Path, "/api/v1/")]; ok {
					_, _ = w.Write([]byte(refusal))
					return
				}
				serve(w, r)
			}, liveUnavailable)
			resp, err := ex.ChangePositionMargin(t.Context(), &margin.PositionChangeRequest{
				Exchange:           ex.Name,
				Asset:              asset.Futures,
				Pair:               futuresTradablePair,
				MarginType:         margin.Isolated,
				NewAllocatedMargin: tc.newMargin,
				MarginSide:         tc.marginSide,
			})
			var sent int32
			if tc.body != "" {
				sent = 1
			}
			assert.Equal(t, sent, changes.Load(), "a margin change should be sent only when the selected position's margin moves")
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err, "ChangePositionMargin must return the expected error")
				assert.Nil(t, resp, "no response should be returned with an error")
				return
			}
			require.NoError(t, err, "ChangePositionMargin must not error")
			exp := &margin.PositionChangeResponse{Exchange: ex.Name, Pair: futuresTradablePair, Asset: asset.Futures, AllocatedMargin: tc.allocated, MarginType: margin.Isolated}
			assert.Equal(t, exp, resp, "the position's new margin should be returned")
		})
	}
}

type historicCandlesFailure struct {
	name    string
	handler func(*testing.T) http.HandlerFunc
	// setup readies the exchange for the request, where it needs more than the test exchange holds
	setup func(*testing.T, *Exchange)
	pair  currency.Pair
	a     asset.Item
	err   error
}

func historicCandlesFailures() []historicCandlesFailure {
	return []historicCandlesFailure{
		{
			name: "spot request refused",
			handler: func(*testing.T) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) {
					http.Error(w, `{"msg":"Invalid symbol.","code":-1121,"_extend":null}`, http.StatusBadRequest)
				}
			},
			pair: spotTradablePair,
			a:    asset.Spot,
			err:  request.ErrBadStatus,
		},
		{
			name: "futures candle fields of unequal lengths",
			handler: func(t *testing.T) http.HandlerFunc {
				t.Helper()
				return futuresHandler(t, futuresContractsRoute, futuresRoute{
					method: http.MethodGet,
					path:   "contract/kline/BTC_USDT",
					data:   `{"time":[1792800000,1792803600],"open":[1],"close":[1,2],"high":[1,2],"low":[1,2],"vol":[1,2],"amount":[1,2]}`,
				})
			},
			pair: futuresTradablePair,
			a:    asset.Futures,
			err:  errMalformedCandles,
		},
		{
			name: "futures candles reply without data",
			handler: func(t *testing.T) http.HandlerFunc {
				t.Helper()
				candles := futuresHandler(t, futuresRoute{method: http.MethodGet, path: "contract/kline/BTC_USDT", data: "null"})
				var reads atomic.Int32
				return func(w http.ResponseWriter, r *http.Request) {
					if reads.Add(1) > 1 {
						t.Errorf("the candles should be read once, not again for %s", r.URL)
					}
					candles(w, r)
				}
			},
			pair: futuresTradablePair,
			a:    asset.Futures,
			err:  common.ErrNoResponse,
		},
		{
			name: "asset not handled",
			handler: func(t *testing.T) http.HandlerFunc {
				t.Helper()
				return futuresHandler(t)
			},
			setup: func(t *testing.T, ex *Exchange) {
				t.Helper()
				require.NoError(t, ex.SetAssetPairStore(asset.Margin, currency.PairStore{
					AssetEnabled:  true,
					RequestFormat: &currency.PairFormat{Uppercase: true},
					ConfigFormat:  &currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter},
				}), "SetAssetPairStore must not error")
				for _, enabled := range []bool{false, true} {
					require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Margin, currency.Pairs{spotTradablePair}, enabled), "StorePairs must not error")
				}
			},
			pair: spotTradablePair,
			a:    asset.Margin,
			err:  asset.ErrNotSupported,
		},
	}
}

func TestGetHistoricCandlesExtendedFuturesPages(t *testing.T) {
	t.Parallel()
	// The venue's replies, taken live, to futuresWindow's pages at four candles a request: a full page and a shorter last one
	firstPage := futuresRoute{
		method: http.MethodGet,
		path:   "contract/kline/BTC_USDT",
		query:  "end=1792814399&interval=Min60&start=1792800000",
		data: `{"time":[1792800000,1792803600,1792807200,1792810800],"open":[81159.9,80588.3,80898.9,80963.4],` +
			`"close":[80588.3,80898.9,80963.4,80943.9],"high":[81188.2,80935.0,80965.0,81068.6],` +
			`"low":[80574.2,80586.4,80801.5,80811.0],"vol":[1.6499022E7,1.0006081E7,4030439.0,5675471.0],` +
			`"amount":[1.3328937401748E8,8.081974471053E7,3.260778647078E7,4.592740441558E7],` +
			`"realOpen":[81160.0,80588.3,80899.0,80963.5],"realClose":[80588.3,80898.9,80963.4,80943.9],` +
			`"realHigh":[81188.2,80935.0,80965.0,81068.6],"realLow":[80574.2,80586.4,80801.5,80811.0]}`,
	}
	lastPage := futuresRoute{
		method: http.MethodGet,
		path:   "contract/kline/BTC_USDT",
		query:  "end=1792821599&interval=Min60&start=1792814400",
		data: `{"time":[1792814400,1792818000],"open":[80943.9,80857.2],"close":[80857.2,80732.4],"high":[81069.4,80859.8],` +
			`"low":[80812.0,80681.7],"vol":[5345322.0,7363386.0],"amount":[4.32526066287E7,5.945572418861E7],` +
			`"realOpen":[80943.9,80857.1],"realClose":[80857.2,80732.4],"realHigh":[81069.4,80859.8],` +
			`"realLow":[80812.0,80681.7]}`,
	}
	ex := testExchangeFor(t, futuresHandler(t, futuresContractsRoute, firstPage, lastPage), liveUnavailable)
	ex.Features.Enabled.Kline.GlobalResultLimit = 4
	start, end := futuresWindow()
	exp, err := e.GetHistoricCandles(t.Context(), futuresTradablePair, asset.Futures, kline.OneHour, start, end)
	require.NoError(t, err, "GetHistoricCandles must not error")
	result, err := ex.GetHistoricCandlesExtended(t.Context(), futuresTradablePair, asset.Futures, kline.OneHour, start, end)
	require.NoError(t, err, "GetHistoricCandlesExtended must request each page of the window")
	assert.Equal(t, exp.Candles, result.Candles, "GetHistoricCandlesExtended should return the candles of every page")

	serveFirstPage := futuresHandler(t, futuresContractsRoute, firstPage)
	refused := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/"+lastPage.path && r.URL.RawQuery == lastPage.query {
			_, _ = w.Write([]byte(`{"success":false,"code":510,"message":"Requests are too frequent, please try again later"}`))
			return
		}
		serveFirstPage(w, r)
	}, liveUnavailable)
	refused.Features.Enabled.Kline.GlobalResultLimit = 4
	_, err = refused.GetHistoricCandlesExtended(t.Context(), futuresTradablePair, asset.Futures, kline.OneHour, start, end)
	assert.ErrorIs(t, err, errFuturesRequestFailed, "GetHistoricCandlesExtended should return a later page's refusal rather than zero candles")

	emptyFirstPage := firstPage
	emptyFirstPage.data = futuresNoCandlesReply
	gap := testExchangeFor(t, futuresHandler(t, futuresContractsRoute, emptyFirstPage, lastPage), liveUnavailable)
	gap.Features.Enabled.Kline.GlobalResultLimit = 4
	result, err = gap.GetHistoricCandlesExtended(t.Context(), futuresTradablePair, asset.Futures, kline.OneHour, start, end)
	require.NoError(t, err, "GetHistoricCandlesExtended must request a later page after a page without candles")
	require.Len(t, result.Candles, len(exp.Candles), "GetHistoricCandlesExtended must return as many candles as the window has hours")
	assert.Equal(t, exp.Candles[4:], result.Candles[4:], "GetHistoricCandlesExtended should return a later page's candles after a page without any")

	// A contract listed part-way through a page: the venue returns only that page's later candles
	shortFirstPage := firstPage
	shortFirstPage.data = `{"time":[1792807200,1792810800],"open":[80898.9,80963.4],"close":[80963.4,80943.9],` +
		`"high":[80965.0,81068.6],"low":[80801.5,80811.0],"vol":[4030439.0,5675471.0],` +
		`"amount":[3.260778647078E7,4.592740441558E7],"realOpen":[80899.0,80963.5],"realClose":[80963.4,80943.9],` +
		`"realHigh":[80965.0,81068.6],"realLow":[80801.5,80811.0]}`
	listed := testExchangeFor(t, futuresHandler(t, futuresContractsRoute, shortFirstPage, lastPage), liveUnavailable)
	listed.Features.Enabled.Kline.GlobalResultLimit = 4
	result, err = listed.GetHistoricCandlesExtended(t.Context(), futuresTradablePair, asset.Futures, kline.OneHour, start, end)
	require.NoError(t, err, "GetHistoricCandlesExtended must request a later page after a short one")
	require.Len(t, result.Candles, len(exp.Candles), "GetHistoricCandlesExtended must return as many candles as the window has hours")
	assert.Equal(t, exp.Candles[2:], result.Candles[2:], "GetHistoricCandlesExtended should return a short page's candles and a later page's")

	nullFirstPage, nullLastPage := firstPage, lastPage
	nullFirstPage.data, nullLastPage.data = "null", "null"
	for _, tc := range []struct {
		name   string
		routes []futuresRoute
		// reads lists the venue's reads in order, the catalogue's included, up to the page without data
		reads []futuresRoute
	}{
		{name: "an earlier page without data", routes: []futuresRoute{futuresContractsRoute, nullFirstPage, lastPage}, reads: []futuresRoute{nullFirstPage}},
		{name: "a later page without data", routes: []futuresRoute{futuresContractsRoute, firstPage, nullLastPage}, reads: []futuresRoute{firstPage, futuresContractsRoute, nullLastPage}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler := futuresHandler(t, tc.routes...)
			var mu sync.Mutex
			var reads []string
			ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				reads = append(reads, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
				mu.Unlock()
				handler(w, r)
			}, liveUnavailable)
			ex.Features.Enabled.Kline.GlobalResultLimit = 4
			candles, err := ex.GetHistoricCandlesExtended(t.Context(), futuresTradablePair, asset.Futures, kline.OneHour, start, end)
			assert.ErrorIs(t, err, common.ErrNoResponse, "GetHistoricCandlesExtended should report a page without data rather than return the other page's candles")
			assert.Nil(t, candles, "no candles should be returned with an error")
			expReads := make([]string, len(tc.reads))
			for i, route := range tc.reads {
				expReads[i] = route.method + " /api/v1/" + route.path + "?" + route.query
			}
			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, expReads, reads, "the pages should be read in order up to the one without data")
		})
	}
}

func TestGetHistoricCandlesExtendedSpotPages(t *testing.T) {
	t.Parallel()
	// The venue's replies, taken live, to futuresWindow's hourly spot candles in one request, and in pages of four
	// candles: a full page and a shorter last one
	const (
		firstHours = `[1792800000000,"81191.74","81212.9","80620","80630","147.64025561",1792803600000,"11935230.06"],` +
			`[1792803600000,"80630","80953","80630","80933.23","80.673352",1792807200000,"6517384.56"],` +
			`[1792807200000,"80933.23","80983.04","80850","80983.04","49.38711222",1792810800000,"3996840.34"],` +
			`[1792810800000,"80983.04","81085.32","80850","80969.06","111.40396556",1792814400000,"9018551.56"]`
		lastHours = `[1792814400000,"80969.06","81080.49","80843.25","80876.59","111.92291902",1792818000000,"9056775.13"],` +
			`[1792818000000,"80876.59","80889.6","80735.77","80769.99","227.05720215",1792821600000,"18342770.26"]`
	)
	replies := map[string]string{
		"endTime=1792821600000&interval=60m&startTime=1792800000000&symbol=BTCUSDT":         "[" + firstHours + "," + lastHours + "]",
		"endTime=1792814400000&interval=60m&limit=4&startTime=1792800000000&symbol=BTCUSDT": "[" + firstHours + "]",
		"endTime=1792821600000&interval=60m&limit=4&startTime=1792814400000&symbol=BTCUSDT": "[" + lastHours + "]",
	}
	ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
		reply, ok := replies[r.URL.RawQuery]
		if r.URL.Path != "/api/v3/klines" || !ok {
			http.Error(w, `{"msg":"unexpected request","code":-1}`, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(reply))
	}, liveUnavailable)
	start, end := futuresWindow()
	exp, err := ex.GetHistoricCandles(t.Context(), spotTradablePair, asset.Spot, kline.OneHour, start, end)
	require.NoError(t, err, "GetHistoricCandles must not error")
	ex.Features.Enabled.Kline.GlobalResultLimit = 4
	result, err := ex.GetHistoricCandlesExtended(t.Context(), spotTradablePair, asset.Spot, kline.OneHour, start, end)
	require.NoError(t, err, "GetHistoricCandlesExtended must request each spot page of the window")
	assert.Equal(t, exp.Candles, result.Candles, "GetHistoricCandlesExtended should return the candles of every spot page")
}

// futuresNoCandlesReply is the venue's candle data for a window without candles
const futuresNoCandlesReply = `{"time":[],"open":[],"close":[],"high":[],"low":[],"vol":[],"amount":[],"realOpen":[],"realClose":[],` +
	`"realHigh":[],"realLow":[]}`

// candleSource is an interval the venue doesn't serve and the venue's name for the interval its candles are built from
type candleSource struct {
	a        asset.Item
	pair     currency.Pair
	interval kline.Interval
	source   string
}

func candleSources() []candleSource {
	return []candleSource{
		{a: asset.Spot, pair: spotTradablePair, interval: kline.ThreeMin, source: "1m"},
		{a: asset.Spot, pair: spotTradablePair, interval: kline.TenMin, source: "5m"},
		{a: asset.Spot, pair: spotTradablePair, interval: kline.TwoHour, source: "60m"},
		{a: asset.Spot, pair: spotTradablePair, interval: kline.SixHour, source: "60m"},
		{a: asset.Spot, pair: spotTradablePair, interval: kline.TwelveHour, source: "4h"},
		{a: asset.Spot, pair: spotTradablePair, interval: kline.ThreeDay, source: "1d"},
		{a: asset.Spot, pair: spotTradablePair, interval: kline.TwoWeek, source: "1W"},
		{a: asset.Spot, pair: spotTradablePair, interval: kline.ThreeMonth, source: "1M"},
		{a: asset.Futures, pair: futuresTradablePair, interval: kline.ThreeMin, source: "Min1"},
		{a: asset.Futures, pair: futuresTradablePair, interval: kline.TenMin, source: "Min5"},
		{a: asset.Futures, pair: futuresTradablePair, interval: kline.TwoHour, source: "Min60"},
		{a: asset.Futures, pair: futuresTradablePair, interval: kline.SixHour, source: "Min60"},
		{a: asset.Futures, pair: futuresTradablePair, interval: kline.TwelveHour, source: "Hour4"},
		{a: asset.Futures, pair: futuresTradablePair, interval: kline.ThreeDay, source: "Day1"},
		{a: asset.Futures, pair: futuresTradablePair, interval: kline.TwoWeek, source: "Week1"},
		{a: asset.Futures, pair: futuresTradablePair, interval: kline.ThreeMonth, source: "Month1"},
	}
}

// candleIntervals records the interval each candle request asks for, serving the venue's replies for a window without
// candles so that no interval needs recorded candles
type candleIntervals struct {
	mu        sync.Mutex
	requested []string
}

func (c *candleIntervals) handler(t *testing.T) http.HandlerFunc {
	t.Helper()
	serveContracts := futuresHandler(t, futuresContractsRoute)
	return func(w http.ResponseWriter, r *http.Request) {
		var reply string
		switch r.URL.Path {
		case "/api/v3/klines":
			reply = `[]`
		case "/api/v1/contract/kline/BTC_USDT":
			reply = `{"success":true,"code":0,"data":` + futuresNoCandlesReply + `}`
		default:
			serveContracts(w, r)
			return
		}
		c.mu.Lock()
		c.requested = append(c.requested, r.URL.Query().Get("interval"))
		c.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(reply))
	}
}

func (c *candleIntervals) intervals() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.requested
}

// TestWithdrawCryptocurrencyFunds sends a crypto withdrawal through the current withdraw endpoint,
// which names the network netWork and carries the destination tag as memo.
func TestWithdrawCryptocurrencyFunds(t *testing.T) {
	t.Parallel()
	var got url.Values
	var path string
	ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
		path, got = r.URL.Path, r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"7213fea8e94b4a5593d507237e5a555b"}`))
	}, liveManipulatesOrders)
	_, err := ex.WithdrawCryptocurrencyFunds(t.Context(), &withdraw.Request{Exchange: ex.Name, Type: withdraw.Crypto})
	assert.Error(t, err, "an invalid withdrawal request should be rejected before it is sent")
	if !mockTests {
		// A negative amount keeps a live run from moving funds: the request is refused on its amount alone.
		_, err := ex.WithdrawCryptocurrencyFunds(t.Context(), &withdraw.Request{
			Exchange: ex.Name,
			Currency: currency.BTC,
			Amount:   -0.1,
			Type:     withdraw.Crypto,
			Crypto:   withdraw.CryptoRequest{Address: core.BitcoinDonationAddress, Chain: "BTC"},
		})
		assert.ErrorContains(t, err, withdraw.ErrStrAmountMustBeGreaterThanZero, "a negative withdrawal should be refused on its amount")
		return
	}
	resp, err := ex.WithdrawCryptocurrencyFunds(t.Context(), &withdraw.Request{
		Exchange:      ex.Name,
		Currency:      currency.USDT,
		Amount:        12.5,
		Type:          withdraw.Crypto,
		ClientOrderID: "w1",
		Description:   "rent",
		Crypto:        withdraw.CryptoRequest{Address: "TXYZ", AddressTag: "42", Chain: "TRX"},
	})
	require.NoError(t, err, "WithdrawCryptocurrencyFunds must not error")
	assert.Equal(t, "7213fea8e94b4a5593d507237e5a555b", resp.ID, "ID should be the withdrawal id the venue returned")
	assert.True(t, strings.HasSuffix(path, "/capital/withdraw"), "the withdrawal should go to the current withdraw endpoint")
	for _, key := range []string{"signature", "timestamp", "recvWindow"} {
		got.Del(key)
	}
	assert.Equal(t, url.Values{
		"coin":            {"USDT"},
		"address":         {"TXYZ"},
		"amount":          {"12.5"},
		"netWork":         {"TRX"},
		"memo":            {"42"},
		"withdrawOrderId": {"w1"},
		"remark":          {"rent"},
	}, got, "the withdrawal should carry the request's fields and no other, neither a contract address nor the legacy network parameter")
}

// TestGetAvailableTransferChains lists a currency's withdraw networks by their netWork value, the one
// the withdraw endpoint takes, rather than the display name in network.
func TestGetAvailableTransferChains(t *testing.T) {
	t.Parallel()
	ex := testExchangeFor(t, jsonHandler(t, map[string]string{
		"capital/config/getall": `[{"coin":"USDT","name":"TetherUS","networkList":[` +
			`{"coin":"USDT","network":"Tron(TRC20)","netWork":"TRX"},{"coin":"USDT","network":"Ethereum(ERC20)","netWork":"ETH"}]},` +
			`{"coin":"USDTX","name":"Other","networkList":[{"coin":"USDTX","network":"BNB Smart Chain(BEP20)","netWork":"BSC"}]}]`,
	}), liveReadOnly)
	chains, err := ex.GetAvailableTransferChains(t.Context(), currency.NewCode("usdt"))
	require.NoError(t, err, "GetAvailableTransferChains must not error")
	if mockTests {
		assert.Equal(t, []string{"TRX", "ETH"}, chains, "the chains should be the netWork values of the matching coin only")
	} else {
		assert.NotEmpty(t, chains, "USDT should have withdraw networks")
		for _, chain := range chains {
			assert.NotContains(t, chain, "(", "a chain should be the netWork identifier, not the display name")
		}
	}

	chains, err = ex.GetAvailableTransferChains(t.Context(), currency.NewCode("NOPE"))
	require.NoError(t, err, "GetAvailableTransferChains must not error for an unlisted coin")
	assert.Empty(t, chains, "an unlisted coin should have no chains")

	_, err = ex.GetAvailableTransferChains(t.Context(), currency.EMPTYCODE)
	assert.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "an empty currency should be rejected")
}

// TestAverageExecutedPrice pins the average fill derivation: cummulativeQuoteQty over executedQty, with
// a zero for an unfilled order rather than a divide by zero.
func TestAverageExecutedPrice(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		o    *OrderDetail
		want float64
	}{
		{"filled market order", &OrderDetail{ExecutedQty: 32.69, CummulativeQuoteQty: 5.72522853}, 0.175137},
		{"partial fill", &OrderDetail{ExecutedQty: 2, CummulativeQuoteQty: 0.34}, 0.17},
		{"unfilled order", &OrderDetail{ExecutedQty: 0, CummulativeQuoteQty: 0}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.InDelta(t, tc.want, averageExecutedPrice(tc.o), 1e-6, "average executed price mismatch")
		})
	}
}

// TestCandlesFromCandlestick asserts a candle is stamped with its open time, not its close time. The
// exchange sends [openTime, o, h, l, c, volume, closeTime, quoteVolume]; stamping the candle with the
// close time shifted every candle forward by one interval.
func TestCandlesFromCandlestick(t *testing.T) {
	t.Parallel()
	var c CandlestickData
	require.NoError(t, json.Unmarshal([]byte(`[1767056100000,"87231.15","87269.54","87231.12","87250.54","17.48934453",1767056400000,"1525897.53"]`), &c))
	got := candlesFromCandlestick([]*CandlestickData{&c})
	require.Len(t, got, 1, "one candle must be produced")
	assert.Equal(t, time.UnixMilli(1767056100000), got[0].Time, "candle time should be the open time")
	assert.NotEqual(t, time.UnixMilli(1767056400000), got[0].Time, "candle time should not be the close time")
	assert.Equal(t, 87231.15, got[0].Open, "Open should be correct")
	assert.Equal(t, 87250.54, got[0].Close, "Close should be correct")
	assert.Equal(t, 87269.54, got[0].High, "High should be correct")
	assert.Equal(t, 87231.12, got[0].Low, "Low should be correct")
	assert.Equal(t, 17.48934453, got[0].Volume, "Volume should be the base volume")
}

// TestUpdateTickersResolvesConcatenatedSymbol asserts the 24h ticker symbol is resolved against the
// known pairs rather than split naively. METALUSDT is present in the recorded 24h response and splits
// to MET/ALUSDT under a naive parser; with the pair catalogued it must resolve to METAL/USDT.
func TestUpdateTickersResolvesConcatenatedSymbol(t *testing.T) {
	metal := currency.NewPair(currency.NewCode("METAL"), currency.USDT)
	origAvailable, err := e.GetAvailablePairs(asset.Spot)
	require.NoError(t, err, "GetAvailablePairs must not error")
	origEnabled, err := e.GetEnabledPairs(asset.Spot)
	require.NoError(t, err, "GetEnabledPairs must not error")
	t.Cleanup(func() {
		require.NoError(t, e.CurrencyPairs.StorePairs(asset.Spot, origAvailable, false), "restoring available pairs must not error")
		require.NoError(t, e.CurrencyPairs.StorePairs(asset.Spot, origEnabled, true), "restoring enabled pairs must not error")
	})
	available := origAvailable
	if !available.Contains(metal, true) {
		available = append(available, metal)
	}
	require.NoError(t, e.CurrencyPairs.StorePairs(asset.Spot, available, false), "StorePairs must not error")

	require.NoError(t, e.UpdateTickers(t.Context(), asset.Spot), "UpdateTickers must not error")

	tick, err := ticker.GetTicker(e.Name, metal, asset.Spot)
	require.NoError(t, err, "METALUSDT must resolve to METAL/USDT, not a mis-split")
	assert.Equal(t, currency.NewCode("METAL"), tick.Pair.Base, "base should be METAL")
	assert.Equal(t, currency.USDT, tick.Pair.Quote, "quote should be USDT")
}

//nolint:tparallel // the cases share e, which stores the futures contracts it reads, so they run in order
func TestFetchTradablePairs(t *testing.T) {
	t.Parallel()
	// The cases share e, which stores the futures contracts it reads, so each also checks that a call keeps nothing from the last
	for k, v := range assetsAndErrors {
		t.Run(k.String(), func(t *testing.T) {
			result, err := e.FetchTradablePairs(t.Context(), k)
			require.ErrorIs(t, err, v)
			if v == nil {
				assert.NotNil(t, result)
			}
			if k == asset.Spot && mockTests {
				require.NotEmpty(t, result, "the permitted spot symbols must remain")
				// BTCUSDT carries isSpotTradingAllowed:false in the fixture, so it must be filtered out
				// even though its status is 1 like every other symbol.
				assert.False(t, result.Contains(currency.NewBTCUSDT(), false),
					"a symbol the venue does not allow for spot trading should be excluded from the tradable pairs")
			}
			if k == asset.Futures {
				if mockTests {
					// HOOKED_USDT is listed with apiAllowed:false in the fixture: it trades on the website only
					exp := currency.Pairs{futuresTradablePair, currency.NewPairWithDelimiter("ETH", "USDT", currency.UnderscoreDelimiter), futuresInversePair}
					assert.Equal(t, exp, result, "the contracts open to API trading should be tradable")
				} else {
					assert.True(t, result.Contains(futuresTradablePair, true), "a linear contract should be tradable")
					assert.True(t, result.Contains(futuresInversePair, true), "an inverse contract should be tradable")
				}
			}
		})
	}
}

func TestUpdateTicker(t *testing.T) {
	t.Parallel()
	_, err := e.UpdateTicker(t.Context(), spotTradablePair, asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	_, err = e.UpdateTicker(t.Context(), currency.EMPTYPAIR, asset.Spot)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	result, err := e.UpdateTicker(t.Context(), spotTradablePair, asset.Spot)
	require.NoError(t, err)
	assert.NotNil(t, result)

	_, err = e.UpdateTicker(t.Context(), spotTradablePair, asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	ex := newIsolatedTestExchange(t)
	// A linear contract's base volume and open interest are its contracts times their size; an inverse contract's base
	// volume is its turnover, and its quote volume and open interest are its contracts times their size
	exp := map[currency.Pair]*ticker.Price{
		futuresTradablePair: {
			Last:         80563,
			High:         82032.7,
			Low:          80409.4,
			Bid:          80563,
			Ask:          80563.1,
			BaseVolume:   36384.836500000005,
			QuoteVolume:  2955827156.60217,
			OpenInterest: 48989.418000000005,
			MarkPrice:    80564.6,
			IndexPrice:   80602.6,
			Pair:         futuresTradablePair,
			ExchangeName: ex.Name,
			AssetType:    asset.Futures,
			LastUpdated:  time.UnixMilli(1792843033884),
		},
		futuresInversePair: {
			Last:         80467.9,
			High:         81923.7,
			Low:          80331.9,
			Bid:          80467.8,
			Ask:          80467.9,
			BaseVolume:   134.1655007433945,
			QuoteVolume:  10871000,
			OpenInterest: 172493300,
			MarkPrice:    80468,
			IndexPrice:   80499.4,
			Pair:         futuresInversePair,
			ExchangeName: ex.Name,
			AssetType:    asset.Futures,
			LastUpdated:  time.UnixMilli(1792843034088),
		},
	}
	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for _, p := range []currency.Pair{futuresTradablePair, futuresInversePair} {
		t.Run(p.String(), func(t *testing.T) {
			result, err = ex.UpdateTicker(t.Context(), p, asset.Futures)
			require.NoErrorf(t, err, "UpdateTicker must not error for %s", p)
			if mockTests {
				assert.Equalf(t, exp[p], result, "the %s ticker should be mapped", p)
				return
			}
			assert.Truef(t, result.Pair.Equal(p), "the %s ticker should carry its pair", p)
			assert.Positivef(t, result.Last, "the %s ticker should carry the last price", p)
			assert.Positivef(t, result.BaseVolume, "the %s ticker should carry its base volume", p)
			assert.Positivef(t, result.QuoteVolume, "the %s ticker should carry its quote volume", p)
			assert.Positivef(t, result.OpenInterest, "the %s ticker should carry its open interest", p)
			assert.Positivef(t, result.MarkPrice, "the %s ticker should carry its mark price", p)
			assert.Positivef(t, result.IndexPrice, "the %s ticker should carry its index price", p)
		})
	}

	btcUSDC := currency.NewPairWithDelimiter("BTC", "USDC", currency.UnderscoreDelimiter)
	ethUSDT := currency.NewPairWithDelimiter("ETH", "USDT", currency.UnderscoreDelimiter)
	listed := func(data string) string { return `{"success":true,"code":0,"data":` + data + `}` }
	btcUSDTTicker := `{"contractId":10,"symbol":"BTC_USDT","lastPrice":59859.1,"holdVol":639956119,"volume24":528827621,"timestamp":1795806950938}`
	ethUSDTTicker := `{"contractId":11,"symbol":"ETH_USDT","lastPrice":1670.51,"holdVol":42638052,"volume24":59406474,"timestamp":1795806950938}`
	btcUSDCTicker := `{"contractId":1104,"symbol":"BTC_USDC","lastPrice":59798.5,"bid1":59798.5,"ask1":59798.5,"holdVol":30817658,"volume24":11420803,"timestamp":1795806951058}`
	refusal := `{"success":false,"code":510,"message":"Endpoint rate limit exceeded. Resource: /api/v1/contract/ticker; scope: IP"}`
	catalogue := strings.TrimSuffix(futuresContractsReply, "]") +
		`,{"symbol":"BTC_USDC","baseCoin":"BTC","quoteCoin":"USDC","settleCoin":"USDC","contractSize":0.0001,"state":0,"apiAllowed":true}]`
	// A ticker stored before each case shows a failed update that writes over it or returns it
	for _, tc := range []struct {
		name   string
		pair   currency.Pair
		symbol string
		// status is the HTTP status answering the ticker read, zero standing for http.StatusOK
		status int
		reply  string
		// catalogueRefused has the venue refuse the contract catalogue in its reply
		catalogueRefused bool
		// reads counts the contract catalogue reads
		reads   int32
		err     error
		mention string
	}{
		{name: "the ticker read refused in the venue's reply", pair: futuresTradablePair, symbol: "BTC_USDT", reply: refusal, err: errFuturesRequestFailed, mention: "510"},
		{name: "the ticker read refused by status", pair: futuresTradablePair, symbol: "BTC_USDT", status: http.StatusTeapot, reply: "refused", err: request.ErrBadStatus, mention: "418"},
		{name: "a reply without a ticker", pair: futuresTradablePair, symbol: "BTC_USDT", reply: listed("null"), err: ticker.ErrTickerNotFound, mention: "BTC_USDT"},
		{name: "a reply listing no ticker", pair: futuresTradablePair, symbol: "BTC_USDT", reply: listed("[]"), err: ticker.ErrTickerNotFound, mention: "BTC_USDT"},
		{name: "a reply listing a null ticker", pair: futuresTradablePair, symbol: "BTC_USDT", reply: listed("[null]"), err: ticker.ErrTickerNotFound, mention: "BTC_USDT"},
		{name: "a reply listing the contract's ticker and another", pair: futuresTradablePair, symbol: "BTC_USDT", reply: listed("[" + btcUSDTTicker + "," + ethUSDTTicker + "]"), err: ticker.ErrTickerNotFound, mention: "BTC_USDT"},
		{name: "a reply listing another contract's ticker and the contract's", pair: futuresTradablePair, symbol: "BTC_USDT", reply: listed("[" + ethUSDTTicker + "," + btcUSDTTicker + "]"), err: ticker.ErrTickerNotFound, mention: "BTC_USDT"},
		{name: "a reply for another contract", pair: futuresTradablePair, symbol: "BTC_USDT", reply: listed(ethUSDTTicker), err: ticker.ErrTickerNotFound, mention: "BTC_USDT"},
		{name: "a reply for the contract with its currencies swapped", pair: futuresTradablePair, symbol: "BTC_USDT", reply: listed(strings.Replace(btcUSDTTicker, `"symbol":"BTC_USDT"`, `"symbol":"USDT_BTC"`, 1)), err: ticker.ErrTickerNotFound, mention: "BTC_USDT"},
		{name: "a reply for another contract of the same base currency", pair: futuresTradablePair, symbol: "BTC_USDT", reply: listed(strings.Replace(btcUSDCTicker, `"bid1":59798.5,"ask1":59798.5,`, "", 1)), err: ticker.ErrTickerNotFound, mention: "BTC_USDT"},
		{name: "a reply for a contract whose symbol starts with the one asked for", pair: futuresInversePair, symbol: "BTC_USD", reply: listed(btcUSDTTicker), err: ticker.ErrTickerNotFound, mention: "BTC_USD"},
		{name: "a reply without a symbol", pair: futuresTradablePair, symbol: "BTC_USDT", reply: listed(strings.Replace(btcUSDTTicker, `"symbol":"BTC_USDT"`, `"symbol":""`, 1)), err: ticker.ErrTickerNotFound, mention: "BTC_USDT"},
		{name: "the contract catalogue read refused", pair: futuresTradablePair, symbol: "BTC_USDT", reply: listed(btcUSDTTicker), catalogueRefused: true, reads: 1, err: errFuturesRequestFailed, mention: "510"},
		{name: "a contract the catalogue leaves out", pair: ethUSDT, symbol: "ETH_USDT", reply: listed(ethUSDTTicker), reads: 1, err: errContractNotFound, mention: "ETH_USDT"},
		{name: "a quote with an equal bid and ask", pair: btcUSDC, symbol: "BTC_USDC", reply: listed(btcUSDCTicker), reads: 1, err: ticker.ErrBidEqualsAsk, mention: "BTC_USDC"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			details := futuresHandler(t, futuresRoute{method: http.MethodGet, path: "contract/detail/country", data: catalogue})
			var tickerReads atomic.Int32
			venue, reads := countCatalogueReads(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/api/v1/contract/ticker":
					tickerReads.Add(1)
					assert.Equal(t, http.MethodGet, r.Method, "the ticker should be read with a GET")
					assert.Equal(t, "symbol="+tc.symbol, r.URL.RawQuery, "the ticker should be read for the contract asked for")
					if tc.status != 0 {
						http.Error(w, tc.reply, tc.status)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(tc.reply))
				case tc.catalogueRefused && r.URL.Path == "/api/v1/contract/detail/country":
					assert.Equal(t, http.MethodGet, r.Method, "the contract catalogue should be read with a GET")
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"success":false,"code":510,"message":"Requests are too frequent, please try again later"}`))
				default:
					details(w, r)
				}
			})
			ex := newPrivateTestExchange(t, venue)
			ex.Name = t.Name()
			require.NoError(t, ticker.ProcessTicker(&ticker.Price{Pair: tc.pair, ExchangeName: ex.Name, AssetType: asset.Futures, Last: 42, LastUpdated: time.UnixMilli(1795806950000)}), "ProcessTicker must not error")
			stored, err := ticker.GetTicker(ex.Name, tc.pair, asset.Futures)
			require.NoError(t, err, "GetTicker must not error for the ticker stored")
			result, err := ex.UpdateTicker(t.Context(), tc.pair, asset.Futures)
			if assert.ErrorIs(t, err, tc.err, "UpdateTicker should return the error expected") {
				assert.ErrorContains(t, err, tc.mention, "the error should carry the refusal or the contract")
			}
			assert.Nil(t, result, "no ticker should be returned with an error")
			assert.EqualValues(t, 1, tickerReads.Load(), "the ticker should be read once")
			assert.Equal(t, tc.reads, reads.Load(), "the contract catalogue should be read only once the ticker is the contract's")
			kept, err := ticker.GetTicker(ex.Name, tc.pair, asset.Futures)
			if assert.NoError(t, err, "GetTicker should not error for the ticker stored") {
				assert.Equal(t, stored, kept, "the ticker stored should be left as it was")
			}
		})
	}

	t.Run("a contract asked for outside the venue's format", func(t *testing.T) {
		t.Parallel()
		pair := currency.NewPairWithDelimiter("btc", "usdt", currency.DashDelimiter)
		ex := newPrivateTestExchange(t, futuresHandler(t,
			futuresRoute{method: http.MethodGet, path: "contract/ticker", query: "symbol=BTC_USDT", data: btcUSDTTicker},
			futuresRoute{method: http.MethodGet, path: "contract/detail/country", data: catalogue},
		))
		ex.Name = t.Name()
		result, err := ex.UpdateTicker(t.Context(), pair, asset.Futures)
		require.NoError(t, err, "UpdateTicker must not error for a pair outside the venue's format")
		require.NotNil(t, result, "UpdateTicker must return the ticker")
		assert.Equal(t, 59859.1, result.Last, "the contract's ticker should be returned")
		assert.Equal(t, pair.String(), result.Pair.String(), "the ticker should carry the pair asked for")
		stored, err := ticker.GetTicker(ex.Name, pair, asset.Futures)
		if assert.NoError(t, err, "GetTicker should not error for the pair asked for") {
			assert.Equal(t, result, stored, "the ticker returned should be the one stored")
		}
	})

	t.Run("an empty futures pair", func(t *testing.T) {
		t.Parallel()
		handler, requests := countRequests(futuresHandler(t))
		ex := newPrivateTestExchange(t, handler)
		result, err := ex.UpdateTicker(t.Context(), currency.EMPTYPAIR, asset.Futures)
		assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "UpdateTicker should refuse an empty pair")
		assert.Nil(t, result, "no ticker should be returned with an error")
		assert.Zero(t, requests.Load(), "the venue should not be asked for a ticker")
	})
}

func TestUpdateTickers(t *testing.T) {
	t.Parallel()
	// The cases share e, which stores the tickers and futures contracts it reads, so they run in order
	for k, v := range assetsAndErrors {
		t.Run(k.String(), func(t *testing.T) {
			err := e.UpdateTickers(t.Context(), k)
			require.ErrorIs(t, err, v)
		})
	}
	ex := newIsolatedTestExchange(t)
	require.NoError(t, ex.UpdateTickers(t.Context(), asset.Futures), "UpdateTickers must not error for futures")
	exp := map[currency.Pair]*ticker.Price{
		futuresTradablePair: {
			Last:         80563,
			High:         82032.7,
			Low:          80409.4,
			Bid:          80563,
			Ask:          80563.1,
			BaseVolume:   36395.3187,
			QuoteVolume:  2956671651.56431,
			OpenInterest: 49021.712400000004,
			MarkPrice:    80564.1,
			IndexPrice:   80602.7,
			Pair:         futuresTradablePair,
			ExchangeName: ex.Name,
			AssetType:    asset.Futures,
			LastUpdated:  time.UnixMilli(1792843113905),
		},
		futuresInversePair: {
			Last:         80467.8,
			High:         81923.7,
			Low:          80331.9,
			Bid:          80467.8,
			Ask:          80467.9,
			BaseVolume:   134.1779280668535,
			QuoteVolume:  10872000,
			OpenInterest: 172493300,
			MarkPrice:    80467.8,
			IndexPrice:   80494,
			Pair:         futuresInversePair,
			ExchangeName: ex.Name,
			AssetType:    asset.Futures,
			LastUpdated:  time.UnixMilli(1792843114110),
		},
	}
	for _, p := range []currency.Pair{futuresTradablePair, futuresInversePair} {
		t.Run(p.String(), func(t *testing.T) {
			t.Parallel()
			result, err := ticker.GetTicker(ex.Name, p, asset.Futures)
			require.NoErrorf(t, err, "GetTicker must not error for %s", p)
			if mockTests {
				assert.Equalf(t, exp[p], result, "the %s ticker should be stored", p)
				return
			}
			assert.Positivef(t, result.Last, "the %s ticker should carry the last price", p)
			assert.Positivef(t, result.OpenInterest, "the %s ticker should carry its open interest", p)
		})
	}

	// MEXC lists tickers for contracts its catalogue leaves out, such as TON_USDT and STETH_USDT, and for contracts closed
	// to API trading, such as FIONA_USDT. A null entry is skipped, and BTC_USDC's equal bid and ask make the ticker store
	// refuse it
	listed := `[{"contractId":77,"symbol":"BTC_USD","lastPrice":59792.8,"holdVol":2364759,"volume24":422315,"timestamp":1795806951097},` +
		`{"contractId":1774,"symbol":"TON_USDT","lastPrice":0,"holdVol":0,"volume24":0,"timestamp":1795806949775},null,` +
		`{"contractId":11,"symbol":"ETH_USDT","lastPrice":1670.51,"holdVol":42638052,"volume24":59406474,"timestamp":1795806950938},` +
		`{"contractId":10,"symbol":"BTC_USDT","lastPrice":59859.1,"holdVol":639956119,"volume24":528827621,"timestamp":1795806950938},` +
		`{"contractId":1104,"symbol":"BTC_USDC","lastPrice":59798.5,"bid1":59798.5,"ask1":59798.5,"holdVol":30817658,"volume24":11420803,"timestamp":1795806951058},` +
		`{"contractId":78,"symbol":"ETH_USD","lastPrice":1668.53,"holdVol":16956407,"volume24":2561949,"timestamp":1795806951162},` +
		`{"contractId":2595,"symbol":"FIONA_USDT","lastPrice":0.00105,"holdVol":3071464,"volume24":11073417,"timestamp":1795806951066},` +
		`{"contractId":1450,"symbol":"STETH_USDT","lastPrice":0,"holdVol":0,"volume24":0,"timestamp":1795830075805}]`
	// By the second poll BTC_USD and ETH_USD have traded at other prices, and ETH_USDT is quoted later at the same price
	listedLater := strings.NewReplacer(
		`"lastPrice":59792.8`, `"lastPrice":60109`,
		`"timestamp":1795806951097`, `"timestamp":1795830074108`,
		`"volume24":59406474,"timestamp":1795806950938`, `"volume24":59406474,"timestamp":1795830073953`,
		`"lastPrice":1668.53`, `"lastPrice":1666.72`,
		`"timestamp":1795806951162`, `"timestamp":1795830074169`,
	).Replace(listed)
	listRefusal := `{"success":false,"code":510,"message":"Endpoint rate limit exceeded. Resource: /api/v1/contract/ticker; scope: IP"}`
	catalogue := strings.TrimSuffix(futuresContractsReply, "]") +
		`,{"symbol":"ETH_USDT","baseCoin":"ETH","quoteCoin":"USDT","settleCoin":"USDT","contractSize":0.01,"state":0,"apiAllowed":true}` +
		`,{"symbol":"BTC_USDC","baseCoin":"BTC","quoteCoin":"USDC","settleCoin":"USDC","contractSize":0.0001,"state":0,"apiAllowed":true}` +
		`,{"symbol":"ETH_USD","baseCoin":"ETH","quoteCoin":"USD","settleCoin":"ETH","contractSize":10,"state":0,"apiAllowed":true}` +
		`,{"symbol":"FIONA_USDT","baseCoin":"FIONA","quoteCoin":"USDT","settleCoin":"USDT","contractSize":10,"state":0,"apiAllowed":false}]`
	ethUSDT := currency.NewPairWithDelimiter("ETH", "USDT", currency.UnderscoreDelimiter)
	btcUSDC := currency.NewPairWithDelimiter("BTC", "USDC", currency.UnderscoreDelimiter)
	ethUSD := currency.NewPairWithDelimiter("ETH", "USD", currency.UnderscoreDelimiter)
	tonUSDT := currency.NewPairWithDelimiter("TON", "USDT", currency.UnderscoreDelimiter)
	stethUSDT := currency.NewPairWithDelimiter("STETH", "USDT", currency.UnderscoreDelimiter)
	listedPairs := currency.Pairs{
		futuresInversePair, tonUSDT, ethUSDT, futuresTradablePair, btcUSDC, ethUSD,
		currency.NewPairWithDelimiter("FIONA", "USDT", currency.UnderscoreDelimiter), stethUSDT,
	}
	quotes := [2]map[currency.Pair]ticker.Price{
		{futuresInversePair: {Last: 59792.8, LastUpdated: time.UnixMilli(1795806951097)}, ethUSDT: {Last: 1670.51, LastUpdated: time.UnixMilli(1795806950938)}, ethUSD: {Last: 1668.53, LastUpdated: time.UnixMilli(1795806951162)}},
		{futuresInversePair: {Last: 60109, LastUpdated: time.UnixMilli(1795830074108)}, ethUSDT: {Last: 1670.51, LastUpdated: time.UnixMilli(1795830073953)}, ethUSD: {Last: 1666.72, LastUpdated: time.UnixMilli(1795830074169)}},
	}
	for _, tc := range []struct {
		name    string
		held    currency.Pairs
		enabled currency.Pairs
		// dropped is a contract no longer held whose ticker was stored before
		dropped currency.Pair
		// refused has the venue refuse every catalogue read
		refused bool
		// refusedTickers is the status with which the venue refuses each poll's ticker list read, http.StatusOK being its
		// refusal in the reply and zero an answer: a refused poll returns the refusal and leaves the tickers stored before
		// it as they were
		refusedTickers [2]int
		// reads counts the catalogue reads by the end of each poll
		reads [2]int32
		// err is the error each poll whose ticker list read is answered returns, carrying each of mentions
		err      error
		mentions []string
		// stored holds the contracts whose tickers carry the quotes of the last poll answered
		stored currency.Pairs
	}{
		{name: "contracts listed but not held", held: currency.Pairs{futuresInversePair, ethUSDT}, enabled: currency.Pairs{futuresInversePair, ethUSDT}, reads: [2]int32{1, 1}, stored: currency.Pairs{futuresInversePair, ethUSDT}},
		{name: "no contracts held", held: currency.Pairs{}, enabled: currency.Pairs{}},
		{name: "a contract held but not enabled and one enabled but not held", held: currency.Pairs{futuresInversePair, ethUSDT}, enabled: currency.Pairs{futuresInversePair, btcUSDC}, reads: [2]int32{1, 1}, stored: currency.Pairs{futuresInversePair, ethUSDT}},
		{name: "a contract no longer held with its ticker stored", held: currency.Pairs{futuresInversePair}, enabled: currency.Pairs{futuresInversePair}, dropped: ethUSD, reads: [2]int32{1, 1}, stored: currency.Pairs{futuresInversePair}},
		{name: "contracts held which the catalogue leaves out", held: currency.Pairs{futuresInversePair, tonUSDT, ethUSDT, stethUSDT}, enabled: currency.Pairs{futuresInversePair, tonUSDT, ethUSDT, stethUSDT}, reads: [2]int32{1, 2}, err: errContractNotFound, mentions: []string{"TON_USDT", "STETH_USDT"}, stored: currency.Pairs{futuresInversePair, ethUSDT}},
		{name: "a held contract quoted with an equal bid and ask", held: currency.Pairs{futuresInversePair, btcUSDC}, enabled: currency.Pairs{futuresInversePair, btcUSDC}, reads: [2]int32{1, 1}, err: ticker.ErrBidEqualsAsk, mentions: []string{"BTC_USDC"}, stored: currency.Pairs{futuresInversePair}},
		{name: "the only held contract quoted with an equal bid and ask", held: currency.Pairs{btcUSDC}, enabled: currency.Pairs{btcUSDC}, reads: [2]int32{1, 1}, err: ticker.ErrBidEqualsAsk, mentions: []string{"BTC_USDC"}},
		{name: "a held contract quoted with an equal bid and ask listed before another held contract", held: currency.Pairs{btcUSDC, ethUSD}, enabled: currency.Pairs{btcUSDC, ethUSD}, reads: [2]int32{1, 1}, err: ticker.ErrBidEqualsAsk, mentions: []string{"BTC_USDC"}, stored: currency.Pairs{ethUSD}},
		{name: "a contract the catalogue leaves out and one quoted with an equal bid and ask, listed before another held contract", held: currency.Pairs{tonUSDT, btcUSDC, ethUSD}, enabled: currency.Pairs{tonUSDT, btcUSDC, ethUSD}, reads: [2]int32{1, 2}, err: ticker.ErrBidEqualsAsk, mentions: []string{"TON_USDT", "BTC_USDC"}, stored: currency.Pairs{ethUSD}},
		{name: "a held contract quoted with an equal bid and ask listed before one the catalogue leaves out", held: currency.Pairs{btcUSDC, stethUSDT}, enabled: currency.Pairs{btcUSDC, stethUSDT}, reads: [2]int32{1, 2}, err: ticker.ErrBidEqualsAsk, mentions: []string{"BTC_USDC", "STETH_USDT"}},
		{name: "a held contract quoted with an equal bid and ask listed between two other held contracts", held: currency.Pairs{futuresInversePair, btcUSDC, ethUSD}, enabled: currency.Pairs{futuresInversePair, btcUSDC, ethUSD}, reads: [2]int32{1, 1}, err: ticker.ErrBidEqualsAsk, mentions: []string{"BTC_USDC"}, stored: currency.Pairs{futuresInversePair, ethUSD}},
		{name: "the catalogue read refused", held: currency.Pairs{futuresInversePair, ethUSDT}, enabled: currency.Pairs{futuresInversePair, ethUSDT}, refused: true, reads: [2]int32{1, 2}, err: request.ErrBadStatus, mentions: []string{"418"}},
		{name: "the ticker list read refused in the venue's reply", held: currency.Pairs{futuresInversePair, ethUSDT}, enabled: currency.Pairs{futuresInversePair, ethUSDT}, refusedTickers: [2]int{http.StatusOK, http.StatusOK}},
		{name: "the ticker list read refused by status", held: currency.Pairs{futuresInversePair, ethUSDT}, enabled: currency.Pairs{futuresInversePair, ethUSDT}, refusedTickers: [2]int{http.StatusTeapot, http.StatusTeapot}},
		{name: "the ticker list read refused in the venue's reply after a poll that stored tickers", held: currency.Pairs{futuresInversePair, ethUSDT}, enabled: currency.Pairs{futuresInversePair, ethUSDT}, refusedTickers: [2]int{0, http.StatusOK}, reads: [2]int32{1, 1}, stored: currency.Pairs{futuresInversePair, ethUSDT}},
		{name: "the ticker list read refused by status after a poll that stored tickers", held: currency.Pairs{futuresInversePair, ethUSDT}, enabled: currency.Pairs{futuresInversePair, ethUSDT}, refusedTickers: [2]int{0, http.StatusTeapot}, reads: [2]int32{1, 1}, stored: currency.Pairs{futuresInversePair, ethUSDT}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			first := futuresHandler(t,
				futuresRoute{method: http.MethodGet, path: "contract/ticker", data: listed},
				futuresRoute{method: http.MethodGet, path: "contract/detail/country", data: catalogue},
			)
			later := futuresHandler(t, futuresRoute{method: http.MethodGet, path: "contract/ticker", data: listedLater})
			var polls atomic.Int32
			venue, reads := countCatalogueReads(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/api/v1/contract/ticker" && r.URL.RawQuery != "":
					t.Errorf("the ticker list should be read whole, not for %s", r.URL.RawQuery)
					http.Error(w, "unexpected query", http.StatusBadRequest)
				case tc.refused && r.URL.Path == "/api/v1/contract/detail/country":
					http.Error(w, "refused", http.StatusTeapot)
				case r.URL.Path == "/api/v1/contract/ticker":
					read := polls.Add(1)
					switch status := tc.refusedTickers[min(read, 2)-1]; {
					case status == http.StatusOK:
						w.Header().Set("Content-Type", "application/json")
						_, _ = w.Write([]byte(listRefusal))
					case status != 0:
						http.Error(w, "refused", status)
					case read > 1:
						later(w, r)
					default:
						first(w, r)
					}
				default:
					first(w, r)
				}
			})
			ex := newPrivateTestExchange(t, venue)
			ex.Name = t.Name()
			require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, tc.held, false), "StorePairs must not error")
			require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, tc.enabled, true), "StorePairs must not error")
			var dropped *ticker.Price
			if !tc.dropped.IsEmpty() {
				require.NoError(t, ticker.ProcessTicker(&ticker.Price{Pair: tc.dropped, ExchangeName: ex.Name, AssetType: asset.Futures, Last: 1}), "ProcessTicker must not error")
				var err error
				dropped, err = ticker.GetTicker(ex.Name, tc.dropped, asset.Futures)
				require.NoError(t, err, "GetTicker must not error for the ticker stored")
			}
			kept := make(map[currency.Pair]*ticker.Price, len(tc.stored))
			for poll := range 2 {
				err := ex.UpdateTickers(t.Context(), asset.Futures)
				status := tc.refusedTickers[poll]
				switch {
				case status == http.StatusOK:
					if assert.ErrorIsf(t, err, errFuturesRequestFailed, "UpdateTickers should return the venue's refusal on poll %d", poll+1) {
						assert.ErrorContainsf(t, err, "510", "the error on poll %d should carry the venue's code", poll+1)
					}
				case status != 0:
					if assert.ErrorIsf(t, err, request.ErrBadStatus, "UpdateTickers should return the refusal by status on poll %d", poll+1) {
						assert.ErrorContainsf(t, err, strconv.Itoa(status), "the error on poll %d should carry the status", poll+1)
					}
				case tc.err == nil:
					assert.NoErrorf(t, err, "UpdateTickers should not error on poll %d", poll+1)
				default:
					if assert.ErrorIsf(t, err, tc.err, "UpdateTickers should return the error expected on poll %d", poll+1) {
						for _, text := range tc.mentions {
							assert.ErrorContainsf(t, err, text, "the error on poll %d should carry %s", poll+1, text)
						}
					}
				}
				assert.Equalf(t, int32(poll+1), polls.Load(), "the ticker list should be read once on each poll, by poll %d", poll+1)
				assert.Equalf(t, tc.reads[poll], reads.Load(), "the contract catalogue should be read only for contracts not yet read, by poll %d", poll+1)
				for _, p := range listedPairs {
					result, err := ticker.GetTicker(ex.Name, p, asset.Futures)
					switch {
					case tc.stored.Contains(p, true):
						if !assert.NoErrorf(t, err, "a ticker should be stored for %s on poll %d", p, poll+1) {
							continue
						}
						if status != 0 {
							assert.Equalf(t, kept[p], result, "the ticker stored for %s should be left as it was on poll %d, whose list read the venue refused", p, poll+1)
							continue
						}
						assert.Equalf(t, quotes[poll][p].Last, result.Last, "the %s ticker should carry poll %d's last price", p, poll+1)
						assert.Equalf(t, quotes[poll][p].LastUpdated.UnixMilli(), result.LastUpdated.UnixMilli(), "the %s ticker should carry the time of poll %d's quote", p, poll+1)
						kept[p] = result
					case p.Equal(tc.dropped):
						if assert.NoErrorf(t, err, "the ticker stored for %s should be kept on poll %d", p, poll+1) {
							assert.Equalf(t, dropped, result, "the ticker stored for %s should be left as it was on poll %d, as the exchange no longer holds it", p, poll+1)
						}
					case tc.held.Contains(p, true):
						assert.ErrorIsf(t, err, ticker.ErrTickerNotFound, "no ticker should be stored for %s on poll %d, held but failing on each poll", p, poll+1)
					default:
						assert.ErrorIsf(t, err, ticker.ErrTickerNotFound, "no ticker should be stored for %s on poll %d, which the exchange does not hold", p, poll+1)
					}
				}
			}
		})
	}
}

func TestUpdateOrderbook(t *testing.T) {
	t.Parallel()
	// The REST orderbook carries the venue's own timestamp and update id rather than being stamped with the local
	// clock. The depth payload decodes both, but they were never copied onto the book, so Process fell back to
	// time.Now() and a zero update id.
	t.Run("venue time is stamped", func(t *testing.T) {
		t.Parallel()
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"lastUpdateId":123456,"bids":[["20000","1"]],"asks":[["20001","2"]],"timestamp":1736409765000}`))
		}))
		btc := currency.NewBTCUSDT()
		require.NoError(t, e.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{btc}, false), "storing available pairs must not error")
		require.NoError(t, e.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{btc}, true), "storing enabled pairs must not error")

		ob, err := e.UpdateOrderbook(t.Context(), btc, asset.Spot)
		require.NoError(t, err, "UpdateOrderbook must not error")
		assert.Equal(t, int64(123456), ob.LastUpdateID, "LastUpdateID should be read from the venue response")
		assert.Equal(t, int64(1736409765000), ob.LastUpdated.UnixMilli(), "LastUpdated should be the venue timestamp, not the local clock")
	})

	_, err := e.UpdateOrderbook(t.Context(), spotTradablePair, asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	_, err = e.UpdateOrderbook(t.Context(), currency.EMPTYPAIR, asset.Spot)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	_, err = e.UpdateOrderbook(t.Context(), spotTradablePair, asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	result, err := e.UpdateOrderbook(t.Context(), spotTradablePair, asset.Spot)
	require.NoError(t, err)
	assert.NotNil(t, result)

	_, err = e.UpdateOrderbook(t.Context(), spotTradablePair, asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	ex := newIsolatedTestExchange(t)
	result, err = ex.UpdateOrderbook(t.Context(), futuresTradablePair, asset.Futures)
	require.NoError(t, err, "UpdateOrderbook must not error for futures")
	if !mockTests {
		require.NotEmpty(t, result.Bids, "the futures book must have bids")
		require.NotEmpty(t, result.Asks, "the futures book must have asks")
		assert.Positive(t, result.LastUpdateID, "the futures book should carry the venue's version")
		assert.False(t, result.LastUpdated.IsZero(), "the futures book should carry the venue's time")
		return
	}
	assert.False(t, result.InsertedAt.IsZero(), "the futures book should record when it was loaded")
	result.InsertedAt = time.Time{}
	// The book's amounts are in contracts, and it carries the venue's version and time
	exp := &orderbook.Book{
		Bids: orderbook.Levels{
			{Price: 80563.2, Amount: 10563, OrderCount: 5},
			{Price: 80563.1, Amount: 306, OrderCount: 1},
			{Price: 80563, Amount: 213, OrderCount: 2},
			{Price: 80562.9, Amount: 184, OrderCount: 1},
			{Price: 80562.8, Amount: 184, OrderCount: 1},
		},
		Asks: orderbook.Levels{
			{Price: 80563.3, Amount: 13502, OrderCount: 3},
			{Price: 80563.4, Amount: 184, OrderCount: 1},
			{Price: 80563.7, Amount: 184, OrderCount: 1},
			{Price: 80564.3, Amount: 306, OrderCount: 1},
			{Price: 80564.7, Amount: 306, OrderCount: 1},
		},
		Exchange:          ex.Name,
		Pair:              futuresTradablePair,
		Asset:             asset.Futures,
		LastUpdated:       time.UnixMilli(1792843031070),
		LastUpdateID:      42904904540,
		ValidateOrderbook: true,
		RestSnapshot:      true,
	}
	assert.Equal(t, exp, result, "the futures book should be loaded")
}

func TestGetHistoricCandles(t *testing.T) {
	t.Parallel()
	t.Run("failures", func(t *testing.T) {
		t.Parallel()
		for _, tc := range historicCandlesFailures() {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := testExchangeFor(t, tc.handler(t), liveUnavailable)
				if tc.setup != nil {
					tc.setup(t, ex)
				}
				start, end := futuresWindow()
				result, err := ex.GetHistoricCandles(t.Context(), tc.pair, tc.a, kline.OneHour, start, end)
				assert.ErrorIs(t, err, tc.err, "GetHistoricCandles should return why no candles were returned")
				assert.Nil(t, result, "no candles should be returned with an error")
			})
		}
	})
	t.Run("source intervals", func(t *testing.T) {
		t.Parallel()
		for _, tc := range candleSources() {
			t.Run(tc.a.String()+" "+tc.interval.Word(), func(t *testing.T) {
				t.Parallel()
				var venue candleIntervals
				ex := testExchangeFor(t, venue.handler(t), liveUnavailable)
				start, end := futuresWindow()
				_, err := ex.GetHistoricCandles(t.Context(), tc.pair, tc.a, tc.interval, start, end)
				require.ErrorIs(t, err, kline.ErrNoTimeSeriesDataToConvert, "GetHistoricCandles must return that the venue sent no candles")
				assert.Equal(t, []string{tc.source}, venue.intervals(), "GetHistoricCandles should request the interval the candles are built from")
			})
		}
	})
	startTime, endTime := recentWindow()
	_, err := e.GetHistoricCandles(t.Context(), currency.EMPTYPAIR, asset.Spot, kline.FiveMin, time.Time{}, time.Time{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	_, err = e.GetHistoricCandles(t.Context(), spotTradablePair, asset.Spot, kline.FifteenSecond, startTime, endTime)
	require.ErrorIs(t, err, kline.ErrCannotConstructInterval, "an interval no spot interval builds must be refused")

	_, err = e.GetHistoricCandles(t.Context(), spotTradablePair, asset.Spot, kline.FiveMin, endTime, startTime)
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	result, err := e.GetHistoricCandles(t.Context(), spotTradablePair, asset.Spot, kline.FiveMin, startTime, endTime)
	require.NoError(t, err)
	require.NotEmpty(t, result.Candles, "candles must be returned")
	for i := range result.Candles {
		assert.NotZerof(t, result.Candles[i].Open, "candle %d should carry real data, not zero padding over a dropped interval", i)
	}
	dashed := currency.NewPairWithDelimiter(spotTradablePair.Base.String(), spotTradablePair.Quote.String(), currency.DashDelimiter)
	fromDashed, err := e.GetHistoricCandles(t.Context(), dashed, asset.Spot, kline.FiveMin, startTime, endTime)
	require.NoError(t, err, "GetHistoricCandles must not error for a dashed spot pair")
	assert.Equal(t, result, fromDashed, "GetHistoricCandles should format a spot pair for the venue")

	// Ten minute and two hour spot candles are built from the venue's five minute and hourly ones over the window widened to
	// whole candles; the two hour window is moved back so that each of its candles has closed when run live.
	// The cases share e and result with the statements around them, so they run in order
	for _, tc := range []struct {
		interval, source kline.Interval
		start, end       time.Time
	}{
		{interval: kline.TenMin, source: kline.FiveMin, start: startTime, end: endTime},
		{interval: kline.TwoHour, source: kline.OneHour, start: startTime.Add(-2 * time.Hour), end: endTime.Add(-2 * time.Hour)},
	} {
		t.Run("spot "+tc.interval.Short(), func(t *testing.T) {
			req, err := e.GetKlineRequest(spotTradablePair, asset.Spot, tc.interval, tc.start, tc.end, false)
			require.NoErrorf(t, err, "GetKlineRequest must not error for %s", tc.interval.Short())
			source, err := e.GetHistoricCandles(t.Context(), spotTradablePair, asset.Spot, tc.source, req.Start, req.End)
			require.NoErrorf(t, err, "GetHistoricCandles must not error for %s spot candles", tc.source.Short())
			built, err := source.ConvertToNewInterval(tc.interval)
			require.NoErrorf(t, err, "ConvertToNewInterval must not error for %s", tc.interval.Short())
			result, err = e.GetHistoricCandles(t.Context(), spotTradablePair, asset.Spot, tc.interval, tc.start, tc.end)
			require.NoErrorf(t, err, "GetHistoricCandles must build %s spot candles", tc.interval.Short())
			assert.Equalf(t, built, result, "GetHistoricCandles should build %s spot candles", tc.interval.Short())
		})
	}

	_, err = e.GetHistoricCandles(t.Context(), spotTradablePair, asset.Options, kline.FiveMin, startTime, endTime)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	_, err = e.GetHistoricCandles(t.Context(), spotTradablePair, asset.Spot, kline.EightHour, startTime, endTime)
	require.ErrorIs(t, err, kline.ErrUnsupportedInterval, "the futures only eight hour interval must be refused for spot")

	start, end := futuresWindow()
	_, err = e.GetHistoricCandles(t.Context(), futuresTradablePair, asset.Futures, kline.FifteenSecond, start, end)
	require.ErrorIs(t, err, kline.ErrCannotConstructInterval, "an interval no futures interval builds must be refused")
	// Ten minute and two hour candles are built from the venue's five minute and hourly ones, from the start of the candle a
	// window starts in. The cases share e and result with the statements around them, so they run in order
	for _, tc := range []struct{ interval, source kline.Interval }{{kline.TenMin, kline.FiveMin}, {kline.TwoHour, kline.OneHour}} {
		t.Run("futures "+tc.interval.Short(), func(t *testing.T) {
			source, err := e.GetHistoricCandles(t.Context(), futuresTradablePair, asset.Futures, tc.source, start, end)
			require.NoErrorf(t, err, "GetHistoricCandles must not error for %s futures candles", tc.source.Short())
			built, err := source.ConvertToNewInterval(tc.interval)
			require.NoErrorf(t, err, "ConvertToNewInterval must not error for %s", tc.interval.Short())
			for _, window := range [][2]time.Time{{start, end}, {start.Add(time.Minute), end.Add(-time.Minute)}} {
				t.Run(window[0].UTC().Format("15:04")+" to "+window[1].UTC().Format("15:04"), func(t *testing.T) {
					result, err = e.GetHistoricCandles(t.Context(), futuresTradablePair, asset.Futures, tc.interval, window[0], window[1])
					require.NoErrorf(t, err, "GetHistoricCandles must build %s futures candles from %s to %s", tc.interval.Short(), window[0], window[1])
					assert.Equalf(t, built, result, "GetHistoricCandles should build %s futures candles from %s to %s", tc.interval.Short(), window[0], window[1])
				})
			}
		})
	}
	formatted, err := e.GetHistoricCandles(t.Context(), futuresTradablePair, asset.Futures, kline.OneHour, start, end)
	require.NoError(t, err, "GetHistoricCandles must not error for futures candles")
	result, err = e.GetHistoricCandles(t.Context(), currency.NewBTCUSDT(), asset.Futures, kline.OneHour, start, end)
	require.NoError(t, err, "GetHistoricCandles must not error for an unformatted futures pair")
	assert.Equal(t, formatted, result, "GetHistoricCandles should format a futures pair for the venue")
	// A linear contract's volume is its contracts times their size, and an inverse contract's is its turnover
	exp := map[currency.Pair]*kline.Item{
		futuresTradablePair: {
			Exchange: "MEXC",
			Pair:     futuresTradablePair,
			Asset:    asset.Futures,
			Interval: kline.OneHour,
			Candles: []kline.Candle{
				{Time: time.Unix(1792800000, 0), Open: 81159.9, High: 81188.2, Low: 80574.2, Close: 80588.3, Volume: 1649.9022},
				{Time: time.Unix(1792803600, 0), Open: 80588.3, High: 80935, Low: 80586.4, Close: 80898.9, Volume: 1000.6081},
				{Time: time.Unix(1792807200, 0), Open: 80898.9, High: 80965, Low: 80801.5, Close: 80963.4, Volume: 403.0439},
				{Time: time.Unix(1792810800, 0), Open: 80963.4, High: 81068.6, Low: 80811, Close: 80943.9, Volume: 567.5471},
				{Time: time.Unix(1792814400, 0), Open: 80943.9, High: 81069.4, Low: 80812, Close: 80857.2, Volume: 534.5322},
				{Time: time.Unix(1792818000, 0), Open: 80857.2, High: 80859.8, Low: 80681.7, Close: 80732.4, Volume: 736.3386},
			},
		},
		futuresInversePair: futuresInverseCandles(),
	}
	// The cases share e and result with the statements before them, so they run in order
	for _, p := range []currency.Pair{futuresTradablePair, futuresInversePair} {
		t.Run(p.String(), func(t *testing.T) {
			result, err = e.GetHistoricCandles(t.Context(), p, asset.Futures, kline.OneHour, start, end)
			require.NoErrorf(t, err, "GetHistoricCandles must not error for %s", p)
			if mockTests {
				assert.Equalf(t, exp[p], result, "the %s candles should be mapped", p)
				return
			}
			require.NotEmptyf(t, result.Candles, "candles must be returned for %s", p)
			for i := range result.Candles {
				assert.NotZerof(t, result.Candles[i].Open, "%s candle %d should carry real data", p, i)
				assert.Positivef(t, result.Candles[i].Volume, "%s candle %d should carry its base volume", p, i)
				assert.Falsef(t, result.Candles[i].Time.Before(start), "%s candle %d should not open before the window", p, i)
				assert.Truef(t, result.Candles[i].Time.Before(end), "%s candle %d should open before the window's end", p, i)
			}
		})
	}
}

func TestGetHistoricCandlesExtended(t *testing.T) {
	t.Parallel()
	t.Run("failures", func(t *testing.T) {
		t.Parallel()
		for _, tc := range historicCandlesFailures() {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := testExchangeFor(t, tc.handler(t), liveUnavailable)
				if tc.setup != nil {
					tc.setup(t, ex)
				}
				start, end := futuresWindow()
				result, err := ex.GetHistoricCandlesExtended(t.Context(), tc.pair, tc.a, kline.OneHour, start, end)
				assert.ErrorIs(t, err, tc.err, "GetHistoricCandlesExtended should return why no candles were returned")
				assert.Nil(t, result, "no candles should be returned with an error")
			})
		}
	})
	t.Run("source intervals", func(t *testing.T) {
		t.Parallel()
		for _, tc := range candleSources() {
			t.Run(tc.a.String()+" "+tc.interval.Word(), func(t *testing.T) {
				t.Parallel()
				var venue candleIntervals
				ex := testExchangeFor(t, venue.handler(t), liveUnavailable)
				start, end := futuresWindow()
				_, err := ex.GetHistoricCandlesExtended(t.Context(), tc.pair, tc.a, tc.interval, start, end)
				require.ErrorIs(t, err, kline.ErrNoTimeSeriesDataToConvert, "GetHistoricCandlesExtended must return that the venue sent no candles")
				assert.Equal(t, []string{tc.source}, venue.intervals(), "GetHistoricCandlesExtended should request the interval the candles are built from")
			})
		}
	})
	_, err := e.GetHistoricCandlesExtended(t.Context(), currency.EMPTYPAIR, asset.Spot, kline.FiveMin, time.Time{}, time.Time{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	startTime, endTime := recentWindow()
	_, err = e.GetHistoricCandlesExtended(t.Context(), spotTradablePair, asset.Spot, kline.FifteenSecond, startTime, endTime)
	require.ErrorIs(t, err, kline.ErrCannotConstructInterval, "an interval no spot interval builds must be refused")

	_, err = e.GetHistoricCandlesExtended(t.Context(), spotTradablePair, asset.Spot, kline.EightHour, startTime, endTime)
	require.ErrorIs(t, err, kline.ErrUnsupportedInterval, "the futures only eight hour interval must be refused for spot")

	_, err = e.GetHistoricCandlesExtended(t.Context(), spotTradablePair, asset.Options, kline.TenMin, startTime, endTime)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	result, err := e.GetHistoricCandlesExtended(t.Context(), spotTradablePair, asset.Spot, kline.FiveMin, startTime, endTime)
	require.NoError(t, err)
	assert.NotNil(t, result)
	dashed := currency.NewPairWithDelimiter(spotTradablePair.Base.String(), spotTradablePair.Quote.String(), currency.DashDelimiter)
	fromDashed, err := e.GetHistoricCandlesExtended(t.Context(), dashed, asset.Spot, kline.FiveMin, startTime, endTime)
	require.NoError(t, err, "GetHistoricCandlesExtended must not error for a dashed spot pair")
	assert.Equal(t, result.Candles, fromDashed.Candles, "GetHistoricCandlesExtended should format a spot pair for the venue")

	// The cases share e and result with the statements around them, so they run in order
	for _, tc := range []struct {
		interval   kline.Interval
		start, end time.Time
	}{
		{interval: kline.TenMin, start: startTime, end: endTime},
		{interval: kline.TwoHour, start: startTime.Add(-2 * time.Hour), end: endTime.Add(-2 * time.Hour)},
	} {
		t.Run("spot "+tc.interval.Short(), func(t *testing.T) {
			regular, err := e.GetHistoricCandles(t.Context(), spotTradablePair, asset.Spot, tc.interval, tc.start, tc.end)
			require.NoErrorf(t, err, "GetHistoricCandles must build %s spot candles", tc.interval.Short())
			result, err = e.GetHistoricCandlesExtended(t.Context(), spotTradablePair, asset.Spot, tc.interval, tc.start, tc.end)
			require.NoErrorf(t, err, "GetHistoricCandlesExtended must build %s spot candles", tc.interval.Short())
			assert.Equalf(t, regular, result, "GetHistoricCandlesExtended should build the %s spot candles GetHistoricCandles does", tc.interval.Short())
		})
	}

	_, err = e.GetHistoricCandlesExtended(t.Context(), spotTradablePair, asset.Options, kline.FiveMin, startTime, endTime)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	start, end := futuresWindow()
	// The cases share e and result with the statements around them, so they run in order
	for _, interval := range []kline.Interval{kline.TenMin, kline.TwoHour} {
		t.Run("futures "+interval.Short(), func(t *testing.T) {
			regular, err := e.GetHistoricCandles(t.Context(), futuresTradablePair, asset.Futures, interval, start, end)
			require.NoErrorf(t, err, "GetHistoricCandles must build %s futures candles", interval.Short())
			result, err = e.GetHistoricCandlesExtended(t.Context(), futuresTradablePair, asset.Futures, interval, start, end)
			require.NoErrorf(t, err, "GetHistoricCandlesExtended must build %s futures candles", interval.Short())
			assert.Equalf(t, regular, result, "GetHistoricCandlesExtended should build the %s futures candles GetHistoricCandles does", interval.Short())
		})
	}
	hourly, err := e.GetHistoricCandles(t.Context(), futuresTradablePair, asset.Futures, kline.OneHour, start, end)
	require.NoError(t, err, "GetHistoricCandles must not error for futures candles")
	result, err = e.GetHistoricCandlesExtended(t.Context(), currency.NewBTCUSDT(), asset.Futures, kline.OneHour, start, end)
	require.NoError(t, err, "GetHistoricCandlesExtended must not error for an unformatted futures pair")
	assert.Equal(t, hourly.Candles, result.Candles, "GetHistoricCandlesExtended should format a futures pair for the venue")
	result, err = e.GetHistoricCandlesExtended(t.Context(), futuresInversePair, asset.Futures, kline.OneHour, start, end)
	require.NoError(t, err, "GetHistoricCandlesExtended must not error for futures")
	if mockTests {
		assert.Equal(t, futuresInverseCandles(), result, "the futures candles should be mapped")
		return
	}
	require.NotEmpty(t, result.Candles, "futures candles must be returned")
	assert.False(t, result.Candles[0].Time.Before(start), "no futures candle should open before the window")
}

// TestKlineGlobalResultLimit pins the kline page size. MEXC's /api/v3/klines returns at most 500 rows
// however large a limit is requested, so a GlobalResultLimit of 1000 makes GetHistoricCandlesExtended
// size each range at 1000 candles, fill it half way, and zero-pad the remainder silently.
func TestKlineGlobalResultLimit(t *testing.T) {
	t.Parallel()
	assert.Equal(t, uint64(500), e.Features.Enabled.Kline.GlobalResultLimit, "MEXC klines return at most 500 rows, so the global result limit should be 500")
}

func TestGetServerTime(t *testing.T) {
	t.Parallel()
	sTime, err := e.GetServerTime(t.Context(), asset.Empty)
	require.NoError(t, err)
	assert.NotEmpty(t, sTime)

	sTime, err = e.GetServerTime(t.Context(), asset.Futures)
	require.NoError(t, err, "GetServerTime must not error for futures")
	if mockTests {
		assert.Equal(t, time.UnixMilli(1792843031176), sTime, "GetServerTime should return the futures API's time")
	} else {
		assert.False(t, sTime.IsZero(), "GetServerTime should return the futures API's time")
	}
}

func TestUpdateOrderExecutionLimits(t *testing.T) {
	t.Parallel()
	// Loads the PERCENT_PRICE_BY_SIDE band as ratios to the last price: a buy may be priced up to
	// lastPrice*(1+bidMultiplierUp) and a sell down to lastPrice*(1-askMultiplierDown).
	t.Run("percent price by side", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, jsonHandler(t, map[string]string{
			"exchangeInfo": `{"symbols":[{"symbol":"LIMBANDUSDT","status":"1","baseAsset":"LIMBAND","baseAssetPrecision":2,` +
				`"quoteAsset":"USDT","quotePrecision":4,"quoteAssetPrecision":4,"orderTypes":["LIMIT","MARKET"],"isSpotTradingAllowed":true,` +
				`"quoteAmountPrecision":"1","baseSizePrecision":"0","maxQuoteAmount":"2000000","quoteAmountPrecisionMarket":"1","maxQuoteAmountMarket":"100000",` +
				`"filters":[{"filterType":"PERCENT_PRICE_BY_SIDE","bidMultiplierUp":"0.2","askMultiplierDown":"0.1"}]},` +
				`{"symbol":"LIMNONEUSDT","status":"1","baseAsset":"LIMNONE","baseAssetPrecision":2,"quoteAsset":"USDT","quotePrecision":4,` +
				`"quoteAssetPrecision":4,"orderTypes":["LIMIT"],"isSpotTradingAllowed":true,"quoteAmountPrecision":"1","filters":[]}]}`,
		}), livePublic)
		require.NoError(t, ex.UpdateOrderExecutionLimits(t.Context(), asset.Spot), "UpdateOrderExecutionLimits must not error")
		if !mockTests {
			// Every spot symbol carries the band live, so the traded pair must have one inside (0, 1) and above 1.
			l, err := ex.GetOrderExecutionLimits(asset.Spot, spotTradablePair)
			require.NoError(t, err, "GetOrderExecutionLimits must not error")
			assert.Greater(t, l.MultiplierUp, 1.0, "MultiplierUp should be 1+bidMultiplierUp")
			assert.Greater(t, l.MultiplierDown, 0.0, "MultiplierDown should be 1-askMultiplierDown")
			assert.Less(t, l.MultiplierDown, 1.0, "MultiplierDown should be 1-askMultiplierDown")
			return
		}

		banded, err := ex.GetOrderExecutionLimits(asset.Spot, currency.NewPair(currency.NewCode("LIMBAND"), currency.USDT))
		require.NoError(t, err, "GetOrderExecutionLimits must not error")
		assert.InDelta(t, 1.2, banded.MultiplierUp, 1e-12, "MultiplierUp should be 1+bidMultiplierUp")
		assert.InDelta(t, 0.9, banded.MultiplierDown, 1e-12, "MultiplierDown should be 1-askMultiplierDown")

		unbanded, err := ex.GetOrderExecutionLimits(asset.Spot, currency.NewPair(currency.NewCode("LIMNONE"), currency.USDT))
		require.NoError(t, err, "GetOrderExecutionLimits must not error")
		assert.Zero(t, unbanded.MultiplierUp, "a symbol without the filter should carry no upper band")
		assert.Zero(t, unbanded.MultiplierDown, "a symbol without the filter should carry no lower band")
	})

	err := e.UpdateOrderExecutionLimits(t.Context(), asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	err = e.UpdateOrderExecutionLimits(t.Context(), asset.Spot)
	require.NoErrorf(t, err, "Error fetching %s pairs for test: %v", asset.Spot, err)

	instrumentInfo, err := e.GetSymbols(t.Context(), []string{spotTradablePair.String()})
	require.NoError(t, err)
	require.NotEmpty(t, instrumentInfo.Symbols[0])

	lms, err := e.GetOrderExecutionLimits(asset.Spot, spotTradablePair)
	require.NoError(t, err)
	require.NotNil(t, lms)

	symbolDetail := instrumentInfo.Symbols[0]
	require.NotNil(t, symbolDetail, "instrument required to be found")
	// The price tick is 10^-quotePrecision, not the quoteAmountPrecision value: quoteAmountPrecision
	// is the minimum quote order amount (min notional). The previous mapping put that amount into the
	// price step, quantizing prices to whole quote units.
	require.Equal(t, math.Pow(10, -symbolDetail.QuotePrecision), lms.PriceStepIncrementSize, "price tick must be 10^-quotePrecision")
	assert.Equal(t, symbolDetail.QuoteAmountPrecision.Float64(), lms.MinimumQuoteAmount, "quoteAmountPrecision should map to the minimum quote amount")
	assert.Equal(t, math.Pow(10, -symbolDetail.BaseAssetPrecision), lms.AmountStepIncrementSize, "base amount step should be 10^-baseAssetPrecision")
	assert.Equal(t, symbolDetail.BaseSizePrecision.Float64(), lms.MinimumBaseAmount)
	assert.Equal(t, symbolDetail.MaxQuoteAmount.Float64(), lms.MaximumQuoteAmount)

	require.NoError(t, e.UpdateOrderExecutionLimits(t.Context(), asset.Futures), "UpdateOrderExecutionLimits must not error for futures")
	contracts, err := e.GetFuturesContracts(t.Context(), futuresTradablePair)
	require.NoError(t, err, "GetFuturesContracts must not error")
	require.Len(t, contracts, 1, "the contract must be returned")
	lms, err = e.GetOrderExecutionLimits(asset.Futures, futuresTradablePair)
	require.NoError(t, err, "GetOrderExecutionLimits must not error for futures")
	if mockTests {
		assert.False(t, lms.UpdatedAt.IsZero(), "the futures limits should record when they were loaded")
		lms.UpdatedAt = time.Time{}
		// The contract's price unit is the price tick and its volume unit the amount step; limit orders are capped at the
		// larger of its order caps and market orders at its maximum volume, and its size is the multiplier
		exp := limits.MinMaxLevel{
			Key:                     key.NewExchangeAssetPair("MEXC", asset.Futures, futuresTradablePair),
			PriceStepIncrementSize:  0.1,
			MultiplierDecimal:       0.0001,
			MinimumBaseAmount:       1,
			MaximumBaseAmount:       2500000,
			AmountStepIncrementSize: 1,
			MarketMinQty:            1,
			MarketMaxQty:            400000,
			MarketStepIncrementSize: 1,
		}
		assert.Equal(t, exp, lms, "the futures limits should be the contract's")
		return
	}
	c := contracts[0]
	assert.Equal(t, c.PriceUnit, lms.PriceStepIncrementSize, "the price tick should be the contract's price unit")
	assert.Equal(t, c.VolumeUnit, lms.AmountStepIncrementSize, "the amount step should be the contract's volume unit")
	assert.Equal(t, c.MinVolume, lms.MinimumBaseAmount, "the minimum amount should be the contract's minimum volume")
	assert.Equal(t, max(c.LimitMaxVolume, c.MaxVolume), lms.MaximumBaseAmount, "the maximum amount should be the larger limit order cap")
	assert.Equal(t, c.MaxVolume, lms.MarketMaxQty, "the market order cap should be the contract's maximum volume")
	assert.Equal(t, c.ContractSize, lms.MultiplierDecimal, "the multiplier should be the contract size")
}

func TestUpdateAccountBalances(t *testing.T) {
	t.Parallel()
	// Reports free/locked as Total=free+locked, Hold=locked, Free=free. Free was left unset, so available balance
	// read as zero.
	t.Run("free and locked arithmetic", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, jsonHandler(t, map[string]string{
			"account": `{"accountType":"SPOT","canTrade":true,"balances":[{"asset":"USDT","free":"10","locked":"3"}]}`,
		}), liveReadOnly)
		subAccounts, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		require.Len(t, subAccounts, 1, "one sub-account must be returned")
		if !mockTests {
			for code, bal := range subAccounts[0].Balances {
				assert.InDeltaf(t, bal.Free+bal.Hold, bal.Total, 1e-9, "%s Total should be free + locked", code)
			}
			return
		}
		bal := subAccounts[0].Balances[currency.USDT]
		assert.Equal(t, 13.0, bal.Total, "Total should be free + locked")
		assert.Equal(t, 3.0, bal.Hold, "Hold should be locked")
		assert.Equal(t, 10.0, bal.Free, "Free should be the available (free) balance")
	})

	t.Run("futures", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "private/account/assets",
			data:   `[{"currency":"USDT","positionMargin":1.5,"frozenBalance":2,"availableBalance":10},{"currency":"","availableBalance":1}]`,
		}), liveReadOnly)
		subAccounts, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error for futures")
		require.Len(t, subAccounts, 1, "the futures account must be returned")
		assert.Equal(t, asset.Futures, subAccounts[0].AssetType, "the futures account should be named")
		if !mockTests {
			return
		}
		b := subAccounts[0].Balances[currency.USDT]
		assert.False(t, b.UpdatedAt.IsZero(), "the balance should record when it was updated")
		b.UpdatedAt = time.Time{}
		subAccounts[0].Balances[currency.USDT] = b
		// A balance without a currency is skipped
		exp := accounts.SubAccounts{{
			AssetType: asset.Futures,
			Balances:  accounts.CurrencyBalances{currency.USDT: {Currency: currency.USDT, Total: 13.5, Hold: 3.5, Free: 10}},
		}}
		assert.Equal(t, exp, subAccounts, "the futures balances should be mapped")

		t.Run("debt reported as borrowed", func(t *testing.T) {
			t.Parallel()
			owing := futuresHandler(t, futuresRoute{
				method: http.MethodGet,
				path:   "private/account/assets",
				data: `[{"currency":"USDT","positionMargin":1.5,"frozenBalance":2,"availableBalance":0,"cashBalance":0,"equity":0.75,"unrealized":0.75,` +
					`"bonus":4,"availableCash":0,"availableOpen":0,"debtAmount":7.12345678,"contributeMarginAmount":5},` +
					`{"currency":"USDC","availableBalance":20,"cashBalance":20,"equity":20,"availableCash":20,"debtAmount":0,"contributeMarginAmount":3},` +
					`{"currency":"BTC","availableBalance":0.5,"debtAmount":0.00012345}]`,
			})
			repaying := futuresHandler(t, futuresRoute{
				method: http.MethodGet,
				path:   "private/account/assets",
				data:   `[{"currency":"USDT","positionMargin":1.5,"frozenBalance":2,"debtAmount":3.5},{"currency":"BTC","availableBalance":0.5,"debtAmount":0}]`,
			})
			var refreshes atomic.Int32
			ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
				if refreshes.Add(1) == 1 {
					owing(w, r)
					return
				}
				repaying(w, r)
			}, liveUnavailable)
			subAccounts, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
			require.NoError(t, err, "UpdateAccountBalances must not error for futures")
			require.Len(t, subAccounts, 1, "the futures account must be returned")
			for c, b := range subAccounts[0].Balances {
				b.UpdatedAt = time.Time{}
				subAccounts[0].Balances[c] = b
			}
			exp := accounts.CurrencyBalances{
				currency.USDT: {Currency: currency.USDT, Total: 3.5, Hold: 3.5, Borrowed: 7.12345678},
				currency.USDC: {Currency: currency.USDC, Total: 20, Free: 20},
				currency.BTC:  {Currency: currency.BTC, Total: 0.5, Free: 0.5, Borrowed: 0.00012345},
			}
			assert.Equal(t, exp, subAccounts[0].Balances, "each currency's debt should be reported as borrowed")

			// The USDT debt is partly repaid and the BTC debt in full
			subAccounts, err = ex.UpdateAccountBalances(t.Context(), asset.Futures)
			require.NoError(t, err, "UpdateAccountBalances must not error for futures")
			require.Len(t, subAccounts, 1, "the futures account must be returned")
			assert.InDelta(t, 3.5, subAccounts[0].Balances[currency.USDT].Borrowed, 0, "a partly repaid debt should be reported as what is still owed")
			assert.Zero(t, subAccounts[0].Balances[currency.BTC].Borrowed, "a repaid debt should no longer be reported")
		})
	})
	// Serial: UpdateAccountBalances fills e's accounts store, which the futures case also writes when run live
	t.Run("spot live", func(t *testing.T) {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.UpdateAccountBalances(t.Context(), asset.Spot)
		require.NoError(t, err)
		assert.NotNil(t, result)

		_, err = e.UpdateAccountBalances(t.Context(), asset.Options)
		require.ErrorIs(t, err, asset.ErrNotSupported)
	})
}

func TestGetWithdrawalsHistory(t *testing.T) {
	t.Parallel()
	// Reports a withdrawal under the id the withdraw endpoint returns, with its fee, network and transaction hash.
	// The first record is MEXC's documented example, whose txId is null while the hash is already known; the
	// second carries txId as the hash plus an output index; the third has only txId, which is reported as sent;
	// the fourth, an internal transfer, has neither.
	t.Run("venue IDs are reported", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, jsonHandler(t, map[string]string{
			"capital/withdraw/history": `[{"id":"bb17a2d452684f00a523c015d512a341","txId":null,"coin":"EOS","network":"EOS","address":"zzqqqqqqqqqq",` +
				`"amount":"10","transferType":0,"status":3,"transactionFee":"0","confirmNo":null,"applyTime":1665300874000,"remark":"",` +
				`"memo":"MX10086","transHash":"0x0ced593b8b5adc9f600334d0d7335456a7ed772ea5547beda7ffc4f33a065c","updateTime":1712134082000},` +
				`{"id":"adcd1c8322154de691b815eedcd10c42","txId":"0xc8c918cd69b2246db493ef6225a72ffdc664f15b08da3e25c6879b271d05e9d0:0",` +
				`"coin":"USDC","network":"MATIC","address":"0xeE6C7a415995312ED52c53a0f8f03e165e0A5D62","amount":"2","transferType":0,` +
				`"status":7,"transactionFee":"1","applyTime":1664882739000,` +
				`"transHash":"0xc8c918cd69b2246db493ef6225a72ffdc664f15b08da3e25c6879b271d05e9d0","updateTime":1664882799000},` +
				`{"id":"f41a7c5e0b8d4e2f9a6c3b1d5e7f9a2c","txId":"b3c1e9d7a5f3e1c9b7a5f3e1c9d7b5a3f1e9c7b5a3d1f9e7c5b3a1d9f7e5c3b1:1",` +
				`"coin":"USDT","network":"TRX","address":"TXYZ","amount":"20","transferType":0,"status":7,"transactionFee":"0.125",` +
				`"applyTime":1664882739000,"updateTime":1664882799000},` +
				`{"id":"9c2d4e6f8a0b1c3d5e7f9a1b3c5d7e9f","txId":null,"coin":"USDT","network":"TRX","address":"someone@example.com",` +
				`"amount":"5","transferType":1,"status":7,"transactionFee":"0","applyTime":1664882739000,"updateTime":1664882799000}]`,
			"capital/deposit/hisrec": `[]`,
		}), liveReadOnly)
		history, err := ex.GetWithdrawalsHistory(t.Context(), currency.EMPTYCODE, asset.Spot)
		require.NoError(t, err, "GetWithdrawalsHistory must not error")
		funding, err := ex.GetAccountFundingHistory(t.Context())
		require.NoError(t, err, "GetAccountFundingHistory must not error")
		if !mockTests {
			for i := range history {
				assert.NotEmptyf(t, history[i].TransferID, "withdrawal %d should carry its id", i)
			}
			return
		}
		require.Len(t, history, 4, "every withdrawal must be returned")
		assert.Equal(t, "bb17a2d452684f00a523c015d512a341", history[0].TransferID, "TransferID should be the withdrawal id, not its txId")
		assert.Equal(t, "0x0ced593b8b5adc9f600334d0d7335456a7ed772ea5547beda7ffc4f33a065c", history[0].CryptoTxID, "CryptoTxID should be the hash while txId is null")
		assert.Equal(t, "EOS", history[0].CryptoChain, "CryptoChain should be the network")
		assert.Equal(t, "adcd1c8322154de691b815eedcd10c42", history[1].TransferID, "TransferID should be the withdrawal id")
		assert.Equal(t, "0xc8c918cd69b2246db493ef6225a72ffdc664f15b08da3e25c6879b271d05e9d0", history[1].CryptoTxID, "CryptoTxID should be the bare hash")
		assert.Equal(t, 1.0, history[1].Fee, "Fee should be the transaction fee")
		assert.Equal(t, "b3c1e9d7a5f3e1c9b7a5f3e1c9d7b5a3f1e9c7b5a3d1f9e7c5b3a1d9f7e5c3b1:1", history[2].CryptoTxID, "CryptoTxID should fall back to txId as sent")
		assert.Equal(t, 0.125, history[2].Fee, "Fee should keep a fractional transaction fee")
		assert.Empty(t, history[3].CryptoTxID, "CryptoTxID should stay empty when neither hash is sent")
		require.Len(t, funding, 4, "every withdrawal must be in the funding history")
		for i := range funding {
			assert.Equalf(t, history[i].TransferID, funding[i].TransferID, "funding record %d should carry the withdrawal id", i)
			assert.Equalf(t, history[i].CryptoTxID, funding[i].CryptoTxID, "funding record %d should carry the hash", i)
			assert.Equalf(t, history[i].Fee, funding[i].Fee, "funding record %d should carry the fee", i)
			assert.Equalf(t, history[i].CryptoChain, funding[i].CryptoChain, "funding record %d should carry the network", i)
		}
	})

	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			code currency.Code
			want url.Values
		}{
			{name: "a currency", code: currency.BTC, want: url.Values{"coin": {"BTC"}}},
			{name: "no currency", code: currency.EMPTYCODE, want: url.Values{}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `[]`, func(ex *Exchange) error {
					_, err := ex.GetWithdrawalsHistory(t.Context(), tc.code, asset.Spot)
					return err
				}, http.MethodGet, "/api/v3/capital/withdraw/history", tc.want)
			})
		}
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetWithdrawalsHistory(t.Context(), currency.BTC, asset.Empty)
		require.NoError(t, err, "GetWithdrawalsHistory must not error")
		assert.NotNil(t, result, "GetWithdrawalsHistory should return a result")
	})
}

func TestGetAccountFundingHistory(t *testing.T) {
	t.Parallel()
	// Stamps the deposit at insertTime, not confirmTimes. confirmTimes is a confirmation counter ("241"): decoding
	// it as a timestamp failed to parse or stamped the record at the zero time.
	t.Run("deposit is stamped at its insert time", func(t *testing.T) {
		t.Parallel()
		const insertTime = 1704067200000 // 2024-01-01T00:00:00Z
		ex := testExchangeFor(t, jsonHandler(t, map[string]string{
			"capital/deposit/hisrec": `[{"amount":"1.5","coin":"USDT","network":"TRC20","status":5,` +
				`"address":"addr","txId":"txhash","confirmTimes":"241","insertTime":1704067200000}]`,
			"capital/withdraw/history": `[]`,
		}), liveReadOnly)
		result, err := ex.GetAccountFundingHistory(t.Context())
		require.NoError(t, err, "GetAccountFundingHistory must not error on a counter-valued confirmTimes")
		if !mockTests {
			for i := range result {
				assert.Falsef(t, result[i].Timestamp.IsZero(), "record %d should carry a timestamp", i)
				assert.NotEmptyf(t, result[i].Currency, "record %d should carry a currency", i)
			}
			return
		}
		require.Len(t, result, 1, "the single deposit must be relayed")
		assert.Equal(t, int64(insertTime), result[0].Timestamp.UnixMilli(), "Timestamp should come from insertTime")
		assert.Equal(t, "txhash", result[0].TransferID, "TransferID should be the txId")
	})

	t.Run("both reads send no filters", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		filters := make(map[string]url.Values)
		ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			query := r.URL.Query()
			for _, key := range []string{"signature", "timestamp", "recvWindow"} {
				query.Del(key)
			}
			mu.Lock()
			filters[r.URL.Path] = query
			mu.Unlock()
			_, _ = w.Write([]byte(`[]`))
		}))
		_, err := ex.GetAccountFundingHistory(t.Context())
		require.NoError(t, err, "GetAccountFundingHistory must not error")
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, map[string]url.Values{"/api/v3/capital/deposit/hisrec": {}, "/api/v3/capital/withdraw/history": {}}, filters, "the deposit and withdrawal reads should send no filter")
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetAccountFundingHistory(t.Context())
		require.NoError(t, err, "GetAccountFundingHistory must not error")
		assert.NotNil(t, result, "GetAccountFundingHistory should return a result")
	})
}

func TestGetRecentTrades(t *testing.T) {
	t.Parallel()
	// Reports the taker's side. MEXC documents isBuyerMaker as "was the buyer the maker?", so true means the taker
	// sold.
	t.Run("side is the taker side", func(t *testing.T) {
		t.Parallel()
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/api/v3/trades", r.URL.Path, "GetRecentTrades should read the recent trades list")
			_, _ = w.Write([]byte(`[{"price":"77234.92","qty":"0.1","time":1789251246575,"isBuyerMaker":true,"tradeType":"ASK"},{"price":"77234.93","qty":"0.1","time":1789251244778,"isBuyerMaker":false,"tradeType":"BID"}]`))
		}))
		recent, err := e.GetRecentTrades(t.Context(), currency.NewBTCUSDT(), asset.Spot)
		require.NoError(t, err, "GetRecentTrades must not error")
		require.Len(t, recent, 2, "GetRecentTrades must return both trades")
		assert.Equal(t, order.Sell, recent[0].Side, "a buyer-maker trade should be a taker sell")
		assert.Equal(t, order.Buy, recent[1].Side, "a seller-maker trade should be a taker buy")
	})

	_, err := e.GetRecentTrades(t.Context(), currency.EMPTYPAIR, asset.Options)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	_, err = e.GetRecentTrades(t.Context(), spotTradablePair, asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	result, err := e.GetRecentTrades(t.Context(), spotTradablePair, asset.Spot)
	require.NoError(t, err)
	assert.NotNil(t, result)

	_, err = e.GetRecentTrades(t.Context(), spotTradablePair, asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	result, err = e.GetRecentTrades(t.Context(), futuresTradablePair, asset.Futures)
	require.NoError(t, err, "GetRecentTrades must not error for futures")
	if mockTests {
		// The taker's side is the trade's, and the amounts are in contracts
		recorded := func(id string, side order.Side, price, amount float64, ms int64) trade.Data {
			return trade.Data{TID: id, Exchange: "MEXC", CurrencyPair: futuresTradablePair, AssetType: asset.Futures, Side: side, Price: price, Amount: amount, Timestamp: time.UnixMilli(ms)}
		}
		exp := []trade.Data{
			recorded("16745174629", order.Sell, 80565, 50, 1792843027529),
			recorded("16745174619", order.Buy, 80565.1, 6, 1792843027337),
			recorded("16745174618", order.Buy, 80565.1, 4, 1792843027337),
			recorded("16745174489", order.Sell, 80565, 6, 1792843026337),
			recorded("16745174482", order.Sell, 80565, 4, 1792843026336),
		}
		assert.Equal(t, exp, result, "the futures trades should be mapped")
		return
	}
	require.NotEmpty(t, result, "futures trades must be returned")
	for i := range result {
		assert.NotEmptyf(t, result[i].TID, "futures trade %d should carry its ID", i)
		assert.NotEqualf(t, order.UnknownSide, result[i].Side, "futures trade %d should carry the taker's side", i)
		assert.Positivef(t, result[i].Amount, "futures trade %d should carry its amount", i)
	}
}

func TestGetHistoricTrades(t *testing.T) {
	t.Parallel()
	// Reports the taker's side. MEXC documents m as "was the buyer the maker?", so true means the taker sold.
	t.Run("side is the taker side", func(t *testing.T) {
		t.Parallel()
		e := newSignedTestExchange(t, refuseRepeatedWindows(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/api/v3/aggTrades", r.URL.Path, "GetHistoricTrades should read the aggregate trades")
			_, _ = w.Write([]byte(`[{"p":"77234.92","q":"0.1","T":1789251250000,"m":true,"M":true},{"p":"77234.93","q":"0.1","T":1789251248000,"m":false,"M":true}]`))
		}))
		end := time.UnixMilli(1789251250000)
		historic, err := e.GetHistoricTrades(t.Context(), currency.NewBTCUSDT(), asset.Spot, end.Add(-time.Minute), end)
		require.NoError(t, err, "GetHistoricTrades must not error")
		require.Len(t, historic, 2, "GetHistoricTrades must return both trades")
		assert.Equal(t, order.Buy, historic[0].Side, "a seller-maker aggregate trade should be a taker buy")
		assert.Equal(t, order.Sell, historic[1].Side, "a buyer-maker aggregate trade should be a taker sell")
	})

	// Errors rather than return a partial window when more trades share one second inside the window than one
	// request returns.
	t.Run("overfull second is rejected", func(t *testing.T) {
		t.Parallel()
		second := time.Date(2026, 9, 23, 20, 0, 30, 0, time.UTC)
		// The venue holds 1001 trades in that second and answers newest first, at most limit of them, for
		// windows whose bounds it reads to the second.
		ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			from, _ := strconv.ParseInt(q.Get("startTime"), 10, 64)
			to, _ := strconv.ParseInt(q.Get("endTime"), 10, 64)
			limit, err := strconv.Atoi(q.Get("limit"))
			if err != nil {
				limit = 500
			}
			var rows []string
			if ms := second.UnixMilli(); ms >= from/1000*1000 && ms <= to/1000*1000 {
				rows = make([]string, min(limit, 1001))
				for i := range rows {
					rows[i] = `{"p":"1","q":"1","T":` + strconv.FormatInt(ms, 10) + `,"m":false,"M":true}`
				}
			}
			_, _ = w.Write([]byte("[" + strings.Join(rows, ",") + "]"))
		}))
		_, err := ex.GetHistoricTrades(t.Context(), currency.NewBTCUSDT(), asset.Spot, second.Add(-time.Minute), second.Add(time.Minute))
		assert.ErrorIs(t, err, errTradesExceedPage, "a second holding more trades than a page should be rejected")
	})

	// Reads windows holding more trades than one request returns. The venue answers at most 1000 aggregated trades
	// per request, newest first and stamped to the second, from a window of at most an hour whose bounds it reads
	// to the second.
	t.Run("window is paged", func(t *testing.T) {
		t.Parallel()
		origin := time.Date(2026, 9, 23, 20, 0, 0, 0, time.UTC)
		every := func(step time.Duration, per int, span time.Duration) []int64 {
			stamps := make([]int64, 0, int(span/step)*per)
			for at := origin; at.Before(origin.Add(span)); at = at.Add(step) {
				for range per {
					stamps = append(stamps, at.UnixMilli())
				}
			}
			return stamps
		}
		for _, tc := range []struct {
			name   string
			stamps []int64
			span   time.Duration
		}{
			// Pages end part-way through a second.
			{"three trades a second", every(time.Second, 3, 70*time.Minute), 70 * time.Minute},
			// Each hour fits in one page, so neighbouring hours meet at a second both could claim.
			{"one trade every ten seconds", every(10*time.Second, 1, 2*time.Hour), 2 * time.Hour},
			// The window starts part-way through a second holding more trades than a page, none of them in it.
			{"a full second before the window", append(every(time.Second, 1000, time.Second), origin.Add(time.Second).UnixMilli()), time.Second},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newSignedTestExchange(t, refuseRepeatedWindows(func(w http.ResponseWriter, r *http.Request) {
					q := r.URL.Query()
					from, _ := strconv.ParseInt(q.Get("startTime"), 10, 64)
					to, _ := strconv.ParseInt(q.Get("endTime"), 10, 64)
					limit, err := strconv.Atoi(q.Get("limit"))
					if err != nil {
						limit = 500
					}
					if to-from > time.Hour.Milliseconds() {
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"msg":"More than 1 hours between startTime and endTime.","code":-1127}`))
						return
					}
					from, to = from/1000*1000, to/1000*1000
					var rows []string
					for i := len(tc.stamps) - 1; i >= 0 && len(rows) < limit; i-- {
						if tc.stamps[i] >= from && tc.stamps[i] <= to {
							rows = append(rows, `{"p":"`+strconv.Itoa(i)+`","q":"1","T":`+strconv.FormatInt(tc.stamps[i], 10)+`,"m":false,"M":true}`)
						}
					}
					_, _ = w.Write([]byte("[" + strings.Join(rows, ",") + "]"))
				}))
				// Starting and ending part-way through a second, as a caller's window may.
				start, end := origin.Add(250*time.Millisecond), origin.Add(tc.span+250*time.Millisecond)
				trades, err := ex.GetHistoricTrades(t.Context(), currency.NewBTCUSDT(), asset.Spot, start, end)
				require.NoError(t, err, "GetHistoricTrades must not error")
				var want []float64
				for i, ms := range tc.stamps {
					if ms >= start.UnixMilli() && ms <= end.UnixMilli() {
						want = append(want, float64(i))
					}
				}
				require.Equal(t, len(want), len(trades), "every trade in the window must be returned once")
				for i := range trades {
					if !assert.Equalf(t, want[i], trades[i].Price, "trade %d should be returned in order, oldest first", i) {
						break
					}
				}
				_, err = ex.GetHistoricTrades(t.Context(), currency.NewBTCUSDT(), asset.Spot, time.Now().Add(-3*time.Minute), time.Now().Add(2*time.Hour))
				assert.NoError(t, err, "a window ending in the future should be read up to now")
			})
		}
	})

	startTime, endTime := recentWindow()
	_, err := e.GetHistoricTrades(t.Context(), currency.EMPTYPAIR, asset.Options, startTime, endTime)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)
	_, err = e.GetHistoricTrades(t.Context(), spotTradablePair, asset.Options, startTime, endTime)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)
	result, err := e.GetHistoricTrades(ctx, spotTradablePair, asset.Spot, startTime, endTime)
	require.NoError(t, err)
	assert.NotNil(t, result)

	_, err = e.GetHistoricTrades(t.Context(), spotTradablePair, asset.Options, startTime, endTime)
	require.ErrorIs(t, err, asset.ErrNotSupported)
}

func TestGetDepositAddress(t *testing.T) {
	t.Parallel()
	// GetDepositAddress copes with the list the venue returns when no network is pinned (one address per network)
	// by taking the first, and that the destination tag is read from memo with a fallback to tag. Rejecting
	// anything but a single-element list dropped every multi-network coin.
	t.Run("multiple networks", func(t *testing.T) {
		t.Parallel()

		t.Run("multi-network takes the first", func(t *testing.T) {
			t.Parallel()
			e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`[{"coin":"USDT","network":"TRC20","address":"TAddr1"},{"coin":"USDT","network":"BEP20","address":"0xAddr2"},{"coin":"USDT","network":"ERC20","address":"0xAddr3"}]`))
			}))
			addr, err := e.GetDepositAddress(t.Context(), currency.USDT, "", "")
			require.NoError(t, err, "GetDepositAddress must not reject a multi-network list")
			assert.Equal(t, "TAddr1", addr.Address, "the first address should be returned")
			assert.Equal(t, "TRC20", addr.Chain, "the chain should be the first entry's network")
		})

		t.Run("tag arrives as memo", func(t *testing.T) {
			t.Parallel()
			e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`[{"coin":"EOS","network":"EOS","address":"eosaddr","memo":"MX10068"}]`))
			}))
			addr, err := e.GetDepositAddress(t.Context(), currency.NewCode("EOS"), "", "")
			require.NoError(t, err, "GetDepositAddress must not error")
			assert.Equal(t, "MX10068", addr.Tag, "the destination tag should be read from memo")
		})

		t.Run("empty list reports not found", func(t *testing.T) {
			t.Parallel()
			e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`[]`))
			}))
			_, err := e.GetDepositAddress(t.Context(), currency.USDT, "", "")
			assert.ErrorIs(t, err, deposit.ErrAddressNotFound, "an empty address list should report not found")
		})
	})

	_, err := e.GetDepositAddress(t.Context(), currency.EMPTYCODE, "", "TON")
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		_, err := e.GetDepositAddress(t.Context(), currency.BTC, "", "TON")
		assert.Error(t, err, "GetDepositAddress should fail for BTC on the TON network")
	})
}

func TestGetActiveOrders(t *testing.T) {
	t.Parallel()
	// One order whose symbol is no longer in the available pairs (delisted with a working order, or a catalogue
	// not yet refreshed) does not sink the whole listing. The catalogued order must still be returned.
	t.Run("uncatalogued symbol is tolerated", func(t *testing.T) {
		t.Parallel()
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`[{"symbol":"BTCUSDT","orderId":"b1","price":"20000","origQty":"1","executedQty":"1","cummulativeQuoteQty":"20000","type":"LIMIT","side":"BUY","status":"FILLED","time":1736409765000},{"symbol":"DOGEUSDT","orderId":"d1","price":"0.1","origQty":"100","executedQty":"0","type":"LIMIT","side":"BUY","status":"NEW","time":1736409765000}]`))
		}))
		btc := currency.NewBTCUSDT()
		require.NoError(t, e.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{btc}, false), "storing available pairs must not error")
		require.NoError(t, e.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{btc}, true), "storing enabled pairs must not error")

		orders, err := e.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{btc}, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetActiveOrders must not fail the whole listing because of one uncataloged symbol")
		require.NotEmpty(t, orders, "the catalogued order must still be returned")
		var found bool
		for i := range orders {
			if orders[i].OrderID == "b1" {
				found = true
				assert.Equal(t, 20000.0, orders[i].Cost, "Cost should carry the cumulative quote spent from the REST order")
				assert.Equal(t, currency.USDT, orders[i].CostAsset, "CostAsset should be the quote currency")
			}
		}
		assert.True(t, found, "the catalogued BTCUSDT order should be present in the listing")
	})

	// The shared REST mapping reports the average fill for orders returned by GetActiveOrders.
	t.Run("average executed price", func(t *testing.T) {
		t.Parallel()
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("[" + filledMarketOrderSDK77 + "]"))
		}))
		kas := currency.NewPair(currency.NewCode("KAS"), currency.USDT)
		require.NoError(t, e.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{kas}, false), "storing available pairs must not error")
		require.NoError(t, e.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{kas}, true), "storing enabled pairs must not error")
		orders, err := e.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{kas}, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetActiveOrders must not error")
		require.Len(t, orders, 1, "the single order must be returned")
		assert.InDelta(t, 0.175137, orders[0].AverageExecutedPrice, 1e-6, "AverageExecutedPrice should be the average fill, not the price field")
	})

	// Covers the LastUpdated timestamp for open orders. MEXC returns updateTime:null on an open (still-working)
	// order; without a fallback LastUpdated was stamped at the zero time. The fallback uses the creation time
	// (time) when updateTime is empty, and keeps updateTime when it is present.
	t.Run("last updated fallback", func(t *testing.T) {
		t.Parallel()
		const (
			created = 1704067200000 // 2024-01-01T00:00:00Z
			updated = 1704067260000 // 2024-01-01T00:01:00Z
		)
		ex := testExchangeFor(t, jsonHandler(t, map[string]string{
			// First order is open: updateTime is null. Second order carries a real updateTime.
			"openOrders": `[{"symbol":"BTCUSDT","orderId":"111","price":"50000","origQty":"0.5",` +
				`"executedQty":"0","cummulativeQuoteQty":"0","type":"LIMIT","side":"BUY",` +
				`"status":"NEW","time":1704067200000,"updateTime":null},` +
				`{"symbol":"BTCUSDT","orderId":"222","price":"50000","origQty":"0.5",` +
				`"executedQty":"0.2","cummulativeQuoteQty":"10000","type":"LIMIT","side":"BUY",` +
				`"status":"PARTIALLY_FILLED","time":1704067200000,"updateTime":1704067260000}]`,
		}), liveReadOnly)
		orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{
			AssetType: asset.Spot,
			Pairs:     currency.Pairs{spotTradablePair},
			Side:      order.AnySide,
			Type:      order.AnyType,
		})
		require.NoError(t, err, "GetActiveOrders must not error")
		if !mockTests {
			for i := range orders {
				assert.Falsef(t, orders[i].LastUpdated.IsZero(), "order %s should carry a last updated time", orders[i].OrderID)
			}
			return
		}
		require.Len(t, orders, 2, "both open orders must be relayed")

		// Fallback case: updateTime was null, so LastUpdated must fall back to the creation time.
		assert.False(t, orders[0].LastUpdated.IsZero(), "LastUpdated should not be the zero time when updateTime is null")
		assert.Equal(t, int64(created), orders[0].LastUpdated.UnixMilli(), "LastUpdated should fall back to time (creation) when updateTime is empty")

		// Positive case: a real updateTime must still be used verbatim (existing behaviour preserved).
		assert.Equal(t, int64(updated), orders[1].LastUpdated.UnixMilli(), "LastUpdated should come from updateTime when it is present")
	})

	t.Run("request is validated and orders filtered", func(t *testing.T) {
		t.Parallel()
		testOrderListingValidatesAndFilters(t, func(e *Exchange, r *order.MultiOrderRequest) (order.FilteredOrders, error) {
			return e.GetActiveOrders(t.Context(), r)
		})
	})

	t.Run("futures", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresContractsRoute, futuresRoute{
			method: http.MethodGet,
			path:   "private/order/list/open_orders",
			query:  "page_num=1&page_size=100",
			data: `[{"orderId":"750330744886358528","symbol":"ETH_USDT","price":2500,"vol":10,"leverage":1,"side":1,"category":1,` +
				`"orderType":1,"dealVol":0,"openType":2,"state":2,"createTime":1764563189993,"updateTime":1764563190059},` +
				`{"orderId":"750330663772702720","symbol":"BTC_USDT","price":80000,"vol":10,"leverage":1,"side":1,"category":1,` +
				`"orderType":1,"dealVol":0,"openType":2,"state":2,"createTime":1764563170653,"updateTime":1764563170723}]`,
		}), liveReadOnly)
		orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Pairs: currency.Pairs{futuresTradablePair}, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetActiveOrders must not error for futures")
		if !mockTests {
			return
		}
		// Only the pair asked for is returned; an unfilled cross limit order is new, multi margined and rests until
		// cancelled, with every contract remaining
		exp := order.FilteredOrders{{
			TimeInForce:     order.GoodTillCancel,
			Leverage:        1,
			Price:           80000,
			Amount:          10,
			ContractAmount:  10,
			RemainingAmount: 10,
			Exchange:        ex.Name,
			OrderID:         "750330663772702720",
			Type:            order.Limit,
			Side:            order.Buy,
			Status:          order.New,
			AssetType:       asset.Futures,
			Date:            time.UnixMilli(1764563170653),
			LastUpdated:     time.UnixMilli(1764563170723),
			Pair:            futuresTradablePair,
			MarginType:      margin.Multi,
		}}
		assert.Equal(t, exp, orders, "the pair's order should be mapped")
	})
	t.Run("futures pages", func(t *testing.T) {
		t.Parallel()
		for name, tc := range map[string]struct {
			second string
			exp    order.FilteredOrders
		}{
			"next page": {
				second: futuresOrderPage(6000, 20, 80000),
				exp:    append(futuresOrderPageDetails(5000, futuresDefaultPageSizeLimit, 80000), futuresOrderPageDetails(6000, 20, 80000)...),
			},
			// A page number the venue ignores serves the first page again, which must end the paging
			"repeated page": {
				second: futuresOrderPage(5000, futuresDefaultPageSizeLimit, 80000),
				exp:    futuresOrderPageDetails(5000, futuresDefaultPageSizeLimit, 80000),
			},
			// Orders placed while paging push the end of the first page onto the next, which repeats them; the repeats are
			// priced differently to show that each order is returned once, as first listed
			"overlapping page": {
				second: futuresOrderPage(5090, 11, 81000),
				exp:    append(futuresOrderPageDetails(5000, futuresDefaultPageSizeLimit, 80000), futuresOrderPageDetails(5100, 1, 81000)...),
			},
			// A null order decodes to nil and is passed over
			"nil order": {
				second: "[null," + strings.TrimPrefix(futuresOrderPage(6000, 1, 80000), "["),
				exp:    append(futuresOrderPageDetails(5000, futuresDefaultPageSizeLimit, 80000), futuresOrderPageDetails(6000, 1, 80000)...),
			},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
					method: http.MethodGet, path: "private/order/list/open_orders", query: "page_num=1&page_size=100", data: futuresOrderPage(5000, futuresDefaultPageSizeLimit, 80000),
				}, futuresRoute{
					method: http.MethodGet, path: "private/order/list/open_orders", query: "page_num=2&page_size=100", data: tc.second,
				}), liveUnavailable)
				// A call knows none of the orders an earlier call read
				for call := 1; call <= 2; call++ {
					orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType})
					require.NoErrorf(t, err, "GetActiveOrders call %d must not error", call)
					assert.Equalf(t, tc.exp, orders, "call %d should return every order once, as first listed", call)
				}
			})
		}
	})
	arg := &order.MultiOrderRequest{AssetType: asset.Options, Side: order.AnySide, Type: order.AnyType}
	_, err := e.GetActiveOrders(t.Context(), arg)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	arg.AssetType = asset.Spot
	arg.Pairs = currency.Pairs{}
	_, err = e.GetActiveOrders(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairsEmpty)

	// Serial: it continues the checks above on arg and err, against e
	t.Run("spot live", func(t *testing.T) {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		arg.Pairs = currency.Pairs{spotTradablePair}
		_, err = e.GetActiveOrders(t.Context(), arg)
		require.NoError(t, err)
	})
}

func TestGetOrderInfo(t *testing.T) {
	t.Parallel()
	// Pins the spot order amount mapping: origQty is the base quantity and belongs in Amount, while
	// cummulativeQuoteQty is a quote figure and belongs in QuoteAmount. GetActiveOrders and GetOrderHistory
	// already map the same payload this way.
	t.Run("amount is the base quantity", func(t *testing.T) {
		t.Parallel()
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"symbol":"BTCUSDT","orderId":"1","price":"20000","origQty":"0.5","executedQty":"0.2","cummulativeQuoteQty":"4000","status":"PARTIALLY_FILLED","type":"LIMIT","side":"BUY"}`))
		}))
		detail, err := e.GetOrderInfo(t.Context(), "1", spotTradablePair, asset.Spot)
		require.NoError(t, err, "GetOrderInfo must not error")
		assert.Equal(t, 0.5, detail.Amount, "Amount should carry origQty, the base quantity")
		assert.Equal(t, 4000.0, detail.QuoteAmount, "QuoteAmount should carry cummulativeQuoteQty")
		assert.Zero(t, detail.ContractAmount, "a spot order has no contract amount")
		assert.Equal(t, 0.2, detail.ExecutedAmount, "ExecutedAmount should carry executedQty")
		assert.InDelta(t, 0.3, detail.RemainingAmount, 1e-9, "RemainingAmount should be origQty minus executedQty")
	})

	// GetOrderInfo reports the requested pair (not one re-split from the concatenated response symbol) and both
	// timestamps. The Query Order response carries time and updateTime but no transactTime (that field only exists
	// on the New Order response), so reading LastUpdated from transactTime left both timestamps at the zero time.
	t.Run("pair and timestamps", func(t *testing.T) {
		t.Parallel()
		metalUSDT := currency.NewPair(currency.NewCode("METAL"), currency.USDT)

		t.Run("both timestamps present", func(t *testing.T) {
			t.Parallel()
			e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"symbol":"METALUSDT","orderId":"1","clientOrderId":"c1","price":"2.5","origQty":"10","executedQty":"4","cummulativeQuoteQty":"10","type":"LIMIT","side":"BUY","status":"PARTIALLY_FILLED","time":1736409765000,"updateTime":1736409770000}`))
			}))
			detail, err := e.GetOrderInfo(t.Context(), "1", metalUSDT, asset.Spot)
			require.NoError(t, err, "GetOrderInfo must not error")
			assert.Equal(t, currency.NewCode("METAL"), detail.Pair.Base, "Pair base should be METAL, not a mis-split of METALUSDT")
			assert.Equal(t, currency.USDT, detail.Pair.Quote, "Pair quote should be USDT")
			assert.Equal(t, int64(1736409765000), detail.Date.UnixMilli(), "Date should come from the order time")
			assert.Equal(t, int64(1736409770000), detail.LastUpdated.UnixMilli(), "LastUpdated should come from updateTime")
			assert.Equal(t, 10.0, detail.Cost, "Cost should carry the cumulative quote spent, not a zero")
			assert.Equal(t, currency.USDT, detail.CostAsset, "CostAsset should be the quote currency")
		})

		t.Run("updateTime absent falls back to time", func(t *testing.T) {
			t.Parallel()
			e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"symbol":"METALUSDT","orderId":"1","price":"2.5","origQty":"10","executedQty":"0","type":"LIMIT","side":"BUY","status":"NEW","time":1736409765000}`))
			}))
			detail, err := e.GetOrderInfo(t.Context(), "1", metalUSDT, asset.Spot)
			require.NoError(t, err, "GetOrderInfo must not error")
			assert.False(t, detail.LastUpdated.IsZero(), "LastUpdated should not be the zero time when updateTime is absent")
			assert.Equal(t, int64(1736409765000), detail.LastUpdated.UnixMilli(), "LastUpdated should fall back to the order time")
		})
	})

	// GetOrderInfo reports the average fill (cummulativeQuoteQty over executedQty), not the price field, which on
	// a filled market order is the last trade price.
	t.Run("average executed price", func(t *testing.T) {
		t.Parallel()
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(filledMarketOrderSDK77))
		}))
		kas := currency.NewPair(currency.NewCode("KAS"), currency.USDT)
		detail, err := e.GetOrderInfo(t.Context(), "1", kas, asset.Spot)
		require.NoError(t, err, "GetOrderInfo must not error")
		assert.InDelta(t, 0.175137, detail.AverageExecutedPrice, 1e-6, "AverageExecutedPrice should be the average fill, not the price field")
		assert.Equal(t, 0.183503, detail.Price, "Price should still carry the reported price field")
	})

	// GetOrderInfo reads the commission facts from myTrades for a filled order: the Query Order response carries
	// no commission, so the fee amount and its currency come from the fills. The fee currency is taken from the
	// fill (MEXC may charge in base, quote, or the MX token), never assumed, and is left unset when the fills
	// charged a commission disagree on it.
	t.Run("venue fee is read from the fills", func(t *testing.T) {
		t.Parallel()
		kas := currency.NewPair(currency.NewCode("KAS"), currency.USDT)

		// routeVenue serves the Query Order body on the order endpoint and the myTrades body on the trade
		// list endpoint, so one handler drives both REST calls GetOrderInfo makes for a filled order.
		routeVenue := func(order, trades string) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "myTrades") {
					_, _ = w.Write([]byte(trades))
					return
				}
				_, _ = w.Write([]byte(order))
			}
		}

		t.Run("uniform commission asset aggregates fee and currency", func(t *testing.T) {
			t.Parallel()
			orderBody := filledSpotOrderBody
			// clientOrderId is a string on MEXC (e.g. "C02__1"), not a number; the fixture pins the
			// decode contract so a numeric field type would fail here.
			tradesBody := `[{"symbol":"KASUSDT","id":"t1","orderId":"1","clientOrderId":"C02__1","commission":"0.0035","commissionAsset":"USDT","isBuyer":false,"isMaker":true,"price":"0.035","qty":"100","quoteQty":"3.5","time":1736409770000},{"symbol":"KASUSDT","id":"t2","orderId":"1","clientOrderId":"C02__1","commission":"0.0035","commissionAsset":"USDT","isBuyer":false,"isMaker":false,"price":"0.035","qty":"100","quoteQty":"3.5","time":1736409770500}]`
			e := newSignedTestExchange(t, routeVenue(orderBody, tradesBody))
			detail, err := e.GetOrderInfo(t.Context(), "1", kas, asset.Spot)
			require.NoError(t, err, "GetOrderInfo must not error")
			require.Len(t, detail.Trades, 2, "both fills must be mapped onto the order")
			assert.InDelta(t, 0.007, detail.Fee, 1e-9, "Fee should be the sum of the fill commissions")
			assert.Equal(t, currency.USDT, detail.FeeAsset, "FeeAsset should be the fill commission asset")
			assert.Equal(t, "USDT", detail.Trades[0].FeeAsset, "the per-fill commission asset should be carried")
		})

		t.Run("mixed commission assets leave the aggregate currency unset", func(t *testing.T) {
			t.Parallel()
			orderBody := filledSpotOrderBody
			tradesBody := `[{"symbol":"KASUSDT","id":"t1","orderId":"1","commission":"0.0035","commissionAsset":"USDT","price":"0.035","qty":"100","quoteQty":"3.5","time":1736409770000},{"symbol":"KASUSDT","id":"t2","orderId":"1","commission":"0.1","commissionAsset":"MX","price":"0.035","qty":"100","quoteQty":"3.5","time":1736409770500}]`
			e := newSignedTestExchange(t, routeVenue(orderBody, tradesBody))
			detail, err := e.GetOrderInfo(t.Context(), "1", kas, asset.Spot)
			require.NoError(t, err, "GetOrderInfo must not error")
			require.Len(t, detail.Trades, 2, "both fills must be mapped even with mixed commission assets")
			assert.Zero(t, detail.Fee, "no aggregate fee should be reported when the fills are charged in different assets")
			assert.True(t, detail.FeeAsset.IsEmpty(), "the aggregate FeeAsset should be unset when fills disagree, never guessed")
			assert.InDelta(t, 0.0035, detail.Trades[0].Fee, 1e-9, "the per-fill commission should still be reported")
			assert.Equal(t, "USDT", detail.Trades[0].FeeAsset, "the per-fill commission asset should still be reported")
			assert.Equal(t, "MX", detail.Trades[1].FeeAsset, "the per-fill commission asset should still be reported")
		})

		t.Run("a fill charged nothing has no say in the fee asset", func(t *testing.T) {
			t.Parallel()
			tradesBody := `[{"symbol":"KASUSDT","id":"t1","orderId":"1","commission":"0.0035","commissionAsset":"USDT","price":"0.035","qty":"100","quoteQty":"3.5","time":1736409770000},{"symbol":"KASUSDT","id":"t2","orderId":"1","commission":"0","commissionAsset":"MX","price":"0.035","qty":"100","quoteQty":"3.5","time":1736409770500}]`
			e := newSignedTestExchange(t, routeVenue(filledSpotOrderBody, tradesBody))
			detail, err := e.GetOrderInfo(t.Context(), "1", kas, asset.Spot)
			require.NoError(t, err, "GetOrderInfo must not error")
			assert.InDelta(t, 0.0035, detail.Fee, 1e-9, "Fee should be the commission of the fill charged")
			assert.Equal(t, currency.USDT, detail.FeeAsset, "FeeAsset should be the asset of the fill charged")
		})

		t.Run("fills charged nothing keep their asset", func(t *testing.T) {
			t.Parallel()
			tradesBody := `[{"symbol":"KASUSDT","id":"t1","orderId":"1","commission":"0","commissionAsset":"USDT","price":"0.035","qty":"100","quoteQty":"3.5","time":1736409770000},{"symbol":"KASUSDT","id":"t2","orderId":"1","commission":"0","commissionAsset":"USDT","price":"0.035","qty":"100","quoteQty":"3.5","time":1736409770500}]`
			e := newSignedTestExchange(t, routeVenue(filledSpotOrderBody, tradesBody))
			detail, err := e.GetOrderInfo(t.Context(), "1", kas, asset.Spot)
			require.NoError(t, err, "GetOrderInfo must not error")
			assert.Zero(t, detail.Fee, "Fee should be zero when no fill was charged")
			assert.Equal(t, currency.USDT, detail.FeeAsset, "FeeAsset should be the asset the fills name")
		})

		t.Run("no fills leaves fee unenriched without a trade call", func(t *testing.T) {
			t.Parallel()
			orderBody := `{"symbol":"KASUSDT","orderId":"1","price":"0.035","origQty":"200","executedQty":"0","cummulativeQuoteQty":"0","type":"LIMIT","side":"SELL","status":"NEW","time":1736409765000}`
			e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.NotContains(t, r.URL.Path, "myTrades", "myTrades should not be called for an order with no fills")
				_, _ = w.Write([]byte(orderBody))
			}))
			detail, err := e.GetOrderInfo(t.Context(), "1", kas, asset.Spot)
			require.NoError(t, err, "GetOrderInfo must not error")
			assert.Empty(t, detail.Trades, "no trades should be attached when the order has not filled")
			assert.Zero(t, detail.Fee, "Fee should stay zero when there is nothing to enrich")
		})

		t.Run("myTrades failure does not sink the order lookup", func(t *testing.T) {
			t.Parallel()
			orderBody := filledSpotOrderBody
			e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "myTrades") {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				_, _ = w.Write([]byte(orderBody))
			}))
			detail, err := e.GetOrderInfo(t.Context(), "1", kas, asset.Spot)
			require.NoError(t, err, "a myTrades failure must not fail the order lookup")
			assert.Empty(t, detail.Trades, "no trades should be attached when myTrades fails")
			assert.Equal(t, order.Filled, detail.Status, "the base order should still be reported")
		})

		t.Run("empty myTrades is retried before giving up", func(t *testing.T) {
			t.Parallel()
			// MEXC can mark an order filled a moment before its fills appear in myTrades. The first
			// lookup returns no fills; the retry finds them and the commission is materialised.
			orderBody := filledSpotOrderBody
			tradesBody := `[{"symbol":"KASUSDT","id":"t1","orderId":"1","commission":"0.007","commissionAsset":"USDT","price":"0.035","qty":"200","quoteQty":"7","time":1736409770000}]`
			var tradeCalls atomic.Int64
			e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "myTrades") {
					if tradeCalls.Add(1) == 1 {
						_, _ = w.Write([]byte(`[]`)) // first lookup: fills not visible yet
						return
					}
					_, _ = w.Write([]byte(tradesBody))
					return
				}
				_, _ = w.Write([]byte(orderBody))
			}))
			detail, err := e.GetOrderInfo(t.Context(), "1", kas, asset.Spot)
			require.NoError(t, err, "GetOrderInfo must not error")
			assert.GreaterOrEqual(t, tradeCalls.Load(), int64(2), "an empty myTrades result should be retried")
			require.Len(t, detail.Trades, 1, "the retry must pick up the fill")
			assert.InDelta(t, 0.007, detail.Fee, 1e-9, "Fee should be materialised from the retried lookup")
			assert.Equal(t, currency.USDT, detail.FeeAsset, "FeeAsset should be materialised from the retried lookup")
		})

		t.Run("persistently empty myTrades retries once and gives up", func(t *testing.T) {
			t.Parallel()
			// The fills never surface. The lookup makes exactly one retry and then returns the base order
			// without commission rather than polling the venue repeatedly.
			orderBody := filledSpotOrderBody
			var tradeCalls atomic.Int64
			e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "myTrades") {
					tradeCalls.Add(1)
					_, _ = w.Write([]byte(`[]`))
					return
				}
				_, _ = w.Write([]byte(orderBody))
			}))
			detail, err := e.GetOrderInfo(t.Context(), "1", kas, asset.Spot)
			require.NoError(t, err, "an empty myTrades result must not fail the order lookup")
			assert.Equal(t, int64(2), tradeCalls.Load(), "an empty lookup should be retried exactly once, not polled")
			assert.Empty(t, detail.Trades, "no trades should be attached when the fills never surface")
			assert.Zero(t, detail.Fee, "Fee should stay zero when there is nothing to enrich")
		})

		t.Run("cancellation during the retry wait abandons the lookup", func(t *testing.T) {
			t.Parallel()
			// The first lookup is empty; the context is cancelled during the retry wait, so the lookup
			// returns at once instead of running the wait out and does not make a second call.
			orderBody := filledSpotOrderBody
			var tradeCalls atomic.Int64
			served := make(chan struct{})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "myTrades") {
					tradeCalls.Add(1)
					_, _ = w.Write([]byte(`[]`))
					select {
					case <-served:
					default:
						close(served)
					}
					return
				}
				_, _ = w.Write([]byte(orderBody))
			}))
			var cancelledAt atomic.Int64
			go func() {
				<-served
				// Let the first lookup finish and enter the retry wait before cancelling it.
				time.Sleep(50 * time.Millisecond)
				cancelledAt.Store(time.Now().UnixNano())
				cancel()
			}()
			detail, err := e.GetOrderInfo(ctx, "1", kas, asset.Spot)
			// Measured from the cancellation rather than the start of the lookup: the absolute elapsed time
			// also carries the HTTP round trips and the 50ms hand-off, which a loaded runner inflates past
			// any ceiling. Time from cancel to return is ~0 when the wait is abandoned and the remainder of
			// the full second when it is not.
			sinceCancel := time.Since(time.Unix(0, cancelledAt.Load()))
			require.NoError(t, err, "a cancelled retry wait must not fail the order lookup")
			assert.Equal(t, int64(1), tradeCalls.Load(), "the lookup should stop at the first call when the wait is cancelled")
			assert.Less(t, sinceCancel, 500*time.Millisecond, "the retry wait should be abandoned as soon as the context is cancelled rather than run its full second")
			assert.Empty(t, detail.Trades, "no trades should be attached when the wait is cancelled")
		})
	})

	// The commission fill lookup requests the documented maximum page so an order with more than the default ten
	// fills does not report a short commission.
	t.Run("fill lookup asks for the largest page", func(t *testing.T) {
		t.Parallel()
		kas := currency.NewPair(currency.NewCode("KAS"), currency.USDT)
		var limit string
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "myTrades") {
				limit = r.URL.Query().Get("limit")
				_, _ = w.Write([]byte(`[{"symbol":"KASUSDT","id":"t1","orderId":"1","commission":"0.007","commissionAsset":"USDT","price":"0.035","qty":"200","quoteQty":"7","time":1736409770000}]`))
				return
			}
			_, _ = w.Write([]byte(filledSpotOrderBody))
		}))
		_, err := e.GetOrderInfo(t.Context(), "1", kas, asset.Spot)
		require.NoError(t, err, "GetOrderInfo must not error")
		assert.Equal(t, "1000", limit, "the fill lookup should request the documented maximum page, not the default")
	})

	// Reads the commission of an order with more fills than one myTrades request returns. The venue answers
	// myTrades with at most limit fills, newest first, stamped to the second and with string ids that do not
	// follow the fills' order, and reads startTime and endTime to the millisecond. The order's time carries
	// milliseconds.
	t.Run("every fill page is read", func(t *testing.T) {
		t.Parallel()
		created := time.Date(2026, 9, 25, 10, 0, 0, 366*int(time.Millisecond), time.UTC)
		for _, tc := range []struct {
			name      string
			fills     int
			perSecond int
			// wantFee is the commission of the fills that can be read, or zero when the page cap stops the read
			wantFee float64
			// maxCalls is the most myTrades requests the read should take
			maxCalls int64
		}{
			{"1001 fills", 1001, 3, 1001, accountTradesMaxPages},
			{"2500 fills", 2500, 3, 2500, accountTradesMaxPages},
			{"pages meeting part-way through a second", 1500, 600, 1500, accountTradesMaxPages},
			// Only a page of the fills in a second holding more than a page can be read.
			{"more fills in one second than a page", 1500, 1500, 1000, 2},
			{"seconds holding a page each", 2500, 1000, 2500, accountTradesMaxPages},
			{"seconds holding more than a page each", 2500, 1200, 2100, accountTradesMaxPages},
			{"more pages than are read", 30000, 10, 0, accountTradesMaxPages},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				// Fill i is stamped perSecond fills to a second from the second the order was created in, charged
				// 1 USDT for 1 KAS, and its id is scrambled so that it does not follow the fills' order.
				stamp := func(i int) int64 {
					return created.Truncate(time.Second).Add(time.Duration(i/tc.perSecond) * time.Second).UnixMilli()
				}
				id := func(i int) string { return strconv.Itoa(i*7919%100003) + "X" + strconv.Itoa(i%3) }
				var calls atomic.Int64
				ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if !strings.Contains(r.URL.Path, "myTrades") {
						_, _ = w.Write([]byte(`{"symbol":"KASUSDT","orderId":"1","price":"0.035","origQty":"` + strconv.Itoa(tc.fills) + `","executedQty":"` + strconv.Itoa(tc.fills) + `","cummulativeQuoteQty":"1","type":"LIMIT","side":"SELL","status":"FILLED","time":` + strconv.FormatInt(created.UnixMilli(), 10) + `}`))
						return
					}
					calls.Add(1)
					q := r.URL.Query()
					assert.Equal(t, "1", q.Get("orderId"), "every myTrades request should name the order")
					from, err := strconv.ParseInt(q.Get("startTime"), 10, 64)
					if err != nil {
						from = 0
					}
					to, err := strconv.ParseInt(q.Get("endTime"), 10, 64)
					if err != nil {
						to = math.MaxInt64
					}
					limit, err := strconv.Atoi(q.Get("limit"))
					if err != nil {
						limit = 10
					}
					var rows []string
					for i := tc.fills - 1; i >= 0 && len(rows) < limit; i-- {
						if ms := stamp(i); ms >= from && ms <= to {
							rows = append(rows, `{"symbol":"KASUSDT","id":"`+id(i)+`","orderId":"1","commission":"1","commissionAsset":"USDT","price":"0.035","qty":"1","quoteQty":"0.035","time":`+strconv.FormatInt(ms, 10)+`}`)
						}
					}
					_, _ = w.Write([]byte("[" + strings.Join(rows, ",") + "]"))
				}))
				detail, err := ex.GetOrderInfo(t.Context(), "1", currency.NewPair(currency.NewCode("KAS"), currency.USDT), asset.Spot)
				require.NoError(t, err, "GetOrderInfo must not error")
				assert.LessOrEqual(t, calls.Load(), tc.maxCalls, "the fills should be read in a bounded number of requests")
				if tc.wantFee == 0 {
					assert.Less(t, len(detail.Trades), tc.fills, "fills that cannot all be read should be reported as far as they were read")
					assert.Equal(t, float64(len(detail.Trades)), detail.Fee, "the fee should be the commission of the fills that were read, each once")
					return
				}
				require.Len(t, detail.Trades, int(tc.wantFee), "every fill that can be read must be read once")
				assert.Equal(t, tc.wantFee, detail.Fee, "Fee should be the commission of every fill read")
				assert.Equal(t, currency.USDT, detail.FeeAsset, "FeeAsset should be the fills' commission asset")
			})
		}
	})

	// Stops reading an order's fills when myTrades answers a windowed read with fills outside the window, rather
	// than reading the same page up to the request bound.
	t.Run("stops when the window is ignored", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int64
		ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.Contains(r.URL.Path, "myTrades") {
				_, _ = w.Write([]byte(`{"symbol":"KASUSDT","orderId":"1","origQty":"3000","executedQty":"3000","type":"LIMIT","side":"SELL","status":"FILLED","time":1790330400366}`))
				return
			}
			calls.Add(1)
			rows := make([]string, 0, accountTradesPageLimit)
			for i := 2999; i >= 2000; i-- {
				rows = append(rows, `{"id":"`+strconv.Itoa(i)+`","orderId":"1","commission":"1","commissionAsset":"USDT","qty":"1","time":`+strconv.FormatInt(1790330400000+int64(i/3)*1000, 10)+`}`)
			}
			_, _ = w.Write([]byte("[" + strings.Join(rows, ",") + "]"))
		}))
		detail, err := ex.GetOrderInfo(t.Context(), "1", currency.NewPair(currency.NewCode("KAS"), currency.USDT), asset.Spot)
		require.NoError(t, err, "GetOrderInfo must not error")
		assert.Len(t, detail.Trades, accountTradesPageLimit, "the fills read before the window was ignored should be kept")
		assert.Equal(t, int64(2), calls.Load(), "a page answered outside its window should end the reads")
	})

	// A stop order's trigger price (stopPrice) is reported on the domain order.
	t.Run("trigger price", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, jsonHandler(t, map[string]string{
			"order": `{"symbol":"BTCUSDT","orderId":"1","price":"19000","origQty":"1","executedQty":"0",` +
				`"type":"STOP_LIMIT","side":"SELL","status":"NEW","stopPrice":"18000","time":1704067200000}`,
		}), liveReadOnly)
		orderID := "1"
		if !mockTests {
			history, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{
				AssetType: asset.Spot, Pairs: currency.Pairs{spotTradablePair}, Side: order.AnySide, Type: order.AnyType,
			})
			require.NoError(t, err, "GetOrderHistory must not error")
			if len(history) == 0 {
				t.Skipf("the account has no %s order to look up", spotTradablePair)
			}
			orderID = history[0].OrderID
		}
		detail, err := ex.GetOrderInfo(t.Context(), orderID, spotTradablePair, asset.Spot)
		require.NoError(t, err, "GetOrderInfo must not error")
		if !mockTests {
			assert.Equal(t, orderID, detail.OrderID, "the order looked up should be returned")
			assert.True(t, detail.Pair.Equal(spotTradablePair), "the order should carry its pair")
			return
		}
		assert.Equal(t, 18000.0, detail.TriggerPrice, "TriggerPrice should carry the stop price")
		assert.Equal(t, order.StopLimit, detail.Type, "a STOP_LIMIT order should map to StopLimit")
	})

	t.Run("futures live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		result, err := ex.GetOrderInfo(t.Context(), "739106551624717312", futuresTradablePair, asset.Futures)
		require.NoError(t, answeredOnMerits(err), "GetOrderInfo must be answered on its merits")
		if err == nil && result != nil {
			assert.Equal(t, "739106551624717312", result.OrderID, "the order returned should be the one asked for")
		}
	})
	// The checks below run on e after the futures case's calls, so this one runs on an exchange not yet called
	t.Run("pair refused on an exchange not yet called", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		_, err := ex.GetOrderInfo(t.Context(), "12342", currency.EMPTYPAIR, asset.Spot)
		require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)
	})
	t.Run("futures order pair", func(t *testing.T) {
		t.Parallel()
		ethUSDT := currency.NewPairWithDelimiter("ETH", "USDT", currency.UnderscoreDelimiter)
		for _, tc := range []struct {
			name   string
			symbol string
			pair   currency.Pair
			exp    currency.Pair
		}{
			{name: "unresolved symbol takes the caller's pair", symbol: "UNLISTED", pair: currency.NewBTCUSD().Lower(), exp: futuresInversePair},
			{name: "unresolved symbol takes an unavailable caller's pair", symbol: "UNLISTED", pair: currency.NewPair(currency.ETH, currency.USDT), exp: ethUSDT},
			{name: "available symbol wins over the caller's pair", symbol: "BTC_USD", pair: currency.NewBTCUSDT(), exp: futuresInversePair},
			{name: "unavailable symbol wins over the caller's pair", symbol: "ETH_USDT", pair: currency.NewBTCUSDT(), exp: ethUSDT},
			{name: "available symbol without a caller's pair", symbol: "BTC_USD", pair: currency.EMPTYPAIR, exp: futuresInversePair},
			{name: "unavailable symbol without a caller's pair", symbol: "ETH_USDT", pair: currency.EMPTYPAIR, exp: ethUSDT},
			{name: "unresolved symbol without a caller's pair", symbol: "UNLISTED", pair: currency.EMPTYPAIR},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
					method: http.MethodGet,
					path:   "private/order/get/42",
					data:   `{"orderId":"42","symbol":"` + tc.symbol + `","dealVol":0}`,
				}), liveUnavailable)
				detail, err := ex.GetOrderInfo(t.Context(), "42", tc.pair, asset.Futures)
				if tc.exp.IsEmpty() {
					require.ErrorContains(t, err, "delimiter not found", "GetOrderInfo must return why the symbol has no pair")
					return
				}
				require.NoError(t, err, "GetOrderInfo must not error")
				assert.Equal(t, tc.exp, detail.Pair, "GetOrderInfo should report the order under the expected pair")
				assert.Equal(t, "42", detail.OrderID, "GetOrderInfo should report the order asked for")
				assert.Equal(t, ex.Name, detail.Exchange, "GetOrderInfo should report the order's exchange")
				assert.Equal(t, asset.Futures, detail.AssetType, "GetOrderInfo should report the order's asset")
			})
		}
	})
	// Serial, and before the checks below: its calls on e come first, as they could when it was a test of its own, so
	// a call that kept a request for the next fails those checks
	t.Run("futures", func(t *testing.T) {
		_, err := e.GetOrderInfo(t.Context(), "", futuresTradablePair, asset.Futures)
		require.ErrorIs(t, err, order.ErrOrderIDNotSet)

		ex := testExchangeFor(t, futuresHandler(t, futuresContractsRoute, futuresRoute{
			method: http.MethodGet,
			path:   "private/order/get/739106551624717312",
			data:   futuresFilledOrderReply,
		}, futuresRoute{
			method: http.MethodGet,
			path:   "private/order/deal_details/739106551624717312",
			data: `[{"id":"9466823344","symbol":"BTC_USDT","side":1,"vol":5,"price":109777.5,"fee":0.0329,"feeCurrency":"USDT",` +
				`"profit":0,"category":1,"orderId":"739106551624717312","timestamp":1761887134000,"taker":true}]`,
		}), liveUnavailable)
		detail, err := ex.GetOrderInfo(t.Context(), "739106551624717312", futuresTradablePair, asset.Futures)
		require.NoError(t, err, "GetOrderInfo must not error for futures")
		// An opening long is a buy, its amounts are in contracts and its cost is their value in the quote currency
		exp := futuresFilledOrderDetail(ex.Name)
		exp.Trades = []order.TradeHistory{{
			Price:     109777.5,
			Amount:    5,
			Fee:       0.0329,
			Exchange:  ex.Name,
			TID:       "9466823344",
			Side:      order.Buy,
			Timestamp: time.UnixMilli(1761887134000),
			FeeAsset:  "USDT",
		}}
		assert.Equal(t, exp, detail, "the order and its fill should be mapped")
	})
	_, err := e.GetOrderInfo(t.Context(), "12342", currency.EMPTYPAIR, asset.Spot)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	// Serial: it reuses err for its checks against e after the one above
	t.Run("spot live", func(t *testing.T) {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		// See TestGetOrderByID: the order does not exist and the tests may not create one.
		if _, err = e.GetOrderInfo(t.Context(), "12342", spotTradablePair, asset.Spot); err != nil {
			assert.ErrorContains(t, err, "Order does not exist", "the only acceptable failure is the order being absent")
		}

		// Not ErrAssetNotSet: the asset is set, it is options, which this exchange does not support.
		_, err = e.GetOrderInfo(t.Context(), "12342", spotTradablePair, asset.Options)
		assert.ErrorIs(t, err, asset.ErrNotSupported)
	})
}

func TestTradesForOrder(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, 9, 25, 10, 0, 0, 366*int(time.Millisecond), time.UTC)
	// Every amount differs, the quote quantity from price times quantity too, and the side and liquidity vary with the
	// fill's ID, so a field read from another or worked out shows
	fill := func(id int, at time.Time) string {
		return `{"symbol":"BTCUSDT","id":"` + strconv.Itoa(id) + `","orderId":"1","commission":"0.5","commissionAsset":"USDT","price":"25000","qty":"2",` +
			`"quoteQty":"50000.5","isBuyer":` + strconv.FormatBool(id%2 == 0) + `,"isMaker":` + strconv.FormatBool(id%3 == 0) + `,"time":` + strconv.FormatInt(at.UnixMilli(), 10) + `}`
	}
	filledTrade := func(ex *Exchange, id int, at time.Time) order.TradeHistory {
		side := order.Sell
		if id%2 == 0 {
			side = order.Buy
		}
		return order.TradeHistory{
			Price: 25000, Amount: 2, Fee: 0.5, Exchange: ex.Name, TID: strconv.Itoa(id), Side: side, IsMaker: id%3 == 0,
			Timestamp: time.UnixMilli(at.UnixMilli()), FeeAsset: "USDT", Total: 50000.5,
		}
	}
	// pages answers the myTrades reads in turn with the pages given, recording each read's query
	pages := func(t *testing.T, pages ...string) (*Exchange, func() []url.Values) {
		t.Helper()
		var mu sync.Mutex
		var queries []url.Values
		ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodGet, r.Method, "tradesForOrder should read the account's trades with GET")
			assert.Equal(t, "/api/v3/myTrades", r.URL.Path, "tradesForOrder should read the account's trade list")
			mu.Lock()
			queries = append(queries, r.URL.Query())
			read := len(queries)
			mu.Unlock()
			if !assert.LessOrEqual(t, read, len(pages), "tradesForOrder should read no more pages than the venue holds") {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_, _ = w.Write([]byte(pages[read-1]))
		}))
		return ex, func() []url.Values {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(queries)
		}
	}

	t.Run("reads the order's fills", func(t *testing.T) {
		t.Parallel()
		ex, queries := pages(t, "["+fill(3, created)+","+fill(2, created)+"]")
		trades, fee, feeAsset := ex.tradesForOrder(t.Context(), currency.NewBTCUSDT(), "1", created, decimal.NewFromInt(4))
		assert.Equal(t, []order.TradeHistory{filledTrade(ex, 3, created), filledTrade(ex, 2, created)}, trades, "tradesForOrder should return each fill as a trade, in the order read")
		assert.Equal(t, 1.0, fee, "tradesForOrder should total the fills' commission")
		assert.Equal(t, currency.USDT, feeAsset, "tradesForOrder should name the fills' commission asset")
		reads := queries()
		require.Len(t, reads, 1, "tradesForOrder must read a page short of the limit once")
		for key, want := range map[string]string{"symbol": "BTCUSDT", "orderId": "1", "limit": "1000", "startTime": "", "endTime": ""} {
			assert.Equalf(t, want, reads[0].Get(key), "the read should send %s %q", key, want)
		}
	})

	t.Run("reads on in a window after a full page", func(t *testing.T) {
		t.Parallel()
		second := created.Truncate(time.Second).Add(time.Second)
		full := make([]string, accountTradesPageLimit)
		for i := range full {
			full[i] = fill(i+2, second)
		}
		for _, tc := range []struct {
			name, window string
		}{
			// The windowed read covers the full page's second again, so it can repeat a fill already read. The repeat
			// carries another commission, so the copy kept shows.
			{name: "a fill read again is kept once", window: "[" + strings.Replace(fill(2, second), `"commission":"0.5"`, `"commission":"0.7"`, 1) + "," + fill(1, created) + "]"},
			{name: "a window holding one fill", window: "[" + fill(1, created) + "]"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, queries := pages(t, "["+strings.Join(full, ",")+"]", tc.window)
				trades, fee, _ := ex.tradesForOrder(t.Context(), currency.NewBTCUSDT(), "1", created, decimal.NewFromInt(2*(accountTradesPageLimit+1)))
				exp := make([]order.TradeHistory, 0, accountTradesPageLimit+1)
				for i := range accountTradesPageLimit {
					exp = append(exp, filledTrade(ex, i+2, second))
				}
				exp = append(exp, filledTrade(ex, 1, created))
				assert.Equal(t, exp, trades, "tradesForOrder should return each fill of both reads once, as first read, in the order read")
				assert.Equal(t, 0.5*float64(accountTradesPageLimit+1), fee, "tradesForOrder should total the commission of each fill once")
				reads := queries()
				require.Len(t, reads, 2, "tradesForOrder must read on once after a full page")
				for key, want := range map[string]string{
					"symbol":    "BTCUSDT",
					"orderId":   "1",
					"limit":     "1000",
					"startTime": strconv.FormatInt(created.Truncate(time.Second).UnixMilli(), 10),
					"endTime":   strconv.FormatInt(second.Add(time.Second-time.Millisecond).UnixMilli(), 10),
				} {
					assert.Equalf(t, want, reads[1].Get(key), "the windowed read should send %s %q", key, want)
				}
			})
		}
	})
}

func TestSubmitOrder(t *testing.T) {
	t.Parallel()
	// SubmitOrder reports the pair the caller submitted rather than one re-parsed from the response symbol. The
	// venue echoes the symbol concatenated without a delimiter, and a naive split mis-reads most MEXC symbols
	// (METALUSDT read as MET/ALUSDT).
	t.Run("pair is the one submitted", func(t *testing.T) {
		t.Parallel()
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"symbol":"METALUSDT","orderId":"1","clientOrderId":"c1","price":"2.5","origQty":"10","executedQty":"0","type":"LIMIT","side":"BUY","status":"NEW","transactTime":1736409765052}`))
		}))
		resp, err := e.SubmitOrder(t.Context(), &order.Submit{
			Exchange:  e.Name,
			Pair:      currency.NewPair(currency.NewCode("METAL"), currency.USDT),
			AssetType: asset.Spot,
			Side:      order.Buy,
			Type:      order.Limit,
			Amount:    10,
			Price:     2.5,
		})
		require.NoError(t, err, "SubmitOrder must not error")
		assert.Equal(t, currency.NewCode("METAL"), resp.Pair.Base, "the response pair base should be METAL, not a mis-split of METALUSDT")
		assert.Equal(t, currency.USDT, resp.Pair.Quote, "the response pair quote should be USDT")
	})

	// Covers MEXC's create-order ACK, which carries an orderId but no status field (unlike Binance). A populated
	// OrderID from a successful NewOrder means the order was placed, so the response must report a placed status
	// and WasOrderPlaced() must be true; otherwise a filled market order is mis-read as never placed.
	t.Run("placed when the status is absent", func(t *testing.T) {
		t.Parallel()
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"symbol":"KASUSDT","orderId":"C02__728298455591530497024","clientOrderId":"sbo000045","price":"0","origQty":"171.65","executedQty":"0","type":"MARKET","side":"BUY","transactTime":1736409765052}`))
		}))
		resp, err := e.SubmitOrder(t.Context(), &order.Submit{
			Exchange:  e.Name,
			Pair:      currency.NewPair(currency.NewCode("KAS"), currency.USDT),
			AssetType: asset.Spot,
			Side:      order.Buy,
			Type:      order.Market,
			Amount:    171.65,
		})
		require.NoError(t, err, "SubmitOrder must not error")
		require.NotEmpty(t, resp.OrderID, "the venue order id must be reported")
		assert.Equal(t, order.New, resp.Status, "an accepted order with an id should report a placed status, not UnknownStatus")
		// The engine derives its Detail from this SubmitResponse (DeriveDetail copies Status), and
		// order_placed on the gRPC boundary is Detail.WasOrderPlaced(): prove the status maps to placed.
		assert.True(t, (&order.Detail{Status: resp.Status}).WasOrderPlaced(), "the derived detail should report the order as placed")
	})

	// SubmitOrder falls back to the request client id when the New Order ACK omits clientOrderId, which MEXC does
	// not echo.
	t.Run("client order ID is reported", func(t *testing.T) {
		t.Parallel()
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"symbol":"KASUSDT","orderId":"C02__728298455591530497024","price":"0","origQty":"171.65","executedQty":"0","type":"MARKET","side":"BUY","transactTime":1736409765052}`))
		}))
		resp, err := e.SubmitOrder(t.Context(), &order.Submit{
			Exchange:      e.Name,
			Pair:          currency.NewPair(currency.NewCode("KAS"), currency.USDT),
			AssetType:     asset.Spot,
			Side:          order.Buy,
			Type:          order.Market,
			Amount:        171.65,
			ClientOrderID: "sbo000045",
		})
		require.NoError(t, err, "SubmitOrder must not error")
		assert.Equal(t, "sbo000045", resp.ClientOrderID, "the response should report the request client id when the ACK omits it")
	})

	// The response falls back to the submitted client order ID, so only the request shows whether it was sent
	t.Run("spot sends the submitted fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			submit order.Submit
			reply  string
			want   url.Values
		}{
			{
				name:   "a limit order with a client order ID",
				submit: order.Submit{Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell, Type: order.Limit, Amount: 0.5, Price: 25000, ClientOrderID: "sbo000046"},
				reply:  `{"symbol":"BTCUSDT","orderId":"1","type":"LIMIT","side":"SELL","status":"NEW"}`,
				want:   url.Values{"symbol": {"BTCUSDT"}, "newClientOrderId": {"sbo000046"}, "side": {"SELL"}, "type": {"LIMIT"}, "quantity": {"0.5"}, "price": {"25000"}},
			},
			{
				name:   "a market order by quote amount",
				submit: order.Submit{Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Market, QuoteAmount: 50},
				reply:  `{"symbol":"BTCUSDT","orderId":"1","origQty":"0.001","type":"MARKET","side":"BUY","status":"NEW"}`,
				want:   url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"MARKET"}, "quoteOrderQty": {"50"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, tc.reply, func(ex *Exchange) error {
					submit := tc.submit
					submit.Exchange = ex.Name
					_, err := ex.SubmitOrder(t.Context(), &submit)
					return err
				}, http.MethodPost, "/api/v3/order", tc.want)
			})
		}
	})

	// The order side is mapped to MEXC's BUY/SELL enum: a long side (Bid/Buy/Long) must reach the venue as BUY,
	// not the order.Side string (BID/LONG), and an unset side must be rejected rather than sent as UNKNOWN.
	t.Run("side maps to the venue enum", func(t *testing.T) {
		t.Parallel()
		kas := currency.NewPair(currency.NewCode("KAS"), currency.USDT)
		var sentSide string
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sentSide = r.URL.Query().Get("side")
			_, _ = w.Write([]byte(`{"symbol":"KASUSDT","orderId":"1","clientOrderId":"c1","price":"0.03","origQty":"100","executedQty":"0","type":"LIMIT","side":"BUY","status":"NEW","transactTime":1736409765052}`))
		}))
		_, err := e.SubmitOrder(t.Context(), &order.Submit{
			Exchange: e.Name, Pair: kas, AssetType: asset.Spot, Side: order.Bid, Type: order.Limit, Amount: 100, Price: 0.03,
		})
		require.NoError(t, err, "SubmitOrder must not error")
		assert.Equal(t, "BUY", sentSide, "a long side should reach MEXC as BUY, not BID")

		_, err = e.SubmitOrder(t.Context(), &order.Submit{
			Exchange: e.Name, Pair: kas, AssetType: asset.Spot, Side: order.UnknownSide, Type: order.Limit, Amount: 100, Price: 0.03,
		})
		require.ErrorIs(t, err, order.ErrSideIsInvalid, "an unset side must be rejected, not sent as UNKNOWN")
	})

	// Stamps each submitted order with its acknowledgement's transactTime, the time the venue created it, whatever
	// the order's type
	t.Run("order is dated", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			ack    string
			submit order.Submit
		}{
			{
				name:   "limit",
				ack:    `{"symbol":"BTCUSDT","orderId":"L1","orderListId":-1,"price":"50000","origQty":"0.001","type":"LIMIT","side":"BUY","transactTime":1666676533741}`,
				submit: order.Submit{Type: order.Limit, Side: order.Buy, Amount: 0.001, Price: 50000},
			},
			{
				name:   "market",
				ack:    `{"symbol":"BTCUSDT","orderId":"M1","orderListId":-1,"price":"0","origQty":"0.001","type":"MARKET","side":"SELL","transactTime":1666676533741}`,
				submit: order.Submit{Type: order.Market, Side: order.Sell, Amount: 0.001},
			},
			{
				name:   "post-only",
				ack:    `{"symbol":"BTCUSDT","orderId":"P1","orderListId":-1,"price":"50000","origQty":"0.001","type":"LIMIT_MAKER","side":"BUY","transactTime":1666676533741}`,
				submit: order.Submit{Type: order.Limit, TimeInForce: order.PostOnly, Side: order.Buy, Amount: 0.001, Price: 50000},
			},
			{
				name:   "immediate or cancel",
				ack:    `{"symbol":"BTCUSDT","orderId":"I1","orderListId":-1,"price":"50000","origQty":"0.001","type":"IMMEDIATE_OR_CANCEL","side":"SELL","transactTime":1666676533741}`,
				submit: order.Submit{Type: order.Limit, TimeInForce: order.ImmediateOrCancel, Side: order.Sell, Amount: 0.001, Price: 50000},
			},
			{
				name:   "fill or kill",
				ack:    `{"symbol":"BTCUSDT","orderId":"F1","orderListId":-1,"price":"50000","origQty":"0.001","type":"FILL_OR_KILL","side":"BUY","transactTime":1666676533741}`,
				submit: order.Submit{Type: order.Limit, TimeInForce: order.FillOrKill, Side: order.Buy, Amount: 0.001, Price: 50000},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, _ = w.Write([]byte(tc.ack))
				}))
				s := tc.submit
				s.Exchange, s.Pair, s.AssetType = ex.Name, currency.NewBTCUSDT(), asset.Spot
				resp, err := ex.SubmitOrder(t.Context(), &s)
				require.NoError(t, err, "SubmitOrder must not error")
				assert.Equal(t, int64(1666676533741), resp.Date.UnixMilli(), "Date should be the acknowledgement's transactTime")
			})
		}
	})

	// Reads back a market order acknowledged with origQty 0, as MEXC can acknowledge one sized by its quote
	// amount: without a quantity the order manager never polls it, so it would stay New. A read-back that fails
	// leaves the acknowledgement as it was, since the order was placed all the same.
	t.Run("market order without a quantity is read back", func(t *testing.T) {
		t.Parallel()
		const filled = `{"symbol":"BTCUSDT","orderId":"Q1","orderListId":-1,"price":"0.183503","origQty":"32.69","executedQty":"32.69",` +
			`"cummulativeQuoteQty":"5.72522853","status":"FILLED","type":"MARKET","side":"BUY","time":1717705054000,"updateTime":1717705054000}`
		for _, tc := range []struct {
			name, origQty, readBackReply string
			readBack                     bool
			status                       order.Status
			amount                       float64
		}{
			{name: "acknowledged without a quantity", origQty: "0", readBackReply: filled, readBack: true, status: order.Filled, amount: 32.69},
			{name: "acknowledged with a quantity", origQty: "32.69", readBackReply: filled, status: order.New, amount: 32.69},
			{name: "read back fails", origQty: "0", readBack: true, status: order.New},
			{name: "read back is null", origQty: "0", readBackReply: "null", readBack: true, status: order.New},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var readBack atomic.Bool
				ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodGet {
						readBack.Store(true)
						if tc.readBackReply == "" {
							http.Error(w, `{"code":-2013,"msg":"Order does not exist."}`, http.StatusBadRequest)
							return
						}
						_, _ = w.Write([]byte(tc.readBackReply))
						return
					}
					_, _ = w.Write([]byte(`{"symbol":"BTCUSDT","orderId":"Q1","orderListId":-1,"price":"0.183503","origQty":"` + tc.origQty +
						`","type":"MARKET","side":"BUY","transactTime":1717705054066}`))
				}))
				resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Market, QuoteAmount: 6})
				require.NoError(t, err, "SubmitOrder must not error")
				assert.Equal(t, tc.readBack, readBack.Load(), "the order should be read back only when acknowledged without a quantity")
				assert.Equal(t, tc.status, resp.Status, "Status should be the order's outcome")
				assert.Equal(t, tc.amount, resp.Amount, "Amount should be the order's quantity")
			})
		}
		ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`null`))
		}))
		err := ex.readBackMarketOrder(t.Context(), &order.SubmitResponse{Pair: currency.NewBTCUSDT(), OrderID: "Q1", Status: order.New})
		assert.ErrorIs(t, err, common.ErrNoResponse, "a null read-back should be reported")
	})

	t.Run("futures live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		ctx := context.WithoutCancel(t.Context())
		// A post-only buy far below the market cannot take an offer, so it rests or is refused
		resp, err := ex.SubmitOrder(t.Context(), &order.Submit{
			Exchange:    ex.Name,
			Pair:        futuresTradablePair,
			AssetType:   asset.Futures,
			Side:        order.Buy,
			Type:        order.Limit,
			TimeInForce: order.PostOnly,
			Price:       liveRestingBuyPrice,
			Amount:      1,
			MarginType:  margin.Isolated,
		})
		if err == nil {
			t.Cleanup(func() {
				err := ex.CancelOrder(ctx, &order.Cancel{OrderID: resp.OrderID, Pair: futuresTradablePair, AssetType: asset.Futures})
				assert.NoError(t, answeredOnMerits(err), "CancelOrder should cancel the placed order or be answered on its merits")
				if id, err := parseFuturesOrderID(resp.OrderID); assert.NoError(t, err, "the placed order's ID should parse") {
					assertLiveOrdersGone(ctx, t, ex, id)
				}
			})
		}
		require.NoError(t, answeredOnMerits(err), "SubmitOrder must be answered on its merits")
		if err == nil {
			assert.NotEmpty(t, resp.OrderID, "the placed order should carry the venue's order ID")
		}
	})
	// The checks below run on e after the futures case's calls, so this one runs on an exchange not yet called
	t.Run("nil refused on an exchange not yet called", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		_, err := ex.SubmitOrder(t.Context(), nil)
		require.ErrorIs(t, err, order.ErrSubmissionIsNil)
	})
	t.Run("spot", func(t *testing.T) {
		t.Parallel()
		type refusal struct {
			s   order.Submit
			err error
		}
		stopLoss := order.RiskManagementModes{StopLoss: order.RiskManagement{Enabled: true, Price: 44000, OrderType: order.Market}}
		refusals := map[string]refusal{
			"stop-loss": {s: order.Submit{Side: order.Buy, Type: order.Limit, Price: 45000, Amount: 0.001, RiskManagementModes: stopLoss}, err: errRiskManagementUnsupported},
			"stop-loss on a post-only order": {
				s:   order.Submit{Side: order.Buy, Type: order.Limit, TimeInForce: order.PostOnly, Price: 45000, Amount: 0.001, RiskManagementModes: stopLoss},
				err: errRiskManagementUnsupported,
			},
			"take-profit on a market sell": {s: order.Submit{
				Side: order.Sell, Type: order.Market, Amount: 0.001,
				RiskManagementModes: order.RiskManagementModes{TakeProfit: order.RiskManagement{Enabled: true, Price: 48000, TriggerPriceType: order.MarkPrice}},
			}, err: errRiskManagementUnsupported},
			"stop entry on a market buy by quote amount": {s: order.Submit{
				Side: order.Buy, Type: order.Market, QuoteAmount: 100,
				RiskManagementModes: order.RiskManagementModes{StopEntry: order.RiskManagement{Enabled: true, Price: 46000}},
			}, err: errRiskManagementUnsupported},
			"risk management mode":                               {s: order.Submit{Side: order.Buy, Type: order.Limit, Price: 45000, Amount: 0.001, RiskManagementModes: order.RiskManagementModes{Mode: "full"}}, err: errRiskManagementUnsupported},
			"slippage tolerance on a market buy by quote amount": {s: order.Submit{Side: order.Buy, Type: order.Market, QuoteAmount: 100, SlippageTolerance: 0.001}, err: errSlippageToleranceUnsupported},
			"negative slippage tolerance":                        {s: order.Submit{Side: order.Sell, Type: order.Market, Amount: 0.001, SlippageTolerance: -0.001}, err: errSlippageToleranceUnsupported},
			"slippage tolerance on a limit order":                {s: order.Submit{Side: order.Sell, Type: order.Limit, Price: 45000, Amount: 0.001, SlippageTolerance: 0.001}, err: errSlippageToleranceUnsupported},
			"slippage tolerance on a fill-or-kill order": {
				s:   order.Submit{Side: order.Sell, Type: order.Limit, TimeInForce: order.FillOrKill, Price: 45000, Amount: 0.001, SlippageTolerance: 0.001},
				err: errSlippageToleranceUnsupported,
			},
		}
		for name, modes := range eachRiskManagementFieldAlone() {
			refusals[name] = refusal{s: order.Submit{Side: order.Buy, Type: order.Limit, Price: 45000, Amount: 0.001, RiskManagementModes: modes}, err: errRiskManagementUnsupported}
		}
		endTime := time.Date(2030, time.January, 2, 3, 4, 5, 0, time.UTC)
		for kind, s := range eachOrderKind() {
			withStopLoss, withSlippage, withTriggerPrice, withEndTime := s, s, s, s
			withStopLoss.RiskManagementModes, withSlippage.SlippageTolerance = stopLoss, 0.001
			withTriggerPrice.TriggerPrice, withEndTime.EndTime = 44000, endTime
			refusals[kind+" order with a stop-loss"] = refusal{s: withStopLoss, err: errRiskManagementUnsupported}
			refusals[kind+" order with a slippage tolerance"] = refusal{s: withSlippage, err: errSlippageToleranceUnsupported}
			refusals[kind+" order with a trigger price"] = refusal{s: withTriggerPrice, err: errTriggerPriceUnsupported}
			refusals[kind+" order with an end time"] = refusal{s: withEndTime, err: errEndTimeUnsupported}
		}
		maps.Copy(refusals, map[string]refusal{
			"negative trigger price":                        {s: order.Submit{Side: order.Sell, Type: order.Market, Amount: 0.001, TriggerPrice: -44000}, err: errTriggerPriceUnsupported},
			"trigger price on the index price":              {s: order.Submit{Side: order.Buy, Type: order.Limit, Price: 45000, Amount: 0.001, TriggerPrice: 44000, TriggerPriceType: order.IndexPrice}, err: errTriggerPriceUnsupported},
			"end time at the Unix epoch":                    {s: order.Submit{Side: order.Buy, Type: order.Limit, Price: 45000, Amount: 0.001, EndTime: time.Unix(0, 0)}, err: errEndTimeUnsupported},
			"trigger price on a market buy by quote amount": {s: order.Submit{Side: order.Buy, Type: order.Market, QuoteAmount: 100, TriggerPrice: 44000}, err: errTriggerPriceUnsupported},
			"end time on a market buy by quote amount":      {s: order.Submit{Side: order.Buy, Type: order.Market, QuoteAmount: 100, EndTime: endTime}, err: errEndTimeUnsupported},
			"small trigger price on the mark price, with a client order ID and leverage 1": {
				s:   order.Submit{Side: order.Buy, Type: order.Limit, Price: 45000, Amount: 0.001, Leverage: 1, ClientOrderID: "gct-1", TriggerPrice: 0.00001, TriggerPriceType: order.MarkPrice},
				err: errTriggerPriceUnsupported,
			},
			"end time with a mark price trigger type, a client order ID and leverage 1": {
				s:   order.Submit{Side: order.Buy, Type: order.Limit, Price: 45000, Amount: 0.001, Leverage: 1, ClientOrderID: "gct-1", TriggerPriceType: order.MarkPrice, EndTime: endTime},
				err: errEndTimeUnsupported,
			},
		})
		for name, tc := range refusals {
			t.Run(name+" refused", func(t *testing.T) {
				t.Parallel()
				ex, requests := newRefusingTestExchange(t)
				tc.s.Exchange, tc.s.AssetType, tc.s.Pair = ex.Name, asset.Spot, spotTradablePair
				resp, err := ex.SubmitOrder(t.Context(), &tc.s)
				require.ErrorIs(t, err, tc.err, "SubmitOrder must refuse a setting the spot order would be placed without")
				assert.ErrorContains(t, err, "on a spot order", "the refusal should name the order's asset")
				assert.Nil(t, resp, "no order should be returned")
				assert.Zero(t, requests.Load(), "nothing should be sent to the venue")
			})
		}
	})
	// Serial, and before the checks below: its calls on e come first, as they could when it was a test of its own, so
	// a call that kept a request for the next fails those checks
	t.Run("futures", func(t *testing.T) {
		submit := func(ex *Exchange, s order.Submit) (*order.SubmitResponse, error) {
			s.Exchange, s.AssetType, s.Pair = ex.Name, asset.Futures, futuresTradablePair
			return ex.SubmitOrder(t.Context(), &s)
		}
		_, err := submit(e, order.Submit{Side: order.Buy, Type: order.Market, QuoteAmount: 100})
		require.ErrorIs(t, err, order.ErrAmountIsInvalid, "a futures order sized in quote currency must be refused")
		_, err = submit(e, order.Submit{Side: order.Buy, Type: order.Market, Amount: 1, MarginType: margin.SpotIsolated})
		require.ErrorIs(t, err, margin.ErrMarginTypeUnsupported)
		_, err = submit(e, order.Submit{Side: order.Buy, Type: order.Market, Amount: 1, Leverage: 2.5})
		require.ErrorIs(t, err, errInvalidLeverage, "fractional leverage must be refused")
		_, err = submit(e, order.Submit{Side: order.Buy, Type: order.Limit, Price: 1, Amount: 1, TimeInForce: order.GoodTillTime})
		require.ErrorIs(t, err, order.ErrUnsupportedTimeInForce)

		t.Run("isolated open takes the account's leverage", func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
				method: http.MethodGet,
				path:   "private/position/position_mode",
				data:   "1",
			}, futuresRoute{
				method: http.MethodGet,
				path:   "private/position/leverage",
				query:  "symbol=BTC_USDT",
				data:   `[{"positionType":1,"openType":1,"leverage":20},{"positionType":2,"openType":1,"leverage":10}]`,
			}, futuresRoute{
				method: http.MethodPost,
				path:   "private/order/create",
				body:   `{"symbol":"BTC_USDT","price":50000,"vol":1,"leverage":20,"side":1,"sideType":"buy","type":1,"openType":1,"externalOid":"gct-1","positionMode":1,"stpMode":0}`,
				data:   `{"orderId":"739113577038255616","ts":1761888808839}`,
			}), liveUnavailable)
			resp, err := submit(ex, order.Submit{Side: order.Buy, Type: order.Limit, Price: 50000, Amount: 1, ClientOrderID: "gct-1"})
			require.NoError(t, err, "SubmitOrder must not error for futures")
			// An order without a margin type is isolated, at the account's leverage, and stamped with the venue's time
			exp := &order.SubmitResponse{
				Exchange:      ex.Name,
				Type:          order.Limit,
				Side:          order.Buy,
				Pair:          futuresTradablePair,
				AssetType:     asset.Futures,
				Leverage:      20,
				Price:         50000,
				Amount:        1,
				ClientOrderID: "gct-1",
				LastUpdated:   time.UnixMilli(1761888808839),
				Date:          time.UnixMilli(1761888808839),
				Status:        order.New,
				OrderID:       "739113577038255616",
				MarginType:    margin.Isolated,
			}
			assert.Equal(t, exp, resp, "the placed order should be returned")
		})

		t.Run("isolated open without leverage set", func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
				method: http.MethodGet,
				path:   "private/position/position_mode",
				data:   "1",
			}, futuresRoute{
				method: http.MethodGet,
				path:   "private/position/leverage",
				query:  "symbol=BTC_USDT",
				data:   `[{"positionType":1,"openType":2,"leverage":20}]`,
			}), liveUnavailable)
			_, err := submit(ex, order.Submit{Side: order.Sell, Type: order.Market, Amount: 1})
			assert.ErrorIs(t, err, errInvalidLeverage, "an isolated open without leverage should be refused before it is sent")
		})

		type refusal struct {
			s   order.Submit
			err error
		}
		stopLoss := order.RiskManagementModes{StopLoss: order.RiskManagement{Enabled: true, Price: 44000, OrderType: order.Market}}
		refusals := map[string]refusal{
			"stop-loss": {s: order.Submit{Side: order.Buy, Type: order.Limit, Price: 45000, Amount: 1, Leverage: 20, RiskManagementModes: stopLoss}, err: errRiskManagementUnsupported},
			"take-profit": {s: order.Submit{
				Side: order.Buy, Type: order.Limit, Price: 45000, Amount: 1, Leverage: 20,
				RiskManagementModes: order.RiskManagementModes{TakeProfit: order.RiskManagement{Enabled: true, Price: 48000, TriggerPriceType: order.MarkPrice}},
			}, err: errRiskManagementUnsupported},
			"stop entry": {s: order.Submit{
				Side: order.Buy, Type: order.Limit, Price: 45000, Amount: 1, Leverage: 20,
				RiskManagementModes: order.RiskManagementModes{StopEntry: order.RiskManagement{Enabled: true, Price: 46000}},
			}, err: errRiskManagementUnsupported},
			"stop-loss priced but not enabled": {s: order.Submit{
				Side: order.Buy, Type: order.Limit, Price: 45000, Amount: 1, Leverage: 20,
				RiskManagementModes: order.RiskManagementModes{StopLoss: order.RiskManagement{Price: 44000}},
			}, err: errRiskManagementUnsupported},
			"risk management mode":                  {s: order.Submit{Side: order.Buy, Type: order.Limit, Price: 45000, Amount: 1, Leverage: 20, RiskManagementModes: order.RiskManagementModes{Mode: "full"}}, err: errRiskManagementUnsupported},
			"stop-loss on a market order":           {s: order.Submit{Side: order.Sell, Type: order.Market, Amount: 1, Leverage: 20, RiskManagementModes: stopLoss}, err: errRiskManagementUnsupported},
			"stop-loss on an open without leverage": {s: order.Submit{Side: order.Buy, Type: order.Market, Amount: 1, RiskManagementModes: stopLoss}, err: errRiskManagementUnsupported},
			"stop-loss on a close":                  {s: order.Submit{Side: order.Sell, Type: order.Market, Amount: 1, ReduceOnly: true, RiskManagementModes: stopLoss}, err: errRiskManagementUnsupported},
			"stop-loss on a cross order":            {s: order.Submit{Side: order.Buy, Type: order.Market, Amount: 1, MarginType: margin.Multi, RiskManagementModes: stopLoss}, err: errRiskManagementUnsupported},
			"stop-loss on an isolated order":        {s: order.Submit{Side: order.Buy, Type: order.Market, Amount: 1, Leverage: 20, MarginType: margin.Isolated, RiskManagementModes: stopLoss}, err: errRiskManagementUnsupported},
			"stop-loss on a post-only order": {
				s:   order.Submit{Side: order.Buy, Type: order.Limit, TimeInForce: order.PostOnly, Price: 45000, Amount: 1, Leverage: 20, RiskManagementModes: stopLoss},
				err: errRiskManagementUnsupported,
			},
			"slippage tolerance":                  {s: order.Submit{Side: order.Buy, Type: order.Market, Amount: 1, Leverage: 20, SlippageTolerance: 0.001}, err: errSlippageToleranceUnsupported},
			"negative slippage tolerance":         {s: order.Submit{Side: order.Buy, Type: order.Market, Amount: 1, Leverage: 20, SlippageTolerance: -0.001}, err: errSlippageToleranceUnsupported},
			"slippage tolerance on a limit order": {s: order.Submit{Side: order.Sell, Type: order.Limit, Price: 45000, Amount: 1, Leverage: 20, SlippageTolerance: 0.001}, err: errSlippageToleranceUnsupported},
			"slippage tolerance on a close":       {s: order.Submit{Side: order.Buy, Type: order.Market, Amount: 1, ReduceOnly: true, SlippageTolerance: 0.001}, err: errSlippageToleranceUnsupported},
			"slippage tolerance on a cross order": {s: order.Submit{Side: order.Sell, Type: order.Market, Amount: 1, MarginType: margin.Multi, SlippageTolerance: 0.001}, err: errSlippageToleranceUnsupported},
			"slippage tolerance on a fill-or-kill order": {
				s:   order.Submit{Side: order.Sell, Type: order.Limit, TimeInForce: order.FillOrKill, Price: 45000, Amount: 1, Leverage: 20, SlippageTolerance: 0.001},
				err: errSlippageToleranceUnsupported,
			},
			"slippage tolerance on an isolated order": {
				s:   order.Submit{Side: order.Sell, Type: order.Market, Amount: 1, Leverage: 20, MarginType: margin.Isolated, SlippageTolerance: 0.001},
				err: errSlippageToleranceUnsupported,
			},
		}
		for name, modes := range eachRiskManagementFieldAlone() {
			refusals[name] = refusal{s: order.Submit{Side: order.Buy, Type: order.Limit, Price: 45000, Amount: 1, Leverage: 20, RiskManagementModes: modes}, err: errRiskManagementUnsupported}
		}
		endTime := time.Date(2030, time.January, 2, 3, 4, 5, 0, time.UTC)
		for kind, s := range eachOrderKind() {
			withStopLoss, withSlippage, withTriggerPrice, withEndTime := s, s, s, s
			withStopLoss.RiskManagementModes, withSlippage.SlippageTolerance = stopLoss, 0.001
			withTriggerPrice.TriggerPrice, withEndTime.EndTime = 44000, endTime
			refusals[kind+" order with a stop-loss"] = refusal{s: withStopLoss, err: errRiskManagementUnsupported}
			refusals[kind+" order with a slippage tolerance"] = refusal{s: withSlippage, err: errSlippageToleranceUnsupported}
			refusals[kind+" order with a trigger price"] = refusal{s: withTriggerPrice, err: errTriggerPriceUnsupported}
			refusals[kind+" order with an end time"] = refusal{s: withEndTime, err: errEndTimeUnsupported}
		}
		maps.Copy(refusals, map[string]refusal{
			"negative trigger price":             {s: order.Submit{Side: order.Sell, Type: order.Market, Amount: 1, Leverage: 20, TriggerPrice: -44000}, err: errTriggerPriceUnsupported},
			"trigger price on the index price":   {s: order.Submit{Side: order.Buy, Type: order.Limit, Price: 45000, Amount: 1, Leverage: 20, TriggerPrice: 44000, TriggerPriceType: order.IndexPrice}, err: errTriggerPriceUnsupported},
			"trigger price on a close":           {s: order.Submit{Side: order.Sell, Type: order.Market, Amount: 1, ReduceOnly: true, TriggerPrice: 44000}, err: errTriggerPriceUnsupported},
			"trigger price on a cross order":     {s: order.Submit{Side: order.Buy, Type: order.Market, Amount: 1, MarginType: margin.Multi, TriggerPrice: 44000}, err: errTriggerPriceUnsupported},
			"trigger price on an isolated order": {s: order.Submit{Side: order.Sell, Type: order.Market, Amount: 1, Leverage: 20, MarginType: margin.Isolated, TriggerPrice: 44000}, err: errTriggerPriceUnsupported},
			"end time at the Unix epoch":         {s: order.Submit{Side: order.Buy, Type: order.Limit, Price: 45000, Amount: 1, Leverage: 20, EndTime: time.Unix(0, 0)}, err: errEndTimeUnsupported},
			"end time on a close":                {s: order.Submit{Side: order.Buy, Type: order.Limit, Price: 45000, Amount: 1, ReduceOnly: true, EndTime: endTime}, err: errEndTimeUnsupported},
			"end time on a cross order":          {s: order.Submit{Side: order.Sell, Type: order.Limit, Price: 45000, Amount: 1, MarginType: margin.Multi, EndTime: endTime}, err: errEndTimeUnsupported},
			"end time on an isolated order":      {s: order.Submit{Side: order.Buy, Type: order.Limit, Price: 45000, Amount: 1, Leverage: 20, MarginType: margin.Isolated, EndTime: endTime}, err: errEndTimeUnsupported},
			"small trigger price on the mark price, with a client order ID and leverage 1": {
				s:   order.Submit{Side: order.Buy, Type: order.Market, Amount: 1, Leverage: 1, ClientOrderID: "gct-1", TriggerPrice: 0.00001, TriggerPriceType: order.MarkPrice},
				err: errTriggerPriceUnsupported,
			},
			"end time with a mark price trigger type, a client order ID and leverage 1": {
				s:   order.Submit{Side: order.Buy, Type: order.Limit, Price: 45000, Amount: 1, Leverage: 1, ClientOrderID: "gct-1", TriggerPriceType: order.MarkPrice, EndTime: endTime},
				err: errEndTimeUnsupported,
			},
		})
		for name, tc := range refusals {
			t.Run(name+" refused", func(t *testing.T) {
				t.Parallel()
				ex, requests := newRefusingTestExchange(t)
				resp, err := submit(ex, tc.s)
				require.ErrorIs(t, err, tc.err, "SubmitOrder must refuse a setting the futures order would be placed without")
				assert.ErrorContains(t, err, "on a futures order", "the refusal should name the order's asset")
				assert.Nil(t, resp, "no order should be returned")
				assert.Zero(t, requests.Load(), "nothing should be sent to the venue")
			})
		}

		// A client order ID the venue can't take is refused before anything is sent, the position mode's read included,
		// whether the order opens or closes
		for _, reduceOnly := range []bool{false, true} {
			t.Run("overlong client order ID with reduce-only "+strconv.FormatBool(reduceOnly)+" refused", func(t *testing.T) {
				t.Parallel()
				ex, requests := newRefusingTestExchange(t)
				clientOrderID := strings.Repeat("g", futuresExternalOrderIDLimit+1)
				resp, err := submit(ex, order.Submit{Side: order.Buy, Type: order.Market, Amount: 1, MarginType: margin.Multi, ReduceOnly: reduceOnly, ClientOrderID: clientOrderID})
				require.ErrorIs(t, err, errExternalOrderIDTooLong, "SubmitOrder must refuse a client order ID longer than the venue takes")
				assert.Nil(t, resp, "no order should be returned")
				assert.Zero(t, requests.Load(), "nothing should be sent to the venue")
			})
		}
		t.Run("longest client order ID placed", func(t *testing.T) {
			t.Parallel()
			clientOrderID := strings.Repeat("g", futuresExternalOrderIDLimit)
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
				method: http.MethodGet,
				path:   "private/position/position_mode",
				data:   "1",
			}, futuresRoute{
				method: http.MethodPost,
				path:   "private/order/create",
				body:   `{"symbol":"BTC_USDT","vol":1,"side":1,"sideType":"buy","type":5,"openType":2,"externalOid":"` + clientOrderID + `","positionMode":1,"stpMode":0}`,
				data:   `{"orderId":"739113577038255616","ts":1761888808839}`,
			}), liveUnavailable)
			resp, err := submit(ex, order.Submit{Side: order.Buy, Type: order.Market, Amount: 1, MarginType: margin.Multi, ClientOrderID: clientOrderID})
			require.NoError(t, err, "SubmitOrder must place an order whose client order ID is as long as the venue takes")
			assert.Equal(t, clientOrderID, resp.ClientOrderID, "the placed order should carry its client order ID")
		})

		// A close names the position it closes, when one is open, and takes that position's margin mode when it names none.
		// It carries the account's position mode, and on a one-way account it is also sent reduce-only
		isolatedLong := futuresOpenPositionReply
		crossLong := strings.NewReplacer(`"positionId":1109973831`, `"positionId":1109973832`, `"openType":1`, `"openType":2`).Replace(futuresOpenPositionReply)
		for name, tc := range map[string]struct {
			positionMode string
			positions    string
			marginType   margin.Type
			body         string
			exp          margin.Type
			err          error
		}{
			"cross close": {
				positionMode: "1", positions: "[" + isolatedLong + "," + crossLong + "]", marginType: margin.Multi,
				body: `{"symbol":"BTC_USDT","vol":2,"side":4,"sideType":"sell","type":5,"openType":2,"positionId":1109973832,"positionMode":1,"stpMode":0}`, exp: margin.Multi,
			},
			"close of the position's margin mode": {
				positionMode: "1", positions: "[" + crossLong + "]",
				body: `{"symbol":"BTC_USDT","vol":2,"side":4,"sideType":"sell","type":5,"openType":2,"positionId":1109973832,"positionMode":1,"stpMode":0}`, exp: margin.Multi,
			},
			"close without a position": {
				positionMode: "1", positions: "[]",
				body: `{"symbol":"BTC_USDT","vol":2,"side":4,"sideType":"sell","type":5,"openType":1,"positionMode":1,"stpMode":0}`, exp: margin.Isolated,
			},
			"close of either margin mode": {positionMode: "1", positions: "[" + isolatedLong + "," + crossLong + "]", err: errMarginTypeAmbiguous},
			"one-way cross close": {
				positionMode: "2", positions: "[" + crossLong + "]", marginType: margin.Multi,
				body: `{"symbol":"BTC_USDT","vol":2,"side":4,"sideType":"sell","type":5,"openType":2,"positionId":1109973832,"positionMode":2,"reduceOnly":true,"stpMode":0}`,
				exp:  margin.Multi,
			},
			"one-way close without a position": {
				positionMode: "2", positions: "[]",
				body: `{"symbol":"BTC_USDT","vol":2,"side":4,"sideType":"sell","type":5,"openType":1,"positionMode":2,"reduceOnly":true,"stpMode":0}`,
				exp:  margin.Isolated,
			},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				routes := []futuresRoute{
					{method: http.MethodGet, path: "private/position/position_mode", data: tc.positionMode},
					{method: http.MethodGet, path: "private/position/open_positions", query: "symbol=BTC_USDT", data: tc.positions},
				}
				if tc.body != "" {
					routes = append(routes, futuresRoute{method: http.MethodPost, path: "private/order/create", body: tc.body, data: `{"orderId":"739113577038255617","ts":1761888808840}`})
				}
				ex := testExchangeFor(t, futuresHandler(t, routes...), liveUnavailable)
				resp, err := submit(ex, order.Submit{Side: order.Sell, Type: order.Market, Amount: 2, ReduceOnly: true, MarginType: tc.marginType})
				require.ErrorIs(t, err, tc.err, "SubmitOrder must return the expected error for a closing order")
				if tc.err != nil {
					return
				}
				// A closing order is returned as reduce-only, and sends no leverage
				exp := &order.SubmitResponse{
					Exchange:    ex.Name,
					Type:        order.Market,
					Side:        order.Sell,
					Pair:        futuresTradablePair,
					AssetType:   asset.Futures,
					ReduceOnly:  true,
					Amount:      2,
					LastUpdated: time.UnixMilli(1761888808840),
					Date:        time.UnixMilli(1761888808840),
					Status:      order.New,
					OrderID:     "739113577038255617",
					MarginType:  tc.exp,
				}
				assert.Equal(t, exp, resp, "the closing order should be returned with the closed position's margin type")
			})
		}
	})
	_, err := e.SubmitOrder(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrSubmissionIsNil)

	_, err = e.SubmitOrder(t.Context(), &order.Submit{Exchange: e.Name})
	require.ErrorIs(t, err, order.ErrPairIsEmpty)

	arg := &order.Submit{
		Exchange:  e.Name,
		Pair:      spotTradablePair,
		AssetType: asset.Options,
		Type:      order.Liquidation,
		Side:      order.Long,
		Amount:    1,
	}
	_, err = e.SubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrAssetNotFound)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	// SubmitOrder assigns the formatted pair back onto the submission, so a failed format leaves it
	// empty for the next call.
	arg.Pair = spotTradablePair
	arg.AssetType = asset.Options
	_, err = e.SubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	arg.Pair = spotTradablePair
	arg.AssetType = asset.Spot
	_, err = e.SubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrUnsupportedTimeInForce)
	require.ErrorIs(t, err, order.ErrUnsupportedOrderType)

	// A submission the shared validator refuses must not reach the venue.
	arg.Type = order.Limit
	arg.Side = order.Sell
	arg.Amount = -1
	arg.QuoteAmount = 100
	_, err = e.SubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrAmountIsInvalid)

	// Serial: it continues the checks above on arg and err, against e
	t.Run("spot live", func(t *testing.T) {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		// Spot orders test: a zero amount and a missing limit price now surface through the shared
		// validator, ahead of the venue's own limits errors.
		arg.Amount = 0
		arg.QuoteAmount = 0
		_, err = e.SubmitOrder(t.Context(), arg)
		require.ErrorIs(t, err, order.ErrAmountIsInvalid)

		arg.Amount = .1
		_, err = e.SubmitOrder(t.Context(), arg)
		require.ErrorIs(t, err, order.ErrPriceMustBeSetIfLimitOrder)

		arg.Price = 1234567
		result, err := e.SubmitOrder(t.Context(), arg)
		require.NoError(t, err)
		assert.NotNil(t, result)

		arg.AssetType = asset.Options
		_, err = e.SubmitOrder(t.Context(), arg)
		require.ErrorIs(t, err, asset.ErrNotSupported)
	})
}

func TestCancelOrder(t *testing.T) {
	t.Parallel()
	// Sends the delimiter-free symbol the exchange expects: a cancel for a pair carrying a delimiter must not put
	// that delimiter on the wire.
	t.Run("symbol is formatted", func(t *testing.T) {
		t.Parallel()
		var sentSymbol string
		ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
			sentSymbol = r.URL.Query().Get("symbol")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"symbol":"BTCUSDT","orderId":"111"}`))
		}, liveManipulatesOrders)
		err := ex.CancelOrder(t.Context(), &order.Cancel{
			OrderID:   "111",
			AssetType: asset.Spot,
			Pair:      currency.NewPairWithDelimiter("BTC", "USDT", "-"),
		})
		if !mockTests {
			// No such order exists, so the venue refuses the cancel; it must refuse the order, not the symbol.
			if err != nil {
				assert.NotContains(t, err.Error(), "Invalid symbol", "the venue should accept the symbol the cancel sends")
			}
			return
		}
		require.NoError(t, err, "CancelOrder must not error")
		assert.Equal(t, "BTCUSDT", sentSymbol, "the cancel should send the delimiter-free symbol")
	})

	t.Run("futures live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		err := ex.CancelOrder(t.Context(), &order.Cancel{OrderID: "739106551624717312", AssetType: asset.Futures})
		require.NoError(t, answeredOnMerits(err), "CancelOrder must be answered on its merits")
	})
	// The checks below run on e after the futures case's calls, so this one runs on an exchange not yet called
	t.Run("nil refused on an exchange not yet called", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		require.ErrorIs(t, ex.CancelOrder(t.Context(), nil), order.ErrCancelOrderIsNil)
	})
	// Serial, and before the checks below: its calls on e come first, as they could when it was a test of its own, so
	// a call that kept a request for the next fails those checks
	t.Run("futures", func(t *testing.T) {
		cancel := func(ex *Exchange, c order.Cancel) error {
			c.AssetType = asset.Futures
			return ex.CancelOrder(t.Context(), &c)
		}
		require.ErrorIs(t, cancel(e, order.Cancel{}), order.ErrOrderIDNotSet)
		require.ErrorIs(t, cancel(e, order.Cancel{ClientOrderID: "gct-1"}), currency.ErrCurrencyPairEmpty, "a client order ID must be named with its pair")
		require.ErrorIs(t, cancel(e, order.Cancel{OrderID: "abc"}), errInvalidFuturesID)

		const orderID = "739106551624717312"
		for name, tc := range map[string]struct {
			data string
			err  error
		}{
			"cancelled": {data: `[{"orderId":739106551624717312,"errorCode":0,"errorMsg":"success"}]`},
			"refused":   {data: `[{"orderId":739106551624717312,"errorCode":2040,"errorMsg":"order not exist"}]`, err: errFuturesRequestFailed},
			"missing":   {data: `[]`, err: errCancelOutcomeMissing},
		} {
			// The venue's echo of an order ID requested with leading zeros drops them, and still names the order
			for _, requested := range []string{orderID, "000" + orderID} {
				t.Run(name+" "+requested, func(t *testing.T) {
					t.Parallel()
					var sent []byte
					replay := futuresHandler(t, futuresRoute{method: http.MethodPost, path: "private/order/cancel", body: `[739106551624717312]`, data: tc.data})
					ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
						var err error
						sent, err = io.ReadAll(r.Body)
						assert.NoError(t, err, "reading the request body should not error")
						r.Body = io.NopCloser(bytes.NewReader(sent))
						replay(w, r)
					}, liveUnavailable)
					err := cancel(ex, order.Cancel{OrderID: requested})
					require.ErrorIsf(t, err, tc.err, "the outcome of cancelling order %s must be returned", requested)
					assert.Equalf(t, "["+orderID+"]", string(sent), "order %s should be sent exactly, as a number", requested)
				})
			}
		}

		for data, exp := range map[string]error{
			`[{"orderId":739106551624717312,"errorCode":0,"errorMsg":"success"}]`:            nil,
			`{"orderId":739106551624717312,"errorCode":0,"errorMsg":"success"}`:              nil,
			`[{"orderId":739106551624717312,"errorCode":2040,"errorMsg":"order not exist"}]`: errFuturesRequestFailed,
			`[]`:   errCancelOutcomeMissing,
			`null`: errCancelOutcomeMissing,
		} {
			t.Run("by client order ID answered "+data, func(t *testing.T) {
				t.Parallel()
				ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
					method: http.MethodPost,
					path:   "private/order/cancel_with_external",
					body:   `{"symbol":"BTC_USDT","externalOid":"gct-1"}`,
					data:   data,
				}), liveUnavailable)
				assert.ErrorIsf(t, cancel(ex, order.Cancel{ClientOrderID: "gct-1", Pair: futuresTradablePair}), exp, "a cancellation by client order ID answered %s should report its outcome", data)
			})
		}
	})
	err := e.CancelOrder(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrCancelOrderIsNil)

	err = e.CancelOrder(t.Context(), &order.Cancel{})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	err = e.CancelOrder(t.Context(), &order.Cancel{OrderID: "987654"})
	require.ErrorIs(t, err, asset.ErrNotSupported)

	err = e.CancelOrder(t.Context(), &order.Cancel{OrderID: "987654", AssetType: asset.Spot})
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	// Serial: it reuses err for its checks against e after the ones above
	t.Run("spot live", func(t *testing.T) {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		err = e.CancelOrder(t.Context(), &order.Cancel{OrderID: "987654", Pair: spotTradablePair, AssetType: asset.Spot})
		assert.NoError(t, err)

		err = e.CancelOrder(t.Context(), &order.Cancel{OrderID: "987654", Pair: spotTradablePair, AssetType: asset.Options})
		assert.ErrorIs(t, err, asset.ErrNotSupported)
	})
}

func TestCancelAllOrders(t *testing.T) {
	t.Parallel()
	// Routes a cancel-all with no pair to the account-wide endpoint, and one with a pair to the symbol endpoint.
	t.Run("no pair cancels account-wide", func(t *testing.T) {
		t.Parallel()
		var paths []string
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			paths = append(paths, r.URL.Path)
			if strings.HasSuffix(r.URL.Path, "/openOrders") {
				_, _ = w.Write([]byte(`[{"symbol":"BTCUSDT","orderId":"9"}]`))
				return
			}
			_, _ = w.Write([]byte(`{"code":200,"msg":"success","timestamp":1778744778528}`))
		}))
		require.NoError(t, e.setEnabledPairs(spotTradablePair), "setEnabledPairs must not error")
		resp, err := e.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot})
		require.NoError(t, err, "CancelAllOrders must not error without a pair")
		assert.Empty(t, resp.Status, "the account-wide cancel names no orders")

		resp, err = e.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot, Pair: spotTradablePair})
		require.NoError(t, err, "CancelAllOrders must not error with a pair")
		assert.Equal(t, map[string]string{"9": "cancelled"}, resp.Status, "the symbol cancel should report the cancelled order")
		assert.Equal(t, []string{"/api/v3/order/all", "/api/v3/openOrders"}, paths, "the empty pair should cancel account-wide and the pair by symbol")
	})

	// A symbol-wide cancel must not require an order id (StandardCancel is not used on the symbol-wide path).
	t.Run("no order ID is needed", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, jsonHandler(t, map[string]string{
			"openOrders": `[]`,
		}), liveManipulatesOrders)
		_, err := ex.CancelAllOrders(t.Context(), &order.Cancel{
			AssetType: asset.Spot,
			Pair:      spotTradablePair,
		})
		require.NotErrorIs(t, err, order.ErrOrderIDNotSet, "a symbol-wide cancel must not demand an order id")
		require.NoError(t, err, "the symbol-wide cancel must proceed")
	})

	t.Run("futures live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		_, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Futures, Pair: futuresTradablePair})
		require.NoError(t, answeredOnMerits(err), "CancelAllOrders must be answered on its merits")
	})
	t.Run("futures", func(t *testing.T) {
		t.Parallel()
		for name, tc := range map[string]struct {
			pair currency.Pair
			body string
		}{
			"contract":  {pair: futuresTradablePair, body: `{"symbol":"BTC_USDT"}`},
			"account":   {body: `{"symbol":""}`},
			"formatted": {pair: currency.NewBTCUSDT(), body: `{"symbol":"BTC_USDT"}`},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				handler, requests := countRequests(futuresHandler(t, futuresRoute{method: http.MethodPost, path: "private/order/cancel_all", body: tc.body}))
				ex := testExchangeFor(t, handler, liveUnavailable)
				resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Futures, Pair: tc.pair})
				require.NoError(t, err, "CancelAllOrders must not error for futures")
				assert.Equal(t, order.CancelAllResponse{Status: map[string]string{}}, resp, "the venue names no orders, so none should be reported")
				assert.EqualValues(t, 1, requests.Load(), "the cancel-all should be sent once")
			})
		}
		for name, c := range map[string]order.Cancel{
			"any side and type":  {Side: order.AnySide, Type: order.AnyType},
			"any side":           {Side: order.AnySide},
			"any type":           {Type: order.AnyType},
			"any side, one pair": {Side: order.AnySide, Pair: currency.NewBTCUSDT()},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				handler, requests := countRequests(futuresHandler(t, futuresRoute{method: http.MethodPost, path: "private/order/cancel_all", body: `{"symbol":"BTC_USDT"}`}))
				ex := testExchangeFor(t, handler, liveUnavailable)
				if c.Pair.IsEmpty() {
					c.Pair = futuresTradablePair
				}
				c.AssetType = asset.Futures
				resp, err := ex.CancelAllOrders(t.Context(), &c)
				require.NoError(t, err, "CancelAllOrders must cancel the contract's orders of every side and type")
				assert.Equal(t, order.CancelAllResponse{Status: map[string]string{}}, resp, "the venue names no orders, so none should be reported")
				assert.EqualValues(t, 1, requests.Load(), "the cancel-all should be sent once")
			})
		}
		refusals := map[string]order.Cancel{
			"buy limit orders":         {Side: order.Buy, Type: order.Limit, Pair: futuresTradablePair},
			"limit orders of any side": {Side: order.AnySide, Type: order.Limit, Pair: futuresTradablePair},
			"buys of any type":         {Side: order.Buy, Type: order.AnyType, Pair: futuresTradablePair},
			"every contract's sells":   {Side: order.Sell},
			"every contract's limits":  {Type: order.Limit},
		}
		maps.Copy(refusals, eachSideAndTypeAlone(futuresTradablePair))
		for name, c := range refusals {
			t.Run(name+" refused", func(t *testing.T) {
				t.Parallel()
				ex, requests := newRefusingTestExchange(t)
				c.AssetType = asset.Futures
				_, err := ex.CancelAllOrders(t.Context(), &c)
				require.ErrorIs(t, err, common.ErrFunctionNotSupported, "CancelAllOrders must refuse to cancel futures orders of one side or type")
				assert.Zero(t, requests.Load(), "nothing should be sent to the venue")
			})
		}
		for name, c := range eachNarrowingMarginTypeOrTimeInForce(asset.Futures, futuresTradablePair) {
			t.Run(name+" refused", func(t *testing.T) {
				t.Parallel()
				ex, requests := newRefusingTestExchange(t)
				_, err := ex.CancelAllOrders(t.Context(), &c)
				require.ErrorIs(t, err, common.ErrFunctionNotSupported, "CancelAllOrders must refuse to cancel futures orders of one margin type or time in force")
				assert.Zero(t, requests.Load(), "nothing should be sent to the venue")
			})
		}
	})
	t.Run("spot", func(t *testing.T) {
		t.Parallel()
		for name, tc := range map[string]struct {
			cancel order.Cancel
			// sent is the cancellation's method, path and symbol
			sent string
			exp  map[string]string
		}{
			"any side and type":      {cancel: order.Cancel{Side: order.AnySide, Type: order.AnyType, Pair: spotTradablePair}, sent: "DELETE /api/v3/openOrders BTCUSDT", exp: map[string]string{"9": "cancelled"}},
			"any side":               {cancel: order.Cancel{Side: order.AnySide, Pair: spotTradablePair}, sent: "DELETE /api/v3/openOrders BTCUSDT", exp: map[string]string{"9": "cancelled"}},
			"any type":               {cancel: order.Cancel{Type: order.AnyType, Pair: spotTradablePair}, sent: "DELETE /api/v3/openOrders BTCUSDT", exp: map[string]string{"9": "cancelled"}},
			"any side, every symbol": {cancel: order.Cancel{Side: order.AnySide}, sent: "DELETE /api/v3/order/all ", exp: map[string]string{}},
			"any type, every symbol": {cancel: order.Cancel{Type: order.AnyType}, sent: "DELETE /api/v3/order/all ", exp: map[string]string{}},
			"cash orders":            {cancel: order.Cancel{MarginType: margin.NoMargin, Pair: spotTradablePair}, sent: "DELETE /api/v3/openOrders BTCUSDT", exp: map[string]string{"9": "cancelled"}},
			"cash, every symbol":     {cancel: order.Cancel{MarginType: margin.NoMargin}, sent: "DELETE /api/v3/order/all ", exp: map[string]string{}},
			"cash, any side & type":  {cancel: order.Cancel{MarginType: margin.NoMargin, Side: order.AnySide, Type: order.AnyType, Pair: spotTradablePair}, sent: "DELETE /api/v3/openOrders BTCUSDT", exp: map[string]string{"9": "cancelled"}},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				var sent []string
				ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
					sent = append(sent, r.Method+" "+r.URL.Path+" "+r.URL.Query().Get("symbol"))
					if r.URL.Path == "/api/v3/openOrders" {
						_, _ = w.Write([]byte(`[{"symbol":"BTCUSDT","orderId":"9"}]`))
						return
					}
					_, _ = w.Write([]byte(`{"code":200,"msg":"success","timestamp":1778744778528}`))
				}, liveUnavailable)
				tc.cancel.AssetType = asset.Spot
				resp, err := ex.CancelAllOrders(t.Context(), &tc.cancel)
				require.NoError(t, err, "CancelAllOrders must cancel the spot orders of every side and type")
				assert.Equal(t, order.CancelAllResponse{Status: tc.exp}, resp, "the orders the venue names should be reported cancelled")
				assert.Equal(t, []string{tc.sent}, sent, "the venue's cancel-all should be sent once")
			})
		}
		refusals := map[string]order.Cancel{
			"sell market orders":        {Side: order.Sell, Type: order.Market, Pair: spotTradablePair},
			"limit orders of any side":  {Side: order.AnySide, Type: order.Limit, Pair: spotTradablePair},
			"buys of any type":          {Side: order.Buy, Type: order.AnyType, Pair: spotTradablePair},
			"every symbol's sells":      {Side: order.Sell},
			"every symbol's limits":     {Type: order.Limit},
			"every symbol's ask orders": {Side: order.Ask, Type: order.AnyType},
			"cash buy orders":           {MarginType: margin.NoMargin, Side: order.Buy, Pair: spotTradablePair},
			"cash limits, every symbol": {MarginType: margin.NoMargin, Type: order.Limit},
		}
		maps.Copy(refusals, eachSideAndTypeAlone(spotTradablePair))
		for name, c := range refusals {
			t.Run(name+" refused", func(t *testing.T) {
				t.Parallel()
				ex, requests := newRefusingTestExchange(t)
				c.AssetType = asset.Spot
				_, err := ex.CancelAllOrders(t.Context(), &c)
				require.ErrorIs(t, err, common.ErrFunctionNotSupported, "CancelAllOrders must refuse to cancel spot orders of one side or type")
				assert.Zero(t, requests.Load(), "nothing should be sent to the venue")
			})
		}
		for name, c := range eachNarrowingMarginTypeOrTimeInForce(asset.Spot, spotTradablePair) {
			t.Run(name+" refused", func(t *testing.T) {
				t.Parallel()
				ex, requests := newRefusingTestExchange(t)
				_, err := ex.CancelAllOrders(t.Context(), &c)
				require.ErrorIs(t, err, common.ErrFunctionNotSupported, "CancelAllOrders must refuse to cancel spot orders of one margin type or time in force")
				assert.Zero(t, requests.Load(), "nothing should be sent to the venue")
			})
		}
	})
	_, err := e.CancelAllOrders(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrCancelOrderIsNil)

	// A symbol-wide cancel does not require an order id: an empty request now
	// fails on the unset asset, and supplying an order id changes nothing.
	_, err = e.CancelAllOrders(t.Context(), &order.Cancel{})
	require.ErrorIs(t, err, asset.ErrNotSupported)

	_, err = e.CancelAllOrders(t.Context(), &order.Cancel{OrderID: "12345"})
	require.ErrorIs(t, err, asset.ErrNotSupported)

	// A spot request without a pair cancels account-wide; TestCancelAllOrdersWithoutPairCancelsAccountWide
	// covers it against a local server rather than cancelling every order of a live account here.
	// Serial: it cancels through e after the checks above, in their order
	t.Run("spot live", func(t *testing.T) {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		result, err := e.CancelAllOrders(t.Context(), &order.Cancel{OrderID: "12345", AssetType: asset.Spot, Pair: spotTradablePair})
		require.NoError(t, err)
		assert.NotNil(t, result)

		_, err = e.CancelAllOrders(t.Context(), &order.Cancel{OrderID: "12345", AssetType: asset.Options, Pair: spotTradablePair})
		require.ErrorIs(t, err, asset.ErrNotSupported)
	})
}

func TestAccountStatusToString(t *testing.T) {
	t.Parallel()
	for status, expected := range map[uint8]string{
		1: "SMALL", 2: "TIME_DELAY", 3: "LARGE_DELAY", 4: "PENDING",
		5: "SUCCESS", 6: "AUDITING", 7: "REJECTED", 8: "REFUND", 9: "PRE_SUCCESS",
		10: "INVALID", 11: "RESTRICTED", 12: "COMPLETED", 0: "", 99: "",
	} {
		assert.Equalf(t, expected, accountStatusToString(status), "accountStatusToString should return correct value for %d", status)
	}
}

func TestWithdrawalStatusToString(t *testing.T) {
	t.Parallel()
	for status, expected := range map[uint8]string{
		1: "APPLY", 2: "AUDITING", 3: "WAIT", 4: "PROCESSING", 5: "WAIT_PACKAGING",
		6: "WAIT_CONFIRM", 7: "SUCCESS", 8: "FAILED", 9: "CANCEL", 10: "MANUAL", 0: "", 99: "",
	} {
		assert.Equalf(t, expected, withdrawalStatusToString(status), "withdrawalStatusToString should return correct value for %d", status)
	}
}

func TestGetCurrencyTradeURL(t *testing.T) {
	t.Parallel()
	resp, err := e.GetCurrencyTradeURL(t.Context(), asset.Spot, spotTradablePair)
	require.NoError(t, err, "GetCurrencyTradeURL must not error")
	assert.Equal(t, "https://www.mexc.com/exchange/"+spotTradablePair.Base.Upper().String()+"_"+spotTradablePair.Quote.Upper().String(), resp, "the spot trade URL should name the pair as BASE_QUOTE")

	_, err = e.GetCurrencyTradeURL(t.Context(), asset.Options, spotTradablePair)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "an unsupported asset should be reported as unsupported")

	resp, err = e.GetCurrencyTradeURL(t.Context(), asset.Futures, futuresTradablePair)
	require.NoError(t, err, "GetCurrencyTradeURL must not error for futures")
	assert.Equal(t, "https://www.mexc.com/futures/BTC_USDT", resp, "the futures trade URL should name the contract")
}

// TestAccountTypeMatches covers the case-insensitive account type comparison without credentials.
// The live test that caught the original defect skips when no keys are set, so the regression it
// guards against would otherwise be invisible to the standard run.
func TestAccountTypeMatches(t *testing.T) {
	t.Parallel()
	assert.True(t, accountTypeMatches("SPOT", asset.Spot), "the exchange's upper-case SPOT should match asset.Spot")
	assert.True(t, accountTypeMatches("spot", asset.Spot), "an already lower-case value should still match")
	assert.True(t, accountTypeMatches("SPOT", asset.Empty), "an empty asset should match anything")
	assert.False(t, accountTypeMatches("SPOT", asset.Futures), "a different account type should not match")
}

func TestGetFeeByType(t *testing.T) {
	t.Parallel()
	// Estimates a trade fee offline when there are no credentials to read the account's own rates with, rather
	// than failing on the authenticated request.
	t.Run("without credentials", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int64
		ex := newSignedTestExchange(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
		ex.SetCredentials(&accounts.Credentials{})
		fee, err := ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{
			FeeType:       exchange.CryptocurrencyTradeFee,
			Pair:          currency.NewPair(currency.NewCode("KAS"), currency.USDT),
			PurchasePrice: 50000,
			Amount:        0.5,
		})
		require.NoError(t, err, "GetFeeByType must not error without credentials")
		assert.InDelta(t, 12.5, fee, 1e-9, "Fee should be the offline taker estimate")
		assert.Zero(t, calls.Load(), "no request should be made without credentials")

		_, err = ex.GetFeeByType(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "GetFeeByType should error on a nil fee builder")
	})

	// Returns the absolute fee (rate * price * quantity), not the bare rate.
	t.Run("returns the fee amount", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, jsonHandler(t, map[string]string{
			"tradeFee": `{"code":0,"data":{"makerCommission":0.001,"takerCommission":0.002}}`,
		}), liveReadOnly)
		taker, err := ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{
			FeeType:       exchange.CryptocurrencyTradeFee,
			Pair:          spotTradablePair,
			PurchasePrice: 50000,
			Amount:        0.5,
		})
		require.NoError(t, err, "GetFeeByType must not error")
		if !mockTests {
			// The account's rate is unknown here, but the fee on a 25000 quote order is at most a few percent of it.
			assert.GreaterOrEqual(t, taker, 0.0, "the fee should not be negative")
			assert.Less(t, taker, 25000*0.05, "the fee should be an amount on the order, not a rate scaled wrongly")
			return
		}
		assert.InDelta(t, 50.0, taker, 1e-9, "taker fee should be rate * price * quantity")
	})

	// Pins the symbol the authenticated fee request puts on the wire: MEXC rejects the delimited config-format
	// pair a caller gets from GetEnabledPairs.
	t.Run("pair is formatted", func(t *testing.T) {
		t.Parallel()
		var got url.Values
		ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
			got = r.URL.Query()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"makerCommission":0.001,"takerCommission":0.002}}`))
		}, liveReadOnly)
		_, err := ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{
			FeeType:       exchange.CryptocurrencyTradeFee,
			Pair:          currency.NewPairWithDelimiter("BTC", "USDT", currency.DashDelimiter),
			PurchasePrice: 50000,
			Amount:        0.5,
		})
		// Live, the venue answers a config-format symbol with an error, so no error is the assertion there.
		require.NoError(t, err, "GetFeeByType must not error")
		if !mockTests {
			return
		}
		assert.Equal(t, "BTCUSDT", got.Get("symbol"), "the fee request should send the exchange-format symbol, not the config-format pair")
	})
}

// countCatalogueReads returns a handler counting the futures contract catalogue reads it passes to handler, and the
// count. A read naming a symbol fails the test, as the catalogue is read whole to learn every contract it needs at once
func countCatalogueReads(t *testing.T, handler http.HandlerFunc) (http.HandlerFunc, *atomic.Int32) {
	t.Helper()
	reads := new(atomic.Int32)
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/contract/detail/country" {
			reads.Add(1)
			if r.URL.RawQuery != "" {
				t.Errorf("the contract catalogue should be read whole, not for %s", r.URL.RawQuery)
			}
		}
		handler(w, r)
	}, reads
}

// jsonHandler routes on the request path suffix and writes the matching recorded body.
func jsonHandler(t *testing.T, bySuffix map[string]string) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		for suffix, body := range bySuffix {
			if strings.HasSuffix(r.URL.Path, suffix) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(body))
				return
			}
		}
		t.Errorf("unexpected request path %q", r.URL.Path)
		http.Error(w, "unexpected path", http.StatusNotFound)
	}
}

// testOrderListingValidatesAndFilters checks a spot order listing honours the request contract: an unvalidatable
// request is rejected, and the returned orders are the filtered set the caller asked for rather than everything the
// venue returned
func testOrderListingValidatesAndFilters(t *testing.T, list func(*Exchange, *order.MultiOrderRequest) (order.FilteredOrders, error)) {
	t.Helper()
	btc := currency.NewBTCUSDT()
	body := `[` +
		`{"symbol":"BTCUSDT","orderId":"buy-limit","price":"1","origQty":"1","executedQty":"0","type":"LIMIT","side":"BUY","status":"NEW","time":1704067200000},` +
		`{"symbol":"BTCUSDT","orderId":"sell-limit","price":"1","origQty":"1","executedQty":"0","type":"LIMIT","side":"SELL","status":"NEW","time":1704067200000},` +
		`{"symbol":"BTCUSDT","orderId":"buy-market","price":"1","origQty":"1","executedQty":"0","type":"MARKET","side":"BUY","status":"NEW","time":1704067200000}` +
		`]`
	ex := testExchangeFor(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}, liveReadOnly)
	if mockTests {
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{btc}, false), "storing available pairs must not error")
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{btc}, true), "storing enabled pairs must not error")
	}

	_, err := list(ex, &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{btc}})
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "a request with no side must be rejected")

	orders, err := list(ex, &order.MultiOrderRequest{
		AssetType: asset.Spot, Pairs: currency.Pairs{btc}, Side: order.Buy, Type: order.Limit,
	})
	require.NoError(t, err, "the listing must not error")
	if !mockTests {
		for i := range orders {
			assert.Equalf(t, order.Buy, orders[i].Side, "order %s should be a buy", orders[i].OrderID)
			assert.Equalf(t, order.Limit, orders[i].Type, "order %s should be a limit order", orders[i].OrderID)
		}
		return
	}
	require.Len(t, orders, 1, "only the buy limit order matches the request")
	assert.Equal(t, "buy-limit", orders[0].OrderID, "the returned order should be the one the request asked for")
}

// filledMarketOrderSDK77 is a captured Query Order response for a filled KASUSDT market buy: the price
// field (0.183503) is the last trade price, not the average, while cummulativeQuoteQty over executedQty
// (5.72522853 / 32.69) is the real average fill of 0.175137.
const filledMarketOrderSDK77 = `{"symbol":"KASUSDT","orderId":"C02__728298455591530497024","clientOrderId":"sbo000077","price":"0.183503","origQty":"32.69","executedQty":"32.69","cummulativeQuoteQty":"5.72522853","status":"FILLED","type":"MARKET","side":"BUY","time":1736409765000,"updateTime":1736409765000}`

// filledSpotOrderBody is a filled KASUSDT limit order (Query Order response) shared by the
// GetOrderInfo fee-enrichment subtests below.
const filledSpotOrderBody = `{"symbol":"KASUSDT","orderId":"1","price":"0.035","origQty":"200","executedQty":"200","cummulativeQuoteQty":"7","type":"LIMIT","side":"SELL","status":"FILLED","time":1736409765000,"updateTime":1736409770000}`

// refuseRepeatedWindows answers an aggregated trades window it has answered before with an error. These fakes never
// fail a request, so a correct pager never asks them for the same window twice: a repeat means it has stopped moving
// back, and without the error the fake would answer it forever and the test would spin until go test's timeout.
func refuseRepeatedWindows(next http.HandlerFunc) http.HandlerFunc {
	var mu sync.Mutex
	seen := make(common.Seen[string])
	return func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/aggTrades") {
			window := r.URL.Query().Get("startTime") + "-" + r.URL.Query().Get("endTime")
			mu.Lock()
			repeated := seen.CheckAndRecord(window)
			mu.Unlock()
			if repeated {
				http.Error(w, `{"code":-1,"msg":"window `+window+` requested again"}`, http.StatusBadRequest)
				return
			}
		}
		next(w, r)
	}
}
