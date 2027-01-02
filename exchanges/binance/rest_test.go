package binance

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"go/ast"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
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
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/types"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

// Please supply your own keys here for due diligence testing
const (
	// canManipulateRealOrders lets the live tests change the account. The live cases cancelling a COIN-M algo order or
	// an Algo Trading futures or spot algo order Binance does not know name algo ID 1, assumed unused, expecting Binance
	// to refuse it, and could cancel an active algo order of the account's with that ID
	canManipulateRealOrders     = false
	canManipulateAPICredentials = false
	useTestNet                  = false
)

// apiCredentials holds the credentials used for due diligence testing; please supply your own
var apiCredentials = &accounts.Credentials{
	Key:    "",
	Secret: "",
}

// limitParallelTests lowers -parallel to the CPUs that -cpu gives the tests. It defaults to the machine's CPUs whatever
// -cpu is, and tests that wait on the real clock outlast their time limits with many of them to a CPU
func limitParallelTests() error {
	flag.Parse()
	limit, err := strconv.Atoi(flag.Lookup("test.parallel").Value.String())
	if err != nil {
		return err
	}
	for cpus := range strings.SplitSeq(flag.Lookup("test.cpu").Value.String(), ",") {
		if n, err := strconv.Atoi(strings.TrimSpace(cpus)); err == nil && n > 0 { // go test itself refuses an invalid value
			limit = min(limit, n)
		}
	}
	return flag.Set("test.parallel", strconv.Itoa(limit))
}

// testnetWebsocketAPIURL is the WebSocket API of Binance's spot testnet
const testnetWebsocketAPIURL = "wss://ws-api.testnet.binance.vision/ws-api/v3"

// setTestnetURLs points the exchange's futures, options and spot supplementary REST URLs at Binance's testnets
func setTestnetURLs(ex *Exchange) error {
	for k, v := range map[exchange.URL]string{
		exchange.RestUSDTMargined:      "https://testnet.binancefuture.com",
		exchange.RestCoinMargined:      "https://testnet.binancefuture.com",
		exchange.RestOptions:           "https://testnet.binancefuture.com",
		exchange.RestSpotSupplementary: "https://testnet.binance.vision",
	} {
		if err := ex.API.Endpoints.SetRunningURL(k.String(), v); err != nil {
			return err
		}
	}
	return nil
}

var (
	e *Exchange

	// enabled and active tradable pairs used to test endpoints.
	spotTradablePair, marginTradablePair, usdtmTradablePair, coinmTradablePair, optionsTradablePair currency.Pair

	assetToTradablePairMap map[asset.Item]currency.Pair
)

func setFeeBuilder() *exchange.FeeBuilder {
	return &exchange.FeeBuilder{
		Amount:        1,
		FeeType:       exchange.CryptocurrencyTradeFee,
		Pair:          currency.NewPair(currency.BTC, currency.LTC),
		PurchasePrice: 1,
	}
}

// getTime returns the fixed window the mock fixtures record, or the last six days when testing live
func getTime(expanded ...bool) (startTime, endTime time.Time) {
	if mockTests {
		if len(expanded) > 0 && expanded[0] {
			return time.UnixMilli(1744103851944).UTC(), time.UnixMilli(1744190254944).UTC()
		}
		return time.UnixMilli(1744103854944).UTC(), time.UnixMilli(1744190254944).UTC()
	}
	endTime = time.Now().UTC()
	return endTime.Add(-6 * 24 * time.Hour), endTime
}

// subtestName names a case after a string input, which may be empty
func subtestName(s string) string {
	if s == "" {
		return "empty"
	}
	return s
}

func TestGetExchangeInfo(t *testing.T) {
	t.Parallel()
	_, err := e.GetExchangeInfo(t.Context(), &ExchangeInfoRequest{Symbols: currency.Pairs{currency.NewBTCUSDT()}, SymbolStatus: "TRADING"})
	require.ErrorIs(t, err, errInvalidParameterCombination, "GetExchangeInfo must reject symbolStatus with symbols")
	_, err = e.GetExchangeInfo(t.Context(), &ExchangeInfoRequest{Symbols: currency.Pairs{currency.NewBTCUSDT()}, Permissions: []Permission{PermissionSpot}})
	require.ErrorIs(t, err, errInvalidParameterCombination, "GetExchangeInfo must reject permissions with symbols")
	_, err = e.GetExchangeInfo(t.Context(), &ExchangeInfoRequest{Symbols: currency.Pairs{currency.EMPTYPAIR}})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetExchangeInfo must reject an empty pair")

	// Serial: the filtered request comes before the symbol request below, whose checks then also show it leaves nothing
	// behind
	t.Run("filters by permissions and symbol status", func(t *testing.T) {
		result, err := e.GetExchangeInfo(t.Context(), &ExchangeInfoRequest{
			Permissions:        []Permission{PermissionSpot, PermissionMargin},
			ShowPermissionSets: new(false),
			SymbolStatus:       "HALT",
		})
		require.NoError(t, err, "GetExchangeInfo must not error")
		assert.NotEmpty(t, result.RateLimits, "GetExchangeInfo should return the rate limits")
	})

	t.Run("sends one permission as it is and several as a JSON list", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			permissions []Permission
			exp         string
		}{
			{"one", []Permission{PermissionSpot}, "SPOT"},
			{"several", []Permission{PermissionMargin, PermissionTradingGroup025}, `["MARGIN","TRD_GRP_025"]`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, "/api/v3/exchangeInfo", r.URL.Path, "GetExchangeInfo should request the exchange information path")
					assert.Equal(t, url.Values{"permissions": {tc.exp}}, r.URL.Query(), "GetExchangeInfo should send one permission as it is and several as a JSON list")
					_, err := w.Write([]byte(`{}`))
					assert.NoError(t, err, "Write should not error")
				})
				_, err := ex.GetExchangeInfo(t.Context(), &ExchangeInfoRequest{Permissions: tc.permissions})
				require.NoError(t, err, "GetExchangeInfo must not error")
			})
		}
	})
	for flag, exp := range map[string]SymbolInfo{
		"marketQuoteNotionalLimitAllowed": {MarketQuoteNotionalLimitAllowed: true},
		"limitQuoteNotionalLimitAllowed":  {LimitQuoteNotionalLimitAllowed: true},
	} {
		t.Run("decodes "+flag+" on its own", func(t *testing.T) {
			t.Parallel()
			var got SymbolInfo
			require.NoError(t, json.Unmarshal([]byte(`{"`+flag+`":true}`), &got), "Unmarshal must not error")
			assert.Equal(t, exp, got, "a flag should set its own field alone")
		})
	}

	ensureTradablePairs(t)
	result, err := e.GetExchangeInfo(t.Context(), &ExchangeInfoRequest{Symbols: currency.Pairs{spotTradablePair}})
	require.NoError(t, err, "GetExchangeInfo must not error")
	if mockTests && !e.HTTPRecording {
		exp := &ExchangeInfoResponse{
			Timezone:   "UTC",
			ServerTime: types.Time(time.UnixMilli(1791283064798)),
			RateLimits: []RateLimitItemResponse{
				{
					RateLimitType:  "REQUEST_WEIGHT",
					Interval:       "MINUTE",
					IntervalNumber: 1,
					Limit:          6000,
					Count:          20,
				},
				{
					RateLimitType:  "ORDERS",
					Interval:       "SECOND",
					IntervalNumber: 10,
					Limit:          100,
				},
				{
					RateLimitType:  "ORDERS",
					Interval:       "DAY",
					IntervalNumber: 1,
					Limit:          200000,
				},
				{
					RateLimitType:  "RAW_REQUESTS",
					Interval:       "MINUTE",
					IntervalNumber: 5,
					Limit:          300000,
				},
			},
			ExchangeFilters: []ExchangeFilter{
				{
					FilterType:      "EXCHANGE_MAX_NUM_ORDERS",
					MaxNumberOrders: 1000,
				},
				{
					FilterType:          "EXCHANGE_MAX_NUM_ALGO_ORDERS",
					MaxNumberAlgoOrders: 200,
				},
				{
					FilterType:             "EXCHANGE_MAX_NUM_ICEBERG_ORDERS",
					MaxNumberIcebergOrders: 10,
				},
				{
					FilterType:          "EXCHANGE_MAX_NUM_ORDER_LISTS",
					MaxNumberOrderLists: 20,
				},
			},
			Symbols: []SymbolInfo{
				{
					Symbol:                   "BTCUSDT",
					Status:                   "TRADING",
					BaseAsset:                currency.BTC,
					BaseAssetPrecision:       8,
					QuoteAsset:               currency.USDT,
					QuotePrecision:           8,
					QuoteAssetPrecision:      8,
					BaseCommissionPrecision:  8,
					QuoteCommissionPrecision: 8,
					OrderTypes: []OrderType{
						"LIMIT",
						"LIMIT_MAKER",
						"MARKET",
						"STOP_LOSS",
						"STOP_LOSS_LIMIT",
						"TAKE_PROFIT",
						"TAKE_PROFIT_LIMIT",
					},
					IcebergAllowed:                  true,
					OneCancelsTheOtherAllowed:       true,
					OneTriggersTheOtherAllowed:      true,
					OPOAllowed:                      true,
					QuoteOrderQuantityMarketAllowed: true,
					AllowTrailingStop:               true,
					CancelReplaceAllowed:            true,
					AmendAllowed:                    true,
					PegInstructionsAllowed:          true,
					MarketQuoteNotionalLimitAllowed: true,
					LimitQuoteNotionalLimitAllowed:  true,
					IsSpotTradingAllowed:            true,
					IsMarginTradingAllowed:          true,
					Filters: []SymbolFilter{
						{
							FilterType: "PRICE_FILTER",
							MinPrice:   0.01,
							MaxPrice:   1000000,
							TickSize:   0.01,
						},
						{
							FilterType:  "LOT_SIZE",
							MinQuantity: 0.00001,
							MaxQuantity: 9000,
							StepSize:    0.00001,
						},
						{
							FilterType: "ICEBERG_PARTS",
							Limit:      100,
						},
						{
							FilterType:  "MARKET_LOT_SIZE",
							MaxQuantity: 124.7752182,
						},
						{
							FilterType:            "TRAILING_DELTA",
							MinTrailingAboveDelta: 10,
							MaxTrailingAboveDelta: 2000,
							MinTrailingBelowDelta: 10,
							MaxTrailingBelowDelta: 2000,
						},
						{
							FilterType:          "PERCENT_PRICE_BY_SIDE",
							AveragePriceMinutes: 5,
							BidMultiplierUp:     1.2,
							BidMultiplierDown:   0.5,
							AskMultiplierUp:     2,
							AskMultiplierDown:   0.8,
						},
						{
							FilterType:          "NOTIONAL",
							AveragePriceMinutes: 5,
							MinNotional:         5,
							ApplyMinToMarket:    true,
							MaxNotional:         9000000,
							ApplyMaxToMarket:    true,
						},
						{
							FilterType:      "MAX_NUM_ORDERS",
							MaxNumberOrders: 200,
						},
						{
							FilterType:          "MAX_NUM_ORDER_LISTS",
							MaxNumberOrderLists: 20,
						},
						{
							FilterType:          "MAX_NUM_ALGO_ORDERS",
							MaxNumberAlgoOrders: 5,
						},
						{
							FilterType:           "MAX_NUM_ORDER_AMENDS",
							MaxNumberOrderAmends: 10,
						},
						{
							FilterType:          "PERCENT_PRICE",
							MultiplierUp:        5,
							MultiplierDown:      0.2,
							AveragePriceMinutes: 5,
						},
						{
							FilterType:          "MIN_NOTIONAL",
							AveragePriceMinutes: 5,
							MinNotional:         5,
							ApplyToMarket:       true,
						},
						{
							FilterType:             "MAX_NUM_ICEBERG_ORDERS",
							MaxNumberIcebergOrders: 5,
						},
						{
							FilterType:  "MAX_POSITION",
							MaxPosition: 2302,
						},
						{
							FilterType: "T_PLUS_SELL",
							EndTime:    types.Time(time.UnixMilli(1741672924895)),
						},
					},
					Permissions: []Permission{
						"SPOT",
						"MARGIN",
					},
					PermissionSets: [][]Permission{
						{
							"SPOT",
							"MARGIN",
							"TRD_GRP_004",
							"TRD_GRP_005",
						},
					},
					DefaultSelfTradePreventionMode: "EXPIRE_MAKER",
					AllowedSelfTradePreventionModes: []SelfTradePreventionMode{
						"EXPIRE_TAKER",
						"EXPIRE_MAKER",
						"EXPIRE_BOTH",
						"DECREMENT",
						"TRANSFER",
					},
				},
			},
			SORs: []SORInfo{
				{
					BaseAsset: currency.BTC,
					Symbols: []string{
						"BTCUSDT",
						"BTCUSDC",
					},
				},
			},
		}
		assert.Equal(t, exp, result, "GetExchangeInfo should decode every field")
		return
	}
	require.Len(t, result.Symbols, 1, "GetExchangeInfo must return the requested symbol")
	assert.NotEmpty(t, result.Symbols[0].Filters, "GetExchangeInfo should return the symbol's filters")
	assert.WithinRange(t, result.ServerTime.Time(), time.Now().Add(-24*time.Hour), time.Now().Add(24*time.Hour), "ServerTime should be within a day of now")
}

func TestGetExchangeServerTime(t *testing.T) {
	t.Parallel()
	result, err := e.GetExchangeServerTime(t.Context())
	require.NoError(t, err, "GetExchangeServerTime must not error")
	if mockTests && !e.HTTPRecording {
		exp := &ServerTimeResponse{
			ServerTime: types.Time(time.UnixMilli(1775571261666)),
		}
		assert.Equal(t, exp, result, "GetExchangeServerTime should decode every field")
		return
	}
	assert.WithinRange(t, result.ServerTime.Time(), time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "ServerTime should be within an hour of now")
}

func TestGetAggregatedTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetAggregatedTrades(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetAggregatedTrades must reject a nil request")
	_, err = e.GetAggregatedTrades(t.Context(), &AggregatedTradeRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetAggregatedTrades must reject an empty pair")
	startTime, err := time.Parse(time.RFC3339, "2020-01-02T15:04:05Z")
	require.NoError(t, err, "time.Parse must not error")
	_, err = e.GetAggregatedTrades(t.Context(), &AggregatedTradeRequest{Symbol: currency.NewBTCUSDT(), StartTime: startTime, EndTime: startTime.Add(75 * time.Minute), FromID: 2})
	require.ErrorIs(t, err, errInvalidParameterCombination, "GetAggregatedTrades must reject fromId with a time window")
	_, err = e.GetAggregatedTrades(t.Context(), &AggregatedTradeRequest{Symbol: currency.NewBTCUSDT(), StartTime: startTime, EndTime: startTime.Add(-time.Minute)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetAggregatedTrades must reject a start after the end")
	// The request after the cases calls the same method, so they run in order before it
	for _, limit := range []uint64{1001, 5000} {
		t.Run(strconv.FormatUint(limit, 10), func(t *testing.T) {
			_, err = e.GetAggregatedTrades(t.Context(), &AggregatedTradeRequest{Symbol: currency.NewBTCUSDT(), Limit: limit})
			require.ErrorIsf(t, err, errAggregatedTradesStartRequired, "GetAggregatedTrades must reject a limit of %d without fromId or startTime", limit)
		})
	}

	testRequestFields(t, exactRequest{"GET sapi.test/api/v3/aggTrades?fromId=1234&limit=5&symbol=BTCUSDT", "[]"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetAggregatedTrades(ctx, &AggregatedTradeRequest{Symbol: currency.NewBTCUSDT(), FromID: 1234, Limit: 5})
	})
	testRequestFields(t, exactRequest{"GET sapi.test/api/v3/aggTrades?endTime=1791284811500&limit=5&startTime=1791284810000&symbol=BTCUSDT", "[]"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetAggregatedTrades(ctx, &AggregatedTradeRequest{Symbol: currency.NewBTCUSDT(), StartTime: time.UnixMilli(1791284810000), EndTime: time.UnixMilli(1791284811500), Limit: 5})
	})
	ensureTradablePairs(t)
	result, err := e.GetAggregatedTrades(t.Context(), &AggregatedTradeRequest{Symbol: spotTradablePair, Limit: 5})
	require.NoError(t, err, "GetAggregatedTrades must not error")
	if mockTests && !e.HTTPRecording {
		exp := []AggregatedTradeResponse{
			{
				AggregateTradeID: 4081863688,
				Price:            86168.13,
				Quantity:         0.06453,
				FirstTradeID:     6739441151,
				LastTradeID:      6739441151,
				Timestamp:        types.Time(time.UnixMilli(1791284810512)),
				IsBuyerMaker:     true,
				IsBestMatch:      true,
			},
			{
				AggregateTradeID: 4081863689,
				Price:            86168.14,
				Quantity:         0.0032,
				FirstTradeID:     6739441152,
				LastTradeID:      6739441152,
				Timestamp:        types.Time(time.UnixMilli(1791284810933)),
				IsBestMatch:      true,
			},
			{
				AggregateTradeID: 4081863690,
				Price:            86168.13,
				Quantity:         0.00116,
				FirstTradeID:     6739441153,
				LastTradeID:      6739441153,
				Timestamp:        types.Time(time.UnixMilli(1791284810941)),
				IsBuyerMaker:     true,
				IsBestMatch:      true,
			},
			{
				AggregateTradeID: 4081863691,
				Price:            86168.13,
				Quantity:         0.00167,
				FirstTradeID:     6739441154,
				LastTradeID:      6739441154,
				Timestamp:        types.Time(time.UnixMilli(1791284811009)),
				IsBuyerMaker:     true,
				IsBestMatch:      true,
			},
			{
				AggregateTradeID: 4081863692,
				Price:            86168.13,
				Quantity:         0.0099,
				FirstTradeID:     6739441155,
				LastTradeID:      6739441155,
				Timestamp:        types.Time(time.UnixMilli(1791284811765)),
				IsBuyerMaker:     true,
				IsBestMatch:      true,
			},
		}
		assert.Equal(t, exp, result, "GetAggregatedTrades should decode every field")
		return
	}
	assert.Len(t, result, 5, "GetAggregatedTrades should return the limit of trades")
}

// TestBatchAggregateTrades covers collecting more trades than one request returns, where each page after the first
// starts at, and so repeats, the last trade collected
func TestBatchAggregateTrades(t *testing.T) {
	t.Parallel()
	if !mockTests {
		ensureTradablePairs(t)
		result, err := e.GetAggregatedTrades(t.Context(), &AggregatedTradeRequest{Symbol: spotTradablePair, StartTime: time.Now().Add(-2 * time.Hour), Limit: 1500})
		require.NoError(t, err, "GetAggregatedTrades must not error")
		require.Len(t, result, 1500, "GetAggregatedTrades must collect the limit over two pages")
		for i := 1; i < len(result); i++ {
			require.Equalf(t, result[i-1].AggregateTradeID+1, result[i].AggregateTradeID, "GetAggregatedTrades must not repeat or skip trade %d", i)
		}
		return
	}
	trades := []AggregatedTradeResponse{
		{
			AggregateTradeID: 4081863688,
			Price:            86168.13,
			Quantity:         0.06453,
			FirstTradeID:     6739441151,
			LastTradeID:      6739441151,
			Timestamp:        types.Time(time.UnixMilli(1791284810512)),
			IsBuyerMaker:     true,
			IsBestMatch:      true,
		},
		{
			AggregateTradeID: 4081863689,
			Price:            86168.14,
			Quantity:         0.0032,
			FirstTradeID:     6739441152,
			LastTradeID:      6739441152,
			Timestamp:        types.Time(time.UnixMilli(1791284810933)),
			IsBestMatch:      true,
		},
		{
			AggregateTradeID: 4081863690,
			Price:            86168.13,
			Quantity:         0.00116,
			FirstTradeID:     6739441153,
			LastTradeID:      6739441153,
			Timestamp:        types.Time(time.UnixMilli(1791284810941)),
			IsBuyerMaker:     true,
			IsBestMatch:      true,
		},
		{
			AggregateTradeID: 4081863691,
			Price:            86168.13,
			Quantity:         0.00167,
			FirstTradeID:     6739441154,
			LastTradeID:      6739441154,
			Timestamp:        types.Time(time.UnixMilli(1791284811009)),
			IsBuyerMaker:     true,
			IsBestMatch:      true,
		},
		{
			AggregateTradeID: 4081863692,
			Price:            86168.13,
			Quantity:         0.0099,
			FirstTradeID:     6739441155,
			LastTradeID:      6739441155,
			Timestamp:        types.Time(time.UnixMilli(1791284811765)),
			IsBuyerMaker:     true,
			IsBestMatch:      true,
		},
	}
	for _, tc := range []struct {
		name    string
		endTime time.Time
		exp     []AggregatedTradeResponse
	}{
		{name: "until a page has no new trades", exp: trades},
		{name: "until a trade after the end time", endTime: time.UnixMilli(1791284811500), exp: trades[:4]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetAggregatedTrades(mockContext(t), &AggregatedTradeRequest{Symbol: currency.NewBTCUSDT(), StartTime: time.UnixMilli(1791284810000), EndTime: tc.endTime, Limit: 1001})
			require.NoError(t, err, "GetAggregatedTrades must not error")
			if !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetAggregatedTrades should collect the trades of every page")
			}
		})
	}
}

func TestGetAveragePrice(t *testing.T) {
	t.Parallel()
	_, err := e.GetAveragePrice(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetAveragePrice must reject an empty pair")

	ensureTradablePairs(t)
	result, err := e.GetAveragePrice(t.Context(), spotTradablePair)
	require.NoError(t, err, "GetAveragePrice must not error")
	if mockTests && !e.HTTPRecording {
		exp := &AveragePriceResponse{
			IntervalInMinutes: 5,
			Price:             74098.46947828,
			CloseTime:         types.Time(time.UnixMilli(1773689051946)),
		}
		assert.Equal(t, exp, result, "GetAveragePrice should decode every field")
		return
	}
	assert.Positive(t, result.Price.Float64(), "GetAveragePrice should return a price")
}

func TestGetOrderBook(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderBook(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetOrderBook must reject a nil request")
	_, err = e.GetOrderBook(t.Context(), &OrderBookRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetOrderBook must reject an empty pair")

	ensureTradablePairs(t)
	result, err := e.GetOrderBook(t.Context(), &OrderBookRequest{Symbol: spotTradablePair, Limit: 5, SymbolStatus: "TRADING"})
	require.NoError(t, err, "GetOrderBook must not error")
	if mockTests && !e.HTTPRecording {
		exp := &OrderBookResponse{
			LastUpdateID: 101096656554,
			Bids: orderbook.LevelsArrayPriceAmount{
				{
					Amount: 6.67567,
					Price:  86168.13,
				},
				{
					Amount: 0.00042,
					Price:  86168.12,
				},
				{
					Amount: 0.00014,
					Price:  86168.11,
				},
				{
					Amount: 0.05006,
					Price:  86168.1,
				},
				{
					Amount: 0.00014,
					Price:  86168.06,
				},
			},
			Asks: orderbook.LevelsArrayPriceAmount{
				{
					Amount: 4.38681,
					Price:  86168.14,
				},
				{
					Amount: 0.00048,
					Price:  86168.15,
				},
				{
					Amount: 0.00012,
					Price:  86168.45,
				},
				{
					Amount: 0.00007,
					Price:  86168.46,
				},
				{
					Amount: 0.00006,
					Price:  86169.13,
				},
			},
		}
		assert.Equal(t, exp, result, "GetOrderBook should decode every field")
		return
	}
	assert.Len(t, result.Bids, 5, "GetOrderBook should return the limit of bids")
	assert.Len(t, result.Asks, 5, "GetOrderBook should return the limit of asks")
}

func TestGetMostRecentTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetMostRecentTrades(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetMostRecentTrades must reject a nil request")
	_, err = e.GetMostRecentTrades(t.Context(), &RecentTradeRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetMostRecentTrades must reject an empty pair")

	ensureTradablePairs(t)
	result, err := e.GetMostRecentTrades(t.Context(), &RecentTradeRequest{Symbol: spotTradablePair, Limit: 15})
	require.NoError(t, err, "GetMostRecentTrades must not error")
	if mockTests && !e.HTTPRecording {
		exp := []RecentTradeResponse{
			{
				ID:            6739441146,
				Price:         86168.14,
				Quantity:      0.00349,
				QuoteQuantity: 300.7268086,
				Time:          types.Time(time.UnixMilli(1791284808990)),
				IsBestMatch:   true,
			},
			{
				ID:            6739441147,
				Price:         86168.13,
				Quantity:      0.00297,
				QuoteQuantity: 255.9193461,
				Time:          types.Time(time.UnixMilli(1791284809188)),
				IsBuyerMaker:  true,
				IsBestMatch:   true,
			},
			{
				ID:            6739441148,
				Price:         86168.14,
				Quantity:      0.00167,
				QuoteQuantity: 143.9007938,
				Time:          types.Time(time.UnixMilli(1791284809388)),
				IsBestMatch:   true,
			},
			{
				ID:            6739441149,
				Price:         86168.13,
				Quantity:      0.00151,
				QuoteQuantity: 130.1138763,
				Time:          types.Time(time.UnixMilli(1791284810259)),
				IsBuyerMaker:  true,
				IsBestMatch:   true,
			},
			{
				ID:            6739441150,
				Price:         86168.13,
				Quantity:      0.00349,
				QuoteQuantity: 300.7267737,
				Time:          types.Time(time.UnixMilli(1791284810342)),
				IsBuyerMaker:  true,
				IsBestMatch:   true,
			},
			{
				ID:            6739441151,
				Price:         86168.13,
				Quantity:      0.06453,
				QuoteQuantity: 5560.4294289,
				Time:          types.Time(time.UnixMilli(1791284810512)),
				IsBuyerMaker:  true,
				IsBestMatch:   true,
			},
			{
				ID:            6739441152,
				Price:         86168.14,
				Quantity:      0.0032,
				QuoteQuantity: 275.738048,
				Time:          types.Time(time.UnixMilli(1791284810933)),
				IsBestMatch:   true,
			},
			{
				ID:            6739441153,
				Price:         86168.13,
				Quantity:      0.00116,
				QuoteQuantity: 99.9550308,
				Time:          types.Time(time.UnixMilli(1791284810941)),
				IsBuyerMaker:  true,
				IsBestMatch:   true,
			},
			{
				ID:            6739441154,
				Price:         86168.13,
				Quantity:      0.00167,
				QuoteQuantity: 143.9007771,
				Time:          types.Time(time.UnixMilli(1791284811009)),
				IsBuyerMaker:  true,
				IsBestMatch:   true,
			},
			{
				ID:            6739441155,
				Price:         86168.13,
				Quantity:      0.0099,
				QuoteQuantity: 853.064487,
				Time:          types.Time(time.UnixMilli(1791284811765)),
				IsBuyerMaker:  true,
				IsBestMatch:   true,
			},
			{
				ID:            6739441156,
				Price:         86168.14,
				Quantity:      0.00274,
				QuoteQuantity: 236.1007036,
				Time:          types.Time(time.UnixMilli(1791284812050)),
				IsBestMatch:   true,
			},
			{
				ID:            6739441157,
				Price:         86168.14,
				Quantity:      0.0003,
				QuoteQuantity: 25.850442,
				Time:          types.Time(time.UnixMilli(1791284812234)),
				IsBestMatch:   true,
			},
			{
				ID:            6739441158,
				Price:         86168.14,
				Quantity:      0.00117,
				QuoteQuantity: 100.8167238,
				Time:          types.Time(time.UnixMilli(1791284812464)),
				IsBestMatch:   true,
			},
			{
				ID:            6739441159,
				Price:         86168.14,
				Quantity:      0.06453,
				QuoteQuantity: 5560.4300742,
				Time:          types.Time(time.UnixMilli(1791284812659)),
				IsBestMatch:   true,
			},
			{
				ID:            6739441160,
				Price:         86168.14,
				Quantity:      0.00167,
				QuoteQuantity: 143.9007938,
				Time:          types.Time(time.UnixMilli(1791284812770)),
				IsBestMatch:   true,
			},
		}
		assert.Equal(t, exp, result, "GetMostRecentTrades should decode every field")
		return
	}
	assert.Len(t, result, 15, "GetMostRecentTrades should return the limit of trades")
}

func TestGetHistoricalTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetHistoricalTrades(t.Context(), currency.EMPTYPAIR, 5, 0)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetHistoricalTrades must reject an empty pair")

	testRequestFields(t, exactRequest{"GET sapi.test/api/v3/historicalTrades?fromId=1234&limit=5&symbol=BTCUSDT", "[]"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetHistoricalTrades(ctx, currency.NewBTCUSDT(), 5, 1234)
	})
	ensureTradablePairs(t)
	result, err := e.GetHistoricalTrades(t.Context(), spotTradablePair, 5, 0)
	require.NoError(t, err, "GetHistoricalTrades must not error")
	if mockTests {
		if !e.HTTPRecording {
			exp := []RecentTradeResponse{
				{
					ID:            6739441160,
					Price:         86168.14,
					Quantity:      0.00167,
					QuoteQuantity: 143.9007938,
					Time:          types.Time(time.UnixMilli(1791284812770)),
					IsBestMatch:   true,
				},
				{
					ID:            6739441161,
					Price:         86168.13,
					Quantity:      0.00117,
					QuoteQuantity: 100.8167121,
					Time:          types.Time(time.UnixMilli(1791284813360)),
					IsBuyerMaker:  true,
					IsBestMatch:   true,
				},
				{
					ID:            6739441162,
					Price:         86168.14,
					Quantity:      0.00151,
					QuoteQuantity: 130.1138914,
					Time:          types.Time(time.UnixMilli(1791284813540)),
					IsBestMatch:   true,
				},
				{
					ID:            6739441163,
					Price:         86168.14,
					Quantity:      0.00007,
					QuoteQuantity: 6.0317698,
					Time:          types.Time(time.UnixMilli(1791284813661)),
					IsBestMatch:   true,
				},
				{
					ID:            6739441164,
					Price:         86168.13,
					Quantity:      0.02331,
					QuoteQuantity: 2008.5791103,
					Time:          types.Time(time.UnixMilli(1791284813734)),
					IsBuyerMaker:  true,
					IsBestMatch:   true,
				},
			}
			assert.Equal(t, exp, result, "GetHistoricalTrades should decode every field")
		}
		return
	}
	require.Len(t, result, 5, "GetHistoricalTrades must return the limit of trades")

	older, err := e.GetHistoricalTrades(t.Context(), spotTradablePair, 5, result[0].ID-5)
	require.NoError(t, err, "GetHistoricalTrades must not error")
	require.NotEmpty(t, older, "GetHistoricalTrades must return trades from fromID")
	assert.Equal(t, result[0].ID-5, older[0].ID, "GetHistoricalTrades should start at fromID")
}

func TestGetSpotKline(t *testing.T) {
	t.Parallel()
	_, err := e.GetSpotKline(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetSpotKline must reject a nil request")
	_, err = e.GetSpotKline(t.Context(), &KlinesRequest{Interval: kline.FiveMin})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetSpotKline must reject an empty pair")
	_, err = e.GetSpotKline(t.Context(), &KlinesRequest{Symbol: currency.NewBTCUSDT()})
	require.ErrorIs(t, err, kline.ErrInvalidInterval, "GetSpotKline must reject an empty interval")
	startTime, endTime := getTime()
	_, err = e.GetSpotKline(t.Context(), &KlinesRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.FiveMin, Limit: 24, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetSpotKline must reject a start after the end")

	ensureTradablePairs(t)
	result, err := e.GetSpotKline(t.Context(), &KlinesRequest{Symbol: spotTradablePair, Interval: kline.FiveMin, Limit: 24, StartTime: startTime, EndTime: endTime})
	require.NoError(t, err, "GetSpotKline must not error")
	if mockTests && !e.HTTPRecording {
		exp := []CandleStickResponse{
			{
				OpenTime:                 types.Time(time.Unix(1744104000, 0)),
				OpenPrice:                79005.01,
				HighPrice:                79098.99,
				LowPrice:                 78992.01,
				ClosePrice:               79059.91,
				Volume:                   105.16611,
				CloseTime:                types.Time(time.UnixMilli(1744104299999)),
				QuoteAssetVolume:         8313439.0205757,
				NumberOfTrades:           13417,
				TakerBuyBaseAssetVolume:  29.27482,
				TakerBuyQuoteAssetVolume: 2314177.4476047,
			},
			{
				OpenTime:                 types.Time(time.Unix(1744104300, 0)),
				OpenPrice:                79059.9,
				HighPrice:                79059.9,
				LowPrice:                 78880.76,
				ClosePrice:               78880.76,
				Volume:                   98.53652,
				CloseTime:                types.Time(time.UnixMilli(1744104599999)),
				QuoteAssetVolume:         7779192.2943793,
				NumberOfTrades:           14277,
				TakerBuyBaseAssetVolume:  18.56935,
				TakerBuyQuoteAssetVolume: 1465573.9860208,
			},
			{
				OpenTime:                 types.Time(time.Unix(1744104600, 0)),
				OpenPrice:                78880.76,
				HighPrice:                78928,
				LowPrice:                 78869.56,
				ClosePrice:               78892.48,
				Volume:                   82.53537,
				CloseTime:                types.Time(time.UnixMilli(1744104899999)),
				QuoteAssetVolume:         6511708.0264591,
				NumberOfTrades:           9182,
				TakerBuyBaseAssetVolume:  31.3041,
				TakerBuyQuoteAssetVolume: 2469717.8651206,
			},
			{
				OpenTime:                 types.Time(time.Unix(1744104900, 0)),
				OpenPrice:                78892.47,
				HighPrice:                79074,
				LowPrice:                 78860.49,
				ClosePrice:               79019.99,
				Volume:                   86.40483,
				CloseTime:                types.Time(time.UnixMilli(1744105199999)),
				QuoteAssetVolume:         6822587.0856071,
				NumberOfTrades:           14754,
				TakerBuyBaseAssetVolume:  45.90395,
				TakerBuyQuoteAssetVolume: 3624698.2552309,
			},
			{
				OpenTime:                 types.Time(time.Unix(1744105200, 0)),
				OpenPrice:                79020,
				HighPrice:                79154,
				LowPrice:                 79004,
				ClosePrice:               79121.95,
				Volume:                   45.35898,
				CloseTime:                types.Time(time.UnixMilli(1744105499999)),
				QuoteAssetVolume:         3587835.473838,
				NumberOfTrades:           11410,
				TakerBuyBaseAssetVolume:  24.73357,
				TakerBuyQuoteAssetVolume: 1956355.5907622,
			},
		}
		assert.Equal(t, exp, result, "GetSpotKline should decode every field")
		return
	}
	assert.Len(t, result, 24, "GetSpotKline should return the limit of klines")
}

func TestGetTickerData(t *testing.T) {
	t.Parallel()
	_, err := e.GetTickerData(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetTickerData must reject a nil request")
	_, err = e.GetTickerData(t.Context(), &RollingWindowTickerRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairsEmpty, "GetTickerData must reject no pairs")
	_, err = e.GetTickerData(t.Context(), &RollingWindowTickerRequest{Symbols: currency.Pairs{currency.EMPTYPAIR}})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetTickerData must reject an empty pair")
	_, err = e.GetTickerData(t.Context(), &RollingWindowTickerRequest{Symbols: currency.Pairs{currency.NewBTCUSDT()}, WindowSize: 30 * time.Second})
	require.ErrorIs(t, err, errInvalidWindowSize, "GetTickerData must reject a window size that is not whole minutes")
	// The request after the cases calls the same method, so they run in order before it
	for _, windowSize := range []time.Duration{-time.Minute, time.Minute + time.Second, time.Minute + 400*time.Millisecond} {
		t.Run(windowSize.String(), func(t *testing.T) {
			_, err = e.GetTickerData(t.Context(), &RollingWindowTickerRequest{Symbols: currency.Pairs{currency.NewBTCUSDT()}, WindowSize: windowSize})
			require.ErrorIsf(t, err, errInvalidWindowSize, "GetTickerData must reject window size %s, which is not a positive whole number of minutes", windowSize)
		})
	}
	// These too run in order before the request after them
	for _, windowSize := range []time.Duration{90 * time.Minute, 25 * time.Hour, 8 * 24 * time.Hour} {
		t.Run(windowSize.String(), func(t *testing.T) {
			_, err = e.GetTickerData(t.Context(), &RollingWindowTickerRequest{Symbols: currency.Pairs{currency.NewBTCUSDT()}, WindowSize: windowSize})
			require.ErrorIsf(t, err, errInvalidWindowSize, "GetTickerData must reject window size %s, which Binance rejects with -1102", windowSize)
		})
	}

	testRequestFields(t, exactRequest{"GET sapi.test/api/v3/ticker?symbol=BTCUSDT&symbolStatus=TRADING", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetTickerData(ctx, &RollingWindowTickerRequest{Symbols: currency.Pairs{currency.NewBTCUSDT()}, SymbolStatus: SymbolStatusTrading})
	})
	t.Run("sends the window size as Binance writes it", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *RollingWindowTickerRequest
			exp  url.Values
		}{
			{"no window", &RollingWindowTickerRequest{Symbols: currency.Pairs{currency.NewBTCUSDT()}}, url.Values{"symbol": {"BTCUSDT"}}},
			{"1m", &RollingWindowTickerRequest{Symbols: currency.Pairs{currency.NewBTCUSDT()}, WindowSize: time.Minute}, url.Values{"symbol": {"BTCUSDT"}, "windowSize": {"1m"}}},
			{"59m", &RollingWindowTickerRequest{Symbols: currency.Pairs{currency.NewBTCUSDT()}, WindowSize: 59 * time.Minute}, url.Values{"symbol": {"BTCUSDT"}, "windowSize": {"59m"}}},
			{"1h", &RollingWindowTickerRequest{Symbols: currency.Pairs{currency.NewBTCUSDT()}, WindowSize: time.Hour}, url.Values{"symbol": {"BTCUSDT"}, "windowSize": {"1h"}}},
			{"23h", &RollingWindowTickerRequest{Symbols: currency.Pairs{currency.NewBTCUSDT()}, WindowSize: 23 * time.Hour}, url.Values{"symbol": {"BTCUSDT"}, "windowSize": {"23h"}}},
			{"1d", &RollingWindowTickerRequest{Symbols: currency.Pairs{currency.NewBTCUSDT()}, WindowSize: 24 * time.Hour}, url.Values{"symbol": {"BTCUSDT"}, "windowSize": {"1d"}}},
			{"7d", &RollingWindowTickerRequest{Symbols: currency.Pairs{currency.NewBTCUSDT()}, WindowSize: 7 * 24 * time.Hour}, url.Values{"symbol": {"BTCUSDT"}, "windowSize": {"7d"}}},
			{"1d for two symbols", &RollingWindowTickerRequest{Symbols: currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)}, WindowSize: 24 * time.Hour}, url.Values{"symbols": {`["BTCUSDT","ETHUSDT"]`}, "windowSize": {"1d"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, "/api/v3/ticker", r.URL.Path, "GetTickerData should request the rolling window ticker path")
					assert.Equal(t, tc.exp, r.URL.Query(), "GetTickerData should send the window size as Binance writes it")
					_, err := w.Write([]byte(`[]`))
					assert.NoError(t, err, "Write should not error")
				})
				_, err := ex.GetTickerData(t.Context(), tc.req)
				assert.NoError(t, err, "GetTickerData should not error")
			})
		}
	})

	ensureTradablePairs(t)
	result, err := e.GetTickerData(t.Context(), &RollingWindowTickerRequest{Symbols: currency.Pairs{spotTradablePair}, WindowSize: 20 * time.Minute, Type: "FULL"})
	require.NoError(t, err, "GetTickerData must not error")
	if mockTests && !e.HTTPRecording {
		exp := []TickerStatisticsResponse{
			{
				Symbol:               "BTCUSDT",
				PriceChange:          180.73,
				PriceChangePercent:   0.244,
				WeightedAveragePrice: 74160.10308976,
				OpenPrice:            73919.2,
				HighPrice:            74418.6,
				LowPrice:             73781.54,
				LastPrice:            74099.93,
				Volume:               481.53543,
				QuoteVolume:          35710717.130173,
				OpenTime:             types.Time(time.Unix(1773687840, 0)),
				CloseTime:            types.Time(time.UnixMilli(1773689091957)),
				FirstID:              6113862543,
				LastID:               6113989633,
				Count:                127091,
			},
		}
		assert.Equal(t, exp, result, "GetTickerData should decode every field")
		return
	}
	require.Len(t, result, 1, "GetTickerData must return the requested symbol")
	assert.Equal(t, 20*time.Minute, result[0].CloseTime.Time().Sub(result[0].OpenTime.Time()).Truncate(time.Minute), "GetTickerData should return statistics over the window size")
}

func TestGetPriceChangeStats(t *testing.T) {
	t.Parallel()
	_, err := e.GetPriceChangeStats(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetPriceChangeStats must reject a nil request")
	_, err = e.GetPriceChangeStats(t.Context(), &PriceChangeStatsRequest{Symbols: currency.Pairs{currency.EMPTYPAIR}})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetPriceChangeStats must reject an empty pair")

	ensureTradablePairs(t)
	result, err := e.GetPriceChangeStats(t.Context(), &PriceChangeStatsRequest{Symbols: currency.Pairs{spotTradablePair}})
	require.NoError(t, err, "GetPriceChangeStats must not error")
	if mockTests && !e.HTTPRecording {
		exp := []PriceChangeStatsResponse{
			{
				Symbol:               "BTCUSDT",
				PriceChange:          -1641.24,
				PriceChangePercent:   -2.364,
				WeightedAveragePrice: 69011.84878802,
				PreviousClosePrice:   69415.23,
				LastPrice:            67773.99,
				LastQuantity:         0.00904,
				BidPrice:             67773.99,
				BidQuantity:          3.21885,
				AskPrice:             67774,
				AskQuantity:          3.28593,
				OpenPrice:            69415.23,
				HighPrice:            70351.46,
				LowPrice:             67763.64,
				Volume:               16084.48849,
				QuoteVolume:          1110020287.5044677,
				OpenTime:             types.Time(time.UnixMilli(1775485163002)),
				CloseTime:            types.Time(time.UnixMilli(1775571563002)),
				FirstID:              6189028482,
				LastID:               6193332825,
				Count:                4304344,
			},
		}
		assert.Equal(t, exp, result, "GetPriceChangeStats should decode every field")
	} else {
		require.Len(t, result, 1, "GetPriceChangeStats must return the requested symbol")
		assert.Positive(t, result[0].LastPrice.Float64(), "GetPriceChangeStats should return the last price")
	}

	result, err = e.GetPriceChangeStats(t.Context(), &PriceChangeStatsRequest{Symbols: currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)}, Type: "MINI", SymbolStatus: "TRADING"})
	require.NoError(t, err, "GetPriceChangeStats must not error")
	if mockTests && !e.HTTPRecording {
		exp := []PriceChangeStatsResponse{
			{
				Symbol:      "BTCUSDT",
				LastPrice:   86168.14,
				OpenPrice:   85998,
				HighPrice:   86725.12,
				LowPrice:    84972.01,
				Volume:      13647.67701,
				QuoteVolume: 1170268285.6561973,
				OpenTime:    types.Time(time.UnixMilli(1791198454002)),
				CloseTime:   types.Time(time.UnixMilli(1791284854002)),
				FirstID:     6736714475,
				LastID:      6739441316,
				Count:       2726842,
			},
			{
				Symbol:      "ETHUSDT",
				LastPrice:   2713.26,
				OpenPrice:   2713.62,
				HighPrice:   2730.28,
				LowPrice:    2679.63,
				Volume:      239165.2595,
				QuoteVolume: 646850757.573201,
				OpenTime:    types.Time(time.UnixMilli(1791198453983)),
				CloseTime:   types.Time(time.UnixMilli(1791284853983)),
				FirstID:     4408736202,
				LastID:      4410794683,
				Count:       2058482,
			},
		}
		assert.Equal(t, exp, result, "GetPriceChangeStats should decode every field")
		return
	}
	require.Len(t, result, 2, "GetPriceChangeStats must return both symbols")
	assert.Zero(t, result[0].BidPrice, "GetPriceChangeStats should leave out the bid price in the MINI type")
}

