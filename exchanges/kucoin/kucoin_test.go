package kucoin

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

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
	"github.com/thrasher-corp/gocryptotrader/exchanges/fundingrate"
	"github.com/thrasher-corp/gocryptotrader/exchanges/futures"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/portfolio/withdraw"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// Please supply your own keys here to do authenticated endpoint testing
const canManipulateRealOrders = false

// Please supply your own credentials here to do authenticated endpoint testing
var apiCredentials = &accounts.Credentials{
	Key:      "",
	Secret:   "",
	ClientID: "", // passphrase
}

var (
	e *Exchange

	// Fetched on first use rather than in TestMain, which must make no API calls. A test that relies on
	// e's pairs calls loadTradablePairs first.
	tradablePairsOnce        sync.Once
	tradablePairs            map[asset.Item]currency.Pair
	errFetchingTradablePairs error

	errNoEnabledPairs = errors.New("asset has no enabled pairs")
)

func TestMain(m *testing.M) {
	e = new(Exchange)
	if err := testexch.Setup(e); err != nil {
		log.Fatalf("Kucoin Setup error: %s", err)
	}

	if apiCredentials.Key != "" && apiCredentials.Secret != "" && apiCredentials.ClientID != "" {
		e.API.AuthenticatedSupport = true
		e.API.AuthenticatedWebsocketSupport = true
		e.API.CredentialsValidator.RequiresBase64DecodeSecret = false
		e.SetCredentials(apiCredentials)
		e.Websocket.SetCanUseAuthenticatedEndpoints(true)
	}

	os.Exit(m.Run())
}

// loadTradablePairs fetches the first tradable pair of each asset once, reporting a failure to every caller
func loadTradablePairs(tb testing.TB) map[asset.Item]currency.Pair {
	tb.Helper()
	tradablePairsOnce.Do(func() {
		tradablePairs, errFetchingTradablePairs = getFirstTradablePairOfAssets(context.Background(), e)
	})
	require.NoError(tb, errFetchingTradablePairs, "getFirstTradablePairOfAssets must not error")
	return tradablePairs
}

func spotTradablePair(tb testing.TB) currency.Pair {
	tb.Helper()
	return loadTradablePairs(tb)[asset.Spot]
}

func marginTradablePair(tb testing.TB) currency.Pair {
	tb.Helper()
	return loadTradablePairs(tb)[asset.Margin]
}

func futuresTradablePair(tb testing.TB) currency.Pair {
	tb.Helper()
	return loadTradablePairs(tb)[asset.Futures]
}

func assertToTradablePairMap(tb testing.TB) map[asset.Item]currency.Pair {
	tb.Helper()
	return loadTradablePairs(tb)
}

func TestGetSymbols(t *testing.T) {
	t.Parallel()
	allSymbols, err := e.GetSymbols(t.Context(), "")
	assert.NoError(t, err)
	assert.NotEmpty(t, allSymbols)

	// Using market string reduces the scope of what is returned.
	filtered, err := e.GetSymbols(t.Context(), "USDS")
	assert.NoError(t, err)
	assert.NotEmpty(t, filtered, "should return symbols for an active market")
	assert.Less(t, len(filtered), len(allSymbols), "market filter should narrow the symbol list")
}

func TestGetTicker(t *testing.T) {
	t.Parallel()
	_, err := e.GetTicker(t.Context(), "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetTicker(t.Context(), spotTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetAllTickers(t *testing.T) {
	t.Parallel()
	result, err := e.GetTickers(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesTickers(t *testing.T) {
	t.Parallel()
	loadTradablePairs(t)
	tickers, err := e.GetFuturesTickers(t.Context())
	assert.NoError(t, err)
	for i := range tickers {
		assert.Positive(t, tickers[i].Last, "Last should be positive")
		assert.Positive(t, tickers[i].Bid, "Bid should be positive")
		assert.Positive(t, tickers[i].Ask, "Ask should be positive")
		assert.NotEmpty(t, tickers[i].Pair, "Pair should not be empty")
		assert.NotEmpty(t, tickers[i].LastUpdated, "LastUpdated should not be empty")
		assert.Equal(t, e.Name, tickers[i].ExchangeName)
		assert.Equal(t, asset.Futures, tickers[i].AssetType)
	}
}

func TestGetFuturesTickersMappingMocked(t *testing.T) {
	t.Parallel()
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "XBTUSDTM", r.URL.Query().Get("symbol"), "symbol should be the enabled pair")
		// size is the quantity of the latest fill, tradeId 1943814402699, rather than a 24 hour volume
		_, err := fmt.Fprint(w, `{"code":"200000","data":{"sequence":1747665631207,"symbol":"XBTUSDTM","side":"sell","size":1,"tradeId":"1943814402699","price":"76285.9","bestBidPrice":"76276.5","bestBidSize":14,"bestAskPrice":"76276.6","bestAskSize":465,"ts":1789624667589000000}}`)
		assert.NoError(t, err, "writing the ticker response should not error")
	}))
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.Name = t.Name()
	require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
	require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestFutures.String(), server.URL), "SetRunningURL must not error")
	pair := currency.NewPairWithDelimiter("XBT", "USDTM", "_")
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, currency.Pairs{pair}, false), "StorePairs must not error for available pairs")
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, currency.Pairs{pair}, true), "StorePairs must not error for enabled pairs")

	tickers, err := ex.GetFuturesTickers(t.Context())
	require.NoError(t, err, "GetFuturesTickers must not error")
	exp := []*ticker.Price{{
		Last:         76285.9,
		LastSize:     1,
		Bid:          76276.5,
		Ask:          76276.6,
		BidSize:      14,
		AskSize:      465,
		Pair:         currency.NewPairWithDelimiter("XBT", "USDTM", ""),
		LastUpdated:  time.Unix(0, 1789624667589000000),
		ExchangeName: t.Name(),
		AssetType:    asset.Futures,
	}}
	assert.Equal(t, exp, tickers, "GetFuturesTickers should map the latest fill's size to LastSize rather than a volume")
}

