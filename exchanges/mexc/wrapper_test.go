package mexc

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/config"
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
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/logtest"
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

// newContractRefusingTestExchange returns an exchange whose venue refuses the first n reads of contracts' details, as MEXC
// does when requests come too fast, and passes every other request to handler. The test fails unless one more read follows
// them
func newContractRefusingTestExchange(t *testing.T, n int32, handler http.HandlerFunc) *Exchange {
	t.Helper()
	var reads atomic.Int32
	ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/"+futuresContractsRoute.path && reads.Add(1) <= n {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":false,"code":510,"message":"Requests are too frequent, please try again later"}`))
			return
		}
		handler(w, r)
	}, liveUnavailable)
	// Set only after testExchangeFor, which skips the case in a live run, as a skipped case reads nothing
	t.Cleanup(func() {
		assert.Equal(t, n+1, reads.Load(), "contracts' details should be read once more after the last refusal")
	})
	return ex
}

// futuresUnknownContractRoute refuses a contract's details asked for by symbol, as the venue does those of one it does
// not know
func futuresUnknownContractRoute(symbol string) futuresRoute {
	return futuresRoute{
		method: http.MethodGet, path: "contract/detail/country", query: "symbol=" + symbol, envelope: `"success":false,"code":1001,"message":"Contract does not exist"`,
	}
}

// futuresDelistedETHRoute serves the details of ETH_USDT by its symbol, as the venue does those of a contract it has
// delisted, which its list leaves out
var futuresDelistedETHRoute = futuresRoute{
	method: http.MethodGet, path: "contract/detail/country", query: "symbol=ETH_USDT",
	data: `{"symbol":"ETH_USDT","baseCoin":"ETH","quoteCoin":"USDT","settleCoin":"USDT","contractSize":0.01,"state":3}`,
}

// wrapperLinearContract returns futuresContractsReply's linear contract as it decodes
func wrapperLinearContract() *FuturesContractResponse {
	return &FuturesContractResponse{
		Symbol:         "BTC_USDT",
		BaseCoin:       currency.BTC,
		QuoteCoin:      currency.USDT,
		FutureType:     1,
		SettleCoin:     currency.USDT,
		ContractSize:   0.0001,
		MinLeverage:    1,
		MaxLeverage:    500,
		PriceUnit:      0.1,
		VolumeUnit:     1,
		MinVolume:      1,
		MaxVolume:      400000,
		APIAllowed:     true,
		LimitMaxVolume: 2500000,
		CreateTime:     types.Time(time.Unix(1591242684, 0)),
	}
}

// wrapperInverseContract returns futuresContractsReply's inverse contract as it decodes
func wrapperInverseContract() *FuturesContractResponse {
	return &FuturesContractResponse{
		Symbol:         "BTC_USD",
		BaseCoin:       currency.BTC,
		QuoteCoin:      currency.USD,
		FutureType:     1,
		SettleCoin:     currency.BTC,
		ContractSize:   100,
		MinLeverage:    1,
		MaxLeverage:    125,
		PriceUnit:      0.1,
		VolumeUnit:     1,
		MinVolume:      1,
		MaxVolume:      2800,
		APIAllowed:     true,
		LimitMaxVolume: 2800,
		CreateTime:     types.Time(time.Unix(1608718223, 0)),
	}
}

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

func TestSetDefaults(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.SetDefaults()
	for endpoint, exp := range map[exchange.URL]string{
		exchange.RestSpot:                "https://api.mexc.com",
		exchange.RestFutures:             "https://api.mexc.com",
		exchange.WebsocketSpot:           "wss://wbs-api.mexc.com/ws",
		exchange.WebsocketFutures:        "wss://contract.mexc.com/edge?Trans-Protocol=Protobuf",
		exchange.WebsocketFuturesPrivate: "wss://contract.mexc.com/edge",
	} {
		t.Run(endpoint.String(), func(t *testing.T) {
			t.Parallel()
			got, err := ex.API.Endpoints.GetURL(endpoint)
			require.NoErrorf(t, err, "GetURL must not error for %s", endpoint)
			assert.Equalf(t, exp, got, "%s should default to MEXC's endpoint", endpoint)
		})
	}
}

func TestSetup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		endpoints map[string]string
		// withoutPrivateEndpoint leaves the private futures websocket endpoint out of the exchange's defaults
		withoutPrivateEndpoint bool
		exp                    map[any]string
		err                    error
	}{
		{
			name: "futures connections dial the protobuf market data and JSON private endpoints",
			exp: map[any]string{
				futuresPublicConnection:  "wss://contract.mexc.com/edge?Trans-Protocol=Protobuf",
				futuresPrivateConnection: "wss://contract.mexc.com/edge",
			},
		},
		{
			name: "futures connections dial the endpoints the configuration sets",
			endpoints: map[string]string{
				exchange.WebsocketFutures.String():        "wss://public.example.com/edge",
				exchange.WebsocketFuturesPrivate.String(): "wss://private.example.com/edge",
			},
			exp: map[any]string{
				futuresPublicConnection:  "wss://public.example.com/edge",
				futuresPrivateConnection: "wss://private.example.com/edge",
			},
		},
		{
			name:      "spot connections dial the endpoint the configuration sets",
			endpoints: map[string]string{exchange.WebsocketSpot.String(): "wss://spot.example.com/ws"},
			exp:       map[any]string{asset.Spot: "wss://spot.example.com/ws", privateConnection: "wss://spot.example.com/ws"},
		},
		{name: "an exchange without the private futures endpoint", withoutPrivateEndpoint: true, err: exchange.ErrEndpointPathNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			err := testexch.SetupWithConfig(ex, func(exchConf *config.Exchange) {
				exchConf.API.Endpoints = tc.endpoints
				if !tc.withoutPrivateEndpoint {
					return
				}
				defaults := ex.API.Endpoints.GetURLMap()
				ex.API.Endpoints = ex.NewEndpoints()
				for endpoint, u := range defaults {
					if endpoint != exchange.WebsocketFuturesPrivate.String() {
						require.NoErrorf(t, ex.API.Endpoints.SetRunningURL(endpoint, u), "SetRunningURL must not error for %s", endpoint)
					}
				}
			})
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err, "Setup must refuse an exchange without an endpoint it dials")
				return
			}
			require.NoError(t, err, "Setup must not error")
			for filter, exp := range tc.exp {
				conn, err := ex.Websocket.CreateTestConnection(filter)
				require.NoErrorf(t, err, "CreateTestConnection must not error for %s", filter)
				assert.Equalf(t, exp, conn.GetURL(), "the %s connection should dial its endpoint", filter)
			}
		})
	}

	t.Run("the trade feed alone relays the trades handed to the websocket", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.SetupWithConfig(ex, func(exchConf *config.Exchange) {
			exchConf.Features.Enabled = config.FeaturesEnabledConfig{TradeFeed: true}
		}), "Setup must not error")
		require.NoError(t, ex.Websocket.Trade.Update(false, trade.Data{TID: "1"}), "Update must not error")
		assert.Equal(t, []trade.Data{{TID: "1"}}, relayed(t, ex), "the trade should be relayed")
	})

	t.Run("private futures connection waits out the reply limit", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ex := newFuturesWebsocketTestExchange(t)
			conn, err := ex.Websocket.CreateTestConnection(futuresPrivateConnection)
			require.NoError(t, err, "CreateTestConnection must not error")
			start := time.Now()
			reply, err := conn.MatchReturnResponses(t.Context(), futuresWebsocketReplySignature, 1)
			require.NoError(t, err, "MatchReturnResponses must not error")
			require.Error(t, (<-reply).Err, "a reply that never comes must time out")
			assert.Equal(t, exchange.DefaultWebsocketResponseMaxLimit, time.Since(start), "a reply should be waited for until the configured limit")
		})
	})
}

func TestGetFuturesContractDetails(t *testing.T) {
	t.Parallel()
	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		assertFuturesRefusalReturned(t, func(ex *Exchange) error {
			_, err := ex.GetFuturesContractDetails(t.Context(), asset.Futures)
			return err
		})
	})

	_, err := e.GetFuturesContractDetails(t.Context(), asset.Spot)
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset, "GetFuturesContractDetails must refuse a spot asset")
	_, err = e.GetFuturesContractDetails(t.Context(), asset.USDTMarginedFutures)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetFuturesContractDetails must refuse a futures asset the venue does not list")

	linear := futures.Contract{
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
	}
	inverse := futures.Contract{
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
	}
	paused, delivery := linear, linear
	paused.IsActive, paused.Status = false, "paused"
	delivery.Type, delivery.EndDate = futures.Unknown, time.UnixMilli(1774598400000)
	// A local venue serves these in either build, as the live catalogue cannot be made to hold them
	for name, tc := range map[string]struct {
		catalogue string
		exp       []futures.Contract
	}{
		"a paused contract":                 {catalogue: strings.Replace(futuresContractsReply, `"state":0`, `"state":4`, 1), exp: []futures.Contract{paused, inverse}},
		"a delivery contract":               {catalogue: strings.Replace(futuresContractsReply, `"futureType":1`, `"futureType":2,"deliveryTime":1774598400000`, 1), exp: []futures.Contract{delivery, inverse}},
		"a stock contract":                  {catalogue: strings.Replace(futuresContractsReply, `"futureType":1`, `"futureType":1,"type":2,"typeLabel":2`, 1), exp: []futures.Contract{linear, inverse}},
		"a null contract first":             {catalogue: strings.Replace(futuresContractsReply, "[", "[null,", 1), exp: []futures.Contract{linear, inverse}},
		"a null contract between real ones": {catalogue: strings.Replace(futuresContractsReply, "},{", "},null,{", 1), exp: []futures.Contract{linear, inverse}},
		"a null contract last":              {catalogue: strings.TrimSuffix(futuresContractsReply, "]") + ",null]", exp: []futures.Contract{linear, inverse}},
		"a null contract alone":             {catalogue: "[null]", exp: []futures.Contract{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := newPrivateTestExchange(t, futuresHandler(t, futuresRoute{method: http.MethodGet, path: "contract/detail/country", data: tc.catalogue}))
			result, err := ex.GetFuturesContractDetails(t.Context(), asset.Futures)
			require.NoError(t, err, "GetFuturesContractDetails must not error")
			assert.Equal(t, tc.exp, result, "only the real contracts should be mapped")
		})
	}

	testUnsplitSymbolRefused(t, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesContractDetails(ctx, asset.Futures)
		return err
	})

	result, err := e.GetFuturesContractDetails(t.Context(), asset.Futures)
	require.NoError(t, err, "GetFuturesContractDetails must not error")
	if !mockTests {
		contracts := make(map[string]futures.Contract, len(result))
		for i := range result {
			c := result[i]
			contracts[c.Name.String()] = c
			assert.Equalf(t, "MEXC", c.Exchange, "%s should name the exchange", c.Name)
			assert.Equalf(t, asset.Futures, c.Asset, "%s should be a futures contract", c.Name)
			assert.Truef(t, c.Name.Base.Equal(c.Underlying.Base) && c.Name.Quote.Equal(c.Underlying.Quote), "%s should have its own currencies as its underlying, not %s", c.Name, c.Underlying)
			assert.Equalf(t, futures.Perpetual, c.Type, "%s should be perpetual, as the venue lists no delivery contracts", c.Name)
			assert.Containsf(t, []string{"enabled", "delivery", "delivered", "offline", "paused"}, c.Status, "%s should be in a documented state", c.Name)
			if c.IsActive {
				assert.Equalf(t, "enabled", c.Status, "%s should be active only when enabled", c.Name)
			}
			settlement := c.Underlying.Quote
			if c.SettlementType == futures.Inverse {
				settlement = c.Underlying.Base
			}
			assert.Equalf(t, settlement, c.SettlementCurrency, "%s, a %s contract, should settle in its own currency", c.Name, c.SettlementType)
			assert.Equalf(t, c.SettlementCurrency, c.MarginCurrency, "%s should be margined in its settlement currency", c.Name)
			assert.Positivef(t, c.Multiplier, "%s should carry its size", c.Name)
			assert.GreaterOrEqualf(t, c.MaxLeverage, 1.0, "%s should allow a leverage of at least 1", c.Name)
		}
		assert.Len(t, contracts, len(result), "each contract should be listed once")
		// The tested contracts trade without end and opened long before the call, so their dates are known
		before := time.Now()
		for _, exp := range []futures.Contract{linear, inverse} {
			c, ok := contracts[exp.Name.String()]
			require.Truef(t, ok, "%s must be listed", exp.Name)
			assert.Equalf(t, exp.SettlementType, c.SettlementType, "%s should be %s", exp.Name, exp.SettlementType)
			assert.Equalf(t, exp.SettlementCurrency, c.SettlementCurrency, "%s should settle in %s", exp.Name, exp.SettlementCurrency)
			assert.Equalf(t, exp.Multiplier, c.Multiplier, "%s should keep its size", exp.Name)
			assert.Truef(t, c.IsActive, "%s should be active", exp.Name)
			assert.Truef(t, c.StartDate.Before(before.AddDate(-1, 0, 0)), "%s should have opened more than a year before the call, not at %s", exp.Name, c.StartDate)
			assert.Zerof(t, c.EndDate, "%s should have no end", exp.Name)
		}
		return
	}
	// HOOKED_USDT is closed to API trading, so it is listed but not active
	exp := []futures.Contract{
		linear,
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
		inverse,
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
}

func TestFuturesContractStatus(t *testing.T) {
	t.Parallel()
	for state, exp := range map[uint8]string{
		0: "enabled", // MEXC's numbers, so that a wrong constant fails
		1: "delivery",
		2: "delivered",
		3: "offline",
		4: "paused",
		9: "unknown",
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
	require.ErrorIs(t, err, common.ErrNilPointer, "GetLatestFundingRates must refuse a nil request")
	_, err = e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Spot, Pair: spotTradablePair})
	require.ErrorIs(t, err, futures.ErrNotPerpetualFuture, "GetLatestFundingRates must refuse a spot pair")

	for name, pair := range map[string]currency.Pair{"a contract": futuresTradablePair, "the enabled contracts": currency.EMPTYPAIR} {
		t.Run("refuses to predict the rate of "+name, func(t *testing.T) {
			t.Parallel()
			result, err := newUnsentTestExchange(t).GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Futures, Pair: pair, IncludePredictedRate: true})
			assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetLatestFundingRates should refuse before anything is read")
			assert.Nil(t, result, "no rates should be returned with the refusal")
		})
	}

	t.Run("refuses the enabled contracts' rates while futures is disabled", func(t *testing.T) {
		t.Parallel()
		ex := newUnsentTestExchange(t)
		require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Futures, false), "SetAssetEnabled must not error")
		_, err := ex.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Futures})
		assert.ErrorIs(t, err, asset.ErrNotEnabled, "GetLatestFundingRates should refuse before anything is read")
	})

	// checked clears each rate's check time once it is within the call, so the rest can be compared whole
	checked := func(t *testing.T, result []fundingrate.LatestRateResponse, before time.Time) {
		t.Helper()
		after := time.Now()
		for i := range result {
			assert.WithinRangef(t, result[i].TimeChecked, before, after, "rate %d should record that it was checked during the call", i)
			result[i].TimeChecked = time.Time{}
		}
	}
	// assertLive checks a live answer holds a rate for each pair asked for, in order, of a funding period holding the call
	assertLive := func(t *testing.T, result []fundingrate.LatestRateResponse, before time.Time, pairs ...currency.Pair) {
		t.Helper()
		after := time.Now()
		require.Lenf(t, result, len(pairs), "a rate must be returned for each of %v", pairs)
		for i, pair := range pairs {
			r := result[i]
			assert.Equalf(t, "MEXC", r.Exchange, "%s's rate should name the exchange", pair)
			assert.Equalf(t, asset.Futures, r.Asset, "%s's rate should be a futures rate", pair)
			assert.Truef(t, r.Pair.Equal(pair), "rate %d should be %s's", i, pair)
			assert.WithinRangef(t, r.TimeChecked, before, after, "%s's rate should record that it was checked during the call", pair)
			// A minute either side allows for a call made as the venue settles
			assert.WithinRangef(t, r.LatestRate.Time, before.Add(-8*time.Hour-time.Minute), after.Add(time.Minute), "%s's funding period should have started within the last eight hours", pair)
			assert.WithinRangef(t, r.TimeOfNextRate, before.Add(-time.Minute), after.Add(8*time.Hour+time.Minute), "%s's next funding should be within the next eight hours", pair)
			assert.Truef(t, r.LatestRate.Rate.Abs().LessThan(decimal.MustFromFloat(0.05)), "%s's rate %s should be a small fraction", pair, r.LatestRate.Rate)
			assert.Zerof(t, r.PredictedUpcomingRate, "no rate should be predicted for %s, as the venue publishes none for the period after", pair)
		}
	}

	before := time.Now()
	result, err := e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Futures, Pair: futuresTradablePair})
	require.NoError(t, err, "GetLatestFundingRates must not error")
	if mockTests {
		checked(t, result, before)
		// The latest rate is the current funding period's, from the start of its eight hour cycle
		exp := []fundingrate.LatestRateResponse{{
			Exchange:       "MEXC",
			Asset:          asset.Futures,
			Pair:           futuresTradablePair,
			LatestRate:     fundingrate.Rate{Time: time.Unix(1792828800, 0), Rate: decimal.MustFromFloat(0.000034)},
			TimeOfNextRate: time.Unix(1792857600, 0),
		}}
		assert.Equal(t, exp, result, "the current funding period's rate should be mapped")
	} else {
		assertLive(t, result, before, futuresTradablePair)
	}

	before = time.Now()
	result, err = e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Futures})
	require.NoError(t, err, "GetLatestFundingRates must not error for the enabled pairs")
	if mockTests {
		checked(t, result, before)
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
	} else {
		assertLive(t, result, before, futuresTradablePair, futuresInversePair)
	}

	// The enabled contracts' rates are read in one request, and a rate's period starts its cycle before the next
	// funding; without a cycle or a next funding time, the period's start is unknown
	for name, tc := range map[string]struct {
		cycle string
		next  string
		start time.Time
	}{
		"eight hour cycle":                {cycle: "8", next: "1792857600000", start: time.Unix(1792828800, 0)},
		"one hour cycle":                  {cycle: "1", next: "1792857600000", start: time.Unix(1792854000, 0)},
		"no cycle":                        {cycle: "0", next: "1792857600000"},
		"no next funding":                 {cycle: "8", next: "0"},
		"cycle beyond durations":          {cycle: "18446744073709551615", next: "1792857600000"},
		"longest cycle a duration holds":  {cycle: "2562047", next: "1792857600000", start: time.Unix(1792857600, 0).Add(-2562047 * time.Hour)},
		"shortest cycle beyond durations": {cycle: "2562048", next: "1792857600000"},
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
			before := time.Now()
			result, err := ex.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Futures})
			require.NoError(t, err, "GetLatestFundingRates must not error for the enabled pairs")
			assert.EqualValues(t, 1, requests.Load(), "the enabled contracts' rates should be read in one request")
			checked(t, result, before)
			next := time.UnixMilli(1792857600000)
			if tc.next == "0" {
				next = time.Time{}
			}
			exp := make([]fundingrate.LatestRateResponse, 0, 2)
			for _, pair := range []currency.Pair{futuresTradablePair, futuresInversePair} {
				exp = append(exp, fundingrate.LatestRateResponse{
					Exchange:       ex.Name,
					Asset:          asset.Futures,
					Pair:           pair,
					LatestRate:     fundingrate.Rate{Time: tc.start, Rate: decimal.MustFromFloat(0.0001)},
					TimeOfNextRate: next,
				})
			}
			assert.Equal(t, exp, result, "each enabled contract's rate should be timed at its period's start")
		})
	}

	t.Run("contracts settled at different times and cycles", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "contract/funding_rate",
			data: `[{"symbol":"BTC_USDT","fundingRate":0.0001,"collectCycle":8,"nextSettleTime":1792857600000},` +
				`{"symbol":"BTC_USD","fundingRate":0.0002,"collectCycle":2,"nextSettleTime":1792843200000},` +
				`{"symbol":"ETH_USDT","fundingRate":0.0003,"collectCycle":1,"nextSettleTime":1792832400000}]`,
		}), liveUnavailable)
		before := time.Now()
		result, err := ex.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Futures})
		require.NoError(t, err, "GetLatestFundingRates must not error for the enabled pairs")
		checked(t, result, before)
		exp := []fundingrate.LatestRateResponse{
			{
				Exchange: ex.Name, Asset: asset.Futures, Pair: futuresTradablePair, TimeOfNextRate: time.UnixMilli(1792857600000),
				LatestRate: fundingrate.Rate{Time: time.UnixMilli(1792828800000), Rate: decimal.MustFromFloat(0.0001)},
			},
			{
				Exchange: ex.Name, Asset: asset.Futures, Pair: futuresInversePair, TimeOfNextRate: time.UnixMilli(1792843200000),
				LatestRate: fundingrate.Rate{Time: time.UnixMilli(1792836000000), Rate: decimal.MustFromFloat(0.0002)},
			},
		}
		assert.Equal(t, exp, result, "each contract's rate should be timed by its own next funding and cycle")
	})

	t.Run("request for the pairs asked for", func(t *testing.T) {
		t.Parallel()
		rate := func(symbol, fundingRate string) string {
			return `{"symbol":"` + symbol + `","fundingRate":` + fundingRate + `,"collectCycle":8,"nextSettleTime":1792857600000}`
		}
		// The live rate of CISTOCK_USDT before its dividend of 3 December 2026, which MEXC settled at the upper bound
		dividend := rate("BTC_USDT", `0.000135,"maxFundingRate":-0.005847,"minFundingRate":-0.0058471`)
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
				name: "a special dividend's rate is the one it settles at", enabled: currency.Pairs{futuresTradablePair}, pair: futuresTradablePair,
				path: "contract/funding_rate/BTC_USDT", data: dividend,
				exp: futuresTradablePair, rate: -0.005847,
			},
			{
				name: "a special dividend's rate listed among every contract's is the one it settles at", enabled: currency.Pairs{futuresTradablePair},
				path: "contract/funding_rate", data: "[" + rate("ETH_USDT", "0.0007") + "," + dividend + "]",
				exp: futuresTradablePair, rate: -0.005847,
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
				before := time.Now()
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
				checked(t, result, before)
				exp := []fundingrate.LatestRateResponse{{
					Exchange:       ex.Name,
					Asset:          asset.Futures,
					Pair:           tc.exp,
					LatestRate:     fundingrate.Rate{Time: time.UnixMilli(1792828800000), Rate: decimal.MustFromFloat(tc.rate)},
					TimeOfNextRate: time.UnixMilli(1792857600000),
				}}
				assert.Equal(t, exp, result, "the rate should be the one the pair asked for settles at")
			})
		}
	})
}

func TestGetHistoricalFundingRates(t *testing.T) {
	t.Parallel()
	page := func(n int, data string) futuresRoute {
		return futuresRoute{method: http.MethodGet, path: "contract/funding_rate/history", query: "page_num=" + strconv.Itoa(n) + "&page_size=1000&symbol=BTC_USDT", data: data}
	}
	t.Run("pages", func(t *testing.T) {
		t.Parallel()
		newest := time.UnixMilli(1792800000000).UTC()
		settled := func(i int) time.Time { return newest.Add(-time.Duration(i) * 8 * time.Hour) }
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
			// noContentPage, where set, is the page the venue answers with 204 No Content and no body
			noContentPage int
			exp           []fundingrate.Rate
			err           error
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
			"no history, its data absent": {
				routes: []futuresRoute{page(1, "")},
				err:    fundingrate.ErrNoFundingRatesFound,
			},
			"no history, an empty 204 reply": {
				noContentPage: 1,
				err:           fundingrate.ErrNoFundingRatesFound,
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
			"a page with its data absent after a full page": {
				start:  settled(1500),
				routes: []futuresRoute{page(1, fundingRatePage(newest, 0, 1000, 0.0001)), page(2, "")},
				exp:    rates(999, 0, 0.0001),
			},
			"an empty 204 reply after a full page": {
				start:         settled(1500),
				routes:        []futuresRoute{page(1, fundingRatePage(newest, 0, 1000, 0.0001))},
				noContentPage: 2,
				exp:           rates(999, 0, 0.0001),
			},
			// The page read after a full one decodes its rates afresh, so a rate the venue leaves out reads as zero
			"a later page's rate absent": {
				start: settled(1001),
				routes: []futuresRoute{
					page(1, fundingRatePage(newest, 0, 1000, 0.0001)),
					page(2, `{"pageSize":1000,"currentPage":2,"resultList":[{"symbol":"BTC_USDT","collectCycle":8,"settleTime":`+strconv.FormatInt(settled(1000).UnixMilli(), 10)+
						`},{"symbol":"BTC_USDT","fundingRate":0.0003,"collectCycle":8,"settleTime":`+strconv.FormatInt(settled(1001).UnixMilli(), 10)+`}]}`),
				},
				exp: slices.Concat(rates(1001, 1001, 0.0003), rates(1000, 1000, 0), rates(999, 0, 0.0001)),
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
				refused, noContent := page(tc.refusedPage, ""), page(tc.noContentPage, "")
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
					if tc.noContentPage != 0 && noContent.matches(t, r, nil) {
						w.WriteHeader(http.StatusNoContent)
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

	// One call reads 50 pages of 1000 settlements, 45 years of them at eight hours apart, so a history one longer is cut
	t.Run("a history longer than one call reads", func(t *testing.T) {
		t.Parallel()
		newest := time.Date(2060, 1, 1, 0, 0, 0, 0, time.UTC)
		read := make([]fundingrate.Rate, 50000)
		for i := range read {
			read[i] = fundingrate.Rate{Time: newest.Add(-time.Duration(len(read)-1-i) * 8 * time.Hour), Rate: decimal.MustFromFloat(0.0001)}
		}
		oldestRead := read[0].Time
		pages := make([]futuresRoute, 51)
		for i := range pages {
			pages[i] = page(i+1, fundingRatePage(newest, i*1000, min(1000, len(read)+1-i*1000), 0.0001))
		}
		for name, tc := range map[string]struct {
			start, end    time.Time
			respectLimits bool
			exp           []fundingrate.Rate
			err           error
		}{
			"a window from before the oldest rate read":                               {start: oldestRead.Add(-8 * time.Hour), err: fundingrate.ErrFundingRateOutsideLimits},
			"a window from before the oldest rate read, respecting the limits":        {start: oldestRead.Add(-8 * time.Hour), respectLimits: true, exp: read},
			"a window from the oldest rate read":                                      {start: oldestRead, exp: read},
			"the oldest rate read alone":                                              {start: oldestRead, end: oldestRead.Add(time.Hour), exp: read[:1]},
			"the latest by a date before the oldest rate read":                        {end: oldestRead.Add(-time.Hour), err: fundingrate.ErrFundingRateOutsideLimits},
			"the latest by a date before the oldest rate read, respecting the limits": {end: oldestRead.Add(-time.Hour), respectLimits: true, err: fundingrate.ErrNoFundingRatesFound},
			"the latest by a date, all but one of them read":                          {end: read[998].Time, err: fundingrate.ErrFundingRateOutsideLimits},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				handler, reads := countRequests(futuresHandler(t, pages...))
				ex := newPrivateTestExchange(t, handler)
				result, err := ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.Futures, Pair: futuresTradablePair, StartDate: tc.start, EndDate: tc.end, RespectHistoryLimits: tc.respectLimits})
				assert.EqualValues(t, 50, reads.Load(), "every page one call allows should be read, and no more")
				if tc.err != nil {
					assert.ErrorIs(t, err, tc.err, "GetHistoricalFundingRates should return the error expected")
					assert.Nil(t, result, "no rates should be returned with an error")
					return
				}
				require.NoError(t, err, "GetHistoricalFundingRates must not error")
				assert.Equal(t, oldestRead, result.StartDate.UTC(), "the result should start at the oldest rate read")
				assert.Equal(t, tc.exp[len(tc.exp)-1].Time, result.EndDate.UTC(), "the result should end at the newest rate asked for")
				// Compared apart from testify, as its diff of 50,000 rates would swamp a failure
				assert.True(t, slices.EqualFunc(tc.exp, result.FundingRates, func(a, b fundingrate.Rate) bool { return a.Time.Equal(b.Time) && a.Rate.Equal(b.Rate) }), "every rate read in the window asked for should be returned once, oldest first")
			})
		}
	})

	// A retry policy may refuse a read with any error, and a read cancelled once its headers arrive fails with the
	// cancellation's cause, so a read failing either way with common.ErrNoResponse shows a failed read is returned
	// rather than taken for a page without data
	for failedPage := 1; failedPage <= 2; failedPage++ {
		for form, readErr := range map[string]error{
			"no response":                   common.ErrNoResponse,
			"an error wrapping no response": fmt.Errorf("page read refused: %w", common.ErrNoResponse),
		} {
			for how, cancelled := range map[string]bool{"refused": false, "cancelled": true} {
				t.Run("page "+strconv.Itoa(failedPage)+" read "+how+" with "+form, func(t *testing.T) {
					t.Parallel()
					ctx, cancel := context.WithCancelCause(t.Context())
					defer cancel(nil)
					newest := time.UnixMilli(1792800000000).UTC()
					routes := futuresHandler(t, page(1, fundingRatePage(newest, 0, 1000, 0.0001)), page(2, fundingRatePage(newest, 1000, 1000, 0.0001)))
					var mu sync.Mutex
					var pagesRead []string
					venue := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						mu.Lock()
						pagesRead = append(pagesRead, r.URL.Query().Get("page_num"))
						read := len(pagesRead)
						mu.Unlock()
						if read > failedPage {
							t.Errorf("the pages should not be read past the failed read, the last for %s", r.URL)
							http.Error(w, "read past the failed page", http.StatusBadRequest)
							return
						}
						if !cancelled || read != failedPage {
							routes(w, r)
							return
						}
						// The body is held open, so that its read fails with the cancellation rather than completing
						w.Header().Set("Content-Type", "application/json")
						_, _ = w.Write([]byte(`{"success":true,"code":0,"data":{"resultList":[`))
						assert.NoError(t, http.NewResponseController(w).Flush(), "Flush should not error")
						select {
						case <-r.Context().Done():
						case <-time.After(localVenueWait):
							t.Error("the cancelled read should close its connection")
						}
					}))
					ex := newPrivateTestExchange(t, func(_ http.ResponseWriter, r *http.Request) { t.Errorf("unexpected request %s", r.URL) })
					setup := ex.Requester
					t.Cleanup(func() { assert.NoError(t, setup.Shutdown(), "Shutdown should not error") })
					requester, err := request.New(ex.Name, venue.Client(), request.WithRetryPolicy(func(resp *http.Response, err error) (bool, error) {
						if err == nil && resp.Request.URL.Query().Get("page_num") == strconv.Itoa(failedPage) {
							if cancelled {
								cancel(readErr)
								return false, nil
							}
							return false, readErr
						}
						return request.DefaultRetryPolicy(resp, err)
					}))
					require.NoError(t, err, "request.New must not error")
					t.Cleanup(func() { assert.NoError(t, requester.Shutdown(), "Shutdown should not error") })
					require.NoError(t, ex.SetRequester(requester), "SetRequester must not error")
					require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestFutures.String(), venue.URL), "SetRunningURL must not error")
					result, err := ex.GetHistoricalFundingRates(ctx, &fundingrate.HistoricalRatesRequest{Asset: asset.Futures, Pair: futuresTradablePair, StartDate: newest.Add(-1500 * 8 * time.Hour)})
					assert.ErrorIs(t, err, readErr, "GetHistoricalFundingRates should return a failed page read's error")
					assert.Nil(t, result, "no rates should be returned with an error")
					expPages := make([]string, failedPage)
					for i := range expPages {
						expPages[i] = strconv.Itoa(i + 1)
					}
					mu.Lock()
					defer mu.Unlock()
					assert.Equal(t, expPages, pagesRead, "the pages should be read in order up to the failed one")
				})
			}
		}
	}

	t.Run("the predicted rate asked for", func(t *testing.T) {
		t.Parallel()
		current := func(symbol string) string {
			return `{"symbol":"` + symbol + `","fundingRate":0.0002,"collectCycle":8,"nextSettleTime":1792828800000}`
		}
		for _, tc := range []struct {
			name string
			pair currency.Pair
			// settlements counts the rates the history lists
			settlements int
			end         time.Time
			// reply answers the current rate read, which a window without a settled rate leaves unread
			reply     string
			reads     int32
			err       error
			mention   string
			predicted float64
		}{
			{name: "no current rate", settlements: 1, reply: `{"success":true,"code":0,"data":null}`, reads: 1, err: fundingrate.ErrNoFundingRatesFound, mention: "BTC_USDT"},
			{name: "no current rate listed", settlements: 1, reply: `{"success":true,"code":0,"data":[]}`, reads: 1, err: fundingrate.ErrNoFundingRatesFound, mention: "BTC_USDT"},
			{name: "a null current rate", settlements: 1, reply: `{"success":true,"code":0,"data":[null]}`, reads: 1, err: fundingrate.ErrNoFundingRatesFound, mention: "BTC_USDT"},
			{name: "the contract's current rate and another", settlements: 1, reply: `{"success":true,"code":0,"data":[` + current("BTC_USDT") + `,` + current("ETH_USDT") + `]}`, reads: 1, err: fundingrate.ErrNoFundingRatesFound, mention: "BTC_USDT"},
			{name: "another contract's current rate and the contract's", settlements: 1, reply: `{"success":true,"code":0,"data":[` + current("ETH_USDT") + `,` + current("BTC_USDT") + `]}`, reads: 1, err: fundingrate.ErrNoFundingRatesFound, mention: "BTC_USDT"},
			{name: "another contract's current rate", settlements: 1, reply: `{"success":true,"code":0,"data":` + current("ETH_USDT") + `}`, reads: 1, err: fundingrate.ErrNoFundingRatesFound, mention: "BTC_USDT"},
			{name: "a null current rate and another contract's", settlements: 1, reply: `{"success":true,"code":0,"data":[null,` + current("ETH_USDT") + `]}`, reads: 1, err: fundingrate.ErrNoFundingRatesFound, mention: "BTC_USDT"},
			{name: "the contract's current rate twice", settlements: 1, reply: `{"success":true,"code":0,"data":[` + current("BTC_USDT") + `,` + current("BTC_USDT") + `]}`, reads: 1, err: fundingrate.ErrNoFundingRatesFound, mention: "BTC_USDT"},
			{name: "the current rate read refused", settlements: 1, reply: `{"success":false,"code":510,"message":"Requests are too frequent, please try again later"}`, reads: 1, err: errFuturesRequestFailed, mention: "510"},
			{name: "no rate settled", err: fundingrate.ErrNoFundingRatesFound},
			{name: "the only rate settled after the window", settlements: 1, end: time.UnixMilli(1792800000000).Add(-time.Hour), err: fundingrate.ErrNoFundingRatesFound},
			{name: "the contract's current rate", settlements: 1, reply: `{"success":true,"code":0,"data":` + current("BTC_USDT") + `}`, reads: 1, predicted: 0.0002},
			{name: "an unformatted pair", pair: unformattedPair, settlements: 1, reply: `{"success":true,"code":0,"data":` + current("BTC_USDT") + `}`, reads: 1, predicted: 0.0002},
			{name: "a special dividend's current rate, outside its bounds", settlements: 1, reply: `{"success":true,"code":0,"data":` + strings.Replace(current("BTC_USDT"), `0.0002`, `0.000135,"maxFundingRate":-0.005847,"minFundingRate":-0.0058471`, 1) + `}`, reads: 1, predicted: -0.005847},
			{name: "a null current rate before the contract's", settlements: 1, reply: `{"success":true,"code":0,"data":[null,` + current("BTC_USDT") + `]}`, reads: 1, predicted: 0.0002},
			{name: "a null current rate after the contract's", settlements: 1, reply: `{"success":true,"code":0,"data":[` + current("BTC_USDT") + `,null]}`, reads: 1, predicted: 0.0002},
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
				result, err := ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.Futures, Pair: cmp.Or(tc.pair, futuresTradablePair), EndDate: tc.end, IncludePredictedRate: true})
				assert.Equal(t, tc.reads, reads.Load(), "the current rate should be read once a rate has settled within the window, and only then")
				if tc.err == nil {
					require.NoError(t, err, "GetHistoricalFundingRates must not error")
					assert.Equal(t, futuresTradablePair, result.Pair, "the rates should name the contract in MEXC's form")
					next := time.UnixMilli(1792828800000).UTC()
					assert.Equal(t, next, result.TimeOfNextRate.UTC(), "the next funding should be the contract's")
					assert.Equal(t, next, result.PredictedUpcomingRate.Time.UTC(), "the predicted rate should be settled at the contract's next funding")
					assert.Equal(t, decimal.MustFromFloat(tc.predicted), result.PredictedUpcomingRate.Rate, "the predicted rate should be the one the contract settles at")
					return
				}
				if assert.ErrorIs(t, err, tc.err, "GetHistoricalFundingRates should return the error expected") && tc.mention != "" {
					assert.ErrorContains(t, err, tc.mention, "the error should carry the contract or the refusal")
				}
				assert.Nil(t, result, "no rates should be returned with an error")
			})
		}
	})

	_, err := e.GetHistoricalFundingRates(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetHistoricalFundingRates must refuse a nil request")
	_, err = e.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.Spot, Pair: spotTradablePair})
	require.ErrorIs(t, err, futures.ErrNotPerpetualFuture, "GetHistoricalFundingRates must refuse a spot pair")
	_, err = e.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.Futures})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetHistoricalFundingRates must refuse a request naming no pair")
	_, err = e.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.Futures, Pair: futuresTradablePair, IncludePayments: true})
	require.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetHistoricalFundingRates must refuse to include funding payments")
	start, end := futuresWindow()
	_, err = e.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.Futures, Pair: futuresTradablePair, StartDate: end, EndDate: start})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetHistoricalFundingRates must refuse a window ending before it starts")

	// assertLiveRates checks a live answer is the contract's, its rates in order and plausible, and that its dates are
	// those of the rates it returns
	assertLiveRates := func(t *testing.T, result *fundingrate.HistoricalRates) {
		t.Helper()
		require.NotNil(t, result, "rates must be returned")
		require.NotEmpty(t, result.FundingRates, "settled rates must be returned")
		assert.Equal(t, "MEXC", result.Exchange, "the rates should name the exchange")
		assert.Equal(t, asset.Futures, result.Asset, "the rates should be futures rates")
		assert.True(t, result.Pair.Equal(futuresTradablePair), "the rates should be the contract's asked for")
		for i, rate := range result.FundingRates {
			if i > 0 {
				assert.Truef(t, rate.Time.After(result.FundingRates[i-1].Time), "rate %d should follow the one before it", i)
			}
			assert.Truef(t, rate.Rate.Abs().LessThan(decimal.MustFromFloat(0.05)), "rate %d of %s should be a small fraction", i, rate.Rate)
		}
		assert.Equal(t, result.FundingRates[0].Time, result.StartDate, "the start should be the oldest rate's settlement")
		assert.Equal(t, result.FundingRates[len(result.FundingRates)-1], result.LatestRate, "the latest rate should be the newest settled")
		assert.Equal(t, result.LatestRate.Time, result.EndDate, "the end should be the newest rate's settlement")
	}

	before := time.Now()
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
		after := time.Now()
		assertLiveRates(t, result)
		assert.LessOrEqual(t, len(result.FundingRates), 1000, "the latest 1000 rates at most should be returned")
		// A minute either side allows for a call made as the venue settles
		assert.WithinRange(t, result.LatestRate.Time, before.Add(-8*time.Hour-time.Minute), after.Add(time.Minute), "the latest rate should have settled within the last eight hours")
		assert.WithinRange(t, result.TimeOfNextRate, before.Add(-time.Minute), after.Add(8*time.Hour+time.Minute), "the next funding should be within the next eight hours")
		assert.Equal(t, result.TimeOfNextRate, result.PredictedUpcomingRate.Time, "the predicted rate should be settled at the next funding")
		assert.True(t, result.PredictedUpcomingRate.Rate.Abs().LessThan(decimal.MustFromFloat(0.05)), "the predicted rate should be a small fraction")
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
	assertLiveRates(t, result)
	for i := range result.FundingRates {
		assert.WithinRangef(t, result.FundingRates[i].Time, start, end, "rate %d should be settled within the window", i)
	}
	assert.Zero(t, result.PredictedUpcomingRate, "no rate should be predicted when none is asked for")
	assert.Zero(t, result.TimeOfNextRate, "no next funding should be given when no predicted rate is asked for")
}

func TestFuturesSettlingRate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                      string
		stated, lower, upper, exp float64
	}{
		{name: "a rate within its bounds", stated: 0.0001, lower: -0.002, upper: 0.002, exp: 0.0001},
		{name: "a rate below its bounds", stated: -0.003, lower: -0.002, upper: 0.002, exp: -0.002},
		{name: "a rate above its bounds", stated: 0.000135, lower: -0.0058471, upper: -0.005847, exp: -0.005847},
		{name: "a rate of zero above its bounds", lower: -0.0054555, upper: -0.005455, exp: -0.005455},
		{name: "a rate below bounds above zero", stated: 0.001, lower: 0.002, upper: 0.003, exp: 0.002},
		{name: "a rate without bounds", stated: 0.0001, exp: 0.0001},
		{name: "a rate above its upper bound, without a lower one", stated: -0.001, upper: -0.002, exp: -0.001},
		{name: "a rate below its lower bound, without an upper one", stated: 0.001, lower: 0.002, exp: 0.001},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := futuresSettlingRate(&FuturesFundingRateResponse{FundingRate: tc.stated, MinFundingRate: tc.lower, MaxFundingRate: tc.upper})
			assert.Equal(t, tc.exp, got, "futuresSettlingRate should hold the stated rate within its bounds")
		})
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

func TestGetCollateralCurrencyForContract(t *testing.T) {
	t.Parallel()
	_, _, err := e.GetCollateralCurrencyForContract(asset.Spot, spotTradablePair)
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset, "GetCollateralCurrencyForContract must refuse a spot pair")
	_, _, err = e.GetCollateralCurrencyForContract(asset.Futures, currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetCollateralCurrencyForContract must refuse an empty pair")

	ex := newPrivateTestExchange(t, futuresHandler(t, futuresContractsRoute))
	_, _, err = ex.GetCollateralCurrencyForContract(asset.Futures, futuresTradablePair)
	require.ErrorIs(t, err, errContractNotFound, "an unread contract must not be guessed")

	_, err = ex.GetFuturesContracts(t.Context(), currency.EMPTYPAIR)
	require.NoError(t, err, "GetFuturesContracts must not error")
	for p, exp := range map[currency.Pair]currency.Code{futuresTradablePair: currency.USDT, futuresInversePair: currency.BTC, currency.NewBTCUSDT(): currency.USDT} {
		t.Run(p.String(), func(t *testing.T) {
			t.Parallel()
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
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetOpenInterest must refuse a spot pair")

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
			handler, requests := countRequests(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "refused", http.StatusTeapot) })
			ex := testExchangeFor(t, handler, liveUnavailable)
			result, err := ex.GetOpenInterest(t.Context(), tc.keys...)
			assert.ErrorIsf(t, err, tc.err, "GetOpenInterest should return the error expected for %s", tc.name)
			assert.Emptyf(t, result, "no open interest should be returned for %s", tc.name)
			assert.Equalf(t, tc.requests, requests.Load(), "the requests expected should be sent for %s", tc.name)
		})
	}
	t.Run("2 contracts asked for after the call is cancelled", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		result, err := newUnsentTestExchange(t).GetOpenInterest(ctx, linear, inverse)
		assert.ErrorIs(t, err, context.Canceled, "GetOpenInterest should return the cancellation")
		assert.Empty(t, result, "no open interest should be returned once cancelled")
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
	detailsOfBTCUSD := `[{"symbol":"BTC_USD","baseCoin":"BTC","quoteCoin":"USD","settleCoin":"BTC","contractSize":100,"state":0,"apiAllowed":true}]`
	detailsOfETHUSDT := `[{"symbol":"ETH_USDT","baseCoin":"ETH","quoteCoin":"USDT","settleCoin":"USDT","contractSize":0.01,"state":0,"apiAllowed":true}]`
	for _, tc := range []struct {
		name string
		keys []key.PairAsset
		// catalogue is the venue's contract catalogue, which it refuses when empty
		catalogue  string
		readBefore []string
		// missing names the contracts whose details the venue gives neither in its catalogue nor by symbol, in the order
		// it lists their tickers
		missing []string
	}{
		{name: "0 contracts asked for, the venue giving no details of BTC_USDT", catalogue: detailsOfBTCUSD, missing: []string{"BTC_USDT"}},
		{name: "BTC_USDT asked for alone, the venue giving no details of it", keys: []key.PairAsset{linear}, catalogue: detailsOfBTCUSD, missing: []string{"BTC_USDT"}},
		{name: "2 contracts asked for, the venue giving no details of BTC_USDT", keys: []key.PairAsset{linear, inverse}, catalogue: detailsOfBTCUSD, missing: []string{"BTC_USDT"}},
		{name: "0 contracts asked for, the venue giving details of neither", catalogue: detailsOfETHUSDT, missing: []string{"BTC_USD", "BTC_USDT"}},
		{name: "2 contracts asked for, the venue giving details of neither", keys: []key.PairAsset{linear, inverse}, catalogue: detailsOfETHUSDT, missing: []string{"BTC_USD", "BTC_USDT"}},
		{name: "0 contracts asked for, the venue refusing its catalogue"},
		{name: "BTC_USDT asked for alone, the venue refusing its catalogue", keys: []key.PairAsset{linear}},
		{name: "2 contracts asked for, the venue refusing its catalogue", keys: []key.PairAsset{linear, inverse}},
		{name: "2 contracts asked for, BTC_USDT read before and the venue refusing its catalogue", keys: []key.PairAsset{linear, inverse}, readBefore: []string{"BTC_USDT"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			details := futuresHandler(t,
				futuresRoute{method: http.MethodGet, path: "contract/ticker", query: "symbol=BTC_USDT", data: `{"symbol":"BTC_USDT","holdVol":490217124}`},
				futuresRoute{method: http.MethodGet, path: "contract/ticker", data: `[{"symbol":"BTC_USD","holdVol":1724933},{"symbol":"BTC_USDT","holdVol":490217124}]`},
				futuresRoute{method: http.MethodGet, path: "contract/detail/country", data: tc.catalogue},
				futuresUnknownContractRoute("BTC_USDT"), futuresUnknownContractRoute("BTC_USD"),
			)
			venue, reads := countCatalogueReads(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.catalogue == "" && r.URL.Path == "/api/v1/contract/detail/country" && r.URL.RawQuery == "" {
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
			if tc.catalogue == "" {
				assert.ErrorIsf(t, err, request.ErrBadStatus, "GetOpenInterest should return the venue's refusal for %s", tc.name)
				assert.ErrorContainsf(t, err, "418", "the venue's status should be kept in the error for %s", tc.name)
			} else {
				assert.ErrorIsf(t, err, errFuturesRequestFailed, "GetOpenInterest should not guess a contract's size for %s", tc.name)
				refusals := make([]string, len(tc.missing))
				for i, symbol := range tc.missing {
					refusals[i] = "error reading the details of contract " + symbol + ": futures request failed: code 1001: Contract does not exist"
				}
				assert.EqualErrorf(t, err, strings.Join(refusals, ", "), "the error should name each contract without details for %s", tc.name)
			}
			assert.Emptyf(t, result, "no open interest should be returned with the error for %s", tc.name)
			assert.EqualValuesf(t, 1+len(tc.missing), reads.Load(), "the contract catalogue, and each contract it leaves out, should be read once for %s", tc.name)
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
	t.Run("a contract the catalogue leaves out asked for twice beside another", func(t *testing.T) {
		t.Parallel()
		venue, reads := countCatalogueReads(t, futuresHandler(t,
			futuresRoute{method: http.MethodGet, path: "contract/ticker", data: `[{"symbol":"BTC_USDT","holdVol":490217124},{"symbol":"BTC_USD","holdVol":1724933}]`},
			futuresRoute{method: http.MethodGet, path: "contract/detail/country", data: detailsOfBTCUSD},
			futuresRoute{method: http.MethodGet, path: "contract/detail/country", query: "symbol=BTC_USDT", data: `{"symbol":"BTC_USDT","contractSize":0.0001,"isHidden":true}`},
		))
		ex := newPrivateTestExchange(t, venue)
		exp := []futures.OpenInterest{
			{Key: key.NewExchangeAssetPair("MEXC", asset.Futures, futuresTradablePair), OpenInterest: 49021.712400000004},
			{Key: key.NewExchangeAssetPair("MEXC", asset.Futures, futuresInversePair), OpenInterest: 172493300},
		}
		for call := range 2 {
			result, err := ex.GetOpenInterest(t.Context(), linear, inverse)
			require.NoErrorf(t, err, "GetOpenInterest must not error for call %d", call+1)
			assert.Equalf(t, exp, result, "both contracts should be returned for call %d", call+1)
		}
		assert.Equal(t, int32(2), reads.Load(), "the catalogue, and the contract it leaves out, should be read once")
	})
	for name, query := range map[string]string{"the catalogue": "", "a contract the catalogue leaves out": "symbol=BTC_USDT"} {
		t.Run("the call cancelled while "+name+" is read", func(t *testing.T) {
			t.Parallel()
			ctx, venue := cancelDuringCatalogueRead(t, query, futuresHandler(t,
				futuresRoute{method: http.MethodGet, path: "contract/ticker", data: `[{"symbol":"BTC_USDT","holdVol":490217124},{"symbol":"BTC_USD","holdVol":1724933}]`},
				futuresRoute{method: http.MethodGet, path: "contract/detail/country", data: detailsOfBTCUSD},
			))
			result, err := newPrivateTestExchange(t, venue).GetOpenInterest(ctx, linear, inverse)
			assert.ErrorIs(t, err, context.Canceled, "GetOpenInterest should return the cancellation")
			assert.Empty(t, result, "no open interest should be returned once cancelled")
		})
	}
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
	// The open interest is the contracts held times each contract's size, in the base currency of a linear contract
	// and the quote currency of an inverse one
	if mockTests {
		exp := []futures.OpenInterest{{Key: key.NewExchangeAssetPair("MEXC", asset.Futures, futuresTradablePair), OpenInterest: 48989.418000000005}}
		assert.Equal(t, exp, result, "the contract's open interest should be mapped")
	} else {
		require.Len(t, result, 1, "the contract's open interest must be returned")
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
	// Serial: each exchange's cases run in order, so that a call keeping contracts from the case before shows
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
			result, err := tc.ex.GetOpenInterest(t.Context(), tc.keys...)
			require.NoErrorf(t, err, "GetOpenInterest must not error for %s", tc.name)
			// A caller can look a contract up by its key, so each key must hold the shared currency items, not copies
			for _, interest := range result {
				assert.Truef(t, slices.ContainsFunc(tc.exp, func(exp futures.OpenInterest) bool { return exp.Key == interest.Key }), "%v should be keyed as expected for %s", interest.Key, tc.name)
			}
			// silent and unrecorded serve local replies, so their amounts are known in a live build too
			if mockTests || tc.ex == silent || tc.ex == unrecorded {
				assert.ElementsMatchf(t, tc.exp, result, "GetOpenInterest should return each selected contract's open interest for %s", tc.name)
				return
			}
			assert.ElementsMatchf(t, keysOf(tc.exp), keysOf(result), "GetOpenInterest should return the contracts selected for %s", tc.name)
			for _, interest := range result {
				assert.Positivef(t, interest.OpenInterest, "%v should have a positive open interest for %s", interest.Key, tc.name)
			}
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

func TestFuturesTickerPrice(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.Name = testExchangeName(t)
	// Every price and amount differs, so a field read from another shows. The linear contract is asked for outside the
	// venue's format, as UpdateTicker returns a ticker under the pair asked for
	for _, tc := range []struct {
		name     string
		ticker   *FuturesTickerResponse
		contract *FuturesContractResponse
		pair     currency.Pair
		exp      *ticker.Price
	}{
		{
			// A linear contract's base volume and open interest are its contracts times their size, and its quote volume is
			// its turnover
			name: "linear contract",
			ticker: &FuturesTickerResponse{
				ContractID: 10, Symbol: "BTC_USDT", LastPrice: 59859.1, BestBidPrice: 59859, BestAskPrice: 59859.2, Volume24Hour: 528827621,
				Amount24Hour: 3163024582.71, HoldVolume: 639956119, Low24Hour: 58210.3, High24Hour: 61020.5, PriceChangeRate: -0.0191,
				PriceChange: -1164.6, IndexPrice: 59871.8, FairPrice: 59860.4, FundingRate: 0.0001, MaxBidPrice: 65845.9,
				MinAskPrice: 53873.2, Timestamp: types.Time(time.UnixMilli(1795806950938)),
			},
			contract: wrapperLinearContract(),
			pair:     currency.NewPairWithDelimiter("btc", "usdt", currency.DashDelimiter),
			exp: &ticker.Price{
				Last: 59859.1, High: 61020.5, Low: 58210.3, Bid: 59859, Ask: 59859.2, BaseVolume: 52882.7621, QuoteVolume: 3163024582.71,
				OpenInterest: 63995.6119, MarkPrice: 59860.4, IndexPrice: 59871.8, Pair: currency.NewPairWithDelimiter("btc", "usdt", currency.DashDelimiter),
				ExchangeName: ex.Name, AssetType: asset.Futures, LastUpdated: time.UnixMilli(1795806950938),
			},
		},
		{
			// A contract settled in its quote currency is linear, whichever currency that is
			name: "linear contract settled in USDC",
			ticker: &FuturesTickerResponse{
				ContractID: 1104, Symbol: "BTC_USDC", LastPrice: 59798.5, BestBidPrice: 59798.2, BestAskPrice: 59798.9, Volume24Hour: 11420803,
				Amount24Hour: 68291044.37, HoldVolume: 30817658, Low24Hour: 58104.6, High24Hour: 60944.2, PriceChangeRate: -0.0187,
				PriceChange: -1139.4, IndexPrice: 59803.1, FairPrice: 59799.4, FundingRate: 0.00005, MaxBidPrice: 65783.4,
				MinAskPrice: 53822.8, Timestamp: types.Time(time.UnixMilli(1795806951172)),
			},
			contract: &FuturesContractResponse{Symbol: "BTC_USDC", BaseCoin: currency.BTC, QuoteCoin: currency.USDC, SettleCoin: currency.USDC, ContractSize: 0.0001},
			pair:     currency.NewPairWithDelimiter("BTC", "USDC", currency.UnderscoreDelimiter),
			exp: &ticker.Price{
				Last: 59798.5, High: 60944.2, Low: 58104.6, Bid: 59798.2, Ask: 59798.9, BaseVolume: 1142.0803, QuoteVolume: 68291044.37,
				OpenInterest: 3081.7658, MarkPrice: 59799.4, IndexPrice: 59803.1, Pair: currency.NewPairWithDelimiter("BTC", "USDC", currency.UnderscoreDelimiter),
				ExchangeName: ex.Name, AssetType: asset.Futures, LastUpdated: time.UnixMilli(1795806951172),
			},
		},
		{
			// A contract settled in its quote currency is linear, whatever its size
			name: "linear contract sized above one",
			ticker: &FuturesTickerResponse{
				ContractID: 169, Symbol: "XEC_USDT", LastPrice: 0.000004352, BestBidPrice: 0.00000435, BestAskPrice: 0.000004353, Volume24Hour: 3204465,
				Amount24Hour: 140851.35082, HoldVolume: 55355362, Low24Hour: 0.000004323, High24Hour: 0.000004518, PriceChangeRate: 0.0057,
				PriceChange: 0.000000025, IndexPrice: 0.000004356, FairPrice: 0.000004354, FundingRate: -0.000072, MaxBidPrice: 0.000005227,
				MinAskPrice: 0.000003484, Timestamp: types.Time(time.UnixMilli(1797886681294)),
			},
			contract: &FuturesContractResponse{Symbol: "XEC_USDT", BaseCoin: currency.NewCode("XEC"), QuoteCoin: currency.USDT, SettleCoin: currency.USDT, ContractSize: 10000},
			pair:     currency.NewPairWithDelimiter("XEC", "USDT", currency.UnderscoreDelimiter),
			exp: &ticker.Price{
				Last: 0.000004352, High: 0.000004518, Low: 0.000004323, Bid: 0.00000435, Ask: 0.000004353, BaseVolume: 32044650000, QuoteVolume: 140851.35082,
				OpenInterest: 553553620000, MarkPrice: 0.000004354, IndexPrice: 0.000004356, Pair: currency.NewPairWithDelimiter("XEC", "USDT", currency.UnderscoreDelimiter),
				ExchangeName: ex.Name, AssetType: asset.Futures, LastUpdated: time.UnixMilli(1797886681294),
			},
		},
		{
			// An inverse contract's base volume is its turnover, and its quote volume and open interest are its contracts
			// times their size
			name: "inverse contract",
			ticker: &FuturesTickerResponse{
				ContractID: 11, Symbol: "BTC_USD", LastPrice: 59798.5, BestBidPrice: 59798.4, BestAskPrice: 59798.6, Volume24Hour: 108710,
				Amount24Hour: 181.7934, HoldVolume: 1724933, Low24Hour: 58120.7, High24Hour: 60950.1, PriceChangeRate: -0.0189,
				PriceChange: -1151.6, IndexPrice: 59805.6, FairPrice: 59799.1, FundingRate: 0.0002, MaxBidPrice: 65778.3,
				MinAskPrice: 53818.6, Timestamp: types.Time(time.UnixMilli(1795806951058)),
			},
			contract: wrapperInverseContract(),
			pair:     futuresInversePair,
			exp: &ticker.Price{
				Last: 59798.5, High: 60950.1, Low: 58120.7, Bid: 59798.4, Ask: 59798.6, BaseVolume: 181.7934, QuoteVolume: 10871000,
				OpenInterest: 172493300, MarkPrice: 59799.1, IndexPrice: 59805.6, Pair: futuresInversePair, ExchangeName: ex.Name,
				AssetType: asset.Futures, LastUpdated: time.UnixMilli(1795806951058),
			},
		},
		{
			// A contract settled in its base currency is inverse, whichever currency that is, and is sized as its own
			name: "inverse contract settled in ETH",
			ticker: &FuturesTickerResponse{
				ContractID: 78, Symbol: "ETH_USD", LastPrice: 1483.36, BestBidPrice: 1483.35, BestAskPrice: 1483.37, Volume24Hour: 736704,
				Amount24Hour: 4852.3363261102, HoldVolume: 14696542, Low24Hour: 1482.26, High24Hour: 1580.76, PriceChangeRate: -0.0316,
				PriceChange: -48.43, IndexPrice: 1484.4, FairPrice: 1483.5, FundingRate: 0.000001, MaxBidPrice: 1632.84,
				MinAskPrice: 1335.96, Timestamp: types.Time(time.UnixMilli(1797859122334)),
			},
			contract: &FuturesContractResponse{Symbol: "ETH_USD", BaseCoin: currency.ETH, QuoteCoin: currency.USD, SettleCoin: currency.ETH, ContractSize: 10},
			pair:     currency.NewPairWithDelimiter("ETH", "USD", currency.UnderscoreDelimiter),
			exp: &ticker.Price{
				Last: 1483.36, High: 1580.76, Low: 1482.26, Bid: 1483.35, Ask: 1483.37, BaseVolume: 4852.3363261102, QuoteVolume: 7367040,
				OpenInterest: 146965420, MarkPrice: 1483.5, IndexPrice: 1484.4, Pair: currency.NewPairWithDelimiter("ETH", "USD", currency.UnderscoreDelimiter),
				ExchangeName: ex.Name, AssetType: asset.Futures, LastUpdated: time.UnixMilli(1797859122334),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result := ex.futuresTickerPrice(tc.ticker, tc.contract, tc.pair)
			assert.Equal(t, tc.exp, result, "the ticker should be mapped with its volumes and open interest restated in currency")
		})
	}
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
		{&FuturesContractResponse{BaseCoin: currency.ETH, QuoteCoin: currency.USD, SettleCoin: currency.ETH, ContractSize: 10}, 50},
	} {
		t.Run(tc.contract.SettleCoin.String()+" margined", func(t *testing.T) {
			t.Parallel()
			assert.InDeltaf(t, tc.exp, futuresQuoteCost(tc.contract, 5, 100000), 1e-9, "five %s margined contracts at 100000 should cost %v %s", tc.contract.SettleCoin, tc.exp, tc.contract.QuoteCoin)
		})
	}
}

func TestFuturesEntryFor(t *testing.T) {
	t.Parallel()
	own := &FuturesTickerResponse{Symbol: "BTC_USDT"}
	ownAgain := &FuturesTickerResponse{Symbol: "BTC_USDT"}
	other := &FuturesTickerResponse{Symbol: "ETH_USDT"}
	unnamed := &FuturesTickerResponse{}
	for _, tc := range []struct {
		name    string
		entries []*FuturesTickerResponse
		exp     *FuturesTickerResponse
	}{
		{name: "no entries"},
		{name: "an empty list", entries: []*FuturesTickerResponse{}},
		{name: "a null entry", entries: []*FuturesTickerResponse{nil}},
		{name: "the contract's entry", entries: []*FuturesTickerResponse{own}, exp: own},
		{name: "a null entry before the contract's", entries: []*FuturesTickerResponse{nil, own}, exp: own},
		{name: "a null entry after the contract's", entries: []*FuturesTickerResponse{own, nil}, exp: own},
		{name: "the contract's entry between null entries", entries: []*FuturesTickerResponse{nil, own, nil}, exp: own},
		{name: "another contract's entry", entries: []*FuturesTickerResponse{other}},
		{name: "an entry naming the contract in lower case", entries: []*FuturesTickerResponse{{Symbol: "btc_usdt"}}},
		{name: "an entry naming no contract", entries: []*FuturesTickerResponse{unnamed}},
		{name: "the contract's entry before another's", entries: []*FuturesTickerResponse{own, other}},
		{name: "another contract's entry before the contract's", entries: []*FuturesTickerResponse{other, own}},
		{name: "a null entry and another contract's", entries: []*FuturesTickerResponse{nil, other}},
		{name: "the contract's entry twice", entries: []*FuturesTickerResponse{own, ownAgain}},
		{name: "the contract's entry twice beside a null entry", entries: []*FuturesTickerResponse{own, nil, ownAgain}},
		{name: "the contract's entry twice before a null entry", entries: []*FuturesTickerResponse{own, ownAgain, nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result := futuresEntryFor(tc.entries, "BTC_USDT", func(t *FuturesTickerResponse) string { return t.Symbol })
			assert.Same(t, tc.exp, result, "the contract's entry should be returned only when it is the reply's one entry besides null ones")
		})
	}
}

func TestReadFuturesContractsFor(t *testing.T) {
	t.Parallel()
	linear := &FuturesTickerResponse{Symbol: "BTC_USDT"}
	inverse := &FuturesTickerResponse{Symbol: "BTC_USD"}
	// MEXC lists a TON_USDT ticker which its catalogue leaves out
	unlisted := &FuturesTickerResponse{Symbol: "TON_USDT"}
	// Sizes read before differ from the venue's, so a contract taken from what was read before can be told from one read
	// again
	readBefore := map[string]float64{"BTC_USDT": 1, "BTC_USD": 2}
	known := func(symbol string) *FuturesContractResponse {
		return &FuturesContractResponse{Symbol: symbol, ContractSize: readBefore[symbol]}
	}
	read := map[string]*FuturesContractResponse{"BTC_USDT": wrapperLinearContract(), "BTC_USD": wrapperInverseContract()}
	inverseOnly := `[{"symbol":"BTC_USD","baseCoin":"BTC","quoteCoin":"USD","settleCoin":"BTC","contractSize":100,"state":0,"apiAllowed":true}]`
	inverseOnlyContract := &FuturesContractResponse{Symbol: "BTC_USD", BaseCoin: currency.BTC, QuoteCoin: currency.USD, SettleCoin: currency.BTC, ContractSize: 100, APIAllowed: true}
	const tooFrequent = `{"success":false,"code":510,"message":"Requests are too frequent, please try again later"}`
	for _, tc := range []struct {
		name        string
		known       []string
		askedBefore []*FuturesTickerResponse
		tickers     []*FuturesTickerResponse
		// catalogue is the venue's catalogue when it differs from futuresContractsReply
		catalogue string
		// refusal is the venue's reply to a catalogue read it refuses, with its status, given once another caller's read
		// has stored readMeanwhile
		refusal       string
		status        int
		readMeanwhile []string
		err           error
		// message is the part of the refusal the error should keep
		message string
		reads   int32
		exp     map[string]*FuturesContractResponse
	}{
		{name: "every contract read before", known: []string{"BTC_USDT", "BTC_USD"}, tickers: []*FuturesTickerResponse{linear, inverse}, exp: map[string]*FuturesContractResponse{"BTC_USDT": known("BTC_USDT"), "BTC_USD": known("BTC_USD")}},
		{name: "no contract read before", tickers: []*FuturesTickerResponse{linear, inverse}, reads: 1, exp: read},
		{name: "one contract read before", known: []string{"BTC_USDT"}, tickers: []*FuturesTickerResponse{linear, inverse}, reads: 1, exp: read},
		{name: "a contract read with another asked for before", askedBefore: []*FuturesTickerResponse{linear}, tickers: []*FuturesTickerResponse{inverse}, reads: 1, exp: read},
		{name: "a contract read before which the catalogue now leaves out", known: []string{"BTC_USDT"}, tickers: []*FuturesTickerResponse{linear, inverse}, catalogue: inverseOnly, reads: 1, exp: map[string]*FuturesContractResponse{"BTC_USDT": known("BTC_USDT"), "BTC_USD": inverseOnlyContract}},
		{name: "a contract the catalogue leaves out", known: []string{"BTC_USDT", "BTC_USD"}, tickers: []*FuturesTickerResponse{linear, unlisted}, reads: 1, exp: read},
		{name: "a null ticker beside a contract read before", known: []string{"BTC_USDT"}, tickers: []*FuturesTickerResponse{nil, linear}, exp: map[string]*FuturesContractResponse{"BTC_USDT": known("BTC_USDT")}},
		{name: "a null ticker after a contract read before", known: []string{"BTC_USDT"}, tickers: []*FuturesTickerResponse{linear, nil}, exp: map[string]*FuturesContractResponse{"BTC_USDT": known("BTC_USDT")}},
		{name: "no tickers"},
		{name: "the catalogue read refused", known: []string{"BTC_USDT"}, tickers: []*FuturesTickerResponse{linear, inverse}, refusal: "refused", status: http.StatusTeapot, err: request.ErrBadStatus, message: "418", reads: 1, exp: map[string]*FuturesContractResponse{"BTC_USDT": known("BTC_USDT")}},
		{name: "the catalogue read refused in the venue's reply", known: []string{"BTC_USDT"}, tickers: []*FuturesTickerResponse{linear, inverse}, refusal: tooFrequent, status: http.StatusOK, err: errFuturesRequestFailed, message: "Requests are too frequent, please try again later", reads: 1, exp: map[string]*FuturesContractResponse{"BTC_USDT": known("BTC_USDT")}},
		{name: "the catalogue read refused, every contract read by another caller meanwhile", tickers: []*FuturesTickerResponse{linear, inverse}, refusal: tooFrequent, status: http.StatusOK, readMeanwhile: []string{"BTC_USDT", "BTC_USD"}, reads: 1, exp: map[string]*FuturesContractResponse{"BTC_USDT": known("BTC_USDT"), "BTC_USD": known("BTC_USD")}},
		{name: "the catalogue read refused, the first contract read by another caller meanwhile", tickers: []*FuturesTickerResponse{linear, inverse}, refusal: tooFrequent, status: http.StatusOK, readMeanwhile: []string{"BTC_USDT"}, err: errFuturesRequestFailed, message: "Requests are too frequent, please try again later", reads: 1, exp: map[string]*FuturesContractResponse{"BTC_USDT": known("BTC_USDT")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			route := futuresContractsRoute
			if tc.catalogue != "" {
				route.data = tc.catalogue
			}
			venue := futuresHandler(t, route)
			var ex *Exchange
			store := func(symbols []string) {
				for _, symbol := range symbols {
					ex.storeFuturesContracts([]*FuturesContractResponse{known(symbol)})
				}
			}
			if tc.refusal != "" {
				venue = func(w http.ResponseWriter, r *http.Request) {
					assert.Empty(t, r.URL.RawQuery, "the catalogue should be read whole")
					store(tc.readMeanwhile)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.refusal))
				}
			}
			handler, reads := countCatalogueReads(t, venue)
			ex = newPrivateTestExchange(t, handler)
			store(tc.known)
			if tc.askedBefore != nil {
				require.NoError(t, ex.readFuturesContractsFor(t.Context(), tc.askedBefore), "readFuturesContractsFor must not error for the contracts asked for before")
				assert.Equal(t, int32(1), reads.Load(), "the catalogue should be read for the contracts asked for before")
			}
			err := ex.readFuturesContractsFor(t.Context(), tc.tickers)
			assert.Equal(t, tc.reads, reads.Load(), "the catalogue should be read only when a contract is not yet known")
			assert.Equal(t, tc.exp, ex.futuresContracts, "the details held should be those the catalogue gives, and those held before of a contract it leaves out")
			assert.ErrorIs(t, err, tc.err, "readFuturesContractsFor should return the error expected")
			if tc.err != nil {
				assert.ErrorContains(t, err, tc.message, "the venue's refusal should be kept in the error")
			}
		})
	}
	t.Run("the call cancelled while the catalogue is read", func(t *testing.T) {
		t.Parallel()
		ctx, venue := cancelDuringCatalogueRead(t, "", futuresHandler(t))
		ex := newPrivateTestExchange(t, venue)
		err := ex.readFuturesContractsFor(ctx, []*FuturesTickerResponse{linear, inverse})
		assert.ErrorIs(t, err, context.Canceled, "readFuturesContractsFor should return the cancellation")
		assert.Empty(t, ex.futuresContracts, "no details should be held once cancelled")
	})
	t.Run("contracts read from the venue", func(t *testing.T) {
		t.Parallel()
		ex := newIsolatedTestExchange(t)
		require.NoError(t, ex.readFuturesContractsFor(t.Context(), []*FuturesTickerResponse{linear, inverse}), "readFuturesContractsFor must not error")
		if mockTests {
			assert.Equal(t, futuresBTCUSDTContract(), ex.heldFuturesContract("BTC_USDT"), "the recorded details of the linear contract should be held")
			assert.Equal(t, futuresBTCUSDContract(), ex.heldFuturesContract("BTC_USD"), "the recorded details of the inverse contract should be held")
			return
		}
		for symbol, coins := range map[string]struct{ quote, settle currency.Code }{"BTC_USDT": {currency.USDT, currency.USDT}, "BTC_USD": {currency.USD, currency.BTC}} {
			c := ex.heldFuturesContract(symbol)
			require.NotNilf(t, c, "the details of %s must be held", symbol)
			assert.Equalf(t, symbol, c.Symbol, "the details of %s should name it", symbol)
			assert.Equalf(t, currency.BTC, c.BaseCoin, "%s should have BTC as its base", symbol)
			assert.Equalf(t, coins.quote, c.QuoteCoin, "%s should have %s as its quote", symbol, coins.quote)
			assert.Equalf(t, coins.settle, c.SettleCoin, "%s should settle in %s", symbol, coins.settle)
			assert.Positivef(t, c.ContractSize, "the size of %s should be positive", symbol)
			assert.Positivef(t, c.MinLeverage, "%s should allow a leverage of at least 1", symbol)
			assert.GreaterOrEqualf(t, c.MaxLeverage, c.MinLeverage, "the maximum leverage of %s should not be below its minimum", symbol)
			assert.Truef(t, c.APIAllowed, "%s should be open to API trading", symbol)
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
		o.Price, o.PriceExact, o.Volume, o.DealVolume, o.DealAveragePrice, o.DealAveragePriceExact, o.State = 51000, 51000, 10, 4, 50000, 50000, FuturesOrderStateUnfilled
		o.FeeCurrency = currency.BTC
		detail, err := ex.futuresOrderDetail(t.Context(), o)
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
		_, err := unformatted.futuresOrderDetail(t.Context(), o)
		require.ErrorIs(t, err, currency.ErrPairFormatIsNil, "futuresOrderDetail must return why a symbol's pair can't be formatted")

		ex := newFuturesWebsocketTestExchange(t)
		o.Symbol = "UNLISTED"
		_, err = ex.futuresOrderDetail(t.Context(), o)
		require.ErrorContains(t, err, "delimiter not found", "futuresOrderDetail must return why a symbol which names no pair has none")
	})

	for name, unknown := range map[string]futuresRoute{
		"a contract the venue does not know":   futuresUnknownContractRoute("ETH_USDT"),
		"a contract the venue answers without": {method: http.MethodGet, path: "contract/detail/country", query: "symbol=ETH_USDT", data: "[]"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, futuresContractsRoute, unknown), liveUnavailable)
			o := futuresFilledOrder()
			o.Symbol = "ETH_USDT"
			detail, err := ex.futuresOrderDetail(t.Context(), o)
			require.NoError(t, err, "futuresOrderDetail must not error without the contract's details")
			exp := futuresFilledOrderDetail(ex.Name)
			exp.Pair = currency.NewPairWithDelimiter("ETH", "USDT", currency.UnderscoreDelimiter)
			exp.Cost, exp.CostAsset = 0, currency.EMPTYCODE
			assert.Equal(t, exp, &detail, "the order should be reported without its cost")
		})
	}

	t.Run("orders on a delisted contract", func(t *testing.T) {
		t.Parallel()
		handler, requests := countRequests(futuresHandler(t, futuresContractsRoute, futuresDelistedETHRoute))
		ex := testExchangeFor(t, handler, liveUnavailable)
		for range 2 {
			o := futuresFilledOrder()
			o.Symbol, o.DealAveragePrice, o.DealAveragePriceExact = "ETH_USDT", 4000, 4000
			detail, err := ex.futuresOrderDetail(t.Context(), o)
			require.NoError(t, err, "futuresOrderDetail must not error")
			assert.Equal(t, 200.0, detail.Cost, "five contracts of 0.01 ETH filled at 4000 USDT should cost 200 USDT")
			assert.Equal(t, currency.USDT, detail.CostAsset, "the cost should be in the contract's quote currency")
		}
		assert.EqualValues(t, 2, requests.Load(), "the list and the contract should each be read once for both orders")
	})

	t.Run("orders of other kinds", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		// XEC_USDT's size as the venue lists it: each contract is 10000 XEC
		ex.storeFuturesContracts([]*FuturesContractResponse{{Symbol: "XEC_USDT", BaseCoin: currency.XEC, QuoteCoin: currency.USDT, SettleCoin: currency.USDT, ContractSize: 10000}})
		for _, tc := range []struct {
			name   string
			change func(*FuturesOrderResponse)
			exp    func(*order.Detail)
		}{
			{
				name: "a post-only limit order, filled as a maker without a fee",
				change: func(o *FuturesOrderResponse) {
					o.OrderType, o.TakerFee, o.TotalFee, o.ZeroTradeTotalFeeBinance = FuturesOrderTypePostOnly, 0, 0, 0
				},
				exp: func(d *order.Detail) { d.Type, d.TimeInForce, d.Fee = order.Limit, order.PostOnly, 0 },
			},
			{
				// Five contracts of 10000 XEC filled at 0.000004352 USDT cost 0.2176 USDT
				name: "a linear contract sized above one, filled at a price below one",
				change: func(o *FuturesOrderResponse) {
					o.Symbol, o.Price, o.PriceExact, o.DealAveragePrice, o.DealAveragePriceExact = "XEC_USDT", 0.000004352, 0.000004352, 0.000004352, 0.000004352
					o.TakerFee, o.TotalFee, o.ZeroTradeTotalFeeBinance = 0.00004352, 0.00004352, 0.00004352
				},
				exp: func(d *order.Detail) {
					d.Pair = currency.NewPairWithDelimiter("XEC", "USDT", currency.UnderscoreDelimiter)
					d.Price, d.AverageExecutedPrice, d.Cost, d.Fee = 0.000004352, 0.000004352, 0.2176, 0.00004352
				},
			},
			{
				name: "a limit order the venue places to reduce a position it liquidates",
				change: func(o *FuturesOrderResponse) {
					o.OrderType, o.Category = FuturesOrderTypeLimit, FuturesOrderCategoryLiquidationReduction
				},
				exp: func(d *order.Detail) { d.Type = order.Liquidation },
			},
			{
				// With no contracts filled there is no cost to report, so no currency for one either
				name:   "an order with nothing filled",
				change: func(o *FuturesOrderResponse) { o.DealVolume = 0 },
				exp: func(d *order.Detail) {
					d.ExecutedAmount, d.RemainingAmount, d.Cost, d.CostAsset = 0, 5, 0, currency.EMPTYCODE
				},
			},
			{
				name:   "a fill without its average price",
				change: func(o *FuturesOrderResponse) { o.DealAveragePrice, o.DealAveragePriceExact = 0, 0 },
				exp:    func(d *order.Detail) { d.AverageExecutedPrice, d.Cost, d.CostAsset = 0, 0, currency.EMPTYCODE },
			},
			{
				name:   "an opening order in one-way mode",
				change: func(o *FuturesOrderResponse) { o.PositionMode = FuturesPositionModeOneWay },
				exp:    func(*order.Detail) {},
			},
			{
				name: "a reduce-only sell in one-way mode",
				change: func(o *FuturesOrderResponse) {
					o.PositionMode, o.Side, o.ReduceOnly = FuturesPositionModeOneWay, FuturesSideOpenShort, true
				},
				exp: func(d *order.Detail) { d.Side, d.ReduceOnly = order.Sell, true },
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				o := futuresFilledOrder()
				tc.change(o)
				detail, err := ex.futuresOrderDetail(t.Context(), o)
				require.NoError(t, err, "futuresOrderDetail must not error")
				exp := futuresFilledOrderDetail(ex.Name)
				tc.exp(exp)
				assert.Equal(t, exp, &detail, "the order's detail should follow its own fields and its contract's")
			})
		}
	})
}

func TestCompleteFuturesOrderCosts(t *testing.T) {
	t.Parallel()
	contracts := futuresRecordedContracts()
	contracts[1].State = FuturesContractStateOffline
	ex := new(Exchange)
	ex.storeFuturesContracts(contracts)
	partlyFilled := func(pair currency.Pair) order.Detail {
		return order.Detail{Pair: pair, Type: order.Limit, Status: order.PartiallyFilled, Price: 100100, Amount: 9, ExecutedAmount: 5, RemainingAmount: 4, AverageExecutedPrice: 100000}
	}
	for _, tc := range []struct {
		name  string
		order order.Detail
		cost  float64
		asset currency.Code
	}{
		{name: "a linear contract that is offline", order: partlyFilled(currency.NewPairWithDelimiter("ETH", "USDT", currency.UnderscoreDelimiter)), cost: 5000, asset: currency.USDT},
		{name: "an inverse contract", order: partlyFilled(futuresInversePair), cost: 500, asset: currency.USD},
		{name: "a pair in another format", order: partlyFilled(currency.NewPairWithDelimiter("btc", "usdt", currency.DashDelimiter)), cost: 50, asset: currency.USDT},
		{name: "a sell cancelled after a part filled", order: order.Detail{Pair: futuresTradablePair, Side: order.Sell, Status: order.PartiallyCancelled, Price: 100100, Amount: 9, ExecutedAmount: 5, RemainingAmount: 4, AverageExecutedPrice: 100000}, cost: 50, asset: currency.USDT},
		{name: "one contract at a price below one", order: order.Detail{Pair: futuresTradablePair, Status: order.Filled, Amount: 1, ExecutedAmount: 1, AverageExecutedPrice: 0.5}, cost: 0.00005, asset: currency.USDT},
		{name: "a contract whose details aren't held", order: partlyFilled(currency.NewPairWithDelimiter("ETH", "USDC", currency.UnderscoreDelimiter))},
		{name: "nothing filled", order: order.Detail{Pair: futuresTradablePair, Price: 100100, Amount: 9, RemainingAmount: 9, AverageExecutedPrice: 100000}},
		{name: "no average price", order: order.Detail{Pair: futuresTradablePair, Price: 100100, Amount: 9, ExecutedAmount: 5, RemainingAmount: 4}},
		{name: "a known cost", order: order.Detail{Pair: futuresTradablePair, ExecutedAmount: 5, AverageExecutedPrice: 100000, Cost: 49, CostAsset: currency.USDT}, cost: 49, asset: currency.USDT},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exp, next := tc.order, partlyFilled(futuresTradablePair)
			exp.Cost, exp.CostAsset = tc.cost, tc.asset
			expNext := next
			expNext.Cost, expNext.CostAsset = 50, currency.USDT
			orders := []order.Detail{tc.order, next}
			ex.completeFuturesOrderCosts(orders)
			assert.Equal(t, []order.Detail{exp, expNext}, orders, "only an order with fills and no cost, whose contract's details are held, should get one")
		})
	}
}

func TestFuturesSymbolPair(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	// The config format differs from the venue's, so a pair built from a symbol shows the format it is put in, and the
	// inverse contract's pair is stored in neither format nor the config format's case, so the available pair can be
	// told from one built from its symbol
	btcUSDT := currency.NewPairWithDelimiter("BTC", "USDT", currency.DashDelimiter)
	btcUSD := currency.NewBTCUSD().Lower()
	require.NoError(t, ex.CurrencyPairs.Store(asset.Futures, &currency.PairStore{
		AssetEnabled:  true,
		Available:     currency.Pairs{btcUSDT, btcUSD},
		RequestFormat: &currency.PairFormat{Uppercase: true, Delimiter: currency.UnderscoreDelimiter},
		ConfigFormat:  &currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter},
	}), "Store must not error")
	ethUSDT := currency.NewPairWithDelimiter("ETH", "USDT", currency.DashDelimiter)
	for _, tc := range []struct {
		name   string
		symbol string
		exp    currency.Pair
		err    string
	}{
		{name: "an available symbol", symbol: "BTC_USDT", exp: btcUSDT},
		{name: "an available symbol whose pair is stored in another format", symbol: "BTC_USD", exp: btcUSD},
		{name: "a symbol not available", symbol: "ETH_USDT", exp: ethUSDT},
		{name: "a symbol not available in lower case", symbol: "eth_usdt", exp: ethUSDT},
		{name: "a symbol not available without an underscore", symbol: "ETHUSDT", err: "delimiter not found"},
		{name: "a symbol not available with another delimiter", symbol: "ETH-USDT", err: "delimiter not found"},
		{name: "no symbol", err: "empty pair string"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pair, err := ex.futuresSymbolPair(tc.symbol)
			if tc.err != "" {
				assert.ErrorContains(t, err, tc.err, "futuresSymbolPair should return why the symbol names no pair")
				assert.Equal(t, currency.EMPTYPAIR, pair, "no pair should be returned with the error")
				return
			}
			require.NoError(t, err, "futuresSymbolPair must not error")
			assert.Equal(t, tc.exp, pair, "futuresSymbolPair should return the symbol's available pair, or the pair it names in the config format")
		})
	}

	t.Run("a lower case config format with a slash", func(t *testing.T) {
		t.Parallel()
		lower := new(Exchange)
		require.NoError(t, testexch.Setup(lower), "Setup must not error")
		btcUSDTLower := currency.NewPairWithDelimiter("btc", "usdt", currency.DashDelimiter)
		require.NoError(t, lower.CurrencyPairs.Store(asset.Futures, &currency.PairStore{
			AssetEnabled:  true,
			Available:     currency.Pairs{btcUSDTLower},
			RequestFormat: &currency.PairFormat{Uppercase: true, Delimiter: currency.UnderscoreDelimiter},
			ConfigFormat:  &currency.PairFormat{Delimiter: currency.ForwardSlashDelimiter},
		}), "Store must not error")
		for _, tc := range []struct {
			name, symbol string
			exp          currency.Pair
		}{
			{name: "an available symbol", symbol: "BTC_USDT", exp: btcUSDTLower},
			{name: "a symbol not available", symbol: "ETH_USDT", exp: currency.NewPairWithDelimiter("eth", "usdt", currency.ForwardSlashDelimiter)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				pair, err := lower.futuresSymbolPair(tc.symbol)
				require.NoError(t, err, "futuresSymbolPair must not error")
				assert.Equal(t, tc.exp, pair, "futuresSymbolPair should return the symbol's available pair, or the pair it names in the config format")
			})
		}
	})

	t.Run("a symbol not available in config formats near the venue's", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			format currency.PairFormat
			exp    currency.Pair
		}{
			{name: "lower case with an underscore", format: currency.PairFormat{Delimiter: currency.UnderscoreDelimiter}, exp: currency.NewPairWithDelimiter("eth", "usdt", currency.UnderscoreDelimiter)},
			{name: "upper case without a delimiter", format: currency.PairFormat{Uppercase: true}, exp: currency.NewPair(currency.ETH, currency.USDT)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				formatted := new(Exchange)
				require.NoError(t, testexch.Setup(formatted), "Setup must not error")
				require.NoError(t, formatted.CurrencyPairs.Store(asset.Futures, &currency.PairStore{
					AssetEnabled:  true,
					Available:     currency.Pairs{btcUSDT.Format(tc.format)},
					RequestFormat: &currency.PairFormat{Uppercase: true, Delimiter: currency.UnderscoreDelimiter},
					ConfigFormat:  &tc.format,
				}), "Store must not error")
				pair, err := formatted.futuresSymbolPair("ETH_USDT")
				require.NoError(t, err, "futuresSymbolPair must not error")
				assert.Equal(t, tc.exp, pair, "futuresSymbolPair should return the pair the symbol names in the config format")
			})
		}
	})

	t.Run("an exchange without a futures pair format", func(t *testing.T) {
		t.Parallel()
		unformatted := new(Exchange)
		unformatted.CurrencyPairs.UseGlobalFormat = true
		pair, err := unformatted.futuresSymbolPair("ETH_USDT")
		assert.ErrorIs(t, err, currency.ErrPairFormatIsNil, "futuresSymbolPair should return why the pair can't be formatted")
		assert.Equal(t, currency.EMPTYPAIR, pair, "no pair should be returned with the error")
	})
}

func TestAppendFuturesOrders(t *testing.T) {
	t.Parallel()
	ex := newFuturesWebsocketTestExchange(t)
	withID := func(id FuturesID) *FuturesOrderResponse {
		o := futuresFilledOrder()
		o.OrderID = id
		return o
	}
	detailWithID := func(id string) order.Detail {
		d := futuresFilledOrderDetail(ex.Name)
		d.OrderID = id
		return *d
	}
	// relisted lists order 1 again at another price, so the copy kept shows
	relisted := withID("1")
	relisted.Price = 109000
	unlisted := withID("9")
	unlisted.Symbol = "UNLISTED"
	held := detailWithID("held")
	unfilledLimitDetail := func(id string, status order.Status) order.Detail {
		d := detailWithID(id)
		d.Type, d.TimeInForce, d.Status = order.Limit, order.GoodTillCancel, status
		d.AverageExecutedPrice, d.ExecutedAmount, d.RemainingAmount = 0, 0, 5
		d.Cost, d.CostAsset, d.Fee = 0, currency.EMPTYCODE, 0
		return d
	}
	// unfilled was placed a minute before the other orders and is listed after them, as the venue lists the newest first
	unfilled := withID("1")
	unfilled.OrderType, unfilled.State = FuturesOrderTypeLimit, FuturesOrderStateUnfilled
	unfilled.DealAveragePrice, unfilled.DealAveragePriceExact, unfilled.DealVolume = 0, 0, 0
	unfilled.TakerFee, unfilled.TotalFee, unfilled.ZeroTradeTotalFeeBinance = 0, 0, 0
	unfilled.CreateTime, unfilled.UpdateTime = types.Time(time.UnixMilli(1761887074000)), types.Time(time.UnixMilli(1761887074000))
	unfilledDetail := unfilledLimitDetail("1", order.New)
	unfilledDetail.Date, unfilledDetail.LastUpdated = time.UnixMilli(1761887074000), time.UnixMilli(1761887074000)
	cancelled := withID("4")
	cancelled.OrderType, cancelled.State = FuturesOrderTypeLimit, FuturesOrderStateCancelled
	cancelled.DealAveragePrice, cancelled.DealAveragePriceExact, cancelled.DealVolume = 0, 0, 0
	cancelled.TakerFee, cancelled.TotalFee, cancelled.ZeroTradeTotalFeeBinance = 0, 0, 0
	cancelledDetail := unfilledLimitDetail("4", order.Cancelled)
	invalid := withID("5")
	invalid.OrderType, invalid.State = FuturesOrderTypeLimit, FuturesOrderStateInvalid
	invalid.DealAveragePrice, invalid.DealAveragePriceExact, invalid.DealVolume = 0, 0, 0
	invalid.TakerFee, invalid.TotalFee, invalid.ZeroTradeTotalFeeBinance = 0, 0, 0
	invalidDetail := unfilledLimitDetail("5", order.Rejected)
	partial := withID("6")
	partial.OrderType, partial.State, partial.DealVolume = FuturesOrderTypeLimit, FuturesOrderStateUnfilled, 2
	partial.TakerFee, partial.TotalFee, partial.ZeroTradeTotalFeeBinance = 0.01316, 0.01316, 0.01316
	// Two of five contracts of 0.0001 BTC filled at 109777.5 cost 21.9555 USDT
	partialDetail := detailWithID("6")
	partialDetail.Type, partialDetail.TimeInForce, partialDetail.Status = order.Limit, order.GoodTillCancel, order.PartiallyFilled
	partialDetail.ExecutedAmount, partialDetail.RemainingAmount, partialDetail.Cost, partialDetail.Fee = 2, 3, 21.9555, 0.01316
	for _, tc := range []struct {
		name    string
		seen    []FuturesID
		orders  []*FuturesOrderResponse
		exp     []order.Detail
		expSeen []FuturesID
		err     string
	}{
		{name: "no orders", seen: []FuturesID{"1"}, expSeen: []FuturesID{"1"}},
		{name: "null orders", seen: []FuturesID{"1"}, orders: []*FuturesOrderResponse{nil, nil}, expSeen: []FuturesID{"1"}},
		{name: "one new order", seen: []FuturesID{"9"}, orders: []*FuturesOrderResponse{withID("1")}, exp: []order.Detail{detailWithID("1")}, expSeen: []FuturesID{"9", "1"}},
		{
			name: "new orders listed newest first, one unfilled", seen: []FuturesID{"9"}, orders: []*FuturesOrderResponse{withID("2"), unfilled},
			exp: []order.Detail{detailWithID("2"), unfilledDetail}, expSeen: []FuturesID{"9", "2", "1"},
		},
		{
			name: "new orders listed oldest first", orders: []*FuturesOrderResponse{unfilled, withID("2")},
			exp: []order.Detail{unfilledDetail, detailWithID("2")}, expSeen: []FuturesID{"1", "2"},
		},
		{
			name: "a cancelled order", orders: []*FuturesOrderResponse{withID("2"), cancelled},
			exp: []order.Detail{detailWithID("2"), cancelledDetail}, expSeen: []FuturesID{"2", "4"},
		},
		{name: "an invalid order", orders: []*FuturesOrderResponse{invalid}, exp: []order.Detail{invalidDetail}, expSeen: []FuturesID{"5"}},
		{name: "a partly filled order", orders: []*FuturesOrderResponse{partial}, exp: []order.Detail{partialDetail}, expSeen: []FuturesID{"6"}},
		{
			name: "orders whose IDs a float64 can't tell apart", orders: []*FuturesOrderResponse{withID("739106551624717312"), withID("739106551624717313")},
			exp: []order.Detail{detailWithID("739106551624717312"), detailWithID("739106551624717313")}, expSeen: []FuturesID{"739106551624717312", "739106551624717313"},
		},
		{name: "orders seen before", seen: []FuturesID{"1", "2"}, orders: []*FuturesOrderResponse{withID("1"), withID("2")}, expSeen: []FuturesID{"1", "2"}},
		{
			name: "an order seen before between new ones", seen: []FuturesID{"2"}, orders: []*FuturesOrderResponse{withID("1"), withID("2"), withID("3")},
			exp: []order.Detail{detailWithID("1"), detailWithID("3")}, expSeen: []FuturesID{"1", "2", "3"},
		},
		{
			name: "an order listed twice", orders: []*FuturesOrderResponse{withID("1"), relisted},
			exp: []order.Detail{detailWithID("1")}, expSeen: []FuturesID{"1"},
		},
		{
			name: "null orders between new ones", orders: []*FuturesOrderResponse{nil, withID("1"), nil, withID("2"), nil},
			exp: []order.Detail{detailWithID("1"), detailWithID("2")}, expSeen: []FuturesID{"1", "2"},
		},
		{name: "an order whose detail can't be built", orders: []*FuturesOrderResponse{unlisted, withID("1")}, err: "delimiter not found"},
		{
			name: "an order whose detail can't be built after a new one", seen: []FuturesID{"2"}, orders: []*FuturesOrderResponse{withID("2"), withID("1"), unlisted, withID("3")},
			exp: []order.Detail{detailWithID("1")}, err: "delimiter not found",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			seen := make(common.Seen[FuturesID])
			for _, id := range tc.seen {
				seen[id] = true
			}
			details := []order.Detail{held}
			err := ex.appendFuturesOrders(t.Context(), &details, seen, tc.orders)
			assert.Equal(t, append([]order.Detail{held}, tc.exp...), details, "the details of the orders not seen before should follow those held, in the order listed")
			if tc.err != "" {
				assert.ErrorContains(t, err, tc.err, "appendFuturesOrders should return why an order's detail can't be built")
				return
			}
			require.NoError(t, err, "appendFuturesOrders must not error")
			expSeen := make(common.Seen[FuturesID])
			for _, id := range tc.expSeen {
				expSeen[id] = true
			}
			assert.Equal(t, expSeen, seen, "every order met should be recorded as seen")
		})
	}
}

func TestFuturesPagesKeepRepeating(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		read, kept int
		exp        bool
	}{
		{name: "nothing read"},
		{name: "nothing repeated", read: 1000, kept: 1000},
		{name: "nothing kept", read: 100, exp: true},
		{name: "five rows an order", read: 500, kept: 100},
		{name: "more than five rows an order", read: 501, kept: 100, exp: true},
		{name: "five rows an order with many kept", read: 5000, kept: 1000},
		{name: "more than five rows an order with many kept", read: 5001, kept: 1000, exp: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, futuresPagesKeepRepeating(tc.read, tc.kept), "futuresPagesKeepRepeating should compare the rows read with the orders kept")
		})
	}
}

func TestFuturesCurrentLeverage(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		contracts, err := ex.GetFuturesContracts(t.Context(), futuresTradablePair)
		require.NoError(t, err, "GetFuturesContracts must not error")
		require.Len(t, contracts, 1, "the contract's details must be returned")
		// An order opening an isolated position without a leverage takes the account's for its side
		for _, side := range []uint8{FuturesSideOpenLong, FuturesSideOpenShort} {
			leverage, err := ex.futuresCurrentLeverage(t.Context(), futuresTradablePair, side, FuturesOpenTypeIsolated)
			require.NoErrorf(t, err, "futuresCurrentLeverage must not error for side %d", side)
			assert.GreaterOrEqualf(t, leverage, contracts[0].MinLeverage, "side %d's leverage should not be below the contract's minimum", side)
			assert.LessOrEqualf(t, leverage, contracts[0].MaxLeverage, "side %d's leverage should not be above the contract's maximum", side)
		}
	})

	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"success":false,"code":401,"message":"Not logged in"}`))
		}, liveUnavailable)
		leverage, err := ex.futuresCurrentLeverage(t.Context(), futuresTradablePair, FuturesSideOpenLong, FuturesOpenTypeIsolated)
		assert.ErrorIs(t, err, errFuturesRequestFailed, "futuresCurrentLeverage should return a refused leverage request")
		assert.Zero(t, leverage, "no leverage should be returned with the refusal")
	})

	for name, data := range map[string]string{
		"leverage of 1": `[{"positionType":1,"openType":1,"leverage":1}]`,
		"leverage of 1 listed after a null entry": `[null,{"positionType":1,"openType":1,"leverage":1}]`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{method: http.MethodGet, path: "private/position/leverage", query: "symbol=BTC_USDT", data: data}), liveUnavailable)
			leverage, err := ex.futuresCurrentLeverage(t.Context(), futuresTradablePair, FuturesSideOpenLong, FuturesOpenTypeIsolated)
			require.NoError(t, err, "futuresCurrentLeverage must take a leverage of 1")
			assert.EqualValues(t, 1, leverage, "the account's leverage should be returned")
		})
	}

	t.Run("sides and open types", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "private/position/leverage",
			query:  "symbol=BTC_USDT",
			data: `[{"positionType":1,"openType":1,"leverage":2},{"positionType":2,"openType":1,"leverage":3},` +
				`{"positionType":1,"openType":2,"leverage":5},{"positionType":2,"openType":2,"leverage":0}]`,
		}), liveUnavailable)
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
				t.Parallel()
				leverage, err := ex.futuresCurrentLeverage(t.Context(), futuresTradablePair, tc.side, tc.openType)
				require.ErrorIsf(t, err, tc.err, "futuresCurrentLeverage must return the expected error for side %d and open type %d", tc.side, tc.openType)
				assert.Equalf(t, tc.exp, leverage, "side %d and open type %d should take the leverage of their positions", tc.side, tc.openType)
			})
		}
	})
}

func TestFuturesClosingPosition(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		for _, closing := range []struct{ side, positionType uint8 }{{FuturesSideCloseShort, FuturesPositionTypeShort}, {FuturesSideCloseLong, FuturesPositionTypeLong}} {
			for _, marginType := range []margin.Type{margin.Unset, margin.Isolated, margin.Multi} {
				t.Run("side "+strconv.Itoa(int(closing.side))+" margin type "+marginType.String(), func(t *testing.T) {
					t.Parallel()
					position, err := ex.futuresClosingPosition(t.Context(), futuresTradablePair, closing.side, marginType)
					// One margin type is expected a side, so the account's positions shouldn't leave it ambiguous
					require.NoError(t, err, "futuresClosingPosition must not error")
					if position == nil {
						return
					}
					assert.Equal(t, "BTC_USDT", position.Symbol, "the position should be the contract's")
					assert.Equal(t, closing.positionType, position.PositionType, "the position should be of the side the order closes")
					assert.NotEqual(t, uint8(FuturesPositionStateClosed), position.State, "the position should be open")
					if marginType != margin.Unset {
						assert.Equal(t, marginType, futuresMarginType(position.OpenType), "the position should be of the margin type named")
					}
				})
			}
		}
	})

	t.Run("positions read refused", func(t *testing.T) {
		t.Parallel()
		assertFuturesRefusalReturned(t, func(ex *Exchange) error {
			position, err := ex.futuresClosingPosition(t.Context(), futuresTradablePair, FuturesSideCloseLong, margin.Unset)
			assert.Nil(t, position, "no position should be returned with the refusal")
			return err
		})
	})

	// Each position has two of its five contracts frozen, so a position partly frozen should still be found
	position := func(id, symbol, positionType, openType, state string) string {
		return strings.NewReplacer(`"positionId":1109973831`, `"positionId":`+id, `"symbol":"BTC_USDT"`, `"symbol":"`+symbol+`"`,
			`"positionType":1`, `"positionType":`+positionType, `"openType":1`, `"openType":`+openType, `"state":1`, `"state":`+state,
			`"holdVol":5,`, `"holdVol":5,"frozenVol":2,`,
		).Replace(futuresOpenPositionReply)
	}
	isolatedLong, crossLong := position("1", "BTC_USDT", "1", "1", "1"), position("2", "BTC_USDT", "1", "2", "1")
	isolatedShort, crossShort := position("3", "BTC_USDT", "2", "1", "1"), position("4", "BTC_USDT", "2", "2", "1")
	otherContract, closed, systemHeld := position("5", "ETH_USDT", "1", "1", "1"), position("6", "BTC_USDT", "1", "1", "3"), position("7", "BTC_USDT", "1", "1", "2")
	allFrozen := strings.Replace(isolatedLong, `"frozenVol":2,`, `"frozenVol":5,`, 1)
	heldApart := strings.Replace(isolatedLong, `"holdAvgPrice":109777.5,`, `"holdAvgPrice":109650.25,`, 1)
	for _, tc := range []struct {
		name       string
		side       uint8
		marginType margin.Type
		positions  []string
		exp        string
		err        error
	}{
		{name: "a close short side", side: FuturesSideCloseShort, positions: []string{isolatedLong, isolatedShort}, exp: isolatedShort},
		{name: "a close long side", side: FuturesSideCloseLong, positions: []string{isolatedShort, isolatedLong}, exp: isolatedLong},
		{name: "an open long side", side: FuturesSideOpenLong, positions: []string{isolatedShort, isolatedLong}, exp: isolatedLong},
		{name: "an open short side", side: FuturesSideOpenShort, positions: []string{isolatedShort, isolatedLong}, exp: isolatedLong},
		{name: "no positions", side: FuturesSideCloseLong},
		{name: "a null position", side: FuturesSideCloseLong, positions: []string{"null", isolatedLong}, exp: isolatedLong},
		{name: "another contract's position", side: FuturesSideCloseLong, positions: []string{otherContract}},
		{name: "a position of the other side", side: FuturesSideCloseLong, positions: []string{isolatedShort}},
		{name: "a closed position", side: FuturesSideCloseLong, positions: []string{closed}},
		{name: "a position the system holds", side: FuturesSideCloseLong, positions: []string{systemHeld}, exp: systemHeld},
		{name: "a position whose contracts are all frozen", side: FuturesSideCloseLong, positions: []string{allFrozen}, exp: allFrozen},
		{name: "a position held at an average other than its open price", side: FuturesSideCloseLong, positions: []string{heldApart}, exp: heldApart},
		{name: "a cross position with no margin type named", side: FuturesSideCloseLong, positions: []string{crossLong}, exp: crossLong},
		{name: "a cross position with isolated named", side: FuturesSideCloseLong, marginType: margin.Isolated, positions: []string{crossLong}},
		{name: "an isolated position with cross named", side: FuturesSideCloseLong, marginType: margin.Multi, positions: []string{isolatedLong}},
		{name: "isolated named beside a cross position", side: FuturesSideCloseLong, marginType: margin.Isolated, positions: []string{crossLong, isolatedLong}, exp: isolatedLong},
		{name: "cross named beside an isolated position", side: FuturesSideCloseShort, marginType: margin.Multi, positions: []string{crossShort, isolatedShort}, exp: crossShort},
		{name: "isolated and cross longs with no margin type named", side: FuturesSideCloseLong, positions: []string{isolatedLong, crossLong}, err: errMarginTypeAmbiguous},
		{name: "isolated and cross shorts with no margin type named", side: FuturesSideCloseShort, positions: []string{crossShort, isolatedShort}, err: errMarginTypeAmbiguous},
		{name: "isolated and cross longs before a short with no margin type named", side: FuturesSideCloseLong, positions: []string{isolatedLong, crossLong, isolatedShort}, err: errMarginTypeAmbiguous},
		{
			name: "the position among every kind passed over", side: FuturesSideCloseLong, marginType: margin.Isolated,
			positions: []string{"null", otherContract, isolatedShort, closed, crossLong, isolatedLong}, exp: isolatedLong,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
				method: http.MethodGet,
				path:   "private/position/open_positions",
				query:  "symbol=BTC_USDT",
				data:   "[" + strings.Join(tc.positions, ",") + "]",
			}), liveUnavailable)
			position, err := ex.futuresClosingPosition(t.Context(), futuresTradablePair, tc.side, tc.marginType)
			require.ErrorIs(t, err, tc.err, "futuresClosingPosition must return the expected error")
			if tc.exp == "" {
				assert.Nil(t, position, "no position should be returned")
				return
			}
			var exp *FuturesPositionResponse
			require.NoError(t, json.Unmarshal([]byte(tc.exp), &exp), "the position expected must decode")
			assert.Equal(t, exp, position, "the expected position should be returned")
		})
	}
}

func TestFuturesContractResponseIsInverse(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		contract *FuturesContractResponse
		exp      bool
	}{
		"settled in its quote currency": {&FuturesContractResponse{BaseCoin: currency.BTC, QuoteCoin: currency.USDT, SettleCoin: currency.USDT}, false},
		"settled in its base currency":  {&FuturesContractResponse{BaseCoin: currency.BTC, QuoteCoin: currency.USD, SettleCoin: currency.BTC}, true},
		"settled in a third currency":   {&FuturesContractResponse{BaseCoin: currency.BTC, QuoteCoin: currency.USD, SettleCoin: currency.USDT}, false},
		"without a settlement currency": {&FuturesContractResponse{BaseCoin: currency.BTC, QuoteCoin: currency.USD}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, tc.contract.IsInverse(), "only a contract settled in its base currency should be inverse")
		})
	}
}

func TestFuturesHistoryWindows(t *testing.T) {
	t.Parallel()
	start := time.UnixMilli(1750000000000)
	end := start.Add(200 * 24 * time.Hour)
	for _, tc := range []struct {
		name   string
		window historyWindow
	}{
		{"a start alone, after now", historyWindow{start: time.Now().Add(24 * time.Hour)}},
		{"a start alone, unset as the Unix epoch", historyWindow{start: time.Unix(0, 0)}},
		{"a start alone before the Unix epoch, for the request to refuse", historyWindow{start: time.Unix(-1, 0)}},
		{"a start alone before the zero time, for the request to refuse", historyWindow{start: time.Time{}.Add(-2 * futuresHistoryWindow)}},
		{"a window without a start", historyWindow{end: end}},
		{"a window ending as it starts, for the request to refuse", historyWindow{start: start, end: start}},
		{"a window ending in the millisecond it starts in", historyWindow{start: start, end: start.Add(time.Microsecond)}},
		{"an unset window", historyWindow{}},
		{"a window ending before it starts, for the request to refuse", historyWindow{start: end, end: start}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, []historyWindow{tc.window}, futuresHistoryWindows(tc.window.start, tc.window.end), "%s should be sent as it is", tc.name)
		})
	}

	t.Run("a start alone, now", func(t *testing.T) {
		t.Parallel()
		// Only a fake clock is sure to read the same time twice
		synctest.Test(t, func(t *testing.T) {
			now := time.Now()
			assert.Equal(t, []historyWindow{{start: now}}, futuresHistoryWindows(now, time.Time{}), "a start alone at now should be sent as it is, as the request refuses an end equal to its start")
		})
	})

	exp := []historyWindow{
		{start: start, end: start.Add(futuresHistoryWindow)},
		{start: start.Add(futuresHistoryWindow), end: start.Add(2 * futuresHistoryWindow)},
		{start: start.Add(2 * futuresHistoryWindow), end: end},
	}
	assert.Equal(t, exp, futuresHistoryWindows(start, end), "a 200 day window should be read in parts of at most 90 days, each following on from the one before")

	const day = 24 * time.Hour
	for _, tc := range []struct {
		name string
		// start and end are counted from now. A start alone is given without its end, which is then now
		start, end time.Duration
		alone      bool
		parts      int
	}{
		{name: "a start alone", start: -30 * day, alone: true, parts: 1},
		{name: "a start alone, a microsecond ago", start: -time.Microsecond, alone: true, parts: 1},
		{name: "a start alone, more than 90 days ago", start: -100 * day, alone: true, parts: 2},
		{name: "a start alone, a microsecond more than 90 days ago", start: -futuresHistoryWindow - time.Microsecond, alone: true, parts: 1},
		{name: "a start alone, 600 microseconds more than 90 days ago", start: -futuresHistoryWindow - 600*time.Microsecond, alone: true, parts: 2},
		{name: "a window of 90 days", start: -100 * day, end: -10 * day, parts: 1},
		{name: "a window a microsecond longer than 90 days", start: -100 * day, end: -10*day + time.Microsecond, parts: 1},
		{name: "a window ending in the future", start: -30 * day, end: 61 * day, parts: 1},
		{name: "a later part starting before now and ending after it", start: -100 * day, end: 100 * day, parts: 2},
		{name: "a later part starting a minute before now", start: -futuresHistoryWindow - time.Minute, end: 10 * day, parts: 2},
		{name: "a later part starting now", start: -futuresHistoryWindow, end: 10 * day, parts: 2},
		{name: "a later part starting a minute after now", start: -futuresHistoryWindow + time.Minute, end: 10 * day, parts: 1},
		{name: "a window starting after now, for the request to refuse", start: day, end: 2 * day, parts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				// Moves off the whole second a bubble's clock starts on, so that a microsecond earlier is still in the same
				// millisecond, and 600 microseconds earlier in the one before but the same second
				time.Sleep(500500 * time.Microsecond)
				now := time.Now()
				start, end := now.Add(tc.start), now.Add(tc.end)
				exp := make([]historyWindow, tc.parts)
				for i := range exp {
					from := start.Add(time.Duration(i) * futuresHistoryWindow)
					to := from.Add(futuresHistoryWindow)
					if to.After(end) {
						to = end
					}
					exp[i] = historyWindow{start: from, end: to}
				}
				if tc.alone {
					end = time.Time{}
				}
				assert.Equalf(t, exp, futuresHistoryWindows(start, end), "%s should be read in parts of at most 90 days, none starting after now but the first", tc.name)
			})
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
		{order.Bid, false, FuturesSideOpenLong},
		{order.Long, false, FuturesSideOpenLong},
		{order.Buy, true, FuturesSideCloseShort},
		{order.Bid, true, FuturesSideCloseShort},
		{order.Long, true, FuturesSideCloseShort},
		{order.Sell, false, FuturesSideOpenShort},
		{order.Ask, false, FuturesSideOpenShort},
		{order.Short, false, FuturesSideOpenShort},
		{order.Sell, true, FuturesSideCloseLong},
		{order.Ask, true, FuturesSideCloseLong},
		{order.Short, true, FuturesSideCloseLong},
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
	for _, reduceOnly := range []bool{false, true} {
		t.Run("any side reducing "+strconv.FormatBool(reduceOnly), func(t *testing.T) {
			t.Parallel()
			_, err := futuresOrderSide(order.AnySide, reduceOnly)
			assert.ErrorIs(t, err, order.ErrSideIsInvalid, "futuresOrderSide should refuse a side naming no direction")
		})
	}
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
		order.Bid:         {FuturesPositionTypeLong},
		order.Long:        {FuturesPositionTypeLong},
		order.Sell:        {FuturesPositionTypeShort},
		order.Ask:         {FuturesPositionTypeShort},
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
	assert.ErrorIs(t, err, order.ErrSideIsInvalid, "futuresPositionTypes should refuse a side naming no direction")
}

func TestParseFuturesPositionID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		id   FuturesID
		exp  uint64
	}{
		{name: "a position ID", id: "1109973831", exp: 1109973831},
		{name: "a position ID with leading zeros", id: "0001109973831", exp: 1109973831},
		{name: "the largest position ID", id: "18446744073709551615", exp: math.MaxUint64},
		{name: "zero", id: "0"},
		{name: "zero with a leading zero", id: "00"},
		{name: "no position ID", id: ""},
		{name: "one past the largest position ID", id: "18446744073709551616"},
		{name: "a negative position ID", id: "-1"},
		{name: "a position ID which is not a number", id: "abc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			id, err := parseFuturesPositionID(&FuturesPositionResponse{PositionID: tc.id})
			if tc.exp == 0 {
				assert.ErrorIs(t, err, errInvalidFuturesID, "parseFuturesPositionID should refuse an ID which is not a positive 64-bit number")
				assert.ErrorContains(t, err, `position "`+string(tc.id)+`"`, "the error should quote the position's ID")
				assert.Zero(t, id, "no ID should be returned with the error")
				return
			}
			require.NoError(t, err, "parseFuturesPositionID must not error")
			assert.Equal(t, tc.exp, id, "the position's ID should be returned as a number")
		})
	}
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
		{order.Market, order.GoodTillCancel, FuturesOrderTypeMarket},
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
	assert.ErrorIs(t, err, order.ErrUnsupportedTimeInForce, "a limit order good till a time should be refused")
	_, err = futuresOrderTypeFromOrderTypeAndTimeInForce(order.Market, order.FillOrKill)
	assert.ErrorIs(t, err, order.ErrUnsupportedTimeInForce, "a fill-or-kill market order should be refused")
	_, err = futuresOrderTypeFromOrderTypeAndTimeInForce(order.Stop, order.UnknownTIF)
	assert.ErrorIs(t, err, order.ErrUnsupportedOrderType, "a stop order should be refused")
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
		{FuturesOrderTypeLimit, 2, order.Liquidation, order.UnknownTIF}, // MEXC's numbers here, so that a wrong constant fails
		{FuturesOrderTypeMarket, 3, order.Liquidation, order.UnknownTIF},
		{FuturesOrderTypeLimit, 6, order.Liquidation, order.UnknownTIF},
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
		{1, 0, order.New}, // MEXC's number, so that a wrong constant fails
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
	assert.ErrorIs(t, err, margin.ErrMarginTypeUnsupported, "a spot margin type should be refused")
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
		{130.123456, documented, 102.679081},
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
		{ulpsAbove(1.5, 2), 0.5, 1},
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

	for name, positions := range map[string][]*FuturesPositionResponse{
		"a cross position listed first":     {crossLong, isolatedLong, closed, other, nil},
		"an isolated position listed first": {isolatedLong, crossLong},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pos, err := selectFuturesPosition(positions, "BTC_USDT", order.UnknownSide)
			require.NoError(t, err, "selectFuturesPosition must not error with one side open")
			assert.Equal(t, isolatedLong, pos, "the isolated position should be preferred")
		})
	}

	_, err := selectFuturesPosition([]*FuturesPositionResponse{crossLong, short}, "BTC_USDT", order.UnknownSide)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "both sides open must need a direction")
	for direction, exp := range map[order.Side]*FuturesPositionResponse{
		order.Buy: crossLong, order.Bid: crossLong, order.Long: crossLong,
		order.Sell: short, order.Ask: short, order.Short: short,
	} {
		for listed, positions := range map[string][]*FuturesPositionResponse{"long": {crossLong, short}, "short": {short, crossLong}} {
			t.Run("both sides open, the "+listed+" listed first and "+direction.String()+" named", func(t *testing.T) {
				t.Parallel()
				pos, err := selectFuturesPosition(positions, "BTC_USDT", direction)
				require.NoError(t, err, "selectFuturesPosition must not error with a direction named")
				assert.Equal(t, exp, pos, "the position of the side named should be selected")
			})
		}
	}

	_, err = selectFuturesPosition([]*FuturesPositionResponse{closed, other}, "BTC_USDT", order.UnknownSide)
	assert.ErrorIs(t, err, futures.ErrNoPositionsFound, "a closed position and another contract's should leave none to select")
}

func TestRecordFuturesCancelOutcomes(t *testing.T) {
	t.Parallel()
	// The last order is requested with leading zeros, which the venue's echo of its ID drops
	requested := []order.Cancel{{OrderID: "101716841474621953"}, {OrderID: "108885377779302912"}, {OrderID: "108886241042563584"}, {OrderID: "0108886241042563585"}}
	requestIDs := []uint64{101716841474621953, 108885377779302912, 108886241042563584, 108886241042563585}
	outcomes := []*FuturesCancelOrderResponse{
		{OrderID: "101716841474621953", ErrorCode: 2040, ErrorMessage: "order not exist"},
		{OrderID: "108886241042563584", ErrorMessage: "success"},
		{OrderID: "108886241042563585", ErrorMessage: "success"},
	}
	for name, results := range map[string][]*FuturesCancelOrderResponse{
		"an order without an outcome":                  outcomes,
		"an order without an outcome and a null entry": slices.Concat([]*FuturesCancelOrderResponse{nil}, outcomes),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			resp := &order.CancelBatchResponse{Status: make(map[string]string)}
			err := recordFuturesCancelOutcomes(resp, requested, requestIDs, results, nil)
			require.ErrorIs(t, err, errCancelOutcomeMissing, "an order without an outcome must be reported")
			assert.Equal(t, map[string]string{
				"101716841474621953":  "order not exist",
				"108885377779302912":  errCancelOutcomeMissing.Error(),
				"108886241042563584":  order.Cancelled.String(),
				"0108886241042563585": order.Cancelled.String(),
			}, resp.Status, "every requested order should carry its outcome under the ID it was requested by")
		})
	}

	resp := &order.CancelBatchResponse{Status: make(map[string]string)}
	err := recordFuturesCancelOutcomes(resp, requested[:1], requestIDs[:1], nil, errFuturesRequestFailed)
	require.ErrorIs(t, err, errFuturesRequestFailed, "a failed request must be returned")
	assert.Equal(t, map[string]string{"101716841474621953": errFuturesRequestFailed.Error()}, resp.Status, "a failed request should be reported against its orders")

	t.Run("two orders without an outcome", func(t *testing.T) {
		t.Parallel()
		err := recordFuturesCancelOutcomes(&order.CancelBatchResponse{Status: make(map[string]string)}, requested[:2], requestIDs[:2], nil, nil)
		require.ErrorIs(t, err, errCancelOutcomeMissing, "orders without an outcome must be reported")
		for _, o := range requested[:2] {
			assert.ErrorContains(t, err, "order "+o.OrderID, "each order without an outcome should be named")
		}
	})
}

func TestSubmitFuturesOrder(t *testing.T) {
	t.Parallel()
	// prepare fills in what every submission here shares: the exchange, the contract, one contract and a limit price
	prepare := func(ex *Exchange, s order.Submit) *order.Submit {
		s.Exchange, s.AssetType, s.Pair, s.Amount = ex.Name, asset.Futures, futuresTradablePair, 1
		if s.Type == order.Limit {
			s.Price = 100.5
		}
		return &s
	}
	submit := func(ex *Exchange, s order.Submit) (*order.SubmitResponse, error) {
		orderType, err := futuresOrderTypeFromOrderTypeAndTimeInForce(s.Type, s.TimeInForce)
		if err != nil {
			return nil, err
		}
		return ex.submitFuturesOrder(t.Context(), prepare(ex, s), orderType)
	}
	const placed = `{"orderId":"739113577038255618","ts":1761888808841}`
	// placedAs returns the response to a submission the venue answers with placed, sent with a margin type and leverage
	placedAs := func(ex *Exchange, s order.Submit, marginType margin.Type, leverage float64) *order.SubmitResponse {
		p := prepare(ex, s)
		placedAt := time.UnixMilli(1761888808841)
		return &order.SubmitResponse{
			Exchange:    p.Exchange,
			Type:        p.Type,
			Side:        p.Side,
			Pair:        p.Pair,
			AssetType:   p.AssetType,
			TimeInForce: p.TimeInForce,
			ReduceOnly:  p.ReduceOnly,
			Leverage:    leverage,
			Price:       p.Price,
			Amount:      p.Amount,
			LastUpdated: placedAt,
			Date:        placedAt,
			Status:      order.New,
			OrderID:     "739113577038255618",
			MarginType:  marginType,
		}
	}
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
			name: "isolated market long at 1x", s: order.Submit{Side: order.Buy, Type: order.Market, MarginType: margin.Isolated, Leverage: 1},
			body: `{"symbol":"BTC_USDT","vol":1,"leverage":1,"side":1,"sideType":"buy","type":5,"openType":1,"stpMode":0}`,
		},
		{
			name: "isolated market long at 500x", s: order.Submit{Side: order.Buy, Type: order.Market, MarginType: margin.Isolated, Leverage: 500},
			body: `{"symbol":"BTC_USDT","vol":1,"leverage":500,"side":1,"sideType":"buy","type":5,"openType":1,"stpMode":0}`,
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
				assert.Equal(t, placedAs(ex, tc.s, tc.s.MarginType, tc.s.Leverage), resp, "submitFuturesOrder should return the placed order")
				sent, _ := requests()
				assert.Equal(t, []string{readMode, place}, sent, "an opening order should read the position mode once, then be placed")
			})
		}
	}

	// An isolated opening order without leverage takes the account's for the side it opens
	const accountLeverage = "private/position/leverage"
	for _, tc := range []struct {
		side         order.Side
		positionMode string
		leverage     float64
		body         string
	}{
		{order.Buy, "1", 20, `{"symbol":"BTC_USDT","vol":1,"leverage":20,"side":1,"sideType":"buy","type":5,"openType":1,"positionMode":1,"stpMode":0}`},
		{order.Sell, "1", 10, `{"symbol":"BTC_USDT","vol":1,"leverage":10,"side":3,"sideType":"sell","type":5,"openType":1,"positionMode":1,"stpMode":0}`},
		{order.Buy, "2", 20, `{"symbol":"BTC_USDT","vol":1,"leverage":20,"side":1,"sideType":"buy","type":5,"openType":1,"positionMode":2,"stpMode":0}`},
		{order.Sell, "2", 10, `{"symbol":"BTC_USDT","vol":1,"leverage":10,"side":3,"sideType":"sell","type":5,"openType":1,"positionMode":2,"stpMode":0}`},
	} {
		t.Run("position mode "+tc.positionMode+" isolated market "+tc.side.String()+" at the account's leverage", func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t,
				futuresRoute{method: http.MethodGet, path: "private/position/position_mode", data: tc.positionMode},
				futuresRoute{
					method: http.MethodGet, path: accountLeverage, query: "symbol=BTC_USDT",
					data: `[{"positionType":1,"openType":2,"leverage":5},{"positionType":2,"openType":2,"leverage":5},{"positionType":1,"openType":1,"leverage":20},{"positionType":2,"openType":1,"leverage":10}]`,
				},
				futuresRoute{method: http.MethodPost, path: "private/order/create", body: tc.body, data: placed},
			), liveUnavailable)
			s := order.Submit{Side: tc.side, Type: order.Market}
			resp, err := submit(ex, s)
			require.NoError(t, err, "submitFuturesOrder must not error")
			assert.Equal(t, placedAs(ex, s, margin.Isolated, tc.leverage), resp, "the order should be placed at its side's leverage")
		})
	}
	t.Run("a placement answered without its time", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t,
			futuresRoute{method: http.MethodGet, path: "private/position/position_mode", data: "1"},
			futuresRoute{method: http.MethodPost, path: "private/order/create", body: `{"symbol":"BTC_USDT","vol":1,"side":1,"sideType":"buy","type":5,"openType":2,"positionMode":1,"stpMode":0}`, data: `{"orderId":"739113577038255618"}`},
		), liveUnavailable)
		s := order.Submit{Side: order.Buy, Type: order.Market, MarginType: margin.Multi}
		before := time.Now()
		resp, err := submit(ex, s)
		require.NoError(t, err, "submitFuturesOrder must not error")
		after := time.Now()
		assert.WithinRange(t, resp.Date, before, after, "the order should be dated during the call")
		assert.WithinRange(t, resp.LastUpdated, before, after, "the order should be last updated during the call")
		exp := placedAs(ex, s, margin.Multi, 0)
		exp.Date, exp.LastUpdated = resp.Date, resp.LastUpdated
		assert.Equal(t, exp, resp, "submitFuturesOrder should return the placed order")
	})
	t.Run("account's leverage refused", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, refuse(accountLeverage, futuresHandler(t, futuresRoute{method: http.MethodGet, path: "private/position/position_mode", data: "1"})), liveUnavailable)
		_, err := submit(ex, order.Submit{Side: order.Sell, Type: order.Market})
		assert.ErrorIs(t, err, errFuturesRequestFailed, "the refusal should be returned")
	})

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
		// marginType is the closing position's, or isolated where none is open
		marginType    margin.Type
		clientOrderID string
	}{
		{
			name: "market close of no short", side: order.Buy, orderType: order.Market, positions: "[]",
			body: `{"symbol":"BTC_USDT","vol":1,"side":2,"sideType":"buy","type":5,"openType":1,"stpMode":0}`, marginType: margin.Isolated,
		},
		{
			name: "market close of an isolated short", side: order.Buy, orderType: order.Market, positions: "[" + isolatedShort + "]",
			body: `{"symbol":"BTC_USDT","vol":1,"side":2,"sideType":"buy","type":5,"openType":1,"positionId":1109973833,"stpMode":0}`, marginType: margin.Isolated,
		},
		{
			name: "market close of a cross short", side: order.Buy, orderType: order.Market, positions: "[" + crossShort + "]",
			body: `{"symbol":"BTC_USDT","vol":1,"side":2,"sideType":"buy","type":5,"openType":2,"positionId":1109973834,"stpMode":0}`, marginType: margin.Multi,
		},
		{
			name: "limit close of no short", side: order.Buy, orderType: order.Limit, positions: "[]",
			body: `{"symbol":"BTC_USDT","price":100.5,"vol":1,"side":2,"sideType":"buy","type":1,"openType":1,"stpMode":0}`, marginType: margin.Isolated,
		},
		{
			name: "limit close of an isolated short", side: order.Buy, orderType: order.Limit, positions: "[" + isolatedShort + "]",
			body: `{"symbol":"BTC_USDT","price":100.5,"vol":1,"side":2,"sideType":"buy","type":1,"openType":1,"positionId":1109973833,"stpMode":0}`, marginType: margin.Isolated,
		},
		{
			name: "limit close of a cross short", side: order.Buy, orderType: order.Limit, positions: "[" + crossShort + "]",
			body: `{"symbol":"BTC_USDT","price":100.5,"vol":1,"side":2,"sideType":"buy","type":1,"openType":2,"positionId":1109973834,"stpMode":0}`, marginType: margin.Multi,
		},
		{
			name: "market close of no long", side: order.Sell, orderType: order.Market, positions: "[]",
			body: `{"symbol":"BTC_USDT","vol":1,"side":4,"sideType":"sell","type":5,"openType":1,"stpMode":0}`, marginType: margin.Isolated,
		},
		{
			name: "market close of an isolated long", side: order.Sell, orderType: order.Market, positions: "[" + isolatedLong + "]",
			body: `{"symbol":"BTC_USDT","vol":1,"side":4,"sideType":"sell","type":5,"openType":1,"positionId":1109973831,"stpMode":0}`, marginType: margin.Isolated,
		},
		{
			name: "market close of an isolated long with a client order ID", side: order.Sell, orderType: order.Market, positions: "[" + isolatedLong + "]", marginType: margin.Isolated,
			body: `{"symbol":"BTC_USDT","vol":1,"side":4,"sideType":"sell","type":5,"openType":1,"externalOid":"gct-1","positionId":1109973831,"stpMode":0}`, clientOrderID: "gct-1",
		},
		{
			name: "market close of a cross long", side: order.Sell, orderType: order.Market, positions: "[" + crossLong + "]",
			body: `{"symbol":"BTC_USDT","vol":1,"side":4,"sideType":"sell","type":5,"openType":2,"positionId":1109973832,"stpMode":0}`, marginType: margin.Multi,
		},
		{
			name: "limit close of no long", side: order.Sell, orderType: order.Limit, positions: "[]",
			body: `{"symbol":"BTC_USDT","price":100.5,"vol":1,"side":4,"sideType":"sell","type":1,"openType":1,"stpMode":0}`, marginType: margin.Isolated,
		},
		{
			name: "limit close of an isolated long", side: order.Sell, orderType: order.Limit, positions: "[" + isolatedLong + "]",
			body: `{"symbol":"BTC_USDT","price":100.5,"vol":1,"side":4,"sideType":"sell","type":1,"openType":1,"positionId":1109973831,"stpMode":0}`, marginType: margin.Isolated,
		},
		{
			name: "limit close of a cross long", side: order.Sell, orderType: order.Limit, positions: "[" + crossLong + "]",
			body: `{"symbol":"BTC_USDT","price":100.5,"vol":1,"side":4,"sideType":"sell","type":1,"openType":2,"positionId":1109973832,"stpMode":0}`, marginType: margin.Multi,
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
				s := order.Submit{Side: tc.side, Type: tc.orderType, ClientOrderID: tc.clientOrderID, ReduceOnly: true}
				resp, err := submit(ex, s)
				require.NoError(t, err, "submitFuturesOrder must not error")
				exp := placedAs(ex, s, tc.marginType, 0)
				exp.ClientOrderID = tc.clientOrderID
				assert.Equal(t, exp, resp, "submitFuturesOrder should return the placed order")
				sent, _ := requests()
				assert.Equal(t, []string{readMode, readPositions, place}, sent, "a reducing order should read the position mode once, then its position, before it is placed")
			})
		}
	}

	// Whatever else a reducing order names, both position modes send it with its own type, side, price and closing
	// position, the hedge body adding positionMode 1 and the one-way body positionMode 2 and reduceOnly, and both fail
	// it alike. One exchange serves each subtest's submissions in turn, as one for each would double the package's race
	// run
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
					// Serial: each case stores its own replies in serving, which answers every request ex sends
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
									futuresRoute{method: http.MethodPost, path: "private/order/create", anyBody: true, data: placed},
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
			// Serial: each case stores its own recorder in serving, which answers every request ex sends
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
					futuresRoute{method: http.MethodPost, path: "private/order/create", anyBody: true, data: `{}`},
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
		// The IDs the mock case sends, 1000 to 1049; MEXC's order IDs are far longer, so the account holds none of them
		orders := make([]order.Cancel, futuresBatchLimit)
		exp := &order.CancelBatchResponse{Status: make(map[string]string, len(orders))}
		for i := range orders {
			id := strconv.Itoa(1000 + i)
			orders[i] = order.Cancel{OrderID: id, AssetType: asset.Futures, Pair: futuresTradablePair}
			// The venue's documented outcome for an order it doesn't hold, its error 2040
			exp.Status[id] = "order not exist"
		}
		resp, err := ex.CancelBatchOrders(t.Context(), orders)
		require.NoError(t, err, "CancelBatchOrders must report orders the account doesn't hold in their statuses, not as an error")
		assert.Equal(t, exp, resp, "every order sent should carry the venue's refusal of an order it doesn't hold")
	})

	t.Run("futures", func(t *testing.T) {
		t.Parallel()
		_, err := e.CancelBatchOrders(t.Context(), nil)
		require.ErrorIs(t, err, order.ErrCancelOrderIsNil, "CancelBatchOrders must refuse a batch of no orders")
		_, err = e.CancelBatchOrders(t.Context(), []order.Cancel{{AssetType: asset.Futures, OrderID: "x"}})
		require.ErrorIs(t, err, errInvalidFuturesID, "CancelBatchOrders must refuse an order ID which is not a number")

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
		handler, requests := countRequests(futuresHandler(t, futuresRoute{
			method: http.MethodPost,
			path:   "private/order/cancel",
			body:   "[" + strings.Join(ids, ",") + "]",
			data:   "[" + strings.Join(outcomes, ",") + "]",
		}))
		ex := testExchangeFor(t, handler, liveUnavailable)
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
			{name: "a spot order before a futures order", orders: []order.Cancel{{AssetType: asset.Spot, Pair: spotTradablePair, OrderID: "1196315350023612316"}, orders[1]}, err: common.ErrFunctionNotSupported},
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
				assert.Equal(t, &order.CancelBatchResponse{Status: tc.status}, resp, "every order should carry its outcome")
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
		assert.Equal(t, &order.CancelBatchResponse{Status: map[string]string{"0007": order.Cancelled.String()}}, resp, "the status should use the caller's ID")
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
		exp := &order.CancelBatchResponse{Status: map[string]string{
			"101716841474621953": "order not exist",
			"108885377779302912": "order state cannot be cancelled",
			"108886241042563584": order.Cancelled.String(),
		}}
		assert.Equal(t, exp, resp, "every order should carry its outcome")
	})

	t.Run("futures cancelled context", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		resp, err := newUnsentTestExchange(t).CancelBatchOrders(ctx, []order.Cancel{{AssetType: asset.Futures, OrderID: "7"}})
		require.ErrorIs(t, err, context.Canceled, "the batch must return the context error")
		exp := &order.CancelBatchResponse{Status: map[string]string{"7": context.Canceled.Error() + ", " + request.ErrAuthRequestFailed.Error()}}
		assert.Equal(t, exp, resp, "the order should carry the cancellation")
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
			"a futures order without an ID": {
				orders: []order.Cancel{{AssetType: asset.Futures}},
				err:    order.ErrOrderIDNotSet,
			},
			"an ID with a space": {
				orders: []order.Cancel{{OrderID: " 7", AssetType: asset.Futures}},
				err:    errInvalidFuturesID,
			},
			"an invalid ID between valid ones": {
				orders: slices.Insert(futuresOrders(2), 1, order.Cancel{OrderID: "x", AssetType: asset.Futures}),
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
				resp, err := newUnsentTestExchange(t).CancelBatchOrders(t.Context(), tc.orders)
				require.ErrorIs(t, err, tc.err, "CancelBatchOrders must return the refusal of the first check the batch fails")
				assert.Nil(t, resp, "a refused batch should report no outcomes")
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
		exp := &order.CancelBatchResponse{Status: map[string]string{"7": order.Cancelled.String(), "0007": order.Cancelled.String(), "8": "order not exist"}}
		assert.Equal(t, exp, resp, "both IDs of the one order should carry its outcome, and the other order its own")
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
	return `{"pageSize":1000,"currentPage":` + strconv.Itoa((first+999)/1000+1) + `,"resultList":[` + strings.Join(rates, ",") + `]}`
}

func TestGetOrderHistory(t *testing.T) {
	t.Parallel()
	// assertLiveSpotOrders checks a live listing holds each order once, on a pair asked for and placed within the seven
	// days the venue serves. Orders are told apart by pair and ID, as MEXC does not document spot order IDs as unique
	// across symbols
	assertLiveSpotOrders := func(t *testing.T, orders []order.Detail, before time.Time, pairs ...currency.Pair) {
		t.Helper()
		listed := make(common.Seen[string], len(orders))
		for i := range orders {
			o := &orders[i]
			assert.Falsef(t, listed.CheckAndRecord(o.Pair.String()+" "+o.OrderID), "order %s should be listed once for %s", o.OrderID, o.Pair)
			assert.Equalf(t, "MEXC", o.Exchange, "order %s should name the exchange", o.OrderID)
			assert.Equalf(t, asset.Spot, o.AssetType, "order %s should be a spot order", o.OrderID)
			assert.Truef(t, slices.ContainsFunc(pairs, o.Pair.Equal), "order %s should be on a pair asked for, not %s", o.OrderID, o.Pair)
			assert.Containsf(t, []order.Side{order.Buy, order.Sell}, o.Side, "order %s should be a buy or a sell", o.OrderID)
			assert.Containsf(t, []order.Status{order.New, order.PartiallyFilled, order.Filled, order.Cancelled, order.PartiallyCancelled}, o.Status, "order %s should be in a documented state", o.OrderID)
			assert.WithinRangef(t, o.Date, before.Add(-7*24*time.Hour), time.Now().Add(time.Minute), "order %s should have been placed within the last seven days", o.OrderID)
			assert.Falsef(t, o.LastUpdated.Before(o.Date), "order %s should not be updated before it was placed", o.OrderID)
			assert.GreaterOrEqualf(t, o.ExecutedAmount, 0.0, "order %s should not have a negative amount filled", o.OrderID)
		}
	}
	// allOrders returns the route serving a pair's orders, asking for the venue's largest page
	allOrders := func(symbol, reply string) spotRoute {
		return spotRoute{method: http.MethodGet, path: "allOrders", params: url.Values{"symbol": {symbol}, "limit": {"1000"}}, reply: reply}
	}

	// The REST listing mapper reports stopPrice as the trigger price, the same as GetOrderInfo, so a stop order
	// does not lose its trigger over the listing.
	t.Run("trigger price", func(t *testing.T) {
		t.Parallel()
		kas := currency.NewPair(currency.NewCode("KAS"), currency.USDT)
		ex := newPrivateTestExchange(t, spotHandler(t, allOrders("KASUSDT",
			`[{"symbol":"KASUSDT","orderId":"1","price":"0.035","origQty":"100","executedQty":"0","stopPrice":"0.03","type":"LIMIT","side":"SELL","status":"NEW","time":1736409765000}]`)))
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{kas}, false), "storing available pairs must not error")
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{kas}, true), "storing enabled pairs must not error")
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{
			AssetType: asset.Spot, Pairs: currency.Pairs{kas}, Side: order.AnySide, Type: order.AnyType,
		})
		require.NoError(t, err, "GetOrderHistory must not error")
		exp := order.FilteredOrders{{
			TimeInForce:     order.GoodTillCancel,
			Price:           0.035,
			Amount:          100,
			TriggerPrice:    0.03,
			CostAsset:       currency.USDT,
			RemainingAmount: 100,
			Exchange:        ex.Name,
			OrderID:         "1",
			Type:            order.Limit,
			Side:            order.Sell,
			Status:          order.New,
			AssetType:       asset.Spot,
			Date:            time.UnixMilli(1736409765000),
			LastUpdated:     time.UnixMilli(1736409765000),
			Pair:            kas,
		}}
		assert.Equal(t, exp, orders, "the REST listing mapper should report stopPrice as the trigger price")
	})

	// All Orders returns 500 orders unless asked for up to 1000, so the route serves only a request for the largest page
	t.Run("asks for a full page", func(t *testing.T) {
		t.Parallel()
		ex := newPrivateTestExchange(t, spotHandler(t, allOrders("BTCUSDT", "[]")))
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetOrderHistory must not error")
		assert.Empty(t, orders, "a pair without orders should list none")
	})

	// Fills the pair and the order's real timestamps, and parses the MEXC-specific IMMEDIATE_OR_CANCEL type
	// instead of failing the whole query.
	t.Run("pair and timestamps", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, spotHandler(t, allOrders("BTCUSDT", `[{"symbol":"BTCUSDT","orderId":"111","price":"50000","origQty":"0.5",`+
			`"executedQty":"0.2","cummulativeQuoteQty":"10000","type":"IMMEDIATE_OR_CANCEL",`+
			`"side":"BUY","status":"PARTIALLY_FILLED","time":1704067200000,"updateTime":1704067260000}]`)), liveReadOnly)
		before := time.Now()
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{
			AssetType: asset.Spot,
			Pairs:     currency.Pairs{spotTradablePair},
			Side:      order.AnySide,
			Type:      order.AnyType,
		})
		require.NoError(t, err, "GetOrderHistory must not error on an IMMEDIATE_OR_CANCEL order")
		if !mockTests {
			assertLiveSpotOrders(t, orders, before, spotTradablePair)
			return
		}
		exp := order.FilteredOrders{{
			TimeInForce:          order.ImmediateOrCancel,
			Price:                50000,
			Amount:               0.5,
			AverageExecutedPrice: 50000,
			QuoteAmount:          10000,
			Cost:                 10000,
			CostAsset:            currency.USDT,
			ExecutedAmount:       0.2,
			RemainingAmount:      0.3,
			Exchange:             ex.Name,
			OrderID:              "111",
			Type:                 order.Limit,
			Side:                 order.Buy,
			Status:               order.PartiallyFilled,
			AssetType:            asset.Spot,
			Date:                 time.UnixMilli(1704067200000),
			LastUpdated:          time.UnixMilli(1704067260000),
			Pair:                 spotTradablePair,
		}}
		assert.Equal(t, exp, orders, "the order should carry its pair, its own times and its time in force")
	})

	reply := func(symbol string) string {
		return `[{"symbol":"` + symbol + `","orderId":"` + symbol + `-1","price":"1","origQty":"1","executedQty":"0","type":"LIMIT","side":"BUY","status":"NEW","time":1704067200000}]`
	}

	// GetOrderHistory queries every requested pair, not only the first, and rejects an empty pair set instead of
	// querying across all symbols.
	t.Run("multiple pairs", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, spotHandler(t, allOrders("BTCUSDT", reply("BTCUSDT")), allOrders("ETHUSDT", reply("ETHUSDT"))), liveReadOnly)
		btc := currency.NewBTCUSDT()
		eth := currency.NewPair(currency.ETH, currency.USDT)

		_, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
		require.ErrorIs(t, err, currency.ErrCurrencyPairsEmpty, "an empty pair set must be rejected")

		before := time.Now()
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{btc, eth}, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetOrderHistory must not error")
		if !mockTests {
			assertLiveSpotOrders(t, orders, before, btc, eth)
			return
		}
		// The exchange holds BTCUSDT alone, so ETHUSDT's order takes the pair it was listed for
		placed := func(pair currency.Pair, id string) order.Detail {
			return order.Detail{
				TimeInForce:     order.GoodTillCancel,
				Price:           1,
				Amount:          1,
				CostAsset:       currency.USDT,
				RemainingAmount: 1,
				Exchange:        ex.Name,
				OrderID:         id,
				Type:            order.Limit,
				Side:            order.Buy,
				Status:          order.New,
				AssetType:       asset.Spot,
				Date:            time.UnixMilli(1704067200000),
				LastUpdated:     time.UnixMilli(1704067200000),
				Pair:            pair,
			}
		}
		exp := order.FilteredOrders{placed(spotTradablePair, "BTCUSDT-1"), placed(eth, "ETHUSDT-1")}
		assert.Equal(t, exp, orders, "each requested pair's orders should be listed, not only the first pair's")
	})
	t.Run("a spot pair refused between two others", func(t *testing.T) {
		t.Parallel()
		refused := allOrders("ETHUSDT", `{"code":-1121,"msg":"Invalid symbol."}`)
		refused.status = http.StatusBadRequest
		ex := testExchangeFor(t, spotHandler(t, allOrders("BTCUSDT", reply("BTCUSDT")), refused, allOrders("LTCUSDT", "[]")), liveUnavailable)
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{
			AssetType: asset.Spot,
			Pairs:     currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT), currency.NewPair(currency.LTC, currency.USDT)},
			Side:      order.AnySide,
			Type:      order.AnyType,
		})
		assert.ErrorIs(t, err, request.ErrBadStatus, "the error should be recognisable as an HTTP refusal")
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "the error should be recognisable as an authenticated request's")
		assert.ErrorContains(t, err, "Invalid symbol.", "GetOrderHistory should return the venue's refusal")
		assert.Nil(t, orders, "no orders should be returned with an error")
	})

	t.Run("request is validated and orders filtered", func(t *testing.T) {
		t.Parallel()
		testOrderListingValidatesAndFilters(t, func(e *Exchange, r *order.MultiOrderRequest) (order.FilteredOrders, error) {
			return e.GetOrderHistory(t.Context(), r)
		})
	})

	t.Run("each side by every name", func(t *testing.T) {
		t.Parallel()
		testOrderListingSides(t, func(e *Exchange, r *order.MultiOrderRequest) (order.FilteredOrders, error) {
			return e.GetOrderHistory(t.Context(), r)
		})
	})

	t.Run("a failed read is returned as an error", func(t *testing.T) {
		t.Parallel()
		testOrderListingErrors(t, func(e *Exchange, r *order.MultiOrderRequest) (order.FilteredOrders, error) {
			return e.GetOrderHistory(t.Context(), r)
		})
	})

	// A pair's orders beyond one page are read in smaller windows, and a full page from a request without a window to
	// split is refused rather than taken for every order
	t.Run("orders beyond a page", func(t *testing.T) {
		t.Parallel()
		start := time.UnixMilli(1793491200000)
		end := start.Add(8 * time.Second)
		v := &allOrdersVenue{t: t, placed: placedFrom(start, append(offsetsUpTo(1000), 7999)...), startIncluded: true, endIncluded: true}
		ex := newPrivateTestExchange(t, v.serve)
		pairFormat, err := ex.GetPairFormat(asset.Spot, true)
		require.NoError(t, err, "GetPairFormat must not error")
		v.symbol = spotTradablePair.Format(pairFormat).String()
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{
			AssetType: asset.Spot, Pairs: currency.Pairs{spotTradablePair}, Side: order.AnySide, Type: order.AnyType, StartTime: start, EndTime: end,
		})
		require.NoError(t, err, "GetOrderHistory must not error")
		slices.SortFunc(orders, func(a, b order.Detail) int { return strings.Compare(a.OrderID, b.OrderID) })
		v.requireOrdersRead(t, ex.Name, v.within(start.UnixMilli(), end.UnixMilli()), orders)

		_, err = ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{spotTradablePair}, Side: order.AnySide, Type: order.AnyType})
		assert.ErrorIs(t, err, errIncompleteOrderHistory, "a full page without a window should be refused")
	})

	// MEXC lists an order for 7 days only, so orders on a full page can be gone by the time its windows are read
	for name, newestFirst := range map[string]bool{"oldest first": false, "newest first": true} {
		t.Run("orders only a full page lists returned in the place it lists them, "+name, func(t *testing.T) {
			t.Parallel()
			start := time.UnixMilli(1793491200000)
			end := start.Add(8 * time.Second)
			v := &allOrdersVenue{t: t, placed: placedFrom(start, append(offsetsUpTo(1000), 7999)...), newestFirst: newestFirst, startIncluded: true, endIncluded: true, listedUntil: map[int]int{1: 1, 2: 1}}
			ex := newPrivateTestExchange(t, v.serve)
			pairFormat, err := ex.GetPairFormat(asset.Spot, true)
			require.NoError(t, err, "GetPairFormat must not error")
			v.symbol = spotTradablePair.Format(pairFormat).String()
			orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{
				AssetType: asset.Spot, Pairs: currency.Pairs{spotTradablePair}, Side: order.AnySide, Type: order.AnyType, StartTime: start, EndTime: end,
			})
			require.NoError(t, err, "GetOrderHistory must not error")
			want := v.placedOrders(ex.Name, v.within(start.UnixMilli(), end.UnixMilli()))
			slices.SortFunc(want, func(a, b order.Detail) int { return a.Date.Compare(b.Date) })
			if newestFirst {
				slices.Reverse(want)
			}
			requireDetails(t, want, orders)
		})
	}

	// Pairs sharing a base or a quote, each listing an order with the same ID
	t.Run("spot pairs listing the same order ID", func(t *testing.T) {
		t.Parallel()
		start := time.UnixMilli(1793491200000)
		end := start.Add(8 * time.Second)
		pairs := currency.Pairs{spotTradablePair, currency.NewPair(currency.BTC, currency.USDC), currency.NewPair(currency.ETH, currency.USDT)}
		venues := make(map[string]*allOrdersVenue, len(pairs))
		ex := newPrivateTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			if v, ok := venues[r.URL.Query().Get("symbol")]; ok {
				v.serve(w, r)
				return
			}
			t.Errorf("unexpected request for symbol %q", r.URL.Query().Get("symbol"))
			http.Error(w, "unexpected symbol", http.StatusNotFound)
		})
		pairFormat, err := ex.GetPairFormat(asset.Spot, true)
		require.NoError(t, err, "GetPairFormat must not error")
		want := make(order.FilteredOrders, len(pairs))
		for i, p := range pairs {
			v := &allOrdersVenue{t: t, symbol: p.Format(pairFormat).String(), placed: placedFrom(start, 1000*int64(i+1)), startIncluded: true, endIncluded: true}
			venues[v.symbol] = v
			want[i] = v.placedOrders(ex.Name, []string{"o0"})[0]
			want[i].Pair, want[i].CostAsset = p, p.Quote
		}
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{
			AssetType: asset.Spot, Pairs: pairs, Side: order.AnySide, Type: order.AnyType, StartTime: start, EndTime: end,
		})
		require.NoError(t, err, "GetOrderHistory must not error")
		assert.Equal(t, want, orders, "each pair's order should be listed, though all carry the same ID")
	})

	t.Run("a spot pair asked for twice", func(t *testing.T) {
		t.Parallel()
		start := time.UnixMilli(1793491200000)
		end := start.Add(8 * time.Second)
		v := &allOrdersVenue{t: t, placed: placedFrom(start, 1000, 2000, 3000), startIncluded: true, endIncluded: true}
		ex := newPrivateTestExchange(t, v.serve)
		pairFormat, err := ex.GetPairFormat(asset.Spot, true)
		require.NoError(t, err, "GetPairFormat must not error")
		v.symbol = spotTradablePair.Format(pairFormat).String()
		delimited := currency.NewPairWithDelimiter(spotTradablePair.Base.String(), spotTradablePair.Quote.String(), "-")
		// A caller's pair can be split in the wrong place, as NewPairFromString splits a symbol after its third letter
		split := currency.NewPair(currency.NewCode("BTCU"), currency.NewCode("SDT"))
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{
			AssetType: asset.Spot, Pairs: currency.Pairs{delimited, spotTradablePair, split}, Side: order.AnySide, Type: order.AnyType, StartTime: start, EndTime: end,
		})
		require.NoError(t, err, "GetOrderHistory must not error")
		slices.SortFunc(orders, func(a, b order.Detail) int { return strings.Compare(a.OrderID, b.OrderID) })
		v.requireOrdersRead(t, ex.Name, v.within(start.UnixMilli(), end.UnixMilli()), orders)
		assert.Len(t, v.asked(), 1, "the pair should be asked for once")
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
		listed := make(common.Seen[string], len(orders))
		for i := range orders {
			o := &orders[i]
			assert.Falsef(t, listed.CheckAndRecord(o.OrderID), "order %s should be listed once", o.OrderID)
			assert.Equalf(t, "MEXC", o.Exchange, "order %s should name the exchange", o.OrderID)
			assert.Equalf(t, asset.Futures, o.AssetType, "order %s should be a futures order", o.OrderID)
			assert.Truef(t, o.Pair.Equal(futuresTradablePair), "order %s should be on the pair asked for", o.OrderID)
			assert.Containsf(t, []order.Side{order.Buy, order.Sell}, o.Side, "order %s should be a buy or a sell", o.OrderID)
			// The history lists filled, cancelled and invalid orders alone
			assert.Containsf(t, []order.Status{order.Filled, order.Cancelled, order.PartiallyCancelled, order.Rejected}, o.Status, "order %s should be finished", o.OrderID)
			// The venue doesn't document which of an order's times the window bounds, so each check holds for either
			assert.Falsef(t, o.Date.After(end.Add(time.Minute)), "order %s should have been placed before the call", o.OrderID)
			assert.Falsef(t, o.LastUpdated.Before(end.Add(-7*24*time.Hour)), "order %s should have been updated within the window", o.OrderID)
			assert.Falsef(t, o.LastUpdated.Before(o.Date), "order %s should not be updated before it was placed", o.OrderID)
			assert.Positivef(t, o.Amount, "order %s should be for a number of contracts", o.OrderID)
			assert.LessOrEqualf(t, o.ExecutedAmount, o.Amount, "order %s should not fill more contracts than it was for", o.OrderID)
			assert.Equalf(t, o.Amount-o.ExecutedAmount, o.RemainingAmount, "order %s should have its unfilled contracts remaining", o.OrderID)
		}
	})

	t.Run("futures", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType})
		require.ErrorIs(t, err, currency.ErrCurrencyPairsEmpty, "GetOrderHistory must refuse a futures request naming no pair")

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

	for name, tc := range map[string]struct {
		pairs   currency.Pairs
		refused int32
	}{
		"a pair's futures orders, its contract's details refused once":      {currency.Pairs{futuresInversePair}, 1},
		"two pairs' futures orders, their contracts' details refused twice": {currency.Pairs{futuresTradablePair, futuresInversePair}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// Only the last order's read succeeds, so each order before it gets its cost at the end
			const query = "page_num=1&page_size=100&states=3%2C4%2C5&symbol="
			inverse := func(id string) string {
				return strings.NewReplacer("739106551624717312", id, "BTC_USDT", "BTC_USD").Replace(futuresFilledOrderReply)
			}
			ex := newContractRefusingTestExchange(t, tc.refused, futuresHandler(t, futuresContractsRoute,
				futuresRoute{method: http.MethodGet, path: "private/order/list/history_orders", query: query + "BTC_USDT", data: "[" + futuresFilledOrderReply + "]"},
				futuresRoute{method: http.MethodGet, path: "private/order/list/history_orders", query: query + "BTC_USD", data: "[" + inverse("1") + "," + inverse("2") + "]"},
			))
			exp := slices.Repeat([]order.Detail{*futuresFilledOrderDetail(ex.Name)}, 3)
			for i, id := range []string{"1", "2"} {
				d := &exp[i+1]
				d.OrderID, d.Pair, d.Cost, d.CostAsset = id, futuresInversePair, 500, currency.USD
			}
			exp = slices.DeleteFunc(exp, func(d order.Detail) bool { return !tc.pairs.Contains(d.Pair, true) })
			orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Pairs: tc.pairs, Side: order.AnySide, Type: order.AnyType})
			require.NoError(t, err, "GetOrderHistory must not error for futures")
			requireDetails(t, exp, orders)
		})
	}

	t.Run("futures orders placed before the window or updated after it", func(t *testing.T) {
		t.Parallel()
		listed := func(id string, side, orderType, created, updated int64) string {
			return fmt.Sprintf(`{"orderId":%q,"symbol":"BTC_USDT","price":90000,"vol":1,"side":%d,"orderType":%d,"openType":1,"state":4,"createTime":%d,"updateTime":%d}`, id, side, orderType, created, updated)
		}
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method:   http.MethodGet,
			path:     "private/order/list/history_orders",
			anyQuery: true,
			data: "[" + strings.Join([]string{
				listed("placed before", 3, 1, 1757000000000, 1758000000000),
				listed("a buy", 1, 1, 1758000000000, 1758000000000),
				listed("a market order", 3, 5, 1758000000000, 1758000000000),
				listed("updated after", 3, 1, 1758000000000, 1759000000000),
				strings.Replace(listed("another contract", 3, 1, 1758000000000, 1758000000000), "BTC_USDT", "ETH_USDT", 1),
			}, ",") + "]",
		}), liveUnavailable)
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{
			AssetType: asset.Futures,
			Pairs:     currency.Pairs{futuresTradablePair},
			Side:      order.Sell,
			Type:      order.Limit,
			StartTime: time.UnixMilli(1757500000000),
			EndTime:   time.UnixMilli(1758500000000),
		})
		require.NoError(t, err, "GetOrderHistory must not error for futures")
		assert.Equal(t, []string{"placed before", "updated after"}, orderIDs(orders), "each limit sell MEXC returns for the contract should be kept, whichever of its times is in the window")
	})

	t.Run("futures orders from a start alone", func(t *testing.T) {
		t.Parallel()
		// A fake clock stands still between the call and its request for the last window, which ends at now. It is moved off
		// a whole second to show that each window's milliseconds are sent
		synctest.Test(t, func(t *testing.T) {
			time.Sleep(623 * time.Millisecond)
			now := time.Now()
			start := now.Add(-100 * 24 * time.Hour)
			middle := start.Add(futuresHistoryWindow)
			window := func(id string, from, to time.Time) futuresRoute {
				return futuresRoute{
					method: http.MethodGet, path: "private/order/list/history_orders",
					query: fmt.Sprintf("end_time=%d&page_num=1&page_size=100&start_time=%d&states=3%%2C4%%2C5&symbol=BTC_USDT", to.UnixMilli(), from.UnixMilli()),
					data:  fmt.Sprintf(`[{"orderId":%q,"symbol":"BTC_USDT","price":90000,"vol":1,"side":1,"orderType":1,"openType":1,"state":4}]`, id),
				}
			}
			ex := newPrivateTestExchange(t, futuresHandler(t, window("first", start, middle), window("last", middle, now)))
			orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Pairs: currency.Pairs{futuresTradablePair}, Side: order.AnySide, Type: order.AnyType, StartTime: start})
			require.NoError(t, err, "GetOrderHistory must not error for futures")
			assert.Equal(t, []string{"first", "last"}, orderIDs(orders), "the orders of every 90 days up to now should be returned")
		})
	})

	t.Run("futures pages", func(t *testing.T) {
		t.Parallel()
		// A request from the first of these times to the last is read as two windows, of 90 days and 10
		bounds := []int64{1750000000000, 1757776000000, 1758640000000}
		ethPair := currency.NewPair(currency.ETH, currency.USDT)
		first := futuresOrderPage(5000, futuresDefaultPageSizeLimit, 80000)
		repeated := futuresOrderPage(5000, futuresDefaultPageSizeLimit, 81000)
		later := futuresOrderPage(7000, futuresDefaultPageSizeLimit, 80000)
		for name, tc := range map[string]struct {
			// windows holds the pages served of each window of BTC_USDT's history
			windows [][]string
			// also holds the pairs asked for after BTC_USDT
			also currency.Pairs
			// others holds, by symbol, the pages served of each contract but BTC_USDT, in a case that reads one window
			others map[string][]string
			// untimed asks for no start or end time, and so for MEXC's last 7 days
			untimed bool
			exp     order.FilteredOrders
			err     error
		}{
			"next page": {
				windows: [][]string{{first, futuresOrderPage(6000, 1, 80000)}},
				exp:     append(futuresOrderPageDetails(5000, futuresDefaultPageSizeLimit, 80000), futuresOrderPageDetails(6000, 1, 80000)...),
			},
			// Only the empty page after it shows that a full page was the last
			"empty page": {
				windows: [][]string{{first, "[]"}},
				exp:     futuresOrderPageDetails(5000, futuresDefaultPageSizeLimit, 80000),
			},
			// A page number the venue ignores serves a window's first page again. The window read before it is not returned alone
			"repeated page": {windows: [][]string{{first, "[]"}, slices.Repeat([]string{later}, 10)}, err: errIncompleteOrderHistory},
			"repeated page with a new order each time": {
				windows: [][]string{{
					first, futuresOrderPage(4999, futuresDefaultPageSizeLimit, 80000), futuresOrderPage(4998, futuresDefaultPageSizeLimit, 80000),
					futuresOrderPage(4997, futuresDefaultPageSizeLimit, 80000), futuresOrderPage(4996, futuresDefaultPageSizeLimit, 80000),
					futuresOrderPage(4995, futuresDefaultPageSizeLimit, 80000),
				}},
				err: errIncompleteOrderHistory,
			},
			// 100 orders ending after each of the first four reads, 80 after the fifth and ten after the sixth push the
			// first page down. The last page's repeats don't count, as it ends the list
			"490 orders ending while paging": {
				windows: [][]string{{first, repeated, repeated, repeated, repeated, futuresOrderPage(5020, futuresDefaultPageSizeLimit, 81000), futuresOrderPage(5110, 11, 81000)}},
				exp:     append(futuresOrderPageDetails(5000, futuresDefaultPageSizeLimit, 80000), futuresOrderPageDetails(5100, 21, 81000)...),
			},
			// Every order of the later window ended at the time the two share
			"a window of orders already read": {
				windows: [][]string{{first, "[]"}, {repeated, "[]"}},
				exp:     futuresOrderPageDetails(5000, futuresDefaultPageSizeLimit, 80000),
			},
			// Orders ending while paging push the end of each page onto the next, which repeats them; the repeats are priced
			// differently to show that each order is returned once, as first listed
			"overlapping pages": {
				windows: [][]string{{first, futuresOrderPage(5090, futuresDefaultPageSizeLimit, 81000), futuresOrderPage(5180, futuresDefaultPageSizeLimit, 82000), futuresOrderPage(5270, 20, 83000)}},
				exp: slices.Concat(
					futuresOrderPageDetails(5000, futuresDefaultPageSizeLimit, 80000), futuresOrderPageDetails(5100, 90, 81000), futuresOrderPageDetails(5190, 90, 82000), futuresOrderPageDetails(5280, 10, 83000),
				),
			},
			// 200 orders ending after a window's second read push its first two pages' orders onto the next two
			"repeated pages before the last": {
				windows: [][]string{
					{
						first, futuresOrderPage(5100, futuresDefaultPageSizeLimit, 80000), repeated, futuresOrderPage(5100, futuresDefaultPageSizeLimit, 81000),
						futuresOrderPage(5200, 1, 81000),
					},
					{
						later, futuresOrderPage(7100, futuresDefaultPageSizeLimit, 80000), futuresOrderPage(7000, futuresDefaultPageSizeLimit, 81000),
						futuresOrderPage(7100, futuresDefaultPageSizeLimit, 81000), "[]",
					},
				},
				exp: slices.Concat(
					futuresOrderPageDetails(5000, 2*futuresDefaultPageSizeLimit, 80000), futuresOrderPageDetails(5200, 1, 81000), futuresOrderPageDetails(7000, 2*futuresDefaultPageSizeLimit, 80000),
				),
			},
			"a pair asked for twice": {
				windows: [][]string{{first, "[]"}},
				also:    currency.Pairs{currency.NewBTCUSD(), futuresTradablePair, ethPair},
				others:  map[string][]string{"BTC_USD": {"[]"}, "ETH_USDT": {"[]"}},
				untimed: true,
				exp:     futuresOrderPageDetails(5000, futuresDefaultPageSizeLimit, 80000),
			},
			// The rows read and orders kept of the contract before don't count
			"the second pair's page repeated": {
				windows: [][]string{{first, "[]"}},
				also:    currency.Pairs{ethPair},
				others:  map[string][]string{"ETH_USDT": slices.Repeat([]string{strings.ReplaceAll(later, "BTC_USDT", "ETH_USDT")}, 6)},
				err:     errIncompleteOrderHistory,
			},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				pairs := append(currency.Pairs{futuresTradablePair.Lower()}, tc.also...)
				given := slices.Clone(pairs)
				req := &order.MultiOrderRequest{AssetType: asset.Futures, Pairs: pairs, Side: order.AnySide, Type: order.AnyType}
				asked := bounds[len(bounds)-1-len(tc.windows):]
				if !tc.untimed {
					req.StartTime, req.EndTime = time.UnixMilli(asked[0]), time.UnixMilli(asked[len(asked)-1])
				}
				var routes []futuresRoute
				serve := func(symbol string, w int, pages []string) {
					for i, page := range pages {
						query := url.Values{"page_num": {strconv.Itoa(i + 1)}, "page_size": {"100"}, "states": {"3,4,5"}, "symbol": {symbol}}
						if !tc.untimed {
							query.Set("start_time", strconv.FormatInt(asked[w], 10))
							query.Set("end_time", strconv.FormatInt(asked[w+1], 10))
						}
						routes = append(routes, futuresRoute{method: http.MethodGet, path: "private/order/list/history_orders", query: query.Encode(), data: page})
					}
				}
				for w, pages := range tc.windows {
					serve("BTC_USDT", w, pages)
				}
				for symbol, pages := range tc.others {
					serve(symbol, 0, pages)
				}
				handler, requests := countRequests(futuresHandler(t, routes...))
				ex := testExchangeFor(t, handler, liveUnavailable)
				// A call knows none of the orders an earlier call read
				for call := 1; call <= 2; call++ {
					orders, err := ex.GetOrderHistory(t.Context(), req)
					require.ErrorIsf(t, err, tc.err, "GetOrderHistory call %d must return the expected error", call)
					requireDetails(t, tc.exp, orders)
				}
				assert.EqualValues(t, 2*len(routes), requests.Load(), "each call should ask for each page once")
				assert.Equal(t, given, pairs, "the caller's pairs should be left as they were")
			})
		}
	})

	for a, pair := range map[asset.Item]currency.Pair{asset.Spot: spotTradablePair, asset.Futures: futuresTradablePair} {
		testWindowBefore1970Refused(t, a.String(), func(ctx context.Context, ex *Exchange, start, end time.Time) error {
			_, err := ex.GetOrderHistory(ctx, &order.MultiOrderRequest{AssetType: a, Pairs: currency.Pairs{pair}, Side: order.AnySide, Type: order.AnyType, StartTime: start, EndTime: end})
			return err
		})
	}
}

// orderRevision is the state an order is listed in. The order is priced 1, so its quantity executed is also the quote
// spent, unless spent is set, as an order can fill below its price. One without an update time is listed with none, as
// MEXC can list an open order
type orderRevision struct {
	status, executed string
	updated          int64
	spent            string
}

// allOrdersVenue serves allOrders from orders placed at the given milliseconds, as MEXC might: those placed in the
// window asked for, oldest or newest first, each bound included or not, a page at a time
type allOrdersVenue struct {
	t                          *testing.T
	symbol                     string
	placed                     []int64
	newestFirst                bool
	startIncluded, endIncluded bool
	// refuses reports whether the venue refuses a request for a window
	refuses func(from, to int64) bool
	// unreadable holds the indices of orders listed with a type no order maps to
	unreadable map[int]bool
	// unnamed holds the indices of orders listed without an order ID
	unnamed map[int]bool
	// revisions holds, by index, orders the venue updates between reads: the venue's nth request lists such an order in
	// its nth revision, or its last once they run out
	revisions map[int][]orderRevision
	// listedUntil holds, by index, the last request listing an order, as MEXC stops listing an order 7 days after it
	listedUntil map[int]int
	// omitted holds, by index, the requests leaving an order out though their window holds it
	omitted map[int][]int

	mu      sync.Mutex
	windows [][2]int64
}

// holds reports whether the venue lists an order placed at a millisecond in a window, missing bounds unbounded
func (v *allOrdersVenue) holds(at, from, to int64) bool {
	return (at > from || v.startIncluded && at == from) && (at < to || v.endIncluded && at == to)
}

// within returns the IDs of every order the venue holds in a window, with no page limit, in ID order
func (v *allOrdersVenue) within(from, to int64) []string {
	var ids []string
	for i, at := range v.placed {
		if v.holds(at, from, to) {
			ids = append(ids, "o"+strconv.Itoa(i))
		}
	}
	slices.Sort(ids)
	return ids
}

// orderIDs returns the details' order IDs, in turn, so that a check of which orders were read names them rather than
// diffing every detail
func orderIDs(details []order.Detail) []string {
	ids := make([]string, len(details))
	for i := range details {
		ids[i] = details[i].OrderID
	}
	return ids
}

// asked returns the windows asked for, in turn
func (v *allOrdersVenue) asked() [][2]int64 {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.windows)
}

func (v *allOrdersVenue) serve(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/allOrders") || q.Get("limit") != "1000" || q.Get("symbol") != v.symbol {
		// Named without its query, which holds the request's signature
		v.t.Errorf("unexpected request %s %s for symbol %q with limit %q", r.Method, r.URL.Path, q.Get("symbol"), q.Get("limit"))
		http.Error(w, "unexpected request", http.StatusNotFound)
		return
	}
	bound := func(name string, unset int64) int64 {
		if q.Get(name) == "" {
			return unset
		}
		ms, err := strconv.ParseInt(q.Get(name), 10, 64)
		assert.NoErrorf(v.t, err, "%s should be milliseconds", name)
		return ms
	}
	from, to := bound("startTime", math.MinInt64), bound("endTime", math.MaxInt64)
	v.mu.Lock()
	v.windows = append(v.windows, [2]int64{from, to})
	nth := len(v.windows)
	v.mu.Unlock()
	if v.refuses != nil && v.refuses(from, to) {
		http.Error(w, `{"code":10072,"msg":"Api key info invalid"}`, http.StatusBadRequest)
		return
	}
	turn := make([]int, len(v.placed))
	for i := range turn {
		turn[i] = i
	}
	slices.SortStableFunc(turn, func(a, b int) int { return cmp.Compare(v.placed[a], v.placed[b]) })
	if v.newestFirst {
		slices.Reverse(turn)
	}
	page := make([]string, 0, spotOrderHistoryPageLimit)
	for _, i := range turn {
		if len(page) == spotOrderHistoryPageLimit {
			break
		}
		if last, delisted := v.listedUntil[i]; delisted && nth > last || slices.Contains(v.omitted[i], nth) {
			continue
		}
		if at := v.placed[i]; v.holds(at, from, to) {
			orderType := "LIMIT"
			if v.unreadable[i] {
				orderType = "TRAILING_STOP"
			}
			state := orderRevision{status: "NEW", executed: "0", updated: at}
			if revisions := v.revisions[i]; len(revisions) != 0 {
				state = revisions[min(nth, len(revisions))-1]
			}
			updated := "null"
			if state.updated != 0 {
				updated = strconv.FormatInt(state.updated, 10)
			}
			orderID := `"orderId":"o` + strconv.Itoa(i) + `",`
			if v.unnamed[i] {
				orderID = ""
			}
			page = append(page, `{"symbol":"`+v.symbol+`",`+orderID+`"price":"1","origQty":"1","executedQty":"`+state.executed+`",`+
				`"cummulativeQuoteQty":"`+cmp.Or(state.spent, state.executed)+`","type":"`+orderType+`","side":"BUY","status":"`+state.status+`",`+
				`"time":`+strconv.FormatInt(at, 10)+`,"updateTime":`+updated+`}`)
		}
	}
	_, _ = w.Write([]byte("[" + strings.Join(page, ",") + "]"))
}

// placedOrders returns the details of the venue's orders with the IDs given, in ID order
func (v *allOrdersVenue) placedOrders(exchangeName string, ids []string) []order.Detail {
	details := make([]order.Detail, 0, len(ids))
	for _, id := range ids {
		i, err := strconv.Atoi(strings.TrimPrefix(id, "o"))
		require.NoErrorf(v.t, err, "order ID %s must carry its index", id)
		details = append(details, order.Detail{
			TimeInForce:     order.GoodTillCancel,
			Price:           1,
			Amount:          1,
			CostAsset:       spotTradablePair.Quote,
			RemainingAmount: 1,
			Exchange:        exchangeName,
			OrderID:         id,
			Type:            order.Limit,
			Side:            order.Buy,
			Status:          order.New,
			AssetType:       asset.Spot,
			Date:            time.UnixMilli(v.placed[i]),
			LastUpdated:     time.UnixMilli(v.placed[i]),
			Pair:            spotTradablePair,
		})
	}
	slices.SortFunc(details, func(a, b order.Detail) int { return strings.Compare(a.OrderID, b.OrderID) })
	return details
}

// requireOrdersRead requires the details read, in ID order, to be the venue's orders with the IDs given, as placed
func (v *allOrdersVenue) requireOrdersRead(t *testing.T, exchangeName string, ids []string, details []order.Detail) {
	t.Helper()
	requireDetails(t, v.placedOrders(exchangeName, ids), details)
}

// requireDetails requires the details read to be those expected. The details are compared one at a time, up to the
// first that differs, as a diff of a thousand of them takes minutes
func requireDetails(t *testing.T, want, details []order.Detail) {
	t.Helper()
	require.Equal(t, orderIDs(want), orderIDs(details), "the order IDs must match the expected sequence")
	for i := range want {
		if !assert.Equalf(t, want[i], details[i], "order %s should be read in full", want[i].OrderID) {
			return
		}
	}
}

// placedFrom returns milliseconds from a start, one for each offset
func placedFrom(start time.Time, offsets ...int64) []int64 {
	placed := make([]int64, len(offsets))
	for i, offset := range offsets {
		placed[i] = start.UnixMilli() + offset
	}
	return placed
}

// offsetsUpTo returns the offsets from 0 up to but not including n
func offsetsUpTo(n int64) []int64 {
	offsets := make([]int64, n)
	for i := range offsets {
		offsets[i] = int64(i)
	}
	return offsets
}

func TestSpotOrderHistory(t *testing.T) {
	t.Parallel()
	start := time.UnixMilli(1793491200000)
	end := start.Add(8 * time.Second)
	readAsListed := func(t *testing.T, v *allOrdersVenue, from, to time.Time) (*Exchange, []order.Detail, error) {
		t.Helper()
		v.t = t
		ex := newPrivateTestExchange(t, v.serve)
		pairFormat, err := ex.GetPairFormat(asset.Spot, true)
		require.NoError(t, err, "GetPairFormat must not error")
		pair := spotTradablePair.Format(pairFormat)
		v.symbol = pair.String()
		var details []order.Detail
		err = ex.spotOrderHistory(t.Context(), pair, from, to, &details)
		return ex, details, err
	}
	byOrderID := func(a, b order.Detail) int { return strings.Compare(a.OrderID, b.OrderID) }
	read := func(t *testing.T, v *allOrdersVenue, from, to time.Time) (*Exchange, []order.Detail, error) {
		t.Helper()
		ex, details, err := readAsListed(t, v, from, to)
		slices.SortFunc(details, byOrderID)
		return ex, details, err
	}
	// revise changes an order's details to those of a revision, which has an average price only once something is filled
	revise := func(d *order.Detail, status order.Status, executed float64, updated int64) {
		d.Status, d.LastUpdated = status, time.UnixMilli(updated)
		d.ExecutedAmount, d.RemainingAmount, d.QuoteAmount, d.Cost = executed, d.Amount-executed, executed, executed
		if executed > 0 {
			d.AverageExecutedPrice = 1
		}
	}
	orderings := []struct {
		name        string
		newestFirst bool
	}{{"oldest first", false}, {"newest first", true}}
	requireDistinctWindows := func(t *testing.T, windows [][2]int64) {
		t.Helper()
		seen := make(common.Seen[[2]int64], len(windows))
		for _, w := range windows {
			require.Falsef(t, seen.CheckAndRecord(w), "window %v must be asked for once", w)
		}
	}

	// A full page is read again as two windows until each holds less than a page, so every order the venue holds in the
	// window is read once, however the venue orders its pages and whichever of its bounds it includes
	for _, fixture := range []struct {
		name    string
		offsets []int64
	}{
		{"orders on the bounds and two in the middle millisecond", append(offsetsUpTo(1000), 4000, 4000, 4001, 8000)},
		{"a single order after a full page", append(offsetsUpTo(1001)[1:], 7999)},
	} {
		for _, ordering := range orderings {
			for _, bounds := range []struct {
				name                       string
				startIncluded, endIncluded bool
			}{
				{"both bounds included", true, true},
				{"the end excluded", true, false},
				{"the start excluded", false, true},
				{"both bounds excluded", false, false},
			} {
				t.Run(fixture.name+", "+ordering.name+", "+bounds.name, func(t *testing.T) {
					t.Parallel()
					v := &allOrdersVenue{placed: placedFrom(start, fixture.offsets...), newestFirst: ordering.newestFirst, startIncluded: bounds.startIncluded, endIncluded: bounds.endIncluded}
					ex, details, err := read(t, v, start, end)
					require.NoError(t, err, "spotOrderHistory must not error")
					want := v.within(start.UnixMilli(), end.UnixMilli())
					require.Greater(t, len(want), spotOrderHistoryPageLimit, "the venue must hold more orders than a page")
					v.requireOrdersRead(t, ex.Name, want, details)
					requireDistinctWindows(t, v.asked())
				})
			}
		}
	}

	t.Run("a full page without a start or an end time", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name     string
			from, to time.Time
		}{
			{"no window", time.Time{}, time.Time{}},
			{"a start alone", start, time.Time{}},
			{"an end alone", time.Time{}, end},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				v := &allOrdersVenue{placed: placedFrom(start, offsetsUpTo(1000)...), startIncluded: true, endIncluded: true}
				_, details, err := read(t, v, tc.from, tc.to)
				require.ErrorIs(t, err, errIncompleteOrderHistory, "spotOrderHistory must refuse a full page it cannot split")
				assert.Empty(t, details, "no order should be read")
				assert.Len(t, v.asked(), 1, "one page should be asked for")
			})
		}
	})

	t.Run("a full page within three milliseconds", func(t *testing.T) {
		t.Parallel()
		offsets := make([]int64, spotOrderHistoryPageLimit)
		for i := range offsets {
			offsets[i] = 4000 + int64(i%2)
		}
		v := &allOrdersVenue{placed: placedFrom(start, offsets...), startIncluded: true, endIncluded: true}
		_, _, err := read(t, v, start, end)
		require.ErrorIs(t, err, errIncompleteOrderHistory, "spotOrderHistory must refuse a full page it cannot split")
		windows := v.asked()
		require.NotEmpty(t, windows, "a page must have been asked for")
		requireDistinctWindows(t, windows)
		last := windows[len(windows)-1]
		assert.Less(t, last[1]-last[0], int64(3), "the window refused should be too narrow to split")
	})

	// The narrowest window split is three milliseconds wide, each of whose two windows takes the orders at one end
	t.Run("a full page three milliseconds wide", func(t *testing.T) {
		t.Parallel()
		offsets := make([]int64, spotOrderHistoryPageLimit)
		for i := range offsets {
			offsets[i] = 3 * int64(i%2)
		}
		v := &allOrdersVenue{placed: placedFrom(start, offsets...), startIncluded: true, endIncluded: true}
		ex, details, err := read(t, v, start, start.Add(3*time.Millisecond))
		require.NoError(t, err, "spotOrderHistory must split a full page three milliseconds wide")
		v.requireOrdersRead(t, ex.Name, v.within(math.MinInt64, math.MaxInt64), details)
	})

	// A refusal of any request, the first or either half's, is returned rather than the orders read before it
	t.Run("a refused request", func(t *testing.T) {
		t.Parallel()
		from, middle, to := start.UnixMilli(), start.UnixMilli()+4000, end.UnixMilli()
		for _, tc := range []struct {
			name   string
			window [2]int64
		}{
			{"the first page", [2]int64{from, to}},
			{"the earlier half", [2]int64{from, middle + 1}},
			{"the later half", [2]int64{middle, to}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				v := &allOrdersVenue{
					placed: placedFrom(start, append(offsetsUpTo(1000), 7999)...), startIncluded: true, endIncluded: true,
					refuses: func(from, to int64) bool { return [2]int64{from, to} == tc.window },
				}
				_, _, err := read(t, v, start, end)
				require.ErrorIs(t, err, request.ErrBadStatus, "spotOrderHistory must return the refusal")
				assert.ErrorContains(t, err, "Api key info invalid", "the refusal should carry the venue's message")
				assert.Contains(t, v.asked(), tc.window, "the refused window should have been asked for")
			})
		}
	})

	t.Run("an order the listing cannot read", func(t *testing.T) {
		t.Parallel()
		v := &allOrdersVenue{placed: placedFrom(start, append(offsetsUpTo(1000), 7999)...), startIncluded: true, endIncluded: true, unreadable: map[int]bool{1000: true}}
		_, _, err := read(t, v, start, end)
		assert.ErrorIs(t, err, order.ErrUnsupportedOrderType, "spotOrderHistory should return why it cannot read an order")
	})

	// Orders are kept once by their IDs, so one listed without an ID could not be told from another
	for _, tc := range []struct{ name, reply string }{
		{"a null order", `[null]`},
		{"a null order between two others", `[{"symbol":"BTCUSDT","orderId":"1","price":"1","origQty":"1","type":"LIMIT","side":"BUY","status":"NEW","time":1793491201000},null,` +
			`{"symbol":"BTCUSDT","orderId":"2","price":"2","origQty":"1","type":"LIMIT","side":"BUY","status":"NEW","time":1793491202000}]`},
		{"orders without IDs", `[{"symbol":"BTCUSDT","price":"1","origQty":"1","type":"LIMIT","side":"BUY","status":"NEW","time":1793491201000},` +
			`{"symbol":"BTCUSDT","price":"2","origQty":"1","type":"LIMIT","side":"BUY","status":"NEW","time":1793491202000}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newPrivateTestExchange(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(tc.reply)) })
			var details []order.Detail
			err := ex.spotOrderHistory(t.Context(), spotTradablePair, start, end, &details)
			require.ErrorIs(t, err, errOrderIDMissing, "spotOrderHistory must refuse an order without an ID")
			assert.Empty(t, details, "no order should be read")
		})
	}

	t.Run("a window ending after now", func(t *testing.T) {
		t.Parallel()
		from := time.Now().Add(-8 * time.Second)
		v := &allOrdersVenue{placed: placedFrom(from, append(offsetsUpTo(1000), 7000)...), startIncluded: true, endIncluded: true}
		ex, details, err := read(t, v, from, time.Now().Add(time.Hour))
		require.NoError(t, err, "spotOrderHistory must not ask for a window starting after now")
		v.requireOrdersRead(t, ex.Name, v.within(math.MinInt64, math.MaxInt64), details)
	})

	// The venue's clock times the orders, and running ahead of this one, it can list an order after now
	t.Run("an order listed after now", func(t *testing.T) {
		t.Parallel()
		from := time.Now().Add(-2 * time.Second)
		v := &allOrdersVenue{placed: placedFrom(from, append(offsetsUpTo(1000), (90*time.Minute).Milliseconds())...), startIncluded: true, endIncluded: true}
		ex, details, err := read(t, v, from, from.Add(2*time.Hour))
		require.NoError(t, err, "spotOrderHistory must not ask for a window starting after now")
		v.requireOrdersRead(t, ex.Name, v.within(math.MinInt64, math.MaxInt64), details)
	})

	// An order at the millisecond both windows take is listed by each, and can change between the reads
	t.Run("an order both windows list", func(t *testing.T) {
		t.Parallel()
		middle := start.UnixMilli() + (end.UnixMilli()-start.UnixMilli())/2
		for _, tc := range []struct {
			name string
			// revisions holds the order as the page lists it, then as each of its windows does, in the order they are read
			revisions []orderRevision
			status    order.Status
			executed  float64
			updated   int64
		}{
			{"fills in part, then in full", []orderRevision{
				{status: "NEW", executed: "0", updated: middle},
				{status: "PARTIALLY_FILLED", executed: "0.5", updated: middle + 600},
				{status: "FILLED", executed: "1", updated: middle + 700},
			}, order.Filled, 1, middle + 700},
			{"fills in part twice, without an update time", []orderRevision{
				{status: "NEW", executed: "0"}, {status: "PARTIALLY_FILLED", executed: "0.25"}, {status: "PARTIALLY_FILLED", executed: "0.5"},
			}, order.PartiallyFilled, 0.5, middle},
			{"fills in part twice, without the update time it had", []orderRevision{
				{status: "NEW", executed: "0", updated: middle}, {status: "PARTIALLY_FILLED", executed: "0.25"}, {status: "PARTIALLY_FILLED", executed: "0.5"},
			}, order.PartiallyFilled, 0.5, middle},
			{"is filled in the read with the earliest update time", []orderRevision{
				{status: "PARTIALLY_FILLED", executed: "0.25", updated: middle + 700},
				{status: "FILLED", executed: "1", updated: middle + 600},
				{status: "PARTIALLY_FILLED", executed: "0.5", updated: middle + 700},
			}, order.Filled, 1, middle + 600},
			{"is cancelled with nothing filled", []orderRevision{
				{status: "NEW", executed: "0"}, {status: "NEW", executed: "0"}, {status: "CANCELED", executed: "0", updated: middle + 700},
			}, order.Cancelled, 0, middle + 700},
			{"is cancelled with no more filled", []orderRevision{
				{status: "PARTIALLY_FILLED", executed: "0.5"}, {status: "PARTIALLY_FILLED", executed: "0.5"}, {status: "PARTIALLY_CANCELED", executed: "0.5", updated: middle + 700},
			}, order.PartiallyCancelled, 0.5, middle + 700},
			{"is cancelled within a millisecond of a fill", []orderRevision{
				{status: "NEW", executed: "0", updated: middle},
				{status: "PARTIALLY_FILLED", executed: "0.5", updated: middle + 600},
				{status: "PARTIALLY_CANCELED", executed: "0.5", updated: middle + 600},
			}, order.PartiallyCancelled, 0.5, middle + 600},
			{"is cancelled, without an update time", []orderRevision{
				{status: "NEW", executed: "0"}, {status: "PARTIALLY_FILLED", executed: "0.5"}, {status: "PARTIALLY_CANCELED", executed: "0.5"},
			}, order.PartiallyCancelled, 0.5, middle},
			{"is read twice more as it was before it filled", []orderRevision{
				{status: "FILLED", executed: "1", updated: middle + 700}, {status: "PARTIALLY_FILLED", executed: "0.5", updated: middle + 600}, {status: "PARTIALLY_FILLED", executed: "0.5"},
			}, order.Filled, 1, middle + 700},
			{"is read last as it was earlier in the same millisecond", []orderRevision{
				{status: "NEW", executed: "0"}, {status: "FILLED", executed: "1", updated: middle + 600}, {status: "PARTIALLY_FILLED", executed: "0.5", updated: middle + 600},
			}, order.Filled, 1, middle + 600},
			{"fills twice in a millisecond, read last as it was between the fills", []orderRevision{
				{status: "NEW", executed: "0"}, {status: "PARTIALLY_FILLED", executed: "0.5", updated: middle + 600}, {status: "PARTIALLY_FILLED", executed: "0.25", updated: middle + 600},
			}, order.PartiallyFilled, 0.5, middle + 600},
			{"is read twice more as it was before it was cancelled", []orderRevision{
				{status: "PARTIALLY_CANCELED", executed: "0.5", updated: middle + 700}, {status: "PARTIALLY_FILLED", executed: "0.5", updated: middle + 600}, {status: "PARTIALLY_FILLED", executed: "0.5"},
			}, order.PartiallyCancelled, 0.5, middle + 700},
		} {
			for _, ordering := range orderings {
				t.Run(tc.name+", "+ordering.name, func(t *testing.T) {
					t.Parallel()
					placed := append(placedFrom(start, offsetsUpTo(500)...), middle)
					v := &allOrdersVenue{
						placed:        append(placed, placedFrom(time.UnixMilli(middle+2), offsetsUpTo(499)...)...),
						newestFirst:   ordering.newestFirst,
						startIncluded: true,
						endIncluded:   true,
						revisions:     map[int][]orderRevision{500: tc.revisions},
					}
					ex, details, err := read(t, v, start, end)
					require.NoError(t, err, "spotOrderHistory must not error")
					assert.ElementsMatch(t, [][2]int64{{start.UnixMilli(), end.UnixMilli()}, {start.UnixMilli(), middle + 1}, {middle, end.UnixMilli()}}, v.asked(),
						"the page and each of its windows should be asked for once")
					ids := v.within(start.UnixMilli(), end.UnixMilli())
					want := v.placedOrders(ex.Name, ids)
					revise(&want[slices.Index(ids, "o500")], tc.status, tc.executed, tc.updated)
					requireDetails(t, want, details)
				})
			}
		}
		t.Run("fills below its price, then is read as it was before", func(t *testing.T) {
			t.Parallel()
			partly := orderRevision{status: "PARTIALLY_FILLED", executed: "0.5", spent: "0.2", updated: middle + 600}
			placed := append(placedFrom(start, offsetsUpTo(500)...), middle)
			v := &allOrdersVenue{
				placed:        append(placed, placedFrom(time.UnixMilli(middle+2), offsetsUpTo(499)...)...),
				startIncluded: true,
				endIncluded:   true,
				revisions:     map[int][]orderRevision{500: {partly, {status: "FILLED", executed: "1", spent: "0.4", updated: middle + 700}, partly}},
			}
			ex, details, err := read(t, v, start, end)
			require.NoError(t, err, "spotOrderHistory must not error")
			ids := v.within(start.UnixMilli(), end.UnixMilli())
			want := v.placedOrders(ex.Name, ids)
			filled := &want[slices.Index(ids, "o500")]
			revise(filled, order.Filled, 1, middle+700)
			filled.AverageExecutedPrice, filled.QuoteAmount, filled.Cost = 0.4, 0.4, 0.4
			requireDetails(t, want, details)
		})
	})

	// MEXC lists an order for 7 days only, so an order on a full page can be gone by the time the page's windows are read
	t.Run("an order the windows no longer list", func(t *testing.T) {
		t.Parallel()
		middle := start.UnixMilli() + (end.UnixMilli()-start.UnixMilli())/2
		asked := [][2]int64{{start.UnixMilli(), end.UnixMilli()}, {start.UnixMilli(), middle + 1}, {middle, end.UnixMilli()}}
		for _, ordering := range orderings {
			t.Run("is kept as the page read it, "+ordering.name, func(t *testing.T) {
				t.Parallel()
				v := &allOrdersVenue{
					placed: placedFrom(start, append(offsetsUpTo(1000), 7999)...), newestFirst: ordering.newestFirst, startIncluded: true, endIncluded: true,
					listedUntil: map[int]int{1: 1, 2: 1},
				}
				ex, details, err := readAsListed(t, v, start, end)
				require.NoError(t, err, "spotOrderHistory must not error")
				assert.ElementsMatch(t, asked, v.asked(), "the page and each of its windows should be asked for once")
				// The page lists every order but the last, which one of its windows adds
				want := make([]string, len(v.placed))
				for i := range want {
					want[i] = "o" + strconv.Itoa(i)
				}
				if ordering.newestFirst {
					slices.Reverse(want)
				}
				require.Equal(t, want, orderIDs(details), "each order must be in the place it was first read")
				slices.SortFunc(details, byOrderID)
				v.requireOrdersRead(t, ex.Name, v.within(start.UnixMilli(), end.UnixMilli()), details)
			})
		}
		// The page lists its orders oldest first, so the order at index 999 is the page's last
		for _, tc := range []struct {
			name  string
			index int
			venue *allOrdersVenue
			err   error
			asked [][2]int64
		}{
			{"without an ID is refused before the windows are asked for", 1, &allOrdersVenue{unnamed: map[int]bool{1: true}}, errOrderIDMissing, asked[:1]},
			{"without an ID last on the page is refused before the windows are asked for", 999, &allOrdersVenue{unnamed: map[int]bool{999: true}}, errOrderIDMissing, asked[:1]},
			{"which the listing cannot read is refused once the windows are read", 1, &allOrdersVenue{unreadable: map[int]bool{1: true}}, order.ErrUnsupportedOrderType, asked},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				v := tc.venue
				v.placed, v.startIncluded, v.endIncluded = placedFrom(start, append(offsetsUpTo(1000), 7999)...), true, true
				v.listedUntil = map[int]int{tc.index: 1}
				_, _, err := read(t, v, start, end)
				require.ErrorIs(t, err, tc.err, "spotOrderHistory must return why it cannot keep the page's order")
				assert.ElementsMatch(t, tc.asked, v.asked(), "the windows asked for should be those read before the order is refused")
			})
		}
	})

	// Both windows are full pages, and the later one's earlier window too, each listing newest first, and so older orders
	// than the page it splits. Of the orders no window of fewer than 1,000 orders lists, one is listed only by the first
	// page, one only by the earlier window, one only by the later window's earlier window, and one by the first page
	// and the later window, filled in part by the later window's read
	t.Run("orders only full pages list are kept, each in the place it was first read", func(t *testing.T) {
		t.Parallel()
		ms := start.UnixMilli()
		var offsets []int64
		for _, group := range []struct{ from, n int64 }{{0, 600}, {2100, 450}, {4100, 600}, {5100, 450}, {7000, 10}} {
			for i := range group.n {
				offsets = append(offsets, group.from+i)
			}
		}
		const firstPageOnly, earlierOnly, laterEarlierOnly, firstAndLater = 1700, 55, 1105, 2105
		v := &allOrdersVenue{
			placed: placedFrom(start, offsets...), newestFirst: true, startIncluded: true, endIncluded: true,
			listedUntil: map[int]int{firstPageOnly: 1, earlierOnly: 2, firstAndLater: 5, laterEarlierOnly: 6},
			revisions: map[int][]orderRevision{firstAndLater: {
				{status: "NEW", executed: "0", updated: ms + offsets[firstAndLater]},
				{status: "NEW", executed: "0", updated: ms + offsets[firstAndLater]},
				{status: "NEW", executed: "0", updated: ms + offsets[firstAndLater]},
				{status: "NEW", executed: "0", updated: ms + offsets[firstAndLater]},
				{status: "PARTIALLY_FILLED", executed: "0.5", updated: ms + 7500},
			}},
		}
		ex, details, err := readAsListed(t, v, start, end)
		require.NoError(t, err, "spotOrderHistory must not error")
		assert.Equal(t, [][2]int64{
			{ms, ms + 8000},
			{ms, ms + 4001},
			{ms, ms + 2001},
			{ms + 2000, ms + 4001},
			{ms + 4000, ms + 8000},
			{ms + 4000, ms + 6001},
			{ms + 4000, ms + 5001},
			{ms + 5000, ms + 6001},
			{ms + 6000, ms + 8000},
		}, v.asked(), "each full page should be asked for, then its earlier window and its later one")
		newestFirst := func(from, to int) []string {
			var ids []string
			for i := to; i >= from; i-- {
				ids = append(ids, "o"+strconv.Itoa(i))
			}
			return ids
		}
		// The first page is the first to list the newest 1,000 orders, the earlier window and its own windows the oldest
		// 1,050, and the later window and its own windows the 60 between them
		want := slices.Concat(newestFirst(1110, 2109), newestFirst(0, 1049), newestFirst(1050, 1109))
		require.Equal(t, want, orderIDs(details), "each order must be in the place it was first read")
		slices.SortFunc(details, byOrderID)
		ids := v.within(ms, ms+8000)
		wantDetails := v.placedOrders(ex.Name, ids)
		revise(&wantDetails[slices.Index(ids, "o"+strconv.Itoa(firstAndLater))], order.PartiallyFilled, 0.5, ms+7500)
		requireDetails(t, wantDetails, details)
	})

	// The earlier window is a full page too, listing newest first an order at the middle which its own windows leave out
	// and the later window then lists updated
	t.Run("an order a later window lists keeps that read over an earlier full page's", func(t *testing.T) {
		t.Parallel()
		middle := start.UnixMilli() + (end.UnixMilli()-start.UnixMilli())/2
		earlierMiddle := start.UnixMilli() + (middle+1-start.UnixMilli())/2
		offsets := offsetsUpTo(600)
		for i := range int64(450) {
			offsets = append(offsets, earlierMiddle-start.UnixMilli()+100+i)
		}
		updated := len(offsets)
		offsets = append(offsets, middle-start.UnixMilli())
		v := &allOrdersVenue{
			placed: placedFrom(start, offsets...), newestFirst: true, startIncluded: true, endIncluded: true,
			omitted: map[int][]int{updated: {4}},
			revisions: map[int][]orderRevision{updated: {
				{status: "NEW", executed: "0", updated: middle},
				{status: "NEW", executed: "0", updated: middle},
				{status: "NEW", executed: "0", updated: middle},
				{status: "NEW", executed: "0", updated: middle},
				{status: "FILLED", executed: "1", updated: middle + 700},
			}},
		}
		ex, details, err := read(t, v, start, end)
		require.NoError(t, err, "spotOrderHistory must not error")
		assert.Equal(t, [][2]int64{
			{start.UnixMilli(), end.UnixMilli()},
			{start.UnixMilli(), middle + 1},
			{start.UnixMilli(), earlierMiddle + 1},
			{earlierMiddle, middle + 1},
			{middle, end.UnixMilli()},
		}, v.asked(), "each full page should be asked for, then its earlier window and its later one")
		ids := v.within(start.UnixMilli(), end.UnixMilli())
		want := v.placedOrders(ex.Name, ids)
		revise(&want[slices.Index(ids, "o"+strconv.Itoa(updated))], order.Filled, 1, middle+700)
		requireDetails(t, want, details)
	})

	testWindowBefore1970Refused(t, asset.Spot.String(), func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		return ex.spotOrderHistory(ctx, spotTradablePair, start, end, new([]order.Detail))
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
		after, err := ex.GetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.Isolated, order.Buy)
		require.NoError(t, err, "GetLeverage must read the isolated long leverage again")
		assert.Equal(t, leverage, after, "the isolated long leverage should be the one set")
	})

	require.ErrorIs(t, e.SetLeverage(t.Context(), asset.Spot, spotTradablePair, margin.Isolated, 2, order.Buy), futures.ErrNotFuturesAsset, "SetLeverage must refuse a spot pair")
	require.ErrorIs(t, e.SetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.Isolated, 0, order.Buy), errInvalidLeverage, "SetLeverage must refuse a leverage of 0")
	t.Run("negative leverage", func(t *testing.T) {
		t.Parallel()
		assert.ErrorIs(t, newUnsentTestExchange(t).SetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.Isolated, -1, order.Buy), errInvalidLeverage, "SetLeverage should refuse a negative leverage")
	})
	t.Run("empty pair", func(t *testing.T) {
		t.Parallel()
		assert.ErrorIs(t, newUnsentTestExchange(t).SetLeverage(t.Context(), asset.Futures, currency.EMPTYPAIR, margin.Isolated, 2, order.Buy), currency.ErrCurrencyPairEmpty, "SetLeverage should refuse an empty pair")
	})
	require.ErrorIs(t, e.SetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.Isolated, 2.5, order.Buy), errInvalidLeverage, "SetLeverage must refuse a leverage which is not whole")
	require.ErrorIs(t, e.SetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.SpotIsolated, 2, order.Buy), margin.ErrMarginTypeUnsupported, "SetLeverage must refuse a spot margin type")
	require.ErrorIs(t, e.SetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.Isolated, 2, order.ClosePosition), order.ErrSideIsInvalid, "SetLeverage must refuse a side naming no direction")

	// The venue asks for an open position to be named by its ID; a side without one has its leverage set by contract
	positions := `[` + futuresOpenPositionReply + `,` + strings.NewReplacer(`"positionId":1109973831`, `"positionId":1109973832`, `"openType":1`, `"openType":2`).Replace(futuresOpenPositionReply) + `]`
	bothSides := []string{`{"positionId":1109973831,"leverage":5}`, `{"leverage":5,"openType":1,"symbol":"BTC_USDT","positionType":2}`}
	for name, tc := range map[string]struct {
		pair       currency.Pair
		marginType margin.Type
		side       order.Side
		bodies     []string
	}{
		"isolated long position": {futuresTradablePair, margin.Isolated, order.Buy, bothSides[:1]},
		"isolated sides":         {futuresTradablePair, margin.Isolated, order.UnknownSide, bothSides},
		"unformatted pair":       {unformattedPair, margin.Isolated, order.UnknownSide, bothSides},
		"cross long position":    {futuresTradablePair, margin.Multi, order.Long, []string{`{"positionId":1109973832,"leverage":5}`}},
		"cross short":            {futuresTradablePair, margin.Multi, order.Sell, []string{`{"leverage":5,"openType":2,"symbol":"BTC_USDT","positionType":2}`}},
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
			require.NoError(t, ex.SetLeverage(t.Context(), asset.Futures, tc.pair, tc.marginType, 5, tc.side), "SetLeverage must not error")
			exp, got := make([]any, len(tc.bodies)), make([]any, len(sent))
			for i, body := range tc.bodies {
				var err error
				exp[i], err = exactJSON([]byte(body))
				require.NoErrorf(t, err, "the body for side %d must be JSON", i+1)
			}
			mu.Lock()
			defer mu.Unlock()
			for i, body := range sent {
				var err error
				got[i], err = exactJSON([]byte(body))
				require.NoErrorf(t, err, "the body sent for side %d must be JSON", i+1)
			}
			assert.Equal(t, exp, got, "each side named should have its leverage set once, the long side first")
		})
	}

	// An open position's adlLevel can be 3, which as a state is a closed one's
	long := strings.Replace(futuresOpenPositionReply, `"state":1`, `"state":1,"adlLevel":3`, 1)
	other := strings.NewReplacer(`"positionId":1109973831`, `"positionId":1109973829`, `"BTC_USDT"`, `"ETH_USDT"`).Replace(futuresOpenPositionReply)
	closed := strings.NewReplacer(`"positionId":1109973831`, `"positionId":1109973830`, `"state":1`, `"state":3`).Replace(futuresOpenPositionReply)
	short := strings.NewReplacer(`"positionId":1109973831`, `"positionId":1109973832`, `"positionType":1`, `"positionType":2`).Replace(futuresOpenPositionReply)
	unnamedLong := strings.Replace(futuresOpenPositionReply, `"positionId":1109973831`, `"positionId":0`, 1)
	for name, tc := range map[string]struct {
		listed  string
		side    order.Side
		changes int32
	}{
		"a long without an ID":                {unnamedLong, order.Buy, 0},
		"a long without an ID beside a short": {unnamedLong + `,` + short, order.UnknownSide, 0},
		"a short without an ID beside a long": {long + `,` + strings.Replace(unnamedLong, `"positionType":1`, `"positionType":2`, 1), order.UnknownSide, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			handler, changes := countPosts(futuresHandler(t,
				futuresRoute{method: http.MethodGet, path: "private/position/open_positions", query: "symbol=BTC_USDT", data: `[` + tc.listed + `]`},
				futuresRoute{method: http.MethodPost, path: "private/position/change_leverage", body: `{"positionId":1109973831,"leverage":5}`},
			))
			ex := testExchangeFor(t, handler, liveUnavailable)
			assert.ErrorIs(t, ex.SetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.Isolated, 5, tc.side), errInvalidFuturesID, "a position without an ID should not be guessed")
			assert.Equal(t, tc.changes, changes.Load(), "only the leverage of a long with an ID should be set")
		})
	}
	for name, listed := range map[string]string{
		"a closed one and a short":                                   closed + `,` + short,
		"a null entry, another contract's, a closed one and a short": `null,` + other + `,` + closed + `,` + short,
	} {
		t.Run("leverage of 1 on a long listed after "+name, func(t *testing.T) {
			t.Parallel()
			handler, changes := countPosts(futuresHandler(t,
				futuresRoute{method: http.MethodGet, path: "private/position/open_positions", query: "symbol=BTC_USDT", data: `[` + listed + `,` + long + `]`},
				futuresRoute{method: http.MethodPost, path: "private/position/change_leverage", body: `{"positionId":1109973831,"leverage":1}`},
			))
			ex := testExchangeFor(t, handler, liveUnavailable)
			require.NoError(t, ex.SetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.Isolated, 1, order.Buy), "SetLeverage must not error")
			assert.EqualValues(t, 1, changes.Load(), "the long's leverage should be set once")
		})
	}
	// BTC_USDT's largest leverage is more than a byte holds
	t.Run("leverage of 500 on an open long and a side without a position", func(t *testing.T) {
		t.Parallel()
		handler, changes := countPosts(futuresHandler(t,
			futuresRoute{method: http.MethodGet, path: "private/position/open_positions", query: "symbol=BTC_USDT", data: `[` + futuresOpenPositionReply + `]`},
			futuresRoute{method: http.MethodPost, path: "private/position/change_leverage", body: `{"positionId":1109973831,"leverage":500}`},
			futuresRoute{method: http.MethodPost, path: "private/position/change_leverage", body: `{"leverage":500,"openType":1,"symbol":"BTC_USDT","positionType":2}`},
		))
		ex := testExchangeFor(t, handler, liveUnavailable)
		require.NoError(t, ex.SetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.Isolated, 500, order.UnknownSide), "SetLeverage must not error")
		assert.EqualValues(t, 2, changes.Load(), "each side's leverage should be set once")
	})
	t.Run("a position held by the system", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t,
			futuresRoute{method: http.MethodGet, path: "private/position/open_positions", query: "symbol=BTC_USDT", data: `[` + strings.Replace(futuresOpenPositionReply, `"state":1`, `"state":2`, 1) + `]`},
			futuresRoute{method: http.MethodPost, path: "private/position/change_leverage", body: `{"positionId":1109973831,"leverage":5}`},
		), liveUnavailable)
		assert.NoError(t, ex.SetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.Isolated, 5, order.Buy), "SetLeverage should name the position by its ID")
	})
	t.Run("positions refused", func(t *testing.T) {
		t.Parallel()
		assertFuturesRefusalReturned(t, func(ex *Exchange) error {
			return ex.SetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.Isolated, 5, order.Buy)
		})
	})
	for i, side := range []string{"long", "short"} {
		t.Run(side+" side's change refused", func(t *testing.T) {
			t.Parallel()
			routes := []futuresRoute{
				{method: http.MethodGet, path: "private/position/open_positions", query: "symbol=BTC_USDT", data: "[]"},
				{method: http.MethodPost, path: "private/position/change_leverage", body: `{"leverage":5,"openType":1,"symbol":"BTC_USDT","positionType":1}`},
				{method: http.MethodPost, path: "private/position/change_leverage", body: `{"leverage":5,"openType":1,"symbol":"BTC_USDT","positionType":2}`},
			}[:i+2]
			routes[i+1].envelope = `"success":false,"code":510,"message":"Requests are too frequent, please try again later"`
			err := testExchangeFor(t, futuresHandler(t, routes...), liveUnavailable).SetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.Isolated, 5, order.UnknownSide)
			assert.ErrorIsf(t, err, errFuturesRequestFailed, "the refusal of the %s side's change should be returned, and no other sent after it", side)
		})
	}
}

func TestGetLeverage(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		contracts, err := ex.GetFuturesContracts(t.Context(), futuresTradablePair)
		require.NoError(t, err, "GetFuturesContracts must not error")
		require.Len(t, contracts, 1, "the contract's details must be returned")
		for _, side := range []order.Side{order.Buy, order.Sell} {
			leverage, err := ex.GetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.Isolated, side)
			require.NoErrorf(t, err, "GetLeverage must not error for the isolated %s positions", side)
			assert.GreaterOrEqualf(t, leverage, float64(contracts[0].MinLeverage), "the isolated %s leverage should not be below the contract's minimum", side)
			assert.LessOrEqualf(t, leverage, float64(contracts[0].MaxLeverage), "the isolated %s leverage should not be above the contract's maximum", side)
		}
	})

	_, err := e.GetLeverage(t.Context(), asset.Spot, spotTradablePair, margin.Isolated, order.Buy)
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset, "GetLeverage must refuse a spot pair")
	_, err = e.GetLeverage(t.Context(), asset.Futures, currency.EMPTYPAIR, margin.Isolated, order.Buy)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetLeverage must refuse an empty pair")
	t.Run("spot margin type", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.SpotIsolated, order.Buy)
		assert.ErrorIs(t, err, margin.ErrMarginTypeUnsupported, "GetLeverage should refuse a spot margin type")
	})

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/position/leverage",
		query:  "symbol=BTC_USDT",
		data: `[{"positionType":1,"openType":1,"leverage":20},{"positionType":2,"openType":1,"leverage":10},` +
			`{"positionType":1,"openType":2,"leverage":5},{"positionType":2,"openType":2,"leverage":5}]`,
	}), liveUnavailable)
	for _, tc := range []struct {
		pair       currency.Pair
		marginType margin.Type
		side       order.Side
		exp        float64
	}{
		{futuresTradablePair, margin.Isolated, order.Buy, 20},
		{futuresTradablePair, margin.Isolated, order.Short, 10},
		{futuresTradablePair, margin.Multi, order.UnknownSide, 5},
		{unformattedPair, margin.Isolated, order.Buy, 20},
	} {
		t.Run(tc.pair.String()+" "+tc.marginType.String()+" "+tc.side.String(), func(t *testing.T) {
			t.Parallel()
			leverage, err := ex.GetLeverage(t.Context(), asset.Futures, tc.pair, tc.marginType, tc.side)
			require.NoErrorf(t, err, "GetLeverage must not error for %s %s", tc.marginType, tc.side)
			assert.Equalf(t, tc.exp, leverage, "%s %s should have its own leverage", tc.marginType, tc.side)
		})
	}
	for name, venue := range map[string]*Exchange{
		"long at 20x and short at 10x": ex,
		"long at 1x and short at 20x between null entries": testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet, path: "private/position/leverage", query: "symbol=BTC_USDT",
			data: `[null,{"positionType":1,"openType":1,"leverage":1},{"positionType":2,"openType":1,"leverage":20},null]`,
		}), liveUnavailable),
	} {
		t.Run(name+" without a side", func(t *testing.T) {
			t.Parallel()
			_, err := venue.GetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.Isolated, order.UnknownSide)
			assert.ErrorIs(t, err, errInvalidLeverage, "sides of different leverage should need a side named")
			assert.ErrorContains(t, err, "name a side", "the error should ask for a side")
		})
	}

	t.Run("any side", func(t *testing.T) {
		t.Parallel()
		_, err := newUnsentTestExchange(t).GetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.Isolated, order.AnySide)
		assert.ErrorIs(t, err, order.ErrSideIsInvalid, "a side naming no direction should be refused")
	})
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		assertFuturesRefusalReturned(t, func(ex *Exchange) error {
			_, err := ex.GetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.Isolated, order.Buy)
			return err
		})
	})
	for name, tc := range map[string]struct {
		data string
		side order.Side
	}{
		"no leverage listed for the side":                  {`[{"positionType":1,"openType":1,"leverage":20}]`, order.Sell},
		"no leverage listed for the side but a null entry": {`[{"positionType":1,"openType":1,"leverage":20},null]`, order.Sell},
		"no leverage listed for the long one of two sides": {`[{"positionType":2,"openType":1,"leverage":20}]`, order.UnknownSide},
		"no leverage listed for the short one of two":      {`[{"positionType":1,"openType":1,"leverage":20}]`, order.UnknownSide},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{method: http.MethodGet, path: "private/position/leverage", query: "symbol=BTC_USDT", data: tc.data}), liveUnavailable)
			_, err := ex.GetLeverage(t.Context(), asset.Futures, futuresTradablePair, margin.Isolated, tc.side)
			assert.ErrorIs(t, err, errInvalidLeverage, "a side the venue lists no leverage for should be refused")
		})
	}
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
		assert.Equal(t, asset.Futures, summary.Asset, "the summary should be of a futures position")
		assert.Equal(t, currency.USDT, summary.Currency, "a USDT margined position should be summarised in USDT")
		assert.Equal(t, futures.Linear, summary.ContractSettlementType, "a USDT margined contract should be linear")
		assert.Contains(t, []margin.Type{margin.Isolated, margin.Multi}, summary.MarginType, "the position should be isolated or cross")
		assert.True(t, summary.CurrentSize.IsPositive(), "a long position's size should be positive")
		assert.True(t, summary.ContractSize.IsPositive(), "the contract's size should be positive")
		assert.True(t, summary.ContractMultiplier.Equal(summary.ContractSize), "the multiplier should be the contract's size")
		assert.True(t, summary.MarkPrice.IsPositive(), "the mark price should be the contract's fair price")
		notional := summary.CurrentSize.Mul(summary.ContractSize).Mul(summary.MarkPrice).InexactFloat64()
		assert.InEpsilon(t, notional, summary.NotionalSize.InexactFloat64(), 1e-9, "the notional size should be the position's value at the mark price")
		assert.True(t, summary.Leverage.GreaterThanOrEqual(decimal.NewFromInt(1)), "the leverage should be at least 1")
		assert.True(t, summary.AverageOpenPrice.IsPositive(), "the position should carry its opening price")
		if summary.MarginType == margin.Isolated {
			assert.True(t, summary.IsolatedMargin.IsPositive(), "an isolated position should carry its margin")
		} else {
			assert.True(t, summary.IsolatedMargin.IsZero(), "a cross position should carry no isolated margin")
		}
	})

	offline := futures.PositionSummaryRequest{
		Asset:                     asset.Futures,
		Pair:                      futuresTradablePair,
		UnderlyingPair:            futuresTradablePair,
		CalculateOffline:          true,
		Direction:                 order.Long,
		FreeCollateral:            decimal.NewFromInt(1000),
		TotalCollateral:           decimal.NewFromInt(1000),
		CurrentPrice:              decimal.NewFromInt(95000),
		CurrentSize:               decimal.NewFromInt(3),
		CollateralUsed:            decimal.NewFromInt(7),
		NotionalPrice:             decimal.NewFromInt(95000),
		MaxLeverageForAccount:     decimal.NewFromInt(100),
		TotalOpenPositionNotional: decimal.NewFromInt(28),
		OpeningPrice:              decimal.NewFromInt(90000),
		OpeningSize:               decimal.NewFromInt(3),
		Leverage:                  decimal.NewFromInt(4),
		TotalAccountValue:         decimal.NewFromInt(1000),
	}
	estimate := offline
	estimate.EstimatePosition, estimate.UnderlyingPair = true, currency.EMPTYPAIR
	for name, request := range map[string]*futures.PositionSummaryRequest{
		"refuses to calculate a position offline":                     &offline,
		"refuses to estimate a position offline":                      &estimate,
		"refuses to calculate a position offline from its pair alone": {Asset: asset.Futures, Pair: futuresTradablePair, CalculateOffline: true},
		"refuses to estimate a position offline from its pairs alone": {Asset: asset.Futures, Pair: futuresTradablePair, UnderlyingPair: futuresTradablePair, CalculateOffline: true, EstimatePosition: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			summary, err := newUnsentTestExchange(t).GetFuturesPositionSummary(t.Context(), request)
			assert.ErrorIs(t, err, common.ErrCannotCalculateOffline, "GetFuturesPositionSummary should refuse before anything is read")
			assert.Nil(t, summary, "no summary should be returned with the refusal")
		})
	}

	_, err := e.GetFuturesPositionSummary(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFuturesPositionSummary must refuse a nil request")
	_, err = e.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Spot, Pair: spotTradablePair})
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset, "GetFuturesPositionSummary must refuse a spot pair")
	_, err = e.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Futures})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetFuturesPositionSummary must refuse a request naming no pair")
	unformatted := new(Exchange)
	unformatted.CurrencyPairs.UseGlobalFormat = true
	_, err = unformatted.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Futures, Pair: futuresTradablePair})
	require.ErrorIs(t, err, currency.ErrPairFormatIsNil, "GetFuturesPositionSummary must refuse a pair it cannot format")

	ex := testExchangeFor(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"success":false,"code":401,"message":"Not logged in"}`))
	}, liveUnavailable)
	_, err = ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Futures, Pair: futuresTradablePair})
	require.ErrorIs(t, err, errFuturesRequestFailed, "GetFuturesPositionSummary must return a refused positions request")

	ex = testExchangeFor(t, futuresHandler(t, futuresContractsRoute, futuresUnknownContractRoute("ETH_USDT"), futuresRoute{
		method: http.MethodGet,
		path:   "private/position/open_positions",
		query:  "symbol=ETH_USDT",
		data:   "[" + strings.Replace(futuresOpenPositionReply, `"symbol":"BTC_USDT"`, `"symbol":"ETH_USDT"`, 1) + "]",
	}), liveUnavailable)
	_, err = ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Futures, Pair: currency.NewPairWithDelimiter("ETH", "USDT", currency.UnderscoreDelimiter)})
	require.ErrorIs(t, err, errFuturesRequestFailed, "GetFuturesPositionSummary must refuse a position on a contract the venue does not know")
	require.ErrorContains(t, err, "Contract does not exist", "GetFuturesPositionSummary must return why it can't read a contract's details")

	// The positions are read, then the contract's details and its fair price, the venue's mark price
	held := strings.NewReplacer(`"leverage":2,`, `"leverage":2,"marginRatio":0.0027,`, `"oim":27.444375`, `"oim":27.5`, `"updateTime":1761887133854`, `"updateTime":1761887140000`).Replace(futuresOpenPositionReply)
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

	for _, tc := range []struct {
		name, symbol, position, fairPrice string
		pair                              currency.Pair
		value, openPrice                  float64
		err                               error
	}{
		{name: "BTC_USDT value too large", symbol: "BTC_USDT", pair: futuresTradablePair, position: strings.Replace(held, `"holdVol":5,`, `"holdVol":20000,`, 1), fairPrice: "1e308", err: errPositionValueOverflow},
		{name: "BTC_USDT value too large between null entries", symbol: "BTC_USDT", pair: futuresTradablePair, position: "null," + strings.Replace(held, `"holdVol":5,`, `"holdVol":20000,`, 1) + ",null", fairPrice: "1e308", err: errPositionValueOverflow},
		{name: "BTC_USD value too large", symbol: "BTC_USD", pair: futuresInversePair, position: inverseHeld, fairPrice: "1e-308", err: errPositionValueOverflow},
		{name: "BTC_USD value too far below zero", symbol: "BTC_USD", pair: futuresInversePair, position: strings.Replace(inverseHeld, `"holdVol":5,`, `"holdVol":-5,`, 1), fairPrice: "1e-308", err: errPositionValueOverflow},
		{name: "BTC_USD price and value of many digits", symbol: "BTC_USD", pair: futuresInversePair, position: inverseHeld, fairPrice: "44761.4375", value: 0.011170329371124419, openPrice: 50000},
		{name: "an unformatted pair", symbol: "BTC_USDT", pair: unformattedPair, position: held, fairPrice: "110000", value: 55, openPrice: 109777.5},
		{name: "BTC_USDT value of all contracts held", symbol: "BTC_USDT", pair: futuresTradablePair, position: strings.Replace(held, `"holdVol":5,`, `"holdVol":5,"frozenVol":2,"closeVol":2,`, 1), fairPrice: "110000", value: 55, openPrice: 109777.5},
		{name: "BTC_USDT opening price not in full precision", symbol: "BTC_USDT", pair: futuresTradablePair, position: strings.Replace(held, `"holdAvgPrice":109777.5,`, `"holdAvgPrice":109780,`, 1), fairPrice: "110000", value: 55, openPrice: 109777.5},
		{name: "BTC_USDT opening price in full precision", symbol: "BTC_USDT", pair: futuresTradablePair, position: strings.Replace(held, `"holdAvgPrice":109777.5,`, `"holdAvgPrice":109780,"openAvgPriceFullyScale":"109777.463",`, 1), fairPrice: "110000", value: 55, openPrice: 109777.463},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			priced := testExchangeFor(t, futuresHandler(t, futuresContractsRoute, futuresRoute{
				method: http.MethodGet,
				path:   "contract/fair_price/" + tc.symbol,
				data:   `{"symbol":"` + tc.symbol + `","fairPrice":` + tc.fairPrice + `,"timestamp":1761887140000}`,
			}, futuresRoute{
				method: http.MethodGet,
				path:   "private/position/open_positions",
				query:  "symbol=" + tc.symbol,
				data:   "[" + tc.position + "]",
			}), liveUnavailable)
			summary, err := priced.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Futures, Pair: tc.pair})
			require.ErrorIs(t, err, tc.err, "GetFuturesPositionSummary must refuse only a position whose value a float64 can't hold")
			if err != nil {
				assert.Nil(t, summary, "no summary should be returned with the refusal")
				return
			}
			assert.Equal(t, decimal.MustFromFloat(tc.value), summary.NotionalSize, "the position's value should not be rounded")
			assert.Equal(t, decimal.MustFromFloat(tc.openPrice), summary.AverageOpenPrice, "the opening price should be the one in full precision, unless that is left out or zero")
		})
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
		StartDate:                 time.UnixMilli(1761887133854),
		IsolatedMargin:            decimal.MustFromFloat(27.444375),
		NotionalSize:              decimal.MustFromFloat(55),
		Leverage:                  decimal.NewFromInt(2),
		InitialMarginRequirement:  decimal.MustFromFloat(27.444375),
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
	isolatedLong := *exp

	ex = testExchangeFor(t, futuresHandler(t, futuresContractsRoute, fairPrice, futuresRoute{
		method: http.MethodGet,
		path:   "private/position/open_positions",
		query:  "symbol=BTC_USDT",
		data:   "[" + held + "," + strings.NewReplacer(`"positionType":1`, `"positionType":2`, `"openType":1`, `"openType":2`).Replace(held) + "]",
	}), liveUnavailable)
	_, err = ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Futures, Pair: futuresTradablePair})
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "both sides open must need a direction")
	summary, err = ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Futures, Pair: futuresTradablePair, Direction: order.Short})
	require.NoError(t, err, "GetFuturesPositionSummary must not error with a direction")
	exp.MarginType, exp.IsolatedMargin, exp.CurrentSize = margin.Multi, decimal.Decimal{}, decimal.MustFromFloat(-5)
	assert.Equal(t, exp, summary, "a short position's size should be negative, and a cross position's margin not isolated")

	isolatedShort := *exp
	isolatedShort.MarginType, isolatedShort.IsolatedMargin = margin.Isolated, decimal.MustFromFloat(27.444375)
	// A closed cross short, none of whose figures are the open position's
	closed := strings.NewReplacer(`"positionId":1109973831`, `"positionId":1109973830`, `"positionType":1`, `"positionType":2`, `"openType":1`, `"openType":2`,
		`"state":1`, `"state":3`, `"holdVol":5`, `"holdVol":0`, `109777.5`, `99000.5`, `55020.5`, `140000.5`, `27.5`, `31`, `27.444375`, `30`, `-0.0329`, `12.5`,
		`"leverage":2`, `"leverage":10`, `0.0027`, `0.01`, `1761887133854`, `1761880000000`, `1761887140000`, `1761883600000`, `"version":1`, `"version":2`, `-0.0039`, `0`).Replace(held)
	for name, tc := range map[string]struct {
		positions string
		exp       *futures.PositionSummary
	}{
		"isolated short": {strings.Replace(held, `"positionType":1`, `"positionType":2`, 1), &isolatedShort},
		"isolated long listed between closed positions": {closed + "," + held + "," + closed, &isolatedLong},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			venue := testExchangeFor(t, futuresHandler(t, futuresContractsRoute, fairPrice, futuresRoute{
				method: http.MethodGet,
				path:   "private/position/open_positions",
				query:  "symbol=BTC_USDT",
				data:   "[" + tc.positions + "]",
			}), liveUnavailable)
			resp, err := venue.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Futures, Pair: futuresTradablePair})
			require.NoError(t, err, "GetFuturesPositionSummary must not error")
			assert.Equal(t, tc.exp, resp, "the open position should be summarised, a short's size as negative and an isolated one's margin as isolated")
		})
	}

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
		StartDate:                 time.UnixMilli(1761887133854),
		IsolatedMargin:            decimal.MustFromFloat(0.005),
		NotionalSize:              decimal.MustFromFloat(0.0125),
		Leverage:                  decimal.NewFromInt(2),
		InitialMarginRequirement:  decimal.MustFromFloat(0.005),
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
		start := end.Add(-7 * 24 * time.Hour)
		resp, err := ex.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.Futures, Pairs: currency.Pairs{futuresTradablePair}, StartDate: start, EndDate: end})
		require.NoError(t, err, "GetFuturesPositionOrders must not error for the pair's last seven days")
		require.Len(t, resp, 1, "the pair's orders must be returned")
		assert.Equal(t, futuresTradablePair, resp[0].Pair, "the orders should be for the pair asked for")
		assert.Equal(t, asset.Futures, resp[0].Asset, "the orders should be futures orders")
		assert.Equal(t, futures.Linear, resp[0].ContractSettlementType, "a USDT margined contract should be linear")
		for i := range resp[0].Orders {
			o := &resp[0].Orders[i]
			assert.Equalf(t, asset.Futures, o.AssetType, "order %s should be a futures order", o.OrderID)
			assert.Truef(t, o.Pair.Equal(futuresTradablePair), "order %s should be on the pair asked for", o.OrderID)
			assert.Containsf(t, []order.Status{order.Filled, order.Cancelled, order.PartiallyCancelled, order.Rejected}, o.Status, "order %s should be finished", o.OrderID)
			// The venue doesn't document which of an order's times the window bounds, so each check holds for either
			assert.Falsef(t, o.Date.After(end.Add(time.Minute)), "order %s should have been placed before the call", o.OrderID)
			assert.Falsef(t, o.LastUpdated.Before(start), "order %s should have been updated within the window", o.OrderID)
		}
	})

	_, err := e.GetFuturesPositionOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFuturesPositionOrders must refuse a nil request")
	_, err = e.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.Spot})
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset, "GetFuturesPositionOrders must refuse a spot request")
	_, err = e.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.Futures})
	require.ErrorIs(t, err, currency.ErrCurrencyPairsEmpty, "GetFuturesPositionOrders must refuse a request naming no pair")
	start := time.UnixMilli(1761850000000)
	_, err = e.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.Futures, Pairs: currency.Pairs{futuresTradablePair}, StartDate: start, EndDate: start.Add(-time.Hour)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetFuturesPositionOrders must refuse a window ending before it starts")
	t.Run("no window", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.Futures, Pairs: currency.Pairs{futuresTradablePair}})
		assert.ErrorIs(t, err, common.ErrDateUnset, "GetFuturesPositionOrders should refuse a request without a window")
	})

	delisted := currency.NewPairWithDelimiter("ETH", "USDT", currency.UnderscoreDelimiter)
	const window = "end_time=1761936400000&page_num=1&page_size=100&start_time=1761850000000&states=3%2C4%2C5&symbol="
	history := []futuresRoute{
		futuresContractsRoute,
		{method: http.MethodGet, path: "private/order/list/history_orders", query: window + "BTC_USD", data: "[]"},
		{method: http.MethodGet, path: "private/order/list/history_orders", query: window + "BTC_USDT", data: "[" + futuresFilledOrderReply + "]"},
		{method: http.MethodGet, path: "private/order/list/history_orders", query: window + "ETH_USDT", data: "[]"},
	}
	req := &futures.PositionsRequest{Asset: asset.Futures, Pairs: currency.Pairs{futuresInversePair, futuresTradablePair, delisted}, StartDate: start, EndDate: start.Add(24 * time.Hour)}
	t.Run("contracts asked for together, one delisted", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, append(history, futuresDelistedETHRoute)...), liveUnavailable)
		resp, err := ex.GetFuturesPositionOrders(t.Context(), req)
		require.NoError(t, err, "GetFuturesPositionOrders must not error")
		exp := []futures.PositionResponse{
			{Pair: futuresInversePair, Asset: asset.Futures, ContractSettlementType: futures.Inverse, Orders: []order.Detail{}},
			{Pair: futuresTradablePair, Asset: asset.Futures, ContractSettlementType: futures.Linear, Orders: []order.Detail{*futuresFilledOrderDetail(ex.Name)}},
			{Pair: delisted, Asset: asset.Futures, ContractSettlementType: futures.Linear, Orders: []order.Detail{}},
		}
		assert.Equal(t, exp, resp, "each contract's orders should be mapped")
	})
	t.Run("a market buy and a limit sell", func(t *testing.T) {
		t.Parallel()
		closing := strings.NewReplacer(`"orderId":"739106551624717312"`, `"orderId":"739106551624717313"`, `"side":1`, `"side":4`, `"orderType":5`, `"orderType":1`).Replace(futuresFilledOrderReply)
		ex := testExchangeFor(t, futuresHandler(t, futuresContractsRoute, futuresRoute{
			method: http.MethodGet, path: "private/order/list/history_orders", query: window + "BTC_USDT", data: "[" + futuresFilledOrderReply + "," + closing + "]",
		}), liveUnavailable)
		resp, err := ex.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.Futures, Pairs: currency.Pairs{unformattedPair}, StartDate: req.StartDate, EndDate: req.EndDate})
		require.NoError(t, err, "GetFuturesPositionOrders must not error")
		require.Len(t, resp, 1, "the contract's orders must be returned")
		assert.Equal(t, unformattedPair, resp[0].Pair, "the orders should be under the pair asked for, as it was given")
		closed := futuresFilledOrderDetail(ex.Name)
		closed.OrderID, closed.Side, closed.ReduceOnly, closed.Type, closed.TimeInForce = "739106551624717313", order.Sell, true, order.Limit, order.GoodTillCancel
		assert.Equal(t, []order.Detail{*futuresFilledOrderDetail(ex.Name), *closed}, resp[0].Orders, "orders of either side and of any type should be returned")
	})
	const unknown = `"success":false,"code":1001,"message":"Contract does not exist"`
	unread := slices.Clone(history)
	unread[2].data, unread[2].envelope = "", unknown
	for name, tc := range map[string]struct {
		routes []futuresRoute
		pairs  currency.Pairs
	}{
		"the last contract's details":  {append(history, futuresUnknownContractRoute("ETH_USDT")), req.Pairs},
		"the first contract's details": {append(history, futuresUnknownContractRoute("ETH_USDT")), currency.Pairs{delisted, futuresInversePair, futuresTradablePair}},
		"the second contract's orders": {append(unread, futuresDelistedETHRoute), req.Pairs},
	} {
		t.Run(name+" refused by the venue", func(t *testing.T) {
			t.Parallel()
			resp, err := testExchangeFor(t, futuresHandler(t, tc.routes...), liveUnavailable).GetFuturesPositionOrders(t.Context(),
				&futures.PositionsRequest{Asset: asset.Futures, Pairs: tc.pairs, StartDate: req.StartDate, EndDate: req.EndDate})
			require.ErrorIsf(t, err, errFuturesRequestFailed, "GetFuturesPositionOrders must refuse a request when it can't read %s", name)
			assert.ErrorContains(t, err, "Contract does not exist", "GetFuturesPositionOrders should return why it can't read them")
			assert.Nil(t, resp, "no orders should be returned with an error")
		})
	}
	for name, tc := range map[string]struct {
		pair  currency.Pair
		cost  float64
		asset currency.Code
	}{
		"a linear contract":   {futuresTradablePair, 54.88875, currency.USDT},
		"an inverse contract": {futuresInversePair, 500, currency.USD},
	} {
		t.Run(name+" whose details the venue refuses once", func(t *testing.T) {
			t.Parallel()
			ex := newContractRefusingTestExchange(t, 1, futuresHandler(t, futuresContractsRoute, futuresRoute{
				method: http.MethodGet,
				path:   "private/order/list/history_orders",
				query:  window + tc.pair.String(),
				data:   "[" + strings.Replace(futuresFilledOrderReply, "BTC_USDT", tc.pair.String(), 1) + "]",
			}))
			exp := futuresFilledOrderDetail(ex.Name)
			exp.Pair, exp.Cost, exp.CostAsset = tc.pair, tc.cost, tc.asset
			resp, err := ex.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.Futures, Pairs: currency.Pairs{tc.pair}, StartDate: start, EndDate: start.Add(24 * time.Hour)})
			require.NoError(t, err, "GetFuturesPositionOrders must not error")
			require.Len(t, resp, 1, "the contract's orders must be returned")
			assert.Equal(t, []order.Detail{*exp}, resp[0].Orders, "the details read for the contract should give its order a cost")
		})
	}

	testWindowBefore1970Refused(t, asset.Futures.String(), func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetFuturesPositionOrders(ctx, &futures.PositionsRequest{Asset: asset.Futures, Pairs: currency.Pairs{futuresTradablePair}, StartDate: start, EndDate: end})
		return err
	})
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
	require.ErrorIs(t, err, common.ErrNilPointer, "ChangePositionMargin must refuse a nil request")
	_, err = e.ChangePositionMargin(t.Context(), &margin.PositionChangeRequest{Asset: asset.Spot, Pair: spotTradablePair})
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset, "ChangePositionMargin must refuse a spot pair")
	_, err = e.ChangePositionMargin(t.Context(), &margin.PositionChangeRequest{Asset: asset.Futures})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "ChangePositionMargin must refuse a request naming no pair")
	_, err = e.ChangePositionMargin(t.Context(), &margin.PositionChangeRequest{Asset: asset.Futures, Pair: futuresTradablePair, MarginType: margin.Multi, NewAllocatedMargin: 1})
	require.ErrorIs(t, err, margin.ErrMarginTypeUnsupported, "ChangePositionMargin must refuse the cross margin type")
	_, err = e.ChangePositionMargin(t.Context(), &margin.PositionChangeRequest{Asset: asset.Futures, Pair: futuresTradablePair, MarginType: margin.Isolated})
	require.ErrorIs(t, err, margin.ErrNewAllocatedMarginRequired, "ChangePositionMargin must refuse a request without a new margin")
	t.Run("negative margin", func(t *testing.T) {
		t.Parallel()
		_, err := newUnsentTestExchange(t).ChangePositionMargin(t.Context(), &margin.PositionChangeRequest{Asset: asset.Futures, Pair: futuresTradablePair, MarginType: margin.Isolated, NewAllocatedMargin: -1})
		assert.ErrorIs(t, err, margin.ErrNewAllocatedMarginRequired, "ChangePositionMargin should refuse a negative margin")
	})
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
	// A position whose margin has been changed can have an im other than its oim, the margin it opened with
	adjusted := strings.Replace(futuresOpenPositionReply, `"im":27.444375`, `"im":28.5`, 1)
	bothSides := futuresOpenPositionReply + "," + strings.NewReplacer(`"positionId":1109973831`, `"positionId":1109973832`, `"positionType":1`, `"positionType":2`).Replace(futuresOpenPositionReply)
	largerShort := futuresOpenPositionReply + "," + strings.NewReplacer(`"positionId":1109973831`, `"positionId":1109973832`, `"positionType":1`, `"positionType":2`, `"im":27.444375`, `"im":40`).Replace(futuresOpenPositionReply) +
		"," + strings.NewReplacer(`"positionId":1109973831`, `"positionId":1109973833`, `"BTC_USDT"`, `"ETH_USDT"`).Replace(futuresOpenPositionReply)
	cross := strings.NewReplacer(`"positionId":1109973831`, `"positionId":1109973834`, `"openType":1`, `"openType":2`).Replace(futuresOpenPositionReply)
	for name, tc := range map[string]struct {
		pair       currency.Pair
		newMargin  float64
		marginSide string
		position   string
		body       string
		refusals   map[string]string
		err        error
		allocated  float64
	}{
		"add":                  {newMargin: 30, position: futuresOpenPositionReply, body: add, allocated: 30},
		"unformatted pair":     {pair: unformattedPair, newMargin: 30, position: futuresOpenPositionReply, body: add, allocated: 30},
		"adjusted, add 0.5":    {newMargin: 29, position: adjusted, body: `{"positionId":1109973831,"amount":0.5,"type":"ADD"}`, allocated: 29},
		"adjusted, take 0.5":   {newMargin: 28, position: adjusted, body: `{"positionId":1109973831,"amount":0.5,"type":"SUB"}`, allocated: 28},
		"adjusted, unchanged":  {newMargin: 28.5, position: adjusted, allocated: 28.5},
		"subtract":             {newMargin: 25, position: futuresOpenPositionReply, body: `{"positionId":1109973831,"amount":2.444375,"type":"SUB"}`, allocated: 25},
		"unchanged":            {newMargin: 27.444375, position: futuresOpenPositionReply, allocated: 27.444375},
		"within float64 error": {newMargin: math.Nextafter(27.444375, 30), position: futuresOpenPositionReply, allocated: 27.444375},
		"buy side":             {newMargin: 30, marginSide: "Buy", position: futuresOpenPositionReply, body: add, allocated: 30},
		"long side":            {newMargin: 30, marginSide: "LONG", position: futuresOpenPositionReply, body: add, allocated: 30},
		"short side":           {newMargin: 30, marginSide: "short", position: futuresOpenPositionReply, err: futures.ErrNoPositionsFound},
		"misspelt side":        {newMargin: 30, marginSide: "shrot", err: order.ErrSideIsInvalid},
		"both open, short":     {newMargin: 30, marginSide: "short", position: bothSides, body: addShort, allocated: 30},
		"both open, short of a larger margin": {
			newMargin: 30, marginSide: "short", position: largerShort, body: `{"positionId":1109973832,"amount":10,"type":"SUB"}`, allocated: 30,
		},
		"both open, short of a larger margin unchanged": {
			newMargin: 40, marginSide: "short", position: largerShort, allocated: 40,
		},
		"both open, sell":     {newMargin: 30, marginSide: "Sell", position: bothSides, body: addShort, allocated: 30},
		"both open, buy":      {newMargin: 30, marginSide: "buy", position: bothSides, body: add, allocated: 30},
		"both open, no side":  {newMargin: 30, position: bothSides, err: order.ErrSideIsInvalid},
		"both open, any side": {newMargin: 30, marginSide: "any", position: bothSides, err: order.ErrSideIsInvalid},
		"position without id": {newMargin: 30, position: strings.Replace(futuresOpenPositionReply, `"positionId":1109973831`, `"positionId":0`, 1), err: errInvalidFuturesID},
		"cross position":      {newMargin: 30, position: strings.Replace(futuresOpenPositionReply, `"openType":1`, `"openType":2`, 1), err: futures.ErrNoPositionsFound},
		"isolated position between cross ones": {
			newMargin: 30, position: cross + "," + futuresOpenPositionReply + "," + cross, body: add, allocated: 30,
		},
		"null position":     {newMargin: 30, position: "null," + futuresOpenPositionReply, body: add, allocated: 30},
		"positions refused": {newMargin: 30, refusals: map[string]string{"private/position/open_positions": notLoggedIn}, err: errFuturesRequestFailed},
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
				Pair:               cmp.Or(tc.pair, futuresTradablePair),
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
			exp := &margin.PositionChangeResponse{Exchange: ex.Name, Pair: cmp.Or(tc.pair, futuresTradablePair), Asset: asset.Futures, AllocatedMargin: tc.allocated, MarginType: margin.Isolated}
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
					method:   http.MethodGet,
					path:     "contract/kline/BTC_USDT",
					anyQuery: true,
					data:     `{"time":[1792800000,1792803600],"open":[1],"close":[1,2],"high":[1,2],"low":[1,2],"vol":[1,2],"amount":[1,2]}`,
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
				candles := futuresHandler(t, futuresRoute{method: http.MethodGet, path: "contract/kline/BTC_USDT", anyQuery: true, data: "null"})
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

// testWrapperLiveCandlePages checks, when built with -tags mock_test_off, that the venue's hourly candles of futuresWindow
// read in pages of four are the candles one request returns, an hour apart from the window's start and plausible
func testWrapperLiveCandlePages(t *testing.T, pair currency.Pair, a asset.Item) {
	t.Helper()
	if mockTests {
		t.Skip("live cases run only with -tags mock_test_off")
	}
	// An exchange of its own, so that the shared one's page size is left as it is
	ex := newIsolatedTestExchange(t)
	start, end := futuresWindow()
	whole, err := ex.GetHistoricCandles(t.Context(), pair, a, kline.OneHour, start, end)
	require.NoError(t, err, "GetHistoricCandles must not error")
	ex.Features.Enabled.Kline.GlobalResultLimit = 4
	result, err := ex.GetHistoricCandlesExtended(t.Context(), pair, a, kline.OneHour, start, end)
	require.NoError(t, err, "GetHistoricCandlesExtended must request each page of the window")
	assert.Equal(t, whole, result, "the pages should hold the candles one request returns")
	require.Len(t, result.Candles, 6, "each of the window's six hours must have its candle")
	assertWrapperLiveCandles(t, result, pair, a, kline.OneHour, start, end)
}

func TestGetHistoricCandlesExtendedFuturesPages(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		testWrapperLiveCandlePages(t, futuresTradablePair, asset.Futures)
	})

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
	// contracts converts a volume in contracts of 0.0001 BTC to BTC, as the wrapper does
	contracts := func(volume float64) float64 { return volume * 0.0001 }
	candles := []kline.Candle{
		{Time: time.Unix(1792800000, 0), Open: 81159.9, High: 81188.2, Low: 80574.2, Close: 80588.3, Volume: contracts(16499022)},
		{Time: time.Unix(1792803600, 0), Open: 80588.3, High: 80935, Low: 80586.4, Close: 80898.9, Volume: contracts(10006081)},
		{Time: time.Unix(1792807200, 0), Open: 80898.9, High: 80965, Low: 80801.5, Close: 80963.4, Volume: contracts(4030439)},
		{Time: time.Unix(1792810800, 0), Open: 80963.4, High: 81068.6, Low: 80811, Close: 80943.9, Volume: contracts(5675471)},
		{Time: time.Unix(1792814400, 0), Open: 80943.9, High: 81069.4, Low: 80812, Close: 80857.2, Volume: contracts(5345322)},
		{Time: time.Unix(1792818000, 0), Open: 80857.2, High: 80859.8, Low: 80681.7, Close: 80732.4, Volume: contracts(7363386)},
	}
	// candlesFrom returns the window's candles with the hours before first padded as empty candles
	candlesFrom := func(first int) *kline.Item {
		item := &kline.Item{Exchange: "MEXC", Pair: futuresTradablePair, Asset: asset.Futures, Interval: kline.OneHour, Candles: slices.Clone(candles)}
		for i := range first {
			item.Candles[i] = kline.Candle{Time: candles[i].Time.UTC()}
		}
		return item
	}
	ex := testExchangeFor(t, futuresHandler(t, futuresContractsRoute, firstPage, lastPage), liveUnavailable)
	ex.Features.Enabled.Kline.GlobalResultLimit = 4
	start, end := futuresWindow()
	result, err := ex.GetHistoricCandlesExtended(t.Context(), futuresTradablePair, asset.Futures, kline.OneHour, start, end)
	require.NoError(t, err, "GetHistoricCandlesExtended must request each page of the window")
	assert.Equal(t, candlesFrom(0), result, "GetHistoricCandlesExtended should return the candles of every page")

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
	assert.Equal(t, candlesFrom(4), result, "GetHistoricCandlesExtended should return a later page's candles after a page without any")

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
	assert.Equal(t, candlesFrom(2), result, "GetHistoricCandlesExtended should return a short page's candles and a later page's")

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
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		testWrapperLiveCandlePages(t, spotTradablePair, asset.Spot)
	})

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
	exp := &kline.Item{Exchange: "MEXC", Pair: spotTradablePair, Asset: asset.Spot, Interval: kline.OneHour, Candles: []kline.Candle{
		{Time: time.UnixMilli(1792800000000), Open: 81191.74, High: 81212.9, Low: 80620, Close: 80630, Volume: 147.64025561},
		{Time: time.UnixMilli(1792803600000), Open: 80630, High: 80953, Low: 80630, Close: 80933.23, Volume: 80.673352},
		{Time: time.UnixMilli(1792807200000), Open: 80933.23, High: 80983.04, Low: 80850, Close: 80983.04, Volume: 49.38711222},
		{Time: time.UnixMilli(1792810800000), Open: 80983.04, High: 81085.32, Low: 80850, Close: 80969.06, Volume: 111.40396556},
		{Time: time.UnixMilli(1792814400000), Open: 80969.06, High: 81080.49, Low: 80843.25, Close: 80876.59, Volume: 111.92291902},
		{Time: time.UnixMilli(1792818000000), Open: 80876.59, High: 80889.6, Low: 80735.77, Close: 80769.99, Volume: 227.05720215},
	}}
	start, end := futuresWindow()
	result, err := ex.GetHistoricCandles(t.Context(), spotTradablePair, asset.Spot, kline.OneHour, start, end)
	require.NoError(t, err, "GetHistoricCandles must not error")
	assert.Equal(t, exp, result, "GetHistoricCandles should return the window's candles from one request")
	ex.Features.Enabled.Kline.GlobalResultLimit = 4
	result, err = ex.GetHistoricCandlesExtended(t.Context(), spotTradablePair, asset.Spot, kline.OneHour, start, end)
	require.NoError(t, err, "GetHistoricCandlesExtended must request each spot page of the window")
	assert.Equal(t, exp, result, "GetHistoricCandlesExtended should return the candles of every spot page")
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
	for _, tc := range []struct {
		name string
		req  *withdraw.Request
		exp  string
	}{
		{
			name: "a request without an amount, currency or address",
			req:  &withdraw.Request{Exchange: "MEXC", Type: withdraw.Crypto},
			exp:  withdraw.ErrStrAmountMustBeGreaterThanZero + ", " + withdraw.ErrStrNoCurrencySet + ", " + withdraw.ErrStrAddressNotSet,
		},
		{
			name: "a negative amount",
			req: &withdraw.Request{
				Exchange: "MEXC",
				Currency: currency.BTC,
				Amount:   -0.1,
				Type:     withdraw.Crypto,
				Crypto:   withdraw.CryptoRequest{Address: core.BitcoinDonationAddress, Chain: "BTC"},
			},
			exp: withdraw.ErrStrAmountMustBeGreaterThanZero,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := newUnsentTestExchange(t).WithdrawCryptocurrencyFunds(t.Context(), tc.req)
			assert.EqualError(t, err, tc.exp, "WithdrawCryptocurrencyFunds should refuse the request before sending it")
		})
	}

	t.Run("a withdrawal MEXC refuses", func(t *testing.T) {
		t.Parallel()
		assertSpotRefusalReturned(t, func(ex *Exchange) error {
			resp, err := ex.WithdrawCryptocurrencyFunds(t.Context(), &withdraw.Request{
				Exchange: ex.Name,
				Currency: currency.USDT,
				Amount:   12.5,
				Type:     withdraw.Crypto,
				Crypto:   withdraw.CryptoRequest{Address: "TXYZ", Chain: "TRX"},
			})
			assert.Nil(t, resp, "no withdrawal should be returned")
			return err
		})
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		// A coin the venue doesn't list can't move funds, whatever the account's balances and address list
		_, err := ex.WithdrawCryptocurrencyFunds(t.Context(), &withdraw.Request{
			Exchange: ex.Name,
			Currency: currency.NewCode("NOPE"),
			Amount:   1,
			Type:     withdraw.Crypto,
			Crypto:   withdraw.CryptoRequest{Address: core.BitcoinDonationAddress, Chain: "BTC"},
		})
		skipIfAccountCannot(t, err)
		assert.ErrorContains(t, err, `"code":10232,"msg":"currency does not exist"`, "the venue should refuse a coin it doesn't list")
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodPost,
		path:   "capital/withdraw",
		params: url.Values{
			"coin":            {"USDT"},
			"address":         {"TXYZ"},
			"amount":          {"12.5"},
			"netWork":         {"TRX"},
			"memo":            {"42"},
			"withdrawOrderId": {"w1"},
			"remark":          {"rent"},
		},
		reply: `{"id":"7213fea8e94b4a5593d507237e5a555b"}`,
	}), liveUnavailable)
	result, err := ex.WithdrawCryptocurrencyFunds(t.Context(), &withdraw.Request{
		Exchange:      ex.Name,
		Currency:      currency.USDT,
		Amount:        12.5,
		Type:          withdraw.Crypto,
		ClientOrderID: "w1",
		Description:   "rent",
		Crypto:        withdraw.CryptoRequest{Address: "TXYZ", AddressTag: "42", Chain: "TRX"},
	})
	require.NoError(t, err, "WithdrawCryptocurrencyFunds must send the request's fields and no other, neither a contract address nor the legacy network parameter")
	assert.Equal(t, &withdraw.ExchangeResponse{ID: "7213fea8e94b4a5593d507237e5a555b"}, result, "WithdrawCryptocurrencyFunds should return the withdrawal id the venue returned")
}

// TestGetAvailableTransferChains lists a currency's withdraw networks by their netWork value, the one
// the withdraw endpoint takes, rather than the display name in network.
func TestGetAvailableTransferChains(t *testing.T) {
	t.Parallel()
	t.Run("an empty currency is refused", func(t *testing.T) {
		t.Parallel()
		_, err := newUnsentTestExchange(t).GetAvailableTransferChains(t.Context(), currency.EMPTYCODE)
		assert.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetAvailableTransferChains should refuse an empty currency")
	})
	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		assertSpotRefusalReturned(t, func(ex *Exchange) error {
			_, err := ex.GetAvailableTransferChains(t.Context(), currency.USDT)
			return err
		})
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		chains, err := ex.GetAvailableTransferChains(t.Context(), currency.USDT)
		require.NoError(t, err, "GetAvailableTransferChains must not error")
		assert.Contains(t, chains, "TRX", "USDT should be withdrawable over Tron as TRX")
		for _, chain := range chains {
			assert.NotEmpty(t, chain, "a chain should name its network")
			assert.NotContains(t, chain, "(", "a chain should be the netWork identifier, not the display name")
		}

		chains, err = ex.GetAvailableTransferChains(t.Context(), currency.NewCode("NOPE"))
		require.NoError(t, err, "GetAvailableTransferChains must not error for an unlisted coin")
		assert.Empty(t, chains, "an unlisted coin should have no chains")
	})

	const docsReply = `[{"coin":"CATCHOLD","name":"SpaceCatch","networkList":[{"coin":"CATCHOLD",` +
		`"depositDesc":"Deposit is prohibited (forced deposit may result in asset loss)","depositEnable":false,"minConfirm":3360,` +
		`"depositPreConfirms":120,"name":"SpaceCatch","network":"Arbitrum One(ARB)","withdrawEnable":true,"withdrawFee":"0",` +
		`"withdrawIntegerMultiple":"18","withdrawMax":"100000","withdrawMin":"1","sameAddress":false,` +
		`"contract":"0xf0a479C9c3378638EC603b8B6B0d75903902550B","withdrawTips":null,"depositTips":null,"netWork":"ARB"}]},` +
		`{"coin":"BBC","name":"ByByeCar","networkList":[{"coin":"BBC",` +
		`"depositDesc":"Deposit is prohibited (forced deposit may result in asset loss)","depositEnable":false,"minConfirm":20,` +
		`"depositPreConfirms":2,"name":"ByByeCar","network":"Tron(TRC20)","withdrawEnable":true,"withdrawFee":"0",` +
		`"withdrawIntegerMultiple":"18","withdrawMax":"200000","withdrawMin":"1","sameAddress":false,` +
		`"contract":"TRrkeSxEypfiTn7gU3Gg3tP756cEhK493b","withdrawTips":"","depositTips":"","netWork":"TRX"}]}]`
	// sharedPrefixReply lists a coin whose code extends USDT's, and a network without a netWork value
	const sharedPrefixReply = `[{"coin":"USDT","name":"TetherUS","networkList":[` +
		`{"coin":"USDT","network":"Tron(TRC20)","netWork":"TRX"},{"coin":"USDT","network":"Ethereum(ERC20)","netWork":"ETH"},` +
		`{"coin":"USDT","network":"Omni"}]},` +
		`{"coin":"USDTX","name":"Other","networkList":[{"coin":"USDTX","network":"BNB Smart Chain(BEP20)","netWork":"BSC"}]}]`
	for _, tc := range []struct {
		name  string
		reply string
		coin  currency.Code
		exp   []string
	}{
		{name: "the docs example's Tron coin", reply: docsReply, coin: currency.NewCode("bbc"), exp: []string{"TRX"}},
		{name: "the docs example's Arbitrum coin", reply: docsReply, coin: currency.NewCode("CATCHOLD"), exp: []string{"ARB"}},
		{name: "a coin whose code another extends", reply: sharedPrefixReply, coin: currency.NewCode("usdt"), exp: []string{"TRX", "ETH"}},
		{name: "an unlisted coin", reply: docsReply, coin: currency.NewCode("NOPE")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, spotHandler(t, spotRoute{method: http.MethodGet, path: "capital/config/getall", reply: tc.reply}), liveUnavailable)
			chains, err := ex.GetAvailableTransferChains(t.Context(), tc.coin)
			require.NoError(t, err, "GetAvailableTransferChains must not error")
			assert.Equal(t, tc.exp, chains, "the chains should be the netWork values of the matching coin only")
		})
	}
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
		{"filled market order", &OrderDetail{ExecutedQuantity: 32.69, CumulativeQuoteQuantity: 5.72522853}, 0.175137},
		{"partial fill", &OrderDetail{ExecutedQuantity: 2, CumulativeQuoteQuantity: 0.34}, 0.17},
		{"unfilled order", &OrderDetail{ExecutedQuantity: 0, CumulativeQuoteQuantity: 0}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.InDelta(t, tc.want, averageExecutedPrice(tc.o), 1e-6, "averageExecutedPrice should return the quote quantity over the executed quantity")
		})
	}
}

// TestCandlesFromCandlestick asserts a candle is stamped with its open time, not its close time. The
// exchange sends [openTime, o, h, l, c, volume, closeTime, quoteVolume]; stamping the candle with the
// close time shifted every candle forward by one interval.
func TestCandlesFromCandlestick(t *testing.T) {
	t.Parallel()
	var c CandlestickData
	require.NoError(t, json.Unmarshal([]byte(`[1767056100000,"87231.15","87269.54","87231.12","87250.54","17.48934453",1767056400000,"1525897.53"]`), &c), "Unmarshal must not error")
	exp := []kline.Candle{{Time: time.UnixMilli(1767056100000), Open: 87231.15, High: 87269.54, Low: 87231.12, Close: 87250.54, Volume: 17.48934453}}
	assert.Equal(t, exp, candlesFromCandlestick([]*CandlestickData{&c}), "candlesFromCandlestick should stamp the candle with its open time and keep the base volume")
}

func TestFuturesCandles(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, livePublic)
		start, end := futuresWindow()
		candles, err := ex.futuresCandles(t.Context(), futuresTradablePair, kline.OneHour, start, end)
		require.NoError(t, err, "futuresCandles must not error")
		require.Len(t, candles, 6, "each of the window's six hours must have its candle")
		item := &kline.Item{Pair: futuresTradablePair, Asset: asset.Futures, Interval: kline.OneHour, Candles: candles}
		assertWrapperLiveCandles(t, item, futuresTradablePair, asset.Futures, kline.OneHour, start, end)
	})

	start, end := futuresWindow()
	// The venue reads the end as the last candle's open time, in seconds, so the window's exclusive end is sent a second
	// early, and its start as it is
	const query = "end=1792821599&interval=Min60&start=1792800000"
	// A linear contract's volume is its contracts times their size, and an inverse contract's is its turnover
	for _, tc := range []struct {
		pair currency.Pair
		exp  []kline.Candle
	}{
		{
			pair: futuresTradablePair,
			exp: []kline.Candle{
				{Time: time.Unix(1792800000, 0), Open: 81159.9, High: 81188.2, Low: 80574.2, Close: 80588.3, Volume: 1649.9022},
				{Time: time.Unix(1792803600, 0), Open: 80588.3, High: 80935, Low: 80586.4, Close: 80898.9, Volume: 1000.6081},
				{Time: time.Unix(1792807200, 0), Open: 80898.9, High: 80965, Low: 80801.5, Close: 80963.4, Volume: 403.0439},
				{Time: time.Unix(1792810800, 0), Open: 80963.4, High: 81068.6, Low: 80811, Close: 80943.9, Volume: 567.5471},
				{Time: time.Unix(1792814400, 0), Open: 80943.9, High: 81069.4, Low: 80812, Close: 80857.2, Volume: 534.5322},
				{Time: time.Unix(1792818000, 0), Open: 80857.2, High: 80859.8, Low: 80681.7, Close: 80732.4, Volume: 736.3386},
			},
		},
		{pair: futuresInversePair, exp: futuresInverseCandles().Candles},
	} {
		t.Run(tc.pair.String(), func(t *testing.T) {
			t.Parallel()
			path := "contract/kline/" + tc.pair.String()
			ex := testExchangeFor(t, futuresHandler(t, futuresContractsRoute, futuresRoute{
				method: http.MethodGet,
				path:   path,
				query:  query,
				data:   recordedData(t, "/api/v1/"+path, query),
			}), liveUnavailable)
			candles, err := ex.futuresCandles(t.Context(), tc.pair, kline.OneHour, start, end)
			require.NoError(t, err, "futuresCandles must not error")
			assert.Equal(t, tc.exp, candles, "the recorded candles should be stamped with their open times, their volumes in the base currency")
		})
	}

	t.Run("another interval", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresContractsRoute, futuresRoute{
			method: http.MethodGet,
			path:   "contract/kline/BTC_USD",
			query:  "end=1792801799&interval=Min15&start=1792800000",
			data:   `{"time":[1792800000,1792800900],"open":[81160,81002.5],"close":[81002.5,80950],"high":[81188,81010.5],"low":[80990.5,80940],"vol":[45210,38830],"amount":[55.7041,47.9365]}`,
		}), liveUnavailable)
		candles, err := ex.futuresCandles(t.Context(), futuresInversePair, kline.FifteenMin, start, start.Add(30*time.Minute))
		require.NoError(t, err, "futuresCandles must not error")
		assert.Equal(t, []kline.Candle{
			{Time: time.Unix(1792800000, 0), Open: 81160, High: 81188, Low: 80990.5, Close: 81002.5, Volume: 55.7041},
			{Time: time.Unix(1792800900, 0), Open: 81002.5, High: 81010.5, Low: 80940, Close: 80950, Volume: 47.9365},
		}, candles, "the candles of the interval asked for should be read")
	})

	t.Run("an interval longer than an hour, on a contract settled in USDC", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "contract/kline/BTC_USDC",
			query:  "end=1792828799&interval=Hour4&start=1792800000",
			data: `{"time":[1792800000,1792814400],"open":[81059.9,80860.2],"close":[80860.2,80611.6],"high":[81089.9,80974.2],` +
				`"low":[80490.0,80558.3],"vol":[310335.0,192609.0],"amount":[2505419.20428,1553773.70784],"realOpen":[81063.4,80850.1],` +
				`"realClose":[80860.2,80611.6],"realHigh":[81089.9,80974.2],"realLow":[80490.0,80558.3]}`,
		}), liveUnavailable)
		ex.storeFuturesContracts([]*FuturesContractResponse{{Symbol: "BTC_USDC", BaseCoin: currency.BTC, QuoteCoin: currency.USDC, SettleCoin: currency.USDC, ContractSize: 0.0001}})
		pair := currency.NewPairWithDelimiter("BTC", "USDC", currency.UnderscoreDelimiter)
		candles, err := ex.futuresCandles(t.Context(), pair, kline.FourHour, start, start.Add(8*time.Hour))
		require.NoError(t, err, "futuresCandles must not error")
		assert.Equal(t, []kline.Candle{
			{Time: time.Unix(1792800000, 0), Open: 81059.9, High: 81089.9, Low: 80490, Close: 80860.2, Volume: 31.0335},
			{Time: time.Unix(1792814400, 0), Open: 80860.2, High: 80974.2, Low: 80558.3, Close: 80611.6, Volume: 19.2609},
		}, candles, "the candles of the interval asked for should be read, a linear contract's volume its contracts times their size")
	})

	t.Run("other windows and contracts", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name     string
			pair     currency.Pair
			interval kline.Interval
			end      time.Time
			contract *FuturesContractResponse
			query    string
			data     string
			exp      []kline.Candle
		}{
			{
				name: "a window ending between candles", pair: futuresInversePair, interval: kline.FifteenMin, end: start.Add(50 * time.Minute),
				query: "end=1792802999&interval=Min15&start=1792800000",
				data: `{"time":[1792800000,1792800900,1792801800,1792802700],"open":[81160,81002.5,80950,80921],"close":[81002.5,80950,80921,80987.5],` +
					`"high":[81188,81010.5,80966,80999],"low":[80990.5,80940,80910.5,80915],"vol":[45210,38830,29750,33120],"amount":[55.7041,47.9365,36.7518,40.9011]}`,
				exp: []kline.Candle{
					{Time: time.Unix(1792800000, 0), Open: 81160, High: 81188, Low: 80990.5, Close: 81002.5, Volume: 55.7041},
					{Time: time.Unix(1792800900, 0), Open: 81002.5, High: 81010.5, Low: 80940, Close: 80950, Volume: 47.9365},
					{Time: time.Unix(1792801800, 0), Open: 80950, High: 80966, Low: 80910.5, Close: 80921, Volume: 36.7518},
					{Time: time.Unix(1792802700, 0), Open: 80921, High: 80999, Low: 80915, Close: 80987.5, Volume: 40.9011},
				},
			},
			{
				name: "an hour without trades", pair: futuresTradablePair, interval: kline.OneHour, end: start.Add(2 * time.Hour),
				query: "end=1792807199&interval=Min60&start=1792800000",
				data: `{"time":[1792800000,1792803600],"open":[81159.9,80588.3],"close":[80588.3,80588.3],"high":[81188.2,80588.3],"low":[80574.2,80588.3],` +
					`"vol":[16499022,0],"amount":[133289374.01748,0]}`,
				exp: []kline.Candle{
					{Time: time.Unix(1792800000, 0), Open: 81159.9, High: 81188.2, Low: 80574.2, Close: 80588.3, Volume: 1649.9022},
					{Time: time.Unix(1792803600, 0), Open: 80588.3, High: 80588.3, Low: 80588.3, Close: 80588.3},
				},
			},
			{
				name: "an inverse contract settled in ETH", pair: currency.NewPairWithDelimiter("ETH", "USD", currency.UnderscoreDelimiter), interval: kline.OneHour,
				end:      start.Add(2 * time.Hour),
				contract: &FuturesContractResponse{Symbol: "ETH_USD", BaseCoin: currency.ETH, QuoteCoin: currency.USD, SettleCoin: currency.ETH, ContractSize: 10},
				query:    "end=1792807199&interval=Min60&start=1792800000",
				data: `{"time":[1792800000,1792803600],"open":[2383.3,2370.35],"close":[2370.35,2377.91],"high":[2384.46,2379.56],"low":[2365.48,2368.38],` +
					`"vol":[18381.0,21336.0],"amount":[77.55331119146943,89.90889990193509],"realOpen":[2382.89,2370.89],"realClose":[2370.35,2377.91],` +
					`"realHigh":[2384.46,2379.56],"realLow":[2365.48,2368.38]}`,
				exp: []kline.Candle{
					{Time: time.Unix(1792800000, 0), Open: 2383.3, High: 2384.46, Low: 2365.48, Close: 2370.35, Volume: 77.55331119146943},
					{Time: time.Unix(1792803600, 0), Open: 2370.35, High: 2379.56, Low: 2368.38, Close: 2377.91, Volume: 89.90889990193509},
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := testExchangeFor(t, futuresHandler(t, futuresContractsRoute, futuresRoute{
					method: http.MethodGet,
					path:   "contract/kline/" + tc.pair.String(),
					query:  tc.query,
					data:   tc.data,
				}), liveUnavailable)
				if tc.contract != nil {
					ex.storeFuturesContracts([]*FuturesContractResponse{tc.contract})
				}
				candles, err := ex.futuresCandles(t.Context(), tc.pair, tc.interval, start, tc.end)
				require.NoError(t, err, "futuresCandles must not error")
				assert.Equal(t, tc.exp, candles, "the candles should be read as listed, a linear contract's volume its contracts times their size and an inverse contract's its turnover")
			})
		}
	})

	candlesRoute := func(data, envelope string) futuresRoute {
		return futuresRoute{method: http.MethodGet, path: "contract/kline/BTC_USDT", query: query, data: data, envelope: envelope}
	}
	const twoCandles = `{"time":[1792800000,1792803600],"open":[1,2],"close":[1,2],"high":[1,2],"low":[1,2],"vol":[1,2],"amount":[1,2]}`
	for _, field := range []string{"time", "open", "close", "high", "low", "vol", "amount"} {
		t.Run("one more "+field+" entry than the other fields", func(t *testing.T) {
			t.Parallel()
			// The extra entry is a Unix time in seconds, so that it decodes in the time field too
			malformed := strings.Replace(twoCandles, `"`+field+`":[`, `"`+field+`":[1792807200,`, 1)
			ex := testExchangeFor(t, futuresHandler(t, futuresContractsRoute, candlesRoute(malformed, "")), liveUnavailable)
			candles, err := ex.futuresCandles(t.Context(), futuresTradablePair, kline.OneHour, start, end)
			assert.ErrorIs(t, err, errMalformedCandles, "futuresCandles should refuse candle fields of unequal lengths")
			assert.Nil(t, candles, "no candles should be returned with the error")
		})
	}

	const refusal = `"success":false,"code":510,"message":"Requests are too frequent, please try again later"`
	for _, tc := range []struct {
		name   string
		routes []futuresRoute
	}{
		{name: "candles read refused", routes: []futuresRoute{futuresContractsRoute, candlesRoute("", refusal)}},
		{name: "contract catalogue read refused", routes: []futuresRoute{candlesRoute(twoCandles, ""), {method: http.MethodGet, path: "contract/detail/country", envelope: refusal}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, tc.routes...), liveUnavailable)
			candles, err := ex.futuresCandles(t.Context(), futuresTradablePair, kline.OneHour, start, end)
			assert.ErrorIs(t, err, errFuturesRequestFailed, "futuresCandles should return the venue's refusal")
			assert.ErrorContains(t, err, "code 510: Requests are too frequent, please try again later", "the refusal should carry the venue's code and message")
			assert.Nil(t, candles, "no candles should be returned with the refusal")
		})
	}

	testWindowBefore1970Refused(t, asset.Futures.String(), func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.futuresCandles(ctx, futuresTradablePair, kline.OneHour, start, end)
		return err
	})
}

func TestFetchTradablePairs(t *testing.T) {
	t.Parallel()
	for k, v := range assetsAndErrors {
		t.Run(k.String(), func(t *testing.T) {
			t.Parallel()
			result, err := e.FetchTradablePairs(t.Context(), k)
			require.ErrorIsf(t, err, v, "FetchTradablePairs must return the expected error for %s", k)
			switch {
			case v != nil:
				assert.Nilf(t, result, "no pairs should be returned for %s", k)
			case mockTests && k == asset.Spot:
				// BTCUSDT carries isSpotTradingAllowed:false in the fixture, so it is left out though its status is 1 like
				// every other symbol's
				exp := currency.Pairs{
					currency.NewPairWithDelimiter("METAL", "USDT", currency.DashDelimiter),
					currency.NewPairWithDelimiter("RARI", "USDT", currency.DashDelimiter),
					currency.NewPairWithDelimiter("PYTH", "USDT", currency.DashDelimiter),
					currency.NewPairWithDelimiter("AO", "USDT", currency.DashDelimiter),
					currency.NewPairWithDelimiter("AMPED", "USDT", currency.DashDelimiter),
				}
				assert.Equal(t, exp, result, "the symbols open to spot trading should be tradable")
			case mockTests:
				// HOOKED_USDT is listed with apiAllowed:false in the fixture: it trades on the website only
				exp := currency.Pairs{futuresTradablePair, currency.NewPairWithDelimiter("ETH", "USDT", currency.UnderscoreDelimiter), futuresInversePair}
				assert.Equal(t, exp, result, "the contracts open to API trading should be tradable")
			default:
				format, err := e.GetPairFormat(k, false)
				require.NoErrorf(t, err, "GetPairFormat must not error for %s", k)
				require.NotEmptyf(t, result, "the %s pairs must be returned", k)
				for _, p := range result {
					assert.Falsef(t, p.Base.IsEmpty() || p.Quote.IsEmpty(), "the %s pair %s should name both currencies", k, p)
					assert.Equalf(t, p.Format(format), p, "the %s pair %s should be in the exchange's format", k, p)
				}
				if k == asset.Futures {
					assert.True(t, result.Contains(futuresTradablePair, true), "a linear contract should be tradable")
					assert.True(t, result.Contains(futuresInversePair, true), "an inverse contract should be tradable")
				}
			}
		})
	}

	for name, tc := range map[string]struct {
		catalogue string
		exp       currency.Pairs
	}{
		"a null entry":      {wrapperCatalogueWithNull(t), currency.Pairs{futuresTradablePair, futuresInversePair}},
		"a paused contract": {strings.Replace(futuresContractsReply, `"state":0`, `"state":4`, 1), currency.Pairs{futuresInversePair}},
	} {
		t.Run("futures catalogue with "+name, func(t *testing.T) {
			t.Parallel()
			ex := newPrivateTestExchange(t, futuresHandler(t, futuresRoute{method: http.MethodGet, path: "contract/detail/country", data: tc.catalogue}))
			result, err := ex.FetchTradablePairs(t.Context(), asset.Futures)
			require.NoErrorf(t, err, "FetchTradablePairs must not error for a catalogue with %s", name)
			assert.Equal(t, tc.exp, result, "only the contracts open to trading should be tradable")
		})
	}
	testUnsplitSymbolRefused(t, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.FetchTradablePairs(ctx, asset.Futures)
		return err
	})
}

// wrapperCatalogueWithNull returns futuresContractsReply with a null entry, which describes no contract, between its two
// contracts
func wrapperCatalogueWithNull(t *testing.T) string {
	t.Helper()
	catalogue := strings.Replace(futuresContractsReply, `},{"symbol":"BTC_USD",`, `},null,{"symbol":"BTC_USD",`, 1)
	require.NotEqual(t, futuresContractsReply, catalogue, "the catalogue must hold a null entry between its contracts")
	return catalogue
}

// testUnsplitSymbolRefused checks that call, which reads every contract futuresContractsReply lists, returns an error when
// either one's symbol names no pair
func testUnsplitSymbolRefused(t *testing.T, call func(context.Context, *Exchange) error) {
	t.Helper()
	for _, symbol := range []string{"BTC_USDT", "BTC_USD"} {
		unsplit := strings.Replace(symbol, "_", "", 1)
		t.Run("a contract listed as "+unsplit+" is refused", func(t *testing.T) {
			t.Parallel()
			catalogue := strings.Replace(futuresContractsReply, strconv.Quote(symbol), strconv.Quote(unsplit), 1)
			ex := newPrivateTestExchange(t, futuresHandler(t, futuresRoute{method: http.MethodGet, path: "contract/detail/country", data: catalogue}))
			assert.ErrorContains(t, call(t.Context(), ex), "["+unsplit+"]", "the refusal should name the symbol that can't be split")
		})
	}
}

func TestUpdateTradablePairs(t *testing.T) { //nolint:tparallel // The log hook and log config are process-wide, so the test runs apart from the package's others while its cases run together
	logged := logtest.Capture(t)

	for _, enabled := range []bool{false, true} {
		t.Run("futures enabled "+strconv.FormatBool(enabled), func(t *testing.T) {
			t.Parallel()
			ex := newIsolatedTestExchange(t)
			require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Futures, enabled), "SetAssetEnabled must not error")
			require.NoError(t, ex.UpdateTradablePairs(t.Context()), "UpdateTradablePairs must not error")
			for _, a := range []asset.Item{asset.Spot, asset.Futures} {
				exp, err := ex.FetchTradablePairs(t.Context(), a)
				require.NoErrorf(t, err, "FetchTradablePairs must not error for %s", a)
				result, err := ex.GetAvailablePairs(a)
				require.NoErrorf(t, err, "GetAvailablePairs must not error for %s", a)
				if mockTests {
					assert.ElementsMatchf(t, exp, result, "the %s pairs MEXC lists should be stored", a)
					continue
				}
				// MEXC can list or delist a pair between the two reads
				assert.InDeltaf(t, len(exp), len(result), 10, "the %s pairs MEXC lists should be stored", a)
			}
		})
	}

	const (
		openSymbol   = `{"symbols":[{"symbol":"NEWUSDT","status":"1","baseAsset":"NEW","quoteAsset":"USDT","isSpotTradingAllowed":true}]}`
		openContract = `[{"symbol":"NEW_USDT","baseCoin":"NEW","quoteCoin":"USDT","apiAllowed":true}]`
	)
	lists := func(t *testing.T, symbols string, contracts futuresRoute) map[asset.Item]http.HandlerFunc {
		t.Helper()
		contracts.method, contracts.path = http.MethodGet, "contract/detail/country"
		return map[asset.Item]http.HandlerFunc{
			asset.Spot:    spotHandler(t, spotRoute{method: http.MethodGet, path: "exchangeInfo", public: true, reply: symbols}),
			asset.Futures: futuresHandler(t, contracts),
		}
	}
	askedFor := func(r *http.Request) asset.Item {
		if strings.HasPrefix(r.URL.Path, "/api/v3/") {
			return asset.Spot
		}
		return asset.Futures
	}
	assertUpdated := func(t *testing.T, ex *Exchange, a asset.Item) {
		t.Helper()
		result, err := ex.GetAvailablePairs(a)
		require.NoErrorf(t, err, "GetAvailablePairs must not error for %s", a)
		assert.Equalf(t, currency.Pairs{currency.NewPair(currency.NewCode("NEW"), currency.USDT)}, result.Format(currency.PairFormat{Uppercase: true}), "the %s pairs should be updated", a)
	}
	// warnings counts one exchange's own, as the parallel cases share a log; an empty reason matches any
	warnings := func(ex *Exchange, a asset.Item, reason string) int {
		var count int
		for _, line := range logged() {
			if line.Header == "[WARN]" && strings.HasPrefix(line.Message, ex.Name+": could not update the pairs of disabled asset "+a.String()+": ") && strings.Contains(line.Message, reason) {
				count++
			}
		}
		return count
	}
	t.Run("both lists read, futures disabled", func(t *testing.T) {
		t.Parallel()
		// The lists keep every enabled pair, as an update that replaces them all enables the asset
		served := lists(t, `{"symbols":[{"symbol":"BTCUSDT","status":"1","baseAsset":"BTC","quoteAsset":"USDT","isSpotTradingAllowed":true}]}`, futuresRoute{data: futuresContractsReply})
		ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) { served[askedFor(r)](w, r) }, liveUnavailable)
		ex.Name = testExchangeName(t)
		require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Futures, false), "SetAssetEnabled must not error")
		// The assets are read in no set order, futures second about seven times in eight
		for range 10 {
			require.NoError(t, ex.UpdateTradablePairs(t.Context()), "UpdateTradablePairs must not error")
		}
		require.ErrorIs(t, ex.CurrencyPairs.IsAssetEnabled(asset.Futures), asset.ErrNotEnabled, "futures must stay disabled")
		assert.Zero(t, warnings(ex, asset.Futures, ""), "no failure should be warned of")
	})
	for disabled, enabled := range map[asset.Item]asset.Item{asset.Futures: asset.Spot, asset.Spot: asset.Futures} {
		t.Run("lists refused for their rate, "+disabled.String()+" disabled", func(t *testing.T) {
			t.Parallel()
			// A fake clock takes no time over the wait before each retry
			synctest.Test(t, func(t *testing.T) {
				served := lists(t, openSymbol, futuresRoute{data: openContract})
				asked := map[asset.Item]*atomic.Int32{asset.Spot: new(atomic.Int32), asset.Futures: new(atomic.Int32)}
				ex := newPrivateTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					a := askedFor(r)
					if asked[a].Add(1)%2 == 1 || a == disabled {
						w.WriteHeader(http.StatusTooManyRequests)
						return
					}
					served[a](w, r)
				})
				require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(disabled, false), "SetAssetEnabled must not error")
				// A range over the assets mostly starts with the one put in the map first. That is the disabled one here, so that
				// a retry policy which outlives its read is found. The test venue takes 100 requests, and an update makes three
				stores := ex.CurrencyPairs.Pairs
				ex.CurrencyPairs.Pairs = map[asset.Item]*currency.PairStore{disabled: stores[disabled], enabled: stores[enabled]}
				const updates = 33
				for range updates {
					require.NoError(t, ex.UpdateTradablePairs(t.Context()), "UpdateTradablePairs must not error when only a disabled asset fails")
				}
				assert.EqualValues(t, updates, asked[disabled].Load(), "each update should ask for the disabled asset's pairs once")
				assert.EqualValues(t, 2*updates, asked[enabled].Load(), "each update should ask for the enabled asset's pairs again")
				assertUpdated(t, ex, enabled)
			})
		})
		t.Run("a caller that gives up, "+disabled.String()+" disabled", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ex := newPrivateTestExchange(t, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
				require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(disabled, false), "SetAssetEnabled must not error")
				for range 10 {
					ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
					time.AfterFunc(2*time.Second, cancel)
					start := time.Now()
					require.ErrorIs(t, ex.UpdateTradablePairs(ctx), context.Canceled, "UpdateTradablePairs must return the caller's cancellation")
					assert.Equal(t, 2*time.Second, time.Since(start), "the update should end when the caller gives up")
				}
			})
		})
		for name, tc := range map[string]struct {
			// answer is given for the disabled asset's list, in place of the list
			answer http.HandlerFunc
			// takes is how long the venue takes over each list it serves
			takes time.Duration
			// took is how long an update takes, by the asset it reads first, as the assets are read in no set order
			took map[asset.Item]time.Duration
		}{
			// Its read ends after 10 of the 20 seconds, or after 5.25 of the 10.5 that the enabled asset's leaves
			"never answered": {
				answer: func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() },
				takes:  9500 * time.Millisecond,
				took:   map[asset.Item]time.Duration{disabled: 19500 * time.Millisecond, enabled: 14750 * time.Millisecond},
			},
			"refused":          {answer: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) }},
			"answered in time": {takes: 6 * time.Second, took: map[asset.Item]time.Duration{disabled: 12 * time.Second, enabled: 12 * time.Second}},
		} {
			t.Run("a limit of 20 seconds, "+disabled.String()+" disabled and its list "+name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					served := lists(t, openSymbol, futuresRoute{data: openContract})
					// With room for the 100 requests the test venue takes, its handler never waits
					asked := make(chan asset.Item, 100)
					ex := newPrivateTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
						a := askedFor(r)
						asked <- a
						if a == disabled && tc.answer != nil {
							tc.answer(w, r)
							return
						}
						time.Sleep(tc.takes)
						served[a](w, r)
					})
					require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(disabled, false), "SetAssetEnabled must not error")
					for range 10 {
						ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
						start := time.Now()
						err := ex.UpdateTradablePairs(ctx)
						took := time.Since(start)
						cancel()
						require.NoError(t, err, "UpdateTradablePairs must not error when no enabled asset fails")
						require.Len(t, asked, 2, "each asset's list must be asked for once")
						assert.Equal(t, tc.took[<-asked], took, "each read should end when it is answered, and a disabled asset's halfway to the caller's limit at the latest")
						<-asked
					}
					assertUpdated(t, ex, enabled)
					if tc.answer == nil {
						assertUpdated(t, ex, disabled)
					}
				})
			})
		}
	}
	for name, tc := range map[string]struct {
		failing, working asset.Item
		symbols          string
		contracts        futuresRoute
		err              error
	}{
		"contract list refused": {
			failing: asset.Futures, working: asset.Spot,
			symbols:   openSymbol,
			contracts: futuresRoute{envelope: `"success":false,"code":510,"message":"Requests are too frequent, please try again later"`},
			err:       errFuturesRequestFailed,
		},
		"no contract open to the API": {
			failing: asset.Futures, working: asset.Spot,
			symbols:   openSymbol,
			contracts: futuresRoute{data: `[{"symbol":"BTC_USDT","baseCoin":"BTC","quoteCoin":"USDT","apiAllowed":false}]`},
			err:       currency.ErrCurrencyPairsEmpty,
		},
		"no symbol open to the API": {
			failing: asset.Spot, working: asset.Futures,
			symbols:   `{"symbols":[{"symbol":"BTCUSDT","status":"1","baseAsset":"BTC","quoteAsset":"USDT","isSpotTradingAllowed":false}]}`,
			contracts: futuresRoute{data: openContract},
			err:       currency.ErrCurrencyPairsEmpty,
		},
	} {
		for _, enabled := range []bool{false, true} {
			t.Run(name+", "+tc.failing.String()+" enabled "+strconv.FormatBool(enabled), func(t *testing.T) {
				t.Parallel()
				served := lists(t, tc.symbols, tc.contracts)
				handler, reads := countRequests(func(w http.ResponseWriter, r *http.Request) { served[askedFor(r)](w, r) })
				ex := testExchangeFor(t, handler, liveUnavailable)
				ex.Name = testExchangeName(t)
				require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(tc.failing, enabled), "SetAssetEnabled must not error")
				// The assets are read in no set order, futures first about one time in eight, so some of these updates read the
				// failing asset first
				const updates = 50
				if enabled {
					for range updates {
						require.ErrorIs(t, ex.UpdateTradablePairs(t.Context()), tc.err, "UpdateTradablePairs must return an enabled asset's failure")
					}
					return
				}
				before, err := ex.GetAvailablePairs(tc.failing)
				require.NoErrorf(t, err, "GetAvailablePairs must not error for %s", tc.failing)
				for range updates {
					require.NoError(t, ex.UpdateTradablePairs(t.Context()), "UpdateTradablePairs must not error when only a disabled asset fails")
				}
				assert.EqualValues(t, 2*updates, reads.Load(), "each update should read both assets' pairs")
				assert.Equal(t, updates, warnings(ex, tc.failing, tc.err.Error()), "each update should warn of the failure and its cause")
				assertUpdated(t, ex, tc.working)
				result, err := ex.GetAvailablePairs(tc.failing)
				require.NoErrorf(t, err, "GetAvailablePairs must not error for %s", tc.failing)
				assert.Equalf(t, before, result, "the %s pairs should be kept", tc.failing)
			})
		}
	}
}

func TestUpdateTicker(t *testing.T) {
	t.Parallel()
	_, err := e.UpdateTicker(t.Context(), spotTradablePair, asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported, "UpdateTicker must refuse an unsupported asset")

	_, err = e.UpdateTicker(t.Context(), currency.EMPTYPAIR, asset.Spot)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "UpdateTicker must refuse an empty pair")

	testRefusalReturned(t, func(ctx context.Context, ex *Exchange, p currency.Pair, a asset.Item) error {
		_, err := ex.UpdateTicker(ctx, p, a)
		return err
	})

	t.Run("spot", func(t *testing.T) {
		t.Parallel()
		ex := newIsolatedTestExchange(t)
		result, err := ex.UpdateTicker(t.Context(), spotTradablePair, asset.Spot)
		require.NoError(t, err, "UpdateTicker must not error for spot")
		if mockTests {
			exp := &ticker.Price{
				Last:         87904,
				High:         89190.19,
				Low:          87405.97,
				Bid:          87903.99,
				BidSize:      0.00011535,
				Ask:          87904.5,
				AskSize:      0.00639626,
				BaseVolume:   7670.80936815,
				QuoteVolume:  677764373.43,
				Open:         88395.05,
				Pair:         spotTradablePair,
				ExchangeName: ex.Name,
				AssetType:    asset.Spot,
				LastUpdated:  time.UnixMilli(1767206031677),
			}
			assert.Equal(t, exp, result, "UpdateTicker should map the spot ticker")
			return
		}
		assert.True(t, result.Pair.Equal(spotTradablePair), "the spot ticker should carry the pair asked for")
		assert.Equal(t, ex.Name, result.ExchangeName, "the spot ticker should carry the exchange's name")
		assert.Equal(t, asset.Spot, result.AssetType, "the spot ticker should carry its asset")
		assert.Positive(t, result.Last, "the spot ticker should carry the last price")
		assert.Positive(t, result.Bid, "the spot ticker should carry the best bid")
		assert.LessOrEqual(t, result.Bid, result.Ask, "the best bid should not be above the best ask")
		assert.LessOrEqual(t, result.Low, result.High, "the day's low should not be above its high")
		assert.Positive(t, result.BaseVolume, "the spot ticker should carry its base volume")
		assert.Positive(t, result.QuoteVolume, "the spot ticker should carry its quote volume")
		assert.WithinDuration(t, time.Now(), result.LastUpdated, 10*time.Minute, "the spot ticker should carry the time of a recent trade")
	})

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
			sent := time.Now()
			result, err := ex.UpdateTicker(t.Context(), p, asset.Futures)
			require.NoErrorf(t, err, "UpdateTicker must not error for %s", p)
			if mockTests {
				assert.Equalf(t, exp[p], result, "the %s ticker should be mapped", p)
				return
			}
			assertWrapperLiveFuturesTicker(t, result, ex.Name, p, sent)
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
		// reads counts the reads of the catalogue, and of a contract it leaves out
		reads   int32
		err     error
		mention string
	}{
		{name: "the ticker read refused in the venue's reply", pair: futuresTradablePair, symbol: "BTC_USDT", reply: refusal, err: errFuturesRequestFailed, mention: "510"},
		{name: "the ticker read refused by status", pair: futuresTradablePair, symbol: "BTC_USDT", status: http.StatusTeapot, reply: "refused", err: request.ErrBadStatus, mention: "418"},
		{name: "a reply without a ticker", pair: futuresTradablePair, symbol: "BTC_USDT", reply: listed("null"), err: ticker.ErrTickerNotFound, mention: "BTC_USDT"},
		{name: "a reply listing no ticker", pair: futuresTradablePair, symbol: "BTC_USDT", reply: listed("[]"), err: ticker.ErrTickerNotFound, mention: "BTC_USDT"},
		{name: "a reply listing a null ticker", pair: futuresTradablePair, symbol: "BTC_USDT", reply: listed("[null]"), err: ticker.ErrTickerNotFound, mention: "BTC_USDT"},
		{name: "a reply listing a null ticker and another contract's", pair: futuresTradablePair, symbol: "BTC_USDT", reply: listed("[null," + ethUSDTTicker + "]"), err: ticker.ErrTickerNotFound, mention: "BTC_USDT"},
		{name: "a reply listing the contract's ticker twice", pair: futuresTradablePair, symbol: "BTC_USDT", reply: listed("[" + btcUSDTTicker + "," + btcUSDTTicker + "]"), err: ticker.ErrTickerNotFound, mention: "BTC_USDT"},
		{name: "a reply listing the contract's ticker and another", pair: futuresTradablePair, symbol: "BTC_USDT", reply: listed("[" + btcUSDTTicker + "," + ethUSDTTicker + "]"), err: ticker.ErrTickerNotFound, mention: "BTC_USDT"},
		{name: "a reply listing another contract's ticker and the contract's", pair: futuresTradablePair, symbol: "BTC_USDT", reply: listed("[" + ethUSDTTicker + "," + btcUSDTTicker + "]"), err: ticker.ErrTickerNotFound, mention: "BTC_USDT"},
		{name: "a reply for another contract", pair: futuresTradablePair, symbol: "BTC_USDT", reply: listed(ethUSDTTicker), err: ticker.ErrTickerNotFound, mention: "BTC_USDT"},
		{name: "a reply for the contract with its currencies swapped", pair: futuresTradablePair, symbol: "BTC_USDT", reply: listed(strings.Replace(btcUSDTTicker, `"symbol":"BTC_USDT"`, `"symbol":"USDT_BTC"`, 1)), err: ticker.ErrTickerNotFound, mention: "BTC_USDT"},
		{name: "a reply for another contract of the same base currency", pair: futuresTradablePair, symbol: "BTC_USDT", reply: listed(strings.Replace(btcUSDCTicker, `"bid1":59798.5,"ask1":59798.5,`, "", 1)), err: ticker.ErrTickerNotFound, mention: "BTC_USDT"},
		{name: "a reply for a contract whose symbol starts with the one asked for", pair: futuresInversePair, symbol: "BTC_USD", reply: listed(btcUSDTTicker), err: ticker.ErrTickerNotFound, mention: "BTC_USD"},
		{name: "a reply without a symbol", pair: futuresTradablePair, symbol: "BTC_USDT", reply: listed(strings.Replace(btcUSDTTicker, `"symbol":"BTC_USDT"`, `"symbol":""`, 1)), err: ticker.ErrTickerNotFound, mention: "BTC_USDT"},
		{name: "the contract catalogue read refused", pair: futuresTradablePair, symbol: "BTC_USDT", reply: listed(btcUSDTTicker), catalogueRefused: true, reads: 1, err: errFuturesRequestFailed, mention: "510"},
		{name: "a contract the venue does not know", pair: ethUSDT, symbol: "ETH_USDT", reply: listed(ethUSDTTicker), reads: 2, err: errFuturesRequestFailed, mention: "ETH_USDT"},
		{name: "a quote with an equal bid and ask", pair: btcUSDC, symbol: "BTC_USDC", reply: listed(btcUSDCTicker), reads: 1, err: ticker.ErrBidEqualsAsk, mention: "BTC_USDC"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			details := futuresHandler(t, futuresRoute{method: http.MethodGet, path: "contract/detail/country", data: catalogue}, futuresUnknownContractRoute("ETH_USDT"))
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
				case tc.catalogueRefused && r.URL.Path == "/api/v1/contract/detail/country" && r.URL.RawQuery == "":
					assert.Equal(t, http.MethodGet, r.Method, "the contract catalogue should be read with a GET")
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"success":false,"code":510,"message":"Requests are too frequent, please try again later"}`))
				default:
					details(w, r)
				}
			})
			ex := newPrivateTestExchange(t, venue)
			ex.Name = testExchangeName(t)
			require.NoError(t, ticker.ProcessTicker(&ticker.Price{Pair: tc.pair, ExchangeName: ex.Name, AssetType: asset.Futures, Last: 42, LastUpdated: time.UnixMilli(1795806950000)}), "ProcessTicker must not error")
			stored, err := ticker.GetTicker(ex.Name, tc.pair, asset.Futures)
			require.NoError(t, err, "GetTicker must not error for the ticker stored")
			result, err := ex.UpdateTicker(t.Context(), tc.pair, asset.Futures)
			if assert.ErrorIs(t, err, tc.err, "UpdateTicker should return the error expected") {
				assert.ErrorContains(t, err, tc.mention, "the error should carry the refusal or the contract")
			}
			assert.Nil(t, result, "no ticker should be returned with an error")
			assert.EqualValues(t, 1, tickerReads.Load(), "the ticker should be read once")
			assert.Equal(t, tc.reads, reads.Load(), "contract details should be read only once the ticker is the contract's")
			kept, err := ticker.GetTicker(ex.Name, tc.pair, asset.Futures)
			if assert.NoError(t, err, "GetTicker should not error for the ticker stored") {
				assert.Equal(t, stored, kept, "the ticker stored should be left as it was")
			}
		})
	}

	for _, tc := range []struct {
		name string
		pair currency.Pair
		data string
	}{
		{name: "a contract asked for outside the venue's format", pair: currency.NewPairWithDelimiter("btc", "usdt", currency.DashDelimiter), data: btcUSDTTicker},
		{name: "a reply listing a null ticker before the contract's", pair: futuresTradablePair, data: "[null," + btcUSDTTicker + "]"},
		{name: "a reply listing a null ticker after the contract's", pair: futuresTradablePair, data: "[" + btcUSDTTicker + ",null]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newPrivateTestExchange(t, futuresHandler(t,
				futuresRoute{method: http.MethodGet, path: "contract/ticker", query: "symbol=BTC_USDT", data: tc.data},
				futuresRoute{method: http.MethodGet, path: "contract/detail/country", data: catalogue},
			))
			ex.Name = testExchangeName(t)
			result, err := ex.UpdateTicker(t.Context(), tc.pair, asset.Futures)
			require.NoError(t, err, "UpdateTicker must not error")
			exp := &ticker.Price{
				Last:         59859.1,
				BaseVolume:   52882.7621,
				OpenInterest: 63995.6119,
				Pair:         tc.pair,
				ExchangeName: ex.Name,
				AssetType:    asset.Futures,
				LastUpdated:  time.UnixMilli(1795806950938),
			}
			assert.Equal(t, exp, result, "the contract's ticker should be returned under the pair asked for")
			stored, err := ticker.GetTicker(ex.Name, tc.pair, asset.Futures)
			if assert.NoError(t, err, "GetTicker should not error for the pair asked for") {
				assert.Equal(t, result, stored, "the ticker returned should be the one stored")
			}
		})
	}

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

// assertWrapperLiveFuturesTicker checks a ticker requested from the live venue at sent is the contract's, recent and
// uncrossed, with its volumes, open interest, mark and index prices
func assertWrapperLiveFuturesTicker(t *testing.T, result *ticker.Price, exchangeName string, pair currency.Pair, sent time.Time) {
	t.Helper()
	assert.Truef(t, result.Pair.Equal(pair), "the %s ticker should carry its pair", pair)
	assert.Equalf(t, exchangeName, result.ExchangeName, "the %s ticker should carry the exchange's name", pair)
	assert.Equalf(t, asset.Futures, result.AssetType, "the %s ticker should carry its asset", pair)
	assert.Positivef(t, result.Last, "the %s ticker should carry the last price", pair)
	assert.Positivef(t, result.Bid, "the %s ticker should carry the best bid", pair)
	assert.Lessf(t, result.Bid, result.Ask, "the %s ticker's best bid should be below its best ask", pair)
	assert.LessOrEqualf(t, result.Low, result.High, "the %s ticker's day low should not be above its high", pair)
	assert.Positivef(t, result.BaseVolume, "the %s ticker should carry its base volume", pair)
	assert.Positivef(t, result.QuoteVolume, "the %s ticker should carry its quote volume", pair)
	assert.Positivef(t, result.OpenInterest, "the %s ticker should carry its open interest", pair)
	assert.Positivef(t, result.MarkPrice, "the %s ticker should carry its mark price", pair)
	assert.Positivef(t, result.IndexPrice, "the %s ticker should carry its index price", pair)
	assert.WithinRangef(t, result.LastUpdated, sent.Add(-time.Minute), time.Now().Add(time.Minute), "the %s ticker should carry the venue's recent time", pair)
}

func TestUpdateTickers(t *testing.T) { //nolint:tparallel // The log hook and log config are process-wide, so the test runs apart from the package's others while its cases run together
	logged := logtest.Capture(t)

	for k, v := range assetsAndErrors {
		t.Run(k.String(), func(t *testing.T) {
			t.Parallel()
			ex := newIsolatedTestExchange(t)
			err := ex.UpdateTickers(t.Context(), k)
			require.ErrorIsf(t, err, v, "UpdateTickers must return the expected error for %s", k)
		})
	}

	testRefusalReturned(t, func(ctx context.Context, ex *Exchange, _ currency.Pair, a asset.Item) error {
		return ex.UpdateTickers(ctx, a)
	})

	// METALUSDT splits as MET/ALUSDT under a naive parser, so each symbol is resolved against the available pairs, and
	// those the exchange does not hold are passed over
	t.Run("spot symbols resolved against the available pairs", func(t *testing.T) {
		t.Parallel()
		ex := newIsolatedTestExchange(t)
		metal, rari := currency.NewPair(currency.NewCode("METAL"), currency.USDT), currency.NewPair(currency.NewCode("RARI"), currency.USDT)
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{spotTradablePair, metal, rari}, false), "StorePairs must not error")
		require.NoError(t, ex.UpdateTickers(t.Context(), asset.Spot), "UpdateTickers must not error for spot")
		result, err := ticker.GetTicker(ex.Name, metal, asset.Spot)
		require.NoError(t, err, "GetTicker must not error for METAL/USDT")
		_, err = ticker.GetTicker(ex.Name, currency.NewPair(currency.NewCode("MET"), currency.NewCode("ALUSDT")), asset.Spot)
		assert.ErrorIs(t, err, ticker.ErrTickerNotFound, "no ticker should be stored under a mis-split of METALUSDT")
		if !mockTests {
			assert.True(t, result.Pair.Equal(metal), "the ticker should carry METAL/USDT")
			assert.Positive(t, result.Last, "the ticker should carry the last price")
			assert.LessOrEqual(t, result.Bid, result.Ask, "the best bid should not be above the best ask")
			assert.WithinDuration(t, time.Now(), result.LastUpdated, 24*time.Hour, "the ticker should carry the time of a trade within the day")
			return
		}
		exp := &ticker.Price{
			Last:         0.16254,
			High:         0.16807,
			Low:          0.16,
			Bid:          0.16183,
			BidSize:      8.97,
			Ask:          0.16254,
			AskSize:      1570.54,
			BaseVolume:   54907.58,
			QuoteVolume:  8996.36581,
			Open:         0.16517,
			Pair:         metal,
			ExchangeName: ex.Name,
			AssetType:    asset.Spot,
			LastUpdated:  time.UnixMilli(1767206027170),
		}
		assert.Equal(t, exp, result, "the METALUSDT ticker should be stored under METAL/USDT")
		result, err = ticker.GetTicker(ex.Name, rari, asset.Spot)
		require.NoError(t, err, "a ticker listed after the first must be stored too")
		assert.Equal(t, 0.2388, result.Last, "the RARIUSDT ticker should be stored under RARI/USDT")
	})

	ex := newIsolatedTestExchange(t)
	sent := time.Now()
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
			assertWrapperLiveFuturesTicker(t, result, ex.Name, p, sent)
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
	// MEXC hides both contracts, and gives their details when asked for one by symbol
	hiddenRoutes := []futuresRoute{
		{method: http.MethodGet, path: "contract/detail/country", query: "symbol=TON_USDT", data: `{"symbol":"TON_USDT","baseCoin":"TON","quoteCoin":"USDT","settleCoin":"USDT","contractSize":1,"state":0,"isHidden":true}`},
		{method: http.MethodGet, path: "contract/detail/country", query: "symbol=STETH_USDT", data: `{"symbol":"STETH_USDT","baseCoin":"STETH","quoteCoin":"USDT","settleCoin":"USDT","contractSize":0.001,"state":0,"isHidden":true}`},
	}
	unknownRoutes := []futuresRoute{futuresUnknownContractRoute("TON_USDT"), futuresUnknownContractRoute("STETH_USDT")}
	// assertReported checks that ex has warned of each contract held but not enabled whose ticker it skipped, and logged
	// nothing else
	assertReported := func(t *testing.T, ex *Exchange, symbols []string) {
		t.Helper()
		reasons := map[string]string{
			"BTC_USDC":   ex.Name + " BTC_USDC " + ticker.ErrBidEqualsAsk.Error(),
			"TON_USDT":   "error reading the details of contract TON_USDT: futures request failed: code 1001: Contract does not exist",
			"STETH_USDT": "error reading the details of contract STETH_USDT: futures request failed: code 1001: Contract does not exist",
		}
		exp, lines := make([]logtest.Line, len(symbols)), []logtest.Line{}
		for i, symbol := range symbols {
			exp[i] = logtest.Line{Header: "[WARN]", SubLogger: "EXCHANGE", Message: ex.Name + ": futures ticker for " + symbol + ", which is not enabled, failed processing: " + reasons[symbol]}
		}
		for _, line := range logged() {
			if strings.HasPrefix(line.Message, ex.Name+": ") {
				lines = append(lines, line)
			}
		}
		assert.Equal(t, exp, lines, "only the tickers skipped of contracts held but not enabled should be warned of, each once a poll")
	}
	listedPairs := currency.Pairs{
		futuresInversePair, tonUSDT, ethUSDT, futuresTradablePair, btcUSDC, ethUSD,
		currency.NewPairWithDelimiter("FIONA", "USDT", currency.UnderscoreDelimiter), stethUSDT,
	}
	// The listed tickers carry no turnover: ETH_USDT's base volume and open interest are its contracts times their size of
	// 0.01, and the inverse contracts' quote volume and open interest are theirs times their sizes of 100 and 10
	quoted := func(p currency.Pair, last, baseVolume, quoteVolume, openInterest float64, ms int64) ticker.Price {
		return ticker.Price{Last: last, BaseVolume: baseVolume, QuoteVolume: quoteVolume, OpenInterest: openInterest, Pair: p, AssetType: asset.Futures, LastUpdated: time.UnixMilli(ms)}
	}
	quotes := [2]map[currency.Pair]ticker.Price{
		{
			futuresInversePair: quoted(futuresInversePair, 59792.8, 0, 42231500, 236475900, 1795806951097),
			ethUSDT:            quoted(ethUSDT, 1670.51, 594064.74, 0, 426380.52, 1795806950938),
			ethUSD:             quoted(ethUSD, 1668.53, 0, 25619490, 169564070, 1795806951162),
			tonUSDT:            quoted(tonUSDT, 0, 0, 0, 0, 1795806949775),
			stethUSDT:          quoted(stethUSDT, 0, 0, 0, 0, 1795830075805),
		},
		{
			futuresInversePair: quoted(futuresInversePair, 60109, 0, 42231500, 236475900, 1795830074108),
			ethUSDT:            quoted(ethUSDT, 1670.51, 594064.74, 0, 426380.52, 1795830073953),
			ethUSD:             quoted(ethUSD, 1666.72, 0, 25619490, 169564070, 1795830074169),
			tonUSDT:            quoted(tonUSDT, 0, 0, 0, 0, 1795806949775),
			stethUSDT:          quoted(stethUSDT, 0, 0, 0, 0, 1795830075805),
		},
	}
	for _, tc := range []struct {
		name    string
		held    currency.Pairs
		enabled currency.Pairs
		// storedBefore is a contract whose ticker was stored before the polls, which leave it as it was: one no longer
		// held, or one held whose tickers fail processing
		storedBefore currency.Pair
		// refused has the venue refuse every catalogue read
		refused bool
		// unknown has the venue refuse the details of the contracts its catalogue leaves out, rather than give them by symbol
		unknown bool
		// refusedTickers is the status with which the venue refuses each poll's ticker list read, http.StatusOK being its
		// refusal in the reply and zero an answer: a refused poll returns the refusal and leaves the tickers stored before
		// it as they were
		refusedTickers [2]int
		// reads counts the reads of the catalogue, and of the contracts it leaves out, by the end of each poll
		reads [2]int32
		// err is the error each poll whose ticker list read is answered returns, carrying each of mentions
		err      error
		mentions []string
		// reported lists the contracts held but not enabled whose tickers each poll answered skips and logs, in the order
		// the venue lists them, and which its error leaves out
		reported []string
		// stored holds the contracts whose tickers carry the quotes of the last poll answered
		stored currency.Pairs
	}{
		{name: "contracts listed but not held", held: currency.Pairs{futuresInversePair, ethUSDT}, enabled: currency.Pairs{futuresInversePair, ethUSDT}, reads: [2]int32{1, 1}, stored: currency.Pairs{futuresInversePair, ethUSDT}},
		{name: "no contracts held", held: currency.Pairs{}, enabled: currency.Pairs{}},
		{name: "a contract held but not enabled and one enabled but not held", held: currency.Pairs{futuresInversePair, ethUSDT}, enabled: currency.Pairs{futuresInversePair, btcUSDC}, reads: [2]int32{1, 1}, stored: currency.Pairs{futuresInversePair, ethUSDT}},
		{name: "a contract no longer held with its ticker stored", held: currency.Pairs{futuresInversePair}, enabled: currency.Pairs{futuresInversePair}, storedBefore: ethUSD, reads: [2]int32{1, 1}, stored: currency.Pairs{futuresInversePair}},
		{name: "contracts held which the catalogue leaves out", held: currency.Pairs{futuresInversePair, tonUSDT, ethUSDT, stethUSDT}, enabled: currency.Pairs{futuresInversePair, tonUSDT, ethUSDT, stethUSDT}, reads: [2]int32{3, 3}, stored: currency.Pairs{futuresInversePair, tonUSDT, ethUSDT, stethUSDT}},
		{name: "contracts held which the venue does not know", held: currency.Pairs{futuresInversePair, tonUSDT, ethUSDT, stethUSDT}, enabled: currency.Pairs{futuresInversePair, tonUSDT, ethUSDT, stethUSDT}, unknown: true, reads: [2]int32{3, 6}, err: errFuturesRequestFailed, mentions: []string{"TON_USDT", "STETH_USDT"}, stored: currency.Pairs{futuresInversePair, ethUSDT}},
		{name: "a held contract quoted with an equal bid and ask", held: currency.Pairs{futuresInversePair, btcUSDC}, enabled: currency.Pairs{futuresInversePair, btcUSDC}, reads: [2]int32{1, 1}, err: ticker.ErrBidEqualsAsk, mentions: []string{"BTC_USDC"}, stored: currency.Pairs{futuresInversePair}},
		{name: "the only held contract quoted with an equal bid and ask", held: currency.Pairs{btcUSDC}, enabled: currency.Pairs{btcUSDC}, reads: [2]int32{1, 1}, err: ticker.ErrBidEqualsAsk, mentions: []string{"BTC_USDC"}},
		{name: "a held contract quoted with an equal bid and ask listed before another held contract", held: currency.Pairs{btcUSDC, ethUSD}, enabled: currency.Pairs{btcUSDC, ethUSD}, reads: [2]int32{1, 1}, err: ticker.ErrBidEqualsAsk, mentions: []string{"BTC_USDC"}, stored: currency.Pairs{ethUSD}},
		{name: "a contract the venue does not know and one quoted with an equal bid and ask, listed before another held contract", held: currency.Pairs{tonUSDT, btcUSDC, ethUSD}, enabled: currency.Pairs{tonUSDT, btcUSDC, ethUSD}, unknown: true, reads: [2]int32{2, 4}, err: ticker.ErrBidEqualsAsk, mentions: []string{"TON_USDT", "BTC_USDC"}, stored: currency.Pairs{ethUSD}},
		{name: "a held contract quoted with an equal bid and ask listed before one the venue does not know", held: currency.Pairs{btcUSDC, stethUSDT}, enabled: currency.Pairs{btcUSDC, stethUSDT}, unknown: true, reads: [2]int32{2, 4}, err: ticker.ErrBidEqualsAsk, mentions: []string{"BTC_USDC", "STETH_USDT"}},
		{name: "a held contract quoted with an equal bid and ask listed between two other held contracts", held: currency.Pairs{futuresInversePair, btcUSDC, ethUSD}, enabled: currency.Pairs{futuresInversePair, btcUSDC, ethUSD}, reads: [2]int32{1, 1}, err: ticker.ErrBidEqualsAsk, mentions: []string{"BTC_USDC"}, stored: currency.Pairs{futuresInversePair, ethUSD}},
		{name: "a contract held but not enabled quoted with an equal bid and ask", held: currency.Pairs{futuresInversePair, btcUSDC, ethUSD}, enabled: currency.Pairs{futuresInversePair, ethUSD}, reads: [2]int32{1, 1}, reported: []string{"BTC_USDC"}, stored: currency.Pairs{futuresInversePair, ethUSD}},
		{name: "the only held contract quoted with an equal bid and ask, not enabled", held: currency.Pairs{btcUSDC}, enabled: currency.Pairs{}, reads: [2]int32{1, 1}, reported: []string{"BTC_USDC"}},
		{name: "a contract held but not enabled quoted with an equal bid and ask, with its ticker stored", held: currency.Pairs{futuresInversePair, btcUSDC}, enabled: currency.Pairs{futuresInversePair}, storedBefore: btcUSDC, reads: [2]int32{1, 1}, reported: []string{"BTC_USDC"}, stored: currency.Pairs{futuresInversePair}},
		{name: "contracts held but not enabled which the venue does not know", held: currency.Pairs{futuresInversePair, tonUSDT, ethUSDT, stethUSDT}, enabled: currency.Pairs{futuresInversePair, ethUSDT}, unknown: true, reads: [2]int32{3, 6}, reported: []string{"TON_USDT", "STETH_USDT"}, stored: currency.Pairs{futuresInversePair, ethUSDT}},
		{name: "an enabled contract the venue does not know and one held but not enabled quoted with an equal bid and ask", held: currency.Pairs{tonUSDT, btcUSDC, ethUSD}, enabled: currency.Pairs{tonUSDT, ethUSD}, unknown: true, reads: [2]int32{2, 4}, err: errFuturesRequestFailed, mentions: []string{"TON_USDT"}, reported: []string{"BTC_USDC"}, stored: currency.Pairs{ethUSD}},
		{name: "an enabled contract quoted with an equal bid and ask and one held but not enabled the venue does not know", held: currency.Pairs{btcUSDC, ethUSD, stethUSDT}, enabled: currency.Pairs{btcUSDC, ethUSD}, unknown: true, reads: [2]int32{2, 4}, err: ticker.ErrBidEqualsAsk, mentions: []string{"BTC_USDC"}, reported: []string{"STETH_USDT"}, stored: currency.Pairs{ethUSD}},
		{name: "the catalogue read refused", held: currency.Pairs{futuresInversePair, ethUSDT}, enabled: currency.Pairs{futuresInversePair, ethUSDT}, refused: true, reads: [2]int32{1, 2}, err: request.ErrBadStatus, mentions: []string{"418"}},
		{name: "the ticker list read refused in the venue's reply", held: currency.Pairs{futuresInversePair, ethUSDT}, enabled: currency.Pairs{futuresInversePair, ethUSDT}, refusedTickers: [2]int{http.StatusOK, http.StatusOK}},
		{name: "the ticker list read refused by status", held: currency.Pairs{futuresInversePair, ethUSDT}, enabled: currency.Pairs{futuresInversePair, ethUSDT}, refusedTickers: [2]int{http.StatusTeapot, http.StatusTeapot}},
		{name: "the ticker list read refused in the venue's reply after a poll that stored tickers", held: currency.Pairs{futuresInversePair, ethUSDT}, enabled: currency.Pairs{futuresInversePair, ethUSDT}, refusedTickers: [2]int{0, http.StatusOK}, reads: [2]int32{1, 1}, stored: currency.Pairs{futuresInversePair, ethUSDT}},
		{name: "the ticker list read refused by status after a poll that stored tickers", held: currency.Pairs{futuresInversePair, ethUSDT}, enabled: currency.Pairs{futuresInversePair, ethUSDT}, refusedTickers: [2]int{0, http.StatusTeapot}, reads: [2]int32{1, 1}, stored: currency.Pairs{futuresInversePair, ethUSDT}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bySymbol := hiddenRoutes
			if tc.unknown {
				bySymbol = unknownRoutes
			}
			first := futuresHandler(t, append([]futuresRoute{
				{method: http.MethodGet, path: "contract/ticker", data: listed},
				{method: http.MethodGet, path: "contract/detail/country", data: catalogue},
			}, bySymbol...)...)
			later := futuresHandler(t, futuresRoute{method: http.MethodGet, path: "contract/ticker", data: listedLater})
			var polls atomic.Int32
			venue, reads := countCatalogueReads(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/api/v1/contract/ticker" && r.URL.RawQuery != "":
					t.Errorf("the ticker list should be read whole, not for %s", r.URL.RawQuery)
					http.Error(w, "unexpected query", http.StatusBadRequest)
				case tc.refused && r.URL.Path == "/api/v1/contract/detail/country" && r.URL.RawQuery == "":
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
			ex.Name = testExchangeName(t)
			require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, tc.held, false), "StorePairs must not error")
			require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, tc.enabled, true), "StorePairs must not error")
			var before *ticker.Price
			if !tc.storedBefore.IsEmpty() {
				require.NoError(t, ticker.ProcessTicker(&ticker.Price{Pair: tc.storedBefore, ExchangeName: ex.Name, AssetType: asset.Futures, Last: 1}), "ProcessTicker must not error")
				var err error
				before, err = ticker.GetTicker(ex.Name, tc.storedBefore, asset.Futures)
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
						for _, symbol := range tc.reported {
							assert.NotContainsf(t, err.Error(), symbol, "the error on poll %d should leave out %s, which is not enabled", poll+1, symbol)
						}
					}
				}
				assert.Equalf(t, int32(poll+1), polls.Load(), "the ticker list should be read once on each poll, by poll %d", poll+1)
				assert.Equalf(t, tc.reads[poll], reads.Load(), "contract details should be read only for contracts not yet read, by poll %d", poll+1)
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
						exp := quotes[poll][p]
						exp.ExchangeName = ex.Name
						assert.Equalf(t, &exp, result, "the %s ticker should carry poll %d's quote", p, poll+1)
						kept[p] = result
					case p.Equal(tc.storedBefore):
						if assert.NoErrorf(t, err, "the ticker stored for %s should be kept on poll %d", p, poll+1) {
							assert.Equalf(t, before, result, "the ticker stored for %s before the polls should be left as it was on poll %d", p, poll+1)
						}
					case tc.held.Contains(p, true):
						assert.ErrorIsf(t, err, ticker.ErrTickerNotFound, "no ticker should be stored for %s on poll %d, held but failing on each poll", p, poll+1)
					default:
						assert.ErrorIsf(t, err, ticker.ErrTickerNotFound, "no ticker should be stored for %s on poll %d, which the exchange does not hold", p, poll+1)
					}
				}
			}
			var reported []string
			for _, status := range tc.refusedTickers {
				if status == 0 {
					reported = append(reported, tc.reported...)
				}
			}
			assertReported(t, ex, reported)
		})
	}

	// BTC_USDC is listed after TON_USDT, so its ticker fails only once the call has ended
	for _, tc := range []struct {
		name     string
		query    string
		enabled  currency.Pairs
		err      error
		reported []string
	}{
		{name: "cancelled while the catalogue is read", enabled: currency.Pairs{tonUSDT}, err: context.Canceled},
		{name: "cancelled while a contract the catalogue leaves out is read", query: "symbol=TON_USDT", enabled: currency.Pairs{tonUSDT, btcUSDC}, err: context.Canceled},
		{name: "cancelled while a contract held but not enabled which the catalogue leaves out is read", query: "symbol=TON_USDT", enabled: currency.Pairs{}, err: context.Canceled, reported: []string{"BTC_USDC"}},
		{name: "past its deadline while a contract held but not enabled which the catalogue leaves out is read", query: "symbol=TON_USDT", enabled: currency.Pairs{}, err: context.DeadlineExceeded, reported: []string{"BTC_USDC"}},
		{name: "past a deadline with a cause while a contract held but not enabled which the catalogue leaves out is read", query: "symbol=TON_USDT", enabled: currency.Pairs{}, err: errors.New("the sync took too long"), reported: []string{"BTC_USDC"}},
	} {
		t.Run("the call "+tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, venue := cancelDuringCatalogueRead(t, tc.query, futuresHandler(t,
					futuresRoute{method: http.MethodGet, path: "contract/ticker", data: listed},
					futuresRoute{method: http.MethodGet, path: "contract/detail/country", data: catalogue},
				))
				if tc.err != context.Canceled {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeoutCause(t.Context(), time.Second, tc.err)
					defer cancel()
				}
				ex := newPrivateTestExchange(t, venue)
				ex.Name = testExchangeName(t)
				require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, currency.Pairs{tonUSDT, btcUSDC}, false), "StorePairs must not error")
				require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, tc.enabled, true), "StorePairs must not error")
				err := ex.UpdateTickers(ctx, asset.Futures)
				assert.ErrorIs(t, err, tc.err, "UpdateTickers should return why the call ended")
				if symbol, ok := strings.CutPrefix(tc.query, "symbol="); ok {
					assert.ErrorContains(t, err, symbol, "the error should name the contract being read when the call ended")
				}
				if tc.enabled.Contains(btcUSDC, true) {
					assert.ErrorIs(t, err, ticker.ErrBidEqualsAsk, "an enabled contract's failure should be returned beside the call's end")
				} else {
					assert.NotErrorIs(t, err, ticker.ErrBidEqualsAsk, "a failure other than the call's end should not be returned for a contract not enabled")
				}
				assertReported(t, ex, tc.reported)
			})
		})
	}
}

func TestUpdateOrderbook(t *testing.T) {
	t.Parallel()
	// The REST orderbook carries the venue's own timestamp and update id, not the local clock's time and a zero id
	t.Run("venue time is stamped", func(t *testing.T) {
		t.Parallel()
		ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"lastUpdateId":123456,"bids":[["20000","1"]],"asks":[["20001","2"]],"timestamp":1736409765000}`))
		}))
		ex.Name = testExchangeName(t)
		btc := currency.NewBTCUSDT()
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{btc}, false), "storing available pairs must not error")
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{btc}, true), "storing enabled pairs must not error")

		result, err := ex.UpdateOrderbook(t.Context(), btc, asset.Spot)
		require.NoError(t, err, "UpdateOrderbook must not error")
		assert.False(t, result.InsertedAt.IsZero(), "the book should record when it was loaded")
		result.InsertedAt = time.Time{}
		exp := &orderbook.Book{
			Bids:              orderbook.Levels{{Price: 20000, Amount: 1}},
			Asks:              orderbook.Levels{{Price: 20001, Amount: 2}},
			Exchange:          ex.Name,
			Pair:              btc,
			Asset:             asset.Spot,
			LastUpdated:       time.UnixMilli(1736409765000),
			LastUpdateID:      123456,
			ValidateOrderbook: true,
			RestSnapshot:      true,
		}
		assert.Equal(t, exp, result, "the book should carry the venue's time and update id, not the local clock's")
	})

	_, err := e.UpdateOrderbook(t.Context(), spotTradablePair, asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported, "UpdateOrderbook must refuse an unsupported asset")

	_, err = e.UpdateOrderbook(t.Context(), currency.EMPTYPAIR, asset.Spot)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "UpdateOrderbook must refuse an empty pair")

	testRefusalReturned(t, func(ctx context.Context, ex *Exchange, p currency.Pair, a asset.Item) error {
		_, err := ex.UpdateOrderbook(ctx, p, a)
		return err
	})

	t.Run("spot", func(t *testing.T) {
		t.Parallel()
		ex := newIsolatedTestExchange(t)
		sent := time.Now()
		result, err := ex.UpdateOrderbook(t.Context(), spotTradablePair, asset.Spot)
		require.NoError(t, err, "UpdateOrderbook must not error for spot")
		assert.False(t, result.InsertedAt.IsZero(), "the spot book should record when it was loaded")
		if !mockTests {
			assertWrapperLiveBook(t, result, ex.Name, spotTradablePair, asset.Spot, sent)
			return
		}
		result.InsertedAt = time.Time{}
		exp := &orderbook.Book{
			Bids: orderbook.Levels{
				{Price: 87664.31, Amount: 2.871336},
				{Price: 87664.3, Amount: 0.00252586},
				{Price: 87664.07, Amount: 0.00227572},
				{Price: 87664.06, Amount: 0.178936},
				{Price: 87663.92, Amount: 0.00235885},
			},
			Asks: orderbook.Levels{
				{Price: 87664.7, Amount: 0.011425},
				{Price: 87665.2, Amount: 4.99764},
				{Price: 87665.21, Amount: 0.329528},
				{Price: 87665.22, Amount: 0.461048},
				{Price: 87666.04, Amount: 0.00241828},
			},
			Exchange:          ex.Name,
			Pair:              spotTradablePair,
			Asset:             asset.Spot,
			LastUpdated:       time.UnixMilli(1767209913314),
			LastUpdateID:      56222810347,
			ValidateOrderbook: true,
			RestSnapshot:      true,
		}
		assert.Equal(t, exp, result, "the spot book should be loaded")
	})

	t.Run("futures", func(t *testing.T) {
		t.Parallel()
		ex := newIsolatedTestExchange(t)
		sent := time.Now()
		result, err := ex.UpdateOrderbook(t.Context(), futuresTradablePair, asset.Futures)
		require.NoError(t, err, "UpdateOrderbook must not error for futures")
		assert.False(t, result.InsertedAt.IsZero(), "the futures book should record when it was loaded")
		if !mockTests {
			assertWrapperLiveBook(t, result, ex.Name, futuresTradablePair, asset.Futures, sent)
			return
		}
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
	})

	t.Run("every level of a futures book", func(t *testing.T) {
		t.Parallel()
		// MEXC sends more levels than a spot book's 1,000, and not as many of each side
		asks := make(orderbook.Levels, 1500)
		sent := make([]string, len(asks))
		for i := range asks {
			asks[i] = orderbook.Level{Price: 80564 + float64(i), Amount: 10, OrderCount: 1}
			sent[i] = "[" + strconv.Itoa(80564+i) + ",10,1]"
		}
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "contract/depth/BTC_USDT",
			data:   `{"asks":[` + strings.Join(sent, ",") + `],"bids":[[80563,20,2]],"version":42904904540,"timestamp":1792843031070}`,
		}), liveUnavailable)
		ex.Name = testExchangeName(t)
		result, err := ex.UpdateOrderbook(t.Context(), futuresTradablePair, asset.Futures)
		require.NoError(t, err, "UpdateOrderbook must not error for futures")
		assert.Equal(t, asks, result.Asks, "every ask should be loaded")
		assert.Equal(t, orderbook.Levels{{Price: 80563, Amount: 20, OrderCount: 2}}, result.Bids, "every bid should be loaded")
	})

	for a, tc := range map[asset.Item]struct {
		venue http.HandlerFunc
		pair  currency.Pair
	}{
		asset.Spot: {spotHandler(t, spotRoute{
			method: http.MethodGet, path: "depth", params: url.Values{"symbol": {"BTCUSDT"}, "limit": {"1000"}}, public: true,
			reply: `{"lastUpdateId":123456,"bids":[["20000","1"]],"asks":[["20001","2"]],"timestamp":1736409765000}`,
		}), currency.NewBTCUSDT()},
		asset.Futures: {futuresHandler(t, futuresRoute{
			method: http.MethodGet, path: "contract/depth/BTC_USDT", data: `{"asks":[[80564,10,1]],"bids":[[80563,20,2]],"version":42904904540,"timestamp":1792843031070}`,
		}), futuresTradablePair},
	} {
		t.Run("a "+a.String()+" book of an unformatted pair", func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, tc.venue, liveUnavailable)
			ex.Name = testExchangeName(t)
			result, err := ex.UpdateOrderbook(t.Context(), unformattedPair, a)
			require.NoError(t, err, "UpdateOrderbook must not error")
			assert.Equal(t, tc.pair, result.Pair, "the book should name the pair in MEXC's form")
		})
	}

	for name, tc := range map[string]struct {
		data string
		err  error
	}{
		"absent data":     {"", common.ErrNoResponse},
		"null data":       {"null", common.ErrNoResponse},
		"a price of zero": {`{"asks":[[80564,10,1]],"bids":[[0,20,2]],"version":42904904540,"timestamp":1792843031070}`, orderbook.ErrPriceZero},
	} {
		t.Run("a futures book reply with "+name, func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{method: http.MethodGet, path: "contract/depth/BTC_USDT", data: tc.data}), liveUnavailable)
			_, err := ex.UpdateOrderbook(t.Context(), futuresTradablePair, asset.Futures)
			assert.ErrorIs(t, err, tc.err, "UpdateOrderbook should report what is wrong with the reply")
		})
	}
}

// assertWrapperLiveBook checks a book requested from the live venue at sent is the pair's, recent and uncrossed, with
// levels in price order
func assertWrapperLiveBook(t *testing.T, book *orderbook.Book, exchangeName string, pair currency.Pair, a asset.Item, sent time.Time) {
	t.Helper()
	assert.Equal(t, exchangeName, book.Exchange, "the book should carry the exchange's name")
	assert.Truef(t, book.Pair.Equal(pair), "the book should carry %s", pair)
	assert.Equal(t, a, book.Asset, "the book should carry its asset")
	assert.Positive(t, book.LastUpdateID, "the book should carry the venue's update id")
	assert.WithinRange(t, book.LastUpdated, sent.Add(-time.Minute), time.Now().Add(time.Minute), "the book should carry the venue's recent time")
	if !assert.NotEmpty(t, book.Bids, "the book should hold bids") || !assert.NotEmpty(t, book.Asks, "the book should hold asks") {
		return
	}
	assert.Less(t, book.Bids[0].Price, book.Asks[0].Price, "the best bid should be below the best ask")
	for i := 1; i < len(book.Bids); i++ {
		assert.Lessf(t, book.Bids[i].Price, book.Bids[i-1].Price, "bid %d should be priced below the one before it", i)
	}
	for i := 1; i < len(book.Asks); i++ {
		assert.Greaterf(t, book.Asks[i].Price, book.Asks[i-1].Price, "ask %d should be priced above the one before it", i)
	}
	for _, l := range append(slices.Clone(book.Bids), book.Asks...) {
		assert.Positivef(t, l.Amount, "the level at %v should carry an amount", l.Price)
	}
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
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetHistoricCandles must refuse an empty pair")

	_, err = e.GetHistoricCandles(t.Context(), spotTradablePair, asset.Spot, kline.FifteenSecond, startTime, endTime)
	require.ErrorIs(t, err, kline.ErrCannotConstructInterval, "an interval no spot interval builds must be refused")

	_, err = e.GetHistoricCandles(t.Context(), spotTradablePair, asset.Spot, kline.FiveMin, endTime, startTime)
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetHistoricCandles must refuse a window ending before it starts")

	_, err = e.GetHistoricCandles(t.Context(), spotTradablePair, asset.Options, kline.FiveMin, startTime, endTime)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetHistoricCandles must refuse an unsupported asset")

	_, err = e.GetHistoricCandles(t.Context(), spotTradablePair, asset.Spot, kline.EightHour, startTime, endTime)
	require.ErrorIs(t, err, kline.ErrUnsupportedInterval, "the futures only eight hour interval must be refused for spot")

	start, end := futuresWindow()
	_, err = e.GetHistoricCandles(t.Context(), futuresTradablePair, asset.Futures, kline.FifteenSecond, start, end)
	require.ErrorIs(t, err, kline.ErrCannotConstructInterval, "an interval no futures interval builds must be refused")

	// The window is widened to whole candles: the venue drops a candle the window starts part-way through
	t.Run("spot", func(t *testing.T) {
		t.Parallel()
		result, err := e.GetHistoricCandles(t.Context(), spotTradablePair, asset.Spot, kline.FiveMin, startTime, endTime)
		require.NoError(t, err, "GetHistoricCandles must not error for spot")
		dashed := currency.NewPairWithDelimiter(spotTradablePair.Base.String(), spotTradablePair.Quote.String(), currency.DashDelimiter)
		fromDashed, err := e.GetHistoricCandles(t.Context(), dashed, asset.Spot, kline.FiveMin, startTime, endTime)
		require.NoError(t, err, "GetHistoricCandles must not error for a dashed spot pair")
		assert.Equal(t, result, fromDashed, "GetHistoricCandles should format a spot pair for the venue")
		if !mockTests {
			assertWrapperLiveCandles(t, result, spotTradablePair, asset.Spot, kline.FiveMin, startTime, endTime)
			return
		}
		exp := &kline.Item{
			Exchange: e.Name,
			Pair:     spotTradablePair,
			Asset:    asset.Spot,
			Interval: kline.FiveMin,
			Candles: []kline.Candle{
				{Time: time.UnixMilli(1767204000000), Open: 87621.27, High: 87683.93, Low: 87570, Close: 87667.2, Volume: 26.68976225},
				{Time: time.UnixMilli(1767204300000), Open: 87667.2, High: 87904.15, Low: 87635.56, Close: 87868.15, Volume: 72.17327432},
			},
		}
		assert.Equal(t, exp, result, "the spot candles should be mapped")
	})

	// Ten minute and two hour spot candles are built from the venue's five minute and hourly ones over the window widened to
	// whole candles; the two hour window is moved back so that each of its candles has closed when run live
	for _, tc := range []struct {
		interval, source kline.Interval
		start, end       time.Time
		exp              []kline.Candle
	}{
		{
			interval: kline.TenMin, source: kline.FiveMin, start: startTime, end: endTime,
			exp: []kline.Candle{{Time: time.UnixMilli(1767204000000), Open: 87621.27, High: 87904.15, Low: 87570, Close: 87868.15, Volume: 98.86303657}},
		},
		{
			interval: kline.TwoHour, source: kline.OneHour, start: startTime.Add(-2 * time.Hour), end: endTime.Add(-2 * time.Hour),
			exp: []kline.Candle{{Time: time.UnixMilli(1767196800000), Open: 87950.4, High: 88052.66, Low: 87405.97, Close: 87621.27, Volume: 1295.68253489}},
		},
	} {
		t.Run("spot "+tc.interval.Short(), func(t *testing.T) {
			t.Parallel()
			result, err := e.GetHistoricCandles(t.Context(), spotTradablePair, asset.Spot, tc.interval, tc.start, tc.end)
			require.NoErrorf(t, err, "GetHistoricCandles must build %s spot candles", tc.interval.Short())
			if mockTests {
				exp := &kline.Item{Exchange: e.Name, Pair: spotTradablePair, Asset: asset.Spot, Interval: tc.interval, Candles: tc.exp}
				assert.Equalf(t, exp, result, "GetHistoricCandles should build %s spot candles from the %s ones", tc.interval.Short(), tc.source.Short())
				return
			}
			req, err := e.GetKlineRequest(spotTradablePair, asset.Spot, tc.interval, tc.start, tc.end, false)
			require.NoErrorf(t, err, "GetKlineRequest must not error for %s", tc.interval.Short())
			source, err := e.GetHistoricCandles(t.Context(), spotTradablePair, asset.Spot, tc.source, req.Start, req.End)
			require.NoErrorf(t, err, "GetHistoricCandles must not error for %s spot candles", tc.source.Short())
			built, err := source.ConvertToNewInterval(tc.interval)
			require.NoErrorf(t, err, "ConvertToNewInterval must not error for %s", tc.interval.Short())
			assert.Equalf(t, built, result, "GetHistoricCandles should build %s spot candles from the %s ones", tc.interval.Short(), tc.source.Short())
		})
	}

	// Ten minute and two hour candles are built from the venue's five minute and hourly ones, from the start of the candle a
	// window starts in
	for _, tc := range []struct{ interval, source kline.Interval }{{kline.TenMin, kline.FiveMin}, {kline.TwoHour, kline.OneHour}} {
		t.Run("futures "+tc.interval.Short(), func(t *testing.T) {
			t.Parallel()
			source, err := e.GetHistoricCandles(t.Context(), futuresTradablePair, asset.Futures, tc.source, start, end)
			require.NoErrorf(t, err, "GetHistoricCandles must not error for %s futures candles", tc.source.Short())
			built, err := source.ConvertToNewInterval(tc.interval)
			require.NoErrorf(t, err, "ConvertToNewInterval must not error for %s", tc.interval.Short())
			for _, window := range [][2]time.Time{{start, end}, {start.Add(time.Minute), end.Add(-time.Minute)}} {
				t.Run(window[0].UTC().Format("15:04")+" to "+window[1].UTC().Format("15:04"), func(t *testing.T) {
					t.Parallel()
					result, err := e.GetHistoricCandles(t.Context(), futuresTradablePair, asset.Futures, tc.interval, window[0], window[1])
					require.NoErrorf(t, err, "GetHistoricCandles must build %s futures candles from %s to %s", tc.interval.Short(), window[0], window[1])
					assert.Equalf(t, built, result, "GetHistoricCandles should build %s futures candles from %s to %s", tc.interval.Short(), window[0], window[1])
				})
			}
		})
	}

	t.Run("futures pair formatted", func(t *testing.T) {
		t.Parallel()
		formatted, err := e.GetHistoricCandles(t.Context(), futuresTradablePair, asset.Futures, kline.OneHour, start, end)
		require.NoError(t, err, "GetHistoricCandles must not error for futures candles")
		result, err := e.GetHistoricCandles(t.Context(), currency.NewBTCUSDT(), asset.Futures, kline.OneHour, start, end)
		require.NoError(t, err, "GetHistoricCandles must not error for an unformatted futures pair")
		assert.Equal(t, formatted, result, "GetHistoricCandles should format a futures pair for the venue")
	})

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
	for _, p := range []currency.Pair{futuresTradablePair, futuresInversePair} {
		t.Run(p.String(), func(t *testing.T) {
			t.Parallel()
			result, err := e.GetHistoricCandles(t.Context(), p, asset.Futures, kline.OneHour, start, end)
			require.NoErrorf(t, err, "GetHistoricCandles must not error for %s", p)
			if mockTests {
				assert.Equalf(t, exp[p], result, "the %s candles should be mapped", p)
				return
			}
			assertWrapperLiveCandles(t, result, p, asset.Futures, kline.OneHour, start, end)
		})
	}

	for a, pair := range map[asset.Item]currency.Pair{asset.Spot: spotTradablePair, asset.Futures: futuresTradablePair} {
		testWindowBefore1970Refused(t, a.String(), func(ctx context.Context, ex *Exchange, start, end time.Time) error {
			_, err := ex.GetHistoricCandles(ctx, pair, a, kline.OneHour, start, end)
			return err
		})
		t.Run(a.String()+" first candle opening before 1970 is refused", func(t *testing.T) {
			t.Parallel()
			// 2 January 1970 falls in the week from Monday 29 December 1969
			start := time.Date(1970, time.January, 2, 0, 0, 0, 0, time.UTC)
			_, err := newUnsentTestExchange(t).GetHistoricCandles(t.Context(), pair, a, kline.OneWeek, start, start.AddDate(0, 1, 0))
			assert.ErrorIs(t, err, common.ErrTimeBeforeUnixEpoch, "GetHistoricCandles should refuse the window before sending it")
		})
	}
}

// assertWrapperLiveCandles checks candles read from the live venue are the pair's, one an interval apart from the start of the
// window, each with a positive volume and its open and close between its low and high
func assertWrapperLiveCandles(t *testing.T, result *kline.Item, pair currency.Pair, a asset.Item, interval kline.Interval, start, end time.Time) {
	t.Helper()
	assert.Truef(t, result.Pair.Equal(pair), "the candles should carry %s", pair)
	assert.Equal(t, a, result.Asset, "the candles should carry their asset")
	assert.Equal(t, interval, result.Interval, "the candles should carry their interval")
	require.NotEmpty(t, result.Candles, "candles must be returned")
	assert.Truef(t, result.Candles[0].Time.Equal(start.Truncate(interval.Duration())), "the first candle should open at the start of the candle the window starts in, not at %s", result.Candles[0].Time)
	for i, c := range result.Candles {
		if i > 0 {
			assert.Equalf(t, interval.Duration(), c.Time.Sub(result.Candles[i-1].Time), "candle %d should open an interval after the one before it", i)
		}
		assert.Truef(t, c.Time.Before(end), "candle %d should open before the window's end", i)
		assert.Positivef(t, c.Low, "candle %d should carry its low", i)
		assert.LessOrEqualf(t, c.Low, min(c.Open, c.Close), "candle %d's low should not be above its open or close", i)
		assert.GreaterOrEqualf(t, c.High, max(c.Open, c.Close), "candle %d's high should not be below its open or close", i)
		assert.Positivef(t, c.Volume, "candle %d should carry its volume", i)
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
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetHistoricCandlesExtended must refuse an empty pair")

	startTime, endTime := recentWindow()
	_, err = e.GetHistoricCandlesExtended(t.Context(), spotTradablePair, asset.Spot, kline.FifteenSecond, startTime, endTime)
	require.ErrorIs(t, err, kline.ErrCannotConstructInterval, "an interval no spot interval builds must be refused")

	_, err = e.GetHistoricCandlesExtended(t.Context(), spotTradablePair, asset.Spot, kline.EightHour, startTime, endTime)
	require.ErrorIs(t, err, kline.ErrUnsupportedInterval, "the futures only eight hour interval must be refused for spot")

	for _, interval := range []kline.Interval{kline.FiveMin, kline.TenMin} {
		t.Run("unsupported asset for "+interval.Short()+" candles", func(t *testing.T) {
			t.Parallel()
			_, err := e.GetHistoricCandlesExtended(t.Context(), spotTradablePair, asset.Options, interval, startTime, endTime)
			assert.ErrorIs(t, err, asset.ErrNotSupported, "GetHistoricCandlesExtended should refuse an unsupported asset")
		})
	}

	t.Run("spot", func(t *testing.T) {
		t.Parallel()
		result, err := e.GetHistoricCandlesExtended(t.Context(), spotTradablePair, asset.Spot, kline.FiveMin, startTime, endTime)
		require.NoError(t, err, "GetHistoricCandlesExtended must not error for spot")
		dashed := currency.NewPairWithDelimiter(spotTradablePair.Base.String(), spotTradablePair.Quote.String(), currency.DashDelimiter)
		fromDashed, err := e.GetHistoricCandlesExtended(t.Context(), dashed, asset.Spot, kline.FiveMin, startTime, endTime)
		require.NoError(t, err, "GetHistoricCandlesExtended must not error for a dashed spot pair")
		assert.Equal(t, result.Candles, fromDashed.Candles, "GetHistoricCandlesExtended should format a spot pair for the venue")
		if !mockTests {
			assertWrapperLiveCandles(t, result, spotTradablePair, asset.Spot, kline.FiveMin, startTime, endTime)
			return
		}
		exp := &kline.Item{
			Exchange: e.Name,
			Pair:     spotTradablePair,
			Asset:    asset.Spot,
			Interval: kline.FiveMin,
			Candles: []kline.Candle{
				{Time: time.UnixMilli(1767204000000), Open: 87621.27, High: 87683.93, Low: 87570, Close: 87667.2, Volume: 26.68976225},
				{Time: time.UnixMilli(1767204300000), Open: 87667.2, High: 87904.15, Low: 87635.56, Close: 87868.15, Volume: 72.17327432},
			},
		}
		assert.Equal(t, exp, result, "the spot candles should be mapped")
	})

	// These compare with GetHistoricCandles, whose candles TestGetHistoricCandles pins
	for _, tc := range []struct {
		interval   kline.Interval
		start, end time.Time
	}{
		{interval: kline.TenMin, start: startTime, end: endTime},
		{interval: kline.TwoHour, start: startTime.Add(-2 * time.Hour), end: endTime.Add(-2 * time.Hour)},
	} {
		t.Run("spot "+tc.interval.Short(), func(t *testing.T) {
			t.Parallel()
			regular, err := e.GetHistoricCandles(t.Context(), spotTradablePair, asset.Spot, tc.interval, tc.start, tc.end)
			require.NoErrorf(t, err, "GetHistoricCandles must build %s spot candles", tc.interval.Short())
			result, err := e.GetHistoricCandlesExtended(t.Context(), spotTradablePair, asset.Spot, tc.interval, tc.start, tc.end)
			require.NoErrorf(t, err, "GetHistoricCandlesExtended must build %s spot candles", tc.interval.Short())
			assert.Equalf(t, regular, result, "GetHistoricCandlesExtended should build the %s spot candles GetHistoricCandles does", tc.interval.Short())
		})
	}

	start, end := futuresWindow()
	for _, interval := range []kline.Interval{kline.TenMin, kline.TwoHour} {
		t.Run("futures "+interval.Short(), func(t *testing.T) {
			t.Parallel()
			regular, err := e.GetHistoricCandles(t.Context(), futuresTradablePair, asset.Futures, interval, start, end)
			require.NoErrorf(t, err, "GetHistoricCandles must build %s futures candles", interval.Short())
			result, err := e.GetHistoricCandlesExtended(t.Context(), futuresTradablePair, asset.Futures, interval, start, end)
			require.NoErrorf(t, err, "GetHistoricCandlesExtended must build %s futures candles", interval.Short())
			assert.Equalf(t, regular, result, "GetHistoricCandlesExtended should build the %s futures candles GetHistoricCandles does", interval.Short())
		})
	}

	t.Run("futures pair formatted", func(t *testing.T) {
		t.Parallel()
		hourly, err := e.GetHistoricCandles(t.Context(), futuresTradablePair, asset.Futures, kline.OneHour, start, end)
		require.NoError(t, err, "GetHistoricCandles must not error for futures candles")
		result, err := e.GetHistoricCandlesExtended(t.Context(), currency.NewBTCUSDT(), asset.Futures, kline.OneHour, start, end)
		require.NoError(t, err, "GetHistoricCandlesExtended must not error for an unformatted futures pair")
		assert.Equal(t, hourly.Candles, result.Candles, "GetHistoricCandlesExtended should format a futures pair for the venue")
	})

	t.Run("futures", func(t *testing.T) {
		t.Parallel()
		result, err := e.GetHistoricCandlesExtended(t.Context(), futuresInversePair, asset.Futures, kline.OneHour, start, end)
		require.NoError(t, err, "GetHistoricCandlesExtended must not error for futures")
		if !mockTests {
			assertWrapperLiveCandles(t, result, futuresInversePair, asset.Futures, kline.OneHour, start, end)
			return
		}
		assert.Equal(t, futuresInverseCandles(), result, "the futures candles should be mapped")
	})

	for a, pair := range map[asset.Item]currency.Pair{asset.Spot: spotTradablePair, asset.Futures: futuresTradablePair} {
		testWindowBefore1970Refused(t, a.String(), func(ctx context.Context, ex *Exchange, start, end time.Time) error {
			_, err := ex.GetHistoricCandlesExtended(ctx, pair, a, kline.OneHour, start, end)
			return err
		})
		t.Run(a.String()+" first candle opening before 1970 is refused", func(t *testing.T) {
			t.Parallel()
			// 2 January 1970 falls in the week from Monday 29 December 1969
			start := time.Date(1970, time.January, 2, 0, 0, 0, 0, time.UTC)
			_, err := newUnsentTestExchange(t).GetHistoricCandlesExtended(t.Context(), pair, a, kline.OneWeek, start, start.AddDate(50, 0, 0))
			assert.ErrorIs(t, err, common.ErrTimeBeforeUnixEpoch, "GetHistoricCandlesExtended should refuse the window before sending any of it")
		})
	}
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
	testRefusalReturned(t, func(ctx context.Context, ex *Exchange, _ currency.Pair, a asset.Item) error {
		_, err := ex.GetServerTime(ctx, a)
		return err
	})
	for _, tc := range []struct {
		name string
		a    asset.Item
		exp  time.Time
	}{
		{name: "no asset", a: asset.Empty, exp: time.UnixMilli(1767211150479)},
		{name: "spot", a: asset.Spot, exp: time.UnixMilli(1767211150479)},
		{name: "futures", a: asset.Futures, exp: time.UnixMilli(1792843031176)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			result, err := e.GetServerTime(t.Context(), tc.a)
			require.NoErrorf(t, err, "GetServerTime must not error for %q", tc.a)
			if mockTests {
				assert.Equalf(t, tc.exp, result, "GetServerTime should return the venue's time for %q", tc.a)
				return
			}
			assert.WithinRangef(t, result, start.Add(-10*time.Second), time.Now().Add(10*time.Second), "GetServerTime should return the venue's current time for %q", tc.a)
		})
	}
}

func TestUpdateOrderExecutionLimits(t *testing.T) {
	t.Parallel()
	err := e.UpdateOrderExecutionLimits(t.Context(), asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported, "UpdateOrderExecutionLimits must refuse an unsupported asset")

	for a, handler := range map[asset.Item]http.HandlerFunc{
		asset.Spot:    spotHandler(t, spotRoute{method: http.MethodGet, path: "exchangeInfo", public: true, reply: `{"symbols":[]}`}),
		asset.Futures: futuresHandler(t, futuresRoute{method: http.MethodGet, path: "contract/detail/country", data: `[]`}),
	} {
		t.Run(a.String()+" without a symbol listed", func(t *testing.T) {
			t.Parallel()
			err := newPrivateTestExchange(t, handler).UpdateOrderExecutionLimits(t.Context(), a)
			assert.ErrorIs(t, err, limits.ErrEmptyLevels, "UpdateOrderExecutionLimits should report that it loaded no limits")
		})
	}
	testRefusalReturned(t, func(ctx context.Context, ex *Exchange, _ currency.Pair, a asset.Item) error {
		return ex.UpdateOrderExecutionLimits(ctx, a)
	})
	testUnsplitSymbolRefused(t, func(ctx context.Context, ex *Exchange) error {
		return ex.UpdateOrderExecutionLimits(ctx, asset.Futures)
	})

	// Loads the PERCENT_PRICE_BY_SIDE band as ratios to the last price: a buy may be priced up to
	// lastPrice*(1+bidMultiplierUp) and a sell down to lastPrice*(1-askMultiplierDown).
	t.Run("percent price by side", func(t *testing.T) {
		t.Parallel()
		ex := newPrivateTestExchange(t, spotHandler(t, spotRoute{
			method: http.MethodGet,
			path:   "exchangeInfo",
			public: true,
			reply: `{"symbols":[{"symbol":"LIMBANDUSDT","status":"1","baseAsset":"LIMBAND","baseAssetPrecision":2,` +
				`"quoteAsset":"USDT","quotePrecision":4,"quoteAssetPrecision":4,"orderTypes":["LIMIT","MARKET"],"isSpotTradingAllowed":true,` +
				`"quoteAmountPrecision":"1","baseSizePrecision":"0","maxQuoteAmount":"2000000","quoteAmountPrecisionMarket":"1","maxQuoteAmountMarket":"100000",` +
				`"filters":[{"filterType":"PERCENT_PRICE_BY_SIDE","bidMultiplierUp":"0.2","askMultiplierDown":"0.1"}]},` +
				`{"symbol":"LIMOWNUSDT","status":"1","baseAsset":"LIMOWN","baseAssetPrecision":2,"quoteAsset":"USDT","quotePrecision":5,` +
				`"quoteAssetPrecision":3,"orderTypes":["LIMIT"],"isSpotTradingAllowed":true,"quoteAmountPrecision":"7","baseSizePrecision":"0.5","maxQuoteAmount":"900","filters":[]},` +
				`{"symbol":"LIMNONEUSDT","status":"1","baseAsset":"LIMNONE","baseAssetPrecision":2,"quoteAsset":"USDT","quotePrecision":4,` +
				`"quoteAssetPrecision":4,"orderTypes":["LIMIT"],"isSpotTradingAllowed":true,"quoteAmountPrecision":"1","filters":[]}]}`,
		}))
		ex.Name = testExchangeName(t)
		require.NoError(t, ex.UpdateOrderExecutionLimits(t.Context(), asset.Spot), "UpdateOrderExecutionLimits must not error")
		// A symbol without the filter carries no band, and LIMOWNUSDT's figures all differ, so one read for another shows
		for pair, exp := range map[currency.Pair]limits.MinMaxLevel{
			currency.NewPair(currency.NewCode("LIMBAND"), currency.USDT): {
				PriceStepIncrementSize:  0.0001,
				MultiplierUp:            1.2,
				MultiplierDown:          0.9,
				MinimumQuoteAmount:      1,
				MaximumQuoteAmount:      2000000,
				AmountStepIncrementSize: 0.01,
				QuoteStepIncrementSize:  0.0001,
				MinNotional:             1,
			},
			currency.NewPair(currency.NewCode("LIMNONE"), currency.USDT): {
				PriceStepIncrementSize:  0.0001,
				MinimumQuoteAmount:      1,
				AmountStepIncrementSize: 0.01,
				QuoteStepIncrementSize:  0.0001,
				MinNotional:             1,
			},
			currency.NewPair(currency.NewCode("LIMOWN"), currency.USDT): {
				PriceStepIncrementSize:  math.Pow(10, -5),
				MinimumBaseAmount:       0.5,
				MinimumQuoteAmount:      7,
				MaximumQuoteAmount:      900,
				AmountStepIncrementSize: 0.01,
				QuoteStepIncrementSize:  0.001,
				MinNotional:             7,
			},
		} {
			result, err := ex.GetOrderExecutionLimits(asset.Spot, pair)
			require.NoErrorf(t, err, "GetOrderExecutionLimits must not error for %s", pair)
			assert.Falsef(t, result.UpdatedAt.IsZero(), "the %s limits should record when they were loaded", pair)
			result.UpdatedAt = time.Time{}
			exp.Key = key.NewExchangeAssetPair(ex.Name, asset.Spot, pair)
			assert.Equalf(t, exp, result, "the %s limits should be the symbol's", pair)
		}
	})

	t.Run("spot", func(t *testing.T) {
		t.Parallel()
		ex := newIsolatedTestExchange(t)
		require.NoError(t, ex.UpdateOrderExecutionLimits(t.Context(), asset.Spot), "UpdateOrderExecutionLimits must not error for spot")
		result, err := ex.GetOrderExecutionLimits(asset.Spot, spotTradablePair)
		require.NoError(t, err, "GetOrderExecutionLimits must not error for spot")
		assert.False(t, result.UpdatedAt.IsZero(), "the spot limits should record when they were loaded")
		if mockTests {
			result.UpdatedAt = time.Time{}
			// The price tick is 10^-quotePrecision, not the quoteAmountPrecision value, which is the minimum quote order amount
			exp := limits.MinMaxLevel{
				Key:                     key.NewExchangeAssetPair(ex.Name, asset.Spot, spotTradablePair),
				PriceStepIncrementSize:  0.01,
				MultiplierUp:            1.005,
				MultiplierDown:          0.995,
				MinimumBaseAmount:       0.000001,
				MinimumQuoteAmount:      1,
				MaximumQuoteAmount:      4000000,
				AmountStepIncrementSize: 1e-8,
				QuoteStepIncrementSize:  0.01,
				MinNotional:             1,
			}
			assert.Equal(t, exp, result, "the spot limits should be the symbol's")
			return
		}
		info, err := ex.GetSymbols(t.Context(), []string{spotTradablePair.String()})
		require.NoError(t, err, "GetSymbols must not error")
		require.Len(t, info.Symbols, 1, "GetSymbols must return the symbol asked for")
		symbol := info.Symbols[0]
		require.NotNil(t, symbol, "GetSymbols must return the symbol's details")
		require.Equal(t, spotTradablePair.String(), symbol.Symbol, "GetSymbols must return the symbol asked for")
		assert.Equal(t, math.Pow(10, -symbol.QuotePrecision), result.PriceStepIncrementSize, "the price tick should be 10^-quotePrecision")
		assert.Equal(t, math.Pow(10, -symbol.BaseAssetPrecision), result.AmountStepIncrementSize, "the base amount step should be 10^-baseAssetPrecision")
		assert.Equal(t, math.Pow(10, -symbol.QuoteAssetPrecision), result.QuoteStepIncrementSize, "the quote amount step should be 10^-quoteAssetPrecision")
		assert.Equal(t, symbol.QuoteAmountPrecision.Float64(), result.MinimumQuoteAmount, "quoteAmountPrecision should be the minimum quote amount")
		assert.Equal(t, symbol.QuoteAmountPrecision.Float64(), result.MinNotional, "quoteAmountPrecision should be the minimum notional")
		assert.Equal(t, symbol.BaseSizePrecision.Float64(), result.MinimumBaseAmount, "baseSizePrecision should be the minimum base amount")
		assert.Equal(t, symbol.MaxQuoteAmount.Float64(), result.MaximumQuoteAmount, "maxQuoteAmount should be the maximum quote amount")
		assert.Less(t, result.MinimumQuoteAmount, result.MaximumQuoteAmount, "the minimum quote amount should be below the maximum")
		// Every spot symbol carries the band live
		assert.Greater(t, result.MultiplierUp, 1.0, "MultiplierUp should be 1+bidMultiplierUp")
		assert.Greater(t, result.MultiplierDown, 0.0, "MultiplierDown should be 1-askMultiplierDown")
		assert.Less(t, result.MultiplierDown, 1.0, "MultiplierDown should be 1-askMultiplierDown")
	})

	t.Run("futures", func(t *testing.T) {
		t.Parallel()
		ex := newIsolatedTestExchange(t)
		require.NoError(t, ex.UpdateOrderExecutionLimits(t.Context(), asset.Futures), "UpdateOrderExecutionLimits must not error for futures")
		result, err := ex.GetOrderExecutionLimits(asset.Futures, futuresTradablePair)
		require.NoError(t, err, "GetOrderExecutionLimits must not error for futures")
		assert.False(t, result.UpdatedAt.IsZero(), "the futures limits should record when they were loaded")
		if mockTests {
			result.UpdatedAt = time.Time{}
			// The contract's price unit is the price tick and its volume unit the amount step; limit orders are capped at the
			// larger of its order caps and market orders at its maximum volume, and its size is the multiplier
			exp := limits.MinMaxLevel{
				Key:                     key.NewExchangeAssetPair(ex.Name, asset.Futures, futuresTradablePair),
				PriceStepIncrementSize:  0.1,
				MultiplierDecimal:       0.0001,
				MinimumBaseAmount:       1,
				MaximumBaseAmount:       2500000,
				AmountStepIncrementSize: 1,
				MarketMinQty:            1,
				MarketMaxQty:            400000,
				MarketStepIncrementSize: 1,
			}
			assert.Equal(t, exp, result, "the futures limits should be the contract's")
			return
		}
		contracts, err := ex.GetFuturesContracts(t.Context(), futuresTradablePair)
		require.NoError(t, err, "GetFuturesContracts must not error")
		require.Len(t, contracts, 1, "the contract must be returned")
		c := contracts[0]
		require.Equal(t, futuresTradablePair.String(), c.Symbol, "GetFuturesContracts must return the contract asked for")
		assert.Positive(t, c.PriceUnit, "the contract should carry its price unit")
		assert.Equal(t, c.PriceUnit, result.PriceStepIncrementSize, "the price tick should be the contract's price unit")
		assert.Equal(t, c.VolumeUnit, result.AmountStepIncrementSize, "the amount step should be the contract's volume unit")
		assert.Equal(t, c.VolumeUnit, result.MarketStepIncrementSize, "the market amount step should be the contract's volume unit")
		assert.Equal(t, c.MinVolume, result.MinimumBaseAmount, "the minimum amount should be the contract's minimum volume")
		assert.Equal(t, c.MinVolume, result.MarketMinQty, "the market order minimum should be the contract's minimum volume")
		assert.Equal(t, max(c.LimitMaxVolume, c.MaxVolume), result.MaximumBaseAmount, "the maximum amount should be the larger limit order cap")
		assert.Equal(t, c.MaxVolume, result.MarketMaxQty, "the market order cap should be the contract's maximum volume")
		assert.Equal(t, c.ContractSize, result.MultiplierDecimal, "the multiplier should be the contract size")
	})

	t.Run("a contract capped below its size and one with a delivery time", func(t *testing.T) {
		t.Parallel()
		ex := newPrivateTestExchange(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "contract/detail/country",
			data: `[{"symbol":"CAT_USDT","contractSize":100000,"volUnit":1,"priceUnit":1e-9,"minVol":1,"maxVol":9500,"limitMaxVol":9500,"riskIncrVol":14000},` +
				`{"symbol":"JEMSTOCK_USDT","contractSize":0.01,"volUnit":1,"priceUnit":0.001,"minVol":1,"maxVol":1237600,"limitMaxVol":1237600,` +
				`"openingTime":1796213520000,"deliveryTime":1798441200232}]`,
		}))
		ex.Name = testExchangeName(t)
		require.NoError(t, ex.UpdateOrderExecutionLimits(t.Context(), asset.Futures), "UpdateOrderExecutionLimits must not error")
		result, err := ex.GetOrderExecutionLimits(asset.Futures, currency.NewPair(currency.NewCode("CAT"), currency.USDT))
		require.NoError(t, err, "GetOrderExecutionLimits must not error for CAT_USDT")
		assert.Equal(t, 9500.0, result.MaximumBaseAmount, "an order should be capped at MEXC's maximum volume")
		result, err = ex.GetOrderExecutionLimits(asset.Futures, currency.NewPair(currency.NewCode("JEMSTOCK"), currency.USDT))
		require.NoError(t, err, "GetOrderExecutionLimits must not error for JEMSTOCK_USDT")
		assert.Equal(t, time.UnixMilli(1796213520000), result.Listed, "the contract should be listed from its opening time")
		assert.Equal(t, time.UnixMilli(1798441200232), result.Delisting, "the contract should be delisted at its delivery time")
	})

	for name, tc := range map[string]struct {
		catalogue string
		exp       map[currency.Pair]limits.MinMaxLevel
	}{
		// A null entry names no contract, so the contracts beside it hold the only limits loaded
		"futures catalogue with a null entry": {
			catalogue: wrapperCatalogueWithNull(t),
			exp: map[currency.Pair]limits.MinMaxLevel{
				futuresTradablePair: {
					PriceStepIncrementSize:  0.1,
					MultiplierDecimal:       0.0001,
					MinimumBaseAmount:       1,
					MaximumBaseAmount:       2500000,
					AmountStepIncrementSize: 1,
					MarketMinQty:            1,
					MarketMaxQty:            400000,
					MarketStepIncrementSize: 1,
				},
				futuresInversePair: {
					PriceStepIncrementSize:  0.1,
					MultiplierDecimal:       100,
					MinimumBaseAmount:       1,
					MaximumBaseAmount:       2800,
					AmountStepIncrementSize: 1,
					MarketMinQty:            1,
					MarketMaxQty:            2800,
					MarketStepIncrementSize: 1,
				},
			},
		},
		"futures contracts of different units, minimums and caps, one without a limit order cap": {
			catalogue: `[{"symbol":"LIMA_USDT","contractSize":0.01,"volUnit":2,"priceUnit":0.5,"minVol":4,"maxVol":900,"openingTime":1796213520000,"deliveryTime":1798441200232},` +
				`{"symbol":"LIMB_USDT","contractSize":10,"volUnit":5,"priceUnit":0.25,"minVol":15,"maxVol":300,"limitMaxVol":600}]`,
			exp: map[currency.Pair]limits.MinMaxLevel{
				currency.NewPairWithDelimiter("LIMA", "USDT", "_"): {
					PriceStepIncrementSize:  0.5,
					MultiplierDecimal:       0.01,
					MinimumBaseAmount:       4,
					MaximumBaseAmount:       900,
					AmountStepIncrementSize: 2,
					MarketMinQty:            4,
					MarketMaxQty:            900,
					MarketStepIncrementSize: 2,
					Listed:                  time.UnixMilli(1796213520000),
					Delisting:               time.UnixMilli(1798441200232),
				},
				currency.NewPairWithDelimiter("LIMB", "USDT", "_"): {
					PriceStepIncrementSize:  0.25,
					MultiplierDecimal:       10,
					MinimumBaseAmount:       15,
					MaximumBaseAmount:       600,
					AmountStepIncrementSize: 5,
					MarketMinQty:            15,
					MarketMaxQty:            300,
					MarketStepIncrementSize: 5,
				},
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := newPrivateTestExchange(t, futuresHandler(t, futuresRoute{method: http.MethodGet, path: "contract/detail/country", data: tc.catalogue}))
			ex.Name = testExchangeName(t)
			require.NoError(t, ex.UpdateOrderExecutionLimits(t.Context(), asset.Futures), "UpdateOrderExecutionLimits must not error")
			for pair, exp := range tc.exp {
				result, err := ex.GetOrderExecutionLimits(asset.Futures, pair)
				require.NoErrorf(t, err, "GetOrderExecutionLimits must not error for %s", pair)
				result.UpdatedAt = time.Time{}
				exp.Key = key.NewExchangeAssetPair(ex.Name, asset.Futures, pair)
				assert.Equalf(t, exp, result, "the %s limits should be the contract's", pair)
			}
		})
	}
}

func TestContextWithCredentials(t *testing.T) {
	t.Parallel()
	first := &accounts.Credentials{Key: "first-key", Secret: "first-secret", SubAccount: "first-sub", OneTimePassword: "123456"}
	second := &accounts.Credentials{Key: "second-key", Secret: "second-secret"}

	t.Run("without credentials", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		assert.Nil(t, ex.contextWithCredentials(t.Context()).Value(accounts.ContextCredentialsFlag), "contextWithCredentials should add no credentials when it finds none")
		_, err := ex.GetOrderInfo(t.Context(), "", currency.NewBTCUSDT(), asset.Futures)
		assert.ErrorIs(t, err, order.ErrOrderIDNotSet, "a call's own checks should come before the error for missing credentials")
	})
	t.Run("keeps the caller's cancellation", func(t *testing.T) {
		t.Parallel()
		ex := newPrivateTestExchange(t, spotHandler(t))
		ctx, cancel := context.WithCancel(t.Context())
		kept := ex.contextWithCredentials(ctx)
		require.NotNil(t, kept.Value(accounts.ContextCredentialsFlag), "contextWithCredentials must add the credentials it finds")
		cancel()
		assert.ErrorIs(t, kept.Err(), context.Canceled, "cancelling the caller's context should cancel the one returned")
	})

	btc, eth := currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)
	const (
		done         = `{"success":true,"code":0}`
		none         = `{"success":true,"code":0,"data":[]}`
		positions    = `{"success":true,"code":0,"data":[{"positionId":1,"symbol":"BTC_USDT","positionType":1,"openType":1,"state":1,"holdVol":5,"im":27.5,"leverage":20}]}`
		spotOrder    = `{"symbol":"BTCUSDT","orderId":"1","price":"0","origQty":"0","executedQty":"1","cummulativeQuoteQty":"100","type":"MARKET","side":"BUY","status":"FILLED","time":1704067200000}`
		futuresOrder = `{"success":true,"code":0,"data":{"orderId":"1","symbol":"BTC_USDT","vol":5,"dealVol":5,"side":1,"category":1,"orderType":5,"state":3,"createTime":1764563170653}}`
		cancelled    = `{"success":true,"code":0,"data":[{"orderId":1,"errorCode":0}]}`
	)
	listing := func(a asset.Item, pairs ...currency.Pair) *order.MultiOrderRequest {
		return &order.MultiOrderRequest{AssetType: a, Pairs: pairs, Side: order.AnySide, Type: order.AnyType}
	}
	cancel := func(c order.Cancel) func(context.Context, *Exchange) error {
		return func(ctx context.Context, ex *Exchange) error { return ex.CancelOrder(ctx, &c) }
	}
	cancelAll := func(a asset.Item, pair currency.Pair) func(context.Context, *Exchange) error {
		return func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelAllOrders(ctx, &order.Cancel{AssetType: a, Pair: pair})
			return err
		}
	}
	for name, tc := range map[string]struct {
		// replies answer the signed requests in turn, and the last of them any further ones
		replies []string
		call    func(context.Context, *Exchange) error
		// stored is the asset of the balance the call stores, if it stores one
		stored asset.Item
	}{
		"spot SubmitOrder": {
			replies: []string{`{"symbol":"BTCUSDT","orderId":"1","price":"0","origQty":"0","type":"MARKET","side":"BUY","transactTime":1704067200000}`, spotOrder},
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.SubmitOrder(ctx, &order.Submit{Exchange: ex.Name, Pair: btc, AssetType: asset.Spot, Side: order.Buy, Type: order.Market, QuoteAmount: 100})
				return err
			},
		},
		"futures SubmitOrder": {
			replies: []string{`{"success":true,"code":0,"data":1}`, `{"success":true,"code":0,"data":[{"positionType":1,"openType":1,"leverage":20}]}`, `{"success":true,"code":0,"data":{"orderId":"1","ts":1764563170653}}`},
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.SubmitOrder(ctx, &order.Submit{Exchange: ex.Name, Pair: btc, AssetType: asset.Futures, Side: order.Buy, Type: order.Limit, Price: 50000, Amount: 5})
				return err
			},
		},
		"futures SubmitOrder reducing a position": {
			replies: []string{`{"success":true,"code":0,"data":1}`, positions, `{"success":true,"code":0,"data":{"orderId":"1","ts":1764563170653}}`},
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.SubmitOrder(ctx, &order.Submit{Exchange: ex.Name, Pair: btc, AssetType: asset.Futures, Side: order.Sell, Type: order.Market, Amount: 5, ReduceOnly: true})
				return err
			},
		},
		"spot CancelOrder":                       {replies: []string{spotOrder}, call: cancel(order.Cancel{AssetType: asset.Spot, Pair: btc, OrderID: "1"})},
		"futures CancelOrder":                    {replies: []string{cancelled}, call: cancel(order.Cancel{AssetType: asset.Futures, OrderID: "1"})},
		"futures CancelOrder by client order ID": {replies: []string{cancelled}, call: cancel(order.Cancel{AssetType: asset.Futures, Pair: btc, ClientOrderID: "gct-1"})},
		"spot CancelAllOrders":                   {replies: []string{`{"code":200}`}, call: cancelAll(asset.Spot, currency.EMPTYPAIR)},
		"spot CancelAllOrders of a pair":         {replies: []string{`[]`}, call: cancelAll(asset.Spot, btc)},
		"futures CancelAllOrders":                {replies: []string{done}, call: cancelAll(asset.Futures, currency.EMPTYPAIR)},
		"GetFuturesPositionSummary": {
			replies: []string{none},
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.GetFuturesPositionSummary(ctx, &futures.PositionSummaryRequest{Asset: asset.Futures, Pair: btc})
				if errors.Is(err, futures.ErrNoPositionsFound) {
					return nil
				}
				return err
			},
		},
		"spot GetOrderInfo": {
			replies: []string{spotOrder, `[{"symbol":"BTCUSDT","id":"1","orderId":"1","price":"100","qty":"1","quoteQty":"100","commission":"0","commissionAsset":"USDT","time":1704067200000}]`},
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.GetOrderInfo(ctx, "1", btc, asset.Spot)
				return err
			},
		},
		"futures GetOrderInfo": {
			replies: []string{futuresOrder, none},
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.GetOrderInfo(ctx, "1", btc, asset.Futures)
				return err
			},
		},
		"spot GetActiveOrders": {
			replies: []string{`[]`, `[]`},
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.GetActiveOrders(ctx, listing(asset.Spot, btc, eth))
				return err
			},
		},
		"futures GetActiveOrders": {
			replies: []string{`{"success":true,"code":0,"data":` + futuresOrderPage(5000, futuresDefaultPageSizeLimit, 80000) + `}`, none},
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.GetActiveOrders(ctx, listing(asset.Futures, btc))
				return err
			},
		},
		"spot GetOrderHistory": {
			replies: []string{`[]`, `[]`},
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.GetOrderHistory(ctx, listing(asset.Spot, btc, eth))
				return err
			},
		},
		"futures GetOrderHistory": {
			replies: []string{none, none},
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.GetOrderHistory(ctx, listing(asset.Futures, btc, eth))
				return err
			},
		},
		"GetFuturesPositionOrders": {
			replies: []string{none, none},
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.GetFuturesPositionOrders(ctx, &futures.PositionsRequest{Asset: asset.Futures, Pairs: currency.Pairs{btc, btc}, StartDate: time.UnixMilli(1764563170653), EndDate: time.UnixMilli(1764566770653)})
				return err
			},
		},
		"SetLeverage": {
			replies: []string{positions, done, done},
			call: func(ctx context.Context, ex *Exchange) error {
				return ex.SetLeverage(ctx, asset.Futures, btc, margin.Isolated, 10, order.UnknownSide)
			},
		},
		"ChangePositionMargin": {
			replies: []string{positions, done},
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.ChangePositionMargin(ctx, &margin.PositionChangeRequest{Pair: btc, Asset: asset.Futures, MarginType: margin.Isolated, OriginalAllocatedMargin: 27.5, NewAllocatedMargin: 30})
				return err
			},
		},
		"GetAccountFundingHistory": {
			replies: []string{`[]`, `[]`},
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.GetAccountFundingHistory(ctx)
				return err
			},
		},
		"spot UpdateAccountBalances": {
			replies: []string{`{"accountType":"SPOT","balances":[{"asset":"USDT","free":"1000","locked":"0"}]}`},
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.UpdateAccountBalances(ctx, asset.Spot)
				return err
			},
			stored: asset.Spot,
		},
		"futures UpdateAccountBalances": {
			replies: []string{`{"success":true,"code":0,"data":[{"currency":"USDT","availableBalance":1000}]}`},
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.UpdateAccountBalances(ctx, asset.Futures)
				return err
			},
			stored: asset.Futures,
		},
	} {
		for _, loaded := range []bool{false, true} {
			how := "configured"
			if loaded {
				how = "loaded into the context's store"
			}
			t.Run(name+" with another account "+how, func(t *testing.T) {
				t.Parallel()
				var change func()
				var requests atomic.Int32
				opened := time.Now()
				ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
					body, err := io.ReadAll(r.Body)
					assert.NoError(t, err, "reading the request body should not error")
					switch {
					case r.Header.Get("ApiKey") != "":
						assertFuturesSigned(t, r, body, first, opened)
					case r.Header.Get("X-MEXC-APIKEY") != "":
						assertSpotSigned(t, r, body, first, opened)
					default:
						_, _ = w.Write([]byte(`{"success":true,"code":0,"data":` + futuresContractsReply + `}`))
						return
					}
					change()
					_, _ = w.Write([]byte(tc.replies[min(int(requests.Add(1)), len(tc.replies))-1]))
				}, liveUnavailable)
				ctx := t.Context()
				ex.SetCredentials(first)
				change = func() { ex.SetCredentials(second) }
				if loaded {
					ex.SetCredentials(second)
					store := new(accounts.ContextCredentialsStore)
					store.Load(first)
					ctx = context.WithValue(ctx, accounts.ContextCredentialsFlag, store)
					change = func() { store.Load(second) }
				}
				require.NoError(t, tc.call(ctx, ex), "the call must not error")
				require.GreaterOrEqual(t, int(requests.Load()), len(tc.replies), "the call must make each of its requests")
				if tc.stored != asset.Empty {
					balance, err := ex.Accounts.GetBalance("", first, tc.stored, currency.USDT)
					require.NoError(t, err, "a balance must be stored for the account the call started with")
					assert.Equal(t, 1000.0, balance.Total, "the balance stored should be the one read")
				}
			})
		}
	}
}

func TestUpdateAccountBalances(t *testing.T) {
	t.Parallel()
	// Reports free/locked as Total=free+locked, Hold=locked, Free=free. The account read answers SPOT, so an options
	// request is refused once it is read
	t.Run("free and locked arithmetic", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, spotHandler(t, spotRoute{
			method: http.MethodGet,
			path:   "account",
			reply:  `{"accountType":"SPOT","canTrade":true,"balances":[{"asset":"USDT","free":"10","locked":"3"}]}`,
		}), liveReadOnly)
		result, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		_, optionsErr := ex.UpdateAccountBalances(t.Context(), asset.Options)
		assert.ErrorIs(t, optionsErr, asset.ErrNotSupported, "UpdateAccountBalances should refuse an asset the account is not")
		if !mockTests {
			assertWrapperLiveBalances(t, result, asset.Spot)
			return
		}
		wrapperZeroBalanceTimes(t, result)
		exp := accounts.SubAccounts{{
			AssetType: asset.Spot,
			Balances:  accounts.CurrencyBalances{currency.USDT: {Currency: currency.USDT, Total: 13, Hold: 3, Free: 10}},
		}}
		assert.Equal(t, exp, result, "the spot balances should be mapped")
	})

	t.Run("futures", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "private/account/assets",
			data:   `[{"availableBalance":7},{"currency":"USDT","positionMargin":1.5,"frozenBalance":2,"availableBalance":10},{"currency":"","availableBalance":1},null]`,
		}), liveReadOnly)
		result, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error for futures")
		if !mockTests {
			assertWrapperLiveBalances(t, result, asset.Futures)
			return
		}
		wrapperZeroBalanceTimes(t, result)
		// A balance without a currency can't be added up with others, and a null one holds nothing
		exp := accounts.SubAccounts{{
			AssetType: asset.Futures,
			Balances:  accounts.CurrencyBalances{currency.USDT: {Currency: currency.USDT, Total: 13.5, Hold: 3.5, Free: 10}},
		}}
		assert.Equal(t, exp, result, "the futures balances should be mapped")
	})

	testRefusalReturned(t, func(ctx context.Context, ex *Exchange, _ currency.Pair, a asset.Item) error {
		_, err := ex.UpdateAccountBalances(ctx, a)
		return err
	})

	for a, handler := range map[asset.Item]http.HandlerFunc{
		asset.Spot:    spotHandler(t, spotRoute{method: http.MethodGet, path: "account", reply: `{"accountType":"SPOT","balances":[{"asset":"USDT","free":"10"}]}`}),
		asset.Futures: futuresHandler(t, futuresRoute{method: http.MethodGet, path: "private/account/assets", data: `[{"currency":"USDT","availableBalance":10}]`}),
	} {
		t.Run(a.String()+" balances which can't be stored", func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, handler, liveUnavailable)
			ex.Accounts = nil
			result, err := ex.UpdateAccountBalances(t.Context(), a)
			assert.ErrorIs(t, err, common.ErrNilPointer, "the failure to store the balances should be returned")
			assert.Len(t, result, 1, "the account read should be returned with it")
		})
	}

	t.Run("futures debt reported as borrowed", func(t *testing.T) {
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
		result, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error for futures")
		wrapperZeroBalanceTimes(t, result)
		exp := accounts.SubAccounts{{
			AssetType: asset.Futures,
			Balances: accounts.CurrencyBalances{
				currency.USDT: {Currency: currency.USDT, Total: 3.5, Hold: 3.5, Borrowed: 7.12345678},
				currency.USDC: {Currency: currency.USDC, Total: 20, Free: 20},
				currency.BTC:  {Currency: currency.BTC, Total: 0.5, Free: 0.5, Borrowed: 0.00012345},
			},
		}}
		assert.Equal(t, exp, result, "each currency's debt should be reported as borrowed")

		// The USDT debt is partly repaid and the BTC debt in full
		result, err = ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error for futures")
		wrapperZeroBalanceTimes(t, result)
		exp = accounts.SubAccounts{{
			AssetType: asset.Futures,
			Balances: accounts.CurrencyBalances{
				currency.USDT: {Currency: currency.USDT, Total: 3.5, Hold: 3.5, Borrowed: 3.5},
				currency.BTC:  {Currency: currency.BTC, Total: 0.5, Free: 0.5},
			},
		}}
		assert.Equal(t, exp, result, "a partly repaid debt should be reported as what is still owed, and a repaid one no longer")
		stored, err := ex.GetCachedSubAccounts(t.Context(), asset.Futures)
		require.NoError(t, err, "GetCachedSubAccounts must not error")
		wrapperZeroBalanceTimes(t, stored)
		assert.Equal(t, exp, stored, "a currency MEXC no longer lists should leave the stored balances")
	})
}

// wrapperZeroBalanceTimes clears the times saving the balances stamped them with, once checked
func wrapperZeroBalanceTimes(t *testing.T, subAccounts accounts.SubAccounts) {
	t.Helper()
	for _, s := range subAccounts {
		for c, b := range s.Balances {
			assert.Falsef(t, b.UpdatedAt.IsZero(), "the %s balance should record when it was updated", c)
			b.UpdatedAt = time.Time{}
			s.Balances[c] = b
		}
	}
}

// assertWrapperLiveBalances checks balances read from the live venue are one account's, of the asset asked for, each keyed by
// its currency, none negative and each totalling its free and held amounts
func assertWrapperLiveBalances(t *testing.T, result accounts.SubAccounts, a asset.Item) {
	t.Helper()
	require.Len(t, result, 1, "one account must be returned")
	require.NotNil(t, result[0], "the account must be returned")
	assert.Equal(t, a, result[0].AssetType, "the account should be the asset's")
	for c, b := range result[0].Balances {
		assert.Truef(t, b.Currency.Equal(c), "the %s balance should carry its currency", c)
		assert.GreaterOrEqualf(t, b.Free, 0.0, "the %s balance should not be negative", c)
		assert.GreaterOrEqualf(t, b.Hold, 0.0, "the %s balance should not hold a negative amount", c)
		assert.GreaterOrEqualf(t, b.Borrowed, 0.0, "the %s balance should not owe a negative amount", c)
		assert.InDeltaf(t, b.Free+b.Hold, b.Total, 1e-9*max(1, b.Total), "the %s balance's total should be its free and held amounts", c)
	}
}

func TestGetWithdrawalsHistory(t *testing.T) {
	t.Parallel()
	// Reports a withdrawal under the id the withdraw endpoint returns, with its fee, network and transaction hash.
	// The first record is MEXC's documented example, whose txId is null while the hash is already known; the
	// second carries txId as the hash plus an output index; the third has only txId, which is reported as sent;
	// the fourth, an internal transfer, has neither.
	t.Run("venue IDs are reported", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, spotHandler(t, spotRoute{
			method: http.MethodGet,
			path:   "capital/withdraw/history",
			reply: `[{"id":"bb17a2d452684f00a523c015d512a341","txId":null,"coin":"EOS","network":"EOS","address":"zzqqqqqqqqqq",` +
				`"amount":"10","transferType":0,"status":3,"transactionFee":"0","confirmNo":null,"applyTime":1665300874000,"remark":"",` +
				`"memo":"MX10086","transHash":"0x0ced593b8b5adc9f600334d0d7335456a7ed772ea5547beda7ffc4f33a065c","updateTime":1712134082000,` +
				`"coinId":"128f589271cb495b03e71e6323eb7be","vcoinId":"af42c6414b9a46c8869ce30fd51660f"},` +
				`{"id":"adcd1c8322154de691b815eedcd10c42","txId":"0xc8c918cd69b2246db493ef6225a72ffdc664f15b08da3e25c6879b271d05e9d0:0",` +
				`"coin":"USDC","network":"MATIC","address":"0xeE6C7a415995312ED52c53a0f8f03e165e0A5D62","amount":"2","transferType":0,` +
				`"status":7,"transactionFee":"1","applyTime":1664882739000,` +
				`"transHash":"0xc8c918cd69b2246db493ef6225a72ffdc664f15b08da3e25c6879b271d05e9d0","updateTime":1664882799000},` +
				`{"id":"f41a7c5e0b8d4e2f9a6c3b1d5e7f9a2c","txId":"b3c1e9d7a5f3e1c9b7a5f3e1c9d7b5a3f1e9c7b5a3d1f9e7c5b3a1d9f7e5c3b1:1",` +
				`"coin":"USDT","network":"TRX","address":"TXYZ","amount":"20","transferType":0,"status":7,"transactionFee":"0.125",` +
				`"applyTime":1664882739000,"updateTime":1664882799000},` +
				`{"id":"9c2d4e6f8a0b1c3d5e7f9a1b3c5d7e9f","txId":null,"coin":"USDT","network":"TRX","address":"someone@example.com",` +
				`"amount":"5","transferType":1,"status":7,"transactionFee":"0","applyTime":1664882739000,"updateTime":1664882799000}]`,
		}, spotRoute{method: http.MethodGet, path: "capital/deposit/hisrec", reply: `[]`}), liveReadOnly)
		history, err := ex.GetWithdrawalsHistory(t.Context(), currency.EMPTYCODE, asset.Spot)
		require.NoError(t, err, "GetWithdrawalsHistory must not error")
		funding, err := ex.GetAccountFundingHistory(t.Context())
		require.NoError(t, err, "GetAccountFundingHistory must not error")
		if !mockTests {
			assertWrapperLiveWithdrawals(t, history, currency.EMPTYCODE)
			assertWrapperLiveFunding(t, funding, ex.Name)
			return
		}
		exp := []exchange.WithdrawalHistory{
			{
				Status: "WAIT", TransferID: "bb17a2d452684f00a523c015d512a341", Timestamp: time.UnixMilli(1712134082000), Currency: "EOS",
				Amount: 10, TransferType: "withdrawal", CryptoToAddress: "zzqqqqqqqqqq", CryptoChain: "EOS",
				CryptoTxID: "0x0ced593b8b5adc9f600334d0d7335456a7ed772ea5547beda7ffc4f33a065c",
			},
			{
				Status: "SUCCESS", TransferID: "adcd1c8322154de691b815eedcd10c42", Timestamp: time.UnixMilli(1664882799000), Currency: "USDC",
				Amount: 2, Fee: 1, TransferType: "withdrawal", CryptoToAddress: "0xeE6C7a415995312ED52c53a0f8f03e165e0A5D62", CryptoChain: "MATIC",
				CryptoTxID: "0xc8c918cd69b2246db493ef6225a72ffdc664f15b08da3e25c6879b271d05e9d0",
			},
			{
				Status: "SUCCESS", TransferID: "f41a7c5e0b8d4e2f9a6c3b1d5e7f9a2c", Timestamp: time.UnixMilli(1664882799000), Currency: "USDT",
				Amount: 20, Fee: 0.125, TransferType: "withdrawal", CryptoToAddress: "TXYZ", CryptoChain: "TRX",
				CryptoTxID: "b3c1e9d7a5f3e1c9b7a5f3e1c9d7b5a3f1e9c7b5a3d1f9e7c5b3a1d9f7e5c3b1:1",
			},
			{
				Status: "SUCCESS", TransferID: "9c2d4e6f8a0b1c3d5e7f9a1b3c5d7e9f", Timestamp: time.UnixMilli(1664882799000), Currency: "USDT",
				Amount: 5, TransferType: "withdrawal", CryptoToAddress: "someone@example.com", CryptoChain: "TRX",
			},
		}
		assert.Equal(t, exp, history, "each withdrawal should be reported under its id, with its fee, network and hash")
		expFunding := make([]exchange.FundingHistory, len(exp))
		for i, w := range exp {
			expFunding[i] = exchange.FundingHistory{
				ExchangeName: ex.Name, Status: w.Status, TransferID: w.TransferID, Timestamp: w.Timestamp, Currency: w.Currency, Amount: w.Amount,
				Fee: w.Fee, TransferType: w.TransferType, CryptoToAddress: w.CryptoToAddress, CryptoTxID: w.CryptoTxID, CryptoChain: w.CryptoChain,
			}
		}
		assert.Equal(t, expFunding, funding, "the funding history should carry each withdrawal as GetWithdrawalsHistory reports it")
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
		ex := liveExchange(t, liveReadOnly)
		result, err := ex.GetWithdrawalsHistory(t.Context(), currency.BTC, asset.Empty)
		require.NoError(t, err, "GetWithdrawalsHistory must not error")
		assertWrapperLiveWithdrawals(t, result, currency.BTC)
	})
}

// assertWrapperLiveWithdrawals checks withdrawals read from the live venue each carry an id, a documented status, a positive
// amount and a fee, fall within the venue's default window and are of the currency asked for when one is
func assertWrapperLiveWithdrawals(t *testing.T, records []exchange.WithdrawalHistory, code currency.Code) {
	t.Helper()
	// MEXC returns the last seven days of records when no window is sent
	since, until := time.Now().AddDate(0, 0, -8), time.Now().Add(time.Minute)
	statuses := []string{"APPLY", "AUDITING", "WAIT", "PROCESSING", "WAIT_PACKAGING", "WAIT_CONFIRM", "SUCCESS", "FAILED", "CANCEL", "MANUAL"}
	for i := range records {
		r := &records[i]
		assert.NotEmptyf(t, r.TransferID, "withdrawal %d should carry its id", i)
		assert.Containsf(t, statuses, r.Status, "withdrawal %s should carry a documented status", r.TransferID)
		assert.Equalf(t, "withdrawal", r.TransferType, "withdrawal %s should be reported as one", r.TransferID)
		assert.NotEmptyf(t, r.Currency, "withdrawal %s should carry its currency", r.TransferID)
		if !code.IsEmpty() {
			assert.Truef(t, code.Equal(currency.NewCode(r.Currency)), "withdrawal %s should be of %s", r.TransferID, code)
		}
		assert.Positivef(t, r.Amount, "withdrawal %s should carry its amount", r.TransferID)
		assert.GreaterOrEqualf(t, r.Fee, 0.0, "withdrawal %s should not carry a negative fee", r.TransferID)
		assert.WithinRangef(t, r.Timestamp, since, until, "withdrawal %s should fall within the default window", r.TransferID)
	}
}

// assertWrapperLiveFunding checks funding records read from the live venue are each the exchange's deposit or withdrawal, with
// a documented status, a currency and a positive amount, within the venue's default window
func assertWrapperLiveFunding(t *testing.T, records []exchange.FundingHistory, exchangeName string) {
	t.Helper()
	// MEXC returns the last seven days of records when no window is sent
	since, until := time.Now().AddDate(0, 0, -8), time.Now().Add(time.Minute)
	statuses := map[string][]string{
		"deposit":    {"SMALL", "TIME_DELAY", "LARGE_DELAY", "PENDING", "SUCCESS", "AUDITING", "REJECTED", "REFUND", "PRE_SUCCESS", "INVALID", "RESTRICTED", "COMPLETED"},
		"withdrawal": {"APPLY", "AUDITING", "WAIT", "PROCESSING", "WAIT_PACKAGING", "WAIT_CONFIRM", "SUCCESS", "FAILED", "CANCEL", "MANUAL"},
	}
	for i := range records {
		r := &records[i]
		assert.Equalf(t, exchangeName, r.ExchangeName, "funding record %d should carry the exchange's name", i)
		if assert.Containsf(t, statuses, r.TransferType, "funding record %d should be a deposit or a withdrawal", i) {
			assert.Containsf(t, statuses[r.TransferType], r.Status, "funding record %d should carry a documented %s status", i, r.TransferType)
		}
		assert.NotEmptyf(t, r.Currency, "funding record %d should carry its currency", i)
		assert.Positivef(t, r.Amount, "funding record %d should carry its amount", i)
		assert.WithinRangef(t, r.Timestamp, since, until, "funding record %d should fall within the default window", i)
	}
}

func TestWithdrawalTransactionID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		withdrawal WithdrawalInfo
		exp        string
	}{
		{name: "the transaction hash when sent", withdrawal: WithdrawalInfo{TransactionHash: "0xhash", TransactionID: "0xhash:1"}, exp: "0xhash"},
		{name: "the transaction ID without a hash", withdrawal: WithdrawalInfo{TransactionID: "0xhash:1"}, exp: "0xhash:1"},
		{name: "nothing without either", withdrawal: WithdrawalInfo{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, withdrawalTransactionID(&tc.withdrawal), "withdrawalTransactionID should prefer the transaction hash to the transaction ID")
		})
	}
}

func TestGetAccountFundingHistory(t *testing.T) {
	t.Parallel()
	// Stamps the deposit at insertTime, not confirmTimes, which is a confirmation counter ("241")
	t.Run("deposit is stamped at its insert time", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, spotHandler(t, spotRoute{
			method: http.MethodGet,
			path:   "capital/deposit/hisrec",
			reply: `[{"amount":"1.5","coin":"USDT","network":"TRC20","status":5,` +
				`"address":"addr","txId":"txhash","confirmTimes":"241","insertTime":1704067200000}]`,
		}, spotRoute{method: http.MethodGet, path: "capital/withdraw/history", reply: `[]`}), liveReadOnly)
		result, err := ex.GetAccountFundingHistory(t.Context())
		require.NoError(t, err, "GetAccountFundingHistory must not error on a counter-valued confirmTimes")
		if !mockTests {
			assertWrapperLiveFunding(t, result, ex.Name)
			return
		}
		exp := []exchange.FundingHistory{{
			ExchangeName:    ex.Name,
			Status:          "SUCCESS",
			TransferID:      "txhash",
			Timestamp:       time.UnixMilli(1704067200000),
			Currency:        "USDT",
			Amount:          1.5,
			TransferType:    "deposit",
			CryptoToAddress: "addr",
		}}
		assert.Equal(t, exp, result, "the deposit should be stamped at its insert time and identified by its txId")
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
		result, err := ex.GetAccountFundingHistory(t.Context())
		require.NoError(t, err, "GetAccountFundingHistory must not error")
		assert.Empty(t, result, "no funding records should be returned when the venue lists none")
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, map[string]url.Values{"/api/v3/capital/deposit/hisrec": {}, "/api/v3/capital/withdraw/history": {}}, filters, "the deposit and withdrawal reads should send no filter")
	})

	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		assertSpotRefusalReturned(t, func(ex *Exchange) error {
			_, err := ex.GetAccountFundingHistory(t.Context())
			return err
		})
	})
	t.Run("a refusal of the withdrawals read is returned", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, spotHandler(t,
			spotRoute{method: http.MethodGet, path: "capital/deposit/hisrec", reply: `[]`},
			spotRoute{method: http.MethodGet, path: "capital/withdraw/history", status: http.StatusBadRequest, reply: `{"code":700002,"msg":"Signature for this request is not valid"}`},
		), liveUnavailable)
		_, err := ex.GetAccountFundingHistory(t.Context())
		assert.ErrorIs(t, err, request.ErrBadStatus, "GetAccountFundingHistory should return the venue's refusal")
	})
}

func TestGetRecentTrades(t *testing.T) {
	t.Parallel()
	testFuturesRequest(t, "futures trades of an unformatted pair", &futuresRoute{method: http.MethodGet, path: "contract/deals/BTC_USDT", query: "limit=100", data: "[]"}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetRecentTrades(ctx, unformattedPair, asset.Futures)
		return err
	})
	testRefusalReturned(t, func(ctx context.Context, ex *Exchange, p currency.Pair, a asset.Item) error {
		_, err := ex.GetRecentTrades(ctx, p, a)
		return err
	})

	// Reports the taker's side. MEXC documents isBuyerMaker as "was the buyer the maker?", so true means the taker
	// sold.
	t.Run("side is the taker side", func(t *testing.T) {
		t.Parallel()
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/api/v3/trades?symbol=BTCUSDT", r.URL.String(), "GetRecentTrades should read the recent trades list")
			_, _ = w.Write([]byte(`[{"price":"77234.92","qty":"0.1","time":1789251246575,"isBuyerMaker":true,"tradeType":"ASK"},{"price":"77234.93","qty":"0.1","time":1789251244778,"isBuyerMaker":false,"tradeType":"BID"}]`))
		}))
		exp := []trade.Data{
			{Exchange: e.Name, CurrencyPair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell, Price: 77234.92, Amount: 0.1, Timestamp: time.UnixMilli(1789251246575)},
			{Exchange: e.Name, CurrencyPair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Price: 77234.93, Amount: 0.1, Timestamp: time.UnixMilli(1789251244778)},
		}
		for _, pair := range []currency.Pair{currency.NewBTCUSDT(), unformattedPair} {
			t.Run(pair.String(), func(t *testing.T) {
				t.Parallel()
				recent, err := e.GetRecentTrades(t.Context(), pair, asset.Spot)
				require.NoError(t, err, "GetRecentTrades must not error")
				assert.Equal(t, exp, recent, "a buyer-maker trade should be a taker sell and a seller-maker trade a taker buy")
			})
		}
	})

	_, err := e.GetRecentTrades(t.Context(), currency.EMPTYPAIR, asset.Options)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetRecentTrades must reject an empty pair")

	_, err = e.GetRecentTrades(t.Context(), spotTradablePair, asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetRecentTrades must reject an asset it does not serve")

	t.Run("spot", func(t *testing.T) {
		t.Parallel()
		result, err := e.GetRecentTrades(t.Context(), spotTradablePair, asset.Spot)
		require.NoError(t, err, "GetRecentTrades must not error for spot")
		if !mockTests {
			assertWrapperLiveTrades(t, result, e.Name, spotTradablePair, asset.Spot, time.Now().Add(-time.Hour), time.Now().Add(time.Minute))
			return
		}
		// The venue sends a null id for every trade
		recorded := func(side order.Side, price, amount float64, ms int64) trade.Data {
			return trade.Data{Exchange: e.Name, CurrencyPair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: side, Price: price, Amount: amount, Timestamp: time.UnixMilli(ms)}
		}
		exp := []trade.Data{
			recorded(order.Buy, 87539.12, 0.01931913, 1767211404648),
			recorded(order.Sell, 87539.11, 0.01984594, 1767211404299),
			recorded(order.Sell, 87539.11, 0.00149058, 1767211404298),
			recorded(order.Buy, 87539.11, 0.01794711, 1767211404298),
			recorded(order.Buy, 87539.11, 0.00824198, 1767211404297),
		}
		assert.Equal(t, exp, result, "the spot trades should be mapped")
	})

	t.Run("futures", func(t *testing.T) {
		t.Parallel()
		result, err := e.GetRecentTrades(t.Context(), futuresTradablePair, asset.Futures)
		require.NoError(t, err, "GetRecentTrades must not error for futures")
		if !mockTests {
			assertWrapperLiveTrades(t, result, e.Name, futuresTradablePair, asset.Futures, time.Now().Add(-time.Hour), time.Now().Add(time.Minute))
			for i := range result {
				assert.NotEmptyf(t, result[i].TID, "futures trade %d should carry its ID", i)
			}
			return
		}
		// The taker's side is the trade's, and the amounts are in contracts
		recorded := func(id string, side order.Side, price, amount float64, ms int64) trade.Data {
			return trade.Data{TID: id, Exchange: e.Name, CurrencyPair: futuresTradablePair, AssetType: asset.Futures, Side: side, Price: price, Amount: amount, Timestamp: time.UnixMilli(ms)}
		}
		exp := []trade.Data{
			recorded("16745174629", order.Sell, 80565, 50, 1792843027529),
			recorded("16745174619", order.Buy, 80565.1, 6, 1792843027337),
			recorded("16745174618", order.Buy, 80565.1, 4, 1792843027337),
			recorded("16745174489", order.Sell, 80565, 6, 1792843026337),
			recorded("16745174482", order.Sell, 80565, 4, 1792843026336),
		}
		assert.Equal(t, exp, result, "the futures trades should be mapped")
	})

	for name, reply := range map[string]string{
		"a null futures trade first":                 `[null,{"p":80565,"v":50,"T":2,"O":1,"M":2,"cts":"1792843027529","t":1792843027529,"i":"16745174629"}]`,
		"a futures trade matched after its own time": `[{"p":80565,"v":50,"T":2,"O":1,"M":2,"cts":"1792843027530","t":1792843027529,"i":"16745174629"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{method: http.MethodGet, path: "contract/deals/BTC_USDT", query: "limit=100", data: reply}), liveUnavailable)
			result, err := ex.GetRecentTrades(t.Context(), futuresTradablePair, asset.Futures)
			require.NoError(t, err, "GetRecentTrades must not error")
			require.Len(t, result, 1, "only the trade MEXC lists must be returned")
			assert.Equal(t, "16745174629", result[0].TID, "the trade should be the one MEXC lists")
			assert.Equal(t, time.UnixMilli(1792843027529), result[0].Timestamp, "the trade should be stamped with its own time")
		})
	}
}

// assertWrapperLiveTrades checks trades read from the live venue are the pair's, each with the taker's side, a positive price
// and amount and a time inside the window
func assertWrapperLiveTrades(t *testing.T, result []trade.Data, exchangeName string, pair currency.Pair, a asset.Item, start, end time.Time) {
	t.Helper()
	require.NotEmptyf(t, result, "the live venue must return %s trades", pair)
	for i := range result {
		d := &result[i]
		assert.Equalf(t, exchangeName, d.Exchange, "trade %d should carry the exchange's name", i)
		assert.Truef(t, pair.Equal(d.CurrencyPair), "trade %d should be of %s, not %s", i, pair, d.CurrencyPair)
		assert.Equalf(t, a, d.AssetType, "trade %d should be a %s trade", i, a)
		assert.Containsf(t, []order.Side{order.Buy, order.Sell}, d.Side, "trade %d should carry the taker's side", i)
		assert.Positivef(t, d.Price, "trade %d should carry its price", i)
		assert.Positivef(t, d.Amount, "trade %d should carry its amount", i)
		assert.WithinRangef(t, d.Timestamp, start, end, "trade %d should fall within the window", i)
	}
}

func TestGetHistoricTrades(t *testing.T) {
	t.Parallel()
	// Reports the taker's side. MEXC documents m as "was the buyer the maker?", so true means the taker sold.
	t.Run("side is the taker side", func(t *testing.T) {
		t.Parallel()
		e := newSignedTestExchange(t, refuseRunawayWindows(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/api/v3/aggTrades", r.URL.Path, "GetHistoricTrades should read the aggregate trades")
			_, _ = w.Write([]byte(`[{"p":"77234.92","q":"0.1","T":1789251250000,"m":true,"M":true},{"p":"77234.93","q":"0.1","T":1789251248000,"m":false,"M":true}]`))
		}))
		end := time.UnixMilli(1789251250000)
		historic, err := e.GetHistoricTrades(t.Context(), currency.NewBTCUSDT(), asset.Spot, end.Add(-time.Minute), end)
		require.NoError(t, err, "GetHistoricTrades must not error")
		exp := []trade.Data{
			{Exchange: e.Name, CurrencyPair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Price: 77234.93, Amount: 0.1, Timestamp: time.UnixMilli(1789251248000)},
			{Exchange: e.Name, CurrencyPair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell, Price: 77234.92, Amount: 0.1, Timestamp: time.UnixMilli(1789251250000)},
		}
		assert.Equal(t, exp, historic, "a seller-maker aggregate trade should be a taker buy and a buyer-maker one a taker sell, oldest first")
	})

	t.Run("an unformatted pair", func(t *testing.T) {
		t.Parallel()
		marketDataTestSentRequest(t, `[]`, func(ex *Exchange) error {
			_, err := ex.GetHistoricTrades(t.Context(), unformattedPair, asset.Spot, time.Unix(1789251190, 0), time.Unix(1789251250, 0))
			return err
		}, "/api/v3/aggTrades", url.Values{"symbol": {"BTCUSDT"}, "startTime": {"1789251190000"}, "endTime": {"1789251250000"}, "limit": {"1000"}})
	})

	// Errors rather than return a partial window when more trades share one second inside the window than one
	// request returns.
	t.Run("overfull second is rejected", func(t *testing.T) {
		t.Parallel()
		second := time.Date(2026, 9, 23, 20, 0, 30, 0, time.UTC)
		// The venue holds 1001 trades in that second and answers newest first, at most limit of them, for
		// windows whose bounds it reads to the second. It refuses a third request, or a read that never stops
		// would end the run rather than fail the test.
		var mu sync.Mutex
		var windows [][2]int64
		ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			from, _ := strconv.ParseInt(q.Get("startTime"), 10, 64)
			to, _ := strconv.ParseInt(q.Get("endTime"), 10, 64)
			mu.Lock()
			windows = append(windows, [2]int64{from, to})
			reads := len(windows)
			mu.Unlock()
			if reads > 2 {
				http.Error(w, `{"code":-1,"msg":"too many aggTrades requests"}`, http.StatusBadRequest)
				return
			}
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
		start, end := second.Add(-time.Minute), second.Add(time.Minute)
		_, err := ex.GetHistoricTrades(t.Context(), currency.NewBTCUSDT(), asset.Spot, start, end)
		assert.ErrorIs(t, err, errTradesExceedPage, "a second holding more trades than a page should be rejected")
		mu.Lock()
		defer mu.Unlock()
		exp := [][2]int64{{start.UnixMilli(), end.UnixMilli()}, {second.UnixMilli(), second.UnixMilli() + 999}}
		assert.Equal(t, exp, windows, "the window, then the overfull second alone, should be read once each")
	})

	t.Run("a refused second is returned as an error", func(t *testing.T) {
		t.Parallel()
		var reads atomic.Int32
		ex := newPrivateTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			// A read going on past the refusal finds no trades, so it ends without an error
			if reads.Add(1) > 1 {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			http.Error(w, `{"code":-1121,"msg":"Invalid symbol."}`, http.StatusBadRequest)
		})
		second := time.Date(2026, 9, 23, 20, 0, 30, 0, time.UTC)
		trades, err := ex.GetHistoricTrades(t.Context(), currency.NewBTCUSDT(), asset.Spot, second, second.Add(500*time.Millisecond))
		assert.ErrorIs(t, err, request.ErrBadStatus, "a refused read of the window's one second should be returned")
		assert.Empty(t, trades, "no trades should be returned with an error")
	})

	for _, tc := range []struct {
		name string
		// pages are when the trades of each read were made, in seconds from the origin, and exp when those returned were
		pages [][]int
		exp   []int
	}{
		{name: "trades outside the window are left out and the others put in order", pages: [][]int{{61, 45, 30, 50, 0}}, exp: []int{30, 45, 50}},
		{
			name:  "trades outside a second read alone are left to the other reads",
			pages: [][]int{append(slices.Repeat([]int{40}, aggregatedTradesPageLimit-1), 39), {40, 39, 38}, {38}},
			exp:   append([]int{38, 39}, slices.Repeat([]int{40}, aggregatedTradesPageLimit-1)...),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			origin := time.Date(2026, 9, 23, 20, 0, 0, 0, time.UTC)
			var reads atomic.Int32
			ex := newPrivateTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
				read := int(reads.Add(1))
				if !assert.LessOrEqual(t, read, len(tc.pages), "GetHistoricTrades should make no more reads than the window needs") {
					_, _ = w.Write([]byte(`[]`))
					return
				}
				rows := make([]string, len(tc.pages[read-1]))
				for i, second := range tc.pages[read-1] {
					rows[i] = `{"p":"1","q":"1","T":` + strconv.FormatInt(origin.Add(time.Duration(second)*time.Second).UnixMilli(), 10) + `,"m":false,"M":true}`
				}
				_, _ = w.Write([]byte("[" + strings.Join(rows, ",") + "]"))
			})
			trades, err := ex.GetHistoricTrades(t.Context(), currency.NewBTCUSDT(), asset.Spot, origin.Add(250*time.Millisecond), origin.Add(time.Minute+500*time.Millisecond))
			require.NoError(t, err, "GetHistoricTrades must not error")
			seconds := make([]int, len(trades))
			for i := range trades {
				seconds[i] = int(trades[i].Timestamp.Sub(origin) / time.Second)
			}
			assert.Equal(t, tc.exp, seconds, "each trade in the window should be returned once, oldest first")
			assert.EqualValues(t, len(tc.pages), reads.Load(), "each read the window needs should be made")
		})
	}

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
			reads  int32
		}{
			// Pages end part-way through a second, which is read again on its own.
			{"three trades a second", every(time.Second, 3, 70*time.Minute), 70 * time.Minute, 25},
			// Each hour fits in one page, so neighbouring hours meet at a second both could claim.
			{"one trade every ten seconds", every(10*time.Second, 1, 2*time.Hour), 2 * time.Hour, 2},
			// The window starts part-way through a second holding more trades than a page, none of them in it.
			{"a full second before the window", append(every(time.Second, 1000, time.Second), origin.Add(time.Second).UnixMilli()), time.Second, 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				// The venue holds no recent trades, so only the latest end time asked for shows how far a future window is read
				var latest atomic.Int64
				handler, reads := countRequests(refuseRunawayWindows(func(w http.ResponseWriter, r *http.Request) {
					q := r.URL.Query()
					from, _ := strconv.ParseInt(q.Get("startTime"), 10, 64)
					to, _ := strconv.ParseInt(q.Get("endTime"), 10, 64)
					latest.Store(max(latest.Load(), to))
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
				ex := newSignedTestExchange(t, handler)
				// Starting and ending part-way through a second, as a caller's window may.
				start, end := origin.Add(250*time.Millisecond), origin.Add(tc.span+250*time.Millisecond)
				trades, err := ex.GetHistoricTrades(t.Context(), currency.NewBTCUSDT(), asset.Spot, start, end)
				require.NoError(t, err, "GetHistoricTrades must not error")
				assert.LessOrEqual(t, reads.Load(), tc.reads, "the window should be read in no more pages than its trades need")
				// Each trade's price is its index among the venue's trades, so the prices name which trades were
				// returned and in what order; a whole-record diff of thousands of trades would swamp a failure
				var exp, prices []float64
				for i, ms := range tc.stamps {
					if ms >= start.UnixMilli() && ms <= end.UnixMilli() {
						exp = append(exp, float64(i))
					}
				}
				for i := range trades {
					prices = append(prices, trades[i].Price)
				}
				assert.Equal(t, exp, prices, "every trade in the window should be returned once, oldest first")
				now := time.Now()
				recent, err := ex.GetHistoricTrades(t.Context(), currency.NewBTCUSDT(), asset.Spot, now.Add(-3*time.Minute), now.Add(2*time.Hour))
				require.NoError(t, err, "a window ending in the future must be read up to now")
				assert.WithinRange(t, time.UnixMilli(latest.Load()), now.Truncate(time.Second), time.Now(), "a window ending in the future should be read up to now")
				assert.Empty(t, recent, "no trade should fall in a window after the venue's last trade")
			})
		}
	})

	startTime, endTime := recentWindow()
	_, err := e.GetHistoricTrades(t.Context(), currency.EMPTYPAIR, asset.Options, startTime, endTime)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetHistoricTrades must reject an empty pair")
	_, err = e.GetHistoricTrades(t.Context(), spotTradablePair, asset.Options, startTime, endTime)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetHistoricTrades must reject an asset it does not serve")
	t.Run("no start", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetHistoricTrades(t.Context(), spotTradablePair, asset.Spot, time.Time{}, endTime)
		assert.ErrorIs(t, err, common.ErrDateUnset, "GetHistoricTrades should reject a window without a start")
	})

	t.Run("spot", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		t.Cleanup(cancel)
		result, err := e.GetHistoricTrades(ctx, spotTradablePair, asset.Spot, startTime, endTime)
		require.NoError(t, err, "GetHistoricTrades must not error for spot")
		if !mockTests {
			assertWrapperLiveTrades(t, result, e.Name, spotTradablePair, asset.Spot, startTime, endTime)
			assert.True(t, slices.IsSortedFunc(result, func(a, b trade.Data) int { return a.Timestamp.Compare(b.Timestamp) }), "the trades should be returned oldest first")
			return
		}
		// The venue sends null trade ids
		recorded := func(side order.Side, price, amount float64, ms int64) trade.Data {
			return trade.Data{Exchange: e.Name, CurrencyPair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: side, Price: price, Amount: amount, Timestamp: time.UnixMilli(ms)}
		}
		exp := []trade.Data{
			recorded(order.Sell, 87644.57, 0.00054193, 1767204402000),
			recorded(order.Buy, 87644.57, 0.00029805, 1767204402000),
			recorded(order.Sell, 87644.58, 0.65109611, 1767204403000),
			recorded(order.Sell, 87644.57, 0.01, 1767204403000),
			recorded(order.Buy, 87644.58, 0.61162371, 1767204403000),
		}
		assert.Equal(t, exp, result, "the aggregated trades in the window should be mapped, oldest first")
	})

	testWindowBefore1970Refused(t, asset.Spot.String(), func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetHistoricTrades(ctx, spotTradablePair, asset.Spot, start, end)
		return err
	})
}

func TestGetDepositAddress(t *testing.T) {
	t.Parallel()
	_, err := e.GetDepositAddress(t.Context(), currency.EMPTYCODE, "", "TON")
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetDepositAddress must reject an empty currency")

	// Without a pinned network the venue returns one address per network, so the first is taken; the destination tag
	// arrives as memo, which the field table documents, and as tag otherwise
	for _, tc := range []struct {
		name   string
		code   currency.Code
		chain  string
		params url.Values
		reply  string
		exp    *deposit.Address
		err    error
	}{
		{
			name:   "every network's address",
			code:   currency.USDT,
			params: url.Values{"coin": {"USDT"}},
			reply: `[{"coin":"USDT","network":"TRC20","address":"TXobiKkdciupZrhdvZyTSSLjE8CmZAufS","memo":null},` +
				`{"coin":"USDT","network":"BEP20(BSC)","address":"0xebe4804f7ecc22d5011c42e6ea1f2e6c891d89b","memo":null},` +
				`{"coin":"USDT","network":"ERC20","address":"0x3f4d1f43761b52fd594e5a77cd83cab6955e85b","memo":null}]`,
			exp: &deposit.Address{Address: "TXobiKkdciupZrhdvZyTSSLjE8CmZAufS", Chain: "TRC20"},
		},
		{
			name:   "tag sent as memo",
			code:   currency.NewCode("EOS"),
			params: url.Values{"coin": {"EOS"}},
			reply:  `[{"coin":"EOS","network":"EOS","address":"eosaddr","memo":"MX10068"}]`,
			exp:    &deposit.Address{Address: "eosaddr", Tag: "MX10068", Chain: "EOS"},
		},
		{
			name:   "tag sent as tag",
			code:   currency.NewCode("XRP"),
			chain:  "XRP",
			params: url.Values{"coin": {"XRP"}, "network": {"XRP"}},
			reply:  `[{"coin":"XRP","network":"XRP","address":"rxrpaddr","tag":"1234"}]`,
			exp:    &deposit.Address{Address: "rxrpaddr", Tag: "1234", Chain: "XRP"},
		},
		{name: "no address", code: currency.USDT, params: url.Values{"coin": {"USDT"}}, reply: `[]`, err: deposit.ErrAddressNotFound},
		{name: "no address on the network", code: currency.BTC, chain: "TON", params: url.Values{"coin": {"BTC"}, "network": {"TON"}}, reply: `[]`, err: deposit.ErrAddressNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newPrivateTestExchange(t, spotHandler(t, spotRoute{method: http.MethodGet, path: "capital/deposit/address", params: tc.params, reply: tc.reply}))
			result, err := ex.GetDepositAddress(t.Context(), tc.code, "", tc.chain)
			require.ErrorIs(t, err, tc.err, "GetDepositAddress must return the expected error")
			assert.Equal(t, tc.exp, result, "GetDepositAddress should return the expected address")
		})
	}

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		// BTC has no TON network: the venue lists no address for it, or refuses it with 10216, whose documented causes
		// include an unsupported network. An authentication refusal fails here
		result, err := ex.GetDepositAddress(t.Context(), currency.BTC, "", "TON")
		assert.Nil(t, result, "no address should be returned for BTC on the TON network")
		require.Error(t, err, "GetDepositAddress must not find an address for BTC on the TON network")
		if refusal, refused := tradeRefusal(err); refused {
			assert.Equal(t, tradeVenueRefusal{Code: 10216, Message: "no address available. Please try again later"}, refusal, "the venue should refuse BTC on the TON network as having no address")
			return
		}
		assert.ErrorIs(t, err, deposit.ErrAddressNotFound, "GetDepositAddress should find no address for BTC on the TON network")
	})
}

func TestFilterOrders(t *testing.T) {
	t.Parallel()
	btc, eth := currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)
	placed := time.UnixMilli(1704067200000)
	ex := new(Exchange)
	ex.Name = "MEXC"
	listed := []order.Detail{
		{OrderID: "buy", Pair: btc, Side: order.Buy, Type: order.Limit, Date: placed},
		{OrderID: "sell", Pair: btc, Side: order.Sell, Type: order.Limit, Date: placed},
		{OrderID: "buy of another pair", Pair: eth, Side: order.Buy, Type: order.Limit, Date: placed},
		{OrderID: "sell of another pair", Pair: eth, Side: order.Sell, Type: order.Limit, Date: placed},
		{OrderID: "market buy", Pair: btc, Side: order.Buy, Type: order.Market, Date: placed},
		{OrderID: "market sell", Pair: btc, Side: order.Sell, Type: order.Market, Date: placed},
		{OrderID: "earlier buy", Pair: btc, Side: order.Buy, Type: order.Limit, Date: placed.Add(-time.Hour)},
		{OrderID: "later sell", Pair: btc, Side: order.Sell, Type: order.Limit, Date: placed.Add(time.Hour)},
	}
	for side, exp := range map[order.Side][]string{
		order.AnySide: {"buy", "sell"},
		order.Buy:     {"buy"},
		order.Bid:     {"buy"},
		order.Long:    {"buy"},
		order.Sell:    {"sell"},
		order.Ask:     {"sell"},
		order.Short:   {"sell"},
	} {
		t.Run(side.String(), func(t *testing.T) {
			t.Parallel()
			r := order.MultiOrderRequest{
				AssetType: asset.Spot, Pairs: currency.Pairs{btc}, Side: side, Type: order.Limit,
				StartTime: placed.Add(-time.Minute), EndTime: placed.Add(time.Minute),
			}
			asked, orders := r, slices.Clone(listed)
			ids := make([]string, 0, len(exp))
			for _, o := range ex.filterOrders(&r, orders) {
				ids = append(ids, o.OrderID)
			}
			assert.Equal(t, exp, ids, "only the orders of the side, pair, type and times asked for should be returned")
			assert.Equal(t, asked, r, "the request should be left as it was given")
			assert.Equal(t, listed, orders, "the orders should be left as they were given")
		})
	}
}

func TestOrderDetailFromRESTOrder(t *testing.T) {
	t.Parallel()
	ex := newUnsentTestExchange(t)
	ethUSDT := currency.NewPair(currency.ETH, currency.USDT)
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{spotTradablePair, ethUSDT}, false), "StorePairs must not error")
	o := &OrderDetail{Symbol: "ETHUSDT", OrderID: "1", ClientOrderID: "c1", Price: 2500, OriginalQuantity: 2, Type: "LIMIT", Side: "BUY", Status: "NEW", Time: types.Time(time.UnixMilli(1736409765000))}
	exp := order.Detail{
		Price: 2500, Amount: 2, RemainingAmount: 2, CostAsset: currency.USDT, Exchange: ex.Name, OrderID: "1", ClientOrderID: "c1", Type: order.Limit, Side: order.Buy,
		Status: order.New, AssetType: asset.Spot, Date: time.UnixMilli(1736409765000), LastUpdated: time.UnixMilli(1736409765000), TimeInForce: order.GoodTillCancel,
	}
	for name, tc := range map[string]struct {
		symbol string
		pair   currency.Pair
	}{
		"a symbol held as an available pair": {symbol: "ETHUSDT", pair: ethUSDT},
		"a symbol not held":                  {symbol: "DOGEUSDT", pair: spotTradablePair},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			listed, want := *o, exp
			listed.Symbol, want.Pair = tc.symbol, tc.pair
			detail, err := ex.orderDetailFromRESTOrder(&listed, spotTradablePair)
			require.NoError(t, err, "orderDetailFromRESTOrder must not error")
			assert.Equal(t, want, detail, "the order should be of its own symbol's pair, or of the pair asked for when that isn't held")
		})
	}
}

func TestGetActiveOrders(t *testing.T) {
	t.Parallel()
	// One order whose symbol is no longer in the available pairs (delisted with a working order, or a catalogue
	// not yet refreshed) does not sink the whole listing. The catalogued order must still be returned.
	t.Run("uncatalogued symbol is tolerated", func(t *testing.T) {
		t.Parallel()
		e := newPrivateTestExchange(t, spotHandler(t, spotRoute{
			method: http.MethodGet,
			path:   "openOrders",
			params: url.Values{"symbol": {"BTCUSDT"}},
			reply:  `[{"symbol":"BTCUSDT","orderId":"b1","price":"20000","origQty":"1","executedQty":"1","cummulativeQuoteQty":"20000","type":"LIMIT","side":"BUY","status":"FILLED","time":1736409765000},{"symbol":"DOGEUSDT","orderId":"d1","price":"0.1","origQty":"100","executedQty":"0","type":"LIMIT","side":"BUY","status":"NEW","time":1736409765000}]`,
		}))
		btc := currency.NewBTCUSDT()
		require.NoError(t, e.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{btc}, false), "storing available pairs must not error")
		require.NoError(t, e.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{btc}, true), "storing enabled pairs must not error")

		// The uncatalogued order is reported under the pair the listing asked for, in MEXC's form, as only that pair's orders were asked for
		exp := order.FilteredOrders{
			{
				Price: 20000, Amount: 1, AverageExecutedPrice: 20000, QuoteAmount: 20000, Cost: 20000, CostAsset: currency.USDT, ExecutedAmount: 1,
				Exchange: e.Name, OrderID: "b1", Type: order.Limit, Side: order.Buy, Status: order.Filled, AssetType: asset.Spot,
				Date: time.UnixMilli(1736409765000), LastUpdated: time.UnixMilli(1736409765000), Pair: btc, TimeInForce: order.GoodTillCancel,
			},
			{
				Price: 0.1, Amount: 100, CostAsset: currency.USDT, RemainingAmount: 100, Exchange: e.Name, OrderID: "d1", Type: order.Limit,
				Side: order.Buy, Status: order.New, AssetType: asset.Spot, Date: time.UnixMilli(1736409765000), LastUpdated: time.UnixMilli(1736409765000),
				Pair: btc, TimeInForce: order.GoodTillCancel,
			},
		}
		for _, pair := range []currency.Pair{btc, unformattedPair} {
			t.Run(pair.String(), func(t *testing.T) {
				t.Parallel()
				orders, err := e.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{pair}, Side: order.AnySide, Type: order.AnyType})
				require.NoError(t, err, "GetActiveOrders must not fail the whole listing because of one uncatalogued symbol")
				assert.Equal(t, exp, orders, "the catalogued order should be listed beside the uncatalogued one, its cost in the quote currency")
			})
		}
	})

	// The shared REST mapping reports the average fill for orders returned by GetActiveOrders.
	t.Run("average executed price", func(t *testing.T) {
		t.Parallel()
		e := newPrivateTestExchange(t, spotHandler(t, spotRoute{
			method: http.MethodGet,
			path:   "openOrders",
			params: url.Values{"symbol": {"KASUSDT"}},
			reply:  "[" + filledMarketOrderSDK77 + "]",
		}))
		kas := currency.NewPair(currency.NewCode("KAS"), currency.USDT)
		require.NoError(t, e.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{kas}, false), "storing available pairs must not error")
		require.NoError(t, e.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{kas}, true), "storing enabled pairs must not error")
		orders, err := e.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{kas}, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetActiveOrders must not error")
		assert.Equal(t, order.FilteredOrders{wrapperFilledMarketOrderDetail(e.Name)}, orders, "AverageExecutedPrice should be the average fill, not the price field")
	})

	// MEXC returns updateTime:null on an open (still-working) order, so LastUpdated falls back to the creation time
	// (time) when updateTime is empty, and keeps updateTime when it is present.
	t.Run("last updated fallback", func(t *testing.T) {
		t.Parallel()
		const (
			created = 1704067200000 // 2024-01-01T00:00:00Z
			updated = 1704067260000 // 2024-01-01T00:01:00Z
		)
		ex := newPrivateTestExchange(t, spotHandler(t, spotRoute{
			method: http.MethodGet,
			path:   "openOrders",
			params: url.Values{"symbol": {"BTCUSDT"}},
			// First order is open: updateTime is null. Second order carries a real updateTime.
			reply: `[{"symbol":"BTCUSDT","orderId":"111","price":"50000","origQty":"0.5",` +
				`"executedQty":"0","cummulativeQuoteQty":"0","type":"LIMIT","side":"BUY",` +
				`"status":"NEW","time":1704067200000,"updateTime":null},` +
				`{"symbol":"BTCUSDT","orderId":"222","price":"50000","origQty":"0.5",` +
				`"executedQty":"0.2","cummulativeQuoteQty":"10000","type":"LIMIT","side":"BUY",` +
				`"status":"PARTIALLY_FILLED","time":1704067200000,"updateTime":1704067260000}]`,
		}))
		orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{
			AssetType: asset.Spot,
			Pairs:     currency.Pairs{spotTradablePair},
			Side:      order.AnySide,
			Type:      order.AnyType,
		})
		require.NoError(t, err, "GetActiveOrders must not error")
		exp := order.FilteredOrders{
			{
				Price: 50000, Amount: 0.5, CostAsset: currency.USDT, RemainingAmount: 0.5, Exchange: ex.Name, OrderID: "111", Type: order.Limit,
				Side: order.Buy, Status: order.New, AssetType: asset.Spot, Date: time.UnixMilli(created), LastUpdated: time.UnixMilli(created),
				Pair: spotTradablePair, TimeInForce: order.GoodTillCancel,
			},
			{
				Price: 50000, Amount: 0.5, AverageExecutedPrice: 50000, QuoteAmount: 10000, Cost: 10000, CostAsset: currency.USDT, ExecutedAmount: 0.2,
				RemainingAmount: 0.3, Exchange: ex.Name, OrderID: "222", Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled,
				AssetType: asset.Spot, Date: time.UnixMilli(created), LastUpdated: time.UnixMilli(updated), Pair: spotTradablePair,
				TimeInForce: order.GoodTillCancel,
			},
		}
		assert.Equal(t, exp, orders, "LastUpdated should fall back to the creation time when updateTime is null, and come from updateTime otherwise")
	})

	t.Run("request is validated and orders filtered", func(t *testing.T) {
		t.Parallel()
		testOrderListingValidatesAndFilters(t, func(e *Exchange, r *order.MultiOrderRequest) (order.FilteredOrders, error) {
			return e.GetActiveOrders(t.Context(), r)
		})
	})

	t.Run("each side by every name", func(t *testing.T) {
		t.Parallel()
		testOrderListingSides(t, func(e *Exchange, r *order.MultiOrderRequest) (order.FilteredOrders, error) {
			return e.GetActiveOrders(t.Context(), r)
		})
	})

	t.Run("a failed read is returned as an error", func(t *testing.T) {
		t.Parallel()
		testOrderListingErrors(t, func(e *Exchange, r *order.MultiOrderRequest) (order.FilteredOrders, error) {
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
			assertWrapperLiveOpenOrders(t, orders, ex.Name, futuresTradablePair, asset.Futures)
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
	t.Run("futures orders whose contract's details the venue refuses once", func(t *testing.T) {
		t.Parallel()
		ex := newContractRefusingTestExchange(t, 1, futuresHandler(t, futuresContractsRoute, futuresRoute{
			method: http.MethodGet, path: "private/order/list/open_orders", query: "page_num=1&page_size=100",
			data: strings.ReplaceAll(futuresOrderPage(5000, 2, 80000), `"vol":1`, `"vol":5,"dealVol":2,"dealAvgPrice":79000`),
		}))
		exp := futuresOrderPageDetails(5000, 2, 80000)
		for i := range exp {
			d := &exp[i]
			d.Status, d.Amount, d.ContractAmount, d.RemainingAmount = order.PartiallyFilled, 5, 5, 3
			d.ExecutedAmount, d.AverageExecutedPrice, d.Cost, d.CostAsset = 2, 79000, 15.8, currency.USDT
		}
		orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetActiveOrders must not error for futures")
		requireDetails(t, exp, orders)
	})
	t.Run("futures pages", func(t *testing.T) {
		t.Parallel()
		ofETH := strings.NewReplacer("BTC_USDT", "ETH_USDT")
		for name, tc := range map[string]struct {
			pairs         currency.Pairs
			first, second string
			exp           order.FilteredOrders
		}{
			// A call that remembered an earlier one's orders would return none of these, without an error
			"one page": {first: futuresOrderPage(5000, 2, 80000), exp: futuresOrderPageDetails(5000, 2, 80000)},
			// The pair asked for has one order, listed after a page of another contract's
			"another contract's orders": {
				pairs:  currency.Pairs{futuresTradablePair},
				first:  ofETH.Replace(futuresOrderPage(5000, futuresDefaultPageSizeLimit, 80000)),
				second: strings.TrimSuffix(ofETH.Replace(futuresOrderPage(5080, 20, 80000)), "]") + "," + strings.TrimPrefix(futuresOrderPage(5100, 1, 80000), "["),
				exp:    futuresOrderPageDetails(5100, 1, 80000),
			},
			// A null order decodes to nil and is passed over, though it fills a row of its page
			"nil order": {
				first:  "[null," + strings.TrimPrefix(futuresOrderPage(5000, futuresDefaultPageSizeLimit-1, 80000), "["),
				second: "[null," + strings.TrimPrefix(futuresOrderPage(5079, 22, 80000), "["),
				exp:    futuresOrderPageDetails(5000, 101, 80000),
			},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
					method: http.MethodGet, path: "private/order/list/open_orders", query: "page_num=1&page_size=100", data: tc.first,
				}, futuresRoute{
					method: http.MethodGet, path: "private/order/list/open_orders", query: "page_num=2&page_size=80", data: tc.second,
				}), liveUnavailable)
				// A call knows none of the orders an earlier call read
				for call := 1; call <= 2; call++ {
					orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Pairs: tc.pairs, Side: order.AnySide, Type: order.AnyType})
					require.NoErrorf(t, err, "GetActiveOrders call %d must not error", call)
					requireDetails(t, tc.exp, orders)
				}
			})
		}
	})
	// Each page starts twenty orders before the end of the one before it, so orders 5090 and 5099 are on the first two and
	// order 5159 on the last two. Each version of an order has a price of its own
	t.Run("a futures order on two pages", func(t *testing.T) {
		t.Parallel()
		type state struct {
			version, volume, filled int
			updated                 int64
		}
		for name, tc := range map[string]struct {
			first, second state
			expSecond     bool
		}{
			"fills in part between them":        {first: state{version: 1, updated: 1, volume: 5}, second: state{version: 2, updated: 2, volume: 5, filled: 2}, expSecond: true},
			"is amended between them":           {first: state{version: 2, updated: 1, volume: 5, filled: 1}, second: state{version: 3, updated: 2, volume: 4, filled: 1}, expSecond: true},
			"is repriced twice, timed earlier":  {first: state{version: 1, updated: 2, volume: 5}, second: state{version: 3, updated: 1, volume: 5}, expSecond: true},
			"changes within a millisecond":      {first: state{version: 2, updated: 1, volume: 5, filled: 1}, second: state{version: 3, updated: 1, volume: 5, filled: 2}, expSecond: true},
			"changes without a new version":     {first: state{version: 1, updated: 1, volume: 5, filled: 1}, second: state{version: 1, updated: 2, volume: 5, filled: 2}, expSecond: true},
			"changes at version zero":           {first: state{updated: 1, volume: 5, filled: 1}, second: state{updated: 2, volume: 5, filled: 2}, expSecond: true},
			"is older by version on the second": {first: state{version: 3, updated: 2, volume: 5, filled: 2}, second: state{version: 2, updated: 3, volume: 5, filled: 1}},
			"is older by time on the second":    {first: state{version: 3, updated: 2, volume: 5, filled: 2}, second: state{version: 3, updated: 1, volume: 5, filled: 1}},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				listed := func(id int, s state) string {
					return fmt.Sprintf(`[{"orderId":"%d","symbol":"BTC_USDT","price":%d,"side":1,"category":1,"orderType":1,"openType":2,"state":2,"feeCurrency":"USDT","createTime":1758000000000,`+
						`"version":%d,"updateTime":%d,"vol":%d,"dealVol":%d,"dealAvgPrice":%d,"makerFee":%d}]`, id, 80000+s.version, s.version, 1758000000000+s.updated, s.volume, s.filled, min(s.filled, 1)*80000, s.filled)
				}
				page := func(number, size int, orders ...string) futuresRoute {
					return futuresRoute{
						method: http.MethodGet, path: "private/order/list/open_orders", query: fmt.Sprintf("page_num=%d&page_size=%d", number, size),
						data: strings.ReplaceAll(strings.Join(orders, ""), "][", ","),
					}
				}
				ex := testExchangeFor(t, futuresHandler(t, futuresContractsRoute,
					page(1, 100, futuresOrderPage(5000, 90, 80000), listed(5090, tc.first), futuresOrderPage(5091, 8, 80000), listed(5099, tc.first)),
					page(2, 80, futuresOrderPage(5080, 10, 80000), listed(5090, tc.second), futuresOrderPage(5091, 8, 80000), listed(5099, tc.second), futuresOrderPage(5100, 59, 80000), listed(5159, tc.first)),
					page(3, 70, futuresOrderPage(5140, 19, 80000), listed(5159, tc.second), futuresOrderPage(5160, 1, 80000)),
				), liveUnavailable)
				kept := tc.first
				if tc.expSecond {
					kept = tc.second
				}
				volume, filled := float64(kept.volume), float64(kept.filled)
				exp := futuresOrderPageDetails(5000, 161, 80000)
				for _, i := range []int{90, 99, 159} {
					d := &exp[i]
					d.Price, d.Amount, d.ContractAmount, d.RemainingAmount = 80000+float64(kept.version), volume, volume, volume-filled
					d.Fee, d.FeeAsset, d.LastUpdated = filled, currency.USDT, time.UnixMilli(1758000000000+kept.updated)
					if filled > 0 {
						// A contract is 0.0001 BTC
						d.Status, d.ExecutedAmount, d.AverageExecutedPrice, d.Cost, d.CostAsset = order.PartiallyFilled, filled, 80000, filled*8, currency.USDT
					}
				}
				orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType})
				require.NoError(t, err, "GetActiveOrders must not error")
				requireDetails(t, exp, orders)
			})
		}
	})
	// MEXC pages the list by an order's place in it, so each order listed after one that closes moves up a place. The
	// IDs here count up from the newest order, and each read has a price of its own
	t.Run("futures pages of a changing list", func(t *testing.T) {
		t.Parallel()
		for name, tc := range map[string]struct {
			orders int
			// closes holds how many of the newest orders close after each read, a negative number being placed
			closes map[int]int
			// second is MEXC's answer to the second read, where it isn't a page of the list
			second string
			// firstOnly serves the first page whatever the page number
			firstOnly bool
			reads     int
			exp       []order.Detail
			err       error
			text      string
		}{
			"one page": {orders: 99, reads: 1, exp: futuresOrderPageDetails(5000, 99, 80001)},
			// The second page holds only orders of the first, and ends the list
			"one full page": {orders: 100, reads: 2, exp: futuresOrderPageDetails(5000, 100, 80001)},
			"three pages": {orders: 200, reads: 3, exp: slices.Concat(
				futuresOrderPageDetails(5000, 100, 80001), futuresOrderPageDetails(5100, 60, 80002), futuresOrderPageDetails(5160, 40, 80003),
			)},
			// The fifth page is the first that can't start on the row it is asked for
			"eight pages": {orders: 510, closes: map[int]int{1: 10}, reads: 8, exp: slices.Concat(
				futuresOrderPageDetails(5000, 100, 80001), futuresOrderPageDetails(5100, 70, 80002), futuresOrderPageDetails(5170, 50, 80003), futuresOrderPageDetails(5220, 75, 80004),
				futuresOrderPageDetails(5295, 67, 80005), futuresOrderPageDetails(5362, 63, 80006), futuresOrderPageDetails(5425, 75, 80007), futuresOrderPageDetails(5500, 10, 80008),
			)},
			"an order placed closes again": {orders: 200, closes: map[int]int{1: -1, 2: 1}, reads: 3, exp: slices.Concat(
				futuresOrderPageDetails(5000, 100, 80001), futuresOrderPageDetails(5100, 59, 80002), futuresOrderPageDetails(5159, 41, 80003),
			)},
			// The second page still holds the last order of the first
			"nineteen orders close": {orders: 101, closes: map[int]int{1: 19}, reads: 2, exp: append(futuresOrderPageDetails(5000, 100, 80001), futuresOrderPageDetails(5100, 1, 80002)...)},
			// The last order of the first page closes, while the nineteen before it show that none was passed over
			"the last order read closes": {
				orders: 101,
				second: `{"success":true,"code":0,"data":` + strings.TrimSuffix(futuresOrderPage(5080, 19, 80002), "]") + "," + strings.TrimPrefix(futuresOrderPage(5100, 1, 80002), "[") + `}`,
				reads:  2, exp: append(futuresOrderPageDetails(5000, 100, 80001), futuresOrderPageDetails(5100, 1, 80002)...),
			},
			"twenty orders close": {orders: 101, closes: map[int]int{1: 20}, reads: 3, exp: futuresOrderPageDetails(5020, 81, 80003)},
			"every order closes":  {orders: 101, closes: map[int]int{1: 101}, reads: 3},
			// The third page of the first reading and the fifth of the second hold no order read before
			"orders close in two readings": {orders: 400, closes: map[int]int{2: 20, 7: 30}, reads: 13, exp: slices.Concat(
				futuresOrderPageDetails(5050, 100, 80009), futuresOrderPageDetails(5150, 60, 80010), futuresOrderPageDetails(5210, 50, 80011), futuresOrderPageDetails(5260, 75, 80012),
				futuresOrderPageDetails(5335, 65, 80013),
			)},
			// The third failure is on the list's last page here, and on a full page in the case below
			"twenty orders close after each first page":  {orders: 141, closes: map[int]int{1: 20, 3: 20, 5: 20}, reads: 6, err: errIncompleteOpenOrders},
			"twenty orders close after each second page": {orders: 290, closes: map[int]int{2: 20, 5: 20, 8: 20}, reads: 9, err: errIncompleteOpenOrders},
			// The second page starts with ten of the orders placed
			"90 orders are placed": {orders: 101, closes: map[int]int{1: -90}, reads: 3, exp: slices.Concat(
				futuresOrderPageDetails(5000, 100, 80001), futuresOrderPageDetails(4990, 10, 80002), futuresOrderPageDetails(5100, 1, 80003),
			)},
			// The second to fifth pages hold only orders of the first, and the last ends the list whatever it repeats
			"311 orders are placed": {orders: 105, closes: map[int]int{1: -60, 2: -50, 3: -75, 4: -67, 5: -59}, reads: 7, exp: slices.Concat(
				futuresOrderPageDetails(5000, 100, 80001), futuresOrderPageDetails(5100, 4, 80006), futuresOrderPageDetails(5104, 1, 80007),
			)},
			"a page number the venue ignores":                         {orders: 101, firstOnly: true, reads: 6, err: errIncompleteOpenOrders},
			"a page number the venue ignores while orders are placed": {orders: 101, closes: map[int]int{1: -1, 2: -1, 3: -1, 4: -1, 5: -1, 6: -1}, firstOnly: true, reads: 7, err: errIncompleteOpenOrders},
			"a second page of a null order":                           {orders: 101, second: `{"success":true,"code":0,"data":[null]}`, reads: 4, exp: append(futuresOrderPageDetails(5000, 100, 80003), futuresOrderPageDetails(5100, 1, 80004)...)},
			"a refused second page":                                   {orders: 101, second: `{"success":false,"code":602,"message":"Signature verification failed!"}`, reads: 2, err: errFuturesRequestFailed},
			"an unreadable order on the second page":                  {orders: 101, second: `{"success":true,"code":0,"data":[{"orderId":"5080"},{"orderId":"1","symbol":"UNLISTED"}]}`, reads: 2, text: "delimiter not found"},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				var mu sync.Mutex
				var reads int
				newest, oldest := 5000, 4999+tc.orders
				ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					defer mu.Unlock()
					reads++
					if reads == 2 && tc.second != "" {
						_, _ = w.Write([]byte(tc.second))
						return
					}
					number, err := strconv.Atoi(r.URL.Query().Get("page_num"))
					assert.NoError(t, err, "the page number should be a number")
					if tc.firstOnly {
						number = 1
					}
					size, err := strconv.Atoi(r.URL.Query().Get("page_size"))
					assert.NoError(t, err, "the page size should be a number")
					first := newest + (number-1)*size
					_, _ = w.Write([]byte(`{"success":true,"code":0,"data":` + futuresOrderPage(first, max(0, min(size, oldest-first+1)), 80000+float64(reads)) + `}`))
					newest += tc.closes[reads]
				}, liveUnavailable)
				orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType})
				mu.Lock()
				defer mu.Unlock()
				if tc.text != "" {
					require.ErrorContains(t, err, tc.text, "GetActiveOrders must return an unreadable order's error")
				} else {
					require.ErrorIs(t, err, tc.err, "GetActiveOrders must return the expected error")
				}
				assert.Equal(t, tc.reads, reads, "the list should be read again only when a page holds no order already read")
				requireDetails(t, tc.exp, orders)
			})
		}
	})
	arg := &order.MultiOrderRequest{AssetType: asset.Options, Side: order.AnySide, Type: order.AnyType}
	_, err := e.GetActiveOrders(t.Context(), arg)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetActiveOrders must reject an asset it does not serve")

	arg.AssetType = asset.Spot
	arg.Pairs = currency.Pairs{}
	_, err = e.GetActiveOrders(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairsEmpty, "GetActiveOrders must reject a spot listing without pairs")

	t.Run("spot live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{spotTradablePair}, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetActiveOrders must not error for spot")
		assertWrapperLiveOpenOrders(t, orders, ex.Name, spotTradablePair, asset.Spot)
	})
}

// assertWrapperLiveOpenOrders checks open orders read from the live venue are the pair's, each with an ID, a side, a working
// status, a price and an amount still to fill, and a creation time no later than its last update
func assertWrapperLiveOpenOrders(t *testing.T, orders order.FilteredOrders, exchangeName string, pair currency.Pair, a asset.Item) {
	t.Helper()
	for i := range orders {
		o := &orders[i]
		assert.Equalf(t, exchangeName, o.Exchange, "order %d should carry the exchange's name", i)
		assert.NotEmptyf(t, o.OrderID, "order %d should carry its ID", i)
		assert.Truef(t, pair.Equal(o.Pair), "order %s should be of %s, not %s", o.OrderID, pair, o.Pair)
		assert.Equalf(t, a, o.AssetType, "order %s should be a %s order", o.OrderID, a)
		assert.Containsf(t, []order.Side{order.Buy, order.Sell}, o.Side, "order %s should carry its side", o.OrderID)
		assert.Containsf(t, []order.Status{order.New, order.PartiallyFilled}, o.Status, "order %s should still be working", o.OrderID)
		assert.Positivef(t, o.Price, "order %s should carry its price", o.OrderID)
		assert.Positivef(t, o.RemainingAmount, "order %s should have an amount still to fill", o.OrderID)
		assert.LessOrEqualf(t, o.RemainingAmount, o.Amount, "order %s should have no more to fill than its amount", o.OrderID)
		assert.Truef(t, o.Date.After(time.Date(2018, 1, 1, 0, 0, 0, 0, time.UTC)) && !o.Date.After(o.LastUpdated), "order %s should be created no later than its last update", o.OrderID)
		assert.Truef(t, o.LastUpdated.Before(time.Now().Add(time.Minute)), "order %s should not be updated in the future", o.OrderID)
	}
}

func TestGetOrderInfo(t *testing.T) {
	t.Parallel()
	kas := currency.NewPair(currency.NewCode("KAS"), currency.USDT)
	metalUSDT := currency.NewPair(currency.NewCode("METAL"), currency.USDT)
	// orderRoute serves a read of the symbol's order 1, and tradesRoute the first read of its fills
	orderRoute := func(symbol, reply string) spotRoute {
		return spotRoute{method: http.MethodGet, path: "order", params: url.Values{"symbol": {symbol}, "orderId": {"1"}}, reply: reply}
	}
	tradesRoute := func(symbol, reply string) spotRoute {
		return spotRoute{method: http.MethodGet, path: "myTrades", params: url.Values{"symbol": {symbol}, "orderId": {"1"}, "limit": {"1000"}}, reply: reply}
	}
	// filledKAS returns filledSpotOrderBody as GetOrderInfo reports it before its fills are read
	filledKAS := func(exchangeName string) *order.Detail {
		return &order.Detail{
			Price: 0.035, Amount: 200, AverageExecutedPrice: 0.035, QuoteAmount: 7, Cost: 7, CostAsset: currency.USDT, ExecutedAmount: 200,
			Exchange: exchangeName, OrderID: "1", Type: order.Limit, Side: order.Sell, Status: order.Filled, AssetType: asset.Spot,
			Date: time.UnixMilli(1736409765000), LastUpdated: time.UnixMilli(1736409770000), Pair: kas, TimeInForce: order.GoodTillCancel,
		}
	}
	kasTrade := func(exchangeName, id string, fee float64, feeAsset string, maker bool, ms int64) order.TradeHistory {
		return order.TradeHistory{
			Price: 0.035, Amount: 100, Fee: fee, Exchange: exchangeName, TID: id, Side: order.Sell, Timestamp: time.UnixMilli(ms), IsMaker: maker,
			FeeAsset: feeAsset, Total: 3.5,
		}
	}

	// Pins the spot order amount mapping: origQty is the base quantity and belongs in Amount, while
	// cummulativeQuoteQty is a quote figure and belongs in QuoteAmount. GetActiveOrders and GetOrderHistory
	// already map the same payload this way.
	t.Run("amount is the base quantity", func(t *testing.T) {
		t.Parallel()
		ex := newPrivateTestExchange(t, spotHandler(t,
			orderRoute("BTCUSDT", `{"symbol":"BTCUSDT","orderId":"1","price":"20000","origQty":"0.5","executedQty":"0.2","cummulativeQuoteQty":"4000","status":"PARTIALLY_FILLED","type":"LIMIT","side":"BUY"}`),
			tradesRoute("BTCUSDT", `[{"symbol":"BTCUSDT","id":"b1","orderId":"1","commission":"0.0002","commissionAsset":"BTC","isBuyer":true,"isMaker":false,`+
				`"price":"20000","qty":"0.2","quoteQty":"4000","time":1736409770000}]`),
		))
		result, err := ex.GetOrderInfo(t.Context(), "1", currency.NewPairWithDelimiter("BTC", "USDT", currency.DashDelimiter), asset.Spot)
		require.NoError(t, err, "GetOrderInfo must not error")
		amount, executed, quote := 0.5, 0.2, 4000.0
		exp := &order.Detail{
			Price: 20000, Amount: amount, AverageExecutedPrice: quote / executed, QuoteAmount: quote, Cost: quote, CostAsset: currency.USDT,
			ExecutedAmount: executed, RemainingAmount: amount - executed, Fee: 0.0002, FeeAsset: currency.BTC, Exchange: ex.Name, OrderID: "1",
			Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled, AssetType: asset.Spot, Pair: spotTradablePair,
			TimeInForce: order.GoodTillCancel,
			Trades: []order.TradeHistory{{
				Price: 20000, Amount: executed, Fee: 0.0002, Exchange: ex.Name, TID: "b1", Side: order.Buy, Timestamp: time.UnixMilli(1736409770000),
				FeeAsset: "BTC", Total: quote,
			}},
		}
		assert.Equal(t, exp, result, "Amount should carry origQty, the base quantity, and QuoteAmount cummulativeQuoteQty")
	})

	// GetOrderInfo reports the requested pair (not one re-split from the concatenated response symbol) and both
	// timestamps, from time and updateTime: the Query Order response carries no transactTime, which only the New Order
	// response does.
	t.Run("pair and timestamps", func(t *testing.T) {
		t.Parallel()

		t.Run("both timestamps present", func(t *testing.T) {
			t.Parallel()
			ex := newPrivateTestExchange(t, spotHandler(t,
				orderRoute("METALUSDT", `{"symbol":"METALUSDT","orderId":"1","clientOrderId":"c1","price":"2.5","origQty":"10","executedQty":"4",`+
					`"cummulativeQuoteQty":"10","type":"LIMIT","side":"BUY","status":"PARTIALLY_FILLED","time":1736409765000,"updateTime":1736409770000}`),
				tradesRoute("METALUSDT", `[{"symbol":"METALUSDT","id":"m1","orderId":"1","commission":"0.01","commissionAsset":"USDT","isBuyer":true,`+
					`"isMaker":true,"price":"2.5","qty":"4","quoteQty":"10","time":1736409770000}]`),
			))
			result, err := ex.GetOrderInfo(t.Context(), "1", metalUSDT, asset.Spot)
			require.NoError(t, err, "GetOrderInfo must not error")
			exp := &order.Detail{
				Price: 2.5, Amount: 10, AverageExecutedPrice: 2.5, QuoteAmount: 10, Cost: 10, CostAsset: currency.USDT, ExecutedAmount: 4,
				RemainingAmount: 6, Fee: 0.01, FeeAsset: currency.USDT, Exchange: ex.Name, OrderID: "1", ClientOrderID: "c1", Type: order.Limit,
				Side: order.Buy, Status: order.PartiallyFilled, AssetType: asset.Spot, Date: time.UnixMilli(1736409765000),
				LastUpdated: time.UnixMilli(1736409770000), Pair: metalUSDT, TimeInForce: order.GoodTillCancel,
				Trades: []order.TradeHistory{{
					Price: 2.5, Amount: 4, Fee: 0.01, Exchange: ex.Name, TID: "m1", Side: order.Buy, Timestamp: time.UnixMilli(1736409770000),
					IsMaker: true, FeeAsset: "USDT", Total: 10,
				}},
			}
			assert.Equal(t, exp, result, "the order should be reported under METAL/USDT, dated by its time and updateTime, with the quote spent as its cost")
		})

		t.Run("updateTime absent falls back to time", func(t *testing.T) {
			t.Parallel()
			ex := newPrivateTestExchange(t, spotHandler(t, orderRoute("METALUSDT",
				`{"symbol":"METALUSDT","orderId":"1","price":"2.5","origQty":"10","executedQty":"0","type":"LIMIT","side":"BUY","status":"NEW","time":1736409765000}`)))
			result, err := ex.GetOrderInfo(t.Context(), "1", metalUSDT, asset.Spot)
			require.NoError(t, err, "GetOrderInfo must not error")
			exp := &order.Detail{
				Price: 2.5, Amount: 10, CostAsset: currency.USDT, RemainingAmount: 10, Exchange: ex.Name, OrderID: "1", Type: order.Limit,
				Side: order.Buy, Status: order.New, AssetType: asset.Spot, Date: time.UnixMilli(1736409765000),
				LastUpdated: time.UnixMilli(1736409765000), Pair: metalUSDT, TimeInForce: order.GoodTillCancel,
			}
			assert.Equal(t, exp, result, "LastUpdated should fall back to the order time when updateTime is absent")
		})
	})

	// GetOrderInfo reports the average fill (cummulativeQuoteQty over executedQty), not the price field, which on
	// a filled market order is the last trade price.
	t.Run("average executed price", func(t *testing.T) {
		t.Parallel()
		ex := newPrivateTestExchange(t, spotHandler(t,
			orderRoute("KASUSDT", filledMarketOrderSDK77),
			tradesRoute("KASUSDT", `[{"symbol":"KASUSDT","id":"k1","orderId":"C02__728298455591530497024","commission":"0","commissionAsset":"USDT",`+
				`"isBuyer":true,"isMaker":false,"price":"0.175137","qty":"32.69","quoteQty":"5.72522853","time":1736409765000}]`),
		))
		result, err := ex.GetOrderInfo(t.Context(), "1", kas, asset.Spot)
		require.NoError(t, err, "GetOrderInfo must not error")
		exp := wrapperFilledMarketOrderDetail(ex.Name)
		exp.FeeAsset = currency.USDT
		exp.Trades = []order.TradeHistory{{
			Price: 0.175137, Amount: 32.69, Exchange: ex.Name, TID: "k1", Side: order.Buy, Timestamp: time.UnixMilli(1736409765000),
			FeeAsset: "USDT", Total: 5.72522853,
		}}
		assert.Equal(t, &exp, result, "AverageExecutedPrice should be the average fill, and Price the reported price field")
	})

	// GetOrderInfo reads the commission facts from myTrades for a filled order: the Query Order response carries
	// no commission, so the fee amount and its currency come from the fills. The fee currency is taken from the
	// fill (MEXC may charge in base, quote, or the MX token), never assumed, and is left unset when the fills
	// charged a commission disagree on it.
	t.Run("venue fee is read from the fills", func(t *testing.T) {
		t.Parallel()

		t.Run("uniform commission asset aggregates fee and currency", func(t *testing.T) {
			t.Parallel()
			// clientOrderId is a string on MEXC (e.g. "C02__1"), not a number; the fills pin the decode contract so a
			// numeric field type fails here.
			ex := newPrivateTestExchange(t, spotHandler(t, orderRoute("KASUSDT", filledSpotOrderBody), tradesRoute("KASUSDT",
				`[{"symbol":"KASUSDT","id":"t1","orderId":"1","clientOrderId":"C02__1","commission":"0.0035","commissionAsset":"USDT","isBuyer":false,"isMaker":true,`+
					`"price":"0.035","qty":"100","quoteQty":"3.5","time":1736409770000},{"symbol":"KASUSDT","id":"t2","orderId":"1","clientOrderId":"C02__1",`+
					`"commission":"0.0035","commissionAsset":"USDT","isBuyer":false,"isMaker":false,"price":"0.035","qty":"100","quoteQty":"3.5","time":1736409770500}]`)))
			result, err := ex.GetOrderInfo(t.Context(), "1", kas, asset.Spot)
			require.NoError(t, err, "GetOrderInfo must not error")
			exp := filledKAS(ex.Name)
			exp.Fee, exp.FeeAsset = 0.007, currency.USDT
			exp.Trades = []order.TradeHistory{kasTrade(ex.Name, "t1", 0.0035, "USDT", true, 1736409770000), kasTrade(ex.Name, "t2", 0.0035, "USDT", false, 1736409770500)}
			assert.Equal(t, exp, result, "Fee should be the sum of the fill commissions, in their asset")
		})

		t.Run("mixed commission assets leave the aggregate currency unset", func(t *testing.T) {
			t.Parallel()
			ex := newPrivateTestExchange(t, spotHandler(t, orderRoute("KASUSDT", filledSpotOrderBody), tradesRoute("KASUSDT",
				`[{"symbol":"KASUSDT","id":"t1","orderId":"1","commission":"0.0035","commissionAsset":"USDT","price":"0.035","qty":"100","quoteQty":"3.5","time":1736409770000},`+
					`{"symbol":"KASUSDT","id":"t2","orderId":"1","commission":"0.1","commissionAsset":"MX","price":"0.035","qty":"100","quoteQty":"3.5","time":1736409770500}]`)))
			result, err := ex.GetOrderInfo(t.Context(), "1", kas, asset.Spot)
			require.NoError(t, err, "GetOrderInfo must not error")
			exp := filledKAS(ex.Name)
			exp.Trades = []order.TradeHistory{kasTrade(ex.Name, "t1", 0.0035, "USDT", false, 1736409770000), kasTrade(ex.Name, "t2", 0.1, "MX", false, 1736409770500)}
			assert.Equal(t, exp, result, "no aggregate fee or asset should be reported when the fills are charged in different assets, while each fill keeps its own")
		})

		t.Run("a fill charged nothing has no say in the fee asset", func(t *testing.T) {
			t.Parallel()
			ex := newPrivateTestExchange(t, spotHandler(t, orderRoute("KASUSDT", filledSpotOrderBody), tradesRoute("KASUSDT",
				`[{"symbol":"KASUSDT","id":"t1","orderId":"1","commission":"0.0035","commissionAsset":"USDT","price":"0.035","qty":"100","quoteQty":"3.5","time":1736409770000},`+
					`{"symbol":"KASUSDT","id":"t2","orderId":"1","commission":"0","commissionAsset":"MX","price":"0.035","qty":"100","quoteQty":"3.5","time":1736409770500}]`)))
			result, err := ex.GetOrderInfo(t.Context(), "1", kas, asset.Spot)
			require.NoError(t, err, "GetOrderInfo must not error")
			exp := filledKAS(ex.Name)
			exp.Fee, exp.FeeAsset = 0.0035, currency.USDT
			exp.Trades = []order.TradeHistory{kasTrade(ex.Name, "t1", 0.0035, "USDT", false, 1736409770000), kasTrade(ex.Name, "t2", 0, "MX", false, 1736409770500)}
			assert.Equal(t, exp, result, "Fee and FeeAsset should be the commission and asset of the fill charged")
		})

		for _, tc := range []struct {
			name, second string
			feeAsset     currency.Code
		}{
			{name: "fills charged nothing keep their asset", second: "USDT", feeAsset: currency.USDT},
			{name: "fills charged nothing in different assets name none", second: "MX"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newPrivateTestExchange(t, spotHandler(t, orderRoute("KASUSDT", filledSpotOrderBody), tradesRoute("KASUSDT",
					`[{"symbol":"KASUSDT","id":"t1","orderId":"1","commission":"0","commissionAsset":"USDT","price":"0.035","qty":"100","quoteQty":"3.5","time":1736409770000},`+
						`{"symbol":"KASUSDT","id":"t2","orderId":"1","commission":"0","commissionAsset":"`+tc.second+`","price":"0.035","qty":"100","quoteQty":"3.5","time":1736409770500}]`)))
				result, err := ex.GetOrderInfo(t.Context(), "1", kas, asset.Spot)
				require.NoError(t, err, "GetOrderInfo must not error")
				exp := filledKAS(ex.Name)
				exp.FeeAsset = tc.feeAsset
				exp.Trades = []order.TradeHistory{kasTrade(ex.Name, "t1", 0, "USDT", false, 1736409770000), kasTrade(ex.Name, "t2", 0, tc.second, false, 1736409770500)}
				assert.Equal(t, exp, result, "with no fill charged, Fee should be zero and FeeAsset the asset the fills name, or unset if they name more than one")
			})
		}

		// The venue's handler serves no fills read, so one made fails the test
		t.Run("no fills leaves fee unenriched without a trade call", func(t *testing.T) {
			t.Parallel()
			ex := newPrivateTestExchange(t, spotHandler(t, orderRoute("KASUSDT",
				`{"symbol":"KASUSDT","orderId":"1","price":"0.035","origQty":"200","executedQty":"0","cummulativeQuoteQty":"0","type":"LIMIT","side":"SELL","status":"NEW","time":1736409765000}`)))
			result, err := ex.GetOrderInfo(t.Context(), "1", kas, asset.Spot)
			require.NoError(t, err, "GetOrderInfo must not error")
			exp := &order.Detail{
				Price: 0.035, Amount: 200, CostAsset: currency.USDT, RemainingAmount: 200, Exchange: ex.Name, OrderID: "1", Type: order.Limit,
				Side: order.Sell, Status: order.New, AssetType: asset.Spot, Date: time.UnixMilli(1736409765000),
				LastUpdated: time.UnixMilli(1736409765000), Pair: kas, TimeInForce: order.GoodTillCancel,
			}
			assert.Equal(t, exp, result, "an order with no fills should be reported without trades or a fee")
		})

		t.Run("myTrades failure does not sink the order lookup", func(t *testing.T) {
			t.Parallel()
			// A second read would get a fill, which ends a lookup that reads again until one succeeds
			var tradeCalls atomic.Int64
			venue := spotHandler(t, orderRoute("KASUSDT", filledSpotOrderBody), tradesRoute("KASUSDT", `[{"symbol":"KASUSDT","id":"t1","orderId":"1"}]`))
			ex := newPrivateTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/myTrades") && tradeCalls.Add(1) == 1 {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				venue(w, r)
			})
			result, err := ex.GetOrderInfo(t.Context(), "1", kas, asset.Spot)
			require.NoError(t, err, "a myTrades failure must not fail the order lookup")
			assert.Equal(t, int64(1), tradeCalls.Load(), "a failed myTrades read should not be repeated")
			assert.Equal(t, filledKAS(ex.Name), result, "the order should be reported without the fills that could not be read")
		})

		// MEXC can mark an order filled a moment before its fills appear in myTrades. The first lookup returns no fills;
		// the retry finds them and the commission is materialised.
		t.Run("empty myTrades is retried before giving up", func(t *testing.T) {
			t.Parallel()
			var tradeCalls atomic.Int64
			venue := spotHandler(t, orderRoute("KASUSDT", filledSpotOrderBody), tradesRoute("KASUSDT",
				`[{"symbol":"KASUSDT","id":"t1","orderId":"1","commission":"0.007","commissionAsset":"USDT","price":"0.035","qty":"200","quoteQty":"7","time":1736409770000}]`))
			ex := newPrivateTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/myTrades") && tradeCalls.Add(1) == 1 {
					_, _ = w.Write([]byte(`[]`))
					return
				}
				venue(w, r)
			})
			result, err := ex.GetOrderInfo(t.Context(), "1", kas, asset.Spot)
			require.NoError(t, err, "GetOrderInfo must not error")
			assert.Equal(t, int64(2), tradeCalls.Load(), "an empty myTrades result should be retried once")
			exp := filledKAS(ex.Name)
			exp.Fee, exp.FeeAsset = 0.007, currency.USDT
			exp.Trades = []order.TradeHistory{{
				Price: 0.035, Amount: 200, Fee: 0.007, Exchange: ex.Name, TID: "t1", Side: order.Sell, Timestamp: time.UnixMilli(1736409770000),
				FeeAsset: "USDT", Total: 7,
			}}
			assert.Equal(t, exp, result, "the fill and its commission should be read from the retried lookup")
		})

		// The fills never surface. The lookup makes exactly one retry and then returns the base order without
		// commission rather than polling the venue repeatedly.
		t.Run("persistently empty myTrades retries once and gives up", func(t *testing.T) {
			t.Parallel()
			handler, requests := countRequests(spotHandler(t, orderRoute("KASUSDT", filledSpotOrderBody), tradesRoute("KASUSDT", `[]`)))
			ex := newPrivateTestExchange(t, handler)
			result, err := ex.GetOrderInfo(t.Context(), "1", kas, asset.Spot)
			require.NoError(t, err, "an empty myTrades result must not fail the order lookup")
			assert.EqualValues(t, 3, requests.Load(), "the order should be read once, and its empty fills read retried exactly once rather than polled")
			assert.Equal(t, filledKAS(ex.Name), result, "the order should be reported without fills when they never surface")
		})

		// The first lookup is empty; the context is cancelled during the retry wait, so the lookup returns at once
		// instead of running the wait out and does not make a second call. It runs on a fake clock, as a busy process
		// can overrun any limit set on a real one.
		t.Run("cancellation during the retry wait abandons the lookup", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var tradeCalls atomic.Int64
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				venue := spotHandler(t, orderRoute("KASUSDT", filledSpotOrderBody), tradesRoute("KASUSDT", `[]`))
				ex := newPrivateTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					venue(w, r)
					if strings.HasSuffix(r.URL.Path, "/myTrades") && tradeCalls.Add(1) == 1 {
						time.AfterFunc(50*time.Millisecond, cancel)
					}
				})
				start := time.Now()
				result, err := ex.GetOrderInfo(ctx, "1", kas, asset.Spot)
				require.NoError(t, err, "a cancelled retry wait must not fail the order lookup")
				assert.Equal(t, int64(1), tradeCalls.Load(), "the lookup should stop at the first call when the wait is cancelled")
				assert.Equal(t, 50*time.Millisecond, time.Since(start), "the retry wait should be abandoned as soon as the context is cancelled rather than run its full second")
				assert.Equal(t, filledKAS(ex.Name), result, "the order should be reported without fills when the wait is cancelled")
			})
		})
	})

	// The commission fill lookup requests the documented maximum page so an order with more than the default ten
	// fills does not report a short commission; the venue's route serves only a read of that page.
	t.Run("fill lookup asks for the largest page", func(t *testing.T) {
		t.Parallel()
		ex := newPrivateTestExchange(t, spotHandler(t, orderRoute("KASUSDT", filledSpotOrderBody), spotRoute{
			method: http.MethodGet,
			path:   "myTrades",
			params: url.Values{"symbol": {"KASUSDT"}, "orderId": {"1"}, "limit": {"1000"}},
			reply:  `[{"symbol":"KASUSDT","id":"t1","orderId":"1","commission":"0.007","commissionAsset":"USDT","price":"0.035","qty":"200","quoteQty":"7","time":1736409770000}]`,
		}))
		result, err := ex.GetOrderInfo(t.Context(), "1", kas, asset.Spot)
		require.NoError(t, err, "GetOrderInfo must not error")
		exp := filledKAS(ex.Name)
		exp.Fee, exp.FeeAsset = 0.007, currency.USDT
		exp.Trades = []order.TradeHistory{{
			Price: 0.035, Amount: 200, Fee: 0.007, Exchange: ex.Name, TID: "t1", Side: order.Sell, Timestamp: time.UnixMilli(1736409770000),
			FeeAsset: "USDT", Total: 7,
		}}
		assert.Equal(t, exp, result, "the fill read from the largest page should be reported")
	})

	// pagedKAS returns a filled KASUSDT sell of a quantity created at a time, as GetOrderInfo reports it without its
	// trades. The paged reads below compare the trades by their IDs, which name the fills read and their order: a
	// whole-record diff of thousands of trades would swamp a failure
	pagedKAS := func(exchangeName string, price, quantity, quote, fee float64, created time.Time) *order.Detail {
		return &order.Detail{
			Price: price, Amount: quantity, AverageExecutedPrice: quote / quantity, QuoteAmount: quote, Cost: quote, CostAsset: currency.USDT,
			ExecutedAmount: quantity, Fee: fee, FeeAsset: currency.USDT, Exchange: exchangeName, OrderID: "1", Type: order.Limit, Side: order.Sell,
			Status: order.Filled, AssetType: asset.Spot, Date: time.UnixMilli(created.UnixMilli()), LastUpdated: time.UnixMilli(created.UnixMilli()),
			Pair: kas, TimeInForce: order.GoodTillCancel,
		}
	}
	tradeIDs := func(trades []order.TradeHistory) []string {
		ids := make([]string, len(trades))
		for i := range trades {
			ids[i] = trades[i].TID
		}
		return ids
	}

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
			// read are the ranges of the fills that can be read, by index; the read takes them newest first
			read [][2]int
			// maxCalls is the most myTrades requests the read should take
			maxCalls int64
		}{
			{"1001 fills", 1001, 3, [][2]int{{0, 1001}}, accountTradesMaxPages},
			{"2500 fills", 2500, 3, [][2]int{{0, 2500}}, accountTradesMaxPages},
			{"pages meeting part-way through a second", 1500, 600, [][2]int{{0, 1500}}, accountTradesMaxPages},
			// Only a page of the fills in a second holding more than a page can be read: the newest, which the venue
			// returns first
			{"more fills in one second than a page", 1500, 1500, [][2]int{{500, 1500}}, 2},
			{"seconds holding a page each", 2500, 1000, [][2]int{{0, 2500}}, accountTradesMaxPages},
			{"seconds holding more than a page each", 2500, 1200, [][2]int{{200, 1200}, {1400, 2500}}, accountTradesMaxPages},
			// Each page after the first repeats the ten fills of the second it reads up to, so the twenty pages read
			// hold 19810 fills
			{"more pages than are read", 30000, 10, [][2]int{{10190, 30000}}, accountTradesMaxPages},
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
					// Refused past maxCalls, or a read that never stops would end the run rather than fail the test
					if calls.Add(1) > tc.maxCalls {
						http.Error(w, `{"code":-1,"msg":"too many myTrades requests"}`, http.StatusBadRequest)
						return
					}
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
				result, err := ex.GetOrderInfo(t.Context(), "1", kas, asset.Spot)
				require.NoError(t, err, "GetOrderInfo must not error")
				assert.LessOrEqual(t, calls.Load(), tc.maxCalls, "the fills should be read in a bounded number of requests")
				var expIDs []string
				for i := tc.fills - 1; i >= 0; i-- {
					if slices.ContainsFunc(tc.read, func(r [2]int) bool { return i >= r[0] && i < r[1] }) {
						expIDs = append(expIDs, id(i))
					}
				}
				assert.Equal(t, expIDs, tradeIDs(result.Trades), "each fill that can be read should be reported once, newest first")
				result.Trades = nil
				assert.Equal(t, pagedKAS(ex.Name, 0.035, float64(tc.fills), 1, float64(len(expIDs)), created), result, "Fee should be the commission of every fill read")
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
			if calls.Add(1) > 2 {
				http.Error(w, `{"code":-1,"msg":"too many myTrades requests"}`, http.StatusBadRequest)
				return
			}
			rows := make([]string, 0, accountTradesPageLimit)
			for i := 2999; i >= 2000; i-- {
				rows = append(rows, `{"id":"`+strconv.Itoa(i)+`","orderId":"1","commission":"1","commissionAsset":"USDT","qty":"1","time":`+strconv.FormatInt(1790330400000+int64(i/3)*1000, 10)+`}`)
			}
			_, _ = w.Write([]byte("[" + strings.Join(rows, ",") + "]"))
		}))
		result, err := ex.GetOrderInfo(t.Context(), "1", kas, asset.Spot)
		require.NoError(t, err, "GetOrderInfo must not error")
		assert.Equal(t, int64(2), calls.Load(), "a page answered outside its window should end the reads")
		expIDs := make([]string, 0, accountTradesPageLimit)
		for i := 2999; i >= 2000; i-- {
			expIDs = append(expIDs, strconv.Itoa(i))
		}
		assert.Equal(t, expIDs, tradeIDs(result.Trades), "the fills read before the window was ignored should be kept, once each")
		result.Trades = nil
		assert.Equal(t, pagedKAS(ex.Name, 0, 3000, 0, accountTradesPageLimit, time.UnixMilli(1790330400366)), result, "Fee should be the commission of the fills read")
	})

	// A stop order's trigger price (stopPrice) is reported on the domain order.
	t.Run("trigger price", func(t *testing.T) {
		t.Parallel()
		ex := newPrivateTestExchange(t, spotHandler(t, orderRoute("BTCUSDT", `{"symbol":"BTCUSDT","orderId":"1","price":"19000","origQty":"1",`+
			`"executedQty":"0","type":"STOP_LIMIT","side":"SELL","status":"NEW","stopPrice":"18000","time":1704067200000}`)))
		result, err := ex.GetOrderInfo(t.Context(), "1", spotTradablePair, asset.Spot)
		require.NoError(t, err, "GetOrderInfo must not error")
		exp := &order.Detail{
			Price: 19000, Amount: 1, CostAsset: currency.USDT, TriggerPrice: 18000, RemainingAmount: 1, Exchange: ex.Name, OrderID: "1",
			Type: order.StopLimit, Side: order.Sell, Status: order.New, AssetType: asset.Spot, Date: time.UnixMilli(1704067200000),
			LastUpdated: time.UnixMilli(1704067200000), Pair: spotTradablePair,
		}
		assert.Equal(t, exp, result, "a STOP_LIMIT order should be reported with its stop price as the trigger price")
	})

	t.Run("a spot order of the account's", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		// liveTestOrderID is the order ID of a BTCUSDT limit order the account placed in the last 7 days; please supply
		// your own for live testing
		liveTestOrderID := ""
		if liveTestOrderID == "" {
			t.Skip("liveTestOrderID names no spot order of the account's to look up")
		}
		result, err := ex.GetOrderInfo(t.Context(), liveTestOrderID, spotTradablePair, asset.Spot)
		require.NoError(t, err, "GetOrderInfo must read the order back")
		assertWrapperLiveOrder(t, result, ex.Name, liveTestOrderID, spotTradablePair, asset.Spot)
	})

	// Order 12342 is assumed unused. MEXC documents -2011 for an order it does not hold; its refusal of a lookup is not
	// verified live
	t.Run("a spot order MEXC does not hold", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, spotHandler(t, spotRoute{
			method: http.MethodGet,
			path:   "order",
			params: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"12342"}},
			status: http.StatusBadRequest,
			reply:  `{"code":-2011,"msg":"Unknown order sent"}`,
		}), liveReadOnly)
		_, err := ex.GetOrderInfo(t.Context(), "12342", spotTradablePair, asset.Spot)
		assertWrapperUnknownOrder(t, err)
	})

	t.Run("a futures order of the account's", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		// liveTestOrderID is the order ID of a BTC_USDT futures limit order the account placed, not one MEXC placed to
		// liquidate a position; please supply your own for live testing
		liveTestOrderID := ""
		if liveTestOrderID == "" {
			t.Skip("liveTestOrderID names no futures order of the account's to look up")
		}
		result, err := ex.GetOrderInfo(t.Context(), liveTestOrderID, futuresTradablePair, asset.Futures)
		require.NoError(t, err, "GetOrderInfo must read the order back")
		assertWrapperLiveOrder(t, result, ex.Name, liveTestOrderID, futuresTradablePair, asset.Futures)
	})

	// Order 739106551624717312, the documented example's, is assumed unused. MEXC documents code 2040 for an order it
	// does not hold, not verified live
	t.Run("a futures order MEXC does not hold", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method:   http.MethodGet,
			path:     "private/order/get/739106551624717312",
			envelope: `"success":false,"code":2040,"message":"Order does not exist"`,
		}), liveReadOnly)
		_, err := ex.GetOrderInfo(t.Context(), "739106551624717312", futuresTradablePair, asset.Futures)
		assert.Truef(t, refusedAsAbsentOrder(err), "GetOrderInfo should be refused with code 2040 for an order the account does not hold, not %v", err)
	})
	// The checks below run on e after the futures case's calls, so this one runs on an exchange not yet called
	t.Run("pair refused on an exchange not yet called", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		_, err := ex.GetOrderInfo(t.Context(), "12342", currency.EMPTYPAIR, asset.Spot)
		require.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "GetOrderInfo must refuse a spot order without a pair")
	})
	t.Run("futures order pair", func(t *testing.T) {
		t.Parallel()
		ethUSDT := currency.NewPairWithDelimiter("ETH", "USDT", currency.UnderscoreDelimiter)
		for _, tc := range []struct {
			name   string
			symbol string
			pair   currency.Pair
			exp    currency.Pair
			err    string
		}{
			{name: "unresolved symbol with an available caller's pair", symbol: "UNLISTED", pair: currency.NewBTCUSD().Lower(), err: "delimiter not found"},
			{name: "unresolved symbol with an unavailable caller's pair", symbol: "UNLISTED", pair: currency.NewPair(currency.ETH, currency.USDT), err: "delimiter not found"},
			{name: "no symbol with an available caller's pair", pair: currency.NewBTCUSDT(), err: "empty pair string"},
			{name: "available symbol wins over the caller's pair", symbol: "BTC_USD", pair: currency.NewBTCUSDT(), exp: futuresInversePair},
			{name: "unavailable symbol wins over the caller's pair", symbol: "ETH_USDT", pair: currency.NewBTCUSDT(), exp: ethUSDT},
			{name: "available symbol without a caller's pair", symbol: "BTC_USD", pair: currency.EMPTYPAIR, exp: futuresInversePair},
			{name: "unavailable symbol without a caller's pair", symbol: "ETH_USDT", pair: currency.EMPTYPAIR, exp: ethUSDT},
			{name: "unresolved symbol without a caller's pair", symbol: "UNLISTED", pair: currency.EMPTYPAIR, err: "delimiter not found"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
					method: http.MethodGet,
					path:   "private/order/get/42",
					data:   `{"orderId":"42","symbol":"` + tc.symbol + `","dealVol":0,"createTime":1761888808839}`,
				}), liveUnavailable)
				result, err := ex.GetOrderInfo(t.Context(), "42", tc.pair, asset.Futures)
				if tc.err != "" {
					require.ErrorContains(t, err, tc.err, "GetOrderInfo must return why the symbol has no pair")
					assert.Nil(t, result, "no order should be returned for a symbol without a pair")
					return
				}
				require.NoError(t, err, "GetOrderInfo must not error")
				created := time.UnixMilli(1761888808839)
				exp := &order.Detail{Exchange: ex.Name, OrderID: "42", Pair: tc.exp, AssetType: asset.Futures, Date: created, LastUpdated: created}
				assert.Equal(t, exp, result, "GetOrderInfo should report the order under its own contract's pair, with the time it was placed")
			})
		}
	})
	for name, data := range map[string]string{
		"a futures order without an order ID": `{"symbol":"BTC_USDT","dealVol":0}`,
		"a futures order with order ID zero":  `{"orderId":0,"symbol":"BTC_USDT","dealVol":0}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{method: http.MethodGet, path: "private/order/get/42", data: data}), liveUnavailable)
			result, err := ex.GetOrderInfo(t.Context(), "42", futuresTradablePair, asset.Futures)
			assert.ErrorIs(t, err, common.ErrNoResponse, "GetOrderInfo should report an order reply naming no order")
			assert.Nil(t, result, "no order should be returned for a reply naming none")
		})
	}
	// Serial, so its calls on e come before the checks below, which fail if a call leaves a request for the next
	t.Run("futures", func(t *testing.T) {
		_, err := e.GetOrderInfo(t.Context(), "", futuresTradablePair, asset.Futures)
		require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetOrderInfo must refuse a futures order without an ID")

		for _, tc := range []struct {
			name, orderID string
			pair          currency.Pair
		}{
			{"the order asked for", "739106551624717312", futuresTradablePair},
			{"an order of another ID and contract than those asked for", "42", futuresInversePair},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := testExchangeFor(t, futuresHandler(t, futuresContractsRoute, futuresRoute{
					method: http.MethodGet,
					path:   "private/order/get/" + tc.orderID,
					data:   futuresFilledOrderReply,
				}, futuresRoute{
					method: http.MethodGet,
					path:   "private/order/deal_details/739106551624717312",
					data: `[{"id":"9466823344","symbol":"BTC_USDT","side":1,"vol":5,"price":109777.5,"fee":0.0329,"feeCurrency":"USDT",` +
						`"profit":0,"category":1,"orderId":"739106551624717312","timestamp":1761887134000,"taker":true}]`,
				}), liveUnavailable)
				result, err := ex.GetOrderInfo(t.Context(), tc.orderID, tc.pair, asset.Futures)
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
				assert.Equal(t, exp, result, "the order in the reply and its fill should be mapped")
			})
		}

		t.Run("an order without a fill, whose fills are not read", func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
				method: http.MethodGet,
				path:   "private/order/get/739106551624717312",
				data:   strings.NewReplacer(`"state":3`, `"state":2`, `"dealVol":5`, `"dealVol":0`, `"dealAvgPrice":109777.5`, `"dealAvgPrice":0`, `"dealAvgPriceStr":"109777.500000000000000000"`, `"dealAvgPriceStr":"0"`).Replace(futuresFilledOrderReply),
			}), liveUnavailable)
			result, err := ex.GetOrderInfo(t.Context(), "739106551624717312", futuresTradablePair, asset.Futures)
			require.NoError(t, err, "GetOrderInfo must not error for an order without a fill")
			assert.Empty(t, result.Trades, "the order should be reported without fills")
		})
		t.Run("an order cancelled after one contract", func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, futuresContractsRoute, futuresRoute{
				method: http.MethodGet,
				path:   "private/order/get/739106551624717312",
				data:   strings.NewReplacer(`"state":3`, `"state":4`, `"dealVol":5`, `"dealVol":1`).Replace(futuresFilledOrderReply),
			}, futuresRoute{
				method: http.MethodGet,
				path:   "private/order/deal_details/739106551624717312",
				data:   `[{"id":"9466823344","symbol":"BTC_USDT","side":1,"vol":1,"price":109777.5,"orderId":"739106551624717312"}]`,
			}), liveUnavailable)
			result, err := ex.GetOrderInfo(t.Context(), "739106551624717312", futuresTradablePair, asset.Futures)
			require.NoError(t, err, "GetOrderInfo must not error for a cancelled order")
			assert.Equal(t, order.PartiallyCancelled, result.Status, "the order should be reported as cancelled after a fill")
			require.Len(t, result.Trades, 1, "its fill must be reported")
			assert.Equal(t, "9466823344", result.Trades[0].TID, "the fill should be the one MEXC lists")
		})
		t.Run("a refused read of the fills does not sink the order lookup", func(t *testing.T) {
			t.Parallel()
			var fillsRead atomic.Bool
			routes := futuresHandler(t, futuresContractsRoute, futuresRoute{
				method: http.MethodGet,
				path:   "private/order/get/739106551624717312",
				data:   futuresFilledOrderReply,
			}, futuresRoute{
				method:   http.MethodGet,
				path:     "private/order/deal_details/739106551624717312",
				envelope: `"success":false,"code":510,"message":"Requests are too frequent, please try again later"`,
			})
			ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/private/order/deal_details/739106551624717312" {
					fillsRead.Store(true)
				}
				routes(w, r)
			}, liveUnavailable)
			result, err := ex.GetOrderInfo(t.Context(), "739106551624717312", futuresTradablePair, asset.Futures)
			require.NoError(t, err, "a refused read of the fills must not fail the order lookup")
			assert.True(t, fillsRead.Load(), "the fills should be asked for")
			assert.Equal(t, futuresFilledOrderDetail(ex.Name), result, "the order should be reported without the fills that could not be read")
		})

		for reply, fills := range map[string]futuresRoute{
			"answered": {data: "[]"},
			"refused":  {envelope: `"success":false,"code":510,"message":"Requests are too frequent, please try again later"`},
		} {
			t.Run("a contract refused is taken from another caller's read, made before the fills are "+reply, func(t *testing.T) {
				t.Parallel()
				fills.method, fills.path = http.MethodGet, "private/order/deal_details/739106551624717312"
				routes := futuresHandler(t, futuresContractsRoute, fills, futuresRoute{method: http.MethodGet, path: "private/order/get/739106551624717312", data: futuresFilledOrderReply})
				var ex *Exchange
				ex = newContractRefusingTestExchange(t, 1, func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/api/v1/"+fills.path {
						_, err := ex.GetFuturesContracts(t.Context(), currency.EMPTYPAIR)
						assert.NoError(t, err, "GetFuturesContracts should not error")
					}
					routes(w, r)
				})
				result, err := ex.GetOrderInfo(t.Context(), "739106551624717312", futuresTradablePair, asset.Futures)
				require.NoError(t, err, "GetOrderInfo must not error")
				assert.Empty(t, result.Trades, "the order should have no fills")
				result.Trades = nil
				assert.Equal(t, futuresFilledOrderDetail(ex.Name), result, "the order should have the cost the contract gives it")
			})
		}
	})
	_, err := e.GetOrderInfo(t.Context(), "12342", currency.EMPTYPAIR, asset.Spot)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "GetOrderInfo must refuse a spot order without a pair")

	// Not ErrAssetNotSet: the asset is set, it is options, which this exchange does not support
	_, err = e.GetOrderInfo(t.Context(), "12342", spotTradablePair, asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetOrderInfo must refuse an unsupported asset")
}

// assertWrapperUnknownOrder checks err is the spot venue's refusal of an order it cannot find, tradeUnknownOrderRefusal
func assertWrapperUnknownOrder(t *testing.T, err error) {
	t.Helper()
	tradeAssertRefusal(t, err, tradeUnknownOrderRefusal)
}

// assertWrapperLiveOrder checks a limit order read back from the live venue is the one asked for, populated with the
// values MEXC documents for it
func assertWrapperLiveOrder(t *testing.T, result *order.Detail, exchangeName, orderID string, pair currency.Pair, a asset.Item) {
	t.Helper()
	require.NotNil(t, result, "the order read back must not be nil")
	statuses := []order.Status{order.New, order.PartiallyFilled, order.Filled, order.Cancelled, order.PartiallyCancelled}
	if a == asset.Futures {
		statuses = append(statuses, order.Rejected)
	}
	assert.Equal(t, orderID, result.OrderID, "the order read back should be the one asked for")
	assert.Truef(t, pair.Equal(result.Pair), "the order read back should be of %s, not %s", pair, result.Pair)
	assert.Equal(t, exchangeName, result.Exchange, "the order read back should carry the exchange's name")
	assert.Equal(t, a, result.AssetType, "the order read back should be of the asset asked for")
	assert.Equal(t, order.Limit, result.Type, "the order read back should be a limit order")
	assert.Contains(t, []order.Side{order.Buy, order.Sell}, result.Side, "the order read back should be a buy or a sell")
	assert.Contains(t, statuses, result.Status, "the order read back should have a status MEXC documents")
	assert.Positive(t, result.Price, "the order read back should carry its limit price")
	assert.Positive(t, result.Amount, "the order read back should carry its amount")
	assert.False(t, result.Date.IsZero(), "the order read back should be dated")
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
	configured := &accounts.Credentials{Key: testCredentialKey, Secret: testCredentialSecret}
	// pages answers the myTrades reads in turn with the pages given, refusing one given as "", and records each read's query
	pages := func(t *testing.T, account *accounts.Credentials, pages ...string) (*Exchange, func() []url.Values) {
		t.Helper()
		var mu sync.Mutex
		var queries []url.Values
		opened := time.Now()
		ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodGet, r.Method, "tradesForOrder should read the account's trades with GET")
			assert.Equal(t, "/api/v3/myTrades", r.URL.Path, "tradesForOrder should read the account's trade list")
			assertSpotSigned(t, r, nil, account, opened)
			mu.Lock()
			queries = append(queries, r.URL.Query())
			read := len(queries)
			mu.Unlock()
			if !assert.LessOrEqual(t, read, len(pages), "tradesForOrder should read no more pages than the venue holds") {
				http.Error(w, `{"code":-1,"msg":"too many myTrades requests"}`, http.StatusBadRequest)
				return
			}
			if pages[read-1] == "" {
				http.Error(w, `{"code":700002,"msg":"Signature for this request is not valid"}`, http.StatusBadRequest)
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
		ex, queries := pages(t, configured, "["+fill(3, created)+","+fill(2, created)+"]")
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

	t.Run("reads an order's only fill once", func(t *testing.T) {
		t.Parallel()
		ex, queries := pages(t, configured, "["+fill(1, created)+"]")
		trades, _, _ := ex.tradesForOrder(t.Context(), currency.NewBTCUSDT(), "1", created, decimal.NewFromInt(2))
		assert.Equal(t, []order.TradeHistory{filledTrade(ex, 1, created)}, trades, "tradesForOrder should return the fill as a trade")
		assert.Len(t, queries(), 1, "a page holding a fill should not be read again")
	})

	t.Run("reads fills of different prices and amounts", func(t *testing.T) {
		t.Parallel()
		other := strings.NewReplacer(`"price":"25000"`, `"price":"25010"`, `"qty":"2"`, `"qty":"1"`, `"quoteQty":"50000.5"`, `"quoteQty":"25010.25"`).Replace(fill(2, created))
		ex, _ := pages(t, configured, "["+fill(3, created)+","+other+","+fill(1, created)+"]")
		trades, _, _ := ex.tradesForOrder(t.Context(), currency.NewBTCUSDT(), "1", created, decimal.NewFromInt(5))
		exp := []order.TradeHistory{filledTrade(ex, 3, created), filledTrade(ex, 2, created), filledTrade(ex, 1, created)}
		exp[1].Price, exp[1].Amount, exp[1].Total = 25010, 1, 25010.25
		assert.Equal(t, exp, trades, "tradesForOrder should return each fill with its own price, amount and total")
	})

	t.Run("reads on in a window after a full page", func(t *testing.T) {
		t.Parallel()
		createdSecond := created.Truncate(time.Second)
		next, before := createdSecond.Add(time.Second), createdSecond.Add(-time.Second)
		for _, tc := range []struct {
			name string
			// second is when the full page's fills were made, and first when the order's first fill was, set where the
			// window's read gives that fill. window answers the read, which is refused when it is empty
			second, first time.Time
			window        string
			// start is the window's start, left out when the full page's fills are from before the order was created
			start string
			// caller, where set, is the account the call names, which the later read must be signed for too
			caller *accounts.Credentials
		}{
			// The windowed read covers the full page's second again, so it can repeat a fill already read. The repeat
			// carries another commission, so the copy kept shows.
			{
				name: "a fill read again is kept once", second: next, first: created, start: strconv.FormatInt(createdSecond.UnixMilli(), 10),
				window: "[" + strings.Replace(fill(2, next), `"commission":"0.5"`, `"commission":"0.7"`, 1) + "," + fill(1, created) + "]",
			},
			{name: "a window holding one fill", second: next, first: created, start: strconv.FormatInt(createdSecond.UnixMilli(), 10), window: "[" + fill(1, created) + "]"},
			{
				name: "another account's fills", second: next, first: created, start: strconv.FormatInt(createdSecond.UnixMilli(), 10), window: "[" + fill(1, created) + "]",
				caller: &accounts.Credentials{Key: "caller-key", Secret: "caller-secret"},
			},
			{name: "a page of fills stamped before the order was created", second: before, first: before, window: "[" + fill(1, before) + "]"},
			{name: "a refused window leaves the fills read", second: next, start: strconv.FormatInt(createdSecond.UnixMilli(), 10)},
			{name: "an unreadable window leaves the fills read", second: next, start: strconv.FormatInt(createdSecond.UnixMilli(), 10), window: "[" + fill(1, created) + `,{"id":"0","price":"25,000"}]`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				full := make([]string, accountTradesPageLimit)
				for i := range full {
					full[i] = fill(i+2, tc.second)
				}
				ctx := t.Context()
				if tc.caller != nil {
					ctx = accounts.DeployCredentialsToContext(ctx, tc.caller)
				}
				ex, queries := pages(t, cmp.Or(tc.caller, configured), "["+strings.Join(full, ",")+"]", tc.window)
				trades, fee, feeAsset := ex.tradesForOrder(ctx, currency.NewBTCUSDT(), "1", created, decimal.NewFromInt(2*(accountTradesPageLimit+1)))
				exp := make([]order.TradeHistory, 0, accountTradesPageLimit+1)
				for i := range accountTradesPageLimit {
					exp = append(exp, filledTrade(ex, i+2, tc.second))
				}
				if !tc.first.IsZero() {
					exp = append(exp, filledTrade(ex, 1, tc.first))
				}
				require.Equal(t, len(exp), len(trades), "tradesForOrder must return each fill read once")
				// One at a time, as the diff of them all can outlast go test's timeout when they differ
				for i := range exp {
					if !assert.Equal(t, exp[i], trades[i], "tradesForOrder should return the fills as first read, in the order read") {
						break
					}
				}
				assert.Equal(t, 0.5*float64(len(exp)), fee, "tradesForOrder should total the commission of each fill once")
				assert.Equal(t, currency.USDT, feeAsset, "tradesForOrder should name the fills' commission asset")
				reads := queries()
				require.Len(t, reads, 2, "tradesForOrder must read on once after a full page")
				for key, want := range map[string]string{
					"symbol":    "BTCUSDT",
					"orderId":   "1",
					"limit":     "1000",
					"startTime": tc.start,
					"endTime":   strconv.FormatInt(tc.second.Add(time.Second-time.Millisecond).UnixMilli(), 10),
				} {
					assert.Equalf(t, want, reads[1].Get(key), "the windowed read should send %s %q", key, want)
				}
			})
		}
	})
}

func TestFuturesTradeHistory(t *testing.T) {
	t.Parallel()
	exchangeName := t.Name()
	// The fills' amounts and trade IDs differ, the first and last fill one order, two fills of another order follow
	// each other in the same millisecond, one closing fill is reduce-only, and each names its liquidity with one, both or
	// neither of the venue's taker fields, so an amount or trade ID read from another fill, a fill taken for its
	// order's earlier or simultaneous one, a side read from the reduce-only flag or a taker field read alone shows
	fills := []*FuturesOrderDealResponse{
		nil,
		{
			ID: "9466823344", Symbol: "BTC_USDT", Side: FuturesSideOpenLong, Volume: 5, Price: 109777.5, Fee: 0.0329, FeeCurrency: currency.USDT,
			IsTaker: true, Category: 1, OrderID: "739106551624717312", Timestamp: types.Time(time.UnixMilli(1761887134000)),
		},
		{
			ID: "9466823351", Symbol: "BTC_USDT", Side: FuturesSideCloseShort, Volume: 3, Price: 109650.1, Fee: 0.0197, FeeCurrency: currency.USDC,
			Profit: 1.25, Taker: true, Category: 1, OrderID: "739106551624717313", ReduceOnly: true, Timestamp: types.Time(time.UnixMilli(1761887135123)),
		},
		nil,
		{
			ID: "9466823362", Symbol: "BTC_USDT", Side: FuturesSideOpenShort, Volume: 7, Price: 109702.4, Fee: 0.0154, FeeCurrency: currency.BTC,
			Category: 2, OrderID: "739106551624717314", Timestamp: types.Time(time.UnixMilli(1761887136000)),
		},
		{
			ID: "9466823363", Symbol: "BTC_USDT", Side: FuturesSideOpenShort, Volume: 1, Price: 109702.5, Fee: 0.0022, FeeCurrency: currency.BTC,
			Category: 2, OrderID: "739106551624717314", Timestamp: types.Time(time.UnixMilli(1761887136000)),
		},
		{
			ID: "9466823370", Symbol: "BTC_USDT", Side: FuturesSideCloseLong, Volume: 2, Price: 109811.9, Fee: 0.0088, FeeCurrency: currency.USDT,
			Profit: -0.4, IsTaker: true, Taker: true, Category: 1, OrderID: "739106551624717315", Timestamp: types.Time(time.UnixMilli(1761887137000)),
		},
		{
			ID: "9466823383", Symbol: "BTC_USDT", Side: FuturesSideOpenLong, Volume: 4, Price: 109778.6, Fee: 0.0263, FeeCurrency: currency.USDT,
			IsTaker: true, Category: 1, OrderID: "739106551624717312", Timestamp: types.Time(time.UnixMilli(1761887138000)),
		},
		nil,
	}
	for _, tc := range []struct {
		name  string
		deals []*FuturesOrderDealResponse
		exp   []order.TradeHistory
	}{
		{
			name:  "fills between null fills",
			deals: fills,
			exp: []order.TradeHistory{
				{Price: 109777.5, Amount: 5, Fee: 0.0329, FeeAsset: "USDT", Exchange: exchangeName, TID: "9466823344", Side: order.Buy, Timestamp: time.UnixMilli(1761887134000)},
				{Price: 109650.1, Amount: 3, Fee: 0.0197, FeeAsset: "USDC", Exchange: exchangeName, TID: "9466823351", Side: order.Buy, Timestamp: time.UnixMilli(1761887135123)},
				{Price: 109702.4, Amount: 7, Fee: 0.0154, FeeAsset: "BTC", Exchange: exchangeName, TID: "9466823362", Side: order.Sell, Timestamp: time.UnixMilli(1761887136000), IsMaker: true},
				{Price: 109702.5, Amount: 1, Fee: 0.0022, FeeAsset: "BTC", Exchange: exchangeName, TID: "9466823363", Side: order.Sell, Timestamp: time.UnixMilli(1761887136000), IsMaker: true},
				{Price: 109811.9, Amount: 2, Fee: 0.0088, FeeAsset: "USDT", Exchange: exchangeName, TID: "9466823370", Side: order.Sell, Timestamp: time.UnixMilli(1761887137000)},
				{Price: 109778.6, Amount: 4, Fee: 0.0263, FeeAsset: "USDT", Exchange: exchangeName, TID: "9466823383", Side: order.Buy, Timestamp: time.UnixMilli(1761887138000)},
			},
		},
		{
			name: "a limit order's fills at its price listed newest first, the later a maker's without a fee",
			deals: []*FuturesOrderDealResponse{
				{
					ID: "9466823391", Symbol: "BTC_USDT", Side: FuturesSideOpenLong, Volume: 2, Price: 109780, FeeCurrency: currency.USDT, Category: 1,
					OrderID: "739106551624717316", Timestamp: types.Time(time.UnixMilli(1761887140000)),
				},
				{
					ID: "9466823390", Symbol: "BTC_USDT", Side: FuturesSideOpenLong, Volume: 3, Price: 109780, Fee: 0.0198, FeeCurrency: currency.USDT,
					IsTaker: true, Category: 1, OrderID: "739106551624717316", Timestamp: types.Time(time.UnixMilli(1761887139000)),
				},
			},
			exp: []order.TradeHistory{
				{Price: 109780, Amount: 2, FeeAsset: "USDT", Exchange: exchangeName, TID: "9466823391", Side: order.Buy, Timestamp: time.UnixMilli(1761887140000), IsMaker: true},
				{Price: 109780, Amount: 3, Fee: 0.0198, FeeAsset: "USDT", Exchange: exchangeName, TID: "9466823390", Side: order.Buy, Timestamp: time.UnixMilli(1761887139000)},
			},
		},
		{name: "no fills", exp: []order.TradeHistory{}},
		{name: "an empty list", deals: []*FuturesOrderDealResponse{}, exp: []order.TradeHistory{}},
		{name: "only null fills", deals: []*FuturesOrderDealResponse{nil, nil}, exp: []order.TradeHistory{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, futuresTradeHistory(exchangeName, tc.deals), "each fill should be returned as a trade, in the order listed, passing over null fills")
		})
	}
}

func TestSubmitOrder(t *testing.T) {
	t.Parallel()
	kas := currency.NewPair(currency.NewCode("KAS"), currency.USDT)
	placement := func(params url.Values, reply string) spotRoute {
		return spotRoute{method: http.MethodPost, path: "order", params: params, reply: reply}
	}
	// SubmitOrder reports the pair the caller submitted rather than one re-parsed from the response symbol. The
	// venue echoes the symbol concatenated without a delimiter, and a naive split mis-reads most MEXC symbols
	// (METALUSDT read as MET/ALUSDT).
	t.Run("pair is the one submitted", func(t *testing.T) {
		t.Parallel()
		metal := currency.NewPair(currency.NewCode("METAL"), currency.USDT)
		ex := testExchangeFor(t, spotHandler(t, placement(
			url.Values{"symbol": {"METALUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"10"}, "price": {"2.5"}},
			`{"symbol":"METALUSDT","orderId":"1","clientOrderId":"c1","price":"2.5","origQty":"10","executedQty":"0","type":"LIMIT","side":"BUY","status":"NEW","transactTime":1736409765052}`,
		)), liveUnavailable)
		resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: metal, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Amount: 10, Price: 2.5})
		require.NoError(t, err, "SubmitOrder must not error")
		exp := &order.SubmitResponse{
			Exchange: ex.Name, Type: order.Limit, Side: order.Buy, Pair: metal, AssetType: asset.Spot, Status: order.New, OrderID: "1", ClientOrderID: "c1",
			Price: 2.5, Amount: 10, RemainingAmount: 10, Date: time.UnixMilli(1736409765052), LastUpdated: time.UnixMilli(1736409765052), TimeInForce: order.GoodTillCancel,
		}
		assert.Equal(t, exp, resp, "the placed order should carry the pair submitted, not a mis-split of METALUSDT")
	})

	// An acknowledgement for a market buy of 171.65 KAS, which carries no status and may carry no client order ID
	marketBuyAck := func(clientOrderID string) string {
		return `{"symbol":"KASUSDT","orderId":"C02__728298455591530497024",` + clientOrderID + `"price":"0","origQty":"171.65","executedQty":"0","type":"MARKET","side":"BUY","transactTime":1736409765052}`
	}
	marketBuy := func(exchangeName, clientOrderID string) *order.SubmitResponse {
		return &order.SubmitResponse{
			Exchange: exchangeName, Type: order.Market, Side: order.Buy, Pair: kas, AssetType: asset.Spot, Status: order.New, OrderID: "C02__728298455591530497024",
			ClientOrderID: clientOrderID, Amount: 171.65, RemainingAmount: 171.65, Date: time.UnixMilli(1736409765052), LastUpdated: time.UnixMilli(1736409765052),
		}
	}

	// Covers MEXC's create-order ACK, which carries an orderId but no status field (unlike Binance). A populated
	// OrderID from a successful NewOrder means the order was placed, so the response must report a placed status
	// and WasOrderPlaced() must be true; otherwise a filled market order is mis-read as never placed.
	t.Run("placed when the status is absent", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, spotHandler(t, placement(
			url.Values{"symbol": {"KASUSDT"}, "side": {"BUY"}, "type": {"MARKET"}, "quantity": {"171.65"}},
			marketBuyAck(`"clientOrderId":"sbo000045",`),
		)), liveUnavailable)
		resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: kas, AssetType: asset.Spot, Side: order.Buy, Type: order.Market, Amount: 171.65})
		require.NoError(t, err, "SubmitOrder must not error")
		assert.Equal(t, marketBuy(ex.Name, "sbo000045"), resp, "an accepted order with an ID should be returned with a placed status, not UnknownStatus")
		// The engine derives its Detail from this SubmitResponse (DeriveDetail copies Status), and
		// order_placed on the gRPC boundary is Detail.WasOrderPlaced(): prove the status maps to placed.
		assert.True(t, (&order.Detail{Status: resp.Status}).WasOrderPlaced(), "the derived detail should report the order as placed")
	})

	// SubmitOrder falls back to the request client id when the New Order ACK omits clientOrderId, which MEXC does
	// not echo.
	t.Run("client order ID is reported", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, spotHandler(t, placement(
			url.Values{"symbol": {"KASUSDT"}, "side": {"BUY"}, "type": {"MARKET"}, "quantity": {"171.65"}, "newClientOrderId": {"sbo000045"}},
			marketBuyAck(""),
		)), liveUnavailable)
		resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: kas, AssetType: asset.Spot, Side: order.Buy, Type: order.Market, Amount: 171.65, ClientOrderID: "sbo000045"})
		require.NoError(t, err, "SubmitOrder must not error")
		assert.Equal(t, marketBuy(ex.Name, "sbo000045"), resp, "the placed order should carry the request's client order ID when the ACK omits it")
	})

	// The response falls back to the submitted client order ID, so only the request shows whether it was sent
	t.Run("spot sends the submitted fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			submit order.Submit
			params url.Values
			reply  string
			exp    order.SubmitResponse
		}{
			{
				name:   "a limit order with a client order ID",
				submit: order.Submit{Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell, Type: order.Limit, Amount: 0.5, Price: 25000, ClientOrderID: "sbo000046"},
				params: url.Values{"symbol": {"BTCUSDT"}, "newClientOrderId": {"sbo000046"}, "side": {"SELL"}, "type": {"LIMIT"}, "quantity": {"0.5"}, "price": {"25000"}},
				reply:  `{"symbol":"BTCUSDT","orderId":"1","type":"LIMIT","side":"SELL","status":"NEW"}`,
				exp: order.SubmitResponse{
					Type: order.Limit, Side: order.Sell, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Status: order.New, OrderID: "1", ClientOrderID: "sbo000046",
					TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:   "a market order by quote amount",
				submit: order.Submit{Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Market, QuoteAmount: 50},
				params: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"MARKET"}, "quoteOrderQty": {"50"}},
				reply:  `{"symbol":"BTCUSDT","orderId":"1","origQty":"0.001","type":"MARKET","side":"BUY","status":"NEW"}`,
				exp: order.SubmitResponse{
					Type: order.Market, Side: order.Buy, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Status: order.New, OrderID: "1", QuoteAmount: 50,
					Amount: 0.001, RemainingAmount: 0.001,
				},
			},
			{
				name:   "a limit order at 1x leverage",
				submit: order.Submit{Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Amount: 0.5, Price: 25000, Leverage: 1},
				params: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"0.5"}, "price": {"25000"}},
				reply:  `{"symbol":"BTCUSDT","orderId":"1","type":"LIMIT","side":"BUY","status":"NEW"}`,
				exp: order.SubmitResponse{
					Type: order.Limit, Side: order.Buy, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Status: order.New, OrderID: "1", TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:   "a limit order of an unformatted pair",
				submit: order.Submit{Pair: unformattedPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Amount: 0.5, Price: 25000},
				params: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"0.5"}, "price": {"25000"}},
				reply:  `{"symbol":"BTCUSDT","orderId":"1","type":"LIMIT","side":"BUY","status":"NEW"}`,
				exp: order.SubmitResponse{
					Type: order.Limit, Side: order.Buy, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Status: order.New, OrderID: "1", TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:   "a market order without margin",
				submit: order.Submit{Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell, Type: order.Market, Amount: 0.5, MarginType: margin.NoMargin},
				params: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"MARKET"}, "quantity": {"0.5"}},
				reply:  `{"symbol":"BTCUSDT","orderId":"1","origQty":"0.5","type":"MARKET","side":"SELL","status":"NEW"}`,
				exp: order.SubmitResponse{
					Type: order.Market, Side: order.Sell, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Status: order.New, OrderID: "1", Amount: 0.5, RemainingAmount: 0.5,
				},
			},
			{
				name:   "a limit order partly filled as it is placed",
				submit: order.Submit{Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Amount: 0.5, Price: 25000},
				params: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"0.5"}, "price": {"25000"}},
				reply:  `{"symbol":"BTCUSDT","orderId":"1","price":"25000","origQty":"0.5","executedQty":"0.2","type":"LIMIT","side":"BUY","status":"PARTIALLY_FILLED"}`,
				exp: order.SubmitResponse{
					Type: order.Limit, Side: order.Buy, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Status: order.PartiallyFilled, OrderID: "1", Price: 25000,
					Amount: 0.5, RemainingAmount: 0.3, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:   "the documented acknowledgement",
				submit: order.Submit{Pair: currency.NewPair(currency.MX, currency.USDT), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Amount: 50, Price: 0.1},
				params: url.Values{"symbol": {"MXUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"50"}, "price": {"0.1"}},
				reply: `{"symbol":"MXUSDT","orderId":"06a480e69e604477bfb48dddd5f0b750","orderListId":-1,"price":"0.1","origQty":"50","type":"LIMIT","side":"BUY",` +
					`"stpMode":"","transactTime":1666676533741}`,
				exp: order.SubmitResponse{
					Type: order.Limit, Side: order.Buy, Pair: currency.NewPair(currency.MX, currency.USDT), AssetType: asset.Spot, Status: order.New,
					OrderID: "06a480e69e604477bfb48dddd5f0b750", Price: 0.1, Amount: 50, RemainingAmount: 50, Date: time.UnixMilli(1666676533741),
					LastUpdated: time.UnixMilli(1666676533741), TimeInForce: order.GoodTillCancel,
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := testExchangeFor(t, spotHandler(t, placement(tc.params, tc.reply)), liveUnavailable)
				submit := tc.submit
				submit.Exchange = ex.Name
				resp, err := ex.SubmitOrder(t.Context(), &submit)
				require.NoError(t, err, "SubmitOrder must not error")
				tc.exp.Exchange = ex.Name
				assert.Equal(t, &tc.exp, resp, "the placed order should be returned")
			})
		}
	})

	t.Run("an acknowledgement without an order ID or status", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, spotHandler(t, placement(
			url.Values{"symbol": {"KASUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"100"}, "price": {"0.03"}}, `{"symbol":"KASUSDT","type":"LIMIT","side":"BUY"}`,
		)), liveUnavailable)
		resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: kas, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Amount: 100, Price: 0.03})
		assert.False(t, err == nil && (&order.Detail{Status: resp.Status}).WasOrderPlaced(), "the order should not be reported as placed")
	})

	t.Run("a spot order MEXC refuses", func(t *testing.T) {
		t.Parallel()
		assertSpotRefusalReturned(t, func(ex *Exchange) error {
			resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: kas, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Amount: 100, Price: 0.03})
			assert.Nil(t, resp, "no order should be returned")
			return err
		})
	})

	// The order side is mapped to MEXC's BUY/SELL enum: a long side (Bid/Buy/Long) must reach the venue as BUY and a
	// short side (Ask/Sell/Short) as SELL, not the order.Side string, and an unset side must be rejected rather than
	// sent as UNKNOWN.
	t.Run("side maps to the venue enum", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			side order.Side
			sent string
			exp  order.Side
		}{
			{side: order.Bid, sent: "BUY", exp: order.Buy},
			{side: order.Buy, sent: "BUY", exp: order.Buy},
			{side: order.Long, sent: "BUY", exp: order.Buy},
			{side: order.Ask, sent: "SELL", exp: order.Sell},
			{side: order.Sell, sent: "SELL", exp: order.Sell},
			{side: order.Short, sent: "SELL", exp: order.Sell},
		} {
			t.Run(tc.side.String(), func(t *testing.T) {
				t.Parallel()
				ex := testExchangeFor(t, spotHandler(t, placement(
					url.Values{"symbol": {"KASUSDT"}, "side": {tc.sent}, "type": {"LIMIT"}, "quantity": {"100"}, "price": {"0.03"}},
					`{"symbol":"KASUSDT","orderId":"1","clientOrderId":"c1","price":"0.03","origQty":"100","executedQty":"0","type":"LIMIT","side":"`+tc.sent+
						`","status":"NEW","transactTime":1736409765052}`,
				)), liveUnavailable)
				resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: kas, AssetType: asset.Spot, Side: tc.side, Type: order.Limit, Amount: 100, Price: 0.03})
				require.NoErrorf(t, err, "SubmitOrder must place a %s order", tc.side)
				exp := &order.SubmitResponse{
					Exchange: ex.Name, Type: order.Limit, Side: tc.exp, Pair: kas, AssetType: asset.Spot, Status: order.New, OrderID: "1", ClientOrderID: "c1",
					Price: 0.03, Amount: 100, RemainingAmount: 100, Date: time.UnixMilli(1736409765052), LastUpdated: time.UnixMilli(1736409765052),
					TimeInForce: order.GoodTillCancel,
				}
				assert.Equalf(t, exp, resp, "the %s order should be placed as a %s", tc.side, tc.sent)
			})
		}
		t.Run("unset side refused", func(t *testing.T) {
			t.Parallel()
			ex := newUnsentTestExchange(t)
			resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: kas, AssetType: asset.Spot, Side: order.UnknownSide, Type: order.Limit, Amount: 100, Price: 0.03})
			require.ErrorIs(t, err, order.ErrSideIsInvalid, "an unset side must be rejected, not sent as UNKNOWN")
			assert.Nil(t, resp, "no order should be returned")
		})
	})

	// Stamps each submitted order with its acknowledgement's transactTime, the time the venue created it, whatever
	// the order's type
	t.Run("order is dated", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			ack    string
			submit order.Submit
			params url.Values
			exp    order.SubmitResponse
		}{
			{
				name:   "limit",
				ack:    `{"symbol":"BTCUSDT","orderId":"L1","orderListId":-1,"price":"50000","origQty":"0.001","type":"LIMIT","side":"BUY","transactTime":1666676533741}`,
				submit: order.Submit{Type: order.Limit, Side: order.Buy, Amount: 0.001, Price: 50000},
				params: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"0.001"}, "price": {"50000"}},
				exp:    order.SubmitResponse{Type: order.Limit, Side: order.Buy, OrderID: "L1", Price: 50000, TimeInForce: order.GoodTillCancel},
			},
			{
				name:   "market",
				ack:    `{"symbol":"BTCUSDT","orderId":"M1","orderListId":-1,"price":"0","origQty":"0.001","type":"MARKET","side":"SELL","transactTime":1666676533741}`,
				submit: order.Submit{Type: order.Market, Side: order.Sell, Amount: 0.001},
				params: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"MARKET"}, "quantity": {"0.001"}},
				exp:    order.SubmitResponse{Type: order.Market, Side: order.Sell, OrderID: "M1"},
			},
			{
				name:   "post-only",
				ack:    `{"symbol":"BTCUSDT","orderId":"P1","orderListId":-1,"price":"50000","origQty":"0.001","type":"LIMIT_MAKER","side":"BUY","transactTime":1666676533741}`,
				submit: order.Submit{Type: order.Limit, TimeInForce: order.PostOnly, Side: order.Buy, Amount: 0.001, Price: 50000},
				params: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT_MAKER"}, "quantity": {"0.001"}, "price": {"50000"}},
				exp:    order.SubmitResponse{Type: order.Limit, Side: order.Buy, OrderID: "P1", Price: 50000, TimeInForce: order.PostOnly},
			},
			{
				name:   "immediate or cancel",
				ack:    `{"symbol":"BTCUSDT","orderId":"I1","orderListId":-1,"price":"50000","origQty":"0.001","type":"IMMEDIATE_OR_CANCEL","side":"SELL","transactTime":1666676533741}`,
				submit: order.Submit{Type: order.Limit, TimeInForce: order.ImmediateOrCancel, Side: order.Sell, Amount: 0.001, Price: 50000},
				params: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"IMMEDIATE_OR_CANCEL"}, "quantity": {"0.001"}, "price": {"50000"}},
				exp:    order.SubmitResponse{Type: order.Limit, Side: order.Sell, OrderID: "I1", Price: 50000, TimeInForce: order.ImmediateOrCancel},
			},
			{
				name:   "fill or kill",
				ack:    `{"symbol":"BTCUSDT","orderId":"F1","orderListId":-1,"price":"50000","origQty":"0.001","type":"FILL_OR_KILL","side":"BUY","transactTime":1666676533741}`,
				submit: order.Submit{Type: order.Limit, TimeInForce: order.FillOrKill, Side: order.Buy, Amount: 0.001, Price: 50000},
				params: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"FILL_OR_KILL"}, "quantity": {"0.001"}, "price": {"50000"}},
				exp:    order.SubmitResponse{Type: order.Limit, Side: order.Buy, OrderID: "F1", Price: 50000, TimeInForce: order.FillOrKill},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := testExchangeFor(t, spotHandler(t, placement(tc.params, tc.ack)), liveUnavailable)
				s := tc.submit
				s.Exchange, s.Pair, s.AssetType = ex.Name, currency.NewBTCUSDT(), asset.Spot
				resp, err := ex.SubmitOrder(t.Context(), &s)
				require.NoError(t, err, "SubmitOrder must not error")
				exp := tc.exp
				exp.Exchange, exp.Pair, exp.AssetType, exp.Status, exp.Amount, exp.RemainingAmount = ex.Name, currency.NewBTCUSDT(), asset.Spot, order.New, 0.001, 0.001
				exp.Date, exp.LastUpdated = time.UnixMilli(1666676533741), time.UnixMilli(1666676533741)
				assert.Equal(t, &exp, resp, "the placed order should be dated with the acknowledgement's transactTime")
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
		acknowledged := func(exchangeName string, amount float64) *order.SubmitResponse {
			return &order.SubmitResponse{
				Exchange: exchangeName, Type: order.Market, Side: order.Buy, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Status: order.New, QuoteAmount: 6,
				OrderID: "Q1", Price: 0.183503, Amount: amount, RemainingAmount: amount, Date: time.UnixMilli(1717705054066), LastUpdated: time.UnixMilli(1717705054066),
			}
		}
		readBackAs := func(exchangeName string, status order.Status, executed float64) *order.SubmitResponse {
			// Variables, not constants: a constant quotient is exact, while the read-back divides the decoded float64 values
			cost, amount := 5.72522853, 32.69
			resp := acknowledged(exchangeName, amount)
			resp.Status, resp.RemainingAmount, resp.AverageExecutedPrice, resp.Cost = status, amount-executed, cost/executed, cost
			resp.LastUpdated = time.UnixMilli(1717705054000)
			return resp
		}
		for _, tc := range []struct {
			name, originalQuantity, readBackReply string
			readBack                              bool
			exp                                   func(exchangeName string) *order.SubmitResponse
		}{
			{name: "acknowledged without a quantity", originalQuantity: "0", readBackReply: filled, readBack: true, exp: func(name string) *order.SubmitResponse { return readBackAs(name, order.Filled, 32.69) }},
			{
				name: "read back partly filled", originalQuantity: "0", readBack: true,
				readBackReply: strings.NewReplacer(`"executedQty":"32.69"`, `"executedQty":"12.69"`, "FILLED", "PARTIALLY_FILLED").Replace(filled),
				exp:           func(name string) *order.SubmitResponse { return readBackAs(name, order.PartiallyFilled, 12.69) },
			},
			{
				name: "read back at a quantity below one, updated since it was made", originalQuantity: "0", readBack: true,
				readBackReply: strings.NewReplacer(`"32.69"`, `"0.5"`, `"updateTime":1717705054000`, `"updateTime":1717705055000`).Replace(filled),
				exp: func(name string) *order.SubmitResponse {
					resp := readBackAs(name, order.Filled, 0.5)
					resp.Amount, resp.RemainingAmount, resp.LastUpdated = 0.5, 0, time.UnixMilli(1717705055000)
					return resp
				},
			},
			{name: "acknowledged with a quantity", originalQuantity: "32.69", readBackReply: filled, exp: func(name string) *order.SubmitResponse { return acknowledged(name, 32.69) }},
			{name: "read back fails", originalQuantity: "0", readBack: true, exp: func(name string) *order.SubmitResponse { return acknowledged(name, 0) }},
			{name: "read back is null", originalQuantity: "0", readBackReply: "null", readBack: true, exp: func(name string) *order.SubmitResponse { return acknowledged(name, 0) }},
			{name: "read back has an unknown status", originalQuantity: "0", readBackReply: strings.Replace(filled, "FILLED", "HELD", 1), readBack: true, exp: func(name string) *order.SubmitResponse { return acknowledged(name, 0) }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var readBack atomic.Bool
				routes := spotHandler(t, placement(
					url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"MARKET"}, "quoteOrderQty": {"6"}},
					`{"symbol":"BTCUSDT","orderId":"Q1","orderListId":-1,"price":"0.183503","origQty":"`+tc.originalQuantity+`","type":"MARKET","side":"BUY","transactTime":1717705054066}`,
				), spotRoute{method: http.MethodGet, path: "order", params: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"Q1"}}, reply: tc.readBackReply})
				ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodGet {
						readBack.Store(true)
						if tc.readBackReply == "" {
							http.Error(w, `{"code":-2013,"msg":"Order does not exist."}`, http.StatusBadRequest)
							return
						}
					}
					routes(w, r)
				}, liveUnavailable)
				resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Market, QuoteAmount: 6})
				require.NoError(t, err, "SubmitOrder must not error")
				assert.Equal(t, tc.readBack, readBack.Load(), "the order should be read back only when acknowledged without a quantity")
				assert.Equal(t, tc.exp(ex.Name), resp, "the placed order should carry its outcome when read back, and the acknowledgement's terms otherwise")
			})
		}
		t.Run("read back without a quantity", func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, spotHandler(t, spotRoute{
				method: http.MethodGet, path: "order", params: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"Q1"}}, reply: strings.Replace(filled, `"origQty":"32.69"`, `"origQty":"0"`, 1),
			}), liveUnavailable)
			resp := &order.SubmitResponse{Pair: currency.NewBTCUSDT(), OrderID: "Q1", Status: order.New}
			require.NoError(t, ex.readBackMarketOrder(t.Context(), resp), "readBackMarketOrder must not error")
			assert.Equal(t, order.Filled, resp.Status, "the order should be read back as filled")
			assert.Zero(t, resp.RemainingAmount, "a filled order should have nothing left to fill")
		})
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
		start := time.Now()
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
		if err != nil {
			return
		}
		require.NotNil(t, resp, "SubmitOrder must return the placed order")
		_, err = parseFuturesOrderID(resp.OrderID)
		assert.NoError(t, err, "the placed order should carry the venue's numeric order ID")
		assert.GreaterOrEqual(t, resp.Leverage, 1.0, "the isolated open should take the account's leverage")
		assert.WithinRange(t, resp.Date, start.Add(-time.Minute), time.Now().Add(time.Minute), "the order should be dated when the venue placed it")
		exp := &order.SubmitResponse{
			Exchange: ex.Name, Type: order.Limit, Side: order.Buy, Pair: futuresTradablePair, AssetType: asset.Futures, TimeInForce: order.PostOnly,
			Leverage: resp.Leverage, Price: liveRestingBuyPrice, Amount: 1, MarginType: margin.Isolated, Status: order.New, OrderID: resp.OrderID,
			Date: resp.Date, LastUpdated: resp.Date,
		}
		assert.Equal(t, exp, resp, "the placed order should carry the terms it was submitted with")
	})
	// The checks below run on e after the futures case's calls, so this one runs on an exchange not yet called
	t.Run("nil refused on an exchange not yet called", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		_, err := ex.SubmitOrder(t.Context(), nil)
		require.ErrorIs(t, err, order.ErrSubmissionIsNil, "SubmitOrder must refuse a nil submission")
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
			reduceOnly, leveraged, isolated := s, s, s
			reduceOnly.ReduceOnly, leveraged.Leverage, isolated.MarginType = true, 2, margin.Isolated
			refusals["reduce-only "+kind+" order"] = refusal{s: reduceOnly, err: errReduceOnlyUnsupported}
			refusals[kind+" order at 2x leverage"] = refusal{s: leveraged, err: order.ErrSubmitLeverageNotSupported}
			refusals["isolated margin "+kind+" order"] = refusal{s: isolated, err: margin.ErrMarginTypeUnsupported}
		}
		for _, leverage := range []float64{-1, 0.5, 1.000001, 500, math.NaN()} {
			refusals[fmt.Sprintf("leverage %v", leverage)] = refusal{
				s:   order.Submit{Side: order.Buy, Type: order.Limit, Price: 45000, Amount: 0.001, Leverage: leverage},
				err: order.ErrSubmitLeverageNotSupported,
			}
		}
		for _, marginType := range []margin.Type{margin.Isolated, margin.Multi, margin.SpotIsolated, margin.Unknown} {
			refusals[marginType.String()+" margin type"] = refusal{
				s:   order.Submit{Side: order.Sell, Type: order.Market, Amount: 0.001, MarginType: marginType},
				err: margin.ErrMarginTypeUnsupported,
			}
		}
		maps.Copy(refusals, map[string]refusal{
			"reduce-only market buy by quote amount":        {s: order.Submit{Side: order.Buy, Type: order.Market, QuoteAmount: 100, ReduceOnly: true}, err: errReduceOnlyUnsupported},
			"market buy by quote amount at 2x leverage":     {s: order.Submit{Side: order.Buy, Type: order.Market, QuoteAmount: 100, Leverage: 2}, err: order.ErrSubmitLeverageNotSupported},
			"isolated margin market buy by quote amount":    {s: order.Submit{Side: order.Buy, Type: order.Market, QuoteAmount: 100, MarginType: margin.Isolated}, err: margin.ErrMarginTypeUnsupported},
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
				ex := newUnsentTestExchange(t)
				tc.s.Exchange, tc.s.AssetType, tc.s.Pair = ex.Name, asset.Spot, spotTradablePair
				resp, err := ex.SubmitOrder(t.Context(), &tc.s)
				require.ErrorIs(t, err, tc.err, "SubmitOrder must refuse a setting the spot order would be placed without")
				assert.ErrorContains(t, err, "on a spot order", "the refusal should name the order's asset")
				assert.Nil(t, resp, "no order should be returned")
			})
		}
	})
	for a, pair := range map[asset.Item]currency.Pair{asset.Spot: spotTradablePair, asset.Futures: futuresTradablePair} {
		for name, tc := range map[string]struct {
			submit order.Submit
			want   error
		}{
			"stop-limit order": {order.Submit{Type: order.StopLimit, Price: 45000, TriggerPrice: 44000}, order.ErrUnsupportedOrderType},
			"stop-market order with a slippage tolerance": {order.Submit{Type: order.StopMarket, TriggerPrice: 44000, SlippageTolerance: 0.001}, order.ErrUnsupportedOrderType},
			"OCO order": {order.Submit{Type: order.OCO, Price: 45000, RiskManagementModes: order.RiskManagementModes{
				TakeProfit: order.RiskManagement{Price: 46000}, StopLoss: order.RiskManagement{Price: 44000},
			}}, order.ErrUnsupportedOrderType},
			"good-till-time limit order":                          {order.Submit{Type: order.Limit, TimeInForce: order.GoodTillTime, Price: 45000, EndTime: time.Unix(1893456000, 0)}, order.ErrUnsupportedTimeInForce},
			"fill-or-kill market order with a slippage tolerance": {order.Submit{Type: order.Market, TimeInForce: order.FillOrKill, SlippageTolerance: 0.001}, order.ErrUnsupportedTimeInForce},
		} {
			t.Run(a.String()+" "+name+" refused as unsupported", func(t *testing.T) {
				t.Parallel()
				ex := newUnsentTestExchange(t)
				s := tc.submit
				s.Exchange, s.AssetType, s.Pair, s.Side, s.Amount = ex.Name, a, pair, order.Buy, 1
				resp, err := ex.SubmitOrder(t.Context(), &s)
				require.ErrorIs(t, err, tc.want, "SubmitOrder must refuse the type or time in force, not a setting it needs")
				assert.Nil(t, resp, "no order should be returned")
			})
		}
	}
	// Serial, so its calls on e come before the checks below, which fail if a call leaves a request for the next
	t.Run("futures", func(t *testing.T) {
		submit := func(ex *Exchange, s order.Submit) (*order.SubmitResponse, error) {
			s.Exchange, s.AssetType = ex.Name, asset.Futures
			if s.Pair.IsEmpty() {
				s.Pair = futuresTradablePair
			}
			return ex.SubmitOrder(t.Context(), &s)
		}
		_, err := submit(e, order.Submit{Side: order.Buy, Type: order.Market, QuoteAmount: 100})
		require.ErrorIs(t, err, order.ErrAmountIsInvalid, "a futures order sized in quote currency must be refused")
		_, err = submit(e, order.Submit{Side: order.Buy, Type: order.Market, Amount: 1, MarginType: margin.SpotIsolated})
		require.ErrorIs(t, err, margin.ErrMarginTypeUnsupported, "a futures order of a spot margin type must be refused")
		_, err = submit(e, order.Submit{Side: order.Buy, Type: order.Market, Amount: 1, Leverage: 2.5})
		require.ErrorIs(t, err, errInvalidLeverage, "fractional leverage must be refused")
		_, err = submit(e, order.Submit{Side: order.Buy, Type: order.Limit, Price: 1, Amount: 1, TimeInForce: order.GoodTillTime})
		require.ErrorIs(t, err, order.ErrUnsupportedTimeInForce, "a good-till-time futures order must be refused")

		for name, tc := range map[string]struct {
			s   order.Submit
			err error
		}{
			"negative leverage": {order.Submit{Side: order.Buy, Type: order.Market, Amount: 1, Leverage: -5}, errInvalidLeverage},
			"leverage of -1":    {order.Submit{Side: order.Buy, Type: order.Market, Amount: 1, Leverage: -1}, errInvalidLeverage},
			"quote amount of 1": {order.Submit{Side: order.Buy, Type: order.Market, QuoteAmount: 1}, order.ErrAmountIsInvalid},
		} {
			t.Run(name+" refused", func(t *testing.T) {
				t.Parallel()
				_, err := submit(newUnsentTestExchange(t), tc.s)
				assert.ErrorIsf(t, err, tc.err, "SubmitOrder should refuse a %s before sending anything", name)
			})
		}

		t.Run("an order of an unformatted pair", func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t,
				futuresRoute{method: http.MethodGet, path: "private/position/position_mode", data: "1"},
				futuresRoute{
					method: http.MethodPost, path: "private/order/create", data: `{"orderId":"739113577038255616","ts":1761888808839}`,
					body: `{"symbol":"BTC_USDT","vol":1,"side":1,"sideType":"buy","type":5,"openType":2,"positionMode":1,"stpMode":0}`,
				},
			), liveUnavailable)
			resp, err := submit(ex, order.Submit{Pair: unformattedPair, Side: order.Buy, Type: order.Market, Amount: 1, MarginType: margin.Multi})
			require.NoError(t, err, "SubmitOrder must not error for futures")
			assert.Equal(t, futuresTradablePair, resp.Pair, "the placed order should name the contract in MEXC's form")
		})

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

		for timeInForce, orderType := range map[order.TimeInForce]string{
			order.GoodTillCancel:                  "1",
			order.PostOnly:                        "2",
			order.GoodTillCancel | order.PostOnly: "2",
			order.ImmediateOrCancel:               "3",
			order.FillOrKill:                      "4",
		} {
			for side, reduceOnly := range map[string]bool{"1": false, "2": true} { // To open a long and to close a short
				t.Run(fmt.Sprintf("%s limit order placed as MEXC's type for it, reduce-only %t", timeInForce, reduceOnly), func(t *testing.T) {
					t.Parallel()
					routes := []futuresRoute{{method: http.MethodGet, path: "private/position/position_mode", data: "1"}, {
						method: http.MethodPost, path: "private/order/create",
						body: `{"symbol":"BTC_USDT","price":50000,"vol":1,"side":` + side + `,"sideType":"buy","type":` + orderType + `,"openType":2,"positionMode":1,"stpMode":0}`,
						data: `{"orderId":"739113577038255616","ts":1761888808839}`,
					}}
					if reduceOnly { // Only a closing order reads the open positions
						routes = append(routes, futuresRoute{method: http.MethodGet, path: "private/position/open_positions", query: "symbol=BTC_USDT", data: "[]"})
					}
					handler, placed := countPosts(futuresHandler(t, routes...))
					ex := testExchangeFor(t, handler, liveUnavailable)
					resp, err := submit(ex, order.Submit{Side: order.Buy, Type: order.Limit, TimeInForce: timeInForce, Price: 50000, Amount: 1, MarginType: margin.Multi, ReduceOnly: reduceOnly})
					require.NoError(t, err, "SubmitOrder must not error for futures")
					assert.Equal(t, timeInForce, resp.TimeInForce, "the placed order should carry its time in force")
					assert.EqualValues(t, 1, placed.Load(), "the order should be sent once")
				})
			}
		}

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
				ex := newUnsentTestExchange(t)
				resp, err := submit(ex, tc.s)
				require.ErrorIs(t, err, tc.err, "SubmitOrder must refuse a setting the futures order would be placed without")
				assert.ErrorContains(t, err, "on a futures order", "the refusal should name the order's asset")
				assert.Nil(t, resp, "no order should be returned")
			})
		}

		// A client order ID the venue can't take is refused before anything is sent, the position mode's read included,
		// whether the order opens or closes
		for _, reduceOnly := range []bool{false, true} {
			t.Run("overlong client order ID with reduce-only "+strconv.FormatBool(reduceOnly)+" refused", func(t *testing.T) {
				t.Parallel()
				ex := newUnsentTestExchange(t)
				clientOrderID := strings.Repeat("g", futuresExternalOrderIDLimit+1)
				resp, err := submit(ex, order.Submit{Side: order.Buy, Type: order.Market, Amount: 1, MarginType: margin.Multi, ReduceOnly: reduceOnly, ClientOrderID: clientOrderID})
				require.ErrorIs(t, err, errExternalOrderIDTooLong, "SubmitOrder must refuse a client order ID longer than the venue takes")
				assert.Nil(t, resp, "no order should be returned")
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
			exp := &order.SubmitResponse{
				Exchange: ex.Name, Type: order.Market, Side: order.Buy, Pair: futuresTradablePair, AssetType: asset.Futures, Amount: 1, ClientOrderID: clientOrderID,
				LastUpdated: time.UnixMilli(1761888808839), Date: time.UnixMilli(1761888808839), Status: order.New, OrderID: "739113577038255616", MarginType: margin.Multi,
			}
			assert.Equal(t, exp, resp, "the placed order should carry its client order ID")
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
	require.ErrorIs(t, err, order.ErrSubmissionIsNil, "SubmitOrder must refuse a nil submission")

	_, err = e.SubmitOrder(t.Context(), &order.Submit{Exchange: e.Name})
	require.ErrorIs(t, err, order.ErrPairIsEmpty, "SubmitOrder must refuse a submission without a pair")

	arg := &order.Submit{
		Exchange:  e.Name,
		Pair:      spotTradablePair,
		AssetType: asset.Options,
		Type:      order.Liquidation,
		Side:      order.Long,
		Amount:    1,
	}
	_, err = e.SubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrAssetNotFound, "SubmitOrder must refuse a pair of an asset the exchange holds none of")
	require.ErrorIs(t, err, asset.ErrNotSupported, "SubmitOrder must report the asset unsupported")

	// SubmitOrder assigns the formatted pair back onto the submission, so a failed format leaves it
	// empty for the next call.
	arg.Pair = spotTradablePair
	arg.AssetType = asset.Options
	_, err = e.SubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, asset.ErrNotSupported, "SubmitOrder must refuse the options asset again")

	arg.Pair = spotTradablePair
	arg.AssetType = asset.Spot
	_, err = e.SubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrUnsupportedTimeInForce, "SubmitOrder must refuse a spot liquidation order's time in force")
	require.ErrorIs(t, err, order.ErrUnsupportedOrderType, "SubmitOrder must refuse a spot liquidation order")

	// A submission the shared validator refuses must not reach the venue.
	arg.Type = order.Limit
	arg.Side = order.Sell
	arg.Amount = -1
	arg.QuoteAmount = 100
	_, err = e.SubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrAmountIsInvalid, "SubmitOrder must refuse a negative amount")

	// A zero amount and a missing limit price surface through the shared validator, ahead of the venue's own limits
	arg.Amount = 0
	arg.QuoteAmount = 0
	_, err = e.SubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrAmountIsInvalid, "SubmitOrder must refuse an order without an amount")

	arg.Amount = .1
	_, err = e.SubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrPriceMustBeSetIfLimitOrder, "SubmitOrder must refuse a limit order without a price")

	t.Run("spot live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		tradeLockLiveOrders(t)
		pair, err := ex.FormatExchangeCurrency(spotTradablePair, asset.Spot)
		require.NoError(t, err, "FormatExchangeCurrency must not error")
		start := time.Now()
		// A sell far above the market rests unfilled until it is cancelled
		resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: spotTradablePair, AssetType: asset.Spot, Side: order.Sell, Type: order.Limit, Amount: .1, Price: 1234567})
		require.NoError(t, err, "SubmitOrder must place the resting sell")
		require.NotNil(t, resp, "SubmitOrder must return the placed order")
		ctx := context.WithoutCancel(t.Context())
		t.Cleanup(func() {
			// Another live case cancelling every order of the pair can take it first
			if err := ex.CancelOrder(ctx, &order.Cancel{OrderID: resp.OrderID, Pair: spotTradablePair, AssetType: asset.Spot}); err != nil {
				assertWrapperUnknownOrder(t, err)
			}
		})
		assert.NotEmpty(t, resp.OrderID, "the placed order should carry the venue's order ID")
		assert.WithinRange(t, resp.Date, start.Add(-time.Minute), time.Now().Add(time.Minute), "the order should be dated when the venue placed it")
		exp := &order.SubmitResponse{
			Exchange: ex.Name, Type: order.Limit, Side: order.Sell, Pair: pair, AssetType: asset.Spot, Status: order.New, OrderID: resp.OrderID, Price: 1234567,
			Amount: .1, RemainingAmount: .1, Date: resp.Date, LastUpdated: resp.Date, TimeInForce: order.GoodTillCancel,
		}
		assert.Equal(t, exp, resp, "the placed order should carry the terms it was submitted with")
	})
}

func TestCancelOrder(t *testing.T) {
	t.Parallel()
	// Sends the delimiter-free symbol the exchange expects: a cancel for a pair carrying a delimiter must not put
	// that delimiter on the wire. The reply is MEXC's documented example, with its order ID quoted as the venue sends
	// order IDs; the cancel does not read it
	for name, tc := range map[string]struct {
		clientOrderID string
		params        url.Values
	}{
		"symbol is formatted":     {params: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"111"}}},
		"client order ID is sent": {clientOrderID: "myOrder1", params: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"111"}, "origClientOrderId": {"myOrder1"}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			handler, requests := countRequests(spotHandler(t, spotRoute{
				method: http.MethodDelete,
				path:   "order",
				params: tc.params,
				reply: `{"symbol":"LTCBTC","origClientOrderId":"myOrder1","orderId":"4","clientOrderId":"cancelMyOrder1","price":"2.00000000",` +
					`"origQty":"1.00000000","executedQty":"0.00000000","cummulativeQuoteQty":"0.00000000","status":"CANCELED","type":"LIMIT","side":"BUY"}`,
			}))
			ex := testExchangeFor(t, handler, liveUnavailable)
			err := ex.CancelOrder(t.Context(), &order.Cancel{OrderID: "111", ClientOrderID: tc.clientOrderID, AssetType: asset.Spot, Pair: currency.NewPairWithDelimiter("BTC", "USDT", "-")})
			assert.NoError(t, err, "CancelOrder should send the delimiter-free symbol and the order's own IDs")
			assert.EqualValues(t, 1, requests.Load(), "the cancel should be sent once")
		})
	}

	t.Run("futures live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		err := ex.CancelOrder(t.Context(), &order.Cancel{OrderID: "739106551624717312", AssetType: asset.Futures})
		assert.Truef(t, refusedAsAbsentOrder(err), "CancelOrder should be refused with code 2040 for an order the account does not hold, not %v", err)
	})
	// The checks below run on e after the futures case's calls, so this one runs on an exchange not yet called
	t.Run("nil refused on an exchange not yet called", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		require.ErrorIs(t, ex.CancelOrder(t.Context(), nil), order.ErrCancelOrderIsNil, "CancelOrder must refuse a nil cancellation")
	})
	// Serial, so its calls on e come before the checks below, which fail if a call leaves a request for the next
	t.Run("futures", func(t *testing.T) {
		cancel := func(ex *Exchange, c order.Cancel) error {
			c.AssetType = asset.Futures
			return ex.CancelOrder(t.Context(), &c)
		}
		require.ErrorIs(t, cancel(e, order.Cancel{}), order.ErrOrderIDNotSet, "CancelOrder must refuse a futures cancellation without an order ID")
		require.ErrorIs(t, cancel(e, order.Cancel{ClientOrderID: "gct-1"}), currency.ErrCurrencyPairEmpty, "a client order ID must be named with its pair")
		require.ErrorIs(t, cancel(e, order.Cancel{OrderID: "abc"}), errInvalidFuturesID, "CancelOrder must refuse a futures order ID that is not a number")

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
	require.ErrorIs(t, err, order.ErrCancelOrderIsNil, "CancelOrder must refuse a nil cancellation")

	err = e.CancelOrder(t.Context(), &order.Cancel{})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CancelOrder must refuse a cancellation without an order ID")

	err = e.CancelOrder(t.Context(), &order.Cancel{OrderID: "987654"})
	require.ErrorIs(t, err, asset.ErrNotSupported, "CancelOrder must refuse a cancellation without an asset")

	err = e.CancelOrder(t.Context(), &order.Cancel{OrderID: "987654", Pair: spotTradablePair, AssetType: asset.Options})
	require.ErrorIs(t, err, asset.ErrNotSupported, "CancelOrder must refuse an unsupported asset")

	err = e.CancelOrder(t.Context(), &order.Cancel{OrderID: "987654", AssetType: asset.Spot})
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "CancelOrder must refuse a spot cancellation without a pair")

	t.Run("spot live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		// Order 987654 is assumed unused, so with the dashed pair sent as BTCUSDT, MEXC's refusal should be of an unknown
		// order; the refusal is not verified live
		dashed := currency.NewPairWithDelimiter(spotTradablePair.Base.String(), spotTradablePair.Quote.String(), currency.DashDelimiter)
		err := ex.CancelOrder(t.Context(), &order.Cancel{OrderID: "987654", Pair: dashed, AssetType: asset.Spot})
		assertWrapperUnknownOrder(t, err)
	})
}

func TestCancelFuturesOrder(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		err := ex.cancelFuturesOrder(t.Context(), &order.Cancel{OrderID: "739106551624717312", AssetType: asset.Futures})
		assert.Truef(t, refusedAsAbsentOrder(err), "cancelFuturesOrder should be refused with code 2040 for an order the account does not hold, not %v", err)
	})

	byOrderID := func(data, envelope string) *futuresRoute {
		return &futuresRoute{method: http.MethodPost, path: "private/order/cancel", body: `[739106551624717312]`, data: data, envelope: envelope}
	}
	byClientOrderID := func(clientOrderID, data, envelope string) *futuresRoute {
		return &futuresRoute{method: http.MethodPost, path: "private/order/cancel_with_external", body: `{"symbol":"BTC_USDT","externalOid":"` + clientOrderID + `"}`, data: data, envelope: envelope}
	}
	const (
		cancelled = `{"orderId":739106551624717312,"errorCode":0,"errorMsg":"success"}`
		notHeld   = `{"orderId":739106551624717312,"errorCode":2040,"errorMsg":"order not exist"}`
		closed    = `{"orderId":739106551624717312,"errorCode":2041,"errorMsg":"order state cannot be cancelled"}`
		another   = `{"orderId":739106551624717313,"errorCode":0,"errorMsg":"success"}`
		refusal   = `"success":false,"code":602,"message":"Signature verification failed!"`
	)
	const longest = "gct-0123456789abcdef0123456789ab"
	for _, tc := range []struct {
		name    string
		cancel  order.Cancel
		route   *futuresRoute
		err     error
		message string
	}{
		{name: "by order ID", cancel: order.Cancel{OrderID: "739106551624717312"}, route: byOrderID("["+cancelled+"]", "")},
		{name: "by order ID with leading zeros", cancel: order.Cancel{OrderID: "000739106551624717312"}, route: byOrderID("["+cancelled+"]", "")},
		{
			name: "by an order ID a float64 can't hold", cancel: order.Cancel{OrderID: "739106551624717313"},
			route: &futuresRoute{method: http.MethodPost, path: "private/order/cancel", body: `[739106551624717313]`, data: "[" + another + "]"},
		},
		{name: "by order ID beside a client order ID", cancel: order.Cancel{OrderID: "739106551624717312", ClientOrderID: "gct-1", Pair: futuresTradablePair}, route: byOrderID("["+cancelled+"]", "")},
		{name: "by order ID beside a client order ID and no pair", cancel: order.Cancel{OrderID: "739106551624717312", ClientOrderID: "gct-1"}, route: byOrderID("["+cancelled+"]", "")},
		{
			name: "by order ID refused for the order", cancel: order.Cancel{OrderID: "739106551624717312"}, route: byOrderID("["+notHeld+"]", ""),
			err: errFuturesRequestFailed, message: "order 739106551624717312: code 2040: order not exist",
		},
		{
			name: "by order ID with leading zeros refused for the order", cancel: order.Cancel{OrderID: "000739106551624717312"}, route: byOrderID("["+notHeld+"]", ""),
			err: errFuturesRequestFailed, message: "order 000739106551624717312: code 2040: order not exist",
		},
		{
			name: "by order ID refused for an order which can no longer be cancelled", cancel: order.Cancel{OrderID: "739106551624717312"}, route: byOrderID("["+closed+"]", ""),
			err: errFuturesRequestFailed, message: "order 739106551624717312: code 2041: order state cannot be cancelled",
		},
		{
			name: "by order ID refused for the order after another order's outcome", cancel: order.Cancel{OrderID: "739106551624717312"},
			route: byOrderID("["+another+","+notHeld+"]", ""), err: errFuturesRequestFailed, message: "order 739106551624717312: code 2040: order not exist",
		},
		{
			name: "by order ID refused for the order after two outcomes of another order", cancel: order.Cancel{OrderID: "739106551624717312"},
			route: byOrderID("["+another+","+another+","+notHeld+"]", ""), err: errFuturesRequestFailed, message: "order 739106551624717312: code 2040: order not exist",
		},
		{name: "by order ID between null outcomes", cancel: order.Cancel{OrderID: "739106551624717312"}, route: byOrderID("[null,"+cancelled+",null]", "")},
		{
			name: "by order ID refused for the order between null outcomes", cancel: order.Cancel{OrderID: "739106551624717312"}, route: byOrderID("[null,"+notHeld+",null]", ""),
			err: errFuturesRequestFailed, message: "order 739106551624717312: code 2040: order not exist",
		},
		{
			name: "by order ID before another order's refusal", cancel: order.Cancel{OrderID: "739106551624717312"},
			route: byOrderID("["+cancelled+","+strings.Replace(notHeld, "717312", "717313", 1)+"]", ""),
		},
		{name: "by order ID without an outcome", cancel: order.Cancel{OrderID: "739106551624717312"}, route: byOrderID("[]", ""), err: errCancelOutcomeMissing, message: "order 739106551624717312"},
		{name: "by order ID with a null outcome", cancel: order.Cancel{OrderID: "739106551624717312"}, route: byOrderID("[null]", ""), err: errCancelOutcomeMissing},
		{name: "by order ID with another order's outcome", cancel: order.Cancel{OrderID: "739106551624717312"}, route: byOrderID("["+another+"]", ""), err: errCancelOutcomeMissing},
		{
			name: "by order ID refused by the venue", cancel: order.Cancel{OrderID: "739106551624717312"}, route: byOrderID("", refusal),
			err: errFuturesRequestFailed, message: "code 602: Signature verification failed!",
		},
		{name: "by an order ID which is not a number", cancel: order.Cancel{OrderID: "abc"}, err: errInvalidFuturesID},
		{name: "by an order ID which is not a number, beside a client order ID", cancel: order.Cancel{OrderID: "abc", ClientOrderID: "gct-1", Pair: futuresTradablePair}, err: errInvalidFuturesID},
		{name: "by a negative order ID", cancel: order.Cancel{OrderID: "-739106551624717312"}, err: errInvalidFuturesID},
		{name: "by order ID zero", cancel: order.Cancel{OrderID: "0"}, err: errInvalidFuturesID},
		{
			name: "by order ID one", cancel: order.Cancel{OrderID: "1"},
			route: &futuresRoute{method: http.MethodPost, path: "private/order/cancel", body: `[1]`, data: `[{"orderId":1,"errorCode":0,"errorMsg":"success"}]`},
		},
		{
			name: "by the largest order ID a uint64 holds", cancel: order.Cancel{OrderID: "18446744073709551615"},
			route: &futuresRoute{method: http.MethodPost, path: "private/order/cancel", body: `[18446744073709551615]`, data: `[{"orderId":18446744073709551615,"errorCode":0,"errorMsg":"success"}]`},
		},
		{name: "by an order ID with surrounding spaces", cancel: order.Cancel{OrderID: " 739106551624717312 "}, err: errInvalidFuturesID},
		{name: "by client order ID", cancel: order.Cancel{ClientOrderID: "gct-1", Pair: futuresTradablePair}, route: byClientOrderID("gct-1", "["+cancelled+"]", "")},
		{name: "by a client order ID in mixed case", cancel: order.Cancel{ClientOrderID: "Desk-A5", Pair: futuresTradablePair}, route: byClientOrderID("Desk-A5", "["+cancelled+"]", "")},
		{name: "by a client order ID of digits", cancel: order.Cancel{ClientOrderID: "731", Pair: futuresTradablePair}, route: byClientOrderID("731", "["+cancelled+"]", "")},
		{name: "by a client order ID of digits with leading zeros", cancel: order.Cancel{ClientOrderID: "00731", Pair: futuresTradablePair}, route: byClientOrderID("00731", "["+cancelled+"]", "")},
		{name: "by a client order ID with surrounding spaces", cancel: order.Cancel{ClientOrderID: " gct-1 ", Pair: futuresTradablePair}, route: byClientOrderID(" gct-1 ", "["+cancelled+"]", "")},
		{name: "by a client order ID of the longest the venue takes", cancel: order.Cancel{ClientOrderID: longest, Pair: futuresTradablePair}, route: byClientOrderID(longest, "["+cancelled+"]", "")},
		{name: "by client order ID on a pair outside the venue's format", cancel: order.Cancel{ClientOrderID: "gct-1", Pair: currency.NewBTCUSDT()}, route: byClientOrderID("gct-1", "["+cancelled+"]", "")},
		{
			name: "by client order ID on a lower case pair with another delimiter", cancel: order.Cancel{ClientOrderID: "gct-1", Pair: currency.NewPairWithDelimiter("btc", "usdt", currency.DashDelimiter)},
			route: byClientOrderID("gct-1", "["+cancelled+"]", ""),
		},
		{
			name: "by client order ID refused for the order", cancel: order.Cancel{ClientOrderID: "gct-1", Pair: futuresTradablePair}, route: byClientOrderID("gct-1", "["+notHeld+"]", ""),
			err: errFuturesRequestFailed, message: "client order gct-1: code 2040: order not exist",
		},
		{
			name: "by client order ID refused for an order which can no longer be cancelled", cancel: order.Cancel{ClientOrderID: "gct-1", Pair: futuresTradablePair},
			route: byClientOrderID("gct-1", "["+closed+"]", ""), err: errFuturesRequestFailed, message: "client order gct-1: code 2041: order state cannot be cancelled",
		},
		{
			name: "by client order ID refused for the order after a null outcome", cancel: order.Cancel{ClientOrderID: "gct-1", Pair: futuresTradablePair},
			route: byClientOrderID("gct-1", "[null,"+notHeld+"]", ""), err: errFuturesRequestFailed, message: "client order gct-1: code 2040: order not exist",
		},
		{
			name: "by client order ID with a refusal after a cancellation", cancel: order.Cancel{ClientOrderID: "gct-1", Pair: futuresTradablePair},
			route: byClientOrderID("gct-1", "["+another+","+closed+"]", ""), err: errFuturesRequestFailed, message: "client order gct-1: code 2041: order state cannot be cancelled",
		},
		{
			name: "by client order ID with a cancellation after a refusal", cancel: order.Cancel{ClientOrderID: "gct-1", Pair: futuresTradablePair},
			route: byClientOrderID("gct-1", "["+notHeld+","+another+"]", ""), err: errFuturesRequestFailed, message: "client order gct-1: code 2040: order not exist",
		},
		{
			name: "by client order ID with two cancellations and a null outcome", cancel: order.Cancel{ClientOrderID: "gct-1", Pair: futuresTradablePair},
			route: byClientOrderID("gct-1", "["+cancelled+",null,"+another+"]", ""),
		},
		{name: "by client order ID without an outcome", cancel: order.Cancel{ClientOrderID: "gct-1", Pair: futuresTradablePair}, route: byClientOrderID("gct-1", "[]", ""), err: errCancelOutcomeMissing, message: "client order gct-1"},
		{name: "by client order ID with a null outcome", cancel: order.Cancel{ClientOrderID: "gct-1", Pair: futuresTradablePair}, route: byClientOrderID("gct-1", "[null]", ""), err: errCancelOutcomeMissing},
		{
			name: "by client order ID refused by the venue", cancel: order.Cancel{ClientOrderID: "gct-1", Pair: futuresTradablePair}, route: byClientOrderID("gct-1", "", refusal),
			err: errFuturesRequestFailed, message: "code 602: Signature verification failed!",
		},
		{name: "by client order ID without a pair", cancel: order.Cancel{ClientOrderID: "gct-1"}, err: currency.ErrCurrencyPairEmpty},
		{name: "by neither ID", err: order.ErrOrderIDNotSet},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var routes []futuresRoute
			if tc.route != nil {
				routes = append(routes, *tc.route)
			}
			handler, requests := countRequests(futuresHandler(t, routes...))
			ex := testExchangeFor(t, handler, liveUnavailable)
			cancel := tc.cancel
			cancel.AssetType = asset.Futures
			err := ex.cancelFuturesOrder(t.Context(), &cancel)
			assert.ErrorIs(t, err, tc.err, "cancelFuturesOrder should return the cancellation's outcome")
			if tc.message != "" {
				assert.ErrorContains(t, err, tc.message, "the error should name the order or carry the venue's code and message, as the case expects")
			}
			assert.EqualValues(t, len(routes), requests.Load(), "the cancellation should be sent once, or not at all where it is refused before sending")
		})
	}
}

// testCancelAllRefused checks CancelAllOrders refuses the cancellations given, and ones naming an order, a side, an order
// type, a margin type or a time in force, before anything is sent
func testCancelAllRefused(t *testing.T, a asset.Item, pair currency.Pair, cancellations map[string]order.Cancel) {
	t.Helper()
	maps.Copy(cancellations, eachNamingAnOrder(pair))
	maps.Copy(cancellations, eachSideAndTypeAlone(pair))
	maps.Copy(cancellations, eachNarrowingMarginTypeOrTimeInForce(a, pair))
	for name := range cancellations {
		t.Run(name+" refused", func(t *testing.T) {
			t.Parallel()
			c := cancellations[name]
			c.AssetType = a
			_, err := newUnsentTestExchange(t).CancelAllOrders(t.Context(), &c)
			require.ErrorIs(t, err, common.ErrFunctionNotSupported, "CancelAllOrders must refuse to cancel only some orders")
			if c.OrderID != "" || c.ClientOrderID != "" {
				assert.ErrorIs(t, err, order.ErrCancelAllByOrderID, "an order's ID should be refused as one")
			} else {
				assert.NotErrorIs(t, err, order.ErrCancelAllByOrderID, "only an order's ID should be refused as one")
			}
		})
	}
}

func TestCancelAllOrders(t *testing.T) {
	t.Parallel()
	// MEXC's documented reply to a cancellation of a symbol's open orders, with its order IDs quoted as the venue sends
	// order IDs
	cancelledBySymbol := spotRoute{
		method: http.MethodDelete,
		path:   "openOrders",
		params: url.Values{"symbol": {"BTCUSDT"}},
		reply: `[{"symbol":"BTCUSDT","origClientOrderId":"E6APeyTJvkMvLMYMqu1KQ4","orderId":"11","orderListId":-1,"clientOrderId":"pXLV6Hz6mprAcVYpVMTGgx",` +
			`"price":"0.089853","origQty":"0.178622","executedQty":"0.000000","cummulativeQuoteQty":"0.000000","status":"CANCELED","type":"LIMIT","side":"BUY"},` +
			`{"symbol":"BTCUSDT","origClientOrderId":"A3EF2HCwxgZPFMrfwbgrhv","orderId":"13","orderListId":-1,"clientOrderId":"pXLV6Hz6mprAcVYpVMTGgx",` +
			`"price":"0.090430","origQty":"0.178622","executedQty":"0.000000","cummulativeQuoteQty":"0.000000","status":"CANCELED","type":"LIMIT","side":"BUY"}]`,
	}
	cancelledOrders := order.CancelAllResponse{Status: map[string]string{"11": "cancelled", "13": "cancelled"}}
	// MEXC's documented reply to an account-wide cancellation, which names no orders
	cancelledAccountWide := spotRoute{method: http.MethodDelete, path: "order/all", reply: `{"code":200,"msg":"success","timestamp":1778744778528}`}
	// Routes a cancel-all with no pair to the account-wide endpoint, and one with a pair to the symbol endpoint.
	t.Run("no pair cancels account-wide", func(t *testing.T) {
		t.Parallel()
		handler, requests := countRequests(spotHandler(t, cancelledAccountWide, cancelledBySymbol))
		ex := testExchangeFor(t, handler, liveUnavailable)
		resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot})
		require.NoError(t, err, "CancelAllOrders must not error without a pair")
		assert.Equal(t, order.CancelAllResponse{Status: map[string]string{}}, resp, "the account-wide cancel should name no orders")
		assert.EqualValues(t, 1, requests.Load(), "the account-wide cancel should be sent once")

		resp, err = ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot, Pair: spotTradablePair})
		require.NoError(t, err, "CancelAllOrders must not error with a pair")
		assert.Equal(t, cancelledOrders, resp, "the symbol cancel should report the orders it cancelled")
		assert.EqualValues(t, 2, requests.Load(), "the symbol cancel should be sent once")
	})

	// A symbol-wide cancel must not require an order id (StandardCancel is not used on the symbol-wide path).
	t.Run("no order ID is needed", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, spotHandler(t, cancelledBySymbol), liveUnavailable)
		resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot, Pair: spotTradablePair})
		require.NoError(t, err, "a symbol-wide cancel must proceed without an order ID")
		assert.Equal(t, cancelledOrders, resp, "the symbol cancel should report the orders it cancelled")
	})

	t.Run("a symbol with nothing open", func(t *testing.T) {
		t.Parallel()
		nothingOpen := cancelledBySymbol
		nothingOpen.reply = `[]`
		ex := testExchangeFor(t, spotHandler(t, nothingOpen), liveUnavailable)
		resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot, Pair: spotTradablePair})
		require.NoError(t, err, "a symbol-wide cancel answered with no orders must not error")
		assert.Equal(t, order.CancelAllResponse{Status: map[string]string{}}, resp, "a symbol-wide cancel answered with no orders should report none")
	})

	t.Run("a symbol cancel MEXC refuses", func(t *testing.T) {
		t.Parallel()
		refused := cancelledBySymbol
		refused.status = http.StatusBadRequest
		refused.reply = `{"code":-2011,"msg":"Unknown order sent"}`
		ex := testExchangeFor(t, spotHandler(t, refused), liveUnavailable)
		_, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot, Pair: spotTradablePair})
		assertWrapperUnknownOrder(t, err)
	})
	// A cancel without a pair covers the whole account
	testRefusalReturned(t, func(ctx context.Context, ex *Exchange, _ currency.Pair, a asset.Item) error {
		_, err := ex.CancelAllOrders(ctx, &order.Cancel{AssetType: a})
		return err
	})
	for a, p := range map[asset.Item]currency.Pair{asset.Spot: spotTradablePair, asset.Futures: futuresTradablePair} {
		t.Run("a "+a.String()+" pair that can't be formatted is refused", func(t *testing.T) {
			t.Parallel()
			ex := newUnsentTestExchange(t)
			ex.CurrencyPairs.Delete(a)
			_, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: a, Pair: p})
			assert.ErrorIs(t, err, currency.ErrAssetNotFound, "a cancel for one pair should not be sent without it")
		})
	}

	t.Run("futures live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Futures, Pair: futuresTradablePair})
		require.NoError(t, answeredOnMerits(err), "CancelAllOrders must be answered on its merits")
		if err != nil {
			return
		}
		assert.Equal(t, order.CancelAllResponse{Status: map[string]string{}}, resp, "the venue names no orders, so none should be reported")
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
		testCancelAllRefused(t, asset.Futures, futuresTradablePair, map[string]order.Cancel{
			"buy limit orders":         {Side: order.Buy, Type: order.Limit, Pair: futuresTradablePair},
			"limit orders of any side": {Side: order.AnySide, Type: order.Limit, Pair: futuresTradablePair},
			"buys of any type":         {Side: order.Buy, Type: order.AnyType, Pair: futuresTradablePair},
			"every contract's sells":   {Side: order.Sell},
			"every contract's limits":  {Type: order.Limit},
		})
	})
	t.Run("spot", func(t *testing.T) {
		t.Parallel()
		accountWide := order.CancelAllResponse{Status: map[string]string{}}
		for name, tc := range map[string]struct {
			cancel order.Cancel
			exp    order.CancelAllResponse
		}{
			"any side and type":      {cancel: order.Cancel{Side: order.AnySide, Type: order.AnyType, Pair: spotTradablePair}, exp: cancelledOrders},
			"any side":               {cancel: order.Cancel{Side: order.AnySide, Pair: spotTradablePair}, exp: cancelledOrders},
			"any type":               {cancel: order.Cancel{Type: order.AnyType, Pair: spotTradablePair}, exp: cancelledOrders},
			"any side, every symbol": {cancel: order.Cancel{Side: order.AnySide}, exp: accountWide},
			"any type, every symbol": {cancel: order.Cancel{Type: order.AnyType}, exp: accountWide},
			"formatted":              {cancel: order.Cancel{Pair: currency.NewPairWithDelimiter("BTC", "USDT", currency.DashDelimiter)}, exp: cancelledOrders},
			"cash orders":            {cancel: order.Cancel{MarginType: margin.NoMargin, Pair: spotTradablePair}, exp: cancelledOrders},
			"cash, every symbol":     {cancel: order.Cancel{MarginType: margin.NoMargin}, exp: accountWide},
			"cash, any side & type":  {cancel: order.Cancel{MarginType: margin.NoMargin, Side: order.AnySide, Type: order.AnyType, Pair: spotTradablePair}, exp: cancelledOrders},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				handler, requests := countRequests(spotHandler(t, cancelledBySymbol, cancelledAccountWide))
				ex := testExchangeFor(t, handler, liveUnavailable)
				tc.cancel.AssetType = asset.Spot
				resp, err := ex.CancelAllOrders(t.Context(), &tc.cancel)
				require.NoError(t, err, "CancelAllOrders must cancel the spot orders of every side and type")
				assert.Equal(t, tc.exp, resp, "the orders the venue names should be reported cancelled")
				assert.EqualValues(t, 1, requests.Load(), "the venue's cancel-all should be sent once")
			})
		}
		testCancelAllRefused(t, asset.Spot, spotTradablePair, map[string]order.Cancel{
			"sell market orders":        {Side: order.Sell, Type: order.Market, Pair: spotTradablePair},
			"limit orders of any side":  {Side: order.AnySide, Type: order.Limit, Pair: spotTradablePair},
			"buys of any type":          {Side: order.Buy, Type: order.AnyType, Pair: spotTradablePair},
			"every symbol's sells":      {Side: order.Sell},
			"every symbol's limits":     {Type: order.Limit},
			"every symbol's ask orders": {Side: order.Ask, Type: order.AnyType},
			"cash buy orders":           {MarginType: margin.NoMargin, Side: order.Buy, Pair: spotTradablePair},
			"cash limits, every symbol": {MarginType: margin.NoMargin, Type: order.Limit},
		})
	})
	_, err := e.CancelAllOrders(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrCancelOrderIsNil, "CancelAllOrders must refuse a nil cancellation")

	// The IDs are checked before the asset, so an order ID is refused whatever the asset
	_, err = e.CancelAllOrders(t.Context(), &order.Cancel{})
	require.ErrorIs(t, err, asset.ErrNotSupported, "CancelAllOrders must refuse a cancellation without an asset")

	_, err = e.CancelAllOrders(t.Context(), &order.Cancel{OrderID: "12345"})
	require.ErrorIs(t, err, order.ErrCancelAllByOrderID, "CancelAllOrders must refuse an order ID without an asset")

	_, err = e.CancelAllOrders(t.Context(), &order.Cancel{OrderID: "12345", AssetType: asset.Options, Pair: spotTradablePair})
	require.ErrorIs(t, err, order.ErrCancelAllByOrderID, "CancelAllOrders must refuse an order ID of an unsupported asset")

	_, err = e.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Options, Pair: spotTradablePair})
	require.ErrorIs(t, err, asset.ErrNotSupported, "CancelAllOrders must refuse an unsupported asset")

	// A spot request without a pair cancels account-wide; the "no pair cancels account-wide" case above
	// covers it against a local server rather than cancelling every order of a live account here.
	t.Run("spot live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		tradeLockLiveOrders(t)
		resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot, Pair: spotTradablePair})
		// MEXC documents no reply for a symbol with nothing open, so its refusal of an unknown order answers the cancel
		// too; neither is verified live
		if err != nil {
			assertWrapperUnknownOrder(t, err)
			return
		}
		for id, status := range resp.Status {
			assert.NotEmpty(t, id, "each order reported should carry its ID")
			assert.Equalf(t, "cancelled", status, "order %s should be reported cancelled", id)
		}
	})
}

func TestAccountStatusToString(t *testing.T) {
	t.Parallel()
	for status, expected := range map[uint8]string{
		1: "SMALL", 2: "TIME_DELAY", 3: "LARGE_DELAY", 4: "PENDING",
		5: "SUCCESS", 6: "AUDITING", 7: "REJECTED", 8: "REFUND", 9: "PRE_SUCCESS",
		10: "INVALID", 11: "RESTRICTED", 12: "COMPLETED", 0: "", 99: "",
	} {
		t.Run(strconv.FormatUint(uint64(status), 10), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, expected, accountStatusToString(status), "accountStatusToString should return correct value for %d", status)
		})
	}
}

func TestWithdrawalStatusToString(t *testing.T) {
	t.Parallel()
	for status, expected := range map[uint8]string{
		1: "APPLY", 2: "AUDITING", 3: "WAIT", 4: "PROCESSING", 5: "WAIT_PACKAGING",
		6: "WAIT_CONFIRM", 7: "SUCCESS", 8: "FAILED", 9: "CANCEL", 10: "MANUAL", 0: "", 99: "",
	} {
		t.Run(strconv.FormatUint(uint64(status), 10), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, expected, withdrawalStatusToString(status), "withdrawalStatusToString should return correct value for %d", status)
		})
	}
}

func TestGetCurrencyTradeURL(t *testing.T) {
	t.Parallel()
	_, err := e.GetCurrencyTradeURL(t.Context(), asset.Options, spotTradablePair)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "an unsupported asset should be reported as unsupported")

	for a, exp := range map[asset.Item]string{
		asset.Spot:    "https://www.mexc.com/exchange/BTC_USDT",
		asset.Futures: "https://www.mexc.com/futures/BTC_USDT",
	} {
		for _, pair := range []currency.Pair{futuresTradablePair, currency.NewBTCUSDT(), unformattedPair} {
			t.Run(a.String()+" "+pair.String(), func(t *testing.T) {
				t.Parallel()
				resp, err := e.GetCurrencyTradeURL(t.Context(), a, pair)
				require.NoError(t, err, "GetCurrencyTradeURL must not error")
				assert.Equal(t, exp, resp, "the trade URL should name the pair as BASE_QUOTE")
			})
		}
		t.Run("empty "+a.String()+" pair", func(t *testing.T) {
			t.Parallel()
			_, err := e.GetCurrencyTradeURL(t.Context(), a, currency.EMPTYPAIR)
			assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "an empty pair should be refused")
		})
	}
}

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
		handler, requests := countRequests(func(http.ResponseWriter, *http.Request) {})
		ex := newSignedTestExchange(t, handler)
		ex.SetCredentials(&accounts.Credentials{})
		fee, err := ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{
			FeeType:       exchange.CryptocurrencyTradeFee,
			Pair:          currency.NewPair(currency.NewCode("KAS"), currency.USDT),
			PurchasePrice: 50000,
			Amount:        0.5,
		})
		require.NoError(t, err, "GetFeeByType must not error without credentials")
		assert.InDelta(t, 12.5, fee, 1e-9, "Fee should be the offline taker estimate")
		assert.Zero(t, requests.Load(), "no request should be made without credentials")

		_, err = ex.GetFeeByType(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "GetFeeByType should error on a nil fee builder")
	})

	// The offline estimate is a fee amount like the account's, at a fixed rate of 5 bps on the trade's value for a taker
	// and none for a maker
	t.Run("offline estimate", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			isMaker bool
			exp     float64
		}{
			{name: "maker", isMaker: true},
			{name: "taker", exp: 12.5},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				fee, err := e.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.OfflineTradeFee, IsMaker: tc.isMaker, PurchasePrice: 50000, Amount: 0.5})
				require.NoErrorf(t, err, "the offline %s fee must not error", tc.name)
				assert.Equalf(t, tc.exp, fee, "the offline %s fee should be its rate on the trade's value", tc.name)
			})
		}
	})

	// MEXC's documented reply to a read of the account's commission rates for BTCUSDT
	commission := spotRoute{
		method: http.MethodGet,
		path:   "tradeFee",
		params: url.Values{"symbol": {"BTCUSDT"}},
		reply:  `{"data":{"makerCommission":0E-18,"takerCommission":0.000500000000000000,"rpiMakerCommission":null},"code":0,"msg":"success","timestamp":1781149594924}`,
	}
	// assertLiveFee checks a fee read from the live venue is the account's own taker rate on the order's value
	assertLiveFee := func(t *testing.T, ex *Exchange, fee float64) {
		t.Helper()
		rates, err := ex.GetSymbolTradingFee(t.Context(), spotTradablePair)
		require.NoError(t, err, "GetSymbolTradingFee must read the account's rates")
		assert.GreaterOrEqual(t, rates.Data.TakerCommission, 0.0, "the account's taker rate should not be negative")
		assert.InDelta(t, rates.Data.TakerCommission*50000*0.5, fee, 1e-9, "the fee should be the account's taker rate on the order's value")
	}

	// Returns the absolute fee (rate * price * quantity), not the bare rate. The documented taker rate is the offline
	// estimate's, so the request count shows the account's rate was read
	t.Run("returns the fee amount", func(t *testing.T) {
		t.Parallel()
		handler, requests := countRequests(spotHandler(t, commission))
		ex := testExchangeFor(t, handler, liveReadOnly)
		taker, err := ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{
			FeeType:       exchange.CryptocurrencyTradeFee,
			Pair:          spotTradablePair,
			PurchasePrice: 50000,
			Amount:        0.5,
		})
		require.NoError(t, err, "GetFeeByType must not error")
		if !mockTests {
			assertLiveFee(t, ex, taker)
			return
		}
		assert.Equal(t, 12.5, taker, "taker fee should be rate * price * quantity")
		assert.EqualValues(t, 1, requests.Load(), "the account's rates should be read from the venue")
	})

	// The documented rates are the offline estimate's, so the rows at other rates show which rate a fee was computed with
	t.Run("uses the account's rates", func(t *testing.T) {
		t.Parallel()
		otherRates := spotRoute{
			method: http.MethodGet,
			path:   "tradeFee",
			params: url.Values{"symbol": {"BTCUSDT"}},
			reply:  `{"data":{"makerCommission":0.0002,"takerCommission":0.0008,"rpiMakerCommission":0.0001},"code":0,"msg":"success","timestamp":1781149594924}`,
		}
		for _, tc := range []struct {
			name    string
			route   spotRoute
			isMaker bool
			price   float64
			// contextCredentials passes the credentials in the call's context, leaving the exchange without any
			contextCredentials bool
			exp                float64
		}{
			{name: "a maker trade at the documented rates", route: commission, isMaker: true, price: 67234.56},
			{name: "a maker trade at other rates", route: otherRates, isMaker: true, price: 67234.56, exp: 0.01660101967872},
			{name: "a taker trade at other rates", route: otherRates, price: 67234.56, exp: 0.06640407871488},
			{name: "a taker trade at a price finer than a cent", route: otherRates, price: 67234.5678, exp: 0.0664040864185344},
			{name: "a taker trade with the credentials in the call's context", route: otherRates, price: 67234.56, contextCredentials: true, exp: 0.06640407871488},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := testExchangeFor(t, spotHandler(t, tc.route), liveUnavailable)
				ctx := t.Context()
				if tc.contextCredentials {
					ex.SetCredentials(&accounts.Credentials{})
					ctx = accounts.DeployCredentialsToContext(ctx, &accounts.Credentials{Key: "test-key", Secret: "test-secret"})
				}
				fee, err := ex.GetFeeByType(ctx, &exchange.FeeBuilder{
					FeeType:       exchange.CryptocurrencyTradeFee,
					Pair:          spotTradablePair,
					IsMaker:       tc.isMaker,
					PurchasePrice: tc.price,
					Amount:        0.00123456,
				})
				require.NoErrorf(t, err, "GetFeeByType must not error for %s", tc.name)
				assert.InDeltaf(t, tc.exp, fee, 1e-9, "%s should be charged its rate read from the venue on its value", tc.name)
			})
		}
	})

	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		for name, isMaker := range map[string]bool{"a taker trade": false, "a maker trade": true} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				assertSpotRefusalReturned(t, func(ex *Exchange) error {
					_, err := ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: spotTradablePair, IsMaker: isMaker, PurchasePrice: 67234.56, Amount: 0.00123456})
					return err
				})
			})
		}
	})

	// Pins the symbol the authenticated fee request puts on the wire: MEXC rejects the delimited config-format
	// pair a caller gets from GetEnabledPairs.
	t.Run("pair is formatted", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, spotHandler(t, commission), liveReadOnly)
		dashed := currency.NewPairWithDelimiter(spotTradablePair.Base.String(), spotTradablePair.Quote.String(), currency.DashDelimiter)
		taker, err := ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{
			FeeType:       exchange.CryptocurrencyTradeFee,
			Pair:          dashed,
			PurchasePrice: 50000,
			Amount:        0.5,
		})
		require.NoError(t, err, "GetFeeByType must send the exchange-format symbol")
		if !mockTests {
			assertLiveFee(t, ex, taker)
			return
		}
		assert.Equal(t, 12.5, taker, "the fee should be read for the exchange-format symbol, not the config-format pair")
	})
}

// countCatalogueReads returns a handler counting the reads of futures contract details it passes to handler, and the
// count. A read naming a symbol counts too, as only a contract the whole catalogue leaves out needs one
func countCatalogueReads(t *testing.T, handler http.HandlerFunc) (http.HandlerFunc, *atomic.Int32) {
	t.Helper()
	reads := new(atomic.Int32)
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/contract/detail/country" {
			reads.Add(1)
		}
		handler(w, r)
	}, reads
}

// cancelDuringCatalogueRead returns a context, and a handler that cancels it when a read of futures contract details with
// query arrives. The handler holds that read until its client gives up, and passes every other request to handler
func cancelDuringCatalogueRead(t *testing.T, query string, handler http.HandlerFunc) (context.Context, http.HandlerFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	return ctx, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/contract/detail/country" || r.URL.RawQuery != query {
			handler(w, r)
			return
		}
		cancel()
		holdUntilClientGivesUp(t, w, r)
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
			assert.Equalf(t, ex.Name, orders[i].Exchange, "order %s should carry the exchange's name", orders[i].OrderID)
			assert.Truef(t, btc.Equal(orders[i].Pair), "order %s should be of %s, not %s", orders[i].OrderID, btc, orders[i].Pair)
			assert.Equalf(t, asset.Spot, orders[i].AssetType, "order %s should be a spot order", orders[i].OrderID)
			assert.Equalf(t, order.Buy, orders[i].Side, "order %s should be a buy", orders[i].OrderID)
			assert.Equalf(t, order.Limit, orders[i].Type, "order %s should be a limit order", orders[i].OrderID)
		}
		return
	}
	exp := order.FilteredOrders{{
		Price: 1, Amount: 1, CostAsset: currency.USDT, RemainingAmount: 1, Exchange: ex.Name, OrderID: "buy-limit", Type: order.Limit, Side: order.Buy,
		Status: order.New, AssetType: asset.Spot, Date: time.UnixMilli(1704067200000), LastUpdated: time.UnixMilli(1704067200000), Pair: btc,
		TimeInForce: order.GoodTillCancel,
	}}
	assert.Equal(t, exp, orders, "only the buy limit order should match the request")
}

// testOrderListingSides checks an order listing returns the buys for every name of the long side SubmitOrder takes, and the
// sells for every name of the short side
func testOrderListingSides(t *testing.T, list func(*Exchange, *order.MultiOrderRequest) (order.FilteredOrders, error)) {
	t.Helper()
	for a, listed := range map[asset.Item]string{
		asset.Spot: `[{"symbol":"BTCUSDT","orderId":"buy","price":"1","origQty":"1","executedQty":"0","type":"LIMIT","side":"BUY","status":"NEW","time":1704067200000},` +
			`{"symbol":"BTCUSDT","orderId":"sell","price":"2","origQty":"1","executedQty":"0","type":"LIMIT","side":"SELL","status":"NEW","time":1704067200000}]`,
		asset.Futures: `{"success":true,"code":0,"data":[{"orderId":"buy","symbol":"BTC_USDT","price":80000,"vol":10,"side":1,"category":1,"orderType":1,"state":2,"createTime":1764563170653},` +
			`{"orderId":"sell","symbol":"BTC_USDT","price":90000,"vol":10,"side":3,"category":1,"orderType":1,"state":2,"createTime":1764563170653}]}`,
	} {
		for side, exp := range map[order.Side]string{
			order.Buy: "buy", order.Bid: "buy", order.Long: "buy", order.Sell: "sell", order.Ask: "sell", order.Short: "sell",
		} {
			t.Run(a.String()+" "+side.String(), func(t *testing.T) {
				t.Parallel()
				ex := testExchangeFor(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(listed)) }, liveUnavailable)
				pair := spotTradablePair
				if a == asset.Futures {
					pair = futuresTradablePair
				}
				orders, err := list(ex, &order.MultiOrderRequest{AssetType: a, Pairs: currency.Pairs{pair}, Side: side, Type: order.AnyType})
				require.NoError(t, err, "the listing must not error")
				require.Len(t, orders, 1, "the listing must return the side's order alone")
				assert.Equal(t, exp, orders[0].OrderID, "the listing should return the order of the side asked for")
			})
		}
	}
}

// testOrderListingErrors checks an order listing returns why a read was refused or an order can't be read, and no orders
// with it. The venue lists nothing after its first answer, so that a listing reading on past the error ends
func testOrderListingErrors(t *testing.T, list func(*Exchange, *order.MultiOrderRequest) (order.FilteredOrders, error)) {
	t.Helper()
	spotOrder := func(id, side string) string {
		return `{"symbol":"BTCUSDT","orderId":"` + id + `","price":"1","origQty":"1","executedQty":"0","type":"LIMIT","side":"` + side + `","status":"NEW","time":1704067200000}`
	}
	for _, tc := range []struct {
		name        string
		assetType   asset.Item
		status      int
		reply, then string
		err         error
		text        string
	}{
		{
			name: "a refused spot read", assetType: asset.Spot, status: http.StatusBadRequest,
			reply: `{"code":700002,"msg":"Signature for this request is not valid"}`, then: `[]`, err: request.ErrBadStatus, text: "700002",
		},
		{
			name: "a spot order whose side can't be read", assetType: asset.Spot, status: http.StatusOK,
			reply: `[` + spotOrder("1", "BUY") + `,` + spotOrder("2", "HOLD") + `]`, then: `[]`, err: order.ErrSideIsInvalid, text: "HOLD",
		},
		{
			name: "a spot order listed first whose side can't be read", assetType: asset.Spot, status: http.StatusOK,
			reply: `[` + spotOrder("1", "HOLD") + `,` + spotOrder("2", "BUY") + `]`, then: `[]`, err: order.ErrSideIsInvalid, text: "HOLD",
		},
		{
			name: "a refused futures read", assetType: asset.Futures, status: http.StatusOK,
			reply: `{"success":false,"code":602,"message":"Signature verification failed!"}`, then: `{"success":true,"code":0,"data":[]}`, err: errFuturesRequestFailed, text: "602",
		},
		{
			name: "a futures order whose contract can't be read", assetType: asset.Futures, status: http.StatusOK,
			reply: `{"success":true,"code":0,"data":[{"orderId":"1","symbol":"BTC_USDT","price":80000,"vol":10,"side":1,"category":1,"orderType":1,"state":2,"createTime":1764563170653},` +
				`{"orderId":"2","symbol":"UNLISTED","price":80000,"vol":10,"side":1,"category":1,"orderType":1,"state":2,"createTime":1764563170653}]}`,
			then: `{"success":true,"code":0,"data":[]}`, text: "[UNLISTED] _ delimiter not found",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var reads atomic.Int32
			ex := newPrivateTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
				if reads.Add(1) > 1 {
					_, _ = w.Write([]byte(tc.then))
					return
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.reply))
			})
			pair := spotTradablePair
			if tc.assetType == asset.Futures {
				pair = futuresTradablePair
			}
			orders, err := list(ex, &order.MultiOrderRequest{AssetType: tc.assetType, Pairs: currency.Pairs{pair}, Side: order.AnySide, Type: order.AnyType})
			assert.ErrorContains(t, err, tc.text, "the error should say what was refused or can't be read")
			if tc.err != nil {
				assert.ErrorIs(t, err, tc.err, "the listing should return the error expected")
			}
			assert.Empty(t, orders, "no orders should be returned with an error")
			assert.EqualValues(t, 1, reads.Load(), "nothing should be read after the error")
		})
	}
}

// filledMarketOrderSDK77 is a captured Query Order response for a filled KASUSDT market buy: the price
// field (0.183503) is the last trade price, not the average, while cummulativeQuoteQty over executedQty
// (5.72522853 / 32.69) is the real average fill of 0.175137.
const filledMarketOrderSDK77 = `{"symbol":"KASUSDT","orderId":"C02__728298455591530497024","clientOrderId":"sbo000077","price":"0.183503","origQty":"32.69","executedQty":"32.69","cummulativeQuoteQty":"5.72522853","status":"FILLED","type":"MARKET","side":"BUY","time":1736409765000,"updateTime":1736409765000}`

// wrapperFilledMarketOrderDetail returns the order filledMarketOrderSDK77 describes, as the shared REST mapping reports it
func wrapperFilledMarketOrderDetail(exchangeName string) order.Detail {
	quote, executed := 5.72522853, 32.69
	return order.Detail{
		Price:                0.183503,
		Amount:               executed,
		AverageExecutedPrice: quote / executed,
		QuoteAmount:          quote,
		Cost:                 quote,
		CostAsset:            currency.USDT,
		ExecutedAmount:       executed,
		Exchange:             exchangeName,
		OrderID:              "C02__728298455591530497024",
		ClientOrderID:        "sbo000077",
		Type:                 order.Market,
		Side:                 order.Buy,
		Status:               order.Filled,
		AssetType:            asset.Spot,
		Date:                 time.UnixMilli(1736409765000),
		LastUpdated:          time.UnixMilli(1736409765000),
		Pair:                 currency.NewPair(currency.NewCode("KAS"), currency.USDT),
	}
}

// filledSpotOrderBody is a filled KASUSDT limit order (Query Order response) shared by the
// GetOrderInfo fee-enrichment subtests below.
const filledSpotOrderBody = `{"symbol":"KASUSDT","orderId":"1","price":"0.035","origQty":"200","executedQty":"200","cummulativeQuoteQty":"7","type":"LIMIT","side":"SELL","status":"FILLED","time":1736409765000,"updateTime":1736409770000}`

// refuseRunawayWindows answers an aggregated trades window it has answered before, or one past the most windows these
// tests need, with an error. A correct pager asks them for neither, and one that isn't working back through the window
// would otherwise be answered until go test's timeout
func refuseRunawayWindows(next http.HandlerFunc) http.HandlerFunc {
	// The busiest of these tests reads under 30
	const maxWindows = 100
	var mu sync.Mutex
	seen := make(common.Seen[string])
	return func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/aggTrades") {
			window := r.URL.Query().Get("startTime") + "-" + r.URL.Query().Get("endTime")
			mu.Lock()
			refused := seen.CheckAndRecord(window) || len(seen) > maxWindows
			mu.Unlock()
			if refused {
				http.Error(w, `{"code":-1,"msg":"window `+window+` requested again or past the windows this test needs"}`, http.StatusBadRequest)
				return
			}
		}
		next(w, r)
	}
}