func TestGetBestPrice(t *testing.T) {
	t.Parallel()
	_, err := e.GetBestPrice(t.Context(), currency.Pairs{currency.EMPTYPAIR}, "")
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetBestPrice must reject an empty pair")

	testRequestFields(t, exactRequest{"GET sapi.test/api/v3/ticker/bookTicker?symbol=BTCUSDT&symbolStatus=TRADING", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetBestPrice(ctx, currency.Pairs{currency.NewBTCUSDT()}, SymbolStatusTrading)
	})
	ensureTradablePairs(t)
	result, err := e.GetBestPrice(t.Context(), currency.Pairs{spotTradablePair}, "")
	require.NoError(t, err, "GetBestPrice must not error")
	if mockTests && !e.HTTPRecording {
		exp := []BookTickerResponse{
			{
				Symbol:      "BTCUSDT",
				BidPrice:    67773.99,
				BidQuantity: 3.21877,
				AskPrice:    67774,
				AskQuantity: 3.28593,
			},
		}
		assert.Equal(t, exp, result, "GetBestPrice should decode every field")
	} else {
		require.Len(t, result, 1, "GetBestPrice must return the requested symbol")
		assert.Positive(t, result[0].BidPrice.Float64(), "GetBestPrice should return the bid price")
	}

	result, err = e.GetBestPrice(t.Context(), currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)}, "")
	require.NoError(t, err, "GetBestPrice must not error")
	if mockTests && !e.HTTPRecording {
		exp := []BookTickerResponse{
			{
				Symbol:      "BTCUSDT",
				BidPrice:    86168.13,
				BidQuantity: 5.32827,
				AskPrice:    86168.14,
				AskQuantity: 5.40498,
			},
			{
				Symbol:      "ETHUSDT",
				BidPrice:    2713.25,
				BidQuantity: 133.0409,
				AskPrice:    2713.26,
				AskQuantity: 14.9436,
			},
		}
		assert.Equal(t, exp, result, "GetBestPrice should decode every field")
		return
	}
	assert.Len(t, result, 2, "GetBestPrice should return both symbols")
}

func TestGetLatestSpotPrice(t *testing.T) {
	t.Parallel()
	_, err := e.GetLatestSpotPrice(t.Context(), currency.Pairs{currency.EMPTYPAIR}, "")
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetLatestSpotPrice must reject an empty pair")

	testRequestFields(t, exactRequest{"GET sapi.test/api/v3/ticker/price?symbol=BTCUSDT&symbolStatus=TRADING", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetLatestSpotPrice(ctx, currency.Pairs{currency.NewBTCUSDT()}, SymbolStatusTrading)
	})
	ensureTradablePairs(t)
	result, err := e.GetLatestSpotPrice(t.Context(), currency.Pairs{spotTradablePair}, "")
	require.NoError(t, err, "GetLatestSpotPrice must not error")
	if mockTests && !e.HTTPRecording {
		exp := []SymbolPriceResponse{
			{
				Symbol: "BTCUSDT",
				Price:  67773.99,
			},
		}
		assert.Equal(t, exp, result, "GetLatestSpotPrice should decode every field")
	} else {
		require.Len(t, result, 1, "GetLatestSpotPrice must return the requested symbol")
		assert.Positive(t, result[0].Price.Float64(), "GetLatestSpotPrice should return the price")
	}

	result, err = e.GetLatestSpotPrice(t.Context(), currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)}, "")
	require.NoError(t, err, "GetLatestSpotPrice must not error")
	if mockTests && !e.HTTPRecording {
		exp := []SymbolPriceResponse{
			{
				Symbol: "BTCUSDT",
				Price:  86168.13,
			},
			{
				Symbol: "ETHUSDT",
				Price:  2713.26,
			},
		}
		assert.Equal(t, exp, result, "GetLatestSpotPrice should decode every field")
		return
	}
	assert.Len(t, result, 2, "GetLatestSpotPrice should return both symbols")
}

func TestGetTradingDayTicker(t *testing.T) {
	t.Parallel()
	_, err := e.GetTradingDayTicker(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetTradingDayTicker must reject a nil request")
	_, err = e.GetTradingDayTicker(t.Context(), &TradingDayTickerRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairsEmpty, "GetTradingDayTicker must reject no pairs")
	_, err = e.GetTradingDayTicker(t.Context(), &TradingDayTickerRequest{Symbols: currency.Pairs{currency.EMPTYPAIR}})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetTradingDayTicker must reject an empty pair")

	ensureTradablePairs(t)
	result, err := e.GetTradingDayTicker(t.Context(), &TradingDayTickerRequest{Symbols: currency.Pairs{spotTradablePair}})
	require.NoError(t, err, "GetTradingDayTicker must not error")
	if mockTests && !e.HTTPRecording {
		exp := []TickerStatisticsResponse{
			{
				Symbol:               "BTCUSDT",
				PriceChange:          -1079.67,
				PriceChangePercent:   -1.568,
				WeightedAveragePrice: 68571.2931115,
				OpenPrice:            68853.66,
				HighPrice:            69247.9,
				LowPrice:             67763.64,
				LastPrice:            67773.99,
				Volume:               8780.18902,
				QuoteVolume:          602068914.864819,
				OpenTime:             types.Time(time.Unix(1775520000, 0)),
				CloseTime:            types.Time(time.UnixMilli(1775606399999)),
				FirstID:              6191107400,
				LastID:               6193332824,
				Count:                2225425,
			},
		}
		assert.Equal(t, exp, result, "GetTradingDayTicker should decode every field")
	} else {
		require.Len(t, result, 1, "GetTradingDayTicker must return the requested symbol")
		assert.Positive(t, result[0].LastPrice.Float64(), "GetTradingDayTicker should return the last price")
	}

	result, err = e.GetTradingDayTicker(t.Context(), &TradingDayTickerRequest{
		Symbols:      currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)},
		TimeZone:     "8",
		Type:         "MINI",
		SymbolStatus: "TRADING",
	})
	require.NoError(t, err, "GetTradingDayTicker must not error")
	if mockTests && !e.HTTPRecording {
		exp := []TickerStatisticsResponse{
			{
				Symbol:      "BTCUSDT",
				OpenPrice:   85269.79,
				HighPrice:   86265.09,
				LowPrice:    84972.01,
				LastPrice:   86168.14,
				Volume:      8793.2133,
				QuoteVolume: 753326334.876306,
				OpenTime:    types.Time(time.Unix(1791216000, 0)),
				CloseTime:   types.Time(time.UnixMilli(1791302399999)),
				FirstID:     6737691985,
				LastID:      6739441312,
				Count:       1749328,
			},
			{
				Symbol:      "ETHUSDT",
				OpenPrice:   2697.23,
				HighPrice:   2723.56,
				LowPrice:    2679.63,
				LastPrice:   2713.26,
				Volume:      199158.4844,
				QuoteVolume: 538363687.412439,
				OpenTime:    types.Time(time.Unix(1791216000, 0)),
				CloseTime:   types.Time(time.UnixMilli(1791302399999)),
				FirstID:     4409421081,
				LastID:      4410794682,
				Count:       1373602,
			},
		}
		assert.Equal(t, exp, result, "GetTradingDayTicker should decode every field")
		return
	}
	require.Len(t, result, 2, "GetTradingDayTicker must return both symbols")
	assert.Zero(t, result[0].PriceChange, "GetTradingDayTicker should leave out the price change in the MINI type")
}

func TestGetUIKline(t *testing.T) {
	t.Parallel()
	_, err := e.GetUIKline(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetUIKline must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.GetUIKline(t.Context(), &KlinesRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.FiveMin, Limit: 3, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetUIKline must reject a start after the end")

	ensureTradablePairs(t)
	result, err := e.GetUIKline(t.Context(), &KlinesRequest{Symbol: spotTradablePair, Interval: kline.FiveMin, Limit: 3, StartTime: startTime, EndTime: endTime, TimeZone: "8"})
	require.NoError(t, err, "GetUIKline must not error")
	if mockTests && !e.HTTPRecording {
		exp := []CandleStickResponse{
			{
				OpenTime:                 types.Time(time.Unix(1744104000, 0)),
				OpenPrice:                79005.01,
				HighPrice:                79098.99,
				LowPrice:                 78992.01,
				ClosePrice:               79059.91,
				Volume:                   105.16611,
				CloseTime:                types.Time(time.UnixMilli(1744104299999)),
				QuoteAssetVolume:         8313439.0205757,
				NumberOfTrades:           13417,
				TakerBuyBaseAssetVolume:  29.27482,
				TakerBuyQuoteAssetVolume: 2314177.4476047,
			},
			{
				OpenTime:                 types.Time(time.Unix(1744104300, 0)),
				OpenPrice:                79059.9,
				HighPrice:                79059.9,
				LowPrice:                 78880.76,
				ClosePrice:               78880.76,
				Volume:                   98.53652,
				CloseTime:                types.Time(time.UnixMilli(1744104599999)),
				QuoteAssetVolume:         7779192.2943793,
				NumberOfTrades:           14277,
				TakerBuyBaseAssetVolume:  18.56935,
				TakerBuyQuoteAssetVolume: 1465573.9860208,
			},
			{
				OpenTime:                 types.Time(time.Unix(1744104600, 0)),
				OpenPrice:                78880.76,
				HighPrice:                78928,
				LowPrice:                 78869.56,
				ClosePrice:               78892.48,
				Volume:                   82.53537,
				CloseTime:                types.Time(time.UnixMilli(1744104899999)),
				QuoteAssetVolume:         6511708.0264591,
				NumberOfTrades:           9182,
				TakerBuyBaseAssetVolume:  31.3041,
				TakerBuyQuoteAssetVolume: 2469717.8651206,
			},
		}
		assert.Equal(t, exp, result, "GetUIKline should decode every field")
		return
	}
	assert.Len(t, result, 3, "GetUIKline should return the limit of klines")
}

func TestGetKlines(t *testing.T) {
	t.Parallel()
	_, err := e.getKlines(t.Context(), nil, "/api/v3/klines")
	require.ErrorIs(t, err, common.ErrNilPointer, "getKlines must reject a nil request")
	_, err = e.getKlines(t.Context(), &KlinesRequest{Interval: kline.OneMin}, "/api/v3/klines")
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "getKlines must reject an empty symbol")
	_, err = e.getKlines(t.Context(), &KlinesRequest{Symbol: currency.NewBTCUSDT()}, "/api/v3/klines")
	require.ErrorIs(t, err, kline.ErrInvalidInterval, "getKlines must reject an empty interval")
	startTime, endTime := getTime()
	_, err = e.getKlines(t.Context(), &KlinesRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.OneMin, StartTime: endTime, EndTime: startTime}, "/api/v3/klines")
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "getKlines must reject a start time after the end time")
	_, err = new(Exchange).getKlines(t.Context(), &KlinesRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.OneMin}, "/api/v3/klines")
	require.ErrorIs(t, err, currency.ErrPairManagerNotInitialised, "getKlines must return the error formatting the symbol")

	start, end := time.UnixMilli(1700000000000), time.UnixMilli(1700003600000)
	for _, tc := range []struct {
		name string
		req  *KlinesRequest
		exp  url.Values
	}{
		{"every parameter", &KlinesRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.ThousandMilliseconds, StartTime: start, EndTime: end, TimeZone: "8", Limit: 24}, url.Values{"symbol": {"BTCUSDT"}, "interval": {"1s"}, "startTime": {"1700000000000"}, "endTime": {"1700003600000"}, "timeZone": {"8"}, "limit": {"24"}}},
		{"symbol and interval only", &KlinesRequest{Symbol: currency.NewBTCUSDT(), Interval: kline.OneMonth}, url.Values{"symbol": {"BTCUSDT"}, "interval": {"1M"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/api/v3/uiKlines", r.URL.Path, "getKlines should request the given path")
				assert.Equal(t, tc.exp, r.URL.Query(), "getKlines should send the interval as Binance writes it, with the other parameters set")
				_, err := w.Write([]byte(`[]`))
				assert.NoError(t, err, "Write should not error")
			})
			_, err := ex.getKlines(t.Context(), tc.req, "/api/v3/uiKlines")
			require.NoError(t, err, "getKlines must not error")
		})
	}
}

func TestSetPairParam(t *testing.T) {
	t.Parallel()
	params := url.Values{}
	require.NoError(t, e.setPairParam(params, "isolatedSymbol", currency.EMPTYPAIR, asset.Margin), "setPairParam must not error for an empty pair")
	require.ErrorIs(t, e.setPairParam(params, "isolatedSymbol", currency.NewBTCUSDT(), asset.Empty), asset.ErrNotSupported, "setPairParam must return the error of an asset without a symbol format")
	assert.Empty(t, params, "setPairParam should set nothing for an empty pair or when it fails")
	require.NoError(t, e.setPairParam(params, "isolatedSymbol", currency.NewBTCUSDT(), asset.Margin), "setPairParam must not error")
	assert.Equal(t, url.Values{"isolatedSymbol": {"BTCUSDT"}}, params, "setPairParam should set the parameter named to the symbol as Binance writes it")

	t.Run("methods return the error formatting the pair", func(t *testing.T) {
		t.Parallel()
		ex, pair := new(Exchange), currency.NewBTCUSDT()
		for name, call := range map[string]func(context.Context) (any, error){
			"CoinMarginedFuturesForceOrders": func(ctx context.Context) (any, error) {
				return ex.CoinMarginedFuturesForceOrders(ctx, &CoinMarginedFuturesForceOrdersRequest{Symbol: pair})
			},
			"CoinMarginedFuturesIncomeHistory": func(ctx context.Context) (any, error) {
				return ex.CoinMarginedFuturesIncomeHistory(ctx, &CoinMarginedFuturesIncomeHistoryRequest{Symbol: pair})
			},
			"CoinMarginedFuturesPositionsAutoDeleveragingEstimate": func(ctx context.Context) (any, error) {
				return ex.CoinMarginedFuturesPositionsAutoDeleveragingEstimate(ctx, pair)
			},
			"GetAllCrossMarginPairs":      func(ctx context.Context) (any, error) { return ex.GetAllCrossMarginPairs(ctx, pair) },
			"GetAllIsolatedMarginSymbols": func(ctx context.Context) (any, error) { return ex.GetAllIsolatedMarginSymbols(ctx, pair) },
			"GetAllPortfolioMarginCoinMarginedOpenOrders": func(ctx context.Context) (any, error) {
				return ex.GetAllPortfolioMarginCoinMarginedOpenOrders(ctx, pair, currency.EMPTYCODE)
			},
			"GetAllPortfolioMarginCoinMarginedOrders": func(ctx context.Context) (any, error) {
				return ex.GetAllPortfolioMarginCoinMarginedOrders(ctx, &PortfolioMarginCoinMarginedOrdersRequest{Symbol: pair})
			},
			"GetBorrowOrRepayRecordsInMarginAccount": func(ctx context.Context) (any, error) {
				return ex.GetBorrowOrRepayRecordsInMarginAccount(ctx, &MarginBorrowRepayRecordsRequest{Type: "REPAY", IsolatedSymbol: pair})
			},
			"GetCoinMarginedFuturesIndexAndMarkPrice": func(ctx context.Context) (any, error) {
				return ex.GetCoinMarginedFuturesIndexAndMarkPrice(ctx, pair, currency.EMPTYCODE)
			},
			"GetCrossMarginTransferHistory": func(ctx context.Context) (any, error) {
				return ex.GetCrossMarginTransferHistory(ctx, &CrossMarginTransferHistoryRequest{IsolatedSymbol: pair})
			},
			"GetCrossOrIsolatedMarginCapitalFlow": func(ctx context.Context) (any, error) {
				return ex.GetCrossOrIsolatedMarginCapitalFlow(ctx, &MarginCapitalFlowRequest{Symbol: pair})
			},
			"GetCurrentMarginOrderCountUsage": func(ctx context.Context) (any, error) { return ex.GetCurrentMarginOrderCountUsage(ctx, pair, false) },
			"GetEOptions24HourTickerPriceChangeStatistics": func(ctx context.Context) (any, error) {
				return ex.GetEOptions24HourTickerPriceChangeStatistics(ctx, pair)
			},
			"GetForceLiquidationRecord": func(ctx context.Context) (any, error) {
				return ex.GetForceLiquidationRecord(ctx, &ForceLiquidationRecordRequest{IsolatedSymbol: pair})
			},
			"GetIsolatedMarginFeeData": func(ctx context.Context) (any, error) { return ex.GetIsolatedMarginFeeData(ctx, nil, pair) },
			"GetMarginAccountAllOneCancelsTheOtherOrders": func(ctx context.Context) (any, error) {
				return ex.GetMarginAccountAllOneCancelsTheOtherOrders(ctx, &MarginAccountAllOneCancelsTheOtherOrdersRequest{Symbol: pair})
			},
			"GetMarginAccountOneCancelsTheOtherOrder": func(ctx context.Context) (any, error) {
				return ex.GetMarginAccountOneCancelsTheOtherOrder(ctx, pair, false, 28, "")
			},
			"GetMarginAccountsOpenOneCancelsTheOtherOrder": func(ctx context.Context) (any, error) {
				return ex.GetMarginAccountsOpenOneCancelsTheOtherOrder(ctx, pair, false)
			},
			"GetMarginAccountsOpenOrders": func(ctx context.Context) (any, error) { return ex.GetMarginAccountsOpenOrders(ctx, pair, false) },
			"GetMaxBorrow": func(ctx context.Context) (any, error) {
				return ex.GetMaxBorrow(ctx, currency.BTC, pair)
			},
			"GetMaxTransferOutAmount": func(ctx context.Context) (any, error) {
				return ex.GetMaxTransferOutAmount(ctx, currency.BTC, pair)
			},
			"GetOptionMarkPrice":           func(ctx context.Context) (any, error) { return ex.GetOptionMarkPrice(ctx, pair) },
			"GetOptionPositionInformation": func(ctx context.Context) (any, error) { return ex.GetOptionPositionInformation(ctx, pair) },
			"GetPortfolioMarginCoinMarginedAccountTradeList": func(ctx context.Context) (any, error) {
				return ex.GetPortfolioMarginCoinMarginedAccountTradeList(ctx, &PortfolioMarginCoinMarginedAccountTradeListRequest{Symbol: pair})
			},
			"GetPortfolioMarginCoinMarginedNotionalAndLeverageBrackets": func(ctx context.Context) (any, error) {
				return ex.GetPortfolioMarginCoinMarginedNotionalAndLeverageBrackets(ctx, pair)
			},
			"GetPortfolioMarginCoinMarginedOpenAlgoOrders": func(ctx context.Context) (any, error) {
				return ex.GetPortfolioMarginCoinMarginedOpenAlgoOrders(ctx, pair, "", 0)
			},
			"GetPortfolioMarginCoinMarginedPositionAutoDeleveragingQuantileEstimation": func(ctx context.Context) (any, error) {
				return ex.GetPortfolioMarginCoinMarginedPositionAutoDeleveragingQuantileEstimation(ctx, pair)
			},
			"GetPortfolioMarginCurrentMarginOpenOrders": func(ctx context.Context) (any, error) {
				return ex.GetPortfolioMarginCurrentMarginOpenOrders(ctx, pair)
			},
			"GetTradeFees": func(ctx context.Context) (any, error) { return ex.GetTradeFees(ctx, pair) },
			"GetUSDTMarginedFuturesContinuousKlineData": func(ctx context.Context) (any, error) {
				return ex.GetUSDTMarginedFuturesContinuousKlineData(ctx, &USDTMarginedFuturesContinuousKlineRequest{Pair: pair, ContractType: "PERPETUAL", Interval: kline.OneDay})
			},
			"GetUSDTMarginedFuturesIndexPriceKlineCandlesticks": func(ctx context.Context) (any, error) {
				return ex.GetUSDTMarginedFuturesIndexPriceKlineCandlesticks(ctx, &USDTMarginedFuturesIndexPriceKlineRequest{Pair: pair, Interval: kline.OneDay})
			},
			"GetUSDTMarginedFuturesMultiAssetModeAssetIndex": func(ctx context.Context) (any, error) {
				return ex.GetUSDTMarginedFuturesMultiAssetModeAssetIndex(ctx, pair)
			},
			"GetUSDTMarginedFuturesQuarterlyContractSettlementPrice": func(ctx context.Context) (any, error) {
				return ex.GetUSDTMarginedFuturesQuarterlyContractSettlementPrice(ctx, pair)
			},
			"GetUserMarginInterestHistory": func(ctx context.Context) (any, error) {
				return ex.GetUserMarginInterestHistory(ctx, &UserMarginInterestHistoryRequest{IsolatedSymbol: pair})
			},
			"GetUserOptionsExerciseRecord": func(ctx context.Context) (any, error) {
				return ex.GetUserOptionsExerciseRecord(ctx, &OptionsUserExerciseRecordRequest{Symbol: pair})
			},
			"MarginAccountBorrowRepay": func(ctx context.Context) (any, error) {
				return ex.MarginAccountBorrowRepay(ctx, &MarginAccountBorrowRepayRequest{Asset: currency.BTC, IsIsolated: true, Symbol: pair, Amount: 1, Type: BorrowRepayTypeBorrow})
			},
			"MarginManualLiquidation": func(ctx context.Context) (any, error) {
				return ex.MarginManualLiquidation(ctx, MarginAccountTypeMargin, pair)
			},
			"USDTMarginedFutures24HourTickerPriceChangeStats": func(ctx context.Context) (any, error) {
				return ex.USDTMarginedFutures24HourTickerPriceChangeStats(ctx, pair)
			},
			"USDTMarginedFuturesAccountForcedOrders": func(ctx context.Context) (any, error) {
				return ex.USDTMarginedFuturesAccountForcedOrders(ctx, &USDTMarginedFuturesForceOrdersRequest{Symbol: pair})
			},
			"USDTMarginedFuturesAccountIncomeHistory": func(ctx context.Context) (any, error) {
				return ex.USDTMarginedFuturesAccountIncomeHistory(ctx, &USDTMarginedFuturesIncomeHistoryRequest{Symbol: pair})
			},
			"USDTMarginedFuturesAllAccountOrders": func(ctx context.Context) (any, error) {
				return ex.USDTMarginedFuturesAllAccountOrders(ctx, &USDTMarginedFuturesAllOrdersRequest{Symbol: pair})
			},
			"USDTMarginedFuturesCompositeIndexInfo": func(ctx context.Context) (any, error) { return ex.USDTMarginedFuturesCompositeIndexInfo(ctx, pair) },
			"USDTMarginedFuturesGetFundingHistory": func(ctx context.Context) (any, error) {
				return ex.USDTMarginedFuturesGetFundingHistory(ctx, pair, time.Time{}, time.Time{}, 0)
			},
			"USDTMarginedFuturesGetMarkPrice": func(ctx context.Context) (any, error) { return ex.USDTMarginedFuturesGetMarkPrice(ctx, pair) },
			"USDTMarginedFuturesGetNotionalAndLeverageBrackets": func(ctx context.Context) (any, error) {
				return ex.USDTMarginedFuturesGetNotionalAndLeverageBrackets(ctx, pair)
			},
			"USDTMarginedFuturesPositionsAutoDeleveragingEstimate": func(ctx context.Context) (any, error) {
				return ex.USDTMarginedFuturesPositionsAutoDeleveragingEstimate(ctx, pair)
			},
			"USDTMarginedFuturesPositionsInfoV2": func(ctx context.Context) (any, error) { return ex.USDTMarginedFuturesPositionsInfoV2(ctx, pair) },
			"USDTMarginedFuturesPositionsInfoV3": func(ctx context.Context) (any, error) { return ex.USDTMarginedFuturesPositionsInfoV3(ctx, pair) },
			"USDTMarginedFuturesSymbolOrderbookTicker": func(ctx context.Context) (any, error) {
				return ex.USDTMarginedFuturesSymbolOrderbookTicker(ctx, pair)
			},
			"USDTMarginedFuturesSymbolPriceTickerV2": func(ctx context.Context) (any, error) {
				return ex.USDTMarginedFuturesSymbolPriceTickerV2(ctx, pair)
			},
			"USDTMarginedFuturesTradingQuantitativeRulesIndicators": func(ctx context.Context) (any, error) {
				return ex.USDTMarginedFuturesTradingQuantitativeRulesIndicators(ctx, pair)
			},
			"UniversalTransferForMasterAccount": func(ctx context.Context) (any, error) {
				return ex.UniversalTransferForMasterAccount(ctx, &SubAccountUniversalTransferRequest{FromAccountType: "SPOT", ToAccountType: "ISOLATED_MARGIN", Symbol: pair, Asset: currency.USDT, Amount: 1})
			},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				_, err := call(t.Context())
				assert.ErrorIs(t, err, currency.ErrPairManagerNotInitialised, "the method should return the error of an exchange without a pair format")
			})
		}
	})
}