func TestGet24hrStats(t *testing.T) {
	t.Parallel()
	_, err := e.Get24hrStats(t.Context(), "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.Get24hrStats(t.Context(), spotTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetMarketList(t *testing.T) {
	t.Parallel()
	_, err := e.GetMarketList(t.Context())
	assert.NoError(t, err)
}

func TestGetPartOrderbook20(t *testing.T) {
	t.Parallel()
	_, err := e.GetPartOrderbook20(t.Context(), "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetPartOrderbook20(t.Context(), spotTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetPartOrderbook100(t *testing.T) {
	t.Parallel()
	_, err := e.GetPartOrderbook100(t.Context(), "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetPartOrderbook100(t.Context(), spotTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetOrderbook(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderbook(t.Context(), "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err = e.GetOrderbook(t.Context(), spotTradablePair(t).String())
	assert.NoError(t, err)
}

func TestGetOrderbookAuthenticatedV1(t *testing.T) {
	t.Parallel()

	_, err := e.GetOrderbookAuthenticatedV1(t.Context(), "", asset.Spot, "20")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	_, err = e.GetOrderbookAuthenticatedV1(t.Context(), spotTradablePair(t).String(), asset.Spot, "10")
	assert.ErrorIs(t, err, errInvalidLimit)

	_, err = e.GetOrderbookAuthenticatedV1(t.Context(), futuresTradablePair(t).String(), asset.Futures, "50")
	assert.ErrorIs(t, err, errInvalidLimit)

	_, err = e.GetOrderbookAuthenticatedV1(t.Context(), spotTradablePair(t).String(), asset.Margin, "10")
	require.ErrorIs(t, err, errInvalidLimit)

	_, err = e.GetOrderbookAuthenticatedV1(t.Context(), spotTradablePair(t).String(), asset.Options, "20")
	require.ErrorIs(t, err, asset.ErrNotSupported)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	for _, tt := range []struct {
		name   string
		symbol string
		asset  asset.Item
		limit  string
	}{
		{name: "spot", symbol: spotTradablePair(t).String(), asset: asset.Spot, limit: "20"},
		{name: "margin", symbol: spotTradablePair(t).String(), asset: asset.Margin, limit: "20"},
		{name: "futures", symbol: futuresTradablePair(t).String(), asset: asset.Futures, limit: "20"},
	} {
		t.Run(tt.name+"_"+tt.symbol, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetOrderbookAuthenticatedV1(t.Context(), tt.symbol, tt.asset, tt.limit)
			assert.NoErrorf(t, err, "GetOrderbookAuthenticatedV1 should not error for %s", tt.name)
			assert.NotNilf(t, result, "GetOrderbookAuthenticatedV1 should return an orderbook for %s", tt.name)
			if result != nil {
				assert.NotEmptyf(t, result.Bids, "GetOrderbookAuthenticatedV1 should return bids for %s", tt.name)
				assert.NotEmptyf(t, result.Asks, "GetOrderbookAuthenticatedV1 should return asks for %s", tt.name)
			}
		})
	}
}

func TestGetTradeHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetTradeHistory(t.Context(), "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	_, err = e.GetTradeHistory(t.Context(), spotTradablePair(t).String())
	assert.NoError(t, err)
}

func TestKlineUnmarshalJSON(t *testing.T) {
	t.Parallel()
	data := []byte(`[["1746645900","96248.3","96060.4","96248.3","95991.1","7.30387554","701787.956631596"],["1746645600","96407.2","96243.5","96420.2","96213.1","6.72799595","648257.95148221"],["1746645300","96382.8","96407.2","96466.1","96227.8","7.31425727","704541.034713515"],["1746645000","96490.5","96382.8","96503","96376.7","5.06147446","488102.261377795"],["1746644700","96424","96490.5","96517.9","96323.4","12.04216802","1160916.511036681"],["1746644400","96593.4","96423.9","96608.6","96403","10.75654084","1037793.471887188"],["1746644100","96200.5","96588.1","96591.6","96200.5","10.12317892","976893.020212471"],["1746643800","96182.2","96191.8","96241.7","95998.6","8.00901063","769988.0586614"],["1746643500","96404.1","96160.1","96477.6","96102.8","10.86244787","1045287.271213675"],["1746643200","96680.1","96395.4","96734.7","96395.3","9.54921963","921978.587594588"],["1746642900","96790.7","96680.1","96851.6","96587.5","11.35501379","1098593.622144195"],["1746642600","96447.7","96760","96868.5","96291.1","16.35392542","1580649.199051741"]]`)
	var target []Kline
	err := json.Unmarshal(data, &target)
	require.NoError(t, err)
	require.Len(t, target, 12)
	assert.Equal(t, Kline{
		StartTime: types.Time(time.Unix(1746645900, 0)),
		Open:      96248.3,
		Close:     96060.4,
		High:      96248.3,
		Low:       95991.1,
		Volume:    7.30387554,
		Amount:    701787.956631596,
	}, target[0])
}

func TestGetKlines(t *testing.T) {
	t.Parallel()
	_, err := e.GetKlines(t.Context(), "", "1week", time.Time{}, time.Time{})
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)
	_, err = e.GetKlines(t.Context(), spotTradablePair(t).String(), "invalid-period", time.Time{}, time.Time{})
	require.ErrorIs(t, err, errInvalidPeriod)

	result, err := e.GetKlines(t.Context(), spotTradablePair(t).String(), "1week", time.Time{}, time.Time{})
	assert.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.GetKlines(t.Context(), spotTradablePair(t).String(), "5min", time.Now().Add(-time.Hour*1), time.Now())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetCurrenciesV3(t *testing.T) {
	t.Parallel()
	_, err := e.GetCurrenciesV3(t.Context())
	assert.NoError(t, err)
}

func TestGetCurrencyV3(t *testing.T) {
	t.Parallel()
	_, err := e.GetCurrencyDetailV3(t.Context(), currency.EMPTYCODE, "")
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)
	result, err := e.GetCurrencyDetailV3(t.Context(), currency.BTC, "")
	assert.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.GetCurrencyDetailV3(t.Context(), currency.BTC, "ETH")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFiatPrice(t *testing.T) {
	t.Parallel()
	result, err := e.GetFiatPrice(t.Context(), "", "")
	assert.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.GetFiatPrice(t.Context(), "EUR", "ETH,BTC")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetLeveragedTokenInfo(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetLeveragedTokenInfo(t.Context(), currency.BTC)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetMarkPrice(t *testing.T) {
	t.Parallel()
	_, err := e.GetMarkPrice(t.Context(), "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetMarkPrice(t.Context(), marginTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetAllMarginTradingPairsMarkPrices(t *testing.T) {
	t.Parallel()
	result, err := e.GetAllMarginTradingPairsMarkPrices(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetMarginConfiguration(t *testing.T) {
	t.Parallel()
	result, err := e.GetMarginConfiguration(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetMarginAccount(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetMarginAccount(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetCrossMarginRiskLimitCurrencyConfig(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetCrossMarginRiskLimitCurrencyConfig(t.Context(), "", currency.BTC)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetIsolatedMarginRiskLimitCurrencyConfig(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetIsolatedMarginRiskLimitCurrencyConfig(t.Context(), "", currency.BTC)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestPostBorrowOrder(t *testing.T) {
	t.Parallel()
	_, err := e.PostMarginBorrowOrder(t.Context(), &MarginBorrowParam{})
	require.ErrorIs(t, err, common.ErrNilPointer)

	_, err = e.PostMarginBorrowOrder(t.Context(), &MarginBorrowParam{IsIsolated: true})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)

	_, err = e.PostMarginBorrowOrder(t.Context(), &MarginBorrowParam{IsIsolated: true, Currency: currency.BTC})
	require.ErrorIs(t, err, errTimeInForceRequired)

	_, err = e.PostMarginBorrowOrder(t.Context(),
		&MarginBorrowParam{
			Currency:    currency.USDT,
			TimeInForce: "FOK",
			Size:        0,
		})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.PostMarginBorrowOrder(t.Context(),
		&MarginBorrowParam{
			Currency:    currency.USDT,
			TimeInForce: "IOC",
			Size:        0.05,
		})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetMarginBorrowingHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetMarginBorrowingHistory(t.Context(), currency.EMPTYCODE, true, marginTradablePair(t).String(), "", time.Time{}, time.Now().Add(-time.Hour*80), 0, 10)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)
	_, err = e.GetMarginBorrowingHistory(t.Context(), currency.BTC, true, "", "", time.Time{}, time.Now().Add(-time.Hour*80), 0, 10)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err = e.GetMarginBorrowingHistory(t.Context(), currency.BTC, true, marginTradablePair(t).String(), "", time.Time{}, time.Now().Add(-time.Hour*80), 0, 10)
	assert.NoError(t, err)
}

func TestPostRepayment(t *testing.T) {
	t.Parallel()
	_, err := e.PostRepayment(t.Context(), &RepayParam{})
	require.ErrorIs(t, err, common.ErrNilPointer)
	_, err = e.PostRepayment(t.Context(), &RepayParam{Size: 0.05})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)
	_, err = e.PostRepayment(t.Context(), &RepayParam{Currency: currency.ETH})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.PostRepayment(t.Context(), &RepayParam{
		Currency: currency.USDT,
		Size:     0.05,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetCrossIsolatedMarginInterestRecords(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetCrossIsolatedMarginInterestRecords(t.Context(), false, "", currency.BTC, time.Now().Add(-time.Hour*50), time.Now(), 0, 0)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetRepaymentHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetRepaymentHistory(t.Context(), currency.EMPTYCODE, true, spotTradablePair(t).String(), "", time.Time{}, time.Now().Add(-time.Hour*80), 0, 10)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetRepaymentHistory(t.Context(), currency.BTC, true, spotTradablePair(t).String(), "", time.Time{}, time.Now().Add(-time.Hour*80), 0, 10)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetIsolatedMarginPairConfig(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetIsolatedMarginPairConfig(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetIsolatedMarginAccountInfo(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetIsolatedMarginAccountInfo(t.Context(), "")
	assert.NoError(t, err)
	assert.NotNil(t, result)
	result, err = e.GetIsolatedMarginAccountInfo(t.Context(), "USDT")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetSingleIsolatedMarginAccountInfo(t *testing.T) {
	t.Parallel()
	_, err := e.GetSingleIsolatedMarginAccountInfo(t.Context(), "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetSingleIsolatedMarginAccountInfo(t.Context(), spotTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetCurrentServerTime(t *testing.T) {
	t.Parallel()
	result, err := e.GetCurrentServerTime(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetServiceStatus(t *testing.T) {
	t.Parallel()
	result, err := e.GetServiceStatus(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestPostOrder(t *testing.T) {
	t.Parallel()

	// default order type is limit
	_, err := e.PostOrder(t.Context(), &SpotOrderParam{
		ClientOrderID: "",
	})
	require.ErrorIs(t, err, order.ErrClientOrderIDMustBeSet)

	customID := uuid.NewV4()

	_, err = e.PostOrder(t.Context(), &SpotOrderParam{
		ClientOrderID: customID.String(), Symbol: spotTradablePair(t),
		OrderType: "",
	})
	require.ErrorIs(t, err, order.ErrSideIsInvalid)
	_, err = e.PostOrder(t.Context(), &SpotOrderParam{
		ClientOrderID: customID.String(), Symbol: currency.EMPTYPAIR,
		Size: 0.1, Side: "buy", Price: 234565,
	})

	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)
	_, err = e.PostOrder(t.Context(), &SpotOrderParam{
		ClientOrderID: customID.String(), Side: "buy",
		Symbol:    spotTradablePair(t),
		OrderType: "limit", Size: 0.1,
	})
	require.ErrorIs(t, err, limits.ErrPriceBelowMin)
	_, err = e.PostOrder(t.Context(), &SpotOrderParam{
		ClientOrderID: customID.String(), Symbol: spotTradablePair(t), Side: "buy",
		OrderType: "limit", Price: 234565,
	})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.PostOrder(t.Context(), &SpotOrderParam{
		ClientOrderID: customID.String(),
		Side:          "buy",
		Symbol:        spotTradablePair(t),
		OrderType:     "limit",
		Size:          0.005,
		Price:         1000,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestPostOrderTest(t *testing.T) {
	t.Parallel()

	// default order type is limit
	_, err := e.PostOrderTest(t.Context(), &SpotOrderParam{
		ClientOrderID: "",
	})
	require.ErrorIs(t, err, order.ErrClientOrderIDMustBeSet)

	customID := uuid.NewV4()

	_, err = e.PostOrderTest(t.Context(), &SpotOrderParam{
		ClientOrderID: customID.String(), Symbol: spotTradablePair(t),
		OrderType: "",
	})
	require.ErrorIs(t, err, order.ErrSideIsInvalid)
	_, err = e.PostOrderTest(t.Context(), &SpotOrderParam{
		ClientOrderID: customID.String(), Symbol: currency.EMPTYPAIR,
		Size: 0.1, Side: "buy", Price: 234565,
	})

	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)
	_, err = e.PostOrderTest(t.Context(), &SpotOrderParam{
		ClientOrderID: customID.String(), Side: "buy",
		Symbol:    spotTradablePair(t),
		OrderType: "limit", Size: 0.1,
	})
	require.ErrorIs(t, err, limits.ErrPriceBelowMin)
	_, err = e.PostOrderTest(t.Context(), &SpotOrderParam{
		ClientOrderID: customID.String(), Symbol: spotTradablePair(t), Side: "buy",
		OrderType: "limit", Price: 234565,
	})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.PostOrderTest(t.Context(), &SpotOrderParam{
		ClientOrderID: customID.String(),
		Side:          "buy",
		Symbol:        spotTradablePair(t),
		OrderType:     "limit",
		Size:          0.005,
		Price:         1000,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestHandlePostOrder(t *testing.T) {
	t.Parallel()
	// default order type is limit
	_, err := e.HandlePostOrder(t.Context(), &SpotOrderParam{
		ClientOrderID: "",
	}, "")
	require.ErrorIs(t, err, order.ErrClientOrderIDMustBeSet)

	customID := uuid.NewV4()

	_, err = e.HandlePostOrder(t.Context(), &SpotOrderParam{
		ClientOrderID: customID.String(), Symbol: spotTradablePair(t),
		OrderType: "",
	}, "")
	require.ErrorIs(t, err, order.ErrSideIsInvalid)
	_, err = e.HandlePostOrder(t.Context(), &SpotOrderParam{
		ClientOrderID: customID.String(), Symbol: currency.EMPTYPAIR,
		Size: 0.1, Side: "buy", Price: 234565,
	}, "")
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	_, err = e.HandlePostOrder(t.Context(), &SpotOrderParam{
		ClientOrderID: customID.String(), Side: "buy",
		Symbol:    spotTradablePair(t),
		OrderType: "OCO", Size: 0.1,
	}, "")
	require.ErrorIs(t, err, order.ErrTypeIsInvalid)

	_, err = e.HandlePostOrder(t.Context(), &SpotOrderParam{
		ClientOrderID: customID.String(), Side: "buy",
		Symbol:    spotTradablePair(t),
		OrderType: "limit", Size: 0.1,
	}, "")
	require.ErrorIs(t, err, limits.ErrPriceBelowMin)

	_, err = e.HandlePostOrder(t.Context(), &SpotOrderParam{
		ClientOrderID: customID.String(), Side: "buy",
		Symbol:    spotTradablePair(t),
		OrderType: "limit", Size: 0, Price: 1000,
	}, "")
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	_, err = e.HandlePostOrder(t.Context(), &SpotOrderParam{
		ClientOrderID: customID.String(), Symbol: spotTradablePair(t), Side: "buy",
		OrderType: "market", Price: 234565,
	}, "")
	require.ErrorIs(t, err, errSizeOrFundIsRequired)
}

func TestPostMarginOrder(t *testing.T) {
	t.Parallel()
	// default order type is limit
	_, err := e.PostMarginOrder(t.Context(), &MarginOrderParam{
		ClientOrderID: "",
	})
	require.ErrorIs(t, err, order.ErrClientOrderIDMustBeSet)
	_, err = e.PostMarginOrder(t.Context(), &MarginOrderParam{
		ClientOrderID: "5bd6e9286d99522a52e458de", Symbol: marginTradablePair(t),
		OrderType: "",
	})
	require.ErrorIs(t, err, order.ErrSideIsInvalid)
	_, err = e.PostMarginOrder(t.Context(), &MarginOrderParam{
		ClientOrderID: "5bd6e9286d99522a52e458de", Symbol: currency.EMPTYPAIR,
		Size: 0.1, Side: "buy", Price: 234565,
	})
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)
	_, err = e.PostMarginOrder(t.Context(), &MarginOrderParam{
		ClientOrderID: "5bd6e9286d99522a52e458de", Side: "buy",
		Symbol:    marginTradablePair(t),
		OrderType: "limit", Size: 0.1,
	})
	require.ErrorIs(t, err, limits.ErrPriceBelowMin)
	_, err = e.PostMarginOrder(t.Context(), &MarginOrderParam{
		ClientOrderID: "5bd6e9286d99522a52e458de", Symbol: marginTradablePair(t), Side: "buy",
		OrderType: "limit", Price: 234565,
	})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	// default order type is limit and margin mode is cross
	result, err := e.PostMarginOrder(t.Context(),
		&MarginOrderParam{
			ClientOrderID: "5bd6e9286d99522a52e458de",
			Side:          "buy", Symbol: marginTradablePair(t),
			Price: 1000, Size: 0.1, PostOnly: true,
		})
	assert.NoError(t, err)
	assert.NotNil(t, result)

	// market isolated order
	result, err = e.PostMarginOrder(t.Context(),
		&MarginOrderParam{
			ClientOrderID: "5bd6e9286d99522a52e458de",
			Side:          "buy", Symbol: marginTradablePair(t),
			OrderType: "market", Funds: 1234,
			Remark: "remark", MarginModel: "cross", Price: 1000, PostOnly: true, AutoBorrow: true,
		})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestPostMarginOrderTest(t *testing.T) {
	t.Parallel()
	// default order type is limit
	_, err := e.PostMarginOrderTest(t.Context(), &MarginOrderParam{
		ClientOrderID: "",
	})
	require.ErrorIs(t, err, order.ErrClientOrderIDMustBeSet)
	_, err = e.PostMarginOrderTest(t.Context(), &MarginOrderParam{
		ClientOrderID: "5bd6e9286d99522a52e458de", Symbol: marginTradablePair(t),
		OrderType: "",
	})
	require.ErrorIs(t, err, order.ErrSideIsInvalid)
	_, err = e.PostMarginOrderTest(t.Context(), &MarginOrderParam{
		ClientOrderID: "5bd6e9286d99522a52e458de", Symbol: currency.EMPTYPAIR,
		Size: 0.1, Side: "buy", Price: 234565,
	})
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)
	_, err = e.PostMarginOrderTest(t.Context(), &MarginOrderParam{
		ClientOrderID: "5bd6e9286d99522a52e458de", Side: "buy",
		Symbol:    marginTradablePair(t),
		OrderType: "limit", Size: 0.1,
	})
	require.ErrorIs(t, err, limits.ErrPriceBelowMin)
	_, err = e.PostMarginOrderTest(t.Context(), &MarginOrderParam{
		ClientOrderID: "5bd6e9286d99522a52e458de", Symbol: marginTradablePair(t), Side: "buy",
		OrderType: "limit", Price: 234565,
	})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	// default order type is limit and margin mode is cross
	result, err := e.PostMarginOrderTest(t.Context(),
		&MarginOrderParam{
			ClientOrderID: "5bd6e9286d99522a52e458de",
			Side:          "buy", Symbol: marginTradablePair(t),
			Price: 1000, Size: 0.1, PostOnly: true,
		})
	assert.NoError(t, err)
	assert.NotNil(t, result)

	// market isolated order
	result, err = e.PostMarginOrderTest(t.Context(),
		&MarginOrderParam{
			ClientOrderID: "5bd6e9286d99522a52e458de",
			Side:          "buy", Symbol: marginTradablePair(t),
			OrderType: "market", Funds: 1234,
			Remark: "remark", MarginModel: "cross", Price: 1000, PostOnly: true, AutoBorrow: true,
		})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestPostBulkOrder(t *testing.T) {
	t.Parallel()
	_, err := e.PostBulkOrder(t.Context(), "", []OrderRequest{})
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)
	_, err = e.PostBulkOrder(t.Context(), spotTradablePair(t).String(), []OrderRequest{})
	require.ErrorIs(t, err, common.ErrEmptyParams)

	arg := OrderRequest{
		Size: 0.01,
	}
	_, err = e.PostBulkOrder(t.Context(), spotTradablePair(t).String(), []OrderRequest{arg})
	require.ErrorIs(t, err, order.ErrClientOrderIDMustBeSet)

	arg.ClientOID = "3d07008668054da6b3cb12e432c2b13a"
	arg.Size = 0
	_, err = e.PostBulkOrder(t.Context(), spotTradablePair(t).String(), []OrderRequest{arg})
	require.ErrorIs(t, err, order.ErrSideIsInvalid)

	arg.Side = "Sell"
	_, err = e.PostBulkOrder(t.Context(), spotTradablePair(t).String(), []OrderRequest{arg})
	require.ErrorIs(t, err, limits.ErrPriceBelowMin)

	arg.Price = 1000
	_, err = e.PostBulkOrder(t.Context(), spotTradablePair(t).String(), []OrderRequest{arg})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	_, err = e.PostBulkOrder(t.Context(), spotTradablePair(t).String(), []OrderRequest{
		{
			ClientOID: "3d07008668054da6b3cb12e432c2b13a",
			Side:      "buy",
			Type:      "limit",
			Price:     1000,
			Size:      0.01,
		},
		{
			ClientOID: "37245dbe6e134b5c97732bfb36cd4a9d",
			Side:      "buy",
			Type:      "limit",
			Price:     1000,
			Size:      0.01,
		},
	})
	assert.NoError(t, err)
}

func TestCancelSingleOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CancelSingleOrder(t.Context(), "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CancelSingleOrder(t.Context(), "5bd6e9286d99522a52e458de")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelOrderByClientOID(t *testing.T) {
	t.Parallel()
	_, err := e.CancelOrderByClientOID(t.Context(), "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CancelOrderByClientOID(t.Context(), "5bd6e9286d99522a52e458de")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelAllOpenOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CancelAllOpenOrders(t.Context(), "", "")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

const ordersListResponseJSON = `{"currentPage": 1, "pageSize": 1, "totalNum": 153408, "totalPage": 153408, "items": [ { "id": "5c35c02703aa673ceec2a168", "symbol": "BTC-USDT", "opType": "DEAL", "type": "limit", "side": "buy", "price": "10", "size": "2", "funds": "0", "dealFunds": "0.166", "dealSize": "2", "fee": "0", "feeCurrency": "USDT", "stp": "", "stop": "", "stopTriggered": false, "stopPrice": "0", "timeInForce": "GTC", "postOnly": false, "hidden": false, "iceberg": false, "visibleSize": "0", "cancelAfter": 0, "channel": "IOS", "clientOid": "", "remark": "", "tags": "", "isActive": false, "cancelExist": false, "createdAt": 1547026471000, "tradeType": "TRADE" } ] }`

func TestGetOrders(t *testing.T) {
	t.Parallel()
	var resp *OrdersListResponse
	err := json.Unmarshal([]byte(ordersListResponseJSON), &resp)
	assert.NoError(t, err)
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	result, err := e.ListOrders(t.Context(), "", "", "", "", "", time.Time{}, time.Time{})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetRecentOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetRecentOrders(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetOrderByID(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderByID(t.Context(), "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetOrderByID(t.Context(), "5c35c02703aa673ceec2a168")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetOrderByClientOID(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderByClientSuppliedOrderID(t.Context(), "")
	require.ErrorIs(t, err, order.ErrClientOrderIDMustBeSet)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetOrderByClientSuppliedOrderID(t.Context(), "6d539dc614db312")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFills(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetFills(t.Context(), "", "", "", "", "", time.Time{}, time.Time{})
	assert.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.GetFills(t.Context(), "5c35c02703aa673ceec2a168", spotTradablePair(t).String(), "buy", "limit", SpotTradeType, time.Now().Add(-time.Hour*12), time.Now())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

const limitFillsResponseJSON = `[{ "counterOrderId":"5db7ee769797cf0008e3beea", "createdAt":1572335233000, "fee":"0.946357371456", "feeCurrency":"USDT", "feeRate":"0.001", "forceTaker":true, "funds":"946.357371456", "liquidity":"taker", "orderId":"5db7ee805d53620008dce1ba", "price":"9466.8", "side":"buy", "size":"0.09996592", "stop":"", "symbol":"BTC-USDT", "tradeId":"5db7ee8054c05c0008069e21", "tradeType":"MARGIN_TRADE", "type":"market" }, { "counterOrderId":"5db7ee4b5d53620008dcde8e", "createdAt":1572335207000, "fee":"0.94625", "feeCurrency":"USDT", "feeRate":"0.001", "forceTaker":true, "funds":"946.25", "liquidity":"taker", "orderId":"5db7ee675d53620008dce01e", "price":"9462.5", "side":"sell", "size":"0.1", "stop":"", "symbol":"BTC-USDT", "tradeId":"5db7ee6754c05c0008069e03", "tradeType":"MARGIN_TRADE", "type":"market" }]`

func TestGetRecentFills(t *testing.T) {
	t.Parallel()
	var resp []Fill
	err := json.Unmarshal([]byte(limitFillsResponseJSON), &resp)
	assert.NoError(t, err)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetRecentFills(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestPostStopOrder(t *testing.T) {
	t.Parallel()
	_, err := e.PostStopOrder(t.Context(), "", "buy", spotTradablePair(t).String(), "", "", "entry", "CO", SpotTradeType, "", 0.1, 1, 10, 0, 0, true)
	require.ErrorIs(t, err, order.ErrClientOrderIDMustBeSet)
	_, err = e.PostStopOrder(t.Context(), "5bd6e9286d99522a52e458de", "", spotTradablePair(t).String(), "", "", "entry", "CO", SpotTradeType, "", 0.1, 1, 10, 0, 0, true)
	require.ErrorIs(t, err, order.ErrSideIsInvalid)
	_, err = e.PostStopOrder(t.Context(), "5bd6e9286d99522a52e458de", "buy", "", "", "", "entry", "CO", SpotTradeType, "", 0.1, 1, 10, 0, 0, true)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.PostStopOrder(t.Context(), "5bd6e9286d99522a52e458de", "buy", spotTradablePair(t).String(), "", "", "entry", "CO", SpotTradeType, "", 0.1, 1, 10, 0, 0, true)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelStopOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CancelStopOrder(t.Context(), "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CancelStopOrder(t.Context(), "5bd6e9286d99522a52e458de")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelStopOrderByClientOrderID(t *testing.T) {
	t.Parallel()
	_, err := e.CancelStopOrderByClientOrderID(t.Context(), "", spotTradablePair(t).String())
	require.ErrorIs(t, err, order.ErrClientOrderIDMustBeSet)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CancelStopOrderByClientOrderID(t.Context(), "5bd6e9286d99522a52e458de", spotTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelAllStopOrder(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CancelStopOrders(t.Context(), "", "", []string{})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

const stopOrderResponseJSON = `{"id": "vs8hoo8q2ceshiue003b67c0", "symbol": "KCS-USDT", "userId": "60fe4956c43cbc0006562c2c", "status": "NEW", "type": "limit", "side": "buy", "price": "0.01000000000000000000", "size": "0.01000000000000000000", "funds": null, "stp": null, "timeInForce": "GTC", "cancelAfter": -1, "postOnly": false, "hidden": false, "iceberg": false, "visibleSize": null, "channel": "API", "clientOid": "40e0eb9efe6311eb8e58acde48001122", "remark": null, "tags": null, "orderTime": 1629098781127530345, "domainId": "kucoin", "tradeSource": "USER", "tradeType": "TRADE", "feeCurrency": "USDT", "takerFeeRate": "0.00200000000000000000", "makerFeeRate": "0.00200000000000000000", "createdAt": 1629098781128, "stop": "loss", "stopTriggerTime": null, "stopPrice": "10.00000000000000000000" }`

func TestGetStopOrder(t *testing.T) {
	t.Parallel()
	var resp *StopOrder
	err := json.Unmarshal([]byte(stopOrderResponseJSON), &resp)
	assert.NoError(t, err)
	_, err = e.GetStopOrder(t.Context(), "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetStopOrder(t.Context(), "5bd6e9286d99522a52e458de")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetAllStopOrder(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.ListStopOrders(t.Context(), "", "", "", "", []string{}, time.Time{}, time.Time{}, 0, 0)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetStopOrderByClientID(t *testing.T) {
	t.Parallel()
	_, err := e.GetStopOrderByClientID(t.Context(), "", "")
	require.ErrorIs(t, err, order.ErrClientOrderIDMustBeSet)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetStopOrderByClientID(t.Context(), "", "5bd6e9286d99522a52e458de")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelStopOrderByClientID(t *testing.T) {
	t.Parallel()
	_, err := e.CancelStopOrderByClientID(t.Context(), "", "")
	require.ErrorIs(t, err, order.ErrClientOrderIDMustBeSet)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CancelStopOrderByClientID(t.Context(), "", "5bd6e9286d99522a52e458de")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetAllAccounts(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetAllAccounts(t.Context(), currency.EMPTYCODE, "")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetAccount(t *testing.T) {
	t.Parallel()
	_, err := e.GetAccountDetail(t.Context(), "")
	require.ErrorIs(t, err, errAccountIDMissing)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetAccountDetail(t.Context(), "62fcd1969474ea0001fd20e4")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetCrossMarginAccountsDetail(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetCrossMarginAccountsDetail(t.Context(), "KCS", "MARGIN_V2")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetIsolatedMarginAccountDetail(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetIsolatedMarginAccountDetail(t.Context(), marginTradablePair(t).String(), "BTC", "")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesAccountDetail(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetFuturesAccountDetail(t.Context(), currency.USDT)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetSubAccounts(t *testing.T) {
	t.Parallel()
	_, err := e.GetSubAccounts(t.Context(), "", false)
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetSubAccounts(t.Context(), "5caefba7d9575a0688f83c45", false)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetAllFuturesSubAccountBalances(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetAllFuturesSubAccountBalances(t.Context(), currency.BTC)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

const accountLedgerResponseJSON = `{"currentPage": 1, "pageSize": 50, "totalNum": 2, "totalPage": 1, "items": [ { "id": "611a1e7c6a053300067a88d9", "currency": "USDT", "amount": "10.00059547", "fee": "0", "balance": "0", "accountType": "MAIN", "bizType": "Loans Repaid", "direction": "in", "createdAt": 1629101692950, "context": "{\"borrowerUserId\":\"601ad03e50dc810006d242ea\",\"loanRepayDetailNo\":\"611a1e7cc913d000066cf7ec\"}" }, { "id": "611a18bc6a0533000671e1bf", "currency": "USDT", "amount": "10.00059547", "fee": "0", "balance": "0", "accountType": "MAIN", "bizType": "Loans Repaid", "direction": "in", "createdAt": 1629100220843, "context": "{\"borrowerUserId\":\"5e3f4623dbf52d000800292f\",\"loanRepayDetailNo\":\"611a18bc7255c200063ea545\"}" } ] }`

func TestGetAccountLedgers(t *testing.T) {
	t.Parallel()
	var resp *AccountLedgerResponse
	err := json.Unmarshal([]byte(accountLedgerResponseJSON), &resp)
	assert.NoError(t, err)

	_, err = e.GetAccountLedgers(t.Context(), currency.EMPTYCODE, "", "", time.Now(), time.Now().Add(-time.Hour*24*10))
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetAccountLedgers(t.Context(), currency.EMPTYCODE, "", "", time.Time{}, time.Time{})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetAccountLedgersHFTrade(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err := e.GetAccountLedgersHFTrade(t.Context(), currency.BTC, "", "", 0, 10, time.Time{}, time.Now())
	assert.NoError(t, err)
}

func TestGetAccountLedgerHFMargin(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetAccountLedgerHFMargin(t.Context(), currency.BTC, "", "", 0, 0, time.Time{}, time.Time{})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesAccountLedgers(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetFuturesAccountLedgers(t.Context(), currency.BTC, true, time.Time{}, time.Now(), 0, 100)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetAllSubAccountsInfoV1(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetAllSubAccountsInfoV1(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetAllSubAccountsInfoV2(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetAllSubAccountsInfoV2(t.Context(), 0, 30)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetAccountSummaryInformation(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetAccountSummaryInformation(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetAggregatedSubAccountBalance(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetAggregatedSubAccountBalance(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetAllSubAccountsBalanceV2(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetAllSubAccountsBalanceV2(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetPaginatedSubAccountInformation(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetPaginatedSubAccountInformation(t.Context(), 0, 10)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetTransferableBalance(t *testing.T) {
	t.Parallel()
	_, err := e.GetTransferableBalance(t.Context(), currency.EMPTYCODE, "MAIN", "")
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)
	_, err = e.GetTransferableBalance(t.Context(), currency.BTC, "", "")
	require.ErrorIs(t, err, errAccountTypeMissing)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetTransferableBalance(t.Context(), currency.BTC, "MAIN", "")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetUniversalTransfer(t *testing.T) {
	t.Parallel()
	_, err := e.GetUniversalTransfer(t.Context(), &UniversalTransferParam{})
	require.ErrorIs(t, err, common.ErrNilPointer)

	arg := &UniversalTransferParam{
		ToAccountTag: "1234",
	}
	_, err = e.GetUniversalTransfer(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrClientOrderIDMustBeSet)

	arg.ClientSuppliedOrderID = "64ccc0f164781800010d8c09"
	_, err = e.GetUniversalTransfer(t.Context(), arg)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	arg.Amount = 1
	_, err = e.GetUniversalTransfer(t.Context(), arg)
	require.ErrorIs(t, err, errAccountTypeMissing)

	arg.FromAccountType = "MAIN"
	_, err = e.GetUniversalTransfer(t.Context(), arg)
	require.ErrorIs(t, err, errTransferTypeMissing)

	arg.TransferType = "INTERNAL"
	_, err = e.GetUniversalTransfer(t.Context(), arg)
	require.ErrorIs(t, err, errAccountTypeMissing)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.GetUniversalTransfer(t.Context(), &UniversalTransferParam{
		ClientSuppliedOrderID: "64ccc0f164781800010d8c09",
		TransferType:          "INTERNAL",
		Currency:              currency.BTC,
		Amount:                1,
		FromAccountType:       SpotTradeType,
		ToAccountType:         "CONTRACT",
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.GetUniversalTransfer(t.Context(), &UniversalTransferParam{
		ClientSuppliedOrderID: "64ccc0f164781800010d8c09",
		TransferType:          "PARENT_TO_SUB",
		Currency:              currency.BTC,
		Amount:                1,
		FromAccountType:       SpotTradeType,
		ToUserID:              "62f5f5d4d72aaf000122707e",
		ToAccountType:         "CONTRACT",
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestTransferMainToSubAccount(t *testing.T) {
	t.Parallel()
	_, err := e.TransferMainToSubAccount(t.Context(), currency.EMPTYCODE, 1, "62fcd1969474ea0001fd20e4", "OUT", "", "", "5caefba7d9575a0688f83c45")
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)
	_, err = e.TransferMainToSubAccount(t.Context(), currency.BTC, 1, "", "OUT", "", "", "5caefba7d9575a0688f83c45")
	require.ErrorIs(t, err, order.ErrClientOrderIDMustBeSet)
	_, err = e.TransferMainToSubAccount(t.Context(), currency.BTC, 0, "62fcd1969474ea0001fd20e4", "OUT", "", "", "5caefba7d9575a0688f83c45")
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)
	_, err = e.TransferMainToSubAccount(t.Context(), currency.BTC, 1, "62fcd1969474ea0001fd20e4", "", "", "", "5caefba7d9575a0688f83c45")
	require.ErrorIs(t, err, errTransferDirectionRequired)
	_, err = e.TransferMainToSubAccount(t.Context(), currency.BTC, 1, "62fcd1969474ea0001fd20e4", "OUT", "", "", "")
	require.ErrorIs(t, err, errSubUserIDRequired)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.TransferMainToSubAccount(t.Context(), currency.BTC, 1, "62fcd1969474ea0001fd20e4", "OUT", "", "", "5caefba7d9575a0688f83c45")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestMakeInnerTransfer(t *testing.T) {
	t.Parallel()
	_, err := e.MakeInnerTransfer(t.Context(), 0, currency.EMPTYCODE, "62fcd1969474ea0001fd20e4", "trade", "main", "1", "")
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)
	_, err = e.MakeInnerTransfer(t.Context(), 0, currency.USDT, "", "trade", "main", "1", "")
	require.ErrorIs(t, err, order.ErrClientOrderIDMustBeSet)
	_, err = e.MakeInnerTransfer(t.Context(), 0, currency.USDT, "62fcd1969474ea0001fd20e4", "", "main", "", "")
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)
	_, err = e.MakeInnerTransfer(t.Context(), 1, currency.USDT, "62fcd1969474ea0001fd20e4", "", "main", "", "")
	require.ErrorIs(t, err, errAccountTypeMissing)
	_, err = e.MakeInnerTransfer(t.Context(), 5, currency.USDT, "62fcd1969474ea0001fd20e4", "margin_hf", "", "", "")
	require.ErrorIs(t, err, errAccountTypeMissing)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.MakeInnerTransfer(t.Context(), 10, currency.USDT, "62fcd1969474ea0001fd20e4", "main", "trade_hf", "", "")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestTransferToMainOrTradeAccount(t *testing.T) {
	t.Parallel()
	_, err := e.TransferToMainOrTradeAccount(t.Context(), &FundTransferFuturesParam{})
	require.ErrorIs(t, err, common.ErrNilPointer)
	_, err = e.TransferToMainOrTradeAccount(t.Context(), &FundTransferFuturesParam{ReceiveAccountType: "MAIN"})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)
	_, err = e.TransferToMainOrTradeAccount(t.Context(), &FundTransferFuturesParam{Amount: 1, ReceiveAccountType: "MAIN"})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.TransferToMainOrTradeAccount(t.Context(), &FundTransferFuturesParam{
		Amount:             1,
		Currency:           currency.USDT,
		ReceiveAccountType: SpotTradeType,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestTransferToFuturesAccount(t *testing.T) {
	t.Parallel()
	_, err := e.TransferToFuturesAccount(t.Context(), &FundTransferToFuturesParam{})
	require.ErrorIs(t, err, common.ErrNilPointer)
	_, err = e.TransferToFuturesAccount(t.Context(), &FundTransferToFuturesParam{PaymentAccountType: "Main"})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)
	_, err = e.TransferToFuturesAccount(t.Context(), &FundTransferToFuturesParam{PaymentAccountType: "Main", Amount: 12})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.TransferToFuturesAccount(t.Context(), &FundTransferToFuturesParam{
		Amount:             60,
		Currency:           currency.USDT,
		PaymentAccountType: SpotTradeType,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesTransferOutRequestRecords(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetFuturesTransferOutRequestRecords(t.Context(), time.Time{}, time.Now(), "", "", currency.BTC, 0, 10)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCreateDepositAddress(t *testing.T) {
	t.Parallel()
	_, err := e.CreateDepositAddress(t.Context(), &DepositAddressParams{})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CreateDepositAddress(t.Context(), &DepositAddressParams{
		Currency: currency.BTC,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.CreateDepositAddress(t.Context(),
		&DepositAddressParams{
			Currency: currency.USDT,
			Chain:    "TRC20",
		})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetDepositAddressV2(t *testing.T) {
	t.Parallel()
	_, err := e.GetDepositAddressesV2(t.Context(), currency.EMPTYCODE)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetDepositAddressesV2(t.Context(), currency.BTC)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetDepositAddressesV1(t *testing.T) {
	t.Parallel()
	_, err := e.GetDepositAddressV1(t.Context(), currency.EMPTYCODE, "")
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetDepositAddressV1(t.Context(), currency.BTC, "")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

const depositResponseJSON = `{"currentPage": 1, "pageSize": 50, "totalNum": 1, "totalPage": 1, "items": [ { "currency": "XRP", "chain": "xrp", "status": "SUCCESS", "address": "rNFugeoj3ZN8Wv6xhuLegUBBPXKCyWLRkB", "memo": "1919537769", "isInner": false, "amount": "20.50000000", "fee": "0.00000000", "walletTxId": "2C24A6D5B3E7D5B6AA6534025B9B107AC910309A98825BF5581E25BEC94AD83B@e8902757998fc352e6c9d8890d18a71c", "createdAt": 1666600519000, "updatedAt": 1666600549000, "remark": "Deposit" } ] }`

func TestGetDepositList(t *testing.T) {
	t.Parallel()
	var resp DepositResponse
	err := json.Unmarshal([]byte(depositResponseJSON), &resp)
	assert.NoError(t, err)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetDepositList(t.Context(), currency.EMPTYCODE, "", time.Time{}, time.Time{})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

const historicalDepositResponseJSON = `{"currentPage":1, "pageSize":1, "totalNum":9, "totalPage":9, "items":[ { "currency":"BTC", "createAt":1528536998, "amount":"0.03266638", "walletTxId":"55c643bc2c68d6f17266383ac1be9e454038864b929ae7cee0bc408cc5c869e8@12ffGWmMMD1zA1WbFm7Ho3JZ1w6NYXjpFk@234", "isInner":false, "status":"SUCCESS" } ] }`

func TestGetHistoricalDepositList(t *testing.T) {
	t.Parallel()
	var resp *HistoricalDepositWithdrawalResponse
	err := json.Unmarshal([]byte(historicalDepositResponseJSON), &resp)
	assert.NoError(t, err)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetHistoricalDepositList(t.Context(), currency.EMPTYCODE, "", time.Time{}, time.Time{})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetWithdrawalList(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetWithdrawalList(t.Context(), currency.EMPTYCODE, "", time.Time{}, time.Time{})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetHistoricalWithdrawalList(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetHistoricalWithdrawalList(t.Context(), currency.EMPTYCODE, "", time.Time{}, time.Time{})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetWithdrawalQuotas(t *testing.T) {
	t.Parallel()
	_, err := e.GetWithdrawalQuotas(t.Context(), currency.EMPTYCODE, "")
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetWithdrawalQuotas(t.Context(), currency.BTC, "")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestApplyWithdrawal(t *testing.T) {
	t.Parallel()
	_, err := e.ApplyWithdrawal(t.Context(), currency.EMPTYCODE, "0x597873884BC3a6C10cB6Eb7C69172028Fa85B25A", "", "", "", "", false, 1)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)
	_, err = e.ApplyWithdrawal(t.Context(), currency.ETH, "", "", "", "", "", false, 1)
	require.ErrorIs(t, err, errAddressRequired)
	_, err = e.ApplyWithdrawal(t.Context(), currency.ETH, "0x597873884BC3a6C10cB6Eb7C69172028Fa85B25A", "", "", "", "", false, 0)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.ApplyWithdrawal(t.Context(), currency.ETH, "0x597873884BC3a6C10cB6Eb7C69172028Fa85B25A", "", "", "", "", false, 1)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelWithdrawal(t *testing.T) {
	t.Parallel()
	err := e.CancelWithdrawal(t.Context(), "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	err = e.CancelWithdrawal(t.Context(), "5bffb63303aa675e8bbe18f9")
	assert.NoError(t, err)
}

func TestGetBasicFee(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetBasicFee(t.Context(), "1")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetTradingFee(t *testing.T) {
	t.Parallel()
	_, err := e.GetTradingFee(t.Context(), nil)
	require.ErrorIs(t, err, currency.ErrCurrencyPairsEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	loadTradablePairs(t)
	avail, err := e.GetAvailablePairs(asset.Spot)
	assert.NoError(t, err)
	assert.NotEmpty(t, avail)

	pairs := currency.Pairs{avail[0]} //nolint:prealloc // fixed test fixture, not a hot path
	btcusdTradingFee, err := e.GetTradingFee(t.Context(), pairs)
	assert.NoErrorf(t, err, "received %v, expected %v", err, nil)
	assert.Len(t, btcusdTradingFee, 1)

	// NOTE: Test below will error out from an external call as this will exceed
	// the allowed pairs. If this does not error then this endpoint will allow
	// more items to be requested.
	pairs = append(pairs, avail[1:10]...)
	result, err := e.GetTradingFee(t.Context(), pairs)
	assert.NoError(t, err)
	assert.NotNil(t, result)

	got, err := e.GetTradingFee(t.Context(), pairs[:10])
	assert.NoError(t, err)
	assert.Len(t, got, 10)
}

func TestGetFuturesOpenContracts(t *testing.T) {
	t.Parallel()
	result, err := e.GetFuturesOpenContracts(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesContract(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesContract(t.Context(), "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetFuturesContract(t.Context(), "XBTUSDTM")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesTicker(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesTicker(t.Context(), "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	tick, err := e.GetFuturesTicker(t.Context(), "XBTUSDTM")
	if assert.NoError(t, err) {
		assert.Positive(t, tick.Sequence, "Sequence should be positive")
		assert.Equal(t, "XBTUSDTM", tick.Symbol)
		assert.Contains(t, []order.Side{order.Buy, order.Sell}, tick.Side, "Side should be a side")
		assert.Positive(t, tick.Size, "Size should be positive")
		assert.Positive(t, tick.Price.Float64(), "Price should be positive")
		assert.Positive(t, tick.BestBidPrice.Float64(), "BestBidPrice should be positive")
		assert.Positive(t, tick.BestBidSize, "BestBidSize should be positive")
		assert.Positive(t, tick.BestAskPrice.Float64(), "BestAskPrice should be positive")
		assert.Positive(t, tick.BestAskSize, "BestAskSize should be positive")
		assert.NotEmpty(t, tick.TradeID, "TradeID should not be empty")
		assert.WithinRange(t, tick.FilledTime.Time(), time.Now().Add(time.Hour*-24), time.Now().Add(time.Hour))
	}
}

func TestGetFuturesOrderbook(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesOrderbook(t.Context(), "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetFuturesOrderbook(t.Context(), futuresTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesPartOrderbook20(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesPartOrderbook20(t.Context(), "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetFuturesPartOrderbook20(t.Context(), "XBTUSDTM")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesPartOrderbook100(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesPartOrderbook100(t.Context(), "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetFuturesPartOrderbook100(t.Context(), "XBTUSDTM")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesTradeHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesTradeHistory(t.Context(), "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetFuturesTradeHistory(t.Context(), "XBTUSDTM")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesInterestRate(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesInterestRate(t.Context(), "", time.Time{}, time.Time{}, false, false, 0, 0)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)
	result, err := e.GetFuturesInterestRate(t.Context(), futuresTradablePair(t).String(), time.Time{}, time.Time{}, false, false, 0, 0)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesIndexList(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesIndexList(t.Context(), "", time.Time{}, time.Time{}, false, false, 0, 10)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)
	result, err := e.GetFuturesIndexList(t.Context(), futuresTradablePair(t).String(), time.Time{}, time.Time{}, false, false, 0, 10)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesCurrentMarkPrice(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesCurrentMarkPrice(t.Context(), "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetFuturesCurrentMarkPrice(t.Context(), futuresTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesPremiumIndex(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesPremiumIndex(t.Context(), "", time.Time{}, time.Time{}, false, false, 0, 0)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetFuturesPremiumIndex(t.Context(), futuresTradablePair(t).String(), time.Time{}, time.Time{}, false, false, 0, 0)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGet24HourFuturesTransactionVolume(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	resp, err := e.Get24HourFuturesTransactionVolume(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, resp)
}

func TestGetFuturesCurrentFundingRate(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesCurrentFundingRate(t.Context(), "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetFuturesCurrentFundingRate(t.Context(), futuresTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetPublicFundingRate(t *testing.T) {
	t.Parallel()
	_, err := e.GetPublicFundingRate(t.Context(), "", time.Now().Add(-time.Hour*24*30), time.Now().Add(-time.Hour*5))
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetPublicFundingRate(t.Context(), futuresTradablePair(t).String(), time.Now().Add(-time.Hour*24*30), time.Now().Add(-time.Hour*5))
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesServerTime(t *testing.T) {
	t.Parallel()
	result, err := e.GetFuturesServerTime(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesServiceStatus(t *testing.T) {
	t.Parallel()
	result, err := e.GetFuturesServiceStatus(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestFuturesKlineUnmarshalJSON(t *testing.T) {
	t.Parallel()
	data := []byte(`[1746518400000,1806.48,1806.48,1794.41,1794.41,1560]`)
	var target *FuturesKline
	err := json.Unmarshal(data, &target)
	require.NoError(t, err)
	require.NotNil(t, target)
	assert.Equal(t, FuturesKline{
		StartTime: types.Time(time.UnixMilli(1746518400000)),
		Open:      1806.48,
		High:      1806.48,
		Low:       1794.41,
		Close:     1794.41,
		Volume:    1560,
	}, *target)
}

func TestGetFuturesKline(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesKline(t.Context(), 0, "XBTUSDTM", time.Time{}, time.Time{})
	require.ErrorIs(t, err, kline.ErrInvalidInterval)
	_, err = e.GetFuturesKline(t.Context(), int64(kline.ThirtyMin.Duration().Seconds()), futuresTradablePair(t).String(), time.Time{}, time.Time{})
	require.ErrorIs(t, err, kline.ErrUnsupportedInterval)
	_, err = e.GetFuturesKline(t.Context(), int64(kline.ThirtyMin.Duration().Minutes()), "", time.Time{}, time.Time{})
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetFuturesKline(t.Context(), int64(kline.ThirtyMin.Duration().Minutes()), futuresTradablePair(t).String(), time.Time{}, time.Time{})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestPostFuturesOrder(t *testing.T) {
	t.Parallel()
	_, err := e.PostFuturesOrder(t.Context(), &FuturesOrderParam{ClientOrderID: "5bd6e9286d99522a52e458de", Side: "buy"})
	require.ErrorIs(t, err, errInvalidLeverage)
	_, err = e.PostFuturesOrder(t.Context(), &FuturesOrderParam{Side: "buy", Leverage: 1})
	require.ErrorIs(t, err, order.ErrClientOrderIDMustBeSet)
	_, err = e.PostFuturesOrder(t.Context(), &FuturesOrderParam{ClientOrderID: "5bd6e9286d99522a52e458de", Leverage: 1})
	require.ErrorIs(t, err, order.ErrSideIsInvalid)
	_, err = e.PostFuturesOrder(t.Context(), &FuturesOrderParam{ClientOrderID: "5bd6e9286d99522a52e458de", Side: "buy", Leverage: 1})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	// With Stop order configuration
	_, err = e.PostFuturesOrder(t.Context(), &FuturesOrderParam{
		ClientOrderID: "5bd6e9286d99522a52e458de", Side: "buy", Symbol: futuresTradablePair(t), OrderType: "limit", Remark: "10",
		Stop: "up", StopPriceType: "", TimeInForce: "", Size: 1, Price: 1000, StopPrice: 0, Leverage: 1,
	})
	require.ErrorIs(t, err, errInvalidStopPriceType)

	_, err = e.PostFuturesOrder(t.Context(), &FuturesOrderParam{
		ClientOrderID: "5bd6e9286d99522a52e458de", Side: "buy", Symbol: futuresTradablePair(t), OrderType: "limit", Remark: "10",
		Stop: "up", StopPriceType: "TP", TimeInForce: "", Size: 1, Price: 1000, StopPrice: 0, Leverage: 1,
	})
	require.ErrorIs(t, err, limits.ErrPriceBelowMin)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.PostFuturesOrder(t.Context(), &FuturesOrderParam{
		ClientOrderID: "5bd6e9286d99522a52e458de", Side: "buy", Symbol: futuresTradablePair(t), OrderType: "limit", Remark: "10",
		Stop: "up", StopPriceType: "TP", StopPrice: 123456, TimeInForce: "", Size: 1, Price: 1000, Leverage: 1,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)

	// Limit Orders
	_, err = e.PostFuturesOrder(t.Context(), &FuturesOrderParam{
		ClientOrderID: "5bd6e9286d99522a52e458de", Side: "buy", Symbol: futuresTradablePair(t),
		OrderType: "limit", Remark: "10", Leverage: 1,
	})
	require.ErrorIs(t, err, limits.ErrPriceBelowMin)
	_, err = e.PostFuturesOrder(t.Context(), &FuturesOrderParam{ClientOrderID: "5bd6e9286d99522a52e458de", Side: "buy", Symbol: futuresTradablePair(t), OrderType: "limit", Remark: "10", Price: 1000, Leverage: 1})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)
	result, err = e.PostFuturesOrder(t.Context(), &FuturesOrderParam{
		ClientOrderID: "5bd6e9286d99522a52e458de", Side: "buy", Symbol: futuresTradablePair(t), OrderType: "limit", Remark: "10",
		Size: 1, Price: 1000, Leverage: 1,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)

	// Market Orders
	_, err = e.PostFuturesOrder(t.Context(), &FuturesOrderParam{
		ClientOrderID: "5bd6e9286d99522a52e458de", Side: "buy", Symbol: futuresTradablePair(t),
		OrderType: "market", Remark: "10", Leverage: 1,
	})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)
	_, err = e.PostFuturesOrder(t.Context(), &FuturesOrderParam{
		ClientOrderID: "5bd6e9286d99522a52e458de", Side: "buy", Symbol: futuresTradablePair(t), OrderType: "market", Remark: "10",
		Size: 1, Leverage: 1,
	})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	result, err = e.PostFuturesOrder(t.Context(), &FuturesOrderParam{
		ClientOrderID: "5bd6e9286d99522a52e458de",
		Side:          "buy",
		Symbol:        futuresTradablePair(t),
		OrderType:     "limit",
		Remark:        "10",
		Stop:          "",
		StopPriceType: "",
		TimeInForce:   "",
		Size:          1,
		Price:         1000,
		StopPrice:     0,
		Leverage:      1,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestFillFuturesPostOrderArgumentFilter(t *testing.T) {
	t.Parallel()
	err := e.FillFuturesPostOrderArgumentFilter(&FuturesOrderParam{ClientOrderID: "5bd6e9286d99522a52e458de", Side: "buy"})
	require.ErrorIs(t, err, errInvalidLeverage)
	err = e.FillFuturesPostOrderArgumentFilter(&FuturesOrderParam{Side: "buy", Leverage: 1})
	require.ErrorIs(t, err, order.ErrClientOrderIDMustBeSet)
	err = e.FillFuturesPostOrderArgumentFilter(&FuturesOrderParam{ClientOrderID: "5bd6e9286d99522a52e458de", Leverage: 1})
	require.ErrorIs(t, err, order.ErrSideIsInvalid)
	err = e.FillFuturesPostOrderArgumentFilter(&FuturesOrderParam{ClientOrderID: "5bd6e9286d99522a52e458de", Side: "buy", Leverage: 1})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	// With Stop order configuration
	err = e.FillFuturesPostOrderArgumentFilter(&FuturesOrderParam{
		ClientOrderID: "5bd6e9286d99522a52e458de", Side: "buy", Symbol: futuresTradablePair(t), OrderType: "limit", Remark: "10",
		Stop: "up", StopPriceType: "", TimeInForce: "", Size: 1, Price: 1000, StopPrice: 0, Leverage: 1,
	})
	require.ErrorIs(t, err, errInvalidStopPriceType)

	err = e.FillFuturesPostOrderArgumentFilter(&FuturesOrderParam{
		ClientOrderID: "5bd6e9286d99522a52e458de", Side: "buy", Symbol: futuresTradablePair(t), OrderType: "limit", Remark: "10",
		Stop: "up", StopPriceType: "TP", TimeInForce: "", Size: 1, Price: 1000, StopPrice: 0, Leverage: 1,
	})
	require.ErrorIs(t, err, limits.ErrPriceBelowMin)

	err = e.FillFuturesPostOrderArgumentFilter(&FuturesOrderParam{
		ClientOrderID: "5bd6e9286d99522a52e458de", Side: "buy", Symbol: futuresTradablePair(t), OrderType: "limit", Remark: "10",
		Stop: "up", StopPriceType: "TP", StopPrice: 123456, TimeInForce: "", Size: 1, Price: 1000, Leverage: 1,
	})
	assert.NoError(t, err)

	// Limit Orders
	err = e.FillFuturesPostOrderArgumentFilter(&FuturesOrderParam{
		ClientOrderID: "5bd6e9286d99522a52e458de", Side: "buy", Symbol: futuresTradablePair(t),
		OrderType: "limit", Remark: "10", Leverage: 1,
	})
	require.ErrorIs(t, err, limits.ErrPriceBelowMin)
	err = e.FillFuturesPostOrderArgumentFilter(&FuturesOrderParam{ClientOrderID: "5bd6e9286d99522a52e458de", Side: "buy", Symbol: futuresTradablePair(t), OrderType: "limit", Remark: "10", Price: 1000, Leverage: 1})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)
	err = e.FillFuturesPostOrderArgumentFilter(&FuturesOrderParam{
		ClientOrderID: "5bd6e9286d99522a52e458de", Side: "buy", Symbol: futuresTradablePair(t), OrderType: "limit", Remark: "10",
		Size: 1, Price: 1000, Leverage: 1,
	})
	assert.NoError(t, err)

	// Market Orders
	err = e.FillFuturesPostOrderArgumentFilter(&FuturesOrderParam{
		ClientOrderID: "5bd6e9286d99522a52e458de", Side: "buy", Symbol: futuresTradablePair(t),
		OrderType: "market", Remark: "10", Leverage: 1,
	})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)
	err = e.FillFuturesPostOrderArgumentFilter(&FuturesOrderParam{
		ClientOrderID: "5bd6e9286d99522a52e458de", Side: "buy", Symbol: futuresTradablePair(t), OrderType: "market", Remark: "10",
		Size: 0, Leverage: 1,
	})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	err = e.FillFuturesPostOrderArgumentFilter(&FuturesOrderParam{
		ClientOrderID: "5bd6e9286d99522a52e458de",
		Side:          "buy",
		Symbol:        futuresTradablePair(t),
		OrderType:     "limit",
		Remark:        "10",
		Stop:          "",
		StopPriceType: "",
		TimeInForce:   "",
		Size:          1,
		Price:         1000,
		StopPrice:     0,
		Leverage:      1,
	})
	assert.NoError(t, err)
}

func TestPostFuturesOrderTest(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	response, err := e.PostFuturesOrderTest(t.Context(), &FuturesOrderParam{
		ClientOrderID: "5bd6e9286d99522a52e458de",
		Side:          "buy",
		Symbol:        futuresTradablePair(t),
		OrderType:     "market",
		Remark:        "10",
		Stop:          "",
		StopPriceType: "",
		TimeInForce:   "",
		Size:          1,
		StopPrice:     0,
		Leverage:      1,
	})
	assert.NoError(t, err)
	assert.NotNil(t, response)
}

func TestPlaceMultipleFuturesOrders(t *testing.T) {
	t.Parallel()
	_, err := e.PlaceMultipleFuturesOrders(t.Context(), []FuturesOrderParam{})
	require.ErrorIs(t, err, common.ErrEmptyParams)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.PlaceMultipleFuturesOrders(t.Context(), []FuturesOrderParam{
		{
			ClientOrderID: "5c52e11203aa677f33e491",
			Side:          "buy",
			Symbol:        futuresTradablePair(t),
			OrderType:     "limit",
			Price:         2150,
			Size:          2,
			Leverage:      1,
		},
		{
			ClientOrderID: "5c52e11203aa677f33e492",
			Side:          "buy",
			Symbol:        futuresTradablePair(t),
			OrderType:     "limit",
			Price:         32150,
			Size:          2,
			Leverage:      1,
		},
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelFuturesOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CancelFuturesOrderByOrderID(t.Context(), "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CancelFuturesOrderByOrderID(t.Context(), "5bd6e9286d99522a52e458de")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelFuturesOrderByClientOrderID(t *testing.T) {
	t.Parallel()
	_, err := e.CancelFuturesOrderByClientOrderID(t.Context(), "", "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)
	_, err = e.CancelFuturesOrderByClientOrderID(t.Context(), futuresTradablePair(t).String(), "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CancelFuturesOrderByClientOrderID(t.Context(), futuresTradablePair(t).String(), "5bd6e9286d99522a52e458de")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelAllFuturesOpenOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CancelMultipleFuturesLimitOrders(t.Context(), futuresTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelAllFuturesStopOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CancelAllFuturesStopOrders(t.Context(), futuresTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetFuturesOrders(t.Context(), "", "", "", "", time.Time{}, time.Time{})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetUntriggeredFuturesStopOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetUntriggeredFuturesStopOrders(t.Context(), "", "", "", time.Time{}, time.Time{})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesRecentCompletedOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetFuturesRecentCompletedOrders(t.Context(), futuresTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesOrderDetails(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesOrderDetails(t.Context(), "", "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetFuturesOrderDetails(t.Context(), "5cdfc138b21023a909e5ad55", "2212332")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesOrderDetailsByClientID(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesOrderDetailsByClientOrderID(t.Context(), "")
	require.ErrorIs(t, err, order.ErrClientOrderIDMustBeSet)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetFuturesOrderDetailsByClientOrderID(t.Context(), "eresc138b21023a909e5ad59")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesFills(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetFuturesFills(t.Context(), "", "", "", "", time.Time{}, time.Time{})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesRecentFills(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetFuturesRecentFills(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesOpenOrderStats(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesOpenOrderStats(t.Context(), "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetFuturesOpenOrderStats(t.Context(), futuresTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesPosition(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesPosition(t.Context(), "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetFuturesPosition(t.Context(), futuresTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesPositionList(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetFuturesPositionList(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestSetAutoDepositMargin(t *testing.T) {
	t.Parallel()
	_, err := e.SetAutoDepositMargin(t.Context(), "", true)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.SetAutoDepositMargin(t.Context(), futuresTradablePair(t).String(), true)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetMaxWithdrawMargin(t *testing.T) {
	t.Parallel()

	// The mocked scenario pins the margin the caller receives. Returning resp.Float64() alongside
	// the call that fills resp would hand back the zero value instead of the endpoint's.
	t.Run("Mocked", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/v1/margin/maxWithdrawMargin", r.URL.Path, "the request path should be the max withdraw margin endpoint")
			assert.Equal(t, "XBTUSDTM", r.URL.Query().Get("symbol"), "symbol should be the requested contract")
			_, err := fmt.Fprint(w, `{"code":"200000","data":"1.5"}`)
			assert.NoError(t, err, "writing the margin response should not error")
		}))

		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		ex.API.AuthenticatedSupport = true
		ex.SetCredentials(&accounts.Credentials{Key: "key", Secret: "secret", ClientID: "passphrase"})
		require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
		require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestFutures.String(), server.URL), "SetRunningURL must not error")

		got, err := ex.GetMaxWithdrawMargin(t.Context(), "XBTUSDTM")
		require.NoError(t, err, "GetMaxWithdrawMargin must not error")
		assert.Equal(t, 1.5, got, "GetMaxWithdrawMargin should return the margin the endpoint sent, not the pre-call zero value")
	})

	_, err := e.GetMaxWithdrawMargin(t.Context(), "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetMaxWithdrawMargin(t.Context(), futuresTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestRemoveMarginManually(t *testing.T) {
	t.Parallel()
	_, err := e.RemoveMarginManually(t.Context(), &WithdrawMarginResponse{})
	require.ErrorIs(t, err, common.ErrNilPointer)
	_, err = e.RemoveMarginManually(t.Context(), &WithdrawMarginResponse{
		WithdrawAmount: 1,
	})
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.RemoveMarginManually(t.Context(), &WithdrawMarginResponse{
		Symbol:         "ADAUSDTM",
		WithdrawAmount: -1,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestAddMargin(t *testing.T) {
	t.Parallel()
	_, err := e.AddMargin(t.Context(), "", "6200c9b83aecfb000152dasfdee", 1)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.AddMargin(t.Context(), futuresTradablePair(t).String(), "6200c9b83aecfb000152dasfdee", 1)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesRiskLimitLevel(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesRiskLimitLevel(t.Context(), "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetFuturesRiskLimitLevel(t.Context(), futuresTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestUpdateRiskLmitLevel(t *testing.T) {
	t.Parallel()
	_, err := e.FuturesUpdateRiskLmitLevel(t.Context(), "", 2)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.FuturesUpdateRiskLmitLevel(t.Context(), futuresTradablePair(t).String(), 2)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesFundingHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesFundingHistory(t.Context(), "", 0, 0, true, true, time.Time{}, time.Time{})
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetFuturesFundingHistory(t.Context(), futuresTradablePair(t).String(), 0, 0, true, true, time.Time{}, time.Time{})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesAccountOverview(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetFuturesAccountOverview(t.Context(), "BTC")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesTransactionHistory(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetFuturesTransactionHistory(t.Context(), currency.EMPTYCODE, "", 0, 0, true, time.Time{}, time.Time{})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCreateFuturesSubAccountAPIKey(t *testing.T) {
	t.Parallel()
	_, err := e.CreateFuturesSubAccountAPIKey(t.Context(), "", "passphrase", "", "", "subAccName")
	require.ErrorIs(t, err, errRemarkIsRequired)
	_, err = e.CreateFuturesSubAccountAPIKey(t.Context(), "", "passphrase", "", "remark", "")
	require.ErrorIs(t, err, errInvalidSubAccountName)
	_, err = e.CreateFuturesSubAccountAPIKey(t.Context(), "", "", "", "remark", "subAccName")
	require.ErrorIs(t, err, errInvalidPassPhraseInstance)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CreateFuturesSubAccountAPIKey(t.Context(), "", "passphrase", "", "remark", "subAccName")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestTransferFuturesFundsToMainAccount(t *testing.T) {
	t.Parallel()
	var resp *TransferRes
	err := json.Unmarshal([]byte(transferFuturesFundsResponseJSON), &resp)
	assert.NoError(t, err)

	_, err = e.TransferFuturesFundsToMainAccount(t.Context(), 0, currency.USDT, "MAIN")
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)
	_, err = e.TransferFuturesFundsToMainAccount(t.Context(), 1, currency.EMPTYCODE, "MAIN")
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)
	_, err = e.TransferFuturesFundsToMainAccount(t.Context(), 1, currency.ETH, "")
	require.ErrorIs(t, err, errAccountTypeMissing)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.TransferFuturesFundsToMainAccount(t.Context(), 1, currency.USDT, "MAIN")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestTransferFundsToFuturesAccount(t *testing.T) {
	t.Parallel()
	err := e.TransferFundsToFuturesAccount(t.Context(), 0, currency.USDT, "MAIN")
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)
	err = e.TransferFundsToFuturesAccount(t.Context(), 1, currency.EMPTYCODE, "MAIN")
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)
	err = e.TransferFundsToFuturesAccount(t.Context(), 1, currency.USDT, "")
	require.ErrorIs(t, err, errAccountTypeMissing)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	err = e.TransferFundsToFuturesAccount(t.Context(), 1, currency.USDT, "MAIN")
	assert.NoError(t, err)
}

func TestGetFuturesTransferOutList(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesTransferOutList(t.Context(), currency.EMPTYCODE, "", time.Time{}, time.Time{})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetFuturesTransferOutList(t.Context(), currency.USDT, "", time.Time{}, time.Time{})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestFetchTradablePairs(t *testing.T) {
	t.Parallel()
	assetTypes := e.GetAssetTypes(true)
	for _, assetType := range assetTypes {
		result, err := e.FetchTradablePairs(t.Context(), assetType)
		assert.NoError(t, err)
		assert.NotNil(t, result)
	}
}

func TestUpdateOrderbook(t *testing.T) {
	t.Parallel()
	var result *orderbook.Book
	var err error
	for assetType, tp := range assertToTradablePairMap(t) {
		result, err = e.UpdateOrderbook(t.Context(), tp, assetType)
		assert.NoError(t, err)
		assert.NotNil(t, result)
	}
}

func TestMergeRoundedOrderbookLevels(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		levels []orderbook.Level
		exp    []orderbook.Level
	}{
		{
			name:   "empty",
			levels: nil,
			exp:    nil,
		},
		{
			name: "single",
			levels: []orderbook.Level{
				{Price: 9.99, Amount: 1},
			},
			exp: []orderbook.Level{
				{Price: 9.99, Amount: 1},
			},
		},
		{
			name: "adjacentDuplicatesMerge",
			levels: []orderbook.Level{
				{Price: 1e18, Amount: 0.00001405},
				{Price: 1e18, Amount: 0.00064},
				{Price: 9.99, Amount: 1},
			},
			exp: []orderbook.Level{
				{Price: 1e18, Amount: 0.00065405},
				{Price: 9.99, Amount: 1},
			},
		},
		{
			name: "nonAdjacentDuplicatesRemainSeparate",
			levels: []orderbook.Level{
				{Price: 1.0, Amount: 1.0},
				{Price: 2.0, Amount: 2.0},
				{Price: 1.0, Amount: 3.0},
			},
			exp: []orderbook.Level{
				{Price: 1.0, Amount: 1.0},
				{Price: 2.0, Amount: 2.0},
				{Price: 1.0, Amount: 3.0},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			merged := mergeRoundedOrderbookLevels(tc.levels)
			require.Len(t, merged, len(tc.exp), "Merged level count must match expected length")
			for i := range tc.exp {
				assert.Equal(t, tc.exp[i].Price, merged[i].Price, "Merged level price should match expected value")
				assert.InDelta(t, tc.exp[i].Amount, merged[i].Amount, 1e-12, "Merged level amount should match expected value")
			}
		})
	}
}

func TestUpdateTickers(t *testing.T) {
	t.Parallel()
	loadTradablePairs(t)
	for _, a := range e.GetAssetTypes(true) {
		err := e.UpdateTickers(t.Context(), a)
		assert.NoError(t, err)

		pairs, err := e.GetEnabledPairs(a)
		assert.NoError(t, err)
		assert.NotEmpty(t, pairs)

		for _, p := range pairs {
			tick, err := ticker.GetTicker(e.Name, p, a)
			if assert.NoError(t, err) {
				assert.Positivef(t, tick.Last, "%s %s Tick Last should be positive", a, p)
				assert.NotEmptyf(t, tick.Pair, "%s %s Tick Pair should not be empty", a, p)
				assert.Equalf(t, e.Name, tick.ExchangeName, "ExchangeName should be correct")
				assert.Equalf(t, a, tick.AssetType, "AssetType should be correct")
				assert.NotEmptyf(t, tick.LastUpdated, "%s %s Tick LastUpdated should not be empty", a, p)
			}
		}
	}
}

func TestUpdateTicker(t *testing.T) {
	t.Parallel()
	var result *ticker.Price
	var err error
	for assetType, tp := range assertToTradablePairMap(t) {
		result, err = e.UpdateTicker(t.Context(), tp, assetType)
		assert.NoError(t, err)
		assert.NotNil(t, result)
	}
}

func TestGetHistoricCandles(t *testing.T) {
	startTime := time.Now().Add(-time.Hour * 48)
	endTime := time.Now().Add(-time.Hour * 3)
	var result *kline.Item
	var err error
	for assetType, tp := range assertToTradablePairMap(t) {
		result, err = e.GetHistoricCandles(t.Context(), tp, assetType, kline.OneHour, startTime, endTime)
		assert.NoError(t, err)
		assert.NotNil(t, result)
	}
}

func TestGetHistoricCandlesExtended(t *testing.T) {
	startTime := time.Now().Add(-time.Hour * 48 * 10)
	endTime := time.Now().Add(-time.Hour * 1)
	result, err := e.GetHistoricCandlesExtended(t.Context(), futuresTradablePair(t), asset.Futures, kline.FifteenMin, startTime, endTime)
	assert.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.GetHistoricCandlesExtended(t.Context(), spotTradablePair(t), asset.Spot, kline.FifteenMin, startTime, endTime)
	assert.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.GetHistoricCandlesExtended(t.Context(), marginTradablePair(t), asset.Margin, kline.FifteenMin, startTime, endTime)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetServerTime(t *testing.T) {
	t.Parallel()
	for _, a := range []asset.Item{asset.Spot, asset.Futures, asset.Margin} {
		result, err := e.GetServerTime(t.Context(), a)
		assert.NoError(t, err)
		assert.NotNil(t, result)
	}
}

func TestGetRecentTrades(t *testing.T) {
	t.Parallel()
	var result []trade.Data
	var err error
	for assetType, tp := range assertToTradablePairMap(t) {
		result, err = e.GetRecentTrades(t.Context(), tp, assetType)
		assert.NoError(t, err)
		assert.NotNil(t, result)
	}
}

func TestGetOrderHistory(t *testing.T) {
	t.Parallel()
	getOrdersRequest := order.MultiOrderRequest{
		Type:      order.Limit,
		Pairs:     []currency.Pair{futuresTradablePair(t)},
		AssetType: asset.Binary,
		Side:      order.AnySide,
	}
	_, err := e.GetOrderHistory(t.Context(), &getOrdersRequest)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	getOrdersRequest.AssetType = asset.Futures
	result, err := e.GetOrderHistory(t.Context(), &getOrdersRequest)
	assert.NoError(t, err)
	assert.NotNil(t, result)

	getOrdersRequest.AssetType = asset.Spot
	getOrdersRequest.Pairs = []currency.Pair{}
	result, err = e.GetOrderHistory(t.Context(), &getOrdersRequest)
	assert.NoError(t, err)
	assert.NotNil(t, result)

	getOrdersRequest.Pairs = []currency.Pair{spotTradablePair(t)}
	result, err = e.GetOrderHistory(t.Context(), &getOrdersRequest)
	assert.NoError(t, err)
	assert.NotNil(t, result)

	getOrdersRequest.Type = order.OCO
	getOrdersRequest.Pairs = []currency.Pair{}
	result, err = e.GetOrderHistory(t.Context(), &getOrdersRequest)
	assert.NoError(t, err)
	assert.NotNil(t, result)

	getOrdersRequest.Pairs = []currency.Pair{spotTradablePair(t)}
	result, err = e.GetOrderHistory(t.Context(), &getOrdersRequest)
	assert.NoError(t, err)
	assert.NotNil(t, result)

	getOrdersRequest.AssetType = asset.Margin
	getOrdersRequest.Type = order.Stop
	getOrdersRequest.Pairs = []currency.Pair{spotTradablePair(t)}
	result, err = e.GetOrderHistory(t.Context(), &getOrdersRequest)
	assert.NoError(t, err)
	assert.NotNil(t, result)

	getOrdersRequest.Pairs = []currency.Pair{}
	result, err = e.GetOrderHistory(t.Context(), &getOrdersRequest)
	assert.NoError(t, err)
	assert.NotNil(t, result)

	getOrdersRequest.Type = order.StopLimit
	getOrdersRequest.MarginType = margin.Multi
	result, err = e.GetOrderHistory(t.Context(), &getOrdersRequest)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetOrderHistoryExecutionAmounts(t *testing.T) {
	ex := testexch.MockHTTPHandler[Exchange](t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/2") {
			_, err := w.Write([]byte(`{"code":"200000","data":{"id":"2","symbol":"BTC-USDT","type":"limit","side":"buy","tradeType":"TRADE","price":"61000","size":"0.02","dealFunds":"0","dealSize":"0","isActive":true,"createdAt":1735720637000}}`))
			assert.NoError(t, err, "mock unfilled order detail response should be written")
			return
		}
		if strings.HasSuffix(r.URL.Path, "/1") {
			_, err := w.Write([]byte(`{"code":"200000","data":{"id":"1","symbol":"BTC-USDT","type":"limit","side":"buy","tradeType":"TRADE","price":"61000","size":"0.02","dealFunds":"600","dealSize":"0.01","createdAt":1735720637000}}`))
			assert.NoError(t, err, "mock order detail response should be written")
			return
		}
		_, err := w.Write([]byte(`{"code":"200000","data":{"currentPage":1,"pageSize":1,"totalNum":1,"totalPage":1,"items":[{"id":"1","symbol":"BTC-USDT","type":"limit","side":"buy","price":"61000","size":"0.02","dealFunds":"600","dealSize":"0.01","createdAt":1735720637000}]}}`))
		assert.NoError(t, err, "mock order history response should be written")
	}))

	orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{
		AssetType: asset.Spot,
		Side:      order.AnySide,
		Type:      order.AnyType,
	})
	require.NoError(t, err, "GetOrderHistory must not error")
	require.Len(t, orders, 1, "GetOrderHistory must return one order")
	assert.Equal(t, 600.0, orders[0].ExecutedQuoteAmount, "executed quote amount should use dealFunds")
	assert.Equal(t, 60000.0, orders[0].AverageExecutedPrice, "average execution price should be inferred from dealFunds and dealSize")
	detail, err := ex.GetOrderInfo(t.Context(), "1", currency.NewBTCUSDT(), asset.Spot)
	require.NoError(t, err, "GetOrderInfo must not error")
	assert.Equal(t, orders[0].ExecutedQuoteAmount, detail.ExecutedQuoteAmount, "order detail should retain the same filled quote amount as history")
	assert.Equal(t, orders[0].AverageExecutedPrice, detail.AverageExecutedPrice, "order detail should infer the same average execution price as history")
	assert.True(t, detail.LastUpdated.IsZero(), "order detail should not take its update time from the creation time")
	assert.True(t, detail.CloseTime.IsZero(), "a completed spot order should leave its unavailable close time unknown")
	unfilled, err := ex.GetOrderInfo(t.Context(), "2", currency.NewBTCUSDT(), asset.Spot)
	require.NoError(t, err, "GetOrderInfo must not error for an unfilled order")
	assert.Zero(t, unfilled.AverageExecutedPrice, "an unfilled order should not report an average execution price")
	assert.True(t, unfilled.CloseTime.IsZero(), "an active spot order should not report creation time as close time")
	stored := order.Detail{Exchange: ex.Name, OrderID: "2", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot}
	require.NoError(t, stored.UpdateOrderFromDetail(unfilled), "unfilled order merge must not error")
	assert.Zero(t, stored.AverageExecutedPrice, "an unfilled order merge should not store a NaN average")
}

func TestGetActiveOrders(t *testing.T) {
	t.Parallel()
	var getOrdersRequest order.MultiOrderRequest

	loadTradablePairs(t)
	enabledPairs, err := e.GetEnabledPairs(asset.Spot)
	assert.NoError(t, err)
	getOrdersRequest = order.MultiOrderRequest{
		Pairs:     enabledPairs,
		AssetType: asset.Spot,
		Side:      order.Buy,

		Type: order.OptimalLimit,
	}
	_, err = e.GetActiveOrders(t.Context(), &getOrdersRequest)
	require.ErrorIs(t, err, order.ErrUnsupportedOrderType)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	getOrdersRequest.Type = order.Limit
	_, err = e.GetActiveOrders(t.Context(), &getOrdersRequest)
	assert.NoError(t, err)

	getOrdersRequest.Pairs = []currency.Pair{}
	_, err = e.GetActiveOrders(t.Context(), &getOrdersRequest)
	assert.NoError(t, err)

	getOrdersRequest.Type = order.Market
	_, err = e.GetActiveOrders(t.Context(), &getOrdersRequest)
	assert.NoError(t, err)

	enabledPairs, err = e.GetEnabledPairs(asset.Spot)
	assert.NoError(t, err)

	getOrdersRequest = order.MultiOrderRequest{
		Type:      order.Limit,
		Pairs:     enabledPairs,
		AssetType: asset.Margin,
		Side:      order.Buy,
	}
	_, err = e.GetActiveOrders(t.Context(), &getOrdersRequest)
	assert.NoError(t, err)

	getOrdersRequest.Pairs = []currency.Pair{}
	_, err = e.GetActiveOrders(t.Context(), &getOrdersRequest)
	assert.NoError(t, err)

	getOrdersRequest.Type = order.Market
	_, err = e.GetActiveOrders(t.Context(), &getOrdersRequest)
	assert.NoError(t, err)

	getOrdersRequest.Type = order.OCO
	_, err = e.GetActiveOrders(t.Context(), &getOrdersRequest)
	assert.NoError(t, err)

	getOrdersRequest.Type = order.StopMarket
	_, err = e.GetActiveOrders(t.Context(), &getOrdersRequest)
	assert.NoError(t, err)

	getOrdersRequest.Type = order.Stop
	_, err = e.GetActiveOrders(t.Context(), &getOrdersRequest)
	assert.NoError(t, err)

	enabledPairs, err = e.GetEnabledPairs(asset.Futures)
	assert.NoError(t, err)

	getOrdersRequest = order.MultiOrderRequest{
		Type:      order.Limit,
		Pairs:     enabledPairs,
		AssetType: asset.Futures,
		Side:      order.Buy,
	}
	_, err = e.GetActiveOrders(t.Context(), &getOrdersRequest)
	assert.NoError(t, err)

	getOrdersRequest.Pairs = []currency.Pair{}
	_, err = e.GetActiveOrders(t.Context(), &getOrdersRequest)
	assert.NoError(t, err)

	getOrdersRequest.Type = order.StopLimit
	_, err = e.GetActiveOrders(t.Context(), &getOrdersRequest)
	assert.NoError(t, err)
}

func TestGetFeeByType(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetFeeByType(t.Context(), &exchange.FeeBuilder{
		Amount:              1,
		FeeType:             exchange.CryptocurrencyTradeFee,
		Pair:                currency.NewPairWithDelimiter(currency.BTC.String(), currency.USDT.String(), currency.DashDelimiter),
		PurchasePrice:       1,
		FiatCurrency:        currency.USD,
		BankTransactionType: exchange.WireTransfer,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestValidateAPICredentials(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	for _, at := range e.CurrencyPairs.GetAssetTypes(true) {
		err := e.ValidateAPICredentials(t.Context(), at)
		assert.NoError(t, err)
	}
}

func TestGetAvailableTransferChains(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetAvailableTransferChains(t.Context(), currency.BTC)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetWithdrawalsHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetWithdrawalsHistory(t.Context(), currency.BTC, asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetWithdrawalsHistory(t.Context(), currency.BTC, asset.Futures)
	assert.NoError(t, err)
	assert.NotNil(t, result)
	result, err = e.GetWithdrawalsHistory(t.Context(), currency.BTC, asset.Spot)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetOrderInfo(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	var result *order.Detail
	var err error
	result, err = e.GetOrderInfo(t.Context(), "54541241349183409134134133", futuresTradablePair(t), asset.Futures)
	assert.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.GetOrderInfo(t.Context(), "54541241349183409134134133", spotTradablePair(t), asset.Spot)
	assert.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.GetOrderInfo(t.Context(), "54541241349183409134134133", marginTradablePair(t), asset.Margin)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetDepositAddress(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err := e.GetDepositAddress(t.Context(), currency.BTC, "", "")
	assert.Truef(t, err == nil || errors.Is(err, errNoDepositAddress), "GetDepositAddress should not error: %s", err)
}

func TestWithdrawCryptocurrencyFunds(t *testing.T) {
	t.Parallel()
	_, err := e.WithdrawCryptocurrencyFunds(t.Context(), &withdraw.Request{
		Exchange: e.Name,
		Amount:   0.00000000001,
		Crypto: withdraw.CryptoRequest{
			Address: core.BitcoinDonationAddress,
		},
	})
	assert.ErrorContains(t, err, withdraw.ErrStrNoCurrencySet)
	_, err = e.WithdrawCryptocurrencyFunds(t.Context(), &withdraw.Request{
		Exchange: e.Name,
		Amount:   0.00000000001,
		Currency: currency.BTC,
		Crypto:   withdraw.CryptoRequest{},
	})
	assert.ErrorContains(t, err, "address cannot be empty")
	_, err = e.WithdrawCryptocurrencyFunds(t.Context(), &withdraw.Request{
		Exchange: e.Name,
		Currency: currency.BTC,
		Crypto: withdraw.CryptoRequest{
			Address: core.BitcoinDonationAddress,
		},
	})
	assert.ErrorContains(t, err, withdraw.ErrStrAmountMustBeGreaterThanZero)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.WithdrawCryptocurrencyFunds(t.Context(), &withdraw.Request{
		Exchange: e.Name,
		Amount:   -0.1,
		Currency: currency.BTC,
		Crypto: withdraw.CryptoRequest{
			Address: core.BitcoinDonationAddress,
		},
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestSubmitOrder(t *testing.T) {
	t.Parallel()
	_, err := e.SubmitOrder(t.Context(), nil)
	assert.ErrorIs(t, err, order.ErrSubmissionIsNil, "SubmitOrder should error for a nil submission")

	orderSubmission := &order.Submit{
		Pair:          futuresTradablePair(t),
		Exchange:      e.Name,
		Side:          order.Bid,
		Type:          order.Limit,
		Price:         1,
		Amount:        100000,
		ClientOrderID: "myOrder",
		AssetType:     asset.Options,
	}
	_, err = e.SubmitOrder(t.Context(), orderSubmission)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	orderSubmission.AssetType = asset.Futures
	orderSubmission.Pair = futuresTradablePair(t)
	result, err := e.SubmitOrder(t.Context(), orderSubmission)
	assert.NoError(t, err)
	assert.NotNil(t, result)

	orderSubmission.Type = order.OCO
	orderSubmission.TriggerPrice = 50000
	orderSubmission.TriggerPriceType = order.LastPrice
	_, err = e.SubmitOrder(t.Context(), orderSubmission)
	require.ErrorIs(t, err, order.ErrUnsupportedOrderType)

	// Spot order creation tests
	spotOrderSubmission := &order.Submit{
		Side:          order.Buy,
		AssetType:     asset.Spot,
		Pair:          spotTradablePair(t),
		Type:          order.Limit,
		Price:         1,
		Amount:        100000,
		ClientOrderID: "myOrder",
	}
	result, err = e.SubmitOrder(t.Context(), spotOrderSubmission)
	assert.NoError(t, err)
	assert.NotNil(t, result)

	spotOrderSubmission.Type = order.StopLimit
	spotOrderSubmission.RiskManagementModes = order.RiskManagementModes{
		StopEntry: order.RiskManagement{
			Enabled:          true,
			Price:            1234,
			TriggerPriceType: order.LastPrice,
		},
	}
	result, err = e.SubmitOrder(t.Context(), spotOrderSubmission)
	assert.NoError(t, err)
	assert.NotNil(t, result)

	spotOrderSubmission.Type = order.OCO
	spotOrderSubmission.Side = order.Sell
	spotOrderSubmission.RiskManagementModes.TakeProfit = order.RiskManagement{
		Enabled:          true,
		Price:            1334,
		TriggerPriceType: order.LastPrice,
	}
	spotOrderSubmission.RiskManagementModes.StopLoss = order.RiskManagement{
		Enabled:          true,
		Price:            1234,
		TriggerPriceType: order.LastPrice,
	}
	result, err = e.SubmitOrder(t.Context(), spotOrderSubmission)
	assert.NoError(t, err)
	assert.NotNil(t, result)

	spotOrderSubmission.Type = order.ConditionalStop
	_, err = e.SubmitOrder(t.Context(), spotOrderSubmission)
	require.ErrorIs(t, err, order.ErrUnsupportedOrderType)

	// Margin order creation tests
	marginOrderSubmission := &order.Submit{
		Side:          order.Buy,
		AssetType:     asset.Margin,
		Pair:          marginTradablePair(t),
		Type:          order.Limit,
		Price:         1,
		Amount:        100000,
		ClientOrderID: "myOrder",
	}
	result, err = e.SubmitOrder(t.Context(), marginOrderSubmission)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelOrder(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	orderCancellation := &order.Cancel{
		OrderID:   "1",
		AccountID: "1",
		Pair:      futuresTradablePair(t),
		AssetType: asset.Options,
	}
	err := e.CancelOrder(t.Context(), orderCancellation)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	orderCancellation.AssetType = asset.Futures
	err = e.CancelOrder(t.Context(), orderCancellation)
	assert.NoError(t, err)

	orderCancellation.OrderID = ""
	orderCancellation.ClientOrderID = "12345"
	err = e.CancelOrder(t.Context(), orderCancellation)
	assert.NoError(t, err)

	orderCancellation.Pair = currency.EMPTYPAIR
	err = e.CancelOrder(t.Context(), orderCancellation)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	orderCancellation.AssetType = asset.Spot
	orderCancellation.Pair = spotTradablePair(t)
	err = e.CancelOrder(t.Context(), orderCancellation)
	assert.NoError(t, err)

	orderCancellation.Type = order.OCO
	err = e.CancelOrder(t.Context(), orderCancellation)
	assert.NoError(t, err)

	orderCancellation.OrderID = "12345"
	orderCancellation.ClientOrderID = ""
	err = e.CancelOrder(t.Context(), orderCancellation)
	assert.NoError(t, err)

	orderCancellation.Type = order.Stop
	err = e.CancelOrder(t.Context(), orderCancellation)
	assert.NoError(t, err)

	orderCancellation.OrderID = ""
	orderCancellation.ClientOrderID = "12345"
	err = e.CancelOrder(t.Context(), orderCancellation)
	assert.NoError(t, err)

	orderCancellation.Type = order.Limit
	orderCancellation.AssetType = asset.Margin
	err = e.CancelOrder(t.Context(), orderCancellation)
	assert.NoError(t, err)

	orderCancellation.ClientOrderID = ""
	orderCancellation.OrderID = "12345"
	err = e.CancelOrder(t.Context(), orderCancellation)
	assert.NoError(t, err)

	orderCancellation.AssetType = asset.Margin
	err = e.CancelOrder(t.Context(), orderCancellation)
	assert.NoError(t, err)

	orderCancellation.ClientOrderID = ""
	orderCancellation.OrderID = "12345"
	orderCancellation.AssetType = asset.Margin
	err = e.CancelOrder(t.Context(), orderCancellation)
	assert.NoError(t, err)
}

func TestCancelAllOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CancelAllOrders(t.Context(), &order.Cancel{
		AssetType:  asset.Futures,
		MarginType: margin.Isolated,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)

	_, err = e.CancelAllOrders(t.Context(), &order.Cancel{
		AssetType:  asset.Margin,
		MarginType: margin.Isolated,
	})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	result, err = e.CancelAllOrders(t.Context(), &order.Cancel{
		AssetType: asset.Spot,
		Type:      order.OCO,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.CancelAllOrders(t.Context(), &order.Cancel{
		AssetType: asset.Spot,
		Type:      order.Stop,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.CancelAllOrders(t.Context(), &order.Cancel{
		AssetType: asset.Spot,
		Type:      order.StopLimit,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

const (
	subUserResponseJSON              = `{"userId":"635002438793b80001dcc8b3", "uid":62356, "subName":"margin01", "status":2, "type":4, "access":"Margin", "createdAt":1666187844000, "remarks":null }`
	transferFuturesFundsResponseJSON = `{"applyId": "620a0bbefeaa6a000110e833", "bizNo": "620a0bbefeaa6a000110e832", "payAccountType": "CONTRACT", "payTag": "DEFAULT", "remark": "", "recAccountType": "MAIN", "recTag": "DEFAULT", "recRemark": "", "recSystem": "KUCOIN", "status": "PROCESSING", "currency": "USDT", "amount": "0.001", "fee": "0", "sn": 889048787670001, "reason": "", "createdAt": 1644825534000, "updatedAt": 1644825534000}`
	modifySubAccountSpotAPIs         = `{"subName": "AAAAAAAAAA0007", "remark": "remark", "apiKey": "630325e0e750870001829864", "apiSecret": "110f31fc-61c5-4baf-a29f-3f19a62bbf5d", "passphrase": "passphrase", "permission": "General", "ipWhitelist": "", "createdAt": 1661150688000}`
)

func TestCreateSubUser(t *testing.T) {
	t.Parallel()
	var resp *SubAccount
	err := json.Unmarshal([]byte(subUserResponseJSON), &resp)
	assert.NoError(t, err)
	_, err = e.CreateSubUser(t.Context(), "", "Subaccount-1", "", "")
	require.ErrorIs(t, err, errInvalidSubAccountName)
	_, err = e.CreateSubUser(t.Context(), "Subaccount-2", "", "", "")
	require.ErrorIs(t, err, errInvalidPassPhraseInstance)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CreateSubUser(t.Context(), "Subaccount-2", "Subaccount-1", "", "")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetSubAccountSpotAPIList(t *testing.T) {
	t.Parallel()
	_, err := e.GetSubAccountSpotAPIList(t.Context(), "", "")
	require.ErrorIs(t, err, errInvalidSubAccountName)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetSubAccountSpotAPIList(t.Context(), "Sam", "")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCreateSpotAPIsForSubAccount(t *testing.T) {
	t.Parallel()
	_, err := e.CreateSpotAPIsForSubAccount(t.Context(), &SpotAPISubAccountParams{
		SubAccountName: "",
		Passphrase:     "mysecretPassphrase123",
		Remark:         "the-remark",
	})
	require.ErrorIs(t, err, errInvalidSubAccountName)
	_, err = e.CreateSpotAPIsForSubAccount(t.Context(), &SpotAPISubAccountParams{
		SubAccountName: "gocryptoTrader1",
		Passphrase:     "",
		Remark:         "the-remark",
	})
	require.ErrorIs(t, err, errInvalidPassPhraseInstance)
	_, err = e.CreateSpotAPIsForSubAccount(t.Context(), &SpotAPISubAccountParams{
		SubAccountName: "gocryptoTrader1",
		Passphrase:     "mysecretPassphrase123",
		Remark:         "",
	})
	require.ErrorIs(t, err, errRemarkIsRequired)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CreateSpotAPIsForSubAccount(t.Context(), &SpotAPISubAccountParams{
		SubAccountName: "gocryptoTrader1",
		Passphrase:     "mysecretPassphrase123",
		Remark:         "the-remark",
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestModifySubAccountSpotAPIs(t *testing.T) {
	t.Parallel()
	var resp SpotAPISubAccount
	err := json.Unmarshal([]byte(modifySubAccountSpotAPIs), &resp)
	assert.NoError(t, err)
	_, err = e.ModifySubAccountSpotAPIs(t.Context(), &SpotAPISubAccountParams{
		APIKey: "65e7f22077172b0001f9ee41", SubAccountName: "", Passphrase: "mysecretPassphrase123",
	})
	require.ErrorIs(t, err, errInvalidSubAccountName)
	_, err = e.ModifySubAccountSpotAPIs(t.Context(), &SpotAPISubAccountParams{
		SubAccountName: "gocryptoTrader1", Passphrase: "mysecretPassphrase123",
	})
	require.ErrorIs(t, err, errAPIKeyRequired)
	_, err = e.ModifySubAccountSpotAPIs(t.Context(), &SpotAPISubAccountParams{
		APIKey: "65e7f22077172b0001f9ee41", SubAccountName: "gocryptoTrader1", Passphrase: "",
	})
	require.ErrorIs(t, err, errInvalidPassPhraseInstance)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.ModifySubAccountSpotAPIs(t.Context(), &SpotAPISubAccountParams{
		SubAccountName: "gocryptoTrader1",
		Passphrase:     "mysecretPassphrase123",
		APIKey:         apiCredentials.Key,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestDeleteSubAccountSpotAPI(t *testing.T) {
	t.Parallel()
	_, err := e.DeleteSubAccountSpotAPI(t.Context(), "65e7f22077172b0001f9ee41", "", "the-passphrase")
	require.ErrorIs(t, err, errInvalidSubAccountName)
	_, err = e.DeleteSubAccountSpotAPI(t.Context(), "", "gocryptoTrader1", "the-passphrase")
	require.ErrorIs(t, err, errAPIKeyRequired)
	_, err = e.DeleteSubAccountSpotAPI(t.Context(), "65e7f22077172b0001f9ee41", "gocryptoTrader1", "")
	require.ErrorIs(t, err, errInvalidPassPhraseInstance)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.DeleteSubAccountSpotAPI(t.Context(), apiCredentials.Key, "gocryptoTrader1", "the-passphrase")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetUserInfoOfAllSubAccounts(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetUserInfoOfAllSubAccounts(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetPaginatedListOfSubAccounts(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetPaginatedListOfSubAccounts(t.Context(), 1, 100)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFundingHistory(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetAccountFundingHistory(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

// getFirstTradablePairOfAssets updates ex's tradable pairs and returns the first enabled pair of each asset
func getFirstTradablePairOfAssets(ctx context.Context, ex *Exchange) (map[asset.Item]currency.Pair, error) {
	if err := ex.UpdateTradablePairs(ctx); err != nil {
		return nil, fmt.Errorf("error updating tradable pairs: %w", err)
	}
	return firstEnabledPairs(ex)
}

// firstEnabledPairs returns ex's first enabled spot, margin and futures pairs, the futures one without
// a delimiter, as its endpoints take a symbol
func firstEnabledPairs(ex *Exchange) (map[asset.Item]currency.Pair, error) {
	pairs := make(map[asset.Item]currency.Pair, 3)
	for _, a := range []asset.Item{asset.Spot, asset.Margin, asset.Futures} {
		enabled, err := ex.GetEnabledPairs(a)
		if err != nil {
			return nil, fmt.Errorf("error getting %s enabled pairs: %w", a, err)
		}
		if len(enabled) == 0 {
			return nil, fmt.Errorf("%w: %s", errNoEnabledPairs, a)
		}
		pairs[a] = enabled[0]
	}
	futuresPair := pairs[asset.Futures]
	futuresPair.Delimiter = ""
	pairs[asset.Futures] = futuresPair
	return pairs, nil
}

func TestGetFirstTradablePairOfAssets(t *testing.T) {
	t.Parallel()
	serve := func(t *testing.T, ex *Exchange, handler http.HandlerFunc) {
		t.Helper()
		server := httptest.NewTestServer(t, handler)
		require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
		for _, ep := range []exchange.URL{exchange.RestSpot, exchange.RestFutures} {
			require.NoError(t, ex.API.Endpoints.SetRunningURL(ep.String(), server.URL), "SetRunningURL must not error")
		}
	}

	t.Run("update fails", func(t *testing.T) {
		t.Parallel()
		ex := testInstance(t)
		serve(t, ex, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, `{"code":"400100","msg":"unavailable"}`, http.StatusBadRequest)
		})
		_, err := getFirstTradablePairOfAssets(t.Context(), ex)
		assert.ErrorContains(t, err, "error updating tradable pairs", "a failed update should be returned rather than ending the process")
		assert.ErrorContains(t, err, "400100", "the error should come from the stub server rather than the network")
	})

	t.Run("update succeeds", func(t *testing.T) {
		t.Parallel()
		ex := testInstance(t)
		serve(t, ex, func(w http.ResponseWriter, r *http.Request) {
			var body string
			switch r.URL.Path {
			case "/v2/symbols":
				body = `{"code":"200000","data":[{"symbol":"ETH-USDT","baseCurrency":"ETH","quoteCurrency":"USDT","enableTrading":true,"isMarginEnabled":true}]}`
			case "/v1/contracts/active":
				body = `{"code":"200000","data":[{"symbol":"ETHUSDTM","baseCurrency":"ETH","quoteCurrency":"USDT","status":"Open"}]}`
			default:
				http.Error(w, `{"code":"400100","msg":"unexpected path"}`, http.StatusBadRequest)
				return
			}
			_, err := fmt.Fprint(w, body)
			assert.NoError(t, err, "writing the response should not error")
		})
		pairs, err := getFirstTradablePairOfAssets(t.Context(), ex)
		require.NoError(t, err, "getFirstTradablePairOfAssets must not error")
		exp := map[asset.Item]currency.Pair{
			asset.Spot:    currency.NewPairWithDelimiter("ETH", "USDT", "-"),
			asset.Margin:  currency.NewPairWithDelimiter("ETH", "USDT", "-"),
			asset.Futures: currency.NewPairWithDelimiter("ETH", "USDTM", ""),
		}
		assert.Equal(t, exp, pairs, "the first enabled pair of each asset should come from the updated pairs")
	})
}

func TestFirstEnabledPairs(t *testing.T) {
	t.Parallel()
	ex := testInstance(t)
	pairs, err := firstEnabledPairs(ex)
	require.NoError(t, err, "firstEnabledPairs must not error")
	for _, a := range []asset.Item{asset.Spot, asset.Margin, asset.Futures} {
		enabled, err := ex.GetEnabledPairs(a)
		require.NoErrorf(t, err, "GetEnabledPairs must not error for %s", a)
		exp := enabled[0]
		if a == asset.Futures {
			exp.Delimiter = ""
		}
		assert.Equalf(t, exp, pairs[a], "firstEnabledPairs should return the first enabled %s pair", a)
	}

	ex = testInstance(t)
	require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Margin, false), "SetAssetEnabled must not error")
	_, err = firstEnabledPairs(ex)
	assert.ErrorIs(t, err, asset.ErrNotEnabled, "a disabled asset should be reported")

	ex = testInstance(t)
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, nil, true), "StorePairs must not error")
	_, err = firstEnabledPairs(ex)
	assert.ErrorIs(t, err, errNoEnabledPairs, "an asset with no enabled pairs should be reported rather than indexed")
}

func TestUpdateAccountBalances(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	assetTypes := e.GetAssetTypes(true)
	for _, assetType := range assetTypes {
		result, err := e.UpdateAccountBalances(t.Context(), assetType)
		assert.NoError(t, err)
		assert.NotNil(t, result)
	}
}

func TestGetFuturesContractDetails(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesContractDetails(t.Context(), asset.Spot)
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset)

	_, err = e.GetFuturesContractDetails(t.Context(), asset.USDTMarginedFutures)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	result, err := e.GetFuturesContractDetails(t.Context(), asset.Futures)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetLatestFundingRates(t *testing.T) {
	t.Parallel()
	_, err := e.GetLatestFundingRates(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer)

	req := &fundingrate.LatestRateRequest{
		Asset: asset.Futures,
		Pair:  currency.NewBTCUSD(),
	}
	_, err = e.GetLatestFundingRates(t.Context(), req)
	require.ErrorIs(t, err, futures.ErrNotPerpetualFuture)

	req = &fundingrate.LatestRateRequest{
		Asset: asset.Futures,
		Pair:  currency.NewPair(currency.XBT, currency.USDTM),
	}
	resp, err := e.GetLatestFundingRates(t.Context(), req)
	assert.NoError(t, err)
	assert.Len(t, resp, 1)

	req = &fundingrate.LatestRateRequest{
		Asset: asset.Futures,
		Pair:  currency.EMPTYPAIR,
	}
	resp, err = e.GetLatestFundingRates(t.Context(), req)
	assert.NoError(t, err)
	assert.NotEmpty(t, resp)
}

func TestIsPerpetualFutureCurrency(t *testing.T) {
	t.Parallel()
	is, err := e.IsPerpetualFutureCurrency(asset.Spot, currency.EMPTYPAIR)
	assert.NoError(t, err)
	assert.False(t, is)
	is, err = e.IsPerpetualFutureCurrency(asset.Futures, currency.EMPTYPAIR)
	assert.NoError(t, err)
	assert.False(t, is)
	is, err = e.IsPerpetualFutureCurrency(asset.Futures, currency.NewPair(currency.XBT, currency.EOS))
	assert.NoError(t, err)
	assert.False(t, is)
	is, err = e.IsPerpetualFutureCurrency(asset.Futures, currency.NewPair(currency.XBT, currency.USDTM))
	assert.NoError(t, err)
	assert.True(t, is)
	is, err = e.IsPerpetualFutureCurrency(asset.Futures, currency.NewPair(currency.XBT, currency.USDM))
	assert.NoError(t, err)
	assert.True(t, is)
}

func TestChangePositionMargin(t *testing.T) {
	t.Parallel()
	_, err := e.ChangePositionMargin(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer)

	req := &margin.PositionChangeRequest{}
	_, err = e.ChangePositionMargin(t.Context(), req)
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset)

	req.Asset = asset.Futures
	_, err = e.ChangePositionMargin(t.Context(), req)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	req.Pair = currency.NewPair(currency.XBT, currency.USDTM)
	_, err = e.ChangePositionMargin(t.Context(), req)
	require.ErrorIs(t, err, margin.ErrMarginTypeUnsupported)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	req.MarginType = margin.Isolated
	result, err := e.ChangePositionMargin(t.Context(), req)
	assert.NoError(t, err)
	assert.NotNil(t, result)

	req.NewAllocatedMargin = 1337
	result, err = e.ChangePositionMargin(t.Context(), req)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesPositionSummary(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesPositionSummary(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer)

	req := &futures.PositionSummaryRequest{}
	_, err = e.GetFuturesPositionSummary(t.Context(), req)
	require.ErrorIs(t, err, futures.ErrNotPerpetualFuture)

	req.Asset = asset.Futures
	_, err = e.GetFuturesPositionSummary(t.Context(), req)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	req.Pair = currency.NewPair(currency.XBT, currency.USDTM)
	result, err := e.GetFuturesPositionSummary(t.Context(), req)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesPositionOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesPositionOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer)

	req := &futures.PositionsRequest{}
	_, err = e.GetFuturesPositionOrders(t.Context(), req)
	require.ErrorIs(t, err, futures.ErrNotPerpetualFuture)

	req.Asset = asset.Futures
	_, err = e.GetFuturesPositionOrders(t.Context(), req)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	req.Pairs = currency.Pairs{
		currency.NewPair(currency.XBT, currency.USDTM),
	}
	_, err = e.GetFuturesPositionOrders(t.Context(), req)
	require.ErrorIs(t, err, common.ErrDateUnset)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		req.EndDate = time.Now()
		req.StartDate = req.EndDate.Add(-time.Hour * 24 * 7)
		_, err := e.GetFuturesPositionOrders(t.Context(), req)
		assert.NoError(t, err, "GetFuturesPositionOrders should not error")

		req.StartDate = req.EndDate.Add(-time.Hour * 24 * 30)
		_, err = e.GetFuturesPositionOrders(t.Context(), req)
		require.ErrorIs(t, err, futures.ErrOrderHistoryTooLarge, "GetFuturesPositionOrders must reject a window past KuCoin's history")

		req.RespectOrderHistoryLimits = true
		result, err := e.GetFuturesPositionOrders(t.Context(), req)
		assert.NoError(t, err, "GetFuturesPositionOrders should shorten the window")
		assert.NotNil(t, result, "GetFuturesPositionOrders should return a result")
	})

	t.Run("contract values", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
		ex.SkipAuthCheck = true
		server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var data any = []map[string]any{{"symbol": "XBTUSDTM", "baseCurrency": "XBT", "multiplier": 0.001}, {"symbol": "XBTUSDM", "baseCurrency": "XBT", "multiplier": -1, "isInverse": true}}
			if r.URL.Path == "/v1/orders" {
				data = map[string]any{"items": []map[string]any{{"id": "1", "symbol": r.URL.Query().Get("symbol"), "type": "limit", "side": "buy", "price": "61000", "size": 3, "filledSize": 2, "isActive": true, "status": "open"}}}
			}
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"code": "200000", "data": data}), "writing the reply should not error")
		}))
		require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
		require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestFutures.String(), server.URL), "SetRunningURL must not error")

		contracts := []struct {
			name  string
			pair  currency.Pair
			value float64
		}{
			{"inverse", currency.NewPairWithDelimiter("XBT", "USDM", ""), 1},
			{"linear", currency.NewPairWithDelimiter("XBT", "USDTM", ""), 0.001},
			{"expired", currency.NewPairWithDelimiter("XBT", "MH26", ""), 1}, // no longer listed, so its orders stay in contracts
		}
		req := &futures.PositionsRequest{Asset: asset.Futures, StartDate: time.Unix(1735720000, 0), EndDate: time.Unix(1735721000, 0)}
		for i := range contracts {
			req.Pairs = append(req.Pairs, contracts[i].pair)
		}
		positions, err := ex.GetFuturesPositionOrders(t.Context(), req)
		require.NoError(t, err, "GetFuturesPositionOrders must not error")
		require.Len(t, positions, len(contracts), "every contract must have a position")
		for i, tc := range contracts {
			require.Lenf(t, positions[i].Orders, 1, "the %s contract must have its order", tc.name)
			o := &positions[i].Orders[0]
			assert.Truef(t, tc.pair.Equal(o.Pair), "the %s contract should have its own order", tc.name)
			assert.Equalf(t, 3.0, o.ContractAmount, "the %s contract's count should stay in contracts", tc.name)
			assert.InDeltaSlicef(t, []float64{3 * tc.value, 2 * tc.value, tc.value}, []float64{o.Amount, o.ExecutedAmount, o.RemainingAmount}, 1e-12, "the %s contract's size, fill and remainder should share a unit", tc.name)
		}
	})
}

func BenchmarkIntervalToString(b *testing.B) {
	for b.Loop() {
		result, err := IntervalToString(kline.OneWeek)
		assert.NoError(b, err)
		assert.NotNil(b, result)
	}
}

func TestGetOpenInterest(t *testing.T) {
	t.Parallel()
	ku := testInstance(t)
	_, err := ku.GetOpenInterest(t.Context(), key.PairAsset{
		Base:  currency.ETH.Item,
		Quote: currency.USDT.Item,
		Asset: asset.USDTMarginedFutures,
	})
	require.ErrorIs(t, err, asset.ErrNotSupported)

	resp, err := ku.GetOpenInterest(t.Context(), key.PairAsset{
		Base:  futuresTradablePair(t).Base.Item,
		Quote: futuresTradablePair(t).Quote.Item,
		Asset: asset.Futures,
	})
	assert.NoError(t, err)
	assert.NotEmpty(t, resp)

	cp1 := currency.NewPair(currency.ETH, currency.USDTM)

	sharedtestvalues.SetupCurrencyPairsForExchangeAsset(t, ku, asset.Futures, cp1)
	resp, err = ku.GetOpenInterest(
		t.Context(),
		key.PairAsset{
			Base:  futuresTradablePair(t).Base.Item,
			Quote: futuresTradablePair(t).Quote.Item,
			Asset: asset.Futures,
		},
		key.PairAsset{
			Base:  cp1.Base.Item,
			Quote: cp1.Quote.Item,
			Asset: asset.Futures,
		},
	)
	assert.NoError(t, err)
	assert.NotEmpty(t, resp)

	resp, err = ku.GetOpenInterest(t.Context())
	assert.NoError(t, err)
	assert.NotEmpty(t, resp)
}

func TestValidatePlaceOrderParams(t *testing.T) {
	t.Parallel()
	arg := &PlaceHFParam{}
	err := arg.ValidatePlaceOrderParams()
	require.ErrorIs(t, err, common.ErrNilPointer)
	arg.Size = 1
	err = arg.ValidatePlaceOrderParams()
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)
	arg.Symbol = spotTradablePair(t)
	err = arg.ValidatePlaceOrderParams()
	require.ErrorIs(t, err, order.ErrTypeIsInvalid)
	arg.OrderType = "limit"
	err = arg.ValidatePlaceOrderParams()
	require.ErrorIs(t, err, order.ErrSideIsInvalid)
	arg.Side = "Sell"
	err = arg.ValidatePlaceOrderParams()
	require.ErrorIs(t, err, limits.ErrPriceBelowMin)
	arg.Price = 323423423
	arg.Size = 0
	err = arg.ValidatePlaceOrderParams()
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)
	arg.Size = 1
	err = arg.ValidatePlaceOrderParams()
	assert.NoError(t, err)
}

func TestSpotHFPlaceOrder(t *testing.T) {
	t.Parallel()
	_, err := e.HFSpotPlaceOrder(t.Context(), &PlaceHFParam{})
	require.ErrorIs(t, err, common.ErrNilPointer)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.HFSpotPlaceOrder(t.Context(), &PlaceHFParam{
		TimeInForce: "GTT",
		Symbol:      spotTradablePair(t),
		OrderType:   "limit",
		Side:        order.Sell.String(),
		Price:       1234,
		Size:        1,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestSpotPlaceHFOrderTest(t *testing.T) {
	t.Parallel()
	_, err := e.SpotPlaceHFOrderTest(t.Context(), &PlaceHFParam{})
	require.ErrorIs(t, err, common.ErrNilPointer)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.SpotPlaceHFOrderTest(t.Context(), &PlaceHFParam{
		TimeInForce: "GTT",
		Symbol:      spotTradablePair(t),
		OrderType:   "limit",
		Side:        order.Sell.String(),
		Price:       1234,
		Size:        1,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestSyncPlaceHFOrder(t *testing.T) {
	t.Parallel()
	_, err := e.SyncPlaceHFOrder(t.Context(), &PlaceHFParam{})
	require.ErrorIs(t, err, common.ErrNilPointer)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.SyncPlaceHFOrder(t.Context(), &PlaceHFParam{
		TimeInForce: "GTT",
		Symbol:      currency.Pair{Base: currency.ETH, Delimiter: "-", Quote: currency.BTC},
		OrderType:   "limit",
		Side:        order.Sell.String(),
		Price:       1234,
		Size:        1,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestPlaceMultipleOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.PlaceMultipleOrders(t.Context(), []PlaceHFParam{
		{
			TimeInForce: "GTT",
			Symbol:      spotTradablePair(t),
			OrderType:   "limit",
			Side:        order.Sell.String(),
			Price:       1234,
			Size:        1,
		},
		{
			ClientOrderID: "3d07008668054da6b3cb12e432c2b13a",
			Side:          "buy",
			OrderType:     "limit",
			Price:         0.01,
			Size:          1,
			Symbol:        currency.Pair{Base: currency.ETH, Delimiter: "-", Quote: currency.USDT},
		},
		{
			ClientOrderID: "37245dbe6e134b5c97732bfb36cd4a9d",
			Side:          "buy",
			OrderType:     "limit",
			Price:         0.01,
			Size:          1,
			Symbol:        currency.Pair{Base: currency.ETH, Delimiter: "-", Quote: currency.USDT},
		},
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestSyncPlaceMultipleHFOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.SyncPlaceMultipleHFOrders(t.Context(), []PlaceHFParam{
		{
			TimeInForce: "GTT",
			Symbol:      spotTradablePair(t),
			OrderType:   "limit",
			Side:        order.Sell.String(),
			Price:       1234,
			Size:        1,
		},
		{
			ClientOrderID: "3d07008668054da6b3cb12e432c2b13a",
			Side:          "buy",
			OrderType:     "limit",
			Price:         0.01,
			Size:          1,
			Symbol:        spotTradablePair(t),
		},
		{
			ClientOrderID: "37245dbe6e134b5c97732bfb36cd4a9d",
			Side:          "buy",
			OrderType:     "limit",
			Price:         0.01,
			Size:          1,
			Symbol:        spotTradablePair(t),
		},
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestModifyHFOrder(t *testing.T) {
	t.Parallel()
	_, err := e.ModifyHFOrder(t.Context(), &ModifyHFOrderParam{})
	require.ErrorIs(t, err, common.ErrNilPointer)

	_, err = e.ModifyHFOrder(t.Context(), &ModifyHFOrderParam{OrderID: "1234"})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.ModifyHFOrder(t.Context(), &ModifyHFOrderParam{
		Symbol:        spotTradablePair(t),
		ClientOrderID: "4314oiu5345u2y554x",
		OrderID:       "4314oiu5345u2y554x",
		NewPrice:      1234,
		NewSize:       2,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelHFOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CancelHFOrder(t.Context(), "", spotTradablePair(t).String())
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)
	_, err = e.CancelHFOrder(t.Context(), "630625dbd9180300014c8d52", "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CancelHFOrder(t.Context(), "630625dbd9180300014c8d52", spotTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestSyncCancelHFOrder(t *testing.T) {
	t.Parallel()
	_, err := e.SyncCancelHFOrder(t.Context(), "", spotTradablePair(t).String())
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)
	_, err = e.SyncCancelHFOrder(t.Context(), "12312312", "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.SyncCancelHFOrder(t.Context(), "641d67ea162d47000160bfb8", spotTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestSyncCancelHFOrderByClientOrderID(t *testing.T) {
	t.Parallel()
	_, err := e.SyncCancelHFOrderByClientOrderID(t.Context(), "", spotTradablePair(t).String())
	require.ErrorIs(t, err, order.ErrClientOrderIDMustBeSet)
	_, err = e.SyncCancelHFOrderByClientOrderID(t.Context(), "cliend-order-id", "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.SyncCancelHFOrderByClientOrderID(t.Context(), "client-order-id", spotTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelHFOrderByClientOrderID(t *testing.T) {
	t.Parallel()
	_, err := e.CancelHFOrderByClientOrderID(t.Context(), "", spotTradablePair(t).String())
	require.ErrorIs(t, err, order.ErrClientOrderIDMustBeSet)
	_, err = e.CancelHFOrderByClientOrderID(t.Context(), "cliend-order-id", "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CancelHFOrderByClientOrderID(t.Context(), "client-order-id", spotTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelSpecifiedNumberHFOrdersByOrderID(t *testing.T) {
	t.Parallel()
	_, err := e.CancelSpecifiedNumberHFOrdersByOrderID(t.Context(), "", spotTradablePair(t).String(), 10.0)
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)
	_, err = e.CancelSpecifiedNumberHFOrdersByOrderID(t.Context(), "1", "", 10.0)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)
	_, err = e.CancelSpecifiedNumberHFOrdersByOrderID(t.Context(), "1", spotTradablePair(t).String(), 0)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CancelSpecifiedNumberHFOrdersByOrderID(t.Context(), "1", spotTradablePair(t).String(), 10.0)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelAllHFOrdersBySymbol(t *testing.T) {
	t.Parallel()
	_, err := e.CancelAllHFOrdersBySymbol(t.Context(), "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CancelAllHFOrdersBySymbol(t.Context(), spotTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelAllHFOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CancelAllHFOrders(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetActiveHFOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetActiveHFOrders(t.Context(), "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	_, err = e.GetActiveHFOrders(t.Context(), "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err = e.GetActiveHFOrders(t.Context(), spotTradablePair(t).String())
	assert.NoError(t, err)
}

func TestGetSymbolsWithActiveHFOrderList(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err := e.GetSymbolsWithActiveHFOrderList(t.Context())
	assert.NoError(t, err)
}

func TestGetHFCompletedOrderList(t *testing.T) {
	t.Parallel()
	_, err := e.GetHFCompletedOrderList(t.Context(), "", "sell", "limit", "", time.Time{}, time.Now(), 0)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetHFCompletedOrderList(t.Context(), spotTradablePair(t).String(), "sell", "limit", "", time.Time{}, time.Now(), 0)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetHFOrderDetailsByOrderID(t *testing.T) {
	t.Parallel()
	_, err := e.GetHFOrderDetailsByOrderID(t.Context(), "", spotTradablePair(t).String())
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)
	_, err = e.GetHFOrderDetailsByOrderID(t.Context(), "1234567", "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetHFOrderDetailsByOrderID(t.Context(), "1234567", spotTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetHFOrderDetailsByClientOrderID(t *testing.T) {
	t.Parallel()
	_, err := e.GetHFOrderDetailsByClientOrderID(t.Context(), "", spotTradablePair(t).String())
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)
	_, err = e.GetHFOrderDetailsByClientOrderID(t.Context(), "1234567", "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetHFOrderDetailsByClientOrderID(t.Context(), "6d539dc614db312", spotTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestAutoCancelHFOrderSetting(t *testing.T) {
	t.Parallel()
	_, err := e.AutoCancelHFOrderSetting(t.Context(), 0, []string{})
	require.ErrorIs(t, err, errTimeoutRequired)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.AutoCancelHFOrderSetting(t.Context(), 450, []string{})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestAutoCancelHFOrderSettingQuery(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.AutoCancelHFOrderSettingQuery(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetHFFilledList(t *testing.T) {
	t.Parallel()
	_, err := e.GetHFFilledList(t.Context(), "", "", "sell", "market", "", time.Time{}, time.Now(), 0)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetHFFilledList(t.Context(), "", spotTradablePair(t).String(), "sell", "market", "", time.Time{}, time.Now(), 0)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestPlaceOCOOrder(t *testing.T) {
	t.Parallel()
	_, err := e.PlaceOCOOrder(t.Context(), &OCOOrderParams{})
	require.ErrorIs(t, err, common.ErrNilPointer)

	arg := &OCOOrderParams{Remark: "oco-new-order"}
	_, err = e.PlaceOCOOrder(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	arg.Symbol = spotTradablePair(t)
	_, err = e.PlaceOCOOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid)

	arg.Side = "Sell"
	_, err = e.PlaceOCOOrder(t.Context(), arg)
	require.ErrorIs(t, err, limits.ErrPriceBelowMin)

	arg.Price = 1000
	_, err = e.PlaceOCOOrder(t.Context(), arg)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	arg.Size = .1
	_, err = e.PlaceOCOOrder(t.Context(), arg)
	require.ErrorIs(t, err, limits.ErrPriceBelowMin)

	arg.StopPrice = .1
	_, err = e.PlaceOCOOrder(t.Context(), arg)
	require.ErrorIs(t, err, limits.ErrPriceBelowMin)

	arg.LimitPrice = .1
	_, err = e.PlaceOCOOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrClientOrderIDMustBeSet)

	cpDetail, err := e.GetTicker(t.Context(), spotTradablePair(t).String())
	assert.NoError(t, err)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.PlaceOCOOrder(t.Context(), &OCOOrderParams{
		Symbol:        spotTradablePair(t),
		Side:          order.Buy.String(),
		Price:         cpDetail.Price - 3,
		Size:          1,
		StopPrice:     cpDetail.Price - 2,
		LimitPrice:    cpDetail.Price - 1,
		TradeType:     SpotTradeType,
		ClientOrderID: "6572fdd65723280007deb5e0",
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelOrderByOrderID(t *testing.T) {
	t.Parallel()
	_, err := e.CancelOCOOrderByOrderID(t.Context(), "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CancelOCOOrderByOrderID(t.Context(), "6572fdd65723280007deb5e0")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelOrderByClientOrderID(t *testing.T) {
	t.Parallel()
	_, err := e.CancelOCOOrderByClientOrderID(t.Context(), "")
	require.ErrorIs(t, err, order.ErrClientOrderIDMustBeSet)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CancelOCOOrderByClientOrderID(t.Context(), "6572fdd65723280007deb5e0")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelMultipleOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CancelOCOMultipleOrders(t.Context(), []string{}, spotTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetOrderInfoByOrderID(t *testing.T) {
	t.Parallel()
	_, err := e.GetOCOOrderInfoByOrderID(t.Context(), "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetOCOOrderInfoByOrderID(t.Context(), "order-id-here")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetOrderInfoByClientOrderID(t *testing.T) {
	t.Parallel()
	_, err := e.GetOCOOrderInfoByClientOrderID(t.Context(), "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err = e.GetOCOOrderInfoByClientOrderID(t.Context(), "client-order-id-here")
	assert.NoError(t, err)
}

func TestGetOrderDetailsByOrderID(t *testing.T) {
	t.Parallel()
	_, err := e.GetOCOOrderDetailsByOrderID(t.Context(), "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetOCOOrderDetailsByOrderID(t.Context(), "order-id-here")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetOCOOrderList(t *testing.T) {
	t.Parallel()
	_, err := e.GetOCOOrderList(t.Context(), 9, 0, spotTradablePair(t).String(), time.Time{}, time.Now(), []string{})
	require.ErrorIs(t, err, errPageSizeRequired)
	_, err = e.GetOCOOrderList(t.Context(), 10, 0, spotTradablePair(t).String(), time.Time{}, time.Now(), []string{})
	require.ErrorIs(t, err, errCurrentPageRequired)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetOCOOrderList(t.Context(), 10, 2, spotTradablePair(t).String(), time.Time{}, time.Now(), []string{})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestSendPlaceMarginHFOrder(t *testing.T) {
	t.Parallel()
	_, err := e.SendPlaceMarginHFOrder(t.Context(), &PlaceMarginHFOrderParam{}, "")
	require.ErrorIs(t, err, common.ErrNilPointer)

	arg := &PlaceMarginHFOrderParam{PostOnly: true}
	_, err = e.SendPlaceMarginHFOrder(t.Context(), arg, "")
	require.ErrorIs(t, err, order.ErrClientOrderIDNotSupported)

	arg.ClientOrderID = "first-order"
	_, err = e.SendPlaceMarginHFOrder(t.Context(), arg, "")
	require.ErrorIs(t, err, order.ErrSideIsInvalid)

	arg.Side = "Sell"
	_, err = e.SendPlaceMarginHFOrder(t.Context(), arg, "")
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	arg.Symbol = marginTradablePair(t)
	_, err = e.SendPlaceMarginHFOrder(t.Context(), arg, "")
	require.ErrorIs(t, err, limits.ErrPriceBelowMin)

	arg.Price = 1000
	_, err = e.SendPlaceMarginHFOrder(t.Context(), arg, "")
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)
}

func TestPlaceMarginHFOrderParamEncoding(t *testing.T) {
	t.Parallel()
	body, err := json.Marshal(&PlaceMarginHFOrderParam{
		ClientOrderID: "first-order",
		Side:          "buy",
		Symbol:        currency.NewPairWithDelimiter("BTC", "USDT", "-"),
		OrderType:     "limit",
		IsIsolated:    true,
		Price:         1234,
		Size:          1,
		TimeInForce:   "GTT",
		CancelAfter:   60,
		PostOnly:      true,
	})
	require.NoError(t, err, "Marshal must not error")
	assert.JSONEq(t, `{"clientOid":"first-order","side":"buy","symbol":"BTC-USDT","type":"limit","isIsolated":true,`+
		`"price":"1234","size":"1","timeInForce":"GTT","cancelAfter":60,"postOnly":true}`, string(body),
		"each field should be sent as the type KuCoin documents")
}

func TestPlaceMarginHFOrder(t *testing.T) {
	t.Parallel()
	_, err := e.PlaceMarginHFOrder(t.Context(), &PlaceMarginHFOrderParam{})
	require.ErrorIs(t, err, common.ErrNilPointer)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.PlaceMarginHFOrder(t.Context(), &PlaceMarginHFOrderParam{
		ClientOrderID:       "first-order",
		Side:                "sell",
		Symbol:              marginTradablePair(t),
		OrderType:           "market",
		SelfTradePrevention: "CB",
		Price:               1234,
		Size:                0.0000001,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestPlaceMarginHFOrderTest(t *testing.T) {
	t.Parallel()
	_, err := e.PlaceMarginHFOrderTest(t.Context(), &PlaceMarginHFOrderParam{})
	require.ErrorIs(t, err, common.ErrNilPointer)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.PlaceMarginHFOrderTest(t.Context(), &PlaceMarginHFOrderParam{
		ClientOrderID:       "first-order",
		Side:                "sell",
		Symbol:              marginTradablePair(t),
		OrderType:           "market",
		SelfTradePrevention: "CB",
		Price:               1234,
		Size:                0.0000001,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelMarginHFOrderByOrderID(t *testing.T) {
	t.Parallel()
	_, err := e.CancelMarginHFOrderByOrderID(t.Context(), "", marginTradablePair(t).String())
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)
	_, err = e.CancelMarginHFOrderByOrderID(t.Context(), "order-id-here", "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CancelMarginHFOrderByOrderID(t.Context(), "order-id-here", marginTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelMarginHFOrderByClientOrderID(t *testing.T) {
	t.Parallel()
	_, err := e.CancelMarginHFOrderByClientOrderID(t.Context(), "", marginTradablePair(t).String())
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)
	_, err = e.CancelMarginHFOrderByClientOrderID(t.Context(), "order-id-here", "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CancelMarginHFOrderByClientOrderID(t.Context(), "order-id-here", marginTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelAllMarginHFOrdersBySymbol(t *testing.T) {
	t.Parallel()
	_, err := e.CancelAllMarginHFOrdersBySymbol(t.Context(), "", "MARGIN_TRADE")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)
	_, err = e.CancelAllMarginHFOrdersBySymbol(t.Context(), marginTradablePair(t).String(), "")
	require.ErrorIs(t, err, errTradeTypeMissing)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CancelAllMarginHFOrdersBySymbol(t.Context(), marginTradablePair(t).String(), "MARGIN_TRADE")
	assert.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.CancelAllMarginHFOrdersBySymbol(t.Context(), marginTradablePair(t).String(), "MARGIN_ISOLATED_TRADE")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetActiveMarginHFOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetActiveMarginHFOrders(t.Context(), marginTradablePair(t).String(), "MARGIN_TRADE")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFilledHFMarginOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetFilledHFMarginOrders(t.Context(), spotTradablePair(t).String(), "", "sell", "limit", time.Time{}, time.Now(), 0, 20)
	require.ErrorIs(t, err, errTradeTypeMissing)
	_, err = e.GetFilledHFMarginOrders(t.Context(), "", "MARGIN_TRADE", "sell", "limit", time.Time{}, time.Now(), 0, 20)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err = e.GetFilledHFMarginOrders(t.Context(), marginTradablePair(t).String(), "MARGIN_TRADE", "sell", "limit", time.Time{}, time.Now(), 0, 20)
	assert.NoError(t, err)
}

func TestGetMarginHFOrderDetailByOrderID(t *testing.T) {
	t.Parallel()
	_, err := e.GetMarginHFOrderDetailByOrderID(t.Context(), "", marginTradablePair(t).String())
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err = e.GetMarginHFOrderDetailByOrderID(t.Context(), "243432432423the-order-id", marginTradablePair(t).String())
	assert.Truef(t, errors.Is(err, order.ErrOrderNotFound) || err == nil, "GetMarginHFOrderDetailByOrderID should not error: %s", err)
}

func TestGetMarginHFOrderDetailByClientOrderID(t *testing.T) {
	t.Parallel()
	_, err := e.GetMarginHFOrderDetailByClientOrderID(t.Context(), "", marginTradablePair(t).String())
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetMarginHFOrderDetailByClientOrderID(t.Context(), "the-client-order-id", marginTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetMarginHFTradeFills(t *testing.T) {
	t.Parallel()
	_, err := e.GetMarginHFTradeFills(t.Context(), "", marginTradablePair(t).String(), "", "sell", "", time.Time{}, time.Now(), 0, 30)
	require.ErrorIs(t, err, errTradeTypeMissing)

	_, err = e.GetMarginHFTradeFills(t.Context(), "", "", "MARGIN_TRADE", "sell", "", time.Time{}, time.Now(), 0, 30)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err = e.GetMarginHFTradeFills(t.Context(), "12312312", marginTradablePair(t).String(), "MARGIN_TRADE", "sell", "market", time.Time{}, time.Now(), 0, 30)
	assert.NoError(t, err)
}

func TestGetLendingCurrencyInformation(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetLendingCurrencyInformation(t.Context(), currency.ETH)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetInterestRate(t *testing.T) {
	t.Parallel()
	_, err := e.GetInterestRate(t.Context(), currency.EMPTYCODE)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetInterestRate(t.Context(), currency.ETH)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestMarginLendingSubscription(t *testing.T) {
	t.Parallel()
	_, err := e.MarginLendingSubscription(t.Context(), currency.EMPTYCODE, 1, 0.22)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)
	_, err = e.MarginLendingSubscription(t.Context(), currency.ETH, 0, 0.22)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)
	_, err = e.MarginLendingSubscription(t.Context(), currency.ETH, 1, 0)
	require.ErrorIs(t, err, errMissingInterestRate)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.MarginLendingSubscription(t.Context(), currency.ETH, 1, 0.22)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestRedemption(t *testing.T) {
	t.Parallel()
	_, err := e.Redemption(t.Context(), currency.EMPTYCODE, 1, "1245")
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)
	_, err = e.Redemption(t.Context(), currency.ETH, 0, "1245")
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)
	_, err = e.Redemption(t.Context(), currency.ETH, 1, "")
	require.ErrorIs(t, err, errMissingPurchaseOrderNumber)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.Redemption(t.Context(), currency.ETH, 1, "1245")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestModifySubscriptionOrder(t *testing.T) {
	t.Parallel()
	_, err := e.ModifySubscriptionOrder(t.Context(), currency.EMPTYCODE, "12345", 1.23)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)
	_, err = e.ModifySubscriptionOrder(t.Context(), currency.ETH, "12345", 0)
	require.ErrorIs(t, err, errMissingInterestRate)
	_, err = e.ModifySubscriptionOrder(t.Context(), currency.ETH, "", 1.23)
	require.ErrorIs(t, err, errMissingPurchaseOrderNumber)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.ModifySubscriptionOrder(t.Context(), currency.ETH, "12345", 1.23)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetRedemptionOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetRedemptionOrders(t.Context(), currency.EMPTYCODE, "DONE", "2234", 0, 20)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)
	_, err = e.GetRedemptionOrders(t.Context(), currency.ETH, "", "", 0, 20)
	require.ErrorIs(t, err, errStatusMissing)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetRedemptionOrders(t.Context(), currency.BTC, "2234", "PENDING", 0, 20)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetSubscriptionOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetSubscriptionOrders(t.Context(), currency.EMPTYCODE, "2234", "DONE", 0, 20)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)
	_, err = e.GetSubscriptionOrders(t.Context(), currency.ETH, "", "", 0, 20)
	require.ErrorIs(t, err, errStatusMissing)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetSubscriptionOrders(t.Context(), currency.BTC, "2234", "DONE", 0, 20)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetCurrencyTradeURL(t *testing.T) {
	t.Parallel()
	testexch.UpdatePairsOnce(t, e)
	for _, a := range e.GetAssetTypes(false) {
		pairs, err := e.CurrencyPairs.GetPairs(a, false)
		assert.NoErrorf(t, err, "cannot get pairs for %s", a)
		assert.NotEmptyf(t, pairs, "no pairs for %s", a)

		resp, err := e.GetCurrencyTradeURL(t.Context(), a, pairs[0])
		assert.NoError(t, err)
		assert.NotEmpty(t, resp)
	}
}

// testInstance returns a local Kucoin for isolated testing
func testInstance(tb testing.TB) *Exchange {
	tb.Helper()
	e := new(Exchange)
	require.NoError(tb, testexch.Setup(e), "Test instance Setup must not error")
	return e
}

func TestGetTradingPairActualFees(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetTradingPairActualFees(t.Context(), []string{spotTradablePair(t).String()})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesTradingPairsActualFees(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesTradingPairsActualFees(t.Context(), "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetFuturesTradingPairsActualFees(t.Context(), futuresTradablePair(t).String())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetPositionHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetPositionHistory(t.Context(), futuresTradablePair(t).String(), time.Now(), time.Now().Add(-time.Hour*5), 0, 10)
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetPositionHistory(t.Context(), futuresTradablePair(t).String(), time.Time{}, time.Time{}, 0, 10)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetMaximumOpenPositionSize(t *testing.T) {
	t.Parallel()
	_, err := e.GetMaximumOpenPositionSize(t.Context(), "", 1, 1)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)
	_, err = e.GetMaximumOpenPositionSize(t.Context(), futuresTradablePair(t).String(), 0., 1)
	require.ErrorIs(t, err, limits.ErrPriceBelowMin)
	_, err = e.GetMaximumOpenPositionSize(t.Context(), futuresTradablePair(t).String(), 1, 0)
	require.ErrorIs(t, err, errInvalidLeverage)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetMaximumOpenPositionSize(t.Context(), futuresTradablePair(t).String(), 1, 1)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetLatestTickersForAllContracts(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetLatestTickersForAllContracts(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestSubscribeToEarnFixedIncomeProduct(t *testing.T) {
	t.Parallel()
	_, err := e.SubscribeToEarnFixedIncomeProduct(t.Context(), "", "MAIN", 12.2)
	require.ErrorIs(t, err, errProductIDMissing)
	_, err = e.SubscribeToEarnFixedIncomeProduct(t.Context(), "1232412", "MAIN", 0)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)
	_, err = e.SubscribeToEarnFixedIncomeProduct(t.Context(), "1232412", "", 12.2)
	require.ErrorIs(t, err, errAccountTypeMissing)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.SubscribeToEarnFixedIncomeProduct(t.Context(), "1232412", "MAIN", 12.2)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestRedeemByEarnHoldingID(t *testing.T) {
	t.Parallel()
	_, err := e.RedeemByEarnHoldingID(t.Context(), "", SpotTradeType, "1", 1)
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)
	_, err = e.RedeemByEarnHoldingID(t.Context(), "123231", "Main", "1", 0)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.RedeemByEarnHoldingID(t.Context(), "123231", SpotTradeType, "1", 1)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetEarnRedeemPreviewByHoldingID(t *testing.T) {
	t.Parallel()
	_, err := e.GetEarnRedeemPreviewByHoldingID(t.Context(), "", "MAIN")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetEarnRedeemPreviewByHoldingID(t.Context(), "12345", "MAIN")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetEarnSavingsProducts(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetEarnSavingsProducts(t.Context(), currency.EMPTYCODE)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetEarnFixedIncomeCurrentHoldings(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetEarnFixedIncomeCurrentHoldings(t.Context(), "12312", "", currency.EMPTYCODE, 0, 10)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetLimitedTimePromotionProducts(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetLimitedTimePromotionProducts(t.Context(), currency.BTC)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetEarnKCSStakingProducts(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetEarnKCSStakingProducts(t.Context(), currency.EMPTYCODE)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetEarnStakingProducts(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetEarnStakingProducts(t.Context(), currency.EMPTYCODE)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetEarnETHStakingProducts(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetEarnETHStakingProducts(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetInformationOnOffExchangeFundingAndLoans(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetInformationOnOffExchangeFundingAndLoans(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetInformationOnAccountInvolvedInOffExchangeLoans(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetInformationOnAccountInvolvedInOffExchangeLoans(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetAffiliateUserRebateInformation(t *testing.T) {
	t.Parallel()
	_, err := e.GetAffiliateUserRebateInformation(t.Context(), time.Time{}, "1234", 0)
	require.ErrorIs(t, err, errQueryDateIsRequired)
	_, err = e.GetAffiliateUserRebateInformation(t.Context(), time.Now(), "", 0)
	require.ErrorIs(t, err, errOffsetIsRequired)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetAffiliateUserRebateInformation(t.Context(), time.Now(), "1234", 0)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetMarginPairsConfigurations(t *testing.T) {
	t.Parallel()
	_, err := e.GetMarginPairsConfigurations(t.Context(), "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err = e.GetMarginPairsConfigurations(t.Context(), marginTradablePair(t).String())
	assert.NoError(t, err)
}

func TestModifyLeverageMultiplier(t *testing.T) {
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	err := e.ModifyLeverageMultiplier(t.Context(), spotTradablePair(t).String(), 1, true)
	assert.NoError(t, err)
}

func TestGetActiveHFOrderSymbols(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetActiveHFOrderSymbols(t.Context(), "MARGIN_TRADE")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestOrderSideString(t *testing.T) {
	t.Parallel()
	sideErrInput := []struct {
		Side   order.Side
		Result string
		Err    error
	}{
		{Side: order.Sell, Result: "sell"},
		{Side: order.Buy, Result: "buy"},
		{Side: order.AnySide, Result: ""},
		{Side: order.Bid, Result: "buy"},
		{Side: order.Ask, Result: "sell"},
		{Side: order.CouldNotShort, Result: "", Err: order.ErrSideIsInvalid},
	}
	var err error
	var sideString string
	for a := range sideErrInput {
		sideString, err = e.OrderSideString(sideErrInput[a].Side)
		require.ErrorIs(t, err, sideErrInput[a].Err)
		assert.Equal(t, sideString, sideErrInput[a].Result)
	}
}

func TestOrderTypeToString(t *testing.T) {
	t.Parallel()
	oTypeErrInputs := []struct {
		OrderType order.Type
		Result    string
		Err       error
	}{
		{OrderType: order.Limit, Result: "limit"},
		{OrderType: order.Market, Result: "market"},
		{OrderType: order.AnyType, Result: ""},
		{OrderType: order.OCO, Result: "", Err: order.ErrUnsupportedOrderType},
	}
	var err error
	var oTypeString string
	for a := range oTypeErrInputs {
		oTypeString, err = OrderTypeToString(oTypeErrInputs[a].OrderType)
		require.ErrorIs(t, err, oTypeErrInputs[a].Err)
		assert.Equal(t, oTypeString, oTypeErrInputs[a].Result)
	}
}

func TestMarginModeToString(t *testing.T) {
	t.Parallel()
	marginModeResults := []struct {
		MarginMode margin.Type
		Result     string
	}{
		{MarginMode: margin.Isolated, Result: "isolated"},
		{MarginMode: margin.Multi, Result: "cross"},
		{MarginMode: margin.Unknown, Result: ""},
	}
	for a := range marginModeResults {
		result := MarginModeToString(marginModeResults[a].MarginMode)
		assert.Equal(t, result, marginModeResults[a].Result)
	}
}

func TestAccountToTradeTypeString(t *testing.T) {
	t.Parallel()
	accountToTradeTypeResults := []struct {
		AccountType asset.Item
		MarginMode  string
		Result      string
	}{
		{AccountType: asset.Margin, MarginMode: "cross", Result: "MARGIN_TRADE"},
		{AccountType: asset.Margin, MarginMode: "isolated", Result: "MARGIN_ISOLATED_TRADE"},
		{AccountType: asset.Spot, MarginMode: "cross", Result: SpotTradeType},
		{AccountType: asset.Spot, MarginMode: "isolated", Result: SpotTradeType},
		{AccountType: asset.Futures, MarginMode: "isolated", Result: ""},
		{AccountType: asset.Futures, MarginMode: "isolated", Result: ""},
	}
	for a := range accountToTradeTypeResults {
		result := e.AccountToTradeTypeString(accountToTradeTypeResults[a].AccountType, accountToTradeTypeResults[a].MarginMode)
		assert.Equal(t, result, accountToTradeTypeResults[a].Result)
	}
}

func TestStringToOrderStatus(t *testing.T) {
	t.Parallel()
	orderStatusResults := []struct {
		Input  string
		Result order.Status
		HasErr bool
	}{
		{Input: "match", Result: order.PartiallyFilled},
		{Input: "open", Result: order.Open},
		{Input: "done", Result: order.Closed},
		{Input: "accepted", Result: order.New},
		{Input: "PLaced", Result: order.New},
		{Input: "something", Result: order.UnknownStatus, HasErr: true},
	}
	for a := range orderStatusResults {
		result, err := e.StringToOrderStatus(orderStatusResults[a].Input)
		if !orderStatusResults[a].HasErr {
			assert.NoError(t, err)
		}
		assert.Equal(t, result, orderStatusResults[a].Result)
	}
}

func TestIntervalToString(t *testing.T) {
	t.Parallel()
	intervalStringResults := []struct {
		Interval kline.Interval
		Result   string
		Err      error
	}{
		{Interval: kline.OneMin, Result: "1min"},
		{Interval: kline.ThreeMin, Result: "3min"},
		{Interval: kline.FiveMin, Result: "5min"},
		{Interval: kline.TenMin, Result: "", Err: kline.ErrUnsupportedInterval},
	}
	for a := range intervalStringResults {
		intervalString, err := IntervalToString(intervalStringResults[a].Interval)
		require.ErrorIs(t, err, intervalStringResults[a].Err)
		assert.Equal(t, intervalString, intervalStringResults[a].Result)
	}
}

func TestGetHistoricalFundingRates(t *testing.T) {
	t.Parallel()
	r := &fundingrate.HistoricalRatesRequest{
		Asset:     asset.Spot,
		Pair:      futuresTradablePair(t),
		StartDate: time.Now().Add(-time.Hour * 24 * 2),
		EndDate:   time.Now(),
	}
	_, err := e.GetHistoricalFundingRates(t.Context(), r)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	r.Pair = currency.EMPTYPAIR
	_, err = e.GetHistoricalFundingRates(t.Context(), r)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	r.Asset = asset.Futures
	r.Pair = futuresTradablePair(t)
	result, err := e.GetHistoricalFundingRates(t.Context(), r)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestIntervalFromString(t *testing.T) {
	t.Parallel()
	tests := []struct {
		interval string
		expected kline.Interval
		hasErr   bool
	}{
		{interval: "1min", expected: kline.OneMin},
		{interval: "15min", expected: kline.FifteenMin},
		{interval: "1hour", expected: kline.OneHour},
		{interval: "1day", expected: kline.OneDay},
		{interval: "1week", expected: kline.OneWeek},
		{interval: "bad", hasErr: true},
	}
	for _, tt := range tests {
		got, err := IntervalFromString(tt.interval)
		if tt.hasErr {
			require.ErrorIs(t, err, kline.ErrInvalidInterval)
			continue
		}
		require.NoError(t, err)
		assert.Equal(t, tt.expected, got)
	}
}

func TestWithdrawInternationalBank(t *testing.T) {
	t.Parallel()
	withdrawFiatRequest := withdraw.Request{}
	_, err := e.WithdrawFiatFundsToInternationalBank(t.Context(),
		&withdrawFiatRequest)
	assert.ErrorIs(t, common.ErrFunctionNotSupported, err)
}

func TestWithdrawFiatFunds(t *testing.T) {
	t.Parallel()
	_, err := e.WithdrawFiatFunds(t.Context(), &withdraw.Request{})
	assert.ErrorIs(t, common.ErrFunctionNotSupported, err)
}

func TestModifyOrder(t *testing.T) {
	_, err := e.ModifyOrder(t.Context(), &order.Modify{})
	assert.ErrorIs(t, common.ErrFunctionNotSupported, err)
}

func TestGetHistoricTrades(t *testing.T) {
	_, err := e.GetHistoricTrades(t.Context(), currency.EMPTYPAIR, asset.Spot, time.Time{}, time.Time{})
	assert.ErrorIs(t, common.ErrFunctionNotSupported, err)
}

func TestCancelBatchOrders(t *testing.T) {
	_, err := e.CancelBatchOrders(t.Context(), nil)
	assert.ErrorIs(t, common.ErrFunctionNotSupported, err)
}

func TestStringToTimeInForce(t *testing.T) {
	t.Parallel()
	tifMap := []struct {
		String      string
		PostOnly    bool
		TimeInForce order.TimeInForce
	}{
		{"GTC", false, order.GoodTillCancel},
		{"GTC", true, order.GoodTillCancel | order.PostOnly},
		{"GTT", false, order.GoodTillTime},
		{"GTT", true, order.GoodTillTime | order.PostOnly},
		{"IOC", false, order.ImmediateOrCancel},
		{"ioC", false, order.ImmediateOrCancel},
		{"Fok", false, order.FillOrKill},
	}
	for a := range tifMap {
		result := StringToTimeInForce(tifMap[a].String, tifMap[a].PostOnly)
		assert.Equal(t, tifMap[a].TimeInForce, result)
	}
}

// TestContractVolumes pins which currency each of KuCoin's two futures volume figures carries. An
// inverse contract is worth one unit of its quote currency, so volumeOf24h counts that currency
// there while turnoverOf24h carries the base, the reverse of a linear contract
func TestContractVolumes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		contract            Contract
		wantBase, wantQuote float64
	}{
		{
			// XBTUSDM: 2,564,398 USD against 32.7393 XBT at 79,118
			name:      "inverse reports the quote currency in volumeOf24h",
			contract:  Contract{IsInverse: true, VolumeOf24Hour: 2564398, TurnoverOf24Hour: 32.7393},
			wantBase:  32.7393,
			wantQuote: 2564398,
		},
		{
			// XBTUSDTM: 4,837.85 XBT against 379,665,862.5284 USDT
			name:      "linear reports the base currency in volumeOf24h",
			contract:  Contract{VolumeOf24Hour: 4837.85, TurnoverOf24Hour: 379665862.5284},
			wantBase:  4837.85,
			wantQuote: 379665862.5284,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			baseVolume, quoteVolume := contractVolumes(&tc.contract)
			assert.Equal(t, tc.wantBase, baseVolume, "contractVolumes should return the base currency volume")
			assert.Equal(t, tc.wantQuote, quoteVolume, "contractVolumes should return the quote currency volume")
		})
	}
}

// TestUpdateTickersFuturesVolumes covers the wiring into the store, which contractVolumes' own
// test does not reach
func TestUpdateTickersFuturesVolumes(t *testing.T) {
	t.Parallel()

	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Trimmed from GET /api/v1/contracts/active
		_, err := fmt.Fprint(w, `{"code":"200000","data":[
			{"symbol":"XBTUSDM","baseCurrency":"XBT","isInverse":true,"lastTradePrice":79118,"volumeOf24h":2564398,"turnoverOf24h":32.7393},
			{"symbol":"SOLUSDTM","baseCurrency":"SOL","isInverse":false,"lastTradePrice":78.5,"volumeOf24h":4837.85,"turnoverOf24h":379665862.5284}
		]}`)
		assert.NoError(t, err, "writing the contract response should not error")
	}))

	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.Name = t.Name()
	require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
	require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestFutures.String(), server.URL), "SetRunningURL must not error")

	inverse := currency.NewPairWithDelimiter("XBT", "USDM", "_")
	linear := currency.NewPairWithDelimiter("SOL", "USDTM", "_")
	pairs := currency.Pairs{inverse, linear}
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, pairs, false), "StorePairs must not error for available pairs")
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, pairs, true), "StorePairs must not error for enabled pairs")

	require.NoError(t, ex.UpdateTickers(t.Context(), asset.Futures), "UpdateTickers must not error")

	got, err := ticker.GetTicker(ex.Name, inverse, asset.Futures)
	require.NoError(t, err, "GetTicker must not error for the inverse contract")
	assert.Equal(t, 32.7393, got.BaseVolume, "the inverse contract's turnoverOf24h should reach the store as base volume")
	assert.Equal(t, 2564398.0, got.QuoteVolume, "the inverse contract's volumeOf24h should reach the store as quote volume")

	got, err = ticker.GetTicker(ex.Name, linear, asset.Futures)
	require.NoError(t, err, "GetTicker must not error for the linear contract")
	assert.Equal(t, 4837.85, got.BaseVolume, "the linear contract's volumeOf24h should reach the store as base volume")
	assert.Equal(t, 379665862.5284, got.QuoteVolume, "the linear contract's turnoverOf24h should reach the store as quote volume")
}

func TestUpdateTickersSpotMocked(t *testing.T) {
	t.Parallel()

	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Trimmed from GET /api/v1/market/allTickers, where lastSize is the size of the latest fill
		_, err := fmt.Fprint(w, `{"code":"200000","data":{"time":1789707017483,"ticker":[{"symbol":"BTC-USDT","symbolName":"BTC-USDT","buy":"77347.2","bestBidSize":"0.11234016","sell":"77347.3","bestAskSize":"0.61137198","changeRate":"0.0114","changePrice":"873.7","high":"77584","low":"76034","vol":"4773.4480010794209596","volValue":"365845394.62508216365134468","last":"77347.3","lastSize":"0.0000521","averagePrice":"76207.94947664","takerFeeRate":"0.001","makerFeeRate":"0.001","takerCoefficient":"1","makerCoefficient":"1"}]}}`)
		assert.NoError(t, err, "writing the tickers response should not error")
	}))

	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.Name = t.Name()
	require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
	require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), server.URL), "SetRunningURL must not error")

	pair := currency.NewPairWithDelimiter("BTC", "USDT", "-")
	for _, a := range []asset.Item{asset.Spot, asset.Margin} {
		require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, currency.Pairs{pair}, false), "StorePairs must not error for %s available pairs", a)
		require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, currency.Pairs{pair}, true), "StorePairs must not error for %s enabled pairs", a)
		require.NoErrorf(t, ex.UpdateTickers(t.Context(), a), "UpdateTickers must not error for %s", a)

		got, err := ticker.GetTicker(ex.Name, pair, a)
		require.NoErrorf(t, err, "GetTicker must not error for %s", a)
		exp := &ticker.Price{
			Last:         77347.3,
			LastSize:     0.0000521,
			High:         77584,
			Low:          76034,
			Bid:          77347.2,
			BidSize:      0.11234016,
			Ask:          77347.3,
			AskSize:      0.61137198,
			BaseVolume:   4773.4480010794209596,
			QuoteVolume:  365845394.62508216365134468,
			Pair:         pair,
			ExchangeName: t.Name(),
			AssetType:    a,
			LastUpdated:  time.UnixMilli(1789707017483),
		}
		assert.Equalf(t, exp, got, "UpdateTickers should store the %s ticker's prices, volumes and sizes", a)
	}
}
