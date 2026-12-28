package coinbase

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/config"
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
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	"github.com/thrasher-corp/gocryptotrader/portfolio/banking"
	"github.com/thrasher-corp/gocryptotrader/portfolio/withdraw"
	"github.com/thrasher-corp/gocryptotrader/types"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

var (
	// testDatedFuture is the dated US derivative the mock tests trade, whose recorded position the mock holds
	testDatedFuture = currency.NewPairWithDelimiter("BIT", "30OCT26-CDE", currency.DashDelimiter)
	// testWrapperWindowStart starts the window the mock history tests ask for, which their fixtures were recorded with
	testWrapperWindowStart = time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)
	// testWrapperRecentStart starts the window the mock gateway trade history test asks for, within the 24 hours the
	// gateway's trades by time reach back when the fixture was recorded
	testWrapperRecentStart = time.Date(2026, 10, 19, 0, 0, 0, 0, time.UTC)
)

// wrapperTestPairs returns each asset's available and enabled pairs in the wrapper tests: BTC-USD and ETH-USD on spot,
// a perpetual style and a dated US derivative, and a perpetual of each gateway asset. Live, the dated future is the
// front month's, which expires
func wrapperTestPairs(tb testing.TB) map[asset.Item]currency.Pairs {
	tb.Helper()
	dated := testDatedFuture
	if !mockTests {
		var err error
		dated, err = liveDatedFuture()
		require.NoError(tb, err, "liveDatedFuture must not error")
	}
	return map[asset.Item]currency.Pairs{
		asset.Spot:                {currency.NewBTCUSD(), testETHUSD},
		asset.Futures:             {testFuturesPair, dated},
		asset.USDCMarginedFutures: {testUSDCPerpetual},
		asset.CoinMarginedFutures: {testCoinPerpetual},
	}
}

// liveDatedFuture returns the first dated US derivative open to trading live
var liveDatedFuture = sync.OnceValues(func() (currency.Pair, error) {
	ex := new(Exchange)
	if err := setupTestExchange(ex); err != nil {
		return currency.EMPTYPAIR, err
	}
	products, err := ex.listProducts(context.Background(), asset.Futures)
	if err != nil {
		return currency.EMPTYPAIR, err
	}
	for i := range products {
		if tradableProduct(&products[i]) && !isPerpetualProduct(&products[i]) {
			return currency.NewPairDelimiter(products[i].ProductID, currency.DashDelimiter)
		}
	}
	return currency.EMPTYPAIR, errProductNotFound
})

// datedFuture returns the dated US derivative the wrapper tests trade
func datedFuture(tb testing.TB) currency.Pair {
	tb.Helper()
	return wrapperTestPairs(tb)[asset.Futures][1]
}

// newWrapperTestExchange returns an exchange named after the test with the wrapper test pairs available and enabled
func newWrapperTestExchange(t *testing.T) *Exchange {
	t.Helper()
	ex := newTestExchange(t)
	for a, pairs := range wrapperTestPairs(t) {
		require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, pairs, false), "StorePairs must not error for available %s pairs", a)
		require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, pairs, true), "StorePairs must not error for enabled %s pairs", a)
		require.NoErrorf(t, ex.CurrencyPairs.SetAssetEnabled(a, true), "SetAssetEnabled must not error for %s", a)
	}
	return ex
}

// wrapperWindow returns the window a wrapper history test asks for: the mock's recorded one, or the last stretch live
func wrapperWindow(d time.Duration) (start, end time.Time) {
	if mockTests {
		return testWrapperWindowStart, testWrapperWindowStart.Add(d)
	}
	end = time.Now().UTC().Truncate(time.Hour)
	return end.Add(-d), end
}

func TestFetchTradablePairs(t *testing.T) { //nolint:tparallel // the cases share ex in order
	t.Parallel()
	ex := newTestExchange(t)
	_, err := ex.FetchTradablePairs(t.Context(), asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported, "FetchTradablePairs must refuse an asset Coinbase does not trade")
	// The cases share ex, and the checks after them read the product data they load, so they run in order
	for a, want := range map[asset.Item]currency.Pair{
		asset.Spot:                currency.NewBTCUSD(),
		asset.Futures:             testFuturesPair,
		asset.USDCMarginedFutures: testUSDCPerpetual,
		asset.CoinMarginedFutures: testCoinPerpetual,
	} {
		t.Run(a.String(), func(t *testing.T) {
			pairs, err := ex.FetchTradablePairs(t.Context(), a)
			require.NoErrorf(t, err, "FetchTradablePairs must not error for %s", a)
			assert.Truef(t, pairs.Contains(want, true), "FetchTradablePairs should return %s for %s", want, a)
			if !mockTests || ex.HTTPRecording {
				return
			}
			exp := map[asset.Item]currency.Pairs{
				asset.Spot:                {currency.NewBTCUSD(), currency.NewPair(currency.BTC, currency.USDC), testETHUSD, testETHUSDC},
				asset.Futures:             {testFuturesPair, testDatedFuture},
				asset.USDCMarginedFutures: {testUSDCPerpetual, testETHUSDCPerpetual},
				asset.CoinMarginedFutures: {testCoinPerpetual},
			}[a]
			assert.Truef(t, exp.Equal(pairs), "FetchTradablePairs should return the tradable %s pairs, got %s", a, pairs)
		})
	}
	assert.True(t, ex.pairAliases.GetAlias(currency.NewBTCUSD()).Contains(currency.NewPair(currency.BTC, currency.USDC), true), "FetchTradablePairs should load BTC-USDC as an alias of BTC-USD")
	perpetual, err := ex.IsPerpetualFutureCurrency(asset.Futures, testFuturesPair)
	require.NoError(t, err, "IsPerpetualFutureCurrency must not error once product data has loaded")
	assert.True(t, perpetual, "FetchTradablePairs should load which US derivatives are perpetual style")
}

func TestUpdateTradablePairs(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	require.NoError(t, ex.UpdateTradablePairs(t.Context()), "UpdateTradablePairs must not error")
	// The cases share ex, so they run in order
	for a, pairs := range wrapperTestPairs(t) {
		t.Run(a.String(), func(t *testing.T) {
			available, err := ex.GetAvailablePairs(a)
			require.NoErrorf(t, err, "GetAvailablePairs must not error for %s", a)
			assert.Truef(t, available.Contains(pairs[0], true), "UpdateTradablePairs should store %s as available for %s", pairs[0], a)
		})
	}

	t.Run("reports a gateway outage only for enabled assets", func(t *testing.T) {
		t.Parallel()
		for name, gateway := range map[string]http.HandlerFunc{
			"down for maintenance": func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, `{"jsonrpc":"2.0","error":{"code":11051,"message":"system_maintenance"}}`, http.StatusServiceUnavailable)
			},
			"listing no instruments": func(w http.ResponseWriter, _ *http.Request) {
				writeJSONRPC(t, w, `{"jsonrpc":"2.0","result":[]}`)
			},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				testUpdateTradablePairsGatewayOutage(t, name, gateway)
			})
		}
	})
}

func TestSetup(t *testing.T) {
	t.Parallel()
	// newConfig returns another exchange's own copy of the test configuration, for a case to change
	newConfig := func(t *testing.T) *config.Exchange {
		t.Helper()
		ex := new(Exchange)
		require.NoError(t, setupTestExchange(ex), "setupTestExchange must not error")
		return ex.Config
	}
	newExchange := func(t *testing.T) (*Exchange, *config.Exchange) {
		t.Helper()
		ex := new(Exchange)
		ex.SetDefaults()
		// Assigned before Setup so SetupDefaults does not register the exchange in the global accounts store
		ex.Accounts = accounts.MustNewAccounts(ex)
		t.Cleanup(func() {
			assert.NoError(t, ex.Shutdown(), "Shutdown should not error")
		})
		return ex, newConfig(t)
	}
	requireConnections := func(t *testing.T, ex *Exchange) {
		t.Helper()
		for _, filter := range []string{websocketMarketDataConnection, websocketUserConnection, derivativesStreamsConnection, derivativesPrivateConnection} {
			_, err := ex.Websocket.CreateTestConnection(filter)
			require.NoErrorf(t, err, "Setup must set the websocket's %s connection up", filter)
		}
	}
	t.Run("sets the exchange and its websocket up", func(t *testing.T) {
		t.Parallel()
		ex, exchCfg := newExchange(t)
		ex.SetEnabled(false)
		require.NoError(t, ex.Setup(exchCfg), "Setup must not error")
		assert.True(t, ex.IsEnabled(), "Setup should enable the exchange")
		assert.True(t, ex.Websocket.IsInitialised(), "Setup should set the websocket up")
		assert.True(t, ex.Websocket.IsEnabled(), "Setup should enable the websocket")
		requireConnections(t, ex)
		assert.ErrorContains(t, ex.Setup(newConfig(t)), "websocket already initialised", "Setup should return the error of a websocket it cannot set up")
	})
	t.Run("sets a disabled websocket up without enabling it", func(t *testing.T) {
		t.Parallel()
		ex, exchCfg := newExchange(t)
		exchCfg.Features.Enabled.Websocket = false
		require.NoError(t, ex.Setup(exchCfg), "Setup must not error")
		assert.True(t, ex.IsEnabled(), "Setup should enable the exchange")
		assert.True(t, ex.Websocket.IsInitialised(), "Setup should set a disabled websocket up, so it can be enabled later")
		assert.False(t, ex.Websocket.IsEnabled(), "Setup should leave the websocket disabled")
		requireConnections(t, ex)
	})
	t.Run("sets the websocket up without automatic pair updates", func(t *testing.T) {
		t.Parallel()
		ex, exchCfg := newExchange(t)
		exchCfg.Features.Enabled.AutoPairUpdates = false
		require.NoError(t, ex.Setup(exchCfg), "Setup must not error")
		assert.True(t, ex.Websocket.IsInitialised(), "Setup should set the websocket up without automatic pair updates")
		assert.True(t, ex.Websocket.IsEnabled(), "Setup should enable the websocket without automatic pair updates")
		requireConnections(t, ex)
	})
	t.Run("disables an exchange its configuration disables", func(t *testing.T) {
		t.Parallel()
		ex, exchCfg := newExchange(t)
		exchCfg.Enabled, exchCfg.ConnectionMonitorDelay = false, 0
		require.NoError(t, ex.Setup(exchCfg), "Setup must not error for a disabled exchange")
		assert.Equal(t, config.DefaultConnectionMonitorDelay, exchCfg.ConnectionMonitorDelay, "Setup should give a disabled exchange's configuration the defaults it lacks")
		assert.False(t, ex.IsEnabled(), "Setup should disable the exchange")
		assert.False(t, ex.Websocket.IsInitialised(), "Setup should not set a disabled exchange's websocket up")
	})
	t.Run("rejects an invalid proxy address", func(t *testing.T) {
		t.Parallel()
		ex, exchCfg := newExchange(t)
		exchCfg.ProxyAddress = string(rune(0x7f))
		assert.ErrorIs(t, ex.Setup(exchCfg), exchange.ErrSettingProxyAddress, "Setup should reject an invalid proxy address")
	})
	t.Run("rejects a missing configuration", func(t *testing.T) {
		t.Parallel()
		assert.ErrorContains(t, new(Exchange).Setup(nil), "exchange config is nil", "Setup should reject a missing configuration")
	})
}

func TestSetDefaults(t *testing.T) {
	t.Parallel()

	t.Run("leaves the gateway assets disabled", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		// The cases share ex, so they run in order
		for a, enabled := range map[asset.Item]bool{asset.Spot: true, asset.Futures: true, asset.USDCMarginedFutures: false, asset.CoinMarginedFutures: false} {
			t.Run(a.String(), func(t *testing.T) {
				assert.Equalf(t, enabled, ex.CurrencyPairs.IsAssetEnabled(a) == nil, "SetDefaults should leave %s enabled %t", a, enabled)
			})
		}
	})

	// Instances with limiters of their own would together exceed the limits Coinbase sets per API key and IP
	t.Run("rate limits shared across instances", func(t *testing.T) {
		t.Parallel()
		first, second := new(Exchange), new(Exchange)
		first.SetDefaults()
		second.SetDefaults()
		firstLimits := first.Requester.GetRateLimiterDefinitions()
		secondLimits := second.Requester.GetRateLimiterDefinitions()
		require.Len(t, firstLimits, len(rateLimits), "SetDefaults must install every endpoint limit")
		require.Len(t, secondLimits, len(rateLimits), "SetDefaults must install every endpoint limit")
		websocketLimits := first.websocketManagerSetup(nil).RateLimitDefinitions
		for epl, limiter := range rateLimits {
			assert.Truef(t, limiter.SharesBudgetWith(firstLimits[epl]), "Endpoint limit %v should draw on the budget every instance shares", epl)
			assert.Truef(t, firstLimits[epl].SharesBudgetWith(secondLimits[epl]), "Endpoint limit %v should draw on the same budget in both instances", epl)
			assert.Truef(t, firstLimits[epl].SharesBudgetWith(websocketLimits[epl]), "Endpoint limit %v should draw on the same budget over HTTP and the websocket", epl)
		}
	})
}

// testUpdateTradablePairsGatewayOutage updates the tradable pairs while the gateway answers with an outage
func testUpdateTradablePairsGatewayOutage(t *testing.T, name string, gateway http.HandlerFunc) {
	t.Helper()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/brokerage/market/products" {
			gateway(w, r)
			return
		}
		body := `{"products":[{"product_id":"BTC-USD","product_type":"SPOT","status":"online"}],"num_products":1,"pagination":{"has_next":false}}`
		if r.URL.Query().Get("product_type") == ProductTypeFuture {
			body = `{"products":[{"product_id":"BIT-30OCT26-CDE","product_type":"FUTURE","product_venue":"FCM","status":"online","future_product_details":{"contract_expiry_type":"EXPIRING"}}],"num_products":1,"pagination":{"has_next":false}}`
		}
		_, err := w.Write([]byte(body))
		assert.NoError(t, err, "writing the response should not error")
	})
	// The cases share handler, so they run in order
	for _, gatewayEnabled := range []bool{false, true} {
		t.Run("gateway enabled "+strconv.FormatBool(gatewayEnabled), func(t *testing.T) {
			ex := newTestServerExchange(t, handler)
			for _, a := range []asset.Item{asset.USDCMarginedFutures, asset.CoinMarginedFutures} {
				require.NoErrorf(t, ex.CurrencyPairs.SetAssetEnabled(a, gatewayEnabled), "SetAssetEnabled must not error for %s", a)
			}
			err := ex.UpdateTradablePairs(t.Context())
			if gatewayEnabled {
				assert.Errorf(t, err, "UpdateTradablePairs should report an enabled asset whose pairs fail to load, the gateway %s", name)
				return
			}
			require.NoErrorf(t, err, "UpdateTradablePairs must not fail for a disabled asset whose pairs fail to load, the gateway %s", name)
			// The cases share ex, so they run in order
			for a, p := range map[asset.Item]currency.Pair{asset.Spot: currency.NewBTCUSD(), asset.Futures: currency.NewPairWithDelimiter("BIT", "30OCT26-CDE", currency.DashDelimiter)} {
				t.Run(a.String(), func(t *testing.T) {
					available, err := ex.GetAvailablePairs(a)
					require.NoErrorf(t, err, "GetAvailablePairs must not error for %s", a)
					assert.Truef(t, available.Contains(p, true), "UpdateTradablePairs should store %s's pairs despite the gateway %s", a, name)
				})
			}
		})
	}
}

func TestLoadPairAliases(t *testing.T) { //nolint:tparallel // the cases share ex in order
	t.Parallel()
	ex := new(Exchange)
	btcUSDC := currency.NewPair(currency.BTC, currency.USDC)
	require.NoError(t, ex.loadPairAliases([]ProductResponse{
		{ProductID: "BTC-USD", AliasTo: []string{"BTC-USDC"}},
		{ProductID: "BTC-USDC", Alias: "BTC-USD"},
		{ProductID: "ETH-USD"},
	}), "loadPairAliases must not error")
	assert.True(t, ex.pairAliases.GetAlias(currency.NewBTCUSD()).Equal(currency.Pairs{currency.NewBTCUSD(), btcUSDC}), "loadPairAliases should load a USD product with its own pair and its alias")
	assert.True(t, ex.pairAliases.GetAlias(btcUSDC).Equal(currency.Pairs{btcUSDC}), "loadPairAliases should load an alias as its own alias")
	assert.True(t, ex.pairAliases.GetAlias(testETHUSD).Equal(currency.Pairs{testETHUSD}), "loadPairAliases should load a product without aliases as its own alias")
	// The cases share ex, so they run in order
	for _, tc := range []struct {
		name string
		p    ProductResponse
	}{
		{"undelimited product ID", ProductResponse{ProductID: "BTCUSD"}},
		{"undelimited alias", ProductResponse{ProductID: "BTC-USD", Alias: "BTCUSD"}},
		{"undelimited alias target", ProductResponse{ProductID: "BTC-USD", AliasTo: []string{"BTCUSDC"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Errorf(t, ex.loadPairAliases([]ProductResponse{tc.p}), "loadPairAliases should error for %+v", tc.p)
		})
	}
}

func TestTradableProduct(t *testing.T) {
	t.Parallel()
	assert.True(t, tradableProduct(&ProductResponse{}), "tradableProduct should report a product open to trading")
	for name, p := range map[string]ProductResponse{"trading disabled": {TradingDisabled: true}, "disabled": {IsDisabled: true}, "view only": {ViewOnly: true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Falsef(t, tradableProduct(&p), "tradableProduct should not report %+v", p)
		})
	}
}

func TestIsPerpetualProduct(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		p   ProductResponse
		exp bool
	}{
		"a product without futures details": {},
		"a dated future":                    {p: ProductResponse{FutureProductDetails: &FutureProductDetails{ContractExpiry: time.Date(2026, 10, 30, 16, 0, 0, 0, time.UTC)}}},
		"a future paying funding":           {ProductResponse{FutureProductDetails: &FutureProductDetails{ContractExpiry: time.Date(2030, 12, 20, 16, 0, 0, 0, time.UTC), FundingInterval: Duration(time.Hour)}}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, isPerpetualProduct(&tc.p), "isPerpetualProduct should report whether %s is perpetual style", name)
		})
	}
}

func TestLoadPerpetualFutures(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.loadPerpetualFutures([]ProductResponse{
		{ProductID: "BIP-20DEC30-CDE", FutureProductDetails: &FutureProductDetails{FundingInterval: Duration(time.Hour)}},
		{ProductID: "BIT-30OCT26-CDE", FutureProductDetails: &FutureProductDetails{}},
		{ProductID: "BTC-USD"},
		{ProductID: "ETP-20DEC30-CDE", TradingDisabled: true, FutureProductDetails: &FutureProductDetails{FundingInterval: Duration(time.Hour)}},
	})
	assert.Equal(t, map[string]struct{}{"BIP-20DEC30-CDE": {}, "ETP-20DEC30-CDE": {}}, ex.perpetualFutures, "loadPerpetualFutures should record the perpetual style products alone, open to trading or not")
	ex.loadPerpetualFutures(nil)
	assert.Equal(t, map[string]struct{}{}, ex.perpetualFutures, "loadPerpetualFutures should replace what it recorded, leaving the futures loaded even without one")
}

func TestDerivativesPerpetuals(t *testing.T) {
	t.Parallel()
	names := func(instruments []DerivativesInstrumentResponse) []string {
		got := make([]string, len(instruments))
		for i := range instruments {
			got[i] = instruments[i].InstrumentName
		}
		return got
	}
	for a, exp := range map[asset.Item]string{asset.USDCMarginedFutures: "BTC_USDC-PERPETUAL", asset.CoinMarginedFutures: "BTC-PERPETUAL"} {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			instruments, err := newTestExchange(t).derivativesPerpetuals(t.Context(), a)
			require.NoErrorf(t, err, "derivativesPerpetuals must not error for %s", a)
			assert.Containsf(t, names(instruments), exp, "derivativesPerpetuals should return %s for %s", exp, a)
			for _, name := range names(instruments) {
				instrumentAsset, _, err := derivativesInstrumentPair(name)
				require.NoErrorf(t, err, "derivativesInstrumentPair must not error for %s", name)
				assert.Equalf(t, a, instrumentAsset, "derivativesPerpetuals should return only the instruments of %s, not %s", a, name)
			}
		})
	}
	for a, exp := range map[asset.Item][]string{
		asset.USDCMarginedFutures: {"BTC_USDC-PERPETUAL", "ETH_USDC-PERPETUAL"},
		asset.CoinMarginedFutures: {"BTC-PERPETUAL", "ETH-PERPETUAL"},
	} {
		t.Run("keeps inactive perpetuals and leaves out the gateway's other futures for "+a.String(), func(t *testing.T) {
			t.Parallel()
			ex, sent := newDerivativesMethodServer(t, func(receivedJSONRPC) string {
				return `{"jsonrpc":"2.0","result":[{"instrument_name":"BTC_USDC-PERPETUAL","is_active":true},{"instrument_name":"BTC-30OCT26","is_active":true},{"instrument_name":"BTC-PERPETUAL","is_active":true},` +
					`{"instrument_name":"ETH_USDC-PERPETUAL","is_active":false},{"instrument_name":"BTC_USDC-30OCT26","is_active":true},{"instrument_name":"ETH-PERPETUAL","is_active":false}]}`
			})
			instruments, err := ex.derivativesPerpetuals(t.Context(), a)
			require.NoErrorf(t, err, "derivativesPerpetuals must not error for %s", a)
			assert.Equalf(t, exp, names(instruments), "derivativesPerpetuals should return every perpetual of %s, active or not, and nothing else", a)
			assert.Equalf(t, []string{`public/get_instruments {"currency":"any","kind":"future"}`}, describedRequests(sent()), "derivativesPerpetuals should list the futures of every currency once for %s", a)
		})
	}
	t.Run("returns the gateway's refusal", func(t *testing.T) {
		t.Parallel()
		ex, _ := newDerivativesMethodServer(t, func(receivedJSONRPC) string {
			return `{"jsonrpc":"2.0","error":{"code":11051,"message":"system_maintenance"}}`
		})
		instruments, err := ex.derivativesPerpetuals(t.Context(), asset.USDCMarginedFutures)
		assert.Equal(t, []*DerivativesError{{Code: 11051, Message: "system_maintenance"}}, derivativesRefusals(err), "derivativesPerpetuals should return the gateway's refusal")
		assert.Nil(t, instruments, "derivativesPerpetuals should return no instruments the gateway refused")
	})
}

func TestUpdateOrderExecutionLimits(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	require.ErrorIs(t, ex.UpdateOrderExecutionLimits(t.Context(), asset.Options), asset.ErrNotSupported, "UpdateOrderExecutionLimits must refuse an asset Coinbase does not trade")
	// The cases share ex, and the checks after them read the limits they load, so they run in order
	for a, pairs := range wrapperTestPairs(t) {
		t.Run(a.String(), func(t *testing.T) {
			require.NoErrorf(t, ex.UpdateOrderExecutionLimits(t.Context(), a), "UpdateOrderExecutionLimits must not error for %s", a)
			l, err := limits.GetOrderExecutionLimits(key.NewExchangeAssetPair(ex.Name, a, pairs[0]))
			require.NoErrorf(t, err, "GetOrderExecutionLimits must not error for %s %s", a, pairs[0])
			assert.Positivef(t, l.PriceStepIncrementSize, "UpdateOrderExecutionLimits should load a price increment for %s %s", a, pairs[0])
			assert.Positivef(t, l.AmountStepIncrementSize, "UpdateOrderExecutionLimits should load an amount increment for %s %s", a, pairs[0])
			assert.Positivef(t, l.MinimumBaseAmount, "UpdateOrderExecutionLimits should load a minimum amount for %s %s", a, pairs[0])
		})
	}
	if !mockTests {
		return
	}
	for _, tc := range []struct {
		a   asset.Item
		p   currency.Pair
		exp limits.MinMaxLevel
	}{
		{asset.Spot, currency.NewBTCUSD(), limits.MinMaxLevel{
			PriceStepIncrementSize: 0.01, MinimumBaseAmount: 0.00000001, MaximumBaseAmount: 3400, MinimumQuoteAmount: 1,
			MaximumQuoteAmount: 150000000, AmountStepIncrementSize: 0.00000001, QuoteStepIncrementSize: 0.01,
		}},
		{asset.Futures, testFuturesPair, limits.MinMaxLevel{
			PriceStepIncrementSize: 5, MinimumBaseAmount: 1, MaximumBaseAmount: 5000, MaximumQuoteAmount: 100000000,
			AmountStepIncrementSize: 1, QuoteStepIncrementSize: 0.01,
		}},
		{asset.Futures, testDatedFuture, limits.MinMaxLevel{Expiry: time.Date(2026, 10, 30, 16, 0, 0, 0, time.UTC)}},
		{asset.USDCMarginedFutures, testUSDCPerpetual, limits.MinMaxLevel{PriceStepIncrementSize: 0.1, MinimumBaseAmount: 0.0001, AmountStepIncrementSize: 0.0001}},
		{asset.CoinMarginedFutures, testCoinPerpetual, limits.MinMaxLevel{PriceStepIncrementSize: 0.5, MinimumBaseAmount: 10, AmountStepIncrementSize: 10}},
	} {
		t.Run(tc.p.String(), func(t *testing.T) {
			t.Parallel()
			l, err := limits.GetOrderExecutionLimits(key.NewExchangeAssetPair(ex.Name, tc.a, tc.p))
			require.NoErrorf(t, err, "GetOrderExecutionLimits must not error for %s %s", tc.a, tc.p)
			if ex.HTTPRecording {
				return
			}
			if tc.exp.Expiry.IsZero() {
				tc.exp.Key = l.Key
				tc.exp.UpdatedAt = l.UpdatedAt
				assert.Equalf(t, tc.exp, l, "UpdateOrderExecutionLimits should load the %s %s limits Coinbase lists", tc.a, tc.p)
				return
			}
			assert.Equalf(t, tc.exp.Expiry, l.Expiry, "UpdateOrderExecutionLimits should load %s's expiry", tc.p)
		})
	}
}

func TestIsAdvancedTradeAsset(t *testing.T) {
	t.Parallel()
	traded := asset.Items{asset.Spot, asset.Futures}
	for _, a := range append(asset.Supported(), asset.Empty) {
		t.Run(subtestName(a.String()), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, traded.Contains(a), isAdvancedTradeAsset(a), "isAdvancedTradeAsset should report whether %s trades through Advanced Trade", a)
		})
	}
}

func TestProductID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		a    asset.Item
		p    currency.Pair
		exp  string
		err  error
	}{
		{name: "spot", a: asset.Spot, p: currency.NewBTCUSD(), exp: "BTC-USD"},
		{name: "US derivative", a: asset.Futures, p: testFuturesPair, exp: "BIP-20DEC30-CDE"},
		{name: "empty pair", a: asset.Spot, err: currency.ErrCurrencyPairEmpty},
		// The gateway's perpetuals are instruments, which have no Advanced Trade product ID
		{name: "USDC perpetual", a: asset.USDCMarginedFutures, p: testUSDCPerpetual, err: asset.ErrNotSupported},
		{name: "inverse perpetual", a: asset.CoinMarginedFutures, p: testCoinPerpetual, err: asset.ErrNotSupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			ex.SetDefaults()
			id, err := ex.productID(tc.p, tc.a)
			if tc.err != nil {
				assert.ErrorIsf(t, err, tc.err, "productID should refuse %s %s", tc.a, tc.p)
				assert.Emptyf(t, id, "productID should return no product ID for %s %s", tc.a, tc.p)
				return
			}
			require.NoErrorf(t, err, "productID must not error for %s %s", tc.a, tc.p)
			assert.Equalf(t, tc.exp, id, "productID should return %s %s's product ID", tc.a, tc.p)
		})
	}
}

func TestInstrumentName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		a    asset.Item
		p    currency.Pair
		exp  string
		err  error
	}{
		{name: "USDC perpetual", a: asset.USDCMarginedFutures, p: testUSDCPerpetual, exp: "BTC_USDC-PERPETUAL"},
		{name: "inverse perpetual", a: asset.CoinMarginedFutures, p: testCoinPerpetual, exp: "BTC-PERPETUAL"},
		{name: "USDC perpetual in lower case", a: asset.USDCMarginedFutures, p: testUSDCPerpetual.Lower(), exp: "BTC_USDC-PERPETUAL"},
		{name: "empty pair", a: asset.USDCMarginedFutures, err: currency.ErrCurrencyPairEmpty},
		// Advanced Trade's products have no gateway instrument
		{name: "spot", a: asset.Spot, p: currency.NewBTCUSD(), err: asset.ErrNotSupported},
		{name: "US derivative", a: asset.Futures, p: testFuturesPair, err: asset.ErrNotSupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			ex.SetDefaults()
			name, err := ex.instrumentName(tc.p, tc.a)
			if tc.err != nil {
				assert.ErrorIsf(t, err, tc.err, "instrumentName should refuse %s %s", tc.a, tc.p)
				assert.Emptyf(t, name, "instrumentName should return no instrument name for %s %s", tc.a, tc.p)
				return
			}
			require.NoErrorf(t, err, "instrumentName must not error for %s %s", tc.a, tc.p)
			assert.Equalf(t, tc.exp, name, "instrumentName should return %s %s's instrument name", tc.a, tc.p)
		})
	}
}

func TestFormattedSymbol(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.SetDefaults()
	for _, tc := range []struct {
		name string
		a    asset.Item
		p    currency.Pair
		exp  string
		err  error
	}{
		{name: "spot", a: asset.Spot, p: currency.NewPairWithDelimiter("btc", "usd", "/"), exp: "BTC-USD"},
		{name: "US derivative", a: asset.Futures, p: currency.NewPairWithDelimiter("bip", "20dec30-cde", "_"), exp: "BIP-20DEC30-CDE"},
		{name: "USDC perpetual", a: asset.USDCMarginedFutures, p: currency.NewPairWithDelimiter("btc", "usdc-perpetual", currency.DashDelimiter), exp: "BTC_USDC-PERPETUAL"},
		{name: "inverse perpetual", a: asset.CoinMarginedFutures, p: currency.NewPairWithDelimiter("btc", "perpetual", "_"), exp: "BTC-PERPETUAL"},
		{name: "empty pair", a: asset.Spot, err: currency.ErrCurrencyPairEmpty},
		{name: "an asset Coinbase does not trade", a: asset.Options, p: currency.NewBTCUSD(), err: asset.ErrNotSupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			symbol, err := ex.formattedSymbol(tc.p, tc.a)
			require.ErrorIsf(t, err, tc.err, "formattedSymbol must return the expected error for %s %s", tc.a, tc.p)
			assert.Equalf(t, tc.exp, symbol, "formattedSymbol should return %s %s as its asset's requests name it", tc.a, tc.p)
		})
	}
}

func TestProductPair(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.SetDefaults()
	// The stored pairs differ from what their product IDs parse as, so the test tells the two apart
	stored := map[asset.Item]currency.Pair{asset.Spot: currency.NewBTCUSD(), asset.Futures: currency.NewPairWithDelimiter("BIP", "20DEC30-CDE", "/")}
	for a, p := range stored {
		require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, currency.Pairs{p}, false), "StorePairs must not error for %s", a)
	}
	for _, tc := range []struct {
		name string
		id   string
		a    asset.Item
		exp  currency.Pair
		err  error
	}{
		{name: "an available spot product", id: "BTC-USD", a: asset.Spot, exp: stored[asset.Spot]},
		{name: "an available US derivative", id: "BIP-20DEC30-CDE", a: asset.Futures, exp: stored[asset.Futures]},
		{name: "a product of another asset", id: "BTC-USD", a: asset.Futures, exp: currency.NewPairWithDelimiter("BTC", "USD", currency.DashDelimiter)},
		{name: "a dated US derivative that is not available", id: "BIT-30OCT26-CDE", a: asset.Futures, exp: testDatedFuture},
		{name: "an ID too short to be a pair", id: "BT", a: asset.Spot, err: currency.ErrCreatingPair},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, err := ex.productPair(tc.id, tc.a)
			require.ErrorIsf(t, err, tc.err, "productPair must return the expected error for %s %s", tc.a, tc.id)
			assert.Equalf(t, tc.exp, p, "productPair should return the pair of %s %s", tc.a, tc.id)
		})
	}
}

func TestUpdateTickers(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	require.ErrorIs(t, ex.UpdateTickers(t.Context(), asset.Options), asset.ErrNotSupported, "UpdateTickers must refuse an asset Coinbase does not trade")
	// The cases share ex, and the checks after them read the tickers they store, so they and their pairs run in order
	for a, pairs := range wrapperTestPairs(t) {
		t.Run(a.String(), func(t *testing.T) {
			require.NoErrorf(t, ex.UpdateTickers(t.Context(), a), "UpdateTickers must not error for %s", a)
			for _, p := range pairs {
				t.Run(p.String(), func(t *testing.T) {
					tick, err := ticker.GetTicker(ex.Name, p, a)
					require.NoErrorf(t, err, "GetTicker must not error for %s %s", a, p)
					assert.Positivef(t, tick.Last, "UpdateTickers should store a last price for %s %s", a, p)
				})
			}
		})
	}
	if mockTests {
		tick, err := ticker.GetTicker(ex.Name, currency.NewBTCUSD(), asset.Spot)
		require.NoError(t, err, "GetTicker must not error for BTC-USD")
		exp := &ticker.Price{
			ExchangeName:        ex.Name,
			Pair:                currency.NewPairWithDelimiter("BTC", "USD", currency.DashDelimiter),
			AssetType:           asset.Spot,
			Last:                82402.37,
			High:                82529.4,
			Low:                 80564.57,
			Bid:                 81331.92,
			BidSize:             0.40025047,
			Ask:                 81331.93,
			AskSize:             0.00006202,
			BaseVolume:          3018.40419018,
			QuoteVolume:         248723658.89,
			PercentChange24Hour: 0.95019084427705,
			LastUpdated:         tick.LastUpdated,
		}
		if !ex.HTTPRecording {
			assert.Equal(t, exp, tick, "UpdateTickers should store BTC-USD's day statistics as the product list reports them and its top of book")
		}
		// The cases run in order before the unlisted pair below, as one loop ran them
		for _, tc := range []struct {
			a      asset.Item
			p      currency.Pair
			change float64
		}{{asset.USDCMarginedFutures, testUSDCPerpetual, 1.1176}, {asset.CoinMarginedFutures, testCoinPerpetual, 0.9958}} {
			t.Run(tc.p.String(), func(t *testing.T) {
				tick, err := ticker.GetTicker(ex.Name, tc.p, tc.a)
				require.NoErrorf(t, err, "GetTicker must not error for %s %s", tc.a, tc.p)
				if !ex.HTTPRecording {
					assert.Equalf(t, tc.change, tick.PercentChange24Hour, "UpdateTickers should store %s %s's 24 hour change as the gateway's book summary reports it", tc.a, tc.p)
				}
			})
		}
	}
	missing := newWrapperTestExchange(t)
	unlisted := currency.NewPair(currency.NewCode("UNLISTED"), currency.USD)
	require.NoError(t, missing.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{unlisted}, false), "StorePairs must not error for available pairs")
	require.NoError(t, missing.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{unlisted}, true), "StorePairs must not error for enabled pairs")
	assert.ErrorIs(t, missing.UpdateTickers(t.Context(), asset.Spot), errProductNotFound, "UpdateTickers should report an enabled pair Coinbase does not list")

	t.Run("stores the current top of book", func(t *testing.T) {
		t.Parallel()
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body := `{"products":[{"product_id":"BTC-USD","price":"82000","volume_24h":"3000","approximate_quote_24h_volume":"246000000","high_24h":"83000","low_24h":"80000","price_percentage_change_24h":"1","best_bid_price":"","best_ask_price":""}],"num_products":1,"pagination":{"has_next":false}}`
			if r.URL.Path == "/api/v3/brokerage/market/product_book" {
				if r.URL.Query().Get("product_id") != "BTC-USD" || r.URL.Query().Get("limit") != "1" {
					http.Error(w, `{"error":"INVALID_ARGUMENT","message":"unexpected book request"}`, http.StatusBadRequest)
					return
				}
				body = `{"pricebook":{"product_id":"BTC-USD","bids":[{"price":"81999","size":"0.5"}],"asks":[{"price":"82001","size":"0.25"}],"time":"2026-10-20T08:00:00Z"},"last":"82000","mid_market":"82000","spread_bps":"0.24","spread_absolute":"2"}`
			}
			_, err := w.Write([]byte(body))
			assert.NoError(t, err, "writing the response should not error")
		})
		// The cases share handler, so they run in order
		for _, stored := range []bool{false, true} {
			t.Run("ticker stored "+strconv.FormatBool(stored), func(t *testing.T) {
				ex := newTestServerExchange(t, handler)
				require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSD()}, false), "StorePairs must not error for available pairs")
				require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSD()}, true), "StorePairs must not error for enabled pairs")
				require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Spot, true), "SetAssetEnabled must not error")
				if stored {
					// The websocket's last ticker before its stream stalled, which made the sync manager fall back to REST
					require.NoError(t, ticker.ProcessTicker(&ticker.Price{ExchangeName: ex.Name, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Last: 60000, Bid: 59999, BidSize: 1, Ask: 60001, AskSize: 1, LastUpdated: time.Now().Add(-2 * time.Hour)}), "ProcessTicker must not error")
				}
				require.NoError(t, ex.UpdateTickers(t.Context(), asset.Spot), "UpdateTickers must not error")
				tick, err := ticker.GetTicker(ex.Name, currency.NewBTCUSD(), asset.Spot)
				require.NoError(t, err, "GetTicker must not error")
				assert.Equalf(t, 82000.0, tick.Last, "UpdateTickers should store the product list's last price with a stored ticker %v", stored)
				assert.Equalf(t, 81999.0, tick.Bid, "UpdateTickers should store the current best bid with a stored ticker %v", stored)
				assert.Equalf(t, 0.5, tick.BidSize, "UpdateTickers should store the current best bid size with a stored ticker %v", stored)
				assert.Equalf(t, 82001.0, tick.Ask, "UpdateTickers should store the current best ask with a stored ticker %v", stored)
				assert.Equalf(t, 0.25, tick.AskSize, "UpdateTickers should store the current best ask size with a stored ticker %v", stored)
			})
		}
	})

	t.Run("reports an enabled perpetual the book summaries leave out", func(t *testing.T) {
		t.Parallel()
		ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
			if req.Method != "public/get_book_summary_by_currency" {
				return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
			}
			// The summaries of the futures settling in USDC leave out ETH_USDC-PERPETUAL
			return `{"jsonrpc":"2.0","result":[{"high":82481.3,"low":80583.1,"last":82415.9,"instrument_name":"BTC_USDC-PERPETUAL","bid_price":82415.8,"ask_price":82415.9,"open_interest":1777.3109,"mark_price":82420.01,"creation_timestamp":1792372154018,"current_funding":6.106e-05,"estimated_delivery_price":82394.38,"funding_8h":6.347e-05,"price_change":1.1176,"volume":35718.947,"base_currency":"BTC","quote_currency":"USDC","volume_usd":2909527627.77,"volume_notional":2910109815.0091496,"mid_price":82415.85}]}`
		})
		pairs := currency.Pairs{testUSDCPerpetual, testETHUSDCPerpetual}
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.USDCMarginedFutures, pairs, false), "StorePairs must not error for available pairs")
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.USDCMarginedFutures, pairs, true), "StorePairs must not error for enabled pairs")
		require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.USDCMarginedFutures, true), "SetAssetEnabled must not error")
		assert.ErrorIs(t, ex.UpdateTickers(t.Context(), asset.USDCMarginedFutures), errInstrumentNotFound, "UpdateTickers should report an enabled perpetual the book summaries leave out")
		requests := sent()
		require.Len(t, requests, 1, "UpdateTickers must summarise the futures of the one currency both perpetuals settle in once")
		assert.JSONEq(t, `{"currency":"USDC","kind":"future"}`, string(requests[0].Params), "UpdateTickers should summarise the futures settling in USDC")
		tick, err := ticker.GetTicker(ex.Name, testUSDCPerpetual, asset.USDCMarginedFutures)
		require.NoError(t, err, "GetTicker must not error for the perpetual the summaries list")
		assert.Equal(t, 82415.9, tick.Last, "UpdateTickers should store the listed perpetual's ticker")
		_, err = ticker.GetTicker(ex.Name, testETHUSDCPerpetual, asset.USDCMarginedFutures)
		assert.ErrorIs(t, err, ticker.ErrTickerNotFound, "UpdateTickers should store no ticker for the perpetual the summaries leave out")
	})
}

// newPagesServerExchange returns an exchange whose server answers a list request with the page its cursor names, and a
// function returning the queries it was asked with. It refuses a list paged in a loop, whose test then fails at once
func newPagesServerExchange(t *testing.T, pages map[string]string) (ex *Exchange, asked func() []url.Values) {
	t.Helper()
	var queries []url.Values
	var mu sync.Mutex
	ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		mu.Lock()
		queries = append(queries, query)
		requests := len(queries)
		mu.Unlock()
		if requests > 10 {
			http.Error(w, `{"error":"INTERNAL","message":"paged in a loop"}`, http.StatusInternalServerError)
			return
		}
		_, err := w.Write([]byte(pages[query.Get("cursor")]))
		assert.NoError(t, err, "writing the response should not error")
	}))
	return ex, func() []url.Values {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(queries)
	}
}

func TestListProductsPages(t *testing.T) {
	t.Parallel()
	page := func(id, next string, more bool) string {
		return `{"products":[{"product_id":"` + id + `","price":"1","base_increment":"0.01","quote_increment":"0.01","base_min_size":"0.01","base_max_size":"100","quote_min_size":"1","quote_max_size":"1000","status":"online","product_type":"SPOT"}],` +
			`"num_products":4,"pagination":{"next_cursor":"` + next + `","has_next":` + strconv.FormatBool(more) + `}}`
	}
	const spacedCursor = "page-2 "
	for _, tc := range []struct {
		name    string
		pages   map[string]string
		ids     []string
		cursors []string
		err     error
	}{
		{
			name: "lists every page's products, telling cursors apart by case and spacing",
			pages: map[string]string{
				"":       page("BTC-USD", "page-2", true),
				"page-2": page("ETH-USD", "PAGE-2", true),
				"PAGE-2": page("SOL-USD", spacedCursor, true),
				// The last page can still name a cursor, which has_next false leaves unused
				spacedCursor: page("XRP-USD", spacedCursor, false),
			},
			ids:     []string{"BTC-USD", "ETH-USD", "SOL-USD", "XRP-USD"},
			cursors: []string{"", "page-2", "PAGE-2", spacedCursor},
		},
		{
			name:    "stops at a page that names its own cursor",
			pages:   map[string]string{"": page("BTC-USD", "page-2", true), "page-2": page("ETH-USD", "page-2", true)},
			cursors: []string{"", "page-2"},
			err:     errListPagingStalled,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, asked := newPagesServerExchange(t, tc.pages)
			products, err := ex.listProducts(t.Context(), asset.Spot)
			require.ErrorIs(t, err, tc.err, "listProducts must error only when a list with more pages repeats a cursor")
			require.Len(t, products, len(tc.ids), "listProducts must return every page's products, and none beside an error")
			for i := range products {
				assert.Equal(t, tc.ids[i], products[i].ProductID, "listProducts should list the products in the pages' order")
			}
			queries := asked()
			cursors := make([]string, len(queries))
			for i := range queries {
				cursors[i] = queries[i].Get("cursor")
			}
			assert.Equal(t, tc.cursors, cursors, "listProducts should ask for each page once, by the cursor before it")
		})
	}
}

func TestDerivativesBookSummaries(t *testing.T) {
	t.Parallel()
	t.Run("returns each currency's futures by instrument name", func(t *testing.T) {
		t.Parallel()
		summaries, err := newTestExchange(t).derivativesBookSummaries(t.Context(), currency.Currencies{currency.USDC, currency.BTC})
		require.NoError(t, err, "derivativesBookSummaries must not error")
		for _, name := range []string{"BTC_USDC-PERPETUAL", "BTC-PERPETUAL"} {
			assert.Containsf(t, summaries, name, "derivativesBookSummaries should summarise %s", name)
		}
		for name, summary := range summaries {
			assert.Equalf(t, name, summary.InstrumentName, "derivativesBookSummaries should hold %s's summary under its name", name)
		}
	})
	t.Run("names the currency whose summaries are refused", func(t *testing.T) {
		t.Parallel()
		ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
			if strings.Contains(string(req.Params), `"ETH"`) {
				return `{"jsonrpc":"2.0","error":{"code":11051,"message":"system_maintenance"}}`
			}
			return `{"jsonrpc":"2.0","result":[{"instrument_name":"BTC-PERPETUAL","last":82415.9}]}`
		})
		summaries, err := ex.derivativesBookSummaries(t.Context(), currency.Currencies{currency.BTC, currency.ETH, currency.USDC})
		assert.Equal(t, []*DerivativesError{{Code: 11051, Message: "system_maintenance"}}, derivativesRefusals(err), "derivativesBookSummaries should return the gateway's refusal")
		assert.ErrorContains(t, err, "ETH: ", "derivativesBookSummaries should name the currency whose summaries the gateway refused")
		assert.Nil(t, summaries, "derivativesBookSummaries should return no summaries when a currency's are refused")
		assert.Equal(t, []string{`public/get_book_summary_by_currency {"currency":"BTC","kind":"future"}`, `public/get_book_summary_by_currency {"currency":"ETH","kind":"future"}`}, describedRequests(sent()),
			"derivativesBookSummaries should summarise the futures of one currency at a time, and stop once one is refused")
	})
}

func TestDerivativesAssetCurrencies(t *testing.T) {
	t.Parallel()
	for a, exp := range map[asset.Item]currency.Currencies{asset.USDCMarginedFutures: {currency.USDC}, asset.CoinMarginedFutures: {currency.BTC, currency.ETH}} {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, derivativesAssetCurrencies(a), "derivativesAssetCurrencies should return the currencies the %s perpetuals settle in", a)
		})
	}
}

func TestDerivativesSettlementCurrency(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		a   asset.Item
		p   currency.Pair
		exp string
	}{
		"USDC perpetual":                      {asset.USDCMarginedFutures, testUSDCPerpetual, "USDC"},
		"inverse perpetual":                   {asset.CoinMarginedFutures, testCoinPerpetual, "BTC"},
		"inverse perpetual in the lower case": {asset.CoinMarginedFutures, currency.NewPairWithDelimiter("eth", "perpetual", currency.DashDelimiter), "ETH"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, derivativesSettlementCurrency(tc.a, tc.p).String(), "derivativesSettlementCurrency should return the currency %s settles in", tc.p)
		})
	}
}

func TestUpdateTicker(t *testing.T) { //nolint:tparallel // the cases share ex in order
	t.Parallel()
	ex := newWrapperTestExchange(t)
	_, err := ex.UpdateTicker(t.Context(), currency.NewBTCUSD(), asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported, "UpdateTicker must refuse an asset Coinbase does not trade")
	_, err = ex.UpdateTicker(t.Context(), currency.EMPTYPAIR, asset.Spot)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "UpdateTicker must refuse an empty pair")
	// The cases share ex, so they run in order
	for a, pairs := range wrapperTestPairs(t) {
		t.Run(a.String(), func(t *testing.T) {
			tick, err := ex.UpdateTicker(t.Context(), pairs[0], a)
			require.NoErrorf(t, err, "UpdateTicker must not error for %s %s", a, pairs[0])
			assert.Positivef(t, tick.Last, "UpdateTicker should return a last price for %s %s", a, pairs[0])
			assert.Positivef(t, tick.Bid, "UpdateTicker should return a best bid for %s %s", a, pairs[0])
			assert.Positivef(t, tick.Ask, "UpdateTicker should return a best ask for %s %s", a, pairs[0])
		})
	}
}

func TestProductTickerPrice(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.Name = "product ticker"
	product := func(d *FutureProductDetails) *ProductResponse {
		return &ProductResponse{
			Price:                        82000,
			High24Hour:                   83000,
			Low24Hour:                    80000,
			BestBidPrice:                 81999,
			BestAskPrice:                 82001,
			Volume24Hour:                 3000,
			ApproximateQuote24HourVolume: 245800000,
			PricePercentageChange24Hour:  1.5,
			FutureProductDetails:         d,
		}
	}
	for _, tc := range []struct {
		name                string
		a                   asset.Item
		p                   currency.Pair
		details             *FutureProductDetails
		index, openInterest float64
	}{
		{"a spot product", asset.Spot, currency.NewBTCUSD(), nil, 0, 0},
		{"a US derivative, with its index price and open interest", asset.Futures, testFuturesPair, &FutureProductDetails{IndexPrice: 82010, OpenInterest: 1500}, 82010, 1500},
	} {
		t.Run("returns the day statistics of "+tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, &ticker.Price{
				ExchangeName:        "product ticker",
				Pair:                tc.p,
				AssetType:           tc.a,
				Last:                82000,
				High:                83000,
				Low:                 80000,
				Bid:                 81999,
				Ask:                 82001,
				BaseVolume:          3000,
				QuoteVolume:         245800000,
				PercentChange24Hour: 1.5,
				IndexPrice:          tc.index,
				OpenInterest:        tc.openInterest,
			}, ex.productTickerPrice(product(tc.details), tc.p, tc.a), "productTickerPrice should return the day statistics of %s", tc.name)
		})
	}
}

func TestDerivativesBookSummaryResponseTickerPrice(t *testing.T) {
	t.Parallel()
	compiled := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name                  string
		a                     asset.Item
		p                     currency.Pair
		notional, quoteVolume float64
	}{
		{"a USDC perpetual", asset.USDCMarginedFutures, testUSDCPerpetual, 2910109815.0091496, 2910109815.0091496},
		{"an inverse perpetual without a notional volume", asset.CoinMarginedFutures, testCoinPerpetual, 0, 2909527627.77},
	} {
		t.Run("returns the summary of "+tc.name, func(t *testing.T) {
			t.Parallel()
			summary := &DerivativesBookSummaryResponse{
				CreationTimestamp: types.Time(compiled),
				BidPrice:          82415.8,
				AskPrice:          82415.9,
				MidPrice:          82415.85,
				MarkPrice:         82420.01,
				LastPrice:         82415.7,
				High:              82481.3,
				Low:               80583.1,
				PriceChange:       1.1176,
				Volume:            35718.947,
				VolumeUSD:         2909527627.77,
				VolumeNotional:    tc.notional,
				OpenInterest:      1777.3109,
			}
			assert.Equalf(t, &ticker.Price{
				ExchangeName:        "summary ticker",
				Pair:                tc.p,
				AssetType:           tc.a,
				LastUpdated:         compiled,
				Bid:                 82415.8,
				Ask:                 82415.9,
				Last:                82415.7,
				Close:               82415.7,
				High:                82481.3,
				Low:                 80583.1,
				BaseVolume:          35718.947,
				QuoteVolume:         tc.quoteVolume,
				PercentChange24Hour: 1.1176,
				MarkPrice:           82420.01,
				OpenInterest:        1777.3109,
			}, summary.tickerPrice("summary ticker", tc.p, tc.a), "tickerPrice should return the book summary of %s as a ticker, as of when the gateway compiled it", tc.name)
		})
	}
}

func TestUpdateOrderbook(t *testing.T) { //nolint:tparallel // the cases share ex in order
	t.Parallel()
	ex := newWrapperTestExchange(t)
	_, err := ex.UpdateOrderbook(t.Context(), currency.NewBTCUSD(), asset.Options)
	require.Error(t, err, "UpdateOrderbook must refuse an asset Coinbase does not trade")
	// The cases share ex, so they run in order
	for a, pairs := range wrapperTestPairs(t) {
		t.Run(a.String(), func(t *testing.T) {
			book, err := ex.UpdateOrderbook(t.Context(), pairs[0], a)
			require.NoErrorf(t, err, "UpdateOrderbook must not error for %s %s", a, pairs[0])
			assert.NotEmptyf(t, book.Bids, "UpdateOrderbook should return bids for %s %s", a, pairs[0])
			assert.NotEmptyf(t, book.Asks, "UpdateOrderbook should return asks for %s %s", a, pairs[0])
		})
	}
}

func TestAdvancedTradeBookLevels(t *testing.T) {
	t.Parallel()
	got := advancedTradeBookLevels([]BookLevel{{Price: 2, Size: 0.5}, {Price: 1, Size: 3}})
	assert.Equal(t, orderbook.Levels{{Price: 2, Amount: 0.5}, {Price: 1, Amount: 3}}, got, "advancedTradeBookLevels should convert levels in order")
}

// saveCounter counts the saves of an accounts store built on it, as each save reads the exchange's credentials once
type saveCounter struct {
	*Exchange
	saves atomic.Int32
}

// GetCredentials counts a read of the exchange's credentials
func (s *saveCounter) GetCredentials(ctx context.Context) (*accounts.Credentials, error) {
	s.saves.Add(1)
	return s.Exchange.GetCredentials(ctx)
}

func TestUpdateAccountBalances(t *testing.T) {
	t.Parallel()

	t.Run("returns each asset's balances", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		_, err := ex.UpdateAccountBalances(t.Context(), asset.Options)
		require.ErrorIs(t, err, asset.ErrNotSupported, "UpdateAccountBalances must refuse an asset Coinbase does not trade")
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
		skipPrivateDerivativesWhileRecording(t, ex)
		// The cases share ex with the checks after them, so they run in order
		for _, a := range []asset.Item{asset.Spot, asset.Futures, asset.USDCMarginedFutures} {
			t.Run(a.String(), func(t *testing.T) {
				subAccounts, err := ex.UpdateAccountBalances(t.Context(), a)
				require.NoErrorf(t, err, "UpdateAccountBalances must not error for %s", a)
				require.NotEmptyf(t, subAccounts, "UpdateAccountBalances must return the %s sub-accounts", a)
				for _, s := range subAccounts {
					assert.Equalf(t, a, s.AssetType, "UpdateAccountBalances should return %s sub-accounts", a)
				}
			})
		}
		if !mockTests {
			return
		}
		// The gateway's account backs both perpetual assets, which split its currencies between them, and its isolated margin
		// subaccounts are sub-accounts of their own, by their IDs
		perpetuals, err := ex.UpdateAccountBalances(t.Context(), asset.CoinMarginedFutures)
		require.NoError(t, err, "UpdateAccountBalances must not error for the inverse perpetuals")
		require.Len(t, perpetuals, 2, "UpdateAccountBalances must return the main account and the isolated margin subaccount")
		assert.Empty(t, perpetuals[0].ID, "UpdateAccountBalances should return the main account first, without an ID")
		assert.Equal(t, 302.60065765, perpetuals[0].Balances[currency.BTC].Total, "UpdateAccountBalances should return the main account's balances")
		assert.Equal(t, "123456", perpetuals[1].ID, "UpdateAccountBalances should name the isolated margin subaccount by its ID")
		usdcPerpetuals, err := ex.UpdateAccountBalances(t.Context(), asset.USDCMarginedFutures)
		require.NoError(t, err, "UpdateAccountBalances must not error for the USDC perpetuals")
		require.Len(t, usdcPerpetuals, 1, "UpdateAccountBalances must leave out an isolated margin subaccount holding none of the USDC perpetuals' currencies")
		_, ok := usdcPerpetuals[0].Balances[currency.BTC]
		assert.False(t, ok, "UpdateAccountBalances should count the gateway's bitcoin under the inverse perpetuals alone")
		isolatedETH := perpetuals[1].Balances[currency.ETH]
		assert.Equal(t, 100.0, isolatedETH.Total, "UpdateAccountBalances should return the isolated margin subaccount's balance")
		assert.Equal(t, 99.999597, isolatedETH.Free, "UpdateAccountBalances should return the isolated margin subaccount's withdrawable funds as free")
		assert.InDelta(t, 0.000403, isolatedETH.Hold, 1e-12, "UpdateAccountBalances should hold the isolated margin subaccount's funds that cannot be withdrawn")
		spot, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
		require.NoError(t, err, "UpdateAccountBalances must not error for spot")
		btc, ok := spot[0].Balances[currency.BTC]
		require.True(t, ok, "UpdateAccountBalances must return the spot BTC balance")
		assert.Equal(t, 0.5, btc.Total, "UpdateAccountBalances should total the available and held BTC")
		assert.Equal(t, 0.5, btc.Free, "UpdateAccountBalances should report the available BTC as free")
		_, ok = spot[0].Balances[currency.ETH]
		assert.False(t, ok, "UpdateAccountBalances should leave a US derivatives account out of spot")
		futuresAccounts, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error for futures")
		eth, ok := futuresAccounts[0].Balances[currency.ETH]
		require.True(t, ok, "UpdateAccountBalances must return the US derivatives ETH balance")
		assert.Equal(t, 1.0, eth.Free, "UpdateAccountBalances should report the US derivatives ETH available")
	})

	t.Run("clears a recycled isolated margin subaccount", func(t *testing.T) {
		t.Parallel()
		rpcResult := func(result string) string { return `{"jsonrpc":"2.0","id":1,"result":` + result + `}` }
		var calls atomic.Int32
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v2/private/get_account_summaries" {
				http.NotFound(w, r)
				return
			}
			body := rpcResult(`{"summaries":[{"currency":"USDC","balance":1100,"available_withdrawal_funds":1100}],"isolated_account_summaries":[]}`)
			if calls.Add(1) == 1 {
				body = rpcResult(`{"summaries":[{"currency":"USDC","balance":1000,"available_withdrawal_funds":1000}],"isolated_account_summaries":[{"id":123456,"summaries":[{"currency":"USDC","balance":100,"available_withdrawal_funds":0}]}]}`)
			}
			_, err := w.Write([]byte(body))
			assert.NoError(t, err, "writing the response should not error")
		}))
		_, err := ex.UpdateAccountBalances(t.Context(), asset.USDCMarginedFutures)
		require.NoError(t, err, "UpdateAccountBalances must not error while the isolated margin subaccount is active")
		balances, err := ex.GetCachedCurrencyBalances(t.Context(), asset.USDCMarginedFutures)
		require.NoError(t, err, "GetCachedCurrencyBalances must not error")
		assert.Equal(t, 1100.0, balances[currency.USDC].Total, "the cached balances should add the isolated margin subaccount's collateral to the main account's")
		// The position closes: the gateway sweeps the subaccount's collateral back to the main account and stops listing it
		subAccounts, err := ex.UpdateAccountBalances(t.Context(), asset.USDCMarginedFutures)
		require.NoError(t, err, "UpdateAccountBalances must not error once the isolated margin subaccount is recycled")
		assert.Len(t, subAccounts, 1, "UpdateAccountBalances should return the main account alone")
		balances, err = ex.GetCachedCurrencyBalances(t.Context(), asset.USDCMarginedFutures)
		require.NoError(t, err, "GetCachedCurrencyBalances must not error")
		assert.Equal(t, 1100.0, balances[currency.USDC].Total, "the cached balances should not count a recycled subaccount's collateral again")
	})

	t.Run("stores both perpetual assets' balances from a refresh of either", func(t *testing.T) {
		t.Parallel()
		rpcResult := func(result string) string { return `{"jsonrpc":"2.0","id":1,"result":` + result + `}` }
		// Isolated margin subaccounts holding each asset's currencies, then all recycled and the main account's USDT gone
		active := rpcResult(`{"summaries":[{"currency":"BTC","balance":2,"available_withdrawal_funds":1.5},{"currency":"USDC","balance":1000,"available_withdrawal_funds":1000},{"currency":"USDT","balance":7,"available_withdrawal_funds":7}],"isolated_account_summaries":[{"id":3,"summaries":[{"currency":"USDC","balance":100,"available_withdrawal_funds":0}]},{"id":5,"summaries":[{"currency":"BTC","balance":0.5,"available_withdrawal_funds":0}]},{"id":9,"summaries":[{"currency":"USDC","balance":50,"available_withdrawal_funds":0}]}]}`)
		recycled := rpcResult(`{"summaries":[{"currency":"BTC","balance":2.5,"available_withdrawal_funds":2},{"currency":"USDC","balance":1150,"available_withdrawal_funds":1150}],"isolated_account_summaries":[]}`)
		for _, tc := range []struct {
			asset    asset.Item
			returned map[string][]currency.Code
		}{
			{asset.CoinMarginedFutures, map[string][]currency.Code{"": {currency.BTC}, "5": {currency.BTC}}},
			{asset.USDCMarginedFutures, map[string][]currency.Code{"": {currency.USDC, currency.USDT}, "3": {currency.USDC}, "9": {currency.USDC}}},
		} {
			t.Run(tc.asset.String(), func(t *testing.T) {
				t.Parallel()
				var calls atomic.Int32
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/api/v2/private/get_account_summaries" {
						http.NotFound(w, r)
						return
					}
					body := recycled
					if calls.Add(1) == 1 {
						body = active
					}
					_, err := w.Write([]byte(body))
					assert.NoError(t, err, "writing the response should not error")
				}))
				totals := func(a asset.Item) map[currency.Code]float64 {
					balances, err := ex.Accounts.CurrencyBalances(nil, a)
					require.NoErrorf(t, err, "CurrencyBalances must not error for %s after a %s refresh", a, tc.asset)
					got := make(map[currency.Code]float64, len(balances))
					for c, b := range balances {
						got[c] = b.Total
					}
					return got
				}
				subAccounts, err := ex.UpdateAccountBalances(t.Context(), tc.asset)
				require.NoErrorf(t, err, "UpdateAccountBalances must not error for %s", tc.asset)
				returned := make(map[string][]currency.Code, len(subAccounts))
				for _, s := range subAccounts {
					assert.Equalf(t, tc.asset, s.AssetType, "UpdateAccountBalances should return %s sub-accounts alone", tc.asset)
					for c := range s.Balances {
						returned[s.ID] = append(returned[s.ID], c)
					}
					slices.SortFunc(returned[s.ID], func(a, b currency.Code) int { return strings.Compare(a.String(), b.String()) })
				}
				assert.Equalf(t, tc.returned, returned, "UpdateAccountBalances should return the %s balances", tc.asset)
				assert.Equalf(t, map[currency.Code]float64{currency.BTC: 2.5}, totals(asset.CoinMarginedFutures), "a %s refresh should store the inverse perpetuals' balances", tc.asset)
				assert.Equalf(t, map[currency.Code]float64{currency.USDC: 1150, currency.USDT: 7}, totals(asset.USDCMarginedFutures), "a %s refresh should store the USDC perpetuals' balances", tc.asset)
				assert.Equalf(t, map[currency.Code]float64{currency.BTC: 2.5, currency.USDC: 1150, currency.USDT: 7}, totals(asset.All), "a %s refresh should store each balance once", tc.asset)
				_, err = ex.UpdateAccountBalances(t.Context(), tc.asset)
				require.NoErrorf(t, err, "UpdateAccountBalances must not error for %s once the subaccounts are recycled", tc.asset)
				assert.Equalf(t, map[currency.Code]float64{currency.BTC: 2.5, currency.USDC: 1150}, totals(asset.All), "a %s refresh should clear the recycled subaccounts and the USDT the main account no longer holds", tc.asset)
			})
		}
	})

	gatewaySummaries := func(t *testing.T, results ...string) http.Handler {
		t.Helper()
		var calls atomic.Int32
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v2/private/get_account_summaries" {
				http.NotFound(w, r)
				return
			}
			// Each request takes the next result, and the last result answers every request after it
			result := results[min(int(calls.Add(1)), len(results))-1]
			_, err := w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":` + result + `}`))
			assert.NoError(t, err, "writing the response should not error")
		})
	}
	const plainSummaries = `{"summaries":[{"currency":"BTC","balance":2,"available_withdrawal_funds":2},{"currency":"USDC","balance":25,"available_withdrawal_funds":25}],"isolated_account_summaries":[]}`

	t.Run("keeps both perpetual assets' isolated margin subaccounts current across refreshes", func(t *testing.T) {
		t.Parallel()
		results := []string{
			// Subaccounts 11 and 12 hold both assets' currencies
			`{"summaries":[{"currency":"BTC","balance":2,"available_withdrawal_funds":2},{"currency":"ETH","balance":3,"available_withdrawal_funds":3},{"currency":"USDC","balance":100,"available_withdrawal_funds":100},{"currency":"USDT","balance":7,"available_withdrawal_funds":7}],"isolated_account_summaries":[{"id":3,"summaries":[{"currency":"USDC","balance":10,"available_withdrawal_funds":0},{"currency":"USDT","balance":4,"available_withdrawal_funds":0}]},{"id":11,"summaries":[{"currency":"BTC","balance":0.5,"available_withdrawal_funds":0},{"currency":"USDC","balance":20,"available_withdrawal_funds":0}]},{"id":12,"summaries":[{"currency":"ETH","balance":1,"available_withdrawal_funds":0},{"currency":"BTC","balance":0.2,"available_withdrawal_funds":0},{"currency":"SOL","balance":2,"available_withdrawal_funds":0}]}]}`,
			// 3 is recycled as 9 opens, keeping the count, 11 keeps only its bitcoin and 12 drops its bitcoin
			`{"summaries":[{"currency":"BTC","balance":2.2,"available_withdrawal_funds":2.2},{"currency":"ETH","balance":3,"available_withdrawal_funds":3},{"currency":"USDC","balance":125,"available_withdrawal_funds":125},{"currency":"USDT","balance":11,"available_withdrawal_funds":11}],"isolated_account_summaries":[{"id":9,"summaries":[{"currency":"USDC","balance":5,"available_withdrawal_funds":0}]},{"id":11,"summaries":[{"currency":"BTC","balance":0.5,"available_withdrawal_funds":0}]},{"id":12,"summaries":[{"currency":"ETH","balance":1,"available_withdrawal_funds":0},{"currency":"SOL","balance":2,"available_withdrawal_funds":0}]}]}`,
			// The main account's bitcoin and ether move to subaccount 5 as 9 and 12 are recycled, and 11's USDC returns
			`{"summaries":[{"currency":"USDC","balance":115,"available_withdrawal_funds":115},{"currency":"USDT","balance":11,"available_withdrawal_funds":11},{"currency":"SOL","balance":2,"available_withdrawal_funds":2}],"isolated_account_summaries":[{"id":5,"summaries":[{"currency":"BTC","balance":2.7,"available_withdrawal_funds":0},{"currency":"ETH","balance":4,"available_withdrawal_funds":0}]},{"id":11,"summaries":[{"currency":"BTC","balance":0.5,"available_withdrawal_funds":0},{"currency":"USDC","balance":20,"available_withdrawal_funds":0}]}]}`,
			// No bitcoin or ether is left, 11 is recycled and the main account's SOL is gone
			`{"summaries":[{"currency":"USDC","balance":135,"available_withdrawal_funds":135},{"currency":"USDT","balance":11,"available_withdrawal_funds":11}],"isolated_account_summaries":[]}`,
		}
		type holdings map[string]map[currency.Code]float64
		type refresh struct {
			ids      map[asset.Item][]string
			holdings map[asset.Item]holdings
		}
		want := []refresh{
			{
				ids: map[asset.Item][]string{asset.CoinMarginedFutures: {"", "11", "12"}, asset.USDCMarginedFutures: {"", "3", "11", "12"}},
				holdings: map[asset.Item]holdings{
					asset.CoinMarginedFutures: {"": {currency.BTC: 2, currency.ETH: 3}, "11": {currency.BTC: 0.5}, "12": {currency.ETH: 1, currency.BTC: 0.2}},
					asset.USDCMarginedFutures: {"": {currency.USDC: 100, currency.USDT: 7}, "3": {currency.USDC: 10, currency.USDT: 4}, "11": {currency.USDC: 20}, "12": {currency.SOL: 2}},
				},
			},
			{
				ids: map[asset.Item][]string{asset.CoinMarginedFutures: {"", "11", "12"}, asset.USDCMarginedFutures: {"", "9", "12"}},
				holdings: map[asset.Item]holdings{
					asset.CoinMarginedFutures: {"": {currency.BTC: 2.2, currency.ETH: 3}, "11": {currency.BTC: 0.5}, "12": {currency.ETH: 1}},
					asset.USDCMarginedFutures: {"": {currency.USDC: 125, currency.USDT: 11}, "9": {currency.USDC: 5}, "12": {currency.SOL: 2}},
				},
			},
			{
				ids: map[asset.Item][]string{asset.CoinMarginedFutures: {"", "5", "11"}, asset.USDCMarginedFutures: {"", "11"}},
				holdings: map[asset.Item]holdings{
					asset.CoinMarginedFutures: {"5": {currency.BTC: 2.7, currency.ETH: 4}, "11": {currency.BTC: 0.5}},
					asset.USDCMarginedFutures: {"": {currency.USDC: 115, currency.USDT: 11, currency.SOL: 2}, "11": {currency.USDC: 20}},
				},
			},
			{
				ids: map[asset.Item][]string{asset.CoinMarginedFutures: {""}, asset.USDCMarginedFutures: {""}},
				holdings: map[asset.Item]holdings{
					asset.CoinMarginedFutures: {},
					asset.USDCMarginedFutures: {"": {currency.USDC: 135, currency.USDT: 11}},
				},
			},
		}
		// Sub-accounts without balances, such as a main account holding none of an asset's currencies or a recycled
		// subaccount once cleared, are left out
		totals := func(subAccounts accounts.SubAccounts) holdings {
			got := make(holdings)
			for _, s := range subAccounts {
				for c, b := range s.Balances {
					if got[s.ID] == nil {
						got[s.ID] = make(map[currency.Code]float64)
					}
					got[s.ID][c] = b.Total
				}
			}
			return got
		}
		for _, a := range []asset.Item{asset.CoinMarginedFutures, asset.USDCMarginedFutures} {
			t.Run(a.String(), func(t *testing.T) {
				t.Parallel()
				ex := newTestServerExchange(t, gatewaySummaries(t, results...))
				// The refreshes build on each other, so they run in order
				for i := range results {
					t.Run("refresh "+strconv.Itoa(i+1), func(t *testing.T) {
						subAccounts, err := ex.UpdateAccountBalances(t.Context(), a)
						require.NoErrorf(t, err, "UpdateAccountBalances must not error for %s refresh %d", a, i+1)
						ids := make([]string, len(subAccounts))
						for j, s := range subAccounts {
							ids[j] = s.ID
						}
						assert.Equalf(t, want[i].ids[a], ids, "UpdateAccountBalances should return the %s sub-accounts of refresh %d", a, i+1)
						assert.Equalf(t, want[i].holdings[a], totals(subAccounts), "UpdateAccountBalances should return the %s balances of refresh %d", a, i+1)
						for _, stored := range []asset.Item{asset.CoinMarginedFutures, asset.USDCMarginedFutures} {
							t.Run(stored.String(), func(t *testing.T) {
								cached, err := ex.GetCachedSubAccounts(t.Context(), stored)
								require.NoErrorf(t, err, "GetCachedSubAccounts must not error for %s after %s refresh %d", stored, a, i+1)
								assert.Equalf(t, want[i].holdings[stored], totals(cached), "%s refresh %d should store the %s balances", a, i+1, stored)
							})
						}
					})
				}
			})
		}
	})

	t.Run("stores both perpetual assets' balances in one save", func(t *testing.T) {
		t.Parallel()
		results := []string{
			`{"summaries":[{"currency":"BTC","balance":2,"available_withdrawal_funds":2},{"currency":"USDC","balance":25,"available_withdrawal_funds":25}],"isolated_account_summaries":[{"id":3,"summaries":[{"currency":"USDC","balance":10,"available_withdrawal_funds":0}]},{"id":5,"summaries":[{"currency":"BTC","balance":0.5,"available_withdrawal_funds":0}]},{"id":9,"summaries":[{"currency":"USDC","balance":5,"available_withdrawal_funds":0}]}]}`,
			`{"summaries":[{"currency":"BTC","balance":2,"available_withdrawal_funds":2},{"currency":"USDC","balance":35,"available_withdrawal_funds":35}],"isolated_account_summaries":[{"id":5,"summaries":[{"currency":"BTC","balance":0.5,"available_withdrawal_funds":0}]},{"id":9,"summaries":[{"currency":"USDC","balance":5,"available_withdrawal_funds":0}]}]}`,
			`{"summaries":[{"currency":"BTC","balance":2.5,"available_withdrawal_funds":2.5},{"currency":"USDC","balance":40,"available_withdrawal_funds":40}],"isolated_account_summaries":[]}`,
		}
		for _, a := range []asset.Item{asset.CoinMarginedFutures, asset.USDCMarginedFutures} {
			t.Run(a.String(), func(t *testing.T) {
				t.Parallel()
				ex := newTestServerExchange(t, gatewaySummaries(t, results...))
				store := &saveCounter{Exchange: ex}
				ex.Accounts = accounts.MustNewAccounts(store)
				// The refreshes open subaccounts, recycle one of them, then the rest, so they run in order
				for i := range results {
					t.Run("refresh "+strconv.Itoa(i+1), func(t *testing.T) {
						saves := store.saves.Load()
						_, err := ex.UpdateAccountBalances(t.Context(), a)
						require.NoErrorf(t, err, "UpdateAccountBalances must not error for %s refresh %d", a, i+1)
						assert.Equalf(t, saves+1, store.saves.Load(), "UpdateAccountBalances should store both perpetual assets' balances in one save for %s refresh %d", a, i+1)
					})
				}
			})
		}
	})

	t.Run("stores both perpetual assets' balances with one of them enabled", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			enabled, disabled asset.Item
			want              map[currency.Code]float64
		}{
			{asset.CoinMarginedFutures, asset.USDCMarginedFutures, map[currency.Code]float64{currency.USDC: 25}},
			{asset.USDCMarginedFutures, asset.CoinMarginedFutures, map[currency.Code]float64{currency.BTC: 2}},
		} {
			t.Run(tc.enabled.String(), func(t *testing.T) {
				t.Parallel()
				ex := newTestServerExchange(t, gatewaySummaries(t, plainSummaries))
				require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(tc.enabled, true), "SetAssetEnabled must not error")
				require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(tc.disabled, false), "SetAssetEnabled must not error")
				_, err := ex.UpdateAccountBalances(t.Context(), tc.enabled)
				require.NoErrorf(t, err, "UpdateAccountBalances must not error for %s", tc.enabled)
				balances, err := ex.GetCachedCurrencyBalances(t.Context(), tc.disabled)
				require.NoErrorf(t, err, "GetCachedCurrencyBalances must not error for %s", tc.disabled)
				got := make(map[currency.Code]float64, len(balances))
				for c, b := range balances {
					got[c] = b.Total
				}
				assert.Equalf(t, tc.want, got, "a %s refresh should store the disabled %s balances", tc.enabled, tc.disabled)
			})
		}
	})

	t.Run("stores and clears both perpetual assets' balances in the caller's sub-account scope", func(t *testing.T) {
		t.Parallel()
		results := []string{
			`{"summaries":[{"currency":"BTC","balance":2,"available_withdrawal_funds":2},{"currency":"USDC","balance":100,"available_withdrawal_funds":100}],"isolated_account_summaries":[{"id":5,"summaries":[{"currency":"USDC","balance":20,"available_withdrawal_funds":0}]}]}`,
			`{"summaries":[{"currency":"BTC","balance":2,"available_withdrawal_funds":2},{"currency":"USDC","balance":120,"available_withdrawal_funds":120}],"isolated_account_summaries":[]}`,
		}
		for _, a := range []asset.Item{asset.CoinMarginedFutures, asset.USDCMarginedFutures} {
			t.Run(a.String(), func(t *testing.T) {
				t.Parallel()
				ex := newTestServerExchange(t, gatewaySummaries(t, results...))
				ctx := accounts.DeploySubAccountOverrideToContext(t.Context(), "desk-b")
				for i := range results {
					_, err := ex.UpdateAccountBalances(ctx, a)
					require.NoErrorf(t, err, "UpdateAccountBalances must not error for %s refresh %d", a, i+1)
				}
				for stored, want := range map[asset.Item]map[currency.Code]float64{
					asset.CoinMarginedFutures: {currency.BTC: 2},
					asset.USDCMarginedFutures: {currency.USDC: 120},
				} {
					t.Run(stored.String(), func(t *testing.T) {
						t.Parallel()
						balances, err := ex.GetCachedCurrencyBalances(ctx, stored)
						require.NoErrorf(t, err, "GetCachedCurrencyBalances must not error for %s in the caller's scope", stored)
						got := make(map[currency.Code]float64, len(balances))
						for c, b := range balances {
							got[c] = b.Total
						}
						assert.Equalf(t, want, got, "%s refreshes should store the %s balances in the caller's scope, the recycled subaccount cleared", a, stored)
						_, err = ex.GetCachedSubAccounts(t.Context(), stored)
						assert.ErrorIsf(t, err, accounts.ErrNoSubAccounts, "%s refreshes should store no %s balances outside the caller's scope", a, stored)
					})
				}
			})
		}
	})

	t.Run("stores both perpetual assets' balances from a refresh over the gateway's websocket", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock gateway websocket answers the refresh")
		}
		for _, a := range []asset.Item{asset.CoinMarginedFutures, asset.USDCMarginedFutures} {
			t.Run(a.String(), func(t *testing.T) {
				t.Parallel()
				ex, venue := newDerivativesWebsocketTestExchange(t)
				require.True(t, ex.derivativesOverWebsocket(t.Context(), true), "the gateway's authenticated websocket must carry the refresh")
				venue.override("private/get_account_summaries", []byte(`{"result":{"summaries":[{"currency":"BTC","balance":2,"available_withdrawal_funds":2},{"currency":"USDC","balance":25,"available_withdrawal_funds":25}],"isolated_account_summaries":[{"id":5,"summaries":[{"currency":"BTC","balance":0.5,"available_withdrawal_funds":0}]}]}}`))
				_, err := ex.UpdateAccountBalances(t.Context(), a)
				require.NoErrorf(t, err, "UpdateAccountBalances must not error for %s", a)
				require.Lenf(t, venue.requestsFor("private/get_account_summaries"), 1, "UpdateAccountBalances must ask the gateway's websocket for the account summaries once for %s", a)
				for stored, want := range map[asset.Item]map[string]map[currency.Code]float64{
					asset.CoinMarginedFutures: {"": {currency.BTC: 2}, "5": {currency.BTC: 0.5}},
					asset.USDCMarginedFutures: {"": {currency.USDC: 25}},
				} {
					t.Run(stored.String(), func(t *testing.T) {
						t.Parallel()
						cached, err := ex.GetCachedSubAccounts(t.Context(), stored)
						require.NoErrorf(t, err, "GetCachedSubAccounts must not error for %s", stored)
						got := make(map[string]map[currency.Code]float64, len(cached))
						for _, s := range cached {
							got[s.ID] = make(map[currency.Code]float64, len(s.Balances))
							for c, b := range s.Balances {
								got[s.ID][c] = b.Total
							}
						}
						assert.Equalf(t, want, got, "a %s refresh over the websocket should store the %s balances", a, stored)
					})
				}
			})
		}
	})

	t.Run("returns a failed save's error", func(t *testing.T) {
		t.Parallel()
		for _, a := range []asset.Item{asset.CoinMarginedFutures, asset.USDCMarginedFutures} {
			t.Run(a.String()+" without a store", func(t *testing.T) {
				t.Parallel()
				ex := newTestServerExchange(t, gatewaySummaries(t, plainSummaries))
				ex.Accounts = nil
				subAccounts, err := ex.UpdateAccountBalances(t.Context(), a)
				assert.ErrorIsf(t, err, common.ErrNilPointer, "UpdateAccountBalances should return the error of a save that fails for %s", a)
				require.Lenf(t, subAccounts, 1, "UpdateAccountBalances must return the %s main account with the error", a)
				assert.Equalf(t, a, subAccounts[0].AssetType, "UpdateAccountBalances should return the %s balances with the error", a)
			})
			t.Run(a.String()+" with a store whose exchange has no credentials", func(t *testing.T) {
				t.Parallel()
				ex := newTestServerExchange(t, gatewaySummaries(t, plainSummaries))
				ex.Accounts = accounts.MustNewAccounts(new(Exchange))
				subAccounts, err := ex.UpdateAccountBalances(t.Context(), a)
				assert.ErrorIsf(t, err, exchange.ErrCredentialsAreEmpty, "UpdateAccountBalances should return the store's refusal for %s", a)
				require.Lenf(t, subAccounts, 1, "UpdateAccountBalances must return the %s main account with the error", a)
				assert.Equalf(t, a, subAccounts[0].AssetType, "UpdateAccountBalances should return the %s balances with the error", a)
			})
			t.Run(a.String()+" with a newer stored balance", func(t *testing.T) {
				t.Parallel()
				ex := newTestServerExchange(t, gatewaySummaries(t, plainSummaries))
				newer := accounts.NewSubAccount(asset.CoinMarginedFutures, "")
				newer.Balances.Set(currency.BTC, accounts.Balance{Total: 1, UpdatedAt: time.Now().Add(time.Hour)})
				require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{newer}, true), "Save must not error")
				subAccounts, err := ex.UpdateAccountBalances(t.Context(), a)
				assert.ErrorContainsf(t, err, "out of sequence", "UpdateAccountBalances should return the store's refusal of an older balance for %s", a)
				require.Lenf(t, subAccounts, 1, "UpdateAccountBalances must return the %s main account with the error", a)
				assert.Equalf(t, a, subAccounts[0].AssetType, "UpdateAccountBalances should return the %s balances with the error", a)
				balances, err := ex.GetCachedCurrencyBalances(t.Context(), asset.USDCMarginedFutures)
				require.NoErrorf(t, err, "GetCachedCurrencyBalances must not error after a %s refresh", a)
				assert.Equalf(t, 25.0, balances[currency.USDC].Total, "UpdateAccountBalances should store the rest of a %s refresh", a)
			})
		}
	})

	t.Run("returns every page's balances", func(t *testing.T) {
		t.Parallel()
		account := func(code, available, hold string) string {
			return `{"uuid":"` + code + `-wallet","currency":"` + code + `","available_balance":{"value":"` + available + `","currency":"` + code + `"},"hold":{"value":"` + hold + `","currency":"` + code + `"},"type":"ACCOUNT_TYPE_CRYPTO","platform":"ACCOUNT_PLATFORM_CONSUMER"}`
		}
		var cursors []string
		var mu sync.Mutex
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cursor := r.URL.Query().Get("cursor")
			mu.Lock()
			cursors = append(cursors, cursor)
			mu.Unlock()
			body := `{"accounts":[` + account("BTC", "1", "0.5") + `,` + account("ETH", "2", "0") + `],"has_next":true,"cursor":"page-2"}`
			if cursor == "page-2" {
				// The last page can still name a cursor, even its own, which has_next false leaves unused, and an account's
				// whole balance can be held, as by its open orders
				body = `{"accounts":[` + account("USDC", "0", "25") + `],"has_next":false,"cursor":"page-2"}`
			}
			_, err := w.Write([]byte(body))
			assert.NoError(t, err, "writing the response should not error")
		}))
		subAccounts, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		require.Len(t, subAccounts, 1, "UpdateAccountBalances must return the spot sub-account")
		got := make(accounts.CurrencyBalances, len(subAccounts[0].Balances))
		for c, b := range subAccounts[0].Balances {
			// The store stamps each balance it saves
			b.UpdatedAt = time.Time{}
			got[c] = b
		}
		assert.Equal(t, accounts.CurrencyBalances{
			currency.BTC:  {Currency: currency.BTC, Total: 1.5, Hold: 0.5, Free: 1, AvailableWithoutBorrow: 1},
			currency.ETH:  {Currency: currency.ETH, Total: 2, Free: 2, AvailableWithoutBorrow: 2},
			currency.USDC: {Currency: currency.USDC, Total: 25, Hold: 25},
		}, got, "UpdateAccountBalances should return every page's balances")
		assert.Equal(t, []string{"", "page-2"}, cursors, "UpdateAccountBalances should page by the cursor")
	})

	t.Run("reports each account's available balance as free without borrowing", func(t *testing.T) {
		t.Parallel()
		account := func(code, available, hold, accountType, platform string) string {
			body := `{"uuid":"` + code + `-` + platform + `","currency":"` + code + `","available_balance":{"value":"` + available + `","currency":"` + code + `"},"hold":{"value":"` + hold + `","currency":"` + code + `"},"type":"` + accountType + `"`
			if platform != "" {
				body += `,"platform":"` + platform + `"`
			}
			return body + `}`
		}
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Held and unheld spot and US derivatives accounts of several types and platforms, over two pages
			body := `{"accounts":[` + strings.Join([]string{
				account("BTC", "0.00123456", "1", AccountTypeCrypto, AccountPlatformConsumer),
				account("USD", "100", "5", AccountTypeFiat, AccountPlatformConsumer),
				account("EUR", "40.25", "0", AccountTypeFiat, AccountPlatformConsumer),
				account("USDC", "7.125", "0", "ACCOUNT_TYPE_UNSPECIFIED", ""),
				account("ETH", "2", "0.25", AccountTypeCrypto, AccountPlatformCFMConsumer),
				account("USD", "250.75", "10", AccountTypeFiat, AccountPlatformCFMConsumer),
			}, ",") + `],"has_next":true,"cursor":"page-2"}`
			if r.URL.Query().Get("cursor") == "page-2" {
				body = `{"accounts":[` + account("SOL", "3.123456789", "0", AccountTypeCrypto, AccountPlatformUnspecified) + `,` + account("BTC", "0.5", "0", AccountTypeCrypto, AccountPlatformCFMConsumer) + `],"has_next":false}`
			}
			_, err := w.Write([]byte(body))
			assert.NoError(t, err, "writing the response should not error")
		}))
		availableWithoutBorrow := func(subAccounts accounts.SubAccounts) map[currency.Code]float64 {
			got := make(map[currency.Code]float64)
			for _, s := range subAccounts {
				for c, b := range s.Balances {
					got[c] = b.AvailableWithoutBorrow
				}
			}
			return got
		}
		for _, tc := range []struct {
			asset asset.Item
			want  map[currency.Code]float64
		}{
			{asset.Spot, map[currency.Code]float64{currency.BTC: 0.00123456, currency.USD: 100, currency.EUR: 40.25, currency.USDC: 7.125, currency.SOL: 3.123456789}},
			{asset.Futures, map[currency.Code]float64{currency.ETH: 2, currency.USD: 250.75, currency.BTC: 0.5}},
		} {
			t.Run(tc.asset.String(), func(t *testing.T) {
				t.Parallel()
				subAccounts, err := ex.UpdateAccountBalances(t.Context(), tc.asset)
				require.NoErrorf(t, err, "UpdateAccountBalances must not error for %s", tc.asset)
				require.Lenf(t, subAccounts, 1, "UpdateAccountBalances must return the %s sub-account", tc.asset)
				assert.Equalf(t, tc.want, availableWithoutBorrow(subAccounts), "UpdateAccountBalances should report each %s account's available balance as free without borrowing", tc.asset)
				stored, err := ex.GetCachedSubAccounts(t.Context(), tc.asset)
				require.NoErrorf(t, err, "GetCachedSubAccounts must not error for %s", tc.asset)
				assert.Equalf(t, tc.want, availableWithoutBorrow(stored), "UpdateAccountBalances should store each %s account's available balance as free without borrowing", tc.asset)
			})
		}
	})

	t.Run("returns a failed accounts page", func(t *testing.T) {
		t.Parallel()
		var cursors []string
		var mu sync.Mutex
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cursor := r.URL.Query().Get("cursor")
			mu.Lock()
			cursors = append(cursors, cursor)
			mu.Unlock()
			if cursor == "page-2" {
				http.Error(w, `{"error":"INTERNAL","error_details":"internal error","message":"internal error"}`, http.StatusInternalServerError)
				return
			}
			_, err := w.Write([]byte(`{"accounts":[{"uuid":"BTC-wallet","currency":"BTC","available_balance":{"value":"1","currency":"BTC"},"hold":{"value":"0","currency":"BTC"},"type":"ACCOUNT_TYPE_CRYPTO","platform":"ACCOUNT_PLATFORM_CONSUMER"}],"has_next":true,"cursor":"page-2"}`))
			assert.NoError(t, err, "writing the response should not error")
		}))
		subAccounts, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "UpdateAccountBalances must return the failed page's refusal")
		assert.Equal(t, &APIError{ErrorType: "INTERNAL", Message: "internal error", ErrorDetails: "internal error"}, apiErr, "UpdateAccountBalances should return the refusal Coinbase sent")
		assert.Nil(t, subAccounts, "UpdateAccountBalances should return no balances when a page fails")
		assert.Equal(t, []string{"", "page-2"}, cursors, "UpdateAccountBalances should ask for the failed page once and stop")
		_, err = ex.GetCachedCurrencyBalances(t.Context(), asset.Spot)
		assert.ErrorIs(t, err, accounts.ErrNoBalances, "UpdateAccountBalances should store no balances from a list it could not finish")
	})

	t.Run("returns the gateway's refusal", func(t *testing.T) {
		t.Parallel()
		ex, sent := newDerivativesMethodServer(t, func(receivedJSONRPC) string {
			return `{"jsonrpc":"2.0","error":{"code":11051,"message":"system_maintenance"}}`
		})
		subAccounts, err := ex.UpdateAccountBalances(t.Context(), asset.USDCMarginedFutures)
		var derivativesErr *DerivativesError
		require.ErrorAs(t, err, &derivativesErr, "UpdateAccountBalances must return the gateway's refusal")
		assert.Equal(t, int64(11051), derivativesErr.Code, "UpdateAccountBalances should return the gateway's error code")
		assert.Nil(t, subAccounts, "UpdateAccountBalances should return no balances the gateway refused")
		requests := sent()
		require.Len(t, requests, 1, "UpdateAccountBalances must ask for the account summaries once")
		assert.Equal(t, "private/get_account_summaries", requests[0].Method, "UpdateAccountBalances should ask for the account summaries")
		_, err = ex.GetCachedCurrencyBalances(t.Context(), asset.USDCMarginedFutures)
		assert.ErrorIs(t, err, accounts.ErrNoBalances, "UpdateAccountBalances should store no balances the gateway refused")
	})
}

func TestDerivativesSubAccounts(t *testing.T) {
	t.Parallel()
	summary := func(c currency.Code, balance, withdrawable float64) DerivativesAccountSummary {
		return DerivativesAccountSummary{Currency: c, Balance: balance, AvailableWithdrawalFunds: withdrawable}
	}
	subAccount := func(a asset.Item, id string, balances ...accounts.Balance) *accounts.SubAccount {
		s := accounts.NewSubAccount(a, id)
		for _, b := range balances {
			s.Balances.Set(b.Currency, b)
		}
		return s
	}
	resp := &DerivativesAccountSummariesResponse{
		Summaries: []DerivativesAccountSummary{summary(currency.BTC, 2, 1.5), summary(currency.ETH, 3, 3), summary(currency.USDC, 1000, 900), summary(currency.USDT, 7, 7)},
		IsolatedAccountSummaries: []DerivativesIsolatedAccountSummaries{
			{ID: 14, Summaries: []DerivativesAccountSummary{summary(currency.BTC, 0.1, 0), summary(currency.USDC, 0, 0)}},
			{ID: 3, Summaries: []DerivativesAccountSummary{summary(currency.USDC, 100, 0)}},
			{ID: 11, Summaries: []DerivativesAccountSummary{summary(currency.USDC, 20, 0), summary(currency.ETH, 1, 0.5), summary(currency.USDT, 3, 3), summary(currency.BTC, 0.2, 0)}},
			{ID: 5, Summaries: []DerivativesAccountSummary{summary(currency.BTC, 0.5, 0.25)}},
			{ID: 7},
			{ID: 13, Summaries: []DerivativesAccountSummary{summary(currency.USDT, 4, 0)}},
			{ID: 15, Summaries: []DerivativesAccountSummary{summary(currency.USDT, 4, 0)}},
		},
	}
	for _, tc := range []struct {
		asset asset.Item
		want  accounts.SubAccounts
	}{
		{asset.CoinMarginedFutures, accounts.SubAccounts{
			subAccount(asset.CoinMarginedFutures, "", accounts.Balance{Currency: currency.BTC, Total: 2, Hold: 0.5, Free: 1.5}, accounts.Balance{Currency: currency.ETH, Total: 3, Free: 3}),
			subAccount(asset.CoinMarginedFutures, "14", accounts.Balance{Currency: currency.BTC, Total: 0.1, Hold: 0.1}),
			subAccount(asset.CoinMarginedFutures, "11", accounts.Balance{Currency: currency.ETH, Total: 1, Hold: 0.5, Free: 0.5}, accounts.Balance{Currency: currency.BTC, Total: 0.2, Hold: 0.2}),
			subAccount(asset.CoinMarginedFutures, "5", accounts.Balance{Currency: currency.BTC, Total: 0.5, Hold: 0.25, Free: 0.25}),
		}},
		{asset.USDCMarginedFutures, accounts.SubAccounts{
			subAccount(asset.USDCMarginedFutures, "", accounts.Balance{Currency: currency.USDC, Total: 1000, Hold: 100, Free: 900}, accounts.Balance{Currency: currency.USDT, Total: 7, Free: 7}),
			subAccount(asset.USDCMarginedFutures, "14", accounts.Balance{Currency: currency.USDC}),
			subAccount(asset.USDCMarginedFutures, "3", accounts.Balance{Currency: currency.USDC, Total: 100, Hold: 100}),
			subAccount(asset.USDCMarginedFutures, "11", accounts.Balance{Currency: currency.USDC, Total: 20, Hold: 20}, accounts.Balance{Currency: currency.USDT, Total: 3, Free: 3}),
			subAccount(asset.USDCMarginedFutures, "13", accounts.Balance{Currency: currency.USDT, Total: 4, Hold: 4}),
			subAccount(asset.USDCMarginedFutures, "15", accounts.Balance{Currency: currency.USDT, Total: 4, Hold: 4}),
		}},
	} {
		t.Run(tc.asset.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.want, derivativesSubAccounts(tc.asset, resp), "derivativesSubAccounts should return the main account, then each isolated margin subaccount with a summary in a %s currency in the answer's order", tc.asset)
		})
	}
	t.Run("returns the main account when it holds none of the asset's currencies", func(t *testing.T) {
		t.Parallel()
		empty := &DerivativesAccountSummariesResponse{Summaries: []DerivativesAccountSummary{summary(currency.USDC, 1, 1)}}
		assert.Equal(t, accounts.SubAccounts{subAccount(asset.CoinMarginedFutures, "")}, derivativesSubAccounts(asset.CoinMarginedFutures, empty), "derivativesSubAccounts should return the main account without balances")
	})
}

func TestRecycledSubAccounts(t *testing.T) {
	t.Parallel()
	subAccount := func(a asset.Item, id string) *accounts.SubAccount {
		s := accounts.NewSubAccount(a, id)
		s.Balances.Set(currency.USDC, accounts.Balance{Total: 100, Free: 100})
		return s
	}
	latest := accounts.SubAccounts{subAccount(asset.USDCMarginedFutures, ""), subAccount(asset.USDCMarginedFutures, "11"), subAccount(asset.USDCMarginedFutures, "12")}
	t.Run("before any balances are stored", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, http.NotFoundHandler())
		assert.Nil(t, ex.recycledSubAccounts(t.Context(), asset.USDCMarginedFutures, latest), "recycledSubAccounts should return nothing before any balances are stored")
	})

	ex := newTestServerExchange(t, http.NotFoundHandler())
	require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{
		subAccount(asset.USDCMarginedFutures, ""),
		subAccount(asset.USDCMarginedFutures, "3"),
		subAccount(asset.USDCMarginedFutures, "5"),
		subAccount(asset.USDCMarginedFutures, "11"),
		subAccount(asset.CoinMarginedFutures, "7"),
	}, true), "Save must not error")
	t.Run("with some left out of the latest", func(t *testing.T) {
		t.Parallel()
		assert.ElementsMatch(t, accounts.SubAccounts{accounts.NewSubAccount(asset.USDCMarginedFutures, "3"), accounts.NewSubAccount(asset.USDCMarginedFutures, "5")}, ex.recycledSubAccounts(t.Context(), asset.USDCMarginedFutures, latest),
			"recycledSubAccounts should return an empty sub-account for each of the asset's stored sub-accounts the latest leave out")
	})
	t.Run("with every one among the latest", func(t *testing.T) {
		t.Parallel()
		assert.Empty(t, ex.recycledSubAccounts(t.Context(), asset.CoinMarginedFutures, accounts.SubAccounts{subAccount(asset.CoinMarginedFutures, "7")}), "recycledSubAccounts should return nothing when the latest hold every sub-account stored")
	})
	t.Run("without any latest ones", func(t *testing.T) {
		t.Parallel()
		stored := make([]string, 0, 4)
		for _, s := range ex.recycledSubAccounts(t.Context(), asset.USDCMarginedFutures, nil) {
			stored = append(stored, s.ID)
		}
		assert.ElementsMatch(t, []string{"", "3", "5", "11"}, stored, "recycledSubAccounts should return every sub-account stored for the asset, the main one too")
	})
}

func TestSetDerivativesBalances(t *testing.T) {
	t.Parallel()
	summaries := []DerivativesAccountSummary{
		{Currency: currency.USDC, Balance: 1000, AvailableWithdrawalFunds: 900},
		{Currency: currency.BTC, Balance: 2, AvailableWithdrawalFunds: 1.5},
		// Funds that can be withdrawn beyond the balance hold nothing, not a negative amount
		{Currency: currency.USDT, Balance: 5, AvailableWithdrawalFunds: 7},
	}
	for a, exp := range map[asset.Item]accounts.CurrencyBalances{
		asset.USDCMarginedFutures: {currency.USDC: {Currency: currency.USDC, Total: 1000, Hold: 100, Free: 900}, currency.USDT: {Currency: currency.USDT, Total: 5, Free: 7}},
		asset.CoinMarginedFutures: {currency.BTC: {Currency: currency.BTC, Total: 2, Hold: 0.5, Free: 1.5}},
	} {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			subAccount := accounts.NewSubAccount(a, "")
			assert.Truef(t, setDerivativesBalances(subAccount, summaries), "setDerivativesBalances should report that it set %s balances", a)
			assert.Equalf(t, exp, subAccount.Balances, "setDerivativesBalances should set the balances of the currencies %s reports", a)
		})
	}
	t.Run("without a summary in the asset's currencies", func(t *testing.T) {
		t.Parallel()
		subAccount := accounts.NewSubAccount(asset.CoinMarginedFutures, "")
		subAccount.Balances.Set(currency.ETH, accounts.Balance{Total: 1, Free: 1})
		held := maps.Clone(subAccount.Balances)
		assert.False(t, setDerivativesBalances(subAccount, summaries[:1]), "setDerivativesBalances should report that it set nothing, whatever the sub-account holds")
		assert.Equal(t, held, subAccount.Balances, "setDerivativesBalances should set no balance the asset does not report")
	})
}

func TestDerivativesBalanceAsset(t *testing.T) {
	t.Parallel()
	for c, exp := range map[currency.Code]asset.Item{
		currency.BTC:  asset.CoinMarginedFutures,
		currency.ETH:  asset.CoinMarginedFutures,
		currency.USDC: asset.USDCMarginedFutures,
		currency.USDT: asset.USDCMarginedFutures,
		currency.SOL:  asset.USDCMarginedFutures,
	} {
		t.Run(c.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, derivativesBalanceAsset(c), "derivativesBalanceAsset should report %s balances under %s", c, exp)
		})
	}
}

func TestAccountAsset(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		acct Account
		exp  asset.Item
	}{
		{"consumer", Account{Platform: AccountPlatformConsumer}, asset.Spot},
		{"no platform", Account{}, asset.Spot},
		{"unspecified platform", Account{Platform: AccountPlatformUnspecified}, asset.Spot},
		{"CFM consumer", Account{Platform: AccountPlatformCFMConsumer}, asset.Futures},
		{"INTX", Account{Platform: AccountPlatformINTX}, asset.Empty},
		{"consumer vault", Account{Platform: AccountPlatformConsumer, Type: AccountTypeVault}, asset.Empty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, accountAsset(&tc.acct), "accountAsset should return %s for %+v", tc.exp, tc.acct)
		})
	}
}

func TestValidateAPICredentials(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
	assert.NoError(t, ex.ValidateAPICredentials(t.Context(), asset.Spot), "ValidateAPICredentials should not error")
}

func TestGetAccountFundingHistory(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
	history, err := ex.GetAccountFundingHistory(t.Context())
	require.NoError(t, err, "GetAccountFundingHistory must not error")
	for i := range history {
		assert.Containsf(t, []string{depositTransferType, withdrawalTransferType}, history[i].TransferType, "GetAccountFundingHistory should return only deposits and withdrawals, got %s", history[i].TransferType)
	}
	if !mockTests || ex.HTTPRecording {
		return
	}
	require.NotEmpty(t, history, "GetAccountFundingHistory must return the recorded send")
	assert.Equal(t, exchange.FundingHistory{
		ExchangeName:    ex.Name,
		Status:          "completed",
		TransferID:      testAppTransactionID,
		Timestamp:       history[0].Timestamp,
		Currency:        "BTC",
		Amount:          0.00100000,
		TransferType:    withdrawalTransferType,
		CryptoToAddress: history[0].CryptoToAddress,
		CryptoTxID:      history[0].CryptoTxID,
		CryptoChain:     history[0].CryptoChain,
		Fee:             history[0].Fee,
	}, history[0], "GetAccountFundingHistory should return the recorded send as a withdrawal")
}

func TestGetWithdrawalsHistory(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
	withdrawals, err := ex.GetWithdrawalsHistory(t.Context(), currency.BTC, asset.Spot)
	require.NoError(t, err, "GetWithdrawalsHistory must not error")
	for i := range withdrawals {
		assert.Equal(t, withdrawalTransferType, withdrawals[i].TransferType, "GetWithdrawalsHistory should return only withdrawals")
		assert.Equal(t, "BTC", withdrawals[i].Currency, "GetWithdrawalsHistory should return only the currency's withdrawals")
	}
	if mockTests {
		if !ex.HTTPRecording {
			assert.NotEmpty(t, withdrawals, "GetWithdrawalsHistory should return the recorded send")
		}
		none, err := ex.GetWithdrawalsHistory(t.Context(), currency.ETH, asset.Spot)
		require.NoError(t, err, "GetWithdrawalsHistory must not error for a currency without accounts")
		if !ex.HTTPRecording {
			assert.Empty(t, none, "GetWithdrawalsHistory should return nothing for a currency without accounts")
		}
	}
}

func TestFundingTransferType(t *testing.T) {
	t.Parallel()
	for transactionType, exp := range map[string]string{
		AppTransactionTypeReceive:        depositTransferType,
		AppTransactionTypeFiatDeposit:    depositTransferType,
		AppTransactionTypeSend:           withdrawalTransferType,
		AppTransactionTypeFiatWithdrawal: withdrawalTransferType,
	} {
		t.Run(subtestName(transactionType), func(t *testing.T) {
			t.Parallel()
			got, ok := fundingTransferType(&AppTransactionResponse{Type: transactionType})
			require.Truef(t, ok, "fundingTransferType must report %s as a funding transfer", transactionType)
			assert.Equalf(t, exp, got, "fundingTransferType should return %s for %s", exp, transactionType)
		})
	}
	for _, transactionType := range []string{AppTransactionTypeAdvancedTradeFill, AppTransactionTypeTransfer, AppTransactionTypeBuy, ""} {
		t.Run(subtestName(transactionType), func(t *testing.T) {
			t.Parallel()
			_, ok := fundingTransferType(&AppTransactionResponse{Type: transactionType})
			assert.Falsef(t, ok, "fundingTransferType should not report %q as a funding transfer", transactionType)
		})
	}
}

func TestFundingHistory(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.Name = t.Name()
	created := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	got := ex.fundingHistory(&AppTransactionResponse{
		ID:          "tx",
		Status:      AppTransactionStatusCompleted,
		Amount:      AppMoney{Amount: -0.25, Currency: currency.ETH},
		Description: "sent",
		CreatedAt:   created,
		Network:     &AppTransactionNetwork{Hash: "0xhash", Name: "ethereum", TransactionFee: &AppMoney{Amount: 0.001, Currency: currency.ETH}},
		To:          &AppTransactionParty{Address: "0xto"},
		From:        &AppTransactionParty{Address: "0xfrom"},
	}, withdrawalTransferType)
	assert.Equal(t, exchange.FundingHistory{
		ExchangeName:      ex.Name,
		Status:            AppTransactionStatusCompleted,
		TransferID:        "tx",
		Description:       "sent",
		Timestamp:         created,
		Currency:          "ETH",
		Amount:            0.25,
		Fee:               0.001,
		TransferType:      withdrawalTransferType,
		CryptoToAddress:   "0xto",
		CryptoFromAddress: "0xfrom",
		CryptoTxID:        "0xhash",
		CryptoChain:       "ethereum",
	}, got, "fundingHistory should convert a send, its amount unsigned and its network's name as its chain")
	got = ex.fundingHistory(&AppTransactionResponse{Network: &AppTransactionNetwork{NetworkName: "bitcoin", Name: "ignored"}}, depositTransferType)
	assert.Equal(t, "bitcoin", got.CryptoChain, "fundingHistory should prefer the network name Coinbase documents")
}

func TestGetAccountFundingHistoryCreditedSend(t *testing.T) {
	t.Parallel()
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body string
		switch r.URL.Path {
		case "/v2/accounts":
			body = `{"pagination":{"limit":100,"order":"desc"},"data":[{"id":"btc-account","name":"BTC Wallet","primary":true,"type":"wallet","currency":{"code":"BTC","name":"Bitcoin"},"balance":{"amount":"0.4","currency":"BTC"}}]}`
		case "/v2/accounts/btc-account/transactions":
			// send was Coinbase's type for crypto received too before it was restricted to sends; a credit's amount is
			// positive
			body = `{"pagination":{"limit":100,"order":"desc"},"data":[` +
				`{"id":"credit","type":"send","status":"completed","amount":{"amount":"0.50000000","currency":"BTC"},"created_at":"2016-03-11T13:13:35-07:00","resource":"transaction","network":{"status":"confirmed","name":"bitcoin"},"from":{"resource":"bitcoin_network"}},` +
				`{"id":"debit","type":"send","status":"completed","amount":{"amount":"-0.10000000","currency":"BTC"},"created_at":"2016-03-12T13:13:35-07:00","resource":"transaction","network":{"status":"off_blockchain","name":"bitcoin"},"to":{"resource":"bitcoin_address","address":"1AUJ8z5RuHRTqD1eikyfUUetzGmdWLGkpT"}}]}`
		default:
			http.NotFound(w, r)
			return
		}
		_, err := w.Write([]byte(body))
		assert.NoError(t, err, "writing the response should not error")
	}))
	history, err := ex.GetAccountFundingHistory(t.Context())
	require.NoError(t, err, "GetAccountFundingHistory must not error")
	require.Len(t, history, 2, "GetAccountFundingHistory must return both sends")
	assert.Equal(t, depositTransferType, history[0].TransferType, "GetAccountFundingHistory should report a send that credited the account as a deposit")
	assert.Equal(t, withdrawalTransferType, history[1].TransferType, "GetAccountFundingHistory should report a send that debited the account as a withdrawal")
	withdrawals, err := ex.GetWithdrawalsHistory(t.Context(), currency.BTC, asset.Spot)
	require.NoError(t, err, "GetWithdrawalsHistory must not error")
	require.Len(t, withdrawals, 1, "GetWithdrawalsHistory must return the debit alone")
	assert.Equal(t, "debit", withdrawals[0].TransferID, "GetWithdrawalsHistory should return the send that debited the account")
}

func TestAppPages(t *testing.T) {
	t.Parallel()
	pages := map[string]*AppListResponse[AppAccountResponse]{
		"":  {Data: []AppAccountResponse{{ID: "a"}, {ID: "b"}}, Pagination: AppPagination{NextURI: "/v2/accounts?starting_after=b"}},
		"b": {Data: []AppAccountResponse{{ID: "c"}}, Pagination: AppPagination{NextURI: "/v2/accounts?starting_after=c", NextStartingAfter: "c"}},
		"c": {Data: []AppAccountResponse{{ID: "d"}}},
	}
	var requested []string
	list := func(page *AppPageRequest) (*AppListResponse[AppAccountResponse], error) {
		assert.Equal(t, uint64(appMaximumPageLimit), page.Limit, "appPages should ask for full pages")
		requested = append(requested, page.StartingAfter)
		require.LessOrEqual(t, len(requested), len(pages), "appPages must not ask for more pages than the list has")
		return pages[page.StartingAfter], nil
	}
	id := func(a *AppAccountResponse) string { return a.ID }
	var visited []string
	require.NoError(t, appPages(list, id, func(a *AppAccountResponse) bool {
		visited = append(visited, a.ID)
		return false
	}), "appPages must not error")
	assert.Equal(t, []string{"a", "b", "c", "d"}, visited, "appPages should visit every record of every page")
	assert.Equal(t, []string{"", "b", "c"}, requested, "appPages should page after the last record, or the cursor sent")

	requested, visited = nil, nil
	require.NoError(t, appPages(list, id, func(a *AppAccountResponse) bool {
		visited = append(visited, a.ID)
		return a.ID == "b"
	}), "appPages must not error when stopped")
	assert.Equal(t, []string{"a", "b"}, visited, "appPages should stop once visit has what it needs")
	assert.Equal(t, []string{""}, requested, "appPages should not request another page once stopped")

	var asked int
	err := appPages(func(page *AppPageRequest) (*AppListResponse[AppAccountResponse], error) {
		asked++
		require.LessOrEqual(t, asked, 3, "appPages must stop a list that does not advance")
		next := "x"
		if page.StartingAfter != "" {
			next = page.StartingAfter
		}
		return &AppListResponse[AppAccountResponse]{Data: []AppAccountResponse{{ID: "x"}}, Pagination: AppPagination{NextURI: "/next", NextStartingAfter: next}}, nil
	}, id, func(*AppAccountResponse) bool { return false })
	assert.ErrorIs(t, err, errListPagingStalled, "appPages should error when a page does not advance")
	asked = 0
	err = appPages(func(page *AppPageRequest) (*AppListResponse[AppAccountResponse], error) {
		asked++
		require.LessOrEqual(t, asked, 4, "appPages must stop a list whose pages cycle")
		next := "x"
		if page.StartingAfter == "x" {
			next = "y"
		}
		return &AppListResponse[AppAccountResponse]{Data: []AppAccountResponse{{ID: next}}, Pagination: AppPagination{NextURI: "/next", NextStartingAfter: next}}, nil
	}, id, func(*AppAccountResponse) bool { return false })
	assert.ErrorIs(t, err, errListPagingStalled, "appPages should error when its pages cycle")
	var listed int
	assert.ErrorIs(t, appPages(func(*AppPageRequest) (*AppListResponse[AppAccountResponse], error) {
		listed++
		require.Equal(t, 1, listed, "appPages must not list again after a list error")
		return nil, errTestJWT
	}, id, func(*AppAccountResponse) bool { return false }), errTestJWT, "appPages should return a list error")

	t.Run("returns a later page's list error", func(t *testing.T) {
		t.Parallel()
		var requested, visited []string
		err := appPages(func(page *AppPageRequest) (*AppListResponse[AppAccountResponse], error) {
			requested = append(requested, page.StartingAfter)
			require.LessOrEqual(t, len(requested), 2, "appPages must not list again after a list error")
			if page.StartingAfter == "" {
				return &AppListResponse[AppAccountResponse]{Data: []AppAccountResponse{{ID: "a"}}, Pagination: AppPagination{NextURI: "/v2/accounts?starting_after=a"}}, nil
			}
			return nil, errTestJWT
		}, id, func(a *AppAccountResponse) bool {
			visited = append(visited, a.ID)
			return false
		})
		assert.ErrorIs(t, err, errTestJWT, "appPages should return a later page's list error")
		assert.Equal(t, []string{"", "a"}, requested, "appPages should list the next page after the first")
		assert.Equal(t, []string{"a"}, visited, "appPages should visit the first page's records before the error")
	})
	// Coinbase leaves out the records an API key cannot see, so only an empty next URI ends a list
	for _, tc := range []struct {
		name      string
		pages     []AppListResponse[AppAccountResponse]
		requested []string
		visited   []string
		err       error
	}{
		{
			name: "pages past a page without records",
			pages: []AppListResponse[AppAccountResponse]{
				{Data: []AppAccountResponse{{ID: "a"}}, Pagination: AppPagination{NextURI: "/v2/accounts?starting_after=a"}},
				{Pagination: AppPagination{NextURI: "/v2/accounts?&limit=100&starting_after=m%2Fn&order=desc"}},
				{Data: []AppAccountResponse{{ID: "z"}}},
			},
			requested: []string{"", "a", "m/n"},
			visited:   []string{"a", "z"},
		},
		{
			name: "pages past a first page without records",
			pages: []AppListResponse[AppAccountResponse]{
				{Pagination: AppPagination{NextURI: "/v2/accounts?starting_after=m"}},
				{Data: []AppAccountResponse{{ID: "z"}}},
			},
			requested: []string{"", "m"},
			visited:   []string{"z"},
		},
		{
			name: "pages past a page without records by the cursor sent beside its next URI",
			pages: []AppListResponse[AppAccountResponse]{
				{Pagination: AppPagination{NextURI: "/v2/accounts?starting_after=m", NextStartingAfter: "n"}},
				{Data: []AppAccountResponse{{ID: "z"}}},
			},
			requested: []string{"", "n"},
			visited:   []string{"z"},
		},
		{
			name: "pages past a page without records by the cursor sent beside a next URI that has none",
			pages: []AppListResponse[AppAccountResponse]{
				{Pagination: AppPagination{NextURI: "/v2/accounts?limit=100", NextStartingAfter: "n"}},
				{Data: []AppAccountResponse{{ID: "z"}}},
			},
			requested: []string{"", "n"},
			visited:   []string{"z"},
		},
		{
			name: "ends at a page without a next URI, even one beside which its own cursor is sent",
			pages: []AppListResponse[AppAccountResponse]{
				{Data: []AppAccountResponse{{ID: "a"}}, Pagination: AppPagination{NextURI: "/v2/accounts?starting_after=a"}},
				{Data: []AppAccountResponse{{ID: "z"}}, Pagination: AppPagination{NextStartingAfter: "a"}},
			},
			requested: []string{"", "a"},
			visited:   []string{"a", "z"},
		},
		{
			name: "pages by the cursor sent beside its next URI over the last record's ID",
			pages: []AppListResponse[AppAccountResponse]{
				{Data: []AppAccountResponse{{ID: "a"}}, Pagination: AppPagination{NextURI: "/v2/accounts?starting_after=n", NextStartingAfter: "n"}},
				{Data: []AppAccountResponse{{ID: "z"}}},
			},
			requested: []string{"", "n"},
			visited:   []string{"a", "z"},
		},
		{
			name: "tells cursors apart by case and spacing",
			pages: []AppListResponse[AppAccountResponse]{
				{Data: []AppAccountResponse{{ID: "a"}}, Pagination: AppPagination{NextURI: "/v2/accounts?starting_after=a"}},
				{Data: []AppAccountResponse{{ID: "A"}}, Pagination: AppPagination{NextURI: "/v2/accounts?starting_after=A"}},
				{Data: []AppAccountResponse{{ID: "a "}}, Pagination: AppPagination{NextURI: "/v2/accounts?starting_after=a+"}},
				{Data: []AppAccountResponse{{ID: "z"}}},
			},
			requested: []string{"", "a", "A", "a "},
			visited:   []string{"a", "A", "a ", "z"},
		},
		{
			name: "ends at a last page without records",
			pages: []AppListResponse[AppAccountResponse]{
				{Data: []AppAccountResponse{{ID: "a"}}, Pagination: AppPagination{NextURI: "/v2/accounts?starting_after=a"}},
				{},
			},
			requested: []string{"", "a"},
			visited:   []string{"a"},
		},
		{
			name: "refuses a page without records whose next URI repeats a cursor",
			pages: []AppListResponse[AppAccountResponse]{
				{Data: []AppAccountResponse{{ID: "a"}}, Pagination: AppPagination{NextURI: "/v2/accounts?starting_after=a"}},
				{Pagination: AppPagination{NextURI: "/v2/accounts?starting_after=a"}},
			},
			requested: []string{"", "a"},
			visited:   []string{"a"},
			err:       errListPagingStalled,
		},
		{
			name:      "refuses a page without records whose next URI has no cursor",
			pages:     []AppListResponse[AppAccountResponse]{{Pagination: AppPagination{NextURI: "/v2/accounts?limit=100"}}},
			requested: []string{""},
			err:       errListPagingStalled,
		},
		{
			name:      "refuses a page without records whose next URI it cannot parse",
			pages:     []AppListResponse[AppAccountResponse]{{Pagination: AppPagination{NextURI: "/v2/accounts%zz?starting_after=m"}}},
			requested: []string{""},
			err:       url.EscapeError("%zz"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var requested, visited []string
			err := appPages(func(page *AppPageRequest) (*AppListResponse[AppAccountResponse], error) {
				requested = append(requested, page.StartingAfter)
				require.LessOrEqual(t, len(requested), len(tc.pages), "appPages must not ask for more pages than the list has")
				resp := tc.pages[len(requested)-1]
				resp.Pagination.StartingAfter = page.StartingAfter
				return &resp, nil
			}, id, func(a *AppAccountResponse) bool {
				visited = append(visited, a.ID)
				return false
			})
			require.ErrorIs(t, err, tc.err, "appPages must error only when it cannot ask for the next page")
			assert.Equal(t, tc.requested, requested, "appPages should ask for each page by the cursor the page before gives")
			assert.Equal(t, tc.visited, visited, "appPages should visit the records of every page it asked for")
		})
	}
}

// newAppPagesServerExchange returns an exchange whose Coinbase App list at a path holds the records a, b, c and d over
// three pages, the second without the next one's cursor, and a function returning the queries the list was asked with
func newAppPagesServerExchange(t *testing.T, path string) (ex *Exchange, asked func() []string) {
	t.Helper()
	var mu sync.Mutex
	var queries []string
	ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !assert.Equal(t, path, r.URL.Path, "the server should only be asked for the list") {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		queries = append(queries, r.URL.RawQuery)
		mu.Unlock()
		body := `{"pagination":{"next_uri":"` + path + `?starting_after=b","next_starting_after":"b"},"data":[{"id":"a"},{"id":"b"}]}`
		switch r.URL.Query().Get("starting_after") {
		case "b":
			body = `{"pagination":{"next_uri":"` + path + `?starting_after=c"},"data":[{"id":"c"}]}`
		case "c":
			body = `{"pagination":{},"data":[{"id":"d"}]}`
		}
		_, err := w.Write([]byte(body))
		assert.NoError(t, err, "writing the response should not error")
	}))
	return ex, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(queries)
	}
}

func TestAppAccounts(t *testing.T) {
	t.Parallel()
	t.Run("returns the API key's accounts", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
		list, err := ex.appAccounts(t.Context())
		require.NoError(t, err, "appAccounts must not error")
		require.NotEmpty(t, list, "appAccounts must return the API key's accounts")
		if mockTests && !ex.HTTPRecording {
			assert.True(t, slices.ContainsFunc(list, func(a AppAccountResponse) bool {
				return a.ID == testAppAccountID && a.Primary && a.Currency.Code.Equal(currency.BTC)
			}), "appAccounts should return the primary bitcoin account as Coinbase lists it")
		}
	})
	t.Run("returns every page", func(t *testing.T) {
		t.Parallel()
		ex, asked := newAppPagesServerExchange(t, "/v2/accounts")
		list, err := ex.appAccounts(t.Context())
		require.NoError(t, err, "appAccounts must not error")
		assert.Equal(t, []AppAccountResponse{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}}, list, "appAccounts should return every page's accounts in order")
		assert.Equal(t, []string{"limit=100", "limit=100&starting_after=b", "limit=100&starting_after=c"}, asked(), "appAccounts should ask for full pages, each after the last")
	})
	t.Run("returns a failed page", func(t *testing.T) {
		t.Parallel()
		_, err := newUnavailableServerExchange(t).appAccounts(t.Context())
		assert.ErrorIs(t, err, request.ErrBadStatus, "appAccounts should return the failure of a page")
	})
}

func TestAppTransactions(t *testing.T) {
	t.Parallel()
	t.Run("returns an account's transactions", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
		transactions, err := ex.appTransactions(t.Context(), testAppAccount(t))
		require.NoError(t, err, "appTransactions must not error")
		if mockTests && !ex.HTTPRecording {
			assert.True(t, slices.ContainsFunc(transactions, func(tx AppTransactionResponse) bool {
				return tx.ID == testAppTransactionID && tx.Type == AppTransactionTypeSend
			}), "appTransactions should return the recorded send")
		}
	})
	t.Run("returns every page", func(t *testing.T) {
		t.Parallel()
		ex, asked := newAppPagesServerExchange(t, "/v2/accounts/btc-account/transactions")
		transactions, err := ex.appTransactions(t.Context(), "btc-account")
		require.NoError(t, err, "appTransactions must not error")
		assert.Equal(t, []AppTransactionResponse{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}}, transactions, "appTransactions should return every page's transactions in order")
		assert.Equal(t, []string{"limit=100", "limit=100&starting_after=b", "limit=100&starting_after=c"}, asked(), "appTransactions should ask for full pages, each after the last")
	})
	t.Run("returns a failed page", func(t *testing.T) {
		t.Parallel()
		_, err := newUnavailableServerExchange(t).appTransactions(t.Context(), "btc-account")
		assert.ErrorIs(t, err, request.ErrBadStatus, "appTransactions should return the failure of a page")
	})
}

func TestAppAccountID(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	id, err := ex.appAccountID(t.Context(), currency.BTC, "given")
	require.NoError(t, err, "appAccountID must not error for a given account")
	assert.Equal(t, "given", id, "appAccountID should return the account given")
	_, err = ex.appAccountID(t.Context(), currency.EMPTYCODE, "")
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "appAccountID must refuse an empty currency without an account")
	t.Run("returns another account of a currency without a primary one", func(t *testing.T) {
		t.Parallel()
		withoutPrimary := newResponseServerExchange(t, `{"pagination":{"limit":100,"order":"desc"},"data":[{"id":"btc","primary":true,"type":"wallet","currency":{"code":"BTC"}},`+
			`{"id":"eth-1","primary":false,"type":"wallet","currency":{"code":"ETH"}},{"id":"eth-2","primary":false,"type":"vault","currency":{"code":"ETH"}}]}`)
		accountID, err := withoutPrimary.appAccountID(t.Context(), currency.ETH, "")
		require.NoError(t, err, "appAccountID must not error for a currency without a primary account")
		assert.Equal(t, "eth-1", accountID, "appAccountID should return the first account listed of a currency without a primary one")
	})
	if !mockTests {
		return
	}
	id, err = ex.appAccountID(t.Context(), currency.BTC, "")
	require.NoError(t, err, "appAccountID must not error for a currency with an account")
	if !ex.HTTPRecording {
		assert.Equal(t, testAppAccountID, id, "appAccountID should return the currency's primary account")
	}
	_, err = ex.appAccountID(t.Context(), currency.NewCode("NOWALLET"), "")
	assert.ErrorIs(t, err, errAccountNotFound, "appAccountID should report a currency without an account")
}

// unknownSideTradesResponse is a public trades reply holding a trade whose maker side Coinbase reports as unknown
// beside one it reports as a sell, as MC-17DEC26-CDE's did
const unknownSideTradesResponse = `{"trades":[{"trade_id":"137115579476","product_id":"BIP-20DEC30-CDE","price":"2768.25","size":"2","time":"2026-11-06T01:34:40.416713Z","side":"SELL","exchange":"cde"},{"trade_id":"137115456612","product_id":"BIP-20DEC30-CDE","price":"2774.25","size":"4","time":"2026-11-06T01:34:23.335152Z","side":"UNKNOWN_ORDER_SIDE","exchange":"cde"}]}`

// unknownSideTrades returns the trades a wrapper should return for unknownSideTradesResponse, oldest first
func unknownSideTrades(exchangeName string) []trade.Data {
	return []trade.Data{
		{TID: "137115456612", Exchange: exchangeName, CurrencyPair: testFuturesPair, AssetType: asset.Futures, Side: order.UnknownSide, Price: 2774.25, Amount: 4, Timestamp: time.Date(2026, 11, 6, 1, 34, 23, 335152000, time.UTC)},
		{TID: "137115579476", Exchange: exchangeName, CurrencyPair: testFuturesPair, AssetType: asset.Futures, Side: order.Buy, Price: 2768.25, Amount: 2, Timestamp: time.Date(2026, 11, 6, 1, 34, 40, 416713000, time.UTC)},
	}
}

func TestGetRecentTrades(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	_, err := ex.GetRecentTrades(t.Context(), currency.NewBTCUSD(), asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetRecentTrades must refuse an asset Coinbase does not trade")
	// The cases share ex, so they run in order
	for a, pairs := range wrapperTestPairs(t) {
		t.Run(a.String(), func(t *testing.T) {
			trades, err := ex.GetRecentTrades(t.Context(), pairs[0], a)
			require.NoErrorf(t, err, "GetRecentTrades must not error for %s %s", a, pairs[0])
			require.NotEmptyf(t, trades, "GetRecentTrades must return %s %s trades", a, pairs[0])
			assert.Truef(t, slices.IsSortedFunc(trades, func(x, y trade.Data) int { return x.Timestamp.Compare(y.Timestamp) }), "GetRecentTrades should sort %s trades oldest first", a)
		})
	}

	t.Run("keeps a trade whose maker side is unknown", func(t *testing.T) {
		t.Parallel()
		ex := newResponseServerExchange(t, unknownSideTradesResponse)
		trades, err := ex.GetRecentTrades(t.Context(), testFuturesPair, asset.Futures)
		require.NoError(t, err, "GetRecentTrades must not error for a trade whose maker side is unknown")
		assert.Equal(t, unknownSideTrades(ex.Name), trades, "GetRecentTrades should keep a trade whose maker side is unknown with an unknown side")
	})
}

func TestGetHistoricTrades(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	start, end := wrapperWindow(time.Minute)
	_, err := ex.GetHistoricTrades(t.Context(), currency.NewBTCUSD(), asset.Spot, end, start)
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetHistoricTrades must refuse a window ending before it starts")
	_, err = ex.GetHistoricTrades(t.Context(), currency.NewBTCUSD(), asset.Options, start, end)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetHistoricTrades must refuse an asset Coinbase does not trade")
	recentStart, recentEnd := start, end
	if mockTests {
		recentStart, recentEnd = testWrapperRecentStart, testWrapperRecentStart.Add(time.Minute)
	}
	// The cases share ex, so they run in order
	for _, tc := range []struct {
		a          asset.Item
		p          currency.Pair
		start, end time.Time
	}{{asset.Spot, currency.NewBTCUSD(), start, end}, {asset.USDCMarginedFutures, testUSDCPerpetual, recentStart, recentEnd}} {
		t.Run(tc.a.String(), func(t *testing.T) {
			start, end := tc.start, tc.end
			trades, err := ex.GetHistoricTrades(t.Context(), tc.p, tc.a, start, end)
			require.NoErrorf(t, err, "GetHistoricTrades must not error for %s %s", tc.a, tc.p)
			require.NotEmptyf(t, trades, "GetHistoricTrades must return %s %s trades", tc.a, tc.p)
			for i := range trades {
				assert.Falsef(t, trades[i].Timestamp.Before(start) || trades[i].Timestamp.After(end), "GetHistoricTrades should return only %s trades within the window, got %s", tc.a, trades[i].Timestamp)
			}
		})
	}

	t.Run("keeps a trade whose maker side is unknown", func(t *testing.T) {
		t.Parallel()
		ex := newResponseServerExchange(t, unknownSideTradesResponse)
		start := time.Date(2026, 11, 6, 1, 30, 0, 0, time.UTC)
		trades, err := ex.GetHistoricTrades(t.Context(), testFuturesPair, asset.Futures, start, start.Add(10*time.Minute))
		require.NoError(t, err, "GetHistoricTrades must not error for a trade whose maker side is unknown")
		assert.Equal(t, unknownSideTrades(ex.Name), trades, "GetHistoricTrades should keep a trade whose maker side is unknown with an unknown side")
	})

	minute := time.Date(2026, 11, 6, 1, 30, 0, 0, time.UTC)
	venue := []time.Duration{59750 * time.Millisecond, 59*time.Second + 250*time.Microsecond, 500 * time.Millisecond}
	for _, tc := range []struct {
		name       string
		start, end time.Duration
		exp        []time.Duration
	}{
		{"a window ending a nanosecond before a minute", 0, time.Minute - time.Nanosecond, []time.Duration{500 * time.Millisecond, 59*time.Second + 250*time.Microsecond, 59750 * time.Millisecond}},
		{"a window ending within a second", 0, 59*time.Second + 300*time.Microsecond, []time.Duration{500 * time.Millisecond, 59*time.Second + 250*time.Microsecond}},
		{"a window ending on a second", 0, 59 * time.Second, []time.Duration{500 * time.Millisecond}},
		{"a window within a second", 59500 * time.Millisecond, 59900 * time.Millisecond, []time.Duration{59750 * time.Millisecond}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// Coinbase takes whole seconds and leaves out the trades of the end's second
				start, err := strconv.ParseInt(r.URL.Query().Get("start"), 10, 64)
				assert.NoError(t, err, "the start should be whole seconds")
				end, err := strconv.ParseInt(r.URL.Query().Get("end"), 10, 64)
				assert.NoError(t, err, "the end should be whole seconds")
				var resp MarketTradesResponse
				for i, offset := range venue {
					if at := minute.Add(offset); at.Unix() >= start && at.Unix() < end {
						resp.Trades = append(resp.Trades, MarketTrade{TradeID: strconv.Itoa(i), ProductID: "BTC-USD", Price: 1, Size: 1, Time: at, Side: "BUY"})
					}
				}
				assert.NoError(t, json.NewEncoder(w).Encode(resp), "writing the trades should not error")
			}))
			trades, err := ex.GetHistoricTrades(t.Context(), currency.NewBTCUSD(), asset.Spot, minute.Add(tc.start), minute.Add(tc.end))
			require.NoError(t, err, "GetHistoricTrades must not error")
			offsets := make([]time.Duration, len(trades))
			for i := range trades {
				offsets[i] = trades[i].Timestamp.Sub(minute)
			}
			assert.Equal(t, tc.exp, offsets, "GetHistoricTrades should return every trade of the window, those of its last second too")
		})
	}
}

func TestHistoricMarketTrades(t *testing.T) {
	t.Parallel()
	t.Run("returns a window's trades", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		start, end := wrapperWindow(time.Minute)
		trades, err := ex.historicMarketTrades(t.Context(), currency.NewBTCUSD(), asset.Spot, start, end)
		require.NoError(t, err, "historicMarketTrades must not error")
		require.NotEmpty(t, trades, "historicMarketTrades must return BTC-USD's trades")
		for i := range trades {
			assert.Falsef(t, trades[i].Timestamp.Before(start) || trades[i].Timestamp.After(end), "historicMarketTrades should return only trades within the window, got %s", trades[i].Timestamp)
		}
	})
	start := time.Date(2026, 11, 6, 1, 30, 0, 0, time.UTC)
	t.Run("converts the trades Coinbase sends", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var asked []string
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			asked = append(asked, r.URL.RequestURI())
			mu.Unlock()
			_, err := w.Write([]byte(unknownSideTradesResponse))
			assert.NoError(t, err, "writing the response should not error")
		}))
		trades, err := ex.historicMarketTrades(t.Context(), testFuturesPair, asset.Futures, start, start.Add(10*time.Minute))
		require.NoError(t, err, "historicMarketTrades must not error")
		exp := unknownSideTrades(ex.Name)
		slices.Reverse(exp)
		assert.Equal(t, exp, trades, "historicMarketTrades should return the trades newest first, as Coinbase sends them")
		mu.Lock()
		defer mu.Unlock()
		window := "start=" + strconv.FormatInt(start.Unix(), 10)
		assert.Equal(t, []string{"/api/v3/brokerage/market/products/BIP-20DEC30-CDE/ticker?end=" + strconv.FormatInt(start.Add(10*time.Minute).Unix(), 10) + "&limit=1000&" + window}, asked, "historicMarketTrades should ask for the product's largest page in the window")
	})
	t.Run("pages back from the window's end", func(t *testing.T) {
		t.Parallel()
		end := start.Add(10 * time.Minute)
		// Newest first, two a second, so the second page repeats the last two trades of the first
		tape := make([]MarketTrade, maximumMarketTradesLimit+1)
		for i := range tape {
			tape[i] = MarketTrade{TradeID: strconv.Itoa(i), Time: end.Add(-time.Duration(i+1) * 500 * time.Millisecond), Side: "BUY"}
		}
		oldest := tape[maximumMarketTradesLimit-1].Time
		var mu sync.Mutex
		var ends []int64
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			pageEnd, err := strconv.ParseInt(r.URL.Query().Get("end"), 10, 64)
			assert.NoError(t, err, "the end should be whole seconds")
			mu.Lock()
			ends = append(ends, pageEnd)
			mu.Unlock()
			page := slices.DeleteFunc(slices.Clone(tape), func(m MarketTrade) bool { return m.Time.Unix() >= pageEnd })
			assert.NoError(t, json.NewEncoder(w).Encode(MarketTradesResponse{Trades: page[:min(len(page), maximumMarketTradesLimit)]}), "writing the trades should not error")
		}))
		trades, err := ex.historicMarketTrades(t.Context(), testFuturesPair, asset.Futures, start, end)
		require.NoError(t, err, "historicMarketTrades must not error")
		exp := make([]trade.Data, len(tape))
		for i := range tape {
			exp[i] = trade.Data{TID: tape[i].TradeID, Exchange: ex.Name, CurrencyPair: testFuturesPair, AssetType: asset.Futures, Side: order.Sell, Timestamp: tape[i].Time}
		}
		assert.Equal(t, exp, trades, "historicMarketTrades should return each trade of both pages once, newest first")
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, []int64{end.Unix(), oldest.Add(time.Second).Unix()}, ends, "historicMarketTrades should end the second page at the second after the first's oldest trade")
	})
	for _, tc := range []struct {
		name string
		ex   func(*testing.T) *Exchange
		a    asset.Item
		err  error
	}{
		{"refuses a gateway asset", newUnavailableServerExchange, asset.USDCMarginedFutures, asset.ErrNotSupported},
		{"returns a failed request", newUnavailableServerExchange, asset.Futures, request.ErrBadStatus},
		{"returns a trade it cannot convert", func(t *testing.T) *Exchange {
			t.Helper()
			return newResponseServerExchange(t, `{"trades":[{"trade_id":"1","time":"2026-11-06T01:30:40Z","side":"SIDEWAYS"}]}`)
		}, asset.Futures, order.ErrSideIsInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			trades, err := tc.ex(t).historicMarketTrades(t.Context(), testFuturesPair, tc.a, start, start.Add(time.Minute))
			assert.ErrorIs(t, err, tc.err, "historicMarketTrades should return the expected error")
			assert.Nil(t, trades, "historicMarketTrades should return no trades beside an error")
		})
	}
}

func TestPageMarketTrades(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	tradeAt := func(id string, at time.Time) MarketTrade { return MarketTrade{TradeID: id, Time: at} }
	full := func(at time.Time, prefix string) []MarketTrade {
		page := make([]MarketTrade, maximumMarketTradesLimit)
		for i := range page {
			page[i] = tradeAt(fmt.Sprintf("%s%d", prefix, i), at.Add(-time.Duration(i)*time.Millisecond))
		}
		return page
	}
	// A pager that stops advancing asks forever, so asking past a list's pages fails the test rather than hanging it
	pages := func(t *testing.T, n int, fetch func(time.Time) ([]MarketTrade, error)) func(time.Time) ([]MarketTrade, error) {
		t.Helper()
		var asked int
		return func(pageEnd time.Time) ([]MarketTrade, error) {
			asked++
			require.LessOrEqual(t, asked, n, "pageMarketTrades must not ask for more pages than the list has")
			return fetch(pageEnd)
		}
	}
	// A full page spanning seconds: the next page ends at the whole second after its oldest trade, so it holds that
	// second's trades again and a trade sharing the oldest trade's time that the full page left out, and nothing older,
	// so it cannot advance
	first := make([]MarketTrade, maximumMarketTradesLimit)
	for i := range first {
		first[i] = tradeAt(fmt.Sprintf("a%d", i), end.Add(-time.Millisecond-time.Duration(i)*10*time.Millisecond))
	}
	oldest := first[len(first)-1].Time
	// again returns the page after a full page: the full page's trades before the page's end, and a trade sharing the
	// full page's oldest time that the full page left out
	again := func(full []MarketTrade, pageEnd time.Time, left MarketTrade) []MarketTrade {
		var page []MarketTrade
		for i := range full {
			if full[i].Time.Before(pageEnd) {
				page = append(page, full[i])
			}
		}
		return append(page, left)
	}
	var ends []time.Time
	trades, err := pageMarketTrades(start, end, pages(t, 2, func(pageEnd time.Time) ([]MarketTrade, error) {
		ends = append(ends, pageEnd)
		if len(ends) == 1 {
			return first, nil
		}
		return again(first, pageEnd, tradeAt("b", oldest)), nil
	}))
	require.NoError(t, err, "pageMarketTrades must not error")
	assert.Equal(t, append(slices.Clone(first), tradeAt("b", oldest)), trades, "pageMarketTrades should keep each trade two pages hold once, those sharing the oldest trade's time too")
	assert.Equal(t, []time.Time{end, oldest.Truncate(time.Second).Add(time.Second)}, ends, "pageMarketTrades should end each page at the whole second after the last page's oldest trade")

	// A full page whose oldest trade is at the start can leave out another trade at the start, which the page ending at
	// the whole second after the start holds
	toStart := make([]MarketTrade, maximumMarketTradesLimit)
	for i := range toStart {
		toStart[i] = tradeAt(fmt.Sprintf("e%d", i), start.Add(time.Duration(len(toStart)-1-i)*10*time.Millisecond))
	}
	var toStartEnds []time.Time
	fromStart, err := pageMarketTrades(start, end, pages(t, 2, func(pageEnd time.Time) ([]MarketTrade, error) {
		toStartEnds = append(toStartEnds, pageEnd)
		if len(toStartEnds) == 1 {
			return toStart, nil
		}
		return again(toStart, pageEnd, tradeAt("f", start)), nil
	}))
	require.NoError(t, err, "pageMarketTrades must not error for a full page reaching the start")
	assert.Equal(t, append(slices.Clone(toStart), tradeAt("f", start)), fromStart, "pageMarketTrades should keep a trade at the start that a full page reaching it left out")
	assert.Equal(t, []time.Time{end, start.Add(time.Second)}, toStartEnds, "pageMarketTrades should end the next page at the whole second after the start")

	single, err := pageMarketTrades(start, end, pages(t, 1, func(time.Time) ([]MarketTrade, error) { return []MarketTrade{tradeAt("s", end.Add(-time.Minute))}, nil }))
	require.NoError(t, err, "pageMarketTrades must not error for a single trade")
	assert.Equal(t, []MarketTrade{tradeAt("s", end.Add(-time.Minute))}, single, "pageMarketTrades should keep a page's only trade")

	_, err = pageMarketTrades(start, end, pages(t, 1, func(pageEnd time.Time) ([]MarketTrade, error) { return full(pageEnd.Add(-time.Millisecond), "c"), nil }))
	assert.ErrorIs(t, err, errTradesPageFull, "pageMarketTrades should report a page of trades all from its last second")

	// Coinbase sends no trade before the start, so only a venue ignoring it sends a page reaching the second before it,
	// which still ends paging
	reached, err := pageMarketTrades(start, end, pages(t, 1, func(time.Time) ([]MarketTrade, error) { return full(start.Add(500*time.Millisecond), "d"), nil }))
	require.NoError(t, err, "pageMarketTrades must not error once a page reaches the start")
	assert.Equal(t, full(start.Add(500*time.Millisecond), "d"), reached, "pageMarketTrades should stop once a page reaches the start")

	_, err = pageMarketTrades(start, end, pages(t, 1, func(time.Time) ([]MarketTrade, error) { return nil, errTestJWT }))
	assert.ErrorIs(t, err, errTestJWT, "pageMarketTrades should return a page error")

	t.Run("pages on from a page's oldest trade wherever the page holds it", func(t *testing.T) {
		t.Parallel()
		page := slices.Clone(first)
		slices.Reverse(page)
		var ends []time.Time
		trades, err := pageMarketTrades(start, end, pages(t, 2, func(pageEnd time.Time) ([]MarketTrade, error) {
			ends = append(ends, pageEnd)
			if len(ends) == 1 {
				return page, nil
			}
			return nil, nil
		}))
		require.NoError(t, err, "pageMarketTrades must not error for a page sent oldest first")
		assert.Equal(t, page, trades, "pageMarketTrades should return the page's trades")
		assert.Equal(t, []time.Time{end, oldest.Truncate(time.Second).Add(time.Second)}, ends, "pageMarketTrades should end the next page at the whole second after the oldest trade")
	})

	t.Run("returns every trade of a window several pages long", func(t *testing.T) {
		t.Parallel()
		// Newest first, 450 a second, so each page repeats some of the last one's trades
		tape := make([]MarketTrade, 3450)
		for i := range tape {
			tape[i] = tradeAt(strconv.Itoa(i), end.Add(-time.Duration(i+1)*time.Second/450))
		}
		trades, err := pageMarketTrades(start, end, pages(t, 4, func(pageEnd time.Time) ([]MarketTrade, error) {
			page := tape[slices.IndexFunc(tape, func(m MarketTrade) bool { return m.Time.Before(pageEnd) }):]
			return page[:min(len(page), maximumMarketTradesLimit)], nil
		}))
		require.NoError(t, err, "pageMarketTrades must not error")
		assert.Equal(t, tape, trades, "pageMarketTrades should return each trade of the window once")
	})

	// Coinbase takes whole seconds and leaves out the trades of a page end's own second
	for _, tc := range []struct {
		name     string
		end, exp time.Time
	}{
		{"on a second", end, end},
		{"just after a second", end.Add(time.Nanosecond), end.Add(time.Second)},
		{"just before a second", end.Add(-time.Nanosecond), end},
		{"in the future", time.Date(2126, 10, 18, 0, 0, 0, 1, time.UTC), time.Date(2126, 10, 18, 0, 0, 1, 0, time.UTC)},
	} {
		t.Run("asks for all of a window ending "+tc.name, func(t *testing.T) {
			t.Parallel()
			var ends []time.Time
			trades, err := pageMarketTrades(start, tc.end, pages(t, 1, func(pageEnd time.Time) ([]MarketTrade, error) {
				ends = append(ends, pageEnd)
				return nil, nil
			}))
			require.NoError(t, err, "pageMarketTrades must not error for a window without trades")
			assert.Empty(t, trades, "pageMarketTrades should return no trades for a window without any")
			assert.Equalf(t, []time.Time{tc.exp}, ends, "pageMarketTrades should end the first page of a window ending %s at a whole second no earlier", tc.name)
		})
	}
}

func TestHistoricDerivativesTrades(t *testing.T) {
	t.Parallel()
	t.Run("returns a window's trades", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		start, end := wrapperWindow(time.Minute)
		if mockTests {
			start, end = testWrapperRecentStart, testWrapperRecentStart.Add(time.Minute)
		}
		trades, err := ex.historicDerivativesTrades(t.Context(), testUSDCPerpetual, asset.USDCMarginedFutures, start, end)
		require.NoError(t, err, "historicDerivativesTrades must not error")
		require.NotEmpty(t, trades, "historicDerivativesTrades must return the perpetual's trades")
		for i := range trades {
			assert.Falsef(t, trades[i].Timestamp.Before(start) || trades[i].Timestamp.After(end), "historicDerivativesTrades should return only trades within the window, got %s", trades[i].Timestamp)
		}
	})
	start := time.UnixMilli(1792281600000)
	t.Run("pages forward from the window's start", func(t *testing.T) {
		t.Parallel()
		ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
			if strings.Contains(string(req.Params), `"start_timestamp":1792281600000`) {
				return `{"jsonrpc":"2.0","result":{"trades":[{"trade_id":"1","timestamp":1792281601000,"direction":"buy","price":80000,"amount":0.1},{"trade_id":"2","timestamp":1792281602000,"direction":"sell","price":80001,"amount":0.2}],"has_more":true}}`
			}
			return `{"jsonrpc":"2.0","result":{"trades":[{"trade_id":"2","timestamp":1792281602000,"direction":"sell","price":80001,"amount":0.2},{"trade_id":"3","timestamp":1792281603000,"direction":"buy","price":80002,"amount":0.3}],"has_more":false}}`
		})
		trades, err := ex.historicDerivativesTrades(t.Context(), testCoinPerpetual, asset.CoinMarginedFutures, start, start.Add(time.Minute))
		require.NoError(t, err, "historicDerivativesTrades must not error")
		exp := []trade.Data{
			{TID: "1", Side: order.Buy, Price: 80000, Amount: 0.1, Timestamp: start.Add(time.Second)},
			{TID: "2", Side: order.Sell, Price: 80001, Amount: 0.2, Timestamp: start.Add(2 * time.Second)},
			{TID: "3", Side: order.Buy, Price: 80002, Amount: 0.3, Timestamp: start.Add(3 * time.Second)},
		}
		for i := range exp {
			exp[i].Exchange, exp[i].CurrencyPair, exp[i].AssetType = ex.Name, testCoinPerpetual, asset.CoinMarginedFutures
		}
		assert.Equal(t, exp, trades, "historicDerivativesTrades should return every page's trades once, oldest first")
		page := func(from string) string {
			return `public/get_last_trades_by_instrument_and_time {"instrument_name":"BTC-PERPETUAL","start_timestamp":` + from + `,"end_timestamp":1792281660000,"count":1000,"sorting":"asc"}`
		}
		assert.Equal(t, []string{page("1792281600000"), page("1792281602000")}, describedRequests(sent()), "historicDerivativesTrades should ask for full pages of the window, each from the last trade of the one before")
	})
	for _, tc := range []struct {
		name string
		ex   func(*testing.T) *Exchange
		a    asset.Item
		err  error
	}{
		{"refuses an Advanced Trade asset", newUnavailableServerExchange, asset.Spot, asset.ErrNotSupported},
		{"returns a failed request", newUnavailableServerExchange, asset.USDCMarginedFutures, request.ErrBadStatus},
		{"returns a trade it cannot convert", func(t *testing.T) *Exchange {
			t.Helper()
			return newResponseServerExchange(t, `{"jsonrpc":"2.0","result":{"trades":[{"trade_id":"1","timestamp":1792281601000,"direction":"sideways"}],"has_more":false}}`)
		}, asset.USDCMarginedFutures, order.ErrSideIsInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			trades, err := tc.ex(t).historicDerivativesTrades(t.Context(), testUSDCPerpetual, tc.a, start, start.Add(time.Minute))
			assert.ErrorIs(t, err, tc.err, "historicDerivativesTrades should return the expected error")
			assert.Nil(t, trades, "historicDerivativesTrades should return no trades beside an error")
		})
	}
}

func TestPageDerivativesTrades(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)
	at := func(d time.Duration) types.Time { return types.Time(start.Add(d)) }
	tradeAt := func(id string, d time.Duration) DerivativesPublicTrade {
		return DerivativesPublicTrade{TradeID: id, Timestamp: at(d)}
	}
	// A pager that stops advancing asks forever, so asking past a list's pages fails the test rather than hanging it
	pages := func(n int, fetch func(time.Time) (*DerivativesLastTradesResponse, error)) func(time.Time) (*DerivativesLastTradesResponse, error) {
		var asked int
		return func(pageStart time.Time) (*DerivativesLastTradesResponse, error) {
			asked++
			require.LessOrEqual(t, asked, n, "pageDerivativesTrades must not ask for more pages than the list has")
			return fetch(pageStart)
		}
	}
	var starts []time.Time
	trades, err := pageDerivativesTrades(start, pages(2, func(pageStart time.Time) (*DerivativesLastTradesResponse, error) {
		starts = append(starts, pageStart)
		if len(starts) == 1 {
			return &DerivativesLastTradesResponse{Trades: []DerivativesPublicTrade{{TradeID: "1", Timestamp: at(time.Second)}, {TradeID: "2", Timestamp: at(2 * time.Second)}}, HasMore: true}, nil
		}
		return &DerivativesLastTradesResponse{Trades: []DerivativesPublicTrade{{TradeID: "2", Timestamp: at(2 * time.Second)}, {TradeID: "3", Timestamp: at(3 * time.Second)}}}, nil
	}))
	require.NoError(t, err, "pageDerivativesTrades must not error")
	assert.Equal(t, []DerivativesPublicTrade{tradeAt("1", time.Second), tradeAt("2", 2*time.Second), tradeAt("3", 3*time.Second)}, trades, "pageDerivativesTrades should keep a trade two pages hold once")
	assert.Equal(t, []time.Time{start, start.Add(2 * time.Second)}, starts, "pageDerivativesTrades should start each page at the last page's last trade")

	// Trades share milliseconds, so the next page, which starts at the last page's last trade, holds that time's trades
	// again, and one the last page left out
	var tiedStarts []time.Time
	tied, err := pageDerivativesTrades(start, pages(2, func(pageStart time.Time) (*DerivativesLastTradesResponse, error) {
		tiedStarts = append(tiedStarts, pageStart)
		if len(tiedStarts) == 1 {
			return &DerivativesLastTradesResponse{Trades: []DerivativesPublicTrade{tradeAt("1", 100*time.Millisecond), tradeAt("2", 400*time.Millisecond), tradeAt("3", 400*time.Millisecond)}, HasMore: true}, nil
		}
		return &DerivativesLastTradesResponse{Trades: []DerivativesPublicTrade{tradeAt("2", 400*time.Millisecond), tradeAt("3", 400*time.Millisecond), tradeAt("4", 400*time.Millisecond), tradeAt("5", 700*time.Millisecond)}}, nil
	}))
	require.NoError(t, err, "pageDerivativesTrades must not error for trades sharing a time across pages")
	assert.Equal(t, []DerivativesPublicTrade{tradeAt("1", 100*time.Millisecond), tradeAt("2", 400*time.Millisecond), tradeAt("3", 400*time.Millisecond), tradeAt("4", 400*time.Millisecond), tradeAt("5", 700*time.Millisecond)}, tied, "pageDerivativesTrades should keep each trade of the last page's last time once")
	assert.Equal(t, []time.Time{start, start.Add(400 * time.Millisecond)}, tiedStarts, "pageDerivativesTrades should start the next page at the last page's last trade")

	// The last page cannot advance past its start, yet still holds a trade of that time the page before left out
	var boundaryStarts []time.Time
	boundary, err := pageDerivativesTrades(start, pages(2, func(pageStart time.Time) (*DerivativesLastTradesResponse, error) {
		boundaryStarts = append(boundaryStarts, pageStart)
		if len(boundaryStarts) == 1 {
			return &DerivativesLastTradesResponse{Trades: []DerivativesPublicTrade{tradeAt("1", 100*time.Millisecond), tradeAt("2", 400*time.Millisecond)}, HasMore: true}, nil
		}
		return &DerivativesLastTradesResponse{Trades: []DerivativesPublicTrade{tradeAt("2", 400*time.Millisecond), tradeAt("3", 400*time.Millisecond)}}, nil
	}))
	require.NoError(t, err, "pageDerivativesTrades must not error for a last page that cannot advance")
	assert.Equal(t, []DerivativesPublicTrade{tradeAt("1", 100*time.Millisecond), tradeAt("2", 400*time.Millisecond), tradeAt("3", 400*time.Millisecond)}, boundary, "pageDerivativesTrades should keep the trade a last page holds at its start")

	single, err := pageDerivativesTrades(start, pages(1, func(time.Time) (*DerivativesLastTradesResponse, error) {
		return &DerivativesLastTradesResponse{Trades: []DerivativesPublicTrade{tradeAt("s", 500*time.Millisecond)}}, nil
	}))
	require.NoError(t, err, "pageDerivativesTrades must not error for a single trade")
	assert.Equal(t, []DerivativesPublicTrade{tradeAt("s", 500*time.Millisecond)}, single, "pageDerivativesTrades should keep a page's only trade")

	_, err = pageDerivativesTrades(start, pages(1, func(time.Time) (*DerivativesLastTradesResponse, error) {
		return &DerivativesLastTradesResponse{Trades: []DerivativesPublicTrade{{TradeID: "1", Timestamp: at(0)}}, HasMore: true}, nil
	}))
	assert.ErrorIs(t, err, errTradesPageFull, "pageDerivativesTrades should report a page that does not advance")
	_, err = pageDerivativesTrades(start, pages(1, func(time.Time) (*DerivativesLastTradesResponse, error) { return nil, errTestJWT }))
	assert.ErrorIs(t, err, errTestJWT, "pageDerivativesTrades should return a page error")
}

func TestMarketTrades(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.Name = t.Name()
	at := time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)
	trades, err := ex.marketTrades([]MarketTrade{{TradeID: "1", Price: 100, Size: 2, Time: at, Side: OrderSideBuy}}, currency.NewBTCUSD(), asset.Spot)
	require.NoError(t, err, "marketTrades must not error")
	assert.Equal(t, []trade.Data{{TID: "1", Exchange: ex.Name, CurrencyPair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: order.Sell, Price: 100, Amount: 2, Timestamp: at}}, trades, "marketTrades should report a trade hitting a resting buy as its taker's sell")
	_, err = ex.marketTrades([]MarketTrade{{TradeID: "1", Side: "SIDEWAYS"}}, currency.NewBTCUSD(), asset.Spot)
	assert.ErrorIs(t, err, order.ErrSideIsInvalid, "marketTrades should error for an invalid side")

	t.Run("refuses a reply with an invalid side after a valid one", func(t *testing.T) {
		t.Parallel()
		trades, err := ex.marketTrades([]MarketTrade{{TradeID: "1", Price: 100, Size: 2, Time: at, Side: OrderSideBuy}, {TradeID: "2", Side: "SIDEWAYS"}}, currency.NewBTCUSD(), asset.Spot)
		assert.ErrorIs(t, err, order.ErrSideIsInvalid, "marketTrades should error for an invalid side after a valid one")
		assert.Nil(t, trades, "marketTrades should return no trades beside its error")
	})
}

func TestDerivativesTrades(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.Name = t.Name()
	at := time.UnixMilli(1792281600000)
	bought := DerivativesPublicTrade{TradeID: "1", Direction: DerivativesDirectionBuy, Price: 80000, Amount: 0.1, Timestamp: types.Time(at)}
	t.Run("returns each trade on its taker's side", func(t *testing.T) {
		t.Parallel()
		trades, err := ex.derivativesTrades([]DerivativesPublicTrade{bought, {TradeID: "2", Direction: DerivativesDirectionSell, Price: 80001, Amount: 0.2, Timestamp: types.Time(at.Add(time.Second))}}, testCoinPerpetual, asset.CoinMarginedFutures)
		require.NoError(t, err, "derivativesTrades must not error")
		assert.Equal(t, []trade.Data{
			{TID: "1", Exchange: ex.Name, CurrencyPair: testCoinPerpetual, AssetType: asset.CoinMarginedFutures, Side: order.Buy, Price: 80000, Amount: 0.1, Timestamp: at},
			{TID: "2", Exchange: ex.Name, CurrencyPair: testCoinPerpetual, AssetType: asset.CoinMarginedFutures, Side: order.Sell, Price: 80001, Amount: 0.2, Timestamp: at.Add(time.Second)},
		}, trades, "derivativesTrades should return each trade on its taker's side, which the gateway names")
	})
	for _, tc := range []struct {
		name   string
		a      asset.Item
		p      currency.Pair
		trades []DerivativesPublicTrade
		id     string
	}{
		{"a trade", asset.USDCMarginedFutures, testUSDCPerpetual, []DerivativesPublicTrade{{TradeID: "1", Direction: "sideways"}}, "trade 1: "},
		{"a trade after another", asset.CoinMarginedFutures, testCoinPerpetual, []DerivativesPublicTrade{bought, {TradeID: "2", Direction: "sideways"}}, "trade 2: "},
	} {
		t.Run("refuses an unknown direction of "+tc.name, func(t *testing.T) {
			t.Parallel()
			trades, err := ex.derivativesTrades(tc.trades, tc.p, tc.a)
			assert.ErrorIs(t, err, order.ErrSideIsInvalid, "derivativesTrades should error for an unknown direction")
			assert.ErrorContains(t, err, tc.id, "derivativesTrades should name the trade it cannot convert")
			assert.Nil(t, trades, "derivativesTrades should return no trades beside its error")
		})
	}
}

// testWrapperDerivativesSubmit returns the gateway buy the wrapper tests place: the fixture's, or live, as the fixture's
// can fill at once, the gateway tests' post-only order
func testWrapperDerivativesSubmit(t *testing.T, ex *Exchange) *order.Submit {
	t.Helper()
	s := &order.Submit{
		Exchange:      ex.Name,
		Pair:          testUSDCPerpetual,
		AssetType:     asset.USDCMarginedFutures,
		Side:          order.Buy,
		Type:          order.Limit,
		Amount:        0.001,
		Price:         50000,
		ClientOrderID: "gct-wrapper-order",
	}
	if !mockTests {
		live := newDerivativesTradingLiveOrderRequest(t, DerivativesDirectionBuy)
		s.TimeInForce, s.Amount, s.Price, s.ClientOrderID = order.PostOnly, live.Amount, live.Price, live.Label
	}
	return s
}

func TestSubmitOrder(t *testing.T) {
	t.Parallel()

	t.Run("places spot and gateway orders", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		_, err := ex.SubmitOrder(t.Context(), &order.Submit{})
		require.ErrorIs(t, err, common.ErrExchangeNameNotSet, "SubmitOrder must validate the order")
		_, err = ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: currency.NewBTCUSD(), AssetType: asset.Options, Side: order.Buy, Type: order.Market, Amount: 1})
		require.ErrorIs(t, err, asset.ErrNotSupported, "SubmitOrder must refuse an asset Coinbase does not trade")
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests, canManipulateRealOrders)
		skipPrivateDerivativesWhileRecording(t, ex)
		spot := &order.Submit{
			Exchange:      ex.Name,
			Pair:          currency.NewBTCUSD(),
			AssetType:     asset.Spot,
			Side:          order.Sell,
			Type:          order.Limit,
			Amount:        1,
			Price:         70000.44,
			ClientOrderID: "sandbox_success_order",
		}
		if !mockTests {
			// The fixture's sell fills while BTC trades above its price, so live runs place the other live tests' resting order
			spot.Side, spot.TimeInForce, spot.Amount, spot.Price = order.Buy, order.PostOnly, liveTestOrderSize, liveTestOrderPrice
			spot.ClientOrderID = "gct-test-" + strconv.FormatInt(time.Now().UnixNano(), 10)
		}
		resp, err := ex.SubmitOrder(t.Context(), spot)
		require.NoError(t, err, "SubmitOrder must not error for a spot order")
		require.NotEmpty(t, resp.OrderID, "SubmitOrder must return the spot order's ID")
		if !mockTests {
			cancelLiveTestOrder(t, ex, resp.OrderID)
		}
		assert.Equal(t, spot.ClientOrderID, resp.ClientOrderID, "SubmitOrder should return the spot order's client order ID")

		resp, err = ex.SubmitOrder(t.Context(), testWrapperDerivativesSubmit(t, ex))
		require.NoError(t, err, "SubmitOrder must not error for a gateway order")
		assert.NotEmpty(t, resp.OrderID, "SubmitOrder should return the gateway order's ID")
		assert.Equal(t, order.Open, resp.Status, "SubmitOrder should return the gateway order's status")
	})

	t.Run("retrieves the order's fees", func(t *testing.T) {
		t.Parallel()
		const orderID = "b6f0a1c2-3d4e-4f50-8a6b-7c8d9e0f1a2b"
		var lookupFails atomic.Bool
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body string
			switch r.Method + " " + r.URL.Path {
			case http.MethodPost + " /api/v3/brokerage/orders":
				body = `{"success":true,"success_response":{"order_id":"` + orderID + `","product_id":"BTC-USD","side":"BUY","client_order_id":"gct-fees"}}`
			case http.MethodGet + " /api/v3/brokerage/orders/historical/" + orderID:
				if lookupFails.Load() {
					http.Error(w, `{"error":"NOT_FOUND","message":"order not found"}`, http.StatusNotFound)
					return
				}
				body = `{"order":{"order_id":"` + orderID + `","status":"FILLED","filled_size":"0.00012","total_fees":"0.06"}}`
			default:
				assert.Failf(t, "SubmitOrder should only place the order and look it up", "%s %s", r.Method, r.URL.Path)
				http.NotFound(w, r)
				return
			}
			_, err := w.Write([]byte(body))
			assert.NoError(t, err, "writing the response should not error")
		}))
		submit := &order.Submit{
			Exchange:      ex.Name,
			Pair:          currency.NewBTCUSD(),
			AssetType:     asset.Spot,
			Side:          order.Buy,
			Type:          order.Market,
			QuoteAmount:   10,
			ClientOrderID: "gct-fees",
			RetrieveFees:  true,
		}
		resp, err := ex.SubmitOrder(t.Context(), submit)
		require.NoError(t, err, "SubmitOrder must not error retrieving the order's fees")
		assert.Equal(t, 0.06, resp.Fee, "SubmitOrder should return the order's fees")
		size, ok := ex.orderSizes.get(orderID)
		require.True(t, ok, "SubmitOrder must record the order's size, which the user channel leaves out")
		assert.Equal(t, 10.0, size.quote, "SubmitOrder should record a quote sized order's size in the quote currency")
		assert.Equal(t, order.Filled, resp.Status, "SubmitOrder should return the state of the order it read")

		submit.RetrieveFees = false
		resp, err = ex.SubmitOrder(t.Context(), submit)
		require.NoError(t, err, "SubmitOrder must not error")
		assert.Equal(t, order.New, resp.Status, "SubmitOrder should report an accepted market order new, as Coinbase's response holds no fills")
		assert.Zero(t, resp.Fee, "SubmitOrder should not report fees it did not read")
		submit.RetrieveFees = true

		lookupFails.Store(true)
		resp, err = ex.SubmitOrder(t.Context(), submit)
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "SubmitOrder should report the failed fee lookup")
		require.NotNil(t, resp, "SubmitOrder must return the placed order when its fees cannot be read")
		assert.Equal(t, orderID, resp.OrderID, "SubmitOrder should return the placed order's ID when its fees cannot be read")
	})

	t.Run("refuses a client order ID another order holds", func(t *testing.T) {
		t.Parallel()
		const orderID = "e3b0c442-98fc-4c14-9afb-f4c8996fb924"
		limit := order.Submit{Side: order.Buy, Type: order.Limit, Amount: 1, Price: 90000}
		// A USDC alias trades on its USD product's book, which a reply could name in its place
		usdcLimit := order.Submit{Pair: currency.NewPair(currency.BTC, currency.USDC), Side: order.Buy, Type: order.Limit, Amount: 1, Price: 90000}
		quoteSized := order.Submit{Side: order.Buy, Type: order.Market, QuoteAmount: 100}
		stopLimit := order.Submit{Side: order.Buy, Type: order.StopLimit, Amount: 1, Price: 90000, TriggerPrice: 89000, StopDirection: order.StopUp}
		bracket := order.Submit{Side: order.Sell, Type: order.Bracket, Amount: 1, Price: 95000, TriggerPrice: 85000}
		for _, tc := range []struct {
			name                   string
			submit                 order.Submit
			product, side, replied string
			inUse                  bool
		}{
			{"another side", limit, "BTC-USD", "SELL", `null`, true},
			{"another product", limit, "ETH-USD", "BUY", `null`, true},
			{"the product's book", usdcLimit, "BTC-USD", "BUY", `null`, false},
			{"the alias's book", limit, "BTC-USDC", "BUY", `null`, false},
			{"another base size", limit, "BTC-USD", "BUY", `{"limit_limit_gtc":{"base_size":"2","limit_price":"90000"}}`, true},
			{"another limit price", limit, "BTC-USD", "BUY", `{"limit_limit_gtc":{"base_size":"1","limit_price":"80000"}}`, true},
			{"another quote size", quoteSized, "BTC-USD", "BUY", `{"market_market_ioc":{"quote_size":"50"}}`, true},
			{"another stop price", stopLimit, "BTC-USD", "BUY", `{"stop_limit_stop_limit_gtc":{"base_size":"1","limit_price":"90000","stop_price":"88000","stop_direction":"STOP_DIRECTION_STOP_UP"}}`, true},
			{"another trigger price", bracket, "BTC-USD", "SELL", `{"trigger_bracket_gtc":{"base_size":"1","limit_price":"95000","stop_trigger_price":"84000"}}`, true},
			{"the same order", limit, "BTC-USD", "BUY", `{"limit_limit_gtc":{"base_size":"1.0","limit_price":"90000.00","post_only":false,"rfq_disabled":false}}`, false},
			{"no configuration", limit, "BTC-USD", "BUY", `null`, false},
			{"a size the request leaves out", quoteSized, "BTC-USD", "BUY", `{"market_market_ioc":{"quote_size":"100","base_size":"0.001"}}`, false},
			{"no side", limit, "BTC-USD", "", `null`, false},
			{"no size or price", limit, "BTC-USD", "BUY", `{"limit_limit_gtc":{}}`, false},
			{"no quote size", quoteSized, "BTC-USD", "BUY", `{"market_market_ioc":{}}`, false},
			{"no stop price", stopLimit, "BTC-USD", "BUY", `{"stop_limit_stop_limit_gtc":{"base_size":"1","limit_price":"90000"}}`, false},
			{"no limit price", stopLimit, "BTC-USD", "BUY", `{"stop_limit_stop_limit_gtc":{"base_size":"1","stop_price":"89000"}}`, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if !assert.Equal(t, http.MethodPost+" /api/v3/brokerage/orders", r.Method+" "+r.URL.Path, "SubmitOrder should only place the order") {
						http.NotFound(w, r)
						return
					}
					_, err := w.Write([]byte(`{"success":true,"success_response":{"order_id":"` + orderID + `","product_id":"` + tc.product + `","side":"` + tc.side + `","client_order_id":"reused"},"order_configuration":` + tc.replied + `}`))
					assert.NoError(t, err, "writing the response should not error")
				}))
				// The record holds the order the client order ID already names
				ex.orderSizes.set(orderID, 3, 0)
				s := tc.submit
				s.Exchange, s.AssetType, s.ClientOrderID = ex.Name, asset.Spot, "reused"
				if s.Pair.IsEmpty() {
					s.Pair = currency.NewBTCUSD()
				}
				resp, err := ex.SubmitOrder(t.Context(), &s)
				size, ok := ex.orderSizes.get(orderID)
				require.True(t, ok, "the order's size must stay recorded")
				if tc.inUse {
					require.ErrorIs(t, err, errClientOrderIDInUse, "SubmitOrder must refuse a reply naming another order than the one asked for")
					assert.Nil(t, resp, "SubmitOrder should return no order for one it did not place")
					assert.Equal(t, 3.0, size.base, "SubmitOrder should keep the size of the order the reply names")
					return
				}
				require.NoError(t, err, "SubmitOrder must not error for a reply naming the order asked for")
				assert.Equal(t, orderID, resp.OrderID, "SubmitOrder should return the order's ID")
				assert.Equal(t, s.Amount, size.base, "SubmitOrder should record the order's base size")
				assert.Equal(t, s.QuoteAmount, size.quote, "SubmitOrder should record the order's quote size")
			})
		}
	})

	t.Run("returns the order it read", func(t *testing.T) {
		t.Parallel()
		limit := order.Submit{Type: order.Limit, Amount: 2, Price: 90000}
		for _, tc := range []struct {
			name                                                  string
			submit                                                order.Submit
			read                                                  string
			status                                                order.Status
			amount, remaining, average, cost, fee, price, trigger float64
		}{
			{
				name:   "partly filled",
				submit: limit,
				read:   `"order_type":"LIMIT","status":"OPEN","time_in_force":"GOOD_UNTIL_CANCELLED","order_configuration":{"limit_limit_gtc":{"base_size":"2","limit_price":"90000"}},"filled_size":"0.5","filled_value":"44950","average_filled_price":"89900","total_fees":"12"`,
				status: order.PartiallyFilled, amount: 2, remaining: 1.5, average: 89900, cost: 44950, fee: 12, price: 90000,
			},
			{
				name:   "resized by an edit before it was read",
				submit: limit,
				read:   `"order_type":"LIMIT","status":"OPEN","time_in_force":"GOOD_UNTIL_CANCELLED","order_configuration":{"limit_limit_gtc":{"base_size":"3","limit_price":"90000"}},"filled_size":"0.5","filled_value":"44950","average_filled_price":"89900","total_fees":"12"`,
				status: order.PartiallyFilled, amount: 3, remaining: 2.5, average: 89900, cost: 44950, fee: 12, price: 90000,
			},
			{
				name:   "repriced by an edit before it was read",
				submit: limit,
				read:   `"order_type":"LIMIT","status":"OPEN","time_in_force":"GOOD_UNTIL_CANCELLED","order_configuration":{"limit_limit_gtc":{"base_size":"2","limit_price":"91000"}},"filled_size":"0","total_fees":"0"`,
				status: order.Open, amount: 2, remaining: 2, price: 91000,
			},
			{
				name:   "unfilled",
				submit: limit,
				read:   `"order_type":"LIMIT","status":"OPEN","time_in_force":"GOOD_UNTIL_CANCELLED","order_configuration":{"limit_limit_gtc":{"base_size":"2","limit_price":"90000"}},"filled_size":"0","total_fees":"0"`,
				status: order.Open, amount: 2, remaining: 2, price: 90000,
			},
			{
				name:   "a filled market buy sized in the quote currency",
				submit: order.Submit{Type: order.Market, QuoteAmount: 100},
				read:   `"order_type":"MARKET","status":"FILLED","time_in_force":"IMMEDIATE_OR_CANCEL","order_configuration":{"market_market_ioc":{"quote_size":"100"}},"size_in_quote":true,"filled_size":"0.001","filled_value":"99.9","average_filled_price":"99900","total_fees":"0.1"`,
				status: order.Filled, amount: 0.001, average: 99900, cost: 99.9, fee: 0.1,
			},
			{
				name:   "a filled limit buy sized in the quote currency",
				submit: order.Submit{Type: order.Limit, QuoteAmount: 100, Price: 100000},
				read:   `"order_type":"LIMIT","status":"FILLED","time_in_force":"GOOD_UNTIL_CANCELLED","order_configuration":{"limit_limit_gtc":{"quote_size":"100","limit_price":"100000"}},"size_in_quote":true,"filled_size":"0.001","filled_value":"100","average_filled_price":"100000","total_fees":"0.1"`,
				status: order.Filled, amount: 0.001, average: 100000, cost: 100, fee: 0.1, price: 100000,
			},
			{
				name:   "a partly filled limit buy sized in the quote currency",
				submit: order.Submit{Type: order.Limit, QuoteAmount: 100, Price: 100000},
				read:   `"order_type":"LIMIT","status":"OPEN","time_in_force":"GOOD_UNTIL_CANCELLED","order_configuration":{"limit_limit_gtc":{"quote_size":"100","limit_price":"100000"}},"size_in_quote":true,"filled_size":"0.0005","filled_value":"49.95","average_filled_price":"99900","total_fees":"0.05"`,
				status: order.PartiallyFilled, average: 99900, cost: 49.95, fee: 0.05, price: 100000,
			},
			{
				name:   "a stop limit order whose stop an edit moved before it was read",
				submit: order.Submit{Type: order.StopLimit, Amount: 2, Price: 90000, TriggerPrice: 89000, StopDirection: order.StopDown},
				read:   `"order_type":"STOP_LIMIT","status":"OPEN","time_in_force":"GOOD_UNTIL_CANCELLED","order_configuration":{"stop_limit_stop_limit_gtc":{"base_size":"2","limit_price":"90000","stop_price":"88500","stop_direction":"STOP_DIRECTION_STOP_DOWN"}},"filled_size":"0","total_fees":"0"`,
				status: order.Open, amount: 2, remaining: 2, price: 90000, trigger: 88500,
			},
			{
				name:   "a stop limit order an edit repriced down and its stop moved up before it was read",
				submit: order.Submit{Type: order.StopLimit, Amount: 2, Price: 90000, TriggerPrice: 89000, StopDirection: order.StopDown},
				read:   `"order_type":"STOP_LIMIT","status":"OPEN","time_in_force":"GOOD_UNTIL_CANCELLED","order_configuration":{"stop_limit_stop_limit_gtc":{"base_size":"2","limit_price":"89500","stop_price":"89200","stop_direction":"STOP_DIRECTION_STOP_DOWN"}},"filled_size":"0","total_fees":"0"`,
				status: order.Open, amount: 2, remaining: 2, price: 89500, trigger: 89200,
			},
			{
				name:   "a bracket order an edit repriced up and its stop moved down before it was read",
				submit: order.Submit{Type: order.Bracket, Amount: 2, Price: 85000, TriggerPrice: 95000},
				read:   `"order_type":"BRACKET","status":"OPEN","time_in_force":"GOOD_UNTIL_CANCELLED","order_configuration":{"trigger_bracket_gtc":{"base_size":"2","limit_price":"86000","stop_trigger_price":"94500"}},"filled_size":"0","total_fees":"0"`,
				status: order.Open, amount: 2, remaining: 2, price: 86000, trigger: 94500,
			},
			{
				name:   "a bracket order an edit repriced down and its stop moved up before it was read",
				submit: order.Submit{Type: order.Bracket, Amount: 2, Price: 85000, TriggerPrice: 95000},
				read:   `"order_type":"BRACKET","status":"OPEN","time_in_force":"GOOD_UNTIL_CANCELLED","order_configuration":{"trigger_bracket_gtc":{"base_size":"2","limit_price":"84000","stop_trigger_price":"95500"}},"filled_size":"0","total_fees":"0"`,
				status: order.Open, amount: 2, remaining: 2, price: 84000, trigger: 95500,
			},
			{
				name:   "a filled market buy priced by the caller",
				submit: order.Submit{Type: order.Market, Amount: 0.001, Price: 99000},
				read:   `"order_type":"MARKET","status":"FILLED","time_in_force":"IMMEDIATE_OR_CANCEL","order_configuration":{"market_market_ioc":{"base_size":"0.001"}},"filled_size":"0.001","filled_value":"99.9","average_filled_price":"99900","total_fees":"0.1"`,
				status: order.Filled, amount: 0.001, average: 99900, cost: 99.9, fee: 0.1, price: 99000,
			},
			{
				name:   "a stop limit order read with a configuration this package does not decode",
				submit: order.Submit{Type: order.StopLimit, Amount: 2, Price: 90000, TriggerPrice: 89000, StopDirection: order.StopDown},
				read:   `"order_type":"STOP_LIMIT","status":"OPEN","time_in_force":"GOOD_UNTIL_CANCELLED","order_configuration":{},"filled_size":"0","total_fees":"0"`,
				status: order.Open, amount: 2, price: 90000, trigger: 89000,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				const orderID = "c7a1b2d3-4e5f-4a6b-9c8d-7e6f5a4b3c2d"
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body string
					switch r.Method + " " + r.URL.Path {
					case http.MethodPost + " /api/v3/brokerage/orders":
						body = `{"success":true,"success_response":{"order_id":"` + orderID + `","product_id":"BTC-USD","side":"BUY","client_order_id":"gct-read"}}`
					case http.MethodGet + " /api/v3/brokerage/orders/historical/" + orderID:
						body = `{"order":{"order_id":"` + orderID + `","product_id":"BTC-USD","product_type":"SPOT","side":"BUY",` + tc.read + `}}`
					default:
						assert.Failf(t, "SubmitOrder should only place the order and read it", "%s %s", r.Method, r.URL.Path)
						http.NotFound(w, r)
						return
					}
					_, err := w.Write([]byte(body))
					assert.NoError(t, err, "writing the response should not error")
				}))
				s := tc.submit
				s.Exchange, s.Pair, s.AssetType, s.Side, s.ClientOrderID, s.RetrieveFees = ex.Name, currency.NewBTCUSD(), asset.Spot, order.Buy, "gct-read", true
				resp, err := ex.SubmitOrder(t.Context(), &s)
				require.NoError(t, err, "SubmitOrder must not error reading the order")
				assert.Equal(t, tc.status, resp.Status, "SubmitOrder should return the status of the order it read")
				assert.Equal(t, tc.amount, resp.Amount, "SubmitOrder should return the size of the order it read")
				assert.Equal(t, tc.remaining, resp.RemainingAmount, "SubmitOrder should return what remains of the order it read")
				assert.Equal(t, tc.average, resp.AverageExecutedPrice, "SubmitOrder should return the average price the order it read filled at")
				assert.Equal(t, tc.cost, resp.Cost, "SubmitOrder should return what the order it read cost")
				assert.Equal(t, tc.fee, resp.Fee, "SubmitOrder should return the fees of the order it read")
				assert.Equal(t, tc.price, resp.Price, "SubmitOrder should return the price of the order it read")
				assert.Equal(t, tc.trigger, resp.TriggerPrice, "SubmitOrder should return the trigger price of the order it read")
			})
		}
	})

	t.Run("refuses a stop limit or bracket order given a quote amount, or without a limit or trigger price", func(t *testing.T) {
		t.Parallel()
		var creates atomic.Int32
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			creates.Add(1)
			_, err := w.Write([]byte(`{"success":true,"success_response":{"order_id":"o","product_id":"BTC-USD","side":"BUY","client_order_id":"c"}}`))
			assert.NoError(t, err, "writing the response should not error")
		}))
		// The cases share ex and creates, which the check after them reads, so they run in order
		for _, tc := range []struct {
			name string
			s    order.Submit
			err  error
		}{
			{"stop limit order", order.Submit{Type: order.StopLimit, Side: order.Buy, QuoteAmount: 100, Price: 90000, TriggerPrice: 89000, StopDirection: order.StopUp}, order.ErrAmountMustBeSet},
			{"bracket order", order.Submit{Type: order.Bracket, Side: order.Sell, QuoteAmount: 100, Price: 90000, TriggerPrice: 80000}, order.ErrAmountMustBeSet},
			{"stop limit order also given a base size", order.Submit{Type: order.StopLimit, Side: order.Buy, Amount: 1, QuoteAmount: 100, Price: 90000, TriggerPrice: 89000, StopDirection: order.StopUp}, errQuoteAmountNotSupported},
			{"bracket order also given a base size", order.Submit{Type: order.Bracket, Side: order.Sell, Amount: 1, QuoteAmount: 100, Price: 90000, TriggerPrice: 80000}, errQuoteAmountNotSupported},
			{"stop limit order without a limit price", order.Submit{Type: order.StopLimit, Side: order.Buy, Amount: 1, TriggerPrice: 89000, StopDirection: order.StopUp}, order.ErrPriceMustBeSetIfLimitOrder},
			{"bracket order with a negative limit price", order.Submit{Type: order.Bracket, Side: order.Sell, Amount: 1, Price: -0.25, TriggerPrice: 80000}, order.ErrPriceMustBeSetIfLimitOrder},
			{"stop limit order without a trigger price", order.Submit{Type: order.StopLimit, Side: order.Buy, Amount: 1, Price: 90000, StopDirection: order.StopUp}, errTriggerPriceRequired},
			{"bracket order with a negative trigger price", order.Submit{Type: order.Bracket, Side: order.Sell, Amount: 1, Price: 90000, TriggerPrice: -0.25}, errTriggerPriceRequired},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s := tc.s
				s.Exchange, s.Pair, s.AssetType = ex.Name, currency.NewBTCUSD(), asset.Spot
				_, err := ex.SubmitOrder(t.Context(), &s)
				assert.ErrorIsf(t, err, tc.err, "SubmitOrder should refuse the %s", tc.name)
			})
		}
		assert.Zero(t, creates.Load(), "SubmitOrder should not send a stop limit or bracket order it refuses")
	})

	t.Run("sends both sizes of an Advanced Trade market or limit order given both", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name          string
			orderType     order.Type
			side          order.Side
			timeInForce   order.TimeInForce
			configuration string
		}{
			{"market buy", order.Market, order.Buy, order.UnknownTIF, "market_market_ioc"},
			{"market sell", order.Market, order.Sell, order.UnknownTIF, "market_market_ioc"},
			{"FOK market buy", order.Market, order.Buy, order.FillOrKill, "market_market_fok"},
			{"limit buy", order.Limit, order.Buy, order.UnknownTIF, "limit_limit_gtc"},
			{"limit sell", order.Limit, order.Sell, order.UnknownTIF, "limit_limit_gtc"},
			{"FOK limit buy", order.Limit, order.Buy, order.FillOrKill, "limit_limit_fok"},
			{"post only limit sell", order.Limit, order.Sell, order.GoodTillCancel | order.PostOnly, "limit_limit_gtc"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var mu sync.Mutex
				var sent []map[string]map[string]any
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var req struct {
						ClientOrderID      string                    `json:"client_order_id"`
						ProductID          string                    `json:"product_id"`
						Side               string                    `json:"side"`
						OrderConfiguration map[string]map[string]any `json:"order_configuration"`
					}
					if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req), "the order should decode") {
						return
					}
					mu.Lock()
					sent = append(sent, req.OrderConfiguration)
					mu.Unlock()
					_, err := w.Write([]byte(`{"success":true,"success_response":{"order_id":"both-1","product_id":"` + req.ProductID + `","side":"` + req.Side + `","client_order_id":"` + req.ClientOrderID + `"}}`))
					assert.NoError(t, err, "writing the response should not error")
				}))
				s := order.Submit{Exchange: ex.Name, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Type: tc.orderType, Side: tc.side, TimeInForce: tc.timeInForce, Amount: 2, QuoteAmount: 50.125}
				if tc.orderType == order.Limit {
					s.Price = 80000
				}
				resp, err := ex.SubmitOrder(t.Context(), &s)
				require.NoErrorf(t, err, "SubmitOrder must not error for a %s given both sizes", tc.name)
				mu.Lock()
				defer mu.Unlock()
				require.Lenf(t, sent, 1, "SubmitOrder must send the %s once", tc.name)
				assert.Equalf(t, "2", sent[0][tc.configuration]["base_size"], "SubmitOrder should send the %s's base size", tc.name)
				assert.Equalf(t, "50.125", sent[0][tc.configuration]["quote_size"], "SubmitOrder should send the %s's quote size", tc.name)
				assert.Equalf(t, 2.0, resp.Amount, "SubmitOrder should report the %s's base size", tc.name)
				assert.Equalf(t, 50.125, resp.QuoteAmount, "SubmitOrder should report the %s's quote size", tc.name)
			})
		}
	})

	t.Run("reports the amount the gateway accepted", func(t *testing.T) {
		t.Parallel()
		// The gateway reduces a reduce only order to the position it closes
		ex, _ := newDerivativesMethodServer(t, func(receivedJSONRPC) string {
			return `{"jsonrpc":"2.0","result":{"order":{"order_id":"USDC-20","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":90000,"amount":0.5,"filled_amount":0,"reduce_only":true,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000},"trades":[]}}`
		})
		resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: testUSDCPerpetual, AssetType: asset.USDCMarginedFutures, Side: order.Sell, Type: order.Limit, Amount: 1, Price: 90000, ReduceOnly: true})
		require.NoError(t, err, "SubmitOrder must not error")
		assert.Equal(t, 0.5, resp.Amount, "SubmitOrder should report the amount the gateway accepted")
		assert.Equal(t, 0.5, resp.RemainingAmount, "SubmitOrder should report the accepted amount remaining")
	})

	t.Run("returns an Advanced Trade placement it cannot confirm", func(t *testing.T) {
		t.Parallel()
		const orderID = "d4c3b2a1-0f9e-4d8c-8b7a-6f5e4d3c2b1a"
		read := func(status string) string {
			return `{"order":{"order_id":"` + orderID + `","product_id":"BTC-USD","product_type":"SPOT","side":"BUY","status":"` + status + `","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"70000.44"}},"filled_size":"0","total_fees":"0"}}`
		}
		for _, tc := range []struct {
			name         string
			createStatus int
			create, read string
			err          error
			refusal      *APIError
			placed       bool
		}{
			{
				name:         "returns Coinbase's refusal to create the order",
				createStatus: http.StatusOK,
				create:       `{"success":false,"error_response":{"error":"INSUFFICIENT_FUND","message":"Insufficient balance in source account","error_details":"","preview_failure_reason":"PREVIEW_INSUFFICIENT_FUND"},"order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"70000.44","post_only":false}}}`,
				read:         read(OrderStatusOpen),
				err:          errOrderNotCreated,
			},
			{
				name:         "returns a refused placement request",
				createStatus: http.StatusBadRequest,
				create:       `{"error":"INVALID_ARGUMENT","error_details":"Invalid limit price","message":"Invalid limit price"}`,
				read:         read(OrderStatusOpen),
				err:          request.ErrAuthRequestFailed,
				refusal:      &APIError{ErrorType: "INVALID_ARGUMENT", Message: "Invalid limit price", ErrorDetails: "Invalid limit price"},
			},
			{
				name:         "reports a reply without the created order",
				createStatus: http.StatusOK,
				create:       `{"success":true}`,
				read:         read(OrderStatusOpen),
				err:          common.ErrNoResponse,
			},
			{
				name:         "refuses a reply without the order's ID",
				createStatus: http.StatusOK,
				create:       `{"success":true,"success_response":{"order_id":"","product_id":"BTC-USD","side":"BUY","client_order_id":"gct-unconfirmed"}}`,
				read:         read(OrderStatusOpen),
				err:          order.ErrOrderIDNotSet,
			},
			{
				name:         "returns the placed order with a status it cannot read",
				createStatus: http.StatusOK,
				create:       `{"success":true,"success_response":{"order_id":"` + orderID + `","product_id":"BTC-USD","side":"BUY","client_order_id":"gct-unconfirmed"}}`,
				read:         read("ARCHIVED"),
				err:          order.ErrUnsupportedStatusType,
				placed:       true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var creates, reads atomic.Int32
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					status, body := http.StatusOK, tc.read
					switch r.Method + " " + r.URL.Path {
					case http.MethodPost + " /api/v3/brokerage/orders":
						creates.Add(1)
						status, body = tc.createStatus, tc.create
					case http.MethodGet + " /api/v3/brokerage/orders/historical/" + orderID:
						reads.Add(1)
					default:
						assert.Failf(t, "SubmitOrder should only place the order and read it", "%s %s", r.Method, r.URL.Path)
						http.NotFound(w, r)
						return
					}
					w.WriteHeader(status)
					_, err := w.Write([]byte(body))
					assert.NoError(t, err, "writing the response should not error")
				}))
				resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Amount: 1, Price: 70000.44, ClientOrderID: "gct-unconfirmed", RetrieveFees: true})
				require.ErrorIs(t, err, tc.err, "SubmitOrder must return why it cannot confirm the order")
				if tc.refusal != nil {
					var refusal *APIError
					require.ErrorAs(t, err, &refusal, "SubmitOrder must return Coinbase's error")
					assert.Equal(t, tc.refusal, refusal, "SubmitOrder should return Coinbase's refusal")
				}
				assert.Equal(t, int32(1), creates.Load(), "SubmitOrder should place the order once")
				if tc.placed {
					require.NotNil(t, resp, "SubmitOrder must return the placed order when its state cannot be read")
					assert.Equal(t, orderID, resp.OrderID, "SubmitOrder should return the placed order's ID")
					assert.Equal(t, int32(1), reads.Load(), "SubmitOrder should read the placed order once")
					return
				}
				assert.Nil(t, resp, "SubmitOrder should return no order it cannot confirm")
				assert.Zero(t, reads.Load(), "SubmitOrder should not read an order it cannot confirm")
			})
		}
	})

	t.Run("returns a gateway placement it cannot confirm", func(t *testing.T) {
		t.Parallel()
		gatewayOrder := func(orderID, state, filled string) string {
			return `{"order_id":"` + orderID + `","order_state":"` + state + `","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.002,"filled_amount":` + filled + `,"label":"gct-placed","creation_timestamp":1792281600000,"last_update_timestamp":1792281600000}`
		}
		gatewayTrade := func(tradeID, orderType string) string {
			return `{"trade_id":"` + tradeID + `","trade_seq":1,"timestamp":1792281600000,"instrument_name":"BTC_USDC-PERPETUAL","order_id":"USDC-30","direction":"buy","order_type":"` + orderType + `","price":80000,"amount":0.001,"fee":0.04,"fee_currency":"USDC","liquidity":"T"}`
		}
		placement := func(o string, trades ...string) string {
			return `{"jsonrpc":"2.0","result":{"order":` + o + `,"trades":[` + strings.Join(trades, ",") + `]}}`
		}
		for _, tc := range []struct {
			name     string
			leverage float64
			quote    float64
			reply    string
			err      error
			refusal  *DerivativesError
			sent     int
		}{
			{
				name:     "refuses an order the gateway cannot take before sending it",
				leverage: 2,
				reply:    placement(gatewayOrder("USDC-30", DerivativesOrderStateOpen, "0")),
				err:      order.ErrSubmitLeverageNotSupported,
			},
			{
				name:  "refuses an order given a quote amount before sending it",
				quote: 40,
				reply: placement(gatewayOrder("USDC-30", DerivativesOrderStateOpen, "0")),
				err:   errQuoteAmountNotSupported,
			},
			{
				name:    "returns the gateway's refusal to place the order",
				reply:   `{"jsonrpc":"2.0","error":{"code":10009,"message":"not_enough_funds"}}`,
				err:     request.ErrAuthRequestFailed,
				refusal: &DerivativesError{Code: 10009, Message: "not_enough_funds"},
				sent:    1,
			},
			{
				name:  "reports a placed order it cannot read",
				reply: placement(gatewayOrder("USDC-30", "lost", "0")),
				err:   errDerivativesUnknownOrderState,
				sent:  1,
			},
			{
				name:  "reports a placement reply without the order's ID",
				reply: placement(gatewayOrder("", DerivativesOrderStateOpen, "0")),
				err:   order.ErrOrderIDNotSet,
				sent:  1,
			},
			{
				name:  "reports a placement trade it cannot read",
				reply: placement(gatewayOrder("USDC-30", DerivativesOrderStateFilled, "0.002"), gatewayTrade("USDC-T30", DerivativesOrderTypeLimit), gatewayTrade("USDC-T31", "teleport")),
				err:   order.ErrUnrecognisedOrderType,
				sent:  1,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
					if req.Method == derivativesBuyMethod {
						return tc.reply
					}
					assert.Failf(t, "SubmitOrder should only place the order", "sent %s", req.Method)
					return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
				})
				_, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: testUSDCPerpetual, AssetType: asset.USDCMarginedFutures, Side: order.Buy, Type: order.Limit, Amount: 0.002, Price: 80000, ClientOrderID: "gct-placed", Leverage: tc.leverage, QuoteAmount: tc.quote})
				require.ErrorIs(t, err, tc.err, "SubmitOrder must return why it cannot confirm the order")
				if tc.refusal != nil {
					var refusal *DerivativesError
					require.ErrorAs(t, err, &refusal, "SubmitOrder must return the gateway's error")
					assert.Equal(t, tc.refusal, refusal, "SubmitOrder should return the gateway's refusal")
				}
				assert.Len(t, sent(), tc.sent, "SubmitOrder should place the order only when it can send it")
			})
		}
	})

	t.Run("sums the fees of the trades a gateway placement made", func(t *testing.T) {
		t.Parallel()
		// The order filled at once in two trades, whose fees differ
		ex, _ := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
			if req.Method == derivativesBuyMethod {
				return `{"jsonrpc":"2.0","result":{"order":{"order_id":"USDC-31","order_state":"filled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80010,"amount":0.002,"filled_amount":0.002,"average_price":80002.5,"label":"gct-fees","creation_timestamp":1792281600000,"last_update_timestamp":1792281600001},"trades":[` +
					`{"trade_id":"USDC-T1","trade_seq":1,"timestamp":1792281600001,"instrument_name":"BTC_USDC-PERPETUAL","order_id":"USDC-31","direction":"buy","order_type":"limit","price":80000,"amount":0.0015,"fee":0.06,"fee_currency":"USDC","liquidity":"T"},` +
					`{"trade_id":"USDC-T2","trade_seq":2,"timestamp":1792281600001,"instrument_name":"BTC_USDC-PERPETUAL","order_id":"USDC-31","direction":"buy","order_type":"limit","price":80010,"amount":0.0005,"fee":0.02,"fee_currency":"USDC","liquidity":"T"}]}}`
			}
			assert.Failf(t, "SubmitOrder should only place the order", "sent %s", req.Method)
			return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
		})
		resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: testUSDCPerpetual, AssetType: asset.USDCMarginedFutures, Side: order.Buy, Type: order.Limit, TimeInForce: order.GoodTillCancel, MarginType: margin.Multi, Amount: 0.002, Price: 80010, ClientOrderID: "gct-fees"})
		require.NoError(t, err, "SubmitOrder must not error")
		exp := &order.SubmitResponse{
			Exchange:             ex.Name,
			Type:                 order.Limit,
			Side:                 order.Buy,
			Pair:                 testUSDCPerpetual,
			AssetType:            asset.USDCMarginedFutures,
			TimeInForce:          order.GoodTillCancel,
			Price:                80010,
			Amount:               0.002,
			ClientOrderID:        "gct-fees",
			AverageExecutedPrice: 80002.5,
			LastUpdated:          time.UnixMilli(1792281600001),
			Date:                 time.UnixMilli(1792281600000),
			Status:               order.Filled,
			OrderID:              "USDC-31",
			Trades: []order.TradeHistory{
				{Price: 80000, Amount: 0.0015, Fee: 0.06, FeeAsset: "USDC", Exchange: ex.Name, TID: "USDC-T1", Type: order.Limit, Side: order.Buy, Timestamp: time.UnixMilli(1792281600001)},
				{Price: 80010, Amount: 0.0005, Fee: 0.02, FeeAsset: "USDC", Exchange: ex.Name, TID: "USDC-T2", Type: order.Limit, Side: order.Buy, Timestamp: time.UnixMilli(1792281600001)},
			},
			Fee:        0.08,
			FeeAsset:   currency.USDC,
			MarginType: margin.Multi,
		}
		assert.Equal(t, exp, resp, "SubmitOrder should return the placed order with its trades and their fees summed in their fee currency")
	})
	t.Run("has a pending size lookup relay the order its fee read finds closed", func(t *testing.T) {
		t.Parallel()
		const orderID = "aaaaaaaa-1111-2222-3333-444444444444"
		row := func(status, filled string) string {
			return `{"order_id":"` + orderID + `","product_id":"BTC-USD","product_type":"SPOT","side":"SELL","status":"` + status + `","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"` + filled +
				`","size_in_quote":false,"order_configuration":{"limit_limit_gtc":{"base_size":"0.5","limit_price":"90000"}}}`
		}
		for _, tc := range []struct {
			filled string
			status order.Status
		}{{"0", order.Cancelled}, {"0.1", order.PartiallyFilledCancelled}} {
			t.Run("having executed "+tc.filled, func(t *testing.T) {
				t.Parallel()
				posting, created, listing, release := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
				postingOnce, createdOnce := sync.OnceFunc(func() { close(posting) }), sync.OnceFunc(func() { close(created) })
				listingOnce, releaseOnce := sync.OnceFunc(func() { close(listing) }), sync.OnceFunc(func() { close(release) })
				t.Cleanup(createdOnce)
				t.Cleanup(releaseOnce)
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body string
					switch r.Method + " " + r.URL.Path {
					case http.MethodGet + " /api/v3/brokerage/orders/historical/batch":
						listingOnce()
						if !awaitRelease(t, r, release) {
							return
						}
						// The list read the order before its cancellation
						body = `{"orders":[` + row(OrderStatusOpen, "0") + `],"has_next":false,"cursor":""}`
					case http.MethodPost + " /api/v3/brokerage/orders":
						postingOnce()
						if !awaitRelease(t, r, created) {
							return
						}
						body = `{"success":true,"success_response":{"order_id":"` + orderID + `","product_id":"BTC-USD","side":"SELL","client_order_id":"gct-fee-read"}}`
					case http.MethodGet + " /api/v3/brokerage/orders/historical/" + orderID:
						body = `{"order":` + row(OrderStatusCancelled, tc.filled) + `}`
					default:
						assert.Failf(t, "SubmitOrder should place and read the order, and the user channel look it up", "%s %s", r.Method, r.URL.Path)
						http.NotFound(w, r)
						return
					}
					_, err := w.Write([]byte(body))
					assert.NoError(t, err, "writing the response should not error")
				}))
				type submitted struct {
					resp *order.SubmitResponse
					err  error
				}
				submitting := make(chan submitted, 1)
				go func() {
					resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: order.Sell, Type: order.Limit, Amount: 0.5, Price: 90000, ClientOrderID: "gct-fee-read", RetrieveFees: true})
					submitting <- submitted{resp: resp, err: err}
				}()
				// Coinbase reports an order it accepts open, which can be before its reply to the create request
				awaitClosed(t, posting, "SubmitOrder must send the order")
				require.NoError(t, handleUser(t, ex, userOrderEnvelope(orderID, OrderTypeLimit, OrderStatusOpen, "0", "0.5")), "wsHandleUser must not error")
				awaitClosed(t, listing, "the order must be looked up")
				require.Len(t, relayed[[]order.Detail](ex), 1, "the user channel must relay the order as reported")
				createdOnce()
				var result submitted
				select {
				case result = <-submitting:
				case <-time.After(30 * time.Second):
					require.FailNow(t, "SubmitOrder must return once the order is created")
				}
				require.NoError(t, result.err, "SubmitOrder must not error")
				require.Equal(t, tc.status, result.resp.Status, "SubmitOrder must read the order cancelled")
				releaseOnce()
				awaitLookupsSettled(t, ex)
				got := relayed[[]order.Detail](ex)
				require.Len(t, got, 1, "the lookup must relay the order")
				require.Len(t, got[0], 1, "the lookup must relay the order alone")
				assert.Equal(t, tc.status, got[0][0].Status, "the lookup should relay the order as the fee read found it")
				assert.Equal(t, 0.5, got[0][0].Amount, "the lookup should relay the size the fee read found")
			})
		}
	})

	t.Run("keeps the quote size of an order its fee read finds closed while it is not looked up", func(t *testing.T) {
		t.Parallel()
		// Another order's lookup is held throughout, so the order's own lookup decides, not any other
		const orderID, otherID = "aaaaaaaa-1111-2222-3333-666666666666", "aaaaaaaa-1111-2222-3333-777777777777"
		listing, release := make(chan struct{}), make(chan struct{})
		listingOnce, releaseOnce := sync.OnceFunc(func() { close(listing) }), sync.OnceFunc(func() { close(release) })
		t.Cleanup(releaseOnce)
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body string
			switch r.Method + " " + r.URL.Path {
			case http.MethodGet + " /api/v3/brokerage/orders/historical/batch":
				assert.Equal(t, []string{otherID}, r.URL.Query()["order_ids"], "the user channel should look up only the other order")
				listingOnce()
				if !awaitRelease(t, r, release) {
					return
				}
				body = listedOrder(otherID, "1")
			case http.MethodPost + " /api/v3/brokerage/orders":
				body = `{"success":true,"success_response":{"order_id":"` + orderID + `","product_id":"BTC-USD","side":"BUY","client_order_id":"gct-quote-read"}}`
			case http.MethodGet + " /api/v3/brokerage/orders/historical/" + orderID:
				body = `{"order":{"order_id":"` + orderID + `","product_id":"BTC-USD","product_type":"SPOT","side":"BUY","status":"CANCELLED","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","size_in_quote":true,"order_configuration":{"limit_limit_gtc":{"quote_size":"100","limit_price":"90000"}}}}`
			default:
				assert.Failf(t, "SubmitOrder should place and read the order, and the user channel look up the other", "%s %s", r.Method, r.URL.Path)
				http.NotFound(w, r)
				return
			}
			_, err := w.Write([]byte(body))
			assert.NoError(t, err, "writing the response should not error")
		}))
		require.NoError(t, handleUser(t, ex, userOrderEnvelope(otherID, OrderTypeLimit, OrderStatusOpen, "0", "1")), "wsHandleUser must not error for the other order")
		awaitClosed(t, listing, "the other order must be looked up")
		require.Len(t, relayed[[]order.Detail](ex), 1, "the user channel must relay the other order as reported")
		resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, QuoteAmount: 100, Price: 90000, ClientOrderID: "gct-quote-read", RetrieveFees: true})
		require.NoError(t, err, "SubmitOrder must not error")
		require.Equal(t, order.Cancelled, resp.Status, "SubmitOrder must read the order cancelled")
		require.NoError(t, handleUser(t, ex, userOrderEnvelope(orderID, OrderTypeLimit, OrderStatusCancelled, "0", "100")), "wsHandleUser must not error for the order's cancellation")
		got := relayed[[]order.Detail](ex)
		require.Len(t, got, 1, "the user channel must relay the cancellation")
		require.Len(t, got[0], 1, "the user channel must relay the cancellation alone")
		assert.Equal(t, 100.0, got[0][0].QuoteAmount, "the user channel should relay the quote size SubmitOrder recorded")
		releaseOnce()
		awaitLookupsSettled(t, ex)
	})
}

func TestNamesAnotherOrder(t *testing.T) {
	t.Parallel()
	btcUSDC := currency.NewPair(currency.BTC, currency.USDC)
	limit := &LimitLimitGTCRequest{BaseSize: 1, LimitPrice: 90000}
	market := &MarketMarketIOCRequest{QuoteSize: 100}
	stopLimit := &StopLimitStopLimitGTCRequest{BaseSize: 1, LimitPrice: 90000, StopPrice: 89000, StopDirection: StopDirectionStopUp}
	bracket := &TriggerBracketGTCRequest{BaseSize: 1, LimitPrice: 95000, StopTriggerPrice: 85000}
	for _, tc := range []struct {
		name          string
		a             asset.Item
		p             currency.Pair
		requested     OrderConfigurationRequest
		product, side string
		replied       *OrderConfiguration
		exp           bool
	}{
		{"the same order", asset.Spot, currency.NewBTCUSD(), limit, "BTC-USD", OrderSideBuy, &OrderConfiguration{LimitLimitGTC: &LimitLimitGTC{BaseSize: 1, LimitPrice: 90000}}, false},
		{"the same size in decimals", asset.Spot, currency.NewBTCUSD(), &LimitLimitGTCRequest{BaseSize: 0.1, LimitPrice: 90000}, "BTC-USD", OrderSideBuy, &OrderConfiguration{LimitLimitGTC: &LimitLimitGTC{BaseSize: 0.1, LimitPrice: 90000}}, false},
		{"the same size but for rounding", asset.Spot, currency.NewBTCUSD(), &LimitLimitGTCRequest{BaseSize: 0.3, LimitPrice: 90000}, "BTC-USD", OrderSideBuy, &OrderConfiguration{LimitLimitGTC: &LimitLimitGTC{BaseSize: 0.30000000000000004, LimitPrice: 90000}}, false},
		{"another side", asset.Spot, currency.NewBTCUSD(), limit, "BTC-USD", OrderSideSell, nil, true},
		{"no side", asset.Spot, currency.NewBTCUSD(), limit, "BTC-USD", "", nil, false},
		{"another product", asset.Spot, currency.NewBTCUSD(), limit, "ETH-USD", OrderSideBuy, nil, true},
		{"no product", asset.Spot, currency.NewBTCUSD(), limit, "", OrderSideBuy, nil, false},
		{"a product ID that is no pair", asset.Spot, currency.NewBTCUSD(), limit, "BTCUSD", OrderSideBuy, nil, false},
		// A USDC alias trades on its USD product's book, which a reply could name in its place
		{"the product of an alias's book", asset.Spot, btcUSDC, limit, "BTC-USD", OrderSideBuy, nil, false},
		{"an alias of the product's book", asset.Spot, currency.NewBTCUSD(), limit, "BTC-USDC", OrderSideBuy, nil, false},
		{"another US derivative", asset.Futures, testFuturesPair, limit, "BIT-30OCT26-CDE", OrderSideBuy, nil, true},
		{"no configuration requested", asset.Spot, currency.NewBTCUSD(), nil, "BTC-USD", OrderSideBuy, &OrderConfiguration{LimitLimitGTC: &LimitLimitGTC{BaseSize: 2}}, false},
		{"a nil configuration requested", asset.Spot, currency.NewBTCUSD(), (*LimitLimitGTCRequest)(nil), "BTC-USD", OrderSideBuy, &OrderConfiguration{LimitLimitGTC: &LimitLimitGTC{BaseSize: 2}}, false},
		{"a configuration that cannot be sent", asset.Spot, currency.NewBTCUSD(), &LimitLimitGTCRequest{BaseSize: -1}, "BTC-USD", OrderSideBuy, &OrderConfiguration{LimitLimitGTC: &LimitLimitGTC{BaseSize: 2}}, false},
		{"another base size", asset.Spot, currency.NewBTCUSD(), limit, "BTC-USD", OrderSideBuy, &OrderConfiguration{LimitLimitGTC: &LimitLimitGTC{BaseSize: 2, LimitPrice: 90000}}, true},
		{"another base size, both below one", asset.Spot, currency.NewBTCUSD(), &LimitLimitGTCRequest{BaseSize: 0.5, LimitPrice: 90000}, "BTC-USD", OrderSideBuy, &OrderConfiguration{LimitLimitGTC: &LimitLimitGTC{BaseSize: 0.25, LimitPrice: 90000}}, true},
		{"another limit price", asset.Spot, currency.NewBTCUSD(), limit, "BTC-USD", OrderSideBuy, &OrderConfiguration{LimitLimitGTC: &LimitLimitGTC{BaseSize: 1, LimitPrice: 80000}}, true},
		{"no size or price", asset.Spot, currency.NewBTCUSD(), limit, "BTC-USD", OrderSideBuy, &OrderConfiguration{LimitLimitGTC: &LimitLimitGTC{}}, false},
		{"another quote size", asset.Spot, currency.NewBTCUSD(), market, "BTC-USD", OrderSideBuy, &OrderConfiguration{MarketMarketIOC: &MarketMarketIOC{QuoteSize: 50}}, true},
		{"a size the request leaves out", asset.Spot, currency.NewBTCUSD(), market, "BTC-USD", OrderSideBuy, &OrderConfiguration{MarketMarketIOC: &MarketMarketIOC{QuoteSize: 100, BaseSize: 0.001}}, false},
		{"another stop price", asset.Spot, currency.NewBTCUSD(), stopLimit, "BTC-USD", OrderSideBuy, &OrderConfiguration{StopLimitStopLimitGTC: &StopLimitStopLimitGTC{BaseSize: 1, LimitPrice: 90000, StopPrice: 88000}}, true},
		{"the same stop price", asset.Spot, currency.NewBTCUSD(), stopLimit, "BTC-USD", OrderSideBuy, &OrderConfiguration{StopLimitStopLimitGTC: &StopLimitStopLimitGTC{BaseSize: 1, LimitPrice: 90000, StopPrice: 89000}}, false},
		{"another trigger price", asset.Spot, currency.NewBTCUSD(), bracket, "BTC-USD", OrderSideBuy, &OrderConfiguration{TriggerBracketGTC: &TriggerBracketGTC{BaseSize: 1, LimitPrice: 95000, StopTriggerPrice: 84000}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			req := &CreateOrderRequest{ProductID: tc.p.Format(productIDFormat).String(), Side: OrderSideBuy, OrderConfiguration: tc.requested}
			created := &CreateOrderResponse{SuccessResponse: &CreateOrderSuccess{ProductID: tc.product, Side: tc.side}, OrderConfiguration: tc.replied}
			assert.Equalf(t, tc.exp, ex.namesAnotherOrder(tc.a, tc.p, req, created), "namesAnotherOrder should report whether a reply naming %s names another order", tc.name)
		})
	}
}

func TestPlacedOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		cancelled   bool
		cancelAfter time.Duration
	}{
		{name: "stops waiting when its context has ended", cancelled: true},
		{name: "stops waiting when its context ends during the wait", cancelAfter: 50 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			// The read runs aside, so a delay that ignores its context fails the test rather than running until go
			// test's timeout
			placed := make(chan error, 1)
			go func() {
				_, err := e.placedOrder(ctx, "b6f0a1c2-3d4e-4f50-8a6b-7c8d9e0f1a2b", time.Hour)
				placed <- err
			}()
			if tc.cancelAfter > 0 {
				timer := time.AfterFunc(tc.cancelAfter, cancel)
				defer timer.Stop()
			}
			select {
			case err := <-placed:
				assert.ErrorIs(t, err, context.Canceled, "placedOrder should stop waiting when its context ends")
				assert.ErrorIs(t, ctx.Err(), context.Canceled, "placedOrder should wait until its context ends")
			case <-time.After(30 * time.Second):
				assert.Fail(t, "placedOrder should stop waiting when its context ends")
			}
		})
	}
}

func TestCreateOrderRequest(t *testing.T) {
	t.Parallel()
	req, err := createOrderRequest(&order.Submit{Side: order.Buy, Type: order.Market, QuoteAmount: 10, RFQDisabled: true, MarginType: margin.Isolated, Leverage: 2}, "BTC-USD")
	require.NoError(t, err, "createOrderRequest must not error")
	_, err = uuid.Parse(req.ClientOrderID)
	assert.NoError(t, err, "createOrderRequest should generate a client order ID when the order has none")
	assert.Equal(t, &CreateOrderRequest{
		ClientOrderID:      req.ClientOrderID,
		ProductID:          "BTC-USD",
		Side:               OrderSideBuy,
		OrderConfiguration: &MarketMarketIOCRequest{QuoteSize: 10},
		Leverage:           2,
		MarginType:         OrderMarginTypeIsolated,
		SORPreference:      SORPreferenceDisabled,
	}, req, "createOrderRequest should convert the order")
	req, err = createOrderRequest(&order.Submit{Side: order.Sell, Type: order.Limit, Amount: 1, Price: 2, ClientOrderID: "mine"}, "BTC-USD")
	require.NoError(t, err, "createOrderRequest must not error for a sell")
	assert.Equal(t, "mine", req.ClientOrderID, "createOrderRequest should keep the order's client order ID")
	assert.Equal(t, OrderSideSell, req.Side, "createOrderRequest should sell")
	_, err = createOrderRequest(&order.Submit{Side: order.UnknownSide, Type: order.Market}, "BTC-USD")
	assert.ErrorIs(t, err, order.ErrSideIsInvalid, "createOrderRequest should refuse an unknown side")
	_, err = createOrderRequest(&order.Submit{Side: order.Buy, Type: order.TrailingStop}, "BTC-USD")
	assert.ErrorIs(t, err, order.ErrUnsupportedOrderType, "createOrderRequest should refuse an unsupported order type")
	_, err = createOrderRequest(&order.Submit{Side: order.Buy, Type: order.Market, MarginType: margin.SpotIsolated}, "BTC-USD")
	assert.ErrorIs(t, err, margin.ErrMarginTypeUnsupported, "createOrderRequest should refuse an unsupported margin type")
	_, err = createOrderRequest(&order.Submit{Side: order.Sell, Type: order.Limit, Amount: 1, Price: 2, ReduceOnly: true}, "BIP-20DEC30-CDE")
	assert.ErrorIs(t, err, errReduceOnlyNotSupported, "createOrderRequest should refuse a reduce only order, which Advanced Trade orders cannot carry")
	for _, orderType := range []order.Type{order.StopLimit, order.Bracket} {
		t.Run(orderType.String(), func(t *testing.T) {
			t.Parallel()
			_, err := createOrderRequest(&order.Submit{Side: order.Buy, Type: orderType, Amount: 1, Price: 2, TriggerPrice: 3}, "BTC-USD")
			assert.NoErrorf(t, err, "createOrderRequest should accept a %s order triggered by the last trade price", orderType)
			for _, priceType := range []order.PriceType{order.MarkPrice, order.IndexPrice, order.UnknownPriceType} {
				t.Run(subtestName(priceType.String()), func(t *testing.T) {
					t.Parallel()
					_, err := createOrderRequest(&order.Submit{Side: order.Buy, Type: orderType, Amount: 1, Price: 2, TriggerPrice: 3, TriggerPriceType: priceType}, "BTC-USD")
					assert.ErrorIsf(t, err, order.ErrUnknownPriceType, "createOrderRequest should refuse a %s order triggered by the %s, which Advanced Trade cannot select", orderType, priceType)
				})
			}
		})
	}
	// An order without a trigger has no use for a trigger price type
	for _, orderType := range []order.Type{order.Market, order.Limit} {
		t.Run(orderType.String(), func(t *testing.T) {
			t.Parallel()
			for _, priceType := range []order.PriceType{order.MarkPrice, order.IndexPrice, order.UnknownPriceType} {
				t.Run(subtestName(priceType.String()), func(t *testing.T) {
					t.Parallel()
					_, err := createOrderRequest(&order.Submit{Side: order.Buy, Type: orderType, Amount: 1, Price: 2, TriggerPriceType: priceType}, "BTC-USD")
					assert.NoErrorf(t, err, "createOrderRequest should accept a %s order with a %s trigger price type", orderType, priceType)
				})
			}
		})
	}
}

func TestAdvancedTradeSide(t *testing.T) {
	t.Parallel()
	for side, exp := range map[order.Side]string{order.Buy: OrderSideBuy, order.Bid: OrderSideBuy, order.Long: OrderSideBuy, order.Sell: OrderSideSell, order.Ask: OrderSideSell, order.Short: OrderSideSell} {
		t.Run(side.String(), func(t *testing.T) {
			t.Parallel()
			got, err := advancedTradeSide(side)
			require.NoErrorf(t, err, "advancedTradeSide must not error for %s", side)
			assert.Equalf(t, exp, got, "advancedTradeSide should convert %s", side)
		})
	}
	for _, side := range []order.Side{order.UnknownSide, order.AnySide} {
		t.Run(side.String(), func(t *testing.T) {
			t.Parallel()
			_, err := advancedTradeSide(side)
			assert.ErrorIsf(t, err, order.ErrSideIsInvalid, "advancedTradeSide should refuse %s", side)
		})
	}
}

func TestRefuseRiskControls(t *testing.T) {
	t.Parallel()
	assert.NoError(t, refuseRiskControls(&order.RiskManagementModes{}, 0), "refuseRiskControls should accept an order with no risk controls")
	legs := map[string]order.RiskManagement{
		"enabled flag":               {Enabled: true},
		"index trigger price type":   {TriggerPriceType: order.IndexPrice},
		"unknown trigger price type": {TriggerPriceType: order.UnknownPriceType},
		"price":                      {Price: 90000},
		"limit price":                {LimitPrice: 89900},
		"market order type":          {OrderType: order.Market},
	}
	for name, leg := range legs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, refuseRiskControls(&order.RiskManagementModes{TakeProfit: leg}, 0), common.ErrFunctionNotSupported, "refuseRiskControls should refuse a take profit's %s", name)
			assert.ErrorIsf(t, refuseRiskControls(&order.RiskManagementModes{StopLoss: leg}, 0), common.ErrFunctionNotSupported, "refuseRiskControls should refuse a stop loss's %s", name)
			assert.ErrorIsf(t, refuseRiskControls(&order.RiskManagementModes{StopEntry: leg}, 0), common.ErrFunctionNotSupported, "refuseRiskControls should refuse a stop entry's %s", name)
		})
	}
	assert.ErrorIs(t, refuseRiskControls(&order.RiskManagementModes{Mode: "partial"}, 0), common.ErrFunctionNotSupported, "refuseRiskControls should refuse a take profit and stop loss mode")
	for _, slippage := range []float64{math.SmallestNonzeroFloat64, 0.005, -0.005, math.NaN(), math.Inf(-1)} {
		t.Run("slippage "+strconv.FormatFloat(slippage, 'g', -1, 64), func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, refuseRiskControls(&order.RiskManagementModes{}, slippage), common.ErrFunctionNotSupported, "refuseRiskControls should refuse a slippage tolerance of %v", slippage)
		})
	}
}

func TestOrdersRefuseRiskControls(t *testing.T) { //nolint:tparallel // the cases share ex and requests in order
	t.Parallel()
	var requests atomic.Int32
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	type controls struct {
		name     string
		risk     order.RiskManagementModes
		slippage float64
	}
	// Any one field of a take profit, stop loss or stop entry asks for it
	legs := []struct {
		name string
		set  order.RiskManagement
	}{
		{"enabled flag", order.RiskManagement{Enabled: true}},
		{"mark trigger price type", order.RiskManagement{TriggerPriceType: order.MarkPrice}},
		{"index trigger price type", order.RiskManagement{TriggerPriceType: order.IndexPrice}},
		{"price", order.RiskManagement{Price: 90000}},
		{"limit price", order.RiskManagement{LimitPrice: 89900}},
		{"order type", order.RiskManagement{OrderType: order.Limit}},
	}
	slippages := []float64{math.SmallestNonzeroFloat64, 0.001, 0.5, -0.01, math.NaN(), math.Inf(1)}
	cases := make([]controls, 0, 1+3*len(legs)+len(slippages))
	cases = append(cases, controls{name: "a take profit and stop loss mode", risk: order.RiskManagementModes{Mode: "full"}})
	for _, leg := range legs {
		cases = append(cases,
			controls{name: "a take profit's " + leg.name, risk: order.RiskManagementModes{TakeProfit: leg.set}},
			controls{name: "a stop loss's " + leg.name, risk: order.RiskManagementModes{StopLoss: leg.set}},
			controls{name: "a stop entry's " + leg.name, risk: order.RiskManagementModes{StopEntry: leg.set}},
		)
	}
	for _, slippage := range slippages {
		cases = append(cases, controls{name: fmt.Sprintf("a slippage tolerance of %v", slippage), slippage: slippage})
	}
	// Every time in force an order can carry, which the order manager also passes with every modification
	timesInForce := make([]order.TimeInForce, 0, order.StopOrReduce<<1)
	for tif := range order.StopOrReduce << 1 {
		if tif.IsValid() {
			timesInForce = append(timesInForce, tif)
		}
	}
	pairs := map[asset.Item]currency.Pair{asset.Spot: currency.NewBTCUSD(), asset.Futures: testFuturesPair, asset.USDCMarginedFutures: testUSDCPerpetual, asset.CoinMarginedFutures: testCoinPerpetual}
	// The cases, and the cases within them, share ex and requests, which the check after them reads, so they run in order
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for a, p := range pairs {
				t.Run(a.String(), func(t *testing.T) {
					// Every order type either venue places, on either side
					for _, orderType := range []order.Type{order.Market, order.Limit, order.StopLimit, order.StopMarket, order.TakeProfit, order.TakeProfitLimit, order.TakeProfitMarket, order.TrailingStop, order.Bracket} {
						t.Run(orderType.String(), func(t *testing.T) {
							for _, side := range []order.Side{order.Buy, order.Sell} {
								t.Run(side.String(), func(t *testing.T) {
									s := &order.Submit{Exchange: ex.Name, Pair: p, AssetType: a, Side: side, Type: orderType, Amount: 1, Price: 80000, TriggerPrice: 79000, RiskManagementModes: tc.risk, SlippageTolerance: tc.slippage}
									_, err := ex.SubmitOrder(t.Context(), s)
									assert.ErrorIsf(t, err, common.ErrFunctionNotSupported, "SubmitOrder should refuse a %s %s %s order with %s", a, side, orderType, tc.name)
								})
							}
						})
					}
					for _, tif := range timesInForce {
						t.Run(subtestName(tif.String()), func(t *testing.T) {
							_, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: p, AssetType: a, Side: order.Buy, Type: order.Limit, TimeInForce: tif, Amount: 1, Price: 80000, RiskManagementModes: tc.risk, SlippageTolerance: tc.slippage})
							assert.ErrorIsf(t, err, common.ErrFunctionNotSupported, "SubmitOrder should refuse a %s limit order with time in force %q and %s", a, tif, tc.name)
							_, err = ex.ModifyOrder(t.Context(), &order.Modify{Exchange: ex.Name, Pair: p, AssetType: a, OrderID: "o", TimeInForce: tif, Price: 80000, Amount: 1, RiskManagementModes: tc.risk, SlippageTolerance: tc.slippage})
							assert.ErrorIsf(t, err, common.ErrFunctionNotSupported, "ModifyOrder should refuse a %s order with time in force %q and %s", a, tif, tc.name)
						})
					}
					// An edit leaving the price or the amount unset reads the order first, which the refusal must come before, an
					// edit can move a stop, and a gateway edit can find the order by its label
					for _, edit := range []struct {
						name                        string
						price, amount, triggerPrice float64
					}{{"price and amount", 80000, 1, 0}, {"amount alone", 0, 1, 0}, {"price alone", 80000, 0, 0}, {"stop moved", 80000, 1, 79000}} {
						t.Run(edit.name, func(t *testing.T) {
							for _, lookup := range []struct{ name, orderID, label string }{{"by ID", "o", ""}, {"by label", "", "c"}} {
								t.Run(lookup.name, func(t *testing.T) {
									_, err := ex.ModifyOrder(t.Context(), &order.Modify{Exchange: ex.Name, Pair: p, AssetType: a, OrderID: lookup.orderID, ClientOrderID: lookup.label, Price: edit.price, Amount: edit.amount, TriggerPrice: edit.triggerPrice, RiskManagementModes: tc.risk, SlippageTolerance: tc.slippage})
									assert.ErrorIsf(t, err, common.ErrFunctionNotSupported, "ModifyOrder should refuse a %s order %s with %s, price %v, amount %v and trigger price %v", a, cmp.Or(lookup.orderID, "labelled "+lookup.label), tc.name, edit.price, edit.amount, edit.triggerPrice)
								})
							}
						})
					}
				})
			}
		})
	}
	assert.Zero(t, requests.Load(), "SubmitOrder and ModifyOrder should send nothing for an order they refuse")
}

func TestValidateAdvancedTradeTimeInForce(t *testing.T) {
	t.Parallel()
	end := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for name, s := range map[string]order.Submit{
		"market":                           {Type: order.Market},
		"IOC market":                       {Type: order.Market, TimeInForce: order.ImmediateOrCancel},
		"FOK market":                       {Type: order.Market, TimeInForce: order.FillOrKill},
		"limit":                            {Type: order.Limit},
		"GTC post only limit":              {Type: order.Limit, TimeInForce: order.GoodTillCancel | order.PostOnly},
		"post only limit with an end time": {Type: order.Limit, TimeInForce: order.PostOnly, EndTime: end},
		"GTT limit":                        {Type: order.Limit, TimeInForce: order.GoodTillTime, EndTime: end},
		"GTD limit":                        {Type: order.Limit, TimeInForce: order.GoodTillDay, EndTime: end},
		"IOC limit":                        {Type: order.Limit, TimeInForce: order.ImmediateOrCancel},
		"FOK limit":                        {Type: order.Limit, TimeInForce: order.FillOrKill},
		"GTC stop limit":                   {Type: order.StopLimit, TimeInForce: order.GoodTillCancel},
		"stop limit with an end time":      {Type: order.StopLimit, EndTime: end},
		"GTT bracket":                      {Type: order.Bracket, TimeInForce: order.GoodTillTime, EndTime: end},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.NoErrorf(t, validateAdvancedTradeTimeInForce(&s), "validateAdvancedTradeTimeInForce should accept a %s %s order", s.TimeInForce, s.Type)
		})
	}
	for _, tc := range []struct {
		name string
		s    order.Submit
		err  error
	}{
		{"GTD limit without an end time", order.Submit{Type: order.Limit, TimeInForce: order.GoodTillDay}, common.ErrDateUnset},
		{"GTT limit without an end time", order.Submit{Type: order.Limit, TimeInForce: order.GoodTillTime}, common.ErrDateUnset},
		{"GTC market", order.Submit{Type: order.Market, TimeInForce: order.GoodTillCancel}, order.ErrUnsupportedTimeInForce},
		{"post only market", order.Submit{Type: order.Market, TimeInForce: order.PostOnly}, order.ErrUnsupportedTimeInForce},
		{"market with an end time", order.Submit{Type: order.Market, EndTime: end}, order.ErrUnsupportedTimeInForce},
		{"IOC FOK limit", order.Submit{Type: order.Limit, TimeInForce: order.ImmediateOrCancel | order.FillOrKill}, order.ErrUnsupportedTimeInForce},
		{"FOK post only limit", order.Submit{Type: order.Limit, TimeInForce: order.FillOrKill | order.PostOnly}, order.ErrUnsupportedTimeInForce},
		{"IOC limit with an end time", order.Submit{Type: order.Limit, TimeInForce: order.ImmediateOrCancel, EndTime: end}, order.ErrUnsupportedTimeInForce},
		{"GTC limit with an end time", order.Submit{Type: order.Limit, TimeInForce: order.GoodTillCancel, EndTime: end}, order.ErrUnsupportedTimeInForce},
		{"good till crossing limit", order.Submit{Type: order.Limit, TimeInForce: order.GoodTillCrossing}, order.ErrUnsupportedTimeInForce},
		{"stop or reduce limit", order.Submit{Type: order.Limit, TimeInForce: order.StopOrReduce}, order.ErrUnsupportedTimeInForce},
		{"IOC stop limit", order.Submit{Type: order.StopLimit, TimeInForce: order.ImmediateOrCancel}, order.ErrUnsupportedTimeInForce},
		{"post only bracket", order.Submit{Type: order.Bracket, TimeInForce: order.PostOnly}, order.ErrUnsupportedTimeInForce},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, validateAdvancedTradeTimeInForce(&tc.s), tc.err, "validateAdvancedTradeTimeInForce should refuse a %s %s order", tc.s.TimeInForce, tc.s.Type)
		})
	}
	_, err := orderConfigurationRequest(&order.Submit{Type: order.StopLimit, TimeInForce: order.ImmediateOrCancel, Amount: 1, Price: 2, TriggerPrice: 3})
	assert.ErrorIs(t, err, order.ErrUnsupportedTimeInForce, "orderConfigurationRequest should refuse a time in force rather than configure another")
}

// longAndShortSides are the sides an order can be placed with: each combination of the buy, bid and long flags, and
// of the sell, ask and short flags
var longAndShortSides = []order.Side{
	order.Buy, order.Bid, order.Long, order.Buy | order.Bid, order.Buy | order.Long, order.Bid | order.Long, order.Buy | order.Bid | order.Long,
	order.Sell, order.Ask, order.Short, order.Sell | order.Ask, order.Sell | order.Short, order.Ask | order.Short, order.Sell | order.Ask | order.Short,
}

func TestOrderConfigurationRequest(t *testing.T) {
	t.Parallel()
	end := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		s    order.Submit
		exp  OrderConfigurationRequest
	}{
		{"market", order.Submit{Type: order.Market, Amount: 1}, &MarketMarketIOCRequest{BaseSize: 1}},
		{"FOK market", order.Submit{Type: order.Market, Amount: 1, TimeInForce: order.FillOrKill}, &MarketMarketFOKRequest{BaseSize: 1}},
		{"limit", order.Submit{Type: order.Limit, Amount: 1, Price: 2}, &LimitLimitGTCRequest{BaseSize: 1, LimitPrice: 2}},
		{"GTC post only limit", order.Submit{Type: order.Limit, Amount: 1, Price: 2, TimeInForce: order.GoodTillCancel | order.PostOnly}, &LimitLimitGTCRequest{BaseSize: 1, LimitPrice: 2, PostOnly: true}},
		{"FOK limit", order.Submit{Type: order.Limit, Amount: 1, Price: 2, TimeInForce: order.FillOrKill}, &LimitLimitFOKRequest{BaseSize: 1, LimitPrice: 2}},
		{"IOC limit sized in the quote currency", order.Submit{Type: order.Limit, QuoteAmount: 5, Price: 2, TimeInForce: order.ImmediateOrCancel}, &SORLimitIOCRequest{QuoteSize: 5, LimitPrice: 2}},
		{"post only limit with an end time", order.Submit{Type: order.Limit, Amount: 1, Price: 2, EndTime: end, TimeInForce: order.PostOnly}, &LimitLimitGTDRequest{BaseSize: 1, LimitPrice: 2, EndTime: end, PostOnly: true}},
		{"GTD limit", order.Submit{Type: order.Limit, Amount: 1, Price: 2, EndTime: end, TimeInForce: order.GoodTillDay}, &LimitLimitGTDRequest{BaseSize: 1, LimitPrice: 2, EndTime: end}},
		{"stop limit", order.Submit{Type: order.StopLimit, Amount: 1, Price: 2, TriggerPrice: 3, StopDirection: order.StopUp}, &StopLimitStopLimitGTCRequest{BaseSize: 1, LimitPrice: 2, StopPrice: 3, StopDirection: StopDirectionStopUp}},
		{"stop limit with an end time", order.Submit{Type: order.StopLimit, Amount: 1, Price: 2, TriggerPrice: 3, EndTime: end}, &StopLimitStopLimitGTDRequest{BaseSize: 1, LimitPrice: 2, StopPrice: 3, EndTime: end, StopDirection: StopDirectionStopDown}},
		{"bracket", order.Submit{Type: order.Bracket, Amount: 1, Price: 2, TriggerPrice: 3}, &TriggerBracketGTCRequest{BaseSize: 1, LimitPrice: 2, StopTriggerPrice: 3}},
		{"GTT bracket", order.Submit{Type: order.Bracket, Amount: 1, Price: 2, TriggerPrice: 3, TimeInForce: order.GoodTillTime, EndTime: end}, &TriggerBracketGTDRequest{BaseSize: 1, LimitPrice: 2, StopTriggerPrice: 3, EndTime: end}},
		{"stop limit priced under 1", order.Submit{Type: order.StopLimit, Amount: 1, Price: 0.6125, TriggerPrice: 0.6075, StopDirection: order.StopUp}, &StopLimitStopLimitGTCRequest{BaseSize: 1, LimitPrice: 0.6125, StopPrice: 0.6075, StopDirection: StopDirectionStopUp}},
		{"bracket priced under 1", order.Submit{Type: order.Bracket, Amount: 1, Price: 0.6125, TriggerPrice: 0.5125}, &TriggerBracketGTCRequest{BaseSize: 1, LimitPrice: 0.6125, StopTriggerPrice: 0.5125}},
		{"market given both sizes", order.Submit{Type: order.Market, Amount: 2, QuoteAmount: 50}, &MarketMarketIOCRequest{BaseSize: 2, QuoteSize: 50}},
		{"FOK market given both sizes", order.Submit{Type: order.Market, Amount: 2, QuoteAmount: 50, TimeInForce: order.FillOrKill}, &MarketMarketFOKRequest{BaseSize: 2, QuoteSize: 50}},
		{"FOK market buy given both sizes", order.Submit{Type: order.Market, Side: order.Buy, Amount: 2, QuoteAmount: 50, TimeInForce: order.FillOrKill}, &MarketMarketFOKRequest{BaseSize: 2, QuoteSize: 50}},
		{"market given both sizes and a fractional quote", order.Submit{Type: order.Market, Amount: 0.5, QuoteAmount: 0.03125}, &MarketMarketIOCRequest{BaseSize: 0.5, QuoteSize: 0.03125}},
		{"limit given both sizes", order.Submit{Type: order.Limit, Amount: 2, QuoteAmount: 50, Price: 2}, &LimitLimitGTCRequest{BaseSize: 2, QuoteSize: 50, LimitPrice: 2}},
		{"FOK limit given both sizes", order.Submit{Type: order.Limit, Amount: 2, QuoteAmount: 50, Price: 2, TimeInForce: order.FillOrKill}, &LimitLimitFOKRequest{BaseSize: 2, QuoteSize: 50, LimitPrice: 2}},
		{"FOK limit buy given both sizes", order.Submit{Type: order.Limit, Side: order.Buy, Amount: 2, QuoteAmount: 50, Price: 2, TimeInForce: order.FillOrKill}, &LimitLimitFOKRequest{BaseSize: 2, QuoteSize: 50, LimitPrice: 2}},
		{"post only limit sell given both sizes", order.Submit{Type: order.Limit, Side: order.Sell, Amount: 2, QuoteAmount: 50, Price: 2, TimeInForce: order.GoodTillCancel | order.PostOnly}, &LimitLimitGTCRequest{BaseSize: 2, QuoteSize: 50, LimitPrice: 2, PostOnly: true}},
		{"IOC limit given both sizes", order.Submit{Type: order.Limit, Amount: 2, QuoteAmount: 50, Price: 2, TimeInForce: order.ImmediateOrCancel}, &SORLimitIOCRequest{BaseSize: 2, QuoteSize: 50, LimitPrice: 2}},
		{"GTD limit given both sizes", order.Submit{Type: order.Limit, Amount: 2, QuoteAmount: 50, Price: 2, EndTime: end, TimeInForce: order.GoodTillDay}, &LimitLimitGTDRequest{BaseSize: 2, QuoteSize: 50, LimitPrice: 2, EndTime: end}},
		{"market with a trigger price given both sizes", order.Submit{Type: order.Market, Amount: 2, QuoteAmount: 50, TriggerPrice: 3}, &MarketMarketIOCRequest{BaseSize: 2, QuoteSize: 50}},
		{"limit with a trigger price given both sizes", order.Submit{Type: order.Limit, Amount: 2, QuoteAmount: 50, Price: 2, TriggerPrice: 3}, &LimitLimitGTCRequest{BaseSize: 2, QuoteSize: 50, LimitPrice: 2}},
		{"limit given a quote amount equal to its value at its price", order.Submit{Type: order.Limit, Amount: 0.25, QuoteAmount: 50, Price: 200}, &LimitLimitGTCRequest{BaseSize: 0.25, QuoteSize: 50, LimitPrice: 200}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := orderConfigurationRequest(&tc.s)
			require.NoErrorf(t, err, "orderConfigurationRequest must not error for %s %s", tc.s.Type, tc.s.TimeInForce)
			assert.Equalf(t, tc.exp, got, "orderConfigurationRequest should convert a %s %s order", tc.s.Type, tc.s.TimeInForce)
		})
	}
	for _, orderType := range []order.Type{order.StopLimit, order.Bracket} {
		for _, tc := range []struct {
			name           string
			price, trigger float64
			err            error
		}{
			{"without a limit price", 0, 3, order.ErrPriceMustBeSetIfLimitOrder},
			{"with a negative limit price", -0.25, 3, order.ErrPriceMustBeSetIfLimitOrder},
			{"without a trigger price", 2, 0, errTriggerPriceRequired},
			{"with a negative trigger price", 2, -0.25, errTriggerPriceRequired},
		} {
			for expiry, endTime := range map[string]time.Time{"": {}, ", given an end time": end} {
				t.Run("refuses a "+orderType.String()+" order "+tc.name+expiry, func(t *testing.T) {
					t.Parallel()
					_, err := orderConfigurationRequest(&order.Submit{Type: orderType, Side: order.Buy, Amount: 1, Price: tc.price, TriggerPrice: tc.trigger, EndTime: endTime})
					assert.ErrorIsf(t, err, tc.err, "orderConfigurationRequest should refuse a %s order %s", orderType, tc.name)
				})
			}
		}
		for _, a := range []asset.Item{asset.Spot, asset.Futures} {
			t.Run("refuses a quote amount beside the base size of a "+a.String()+" "+orderType.String()+" order", func(t *testing.T) {
				t.Parallel()
				for _, side := range longAndShortSides {
					for _, expiry := range []struct {
						tif order.TimeInForce
						end time.Time
					}{{order.UnknownTIF, time.Time{}}, {order.GoodTillCancel, time.Time{}}, {order.UnknownTIF, end}, {order.GoodTillTime, end}, {order.GoodTillDay, end}} {
						for _, amount := range []float64{1, 0.25} {
							for _, trigger := range []float64{3, 0} {
								// The quote amounts include one equal to the amount, ones equal to the amount at the limit and
								// trigger prices and dust
								for _, quote := range []float64{50, amount, amount * 2, amount * 3, 0.004, 1e-9, math.NaN(), math.Inf(1)} {
									s := order.Submit{AssetType: a, Type: orderType, Side: side, TimeInForce: expiry.tif, EndTime: expiry.end, Amount: amount, QuoteAmount: quote, Price: 2, TriggerPrice: trigger}
									_, err := orderConfigurationRequest(&s)
									assert.ErrorIsf(t, err, errQuoteAmountNotSupported, "orderConfigurationRequest should refuse the quote amount %v beside the amount %v of a %s %s order with EndTime %s and trigger price %v", quote, amount, expiry.tif, side, expiry.end, trigger)
								}
							}
						}
					}
				}
			})
		}
	}
}

func TestOrderMarginType(t *testing.T) {
	t.Parallel()
	for marginType, exp := range map[margin.Type]string{margin.Unset: "", margin.Multi: OrderMarginTypeCross, margin.Isolated: OrderMarginTypeIsolated} {
		t.Run(subtestName(marginType.String()), func(t *testing.T) {
			t.Parallel()
			got, err := orderMarginType(marginType)
			require.NoErrorf(t, err, "orderMarginType must not error for %s", marginType)
			assert.Equalf(t, exp, got, "orderMarginType should convert %s", marginType)
		})
	}
	_, err := orderMarginType(margin.NoMargin)
	assert.ErrorIs(t, err, margin.ErrMarginTypeUnsupported, "orderMarginType should refuse an unsupported margin type")
}

func TestMarginTypeFromOrder(t *testing.T) {
	t.Parallel()
	for marginType, exp := range map[string]margin.Type{OrderMarginTypeCross: margin.Multi, OrderMarginTypeIsolated: margin.Isolated, OrderMarginTypeUnknown: margin.Unset, "": margin.Unset} {
		t.Run(subtestName(marginType), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, marginTypeFromOrder(marginType), "marginTypeFromOrder should convert %s", marginType)
		})
	}
}

func TestSubmitDerivativesOrder(t *testing.T) {
	t.Parallel()
	t.Run("places a buy", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests, canManipulateRealOrders)
		skipPrivateDerivativesWhileRecording(t, ex)
		resp, err := ex.submitDerivativesOrder(t.Context(), testWrapperDerivativesSubmit(t, ex))
		require.NoError(t, err, "submitDerivativesOrder must not error")
		assert.NotEmpty(t, resp.OrderID, "submitDerivativesOrder should return the order's ID")
		assert.Equal(t, order.Open, resp.Status, "submitDerivativesOrder should return the order's status")
	})
	sell := order.Submit{Pair: testUSDCPerpetual, AssetType: asset.USDCMarginedFutures, Side: order.Sell, Type: order.Limit, Amount: 1, Price: 90000, ReduceOnly: true, ClientOrderID: "gct-sell"}
	// placement answers a request with a sell in a state, reduced to the position it closes, and the trades it made
	placement := func(orderID, state string, trades ...string) string {
		return `{"jsonrpc":"2.0","result":{"order":{"order_id":"` + orderID + `","order_state":"` + state + `","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":90000.5,"amount":0.5,"filled_amount":0.2,"average_price":90001,"reduce_only":true,"label":"gct-sell",` +
			`"creation_timestamp":1792281600000,"last_update_timestamp":1792281600001},"trades":[` + strings.Join(trades, ",") + `]}}`
	}
	fill := func(tradeID, orderType, amount, fee string) string {
		return `{"trade_id":"` + tradeID + `","timestamp":1792281600001,"instrument_name":"BTC_USDC-PERPETUAL","order_id":"USDC-40","direction":"sell","order_type":"` + orderType + `","price":90001,"amount":` + amount + `,"fee":` + fee + `,"fee_currency":"USDC","liquidity":"M"}`
	}
	t.Run("returns a sell as the gateway placed it", func(t *testing.T) {
		t.Parallel()
		ex, sent := newDerivativesMethodServer(t, func(receivedJSONRPC) string {
			return placement("USDC-40", DerivativesOrderStateOpen, fill("USDC-T40", DerivativesOrderTypeLimit, "0.125", "0.25"), fill("USDC-T41", DerivativesOrderTypeLimit, "0.075", "0.5"))
		})
		s := sell
		s.Exchange = ex.Name
		resp, err := ex.submitDerivativesOrder(t.Context(), &s)
		require.NoError(t, err, "submitDerivativesOrder must not error")
		traded := func(tradeID string, amount, fee float64) order.TradeHistory {
			return order.TradeHistory{Price: 90001, Amount: amount, Fee: fee, FeeAsset: "USDC", Exchange: ex.Name, TID: tradeID, Type: order.Limit, Side: order.Sell, Timestamp: time.UnixMilli(1792281600001), IsMaker: true}
		}
		assert.Equal(t, &order.SubmitResponse{
			Exchange:             ex.Name,
			Type:                 order.Limit,
			Side:                 order.Sell,
			Pair:                 testUSDCPerpetual,
			AssetType:            asset.USDCMarginedFutures,
			ReduceOnly:           true,
			Price:                90000.5,
			Amount:               0.5,
			RemainingAmount:      0.3,
			AverageExecutedPrice: 90001,
			ClientOrderID:        "gct-sell",
			OrderID:              "USDC-40",
			Status:               order.PartiallyFilled,
			Date:                 time.UnixMilli(1792281600000),
			LastUpdated:          time.UnixMilli(1792281600001),
			Trades:               []order.TradeHistory{traded("USDC-T40", 0.125, 0.25), traded("USDC-T41", 0.075, 0.5)},
			Fee:                  0.75,
			FeeAsset:             currency.USDC,
		}, resp, "submitDerivativesOrder should return the order the gateway placed, with the trades it made and their fees")
		assert.Equal(t, []string{`private/sell {"instrument_name":"BTC_USDC-PERPETUAL","amount":1,"type":"limit","label":"gct-sell","price":90000,"post_only":false,"reduce_only":true}`}, describedRequests(sent()), "submitDerivativesOrder should place the sell once")
	})
	t.Run("opens a short on an inverse perpetual", func(t *testing.T) {
		t.Parallel()
		ex, sent := newDerivativesMethodServer(t, func(receivedJSONRPC) string {
			return `{"jsonrpc":"2.0","result":{"order":{"order_id":"42","order_state":"filled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"sell","price":80000,"amount":10,"filled_amount":10,"average_price":80000,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600001},` +
				`"trades":[{"trade_id":"T42","timestamp":1792281600001,"instrument_name":"BTC-PERPETUAL","order_id":"42","direction":"sell","order_type":"limit","price":80000,"amount":10,"fee":0.0000000625,"fee_currency":"BTC","liquidity":"T"}]}}`
		})
		resp, err := ex.submitDerivativesOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: testCoinPerpetual, AssetType: asset.CoinMarginedFutures, Side: order.Short, Type: order.Limit, Amount: 10, Price: 80000})
		require.NoError(t, err, "submitDerivativesOrder must not error")
		assert.Equal(t, order.Filled, resp.Status, "submitDerivativesOrder should return the order's status")
		assert.Equal(t, 0.0000000625, resp.Fee, "submitDerivativesOrder should return the trade's fee")
		assert.Equal(t, currency.BTC, resp.FeeAsset, "submitDerivativesOrder should return the currency the gateway charged the fee in")
		assert.Equal(t, []string{`private/sell {"instrument_name":"BTC-PERPETUAL","amount":10,"type":"limit","price":80000,"post_only":false}`}, describedRequests(sent()), "submitDerivativesOrder should sell to open a short")
	})
	for _, orderType := range []order.Type{order.TakeProfit, order.TakeProfitLimit} {
		t.Run("places a "+orderType.String()+" order as a take profit limit order", func(t *testing.T) {
			t.Parallel()
			ex, sent := newDerivativesMethodServer(t, func(receivedJSONRPC) string {
				return `{"jsonrpc":"2.0","result":{"order":{"order_id":"USDC-43","order_state":"untriggered","order_type":"take_limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":96100,"trigger":"mark_price","trigger_price":96000,"amount":1,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000},"trades":[]}}`
			})
			resp, err := ex.submitDerivativesOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: testUSDCPerpetual, AssetType: asset.USDCMarginedFutures, Side: order.Sell, Type: orderType, Amount: 1, Price: 96100, TriggerPrice: 96000, TriggerPriceType: order.MarkPrice})
			require.NoError(t, err, "submitDerivativesOrder must not error")
			assert.Equal(t, "USDC-43", resp.OrderID, "submitDerivativesOrder should return the order's ID")
			assert.Equal(t, orderType, resp.Type, "submitDerivativesOrder should return the type submitted")
			assert.Equal(t, []string{`private/sell {"instrument_name":"BTC_USDC-PERPETUAL","amount":1,"type":"take_limit","price":96100,"post_only":false,"trigger_price":96000,"trigger":"mark_price"}`}, describedRequests(sent()), "submitDerivativesOrder should place a take profit limit order with its limit price and its trigger")
		})
	}
	for _, tc := range []struct {
		name  string
		edit  func(*order.Submit)
		reply string
		err   error
		sent  int
	}{
		{"refuses an asset the gateway does not trade", func(s *order.Submit) { s.AssetType, s.Pair = asset.Spot, currency.NewBTCUSD() }, placement("USDC-40", DerivativesOrderStateOpen), asset.ErrNotSupported, 0},
		{"refuses an order the gateway cannot take", func(s *order.Submit) { s.Leverage = 2 }, placement("USDC-40", DerivativesOrderStateOpen), order.ErrSubmitLeverageNotSupported, 0},
		{"refuses a take profit limit order without a limit price", func(s *order.Submit) { s.Type, s.Price, s.TriggerPrice = order.TakeProfitLimit, 0, 96000 }, placement("USDC-40", DerivativesOrderStateOpen), order.ErrPriceMustBeSetIfLimitOrder, 0},
		{"refuses a take profit limit order without a trigger price", func(s *order.Submit) { s.Type = order.TakeProfitLimit }, placement("USDC-40", DerivativesOrderStateOpen), errDerivativesTriggerPriceRequired, 0},
		{"refuses a take profit limit order with a negative trigger price", func(s *order.Submit) { s.Type, s.TriggerPrice = order.TakeProfitLimit, -0.25 }, placement("USDC-40", DerivativesOrderStateOpen), errDerivativesTriggerPriceRequired, 0},
		{"returns the gateway's refusal", nil, `{"jsonrpc":"2.0","error":{"code":10009,"message":"not_enough_funds"}}`, request.ErrAuthRequestFailed, 1},
		{"reports an order in a state it does not know", nil, placement("USDC-40", "lost"), errDerivativesUnknownOrderState, 1},
		{"reports an order without an ID", nil, placement("", DerivativesOrderStateOpen), order.ErrOrderIDNotSet, 1},
		{"reports a trade it cannot read", nil, placement("USDC-40", DerivativesOrderStateOpen, fill("USDC-T40", "teleport", "0.2", "0.25")), order.ErrUnrecognisedOrderType, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newDerivativesMethodServer(t, func(receivedJSONRPC) string { return tc.reply })
			s := sell
			s.Exchange = ex.Name
			if tc.edit != nil {
				tc.edit(&s)
			}
			resp, err := ex.submitDerivativesOrder(t.Context(), &s)
			assert.ErrorIs(t, err, tc.err, "submitDerivativesOrder should return why it cannot confirm the order")
			assert.Nil(t, resp, "submitDerivativesOrder should return no order it cannot confirm")
			assert.Len(t, sent(), tc.sent, "submitDerivativesOrder should place an order only when it can send it")
		})
	}
}

func TestDerivativesOrderRequest(t *testing.T) {
	t.Parallel()
	req, err := derivativesOrderRequest(&order.Submit{
		Side:             order.Sell,
		Type:             order.TrailingStop,
		Amount:           1,
		Price:            90,
		TriggerPrice:     100,
		TriggerPriceType: order.MarkPrice,
		TrackingMode:     order.Distance,
		TrackingValue:    5,
		ReduceOnly:       true,
		ClientOrderID:    "label",
	}, "BTC_USDC-PERPETUAL")
	require.NoError(t, err, "derivativesOrderRequest must not error")
	assert.Equal(t, &DerivativesOrderRequest{
		InstrumentName: "BTC_USDC-PERPETUAL",
		Amount:         1,
		Type:           DerivativesOrderTypeTrailingStop,
		Label:          "label",
		ReduceOnly:     true,
		Trigger:        DerivativesTriggerMarkPrice,
		TriggerPrice:   100,
		TriggerOffset:  5,
	}, req, "derivativesOrderRequest should convert a trailing stop")
	req, err = derivativesOrderRequest(&order.Submit{Side: order.Buy, Type: order.Limit, Amount: 1, Price: 2, TimeInForce: order.GoodTillCancel | order.PostOnly, MarginType: margin.Isolated, Leverage: 1}, "SOL_USDC-PERPETUAL")
	require.NoError(t, err, "derivativesOrderRequest must not error for a post only limit order")
	assert.Equal(t, &DerivativesOrderRequest{
		InstrumentName: "SOL_USDC-PERPETUAL",
		Amount:         1,
		Type:           DerivativesOrderTypeLimit,
		Price:          2,
		TimeInForce:    DerivativesTimeInForceGoodTilCancelled,
		PostOnly:       true,
		RejectPostOnly: true,
		Isolated:       true,
	}, req, "derivativesOrderRequest should reject a post only order that would take liquidity, and accept no extra leverage")
	limited := DerivativesOrderRequest{InstrumentName: "XRP_USDC-PERPETUAL", Amount: 1, Price: 0.6125}
	triggered := DerivativesOrderRequest{InstrumentName: "XRP_USDC-PERPETUAL", Amount: 1, Trigger: DerivativesTriggerLastPrice, TriggerPrice: 0.6075}
	triggeredLimit := triggered
	triggeredLimit.Price = 0.6125
	for _, tc := range []struct {
		orderType order.Type
		sent      string
		exp       DerivativesOrderRequest
	}{
		{order.Limit, DerivativesOrderTypeLimit, limited},
		{order.Market, DerivativesOrderTypeMarket, DerivativesOrderRequest{InstrumentName: "XRP_USDC-PERPETUAL", Amount: 1}},
		{order.StopLimit, DerivativesOrderTypeStopLimit, triggeredLimit},
		{order.StopMarket, DerivativesOrderTypeStopMarket, triggered},
		{order.TakeProfit, DerivativesOrderTypeTakeLimit, triggeredLimit},
		{order.TakeProfitLimit, DerivativesOrderTypeTakeLimit, triggeredLimit},
		{order.TakeProfitMarket, DerivativesOrderTypeTakeMarket, triggered},
	} {
		exp := tc.exp
		exp.Type = tc.sent
		t.Run("gives a "+tc.orderType.String()+" order only the prices it takes", func(t *testing.T) {
			t.Parallel()
			req, err := derivativesOrderRequest(&order.Submit{Side: order.Sell, Type: tc.orderType, Amount: 1, Price: 0.6125, TriggerPrice: 0.6075}, "XRP_USDC-PERPETUAL")
			require.NoError(t, err, "derivativesOrderRequest must not error")
			assert.Equal(t, &exp, req, "derivativesOrderRequest should send a limit order's price and a trigger order's trigger")
		})
		if exp.Trigger != "" {
			for priceType, trigger := range map[order.PriceType]string{order.IndexPrice: DerivativesTriggerIndexPrice, order.MarkPrice: DerivativesTriggerMarkPrice} {
				t.Run("triggers a "+tc.orderType.String()+" order by its "+priceType.String(), func(t *testing.T) {
					t.Parallel()
					req, err := derivativesOrderRequest(&order.Submit{Side: order.Sell, Type: tc.orderType, Amount: 1, Price: 0.6125, TriggerPrice: 0.6075, TriggerPriceType: priceType}, "XRP_USDC-PERPETUAL")
					require.NoError(t, err, "derivativesOrderRequest must not error")
					want := exp
					want.Trigger = trigger
					assert.Equal(t, &want, req, "derivativesOrderRequest should send the price the order triggers by")
				})
			}
		}
		if exp.Price == 0 {
			t.Run("takes a "+tc.orderType.String()+" order without a limit price", func(t *testing.T) {
				t.Parallel()
				req, err := derivativesOrderRequest(&order.Submit{Side: order.Sell, Type: tc.orderType, Amount: 1, TriggerPrice: 0.6075}, "XRP_USDC-PERPETUAL")
				require.NoError(t, err, "derivativesOrderRequest must not error")
				assert.Equal(t, &exp, req, "derivativesOrderRequest should send the order as it does one given a price")
			})
			continue
		}
		for name, price := range map[string]float64{"without a limit price": 0, "with a negative limit price": -0.25} {
			t.Run("refuses a "+tc.orderType.String()+" order "+name, func(t *testing.T) {
				t.Parallel()
				_, err := derivativesOrderRequest(&order.Submit{Side: order.Sell, Type: tc.orderType, Amount: 1, Price: price, TriggerPrice: 0.6075}, "XRP_USDC-PERPETUAL")
				assert.ErrorIs(t, err, order.ErrPriceMustBeSetIfLimitOrder, "derivativesOrderRequest should refuse a limit price that is not positive")
			})
		}
	}
	for _, orderType := range []order.Type{order.StopLimit, order.StopMarket, order.TakeProfit, order.TakeProfitLimit, order.TakeProfitMarket, order.TrailingStop} {
		t.Run("refuses a "+orderType.String()+" order with a negative trigger price", func(t *testing.T) {
			t.Parallel()
			_, err := derivativesOrderRequest(&order.Submit{Side: order.Sell, Type: orderType, Amount: 1, Price: 0.6125, TriggerPrice: -0.25, TrackingMode: order.Distance, TrackingValue: 0.01}, "XRP_USDC-PERPETUAL")
			assert.ErrorIs(t, err, errDerivativesTriggerPriceRequired, "derivativesOrderRequest should refuse a negative trigger price")
		})
	}
	t.Run("takes a trailing stop without a trigger price", func(t *testing.T) {
		t.Parallel()
		req, err := derivativesOrderRequest(&order.Submit{Side: order.Sell, Type: order.TrailingStop, Amount: 1, TrackingMode: order.Distance, TrackingValue: 0.01}, "XRP_USDC-PERPETUAL")
		require.NoError(t, err, "derivativesOrderRequest must not error for a trailing stop, which triggers at its distance")
		assert.Equal(t, &DerivativesOrderRequest{InstrumentName: "XRP_USDC-PERPETUAL", Amount: 1, Type: DerivativesOrderTypeTrailingStop, Trigger: DerivativesTriggerLastPrice, TriggerOffset: 0.01}, req, "derivativesOrderRequest should send the trailing stop's distance alone")
	})
	for _, tc := range []struct {
		name string
		s    order.Submit
		err  error
	}{
		{"leverage 2", order.Submit{Side: order.Buy, Type: order.Limit, Leverage: 2}, order.ErrSubmitLeverageNotSupported},
		{"leverage 0.5", order.Submit{Side: order.Buy, Type: order.Limit, Leverage: 0.5}, order.ErrSubmitLeverageNotSupported},
		{"quote amount", order.Submit{Side: order.Buy, Type: order.Market, QuoteAmount: 50}, errQuoteAmountNotSupported},
		{"quote amount with an amount", order.Submit{Side: order.Buy, Type: order.Market, Amount: 2, QuoteAmount: 50}, errQuoteAmountNotSupported},
		{"unknown side", order.Submit{Side: order.UnknownSide, Type: order.Limit}, order.ErrSideIsInvalid},
		{"bracket", order.Submit{Side: order.Buy, Type: order.Bracket}, order.ErrUnsupportedOrderType},
		{"GTT limit", order.Submit{Side: order.Buy, Type: order.Limit, TimeInForce: order.GoodTillTime}, order.ErrUnsupportedTimeInForce},
		{"no margin", order.Submit{Side: order.Buy, Type: order.Limit, MarginType: margin.NoMargin}, margin.ErrMarginTypeUnsupported},
		{"unknown trigger price type", order.Submit{Side: order.Buy, Type: order.StopMarket, TriggerPriceType: order.UnknownPriceType}, order.ErrUnknownPriceType},
		{"percentage trailing stop", order.Submit{Side: order.Buy, Type: order.TrailingStop, TrackingMode: order.Percentage, TrackingValue: 1}, errTrailingStopDistance},
		{"trailing stop without a distance", order.Submit{Side: order.Buy, Type: order.TrailingStop, TrackingMode: order.Distance, TrackingValue: 0}, errTrailingStopDistance},
		{"trailing stop with a negative distance", order.Submit{Side: order.Buy, Type: order.TrailingStop, TrackingMode: order.Distance, TrackingValue: -1}, errTrailingStopDistance},
		{"limit with an end time", order.Submit{Side: order.Buy, Type: order.Limit, EndTime: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}, order.ErrUnsupportedTimeInForce},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := derivativesOrderRequest(&tc.s, "BTC_USDC-PERPETUAL")
			assert.ErrorIsf(t, err, tc.err, "derivativesOrderRequest should refuse %+v", tc.s)
		})
	}
	for _, instrument := range []struct {
		name string
		a    asset.Item
	}{{"BTC_USDC-PERPETUAL", asset.USDCMarginedFutures}, {"BTC-PERPETUAL", asset.CoinMarginedFutures}} {
		for _, orderType := range []order.Type{order.Market, order.Limit, order.StopLimit, order.StopMarket, order.TakeProfit, order.TakeProfitLimit, order.TakeProfitMarket, order.TrailingStop} {
			t.Run("refuses a quote amount on a "+instrument.name+" "+orderType.String()+" order", func(t *testing.T) {
				t.Parallel()
				for _, side := range longAndShortSides {
					for _, tif := range []order.TimeInForce{order.UnknownTIF, order.GoodTillCancel, order.GoodTillCancel | order.PostOnly, order.GoodTillDay, order.ImmediateOrCancel, order.FillOrKill, order.PostOnly} {
						for _, reduceOnly := range []bool{false, true} {
							for _, leverage := range []float64{0, 1} {
								for _, price := range []float64{80000, 0} {
									// The quote amounts include one equal to the amount, ones equal to the amount at the limit
									// and trigger prices and dust
									for _, sizes := range [][2]float64{{0, 50}, {20, 50}, {20, 20}, {0.002, 160}, {0.002, 158}, {0.002, 0.004}, {0.002, 1e-9}, {20, math.NaN()}, {20, math.Inf(1)}} {
										s := order.Submit{AssetType: instrument.a, Side: side, Type: orderType, TimeInForce: tif, ReduceOnly: reduceOnly, Leverage: leverage, Amount: sizes[0], QuoteAmount: sizes[1], Price: price, TriggerPrice: 79000, TriggerPriceType: order.LastPrice, TrackingMode: order.Distance, TrackingValue: 10}
										_, err := derivativesOrderRequest(&s, instrument.name)
										assert.ErrorIsf(t, err, errQuoteAmountNotSupported, "derivativesOrderRequest should refuse a %s %s order with amount %v, quote amount %v and price %v, reduce only %t, leverage %v", tif, side, sizes[0], sizes[1], price, reduceOnly, leverage)
									}
								}
							}
						}
					}
				}
			})
		}
	}
}

func TestDerivativesOrderTypeParam(t *testing.T) {
	t.Parallel()
	for orderType, exp := range map[order.Type]string{
		order.Limit: DerivativesOrderTypeLimit, order.Market: DerivativesOrderTypeMarket, order.StopLimit: DerivativesOrderTypeStopLimit,
		order.StopMarket: DerivativesOrderTypeStopMarket, order.TakeProfit: DerivativesOrderTypeTakeLimit, order.TakeProfitLimit: DerivativesOrderTypeTakeLimit,
		order.TakeProfitMarket: DerivativesOrderTypeTakeMarket, order.TrailingStop: DerivativesOrderTypeTrailingStop,
	} {
		t.Run(orderType.String(), func(t *testing.T) {
			t.Parallel()
			got, err := derivativesOrderTypeParam(orderType)
			require.NoErrorf(t, err, "derivativesOrderTypeParam must not error for %s", orderType)
			assert.Equalf(t, exp, got, "derivativesOrderTypeParam should convert %s", orderType)
		})
	}
	t.Run("refuses an order type the gateway does not place", func(t *testing.T) {
		t.Parallel()
		_, err := derivativesOrderTypeParam(order.Bracket)
		assert.ErrorIs(t, err, order.ErrUnsupportedOrderType, "derivativesOrderTypeParam should refuse an order type the gateway does not place")
	})
}

func TestDerivativesTimeInForceParam(t *testing.T) {
	t.Parallel()
	for tif, exp := range map[order.TimeInForce]string{
		order.UnknownTIF: "", order.PostOnly: "", order.GoodTillCancel: DerivativesTimeInForceGoodTilCancelled, order.GoodTillDay: DerivativesTimeInForceGoodTilDay,
		order.FillOrKill: DerivativesTimeInForceFillOrKill, order.ImmediateOrCancel: DerivativesTimeInForceImmediateOrCancel, order.GoodTillDay | order.PostOnly: DerivativesTimeInForceGoodTilDay,
	} {
		t.Run(subtestName(tif.String()), func(t *testing.T) {
			t.Parallel()
			got, err := derivativesTimeInForceParam(tif)
			require.NoErrorf(t, err, "derivativesTimeInForceParam must not error for %s", tif)
			assert.Equalf(t, exp, got, "derivativesTimeInForceParam should convert %s", tif)
		})
	}
	t.Run("refuses a time in force the gateway does not take", func(t *testing.T) {
		t.Parallel()
		_, err := derivativesTimeInForceParam(order.GoodTillTime)
		assert.ErrorIs(t, err, order.ErrUnsupportedTimeInForce, "derivativesTimeInForceParam should refuse a time in force the gateway does not take")
	})
}

func TestDerivativesTriggerParam(t *testing.T) {
	t.Parallel()
	for priceType, exp := range map[order.PriceType]string{order.LastPrice: DerivativesTriggerLastPrice, order.IndexPrice: DerivativesTriggerIndexPrice, order.MarkPrice: DerivativesTriggerMarkPrice} {
		t.Run(priceType.String(), func(t *testing.T) {
			t.Parallel()
			got, err := derivativesTriggerParam(priceType)
			require.NoErrorf(t, err, "derivativesTriggerParam must not error for %s", priceType)
			assert.Equalf(t, exp, got, "derivativesTriggerParam should convert %s", priceType)
		})
	}
	t.Run("refuses a price type the gateway does not trigger on", func(t *testing.T) {
		t.Parallel()
		_, err := derivativesTriggerParam(order.UnknownPriceType)
		assert.ErrorIs(t, err, order.ErrUnknownPriceType, "derivativesTriggerParam should refuse a price type the gateway does not trigger on")
	})
}

func TestDerivativesIsolated(t *testing.T) {
	t.Parallel()
	for marginType, exp := range map[margin.Type]bool{margin.Unset: false, margin.Multi: false, margin.Isolated: true} {
		t.Run(subtestName(marginType.String()), func(t *testing.T) {
			t.Parallel()
			got, err := derivativesIsolated(marginType)
			require.NoErrorf(t, err, "derivativesIsolated must not error for %s", marginType)
			assert.Equalf(t, exp, got, "derivativesIsolated should convert %s", marginType)
		})
	}
	t.Run("refuses a margin type the gateway does not take", func(t *testing.T) {
		t.Parallel()
		_, err := derivativesIsolated(margin.NoMargin)
		assert.ErrorIs(t, err, margin.ErrMarginTypeUnsupported, "derivativesIsolated should refuse a margin type the gateway does not take")
	})
}

func TestDerivativesTradeHistory(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.Name = t.Name()
	at := time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)
	got, err := ex.derivativesTradeHistory(&DerivativesUserTradeResponse{TradeID: "USDC-1", Direction: DerivativesDirectionSell, OrderType: DerivativesOrderTypeLimit, Price: 100, Amount: 2, Fee: 0.01, FeeCurrency: currency.USDC, Timestamp: types.Time(at), Liquidity: derivativesLiquidityMaker})
	require.NoError(t, err, "derivativesTradeHistory must not error")
	assert.Equal(t, order.TradeHistory{Price: 100, Amount: 2, Fee: 0.01, FeeAsset: "USDC", Exchange: ex.Name, TID: "USDC-1", Type: order.Limit, Side: order.Sell, Timestamp: at, IsMaker: true}, got, "derivativesTradeHistory should convert a trade")
	_, err = ex.derivativesTradeHistory(&DerivativesUserTradeResponse{Direction: "sideways"})
	assert.ErrorIs(t, err, order.ErrSideIsInvalid, "derivativesTradeHistory should error for an unknown direction")
	_, err = ex.derivativesTradeHistory(&DerivativesUserTradeResponse{Direction: DerivativesDirectionBuy, OrderType: "teleport"})
	assert.ErrorIs(t, err, order.ErrUnrecognisedOrderType, "derivativesTradeHistory should error for an unknown order type")
}

func TestModifyOrder(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	_, err := ex.ModifyOrder(t.Context(), &order.Modify{})
	require.ErrorIs(t, err, order.ErrPairIsEmpty, "ModifyOrder must validate the modification")
	_, err = ex.ModifyOrder(t.Context(), &order.Modify{Pair: currency.NewBTCUSD(), AssetType: asset.Spot})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "ModifyOrder must refuse an order without an ID or label")
	_, err = ex.ModifyOrder(t.Context(), &order.Modify{Pair: currency.NewBTCUSD(), AssetType: asset.Spot, ClientOrderID: "client"})
	require.ErrorIs(t, err, errOrderIDRequired, "ModifyOrder must refuse an Advanced Trade order without an ID")
	_, err = ex.ModifyOrder(t.Context(), &order.Modify{Pair: currency.NewBTCUSD(), AssetType: asset.Options, OrderID: "1"})
	require.ErrorIs(t, err, asset.ErrNotSupported, "ModifyOrder must refuse an asset Coinbase does not trade")

	t.Run("edits spot and gateway orders", func(t *testing.T) {
		t.Parallel()
		if !mockTests || ex.HTTPRecording {
			t.Skip("the mock's orders are not the account's, so Coinbase would refuse to edit them")
		}
		resp, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: testSandboxOrderID, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Price: 68000.44, Amount: 1})
		require.NoError(t, err, "ModifyOrder must not error for a spot order")
		// The mock holds no read of the order, so the edit names neither its asset nor its pair
		assert.Equal(t, &order.ModifyResponse{OrderID: testSandboxOrderID, Price: 68000.44, Amount: 1}, resp, "ModifyOrder should return the spot order's edit")
		_, err = ex.ModifyOrder(t.Context(), &order.Modify{OrderID: testUnknownOrderID, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Price: 68000.44, Amount: 1})
		assert.ErrorIs(t, err, order.ErrOrderNotFound, "ModifyOrder should report an order Coinbase does not know")

		resp, err = ex.ModifyOrder(t.Context(), &order.Modify{OrderID: testWrapperDerivativesOrderID, Pair: testUSDCPerpetual, AssetType: asset.USDCMarginedFutures, Price: 50100, Amount: 0.001})
		require.NoError(t, err, "ModifyOrder must not error for a gateway order")
		exp := &order.ModifyResponse{
			OrderID:         testWrapperDerivativesOrderID,
			ClientOrderID:   "gct-wrapper-order",
			Pair:            testUSDCPerpetual,
			Type:            order.Limit,
			Side:            order.Buy,
			Status:          order.Open,
			AssetType:       asset.USDCMarginedFutures,
			TimeInForce:     order.GoodTillCancel,
			Price:           50100,
			Amount:          0.001,
			RemainingAmount: 0.001,
			Date:            time.UnixMilli(1616155547764),
			LastUpdated:     time.UnixMilli(1616155550773),
		}
		assert.Equal(t, exp, resp, "ModifyOrder should return the edited gateway order")
	})
	t.Run("refuses orders Coinbase does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests, canManipulateRealOrders)
		spotEx, gatewayEx := ex, ex
		var spotSent func() []string
		var gatewaySent func() []receivedJSONRPC
		if mockTests {
			spotEx, spotSent = newUnknownOrderServerExchange(t)
			gatewayEx, gatewaySent = newDerivativesMethodServer(t, derivativesTradingRefusalByScope)
		}
		_, err := spotEx.ModifyOrder(t.Context(), &order.Modify{OrderID: testUnknownOrderID, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Price: liveTestOrderPrice, Amount: liveTestOrderSize})
		assert.ErrorIs(t, err, errOrderNotEdited, "ModifyOrder should report the spot edit Coinbase did not place")
		assert.ErrorIs(t, err, order.ErrOrderNotFound, "ModifyOrder should report a spot order Coinbase does not know")
		assert.EqualError(t, err, "order not edited: order not found: ORDER_NOT_FOUND", "ModifyOrder should report Coinbase's refusal of the spot edit")
		// Post only, so an edit of an order the account does hold cannot take liquidity
		_, err = gatewayEx.ModifyOrder(t.Context(), &order.Modify{OrderID: derivativesTradingUnknownOrderID, Pair: testUSDCPerpetual, AssetType: asset.USDCMarginedFutures, Price: 1000, Amount: derivativesTradingLiveAmount, TimeInForce: order.PostOnly})
		assert.ErrorIs(t, err, order.ErrOrderNotFound, "ModifyOrder should report a gateway order the gateway does not know")
		assertDerivativesScopesRefused(t, err, "ModifyOrder")
		if mockTests {
			exp := []string{
				"GET /api/v3/brokerage/orders/historical/" + testUnknownOrderID,
				`POST /api/v3/brokerage/orders/edit {"order_id":"` + testUnknownOrderID + `","price":"1000","size":"0.002"}`,
			}
			assert.Equal(t, exp, spotSent(), "ModifyOrder should read the spot order, then send its edit")
			exp = []string{`private/get_order_state {"order_id":"1"}`, `private/get_order_state {"order_id":"1","isolated":true}`}
			assert.Equal(t, exp, describedRequests(gatewaySent()), "ModifyOrder should look the gateway order up in the main account, then the isolated margin subaccounts, and send no edit")
		}
	})

	t.Run("reports the asset and pair of the order it edits", func(t *testing.T) {
		t.Parallel()
		advancedTradeOrders := map[string]string{
			"spot":      `{"order":{"order_id":"spot","product_id":"BTC-USD","product_type":"SPOT","side":"BUY","status":"OPEN","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"80000"}}}}`,
			"future":    `{"order":{"order_id":"future","product_id":"BIP-20DEC30-CDE","product_type":"FUTURE","side":"BUY","status":"OPEN","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"80000"}}}}`,
			"empty":     `{}`,
			"noproduct": `{"order":{"order_id":"noproduct","product_id":"","product_type":"SPOT","side":"BUY","status":"OPEN","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"80000"}}}}`,
			"equity":    `{"order":{"order_id":"equity","product_id":"AAPL-USD","product_type":"EQUITY","side":"BUY","status":"OPEN","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"200"}}}}`,
		}
		for _, tc := range []struct {
			name, orderID string
			named         asset.Item
			namedPair     currency.Pair
			timeInForce   order.TimeInForce
			price, amount float64
			expAsset      asset.Item
			expPair       currency.Pair
			expErr        bool
			storedAsset   asset.Item
			storedPair    currency.Pair
		}{
			{name: "a spot order named a future", orderID: "spot", named: asset.Futures, namedPair: testFuturesPair, timeInForce: order.GoodTillCancel, price: 80100, amount: 1, expAsset: asset.Spot, expPair: currency.NewBTCUSD()},
			{name: "a spot order named another pair", orderID: "spot", named: asset.Spot, namedPair: currency.NewPair(currency.ETH, currency.USD), timeInForce: order.GoodTillCancel, price: 80100, amount: 1, expAsset: asset.Spot, expPair: currency.NewBTCUSD()},
			{name: "a future named a spot order", orderID: "future", named: asset.Spot, namedPair: currency.NewBTCUSD(), timeInForce: order.GoodTillCancel, price: 80100, amount: 1, expAsset: asset.Futures, expPair: testFuturesPair},
			{name: "a spot order named a future, its amount left to the order", orderID: "spot", named: asset.Futures, namedPair: testFuturesPair, price: 80100, expAsset: asset.Spot, expPair: currency.NewBTCUSD()},
			{name: "a spot order named a future, its price left to the order", orderID: "spot", named: asset.Futures, namedPair: testFuturesPair, amount: 1, expAsset: asset.Spot, expPair: currency.NewBTCUSD()},
			// The order manager passes no time in force for an order placed without one
			{name: "a spot order named a future, its price and amount given", orderID: "spot", named: asset.Futures, namedPair: testFuturesPair, price: 80100, amount: 1, expAsset: asset.Spot, expPair: currency.NewBTCUSD()},
			{name: "an order that cannot be read, its price and amount given", orderID: "unreadable", named: asset.Futures, namedPair: testFuturesPair, price: 80100, amount: 1, expAsset: asset.Empty, expPair: currency.EMPTYPAIR, storedAsset: asset.Spot, storedPair: currency.NewBTCUSD()},
			{name: "an order that cannot be read, named a spot order", orderID: "unreadable", named: asset.Spot, namedPair: currency.NewBTCUSD(), price: 80100, amount: 1, expAsset: asset.Empty, expPair: currency.EMPTYPAIR, storedAsset: asset.Futures, storedPair: testFuturesPair},
			{name: "an order that cannot be read, named another pair", orderID: "unreadable", named: asset.Spot, namedPair: currency.NewPair(currency.ETH, currency.USD), price: 80100, amount: 1, expAsset: asset.Empty, expPair: currency.EMPTYPAIR, storedAsset: asset.Spot, storedPair: currency.NewBTCUSD()},
			{name: "an order whose read returns nothing, its price and amount given", orderID: "empty", named: asset.Futures, namedPair: testFuturesPair, price: 80100, amount: 1, expAsset: asset.Empty, expPair: currency.EMPTYPAIR, storedAsset: asset.Spot, storedPair: currency.NewBTCUSD()},
			{name: "an order that cannot be read, its price left to the order", orderID: "unreadable", named: asset.Spot, namedPair: currency.NewBTCUSD(), amount: 1, expErr: true},
			{name: "an equity order named a spot order", orderID: "equity", named: asset.Spot, namedPair: currency.NewBTCUSD(), timeInForce: order.GoodTillCancel, price: 80100, amount: 1, expAsset: asset.Empty, expPair: currency.EMPTYPAIR, storedAsset: asset.Spot, storedPair: currency.NewPair(currency.NewCode("AAPL"), currency.USD)},
			{name: "an order read without its product, named a future", orderID: "noproduct", named: asset.Futures, namedPair: testFuturesPair, price: 80100, amount: 1, expAsset: asset.Empty, expPair: currency.EMPTYPAIR, storedAsset: asset.Spot, storedPair: currency.NewBTCUSD()},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var reads, edits atomic.Int32
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body string
					if r.Method == http.MethodGet {
						reads.Add(1)
					}
					switch r.Method + " " + r.URL.Path {
					case http.MethodGet + " /api/v3/brokerage/orders/historical/unreadable":
						w.WriteHeader(http.StatusInternalServerError)
						body = `{"error":"INTERNAL","message":"internal error","error_details":"internal error"}`
					case http.MethodGet + " /api/v3/brokerage/orders/historical/" + tc.orderID:
						body = advancedTradeOrders[tc.orderID]
					case http.MethodPost + " /api/v3/brokerage/orders/edit":
						edits.Add(1)
						body = `{"success":true,"errors":[]}`
					default:
						assert.Failf(t, "ModifyOrder should only read and edit the order", "%s %s", r.Method, r.URL.Path)
						http.NotFound(w, r)
						return
					}
					_, err := w.Write([]byte(body))
					assert.NoError(t, err, "writing the response should not error")
				}))
				resp, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: tc.orderID, Pair: tc.namedPair, AssetType: tc.named, TimeInForce: tc.timeInForce, Price: tc.price, Amount: tc.amount})
				assert.Equalf(t, int32(1), reads.Load(), "ModifyOrder should read %s once", tc.name)
				if tc.expErr {
					require.Errorf(t, err, "ModifyOrder must error editing %s", tc.name)
					assert.Zerof(t, edits.Load(), "ModifyOrder should send no edit of %s", tc.name)
					return
				}
				require.NoErrorf(t, err, "ModifyOrder must not error editing %s", tc.name)
				assert.Equalf(t, int32(1), edits.Load(), "ModifyOrder should send one edit of %s", tc.name)
				assert.Equalf(t, tc.expAsset, resp.AssetType, "ModifyOrder should report the asset expected for %s", tc.name)
				assert.Truef(t, tc.expPair.Equal(resp.Pair), "ModifyOrder should report the pair expected for %s, not %s", tc.name, resp.Pair)
				if tc.storedAsset != asset.Empty {
					stored := order.Detail{OrderID: tc.orderID, AssetType: tc.storedAsset, Pair: tc.storedPair}
					stored.UpdateOrderFromModifyResponse(resp)
					assert.Equalf(t, tc.storedAsset, stored.AssetType, "the order manager should keep the stored asset of %s", tc.name)
					assert.Truef(t, tc.storedPair.Equal(stored.Pair), "the order manager should keep the stored pair of %s, not %s", tc.name, stored.Pair)
				}
			})
		}
		const (
			usdcOrder    = `{"order_id":"USDC-1","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.001}`
			inverseOrder = `{"order_id":"2","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","price":80000,"amount":10}`
		)
		for _, tc := range []struct {
			name, orderID, order string
			named                asset.Item
			namedPair            currency.Pair
			expAsset             asset.Item
			expPair              currency.Pair
		}{
			{name: "a USDC perpetual order named an inverse perpetual", orderID: "USDC-1", order: usdcOrder, named: asset.CoinMarginedFutures, namedPair: testUSDCPerpetual, expAsset: asset.USDCMarginedFutures, expPair: testUSDCPerpetual},
			{name: "a USDC perpetual order named another pair", orderID: "USDC-1", order: usdcOrder, named: asset.USDCMarginedFutures, namedPair: currency.NewPairWithDelimiter("ETH", "USDC-PERPETUAL", currency.UnderscoreDelimiter), expAsset: asset.USDCMarginedFutures, expPair: testUSDCPerpetual},
			{name: "an inverse perpetual order named a USDC perpetual", orderID: "2", order: inverseOrder, named: asset.USDCMarginedFutures, namedPair: testUSDCPerpetual, expAsset: asset.CoinMarginedFutures, expPair: testCoinPerpetual},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
					switch req.Method {
					case "private/get_order_state":
						return `{"jsonrpc":"2.0","result":` + tc.order + `}`
					case "private/edit":
						return `{"jsonrpc":"2.0","result":{"order":` + tc.order + `,"trades":[]}}`
					}
					assert.Failf(t, "ModifyOrder should only read and edit the order", "sent %s", req.Method)
					return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
				})
				resp, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: tc.orderID, Pair: tc.namedPair, AssetType: tc.named, Price: 80100})
				require.NoErrorf(t, err, "ModifyOrder must not error editing %s", tc.name)
				var edits int
				for _, req := range sent() {
					if req.Method == "private/edit" {
						edits++
					}
				}
				assert.Equalf(t, 1, edits, "ModifyOrder should send one edit of %s", tc.name)
				assert.Equalf(t, tc.expAsset, resp.AssetType, "ModifyOrder should report the asset expected for %s", tc.name)
				assert.Truef(t, tc.expPair.Equal(resp.Pair), "ModifyOrder should report the pair expected for %s, not %s", tc.name, resp.Pair)
			})
		}
	})

	t.Run("accepts only the trigger price type the order keeps", func(t *testing.T) {
		t.Parallel()
		priceTypes := []order.PriceType{order.LastPrice, order.IndexPrice, order.MarkPrice, order.UnknownPriceType}
		// No time in force, each flag alone, and good till cancelled post only. An edit the wrapper sends to these good till
		// cancelled orders carries none or one it can apply, the order's own being what the order manager passes with every
		// modification
		timesInForce := []order.TimeInForce{order.UnknownTIF, order.GoodTillCancel, order.GoodTillDay, order.GoodTillTime, order.GoodTillCrossing, order.FillOrKill, order.ImmediateOrCancel, order.PostOnly, order.StopOrReduce, order.GoodTillCancel | order.PostOnly}
		advancedTradeServer := func() (*Exchange, *atomic.Int32) {
			var edits atomic.Int32
			ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body string
				switch r.Method + " " + r.URL.Path {
				case http.MethodGet + " /api/v3/brokerage/orders/historical/stop":
					body = `{"order":{"order_id":"stop","product_id":"BTC-USD","product_type":"SPOT","side":"BUY","status":"OPEN","order_type":"STOP_LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","order_configuration":{"stop_limit_stop_limit_gtc":{"base_size":"1","limit_price":"80100","stop_price":"80000","stop_direction":"STOP_DIRECTION_STOP_UP"}}}}`
				case http.MethodPost + " /api/v3/brokerage/orders/edit":
					edits.Add(1)
					body = `{"success":true,"errors":[]}`
				default:
					assert.Failf(t, "ModifyOrder should only read and edit the order", "%s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				_, err := w.Write([]byte(body))
				assert.NoError(t, err, "writing the response should not error")
			}))
			return ex, &edits
		}
		// Advanced Trade's stops trigger on the last trade price alone, whether or not the edit moves the stop, and whether
		// it sets the price and the amount or leaves either to the order. Each time in force has a server of its own, as a
		// test server answers a limited number of requests. advancedTradeServer builds each with this test's t, which names
		// every case's exchange alike, so the cases run in order
		for _, tif := range timesInForce {
			t.Run(subtestName(tif.String()), func(t *testing.T) {
				at, edits := advancedTradeServer()
				// The cases share at and edits, which each reads before and after its edit, so they and the cases within
				// them run in order
				for a, p := range map[asset.Item]currency.Pair{asset.Spot: currency.NewBTCUSD(), asset.Futures: testFuturesPair} {
					t.Run(a.String(), func(t *testing.T) {
						for _, change := range []struct {
							name                        string
							price, amount, triggerPrice float64
						}{
							{"price, amount and trigger price", 80100, 1, 80000},
							{"price and amount", 80100, 1, 0},
							{"amount alone", 0, 1, 0},
							{"price alone", 80100, 0, 0},
							{"nothing", 0, 0, 0},
							{"trigger price alone", 0, 0, 80000},
						} {
							t.Run(change.name, func(t *testing.T) {
								for _, priceType := range priceTypes {
									t.Run(subtestName(priceType.String()), func(t *testing.T) {
										accepted := priceType == order.LastPrice
										if accepted && tif != order.UnknownTIF && tif != order.GoodTillCancel {
											return
										}
										sent := edits.Load()
										_, err := at.ModifyOrder(t.Context(), &order.Modify{OrderID: "stop", Pair: p, AssetType: a, TimeInForce: tif, Price: change.price, Amount: change.amount, TriggerPrice: change.triggerPrice, TriggerPriceType: priceType})
										if accepted {
											assert.NoErrorf(t, err, "ModifyOrder should edit a %s order on the last price, price %v, amount %v, trigger price %v, time in force %q", a, change.price, change.amount, change.triggerPrice, tif)
											assert.Equalf(t, sent+1, edits.Load(), "ModifyOrder should send the %s edit on the last price, price %v, amount %v, trigger price %v, time in force %q", a, change.price, change.amount, change.triggerPrice, tif)
											return
										}
										assert.ErrorIsf(t, err, order.ErrUnknownPriceType, "ModifyOrder should refuse a %s edit on price type %d, price %v, amount %v, trigger price %v, time in force %q", a, priceType, change.price, change.amount, change.triggerPrice, tif)
										assert.Equalf(t, sent, edits.Load(), "ModifyOrder should not send a %s edit on price type %d, price %v, amount %v, trigger price %v, time in force %q", a, priceType, change.price, change.amount, change.triggerPrice, tif)
									})
								}
							})
						}
					})
				}
			})
		}
		// A gateway edit keeps the price an order triggers on, so it takes the order's own price type, or the last price,
		// the zero price type, which leaves the trigger as it is, for a limit order, stops and trailing stops, whether the
		// order is found by its ID or by its label, in the main account or an isolated margin subaccount, and whether the
		// edit leaves its amount, price and trigger price to the order, sets the amount alone or sets all three, as the order
		// manager's edits set the amount and price
		gatewayOrders := map[string]string{
			"USDC-limit":       `{"order_id":"USDC-limit","label":"gct-limit","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.001}`,
			"USDC-last":        `{"order_id":"USDC-last","label":"gct-last","order_state":"untriggered","order_type":"stop_market","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":"market_price","trigger":"last_price","trigger_price":84000,"amount":0.001}`,
			"USDC-index":       `{"order_id":"USDC-index","label":"gct-index","order_state":"untriggered","order_type":"stop_market","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":"market_price","trigger":"index_price","trigger_price":84000,"amount":0.001}`,
			"USDC-mark":        `{"order_id":"USDC-mark","label":"gct-mark","order_state":"untriggered","order_type":"stop_market","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":"market_price","trigger":"mark_price","trigger_price":84000,"amount":0.001}`,
			"USDC-iso":         `{"order_id":"USDC-iso","label":"gct-iso","order_state":"untriggered","order_type":"stop_market","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":"market_price","trigger":"index_price","trigger_price":84000,"amount":0.001,"isolated":true}`,
			"USDC-trail":       `{"order_id":"USDC-trail","label":"gct-trail","order_state":"untriggered","order_type":"trailing_stop","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":"market_price","trigger":"mark_price","trigger_offset":500,"amount":0.001}`,
			"USDC-trail-index": `{"order_id":"USDC-trail-index","label":"gct-trail-index","order_state":"untriggered","order_type":"trailing_stop","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":"market_price","trigger":"index_price","trigger_offset":500,"amount":0.001}`,
			"COIN-limit":       `{"order_id":"COIN-limit","label":"gct-limit","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","price":80000,"amount":10}`,
			"COIN-last":        `{"order_id":"COIN-last","label":"gct-last","order_state":"untriggered","order_type":"stop_market","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"sell","price":"market_price","trigger":"last_price","trigger_price":84000,"amount":10}`,
			"COIN-index":       `{"order_id":"COIN-index","label":"gct-index","order_state":"untriggered","order_type":"stop_market","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"sell","price":"market_price","trigger":"index_price","trigger_price":84000,"amount":10}`,
			"COIN-mark":        `{"order_id":"COIN-mark","label":"gct-mark","order_state":"untriggered","order_type":"stop_market","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"sell","price":"market_price","trigger":"mark_price","trigger_price":84000,"amount":10}`,
			"COIN-iso":         `{"order_id":"COIN-iso","label":"gct-iso","order_state":"untriggered","order_type":"stop_market","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"sell","price":"market_price","trigger":"index_price","trigger_price":84000,"amount":10,"isolated":true}`,
			"COIN-trail":       `{"order_id":"COIN-trail","label":"gct-trail","order_state":"untriggered","order_type":"trailing_stop","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"sell","price":"market_price","trigger":"mark_price","trigger_offset":500,"amount":10}`,
			"COIN-trail-index": `{"order_id":"COIN-trail-index","label":"gct-trail-index","order_state":"untriggered","order_type":"trailing_stop","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"sell","price":"market_price","trigger":"index_price","trigger_offset":500,"amount":10}`,
		}
		openOrders := make([]string, 0, len(gatewayOrders))
		for _, o := range gatewayOrders {
			openOrders = append(openOrders, o)
		}
		instrumentPrefixes := map[string]string{"BTC_USDC-PERPETUAL": "USDC", "BTC-PERPETUAL": "COIN"}
		answer := func(req receivedJSONRPC) string {
			var params struct {
				OrderID        string `json:"order_id"`
				Label          string `json:"label"`
				InstrumentName string `json:"instrument_name"`
				Isolated       bool   `json:"isolated"`
			}
			assert.NoError(t, json.Unmarshal(req.Params, &params), "the params should decode")
			switch req.Method {
			case "private/get_order_state":
				// The gateway finds an isolated margin subaccount's order only when asked to look there
				if strings.HasSuffix(params.OrderID, "-iso") != params.Isolated {
					return `{"jsonrpc":"2.0","error":{"code":10004,"message":"order_not_found"}}`
				}
				return `{"jsonrpc":"2.0","result":` + gatewayOrders[params.OrderID] + `}`
			case "private/get_open_orders":
				return `{"jsonrpc":"2.0","result":[` + strings.Join(openOrders, ",") + `]}`
			case "private/edit":
				return `{"jsonrpc":"2.0","result":{"order":` + gatewayOrders[params.OrderID] + `,"trades":[]}}`
			case "private/edit_by_label":
				return `{"jsonrpc":"2.0","result":{"order":` + gatewayOrders[instrumentPrefixes[params.InstrumentName]+"-"+strings.TrimPrefix(params.Label, "gct-")] + `,"trades":[]}}`
			}
			assert.Failf(t, "ModifyOrder should only read and edit the order", "sent %s", req.Method)
			return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
		}
		accepted := map[string][]order.PriceType{"limit": {order.LastPrice}, "last": {order.LastPrice}, "index": {order.LastPrice, order.IndexPrice}, "mark": {order.LastPrice, order.MarkPrice}, "iso": {order.LastPrice, order.IndexPrice}, "trail": {order.LastPrice, order.MarkPrice}, "trail-index": {order.LastPrice, order.IndexPrice}}
		// A gateway edit can make an order post only or not, but not change how long it rests
		editable := []order.TimeInForce{order.UnknownTIF, order.GoodTillCancel, order.PostOnly, order.GoodTillCancel | order.PostOnly}
		// The cases share answer, the handler above, so they and the cases within them run in order
		for _, g := range []struct {
			prefix string
			pair   currency.Pair
			a      asset.Item
			amount float64
		}{{"USDC", testUSDCPerpetual, asset.USDCMarginedFutures, 0.002}, {"COIN", testCoinPerpetual, asset.CoinMarginedFutures, 20}} {
			t.Run(g.a.String(), func(t *testing.T) {
				changes := []struct {
					name                        string
					amount, price, triggerPrice float64
				}{{"nothing", 0, 0, 0}, {"amount alone", g.amount, 0, 0}, {"amount, price and trigger price", g.amount, 81000, 85000}}
				for _, byLabel := range []bool{false, true} {
					t.Run("by label "+strconv.FormatBool(byLabel), func(t *testing.T) {
						for _, tif := range timesInForce {
							t.Run(subtestName(tif.String()), func(t *testing.T) {
								for _, change := range changes {
									t.Run(change.name, func(t *testing.T) {
										// Every edit reads the order first, so each asset, lookup, time in force and change has a server of
										// its own, as a test server answers a limited number of requests
										ex, sent := newDerivativesMethodServer(t, answer)
										// The cases share ex and sent, which each drains after its edit, so they and their
										// price types run in order
										for trigger, own := range accepted {
											t.Run(subtestName(trigger), func(t *testing.T) {
												orderID, label := g.prefix+"-"+trigger, ""
												if byLabel {
													orderID, label = "", "gct-"+trigger
												}
												name := g.prefix + " " + trigger + " order " + cmp.Or(orderID, "labelled "+label)
												for _, priceType := range priceTypes {
													t.Run(subtestName(priceType.String()), func(t *testing.T) {
														takes := slices.Contains(own, priceType)
														if takes && !slices.Contains(editable, tif) {
															return
														}
														_, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: orderID, ClientOrderID: label, Pair: g.pair, AssetType: g.a, TimeInForce: tif, Amount: change.amount, Price: change.price, TriggerPrice: change.triggerPrice, TriggerPriceType: priceType})
														edited := slices.ContainsFunc(sent(), func(req receivedJSONRPC) bool {
															return req.Method == "private/edit" || req.Method == "private/edit_by_label"
														})
														if takes {
															assert.NoErrorf(t, err, "ModifyOrder should edit the %s asked to trigger on price type %d with time in force %q, amount %v, price %v and trigger price %v", name, priceType, tif, change.amount, change.price, change.triggerPrice)
															assert.Truef(t, edited, "ModifyOrder should send the edit of the %s asked to trigger on price type %d with time in force %q, amount %v, price %v and trigger price %v", name, priceType, tif, change.amount, change.price, change.triggerPrice)
															return
														}
														assert.ErrorIsf(t, err, order.ErrUnknownPriceType, "ModifyOrder should refuse to have the %s trigger on price type %d with time in force %q, amount %v, price %v and trigger price %v", name, priceType, tif, change.amount, change.price, change.triggerPrice)
														assert.Falsef(t, edited, "ModifyOrder should not edit the %s asked to trigger on price type %d with time in force %q, amount %v, price %v and trigger price %v", name, priceType, tif, change.amount, change.price, change.triggerPrice)
													})
												}
											})
										}
									})
								}
							})
						}
					})
				}
			})
		}
	})

	t.Run("keeps a gateway trigger order's trigger and flags", func(t *testing.T) {
		t.Parallel()
		triggerOrders := map[string]string{
			"USDC-7": `{"order_id":"USDC-7","order_state":"untriggered","order_type":"stop_limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":84900,"trigger":"mark_price","trigger_price":85000,"amount":0.001,"reduce_only":true}`,
			"USDC-8": `{"order_id":"USDC-8","order_state":"untriggered","order_type":"stop_market","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":"market_price","trigger":"mark_price","trigger_price":84000,"amount":0.001}`,
			"USDC-9": `{"order_id":"USDC-9","order_state":"untriggered","order_type":"trailing_stop","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":"market_price","trigger":"mark_price","trigger_price":83000,"trigger_offset":500,"amount":0.001}`,
		}
		ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
			var params struct {
				OrderID string `json:"order_id"`
			}
			assert.NoError(t, json.Unmarshal(req.Params, &params), "the params should decode")
			switch req.Method {
			case "private/get_order_state":
				return `{"jsonrpc":"2.0","result":` + triggerOrders[params.OrderID] + `}`
			case "private/edit":
				return `{"jsonrpc":"2.0","result":{"order":` + triggerOrders[params.OrderID] + `,"trades":[]}}`
			}
			assert.Failf(t, "ModifyOrder should only read and edit the order", "sent %s", req.Method)
			return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
		})
		// The cases share ex and sent, which each drains after its edit, so they run in order
		for _, tc := range []struct {
			orderID string
			m       order.Modify
			exp     string
		}{
			{"USDC-7", order.Modify{Amount: 0.002}, `{"order_id":"USDC-7","amount":0.002,"price":84900,"post_only":false,"reduce_only":true,"trigger_price":85000}`},
			{"USDC-8", order.Modify{TriggerPrice: 83500}, `{"order_id":"USDC-8","amount":0.001,"post_only":false,"trigger_price":83500}`},
			// A trailing stop's trigger follows the market, so its offset is kept and its current trigger price not sent
			{"USDC-9", order.Modify{Amount: 0.002}, `{"order_id":"USDC-9","amount":0.002,"post_only":false,"trigger_offset":500}`},
		} {
			t.Run(subtestName(tc.orderID), func(t *testing.T) {
				m := tc.m
				m.OrderID, m.Pair, m.AssetType = tc.orderID, testUSDCPerpetual, asset.USDCMarginedFutures
				_, err := ex.ModifyOrder(t.Context(), &m)
				require.NoErrorf(t, err, "ModifyOrder must not error for %s", tc.orderID)
				var edits []string
				for _, req := range sent() {
					if req.Method == "private/edit" {
						edits = append(edits, string(req.Params))
					}
				}
				require.Lenf(t, edits, 1, "ModifyOrder must edit %s once", tc.orderID)
				assert.JSONEqf(t, tc.exp, edits[0], "ModifyOrder should keep %s's trigger and flags", tc.orderID)
			})
		}
	})

	t.Run("accepts the time in force an order was placed with", func(t *testing.T) {
		t.Parallel()
		limitOrder := func(id, tif, config string) string {
			return `{"order":{"order_id":"` + id + `","product_id":"BTC-USD","product_type":"SPOT","side":"BUY","status":"OPEN","order_type":"LIMIT","time_in_force":"` + tif + `","filled_size":"0","order_configuration":` + config + `}}`
		}
		var edits atomic.Int32
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body string
			switch r.Method + " " + r.URL.Path {
			case http.MethodGet + " /api/v3/brokerage/orders/historical/post-only-gtc":
				body = limitOrder("post-only-gtc", TimeInForceGoodUntilCancelled, `{"limit_limit_gtc":{"base_size":"1","limit_price":"80000","post_only":true}}`)
			case http.MethodGet + " /api/v3/brokerage/orders/historical/post-only-gtd":
				body = limitOrder("post-only-gtd", TimeInForceGoodUntilDateTime, `{"limit_limit_gtd":{"base_size":"1","limit_price":"80000","end_time":"2026-11-01T00:00:00Z","post_only":true}}`)
			case http.MethodGet + " /api/v3/brokerage/orders/historical/gtd":
				body = limitOrder("gtd", TimeInForceGoodUntilDateTime, `{"limit_limit_gtd":{"base_size":"1","limit_price":"80000","end_time":"2026-11-01T00:00:00Z"}}`)
			case http.MethodGet + " /api/v3/brokerage/orders/historical/gtc":
				body = limitOrder("gtc", TimeInForceGoodUntilCancelled, `{"limit_limit_gtc":{"base_size":"1","limit_price":"80000"}}`)
			case http.MethodPost + " /api/v3/brokerage/orders/edit":
				edits.Add(1)
				body = `{"success":true,"errors":[]}`
			default:
				http.NotFound(w, r)
				return
			}
			_, err := w.Write([]byte(body))
			assert.NoError(t, err, "writing the response should not error")
		}))
		// The time in force each order was placed with, as the engine copies it from its stored order into the edit. The cases
		// share ex and edits, which each reads before and after its edit, so they run in order
		for _, tc := range []struct {
			name    string
			orderID string
			tif     order.TimeInForce
		}{
			{"post only GTC order as post only", "post-only-gtc", order.PostOnly},
			{"post only GTD order as post only", "post-only-gtd", order.PostOnly},
			{"post only GTD order as GTD post only", "post-only-gtd", order.GoodTillDay | order.PostOnly},
			{"GTD order as GTD", "gtd", order.GoodTillDay},
			{"GTD order as GTT", "gtd", order.GoodTillTime},
			{"GTC order as GTC", "gtc", order.GoodTillCancel},
		} {
			t.Run(tc.name, func(t *testing.T) {
				before := edits.Load()
				_, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: tc.orderID, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Price: 81000, Amount: 1, TimeInForce: tc.tif})
				require.NoErrorf(t, err, "ModifyOrder must not error for %s with the time in force it was placed with, %s", tc.orderID, tc.tif)
				assert.Equalf(t, before+1, edits.Load(), "ModifyOrder should edit %s", tc.orderID)
			})
		}
		// A time in force the edit cannot apply is still refused before the edit is sent. The cases share ex and edits, which
		// each reads before and after calling ModifyOrder, so they run in order
		for _, tc := range []struct {
			name    string
			orderID string
			tif     order.TimeInForce
		}{
			{"GTC order as IOC", "gtc", order.ImmediateOrCancel},
			{"GTC order as FOK", "gtc", order.FillOrKill},
			{"GTC order as post only", "gtc", order.PostOnly},
			{"GTC order as GTT", "gtc", order.GoodTillTime},
			{"GTD order as GTC", "gtd", order.GoodTillCancel},
			{"post only GTC order as GTC", "post-only-gtc", order.GoodTillCancel},
		} {
			t.Run(tc.name, func(t *testing.T) {
				before := edits.Load()
				_, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: tc.orderID, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Price: 81000, Amount: 1, TimeInForce: tc.tif})
				assert.ErrorIsf(t, err, order.ErrUnsupportedTimeInForce, "ModifyOrder should refuse %s for %s", tc.tif, tc.orderID)
				assert.Equalf(t, before, edits.Load(), "ModifyOrder should not edit %s for %s", tc.orderID, tc.tif)
			})
		}
	})

	t.Run("keeps an Advanced Trade order's time in force", func(t *testing.T) {
		t.Parallel()
		var edits atomic.Int32
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body string
			switch r.Method + " " + r.URL.Path {
			case http.MethodGet + " /api/v3/brokerage/orders/historical/open-gtc":
				body = `{"order":{"order_id":"open-gtc","product_id":"BTC-USD","product_type":"SPOT","side":"BUY","status":"OPEN","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"80000","post_only":true}}}}`
			case http.MethodPost + " /api/v3/brokerage/orders/edit":
				edits.Add(1)
				body = `{"success":true,"errors":[]}`
			default:
				assert.Failf(t, "ModifyOrder should only read and edit the order", "%s %s", r.Method, r.URL.Path)
				http.NotFound(w, r)
				return
			}
			_, err := w.Write([]byte(body))
			assert.NoError(t, err, "writing the response should not error")
		}))
		_, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "open-gtc", Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Price: 81000, Amount: 1, TimeInForce: order.ImmediateOrCancel})
		assert.ErrorIs(t, err, order.ErrUnsupportedTimeInForce, "ModifyOrder should refuse a time in force Advanced Trade's edit cannot apply")
		assert.Zero(t, edits.Load(), "ModifyOrder should not edit an order whose time in force it cannot change")
		resp, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "open-gtc", Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Price: 81000, Amount: 1, TimeInForce: order.GoodTillCancel | order.PostOnly})
		require.NoError(t, err, "ModifyOrder must not error for the order's own time in force")
		assert.Equal(t, order.GoodTillCancel|order.PostOnly, resp.TimeInForce, "ModifyOrder should report the order's time in force")
		resp, err = ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "open-gtc", Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Price: 81000})
		require.NoError(t, err, "ModifyOrder must not error for a price change")
		assert.Equal(t, 1.0, resp.Amount, "ModifyOrder should keep the order's size")
		assert.Equal(t, order.GoodTillCancel|order.PostOnly, resp.TimeInForce, "ModifyOrder should report the time in force of the order it read")
		_, err = ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "open-gtc", Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Price: 81000, Amount: 2})
		require.NoError(t, err, "ModifyOrder must not error for a size change")
		size, ok := ex.orderSizes.get("open-gtc")
		require.True(t, ok, "ModifyOrder must record the edited size, which the user channel leaves out")
		assert.Equal(t, 2.0, size.base, "ModifyOrder should record the order's new size")
		assert.Equal(t, int32(3), edits.Load(), "ModifyOrder should edit the order for each change it can apply")
	})

	t.Run("does not edit an Advanced Trade order it cannot read", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name       string
			readStatus int
			read       string
			err        error
		}{
			{"returns the failed order lookup", http.StatusNotFound, testOrderNotFoundBody, order.ErrOrderNotFound},
			{"refuses an order whose time in force it cannot read", http.StatusOK, `{"order":{"order_id":"open-gtc","product_id":"BTC-USD","product_type":"SPOT","side":"BUY","status":"OPEN","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_LUNCH","filled_size":"0","order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"80000"}}}}`, errUnknownTimeInForce},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var edits atomic.Int32
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					status, body := http.StatusOK, `{"success":true,"errors":[]}`
					switch r.Method + " " + r.URL.Path {
					case http.MethodGet + " /api/v3/brokerage/orders/historical/open-gtc":
						status, body = tc.readStatus, tc.read
					case http.MethodPost + " /api/v3/brokerage/orders/edit":
						edits.Add(1)
					default:
						assert.Failf(t, "ModifyOrder should only read and edit the order", "%s %s", r.Method, r.URL.Path)
						http.NotFound(w, r)
						return
					}
					w.WriteHeader(status)
					_, err := w.Write([]byte(body))
					assert.NoError(t, err, "writing the response should not error")
				}))
				// The size left unset is the order's, so the order is read first
				resp, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "open-gtc", Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Price: 81000})
				require.ErrorIs(t, err, tc.err, "ModifyOrder must return why it cannot read the order")
				assert.Nil(t, resp, "ModifyOrder should return no edit")
				assert.Zero(t, edits.Load(), "ModifyOrder should not edit an order it cannot read")
			})
		}
	})
	t.Run("has a pending size lookup relay the order its read finds closed", func(t *testing.T) {
		t.Parallel()
		const orderID = "aaaaaaaa-1111-2222-3333-555555555555"
		row := func(status, filled string) string {
			return `{"order_id":"` + orderID + `","product_id":"BTC-USD","product_type":"SPOT","side":"SELL","status":"` + status + `","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"` + filled +
				`","size_in_quote":false,"order_configuration":{"limit_limit_gtc":{"base_size":"0.5","limit_price":"90000"}}}`
		}
		for _, tc := range []struct {
			filled string
			status order.Status
			// tif asks for another time in force, which ModifyOrder refuses before sending the edit
			tif order.TimeInForce
		}{
			{filled: "0", status: order.Cancelled},
			{filled: "0.1", status: order.PartiallyFilledCancelled},
			{filled: "0.1", status: order.PartiallyFilledCancelled, tif: order.FillOrKill},
		} {
			name := "having executed " + tc.filled
			if tc.tif != order.UnknownTIF {
				name += " and refused its time in force"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				listing, release := make(chan struct{}), make(chan struct{})
				listingOnce, releaseOnce := sync.OnceFunc(func() { close(listing) }), sync.OnceFunc(func() { close(release) })
				t.Cleanup(releaseOnce)
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body string
					switch r.Method + " " + r.URL.Path {
					case http.MethodGet + " /api/v3/brokerage/orders/historical/batch":
						listingOnce()
						if !awaitRelease(t, r, release) {
							return
						}
						// The list read the order before its cancellation
						body = `{"orders":[` + row(OrderStatusOpen, "0") + `],"has_next":false,"cursor":""}`
					case http.MethodGet + " /api/v3/brokerage/orders/historical/" + orderID:
						body = `{"order":` + row(OrderStatusCancelled, tc.filled) + `}`
					case http.MethodPost + " /api/v3/brokerage/orders/edit":
						body = `{"success":false,"errors":[{"edit_failure_reason":"ORDER_NOT_FOUND"}]}`
					default:
						assert.Failf(t, "ModifyOrder should read and edit the order, and the user channel look it up", "%s %s", r.Method, r.URL.Path)
						http.NotFound(w, r)
						return
					}
					_, err := w.Write([]byte(body))
					assert.NoError(t, err, "writing the response should not error")
				}))
				require.NoError(t, handleUser(t, ex, userOrderEnvelope(orderID, OrderTypeLimit, OrderStatusOpen, "0", "0.5")), "wsHandleUser must not error")
				awaitClosed(t, listing, "the order must be looked up")
				require.Len(t, relayed[[]order.Detail](ex), 1, "the user channel must relay the order as reported")
				_, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: orderID, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Price: 91000, Amount: 0.5, TimeInForce: tc.tif})
				if tc.tif != order.UnknownTIF {
					require.ErrorIs(t, err, order.ErrUnsupportedTimeInForce, "ModifyOrder must refuse a time in force the edit cannot carry")
				} else {
					require.Error(t, err, "ModifyOrder must return Coinbase's refusal to edit the closed order")
				}
				releaseOnce()
				awaitLookupsSettled(t, ex)
				got := relayed[[]order.Detail](ex)
				require.Len(t, got, 1, "the lookup must relay the order")
				require.Len(t, got[0], 1, "the lookup must relay the order alone")
				assert.Equal(t, tc.status, got[0][0].Status, "the lookup should relay the order as ModifyOrder's read found it")
				assert.Equal(t, 0.5, got[0][0].Amount, "the lookup should relay the size ModifyOrder's read found")
			})
		}
	})
}

func TestAdvancedTradeEditTimeInForce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                     string
		requested, existing, exp order.TimeInForce
	}{
		{"a good till day edit is a good till date one", order.GoodTillDay, order.GoodTillTime, order.GoodTillTime},
		{"a good till day edit of a good till cancelled order is a good till date one", order.GoodTillDay, order.GoodTillCancel, order.GoodTillTime},
		{"a post only good till day edit is a good till date one", order.GoodTillDay | order.PostOnly, order.GoodTillTime | order.PostOnly, order.GoodTillTime | order.PostOnly},
		{"a post only edit of a good till cancelled order takes its duration", order.PostOnly, order.GoodTillCancel, order.GoodTillCancel | order.PostOnly},
		{"a post only edit of a good till date order takes its duration", order.PostOnly, order.GoodTillTime | order.PostOnly, order.GoodTillTime | order.PostOnly},
		{"a post only edit takes no immediate or cancel duration", order.PostOnly, order.ImmediateOrCancel, order.PostOnly},
		{"a post only edit takes no fill or kill duration", order.PostOnly, order.FillOrKill, order.PostOnly},
		{"a good till cancelled edit keeps its duration", order.GoodTillCancel, order.GoodTillTime, order.GoodTillCancel},
		{"a good till time edit keeps its duration", order.GoodTillTime, order.GoodTillCancel, order.GoodTillTime},
		{"an immediate or cancel edit keeps its duration", order.ImmediateOrCancel, order.GoodTillCancel, order.ImmediateOrCancel},
		{"a fill or kill edit keeps its duration", order.FillOrKill, order.GoodTillCancel, order.FillOrKill},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, advancedTradeEditTimeInForce(tc.requested, tc.existing), "advancedTradeEditTimeInForce should give a %s edit of a %s order as Advanced Trade reports the order's", tc.requested, tc.existing)
		})
	}
}

// testWrapperDerivativesOrderID is the gateway order the wrapper's mock order tests act on
const testWrapperDerivativesOrderID = "USDC-1000000001"

func TestModifyDerivativesOrder(t *testing.T) {
	t.Parallel()
	// The order is a post only, reduce only order of an isolated margin subaccount, which the gateway only finds there
	const isolatedOrder = `{"order_id":"USDC-1","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":90000,"amount":0.002,"post_only":true,"reject_post_only":true,"reduce_only":true,"label":"gct-edit","isolated":true}`
	const otherOrders = `{"order_id":"USDC-2","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.001,"label":"gct-twice"},` +
		`{"order_id":"USDC-3","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80001,"amount":0.001,"label":"gct-twice"},` +
		`{"order_id":"ETH-4","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"ETH_USDC-PERPETUAL","direction":"buy","price":3000,"amount":0.1,"label":"gct-edit"}`
	ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
		switch req.Method {
		case "private/get_order_state":
			if !strings.Contains(string(req.Params), `"isolated":true`) {
				return `{"jsonrpc":"2.0","error":{"code":10004,"message":"order_not_found"}}`
			}
			return `{"jsonrpc":"2.0","result":` + isolatedOrder + `}`
		case "private/get_open_orders":
			// The gateway lists the isolated margin subaccounts' orders only when asked to
			if !strings.Contains(string(req.Params), `"include_isolated":true`) {
				return `{"jsonrpc":"2.0","result":[` + otherOrders + `]}`
			}
			return `{"jsonrpc":"2.0","result":[` + isolatedOrder + `,` + otherOrders + `]}`
		case "private/edit", "private/edit_by_label":
			return `{"jsonrpc":"2.0","result":{"order":` + isolatedOrder + `,"trades":[]}}`
		}
		assert.Failf(t, "ModifyOrder should only read and edit the order", "sent %s", req.Method)
		return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
	})
	sentFor := func(method string) []string {
		var params []string
		for _, req := range sent() {
			if req.Method == method {
				params = append(params, string(req.Params))
			}
		}
		return params
	}

	resp, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "USDC-1", Pair: testUSDCPerpetual, AssetType: asset.USDCMarginedFutures, Price: 91000})
	require.NoError(t, err, "ModifyOrder must not error editing an isolated margin order by its ID")
	assert.Equal(t, "USDC-1", resp.OrderID, "ModifyOrder should return the edited order")
	edits := sentFor("private/edit")
	require.Len(t, edits, 1, "ModifyOrder must edit the order once, in the scope holding it")
	assert.JSONEq(t, `{"order_id":"USDC-1","amount":0.002,"price":91000,"post_only":true,"reduce_only":true,"reject_post_only":true,"isolated":true}`, edits[0], "ModifyOrder should keep the order's amount and flags")

	_, err = ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "USDC-1", Pair: testUSDCPerpetual, AssetType: asset.USDCMarginedFutures, Amount: 0.003, TimeInForce: order.GoodTillCancel})
	require.NoError(t, err, "ModifyOrder must not error changing an order's time in force")
	edits = sentFor("private/edit")
	require.Len(t, edits, 1, "ModifyOrder must edit the order once")
	assert.JSONEq(t, `{"order_id":"USDC-1","amount":0.003,"price":90000,"post_only":false,"reduce_only":true,"isolated":true}`, edits[0], "ModifyOrder should clear post only for a time in force without it, and keep the price")

	_, err = ex.ModifyOrder(t.Context(), &order.Modify{ClientOrderID: "gct-edit", Pair: testUSDCPerpetual, AssetType: asset.USDCMarginedFutures, Price: 91000})
	require.NoError(t, err, "ModifyOrder must not error editing an isolated margin order by its label")
	edits = sentFor("private/edit_by_label")
	require.Len(t, edits, 1, "ModifyOrder must edit the order by its label once, in the scope holding it")
	assert.JSONEq(t, `{"label":"gct-edit","instrument_name":"BTC_USDC-PERPETUAL","amount":0.002,"price":91000,"post_only":true,"reduce_only":true,"reject_post_only":true,"isolated":true}`, edits[0], "ModifyOrder should edit the labelled order in its isolated margin subaccount")

	_, err = ex.ModifyOrder(t.Context(), &order.Modify{ClientOrderID: "gct-missing", Pair: testUSDCPerpetual, AssetType: asset.USDCMarginedFutures, Price: 91000})
	assert.ErrorIs(t, err, order.ErrOrderNotFound, "ModifyOrder should report a label no open order of the pair holds")
	_, err = ex.ModifyOrder(t.Context(), &order.Modify{ClientOrderID: "gct-twice", Pair: testUSDCPerpetual, AssetType: asset.USDCMarginedFutures, Price: 91000})
	assert.ErrorIs(t, err, errOrderLabelNotUnique, "ModifyOrder should refuse a label two open orders of the pair hold")
	assert.Empty(t, sentFor("private/edit_by_label"), "ModifyOrder should not edit by a label it cannot resolve to one order")

	// An edit cannot change how long an order rests, only whether it is post only
	_, err = ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "USDC-1", Pair: testUSDCPerpetual, AssetType: asset.USDCMarginedFutures, Price: 91000, TimeInForce: order.ImmediateOrCancel})
	assert.ErrorIs(t, err, order.ErrUnsupportedTimeInForce, "ModifyOrder should refuse a time in force the gateway's edit cannot apply")
	assert.Empty(t, sentFor("private/edit"), "ModifyOrder should not edit an order whose time in force it cannot change")

	t.Run("leaves a repricing post only order repricing", func(t *testing.T) {
		t.Parallel()
		// A post only order placed without reject_post_only, which the gateway reprices rather than rejects
		const repricing = `{"order_id":"USDC-1","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.002,"post_only":true,"reject_post_only":false}`
		ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
			switch req.Method {
			case "private/get_order_state":
				return `{"jsonrpc":"2.0","result":` + repricing + `}`
			case "private/edit":
				return `{"jsonrpc":"2.0","result":{"order":` + repricing + `,"trades":[]}}`
			}
			assert.Failf(t, "ModifyOrder should only read and edit the order", "sent %s", req.Method)
			return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
		})
		// The order manager passes the order's stored time in force with every modification
		_, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "USDC-1", Pair: testUSDCPerpetual, AssetType: asset.USDCMarginedFutures, Price: 80500, TimeInForce: order.GoodTillCancel | order.PostOnly})
		require.NoError(t, err, "ModifyOrder must not error")
		var edits []string
		for _, req := range sent() {
			if req.Method == "private/edit" {
				edits = append(edits, string(req.Params))
			}
		}
		require.Len(t, edits, 1, "ModifyOrder must edit the order once")
		assert.JSONEq(t, `{"order_id":"USDC-1","amount":0.002,"price":80500,"post_only":true}`, edits[0], "ModifyOrder should leave a repricing post only order repricing when its time in force keeps post only")
	})

	t.Run("returns the step of an edit that fails", func(t *testing.T) {
		t.Parallel()
		gatewayOrder := func(state, timeInForce string) string {
			return `{"order_id":"USDC-40","order_state":"` + state + `","order_type":"limit","time_in_force":"` + timeInForce + `","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.002,"label":"gct-step"}`
		}
		openOrder := gatewayOrder(DerivativesOrderStateOpen, DerivativesTimeInForceGoodTilCancelled)
		edited := `{"jsonrpc":"2.0","result":{"order":` + openOrder + `,"trades":[]}}`
		answers := map[string]string{
			"private/get_order_state": `{"jsonrpc":"2.0","result":` + openOrder + `}`,
			"private/get_open_orders": `{"jsonrpc":"2.0","result":[` + openOrder + `]}`,
			"private/edit":            edited,
			"private/edit_by_label":   edited,
		}
		for _, tc := range []struct {
			name           string
			orderID, label string
			timeInForce    order.TimeInForce
			method, reply  string
			err            error
			refusal        *DerivativesError
			edits          int
		}{
			{
				name:    "returns the failed lookup of an order neither scope holds",
				orderID: "USDC-40",
				method:  "private/get_order_state",
				reply:   `{"jsonrpc":"2.0","error":{"code":10004,"message":"order_not_found"}}`,
				err:     order.ErrOrderNotFound,
				refusal: &DerivativesError{Code: 10004, Message: derivativesOrderNotFound},
			},
			{
				name:    "returns a refused order lookup",
				orderID: "USDC-40",
				method:  "private/get_order_state",
				reply:   `{"jsonrpc":"2.0","error":{"code":10028,"message":"too_many_requests"}}`,
				err:     request.ErrAuthRequestFailed,
				refusal: &DerivativesError{Code: 10028, Message: "too_many_requests"},
			},
			{
				name:    "returns a refused open orders listing",
				label:   "gct-step",
				method:  "private/get_open_orders",
				reply:   `{"jsonrpc":"2.0","error":{"code":10028,"message":"too_many_requests"}}`,
				err:     request.ErrAuthRequestFailed,
				refusal: &DerivativesError{Code: 10028, Message: "too_many_requests"},
			},
			{
				name:        "refuses an order whose time in force it cannot read",
				orderID:     "USDC-40",
				timeInForce: order.PostOnly,
				method:      "private/get_order_state",
				reply:       `{"jsonrpc":"2.0","result":` + gatewayOrder(DerivativesOrderStateOpen, "good_til_lunch") + `}`,
				err:         order.ErrInvalidTimeInForce,
			},
			{
				name:    "returns the gateway's refusal of the edit",
				orderID: "USDC-40",
				method:  "private/edit",
				reply:   `{"jsonrpc":"2.0","error":{"code":11044,"message":"not_open_order"}}`,
				err:     request.ErrAuthRequestFailed,
				refusal: &DerivativesError{Code: 11044, Message: "not_open_order"},
				edits:   1,
			},
			{
				name:    "reports an edited order it cannot read",
				orderID: "USDC-40",
				method:  "private/edit",
				reply:   `{"jsonrpc":"2.0","result":{"order":` + gatewayOrder("lost", DerivativesTimeInForceGoodTilCancelled) + `,"trades":[]}}`,
				err:     errDerivativesUnknownOrderState,
				edits:   1,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
					if req.Method == tc.method {
						return tc.reply
					}
					if answer, ok := answers[req.Method]; ok {
						return answer
					}
					assert.Failf(t, "ModifyOrder should only read and edit the order", "sent %s", req.Method)
					return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
				})
				_, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: tc.orderID, ClientOrderID: tc.label, Pair: testUSDCPerpetual, AssetType: asset.USDCMarginedFutures, Price: 80500, TimeInForce: tc.timeInForce})
				require.ErrorIs(t, err, tc.err, "ModifyOrder must return the step that failed")
				if tc.refusal != nil {
					var refusal *DerivativesError
					require.ErrorAs(t, err, &refusal, "ModifyOrder must return the gateway's error")
					assert.Equal(t, tc.refusal, refusal, "ModifyOrder should return the gateway's refusal")
				}
				var edits int
				for _, req := range sent() {
					if req.Method == "private/edit" || req.Method == "private/edit_by_label" {
						edits++
					}
				}
				assert.Equal(t, tc.edits, edits, "ModifyOrder should edit the order only once it has read it")
			})
		}
	})

	t.Run("returns the edited order", func(t *testing.T) {
		t.Parallel()
		// A partly filled order the edit reprices, so what remains of it differs from its amount
		const open = `{"order_id":"USDC-50","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.002,"filled_amount":0.0005,"label":"gct-remainder","creation_timestamp":1792281600000,"last_update_timestamp":1792281600000}`
		const edited = `{"order_id":"USDC-50","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80500,"amount":0.002,"filled_amount":0.0005,"label":"gct-remainder","creation_timestamp":1792281600000,"last_update_timestamp":1792281660000}`
		for _, tc := range []struct {
			name           string
			orderID, label string
		}{
			{"by its ID", "USDC-50", ""},
			{"by its label", "", "gct-remainder"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
					switch req.Method {
					case "private/get_order_state":
						return `{"jsonrpc":"2.0","result":` + open + `}`
					case "private/get_open_orders":
						// The gateway lists only the open orders of the kind asked for
						var params DerivativesOpenOrdersRequest
						assert.NoError(t, json.Unmarshal(req.Params, &params), "the params should decode")
						if params.Kind != DerivativesKindFuture {
							return `{"jsonrpc":"2.0","result":[]}`
						}
						return `{"jsonrpc":"2.0","result":[` + open + `]}`
					case "private/edit", "private/edit_by_label":
						return `{"jsonrpc":"2.0","result":{"order":` + edited + `,"trades":[]}}`
					}
					assert.Failf(t, "ModifyOrder should only read and edit the order", "sent %s", req.Method)
					return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
				})
				resp, err := ex.ModifyOrder(t.Context(), &order.Modify{Exchange: ex.Name, OrderID: tc.orderID, ClientOrderID: tc.label, Pair: testUSDCPerpetual, AssetType: asset.USDCMarginedFutures, Price: 80500})
				var listings []string
				for _, req := range sent() {
					if req.Method == "private/get_open_orders" {
						listings = append(listings, string(req.Params))
					}
				}
				if tc.label == "" {
					assert.Empty(t, listings, "ModifyOrder should not list the open orders to edit an order by its ID")
				} else if assert.Len(t, listings, 1, "ModifyOrder should list the open orders once to find the labelled order") {
					assert.JSONEq(t, `{"kind":"future","include_isolated":true}`, listings[0], "ModifyOrder should look for the labelled order among every open futures order, the isolated margin subaccounts' included")
				}
				require.NoError(t, err, "ModifyOrder must not error")
				exp := &order.ModifyResponse{
					Exchange:        ex.Name,
					OrderID:         "USDC-50",
					ClientOrderID:   "gct-remainder",
					Pair:            testUSDCPerpetual,
					Type:            order.Limit,
					Side:            order.Buy,
					Status:          order.PartiallyFilled,
					AssetType:       asset.USDCMarginedFutures,
					TimeInForce:     order.GoodTillCancel,
					Price:           80500,
					Amount:          0.002,
					RemainingAmount: 0.0015,
					Date:            time.UnixMilli(1792281600000),
					LastUpdated:     time.UnixMilli(1792281660000),
				}
				assert.Equal(t, exp, resp, "ModifyOrder should return the edited order with what remains of it")
			})
		}
	})
}

// newDerivativesMethodServer returns an exchange whose gateway HTTP requests are each answered with the body answer
// returns for it, once checked as assertDerivativesHTTPRequest checks them, and a function returning the requests sent
// since it was last called
func newDerivativesMethodServer(t *testing.T, answer func(req receivedJSONRPC) string) (ex *Exchange, sent func() []receivedJSONRPC) {
	t.Helper()
	var mu sync.Mutex
	var requests []receivedJSONRPC
	ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, ok := readJSONRPC(t, r)
		if !ok {
			return
		}
		assertDerivativesHTTPRequest(t, r, req)
		mu.Lock()
		requests = append(requests, req)
		mu.Unlock()
		writeJSONRPC(t, w, answer(req))
	}))
	return ex, func() []receivedJSONRPC {
		mu.Lock()
		defer mu.Unlock()
		got := requests
		requests = nil
		return got
	}
}

// derivativesTradingRefusalByScope answers a request naming the main account with the gateway's not_owner_of_order and
// one naming the isolated margin subaccounts with its order_not_found, so a test tells the scopes' refusals apart
func derivativesTradingRefusalByScope(req receivedJSONRPC) string {
	if strings.Contains(string(req.Params), `"isolated":true`) {
		return derivativesTradingOrderNotFound
	}
	return derivativesTradingNotOwnerOfOrder
}

// derivativesRefusals returns the gateway refusals err holds, in order
func derivativesRefusals(err error) []*DerivativesError {
	switch v := err.(type) {
	case *DerivativesError:
		return []*DerivativesError{v}
	case interface{ Unwrap() []error }:
		var refusals []*DerivativesError
		for _, wrapped := range v.Unwrap() {
			refusals = append(refusals, derivativesRefusals(wrapped)...)
		}
		return refusals
	case interface{ Unwrap() error }:
		return derivativesRefusals(v.Unwrap())
	}
	return nil
}

// assertDerivativesScopesRefused checks that err holds the gateway's refusal of an order in each scope a wrapper looked
// in, main account first: in the mock build the not_owner_of_order and order_not_found derivativesTradingRefusalByScope
// answers with, and live a refusal in each that assertDerivativesLiveOrderRefusal accepts
func assertDerivativesScopesRefused(t *testing.T, err error, method string) {
	t.Helper()
	refusals := derivativesRefusals(err)
	if mockTests {
		exp := []*DerivativesError{{Code: 10029, Message: "not_owner_of_order"}, {Code: 10004, Message: "order_not_found"}}
		assert.Equalf(t, exp, refusals, "%s should return the main account's refusal, then the isolated margin subaccounts'", method)
		return
	}
	if assert.Lenf(t, refusals, 2, "%s should return the gateway's refusal in each scope, not %v", method, err) {
		for _, refusal := range refusals {
			assertDerivativesLiveOrderRefusal(t, refusal, method)
		}
	}
}

// testWrapperDerivativesOpenOrders are open orders of the USDC perpetuals in the main account and two isolated margin
// subaccounts, and of an inverse perpetual
const testWrapperDerivativesOpenOrders = `[` +
	`{"order_id":"USDC-1","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000},` +
	`{"order_id":"USDC-2","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":90000,"amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000},` +
	`{"order_id":"USDC-3","order_state":"untriggered","order_type":"stop_limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":90100,"trigger":"mark_price","trigger_price":90000,"amount":0.001,"isolated":true,"user_id":123456,"main_uid":1000,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000},` +
	`{"order_id":"USDC-4","order_state":"untriggered","order_type":"stop_market","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":"market_price","trigger":"mark_price","trigger_price":91000,"amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000},` +
	`{"order_id":"USDC-5","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":79000,"amount":0.001,"post_only":true,"reject_post_only":true,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000},` +
	`{"order_id":"USDC-6","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"SOL_USDC-PERPETUAL","direction":"buy","price":100,"amount":1,"isolated":true,"user_id":123457,"main_uid":1000,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000},` +
	`{"order_id":"7","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","price":80000,"amount":10,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000}` +
	`]`

// orderIDs returns the IDs of orders
func orderIDs(orders []order.Detail) []string {
	ids := make([]string, len(orders))
	for i := range orders {
		ids[i] = orders[i].OrderID
	}
	return ids
}

// sideRequests are the sides a request can ask for one side's orders by, each with the side of the orders Coinbase lists
// that it matches: Buy, Sell, AnySide for both or UnknownSide for neither
var sideRequests = []struct {
	side, matches order.Side
}{
	{order.AnySide, order.AnySide},
	{order.Buy, order.Buy},
	{order.Bid, order.Buy},
	{order.Long, order.Buy},
	{order.Sell, order.Sell},
	{order.Ask, order.Sell},
	{order.Short, order.Sell},
	{order.ClosePosition, order.UnknownSide},
}

// sideListingOrder is an order of a side listing
type sideListingOrder struct {
	side order.Side
	// created and updated are the order's times in seconds after 2026-10-18T00:00:00Z
	created, updated                                     int
	partlyFilled, isolated, postOnly, reduceOnly, scaled bool
}

// sideListing is a side listing's orders, newest first: a sell and a partly filled buy created in the same millisecond;
// two buys of an isolated margin subaccount created in the same millisecond, the first post only, reduce only and
// updated after every other order; a partly filled reduce only sell of the subaccount's; and, on Advanced Trade alone,
// a scaled buy. Advanced Trade has no isolated margin, post only or reduce only flag here
var sideListing = []sideListingOrder{
	{side: order.Sell, created: 4, updated: 4},
	{side: order.Buy, created: 4, updated: 4, partlyFilled: true},
	{side: order.Buy, created: 3, updated: 6, isolated: true, postOnly: true, reduceOnly: true},
	{side: order.Buy, created: 3, updated: 3, isolated: true},
	{side: order.Sell, created: 2, updated: 2, isolated: true, partlyFilled: true, reduceOnly: true},
	{side: order.Buy, created: 1, updated: 1, scaled: true},
}

// sideListingIDs are the IDs of each asset's side listing, which sort its buys in neither their listed order nor its
// reverse, and the orders created together in their listed order
var sideListingIDs = map[asset.Item][]string{
	asset.Spot:                {"sell-12", "buy-16", "buy-14", "buy-15", "sell-11", "buy-13"},
	asset.Futures:             {"sell-22", "buy-26", "buy-24", "buy-25", "sell-21", "buy-23"},
	asset.CoinMarginedFutures: {"32", "36", "34", "35", "31"},
	asset.USDCMarginedFutures: {"USDC-42", "USDC-46", "USDC-44", "USDC-45", "USDC-41"},
}

// sideListingExecuted is the amount a partly filled order of an asset's side listing has executed
var sideListingExecuted = map[asset.Item]float64{
	asset.Spot:                0.4,
	asset.Futures:             1,
	asset.CoinMarginedFutures: 10,
	asset.USDCMarginedFutures: 0.001,
}

// sideListingAt returns the Unix millisecond timestamp seconds after a side listing's epoch
func sideListingAt(seconds int) string {
	return strconv.FormatInt(time.Date(2026, 10, 18, 0, 0, seconds, 0, time.UTC).UnixMilli(), 10)
}

// sideListingAdvancedTradeOrders returns the orders of an Advanced Trade asset's side listing, in a status, as Coinbase
// lists them, the partly filled ones unfilled when unfilled is set
func sideListingAdvancedTradeOrders(a asset.Item, status string, unfilled bool) []string {
	productID, productType, size, filled := "BTC-USD", ProductTypeSpot, "1", "0.4"
	if a == asset.Futures {
		productID, productType, size, filled = "BIP-20DEC30-CDE", ProductTypeFuture, "2", "1"
	}
	ids := sideListingIDs[a]
	orders := make([]string, len(ids))
	for i, id := range ids {
		o := sideListing[i]
		side, executed, orderType := OrderSideBuy, "0", OrderTypeLimit
		if o.side == order.Sell {
			side = OrderSideSell
		}
		if o.partlyFilled && !unfilled {
			executed = filled
		}
		if o.scaled {
			orderType = OrderTypeScaled
		}
		orders[i] = `{"order_id":"` + id + `","product_id":"` + productID + `","product_type":"` + productType + `","side":"` + side + `","status":"` + status + `","order_type":"` + orderType + `","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"` + executed + `","order_configuration":{"limit_limit_gtc":{"base_size":"` + size + `","limit_price":"80000"}}}`
	}
	return orders
}

// sideListingGatewayOrders returns the orders of a perpetual asset's side listing, in a state, as the gateway lists them
func sideListingGatewayOrders(a asset.Item, state string) []string {
	instrument, amount, filled := "BTC_USDC-PERPETUAL", "0.002", "0.001"
	if a == asset.CoinMarginedFutures {
		instrument, amount, filled = "BTC-PERPETUAL", "20", "10"
	}
	ids := sideListingIDs[a]
	orders := make([]string, len(ids))
	for i, id := range ids {
		o := sideListing[i]
		direction, executed, flags := "buy", "0", ""
		if o.side == order.Sell {
			direction = "sell"
		}
		if o.partlyFilled {
			executed = filled
		}
		if o.postOnly {
			flags += `"post_only":true,`
		}
		if o.reduceOnly {
			flags += `"reduce_only":true,`
		}
		if o.isolated {
			flags += `"isolated":true,"user_id":123456,"main_uid":1000,`
		}
		orders[i] = `{"order_id":"` + id + `","order_state":"` + state + `","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"` + instrument + `","direction":"` + direction + `","price":80000,"amount":` + amount + `,"filled_amount":` + executed + `,` + flags + `"creation_timestamp":` + sideListingAt(o.created) + `,"last_update_timestamp":` + sideListingAt(o.updated) + `}`
	}
	return orders
}

// sideListingMatches returns the summary of each order of an asset's side listing whose side is matches, or of every
// order for AnySide, newest first
func sideListingMatches(a asset.Item, matches order.Side) []string {
	var exp []string
	for i, id := range sideListingIDs[a] {
		o := sideListing[i]
		if matches != order.AnySide && o.side != matches {
			continue
		}
		orderType, executed := order.Limit, 0.0
		if o.scaled {
			orderType = order.UnknownType
		}
		if o.partlyFilled {
			executed = sideListingExecuted[a]
		}
		exp = append(exp, id+" "+o.side.String()+" "+orderType.String()+" "+strconv.FormatFloat(executed, 'f', -1, 64))
	}
	return exp
}

// orderSummaries returns the "ID SIDE TYPE EXECUTED" of each order, nil for none
func orderSummaries(orders []order.Detail) []string {
	if len(orders) == 0 {
		return nil
	}
	summaries := make([]string, len(orders))
	for i := range orders {
		summaries[i] = orders[i].OrderID + " " + orders[i].Side.String() + " " + orders[i].Type.String() + " " + strconv.FormatFloat(orders[i].ExecutedAmount, 'f', -1, 64)
	}
	return summaries
}

// sideListingPage returns the page of an Advanced Trade listing of orders a request's cursor asks for: the first order
// alone, then the rest
func sideListingPage(t *testing.T, r *http.Request, orders []string) string {
	t.Helper()
	switch cursor := r.URL.Query().Get("cursor"); {
	case cursor == "" && len(orders) > 1:
		return `{"orders":[` + orders[0] + `],"has_next":true,"cursor":"page-2"}`
	case cursor == "page-2":
		return `{"orders":[` + strings.Join(orders[1:], ",") + `],"has_next":false,"cursor":""}`
	case cursor != "":
		assert.Failf(t, "the listing should only ask for its pages", "cursor %q", cursor)
	}
	return `{"orders":[` + strings.Join(orders, ",") + `],"has_next":false,"cursor":""}`
}

// sideListingGateway returns a gateway answering the requests of a perpetual asset's side listing, calling during
// first: its open orders, the isolated margin subaccount's included; its history, the main account's recent store
// holding its first two orders in two pages, the subaccount's recent store its sell and, with another set, an order of
// another instrument it held before, and the subaccount's historical store its two buys; and each cancel with the order
// cancelled. It reports handling only those methods
func sideListingGateway(t *testing.T, a asset.Item, another bool, during func()) func(method string, params []byte) (string, bool) {
	t.Helper()
	ids := sideListingIDs[a]
	open := sideListingGatewayOrders(a, "open")
	cancelled := sideListingGatewayOrders(a, "cancelled")
	settlement := "USDC"
	if a == asset.CoinMarginedFutures {
		settlement = "BTC"
	}
	return func(method string, params []byte) (string, bool) {
		switch method {
		case "private/get_open_orders":
			during()
			assert.JSONEq(t, `{"kind":"future","include_isolated":true}`, string(params), "the open order list should include the isolated margin subaccounts' orders")
			return `{"jsonrpc":"2.0","result":[` + strings.Join(open, ",") + `]}`, true
		case "private/get_subaccounts":
			during()
			return `{"jsonrpc":"2.0","result":[{"id":1000,"type":"main","isolated":null},{"id":123456,"type":"subaccount","isolated":true}]}`, true
		case "private/get_order_history_by_instrument", "private/get_order_history_by_currency":
			during()
			var history struct {
				Currency        string `json:"currency"`
				SubaccountID    uint64 `json:"subaccount_id"`
				Historical      bool   `json:"historical"`
				Continuation    string `json:"continuation"`
				IncludeOld      bool   `json:"include_old"`
				IncludeUnfilled bool   `json:"include_unfilled"`
			}
			assert.NoError(t, json.Unmarshal(params, &history), "the history params should decode")
			assert.True(t, history.IncludeOld && history.IncludeUnfilled, "the history should include old and unfilled orders")
			switch {
			case method == "private/get_order_history_by_currency" && history.Currency != settlement:
			case history.SubaccountID == 0 && history.Historical:
			case history.SubaccountID == 0 && history.Continuation == "":
				return historyReply("page-2", cancelled[:1]...), true
			case history.SubaccountID == 0 && history.Continuation == "page-2":
				return historyReply("none", cancelled[1:2]...), true
			case history.SubaccountID == 0:
				assert.Failf(t, "the history should only ask for its pages", "continuation %q", history.Continuation)
			case !history.Historical && another:
				return historyReply("none", cancelled[4], `{"order_id":"USDC-49","order_state":"cancelled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"SOL_USDC-PERPETUAL","direction":"buy","price":100,"amount":1,"filled_amount":0,"isolated":true,"user_id":123456,"main_uid":1000,"creation_timestamp":`+sideListingAt(0)+`,"last_update_timestamp":`+sideListingAt(0)+`}`), true
			case !history.Historical:
				return historyReply("none", cancelled[4]), true
			default:
				return historyReply("none", cancelled[2:4]...), true
			}
			return historyReply("none"), true
		case "private/cancel":
			during()
			var cancel struct {
				OrderID string `json:"order_id"`
			}
			assert.NoError(t, json.Unmarshal(params, &cancel), "the cancel params should decode")
			if i := slices.Index(ids, cancel.OrderID); i != -1 {
				return `{"jsonrpc":"2.0","result":` + cancelled[i] + `}`, true
			}
			assert.Failf(t, "the cancel should name an order of the listing", "order %q", cancel.OrderID)
			return `{"jsonrpc":"2.0","error":{"code":11044,"message":"not_open_order"}}`, true
		case "private/cancel_all_by_instrument", "private/cancel_all_by_currency", "private/cancel_all":
			assert.Failf(t, "the orders of a side should be cancelled one at a time", "sent %s", method)
			return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`, true
		}
		return "", false
	}
}

// newSideListingGatewayExchange returns an exchange whose gateway requests a side listing's gateway answers, over HTTP,
// or with websocket set over the gateway's authenticated websocket, which needs the mock gateway websocket
func newSideListingGatewayExchange(t *testing.T, answer func(method string, params []byte) (string, bool), websocket bool) (*Exchange, *derivativesVenue) {
	t.Helper()
	if websocket {
		if !mockTests {
			t.Skip("the mock gateway websocket answers the side listing")
		}
		ex, venue := newDerivativesWebsocketTestExchange(t)
		require.True(t, ex.derivativesOverWebsocket(t.Context(), true), "the gateway's authenticated websocket must carry the side listing's requests")
		venue.respondWith(func(method string, params []byte) ([]byte, bool) {
			body, handled := answer(method, params)
			return []byte(body), handled
		})
		return ex, venue
	}
	ex, _ := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
		if body, handled := answer(req.Method, req.Params); handled {
			return body
		}
		assert.Failf(t, "the side listing should only be asked for its orders", "sent %s", req.Method)
		return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
	})
	return ex, nil
}

func TestDerivativesOrderHistory(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)
	at := func(offset time.Duration) string { return strconv.FormatInt(start.Add(offset).UnixMilli(), 10) }
	historyOrder := func(id, instrument, state string, created, updated time.Duration, isolated bool) string {
		return `{"order_id":"` + id + `","order_state":"` + state + `","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"` + instrument +
			`","direction":"buy","price":80000,"amount":0.001,"creation_timestamp":` + at(created) + `,"last_update_timestamp":` + at(updated) +
			flagIfTrue("isolated", isolated) + `}`
	}
	ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
		historical := strings.Contains(string(req.Params), `"historical":true`)
		switch {
		case req.Method == "private/get_subaccounts":
			return `{"jsonrpc":"2.0","result":[{"id":1000,"type":"main","isolated":null},{"id":123456,"type":"subaccount","isolated":true,"isolated_margin_instrument":"BTC_USDC-PERPETUAL"},{"id":777,"type":"subaccount","isolated":null}]}`
		case req.Method == "private/get_order_history_by_instrument" && !historical:
			// The recent store holds the cancelled order's latest state
			return historyReply("none", historyOrder("USDC-10", "BTC_USDC-PERPETUAL", "filled", 2*time.Hour, 3*time.Hour, false), historyOrder("USDC-11", "BTC_USDC-PERPETUAL", "cancelled", time.Hour, 90*time.Minute, false))
		case req.Method == "private/get_order_history_by_instrument":
			return historyReply("none", historyOrder("USDC-11", "BTC_USDC-PERPETUAL", "open", time.Hour, 70*time.Minute, false), historyOrder("USDC-13", "BTC_USDC-PERPETUAL", "filled", 30*time.Minute, 40*time.Minute, false), historyOrder("USDC-12", "BTC_USDC-PERPETUAL", "filled", -time.Hour, -time.Hour, false))
		case req.Method == "private/get_order_history_by_currency" && strings.Contains(string(req.Params), `"subaccount_id":123456`) && !historical:
			return historyReply("none", historyOrder("USDC-14", "BTC_USDC-PERPETUAL", "filled", 20*time.Minute, 25*time.Minute, true), historyOrder("USDC-15", "SOL_USDC-PERPETUAL", "filled", 10*time.Minute, 15*time.Minute, true))
		case req.Method == "private/get_order_history_by_currency" && strings.Contains(string(req.Params), `"subaccount_id":123456`):
			return historyReply("none")
		}
		assert.Failf(t, "GetOrderHistory should read the main account's and isolated margin subaccounts' history", "sent %s %s", req.Method, req.Params)
		return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
	})
	orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDCMarginedFutures, Pairs: currency.Pairs{testUSDCPerpetual}, Side: order.AnySide, Type: order.AnyType, StartTime: start, EndTime: start.Add(4 * time.Hour)})
	require.NoError(t, err, "GetOrderHistory must not error")
	assert.Equal(t, []string{"USDC-10", "USDC-11", "USDC-13", "USDC-14"}, orderIDs(orders), "GetOrderHistory should return both stores' and the isolated margin subaccount's orders of the pair, newest first")
	require.Len(t, orders, 4, "GetOrderHistory must return the four orders")
	assert.Equal(t, order.Cancelled, orders[1].Status, "GetOrderHistory should keep an order's latest state")
	assert.Equal(t, margin.Isolated, orders[3].MarginType, "GetOrderHistory should report the isolated margin subaccount's order isolated")
	requests := sent()
	methods := make([]string, len(requests))
	for i, req := range requests {
		methods[i] = req.Method + " " + string(req.Params)
	}
	assert.ElementsMatch(t, []string{
		listSubaccounts,
		historyByInstrument("BTC_USDC-PERPETUAL", "", false),
		historyByInstrument("BTC_USDC-PERPETUAL", "", true),
		historyByCurrency("USDC", "123456", "", false),
		historyByCurrency("USDC", "123456", "", true),
	}, methods, "GetOrderHistory should read the history of the main account and the isolated margin subaccount alone, from both stores")
	t.Run("pages the history", func(t *testing.T) {
		t.Parallel()
		start := time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)
		historyOrder := func(id string, created, updated time.Time) string {
			return `{"order_id":"` + id + `","order_state":"filled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.001,"creation_timestamp":` +
				strconv.FormatInt(created.UnixMilli(), 10) + `,"last_update_timestamp":` + strconv.FormatInt(updated.UnixMilli(), 10) + `}`
		}
		var continuations []string
		var mu sync.Mutex
		ex, _ := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
			if req.Method == "private/get_subaccounts" {
				return `{"jsonrpc":"2.0","result":[{"id":1000,"type":"main","isolated":null}]}`
			}
			var params struct {
				Continuation string `json:"continuation"`
				Historical   bool   `json:"historical"`
			}
			assert.NoError(t, json.Unmarshal(req.Params, &params), "the history params should decode")
			if params.Historical {
				return `{"jsonrpc":"2.0","result":{"orders":[],"continuation":"none"}}`
			}
			mu.Lock()
			continuations = append(continuations, params.Continuation)
			mu.Unlock()
			switch params.Continuation {
			case "":
				// The page's last order was created before the start but updated after it, so earlier pages can still
				// hold orders created after it
				return `{"jsonrpc":"2.0","result":{"orders":[` + historyOrder("USDC-1", start.Add(time.Hour), start.Add(time.Hour)) + `,` + historyOrder("USDC-2", start.Add(-time.Hour), start.Add(2*time.Hour)) + `],"continuation":"page-2"}}`
			case "page-2":
				return `{"jsonrpc":"2.0","result":{"orders":[` + historyOrder("USDC-3", start.Add(time.Minute), start.Add(time.Minute)) + `,` + historyOrder("USDC-4", start.Add(-2*time.Hour), start.Add(-2*time.Hour)) + `],"continuation":"page-3"}}`
			}
			assert.Failf(t, "the history should stop paging once a page's last order was updated before the start", "continuation %q", params.Continuation)
			return `{"jsonrpc":"2.0","result":{"orders":[],"continuation":"none"}}`
		})
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDCMarginedFutures, Pairs: currency.Pairs{testUSDCPerpetual}, Side: order.AnySide, Type: order.AnyType, StartTime: start, EndTime: start.Add(4 * time.Hour)})
		require.NoError(t, err, "GetOrderHistory must not error")
		assert.Equal(t, []string{"USDC-1", "USDC-3"}, orderIDs(orders), "GetOrderHistory should return the orders created in the window from every page")
		assert.Equal(t, []string{"", "page-2"}, continuations, "GetOrderHistory should page on past an order created before the start but updated after it")

		stalled, _ := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
			if req.Method == "private/get_subaccounts" {
				return `{"jsonrpc":"2.0","result":[]}`
			}
			return `{"jsonrpc":"2.0","result":{"orders":[` + historyOrder("USDC-1", start.Add(time.Hour), start.Add(time.Hour)) + `],"continuation":"same"}}`
		})
		_, err = stalled.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDCMarginedFutures, Pairs: currency.Pairs{testUSDCPerpetual}, Side: order.AnySide, Type: order.AnyType})
		assert.ErrorIs(t, err, errListPagingStalled, "GetOrderHistory should stop a history whose continuation does not advance")

		var cyclingRequests atomic.Int32
		cycling, _ := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
			if req.Method == "private/get_subaccounts" {
				return `{"jsonrpc":"2.0","result":[]}`
			}
			// A history paging its cycle forever is stopped, failing the test
			if cyclingRequests.Add(1) > 10 {
				assert.Fail(t, "GetOrderHistory should stop paging once a continuation repeats")
				return `{"jsonrpc":"2.0","error":{"code":11000,"message":"paged in a loop"}}`
			}
			next := "page-a"
			if strings.Contains(string(req.Params), `"continuation":"page-a"`) {
				next = "page-b"
			}
			return `{"jsonrpc":"2.0","result":{"orders":[` + historyOrder("USDC-1", start.Add(time.Hour), start.Add(time.Hour)) + `],"continuation":"` + next + `"}}`
		})
		_, err = cycling.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDCMarginedFutures, Pairs: currency.Pairs{testUSDCPerpetual}, Side: order.AnySide, Type: order.AnyType})
		assert.ErrorIs(t, err, errListPagingStalled, "GetOrderHistory should stop a history whose continuations cycle")
	})
}

// historyByInstrument describes, as describedRequests does, a gateway order history request for an instrument
func historyByInstrument(instrument, continuation string, historical bool) string {
	return `private/get_order_history_by_instrument {"instrument_name":"` + instrument + `","count":1000,"include_old":true,"include_unfilled":true,"with_continuation":true` +
		historyPage(continuation, historical) + `}`
}

// historyByCurrency describes, as describedRequests does, a gateway order history request for a currency's futures, of
// the main account or, with a subaccount ID, a subaccount
func historyByCurrency(c, subaccount, continuation string, historical bool) string {
	params := `{"kind":"future","count":1000,"include_old":true,"include_unfilled":true,"with_continuation":true` + historyPage(continuation, historical)
	if subaccount != "" {
		params += `,"subaccount_id":` + subaccount
	}
	return `private/get_order_history_by_currency ` + params + `,"currency":"` + c + `"}`
}

// historyPage returns the params naming an order history request's page and store
func historyPage(continuation string, historical bool) string {
	var params string
	if continuation != "" {
		params = `,"continuation":"` + continuation + `"`
	}
	return params + flagIfTrue("historical", historical)
}

// flagIfTrue returns a flag to follow a gateway message's other fields, or nothing when it is false, as the gateway
// sends an order's isolated and quote flags only when they are true
func flagIfTrue(name string, value bool) string {
	if value {
		return `,"` + name + `":true`
	}
	return ""
}

// historyOf returns a page of filled orders of the BTC USDC perpetual, each last updated the given minutes after
// testWrapperWindowStart, half an hour after it was created, with the continuation of the page after it
func historyOf(continuation string, updated map[string]int) string {
	orders := make([]string, 0, len(updated))
	for _, id := range slices.SortedFunc(maps.Keys(updated), func(a, b string) int { return cmp.Compare(updated[b], updated[a]) }) {
		at := testWrapperWindowStart.Add(time.Duration(updated[id]) * time.Minute)
		orders = append(orders, `{"order_id":"`+id+`","order_state":"filled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.001,"filled_amount":0.001,"average_price":80000,"creation_timestamp":`+
			strconv.FormatInt(at.Add(-30*time.Minute).UnixMilli(), 10)+`,"last_update_timestamp":`+strconv.FormatInt(at.UnixMilli(), 10)+`}`)
	}
	return historyReply(continuation, orders...)
}

// historyReply returns the gateway's answer to an order history request: a page's orders and the continuation of the
// page after it
func historyReply(continuation string, orders ...string) string {
	return `{"jsonrpc":"2.0","result":{"orders":[` + strings.Join(orders, ",") + `],"continuation":"` + continuation + `"}}`
}

// listSubaccounts describes the request for the gateway's subaccounts every order history read begins with
const listSubaccounts = `private/get_subaccounts {"include_isolated":true}`

// newHistoryExchange returns an exchange answering each gateway request pages describes with its page, listSubaccounts
// otherwise with one isolated margin subaccount, 123456, and any other request with an order history of no orders, and a
// function returning the requests sent since it was last called, as describedRequests describes them
func newHistoryExchange(t *testing.T, pages map[string]string) (ex *Exchange, sent func() []string) {
	t.Helper()
	ex, requests := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
		described := req.Method + " " + string(req.Params)
		if page, ok := pages[described]; ok {
			return page
		}
		if described == listSubaccounts {
			return `{"jsonrpc":"2.0","result":[{"id":1000,"type":"main","isolated":null},{"id":123456,"type":"subaccount","isolated":true,"isolated_margin_instrument":"BTC_USDC-PERPETUAL"},{"id":777,"type":"subaccount","isolated":null}]}`
		}
		return historyOf("none", nil)
	})
	return ex, func() []string { return describedRequests(requests()) }
}

func TestDerivativesClosedOrder(t *testing.T) {
	t.Parallel()
	const btc = "BTC_USDC-PERPETUAL"
	for _, tc := range []struct {
		name  string
		p     currency.Pair
		pages map[string]string
		sent  []string
	}{
		{
			"pages a pair's history until it finds the order", testUSDCPerpetual,
			map[string]string{
				historyByInstrument(btc, "", false):       historyOf("page-2", map[string]int{"USDC-1": 3}),
				historyByInstrument(btc, "page-2", false): historyOf("page-3", map[string]int{"USDC-2": 2, "USDC-3": 1, "USDC-4": 0}),
			},
			[]string{listSubaccounts, historyByInstrument(btc, "", false), historyByInstrument(btc, "page-2", false)},
		},
		{
			"looks in the asset's currencies without a pair", currency.EMPTYPAIR,
			map[string]string{historyByCurrency("USDC", "123456", "", false): historyOf("none", map[string]int{"USDC-3": 1})},
			[]string{listSubaccounts, historyByCurrency("USDC", "", "", false), historyByCurrency("USDC", "123456", "", false)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newHistoryExchange(t, tc.pages)
			o, err := ex.derivativesClosedOrder(t.Context(), "USDC-3", tc.p, asset.USDCMarginedFutures)
			require.NoError(t, err, "derivativesClosedOrder must not error")
			assert.Equal(t, "USDC-3", o.OrderID, "derivativesClosedOrder should return the order asked for")
			assert.Equal(t, testWrapperWindowStart.Add(time.Minute), o.LastUpdateTimestamp.Time().UTC(), "derivativesClosedOrder should return the order as the history holds it")
			assert.Equal(t, tc.sent, sent(), "derivativesClosedOrder should ask for nothing more once it finds the order")
		})
	}
	t.Run("reports an order neither store holds", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
		skipPrivateDerivativesWhileRecording(t, ex)
		o, err := ex.derivativesClosedOrder(t.Context(), derivativesTradingUnknownOrderID, testUSDCPerpetual, asset.USDCMarginedFutures)
		assert.ErrorIs(t, err, order.ErrOrderNotFound, "derivativesClosedOrder should report an order the history does not hold")
		assert.ErrorContains(t, err, derivativesTradingUnknownOrderID, "derivativesClosedOrder should name the order the history does not hold")
		assert.Nil(t, o, "derivativesClosedOrder should return no order the history does not hold")
	})
	t.Run("returns a failed request", func(t *testing.T) {
		t.Parallel()
		o, err := newUnavailableServerExchange(t).derivativesClosedOrder(t.Context(), "USDC-3", testUSDCPerpetual, asset.USDCMarginedFutures)
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "derivativesClosedOrder should return the failure of a request")
		assert.Nil(t, o, "derivativesClosedOrder should return no order beside an error")
	})
}

func TestPageDerivativesOrderHistory(t *testing.T) {
	t.Parallel()
	const btc = "BTC_USDC-PERPETUAL"
	req := &order.MultiOrderRequest{AssetType: asset.USDCMarginedFutures, Pairs: currency.Pairs{testUSDCPerpetual}}
	t.Run("reads the account's history", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
		skipPrivateDerivativesWhileRecording(t, ex)
		var visited []DerivativesOrderResponse
		require.NoError(t, ex.pageDerivativesOrderHistory(t.Context(), req, func(orders []DerivativesOrderResponse) bool {
			visited = append(visited, orders...)
			return false
		}), "pageDerivativesOrderHistory must not error")
		if mockTests {
			assert.True(t, slices.ContainsFunc(visited, func(o DerivativesOrderResponse) bool { return o.OrderID == "USDC-1000000002" && o.Isolated }), "pageDerivativesOrderHistory should visit the isolated margin subaccount's order")
		}
	})
	pages := map[string]string{
		historyByInstrument(btc, "", false):       historyOf("page-2", map[string]int{"USDC-4": 4}),
		historyByInstrument(btc, "page-2", false): historyOf("none", map[string]int{"USDC-3": 3}),
		historyByInstrument(btc, "", true):        historyOf("none", map[string]int{"USDC-2": 2}),
	}
	all := []string{
		listSubaccounts,
		historyByInstrument(btc, "", false), historyByInstrument(btc, "page-2", false), historyByCurrency("USDC", "123456", "", false),
		historyByInstrument(btc, "", true), historyByCurrency("USDC", "123456", "", true),
	}
	for _, tc := range []struct {
		name, stopAt string
		start        time.Time
		visited      []string
		sent         []string
	}{
		{"visits every page", "", time.Time{}, []string{"USDC-4", "USDC-3", "", "USDC-2", ""}, all},
		{"leaves out the pages before the request's start", "", testWrapperWindowStart.Add(5 * time.Minute), []string{"USDC-4", "", "USDC-2", ""}, slices.Concat(all[:2], all[3:])},
		{"ends without an error once visit stops it", "USDC-3", time.Time{}, []string{"USDC-4", "USDC-3"}, all[:3]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newHistoryExchange(t, pages)
			req := *req
			req.StartTime = tc.start
			var visited []string
			require.NoError(t, ex.pageDerivativesOrderHistory(t.Context(), &req, func(orders []DerivativesOrderResponse) bool {
				var id string
				if len(orders) != 0 {
					id = orders[0].OrderID
				}
				visited = append(visited, id)
				return id != "" && id == tc.stopAt
			}), "pageDerivativesOrderHistory must not error")
			assert.Equal(t, tc.visited, visited, "pageDerivativesOrderHistory should visit each page it reads, in turn")
			assert.Equal(t, tc.sent, sent(), "pageDerivativesOrderHistory should ask for each page it visits alone")
		})
	}
	t.Run("returns a failed request", func(t *testing.T) {
		t.Parallel()
		err := newUnavailableServerExchange(t).pageDerivativesOrderHistory(t.Context(), req, func([]DerivativesOrderResponse) bool { return false })
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "pageDerivativesOrderHistory should return the failure of a request")
	})
}

func TestWalkDerivativesOrderHistory(t *testing.T) {
	t.Parallel()
	t.Run("reads the account's history", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
		skipPrivateDerivativesWhileRecording(t, ex)
		var pages int
		err := ex.walkDerivativesOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDCMarginedFutures, Pairs: currency.Pairs{testUSDCPerpetual}}, func([]DerivativesOrderResponse) bool {
			pages++
			return false
		})
		require.NoError(t, err, "walkDerivativesOrderHistory must not error")
		assert.GreaterOrEqual(t, pages, 2, "walkDerivativesOrderHistory should visit a page of each store")
	})
	const btc, sol, inverse = "BTC_USDC-PERPETUAL", "SOL_USDC-PERPETUAL", "BTC-PERPETUAL"
	start := testWrapperWindowStart
	twoPages := func(updated int) map[string]string {
		return map[string]string{
			historyByInstrument(btc, "", false):       historyOf("page-2", map[string]int{"USDC-9": 9, "USDC-2": updated}),
			historyByInstrument(btc, "page-2", false): historyOf("none", map[string]int{"USDC-1": -9}),
		}
	}
	for _, tc := range []struct {
		name    string
		a       asset.Item
		pairs   currency.Pairs
		start   time.Time
		pages   map[string]string
		stopAt  string
		visited []string
		sent    []string
		err     error
	}{
		{
			name:  "reads each pair's history, and their currency's isolated margin history once",
			a:     asset.USDCMarginedFutures,
			pairs: currency.Pairs{testUSDCPerpetual, testSOLUSDCPerpetual},
			sent: []string{
				listSubaccounts,
				historyByInstrument(btc, "", false), historyByInstrument(sol, "", false), historyByCurrency("USDC", "123456", "", false),
				historyByInstrument(btc, "", true), historyByInstrument(sol, "", true), historyByCurrency("USDC", "123456", "", true),
			},
		},
		{
			name:  "reads an inverse pair's isolated margin history in the currency it settles in",
			a:     asset.CoinMarginedFutures,
			pairs: currency.Pairs{testCoinPerpetual},
			sent: []string{
				listSubaccounts,
				historyByInstrument(inverse, "", false), historyByCurrency("BTC", "123456", "", false),
				historyByInstrument(inverse, "", true), historyByCurrency("BTC", "123456", "", true),
			},
		},
		{
			name: "reads both accounts' history in each of the asset's currencies without pairs",
			a:    asset.CoinMarginedFutures,
			sent: []string{
				listSubaccounts,
				historyByCurrency("BTC", "", "", false), historyByCurrency("BTC", "123456", "", false), historyByCurrency("ETH", "", "", false), historyByCurrency("ETH", "123456", "", false),
				historyByCurrency("BTC", "", "", true), historyByCurrency("BTC", "123456", "", true), historyByCurrency("ETH", "", "", true), historyByCurrency("ETH", "123456", "", true),
			},
		},
		{
			name:    "pages on while a page's last order was updated at or after the start",
			a:       asset.USDCMarginedFutures,
			pairs:   currency.Pairs{testUSDCPerpetual},
			start:   start,
			pages:   twoPages(0),
			visited: []string{"USDC-9", "USDC-2", "USDC-1"},
			sent: []string{
				listSubaccounts,
				historyByInstrument(btc, "", false), historyByInstrument(btc, "page-2", false), historyByCurrency("USDC", "123456", "", false),
				historyByInstrument(btc, "", true), historyByCurrency("USDC", "123456", "", true),
			},
		},
		{
			// The shared order filter keeps the orders of the start's own second
			name:    "pages on while a page's last order was updated in the start's second",
			a:       asset.USDCMarginedFutures,
			pairs:   currency.Pairs{testUSDCPerpetual},
			start:   start.Add(time.Second - time.Nanosecond),
			pages:   twoPages(0),
			visited: []string{"USDC-9", "USDC-2", "USDC-1"},
			sent: []string{
				listSubaccounts,
				historyByInstrument(btc, "", false), historyByInstrument(btc, "page-2", false), historyByCurrency("USDC", "123456", "", false),
				historyByInstrument(btc, "", true), historyByCurrency("USDC", "123456", "", true),
			},
		},
		{
			name:    "leaves a store once a page's last order was updated before the start's second",
			a:       asset.USDCMarginedFutures,
			pairs:   currency.Pairs{testUSDCPerpetual},
			start:   start.Add(time.Second),
			pages:   twoPages(0),
			visited: []string{"USDC-9", "USDC-2"},
			sent: []string{
				listSubaccounts,
				historyByInstrument(btc, "", false), historyByCurrency("USDC", "123456", "", false),
				historyByInstrument(btc, "", true), historyByCurrency("USDC", "123456", "", true),
			},
		},
		{
			name:    "leaves a store once a page's last order was updated before the start",
			a:       asset.USDCMarginedFutures,
			pairs:   currency.Pairs{testUSDCPerpetual},
			start:   start,
			pages:   twoPages(-1),
			visited: []string{"USDC-9", "USDC-2"},
			sent: []string{
				listSubaccounts,
				historyByInstrument(btc, "", false), historyByCurrency("USDC", "123456", "", false),
				historyByInstrument(btc, "", true), historyByCurrency("USDC", "123456", "", true),
			},
		},
		{
			name:    "reports visit stopping it",
			a:       asset.USDCMarginedFutures,
			pairs:   currency.Pairs{testUSDCPerpetual},
			pages:   twoPages(0),
			stopAt:  "USDC-9",
			visited: []string{"USDC-9", "USDC-2"},
			sent:    []string{listSubaccounts, historyByInstrument(btc, "", false)},
			err:     errDerivativesHistoryPagingStopped,
		},
		{
			name: "pages through an account's history by currency",
			a:    asset.USDCMarginedFutures,
			pages: map[string]string{
				historyByCurrency("USDC", "", "", false):       historyOf("page-2", map[string]int{"USDC-4": 4}),
				historyByCurrency("USDC", "", "page-2", false): historyOf("none", map[string]int{"USDC-3": 3}),
			},
			visited: []string{"USDC-4", "USDC-3"},
			sent: []string{
				listSubaccounts,
				historyByCurrency("USDC", "", "", false), historyByCurrency("USDC", "", "page-2", false), historyByCurrency("USDC", "123456", "", false),
				historyByCurrency("USDC", "", "", true), historyByCurrency("USDC", "123456", "", true),
			},
		},
		{
			name:  "reads the history of each isolated margin subaccount",
			a:     asset.USDCMarginedFutures,
			pages: map[string]string{listSubaccounts: `{"jsonrpc":"2.0","result":[{"id":123456,"type":"subaccount","isolated":true},{"id":1000,"type":"main","isolated":null},{"id":123457,"type":"subaccount","isolated":true}]}`},
			sent: []string{
				listSubaccounts,
				historyByCurrency("USDC", "", "", false), historyByCurrency("USDC", "123456", "", false), historyByCurrency("USDC", "123457", "", false),
				historyByCurrency("USDC", "", "", true), historyByCurrency("USDC", "123456", "", true), historyByCurrency("USDC", "123457", "", true),
			},
		},
		{
			name:    "reports visit stopping it in the main account's history",
			a:       asset.USDCMarginedFutures,
			pages:   map[string]string{historyByCurrency("USDC", "", "", false): historyOf("page-2", map[string]int{"USDC-4": 4})},
			stopAt:  "USDC-4",
			visited: []string{"USDC-4"},
			sent:    []string{listSubaccounts, historyByCurrency("USDC", "", "", false)},
			err:     errDerivativesHistoryPagingStopped,
		},
		{
			name:    "reports visit stopping it in an isolated margin subaccount's history",
			a:       asset.USDCMarginedFutures,
			pages:   map[string]string{historyByCurrency("USDC", "123456", "", false): historyOf("page-2", map[string]int{"USDC-4": 4})},
			stopAt:  "USDC-4",
			visited: []string{"USDC-4"},
			sent:    []string{listSubaccounts, historyByCurrency("USDC", "", "", false), historyByCurrency("USDC", "123456", "", false)},
			err:     errDerivativesHistoryPagingStopped,
		},
		{
			name:  "stops at a continuation it has already asked for, telling them apart by case and spacing",
			a:     asset.USDCMarginedFutures,
			pairs: currency.Pairs{testUSDCPerpetual},
			pages: map[string]string{
				historyByInstrument(btc, "", false):        historyOf("page-2", map[string]int{"USDC-4": 4}),
				historyByInstrument(btc, "page-2", false):  historyOf("PAGE-2", map[string]int{"USDC-3": 3}),
				historyByInstrument(btc, "PAGE-2", false):  historyOf("page-2 ", map[string]int{"USDC-2": 2}),
				historyByInstrument(btc, "page-2 ", false): historyOf("page-2", map[string]int{"USDC-1": 1}),
			},
			visited: []string{"USDC-4", "USDC-3", "USDC-2", "USDC-1"},
			sent: []string{
				listSubaccounts,
				historyByInstrument(btc, "", false), historyByInstrument(btc, "page-2", false), historyByInstrument(btc, "PAGE-2", false), historyByInstrument(btc, "page-2 ", false),
			},
			err: errListPagingStalled,
		},
		{
			name:  "leaves a store at a page without orders, even one that names its own continuation",
			a:     asset.USDCMarginedFutures,
			pairs: currency.Pairs{testUSDCPerpetual},
			pages: map[string]string{
				historyByInstrument(btc, "", false):       historyOf("page-2", map[string]int{"USDC-4": 4}),
				historyByInstrument(btc, "page-2", false): historyOf("page-2", nil),
			},
			visited: []string{"USDC-4"},
			sent: []string{
				listSubaccounts,
				historyByInstrument(btc, "", false), historyByInstrument(btc, "page-2", false), historyByCurrency("USDC", "123456", "", false),
				historyByInstrument(btc, "", true), historyByCurrency("USDC", "123456", "", true),
			},
		},
		{
			name:  "refuses a pair it cannot name before asking for anything",
			a:     asset.USDCMarginedFutures,
			pairs: currency.Pairs{testUSDCPerpetual, currency.EMPTYPAIR},
			err:   currency.ErrCurrencyPairEmpty,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newHistoryExchange(t, tc.pages)
			var visited []string
			err := ex.walkDerivativesOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: tc.a, Pairs: tc.pairs, StartTime: tc.start}, func(orders []DerivativesOrderResponse) bool {
				// A walk paging in a loop is stopped, failing the test rather than hanging it
				stop := len(visited) > 10
				for i := range orders {
					visited = append(visited, orders[i].OrderID)
					stop = stop || orders[i].OrderID == tc.stopAt
				}
				return stop
			})
			if tc.err == nil {
				require.NoError(t, err, "walkDerivativesOrderHistory must not error")
			} else {
				require.ErrorIs(t, err, tc.err, "walkDerivativesOrderHistory must return why it ended")
			}
			assert.Equal(t, tc.visited, visited, "walkDerivativesOrderHistory should visit each page's orders, newest first")
			if tc.sent == nil {
				assert.Empty(t, sent(), "walkDerivativesOrderHistory should send nothing for a request it refuses")
				return
			}
			assert.Equal(t, tc.sent, sent(), "walkDerivativesOrderHistory should send these requests alone, the recent store's first")
		})
	}
	for _, tc := range []struct {
		name  string
		pairs currency.Pairs
		// sent ends with the request the gateway refuses
		sent []string
	}{
		{"the subaccounts", nil, []string{listSubaccounts}},
		{"a pair's history", currency.Pairs{testUSDCPerpetual}, []string{listSubaccounts, historyByInstrument(btc, "", false)}},
		{"the main account's history", nil, []string{listSubaccounts, historyByCurrency("USDC", "", "", false)}},
		{"an isolated margin subaccount's history", nil, []string{listSubaccounts, historyByCurrency("USDC", "", "", false), historyByCurrency("USDC", "123456", "", false)}},
	} {
		t.Run("returns the gateway's refusal of "+tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newHistoryExchange(t, map[string]string{tc.sent[len(tc.sent)-1]: `{"jsonrpc":"2.0","error":{"code":-32603,"message":"Internal error"}}`})
			err := ex.walkDerivativesOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDCMarginedFutures, Pairs: tc.pairs}, func([]DerivativesOrderResponse) bool { return false })
			var refusal *DerivativesError
			require.ErrorAsf(t, err, &refusal, "walkDerivativesOrderHistory must return the gateway's refusal of %s", tc.name)
			assert.Equalf(t, tc.sent, sent(), "walkDerivativesOrderHistory should ask for nothing more once the gateway refuses %s", tc.name)
		})
	}
}

func TestDerivativesOrderTrades(t *testing.T) {
	t.Parallel()
	userTrade := func(id string, at int64) string {
		return `{"trade_id":"` + id + `","trade_seq":` + strconv.FormatInt(at, 10) + `,"timestamp":` + strconv.FormatInt(1792281600000+at, 10) +
			`,"instrument_name":"BTC_USDC-PERPETUAL","order_id":"USDC-1","direction":"buy","order_type":"limit","price":80000,"amount":0.001,"fee":0.01,"fee_currency":"USDC","liquidity":"T"}`
	}
	ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
		// The historical store holds an older trade the recent store no longer does, and one both hold
		if strings.Contains(string(req.Params), `"historical":true`) {
			return `{"jsonrpc":"2.0","result":[` + userTrade("USDC-T0", 1) + `,` + userTrade("USDC-T2", 3) + `]}`
		}
		return `{"jsonrpc":"2.0","result":[` + userTrade("USDC-T1", 2) + `,` + userTrade("USDC-T2", 3) + `]}`
	})
	trades, err := ex.derivativesOrderTrades(t.Context(), false, "USDC-1", true)
	require.NoError(t, err, "derivativesOrderTrades must not error")
	ids := make([]string, len(trades))
	for i := range trades {
		ids[i] = trades[i].TradeID
	}
	assert.Equal(t, []string{"USDC-T0", "USDC-T1", "USDC-T2"}, ids, "derivativesOrderTrades should merge both stores' trades once each, oldest first")
	requests := sent()
	params := make([]string, len(requests))
	for i, req := range requests {
		params[i] = string(req.Params)
	}
	assert.Equal(t, []string{
		`{"order_id":"USDC-1","sorting":"asc","isolated":true}`,
		`{"order_id":"USDC-1","sorting":"asc","historical":true,"isolated":true}`,
	}, params, "derivativesOrderTrades should read the recent and historical stores in the order's scope")
	for _, tc := range []struct {
		store      string
		historical bool
	}{
		{"recent", false},
		{"historical", true},
	} {
		t.Run("returns the "+tc.store+" store's refusal", func(t *testing.T) {
			t.Parallel()
			ex, _ := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
				if strings.Contains(string(req.Params), `"historical":true`) == tc.historical {
					return `{"jsonrpc":"2.0","error":{"code":10028,"message":"too_many_requests"}}`
				}
				return `{"jsonrpc":"2.0","result":[` + userTrade("USDC-T1", 2) + `]}`
			})
			trades, err := ex.derivativesOrderTrades(t.Context(), false, "USDC-1", false)
			var derivativesErr *DerivativesError
			require.ErrorAsf(t, err, &derivativesErr, "derivativesOrderTrades must return the %s store's refusal", tc.store)
			assert.Equalf(t, int64(10028), derivativesErr.Code, "derivativesOrderTrades should return the %s store's refusal", tc.store)
			assert.Nilf(t, trades, "derivativesOrderTrades should return no trades when the %s store refuses", tc.store)
		})
	}
}

func TestCancelAllOrdersDerivativesMarketLimitRemainder(t *testing.T) {
	t.Parallel()
	// A market limit order's unfilled remainder rests as a limit order, which the gateway lists as the market order placed
	const open = `[{"order_id":"USDC-8","order_state":"open","order_type":"limit","original_order_type":"market_limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":90000,"amount":0.002,"filled_amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600001},` +
		`{"order_id":"USDC-9","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000},` +
		`{"order_id":"USDC-10","order_state":"untriggered","order_type":"stop_limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":83900,"trigger":"mark_price","trigger_price":84000,"amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000},` +
		`{"order_id":"USDC-11","order_state":"untriggered","order_type":"stop_market","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":"market_price","trigger":"mark_price","trigger_price":84000,"amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000},` +
		`{"order_id":"USDC-12","order_state":"untriggered","order_type":"take_limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":96100,"trigger":"mark_price","trigger_price":96000,"amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000},` +
		`{"order_id":"USDC-13","order_state":"untriggered","order_type":"take_market","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":"market_price","trigger":"mark_price","trigger_price":96000,"amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000},` +
		`{"order_id":"USDC-14","order_state":"untriggered","order_type":"trailing_stop","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":"market_price","trigger":"mark_price","trigger_price":83000,"trigger_offset":500,"amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000}]`
	ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
		switch req.Method {
		case "private/get_open_orders":
			return `{"jsonrpc":"2.0","result":` + open + `}`
		case "private/cancel":
			return `{"jsonrpc":"2.0","result":{"order_id":"USDC-8","order_state":"cancelled","order_type":"limit","original_order_type":"market_limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":90000,"amount":0.002,"filled_amount":0.001}}`
		}
		assert.Failf(t, "CancelAllOrders should list the open orders and cancel the market order alone", "sent %s", req.Method)
		return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
	})
	orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDCMarginedFutures, Type: order.Market, Side: order.AnySide})
	require.NoError(t, err, "GetActiveOrders must not error")
	require.Len(t, orders, 1, "GetActiveOrders must list the market limit order's resting remainder as a market order")
	sent()
	resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.USDCMarginedFutures, Pair: testUSDCPerpetual, Type: orders[0].Type})
	require.NoError(t, err, "CancelAllOrders must not error for market orders")
	requests := sent()
	methods := make([]string, len(requests))
	for i, req := range requests {
		methods[i] = req.Method + " " + string(req.Params)
	}
	assert.Equal(t, []string{`private/get_open_orders {"kind":"future","include_isolated":true}`, `private/cancel {"order_id":"USDC-8"}`}, methods, "CancelAllOrders should cancel the resting market order alone, leaving the limit order")
	assert.Equal(t, map[string]string{"USDC-8": order.PartiallyFilledCancelled.String()}, resp.Status, "CancelAllOrders should report the market order's remainder cancelled")
}

func TestAdvancedTradeProofTokenRequired(t *testing.T) {
	t.Parallel()
	// The EU's strong customer authentication answers a list with a proof token challenge in place of the orders
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body string
		switch r.URL.Path {
		case "/api/v3/brokerage/orders/historical/batch":
			body = `{"orders":[],"has_next":false,"cursor":"","proof_token_required":true}`
		case "/api/v3/brokerage/orders/historical/fills":
			body = `{"fills":[],"cursor":"","proof_token_required":true}`
		case "/api/v3/brokerage/orders/historical/o":
			body = `{"order":{"order_id":"o","product_id":"BTC-USD","product_type":"SPOT","side":"BUY","status":"FILLED","order_type":"MARKET","time_in_force":"IMMEDIATE_OR_CANCEL","filled_size":"1","order_configuration":{"market_market_ioc":{"base_size":"1"}}}}`
		default:
			assert.Failf(t, "the lists should only list orders and fills", "requested %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_, err := w.Write([]byte(body))
		assert.NoError(t, err, "writing the response should not error")
	}))
	_, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
	assert.ErrorIs(t, err, errProofTokenRequired, "GetActiveOrders should report a proof token challenge rather than no orders")
	_, err = ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
	assert.ErrorIs(t, err, errProofTokenRequired, "GetOrderHistory should report a proof token challenge rather than no orders")
	_, err = ex.GetOrderInfo(t.Context(), "o", currency.NewBTCUSD(), asset.Spot)
	assert.ErrorIs(t, err, errProofTokenRequired, "GetOrderInfo should report a proof token challenge rather than no fills")
}

func TestListOrdersPages(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)
	filtered := func(cursor string) *ListOrdersRequest {
		return &ListOrdersRequest{ProductIDs: []string{"BTC-USD"}, ProductType: ProductTypeSpot, OrderStatuses: []string{OrderStatusOpen}, StartDate: start, EndDate: start.Add(time.Hour), Cursor: cursor}
	}
	for _, tc := range []struct {
		name  string
		pages map[string]string
		// cursors are the ones pages are asked for by, starting with the request's own
		cursors []string
		ids     []string
		err     error
	}{
		{
			name: "lists every page's orders",
			pages: map[string]string{
				"": `{"orders":[{"order_id":"o-1"},{"order_id":"o-2"}],"has_next":true,"cursor":"page-2"}`,
				// The last page can still name a cursor, which has_next false leaves unused
				"page-2": `{"orders":[{"order_id":"o-3"}],"has_next":false,"cursor":"page-3"}`,
			},
			cursors: []string{"", "page-2"},
			ids:     []string{"o-1", "o-2", "o-3"},
		},
		{
			name: "ends at a last page that names its own cursor",
			pages: map[string]string{
				"":       `{"orders":[{"order_id":"o-1"}],"has_next":true,"cursor":"page-2"}`,
				"page-2": `{"orders":[{"order_id":"o-2"}],"has_next":false,"cursor":"page-2"}`,
			},
			cursors: []string{"", "page-2"},
			ids:     []string{"o-1", "o-2"},
		},
		{
			name:    "stops at a page before the last that names its own cursor",
			pages:   map[string]string{"PAGE-2": `{"orders":[{"order_id":"o-3"}],"has_next":true,"cursor":"PAGE-2"}`},
			cursors: []string{"PAGE-2"},
			err:     errListPagingStalled,
		},
		{
			name: "stops at a page that names the cursor the request started at",
			pages: map[string]string{
				"PAGE-2": `{"orders":[{"order_id":"o-3"}],"has_next":true,"cursor":"page-3"}`,
				"page-3": `{"orders":[{"order_id":"o-4"}],"has_next":true,"cursor":"PAGE-2"}`,
			},
			cursors: []string{"PAGE-2", "page-3"},
			err:     errListPagingStalled,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, asked := newPagesServerExchange(t, tc.pages)
			orders, err := ex.listOrders(t.Context(), filtered(tc.cursors[0]))
			require.ErrorIs(t, err, tc.err, "listOrders must error only when a list with more pages repeats a cursor")
			require.Len(t, orders, len(tc.ids), "listOrders must return every page's orders, and none beside an error")
			for i := range orders {
				assert.Equal(t, tc.ids[i], orders[i].OrderID, "listOrders should list the orders in the pages' order")
			}
			exp := make([]url.Values, len(tc.cursors))
			for i, cursor := range tc.cursors {
				req := filtered(cursor)
				req.Limit = ordersPageLimit
				exp[i], err = listOrdersParams(req)
				require.NoError(t, err, "listOrdersParams must not error")
			}
			assert.Equal(t, exp, asked(), "listOrders should ask for each page once, by the cursor before it, with the request's filters")
		})
	}
}

func TestAdvancedTradeOrders(t *testing.T) {
	t.Parallel()
	const listPath = "/api/v3/brokerage/orders/historical/batch"
	t.Run("returns the account's orders in the statuses asked for", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
		orders, err := ex.advancedTradeOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot}, []string{OrderStatusFilled, OrderStatusCancelled, OrderStatusExpired, OrderStatusFailed})
		require.NoError(t, err, "advancedTradeOrders must not error")
		if mockTests && !ex.HTTPRecording {
			assert.NotEmpty(t, orders, "advancedTradeOrders should return the recorded orders")
		}
		for i := range orders {
			assert.Equalf(t, asset.Spot, orders[i].AssetType, "advancedTradeOrders should return order %s as the asset's", orders[i].OrderID)
			assert.Truef(t, isClosedOrderStatus(orders[i].Status), "advancedTradeOrders should return only closed orders, got %s %s", orders[i].OrderID, orders[i].Status)
		}
	})
	start := time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		req      order.MultiOrderRequest
		statuses []string
		query    string
	}{
		{"every spot order", order.MultiOrderRequest{AssetType: asset.Spot}, []string{OrderStatusOpen}, "limit=1000&order_status=OPEN&product_type=SPOT"},
		{"every order of a US derivative", order.MultiOrderRequest{AssetType: asset.Futures, Pairs: currency.Pairs{testFuturesPair}}, []string{OrderStatusFilled, OrderStatusFailed}, "limit=1000&order_status=FILLED&order_status=FAILED&product_ids=BIP-20DEC30-CDE&product_type=FUTURE"},
		{"the orders of two pairs", order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSD(), testETHUSD}}, []string{OrderStatusOpen}, "limit=1000&order_status=OPEN&product_ids=BTC-USD&product_ids=ETH-USD&product_type=SPOT"},
		{"the orders since a start", order.MultiOrderRequest{AssetType: asset.Spot, StartTime: start}, []string{OrderStatusOpen}, "limit=1000&order_status=OPEN&product_type=SPOT&start_date=2026-10-18T00%3A00%3A00Z"},
		// Coinbase returns the orders created before a list's end date, and GCT keeps those of its last second
		{"the last second of a window", order.MultiOrderRequest{AssetType: asset.Spot, StartTime: start, EndTime: start.Add(time.Hour)}, []string{OrderStatusOpen}, "end_date=2026-10-18T01%3A00%3A01Z&limit=1000&order_status=OPEN&product_type=SPOT&start_date=2026-10-18T00%3A00%3A00Z"},
		{"the second a window ends within", order.MultiOrderRequest{AssetType: asset.Spot, EndTime: start.Add(time.Hour + 500*time.Millisecond)}, []string{OrderStatusOpen}, "end_date=2026-10-18T01%3A00%3A01Z&limit=1000&order_status=OPEN&product_type=SPOT"},
		{"the second a window is within", order.MultiOrderRequest{AssetType: asset.Spot, StartTime: start.Add(600 * time.Millisecond), EndTime: start.Add(700 * time.Millisecond)}, []string{OrderStatusOpen}, "end_date=2026-10-18T00%3A00%3A01Z&limit=1000&order_status=OPEN&product_type=SPOT&start_date=2026-10-18T00%3A00%3A00Z"},
	} {
		t.Run("asks for "+tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var asked []string
			ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				asked = append(asked, r.URL.RequestURI())
				mu.Unlock()
				page := `{"orders":[],"has_next":true,"cursor":"page-2"}`
				if r.URL.Query().Has("cursor") {
					page = `{"orders":[],"has_next":false,"cursor":""}`
				}
				_, err := w.Write([]byte(page))
				assert.NoError(t, err, "writing the response should not error")
			}))
			orders, err := ex.advancedTradeOrders(t.Context(), &tc.req, tc.statuses)
			require.NoError(t, err, "advancedTradeOrders must not error")
			assert.Empty(t, orders, "advancedTradeOrders should return no orders when Coinbase lists none")
			mu.Lock()
			defer mu.Unlock()
			assert.Equalf(t, []string{listPath + "?" + tc.query, listPath + "?cursor=page-2&" + tc.query}, asked, "advancedTradeOrders should ask for each page of %s", tc.name)
		})
	}
	for _, tc := range []struct {
		name string
		req  order.MultiOrderRequest
		err  error
	}{
		{"an empty pair", order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSD(), currency.EMPTYPAIR}}, currency.ErrCurrencyPairEmpty},
		{"a window ending as it starts", order.MultiOrderRequest{AssetType: asset.Spot, StartTime: start, EndTime: start}, common.ErrStartEqualsEnd},
		{"a window ending before it starts", order.MultiOrderRequest{AssetType: asset.Spot, StartTime: start.Add(700 * time.Millisecond), EndTime: start.Add(200 * time.Millisecond)}, common.ErrStartAfterEnd},
	} {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			t.Parallel()
			ex, requested := newNoOrdersServerExchange(t)
			orders, err := ex.advancedTradeOrders(t.Context(), &tc.req, []string{OrderStatusOpen})
			assert.ErrorIsf(t, err, tc.err, "advancedTradeOrders should refuse %s", tc.name)
			assert.Nilf(t, orders, "advancedTradeOrders should return no orders for %s", tc.name)
			assert.Emptyf(t, requested(), "advancedTradeOrders should send nothing for %s", tc.name)
		})
	}
	listedOrder := func(id string) string {
		return `{"order_id":"` + id + `","product_id":"BTC-USD","product_type":"SPOT","side":"BUY","status":"OPEN","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"80000"}}}`
	}
	listed := `{"orders":[` + listedOrder("order-1") + `,` + listedOrder("order-2") + `],"has_next":false,"cursor":""}`
	for _, tc := range []struct {
		name string
		ex   func(*testing.T) *Exchange
		err  error
	}{
		{"a failed list", newUnavailableServerExchange, request.ErrAuthRequestFailed},
		{"an order it cannot read", func(t *testing.T) *Exchange {
			t.Helper()
			return newResponseServerExchange(t, strings.Replace(listed, `"LIMIT"`, `"ICEBERG"`, 1))
		}, order.ErrUnrecognisedOrderType},
	} {
		t.Run("returns "+tc.name, func(t *testing.T) {
			t.Parallel()
			orders, err := tc.ex(t).advancedTradeOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot}, []string{OrderStatusOpen})
			assert.ErrorIsf(t, err, tc.err, "advancedTradeOrders should return the error of %s", tc.name)
			assert.Nilf(t, orders, "advancedTradeOrders should return no orders beside the error of %s", tc.name)
		})
	}
	t.Run("keeps a size recorded while it lists the orders", func(t *testing.T) {
		t.Parallel()
		var ex *Exchange
		ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			// An edit made since the list was asked for is newer than the list
			ex.orderSizes.set("order-1", 3, 0)
			_, err := w.Write([]byte(listed))
			assert.NoError(t, err, "writing the response should not error")
		}))
		orders, err := ex.advancedTradeOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot}, []string{OrderStatusOpen})
		require.NoError(t, err, "advancedTradeOrders must not error")
		assert.Equal(t, []string{"order-1", "order-2"}, orderIDs(orders), "advancedTradeOrders should return the orders listed")
		size, _ := ex.orderSizes.get("order-1")
		assert.Equal(t, 3.0, size.base, "advancedTradeOrders should keep a size recorded since it asked for the list")
	})
}

func TestDerivativesOrderDetails(t *testing.T) {
	t.Parallel()
	gatewayOrder := func(id, instrument, orderType string) DerivativesOrderResponse {
		return DerivativesOrderResponse{OrderID: id, InstrumentName: instrument, OrderState: DerivativesOrderStateOpen, OrderType: orderType, Direction: DerivativesDirectionBuy, TimeInForce: DerivativesTimeInForceGoodTilCancelled, Amount: 1}
	}
	orders := []DerivativesOrderResponse{
		gatewayOrder("USDC-1", "BTC_USDC-PERPETUAL", DerivativesOrderTypeLimit),
		gatewayOrder("2", "BTC-PERPETUAL", DerivativesOrderTypeLimit),
		// The gateway trades options and dated futures too, which GCT does not
		gatewayOrder("3", "BTC-30OCT26", DerivativesOrderTypeLimit),
		gatewayOrder("USDC-4", "SOL_USDC-PERPETUAL", DerivativesOrderTypeMarket),
	}
	for a, exp := range map[asset.Item][]string{asset.USDCMarginedFutures: {"USDC-1", "USDC-4"}, asset.CoinMarginedFutures: {"2"}, asset.Futures: {}} {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			details, err := new(Exchange).derivativesOrderDetails(orders, a)
			require.NoErrorf(t, err, "derivativesOrderDetails must not error for %s", a)
			assert.Equalf(t, exp, orderIDs(details), "derivativesOrderDetails should return the %s orders alone, in order", a)
			for i := range details {
				assert.Equalf(t, a, details[i].AssetType, "derivativesOrderDetails should return order %s as the asset's", details[i].OrderID)
			}
		})
	}
	unreadable := append(slices.Clone(orders), gatewayOrder("USDC-5", "BTC_USDC-PERPETUAL", "iceberg"))
	t.Run("returns the error of an order it cannot read", func(t *testing.T) {
		t.Parallel()
		details, err := new(Exchange).derivativesOrderDetails(unreadable, asset.USDCMarginedFutures)
		assert.ErrorIs(t, err, order.ErrUnrecognisedOrderType, "derivativesOrderDetails should return the error of an order it cannot read")
		assert.Nil(t, details, "derivativesOrderDetails should return no orders beside the error")
	})
	t.Run("leaves out an unreadable order of another asset", func(t *testing.T) {
		t.Parallel()
		details, err := new(Exchange).derivativesOrderDetails(unreadable, asset.CoinMarginedFutures)
		require.NoError(t, err, "derivativesOrderDetails must not error for an unreadable order of another asset")
		assert.Equal(t, []string{"2"}, orderIDs(details), "derivativesOrderDetails should leave out an unreadable order of another asset")
	})
}

func TestAdvancedTradeLiveOrders(t *testing.T) {
	t.Parallel()
	live := []string{OrderStatusOpen, OrderStatusPending, OrderStatusQueued, OrderStatusEditQueued, OrderStatusCancelQueued}
	req := &order.MultiOrderRequest{AssetType: asset.Spot}
	t.Run("returns the account's live orders", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
		orders, err := ex.advancedTradeLiveOrders(t.Context(), req)
		require.NoError(t, err, "advancedTradeLiveOrders must not error")
		if mockTests && !ex.HTTPRecording {
			assert.NotEmpty(t, orders, "advancedTradeLiveOrders should return the recorded orders")
		}
		for i := range orders {
			assert.Truef(t, isLiveOrderStatus(orders[i].Status), "advancedTradeLiveOrders should return only live orders, got %s %s", orders[i].OrderID, orders[i].Status)
		}
	})
	advancedTradeOrder := func(id, status, filled string) string {
		return `{"order_id":"` + id + `","product_id":"BTC-USD","product_type":"SPOT","side":"BUY","status":"` + status + `","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"` + filled + `","order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"80000"}}}`
	}
	combined, others := strings.Join(live, ","), strings.Join(live[1:], ",")
	// The first order opens and fills in part between the separate lists, so it is in both
	lists := map[string][]string{
		combined:        {advancedTradeOrder("opened", OrderStatusPending, "0"), advancedTradeOrder("open", OrderStatusOpen, "0")},
		others:          {advancedTradeOrder("opened", OrderStatusPending, "0"), advancedTradeOrder("queued", OrderStatusCancelQueued, "0")},
		OrderStatusOpen: {advancedTradeOrder("open", OrderStatusOpen, "0"), advancedTradeOrder("opened", OrderStatusOpen, "0.25")},
	}
	for _, tc := range []struct {
		name    string
		refused map[string]string
		listed  []string
		exp     []string
		errType string
	}{
		{"lists every live status at once", nil, []string{combined}, []string{"opened PENDING 0", "open OPEN 0"}, ""},
		{"lists the open orders last once the combined list is refused as an invalid argument", map[string]string{combined: "INVALID_ARGUMENT"}, []string{combined, others, OrderStatusOpen}, []string{"opened PARTIALLY_FILLED 0.25", "queued PENDING_CANCEL 0", "open OPEN 0"}, ""},
		{"returns any other failure of the combined list", map[string]string{combined: "PERMISSION_DENIED"}, []string{combined}, []string{}, "PERMISSION_DENIED"},
		{"returns the failure of the pending and queued orders' list", map[string]string{combined: "INVALID_ARGUMENT", others: "INVALID_ARGUMENT"}, []string{combined, others}, []string{}, "INVALID_ARGUMENT"},
		{"returns the failure of the open orders' list", map[string]string{combined: "INVALID_ARGUMENT", OrderStatusOpen: "PERMISSION_DENIED"}, []string{combined, others, OrderStatusOpen}, []string{}, "PERMISSION_DENIED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var listed []string
			ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				statuses := strings.Join(r.URL.Query()["order_status"], ",")
				mu.Lock()
				listed = append(listed, statuses)
				mu.Unlock()
				if refusal, ok := tc.refused[statuses]; ok {
					http.Error(w, `{"error":"`+refusal+`","message":"refused"}`, http.StatusBadRequest)
					return
				}
				_, err := w.Write([]byte(`{"orders":[` + strings.Join(lists[statuses], ",") + `],"has_next":false,"cursor":""}`))
				assert.NoError(t, err, "writing the response should not error")
			}))
			orders, err := ex.advancedTradeLiveOrders(t.Context(), req)
			if tc.errType == "" {
				require.NoError(t, err, "advancedTradeLiveOrders must not error")
			} else {
				var apiErr *APIError
				require.ErrorAs(t, err, &apiErr, "advancedTradeLiveOrders must return Coinbase's refusal")
				assert.Equal(t, tc.errType, apiErr.ErrorType, "advancedTradeLiveOrders should return the refusal of the list that failed")
			}
			got := make([]string, len(orders))
			for i := range orders {
				got[i] = orders[i].OrderID + " " + orders[i].Status.String() + " " + strconv.FormatFloat(orders[i].ExecutedAmount, 'f', -1, 64)
			}
			assert.Equal(t, tc.exp, got, "advancedTradeLiveOrders should return each live order once, in its latest state, and none beside an error")
			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, tc.listed, listed, "advancedTradeLiveOrders should list the orders by these statuses")
		})
	}
}

func TestAdvancedTradeCursorCycles(t *testing.T) {
	t.Parallel()
	const spacedCursor = "a "
	for _, list := range []struct {
		name string
		path string
		// page holds what each page of the list sends beside its cursor
		page string
		walk func(ctx context.Context, ex *Exchange) error
	}{
		{
			"UpdateAccountBalances", "/api/v3/brokerage/accounts", `"accounts":[],"has_next":true`,
			func(ctx context.Context, ex *Exchange) error {
				_, err := ex.UpdateAccountBalances(ctx, asset.Spot)
				return err
			},
		},
		{
			"GetActiveOrders", "/api/v3/brokerage/orders/historical/batch", `"orders":[],"has_next":true`,
			func(ctx context.Context, ex *Exchange) error {
				_, err := ex.GetActiveOrders(ctx, &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
				return err
			},
		},
		{
			"GetOrderInfo", "/api/v3/brokerage/orders/historical/fills",
			`"fills":[{"entry_id":"e","trade_id":"t","order_id":"o","trade_time":"2026-10-18T00:00:00Z","trade_type":"FILL","price":"1","size":"1","commission":"0","product_id":"BTC-USD","liquidity_indicator":"TAKER","side":"BUY"}]`,
			func(ctx context.Context, ex *Exchange) error {
				_, err := ex.GetOrderInfo(ctx, "o", currency.NewBTCUSD(), asset.Spot)
				return err
			},
		},
	} {
		for _, tc := range []struct {
			name string
			// next is the cursor each page sends, by the cursor that asks for the page
			next    map[string]string
			cursors []string
		}{
			{"a page that names its own cursor", map[string]string{"": "a", "a": "a"}, []string{"", "a"}},
			{"a cycle of cursors that differ by case and spacing alone", map[string]string{"": "a", "a": "A", "A": spacedCursor, spacedCursor: "a"}, []string{"", "a", "A", spacedCursor}},
		} {
			t.Run(list.name+" stops at "+tc.name, func(t *testing.T) {
				t.Parallel()
				var cursors []string
				var mu sync.Mutex
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body string
					switch r.URL.Path {
					case list.path:
						cursor := r.URL.Query().Get("cursor")
						mu.Lock()
						cursors = append(cursors, cursor)
						requests := len(cursors)
						mu.Unlock()
						// A list paging its cycle forever is stopped, failing the test
						if requests > 10 {
							assert.Fail(t, "the list should stop paging once a cursor repeats")
							http.Error(w, `{"error":"INTERNAL","message":"paged in a loop"}`, http.StatusInternalServerError)
							return
						}
						body = `{` + list.page + `,"cursor":"` + tc.next[cursor] + `"}`
					case "/api/v3/brokerage/orders/historical/o":
						body = `{"order":{"order_id":"o","product_id":"BTC-USD","product_type":"SPOT","side":"BUY","status":"FILLED","order_type":"MARKET","time_in_force":"IMMEDIATE_OR_CANCEL","filled_size":"1","order_configuration":{"market_market_ioc":{"base_size":"1"}}}}`
					default:
						assert.Failf(t, "the list should only page its own endpoint", "requested %s", r.URL.Path)
						http.NotFound(w, r)
						return
					}
					_, err := w.Write([]byte(body))
					assert.NoError(t, err, "writing the response should not error")
				}))
				assert.ErrorIsf(t, list.walk(t.Context(), ex), errListPagingStalled, "%s should refuse a list whose cursors repeat", list.name)
				assert.Equalf(t, tc.cursors, cursors, "%s should ask for each page until a cursor repeats", list.name)
			})
		}
	}
}

func TestDerivativesOrderLookup(t *testing.T) {
	t.Parallel()
	notFound := &DerivativesError{Code: 10004, Message: derivativesOrderNotFound}
	notOwner := &DerivativesError{Code: 10029, Message: derivativesNotOwnerOfOrder}
	var scopes []bool
	got, err := derivativesOrderLookup(false, func(isolated bool) (string, error) {
		scopes = append(scopes, isolated)
		if !isolated {
			return "", notFound
		}
		return "isolated", nil
	})
	require.NoError(t, err, "derivativesOrderLookup must not error when the other scope holds the order")
	assert.Equal(t, "isolated", got, "derivativesOrderLookup should return the isolated scope's result")
	assert.Equal(t, []bool{false, true}, scopes, "derivativesOrderLookup should look in the main account, then the isolated subaccounts")

	scopes = nil
	_, err = derivativesOrderLookup(true, func(isolated bool) (string, error) {
		scopes = append(scopes, isolated)
		if isolated {
			return "", fmt.Errorf("%w: %w", errTestJWT, notOwner)
		}
		return "", notFound
	})
	require.ErrorIs(t, err, order.ErrOrderNotFound, "derivativesOrderLookup must report an order neither scope holds")
	assert.Equal(t, []bool{true, false}, scopes, "derivativesOrderLookup should look in the scope asked for first")

	scopes = nil
	_, err = derivativesOrderLookup(false, func(isolated bool) (string, error) {
		scopes = append(scopes, isolated)
		return "", errTestJWT
	})
	assert.ErrorIs(t, err, errTestJWT, "derivativesOrderLookup should return any other error")
	assert.Equal(t, []bool{false}, scopes, "derivativesOrderLookup should not look elsewhere after any other error")

	for _, tc := range []struct {
		name          string
		isolatedFirst bool
		exp           []*DerivativesError
	}{
		{"main account first", false, []*DerivativesError{notFound, notOwner}},
		{"isolated margin subaccounts first", true, []*DerivativesError{notOwner, notFound}},
	} {
		t.Run("reports both scopes' refusals, "+tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := derivativesOrderLookup(tc.isolatedFirst, func(isolated bool) (string, error) {
				if isolated {
					return "", fmt.Errorf("%w: %w", errTestJWT, notOwner)
				}
				return "", notFound
			})
			require.ErrorIs(t, err, order.ErrOrderNotFound, "derivativesOrderLookup must report an order neither scope holds")
			assert.Equal(t, tc.exp, derivativesRefusals(err), "derivativesOrderLookup should report each scope's refusal in the order it asked")
		})
	}
}

func TestIsDerivativesOrderNotFound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		exp  bool
	}{
		{"an order the scope does not hold", &DerivativesError{Message: derivativesOrderNotFound}, true},
		{"an order of another account", &DerivativesError{Message: derivativesNotOwnerOfOrder}, true},
		{"a wrapped refusal", fmt.Errorf("%w: %w", request.ErrAuthRequestFailed, &DerivativesError{Message: derivativesOrderNotFound}), true},
		{"another refusal", &DerivativesError{Message: "other"}, false},
		{"another error", errTestJWT, false},
		{"no error", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, isDerivativesOrderNotFound(tc.err), "isDerivativesOrderNotFound should report whether %s is the gateway not finding an order", tc.name)
		})
	}
}

func TestCancelOrder(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	require.ErrorIs(t, ex.CancelOrder(t.Context(), &order.Cancel{}), order.ErrOrderIDNotSet, "CancelOrder must refuse an order without an ID")
	require.ErrorIs(t, ex.CancelOrder(t.Context(), &order.Cancel{OrderID: "1", AssetType: asset.Options}), asset.ErrNotSupported, "CancelOrder must refuse an asset Coinbase does not trade")
	t.Run("reports an Advanced Trade order by its own result in Coinbase's answer", func(t *testing.T) {
		t.Parallel()
		const (
			submitted     = `{"success":true,"failure_reason":"UNKNOWN_CANCEL_FAILURE_REASON","order_id":"order-0"}`
			refused       = `{"success":false,"failure_reason":"ORDER_IS_FULLY_FILLED","order_id":"order-0"}`
			otherRefused  = `{"success":false,"failure_reason":"UNKNOWN_CANCEL_ORDER","order_id":"order-1"}`
			otherAnswered = `{"success":true,"failure_reason":"UNKNOWN_CANCEL_FAILURE_REASON","order_id":"order-1"}`
		)
		answer := func(results ...string) string { return `{"results":[` + strings.Join(results, ",") + `]}` }
		// Each row's error wraps exactly the sentinels it lists of these, so an error wrapping another fails its row
		sentinels := []error{common.ErrNoResponse, errCancelOrderNotAnswered, errCancelOrderFailed, order.ErrOrderNotFound, request.ErrAuthRequestFailed}
		for _, a := range []asset.Item{asset.Spot, asset.Futures} {
			for _, clientOrderID := range []string{"", "client-0", "order-0"} {
				name := a.String() + " without a client order ID"
				switch clientOrderID {
				case "client-0":
					name = a.String() + " with a client order ID"
				case "order-0":
					name = a.String() + " with the order ID as its client order ID"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					for _, tc := range []struct {
						name     string
						status   int
						answer   string
						errs     []error
						apiError *APIError
					}{
						{"a request refused as unknown", http.StatusNotFound, testOrderNotFoundBody, []error{order.ErrOrderNotFound, request.ErrAuthRequestFailed}, &APIError{ErrorType: "NOT_FOUND", Message: "order with this orderID was not found", ErrorDetails: "order with this orderID was not found"}},
						{"a request refused as invalid", http.StatusBadRequest, `{"error":"INVALID_ARGUMENT","code":3,"message":"invalid order ID","error_details":"order IDs are UUIDs"}`, []error{request.ErrAuthRequestFailed}, &APIError{ErrorType: "INVALID_ARGUMENT", Code: 3, Message: "invalid order ID", ErrorDetails: "order IDs are UUIDs"}},
						{"a request refused without Coinbase's error", http.StatusForbidden, `forbidden`, []error{request.ErrAuthRequestFailed}, nil},
						{"a null answer", http.StatusOK, `null`, []error{common.ErrNoResponse}, nil},
						{"no order answered", http.StatusOK, answer(), []error{errCancelOrderNotAnswered}, nil},
						{"another order answered", http.StatusOK, answer(otherAnswered), []error{errCancelOrderNotAnswered}, nil},
						{"another order refused", http.StatusOK, answer(otherRefused), []error{errCancelOrderNotAnswered}, nil},
						{"the client order ID answered", http.StatusOK, answer(`{"success":true,"failure_reason":"UNKNOWN_CANCEL_FAILURE_REASON","order_id":"client-0"}`), []error{errCancelOrderNotAnswered}, nil},
						{"the order refused", http.StatusOK, answer(refused), []error{errCancelOrderFailed}, nil},
						{"the order refused for its product", http.StatusOK, answer(`{"success":false,"failure_reason":"INVALID_CANCEL_PRODUCT_ID","order_id":"order-0"}`), []error{errCancelOrderFailed}, nil},
						{"the order refused beside another order answered", http.StatusOK, answer(otherAnswered, refused), []error{errCancelOrderFailed}, nil},
						{"the order refused beside another order refused", http.StatusOK, answer(refused, otherRefused), []error{errCancelOrderFailed}, nil},
						{"the order unknown", http.StatusOK, answer(`{"success":false,"failure_reason":"UNKNOWN_CANCEL_ORDER","order_id":"order-0"}`), []error{order.ErrOrderNotFound}, nil},
						{"the order answered", http.StatusOK, answer(submitted), nil, nil},
						{"the order answered after another", http.StatusOK, answer(otherAnswered, submitted), nil, nil},
						{"the order answered beside a refusal of another", http.StatusOK, answer(otherRefused, submitted), nil, nil},
						{"the order answered before a refusal of another", http.StatusOK, answer(submitted, otherRefused), nil, nil},
					} {
						t.Run(tc.name, func(t *testing.T) {
							t.Parallel()
							var requests atomic.Int32
							serverExchange := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
								requests.Add(1)
								var sent CancelOrdersWireRequest
								assert.NoError(t, json.NewDecoder(r.Body).Decode(&sent), "decoding the cancel request should not error")
								assert.Equal(t, []string{"order-0"}, sent.OrderIDs, "CancelOrder should send the order's ID alone")
								w.WriteHeader(tc.status)
								_, err := w.Write([]byte(tc.answer))
								assert.NoError(t, err, "writing the response should not error")
							}))
							err := serverExchange.CancelOrder(t.Context(), &order.Cancel{OrderID: "order-0", ClientOrderID: clientOrderID, AssetType: a})
							if len(tc.errs) == 0 {
								assert.NoErrorf(t, err, "CancelOrder should not error with %s", tc.name)
							}
							for _, sentinel := range sentinels {
								if slices.Contains(tc.errs, sentinel) {
									assert.ErrorIsf(t, err, sentinel, "CancelOrder should return %q with %s", sentinel, tc.name)
								} else {
									assert.NotErrorIsf(t, err, sentinel, "CancelOrder should not return %q with %s", sentinel, tc.name)
								}
							}
							if tc.apiError != nil {
								var apiErr *APIError
								if assert.ErrorAsf(t, err, &apiErr, "CancelOrder should return Coinbase's error with %s", tc.name) {
									assert.Equalf(t, tc.apiError, apiErr, "CancelOrder should return Coinbase's error as sent with %s", tc.name)
								}
							}
							assert.Equalf(t, int32(1), requests.Load(), "CancelOrder should send one cancel request with %s", tc.name)
						})
					}
				})
			}
		}
	})
	t.Run("cancels a spot and a gateway order", func(t *testing.T) {
		t.Parallel()
		if !mockTests || ex.HTTPRecording {
			t.Skip("the mock's orders are not the account's, so Coinbase would refuse to cancel them")
		}
		require.NoError(t, ex.CancelOrder(t.Context(), &order.Cancel{OrderID: testSandboxOrderID, AssetType: asset.Spot}), "CancelOrder must not error for a spot order")
		assert.ErrorIs(t, ex.CancelOrder(t.Context(), &order.Cancel{OrderID: testUnknownOrderID, AssetType: asset.Spot}), order.ErrOrderNotFound, "CancelOrder should report an order Coinbase does not know")
		assert.NoError(t, ex.CancelOrder(t.Context(), &order.Cancel{OrderID: testWrapperDerivativesOrderID, AssetType: asset.USDCMarginedFutures}), "CancelOrder should not error for a gateway order")
	})
	t.Run("refuses orders Coinbase does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests, canManipulateRealOrders)
		spotEx, gatewayEx := ex, ex
		var spotSent func() []string
		var gatewaySent func() []receivedJSONRPC
		if mockTests {
			spotEx, spotSent = newUnknownOrderServerExchange(t)
			gatewayEx, gatewaySent = newDerivativesMethodServer(t, derivativesTradingRefusalByScope)
		}
		err := spotEx.CancelOrder(t.Context(), &order.Cancel{OrderID: testUnknownOrderID, AssetType: asset.Spot})
		assert.ErrorIs(t, err, order.ErrOrderNotFound, "CancelOrder should report a spot order Coinbase does not know")
		assert.EqualError(t, err, `order not found: order "`+testUnknownOrderID+`": UNKNOWN_CANCEL_ORDER`, "CancelOrder should report Coinbase's refusal of the spot order")
		err = gatewayEx.CancelOrder(t.Context(), &order.Cancel{OrderID: derivativesTradingUnknownOrderID, AssetType: asset.USDCMarginedFutures})
		assert.ErrorIs(t, err, order.ErrOrderNotFound, "CancelOrder should report a gateway order the gateway does not know")
		assertDerivativesScopesRefused(t, err, "CancelOrder")
		if mockTests {
			assert.Equal(t, []string{`POST /api/v3/brokerage/orders/batch_cancel {"order_ids":["` + testUnknownOrderID + `"]}`}, spotSent(), "CancelOrder should send one cancel of the spot order")
			exp := []string{`private/cancel {"order_id":"1"}`, `private/cancel {"order_id":"1","isolated":true}`}
			assert.Equal(t, exp, describedRequests(gatewaySent()), "CancelOrder should cancel the gateway order in the main account, then the isolated margin subaccounts")
		}
	})
	t.Run("reports an Advanced Trade answer that does not decode", func(t *testing.T) {
		t.Parallel()
		err := newResponseServerExchange(t, `{"results":[{"order_id":"order-0","success":"yes"}]}`).CancelOrder(t.Context(), &order.Cancel{OrderID: "order-0", AssetType: asset.Spot})
		require.Error(t, err, "CancelOrder must error for an answer that does not decode")
		assert.NotErrorIs(t, err, errCancelOrderFailed, "CancelOrder should not read an answer that does not decode as the order's refusal")
		assert.NotErrorIs(t, err, errCancelOrderNotAnswered, "CancelOrder should not read an answer that does not decode as one leaving the order out")
	})
}

func TestCancelDerivativesOrder(t *testing.T) {
	t.Parallel()
	const mainAccount, isolatedSubaccounts = `private/cancel {"order_id":"USDC-1"}`, `private/cancel {"order_id":"USDC-1","isolated":true}`
	for _, tc := range []struct {
		name          string
		isolatedFirst bool
		sent          []string
	}{
		{"looks for an isolated margin order after the main account", false, []string{mainAccount, isolatedSubaccounts}},
		{"looks for an isolated margin order first when asked", true, []string{isolatedSubaccounts}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
				if !strings.Contains(string(req.Params), `"isolated":true`) {
					return derivativesTradingOrderNotFound
				}
				return `{"jsonrpc":"2.0","result":{"order_id":"USDC-1","order_state":"cancelled"}}`
			})
			cancelled, err := ex.cancelDerivativesOrder(t.Context(), "USDC-1", tc.isolatedFirst, false)
			require.NoError(t, err, "cancelDerivativesOrder must not error")
			assert.Equal(t, &DerivativesOrderResponse{OrderID: "USDC-1", OrderState: DerivativesOrderStateCancelled}, cancelled, "cancelDerivativesOrder should return the order the gateway cancelled")
			assert.Equal(t, tc.sent, describedRequests(sent()), "cancelDerivativesOrder should cancel the order in one scope at a time")
		})
	}
	t.Run("refuses an order the gateway does not know", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests, canManipulateRealOrders)
		if mockTests {
			ex, _ = newDerivativesMethodServer(t, derivativesTradingRefusalByScope)
		}
		_, err := ex.cancelDerivativesOrder(t.Context(), derivativesTradingUnknownOrderID, false, false)
		assert.ErrorIs(t, err, order.ErrOrderNotFound, "cancelDerivativesOrder should report an order the gateway does not know")
		assertDerivativesScopesRefused(t, err, "cancelDerivativesOrder")
	})
	t.Run("sends nothing over HTTP when asked to use the websocket", func(t *testing.T) {
		t.Parallel()
		ex, sent := newDerivativesMethodServer(t, func(receivedJSONRPC) string { return derivativesTradingOrderNotFound })
		_, err := ex.cancelDerivativesOrder(t.Context(), "USDC-1", false, true)
		assert.Error(t, err, "cancelDerivativesOrder should error without the gateway's websocket")
		assert.Empty(t, sent(), "cancelDerivativesOrder should not send over HTTP what it was asked to send over the websocket")
	})
}

func TestCancelBatchOrders(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	for name, cancels := range map[string][]order.Cancel{"nil": nil, "empty": {}} {
		t.Run("refuses "+name+" orders", func(t *testing.T) {
			t.Parallel()
			resp, err := ex.CancelBatchOrders(t.Context(), cancels)
			assert.ErrorIs(t, err, order.ErrCancelOrderIsNil, "CancelBatchOrders should refuse no orders")
			assert.Nil(t, resp, "CancelBatchOrders should return no response for no orders")
		})
	}
	_, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "1", AssetType: asset.Options}})
	assert.ErrorIs(t, err, asset.ErrNotSupported, "CancelBatchOrders should refuse an asset Coinbase does not trade")
	_, err = ex.CancelBatchOrders(t.Context(), []order.Cancel{{AssetType: asset.Spot}})
	assert.ErrorIs(t, err, order.ErrOrderIDNotSet, "CancelBatchOrders should refuse an order without an ID")
	t.Run("reports an Advanced Trade answer that does not decode", func(t *testing.T) {
		t.Parallel()
		resp, err := newResponseServerExchange(t, `{"results":[{"order_id":"order-0","success":"yes"}]}`).CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "order-0", AssetType: asset.Spot}})
		require.Error(t, err, "CancelBatchOrders must error for an answer that does not decode")
		require.NotNil(t, resp, "CancelBatchOrders must return its response")
		assert.Empty(t, resp.Status, "CancelBatchOrders should record no status from an answer that does not decode")
	})
	t.Run("cancels an Advanced Trade order", func(t *testing.T) {
		t.Parallel()
		if !mockTests || ex.HTTPRecording {
			t.Skip("the mock's order is not the account's, so Coinbase would refuse to cancel it")
		}
		resp, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: testSandboxOrderID, AssetType: asset.Spot}})
		require.NoError(t, err, "CancelBatchOrders must not error")
		assert.Equal(t, map[string]string{testSandboxOrderID: order.PendingCancel.String()}, resp.Status, "CancelBatchOrders should report the Advanced Trade order pending cancellation")
		resp, err = ex.CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: testUnknownOrderID, AssetType: asset.Spot}})
		require.NoError(t, err, "CancelBatchOrders must not error for an order Coinbase does not know")
		exp := map[string]string{testUnknownOrderID: `order not found: order "` + testUnknownOrderID + `": UNKNOWN_CANCEL_ORDER`}
		assert.Equal(t, exp, resp.Status, "CancelBatchOrders should report an order Coinbase does not know with its refusal")
	})
	t.Run("refuses orders Coinbase does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests, canManipulateRealOrders)
		batchEx := ex
		var sent func() []string
		if mockTests {
			batchEx, sent = newUnknownOrderServerExchange(t)
		}
		resp, err := batchEx.CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: testUnknownOrderID, AssetType: asset.Spot}, {OrderID: testSecondUnknownOrderID, AssetType: asset.Spot}})
		require.NoError(t, err, "CancelBatchOrders must not error, reporting each order's refusal in its status")
		exp := map[string]string{
			testUnknownOrderID:       `order not found: order "` + testUnknownOrderID + `": UNKNOWN_CANCEL_ORDER`,
			testSecondUnknownOrderID: `order not found: order "` + testSecondUnknownOrderID + `": UNKNOWN_CANCEL_ORDER`,
		}
		assert.Equal(t, exp, resp.Status, "CancelBatchOrders should report each order Coinbase does not know with its refusal")
		if mockTests {
			assert.Equal(t, []string{`POST /api/v3/brokerage/orders/batch_cancel {"order_ids":["` + testUnknownOrderID + `","` + testSecondUnknownOrderID + `"]}`}, sent(), "CancelBatchOrders should send one cancel naming both orders")
		}
	})
	t.Run("reports an Advanced Trade order named twice pending cancellation", func(t *testing.T) {
		t.Parallel()
		const id = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
		submitted := `{"success":true,"failure_reason":"UNKNOWN_CANCEL_FAILURE_REASON","order_id":"` + id + `"}`
		for _, tc := range []struct {
			name    string
			results []string
		}{
			// Coinbase answers each entry: the first cancels the order, which the repeat then cannot find
			{"first entry submitted", []string{submitted, `{"success":false,"failure_reason":"UNKNOWN_CANCEL_ORDER","order_id":"` + id + `"}`}},
			// The first is refused while the order is being edited, and the repeat cancels it
			{"first entry refused", []string{`{"success":false,"failure_reason":"ORDER_IS_BEING_REPLACED","order_id":"` + id + `"}`, submitted}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var req CancelOrdersWireRequest
					if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req), "decoding the request should not error") {
						return
					}
					assert.Equalf(t, []string{id, id}, req.OrderIDs, "CancelBatchOrders should send each entry with the %s", tc.name)
					_, err := w.Write([]byte(`{"results":[` + strings.Join(tc.results, ",") + `]}`))
					assert.NoError(t, err, "writing the response should not error")
				}))
				c := order.Cancel{Exchange: ex.Name, OrderID: id, Pair: currency.NewBTCUSD(), AssetType: asset.Spot}
				resp, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{c, c})
				require.NoErrorf(t, err, "CancelBatchOrders must not error with the %s", tc.name)
				assert.Equalf(t, order.PendingCancel.String(), resp.Status[id], "CancelBatchOrders should report an order whose cancel Coinbase submitted pending cancellation, with the %s", tc.name)
			})
		}
	})
	t.Run("refuses a repeat for an asset it does not trade", func(t *testing.T) {
		t.Parallel()
		var requests atomic.Int32
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			_, err := w.Write([]byte(`{"results":[{"success":true,"failure_reason":"UNKNOWN_CANCEL_FAILURE_REASON","order_id":"same"}]}`))
			assert.NoError(t, err, "writing the response should not error")
		}))
		_, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "same", AssetType: asset.Spot}, {OrderID: "same", AssetType: asset.Options}})
		assert.ErrorIs(t, err, asset.ErrNotSupported, "CancelBatchOrders should refuse a repeat of an order for an asset it does not trade")
		assert.Zero(t, requests.Load(), "CancelBatchOrders should send nothing when it refuses an entry")
	})
	cancelsOf := func(a asset.Item, n int) []order.Cancel {
		cancels := make([]order.Cancel, n)
		for i := range cancels {
			cancels[i] = order.Cancel{OrderID: "order-" + strconv.Itoa(i), AssetType: a}
		}
		return cancels
	}
	gateway := order.Cancel{OrderID: "USDC-1", AssetType: asset.USDCMarginedFutures}
	t.Run("refuses a batch it cannot send in one request", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			cancels []order.Cancel
			err     error
		}{
			// The gateway cancels no list of order IDs, so its orders are refused rather than cancelled one at a time
			{"an Advanced Trade and a gateway order", []order.Cancel{{OrderID: testSandboxOrderID, AssetType: asset.Spot}, {OrderID: testWrapperDerivativesOrderID, AssetType: asset.USDCMarginedFutures}}, common.ErrFunctionNotSupported},
			{"an Advanced Trade order before a gateway order", []order.Cancel{{OrderID: "order-1", AssetType: asset.Spot}, gateway}, common.ErrFunctionNotSupported},
			{"an Advanced Trade order after a gateway order", []order.Cancel{gateway, {OrderID: "order-1", AssetType: asset.Spot}}, common.ErrFunctionNotSupported},
			{"an Advanced Trade order before a coin margined gateway order", []order.Cancel{{OrderID: "order-1", AssetType: asset.Spot}, {OrderID: "BTC-1", AssetType: asset.CoinMarginedFutures}}, common.ErrFunctionNotSupported},
			{"a gateway order named twice", []order.Cancel{gateway, gateway}, common.ErrFunctionNotSupported},
			{"a USDC and a coin margined gateway order", []order.Cancel{gateway, {OrderID: "BTC-1", AssetType: asset.CoinMarginedFutures}}, common.ErrFunctionNotSupported},
			{"gateway orders apart from their margin type", []order.Cancel{gateway, {OrderID: "USDC-2", AssetType: asset.USDCMarginedFutures}, {OrderID: "USDC-1", AssetType: asset.USDCMarginedFutures, MarginType: margin.Isolated}}, common.ErrFunctionNotSupported},
			{"an isolated margin gateway order", []order.Cancel{{OrderID: "USDC-1", AssetType: asset.USDCMarginedFutures, MarginType: margin.Isolated}}, common.ErrFunctionNotSupported},
			{"a coin margined gateway order", []order.Cancel{{OrderID: "BTC-1", AssetType: asset.CoinMarginedFutures}}, common.ErrFunctionNotSupported},
			{"a gateway order with its pair", []order.Cancel{{OrderID: "USDC-1", Pair: testUSDCPerpetual, AssetType: asset.USDCMarginedFutures}}, common.ErrFunctionNotSupported},
			{"a client order ID alone", []order.Cancel{{ClientOrderID: "client-only", AssetType: asset.Spot}}, order.ErrOrderIDNotSet},
			{"a gateway order after 100 orders", append(cancelsOf(asset.Spot, 100), gateway), common.ErrFunctionNotSupported},
			{"a gateway order after 101 orders", append(cancelsOf(asset.Spot, 101), gateway), common.ErrFunctionNotSupported},
			{"an order without an ID after 100 orders", append(cancelsOf(asset.Spot, 100), order.Cancel{AssetType: asset.Spot}), order.ErrOrderIDNotSet},
			{"101 orders", cancelsOf(asset.Spot, 101), errTooManyOrders},
			{"150 orders", cancelsOf(asset.Spot, 150), errTooManyOrders},
			{"201 orders", cancelsOf(asset.Spot, 201), errTooManyOrders},
			{"256 orders", cancelsOf(asset.Spot, 256), errTooManyOrders},
			{"101 futures orders", cancelsOf(asset.Futures, 101), errTooManyOrders},
			{"a futures order after 100 spot orders", append(cancelsOf(asset.Spot, 100), order.Cancel{OrderID: "futures-1", AssetType: asset.Futures}), errTooManyOrders},
			{"an order named again after 100 orders", append(cancelsOf(asset.Spot, 100), order.Cancel{OrderID: "order-0", AssetType: asset.Spot}), errTooManyOrders},
			{"the 100th order named again", append(cancelsOf(asset.Spot, 100), order.Cancel{OrderID: "order-99", AssetType: asset.Spot}), errTooManyOrders},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var requests atomic.Int32
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					http.NotFound(w, r)
				}))
				resp, err := ex.CancelBatchOrders(t.Context(), tc.cancels)
				assert.ErrorIs(t, err, tc.err, "CancelBatchOrders should refuse the batch")
				assert.Nil(t, resp, "CancelBatchOrders should report no status for a batch it refuses")
				assert.Zero(t, requests.Load(), "CancelBatchOrders should send nothing for a batch it refuses")
			})
		}
	})
	t.Run("refuses gateway orders while the gateway's websocket is connected", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock gateway websocket records what the exchange sends over it")
		}
		ex, venue := newDerivativesWebsocketTestExchange(t)
		require.True(t, ex.derivativesOverWebsocket(t.Context(), true), "the gateway's authenticated websocket must carry the wrapper's private requests")
		resp, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{gateway, {OrderID: "USDC-2", AssetType: asset.USDCMarginedFutures}})
		assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "CancelBatchOrders should refuse gateway orders while the gateway's websocket is connected")
		assert.Nil(t, resp, "CancelBatchOrders should report no status for gateway orders")
		assert.Empty(t, venue.requestsFor("private/cancel"), "CancelBatchOrders should send no cancel over the gateway's websocket")
	})
	t.Run("refuses one gateway order while the gateway's websocket is connected", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock gateway websocket records what the exchange sends over it")
		}
		for name, c := range map[string]order.Cancel{
			"usdc margined":                        {OrderID: "USDC-1", Pair: testUSDCPerpetual, AssetType: asset.USDCMarginedFutures},
			"usdc margined with a client order ID": {OrderID: "USDC-1", ClientOrderID: "batch-label", Pair: testUSDCPerpetual, AssetType: asset.USDCMarginedFutures},
			"coin margined":                        {OrderID: "BTC-1", Pair: testCoinPerpetual, AssetType: asset.CoinMarginedFutures},
			"coin margined with a client order ID": {OrderID: "BTC-1", ClientOrderID: "batch-label", Pair: testCoinPerpetual, AssetType: asset.CoinMarginedFutures},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ex, venue := newDerivativesWebsocketTestExchange(t)
				require.True(t, ex.derivativesOverWebsocket(t.Context(), true), "the gateway's authenticated websocket must carry the wrapper's private requests")
				resp, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{c})
				assert.ErrorIsf(t, err, common.ErrFunctionNotSupported, "CancelBatchOrders should refuse one %s order while the gateway's websocket is connected", c.AssetType)
				assert.NotErrorIsf(t, err, asset.ErrNotSupported, "CancelBatchOrders should not refuse %s as an asset Coinbase does not trade", c.AssetType)
				assert.Nilf(t, resp, "CancelBatchOrders should report no status for one %s order", c.AssetType)
				for _, method := range []string{"private/cancel", "private/cancel_by_label"} {
					assert.Emptyf(t, venue.requestsFor(method), "CancelBatchOrders should send no %s over the gateway's websocket", method)
				}
			})
		}
	})
	t.Run("refuses every asset Coinbase does not trade", func(t *testing.T) {
		t.Parallel()
		for _, a := range append(asset.Items{asset.Empty, asset.All}, asset.Supported()...) {
			if a == asset.Spot || a == asset.Futures || a == asset.USDCMarginedFutures || a == asset.CoinMarginedFutures {
				continue
			}
			name := a.String()
			if a == asset.Empty {
				name = "no asset"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				var requests atomic.Int32
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					http.NotFound(w, r)
				}))
				resp, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "order-1", AssetType: a}})
				assert.ErrorIsf(t, err, asset.ErrNotSupported, "CancelBatchOrders should refuse an order of %s", name)
				assert.NotErrorIsf(t, err, common.ErrFunctionNotSupported, "CancelBatchOrders should not refuse an order of %s as a batch cancel the gateway lacks", name)
				assert.Nilf(t, resp, "CancelBatchOrders should report no status for an order of %s", name)
				assert.Zerof(t, requests.Load(), "CancelBatchOrders should send nothing for an order of %s", name)
			})
		}
	})
	t.Run("refuses the gateway's orders as a batch cancel it lacks", func(t *testing.T) {
		t.Parallel()
		for _, a := range []asset.Item{asset.USDCMarginedFutures, asset.CoinMarginedFutures} {
			t.Run(a.String(), func(t *testing.T) {
				t.Parallel()
				var requests atomic.Int32
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					http.NotFound(w, r)
				}))
				resp, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "order-1", AssetType: a}})
				assert.ErrorIsf(t, err, common.ErrFunctionNotSupported, "CancelBatchOrders should refuse a batch of %s orders as a function the gateway lacks", a)
				assert.NotErrorIsf(t, err, asset.ErrNotSupported, "CancelBatchOrders should not refuse %s as an asset Coinbase does not trade", a)
				assert.Nilf(t, resp, "CancelBatchOrders should report no status for %s orders", a)
				assert.Zerof(t, requests.Load(), "CancelBatchOrders should send nothing for %s orders", a)
			})
		}
	})
	// cancelServer answers each cancel request with the results reply gives for its order IDs, recording the IDs
	cancelServer := func(t *testing.T, reply func(ids []string) []string) (*Exchange, func() [][]string) {
		t.Helper()
		var mu sync.Mutex
		var sent [][]string
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !assert.Equal(t, "/api/v3/brokerage/orders/batch_cancel", r.URL.Path, "CancelBatchOrders should only send cancel requests") {
				http.NotFound(w, r)
				return
			}
			var req CancelOrdersWireRequest
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req), "the request should decode") {
				return
			}
			mu.Lock()
			sent = append(sent, req.OrderIDs)
			mu.Unlock()
			_, err := w.Write([]byte(`{"results":[` + strings.Join(reply(req.OrderIDs), ",") + `]}`))
			assert.NoError(t, err, "writing the response should not error")
		}))
		return ex, func() [][]string {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(sent)
		}
	}
	submittedAll := func(ids []string) []string {
		results := make([]string, len(ids))
		for i, id := range ids {
			results[i] = `{"success":true,"failure_reason":"UNKNOWN_CANCEL_FAILURE_REASON","order_id":"` + id + `"}`
		}
		return results
	}
	t.Run("sends a batch in one request", func(t *testing.T) {
		t.Parallel()
		namedTwice := cancelsOf(asset.Spot, 3)
		namedTwice[2].OrderID = namedTwice[0].OrderID
		withClientIDs := cancelsOf(asset.Spot, 2)
		for i := range withClientIDs {
			withClientIDs[i].ClientOrderID = "client-" + strconv.Itoa(i)
		}
		for _, tc := range []struct {
			name    string
			cancels []order.Cancel
		}{
			{"one order", cancelsOf(asset.Spot, 1)},
			{"two orders", cancelsOf(asset.Spot, 2)},
			{"99 orders", cancelsOf(asset.Spot, 99)},
			{"100 orders", cancelsOf(asset.Spot, 100)},
			{"spot and futures orders", append(cancelsOf(asset.Spot, 99), order.Cancel{OrderID: "futures-1", AssetType: asset.Futures})},
			{"futures orders", cancelsOf(asset.Futures, 2)},
			{"orders of two pairs", []order.Cancel{{OrderID: "order-0", Pair: currency.NewBTCUSD(), AssetType: asset.Spot}, {OrderID: "order-1", Pair: testETHUSD, AssetType: asset.Spot}}},
			{"futures orders around a spot order", []order.Cancel{{OrderID: "futures-0", AssetType: asset.Futures}, {OrderID: "order-0", AssetType: asset.Spot}, {OrderID: "futures-1", AssetType: asset.Futures}}},
			{"an order named again", namedTwice},
			{"orders with client order IDs", withClientIDs},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				want := make([]string, len(tc.cancels))
				for i := range tc.cancels {
					want[i] = tc.cancels[i].OrderID
				}
				ex, sent := cancelServer(t, submittedAll)
				resp, err := ex.CancelBatchOrders(t.Context(), tc.cancels)
				require.NoErrorf(t, err, "CancelBatchOrders must not error for %s", tc.name)
				assert.Equalf(t, [][]string{want}, sent(), "CancelBatchOrders should send %s in one request, in order", tc.name)
				reported := slices.Compact(slices.Sorted(slices.Values(want)))
				assert.Lenf(t, resp.Status, len(reported), "CancelBatchOrders should report each order once for %s", tc.name)
				for _, id := range reported {
					assert.Equalf(t, order.PendingCancel.String(), resp.Status[id], "CancelBatchOrders should report order %s pending cancellation for %s", id, tc.name)
				}
			})
		}
	})
	t.Run("reports each order as Coinbase answers it", func(t *testing.T) {
		t.Parallel()
		refused := func(id, reason string) string {
			return (&CancelOrderResult{FailureReason: reason, OrderID: id}).Err().Error()
		}
		for _, tc := range []struct {
			name   string
			reply  []string
			status map[string]string
		}{
			// Coinbase may answer out of order and leave an order out, which then has no status
			{"out of order, one refused and one left out", []string{`{"success":false,"failure_reason":"UNKNOWN_CANCEL_ORDER","order_id":"order-2"}`, `{"success":true,"failure_reason":"UNKNOWN_CANCEL_FAILURE_REASON","order_id":"order-0"}`}, map[string]string{"order-0": order.PendingCancel.String(), "order-2": refused("order-2", CancelFailureReasonUnknownOrder)}},
			{"every order refused, for its own reason", []string{`{"success":false,"failure_reason":"UNKNOWN_CANCEL_ORDER","order_id":"order-0"}`, `{"success":false,"failure_reason":"ORDER_IS_FULLY_FILLED","order_id":"order-1"}`, `{"success":false,"failure_reason":"NOT_ALLOWED_TO_CANCEL","order_id":"order-2"}`}, map[string]string{"order-0": refused("order-0", CancelFailureReasonUnknownOrder), "order-1": refused("order-1", CancelFailureReasonOrderFullyFilled), "order-2": refused("order-2", CancelFailureReasonNotAllowed)}},
			{"no order answered", []string{}, map[string]string{}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, sent := cancelServer(t, func([]string) []string { return tc.reply })
				resp, err := ex.CancelBatchOrders(t.Context(), cancelsOf(asset.Spot, 3))
				require.NoErrorf(t, err, "CancelBatchOrders must not error for a request Coinbase answered, %s", tc.name)
				assert.Equalf(t, [][]string{{"order-0", "order-1", "order-2"}}, sent(), "CancelBatchOrders should send the orders in one request, %s", tc.name)
				assert.Lenf(t, resp.Status, len(tc.status), "CancelBatchOrders should report no order but those Coinbase answered, %s", tc.name)
				for id, status := range tc.status {
					assert.Equalf(t, status, resp.Status[id], "CancelBatchOrders should report order %s as Coinbase answered it, %s", id, tc.name)
				}
			})
		}
	})
	t.Run("reports a single order Coinbase refuses with the refusal", func(t *testing.T) {
		t.Parallel()
		ex, sent := cancelServer(t, func([]string) []string {
			return []string{`{"success":false,"failure_reason":"ORDER_IS_FULLY_FILLED","order_id":"order-0"}`}
		})
		resp, err := ex.CancelBatchOrders(t.Context(), cancelsOf(asset.Spot, 1))
		require.NoError(t, err, "CancelBatchOrders must not error for a request Coinbase answered")
		assert.Equal(t, [][]string{{"order-0"}}, sent(), "CancelBatchOrders should send the order")
		assert.Equal(t, map[string]string{"order-0": (&CancelOrderResult{FailureReason: CancelFailureReasonOrderFullyFilled, OrderID: "order-0"}).Err().Error()}, resp.Status, "CancelBatchOrders should report a single order Coinbase refuses with the refusal")
	})
	t.Run("reports an Advanced Trade order refused twice with its last refusal", func(t *testing.T) {
		t.Parallel()
		const id = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
		ex, sent := cancelServer(t, func([]string) []string {
			return []string{`{"success":false,"failure_reason":"ORDER_IS_BEING_REPLACED","order_id":"` + id + `"}`, `{"success":false,"failure_reason":"ORDER_IS_FULLY_FILLED","order_id":"` + id + `"}`}
		})
		c := order.Cancel{OrderID: id, AssetType: asset.Spot}
		resp, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{c, c})
		require.NoError(t, err, "CancelBatchOrders must not error for a request Coinbase answered")
		assert.Equal(t, [][]string{{id, id}}, sent(), "CancelBatchOrders should send each entry")
		assert.Equal(t, map[string]string{id: (&CancelOrderResult{FailureReason: CancelFailureReasonOrderFullyFilled, OrderID: id}).Err().Error()}, resp.Status, "CancelBatchOrders should report an order refused twice with its last refusal")
	})
	t.Run("returns the request's refusal", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, `{"error":"UNAVAILABLE","message":"try again"}`, http.StatusServiceUnavailable)
		}))
		resp, err := ex.CancelBatchOrders(t.Context(), cancelsOf(asset.Spot, 100))
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "CancelBatchOrders should return the refusal of a request Coinbase did not answer")
		assert.ErrorContains(t, err, "try again", "CancelBatchOrders should return Coinbase's message with the refusal")
		assert.True(t, resp == nil || len(resp.Status) == 0, "CancelBatchOrders should report no order of a refused request")
	})
}

func TestCancelAdvancedTradeOrders(t *testing.T) {
	t.Parallel()
	t.Run("reports orders Coinbase does not know with its refusals", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests, canManipulateRealOrders)
		if mockTests {
			ex, _ = newUnknownOrderServerExchange(t)
		}
		statuses := make(map[string]string)
		require.NoError(t, ex.cancelAdvancedTradeOrders(t.Context(), []string{testUnknownOrderID, testSecondUnknownOrderID}, statuses), "cancelAdvancedTradeOrders must not error for a request Coinbase answered")
		assert.Equal(t, map[string]string{
			testUnknownOrderID:       `order not found: order "` + testUnknownOrderID + `": UNKNOWN_CANCEL_ORDER`,
			testSecondUnknownOrderID: `order not found: order "` + testSecondUnknownOrderID + `": UNKNOWN_CANCEL_ORDER`,
		}, statuses, "cancelAdvancedTradeOrders should report each order with its own refusal")
	})
	t.Run("records each order's result beside those already recorded", func(t *testing.T) {
		t.Parallel()
		const refused, submitted = `{"success":false,"failure_reason":"ORDER_IS_FULLY_FILLED","order_id":"`, `{"success":true,"failure_reason":"UNKNOWN_CANCEL_FAILURE_REASON","order_id":"`
		filled := func(id string) string {
			return (&CancelOrderResult{FailureReason: CancelFailureReasonOrderFullyFilled, OrderID: id}).Err().Error()
		}
		ex := newResponseServerExchange(t, `{"results":[`+strings.Join([]string{submitted + `new"}`, refused + `filled"}`, refused + `pending"}`, submitted + `retried"}`, refused + `replaced"}`}, ",")+`]}`)
		statuses := map[string]string{"earlier": "kept", "pending": order.PendingCancel.String(), "retried": "refused before", "replaced": "refused before"}
		require.NoError(t, ex.cancelAdvancedTradeOrders(t.Context(), []string{"replaced", "new", "filled", "pending", "retried"}, statuses), "cancelAdvancedTradeOrders must not error")
		assert.Equal(t, map[string]string{
			"earlier":  "kept",
			"new":      order.PendingCancel.String(),
			"filled":   filled("filled"),
			"pending":  order.PendingCancel.String(),
			"retried":  order.PendingCancel.String(),
			"replaced": filled("replaced"),
		}, statuses, "cancelAdvancedTradeOrders should record each result by the order it names, keeping a submitted cancellation over a repeat's refusal")
	})
	t.Run("returns a refused request", func(t *testing.T) {
		t.Parallel()
		statuses := make(map[string]string)
		assert.ErrorIs(t, newUnavailableServerExchange(t).cancelAdvancedTradeOrders(t.Context(), []string{"order-0"}, statuses), request.ErrAuthRequestFailed, "cancelAdvancedTradeOrders should return the refusal of a request Coinbase did not answer")
		assert.Empty(t, statuses, "cancelAdvancedTradeOrders should record no order of a refused request")
	})
}

func TestDerivativesOrderStatusString(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		order DerivativesOrderResponse
		exp   string
	}{
		{"an open order", DerivativesOrderResponse{OrderState: DerivativesOrderStateOpen}, order.Open.String()},
		{"a cancelled order", DerivativesOrderResponse{OrderState: DerivativesOrderStateCancelled}, order.Cancelled.String()},
		{"a cancelled order that filled in part", DerivativesOrderResponse{OrderState: DerivativesOrderStateCancelled, FilledAmount: 0.1}, order.PartiallyFilledCancelled.String()},
		{"a state GCT has no name for", DerivativesOrderResponse{OrderState: "lost"}, "lost"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, derivativesOrderStatusString(&tc.order), "derivativesOrderStatusString should name the status of %s", tc.name)
		})
	}
}

// skipLiveSpotCancelUnlessNoneActive skips a live case about to cancel every active order of a spot pair while the
// account holds any, which the cancel would cancel too
func skipLiveSpotCancelUnlessNoneActive(t *testing.T, ex *Exchange, pair currency.Pair) {
	t.Helper()
	active, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{pair}, Type: order.AnyType, Side: order.AnySide})
	require.NoError(t, err, "GetActiveOrders must not error")
	if len(active) != 0 {
		t.Skipf("the account holds %d active %s orders, which the cancel would cancel too", len(active), pair)
	}
}

// testDerivativesTakeProfitOrders are open orders of testUSDCPerpetual: a limit order, a take profit limit order and a
// take profit market order
const testDerivativesTakeProfitOrders = `[{"order_id":"USDC-9","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":96100,"amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000},` +
	`{"order_id":"USDC-12","order_state":"untriggered","order_type":"take_limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":96100,"trigger":"mark_price","trigger_price":96000,"amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000},` +
	`{"order_id":"USDC-13","order_state":"untriggered","order_type":"take_market","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":"market_price","trigger":"mark_price","trigger_price":96000,"amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000}]`

func TestCancelAllOrders(t *testing.T) { //nolint:tparallel // the live case runs serially, and the cases on local servers in parallel
	// Serial, as the live case cancels every open order in its scope, which would cancel the live orders of the tests
	// running beside it
	ex := newWrapperTestExchange(t)
	_, err := ex.CancelAllOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CancelAllOrders must refuse a nil request")
	_, err = ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Options})
	require.ErrorIs(t, err, asset.ErrNotSupported, "CancelAllOrders must refuse an asset Coinbase does not trade")
	_, err = ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.USDCMarginedFutures, Pair: testUSDCPerpetual, Type: order.Bracket})
	require.ErrorIs(t, err, order.ErrUnsupportedOrderType, "CancelAllOrders must refuse to cancel an order type the gateway does not place")
	t.Run("cancels spot and gateway orders", func(t *testing.T) {
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests, canManipulateRealOrders)
		skipPrivateDerivativesWhileRecording(t, ex)
		spot := &order.Cancel{AssetType: asset.Spot}
		gateway := &order.Cancel{AssetType: asset.USDCMarginedFutures, Pair: testUSDCPerpetual}
		if !mockTests {
			spot.Pair = currency.NewBTCUSD()
			skipLiveSpotCancelUnlessNoneActive(t, ex, spot.Pair)
			skipDerivativesTradingLiveCancelUnlessNoneOpen(t, ex)
		}
		sent := captureTestRequests(t, ex)
		resp, err := ex.CancelAllOrders(t.Context(), spot)
		require.NoError(t, err, "CancelAllOrders must not error for spot")
		if mockTests {
			assert.Equal(t, map[string]string{"ff6e8dad-22c4-422d-bbf2-3c55b70e42d2": order.PendingCancel.String()}, resp.Status, "CancelAllOrders should report the spot order it cancelled pending cancellation")
		}
		resp, err = ex.CancelAllOrders(t.Context(), gateway)
		require.NoError(t, err, "CancelAllOrders must not error for a gateway instrument")
		if mockTests {
			assert.Equal(t, map[string]string{testWrapperDerivativesOrderID: order.Cancelled.String()}, resp.Status, "CancelAllOrders should report the gateway order it cancelled")
			exp := []string{
				"GET /api/v3/brokerage/orders/historical/batch?limit=1000&order_status=OPEN&order_status=PENDING&order_status=QUEUED&order_status=EDIT_QUEUED&order_status=CANCEL_QUEUED&product_type=SPOT",
				"POST /api/v3/brokerage/orders/batch_cancel",
				"POST /api/v2/private/cancel_all_by_instrument",
			}
			assert.Equal(t, exp, sent(), "CancelAllOrders should list the spot orders and cancel them and the instrument's gateway orders alone")
		}
	})
	t.Run("cancels the gateway orders a filter matches", func(t *testing.T) {
		t.Parallel()
		ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
			switch req.Method {
			case "private/get_open_orders":
				return `{"jsonrpc":"2.0","result":` + testWrapperDerivativesOpenOrders + `}`
			case "private/cancel":
				var params struct {
					OrderID string `json:"order_id"`
				}
				assert.NoError(t, json.Unmarshal(req.Params, &params), "the cancel params should decode")
				return `{"jsonrpc":"2.0","result":{"order_id":"` + params.OrderID + `","order_state":"cancelled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.001}}`
			case "private/cancel_all_by_instrument":
				return `{"jsonrpc":"2.0","result":[{"currency":"USDC","instrument_name":"BTC_USDC-PERPETUAL","type":"all","result":[{"order_id":"USDC-1","order_state":"cancelled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.001}]}]}`
			}
			assert.Failf(t, "CancelAllOrders should list and cancel orders", "sent %s", req.Method)
			return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
		})
		cancelsSent := func() []string {
			var cancels []string
			for _, req := range sent() {
				if req.Method == "private/cancel" {
					cancels = append(cancels, req.Method+" "+string(req.Params))
				}
			}
			return cancels
		}
		// The cases share ex and the requests it records in order, as each reads those sent since the last
		for _, tc := range []struct {
			name   string
			cancel order.Cancel
			exp    []string
		}{
			{"sell", order.Cancel{Side: order.Sell}, []string{`private/cancel {"order_id":"USDC-2"}`}},
			{"ask", order.Cancel{Side: order.Ask}, []string{`private/cancel {"order_id":"USDC-2"}`}},
			{"short", order.Cancel{Side: order.Short}, []string{`private/cancel {"order_id":"USDC-2"}`}},
			{"buy", order.Cancel{Side: order.Buy}, []string{`private/cancel {"order_id":"USDC-1"}`, `private/cancel {"order_id":"USDC-3","isolated":true}`, `private/cancel {"order_id":"USDC-4"}`, `private/cancel {"order_id":"USDC-5"}`}},
			{"bid", order.Cancel{Side: order.Bid}, []string{`private/cancel {"order_id":"USDC-1"}`, `private/cancel {"order_id":"USDC-3","isolated":true}`, `private/cancel {"order_id":"USDC-4"}`, `private/cancel {"order_id":"USDC-5"}`}},
			{"long", order.Cancel{Side: order.Long}, []string{`private/cancel {"order_id":"USDC-1"}`, `private/cancel {"order_id":"USDC-3","isolated":true}`, `private/cancel {"order_id":"USDC-4"}`, `private/cancel {"order_id":"USDC-5"}`}},
			{"close position", order.Cancel{Side: order.ClosePosition}, nil},
			{"do nothing", order.Cancel{Side: order.DoNothing}, nil},
			{"isolated", order.Cancel{MarginType: margin.Isolated}, []string{`private/cancel {"order_id":"USDC-3","isolated":true}`}},
			{"stop limit", order.Cancel{Type: order.StopLimit}, []string{`private/cancel {"order_id":"USDC-3","isolated":true}`}},
			{"stop buy", order.Cancel{Type: order.Stop, Side: order.Buy}, []string{`private/cancel {"order_id":"USDC-3","isolated":true}`, `private/cancel {"order_id":"USDC-4"}`}},
			{"post only", order.Cancel{TimeInForce: order.PostOnly}, []string{`private/cancel {"order_id":"USDC-5"}`}},
			{"take profit", order.Cancel{Type: order.TakeProfit}, nil},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c := tc.cancel
				c.AssetType, c.Pair = asset.USDCMarginedFutures, testUSDCPerpetual
				given := c
				resp, err := ex.CancelAllOrders(t.Context(), &c)
				require.NoErrorf(t, err, "CancelAllOrders must not error for the %s orders", tc.name)
				assert.Equalf(t, tc.exp, cancelsSent(), "CancelAllOrders should cancel the %s orders alone, one at a time in their scopes", tc.name)
				assert.Lenf(t, resp.Status, len(tc.exp), "CancelAllOrders should report each %s order cancelled", tc.name)
				assert.Equalf(t, given, c, "CancelAllOrders should leave the %s request as given", tc.name)
			})
		}
		// The cases share ex and the requests it records in order, as each reads those sent since the last
		for _, tc := range []struct {
			name string
			side order.Side
			exp  []string
		}{
			{"bid", order.Bid, []string{`private/cancel {"order_id":"USDC-1"}`, `private/cancel {"order_id":"USDC-3","isolated":true}`, `private/cancel {"order_id":"USDC-4"}`, `private/cancel {"order_id":"USDC-5"}`, `private/cancel {"order_id":"USDC-6","isolated":true}`}},
			{"ask", order.Ask, []string{`private/cancel {"order_id":"USDC-2"}`}},
		} {
			t.Run(tc.name+" of every pair", func(t *testing.T) {
				c := order.Cancel{AssetType: asset.USDCMarginedFutures, Side: tc.side}
				resp, err := ex.CancelAllOrders(t.Context(), &c)
				require.NoErrorf(t, err, "CancelAllOrders must not error for the %s orders of every pair", tc.name)
				assert.Equalf(t, tc.exp, cancelsSent(), "CancelAllOrders should cancel the %s orders of every pair alone, one at a time in their scopes", tc.name)
				assert.Lenf(t, resp.Status, len(tc.exp), "CancelAllOrders should report each %s order of every pair cancelled", tc.name)
				assert.Equalf(t, order.Cancel{AssetType: asset.USDCMarginedFutures, Side: tc.side}, c, "CancelAllOrders should leave the request for the %s orders of every pair as given", tc.name)
			})
		}
		// The cases share ex and the requests it records in order, as each reads those sent since the last
		for _, tc := range []struct {
			orderType order.Type
			exp       string
		}{
			{order.AnyType, `{"instrument_name":"BTC_USDC-PERPETUAL","type":"all","detailed":true,"include_isolated":true}`},
			{order.Stop, `{"instrument_name":"BTC_USDC-PERPETUAL","type":"stop","detailed":true,"include_isolated":true}`},
		} {
			t.Run(tc.orderType.String(), func(t *testing.T) {
				resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.USDCMarginedFutures, Pair: testUSDCPerpetual, Type: tc.orderType})
				require.NoErrorf(t, err, "CancelAllOrders must not error for %s orders", tc.orderType)
				requests := sent()
				require.Lenf(t, requests, 1, "CancelAllOrders must cancel the instrument's %s orders together", tc.orderType)
				assert.Equalf(t, "private/cancel_all_by_instrument", requests[0].Method, "CancelAllOrders should cancel the instrument's %s orders together", tc.orderType)
				assert.JSONEqf(t, tc.exp, string(requests[0].Params), "CancelAllOrders should cancel the instrument's %s orders in both margin scopes", tc.orderType)
				assert.Equalf(t, map[string]string{"USDC-1": order.Cancelled.String()}, resp.Status, "CancelAllOrders should report the %s orders cancelled", tc.orderType)
			})
		}
	})
	for _, tc := range []struct {
		orderType    order.Type
		id, reported string
	}{
		// The gateway places a take profit order as a take profit limit order
		{order.TakeProfit, "USDC-12", DerivativesOrderTypeTakeLimit},
		{order.TakeProfitLimit, "USDC-12", DerivativesOrderTypeTakeLimit},
		{order.TakeProfitMarket, "USDC-13", DerivativesOrderTypeTakeMarket},
	} {
		t.Run("cancels "+tc.orderType.String()+" orders alone", func(t *testing.T) {
			t.Parallel()
			ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
				if req.Method == "private/get_open_orders" {
					return `{"jsonrpc":"2.0","result":` + testDerivativesTakeProfitOrders + `}`
				}
				return `{"jsonrpc":"2.0","result":{"order_id":"` + tc.id + `","order_state":"cancelled","order_type":"` + tc.reported + `","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","trigger":"mark_price","trigger_price":96000,"amount":0.001}}`
			})
			resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.USDCMarginedFutures, Pair: testUSDCPerpetual, Type: tc.orderType})
			require.NoErrorf(t, err, "CancelAllOrders must not error for %s orders", tc.orderType)
			assert.Equalf(t, []string{`private/get_open_orders {"kind":"future","include_isolated":true}`, `private/cancel {"order_id":"` + tc.id + `"}`}, describedRequests(sent()), "CancelAllOrders should cancel the %s order alone", tc.orderType)
			assert.Equalf(t, map[string]string{tc.id: order.Cancelled.String()}, resp.Status, "CancelAllOrders should report the %s order cancelled", tc.orderType)
		})
	}
	t.Run("leaves a market order's remainder when cancelling limit orders", func(t *testing.T) {
		t.Parallel()
		// A market limit order's unfilled remainder rests as a limit order, which the gateway lists as the market order placed
		const open = `[{"order_id":"USDC-8","order_state":"open","order_type":"limit","original_order_type":"market_limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":90000,"amount":0.002,"filled_amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600001},` +
			`{"order_id":"USDC-9","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000},` +
			`{"order_id":"USDC-10","order_state":"untriggered","order_type":"stop_limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":83900,"trigger":"mark_price","trigger_price":84000,"amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000},` +
			`{"order_id":"USDC-11","order_state":"untriggered","order_type":"stop_market","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":"market_price","trigger":"mark_price","trigger_price":84000,"amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000},` +
			`{"order_id":"USDC-12","order_state":"untriggered","order_type":"take_limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":96100,"trigger":"mark_price","trigger_price":96000,"amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000},` +
			`{"order_id":"USDC-13","order_state":"untriggered","order_type":"take_market","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":"market_price","trigger":"mark_price","trigger_price":96000,"amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000},` +
			`{"order_id":"USDC-14","order_state":"untriggered","order_type":"trailing_stop","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":"market_price","trigger":"mark_price","trigger_price":83000,"trigger_offset":500,"amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000}]`
		ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
			switch {
			case req.Method == "private/get_open_orders":
				return `{"jsonrpc":"2.0","result":` + open + `}`
			case req.Method == "private/cancel" && string(req.Params) == `{"order_id":"USDC-9"}`:
				return `{"jsonrpc":"2.0","result":{"order_id":"USDC-9","order_state":"cancelled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.001}}`
			}
			assert.Failf(t, "CancelAllOrders should list the open orders and cancel the limit order alone", "sent %s %s", req.Method, req.Params)
			return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
		})
		resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.USDCMarginedFutures, Pair: testUSDCPerpetual, Type: order.Limit})
		require.NoError(t, err, "CancelAllOrders must not error for limit orders")
		requests := sent()
		methods := make([]string, len(requests))
		for i, req := range requests {
			methods[i] = req.Method + " " + string(req.Params)
		}
		assert.Equal(t, []string{`private/get_open_orders {"kind":"future","include_isolated":true}`, `private/cancel {"order_id":"USDC-9"}`}, methods, "CancelAllOrders should cancel the limit order alone, leaving the market order's resting remainder")
		assert.Equal(t, map[string]string{"USDC-9": order.Cancelled.String()}, resp.Status, "CancelAllOrders should report the limit order cancelled")
	})
	t.Run("goes on after the gateway refuses a cancellation", func(t *testing.T) {
		t.Parallel()
		// An order can close between the list and its cancellation, which the gateway then refuses, and the orders after it
		// are still cancelled
		const open = `[{"order_id":"USDC-8","order_state":"open","order_type":"limit","original_order_type":"market_limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":90000,"amount":0.002,"filled_amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600001},` +
			`{"order_id":"USDC-15","order_state":"open","order_type":"limit","original_order_type":"market","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":95000,"amount":0.002,"filled_amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600001}]`
		ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
			switch {
			case req.Method == "private/get_open_orders":
				return `{"jsonrpc":"2.0","result":` + open + `}`
			case req.Method == "private/cancel" && string(req.Params) == `{"order_id":"USDC-8"}`:
				return `{"jsonrpc":"2.0","error":{"code":11044,"message":"not_open_order"}}`
			case req.Method == "private/cancel" && string(req.Params) == `{"order_id":"USDC-15"}`:
				return `{"jsonrpc":"2.0","result":{"order_id":"USDC-15","order_state":"cancelled","order_type":"limit","original_order_type":"market","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":95000,"amount":0.002,"filled_amount":0.001}}`
			}
			assert.Failf(t, "CancelAllOrders should list the open orders and cancel the market orders", "sent %s %s", req.Method, req.Params)
			return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
		})
		resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.USDCMarginedFutures, Pair: testUSDCPerpetual, Type: order.Market})
		require.NoError(t, err, "CancelAllOrders must not error when the gateway refuses one order's cancellation")
		var cancels []string
		for _, req := range sent() {
			if req.Method == "private/cancel" {
				cancels = append(cancels, string(req.Params))
			}
		}
		assert.Equal(t, []string{`{"order_id":"USDC-8"}`, `{"order_id":"USDC-15"}`}, cancels, "CancelAllOrders should go on to cancel the orders after one the gateway refused")
		assert.Contains(t, resp.Status["USDC-8"], "not_open_order", "CancelAllOrders should report why the gateway refused an order's cancellation")
		assert.Equal(t, order.PartiallyFilledCancelled.String(), resp.Status["USDC-15"], "CancelAllOrders should report the order after it cancelled")
	})
	for _, tc := range []struct {
		name      string
		websocket bool
		asked     []string
	}{
		{"during a cancellation over HTTP", false, []string{"USDC-1", "USDC-3"}},
		{"during a cancellation over the websocket", true, []string{"USDC-1", "USDC-3"}},
		{"during the last cancellation over HTTP", false, []string{"USDC-1", "USDC-3", "USDC-4", "USDC-5"}},
		{"during the last cancellation over the websocket", true, []string{"USDC-1", "USDC-3", "USDC-4", "USDC-5"}},
	} {
		t.Run("stops once the context ends "+tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			returned := make(chan struct{})
			var sent atomic.Int32
			ex, _ := newSideListingGatewayExchange(t, func(method string, _ []byte) (string, bool) {
				switch method {
				case "private/get_open_orders":
					return `{"jsonrpc":"2.0","result":` + testWrapperDerivativesOpenOrders + `}`, true
				case "private/cancel":
					if int(sent.Add(1)) == len(tc.asked) {
						// The caller gives up while this cancellation is unanswered
						cancel()
						select {
						case <-returned:
						case <-time.After(30 * time.Second):
							assert.Fail(t, "CancelAllOrders should return once the context ends")
						}
					}
					return `{"jsonrpc":"2.0","result":{"order_id":"USDC-1","order_state":"cancelled"}}`, true
				}
				return "", false
			}, tc.websocket)
			resp, err := ex.CancelAllOrders(ctx, &order.Cancel{AssetType: asset.USDCMarginedFutures, Pair: testUSDCPerpetual, Side: order.Buy})
			close(returned)
			require.ErrorIs(t, err, context.Canceled, "CancelAllOrders must return the context's error once it ends")
			assert.EqualValues(t, len(tc.asked), sent.Load(), "CancelAllOrders should send no cancellation after the context ends")
			assert.ElementsMatch(t, tc.asked, slices.Collect(maps.Keys(resp.Status)), "CancelAllOrders should report only the orders it asked the gateway to cancel")
			for id, status := range resp.Status {
				if id == tc.asked[len(tc.asked)-1] {
					assert.Contains(t, status, context.Canceled.Error(), "CancelAllOrders should report why an order's cancellation has no answer")
				} else {
					assert.Equalf(t, order.Cancelled.String(), status, "CancelAllOrders should report order %s cancelled", id)
				}
			}
		})
	}
	t.Run("stops once the context ends between cancellations", func(t *testing.T) {
		t.Parallel()
		// On a real clock a slow machine could skip PutIdleConn, as the transport gives its writer only 50 ms to report
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var sent atomic.Int32
			ex, _ := newSideListingGatewayExchange(t, func(method string, _ []byte) (string, bool) {
				switch method {
				case "private/get_open_orders":
					return `{"jsonrpc":"2.0","result":` + testWrapperDerivativesOpenOrders + `}`, true
				case "private/cancel":
					sent.Add(1)
					return `{"jsonrpc":"2.0","result":{"order_id":"USDC-1","order_state":"cancelled"}}`, true
				}
				return "", false
			}, false)
			// PutIdleConn is called once an answer has been read in full, so the second cancellation still succeeds
			ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{PutIdleConn: func(error) {
				if sent.Load() == 2 {
					cancel()
				}
			}})
			resp, err := ex.CancelAllOrders(ctx, &order.Cancel{AssetType: asset.USDCMarginedFutures, Pair: testUSDCPerpetual, Side: order.Buy})
			require.ErrorIs(t, err, context.Canceled, "CancelAllOrders must return the context's error once it ends")
			assert.Equal(t, map[string]string{"USDC-1": order.Cancelled.String(), "USDC-3": order.Cancelled.String()}, resp.Status, "CancelAllOrders should report only the orders it asked the gateway to cancel")
		})
	})
	for name, pair := range map[string]currency.Pair{"the pair given": testUSDCPerpetual, "an open order's pair": currency.EMPTYPAIR} {
		t.Run("cancels nothing once it cannot name "+name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newDerivativesMethodServer(t, func(receivedJSONRPC) string {
				return `{"jsonrpc":"2.0","result":` + testWrapperDerivativesOpenOrders + `}`
			})
			ex.CurrencyPairs.Pairs[asset.USDCMarginedFutures].RequestFormat = nil
			resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.USDCMarginedFutures, Pair: pair})
			require.ErrorIsf(t, err, currency.ErrPairFormatIsNil, "CancelAllOrders must return the error of naming %s", name)
			assert.Emptyf(t, resp.Status, "CancelAllOrders should report no order cancelled once it cannot name %s", name)
			for _, req := range sent() {
				assert.Equalf(t, "private/get_open_orders", req.Method, "CancelAllOrders should only list the open orders before it cannot name %s", name)
			}
		})
	}
	t.Run("reads the documented gateway reports", func(t *testing.T) {
		t.Parallel()
		ex, _ := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
			if !assert.Equal(t, "private/cancel_all_by_instrument", req.Method, "CancelAllOrders should cancel the instrument's orders together") {
				return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
			}
			// The documented example's shape, a cancelled order in each report
			return `{"jsonrpc":"2.0","result":[{"order":{"order_id":"USDC-1","order_state":"cancelled","order_type":"limit","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.001}},` +
				`{"order":{"order_id":"USDC-2","order_state":"cancelled","order_type":"limit","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":90000,"amount":0.001,"filled_amount":0.0005}}]}`
		})
		resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.USDCMarginedFutures, Pair: testUSDCPerpetual})
		require.NoError(t, err, "CancelAllOrders must not error")
		assert.Equal(t, map[string]string{"USDC-1": order.Cancelled.String(), "USDC-2": order.PartiallyFilledCancelled.String()}, resp.Status, "CancelAllOrders should report each order the documented reports hold")
	})
	t.Run("cancels Advanced Trade orders by type", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var cancelled []string
		listed := func(id, productType, product, orderType string) string {
			return `{"order_id":"` + id + `","product_id":"` + product + `","product_type":"` + productType + `","side":"BUY","status":"OPEN","order_type":"` + orderType + `","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"80000"}}}`
		}
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body string
			switch r.URL.Path {
			case "/api/v3/brokerage/orders/historical/batch":
				body = `{"orders":[],"has_next":false,"cursor":""}`
				if r.URL.Query().Get("order_status") == OrderStatusOpen {
					if r.URL.Query().Get("product_type") == ProductTypeFuture {
						body = `{"orders":[` + listed("limit-f", ProductTypeFuture, "BIP-20DEC30-CDE", OrderTypeLimit) + `,` + listed("roll-open", ProductTypeFuture, "BIP-20DEC30-CDE", OrderTypeRollOpen) + `],"has_next":false,"cursor":""}`
					} else {
						body = `{"orders":[` + listed("limit-1", ProductTypeSpot, "BTC-USD", OrderTypeLimit) + `,` + listed("scaled-1", ProductTypeSpot, "BTC-USD", OrderTypeScaled) + `,` + listed("stop-limit-1", ProductTypeSpot, "BTC-USD", OrderTypeStopLimit) + `],"has_next":false,"cursor":""}`
					}
				}
			case "/api/v3/brokerage/orders/batch_cancel":
				var req CancelOrdersWireRequest
				if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req), "the request should decode") {
					return
				}
				mu.Lock()
				cancelled = append(cancelled, req.OrderIDs...)
				mu.Unlock()
				results := make([]string, len(req.OrderIDs))
				for i, id := range req.OrderIDs {
					results[i] = `{"success":true,"failure_reason":"UNKNOWN_CANCEL_FAILURE_REASON","order_id":"` + id + `"}`
				}
				body = `{"results":[` + strings.Join(results, ",") + `]}`
			default:
				http.NotFound(w, r)
				return
			}
			_, err := w.Write([]byte(body))
			assert.NoError(t, err, "writing the response should not error")
		}))
		// The cases share ex and cancelled, which the check after them reads, so they run in order
		for _, a := range []asset.Item{asset.Spot, asset.Futures} {
			t.Run(a.String(), func(t *testing.T) {
				_, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: a, Type: order.Limit})
				require.NoErrorf(t, err, "CancelAllOrders must not error for %s", a)
			})
		}
		mu.Lock()
		defer mu.Unlock()
		assert.ElementsMatch(t, []string{"limit-1", "limit-f"}, cancelled, "CancelAllOrders should cancel only the limit orders")
	})
	t.Run("cancels the Advanced Trade orders of a side however it is spelt", func(t *testing.T) {
		t.Parallel()
		listed := func(id, side string) string {
			return `{"order_id":"` + id + `","product_id":"BTC-USD","product_type":"SPOT","side":"` + side + `","status":"OPEN","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"80000"}}}`
		}
		for _, tc := range []struct {
			side order.Side
			exp  []string
		}{
			{order.UnknownSide, []string{"buy-1", "sell-1"}},
			{order.AnySide, []string{"buy-1", "sell-1"}},
			{order.Buy, []string{"buy-1"}},
			{order.Bid, []string{"buy-1"}},
			{order.Long, []string{"buy-1"}},
			{order.Sell, []string{"sell-1"}},
			{order.Ask, []string{"sell-1"}},
			{order.Short, []string{"sell-1"}},
			{order.ClosePosition, nil},
			{order.DoNothing, nil},
		} {
			t.Run(tc.side.String(), func(t *testing.T) {
				t.Parallel()
				var mu sync.Mutex
				var cancelled []string
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body string
					switch r.URL.Path {
					case "/api/v3/brokerage/orders/historical/batch":
						body = `{"orders":[` + listed("buy-1", OrderSideBuy) + `,` + listed("sell-1", OrderSideSell) + `],"has_next":false,"cursor":""}`
					case "/api/v3/brokerage/orders/batch_cancel":
						var req CancelOrdersWireRequest
						if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req), "the request should decode") {
							return
						}
						mu.Lock()
						cancelled = append(cancelled, req.OrderIDs...)
						mu.Unlock()
						results := make([]string, len(req.OrderIDs))
						for i, id := range req.OrderIDs {
							results[i] = `{"success":true,"failure_reason":"UNKNOWN_CANCEL_FAILURE_REASON","order_id":"` + id + `"}`
						}
						body = `{"results":[` + strings.Join(results, ",") + `]}`
					default:
						http.NotFound(w, r)
						return
					}
					_, err := w.Write([]byte(body))
					assert.NoError(t, err, "writing the response should not error")
				}))
				c := &order.Cancel{AssetType: asset.Spot, Side: tc.side}
				resp, err := ex.CancelAllOrders(t.Context(), c)
				require.NoErrorf(t, err, "CancelAllOrders must not error for the %s side", tc.side)
				assert.Equalf(t, order.Cancel{AssetType: asset.Spot, Side: tc.side}, *c, "CancelAllOrders should leave the %s side's request as given", tc.side)
				mu.Lock()
				defer mu.Unlock()
				assert.Equalf(t, tc.exp, cancelled, "CancelAllOrders should cancel the %s side's orders alone", tc.side)
				assert.Lenf(t, resp.Status, len(tc.exp), "CancelAllOrders should report each %s side order", tc.side)
			})
		}
	})
	t.Run("cancels each asset's orders of a side however it is spelt", func(t *testing.T) {
		t.Parallel()
		type sideCase struct {
			name string
			side order.Side
			// matches is the side of the orders the side cancels: Buy, Sell or UnknownSide for none
			matches order.Side
		}
		// Every side GCT names but any side, the backtester's signals among them, and combinations of them
		var sides []sideCase
		for side := order.Buy; side <= order.MissingData; side <<= 1 {
			matches := order.UnknownSide
			switch side {
			case order.AnySide:
				continue
			case order.Buy, order.Bid, order.Long:
				matches = order.Buy
			case order.Sell, order.Ask, order.Short:
				matches = order.Sell
			}
			sides = append(sides, sideCase{side.String(), side, matches})
		}
		sides = append(sides,
			sideCase{"BID and LONG", order.Bid | order.Long, order.Buy},
			sideCase{"BUY and LONG", order.Buy | order.Long, order.Buy},
			sideCase{"BUY and BID", order.Buy | order.Bid, order.Buy},
			sideCase{"ASK and SHORT", order.Ask | order.Short, order.Sell},
			sideCase{"SELL and ASK", order.Sell | order.Ask, order.Sell},
			sideCase{"SELL and SHORT", order.Sell | order.Short, order.Sell},
			sideCase{"BUY and SELL", order.Buy | order.Sell, order.UnknownSide},
			sideCase{"BID and ASK", order.Bid | order.Ask, order.UnknownSide},
			sideCase{"BUY and ASK", order.Buy | order.Ask, order.UnknownSide},
			sideCase{"ANY and BID", order.AnySide | order.Bid, order.UnknownSide},
			sideCase{"BID and CLOSE_POSITION", order.Bid | order.ClosePosition, order.UnknownSide},
		)
		for _, tc := range []struct {
			name        string
			a           asset.Item
			pair        currency.Pair
			orderType   order.Type
			marginType  margin.Type
			timeInForce order.TimeInForce
			websocket   bool
		}{
			{name: "spot", a: asset.Spot},
			{name: "spot of a pair", a: asset.Spot, pair: currency.NewBTCUSD()},
			{name: "spot limit orders", a: asset.Spot, orderType: order.Limit},
			{name: "futures", a: asset.Futures},
			{name: "coinmarginedfutures", a: asset.CoinMarginedFutures},
			{name: "coinmarginedfutures of a pair", a: asset.CoinMarginedFutures, pair: testCoinPerpetual},
			{name: "coinmarginedfutures over the websocket", a: asset.CoinMarginedFutures, pair: testCoinPerpetual, websocket: true},
			{name: "usdcmarginedfutures", a: asset.USDCMarginedFutures},
			{name: "usdcmarginedfutures of a pair", a: asset.USDCMarginedFutures, pair: testUSDCPerpetual},
			{name: "usdcmarginedfutures of any type", a: asset.USDCMarginedFutures, pair: testUSDCPerpetual, orderType: order.AnyType},
			{name: "usdcmarginedfutures limit orders", a: asset.USDCMarginedFutures, pair: testUSDCPerpetual, orderType: order.Limit},
			{name: "usdcmarginedfutures isolated post only orders", a: asset.USDCMarginedFutures, pair: testUSDCPerpetual, marginType: margin.Isolated, timeInForce: order.PostOnly},
			{name: "usdcmarginedfutures over the websocket", a: asset.USDCMarginedFutures, pair: testUSDCPerpetual, websocket: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				for _, sc := range sides {
					t.Run(sc.name, func(t *testing.T) {
						t.Parallel()
						given := order.Cancel{AssetType: tc.a, Pair: tc.pair, Type: tc.orderType, MarginType: tc.marginType, TimeInForce: tc.timeInForce, Side: sc.side}
						c := given
						during := func() {
							assert.Equalf(t, given, c, "CancelAllOrders should leave the %s side's %s request as given while it cancels", sc.name, tc.name)
						}
						ids := sideListingIDs[tc.a]
						var expIDs, cancels []string
						expStatus := make(map[string]string)
						for i := range ids {
							o := sideListing[i]
							if o.side != sc.matches || (tc.orderType == order.Limit && o.scaled) ||
								(tc.marginType == margin.Isolated && !o.isolated) || (tc.timeInForce == order.PostOnly && !o.postOnly) {
								continue
							}
							expIDs = append(expIDs, ids[i])
							switch {
							case isAdvancedTradeAsset(tc.a):
								expStatus[ids[i]] = order.PendingCancel.String()
							case o.partlyFilled:
								expStatus[ids[i]] = order.PartiallyFilledCancelled.String()
							default:
								expStatus[ids[i]] = order.Cancelled.String()
							}
							if isDerivativesAsset(tc.a) {
								cancels = append(cancels, `private/cancel {"order_id":"`+ids[i]+`"`+flagIfTrue("isolated", o.isolated)+`}`)
							}
						}
						var mu sync.Mutex
						var batches [][]string
						var ex *Exchange
						var sent func() []receivedJSONRPC
						var venue *derivativesVenue
						if isAdvancedTradeAsset(tc.a) {
							open := sideListingAdvancedTradeOrders(tc.a, OrderStatusOpen, false)
							ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
								during()
								var body string
								switch r.URL.Path {
								case "/api/v3/brokerage/orders/historical/batch":
									body = sideListingPage(t, r, open)
								case "/api/v3/brokerage/orders/batch_cancel":
									var req CancelOrdersWireRequest
									if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req), "the request should decode") {
										return
									}
									mu.Lock()
									batches = append(batches, req.OrderIDs)
									mu.Unlock()
									results := make([]string, len(req.OrderIDs))
									for i, id := range req.OrderIDs {
										results[i] = `{"success":true,"failure_reason":"UNKNOWN_CANCEL_FAILURE_REASON","order_id":"` + id + `"}`
									}
									body = `{"results":[` + strings.Join(results, ",") + `]}`
								default:
									assert.Failf(t, "CancelAllOrders should list and cancel the asset's orders", "requested %s", r.URL.Path)
									http.NotFound(w, r)
									return
								}
								_, err := w.Write([]byte(body))
								assert.NoError(t, err, "writing the response should not error")
							}))
						} else {
							answer := sideListingGateway(t, tc.a, false, during)
							if tc.websocket {
								ex, venue = newSideListingGatewayExchange(t, answer, true)
							} else {
								ex, sent = newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
									body, handled := answer(req.Method, req.Params)
									assert.Truef(t, handled, "CancelAllOrders should only list and cancel orders, not send %s", req.Method)
									return body
								})
							}
						}
						resp, err := ex.CancelAllOrders(t.Context(), &c)
						require.NoErrorf(t, err, "CancelAllOrders must not error for the %s side's %s orders", sc.name, tc.name)
						assert.Equalf(t, expStatus, resp.Status, "CancelAllOrders should report each of the %s side's %s orders cancelled alone", sc.name, tc.name)
						assert.Equalf(t, given, c, "CancelAllOrders should leave the %s side's %s request as given", sc.name, tc.name)
						switch {
						case isAdvancedTradeAsset(tc.a):
							var exp [][]string
							if len(expIDs) != 0 {
								exp = [][]string{expIDs}
							}
							mu.Lock()
							defer mu.Unlock()
							assert.Equalf(t, exp, batches, "CancelAllOrders should cancel the %s side's %s orders alone in one batch", sc.name, tc.name)
						case tc.websocket:
							var got []string
							for _, req := range venue.requestsFor("private/cancel") {
								got = append(got, req.Method+" "+string(req.Params))
							}
							assert.Equalf(t, cancels, got, "CancelAllOrders should cancel the %s side's %s orders alone over the websocket, one at a time in their scopes", sc.name, tc.name)
						default:
							var got []string
							for _, req := range sent() {
								if req.Method == "private/cancel" {
									got = append(got, req.Method+" "+string(req.Params))
								}
							}
							assert.Equalf(t, cancels, got, "CancelAllOrders should cancel the %s side's %s orders alone, one at a time in their scopes", sc.name, tc.name)
						}
					})
				}
			})
		}
	})
	t.Run("cancels the orders of a side from a book of one side", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			a    asset.Item
			pair currency.Pair
			// listed are the indices in the asset's side listing of the orders the book holds
			listed []int
		}{
			{"spot sells", asset.Spot, currency.EMPTYPAIR, []int{0, 4}},
			{"spot buys", asset.Spot, currency.EMPTYPAIR, []int{1, 2}},
			{"usdcmarginedfutures sells", asset.USDCMarginedFutures, testUSDCPerpetual, []int{0, 4}},
			{"usdcmarginedfutures buys", asset.USDCMarginedFutures, testUSDCPerpetual, []int{1, 2}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ids := sideListingIDs[tc.a]
				for _, side := range []order.Side{order.Buy, order.Bid, order.Long} {
					t.Run(side.String(), func(t *testing.T) {
						t.Parallel()
						var exp []string
						for _, i := range tc.listed {
							if sideListing[i].side == order.Buy {
								exp = append(exp, ids[i])
							}
						}
						var mu sync.Mutex
						var cancelled []string
						var ex *Exchange
						if isAdvancedTradeAsset(tc.a) {
							all := sideListingAdvancedTradeOrders(tc.a, OrderStatusOpen, false)
							var open []string
							for _, i := range tc.listed {
								open = append(open, all[i])
							}
							ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
								body := sideListingPage(t, r, open)
								if r.URL.Path == "/api/v3/brokerage/orders/batch_cancel" {
									var req CancelOrdersWireRequest
									if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req), "the request should decode") {
										return
									}
									mu.Lock()
									cancelled = append(cancelled, req.OrderIDs...)
									mu.Unlock()
									results := make([]string, len(req.OrderIDs))
									for i, id := range req.OrderIDs {
										results[i] = `{"success":true,"failure_reason":"UNKNOWN_CANCEL_FAILURE_REASON","order_id":"` + id + `"}`
									}
									body = `{"results":[` + strings.Join(results, ",") + `]}`
								}
								_, err := w.Write([]byte(body))
								assert.NoError(t, err, "writing the response should not error")
							}))
						} else {
							all := sideListingGatewayOrders(tc.a, "open")
							var open []string
							for _, i := range tc.listed {
								open = append(open, all[i])
							}
							answer := sideListingGateway(t, tc.a, false, func() {})
							ex, _ = newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
								if req.Method == "private/get_open_orders" {
									return `{"jsonrpc":"2.0","result":[` + strings.Join(open, ",") + `]}`
								}
								if req.Method == "private/cancel" {
									var params struct {
										OrderID string `json:"order_id"`
									}
									assert.NoError(t, json.Unmarshal(req.Params, &params), "the cancel params should decode")
									mu.Lock()
									cancelled = append(cancelled, params.OrderID)
									mu.Unlock()
								}
								body, handled := answer(req.Method, req.Params)
								assert.Truef(t, handled, "CancelAllOrders should only list and cancel orders, not send %s", req.Method)
								return body
							})
						}
						resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: tc.a, Pair: tc.pair, Side: side})
						require.NoErrorf(t, err, "CancelAllOrders must not error for the %s orders of a book of %s", side, tc.name)
						assert.Lenf(t, resp.Status, len(exp), "CancelAllOrders should report each %s order of a book of %s", side, tc.name)
						mu.Lock()
						defer mu.Unlock()
						assert.Equalf(t, exp, cancelled, "CancelAllOrders should cancel the %s orders of a book of %s alone", side, tc.name)
					})
				}
			})
		}
	})
	t.Run("reports a gateway order of a side whose cancel is refused", func(t *testing.T) {
		t.Parallel()
		ids := sideListingIDs[asset.USDCMarginedFutures]
		answer := sideListingGateway(t, asset.USDCMarginedFutures, false, func() {})
		ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
			if req.Method == "private/cancel" && strings.Contains(string(req.Params), `"`+ids[1]+`"`) {
				return `{"jsonrpc":"2.0","error":{"code":11044,"message":"not_open_order"}}`
			}
			body, handled := answer(req.Method, req.Params)
			assert.Truef(t, handled, "CancelAllOrders should only list and cancel orders, not send %s", req.Method)
			return body
		})
		resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.USDCMarginedFutures, Pair: testUSDCPerpetual, Side: order.Bid})
		require.NoError(t, err, "CancelAllOrders must not error when one order's cancel is refused")
		require.Len(t, resp.Status, 3, "CancelAllOrders must report each buy")
		assert.Contains(t, resp.Status[ids[1]], "not_open_order", "CancelAllOrders should report the gateway's refusal of the first buy")
		assert.Equal(t, order.Cancelled.String(), resp.Status[ids[2]], "CancelAllOrders should report the second buy cancelled")
		assert.Equal(t, order.Cancelled.String(), resp.Status[ids[3]], "CancelAllOrders should report the third buy cancelled")
		assert.Equal(t, []string{
			`private/get_open_orders {"kind":"future","include_isolated":true}`,
			`private/cancel {"order_id":"` + ids[1] + `"}`,
			`private/cancel {"order_id":"` + ids[2] + `","isolated":true}`,
			`private/cancel {"order_id":"` + ids[3] + `","isolated":true}`,
		}, describedRequests(sent()), "CancelAllOrders should cancel the buys one at a time and nothing more")
	})
	t.Run("cancels the Advanced Trade orders it lists in batches of up to 100", func(t *testing.T) {
		t.Parallel()
		listedIDs := func(n int) []string {
			ids := make([]string, n)
			for i := range ids {
				ids[i] = "order-" + strconv.Itoa(i)
			}
			return ids
		}
		pending := func(batches ...[]string) map[string]string {
			statuses := make(map[string]string)
			for _, id := range slices.Concat(batches...) {
				statuses[id] = order.PendingCancel.String()
			}
			return statuses
		}
		submitted := func(id string) string {
			return `{"success":true,"failure_reason":"UNKNOWN_CANCEL_FAILURE_REASON","order_id":"` + id + `"}`
		}
		refusedFor := func(reason string) func(string) string {
			return func(id string) string {
				return `{"success":false,"failure_reason":"` + reason + `","order_id":"` + id + `"}`
			}
		}
		refusal := func(id, reason string) string {
			return (&CancelOrderResult{FailureReason: reason, OrderID: id}).Err().Error()
		}
		ids := listedIDs(301)
		// The first answer refuses order-5 and leaves order-7 out, which the next batch still follows
		partlyAnswered := pending(ids[:100], ids[100:101])
		partlyAnswered["order-5"] = refusal("order-5", CancelFailureReasonOrderFullyFilled)
		delete(partlyAnswered, "order-7")
		partlyAnsweredThenRefused := maps.Clone(partlyAnswered)
		delete(partlyAnsweredThenRefused, "order-100")
		allRefusedFirst := pending(ids[100:101])
		for _, id := range ids[:100] {
			allRefusedFirst[id] = refusal(id, CancelFailureReasonOrderFullyFilled)
		}
		// The first and second answers to each order listed again, nil leaving it out
		beingReplaced, fullyFilled := refusedFor(CancelFailureReasonOrderBeingReplaced), refusedFor(CancelFailureReasonOrderFullyFilled)
		relisted := map[string][2]func(string) string{
			"order-91": {submitted, submitted},
			"order-92": {submitted, fullyFilled},
			"order-93": {submitted, nil},
			"order-94": {beingReplaced, submitted},
			"order-95": {beingReplaced, fullyFilled},
			"order-96": {beingReplaced, nil},
			"order-97": {nil, submitted},
			"order-98": {nil, fullyFilled},
			"order-99": {nil, nil},
		}
		// An order keeps a cancel that went through, or else its last refusal
		relistedStatuses := pending(ids[:95], ids[97:98])
		relistedStatuses["order-95"] = refusal("order-95", CancelFailureReasonOrderFullyFilled)
		relistedStatuses["order-96"] = refusal("order-96", CancelFailureReasonOrderBeingReplaced)
		relistedStatuses["order-98"] = refusal("order-98", CancelFailureReasonOrderFullyFilled)
		for _, tc := range []struct {
			name      string
			futures   bool
			listed    []string
			products  []string
			refused   int
			null      int
			relisted  map[string][2]func(string) string
			partly    bool
			empty     bool
			refuseAll int
			attempts  [][]string
			statuses  map[string]string
		}{
			{name: "no listed orders", statuses: map[string]string{}},
			{name: "100 listed orders", listed: ids[:100], attempts: [][]string{ids[:100]}, statuses: pending(ids[:100])},
			{name: "150 listed orders", listed: ids[:150], attempts: [][]string{ids[:100], ids[100:150]}, statuses: pending(ids[:150])},
			{name: "200 listed orders", listed: ids[:200], attempts: [][]string{ids[:100], ids[100:200]}, statuses: pending(ids[:200])},
			{name: "201 listed orders", listed: ids[:201], attempts: [][]string{ids[:100], ids[100:200], ids[200:201]}, statuses: pending(ids[:201])},
			{name: "101 listed futures orders", futures: true, listed: ids[:101], attempts: [][]string{ids[:100], ids[100:101]}, statuses: pending(ids[:101])},
			{name: "orders of several pairs", listed: ids[:3], products: []string{"ETH-USD", "BTC-USD", "ETH-USD"}, attempts: [][]string{ids[:3]}, statuses: pending(ids[:3])},
			{name: "101 listed orders, the first answer refusing one and leaving one out", listed: ids[:101], partly: true, attempts: [][]string{ids[:100], ids[100:101]}, statuses: partlyAnswered},
			{name: "101 listed orders, the first answer empty", listed: ids[:101], empty: true, attempts: [][]string{ids[:100], ids[100:101]}, statuses: pending(ids[100:101])},
			{name: "101 listed orders, the first answer refusing every order", listed: ids[:101], refuseAll: 1, attempts: [][]string{ids[:100], ids[100:101]}, statuses: allRefusedFirst},
			{name: "109 listed orders, nine listed again and answered in every pairing of submitted, refused and left out", listed: append(slices.Clone(ids[:100]), ids[91:100]...), relisted: relisted, attempts: [][]string{ids[:100], ids[91:100]}, statuses: relistedStatuses},
			// A cancel request that fails ends the cancellation, so the orders after it stay unsent and unreported
			{name: "201 listed orders, the first batch refused", listed: ids[:201], refused: 1, attempts: [][]string{ids[:100]}, statuses: map[string]string{}},
			{name: "201 listed orders, the second batch refused", listed: ids[:201], refused: 2, attempts: [][]string{ids[:100], ids[100:200]}, statuses: pending(ids[:100])},
			{name: "200 listed orders, the last batch refused", listed: ids[:200], refused: 2, attempts: [][]string{ids[:100], ids[100:200]}, statuses: pending(ids[:100])},
			{name: "101 listed orders, the first answer refusing one and leaving one out, the second batch refused", listed: ids[:101], partly: true, refused: 2, attempts: [][]string{ids[:100], ids[100:101]}, statuses: partlyAnsweredThenRefused},
			{name: "301 listed orders, the third batch refused", listed: ids[:301], refused: 3, attempts: [][]string{ids[:100], ids[100:200], ids[200:300]}, statuses: pending(ids[:200])},
			{name: "201 listed orders, the second answer null", listed: ids[:201], null: 2, attempts: [][]string{ids[:100], ids[100:200]}, statuses: pending(ids[:100])},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				productType, product := ProductTypeSpot, "BTC-USD"
				if tc.futures {
					productType, product = ProductTypeFuture, "BIP-20DEC30-CDE"
				}
				listed := make([]string, len(tc.listed))
				for i, id := range tc.listed {
					p := product
					if tc.products != nil {
						p = tc.products[i]
					}
					// A partly filled order is still open, and cancelled with the others
					filled := "0"
					if id == "order-3" {
						filled = "0.25"
					}
					listed[i] = `{"order_id":"` + id + `","product_id":"` + p + `","product_type":"` + productType + `","side":"BUY","status":"OPEN","order_type":"` + OrderTypeLimit + `","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"` + filled + `","order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"80000"}}}`
				}
				var mu sync.Mutex
				var attempts [][]string
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body string
					switch r.URL.Path {
					case "/api/v3/brokerage/orders/historical/batch":
						body = `{"orders":[],"has_next":false,"cursor":""}`
						if r.URL.Query().Get("order_status") == OrderStatusOpen && (r.URL.Query().Get("product_type") == ProductTypeFuture) == tc.futures {
							body = `{"orders":[` + strings.Join(listed, ",") + `],"has_next":false,"cursor":""}`
						}
					case "/api/v3/brokerage/orders/batch_cancel":
						var req CancelOrdersWireRequest
						if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req), "the request should decode") {
							return
						}
						mu.Lock()
						attempts = append(attempts, req.OrderIDs)
						attempt := len(attempts)
						mu.Unlock()
						if attempt == tc.refused {
							http.Error(w, `{"error":"UNAVAILABLE","message":"try again"}`, http.StatusServiceUnavailable)
							return
						}
						var results []string
						for _, id := range req.OrderIDs {
							if tc.empty && attempt == 1 {
								break
							}
							if answers, ok := tc.relisted[id]; ok && attempt <= len(answers) {
								if answer := answers[attempt-1]; answer != nil {
									results = append(results, answer(id))
								}
								continue
							}
							switch {
							case attempt == tc.refuseAll:
								results = append(results, `{"success":false,"failure_reason":"ORDER_IS_FULLY_FILLED","order_id":"`+id+`"}`)
							case tc.partly && id == "order-5":
								results = append(results, `{"success":false,"failure_reason":"ORDER_IS_FULLY_FILLED","order_id":"order-5"}`)
							case tc.partly && id == "order-7":
							default:
								results = append(results, submitted(id))
							}
						}
						body = `{"results":[` + strings.Join(results, ",") + `]}`
						if attempt == tc.null {
							body = "null"
						}
					default:
						assert.Failf(t, "CancelAllOrders should only list and cancel orders", "requested %s", r.URL.Path)
						http.NotFound(w, r)
						return
					}
					_, err := w.Write([]byte(body))
					assert.NoError(t, err, "writing the response should not error")
				}))
				a := asset.Spot
				if tc.futures {
					a = asset.Futures
				}
				resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: a})
				switch {
				case tc.refused != 0:
					assert.ErrorIsf(t, err, request.ErrAuthRequestFailed, "CancelAllOrders should return the refusal of a batch Coinbase did not answer, with %s", tc.name)
					assert.ErrorContainsf(t, err, "try again", "CancelAllOrders should return Coinbase's message with the refusal, with %s", tc.name)
				case tc.null != 0:
					assert.ErrorIsf(t, err, common.ErrNoResponse, "CancelAllOrders should return the lack of an answer to a batch, with %s", tc.name)
				default:
					assert.NoErrorf(t, err, "CancelAllOrders should not error with %s", tc.name)
				}
				mu.Lock()
				defer mu.Unlock()
				assert.Equalf(t, tc.attempts, attempts, "CancelAllOrders should send the listed orders in batches of up to 100, in order, with %s", tc.name)
				assert.Lenf(t, resp.Status, len(tc.statuses), "CancelAllOrders should report no order but those of the batches Coinbase answered, with %s", tc.name)
				for id, status := range tc.statuses {
					assert.Equalf(t, status, resp.Status[id], "CancelAllOrders should report order %s as Coinbase answered it, with %s", id, tc.name)
				}
			})
		}
	})
	t.Run("returns the Advanced Trade listing's refusal", func(t *testing.T) {
		t.Parallel()
		var cancels atomic.Int32
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v3/brokerage/orders/historical/batch":
				http.Error(w, `{"error":"UNAVAILABLE","message":"try again"}`, http.StatusServiceUnavailable)
			case "/api/v3/brokerage/orders/batch_cancel":
				cancels.Add(1)
				_, err := w.Write([]byte(`{"results":[]}`))
				assert.NoError(t, err, "writing the response should not error")
			default:
				assert.Failf(t, "CancelAllOrders should only list and cancel orders", "requested %s", r.URL.Path)
				http.NotFound(w, r)
			}
		}))
		resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot})
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "CancelAllOrders should return the listing's refusal")
		assert.Empty(t, resp.Status, "CancelAllOrders should report no order cancelled")
		assert.Zero(t, cancels.Load(), "CancelAllOrders should send no cancellation after a failed listing")
	})
	t.Run("returns the gateway's refusal", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			cancel order.Cancel
			refuse string
		}{
			{"listing for one at a time cancels", order.Cancel{Pair: testUSDCPerpetual, Side: order.Sell}, "private/get_open_orders"},
			{"listing for an asset-wide cancel", order.Cancel{}, "private/get_open_orders"},
			{"instrument cancel", order.Cancel{Pair: testUSDCPerpetual}, "private/cancel_all_by_instrument"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
					switch req.Method {
					case tc.refuse:
						return `{"jsonrpc":"2.0","error":{"code":10028,"message":"too_many_requests"}}`
					case "private/get_open_orders":
						return `{"jsonrpc":"2.0","result":` + testWrapperDerivativesOpenOrders + `}`
					case "private/cancel":
						return `{"jsonrpc":"2.0","result":{"order_id":"USDC-2","order_state":"cancelled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":90000,"amount":0.001}}`
					case "private/cancel_all_by_instrument":
						return `{"jsonrpc":"2.0","result":[{"currency":"USDC","instrument_name":"BTC_USDC-PERPETUAL","type":"all","result":[{"order_id":"USDC-1","order_state":"cancelled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.001}]}]}`
					}
					assert.Failf(t, "CancelAllOrders should list and cancel orders", "sent %s", req.Method)
					return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
				})
				c := tc.cancel
				c.AssetType = asset.USDCMarginedFutures
				resp, err := ex.CancelAllOrders(t.Context(), &c)
				var derivativesErr *DerivativesError
				require.ErrorAsf(t, err, &derivativesErr, "CancelAllOrders must return the gateway's refusal of the %s", tc.name)
				assert.Equalf(t, int64(10028), derivativesErr.Code, "CancelAllOrders should return the gateway's refusal of the %s", tc.name)
				assert.Emptyf(t, resp.Status, "CancelAllOrders should report no order cancelled after the gateway refused the %s", tc.name)
				requests := sent()
				methods := make([]string, len(requests))
				for i, req := range requests {
					methods[i] = req.Method
				}
				assert.Equalf(t, []string{tc.refuse}, methods, "CancelAllOrders should send nothing after the gateway refused the %s", tc.name)
			})
		}
	})
	t.Run("cancels each instrument holding an open order for an asset-wide request", func(t *testing.T) {
		t.Parallel()
		// The gateway's stop orders are stop limit and stop market orders, which every instrument here holds
		const solStop = `{"order_id":"USDC-16","order_state":"untriggered","order_type":"stop_market","time_in_force":"good_til_cancelled","instrument_name":"SOL_USDC-PERPETUAL","direction":"sell","price":"market_price","trigger":"mark_price","trigger_price":90,"amount":1,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000}`
		for _, tc := range []struct {
			name       string
			orderType  order.Type
			cancelType string
			open       string
			cancelled  map[string][]string
		}{
			{"all orders", order.UnknownType, DerivativesCancelOrderTypeAll, testWrapperDerivativesOpenOrders, map[string][]string{
				"BTC_USDC-PERPETUAL": {"USDC-1", "USDC-2", "USDC-3", "USDC-4", "USDC-5"},
				"SOL_USDC-PERPETUAL": {"USDC-6"},
			}},
			{"stop orders", order.Stop, DerivativesCancelOrderTypeStop, strings.TrimSuffix(testWrapperDerivativesOpenOrders, `]`) + `,` + solStop + `]`, map[string][]string{
				"BTC_USDC-PERPETUAL": {"USDC-3", "USDC-4"},
				"SOL_USDC-PERPETUAL": {"USDC-16"},
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
					switch req.Method {
					case "private/get_open_orders":
						return `{"jsonrpc":"2.0","result":` + tc.open + `}`
					case "private/cancel_all_by_instrument":
						var params DerivativesCancelAllByInstrumentRequest
						assert.NoError(t, json.Unmarshal(req.Params, &params), "the cancel params should decode")
						orders := make([]string, len(tc.cancelled[params.InstrumentName]))
						for i, id := range tc.cancelled[params.InstrumentName] {
							orders[i] = `{"order_id":"` + id + `","order_state":"cancelled","instrument_name":"` + params.InstrumentName + `"}`
						}
						return `{"jsonrpc":"2.0","result":[{"currency":"USDC","instrument_name":"` + params.InstrumentName + `","type":"` + params.Type + `","result":[` + strings.Join(orders, ",") + `]}]}`
					}
					assert.Failf(t, "CancelAllOrders should list the open orders and cancel each instrument's", "sent %s %s", req.Method, req.Params)
					return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
				})
				resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.USDCMarginedFutures, Type: tc.orderType})
				require.NoErrorf(t, err, "CancelAllOrders must not error for %s", tc.name)
				exp := []string{`private/get_open_orders {"kind":"future","include_isolated":true}`}
				statuses := make(map[string]string)
				for instrument, ids := range tc.cancelled {
					exp = append(exp, `private/cancel_all_by_instrument {"instrument_name":"`+instrument+`","type":"`+tc.cancelType+`","detailed":true,"include_isolated":true}`)
					for _, id := range ids {
						statuses[id] = order.Cancelled.String()
					}
				}
				requests := sent()
				methods := make([]string, len(requests))
				for i, req := range requests {
					methods[i] = req.Method + " " + string(req.Params)
				}
				assert.ElementsMatchf(t, exp, methods, "CancelAllOrders should list the open orders and cancel each instrument holding them once, for %s", tc.name)
				assert.Equalf(t, statuses, resp.Status, "CancelAllOrders should report each order the gateway cancelled, for %s", tc.name)
			})
		}
	})
	t.Run("reports a state it has no name for as the gateway sent it", func(t *testing.T) {
		t.Parallel()
		ex, _ := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
			if !assert.Equal(t, "private/cancel_all_by_instrument", req.Method, "CancelAllOrders should cancel the instrument's orders together") {
				return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
			}
			// lost is an order state this package does not recognise
			return `{"jsonrpc":"2.0","result":[{"currency":"USDC","instrument_name":"BTC_USDC-PERPETUAL","type":"all","result":[` +
				`{"order_id":"USDC-1","order_state":"cancelled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.001},` +
				`{"order_id":"USDC-2","order_state":"lost","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":90000,"amount":0.001}]}]}`
		})
		resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.USDCMarginedFutures, Pair: testUSDCPerpetual})
		require.NoError(t, err, "CancelAllOrders must not error")
		assert.Equal(t, map[string]string{"USDC-1": order.Cancelled.String(), "USDC-2": "lost"}, resp.Status, "CancelAllOrders should report a state it has no name for as the gateway sent it")
	})
	t.Run("returns a later instrument's refusal with the orders cancelled before it", func(t *testing.T) {
		t.Parallel()
		cancelledIDs := []string{"USDC-1", "USDC-2", "USDC-3", "USDC-4", "USDC-5"}
		ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
			switch req.Method {
			case "private/get_open_orders":
				return `{"jsonrpc":"2.0","result":` + testWrapperDerivativesOpenOrders + `}`
			case "private/cancel_all_by_instrument":
				if strings.Contains(string(req.Params), `"instrument_name":"SOL_USDC-PERPETUAL"`) {
					return `{"jsonrpc":"2.0","error":{"code":10028,"message":"too_many_requests"}}`
				}
				orders := make([]string, len(cancelledIDs))
				for i, id := range cancelledIDs {
					orders[i] = `{"order_id":"` + id + `","order_state":"cancelled","instrument_name":"BTC_USDC-PERPETUAL"}`
				}
				return `{"jsonrpc":"2.0","result":[{"currency":"USDC","instrument_name":"BTC_USDC-PERPETUAL","type":"all","result":[` + strings.Join(orders, ",") + `]}]}`
			}
			assert.Failf(t, "CancelAllOrders should list the open orders and cancel each instrument's", "sent %s %s", req.Method, req.Params)
			return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
		})
		resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.USDCMarginedFutures})
		var derivativesErr *DerivativesError
		require.ErrorAs(t, err, &derivativesErr, "CancelAllOrders must return the later instrument's refusal")
		assert.Equal(t, int64(10028), derivativesErr.Code, "CancelAllOrders should return the later instrument's refusal")
		statuses := make(map[string]string, len(cancelledIDs))
		for _, id := range cancelledIDs {
			statuses[id] = order.Cancelled.String()
		}
		assert.Equal(t, statuses, resp.Status, "CancelAllOrders should report the orders the earlier instrument's cancel cancelled")
		requests := sent()
		methods := make([]string, len(requests))
		for i, req := range requests {
			methods[i] = req.Method + " " + string(req.Params)
		}
		assert.Equal(t, []string{
			`private/get_open_orders {"kind":"future","include_isolated":true}`,
			`private/cancel_all_by_instrument {"instrument_name":"BTC_USDC-PERPETUAL","type":"all","detailed":true,"include_isolated":true}`,
			`private/cancel_all_by_instrument {"instrument_name":"SOL_USDC-PERPETUAL","type":"all","detailed":true,"include_isolated":true}`,
		}, methods, "CancelAllOrders should cancel the earlier instrument's orders before the later instrument refuses")
	})
}

func TestPairsFor(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		pair currency.Pair
		exp  currency.Pairs
	}{
		"a pair":        {testUSDCPerpetual, currency.Pairs{testUSDCPerpetual}},
		"an empty pair": {currency.EMPTYPAIR, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, pairsFor(tc.pair), "pairsFor should select the pairs of %s", name)
		})
	}
}

func TestAnyTypeFor(t *testing.T) {
	t.Parallel()
	for orderType, exp := range map[order.Type]order.Type{order.UnknownType: order.AnyType, order.AnyType: order.AnyType, order.Limit: order.Limit} {
		t.Run(orderType.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, anyTypeFor(orderType), "anyTypeFor should return the type a request for %s filters by", orderType)
		})
	}
}

func TestAnySideFor(t *testing.T) {
	t.Parallel()
	for side, exp := range map[order.Side]order.Side{order.UnknownSide: order.AnySide, order.AnySide: order.AnySide, order.Sell: order.Sell} {
		t.Run(side.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, anySideFor(side), "anySideFor should return the side a request for %s filters by", side)
		})
	}
}

func TestDerivativesCancelType(t *testing.T) {
	t.Parallel()
	type cancelType struct {
		category string
		exact    bool
	}
	for orderType, exp := range map[order.Type]cancelType{
		order.AnyType:          {DerivativesCancelOrderTypeAll, true},
		order.UnknownType:      {DerivativesCancelOrderTypeAll, true},
		order.Limit:            {DerivativesCancelOrderTypeLimit, false},
		order.Market:           {DerivativesCancelOrderTypeLimit, false},
		order.Stop:             {DerivativesCancelOrderTypeStop, true},
		order.StopLimit:        {DerivativesCancelOrderTypeStop, false},
		order.StopMarket:       {DerivativesCancelOrderTypeStop, false},
		order.TakeProfit:       {DerivativesCancelOrderTypeTake, false},
		order.TakeProfitLimit:  {DerivativesCancelOrderTypeTake, false},
		order.TakeProfitMarket: {DerivativesCancelOrderTypeTake, false},
		order.TrailingStop:     {DerivativesCancelOrderTypeTrailingStop, true},
	} {
		t.Run(orderType.String(), func(t *testing.T) {
			t.Parallel()
			category, exact, err := derivativesCancelType(orderType)
			require.NoErrorf(t, err, "derivativesCancelType must not error for %s", orderType)
			assert.Equalf(t, exp, cancelType{category, exact}, "derivativesCancelType should convert %s", orderType)
		})
	}
	t.Run("an order type the gateway does not place", func(t *testing.T) {
		t.Parallel()
		_, _, err := derivativesCancelType(order.Bracket)
		assert.ErrorIs(t, err, order.ErrUnsupportedOrderType, "derivativesCancelType should refuse an order type the gateway does not place")
	})
}

func TestDerivativesCancelTypeMatches(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		cancel, orderType order.Type
		exp               bool
	}{
		{"limit for any type", order.AnyType, order.Limit, true},
		{"stop market for an unknown type", order.UnknownType, order.StopMarket, true},
		{"stop limit for stop", order.Stop, order.StopLimit, true},
		{"stop market for stop", order.Stop, order.StopMarket, true},
		{"take profit limit for stop", order.Stop, order.TakeProfitLimit, false},
		{"stop limit for stop limit", order.StopLimit, order.StopLimit, true},
		{"stop market for stop limit", order.StopLimit, order.StopMarket, false},
		{"limit for stop limit", order.StopLimit, order.Limit, false},
		{"take profit limit for take profit", order.TakeProfit, order.TakeProfitLimit, true},
		{"take profit market for take profit", order.TakeProfit, order.TakeProfitMarket, false},
		{"limit for take profit", order.TakeProfit, order.Limit, false},
		{"take profit limit for take profit limit", order.TakeProfitLimit, order.TakeProfitLimit, true},
		{"take profit market for take profit limit", order.TakeProfitLimit, order.TakeProfitMarket, false},
		{"take profit limit for take profit market", order.TakeProfitMarket, order.TakeProfitLimit, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, derivativesCancelTypeMatches(tc.cancel, tc.orderType), "derivativesCancelTypeMatches should report whether cancelling %s orders covers %s ones", tc.cancel, tc.orderType)
		})
	}
}

func TestGetOrderInfo(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	_, err := ex.GetOrderInfo(t.Context(), "", currency.NewBTCUSD(), asset.Spot)
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetOrderInfo must refuse an empty order ID")
	_, err = ex.GetOrderInfo(t.Context(), "1", currency.NewBTCUSD(), asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetOrderInfo must refuse an asset Coinbase does not trade")
	t.Run("returns a spot order", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
		if ex.HTTPRecording {
			t.Skip("the mock's order is not the account's, so a recording cannot look it up")
		}
		orderID := testSandboxBracketedOrderID
		if !mockTests {
			// liveTestOrderID is the order ID of a BTC-USD limit order of the account's; please supply your own for live
			// testing
			liveTestOrderID := ""
			if liveTestOrderID == "" {
				t.Skip("liveTestOrderID names no order of the account's to look up")
			}
			orderID = liveTestOrderID
		}
		got, err := ex.GetOrderInfo(t.Context(), orderID, currency.NewBTCUSD(), asset.Spot)
		require.NoError(t, err, "GetOrderInfo must not error")
		if mockTests {
			exp := &order.Detail{
				TimeInForce:          order.GoodTillCancel,
				Price:                99900.83,
				Amount:               0.05,
				AverageExecutedPrice: 99900.83,
				ExecutedAmount:       0.01,
				RemainingAmount:      0.04,
				Cost:                 999.0083,
				Fee:                  0.69930581,
				Exchange:             ex.Name,
				OrderID:              "c6981abf-a8b4-4209-b33f-2aa6ee8cd72f",
				ClientOrderID:        "originating_order",
				AccountID:            "eec99928-3d46-5b38-a1ca-122d0e5fb7f0",
				Type:                 order.Limit,
				Side:                 order.Buy,
				Status:               order.PartiallyFilled,
				AssetType:            asset.Spot,
				Date:                 time.Date(2024, 12, 11, 18, 36, 12, 323813000, time.UTC),
				Pair:                 currency.NewBTCUSD(),
				Trades: []order.TradeHistory{
					{Price: 70000.44, Amount: 0.00137199, Fee: 0.3841596147024, Exchange: ex.Name, TID: "d006d1e0-cf64-4cdf-8fe1-8441221cd96f", Type: order.Limit, Side: order.Buy, Timestamp: time.Date(2024, 6, 27, 20, 32, 6, 568973000, time.UTC), IsMaker: true, Total: 96.0399036756},
					{Price: 60000.44, Amount: 1, Fee: 480.00352, Exchange: ex.Name, TID: "0b639999-60d1-4b9c-bf2e-90b3b5f48dfd", Type: order.Limit, Side: order.Buy, Timestamp: time.Date(2024, 6, 18, 19, 59, 10, 102220957, time.UTC), Total: 60000.44},
					{Price: 61000.44, Amount: 1, Fee: 488.00352, Exchange: ex.Name, TID: "2a013f5a-f8e1-4f73-b15b-336fcf4d88d6", Type: order.Limit, Side: order.Buy, Timestamp: time.Date(2024, 6, 18, 19, 58, 42, 263681859, time.UTC), Total: 61000.44},
				},
			}
			assert.Equal(t, exp, got, "GetOrderInfo should return every field of the order")
		} else {
			exp := &order.Detail{Exchange: ex.Name, OrderID: orderID, Type: order.Limit, Pair: currency.NewBTCUSD(), AssetType: asset.Spot}
			assert.Equal(t, exp, &order.Detail{Exchange: got.Exchange, OrderID: got.OrderID, Type: got.Type, Pair: got.Pair, AssetType: got.AssetType}, "GetOrderInfo should return the limit order asked for")
			assert.NotEqual(t, order.UnknownSide, got.Side, "GetOrderInfo should return the order's side")
			assert.NotEqual(t, order.UnknownStatus, got.Status, "GetOrderInfo should return the order's status")
			assert.Positive(t, got.Price, "GetOrderInfo should return the order's limit price")
			assert.Positive(t, got.Amount, "GetOrderInfo should return the order's amount")
			assert.False(t, got.Date.IsZero(), "GetOrderInfo should return the order's creation time")
		}
		got, err = ex.GetOrderInfo(t.Context(), orderID, testETHUSD, asset.Futures)
		require.NoError(t, err, "GetOrderInfo must find an order by its ID, given another pair or asset")
		assert.Equal(t, currency.NewBTCUSD(), got.Pair, "GetOrderInfo should return the order with its own pair")
		assert.Equal(t, asset.Spot, got.AssetType, "GetOrderInfo should return the order with its own asset")
	})
	t.Run("returns a gateway order", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
		skipPrivateDerivativesWhileRecording(t, ex)
		orderID := testWrapperDerivativesOrderID
		if !mockTests {
			// liveTestOrderID is the order ID of a BTC_USDC-PERPETUAL limit order of the account's; please supply your
			// own for live testing
			liveTestOrderID := ""
			if liveTestOrderID == "" {
				t.Skip("liveTestOrderID names no order of the account's to look up")
			}
			orderID = liveTestOrderID
		}
		got, err := ex.GetOrderInfo(t.Context(), orderID, testUSDCPerpetual, asset.USDCMarginedFutures)
		require.NoError(t, err, "GetOrderInfo must not error")
		if mockTests {
			exp := &order.Detail{
				TimeInForce:          order.GoodTillCancel,
				Price:                50000,
				Amount:               0.001,
				AverageExecutedPrice: 118.94,
				RemainingAmount:      0.001,
				Fee:                  0.00036801,
				FeeAsset:             currency.USDC,
				Exchange:             ex.Name,
				OrderID:              testWrapperDerivativesOrderID,
				ClientOrderID:        "gct-wrapper-order",
				Type:                 order.Limit,
				Side:                 order.Buy,
				Status:               order.Open,
				AssetType:            asset.USDCMarginedFutures,
				Date:                 time.UnixMilli(1550219749176),
				LastUpdated:          time.UnixMilli(1550219810944),
				Pair:                 testUSDCPerpetual,
				MarginType:           margin.Multi,
				Trades: []order.TradeHistory{
					{Price: 203.8, Amount: 100, Fee: 0.00036801, Exchange: ex.Name, TID: "USDC-2000000001", Type: order.Limit, Side: order.Buy, Timestamp: time.UnixMilli(1590480712800), FeeAsset: "USDC"},
				},
			}
			assert.Equal(t, exp, got, "GetOrderInfo should return every field of the order")
		} else {
			exp := &order.Detail{Exchange: ex.Name, OrderID: orderID, Type: order.Limit, Pair: testUSDCPerpetual, AssetType: asset.USDCMarginedFutures}
			assert.Equal(t, exp, &order.Detail{Exchange: got.Exchange, OrderID: got.OrderID, Type: got.Type, Pair: got.Pair, AssetType: got.AssetType}, "GetOrderInfo should return the limit order asked for")
			assert.NotEqual(t, order.UnknownSide, got.Side, "GetOrderInfo should return the order's side")
			assert.NotEqual(t, order.UnknownStatus, got.Status, "GetOrderInfo should return the order's status")
			assert.Positive(t, got.Price, "GetOrderInfo should return the order's limit price")
			assert.Positive(t, got.Amount, "GetOrderInfo should return the order's amount")
			assert.False(t, got.Date.IsZero(), "GetOrderInfo should return the order's creation time")
		}
	})
	// market is the pair and asset an order has, or is looked up with
	type market struct {
		pair currency.Pair
		a    asset.Item
	}
	t.Run("refuses orders Coinbase does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
		spotEx, gatewayEx := ex, ex
		var spotSent func() []string
		var gatewaySent func() []receivedJSONRPC
		if mockTests {
			spotEx, spotSent = newUnknownOrderServerExchange(t)
			gatewayEx, gatewaySent = newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
				switch req.Method {
				case "private/get_subaccounts":
					return `{"jsonrpc":"2.0","result":[{"id":1000,"type":"main","isolated":null}]}`
				case "private/get_order_history_by_instrument":
					return `{"jsonrpc":"2.0","result":{"orders":[],"continuation":"none"}}`
				}
				return derivativesTradingOrderNotFound
			})
		}
		// An unset asset, or all, asks Advanced Trade alone, even with a gateway instrument's pair
		advancedTrade := []market{{currency.NewBTCUSD(), asset.Spot}, {testFuturesPair, asset.Futures}, {testUSDCPerpetual, asset.Empty}, {testUSDCPerpetual, asset.All}, {currency.EMPTYPAIR, asset.All}}
		for _, given := range advancedTrade {
			_, err := spotEx.GetOrderInfo(t.Context(), testUnknownOrderID, given.pair, given.a)
			assert.ErrorIsf(t, err, order.ErrOrderNotFound, "GetOrderInfo should report an order Advanced Trade does not know, given pair %q and asset %q", given.pair, given.a)
			assert.EqualErrorf(t, err, "order not found: authenticated request failed: NOT_FOUND: order with this orderID was not found", "GetOrderInfo should report Coinbase's refusal, given pair %q and asset %q", given.pair, given.a)
		}
		// The gateway's refusals give way to a search of the order history, which finds no order rather than refusing one
		_, err := gatewayEx.GetOrderInfo(t.Context(), derivativesTradingUnknownOrderID, testUSDCPerpetual, asset.USDCMarginedFutures)
		assert.ErrorIs(t, err, order.ErrOrderNotFound, "GetOrderInfo should report a gateway order the gateway does not know")
		_, refused := errors.AsType[*DerivativesError](err)
		assert.False(t, refused, "GetOrderInfo should report the history search finding no order rather than the gateway's refusals")
		if mockTests {
			assert.Equal(t, slices.Repeat([]string{"GET /api/v3/brokerage/orders/historical/" + testUnknownOrderID}, len(advancedTrade)), spotSent(), "GetOrderInfo should ask Advanced Trade for the order, and nothing else")
			exp := []string{
				`private/get_order_state {"order_id":"1"}`,
				`private/get_order_state {"order_id":"1","isolated":true}`,
				listSubaccounts,
				historyByInstrument("BTC_USDC-PERPETUAL", "", false),
				historyByInstrument("BTC_USDC-PERPETUAL", "", true),
			}
			assert.Equal(t, exp, describedRequests(gatewaySent()), "GetOrderInfo should look the gateway order up in each scope, then in the instrument's recent and historical order history")
		}
	})
	t.Run("returns an order with its own pair and asset, not those given", func(t *testing.T) {
		t.Parallel()
		if !mockTests || ex.HTTPRecording {
			t.Skip("the orders are the mock's, not the account's")
		}
		spot, usdcMargined := market{currency.NewBTCUSD(), asset.Spot}, market{testUSDCPerpetual, asset.USDCMarginedFutures}
		for _, tc := range []struct {
			name, orderID string
			own, given    market
		}{
			{"a spot order given another pair and US futures", testSandboxBracketedOrderID, spot, market{testFuturesPair, asset.Futures}},
			{"a spot order given another pair and all assets", testSandboxBracketedOrderID, spot, market{testETHUSD, asset.All}},
			{"a spot order given no pair or asset", testSandboxBracketedOrderID, spot, market{}},
			{"a USDC margined order given another USDC margined pair", testWrapperDerivativesOrderID, usdcMargined, market{testETHUSDCPerpetual, asset.USDCMarginedFutures}},
			{"a USDC margined order given a coin margined pair", testWrapperDerivativesOrderID, usdcMargined, market{testCoinPerpetual, asset.CoinMarginedFutures}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				exp, err := ex.GetOrderInfo(t.Context(), tc.orderID, tc.own.pair, tc.own.a)
				require.NoError(t, err, "GetOrderInfo must not error given the order's own pair and asset")
				got, err := ex.GetOrderInfo(t.Context(), tc.orderID, tc.given.pair, tc.given.a)
				require.NoError(t, err, "GetOrderInfo must find an order by its ID, given another pair or asset")
				assert.Equal(t, exp, got, "GetOrderInfo should return the same order given another pair or asset")
			})
		}
	})
	t.Run("leaves out a reversed fill", func(t *testing.T) {
		t.Parallel()
		const orderID = "eeeeeeee-ffff-0000-1111-555555555555"
		fill := func(tradeID, tradeType, size string) string {
			return `{"entry_id":"` + tradeID + tradeType + `","trade_id":"` + tradeID + `","order_id":"` + orderID + `","trade_time":"2026-10-18T00:00:00Z","trade_type":"` + tradeType +
				`","price":"80000","size":"` + size + `","commission":"0","product_id":"BTC-USD","liquidity_indicator":"TAKER","side":"BUY"}`
		}
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body string
			switch r.URL.Path {
			case "/api/v3/brokerage/orders/historical/" + orderID:
				body = `{"order":{"order_id":"` + orderID + `","product_id":"BTC-USD","product_type":"SPOT","side":"BUY","status":"OPEN","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0.25","order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"80000"}}}}`
			case "/api/v3/brokerage/orders/historical/fills":
				// The reversal is listed a page after the fill it undoes, and a correction beside its fill
				body = `{"fills":[` + fill("t1", FillTradeTypeFill, "0.5") + `,` + fill("t2", FillTradeTypeFill, "0.25") + `,` + fill("t2", FillTradeTypeCorrection, "0.25") + `],"cursor":"next"}`
				if r.URL.Query().Get("cursor") == "next" {
					body = `{"fills":[` + fill("t1", FillTradeTypeReversal, "0.5") + `],"cursor":""}`
				}
			default:
				assert.Failf(t, "GetOrderInfo should only read the order and its fills", "requested %s", r.URL.Path)
				http.NotFound(w, r)
				return
			}
			_, err := w.Write([]byte(body))
			assert.NoError(t, err, "writing the response should not error")
		}))
		d, err := ex.GetOrderInfo(t.Context(), orderID, currency.NewBTCUSD(), asset.Spot)
		require.NoError(t, err, "GetOrderInfo must not error")
		require.Len(t, d.Trades, 1, "GetOrderInfo must leave out a reversed fill and the adjusted fills")
		assert.Equal(t, "t2", d.Trades[0].TID, "GetOrderInfo should keep the fill no reversal undoes")
		assert.Equal(t, 0.25, d.Trades[0].Amount, "GetOrderInfo should report the fill's own size")
	})
	t.Run("totals spot fills and values US futures fills' contracts at their contract size", func(t *testing.T) {
		t.Parallel()
		const spotOrderID = "37f17b89-cd9e-41eb-9187-2df6aa72f895"
		spotPrice, spotSize := 70000.44, 0.00137199
		// A futures fill is of contracts, each 0.01 BTC, priced per BTC
		futureFill := func(orderID, entryID, tradeID, productID, price, size, liquidity, side string) string {
			return `{"entry_id":"` + entryID + `","trade_id":"` + tradeID + `","order_id":"` + orderID + `","trade_time":"2026-10-18T00:00:00Z","trade_type":"FILL","price":"` + price + `","size":"` + size +
				`","commission":"0.2","product_id":"` + productID + `","liquidity_indicator":"` + liquidity + `","size_in_quote":false,"side":"` + side + `"}`
		}
		// The product lists its base increment, one contract, beside its contract size, as Coinbase lists them
		const btcContract = `{"product_type":"FUTURE","base_increment":"1","quote_increment":"0.01","future_product_details":{"contract_size":"0.01"}}`
		tradeTime := time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)
		// A filled order of 3 contracts, filled at two prices
		const perpetualOrderID = "ffffffff-0000-1111-2222-666666666666"
		perpetualOrder := `{"order_id":"` + perpetualOrderID + `","product_id":"BIP-20DEC30-CDE","product_type":"FUTURE","side":"BUY","status":"FILLED","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"3","average_filled_price":"80003.33333333","filled_value":"2400.1","total_fees":"0.4","order_configuration":{"limit_limit_gtc":{"base_size":"3","limit_price":"80010"}}}`
		perpetualFills := []string{
			futureFill(perpetualOrderID, "e1", "t1", "BIP-20DEC30-CDE", "80000", "2", LiquidityIndicatorTaker, "BUY"),
			futureFill(perpetualOrderID, "e2", "t2", "BIP-20DEC30-CDE", "80010", "1", LiquidityIndicatorMaker, "BUY"),
		}
		perpetualTrades := []order.TradeHistory{
			{Price: 80000, Amount: 2, Fee: 0.2, TID: "t1", Type: order.Limit, Side: order.Buy, Timestamp: tradeTime, Total: 80000 * 2 * 0.01},
			{Price: 80010, Amount: 1, Fee: 0.2, TID: "t2", Type: order.Limit, Side: order.Buy, Timestamp: tradeTime, IsMaker: true, Total: 80010 * 1 * 0.01},
		}
		unsizedPerpetualTrades := slices.Clone(perpetualTrades)
		for i := range unsizedPerpetualTrades {
			unsizedPerpetualTrades[i].Total = 0
		}
		// A filled order of 2 contracts, for the products that give no contract size
		const unsizedOrderID = "ffffffff-0000-1111-2222-aaaaaaaaaaaa"
		unsizedOrder := `{"order_id":"` + unsizedOrderID + `","product_id":"BIP-20DEC30-CDE","product_type":"FUTURE","side":"BUY","status":"FILLED","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"2","average_filled_price":"80000","filled_value":"1600","total_fees":"0.2","order_configuration":{"limit_limit_gtc":{"base_size":"2","limit_price":"80000"}}}`
		unsizedFills := []string{futureFill(unsizedOrderID, "e5", "t5", "BIP-20DEC30-CDE", "80000", "2", LiquidityIndicatorTaker, "BUY")}
		unsizedTrades := []order.TradeHistory{{Price: 80000, Amount: 2, Fee: 0.2, TID: "t5", Type: order.Limit, Side: order.Buy, Timestamp: tradeTime}}
		// The same order's trade, valued at btcContract's contract size
		sizedTrades := []order.TradeHistory{{Price: 80000, Amount: 2, Fee: 0.2, TID: "t5", Type: order.Limit, Side: order.Buy, Timestamp: tradeTime, Total: 80000 * 2 * 0.01}}
		for _, tc := range []struct {
			name    string
			orderID string
			order   string
			// fills holds the first page of the order's fills, and moreFills a second page, nil where there is none
			fills, moreFills []string
			pair             currency.Pair
			a                asset.Item
			// product is the body the order's product, productID, is read with; productID is empty where none is to be read
			product, productID string
			want               []order.TradeHistory
		}{
			{
				name:    "a recorded spot fill",
				orderID: spotOrderID,
				order:   `{"order_id":"` + spotOrderID + `","product_id":"BTC-USD","product_type":"SPOT","side":"SELL","status":"FILLED","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0.00137199","average_filled_price":"70000.44","filled_value":"96.0399036756","total_fees":"0.3841596147024","order_configuration":{"limit_limit_gtc":{"base_size":"0.00137199","quote_size":"96.0399036756","limit_price":"70000.44"}}}`,
				fills:   []string{`{"entry_id":"f8b3aa2ba0825457bad20056c52cbe51177af5dd2f66dc55445640f95658f1f3","trade_id":"d006d1e0-cf64-4cdf-8fe1-8441221cd96f","order_id":"` + spotOrderID + `","trade_time":"2024-06-27T20:32:06.568973Z","trade_type":"FILL","price":"70000.44","size":"0.00137199","commission":"0.3841596147024","product_id":"BTC-USD","sequence_timestamp":"2024-06-27T20:32:06.574070Z","liquidity_indicator":"MAKER","size_in_quote":false,"user_id":"eec99928-3d46-5b38-a1ca-122d0e5fb7f0","side":"SELL","retail_portfolio_id":"eec99928-3d46-5b38-a1ca-122d0e5fb7f0","fillSource":"FILL_SOURCE_UNKNOWN","commission_detail_total":null,"option_legs":[],"order_data_source":"ORDER_DATA_SOURCE_UNKNOWN","future_legs":[],"realized_pl":"","product_type":"UNKNOWN_PRODUCT_TYPE"}`},
				pair:    currency.NewBTCUSD(),
				a:       asset.Spot,
				want: []order.TradeHistory{
					{Price: spotPrice, Amount: spotSize, Fee: 0.3841596147024, TID: "d006d1e0-cf64-4cdf-8fe1-8441221cd96f", Type: order.Limit, Side: order.Sell, Timestamp: time.Date(2024, 6, 27, 20, 32, 6, 568973000, time.UTC), IsMaker: true, Total: spotPrice * spotSize},
				},
			},
			{name: "a perpetual style US futures contract's fills", orderID: perpetualOrderID, order: perpetualOrder, fills: perpetualFills, pair: testFuturesPair, a: asset.Futures, product: btcContract, productID: "BIP-20DEC30-CDE", want: perpetualTrades},
			{name: "a perpetual style US futures contract's fills over two pages, whose product is read once", orderID: perpetualOrderID, order: perpetualOrder, fills: perpetualFills[:1], moreFills: perpetualFills[1:], pair: testFuturesPair, a: asset.Futures, product: btcContract, productID: "BIP-20DEC30-CDE", want: perpetualTrades},
			{
				name:    "a cancelled dated US futures order's fills",
				orderID: "ffffffff-0000-1111-2222-888888888888",
				order:   `{"order_id":"ffffffff-0000-1111-2222-888888888888","product_id":"BIT-30OCT26-CDE","product_type":"FUTURE","side":"SELL","status":"CANCELLED","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"2","average_filled_price":"82105","filled_value":"1642.1","total_fees":"0.4","order_configuration":{"limit_limit_gtc":{"base_size":"3","limit_price":"82100"}}}`,
				fills: []string{
					futureFill("ffffffff-0000-1111-2222-888888888888", "e3", "t3", "BIT-30OCT26-CDE", "82110", "1", LiquidityIndicatorTaker, "SELL"),
					futureFill("ffffffff-0000-1111-2222-888888888888", "e4", "t4", "BIT-30OCT26-CDE", "82100", "1", LiquidityIndicatorMaker, "SELL"),
				},
				pair:      currency.NewPairWithDelimiter("BIT", "30OCT26-CDE", currency.DashDelimiter),
				a:         asset.Futures,
				product:   btcContract,
				productID: "BIT-30OCT26-CDE",
				want: []order.TradeHistory{
					{Price: 82110, Amount: 1, Fee: 0.2, TID: "t3", Type: order.Limit, Side: order.Sell, Timestamp: tradeTime, Total: 82110 * 1 * 0.01},
					{Price: 82100, Amount: 1, Fee: 0.2, TID: "t4", Type: order.Limit, Side: order.Sell, Timestamp: tradeTime, IsMaker: true, Total: 82100 * 1 * 0.01},
				},
			},
			{
				name:    "an unfilled US futures order, whose product is left unread",
				orderID: "ffffffff-0000-1111-2222-999999999999",
				order:   `{"order_id":"ffffffff-0000-1111-2222-999999999999","product_id":"BIP-20DEC30-CDE","product_type":"FUTURE","side":"BUY","status":"OPEN","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","order_configuration":{"limit_limit_gtc":{"base_size":"3","limit_price":"79000"}}}`,
				pair:    testFuturesPair,
				a:       asset.Futures,
			},
			{name: "a US futures contract's fill, whose product has no future details", orderID: unsizedOrderID, order: unsizedOrder, fills: unsizedFills, pair: testFuturesPair, a: asset.Futures, product: `{"product_type":"FUTURE"}`, productID: "BIP-20DEC30-CDE", want: unsizedTrades},
			{name: "a US futures contract's fill, whose product's future details give no contract size", orderID: unsizedOrderID, order: unsizedOrder, fills: unsizedFills, pair: testFuturesPair, a: asset.Futures, product: `{"product_type":"FUTURE","future_product_details":{}}`, productID: "BIP-20DEC30-CDE", want: unsizedTrades},
			{name: "a perpetual style US futures contract's fills, whose product gives no contract size, read once", orderID: perpetualOrderID, order: perpetualOrder, fills: perpetualFills, pair: testFuturesPair, a: asset.Futures, product: `{"product_type":"FUTURE","future_product_details":{}}`, productID: "BIP-20DEC30-CDE", want: unsizedPerpetualTrades},
			{
				name:      "a US futures contract's fill looked up without its pair, valued by the order's own product",
				orderID:   unsizedOrderID,
				order:     unsizedOrder,
				fills:     unsizedFills,
				a:         asset.Futures,
				product:   btcContract,
				productID: "BIP-20DEC30-CDE",
				want:      sizedTrades,
			},
			{name: "a US futures contract's fill looked up as another pair's spot order, valued by the order's own product", orderID: unsizedOrderID, order: unsizedOrder, fills: unsizedFills, pair: testETHUSD, a: asset.Spot, product: btcContract, productID: "BIP-20DEC30-CDE", want: sizedTrades},
			{name: "a US futures contract's fill looked up by another contract's pair, valued by the order's own product", orderID: unsizedOrderID, order: unsizedOrder, fills: unsizedFills, pair: currency.NewPairWithDelimiter("BIT", "30OCT26-CDE", currency.DashDelimiter), a: asset.Futures, product: btcContract, productID: "BIP-20DEC30-CDE", want: sizedTrades},
			{
				name:      "a US futures contract's fill looked up by its pair in another spelling, valued by the order's own product",
				orderID:   unsizedOrderID,
				order:     unsizedOrder,
				fills:     unsizedFills,
				pair:      currency.NewPairWithDelimiter("BIP", "20DEC30-CDE", currency.UnderscoreDelimiter),
				a:         asset.Futures,
				product:   btcContract,
				productID: "BIP-20DEC30-CDE",
				want:      sizedTrades,
			},
			{
				name:      "a US futures contract's fill looked up by its pair in lower case, valued by the order's own product",
				orderID:   unsizedOrderID,
				order:     unsizedOrder,
				fills:     unsizedFills,
				pair:      currency.NewPairWithDelimiter("bip", "20dec30-cde", currency.DashDelimiter),
				a:         asset.Futures,
				product:   btcContract,
				productID: "BIP-20DEC30-CDE",
				want:      sizedTrades,
			},
			{
				name:    "a filled quote-sized US futures market buy's fills, whose product is left unread",
				orderID: "ffffffff-0000-1111-2222-bbbbbbbbbbbb",
				order:   `{"order_id":"ffffffff-0000-1111-2222-bbbbbbbbbbbb","product_id":"BIP-20DEC30-CDE","product_type":"FUTURE","side":"BUY","status":"FILLED","order_type":"MARKET","time_in_force":"IMMEDIATE_OR_CANCEL","filled_size":"0.5","average_filled_price":"80020","filled_value":"40010","total_fees":"0.4","size_in_quote":true,"order_configuration":{"market_market_ioc":{"quote_size":"40010"}}}`,
				fills: []string{
					`{"entry_id":"e9","trade_id":"t9","order_id":"ffffffff-0000-1111-2222-bbbbbbbbbbbb","trade_time":"2026-10-18T00:00:00Z","trade_type":"FILL","price":"80000","size":"20000","commission":"0.2","product_id":"BIP-20DEC30-CDE","liquidity_indicator":"TAKER","size_in_quote":true,"side":"BUY"}`,
					`{"entry_id":"e10","trade_id":"t10","order_id":"ffffffff-0000-1111-2222-bbbbbbbbbbbb","trade_time":"2026-10-18T00:00:00Z","trade_type":"FILL","price":"80040","size":"20010","commission":"0.2","product_id":"BIP-20DEC30-CDE","liquidity_indicator":"TAKER","size_in_quote":true,"side":"BUY"}`,
				},
				pair: testFuturesPair,
				a:    asset.Futures,
				want: []order.TradeHistory{
					{Price: 80000, Amount: 0.25, Fee: 0.2, TID: "t9", Type: order.Market, Side: order.Buy, Timestamp: tradeTime, Total: 20000},
					{Price: 80040, Amount: 0.25, Fee: 0.2, TID: "t10", Type: order.Market, Side: order.Buy, Timestamp: tradeTime, Total: 20010},
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var mu sync.Mutex
				reads := make(map[string]int)
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if !assert.Equal(t, http.MethodGet, r.Method, "GetOrderInfo should only send GET requests") {
						http.NotFound(w, r)
						return
					}
					var read, body string
					productID, isProduct := strings.CutPrefix(r.URL.Path, "/api/v3/brokerage/market/products/")
					switch {
					case isProduct:
						read, body = "product "+productID, tc.product
					case r.URL.Path == "/api/v3/brokerage/orders/historical/"+tc.orderID:
						read, body = "order", `{"order":`+tc.order+`}`
					case r.URL.Path == "/api/v3/brokerage/orders/historical/fills":
						q, err := url.ParseQuery(r.URL.RawQuery)
						if !assert.NoError(t, err, "GetOrderInfo should send a well-formed query") || !assert.Equal(t, []string{tc.orderID}, q["order_ids"], "GetOrderInfo should list only the order's fills") {
							http.NotFound(w, r)
							return
						}
						switch q.Get("cursor") {
						case "":
							var cursor string
							if tc.moreFills != nil {
								cursor = "page-2"
							}
							read, body = "fills", `{"fills":[`+strings.Join(tc.fills, ",")+`],"cursor":"`+cursor+`"}`
						case "page-2":
							read, body = "fills page-2", `{"fills":[`+strings.Join(tc.moreFills, ",")+`],"cursor":""}`
						default:
							assert.Failf(t, "GetOrderInfo should list the fills from their first page, then from the cursor each page gives", "cursor %q", q.Get("cursor"))
							http.NotFound(w, r)
							return
						}
					default:
						assert.Failf(t, "GetOrderInfo should only read the order, its fills and a US futures order's product", "requested %s", r.URL.Path)
						http.NotFound(w, r)
						return
					}
					mu.Lock()
					reads[read]++
					mu.Unlock()
					_, err := w.Write([]byte(body))
					assert.NoError(t, err, "writing the response should not error")
				}))
				d, err := ex.GetOrderInfo(t.Context(), tc.orderID, tc.pair, tc.a)
				wantReads := map[string]int{"order": 1, "fills": 1}
				if tc.moreFills != nil {
					wantReads["fills page-2"] = 1
				}
				if tc.productID != "" {
					wantReads["product "+tc.productID] = 1
				}
				mu.Lock()
				assert.Equal(t, wantReads, reads, "GetOrderInfo should read the order, each page of its fills and, for a US futures fill sized in contracts, the order's own product, each once")
				mu.Unlock()
				require.NoError(t, err, "GetOrderInfo must not error")
				want := slices.Clone(tc.want)
				for i := range want {
					want[i].Exchange = ex.Name
				}
				assert.Equal(t, want, d.Trades, "GetOrderInfo should report each fill's trade and total")
				assert.Contains(t, tc.order, `"product_id":"`+d.Pair.String()+`"`, "GetOrderInfo should return the order's own pair as Coinbase spells it")
			})
		}
	})
	t.Run("finds a closed gateway order in the history", func(t *testing.T) {
		t.Parallel()
		closedOrder := func(id string) string {
			return `{"order_id":"` + id + `","order_state":"filled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"average_price":80000,"amount":0.001,"filled_amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281660000}`
		}
		ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
			params := string(req.Params)
			switch {
			case req.Method == "private/get_order_state":
				// The gateway reports an order's state until 30 minutes after it closes
				return `{"jsonrpc":"2.0","error":{"code":10004,"message":"order_not_found"}}`
			case req.Method == "private/get_subaccounts":
				return `{"jsonrpc":"2.0","result":[{"id":1000,"type":"main","isolated":null},{"id":123456,"type":"subaccount","isolated":true}]}`
			case req.Method == "private/get_order_history_by_instrument" && strings.Contains(params, `"continuation":"page-3"`):
				return `{"jsonrpc":"2.0","result":{"orders":[],"continuation":"none"}}`
			case req.Method == "private/get_order_history_by_instrument" && strings.Contains(params, `"historical":true`) && strings.Contains(params, `"continuation":"page-2"`):
				return `{"jsonrpc":"2.0","result":{"orders":[` + closedOrder("USDC-30") + `,` + closedOrder("USDC-31") + `],"continuation":"page-3"}}`
			case req.Method == "private/get_order_history_by_instrument" && strings.Contains(params, `"historical":true`):
				return `{"jsonrpc":"2.0","result":{"orders":[` + closedOrder("USDC-32") + `],"continuation":"page-2"}}`
			case req.Method == "private/get_order_history_by_instrument", req.Method == "private/get_order_history_by_currency":
				return `{"jsonrpc":"2.0","result":{"orders":[],"continuation":"none"}}`
			case req.Method == "private/get_user_trades_by_order":
				return `{"jsonrpc":"2.0","result":[]}`
			}
			assert.Failf(t, "GetOrderInfo should look the order up and read its history", "sent %s %s", req.Method, params)
			return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
		})
		detail, err := ex.GetOrderInfo(t.Context(), "USDC-31", testUSDCPerpetual, asset.USDCMarginedFutures)
		require.NoError(t, err, "GetOrderInfo must find an order closed over 30 minutes ago in the history")
		assert.Equal(t, "USDC-31", detail.OrderID, "GetOrderInfo should return the order")
		assert.Equal(t, order.Filled, detail.Status, "GetOrderInfo should return the order's state from the history")
		var historyRequests []string
		for _, req := range sent() {
			if strings.HasPrefix(req.Method, "private/get_order_history") {
				historyRequests = append(historyRequests, req.Method+" "+string(req.Params))
			}
		}
		assert.NotContains(t, historyRequests, historyByInstrument("BTC_USDC-PERPETUAL", "page-3", true), "GetOrderInfo should stop paging the history once it finds the order")
		assert.NotContains(t, historyRequests, historyByCurrency("USDC", "123456", "", true), "GetOrderInfo should stop reading histories once it finds the order")

		_, err = ex.GetOrderInfo(t.Context(), "USDC-99", testUSDCPerpetual, asset.USDCMarginedFutures)
		assert.ErrorIs(t, err, order.ErrOrderNotFound, "GetOrderInfo should report an order neither the order state nor the history holds")
	})
	t.Run("reports an order's latest edit as its last update", func(t *testing.T) {
		t.Parallel()
		const orderID = "eeeeeeee-ffff-0000-1111-444444444444"
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body := `{"fills":[],"cursor":""}`
			if r.URL.Path == "/api/v3/brokerage/orders/historical/"+orderID {
				// Created and last filled on 1 October, and edited on 2 October
				body = `{"order":{"order_id":"` + orderID + `","product_id":"BTC-USD","product_type":"SPOT","side":"BUY","status":"OPEN","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","created_time":"2026-10-01T00:00:00Z","last_update_time":"2026-10-01T00:00:00Z","edit_history":[{"price":"100","size":"2","replace_accept_timestamp":"2026-10-02T00:00:00Z"}],"order_configuration":{"limit_limit_gtc":{"base_size":"2","limit_price":"100"}}}}`
			}
			_, err := w.Write([]byte(body))
			assert.NoError(t, err, "writing the response should not error")
		}))
		d, err := ex.GetOrderInfo(t.Context(), orderID, currency.NewBTCUSD(), asset.Spot)
		require.NoError(t, err, "GetOrderInfo must not error")
		assert.Equal(t, time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC), d.LastUpdated, "GetOrderInfo should report an order's latest accepted edit as its last update")
	})
	t.Run("returns the failed Advanced Trade step's error", func(t *testing.T) {
		t.Parallel()
		const orderID = "eeeeeeee-ffff-0000-1111-666666666666"
		listed := func(productType string) string {
			return `{"order":{"order_id":"` + orderID + `","product_id":"BTC-USD","product_type":"` + productType + `","side":"BUY","status":"OPEN","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0.25","order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"80000"}}}}`
		}
		const fill = `{"entry_id":"t1","trade_id":"t1","order_id":"` + orderID + `","trade_time":"2026-10-18T00:00:00Z","trade_type":"FILL","price":"80000","size":"0.25","commission":"0.1","product_id":"BTC-USD","liquidity_indicator":"MAKER","side":"BUY"}`
		// A partly filled US futures order whose first page of fills lists the reversal of a fill sized in contracts, which
		// needs no contract size, ahead of the fill
		const futureOrder = `{"order":{"order_id":"` + orderID + `","product_id":"BIP-20DEC30-CDE","product_type":"FUTURE","side":"BUY","status":"OPEN","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"1","order_configuration":{"limit_limit_gtc":{"base_size":"2","limit_price":"80000"}}}}`
		const futureReversal = `{"entry_id":"t2REVERSAL","trade_id":"t2","order_id":"` + orderID + `","trade_time":"2026-10-18T00:01:00Z","trade_type":"REVERSAL","price":"80000","size":"1","commission":"0","product_id":"BIP-20DEC30-CDE","liquidity_indicator":"TAKER","size_in_quote":false,"side":"BUY"}`
		for _, tc := range []struct {
			name  string
			order string
			// fills is the first page of the order's fills
			fills    string
			pair     currency.Pair
			a        asset.Item
			refuse   string
			err      error
			requests []string
		}{
			{"order read", listed(ProductTypeSpot), fill, currency.NewBTCUSD(), asset.Spot, "order", request.ErrAuthRequestFailed, []string{"order"}},
			{"order conversion", listed("UNKNOWN_PRODUCT_TYPE"), fill, currency.NewBTCUSD(), asset.Spot, "", errUnknownProductType, []string{"order"}},
			// A product type that names no asset is not replaced by the asset given, or by what the product ID suggests
			{"typeless spot order conversion", listed(""), fill, currency.NewBTCUSD(), asset.Spot, "", errUnknownProductType, []string{"order"}},
			{"typeless US futures order conversion", strings.Replace(futureOrder, `"product_type":"FUTURE",`, "", 1), futureReversal, testFuturesPair, asset.Futures, "", errUnknownProductType, []string{"order"}},
			{"equity order conversion", listed(ProductTypeEquity), fill, currency.NewBTCUSD(), asset.Spot, "", errUnknownProductType, []string{"order"}},
			{"fills page", listed(ProductTypeSpot), fill, currency.NewBTCUSD(), asset.Spot, "fills page-2", request.ErrAuthRequestFailed, []string{"order", "fills", "fills page-2"}},
			{"US futures fills page", futureOrder, futureReversal, testFuturesPair, asset.Futures, "fills page-2", request.ErrAuthRequestFailed, []string{"order", "fills", "fills page-2"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var mu sync.Mutex
				var requests []string
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var name, body string
					switch {
					case r.URL.Path == "/api/v3/brokerage/orders/historical/"+orderID:
						name, body = "order", tc.order
					case r.URL.Path == "/api/v3/brokerage/orders/historical/fills" && r.URL.Query().Get("cursor") == "":
						name, body = "fills", `{"fills":[`+tc.fills+`],"cursor":"page-2"}`
					case r.URL.Path == "/api/v3/brokerage/orders/historical/fills" && r.URL.Query().Get("cursor") == "page-2":
						name, body = "fills page-2", `{"fills":[],"cursor":""}`
					default:
						assert.Failf(t, "GetOrderInfo should only read the order and its fills", "requested %s", r.URL)
						http.NotFound(w, r)
						return
					}
					mu.Lock()
					requests = append(requests, name)
					mu.Unlock()
					if name == tc.refuse {
						http.Error(w, `{"error":"UNAVAILABLE","message":"try again"}`, http.StatusServiceUnavailable)
						return
					}
					_, err := w.Write([]byte(body))
					assert.NoError(t, err, "writing the response should not error")
				}))
				d, err := ex.GetOrderInfo(t.Context(), orderID, tc.pair, tc.a)
				assert.ErrorIsf(t, err, tc.err, "GetOrderInfo should return the failed %s's error", tc.name)
				assert.Nilf(t, d, "GetOrderInfo should return no order after the failed %s", tc.name)
				mu.Lock()
				defer mu.Unlock()
				assert.Equalf(t, tc.requests, requests, "GetOrderInfo should send nothing after the failed %s", tc.name)
			})
		}
	})
	t.Run("returns a failed product read's error for a US futures fill sized in contracts", func(t *testing.T) {
		t.Parallel()
		const orderID = "eeeeeeee-ffff-0000-1111-777777777777"
		const productDetail = `{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"MISSING_SCOPE"}`
		for _, tc := range []struct {
			name   string
			status int
			body   string
			// refusal is the refusal Coinbase sends, and err the error returned without one, nil where there is none
			refusal *APIError
			err     error
		}{
			{"refused", http.StatusServiceUnavailable, `{"error":"UNAVAILABLE","message":"try again"}`, &APIError{ErrorType: "UNAVAILABLE", Message: "try again"}, nil},
			{"refused with details", http.StatusForbidden, `{"error":"PERMISSION_DENIED","code":7,"message":"permission denied","error_details":"missing required scopes","details":[` + productDetail + `]}`, &APIError{ErrorType: "PERMISSION_DENIED", Code: 7, Message: "permission denied", ErrorDetails: "missing required scopes", Details: []json.RawMessage{json.RawMessage(productDetail)}}, nil},
			{"not found", http.StatusNotFound, `{"error":"NOT_FOUND","error_details":"Product BIP-20DEC30-CDE not supported","message":"Product BIP-20DEC30-CDE not supported"}`, &APIError{ErrorType: "NOT_FOUND", Message: "Product BIP-20DEC30-CDE not supported", ErrorDetails: "Product BIP-20DEC30-CDE not supported"}, nil},
			{"answered with no product", http.StatusOK, `null`, nil, common.ErrNoResponse},
			{"answered with a malformed product", http.StatusOK, `{`, nil, nil},
		} {
			for _, lookup := range []struct {
				name string
				pair currency.Pair
			}{
				{"by its pair", testFuturesPair},
				{"without its pair", currency.EMPTYPAIR},
			} {
				t.Run(tc.name+", looked up "+lookup.name, func(t *testing.T) {
					t.Parallel()
					var mu sync.Mutex
					var requests []string
					ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if !assert.Equal(t, http.MethodGet, r.Method, "GetOrderInfo should only send GET requests") {
							http.NotFound(w, r)
							return
						}
						var name, body string
						switch r.URL.Path {
						case "/api/v3/brokerage/orders/historical/" + orderID:
							name, body = "order", `{"order":{"order_id":"`+orderID+`","product_id":"BIP-20DEC30-CDE","product_type":"FUTURE","side":"BUY","status":"FILLED","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"2","order_configuration":{"limit_limit_gtc":{"base_size":"2","limit_price":"80000"}}}}`
						case "/api/v3/brokerage/orders/historical/fills":
							name, body = "fills", `{"fills":[{"entry_id":"e1","trade_id":"t1","order_id":"`+orderID+`","trade_time":"2026-10-18T00:00:00Z","trade_type":"FILL","price":"80000","size":"2","commission":"0.2","product_id":"BIP-20DEC30-CDE","liquidity_indicator":"TAKER","size_in_quote":false,"side":"BUY"}],"cursor":""}`
						case "/api/v3/brokerage/market/products/BIP-20DEC30-CDE":
							name, body = "product", tc.body
						default:
							assert.Failf(t, "GetOrderInfo should only request the order, its fills and its product", "requested %s", r.URL.Path)
							http.NotFound(w, r)
							return
						}
						mu.Lock()
						requests = append(requests, name)
						mu.Unlock()
						if name == "product" && tc.status != http.StatusOK {
							http.Error(w, tc.body, tc.status)
							return
						}
						_, err := w.Write([]byte(body))
						assert.NoError(t, err, "writing the response should not error")
					}))
					d, err := ex.GetOrderInfo(t.Context(), orderID, lookup.pair, asset.Futures)
					require.ErrorContains(t, err, "reading the contract size of BIP-20DEC30-CDE", "GetOrderInfo must return the failed product read's error, naming the order's product")
					apiErr, refused := errors.AsType[*APIError](err)
					if tc.refusal != nil {
						require.True(t, refused, "GetOrderInfo must return the refusal Coinbase sent")
						assert.Equal(t, tc.refusal, apiErr, "GetOrderInfo should return the refusal Coinbase sent, with its code, message and details")
					} else {
						assert.False(t, refused, "GetOrderInfo should not return a refusal Coinbase did not send")
					}
					if tc.err != nil {
						assert.ErrorIs(t, err, tc.err, "GetOrderInfo should return the product read's error")
					} else {
						assert.NotErrorIs(t, err, common.ErrNoResponse, "GetOrderInfo should not report an answered product read as answered with no product")
					}
					assert.Nil(t, d, "GetOrderInfo should return no order after a failed product read")
					mu.Lock()
					defer mu.Unlock()
					assert.Equal(t, []string{"order", "fills", "product"}, requests, "GetOrderInfo should read the order, its fills and the product once each, and nothing once the product read fails")
				})
			}
		}
	})
	t.Run("reports a quote-sized order's fills in its base currency", func(t *testing.T) {
		t.Parallel()
		// A market buy of 6.36 USDT and its two fills, sized in USDT, as ccxt's Coinbase parser records the order and its
		// first fill, the second holding the rest of the order's filled value and fees
		const orderID = "813a53c5-3e39-47bb-863d-2faf685d22d8"
		fill := func(tradeID, size, commission string) string {
			return `{"entry_id":"` + tradeID + `","trade_id":"` + tradeID + `","order_id":"` + orderID + `","trade_time":"2023-01-18T01:37:38.091377090Z","trade_type":"FILL","price":"21220.64","size":"` + size + `","commission":"` + commission +
				`","product_id":"BTC-USDT","sequence_timestamp":"2023-01-18T01:37:38.092520Z","liquidity_indicator":"UNKNOWN_LIQUIDITY_INDICATOR","size_in_quote":true,"user_id":"1111111-1111-1111-1111-111111111111","side":"BUY"}`
		}
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body string
			switch r.URL.Path {
			case "/api/v3/brokerage/orders/historical/" + orderID:
				body = `{"order":{"order_id":"` + orderID + `","product_id":"BTC-USDT","user_id":"1111111-1111-1111-1111-111111111111","order_configuration":{"market_market_ioc":{"quote_size":"6.36"}},"side":"BUY","client_order_id":"18eb9947-db49-4874-8e7b-39b8fe5f4317","status":"FILLED","time_in_force":"IMMEDIATE_OR_CANCEL","created_time":"2023-01-18T01:37:37.975552Z","completion_percentage":"100",` +
					`"filled_size":"0.000297920684505","average_filled_price":"21220.6399999973697697","fee":"","number_of_fills":"2","filled_value":"6.3220675944333996","pending_cancel":false,"size_in_quote":true,"total_fees":"0.0379324055666004","size_inclusive_of_fees":true,"total_value_after_fees":"6.36",` +
					`"trigger_status":"INVALID_ORDER_TYPE","order_type":"MARKET","reject_reason":"REJECT_REASON_UNSPECIFIED","settled":true,"product_type":"SPOT","reject_message":"","cancel_message":"Internal error"}}`
			case "/api/v3/brokerage/orders/historical/fills":
				body = `{"fills":[` + fill("cdc39e45-bbd3-44ec-bf02-61742dfb16a1", "0.0046830664333996", "0.0000280983986004") + `,` + fill("cdc39e45-bbd3-44ec-bf02-61742dfb16a2", "6.317384528", "0.037904307168") + `],"cursor":""}`
			default:
				assert.Failf(t, "GetOrderInfo should only read the order and its fills", "requested %s", r.URL.Path)
				http.NotFound(w, r)
				return
			}
			_, err := w.Write([]byte(body))
			assert.NoError(t, err, "writing the response should not error")
		}))
		d, err := ex.GetOrderInfo(t.Context(), orderID, currency.NewBTCUSDT(), asset.Spot)
		require.NoError(t, err, "GetOrderInfo must not error")
		price := 21220.64
		firstAmount, secondAmount := 0.0046830664333996/price, 6.317384528/price
		tradeTime := time.Date(2023, 1, 18, 1, 37, 38, 91377090, time.UTC)
		assert.Equal(t, []order.TradeHistory{
			{Price: price, Amount: firstAmount, Fee: 0.0000280983986004, Exchange: ex.Name, TID: "cdc39e45-bbd3-44ec-bf02-61742dfb16a1", Type: order.Market, Side: order.Buy, Timestamp: tradeTime, Total: price * firstAmount},
			{Price: price, Amount: secondAmount, Fee: 0.037904307168, Exchange: ex.Name, TID: "cdc39e45-bbd3-44ec-bf02-61742dfb16a2", Type: order.Market, Side: order.Buy, Timestamp: tradeTime, Total: price * secondAmount},
		}, d.Trades, "GetOrderInfo should report a quote-sized fill's size divided by its price as its base amount")
		var executed float64
		for i := range d.Trades {
			executed += d.Trades[i].Amount
		}
		assert.InDelta(t, d.ExecutedAmount, executed, 1e-12, "GetOrderInfo should report fills whose base amounts add up to the order's filled size")
	})
	t.Run("returns the failed gateway step's error", func(t *testing.T) {
		t.Parallel()
		gatewayOrder := func(state string) string {
			return `{"jsonrpc":"2.0","result":{"order_id":"USDC-40","order_state":"` + state + `","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"average_price":80000,"amount":0.002,"filled_amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281660000}}`
		}
		userTrade := func(id, orderType string) string {
			return `{"trade_id":"` + id + `","trade_seq":1,"timestamp":1792281660000,"instrument_name":"BTC_USDC-PERPETUAL","order_id":"USDC-40","direction":"buy","order_type":"` + orderType + `","price":80000,"amount":0.001,"fee":0.01,"fee_currency":"USDC","liquidity":"M"}`
		}
		// lost and teleport are an order state and a trade order type this package does not recognise
		for _, tc := range []struct {
			name    string
			state   string
			trades  string
			err     error
			methods []string
		}{
			{"order conversion", gatewayOrder("lost"), `{"jsonrpc":"2.0","result":[` + userTrade("USDC-T40", "limit") + `]}`, errDerivativesUnknownOrderState, []string{"private/get_order_state"}},
			{"trades read", gatewayOrder("open"), `{"jsonrpc":"2.0","error":{"code":10028,"message":"too_many_requests"}}`, request.ErrAuthRequestFailed, []string{"private/get_order_state", "private/get_user_trades_by_order"}},
			{"trade conversion", gatewayOrder("open"), `{"jsonrpc":"2.0","result":[` + userTrade("USDC-T40", "limit") + `,` + userTrade("USDC-T41", "teleport") + `]}`, order.ErrUnrecognisedOrderType, []string{"private/get_order_state", "private/get_user_trades_by_order", "private/get_user_trades_by_order"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
					switch {
					case req.Method == "private/get_order_state":
						return tc.state
					case req.Method == "private/get_user_trades_by_order" && strings.Contains(string(req.Params), `"historical":true`):
						return `{"jsonrpc":"2.0","result":[]}`
					case req.Method == "private/get_user_trades_by_order":
						return tc.trades
					}
					assert.Failf(t, "GetOrderInfo should read the order and its trades", "sent %s %s", req.Method, req.Params)
					return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
				})
				d, err := ex.GetOrderInfo(t.Context(), "USDC-40", testUSDCPerpetual, asset.USDCMarginedFutures)
				assert.ErrorIsf(t, err, tc.err, "GetOrderInfo should return the failed %s's error", tc.name)
				assert.Nilf(t, d, "GetOrderInfo should return no order after the failed %s", tc.name)
				requests := sent()
				methods := make([]string, len(requests))
				for i, req := range requests {
					methods[i] = req.Method
				}
				assert.Equalf(t, tc.methods, methods, "GetOrderInfo should send nothing after the failed %s", tc.name)
			})
		}
	})
	t.Run("reports an order the isolated margin subaccounts hold isolated", func(t *testing.T) {
		t.Parallel()
		ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
			params := string(req.Params)
			switch {
			case req.Method == "private/get_order_state" && strings.Contains(params, `"isolated":true`):
				// The order's state carries no isolated flag, so only the scope that found it can mark it isolated
				return `{"jsonrpc":"2.0","result":{"order_id":"USDC-50","order_state":"filled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"average_price":79990,"amount":0.002,"filled_amount":0.002,"post_only":false,"reduce_only":false,"label":"","creation_timestamp":1792281600000,"last_update_timestamp":1792281660000}}`
			case req.Method == "private/get_order_state":
				return `{"jsonrpc":"2.0","error":{"code":10004,"message":"order_not_found"}}`
			case req.Method == "private/get_user_trades_by_order" && strings.Contains(params, `"historical":true`):
				return `{"jsonrpc":"2.0","result":[]}`
			case req.Method == "private/get_user_trades_by_order":
				return `{"jsonrpc":"2.0","result":[` +
					`{"trade_id":"USDC-T50","trade_seq":1,"timestamp":1792281630000,"instrument_name":"BTC_USDC-PERPETUAL","order_id":"USDC-50","direction":"buy","order_type":"limit","price":79980,"amount":0.001,"fee":0.016,"fee_currency":"USDC","liquidity":"M"},` +
					`{"trade_id":"USDC-T51","trade_seq":2,"timestamp":1792281660000,"instrument_name":"BTC_USDC-PERPETUAL","order_id":"USDC-50","direction":"buy","order_type":"limit","price":80000,"amount":0.001,"fee":0.024,"fee_currency":"USDC","liquidity":"T"}]}`
			}
			assert.Failf(t, "GetOrderInfo should look the order up and read its trades", "sent %s %s", req.Method, params)
			return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
		})
		d, err := ex.GetOrderInfo(t.Context(), "USDC-50", testUSDCPerpetual, asset.USDCMarginedFutures)
		require.NoError(t, err, "GetOrderInfo must not error")
		makerFee, takerFee := 0.016, 0.024
		assert.Equal(t, &order.Detail{
			Exchange:             ex.Name,
			OrderID:              "USDC-50",
			Pair:                 testUSDCPerpetual,
			AssetType:            asset.USDCMarginedFutures,
			Side:                 order.Buy,
			Type:                 order.Limit,
			Status:               order.Filled,
			TimeInForce:          order.GoodTillCancel,
			MarginType:           margin.Isolated,
			Price:                80000,
			Amount:               0.002,
			ExecutedAmount:       0.002,
			AverageExecutedPrice: 79990,
			Fee:                  makerFee + takerFee,
			FeeAsset:             currency.USDC,
			Date:                 time.UnixMilli(1792281600000),
			LastUpdated:          time.UnixMilli(1792281660000),
			Trades: []order.TradeHistory{
				{Price: 79980, Amount: 0.001, Fee: makerFee, FeeAsset: "USDC", Exchange: ex.Name, TID: "USDC-T50", Type: order.Limit, Side: order.Buy, Timestamp: time.UnixMilli(1792281630000), IsMaker: true},
				{Price: 80000, Amount: 0.001, Fee: takerFee, FeeAsset: "USDC", Exchange: ex.Name, TID: "USDC-T51", Type: order.Limit, Side: order.Buy, Timestamp: time.UnixMilli(1792281660000)},
			},
		}, d, "GetOrderInfo should report an order the isolated margin subaccounts hold isolated, with its trades and their fees summed")
		requests := sent()
		methods := make([]string, len(requests))
		for i, req := range requests {
			methods[i] = req.Method + " " + string(req.Params)
		}
		assert.Equal(t, []string{
			`private/get_order_state {"order_id":"USDC-50"}`,
			`private/get_order_state {"order_id":"USDC-50","isolated":true}`,
			`private/get_user_trades_by_order {"order_id":"USDC-50","sorting":"asc","isolated":true}`,
			`private/get_user_trades_by_order {"order_id":"USDC-50","sorting":"asc","historical":true,"isolated":true}`,
		}, methods, "GetOrderInfo should look the order up in the isolated margin subaccounts once the main account does not hold it, and read its trades there")
	})
	t.Run("returns the order history's refusal", func(t *testing.T) {
		t.Parallel()
		ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
			switch req.Method {
			case "private/get_order_state":
				return `{"jsonrpc":"2.0","error":{"code":10004,"message":"order_not_found"}}`
			case "private/get_subaccounts":
				return `{"jsonrpc":"2.0","error":{"code":10028,"message":"too_many_requests"}}`
			case "private/get_order_history_by_instrument", "private/get_order_history_by_currency":
				return `{"jsonrpc":"2.0","result":{"orders":[],"continuation":"none"}}`
			case "private/get_user_trades_by_order":
				return `{"jsonrpc":"2.0","result":[]}`
			}
			assert.Failf(t, "GetOrderInfo should look the order up and read its history", "sent %s %s", req.Method, req.Params)
			return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
		})
		d, err := ex.GetOrderInfo(t.Context(), "USDC-60", testUSDCPerpetual, asset.USDCMarginedFutures)
		var derivativesErr *DerivativesError
		require.ErrorAs(t, err, &derivativesErr, "GetOrderInfo must return the gateway's refusal of the order history")
		assert.Equal(t, int64(10028), derivativesErr.Code, "GetOrderInfo should return the order history's refusal rather than report the order not found")
		assert.Nil(t, d, "GetOrderInfo should return no order when the order history fails")
		requests := sent()
		methods := make([]string, len(requests))
		for i, req := range requests {
			methods[i] = req.Method
		}
		assert.Equal(t, []string{"private/get_order_state", "private/get_order_state", "private/get_subaccounts"}, methods, "GetOrderInfo should send nothing after the order history's refusal")
	})
	t.Run("reports the fee currency an inverse perpetual order's trades charge", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			pair currency.Pair
			a    asset.Item
		}{
			{"with its pair", testCoinPerpetual, asset.CoinMarginedFutures},
			// GetOrderInfo looks a gateway order up by its ID, so a caller may leave the pair out
			{"by its ID alone", currency.EMPTYPAIR, asset.CoinMarginedFutures},
			{"as another market's order", testUSDCPerpetual, asset.USDCMarginedFutures},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, _ := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
					switch {
					case req.Method == "private/get_order_state":
						return `{"jsonrpc":"2.0","result":{"order_id":"BTC-70","order_state":"filled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","price":80000,"average_price":80000,"amount":10,"filled_amount":10,"creation_timestamp":1792281600000,"last_update_timestamp":1792281660000}}`
					case req.Method == "private/get_user_trades_by_order" && strings.Contains(string(req.Params), `"historical":true`):
						return `{"jsonrpc":"2.0","result":[]}`
					case req.Method == "private/get_user_trades_by_order":
						return `{"jsonrpc":"2.0","result":[{"trade_id":"BTC-T70","trade_seq":1,"timestamp":1792281660000,"instrument_name":"BTC-PERPETUAL","order_id":"BTC-70","direction":"buy","order_type":"limit","price":80000,"amount":10,"fee":0.0000000625,"fee_currency":"BTC","liquidity":"T"}]}`
					}
					assert.Failf(t, "GetOrderInfo should read the order and its trades", "sent %s %s", req.Method, req.Params)
					return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
				})
				d, err := ex.GetOrderInfo(t.Context(), "BTC-70", tc.pair, tc.a)
				require.NoErrorf(t, err, "GetOrderInfo must not error for an inverse perpetual order looked up %s", tc.name)
				assert.Equalf(t, testCoinPerpetual, d.Pair, "GetOrderInfo should return the order's own pair, looked up %s", tc.name)
				assert.Equalf(t, asset.CoinMarginedFutures, d.AssetType, "GetOrderInfo should return the order's own asset, looked up %s", tc.name)
				assert.Equalf(t, currency.BTC, d.FeeAsset, "GetOrderInfo should report the fee currency the order's trades charge, looked up %s", tc.name)
				assert.Equalf(t, 0.0000000625, d.Fee, "GetOrderInfo should report the fee the order's trade charged, looked up %s", tc.name)
				require.Lenf(t, d.Trades, 1, "GetOrderInfo must return the order's trade, looked up %s", tc.name)
				assert.Equalf(t, "BTC", d.Trades[0].FeeAsset, "GetOrderInfo should report the fee currency the trade charged, looked up %s", tc.name)
			})
		}
	})
	t.Run("finds a closed gateway order first on its history page", func(t *testing.T) {
		t.Parallel()
		usdcMargined, coinMargined := market{testUSDCPerpetual, asset.USDCMarginedFutures}, market{testCoinPerpetual, asset.CoinMarginedFutures}
		for _, tc := range []struct {
			name       string
			own        market
			given      currency.Pair
			history    string
			marginType margin.Type
		}{
			{"a USDC margined order given its pair", usdcMargined, testUSDCPerpetual, historyByInstrument("BTC_USDC-PERPETUAL", "", true), margin.Multi},
			{"a USDC margined order given no pair", usdcMargined, currency.EMPTYPAIR, historyByCurrency("USDC", "", "", true), margin.Multi},
			{"a coin margined order given its pair", coinMargined, testCoinPerpetual, historyByInstrument("BTC-PERPETUAL", "", true), margin.Multi},
			{"a coin margined order given no pair", coinMargined, currency.EMPTYPAIR, historyByCurrency("BTC", "", "", true), margin.Multi},
			{"an ether margined order given no pair", market{currency.NewPairWithDelimiter("ETH", "PERPETUAL", currency.DashDelimiter), asset.CoinMarginedFutures}, currency.EMPTYPAIR, historyByCurrency("ETH", "", "", true), margin.Multi},
			{"an isolated margin subaccount's order given its pair", usdcMargined, testUSDCPerpetual, historyByCurrency("USDC", "123456", "", true), margin.Isolated},
			{"an isolated margin subaccount's order given no pair", usdcMargined, currency.EMPTYPAIR, historyByCurrency("USDC", "123456", "", true), margin.Isolated},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				scope := flagIfTrue("isolated", tc.marginType == margin.Isolated)
				closedOrder := func(id string) string {
					return `{"order_id":"` + id + `","order_state":"filled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"` + tc.own.pair.String() +
						`","direction":"buy","price":80000,"average_price":80000,"amount":10,"filled_amount":10` + scope + `,"creation_timestamp":1792281600000,"last_update_timestamp":1792281660000}`
				}
				const (
					noState  = `{"jsonrpc":"2.0","error":{"code":10004,"message":"order_not_found"}}`
					noTrades = `{"jsonrpc":"2.0","result":[]}`
					trades   = `private/get_user_trades_by_order {"order_id":"33","sorting":"asc"`
				)
				// The trades are listed only where the order was held: asked for elsewhere they fail the lookup
				ex, _ := newHistoryExchange(t, map[string]string{
					`private/get_order_state {"order_id":"33"}`:                 noState,
					`private/get_order_state {"order_id":"33","isolated":true}`: noState,
					tc.history:           historyReply("none", closedOrder("33"), closedOrder("34")),
					trades + scope + `}`: noTrades,
					trades + `,"historical":true` + scope + `}`: noTrades,
				})
				d, err := ex.GetOrderInfo(t.Context(), "33", tc.given, tc.own.a)
				require.NoErrorf(t, err, "GetOrderInfo must find %s first on its history page", tc.name)
				assert.Equal(t, "33", d.OrderID, "GetOrderInfo should return the order first on its history page")
				assert.Equal(t, order.Filled, d.Status, "GetOrderInfo should return the order's state from the history")
				assert.Equal(t, tc.own.pair, d.Pair, "GetOrderInfo should return the order's own pair")
				assert.Equal(t, tc.own.a, d.AssetType, "GetOrderInfo should return the order's own asset")
				assert.Equal(t, tc.marginType, d.MarginType, "GetOrderInfo should return the margin type of the account that held the order")
			})
		}
	})
	t.Run("reports a quote's amount from the amount its state leaves", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, instrument, state string
			a                       asset.Item
			pair                    currency.Pair
			quote                   bool
			amount, filled          float64
			want                    order.Detail
			// isolated has an isolated margin subaccount hold the order, websocket reads its state over the websocket,
			// and history has the gateway find it only in the order history, whose amount is the one requested
			isolated, websocket, history, sell bool
		}{
			{name: "partly filled quote", instrument: "BTC_USDC-PERPETUAL", state: "open", a: asset.USDCMarginedFutures, pair: testUSDCPerpetual, quote: true, amount: 0.75, filled: 0.25, want: order.Detail{Status: order.PartiallyFilled, Amount: 1, ExecutedAmount: 0.25, RemainingAmount: 0.75}},
			{name: "unfilled quote", instrument: "BTC_USDC-PERPETUAL", state: "open", a: asset.USDCMarginedFutures, pair: testUSDCPerpetual, quote: true, amount: 1, want: order.Detail{Status: order.Open, Amount: 1, RemainingAmount: 1}},
			{name: "filled quote", instrument: "BTC_USDC-PERPETUAL", state: "filled", a: asset.USDCMarginedFutures, pair: testUSDCPerpetual, quote: true, filled: 1, want: order.Detail{Status: order.Filled, Amount: 1, ExecutedAmount: 1}},
			{name: "partly filled quote cancelled", instrument: "BTC_USDC-PERPETUAL", state: "cancelled", a: asset.USDCMarginedFutures, pair: testUSDCPerpetual, quote: true, amount: 0.75, filled: 0.25, want: order.Detail{Status: order.PartiallyFilledCancelled, Amount: 1, ExecutedAmount: 0.25, RemainingAmount: 0.75}},
			{name: "partly filled sell quote", instrument: "BTC_USDC-PERPETUAL", state: "open", a: asset.USDCMarginedFutures, pair: testUSDCPerpetual, quote: true, amount: 0.75, filled: 0.25, want: order.Detail{Status: order.PartiallyFilled, Amount: 1, ExecutedAmount: 0.25, RemainingAmount: 0.75}, sell: true},
			{name: "partly filled inverse perpetual quote", instrument: "BTC-PERPETUAL", state: "open", a: asset.CoinMarginedFutures, pair: testCoinPerpetual, quote: true, amount: 60, filled: 40, want: order.Detail{Status: order.PartiallyFilled, Amount: 100, ExecutedAmount: 40, RemainingAmount: 60}},
			{name: "partly filled order", instrument: "BTC_USDC-PERPETUAL", state: "open", a: asset.USDCMarginedFutures, pair: testUSDCPerpetual, amount: 1, filled: 0.25, want: order.Detail{Status: order.PartiallyFilled, Amount: 1, ExecutedAmount: 0.25, RemainingAmount: 0.75}},
			{name: "partly filled quote held isolated", instrument: "BTC_USDC-PERPETUAL", state: "open", a: asset.USDCMarginedFutures, pair: testUSDCPerpetual, quote: true, amount: 0.75, filled: 0.25, want: order.Detail{Status: order.PartiallyFilled, Amount: 1, ExecutedAmount: 0.25, RemainingAmount: 0.75}, isolated: true},
			{name: "partly filled quote read over the websocket", instrument: "BTC_USDC-PERPETUAL", state: "open", a: asset.USDCMarginedFutures, pair: testUSDCPerpetual, quote: true, amount: 0.75, filled: 0.25, want: order.Detail{Status: order.PartiallyFilled, Amount: 1, ExecutedAmount: 0.25, RemainingAmount: 0.75}, websocket: true},
			{name: "partly filled quote found in the order history", instrument: "BTC_USDC-PERPETUAL", state: "cancelled", a: asset.USDCMarginedFutures, pair: testUSDCPerpetual, quote: true, amount: 1, filled: 0.25, want: order.Detail{Status: order.PartiallyFilledCancelled, Amount: 1, ExecutedAmount: 0.25, RemainingAmount: 0.75}, history: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				direction := "buy"
				if tc.sell {
					direction = "sell"
				}
				state := `{"order_id":"USDC-80","order_state":"` + tc.state + `","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"` + tc.instrument +
					`","direction":"` + direction + `","price":80000,"average_price":80000,"amount":` + strconv.FormatFloat(tc.amount, 'f', -1, 64) + `,"filled_amount":` + strconv.FormatFloat(tc.filled, 'f', -1, 64) +
					flagIfTrue("quote", tc.quote) + flagIfTrue("isolated", tc.isolated) + `,"creation_timestamp":1792281600000,"last_update_timestamp":1792281660000}`
				answer := func(method string, params []byte) (string, bool) {
					switch {
					case method == "private/get_order_state" && !tc.history && tc.isolated == strings.Contains(string(params), `"isolated":true`):
						return `{"jsonrpc":"2.0","result":` + state + `}`, true
					case method == "private/get_order_state":
						return `{"jsonrpc":"2.0","error":{"code":10004,"message":"order_not_found"}}`, true
					case method == "private/get_subaccounts" && tc.history:
						return `{"jsonrpc":"2.0","result":[{"id":1000,"type":"main","isolated":null}]}`, true
					case method == "private/get_order_history_by_instrument" && tc.history:
						return `{"jsonrpc":"2.0","result":{"orders":[` + state + `],"continuation":"none"}}`, true
					case method == "private/get_user_trades_by_order":
						return `{"jsonrpc":"2.0","result":[]}`, true
					}
					return "", false
				}
				var ex *Exchange
				if tc.websocket {
					if !mockTests {
						t.Skip("the mock gateway websocket answers the order's state")
					}
					var venue *derivativesVenue
					ex, venue = newDerivativesWebsocketTestExchange(t)
					require.True(t, ex.derivativesOverWebsocket(t.Context(), true), "the gateway's authenticated websocket must carry the order's state")
					venue.respondWith(func(method string, params []byte) ([]byte, bool) {
						body, handled := answer(method, params)
						return []byte(body), handled
					})
				} else {
					ex, _ = newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
						if body, handled := answer(req.Method, req.Params); handled {
							return body
						}
						assert.Failf(t, "GetOrderInfo should read the order and its trades", "sent %s %s", req.Method, req.Params)
						return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
					})
				}
				d, err := ex.GetOrderInfo(t.Context(), "USDC-80", tc.pair, tc.a)
				require.NoErrorf(t, err, "GetOrderInfo must not error for a %s", tc.name)
				assert.Equalf(t, tc.want.Status, d.Status, "GetOrderInfo should report a %s's status", tc.name)
				assert.Equalf(t, tc.want.Amount, d.Amount, "GetOrderInfo should report a %s's amount", tc.name)
				assert.Equalf(t, tc.want.ExecutedAmount, d.ExecutedAmount, "GetOrderInfo should report what a %s executed", tc.name)
				assert.Equalf(t, tc.want.RemainingAmount, d.RemainingAmount, "GetOrderInfo should report what remains of a %s", tc.name)
			})
		}
	})
}

func TestOrderTrades(t *testing.T) {
	t.Parallel()
	const (
		spotOrderID      = "ffffffff-0000-1111-2222-555555555555"
		stopLimitOrderID = "ffffffff-0000-1111-2222-777777777777"
		marketBuyOrderID = "ffffffff-0000-1111-2222-888888888888"
		etherOrderID     = "ffffffff-0000-1111-2222-999999999999"
		quoteOrderID     = "ffffffff-0000-1111-2222-aaaaaaaaaaaa"
	)
	// The constructed US futures fills name no product and the stop-limit sell no pair, so only its asset tells its
	// fills from spot ones
	fill := func(orderID, productID, entryID, tradeID, tradeType, price, size, liquidity, side string, sizeInQuote bool) string {
		var product string
		if productID != "" {
			product = `,"product_id":"` + productID + `"`
		}
		return `{"entry_id":"` + entryID + `","trade_id":"` + tradeID + `","order_id":"` + orderID + `","trade_time":"2026-10-18T00:00:00Z"` + tradeType + `,"price":"` + price + `","size":"` + size +
			`","commission":"0.2"` + product + `,"liquidity_indicator":"` + liquidity + `","size_in_quote":` + strconv.FormatBool(sizeInQuote) + `,"side":"` + side + `"}`
	}
	const tradeTypeFill = `,"trade_type":"FILL"`
	// listFills serves each page of an order's fills once: the first for no cursor, and each after it only for the cursor
	// the page before it sent back
	listFills := func(t *testing.T, orderID string, pages []string) *Exchange {
		t.Helper()
		cursor := func(page int) string { return "page-" + strconv.Itoa(page) }
		var (
			mu     sync.Mutex
			served int
		)
		return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/api/v3/brokerage/orders/historical/fills" {
				assert.Failf(t, "orderTrades should only list fills", "requested %s %s", r.Method, r.URL)
				http.NotFound(w, r)
				return
			}
			q, err := url.ParseQuery(r.URL.RawQuery)
			if !assert.NoError(t, err, "orderTrades should send a well-formed query") || !assert.Equal(t, []string{orderID}, q["order_ids"], "orderTrades should list only the order's fills") {
				http.NotFound(w, r)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			var sent []string
			if served > 0 {
				sent = []string{cursor(served)}
			}
			if !assert.Less(t, served, len(pages), "orderTrades should stop at the last page") || !assert.Equal(t, sent, q["cursor"], "orderTrades should send back only the cursor the last page sent") {
				http.NotFound(w, r)
				return
			}
			page := pages[served]
			served++
			var next string
			switch {
			case served < len(pages):
				next = cursor(served)
			case page == "":
				// A page without fills ends the list, even one that names its own cursor
				next = cursor(served - 1)
			}
			_, err = w.Write([]byte(`{"fills":[` + page + `],"cursor":"` + next + `"}`))
			assert.NoError(t, err, "writing the response should not error")
		}))
	}
	filled := []order.Status{order.Filled}
	// An order executed in part is open, has its cancellation queued, is cancelled or has expired
	partlyExecuted := []order.Status{order.PartiallyFilled, order.PendingCancel, order.PartiallyFilledCancelled, order.Expired}
	spotPrice, spotSize := 70000.44, 0.00137199
	openPrice, openFilled := 99900.83, 0.01
	type fillTotal struct {
		tradeID string
		total   float64
	}
	for _, tc := range []struct {
		name    string
		orderID string
		// statuses holds each status the order can hold with its figures
		statuses []order.Status
		// d holds the order's execution figures too, which no fill's total takes
		d order.Detail
		// pages holds each page's fills, joined by commas
		pages []string
		// contract is the contract size given for a US futures fill sized in contracts, and 0 where none is to be asked for
		contract float64
		want     []fillTotal
	}{
		{
			name:     "a recorded spot sell's fill totals its price and amount",
			orderID:  "37f17b89-cd9e-41eb-9187-2df6aa72f895",
			statuses: filled,
			d:        order.Detail{Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: order.Sell, Type: order.Limit, Price: spotPrice, Amount: spotSize, ExecutedAmount: spotSize, AverageExecutedPrice: spotPrice, Cost: 96.0399036756, Fee: 0.3841596147024},
			pages:    []string{`{"entry_id":"f8b3aa2ba0825457bad20056c52cbe51177af5dd2f66dc55445640f95658f1f3","trade_id":"d006d1e0-cf64-4cdf-8fe1-8441221cd96f","order_id":"37f17b89-cd9e-41eb-9187-2df6aa72f895","trade_time":"2024-06-27T20:32:06.568973Z","trade_type":"FILL","price":"70000.44","size":"0.00137199","commission":"0.3841596147024","product_id":"BTC-USD","sequence_timestamp":"2024-06-27T20:32:06.574070Z","liquidity_indicator":"MAKER","size_in_quote":false,"user_id":"eec99928-3d46-5b38-a1ca-122d0e5fb7f0","side":"SELL","retail_portfolio_id":"eec99928-3d46-5b38-a1ca-122d0e5fb7f0","fillSource":"FILL_SOURCE_UNKNOWN","commission_detail_total":null,"option_legs":[],"order_data_source":"ORDER_DATA_SOURCE_UNKNOWN","future_legs":[],"realized_pl":"","product_type":"UNKNOWN_PRODUCT_TYPE"}`},
			want:     []fillTotal{{"d006d1e0-cf64-4cdf-8fe1-8441221cd96f", spotPrice * spotSize}},
		},
		{
			name:     "a recorded spot buy of one BTC totals its price and amount",
			orderID:  "439e8aa4-47ab-48f6-bb44-33907960e92f",
			statuses: filled,
			d:        order.Detail{Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 60100, Amount: 1, ExecutedAmount: 1, AverageExecutedPrice: 60000.44, Cost: 60000.44, Fee: 480.00352},
			pages:    []string{`{"entry_id":"49e5397c27030f629a3f02c8a359022fa295b96681e1a630b4dd94eca3837582","trade_id":"0b639999-60d1-4b9c-bf2e-90b3b5f48dfd","order_id":"439e8aa4-47ab-48f6-bb44-33907960e92f","trade_time":"2024-06-18T19:59:10.102220957Z","trade_type":"FILL","price":"60000.44","size":"1","commission":"480.00352","product_id":"BTC-USD","sequence_timestamp":"2024-06-18T19:59:10.111915Z","liquidity_indicator":"UNKNOWN_LIQUIDITY_INDICATOR","size_in_quote":false,"user_id":"eec99928-3d46-5b38-a1ca-122d0e5fb7f0","side":"BUY","retail_portfolio_id":"eec99928-3d46-5b38-a1ca-122d0e5fb7f0","fillSource":"FILL_SOURCE_UNKNOWN","commission_detail_total":null,"option_legs":[],"order_data_source":"ORDER_DATA_SOURCE_UNKNOWN","future_legs":[],"realized_pl":"","product_type":"UNKNOWN_PRODUCT_TYPE"}`},
			want:     []fillTotal{{"0b639999-60d1-4b9c-bf2e-90b3b5f48dfd", 60000.44}},
		},
		{
			name:     "a spot market buy's fills over two pages each total their own price and amount",
			orderID:  spotOrderID,
			statuses: filled,
			d:        order.Detail{Pair: currency.NewPair(currency.BTC, currency.USDC), AssetType: asset.Spot, Side: order.Buy, Type: order.Market, Amount: 1, ExecutedAmount: 1, AverageExecutedPrice: 60075, Cost: 60075, Fee: 0.6},
			pages: []string{
				fill(spotOrderID, "BTC-USDC", "e1", "t1", tradeTypeFill, "60000", "0.5", LiquidityIndicatorTaker, "BUY", false) + "," + fill(spotOrderID, "BTC-USDC", "e2", "t2", tradeTypeFill, "60100", "0.25", LiquidityIndicatorTaker, "BUY", false),
				fill(spotOrderID, "BTC-USDC", "e3", "t3", tradeTypeFill, "60200", "0.25", LiquidityIndicatorTaker, "BUY", false),
			},
			want: []fillTotal{{"t1", 30000}, {"t2", 15025}, {"t3", 15050}},
		},
		{
			name:     "a spot market sell's only fill totals its price and amount, with a page without fills after it",
			orderID:  spotOrderID,
			statuses: filled,
			d:        order.Detail{Pair: currency.NewPair(currency.BTC, currency.USDC), AssetType: asset.Spot, Side: order.Sell, Type: order.Market, Amount: 0.5, ExecutedAmount: 0.5, AverageExecutedPrice: 60000, Cost: 30000, Fee: 0.2},
			pages:    []string{fill(spotOrderID, "BTC-USDC", "e1", "t1", tradeTypeFill, "60000", "0.5", LiquidityIndicatorTaker, "SELL", false), ""},
			want:     []fillTotal{{"t1", 30000}},
		},
		{
			// testdata's open order c6981abf, 0.01 of its 0.05 BTC filled in one fill, rebuilt here from the order's figures,
			// which report a cost a float64 step from its average price times its filled size
			name:     "a recorded partly executed spot limit buy's only fill totals its price and amount",
			orderID:  "c6981abf-a8b4-4209-b33f-2aa6ee8cd72f",
			statuses: partlyExecuted,
			d:        order.Detail{Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: openPrice, Amount: 0.05, ExecutedAmount: openFilled, RemainingAmount: 0.04, AverageExecutedPrice: openPrice, Cost: 999.0083, Fee: 0.69930581},
			pages:    []string{`{"entry_id":"e4","trade_id":"t4","order_id":"c6981abf-a8b4-4209-b33f-2aa6ee8cd72f","trade_time":"2024-12-11T18:36:14.410774Z","trade_type":"FILL","price":"99900.83","size":"0.01","commission":"0.69930581","product_id":"BTC-USD","liquidity_indicator":"MAKER","size_in_quote":false,"side":"BUY"}`},
			want:     []fillTotal{{"t4", openPrice * openFilled}},
		},
		{
			name:     "a partly executed US futures stop-limit sell's fills total their contracts' value",
			orderID:  stopLimitOrderID,
			statuses: partlyExecuted,
			d:        order.Detail{AssetType: asset.Futures, Side: order.Sell, Type: order.StopLimit, Price: 82110, TriggerPrice: 82150, Amount: 4, ExecutedAmount: 3, RemainingAmount: 1, AverageExecutedPrice: 82110, Cost: 2463.3, Fee: 0.4},
			pages: []string{
				fill(stopLimitOrderID, "", "e5", "t5", "", "82110", "1", LiquidityIndicatorMaker, "SELL", false),
				fill(stopLimitOrderID, "", "e6", "t6", tradeTypeFill, "82110", "2", LiquidityIndicatorMaker, "SELL", false),
			},
			contract: 0.01,
			want:     []fillTotal{{"t5", 82110 * 1 * 0.01}, {"t6", 82110 * 2 * 0.01}},
		},
		{
			name:     "a US futures market buy's only fill totals its contracts' value",
			orderID:  marketBuyOrderID,
			statuses: filled,
			d:        order.Detail{Pair: testFuturesPair, AssetType: asset.Futures, Side: order.Buy, Type: order.Market, Amount: 2, ExecutedAmount: 2, AverageExecutedPrice: 80000, Cost: 1600, Fee: 0.2},
			pages:    []string{fill(marketBuyOrderID, "", "e7", "t7", tradeTypeFill, "80000", "2", LiquidityIndicatorTaker, "BUY", false)},
			contract: 0.01,
			want:     []fillTotal{{"t7", 1600}},
		},
		{
			name:     "a US futures market buy's only fill of whole BNB contracts totals its price and contracts",
			orderID:  marketBuyOrderID,
			statuses: filled,
			d:        order.Detail{Pair: currency.NewPairWithDelimiter("BNB", "20DEC30-CDE", currency.DashDelimiter), AssetType: asset.Futures, Side: order.Buy, Type: order.Market, Amount: 4, ExecutedAmount: 4, AverageExecutedPrice: 507.4, Cost: 2029.6, Fee: 0.2},
			pages:    []string{fill(marketBuyOrderID, "", "e7", "t7", tradeTypeFill, "507.4", "4", LiquidityIndicatorTaker, "BUY", false)},
			contract: 1,
			want:     []fillTotal{{"t7", 507.4 * 4}},
		},
		{
			name:     "a US futures market sell's only fill of an ether contract totals its value",
			orderID:  etherOrderID,
			statuses: filled,
			d:        order.Detail{Pair: currency.NewPairWithDelimiter("ET", "30OCT26-CDE", currency.DashDelimiter), AssetType: asset.Futures, Side: order.Sell, Type: order.Market, Amount: 1, ExecutedAmount: 1, AverageExecutedPrice: 2450, Cost: 245, Fee: 0.2},
			pages:    []string{fill(etherOrderID, "", "e8", "t8", tradeTypeFill, "2450", "1", LiquidityIndicatorTaker, "SELL", false)},
			contract: 0.1,
			want:     []fillTotal{{"t8", 2450 * 0.1}},
		},
		{
			name:     "a quote-sized US futures market buy's fills total their quote sizes",
			orderID:  quoteOrderID,
			statuses: filled,
			d:        order.Detail{Pair: testFuturesPair, AssetType: asset.Futures, Side: order.Buy, Type: order.Market, QuoteAmount: 40010, Amount: 0.5, ExecutedAmount: 0.5, AverageExecutedPrice: 80020, Cost: 40010, Fee: 0.4},
			pages:    []string{fill(quoteOrderID, "", "e9", "t9", tradeTypeFill, "80000", "20000", LiquidityIndicatorTaker, "BUY", true) + "," + fill(quoteOrderID, "", "e10", "t10", tradeTypeFill, "80040", "20010", LiquidityIndicatorTaker, "BUY", true)},
			want:     []fillTotal{{"t9", 20000}, {"t10", 20010}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, status := range tc.statuses {
				t.Run(status.String(), func(t *testing.T) {
					t.Parallel()
					ex := listFills(t, tc.orderID, tc.pages)
					d := tc.d
					d.OrderID, d.Status = tc.orderID, status
					trades, err := ex.orderTrades(t.Context(), &d, func() (float64, error) {
						assert.NotZero(t, tc.contract, "orderTrades should ask for a contract size only for a US futures fill sized in contracts")
						return tc.contract, nil
					})
					require.NoError(t, err, "orderTrades must not error")
					got := make([]fillTotal, len(trades))
					for i := range trades {
						got[i] = fillTotal{trades[i].TID, trades[i].Total}
					}
					assert.Equal(t, tc.want, got, "orderTrades should report each fill's trade ID and total")
				})
			}
		})
	}
}

func TestOrderConfigurationValues(t *testing.T) {
	t.Parallel()
	end := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		c    *OrderConfiguration
		exp  orderConfiguration
	}{
		{"nil", nil, orderConfiguration{}},
		{"empty", &OrderConfiguration{}, orderConfiguration{}},
		{"market_market_ioc", &OrderConfiguration{MarketMarketIOC: &MarketMarketIOC{BaseSize: 1, QuoteSize: 2}}, orderConfiguration{baseSize: 1, quoteSize: 2}},
		{"market_market_fok", &OrderConfiguration{MarketMarketFOK: &MarketMarketFOK{BaseSize: 1}}, orderConfiguration{baseSize: 1}},
		{"sor_limit_ioc", &OrderConfiguration{SORLimitIOC: &SORLimitIOC{BaseSize: 1, LimitPrice: 3}}, orderConfiguration{baseSize: 1, limitPrice: 3}},
		{"limit_limit_gtc", &OrderConfiguration{LimitLimitGTC: &LimitLimitGTC{BaseSize: 1, LimitPrice: 3, PostOnly: true}}, orderConfiguration{baseSize: 1, limitPrice: 3, postOnly: true}},
		{"limit_limit_gtd", &OrderConfiguration{LimitLimitGTD: &LimitLimitGTD{QuoteSize: 2, LimitPrice: 3, EndTime: end, PostOnly: true}}, orderConfiguration{quoteSize: 2, limitPrice: 3, endTime: end, postOnly: true}},
		{"limit_limit_fok", &OrderConfiguration{LimitLimitFOK: &LimitLimitFOK{BaseSize: 1, LimitPrice: 3}}, orderConfiguration{baseSize: 1, limitPrice: 3}},
		{"twap_limit_gtd", &OrderConfiguration{TWAPLimitGTD: &TWAPLimitGTD{BaseSize: 1, LimitPrice: 3, EndTime: end}}, orderConfiguration{baseSize: 1, limitPrice: 3, endTime: end}},
		{"stop_limit_stop_limit_gtc", &OrderConfiguration{StopLimitStopLimitGTC: &StopLimitStopLimitGTC{BaseSize: 1, LimitPrice: 3, StopPrice: 4}}, orderConfiguration{baseSize: 1, limitPrice: 3, stopPrice: 4}},
		{"stop_limit_stop_limit_gtd", &OrderConfiguration{StopLimitStopLimitGTD: &StopLimitStopLimitGTD{BaseSize: 1, LimitPrice: 3, StopPrice: 4, EndTime: end}}, orderConfiguration{baseSize: 1, limitPrice: 3, stopPrice: 4, endTime: end}},
		{"trigger_bracket_gtc", &OrderConfiguration{TriggerBracketGTC: &TriggerBracketGTC{BaseSize: 1, LimitPrice: 3, StopTriggerPrice: 4}}, orderConfiguration{baseSize: 1, limitPrice: 3, stopPrice: 4}},
		{"trigger_bracket_gtd", &OrderConfiguration{TriggerBracketGTD: &TriggerBracketGTD{BaseSize: 1, LimitPrice: 3, StopTriggerPrice: 4, EndTime: end}}, orderConfiguration{baseSize: 1, limitPrice: 3, stopPrice: 4, endTime: end}},
		{"scaled_limit_gtc", &OrderConfiguration{ScaledLimitGTC: &ScaledLimitGTC{BaseSize: 1, QuoteSize: 2}}, orderConfiguration{baseSize: 1, quoteSize: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, orderConfigurationValues(tc.c), "orderConfigurationValues should read %+v", tc.c)
		})
	}
}

func TestOrderDetail(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	created := time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)
	filled := created.Add(time.Minute)
	o := &Order{
		OrderID:            "order",
		ProductID:          "BTC-USD",
		ProductType:        ProductTypeSpot,
		OrderConfiguration: &OrderConfiguration{LimitLimitGTC: &LimitLimitGTC{BaseSize: 2, LimitPrice: 100, PostOnly: true}},
		Side:               OrderSideBuy,
		ClientOrderID:      "client",
		Status:             OrderStatusFilled,
		TimeInForce:        TimeInForceGoodUntilCancelled,
		CreatedTime:        created,
		FilledSize:         2,
		AverageFilledPrice: 99,
		FilledValue:        198,
		TotalFees:          1.2,
		OrderType:          OrderTypeLimit,
		Settled:            true,
		LastFillTime:       filled,
		LastUpdateTime:     filled,
		Leverage:           1,
		MarginType:         OrderMarginTypeUnknown,
		RetailPortfolioID:  "portfolio",
	}
	d, err := ex.orderDetail(o, ex.orderSizes.stamp())
	require.NoError(t, err, "orderDetail must not error")
	assert.Equal(t, &order.Detail{
		Exchange:             ex.Name,
		OrderID:              "order",
		ClientOrderID:        "client",
		AccountID:            "portfolio",
		Pair:                 currency.NewBTCUSD(),
		AssetType:            asset.Spot,
		Side:                 order.Buy,
		Type:                 order.Limit,
		Status:               order.Filled,
		TimeInForce:          order.GoodTillCancel | order.PostOnly,
		Price:                100,
		Amount:               2,
		ExecutedAmount:       2,
		AverageExecutedPrice: 99,
		Cost:                 198,
		Fee:                  1.2,
		Leverage:             1,
		Date:                 created,
		CloseTime:            filled,
		LastUpdated:          filled,
	}, d, "orderDetail should convert a filled limit order")
	// The user channel reports no order's size, so a live order's is recorded from the list, and a closed one's forgotten
	live := *o
	live.Status, live.Settled, live.FilledSize = OrderStatusOpen, false, 0
	_, err = ex.orderDetail(&live, ex.orderSizes.stamp())
	require.NoError(t, err, "orderDetail must not error for an open order")
	size, ok := ex.orderSizes.get("order")
	require.True(t, ok, "orderDetail must record a live order's size")
	assert.Equal(t, 2.0, size.base, "orderDetail should record a live order's base size")
	// A size recorded since the list was asked for, by an edit, is newer than the list's
	listed := ex.orderSizes.stamp()
	ex.orderSizes.set("order", 3, 0)
	_, err = ex.orderDetail(&live, listed)
	require.NoError(t, err, "orderDetail must not error for an order listed before its edit")
	size, _ = ex.orderSizes.get("order")
	assert.Equal(t, 3.0, size.base, "orderDetail should keep a size recorded after the list was asked for")
	_, err = ex.orderDetail(o, ex.orderSizes.stamp())
	require.NoError(t, err, "orderDetail must not error")
	_, ok = ex.orderSizes.get("order")
	assert.False(t, ok, "orderDetail should forget a closed order's size")
	assert.Equal(t, 2.0, ex.orderSizes.closedSize("order"), "orderDetail should keep the base size the list gave a closed order the record held")
	// Coinbase reports no time an order was cancelled, and an expired order closed at its end time
	cancelled := *o
	cancelled.Status, cancelled.Settled, cancelled.FilledSize = OrderStatusCancelled, false, 0
	d, err = ex.orderDetail(&cancelled, ex.orderSizes.stamp())
	require.NoError(t, err, "orderDetail must not error for a cancelled order")
	assert.Zero(t, d.CloseTime, "orderDetail should leave a cancelled order's close time unknown")
	partlyFilled := *o
	partlyFilled.Status, partlyFilled.FilledSize = OrderStatusCancelled, 1
	d, err = ex.orderDetail(&partlyFilled, ex.orderSizes.stamp())
	require.NoError(t, err, "orderDetail must not error for a partly filled cancelled order")
	assert.Zero(t, d.CloseTime, "orderDetail should not close a cancelled order at its last fill, which came before its cancellation")
	end := created.Add(time.Hour)
	expired := cancelled
	expired.Status = OrderStatusExpired
	expired.OrderConfiguration = &OrderConfiguration{LimitLimitGTD: &LimitLimitGTD{BaseSize: 2, LimitPrice: 100, EndTime: end}}
	d, err = ex.orderDetail(&expired, ex.orderSizes.stamp())
	require.NoError(t, err, "orderDetail must not error for an expired order")
	assert.Equal(t, end, d.CloseTime, "orderDetail should close an expired order at its end time")
	quoteSized := *o
	quoteSized.OrderConfiguration = &OrderConfiguration{MarketMarketIOC: &MarketMarketIOC{QuoteSize: 100}}
	quoteSized.SizeInQuote = true
	d, err = ex.orderDetail(&quoteSized, ex.orderSizes.stamp())
	require.NoError(t, err, "orderDetail must not error for an order sized in the quote currency")
	assert.Zero(t, d.RemainingAmount, "orderDetail should report no remaining base amount for an order sized in the quote currency")
	assert.Equal(t, 2.0, d.Amount, "orderDetail should take the base amount a filled order sized in the quote currency alone executed as its size")
	quoteMarket := quoteSized
	quoteMarket.OrderType, quoteMarket.TimeInForce, quoteMarket.FilledSize = OrderTypeMarket, TimeInForceImmediateOrCancel, 0.001
	d, err = ex.orderDetail(&quoteMarket, ex.orderSizes.stamp())
	require.NoError(t, err, "orderDetail must not error for a market order sized in the quote currency")
	assert.Equal(t, 0.001, d.Amount, "orderDetail should take the base amount a filled market order sized in the quote currency executed as its size")
	quoteLimit := quoteSized
	quoteLimit.OrderConfiguration, quoteLimit.FilledSize, quoteLimit.FilledValue, quoteLimit.AverageFilledPrice = &OrderConfiguration{LimitLimitGTC: &LimitLimitGTC{QuoteSize: 100, LimitPrice: 100000}}, 0.001, 99, 99000
	d, err = ex.orderDetail(&quoteLimit, ex.orderSizes.stamp())
	require.NoError(t, err, "orderDetail must not error for a limit order sized in the quote currency")
	assert.Equal(t, 0.001, d.Amount, "orderDetail should take the base amount a filled limit order sized in the quote currency executed as its size")
	undecoded := *o
	undecoded.OrderConfiguration = &OrderConfiguration{}
	d, err = ex.orderDetail(&undecoded, ex.orderSizes.stamp())
	require.NoError(t, err, "orderDetail must not error for an order whose configuration it does not decode")
	assert.Equal(t, 2.0, d.Amount, "orderDetail should take the base amount a filled order whose configuration it does not decode executed as its size")
	quoteCancelled := quoteSized
	quoteCancelled.Status = OrderStatusCancelled
	d, err = ex.orderDetail(&quoteCancelled, ex.orderSizes.stamp())
	require.NoError(t, err, "orderDetail must not error for a cancelled order sized in the quote currency")
	assert.Zero(t, d.Amount, "orderDetail should report no base size for a cancelled order sized in the quote currency")
	dust := *o
	dust.FilledSize = 1.99999999
	d, err = ex.orderDetail(&dust, ex.orderSizes.stamp())
	require.NoError(t, err, "orderDetail must not error for a filled order leaving dust")
	assert.Equal(t, 2.0, d.Amount, "orderDetail should keep the base size of a filled order leaving dust")
	// The cases share ex and its size record in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name   string
		broken Order
	}{
		{"equity product", Order{ProductType: ProductTypeEquity}},
		{"malformed product ID", Order{ProductType: ProductTypeSpot, ProductID: "BTCUSD!", Side: OrderSideBuy}},
		{"unknown side", Order{ProductType: ProductTypeSpot, ProductID: "BTC-USD", Side: "SIDEWAYS"}},
		{"unknown order type", Order{ProductType: ProductTypeSpot, ProductID: "BTC-USD", Side: OrderSideBuy, OrderType: "TELEPORT"}},
		{"unknown status", Order{ProductType: ProductTypeSpot, ProductID: "BTC-USD", Side: OrderSideBuy, OrderType: OrderTypeLimit, Status: "SLEEPING"}},
		{"unknown time in force", Order{ProductType: ProductTypeSpot, ProductID: "BTC-USD", Side: OrderSideBuy, OrderType: OrderTypeLimit, Status: OrderStatusOpen, TimeInForce: "GOOD_UNTIL_LUNCH"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broken := tc.broken
			_, err := ex.orderDetail(&broken, ex.orderSizes.stamp())
			assert.Errorf(t, err, "orderDetail should error for %+v", broken)
		})
	}
	t.Run("refuses a product ID it cannot read as a pair", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		unreadable := *o
		unreadable.ProductID = ""
		d, err := ex.orderDetail(&unreadable, ex.orderSizes.stamp())
		assert.ErrorIs(t, err, currency.ErrCreatingPair, "orderDetail should refuse a product ID it cannot read as a pair")
		assert.Nil(t, d, "orderDetail should return no order for a product ID it cannot read as a pair")
	})
	for _, tc := range []struct {
		marginType string
		exp        margin.Type
	}{
		{OrderMarginTypeCross, margin.Multi},
		{OrderMarginTypeIsolated, margin.Isolated},
	} {
		t.Run("reports a "+tc.marginType+" order's margin type", func(t *testing.T) {
			t.Parallel()
			ex := newWrapperTestExchange(t)
			future := *o
			future.ProductID, future.ProductType, future.MarginType = testDatedFuture.String(), ProductTypeFuture, tc.marginType
			d, err := ex.orderDetail(&future, ex.orderSizes.stamp())
			require.NoErrorf(t, err, "orderDetail must not error for a %s order", tc.marginType)
			assert.Equalf(t, tc.exp, d.MarginType, "orderDetail should report a %s order's margin type", tc.marginType)
		})
	}
	t.Run("reports a futures order's leverage", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		future := *o
		future.ProductID, future.ProductType, future.MarginType, future.Leverage = testDatedFuture.String(), ProductTypeFuture, OrderMarginTypeCross, 5
		d, err := ex.orderDetail(&future, ex.orderSizes.stamp())
		require.NoError(t, err, "orderDetail must not error for a futures order")
		assert.Equal(t, 5.0, d.Leverage, "orderDetail should report a futures order's leverage")
	})
}

func TestGetActiveOrders(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	_, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Options, Side: order.AnySide, Type: order.AnyType})
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetActiveOrders must refuse an asset Coinbase does not trade")
	t.Run("returns each asset's open orders", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
		skipPrivateDerivativesWhileRecording(t, ex)
		// The cases share ex in order, so each also checks that a call keeps nothing from the last
		for _, a := range []asset.Item{asset.Spot, asset.USDCMarginedFutures} {
			t.Run(a.String(), func(t *testing.T) {
				orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: a, Side: order.AnySide, Type: order.AnyType})
				require.NoErrorf(t, err, "GetActiveOrders must not error for %s", a)
				for i := range orders {
					assert.Equalf(t, a, orders[i].AssetType, "GetActiveOrders should return only %s orders", a)
				}
				if mockTests {
					assert.NotEmptyf(t, orders, "GetActiveOrders should return the recorded %s orders", a)
				}
			})
		}
	})
	t.Run("lists an order held in its speed bump as open", func(t *testing.T) {
		t.Parallel()
		ex, _ := newDerivativesMethodServer(t, func(receivedJSONRPC) string {
			return `{"jsonrpc":"2.0","result":[{"order_id":"USDC-11","order_state":"speed_bumped","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":95000,"amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000}]}`
		})
		orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDCMarginedFutures, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetActiveOrders must not error for an order held in its speed bump")
		require.Len(t, orders, 1, "GetActiveOrders must return the order held in its speed bump")
		assert.Equal(t, order.Open, orders[0].Status, "GetActiveOrders should report an order held in its speed bump as open")
	})
	t.Run("filters the gateway's open orders", func(t *testing.T) {
		t.Parallel()
		ex, sent := newDerivativesMethodServer(t, func(receivedJSONRPC) string {
			return `{"jsonrpc":"2.0","result":` + testWrapperDerivativesOpenOrders + `}`
		})
		// The cases share ex and the requests it records in order, as each reads those sent since the last
		for _, tc := range []struct {
			name string
			req  order.MultiOrderRequest
			exp  []string
		}{
			// The isolated margin subaccounts' orders of a pair are among its open orders
			{"pair", order.MultiOrderRequest{Pairs: currency.Pairs{testUSDCPerpetual}, Side: order.AnySide}, []string{"USDC-1", "USDC-2", "USDC-3", "USDC-4", "USDC-5"}},
			{"isolated", order.MultiOrderRequest{MarginType: margin.Isolated, Side: order.AnySide}, []string{"USDC-3", "USDC-6"}},
			{"cross margin sell", order.MultiOrderRequest{MarginType: margin.Multi, Side: order.Sell}, []string{"USDC-2"}},
			{"sell", order.MultiOrderRequest{Side: order.Sell}, []string{"USDC-2"}},
			{"ask", order.MultiOrderRequest{Side: order.Ask}, []string{"USDC-2"}},
			{"short", order.MultiOrderRequest{Side: order.Short}, []string{"USDC-2"}},
			{"buy", order.MultiOrderRequest{Side: order.Buy}, []string{"USDC-1", "USDC-3", "USDC-4", "USDC-5", "USDC-6"}},
			{"bid", order.MultiOrderRequest{Side: order.Bid}, []string{"USDC-1", "USDC-3", "USDC-4", "USDC-5", "USDC-6"}},
			{"long", order.MultiOrderRequest{Side: order.Long}, []string{"USDC-1", "USDC-3", "USDC-4", "USDC-5", "USDC-6"}},
			{"post only", order.MultiOrderRequest{TimeInForce: order.PostOnly, Side: order.AnySide}, []string{"USDC-5"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				req := tc.req
				req.AssetType, req.Type = asset.USDCMarginedFutures, order.AnyType
				orders, err := ex.GetActiveOrders(t.Context(), &req)
				require.NoErrorf(t, err, "GetActiveOrders must not error for the %s orders", tc.name)
				assert.ElementsMatchf(t, tc.exp, orderIDs(orders), "GetActiveOrders should return the %s orders", tc.name)
				requests := sent()
				require.Lenf(t, requests, 1, "GetActiveOrders must list the open orders once for the %s orders", tc.name)
				assert.Equalf(t, "private/get_open_orders", requests[0].Method, "GetActiveOrders should list every open order for the %s orders", tc.name)
				assert.JSONEqf(t, `{"kind":"future","include_isolated":true}`, string(requests[0].Params), "GetActiveOrders should include the isolated margin subaccounts' orders for the %s orders", tc.name)
			})
		}
		orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDCMarginedFutures, Pairs: currency.Pairs{testUSDCPerpetual}, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetActiveOrders must not error")
		for _, o := range orders {
			exp := margin.Multi
			if o.OrderID == "USDC-3" {
				exp = margin.Isolated
			}
			assert.Equalf(t, exp, o.MarginType, "GetActiveOrders should report order %s's margin type", o.OrderID)
		}
	})
	for _, tc := range []struct {
		orderType order.Type
		exp       string
	}{
		// The gateway places a take profit order as a take profit limit order
		{order.TakeProfit, "USDC-12"},
		{order.TakeProfitLimit, "USDC-12"},
		{order.TakeProfitMarket, "USDC-13"},
	} {
		t.Run("returns the gateway's "+tc.orderType.String()+" orders alone", func(t *testing.T) {
			t.Parallel()
			ex, _ := newDerivativesMethodServer(t, func(receivedJSONRPC) string {
				return `{"jsonrpc":"2.0","result":` + testDerivativesTakeProfitOrders + `}`
			})
			orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDCMarginedFutures, Side: order.AnySide, Type: tc.orderType})
			require.NoErrorf(t, err, "GetActiveOrders must not error for %s orders", tc.orderType)
			assert.Equalf(t, []string{tc.exp}, orderIDs(orders), "GetActiveOrders should return the %s order alone", tc.orderType)
		})
	}
	t.Run("reports Advanced Trade orders whose cancellation is queued", func(t *testing.T) {
		t.Parallel()
		advancedTradeOrder := func(id, status string) string {
			return `{"order_id":"` + id + `","product_id":"BTC-USD","product_type":"SPOT","side":"BUY","status":"` + status + `","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"80000"}}}`
		}
		var statuses [][]string
		var mu sync.Mutex
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requested := r.URL.Query()["order_status"]
			mu.Lock()
			statuses = append(statuses, requested)
			mu.Unlock()
			body := `{"orders":[` + advancedTradeOrder("open-1", OrderStatusCancelQueued) + `,` + advancedTradeOrder("cancel-queued-2", OrderStatusCancelQueued) + `],"has_next":false,"cursor":""}`
			_, err := w.Write([]byte(body))
			assert.NoError(t, err, "writing the response should not error")
		}))
		orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetActiveOrders must not error")
		assert.Equal(t, []string{"open-1", "cancel-queued-2"}, orderIDs(orders), "GetActiveOrders should return the open and the queued orders once each")
		require.Len(t, orders, 2, "GetActiveOrders must return both orders")
		assert.Equal(t, order.PendingCancel, orders[0].Status, "GetActiveOrders should report an open order whose cancellation is queued pending cancellation")
		assert.Equal(t, order.PendingCancel, orders[1].Status, "GetActiveOrders should report an order whose cancellation is queued pending cancellation")
		assert.Equal(t, [][]string{{OrderStatusOpen, OrderStatusPending, OrderStatusQueued, OrderStatusEditQueued, OrderStatusCancelQueued}}, statuses, "GetActiveOrders should list every live status in one request")
	})
	t.Run("lists the open orders apart once the combined list is refused", func(t *testing.T) {
		t.Parallel()
		advancedTradeOrder := func(id, status string) string {
			return `{"order_id":"` + id + `","product_id":"BTC-USD","product_type":"SPOT","side":"BUY","status":"` + status + `","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"80000"}}}`
		}
		liveStatuses := []string{OrderStatusOpen, OrderStatusPending, OrderStatusQueued, OrderStatusEditQueued, OrderStatusCancelQueued}
		for _, tc := range []struct {
			name     string
			refusal  string
			code     int
			fallback bool
		}{
			// Coinbase's earlier documentation refused OPEN listed with other statuses
			{"invalid argument", `{"error":"INVALID_ARGUMENT","error_details":"order_status OPEN cannot be combined with other statuses","message":"order_status OPEN cannot be combined with other statuses"}`, http.StatusBadRequest, true},
			{"another failure", `{"error":"UNAVAILABLE","message":"try again"}`, http.StatusServiceUnavailable, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var mu sync.Mutex
				var statuses [][]string
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requested := r.URL.Query()["order_status"]
					mu.Lock()
					statuses = append(statuses, requested)
					mu.Unlock()
					var body string
					switch {
					case slices.Equal(requested, liveStatuses):
						http.Error(w, tc.refusal, tc.code)
						return
					case slices.Equal(requested, liveStatuses[1:]):
						body = `{"orders":[` + advancedTradeOrder("pending-1", OrderStatusPending) + `,` + advancedTradeOrder("cancel-queued-2", OrderStatusCancelQueued) + `],"has_next":false,"cursor":""}`
					case slices.Equal(requested, []string{OrderStatusOpen}):
						// The pending order once it was accepted between the lists, and an order open throughout
						body = `{"orders":[` + advancedTradeOrder("pending-1", OrderStatusOpen) + `,` + advancedTradeOrder("open-3", OrderStatusOpen) + `],"has_next":false,"cursor":""}`
					default:
						assert.Failf(t, "GetActiveOrders should only list live statuses", "listed %v with the %s", requested, tc.name)
						http.Error(w, `{"error":"INVALID_ARGUMENT","message":"unexpected statuses"}`, http.StatusBadRequest)
						return
					}
					_, err := w.Write([]byte(body))
					assert.NoError(t, err, "writing the response should not error")
				}))
				orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
				mu.Lock()
				requested := slices.Clone(statuses)
				mu.Unlock()
				if !tc.fallback {
					assert.ErrorIsf(t, err, request.ErrAuthRequestFailed, "GetActiveOrders should return the error with %s", tc.name)
					assert.Equalf(t, [][]string{liveStatuses}, requested, "GetActiveOrders should not list again after %s", tc.name)
					return
				}
				require.NoErrorf(t, err, "GetActiveOrders must not error once the combined list is refused with %s", tc.name)
				assert.Equalf(t, []string{"pending-1", "cancel-queued-2", "open-3"}, orderIDs(orders), "GetActiveOrders should return the queued and the open orders once each with %s", tc.name)
				require.Lenf(t, orders, 3, "GetActiveOrders must return every order with %s", tc.name)
				assert.Equalf(t, order.Open, orders[0].Status, "GetActiveOrders should report the newer state of an order in both lists with %s", tc.name)
				assert.Equalf(t, [][]string{liveStatuses, liveStatuses[1:], {OrderStatusOpen}}, requested, "GetActiveOrders should list the open orders after the other live ones once the combined list is refused with %s", tc.name)
			})
		}
	})
	t.Run("refuses a request it cannot list orders for", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *order.MultiOrderRequest
			err  error
		}{
			{"nil request", nil, order.ErrGetOrdersRequestIsNil},
			{"request without a side", &order.MultiOrderRequest{AssetType: asset.Spot, Type: order.AnyType}, order.ErrSideIsInvalid},
			{"request without a type", &order.MultiOrderRequest{AssetType: asset.USDCMarginedFutures, Side: order.AnySide}, order.ErrUnrecognisedOrderType},
			{"request naming an empty pair", &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{currency.EMPTYPAIR}, Side: order.AnySide, Type: order.AnyType}, currency.ErrCurrencyPairEmpty},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, requested := newNoOrdersServerExchange(t)
				_, err := ex.GetActiveOrders(t.Context(), tc.req)
				assert.ErrorIsf(t, err, tc.err, "GetActiveOrders should refuse a %s", tc.name)
				assert.Emptyf(t, requested(), "GetActiveOrders should list no orders for a %s", tc.name)
			})
		}
	})
	t.Run("returns the gateway's refusal to list the open orders", func(t *testing.T) {
		t.Parallel()
		ex, sent := newDerivativesMethodServer(t, func(receivedJSONRPC) string {
			return `{"jsonrpc":"2.0","error":{"code":-32603,"message":"Internal error"}}`
		})
		orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDCMarginedFutures, Side: order.AnySide, Type: order.AnyType})
		var derivativesErr *DerivativesError
		require.ErrorAs(t, err, &derivativesErr, "GetActiveOrders must return the gateway's refusal")
		assert.Equal(t, &DerivativesError{Code: -32603, Message: "Internal error"}, derivativesErr, "GetActiveOrders should return the error the gateway reports")
		assert.Empty(t, orders, "GetActiveOrders should return no orders with the refusal")
		assert.Equal(t, []string{`private/get_open_orders {"kind":"future","include_isolated":true}`}, describedRequests(sent()), "GetActiveOrders should list the open orders once")
	})
	t.Run("returns the error of an order it cannot read", func(t *testing.T) {
		t.Parallel()
		// iceberg is an order type this package does not recognise; each list holds a readable order before it
		const advancedTradeOrders = `{"orders":[` +
			`{"order_id":"open-1","product_id":"BTC-USD","product_type":"SPOT","side":"BUY","status":"OPEN","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"80000"}}},` +
			`{"order_id":"iceberg-2","product_id":"BTC-USD","product_type":"SPOT","side":"BUY","status":"OPEN","order_type":"ICEBERG","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"80000"}}}` +
			`],"has_next":false,"cursor":""}`
		const derivativesOrders = `{"jsonrpc":"2.0","result":[` +
			`{"order_id":"USDC-1","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000},` +
			`{"order_id":"USDC-2","order_state":"open","order_type":"iceberg","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000}` +
			`]}`
		for _, tc := range []struct {
			name string
			a    asset.Item
			body string
		}{
			{"Advanced Trade", asset.Spot, advancedTradeOrders},
			{"gateway", asset.USDCMarginedFutures, derivativesOrders},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				orders, err := newResponseServerExchange(t, tc.body).GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: tc.a, Side: order.AnySide, Type: order.AnyType})
				assert.ErrorIsf(t, err, order.ErrUnrecognisedOrderType, "GetActiveOrders should return the error of the %s order it cannot read", tc.name)
				assert.Emptyf(t, orders, "GetActiveOrders should return no %s orders with the error", tc.name)
			})
		}
	})
	t.Run("returns a separate list's failure once the combined list is refused", func(t *testing.T) {
		t.Parallel()
		advancedTradeOrder := func(id, status string) string {
			return `{"order_id":"` + id + `","product_id":"BTC-USD","product_type":"SPOT","side":"BUY","status":"` + status + `","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"80000"}}}`
		}
		liveStatuses := []string{OrderStatusOpen, OrderStatusPending, OrderStatusQueued, OrderStatusEditQueued, OrderStatusCancelQueued}
		for _, tc := range []struct {
			name    string
			refused []string
			exp     [][]string
		}{
			{"pending orders", liveStatuses[1:], [][]string{liveStatuses, liveStatuses[1:]}},
			{"open orders", []string{OrderStatusOpen}, [][]string{liveStatuses, liveStatuses[1:], {OrderStatusOpen}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var mu sync.Mutex
				var statuses [][]string
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requested := r.URL.Query()["order_status"]
					mu.Lock()
					statuses = append(statuses, requested)
					mu.Unlock()
					var body string
					switch {
					case slices.Equal(requested, liveStatuses):
						// The combined list is refused, so the statuses are listed apart
						http.Error(w, `{"error":"INVALID_ARGUMENT","error_details":"order_status OPEN cannot be combined with other statuses","message":"order_status OPEN cannot be combined with other statuses"}`, http.StatusBadRequest)
						return
					case slices.Equal(requested, tc.refused):
						http.Error(w, `{"error":"UNAVAILABLE","message":"try again"}`, http.StatusServiceUnavailable)
						return
					case slices.Equal(requested, liveStatuses[1:]):
						body = `{"orders":[` + advancedTradeOrder("pending-1", OrderStatusPending) + `],"has_next":false,"cursor":""}`
					case slices.Equal(requested, []string{OrderStatusOpen}):
						body = `{"orders":[` + advancedTradeOrder("open-2", OrderStatusOpen) + `],"has_next":false,"cursor":""}`
					default:
						assert.Failf(t, "GetActiveOrders should only list live statuses", "listed %v with the %s refused", requested, tc.name)
						http.Error(w, `{"error":"INVALID_ARGUMENT","message":"unexpected statuses"}`, http.StatusBadRequest)
						return
					}
					_, err := w.Write([]byte(body))
					assert.NoError(t, err, "writing the response should not error")
				}))
				orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
				var apiErr *APIError
				require.ErrorAsf(t, err, &apiErr, "GetActiveOrders must return the refusal of the %s", tc.name)
				assert.Equalf(t, &APIError{ErrorType: "UNAVAILABLE", Message: "try again"}, apiErr, "GetActiveOrders should return the error Coinbase reports for the %s", tc.name)
				assert.Emptyf(t, orders, "GetActiveOrders should return no orders once the %s are refused", tc.name)
				mu.Lock()
				requested := slices.Clone(statuses)
				mu.Unlock()
				assert.Equalf(t, tc.exp, requested, "GetActiveOrders should list nothing after the %s are refused", tc.name)
			})
		}
	})
	t.Run("lists the orders of every pair named", func(t *testing.T) {
		t.Parallel()
		// Coinbase lists the orders of the products asked for
		listed := map[string]string{
			"BTC-USD": `{"order_id":"btc-1","product_id":"BTC-USD","product_type":"SPOT","side":"BUY","status":"OPEN","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"80000"}}}`,
			"ETH-USD": `{"order_id":"eth-2","product_id":"ETH-USD","product_type":"SPOT","side":"BUY","status":"OPEN","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"3000"}}}`,
		}
		var mu sync.Mutex
		var productIDs [][]string
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requested := r.URL.Query()["product_ids"]
			mu.Lock()
			productIDs = append(productIDs, requested)
			mu.Unlock()
			orders := make([]string, 0, len(requested))
			for _, id := range requested {
				orders = append(orders, listed[id])
			}
			_, err := w.Write([]byte(`{"orders":[` + strings.Join(orders, ",") + `],"has_next":false,"cursor":""}`))
			assert.NoError(t, err, "writing the response should not error")
		}))
		orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSD(), testETHUSD}, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetActiveOrders must not error")
		assert.ElementsMatch(t, []string{"btc-1", "eth-2"}, orderIDs(orders), "GetActiveOrders should return the orders of each pair")
		mu.Lock()
		requested := slices.Clone(productIDs)
		mu.Unlock()
		assert.Equal(t, [][]string{{"BTC-USD", "ETH-USD"}}, requested, "GetActiveOrders should list the orders of each pair's product")
	})
	t.Run("returns the orders of a side however it is spelt", func(t *testing.T) {
		t.Parallel()
		liveStatuses := []string{OrderStatusOpen, OrderStatusPending, OrderStatusQueued, OrderStatusEditQueued, OrderStatusCancelQueued}
		// advancedTrade lists an asset's open orders in one list of two pages or, with split set, the open orders after the
		// others, once Coinbase refuses the combined list, the partly filled buy in both, pending and unfilled in the first
		advancedTrade := func(a asset.Item, split bool) func(*testing.T, func()) *Exchange {
			return func(t *testing.T, during func()) *Exchange {
				t.Helper()
				open := sideListingAdvancedTradeOrders(a, OrderStatusOpen, false)
				pending := sideListingAdvancedTradeOrders(a, OrderStatusPending, true)
				return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					during()
					assert.False(t, r.URL.Query().Has("order_side"), "GetActiveOrders should list the orders of both sides")
					var body string
					switch statuses := r.URL.Query()["order_status"]; {
					case r.URL.Path == "/api/v3/brokerage/orders/historical/batch" && slices.Equal(statuses, liveStatuses):
						if split {
							http.Error(w, `{"error":"INVALID_ARGUMENT","error_details":"order_status OPEN cannot be combined with other statuses","message":"order_status OPEN cannot be combined with other statuses"}`, http.StatusBadRequest)
							return
						}
						body = sideListingPage(t, r, open)
					case split && r.URL.Path == "/api/v3/brokerage/orders/historical/batch" && slices.Equal(statuses, liveStatuses[1:]):
						body = sideListingPage(t, r, pending[:2])
					case split && r.URL.Path == "/api/v3/brokerage/orders/historical/batch" && slices.Equal(statuses, []string{OrderStatusOpen}):
						body = sideListingPage(t, r, open[1:])
					default:
						assert.Failf(t, "GetActiveOrders should only list the asset's live orders", "requested %s with statuses %v", r.URL.Path, statuses)
						http.Error(w, `{"error":"INVALID_ARGUMENT","message":"unexpected request"}`, http.StatusBadRequest)
						return
					}
					_, err := w.Write([]byte(body))
					assert.NoError(t, err, "writing the response should not error")
				}))
			}
		}
		// gateway lists the open orders over HTTP or, with websocket set, over the gateway's authenticated websocket
		gateway := func(a asset.Item, websocket bool) func(*testing.T, func()) *Exchange {
			return func(t *testing.T, during func()) *Exchange {
				t.Helper()
				ex, _ := newSideListingGatewayExchange(t, sideListingGateway(t, a, false, during), websocket)
				return ex
			}
		}
		// refused answers every listing with a refusal
		refused := func(a asset.Item) func(*testing.T, func()) *Exchange {
			return func(t *testing.T, during func()) *Exchange {
				t.Helper()
				if isDerivativesAsset(a) {
					ex, _ := newDerivativesMethodServer(t, func(receivedJSONRPC) string {
						during()
						return `{"jsonrpc":"2.0","error":{"code":13009,"message":"unauthorized"}}`
					})
					return ex
				}
				return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					during()
					http.Error(w, `{"error":"PERMISSION_DENIED","message":"Missing required scopes"}`, http.StatusForbidden)
				}))
			}
		}
		for _, tc := range []struct {
			name        string
			a           asset.Item
			newExchange func(*testing.T, func()) *Exchange
			refused     bool
		}{
			{"spot", asset.Spot, advancedTrade(asset.Spot, false), false},
			{"spot in separate lists", asset.Spot, advancedTrade(asset.Spot, true), false},
			{"spot refused", asset.Spot, refused(asset.Spot), true},
			{"futures", asset.Futures, advancedTrade(asset.Futures, false), false},
			{"futures in separate lists", asset.Futures, advancedTrade(asset.Futures, true), false},
			{"coinmarginedfutures", asset.CoinMarginedFutures, gateway(asset.CoinMarginedFutures, false), false},
			{"coinmarginedfutures over the websocket", asset.CoinMarginedFutures, gateway(asset.CoinMarginedFutures, true), false},
			{"usdcmarginedfutures", asset.USDCMarginedFutures, gateway(asset.USDCMarginedFutures, false), false},
			{"usdcmarginedfutures over the websocket", asset.USDCMarginedFutures, gateway(asset.USDCMarginedFutures, true), false},
			{"usdcmarginedfutures refused", asset.USDCMarginedFutures, refused(asset.USDCMarginedFutures), true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				for _, sc := range sideRequests {
					t.Run(sc.side.String(), func(t *testing.T) {
						t.Parallel()
						given := order.MultiOrderRequest{AssetType: tc.a, Side: sc.side, Type: order.AnyType}
						req := given
						ex := tc.newExchange(t, func() {
							assert.Equalf(t, given, req, "GetActiveOrders should leave the %s side's %s request as given while it lists", sc.side, tc.name)
						})
						orders, err := ex.GetActiveOrders(t.Context(), &req)
						if tc.refused {
							assert.Errorf(t, err, "GetActiveOrders should return the refusal of the %s side's %s orders", sc.side, tc.name)
							assert.Emptyf(t, orders, "GetActiveOrders should return no %s side's %s orders with the refusal", sc.side, tc.name)
						} else {
							require.NoErrorf(t, err, "GetActiveOrders must not error for the %s side's %s orders", sc.side, tc.name)
							assert.Equalf(t, sideListingMatches(tc.a, sc.matches), orderSummaries(orders), "GetActiveOrders should return the %s side's %s orders as listed, as Coinbase reports them", sc.side, tc.name)
						}
						assert.Equalf(t, given, req, "GetActiveOrders should leave the %s side's %s request as given", sc.side, tc.name)
					})
				}
				if tc.refused {
					return
				}
				t.Run("two calls sharing a BID request", func(t *testing.T) {
					t.Parallel()
					given := order.MultiOrderRequest{AssetType: tc.a, Side: order.Bid, Type: order.AnyType}
					req := given
					ex := tc.newExchange(t, func() {})
					results := make([][]string, 2)
					errs := make([]error, 2)
					var wg sync.WaitGroup
					for i := range results {
						wg.Go(func() {
							var orders order.FilteredOrders
							orders, errs[i] = ex.GetActiveOrders(t.Context(), &req)
							results[i] = orderSummaries(orders)
						})
					}
					done := make(chan struct{})
					go func() {
						wg.Wait()
						close(done)
					}()
					select {
					case <-done:
					case <-time.After(30 * time.Second):
						require.FailNowf(t, "GetActiveOrders calls sharing a request must return", "the %s calls did not return", tc.name)
					}
					for i := range results {
						require.NoErrorf(t, errs[i], "GetActiveOrders must not error for %s calls sharing a request", tc.name)
						assert.Equalf(t, sideListingMatches(tc.a, order.Buy), results[i], "GetActiveOrders should return the %s buys to each call sharing a request", tc.name)
					}
					assert.Equalf(t, given, req, "GetActiveOrders should leave the %s request its calls share as given", tc.name)
				})
			})
		}
	})
}

// describedRequests returns gateway requests as their methods and params, in the order they were sent
func describedRequests(requests []receivedJSONRPC) []string {
	described := make([]string, len(requests))
	for i := range requests {
		described[i] = requests[i].Method + " " + string(requests[i].Params)
	}
	return described
}

// newNoOrdersServerExchange returns an exchange whose Advanced Trade order lists and gateway order listings find no
// orders, the gateway listing the main account alone, and a function returning the paths requested
func newNoOrdersServerExchange(t *testing.T) (ex *Exchange, requested func() []string) {
	t.Helper()
	var mu sync.Mutex
	var paths []string
	ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		var body string
		switch r.URL.Path {
		case "/api/v3/brokerage/orders/historical/batch":
			body = `{"orders":[],"has_next":false,"cursor":""}`
		case "/api/v2/private/get_open_orders":
			body = `{"jsonrpc":"2.0","result":[]}`
		case "/api/v2/private/get_subaccounts":
			body = `{"jsonrpc":"2.0","result":[{"id":1000,"type":"main","isolated":null}]}`
		case "/api/v2/private/get_order_history_by_instrument", "/api/v2/private/get_order_history_by_currency":
			body = `{"jsonrpc":"2.0","result":{"orders":[],"continuation":"none"}}`
		default:
			assert.Failf(t, "the server should only be asked for orders", "requested %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_, err := w.Write([]byte(body))
		assert.NoError(t, err, "writing the response should not error")
	}))
	return ex, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(paths)
	}
}

func TestGetOrderHistory(t *testing.T) {
	t.Parallel()
	t.Run("refuses a request it cannot list orders for", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *order.MultiOrderRequest
			err  error
		}{
			{"nil request", nil, order.ErrGetOrdersRequestIsNil},
			{"request without a side", &order.MultiOrderRequest{AssetType: asset.Spot, Type: order.AnyType}, order.ErrSideIsInvalid},
			{"request without a type", &order.MultiOrderRequest{AssetType: asset.USDCMarginedFutures, Side: order.AnySide}, order.ErrUnrecognisedOrderType},
			{"request naming an empty Advanced Trade pair", &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{currency.EMPTYPAIR}, Side: order.AnySide, Type: order.AnyType}, currency.ErrCurrencyPairEmpty},
			{"request naming an empty gateway pair", &order.MultiOrderRequest{AssetType: asset.USDCMarginedFutures, Pairs: currency.Pairs{currency.EMPTYPAIR}, Side: order.AnySide, Type: order.AnyType}, currency.ErrCurrencyPairEmpty},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, requested := newNoOrdersServerExchange(t)
				_, err := ex.GetOrderHistory(t.Context(), tc.req)
				assert.ErrorIsf(t, err, tc.err, "GetOrderHistory should refuse a %s", tc.name)
				assert.Emptyf(t, requested(), "GetOrderHistory should list no orders for a %s", tc.name)
			})
		}
	})
	t.Run("returns the error of an order it cannot read", func(t *testing.T) {
		t.Parallel()
		// iceberg is an order type this package does not recognise; each history holds a readable order before it
		newExchange := func(t *testing.T) *Exchange {
			t.Helper()
			return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body string
				switch r.URL.Path {
				case "/api/v3/brokerage/orders/historical/batch":
					body = `{"orders":[` +
						`{"order_id":"cancelled-1","product_id":"BTC-USD","product_type":"SPOT","side":"BUY","status":"CANCELLED","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"80000"}}},` +
						`{"order_id":"iceberg-2","product_id":"BTC-USD","product_type":"SPOT","side":"BUY","status":"CANCELLED","order_type":"ICEBERG","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"80000"}}}` +
						`],"has_next":false,"cursor":""}`
				case "/api/v2/private/get_subaccounts":
					body = `{"jsonrpc":"2.0","result":[{"id":1000,"type":"main","isolated":null}]}`
				case "/api/v2/private/get_order_history_by_currency":
					body = `{"jsonrpc":"2.0","result":{"orders":[` +
						`{"order_id":"USDC-1","order_state":"cancelled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000},` +
						`{"order_id":"USDC-2","order_state":"cancelled","order_type":"iceberg","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.001,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000}` +
						`],"continuation":"none"}}`
				default:
					assert.Failf(t, "GetOrderHistory should only read the order history", "requested %s", r.URL.Path)
					http.NotFound(w, r)
					return
				}
				_, err := w.Write([]byte(body))
				assert.NoError(t, err, "writing the response should not error")
			}))
		}
		for _, tc := range []struct {
			name string
			a    asset.Item
		}{{"Advanced Trade", asset.Spot}, {"gateway", asset.USDCMarginedFutures}} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				orders, err := newExchange(t).GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: tc.a, Side: order.AnySide, Type: order.AnyType})
				assert.ErrorIsf(t, err, order.ErrUnrecognisedOrderType, "GetOrderHistory should return the error of the %s order it cannot read", tc.name)
				assert.Emptyf(t, orders, "GetOrderHistory should return no %s orders with the error", tc.name)
			})
		}
	})
	t.Run("returns the failure of a gateway history request", func(t *testing.T) {
		t.Parallel()
		byInstrument := historyByInstrument("BTC_USDC-PERPETUAL", "", false)
		mainByCurrency, isolatedByCurrency := historyByCurrency("USDC", "", "", false), historyByCurrency("USDC", "123456", "", false)
		// The historical store's requests follow the recent store's
		historicalByInstrument := historyByInstrument("BTC_USDC-PERPETUAL", "", true)
		historicalMainByCurrency, historicalIsolatedByCurrency := historyByCurrency("USDC", "", "", true), historyByCurrency("USDC", "123456", "", true)
		for _, tc := range []struct {
			name    string
			pairs   currency.Pairs
			refused string
			exp     []string
		}{
			{"subaccounts", currency.Pairs{testUSDCPerpetual}, listSubaccounts, []string{listSubaccounts}},
			{"history by instrument", currency.Pairs{testUSDCPerpetual}, byInstrument, []string{listSubaccounts, byInstrument}},
			{"main account's history by currency", nil, mainByCurrency, []string{listSubaccounts, mainByCurrency}},
			{"isolated margin subaccount's history by currency", currency.Pairs{testUSDCPerpetual}, isolatedByCurrency, []string{listSubaccounts, byInstrument, isolatedByCurrency}},
			{"main account's historical history by currency", nil, historicalMainByCurrency, []string{listSubaccounts, mainByCurrency, isolatedByCurrency, historicalMainByCurrency}},
			{"isolated margin subaccount's historical history by currency", currency.Pairs{testUSDCPerpetual}, historicalIsolatedByCurrency, []string{listSubaccounts, byInstrument, isolatedByCurrency, historicalByInstrument, historicalIsolatedByCurrency}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
					switch {
					case req.Method+" "+string(req.Params) == tc.refused:
						return `{"jsonrpc":"2.0","error":{"code":-32603,"message":"Internal error"}}`
					case req.Method == "private/get_subaccounts":
						return `{"jsonrpc":"2.0","result":[{"id":1000,"type":"main","isolated":null},{"id":123456,"type":"subaccount","isolated":true,"isolated_margin_instrument":"BTC_USDC-PERPETUAL"}]}`
					}
					return `{"jsonrpc":"2.0","result":{"orders":[],"continuation":"none"}}`
				})
				_, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDCMarginedFutures, Pairs: tc.pairs, Side: order.AnySide, Type: order.AnyType})
				var derivativesErr *DerivativesError
				require.ErrorAsf(t, err, &derivativesErr, "GetOrderHistory must return the gateway's refusal of its %s request", tc.name)
				assert.Equalf(t, &DerivativesError{Code: -32603, Message: "Internal error"}, derivativesErr, "GetOrderHistory should return the error the gateway reports for its %s request", tc.name)
				assert.Equalf(t, tc.exp, describedRequests(sent()), "GetOrderHistory should ask for nothing more once its %s request is refused", tc.name)
			})
		}
	})
	t.Run("reads the main account's history by currency when no pair is named", func(t *testing.T) {
		t.Parallel()
		start := time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)
		historyOrder := func(id, instrument, price, amount string, created time.Duration) string {
			at := strconv.FormatInt(start.Add(created).UnixMilli(), 10)
			return `{"order_id":"` + id + `","order_state":"filled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"` + instrument +
				`","direction":"buy","price":` + price + `,"amount":` + amount + `,"filled_amount":` + amount + `,"average_price":` + price +
				`,"creation_timestamp":` + at + `,"last_update_timestamp":` + at + `}`
		}
		// The recent and historical stores of each currency hold an order of the main account
		pages := map[string]string{
			"USDC":            historyOrder("USDC-21", "BTC_USDC-PERPETUAL", "80000", "0.001", 2*time.Hour),
			"USDC historical": historyOrder("USDC-20", "BTC_USDC-PERPETUAL", "80000", "0.001", time.Hour),
			"BTC":             historyOrder("31", "BTC-PERPETUAL", "80000", "10", 4*time.Hour),
			"BTC historical":  historyOrder("30", "BTC-PERPETUAL", "80000", "10", 3*time.Hour),
			"ETH":             historyOrder("41", "ETH-PERPETUAL", "3000", "1", 2*time.Hour),
			"ETH historical":  historyOrder("40", "ETH-PERPETUAL", "3000", "1", time.Hour),
		}
		for _, tc := range []struct {
			a        asset.Item
			exp      []string
			requests []string
		}{
			{asset.USDCMarginedFutures, []string{"USDC-21", "USDC-20"}, []string{historyByCurrency("USDC", "", "", false), historyByCurrency("USDC", "", "", true)}},
			{asset.CoinMarginedFutures, []string{"31", "30", "41", "40"}, []string{historyByCurrency("BTC", "", "", false), historyByCurrency("ETH", "", "", false), historyByCurrency("BTC", "", "", true), historyByCurrency("ETH", "", "", true)}},
		} {
			t.Run(tc.a.String(), func(t *testing.T) {
				t.Parallel()
				ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
					if req.Method == "private/get_subaccounts" {
						return `{"jsonrpc":"2.0","result":[{"id":1000,"type":"main","isolated":null}]}`
					}
					var params struct {
						Currency   string `json:"currency"`
						Historical bool   `json:"historical"`
					}
					assert.NoError(t, json.Unmarshal(req.Params, &params), "the history params should decode")
					page := params.Currency
					if params.Historical {
						page += " historical"
					}
					return `{"jsonrpc":"2.0","result":{"orders":[` + pages[page] + `],"continuation":"none"}}`
				})
				orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: tc.a, Side: order.AnySide, Type: order.AnyType})
				require.NoErrorf(t, err, "GetOrderHistory must not error for %s", tc.a)
				assert.Equalf(t, tc.exp, orderIDs(orders), "GetOrderHistory should return the main account's %s orders of every currency from both stores, newest first", tc.a)
				assert.ElementsMatchf(t, append([]string{listSubaccounts}, tc.requests...), describedRequests(sent()), "GetOrderHistory should read the main account's %s history of every currency from both stores", tc.a)
			})
		}
	})
	t.Run("reads the history of every pair named", func(t *testing.T) {
		t.Parallel()
		// Each instrument's recent store holds an order of it
		recent := map[string]string{
			"BTC_USDC-PERPETUAL": `{"order_id":"USDC-30","order_state":"filled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.001,"filled_amount":0.001,"average_price":80000,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000}`,
			"SOL_USDC-PERPETUAL": `{"order_id":"USDC-31","order_state":"filled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"SOL_USDC-PERPETUAL","direction":"buy","price":150,"amount":1,"filled_amount":1,"average_price":150,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000}`,
		}
		ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
			if req.Method == "private/get_subaccounts" {
				return `{"jsonrpc":"2.0","result":[{"id":1000,"type":"main","isolated":null}]}`
			}
			var params struct {
				InstrumentName string `json:"instrument_name"`
				Historical     bool   `json:"historical"`
			}
			assert.NoError(t, json.Unmarshal(req.Params, &params), "the history params should decode")
			if params.Historical {
				return `{"jsonrpc":"2.0","result":{"orders":[],"continuation":"none"}}`
			}
			return `{"jsonrpc":"2.0","result":{"orders":[` + recent[params.InstrumentName] + `],"continuation":"none"}}`
		})
		solPerpetual := currency.NewPairWithDelimiter("SOL", "USDC-PERPETUAL", currency.UnderscoreDelimiter)
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDCMarginedFutures, Pairs: currency.Pairs{testUSDCPerpetual, solPerpetual}, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetOrderHistory must not error")
		assert.ElementsMatch(t, []string{"USDC-30", "USDC-31"}, orderIDs(orders), "GetOrderHistory should return the orders of each pair")
		assert.ElementsMatch(t, []string{
			listSubaccounts,
			historyByInstrument("BTC_USDC-PERPETUAL", "", false),
			historyByInstrument("SOL_USDC-PERPETUAL", "", false),
			historyByInstrument("BTC_USDC-PERPETUAL", "", true),
			historyByInstrument("SOL_USDC-PERPETUAL", "", true),
		}, describedRequests(sent()), "GetOrderHistory should read each pair's history from both stores")
	})
	t.Run("returns the failure of a later history page", func(t *testing.T) {
		t.Parallel()
		firstPage, secondPage := historyByInstrument("BTC_USDC-PERPETUAL", "", false), historyByInstrument("BTC_USDC-PERPETUAL", "page-2", false)
		ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
			switch req.Method + " " + string(req.Params) {
			case listSubaccounts:
				return `{"jsonrpc":"2.0","result":[{"id":1000,"type":"main","isolated":null}]}`
			case firstPage:
				return `{"jsonrpc":"2.0","result":{"orders":[{"order_id":"USDC-1","order_state":"filled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.001,"filled_amount":0.001,"average_price":80000,"creation_timestamp":1792281600000,"last_update_timestamp":1792281600000}],"continuation":"page-2"}}`
			case secondPage:
				return `{"jsonrpc":"2.0","error":{"code":-32603,"message":"Internal error"}}`
			}
			return `{"jsonrpc":"2.0","result":{"orders":[],"continuation":"none"}}`
		})
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDCMarginedFutures, Pairs: currency.Pairs{testUSDCPerpetual}, Side: order.AnySide, Type: order.AnyType})
		var derivativesErr *DerivativesError
		require.ErrorAs(t, err, &derivativesErr, "GetOrderHistory must return the gateway's refusal of the second page")
		assert.Equal(t, &DerivativesError{Code: -32603, Message: "Internal error"}, derivativesErr, "GetOrderHistory should return the error the gateway reports for the second page")
		assert.Empty(t, orders, "GetOrderHistory should return no orders once a page is refused")
		assert.Equal(t, []string{listSubaccounts, firstPage, secondPage}, describedRequests(sent()), "GetOrderHistory should ask for nothing more once a page is refused")
	})
	t.Run("leaves out gateway orders that are still live", func(t *testing.T) {
		t.Parallel()
		historyOrder := func(id, state, filled string, updated time.Duration) string {
			created := strconv.FormatInt(testWrapperWindowStart.UnixMilli(), 10)
			return `{"order_id":"` + id + `","order_state":"` + state + `","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.002,"filled_amount":` + filled +
				`,"average_price":80000,"creation_timestamp":` + created + `,"last_update_timestamp":` + strconv.FormatInt(testWrapperWindowStart.Add(updated).UnixMilli(), 10) + `}`
		}
		ex, _ := newHistoryExchange(t, map[string]string{
			historyByInstrument("BTC_USDC-PERPETUAL", "", false): historyReply("none",
				historyOrder("USDC-1", DerivativesOrderStateOpen, "0.001", time.Hour), historyOrder("USDC-2", DerivativesOrderStateFilled, "0.002", time.Hour), historyOrder("USDC-3", DerivativesOrderStateCancelled, "0.001", time.Hour),
				historyOrder("USDC-4", DerivativesOrderStateOpen, "0", time.Hour), historyOrder("USDC-5", DerivativesOrderStateSpeedBumped, "0", time.Hour), historyOrder("USDC-6", DerivativesOrderStateUntriggered, "0", time.Hour),
				historyOrder("USDC-7", DerivativesOrderStateRejected, "0", time.Hour), historyOrder("USDC-8", DerivativesOrderStateTriggered, "0", time.Hour),
			),
			// The historical store still holds the filled order as it was once partly filled
			historyByInstrument("BTC_USDC-PERPETUAL", "", true): historyReply("none", historyOrder("USDC-2", DerivativesOrderStateOpen, "0.001", time.Minute)),
		})
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDCMarginedFutures, Pairs: currency.Pairs{testUSDCPerpetual}, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetOrderHistory must not error")
		got := make([]string, len(orders))
		for i := range orders {
			got[i] = orders[i].OrderID + " " + orders[i].Status.String()
		}
		assert.Equal(t, []string{"USDC-2 FILLED", "USDC-3 PARTIALLY_FILLED_CANCELED", "USDC-7 REJECTED", "USDC-8 CLOSED"}, got, "GetOrderHistory should return only the orders whose latest state is closed")
	})
	ex := newWrapperTestExchange(t)
	_, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Options, Side: order.AnySide, Type: order.AnyType})
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetOrderHistory must refuse an asset Coinbase does not trade")
	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		a asset.Item
		p currency.Pairs
	}{{asset.Spot, nil}, {asset.USDCMarginedFutures, currency.Pairs{testUSDCPerpetual}}} {
		t.Run(tc.a.String(), func(t *testing.T) {
			sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
			skipPrivateDerivativesWhileRecording(t, ex)
			orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: tc.a, Pairs: tc.p, Side: order.AnySide, Type: order.AnyType})
			require.NoErrorf(t, err, "GetOrderHistory must not error for %s", tc.a)
			for i := range orders {
				assert.Equalf(t, tc.a, orders[i].AssetType, "GetOrderHistory should return only %s orders", tc.a)
			}
			if !mockTests || tc.a != asset.USDCMarginedFutures {
				return
			}
			// The mock's isolated margin subaccount holds an order of the pair and one of another
			i := slices.IndexFunc(orders, func(d order.Detail) bool { return d.OrderID == "USDC-1000000002" })
			require.NotEqual(t, -1, i, "GetOrderHistory must return the isolated margin subaccount's order of the pair")
			assert.Equal(t, margin.Isolated, orders[i].MarginType, "GetOrderHistory should report the isolated margin subaccount's order isolated")
			assert.False(t, slices.ContainsFunc(orders, func(d order.Detail) bool { return d.OrderID == "USDC-1000000003" }), "GetOrderHistory should leave out the isolated margin subaccount's order of another pair")
		})
	}

	t.Run("keeps the recent store's copy of an order both stores hold updated in the same millisecond", func(t *testing.T) {
		t.Parallel()
		start := time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)
		at := strconv.FormatInt(start.Add(time.Hour).UnixMilli(), 10)
		historyOrder := func(filled string) string {
			return `{"order_id":"USDC-1","order_state":"cancelled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.002,"filled_amount":` + filled +
				`,"creation_timestamp":` + at + `,"last_update_timestamp":` + at + `}`
		}
		ex, _ := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
			if req.Method == "private/get_subaccounts" {
				return `{"jsonrpc":"2.0","result":[{"id":1000,"type":"main","isolated":null}]}`
			}
			// Both stores' copies were updated in the same millisecond, and the recent store, read first, keeps its copy
			filled := "0.001"
			if strings.Contains(string(req.Params), `"historical":true`) {
				filled = "0"
			}
			return `{"jsonrpc":"2.0","result":{"orders":[` + historyOrder(filled) + `],"continuation":"none"}}`
		})
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDCMarginedFutures, Pairs: currency.Pairs{testUSDCPerpetual}, Side: order.AnySide, Type: order.AnyType, StartTime: start, EndTime: start.Add(4 * time.Hour)})
		require.NoError(t, err, "GetOrderHistory must not error")
		require.Len(t, orders, 1, "GetOrderHistory must return the order once")
		assert.Equal(t, 0.001, orders[0].ExecutedAmount, "GetOrderHistory should keep the recent store's copy of an order both stores updated in the same millisecond")
	})

	t.Run("pages on past a page whose last order was updated at the window's start", func(t *testing.T) {
		t.Parallel()
		start := time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)
		historyOrder := func(id string, updated time.Time) string {
			at := strconv.FormatInt(updated.UnixMilli(), 10)
			return `{"order_id":"` + id + `","order_state":"filled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.001,"filled_amount":0.001,"creation_timestamp":` + at + `,"last_update_timestamp":` + at + `}`
		}
		var mu sync.Mutex
		var continuations []string
		ex, _ := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
			if req.Method == "private/get_subaccounts" {
				return `{"jsonrpc":"2.0","result":[{"id":1000,"type":"main","isolated":null}]}`
			}
			var params struct {
				Continuation string `json:"continuation"`
				Historical   bool   `json:"historical"`
			}
			assert.NoError(t, json.Unmarshal(req.Params, &params), "the history params should decode")
			if params.Historical {
				return `{"jsonrpc":"2.0","result":{"orders":[],"continuation":"none"}}`
			}
			mu.Lock()
			continuations = append(continuations, params.Continuation)
			mu.Unlock()
			switch params.Continuation {
			case "":
				// The next page can hold another order updated at the start, which is within the window
				return `{"jsonrpc":"2.0","result":{"orders":[` + historyOrder("USDC-1", start.Add(time.Hour)) + `,` + historyOrder("USDC-2", start) + `],"continuation":"page-2"}}`
			case "page-2":
				return `{"jsonrpc":"2.0","result":{"orders":[` + historyOrder("USDC-3", start) + `],"continuation":"none"}}`
			}
			assert.Failf(t, "the history should end at the page without a continuation", "continuation %q", params.Continuation)
			return `{"jsonrpc":"2.0","result":{"orders":[],"continuation":"none"}}`
		})
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDCMarginedFutures, Pairs: currency.Pairs{testUSDCPerpetual}, Side: order.AnySide, Type: order.AnyType, StartTime: start, EndTime: start.Add(4 * time.Hour)})
		require.NoError(t, err, "GetOrderHistory must not error")
		assert.Equal(t, []string{"USDC-1", "USDC-2", "USDC-3"}, orderIDs(orders), "GetOrderHistory should return the orders updated at the window's start from every page")
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, []string{"", "page-2"}, continuations, "GetOrderHistory should page on past a page whose last order was updated at the window's start")
	})
	t.Run("returns the orders of a side however it is spelt", func(t *testing.T) {
		t.Parallel()
		// advancedTrade lists an asset's closed orders in two pages
		advancedTrade := func(a asset.Item) func(*testing.T, func()) *Exchange {
			return func(t *testing.T, during func()) *Exchange {
				t.Helper()
				closed := sideListingAdvancedTradeOrders(a, OrderStatusCancelled, false)
				return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					during()
					if r.URL.Path != "/api/v3/brokerage/orders/historical/batch" || r.URL.Query().Has("order_side") {
						assert.Failf(t, "GetOrderHistory should only list the asset's orders of both sides", "requested %s", r.URL)
						http.NotFound(w, r)
						return
					}
					_, err := w.Write([]byte(sideListingPage(t, r, closed)))
					assert.NoError(t, err, "writing the response should not error")
				}))
			}
		}
		// gateway reads the history over HTTP or, with websocket set, over the gateway's authenticated websocket; with
		// another set, the isolated margin subaccount's recent store also holds an order of another instrument
		gateway := func(a asset.Item, another, websocket bool) func(*testing.T, func()) *Exchange {
			return func(t *testing.T, during func()) *Exchange {
				t.Helper()
				ex, _ := newSideListingGatewayExchange(t, sideListingGateway(t, a, another, during), websocket)
				return ex
			}
		}
		// refused answers every history request with a refusal
		refused := func(a asset.Item) func(*testing.T, func()) *Exchange {
			return func(t *testing.T, during func()) *Exchange {
				t.Helper()
				if isDerivativesAsset(a) {
					ex, _ := newDerivativesMethodServer(t, func(receivedJSONRPC) string {
						during()
						return `{"jsonrpc":"2.0","error":{"code":13009,"message":"unauthorized"}}`
					})
					return ex
				}
				return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					during()
					http.Error(w, `{"error":"PERMISSION_DENIED","message":"Missing required scopes"}`, http.StatusForbidden)
				}))
			}
		}
		for _, tc := range []struct {
			name        string
			a           asset.Item
			pairs       currency.Pairs
			newExchange func(*testing.T, func()) *Exchange
			refused     bool
		}{
			{"spot", asset.Spot, nil, advancedTrade(asset.Spot), false},
			{"spot refused", asset.Spot, nil, refused(asset.Spot), true},
			{"futures", asset.Futures, nil, advancedTrade(asset.Futures), false},
			{"coinmarginedfutures", asset.CoinMarginedFutures, nil, gateway(asset.CoinMarginedFutures, false, false), false},
			{"coinmarginedfutures of a pair", asset.CoinMarginedFutures, currency.Pairs{testCoinPerpetual}, gateway(asset.CoinMarginedFutures, false, false), false},
			{"coinmarginedfutures over the websocket", asset.CoinMarginedFutures, nil, gateway(asset.CoinMarginedFutures, false, true), false},
			{"usdcmarginedfutures", asset.USDCMarginedFutures, nil, gateway(asset.USDCMarginedFutures, false, false), false},
			{"usdcmarginedfutures of a pair", asset.USDCMarginedFutures, currency.Pairs{testUSDCPerpetual}, gateway(asset.USDCMarginedFutures, true, false), false},
			{"usdcmarginedfutures over the websocket", asset.USDCMarginedFutures, nil, gateway(asset.USDCMarginedFutures, false, true), false},
			{"usdcmarginedfutures refused", asset.USDCMarginedFutures, nil, refused(asset.USDCMarginedFutures), true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				newRequest := func(side order.Side) order.MultiOrderRequest {
					return order.MultiOrderRequest{AssetType: tc.a, Pairs: slices.Clone(tc.pairs), Side: side, Type: order.AnyType}
				}
				for _, sc := range sideRequests {
					t.Run(sc.side.String(), func(t *testing.T) {
						t.Parallel()
						req := newRequest(sc.side)
						ex := tc.newExchange(t, func() {
							assert.Equalf(t, newRequest(sc.side), req, "GetOrderHistory should leave the %s side's %s request as given while it reads the history", sc.side, tc.name)
						})
						orders, err := ex.GetOrderHistory(t.Context(), &req)
						if tc.refused {
							assert.Errorf(t, err, "GetOrderHistory should return the refusal of the %s side's %s orders", sc.side, tc.name)
							assert.Emptyf(t, orders, "GetOrderHistory should return no %s side's %s orders with the refusal", sc.side, tc.name)
						} else {
							require.NoErrorf(t, err, "GetOrderHistory must not error for the %s side's %s orders", sc.side, tc.name)
							assert.Equalf(t, sideListingMatches(tc.a, sc.matches), orderSummaries(orders), "GetOrderHistory should return the %s side's %s orders newest first, as Coinbase reports them", sc.side, tc.name)
						}
						assert.Equalf(t, newRequest(sc.side), req, "GetOrderHistory should leave the %s side's %s request as given", sc.side, tc.name)
					})
				}
				if tc.refused {
					return
				}
				t.Run("two calls sharing a BID request", func(t *testing.T) {
					t.Parallel()
					req := newRequest(order.Bid)
					ex := tc.newExchange(t, func() {})
					results := make([][]string, 2)
					errs := make([]error, 2)
					var wg sync.WaitGroup
					for i := range results {
						wg.Go(func() {
							var orders order.FilteredOrders
							orders, errs[i] = ex.GetOrderHistory(t.Context(), &req)
							results[i] = orderSummaries(orders)
						})
					}
					done := make(chan struct{})
					go func() {
						wg.Wait()
						close(done)
					}()
					select {
					case <-done:
					case <-time.After(30 * time.Second):
						require.FailNowf(t, "GetOrderHistory calls sharing a request must return", "the %s calls did not return", tc.name)
					}
					for i := range results {
						require.NoErrorf(t, errs[i], "GetOrderHistory must not error for %s calls sharing a request", tc.name)
						assert.Equalf(t, sideListingMatches(tc.a, order.Buy), results[i], "GetOrderHistory should return the %s buys to each call sharing a request", tc.name)
					}
					assert.Equalf(t, newRequest(order.Bid), req, "GetOrderHistory should leave the %s request its calls share as given", tc.name)
				})
			})
		}
	})
}

func TestFilterOrders(t *testing.T) {
	t.Parallel()
	t.Run("matches a good till day request to a good till time order", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		placed := []order.Detail{
			{Exchange: ex.Name, OrderID: "gtd", Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.Open, TimeInForce: order.GoodTillTime},
			{Exchange: ex.Name, OrderID: "gtc", Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.Open, TimeInForce: order.GoodTillCancel},
		}
		got := ex.filterOrders(&order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType, TimeInForce: order.GoodTillDay}, placed)
		require.Len(t, got, 1, "filterOrders must match the order a good till day submission placed")
		assert.Equal(t, "gtd", got[0].OrderID, "filterOrders should match a good till day request to the good till time order Coinbase reports")
	})
	t.Run("matches a take profit request to a gateway take profit limit order", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		const sell, buy = "SELL TAKE PROFIT LIMIT", "BUY TAKE PROFIT LIMIT"
		for _, tc := range []struct {
			a         asset.Item
			side      order.Side
			orderType order.Type
			exp       []string
		}{
			{asset.USDCMarginedFutures, order.AnySide, order.TakeProfit, []string{sell, buy}},
			{asset.USDCMarginedFutures, order.Buy, order.TakeProfit, []string{buy}},
			{asset.USDCMarginedFutures, order.Bid, order.TakeProfit, []string{buy}},
			{asset.USDCMarginedFutures, order.Long, order.TakeProfit, []string{buy}},
			{asset.USDCMarginedFutures, order.Sell, order.TakeProfit, []string{sell}},
			{asset.USDCMarginedFutures, order.Ask, order.TakeProfit, []string{sell}},
			{asset.USDCMarginedFutures, order.Short, order.TakeProfit, []string{sell}},
			{asset.USDCMarginedFutures, order.AnySide, order.TakeProfitLimit, []string{sell, buy}},
			{asset.USDCMarginedFutures, order.AnySide, order.TakeProfitMarket, []string{"SELL TAKE PROFIT MARKET", "BUY TAKE PROFIT MARKET"}},
			{asset.CoinMarginedFutures, order.AnySide, order.TakeProfit, []string{sell, buy}},
			{asset.CoinMarginedFutures, order.Long, order.TakeProfit, []string{buy}},
			{asset.CoinMarginedFutures, order.Short, order.TakeProfit, []string{sell}},
			// Advanced Trade places no order as another type
			{asset.Spot, order.AnySide, order.TakeProfit, []string{}},
			{asset.Futures, order.AnySide, order.TakeProfit, []string{}},
		} {
			t.Run(tc.a.String()+" "+tc.side.String()+" "+tc.orderType.String(), func(t *testing.T) {
				t.Parallel()
				sides := []order.Side{order.Sell, order.Buy}
				orderTypes := []order.Type{order.Limit, order.TakeProfitLimit, order.TakeProfitMarket}
				listed := make([]order.Detail, 0, len(sides)*len(orderTypes))
				for _, side := range sides {
					for _, orderType := range orderTypes {
						listed = append(listed, order.Detail{Exchange: ex.Name, OrderID: side.String() + " " + orderType.String(), Pair: currency.NewBTCUSD(), AssetType: tc.a, Side: side, Type: orderType, Status: order.Open})
					}
				}
				req := order.MultiOrderRequest{AssetType: tc.a, Side: tc.side, Type: tc.orderType}
				got := ex.filterOrders(&req, listed)
				assert.Equalf(t, tc.exp, orderIDs(got), "filterOrders should match a %s request to the %s side's %s orders the venue places it as", tc.orderType, tc.side, tc.a)
				assert.Equal(t, tc.orderType, req.Type, "filterOrders should leave the request as given")
			})
		}
	})
	t.Run("matches a long or short side to the buys and sells listed", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		placed := time.Date(2026, 10, 18, 1, 0, 0, 0, time.UTC)
		type sideCase struct {
			name string
			side order.Side
			// matches is the side of the orders the side matches: Buy, Sell, AnySide for both or UnknownSide for neither
			matches order.Side
		}
		// Every side GCT names, the backtester's signals among them, and combinations of them
		var sides []sideCase
		for side := order.Buy; side <= order.MissingData; side <<= 1 {
			matches := order.UnknownSide
			switch side {
			case order.Buy, order.Bid, order.Long:
				matches = order.Buy
			case order.Sell, order.Ask, order.Short:
				matches = order.Sell
			case order.AnySide:
				matches = order.AnySide
			}
			sides = append(sides, sideCase{side.String(), side, matches})
		}
		sides = append(sides,
			sideCase{"BID and LONG", order.Bid | order.Long, order.Buy},
			sideCase{"BUY and LONG", order.Buy | order.Long, order.Buy},
			sideCase{"BUY and BID", order.Buy | order.Bid, order.Buy},
			sideCase{"ASK and SHORT", order.Ask | order.Short, order.Sell},
			sideCase{"SELL and ASK", order.Sell | order.Ask, order.Sell},
			sideCase{"SELL and SHORT", order.Sell | order.Short, order.Sell},
			sideCase{"BUY and SELL", order.Buy | order.Sell, order.UnknownSide},
			sideCase{"BID and ASK", order.Bid | order.Ask, order.UnknownSide},
			sideCase{"BUY and ASK", order.Buy | order.Ask, order.UnknownSide},
			sideCase{"ANY and BID", order.AnySide | order.Bid, order.UnknownSide},
			sideCase{"BID and CLOSE_POSITION", order.Bid | order.ClosePosition, order.UnknownSide},
		)
		for _, a := range []asset.Item{asset.Spot, asset.Futures, asset.CoinMarginedFutures, asset.USDCMarginedFutures} {
			t.Run(a.String(), func(t *testing.T) {
				t.Parallel()
				for _, sc := range sides {
					t.Run(sc.name, func(t *testing.T) {
						t.Parallel()
						detail := func(id string, side order.Side) order.Detail {
							return order.Detail{Exchange: ex.Name, OrderID: id, Pair: currency.NewBTCUSD(), AssetType: a, Side: side, Type: order.Limit, Status: order.Open, TimeInForce: order.GoodTillCancel, MarginType: margin.Multi, Date: placed, Price: 80000, Amount: 1, RemainingAmount: 1}
						}
						// A sell listed before three buys, which sort by ID in neither their listed order nor its reverse: one partly
						// filled, one reduce only and the third sized in the quote currency, the first two sharing a client order ID;
						// then a partly filled reduce only sell. A filter that moves, drops, merges or edits an order changes what it
						// returns
						orders := func() []order.Detail {
							partlyFilled := detail("buy-4", order.Buy)
							partlyFilled.Status, partlyFilled.ExecutedAmount, partlyFilled.RemainingAmount, partlyFilled.ClientOrderID = order.PartiallyFilled, 0.4, 0.6, "hedge"
							reduceOnly := detail("buy-3", order.Buy)
							reduceOnly.ReduceOnly, reduceOnly.ClientOrderID = true, "hedge"
							quoteSized := detail("buy-5", order.Buy)
							quoteSized.Status, quoteSized.Amount, quoteSized.QuoteAmount, quoteSized.RemainingAmount = order.Pending, 0, 250, 0
							sell := detail("sell-1", order.Sell)
							sell.Status, sell.ExecutedAmount, sell.RemainingAmount, sell.ReduceOnly = order.PartiallyFilled, 0.3, 0.7, true
							return []order.Detail{detail("sell-2", order.Sell), partlyFilled, reduceOnly, quoteSized, sell}
						}
						matching := func(listed []order.Detail) []order.Detail {
							var matched []order.Detail
							for i := range listed {
								if sc.matches == order.AnySide || listed[i].Side == sc.matches {
									matched = append(matched, listed[i])
								}
							}
							return matched
						}
						assertFiltered := func(t *testing.T, exp []order.Detail, got order.FilteredOrders, listing string) {
							t.Helper()
							if len(exp) == 0 {
								assert.Emptyf(t, got, "filterOrders should return no %s side's %s orders from %s", sc.name, a, listing)
								return
							}
							assert.Equalf(t, exp, []order.Detail(got), "filterOrders should return the %s side's %s orders from %s as listed", sc.name, a, listing)
						}
						plain := func() order.MultiOrderRequest {
							return order.MultiOrderRequest{AssetType: a, Side: sc.side, Type: order.AnyType}
						}
						for _, tc := range []struct {
							name   string
							listed []order.Detail
						}{
							{"a listing of sells and buys", orders()},
							{"a buy alone", orders()[1:2]},
							{"a sell alone", orders()[:1]},
							{"no listing", nil},
							{"an empty listing", []order.Detail{}},
						} {
							t.Run(tc.name, func(t *testing.T) {
								t.Parallel()
								req := plain()
								exp := matching(tc.listed)
								assertFiltered(t, exp, ex.filterOrders(&req, tc.listed), tc.name)
								assert.Equalf(t, plain(), req, "filterOrders should leave the %s side's %s request as given for %s", sc.name, a, tc.name)
							})
						}
						// A request filtering by every field, over its orders, one placed at the window's end and one of no type GCT
						// names, and, of each side, an order outside each field's filter
						for _, tc := range []struct {
							name                        string
							marginType, otherMarginType margin.Type
							timeInForce, otherTimeForce order.TimeInForce
						}{
							{"a cross margin request filtering by every field", margin.Multi, margin.Isolated, order.GoodTillCancel, order.ImmediateOrCancel},
							{"an isolated margin request filtering by every field", margin.Isolated, margin.Multi, order.GoodTillCancel | order.PostOnly, order.GoodTillCancel},
						} {
							t.Run(tc.name, func(t *testing.T) {
								t.Parallel()
								newRequest := func() order.MultiOrderRequest {
									return order.MultiOrderRequest{AssetType: a, Pairs: currency.Pairs{currency.NewBTCUSD()}, Side: sc.side, Type: order.Limit, MarginType: tc.marginType, TimeInForce: tc.timeInForce, StartTime: placed.Add(-time.Hour), EndTime: placed.Add(time.Hour)}
								}
								inScope := orders()
								atEnd, untyped := detail("buy-at-end", order.Buy), detail("buy-untyped", order.Buy)
								atEnd.Date, untyped.Type = placed.Add(time.Hour), order.UnknownType
								inScope = append(inScope, atEnd, untyped)
								for i := range inScope {
									inScope[i].MarginType, inScope[i].TimeInForce = tc.marginType, tc.timeInForce
								}
								listed := slices.Clone(inScope)
								for _, side := range []order.Side{order.Buy, order.Sell} {
									for _, outside := range []func(*order.Detail){
										func(d *order.Detail) { d.Pair = testETHUSD },
										func(d *order.Detail) { d.Type = order.Stop },
										func(d *order.Detail) { d.MarginType = tc.otherMarginType },
										func(d *order.Detail) { d.TimeInForce = tc.otherTimeForce },
										func(d *order.Detail) { d.Date = placed.Add(-2 * time.Hour) },
										func(d *order.Detail) { d.Date = placed.Add(2 * time.Hour) },
									} {
										d := detail("outside-"+strconv.Itoa(len(listed)), side)
										d.MarginType, d.TimeInForce = tc.marginType, tc.timeInForce
										outside(&d)
										listed = append(listed, d)
									}
								}
								req := newRequest()
								assertFiltered(t, matching(inScope), ex.filterOrders(&req, listed), "a listing with orders outside each field's filter")
								assert.Equalf(t, newRequest(), req, "filterOrders should leave the %s side's %s request filtering by every field as given", sc.name, a)
							})
						}
						t.Run("a request for two pairs", func(t *testing.T) {
							t.Parallel()
							newRequest := func() order.MultiOrderRequest {
								return order.MultiOrderRequest{AssetType: a, Pairs: currency.Pairs{testETHUSD, currency.NewBTCUSD()}, Side: sc.side, Type: order.AnyType}
							}
							listed := orders()
							other := slices.Clone(listed[:2])
							for i := range other {
								other[i].OrderID, other[i].Pair = "eth-"+other[i].OrderID, testETHUSD
							}
							listed = append(listed, other...)
							decoy := detail("ltc-buy", order.Buy)
							decoy.Pair = currency.NewPair(currency.LTC, currency.USD)
							req := newRequest()
							assertFiltered(t, matching(listed), ex.filterOrders(&req, append(slices.Clone(listed), decoy)), "a listing of three pairs")
							assert.Equalf(t, newRequest(), req, "filterOrders should leave the %s side's %s request for two pairs as given", sc.name, a)
						})
						t.Run("a request for the reciprocal pair", func(t *testing.T) {
							t.Parallel()
							newRequest := func() order.MultiOrderRequest {
								return order.MultiOrderRequest{AssetType: a, Pairs: currency.Pairs{currency.NewPair(currency.USD, currency.BTC)}, Side: sc.side, Type: order.AnyType}
							}
							req := newRequest()
							assertFiltered(t, matching(orders()), ex.filterOrders(&req, orders()), "a listing of the reciprocal pair")
							assert.Equalf(t, newRequest(), req, "filterOrders should leave the %s side's %s request for the reciprocal pair as given", sc.name, a)
						})
						t.Run("a good till day post only request", func(t *testing.T) {
							t.Parallel()
							newRequest := func() order.MultiOrderRequest {
								return order.MultiOrderRequest{AssetType: a, Side: sc.side, Type: order.AnyType, TimeInForce: order.GoodTillDay | order.PostOnly}
							}
							listed := orders()
							for i := range listed {
								listed[i].TimeInForce = order.GoodTillTime | order.PostOnly
							}
							// Advanced Trade places a good till day order as good till time; the gateway lists no good till day order
							var exp []order.Detail
							if isAdvancedTradeAsset(a) {
								exp = matching(listed)
							}
							req := newRequest()
							assertFiltered(t, exp, ex.filterOrders(&req, slices.Clone(listed)), "a listing of good till time post only orders")
							assert.Equalf(t, newRequest(), req, "filterOrders should leave the %s side's %s good till day post only request as given", sc.name, a)
						})
						t.Run("calls sharing a request", func(t *testing.T) {
							t.Parallel()
							req := plain()
							results := make([]order.FilteredOrders, 2)
							var wg sync.WaitGroup
							for i := range results {
								wg.Go(func() { results[i] = ex.filterOrders(&req, orders()) })
							}
							done := make(chan struct{})
							go func() {
								wg.Wait()
								close(done)
							}()
							select {
							case <-done:
							case <-time.After(30 * time.Second):
								require.FailNowf(t, "filterOrders calls sharing a request must return", "the %s side's %s calls did not return", sc.name, a)
							}
							for i := range results {
								assertFiltered(t, matching(orders()), results[i], "a listing filtered by calls sharing a request")
							}
							assert.Equalf(t, plain(), req, "filterOrders should leave the %s side's %s request its calls share as given", sc.name, a)
						})
					})
				}
			})
		}
	})
}

func TestGetDepositAddress(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	t.Run("returns a deposit address", func(t *testing.T) {
		t.Parallel()
		// GetDepositAddress creates an address when the account holds none on the network
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests, canManipulateRealOrders)
		address, err := ex.GetDepositAddress(t.Context(), currency.BTC, "", "")
		require.NoError(t, err, "GetDepositAddress must not error")
		assert.NotEmpty(t, address.Address, "GetDepositAddress should return an address")
		testCreateDepositAddress(t, ex)
	})
	t.Run("uses the currency's default network", func(t *testing.T) {
		t.Parallel()
		address := func(id, network string) string {
			return `{"id":"` + id + `","address":"` + id + `-address","network":"` + network + `","created_at":"2026-10-18T00:00:00Z","updated_at":"2026-10-18T00:00:00Z","resource":"address"}`
		}
		var created []string
		var mu sync.Mutex
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body string
			switch r.Method + " " + r.URL.Path {
			case http.MethodGet + " /currencies/USDC":
				body = `{"id":"USDC","name":"USD Coin","status":"online","default_network":"ethereum","supported_networks":[{"id":"ethereum","status":"online"},{"id":"solana","status":"online"}]}`
			case http.MethodGet + " /currencies/BTC":
				http.Error(w, `{"message":"NotFound"}`, http.StatusNotFound)
				return
			case http.MethodGet + " /v2/accounts/usdc-account/addresses":
				// The newest address is on another network than the default
				body = `{"pagination":{"limit":100,"order":"desc"},"data":[` + address("solana-1", "solana") + `,` + address("ethereum-1", "ethereum") + `]}`
			case http.MethodGet + " /v2/accounts/empty-account/addresses":
				body = `{"pagination":{"limit":100,"order":"desc"},"data":[]}`
			case http.MethodPost + " /v2/accounts/empty-account/addresses":
				req, err := io.ReadAll(r.Body)
				assert.NoError(t, err, "reading the request should not error")
				mu.Lock()
				created = append(created, string(req))
				mu.Unlock()
				body = `{"data":` + address("ethereum-2", "ethereum") + `}`
			default:
				assert.Failf(t, "GetDepositAddress should read the currency and the account's addresses", "%s %s", r.Method, r.URL.Path)
				http.NotFound(w, r)
				return
			}
			_, err := w.Write([]byte(body))
			assert.NoError(t, err, "writing the response should not error")
		}))
		got, err := ex.GetDepositAddress(t.Context(), currency.USDC, "usdc-account", "")
		require.NoError(t, err, "GetDepositAddress must not error")
		assert.Equal(t, "ethereum", got.Chain, "GetDepositAddress should return an address on the currency's default network when none is given")
		got, err = ex.GetDepositAddress(t.Context(), currency.USDC, "usdc-account", "solana")
		require.NoError(t, err, "GetDepositAddress must not error for a network given")
		assert.Equal(t, "solana-1-address", got.Address, "GetDepositAddress should return an address on the network given")
		got, err = ex.GetDepositAddress(t.Context(), currency.USDC, "empty-account", "")
		require.NoError(t, err, "GetDepositAddress must not error when it creates an address")
		assert.Equal(t, "ethereum", got.Chain, "GetDepositAddress should create an address on the default network")
		assert.Equal(t, []string{`{"network":"ethereum"}`}, created, "GetDepositAddress should create the address on the currency's default network")
		_, err = ex.GetDepositAddress(t.Context(), currency.BTC, "usdc-account", "")
		assert.Error(t, err, "GetDepositAddress should report a currency whose default network it cannot read")
	})
}

// testCreateDepositAddress asks ex for a deposit address on the ethereum network, which the mock creates, when it is
// mocked and not recording, as creating one changes the account
func testCreateDepositAddress(t *testing.T, ex *Exchange) {
	t.Helper()
	if !mockTests || ex.HTTPRecording {
		return
	}
	created, err := ex.GetDepositAddress(t.Context(), currency.BTC, testAppAccountID, "ethereum")
	require.NoError(t, err, "GetDepositAddress must not error when it creates an address")
	assert.Equal(t, "ethereum", created.Chain, "GetDepositAddress should create an address on the network asked for")
}

// testCryptoWithdrawalRequest returns the documented send of 0.1 BTC, from the mock's recorded account
func testCryptoWithdrawalRequest(exchangeName string) *withdraw.Request {
	return &withdraw.Request{
		Exchange:         exchangeName,
		Currency:         currency.BTC,
		Amount:           0.1,
		Type:             withdraw.Crypto,
		WalletID:         testAppAccountID,
		IdempotencyToken: "df087dce-92a8-45cf-b112-60aad22c0976",
		Crypto:           withdraw.CryptoRequest{Address: "1AUJ8z5RuHRTqD1eikyfUUetzGmdWLGkpT", Chain: "bitcoin"},
		Travel:           withdraw.TravelRule{IsSelf: true, BeneficiaryWalletType: AppTravelRuleWalletTypeExchange},
	}
}

func TestWithdrawCryptocurrencyFunds(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	_, err := ex.WithdrawCryptocurrencyFunds(t.Context(), &withdraw.Request{})
	require.Error(t, err, "WithdrawCryptocurrencyFunds must validate the request")
	t.Run("refuses a send of more bitcoin than will ever exist", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mock records the documented send, which the next case checks")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		// The send is built to be refused, so a live test sends nothing: 21,000,001 BTC, from the account's own bitcoin
		// account, to a string that is no bitcoin address
		req := testCryptoWithdrawalRequest(ex.Name)
		req.Amount, req.WalletID, req.IdempotencyToken, req.Crypto.Address = 21_000_001, "", "", "gct-test-invalid-address"
		_, err := ex.WithdrawCryptocurrencyFunds(t.Context(), req)
		requireAppRefusedOnMerits(t, err, "WithdrawCryptocurrencyFunds")
	})
	t.Run("sends the withdrawal", func(t *testing.T) {
		t.Parallel()
		if !mockTests || ex.HTTPRecording {
			t.Skip("live tests send nothing, so the case before runs live instead")
		}
		resp, err := ex.WithdrawCryptocurrencyFunds(t.Context(), testCryptoWithdrawalRequest(ex.Name))
		require.NoError(t, err, "WithdrawCryptocurrencyFunds must not error")
		assert.NotEmpty(t, resp.ID, "WithdrawCryptocurrencyFunds should return the send's ID")
	})
}

func TestWithdrawalTravelRule(t *testing.T) {
	t.Parallel()
	assert.Nil(t, withdrawalTravelRule(&withdraw.TravelRule{}), "withdrawalTravelRule should send no details for a withdrawal without any")
	assert.Equal(t, &AppTravelRuleData{IsSelf: AppTravelRuleIsSelfTrue}, withdrawalTravelRule(&withdraw.TravelRule{IsSelf: true}), "withdrawalTravelRule should send a withdrawal to the account itself")
	got := withdrawalTravelRule(&withdraw.TravelRule{
		BeneficiaryWalletType:           AppTravelRuleWalletTypeSelfHosted,
		BeneficiaryName:                 "Jane Citizen",
		BeneficiaryAddress:              withdraw.TravelAddress{Address1: "1 Test Street", City: "Sydney", State: "NSW", Country: "AU", PostalCode: "2000"},
		BeneficiaryFinancialInstitution: "vasp",
		TransferPurpose:                 "rent",
	})
	assert.Equal(t, &AppTravelRuleData{
		BeneficiaryWalletType:           AppTravelRuleWalletTypeSelfHosted,
		IsSelf:                          AppTravelRuleIsSelfFalse,
		BeneficiaryName:                 "Jane Citizen",
		BeneficiaryAddress:              &AppTravelRuleAddress{Address1: "1 Test Street", City: "Sydney", State: "NSW", Country: "AU", PostalCode: "2000"},
		BeneficiaryFinancialInstitution: "vasp",
		TransferPurpose:                 "rent",
	}, got, "withdrawalTravelRule should send a beneficiary's details")
}

// testFiatWithdrawalRequest returns a withdrawal of 10 USD, from the mock's recorded account, to a bank named bankName
func testFiatWithdrawalRequest(exchangeName, bankName string) *withdraw.Request {
	return &withdraw.Request{
		Exchange: exchangeName,
		Currency: currency.USD,
		Amount:   10,
		Type:     withdraw.Fiat,
		WalletID: testAppAccountID,
		Fiat: withdraw.FiatRequest{Bank: banking.Account{
			Enabled: true, AccountName: "Satoshi Nakamoto", AccountNumber: "12345", BankName: bankName, BankAddress: "33 Liberty Street",
			BankPostalCity: "New York", BankCountry: "United States", SWIFTCode: "FRNYUS33", SupportedCurrencies: "USD", SupportedExchanges: exchangeName,
		}},
	}
}

// testWithdrawFiat runs the cases of a fiat withdrawal method, which withdrawFiat calls on ex;
// WithdrawFiatFundsToInternationalBank withdraws as WithdrawFiatFunds does, so both take the same cases
func testWithdrawFiat(t *testing.T, ex *Exchange, method string, withdrawFiat func(context.Context, *withdraw.Request) (*withdraw.ExchangeResponse, error)) {
	t.Helper()
	_, err := withdrawFiat(t.Context(), &withdraw.Request{})
	require.Errorf(t, err, "%s must validate the request", method)
	t.Run("refuses a bank the account has no payment method for", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests, canManipulateRealOrders)
		_, err := withdrawFiat(t.Context(), testFiatWithdrawalRequest(ex.Name, "Unknown bank"))
		assert.ErrorIsf(t, err, errPaymentMethodNotFound, "%s should refuse a bank without a payment method", method)
	})
	t.Run("refuses a withdrawal of more than the account holds", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mock records the documented withdrawal, which the next case checks")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		methods, err := ex.ListPaymentMethods(t.Context())
		require.NoError(t, err, "ListPaymentMethods must not error")
		i := slices.IndexFunc(methods, func(m PaymentMethod) bool { return m.AllowWithdraw && m.Currency.IsFiatCurrency() })
		if i == -1 {
			t.Skip("the account has no payment method to withdraw fiat to")
		}
		accountID, err := ex.appAccountID(t.Context(), methods[i].Currency, "")
		if errors.Is(err, errAccountNotFound) {
			t.Skipf("the account holds no %s account to withdraw from", methods[i].Currency)
		}
		require.NoError(t, err, "appAccountID must not error")
		account, err := e.App().GetAccount(t.Context(), &AppGetAccountRequest{AccountID: accountID})
		require.NoError(t, err, "GetAccount must not error")
		// The withdrawal is built to be refused, so a live test withdraws nothing: twice what the account holds and a
		// trillion more, which stays above any balance a float can hold
		req := testFiatWithdrawalRequest(ex.Name, methods[i].Name)
		req.Amount, req.Currency, req.WalletID, req.Fiat.Bank.SupportedCurrencies = 2*account.Balance.Amount.Float64()+1e12, methods[i].Currency, accountID, methods[i].Currency.String()
		_, err = withdrawFiat(t.Context(), req)
		requireAppRefusedOnMerits(t, err, method)
	})
	t.Run("withdraws to the payment method its bank names", func(t *testing.T) {
		t.Parallel()
		if !mockTests || ex.HTTPRecording {
			t.Skip("live tests withdraw nothing, so the cases before run live instead")
		}
		resp, err := withdrawFiat(t.Context(), testFiatWithdrawalRequest(ex.Name, "ALLY BANK ******1234"))
		require.NoErrorf(t, err, "%s must not error", method)
		assert.NotEmptyf(t, resp.ID, "%s should return the withdrawal's ID", method)
	})
}

func TestWithdrawFiatFunds(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	testWithdrawFiat(t, ex, "WithdrawFiatFunds", func(ctx context.Context, w *withdraw.Request) (*withdraw.ExchangeResponse, error) {
		return ex.WithdrawFiatFunds(ctx, w)
	})
}

func TestWithdrawFiatFundsToInternationalBank(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	testWithdrawFiat(t, ex, "WithdrawFiatFundsToInternationalBank", func(ctx context.Context, w *withdraw.Request) (*withdraw.ExchangeResponse, error) {
		return ex.WithdrawFiatFundsToInternationalBank(ctx, w)
	})
}

func TestGetFeeByType(t *testing.T) { //nolint:tparallel // the cases share ex and unloaded in order
	t.Parallel()
	ex := newWrapperTestExchange(t)
	_, err := ex.GetFeeByType(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFeeByType must refuse a nil fee builder")
	_, err = ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyWithdrawalFee})
	require.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetFeeByType must refuse a fee type it does not estimate")
	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name string
		f    exchange.FeeBuilder
		exp  float64
	}{
		{"taker", exchange.FeeBuilder{FeeType: exchange.OfflineTradeFee, Pair: currency.NewBTCUSD(), PurchasePrice: 100, Amount: 2}, 2.4},
		{"maker", exchange.FeeBuilder{FeeType: exchange.OfflineTradeFee, Pair: currency.NewBTCUSD(), PurchasePrice: 100, Amount: 2, IsMaker: true}, 1.2},
		{"stable pair taker", exchange.FeeBuilder{FeeType: exchange.OfflineTradeFee, Pair: currency.NewPair(currency.USDT, currency.USD), PurchasePrice: 1, Amount: 1000}, 0.045},
		{"stable pair maker", exchange.FeeBuilder{FeeType: exchange.OfflineTradeFee, Pair: currency.NewPair(currency.USDT, currency.USD), PurchasePrice: 1, Amount: 1000, IsMaker: true}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fee, err := ex.GetFeeByType(t.Context(), &tc.f)
			require.NoErrorf(t, err, "GetFeeByType must not error for %+v", tc.f)
			assert.InDeltaf(t, tc.exp, fee, 1e-12, "GetFeeByType should estimate %+v", tc.f)
		})
	}
	// Only this case needs credentials, so a live run without them skips it alone; it shares ex in order with the others
	t.Run("estimates at the account's fee tier", func(t *testing.T) {
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
		fee, err := ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: currency.NewBTCUSD(), PurchasePrice: 100, Amount: 2})
		require.NoError(t, err, "GetFeeByType must not error at the account's fee tier")
		assert.Positive(t, fee, "GetFeeByType should estimate a fee at the account's fee tier")
	})

	// US derivatives are charged by the contract, and the gateway's perpetuals at their own tier. The cases share ex in
	// order, so each also checks that a call keeps nothing from the last
	for _, p := range []currency.Pair{testUSDCPerpetual, testCoinPerpetual, datedFuture(t)} {
		t.Run(p.String(), func(t *testing.T) {
			_, err := ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.OfflineTradeFee, Pair: p, PurchasePrice: 100, Amount: 2})
			assert.ErrorIsf(t, err, common.ErrFunctionNotSupported, "GetFeeByType should refuse to estimate %s's fees as spot's", p)
		})
	}
	// Before pairs load, the symbols name the derivatives
	unloaded := new(Exchange)
	unloaded.SetDefaults()
	// The cases share unloaded in order, so each also checks that a call keeps nothing from the last
	for _, p := range []currency.Pair{testUSDCPerpetual, testCoinPerpetual, testDatedFuture} {
		t.Run(p.String()+" before pairs load", func(t *testing.T) {
			_, err := unloaded.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.OfflineTradeFee, Pair: p, PurchasePrice: 100, Amount: 2})
			assert.ErrorIsf(t, err, common.ErrFunctionNotSupported, "GetFeeByType should refuse to estimate %s's fees as spot's before pairs load", p)
		})
	}
	fee, err := unloaded.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.OfflineTradeFee, Pair: currency.NewBTCUSD(), PurchasePrice: 100, Amount: 2})
	require.NoError(t, err, "GetFeeByType must not error for a spot pair before pairs load")
	assert.InDelta(t, 2.4, fee, 1e-12, "GetFeeByType should estimate a spot pair's fee before pairs load")
	// Without valid credentials the lowest tier is estimated, leaving the request as it was
	offline := newWrapperTestExchange(t)
	offline.SkipAuthCheck = false
	offline.SetCredentials(nil)
	f := &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: currency.NewBTCUSD(), PurchasePrice: 100, Amount: 2}
	fee, err = offline.GetFeeByType(t.Context(), f)
	require.NoError(t, err, "GetFeeByType must not error without credentials")
	assert.InDelta(t, 2.4, fee, 1e-12, "GetFeeByType should estimate the lowest tier's fee without credentials")
	assert.Equal(t, exchange.CryptocurrencyTradeFee, f.FeeType, "GetFeeByType should leave the request's fee type as it was")
}

func TestDerivativesPairAsset(t *testing.T) {
	t.Parallel()
	loaded := newWrapperTestExchange(t)
	for _, tc := range []struct {
		name string
		ex   *Exchange
		p    currency.Pair
		a    asset.Item
		exp  bool
	}{
		{"loaded spot pair", loaded, currency.NewBTCUSD(), asset.Spot, false},
		{"loaded US derivative", loaded, testFuturesPair, asset.Futures, true},
		{"loaded USDC perpetual", loaded, testUSDCPerpetual, asset.USDCMarginedFutures, true},
		{"loaded inverse perpetual", loaded, testCoinPerpetual, asset.CoinMarginedFutures, true},
		{"spot pair", new(Exchange), currency.NewBTCUSD(), asset.Empty, false},
		{"US derivative", new(Exchange), testFuturesPair, asset.Futures, true},
		{"US derivative in lower case", new(Exchange), testFuturesPair.Lower(), asset.Futures, true},
		{"USDC perpetual", new(Exchange), testUSDCPerpetual, asset.USDCMarginedFutures, true},
		{"USDC perpetual in lower case", new(Exchange), testUSDCPerpetual.Lower(), asset.USDCMarginedFutures, true},
		{"inverse perpetual", new(Exchange), testCoinPerpetual, asset.CoinMarginedFutures, true},
		{"inverse perpetual in lower case", new(Exchange), testCoinPerpetual.Lower(), asset.CoinMarginedFutures, true},
		{"USDC perpetual with another delimiter", new(Exchange), currency.NewPair(testUSDCPerpetual.Base, testUSDCPerpetual.Quote), asset.USDCMarginedFutures, true},
		{"inverse perpetual with another delimiter", new(Exchange), currency.NewPair(testCoinPerpetual.Base, testCoinPerpetual.Quote), asset.CoinMarginedFutures, true},
		{"pair naming -CDE before its end", new(Exchange), currency.NewPairWithDelimiter("BIP", "20DEC30-CDE-USD", currency.DashDelimiter), asset.Empty, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a, derivative := tc.ex.derivativesPairAsset(tc.p)
			assert.Equalf(t, tc.exp, derivative, "derivativesPairAsset should report whether a %s is a derivative", tc.name)
			assert.Equalf(t, tc.a, a, "derivativesPairAsset should return the asset a %s trades as", tc.name)
		})
	}
}

func TestIsStablePair(t *testing.T) {
	t.Parallel()
	assert.True(t, isStablePair(currency.NewPair(currency.USDT, currency.USDC)), "isStablePair should report USDT-USDC")
	assert.False(t, isStablePair(currency.NewBTCUSD()), "isStablePair should not report BTC-USD")
}

func TestGetAvailableTransferChains(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	_, err := ex.GetAvailableTransferChains(t.Context(), currency.EMPTYCODE)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetAvailableTransferChains must refuse an empty currency")
	chains, err := ex.GetAvailableTransferChains(t.Context(), currency.BTC)
	require.NoError(t, err, "GetAvailableTransferChains must not error")
	assert.Contains(t, chains, "bitcoin", "GetAvailableTransferChains should return bitcoin for BTC")

	t.Run("reports a currency no network transfers", func(t *testing.T) {
		t.Parallel()
		// A delisted currency's only network is delisted with it
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !assert.Equal(t, "/currencies/ACX", r.URL.Path, "GetAvailableTransferChains should ask for the currency") {
				http.NotFound(w, r)
				return
			}
			_, err := w.Write([]byte(`{"id":"ACX","name":"Across Protocol","min_size":"0.00000001","status":"delisted","message":"","max_precision":"0.00000001","convertible_to":[],"details":{"type":"crypto","symbol":null,"network_confirmations":14,"sort_order":500,"push_payment_methods":["crypto"],"group_types":[],"display_name":null,"processing_time_seconds":null,"min_withdrawal_amount":1e-08,"max_withdrawal_amount":17000000},"default_network":"ethereum","supported_networks":[{"id":"ethereum","name":"Ethereum","status":"delisted","contract_address":"0x44108f0223A3C3028F5Fe7AEC7f9bb2E66beF82F","min_withdrawal_amount":1e-08,"max_withdrawal_amount":17000000,"network_confirmations":14,"processing_time_seconds":null,"destination_tag_regex":null,"is_evm_network":true}],"display_name":"ACX"}`))
			assert.NoError(t, err, "writing the response should not error")
		}))
		chains, err := ex.GetAvailableTransferChains(t.Context(), currency.NewCode("ACX"))
		assert.ErrorIs(t, err, errNoTransferChains, "GetAvailableTransferChains should report a currency no network transfers")
		assert.Nil(t, chains, "GetAvailableTransferChains should return no networks for a currency no network transfers")
	})
}

func TestGetHistoricCandles(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	start, end := wrapperWindow(4 * time.Hour)
	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		a        asset.Item
		p        currency.Pair
		interval kline.Interval
	}{
		{asset.Spot, currency.NewBTCUSD(), kline.OneHour},
		{asset.Futures, testFuturesPair, kline.OneHour},
		{asset.USDCMarginedFutures, testUSDCPerpetual, kline.OneHour},
		{asset.CoinMarginedFutures, testCoinPerpetual, kline.FourHour},
	} {
		t.Run(tc.a.String(), func(t *testing.T) {
			candles, err := ex.GetHistoricCandles(t.Context(), tc.p, tc.a, tc.interval, start, end)
			require.NoErrorf(t, err, "GetHistoricCandles must not error for %s %s", tc.a, tc.p)
			require.NotEmptyf(t, candles.Candles, "GetHistoricCandles must return %s %s candles", tc.a, tc.p)
			assert.Equalf(t, tc.interval, candles.Interval, "GetHistoricCandles should return %s candles", tc.interval)
			for i := range candles.Candles {
				assert.Truef(t, candles.Candles[i].Time.Equal(candles.Candles[i].Time.Truncate(tc.interval.Duration())), "GetHistoricCandles should align %s %s candles to UTC, got %s", tc.a, tc.interval, candles.Candles[i].Time)
			}
			if mockTests && tc.a == asset.CoinMarginedFutures {
				require.Len(t, candles.Candles, 1, "GetHistoricCandles must return one 4 hour candle for the window")
				c := candles.Candles[0]
				assert.Equal(t, start, c.Time, "GetHistoricCandles should start the 4 hour candle at the window's start")
				if !ex.HTTPRecording {
					assert.Equal(t, []float64{81410.5, 81983.5, 81314.5, 81859.5}, []float64{c.Open, c.High, c.Low, c.Close}, "GetHistoricCandles should build the 4 hour candle from the 2 hour candles")
					assert.InDelta(t, 1661.64346131, c.Volume, 1e-9, "GetHistoricCandles should sum the 2 hour candles' volumes")
				}
			}
		})
	}

	t.Run("reports the gateway's mismatched candle fields", func(t *testing.T) {
		t.Parallel()
		// The gateway sends each candle field as a list of its own, a value a tick; this reply's opens are a value short
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !assert.Equal(t, "/api/v2/public/get_tradingview_chart_data", r.URL.Path, "GetHistoricCandles should ask the gateway for its chart data") {
				http.NotFound(w, r)
				return
			}
			_, err := w.Write([]byte(`{"jsonrpc":"2.0","result":{"volume":[1363.5861,1761.8297],"ticks":[1792281600000,1792285200000],"status":"ok","open":[81411.8],"low":[81320.3,81442.3],"high":[81541.9,81824.6],"cost":[111005979.72961,143816485.88879],"close":[81466.2,81581.9]}}`))
			assert.NoError(t, err, "writing the response should not error")
		}))
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.USDCMarginedFutures, currency.Pairs{testUSDCPerpetual}, false), "StorePairs must not error for available pairs")
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.USDCMarginedFutures, currency.Pairs{testUSDCPerpetual}, true), "StorePairs must not error for enabled pairs")
		require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.USDCMarginedFutures, true), "SetAssetEnabled must not error")
		candles, err := ex.GetHistoricCandles(t.Context(), testUSDCPerpetual, asset.USDCMarginedFutures, kline.OneHour, testWrapperWindowStart, testWrapperWindowStart.Add(2*time.Hour))
		assert.ErrorIs(t, err, errCandleFieldsMismatch, "GetHistoricCandles should report candle fields of different lengths")
		assert.Nil(t, candles, "GetHistoricCandles should return no candles from fields of different lengths")
	})
}

func TestGetHistoricCandlesFullWindow(t *testing.T) {
	t.Parallel()
	// Coinbase includes both ends of a window and keeps its latest 350 candles, newest first
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hour := int64(time.Hour / time.Second)
		start, err := strconv.ParseInt(r.URL.Query().Get("start"), 10, 64)
		if !assert.NoError(t, err, "the candles request should hold a start") {
			return
		}
		end, err := strconv.ParseInt(r.URL.Query().Get("end"), 10, 64)
		if !assert.NoError(t, err, "the candles request should hold an end") {
			return
		}
		last := end - end%hour
		first := max((start+hour-1)/hour*hour, last-(maximumCandles-1)*hour)
		var candles []string
		for at := last; at >= first; at -= hour {
			candles = append(candles, `{"start":"`+strconv.FormatInt(at, 10)+`","low":"1","high":"3","open":"2","close":"2","volume":"1"}`)
		}
		_, err = w.Write([]byte(`{"candles":[` + strings.Join(candles, ",") + `]}`))
		assert.NoError(t, err, "writing the candles should not error")
	}))
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	candles, err := ex.GetHistoricCandles(t.Context(), currency.NewBTCUSD(), asset.Spot, kline.OneHour, start, start.Add(maximumCandles*time.Hour))
	require.NoError(t, err, "GetHistoricCandles must not error for a full window")
	require.Len(t, candles.Candles, maximumCandles, "GetHistoricCandles must return a full window's candles")
	assert.Equal(t, start, candles.Candles[0].Time, "GetHistoricCandles should return the candle at the window's start")
	extended, err := ex.GetHistoricCandlesExtended(t.Context(), currency.NewBTCUSD(), asset.Spot, kline.OneHour, start, start.Add(2*maximumCandles*time.Hour))
	require.NoError(t, err, "GetHistoricCandlesExtended must not error for two full windows")
	require.Len(t, extended.Candles, 2*maximumCandles, "GetHistoricCandlesExtended must return both windows' candles")
	for i := range extended.Candles {
		assert.Equalf(t, start.Add(time.Duration(i)*time.Hour), extended.Candles[i].Time, "GetHistoricCandlesExtended should return candle %d of an unbroken series", i)
		assert.Equalf(t, 2.0, extended.Candles[i].Open, "GetHistoricCandlesExtended should return Coinbase's candle %d rather than padding", i)
	}
}

func TestGetHistoricCandlesExtended(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	start, end := wrapperWindow(4 * time.Hour)
	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		a asset.Item
		p currency.Pair
	}{{asset.Spot, currency.NewBTCUSD()}, {asset.USDCMarginedFutures, testUSDCPerpetual}} {
		t.Run(tc.a.String(), func(t *testing.T) {
			candles, err := ex.GetHistoricCandlesExtended(t.Context(), tc.p, tc.a, kline.OneHour, start, end)
			require.NoErrorf(t, err, "GetHistoricCandlesExtended must not error for %s %s", tc.a, tc.p)
			assert.NotEmptyf(t, candles.Candles, "GetHistoricCandlesExtended should return %s %s candles", tc.a, tc.p)
		})
	}
	t.Run("builds the gateway's 6 hour candles across requests", func(t *testing.T) {
		t.Parallel()
		// The gateway's 2 hour candles include the one at the window's end, each of volume 1
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start, err := strconv.ParseInt(r.URL.Query().Get("start_timestamp"), 10, 64)
			if !assert.NoError(t, err, "the candles request should hold a start") {
				return
			}
			end, err := strconv.ParseInt(r.URL.Query().Get("end_timestamp"), 10, 64)
			if !assert.NoError(t, err, "the candles request should hold an end") {
				return
			}
			twoHours := (2 * time.Hour).Milliseconds()
			var ticks, values []string
			for at := (start + twoHours - 1) / twoHours * twoHours; at <= end; at += twoHours {
				ticks = append(ticks, strconv.FormatInt(at, 10))
				values = append(values, "1")
			}
			list := strings.Join(values, ",")
			_, err = w.Write([]byte(`{"jsonrpc":"2.0","result":{"status":"ok","ticks":[` + strings.Join(ticks, ",") + `],"open":[` + list + `],"high":[` + list + `],"low":[` + list + `],"close":[` + list + `],"volume":[` + list + `],"cost":[` + list + `]}}`))
			assert.NoError(t, err, "writing the candles should not error")
		}))
		start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		candles, err := ex.GetHistoricCandlesExtended(t.Context(), testCoinPerpetual, asset.CoinMarginedFutures, kline.SixHour, start, start.Add((maximumCandles+1)*6*time.Hour))
		require.NoError(t, err, "GetHistoricCandlesExtended must not error")
		require.Len(t, candles.Candles, maximumCandles+1, "GetHistoricCandlesExtended must return every 6 hour candle across both requests")
		for i := range candles.Candles {
			assert.Equalf(t, 3.0, candles.Candles[i].Volume, "the 6 hour candle at %s should be built from three 2 hour candles", candles.Candles[i].Time)
		}
	})
}

func TestGetCandles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		a        asset.Item
		p        currency.Pair
		interval kline.Interval
	}{
		{asset.Spot, currency.NewBTCUSD().Format(productIDFormat), kline.OneHour},
		{asset.Futures, testFuturesPair, kline.OneHour},
		{asset.USDCMarginedFutures, testUSDCPerpetual, kline.OneHour},
		{asset.CoinMarginedFutures, testCoinPerpetual, kline.FourHour},
	} {
		t.Run(tc.a.String(), func(t *testing.T) {
			t.Parallel()
			start, end := wrapperWindow(4 * time.Hour)
			candles, err := newWrapperTestExchange(t).getCandles(t.Context(), tc.p, tc.a, tc.interval, start, end)
			require.NoErrorf(t, err, "getCandles must not error for %s %s", tc.a, tc.p)
			require.NotEmptyf(t, candles, "getCandles must return %s %s candles", tc.a, tc.p)
			assert.Truef(t, slices.IsSortedFunc(candles, func(a, b kline.Candle) int { return a.Time.Compare(b.Time) }), "getCandles should return %s candles oldest first", tc.a)
			assert.Truef(t, candles[len(candles)-1].Time.Before(end), "getCandles should leave out the %s candle at the window's end", tc.a)
		})
	}
	start := time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)
	t.Run("asks Coinbase for the candles before the window's end", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var asked []string
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			asked = append(asked, r.URL.RequestURI())
			mu.Unlock()
			_, err := w.Write([]byte(`{"candles":[{"start":"1792285200","low":"3","high":"6","open":"4","close":"5","volume":"7"},{"start":"1792281600","low":"1","high":"5","open":"2","close":"4","volume":"6"}]}`))
			assert.NoError(t, err, "writing the response should not error")
		}))
		candles, err := ex.getCandles(t.Context(), currency.NewBTCUSD().Format(productIDFormat), asset.Spot, kline.OneHour, start, start.Add(2*time.Hour))
		require.NoError(t, err, "getCandles must not error")
		assert.Equal(t, []kline.Candle{
			{Time: start, Open: 2, High: 5, Low: 1, Close: 4, Volume: 6},
			{Time: start.Add(time.Hour), Open: 4, High: 6, Low: 3, Close: 5, Volume: 7},
		}, candles, "getCandles should return oldest first the candles Coinbase sends newest first")
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, []string{"/api/v3/brokerage/market/products/BTC-USD/candles?end=1792288799&granularity=ONE_HOUR&start=1792281600"}, asked, "getCandles should end its request a second before the window ends")
	})
	for _, tc := range []struct {
		name     string
		a        asset.Item
		interval kline.Interval
		err      error
	}{
		{"refuses an interval Advanced Trade does not serve", asset.Spot, kline.ThreeMin, kline.ErrUnsupportedInterval},
		{"refuses an asset Coinbase does not trade", asset.Options, kline.OneHour, asset.ErrNotSupported},
		{"returns a failed Advanced Trade request", asset.Spot, kline.OneHour, request.ErrBadStatus},
		{"returns a failed gateway request", asset.USDCMarginedFutures, kline.OneHour, request.ErrBadStatus},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			candles, err := newUnavailableServerExchange(t).getCandles(t.Context(), currency.NewBTCUSD(), tc.a, tc.interval, start, start.Add(time.Hour))
			assert.ErrorIs(t, err, tc.err, "getCandles should return the expected error")
			assert.Nil(t, candles, "getCandles should return no candles beside an error")
		})
	}
}

func TestCandleGranularity(t *testing.T) {
	t.Parallel()
	for interval, exp := range map[kline.Interval]string{
		kline.OneMin: GranularityOneMinute, kline.FiveMin: GranularityFiveMinute, kline.FifteenMin: GranularityFifteenMinute,
		kline.ThirtyMin: GranularityThirtyMinute, kline.OneHour: GranularityOneHour, kline.TwoHour: GranularityTwoHour,
		kline.FourHour: GranularityFourHour, kline.SixHour: GranularitySixHour, kline.OneDay: GranularityOneDay,
	} {
		t.Run(interval.Short(), func(t *testing.T) {
			t.Parallel()
			got, err := candleGranularity(interval)
			require.NoErrorf(t, err, "candleGranularity must not error for %s", interval)
			assert.Equalf(t, exp, got, "candleGranularity should convert %s", interval)
		})
	}
	t.Run("an interval Advanced Trade does not serve", func(t *testing.T) {
		t.Parallel()
		_, err := candleGranularity(kline.ThreeMin)
		assert.ErrorIs(t, err, kline.ErrUnsupportedInterval, "candleGranularity should refuse an interval Advanced Trade does not serve")
	})
}

func TestDerivativesCandles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		p        currency.Pair
		interval kline.Interval
	}{{testUSDCPerpetual, kline.OneHour}, {testCoinPerpetual, kline.FourHour}} {
		t.Run(tc.p.String(), func(t *testing.T) {
			t.Parallel()
			start, end := wrapperWindow(4 * time.Hour)
			candles, err := newWrapperTestExchange(t).derivativesCandles(t.Context(), tc.p.String(), tc.interval, start, end)
			require.NoErrorf(t, err, "derivativesCandles must not error for %s", tc.p)
			require.NotEmptyf(t, candles, "derivativesCandles must return %s candles", tc.p)
			assert.Truef(t, candles[len(candles)-1].Time.Before(end), "derivativesCandles should leave out the %s candle at the window's end", tc.p)
		})
	}
	start := time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)
	fields := map[string]string{"open": "[1,2,3]", "high": "[4,9,6]", "low": "[1,0.5,2]", "close": "[2,3,5]", "volume": "[1,2,4]"}
	// chartData returns three 2 hour candles, with any field given sent in place of its own
	chartData := func(field, values string) string {
		sent := maps.Clone(fields)
		sent[field] = values
		return `{"jsonrpc":"2.0","result":{"status":"ok","ticks":[1792281600000,1792288800000,1792296000000],"open":` + sent["open"] + `,"high":` + sent["high"] + `,"low":` + sent["low"] + `,"close":` + sent["close"] + `,"volume":` + sent["volume"] + `,"cost":[2,5,16]}}`
	}
	for _, tc := range []struct {
		name     string
		interval kline.Interval
		exp      []kline.Candle
	}{
		{"returns the candles of an interval the gateway aligns to UTC", kline.TwoHour, []kline.Candle{
			{Time: start, Open: 1, High: 4, Low: 1, Close: 2, Volume: 1},
			{Time: start.Add(2 * time.Hour), Open: 2, High: 9, Low: 0.5, Close: 3, Volume: 2},
			{Time: start.Add(4 * time.Hour), Open: 3, High: 6, Low: 2, Close: 5, Volume: 4},
		}},
		{"builds those of any other interval from 2 hour candles", kline.SixHour, []kline.Candle{{Time: start, Open: 1, High: 9, Low: 0.5, Close: 5, Volume: 7}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var asked []string
			ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				asked = append(asked, r.URL.RequestURI())
				mu.Unlock()
				writeJSONRPC(t, w, chartData("open", fields["open"]))
			}))
			candles, err := ex.derivativesCandles(t.Context(), "BTC_USDC-PERPETUAL", tc.interval, start, start.Add(6*time.Hour))
			require.NoError(t, err, "derivativesCandles must not error")
			assert.Equal(t, tc.exp, candles, "derivativesCandles should return the window's candles, oldest first")
			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, []string{"/api/v2/public/get_tradingview_chart_data?end_timestamp=1792303199999&instrument_name=BTC_USDC-PERPETUAL&resolution=120&start_timestamp=1792281600000"}, asked, "derivativesCandles should ask for the 2 hour candles before the window's end")
		})
	}
	for field := range fields {
		for name, values := range map[string]string{"short of a " + field: "[1,2]", "with an extra " + field: "[1,2,3,4]"} {
			t.Run("refuses a reply "+name, func(t *testing.T) {
				t.Parallel()
				candles, err := newResponseServerExchange(t, chartData(field, values)).derivativesCandles(t.Context(), "BTC_USDC-PERPETUAL", kline.TwoHour, start, start.Add(6*time.Hour))
				assert.ErrorIsf(t, err, errCandleFieldsMismatch, "derivativesCandles should refuse a reply %s", name)
				assert.Nilf(t, candles, "derivativesCandles should return no candles from a reply %s", name)
			})
		}
	}
	t.Run("returns a failed request", func(t *testing.T) {
		t.Parallel()
		candles, err := newUnavailableServerExchange(t).derivativesCandles(t.Context(), "BTC_USDC-PERPETUAL", kline.TwoHour, start, start.Add(6*time.Hour))
		assert.ErrorIs(t, err, request.ErrBadStatus, "derivativesCandles should return the failure of its request")
		assert.Nil(t, candles, "derivativesCandles should return no candles beside an error")
	})
}

func TestDerivativesCandleAligned(t *testing.T) {
	t.Parallel()
	for interval, exp := range map[kline.Interval]bool{
		kline.OneMin: true, kline.ThreeMin: true, kline.FiveMin: true, kline.TenMin: true, kline.FifteenMin: true, kline.ThirtyMin: true, kline.OneHour: true, kline.TwoHour: true,
		kline.ThreeHour: false, kline.FourHour: false, kline.SixHour: false, kline.TwelveHour: false, kline.OneDay: false,
	} {
		t.Run(interval.Short(), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, derivativesCandleAligned(interval), "derivativesCandleAligned should report whether the gateway aligns its %s candles to UTC", interval)
		})
	}
}

func TestAggregateCandles(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 10, 18, 2, 0, 0, 0, time.UTC)
	candles := []kline.Candle{
		{Time: start, Open: 1, High: 3, Low: 1, Close: 2, Volume: 1},
		{Time: start.Add(2 * time.Hour), Open: 2, High: 5, Low: 0.5, Close: 4, Volume: 2},
		{Time: start.Add(4 * time.Hour), Open: 4, High: 4, Low: 3, Close: 3, Volume: 3},
	}
	assert.Equal(t, []kline.Candle{
		{Time: start.Add(-2 * time.Hour), Open: 1, High: 5, Low: 0.5, Close: 4, Volume: 3},
		{Time: start.Add(4 * time.Hour), Open: 4, High: 4, Low: 3, Close: 3, Volume: 3},
	}, aggregateCandles(candles, kline.SixHour), "aggregateCandles should merge candles into UTC aligned candles of the longer interval")
	assert.Empty(t, aggregateCandles(nil, kline.OneDay), "aggregateCandles should return nothing for no candles")
}

func TestGetServerTime(t *testing.T) { //nolint:tparallel // the cases share ex in order
	t.Parallel()
	ex := newWrapperTestExchange(t)
	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for _, a := range []asset.Item{asset.Spot, asset.USDCMarginedFutures} {
		t.Run(a.String(), func(t *testing.T) {
			st, err := ex.GetServerTime(t.Context(), a)
			require.NoErrorf(t, err, "GetServerTime must not error for %s", a)
			assert.Falsef(t, st.IsZero(), "GetServerTime should return a time for %s", a)
		})
	}
}

func TestGetFuturesContractDetails(t *testing.T) { //nolint:tparallel // the cases share ex in order
	t.Parallel()
	ex := newWrapperTestExchange(t)
	_, err := ex.GetFuturesContractDetails(t.Context(), asset.Spot)
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset, "GetFuturesContractDetails must refuse a spot asset")
	_, err = ex.GetFuturesContractDetails(t.Context(), asset.USDTMarginedFutures)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetFuturesContractDetails must refuse a futures asset Coinbase does not trade")
	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for a, pairs := range wrapperTestPairs(t) {
		if !a.IsFutures() {
			continue
		}
		t.Run(a.String(), func(t *testing.T) {
			contracts, err := ex.GetFuturesContractDetails(t.Context(), a)
			require.NoErrorf(t, err, "GetFuturesContractDetails must not error for %s", a)
			i := slices.IndexFunc(contracts, func(c futures.Contract) bool { return c.Name.Equal(pairs[0]) })
			require.NotEqualf(t, -1, i, "GetFuturesContractDetails must return %s", pairs[0])
			assert.Equalf(t, futures.Perpetual, contracts[i].Type, "GetFuturesContractDetails should return %s as perpetual", pairs[0])
			assert.Positivef(t, contracts[i].Multiplier, "GetFuturesContractDetails should return %s's contract size", pairs[0])
			exp := map[asset.Item]futures.ContractSettlementType{asset.Futures: futures.Linear, asset.USDCMarginedFutures: futures.Linear, asset.CoinMarginedFutures: futures.Inverse}[a]
			assert.Equalf(t, exp, contracts[i].SettlementType, "GetFuturesContractDetails should return how %s settles", pairs[0])
		})
	}
	if !mockTests {
		return
	}
	contracts, err := ex.GetFuturesContractDetails(t.Context(), asset.Futures)
	require.NoError(t, err, "GetFuturesContractDetails must not error for futures")
	if !ex.HTTPRecording {
		require.Len(t, contracts, 3, "GetFuturesContractDetails must return every listed US derivative, view only ones among them")
		perpetual := slices.IndexFunc(contracts, func(c futures.Contract) bool { return c.Name.Equal(testFuturesPair) })
		require.NotEqual(t, -1, perpetual, "GetFuturesContractDetails must return the perpetual style US derivative")
		assert.Equal(t, futures.Contract{
			Exchange:           ex.Name,
			Name:               testFuturesPair,
			Underlying:         currency.NewBTCUSD(),
			Asset:              asset.Futures,
			StartDate:          time.Date(2025, 7, 18, 13, 0, 0, 0, time.UTC),
			IsActive:           true,
			Status:             "FCM_TRADING_SESSION_STATE_OPEN",
			Type:               futures.Perpetual,
			SettlementType:     futures.Linear,
			SettlementCurrency: currency.USD,
			MarginCurrency:     currency.USD,
			Multiplier:         0.01,
			LatestRate:         fundingrate.Rate{Time: time.Date(2026, 10, 19, 2, 0, 0, 0, time.UTC), Rate: decimal.MustFromFloat(0.000012)},
		}, contracts[perpetual], "GetFuturesContractDetails should convert a perpetual style US derivative")
		dated := slices.IndexFunc(contracts, func(c futures.Contract) bool { return c.Name.Equal(testDatedFuture) })
		require.NotEqual(t, -1, dated, "GetFuturesContractDetails must return the dated US derivative")
		assert.Equal(t, futures.Monthly, contracts[dated].Type, "GetFuturesContractDetails should return a dated US derivative as monthly")
		assert.Equal(t, time.Date(2026, 10, 30, 16, 0, 0, 0, time.UTC), contracts[dated].EndDate, "GetFuturesContractDetails should return a dated US derivative's expiry")
		viewOnly := slices.IndexFunc(contracts, func(c futures.Contract) bool { return c.Name.Quote.String() == "27NOV26-CDE" })
		require.NotEqual(t, -1, viewOnly, "GetFuturesContractDetails must return the view only US derivative")
		assert.False(t, contracts[viewOnly].IsActive, "GetFuturesContractDetails should return a view only US derivative as inactive")
	}

	contracts, err = ex.GetFuturesContractDetails(t.Context(), asset.CoinMarginedFutures)
	require.NoError(t, err, "GetFuturesContractDetails must not error for coin margined futures")
	if !ex.HTTPRecording {
		assert.Equal(t, []futures.Contract{{
			Exchange:           ex.Name,
			Name:               testCoinPerpetual,
			Underlying:         currency.NewBTCUSD(),
			Asset:              asset.CoinMarginedFutures,
			StartDate:          time.UnixMilli(1534242287000),
			IsActive:           true,
			Status:             "open",
			Type:               futures.Perpetual,
			SettlementType:     futures.Inverse,
			SettlementCurrency: currency.BTC,
			MarginCurrency:     currency.BTC,
			Multiplier:         10,
			MaxLeverage:        50,
		}}, contracts, "GetFuturesContractDetails should convert the gateway's inverse perpetual")
	}
}

func TestDerivativesSettlementType(t *testing.T) {
	t.Parallel()
	for instrumentType, exp := range map[string]futures.ContractSettlementType{"reversed": futures.Inverse, "linear": futures.Linear} {
		t.Run(instrumentType, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, derivativesSettlementType(instrumentType), "derivativesSettlementType should return how a %s instrument settles", instrumentType)
		})
	}
}

func TestGetLatestFundingRates(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	_, err := ex.GetLatestFundingRates(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetLatestFundingRates must refuse a nil request")
	_, err = ex.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Futures, IncludePredictedRate: true})
	require.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetLatestFundingRates must refuse to predict rates")
	_, err = ex.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Spot})
	require.ErrorIs(t, err, futures.ErrNotPerpetualFuture, "GetLatestFundingRates must refuse spot")
	_, err = ex.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Futures, Pair: datedFuture(t)})
	require.ErrorIs(t, err, futures.ErrNotPerpetualFuture, "GetLatestFundingRates must refuse a dated future")
	rates, err := ex.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Futures, Pair: testFuturesPair})
	require.NoError(t, err, "GetLatestFundingRates must not error for a perpetual style future")
	require.Len(t, rates, 1, "GetLatestFundingRates must return the future's rate")
	if mockTests && !ex.HTTPRecording {
		lastFunding := time.Date(2026, 10, 19, 2, 0, 0, 0, time.UTC)
		assert.Equal(t, fundingrate.LatestRateResponse{
			Exchange:       ex.Name,
			Asset:          asset.Futures,
			Pair:           testFuturesPair,
			LatestRate:     fundingrate.Rate{Time: lastFunding, Rate: decimal.MustFromFloat(0.000012)},
			TimeOfNextRate: lastFunding.Add(time.Hour),
			TimeChecked:    rates[0].TimeChecked,
		}, rates[0], "GetLatestFundingRates should return the future's hourly funding rate")
	}
	assert.False(t, rates[0].LatestRate.Time.IsZero(), "GetLatestFundingRates should return when the future last paid funding")
	assert.True(t, rates[0].TimeOfNextRate.After(rates[0].LatestRate.Time), "GetLatestFundingRates should return when the future next pays funding")
	rates, err = ex.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Futures})
	require.NoError(t, err, "GetLatestFundingRates must not error for every enabled future")
	require.Len(t, rates, 1, "GetLatestFundingRates must return the enabled perpetual style future's rate alone")
	assert.True(t, rates[0].Pair.Equal(testFuturesPair), "GetLatestFundingRates should return the enabled perpetual style future")

	gateway := ex
	if mockTests {
		var venue *derivativesVenue
		gateway, venue = newDerivativesWebsocketTestExchange(t)
		for a, pairs := range wrapperTestPairs(t) {
			require.NoErrorf(t, gateway.CurrencyPairs.StorePairs(a, pairs, false), "StorePairs must not error for available %s pairs", a)
			require.NoErrorf(t, gateway.CurrencyPairs.StorePairs(a, pairs, true), "StorePairs must not error for enabled %s pairs", a)
		}
		// The window ends now, so the mock answers whatever window is asked for
		venue.override("public/get_funding_rate_history", []byte(`{"result":[{"timestamp":1792368000000,"index_price":82000,"prev_index_price":81900,"interest_8h":0.0001,"interest_1h":0.0000125}]}`))
	}
	rates, err = gateway.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.USDCMarginedFutures})
	require.NoError(t, err, "GetLatestFundingRates must not error for a gateway perpetual")
	require.Len(t, rates, 1, "GetLatestFundingRates must return the enabled gateway perpetual's rate")
	assert.Equal(t, rates[0].LatestRate.Time.Add(derivativesFundingInterval), rates[0].TimeOfNextRate, "GetLatestFundingRates should return when the perpetual next records funding")

	t.Run("reports no perpetual style future among the enabled futures", func(t *testing.T) {
		t.Parallel()
		// The perpetual style future pays funding, but only the dated future is enabled
		ex, asked := newFundingFuturesExchange(t, testDatedFuture)
		rates, err := ex.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Futures})
		assert.ErrorIs(t, err, fundingrate.ErrNoFundingRatesFound, "GetLatestFundingRates should report no perpetual style future among the enabled futures")
		assert.Nil(t, rates, "GetLatestFundingRates should return no rates without an enabled perpetual style future")
		assert.Equal(t, []string{fundingFuturesListPath}, asked(), "GetLatestFundingRates should list the futures")
	})

	t.Run("refuses a gateway asset without enabled pairs", func(t *testing.T) {
		t.Parallel()
		ex, sent := newDerivativesMethodServer(t, func(receivedJSONRPC) string {
			return `{"jsonrpc":"2.0","result":[{"timestamp":1792368000000,"index_price":82000,"prev_index_price":81900,"interest_8h":0.0001,"interest_1h":0.0000125}]}`
		})
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.USDCMarginedFutures, currency.Pairs{testUSDCPerpetual}, false), "StorePairs must not error for available pairs")
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.USDCMarginedFutures, nil, true), "StorePairs must not error for enabled pairs")
		require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.USDCMarginedFutures, true), "SetAssetEnabled must not error")
		rates, err := ex.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.USDCMarginedFutures})
		assert.ErrorIs(t, err, currency.ErrCurrencyPairsEmpty, "GetLatestFundingRates should refuse a gateway asset without enabled pairs")
		assert.Nil(t, rates, "GetLatestFundingRates should return no rates without enabled pairs")
		assert.Empty(t, sent(), "GetLatestFundingRates should ask the gateway for nothing without enabled pairs")
	})

	t.Run("reports a gateway perpetual without funding records", func(t *testing.T) {
		t.Parallel()
		ex, sent := newDerivativesMethodServer(t, func(receivedJSONRPC) string {
			return `{"jsonrpc":"2.0","result":[]}`
		})
		rates, err := ex.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.USDCMarginedFutures, Pair: testUSDCPerpetual})
		assert.ErrorIs(t, err, fundingrate.ErrNoFundingRatesFound, "GetLatestFundingRates should report a perpetual the gateway has no funding records of")
		assert.Nil(t, rates, "GetLatestFundingRates should return no rates without funding records")
		requests := sent()
		require.Len(t, requests, 1, "GetLatestFundingRates must ask for the perpetual's funding history once")
		assert.Equal(t, "public/get_funding_rate_history", requests[0].Method, "GetLatestFundingRates should ask for the perpetual's funding history")
	})
}

// fundingFuturesListPath is the path of newFundingFuturesExchange's futures list, and the parent of each future's own
const fundingFuturesListPath = "/api/v3/brokerage/market/products"

// testSOLFuturesPair is the perpetual style SOL future newFundingFuturesExchange lists
var testSOLFuturesPair = currency.NewPairWithDelimiter("SLP", "20DEC30-CDE", currency.DashDelimiter)

// newFundingFuturesExchange returns an exchange whose US derivatives are the dated testDatedFuture, which pays no
// funding, and the perpetual style testFuturesPair and testSOLFuturesPair, with all three available and the pairs given
// available and enabled, and a function returning the paths it has asked for
func newFundingFuturesExchange(t *testing.T, enabled ...currency.Pair) (ex *Exchange, asked func() []string) {
	t.Helper()
	products := map[string]string{
		testDatedFuture.String():    `{"product_id":"BIT-30OCT26-CDE","price":"82590","product_type":"FUTURE","quote_currency_id":"USD","product_venue":"FCM","future_product_details":{"venue":"cde","contract_code":"BIT","contract_expiry":"2026-10-30T16:00:00Z","contract_size":"0.01","contract_root_unit":"BTC","contract_expiry_type":"EXPIRING","funding_interval":null,"funding_rate":"","funding_time":null}}`,
		testFuturesPair.String():    `{"product_id":"BIP-20DEC30-CDE","price":"82430","product_type":"FUTURE","quote_currency_id":"USD","product_venue":"FCM","future_product_details":{"venue":"cde","contract_code":"BIP","contract_expiry":"2089-12-30T16:00:00Z","contract_size":"0.01","contract_root_unit":"BTC","contract_expiry_type":"EXPIRING","funding_interval":"3600s","funding_rate":"0.000012","funding_time":"2026-10-19T02:00:00Z"}}`,
		testSOLFuturesPair.String(): `{"product_id":"SLP-20DEC30-CDE","price":"84.5","product_type":"FUTURE","quote_currency_id":"USD","product_venue":"FCM","future_product_details":{"venue":"cde","contract_code":"SLP","contract_expiry":"2089-12-30T16:00:00Z","contract_size":"5","contract_root_unit":"SOL","contract_expiry_type":"EXPIRING","funding_interval":"3600s","funding_rate":"-0.000008","funding_time":"2026-10-19T02:00:00Z"}}`,
	}
	var mu sync.Mutex
	var paths []string
	ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		body, ok := products[strings.TrimPrefix(r.URL.Path, fundingFuturesListPath+"/")]
		if r.URL.Path == fundingFuturesListPath {
			body, ok = `{"products":[`+products[testDatedFuture.String()]+`,`+products[testFuturesPair.String()]+`,`+products[testSOLFuturesPair.String()]+`],"num_products":3,"pagination":{"has_next":false}}`, true
		}
		if !assert.Truef(t, ok, "the server should only be asked for the futures it lists, not %s", r.URL.Path) {
			http.NotFound(w, r)
			return
		}
		_, err := w.Write([]byte(body))
		assert.NoError(t, err, "writing the response should not error")
	}))
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, currency.Pairs{testDatedFuture, testFuturesPair, testSOLFuturesPair}.Add(enabled...), false), "StorePairs must not error for available pairs")
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, enabled, true), "StorePairs must not error for enabled pairs")
	require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Futures, true), "SetAssetEnabled must not error")
	return ex, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(paths)
	}
}

func TestFuturesLatestFundingRates(t *testing.T) {
	t.Parallel()
	for name, p := range map[string]currency.Pair{"pair": testFuturesPair, "enabled pairs": currency.EMPTYPAIR} {
		t.Run("returns the rate of the perpetual style future among the "+name, func(t *testing.T) {
			t.Parallel()
			rates, err := newWrapperTestExchange(t).futuresLatestFundingRates(t.Context(), p)
			require.NoError(t, err, "futuresLatestFundingRates must not error")
			require.Len(t, rates, 1, "futuresLatestFundingRates must return the perpetual style future's rate alone")
			assert.Equal(t, testFuturesPair, rates[0].Pair, "futuresLatestFundingRates should return the perpetual style future's rate")
			assert.False(t, rates[0].LatestRate.Time.IsZero(), "futuresLatestFundingRates should return when the future last paid funding")
		})
	}
	unlisted := currency.NewPairWithDelimiter("ETP", "20DEC30-CDE", currency.DashDelimiter)
	withEnabled := func(enabled ...currency.Pair) func(*testing.T) *Exchange {
		return func(t *testing.T) *Exchange {
			t.Helper()
			ex, _ := newFundingFuturesExchange(t, enabled...)
			return ex
		}
	}
	withoutFormat := func(t *testing.T) *Exchange {
		t.Helper()
		ex := withEnabled(testFuturesPair)(t)
		ex.CurrencyPairs.Pairs[asset.Futures].RequestFormat = nil
		return ex
	}
	t.Run("returns the rate of each enabled perpetual style future Coinbase lists", func(t *testing.T) {
		t.Parallel()
		ex, asked := newFundingFuturesExchange(t, unlisted, testDatedFuture, testFuturesPair, testSOLFuturesPair)
		rates, err := ex.futuresLatestFundingRates(t.Context(), currency.EMPTYPAIR)
		require.NoError(t, err, "futuresLatestFundingRates must not error")
		got := make(map[currency.Pair]decimal.Decimal, len(rates))
		for i := range rates {
			got[rates[i].Pair] = rates[i].LatestRate.Rate
		}
		assert.Len(t, rates, 2, "futuresLatestFundingRates should return each rate once")
		assert.Equal(t, map[currency.Pair]decimal.Decimal{
			testFuturesPair:    decimal.MustFromFloat(0.000012),
			testSOLFuturesPair: decimal.MustFromFloat(-0.000008),
		}, got, "futuresLatestFundingRates should return the rate each listed perpetual style future reports")
		assert.Equal(t, []string{fundingFuturesListPath}, asked(), "futuresLatestFundingRates should list the futures once")
	})
	for _, tc := range []struct {
		name string
		ex   func(*testing.T) *Exchange
		p    currency.Pair
		err  error
	}{
		{"refuses a dated future", withEnabled(), testDatedFuture, futures.ErrNotPerpetualFuture},
		{"reports no perpetual style future among the enabled ones", withEnabled(testDatedFuture), currency.EMPTYPAIR, fundingrate.ErrNoFundingRatesFound},
		{"returns the error of a pair it cannot name", withoutFormat, testFuturesPair, currency.ErrPairFormatIsNil},
		{"returns the error of an enabled pair it cannot name", withoutFormat, currency.EMPTYPAIR, currency.ErrPairFormatIsNil},
		{"returns the failure of a pair's request", newUnavailableServerExchange, testFuturesPair, request.ErrBadStatus},
		{"returns the failure of the list", func(t *testing.T) *Exchange {
			t.Helper()
			ex := newUnavailableServerExchange(t)
			require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Futures, true), "SetAssetEnabled must not error")
			return ex
		}, currency.EMPTYPAIR, request.ErrBadStatus},
		{"returns the error of a disabled asset", func(t *testing.T) *Exchange {
			t.Helper()
			ex := withEnabled(testFuturesPair)(t)
			require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Futures, false), "SetAssetEnabled must not error")
			return ex
		}, currency.EMPTYPAIR, asset.ErrNotEnabled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rates, err := tc.ex(t).futuresLatestFundingRates(t.Context(), tc.p)
			assert.ErrorIs(t, err, tc.err, "futuresLatestFundingRates should return the expected error")
			assert.Nil(t, rates, "futuresLatestFundingRates should return no rates beside an error")
		})
	}
}

func TestFuturesFundingRate(t *testing.T) {
	t.Parallel()
	paid := time.Date(2026, 10, 19, 2, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name       string
		paid, next time.Time
	}{
		{"names the next payment, an interval after the last", paid, paid.Add(90 * time.Minute)},
		{"leaves the next payment unset before the first", time.Time{}, time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			ex.Name = t.Name()
			before := time.Now()
			rate := ex.futuresFundingRate(&ProductResponse{FutureProductDetails: &FutureProductDetails{FundingInterval: Duration(90 * time.Minute), FundingRate: 0.000012, FundingTime: tc.paid}}, testFuturesPair)
			assert.WithinRange(t, rate.TimeChecked, before, time.Now(), "futuresFundingRate should return when it read the rate")
			assert.Equal(t, fundingrate.LatestRateResponse{
				Exchange:       ex.Name,
				Asset:          asset.Futures,
				Pair:           testFuturesPair,
				LatestRate:     fundingrate.Rate{Time: tc.paid, Rate: decimal.MustFromFloat(0.000012)},
				TimeOfNextRate: tc.next,
				TimeChecked:    rate.TimeChecked,
			}, rate, "futuresFundingRate should return the rate the product reports")
		})
	}
}

func TestDerivativesLatestFundingRates(t *testing.T) {
	t.Parallel()
	const records = `{"jsonrpc":"2.0","result":[{"timestamp":1792364400000,"index_price":81900,"prev_index_price":81800,"interest_8h":0.0002,"interest_1h":0.000025},{"timestamp":1792368000000,"index_price":82000,"prev_index_price":81900,"interest_8h":0.0001,"interest_1h":0.0000125}]}`
	recorded := time.UnixMilli(1792368000000)
	t.Run("returns a perpetual's latest record", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		if mockTests {
			// The window ends now, so the mock answers whatever window is asked for
			ex = newResponseServerExchange(t, records)
		}
		rates, err := ex.derivativesLatestFundingRates(t.Context(), asset.USDCMarginedFutures, testUSDCPerpetual)
		require.NoError(t, err, "derivativesLatestFundingRates must not error")
		require.Len(t, rates, 1, "derivativesLatestFundingRates must return the perpetual's rate")
		assert.Equal(t, testUSDCPerpetual, rates[0].Pair, "derivativesLatestFundingRates should return the perpetual's rate")
		assert.False(t, rates[0].LatestRate.Time.IsZero(), "derivativesLatestFundingRates should return when the rate was recorded")
	})
	// newPerpetualsExchange returns an exchange answering every request with a body, with two USDC perpetuals available
	// and those given enabled
	newPerpetualsExchange := func(t *testing.T, body string, enabled ...currency.Pair) (*Exchange, func() []receivedJSONRPC) {
		t.Helper()
		ex, sent := newDerivativesMethodServer(t, func(receivedJSONRPC) string { return body })
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.USDCMarginedFutures, currency.Pairs{testUSDCPerpetual, testSOLUSDCPerpetual}, false), "StorePairs must not error for available pairs")
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.USDCMarginedFutures, enabled, true), "StorePairs must not error for enabled pairs")
		require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.USDCMarginedFutures, true), "SetAssetEnabled must not error")
		return ex, sent
	}
	t.Run("returns each enabled perpetual's latest record without a pair", func(t *testing.T) {
		t.Parallel()
		enabled := currency.Pairs{testUSDCPerpetual, testSOLUSDCPerpetual}
		ex, sent := newPerpetualsExchange(t, records, enabled...)
		before := time.Now()
		rates, err := ex.derivativesLatestFundingRates(t.Context(), asset.USDCMarginedFutures, currency.EMPTYPAIR)
		after := time.Now()
		require.NoError(t, err, "derivativesLatestFundingRates must not error")
		require.Len(t, rates, len(enabled), "derivativesLatestFundingRates must return each enabled perpetual's rate")
		checked := rates[0].TimeChecked
		assert.WithinRange(t, checked, before, after, "derivativesLatestFundingRates should return when it asked for the rates")
		exp := make([]string, len(enabled))
		for i, p := range enabled {
			assert.Equalf(t, fundingrate.LatestRateResponse{
				Exchange:       ex.Name,
				Asset:          asset.USDCMarginedFutures,
				Pair:           p,
				LatestRate:     fundingrate.Rate{Time: recorded, Rate: decimal.MustFromFloat(0.0000125)},
				TimeOfNextRate: recorded.Add(time.Hour),
				TimeChecked:    checked,
			}, rates[i], "derivativesLatestFundingRates should return %s's last record, the next an hour after it", p)
			exp[i] = `public/get_funding_rate_history {"instrument_name":"` + p.String() + `","start_timestamp":` + strconv.FormatInt(checked.Add(-24*time.Hour).UnixMilli(), 10) + `,"end_timestamp":` + strconv.FormatInt(checked.UnixMilli(), 10) + `}`
		}
		assert.Equal(t, exp, describedRequests(sent()), "derivativesLatestFundingRates should ask for each enabled perpetual's last day of records")
	})
	for _, tc := range []struct {
		a asset.Item
		p currency.Pair
	}{
		// Another perpetual of the asset is the one enabled
		{asset.USDCMarginedFutures, testSOLUSDCPerpetual},
		{asset.CoinMarginedFutures, testCoinPerpetual},
	} {
		t.Run("returns the latest record of a given perpetual alone of "+tc.a.String(), func(t *testing.T) {
			t.Parallel()
			ex, sent := newPerpetualsExchange(t, records, testUSDCPerpetual)
			rates, err := ex.derivativesLatestFundingRates(t.Context(), tc.a, tc.p)
			require.NoErrorf(t, err, "derivativesLatestFundingRates must not error for %s", tc.p)
			require.Lenf(t, rates, 1, "derivativesLatestFundingRates must return %s's rate alone", tc.p)
			assert.Equalf(t, tc.p, rates[0].Pair, "derivativesLatestFundingRates should return the rate of %s, the perpetual asked for", tc.p)
			assert.Equalf(t, tc.a, rates[0].Asset, "derivativesLatestFundingRates should return %s's rate under the asset given", tc.p)
			assert.Lenf(t, sent(), 1, "derivativesLatestFundingRates should ask for %s's records alone", tc.p)
		})
	}
	for _, tc := range []struct {
		name    string
		a       asset.Item
		enabled currency.Pairs
		body    string
		err     error
		sent    int
	}{
		{"refuses an asset without enabled pairs", asset.USDCMarginedFutures, nil, records, currency.ErrCurrencyPairsEmpty, 0},
		{"returns the error of a disabled asset", asset.CoinMarginedFutures, nil, records, asset.ErrNotEnabled, 0},
		{"reports a perpetual without records", asset.USDCMarginedFutures, currency.Pairs{testUSDCPerpetual}, `{"jsonrpc":"2.0","result":[]}`, fundingrate.ErrNoFundingRatesFound, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newPerpetualsExchange(t, tc.body, tc.enabled...)
			require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.CoinMarginedFutures, false), "SetAssetEnabled must not error")
			rates, err := ex.derivativesLatestFundingRates(t.Context(), tc.a, currency.EMPTYPAIR)
			assert.ErrorIs(t, err, tc.err, "derivativesLatestFundingRates should return the expected error")
			assert.Nil(t, rates, "derivativesLatestFundingRates should return no rates beside an error")
			assert.Len(t, sent(), tc.sent, "derivativesLatestFundingRates should ask only for the perpetuals it can name")
		})
	}
	t.Run("refuses an asset the gateway does not trade", func(t *testing.T) {
		t.Parallel()
		_, err := newUnavailableServerExchange(t).derivativesLatestFundingRates(t.Context(), asset.Spot, currency.NewBTCUSD())
		assert.ErrorIs(t, err, asset.ErrNotSupported, "derivativesLatestFundingRates should refuse an asset the gateway does not trade")
	})
	t.Run("returns a failed request", func(t *testing.T) {
		t.Parallel()
		_, err := newUnavailableServerExchange(t).derivativesLatestFundingRates(t.Context(), asset.USDCMarginedFutures, testUSDCPerpetual)
		assert.ErrorIs(t, err, request.ErrBadStatus, "derivativesLatestFundingRates should return the failure of a request")
	})
}

func TestGetHistoricalFundingRates(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	start, end := wrapperWindow(4 * time.Hour)
	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name string
		r    *fundingrate.HistoricalRatesRequest
		err  error
	}{
		{"nil request", nil, common.ErrNilPointer},
		{"US derivatives", &fundingrate.HistoricalRatesRequest{Asset: asset.Futures}, common.ErrFunctionNotSupported},
		{"spot", &fundingrate.HistoricalRatesRequest{Asset: asset.Spot}, futures.ErrNotPerpetualFuture},
		{"payments", &fundingrate.HistoricalRatesRequest{Asset: asset.USDCMarginedFutures, IncludePayments: true}, common.ErrFunctionNotSupported},
		{"predicted rate", &fundingrate.HistoricalRatesRequest{Asset: asset.USDCMarginedFutures, IncludePredictedRate: true}, common.ErrFunctionNotSupported},
		{"start after end", &fundingrate.HistoricalRatesRequest{Asset: asset.USDCMarginedFutures, Pair: testUSDCPerpetual, StartDate: end, EndDate: start}, common.ErrStartAfterEnd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ex.GetHistoricalFundingRates(t.Context(), tc.r)
			assert.ErrorIsf(t, err, tc.err, "GetHistoricalFundingRates should refuse %+v", tc.r)
		})
	}
	rates, err := ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.USDCMarginedFutures, Pair: testUSDCPerpetual, StartDate: start, EndDate: end})
	require.NoError(t, err, "GetHistoricalFundingRates must not error")
	require.NotEmpty(t, rates.FundingRates, "GetHistoricalFundingRates must return the window's hourly rates")
	assert.Equal(t, rates.FundingRates[len(rates.FundingRates)-1], rates.LatestRate, "GetHistoricalFundingRates should return the window's latest rate")
	t.Run("pages the funding history", func(t *testing.T) {
		t.Parallel()
		end := time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)
		// One hourly record more than a page holds, so the earlier page holds a single record
		first := end.Add(-derivativesFundingRatePageLimit * time.Hour)
		start := first.Add(-30 * time.Minute)
		var ends []uint64
		var mu sync.Mutex
		ex, _ := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
			var params DerivativesInstrumentTimeRangeWireRequest
			if !assert.NoError(t, json.Unmarshal(req.Params, &params), "the funding history params should decode") {
				return `{"jsonrpc":"2.0","error":{"code":-32602,"message":"Invalid params"}}`
			}
			mu.Lock()
			ends = append(ends, params.EndTimestamp)
			mu.Unlock()
			// The gateway answers a range with its latest page of records, oldest first, leaving out one at its start
			var records []string
			for at := first; !at.After(end); at = at.Add(time.Hour) {
				if ms := uint64(at.UnixMilli()); ms > params.StartTimestamp && ms <= params.EndTimestamp {
					records = append(records, `{"timestamp":`+strconv.FormatInt(at.UnixMilli(), 10)+`,"index_price":1,"prev_index_price":1,"interest_1h":`+strconv.FormatInt(int64(at.Sub(first)/time.Hour), 10)+`,"interest_8h":0}`)
				}
			}
			records = records[max(len(records)-derivativesFundingRatePageLimit, 0):]
			return `{"jsonrpc":"2.0","result":[` + strings.Join(records, ",") + `]}`
		})
		// expected returns the hourly records from one time to another as GetHistoricalFundingRates returns them
		expected := func(from, to time.Time) *fundingrate.HistoricalRates {
			exp := &fundingrate.HistoricalRates{Exchange: ex.Name, Asset: asset.USDCMarginedFutures, Pair: testUSDCPerpetual, StartDate: from, EndDate: to}
			for at := from; !at.After(to); at = at.Add(time.Hour) {
				exp.FundingRates = append(exp.FundingRates, fundingrate.Rate{Time: at, Rate: decimal.MustFromFloat(float64(at.Sub(first) / time.Hour))})
			}
			exp.LatestRate = exp.FundingRates[len(exp.FundingRates)-1]
			return exp
		}
		// requested returns the end of each page asked for since it was last called
		requested := func() []uint64 {
			mu.Lock()
			defer mu.Unlock()
			asked := ends
			ends = nil
			return asked
		}
		// The gateway's millisecond timestamps decode in the local time zone
		inUTC := func(r *fundingrate.HistoricalRates) *fundingrate.HistoricalRates {
			for i := range r.FundingRates {
				r.FundingRates[i].Time = r.FundingRates[i].Time.UTC()
			}
			r.StartDate, r.EndDate, r.LatestRate.Time = r.StartDate.UTC(), r.EndDate.UTC(), r.LatestRate.Time.UTC()
			return r
		}
		rates, err := ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.USDCMarginedFutures, Pair: testUSDCPerpetual, StartDate: start, EndDate: end})
		require.NoError(t, err, "GetHistoricalFundingRates must not error")
		assert.Equal(t, expected(first, end), inUTC(rates), "GetHistoricalFundingRates should return every page's records, oldest first")
		assert.Equal(t, []uint64{uint64(end.UnixMilli()), uint64(first.Add(time.Hour - time.Millisecond).UnixMilli())}, requested(), "GetHistoricalFundingRates should end each earlier page just before the first record of the last")

		// A short page whose first record is a millisecond after the range's start, so no earlier page can follow it
		near, err := ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.USDCMarginedFutures, Pair: testUSDCPerpetual, StartDate: first.Add(-time.Millisecond), EndDate: first.Add(time.Hour)})
		require.NoError(t, err, "GetHistoricalFundingRates must not error for a range starting just before a record")
		assert.Equal(t, expected(first, first.Add(time.Hour)), inUTC(near), "GetHistoricalFundingRates should return a short page's records")
		assert.Equal(t, []uint64{uint64(first.Add(time.Hour).UnixMilli())}, requested(), "GetHistoricalFundingRates should ask for a short page once")

		// A full page whose first record is a millisecond after the range's start reaches it, so no earlier page is asked for
		reached, err := ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.USDCMarginedFutures, Pair: testUSDCPerpetual, StartDate: first.Add(time.Hour - time.Millisecond), EndDate: end})
		require.NoError(t, err, "GetHistoricalFundingRates must not error for a full page reaching the range's start")
		assert.Equal(t, expected(first.Add(time.Hour), end), inUTC(reached), "GetHistoricalFundingRates should return a full page reaching the range's start")
		assert.Equal(t, []uint64{uint64(end.UnixMilli())}, requested(), "GetHistoricalFundingRates should ask for a full page reaching the range's start once")
	})

	t.Run("reports a range without funding records", func(t *testing.T) {
		t.Parallel()
		ex, sent := newDerivativesMethodServer(t, func(receivedJSONRPC) string {
			return `{"jsonrpc":"2.0","result":[]}`
		})
		end := time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)
		rates, err := ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.USDCMarginedFutures, Pair: testUSDCPerpetual, StartDate: end.Add(-4 * time.Hour), EndDate: end})
		assert.ErrorIs(t, err, fundingrate.ErrNoFundingRatesFound, "GetHistoricalFundingRates should report a range the gateway has no funding records in")
		assert.Nil(t, rates, "GetHistoricalFundingRates should return no rates without funding records")
		requests := sent()
		require.Len(t, requests, 1, "GetHistoricalFundingRates must ask for the range's funding history once")
		assert.Equal(t, "public/get_funding_rate_history", requests[0].Method, "GetHistoricalFundingRates should ask for the perpetual's funding history")
	})

	t.Run("returns a later page's refusal", func(t *testing.T) {
		t.Parallel()
		end := time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)
		// The latest page is full, so the hours of the range before its first record need an earlier page, which is refused
		first := end.Add(-(derivativesFundingRatePageLimit - 1) * time.Hour)
		var pages atomic.Int32
		ex, sent := newDerivativesMethodServer(t, func(receivedJSONRPC) string {
			if pages.Add(1) > 1 {
				return `{"jsonrpc":"2.0","error":{"code":11051,"message":"system_maintenance"}}`
			}
			records := make([]string, 0, derivativesFundingRatePageLimit)
			for at := first; !at.After(end); at = at.Add(time.Hour) {
				records = append(records, `{"timestamp":`+strconv.FormatInt(at.UnixMilli(), 10)+`,"index_price":82000,"prev_index_price":81990,"interest_1h":0.0000125,"interest_8h":0.0001}`)
			}
			return `{"jsonrpc":"2.0","result":[` + strings.Join(records, ",") + `]}`
		})
		rates, err := ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.USDCMarginedFutures, Pair: testUSDCPerpetual, StartDate: first.Add(-24 * time.Hour), EndDate: end})
		var derivativesErr *DerivativesError
		require.ErrorAs(t, err, &derivativesErr, "GetHistoricalFundingRates must return the refusal of a later page")
		assert.Equal(t, int64(11051), derivativesErr.Code, "GetHistoricalFundingRates should return the gateway's error code")
		assert.Nil(t, rates, "GetHistoricalFundingRates should return none of the rates of a range it could not finish")
		assert.Len(t, sent(), 2, "GetHistoricalFundingRates should ask for the full latest page, then the earlier one")
	})

	t.Run("asks once for a page one record short of a full page", func(t *testing.T) {
		t.Parallel()
		end := time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)
		// A page holds 744 hourly records, so 743 are the range's last page though it starts a day before the first
		first := end.Add(-742 * time.Hour)
		ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
			var params DerivativesInstrumentTimeRangeWireRequest
			if !assert.NoError(t, json.Unmarshal(req.Params, &params), "the funding history params should decode") {
				return `{"jsonrpc":"2.0","error":{"code":-32602,"message":"Invalid params"}}`
			}
			var records []string
			for at := first; !at.After(end); at = at.Add(time.Hour) {
				if ms := uint64(at.UnixMilli()); ms > params.StartTimestamp && ms <= params.EndTimestamp {
					records = append(records, `{"timestamp":`+strconv.FormatInt(at.UnixMilli(), 10)+`,"index_price":82000,"prev_index_price":81990,"interest_1h":0.0000125,"interest_8h":0.0001}`)
				}
			}
			return `{"jsonrpc":"2.0","result":[` + strings.Join(records, ",") + `]}`
		})
		rates, err := ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.USDCMarginedFutures, Pair: testUSDCPerpetual, StartDate: first.Add(-24 * time.Hour), EndDate: end})
		require.NoError(t, err, "GetHistoricalFundingRates must not error")
		assert.Len(t, rates.FundingRates, 743, "GetHistoricalFundingRates should return the page's records")
		assert.Len(t, sent(), 1, "GetHistoricalFundingRates should ask once for a page one record short of a full page")
	})
}

func TestIsPerpetualFutureCurrency(t *testing.T) { //nolint:tparallel // the cases share ex in order, before and after its perpetual futures load
	t.Parallel()
	ex := newWrapperTestExchange(t)
	// The cases share ex in order, and run before its perpetual futures load
	for a, exp := range map[asset.Item]bool{asset.Spot: false, asset.USDCMarginedFutures: true, asset.CoinMarginedFutures: true} {
		t.Run(a.String(), func(t *testing.T) {
			perpetual, err := ex.IsPerpetualFutureCurrency(a, currency.NewBTCUSD())
			require.NoErrorf(t, err, "IsPerpetualFutureCurrency must not error for %s", a)
			assert.Equalf(t, exp, perpetual, "IsPerpetualFutureCurrency should report whether %s trades perpetuals", a)
		})
	}
	_, err := ex.IsPerpetualFutureCurrency(asset.Futures, testFuturesPair)
	require.ErrorIs(t, err, errPerpetualFuturesNotLoaded, "IsPerpetualFutureCurrency must refuse a future until product data loads")
	ex.loadPerpetualFutures([]ProductResponse{{ProductID: "BIP-20DEC30-CDE", FutureProductDetails: &FutureProductDetails{FundingInterval: Duration(time.Hour)}}, {ProductID: "BIT-30OCT26-CDE", FutureProductDetails: &FutureProductDetails{}}})
	// The cases share ex in order, once its perpetual futures load
	for p, exp := range map[currency.Pair]bool{testFuturesPair: true, testDatedFuture: false} {
		t.Run(p.String(), func(t *testing.T) {
			perpetual, err := ex.IsPerpetualFutureCurrency(asset.Futures, p)
			require.NoErrorf(t, err, "IsPerpetualFutureCurrency must not error for %s", p)
			assert.Equalf(t, exp, perpetual, "IsPerpetualFutureCurrency should report whether %s pays funding", p)
		})
	}
	_, err = ex.IsPerpetualFutureCurrency(asset.Futures, currency.EMPTYPAIR)
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "IsPerpetualFutureCurrency should refuse an empty future")
}

func TestGetCollateralCurrencyForContract(t *testing.T) { //nolint:tparallel // the cases share ex in order
	t.Parallel()
	ex := newWrapperTestExchange(t)
	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		a   asset.Item
		p   currency.Pair
		exp currency.Code
	}{
		{asset.Futures, testFuturesPair, currency.USD},
		{asset.USDCMarginedFutures, testUSDCPerpetual, currency.USDC},
		{asset.CoinMarginedFutures, testCoinPerpetual, currency.BTC},
	} {
		t.Run(tc.a.String(), func(t *testing.T) {
			c, a, err := ex.GetCollateralCurrencyForContract(tc.a, tc.p)
			require.NoErrorf(t, err, "GetCollateralCurrencyForContract must not error for %s %s", tc.a, tc.p)
			assert.Truef(t, tc.exp.Equal(c), "GetCollateralCurrencyForContract should return %s for %s %s, got %s", tc.exp, tc.a, tc.p, c)
			assert.Equalf(t, tc.a, a, "GetCollateralCurrencyForContract should return %s's own asset", tc.a)
		})
	}
	_, _, err := ex.GetCollateralCurrencyForContract(asset.Spot, currency.NewBTCUSD())
	assert.ErrorIs(t, err, futures.ErrNotFuturesAsset, "GetCollateralCurrencyForContract should refuse spot")
	_, _, err = ex.GetCollateralCurrencyForContract(asset.USDCMarginedFutures, currency.EMPTYPAIR)
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetCollateralCurrencyForContract should refuse an empty perpetual")
}

func TestGetOpenInterest(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	_, err := ex.GetOpenInterest(t.Context(), key.PairAsset{Base: currency.BTC.Item, Quote: currency.USD.Item, Asset: asset.Spot})
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetOpenInterest must refuse spot")
	keys := []key.PairAsset{
		{Base: testFuturesPair.Base.Item, Quote: testFuturesPair.Quote.Item, Asset: asset.Futures},
		{Base: testUSDCPerpetual.Base.Item, Quote: testUSDCPerpetual.Quote.Item, Asset: asset.USDCMarginedFutures},
		{Base: testCoinPerpetual.Base.Item, Quote: testCoinPerpetual.Quote.Item, Asset: asset.CoinMarginedFutures},
	}
	interest, err := ex.GetOpenInterest(t.Context(), keys...)
	require.NoError(t, err, "GetOpenInterest must not error for the pairs given")
	require.Len(t, interest, len(keys), "GetOpenInterest must return each pair given")
	for i := range interest {
		assert.Equalf(t, keys[i].Asset, interest[i].Key.Asset, "GetOpenInterest should return the pairs in the order given")
		assert.Positivef(t, interest[i].OpenInterest, "GetOpenInterest should return %s's open interest", interest[i].Key.Pair())
	}
	all, err := ex.GetOpenInterest(t.Context())
	require.NoError(t, err, "GetOpenInterest must not error for every pair")
	assert.Greater(t, len(all), len(keys), "GetOpenInterest should return every futures pair the venues list")
	_, err = ex.GetOpenInterest(t.Context(), key.PairAsset{Base: currency.NewCode("UNLISTED").Item, Quote: currency.NewCode("PERPETUAL").Item, Asset: asset.CoinMarginedFutures})
	assert.ErrorIs(t, err, errInstrumentNotFound, "GetOpenInterest should report a pair the venues do not list")
}

func TestSetLeverage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		a          asset.Item
		p          currency.Pair
		marginType margin.Type
		err        error
	}{
		{"US derivatives", asset.Futures, testFuturesPair, margin.Multi, common.ErrFunctionNotSupported},
		{"spot", asset.Spot, currency.NewBTCUSD(), margin.Multi, asset.ErrNotSupported},
		{"an empty pair", asset.USDCMarginedFutures, currency.EMPTYPAIR, margin.Multi, currency.ErrCurrencyPairEmpty},
		{"an unsupported margin type", asset.USDCMarginedFutures, testUSDCPerpetual, margin.NoMargin, margin.ErrMarginTypeUnsupported},
	} {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			t.Parallel()
			gateway, sent := newDerivativesMethodServer(t, func(receivedJSONRPC) string {
				return `{"jsonrpc":"2.0","result":2}`
			})
			assert.ErrorIsf(t, gateway.SetLeverage(t.Context(), tc.a, tc.p, tc.marginType, 2, order.UnknownSide), tc.err, "SetLeverage should refuse %s", tc.name)
			assert.Emptyf(t, sent(), "SetLeverage should send the gateway nothing for %s", tc.name)
		})
	}

	for _, tc := range []struct {
		name       string
		marginType margin.Type
		params     string
	}{
		{"cross margin", margin.Multi, `{"instrument_name":"BTC_USDC-PERPETUAL","leverage":2.5}`},
		{"isolated margin", margin.Isolated, `{"instrument_name":"BTC_USDC-PERPETUAL","leverage":2.5,"isolated":true}`},
	} {
		t.Run("sets the "+tc.name+" leverage", func(t *testing.T) {
			t.Parallel()
			gateway, sent := newDerivativesMethodServer(t, func(receivedJSONRPC) string {
				return `{"jsonrpc":"2.0","result":2.5}`
			})
			require.NoErrorf(t, gateway.SetLeverage(t.Context(), asset.USDCMarginedFutures, testUSDCPerpetual, tc.marginType, 2.5, order.UnknownSide), "SetLeverage must not error for %s", tc.name)
			assert.Equalf(t, []string{"private/set_leverage " + tc.params}, describedRequests(sent()), "SetLeverage should set the perpetual's %s leverage", tc.name)
		})
	}

	t.Run("returns the gateway's refusal", func(t *testing.T) {
		t.Parallel()
		gateway, _ := newDerivativesMethodServer(t, func(receivedJSONRPC) string {
			return `{"jsonrpc":"2.0","error":{"code":11051,"message":"system_maintenance"}}`
		})
		var derivativesErr *DerivativesError
		require.ErrorAs(t, gateway.SetLeverage(t.Context(), asset.USDCMarginedFutures, testUSDCPerpetual, margin.Multi, 2, order.UnknownSide), &derivativesErr, "SetLeverage must return the gateway's refusal")
		assert.Equal(t, int64(11051), derivativesErr.Code, "SetLeverage should return the gateway's error code")
	})

	t.Run("sets the account's leverage", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		skipPrivateDerivativesWhileRecording(t, ex)
		testSetLeverage(t, ex)
	})
}

func TestGetLeverage(t *testing.T) {
	t.Parallel()
	t.Run("refuses a leverage read it cannot send", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name       string
			a          asset.Item
			p          currency.Pair
			marginType margin.Type
			err        error
		}{
			{"US derivative", asset.Futures, testFuturesPair, margin.Multi, common.ErrFunctionNotSupported},
			{"spot", asset.Spot, currency.NewBTCUSD(), margin.Multi, asset.ErrNotSupported},
			{"empty pair", asset.USDCMarginedFutures, currency.EMPTYPAIR, margin.Multi, currency.ErrCurrencyPairEmpty},
			{"unsupported margin type", asset.USDCMarginedFutures, testUSDCPerpetual, margin.NoMargin, margin.ErrMarginTypeUnsupported},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				// Without an instrument, the gateway returns every future with a custom leverage
				gateway, sent := newDerivativesMethodServer(t, func(receivedJSONRPC) string {
					return `{"jsonrpc":"2.0","result":[{"instrument_name":"BTC_USDC-PERPETUAL","leverage":10,"max_leverage":50}]}`
				})
				leverage, err := gateway.GetLeverage(t.Context(), tc.a, tc.p, tc.marginType, order.UnknownSide)
				assert.ErrorIsf(t, err, tc.err, "GetLeverage should refuse a leverage read for the %s", tc.name)
				assert.Zerof(t, leverage, "GetLeverage should return no leverage for the %s", tc.name)
				assert.Emptyf(t, sent(), "GetLeverage should ask the gateway for nothing for the %s", tc.name)
			})
		}
	})

	t.Run("returns the gateway's refusal", func(t *testing.T) {
		t.Parallel()
		gateway, _ := newDerivativesMethodServer(t, func(receivedJSONRPC) string {
			return `{"jsonrpc":"2.0","error":{"code":11051,"message":"system_maintenance"}}`
		})
		leverage, err := gateway.GetLeverage(t.Context(), asset.USDCMarginedFutures, testUSDCPerpetual, margin.Multi, order.UnknownSide)
		var derivativesErr *DerivativesError
		require.ErrorAs(t, err, &derivativesErr, "GetLeverage must return the gateway's refusal")
		assert.Equal(t, int64(11051), derivativesErr.Code, "GetLeverage should return the gateway's error code")
		assert.Zero(t, leverage, "GetLeverage should return no leverage the gateway refused")
	})

	t.Run("reports an instrument the reply leaves out", func(t *testing.T) {
		t.Parallel()
		// A regular subaccount, from which isolated margin leverage is hidden, is sent an empty object
		gateway, _ := newDerivativesMethodServer(t, func(receivedJSONRPC) string {
			return `{"jsonrpc":"2.0","result":{}}`
		})
		leverage, err := gateway.GetLeverage(t.Context(), asset.USDCMarginedFutures, testUSDCPerpetual, margin.Isolated, order.UnknownSide)
		assert.ErrorIs(t, err, errInstrumentNotFound, "GetLeverage should report an instrument the reply leaves out")
		assert.Zero(t, leverage, "GetLeverage should return no leverage for an instrument the reply leaves out")
	})

	t.Run("returns the custom leverage, or the maximum without one", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name       string
			marginType margin.Type
			result     string
			params     string
			exp        float64
		}{
			{"custom cross margin", margin.Multi, `{"instrument_name":"BTC_USDC-PERPETUAL","leverage":25,"max_leverage":50}`, `{"instrument_name":"BTC_USDC-PERPETUAL"}`, 25},
			{"custom cross margin leverage among others'", margin.Multi, `[{"instrument_name":"ETH_USDC-PERPETUAL","leverage":5,"max_leverage":50},{"instrument_name":"BTC_USDC-PERPETUAL","leverage":25,"max_leverage":50}]`, `{"instrument_name":"BTC_USDC-PERPETUAL"}`, 25},
			{"custom isolated margin", margin.Isolated, `{"instrument_name":"BTC_USDC-PERPETUAL","leverage":10,"max_leverage":50}`, `{"instrument_name":"BTC_USDC-PERPETUAL","isolated":true}`, 10},
			{"custom leverage of 1", margin.Multi, `{"instrument_name":"BTC_USDC-PERPETUAL","leverage":1,"max_leverage":50}`, `{"instrument_name":"BTC_USDC-PERPETUAL"}`, 1},
			// The gateway sends a null leverage for a future at its maximum leverage
			{"maximum isolated margin", margin.Isolated, `{"instrument_name":"BTC_USDC-PERPETUAL","leverage":null,"max_leverage":50}`, `{"instrument_name":"BTC_USDC-PERPETUAL","isolated":true}`, 50},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				gateway, sent := newDerivativesMethodServer(t, func(receivedJSONRPC) string {
					return `{"jsonrpc":"2.0","result":` + tc.result + `}`
				})
				leverage, err := gateway.GetLeverage(t.Context(), asset.USDCMarginedFutures, testUSDCPerpetual, tc.marginType, order.UnknownSide)
				require.NoErrorf(t, err, "GetLeverage must not error for the %s leverage", tc.name)
				assert.Equalf(t, tc.exp, leverage, "GetLeverage should return the %s leverage", tc.name)
				requests := sent()
				require.Lenf(t, requests, 1, "GetLeverage must read the %s leverage once", tc.name)
				assert.Equalf(t, "private/get_leverage", requests[0].Method, "GetLeverage should read the %s leverage", tc.name)
				assert.JSONEqf(t, tc.params, string(requests[0].Params), "GetLeverage should read the %s leverage of the perpetual", tc.name)
			})
		}
	})

	t.Run("returns the account's leverage", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
		skipPrivateDerivativesWhileRecording(t, ex)
		leverage, err := ex.GetLeverage(t.Context(), asset.CoinMarginedFutures, testCoinPerpetual, margin.Multi, order.UnknownSide)
		require.NoError(t, err, "GetLeverage must not error")
		assert.Positive(t, leverage, "GetLeverage should return the perpetual's leverage")
	})
}

// testSetLeverage has ex set a leverage of 50 on the SOL perpetual's isolated margin, which changes the account
func testSetLeverage(t *testing.T, ex *Exchange) {
	t.Helper()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests, canManipulateRealOrders)
	assert.NoError(t, ex.SetLeverage(t.Context(), asset.USDCMarginedFutures, testSOLUSDCPerpetual, margin.Isolated, 50, order.UnknownSide), "SetLeverage should not error")
}

// testShortFuture is the dated ether future newPositionSummaryServer holds a short position in
var testShortFuture = currency.NewPairWithDelimiter("ET", "30OCT26-CDE", currency.DashDelimiter)

// newPositionSummaryServer returns an exchange whose position summary reads are answered with a short position of 10
// testShortFuture contracts, of 0.1 ether each, and a short testCoinPerpetual position, refusing the read of the path
// refused, and a function returning the paths read
func newPositionSummaryServer(t *testing.T, refused string) (ex *Exchange, requested func() []string) {
	t.Helper()
	responses := map[string]string{
		"/api/v3/brokerage/cfm/positions/ET-30OCT26-CDE":   `{"position":{"product_id":"ET-30OCT26-CDE","expiration_time":"2026-10-30T16:00:00Z","side":"SHORT","number_of_contracts":"10","current_price":"2410.5","avg_entry_price":"2450","unrealized_pnl":"39.5","daily_realized_pnl":"-1.2"}}`,
		"/api/v3/brokerage/market/products/ET-30OCT26-CDE": `{"product_id":"ET-30OCT26-CDE","price":"2410.5","product_type":"FUTURE","quote_currency_id":"USD","product_venue":"FCM","display_name":"ETH 30 OCT 26","future_product_details":{"venue":"cde","contract_code":"ET","contract_expiry":"2026-10-30T16:00:00Z","contract_size":"0.1","contract_root_unit":"ETH","contract_expiry_type":"EXPIRING","funding_interval":null,"funding_rate":"","funding_time":null}}`,
		"/api/v2/public/get_instrument":                    `{"jsonrpc":"2.0","result":{"instrument_name":"BTC-PERPETUAL","kind":"future","instrument_type":"reversed","settlement_period":"perpetual","base_currency":"BTC","quote_currency":"USD","counter_currency":"USD","settlement_currency":"BTC","contract_size":10,"min_trade_amount":10,"tick_size":0.5,"is_active":true}}`,
		"/api/v2/private/get_position":                     `{"jsonrpc":"2.0","result":{"instrument_name":"BTC-PERPETUAL","kind":"future","user_id":1000,"direction":"sell","size":-1000,"size_currency":-0.01,"average_price":100000,"mark_price":100000}}`,
	}
	var mu sync.Mutex
	var paths []string
	ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		body, ok := responses[r.URL.Path]
		switch {
		case !ok:
			http.NotFound(w, r)
		case r.URL.Path == refused && strings.HasPrefix(refused, "/api/v2/"):
			writeJSONRPC(t, w, `{"jsonrpc":"2.0","error":{"code":11051,"message":"system_maintenance"}}`)
		case r.URL.Path == refused:
			http.Error(w, `{"error":"INTERNAL","error_details":"internal error","message":"internal error"}`, http.StatusInternalServerError)
		default:
			_, err := w.Write([]byte(body))
			assert.NoError(t, err, "writing the response should not error")
		}
	}))
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.CoinMarginedFutures, currency.Pairs{testCoinPerpetual}, false), "StorePairs must not error")
	return ex, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(paths)
	}
}

func TestGetFuturesPositionSummary(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	_, err := ex.GetFuturesPositionSummary(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFuturesPositionSummary must refuse a nil request")
	_, err = ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Spot})
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset, "GetFuturesPositionSummary must refuse spot")
	t.Run("returns a gateway perpetual's position", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mock records positions the account holds, which the next case checks")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		// The gateway answers a position the account does not hold with a zero position, so the case holds whatever the
		// account does
		for _, tc := range []struct {
			a          asset.Item
			pair       currency.Pair
			settlement futures.ContractSettlementType
		}{
			{a: asset.USDCMarginedFutures, pair: testUSDCPerpetual, settlement: futures.Linear},
			{a: asset.CoinMarginedFutures, pair: testCoinPerpetual, settlement: futures.Inverse},
		} {
			t.Run(tc.a.String(), func(t *testing.T) {
				t.Parallel()
				summary, err := ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: tc.a, Pair: tc.pair})
				require.NoErrorf(t, err, "GetFuturesPositionSummary must not error for %s", tc.a)
				assert.Equalf(t, tc.pair, summary.Pair, "GetFuturesPositionSummary should return the %s position's pair", tc.a)
				assert.Equalf(t, tc.settlement, summary.ContractSettlementType, "GetFuturesPositionSummary should return how the %s perpetual settles", tc.a)
				assert.Truef(t, summary.ContractMultiplier.IsPositive(), "GetFuturesPositionSummary should return the %s perpetual's contract size", tc.a)
			})
		}
	})
	t.Run("returns the recorded positions", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("live positions are the account's own, so the case before reads a gateway perpetual's live instead")
		}
		skipPrivateDerivativesWhileRecording(t, ex)
		summary, err := ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Futures, Pair: testDatedFuture})
		require.NoError(t, err, "GetFuturesPositionSummary must not error for a US derivative")
		assert.False(t, summary.CurrentSize.IsZero(), "GetFuturesPositionSummary should return the US derivative position's size")
		assert.False(t, summary.ContractMultiplier.IsZero(), "GetFuturesPositionSummary should return the US derivative's contract size")
		summary, err = ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.CoinMarginedFutures, Pair: testCoinPerpetual})
		require.NoError(t, err, "GetFuturesPositionSummary must not error for a gateway perpetual")
		assert.Equal(t, futures.Inverse, summary.ContractSettlementType, "GetFuturesPositionSummary should return how the gateway perpetual settles")
	})
	t.Run("returns a gateway position's size in contracts", func(t *testing.T) {
		t.Parallel()
		rpcResult := func(result string) string { return `{"jsonrpc":"2.0","id":1,"result":` + result + `}` }
		for _, tc := range []struct {
			a          asset.Item
			pair       currency.Pair
			instrument string
			position   string
			contracts  string
		}{
			{
				// The isolated positions guide's position: 10 SOL bought at 100, so its size is 1000 USDC
				a:          asset.USDCMarginedFutures,
				pair:       testSOLUSDCPerpetual,
				instrument: `{"instrument_name":"SOL_USDC-PERPETUAL","kind":"future","instrument_type":"linear","settlement_period":"perpetual","base_currency":"SOL","quote_currency":"USDC","counter_currency":"USDC","settlement_currency":"USDC","contract_size":0.001,"min_trade_amount":0.001,"tick_size":0.001,"is_active":true}`,
				position:   `{"instrument_name":"SOL_USDC-PERPETUAL","kind":"future","user_id":1000,"direction":"buy","size":1000,"size_currency":10,"average_price":100,"mark_price":100}`,
				contracts:  "10000",
			},
			{
				a:          asset.CoinMarginedFutures,
				pair:       testCoinPerpetual,
				instrument: `{"instrument_name":"BTC-PERPETUAL","kind":"future","instrument_type":"reversed","settlement_period":"perpetual","base_currency":"BTC","quote_currency":"USD","counter_currency":"USD","settlement_currency":"BTC","contract_size":10,"min_trade_amount":10,"tick_size":0.5,"is_active":true}`,
				position:   `{"instrument_name":"BTC-PERPETUAL","kind":"future","user_id":1000,"direction":"sell","size":-1000,"size_currency":-0.01,"average_price":100000,"mark_price":100000}`,
				contracts:  "-100",
			},
		} {
			t.Run(tc.pair.String(), func(t *testing.T) {
				t.Parallel()
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body string
					switch r.URL.Path {
					case "/api/v2/public/get_instrument":
						body = rpcResult(tc.instrument)
					case "/api/v2/private/get_position":
						body = rpcResult(tc.position)
					default:
						http.NotFound(w, r)
						return
					}
					_, err := w.Write([]byte(body))
					assert.NoError(t, err, "writing the response should not error")
				}))
				require.NoErrorf(t, ex.CurrencyPairs.StorePairs(tc.a, currency.Pairs{tc.pair}, false), "StorePairs must not error for %s", tc.a)
				summary, err := ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: tc.a, Pair: tc.pair})
				require.NoErrorf(t, err, "GetFuturesPositionSummary must not error for %s", tc.pair)
				assert.Equalf(t, tc.contracts, summary.ContractSize.String(), "GetFuturesPositionSummary should return %s's size in contracts", tc.pair)
			})
		}
	})
	t.Run("returns a gateway position's unrealised profit", func(t *testing.T) {
		t.Parallel()
		rpcResult := func(result string) string { return `{"jsonrpc":"2.0","id":1,"result":` + result + `}` }
		// The spec's private/get_positions example: total_profit_loss covers the position since it opened, while
		// realized_profit_loss and realized_funding are the session's
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body string
			switch r.URL.Path {
			case "/api/v2/public/get_instrument":
				body = rpcResult(`{"instrument_name":"BTC-PERPETUAL","kind":"future","instrument_type":"reversed","settlement_period":"perpetual","base_currency":"BTC","quote_currency":"USD","counter_currency":"USD","settlement_currency":"BTC","contract_size":10,"min_trade_amount":10,"tick_size":0.5,"is_active":true}`)
			case "/api/v2/private/get_position":
				body = rpcResult(`{"average_price":7440.18,"delta":0.006687487,"direction":"buy","estimated_liquidation_price":null,"floating_profit_loss":0,"index_price":7466.79,"initial_margin":0.000197283,"instrument_name":"BTC-PERPETUAL","interest_value":1.7362511643080387,"kind":"future","leverage":34,"maintenance_margin":0.000143783,"mark_price":7476.65,"open_orders_margin":0.000197288,"realized_funding":-1e-08,"realized_profit_loss":-9e-09,"settlement_price":7476.65,"size":50,"size_currency":0.006687487,"total_profit_loss":3.2781e-05,"user_id":1234}`)
			default:
				http.NotFound(w, r)
				return
			}
			_, err := w.Write([]byte(body))
			assert.NoError(t, err, "writing the response should not error")
		}))
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.CoinMarginedFutures, currency.Pairs{testCoinPerpetual}, false), "StorePairs must not error")
		summary, err := ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.CoinMarginedFutures, Pair: testCoinPerpetual})
		require.NoError(t, err, "GetFuturesPositionSummary must not error")
		assert.Equal(t, "0.000032781", summary.UnrealisedPNL.String(), "GetFuturesPositionSummary should return the open position's profit as unrealised")
		assert.Equal(t, "-0.000000009", summary.RealisedPNL.String(), "GetFuturesPositionSummary should return the session's realised profit")
	})

	t.Run("returns a short US derivative position's size as negative", func(t *testing.T) {
		t.Parallel()
		ex, _ := newPositionSummaryServer(t, "")
		summary, err := ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Futures, Pair: testShortFuture})
		require.NoError(t, err, "GetFuturesPositionSummary must not error")
		assert.Equal(t, &futures.PositionSummary{
			Pair:                   testShortFuture,
			Asset:                  asset.Futures,
			MarginType:             margin.Multi,
			Currency:               currency.USD,
			NotionalSize:           decimal.MustFromFloat(2410.5),
			MarkPrice:              decimal.MustFromFloat(2410.5),
			CurrentSize:            decimal.MustFromFloat(-10),
			ContractSize:           decimal.MustFromFloat(-10),
			ContractMultiplier:     decimal.MustFromFloat(0.1),
			ContractSettlementType: futures.Linear,
			AverageOpenPrice:       decimal.MustFromFloat(2450),
			UnrealisedPNL:          decimal.MustFromFloat(39.5),
			RealisedPNL:            decimal.MustFromFloat(-1.2),
		}, summary, "GetFuturesPositionSummary should return a short position of 10 contracts as -10, and its notional size unsigned")
	})

	t.Run("refuses a request without a pair", func(t *testing.T) {
		t.Parallel()
		for _, a := range []asset.Item{asset.Futures, asset.USDCMarginedFutures, asset.CoinMarginedFutures} {
			t.Run(a.String(), func(t *testing.T) {
				t.Parallel()
				ex, requested := newPositionSummaryServer(t, "")
				summary, err := ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: a})
				assert.ErrorIsf(t, err, currency.ErrCurrencyPairEmpty, "GetFuturesPositionSummary should refuse %s without a pair", a)
				assert.Nilf(t, summary, "GetFuturesPositionSummary should return no summary for %s without a pair", a)
				assert.Emptyf(t, requested(), "GetFuturesPositionSummary should read nothing for %s without a pair", a)
			})
		}
	})

	t.Run("returns a failed read", func(t *testing.T) {
		t.Parallel()
		const (
			positionPath        = "/api/v3/brokerage/cfm/positions/ET-30OCT26-CDE"
			productPath         = "/api/v3/brokerage/market/products/ET-30OCT26-CDE"
			instrumentPath      = "/api/v2/public/get_instrument"
			gatewayPositionPath = "/api/v2/private/get_position"
		)
		for _, tc := range []struct {
			name      string
			a         asset.Item
			p         currency.Pair
			refused   string
			requested []string
		}{
			{"US derivative position", asset.Futures, testShortFuture, positionPath, []string{positionPath}},
			{"US derivative product", asset.Futures, testShortFuture, productPath, []string{positionPath, productPath}},
			{"gateway instrument", asset.CoinMarginedFutures, testCoinPerpetual, instrumentPath, []string{instrumentPath}},
			{"gateway position", asset.CoinMarginedFutures, testCoinPerpetual, gatewayPositionPath, []string{instrumentPath, gatewayPositionPath}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, requested := newPositionSummaryServer(t, tc.refused)
				summary, err := ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: tc.a, Pair: tc.p})
				if tc.a == asset.Futures {
					var apiErr *APIError
					require.ErrorAsf(t, err, &apiErr, "GetFuturesPositionSummary must return the refusal of the %s read", tc.name)
					assert.Equalf(t, &APIError{ErrorType: "INTERNAL", Message: "internal error", ErrorDetails: "internal error"}, apiErr, "GetFuturesPositionSummary should return the refusal Coinbase sent for the %s read", tc.name)
				} else {
					var derivativesErr *DerivativesError
					require.ErrorAsf(t, err, &derivativesErr, "GetFuturesPositionSummary must return the gateway's refusal of the %s read", tc.name)
					assert.Equalf(t, int64(11051), derivativesErr.Code, "GetFuturesPositionSummary should return the gateway's error code for the %s read", tc.name)
				}
				assert.Nilf(t, summary, "GetFuturesPositionSummary should return no summary when the %s read fails", tc.name)
				assert.Equalf(t, tc.requested, requested(), "GetFuturesPositionSummary should read nothing after the failed %s read", tc.name)
			})
		}
	})

	t.Run("summarises a gateway position", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name       string
			instrument string
			position   string
			exp        *futures.PositionSummary
		}{
			{
				// 0.5 bitcoin bought at 79000 USDC, held at a mark price of 80000; a linear perpetual's size is in USDC and its
				// contracts are of 0.0001 bitcoin
				name:       "USDC perpetual",
				instrument: `{"instrument_name":"BTC_USDC-PERPETUAL","kind":"future","instrument_type":"linear","settlement_period":"perpetual","base_currency":"BTC","quote_currency":"USDC","counter_currency":"USDC","settlement_currency":"USDC","contract_size":0.0001,"min_trade_amount":0.0001,"tick_size":0.1,"is_active":true}`,
				position:   `{"instrument_name":"BTC_USDC-PERPETUAL","kind":"future","user_id":1000,"direction":"buy","size":40000,"size_currency":0.5,"average_price":79000,"mark_price":80000,"index_price":79990,"leverage":10,"initial_margin":4000,"maintenance_margin":2000,"estimated_liquidation_price":72500,"floating_profit_loss":500,"total_profit_loss":500,"realized_profit_loss":-12.5}`,
				exp: &futures.PositionSummary{
					Pair: testUSDCPerpetual, Asset: asset.USDCMarginedFutures, MarginType: margin.Multi, Currency: currency.USDC,
					NotionalSize: decimal.MustFromFloat(40000), Leverage: decimal.MustFromFloat(10),
					MaintenanceMarginRequirement: decimal.MustFromFloat(2000), InitialMarginRequirement: decimal.MustFromFloat(4000),
					EstimatedLiquidationPrice: decimal.MustFromFloat(72500), MarkPrice: decimal.MustFromFloat(80000),
					CurrentSize: decimal.MustFromFloat(0.5), ContractSize: decimal.MustFromFloat(5000), ContractMultiplier: decimal.MustFromFloat(0.0001),
					ContractSettlementType: futures.Linear, AverageOpenPrice: decimal.MustFromFloat(79000),
					UnrealisedPNL: decimal.MustFromFloat(500), RealisedPNL: decimal.MustFromFloat(-12.5),
				},
			},
			{
				// 500 contracts of 10 USD bought at 79000, worth 0.0625 bitcoin at a mark price of 80000; an inverse
				// perpetual's size is in USD and it settles in bitcoin
				name:       "inverse perpetual",
				instrument: `{"instrument_name":"BTC-PERPETUAL","kind":"future","instrument_type":"reversed","settlement_period":"perpetual","base_currency":"BTC","quote_currency":"USD","counter_currency":"USD","settlement_currency":"BTC","contract_size":10,"min_trade_amount":10,"tick_size":0.5,"is_active":true}`,
				position:   `{"instrument_name":"BTC-PERPETUAL","kind":"future","user_id":1000,"direction":"buy","size":5000,"size_currency":0.0625,"average_price":79000,"mark_price":80000,"index_price":79990,"leverage":25,"initial_margin":0.0025,"maintenance_margin":0.00125,"estimated_liquidation_price":65000,"floating_profit_loss":0.00079,"total_profit_loss":0.00079,"realized_profit_loss":-0.0001}`,
				exp: &futures.PositionSummary{
					Pair: testCoinPerpetual, Asset: asset.CoinMarginedFutures, MarginType: margin.Multi, Currency: currency.BTC,
					NotionalSize: decimal.MustFromFloat(5000), Leverage: decimal.MustFromFloat(25),
					MaintenanceMarginRequirement: decimal.MustFromFloat(0.00125), InitialMarginRequirement: decimal.MustFromFloat(0.0025),
					EstimatedLiquidationPrice: decimal.MustFromFloat(65000), MarkPrice: decimal.MustFromFloat(80000),
					CurrentSize: decimal.MustFromFloat(0.0625), ContractSize: decimal.MustFromFloat(500), ContractMultiplier: decimal.MustFromFloat(10),
					ContractSettlementType: futures.Inverse, AverageOpenPrice: decimal.MustFromFloat(79000),
					UnrealisedPNL: decimal.MustFromFloat(0.00079), RealisedPNL: decimal.MustFromFloat(-0.0001),
				},
			},
			{
				// 0.5 bitcoin sold at 81000 USDC, held at a mark price of 80000; a short position's sizes are negative
				name:       "short USDC perpetual",
				instrument: `{"instrument_name":"BTC_USDC-PERPETUAL","kind":"future","instrument_type":"linear","settlement_period":"perpetual","base_currency":"BTC","quote_currency":"USDC","counter_currency":"USDC","settlement_currency":"USDC","contract_size":0.0001,"min_trade_amount":0.0001,"tick_size":0.1,"is_active":true}`,
				position:   `{"instrument_name":"BTC_USDC-PERPETUAL","kind":"future","user_id":1000,"direction":"sell","size":-40000,"size_currency":-0.5,"average_price":81000,"mark_price":80000,"index_price":79990,"leverage":10,"initial_margin":4000,"maintenance_margin":2000,"estimated_liquidation_price":87500,"floating_profit_loss":500,"total_profit_loss":500,"realized_profit_loss":-12.5}`,
				exp: &futures.PositionSummary{
					Pair: testUSDCPerpetual, Asset: asset.USDCMarginedFutures, MarginType: margin.Multi, Currency: currency.USDC,
					NotionalSize: decimal.MustFromFloat(-40000), Leverage: decimal.MustFromFloat(10),
					MaintenanceMarginRequirement: decimal.MustFromFloat(2000), InitialMarginRequirement: decimal.MustFromFloat(4000),
					EstimatedLiquidationPrice: decimal.MustFromFloat(87500), MarkPrice: decimal.MustFromFloat(80000),
					CurrentSize: decimal.MustFromFloat(-0.5), ContractSize: decimal.MustFromFloat(-5000), ContractMultiplier: decimal.MustFromFloat(0.0001),
					ContractSettlementType: futures.Linear, AverageOpenPrice: decimal.MustFromFloat(81000),
					UnrealisedPNL: decimal.MustFromFloat(500), RealisedPNL: decimal.MustFromFloat(-12.5),
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
					switch req.Method {
					case "public/get_instrument":
						return `{"jsonrpc":"2.0","result":` + tc.instrument + `}`
					case "private/get_position":
						return `{"jsonrpc":"2.0","result":` + tc.position + `}`
					}
					return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`
				})
				summary, err := ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: tc.exp.Asset, Pair: tc.exp.Pair})
				require.NoErrorf(t, err, "GetFuturesPositionSummary must not error for the %s position", tc.name)
				assert.Equalf(t, tc.exp, summary, "GetFuturesPositionSummary should summarise the %s position", tc.name)
				assert.Lenf(t, sent(), 2, "GetFuturesPositionSummary should read the %s and its position once each", tc.name)
			})
		}
	})
}

func TestGetFuturesPositionOrders(t *testing.T) {
	t.Parallel()
	t.Run("refuses a window that fails its check", func(t *testing.T) {
		t.Parallel()
		start := time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)
		later := time.Now().Add(time.Hour)
		for _, tc := range []struct {
			name       string
			start, end time.Time
			err        error
		}{
			{"unset window", time.Time{}, time.Time{}, common.ErrDateUnset},
			{"window ending before it starts", start.Add(time.Hour), start, common.ErrStartAfterEnd},
			{"window ending as it starts", start, start, common.ErrStartEqualsEnd},
			{"window starting in the future", later, later.Add(time.Hour), common.ErrStartAfterTimeNow},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, requested := newNoOrdersServerExchange(t)
				_, err := ex.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.USDCMarginedFutures, Pairs: currency.Pairs{testUSDCPerpetual}, StartDate: tc.start, EndDate: tc.end})
				assert.ErrorIsf(t, err, tc.err, "GetFuturesPositionOrders should refuse the %s", tc.name)
				assert.Emptyf(t, requested(), "GetFuturesPositionOrders should list no orders for the %s", tc.name)
			})
		}
	})
	t.Run("reports how each perpetual settles", func(t *testing.T) {
		t.Parallel()
		start := time.Date(2026, 10, 17, 0, 0, 0, 0, time.UTC)
		closedOrder := func(id, instrument, amount string) string {
			return `{"order_id":"` + id + `","order_state":"filled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"` + instrument +
				`","direction":"sell","price":81000,"amount":` + amount + `,"filled_amount":` + amount + `,"average_price":81000,"creation_timestamp":1792285200000,"last_update_timestamp":1792285200000}`
		}
		for _, tc := range []struct {
			a          asset.Item
			pair       currency.Pair
			closed     string
			settlement futures.ContractSettlementType
			exp        []string
		}{
			// The open orders are those of testWrapperDerivativesOpenOrders of the pair
			{asset.USDCMarginedFutures, testUSDCPerpetual, closedOrder("USDC-8", "BTC_USDC-PERPETUAL", "0.001"), futures.Linear, []string{"USDC-1", "USDC-2", "USDC-3", "USDC-4", "USDC-5", "USDC-8"}},
			{asset.CoinMarginedFutures, testCoinPerpetual, closedOrder("8", "BTC-PERPETUAL", "10"), futures.Inverse, []string{"7", "8"}},
		} {
			t.Run(tc.a.String(), func(t *testing.T) {
				t.Parallel()
				ex, _ := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
					switch {
					case req.Method == "private/get_subaccounts":
						return `{"jsonrpc":"2.0","result":[{"id":1000,"type":"main","isolated":null}]}`
					case req.Method == "private/get_open_orders":
						return `{"jsonrpc":"2.0","result":` + testWrapperDerivativesOpenOrders + `}`
					case strings.Contains(string(req.Params), `"historical":true`):
						return `{"jsonrpc":"2.0","result":{"orders":[],"continuation":"none"}}`
					}
					return `{"jsonrpc":"2.0","result":{"orders":[` + tc.closed + `],"continuation":"none"}}`
				})
				resp, err := ex.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: tc.a, Pairs: currency.Pairs{tc.pair}, StartDate: start, EndDate: start.Add(48 * time.Hour)})
				require.NoErrorf(t, err, "GetFuturesPositionOrders must not error for %s", tc.a)
				require.Lenf(t, resp, 1, "GetFuturesPositionOrders must return the %s pair's orders", tc.a)
				assert.ElementsMatchf(t, tc.exp, orderIDs(resp[0].Orders), "GetFuturesPositionOrders should return the %s pair's open and closed orders", tc.a)
				resp[0].Orders = nil
				assert.Equalf(t, futures.PositionResponse{Pair: tc.pair, Asset: tc.a, ContractSettlementType: tc.settlement}, resp[0], "GetFuturesPositionOrders should report how the %s pair settles", tc.a)
			})
		}
	})
	t.Run("returns the failure of an order listing", func(t *testing.T) {
		t.Parallel()
		const openOrders = `private/get_open_orders {"kind":"future","include_isolated":true}`
		recentHistory := historyByInstrument("BTC_USDC-PERPETUAL", "", false)
		start := time.Date(2026, 10, 17, 0, 0, 0, 0, time.UTC)
		for _, tc := range []struct {
			name    string
			refused string
			exp     []string
		}{
			{"order history", recentHistory, []string{openOrders, listSubaccounts, recentHistory}},
			{"open orders", openOrders, []string{openOrders}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, sent := newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
					switch {
					case req.Method+" "+string(req.Params) == tc.refused:
						return `{"jsonrpc":"2.0","error":{"code":-32603,"message":"Internal error"}}`
					case req.Method == "private/get_subaccounts":
						return `{"jsonrpc":"2.0","result":[{"id":1000,"type":"main","isolated":null}]}`
					case req.Method == "private/get_open_orders":
						return `{"jsonrpc":"2.0","result":` + testWrapperDerivativesOpenOrders + `}`
					}
					return `{"jsonrpc":"2.0","result":{"orders":[],"continuation":"none"}}`
				})
				resp, err := ex.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.USDCMarginedFutures, Pairs: currency.Pairs{testUSDCPerpetual}, StartDate: start, EndDate: start.Add(48 * time.Hour)})
				var derivativesErr *DerivativesError
				require.ErrorAsf(t, err, &derivativesErr, "GetFuturesPositionOrders must return the gateway's refusal to list the %s", tc.name)
				assert.Equalf(t, &DerivativesError{Code: -32603, Message: "Internal error"}, derivativesErr, "GetFuturesPositionOrders should return the error the gateway reports for the %s", tc.name)
				assert.Emptyf(t, resp, "GetFuturesPositionOrders should return no positions once it cannot list the %s", tc.name)
				assert.Equalf(t, tc.exp, describedRequests(sent()), "GetFuturesPositionOrders should ask for nothing more once it cannot list the %s", tc.name)
			})
		}
	})
	t.Run("asks for a US derivative's orders within the window", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var asked []string
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			asked = append(asked, r.URL.RequestURI())
			// The order is cancelled between the lists, so it is in both
			status := OrderStatusOpen
			if len(asked) != 1 {
				status = OrderStatusCancelled
			}
			mu.Unlock()
			_, err := w.Write([]byte(`{"orders":[{"order_id":"moving","product_id":"BIP-20DEC30-CDE","product_type":"FUTURE","side":"BUY","status":"` + status + `","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","created_time":"2026-10-17T00:30:00Z","order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"80000"}}}],"has_next":false,"cursor":""}`))
			assert.NoError(t, err, "writing the response should not error")
		}))
		start := time.Date(2026, 10, 17, 0, 0, 0, 0, time.UTC)
		resp, err := ex.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.Futures, Pairs: currency.Pairs{testFuturesPair}, StartDate: start, EndDate: start.Add(time.Hour)})
		require.NoError(t, err, "GetFuturesPositionOrders must not error")
		require.Len(t, resp, 1, "GetFuturesPositionOrders must return the pair's orders")
		require.Len(t, resp[0].Orders, 1, "GetFuturesPositionOrders must return an order both lists hold once")
		assert.Equal(t, order.Cancelled, resp[0].Orders[0].Status, "GetFuturesPositionOrders should return the state the later list holds")
		const list, window = "/api/v3/brokerage/orders/historical/batch?end_date=2026-10-17T01%3A00%3A01Z&limit=1000", "&product_ids=BIP-20DEC30-CDE&product_type=FUTURE&start_date=2026-10-17T00%3A00%3A00Z"
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, []string{
			list + "&order_status=OPEN&order_status=PENDING&order_status=QUEUED&order_status=EDIT_QUEUED&order_status=CANCEL_QUEUED" + window,
			list + "&order_status=FILLED&order_status=CANCELLED&order_status=EXPIRED&order_status=FAILED" + window,
		}, asked, "GetFuturesPositionOrders should list the pair's live orders, then its closed ones, created within the window")
	})
	for _, tc := range []struct {
		a    asset.Item
		pair currency.Pair
	}{
		{asset.Futures, testFuturesPair},
		{asset.USDCMarginedFutures, testUSDCPerpetual},
	} {
		t.Run("returns a pair without orders of "+tc.a.String(), func(t *testing.T) {
			t.Parallel()
			ex, _ := newNoOrdersServerExchange(t)
			start := time.Date(2026, 10, 17, 0, 0, 0, 0, time.UTC)
			resp, err := ex.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: tc.a, Pairs: currency.Pairs{tc.pair}, StartDate: start, EndDate: start.Add(time.Hour)})
			require.NoErrorf(t, err, "GetFuturesPositionOrders must not error for %s without orders", tc.a)
			require.Lenf(t, resp, 1, "GetFuturesPositionOrders must return the %s pair", tc.a)
			assert.Emptyf(t, resp[0].Orders, "GetFuturesPositionOrders should return no orders of the %s pair", tc.a)
			resp[0].Orders = nil
			assert.Equalf(t, futures.PositionResponse{Pair: tc.pair, Asset: tc.a, ContractSettlementType: futures.Linear}, resp[0], "GetFuturesPositionOrders should report the %s pair", tc.a)
		})
	}
	t.Run("returns an order both lists hold once", func(t *testing.T) {
		t.Parallel()
		gatewayOrder := func(id, state, filled string) string {
			return `{"order_id":"` + id + `","order_state":"` + state + `","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"buy","price":80000,"amount":0.002,"filled_amount":` + filled +
				`,"average_price":80000,"creation_timestamp":1792285200000,"last_update_timestamp":1792285200000}`
		}
		start := time.Date(2026, 10, 17, 0, 0, 0, 0, time.UTC)
		for _, tc := range []struct {
			name    string
			history string
			exp     []string
		}{
			{"an order still open", gatewayOrder("USDC-1", DerivativesOrderStateOpen, "0.001"), []string{"USDC-1 PARTIALLY_FILLED", "USDC-2 OPEN", "USDC-3 OPEN"}},
			{"each order that closed between the lists", gatewayOrder("USDC-1", DerivativesOrderStateFilled, "0.002") + "," + gatewayOrder("USDC-2", DerivativesOrderStateCancelled, "0"), []string{"USDC-3 OPEN", "USDC-1 FILLED", "USDC-2 CANCELLED"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, _ := newHistoryExchange(t, map[string]string{
					`private/get_open_orders {"kind":"future","include_isolated":true}`: `{"jsonrpc":"2.0","result":[` + gatewayOrder("USDC-1", DerivativesOrderStateOpen, "0.001") + `,` + gatewayOrder("USDC-2", DerivativesOrderStateOpen, "0") + `,` + gatewayOrder("USDC-3", DerivativesOrderStateOpen, "0") + `]}`,
					historyByInstrument("BTC_USDC-PERPETUAL", "", false):                historyReply("none", tc.history),
				})
				resp, err := ex.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.USDCMarginedFutures, Pairs: currency.Pairs{testUSDCPerpetual}, StartDate: start, EndDate: start.Add(48 * time.Hour)})
				require.NoError(t, err, "GetFuturesPositionOrders must not error")
				require.Len(t, resp, 1, "GetFuturesPositionOrders must return the pair's orders")
				got := make([]string, len(resp[0].Orders))
				for i := range resp[0].Orders {
					got[i] = resp[0].Orders[i].OrderID + " " + resp[0].Orders[i].Status.String()
				}
				assert.Equalf(t, tc.exp, got, "GetFuturesPositionOrders should return %s once, in its latest state", tc.name)
			})
		}
	})
	t.Run("with two pairs", func(t *testing.T) {
		t.Parallel()
		const openOrders = `private/get_open_orders {"kind":"future","include_isolated":true}`
		// Each pair's open orders, then its history
		allRequests := []string{
			openOrders, listSubaccounts, historyByInstrument("BTC_USDC-PERPETUAL", "", false), historyByInstrument("BTC_USDC-PERPETUAL", "", true),
			openOrders, listSubaccounts, historyByInstrument("SOL_USDC-PERPETUAL", "", false), historyByInstrument("SOL_USDC-PERPETUAL", "", true),
		}
		solPerpetual := currency.NewPairWithDelimiter("SOL", "USDC-PERPETUAL", currency.UnderscoreDelimiter)
		start := time.Date(2026, 10, 17, 0, 0, 0, 0, time.UTC)
		twoPairs := &futures.PositionsRequest{Asset: asset.USDCMarginedFutures, Pairs: currency.Pairs{testUSDCPerpetual, solPerpetual}, StartDate: start, EndDate: start.Add(48 * time.Hour)}
		// newServer answers with a closed order of each instrument in its recent store and the open orders fixture,
		// refusing the given occurrence of the refused request
		newServer := func(t *testing.T, refused string, occurrence int) (*Exchange, func() []receivedJSONRPC) {
			t.Helper()
			closed := map[string]string{
				"BTC_USDC-PERPETUAL": `{"order_id":"USDC-8","order_state":"filled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC_USDC-PERPETUAL","direction":"sell","price":81000,"amount":0.001,"filled_amount":0.001,"average_price":81000,"creation_timestamp":1792285200000,"last_update_timestamp":1792285200000}`,
				"SOL_USDC-PERPETUAL": `{"order_id":"USDC-9","order_state":"filled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"SOL_USDC-PERPETUAL","direction":"sell","price":150,"amount":1,"filled_amount":1,"average_price":150,"creation_timestamp":1792285200000,"last_update_timestamp":1792285200000}`,
			}
			var mu sync.Mutex
			seen := make(map[string]int)
			return newDerivativesMethodServer(t, func(req receivedJSONRPC) string {
				described := req.Method + " " + string(req.Params)
				mu.Lock()
				seen[described]++
				n := seen[described]
				mu.Unlock()
				if described == refused && n == occurrence {
					return `{"jsonrpc":"2.0","error":{"code":-32603,"message":"Internal error"}}`
				}
				switch req.Method {
				case "private/get_subaccounts":
					return `{"jsonrpc":"2.0","result":[{"id":1000,"type":"main","isolated":null}]}`
				case "private/get_open_orders":
					return `{"jsonrpc":"2.0","result":` + testWrapperDerivativesOpenOrders + `}`
				}
				var params struct {
					InstrumentName string `json:"instrument_name"`
					Historical     bool   `json:"historical"`
				}
				assert.NoError(t, json.Unmarshal(req.Params, &params), "the history params should decode")
				if params.Historical {
					return `{"jsonrpc":"2.0","result":{"orders":[],"continuation":"none"}}`
				}
				return `{"jsonrpc":"2.0","result":{"orders":[` + closed[params.InstrumentName] + `],"continuation":"none"}}`
			})
		}
		t.Run("returns each pair's orders", func(t *testing.T) {
			t.Parallel()
			ex, sent := newServer(t, "", 0)
			resp, err := ex.GetFuturesPositionOrders(t.Context(), twoPairs)
			require.NoError(t, err, "GetFuturesPositionOrders must not error")
			require.Len(t, resp, 2, "GetFuturesPositionOrders must return each pair's orders")
			for i, exp := range []struct {
				pair currency.Pair
				ids  []string
			}{
				{testUSDCPerpetual, []string{"USDC-1", "USDC-2", "USDC-3", "USDC-4", "USDC-5", "USDC-8"}},
				{solPerpetual, []string{"USDC-6", "USDC-9"}},
			} {
				assert.ElementsMatchf(t, exp.ids, orderIDs(resp[i].Orders), "GetFuturesPositionOrders should return the open and closed orders of %s", exp.pair)
				resp[i].Orders = nil
				assert.Equalf(t, futures.PositionResponse{Pair: exp.pair, Asset: asset.USDCMarginedFutures, ContractSettlementType: futures.Linear}, resp[i], "GetFuturesPositionOrders should report %s", exp.pair)
			}
			assert.Equal(t, allRequests, describedRequests(sent()), "GetFuturesPositionOrders should read each pair's open orders, then its history")
		})
		for _, tc := range []struct {
			name       string
			refused    string
			occurrence int
			exp        []string
		}{
			{"returns a later pair's order history failure", historyByInstrument("SOL_USDC-PERPETUAL", "", false), 1, allRequests[:7]},
			{"returns a later pair's open orders failure", openOrders, 2, allRequests[:5]},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, sent := newServer(t, tc.refused, tc.occurrence)
				resp, err := ex.GetFuturesPositionOrders(t.Context(), twoPairs)
				var derivativesErr *DerivativesError
				require.ErrorAsf(t, err, &derivativesErr, "GetFuturesPositionOrders must return the gateway's refusal (%s)", tc.name)
				assert.Equalf(t, &DerivativesError{Code: -32603, Message: "Internal error"}, derivativesErr, "GetFuturesPositionOrders should return the error the gateway reports (%s)", tc.name)
				assert.Emptyf(t, resp, "GetFuturesPositionOrders should return no positions once a later pair fails (%s)", tc.name)
				assert.Equalf(t, tc.exp, describedRequests(sent()), "GetFuturesPositionOrders should ask for nothing more once a later pair fails (%s)", tc.name)
			})
		}
	})
	ex := newWrapperTestExchange(t)
	_, err := ex.GetFuturesPositionOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFuturesPositionOrders must refuse a nil request")
	_, err = ex.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.Spot})
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset, "GetFuturesPositionOrders must refuse spot")
	_, err = ex.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.USDCMarginedFutures})
	require.ErrorIs(t, err, currency.ErrCurrencyPairsEmpty, "GetFuturesPositionOrders must refuse no pairs")
	t.Run("returns the account's orders", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
		skipPrivateDerivativesWhileRecording(t, ex)
		start, end := wrapperWindow(24 * time.Hour)
		resp, err := ex.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.USDCMarginedFutures, Pairs: currency.Pairs{testUSDCPerpetual}, StartDate: start, EndDate: end})
		require.NoError(t, err, "GetFuturesPositionOrders must not error")
		require.Len(t, resp, 1, "GetFuturesPositionOrders must return the pair's orders")
		assert.Equal(t, futures.Linear, resp[0].ContractSettlementType, "GetFuturesPositionOrders should return how the perpetual settles")
	})
}

func TestGetCurrencyTradeURL(t *testing.T) { //nolint:tparallel // the cases share ex in order
	t.Parallel()
	ex := newWrapperTestExchange(t)
	_, err := ex.GetCurrencyTradeURL(t.Context(), asset.Spot, currency.EMPTYPAIR)
	require.Error(t, err, "GetCurrencyTradeURL must refuse an empty pair")
	// Coinbase's web app links its trade pages by these paths, and lists no inverse perpetual. The cases share ex in
	// order, so each also checks that a call keeps nothing from the last
	for a, exp := range map[asset.Item]string{
		asset.Spot:                tradeBaseURL + "spot/BTC-USD",
		asset.Futures:             tradeBaseURL + "futures/BIP-20DEC30-CDE",
		asset.USDCMarginedFutures: tradeBaseURL + "perpetuals/BTC_USDC-PERPETUAL",
	} {
		t.Run(a.String(), func(t *testing.T) {
			pairs := wrapperTestPairs(t)[a]
			u, err := ex.GetCurrencyTradeURL(t.Context(), a, pairs[0])
			require.NoErrorf(t, err, "GetCurrencyTradeURL must not error for %s", a)
			assert.Equalf(t, exp, u, "GetCurrencyTradeURL should return the %s trade page", a)
		})
	}
	_, err = ex.GetCurrencyTradeURL(t.Context(), asset.CoinMarginedFutures, wrapperTestPairs(t)[asset.CoinMarginedFutures][0])
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetCurrencyTradeURL should report no trade page for an inverse perpetual")
	_, err = ex.GetCurrencyTradeURL(t.Context(), asset.Options, currency.NewBTCUSD())
	assert.Error(t, err, "GetCurrencyTradeURL should refuse an asset Coinbase does not trade")
}

func TestDerivativesOverWebsocket(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	assert.False(t, ex.derivativesOverWebsocket(t.Context(), false), "derivativesOverWebsocket should not use a websocket that is not connected")
	if !mockTests {
		t.Skip("the live tests share the gateway's websocket connections")
	}
	connected, venue := newDerivativesWebsocketTestExchange(t)
	assert.True(t, connected.derivativesOverWebsocket(t.Context(), false), "derivativesOverWebsocket should send public requests over a connected websocket")
	assert.True(t, connected.derivativesOverWebsocket(t.Context(), true), "derivativesOverWebsocket should send private requests over an authenticated websocket")
	// A session acts for the account of the API key it authenticated with alone
	other := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "organizations/other/apiKeys/other", Secret: "other"})
	assert.False(t, connected.derivativesOverWebsocket(other, true), "derivativesOverWebsocket should send private requests of another API key over HTTP")
	assert.True(t, connected.derivativesOverWebsocket(other, false), "derivativesOverWebsocket should send public requests over the websocket whatever the credentials")
	var positions []DerivativesPositionResponse
	err := connected.WebsocketAPI().SendRequest(other, derivativesNonMatchingEPL, "private/get_positions", nil, &positions)
	assert.ErrorIs(t, err, errDerivativesWebsocketOtherAccount, "SendRequest should refuse a private method of another API key over the websocket")
	assert.Empty(t, venue.requestsFor("private/get_positions"), "SendRequest should not send another API key's private method over the websocket")
	conn, err := connected.Websocket.GetConnection(derivativesPrivateConnection)
	require.NoError(t, err, "GetConnection must not error for the private gateway connection")
	connected.derivativesSessions.set(conn, "")
	assert.False(t, connected.derivativesOverWebsocket(t.Context(), true), "derivativesOverWebsocket should not send private requests over a connection that is not authenticated")
	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	assert.False(t, unauthenticated.derivativesOverWebsocket(t.Context(), true), "derivativesOverWebsocket should not send private requests when the websocket may not authenticate")

	const usdc = asset.USDCMarginedFutures
	start, end := wrapperWindow(24 * time.Hour)
	history := &order.MultiOrderRequest{AssetType: usdc, Pairs: currency.Pairs{testUSDCPerpetual}, Side: order.AnySide, Type: order.AnyType}
	position := &futures.PositionSummaryRequest{Asset: usdc, Pair: testUSDCPerpetual}
	for _, tc := range []struct {
		sender, method string
		send           func(context.Context, *Exchange) error
	}{
		{"derivativesPerpetuals", "public/get_instruments", func(ctx context.Context, ex *Exchange) error {
			_, err := ex.derivativesPerpetuals(ctx, usdc)
			return err
		}},
		{"derivativesBookSummaries", "public/get_book_summary_by_currency", func(ctx context.Context, ex *Exchange) error {
			_, err := ex.derivativesBookSummaries(ctx, currency.Currencies{currency.USDC})
			return err
		}},
		{"UpdateTicker", "public/ticker", func(ctx context.Context, ex *Exchange) error {
			_, err := ex.UpdateTicker(ctx, testUSDCPerpetual, usdc)
			return err
		}},
		{"UpdateOrderbook", "public/get_order_book", func(ctx context.Context, ex *Exchange) error {
			_, err := ex.UpdateOrderbook(ctx, testUSDCPerpetual, usdc)
			return err
		}},
		{"UpdateAccountBalances", "private/get_account_summaries", func(ctx context.Context, ex *Exchange) error {
			_, err := ex.UpdateAccountBalances(ctx, usdc)
			return err
		}},
		{"GetRecentTrades", "public/get_last_trades_by_instrument", func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetRecentTrades(ctx, testUSDCPerpetual, usdc)
			return err
		}},
		{"historicDerivativesTrades", "public/get_last_trades_by_instrument_and_time", func(ctx context.Context, ex *Exchange) error {
			_, err := ex.historicDerivativesTrades(ctx, testUSDCPerpetual, usdc, start, end)
			return err
		}},
		{"submitDerivativesOrder", derivativesBuyMethod, func(ctx context.Context, ex *Exchange) error {
			_, err := ex.submitDerivativesOrder(ctx, &order.Submit{Exchange: ex.Name, Pair: testUSDCPerpetual, AssetType: usdc, Side: order.Buy, Type: order.Limit, Amount: 0.001, Price: 50000})
			return err
		}},
		{"modifyDerivativesOrder", "private/get_order_state", func(ctx context.Context, ex *Exchange) error {
			_, err := ex.modifyDerivativesOrder(ctx, &order.Modify{OrderID: "USDC-1", Pair: testUSDCPerpetual, AssetType: usdc, Price: 50000})
			return err
		}},
		{"CancelOrder", "private/cancel", func(ctx context.Context, ex *Exchange) error {
			return ex.CancelOrder(ctx, &order.Cancel{OrderID: "USDC-1", AssetType: usdc})
		}},
		{"CancelAllOrders", "private/cancel_all_by_instrument", func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelAllOrders(ctx, &order.Cancel{Pair: testUSDCPerpetual, AssetType: usdc})
			return err
		}},
		{"GetOrderInfo", "private/get_order_state", func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetOrderInfo(ctx, "USDC-1", testUSDCPerpetual, usdc)
			return err
		}},
		{"GetActiveOrders", "private/get_open_orders", func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetActiveOrders(ctx, history)
			return err
		}},
		{"walkDerivativesOrderHistory", "private/get_subaccounts", func(ctx context.Context, ex *Exchange) error {
			return ex.walkDerivativesOrderHistory(ctx, history, func([]DerivativesOrderResponse) bool { return false })
		}},
		{"derivativesCandles", "public/get_tradingview_chart_data", func(ctx context.Context, ex *Exchange) error {
			_, err := ex.derivativesCandles(ctx, "BTC_USDC-PERPETUAL", kline.OneHour, start, end)
			return err
		}},
		{"GetServerTime", "public/get_time", func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetServerTime(ctx, usdc)
			return err
		}},
		{"derivativesLatestFundingRates", "public/get_funding_rate_history", func(ctx context.Context, ex *Exchange) error {
			_, err := ex.derivativesLatestFundingRates(ctx, usdc, testUSDCPerpetual)
			return err
		}},
		{"GetHistoricalFundingRates", "public/get_funding_rate_history", func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetHistoricalFundingRates(ctx, &fundingrate.HistoricalRatesRequest{Asset: usdc, Pair: testUSDCPerpetual, StartDate: start, EndDate: end})
			return err
		}},
		{"SetLeverage", "private/set_leverage", func(ctx context.Context, ex *Exchange) error {
			return ex.SetLeverage(ctx, usdc, testUSDCPerpetual, margin.Multi, 10, order.UnknownSide)
		}},
		{"GetLeverage", "private/get_leverage", func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetLeverage(ctx, usdc, testUSDCPerpetual, margin.Multi, order.UnknownSide)
			return err
		}},
		{"GetFuturesPositionSummary's instrument", "public/get_instrument", func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetFuturesPositionSummary(ctx, position)
			return err
		}},
		{"GetFuturesPositionSummary's position", "private/get_position", func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetFuturesPositionSummary(ctx, position)
			return err
		}},
	} {
		for _, connection := range []struct {
			name          string
			authenticated bool
			newExchange   func(*testing.T) (*Exchange, *derivativesVenue)
		}{
			{"a connection that may not authenticate", false, newUnauthenticatedDerivativesWebsocketTestExchange},
			{"a connection yet to authenticate", false, func(t *testing.T) (*Exchange, *derivativesVenue) {
				t.Helper()
				ex, venue := newDerivativesWebsocketTestExchange(t)
				conn, err := ex.Websocket.GetConnection(derivativesPrivateConnection)
				require.NoError(t, err, "GetConnection must not error for the private gateway connection")
				ex.derivativesSessions.set(conn, "")
				return ex, venue
			}},
			{"an authenticated connection", true, newDerivativesWebsocketTestExchange},
		} {
			t.Run(tc.sender+" with "+connection.name, func(t *testing.T) {
				t.Parallel()
				ex, venue := connection.newExchange(t)
				// The request is refused on either transport, as only the one it takes matters here
				venue.respondWith(func(method string, _ []byte) ([]byte, bool) {
					return []byte(`{"error":{"code":-32603,"message":"over the websocket"}}`), method == tc.method
				})
				server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					assert.Equalf(t, "/api/v2/"+tc.method, r.URL.Path, "%s should send nothing else over HTTP", tc.sender)
					_, err := w.Write([]byte(`{"jsonrpc":"2.0","error":{"code":-32603,"message":"over HTTP"}}`))
					assert.NoError(t, err, "writing the response should not error")
				}))
				require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
				require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestFutures.String(), server.URL), "SetRunningURL must not error")
				var refusal *DerivativesError
				require.ErrorAsf(t, tc.send(t.Context(), ex), &refusal, "%s must return the gateway's refusal", tc.sender)
				exp := "over the websocket"
				if strings.HasPrefix(tc.method, "private/") && !connection.authenticated {
					exp = "over HTTP"
				}
				assert.Equalf(t, exp, refusal.Message, "%s should send %s %s with %s", tc.sender, tc.method, exp, connection.name)
			})
		}
	}
}

func TestWrapperOrdersThroughWebsocket(t *testing.T) {
	t.Parallel()
	if !mockTests {
		t.Skip("the mock records the requests sent over the websocket")
	}
	ex, venue := newDerivativesWebsocketTestExchange(t)
	for a, pairs := range wrapperTestPairs(t) {
		require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, pairs, false), "StorePairs must not error for available %s pairs", a)
		require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, pairs, true), "StorePairs must not error for enabled %s pairs", a)
	}
	_, err := ex.SubmitOrder(t.Context(), &order.Submit{
		Exchange:      ex.Name,
		Pair:          testUSDCPerpetual,
		AssetType:     asset.USDCMarginedFutures,
		Side:          order.Buy,
		Type:          order.Limit,
		Amount:        0.001,
		Price:         50000,
		ClientOrderID: "gct-wrapper-order",
	})
	require.NoError(t, err, "SubmitOrder must not error over the websocket")
	assert.Len(t, venue.requestsFor(derivativesBuyMethod), 1, "SubmitOrder should place the gateway order over the websocket")
	require.NoError(t, ex.CancelOrder(t.Context(), &order.Cancel{OrderID: testWrapperDerivativesOrderID, AssetType: asset.USDCMarginedFutures}), "CancelOrder must not error over the websocket")
	assert.Len(t, venue.requestsFor("private/cancel"), 1, "CancelOrder should cancel the gateway order over the websocket")
}

func TestAuthenticateWebsocket(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	assert.Error(t, ex.AuthenticateWebsocket(t.Context()), "AuthenticateWebsocket should error without a gateway connection")
	t.Run("authenticates the gateway connection again", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		connected, venue := newDedicatedDerivativesWebsocketTestExchange(t)
		require.NoError(t, connected.AuthenticateWebsocket(t.Context()), "AuthenticateWebsocket must not error")
		assert.True(t, connected.Websocket.CanUseAuthenticatedEndpoints(), "AuthenticateWebsocket should leave the gateway connection authenticated")
		if mockTests {
			assert.Len(t, venue.requestsFor(derivativesAuthMethod), 2, "AuthenticateWebsocket should authenticate the gateway connection again")
		}
	})
}