func TestSetOptionalSymbolParam(t *testing.T) {
	t.Parallel()
	delivery := currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("261225"))
	for _, tc := range []struct {
		name string
		pair currency.Pair
		a    asset.Item
		exp  url.Values
	}{
		{name: "no symbol", a: asset.USDTMarginedFutures, exp: url.Values{}},
		{name: "USDⓈ-M perpetual", pair: currency.NewBTCUSDT(), a: asset.USDTMarginedFutures, exp: url.Values{"symbol": {"BTCUSDT"}}},
		{name: "USDⓈ-M perpetual with an underscore", pair: currency.NewPairWithDelimiter("BTC", "USDT", currency.UnderscoreDelimiter), a: asset.USDTMarginedFutures, exp: url.Values{"symbol": {"BTCUSDT"}}},
		{name: "USDⓈ-M delivery contract", pair: delivery, a: asset.USDTMarginedFutures, exp: url.Values{"symbol": {"BTCUSDT_261225"}}},
		{name: "USDⓈ-M delivery contract with a dash", pair: currency.NewPairWithDelimiter("BTCUSDT", "261225", currency.DashDelimiter), a: asset.USDTMarginedFutures, exp: url.Values{"symbol": {"BTCUSDT_261225"}}},
		{name: "COIN-M perpetual", pair: currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter), a: asset.CoinMarginedFutures, exp: url.Values{"symbol": {"BTCUSD_PERP"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params := url.Values{}
			require.NoError(t, e.setOptionalSymbolParam(params, tc.pair, tc.a), "setOptionalSymbolParam must not error")
			assert.Equal(t, tc.exp, params, "setOptionalSymbolParam should set the symbol as Binance writes it")
		})
	}

	// A USDⓈ-M perpetual's symbol is the same formatted as spot, so only a delivery contract shows a method passing the
	// wrong asset
	t.Run("USDⓈ-M methods send a delivery contract's symbol", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			reply string
			call  func(context.Context, *Exchange) (any, error)
		}{
			{"ChangePortfolioMarginUSDTMarginedInitialLeverage", `{}`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.ChangePortfolioMarginUSDTMarginedInitialLeverage(ctx, delivery, 2)
			}},
			{"GetPortfolioMarginUSDTMarginedIncomeHistory", `[]`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginUSDTMarginedIncomeHistory(ctx, &PortfolioMarginIncomeHistoryRequest{Symbol: delivery})
			}},
			{"GetPortfolioMarginUSDTMarginedUserCommissionRate", `{}`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginUSDTMarginedUserCommissionRate(ctx, delivery)
			}},
			{"GetPortfolioMarginUSDTMarginedTradingQuantitativeRulesIndicator", `{}`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginUSDTMarginedTradingQuantitativeRulesIndicator(ctx, delivery)
			}},
			{"GetPortfolioMarginUSDTMarginedPositionInformation", `[]`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginUSDTMarginedPositionInformation(ctx, delivery)
			}},
			{"GetPortfolioMarginUSDTMarginedNotionalAndLeverageBrackets", `[]`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginUSDTMarginedNotionalAndLeverageBrackets(ctx, delivery)
			}},
			{"CancelAllPortfolioMarginUSDTMarginedOrders", `{"code":200,"msg":"success"}`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.CancelAllPortfolioMarginUSDTMarginedOrders(ctx, delivery)
			}},
			{"GetPortfolioMarginUSDTMarginedOrder", `{}`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginUSDTMarginedOrder(ctx, delivery, 73, "")
			}},
			{"NewPortfolioMarginUSDTMarginedOrder", `{}`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.NewPortfolioMarginUSDTMarginedOrder(ctx, &PortfolioMarginUSDTMarginedOrderRequest{Symbol: delivery, Side: order.Buy, OrderType: "LIMIT", TimeInForce: "GTC", Price: 100, Quantity: 1})
			}},
			{"CancelPortfolioMarginUSDTMarginedOrder", `{}`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.CancelPortfolioMarginUSDTMarginedOrder(ctx, delivery, 73, "")
			}},
			{"GetAllPortfolioMarginUSDTMarginedOpenOrders", `[]`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetAllPortfolioMarginUSDTMarginedOpenOrders(ctx, delivery)
			}},
			{"GetAllPortfolioMarginUSDTMarginedOrders", `[]`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetAllPortfolioMarginUSDTMarginedOrders(ctx, &PortfolioMarginUSDTMarginedOrdersRequest{Symbol: delivery})
			}},
			{"GetPortfolioMarginUSDTMarginedOpenOrder", `{}`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginUSDTMarginedOpenOrder(ctx, delivery, 73, "")
			}},
			{"GetUsersPortfolioMarginUSDTMarginedForceOrders", `[]`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetUsersPortfolioMarginUSDTMarginedForceOrders(ctx, &PortfolioMarginForceOrdersRequest{Symbol: delivery})
			}},
			{"GetPortfolioMarginUSDTMarginedAccountTradeList", `[]`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginUSDTMarginedAccountTradeList(ctx, &PortfolioMarginUSDTMarginedAccountTradeListRequest{Symbol: delivery})
			}},
			{"GetPortfolioMarginUSDTMarginedPositionAutoDeleveragingQuantileEstimation", `[]`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginUSDTMarginedPositionAutoDeleveragingQuantileEstimation(ctx, delivery)
			}},
			{"NewPortfolioMarginUSDTMarginedAlgoOrder", `{}`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.NewPortfolioMarginUSDTMarginedAlgoOrder(ctx, &PortfolioMarginUSDTMarginedAlgoOrderRequest{Symbol: delivery, Side: order.Buy, AlgoType: "CONDITIONAL", OrderType: "STOP_MARKET", TriggerPrice: 100, Quantity: 1})
			}},
			{"CancelAllPortfolioMarginUSDTMarginedAlgoOpenOrders", `{"code":200,"msg":"success"}`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.CancelAllPortfolioMarginUSDTMarginedAlgoOpenOrders(ctx, delivery)
			}},
			{"GetPortfolioMarginUSDTMarginedOpenAlgoOrders", `[]`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginUSDTMarginedOpenAlgoOrders(ctx, delivery, "", 0)
			}},
			{"GetPortfolioMarginUSDTMarginedAlgoOrderHistory", `[]`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginUSDTMarginedAlgoOrderHistory(ctx, &PortfolioMarginAlgoOrderHistoryRequest{Symbol: delivery})
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var requests atomic.Int32
				ex := newPortfolioMarginTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					assert.Equal(t, "BTCUSDT_261225", r.URL.Query().Get("symbol"), "the request should send the delivery contract's symbol")
					_, err := w.Write([]byte(tc.reply))
					assert.NoError(t, err, "Write should not error")
				})
				_, err := tc.call(t.Context(), ex)
				require.NoError(t, err, "the method must not error")
				assert.Equal(t, int32(1), requests.Load(), "the method should send one request")
				_, err = tc.call(t.Context(), new(Exchange))
				assert.ErrorIs(t, err, currency.ErrPairManagerNotInitialised, "the method should return the error of an exchange without a pair format")
			})
		}
	})

	t.Run("methods send no symbol when none is given", func(t *testing.T) {
		t.Parallel()
		none := currency.EMPTYPAIR
		for name, tc := range map[string]struct {
			request, reply string
			call           func(context.Context, *Exchange) (any, error)
		}{
			"CoinMarginedFuturesIncomeHistory": {"signed GET dapi.test/dapi/v1/income", "[]", func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.CoinMarginedFuturesIncomeHistory(ctx, &CoinMarginedFuturesIncomeHistoryRequest{})
			}},
			"GetCrossOrIsolatedMarginCapitalFlow": {"signed GET sapi.test/sapi/v1/margin/capital-flow", "[]", func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetCrossOrIsolatedMarginCapitalFlow(ctx, &MarginCapitalFlowRequest{})
			}},
			"GetMaxBorrow": {"signed GET sapi.test/sapi/v1/margin/maxBorrowable?asset=BTC", "{}", func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetMaxBorrow(ctx, currency.BTC, none)
			}},
			"GetAllCrossMarginPairs": {"GET sapi.test/sapi/v1/margin/allPairs", "[]", func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetAllCrossMarginPairs(ctx, none)
			}},
			"GetForceLiquidationRecord": {"signed GET sapi.test/sapi/v1/margin/forceLiquidationRec", "{}", func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetForceLiquidationRecord(ctx, &ForceLiquidationRecordRequest{})
			}},
			"GetCurrentMarginOrderCountUsage": {"signed GET sapi.test/sapi/v1/margin/rateLimit/order", "[]", func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetCurrentMarginOrderCountUsage(ctx, none, false)
			}},
			"GetCrossMarginTransferHistory": {"signed GET sapi.test/sapi/v1/margin/transfer", "{}", func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetCrossMarginTransferHistory(ctx, &CrossMarginTransferHistoryRequest{})
			}},
			"GetOptionPositionInformation": {"signed GET eapi.test/eapi/v1/position", "[]", func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetOptionPositionInformation(ctx, none)
			}},
			"GetUserOptionsExerciseRecord": {"signed GET eapi.test/eapi/v1/exerciseRecord", "[]", func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetUserOptionsExerciseRecord(ctx, &OptionsUserExerciseRecordRequest{})
			}},
			"GetPortfolioMarginCoinMarginedNotionalAndLeverageBrackets": {"signed GET papi.test/papi/v1/cm/leverageBracket", "[]", func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginCoinMarginedNotionalAndLeverageBrackets(ctx, none)
			}},
			"GetPortfolioMarginCoinMarginedPositionAutoDeleveragingQuantileEstimation": {"signed GET papi.test/papi/v1/cm/adlQuantile", "[]", func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginCoinMarginedPositionAutoDeleveragingQuantileEstimation(ctx, none)
			}},
			"GetPortfolioMarginUSDTMarginedNotionalAndLeverageBrackets": {"signed GET papi.test/papi/v1/um/leverageBracket", "[]", func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginUSDTMarginedNotionalAndLeverageBrackets(ctx, none)
			}},
			"GetPortfolioMarginUSDTMarginedPositionAutoDeleveragingQuantileEstimation": {"signed GET papi.test/papi/v1/um/adlQuantile", "[]", func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginUSDTMarginedPositionAutoDeleveragingQuantileEstimation(ctx, none)
			}},
			"GetPortfolioMarginUSDTMarginedPositionInformation": {"signed GET papi.test/papi/v1/um/positionRisk", "[]", func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginUSDTMarginedPositionInformation(ctx, none)
			}},
			"GetPortfolioMarginCurrentMarginOpenOrders": {"signed GET papi.test/papi/v1/margin/openOrders", "[]", func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginCurrentMarginOpenOrders(ctx, none)
			}},
			"USDTMarginedFuturesAccountIncomeHistory": {"signed GET fapi.test/fapi/v1/income", "[]", func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.USDTMarginedFuturesAccountIncomeHistory(ctx, &USDTMarginedFuturesIncomeHistoryRequest{})
			}},
			"USDTMarginedFuturesGetFundingHistory": {"GET fapi.test/fapi/v1/fundingRate", "[]", func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.USDTMarginedFuturesGetFundingHistory(ctx, none, time.Time{}, time.Time{}, 0)
			}},
			"USDTMarginedFuturesPositionsAutoDeleveragingEstimate": {"signed GET fapi.test/fapi/v1/adlQuantile", "[]", func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.USDTMarginedFuturesPositionsAutoDeleveragingEstimate(ctx, none)
			}},
			"USDTMarginedFuturesPositionsInfoV2": {"signed GET fapi.test/fapi/v2/positionRisk", "[]", func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.USDTMarginedFuturesPositionsInfoV2(ctx, none)
			}},
			"USDTMarginedFuturesPositionsInfoV3": {"signed GET fapi.test/fapi/v3/positionRisk", "[]", func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.USDTMarginedFuturesPositionsInfoV3(ctx, none)
			}},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ex, sent := newExactRequestsExchange(t, exactRequest{tc.request, tc.reply})
				_, err := tc.call(t.Context(), ex)
				require.NoError(t, err, "the method must not need a symbol")
				assert.Equal(t, 1, sent(), "the method should send one request")
			})
		}
	})
}

func TestSetRequiredSymbolParam(t *testing.T) {
	t.Parallel()
	params := url.Values{}
	require.ErrorIs(t, e.setRequiredSymbolParam(params, currency.EMPTYPAIR, asset.Spot), currency.ErrCurrencyPairEmpty, "setRequiredSymbolParam must refuse an empty pair")
	require.ErrorIs(t, e.setRequiredSymbolParam(params, currency.NewBTCUSDT(), asset.Empty), asset.ErrNotSupported, "setRequiredSymbolParam must return the error of an asset without a symbol format")
	assert.Empty(t, params, "setRequiredSymbolParam should set nothing when it fails")
	require.NoError(t, e.setRequiredSymbolParam(params, currency.NewPairWithDelimiter("BTCUSDT", "261225", currency.DashDelimiter), asset.USDTMarginedFutures), "setRequiredSymbolParam must not error")
	assert.Equal(t, url.Values{"symbol": {"BTCUSDT_261225"}}, params, "setRequiredSymbolParam should set the symbol as Binance writes it")
}

func TestSetOrderIDParams(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		id       uint64
		clientID string
		exp      url.Values
		err      error
	}{
		"neither ID": {exp: url.Values{}, err: order.ErrOrderIDNotSet},
		"ID":         {id: 12, exp: url.Values{"orderListId": {"12"}}},
		"largest ID": {id: math.MaxUint64, exp: url.Values{"orderListId": {"18446744073709551615"}}},
		"client ID":  {clientID: "Desk/A:B", exp: url.Values{"listClientOrderId": {"Desk/A:B"}}},
		"both IDs":   {id: 12, clientID: "Desk/A:B", exp: url.Values{"orderListId": {"12"}, "listClientOrderId": {"Desk/A:B"}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			params := url.Values{}
			require.ErrorIs(t, setOrderIDParams(params, "orderListId", tc.id, "listClientOrderId", tc.clientID), tc.err, "setOrderIDParams must return the expected error")
			assert.Equal(t, tc.exp, params, "setOrderIDParams should set each ID given under its name")
		})
	}
}

func TestOrderIDParams(t *testing.T) {
	t.Parallel()
	var (
		usdtMargined         = currency.NewPairWithDelimiter("btc", "usdt", currency.DashDelimiter)
		usdtMarginedDelivery = currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("261225"))
		coinMarginedDelivery = currency.NewPair(currency.NewCode("BTCUSD"), currency.NewCode("261225"))
	)
	for _, tc := range []struct {
		name              string
		ex                *Exchange
		pair              currency.Pair
		a                 asset.Item
		orderID           uint64
		origClientOrderID string
		exp               url.Values
		err               error
	}{
		{name: "empty pair", a: asset.CoinMarginedFutures, orderID: 73, err: currency.ErrCurrencyPairEmpty},
		{name: "asset without a pair format", pair: testCoinMarginedFuturesPair, a: asset.Futures, orderID: 73, err: currency.ErrAssetNotFound},
		{name: "spot order ID", pair: currency.NewBTCUSDT(), a: asset.Spot, orderID: 28, exp: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"28"}}},
		{name: "margin client order ID", pair: currency.NewBTCUSDT(), a: asset.Margin, origClientOrderID: "ZwfQzuDIGpceVhKW5DvCmO", exp: url.Values{"symbol": {"BTCUSDT"}, "origClientOrderId": {"ZwfQzuDIGpceVhKW5DvCmO"}}},
		{name: "margin order by both IDs", pair: currency.NewBTCUSDT(), a: asset.Margin, orderID: 12434, origClientOrderID: "ZwfQzuDIGpceVhKW5DvCmO", exp: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"12434"}, "origClientOrderId": {"ZwfQzuDIGpceVhKW5DvCmO"}}},
		{name: "USDⓈ-M empty pair", a: asset.USDTMarginedFutures, orderID: 123, err: currency.ErrCurrencyPairEmpty},
		{name: "USDⓈ-M order without an ID", pair: usdtMargined, a: asset.USDTMarginedFutures, err: order.ErrOrderIDNotSet},
		{name: "USDⓈ-M exchange without pair formats", ex: new(Exchange), pair: usdtMargined, a: asset.USDTMarginedFutures, orderID: 123, err: currency.ErrPairManagerNotInitialised},
		{name: "USDⓈ-M smallest order ID", pair: currency.NewBTCUSDT(), a: asset.USDTMarginedFutures, orderID: 1, exp: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"1"}}},
		{name: "USDⓈ-M order ID", pair: usdtMargined, a: asset.USDTMarginedFutures, orderID: 123, exp: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"123"}}},
		{name: "USDⓈ-M order ID wider than 32 bits", pair: usdtMargined, a: asset.USDTMarginedFutures, orderID: 20072994037, exp: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"20072994037"}}},
		{name: "USDⓈ-M largest order ID", pair: currency.NewBTCUSDT(), a: asset.USDTMarginedFutures, orderID: math.MaxUint64, exp: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"18446744073709551615"}}},
		{name: "USDⓈ-M client order ID", pair: usdtMargined, a: asset.USDTMarginedFutures, origClientOrderID: "myOrder1", exp: url.Values{"symbol": {"BTCUSDT"}, "origClientOrderId": {"myOrder1"}}},
		{name: "USDⓈ-M client order ID with dashes", pair: currency.NewBTCUSDT(), a: asset.USDTMarginedFutures, origClientOrderID: "gct-um-1", exp: url.Values{"symbol": {"BTCUSDT"}, "origClientOrderId": {"gct-um-1"}}},
		{name: "USDⓈ-M client order ID with a slash and a colon", pair: usdtMargined, a: asset.USDTMarginedFutures, origClientOrderID: "Desk/A:B", exp: url.Values{"symbol": {"BTCUSDT"}, "origClientOrderId": {"Desk/A:B"}}},
		{name: "USDⓈ-M order by both IDs", pair: usdtMargined, a: asset.USDTMarginedFutures, orderID: 123, origClientOrderID: "myOrder1", exp: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"123"}, "origClientOrderId": {"myOrder1"}}},
		{name: "USDⓈ-M delivery order ID", pair: usdtMarginedDelivery, a: asset.USDTMarginedFutures, orderID: 73, exp: url.Values{"symbol": {"BTCUSDT_261225"}, "orderId": {"73"}}},
		{name: "USDⓈ-M delivery order ID of three digits", pair: usdtMarginedDelivery, a: asset.USDTMarginedFutures, orderID: 123, exp: url.Values{"symbol": {"BTCUSDT_261225"}, "orderId": {"123"}}},
		{name: "USDⓈ-M delivery client order ID", pair: usdtMarginedDelivery, a: asset.USDTMarginedFutures, origClientOrderID: "myOrder1", exp: url.Values{"symbol": {"BTCUSDT_261225"}, "origClientOrderId": {"myOrder1"}}},
		{name: "COIN-M empty pair", a: asset.CoinMarginedFutures, orderID: 1573346959, err: currency.ErrCurrencyPairEmpty},
		{name: "COIN-M order without an ID", pair: testCoinMarginedFuturesPair, a: asset.CoinMarginedFutures, err: order.ErrOrderIDNotSet},
		{name: "COIN-M exchange without pair formats", ex: new(Exchange), pair: testCoinMarginedFuturesPair, a: asset.CoinMarginedFutures, orderID: 1573346959, err: currency.ErrPairManagerNotInitialised},
		{name: "COIN-M short order ID", pair: testCoinMarginedFuturesPair, a: asset.CoinMarginedFutures, orderID: 73, exp: url.Values{"symbol": {"BTCUSD_PERP"}, "orderId": {"73"}}},
		{name: "COIN-M order ID", pair: currency.NewPairWithDelimiter("btcusd", "perp", currency.UnderscoreDelimiter), a: asset.CoinMarginedFutures, orderID: 1573346959, exp: url.Values{"symbol": {"BTCUSD_PERP"}, "orderId": {"1573346959"}}},
		{name: "COIN-M order ID wider than 32 bits", pair: testCoinMarginedFuturesPair, a: asset.CoinMarginedFutures, orderID: 20072994037, exp: url.Values{"symbol": {"BTCUSD_PERP"}, "orderId": {"20072994037"}}},
		{name: "COIN-M order ID too wide for a float64", pair: testCoinMarginedFuturesPair, a: asset.CoinMarginedFutures, orderID: 4611875134427365377, exp: url.Values{"symbol": {"BTCUSD_PERP"}, "orderId": {"4611875134427365377"}}},
		{name: "COIN-M client order ID", pair: testCoinMarginedFuturesPair, a: asset.CoinMarginedFutures, origClientOrderID: "myOrder1", exp: url.Values{"symbol": {"BTCUSD_PERP"}, "origClientOrderId": {"myOrder1"}}},
		{name: "COIN-M order by both IDs", pair: testCoinMarginedFuturesPair, a: asset.CoinMarginedFutures, orderID: 283194212, origClientOrderID: "myOrder1", exp: url.Values{"symbol": {"BTCUSD_PERP"}, "orderId": {"283194212"}, "origClientOrderId": {"myOrder1"}}},
		{name: "COIN-M delivery short order ID", pair: coinMarginedDelivery, a: asset.CoinMarginedFutures, orderID: 73, exp: url.Values{"symbol": {"BTCUSD_261225"}, "orderId": {"73"}}},
		{name: "COIN-M delivery order ID", pair: coinMarginedDelivery, a: asset.CoinMarginedFutures, orderID: 1573346959, exp: url.Values{"symbol": {"BTCUSD_261225"}, "orderId": {"1573346959"}}},
		{name: "COIN-M delivery client order ID", pair: coinMarginedDelivery, a: asset.CoinMarginedFutures, origClientOrderID: "myOrder1", exp: url.Values{"symbol": {"BTCUSD_261225"}, "origClientOrderId": {"myOrder1"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := cmp.Or(tc.ex, e).orderIDParams(tc.pair, tc.a, tc.orderID, tc.origClientOrderID)
			require.ErrorIs(t, err, tc.err, "orderIDParams must return the expected error")
			assert.Equal(t, tc.exp, params, "orderIDParams should return the formatted symbol and each ID given")
		})
	}
}

// TestSymbolParamAssets checks that each REST method names its own endpoint's asset, as most tests use a pair whose symbol
// is the same for several assets
func TestSymbolParamAssets(t *testing.T) {
	t.Parallel()
	assetOf := func(file, method string) string {
		switch {
		case file == "cfutures.go", strings.Contains(method, "CoinMargined"):
			return "CoinMarginedFutures"
		case file == "ufutures.go", strings.Contains(method, "USDTMargined"), method == "GetFutureTickLevelOrderbookHistoricalDataDownloadLink", file == "algo.go" && !strings.Contains(method, "Spot"):
			return "USDTMarginedFutures"
		case file == "options.go":
			return "Options"
		case file == "rest.go", file == "algo.go", method == "GetTradeFees":
			return "Spot"
		default:
			return "Margin"
		}
	}
	var checked int
	fset, files := packageFiles(t)
	for file, f := range files {
		if strings.HasPrefix(file, "websocket") || file == "wrapper.go" { // The streams and the wrapper serve several assets
			continue
		}
		for _, decl := range f.Decls {
			method, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(method, func(n ast.Node) bool {
				named, ok := n.(*ast.SelectorExpr)
				if !ok || slices.Contains([]string{"Item", "IsEmpty", "Upper"}, named.Sel.Name) { // The asset type, and the methods of a currency named asset
					return true
				}
				if pkg, ok := named.X.(*ast.Ident); ok && pkg.Name == "asset" {
					checked++
					assert.Equalf(t, assetOf(file, method.Name.Name), named.Sel.Name, "%s at %s should name its endpoint's asset", method.Name.Name, fset.Position(named.Pos()))
				}
				return true
			})
		}
	}
	assert.Positive(t, checked, "the REST methods should name assets")
}

func TestSetSymbolParams(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		ex    *Exchange
		pairs currency.Pairs
		exp   url.Values
		err   error
	}{
		{"no pairs", e, nil, url.Values{}, nil},
		{"one pair", e, currency.Pairs{currency.NewBTCUSDT()}, url.Values{"symbol": {"BTCUSDT"}}, nil},
		{"one lower-case pair with a delimiter", e, currency.Pairs{currency.NewPairWithDelimiter("eth", "usdt", currency.DashDelimiter)}, url.Values{"symbol": {"ETHUSDT"}}, nil},
		{"several pairs", e, currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)}, url.Values{"symbols": {`["BTCUSDT","ETHUSDT"]`}}, nil},
		{"several pairs on an exchange with only a spot pair format", newSingleAssetExchange(t, asset.Spot), currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)}, url.Values{"symbols": {`["BTCUSDT","ETHUSDT"]`}}, nil},
		{"empty pair", e, currency.Pairs{currency.EMPTYPAIR}, url.Values{}, currency.ErrCurrencyPairEmpty},
		{"empty pair after a pair", e, currency.Pairs{currency.NewBTCUSDT(), currency.EMPTYPAIR}, url.Values{}, currency.ErrCurrencyPairEmpty},
		{"exchange without a spot pair format", new(Exchange), currency.Pairs{currency.NewBTCUSDT()}, url.Values{}, currency.ErrPairManagerNotInitialised},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params := url.Values{}
			err := tc.ex.setSymbolParams(params, tc.pairs)
			require.ErrorIs(t, err, tc.err, "setSymbolParams must return the expected error")
			assert.Equal(t, tc.exp, params, "setSymbolParams should set symbol for one pair and symbols for several, and nothing on an error")
		})
	}
}

func TestCancelAllOpenOrderOnSymbol(t *testing.T) {
	t.Parallel()
	_, err := e.CancelAllOpenOrderOnSymbol(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CancelAllOpenOrderOnSymbol must reject an empty pair")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ensureTradablePairs(t)
	result, err := e.CancelAllOpenOrderOnSymbol(t.Context(), spotTradablePair)
	require.NoError(t, err, "CancelAllOpenOrderOnSymbol must not error")
	if mockTests && !e.HTTPRecording {
		exp := []CancelledOpenOrderResponse{
			{
				Symbol:                  "BTCUSDT",
				OriginalClientOrderID:   "E6APeyTJvkMvLMYMqu1KQ4",
				OrderID:                 11,
				OrderListID:             -1,
				ClientOrderID:           "pXLV6Hz6mprAcVYpVMTGgx",
				TransactTime:            types.Time(time.UnixMilli(1791284811765)),
				Price:                   85990,
				OriginalQuantity:        0.005,
				ExecutedQuantity:        0.001,
				CumulativeQuoteQuantity: 85.99,
				Status:                  "CANCELED",
				TimeInForce:             "GTC",
				Type:                    "LIMIT",
				Side:                    "BUY",
				SelfTradePreventionMode: "DECREMENT",
				PreventedMatchID:        1,
				PreventedQuantity:       0.00058,
				StrategyID:              37463720,
				StrategyType:            1000000,
				UsedSOR:                 true,
				WorkingFloor:            "SOR",
			},
			{
				Symbol:                     "BTCUSDT",
				OriginalClientOrderID:      "A3EF2HCwxgZPFMrfwbgrhv",
				OrderID:                    13,
				OrderListID:                -1,
				ClientOrderID:              "pXLV6Hz6mprAcVYpVMTGgx",
				TransactTime:               types.Time(time.UnixMilli(1791284811765)),
				Price:                      86168.13,
				OriginalQuantity:           0.01,
				Status:                     "CANCELED",
				TimeInForce:                "GTC",
				Type:                       "STOP_LOSS_LIMIT",
				Side:                       "SELL",
				SelfTradePreventionMode:    "EXPIRE_MAKER",
				IcebergQuantity:            0.002,
				StopPrice:                  85000,
				TrailingDeltaInBasisPoints: 200,
				TrailingTime:               -1,
				PegPriceType:               "PRIMARY_PEG",
				PegOffsetType:              "PRICE_LEVEL",
				PegOffsetValue:             5,
				PeggedPrice:                86168.13,
			},
			{
				Symbol:            "BTCUSDT",
				OrderListID:       1929,
				ContingencyType:   "OCO",
				ListStatusType:    "ALL_DONE",
				ListOrderStatus:   "ALL_DONE",
				ListClientOrderID: "2inzWQdDvZLHbbAmAozX2N",
				TransactionTime:   types.Time(time.UnixMilli(1791284811766)),
				Orders: []OrderListOrder{
					{
						Symbol:        "BTCUSDT",
						OrderID:       20,
						ClientOrderID: "CwOOIPHSmYywx6jZX77TdL",
					},
					{
						Symbol:        "BTCUSDT",
						OrderID:       21,
						ClientOrderID: "461cPg51vQjV3zIMOXNz39",
					},
				},
				OrderReports: []OrderResponse{
					{
						Symbol:                     "BTCUSDT",
						OriginalClientOrderID:      "CwOOIPHSmYywx6jZX77TdL",
						OrderID:                    20,
						OrderListID:                1929,
						ClientOrderID:              "pXLV6Hz6mprAcVYpVMTGgx",
						TransactTime:               types.Time(time.UnixMilli(1791284811766)),
						Price:                      84000,
						OriginalQuantity:           0.002,
						Status:                     "CANCELED",
						TimeInForce:                TimeInForceGoodTillCancel,
						Type:                       "STOP_LOSS_LIMIT",
						Side:                       "SELL",
						SelfTradePreventionMode:    "EXPIRE_MAKER",
						IcebergQuantity:            0.001,
						StopPrice:                  84500,
						StrategyID:                 1,
						StrategyType:               1000000,
						TrailingDeltaInBasisPoints: 100,
						TrailingTime:               1791284800000,
					},
					{
						Symbol:                  "BTCUSDT",
						OriginalClientOrderID:   "461cPg51vQjV3zIMOXNz39",
						OrderID:                 21,
						OrderListID:             1929,
						ClientOrderID:           "pXLV6Hz6mprAcVYpVMTGgx",
						TransactTime:            types.Time(time.UnixMilli(1791284811766)),
						Price:                   88000,
						OriginalQuantity:        0.002,
						ExecutedQuantity:        0.0005,
						CumulativeQuoteQuantity: 44,
						Status:                  "CANCELED",
						TimeInForce:             TimeInForceGoodTillCancel,
						Type:                    "LIMIT_MAKER",
						Side:                    "SELL",
						SelfTradePreventionMode: "DECREMENT",
						IcebergQuantity:         0.001,
						PreventedMatchID:        3,
						PreventedQuantity:       0.0002,
						PegPriceType:            "MARKET_PEG",
						PegOffsetType:           "PRICE_LEVEL",
						PegOffsetValue:          1,
						PeggedPrice:             86168.14,
					},
				},
			},
		}
		assert.Equal(t, exp, result, "CancelAllOpenOrderOnSymbol should decode every field")
		return
	}
	assert.NotNil(t, result, "CancelAllOpenOrderOnSymbol should return the cancelled orders")
}

func TestNewOrder(t *testing.T) {
	t.Parallel()
	_, err := e.NewOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "NewOrder must reject a nil request")
	_, err = e.NewOrder(t.Context(), &NewOrderRequest{Side: SideBuy, Type: OrderTypeLimit})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "NewOrder must reject an empty pair")
	_, err = e.NewOrder(t.Context(), &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Type: OrderTypeLimit})
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "NewOrder must reject an empty side")
	_, err = e.NewOrder(t.Context(), &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy})
	require.ErrorIs(t, err, order.ErrTypeIsInvalid, "NewOrder must reject an empty type")

	for _, tc := range []struct {
		name  string
		req   *NewOrderRequest
		exp   *NewOrderResponse
		reply string
	}{
		{
			name: "market order by quote quantity",
			req: &NewOrderRequest{
				Symbol:               currency.NewBTCUSDT(),
				Side:                 SideBuy,
				Type:                 OrderTypeMarket,
				QuoteOrderQuantity:   100,
				NewOrderResponseType: "RESULT",
			},
			exp: &NewOrderResponse{
				Symbol:                     "BTCUSDT",
				OrderID:                    28,
				OrderListID:                -1,
				ClientOrderID:              "6gCrw2kRUAF9CvJDGP16IP",
				TransactTime:               types.Time(time.UnixMilli(1791284810512)),
				OriginalQuantity:           0.00116,
				ExecutedQuantity:           0.00058,
				OriginalQuoteOrderQuantity: 100,
				CumulativeQuoteQuantity:    49.9775154,
				Status:                     "EXPIRED_IN_MATCH",
				TimeInForce:                "GTC",
				Type:                       "MARKET",
				Side:                       "BUY",
				WorkingTime:                1791284810512,
				SelfTradePreventionMode:    "EXPIRE_TAKER",
				PreventedMatchID:           1,
				PreventedQuantity:          0.00058,
			},
		},
		{
			name: "limit order filled at once",
			req: &NewOrderRequest{
				Symbol:                  currency.NewBTCUSDT(),
				Side:                    SideSell,
				Type:                    OrderTypeLimit,
				TimeInForce:             TimeInForceImmediateOrCancel,
				Quantity:                0.003,
				Price:                   86000,
				NewClientOrderID:        "gct-limit-1",
				StrategyID:              37463720,
				StrategyType:            1000000,
				NewOrderResponseType:    "FULL",
				SelfTradePreventionMode: "EXPIRE_MAKER",
			},
			exp: &NewOrderResponse{
				Symbol:                  "BTCUSDT",
				OrderID:                 29,
				OrderListID:             -1,
				ClientOrderID:           "gct-limit-1",
				TransactTime:            types.Time(time.UnixMilli(1791284810933)),
				Price:                   86000,
				OriginalQuantity:        0.003,
				ExecutedQuantity:        0.002,
				CumulativeQuoteQuantity: 172.336275,
				Status:                  "EXPIRED",
				TimeInForce:             "IOC",
				Type:                    "LIMIT",
				Side:                    "SELL",
				WorkingTime:             1791284810933,
				SelfTradePreventionMode: "EXPIRE_MAKER",
				Fills: []OrderFill{
					{
						Price:           86168.14,
						Quantity:        0.0015,
						Commission:      0.12925221,
						CommissionAsset: currency.USDT,
						TradeID:         6739441152,
					},
					{
						Price:           86168.13,
						Quantity:        0.0005,
						Commission:      0.04308407,
						CommissionAsset: currency.USDT,
						TradeID:         6739441153,
					},
				},
				StrategyID:   37463720,
				StrategyType: 1000000,
				ExpiryReason: "UNFILLED_IOC_QUANTITY_EXPIRED",
			},
		},
		{
			name: "pegged trailing stop limit order",
			req: &NewOrderRequest{
				Symbol:                     currency.NewBTCUSDT(),
				Side:                       SideSell,
				Type:                       "STOP_LOSS_LIMIT",
				TimeInForce:                TimeInForceGoodTillCancel,
				Quantity:                   0.01,
				StopPrice:                  85000,
				TrailingDeltaInBasisPoints: 200,
				IcebergQuantity:            0.002,
				NewOrderResponseType:       "RESULT",
				PegPriceType:               "PRIMARY_PEG",
				PegOffsetValue:             5,
				PegOffsetType:              "PRICE_LEVEL",
			},
			exp: &NewOrderResponse{
				Symbol:                     "BTCUSDT",
				OrderID:                    30,
				OrderListID:                -1,
				ClientOrderID:              "Rq3xvEJgCWrhxyHmmCp7I2",
				TransactTime:               types.Time(time.UnixMilli(1791284811009)),
				Price:                      86168.13,
				OriginalQuantity:           0.01,
				Status:                     "NEW",
				TimeInForce:                "GTC",
				Type:                       "STOP_LOSS_LIMIT",
				Side:                       "SELL",
				WorkingTime:                -1,
				SelfTradePreventionMode:    "EXPIRE_MAKER",
				IcebergQuantity:            0.002,
				StopPrice:                  85000,
				TrailingDeltaInBasisPoints: 200,
				TrailingTime:               -1,
				PegPriceType:               "PRIMARY_PEG",
				PegOffsetType:              "PRICE_LEVEL",
				PegOffsetValue:             5,
				PeggedPrice:                86168.13,
			},
		},
		{
			name: "order expired by self-trade prevention",
			req: &NewOrderRequest{
				Symbol:                  currency.NewBTCUSDT(),
				Side:                    SideSell,
				Type:                    OrderTypeLimit,
				TimeInForce:             TimeInForceGoodTillCancel,
				Quantity:                3,
				Price:                   1,
				NewOrderResponseType:    "FULL",
				SelfTradePreventionMode: "EXPIRE_BOTH",
			},
			exp: &NewOrderResponse{
				Symbol:                  "BTCUSDT",
				OrderID:                 5,
				OrderListID:             -1,
				ClientOrderID:           "qMaz8yrOXk2iUIz74cFkiZ",
				TransactTime:            types.Time(time.UnixMilli(1673842413170)),
				Price:                   1,
				OriginalQuantity:        3,
				Status:                  "EXPIRED_IN_MATCH",
				TimeInForce:             "GTC",
				Type:                    "LIMIT",
				Side:                    "SELL",
				WorkingTime:             1673842413170,
				SelfTradePreventionMode: "EXPIRE_BOTH",
				Fills:                   []OrderFill{},
				TradeGroupID:            1,
				PreventedMatches:        []OrderPreventedMatch{{MakerOrderID: 2, Price: 1, TakerPreventedQuantity: 3, MakerPreventedQuantity: 1}},
				PreventedQuantity:       3,
			},
			reply: `{"symbol":"BTCUSDT","orderId":5,"orderListId":-1,"clientOrderId":"qMaz8yrOXk2iUIz74cFkiZ","transactTime":1673842413170,"price":"1.000000","origQty":"3.000000","executedQty":"0.000000","cummulativeQuoteQty":"0.000000","status":"EXPIRED_IN_MATCH","timeInForce":"GTC","type":"LIMIT","side":"SELL","workingTime":1673842413170,"fills":[],"preventedMatches":[{"preventedMatchId":0,"makerOrderId":2,"price":"1.000000","takerPreventedQuantity":"3.000000","makerPreventedQuantity":"1.000000"}],"selfTradePreventionMode":"EXPIRE_BOTH","tradeGroupId":1,"preventedQuantity":"3.000000"}`,
		},
		{
			name: "transfer order expired by a decrement",
			req: &NewOrderRequest{
				Symbol:                  currency.NewBTCUSDT(),
				Side:                    SideSell,
				Type:                    OrderTypeLimit,
				TimeInForce:             TimeInForceGoodTillCancel,
				Quantity:                2,
				Price:                   2,
				NewOrderResponseType:    "FULL",
				SelfTradePreventionMode: SelfTradePreventionModeTransfer,
			},
			exp: &NewOrderResponse{
				Symbol:                  "BTCUSDT",
				OrderID:                 24,
				OrderListID:             -1,
				ClientOrderID:           "dwf3qOzD7GM9ysDn9XG9AS",
				TransactTime:            types.Time(time.UnixMilli(1741682816376)),
				Price:                   2,
				OriginalQuantity:        2,
				Status:                  "EXPIRED_IN_MATCH",
				TimeInForce:             "GTC",
				Type:                    "LIMIT",
				Side:                    "SELL",
				WorkingTime:             1741682816376,
				SelfTradePreventionMode: SelfTradePreventionModeTransfer,
				Fills:                   []OrderFill{},
				PreventedMatches: []OrderPreventedMatch{{
					PreventedMatchID: 4, MakerSymbol: "BTCUSDT", MakerOrderID: 23, Price: 2, TakerPreventedQuantity: 2, MakerPreventedQuantity: 2,
					EffectiveSelfTradePreventionMode: SelfTradePreventionModeDecrement,
				}},
				PreventedQuantity: 2,
			},
			// A TRANSFER taker matching a maker that did not ask for TRANSFER is decremented, as the STP FAQ's mode table says
			reply: `{"symbol":"BTCUSDT","orderId":24,"orderListId":-1,"clientOrderId":"dwf3qOzD7GM9ysDn9XG9AS","transactTime":1741682816376,"price":"2.00000000","origQty":"2.00000000","executedQty":"0.00000000","origQuoteOrderQty":"0.00000000","cummulativeQuoteQty":"0.00000000","status":"EXPIRED_IN_MATCH","timeInForce":"GTC","type":"LIMIT","side":"SELL","workingTime":1741682816376,"fills":[],"preventedMatches":[{"preventedMatchId":4,"makerSymbol":"BTCUSDT","makerOrderId":23,"price":"2.00000000","takerPreventedQuantity":"2.00000000","makerPreventedQuantity":"2.00000000","effectiveSelfTradePreventionMode":"DECREMENT"}],"selfTradePreventionMode":"TRANSFER","preventedQuantity":"2.00000000"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := e
			if tc.reply == "" {
				sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
			} else {
				// A live STP expiry would require a matching resting order
				ex = newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
					_, err := w.Write([]byte(tc.reply))
					assert.NoError(t, err, "Write should not error")
				})
			}
			result, err := ex.NewOrder(t.Context(), tc.req)
			require.NoError(t, err, "NewOrder must not error")
			if tc.reply != "" || mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "NewOrder should decode every field")
				return
			}
			assert.NotZero(t, result.OrderID, "NewOrder should return the order ID")
		})
	}
}

func TestNewOrderParams(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ex   *Exchange
		req  *NewOrderRequest
		err  error
	}{
		{"nil request", e, nil, common.ErrNilPointer},
		{"empty pair", e, &NewOrderRequest{Side: SideBuy, Type: OrderTypeLimit}, currency.ErrCurrencyPairEmpty},
		{"empty side", e, &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Type: OrderTypeLimit}, order.ErrSideIsInvalid},
		{"empty type", e, &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy}, order.ErrTypeIsInvalid},
		{"exchange without a spot pair format", new(Exchange), &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeMarket, Quantity: 0.001}, currency.ErrPairManagerNotInitialised},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := tc.ex.newOrderParams(tc.req)
			require.ErrorIs(t, err, tc.err, "newOrderParams must reject the order")
			assert.Nil(t, params, "newOrderParams should return no parameters for a rejected order")
		})
	}

	shibUSDT := currency.NewPair(currency.SHIB, currency.USDT)
	for _, tc := range []struct {
		name string
		ex   *Exchange
		req  *NewOrderRequest
		exp  url.Values
	}{
		{
			name: "required parameters only",
			ex:   e,
			req:  &NewOrderRequest{Symbol: currency.NewPair(currency.LTC, currency.BTC), Side: SideBuy, Type: OrderTypeMarket},
			exp:  url.Values{"symbol": {"LTCBTC"}, "side": {"BUY"}, "type": {"MARKET"}},
		},
		{
			name: "required parameters on an exchange with only a spot pair format",
			ex:   newSingleAssetExchange(t, asset.Spot),
			req:  &NewOrderRequest{Symbol: currency.NewPair(currency.LTC, currency.BTC), Side: SideBuy, Type: OrderTypeMarket},
			exp:  url.Values{"symbol": {"LTCBTC"}, "side": {"BUY"}, "type": {"MARKET"}},
		},
		{
			name: "market order by a small quantity",
			ex:   e,
			req:  &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, Type: OrderTypeMarket, Quantity: 0.00001},
			exp:  url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"MARKET"}, "quantity": {"0.00001"}},
		},
		{
			name: "market order by quote quantity",
			ex:   e,
			req:  &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeMarket, QuoteOrderQuantity: 100, NewOrderResponseType: NewOrderResponseTypeResult},
			exp:  url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"MARKET"}, "quoteOrderQty": {"100"}, "newOrderRespType": {"RESULT"}},
		},
		{
			name: "limit order with a client order ID and strategy",
			ex:   e,
			req: &NewOrderRequest{
				Symbol:                  currency.NewBTCUSDT(),
				Side:                    SideSell,
				Type:                    OrderTypeLimit,
				TimeInForce:             TimeInForceImmediateOrCancel,
				Quantity:                0.003,
				Price:                   86000,
				NewClientOrderID:        "gct-limit-1",
				StrategyID:              37463720,
				StrategyType:            1000000,
				NewOrderResponseType:    NewOrderResponseTypeFull,
				SelfTradePreventionMode: SelfTradePreventionModeExpireMaker,
			},
			exp: url.Values{
				"symbol":                  {"BTCUSDT"},
				"side":                    {"SELL"},
				"type":                    {"LIMIT"},
				"timeInForce":             {"IOC"},
				"quantity":                {"0.003"},
				"price":                   {"86000"},
				"newClientOrderId":        {"gct-limit-1"},
				"strategyId":              {"37463720"},
				"strategyType":            {"1000000"},
				"newOrderRespType":        {"FULL"},
				"selfTradePreventionMode": {"EXPIRE_MAKER"},
			},
		},
		{
			name: "pegged trailing stop limit order",
			ex:   e,
			req: &NewOrderRequest{
				Symbol:                     currency.NewBTCUSDT(),
				Side:                       SideSell,
				Type:                       OrderTypeStopLossLimit,
				TimeInForce:                TimeInForceGoodTillCancel,
				Quantity:                   0.01,
				StopPrice:                  85000,
				TrailingDeltaInBasisPoints: 200,
				IcebergQuantity:            0.002,
				NewOrderResponseType:       NewOrderResponseTypeResult,
				PegPriceType:               PegPriceTypePrimaryPeg,
				PegOffsetValue:             5,
				PegOffsetType:              PegOffsetTypePriceLevel,
			},
			exp: url.Values{
				"symbol":           {"BTCUSDT"},
				"side":             {"SELL"},
				"type":             {"STOP_LOSS_LIMIT"},
				"timeInForce":      {"GTC"},
				"quantity":         {"0.01"},
				"stopPrice":        {"85000"},
				"trailingDelta":    {"200"},
				"icebergQty":       {"0.002"},
				"newOrderRespType": {"RESULT"},
				"pegPriceType":     {"PRIMARY_PEG"},
				"pegOffsetValue":   {"5"},
				"pegOffsetType":    {"PRICE_LEVEL"},
			},
		},
		{name: "time in force alone", ex: e, req: &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeLimit, TimeInForce: TimeInForceGoodTillCancel}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "timeInForce": {"GTC"}}},
		{name: "small quote order quantity alone", ex: e, req: &NewOrderRequest{Symbol: currency.NewPair(currency.LTC, currency.BTC), Side: SideBuy, Type: OrderTypeMarket, QuoteOrderQuantity: 0.00005}, exp: url.Values{"symbol": {"LTCBTC"}, "side": {"BUY"}, "type": {"MARKET"}, "quoteOrderQty": {"0.00005"}}},
		{name: "market sell by quote quantity", ex: e, req: &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, Type: OrderTypeMarket, QuoteOrderQuantity: 100}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"MARKET"}, "quoteOrderQty": {"100"}}},
		{name: "small price alone", ex: e, req: &NewOrderRequest{Symbol: shibUSDT, Side: SideBuy, Type: OrderTypeLimit, Price: 0.00001234}, exp: url.Values{"symbol": {"SHIBUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "price": {"0.00001234"}}},
		{name: "client order ID alone", ex: e, req: &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeMarket, NewClientOrderID: "gct-limit-1"}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"MARKET"}, "newClientOrderId": {"gct-limit-1"}}},
		{name: "strategy ID alone", ex: e, req: &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeMarket, StrategyID: 37463720}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"MARKET"}, "strategyId": {"37463720"}}},
		{name: "strategy type alone", ex: e, req: &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeMarket, StrategyType: 1000000}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"MARKET"}, "strategyType": {"1000000"}}},
		{name: "small stop price alone", ex: e, req: &NewOrderRequest{Symbol: shibUSDT, Side: SideSell, Type: OrderTypeStopLoss, StopPrice: 0.00001234}, exp: url.Values{"symbol": {"SHIBUSDT"}, "side": {"SELL"}, "type": {"STOP_LOSS"}, "stopPrice": {"0.00001234"}}},
		{name: "trailing delta alone", ex: e, req: &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, Type: OrderTypeStopLoss, TrailingDeltaInBasisPoints: 200}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"STOP_LOSS"}, "trailingDelta": {"200"}}},
		{name: "small iceberg quantity alone", ex: e, req: &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeLimit, IcebergQuantity: 0.00001}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "icebergQty": {"0.00001"}}},
		{name: "self-trade prevention mode alone", ex: e, req: &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeMarket, SelfTradePreventionMode: SelfTradePreventionModeExpireMaker}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"MARKET"}, "selfTradePreventionMode": {"EXPIRE_MAKER"}}},
		{name: "peg price type alone", ex: e, req: &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeLimit, PegPriceType: PegPriceTypePrimaryPeg}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "pegPriceType": {"PRIMARY_PEG"}}},
		{name: "MARKET_PEG peg price type alone", ex: e, req: &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeLimit, PegPriceType: PegPriceTypeMarketPeg}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "pegPriceType": {"MARKET_PEG"}}},
		{name: "peg offset value alone", ex: e, req: &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeLimit, PegOffsetValue: 5}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "pegOffsetValue": {"5"}}},
		{name: "largest peg offset value alone", ex: e, req: &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeLimit, PegOffsetValue: 100}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "pegOffsetValue": {"100"}}},
		{name: "peg offset type alone", ex: e, req: &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeLimit, PegOffsetType: PegOffsetTypePriceLevel}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "pegOffsetType": {"PRICE_LEVEL"}}},
		{name: "eight-decimal quantity alone", ex: e, req: &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, Type: OrderTypeMarket, Quantity: 0.87654321}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"MARKET"}, "quantity": {"0.87654321"}}},
		{name: "eight-decimal quote order quantity alone", ex: e, req: &NewOrderRequest{Symbol: currency.NewPair(currency.LTC, currency.BTC), Side: SideBuy, Type: OrderTypeMarket, QuoteOrderQuantity: 0.87654321}, exp: url.Values{"symbol": {"LTCBTC"}, "side": {"BUY"}, "type": {"MARKET"}, "quoteOrderQty": {"0.87654321"}}},
		{name: "eight-decimal price alone", ex: e, req: &NewOrderRequest{Symbol: currency.NewPair(currency.NEO, currency.BTC), Side: SideBuy, Type: OrderTypeLimit, Price: 0.87654321}, exp: url.Values{"symbol": {"NEOBTC"}, "side": {"BUY"}, "type": {"LIMIT"}, "price": {"0.87654321"}}},
		{name: "eight-decimal stop price alone", ex: e, req: &NewOrderRequest{Symbol: currency.NewPair(currency.NEO, currency.BTC), Side: SideSell, Type: OrderTypeStopLoss, StopPrice: 0.87654321}, exp: url.Values{"symbol": {"NEOBTC"}, "side": {"SELL"}, "type": {"STOP_LOSS"}, "stopPrice": {"0.87654321"}}},
		{name: "eight-decimal iceberg quantity alone", ex: e, req: &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeLimit, IcebergQuantity: 0.87654321}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "icebergQty": {"0.87654321"}}},
		{name: "ACK response type for a limit order alone", ex: e, req: &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeLimit, NewOrderResponseType: NewOrderResponseTypeAcknowledgement}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "newOrderRespType": {"ACK"}}},
		{name: "NONE self-trade prevention mode alone", ex: e, req: &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeMarket, SelfTradePreventionMode: SelfTradePreventionModeNone}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"MARKET"}, "selfTradePreventionMode": {"NONE"}}},
		{
			name: "negative values",
			ex:   e,
			req:  &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeStopLossLimit, Quantity: -0.04, QuoteOrderQuantity: -100, Price: -84000, StopPrice: -85000, IcebergQuantity: -0.01},
			exp:  url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"STOP_LOSS_LIMIT"}, "quantity": {"-0.04"}, "quoteOrderQty": {"-100"}, "price": {"-84000"}, "stopPrice": {"-85000"}, "icebergQty": {"-0.01"}},
		},
		{
			name: "values that are not numbers",
			ex:   e,
			req:  &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeStopLossLimit, Quantity: math.NaN(), QuoteOrderQuantity: math.NaN(), Price: math.NaN(), StopPrice: math.NaN(), IcebergQuantity: math.NaN()},
			exp:  url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"STOP_LOSS_LIMIT"}, "quantity": {"NaN"}, "quoteOrderQty": {"NaN"}, "price": {"NaN"}, "stopPrice": {"NaN"}, "icebergQty": {"NaN"}},
		},
		{name: "strategy ID above 32 bits alone", ex: e, req: &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeMarket, StrategyID: 4294967297}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"MARKET"}, "strategyId": {"4294967297"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := tc.ex.newOrderParams(tc.req)
			require.NoError(t, err, "newOrderParams must not error")
			assert.Equal(t, tc.exp, params, "newOrderParams should send each parameter set and leave out each one unset")
		})
	}
}

func TestCancelExistingOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CancelExistingOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CancelExistingOrder must reject a nil request")
	_, err = e.CancelExistingOrder(t.Context(), &CancelOrderRequest{OrderID: 28})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CancelExistingOrder must reject an empty pair")
	_, err = e.CancelExistingOrder(t.Context(), &CancelOrderRequest{Symbol: currency.NewBTCUSDT()})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CancelExistingOrder must reject a request without an order ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	for _, tc := range []struct {
		name string
		req  *CancelOrderRequest
		exp  *CancelOrderResponse
	}{
		{
			name: "by order ID",
			req: &CancelOrderRequest{
				Symbol:                currency.NewBTCUSDT(),
				OrderID:               28,
				OriginalClientOrderID: "myOrder1",
				NewClientOrderID:      "cancelMyOrder1",
				CancelRestrictions:    "ONLY_NEW",
			},
			exp: &CancelOrderResponse{
				Symbol:                     "BTCUSDT",
				OriginalClientOrderID:      "myOrder1",
				OrderID:                    28,
				OrderListID:                -1,
				ClientOrderID:              "cancelMyOrder1",
				TransactTime:               types.Time(time.UnixMilli(1791284811765)),
				Price:                      86168.13,
				OriginalQuantity:           0.01,
				Status:                     "CANCELED",
				TimeInForce:                "GTC",
				Type:                       "STOP_LOSS_LIMIT",
				Side:                       "SELL",
				SelfTradePreventionMode:    "EXPIRE_MAKER",
				IcebergQuantity:            0.002,
				StopPrice:                  85000,
				StrategyID:                 37463720,
				StrategyType:               1000000,
				TrailingDeltaInBasisPoints: 200,
				TrailingTime:               -1,
				PegPriceType:               "PRIMARY_PEG",
				PegOffsetType:              "PRICE_LEVEL",
				PegOffsetValue:             5,
				PeggedPrice:                86168.13,
			},
		},
		{
			name: "by client order ID",
			req:  &CancelOrderRequest{Symbol: currency.NewBTCUSDT(), OriginalClientOrderID: "sBI1KM6nNtOfj5tccZSKly"},
			exp: &CancelOrderResponse{
				Symbol:                  "BTCUSDT",
				OriginalClientOrderID:   "sBI1KM6nNtOfj5tccZSKly",
				OrderID:                 31,
				OrderListID:             -1,
				ClientOrderID:           "xFvtHGmPVkAJNdr8LjSq2C",
				TransactTime:            types.Time(time.UnixMilli(1791284811765)),
				Price:                   85990,
				OriginalQuantity:        0.005,
				ExecutedQuantity:        0.001,
				CumulativeQuoteQuantity: 85.99,
				Status:                  "CANCELED",
				TimeInForce:             "GTC",
				Type:                    "LIMIT",
				Side:                    "BUY",
				SelfTradePreventionMode: "DECREMENT",
				PreventedMatchID:        1,
				PreventedQuantity:       0.00058,
				UsedSOR:                 true,
				WorkingFloor:            "SOR",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.CancelExistingOrder(t.Context(), tc.req)
			require.NoError(t, err, "CancelExistingOrder must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "CancelExistingOrder should decode every field")
				return
			}
			assert.Equal(t, "CANCELED", result.Status, "CancelExistingOrder should cancel the order")
		})
	}
}

func TestCancelOneCancelsTheOtherOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CancelOneCancelsTheOtherOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CancelOneCancelsTheOtherOrder must reject a nil request")
	_, err = e.CancelOneCancelsTheOtherOrder(t.Context(), &CancelOrderListRequest{ListClientOrderID: "newderID"})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CancelOneCancelsTheOtherOrder must reject an empty pair")
	_, err = e.CancelOneCancelsTheOtherOrder(t.Context(), &CancelOrderListRequest{Symbol: currency.NewBTCUSDT()})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CancelOneCancelsTheOtherOrder must reject a request without an order list ID")

	testRequestFields(t, exactRequest{"signed DELETE sapi.test/api/v3/orderList?listClientOrderId=list-1&symbol=BTCUSDT", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.CancelOneCancelsTheOtherOrder(ctx, &CancelOrderListRequest{Symbol: currency.NewBTCUSDT(), ListClientOrderID: "list-1"})
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CancelOneCancelsTheOtherOrder(t.Context(), &CancelOrderListRequest{
		Symbol:            currency.NewPair(currency.LTC, currency.BTC),
		OrderListID:       1929,
		ListClientOrderID: "C3wyj4WVEktd7u9aVBRXcN",
		NewClientOrderID:  "cancelMyOrderList1",
	})
	require.NoError(t, err, "CancelOneCancelsTheOtherOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &OneCancelsTheOtherOrderResponse{
			OrderListID:       1929,
			ContingencyType:   "OCO",
			ListStatusType:    "ALL_DONE",
			ListOrderStatus:   "ALL_DONE",
			ListClientOrderID: "C3wyj4WVEktd7u9aVBRXcN",
			TransactionTime:   types.Time(time.UnixMilli(1791284811766)),
			Symbol:            "LTCBTC",
			Orders: []OrderListOrder{
				{
					Symbol:        "LTCBTC",
					OrderID:       2,
					ClientOrderID: "pO9ufTiFGg3nw2fOdgeOXa",
				},
				{
					Symbol:        "LTCBTC",
					OrderID:       3,
					ClientOrderID: "Kk7sqHb9J6mJWTMDVW7Vos",
				},
			},
			OrderReports: []OrderResponse{
				{
					Symbol:                     "LTCBTC",
					OriginalClientOrderID:      "pO9ufTiFGg3nw2fOdgeOXa",
					OrderID:                    2,
					OrderListID:                1929,
					ClientOrderID:              "unfWT8ig8i0uj6lPuYLez6",
					TransactTime:               types.Time(time.UnixMilli(1791284811766)),
					Price:                      0.0009,
					OriginalQuantity:           5,
					Status:                     "CANCELED",
					TimeInForce:                TimeInForceGoodTillCancel,
					Type:                       "STOP_LOSS_LIMIT",
					Side:                       "SELL",
					SelfTradePreventionMode:    "EXPIRE_MAKER",
					IcebergQuantity:            1,
					StopPrice:                  0.00095,
					StrategyID:                 2,
					StrategyType:               1000001,
					TrailingDeltaInBasisPoints: 100,
					TrailingTime:               -1,
				},
				{
					Symbol:                  "LTCBTC",
					OriginalClientOrderID:   "Kk7sqHb9J6mJWTMDVW7Vos",
					OrderID:                 3,
					OrderListID:             1929,
					ClientOrderID:           "unfWT8ig8i0uj6lPuYLez6",
					TransactTime:            types.Time(time.UnixMilli(1791284811766)),
					Price:                   0.0012,
					OriginalQuantity:        5,
					ExecutedQuantity:        1,
					CumulativeQuoteQuantity: 0.0012,
					Status:                  "CANCELED",
					TimeInForce:             TimeInForceGoodTillCancel,
					Type:                    "LIMIT_MAKER",
					Side:                    "SELL",
					SelfTradePreventionMode: "DECREMENT",
					PreventedMatchID:        2,
					PreventedQuantity:       1,
					PegPriceType:            "PRIMARY_PEG",
					PegOffsetType:           "PRICE_LEVEL",
					PegOffsetValue:          5,
					PeggedPrice:             0.0012,
				},
			},
		}
		assert.Equal(t, exp, result, "CancelOneCancelsTheOtherOrder should decode every field")
		return
	}
	assert.Equal(t, uint64(1929), result.OrderListID, "CancelOneCancelsTheOtherOrder should return the cancelled order list")
}

func TestCancelExistingOrderAndSendNewOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CancelExistingOrderAndSendNewOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CancelExistingOrderAndSendNewOrder must reject a nil request")
	req := &CancelReplaceOrderRequest{TimeInForce: TimeInForceGoodTillCancel}
	_, err = e.CancelExistingOrderAndSendNewOrder(t.Context(), req)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CancelExistingOrderAndSendNewOrder must reject an empty pair")
	req.Symbol = currency.NewBTCUSDT()
	_, err = e.CancelExistingOrderAndSendNewOrder(t.Context(), req)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "CancelExistingOrderAndSendNewOrder must reject an empty side")
	req.Side = SideBuy
	_, err = e.CancelExistingOrderAndSendNewOrder(t.Context(), req)
	require.ErrorIs(t, err, order.ErrTypeIsInvalid, "CancelExistingOrderAndSendNewOrder must reject an empty type")
	req.Type = OrderTypeLimit
	_, err = e.CancelExistingOrderAndSendNewOrder(t.Context(), req)
	require.ErrorIs(t, err, errCancelReplaceModeRequired, "CancelExistingOrderAndSendNewOrder must reject an empty cancel replace mode")
	req.CancelReplaceMode = "STOP_ON_FAILURE"
	_, err = e.CancelExistingOrderAndSendNewOrder(t.Context(), req)
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CancelExistingOrderAndSendNewOrder must reject a request without the order to cancel")

	t.Run("negative values", func(t *testing.T) {
		t.Parallel()
		ex, sent := newExactRequestsExchange(t, exactRequest{"signed POST sapi.test/api/v3/order/cancelReplace?cancelOrderId=9&cancelReplaceMode=STOP_ON_FAILURE&icebergQty=-0.01&price=-84000&quantity=-0.04&quoteOrderQty=-100&side=BUY&stopPrice=-85000&symbol=BTCUSDT&type=STOP_LOSS_LIMIT", `{"code":-1100,"msg":"Illegal characters found in a parameter."}`})
		_, err := ex.CancelExistingOrderAndSendNewOrder(t.Context(), &CancelReplaceOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeStopLossLimit, CancelReplaceMode: "STOP_ON_FAILURE", CancelOrderID: 9, Quantity: -0.04, QuoteOrderQuantity: -100, Price: -84000, StopPrice: -85000, IcebergQuantity: -0.01})
		assert.ErrorIs(t, err, errAPIResponse, "CancelExistingOrderAndSendNewOrder should return the refusal")
		assert.Equal(t, 1, sent(), "CancelExistingOrderAndSendNewOrder should send the values for Binance to refuse")
	})

	for _, tc := range []struct {
		name          string
		mode          CancelReplaceMode
		rateLimitMode OrderRateLimitExceededMode
		reply         string
		exp           *CancelAndReplaceResponse
	}{
		{
			name: "order cancelled but not replaced past the unfilled order limit", mode: CancelReplaceModeStopOnFailure, rateLimitMode: OrderRateLimitExceededModeCancelOnly,
			reply: `{"code":-2021,"msg":"Order cancel-replace partially failed.","data":{"cancelResult":"SUCCESS","newOrderResult":"FAILURE","cancelResponse":{"symbol":"BTCUSDT","orderId":9,"status":"CANCELED"},"newOrderResponse":{"code":-1015,"msg":"Too many new orders; current limit is 50 orders per 10 SECOND."}}}`,
			exp: &CancelAndReplaceResponse{
				CancelResult:     "SUCCESS",
				NewOrderResult:   "FAILURE",
				CancelResponse:   CancelReplaceCancelResponse{CancelOrderResponse: CancelOrderResponse{Symbol: "BTCUSDT", OrderID: 9, Status: "CANCELED"}},
				NewOrderResponse: CancelReplaceNewOrderResponse{Code: -1015, Message: "Too many new orders; current limit is 50 orders per 10 SECOND."},
			},
		},
		{
			name: "request refused past the unfilled order limit", mode: CancelReplaceModeAllowFailure,
			reply: `{"code":-1015,"msg":"Too many new orders; current limit is 50 orders per 10 SECOND."}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int64
			ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.WriteHeader(http.StatusTooManyRequests)
				_, err := w.Write([]byte(tc.reply))
				assert.NoError(t, err, "Write should not error")
			})
			resp, err := ex.CancelExistingOrderAndSendNewOrder(t.Context(), &CancelReplaceOrderRequest{
				Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeLimit, CancelReplaceMode: tc.mode, TimeInForce: TimeInForceGoodTillCancel,
				Quantity: 0.04, Price: 84000, CancelOrderID: 9, OrderRateLimitExceededMode: tc.rateLimitMode,
			})
			require.ErrorIs(t, err, errAPIResponse, "CancelExistingOrderAndSendNewOrder must return Binance's refusal")
			assert.Equal(t, tc.exp, resp, "CancelExistingOrderAndSendNewOrder should return the outcome of both halves when Binance gives it")
			assert.Equal(t, int64(1), requests.Load(), "CancelExistingOrderAndSendNewOrder should send one request whatever its modes")
		})
	}

	for _, tc := range []struct {
		name string
		req  *CancelReplaceOrderRequest
		exp  *CancelAndReplaceResponse
	}{
		{
			name: "limit order with every cancellation parameter",
			req: &CancelReplaceOrderRequest{
				Symbol:                      currency.NewBTCUSDT(),
				Side:                        SideBuy,
				Type:                        OrderTypeLimit,
				CancelReplaceMode:           "STOP_ON_FAILURE",
				TimeInForce:                 TimeInForceGoodTillCancel,
				Quantity:                    0.04,
				Price:                       84000,
				CancelNewClientOrderID:      "osxN3JXAtJvKvCqGeMWMVR",
				CancelOriginalClientOrderID: "DnLo3vTAQcjha43lAZhZ0y",
				CancelOrderID:               9,
				NewClientOrderID:            "wOceeeOzNORyLiQfw7jd8S",
				StrategyID:                  1,
				StrategyType:                1000000,
				IcebergQuantity:             0.01,
				NewOrderResponseType:        "FULL",
				SelfTradePreventionMode:     "EXPIRE_MAKER",
				CancelRestrictions:          "ONLY_NEW",
				OrderRateLimitExceededMode:  "CANCEL_ONLY",
			},
			exp: &CancelAndReplaceResponse{
				CancelResult:   "SUCCESS",
				NewOrderResult: "SUCCESS",
				CancelResponse: CancelReplaceCancelResponse{
					Symbol:                  "BTCUSDT",
					OriginalClientOrderID:   "DnLo3vTAQcjha43lAZhZ0y",
					OrderID:                 9,
					OrderListID:             -1,
					ClientOrderID:           "osxN3JXAtJvKvCqGeMWMVR",
					TransactTime:            types.Time(time.UnixMilli(1791284811765)),
					Price:                   83000,
					OriginalQuantity:        0.04,
					Status:                  "CANCELED",
					TimeInForce:             "GTC",
					Type:                    "LIMIT",
					Side:                    "BUY",
					SelfTradePreventionMode: "EXPIRE_MAKER",
					OrderConditionalFields: OrderConditionalFields{
						IcebergQuantity: 0.01,
						StrategyID:      1,
						StrategyType:    1000000,
					},
				},
				NewOrderResponse: CancelReplaceNewOrderResponse{
					Symbol:                  "BTCUSDT",
					OrderID:                 10,
					OrderListID:             -1,
					ClientOrderID:           "wOceeeOzNORyLiQfw7jd8S",
					TransactTime:            types.Time(time.UnixMilli(1791284811765)),
					Price:                   84000,
					OriginalQuantity:        0.04,
					Status:                  "NEW",
					TimeInForce:             "GTC",
					Type:                    "LIMIT",
					Side:                    "BUY",
					WorkingTime:             1791284811765,
					SelfTradePreventionMode: "EXPIRE_MAKER",
					Fills:                   []OrderFill{},
					OrderConditionalFields: OrderConditionalFields{
						IcebergQuantity: 0.01,
						StrategyID:      1,
						StrategyType:    1000000,
					},
				},
			},
		},
		{
			name: "pegged trailing stop limit order",
			req: &CancelReplaceOrderRequest{
				Symbol:                     currency.NewBTCUSDT(),
				Side:                       SideSell,
				Type:                       "STOP_LOSS_LIMIT",
				CancelReplaceMode:          "ALLOW_FAILURE",
				TimeInForce:                TimeInForceGoodTillCancel,
				Quantity:                   0.04,
				StopPrice:                  85000,
				TrailingDeltaInBasisPoints: 200,
				CancelOrderID:              10,
				NewOrderResponseType:       "RESULT",
				PegPriceType:               "PRIMARY_PEG",
				PegOffsetValue:             5,
				PegOffsetType:              "PRICE_LEVEL",
			},
			exp: &CancelAndReplaceResponse{
				CancelResult:   "SUCCESS",
				NewOrderResult: "SUCCESS",
				CancelResponse: CancelReplaceCancelResponse{
					Symbol:                  "BTCUSDT",
					OriginalClientOrderID:   "wOceeeOzNORyLiQfw7jd8S",
					OrderID:                 10,
					OrderListID:             -1,
					ClientOrderID:           "q5rJyJ7Ql1n6VztmYWbmnF",
					TransactTime:            types.Time(time.UnixMilli(1791284811765)),
					Price:                   85990,
					OriginalQuantity:        0.04,
					ExecutedQuantity:        0.001,
					CumulativeQuoteQuantity: 85.99,
					Status:                  "CANCELED",
					TimeInForce:             "GTC",
					Type:                    "LIMIT",
					Side:                    "BUY",
					SelfTradePreventionMode: "DECREMENT",
					OrderConditionalFields: OrderConditionalFields{
						PreventedMatchID:  1,
						PreventedQuantity: 0.00058,
						UsedSOR:           true,
						WorkingFloor:      "SOR",
					},
				},
				NewOrderResponse: CancelReplaceNewOrderResponse{
					Symbol:                  "BTCUSDT",
					OrderID:                 11,
					OrderListID:             -1,
					ClientOrderID:           "Rq3xvEJgCWrhxyHmmCp7I2",
					TransactTime:            types.Time(time.UnixMilli(1791284811765)),
					Price:                   86168.13,
					OriginalQuantity:        0.04,
					Status:                  "NEW",
					TimeInForce:             "GTC",
					Type:                    "STOP_LOSS_LIMIT",
					Side:                    "SELL",
					WorkingTime:             -1,
					SelfTradePreventionMode: "EXPIRE_MAKER",
					OrderConditionalFields: OrderConditionalFields{
						StopPrice:                  85000,
						TrailingDeltaInBasisPoints: 200,
						TrailingTime:               -1,
						PegPriceType:               "PRIMARY_PEG",
						PegOffsetType:              "PRICE_LEVEL",
						PegOffsetValue:             5,
						PeggedPrice:                86168.13,
					},
				},
			},
		},
		{
			name: "market order by quote quantity",
			req: &CancelReplaceOrderRequest{
				Symbol:                      currency.NewBTCUSDT(),
				Side:                        SideBuy,
				Type:                        OrderTypeMarket,
				CancelReplaceMode:           "STOP_ON_FAILURE",
				QuoteOrderQuantity:          100,
				CancelOriginalClientOrderID: "DnLo3vTAQcjha43lAZhZ0y",
			},
			exp: &CancelAndReplaceResponse{
				CancelResult:   "SUCCESS",
				NewOrderResult: "SUCCESS",
				CancelResponse: CancelReplaceCancelResponse{
					Symbol:                  "BTCUSDT",
					OriginalClientOrderID:   "DnLo3vTAQcjha43lAZhZ0y",
					OrderID:                 12,
					OrderListID:             -1,
					ClientOrderID:           "Gv3LmZbmuxWxTDpYvYNBxQ",
					TransactTime:            types.Time(time.UnixMilli(1791284811765)),
					Price:                   86168.13,
					OriginalQuantity:        0.04,
					Status:                  "CANCELED",
					TimeInForce:             "GTC",
					Type:                    "STOP_LOSS_LIMIT",
					Side:                    "SELL",
					SelfTradePreventionMode: "EXPIRE_MAKER",
					OrderConditionalFields: OrderConditionalFields{
						IcebergQuantity:            0.002,
						StopPrice:                  85000,
						TrailingDeltaInBasisPoints: 200,
						TrailingTime:               -1,
						PegPriceType:               "PRIMARY_PEG",
						PegOffsetType:              "PRICE_LEVEL",
						PegOffsetValue:             5,
						PeggedPrice:                86168.13,
					},
				},
				NewOrderResponse: CancelReplaceNewOrderResponse{
					Symbol:                     "BTCUSDT",
					OrderID:                    13,
					OrderListID:                -1,
					ClientOrderID:              "kXbYrb3mWVHjcRqTdW1Lw2",
					TransactTime:               types.Time(time.UnixMilli(1791284811765)),
					OriginalQuantity:           0.00116,
					ExecutedQuantity:           0.00058,
					OriginalQuoteOrderQuantity: 100,
					CumulativeQuoteQuantity:    49.9775154,
					Status:                     "EXPIRED",
					TimeInForce:                "GTC",
					Type:                       "MARKET",
					Side:                       "BUY",
					WorkingTime:                1791284811765,
					SelfTradePreventionMode:    "DECREMENT",
					Fills: []OrderFill{
						{
							Price:           86168.14,
							Quantity:        0.00058,
							Commission:      0.00000058,
							CommissionAsset: currency.BTC,
							TradeID:         6739441154,
						},
					},
					OrderConditionalFields: OrderConditionalFields{
						PreventedMatchID:  1,
						PreventedQuantity: 0.00058,
						ExpiryReason:      "INSUFFICIENT_LIQUIDITY",
					},
				},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
			result, err := e.CancelExistingOrderAndSendNewOrder(t.Context(), tc.req)
			require.NoError(t, err, "CancelExistingOrderAndSendNewOrder must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "CancelExistingOrderAndSendNewOrder should decode every field")
				return
			}
			assert.Equal(t, "SUCCESS", result.CancelResult, "CancelExistingOrderAndSendNewOrder should cancel the order")
		})
	}

	for _, tc := range []struct {
		name       string
		statusCode int
		body       string
		code       int64
		exp        *CancelAndReplaceResponse
	}{
		{
			name:       "cancellation failed and new order placed",
			statusCode: http.StatusConflict,
			body:       `{"code":-2021,"msg":"Order cancel-replace partially failed.","data":{"cancelResult":"FAILURE","newOrderResult":"SUCCESS","cancelResponse":{"code":-2011,"msg":"Unknown order sent."},"newOrderResponse":{"symbol":"BTCUSDT","orderId":11,"orderListId":-1,"clientOrderId":"pfojJMg6IMNDKuJqDxvoxN","transactTime":1648540168818}}}`,
			code:       -2021,
			exp: &CancelAndReplaceResponse{
				CancelResult:     "FAILURE",
				NewOrderResult:   "SUCCESS",
				CancelResponse:   CancelReplaceCancelResponse{Code: -2011, Message: "Unknown order sent."},
				NewOrderResponse: CancelReplaceNewOrderResponse{Symbol: "BTCUSDT", OrderID: 11, OrderListID: -1, ClientOrderID: "pfojJMg6IMNDKuJqDxvoxN", TransactTime: types.Time(time.UnixMilli(1648540168818))},
			},
		},
		{
			name:       "cancellation failed and new order not attempted",
			statusCode: http.StatusBadRequest,
			body:       `{"code":-2022,"msg":"Order cancel-replace failed.","data":{"cancelResult":"FAILURE","newOrderResult":"NOT_ATTEMPTED","cancelResponse":{"code":-2011,"msg":"Unknown order sent."},"newOrderResponse":null}}`,
			code:       -2022,
			exp: &CancelAndReplaceResponse{
				CancelResult:   "FAILURE",
				NewOrderResult: "NOT_ATTEMPTED",
				CancelResponse: CancelReplaceCancelResponse{Code: -2011, Message: "Unknown order sent."},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.statusCode)
				_, err := w.Write([]byte(tc.body))
				assert.NoError(t, err, "Write should not error")
			})
			result, err := ex.CancelExistingOrderAndSendNewOrder(t.Context(), &CancelReplaceOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeMarket, CancelReplaceMode: "ALLOW_FAILURE", CancelOrderID: 1, Quantity: 1})
			require.ErrorIs(t, err, errAPIResponse, "CancelExistingOrderAndSendNewOrder must return the API's error")
			var apiErr *APIError
			require.ErrorAs(t, err, &apiErr, "CancelExistingOrderAndSendNewOrder must return an APIError")
			assert.Equal(t, tc.code, apiErr.Code, "CancelExistingOrderAndSendNewOrder should return the API's error code")
			assert.Equal(t, tc.exp, result, "CancelExistingOrderAndSendNewOrder should return the outcome of both halves")
		})
	}
}

func TestCancelReplaceOutcome(t *testing.T) {
	t.Parallel()
	resp := &CancelAndReplaceResponse{CancelResult: "SUCCESS"}
	got, err := cancelReplaceOutcome(resp, nil)
	require.NoError(t, err, "cancelReplaceOutcome must not error without an error")
	assert.Same(t, resp, got, "cancelReplaceOutcome should return the reply without an error")

	got, err = cancelReplaceOutcome[CancelAndReplaceResponse](nil, request.ErrBadStatus)
	assert.ErrorIs(t, err, request.ErrBadStatus, "cancelReplaceOutcome should return an error that is not Binance's")
	assert.Nil(t, got, "cancelReplaceOutcome should return no outcome for an error that is not Binance's")

	got, err = cancelReplaceOutcome[CancelAndReplaceResponse](nil, &APIError{Code: -1013, Message: "Invalid quantity."})
	assert.ErrorIs(t, err, errAPIResponse, "cancelReplaceOutcome should return an error without data")
	assert.Nil(t, got, "cancelReplaceOutcome should return no outcome for an error without data")

	got, err = cancelReplaceOutcome[CancelAndReplaceResponse](nil, &APIError{Code: -2022, Message: "Order cancel-replace failed.", Data: json.RawMessage(`{"cancelResult":"FAILURE","newOrderResult":"NOT_ATTEMPTED"}`)})
	assert.ErrorIs(t, err, errAPIResponse, "cancelReplaceOutcome should return the error with its data")
	assert.Equal(t, &CancelAndReplaceResponse{CancelResult: "FAILURE", NewOrderResult: "NOT_ATTEMPTED"}, got, "cancelReplaceOutcome should decode the outcome from the data")

	refused, err := cancelReplaceOutcome[WebsocketCancelReplaceOrderResponse](nil, &APIError{Code: -2022, Message: "Order cancel-replace failed.", Data: json.RawMessage(`{"cancelResult":"FAILURE","newOrderResult":"NOT_ATTEMPTED","cancelResponse":{"code":-2011,"msg":"Unknown order sent."},"newOrderResponse":null}`)})
	assert.ErrorIs(t, err, errAPIResponse, "cancelReplaceOutcome should return the WebSocket API's error with its data")
	assert.Equal(t, &WebsocketCancelReplaceOrderResponse{
		CancelResult: "FAILURE", NewOrderResult: "NOT_ATTEMPTED", CancelResponse: WebsocketCancelReplaceCancelResponse{Code: -2011, Message: "Unknown order sent."},
	}, refused, "cancelReplaceOutcome should decode why the WebSocket API refused the cancellation")

	got, err = cancelReplaceOutcome[CancelAndReplaceResponse](nil, &APIError{Code: -2022, Data: json.RawMessage(`[1]`)})
	assert.ErrorIs(t, err, errAPIResponse, "cancelReplaceOutcome should return the API's error when the data does not decode")
	assert.ErrorContains(t, err, "error decoding cancel-replace outcome", "cancelReplaceOutcome should report the data that does not decode")
	assert.Nil(t, got, "cancelReplaceOutcome should return no outcome when the data does not decode")
}

func TestAPIErrorError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  *APIError
		exp  string
	}{
		{"mapped code", &APIError{Code: -2013, Message: "Order does not exist."}, "API error response: order not found: code -2013 msg Order does not exist."},
		{"mapped unauthorised code", &APIError{Code: -1002, Message: "You are not authorized to execute this request."}, "API error response: authenticated request failed: code -1002 msg You are not authorized to execute this request."},
		{"mapped invalid symbol code", &APIError{Code: -1121, Message: "Invalid symbol."}, "API error response: pair not found: code -1121 msg Invalid symbol."},
		{"unmapped code", &APIError{Code: -1100, Message: "Illegal characters found in parameter 'symbols'."}, "API error response: code -1100 msg Illegal characters found in parameter 'symbols'."},
		{"unmapped code with data", &APIError{Code: -1003, Message: "Way too much request weight used.", Data: json.RawMessage(`{"retryAfter":1659146400000}`)}, `API error response: code -1003 msg Way too much request weight used. data {"retryAfter":1659146400000}`},
		{"mapped code with data", &APIError{Code: -2013, Message: "Order does not exist.", Data: json.RawMessage(`{"cancelResult":"FAILURE","newOrderResult":"NOT_ATTEMPTED"}`)}, `API error response: order not found: code -2013 msg Order does not exist. data {"cancelResult":"FAILURE","newOrderResult":"NOT_ATTEMPTED"}`},
		{"mapped invalid symbol code with data", &APIError{Code: -1121, Message: "Invalid symbol.", Data: json.RawMessage(`{"symbol":"MOONUSDT"}`)}, `API error response: pair not found: code -1121 msg Invalid symbol. data {"symbol":"MOONUSDT"}`},
		{"mapped invalid symbol code with array data", &APIError{Code: -1121, Message: "Invalid symbol.", Data: json.RawMessage(`[1,2]`)}, `API error response: pair not found: code -1121 msg Invalid symbol. data [1,2]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, tc.err.Error(), "Error should name the mapped error, code and message, and the data when there is any")
		})
	}
}

func TestAPIErrorUnwrap(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		err     *APIError
		exp     []error
		notErrs []error
	}{
		{"unauthorised", &APIError{Code: -1002, Message: "You are not authorized to execute this request."}, []error{errAPIResponse, request.ErrAuthRequestFailed}, []error{currency.ErrPairNotFound, order.ErrOrderNotFound}},
		{"invalid symbol", &APIError{Code: -1121, Message: "Invalid symbol."}, []error{errAPIResponse, currency.ErrPairNotFound}, []error{request.ErrAuthRequestFailed, order.ErrOrderNotFound}},
		{"unknown order", &APIError{Code: -2013, Message: "Order does not exist."}, []error{errAPIResponse, order.ErrOrderNotFound}, []error{request.ErrAuthRequestFailed, currency.ErrPairNotFound}},
		{"unmapped code", &APIError{Code: -1100, Message: "Illegal characters found in parameter 'symbols'."}, []error{errAPIResponse}, []error{request.ErrAuthRequestFailed, currency.ErrPairNotFound, order.ErrOrderNotFound}},
		{"unmapped code with data", &APIError{Code: -1003, Message: "Way too much request weight used.", Data: json.RawMessage(`{"retryAfter":1659146400000}`)}, []error{errAPIResponse}, []error{request.ErrAuthRequestFailed, currency.ErrPairNotFound, order.ErrOrderNotFound}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, tc.err.Unwrap(), "Unwrap should return errAPIResponse and the error the code maps to")
			for _, want := range tc.exp {
				assert.ErrorIs(t, tc.err, want, "APIError should match errAPIResponse and the error its code maps to")
			}
			for _, unwanted := range tc.notErrs {
				assert.NotErrorIs(t, tc.err, unwanted, "APIError should not match an error another code maps to")
			}
		})
	}
}

func TestNewOneCancelsTheOtherOrderList(t *testing.T) {
	t.Parallel()
	_, err := e.NewOneCancelsTheOtherOrderList(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "NewOneCancelsTheOtherOrderList must reject a nil request")
	req := &OneCancelsTheOtherOrderListRequest{Above: OneCancelsTheOtherOrderListLeg{TimeInForce: TimeInForceGoodTillCancel}}
	_, err = e.NewOneCancelsTheOtherOrderList(t.Context(), req)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "NewOneCancelsTheOtherOrderList must reject an empty pair")
	req.Symbol = currency.NewPair(currency.LTC, currency.BTC)
	_, err = e.NewOneCancelsTheOtherOrderList(t.Context(), req)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "NewOneCancelsTheOtherOrderList must reject an empty side")
	req.Side = SideSell
	_, err = e.NewOneCancelsTheOtherOrderList(t.Context(), req)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "NewOneCancelsTheOtherOrderList must reject a zero quantity")
	req.Quantity = 1
	_, err = e.NewOneCancelsTheOtherOrderList(t.Context(), req)
	require.ErrorIs(t, err, order.ErrTypeIsInvalid, "NewOneCancelsTheOtherOrderList must reject empty types")
	req.Below.Type = "STOP_LOSS"
	_, err = e.NewOneCancelsTheOtherOrderList(t.Context(), req)
	require.ErrorIs(t, err, order.ErrTypeIsInvalid, "NewOneCancelsTheOtherOrderList must reject an empty above type")
	req.Above.Type, req.Below.Type = "LIMIT_MAKER", ""
	_, err = e.NewOneCancelsTheOtherOrderList(t.Context(), req)
	require.ErrorIs(t, err, order.ErrTypeIsInvalid, "NewOneCancelsTheOtherOrderList must reject an empty below type")

	testRequestFields(t, exactRequest{"signed POST sapi.test/api/v3/orderList/oco?aboveStopPrice=80000&aboveTrailingDelta=100&aboveType=STOP_LOSS&belowPegOffsetType=PRICE_LEVEL&belowPegOffsetValue=5&belowPegPriceType=PRIMARY_PEG&belowType=LIMIT_MAKER&quantity=0.01&side=BUY&symbol=BTCUSDT", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.NewOneCancelsTheOtherOrderList(ctx, &OneCancelsTheOtherOrderListRequest{
			Symbol: currency.NewBTCUSDT(), Side: SideBuy, Quantity: 0.01,
			Above: OneCancelsTheOtherOrderListLeg{Type: "STOP_LOSS", StopPrice: 80000, TrailingDeltaInBasisPoints: 100},
			Below: OneCancelsTheOtherOrderListLeg{Type: "LIMIT_MAKER", PegPriceType: "PRIMARY_PEG", PegOffsetType: "PRICE_LEVEL", PegOffsetValue: 5},
		})
	})
	testRequestFields(t, exactRequest{"signed POST sapi.test/api/v3/orderList/oco?abovePrice=90000&aboveStrategyId=1&aboveType=LIMIT_MAKER&belowStopPrice=80000&belowStrategyType=1000000&belowType=STOP_LOSS&quantity=0.01&side=SELL&symbol=BTCUSDT", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.NewOneCancelsTheOtherOrderList(ctx, &OneCancelsTheOtherOrderListRequest{
			Symbol: currency.NewBTCUSDT(), Side: SideSell, Quantity: 0.01,
			Above: OneCancelsTheOtherOrderListLeg{Type: "LIMIT_MAKER", Price: 90000, StrategyID: 1},
			Below: OneCancelsTheOtherOrderListLeg{Type: "STOP_LOSS", StopPrice: 80000, StrategyType: 1000000},
		})
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.NewOneCancelsTheOtherOrderList(t.Context(), &OneCancelsTheOtherOrderListRequest{
		Symbol:            currency.NewPair(currency.LTC, currency.BTC),
		ListClientOrderID: "lH1YDkuQKWiXVXHPSKYEIp",
		Side:              SideSell,
		Quantity:          5,
		Above: OneCancelsTheOtherOrderListLeg{
			Type:           "LIMIT_MAKER",
			ClientOrderID:  "44nZvqpemY7sVYgPYbvPih",
			Price:          0.0012,
			StrategyID:     1,
			StrategyType:   1000000,
			PegPriceType:   "PRIMARY_PEG",
			PegOffsetType:  "PRICE_LEVEL",
			PegOffsetValue: 5,
		},
		Below: OneCancelsTheOtherOrderListLeg{
			Type:                       "STOP_LOSS_LIMIT",
			ClientOrderID:              "NuMp0nVYnciDiFmVqfpBqK",
			IcebergQuantity:            1,
			Price:                      0.0009,
			StopPrice:                  0.00095,
			TrailingDeltaInBasisPoints: 100,
			TimeInForce:                TimeInForceGoodTillCancel,
			StrategyID:                 2,
			StrategyType:               1000001,
		},
		NewOrderResponseType:    "FULL",
		SelfTradePreventionMode: "EXPIRE_MAKER",
	})
	require.NoError(t, err, "NewOneCancelsTheOtherOrderList must not error")
	if mockTests && !e.HTTPRecording {
		exp := &OneCancelsTheOtherOrderResponse{
			OrderListID:       1,
			ContingencyType:   "OCO",
			ListStatusType:    "EXEC_STARTED",
			ListOrderStatus:   "EXECUTING",
			ListClientOrderID: "lH1YDkuQKWiXVXHPSKYEIp",
			TransactionTime:   types.Time(time.UnixMilli(1791284811009)),
			Symbol:            "LTCBTC",
			Orders: []OrderListOrder{
				{
					Symbol:        "LTCBTC",
					OrderID:       10,
					ClientOrderID: "NuMp0nVYnciDiFmVqfpBqK",
				},
				{
					Symbol:        "LTCBTC",
					OrderID:       11,
					ClientOrderID: "44nZvqpemY7sVYgPYbvPih",
				},
			},
			OrderReports: []OrderResponse{
				{
					Symbol:                     "LTCBTC",
					OrderID:                    10,
					OrderListID:                1,
					ClientOrderID:              "NuMp0nVYnciDiFmVqfpBqK",
					TransactTime:               types.Time(time.UnixMilli(1791284811009)),
					Price:                      0.0009,
					OriginalQuantity:           5,
					Status:                     "NEW",
					TimeInForce:                TimeInForceGoodTillCancel,
					Type:                       "STOP_LOSS_LIMIT",
					Side:                       "SELL",
					WorkingTime:                -1,
					SelfTradePreventionMode:    "EXPIRE_MAKER",
					Fills:                      []OrderFill{},
					IcebergQuantity:            1,
					StopPrice:                  0.00095,
					StrategyID:                 2,
					StrategyType:               1000001,
					TrailingDeltaInBasisPoints: 100,
					TrailingTime:               -1,
				},
				{
					Symbol:                  "LTCBTC",
					OrderID:                 11,
					OrderListID:             1,
					ClientOrderID:           "44nZvqpemY7sVYgPYbvPih",
					TransactTime:            types.Time(time.UnixMilli(1791284811009)),
					Price:                   0.0012,
					OriginalQuantity:        5,
					Status:                  "NEW",
					TimeInForce:             TimeInForceGoodTillCancel,
					Type:                    "LIMIT_MAKER",
					Side:                    "SELL",
					WorkingTime:             1791284811009,
					SelfTradePreventionMode: "EXPIRE_MAKER",
					Fills:                   []OrderFill{},
					StrategyID:              1,
					StrategyType:            1000000,
					PegPriceType:            "PRIMARY_PEG",
					PegOffsetType:           "PRICE_LEVEL",
					PegOffsetValue:          5,
					PeggedPrice:             0.0012,
				},
			},
		}
		assert.Equal(t, exp, result, "NewOneCancelsTheOtherOrderList should decode every field")
		return
	}
	assert.Len(t, result.Orders, 2, "NewOneCancelsTheOtherOrderList should return both orders")
}

func TestSetOneCancelsTheOtherLegParams(t *testing.T) {
	t.Parallel()
	for _, leg := range []string{"above", "below"} {
		for _, tc := range []struct {
			name    string
			iceberg float64
			exp     string
		}{
			{name: "fractional iceberg quantity", iceberg: 0.5, exp: "0.5"},
			{name: "iceberg quantity with four decimal places", iceberg: 0.0001, exp: "0.0001"},
			{name: "iceberg quantity with five decimal places", iceberg: 0.00013, exp: "0.00013"},
			{name: "iceberg quantity with eight decimal places", iceberg: 0.00000001, exp: "0.00000001"},
			{name: "iceberg quantity with nine decimal places", iceberg: 0.000000001, exp: "0.000000001"},
			{name: "iceberg quantity with nine significant digits", iceberg: 1.23456789, exp: "1.23456789"},
			{name: "iceberg quantity with ten significant digits", iceberg: 12345.12345, exp: "12345.12345"},
			{name: "whole iceberg quantity", iceberg: 2, exp: "2"},
			{name: "whole iceberg quantity ending in zero", iceberg: 10, exp: "10"},
			{name: "no iceberg quantity", iceberg: 0},
		} {
			t.Run(leg+" leg "+tc.name, func(t *testing.T) {
				t.Parallel()
				params := url.Values{}
				setOneCancelsTheOtherLegParams(params, leg, &OneCancelsTheOtherOrderListLeg{Type: "STOP_LOSS_LIMIT", IcebergQuantity: tc.iceberg, TimeInForce: TimeInForceGoodTillCancel})
				assert.Equal(t, tc.exp, params.Get(leg+"IcebergQty"), "the iceberg quantity should be sent as a plain decimal")
				assert.Equal(t, tc.exp != "", params.Has(leg+"IcebergQty"), "the iceberg quantity should be sent only when set")
			})
		}
		for _, tc := range []struct {
			name                      string
			price, stopPrice, iceberg float64
			exp                       url.Values
		}{
			{name: "negative values", price: -69000, stopPrice: -70000, iceberg: -0.5, exp: url.Values{leg + "Price": {"-69000"}, leg + "StopPrice": {"-70000"}, leg + "IcebergQty": {"-0.5"}}},
			{name: "a price that is not a number", price: math.NaN(), exp: url.Values{leg + "Price": {"NaN"}}},
			{name: "a stop price that is not a number", stopPrice: math.NaN(), exp: url.Values{leg + "StopPrice": {"NaN"}}},
			{name: "an iceberg quantity that is not a number", iceberg: math.NaN(), exp: url.Values{leg + "IcebergQty": {"NaN"}}},
		} {
			t.Run(leg+" leg with "+tc.name, func(t *testing.T) {
				t.Parallel()
				tc.exp.Set(leg+"Type", "STOP_LOSS_LIMIT")
				params := url.Values{}
				setOneCancelsTheOtherLegParams(params, leg, &OneCancelsTheOtherOrderListLeg{Type: "STOP_LOSS_LIMIT", Price: tc.price, StopPrice: tc.stopPrice, IcebergQuantity: tc.iceberg})
				assert.Equal(t, tc.exp, params, "each value set should be sent under the leg's name for Binance to refuse")
			})
		}
	}
}

func TestNewOrderTest(t *testing.T) {
	t.Parallel()
	_, err := e.NewOrderTest(t.Context(), nil, false)
	require.ErrorIs(t, err, common.ErrNilPointer, "NewOrderTest must reject a nil request")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.NewOrderTest(t.Context(), &NewOrderRequest{
		Symbol:      currency.NewPair(currency.LTC, currency.BTC),
		Side:        SideBuy,
		Type:        OrderTypeLimit,
		Price:       0.0025,
		Quantity:    100000,
		TimeInForce: TimeInForceGoodTillCancel,
	}, false)
	require.NoError(t, err, "NewOrderTest must not error")
	assert.Equal(t, &OrderTestResponse{}, result, "NewOrderTest should return no commission rates unless they are requested")

	result, err = e.NewOrderTest(t.Context(), &NewOrderRequest{
		Symbol:             currency.NewPair(currency.LTC, currency.BTC),
		Side:               SideSell,
		Type:               OrderTypeMarket,
		QuoteOrderQuantity: 10,
	}, true)
	require.NoError(t, err, "NewOrderTest must not error")
	if mockTests && !e.HTTPRecording {
		exp := &OrderTestResponse{
			StandardCommissionForOrder: OrderCommissionRates{
				Maker: 0.00000112,
				Taker: 0.00000114,
			},
			SpecialCommissionForOrder: OrderCommissionRates{
				Maker: 0.05,
				Taker: 0.06,
			},
			TaxCommissionForOrder: OrderCommissionRates{
				Maker: 0.00000112,
				Taker: 0.00000114,
			},
			Discount: CommissionDiscount{
				EnabledForAccount: true,
				EnabledForSymbol:  true,
				DiscountAsset:     currency.BNB,
				Discount:          0.25,
			},
		}
		assert.Equal(t, exp, result, "NewOrderTest should decode every field")
		return
	}
	assert.NotZero(t, result.StandardCommissionForOrder, "NewOrderTest should return the commission rates")
}

func TestNewOrderUsingSOR(t *testing.T) {
	t.Parallel()
	_, err := e.NewOrderUsingSOR(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "NewOrderUsingSOR must reject a nil request")
	req := &SOROrderRequest{TimeInForce: TimeInForceGoodTillCancel}
	_, err = e.NewOrderUsingSOR(t.Context(), req)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "NewOrderUsingSOR must reject an empty pair")
	req.Symbol = currency.NewBTCUSDT()
	_, err = e.NewOrderUsingSOR(t.Context(), req)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "NewOrderUsingSOR must reject an empty side")
	req.Side = SideSell
	_, err = e.NewOrderUsingSOR(t.Context(), req)
	require.ErrorIs(t, err, order.ErrTypeIsInvalid, "NewOrderUsingSOR must reject an empty type")
	req.Type = OrderTypeLimit
	_, err = e.NewOrderUsingSOR(t.Context(), req)
	require.ErrorIs(t, err, order.ErrAmountIsInvalid, "NewOrderUsingSOR must reject a zero quantity")

	for _, tc := range []struct {
		name  string
		req   *SOROrderRequest
		exp   *SOROrderResponse
		reply string
	}{
		{
			name: "limit order",
			req: &SOROrderRequest{
				Symbol:                  currency.NewBTCUSDT(),
				Side:                    SideBuy,
				Type:                    OrderTypeLimit,
				TimeInForce:             TimeInForceGoodTillCancel,
				Quantity:                0.5,
				Price:                   86200,
				NewClientOrderID:        "sBI1KM6nNtOfj5tccZSKly",
				StrategyID:              1,
				StrategyType:            1000000,
				IcebergQuantity:         0.1,
				NewOrderResponseType:    "FULL",
				SelfTradePreventionMode: "EXPIRE_MAKER",
			},
			exp: &SOROrderResponse{
				Symbol:                  "BTCUSDT",
				OrderID:                 2,
				OrderListID:             -1,
				ClientOrderID:           "sBI1KM6nNtOfj5tccZSKly",
				TransactTime:            types.Time(time.UnixMilli(1791284811009)),
				Price:                   86200,
				OriginalQuantity:        0.5,
				ExecutedQuantity:        0.5,
				CumulativeQuoteQuantity: 43084.07,
				Status:                  "FILLED",
				TimeInForce:             "GTC",
				Type:                    "LIMIT",
				Side:                    "BUY",
				WorkingTime:             1791284811009,
				Fills: []SORFill{
					{
						MatchType:       "ONE_PARTY_TRADE_REPORT",
						Price:           86168.14,
						Quantity:        0.4,
						Commission:      0.0004,
						CommissionAsset: currency.BTC,
						TradeID:         -1,
						AllocationID:    7,
					},
					{
						MatchType:       "ONE_PARTY_TRADE_REPORT",
						Price:           86168.14,
						Quantity:        0.1,
						Commission:      0.0001,
						CommissionAsset: currency.BTC,
						TradeID:         -1,
						AllocationID:    8,
					},
				},
				SelfTradePreventionMode: "EXPIRE_MAKER",
				IcebergQuantity:         0.1,
				StrategyID:              37463720,
				StrategyType:            1000000,
				UsedSOR:                 true,
				WorkingFloor:            "SOR",
			},
		},
		{
			name: "market order",
			req:  &SOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, Type: OrderTypeMarket, Quantity: 0.2, NewOrderResponseType: "RESULT"},
			exp: &SOROrderResponse{
				Symbol:                  "BTCUSDT",
				OrderID:                 3,
				OrderListID:             -1,
				ClientOrderID:           "H8pYXhQnHg7bQwB7ZGlvKA",
				TransactTime:            types.Time(time.UnixMilli(1791284811009)),
				OriginalQuantity:        0.2,
				ExecutedQuantity:        0.19942,
				CumulativeQuoteQuantity: 17183.648956,
				Status:                  "EXPIRED",
				TimeInForce:             "GTC",
				Type:                    "MARKET",
				Side:                    "SELL",
				WorkingTime:             1791284811009,
				SelfTradePreventionMode: "DECREMENT",
				PreventedMatchID:        1,
				PreventedQuantity:       0.00058,
				UsedSOR:                 true,
				WorkingFloor:            "SOR",
				ExpiryReason:            "INSUFFICIENT_LIQUIDITY",
			},
		},
		{
			name: "order expired by self-trade prevention",
			req: &SOROrderRequest{
				Symbol:                  currency.NewBTCUSDT(),
				Side:                    SideBuy,
				Type:                    OrderTypeLimit,
				TimeInForce:             TimeInForceGoodTillCancel,
				Quantity:                0.5,
				Price:                   31000,
				NewClientOrderID:        "gct-sor-stp",
				NewOrderResponseType:    "FULL",
				SelfTradePreventionMode: "EXPIRE_TAKER",
			},
			exp: &SOROrderResponse{
				Symbol:                  "BTCUSDT",
				OrderID:                 4,
				OrderListID:             -1,
				ClientOrderID:           "gct-sor-stp",
				TransactTime:            types.Time(time.UnixMilli(1689149087774)),
				Price:                   31000,
				OriginalQuantity:        0.5,
				Status:                  "EXPIRED_IN_MATCH",
				TimeInForce:             "GTC",
				Type:                    "LIMIT",
				Side:                    "BUY",
				WorkingTime:             1689149087774,
				Fills:                   []SORFill{},
				SelfTradePreventionMode: "EXPIRE_TAKER",
				TradeGroupID:            1,
				PreventedMatches:        []OrderPreventedMatch{{PreventedMatchID: 1, MakerSymbol: "BTCUSDC", MakerOrderID: 3, Price: 28000, TakerPreventedQuantity: 0.5}},
				PreventedQuantity:       0.5,
				UsedSOR:                 true,
				WorkingFloor:            "SOR",
			},
			reply: `{"symbol":"BTCUSDT","orderId":4,"orderListId":-1,"clientOrderId":"gct-sor-stp","transactTime":1689149087774,"price":"31000.00000000","origQty":"0.50000000","executedQty":"0.00000000","origQuoteOrderQty":"0.000000","cummulativeQuoteQty":"0.00000000","status":"EXPIRED_IN_MATCH","timeInForce":"GTC","type":"LIMIT","side":"BUY","workingTime":1689149087774,"fills":[],"preventedMatches":[{"preventedMatchId":1,"makerSymbol":"BTCUSDC","makerOrderId":3,"price":"28000.00000000","takerPreventedQuantity":"0.50000000"}],"workingFloor":"SOR","selfTradePreventionMode":"EXPIRE_TAKER","tradeGroupId":1,"preventedQuantity":"0.50000000","usedSor":true}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := e
			if tc.reply == "" {
				sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
			} else {
				// A live STP expiry would require a matching resting order
				ex = newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
					_, err := w.Write([]byte(tc.reply))
					assert.NoError(t, err, "Write should not error")
				})
			}
			result, err := ex.NewOrderUsingSOR(t.Context(), tc.req)
			require.NoError(t, err, "NewOrderUsingSOR must not error")
			if tc.reply != "" || mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "NewOrderUsingSOR should decode every field")
				return
			}
			assert.True(t, result.UsedSOR, "NewOrderUsingSOR should use smart order routing")
		})
	}
	t.Run("sends one order", func(t *testing.T) {
		t.Parallel()
		ctx, ex := newVenueStepsExchange(t, false, venueStep{"POST api.test/api/v3/sor/order?quantity=0.5&side=BUY&symbol=BTCUSDT&type=MARKET", spotOrderRate, `{"orderId":2}`})
		_, err := ex.NewOrderUsingSOR(ctx, &SOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: "BUY", Type: "MARKET", Quantity: 0.5})
		assert.NoError(t, err, "NewOrderUsingSOR should not error")
	})
}

func TestNewOrderUsingSORTest(t *testing.T) {
	t.Parallel()
	_, err := e.NewOrderUsingSORTest(t.Context(), nil, false)
	require.ErrorIs(t, err, common.ErrNilPointer, "NewOrderUsingSORTest must reject a nil request")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	req := &SOROrderRequest{
		Symbol:      currency.NewBTCUSDT(),
		Side:        SideBuy,
		Type:        OrderTypeLimit,
		TimeInForce: TimeInForceGoodTillCancel,
		Quantity:    0.001,
		Price:       31000,
	}
	result, err := e.NewOrderUsingSORTest(t.Context(), req, false)
	require.NoError(t, err, "NewOrderUsingSORTest must not error")
	assert.Equal(t, &OrderTestResponse{}, result, "NewOrderUsingSORTest should return no commission rates unless they are requested")

	result, err = e.NewOrderUsingSORTest(t.Context(), req, true)
	require.NoError(t, err, "NewOrderUsingSORTest must not error")
	if mockTests && !e.HTTPRecording {
		exp := &OrderTestResponse{
			StandardCommissionForOrder: OrderCommissionRates{
				Maker: 0.00000112,
				Taker: 0.00000114,
			},
			SpecialCommissionForOrder: OrderCommissionRates{
				Maker: 0.05,
				Taker: 0.06,
			},
			TaxCommissionForOrder: OrderCommissionRates{
				Maker: 0.00000112,
				Taker: 0.00000114,
			},
			Discount: CommissionDiscount{
				EnabledForAccount: true,
				EnabledForSymbol:  true,
				DiscountAsset:     currency.BNB,
				Discount:          0.25,
			},
		}
		assert.Equal(t, exp, result, "NewOrderUsingSORTest should decode every field")
		return
	}
	assert.NotZero(t, result.StandardCommissionForOrder, "NewOrderUsingSORTest should return the commission rates")
}

func TestSOROrderParams(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ex   *Exchange
		req  *SOROrderRequest
		err  error
	}{
		{"nil request", e, nil, common.ErrNilPointer},
		{"empty pair", e, &SOROrderRequest{Side: SideBuy, Type: OrderTypeLimit, Quantity: 0.5}, currency.ErrCurrencyPairEmpty},
		{"empty side", e, &SOROrderRequest{Symbol: currency.NewBTCUSDT(), Type: OrderTypeLimit, Quantity: 0.5}, order.ErrSideIsInvalid},
		{"empty type", e, &SOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Quantity: 0.5}, order.ErrTypeIsInvalid},
		{"zero quantity", e, &SOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeLimit}, order.ErrAmountIsInvalid},
		{"negative quantity", e, &SOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeLimit, Quantity: -0.5}, order.ErrAmountIsInvalid},
		{"exchange without a spot pair format", new(Exchange), &SOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, Type: OrderTypeMarket, Quantity: 0.2}, currency.ErrPairManagerNotInitialised},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := tc.ex.sorOrderParams(tc.req)
			require.ErrorIs(t, err, tc.err, "sorOrderParams must reject the order")
			assert.Nil(t, params, "sorOrderParams should return no parameters for a rejected order")
		})
	}

	for _, tc := range []struct {
		name string
		ex   *Exchange
		req  *SOROrderRequest
		exp  url.Values
	}{
		{
			name: "required parameters only",
			ex:   e,
			req:  &SOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, Type: OrderTypeMarket, Quantity: 0.00001},
			exp:  url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"MARKET"}, "quantity": {"0.00001"}},
		},
		{
			name: "required parameters on an exchange with only a spot pair format",
			ex:   newSingleAssetExchange(t, asset.Spot),
			req:  &SOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, Type: OrderTypeMarket, Quantity: 0.00001},
			exp:  url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"MARKET"}, "quantity": {"0.00001"}},
		},
		{
			name: "market order",
			ex:   e,
			req:  &SOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, Type: OrderTypeMarket, Quantity: 0.2, NewOrderResponseType: NewOrderResponseTypeResult},
			exp:  url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"MARKET"}, "quantity": {"0.2"}, "newOrderRespType": {"RESULT"}},
		},
		{
			name: "limit order with every parameter",
			ex:   e,
			req: &SOROrderRequest{
				Symbol:                  currency.NewBTCUSDT(),
				Side:                    SideBuy,
				Type:                    OrderTypeLimit,
				TimeInForce:             TimeInForceGoodTillCancel,
				Quantity:                0.5,
				Price:                   86200,
				NewClientOrderID:        "sBI1KM6nNtOfj5tccZSKly",
				StrategyID:              1,
				StrategyType:            1000000,
				IcebergQuantity:         0.1,
				NewOrderResponseType:    NewOrderResponseTypeFull,
				SelfTradePreventionMode: SelfTradePreventionModeExpireMaker,
			},
			exp: url.Values{
				"symbol":                  {"BTCUSDT"},
				"side":                    {"BUY"},
				"type":                    {"LIMIT"},
				"timeInForce":             {"GTC"},
				"quantity":                {"0.5"},
				"price":                   {"86200"},
				"newClientOrderId":        {"sBI1KM6nNtOfj5tccZSKly"},
				"strategyId":              {"1"},
				"strategyType":            {"1000000"},
				"icebergQty":              {"0.1"},
				"newOrderRespType":        {"FULL"},
				"selfTradePreventionMode": {"EXPIRE_MAKER"},
			},
		},
		{
			name: "limit order without an iceberg quantity",
			ex:   e,
			req:  &SOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeLimit, TimeInForce: TimeInForceGoodTillCancel, Price: 86000, Quantity: 0.002},
			exp:  url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "timeInForce": {"GTC"}, "quantity": {"0.002"}, "price": {"86000"}},
		},
		{
			name: "negative price and iceberg quantity",
			ex:   e,
			req:  &SOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeLimit, Quantity: 0.5, Price: -86200, IcebergQuantity: -0.1},
			exp:  url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"0.5"}, "price": {"-86200"}, "icebergQty": {"-0.1"}},
		},
		{name: "time in force alone", ex: e, req: &SOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeLimit, Quantity: 0.5, TimeInForce: TimeInForceGoodTillCancel}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"0.5"}, "timeInForce": {"GTC"}}},
		{name: "IOC time in force alone", ex: e, req: &SOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeLimit, Quantity: 0.5, TimeInForce: TimeInForceImmediateOrCancel}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"0.5"}, "timeInForce": {"IOC"}}},
		{name: "small price alone", ex: e, req: &SOROrderRequest{Symbol: currency.NewPair(currency.SHIB, currency.USDT), Side: SideBuy, Type: OrderTypeLimit, Quantity: 1000000, Price: 0.00001234}, exp: url.Values{"symbol": {"SHIBUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"1000000"}, "price": {"0.00001234"}}},
		{name: "client order ID alone", ex: e, req: &SOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, Type: OrderTypeMarket, Quantity: 0.2, NewClientOrderID: "sBI1KM6nNtOfj5tccZSKly"}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"MARKET"}, "quantity": {"0.2"}, "newClientOrderId": {"sBI1KM6nNtOfj5tccZSKly"}}},
		{name: "strategy ID alone", ex: e, req: &SOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, Type: OrderTypeMarket, Quantity: 0.2, StrategyID: 1}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"MARKET"}, "quantity": {"0.2"}, "strategyId": {"1"}}},
		{name: "strategy type alone", ex: e, req: &SOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, Type: OrderTypeMarket, Quantity: 0.2, StrategyType: 1000000}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"MARKET"}, "quantity": {"0.2"}, "strategyType": {"1000000"}}},
		{name: "small iceberg quantity alone", ex: e, req: &SOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeLimit, Quantity: 0.5, IcebergQuantity: 0.00001}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"0.5"}, "icebergQty": {"0.00001"}}},
		{name: "self-trade prevention mode alone", ex: e, req: &SOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, Type: OrderTypeMarket, Quantity: 0.2, SelfTradePreventionMode: SelfTradePreventionModeExpireMaker}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"MARKET"}, "quantity": {"0.2"}, "selfTradePreventionMode": {"EXPIRE_MAKER"}}},
		{name: "eight-decimal quantity", ex: e, req: &SOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, Type: OrderTypeMarket, Quantity: 1.87654321}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"MARKET"}, "quantity": {"1.87654321"}}},
		{name: "eight-decimal price alone", ex: e, req: &SOROrderRequest{Symbol: currency.NewPair(currency.NEO, currency.BTC), Side: SideBuy, Type: OrderTypeLimit, Quantity: 0.5, Price: 0.87654321}, exp: url.Values{"symbol": {"NEOBTC"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"0.5"}, "price": {"0.87654321"}}},
		{name: "eight-decimal iceberg quantity alone", ex: e, req: &SOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeLimit, Quantity: 1, IcebergQuantity: 0.87654321}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"1"}, "icebergQty": {"0.87654321"}}},
		{name: "ACK response type alone", ex: e, req: &SOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, Type: OrderTypeMarket, Quantity: 0.2, NewOrderResponseType: NewOrderResponseTypeAcknowledgement}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"MARKET"}, "quantity": {"0.2"}, "newOrderRespType": {"ACK"}}},
		{name: "NONE self-trade prevention mode alone", ex: e, req: &SOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, Type: OrderTypeMarket, Quantity: 0.2, SelfTradePreventionMode: SelfTradePreventionModeNone}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"MARKET"}, "quantity": {"0.2"}, "selfTradePreventionMode": {"NONE"}}},
		{name: "strategy ID above 32 bits alone", ex: e, req: &SOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, Type: OrderTypeMarket, Quantity: 0.2, StrategyID: 4294967297}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"MARKET"}, "quantity": {"0.2"}, "strategyId": {"4294967297"}}},
		{name: "strategy ID above 63 bits alone", ex: e, req: &SOROrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, Type: OrderTypeMarket, Quantity: 0.2, StrategyID: 9223372036854775808}, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"MARKET"}, "quantity": {"0.2"}, "strategyId": {"9223372036854775808"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := tc.ex.sorOrderParams(tc.req)
			require.NoError(t, err, "sorOrderParams must not error")
			assert.Equal(t, tc.exp, params, "sorOrderParams should send each parameter set and leave out each one unset")
		})
	}
}

func TestGetCommissionRates(t *testing.T) {
	t.Parallel()
	_, err := e.GetCommissionRates(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetCommissionRates must reject an empty pair")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetCommissionRates(t.Context(), spotTradablePair)
	require.NoError(t, err, "GetCommissionRates must not error")
	if mockTests && !e.HTTPRecording {
		exp := &AccountCommissionResponse{
			Symbol: "BTCUSDT",
			StandardCommission: CommissionRates{
				Maker:  0.0000001,
				Taker:  0.0000002,
				Buyer:  0.0000003,
				Seller: 0.0000004,
			},
			SpecialCommission: CommissionRates{
				Maker:  0.01,
				Taker:  0.02,
				Buyer:  0.03,
				Seller: 0.04,
			},
			TaxCommission: CommissionRates{
				Maker:  0.00000112,
				Taker:  0.00000114,
				Buyer:  0.00000118,
				Seller: 0.00000116,
			},
			Discount: CommissionDiscount{
				EnabledForAccount: true,
				EnabledForSymbol:  true,
				DiscountAsset:     currency.BNB,
				Discount:          0.75,
			},
		}
		assert.Equal(t, exp, result, "GetCommissionRates should decode every field")
		return
	}
	assert.NotEmpty(t, result.Symbol, "GetCommissionRates should return the symbol")
}

func TestGetAllOneCancelsTheOtherOrders(t *testing.T) {
	t.Parallel()
	startTime, endTime := getTime()
	_, err := e.GetAllOneCancelsTheOtherOrders(t.Context(), &AllOrderListsRequest{StartTime: endTime, EndTime: startTime, Limit: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetAllOneCancelsTheOtherOrders must reject a start after the end")
	_, err = e.GetAllOneCancelsTheOtherOrders(t.Context(), &AllOrderListsRequest{FromID: 1, StartTime: startTime})
	require.ErrorIs(t, err, errInvalidParameterCombination, "GetAllOneCancelsTheOtherOrders must reject fromId with a time window")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetAllOneCancelsTheOtherOrders(t.Context(), &AllOrderListsRequest{StartTime: startTime, EndTime: endTime, Limit: 10})
	require.NoError(t, err, "GetAllOneCancelsTheOtherOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []OneCancelsTheOtherOrderResponse{
			{
				OrderListID:       29,
				ContingencyType:   "OCO",
				ListStatusType:    "EXEC_STARTED",
				ListOrderStatus:   "EXECUTING",
				ListClientOrderID: "amEEAXryFzFwYF1FeRpUoZ",
				TransactionTime:   types.Time(time.UnixMilli(1744105913483)),
				Symbol:            "LTCBTC",
				Orders: []OrderListOrder{
					{
						Symbol:        "LTCBTC",
						OrderID:       4,
						ClientOrderID: "oD7aesZqjEGlZrbtRpy5zB",
					},
					{
						Symbol:        "LTCBTC",
						OrderID:       5,
						ClientOrderID: "Jr1h6xirOxgeJOUuYQS7V3",
					},
				},
			},
			{
				OrderListID:       28,
				ContingencyType:   "OCO",
				ListStatusType:    "ALL_DONE",
				ListOrderStatus:   "ALL_DONE",
				ListClientOrderID: "hG7hFNxJV6cZy3Ze4AUT4d",
				TransactionTime:   types.Time(time.UnixMilli(1744105913407)),
				Symbol:            "LTCBTC",
				Orders: []OrderListOrder{
					{
						Symbol:        "LTCBTC",
						OrderID:       2,
						ClientOrderID: "j6lFOfbmFMRjTYA7rRJ0LP",
					},
					{
						Symbol:        "LTCBTC",
						OrderID:       3,
						ClientOrderID: "z0KCjOdditiLS5ekAFtK81",
					},
				},
			},
		}
		assert.Equal(t, exp, result, "GetAllOneCancelsTheOtherOrders should decode every field")
	} else {
		assert.NotNil(t, result, "GetAllOneCancelsTheOtherOrders should return the order lists")
	}

	result, err = e.GetAllOneCancelsTheOtherOrders(t.Context(), &AllOrderListsRequest{FromID: 29})
	require.NoError(t, err, "GetAllOneCancelsTheOtherOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []OneCancelsTheOtherOrderResponse{
			{
				OrderListID:       29,
				ContingencyType:   "OCO",
				ListStatusType:    "EXEC_STARTED",
				ListOrderStatus:   "EXECUTING",
				ListClientOrderID: "amEEAXryFzFwYF1FeRpUoZ",
				TransactionTime:   types.Time(time.UnixMilli(1744105913483)),
				Symbol:            "LTCBTC",
				Orders: []OrderListOrder{
					{
						Symbol:        "LTCBTC",
						OrderID:       4,
						ClientOrderID: "oD7aesZqjEGlZrbtRpy5zB",
					},
					{
						Symbol:        "LTCBTC",
						OrderID:       5,
						ClientOrderID: "Jr1h6xirOxgeJOUuYQS7V3",
					},
				},
			},
		}
		assert.Equal(t, exp, result, "GetAllOneCancelsTheOtherOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "GetAllOneCancelsTheOtherOrders should return the order lists")
}

func TestAllOrders(t *testing.T) {
	t.Parallel()
	_, err := e.AllOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "AllOrders must reject a nil request")
	_, err = e.AllOrders(t.Context(), &AllOrdersRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "AllOrders must reject an empty pair")
	startTime, endTime := getTime()
	_, err = e.AllOrders(t.Context(), &AllOrdersRequest{Symbol: currency.NewBTCUSDT(), StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "AllOrders must reject a start after the end")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.AllOrders(t.Context(), &AllOrdersRequest{Symbol: spotTradablePair, OrderID: 1, StartTime: startTime, EndTime: endTime, Limit: 10})
	require.NoError(t, err, "AllOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []TradeOrderResponse{
			{
				Symbol:                  "BTCUSDT",
				OrderID:                 1,
				OrderListID:             -1,
				ClientOrderID:           "myOrder1",
				Price:                   86000,
				OriginalQuantity:        0.01,
				ExecutedQuantity:        0.01,
				CumulativeQuoteQuantity: 860,
				Status:                  "FILLED",
				TimeInForce:             TimeInForceGoodTillCancel,
				Type:                    "LIMIT",
				Side:                    "BUY",
				Time:                    types.Time(time.Unix(1744105000, 0)),
				UpdateTime:              types.Time(time.Unix(1744105000, 0)),
				IsWorking:               true,
				WorkingTime:             1744105000000,
				SelfTradePreventionMode: "EXPIRE_MAKER",
				IcebergQuantity:         0.002,
				StrategyID:              37463720,
				StrategyType:            1000000,
				PegPriceType:            "PRIMARY_PEG",
				PegOffsetType:           "PRICE_LEVEL",
				PegOffsetValue:          5,
				PeggedPrice:             86000,
			},
			{
				Symbol:                     "BTCUSDT",
				OrderID:                    2,
				OrderListID:                -1,
				ClientOrderID:              "myOrder2",
				Price:                      84000,
				OriginalQuantity:           0.01,
				Status:                     "NEW",
				TimeInForce:                TimeInForceGoodTillCancel,
				Type:                       "STOP_LOSS_LIMIT",
				Side:                       "SELL",
				Time:                       types.Time(time.Unix(1744106000, 0)),
				UpdateTime:                 types.Time(time.Unix(1744106000, 0)),
				WorkingTime:                -1,
				SelfTradePreventionMode:    "EXPIRE_MAKER",
				StopPrice:                  85000,
				TrailingDeltaInBasisPoints: 200,
				TrailingTime:               -1,
			},
			{
				Symbol:                  "BTCUSDT",
				OrderID:                 3,
				OrderListID:             -1,
				ClientOrderID:           "myOrder3",
				Price:                   86000,
				OriginalQuantity:        0.01,
				ExecutedQuantity:        0.004,
				CumulativeQuoteQuantity: 344,
				Status:                  "EXPIRED",
				TimeInForce:             TimeInForceImmediateOrCancel,
				Type:                    "LIMIT",
				Side:                    "BUY",
				Time:                    types.Time(time.Unix(1744107000, 0)),
				UpdateTime:              types.Time(time.Unix(1744107000, 0)),
				IsWorking:               true,
				WorkingTime:             1744107000000,
				SelfTradePreventionMode: "DECREMENT",
				PreventedMatchID:        1,
				PreventedQuantity:       0.00058,
				UsedSOR:                 true,
				WorkingFloor:            "SOR",
				ExpiryReason:            "UNFILLED_IOC_QUANTITY_EXPIRED",
			},
			{
				Symbol:                     "BTCUSDT",
				OrderID:                    6,
				OrderListID:                -1,
				ClientOrderID:              "myOrder6",
				OriginalQuantity:           0.00116,
				ExecutedQuantity:           0.00058,
				OriginalQuoteOrderQuantity: 100,
				CumulativeQuoteQuantity:    49.9775154,
				Status:                     "EXPIRED",
				TimeInForce:                TimeInForceGoodTillCancel,
				Type:                       "MARKET",
				Side:                       "BUY",
				Time:                       types.Time(time.Unix(1744108000, 0)),
				UpdateTime:                 types.Time(time.Unix(1744108000, 0)),
				IsWorking:                  true,
				WorkingTime:                1744108000000,
				SelfTradePreventionMode:    "DECREMENT",
				PreventedMatchID:           1,
				PreventedQuantity:          0.00058,
				StrategyID:                 37463720,
				StrategyType:               1000000,
				ExpiryReason:               "INSUFFICIENT_LIQUIDITY",
			},
		}
		assert.Equal(t, exp, result, "AllOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "AllOrders should return the orders")
}

// jsonDecimal decodes a quoted decimal the way a response is decoded. The udecimal backend keeps a decoded value's
// trailing zeros, which decimal.MustFromString drops, so expectations built this way compare equal under every backend
func jsonDecimal(tb testing.TB, s string) decimal.Decimal {
	tb.Helper()
	var d decimal.Decimal
	require.NoError(tb, json.Unmarshal([]byte(strconv.Quote(s)), &d), "decimal must unmarshal")
	return d
}

func TestGetAccount(t *testing.T) {
	t.Parallel()
	t.Run("returns the account", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetAccount(t.Context(), true)
		require.NoError(t, err, "GetAccount must not error")
		if mockTests && !e.HTTPRecording {
			exp := &AccountResponse{
				MakerCommissionInBasisPoints:  9,
				TakerCommissionInBasisPoints:  10,
				BuyerCommissionInBasisPoints:  2,
				SellerCommissionInBasisPoints: 3,
				CommissionRates: CommissionRates{
					Maker:  0.0009,
					Taker:  0.001,
					Buyer:  0.0002,
					Seller: 0.0003,
				},
				CanTrade:                   true,
				CanWithdraw:                true,
				CanDeposit:                 true,
				Brokered:                   true,
				RequireSelfTradePrevention: true,
				PreventSOR:                 true,
				UpdateTime:                 types.Time(time.UnixMilli(1791284811009)),
				AccountType:                "SPOT",
				Balances: []Balance{
					{
						Asset:  currency.BTC,
						Free:   jsonDecimal(t, "1.25000000"),
						Locked: jsonDecimal(t, "0.01000000"),
					},
					{
						Asset:  currency.USDT,
						Free:   jsonDecimal(t, "86168.13000000"),
						Locked: jsonDecimal(t, "120.50000000"),
					},
				},
				Permissions: []Permission{
					"SPOT",
				},
				UID: 354937868,
			}
			assert.Equal(t, exp, result, "GetAccount should decode every field")
			return
		}
		assert.NotEmpty(t, result.AccountType, "GetAccount should return the account type")
	})

	t.Run("decodes negative commissions", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			field string
			exp   AccountResponse
		}{
			{field: "makerCommission", exp: AccountResponse{MakerCommissionInBasisPoints: -1}},
			{field: "takerCommission", exp: AccountResponse{TakerCommissionInBasisPoints: -1}},
			{field: "buyerCommission", exp: AccountResponse{BuyerCommissionInBasisPoints: -1}},
			{field: "sellerCommission", exp: AccountResponse{SellerCommissionInBasisPoints: -1}},
		} {
			t.Run(tc.field, func(t *testing.T) {
				t.Parallel()
				ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
					_, err := w.Write([]byte(`{"` + tc.field + `":-1}`))
					assert.NoError(t, err, "Write should not error")
				})
				result, err := ex.GetAccount(t.Context(), false)
				require.NoErrorf(t, err, "GetAccount must not error for a negative %s", tc.field)
				assert.Equal(t, &tc.exp, result, "GetAccount should decode the negative commission")
			})
		}
	})
}

func TestOpenOrders(t *testing.T) {
	t.Parallel()
	t.Run("lists open orders", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ensureTradablePairs(t)
		result, err := e.OpenOrders(t.Context(), currency.EMPTYPAIR)
		require.NoError(t, err, "OpenOrders must not error")
		if mockTests && !e.HTTPRecording {
			exp := []TradeOrderResponse{
				{
					Symbol:                     "BTCUSDT",
					OrderID:                    2,
					OrderListID:                -1,
					ClientOrderID:              "myOrder2",
					Price:                      84000,
					OriginalQuantity:           0.01,
					Status:                     "NEW",
					TimeInForce:                TimeInForceGoodTillCancel,
					Type:                       "STOP_LOSS_LIMIT",
					Side:                       "SELL",
					Time:                       types.Time(time.Unix(1744106000, 0)),
					UpdateTime:                 types.Time(time.Unix(1744106000, 0)),
					WorkingTime:                -1,
					SelfTradePreventionMode:    "EXPIRE_MAKER",
					IcebergQuantity:            0.002,
					StopPrice:                  85000,
					StrategyID:                 37463720,
					StrategyType:               1000000,
					TrailingDeltaInBasisPoints: 200,
					TrailingTime:               -1,
					PegPriceType:               "MARKET_PEG",
					PegOffsetType:              "PRICE_LEVEL",
					PegOffsetValue:             1,
					PeggedPrice:                84000,
				},
				{
					Symbol:                  "ETHUSDT",
					OrderID:                 4,
					OrderListID:             -1,
					ClientOrderID:           "myOrder4",
					Price:                   2700,
					OriginalQuantity:        0.01,
					ExecutedQuantity:        0.001,
					CumulativeQuoteQuantity: 2.7,
					Status:                  "PARTIALLY_FILLED",
					TimeInForce:             TimeInForceGoodTillCancel,
					Type:                    "LIMIT",
					Side:                    "BUY",
					Time:                    types.Time(time.Unix(1744108000, 0)),
					UpdateTime:              types.Time(time.Unix(1744108000, 0)),
					IsWorking:               true,
					WorkingTime:             1744108000000,
					SelfTradePreventionMode: "DECREMENT",
					PreventedMatchID:        1,
					PreventedQuantity:       0.00058,
					UsedSOR:                 true,
					WorkingFloor:            "SOR",
				},
			}
			assert.Equal(t, exp, result, "OpenOrders should decode every field")
		} else {
			assert.NotNil(t, result, "OpenOrders should return the orders")
		}

		result, err = e.OpenOrders(t.Context(), spotTradablePair)
		require.NoError(t, err, "OpenOrders must not error")
		if mockTests && !e.HTTPRecording {
			exp := []TradeOrderResponse{
				{
					Symbol:                     "BTCUSDT",
					OrderID:                    2,
					OrderListID:                -1,
					ClientOrderID:              "myOrder2",
					Price:                      84000,
					OriginalQuantity:           0.01,
					Status:                     "NEW",
					TimeInForce:                TimeInForceGoodTillCancel,
					Type:                       "STOP_LOSS_LIMIT",
					Side:                       "SELL",
					Time:                       types.Time(time.Unix(1744106000, 0)),
					UpdateTime:                 types.Time(time.Unix(1744106000, 0)),
					WorkingTime:                -1,
					SelfTradePreventionMode:    "EXPIRE_MAKER",
					IcebergQuantity:            0.002,
					StopPrice:                  85000,
					StrategyID:                 37463720,
					StrategyType:               1000000,
					TrailingDeltaInBasisPoints: 200,
					TrailingTime:               -1,
					PegPriceType:               "MARKET_PEG",
					PegOffsetType:              "PRICE_LEVEL",
					PegOffsetValue:             1,
					PeggedPrice:                84000,
				},
				{
					Symbol:                  "BTCUSDT",
					OrderID:                 5,
					OrderListID:             -1,
					ClientOrderID:           "myOrder5",
					Price:                   86000,
					OriginalQuantity:        0.01,
					ExecutedQuantity:        0.001,
					CumulativeQuoteQuantity: 86,
					Status:                  "PARTIALLY_FILLED",
					TimeInForce:             TimeInForceGoodTillCancel,
					Type:                    "LIMIT",
					Side:                    "BUY",
					Time:                    types.Time(time.Unix(1744109000, 0)),
					UpdateTime:              types.Time(time.Unix(1744109000, 0)),
					IsWorking:               true,
					WorkingTime:             1744109000000,
					SelfTradePreventionMode: "DECREMENT",
					PreventedMatchID:        1,
					PreventedQuantity:       0.00058,
					UsedSOR:                 true,
					WorkingFloor:            "SOR",
				},
			}
			assert.Equal(t, exp, result, "OpenOrders should decode every field")
			return
		}
		assert.NotNil(t, result, "OpenOrders should return the orders")
	})

	t.Run("draws a single symbol's listing weight", func(t *testing.T) {
		t.Parallel()
		// A listing of one symbol's open orders costs a fraction of every symbol's, which it must not be charged
		ex := newTradingTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, err := w.Write([]byte(`[]`))
			assert.NoError(t, err, "Write should not error")
		})
		require.NoError(t, ex.EnableRateLimiter(), "EnableRateLimiter must not error")
		exhausted := request.NewRateLimitWithWeight(time.Hour, 1, 1)
		require.NoError(t, exhausted.RateLimit(t.Context()), "RateLimit must take the limiter's only token")
		definitions := ex.Requester.GetRateLimiterDefinitions()
		for _, epl := range []request.EndpointLimit{spotOpenOrdersAllRate, spotCancelAllListingRate} {
			definitions[epl] = exhausted
		}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		_, err := ex.OpenOrders(ctx, currency.NewBTCUSDT())
		assert.NoError(t, err, "OpenOrders should draw a single symbol's listing weight")
	})
}

func TestOpenOrdersAtRate(t *testing.T) {
	t.Parallel()
	t.Run("symbol without a pair format", func(t *testing.T) {
		t.Parallel()
		result, err := new(Exchange).openOrdersAtRate(t.Context(), currency.NewBTCUSDT(), spotOpenOrdersAllRate)
		require.ErrorIs(t, err, currency.ErrPairManagerNotInitialised, "openOrdersAtRate must return the error formatting the symbol")
		assert.Nil(t, result, "openOrdersAtRate should return no orders")
	})

	// Listed with the greater symbol, ID and client order ID first, so that sorting a listing changes it
	const (
		ethOrder    = `{"symbol":"ETHUSDT","orderId":18446744073709551615,"orderListId":-1,"clientOrderId":"gct-3","price":"2700.00000001","side":"SELL","time":1744108000000}`
		btcOrder    = `{"symbol":"BTCUSDT","orderId":2,"orderListId":7,"clientOrderId":"gct-2","price":"123456789.12345678","side":"BUY","time":1744106000000}`
		oldBTCOrder = `{"symbol":"BTCUSDT","orderId":1,"orderListId":-1,"clientOrderId":"gct-1","price":"84000.00000000","side":"SELL","time":1744104000000}`
	)
	eth := TradeOrderResponse{Symbol: "ETHUSDT", OrderID: 18446744073709551615, OrderListID: -1, ClientOrderID: "gct-3", Price: 2700.00000001, Side: SideSell, Time: types.Time(time.UnixMilli(1744108000000))}
	btc := TradeOrderResponse{Symbol: "BTCUSDT", OrderID: 2, OrderListID: 7, ClientOrderID: "gct-2", Price: 123456789.12345678, Side: SideBuy, Time: types.Time(time.UnixMilli(1744106000000))}
	oldBTC := TradeOrderResponse{Symbol: "BTCUSDT", OrderID: 1, OrderListID: -1, ClientOrderID: "gct-1", Price: 84000, Side: SideSell, Time: types.Time(time.UnixMilli(1744104000000))}
	// OpenOrders lists every symbol's orders on the IP pool, and a cancellation of every symbol's on the cancel pool, while
	// one symbol's listing always draws its own lighter weight
	for _, tc := range []struct {
		name                string
		pair                currency.Pair
		allSymbols, drawsOn request.EndpointLimit
		query, reply        string
		exp                 []TradeOrderResponse
	}{
		{"every symbol's", currency.EMPTYPAIR, spotOpenOrdersAllRate, spotOpenOrdersAllRate, "", "[" + ethOrder + "," + btcOrder + "]", []TradeOrderResponse{eth, btc}},
		{"every symbol's for a cancellation", currency.EMPTYPAIR, spotCancelAllListingRate, spotCancelAllListingRate, "", "[" + ethOrder + "," + btcOrder + "]", []TradeOrderResponse{eth, btc}},
		{"every symbol's with none open", currency.EMPTYPAIR, spotOpenOrdersAllRate, spotOpenOrdersAllRate, "", "[]", []TradeOrderResponse{}},
		{"a symbol's", currency.NewBTCUSDT(), spotOpenOrdersAllRate, spotOpenOrdersSpecificRate, "?symbol=BTCUSDT", "[" + btcOrder + "," + oldBTCOrder + "]", []TradeOrderResponse{btc, oldBTC}},
		{"a symbol's for a cancellation", currency.NewPairWithDelimiter("eth", "usdt", currency.DashDelimiter), spotCancelAllListingRate, spotOpenOrdersSpecificRate, "?symbol=ETHUSDT", "[" + ethOrder + "]", []TradeOrderResponse{eth}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newExactRequestsExchange(t, exactRequest{"signed GET sapi.test/api/v3/openOrders" + tc.query, tc.reply})
			limitRequestsTo(t, ex, tc.drawsOn)
			// Spot and margin symbols are formatted alike, so ex holds the spot format alone
			ex.CurrencyPairs.Load(&newSingleAssetExchange(t, asset.Spot).CurrencyPairs)
			result, err := ex.openOrdersAtRate(t.Context(), tc.pair, tc.allSymbols)
			require.NoError(t, err, "openOrdersAtRate must not error")
			assert.Equal(t, tc.exp, result, "openOrdersAtRate should return each order in the order listed")
			assert.Equal(t, 1, sent(), "openOrdersAtRate should send one request")
		})
	}
	t.Run("a listing refused for its symbol", func(t *testing.T) {
		t.Parallel()
		ex, _ := newExactRequestsExchange(t, exactRequest{"signed GET sapi.test/api/v3/openOrders?symbol=BTCUSDT", `{"code":-1121,"msg":"Invalid symbol."}`})
		result, err := ex.openOrdersAtRate(t.Context(), currency.NewBTCUSDT(), spotOpenOrdersAllRate)
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "openOrdersAtRate must return the refusal")
		assert.Equal(t, &APIError{Code: -1121, Message: "Invalid symbol."}, apiErr, "openOrdersAtRate should return the refusal as sent")
		assert.ErrorIs(t, err, currency.ErrPairNotFound, "openOrdersAtRate should report the symbol as not found")
		assert.ErrorIs(t, err, request.ErrBadStatus, "openOrdersAtRate should return the refusal's HTTP status")
		assert.Nil(t, result, "openOrdersAtRate should return no orders")
	})

	stopLoss := TradeOrderResponse{
		Symbol: "BTCUSDT", OrderID: 2, OrderListID: -1, ClientOrderID: "myOrder2", Price: 84000, OriginalQuantity: 0.01,
		Status: "NEW", TimeInForce: TimeInForceGoodTillCancel, Type: "STOP_LOSS_LIMIT", Side: SideSell,
		Time: types.Time(time.Unix(1744106000, 0)), UpdateTime: types.Time(time.Unix(1744106000, 0)), WorkingTime: -1,
		SelfTradePreventionMode: "EXPIRE_MAKER", IcebergQuantity: 0.002, StopPrice: 85000, StrategyID: 37463720,
		StrategyType: 1000000, TrailingDeltaInBasisPoints: 200, TrailingTime: -1, PegPriceType: "MARKET_PEG",
		PegOffsetType: "PRICE_LEVEL", PegOffsetValue: 1, PeggedPrice: 84000,
	}
	partlyFilled := func(symbol string, orderID uint64, clientOrderID string, price, filledQuote types.Number, at int64) TradeOrderResponse {
		return TradeOrderResponse{
			Symbol: symbol, OrderID: orderID, OrderListID: -1, ClientOrderID: clientOrderID, Price: price, OriginalQuantity: 0.01,
			ExecutedQuantity: 0.001, CumulativeQuoteQuantity: filledQuote, Status: "PARTIALLY_FILLED",
			TimeInForce: TimeInForceGoodTillCancel, Type: OrderTypeLimit, Side: SideBuy, Time: types.Time(time.UnixMilli(at)),
			UpdateTime: types.Time(time.UnixMilli(at)), IsWorking: true, WorkingTime: at, SelfTradePreventionMode: "DECREMENT",
			PreventedMatchID: 1, PreventedQuantity: 0.00058, UsedSOR: true, WorkingFloor: "SOR",
		}
	}
	for _, tc := range []struct {
		name       string
		everyPair  bool
		allSymbols request.EndpointLimit
		exp        []TradeOrderResponse
	}{
		{"every symbol's, mocked or live", true, spotCancelAllListingRate, []TradeOrderResponse{stopLoss, partlyFilled("ETHUSDT", 4, "myOrder4", 2700, 2.7, 1744108000000)}},
		{"a symbol's, mocked or live", false, spotOpenOrdersAllRate, []TradeOrderResponse{stopLoss, partlyFilled("BTCUSDT", 5, "myOrder5", 86000, 86, 1744109000000)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
			ensureTradablePairs(t)
			pair := currency.EMPTYPAIR
			if !tc.everyPair {
				pair = spotTradablePair
			}
			result, err := e.openOrdersAtRate(t.Context(), pair, tc.allSymbols)
			require.NoError(t, err, "openOrdersAtRate must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "openOrdersAtRate should decode every field")
				return
			}
			assert.NotNil(t, result, "openOrdersAtRate should return the orders")
		})
	}
}

func TestQueryOrder(t *testing.T) { //nolint:tparallel // the cases share e, so they run in order while the test runs in parallel
	t.Parallel()
	_, err := e.QueryOrder(t.Context(), currency.EMPTYPAIR, "", 1337)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "QueryOrder must reject an empty pair")
	_, err = e.QueryOrder(t.Context(), currency.NewBTCUSDT(), "", 0)
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "QueryOrder must reject a request without an order ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	// The cases share e in order, so each also checks that a request keeps nothing from the last
	for _, tc := range []struct {
		clientOrderID string
		orderID       uint64
		exp           *TradeOrderResponse
	}{
		{
			clientOrderID: "myOrder1",
			orderID:       1337,
			exp: &TradeOrderResponse{
				Symbol:                     "BTCUSDT",
				OrderID:                    1337,
				OrderListID:                -1,
				ClientOrderID:              "myOrder1",
				OriginalQuantity:           0.00116,
				ExecutedQuantity:           0.00058,
				OriginalQuoteOrderQuantity: 100,
				CumulativeQuoteQuantity:    49.9775154,
				Status:                     "EXPIRED",
				TimeInForce:                TimeInForceGoodTillCancel,
				Type:                       "MARKET",
				Side:                       "BUY",
				Time:                       types.Time(time.UnixMilli(1791284810512)),
				UpdateTime:                 types.Time(time.UnixMilli(1791284810512)),
				IsWorking:                  true,
				WorkingTime:                1791284810512,
				SelfTradePreventionMode:    "DECREMENT",
				PreventedMatchID:           1,
				PreventedQuantity:          0.00058,
				StrategyID:                 37463720,
				StrategyType:               1000000,
				ExpiryReason:               "INSUFFICIENT_LIQUIDITY",
			},
		},
		{
			clientOrderID: "myOrder2",
			exp: &TradeOrderResponse{
				Symbol:                     "BTCUSDT",
				OrderID:                    2,
				OrderListID:                -1,
				ClientOrderID:              "myOrder2",
				Price:                      84000,
				OriginalQuantity:           0.01,
				Status:                     "NEW",
				TimeInForce:                TimeInForceGoodTillCancel,
				Type:                       "STOP_LOSS_LIMIT",
				Side:                       "SELL",
				Time:                       types.Time(time.Unix(1744106000, 0)),
				UpdateTime:                 types.Time(time.Unix(1744106000, 0)),
				WorkingTime:                -1,
				SelfTradePreventionMode:    "EXPIRE_MAKER",
				IcebergQuantity:            0.002,
				StopPrice:                  85000,
				TrailingDeltaInBasisPoints: 200,
				TrailingTime:               -1,
				PegPriceType:               "MARKET_PEG",
				PegOffsetType:              "PRICE_LEVEL",
				PegOffsetValue:             1,
				PeggedPrice:                84000,
			},
		},
		{
			clientOrderID: "myOrder3",
			exp: &TradeOrderResponse{
				Symbol:                  "BTCUSDT",
				OrderID:                 3,
				OrderListID:             -1,
				ClientOrderID:           "myOrder3",
				Price:                   86000,
				OriginalQuantity:        0.01,
				ExecutedQuantity:        0.01,
				CumulativeQuoteQuantity: 860,
				Status:                  "FILLED",
				TimeInForce:             TimeInForceImmediateOrCancel,
				Type:                    "LIMIT",
				Side:                    "BUY",
				Time:                    types.Time(time.Unix(1744107000, 0)),
				UpdateTime:              types.Time(time.Unix(1744107000, 0)),
				IsWorking:               true,
				WorkingTime:             1744107000000,
				SelfTradePreventionMode: "DECREMENT",
				IcebergQuantity:         0.002,
				PreventedMatchID:        1,
				PreventedQuantity:       0.00058,
				StrategyID:              37463720,
				StrategyType:            1000000,
				UsedSOR:                 true,
				WorkingFloor:            "SOR",
				PegPriceType:            "PRIMARY_PEG",
				PegOffsetType:           "PRICE_LEVEL",
				PegOffsetValue:          5,
				PeggedPrice:             86000,
				ExpiryReason:            "UNFILLED_IOC_QUANTITY_EXPIRED",
			},
		},
	} {
		t.Run(subtestName(tc.clientOrderID), func(t *testing.T) {
			result, err := e.QueryOrder(t.Context(), spotTradablePair, tc.clientOrderID, tc.orderID)
			require.NoErrorf(t, err, "QueryOrder must not error for %s", tc.clientOrderID)
			if mockTests && !e.HTTPRecording {
				assert.Equalf(t, tc.exp, result, "QueryOrder should decode every field for %s", tc.clientOrderID)
				return
			}
			assert.Equalf(t, tc.clientOrderID, result.ClientOrderID, "QueryOrder should return %s", tc.clientOrderID)
		})
	}
}

// testOrderQueryRefusals checks that query, one product's order query, refuses a request for pair without its symbol or
// without an ID, and one from an exchange without pair formats
func testOrderQueryRefusals(t *testing.T, pair currency.Pair, orderID uint64, query func(ctx context.Context, ex *Exchange, symbol currency.Pair, orderID uint64, clientOrderID string) (any, error)) {
	t.Helper()
	for _, tc := range []struct {
		name          string
		ex            *Exchange
		symbol        currency.Pair
		orderID       uint64
		clientOrderID string
		err           error
	}{
		{"empty symbol", e, currency.EMPTYPAIR, orderID, "gct-1", currency.ErrCurrencyPairEmpty},
		{"neither ID", e, pair, 0, "", order.ErrOrderIDNotSet},
		{"symbol without a pair format", new(Exchange), pair, orderID, "gct-1", currency.ErrPairManagerNotInitialised},
		{"neither ID nor a pair format", new(Exchange), pair, 0, "", currency.ErrPairManagerNotInitialised},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := query(t.Context(), tc.ex, tc.symbol, tc.orderID, tc.clientOrderID)
			require.ErrorIs(t, err, tc.err, "the order query must return the expected error")
			assert.Nil(t, result, "the order query should return no order")
		})
	}
}

func TestQueryOrderAtRate(t *testing.T) {
	t.Parallel()
	testOrderQueryRefusals(t, currency.NewBTCUSDT(), 28, func(ctx context.Context, ex *Exchange, symbol currency.Pair, orderID uint64, clientOrderID string) (any, error) {
		return ex.queryOrderAtRate(ctx, symbol, clientOrderID, orderID, spotOrderQueryRate)
	})

	// QueryOrder looks an order up on the IP pool, and an untyped cancellation on the cancel pool
	for _, tc := range []struct {
		name          string
		symbol        currency.Pair
		clientOrderID string
		orderID       uint64
		limit         request.EndpointLimit
		query         string
	}{
		{"order ID", currency.NewBTCUSDT(), "", 28, spotOrderQueryRate, "orderId=28&symbol=BTCUSDT"},
		{"order ID for a cancellation", currency.NewBTCUSDT(), "", 28, spotCancelLookupRate, "orderId=28&symbol=BTCUSDT"},
		{"largest order ID", currency.NewBTCUSDT(), "", 18446744073709551615, spotOrderQueryRate, "orderId=18446744073709551615&symbol=BTCUSDT"},
		{"client order ID", currency.NewPairWithDelimiter("btc", "usdt", currency.DashDelimiter), "gct-1", 0, spotOrderQueryRate, "origClientOrderId=gct-1&symbol=BTCUSDT"},
		{"client order ID for a cancellation", currency.NewBTCUSDT(), "gct-1", 0, spotCancelLookupRate, "origClientOrderId=gct-1&symbol=BTCUSDT"},
		{"both IDs", currency.NewBTCUSDT(), "gct-1", 28, spotOrderQueryRate, "orderId=28&origClientOrderId=gct-1&symbol=BTCUSDT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exp := &TradeOrderResponse{
				Symbol: "BTCUSDT", OrderID: 28, OrderListID: 7, ClientOrderID: "gct-1", Price: 123456789.12345678, OriginalQuantity: 0.00000002,
				ExecutedQuantity: 0.00000001, Status: "PARTIALLY_FILLED", Side: SideSell, Time: types.Time(time.UnixMilli(1744106000123)),
			}
			if tc.orderID != 0 {
				exp.OrderID = tc.orderID
			}
			reply := `{"symbol":"BTCUSDT","orderId":` + strconv.FormatUint(exp.OrderID, 10) + `,"orderListId":7,"clientOrderId":"gct-1","price":"123456789.12345678","origQty":"0.00000002","executedQty":"0.00000001","status":"PARTIALLY_FILLED","side":"SELL","time":1744106000123}`
			ex, sent := newExactRequestsExchange(t, exactRequest{"signed GET sapi.test/api/v3/order?" + tc.query, reply})
			limitRequestsTo(t, ex, tc.limit)
			// Spot and margin symbols are formatted alike, so ex holds the spot format alone
			ex.CurrencyPairs.Load(&newSingleAssetExchange(t, asset.Spot).CurrencyPairs)
			result, err := ex.queryOrderAtRate(t.Context(), tc.symbol, tc.clientOrderID, tc.orderID, tc.limit)
			require.NoError(t, err, "queryOrderAtRate must not error")
			assert.Equal(t, exp, result, "queryOrderAtRate should return the order asked for")
			assert.Equal(t, 1, sent(), "queryOrderAtRate should send one request")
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
			ex, _ := newExactRequestsExchange(t, exactRequest{"signed GET sapi.test/api/v3/order?orderId=1&symbol=BTCUSDT", tc.reply})
			result, err := ex.queryOrderAtRate(t.Context(), currency.NewBTCUSDT(), "", 1, spotOrderQueryRate)
			var apiErr *APIError
			require.ErrorAs(t, err, &apiErr, "queryOrderAtRate must return the refusal")
			assert.Equal(t, tc.refusal, apiErr, "queryOrderAtRate should return the refusal as sent")
			assert.ErrorIs(t, err, request.ErrBadStatus, "queryOrderAtRate should return the refusal's HTTP status")
			if tc.notFound {
				assert.ErrorIs(t, err, order.ErrOrderNotFound, "queryOrderAtRate should report the order as not found")
			} else {
				assert.NotErrorIs(t, err, order.ErrOrderNotFound, "queryOrderAtRate should not report the order as not found")
			}
			assert.Nil(t, result, "queryOrderAtRate should return no order")
		})
	}

	t.Run("mocked or live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ensureTradablePairs(t)
		if mockTests && !e.HTTPRecording {
			result, err := e.queryOrderAtRate(t.Context(), spotTradablePair, "", 41, spotCancelLookupRate)
			require.NoError(t, err, "queryOrderAtRate must not error")
			exp := &TradeOrderResponse{
				Symbol: "BTCUSDT", OrderID: 41, OrderListID: -1, ClientOrderID: "gct-spot-limit", Price: 80000, OriginalQuantity: 0.001,
				ExecutedQuantity: 0.0005, CumulativeQuoteQuantity: 39.995, Status: "PARTIALLY_FILLED", TimeInForce: TimeInForceGoodTillCancel,
				Type: OrderTypeLimit, Side: SideBuy, Time: types.Time(time.UnixMilli(1791284812000)), UpdateTime: types.Time(time.UnixMilli(1791284812500)),
				IsWorking: true, WorkingTime: 1791284812000, SelfTradePreventionMode: "NONE",
			}
			assert.Equal(t, exp, result, "queryOrderAtRate should decode every field")
			return
		}
		// liveTestOrderID is the order ID of a spot order of the account's on spotTradablePair. Please supply your own for
		// live testing
		liveTestOrderID := uint64(0)
		if liveTestOrderID == 0 {
			t.Skip("liveTestOrderID names no order of the account's to look up")
		}
		result, err := e.queryOrderAtRate(t.Context(), spotTradablePair, "", liveTestOrderID, spotCancelLookupRate)
		require.NoError(t, err, "queryOrderAtRate must not error")
		require.NotNil(t, result, "queryOrderAtRate must return the order")
		assert.Equal(t, liveTestOrderID, result.OrderID, "queryOrderAtRate should return the order asked for")
		assert.NotEmpty(t, result.Status, "queryOrderAtRate should return the order's status")
	})
	t.Run("an order Binance does not know", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("a stand-in case above refuses order ID 1 as Binance's error code table describes")
		}
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		ensureTradablePairs(t)
		result, err := e.queryOrderAtRate(t.Context(), spotTradablePair, "", 1, spotOrderQueryRate)
		require.ErrorIs(t, err, order.ErrOrderNotFound, "queryOrderAtRate must report the order as not found")
		assert.Nil(t, result, "queryOrderAtRate should return no order")
	})
}

func TestGetOneCancelsTheOtherOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetOneCancelsTheOtherOrders(t.Context(), 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetOneCancelsTheOtherOrders must reject a request without an order list ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetOneCancelsTheOtherOrders(t.Context(), 123456, "h2USkA5YQpaXHPIrkd96xE")
	require.NoError(t, err, "GetOneCancelsTheOtherOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := &OneCancelsTheOtherOrderResponse{
			OrderListID:       123456,
			ContingencyType:   "OCO",
			ListStatusType:    "EXEC_STARTED",
			ListOrderStatus:   "EXECUTING",
			ListClientOrderID: "h2USkA5YQpaXHPIrkd96xE",
			TransactionTime:   types.Time(time.UnixMilli(1791284811009)),
			Symbol:            "LTCBTC",
			Orders: []OrderListOrder{
				{
					Symbol:        "LTCBTC",
					OrderID:       4,
					ClientOrderID: "qD1gy3kc3Gx0rihm9Y3xwS",
				},
				{
					Symbol:        "LTCBTC",
					OrderID:       5,
					ClientOrderID: "ARzZ9I00CPM8i3NhmU9Ega",
				},
			},
		}
		assert.Equal(t, exp, result, "GetOneCancelsTheOtherOrders should decode every field")
		return
	}
	assert.Equal(t, uint64(123456), result.OrderListID, "GetOneCancelsTheOtherOrders should return the order list")
}

func TestGetOneCancelsTheOtherOrdersAtRate(t *testing.T) {
	t.Parallel()
	t.Run("neither ID", func(t *testing.T) {
		t.Parallel()
		ex, sent := newExactRequestsExchange(t)
		result, err := ex.getOneCancelsTheOtherOrdersAtRate(t.Context(), 0, "", getOneCancelsTheOtherListRate)
		require.ErrorIs(t, err, order.ErrOrderIDNotSet, "getOneCancelsTheOtherOrdersAtRate must require an ID")
		assert.Nil(t, result, "getOneCancelsTheOtherOrdersAtRate should return no order list")
		assert.Zero(t, sent(), "getOneCancelsTheOtherOrdersAtRate should send nothing")
	})

	// GetOneCancelsTheOtherOrders looks a list up on the IP pool, and an untyped cancellation on the cancel pool
	for _, tc := range []struct {
		name              string
		orderListID       uint64
		listClientOrderID string
		limit             request.EndpointLimit
		query             string
	}{
		{"order list ID", 27, "", getOneCancelsTheOtherListRate, "orderListId=27"},
		{"order list ID for a cancellation", 27, "", spotCancelLookupRate, "orderListId=27"},
		{"largest order list ID", 18446744073709551615, "", getOneCancelsTheOtherListRate, "orderListId=18446744073709551615"},
		{"list client order ID", 0, "gct-list-1", getOneCancelsTheOtherListRate, "origClientOrderId=gct-list-1"},
		{"list client order ID for a cancellation", 0, "gct-list-1", spotCancelLookupRate, "origClientOrderId=gct-list-1"},
		{"both IDs", 27, "gct-list-1", getOneCancelsTheOtherListRate, "orderListId=27&origClientOrderId=gct-list-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exp := &OneCancelsTheOtherOrderResponse{
				OrderListID: 27, ContingencyType: "OCO", ListStatusType: "EXEC_STARTED", ListOrderStatus: "EXECUTING",
				ListClientOrderID: "gct-list-1", TransactionTime: types.Time(time.UnixMilli(1565245913483)), Symbol: "LTCBTC",
				Orders: []OrderListOrder{{Symbol: "LTCBTC", OrderID: 5, ClientOrderID: "gct-take"}, {Symbol: "LTCBTC", OrderID: 4, ClientOrderID: "gct-stop"}},
			}
			if tc.orderListID != 0 {
				exp.OrderListID = tc.orderListID
			}
			reply := `{"orderListId":` + strconv.FormatUint(exp.OrderListID, 10) + `,"contingencyType":"OCO","listStatusType":"EXEC_STARTED","listOrderStatus":"EXECUTING","listClientOrderId":"gct-list-1","transactionTime":1565245913483,"symbol":"LTCBTC","orders":[{"symbol":"LTCBTC","orderId":5,"clientOrderId":"gct-take"},{"symbol":"LTCBTC","orderId":4,"clientOrderId":"gct-stop"}]}`
			ex, sent := newExactRequestsExchange(t, exactRequest{"signed GET sapi.test/api/v3/orderList?" + tc.query, reply})
			limitRequestsTo(t, ex, tc.limit)
			result, err := ex.getOneCancelsTheOtherOrdersAtRate(t.Context(), tc.orderListID, tc.listClientOrderID, tc.limit)
			require.NoError(t, err, "getOneCancelsTheOtherOrdersAtRate must not error")
			assert.Equal(t, exp, result, "getOneCancelsTheOtherOrdersAtRate should return the order list asked for")
			assert.Equal(t, 1, sent(), "getOneCancelsTheOtherOrdersAtRate should send one request")
		})
	}
	for _, tc := range []struct {
		name    string
		reply   string
		refusal *APIError
	}{
		{"an order list refused as not existing", `{"code":-2011,"msg":"Order list does not exist."}`, &APIError{Code: -2011, Message: "Order list does not exist."}},
		{"a lookup refused for its timestamp", `{"code":-1021,"msg":"Timestamp for this request is outside of the recvWindow."}`, &APIError{Code: -1021, Message: "Timestamp for this request is outside of the recvWindow."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, _ := newExactRequestsExchange(t, exactRequest{"signed GET sapi.test/api/v3/orderList?orderListId=1", tc.reply})
			result, err := ex.getOneCancelsTheOtherOrdersAtRate(t.Context(), 1, "", getOneCancelsTheOtherListRate)
			var apiErr *APIError
			require.ErrorAs(t, err, &apiErr, "getOneCancelsTheOtherOrdersAtRate must return the refusal")
			assert.Equal(t, tc.refusal, apiErr, "getOneCancelsTheOtherOrdersAtRate should return the refusal as sent")
			assert.ErrorIs(t, err, request.ErrBadStatus, "getOneCancelsTheOtherOrdersAtRate should return the refusal's HTTP status")
			assert.Nil(t, result, "getOneCancelsTheOtherOrdersAtRate should return no order list")
		})
	}

	t.Run("mocked or live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		if mockTests && !e.HTTPRecording {
			result, err := e.getOneCancelsTheOtherOrdersAtRate(t.Context(), 123456, "h2USkA5YQpaXHPIrkd96xE", spotCancelLookupRate)
			require.NoError(t, err, "getOneCancelsTheOtherOrdersAtRate must not error")
			exp := &OneCancelsTheOtherOrderResponse{
				OrderListID: 123456, ContingencyType: "OCO", ListStatusType: "EXEC_STARTED", ListOrderStatus: "EXECUTING",
				ListClientOrderID: "h2USkA5YQpaXHPIrkd96xE", TransactionTime: types.Time(time.UnixMilli(1791284811009)), Symbol: "LTCBTC",
				Orders: []OrderListOrder{{Symbol: "LTCBTC", OrderID: 4, ClientOrderID: "qD1gy3kc3Gx0rihm9Y3xwS"}, {Symbol: "LTCBTC", OrderID: 5, ClientOrderID: "ARzZ9I00CPM8i3NhmU9Ega"}},
			}
			assert.Equal(t, exp, result, "getOneCancelsTheOtherOrdersAtRate should decode every field")
			return
		}
		// liveTestOrderListID is the order list ID of a spot order list of the account's. Please supply your own for live
		// testing
		liveTestOrderListID := uint64(0)
		if liveTestOrderListID == 0 {
			t.Skip("liveTestOrderListID names no order list of the account's to look up")
		}
		result, err := e.getOneCancelsTheOtherOrdersAtRate(t.Context(), liveTestOrderListID, "", spotCancelLookupRate)
		require.NoError(t, err, "getOneCancelsTheOtherOrdersAtRate must not error")
		require.NotNil(t, result, "getOneCancelsTheOtherOrdersAtRate must return the order list")
		assert.Equal(t, liveTestOrderListID, result.OrderListID, "getOneCancelsTheOtherOrdersAtRate should return the order list asked for")
		assert.NotEmpty(t, result.Orders, "getOneCancelsTheOtherOrdersAtRate should return the order list's orders")
	})
	t.Run("an order list Binance does not know", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("a stand-in case above refuses order list ID 1")
		}
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.getOneCancelsTheOtherOrdersAtRate(t.Context(), 1, "", getOneCancelsTheOtherListRate)
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "getOneCancelsTheOtherOrdersAtRate must return Binance's refusal")
		assert.Equalf(t, int64(-2011), apiErr.Code, "getOneCancelsTheOtherOrdersAtRate should be refused for the unknown order list, not for the request: %s", apiErr)
		assert.Nil(t, result, "getOneCancelsTheOtherOrdersAtRate should return no order list")
	})
}

func TestGetAllocations(t *testing.T) {
	t.Parallel()
	_, err := e.GetAllocations(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetAllocations must reject a nil request")
	_, err = e.GetAllocations(t.Context(), &AllocationsRequest{FromAllocationID: 10, OrderID: 10})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetAllocations must reject an empty pair")
	startTime, endTime := getTime()
	_, err = e.GetAllocations(t.Context(), &AllocationsRequest{Symbol: currency.NewBTCUSDT(), StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetAllocations must reject a start after the end")

	testRequestFields(t, exactRequest{"signed GET sapi.test/api/v3/myAllocations?fromAllocationId=9&limit=100&orderId=10&symbol=BTCUSDT", "[]"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetAllocations(ctx, &AllocationsRequest{Symbol: currency.NewBTCUSDT(), FromAllocationID: 9, Limit: 100, OrderID: 10})
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetAllocations(t.Context(), &AllocationsRequest{Symbol: spotTradablePair, StartTime: startTime, EndTime: endTime, FromAllocationID: 10, Limit: 10, OrderID: 10})
	require.NoError(t, err, "GetAllocations must not error")
	if mockTests && !e.HTTPRecording {
		exp := []AllocationResponse{
			{
				Symbol:          "BTCUSDT",
				AllocationID:    10,
				AllocationType:  "SOR",
				OrderID:         10,
				OrderListID:     -1,
				Price:           86168.14,
				Quantity:        0.4,
				QuoteQuantity:   34467.256,
				Commission:      0.0004,
				CommissionAsset: currency.BTC,
				Time:            types.Time(time.Unix(1744105000, 0)),
				IsBuyer:         true,
			},
			{
				Symbol:          "BTCUSDT",
				AllocationID:    11,
				AllocationType:  "SOR",
				OrderID:         10,
				OrderListID:     -1,
				Price:           86168.14,
				Quantity:        0.1,
				QuoteQuantity:   8616.814,
				Commission:      8.616814,
				CommissionAsset: currency.USDT,
				Time:            types.Time(time.UnixMilli(1744105000001)),
				IsMaker:         true,
				IsAllocator:     true,
			},
		}
		assert.Equal(t, exp, result, "GetAllocations should decode every field")
		return
	}
	assert.NotNil(t, result, "GetAllocations should return the allocations")
}

func TestGetPreventedMatches(t *testing.T) {
	t.Parallel()
	_, err := e.GetPreventedMatches(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetPreventedMatches must reject a nil request")
	_, err = e.GetPreventedMatches(t.Context(), &PreventedMatchesRequest{OrderID: 12, Limit: 10})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetPreventedMatches must reject an empty pair")
	_, err = e.GetPreventedMatches(t.Context(), &PreventedMatchesRequest{Symbol: currency.NewBTCUSDT()})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetPreventedMatches must reject a request without a prevented match or order ID")

	t.Run("match expiring both orders of an account in no trade group", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, err := w.Write([]byte(`[{"symbol":"BTCUSDT","preventedMatchId":2,"takerOrderId":12,"makerSymbol":"BTCUSDT","makerOrderId":3,"tradeGroupId":-1,"selfTradePreventionMode":"EXPIRE_BOTH","price":"86168.13","takerPreventedQuantity":"0.00042","makerPreventedQuantity":"0.00058","transactTime":1791284810512}]`))
			assert.NoError(t, err, "Write should not error")
		})
		result, err := ex.GetPreventedMatches(t.Context(), &PreventedMatchesRequest{Symbol: currency.NewBTCUSDT(), PreventedMatchID: 2})
		require.NoError(t, err, "GetPreventedMatches must not error for an account in no trade group")
		exp := []PreventedMatchResponse{
			{
				Symbol:                  "BTCUSDT",
				PreventedMatchID:        2,
				TakerOrderID:            12,
				MakerSymbol:             "BTCUSDT",
				MakerOrderID:            3,
				TradeGroupID:            -1,
				SelfTradePreventionMode: "EXPIRE_BOTH",
				Price:                   86168.13,
				TakerPreventedQuantity:  0.00042,
				MakerPreventedQuantity:  0.00058,
				TransactTime:            types.Time(time.UnixMilli(1791284810512)),
			},
		}
		assert.Equal(t, exp, result, "GetPreventedMatches should decode every field")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetPreventedMatches(t.Context(), &PreventedMatchesRequest{Symbol: spotTradablePair, OrderID: 12, FromPreventedMatchID: 1, Limit: 10})
	require.NoError(t, err, "GetPreventedMatches must not error")
	if mockTests && !e.HTTPRecording {
		exp := []PreventedMatchResponse{
			{
				Symbol:                  "BTCUSDT",
				PreventedMatchID:        1,
				TakerOrderID:            12,
				MakerSymbol:             "BTCUSDT",
				MakerOrderID:            3,
				TradeGroupID:            1,
				SelfTradePreventionMode: "EXPIRE_MAKER",
				Price:                   86168.13,
				MakerPreventedQuantity:  0.00058,
				TransactTime:            types.Time(time.UnixMilli(1791284810512)),
			},
		}
		assert.Equal(t, exp, result, "GetPreventedMatches should decode every field")
	} else {
		assert.NotNil(t, result, "GetPreventedMatches should return the prevented matches")
	}

	result, err = e.GetPreventedMatches(t.Context(), &PreventedMatchesRequest{Symbol: spotTradablePair, PreventedMatchID: 1})
	require.NoError(t, err, "GetPreventedMatches must not error")
	if mockTests && !e.HTTPRecording {
		exp := []PreventedMatchResponse{
			{
				Symbol:                  "BTCUSDT",
				PreventedMatchID:        1,
				TakerOrderID:            12,
				MakerSymbol:             "BTCUSDT",
				MakerOrderID:            3,
				TradeGroupID:            1,
				SelfTradePreventionMode: "EXPIRE_MAKER",
				Price:                   86168.13,
				MakerPreventedQuantity:  0.00058,
				TransactTime:            types.Time(time.UnixMilli(1791284810512)),
			},
		}
		assert.Equal(t, exp, result, "GetPreventedMatches should decode every field")
		return
	}
	assert.NotNil(t, result, "GetPreventedMatches should return the prevented matches")
}

func TestGetAccountTradeList(t *testing.T) {
	t.Parallel()
	_, err := e.GetAccountTradeList(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetAccountTradeList must reject a nil request")
	_, err = e.GetAccountTradeList(t.Context(), &AccountTradeListRequest{Limit: 10})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetAccountTradeList must reject an empty pair")
	startTime, endTime := getTime()
	_, err = e.GetAccountTradeList(t.Context(), &AccountTradeListRequest{Symbol: currency.NewBTCUSDT(), StartTime: endTime, EndTime: startTime, Limit: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetAccountTradeList must reject a start after the end")
	for bound, req := range map[string]*AccountTradeListRequest{
		"startTime": {Symbol: currency.NewBTCUSDT(), StartTime: time.UnixMilli(1744103854944)},
		"endTime":   {Symbol: currency.NewBTCUSDT(), EndTime: time.UnixMilli(1744103854944)},
	} {
		testRequestFields(t, exactRequest{"signed GET sapi.test/api/v3/myTrades?" + bound + "=1744103854944&symbol=BTCUSDT", "[]"}, func(ctx context.Context, ex *Exchange) (any, error) {
			return ex.GetAccountTradeList(ctx, req)
		})
	}

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetAccountTradeList(t.Context(), &AccountTradeListRequest{Symbol: spotTradablePair, StartTime: startTime, EndTime: endTime, Limit: 10})
	require.NoError(t, err, "GetAccountTradeList must not error")
	if mockTests && !e.HTTPRecording {
		exp := []AccountTradeResponse{
			{
				Symbol:          "BTCUSDT",
				ID:              28457,
				OrderID:         100234,
				OrderListID:     -1,
				Price:           86168.14,
				Quantity:        0.0015,
				QuoteQuantity:   129.25221,
				Commission:      0.12925221,
				CommissionAsset: currency.USDT,
				Time:            types.Time(time.Unix(1744105000, 0)),
				IsBuyer:         true,
				IsMaker:         true,
				IsBestMatch:     true,
			},
			{
				Symbol:          "BTCUSDT",
				ID:              28458,
				OrderID:         100235,
				OrderListID:     29,
				Price:           86168.13,
				Quantity:        0.0005,
				QuoteQuantity:   43.084065,
				Commission:      0.00004213,
				CommissionAsset: currency.BNB,
				Time:            types.Time(time.UnixMilli(1744105000001)),
				IsBestMatch:     true,
			},
		}
		assert.Equal(t, exp, result, "GetAccountTradeList should decode every field")
	} else {
		assert.NotNil(t, result, "GetAccountTradeList should return the trades")
	}

	result, err = e.GetAccountTradeList(t.Context(), &AccountTradeListRequest{Symbol: spotTradablePair, OrderID: 100234, FromID: 28457})
	require.NoError(t, err, "GetAccountTradeList must not error")
	if mockTests && !e.HTTPRecording {
		exp := []AccountTradeResponse{
			{
				Symbol:          "BTCUSDT",
				ID:              28457,
				OrderID:         100234,
				OrderListID:     -1,
				Price:           86168.14,
				Quantity:        0.0015,
				QuoteQuantity:   129.25221,
				Commission:      0.12925221,
				CommissionAsset: currency.USDT,
				Time:            types.Time(time.Unix(1744105000, 0)),
				IsBuyer:         true,
				IsMaker:         true,
				IsBestMatch:     true,
			},
		}
		assert.Equal(t, exp, result, "GetAccountTradeList should decode every field")
		return
	}
	assert.NotNil(t, result, "GetAccountTradeList should return the trades")
}

func TestGetOpenOneCancelsTheOtherList(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetOpenOneCancelsTheOtherList(t.Context())
	require.NoError(t, err, "GetOpenOneCancelsTheOtherList must not error")
	if mockTests && !e.HTTPRecording {
		exp := []OneCancelsTheOtherOrderResponse{
			{
				OrderListID:       31,
				ContingencyType:   "OCO",
				ListStatusType:    "EXEC_STARTED",
				ListOrderStatus:   "EXECUTING",
				ListClientOrderID: "wuB13fmulKj3YjdqWEcsnp",
				TransactionTime:   types.Time(time.UnixMilli(1791284811009)),
				Symbol:            "LTCBTC",
				Orders: []OrderListOrder{
					{
						Symbol:        "LTCBTC",
						OrderID:       4,
						ClientOrderID: "r3EH2N76dHfLoSZWIUw1bT",
					},
					{
						Symbol:        "LTCBTC",
						OrderID:       5,
						ClientOrderID: "Cv1SnyPD3qhqpbjpYEHbd2",
					},
				},
			},
		}
		assert.Equal(t, exp, result, "GetOpenOneCancelsTheOtherList should decode every field")
		return
	}
	assert.NotNil(t, result, "GetOpenOneCancelsTheOtherList should return the open order lists")
}

func TestGetCurrentOrderCountUsage(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetCurrentOrderCountUsage(t.Context())
	require.NoError(t, err, "GetCurrentOrderCountUsage must not error")
	if mockTests && !e.HTTPRecording {
		exp := []RateLimitItemResponse{
			{
				RateLimitType:  "ORDERS",
				Interval:       "SECOND",
				IntervalNumber: 10,
				Limit:          50,
				Count:          3,
			},
			{
				RateLimitType:  "ORDERS",
				Interval:       "DAY",
				IntervalNumber: 1,
				Limit:          160000,
				Count:          1290,
			},
		}
		assert.Equal(t, exp, result, "GetCurrentOrderCountUsage should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetCurrentOrderCountUsage should return the unfilled order counts")
}

func TestFormatWithdrawPermissions(t *testing.T) {
	t.Parallel()
	expectedResult := exchange.AutoWithdrawCryptoText + " & " + exchange.NoFiatWithdrawalsText
	withdrawPermissions := e.FormatWithdrawPermissions()
	require.Equal(t, expectedResult, withdrawPermissions, "FormatWithdrawPermissions must return the withdrawal permissions")
}

// newTestServerExchange returns an exchange with placeholder credentials whose spot REST URL points at a test server
// running handler
func newTestServerExchange(t *testing.T, handler http.HandlerFunc) *Exchange {
	t.Helper()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.Name = t.Name()
	ex.API.AuthenticatedSupport = true
	ex.SetCredentials(&accounts.Credentials{Key: "test-api-key", Secret: "test-api-secret"})
	server := httptest.NewTestServer(t, capRequests(t, handler))
	require.NoError(t, ex.SetHTTPClient(callerContextClient(t, server.Client())), "SetHTTPClient must not error")
	require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
	require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpotSupplementary.String(), server.URL), "SetRunningURL must not error")
	return ex
}

// callerContextClient returns client, which then fails the test on a request whose context never ends, such as a
// background context or one detached from the caller's without a timeout of its own. The balance refresh a stream event
// starts outlives the event, so requests for futures and options balances may have such a context
func callerContextClient(t *testing.T, client *http.Client) *http.Client {
	t.Helper()
	transport, ok := client.Transport.(*http.Transport)
	require.True(t, ok, "the client must use an http.Transport")
	// The transport is given each request on asking for its proxy. Wrapping the transport instead would keep
	// SetHTTPClientTimeout from setting its timeout
	transport.Proxy = func(r *http.Request) (*url.URL, error) {
		if !slices.Contains([]string{"/fapi/v3/balance", "/dapi/v1/account", "/eapi/v1/marginAccount"}, r.URL.Path) {
			assert.NotNilf(t, r.Context().Done(), "%s %s should be sent with a context that can end", r.Method, r.URL.Path)
		}
		return http.ProxyURL(nil)(r)
	}
	return client
}

// limitRequestsTo leaves ex's requester the rate limit usable alone, so that a request drawing on any other fails before
// it is sent, as a requester whose limiter is disabled still requires the request's limit to be defined
func limitRequestsTo(t *testing.T, ex *Exchange, usable request.EndpointLimit) {
	t.Helper()
	definitions := ex.Requester.GetRateLimiterDefinitions()
	require.Contains(t, definitions, usable, "the usable rate limit must be defined")
	request.WithLimiter(request.RateLimitDefinitions{usable: definitions[usable]})(ex.Requester)
}

// newSingleAssetExchange returns an exchange whose only pair format is an uppercase request format for asset a, so
// formatting a symbol for any other asset errors
func newSingleAssetExchange(t *testing.T, a asset.Item) *Exchange {
	t.Helper()
	ex := new(Exchange)
	require.NoError(t, ex.CurrencyPairs.StoreFormat(a, &currency.PairFormat{Uppercase: true}, false), "StoreFormat must not error")
	return ex
}

// exactRequest is a request a test expects, without its recvWindow, signature and timestamp, and the reply it gets, such
// as {"GET fapi.test/fapi/v1/premiumIndex?symbol=BTCUSDT", "{}"}. A signed request starts with "signed "
type exactRequest struct{ request, reply string }

// newExactRequestsExchange returns a test exchange whose requests must be exactly wants, in order, and a function
// reporting how many were sent. Each endpoint has a host of its own, and a reply that is a Binance error is sent with a
// 400 status
func newExactRequestsExchange(t *testing.T, wants ...exactRequest) (ex *Exchange, sent func() int) {
	t.Helper()
	var count atomic.Int32
	ex = newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		got := r.Method + " " + r.Host + r.URL.Path
		if query := unsignedQuery(r).Encode(); query != "" {
			got += "?" + query
		}
		if r.URL.Query().Has("signature") {
			got = "signed " + got
		}
		i := int(count.Add(1)) - 1
		if !assert.Lessf(t, i, len(wants), "%s should not be sent", got) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		assert.Equalf(t, wants[i].request, got, "request %d should be the expected one", i)
		if strings.HasPrefix(wants[i].reply, `{"code":-`) {
			w.WriteHeader(http.StatusBadRequest)
		}
		_, err := w.Write([]byte(wants[i].reply))
		assert.NoError(t, err, "Write should not error")
	})
	for u, host := range map[exchange.URL]string{
		exchange.RestSpotSupplementary:    "sapi.test",
		exchange.RestFuturesSupplementary: "papi.test",
		exchange.RestUSDTMargined:         "fapi.test",
		exchange.RestCoinMargined:         "dapi.test",
		exchange.RestOptions:              "eapi.test",
	} {
		require.NoErrorf(t, ex.API.Endpoints.SetRunningURL(u.String(), "http://"+host), "SetRunningURL must not error for %s", u)
	}
	return ex, func() int { return int(count.Load()) }
}

// testRequestFields runs send in a subtest named after the query of want, against a test server that reports any other
// request. So a misspelt field fails, and so do two whose values are swapped when want gives them different ones
func testRequestFields(t *testing.T, want exactRequest, send func(context.Context, *Exchange) (any, error)) {
	t.Helper()
	_, query, _ := strings.Cut(want.request, "?")
	t.Run(query, func(t *testing.T) {
		t.Parallel()
		ex, sent := newExactRequestsExchange(t, want)
		_, err := send(t.Context(), ex)
		require.NoError(t, err, "the request must not error")
		assert.Equal(t, 1, sent(), "one request should be sent")
	})
}

// argumentFiller fills the arguments of a method and the fields of its request type, and keeps text to look for in the
// request, such as a pair's base. Some values, such as flags that aren't optional, have none
type argumentFiller struct {
	flag    bool           // The value of every flag
	without []reflect.Type // Types left empty, as some arguments cannot be sent together
	omit    int            // The place in sent of one argument to leave empty, counted from 1, or 0 for none
	sent    []string
}

func (f *argumentFiller) fill(v reflect.Value) {
	if v.Type() == reflect.TypeFor[PriceMatch]() || slices.Contains(f.without, v.Type()) { // A price match replaces the price
		return
	}
	n := len(f.sent)
	coin := fmt.Sprintf("COIN%02d", n)
	var sent string
	switch arg := v.Addr().Interface().(type) {
	case *currency.Pair:
		*arg, sent = currency.NewPair(currency.NewCode(coin), currency.USDT), coin
	case *currency.Code:
		*arg, sent = currency.NewCode(coin), coin
	case *asset.Item:
		*arg = asset.Spot
	case *order.Side:
		*arg = order.Buy
	case *kline.Interval:
		*arg, sent = kline.OneMin, "1m"
	case *time.Duration:
		*arg = time.Hour
	case *map[string]any:
		*arg, sent = map[string]any{"field": "answer"}, "answer"
	case *time.Time:
		*arg = time.Now().Add(time.Duration(n-30) * time.Hour)
		sent = strconv.FormatInt(arg.UnixMilli(), 10)
	default:
		switch v.Kind() {
		case reflect.Pointer:
			v.Set(reflect.New(v.Type().Elem()))
			f.fill(v.Elem())
			if v.Elem().Kind() == reflect.Bool && len(f.sent) != f.omit {
				f.sent[n] = strconv.FormatBool(f.flag) // Sent when false too, as Binance's default can be true
			} else if v.Elem().IsZero() {
				v.SetZero()
			}
			return
		case reflect.Slice:
			v.Set(reflect.MakeSlice(v.Type(), 1, 1))
			f.fill(v.Index(0))
			if v.Index(0).IsZero() {
				v.SetZero()
			}
			return
		case reflect.Struct:
			for _, field := range v.Fields() {
				f.fill(field)
			}
			return
		case reflect.Bool:
			v.SetBool(f.flag)
		case reflect.String:
			sent = "user" + strconv.Itoa(n) + "@example.com" // Some are email addresses
			v.SetString(sent)
		case reflect.Uint64:
			v.SetUint(1<<53 + 2*uint64(n) + 1) // One that a float64 rounds
			sent = strconv.FormatUint(v.Uint(), 10)
		case reflect.Float64:
			v.SetFloat(1 + float64(n+1)/1024)
			sent = strconv.FormatFloat(v.Float(), 'f', -1, 64)
		}
	}
	if n+1 == f.omit {
		v.SetZero()
		sent = ""
	}
	f.sent = append(f.sent, sent)
}

// TestRequestMethods checks that the exported request methods which IBotExchange lacks, apart from those that take an
// interface or a function, return a refusal, simulated over HTTP or the WebSocket API. No request may hold a blank or a
// zero value but those in zeros. The request of each method that isn't in partial must also hold the text argumentFiller
// keeps, and so must those it sends with one argument left out. Each call has a caller's key, and no request may hold the
// exchange's own
func TestRequestMethods(t *testing.T) {
	t.Parallel()
	const refusal = `{"code":-1102,"msg":"refused"}`
	unsent := []string{
		"AreCredentialsValid", "GetCachedOpenInterest", "GetFee", "InitiateRateLimit", // Need not send a request
		"PlaceLimitOrder", "SendQuoteRequest", // Take one of two amounts
	}
	partial := []string{
		"CoinMarginedFuturesCancelAlgoOrder", "CoinMarginedFuturesQueryAlgoOrder", "USDTMarginedFuturesCancelAlgoOrder", "USDTMarginedFuturesQueryAlgoOrder", // Send one of two IDs
		"GetEOptionsOpenInterests", // Sends a date
		"MarginAccountBorrowRepay", // Sends a symbol for isolated margin alone
	}
	// A countdown of 0 turns it off, a transaction type and an hour can be 0, and the market maker protection's times are always sent
	zeros := regexp.MustCompile(`\b(countdownTime|transactionType|subscriptionStartTime|windowTimeInMilliseconds|frozenTimeInMilliseconds)=0\b`)
	attempts := [][]reflect.Type{
		nil,
		{reflect.TypeFor[string]()},
		{reflect.TypeFor[uint64]()},
		{reflect.TypeFor[currency.Code]()},
		{reflect.TypeFor[currency.Pair]()},
		{reflect.TypeFor[currency.Pairs]()},
		{reflect.TypeFor[currency.Code](), reflect.TypeFor[uint64]()},
	}
	wrapper := reflect.TypeFor[exchange.IBotExchange]()
	for method := range reflect.TypeFor[*Exchange]().Methods() {
		in := slices.Collect(method.Type.Ins())
		if _, ok := wrapper.MethodByName(method.Name); ok || slices.Contains(unsent, method.Name) || len(in) < 2 || in[1] != reflect.TypeFor[context.Context]() ||
			slices.ContainsFunc(in[2:], func(arg reflect.Type) bool { return arg.Kind() == reflect.Interface || arg.Kind() == reflect.Func }) {
			continue
		}
		flags := []bool{false}
		if slices.Contains(in, reflect.TypeFor[bool]()) { // Some send a different request when the flag is set
			flags = append(flags, true)
		}
		for _, flag := range flags {
			t.Run(fmt.Sprintf("%s/flag %t", method.Name, flag), func(t *testing.T) {
				t.Parallel()
				requests := make(chan string, 100) // As many as newTradingTestExchange lets through
				record := func(got string) {
					// Matches a query's key=value and a WebSocket request's key:value
					assert.NotRegexp(t, `[=:][0.]*([] &]|$)`, zeros.ReplaceAllString(got, ""), "a request should leave out the key of an empty argument")
					assert.NotContains(t, got, "test-key", "a request should not hold the exchange's own key")
					requests <- got
				}
				ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					got, err := url.QueryUnescape(r.URL.String())
					assert.NoError(t, err, "QueryUnescape should not error")
					record(r.Header.Get("X-MBX-APIKEY") + " " + got)
					if payload, signature, signed := strings.Cut(r.URL.RawQuery, "&signature="); signed {
						assert.Equal(t, hmacSignature("other-secret", payload), signature, "a request should be signed with its caller's secret")
					}
					w.WriteHeader(http.StatusBadRequest)
					_, err = w.Write([]byte(refusal))
					assert.NoError(t, err, "Write should not error")
				})
				if strings.Contains(method.Name, "Websocket") { // A mock websocket can keep its exchange in memory after the test
					useMockWebsocket(t, ex, ex.spotWebsocketAPIConnectionSetup(ex.Config), wsAPIMock)
					require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
					ex.wsAPI.set(&answeredConnection{answer: func(_ context.Context, _ request.EndpointLimit, _, payload any) ([]byte, error) {
						record(fmt.Sprint(payload))
						return []byte(`{"status":400,"error":` + refusal + `}`), nil
					}}, time.Minute)
				}
				ctx := clientContexts["another account's credentials"](t.Context())
				call := func(arguments *argumentFiller) []reflect.Value {
					args := []reflect.Value{reflect.ValueOf(ex), reflect.ValueOf(ctx)}
					for _, arg := range in[2:] {
						v := reflect.New(arg).Elem()
						arguments.fill(v)
						args = append(args, v)
					}
					if method.Type.IsVariadic() {
						return method.Func.CallSlice(args)
					}
					return method.Func.Call(args)
				}
				var arguments *argumentFiller
				var out []reflect.Value
				for i := 0; i < len(attempts) && len(requests) == 0; i++ {
					arguments = &argumentFiller{flag: flag, without: attempts[i]}
					out = call(arguments)
				}
				require.Len(t, requests, 1, "one request must be sent")
				err, _ := reflect.TypeAssert[error](out[len(out)-1])
				assert.ErrorContains(t, err, "refused", "the refusal should be returned")
				if slices.Contains(partial, method.Name) {
					return
				}
				got := <-requests
				for _, arg := range arguments.sent {
					assert.Contains(t, got, arg, "the request should hold the text kept for its arguments")
				}
				flagsSent, falseSent := strings.Count(strings.ToLower(got), "true"), strings.Count(got, "false")
				if !flag && method.Name != "EnableFuturesForSubAccount" { // Has no flag, and always sends true
					assert.Zero(t, flagsSent, "the request should not set a flag that is false")
				}
				for i, omitted := range arguments.sent {
					rest := &argumentFiller{flag: flag, without: arguments.without, omit: i + 1}
					call(rest)
					if len(requests) == 0 { // Some requests need the argument
						continue
					}
					got := <-requests
					for _, arg := range rest.sent {
						assert.Containsf(t, got, arg, "the request without argument %d should hold the text kept for the others", rest.omit)
					}
					if omitted == "false" { // An optional flag
						assert.Equalf(t, falseSent-1, strings.Count(got, omitted), "the request without argument %d should leave out its flag", rest.omit)
					}
					if !flag || omitted != "" { // With its flag set, only the flag itself has no text
						assert.Equalf(t, flagsSent, strings.Count(strings.ToLower(got), "true"), "the request without argument %d should keep its flags", rest.omit)
					}
				}
			})
		}
	}
}

// testRouteRequest sends a request with send to a test server exchange replying with reply, whose requester holds only
// the given rate limit, and checks one request goes out to method and path on the spot supplementary endpoint's host.
// The test server answers every host, so the host tells that endpoint apart from the others
func testRouteRequest(t *testing.T, method, path string, limit request.EndpointLimit, reply string, send func(context.Context, *Exchange) error) {
	t.Helper()
	var (
		mu    sync.Mutex
		hosts []string
	)
	ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hosts = append(hosts, r.Host)
		mu.Unlock()
		assert.Equal(t, method, r.Method, "the request should use the route's method")
		assert.Equal(t, path, r.URL.Path, "the request should be sent to the route's path")
		_, _ = w.Write([]byte(reply))
	})
	endpoint, err := ex.API.Endpoints.GetURL(exchange.RestSpotSupplementary)
	require.NoError(t, err, "GetURL must not error")
	endpointURL, err := url.Parse(endpoint)
	require.NoError(t, err, "the spot supplementary URL must parse")
	limitRequestsTo(t, ex, limit)
	require.NoError(t, send(t.Context(), ex), "the request must go out on the route's limit")
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{endpointURL.Host}, hosts, "the route should send one request, to the spot supplementary endpoint's host")
}

// capRequests fails a test whose fake venue is asked for more requests than any test needs, as a pager that never stops
// would ask, rather than letting the test run until go test's timeout
func capRequests(t *testing.T, handler http.HandlerFunc) http.HandlerFunc {
	t.Helper()
	var requests atomic.Int32
	return func(w http.ResponseWriter, r *http.Request) {
		if n := requests.Add(1); n > 100 {
			if n == 101 { // Reported once, as a pager that ignores the refusal asks without end
				assert.Failf(t, "too many requests", "%s should not be requested %d times", r.URL.Path, n)
			}
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		handler(w, r)
	}
}

func TestSendHTTPRequest(t *testing.T) {
	t.Parallel()
	ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method, "SendHTTPRequest should send a GET request")
		assert.Equal(t, "/api/v3/avgPrice", r.URL.Path, "SendHTTPRequest should request the path")
		assert.Equal(t, "symbol=BTCUSDT", r.URL.RawQuery, "SendHTTPRequest should send the query unchanged")
		assert.Empty(t, r.Header.Get("X-MBX-APIKEY"), "SendHTTPRequest should not send the API key")
		_, err := w.Write([]byte(`{"mins":5,"price":"86164.33298681","closeTime":1791284810512}`))
		assert.NoError(t, err, "Write should not error")
	})
	var result *AveragePriceResponse
	require.NoError(t, ex.SendHTTPRequest(t.Context(), exchange.RestSpotSupplementary, "/api/v3/avgPrice?symbol=BTCUSDT", spotDefaultRate, &result), "SendHTTPRequest must not error")
	exp := &AveragePriceResponse{IntervalInMinutes: 5, Price: 86164.33298681, CloseTime: types.Time(time.UnixMilli(1791284810512))}
	assert.Equal(t, exp, result, "SendHTTPRequest should decode the response")

	t.Run("an endpoint without a URL", func(t *testing.T) {
		t.Parallel()
		err := ex.SendHTTPRequest(t.Context(), exchange.ChainAnalysis, "/api/v3/avgPrice", spotDefaultRate, nil)
		assert.ErrorIs(t, err, exchange.ErrEndpointPathNotFound, "SendHTTPRequest should refuse it")
	})
}

func TestSendRequest(t *testing.T) {
	t.Parallel()
	t.Run("error response", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name       string
			statusCode int
			body       string
			errs       []error
			notErrs    []error
			msg        string
		}{
			{
				name:       "mapped invalid symbol code",
				statusCode: http.StatusBadRequest,
				body:       `{"code":-1121,"msg":"Invalid symbol."}`,
				errs:       []error{errAPIResponse, currency.ErrPairNotFound, request.ErrBadStatus},
				msg:        "code -1121 msg Invalid symbol.",
			},
			{
				name:       "mapped unauthorised code",
				statusCode: http.StatusUnauthorized,
				body:       `{"code":-1002,"msg":"You are not authorized to execute this request."}`,
				errs:       []error{errAPIResponse, request.ErrAuthRequestFailed, request.ErrBadStatus},
				msg:        "code -1002 msg You are not authorized to execute this request.",
			},
			{
				name:       "mapped unknown order code",
				statusCode: http.StatusBadRequest,
				body:       `{"code":-2013,"msg":"Order does not exist."}`,
				errs:       []error{errAPIResponse, order.ErrOrderNotFound, request.ErrBadStatus},
				msg:        "code -2013 msg Order does not exist.",
			},
			{
				name:       "unmapped code",
				statusCode: http.StatusBadRequest,
				body:       `{"code":-1100,"msg":"Illegal characters found in parameter 'symbols'."}`,
				errs:       []error{errAPIResponse, request.ErrBadStatus},
				notErrs:    []error{currency.ErrPairNotFound, request.ErrAuthRequestFailed, order.ErrOrderNotFound},
				msg:        "code -1100 msg Illegal characters found in parameter 'symbols'.",
			},
			{
				name:       "negative code with a success status",
				statusCode: http.StatusOK,
				body:       `{"code":-2011,"msg":"Unknown order sent."}`,
				errs:       []error{errAPIResponse},
				notErrs:    []error{request.ErrBadStatus},
				msg:        "code -2011 msg Unknown order sent.",
			},
			{
				name:       "error status without an error object",
				statusCode: http.StatusInternalServerError,
				body:       `{"someField":"value"}`,
				errs:       []error{request.ErrBadStatus},
				notErrs:    []error{errAPIResponse},
			},
			{
				name:       "error status without a JSON body",
				statusCode: http.StatusBadGateway,
				body:       `<html><body>Bad Gateway</body></html>`,
				errs:       []error{request.ErrBadStatus},
				notErrs:    []error{errAPIResponse},
			},
			{
				name:       "null body",
				statusCode: http.StatusOK,
				body:       `null`,
				errs:       []error{common.ErrNoResponse},
				notErrs:    []error{errAPIResponse},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(tc.statusCode)
					_, err := w.Write([]byte(tc.body))
					assert.NoError(t, err, "Write should not error")
				})
				var result *ErrResponse
				err := ex.SendHTTPRequest(t.Context(), exchange.RestSpotSupplementary, "/api/v3/time", spotDefaultRate, &result)
				require.Error(t, err, "SendHTTPRequest must error")
				for _, want := range tc.errs {
					require.ErrorIs(t, err, want, "SendHTTPRequest must return the expected error")
				}
				for _, unwanted := range tc.notErrs {
					assert.NotErrorIs(t, err, unwanted, "SendHTTPRequest should not return an unrelated error")
				}
				if tc.msg != "" {
					assert.ErrorContains(t, err, tc.msg, "SendHTTPRequest should report the code and message")
				}
			})
		}
	})

	t.Run("undecodable response", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, err := w.Write([]byte(`[]`))
			assert.NoError(t, err, "Write should not error")
		})
		var result *ErrResponse
		exp := json.Unmarshal([]byte(`[]`), &result)
		require.Error(t, exp, "Unmarshal must error")
		for name, err := range map[string]error{
			"SendHTTPRequest":       ex.SendHTTPRequest(t.Context(), exchange.RestSpotSupplementary, "/api/v3/time", spotDefaultRate, &result),
			"SendAPIKeyHTTPRequest": ex.SendAPIKeyHTTPRequest(t.Context(), exchange.RestSpotSupplementary, http.MethodGet, "/api/v3/time", spotDefaultRate, &result),
			"SendAuthHTTPRequest":   ex.SendAuthHTTPRequest(t.Context(), exchange.RestSpotSupplementary, http.MethodGet, "/api/v3/time", nil, spotDefaultRate, &result),
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				assert.EqualError(t, err, exp.Error(), "the decoder's error should be returned")
			})
		}
	})

	t.Run("success message", func(t *testing.T) {
		t.Parallel()
		for _, body := range []string{`{"code":200,"msg":"success"}`, `{"code":0,"msg":"success"}`} {
			t.Run(body, func(t *testing.T) {
				t.Parallel()
				ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
					_, err := w.Write([]byte(body))
					assert.NoError(t, err, "Write should not error")
				})
				var result *ErrResponse
				require.NoError(t, ex.SendHTTPRequest(t.Context(), exchange.RestSpotSupplementary, "/sapi/v1/test", spotDefaultRate, &result), "SendHTTPRequest must not error")
				require.NotNil(t, result, "SendHTTPRequest must decode the response")
				assert.Equal(t, "success", result.Message, "SendHTTPRequest should decode the message")
			})
		}
	})
}

func TestCheckErrorResponse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
		exp  error
	}{
		{"empty body", ``, nil},
		{"null body", `null`, nil},
		{"array body", `[{"symbol":"BTCUSDT","orderId":11}]`, nil},
		{"HTML body", `<html><body>Bad Gateway</body></html>`, nil},
		{"truncated error object", `{"code":-1121,"msg":`, nil},
		{"object without a code", `{"mins":5,"price":"86164.33298681","closeTime":1791284810512}`, nil},
		{"success code", `{"code":200,"msg":"success"}`, nil},
		{"zero code", `{"code":0,"msg":"success"}`, nil},
		{"negative code", `{"code":-1121,"msg":"Invalid symbol."}`, &APIError{Code: -1121, Message: "Invalid symbol."}},
		{
			"negative code with data",
			`{"code":-2022,"msg":"Order cancel-replace failed.","data":{"cancelResult":"FAILURE","newOrderResult":"NOT_ATTEMPTED"}}`,
			&APIError{Code: -2022, Message: "Order cancel-replace failed.", Data: json.RawMessage(`{"cancelResult":"FAILURE","newOrderResult":"NOT_ATTEMPTED"}`)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := checkErrorResponse(json.RawMessage(tc.body))
			if tc.exp != nil {
				require.ErrorIs(t, err, errAPIResponse, "checkErrorResponse must return an API error for a negative code")
			}
			assert.Equal(t, tc.exp, err, "checkErrorResponse should return the code, message and data of an error object with a negative code, and nothing for any other body")
		})
	}
}

func TestSendAuthHTTPRequest(t *testing.T) {
	t.Parallel()
	t.Run("refused before sending", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, func(http.ResponseWriter, *http.Request) {
			assert.Fail(t, "a refused request should not be sent")
		})
		ex.SetCredentials(&accounts.Credentials{})
		err := ex.SendAuthHTTPRequest(t.Context(), exchange.RestSpotSupplementary, http.MethodGet, "/api/v3/account", nil, spotDefaultRate, nil)
		assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "SendAuthHTTPRequest should refuse a request without credentials")
		err = ex.SendAuthHTTPRequest(t.Context(), exchange.ChainAnalysis, http.MethodGet, "/api/v3/account", nil, spotDefaultRate, nil)
		assert.ErrorIs(t, err, exchange.ErrEndpointPathNotFound, "SendAuthHTTPRequest should refuse an endpoint without a URL")
	})

	for _, tc := range []struct {
		name       string
		method     string
		recvWindow string
		exp        string
	}{
		{name: "default receive window", method: http.MethodDelete, exp: "5000"},
		{name: "receive window set by the caller", method: http.MethodPost, recvWindow: "10000", exp: "10000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, tc.method, r.Method, "SendAuthHTTPRequest should send the method")
				assert.Equal(t, "/api/v3/order", r.URL.Path, "SendAuthHTTPRequest should request the path")
				assert.Equal(t, "test-api-key", r.Header.Get("X-MBX-APIKEY"), "SendAuthHTTPRequest should send the API key")
				payload, signature, found := strings.Cut(r.URL.RawQuery, "&signature=")
				assert.True(t, found, "SendAuthHTTPRequest should send the signature last")
				assert.Equal(t, hmacSignature("test-api-secret", payload), signature, "SendAuthHTTPRequest should sign the encoded parameters with HMAC-SHA256")
				assert.Contains(t, payload, url.Values{"symbols": {`["BTCUSDT","ETHUSDT"]`}}.Encode(), "SendAuthHTTPRequest should sign and send the percent-encoded parameters")
				query := r.URL.Query()
				assert.Equal(t, `["BTCUSDT","ETHUSDT"]`, query.Get("symbols"), "SendAuthHTTPRequest should send the parameters")
				assert.Equal(t, tc.exp, query.Get("recvWindow"), "SendAuthHTTPRequest should send the receive window")
				timestamp, err := strconv.ParseInt(query.Get("timestamp"), 10, 64)
				assert.NoError(t, err, "ParseInt should not error")
				assert.WithinDuration(t, time.Now(), time.UnixMilli(timestamp), time.Minute, "SendAuthHTTPRequest should send the current timestamp")
				_, err = w.Write([]byte(`{"code":200,"msg":"success"}`))
				assert.NoError(t, err, "Write should not error")
			})
			params := url.Values{}
			params.Set("symbols", `["BTCUSDT","ETHUSDT"]`)
			if tc.recvWindow != "" {
				params.Set("recvWindow", tc.recvWindow)
			}
			var result *ErrResponse
			require.NoError(t, ex.SendAuthHTTPRequest(t.Context(), exchange.RestSpotSupplementary, tc.method, "/api/v3/order", params, spotDefaultRate, &result), "SendAuthHTTPRequest must not error")
			assert.Equal(t, &ErrResponse{Code: 200, Message: "success"}, result, "SendAuthHTTPRequest should decode the response")
		})
	}
}

func TestSendAPIKeyHTTPRequest(t *testing.T) {
	t.Parallel()
	ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPut, r.Method, "SendAPIKeyHTTPRequest should send the method")
		assert.Equal(t, "test-api-key", r.Header.Get("X-MBX-APIKEY"), "SendAPIKeyHTTPRequest should send the API key")
		assert.Equal(t, "listenKey=pqia91ma19a5s61cv6a81va65sdf19v8a65a1a5s61cv6a81va65sdf19v8a65a1", r.URL.RawQuery, "SendAPIKeyHTTPRequest should send neither a timestamp nor a signature")
		_, err := w.Write([]byte(`{}`))
		assert.NoError(t, err, "Write should not error")
	})
	var result *ErrResponse
	require.NoError(t, ex.SendAPIKeyHTTPRequest(t.Context(), exchange.RestSpotSupplementary, http.MethodPut, "/sapi/v1/userDataStream?listenKey=pqia91ma19a5s61cv6a81va65sdf19v8a65a1a5s61cv6a81va65sdf19v8a65a1", spotDefaultRate, &result), "SendAPIKeyHTTPRequest must not error")
	assert.Equal(t, &ErrResponse{}, result, "SendAPIKeyHTTPRequest should decode the response")

	t.Run("refused before sending", func(t *testing.T) {
		t.Parallel()
		ex.SetCredentials(&accounts.Credentials{})
		err := ex.SendAPIKeyHTTPRequest(t.Context(), exchange.RestSpotSupplementary, http.MethodPut, "/sapi/v1/userDataStream", spotDefaultRate, nil)
		assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "SendAPIKeyHTTPRequest should refuse a request without credentials")
		err = ex.SendAPIKeyHTTPRequest(t.Context(), exchange.ChainAnalysis, http.MethodPut, "/sapi/v1/userDataStream", spotDefaultRate, nil)
		assert.ErrorIs(t, err, exchange.ErrEndpointPathNotFound, "SendAPIKeyHTTPRequest should refuse an endpoint without a URL")
	})
}

func TestObjectOrArrayUnmarshalJSON(t *testing.T) {
	t.Parallel()
	exp := objectOrArray[SymbolPriceResponse]{{Symbol: "BTCUSDT", Price: 86168.13}, {Symbol: "ETHUSDT", Price: 2713.26}}
	var result objectOrArray[SymbolPriceResponse]
	require.NoError(t, json.Unmarshal([]byte(`[{"symbol":"BTCUSDT","price":"86168.13000000"},{"symbol":"ETHUSDT","price":"2713.26000000"}]`), &result), "Unmarshal must not error for an array")
	assert.Equal(t, exp, result, "Unmarshal should decode every element of an array")

	result = nil
	require.NoError(t, json.Unmarshal([]byte(` {"symbol":"BTCUSDT","price":"86168.13000000"}`), &result), "Unmarshal must not error for an object")
	assert.Equal(t, exp[:1], result, "Unmarshal should decode an object into one element")

	assert.Error(t, json.Unmarshal([]byte(`{"symbol":1}`), &result), "Unmarshal should error for an invalid object")
	assert.Error(t, json.Unmarshal([]byte(`"BTCUSDT"`), &result), "Unmarshal should error for neither an object nor an array")
	assert.Error(t, json.Unmarshal([]byte(`[1]`), &result), "Unmarshal should error for an array of non-objects")
}

func TestCommaSeparatedUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var ids CommaSeparated[uint64]
	require.NoError(t, json.Unmarshal([]byte(`"12345677,12345678,12345679"`), &ids), "Unmarshal must not error for a list of IDs")
	assert.Equal(t, CommaSeparated[uint64]{12345677, 12345678, 12345679}, ids, "Unmarshal should decode every ID")
	require.NoError(t, json.Unmarshal([]byte(`"40"`), &ids), "Unmarshal must not error for a single ID")
	assert.Equal(t, CommaSeparated[uint64]{40}, ids, "Unmarshal should decode a single ID into one element")
	require.NoError(t, json.Unmarshal([]byte(`""`), &ids), "Unmarshal must not error for an empty list")
	assert.Empty(t, ids, "Unmarshal should decode an empty string into an empty list")
	assert.ErrorIs(t, json.Unmarshal([]byte(`"12345678,BTC"`), &ids), errInvalidListElement, "Unmarshal should reject an element that is not an ID")
	assert.Error(t, json.Unmarshal([]byte(`12345678`), &ids), "Unmarshal should error for a value that is not a string")

	var coins CommaSeparated[currency.Code]
	require.NoError(t, json.Unmarshal([]byte(`"BNB,BTC,ETH"`), &coins), "Unmarshal must not error for a list of coins")
	assert.Equal(t, CommaSeparated[currency.Code]{currency.BNB, currency.BTC, currency.ETH}, coins, "Unmarshal should decode every coin")

	var names CommaSeparated[string]
	require.NoError(t, names.UnmarshalJSON([]byte(`"BUSD,USDT,USDT-Earn,ETH"`)), "UnmarshalJSON must not error for a list of names")
	assert.Equal(t, CommaSeparated[string]{"BUSD", "USDT", "USDT-Earn", "ETH"}, names, "UnmarshalJSON should keep each name as sent")
}

func TestCheckListLength(t *testing.T) {
	t.Parallel()
	assert.NoError(t, checkListLength("orders", 5, 5), "checkListLength should accept a list at its maximum")
	err := checkListLength("orders", 6, 5)
	assert.ErrorIs(t, err, errTooManyItems, "checkListLength should refuse a list past its maximum")
	assert.ErrorContains(t, err, "6 orders, at most 5", "checkListLength should say how long the list is and may be")
}

// listLength returns the number of items in a list parameter, sent as a JSON array or comma separated
func listLength(tb testing.TB, value string) int {
	tb.Helper()
	if value == "" {
		return 0
	}
	if strings.HasPrefix(value, "[") {
		var items []json.RawMessage
		require.NoError(tb, json.Unmarshal([]byte(value), &items), "Unmarshal must not error for a JSON array parameter")
		return len(items)
	}
	return len(strings.Split(value, ","))
}

func TestListLengthLimits(t *testing.T) {
	t.Parallel()
	// Each list parameter with a documented maximum, or one Binance enforces, is sent whole at its maximum and refused
	// one item past it, before any request is made
	pairs := func(n int) currency.Pairs {
		p := make(currency.Pairs, n)
		for i := range p {
			p[i] = currency.NewPair(currency.NewCode("COIN"+strconv.Itoa(i)), currency.USDT)
		}
		return p
	}
	codes := func(n int) []currency.Code {
		c := make([]currency.Code, n)
		for i := range c {
			c[i] = currency.NewCode("COIN" + strconv.Itoa(i))
		}
		return c
	}
	ids := func(n int) []uint64 {
		id := make([]uint64, n)
		for i := range id {
			id[i] = uint64(i + 1)
		}
		return id
	}
	strs := func(n int) []string {
		s := make([]string, n)
		for i := range s {
			s[i] = "id" + strconv.Itoa(i)
		}
		return s
	}
	for _, tc := range []struct {
		name  string
		param string
		limit int
		reply string
		call  func(ctx context.Context, ex *Exchange, n int) error
	}{
		{"COIN-M Modify Multiple Orders", "batchOrders", 5, `[]`, func(ctx context.Context, ex *Exchange, n int) error {
			orders := make([]CoinMarginedFuturesModifyOrderRequest, n)
			for i := range orders {
				orders[i] = CoinMarginedFuturesModifyOrderRequest{Symbol: coinmTradablePair, OrderID: uint64(i + 1), Side: SideBuy, Quantity: 1, Price: 30005}
			}
			_, err := ex.CoinMarginedFuturesModifyMultipleOrders(ctx, orders)
			return err
		}},
		{"COIN-M Place Multiple Orders", "batchOrders", 5, `[]`, func(ctx context.Context, ex *Exchange, n int) error {
			orders := make([]CoinMarginedFuturesNewOrderRequest, n)
			for i := range orders {
				orders[i] = CoinMarginedFuturesNewOrderRequest{Symbol: coinmTradablePair, Side: "BUY", OrderType: "LIMIT", TimeInForce: "GTC", Quantity: 1, Price: 10001}
			}
			_, err := ex.CoinMarginedFuturesBatchOrder(ctx, orders)
			return err
		}},
		{"COIN-M Cancel Multiple Orders by order ID", "orderIdList", 10, `[]`, func(ctx context.Context, ex *Exchange, n int) error {
			_, err := ex.CoinMarginedFuturesBatchCancelOrders(ctx, coinmTradablePair, ids(n), nil)
			return err
		}},
		{"COIN-M Cancel Multiple Orders by client order ID", "origClientOrderIdList", 10, `[]`, func(ctx context.Context, ex *Exchange, n int) error {
			_, err := ex.CoinMarginedFuturesBatchCancelOrders(ctx, coinmTradablePair, nil, strs(n))
			return err
		}},
		{"USDⓈ-M Modify Multiple Orders", "batchOrders", 5, `[]`, func(ctx context.Context, ex *Exchange, n int) error {
			orders := make([]USDTMarginedFuturesModifyOrderRequest, n)
			for i := range orders {
				orders[i] = USDTMarginedFuturesModifyOrderRequest{OrderID: uint64(i + 1), Symbol: currency.NewBTCUSDT(), Side: "BUY", Quantity: 1, Price: 30005}
			}
			_, err := ex.USDTMarginedFuturesModifyMultipleOrders(ctx, orders)
			return err
		}},
		{"USDⓈ-M Place Multiple Orders", "batchOrders", 5, `[]`, func(ctx context.Context, ex *Exchange, n int) error {
			orders := make([]USDTMarginedFuturesNewOrderRequest, n)
			for i := range orders {
				orders[i] = USDTMarginedFuturesNewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: "BUY", OrderType: "LIMIT", TimeInForce: "GTC", Quantity: 0.002, Price: 80000}
			}
			_, err := ex.USDTMarginedFuturesPlaceBatchOrders(ctx, orders)
			return err
		}},
		{"USDⓈ-M Cancel Multiple Orders by order ID", "orderIdList", 10, `[]`, func(ctx context.Context, ex *Exchange, n int) error {
			_, err := ex.USDTMarginedFuturesCancelBatchOrders(ctx, currency.NewBTCUSDT(), ids(n), nil)
			return err
		}},
		{"USDⓈ-M Cancel Multiple Orders by client order ID", "origClientOrderIdList", 10, `[]`, func(ctx context.Context, ex *Exchange, n int) error {
			_, err := ex.USDTMarginedFuturesCancelBatchOrders(ctx, currency.NewBTCUSDT(), nil, strs(n))
			return err
		}},
		{"options Place Multiple Orders", "orders", 10, `[]`, func(ctx context.Context, ex *Exchange, n int) error {
			orders := make([]OptionsOrderRequest, n)
			for i := range orders {
				orders[i] = OptionsOrderRequest{Symbol: optionsTradablePair, Side: "SELL", OrderType: "LIMIT", Quantity: 0.01, Price: 1300, TimeInForce: "GTC"}
			}
			_, err := ex.PlaceBatchEOptionsOrder(ctx, orders)
			return err
		}},
		{"rolling window ticker", "symbols", 100, `[]`, func(ctx context.Context, ex *Exchange, n int) error {
			_, err := ex.GetTickerData(ctx, &RollingWindowTickerRequest{Symbols: pairs(n)})
			return err
		}},
		{"trading day ticker", "symbols", 100, `[]`, func(ctx context.Context, ex *Exchange, n int) error {
			_, err := ex.GetTradingDayTicker(ctx, &TradingDayTickerRequest{Symbols: pairs(n)})
			return err
		}},
		{"VIP loan borrow interest rate", "loanCoin", 10, `[]`, func(ctx context.Context, ex *Exchange, n int) error {
			_, err := ex.GetVIPBorrowInterestRate(ctx, codes(n))
			return err
		}},
		{"withdraw history", "idList", 45, `[]`, func(ctx context.Context, ex *Exchange, n int) error {
			_, err := ex.WithdrawHistory(ctx, &WithdrawHistoryRequest{IDList: strs(n)})
			return err
		}},
		{"travel rule withdraw history v2 by travel rule record ID", "trId", 45, `[]`, func(ctx context.Context, ex *Exchange, n int) error {
			_, err := ex.WithdrawalHistoryV2(ctx, &LocalEntityWithdrawHistoryRequest{TravelRuleRecordIDs: ids(n)})
			return err
		}},
		{"travel rule withdraw history v2 by transaction ID", "txId", 45, `[]`, func(ctx context.Context, ex *Exchange, n int) error {
			_, err := ex.WithdrawalHistoryV2(ctx, &LocalEntityWithdrawHistoryRequest{TxIDs: strs(n)})
			return err
		}},
		{"isolated margin account info", "symbols", 5, `{}`, func(ctx context.Context, ex *Exchange, n int) error {
			_, err := ex.GetIsolatedMarginAccountInfo(ctx, pairs(n))
			return err
		}},
		{"next hourly interest rate", "assets", 20, `[]`, func(ctx context.Context, ex *Exchange, n int) error {
			_, err := ex.GetFutureHourlyInterestRate(ctx, codes(n), false)
			return err
		}},
		{"small liability exchange", "assetNames", 10, `{}`, func(ctx context.Context, ex *Exchange, n int) error {
			return ex.MarginSmallLiabilityExchange(ctx, codes(n))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				assert.Equalf(t, tc.limit, listLength(t, r.URL.Query().Get(tc.param)), "%s should hold every item sent", tc.param)
				_, err := w.Write([]byte(tc.reply))
				assert.NoError(t, err, "Write should not error")
			})
			require.NoError(t, tc.call(t.Context(), ex, tc.limit), "a list at its maximum must be sent")
			require.ErrorIs(t, tc.call(t.Context(), ex, tc.limit+1), errTooManyItems, "a list past its maximum must be refused")
			assert.Equal(t, int32(1), requests.Load(), "a list past its maximum should not be sent")
		})
	}

	t.Run("travel rule withdraw history v1", func(t *testing.T) {
		t.Parallel()
		// Version 1 documents no maximum, so it sends what version 2 refuses
		var requests atomic.Int32
		ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			assert.Equal(t, 46, listLength(t, r.URL.Query().Get("trId")), "trId should hold every travel rule record ID")
			_, err := w.Write([]byte(`[]`))
			assert.NoError(t, err, "Write should not error")
		})
		_, err := ex.WithdrawalHistoryV1(t.Context(), &LocalEntityWithdrawHistoryRequest{TravelRuleRecordIDs: ids(46)})
		require.NoError(t, err, "WithdrawalHistoryV1 must not error")
		assert.Equal(t, int32(1), requests.Load(), "WithdrawalHistoryV1 should send the request")
	})

	t.Run("WebSocket API tickers", func(t *testing.T) {
		t.Parallel()
		// Without a WebSocket API connection, a list at its maximum is only refused for want of one
		ex := newTestExchange(t)

		// The tickers share ex, so they run one at a time
		for name, call := range map[string]func(n int) error{
			"rolling window": func(n int) error {
				_, err := ex.GetWebsocketRollingWindowPriceChanges(t.Context(), &WebsocketRollingWindowTickerRequest{Symbols: pairs(n)})
				return err
			},
			"trading day": func(n int) error {
				_, err := ex.GetWebsocketTradingDayTickers(t.Context(), &WebsocketTradingDayTickerRequest{Symbols: pairs(n)})
				return err
			},
		} {
			t.Run(name, func(t *testing.T) {
				assert.ErrorIsf(t, call(100), websocket.ErrNotConnected, "the %s ticker should take 100 symbols", name)
				assert.ErrorIsf(t, call(101), errTooManyItems, "the %s ticker should refuse 101 symbols", name)
			})
		}
	})
}

func TestCandleStickResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	exp := CandleStickResponse{
		OpenTime:                 types.Time(time.UnixMilli(1499040000000)),
		OpenPrice:                0.0163479,
		HighPrice:                0.8,
		LowPrice:                 0.015758,
		ClosePrice:               0.015771,
		Volume:                   148976.11427815,
		CloseTime:                types.Time(time.UnixMilli(1499644799999)),
		QuoteAssetVolume:         2434.19055334,
		NumberOfTrades:           308,
		TakerBuyBaseAssetVolume:  1756.87402397,
		TakerBuyQuoteAssetVolume: 28.46694368,
	}
	var result CandleStickResponse
	require.NoError(t, json.Unmarshal([]byte(`[1499040000000,"0.01634790","0.80000000","0.01575800","0.01577100","148976.11427815",1499644799999,"2434.19055334",308,"1756.87402397","28.46694368","0"]`), &result), "Unmarshal must not error")
	assert.Equal(t, exp, result, "Unmarshal should decode every element")

	assert.Error(t, json.Unmarshal([]byte(`{"openTime":1499040000000}`), &result), "Unmarshal should error for an object")
}

func TestSetTimeRangeParams(t *testing.T) {
	t.Parallel()
	start, end := time.UnixMilli(1744103854944), time.UnixMilli(1744190254944)
	params := url.Values{}
	require.ErrorIs(t, setTimeRangeParams(params, end, start), common.ErrStartAfterEnd, "setTimeRangeParams must reject a start after the end")
	assert.Empty(t, params, "setTimeRangeParams should not set parameters for a rejected range")
	for _, tc := range []struct {
		name       string
		start, end time.Time
		exp        url.Values
	}{
		{"both bounds", start, end, url.Values{"startTime": {"1744103854944"}, "endTime": {"1744190254944"}}},
		{"equal bounds", start, start, url.Values{"startTime": {"1744103854944"}, "endTime": {"1744103854944"}}},
		{"future bounds", time.UnixMilli(4102444800000), time.UnixMilli(4102531200000), url.Values{"startTime": {"4102444800000"}, "endTime": {"4102531200000"}}},
		{"start only", start, time.Time{}, url.Values{"startTime": {"1744103854944"}}},
		{"end only", time.Time{}, end, url.Values{"endTime": {"1744190254944"}}},
		{"neither", time.Time{}, time.Time{}, url.Values{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params := url.Values{}
			require.NoError(t, setTimeRangeParams(params, tc.start, tc.end), "setTimeRangeParams must not error")
			assert.Equal(t, tc.exp, params, "setTimeRangeParams should set only the given bounds")
		})
	}
}

func TestSetTimeBounds(t *testing.T) {
	t.Parallel()
	start, end := time.UnixMilli(1744103854944), time.UnixMilli(1744190254944)
	for name, tc := range map[string]struct {
		start, end time.Time
		exp        string
	}{
		"neither":         {},
		"start only":      {start: start, exp: "startTime=1744103854944"},
		"end only":        {end: end, exp: "endTime=1744190254944"},
		"both bounds":     {start, end, "endTime=1744190254944&startTime=1744103854944"},
		"reversed bounds": {end, start, "endTime=1744103854944&startTime=1744190254944"},
		"the epoch":       {time.Unix(0, 999_000), time.Unix(0, 999_000), "endTime=0&startTime=0"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			params := url.Values{}
			setTimeBounds(params, tc.start, tc.end)
			assert.Equal(t, tc.exp, params.Encode(), "setTimeBounds should set the given bounds alone, in milliseconds and whatever their order")
		})
	}
}

func TestSetMillisecondsParam(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		duration time.Duration
		exp      string
		err      error
	}{
		{duration: 0, exp: "0"},
		{duration: time.Millisecond, exp: "1"},
		{duration: 30*time.Second + 1500*time.Microsecond, exp: "30001"},
		{duration: -time.Millisecond, exp: "-1"},
		{duration: 1, err: errDurationTooShort},
		{duration: time.Millisecond - 1, err: errDurationTooShort},
		{duration: 1 - time.Millisecond, err: errDurationTooShort},
	} {
		for _, key := range []string{"countdownTime", "windowTimeInMilliseconds"} {
			t.Run(key+" of "+tc.duration.String(), func(t *testing.T) {
				t.Parallel()
				params := url.Values{}
				err := setMillisecondsParam(params, key, tc.duration)
				require.ErrorIs(t, err, tc.err, "setMillisecondsParam must return the expected error")
				if tc.err != nil {
					assert.ErrorContains(t, err, key+" of "+tc.duration.String(), "setMillisecondsParam should name the parameter and its duration")
					assert.Empty(t, params, "setMillisecondsParam should not set a duration it refuses")
					return
				}
				assert.Equal(t, url.Values{key: {tc.exp}}, params, "setMillisecondsParam should set the duration in milliseconds")
			})
		}
	}
}
