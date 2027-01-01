package hyperliquid

import (
	"cmp"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fundingrate"
	"github.com/thrasher-corp/gocryptotrader/exchanges/futures"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/protocol"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/logtest"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
	"github.com/thrasher-corp/gocryptotrader/portfolio/withdraw"
	"github.com/thrasher-corp/gocryptotrader/types"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

const (
	// testWithdrawalAddress receives the mock withdrawals and transfers
	testWithdrawalAddress = "0x0000000000000000000000000000000000000014"
	// liveOrderNotional is the USDC value of live test orders, above Hyperliquid's $10 minimum order value
	liveOrderNotional = 11
	// liveMarketOrderSlippage bounds the price of live test market orders
	liveMarketOrderSlippage = 0.01
)

var (
	// dashFormat is the configured pair format, which enabled pairs carry
	dashFormat = currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter}
	// typedFormat writes a pair as a caller may type it
	typedFormat     = currency.PairFormat{Delimiter: currency.DashDelimiter}
	testBuilderPair = currency.NewPairWithDelimiter("xyz:XYZ100", "USDC", "-")
	// The mappings of the mock responses' BTC, HYPE spot and xyz:XYZ100 markets
	testPerpetualMapping = pairMapping{pair: perpetualPair, coin: "BTC", sizeDecimals: 5, maxLeverage: 40}
	testSpotMapping      = pairMapping{pair: spotPair, coin: "@107", assetID: 10107, sizeDecimals: 2}
	testBuilderMapping   = pairMapping{pair: testBuilderPair, coin: "xyz:XYZ100", dex: "xyz", assetID: 110000, sizeDecimals: 4, maxLeverage: 30, deployerFeeScale: 1, growthMode: true}
	// testDelistedMapping is the mapping of the mock responses' delisted MATIC market
	testDelistedMapping = pairMapping{pair: currency.NewPairWithDelimiter("MATIC", "USDC", "-"), coin: "MATIC", assetID: 2, sizeDecimals: 1, maxLeverage: 20}
	// testLowerCaseMapping is the mapping of a market whose name has no capital letter, so that its pair's base is in lower case
	testLowerCaseMapping = pairMapping{pair: currency.NewPairWithDelimiter("abc", "USDC", "-"), coin: "abc", assetID: 5}
	// testPerpetualMappings are the mappings of every active perpetual market in the mock responses
	testPerpetualMappings = []pairMapping{
		testPerpetualMapping,
		{pair: currency.NewPairWithDelimiter("ETH", "USDC", "-"), coin: "ETH", assetID: 1, sizeDecimals: 4, maxLeverage: 25},
		{pair: currency.NewPairWithDelimiter("HPOS", "USDC", "-"), coin: "HPOS", assetID: 3, maxLeverage: 3, onlyIsolated: true},
		testBuilderMapping,
		{pair: currency.NewPairWithDelimiter("xyz:TSLA", "USDC", "-"), coin: "xyz:TSLA", dex: "xyz", assetID: 110001, sizeDecimals: 3, maxLeverage: 20, onlyIsolated: true},
		{pair: currency.NewPairWithDelimiter("flx:TSLA", "USDH", "-"), coin: "flx:TSLA", dex: "flx", assetID: 120000, sizeDecimals: 2, maxLeverage: 10, deployerFeeScale: 1, growthMode: true},
	}
)

// newInfoServerExchange returns an exchange signing as the mock signing account, whose info requests receive the
// response keyed by their type and DEX as "type:dex", or without a DEX by their type and top-level coin as "type:coin",
// else by their type; the perpetual DEX registry and user roles default to only the default DEX and testUserRole's, and
// any other info request fails. Exchange actions receive the response actions returns for the decoded action, and fail
// when it returns nothing
func newInfoServerExchange(t *testing.T, responses map[string]string, actions func(action map[string]any) string) *Exchange {
	t.Helper()
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var response string
		switch r.URL.Path {
		case "/info":
			var body InfoRequest
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&body), "Decoding the info request should not error") {
				return
			}
			var ok bool
			if response, ok = responses[body.Type+":"+cmp.Or(body.DEX, body.Coin)]; ok {
				break
			}
			if response, ok = responses[body.Type]; ok {
				break
			}
			switch body.Type {
			case "perpDexs":
				response = `[null]`
			case "userRole":
				response = testUserRole(body.User)
			default:
				http.Error(w, "unexpected info request "+body.Type, http.StatusBadRequest)
				return
			}
		case "/exchange":
			var body SignedActionRequest
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&body), "Decoding the exchange request should not error") {
				return
			}
			action, ok := body.Action.(map[string]any)
			if !assert.True(t, ok, "The exchange request's action should be a JSON object") {
				return
			}
			if actions != nil {
				response = actions(action)
			}
			if response == "" {
				http.Error(w, "unexpected exchange action", http.StatusBadRequest)
				return
			}
		default:
			http.Error(w, "unexpected path", http.StatusNotFound)
			return
		}
		_, err := w.Write([]byte(response))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	ex.Name = t.Name()
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testAccountAddress, Secret: testPrivateKey})
	return ex
}

// clearBalanceTimes checks the times Save stamps on stored balances are current, then clears them so balances compare by
// value
func clearBalanceTimes(t *testing.T, subAccounts accounts.SubAccounts) {
	t.Helper()
	for _, subAccount := range subAccounts {
		for code, balance := range subAccount.Balances {
			assert.WithinDurationf(t, time.Now(), balance.UpdatedAt, time.Hour, "Save should stamp the %s balance with the current time", code)
			balance.UpdatedAt = time.Time{}
			subAccount.Balances[code] = balance
		}
	}
}

// balanceObserver records the stored USDC total as each Save starts. A refresh's stored balances change only inside a
// Save, so any total a reader can see between two of its Saves is still stored when the next Save starts
type balanceObserver struct {
	*Exchange
	usdcTotals []float64
}

// GetCredentials records the stored USDC total, as Save requests credentials before it stores anything. A store
// holding no balances is recorded as no USDC, since a reader then sees none
func (o *balanceObserver) GetCredentials(ctx context.Context) (*accounts.Credentials, error) {
	// Not nil, as an error's text would take a memory fault, which can end this binary on some Windows hosts (golang/go#81238)
	if balances, err := o.Accounts.CurrencyBalances(new(accounts.Credentials), asset.All); err == nil || errors.Is(err, accounts.ErrNoBalances) {
		o.usdcTotals = append(o.usdcTotals, balances[currency.USDC].Total)
	}
	return o.Exchange.GetCredentials(ctx)
}

// statusesResponse returns an exchange action response holding the statuses, which are JSON values
func statusesResponse(responseType string, statuses ...string) string {
	return `{"status":"ok","response":{"type":"` + responseType + `","data":{"statuses":[` + strings.Join(statuses, ",") + `]}}}`
}

// setTestPairs caches the mappings and makes their pairs the asset's available and enabled pairs
func setTestPairs(t *testing.T, ex *Exchange, a asset.Item, mappings ...pairMapping) {
	t.Helper()
	ex.setPairMappings(a, mappings)
	pairs := make(currency.Pairs, len(mappings))
	for i := range mappings {
		pairs[i] = mappings[i].pair
	}
	require.NoError(t, ex.UpdatePairs(pairs, a, false), "UpdatePairs must not error for available pairs")
	require.NoError(t, ex.UpdatePairs(pairs, a, true), "UpdatePairs must not error for enabled pairs")
}

// testSingleAsset checks that call works for the one asset an exchange has, and refuses the asset it lacks
func testSingleAsset(t *testing.T, call func(*Exchange, context.Context, asset.Item) error) {
	t.Helper()
	for a, other := range map[asset.Item]asset.Item{asset.Spot: asset.PerpetualContract, asset.PerpetualContract: asset.Spot} {
		t.Run("an exchange without "+other.String(), func(t *testing.T) {
			t.Parallel()
			ex := newTradingServerExchange(t, map[string]string{
				"frontendOpenOrders":   `[]`,
				"openOrders":           `[]`,
				"metaAndAssetCtxs":     `[{"universe":[{"name":"BTC"}]},[{"markPx":"101"}]]`,
				"spotMetaAndAssetCtxs": `[{"universe":[],"tokens":[]},[{"coin":"@107","markPx":"10"}]]`,
			}, nil)
			ex.CurrencyPairs.Delete(other)
			assert.NoErrorf(t, call(ex, t.Context(), a), "The call should not error for %s", a)
			assert.ErrorIsf(t, call(ex, t.Context(), other), asset.ErrNotSupported, "The call should reject %s", other)
		})
	}
}

// TestLogDefaultError runs in order, as each case captures the log the whole process shares
func TestLogDefaultError(t *testing.T) {
	several := errors.Join(assert.AnError, errWebsocketFixture)
	for _, tc := range []struct {
		name string
		err  error
		exp  []logtest.Line
	}{
		{name: "a nil error"},
		{name: "an error", err: assert.AnError, exp: []logtest.Line{{Header: "[ERROR]", SubLogger: "EXCHANGE", Message: assert.AnError.Error()}}},
		{name: "several errors", err: several, exp: []logtest.Line{{Header: "[ERROR]", SubLogger: "EXCHANGE", Message: several.Error()}}},
		// A type whose nil panics without a memory fault, which can end this binary on some Windows hosts (golang/go#81238)
		{name: "a typed-nil error", err: (*x509.SystemRootsError)(nil), exp: []logtest.Line{{Header: "[ERROR]", SubLogger: "EXCHANGE", Message: "<nil>"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logged := logtest.Capture(t)
			logDefaultError(tc.err)
			assert.Equal(t, tc.exp, logged(), "logDefaultError should log an error in full, once and as the exchange's, and nothing without one")
		})
	}
}

func TestSetDefaults(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.SetDefaults()
	assert.Equal(t, "Hyperliquid", ex.Name, "SetDefaults should name the exchange")
	assert.True(t, ex.Enabled, "SetDefaults should enable the exchange")
	assert.Equal(t, currency.Currencies{currency.USDC}, ex.BaseCurrencies, "SetDefaults should use USDC as the base currency")
	assert.True(t, ex.API.CredentialsValidator.RequiresKey, "SetDefaults should require the account address as the key")
	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for _, a := range []asset.Item{asset.Spot, asset.PerpetualContract} {
		t.Run(a.String(), func(t *testing.T) {
			format, err := ex.GetPairFormat(a, true)
			require.NoErrorf(t, err, "GetPairFormat must not error for %s", a)
			assert.Equalf(t, dashFormat, format, "SetDefaults should set the %s request format", a)
			assert.NoErrorf(t, ex.CurrencyPairs.IsAssetEnabled(a), "SetDefaults should enable %s", a)
		})
	}
	expREST := protocol.Features{
		TickerBatching:                 true,
		TickerFetching:                 true,
		KlineFetching:                  true,
		TradeFetching:                  true,
		OrderbookFetching:              true,
		AutoPairUpdates:                true,
		AccountBalance:                 true,
		CryptoWithdrawal:               true,
		DepositHistory:                 true,
		WithdrawalHistory:              true,
		GetOrder:                       true,
		GetOrders:                      true,
		CancelOrders:                   true,
		CancelOrder:                    true,
		SubmitOrder:                    true,
		ModifyOrder:                    true,
		TradeFee:                       true,
		FundingRateFetching:            true,
		AuthenticatedEndpoints:         true,
		HasAssetTypeAccountSegregation: true,
	}
	assert.Equal(t, expREST, ex.Features.Supports.RESTCapabilities, "SetDefaults should set the REST capabilities")
	assert.True(t, ex.SupportsREST(), "SetDefaults should support REST")
	expWebsocket := protocol.Features{
		TickerFetching:         true,
		KlineFetching:          true,
		TradeFetching:          true,
		OrderbookFetching:      true,
		Subscribe:              true,
		Unsubscribe:            true,
		GetOrders:              true,
		AuthenticatedEndpoints: true,
	}
	assert.Equal(t, expWebsocket, ex.Features.Supports.WebsocketCapabilities, "SetDefaults should set the websocket capabilities")
	expFutures := exchange.FuturesCapabilities{
		FundingRates:                    true,
		FundingRateBatching:             map[asset.Item]bool{asset.PerpetualContract: true},
		SupportedFundingRateFrequencies: map[kline.Interval]bool{kline.OneHour: true},
		Leverage:                        true,
		OpenInterest:                    exchange.OpenInterestSupport{Supported: true, SupportsRestBatch: true},
	}
	assert.Equal(t, expFutures, ex.Features.Supports.FuturesCapabilities, "SetDefaults should set the futures capabilities")
	assert.Equal(t, newTestExchange(t).Config.Features.Subscriptions, ex.Features.Subscriptions, "SetDefaults should list the feeds that the test configuration lists")
	assert.Equal(t, exchange.AutoWithdrawCryptoWithSetup, ex.Features.Supports.WithdrawPermissions, "SetDefaults should require withdrawal setup")
	assert.Equal(t, uint64(4999), ex.Features.Enabled.Kline.GlobalResultLimit, "SetDefaults should limit candles to those that Hyperliquid keeps before the current one")
	// The cases share ex in order, and run before the GetURL call that follows
	for kind, exp := range map[exchange.URL]string{exchange.RestSpot: "https://api.hyperliquid.xyz", exchange.WebsocketSpot: "wss://api.hyperliquid.xyz/ws"} {
		t.Run(kind.String(), func(t *testing.T) {
			endpoint, err := ex.API.Endpoints.GetURL(kind)
			require.NoErrorf(t, err, "GetURL must not error for %s", kind)
			assert.Equalf(t, exp, endpoint, "SetDefaults should set the %s URL", kind)
		})
	}
	for _, interval := range []kline.Interval{
		kline.OneMin, kline.ThreeMin, kline.FiveMin, kline.FifteenMin, kline.ThirtyMin, kline.OneHour, kline.TwoHour, kline.FourHour,
		kline.EightHour, kline.TwelveHour, kline.OneDay,
	} {
		t.Run(interval.Word()+" candles", func(t *testing.T) {
			t.Parallel()
			assert.True(t, ex.Features.Enabled.Kline.Intervals.ExchangeSupported(interval), "SetDefaults should support the interval's candles")
		})
	}
	_, err := ex.API.Endpoints.GetURL(exchange.RestFutures)
	assert.Error(t, err, "SetDefaults should not set a futures URL, as one host serves every market")
	assert.NotNil(t, ex.Requester, "SetDefaults should set the requester")
	assert.NotNil(t, ex.Websocket, "SetDefaults should set the websocket manager")
	assert.NotNil(t, ex.pairMappings, "SetDefaults should initialise the pair mappings")
	assert.NotNil(t, ex.pairMappingMisses, "SetDefaults should initialise the pair mapping misses")
	assert.NotNil(t, ex.websocketPending, "SetDefaults should initialise the pending websocket operations")
}

// dialInMemory dials ex's public or account connection, as role says, to the in-memory server dialer reaches, and closes
// it when the test ends
func dialInMemory(t *testing.T, ex *Exchange, role websocketConnectionRole, serverURL string, dialer *gws.Dialer) websocket.Connection {
	t.Helper()
	require.NoError(t, ex.Websocket.SetAllConnectionURLs(serverURL), "SetAllConnectionURLs must not error")
	conn, err := ex.Websocket.CreateTestConnection(role)
	require.NoError(t, err, "CreateTestConnection must not error")
	// The in-memory server is reached through dialer, never a proxy
	conn.SetProxy("")
	require.NoError(t, conn.Dial(t.Context(), dialer, nil, nil), "Dial must reach the in-memory server")
	t.Cleanup(func() { assert.NoError(t, conn.Shutdown(), "Shutdown should close the connection") })
	return conn
}

//nolint:tparallel // The message budget subtests must run alone, so this test is serial
func TestSetup(t *testing.T) {
	newConfig := func(t *testing.T) (*Exchange, *config.Exchange) {
		t.Helper()
		ex := new(Exchange)
		ex.SetDefaults()
		cfg, err := ex.GetStandardConfig()
		require.NoError(t, err, "GetStandardConfig must not error")
		return ex, cfg
	}

	ex, cfg := newConfig(t)
	require.Error(t, ex.Setup(nil), "Setup must reject a nil configuration")
	cfg.Enabled = false
	require.NoError(t, ex.Setup(cfg), "Setup must not error for a disabled exchange")
	assert.False(t, ex.IsEnabled(), "Setup should leave a disabled exchange disabled")

	ex, cfg = newConfig(t)
	cfg.API.AuthenticatedSupport = true
	cfg.API.AuthenticatedWebsocketSupport = true
	cfg.API.Credentials.Key = testAccountAddress
	cfg.WebsocketResponseMaxLimit = 15 * time.Second
	require.NoError(t, ex.Setup(cfg), "Setup must not error")
	assert.True(t, ex.IsEnabled(), "Setup should enable the exchange")
	assert.Equal(t, 15*time.Second, ex.WebsocketResponseMaxLimit, "Setup should apply the configured websocket response limit to subscription acknowledgements")
	credentials, err := ex.GetCredentials(t.Context())
	require.NoError(t, err, "GetCredentials must not error")
	assert.Equal(t, testAccountAddress, credentials.Key, "Setup should load the configured account address")
	assert.True(t, ex.isMainnetEnvironment(), "Setup should sign for mainnet by default")
	assert.False(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "Setup should leave account feeds unusable until the account connection is up")
	urls, err := ex.Websocket.GetConfiguredWebsocketURLs()
	require.NoError(t, err, "GetConfiguredWebsocketURLs must not error")
	assert.Equal(t, []string{websocketURL}, urls, "Setup should set the public and account connections up on the websocket URL")

	for _, tc := range []struct {
		name      string
		endpoints map[string]string
		exp       map[exchange.URL]string
	}{
		{
			name: "default endpoints",
			exp:  map[exchange.URL]string{exchange.RestSpot: "https://api.hyperliquid-testnet.xyz", exchange.WebsocketSpot: "wss://api.hyperliquid-testnet.xyz/ws"},
		},
		{
			name:      "default endpoints with trailing slashes",
			endpoints: map[string]string{exchange.RestSpot.String(): apiURL + "/", exchange.WebsocketSpot.String(): websocketURL + "/"},
			exp:       map[exchange.URL]string{exchange.RestSpot: testnetAPIURL, exchange.WebsocketSpot: testnetWebsocketURL},
		},
		{
			name:      "testnet endpoints",
			endpoints: map[string]string{exchange.RestSpot.String(): testnetAPIURL, exchange.WebsocketSpot.String(): testnetWebsocketURL},
			exp:       map[exchange.URL]string{exchange.RestSpot: testnetAPIURL, exchange.WebsocketSpot: testnetWebsocketURL},
		},
		{
			name:      "custom gateway",
			endpoints: map[string]string{exchange.RestSpot.String(): "https://hyperliquid.internal.example", exchange.WebsocketSpot.String(): "wss://hyperliquid.internal.example/ws"},
			exp:       map[exchange.URL]string{exchange.RestSpot: "https://hyperliquid.internal.example", exchange.WebsocketSpot: "wss://hyperliquid.internal.example/ws"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sandbox, sandboxConfig := newConfig(t)
			sandboxConfig.UseSandbox = true
			sandboxConfig.API.Endpoints = tc.endpoints
			require.NoError(t, sandbox.Setup(sandboxConfig), "Setup must not error in sandbox mode")
			assert.False(t, sandbox.isMainnetEnvironment(), "Setup should sign for testnet in sandbox mode")
			for kind, exp := range tc.exp {
				endpoint, err := sandbox.API.Endpoints.GetURL(kind)
				require.NoErrorf(t, err, "GetURL must not error for %s", kind)
				assert.Equalf(t, exp, endpoint, "Setup should select the %s URL", kind)
			}
			urls, err := sandbox.Websocket.GetConfiguredWebsocketURLs()
			require.NoError(t, err, "GetConfiguredWebsocketURLs must not error")
			assert.Equal(t, []string{tc.exp[exchange.WebsocketSpot]}, urls, "Setup should set the connections up on the selected websocket URL")
		})
	}

	ex, cfg = newConfig(t)
	cfg.API.Endpoints = map[string]string{exchange.RestSpot.String(): testnetAPIURL, exchange.WebsocketSpot.String(): testnetWebsocketURL}
	require.ErrorIs(t, ex.Setup(cfg), errEndpointEnvironment, "Setup must reject testnet URLs outside sandbox mode")

	for name, enabled := range map[string]config.FeaturesEnabledConfig{
		"no feed":               {},
		"fills feed":            {FillsFeed: true},
		"trade feed":            {TradeFeed: true},
		"fills and trade feeds": {FillsFeed: true, TradeFeed: true},
	} {
		t.Run(name+" enabled", func(t *testing.T) {
			t.Parallel()
			feeds, feedsConfig := newConfig(t)
			feedsConfig.Features = &config.FeaturesConfig{Enabled: enabled}
			require.NoErrorf(t, feeds.Setup(feedsConfig), "Setup must not error with %s enabled", name)
			err := feeds.Websocket.Fills.Update(testWebsocketFillData(feeds.Name))
			assert.Equalf(t, enabled.FillsFeed, err == nil, "Setup should enable the websocket's fills feed only when it is configured: %v", err)
			relayed := len(feeds.Websocket.DataHandler.C)
			require.NoError(t, feeds.Websocket.Trade.Update(false, trade.Data{}), "Trade.Update must not error")
			assert.Equal(t, enabled.TradeFeed, len(feeds.Websocket.DataHandler.C) == relayed+1, "Setup should enable the websocket's trade feed only when it is configured")
		})
	}

	ex, cfg = newConfig(t)
	cfg.API.Endpoints = map[string]string{"invalid": "https://example.com"}
	require.Error(t, ex.Setup(cfg), "Setup must reject an unknown endpoint")

	ex, cfg = newConfig(t)
	ex.API.Endpoints = ex.NewEndpoints()
	require.Error(t, ex.Setup(cfg), "Setup must error without endpoints")

	ex, cfg = newConfig(t)
	cfg.WebsocketTrafficTimeout = time.Millisecond
	require.Error(t, ex.Setup(cfg), "Setup must reject an invalid websocket traffic timeout")

	ex, cfg = newConfig(t)
	ex.Websocket.TrafficAlert = nil
	require.Error(t, ex.Setup(cfg), "Setup must error when the websocket connection cannot be set up")

	t.Run("websocket connections of every instance share one message budget", func(t *testing.T) {
		if !mockTests {
			t.Skip("Other live tests can leave a websocket pinging on the shared limiter")
		}
		// Serial, as it puts back the limiter TestMain lifts, which every Setup reads. Each profile applies to every instance,
		// as instances on one host must share a budget, whichever host it is
		setWebsocketRateLimit(t, productionWebsocketRateLimit)
		for _, profile := range []struct {
			name      string
			configure func(cfg *config.Exchange, serverURL string)
		}{
			{name: "default endpoints", configure: func(*config.Exchange, string) {}},
			{name: "sandbox", configure: func(cfg *config.Exchange, _ string) { cfg.UseSandbox = true }},
			{name: "custom endpoint", configure: func(cfg *config.Exchange, serverURL string) {
				cfg.API.Endpoints = map[string]string{exchange.WebsocketSpot.String(): serverURL}
			}},
			{name: "websocket enabled", configure: func(cfg *config.Exchange, _ string) {
				cfg.Features = &config.FeaturesConfig{Enabled: config.FeaturesEnabledConfig{Websocket: true}}
			}},
			{name: "vault", configure: func(cfg *config.Exchange, _ string) { cfg.API.Credentials.Subaccount = testVaultAddress }},
			{name: "proxy", configure: func(cfg *config.Exchange, _ string) { cfg.ProxyAddress = "http://127.0.0.1:13003" }},
		} {
			t.Run(profile.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					server, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(testing.TB, []byte, *gws.Conn) error { return nil }))
					serverURL := "ws" + strings.TrimPrefix(server.URL, "http")
					// The instances differ in authentication, vault use, the websocket being enabled at setup and the connection
					// sending, none of which may give them a budget of their own
					instances := []struct {
						restAuthentication, websocketAuthentication, vault, websocketEnabled bool
						role                                                                 websocketConnectionRole
					}{
						{role: websocketPublicConnection},
						{restAuthentication: true, websocketAuthentication: true, role: websocketAccountConnection},
						{restAuthentication: true, websocketAuthentication: true, role: websocketPublicConnection},
						{websocketAuthentication: true, role: websocketAccountConnection},
						{websocketAuthentication: true, role: websocketPublicConnection},
						{restAuthentication: true, role: websocketPublicConnection},
						{restAuthentication: true, websocketAuthentication: true, vault: true, role: websocketAccountConnection},
						{websocketEnabled: true, role: websocketPublicConnection},
					}
					connections := make([]websocket.Connection, 0, len(instances))
					for _, tc := range instances {
						instance, instanceConfig := newConfig(t)
						instanceConfig.API.AuthenticatedSupport = tc.restAuthentication
						instanceConfig.API.AuthenticatedWebsocketSupport = tc.websocketAuthentication
						if tc.restAuthentication || tc.websocketAuthentication {
							instanceConfig.API.Credentials.Key = testOtherAddress
						}
						if tc.vault {
							instanceConfig.API.Credentials.Subaccount = testVaultAddress
						}
						if tc.websocketEnabled {
							instanceConfig.Features = &config.FeaturesConfig{Enabled: config.FeaturesEnabledConfig{Websocket: true}}
						}
						profile.configure(instanceConfig, serverURL)
						require.NoError(t, instance.Setup(instanceConfig), "Setup must not error")
						connections = append(connections, dialInMemory(t, instance, tc.role, serverURL, dialer))
					}
					ping := []byte(`{"method":"ping"}`)
					// The first send settles reservations made outside the bubble, and waiting two intervals refills any burst
					// the limiter allows
					const interval = time.Minute / 2000
					require.NoError(t, connections[0].SendRawMessage(t.Context(), request.Unset, gws.TextMessage, ping), "SendRawMessage must not error")
					synctest.Sleep(2 * interval)
					const rounds = 3
					finished := make([]time.Duration, 0, rounds*len(connections))
					start := time.Now()
					for range rounds {
						for _, conn := range connections {
							require.NoError(t, conn.SendRawMessage(t.Context(), request.Unset, gws.TextMessage, ping), "SendRawMessage must not error")
							finished = append(finished, time.Since(start))
						}
					}
					expected := make([]time.Duration, rounds*len(connections))
					for i := range expected {
						expected[i] = time.Duration(i) * interval
					}
					// Each message is checked, as a budget split with a weight change can admit some messages early and others late
					assert.Equal(t, expected, finished, "messages should finish one interval apart at 2000 messages a minute")
				})
			})
		}
	})

	t.Run("a websocket action waits once for the message budget and is then signed", func(t *testing.T) {
		// Serial, as it sets the limiter every websocket post waits for
		setWebsocketRateLimit(t, request.NewWeightedRateLimitByDuration(time.Minute))
		synctest.Test(t, func(t *testing.T) {
			answer := replyToPost(`{"type":"action","payload":` + defaultActionResponse + `}`)
			server, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(_ testing.TB, msg []byte, conn *gws.Conn) error {
				return conn.WriteMessage(gws.TextMessage, []byte(answer(msg)[0]))
			}))
			ex := newActionServerExchange(t, signingCredentials(), new(SignedActionRequest), defaultActionResponse)
			conn := dialInMemory(t, ex, websocketPublicConnection, "ws"+strings.TrimPrefix(server.URL, "http"), dialer)
			ex.websocketPostConnection = conn
			go func() {
				for msg := conn.ReadMessage(); msg.Raw != nil; msg = conn.ReadMessage() {
					assert.NoError(t, ex.wsHandleData(t.Context(), conn, msg.Raw), "wsHandleData should match each answer to its action")
				}
			}()
			start := time.Now()
			for i := range 3 {
				var nonce uint64
				_, err := ex.SendSignedAction(t.Context(), EmptyAction{Type: "noop"}, &L1ActionOptionsRequest{Websocket: true, SetNonce: func(n uint64) { nonce = n }})
				require.NoError(t, err, "SendSignedAction must not error")
				assert.Equal(t, time.Duration(i)*time.Minute, time.Since(start), "each action should use one message of the budget")
				assert.Equal(t, uint64(time.Now().UnixMilli()), nonce, "each action should take its nonce after its wait")
			}
		})
	})
}

func TestFetchTradablePairs(t *testing.T) {
	t.Parallel()
	_, err := e.FetchTradablePairs(t.Context(), asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported, "FetchTradablePairs must reject an unsupported asset")
	_, err = new(Exchange).FetchTradablePairs(t.Context(), asset.Spot)
	require.ErrorIs(t, err, asset.ErrNotSupported, "FetchTradablePairs must reject an asset without pair storage")
	configured := newTestExchange(t)
	require.NoError(t, configured.SetAssetPairStore(asset.Options, currency.PairStore{AssetEnabled: true, RequestFormat: &dashFormat, ConfigFormat: &dashFormat}), "SetAssetPairStore must register the extra asset")
	assert.True(t, configured.SupportsAsset(asset.Options), "SupportsAsset should recognise the configured asset")
	pairs, err := configured.FetchTradablePairs(t.Context(), asset.Options)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "FetchTradablePairs should reject a configured asset without a market implementation")
	assert.Nil(t, pairs, "FetchTradablePairs should return no pairs for the unimplemented asset")

	pairs, err = e.FetchTradablePairs(t.Context(), asset.PerpetualContract)
	require.NoError(t, err, "FetchTradablePairs must not error for perpetuals")
	if mockTests && !e.HTTPRecording {
		exp := currency.Pairs{
			perpetualPair,
			currency.NewPairWithDelimiter("ETH", "USDC", "-"),
			currency.NewPairWithDelimiter("HPOS", "USDC", "-"),
			testBuilderPair,
			currency.NewPairWithDelimiter("xyz:TSLA", "USDC", "-"),
			currency.NewPairWithDelimiter("flx:TSLA", "USDH", "-"),
		}
		assert.Equal(t, exp, pairs, "FetchTradablePairs should list every active market of every perpetual DEX")
	} else {
		assert.Contains(t, pairs, perpetualPair, "FetchTradablePairs should list BTC-USDC")
	}

	pairs, err = e.FetchTradablePairs(t.Context(), asset.Spot)
	require.NoError(t, err, "FetchTradablePairs must not error for spot")
	if mockTests && !e.HTTPRecording {
		exp := currency.Pairs{currency.NewPairWithDelimiter("PURR", "USDC", "-"), spotPair, currency.NewPairWithDelimiter("USDH", "USDC", "-")}
		assert.Equal(t, exp, pairs, "FetchTradablePairs should list every spot market")
	} else {
		assert.Contains(t, pairs, spotPair, "FetchTradablePairs should list HYPE-USDC")
	}

	ambiguous := newInfoServerExchange(t, map[string]string{
		"meta":     `{"universe":[{"name":"BTC","szDecimals":5},{"name":"BTC","szDecimals":5},{"name":"ETH","szDecimals":4}]}`,
		"spotMeta": `{"universe":[{"tokens":[150,0],"name":"@107","index":107},{"tokens":[151,0],"name":"@108","index":108},{"tokens":[152,0],"name":"@109","index":109}],"tokens":[{"name":"USDC","index":0},{"name":"HYPE","index":150},{"name":"HYPE","index":151},{"name":"PURR","index":152}]}`,
	}, nil)
	pairs, err = ambiguous.FetchTradablePairs(t.Context(), asset.PerpetualContract)
	require.NoError(t, err, "FetchTradablePairs must not error for an ambiguous perpetual display pair")
	assert.Equal(t, currency.Pairs{currency.NewPairWithDelimiter("ETH", "USDC", "-")}, pairs, "FetchTradablePairs should skip an ambiguous perpetual display pair")
	_, ok := ambiguous.lookupPairMapping(perpetualPair, asset.PerpetualContract)
	assert.False(t, ok, "FetchTradablePairs should not map an ambiguous perpetual display pair")
	pairs, err = ambiguous.FetchTradablePairs(t.Context(), asset.Spot)
	require.NoError(t, err, "FetchTradablePairs must not error for an ambiguous spot display pair")
	assert.Equal(t, currency.Pairs{currency.NewPairWithDelimiter("PURR", "USDC", "-")}, pairs, "FetchTradablePairs should skip an ambiguous spot display pair")
	mapping, ok := ambiguous.lookupPairMapping(pairs[0], asset.Spot)
	require.True(t, ok, "FetchTradablePairs must map an unambiguous spot pair")
	assert.Equal(t, pairMapping{pair: pairs[0], coin: "@109", assetID: 10109}, mapping, "FetchTradablePairs should map the unambiguous spot market")

	relisted := newInfoServerExchange(t, map[string]string{
		"meta": `{"universe":[{"name":"BTC","szDecimals":5},{"name":"MATIC","szDecimals":1,"isDelisted":true},{"name":"MATIC","szDecimals":1,"maxLeverage":20},{"name":"FTM","szDecimals":0,"isDelisted":true}]}`,
	}, nil)
	relisted.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
	relisted.delistedPairMappings = []pairMapping{testDelistedMapping}
	pairs, err = relisted.FetchTradablePairs(t.Context(), asset.PerpetualContract)
	require.NoError(t, err, "FetchTradablePairs must not error for a relisted perpetual market")
	assert.Equal(t, currency.Pairs{perpetualPair, currency.NewPairWithDelimiter("MATIC", "USDC", "-")}, pairs, "FetchTradablePairs should list a relisted perpetual market")
	_, a, err := relisted.lookupPairMappingByCoin("MATIC")
	require.NoError(t, err, "lookupPairMappingByCoin must find a relisted perpetual market")
	assert.Equal(t, asset.PerpetualContract, a, "FetchTradablePairs should map a relisted perpetual market")
	_, ok = relisted.lookupDelistedPairMapping(testDelistedMapping.pair, asset.PerpetualContract)
	assert.False(t, ok, "FetchTradablePairs should drop the delisting a relisted market replaces")
	_, ok = relisted.lookupDelistedPairMapping(currency.NewPair(currency.NewCode("FTM"), currency.USDC), asset.PerpetualContract)
	assert.True(t, ok, "FetchTradablePairs should cache the delisted perpetual markets it fetched")

	t.Run("spot market listed since the markets were cached", func(t *testing.T) {
		t.Parallel()
		listed := newInfoServerExchange(t, map[string]string{
			"spotMeta": `{"universe":[{"tokens":[150,0],"name":"@107","index":107},{"tokens":[360,0],"name":"@230","index":230}],"tokens":[{"name":"USDC","index":0},{"name":"HYPE","index":150,"szDecimals":2},{"name":"USDH","index":360,"szDecimals":2}]}`,
		}, nil)
		listed.setPairMappings(asset.Spot, []pairMapping{testSpotMapping})
		_, err := listed.FetchTradablePairs(t.Context(), asset.Spot)
		require.NoError(t, err, "FetchTradablePairs must not error for a spot market listed since the markets were cached")
		_, _, err = listed.lookupPairMappingByCoin("@230")
		assert.NoError(t, err, "FetchTradablePairs should cache a spot market listed since the markets were cached")
	})
	t.Run("every perpetual market delisted", func(t *testing.T) {
		t.Parallel()
		delisted := newInfoServerExchange(t, map[string]string{
			"meta": `{"universe":[{"name":"BTC","szDecimals":5,"isDelisted":true},{"name":"MATIC","szDecimals":1,"maxLeverage":20,"isDelisted":true}]}`,
		}, nil)
		delisted.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping, testDelistedMapping})
		pairs, err := delisted.FetchTradablePairs(t.Context(), asset.PerpetualContract)
		require.NoError(t, err, "FetchTradablePairs must not error when every perpetual market is delisted")
		assert.Empty(t, pairs, "FetchTradablePairs should list no perpetual market when every one is delisted")
		_, active := delisted.lookupPairMapping(testDelistedMapping.pair, asset.PerpetualContract)
		assert.False(t, active, "FetchTradablePairs should replace the cached markets with a fetch that finds none active")
		_, cached := delisted.lookupDelistedPairMapping(testDelistedMapping.pair, asset.PerpetualContract)
		assert.True(t, cached, "FetchTradablePairs should cache the delistings of a fetch that finds no market active")
	})

	failed := newUnavailableServerExchange(t)
	// The cases share failed in order, so each also checks that a call keeps nothing from the last
	for _, a := range []asset.Item{asset.Spot, asset.PerpetualContract} {
		t.Run(a.String()+" metadata failure", func(t *testing.T) {
			_, err = failed.FetchTradablePairs(t.Context(), a)
			assert.ErrorIsf(t, err, request.ErrBadStatus, "FetchTradablePairs should return a %s metadata failure", a)
		})
	}
}

//nolint:tparallel // Serial, as the last cases capture the log through its process-wide config and hook
func TestFetchMarkets(t *testing.T) {
	configured := newTestExchange(t)
	require.NoError(t, configured.SetAssetPairStore(asset.Options, currency.PairStore{AssetEnabled: true, RequestFormat: &dashFormat, ConfigFormat: &dashFormat}), "SetAssetPairStore must register the extra asset")
	for _, tc := range []struct {
		name string
		ex   *Exchange
		a    asset.Item
		err  error
	}{
		{name: "unsupported asset", ex: e, a: asset.Options, err: asset.ErrNotSupported},
		{name: "asset without pair storage", ex: new(Exchange), a: asset.Spot, err: asset.ErrNotSupported},
		{name: "configured asset without a market implementation", ex: configured, a: asset.Options, err: asset.ErrNotSupported},
		{name: "metadata failure", ex: newUnavailableServerExchange(t), a: asset.Spot, err: request.ErrBadStatus},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := tc.ex.fetchMarkets(t.Context(), tc.a)
			assert.ErrorIsf(t, err, tc.err, "fetchMarkets should return the expected error for a %s", tc.name)
		})
	}
	testSingleAsset(t, func(ex *Exchange, ctx context.Context, a asset.Item) error {
		_, err := ex.fetchMarkets(ctx, a)
		return err
	})

	ex := newInfoServerExchange(t, map[string]string{
		"meta":     `{"universe":[{"name":"BTC","szDecimals":5,"maxLeverage":40},{"name":"ETH","szDecimals":4},{"name":"ETH","szDecimals":4},{"name":"MATIC","szDecimals":1,"maxLeverage":20,"isDelisted":true}]}`,
		"spotMeta": `{"universe":[{"tokens":[150,0],"name":"@107","index":107}],"tokens":[{"name":"USDC","index":0},{"name":"HYPE","index":150,"szDecimals":2}]}`,
	}, nil)
	markets, err := ex.fetchMarkets(t.Context(), asset.PerpetualContract)
	require.NoError(t, err, "fetchMarkets must not error for perpetual contracts")
	assert.Equal(t, currency.Pairs{perpetualPair}, markets.pairs, "fetchMarkets should list the unambiguous active perpetual markets")
	assert.Equal(t, []pairMapping{testPerpetualMapping}, markets.mappings, "fetchMarkets should map the unambiguous active perpetual markets")
	assert.Equal(t, []pairMapping{{pair: testDelistedMapping.pair, coin: "MATIC", assetID: 3, sizeDecimals: 1, maxLeverage: 20}}, markets.delisted, "fetchMarkets should return the delisted perpetual markets")
	markets, err = ex.fetchMarkets(t.Context(), asset.Spot)
	require.NoError(t, err, "fetchMarkets must not error for spot")
	assert.Equal(t, currency.Pairs{spotPair}, markets.pairs, "fetchMarkets should list the spot markets")
	assert.Equal(t, []pairMapping{testSpotMapping}, markets.mappings, "fetchMarkets should map the spot markets")
	assert.Nil(t, markets.delisted, "fetchMarkets should return no delisted spot markets")
	assert.Empty(t, ex.pairMappings, "fetchMarkets should cache no active market")
	assert.Empty(t, ex.delistedPairMappings, "fetchMarkets should cache no delisted market")

	for _, tc := range []struct {
		a         asset.Item
		metadata  map[string]string
		listed    currency.Pair
		ambiguous currency.Pairs
	}{
		{
			a:         asset.PerpetualContract,
			metadata:  map[string]string{"meta": `{"universe":[{"name":"BTC"},{"name":"ETH"},{"name":"BTC"},{"name":"HYPE"},{"name":"ETH"},{"name":"BTC"}]}`},
			listed:    currency.NewPairWithDelimiter("HYPE", "USDC", "-"),
			ambiguous: currency.Pairs{perpetualPair, currency.NewPairWithDelimiter("ETH", "USDC", "-")},
		},
		{
			a:         asset.Spot,
			metadata:  map[string]string{"spotMeta": `{"universe":[{"tokens":[150,0],"name":"@1","index":1},{"tokens":[150,360],"name":"@2","index":2},{"tokens":[1,0],"name":"@3","index":3},{"tokens":[1,360],"name":"@4","index":4},{"tokens":[150,0],"name":"@5","index":5},{"tokens":[150,360],"name":"@6","index":6},{"tokens":[1,0],"name":"@7","index":7}],"tokens":[{"name":"USDC","index":0},{"name":"PURR","index":1},{"name":"HYPE","index":150},{"name":"USDH","index":360}]}`},
			listed:    currency.NewPairWithDelimiter("PURR", "USDH", "-"),
			ambiguous: currency.Pairs{spotPair, currency.NewPairWithDelimiter("HYPE", "USDH", "-"), currency.NewPairWithDelimiter("PURR", "USDC", "-")},
		},
	} {
		t.Run("each ambiguous "+tc.a.String()+" pair reported once", func(t *testing.T) {
			ambiguous := newInfoServerExchange(t, tc.metadata, nil)
			logged := logtest.Capture(t)
			markets, err := ambiguous.fetchMarkets(t.Context(), tc.a)
			require.NoError(t, err, "fetchMarkets must not error for ambiguous display pairs")
			assert.Equal(t, currency.Pairs{tc.listed}, markets.pairs, "fetchMarkets should list only the unambiguous market")
			exp := make([]logtest.Line, len(tc.ambiguous))
			for i, p := range tc.ambiguous {
				exp[i] = logtest.Line{Header: "[WARN]", SubLogger: "EXCHANGE", Message: ambiguous.Name + " skipping ambiguous " + tc.a.String() + " display pair " + p.String()}
			}
			assert.Equal(t, exp, logged(), "fetchMarkets should report each ambiguous display pair once")
		})
	}
}

func TestCacheMarketsLocked(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.cacheMarketsLocked(asset.PerpetualContract, &fetchedMarkets{mappings: []pairMapping{testPerpetualMapping}, delisted: []pairMapping{testDelistedMapping}})
	_, ok := ex.lookupPairMapping(perpetualPair, asset.PerpetualContract)
	assert.True(t, ok, "cacheMarketsLocked should cache the active perpetual markets on an exchange without a cache")
	_, ok = ex.lookupDelistedPairMapping(testDelistedMapping.pair, asset.PerpetualContract)
	assert.True(t, ok, "cacheMarketsLocked should cache the delisted perpetual markets")
	ex.cacheMarketsLocked(asset.Spot, &fetchedMarkets{mappings: []pairMapping{testSpotMapping}})
	_, ok = ex.lookupPairMapping(spotPair, asset.Spot)
	assert.True(t, ok, "cacheMarketsLocked should cache the spot markets")
	_, ok = ex.lookupDelistedPairMapping(testDelistedMapping.pair, asset.PerpetualContract)
	assert.True(t, ok, "cacheMarketsLocked should keep the delisted perpetual markets when it caches spot")
	ex.cacheMarketsLocked(asset.PerpetualContract, &fetchedMarkets{mappings: []pairMapping{testPerpetualMapping}})
	_, ok = ex.lookupDelistedPairMapping(testDelistedMapping.pair, asset.PerpetualContract)
	assert.False(t, ok, "cacheMarketsLocked should replace the delisted perpetual markets with the fetch's")
	_, ok = ex.lookupPairMapping(spotPair, asset.Spot)
	assert.True(t, ok, "cacheMarketsLocked should keep the spot markets when it caches perpetual contracts")
	ex.cacheMarketsLocked(asset.PerpetualContract, &fetchedMarkets{})
	assert.Equal(t, map[asset.Item]uint64{asset.PerpetualContract: 3, asset.Spot: 1}, ex.pairMappingCaches, "cacheMarketsLocked should count each asset's caches, those with no market included")
}

func TestFetchPerpetualPairMappings(t *testing.T) {
	t.Parallel()
	mappings, delisted, err := e.fetchPerpetualPairMappings(t.Context())
	require.NoError(t, err, "fetchPerpetualPairMappings must not error")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, testPerpetualMappings, mappings, "fetchPerpetualPairMappings should map every active market with its DEX's asset ID offset and fees")
		assert.Equal(t, []pairMapping{testDelistedMapping}, delisted, "fetchPerpetualPairMappings should return the delisted market")
	} else {
		assert.True(t, listsMarket(mappings, &testPerpetualMapping), "fetchPerpetualPairMappings should map BTC")
		assert.True(t, slices.ContainsFunc(delisted, func(m pairMapping) bool { return m.coin == "MATIC" }), "fetchPerpetualPairMappings should return delisted MATIC")
	}

	ex := newInfoServerExchange(t, map[string]string{
		"perpDexs": `[null,{"name":"xyz"}]`,
		"meta:":    `{"universe":[{"name":"BAD COIN"},{"name":"ETH","szDecimals":4,"maxLeverage":25},{"name":"ETH","szDecimals":2,"isDelisted":true},{"name":"MATIC","szDecimals":1,"maxLeverage":20,"isDelisted":true},{"name":"FTM","szDecimals":2,"maxLeverage":10,"isDelisted":true}]}`,
		"meta:xyz": `{"universe":[{"name":"xyz:XYZ100","szDecimals":4,"maxLeverage":30,"deployerFeeScale":"0.5"},{"name":"xyz:OLD","isDelisted":true},{"name":"xyz:XYZ100","isDelisted":true}],"collateralToken":150}`,
		"spotMeta": `{"tokens":[{"name":"USDC","index":0},{"name":"HYPE","index":150}]}`,
	}, nil)
	mappings, delisted, err = ex.fetchPerpetualPairMappings(t.Context())
	require.NoError(t, err, "fetchPerpetualPairMappings must not error for a builder DEX with spot collateral")
	exp := []pairMapping{
		{pair: currency.NewPairWithDelimiter("ETH", "USDC", "-"), coin: "ETH", assetID: 1, sizeDecimals: 4, maxLeverage: 25},
		{pair: currency.NewPairWithDelimiter("xyz:XYZ100", "HYPE", "-"), coin: "xyz:XYZ100", dex: "xyz", assetID: 110000, sizeDecimals: 4, maxLeverage: 30, deployerFeeScale: 0.5},
	}
	assert.Equal(t, exp, mappings, "fetchPerpetualPairMappings should skip invalid names and delisted markets, and quote builder markets in their collateral, outside growth mode")
	exp = []pairMapping{
		{pair: currency.NewPairWithDelimiter("MATIC", "USDC", "-"), coin: "MATIC", assetID: 3, sizeDecimals: 1, maxLeverage: 20},
		{pair: currency.NewPairWithDelimiter("FTM", "USDC", "-"), coin: "FTM", assetID: 4, sizeDecimals: 2, maxLeverage: 10},
		{pair: currency.NewPairWithDelimiter("xyz:OLD", "HYPE", "-"), coin: "xyz:OLD", dex: "xyz", assetID: 110001},
	}
	assert.Equal(t, exp, delisted, "fetchPerpetualPairMappings should return each delisted market whose coin no live market reuses")
	assert.Empty(t, ex.pairMappings, "fetchPerpetualPairMappings should cache no active market")
	assert.Empty(t, ex.delistedPairMappings, "fetchPerpetualPairMappings should cache no delisted market")

	for _, tc := range []struct {
		name      string
		responses map[string]string
		err       error
	}{
		{name: "missing builder entry", responses: map[string]string{"perpDexs": `[null,null]`}, err: errInvalidPerpetualDEX},
		{name: "blank builder name", responses: map[string]string{"perpDexs": `[null,{"name":" "}]`}, err: errInvalidPerpetualDEX},
		{name: "duplicate builder name", responses: map[string]string{"perpDexs": `[null,{"name":"xyz"},{"name":"xyz"}]`}, err: errInvalidPerpetualDEX},
		{name: "unscoped builder market", responses: map[string]string{"perpDexs": `[null,{"name":"xyz"}]`, "meta": `{"universe":[{"name":"XYZ100"}]}`}, err: errInvalidPerpetualDEX},
		{name: "another DEX's builder market", responses: map[string]string{"perpDexs": `[null,{"name":"xyz"}]`, "meta": `{"universe":[{"name":"xyzxyz:XYZ100"}]}`}, err: errInvalidPerpetualDEX},
		{
			name:      "too many builder markets",
			responses: map[string]string{"perpDexs": `[null,{"name":"xyz"}]`, "meta": `{"universe":[` + strings.Repeat(`{"name":"xyz:X"},`, builderPerpetualDEXAssetStride) + `{"name":"xyz:X"}]}`},
			err:       errInvalidPerpetualDEX,
		},
		{
			name:      "missing collateral token",
			responses: map[string]string{"meta": `{"universe":[],"collateralToken":150}`, "spotMeta": `{"tokens":[{"name":"USDC","index":0}]}`},
			err:       errSpotTokenNotFound,
		},
		{
			name:      "later DEX missing collateral token",
			responses: map[string]string{"perpDexs": `[null,{"name":"xyz"},{"name":"flx"}]`, "meta:": `{"universe":[]}`, "meta:xyz": `{"universe":[],"collateralToken":150}`, "meta:flx": `{"universe":[],"collateralToken":151}`, "spotMeta": `{"tokens":[{"name":"USDC","index":0},{"name":"HYPE","index":150}]}`},
			err:       errSpotTokenNotFound,
		},
		{name: "invalid registry", responses: map[string]string{"perpDexs": `[]`}, err: errUnexpectedResponseLength},
		{name: "metadata failure", responses: map[string]string{"meta": `{`}},
		{name: "spot metadata failure", responses: map[string]string{"meta": `{"universe":[],"collateralToken":150}`, "spotMeta": `{`}},
		{name: "spot metadata refused", responses: map[string]string{"meta": `{"universe":[],"collateralToken":150}`}, err: request.ErrBadStatus},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, _, err := newInfoServerExchange(t, tc.responses, nil).fetchPerpetualPairMappings(t.Context())
			if tc.err == nil {
				assert.Error(t, err, "fetchPerpetualPairMappings should return a malformed response error")
				return
			}
			assert.ErrorIs(t, err, tc.err, "fetchPerpetualPairMappings should return the expected error")
		})
	}
	t.Run("a builder DEX of 10000 markets", func(t *testing.T) {
		t.Parallel()
		markets := make([]string, 10000)
		for i := range markets {
			markets[i] = `{"name":"xyz:M` + strconv.Itoa(i) + `"}`
		}
		ex := newInfoServerExchange(t, map[string]string{"perpDexs": `[null,{"name":"xyz"}]`, "meta:": `{"universe":[]}`, "meta:xyz": `{"universe":[` + strings.Join(markets, ",") + `]}`}, nil)
		mappings, _, err := ex.fetchPerpetualPairMappings(t.Context())
		require.NoError(t, err, "fetchPerpetualPairMappings must not error for as many markets as a builder DEX has asset IDs")
		require.Len(t, mappings, 10000, "fetchPerpetualPairMappings must return 10000 mappings")
		assert.Equal(t, uint64(119999), mappings[9999].assetID, "fetchPerpetualPairMappings should number the last market below the next DEX's first")
	})
}

//nolint:tparallel // The subtests run before the getSpotTokenNames call that follows them
func TestGetSpotTokenNames(t *testing.T) {
	t.Parallel()
	names, err := e.getSpotTokenNames(t.Context())
	require.NoError(t, err, "getSpotTokenNames must not error")
	if mockTests && !e.HTTPRecording {
		exp := map[uint64]currency.Code{0: currency.USDC, 1: currency.NewCode("PURR"), 150: currency.HYPE, 253: currency.NewCode("RAT"), 360: currency.NewCode("USDH")}
		assert.Equal(t, exp, names, "getSpotTokenNames should map every token index to its name")
	} else {
		assert.Equal(t, currency.USDC, names[0], "getSpotTokenNames should map index 0 to USDC")
	}

	// Serial, so the cases run before the getSpotTokenNames call that follows
	for _, tc := range []struct {
		name     string
		spotMeta string
		err      error
	}{
		{name: "duplicate index", spotMeta: `{"tokens":[{"name":"USDC","index":0},{"name":"HYPE","index":0}]}`, err: errMalformedResponse},
		{name: "blank name", spotMeta: `{"tokens":[{"name":"USDC","index":0},{"name":"","index":150}]}`, err: errSpotTokenNotFound},
		{name: "non-USDC index 0", spotMeta: `{"tokens":[{"name":"USDT","index":0}]}`, err: errSpotTokenNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := newInfoServerExchange(t, map[string]string{"spotMeta": tc.spotMeta}, nil).getSpotTokenNames(t.Context())
			assert.ErrorIsf(t, err, tc.err, "getSpotTokenNames should reject spot metadata with a %s", tc.name)
		})
	}
	_, err = newUnavailableServerExchange(t).getSpotTokenNames(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "getSpotTokenNames should return a spot metadata failure")
}

//nolint:tparallel // The subtests run before the fetchSpotPairMappings calls that follow them
func TestFetchSpotPairMappings(t *testing.T) {
	t.Parallel()
	mappings, err := e.fetchSpotPairMappings(t.Context())
	require.NoError(t, err, "fetchSpotPairMappings must not error")
	if mockTests && !e.HTTPRecording {
		exp := []pairMapping{
			{pair: currency.NewPairWithDelimiter("PURR", "USDC", "-"), coin: "PURR/USDC", assetID: 10000},
			testSpotMapping,
			{pair: currency.NewPairWithDelimiter("USDH", "USDC", "-"), coin: "@230", assetID: 10230, sizeDecimals: 2},
		}
		assert.Equal(t, exp, mappings, "fetchSpotPairMappings should map every spot market")
	} else {
		assert.True(t, listsMarket(mappings, &testSpotMapping), "fetchSpotPairMappings should map HYPE-USDC")
	}

	purr := pairMapping{pair: currency.NewPairWithDelimiter("PURR", "USDC", "-"), coin: "@2", assetID: 10002}
	// Serial, so the cases run before the fetchSpotPairMappings calls that follow
	for _, tc := range []struct {
		name     string
		spotMeta string
	}{
		{name: "one token", spotMeta: `{"universe":[{"tokens":[1],"name":"@1","index":1},{"tokens":[2,0],"name":"@2","index":2}],"tokens":[{"name":"USDC","index":0},{"name":"PURR","index":2}]}`},
		{name: "third token", spotMeta: `{"universe":[{"tokens":[1,0,2],"name":"@1","index":1},{"tokens":[2,0],"name":"@2","index":2}],"tokens":[{"name":"USDC","index":0},{"name":"TOKEN","index":1},{"name":"PURR","index":2}]}`},
		{name: "missing base token", spotMeta: `{"universe":[{"tokens":[1,0],"name":"@1","index":1},{"tokens":[2,0],"name":"@2","index":2}],"tokens":[{"name":"USDC","index":0},{"name":"PURR","index":2}]}`},
		{name: "missing quote token", spotMeta: `{"universe":[{"tokens":[1,9],"name":"@1","index":1},{"tokens":[2,0],"name":"@2","index":2}],"tokens":[{"name":"USDC","index":0},{"name":"TOKEN","index":1},{"name":"PURR","index":2}]}`},
		{name: "blank base token name", spotMeta: `{"universe":[{"tokens":[1,0],"name":"@1","index":1},{"tokens":[2,0],"name":"@2","index":2}],"tokens":[{"name":"USDC","index":0},{"name":"","index":1},{"name":"PURR","index":2}]}`},
		{name: "blank quote token name", spotMeta: `{"universe":[{"tokens":[2,1],"name":"@1","index":1},{"tokens":[2,0],"name":"@2","index":2}],"tokens":[{"name":"USDC","index":0},{"name":"","index":1},{"name":"PURR","index":2}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mappings, err := newInfoServerExchange(t, map[string]string{"spotMeta": tc.spotMeta}, nil).fetchSpotPairMappings(t.Context())
			require.NoErrorf(t, err, "fetchSpotPairMappings must not error for a market with a %s", tc.name)
			assert.Equalf(t, []pairMapping{purr}, mappings, "fetchSpotPairMappings should skip a market with a %s", tc.name)
		})
	}

	// Serial, so the cases run before the fetchSpotPairMappings call that follows
	for _, tc := range []struct {
		name     string
		spotMeta string
	}{
		{name: "token index", spotMeta: `{"universe":[{"tokens":[150,0],"name":"@107","index":107}],"tokens":[{"name":"USDC","index":0},{"name":"HYPE","index":150},{"name":"PURR","index":150}]}`},
		{name: "market index", spotMeta: `{"universe":[{"tokens":[150,0],"name":"@107","index":107},{"tokens":[151,0],"name":"@108","index":107}],"tokens":[{"name":"USDC","index":0},{"name":"HYPE","index":150},{"name":"PURR","index":151}]}`},
		{name: "market name", spotMeta: `{"universe":[{"tokens":[150,0],"name":"@107","index":107},{"tokens":[151,0],"name":"@107","index":108}],"tokens":[{"name":"USDC","index":0},{"name":"HYPE","index":150},{"name":"PURR","index":151}]}`},
		{name: "market index of a market it skips", spotMeta: `{"universe":[{"tokens":[150],"name":"@107","index":107},{"tokens":[151,0],"name":"@108","index":107}],"tokens":[{"name":"USDC","index":0},{"name":"HYPE","index":150},{"name":"PURR","index":151}]}`},
		{name: "market name of a market it skips", spotMeta: `{"universe":[{"tokens":[150],"name":"@107","index":107},{"tokens":[151,0],"name":"@107","index":108}],"tokens":[{"name":"USDC","index":0},{"name":"HYPE","index":150},{"name":"PURR","index":151}]}`},
	} {
		t.Run("duplicate "+tc.name, func(t *testing.T) {
			_, err := newInfoServerExchange(t, map[string]string{"spotMeta": tc.spotMeta}, nil).fetchSpotPairMappings(t.Context())
			assert.ErrorIsf(t, err, errMalformedResponse, "fetchSpotPairMappings should reject a duplicate %s", tc.name)
		})
	}
	t.Run("market names that differ in case", func(t *testing.T) {
		mappings, err := newInfoServerExchange(t, map[string]string{"spotMeta": `{"universe":[{"tokens":[2,0],"name":"KEY/USDC","index":2},{"tokens":[3,0],"name":"key/USDC","index":3}],"tokens":[{"name":"USDC","index":0},{"name":"PURR","index":2},{"name":"HYPE","index":3}]}`}, nil).fetchSpotPairMappings(t.Context())
		require.NoError(t, err, "fetchSpotPairMappings must not error for market names that differ in case")
		assert.Equal(t, []pairMapping{{pair: purr.pair, coin: "KEY/USDC", assetID: 10002}, {pair: spotPair, coin: "key/USDC", assetID: 10003}}, mappings, "fetchSpotPairMappings should map both markets whose names differ in case")
	})
	_, err = newUnavailableServerExchange(t).fetchSpotPairMappings(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "fetchSpotPairMappings should return a spot metadata failure")
}

func TestUpdateTradablePairs(t *testing.T) {
	t.Parallel()
	require.NoError(t, e.UpdateTradablePairs(t.Context()), "UpdateTradablePairs must not error")
	exp := map[asset.Item]currency.Pairs{
		asset.PerpetualContract: {
			perpetualPair,
			currency.NewPair(currency.ETH, currency.USDC),
			currency.NewPair(currency.NewCode("HPOS"), currency.USDC),
			testBuilderPair,
			currency.NewPair(currency.NewCode("xyz:TSLA"), currency.USDC),
			currency.NewPair(currency.NewCode("flx:TSLA"), currency.NewCode("USDH")),
		},
		asset.Spot: {currency.NewPair(currency.NewCode("PURR"), currency.USDC), spotPair, currency.NewPair(currency.NewCode("USDH"), currency.USDC)},
	}
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for a, testPair := range map[asset.Item]currency.Pair{asset.PerpetualContract: perpetualPair, asset.Spot: spotPair} {
		t.Run(a.String(), func(t *testing.T) {
			available, err := e.GetAvailablePairs(a)
			require.NoErrorf(t, err, "GetAvailablePairs must not error for %s", a)
			if mockTests && !e.HTTPRecording {
				assert.Equalf(t, exp[a].Format(dashFormat), available, "UpdateTradablePairs should make every %s market available", a)
			} else {
				assert.Truef(t, available.Contains(testPair, true), "UpdateTradablePairs should make %s available", testPair)
			}
		})
	}

	require.ErrorIs(t, newUnavailableServerExchange(t).UpdateTradablePairs(t.Context()), request.ErrBadStatus, "UpdateTradablePairs must return a metadata failure")
	empty := newInfoServerExchange(t, map[string]string{"meta": `{"universe":[]}`, "spotMeta": `{"universe":[],"tokens":[]}`}, nil)
	require.Error(t, empty.UpdateTradablePairs(t.Context()), "UpdateTradablePairs must error when no pair can be enabled")
	t.Run("no asset enabled", func(t *testing.T) {
		t.Parallel()
		disabled := newTradingServerExchange(t, nil, nil)
		for _, a := range []asset.Item{asset.Spot, asset.PerpetualContract} {
			require.NoErrorf(t, disabled.CurrencyPairs.SetAssetEnabled(a, false), "SetAssetEnabled must not error for %s", a)
		}
		assert.ErrorIs(t, disabled.UpdateTradablePairs(t.Context()), currency.ErrCurrencyPairsEmpty, "UpdateTradablePairs should report that no asset is enabled")
	})
	t.Run("a disabled asset's pairs", func(t *testing.T) {
		t.Parallel()
		disabled := newTradingServerExchange(t, nil, nil)
		require.NoError(t, disabled.CurrencyPairs.SetAssetEnabled(asset.Spot, false), "SetAssetEnabled must not error")
		require.NoError(t, disabled.CurrencyPairs.StorePairs(asset.Spot, nil, false), "StorePairs must not error")
		require.NoError(t, disabled.UpdateTradablePairs(t.Context()), "UpdateTradablePairs must not error")
		available, err := disabled.GetAvailablePairs(asset.Spot)
		require.NoError(t, err, "GetAvailablePairs must not error")
		assert.Equal(t, currency.Pairs{spotPair}.Format(dashFormat), available, "UpdateTradablePairs should refresh a disabled asset's pairs")
	})
	t.Run("an enabled pair no longer listed", func(t *testing.T) {
		t.Parallel()
		ex := newTradingServerExchange(t, nil, nil)
		setTestPairs(t, ex, asset.PerpetualContract, testPerpetualMapping, pairMapping{pair: currency.NewPair(currency.ETH, currency.USDC), coin: "ETH", assetID: 1, sizeDecimals: 4, maxLeverage: 25})
		require.NoError(t, ex.UpdateTradablePairs(t.Context()), "UpdateTradablePairs must not error")
		enabled, err := ex.GetEnabledPairs(asset.PerpetualContract)
		require.NoError(t, err, "GetEnabledPairs must not error")
		assert.Equal(t, currency.Pairs{perpetualPair}.Format(dashFormat), enabled, "UpdateTradablePairs should disable an enabled pair that Hyperliquid no longer lists")
	})
}

//nolint:tparallel // The subtests run before the getPerpetualDEXNames call that follows them
func TestGetPerpetualDEXNames(t *testing.T) {
	t.Parallel()
	names, err := e.getPerpetualDEXNames(t.Context())
	require.NoError(t, err, "getPerpetualDEXNames must not error")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, []string{"", "xyz", "flx"}, names, "getPerpetualDEXNames should list every DEX in registry order")
	} else {
		assert.Empty(t, names[0], "getPerpetualDEXNames should list the default DEX first")
	}

	names, err = newInfoServerExchange(t, map[string]string{"perpDexs": `[null,{"name":" xyz "},{"name":"XYZ"},{"name":"hyna"}]`}, nil).getPerpetualDEXNames(t.Context())
	require.NoError(t, err, "getPerpetualDEXNames must not error for padded names, or names that differ in case")
	assert.Equal(t, []string{"", "xyz", "XYZ", "hyna"}, names, "getPerpetualDEXNames should trim DEX names and keep those that differ in case")

	// Serial, so the cases run before the getPerpetualDEXNames call that follows
	for _, tc := range []struct {
		name     string
		registry string
		err      error
	}{
		{name: "empty registry", registry: `[]`, err: errUnexpectedResponseLength},
		{name: "default DEX not first", registry: `[{"name":"default"}]`, err: errUnexpectedResponseLength},
		{name: "missing builder entry", registry: `[null,null]`, err: errInvalidPerpetualDEX},
		{name: "blank builder name", registry: `[null,{"name":" "}]`, err: errInvalidPerpetualDEX},
		{name: "duplicate padded builder name", registry: `[null,{"name":"xyz"},{"name":" xyz "}]`, err: errInvalidPerpetualDEX},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := newInfoServerExchange(t, map[string]string{"perpDexs": tc.registry}, nil).getPerpetualDEXNames(t.Context())
			assert.ErrorIsf(t, err, tc.err, "getPerpetualDEXNames should reject registry %s", tc.registry)
		})
	}
	_, err = newUnavailableServerExchange(t).getPerpetualDEXNames(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "getPerpetualDEXNames should return a registry failure")
}

func TestSetPairMappings(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	mappings := []pairMapping{testSpotMapping}
	ex.setPairMappings(asset.Spot, mappings)
	mappings[0].coin = "changed"
	mapping, ok := ex.lookupPairMapping(spotPair, asset.Spot)
	require.True(t, ok, "lookupPairMapping must find the stored mapping")
	assert.Equal(t, testSpotMapping, mapping, "setPairMappings should store a copy of the mappings")
}

func TestGetCoin(t *testing.T) {
	t.Parallel()
	coin, err := e.getCoin(t.Context(), perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "getCoin must not error")
	assert.Equal(t, "BTC", coin, "getCoin should return the market's coin")
	coin, err = e.getCoin(t.Context(), spotPair, asset.Spot)
	require.NoError(t, err, "getCoin must not error for spot")
	assert.Equal(t, "@107", coin, "getCoin should return the spot market's coin")
	_, err = e.getCoin(t.Context(), currency.EMPTYPAIR, asset.Spot)
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "getCoin should reject an empty pair")
}

func TestGetPairMapping(t *testing.T) {
	t.Parallel()
	_, err := e.getPairMapping(t.Context(), perpetualPair, asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported, "getPairMapping must reject an unsupported asset")
	_, err = e.getPairMapping(t.Context(), currency.EMPTYPAIR, asset.PerpetualContract)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "getPairMapping must reject an empty pair")

	builder := builderTestMarket(t, e)
	mapping, err := e.getPairMapping(t.Context(), builder.pair, asset.PerpetualContract)
	require.NoError(t, err, "getPairMapping must not error for a builder DEX market")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, testBuilderMapping, mapping, "getPairMapping should fetch the builder DEX market's mapping")
	} else {
		assert.Equal(t, builder.dex, mapping.dex, "getPairMapping should return the builder DEX market's DEX")
	}

	ex := new(Exchange)
	ex.SetDefaults()
	// HYPE-USDC has a market of each asset
	cached := map[asset.Item]pairMapping{asset.Spot: testSpotMapping, asset.PerpetualContract: {pair: spotPair, coin: "HYPE", assetID: 159}}
	for a, exp := range cached {
		ex.setPairMappings(a, []pairMapping{exp})
	}
	for a, exp := range cached {
		t.Run("cached "+a.String()+" mapping", func(t *testing.T) {
			t.Parallel()
			mapping, err := ex.getPairMapping(t.Context(), spotPair, a)
			require.NoError(t, err, "getPairMapping must not error for a cached mapping")
			assert.Equal(t, exp, mapping, "getPairMapping should return the asset's cached mapping without fetching")
		})
	}
	testSingleAsset(t, func(ex *Exchange, ctx context.Context, a asset.Item) error {
		_, err := ex.getPairMapping(ctx, map[asset.Item]currency.Pair{asset.Spot: spotPair, asset.PerpetualContract: perpetualPair}[a], a)
		return err
	})

	_, err = e.getPairMapping(t.Context(), testDelistedMapping.pair, asset.PerpetualContract)
	assert.ErrorIs(t, err, errMarketDelisted, "getPairMapping should refuse a delisted market")
	delisted := newInfoServerExchange(t, map[string]string{
		"meta":     `{"universe":[{"name":"BTC","szDecimals":5},{"name":"MATIC","szDecimals":1,"isDelisted":true}]}`,
		"spotMeta": `{"universe":[],"tokens":[{"name":"USDC","index":0}]}`,
	}, nil)
	_, err = delisted.getPairMapping(t.Context(), testDelistedMapping.pair, asset.PerpetualContract)
	assert.ErrorIs(t, err, errMarketDelisted, "getPairMapping should refuse a delisted market's pair")
	assert.ErrorIs(t, err, errPairMappingNotFound, "getPairMapping should report a delisted market's pair as unmapped")
	// The cases share delisted in order, so each also checks that a call keeps nothing from the last
	for a, p := range map[asset.Item]currency.Pair{asset.PerpetualContract: currency.NewPair(currency.ETH, currency.USDC), asset.Spot: testDelistedMapping.pair} {
		t.Run("unknown "+a.String()+" pair", func(t *testing.T) {
			_, err = delisted.getPairMapping(t.Context(), p, a)
			assert.ErrorIsf(t, err, errPairMappingNotFound, "getPairMapping should report an unknown %s pair", a)
			assert.ErrorIsf(t, err, currency.ErrPairNotFound, "getPairMapping should report an unknown %s pair with the shared error", a)
			assert.NotErrorIsf(t, err, errMarketDelisted, "getPairMapping should not report an unknown %s pair as delisted", a)
		})
	}
	_, err = newUnavailableServerExchange(t).getPairMapping(t.Context(), perpetualPair, asset.PerpetualContract)
	assert.ErrorIs(t, err, request.ErrBadStatus, "getPairMapping should return a metadata failure")

	// Each refetch maps every DEX's markets, so a pair known to be delisted is refused without one, even once its miss
	// expires
	counted, requests := newCountingServerExchange(t, map[string]string{"meta:": `{"universe":[{"name":"BTC","szDecimals":5},{"name":"MATIC","szDecimals":1,"isDelisted":true}]}`})
	expDelisted := pairMapping{pair: testDelistedMapping.pair, coin: "MATIC", assetID: 1, sizeDecimals: 1}
	refused, err := counted.getPairMapping(t.Context(), testDelistedMapping.pair, asset.PerpetualContract)
	require.ErrorIs(t, err, errMarketDelisted, "getPairMapping must refuse a delisted market's pair")
	assert.Equal(t, expDelisted, refused, "getPairMapping should return the mapping of a market it finds delisted with its refusal")
	fetched := requests()
	clear(counted.pairMappingMisses)
	refused, err = counted.getPairMapping(t.Context(), testDelistedMapping.pair, asset.PerpetualContract)
	assert.ErrorIs(t, err, errMarketDelisted, "getPairMapping should refuse a delisted market's pair again")
	assert.Equal(t, expDelisted, refused, "getPairMapping should return the mapping of a market known to be delisted with its refusal")
	assert.ErrorIs(t, err, errPairMappingNotFound, "getPairMapping should report a pair known to be delisted as unmapped")
	_, err = counted.getPairMapping(t.Context(), currency.NewPair(currency.MATIC, currency.USDC), asset.PerpetualContract)
	assert.ErrorIs(t, err, errMarketDelisted, "getPairMapping should refuse a delisted market's pair written without a delimiter")
	assert.Equal(t, fetched, requests(), "getPairMapping should refuse a pair known to be delisted without refetching every market")
}

func TestLookupDelistedPairMapping(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	_, ok := ex.lookupDelistedPairMapping(testDelistedMapping.pair, asset.PerpetualContract)
	assert.False(t, ok, "lookupDelistedPairMapping should find no pair before a fetch finds delisted markets")
	ex.delistedPairMappings = []pairMapping{testDelistedMapping, testLowerCaseMapping}
	for _, tc := range []struct {
		name  string
		pair  currency.Pair
		asset asset.Item
		exp   pairMapping
	}{
		{name: "delisted market", pair: testDelistedMapping.pair, asset: asset.PerpetualContract, exp: testDelistedMapping},
		{name: "delisted market in lower case with a delimiter", pair: testDelistedMapping.pair.Format(typedFormat), asset: asset.PerpetualContract, exp: testDelistedMapping},
		{name: "delisted market without a delimiter", pair: currency.NewPair(currency.MATIC, currency.USDC), asset: asset.PerpetualContract, exp: testDelistedMapping},
		{name: "delisted market in lower case without a delimiter", pair: testDelistedMapping.pair.Format(currency.EMPTYFORMAT), asset: asset.PerpetualContract, exp: testDelistedMapping},
		{name: "delisted market with a lower-case name in upper case", pair: testLowerCaseMapping.pair.Upper(), asset: asset.PerpetualContract, exp: testLowerCaseMapping},
		{name: "listed market", pair: perpetualPair, asset: asset.PerpetualContract},
		{name: "delisted market's reversed pair", pair: testDelistedMapping.pair.Swap(), asset: asset.PerpetualContract},
		{name: "market of a delisted market's base in another quote", pair: currency.NewPair(testDelistedMapping.pair.Base, currency.USDT), asset: asset.PerpetualContract},
		{name: "market of another base in a delisted market's quote", pair: currency.NewPair(currency.ETH, testDelistedMapping.pair.Quote), asset: asset.PerpetualContract},
		{name: "spot market of a delisted perpetual's pair", pair: testDelistedMapping.pair, asset: asset.Spot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mapping, ok := ex.lookupDelistedPairMapping(tc.pair, tc.asset)
			assert.Equalf(t, tc.exp != pairMapping{}, ok, "lookupDelistedPairMapping should report whether %s %s is delisted", tc.asset, tc.pair)
			assert.Equalf(t, tc.exp, mapping, "lookupDelistedPairMapping should return the mapping of %s %s only when it is delisted", tc.asset, tc.pair)
		})
	}
}

func TestLookupPairMapping(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	_, ok := ex.lookupPairMapping(spotPair, asset.Spot)
	assert.False(t, ok, "lookupPairMapping should not find an uncached mapping")
	ex.setPairMappings(asset.Spot, []pairMapping{testSpotMapping, testLowerCaseMapping})
	mapping, ok := ex.lookupPairMapping(spotPair, asset.Spot)
	require.True(t, ok, "lookupPairMapping must find a cached mapping")
	assert.Equal(t, testSpotMapping, mapping, "lookupPairMapping should return the cached mapping")
	_, ok = ex.lookupPairMapping(spotPair, asset.PerpetualContract)
	assert.False(t, ok, "lookupPairMapping should not find a mapping of another asset")
	for _, tc := range []struct {
		name  string
		pair  currency.Pair
		found bool
	}{
		{name: "the pair in lower case with a delimiter", pair: spotPair.Format(typedFormat), found: true},
		{name: "the pair without a delimiter", pair: currency.NewPair(currency.HYPE, currency.USDC), found: true},
		{name: "the pair in lower case without a delimiter", pair: spotPair.Format(currency.EMPTYFORMAT), found: true},
		{name: "the pair of a market with a lower-case name in upper case", pair: testLowerCaseMapping.pair.Upper(), found: true},
		{name: "the reversed pair", pair: spotPair.Swap()},
		{name: "the base in another quote", pair: currency.NewPair(currency.HYPE, currency.USD)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, ok := ex.lookupPairMapping(tc.pair, asset.Spot)
			assert.Equal(t, tc.found, ok, "lookupPairMapping should find only the pair's own mapping")
		})
	}
}

func TestFetchPairMapping(t *testing.T) {
	t.Parallel()
	var fetches atomic.Int32
	ex := newInfoAnswerExchange(t, func(body *InfoRequest) string {
		fetches.Add(1)
		response := `{"universe":[{"name":"BTC","szDecimals":5,"maxLeverage":40}]}`
		if body.Type == "perpDexs" {
			response = `[null]`
		}
		return response
	})
	ex.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
	mapping, err := ex.fetchPairMapping(t.Context(), perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "fetchPairMapping must not error for a mapping cached while waiting")
	assert.Equal(t, testPerpetualMapping, mapping, "fetchPairMapping should return a mapping cached while waiting")
	assert.Zero(t, fetches.Load(), "fetchPairMapping should not fetch a cached mapping")

	ex.setPairMappings(asset.PerpetualContract, nil)
	mapping, err = ex.fetchPairMapping(t.Context(), perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "fetchPairMapping must not error")
	assert.Equal(t, testPerpetualMapping, mapping, "fetchPairMapping should fetch the market's mapping")

	missing := currency.NewPair(currency.ETH, currency.USDC)
	_, err = ex.fetchPairMapping(t.Context(), missing, asset.PerpetualContract)
	require.ErrorIs(t, err, errPairMappingNotFound, "fetchPairMapping must report a missing market")
	fetched := fetches.Load()
	_, err = ex.fetchPairMapping(t.Context(), missing, asset.PerpetualContract)
	require.ErrorIs(t, err, errPairMappingNotFound, "fetchPairMapping must report a cached missing market")
	assert.Equal(t, fetched, fetches.Load(), "fetchPairMapping should not refetch a recently missing market")
	ex.pairMappingMisses["pair:"+asset.PerpetualContract.String()+":"+strings.ToLower(missing.String())] = time.Now().Add(-time.Second)
	_, err = ex.fetchPairMapping(t.Context(), missing, asset.PerpetualContract)
	require.ErrorIs(t, err, errPairMappingNotFound, "fetchPairMapping must report a missing market after its miss expires")
	assert.Greater(t, fetches.Load(), fetched, "fetchPairMapping should refetch once a miss expires")

	t.Run("a pair looked up as the other asset before", func(t *testing.T) {
		t.Parallel()
		ex := newInfoServerExchange(t, map[string]string{
			"meta":     `{"universe":[{"name":"BTC","szDecimals":5,"maxLeverage":40}]}`,
			"spotMeta": `{"universe":[{"tokens":[150,0],"name":"@107","index":107}],"tokens":[{"name":"USDC","index":0},{"name":"HYPE","index":150,"szDecimals":2}]}`,
		}, nil)
		ex.setPairMappings(asset.PerpetualContract, []pairMapping{{pair: spotPair, coin: "HYPE", assetID: 159}})
		mapping, err := ex.fetchPairMapping(t.Context(), spotPair, asset.Spot)
		require.NoError(t, err, "fetchPairMapping must not error for a spot market whose pair is cached as a perpetual")
		assert.Equal(t, testSpotMapping, mapping, "fetchPairMapping should fetch a spot market whose pair is cached as a perpetual")
		_, err = ex.fetchPairMapping(t.Context(), perpetualPair, asset.Spot)
		require.ErrorIs(t, err, errPairMappingNotFound, "fetchPairMapping must report a pair without a spot market")
		mapping, err = ex.fetchPairMapping(t.Context(), perpetualPair, asset.PerpetualContract)
		require.NoError(t, err, "fetchPairMapping must not error for a perpetual market whose pair is missing as spot")
		assert.Equal(t, testPerpetualMapping, mapping, "fetchPairMapping should fetch a perpetual market whose pair is missing as spot")
	})

	_, err = newUnavailableServerExchange(t).fetchPairMapping(t.Context(), perpetualPair, asset.PerpetualContract)
	assert.ErrorIs(t, err, request.ErrBadStatus, "fetchPairMapping should return a metadata failure")
}

//nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
func TestLoadPairMappings(t *testing.T) {
	assert.NoError(t, new(Exchange).loadPairMappings(t.Context()), "loadPairMappings should load nothing for an exchange without supported assets")
	assert.ErrorIs(t, newUnavailableServerExchange(t).loadPairMappings(t.Context()), request.ErrBadStatus, "loadPairMappings should return a market fetch failure")
	markets := map[string]string{
		"meta:":    `{"universe":[{"name":"BTC","szDecimals":5}]}`,
		"spotMeta": `{"universe":[{"tokens":[150,0],"name":"@107","index":107}],"tokens":[{"name":"USDC","index":0},{"name":"HYPE","index":150,"szDecimals":2}]}`,
	}
	for _, tc := range []struct {
		name          string
		cached, empty []asset.Item
		disabled      []asset.Item
		unsupported   []asset.Item
		requests      map[string]int
		loaded        []string
	}{
		{name: "nothing cached", requests: map[string]int{"perpDexs:": 1, "meta:": 1, "spotMeta:": 1}, loaded: []string{"BTC", "@107"}},
		{name: "spot cached", cached: []asset.Item{asset.Spot}, requests: map[string]int{"perpDexs:": 1, "meta:": 1}, loaded: []string{"BTC"}},
		{name: "perpetual contracts cached", cached: []asset.Item{asset.PerpetualContract}, requests: map[string]int{"spotMeta:": 1}, loaded: []string{"@107"}},
		{name: "everything cached", cached: []asset.Item{asset.Spot, asset.PerpetualContract}, requests: map[string]int{}},
		{name: "spot cached and an empty perpetual list", cached: []asset.Item{asset.Spot}, empty: []asset.Item{asset.PerpetualContract}, requests: map[string]int{"perpDexs:": 1, "meta:": 1}, loaded: []string{"BTC"}},
		{name: "perpetual contracts disabled", disabled: []asset.Item{asset.PerpetualContract}, requests: map[string]int{"perpDexs:": 1, "meta:": 1, "spotMeta:": 1}, loaded: []string{"BTC", "@107"}},
		{name: "spot unsupported", unsupported: []asset.Item{asset.Spot}, requests: map[string]int{"perpDexs:": 1, "meta:": 1}, loaded: []string{"BTC"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, requests := newCountingServerExchange(t, markets)
			// Cached as every fetch caches, so the load finds each cache counted
			ex.pairMappingsMu.Lock()
			for _, a := range tc.cached {
				ex.cacheMarketsLocked(a, &fetchedMarkets{mappings: []pairMapping{{pair: currency.NewPair(currency.ETH, currency.USDC), coin: "cached " + a.String()}}})
			}
			for _, a := range tc.empty {
				ex.cacheMarketsLocked(a, &fetchedMarkets{})
			}
			ex.pairMappingsMu.Unlock()
			for _, a := range tc.disabled {
				require.NoErrorf(t, ex.CurrencyPairs.SetAssetEnabled(a, false), "SetAssetEnabled must not error for %s", a)
			}
			for _, a := range tc.unsupported {
				ex.CurrencyPairs.Delete(a)
			}
			require.NoErrorf(t, ex.loadPairMappings(t.Context()), "loadPairMappings must not error with %s", tc.name)
			assert.Equalf(t, tc.requests, requests(), "loadPairMappings should load only the markets of the assets with none cached with %s", tc.name)
			for _, coin := range []string{"BTC", "@107"} {
				_, _, err := ex.lookupPairMappingByCoin(coin)
				assert.Equalf(t, slices.Contains(tc.loaded, coin), err == nil, "loadPairMappings should cache %s only when it loads its asset's markets with %s", coin, tc.name)
			}
		})
	}
	t.Run("spot markets failing to load", func(t *testing.T) {
		t.Parallel()
		ex, requests := newCountingServerExchange(t, map[string]string{"meta:": markets["meta:"]})
		err := ex.loadPairMappings(t.Context())
		require.ErrorIs(t, err, request.ErrBadStatus, "loadPairMappings must return the spot markets' failure")
		assert.ErrorContains(t, err, asset.Spot.String()+" markets", "loadPairMappings should name the asset whose markets failed to load")
		assert.Equal(t, map[string]int{"spotMeta:": 1}, requests(), "loadPairMappings should stop at the first asset whose markets fail to load")
	})
	t.Run("perpetual markets failing to load", func(t *testing.T) {
		t.Parallel()
		ex, _ := newCountingServerExchange(t, map[string]string{"spotMeta": markets["spotMeta"]})
		err := ex.loadPairMappings(t.Context())
		require.ErrorIs(t, err, request.ErrBadStatus, "loadPairMappings must return the perpetual markets' failure")
		assert.ErrorContains(t, err, asset.PerpetualContract.String()+" markets", "loadPairMappings should name the asset whose markets failed to load")
		_, _, err = ex.lookupPairMappingByCoin("@107")
		assert.NoError(t, err, "loadPairMappings should keep the spot markets it loaded before the failure")
	})
	t.Run("delisted perpetual markets", func(t *testing.T) {
		t.Parallel()
		ex, _ := newCountingServerExchange(t, map[string]string{
			"meta:":    `{"universe":[{"name":"BTC","szDecimals":5},{"name":"MATIC","szDecimals":1,"maxLeverage":20,"isDelisted":true}]}`,
			"spotMeta": markets["spotMeta"],
		})
		require.NoError(t, ex.loadPairMappings(t.Context()), "loadPairMappings must not error")
		_, cached := ex.lookupDelistedPairMapping(testDelistedMapping.pair, asset.PerpetualContract)
		assert.True(t, cached, "loadPairMappings should cache the delisted perpetual markets with the active ones")
	})
	// loadWhileFetching fetches a's pairs while loadPairMappings waits for its held reply, and returns the load's error
	loadWhileFetching := func(t *testing.T, ex *Exchange, a asset.Item, held, release chan struct{}) error {
		t.Helper()
		loadErr, fetchErr := raceHeldReply(t, held, release,
			func() error { return ex.loadPairMappings(t.Context()) },
			func() error {
				_, err := ex.FetchTradablePairs(t.Context(), a)
				return err
			})
		require.NoError(t, fetchErr, "FetchTradablePairs must not error")
		return loadErr
	}
	t.Run("spot markets a pair update caches while they load", func(t *testing.T) {
		t.Parallel()
		tokens := `"tokens":[{"name":"USDC","index":0},{"name":"HYPE","index":150,"szDecimals":2},{"name":"USDH","index":360,"szDecimals":2}]`
		// The held reply lacks the USDH market, as a reply sent before its listing would
		ex, held, release := newHeldReplyServerExchange(t, "spotMeta",
			`{"universe":[{"tokens":[150,0],"name":"@107","index":107}],`+tokens+`}`,
			`{"universe":[{"tokens":[150,0],"name":"@107","index":107},{"tokens":[360,0],"name":"@230","index":230}],`+tokens+`}`,
			map[string]string{"meta": markets["meta:"]})
		require.NoError(t, loadWhileFetching(t, ex, asset.Spot, held, release), "loadPairMappings must not error")
		_, _, err := ex.lookupPairMappingByCoin("@230")
		assert.NoError(t, err, "loadPairMappings should keep the spot markets a later reply cached while its own was held")
		_, _, err = ex.lookupPairMappingByCoin("BTC")
		assert.NoError(t, err, "loadPairMappings should load the perpetual markets after the spot markets")
	})
	t.Run("perpetual markets a pair update caches while they load", func(t *testing.T) {
		t.Parallel()
		// The held reply lists MATIC as active, as a reply sent before its delisting would
		ex, held, release := newHeldReplyServerExchange(t, "meta",
			`{"universe":[{"name":"BTC","szDecimals":5},{"name":"MATIC","szDecimals":1,"maxLeverage":20}]}`,
			`{"universe":[{"name":"BTC","szDecimals":5},{"name":"MATIC","szDecimals":1,"maxLeverage":20,"isDelisted":true}]}`,
			map[string]string{"spotMeta": markets["spotMeta"]})
		require.NoError(t, loadWhileFetching(t, ex, asset.PerpetualContract, held, release), "loadPairMappings must not error")
		_, active := ex.lookupPairMapping(testDelistedMapping.pair, asset.PerpetualContract)
		assert.False(t, active, "loadPairMappings should not restore a market a later reply found delisted")
		_, cached := ex.lookupDelistedPairMapping(testDelistedMapping.pair, asset.PerpetualContract)
		assert.True(t, cached, "loadPairMappings should keep the delisting a later reply cached while its own was held")
	})
	t.Run("perpetual markets a pair update delists entirely while they load", func(t *testing.T) {
		t.Parallel()
		// The later reply leaves no active market, so the markets it caches hold no active mapping
		ex, held, release := newHeldReplyServerExchange(t, "meta",
			`{"universe":[{"name":"BTC","szDecimals":5},{"name":"MATIC","szDecimals":1,"maxLeverage":20}]}`,
			`{"universe":[{"name":"BTC","szDecimals":5,"isDelisted":true},{"name":"MATIC","szDecimals":1,"maxLeverage":20,"isDelisted":true}]}`,
			map[string]string{"spotMeta": markets["spotMeta"]})
		require.NoError(t, loadWhileFetching(t, ex, asset.PerpetualContract, held, release), "loadPairMappings must not error")
		_, active := ex.lookupPairMapping(testDelistedMapping.pair, asset.PerpetualContract)
		assert.False(t, active, "loadPairMappings should not restore a market a later reply left with no active market found delisted")
		_, cached := ex.lookupDelistedPairMapping(testDelistedMapping.pair, asset.PerpetualContract)
		assert.True(t, cached, "loadPairMappings should keep every delisting a later reply cached while its own was held")
	})
	t.Run("spot markets a pair update caches while their load fails", func(t *testing.T) {
		t.Parallel()
		// The held reply fails, as a request the venue refuses would
		ex, held, release := newHeldReplyServerExchange(t, "spotMeta", "", markets["spotMeta"], map[string]string{"meta": markets["meta:"]})
		assert.NoError(t, loadWhileFetching(t, ex, asset.Spot, held, release), "loadPairMappings should not fail for spot markets a pair update cached while its own fetch failed")
		_, _, err := ex.lookupPairMappingByCoin("@107")
		assert.NoError(t, err, "loadPairMappings should keep the spot markets the pair update cached")
		_, _, err = ex.lookupPairMappingByCoin("BTC")
		assert.NoError(t, err, "loadPairMappings should go on to load the perpetual markets")
	})
	t.Run("spot markets loading while a fetch caches the perpetual contracts", func(t *testing.T) {
		t.Parallel()
		ex, held, release := newHeldReplyServerExchange(t, "spotMeta", markets["spotMeta"], markets["spotMeta"], map[string]string{"meta": markets["meta:"]})
		require.NoError(t, loadWhileFetching(t, ex, asset.PerpetualContract, held, release), "loadPairMappings must not error")
		_, _, err := ex.lookupPairMappingByCoin("@107")
		assert.NoError(t, err, "loadPairMappings should cache its spot markets when another fetch cached only the perpetual contracts")
		_, _, err = ex.lookupPairMappingByCoin("BTC")
		assert.NoError(t, err, "loadPairMappings should keep the perpetual contracts the fetch cached")
	})
	t.Run("spot markets failing to load while a fetch caches the perpetual contracts", func(t *testing.T) {
		t.Parallel()
		ex, held, release := newHeldReplyServerExchange(t, "spotMeta", "", markets["spotMeta"], map[string]string{"meta": markets["meta:"]})
		loadErr := loadWhileFetching(t, ex, asset.PerpetualContract, held, release)
		require.ErrorIs(t, loadErr, request.ErrBadStatus, "loadPairMappings must return the spot markets' failure when another fetch cached only the perpetual contracts")
		assert.ErrorContains(t, loadErr, asset.Spot.String()+" markets", "loadPairMappings should name the asset whose markets failed to load")
	})
	t.Run("spot markets a pair update empties while they load", func(t *testing.T) {
		t.Parallel()
		// The later reply lists no spot market, so the markets it caches hold no mapping at all
		ex, held, release := newHeldReplyServerExchange(t, "spotMeta", markets["spotMeta"], `{"universe":[],"tokens":[{"name":"USDC","index":0}]}`, map[string]string{"meta": markets["meta:"]})
		require.NoError(t, loadWhileFetching(t, ex, asset.Spot, held, release), "loadPairMappings must not error")
		_, _, err := ex.lookupPairMappingByCoin("@107")
		assert.ErrorIs(t, err, errCoinMappingNotFound, "loadPairMappings should not restore a spot market a later reply no longer lists")
	})
	t.Run("perpetual markets a pair update delists entirely while their load fails", func(t *testing.T) {
		t.Parallel()
		ex, held, release := newHeldReplyServerExchange(t, "meta", "",
			`{"universe":[{"name":"BTC","szDecimals":5,"isDelisted":true},{"name":"MATIC","szDecimals":1,"maxLeverage":20,"isDelisted":true}]}`,
			map[string]string{"spotMeta": markets["spotMeta"]})
		assert.NoError(t, loadWhileFetching(t, ex, asset.PerpetualContract, held, release), "loadPairMappings should not fail for perpetual markets a pair update cached while its own fetch failed, none of them active")
		_, cached := ex.lookupDelistedPairMapping(testDelistedMapping.pair, asset.PerpetualContract)
		assert.True(t, cached, "loadPairMappings should keep the delistings the pair update cached")
	})
}

func TestGetPairMappingByCoin(t *testing.T) {
	t.Parallel()
	_, _, err := e.getPairMappingByCoin(t.Context(), " ")
	require.ErrorIs(t, err, errCoinRequired, "getPairMappingByCoin must require a coin")

	mapping, a, err := e.getPairMappingByCoin(t.Context(), "@107")
	require.NoError(t, err, "getPairMappingByCoin must not error")
	assert.Equal(t, asset.Spot, a, "getPairMappingByCoin should return the coin's asset")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, testSpotMapping, mapping, "getPairMappingByCoin should return the coin's mapping")
	} else {
		assert.Equal(t, spotPair, mapping.pair, "getPairMappingByCoin should return the coin's pair")
	}

	mapping, a, err = e.getPairMappingByCoin(t.Context(), "MATIC")
	require.NoError(t, err, "getPairMappingByCoin must not error for a delisted market's coin")
	assert.Equal(t, asset.PerpetualContract, a, "getPairMappingByCoin should return a delisted market's asset")
	assert.Equal(t, testDelistedMapping.pair, mapping.pair, "getPairMappingByCoin should return a delisted market's pair")

	ex := new(Exchange)
	ex.SetDefaults()
	ex.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
	ex.setPairMappings(asset.Spot, []pairMapping{{pair: spotPair, coin: "BTC"}})
	_, _, err = ex.getPairMappingByCoin(t.Context(), "BTC")
	assert.ErrorIs(t, err, errAmbiguousCoinMapping, "getPairMappingByCoin should reject a cached ambiguous coin without fetching")
}

func TestLookupPairMappingByCoin(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	_, _, err := ex.lookupPairMappingByCoin("BTC")
	require.ErrorIs(t, err, errCoinMappingNotFound, "lookupPairMappingByCoin must report an uncached coin")
	assert.NotErrorIs(t, err, currency.ErrPairNotFound, "lookupPairMappingByCoin should not report Hyperliquid's coin as a pair its caller asked for")
	ex.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
	mapping, a, err := ex.lookupPairMappingByCoin("BTC")
	require.NoError(t, err, "lookupPairMappingByCoin must not error")
	assert.Equal(t, testPerpetualMapping, mapping, "lookupPairMappingByCoin should return the coin's mapping")
	assert.Equal(t, asset.PerpetualContract, a, "lookupPairMappingByCoin should return the coin's asset")
	ex.delistedPairMappings = []pairMapping{testDelistedMapping, {pair: perpetualPair, coin: "BTC", assetID: 9}}
	mapping, _, err = ex.lookupPairMappingByCoin("BTC")
	require.NoError(t, err, "lookupPairMappingByCoin must not error for a coin a live and a delisted market use")
	assert.Equal(t, testPerpetualMapping, mapping, "lookupPairMappingByCoin should prefer the live market to a delisted one")
	mapping, a, err = ex.lookupPairMappingByCoin("MATIC")
	require.NoError(t, err, "lookupPairMappingByCoin must not error for a delisted market's coin")
	assert.Equal(t, testDelistedMapping, mapping, "lookupPairMappingByCoin should return a delisted market's mapping")
	assert.Equal(t, asset.PerpetualContract, a, "lookupPairMappingByCoin should return a delisted market's asset")
	// Serial, as the checks that follow change the markets
	for _, coin := range []string{"btc", "matic"} {
		t.Run(coin+" in the wrong case", func(t *testing.T) {
			_, _, err := ex.lookupPairMappingByCoin(coin)
			assert.ErrorIs(t, err, errCoinMappingNotFound, "lookupPairMappingByCoin should not find a coin written in another case")
		})
	}
	ex.delistedPairMappings = append(ex.delistedPairMappings, testDelistedMapping)
	_, _, err = ex.lookupPairMappingByCoin("MATIC")
	assert.ErrorIs(t, err, errAmbiguousCoinMapping, "lookupPairMappingByCoin should reject a coin two delisted markets use")
	ex.setPairMappings(asset.Spot, []pairMapping{{pair: spotPair, coin: "BTC"}})
	_, _, err = ex.lookupPairMappingByCoin("BTC")
	assert.ErrorIs(t, err, errAmbiguousCoinMapping, "lookupPairMappingByCoin should reject a coin mapped by both assets")
	delisted := []pairMapping{
		testDelistedMapping,
		{pair: currency.NewPairWithDelimiter("FTM", "USDC", "-"), coin: "FTM", assetID: 10},
		{pair: currency.NewPairWithDelimiter("kDOGS", "USDC", "-"), coin: "kDOGS", assetID: 11},
	}
	for _, exp := range delisted {
		t.Run(exp.coin+" of three delisted markets", func(t *testing.T) {
			t.Parallel()
			mapping, _, err := (&Exchange{delistedPairMappings: delisted}).lookupPairMappingByCoin(exp.coin)
			require.NoError(t, err, "lookupPairMappingByCoin must not error for a delisted market's coin")
			assert.Equal(t, exp, mapping, "lookupPairMappingByCoin should return the coin's own mapping")
		})
	}
}

func TestFetchPairMappingByCoin(t *testing.T) {
	t.Parallel()
	cached := newUnavailableServerExchange(t)
	mappings := map[asset.Item]pairMapping{asset.PerpetualContract: testPerpetualMapping, asset.Spot: testSpotMapping}
	for a, mapping := range mappings {
		cached.setPairMappings(a, []pairMapping{mapping})
	}
	for a, mapping := range mappings {
		t.Run("a "+a.String()+" coin cached while waiting", func(t *testing.T) {
			t.Parallel()
			gotMapping, gotAsset, err := cached.fetchPairMappingByCoin(t.Context(), mapping.coin)
			require.NoError(t, err, "fetchPairMappingByCoin must not error for a coin cached while waiting")
			assert.Equal(t, mapping, gotMapping, "fetchPairMappingByCoin should return a coin cached while waiting")
			assert.Equal(t, a, gotAsset, "fetchPairMappingByCoin should return the cached coin's asset")
		})
	}

	_, _, err := new(Exchange).fetchPairMappingByCoin(t.Context(), "BTC")
	require.ErrorIs(t, err, errCoinMappingNotFound, "fetchPairMappingByCoin must report a coin when no asset is supported")

	t.Run("coins missing until a refetch is due", func(t *testing.T) {
		t.Parallel()
		var fetches atomic.Int32
		ex := newInfoAnswerExchange(t, func(body *InfoRequest) string {
			fetches.Add(1)
			var response string
			switch body.Type {
			case "perpDexs":
				response = `[null]`
			case "meta":
				response = `{"universe":[{"name":"BTC","szDecimals":5,"maxLeverage":40}]}`
			case "spotMeta":
				response = `{"universe":[{"tokens":[150,0],"name":"@107","index":107}],"tokens":[{"name":"USDC","index":0},{"name":"HYPE","index":150,"szDecimals":2}]}`
			}
			return response
		})
		mapping, a, err := ex.fetchPairMappingByCoin(t.Context(), "BTC")
		require.NoError(t, err, "fetchPairMappingByCoin must not error")
		assert.Equal(t, testPerpetualMapping, mapping, "fetchPairMappingByCoin should fetch the coin's mapping")
		assert.Equal(t, asset.PerpetualContract, a, "fetchPairMappingByCoin should return the fetched coin's asset")

		// Each refetch maps every coin, so coins missing within a minute of it wait for the next one
		fetched := fetches.Load()
		coins := []string{"MISSING", "#90700", "OTHER"}
		// The cases share ex in order, and the check that follows counts the fetches they make
		for _, coin := range coins {
			t.Run(subtestName(coin), func(t *testing.T) {
				_, _, err := ex.fetchPairMappingByCoin(t.Context(), coin)
				require.ErrorIsf(t, err, errCoinMappingNotFound, "fetchPairMappingByCoin must report missing coin %s", coin)
			})
		}
		assert.Equal(t, fetched, fetches.Load(), "fetchPairMappingByCoin should not refetch for coins missing within a minute of a refetch")
		ex.pairMappingsRefreshed = time.Now().Add(-time.Minute)
		// The cases share ex in order, and the check that follows counts the fetches they make
		for _, coin := range coins {
			t.Run(subtestName(coin)+" once a refetch is due", func(t *testing.T) {
				_, _, err := ex.fetchPairMappingByCoin(t.Context(), coin)
				require.ErrorIsf(t, err, errCoinMappingNotFound, "fetchPairMappingByCoin must report missing coin %s once a refetch is due", coin)
			})
		}
		assert.Equal(t, fetched+3, fetches.Load(), "fetchPairMappingByCoin should refetch the registry, perpetual and spot metadata once for every missing coin")
	})

	unavailable, requests := newCountingServerExchange(t, map[string]string{"spotMeta": infoUnavailable, "meta": `{"universe":[]}`})
	for attempt := range 2 {
		_, _, err = unavailable.fetchPairMappingByCoin(t.Context(), "BTC")
		assert.ErrorIs(t, err, request.ErrBadStatus, "fetchPairMappingByCoin should return a metadata failure")
		assert.Equal(t, attempt+1, requests()["spotMeta:"], "fetchPairMappingByCoin should refetch at once after a failure")
	}
	t.Run("a coin cached while waiting before Setup", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		ex.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
		mapping, a, err := ex.fetchPairMappingByCoin(t.Context(), "BTC")
		require.NoError(t, err, "fetchPairMappingByCoin must not error for a coin cached before Setup")
		assert.Equal(t, testPerpetualMapping, mapping, "fetchPairMappingByCoin should return a coin cached before Setup")
		assert.Equal(t, asset.PerpetualContract, a, "fetchPairMappingByCoin should return the asset of a coin cached before Setup")
	})
	t.Run("an ambiguous coin cached while waiting", func(t *testing.T) {
		t.Parallel()
		ex := newUnavailableServerExchange(t)
		ex.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
		ex.setPairMappings(asset.Spot, []pairMapping{{pair: spotPair, coin: "BTC"}})
		_, _, err := ex.fetchPairMappingByCoin(t.Context(), "BTC")
		assert.ErrorIs(t, err, errAmbiguousCoinMapping, "fetchPairMappingByCoin should reject an ambiguous coin without fetching")
	})
	t.Run("an exchange without spot", func(t *testing.T) {
		t.Parallel()
		ex, _ := newCountingServerExchange(t, map[string]string{"meta:": `{"universe":[{"name":"BTC","szDecimals":5,"maxLeverage":40}]}`})
		ex.CurrencyPairs.Delete(asset.Spot)
		mapping, _, err := ex.fetchPairMappingByCoin(t.Context(), "BTC")
		require.NoError(t, err, "fetchPairMappingByCoin must not error without the spot asset")
		assert.Equal(t, testPerpetualMapping, mapping, "fetchPairMappingByCoin should fetch the perpetual markets without the spot asset")
	})
}

func TestIsCachedPairMappingMiss(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	assert.False(t, ex.isCachedPairMappingMiss("pair:spot:missing"), "isCachedPairMappingMiss should report an unknown key as uncached")
	ex.pairMappingMisses = map[string]time.Time{"pair:spot:missing": time.Now().Add(time.Minute)}
	assert.True(t, ex.isCachedPairMappingMiss("pair:spot:missing"), "isCachedPairMappingMiss should report a recent miss as cached")
	ex.pairMappingMisses["pair:spot:missing"] = time.Now().Add(-time.Second)
	assert.False(t, ex.isCachedPairMappingMiss("pair:spot:missing"), "isCachedPairMappingMiss should report an expired miss as uncached")
	assert.NotContains(t, ex.pairMappingMisses, "pair:spot:missing", "isCachedPairMappingMiss should drop an expired miss")
}

func TestCachePairMappingMiss(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	expiry := time.Now().Add(pairMappingMissCacheDuration)
	ex.cachePairMappingMiss("pair:spot:missing", expiry)
	require.Contains(t, ex.pairMappingMisses, "pair:spot:missing", "cachePairMappingMiss must record the miss")
	assert.Equal(t, expiry, ex.pairMappingMisses["pair:spot:missing"], "cachePairMappingMiss should expire the miss when told")
	t.Run("a second miss", func(t *testing.T) {
		t.Parallel()
		ex.cachePairMappingMiss("pair:spot:unknown", expiry)
		assert.Contains(t, ex.pairMappingMisses, "pair:spot:missing", "cachePairMappingMiss should keep the misses recorded before")
	})
}

func TestGetPerpetualPairMappings(t *testing.T) {
	t.Parallel()
	mappings, err := e.getPerpetualPairMappings(t.Context())
	require.NoError(t, err, "getPerpetualPairMappings must not error")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, testPerpetualMappings, mappings, "getPerpetualPairMappings should return every active perpetual market")
	} else {
		assert.True(t, listsMarket(mappings, &testPerpetualMapping), "getPerpetualPairMappings should include BTC")
	}

	ex := new(Exchange)
	ex.SetDefaults()
	ex.setPairMappings(asset.PerpetualContract, []pairMapping{testBuilderMapping})
	mappings, err = ex.getPerpetualPairMappings(t.Context())
	require.NoError(t, err, "getPerpetualPairMappings must not error for cached mappings")
	assert.Equal(t, []pairMapping{testBuilderMapping}, mappings, "getPerpetualPairMappings should return cached mappings without fetching")

	_, err = newUnavailableServerExchange(t).getPerpetualPairMappings(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "getPerpetualPairMappings should return a metadata failure")
	t.Run("no perpetual market cached", func(t *testing.T) {
		t.Parallel()
		ex := newTradingServerExchange(t, nil, nil)
		ex.setPairMappings(asset.PerpetualContract, nil)
		fetched, err := ex.getPerpetualPairMappings(t.Context())
		require.NoError(t, err, "getPerpetualPairMappings must not error when no perpetual market is cached")
		assert.True(t, listsMarket(fetched, &testPerpetualMapping) && listsMarket(fetched, &testBuilderMapping), "getPerpetualPairMappings should return the markets of both DEXs it fetched")
	})
}

func TestGetPerpetualAssetContexts(t *testing.T) {
	t.Parallel()
	contexts, err := e.getPerpetualAssetContexts(t.Context(), []pairMapping{testPerpetualMapping, builderTestMarket(t, e)})
	require.NoError(t, err, "getPerpetualAssetContexts must not error")
	require.Len(t, contexts, 2, "getPerpetualAssetContexts must return a context per mapping")
	if mockTests && !e.HTTPRecording {
		exp := []PerpetualAssetContext{
			{Funding: 0.0000125, OpenInterest: 39310.43958, PreviousDayPrice: 86248, DayNotionalVolume: 1820651593.0427696705, Premium: -0.0002691175, OraclePrice: 85836.1, MarkPrice: 85810.5, MidPrice: 85812.5, ImpactPrices: []types.Number{85812, 85813}, DayBaseVolume: 21219.11844},
			{Funding: 0.00000625, OpenInterest: 7148.95, PreviousDayPrice: 30759, DayNotionalVolume: 275526916.1308999658, Premium: 0.0000645887, OraclePrice: 31120, MarkPrice: 31123, MidPrice: 31122.5, ImpactPrices: []types.Number{31121.02, 31123}, DayBaseVolume: 8893.0929},
		}
		assert.Equal(t, exp, contexts, "getPerpetualAssetContexts should return each market's context from its DEX")
	} else {
		assert.Positive(t, contexts[0].MarkPrice.Float64(), "getPerpetualAssetContexts should return BTC's mark price")
	}

	var requested []string
	ex := newInfoAnswerExchange(t, func(body *InfoRequest) string {
		requested = append(requested, body.DEX)
		response := `[{"universe":[{"name":"BTC"},{"name":"OLD","isDelisted":true}]},[{"funding":"0.0001"},{"funding":"0.0002"}]]`
		if body.DEX == "xyz" {
			response = `[{"universe":[{"name":"xyz:XYZ100"}]},[{"funding":"0.0003"}]]`
		}
		return response
	})
	contexts, err = ex.getPerpetualAssetContexts(t.Context(), []pairMapping{testPerpetualMapping, testBuilderMapping, testPerpetualMapping})
	require.NoError(t, err, "getPerpetualAssetContexts must not error for repeated DEXs")
	assert.Equal(t, []PerpetualAssetContext{{Funding: 0.0001}, {Funding: 0.0003}, {Funding: 0.0001}}, contexts, "getPerpetualAssetContexts should return each market's context")
	assert.Equal(t, []string{"", "xyz"}, requested, "getPerpetualAssetContexts should fetch each DEX once")
	_, err = ex.getPerpetualAssetContexts(t.Context(), []pairMapping{{pair: perpetualPair, coin: "OLD"}})
	assert.ErrorIs(t, err, errAssetContextNotFound, "getPerpetualAssetContexts should not return a delisted market's context")
	_, err = newUnavailableServerExchange(t).getPerpetualAssetContexts(t.Context(), []pairMapping{testPerpetualMapping})
	assert.ErrorIs(t, err, request.ErrBadStatus, "getPerpetualAssetContexts should return a context failure")
}

func TestGetListedPerpetualAssetContexts(t *testing.T) {
	t.Parallel()
	old := pairMapping{pair: currency.NewPair(currency.NewCode("OLD"), currency.USDC), coin: "OLD"}
	last := pairMapping{pair: currency.NewPair(currency.ETH, currency.USDC), coin: "ETH"}
	for _, tc := range []struct {
		name         string
		mappings     []pairMapping
		skipDelisted bool
		listed       []pairMapping
		contexts     []PerpetualAssetContext
		requests     map[string]int
		err          error
	}{
		{
			name:     "listed markets",
			mappings: []pairMapping{testBuilderMapping, last, testPerpetualMapping, testBuilderMapping},
			listed:   []pairMapping{testBuilderMapping, last, testPerpetualMapping, testBuilderMapping},
			contexts: []PerpetualAssetContext{{Funding: 0.0003}, {Funding: 0.0004}, {Funding: 0.0001}, {Funding: 0.0003}},
			requests: map[string]int{"metaAndAssetCtxs:": 1, "metaAndAssetCtxs:xyz": 1},
		},
		{
			name:         "a delisted market left out",
			mappings:     []pairMapping{testPerpetualMapping, old, testBuilderMapping},
			skipDelisted: true,
			listed:       []pairMapping{testPerpetualMapping, testBuilderMapping},
			contexts:     []PerpetualAssetContext{{Funding: 0.0001}, {Funding: 0.0003}},
			requests:     map[string]int{"metaAndAssetCtxs:": 1, "metaAndAssetCtxs:xyz": 1},
		},
		{
			name:     "a trailing delisted market refused",
			mappings: []pairMapping{testPerpetualMapping, old},
			requests: map[string]int{"metaAndAssetCtxs:": 1},
			err:      errAssetContextNotFound,
		},
		{
			name:     "a delisted market refused",
			mappings: []pairMapping{testPerpetualMapping, old, testBuilderMapping},
			requests: map[string]int{"metaAndAssetCtxs:": 1},
			err:      errAssetContextNotFound,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, requests := newCountingServerExchange(t, map[string]string{
				"metaAndAssetCtxs:":    `[{"universe":[{"name":"BTC"},{"name":"OLD","isDelisted":true},{"name":"ETH"}]},[{"funding":"0.0001"},{"funding":"0.0002"},{"funding":"0.0004"}]]`,
				"metaAndAssetCtxs:xyz": `[{"universe":[{"name":"xyz:XYZ100"}]},[{"funding":"0.0003"}]]`,
			})
			listed, contexts, err := ex.getListedPerpetualAssetContexts(t.Context(), tc.mappings, tc.skipDelisted)
			require.ErrorIs(t, err, tc.err, "getListedPerpetualAssetContexts must refuse a delisted market only when it may not leave it out")
			assert.Equal(t, tc.listed, listed, "getListedPerpetualAssetContexts should return the markets still listed")
			assert.Equal(t, tc.contexts, contexts, "getListedPerpetualAssetContexts should return each listed market's context")
			assert.Equal(t, tc.requests, requests(), "getListedPerpetualAssetContexts should fetch each DEX once")
		})
	}
	_, _, err := newUnavailableServerExchange(t).getListedPerpetualAssetContexts(t.Context(), []pairMapping{testPerpetualMapping}, true)
	assert.ErrorIs(t, err, request.ErrBadStatus, "getListedPerpetualAssetContexts should return a context failure")
}

// expMockTicker returns the ticker the mock responses' context gives the perpetual or spot test pair
func expMockTicker(exchangeName string, a asset.Item, lastUpdated time.Time) *ticker.Price {
	if a == asset.Spot {
		return &ticker.Price{
			Last:         93.1465,
			Open:         93.102,
			BaseVolume:   677650.0300000001,
			QuoteVolume:  63321924.1126599833,
			MarkPrice:    93.146,
			Pair:         spotPair.Format(dashFormat),
			ExchangeName: exchangeName,
			AssetType:    asset.Spot,
			LastUpdated:  lastUpdated,
		}
	}
	return &ticker.Price{
		Last:         85812.5,
		Open:         86248,
		BaseVolume:   21219.11844,
		QuoteVolume:  1820651593.0427696705,
		OpenInterest: 39310.43958,
		MarkPrice:    85810.5,
		IndexPrice:   85836.1,
		Pair:         perpetualPair.Format(dashFormat),
		ExchangeName: exchangeName,
		AssetType:    asset.PerpetualContract,
		LastUpdated:  lastUpdated,
	}
}

func TestUpdateTickers(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	require.ErrorIs(t, ex.UpdateTickers(t.Context(), asset.Options), asset.ErrNotSupported, "UpdateTickers must reject an unsupported asset")
	require.ErrorIs(t, new(Exchange).UpdateTickers(t.Context(), asset.Spot), asset.ErrNotSupported, "UpdateTickers must reject an asset without pair storage")
	configured := newInfoServerExchange(t, nil, nil)
	require.NoError(t, configured.SetAssetPairStore(asset.Options, currency.PairStore{AssetEnabled: true, RequestFormat: &dashFormat, ConfigFormat: &dashFormat}), "SetAssetPairStore must register the extra asset")
	setTestPairs(t, configured, asset.Options, testPerpetualMapping)
	assert.True(t, configured.SupportsAsset(asset.Options), "SupportsAsset should recognise the configured asset")
	assert.ErrorIs(t, configured.UpdateTickers(t.Context(), asset.Options), asset.ErrNotSupported, "UpdateTickers should reject a configured asset without a ticker implementation")
	testSingleAsset(t, (*Exchange).UpdateTickers)

	// The cases share ex in order, and the GetTicker checks that follow read the tickers they store
	for _, a := range ex.GetAssetTypes(false) {
		t.Run(a.String(), func(t *testing.T) {
			require.NoErrorf(t, ex.UpdateTickers(t.Context(), a), "UpdateTickers must not error for %s", a)
		})
	}
	perpetual, err := ticker.GetTicker(ex.Name, perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetTicker must not error for the perpetual ticker")
	spot, err := ticker.GetTicker(ex.Name, spotPair, asset.Spot)
	require.NoError(t, err, "GetTicker must not error for the spot ticker")
	if mockTests && !ex.HTTPRecording {
		assert.Equal(t, expMockTicker(ex.Name, asset.PerpetualContract, perpetual.LastUpdated), perpetual, "UpdateTickers should store the perpetual ticker from its context")
		assert.Equal(t, expMockTicker(ex.Name, asset.Spot, spot.LastUpdated), spot, "UpdateTickers should store the spot ticker from its context")
	} else {
		assert.Positive(t, perpetual.MarkPrice, "UpdateTickers should store the perpetual mark price")
		assert.Positive(t, spot.MarkPrice, "UpdateTickers should store the spot mark price")
	}
	assert.WithinDuration(t, time.Now(), perpetual.LastUpdated, time.Hour, "UpdateTickers should time the perpetual ticker when it is fetched")

	var requested []string
	builder := newInfoAnswerExchange(t, func(body *InfoRequest) string {
		requested = append(requested, body.DEX)
		response := `[{"universe":[{"name":"BTC"}]},[{"openInterest":"10","prevDayPx":"99","dayNtlVlm":"1000","oraclePx":"100","markPx":"101","midPx":null,"dayBaseVlm":"10"}]]`
		if body.DEX == "xyz" {
			response = `[{"universe":[{"name":"xyz:XYZ100"}]},[{"openInterest":"20","prevDayPx":"49","dayNtlVlm":"2000","oraclePx":"50","markPx":"51","midPx":"50.5","dayBaseVlm":"40"}]]`
		}
		return response
	})
	builder.Name = t.Name()
	setTestPairs(t, builder, asset.PerpetualContract, testPerpetualMapping, testBuilderMapping)
	require.NoError(t, builder.UpdateTickers(t.Context(), asset.PerpetualContract), "UpdateTickers must not error across DEXs")
	assert.Equal(t, []string{"", "xyz"}, requested, "UpdateTickers should fetch each DEX's contexts once")
	// Serial, as the cases read tickers stored under the test's name, which fixtures that follow store too
	for _, exp := range []*ticker.Price{
		{Last: 101, Open: 99, BaseVolume: 10, QuoteVolume: 1000, OpenInterest: 10, MarkPrice: 101, IndexPrice: 100, Pair: perpetualPair.Format(dashFormat), ExchangeName: builder.Name, AssetType: asset.PerpetualContract},
		{Last: 50.5, Open: 49, BaseVolume: 40, QuoteVolume: 2000, OpenInterest: 20, MarkPrice: 51, IndexPrice: 50, Pair: testBuilderPair.Format(dashFormat), ExchangeName: builder.Name, AssetType: asset.PerpetualContract},
	} {
		t.Run(exp.Pair.String(), func(t *testing.T) {
			price, err := ticker.GetTicker(builder.Name, exp.Pair, asset.PerpetualContract)
			require.NoErrorf(t, err, "GetTicker must not error for %s", exp.Pair)
			exp.LastUpdated = price.LastUpdated
			assert.Equalf(t, exp, price, "UpdateTickers should store %s, using the mark price without a mid price", exp.Pair)
		})
	}

	spotContexts := `[{"universe":[],"tokens":[]},[{"prevDayPx":"9","dayNtlVlm":"100","markPx":"10","midPx":null,"coin":"@107","dayBaseVlm":"10"},{"coin":"#10","markPx":"0.5"}]]`
	spotExchange := newInfoServerExchange(t, map[string]string{"spotMetaAndAssetCtxs": spotContexts}, nil)
	setTestPairs(t, spotExchange, asset.Spot, testSpotMapping)
	require.NoError(t, spotExchange.UpdateTickers(t.Context(), asset.Spot), "UpdateTickers must not error for spot contexts outside the universe")
	price, err := ticker.GetTicker(spotExchange.Name, spotPair, asset.Spot)
	require.NoError(t, err, "GetTicker must not error for the spot ticker")
	exp := &ticker.Price{Last: 10, Open: 9, BaseVolume: 10, QuoteVolume: 100, MarkPrice: 10, Pair: spotPair.Format(dashFormat), ExchangeName: spotExchange.Name, AssetType: asset.Spot, LastUpdated: price.LastUpdated}
	assert.Equal(t, exp, price, "UpdateTickers should match spot contexts by coin and use the mark price without a mid price")

	perpetualContexts := `[{"universe":[{"name":"BTC"}]},[{"markPx":"101"}]]`
	// Serial, so the cases run before the UpdateTickers calls that follow
	for _, tc := range []struct {
		name      string
		a         asset.Item
		responses map[string]string
		mappings  []pairMapping
		err       error
	}{
		{name: "mismatched perpetual contexts", a: asset.PerpetualContract, responses: map[string]string{"metaAndAssetCtxs": `[{"universe":[{"name":"BTC"}]},[]]`}, mappings: []pairMapping{testPerpetualMapping}, err: errUnexpectedResponseLength},
		{name: "missing perpetual context", a: asset.PerpetualContract, responses: map[string]string{"metaAndAssetCtxs": perpetualContexts}, mappings: []pairMapping{{pair: perpetualPair, coin: "ETH"}}, err: errAssetContextNotFound},
		{name: "missing spot context", a: asset.Spot, responses: map[string]string{"spotMetaAndAssetCtxs": spotContexts}, mappings: []pairMapping{{pair: spotPair, coin: "@108"}}, err: errAssetContextNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex := newInfoServerExchange(t, tc.responses, nil)
			setTestPairs(t, ex, tc.a, tc.mappings...)
			assert.ErrorIsf(t, ex.UpdateTickers(t.Context(), tc.a), tc.err, "UpdateTickers should report a %s", tc.name)
		})
	}

	// Serial, so the cases run before the UpdateTickers calls that follow
	for a, responses := range map[asset.Item]map[string]string{
		asset.PerpetualContract: {"metaAndAssetCtxs": perpetualContexts, "meta": `{"universe":[{"name":"ETH"}]}`},
		asset.Spot:              {"spotMetaAndAssetCtxs": spotContexts, "spotMeta": `{"universe":[],"tokens":[]}`},
	} {
		t.Run(a.String()+" pair without a market", func(t *testing.T) {
			ex := newInfoServerExchange(t, responses, nil)
			assert.ErrorIsf(t, ex.UpdateTickers(t.Context(), a), errPairMappingNotFound, "UpdateTickers should report a %s pair without a market", a)
		})
	}

	type testPair struct {
		base string
		mark float64
		err  error
	}
	for _, tc := range []struct {
		a               asset.Item
		responses       map[string]string
		pairs           []testPair
		contextRequests []string
	}{
		{
			a: asset.PerpetualContract,
			responses: map[string]string{
				"perpDexs":             `[null,{"name":"xyz"}]`,
				"meta:":                `{"universe":[{"name":"BTC"},{"name":"ETH"},{"name":"SOL"}]}`,
				"meta:xyz":             `{"universe":[{"name":"xyz:XYZ100"},{"name":"xyz:GOLD"}]}`,
				"metaAndAssetCtxs:":    `[{"universe":[{"name":"BTC"},{"name":"SOL"}]},[{"markPx":"101"},{"markPx":"102"}]]`,
				"metaAndAssetCtxs:xyz": infoUnavailable,
			},
			pairs: []testPair{
				{"BTC", 101, nil},
				{"UNLISTED", 0, errPairMappingNotFound},
				{"ETH", 0, errAssetContextNotFound},
				{"XYZ:XYZ100", 0, request.ErrBadStatus},
				{"XYZ:GOLD", 0, request.ErrBadStatus},
				{"MISSING", 0, errPairMappingNotFound},
				{"SOL", 102, nil},
			},
			contextRequests: []string{"metaAndAssetCtxs:", "metaAndAssetCtxs:xyz"},
		},
		{
			a: asset.Spot,
			responses: map[string]string{
				"spotMeta":             `{"universe":[{"tokens":[1,0],"name":"PURR/USDC","index":0},{"tokens":[2,0],"name":"@1","index":1},{"tokens":[150,0],"name":"@107","index":107}],"tokens":[{"name":"USDC","index":0},{"name":"PURR","index":1},{"name":"HFUN","index":2},{"name":"HYPE","index":150}]}`,
				"spotMetaAndAssetCtxs": `[{"universe":[],"tokens":[]},[{"coin":"@1","markPx":"11"},{"coin":"@107","markPx":"10"}]]`,
			},
			pairs:           []testPair{{"HFUN", 11, nil}, {"UNLISTED", 0, errPairMappingNotFound}, {"PURR", 0, errAssetContextNotFound}, {"MISSING", 0, errPairMappingNotFound}, {"HYPE", 10, nil}},
			contextRequests: []string{"spotMetaAndAssetCtxs:"},
		},
	} {
		t.Run(tc.a.String()+" pairs among ones that cannot be priced", func(t *testing.T) {
			t.Parallel()
			ex, requests := newCountingServerExchange(t, tc.responses)
			pairs := make(currency.Pairs, len(tc.pairs))
			for i := range tc.pairs {
				pairs[i] = currency.NewPair(currency.NewCode(tc.pairs[i].base), currency.USDC)
			}
			require.NoError(t, ex.UpdatePairs(pairs, tc.a, false), "UpdatePairs must not error for available pairs")
			require.NoError(t, ex.UpdatePairs(pairs, tc.a, true), "UpdatePairs must not error for enabled pairs")
			var errs interface{ Unwrap() []error }
			require.ErrorAs(t, ex.UpdateTickers(t.Context(), tc.a), &errs, "UpdateTickers must report every pair it cannot price")
			for _, contexts := range tc.contextRequests {
				assert.Equalf(t, 1, requests()[contexts], "UpdateTickers should ask for %s once, whether it fails or not", contexts)
			}
			for i, exp := range tc.pairs {
				if exp.err != nil {
					assert.Truef(t, slices.ContainsFunc(errs.Unwrap(), func(err error) bool {
						return errors.Is(err, exp.err) && strings.Contains(err.Error(), exp.base)
					}), "UpdateTickers should report why it cannot price %s", exp.base)
					continue
				}
				stored, err := ticker.GetTicker(ex.Name, pairs[i], tc.a)
				require.NoErrorf(t, err, "GetTicker must not error for %s", exp.base)
				assert.Equalf(t, exp.mark, stored.MarkPrice, "UpdateTickers should store the ticker of %s", exp.base)
			}
		})
	}

	mixed := newInfoServerExchange(t, map[string]string{"metaAndAssetCtxs": perpetualContexts}, nil)
	mixed.Name = t.Name() + " mixed"
	ethPair := currency.NewPair(currency.ETH, currency.USDC)
	setTestPairs(t, mixed, asset.PerpetualContract, testPerpetualMapping, pairMapping{pair: ethPair, coin: "ETH"})
	assert.ErrorIs(t, mixed.UpdateTickers(t.Context(), asset.PerpetualContract), errAssetContextNotFound, "UpdateTickers should report a missing context in a batch")
	price, err = ticker.GetTicker(mixed.Name, perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetTicker must not error for the batch's valid ticker")
	assert.Equal(t, 101.0, price.Last, "UpdateTickers should store the batch's valid tickers")

	// A delisted market keeps a frozen context, which is no ticker, and a listed market may reuse its name
	frozen := newInfoServerExchange(t, map[string]string{"metaAndAssetCtxs": `[{"universe":[{"name":"BTC","isDelisted":true},{"name":"ETH"},{"name":"ETH","isDelisted":true}]},[{"markPx":"80000"},{"markPx":"3000"},{"markPx":"1500"}]]`}, nil)
	frozen.Name = t.Name() + " frozen"
	setTestPairs(t, frozen, asset.PerpetualContract, testPerpetualMapping, pairMapping{pair: ethPair, coin: "ETH", assetID: 1, sizeDecimals: 4})
	assert.ErrorIs(t, frozen.UpdateTickers(t.Context(), asset.PerpetualContract), errAssetContextNotFound, "UpdateTickers should report a market delisted since the mappings were cached")
	_, err = ticker.GetTicker(frozen.Name, perpetualPair, asset.PerpetualContract)
	assert.Error(t, err, "UpdateTickers should not store a delisted market's frozen context")
	listed, err := ticker.GetTicker(frozen.Name, ethPair, asset.PerpetualContract)
	require.NoError(t, err, "GetTicker must not error for the listed market")
	assert.Equal(t, 3000.0, listed.MarkPrice, "UpdateTickers should store the listed market's context rather than a delisted market's of the same name")

	// Serial, so the cases run before the UpdateTickers call that follows
	for _, a := range []asset.Item{asset.Spot, asset.PerpetualContract} {
		t.Run(a.String()+" failures", func(t *testing.T) {
			unnamed := newInfoServerExchange(t, map[string]string{"metaAndAssetCtxs": perpetualContexts, "spotMetaAndAssetCtxs": spotContexts}, nil)
			setTestPairs(t, unnamed, asset.Spot, testSpotMapping)
			setTestPairs(t, unnamed, asset.PerpetualContract, testPerpetualMapping)
			unnamed.Name = ""
			assert.ErrorIsf(t, unnamed.UpdateTickers(t.Context(), a), common.ErrExchangeNameNotSet, "UpdateTickers should return a %s ticker processing error", a)

			failed := newUnavailableServerExchange(t)
			setTestPairs(t, failed, a, map[asset.Item]pairMapping{asset.Spot: testSpotMapping, asset.PerpetualContract: testPerpetualMapping}[a])
			assert.ErrorIsf(t, failed.UpdateTickers(t.Context(), a), request.ErrBadStatus, "UpdateTickers should return a %s context failure", a)
		})
	}

	disabled := newInfoServerExchange(t, nil, nil)
	require.NoError(t, disabled.CurrencyPairs.SetAssetEnabled(asset.Spot, false), "SetAssetEnabled must not error")
	assert.ErrorIs(t, disabled.UpdateTickers(t.Context(), asset.Spot), asset.ErrNotEnabled, "UpdateTickers should error for a disabled asset")
}

//nolint:tparallel // The subtests share ex or the test's err in order
func TestUpdateTicker(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	_, err := ex.UpdateTicker(t.Context(), spotPair, asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported, "UpdateTicker must reject an unsupported asset")
	_, err = ex.UpdateTicker(t.Context(), currency.EMPTYPAIR, asset.Spot)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "UpdateTicker must reject an empty pair")

	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for a, pair := range map[asset.Item]currency.Pair{asset.PerpetualContract: perpetualPair, asset.Spot: spotPair} {
		t.Run(a.String(), func(t *testing.T) {
			price, err := ex.UpdateTicker(t.Context(), pair.Format(dashFormat), a)
			require.NoErrorf(t, err, "UpdateTicker must not error for %s", a)
			if mockTests && !ex.HTTPRecording {
				assert.Equalf(t, expMockTicker(ex.Name, a, price.LastUpdated), price, "UpdateTicker should return the %s ticker from its context", a)
			} else {
				assert.Positivef(t, price.Last, "UpdateTicker should return the %s ticker's last price", a)
			}
		})
	}
	purr := currency.NewPair(currency.NewCode("PURR"), currency.USDC)
	price, err := ex.UpdateTicker(t.Context(), purr, asset.Spot)
	require.NoError(t, err, "UpdateTicker must not error for an available pair that is not enabled")
	if mockTests && !ex.HTTPRecording {
		exp := &ticker.Price{Last: 0.150495, Open: 0.16577, BaseVolume: 14727160, QuoteVolume: 2361343.4740200015, MarkPrice: 0.15049, Pair: purr, ExchangeName: ex.Name, AssetType: asset.Spot, LastUpdated: price.LastUpdated}
		assert.Equal(t, exp, price, "UpdateTicker should return the ticker of an available pair that is not enabled")
	} else {
		assert.Positive(t, price.MarkPrice, "UpdateTicker should return the ticker of an available pair that is not enabled")
	}
	ethPair := currency.NewPair(currency.ETH, currency.USDC)
	_, err = ex.UpdateTicker(t.Context(), currency.NewPair(currency.NewCode("NOTACOIN"), currency.USDC), asset.Spot)
	assert.ErrorIs(t, err, errPairMappingNotFound, "UpdateTicker should report a pair without a market")

	sibling := newInfoServerExchange(t, map[string]string{"metaAndAssetCtxs": `[{"universe":[{"name":"BTC"}]},[{"markPx":"101","midPx":"100.5"}]]`}, nil)
	setTestPairs(t, sibling, asset.PerpetualContract, testPerpetualMapping, pairMapping{pair: ethPair, coin: "ETH"})
	price, err = sibling.UpdateTicker(t.Context(), currency.NewBTCUSDC(), asset.PerpetualContract)
	require.NoError(t, err, "UpdateTicker must not error when another enabled pair has no context")
	exp := &ticker.Price{Last: 100.5, MarkPrice: 101, Pair: currency.NewBTCUSDC(), ExchangeName: sibling.Name, AssetType: asset.PerpetualContract, LastUpdated: price.LastUpdated}
	assert.Equal(t, exp, price, "UpdateTicker should return the requested ticker regardless of its siblings")
	_, err = sibling.UpdateTicker(t.Context(), ethPair, asset.PerpetualContract)
	assert.ErrorIs(t, err, errAssetContextNotFound, "UpdateTicker should report a perpetual pair without a context")

	spotContexts := newInfoServerExchange(t, map[string]string{"spotMetaAndAssetCtxs": `[{"universe":[],"tokens":[]},[{"coin":"@108","markPx":"10"}]]`}, nil)
	setTestPairs(t, spotContexts, asset.Spot, testSpotMapping)
	_, err = spotContexts.UpdateTicker(t.Context(), spotPair, asset.Spot)
	assert.ErrorIs(t, err, errAssetContextNotFound, "UpdateTicker should report a spot pair without a context")

	unnamed := newInfoServerExchange(t, map[string]string{"metaAndAssetCtxs": `[{"universe":[{"name":"BTC"}]},[{"markPx":"101"}]]`}, nil)
	setTestPairs(t, unnamed, asset.PerpetualContract, testPerpetualMapping)
	unnamed.Name = ""
	_, err = unnamed.UpdateTicker(t.Context(), perpetualPair, asset.PerpetualContract)
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet, "UpdateTicker should return a ticker processing error")

	// The cases assign the test's err, so they run in order
	for _, a := range []asset.Item{asset.Spot, asset.PerpetualContract} {
		t.Run(a.String()+" context failure", func(t *testing.T) {
			failed := newUnavailableServerExchange(t)
			setTestPairs(t, failed, a, map[asset.Item]pairMapping{asset.Spot: testSpotMapping, asset.PerpetualContract: testPerpetualMapping}[a])
			_, err = failed.UpdateTicker(t.Context(), map[asset.Item]currency.Pair{asset.Spot: spotPair, asset.PerpetualContract: perpetualPair}[a], a)
			assert.ErrorIsf(t, err, request.ErrBadStatus, "UpdateTicker should return a %s context failure", a)
		})
	}
}

func TestUpdateOrderbook(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	_, err := ex.UpdateOrderbook(t.Context(), perpetualPair, asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported, "UpdateOrderbook must reject an unsupported asset")

	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for _, exp := range []*orderbook.Book{
		{
			Bids:        orderbook.Levels{{Price: 85812, Amount: 0.41043, OrderCount: 4}, {Price: 85811, Amount: 1.62719, OrderCount: 7}},
			Asks:        orderbook.Levels{{Price: 85813, Amount: 4.71207, OrderCount: 19}, {Price: 85814, Amount: 0.0035, OrderCount: 1}},
			Pair:        perpetualPair,
			Asset:       asset.PerpetualContract,
			LastUpdated: time.UnixMilli(1791275808695).UTC(),
		},
		{
			Bids:        orderbook.Levels{{Price: 93.144, Amount: 12.04, OrderCount: 2}},
			Asks:        orderbook.Levels{{Price: 93.149, Amount: 48.31, OrderCount: 3}},
			Pair:        spotPair,
			Asset:       asset.Spot,
			LastUpdated: time.UnixMilli(1791275812441).UTC(),
		},
		{
			Bids:        orderbook.Levels{{Price: 31122, Amount: 0.215, OrderCount: 3}},
			Asks:        orderbook.Levels{{Price: 31123, Amount: 0.8411, OrderCount: 5}},
			Pair:        builderTestMarket(t, ex).pair,
			Asset:       asset.PerpetualContract,
			LastUpdated: time.UnixMilli(1791275813002).UTC(),
		},
	} {
		t.Run(exp.Pair.String(), func(t *testing.T) {
			book, err := ex.UpdateOrderbook(t.Context(), exp.Pair, exp.Asset)
			require.NoErrorf(t, err, "UpdateOrderbook must not error for %s %s", exp.Asset, exp.Pair)
			if mockTests && !ex.HTTPRecording {
				exp.Exchange = ex.Name
				exp.ValidateOrderbook = ex.ValidateOrderbook
				exp.RestSnapshot = true
				exp.InsertedAt = book.InsertedAt
				assert.Equalf(t, exp, book, "UpdateOrderbook should store the %s %s snapshot", exp.Asset, exp.Pair)
			} else {
				assert.NotEmptyf(t, book.Bids, "UpdateOrderbook should return %s bids", exp.Pair)
				assert.NotEmptyf(t, book.Asks, "UpdateOrderbook should return %s asks", exp.Pair)
			}
		})
	}

	invalidBook := `{"coin":"BTC","levels":[[{"px":"100","sz":"-2","n":1}],[{"px":"101","sz":"3","n":2}]],"time":1791275808695}`
	invalid := newTradingServerExchange(t, map[string]string{"l2Book": invalidBook}, nil)
	// A stored book keeps the validation setting it was first stored with, and ex already stored this test's BTC book
	invalid.Name = t.Name() + "WithoutValidation"
	_, err = invalid.UpdateOrderbook(t.Context(), perpetualPair, asset.PerpetualContract)
	assert.Error(t, err, "UpdateOrderbook should return a validation failure")
	invalid.ValidateOrderbook = false
	book, err := invalid.UpdateOrderbook(t.Context(), perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "UpdateOrderbook must not error with validation disabled")
	assert.False(t, book.ValidateOrderbook, "UpdateOrderbook should keep the exchange's validation setting")
	t.Run("an invalid book over a stored one", func(t *testing.T) {
		t.Parallel()
		invalid.ValidateOrderbook = true
		_, err := invalid.UpdateOrderbook(t.Context(), perpetualPair, asset.PerpetualContract)
		assert.Error(t, err, "UpdateOrderbook should return a validation failure rather than the book stored before")
	})

	_, err = newTradingServerExchange(t, map[string]string{"l2Book": `{"coin":"BTC","levels":[[]],"time":1791275808695}`}, nil).UpdateOrderbook(t.Context(), perpetualPair, asset.PerpetualContract)
	assert.ErrorIs(t, err, errInvalidBookLevelCount, "UpdateOrderbook should reject a book without both sides")
	failed := newUnavailableServerExchange(t)
	failed.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
	_, err = failed.UpdateOrderbook(t.Context(), perpetualPair, asset.PerpetualContract)
	assert.ErrorIs(t, err, request.ErrBadStatus, "UpdateOrderbook should return a book failure")
}

func TestConvertL2Book(t *testing.T) {
	t.Parallel()
	_, err := e.convertL2Book(&L2BookResponse{Levels: [][]L2Level{{}}}, perpetualPair, asset.PerpetualContract)
	require.ErrorIs(t, err, errInvalidBookLevelCount, "convertL2Book must reject a book without both sides")

	bids := []L2Level{{Price: 100, Size: 2, NumberOfOrders: 3}, {Price: 99, Size: 6, NumberOfOrders: 7}}
	asks := []L2Level{{Price: 101, Size: 4, NumberOfOrders: 5}, {Price: 102, Size: 8, NumberOfOrders: 9}}
	expBids := orderbook.Levels{{Price: 100, Amount: 2, OrderCount: 3}, {Price: 99, Amount: 6, OrderCount: 7}}
	expAsks := orderbook.Levels{{Price: 101, Amount: 4, OrderCount: 5}, {Price: 102, Amount: 8, OrderCount: 9}}
	for _, tc := range []struct {
		name       string
		bids, asks int
	}{
		{name: "as many bids as asks", bids: 1, asks: 1},
		{name: "more bids than asks", bids: 2, asks: 1},
		{name: "more asks than bids", bids: 1, asks: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			book, err := e.convertL2Book(&L2BookResponse{Coin: "BTC", Time: milli(1791275808695), Levels: [][]L2Level{bids[:tc.bids], asks[:tc.asks]}}, perpetualPair, asset.PerpetualContract)
			require.NoError(t, err, "convertL2Book must not error")
			exp := &orderbook.Book{
				Exchange:          e.Name,
				Pair:              perpetualPair,
				Asset:             asset.PerpetualContract,
				LastUpdated:       time.UnixMilli(1791275808695).UTC(),
				ValidateOrderbook: e.ValidateOrderbook,
				Bids:              expBids[:tc.bids],
				Asks:              expAsks[:tc.asks],
			}
			assert.Equal(t, exp, book, "convertL2Book should convert both sides of the book")
		})
	}
}

func TestConvertL2Level(t *testing.T) {
	t.Parallel()
	exp := orderbook.Level{Price: 85812, Amount: 0.41043, OrderCount: 4}
	assert.Equal(t, exp, convertL2Level(&L2Level{Price: 85812, Size: 0.41043, NumberOfOrders: 4}), "convertL2Level should convert the level's price, size and order count")
}

func TestGetRecentTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetRecentTrades(t.Context(), perpetualPair, asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetRecentTrades must reject an unsupported asset")

	trades, err := e.GetRecentTrades(t.Context(), currency.NewBTCUSDC(), asset.PerpetualContract)
	require.NoError(t, err, "GetRecentTrades must not error")
	if mockTests && !e.HTTPRecording {
		exp := []trade.Data{
			{TID: "284092582946010", Exchange: e.Name, CurrencyPair: currency.NewBTCUSDC(), AssetType: asset.PerpetualContract, Side: order.Sell, Price: 85812, Amount: 0.00347, Timestamp: time.UnixMilli(1791275814004).UTC()},
			{TID: "744489298526402", Exchange: e.Name, CurrencyPair: currency.NewBTCUSDC(), AssetType: asset.PerpetualContract, Side: order.Buy, Price: 85813, Amount: 0.01757, Timestamp: time.UnixMilli(1791275814806).UTC()},
		}
		assert.Equal(t, exp, trades, "GetRecentTrades should convert every trade in time order")
	} else {
		assert.NotEmpty(t, trades, "GetRecentTrades should return trades")
	}

	for a, mapping := range map[asset.Item]pairMapping{asset.Spot: testSpotMapping, asset.PerpetualContract: testBuilderMapping} {
		t.Run(a.String()+" market "+mapping.coin, func(t *testing.T) {
			t.Parallel()
			ex := newInfoServerExchange(t, map[string]string{"recentTrades:" + mapping.coin: `[{"coin":"` + mapping.coin + `","side":"B","px":"101","sz":"3","time":1791275814806,"tid":8}]`}, nil)
			ex.setPairMappings(a, []pairMapping{mapping})
			got, err := ex.GetRecentTrades(t.Context(), mapping.pair, a)
			require.NoError(t, err, "GetRecentTrades must ask for a market by Hyperliquid's name")
			exp := []trade.Data{{TID: "8", Exchange: ex.Name, CurrencyPair: mapping.pair, AssetType: a, Side: order.Buy, Price: 101, Amount: 3, Timestamp: time.UnixMilli(1791275814806).UTC()}}
			assert.Equal(t, exp, got, "GetRecentTrades should return the market's trades")
		})
	}

	unordered := newInfoServerExchange(t, map[string]string{"recentTrades": `[{"coin":"BTC","side":"B","px":"101","sz":"3","time":1791275814806,"tid":8},{"coin":"BTC","side":"A","px":"100","sz":"2","time":1791275814004,"tid":7}]`}, nil)
	unordered.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
	trades, err = unordered.GetRecentTrades(t.Context(), perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetRecentTrades must not error for unordered trades")
	require.Len(t, trades, 2, "GetRecentTrades must return every trade")
	assert.Equal(t, "7", trades[0].TID, "GetRecentTrades should sort trades oldest first")

	invalid := newInfoServerExchange(t, map[string]string{"recentTrades": `[{"coin":"BTC","side":"X","px":"100","sz":"2","time":1791275814004,"tid":7}]`}, nil)
	invalid.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
	_, err = invalid.GetRecentTrades(t.Context(), perpetualPair, asset.PerpetualContract)
	assert.ErrorIs(t, err, order.ErrSideIsInvalid, "GetRecentTrades should reject an invalid trade side")
	failed := newUnavailableServerExchange(t)
	failed.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
	_, err = failed.GetRecentTrades(t.Context(), perpetualPair, asset.PerpetualContract)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetRecentTrades should return a trades failure")
}

func TestConvertTrade(t *testing.T) {
	t.Parallel()
	_, err := e.convertTrade(&RecentTradeResponse{Side: "X"}, perpetualPair, asset.PerpetualContract)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "convertTrade must reject an invalid side")
	result, err := e.convertTrade(&RecentTradeResponse{Coin: "BTC", Side: "B", Price: 100, Size: 2, Time: milli(1791275814004), Hash: "0x1", TradeID: 7}, perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "convertTrade must not error")
	exp := trade.Data{TID: "7", Exchange: e.Name, CurrencyPair: perpetualPair, AssetType: asset.PerpetualContract, Side: order.Buy, Price: 100, Amount: 2, Timestamp: time.UnixMilli(1791275814004).UTC()}
	assert.Equal(t, exp, result, "convertTrade should convert the trade")
}

func TestGetHistoricCandles(t *testing.T) {
	t.Parallel()
	candleJSON := func(coin string, open, next time.Time, interval string, volume int64) string {
		return fmt.Sprintf(`{"t":%d,"T":%d,"s":%q,"i":%q,"o":"1","c":"2","h":"3","l":"0.5","v":"%d","n":4}`, open.UnixMilli(), next.UnixMilli()-1, coin, interval, volume)
	}
	t.Run("from daily candles", func(t *testing.T) {
		t.Parallel()
		// A January three to five years back, in a year that is a multiple of three, as nine-month candles count from year zero
		year := time.Now().UTC().Year()
		january := time.Date(year-year%3-3, time.January, 1, 0, 0, 0, 0, time.UTC)
		for _, tc := range []struct {
			name     string
			interval kline.Interval
			// Each candle lasts months or days
			months, days int
			candles      int
			late, early  time.Duration
		}{
			{name: "three days", interval: kline.ThreeDay, days: 3, candles: 20},
			{name: "three days with an end part way through a candle", interval: kline.ThreeDay, days: 3, candles: 20, early: 24 * time.Hour},
			{name: "one week", interval: kline.OneWeek, days: 7, candles: 10},
			{name: "one week with a start part way through a candle", interval: kline.OneWeek, days: 7, candles: 10, late: 24 * time.Hour},
			{name: "two weeks", interval: kline.TwoWeek, days: 14, candles: 5},
			{name: "32 days", interval: 32 * kline.OneDay, days: 32, candles: 2},
			{name: "60 days", interval: 60 * kline.OneDay, days: 60, candles: 2},
			{name: "one month", interval: kline.OneMonth, months: 1, candles: 12},
			{name: "three months", interval: kline.ThreeMonth, months: 3, candles: 4},
			{name: "six months", interval: kline.SixMonth, months: 6, candles: 2},
			{name: "nine months", interval: kline.NineMonth, months: 9, candles: 2},
			{name: "one year", interval: kline.OneYear, months: 12, candles: 2},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				start := january.Truncate(time.Duration(tc.days) * 24 * time.Hour)
				opens := func(candle int) time.Time { return start.AddDate(0, candle*tc.months, candle*tc.days) }
				end := opens(tc.candles)
				// Each day has a volume of its own, so that a candle with another candle's day in it shows
				var days []string
				for open := start.AddDate(0, 0, -7); open.Before(end.AddDate(0, 0, 7)); open = open.AddDate(0, 0, 1) {
					days = append(days, candleJSON("BTC", open, open.AddDate(0, 0, 1), "1d", open.Unix()))
				}
				ex := newInfoAnswerExchange(t, func(body *json.RawMessage) string {
					exp := fmt.Sprintf(`{"type":"candleSnapshot","req":{"coin":"BTC","interval":"1d","startTime":%d,"endTime":%d}}`, start.UnixMilli(), end.UnixMilli()-1)
					if !assert.JSONEq(t, exp, string(*body), "GetHistoricCandles should request the range's daily candles") {
						return ""
					}
					return "[" + strings.Join(days, ",") + "]"
				})
				ex.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
				result, err := ex.GetHistoricCandles(t.Context(), perpetualPair, asset.PerpetualContract, tc.interval, start.Add(tc.late), end.Add(-tc.early))
				require.NoError(t, err, "GetHistoricCandles must not error")
				assert.Equal(t, tc.interval, result.Interval, "GetHistoricCandles should return the requested interval")
				exp := make([]kline.Candle, tc.candles)
				for i := range exp {
					exp[i] = kline.Candle{Time: opens(i), Open: 1, High: 3, Low: 0.5, Close: 2}
					for day := opens(i); day.Before(opens(i + 1)); day = day.AddDate(0, 0, 1) {
						exp[i].Volume += float64(day.Unix())
					}
				}
				assert.Equal(t, exp, result.Candles, "GetHistoricCandles should build each candle of the range from its own days")
			})
		}
	})

	// The range has to be recent, as Hyperliquid only keeps its latest candles, so no recording could hold it for long
	end := time.Now().UTC().Truncate(time.Hour)
	start := end.Add(-6 * time.Hour)
	_, err := e.GetHistoricCandles(t.Context(), perpetualPair, asset.Options, kline.OneHour, start, end)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetHistoricCandles must reject an unsupported asset")
	_, err = e.GetHistoricCandles(t.Context(), currency.EMPTYPAIR, asset.PerpetualContract, kline.OneHour, start, end)
	require.Error(t, err, "GetHistoricCandles must reject an empty pair")
	_, err = e.GetHistoricCandles(t.Context(), perpetualPair, asset.PerpetualContract, kline.OneMin, end.Add(-maximumCandleCount*time.Minute), end)
	require.ErrorIs(t, err, kline.ErrRequestExceedsExchangeLimits, "GetHistoricCandles must reject a range beyond Hyperliquid's retention")
	t.Run("a minute older than Hyperliquid keeps", func(t *testing.T) {
		t.Parallel()
		old := time.Now().UTC().Truncate(time.Minute).Add(-maximumCandleCount * time.Minute)
		_, err := newUnavailableServerExchange(t).GetHistoricCandles(t.Context(), perpetualPair, asset.PerpetualContract, kline.OneMin, old, old.Add(time.Minute))
		assert.ErrorIs(t, err, kline.ErrRequestExceedsExchangeLimits, "GetHistoricCandles should reject an old range, however short")
	})
	// Hyperliquid sends two five-minute candles, of which a range holds the first or both
	for interval, volume := range map[kline.Interval]float64{kline.FiveMin: 10, kline.TenMin: 30} {
		for _, tc := range []struct {
			name string
			// limit is the exchange's candle limit, as declared unless a case sets another
			limit uint32
			// delay is how long a call made a second before the next candle opens waits for its answer, rate limiter included
			delay time.Duration
			// disable turns the pair off while Hyperliquid answers
			disable bool
			err     error
		}{
			{name: "that Hyperliquid keeps", delay: time.Second - time.Nanosecond},
			{name: "as the next one pushes it out", delay: time.Second, err: kline.ErrRequestExceedsExchangeLimits},
			{name: "once two more 5m candles have opened", delay: 5*time.Minute + time.Second, err: kline.ErrRequestExceedsExchangeLimits},
			{name: "as the next one pushes it out below a higher limit", limit: 2 * maximumCandleCount, delay: time.Second, err: kline.ErrRequestExceedsExchangeLimits},
			{name: "within a lower limit as the next one opens", limit: maximumCandleCount - 3, delay: time.Second},
			{name: "of a pair disabled while Hyperliquid answers", disable: true},
		} {
			t.Run(interval.Short()+" from the oldest candle "+tc.name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					// types.Time takes a timestamp of fewer than 13 digits, as in 2000, where the simulated clock starts, for another time
					sent := time.Date(2026, 10, 23, 5, 9, 59, 0, time.UTC)
					time.Sleep(time.Until(sent))
					const step = 5 * time.Minute
					oldest := sent.Truncate(step).Add(-time.Duration(min(cmp.Or(tc.limit, maximumCandleCount), maximumCandleCount-1)) * step)
					var ex *Exchange
					ex = newInfoAnswerExchange(t, func(*json.RawMessage) string {
						time.Sleep(tc.delay)
						if tc.disable {
							assert.NoError(t, ex.CurrencyPairs.DisablePair(asset.PerpetualContract, perpetualPair), "DisablePair should not error")
						}
						return "[" + candleJSON("BTC", oldest, oldest.Add(step), "5m", 10) + "," + candleJSON("BTC", oldest.Add(step), oldest.Add(2*step), "5m", 20) + "]"
					})
					ex.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
					if tc.limit != 0 {
						ex.Features.Enabled.Kline.GlobalResultLimit = uint64(tc.limit)
					}
					// A start within the oldest candle is taken for its open
					result, err := ex.GetHistoricCandles(t.Context(), perpetualPair, asset.PerpetualContract, interval, oldest.Add(time.Minute), oldest.Add(interval.Duration()))
					require.ErrorIs(t, err, tc.err, "GetHistoricCandles must refuse a range only once Hyperliquid no longer has its oldest candle")
					if tc.err == nil {
						assert.Equal(t, []kline.Candle{{Time: oldest, Open: 1, High: 3, Low: 0.5, Close: 2, Volume: volume}}, result.Candles, "GetHistoricCandles should build a candle from the oldest that Hyperliquid keeps")
					}
				})
			})
		}
	}

	expRequest := func(coin string) string {
		return fmt.Sprintf(`{"type":"candleSnapshot","req":{"coin":%q,"interval":"1h","startTime":%d,"endTime":%d}}`, coin, start.UnixMilli(), end.UnixMilli()-1)
	}
	for a, mapping := range map[asset.Item]pairMapping{asset.Spot: testSpotMapping, asset.PerpetualContract: testBuilderMapping} {
		t.Run(a.String()+" market "+mapping.coin, func(t *testing.T) {
			t.Parallel()
			ex := newInfoAnswerExchange(t, func(body *json.RawMessage) string {
				assert.JSONEq(t, expRequest(mapping.coin), string(*body), "GetHistoricCandles should ask for a market by Hyperliquid's name")
				return "[" + candleJSON(mapping.coin, start, start.Add(time.Hour), "1h", 4) + "]"
			})
			setTestPairs(t, ex, a, mapping)
			result, err := ex.GetHistoricCandles(t.Context(), mapping.pair, a, kline.OneHour, start, end)
			require.NoError(t, err, "GetHistoricCandles must not error")
			assert.Equal(t, 4.0, result.Candles[0].Volume, "GetHistoricCandles should return the market's candles")
		})
	}

	ex := e
	if mockTests {
		ex = newInfoAnswerExchange(t, func(body *json.RawMessage) string {
			switch string(*body) {
			case `{"type":"perpDexs"}`:
				return `[null]`
			case `{"type":"meta"}`:
				return `{"universe":[{"name":"BTC","szDecimals":5,"maxLeverage":40}]}`
			}
			if !assert.JSONEq(t, expRequest("BTC"), string(*body), "GetHistoricCandles should request the range's candles") {
				return ""
			}
			const candle = `{"t":%d,"T":%d,"s":"BTC","i":"1h","o":"%s","c":"%s","h":"%s","l":"%s","v":"%s","n":%d}`
			second := start.Add(time.Hour).UnixMilli()
			return fmt.Sprintf("["+candle+","+candle+"]",
				start.UnixMilli(), second-1, "85641.0", "85513.0", "85739.0", "85433.0", "526.02537", 7830,
				second, second+time.Hour.Milliseconds()-1, "85513.0", "85690.0", "85702.0", "85390.0", "611.8724", 8104)
		})
	}
	result, err := ex.GetHistoricCandles(t.Context(), perpetualPair, asset.PerpetualContract, kline.OneHour, start, end)
	require.NoError(t, err, "GetHistoricCandles must not error")
	assert.Equal(t, kline.OneHour, result.Interval, "GetHistoricCandles should return the requested interval")
	if mockTests {
		exp := []kline.Candle{
			{Time: start, Open: 85641, High: 85739, Low: 85433, Close: 85513, Volume: 526.02537},
			{Time: start.Add(time.Hour), Open: 85513, High: 85702, Low: 85390, Close: 85690, Volume: 611.8724},
		}
		for hour := 2; hour < 6; hour++ {
			exp = append(exp, kline.Candle{Time: start.Add(time.Duration(hour) * time.Hour)})
		}
		assert.Equal(t, exp, result.Candles, "GetHistoricCandles should convert every candle and pad the range's missing hours")
	} else {
		assert.NotEmpty(t, result.Candles, "GetHistoricCandles should return candles")
	}

	ex = newInfoServerExchange(t, map[string]string{"candleSnapshot": `[]`, "meta": `{"universe":[]}`}, nil)
	ex.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
	_, err = ex.GetHistoricCandles(t.Context(), perpetualPair, asset.PerpetualContract, kline.OneHour, start, end)
	assert.ErrorIs(t, err, kline.ErrNoTimeSeriesDataToConvert, "GetHistoricCandles should report an empty response")
	ex.setPairMappings(asset.PerpetualContract, nil)
	_, err = ex.GetHistoricCandles(t.Context(), perpetualPair, asset.PerpetualContract, kline.OneHour, start, end)
	assert.ErrorIs(t, err, errPairMappingNotFound, "GetHistoricCandles should report a pair without a market")
	failed := newUnavailableServerExchange(t)
	failed.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
	_, err = failed.GetHistoricCandles(t.Context(), perpetualPair, asset.PerpetualContract, kline.OneHour, start, end)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetHistoricCandles should return a candle failure")
}

func TestConvertCandle(t *testing.T) {
	t.Parallel()
	exp := kline.Candle{Time: time.UnixMilli(1791252000000).UTC(), Open: 1, High: 4, Low: 0.5, Close: 2, Volume: 3}
	assert.Equal(t, exp, convertCandle(&CandleResponse{OpenTime: milli(1791252000000), CloseTime: milli(1791255599999), Open: 1, Close: 2, High: 4, Low: 0.5, Volume: 3, NumberOfTrades: 5}), "convertCandle should convert the candle")
}

func TestGetHistoricTrades(t *testing.T) {
	t.Parallel()
	_, err := new(Exchange).GetHistoricTrades(t.Context(), spotPair, asset.Spot, time.Time{}, time.Time{})
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetHistoricTrades should not be supported")
}

func TestGetHistoricCandlesExtended(t *testing.T) {
	t.Parallel()
	_, err := new(Exchange).GetHistoricCandlesExtended(t.Context(), spotPair, asset.Spot, kline.OneMin, time.Time{}, time.Time{})
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetHistoricCandlesExtended should not be supported")
}

//nolint:tparallel // The subtests share e in order
func TestGetServerTime(t *testing.T) {
	t.Parallel()
	_, err := newUnavailableServerExchange(t).GetServerTime(t.Context(), asset.Spot)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetServerTime should return the exchange status failure")

	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, a := range []asset.Item{asset.Spot, asset.PerpetualContract} {
		t.Run(a.String(), func(t *testing.T) {
			result, err := e.GetServerTime(t.Context(), a)
			require.NoErrorf(t, err, "GetServerTime must not error for %s", a)
			if mockTests && !e.HTTPRecording {
				assert.Equalf(t, time.UnixMilli(1791592715097).UTC(), result, "GetServerTime should return the exchange status time for %s", a)
			} else {
				assert.WithinDurationf(t, time.Now(), result, time.Minute, "GetServerTime should return the current time for %s", a)
			}
		})
	}
}

func TestGetDepositAddress(t *testing.T) {
	t.Parallel()
	_, err := new(Exchange).GetDepositAddress(t.Context(), currency.USDC, "", "")
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetDepositAddress should not be supported")
}

func TestWithdrawFiatFunds(t *testing.T) {
	t.Parallel()
	_, err := new(Exchange).WithdrawFiatFunds(t.Context(), nil)
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "WithdrawFiatFunds should not be supported")
}

func TestWithdrawFiatFundsToInternationalBank(t *testing.T) {
	t.Parallel()
	_, err := new(Exchange).WithdrawFiatFundsToInternationalBank(t.Context(), nil)
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "WithdrawFiatFundsToInternationalBank should not be supported")
}

func TestGetFuturesContractDetails(t *testing.T) {
	t.Parallel()
	_, err := new(Exchange).GetFuturesContractDetails(t.Context(), asset.PerpetualContract)
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetFuturesContractDetails should not be supported")
}

func TestGetCurrencyTradeURL(t *testing.T) {
	t.Parallel()
	_, err := new(Exchange).GetCurrencyTradeURL(t.Context(), asset.Spot, spotPair)
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetCurrencyTradeURL should not be supported")
}

func TestUpdateOrderExecutionLimits(t *testing.T) {
	t.Parallel()
	assert.ErrorIs(t, new(Exchange).UpdateOrderExecutionLimits(t.Context(), asset.Spot), common.ErrNotYetImplemented, "UpdateOrderExecutionLimits should not be implemented")
}

func TestUpdateAccountBalances(t *testing.T) {
	t.Parallel()
	unconfigured := new(Exchange)
	unconfigured.SetDefaults()
	_, err := unconfigured.UpdateAccountBalances(t.Context(), asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported, "UpdateAccountBalances must reject an unsupported asset before checking credentials")
	_, err = unconfigured.UpdateAccountBalances(t.Context(), asset.Spot)
	require.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "UpdateAccountBalances must require an account address")

	// Serial, so the cases run before the UpdateAccountBalances calls that follow
	for _, mode := range []AccountAbstraction{AccountAbstractionUnifiedAccount, AccountAbstractionPortfolioMargin} {
		t.Run(subtestName(string(mode)), func(t *testing.T) {
			responses := map[string]string{
				"spotClearinghouseState": `{"balances":[{"coin":"USDC","token":0,"total":"30","hold":"4"},{"coin":"HYPE","token":150,"total":"5","hold":"1"}]}`,
				"userAbstraction":        `"` + string(mode) + `"`,
				"perpDexs":               `[null,{"name":"xyz"}]`,
			}
			ex := newInfoServerExchange(t, responses, nil)
			stale := accounts.NewSubAccount(asset.PerpetualContract, testAccountAddress)
			stale.Balances.Set(currency.USDC, accounts.Balance{Total: 30})
			staleBuilder := accounts.NewSubAccount(asset.PerpetualContract, testAccountAddress+":xyz")
			staleBuilder.Balances.Set(currency.HYPE, accounts.Balance{Total: 5})
			require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{stale, staleBuilder}, true), "Save must not error")
			_, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
			require.NoErrorf(t, err, "UpdateAccountBalances must not error for %s spot balances", mode)
			result, err := ex.UpdateAccountBalances(t.Context(), asset.PerpetualContract)
			require.NoErrorf(t, err, "UpdateAccountBalances must not error for %s perpetual balances", mode)
			exp := accounts.SubAccounts{
				accounts.NewSubAccount(asset.PerpetualContract, testAccountAddress),
				accounts.NewSubAccount(asset.PerpetualContract, testAccountAddress+":xyz"),
			}
			assert.Equalf(t, exp, result, "UpdateAccountBalances should clear every DEX's separate balance for %s, which holds them in spot", mode)
			balances, err := ex.Accounts.CurrencyBalances(nil, asset.All)
			require.NoError(t, err, "CurrencyBalances must not error")
			assert.Equalf(t, 30.0, balances[currency.USDC].Total, "UpdateAccountBalances should count %s USDC once", mode)
			assert.Equalf(t, 5.0, balances[currency.HYPE].Total, "UpdateAccountBalances should count %s HYPE once", mode)

			// With spot disabled the engine refreshes perpetual balances only, which must then refresh the spot balance
			perpetualOnly := newInfoServerExchange(t, map[string]string{
				"spotClearinghouseState": `{"balances":[{"coin":"USDC","token":0,"total":"30","hold":"35"},{"coin":"HYPE","token":150,"total":"5","hold":"1"}]}`,
				"userAbstraction":        responses["userAbstraction"],
				"perpDexs":               `[null]`,
			}, nil)
			require.NoError(t, perpetualOnly.CurrencyPairs.SetAssetEnabled(asset.Spot, false), "SetAssetEnabled must not error")
			result, err = perpetualOnly.UpdateAccountBalances(t.Context(), asset.PerpetualContract)
			require.NoErrorf(t, err, "UpdateAccountBalances must not error for %s perpetual balances with spot disabled", mode)
			assert.Equalf(t, accounts.SubAccounts{accounts.NewSubAccount(asset.PerpetualContract, testAccountAddress)}, result, "UpdateAccountBalances should return %s's DEX subaccount empty with spot disabled", mode)
			balances, err = perpetualOnly.Accounts.CurrencyBalances(nil, asset.All)
			require.NoError(t, err, "CurrencyBalances must not error")
			assert.Equalf(t, 30.0, balances[currency.USDC].Total, "UpdateAccountBalances should refresh %s USDC with spot disabled", mode)
			assert.Equalf(t, 30.0, balances[currency.USDC].Hold, "UpdateAccountBalances should hold no more than %s's USDC total with spot disabled", mode)
			assert.Zerof(t, balances[currency.USDC].Free, "UpdateAccountBalances should leave %s's USDC fully held with spot disabled", mode)
			assert.Equalf(t, 5.0, balances[currency.HYPE].Total, "UpdateAccountBalances should refresh %s HYPE with spot disabled", mode)
			observer := &balanceObserver{Exchange: newInfoServerExchange(t, responses, nil)}
			observer.Accounts = accounts.MustNewAccounts(observer)
			require.NoError(t, observer.CurrencyPairs.SetAssetEnabled(asset.Spot, false), "SetAssetEnabled must not error")
			require.NoError(t, observer.Accounts.Save(t.Context(), accounts.SubAccounts{stale, staleBuilder}, true), "Save must not error")
			observer.usdcTotals = nil
			_, err = observer.UpdateAccountBalances(t.Context(), asset.PerpetualContract)
			require.NoErrorf(t, err, "UpdateAccountBalances must not error for %s perpetual balances with stale DEX balances", mode)
			require.NotEmpty(t, observer.usdcTotals, "UpdateAccountBalances must save balances")
			for _, total := range observer.usdcTotals {
				assert.Equalf(t, 30.0, total, "UpdateAccountBalances should store %s's refreshed USDC and clear the stale DEX balances in one Save, so no reader sees the USDC counted twice or not at all", mode)
			}
			balances, err = observer.Accounts.CurrencyBalances(nil, asset.All)
			require.NoError(t, err, "CurrencyBalances must not error")
			assert.Equalf(t, 30.0, balances[currency.USDC].Total, "UpdateAccountBalances should clear %s's stale default DEX balance with spot disabled", mode)
			assert.Equalf(t, 5.0, balances[currency.HYPE].Total, "UpdateAccountBalances should clear %s's stale builder DEX balance with spot disabled", mode)
			delete(responses, "spotClearinghouseState")
			spotFailure := newInfoServerExchange(t, responses, nil)
			require.NoError(t, spotFailure.CurrencyPairs.SetAssetEnabled(asset.Spot, false), "SetAssetEnabled must not error")
			stored := accounts.NewSubAccount(asset.Spot, testAccountAddress)
			stored.Balances.Set(currency.USDC, accounts.Balance{Total: 30, Free: 30})
			require.NoError(t, spotFailure.Accounts.Save(t.Context(), accounts.SubAccounts{stored}, true), "Save must not error")
			_, err = spotFailure.UpdateAccountBalances(t.Context(), asset.PerpetualContract)
			assert.ErrorIsf(t, err, request.ErrBadStatus, "UpdateAccountBalances should return %s's failed spot refresh with spot disabled", mode)
			balances, err = spotFailure.Accounts.CurrencyBalances(nil, asset.All)
			require.NoError(t, err, "CurrencyBalances must not error")
			assert.Equalf(t, 30.0, balances[currency.USDC].Total, "UpdateAccountBalances should keep %s's stored balance when the spot refresh fails", mode)
			// With spot enabled the engine refreshes spot itself, so this server, which fails a spot request, must get none
			_, err = newInfoServerExchange(t, responses, nil).UpdateAccountBalances(t.Context(), asset.PerpetualContract)
			assert.NoErrorf(t, err, "UpdateAccountBalances should not request %s's spot balance with spot enabled", mode)
		})
	}

	// The engine refreshes only the enabled assets, so with spot disabled a balance stored under spot while the account
	// shared one is cleared once it holds separate balances, in the same Save as those. Serial, so the cases run before
	// the UpdateAccountBalances calls that follow
	for _, mode := range []AccountAbstraction{AccountAbstractionDefault, AccountAbstractionDisabled, AccountAbstractionDEXAbstraction} {
		t.Run(subtestName(string(mode)), func(t *testing.T) {
			responses := map[string]string{
				"userAbstraction":    `"` + string(mode) + `"`,
				"spotMeta":           `{"tokens":[{"name":"USDC","index":0}]}`,
				"allPerpMetas":       `[{"universe":[],"collateralToken":0}]`,
				"meta":               `{"universe":[],"collateralToken":0}`,
				"clearinghouseState": `{"marginSummary":{"accountValue":"30","totalMarginUsed":"0"},"withdrawable":"30"}`,
			}
			shared := accounts.NewSubAccount(asset.Spot, testAccountAddress)
			shared.Balances.Set(currency.USDC, accounts.Balance{Total: 30, Free: 30})
			observer := &balanceObserver{Exchange: newInfoServerExchange(t, responses, nil)}
			observer.Accounts = accounts.MustNewAccounts(observer)
			require.NoError(t, observer.CurrencyPairs.SetAssetEnabled(asset.Spot, false), "SetAssetEnabled must not error")
			require.NoError(t, observer.Accounts.Save(t.Context(), accounts.SubAccounts{shared}, true), "Save must not error")
			observer.usdcTotals = nil
			result, err := observer.UpdateAccountBalances(t.Context(), asset.PerpetualContract)
			require.NoErrorf(t, err, "UpdateAccountBalances must not error for %s perpetual balances with spot disabled", mode)
			clearBalanceTimes(t, result)
			expDEX := accounts.NewSubAccount(asset.PerpetualContract, testAccountAddress)
			expDEX.Balances.Set(currency.USDC, accounts.Balance{Total: 30, Free: 30})
			assert.Equalf(t, accounts.SubAccounts{expDEX}, result, "UpdateAccountBalances should return only %s's DEX balances", mode)
			require.NotEmpty(t, observer.usdcTotals, "UpdateAccountBalances must save balances")
			for _, total := range observer.usdcTotals {
				assert.Equalf(t, 30.0, total, "UpdateAccountBalances should store %s's DEX balance and clear the shared spot balance in one Save, so no reader sees the USDC counted twice or not at all", mode)
			}
			balances, err := observer.Accounts.CurrencyBalances(nil, asset.All)
			require.NoError(t, err, "CurrencyBalances must not error")
			assert.Equalf(t, 30.0, balances[currency.USDC].Total, "UpdateAccountBalances should clear the shared balance kept under spot once %s holds separate balances", mode)

			// With spot enabled the engine refreshes spot itself, so the perpetual refresh leaves stored spot balances unchanged
			enabled := newInfoServerExchange(t, responses, nil)
			require.NoError(t, enabled.Accounts.Save(t.Context(), accounts.SubAccounts{shared}, true), "Save must not error")
			_, err = enabled.UpdateAccountBalances(t.Context(), asset.PerpetualContract)
			require.NoErrorf(t, err, "UpdateAccountBalances must not error for %s perpetual balances with spot enabled", mode)
			balances, err = enabled.Accounts.CurrencyBalances(nil, asset.All)
			require.NoError(t, err, "CurrencyBalances must not error")
			assert.Equalf(t, 60.0, balances[currency.USDC].Total, "UpdateAccountBalances should keep %s's spot balance with spot enabled", mode)
		})
	}

	// Portfolio margin balances shaped as live ones, with negative holds and spot holds
	portfolio := newInfoServerExchange(t, map[string]string{
		"spotClearinghouseState": `{"balances":[` +
			`{"coin":"USDC","token":0,"total":"1784747.5","hold":"-3204581.75","entryNtl":"0.0","spotHold":"585798.25"},` +
			`{"coin":"HYPE","token":150,"total":"13.75","hold":"9.25","entryNtl":"0.0"},` +
			`{"coin":"USDT0","token":268,"total":"0.0","hold":"-659983.25","entryNtl":"0.0","spotHold":"0.0"},` +
			`{"coin":"USDH","token":360,"total":"10449.5","hold":"10178.25","entryNtl":"0.0","spotHold":"10449.5"}]}`,
	}, nil)
	portfolioBalances, err := portfolio.UpdateAccountBalances(t.Context(), asset.Spot)
	require.NoError(t, err, "UpdateAccountBalances must not error for portfolio margin spot balances")
	clearBalanceTimes(t, portfolioBalances)
	expPortfolio := accounts.NewSubAccount(asset.Spot, testAccountAddress)
	expPortfolio.Balances.Set(currency.USDC, accounts.Balance{Total: 1784747.5, Hold: 585798.25, Free: 1198949.25})
	expPortfolio.Balances.Set(currency.HYPE, accounts.Balance{Total: 13.75, Hold: 9.25, Free: 4.5})
	expPortfolio.Balances.Set(currency.NewCode("USDT0"), accounts.Balance{})
	expPortfolio.Balances.Set(currency.NewCode("USDH"), accounts.Balance{Total: 10449.5, Hold: 10449.5})
	assert.Equal(t, accounts.SubAccounts{expPortfolio}, portfolioBalances, "UpdateAccountBalances should hold the larger of each balance's hold and spot hold, keeping the free amount within the total")

	builder := newInfoServerExchange(t, map[string]string{
		"userAbstraction":        `"default"`,
		"perpDexs":               `[null,{"name":"xyz"}]`,
		"spotMeta":               `{"tokens":[{"name":"USDC","index":0},{"name":"HYPE","index":150}]}`,
		"allPerpMetas":           `[{"universe":[],"collateralToken":0}]`,
		"meta:":                  `{"universe":[],"collateralToken":0}`,
		"meta:xyz":               `{"universe":[],"collateralToken":150}`,
		"clearinghouseState:":    `{"marginSummary":{"accountValue":"20","totalMarginUsed":"3"},"withdrawable":"16"}`,
		"clearinghouseState:xyz": `{"marginSummary":{"accountValue":"7","totalMarginUsed":"2"},"withdrawable":"4"}`,
	}, nil)
	result, err := builder.UpdateAccountBalances(t.Context(), asset.PerpetualContract)
	require.NoError(t, err, "UpdateAccountBalances must not error for a builder DEX with spot collateral")
	clearBalanceTimes(t, result)
	defaultDEX := accounts.NewSubAccount(asset.PerpetualContract, testAccountAddress)
	defaultDEX.Balances.Set(currency.USDC, accounts.Balance{Total: 20, Hold: 3, Free: 16})
	builderDEX := accounts.NewSubAccount(asset.PerpetualContract, testAccountAddress+":xyz")
	builderDEX.Balances.Set(currency.HYPE, accounts.Balance{Total: 7, Hold: 2, Free: 4})
	assert.Equal(t, accounts.SubAccounts{defaultDEX, builderDEX}, result, "UpdateAccountBalances should hold each DEX's collateral in its own subaccount")

	underMargined := newInfoServerExchange(t, map[string]string{
		"userAbstraction":     `"default"`,
		"perpDexs":            `[null]`,
		"spotMeta":            `{"tokens":[{"name":"USDC","index":0}]}`,
		"allPerpMetas":        `[{"universe":[],"collateralToken":0}]`,
		"meta:":               `{"universe":[],"collateralToken":0}`,
		"clearinghouseState:": `{"marginSummary":{"accountValue":"81600.834161","totalMarginUsed":"81606.117731"},"withdrawable":"0.0"}`,
	}, nil)
	result, err = underMargined.UpdateAccountBalances(t.Context(), asset.PerpetualContract)
	require.NoError(t, err, "UpdateAccountBalances must not error for an account using more margin than it is worth")
	clearBalanceTimes(t, result)
	capped := accounts.NewSubAccount(asset.PerpetualContract, testAccountAddress)
	capped.Balances.Set(currency.USDC, accounts.Balance{Total: 81600.834161, Hold: 81600.834161})
	assert.Equal(t, accounts.SubAccounts{capped}, result, "UpdateAccountBalances should hold no more than an account is worth")

	const (
		defaultMeta = `{"universe":[{"name":"BTC"},{"name":"ETH"}],"collateralToken":0}`
		builderMeta = `{"universe":[{"name":"xyz:XYZ100"},{"name":"xyz:TSLA"}],"collateralToken":150}`
		otherMeta   = `{"universe":[{"name":"flx:TSLA"}],"collateralToken":360}`
	)
	for _, tc := range []struct {
		name, bulk, failureKey, fallbackBody string
		fallbacks                            []string
		err                                  error
	}{
		{name: "ordered", bulk: `[` + defaultMeta + `,` + builderMeta + `,` + otherMeta + `]`},
		{name: "reordered", bulk: `[` + otherMeta + `,` + defaultMeta + `,` + builderMeta + `]`},
		{name: "unrelated extra", bulk: `[{"universe":[{"name":"unknown:X"}],"collateralToken":999},` + otherMeta + `,` + defaultMeta + `,` + builderMeta + `]`},
		{name: "missing default", bulk: `[` + builderMeta + `,` + otherMeta + `]`, fallbacks: []string{""}},
		{name: "missing builder", bulk: `[` + defaultMeta + `,` + otherMeta + `]`, fallbacks: []string{"xyz"}},
		{name: "empty default", bulk: `[{"universe":[],"collateralToken":999},` + builderMeta + `,` + otherMeta + `]`, fallbacks: []string{""}},
		{name: "empty builder", bulk: `[` + defaultMeta + `,{"universe":[],"collateralToken":999},` + otherMeta + `]`, fallbacks: []string{"xyz"}},
		{name: "duplicate default", bulk: `[` + defaultMeta + `,` + defaultMeta + `,` + builderMeta + `,` + otherMeta + `]`, fallbacks: []string{""}},
		{name: "duplicate builder", bulk: `[` + defaultMeta + `,` + builderMeta + `,` + builderMeta + `,` + otherMeta + `]`, fallbacks: []string{"xyz"}},
		{name: "mixed builder prefixes", bulk: `[` + defaultMeta + `,{"universe":[{"name":"xyz:X"},{"name":"flx:Y"}],"collateralToken":999},` + otherMeta + `]`, fallbacks: []string{"xyz", "flx"}},
		{name: "mixed default and builder", bulk: `[{"universe":[{"name":"BTC"},{"name":"xyz:Y"}],"collateralToken":999},` + builderMeta + `,` + otherMeta + `]`, fallbacks: []string{"", "xyz"}},
		{name: "bulk network failure", failureKey: "allPerpMetas", err: request.ErrBadStatus},
		{name: "bulk empty response", bulk: `[]`, err: common.ErrNoResponse},
		{name: "fallback network failure", bulk: `[` + defaultMeta + `,` + otherMeta + `]`, failureKey: "meta:xyz", fallbacks: []string{"xyz"}, err: request.ErrBadStatus},
		{name: "fallback empty response", bulk: `[` + defaultMeta + `,` + otherMeta + `]`, fallbackBody: `null`, fallbacks: []string{"xyz"}, err: common.ErrNoResponse},
		{name: "fallback collateral mismatch", bulk: `[` + defaultMeta + `,` + otherMeta + `]`, fallbackBody: `{"collateralToken":999}`, fallbacks: []string{"xyz"}, err: errSpotTokenNotFound},
		{name: "bulk collateral mismatch", bulk: `[` + defaultMeta + `,{"universe":[{"name":"xyz:X"}],"collateralToken":999},` + otherMeta + `]`, err: errSpotTokenNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			responses := map[string]string{
				"userAbstraction":        `"default"`,
				"perpDexs":               `[null,{"name":"xyz"},{"name":"flx"}]`,
				"spotMeta":               `{"tokens":[{"name":"USDC","index":0},{"name":"HYPE","index":150},{"name":"USDH","index":360}]}`,
				"allPerpMetas":           tc.bulk,
				"meta:":                  `{"universe":[],"collateralToken":0}`,
				"meta:xyz":               `{"universe":[],"collateralToken":150}`,
				"meta:flx":               `{"universe":[],"collateralToken":360}`,
				"clearinghouseState:":    `{"marginSummary":{"accountValue":"20","totalMarginUsed":"3"},"withdrawable":"16"}`,
				"clearinghouseState:xyz": `{"marginSummary":{"accountValue":"7","totalMarginUsed":"2"},"withdrawable":"4"}`,
				"clearinghouseState:flx": `{"marginSummary":{"accountValue":"9","totalMarginUsed":"1"},"withdrawable":"8"}`,
			}
			if tc.fallbackBody != "" {
				responses["meta:xyz"] = tc.fallbackBody
			}
			var mu sync.Mutex
			calls := make(map[string]int)
			ex := newInfoAnswerExchange(t, func(body *InfoRequest) string {
				key := body.Type
				if key == "meta" || key == "clearinghouseState" {
					key += ":" + body.DEX
				}
				mu.Lock()
				calls[key]++
				mu.Unlock()
				if key == tc.failureKey {
					return infoUnavailable
				}
				assert.Contains(t, responses, key, "UpdateAccountBalances should request only expected info")
				return responses[key]
			})
			sharedtestvalues.SetTestCredentials(ex, signingCredentials())
			result, err := ex.UpdateAccountBalances(t.Context(), asset.PerpetualContract)
			require.ErrorIs(t, err, tc.err, "UpdateAccountBalances must propagate metadata errors")
			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, 1, calls["allPerpMetas"], "UpdateAccountBalances should request bulk metadata once")
			// The cases read calls while this subtest holds mu, so they run in order inside it
			for _, dex := range []string{"", "xyz", "flx"} {
				t.Run(subtestName(dex), func(t *testing.T) {
					expectedCalls := 0
					if slices.Contains(tc.fallbacks, dex) {
						expectedCalls = 1
					}
					assert.Equalf(t, expectedCalls, calls["meta:"+dex], "UpdateAccountBalances should fall back only for unidentified DEX %q", dex)
				})
			}
			if tc.err != nil {
				assert.Nil(t, result, "UpdateAccountBalances should return no partial balances")
				assert.Zero(t, calls["clearinghouseState:flx"], "UpdateAccountBalances should stop fetching after a metadata failure")
				return
			}
			clearBalanceTimes(t, result)
			other := accounts.NewSubAccount(asset.PerpetualContract, testAccountAddress+":flx")
			other.Balances.Set(currency.NewCode("USDH"), accounts.Balance{Total: 9, Hold: 1, Free: 8})
			assert.Equal(t, accounts.SubAccounts{defaultDEX, builderDEX, other}, result, "UpdateAccountBalances should attribute collateral by DEX irrespective of metadata order")
			expectedCalls := map[string]int{"userAbstraction": 1, "perpDexs": 1, "spotMeta": 1, "allPerpMetas": 1, "clearinghouseState:": 1, "clearinghouseState:xyz": 1, "clearinghouseState:flx": 1}
			for _, dex := range tc.fallbacks {
				expectedCalls["meta:"+dex] = 1
			}
			assert.Equal(t, expectedCalls, calls, "UpdateAccountBalances should use seven requests instead of nine when bulk metadata identifies all three DEXs")
		})
	}

	// Serial, so the cases run before the UpdateAccountBalances calls that follow
	for _, tc := range []struct {
		name      string
		responses map[string]string
		err       error
	}{
		{name: "abstraction failure", responses: map[string]string{"userAbstraction": `"unknown"`}, err: errAccountAbstractionInvalid},
		{name: "registry failure", responses: map[string]string{"userAbstraction": `"default"`, "perpDexs": `{`}},
		{name: "registry failure beside readable metadata", responses: map[string]string{"userAbstraction": `"default"`, "perpDexs": `{`, "spotMeta": `{"tokens":[{"name":"USDC","index":0}]}`, "allPerpMetas": `[{"universe":[{"name":"BTC"}],"collateralToken":0}]`}},
		{name: "spot metadata failure", responses: map[string]string{"userAbstraction": `"default"`, "spotMeta": `{`}},
		{name: "duplicate token index", responses: map[string]string{"userAbstraction": `"default"`, "spotMeta": `{"tokens":[{"name":"USDC","index":0},{"name":"HYPE","index":0}]}`}, err: errMalformedResponse},
		{name: "metadata failure", responses: map[string]string{"userAbstraction": `"default"`, "spotMeta": `{"tokens":[{"name":"USDC","index":0}]}`, "allPerpMetas": `{`}},
		{name: "missing collateral token", responses: map[string]string{"userAbstraction": `"default"`, "spotMeta": `{"tokens":[{"name":"USDC","index":0}]}`, "allPerpMetas": `[{"universe":[{"name":"BTC"}],"collateralToken":150}]`}, err: errSpotTokenNotFound},
		{name: "clearinghouse failure", responses: map[string]string{"userAbstraction": `"default"`, "spotMeta": `{"tokens":[{"name":"USDC","index":0}]}`, "allPerpMetas": `[{"universe":[{"name":"BTC"}],"collateralToken":0}]`, "clearinghouseState": `{`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := newInfoServerExchange(t, tc.responses, nil).UpdateAccountBalances(t.Context(), asset.PerpetualContract)
			if tc.err == nil {
				assert.Errorf(t, err, "UpdateAccountBalances should return a %s", tc.name)
				return
			}
			assert.ErrorIsf(t, err, tc.err, "UpdateAccountBalances should return a %s", tc.name)
		})
	}
	for _, tc := range []struct {
		name         string
		a            asset.Item
		mode         AccountAbstraction
		spotDisabled bool
	}{
		{name: "unsaved spot balances", a: asset.Spot, mode: AccountAbstractionDefault},
		{name: "unsaved shared balances with spot disabled", a: asset.PerpetualContract, mode: AccountAbstractionUnifiedAccount, spotDisabled: true},
		{name: "unsaved DEX balances with spot disabled", a: asset.PerpetualContract, mode: AccountAbstractionDefault, spotDisabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newInfoServerExchange(t, map[string]string{
				"userAbstraction":        `"` + string(tc.mode) + `"`,
				"spotClearinghouseState": `{"balances":[]}`,
				"spotMeta":               `{"tokens":[{"name":"USDC","index":0}]}`,
				"allPerpMetas":           `[{"universe":[{"name":"BTC"}],"collateralToken":0}]`,
				"clearinghouseState":     `{"withdrawable":"1"}`,
			}, nil)
			require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Spot, !tc.spotDisabled), "SetAssetEnabled must not error")
			ex.Accounts = nil // Save fails without a store
			_, err := ex.UpdateAccountBalances(t.Context(), tc.a)
			assert.ErrorIs(t, err, common.ErrNilPointer, "UpdateAccountBalances should return a failed save")
		})
	}
	// Serial, so the cases run before the UpdateAccountBalances calls that follow
	for _, a := range []asset.Item{asset.Spot, asset.PerpetualContract} {
		t.Run(a.String()+" balance failure", func(t *testing.T) {
			_, err = newUnavailableServerExchange(t).UpdateAccountBalances(t.Context(), a)
			assert.ErrorIsf(t, err, request.ErrBadStatus, "UpdateAccountBalances should return a %s balance failure", a)
		})
	}

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	spot, err := e.UpdateAccountBalances(t.Context(), asset.Spot)
	require.NoError(t, err, "UpdateAccountBalances must not error for spot")
	perpetual, err := e.UpdateAccountBalances(t.Context(), asset.PerpetualContract)
	require.NoError(t, err, "UpdateAccountBalances must not error for perpetuals")
	if !mockTests || e.HTTPRecording {
		assert.NotEmpty(t, perpetual, "UpdateAccountBalances should return a subaccount per perpetual DEX")
		return
	}
	clearBalanceTimes(t, spot)
	clearBalanceTimes(t, perpetual)
	expSpot := accounts.NewSubAccount(asset.Spot, testAccountAddress)
	expSpot.Balances.Set(currency.USDC, accounts.Balance{Total: 1520.25, Hold: 120.5, Free: 1399.75})
	expSpot.Balances.Set(currency.HYPE, accounts.Balance{Total: 12.5, Hold: 2.5, Free: 10})
	assert.Equal(t, accounts.SubAccounts{expSpot}, spot, "UpdateAccountBalances should return every spot balance")
	expDefault := accounts.NewSubAccount(asset.PerpetualContract, testAccountAddress)
	expDefault.Balances.Set(currency.USDC, accounts.Balance{Total: 2500.5, Hold: 42.90625, Free: 2457.59375})
	expXYZ := accounts.NewSubAccount(asset.PerpetualContract, testAccountAddress+":xyz")
	expXYZ.Balances.Set(currency.USDC, accounts.Balance{Total: 300, Free: 300})
	expFLX := accounts.NewSubAccount(asset.PerpetualContract, testAccountAddress+":flx")
	expFLX.Balances.Set(currency.NewCode("USDH"), accounts.Balance{Total: 120, Hold: 3.955, Free: 116.045})
	assert.Equal(t, accounts.SubAccounts{expDefault, expXYZ, expFLX}, perpetual, "UpdateAccountBalances should return each perpetual DEX's collateral balance")
}

func TestSpotSubAccount(t *testing.T) {
	t.Parallel()
	_, err := newUnavailableServerExchange(t).spotSubAccount(t.Context(), testAccountAddress)
	assert.ErrorIs(t, err, request.ErrBadStatus, "spotSubAccount should return a failed spot balance request")

	ex := newInfoServerExchange(t, map[string]string{
		"spotClearinghouseState": `{"balances":[{"coin":"USDC","token":0,"total":"30","hold":"4"},{"coin":"HYPE","token":150,"total":"5","hold":"-1","spotHold":"2"}]}`,
	}, nil)
	subAccount, err := ex.spotSubAccount(t.Context(), testTraderAddress)
	require.NoError(t, err, "spotSubAccount must not error")
	exp := accounts.NewSubAccount(asset.Spot, testTraderAddress)
	exp.Balances.Set(currency.USDC, accounts.Balance{Total: 30, Hold: 4, Free: 26})
	exp.Balances.Set(currency.HYPE, accounts.Balance{Total: 5, Hold: 2, Free: 3})
	assert.Equal(t, exp, subAccount, "spotSubAccount should return every spot balance under the address")
}

func TestPerpetualMetadataForDEX(t *testing.T) {
	t.Parallel()
	defaultMeta := PerpetualMetadataResponse{Universe: []PerpetualAssetMetadata{{Name: "BTC"}, {Name: "ETH"}}, CollateralToken: 0}
	builderMeta := PerpetualMetadataResponse{Universe: []PerpetualAssetMetadata{{Name: "xyz:X"}, {Name: "xyz:Y"}}, CollateralToken: 150}
	otherMeta := PerpetualMetadataResponse{Universe: []PerpetualAssetMetadata{{Name: "flx:X"}}, CollateralToken: 360}
	for _, tc := range []struct {
		name, dex string
		metadata  []PerpetualMetadataResponse
		index     int
	}{
		{name: "no entries", index: -1},
		{name: "default", metadata: []PerpetualMetadataResponse{defaultMeta}, index: 0},
		{name: "reordered default", metadata: []PerpetualMetadataResponse{builderMeta, defaultMeta, otherMeta}, index: 1},
		{name: "reordered builder", dex: "xyz", metadata: []PerpetualMetadataResponse{otherMeta, defaultMeta, builderMeta}, index: 2},
		{name: "missing builder", dex: "xyz", metadata: []PerpetualMetadataResponse{defaultMeta, otherMeta}, index: -1},
		{name: "missing default", metadata: []PerpetualMetadataResponse{builderMeta}, index: -1},
		{name: "empty default", metadata: []PerpetualMetadataResponse{{CollateralToken: 999}, builderMeta}, index: -1},
		{name: "empty builder", dex: "xyz", metadata: []PerpetualMetadataResponse{defaultMeta, {CollateralToken: 999}}, index: -1},
		{name: "mixed default", metadata: []PerpetualMetadataResponse{{Universe: []PerpetualAssetMetadata{{Name: "BTC"}, {Name: "xyz:X"}}}}, index: -1},
		{name: "mixed builder", dex: "xyz", metadata: []PerpetualMetadataResponse{{Universe: []PerpetualAssetMetadata{{Name: "xyz:X"}, {Name: "flx:Y"}}}}, index: -1},
		{name: "mixed entry after valid", dex: "xyz", metadata: []PerpetualMetadataResponse{builderMeta, {Universe: []PerpetualAssetMetadata{{Name: "xyz:X"}, {Name: "flx:Y"}}}}, index: -1},
		{name: "duplicate default", metadata: []PerpetualMetadataResponse{defaultMeta, defaultMeta}, index: -1},
		{name: "duplicate builder", dex: "xyz", metadata: []PerpetualMetadataResponse{builderMeta, otherMeta, builderMeta}, index: -1},
		{name: "three duplicate builders", dex: "xyz", metadata: []PerpetualMetadataResponse{builderMeta, builderMeta, builderMeta}, index: -1},
		{name: "unrelated extras", dex: "xyz", metadata: []PerpetualMetadataResponse{{}, otherMeta, builderMeta, defaultMeta}, index: 2},
		{name: "empty name", metadata: []PerpetualMetadataResponse{{Universe: []PerpetualAssetMetadata{{Name: ""}}}}, index: -1},
		{name: "blank name", metadata: []PerpetualMetadataResponse{{Universe: []PerpetualAssetMetadata{{Name: " "}}}}, index: -1},
		{name: "empty prefix", metadata: []PerpetualMetadataResponse{{Universe: []PerpetualAssetMetadata{{Name: ":BTC"}}}}, index: -1},
		{name: "empty coin", dex: "xyz", metadata: []PerpetualMetadataResponse{{Universe: []PerpetualAssetMetadata{{Name: "xyz:"}}}}, index: -1},
		{name: "nested prefix", dex: "xyz", metadata: []PerpetualMetadataResponse{{Universe: []PerpetualAssetMetadata{{Name: "xyz:flx:BTC"}}}}, index: -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result := perpetualMetadataForDEX(tc.metadata, tc.dex)
			if tc.index < 0 {
				assert.Nil(t, result, "perpetualMetadataForDEX should leave unverifiable metadata for fallback")
				return
			}
			assert.Same(t, &tc.metadata[tc.index], result, "perpetualMetadataForDEX should select the unique entry whose markets all identify the DEX")
		})
	}
}

func TestConvertSpotBalance(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		balance SpotBalance
		exp     accounts.Balance
	}{
		{name: "an ordinary hold", balance: SpotBalance{Total: 10, Hold: 2}, exp: accounts.Balance{Total: 10, Hold: 2, Free: 8}},
		{name: "a negative hold", balance: SpotBalance{Total: 10, Hold: -3}, exp: accounts.Balance{Total: 10, Free: 10}},
		{name: "a spot hold above a negative hold", balance: SpotBalance{Total: 10, Hold: -3, SpotHold: 4}, exp: accounts.Balance{Total: 10, Hold: 4, Free: 6}},
		{name: "a hold above the spot hold", balance: SpotBalance{Total: 10, Hold: 6, SpotHold: 4}, exp: accounts.Balance{Total: 10, Hold: 6, Free: 4}},
		{name: "a hold above the total", balance: SpotBalance{Total: 10, Hold: 12, SpotHold: 5}, exp: accounts.Balance{Total: 10, Hold: 10}},
		{name: "a spot hold above the total", balance: SpotBalance{Total: 10, Hold: -3, SpotHold: 12}, exp: accounts.Balance{Total: 10, Hold: 10}},
		{name: "a negative hold on an empty balance", balance: SpotBalance{Hold: -659983.25}, exp: accounts.Balance{}},
		{name: "a negative total, leaving nothing free", balance: SpotBalance{Total: -1}, exp: accounts.Balance{Total: -1, Hold: -1}},
		{name: "a borrowed token whose total stays positive", balance: SpotBalance{Total: 10, Hold: 2, Borrowed: 4}, exp: accounts.Balance{Total: 10, Hold: 2, Free: 8, Borrowed: 4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, convertSpotBalance(&tc.balance), "convertSpotBalance should convert %s", tc.name)
		})
	}
	// A portfolio margin account's borrowed token, as Hyperliquid sent it on 26 October
	var borrowed SpotBalance
	require.NoError(t, json.Unmarshal([]byte(`{"coin":"USDC","token":0,"total":"-25588943.6761560366","hold":"-25769784.3803080246","entryNtl":"0.0","spotHold":"-25588943.6761560366","ltv":"0.0","borrowed":"37024298.694417052"}`), &borrowed), "Unmarshal must not error for a borrowed token's balance")
	assert.Equal(t, accounts.Balance{Total: -25588943.6761560366, Hold: -25588943.6761560366, Borrowed: 37024298.694417052}, convertSpotBalance(&borrowed), "convertSpotBalance should report what was borrowed of a token")
}

func TestConvertPerpetualBalance(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state ClearinghouseStateResponse
		exp   accounts.Balance
	}{
		{name: "margin used within the account value", state: ClearinghouseStateResponse{MarginSummary: MarginSummary{AccountValue: 100, TotalMarginUsed: 30}, Withdrawable: 70}, exp: accounts.Balance{Total: 100, Hold: 30, Free: 70}},
		{name: "margin used above the account value", state: ClearinghouseStateResponse{MarginSummary: MarginSummary{AccountValue: 81600.834161, TotalMarginUsed: 81606.117731}}, exp: accounts.Balance{Total: 81600.834161, Hold: 81600.834161}},
		{name: "a negative account value", state: ClearinghouseStateResponse{MarginSummary: MarginSummary{AccountValue: -5, TotalMarginUsed: 10}}, exp: accounts.Balance{Total: -5, Hold: -5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, convertPerpetualBalance(&tc.state), "convertPerpetualBalance should convert %s", tc.name)
		})
	}
}

func TestDEXSubAccountID(t *testing.T) {
	t.Parallel()
	assert.Equal(t, testAccountAddress, dexSubAccountID(testAccountAddress, ""), "dexSubAccountID should not scope the default DEX")
	assert.Equal(t, testAccountAddress+":xyz", dexSubAccountID(testAccountAddress, "xyz"), "dexSubAccountID should scope a builder DEX")
}

func TestGetAccountFundingHistory(t *testing.T) {
	t.Parallel()
	_, err := new(Exchange).GetAccountFundingHistory(t.Context())
	require.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "GetAccountFundingHistory must require an account address")
	_, err = newUnavailableServerExchange(t).GetAccountFundingHistory(t.Context())
	require.ErrorIs(t, err, request.ErrBadStatus, "GetAccountFundingHistory must return a ledger failure")
	_, err = newInfoServerExchange(t, map[string]string{"userNonFundingLedgerUpdates": `[{"time":1791200000000,"hash":"0x1","delta":{"type":""}}]`}, nil).GetAccountFundingHistory(t.Context())
	require.ErrorIs(t, err, errMalformedResponse, "GetAccountFundingHistory must reject a ledger update without a type")
	const transferWithFee = `[{"time":1791200000000,"hash":"0x2","delta":{"type":"spotTransfer","token":"HYPE","amount":"2.5","usdcValue":"232.86","user":"` + testAccountAddress + `","destination":"0x000000000000000000000000000000000000000b","fee":"1.0","nativeTokenFee":"0.0","nonce":null,"feeToken":""}}]`
	fees, err := newInfoServerExchange(t, map[string]string{"userNonFundingLedgerUpdates": transferWithFee}, nil).GetAccountFundingHistory(t.Context())
	require.NoError(t, err, "GetAccountFundingHistory must not error for a transfer with a fee")
	require.Len(t, fees, 2, "GetAccountFundingHistory must return a fee paid in another currency than its transfer as an entry of its own")
	assert.Equal(t, "HYPE", fees[0].Currency, "GetAccountFundingHistory should return the transfer in its own currency")
	assert.Equal(t, "USDC", fees[1].Currency, "GetAccountFundingHistory should return the fee in its own currency")
	assert.Equal(t, 1.0, fees[1].Fee, "GetAccountFundingHistory should return the fee the account paid")
	// Live shape: older rewards claims send an empty token
	const claimWithoutToken = `[{"time":1791200000000,"hash":"0x3","delta":{"type":"rewardsClaim","amount":"69.900422","token":""}}]`
	claimant := newInfoServerExchange(t, map[string]string{"userNonFundingLedgerUpdates": claimWithoutToken}, nil)
	claims, err := claimant.GetAccountFundingHistory(t.Context())
	require.NoError(t, err, "GetAccountFundingHistory must not error for a rewards claim naming no token")
	assert.Equal(t, []exchange.FundingHistory{{
		ExchangeName: claimant.Name,
		Status:       "processed",
		TransferID:   "0x3",
		Description:  "rewardsClaim",
		Timestamp:    time.UnixMilli(1791200000000).UTC(),
		Currency:     "USDC",
		Amount:       69.900422,
		TransferType: "rewardsClaim",
		CryptoTxID:   "0x3",
	}}, claims, "GetAccountFundingHistory should return a rewards claim naming no token in USDC")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetAccountFundingHistory(t.Context())
	require.NoError(t, err, "GetAccountFundingHistory must not error")
	if !mockTests || e.HTTPRecording {
		return
	}
	exp := []exchange.FundingHistory{
		{
			ExchangeName: e.Name,
			Status:       "processed",
			TransferID:   "0x1f6d2c9e3a8b4d5f60718293a4b5c6d7e8f9011223344556677889900aabbcc0",
			Description:  "deposit",
			Timestamp:    time.UnixMilli(1791200000000).UTC(),
			Currency:     "USDC",
			Amount:       3000,
			TransferType: "deposit",
			CryptoTxID:   "0x1f6d2c9e3a8b4d5f60718293a4b5c6d7e8f9011223344556677889900aabbcc0",
		},
		{
			ExchangeName: e.Name,
			Status:       "processed",
			TransferID:   "0x2a7e3d0f4b9c5e6071829304b5c6d7e8f90a1122334455667788990011aabbdd",
			Description:  "perpetual to spot",
			Timestamp:    time.UnixMilli(1791210000000).UTC(),
			Currency:     "USDC",
			Amount:       1500,
			TransferType: "accountClassTransfer",
			CryptoTxID:   "0x2a7e3d0f4b9c5e6071829304b5c6d7e8f90a1122334455667788990011aabbdd",
		},
		{
			ExchangeName:      e.Name,
			Status:            "processed",
			TransferID:        "0x3b8f4e105cad6f718293a415c6d7e8f90a1b22334455667788990011aabbccee",
			Description:       "spotTransfer",
			Timestamp:         time.UnixMilli(1791220000000).UTC(),
			Currency:          "HYPE",
			Amount:            2.5,
			TransferType:      "spotTransfer",
			CryptoToAddress:   testWithdrawalAddress,
			CryptoFromAddress: testAccountAddress,
			CryptoTxID:        "0x3b8f4e105cad6f718293a415c6d7e8f90a1b22334455667788990011aabbccee",
		},
		{
			ExchangeName: e.Name,
			Status:       "processed",
			TransferID:   "0x4c90a5216dbe7082a3b4c526d7e8f90a1b2c33445566778899001122aabbccff",
			Description:  "withdraw",
			Timestamp:    time.UnixMilli(1791230000000).UTC(),
			Currency:     "USDC",
			Amount:       100,
			Fee:          1,
			TransferType: "withdraw",
			CryptoTxID:   "0x4c90a5216dbe7082a3b4c526d7e8f90a1b2c33445566778899001122aabbccff",
		},
		{
			ExchangeName: e.Name,
			Status:       "processed",
			TransferID:   "0x5da1b6327ecf8193b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e7f8091a2b",
			Description:  "spot to staking",
			Timestamp:    time.UnixMilli(1791240000000).UTC(),
			Currency:     "HYPE",
			Amount:       1,
			TransferType: "cStakingTransfer",
			CryptoTxID:   "0x5da1b6327ecf8193b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e7f8091a2b",
		},
		{
			ExchangeName: e.Name,
			Status:       "processed",
			TransferID:   "0x6eb2c7438fd09204c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c",
			Description:  "staking to spot",
			Timestamp:    time.UnixMilli(1791250000000).UTC(),
			Currency:     "HYPE",
			Amount:       0.5,
			TransferType: "cStakingTransfer",
			CryptoTxID:   "0x6eb2c7438fd09204c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c",
		},
		{
			ExchangeName: e.Name,
			Status:       "processed",
			TransferID:   "0x7fc3d8549ae1a315d6e7f8091a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d",
			Description:  "borrowLend: repay with 0.0125 interest",
			Timestamp:    time.UnixMilli(1791260000000).UTC(),
			Currency:     "USDC",
			Amount:       50,
			TransferType: "borrowLend",
			CryptoTxID:   "0x7fc3d8549ae1a315d6e7f8091a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d",
		},
		{
			ExchangeName: e.Name,
			Status:       "processed",
			TransferID:   "0x80d4e965abf2b426e7f8091a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e",
			Description:  "activateDexAbstraction: xyz",
			Timestamp:    time.UnixMilli(1791270000000).UTC(),
			Currency:     "USDC",
			Amount:       1,
			TransferType: "activateDexAbstraction",
			CryptoTxID:   "0x80d4e965abf2b426e7f8091a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e",
		},
	}
	assert.Equal(t, exp, result, "GetAccountFundingHistory should convert every ledger update in time order")
}

func TestGetWithdrawalsHistory(t *testing.T) {
	t.Parallel()
	for _, code := range []currency.Code{currency.BTC, currency.USDT} {
		t.Run("no withdrawals of "+code.String(), func(t *testing.T) {
			t.Parallel()
			result, err := new(Exchange).GetWithdrawalsHistory(t.Context(), code, asset.Empty)
			require.NoError(t, err, "GetWithdrawalsHistory must not error for a currency the bridge does not withdraw")
			assert.Empty(t, result, "GetWithdrawalsHistory should return no withdrawals of a currency the bridge does not withdraw")
		})
	}
	_, err := new(Exchange).GetWithdrawalsHistory(t.Context(), currency.USDC, asset.Empty)
	require.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "GetWithdrawalsHistory must require an account address")
	_, err = newUnavailableServerExchange(t).GetWithdrawalsHistory(t.Context(), currency.USDC, asset.Empty)
	require.ErrorIs(t, err, request.ErrBadStatus, "GetWithdrawalsHistory must return a ledger failure")

	sandbox := newInfoServerExchange(t, map[string]string{"userNonFundingLedgerUpdates": `[{"time":1791200000000,"hash":"0xdeposit","delta":{"type":"deposit","usdc":"3"}},{"time":1791200000001,"hash":"0xwithdraw","delta":{"type":"withdraw","usdc":"2","fee":"1","nonce":7}}]`}, nil)
	sandbox.Config.UseSandbox = true
	result, err := sandbox.GetWithdrawalsHistory(t.Context(), currency.EMPTYCODE, asset.Empty)
	require.NoError(t, err, "GetWithdrawalsHistory must not error in sandbox mode")
	exp := []exchange.WithdrawalHistory{{
		Status:       "processed",
		TransferID:   "0xwithdraw",
		Description:  "Hyperliquid bridge withdrawal",
		Timestamp:    time.UnixMilli(1791200000001).UTC(),
		Currency:     "USDC",
		Amount:       2,
		Fee:          1,
		TransferType: "withdrawal",
		CryptoTxID:   "0xwithdraw",
		CryptoChain:  "Arbitrum Sepolia",
	}}
	assert.Equal(t, exp, result, "GetWithdrawalsHistory should return only bridge withdrawals, on the testnet bridge chain")

	for _, code := range []currency.Code{currency.USDC, currency.NewCode("usdc")} {
		t.Run("two withdrawals of "+code.String(), func(t *testing.T) {
			t.Parallel()
			ex := newInfoServerExchange(t, map[string]string{"userNonFundingLedgerUpdates": `[{"time":1791200000000,"hash":"0x1","delta":{"type":"withdraw","usdc":"2"}},{"time":1791200000001,"hash":"0x2","delta":{"type":"withdraw","usdc":"3"}}]`}, nil)
			withdrawals, err := ex.GetWithdrawalsHistory(t.Context(), code, asset.Empty)
			require.NoError(t, err, "GetWithdrawalsHistory must not error for two withdrawals")
			require.Len(t, withdrawals, 2, "GetWithdrawalsHistory must return each withdrawal")
			assert.Equal(t, []string{"0x1", "0x2"}, []string{withdrawals[0].TransferID, withdrawals[1].TransferID}, "GetWithdrawalsHistory should return the withdrawals in order")
		})
	}

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err = e.GetWithdrawalsHistory(t.Context(), currency.USDC, asset.Spot)
	require.NoError(t, err, "GetWithdrawalsHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp = []exchange.WithdrawalHistory{{
			Status:       "processed",
			TransferID:   "0x4c90a5216dbe7082a3b4c526d7e8f90a1b2c33445566778899001122aabbccff",
			Description:  "Hyperliquid bridge withdrawal",
			Timestamp:    time.UnixMilli(1791230000000).UTC(),
			Currency:     "USDC",
			Amount:       100,
			Fee:          1,
			TransferType: "withdrawal",
			CryptoTxID:   "0x4c90a5216dbe7082a3b4c526d7e8f90a1b2c33445566778899001122aabbccff",
			CryptoChain:  "Arbitrum",
		}}
		assert.Equal(t, exp, result, "GetWithdrawalsHistory should convert the bridge withdrawal")
	}
}

func TestGetUserNonFundingLedgerUpdatesPaginated(t *testing.T) {
	t.Parallel()
	// venuePageSize is the page size Hyperliquid returned live for userNonFundingLedgerUpdates (2026-10-09), which the
	// pager must treat as a full page
	const venuePageSize = 2000
	start := time.UnixMilli(1791200000000)
	// ledgerServerExchange serves pages of ledger updates; page receives the request's start time and the page number, and
	// returns the page's updates, whose time, hash, type and USDC amount, or token and amount, the server sends
	ledgerServerExchange := func(t *testing.T, page func(startTime int64, number int32) []UserLedgerUpdateResponse) *Exchange {
		t.Helper()
		// Read signed, as the updates' Unix millisecond times are, so the pages need no conversion
		type ledgerRequest struct {
			StartTime int64 `json:"startTime"`
		}
		var pages atomic.Int32
		return newInfoAnswerExchange(t, func(body *ledgerRequest) string {
			number := pages.Add(1)
			// Capped, so a pager that stops advancing fails rather than requesting the same page until go test's timeout
			if number > 5 {
				assert.Fail(t, "getUserNonFundingLedgerUpdatesPaginated should not request more than five ledger pages")
				return ""
			}
			served := page(body.StartTime, number)
			updates := make([]string, len(served))
			for i := range served {
				delta := fmt.Sprintf(`"type":%q,"usdc":%q`, served[i].Delta.Type, strconv.FormatFloat(served[i].Delta.USDC.Float64(), 'f', -1, 64))
				if !served[i].Delta.Token.IsEmpty() {
					delta = fmt.Sprintf(`"type":%q,"token":%q,"amount":%q`, served[i].Delta.Type, served[i].Delta.Token, strconv.FormatFloat(served[i].Delta.Amount.Float64(), 'f', -1, 64))
				}
				updates[i] = fmt.Sprintf(`{"time":%d,"hash":%q,"delta":{%s}}`, served[i].Time.Time().UnixMilli(), served[i].Hash, delta)
			}
			return "[" + strings.Join(updates, ",") + "]"
		})
	}
	// deposit returns a deposit of usdc at a Unix millisecond time
	deposit := func(timestamp int64, hash string, usdc float64) UserLedgerUpdateResponse {
		return UserLedgerUpdateResponse{Time: milli(timestamp), Hash: hash, Delta: UserLedgerDelta{Type: "deposit", USDC: types.Number(usdc)}}
	}
	// transfer returns a spot transfer of an amount of a token at a Unix millisecond time, which carries no USDC amount
	transfer := func(timestamp int64, hash string, token currency.Code, amount float64) UserLedgerUpdateResponse {
		return UserLedgerUpdateResponse{Time: milli(timestamp), Hash: hash, Delta: UserLedgerDelta{Type: "spotTransfer", Token: token, Amount: types.Number(amount)}}
	}
	// page returns size deposits of one USDC from startTime, one millisecond apart
	page := func(startTime int64, size int, prefix string) []UserLedgerUpdateResponse {
		updates := make([]UserLedgerUpdateResponse, size)
		for i := range updates {
			updates[i] = deposit(startTime+int64(i), prefix+strconv.Itoa(i), 1)
		}
		return updates
	}
	// assertUpdates compares each returned update with the expected one and stops at the first difference, as a failed
	// comparison of the whole lists would print thousands of updates
	assertUpdates := func(t *testing.T, expected, actual []UserLedgerUpdateResponse, message string) {
		t.Helper()
		assert.Equalf(t, len(expected), len(actual), "%s, as many updates as expected", message)
		for i := range min(len(expected), len(actual)) {
			if !assert.Equalf(t, expected[i], actual[i], "%s, update %d", message, i) {
				return
			}
		}
	}

	var starts []int64
	paged := ledgerServerExchange(t, func(startTime int64, number int32) []UserLedgerUpdateResponse {
		starts = append(starts, startTime)
		if number == 1 {
			return page(startTime, venuePageSize, "0xa")
		}
		return page(startTime+1, venuePageSize-1, "0xb")
	})
	result, err := paged.getUserNonFundingLedgerUpdatesPaginated(t.Context(), testAccountAddress, start)
	require.NoError(t, err, "getUserNonFundingLedgerUpdatesPaginated must not error")
	assertUpdates(t, append(page(start.UnixMilli(), venuePageSize, "0xa"), page(start.UnixMilli()+venuePageSize, venuePageSize-1, "0xb")...), result, "getUserNonFundingLedgerUpdatesPaginated should return every page's records in order")
	assert.Equal(t, []int64{start.UnixMilli(), start.UnixMilli() + venuePageSize - 1}, starts, "getUserNonFundingLedgerUpdatesPaginated should request another page only after a full page, from its last time")

	repeated := ledgerServerExchange(t, func(startTime int64, number int32) []UserLedgerUpdateResponse {
		if number == 1 {
			return page(startTime, venuePageSize, "0xa")
		}
		return []UserLedgerUpdateResponse{deposit(startTime, "0xa"+strconv.Itoa(venuePageSize-1), 1)}
	})
	result, err = repeated.getUserNonFundingLedgerUpdatesPaginated(t.Context(), testAccountAddress, start)
	require.NoError(t, err, "getUserNonFundingLedgerUpdatesPaginated must not error for a repeated boundary record")
	assertUpdates(t, page(start.UnixMilli(), venuePageSize, "0xa"), result, "getUserNonFundingLedgerUpdatesPaginated should drop a boundary record repeated on the next page")

	// Hyperliquid starts a page at the request's start time inclusively, so the next page repeats the updates at a full
	// page's last time, and a page boundary can split the updates of one millisecond, of one transaction or several
	inclusiveLedgerExchange := func(t *testing.T, updates []UserLedgerUpdateResponse, requested *[]int64) *Exchange {
		t.Helper()
		return ledgerServerExchange(t, func(startTime int64, _ int32) []UserLedgerUpdateResponse {
			*requested = append(*requested, startTime)
			var served []UserLedgerUpdateResponse
			for i := range updates {
				if updates[i].Time.Time().UnixMilli() >= startTime && len(served) < venuePageSize {
					served = append(served, updates[i])
				}
			}
			return served
		})
	}
	boundary := start.UnixMilli() + venuePageSize - 1
	for _, tc := range []struct {
		name    string
		updates []UserLedgerUpdateResponse
		later   []int64
	}{
		// The full page ends with both updates of transaction 0xc, which the last page repeats ahead of the millisecond's
		// other updates: 0xd's, which matches 0xc's first but for its hash, and transaction 0xf's three, whose first differs
		// from the second only in its token and from the third only in its amount
		{name: "a millisecond split by the page boundary", updates: append(page(start.UnixMilli(), venuePageSize-2, "0xa"), deposit(boundary, "0xc", 1), deposit(boundary, "0xc", 2), deposit(boundary, "0xd", 1), transfer(boundary, "0xf", currency.HYPE, 1), transfer(boundary, "0xf", currency.USDC, 1), transfer(boundary, "0xf", currency.HYPE, 2))},
		{name: "a single update after the full page", updates: append(page(start.UnixMilli(), venuePageSize, "0xa"), deposit(boundary+1, "0xe", 1))},
		{name: "two full pages before the last", updates: page(start.UnixMilli(), 2*venuePageSize, "0xa"), later: []int64{boundary + venuePageSize - 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var requested []int64
			updates, err := inclusiveLedgerExchange(t, tc.updates, &requested).getUserNonFundingLedgerUpdatesPaginated(t.Context(), testAccountAddress, start)
			require.NoError(t, err, "getUserNonFundingLedgerUpdatesPaginated must not error")
			assertUpdates(t, tc.updates, updates, "getUserNonFundingLedgerUpdatesPaginated should return every update once and in order")
			assert.Equal(t, append([]int64{start.UnixMilli(), boundary}, tc.later...), requested, "getUserNonFundingLedgerUpdatesPaginated should start each next page at the full page's last time")
		})
	}

	_, err = ledgerServerExchange(t, func(startTime int64, _ int32) []UserLedgerUpdateResponse {
		return page(startTime, venuePageSize+1, "0xa")
	}).getUserNonFundingLedgerUpdatesPaginated(t.Context(), testAccountAddress, start)
	assert.ErrorIs(t, err, errUnexpectedResponseLength, "getUserNonFundingLedgerUpdatesPaginated should reject a page larger than the venue's")

	for _, tc := range []struct {
		name string
		page func(startTime int64, number int32) []UserLedgerUpdateResponse
	}{
		{name: "record before the cursor", page: func(startTime int64, _ int32) []UserLedgerUpdateResponse {
			return []UserLedgerUpdateResponse{deposit(startTime-1, "0xa", 1)}
		}},
		{name: "decreasing times", page: func(startTime int64, _ int32) []UserLedgerUpdateResponse {
			return []UserLedgerUpdateResponse{deposit(startTime+2, "0xa", 1), deposit(startTime+1, "0xb", 1)}
		}},
		{name: "stalled cursor", page: func(startTime int64, _ int32) []UserLedgerUpdateResponse {
			updates := page(startTime, venuePageSize, "0xa")
			for i := range updates {
				updates[i].Time = milli(startTime)
			}
			return updates
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := ledgerServerExchange(t, tc.page).getUserNonFundingLedgerUpdatesPaginated(t.Context(), testAccountAddress, start)
			assert.ErrorIs(t, err, errMalformedResponse, "getUserNonFundingLedgerUpdatesPaginated should reject the page")
		})
	}
	_, err = newUnavailableServerExchange(t).getUserNonFundingLedgerUpdatesPaginated(t.Context(), testAccountAddress, start)
	assert.ErrorIs(t, err, request.ErrBadStatus, "getUserNonFundingLedgerUpdatesPaginated should return a ledger failure")
}

func TestConvertUserLedgerUpdate(t *testing.T) {
	t.Parallel()
	_, err := e.convertUserLedgerUpdate(testAccountAddress, &UserLedgerUpdateResponse{Delta: UserLedgerDelta{Type: " "}})
	require.ErrorIs(t, err, errMalformedResponse, "convertUserLedgerUpdate must reject an update without a type")

	entry := func(description, ccy string, amount, fee float64, delta *UserLedgerDelta) exchange.FundingHistory {
		return exchange.FundingHistory{
			ExchangeName:      e.Name,
			Status:            "processed",
			TransferID:        "0x1",
			Description:       description,
			Timestamp:         time.UnixMilli(1791200000000).UTC(),
			Currency:          ccy,
			Amount:            amount,
			Fee:               fee,
			TransferType:      delta.Type,
			CryptoToAddress:   delta.Destination,
			CryptoFromAddress: delta.User,
			CryptoTxID:        "0x1",
		}
	}
	// A fee without a fee token is in USDC, so it stays in a USDC movement's entry and has its own beside any other
	for _, tc := range []struct {
		name        string
		delta       UserLedgerDelta
		currency    string
		amount      float64
		description string
	}{
		{name: "deposit", delta: UserLedgerDelta{Type: "deposit", USDC: 10}, currency: "USDC", amount: 10, description: "deposit"},
		{name: "withdraw", delta: UserLedgerDelta{Type: "withdraw", USDC: 11}, currency: "USDC", amount: 11, description: "withdraw"},
		{name: "spotTransfer", delta: UserLedgerDelta{Type: "spotTransfer", Token: currency.HYPE, Amount: 2, USDCValue: 186}, currency: "HYPE", amount: 2, description: "spotTransfer"},
		{name: "internalTransfer", delta: UserLedgerDelta{Type: "internalTransfer", USDC: 12}, currency: "USDC", amount: 12, description: "internalTransfer"},
		{name: "subAccountTransfer", delta: UserLedgerDelta{Type: "subAccountTransfer", USDC: 13}, currency: "USDC", amount: 13, description: "subAccountTransfer"},
		{name: "spotGenesis", delta: UserLedgerDelta{Type: "spotGenesis", Token: currency.HYPE, Amount: 3}, currency: "HYPE", amount: 3, description: "spotGenesis"},
		{name: "send from spot to xyz", delta: UserLedgerDelta{Type: "send", Token: currency.USDC, Amount: 4, SourceDEX: "spot", DestinationDEX: "xyz"}, currency: "USDC", amount: 4, description: "send: spot to xyz"},
		{name: "send from spot to perpetual", delta: UserLedgerDelta{Type: "send", Token: currency.USDC, Amount: 4, SourceDEX: "spot"}, currency: "USDC", amount: 4, description: "send: spot to perpetual"},
		{name: "send from perpetual to xyz", delta: UserLedgerDelta{Type: "send", Token: currency.USDC, Amount: 4, DestinationDEX: "xyz"}, currency: "USDC", amount: 4, description: "send: perpetual to xyz"},
		{name: "rewardsClaim in USDC", delta: UserLedgerDelta{Type: "rewardsClaim", Token: currency.USDC, Amount: 5}, currency: "USDC", amount: 5, description: "rewardsClaim"},
		{name: "rewardsClaim in USDE", delta: UserLedgerDelta{Type: "rewardsClaim", Token: currency.USDE, Amount: 1.75}, currency: "USDE", amount: 1.75, description: "rewardsClaim"},
		{name: "rewardsClaim naming no token", delta: UserLedgerDelta{Type: "rewardsClaim", Amount: 6}, currency: "USDC", amount: 6, description: "rewardsClaim"},
		{name: "deployGasAuction", delta: UserLedgerDelta{Type: "deployGasAuction", Token: currency.HYPE, Amount: 9}, currency: "HYPE", amount: 9, description: "deployGasAuction"},
		{name: "accountClassTransfer to spot", delta: UserLedgerDelta{Type: "accountClassTransfer", USDC: 7}, currency: "USDC", amount: 7, description: "perpetual to spot"},
		{name: "accountClassTransfer to perpetual", delta: UserLedgerDelta{Type: "accountClassTransfer", USDC: 8, ToPerpetual: true}, currency: "USDC", amount: 8, description: "spot to perpetual"},
		{name: "cStakingTransfer to staking", delta: UserLedgerDelta{Type: "cStakingTransfer", Token: currency.HYPE, Amount: 1, IsDeposit: true}, currency: "HYPE", amount: 1, description: "spot to staking"},
		{name: "cStakingTransfer from staking", delta: UserLedgerDelta{Type: "cStakingTransfer", Token: currency.HYPE, Amount: 0.5}, currency: "HYPE", amount: 0.5, description: "staking to spot"},
		{name: "borrowLend repay with interest", delta: UserLedgerDelta{Type: "borrowLend", Token: currency.USDC, Amount: 50, Operation: "repay", InterestAmount: 0.0125}, currency: "USDC", amount: 50, description: "borrowLend: repay with 0.0125 interest"},
		{name: "borrowLend supply", delta: UserLedgerDelta{Type: "borrowLend", Token: currency.HYPE, Amount: 2, Operation: "supply"}, currency: "HYPE", amount: 2, description: "borrowLend: supply"},
		{name: "activateDexAbstraction for xyz", delta: UserLedgerDelta{Type: "activateDexAbstraction", Token: currency.USDC, Amount: 1, DEX: "xyz"}, currency: "USDC", amount: 1, description: "activateDexAbstraction: xyz"},
		{name: "activateDexAbstraction for perpetual", delta: UserLedgerDelta{Type: "activateDexAbstraction", Token: currency.USDC, Amount: 1}, currency: "USDC", amount: 1, description: "activateDexAbstraction: perpetual"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.delta.Fee = 0.5
			tc.delta.User = testAccountAddress
			tc.delta.Destination = testWithdrawalAddress
			result, err := e.convertUserLedgerUpdate(testAccountAddress, &UserLedgerUpdateResponse{Delta: tc.delta, Hash: "0x1", Time: milli(1791200000000)})
			require.NoErrorf(t, err, "convertUserLedgerUpdate must not error for %s", tc.description)
			exp := []exchange.FundingHistory{entry(tc.description, tc.currency, tc.amount, 0.5, &tc.delta)}
			if tc.currency != "USDC" {
				exp = []exchange.FundingHistory{entry(tc.description, tc.currency, tc.amount, 0, &tc.delta), entry(tc.description+": fee", "USDC", 0, 0.5, &tc.delta)}
			}
			assert.Equalf(t, exp, result, "convertUserLedgerUpdate should convert a %s update", tc.description)
		})
	}

	// Live shape: a first transfer to a new account carries the sender's 1 USDC activation fee in both accounts' ledgers
	sent := UserLedgerDelta{Type: "spotTransfer", Token: currency.NewCode("UBTC"), Amount: 0.0139556728, USDCValue: 1163.568175, User: testAccountAddress, Destination: testWithdrawalAddress, Fee: 1, FeeToken: currency.USDC}
	nativeFee := UserLedgerDelta{Type: "send", Token: currency.USDC, Amount: 151, User: testAccountAddress, Destination: testWithdrawalAddress, NativeTokenFee: 0.01115548, SourceDEX: "spot", DestinationDEX: "spot"}
	ownToken := UserLedgerDelta{Type: "spotTransfer", Token: currency.HYPE, Amount: 2, User: strings.ToUpper(testAccountAddress), Destination: testWithdrawalAddress, Fee: 0.1, FeeToken: currency.HYPE}
	bothFees, ownFees, otherFees := nativeFee, ownToken, sent
	bothFees.Fee, ownFees.NativeTokenFee, otherFees.NativeTokenFee = 1, 0.3, 0.25
	withdrawal := UserLedgerDelta{Type: "withdraw", USDC: 11, Fee: 1}
	for _, tc := range []struct {
		name    string
		account string
		delta   *UserLedgerDelta
		exp     []exchange.FundingHistory
	}{
		{name: "sender", account: testAccountAddress, delta: &sent, exp: []exchange.FundingHistory{entry("spotTransfer", "UBTC", 0.0139556728, 0, &sent), entry("spotTransfer: fee", "USDC", 0, 1, &sent)}},
		{name: "recipient", account: testWithdrawalAddress, delta: &sent, exp: []exchange.FundingHistory{entry("spotTransfer", "UBTC", 0.0139556728, 0, &sent)}},
		{name: "native token fee", account: testAccountAddress, delta: &nativeFee, exp: []exchange.FundingHistory{entry("send: spot to spot", "USDC", 151, 0, &nativeFee), entry("send: spot to spot: native token fee", "HYPE", 0, 0.01115548, &nativeFee)}},
		{name: "fee in the movement's token", account: testAccountAddress, delta: &ownToken, exp: []exchange.FundingHistory{entry("spotTransfer", "HYPE", 2, 0.1, &ownToken)}},
		{name: "native token fee beside one in the movement's token", account: testAccountAddress, delta: &bothFees, exp: []exchange.FundingHistory{entry("send: spot to spot", "USDC", 151, 1, &bothFees), entry("send: spot to spot: native token fee", "HYPE", 0, 0.01115548, &bothFees)}},
		{name: "two fees in the movement's token", account: testAccountAddress, delta: &ownFees, exp: []exchange.FundingHistory{entry("spotTransfer", "HYPE", 2, 0.4, &ownFees)}},
		{name: "two fees in other tokens", account: testAccountAddress, delta: &otherFees, exp: []exchange.FundingHistory{entry("spotTransfer", "UBTC", 0.0139556728, 0, &otherFees), entry("spotTransfer: fee", "USDC", 0, 1, &otherFees), entry("spotTransfer: native token fee", "HYPE", 0, 0.25, &otherFees)}},
		{name: "update without a user", account: testAccountAddress, delta: &withdrawal, exp: []exchange.FundingHistory{entry("withdraw", "USDC", 11, 1, &withdrawal)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.convertUserLedgerUpdate(tc.account, &UserLedgerUpdateResponse{Delta: *tc.delta, Hash: "0x1", Time: milli(1791200000000)})
			require.NoErrorf(t, err, "convertUserLedgerUpdate must not error for the %s", tc.name)
			assert.Equalf(t, tc.exp, result, "convertUserLedgerUpdate should report the fee of the %s", tc.name)
		})
	}

	// Live shapes: a vault withdrawal sits in the vault's ledger and the withdrawing account's, and its user is the account
	// the vault pays the net amount withdrawn; a leader commission sits in the leader's ledger, and its user is the leader
	// it pays; a distribution, deposit or creation names only the vault, which pays or is paid
	for _, tc := range []struct {
		name     string
		account  string
		delta    UserLedgerDelta
		amount   float64
		from, to string
	}{
		{name: "vault withdrawal in the account's ledger", account: testAccountAddress, delta: UserLedgerDelta{Type: "vaultWithdraw", Vault: testVaultAddress, User: testAccountAddress, RequestedUSD: 40, Basis: 36.108808, NetWithdrawnUSD: 40}, amount: 40, from: testVaultAddress, to: testAccountAddress},
		{name: "vault withdrawal in the vault's ledger", account: testVaultAddress, delta: UserLedgerDelta{Type: "vaultWithdraw", Vault: testVaultAddress, User: testAccountAddress, RequestedUSD: 40, Basis: 36.108808, NetWithdrawnUSD: 40}, amount: 40, from: testVaultAddress, to: testAccountAddress},
		{name: "vault withdrawal paying a commission and closing cost", account: testVaultAddress, delta: UserLedgerDelta{Type: "vaultWithdraw", Vault: testVaultAddress, User: testAccountAddress, RequestedUSD: 36.369999, Commission: 0.014767, ClosingCost: 0.001526, Basis: 36.220795, NetWithdrawnUSD: 36.353706}, amount: 36.353706, from: testVaultAddress, to: testAccountAddress},
		{name: "vault withdrawal with a negative closing cost", account: testAccountAddress, delta: UserLedgerDelta{Type: "vaultWithdraw", Vault: testVaultAddress, User: testAccountAddress, RequestedUSD: 43.999999, ClosingCost: -0.000001, Basis: 43.270435, NetWithdrawnUSD: 44}, amount: 44, from: testVaultAddress, to: testAccountAddress},
		{name: "vault withdrawal paying nothing", account: testAccountAddress, delta: UserLedgerDelta{Type: "vaultWithdraw", Vault: testVaultAddress, User: testAccountAddress, RequestedUSD: 156.083526, ClosingCost: 0.08663}, from: testVaultAddress, to: testAccountAddress},
		{name: "vault withdrawal requesting nothing", account: testVaultAddress, delta: UserLedgerDelta{Type: "vaultWithdraw", Vault: testVaultAddress, User: testAccountAddress}, from: testVaultAddress, to: testAccountAddress},
		{name: "vault leader commission", account: testAccountAddress, delta: UserLedgerDelta{Type: "vaultLeaderCommission", User: testAccountAddress, USDC: 0.014767}, amount: 0.014767, to: testAccountAddress},
		{name: "vault distribution in the vault's ledger", account: testVaultAddress, delta: UserLedgerDelta{Type: "vaultDistribution", Vault: testVaultAddress, USDC: 100.004388}, amount: 100.004388, from: testVaultAddress},
		{name: "vault distribution of nothing in the account's ledger", account: testAccountAddress, delta: UserLedgerDelta{Type: "vaultDistribution", Vault: testVaultAddress}, from: testVaultAddress},
		{name: "vault deposit in the vault's ledger", account: testVaultAddress, delta: UserLedgerDelta{Type: "vaultDeposit", Vault: testVaultAddress, USDC: 100001.415712}, amount: 100001.415712, to: testVaultAddress},
		{name: "vault creation in the account's ledger", account: testAccountAddress, delta: UserLedgerDelta{Type: "vaultCreate", Vault: testVaultAddress, USDC: 200}, amount: 200, to: testVaultAddress},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.convertUserLedgerUpdate(tc.account, &UserLedgerUpdateResponse{Delta: tc.delta, Hash: "0x1", Time: milli(1791200000000)})
			require.NoError(t, err, "convertUserLedgerUpdate must not error")
			exp := []exchange.FundingHistory{{ExchangeName: e.Name, Status: "processed", TransferID: "0x1", Description: tc.delta.Type, Timestamp: time.UnixMilli(1791200000000).UTC(), Currency: "USDC", Amount: tc.amount, TransferType: tc.delta.Type, CryptoToAddress: tc.to, CryptoFromAddress: tc.from, CryptoTxID: "0x1"}}
			assert.Equal(t, exp, result, "convertUserLedgerUpdate should name the known accounts paying and paid")
		})
	}
}

func TestLedgerDEXName(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "perpetual", ledgerDEXName(""), "ledgerDEXName should name the first perpetual DEX")
	assert.Equal(t, "spot", ledgerDEXName("spot"), "ledgerDEXName should keep the spot balance's name")
	assert.Equal(t, "xyz", ledgerDEXName("xyz"), "ledgerDEXName should keep a builder DEX's name")
}

// listedOpenOrder returns the open orders listing of the order an orderStatus reply holds
func listedOpenOrder(statusReply string) string {
	listed, _, _ := strings.Cut(strings.TrimPrefix(statusReply, `{"status":"order","order":{"order":`), `,"status":`)
	return "[" + listed + "]"
}

// orderStatus answers with an open order's status record, which a partial fill does not update: live, order
// 590283728884 had 0.00016 BTC filled, which frontendOpenOrders showed and a later orderStatus reply did not
const (
	partlyFilledOrderStatus = `{"status":"order","order":{"order":{"coin":"BTC","side":"A","limitPx":"77548.0","sz":"0.10316","oid":590283728884,"timestamp":1793328290928,"triggerCondition":"N/A","isTrigger":false,"triggerPx":"0.0","children":[],"isPositionTpsl":false,"reduceOnly":false,"orderType":"Limit","origSz":"0.10316","tif":"Alo","cloid":"0x3431564378e884e0000000008ab21bc4"},"status":"open","statusTimestamp":1793328290928}}`
	partlyFilledOpenOrders  = `[{"coin":"BTC","side":"A","limitPx":"77548.0","sz":"0.103","oid":590283728884,"timestamp":1793328290928,"triggerCondition":"N/A","isTrigger":false,"triggerPx":"0.0","children":[],"isPositionTpsl":false,"reduceOnly":false,"orderType":"Limit","origSz":"0.10316","tif":"Alo","cloid":"0x3431564378e884e0000000008ab21bc4"}]`
)

// newTradingServerExchange returns an info server exchange with the BTC, xyz:XYZ100 and HYPE spot markets mapped; its
// metadata lists the same markets, so a refetch keeps the mappings, and the xyz DEX has no open orders, unless responses
// replaces them
func newTradingServerExchange(t *testing.T, responses map[string]string, actions func(action map[string]any) string) *Exchange {
	t.Helper()
	merged := map[string]string{
		"perpDexs":               `[null,{"name":"xyz"}]`,
		"meta:":                  `{"universe":[{"name":"BTC","szDecimals":5,"maxLeverage":40}]}`,
		"meta:xyz":               `{"universe":[{"name":"xyz:XYZ100","szDecimals":4,"maxLeverage":30}]}`,
		"spotMeta":               `{"universe":[{"tokens":[150,0],"name":"@107","index":107}],"tokens":[{"name":"USDC","index":0},{"name":"HYPE","index":150,"szDecimals":2}]}`,
		"frontendOpenOrders:xyz": `[]`,
		"openOrders:xyz":         `[]`,
	}
	maps.Copy(merged, responses)
	ex := newInfoServerExchange(t, merged, actions)
	ex.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping, testBuilderMapping})
	ex.setPairMappings(asset.Spot, []pairMapping{testSpotMapping})
	return ex
}

// newHeldReplyServerExchange returns an exchange whose first info request of heldType waits until release is closed and
// then receives earlier, or fails when earlier is empty, while later requests of that type receive later, as a reply sent
// before a market was listed or delisted can arrive after one sent once it was; held is closed once the first request
// waits. Other info requests receive their response from responses, keyed by type, with the perpetual DEX registry
// defaulting to only the default DEX, and fail otherwise
func newHeldReplyServerExchange(t *testing.T, heldType, earlier, later string, responses map[string]string) (ex *Exchange, held, release chan struct{}) {
	t.Helper()
	held, release = make(chan struct{}), make(chan struct{})
	var requests atomic.Int32
	ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body InfoRequest
		if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&body), "Decoding the info request should not error") {
			return
		}
		response, ok := responses[body.Type]
		switch {
		case body.Type == heldType && requests.Add(1) == 1:
			close(held)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			response, ok = earlier, earlier != ""
		case body.Type == heldType:
			response, ok = later, true
		case !ok && body.Type == "perpDexs":
			response, ok = `[null]`, true
		}
		if !ok {
			http.Error(w, "unexpected info request "+body.Type, http.StatusBadRequest)
			return
		}
		_, err := w.Write([]byte(response))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	ex.Name = t.Name()
	return ex, held, release
}

// raceHeldReply runs first until the server holds its reply, then second, which must return without waiting for the
// held reply, and only then releases the held reply, so the second call always finishes first; it returns each call's
// error
func raceHeldReply(t *testing.T, held, release chan struct{}, first, second func() error) (firstErr, secondErr error) {
	t.Helper()
	firstDone, secondDone := make(chan error, 1), make(chan error, 1)
	go func() { firstDone <- first() }()
	select {
	case <-held:
	case err := <-firstDone:
		require.FailNowf(t, "the first call must wait for its held reply", "it returned %v", err)
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the first call must send the held request within five seconds")
	}
	go func() { secondDone <- second() }()
	select {
	case secondErr = <-secondDone:
	case <-time.After(5 * time.Second):
		close(release)
		require.FailNow(t, "the second call must return within five seconds while the first call's reply is held")
	}
	close(release)
	select {
	case firstErr = <-firstDone:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the first call must return within five seconds of its reply")
	}
	return firstErr, secondErr
}

// newCountingServerExchange returns an exchange watching the mock signing account whose info requests receive the
// response keyed by their type and DEX as "type:dex", else by their type, with the perpetual DEX registry defaulting to
// only the default DEX, and fail otherwise; requests returns how many info requests of each key it has received
func newCountingServerExchange(t *testing.T, responses map[string]string) (ex *Exchange, requests func() map[string]int) {
	t.Helper()
	var mu sync.Mutex
	counts := make(map[string]int)
	ex = newInfoAnswerExchange(t, func(body *InfoRequest) string {
		key := body.Type + ":" + body.DEX
		mu.Lock()
		counts[key]++
		mu.Unlock()
		response, ok := responses[key]
		if !ok {
			response, ok = responses[body.Type]
		}
		if !ok && body.Type == "perpDexs" {
			response = `[null]`
		}
		return response
	})
	ex.Name = t.Name()
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testAccountAddress})
	return ex, func() map[string]int {
		mu.Lock()
		defer mu.Unlock()
		return maps.Clone(counts)
	}
}

// respondWith returns an exchange action handler that answers every action with the body
func respondWith(body string) func(map[string]any) string {
	return func(map[string]any) string { return body }
}

// captureAction returns an exchange action handler that stores an action as JSON and answers it with the body; the test
// clears the stored action before it sends another
func captureAction(t *testing.T, captured *string, body string) func(map[string]any) string {
	t.Helper()
	return func(action map[string]any) string {
		encoded, err := json.Marshal(action)
		assert.NoError(t, err, "Encoding the action should not error")
		assert.Empty(t, *captured, "The exchange should receive each action once")
		*captured = string(encoded)
		return body
	}
}

// newCancelServerExchange returns an exchange with the BTC, xyz:XYZ100 and HYPE spot markets mapped that signs as the
// mock signing account, and whose signed cancels are each added to sent and answered as successful
func newCancelServerExchange(t *testing.T, sent *[]SignedActionRequest) *Exchange {
	t.Helper()
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response := `{"role":"user"}` // Answers the check of the signer, the only info request a cancel makes
		if r.URL.Path == "/exchange" {
			var signed SignedActionRequest
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&signed), "Decoding the exchange request should not error") {
				return
			}
			*sent = append(*sent, signed)
			action, _ := signed.Action.(map[string]any)
			cancels, _ := action["cancels"].([]any)
			response = statusesResponse("cancel", slices.Repeat([]string{`"success"`}, len(cancels))...)
		}
		_, err := w.Write([]byte(response))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	ex.Name = t.Name()
	sharedtestvalues.SetTestCredentials(ex, signingCredentials())
	ex.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping, testBuilderMapping})
	ex.setPairMappings(asset.Spot, []pairMapping{testSpotMapping})
	return ex
}

// listsMarket reports whether mappings hold a market under its pair, coin and asset ID, leaving out its leverage cap and
// size step, which Hyperliquid can change
func listsMarket(mappings []pairMapping, market *pairMapping) bool {
	return slices.ContainsFunc(mappings, func(m pairMapping) bool {
		return m.pair.Equal(market.pair) && m.coin == market.coin && m.assetID == market.assetID
	})
}

// builderTestMarket returns the builder DEX market to look up through ex: the recorded one in mock tests, or otherwise
// the first among ex's listed perpetual markets, as builder DEXs delist their markets
func builderTestMarket(t *testing.T, ex *Exchange) pairMapping {
	t.Helper()
	if mockTests {
		return testBuilderMapping
	}
	mappings, err := ex.getPerpetualPairMappings(t.Context())
	require.NoError(t, err, "getPerpetualPairMappings must not error")
	index := slices.IndexFunc(mappings, func(m pairMapping) bool { return m.dex != "" })
	if index < 0 {
		t.Skip("Hyperliquid lists no builder DEX market")
	}
	return mappings[index]
}

// perpetualTestMarket returns the mapping and current mid price of perpetualPair's market
func perpetualTestMarket(t *testing.T) (mapping pairMapping, mid float64) {
	t.Helper()
	mapping, err := e.getPairMapping(t.Context(), perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "getPairMapping must not error for the perpetual test pair")
	mids, err := e.GetAllMids(t.Context(), mapping.dex)
	require.NoError(t, err, "GetAllMids must not error")
	mid = mids[mapping.coin].Float64()
	require.Positive(t, mid, "The perpetual test pair must have a mid price")
	return mapping, mid
}

// liveOrderSize returns the smallest size in a market's size decimals whose value at the price reaches liveOrderNotional
func liveOrderSize(price float64, sizeDecimals uint64) float64 {
	scale := 1.0
	for range sizeDecimals {
		scale *= 10
	}
	return math.Ceil(liveOrderNotional/price*scale) / scale
}

// testLimitSubmission returns a limit buy of perpetualPair on the named exchange
func testLimitSubmission(exchangeName string, amount, price float64) *order.Submit {
	return &order.Submit{
		Exchange:      exchangeName,
		Type:          order.Limit,
		Side:          order.Buy,
		Pair:          perpetualPair,
		AssetType:     asset.PerpetualContract,
		TimeInForce:   order.GoodTillCancel,
		Amount:        amount,
		Price:         price,
		ClientOrderID: testClientOrderID,
	}
}

// restingOrderSubmission returns a resting perpetual buy for perpetualPair: the recorded order when e replays fixtures,
// or otherwise a minimal order with a fresh client order ID priced at half the mid, far below the market
func restingOrderSubmission(t *testing.T) *order.Submit {
	t.Helper()
	submit := testLimitSubmission(e.Name, 0.001, 85000)
	if mockTests && !e.HTTPRecording {
		return submit
	}
	mapping, mid := perpetualTestMarket(t)
	var err error
	submit.Price, err = roundMarketPrice(mid/2, order.Buy, asset.PerpetualContract, mapping.sizeDecimals)
	require.NoError(t, err, "roundMarketPrice must not error for half the mid price")
	submit.Amount = liveOrderSize(submit.Price, mapping.sizeDecimals)
	submit.ClientOrderID = newClientOrderID(t)
	return submit
}

// cancelOnCleanup cancels a test order sent to Hyperliquid by its client order ID when the test ends; an order it cannot
// cancel must no longer be open
func cancelOnCleanup(t *testing.T, clientOrderID string) {
	t.Helper()
	if mockTests && !e.HTTPRecording {
		return
	}
	t.Cleanup(func() {
		// The test's context is cancelled before its cleanups run
		ctx := context.WithoutCancel(t.Context())
		if err := e.CancelOrder(ctx, &order.Cancel{ClientOrderID: clientOrderID, Pair: perpetualPair, AssetType: asset.PerpetualContract}); err == nil {
			return
		}
		detail, err := e.GetOrderInfo(ctx, clientOrderID, perpetualPair, asset.PerpetualContract)
		if assert.NoErrorf(t, err, "GetOrderInfo should find test order %s", clientOrderID) {
			assert.Truef(t, detail.IsInactive(), "Test order %s should not be left open", clientOrderID)
		}
	})
}

func TestSubmitOrder(t *testing.T) {
	t.Parallel()
	_, err := e.SubmitOrder(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrSubmissionIsNil, "SubmitOrder must reject a nil submission")

	limit := testLimitSubmission(e.Name, 0.001, 85000)
	watchOnly := newTradingServerExchange(t, nil, nil)
	sharedtestvalues.SetTestCredentials(watchOnly, &accounts.Credentials{Key: testAccountAddress})
	_, err = watchOnly.SubmitOrder(t.Context(), limit)
	require.ErrorIs(t, err, request.ErrAuthRequestFailed, "SubmitOrder must require a private key")
	unconfigured := new(Exchange)
	unconfigured.SetDefaults()
	for name, ex := range map[string]*Exchange{"credentials": unconfigured, "a private key": watchOnly} {
		trailingStop := *limit
		trailingStop.Type = order.TrailingStop
		t.Run("unsupported order type without "+name, func(t *testing.T) {
			t.Parallel()
			_, err := ex.SubmitOrder(t.Context(), &trailingStop)
			assert.ErrorIsf(t, err, order.ErrUnsupportedOrderType, "SubmitOrder should refuse the order type before it requires %s", name)
		})
	}

	endTime := time.Now().Add(time.Hour)
	// An unavailable server fails every request, so these errors prove the parameters are checked before any request
	unavailable := newUnavailableServerExchange(t)
	// The cases share unavailable in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name   string
		mutate func(*order.Submit)
		err    error
	}{
		{name: "quote amount", mutate: func(s *order.Submit) { s.Amount, s.QuoteAmount = 0, 85 }, err: errQuoteAmountUnsupported},
		{name: "quote amount beside an amount", mutate: func(s *order.Submit) { s.QuoteAmount = 85 }, err: errQuoteAmountUnsupported},
		{name: "invalid client order ID", mutate: func(s *order.Submit) { s.ClientOrderID = "invalid" }, err: errClientOrderIDInvalid},
		{name: "leverage", mutate: func(s *order.Submit) { s.Leverage = 2 }, err: order.ErrSubmitLeverageNotSupported},
		{name: "leverage of one", mutate: func(s *order.Submit) { s.Leverage = 1 }, err: order.ErrSubmitLeverageNotSupported},
		{name: "spot order with leverage", mutate: func(s *order.Submit) { s.Pair, s.AssetType, s.Leverage = spotPair, asset.Spot, 2 }, err: order.ErrSubmitLeverageNotSupported},
		{name: "spot order with a leverage of one", mutate: func(s *order.Submit) { s.Pair, s.AssetType, s.Leverage = spotPair, asset.Spot, 1 }, err: order.ErrSubmitLeverageNotSupported},
		{name: "margin type of isolated", mutate: func(s *order.Submit) { s.MarginType = margin.Isolated }, err: margin.ErrMarginTypeUnsupported},
		{name: "margin type of cross", mutate: func(s *order.Submit) { s.MarginType = margin.Multi }, err: margin.ErrMarginTypeUnsupported},
		{name: "margin type of cash", mutate: func(s *order.Submit) { s.MarginType = margin.NoMargin }, err: margin.ErrMarginTypeUnsupported},
		{name: "margin type of spot isolated", mutate: func(s *order.Submit) { s.MarginType = margin.SpotIsolated }, err: margin.ErrMarginTypeUnsupported},
		{name: "spot order with a margin type", mutate: func(s *order.Submit) { s.Pair, s.AssetType, s.MarginType = spotPair, asset.Spot, margin.Isolated }, err: margin.ErrMarginTypeUnsupported},
		{name: "good till cancelled order with an end time", mutate: func(s *order.Submit) { s.EndTime = endTime }, err: errEndTimeUnsupported},
		{name: "good till cancelled order with a past end time", mutate: func(s *order.Submit) { s.EndTime = time.Now().Add(-time.Hour) }, err: errEndTimeUnsupported},
		{name: "order with an end time alone", mutate: func(s *order.Submit) { s.TimeInForce, s.EndTime = order.UnknownTIF, endTime }, err: errEndTimeUnsupported},
		{name: "post only order with an end time", mutate: func(s *order.Submit) { s.TimeInForce, s.EndTime = order.PostOnly, endTime }, err: errEndTimeUnsupported},
		{name: "spot order with an end time", mutate: func(s *order.Submit) { s.Pair, s.AssetType, s.EndTime = spotPair, asset.Spot, endTime }, err: errEndTimeUnsupported},
		{name: "stop market order with an end time", mutate: func(s *order.Submit) {
			s.Type, s.TriggerPrice, s.TriggerPriceType, s.EndTime = order.StopMarket, 90000, order.MarkPrice, endTime
		}, err: errEndTimeUnsupported},
		{name: "order that borrows", mutate: func(s *order.Submit) { s.AutoBorrow = true }, err: errAutoBorrowUnsupported},
		{name: "order that repays", mutate: func(s *order.Submit) { s.AutoRepay = true }, err: errAutoBorrowUnsupported},
		{name: "spot order that repays", mutate: func(s *order.Submit) {
			s.Pair, s.AssetType, s.Amount, s.AutoRepay = spotPair, asset.Spot, 0.1, true
		}, err: errAutoBorrowUnsupported},
		{name: "order that borrows and repays", mutate: func(s *order.Submit) { s.AutoBorrow, s.AutoRepay = true, true }, err: errAutoBorrowUnsupported},
		{name: "tracking mode and value", mutate: func(s *order.Submit) { s.TrackingMode, s.TrackingValue = order.Distance, 100 }, err: errTrackingUnsupported},
		{name: "limit tracking mode and value", mutate: func(s *order.Submit) { s.LimitTrackingMode, s.LimitTrackingValue = order.Percentage, 1 }, err: errTrackingUnsupported},
		{name: "distance tracking without a value", mutate: func(s *order.Submit) { s.TrackingMode = order.Distance }, err: errTrackingUnsupported},
		{name: "percentage tracking without a value", mutate: func(s *order.Submit) { s.TrackingMode = order.Percentage }, err: errTrackingUnsupported},
		{name: "tracking value without a mode", mutate: func(s *order.Submit) { s.TrackingValue = 1 }, err: errTrackingUnsupported},
		{name: "negative tracking value without a mode", mutate: func(s *order.Submit) { s.TrackingValue = -1 }, err: errTrackingUnsupported},
		{name: "distance limit tracking without a value", mutate: func(s *order.Submit) { s.LimitTrackingMode = order.Distance }, err: errTrackingUnsupported},
		{name: "percentage limit tracking without a value", mutate: func(s *order.Submit) { s.LimitTrackingMode = order.Percentage }, err: errTrackingUnsupported},
		{name: "limit tracking value without a mode", mutate: func(s *order.Submit) { s.LimitTrackingValue = 1 }, err: errTrackingUnsupported},
		{name: "negative limit tracking value without a mode", mutate: func(s *order.Submit) { s.LimitTrackingValue = -1 }, err: errTrackingUnsupported},
		{name: "market order with a tracking mode", mutate: func(s *order.Submit) {
			s.Type, s.TimeInForce, s.TrackingMode = order.Market, order.UnknownTIF, order.Distance
		}, err: errTrackingUnsupported},
		{name: "limit order with a slippage tolerance", mutate: func(s *order.Submit) { s.SlippageTolerance = 0.01 }, err: errSlippageUnsupported},
		{name: "spot limit order with a negative slippage tolerance", mutate: func(s *order.Submit) {
			s.Pair, s.AssetType, s.Amount, s.SlippageTolerance = spotPair, asset.Spot, 0.1, -0.01
		}, err: errSlippageUnsupported},
		{name: "stop limit order with a slippage tolerance", mutate: func(s *order.Submit) {
			s.Type, s.TriggerPrice, s.TriggerPriceType, s.SlippageTolerance = order.StopLimit, 90000, order.MarkPrice, 0.01
		}, err: errSlippageUnsupported},
		{name: "stop market order with a limit price and a slippage tolerance", mutate: func(s *order.Submit) {
			s.Type, s.TriggerPrice, s.TriggerPriceType, s.SlippageTolerance = order.StopMarket, 90000, order.MarkPrice, 0.01
		}, err: errSlippageUnsupported},
		{name: "take profit order with a slippage tolerance", mutate: func(s *order.Submit) {
			s.Type, s.TriggerPrice, s.TriggerPriceType, s.SlippageTolerance = order.TakeProfit, 80000, order.MarkPrice, 0.01
		}, err: errSlippageUnsupported},
		{name: "limit order with a slippage tolerance and children with limit prices", mutate: func(s *order.Submit) {
			s.SlippageTolerance = 0.01
			s.RiskManagementModes.TakeProfit = order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 90000, LimitPrice: 89000}
			s.RiskManagementModes.StopLoss = order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 80000, LimitPrice: 79000}
		}, err: errSlippageUnsupported},
		{name: "trigger price on a limit order", mutate: func(s *order.Submit) { s.TriggerPrice = 90000 }, err: errRiskManagementUnsupported},
		{name: "spot trigger order", mutate: func(s *order.Submit) {
			s.Type, s.Pair, s.AssetType, s.TriggerPrice, s.TriggerPriceType = order.StopLimit, spotPair, asset.Spot, 90, order.MarkPrice
		}, err: errTriggerOrderPerpetualOnly},
		{name: "stop market order without a trigger price", mutate: func(s *order.Submit) { s.Type, s.TriggerPriceType = order.StopMarket, order.MarkPrice }, err: errTriggerPriceRequired},
		{name: "stop limit order without a limit price", mutate: func(s *order.Submit) {
			s.Type, s.Price, s.TriggerPrice, s.TriggerPriceType = order.StopLimit, 0, 90000, order.MarkPrice
		}, err: errOrderPriceInvalid},
		{name: "take profit order without a limit price", mutate: func(s *order.Submit) {
			s.Type, s.Price, s.TriggerPrice, s.TriggerPriceType = order.TakeProfit, 0, 80000, order.MarkPrice
		}, err: errOrderPriceInvalid},
		{name: "stop loss child without a trigger price", mutate: func(s *order.Submit) {
			s.RiskManagementModes.StopLoss = order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice}
		}, err: errTriggerPriceRequired},
		{name: "take profit limit child without a limit price", mutate: func(s *order.Submit) {
			s.RiskManagementModes.TakeProfit = order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 90000, OrderType: order.TakeProfitLimit}
		}, err: errOrderPriceInvalid},
		{name: "stop entry child", mutate: func(s *order.Submit) { s.RiskManagementModes.StopEntry.Enabled = true }, err: errRiskManagementUnsupported},
		{name: "OCO order with a quote amount", mutate: func(s *order.Submit) { s.Type, s.QuoteAmount = order.OCO, 85 }, err: order.ErrUnsupportedOrderType},
		{name: "trailing stop with leverage", mutate: func(s *order.Submit) { s.Type, s.Leverage = order.TrailingStop, 2 }, err: order.ErrUnsupportedOrderType},
		{name: "spot trigger order with a margin type", mutate: func(s *order.Submit) {
			s.Type, s.Pair, s.AssetType, s.MarginType = order.StopLimit, spotPair, asset.Spot, margin.Isolated
		}, err: order.ErrUnsupportedOrderType},
		{name: "spot stop without a time in force or a trigger price type", mutate: func(s *order.Submit) {
			s.Type, s.Pair, s.AssetType, s.TimeInForce = order.Stop, spotPair, asset.Spot, order.UnknownTIF
		}, err: order.ErrUnsupportedOrderType},
		{name: "spot stop that sells on a rise", mutate: func(s *order.Submit) {
			s.Type, s.Pair, s.AssetType, s.Side, s.StopDirection = order.Stop, spotPair, asset.Spot, order.Sell, order.StopUp
		}, err: order.ErrUnsupportedOrderType},
		{name: "good till time order with an end time", mutate: func(s *order.Submit) { s.TimeInForce, s.EndTime = order.GoodTillTime, endTime }, err: order.ErrUnsupportedTimeInForce},
		{name: "good till day order with a stop entry child", mutate: func(s *order.Submit) {
			s.TimeInForce, s.RiskManagementModes.StopEntry.Enabled = order.GoodTillDay, true
		}, err: order.ErrUnsupportedTimeInForce},
		{name: "fill or kill order with an invalid client order ID", mutate: func(s *order.Submit) { s.TimeInForce, s.ClientOrderID = order.FillOrKill, "invalid" }, err: order.ErrUnsupportedTimeInForce},
		{name: "fill or kill market order with leverage", mutate: func(s *order.Submit) {
			s.Type, s.TimeInForce, s.SlippageTolerance, s.Leverage = order.Market, order.FillOrKill, 0.01, 2
		}, err: order.ErrUnsupportedTimeInForce},
		{name: "immediate or cancel trigger order with leverage", mutate: func(s *order.Submit) {
			s.Type, s.TimeInForce, s.TriggerPrice, s.TriggerPriceType, s.Leverage = order.StopLimit, order.ImmediateOrCancel, 90000, order.MarkPrice, 2
		}, err: order.ErrUnsupportedTimeInForce},
		{name: "fill or kill market order", mutate: func(s *order.Submit) {
			s.Type, s.TimeInForce, s.SlippageTolerance = order.Market, order.FillOrKill, 0.01
		}, err: order.ErrUnsupportedTimeInForce},
		{name: "immediate or cancel trigger order", mutate: func(s *order.Submit) {
			s.Type, s.TimeInForce, s.TriggerPrice, s.TriggerPriceType = order.StopLimit, order.ImmediateOrCancel, 90000, order.MarkPrice
		}, err: order.ErrUnsupportedTimeInForce},
		{name: "stop that sells on a rise", mutate: func(s *order.Submit) {
			s.Type, s.Side, s.TriggerPrice, s.TriggerPriceType, s.StopDirection = order.Stop, order.Sell, 90000, order.MarkPrice, order.StopUp
		}, err: errStopDirectionUnsupported},
		{name: "stop limit that shorts on a rise", mutate: func(s *order.Submit) {
			s.Type, s.Side, s.TriggerPrice, s.TriggerPriceType, s.StopDirection = order.StopLimit, order.Short, 90000, order.MarkPrice, order.StopUp
		}, err: errStopDirectionUnsupported},
		{name: "stop market that sells on a rise", mutate: func(s *order.Submit) {
			s.Type, s.Side, s.TriggerPrice, s.TriggerPriceType, s.StopDirection = order.StopMarket, order.Sell, 90000, order.MarkPrice, order.StopUp
		}, err: errStopDirectionUnsupported},
		{name: "take profit that buys on a rise", mutate: func(s *order.Submit) {
			s.Type, s.TriggerPrice, s.TriggerPriceType, s.StopDirection = order.TakeProfit, 90000, order.MarkPrice, order.StopUp
		}, err: errStopDirectionUnsupported},
		{name: "take profit limit that buys on a rise", mutate: func(s *order.Submit) {
			s.Type, s.TriggerPrice, s.TriggerPriceType, s.StopDirection = order.TakeProfitLimit, 90000, order.MarkPrice, order.StopUp
		}, err: errStopDirectionUnsupported},
		{name: "take profit market that longs on a rise", mutate: func(s *order.Submit) {
			s.Type, s.Side, s.TriggerPrice, s.TriggerPriceType, s.StopDirection = order.TakeProfitMarket, order.Long, 90000, order.MarkPrice, order.StopUp
		}, err: errStopDirectionUnsupported},
		{name: "reduce-only stop market that sells on a rise", mutate: func(s *order.Submit) {
			s.Type, s.Side, s.TriggerPrice, s.TriggerPriceType, s.StopDirection, s.ReduceOnly = order.StopMarket, order.Sell, 90000, order.MarkPrice, order.StopUp, true
		}, err: errStopDirectionUnsupported},
		{name: "reduce-only take profit that buys on a rise", mutate: func(s *order.Submit) {
			s.Type, s.TriggerPrice, s.TriggerPriceType, s.StopDirection, s.ReduceOnly = order.TakeProfit, 90000, order.MarkPrice, order.StopUp, true
		}, err: errStopDirectionUnsupported},
		{name: "stop market without a price that sells on a rise", mutate: func(s *order.Submit) {
			s.Type, s.Side, s.Price, s.TriggerPrice, s.TriggerPriceType, s.StopDirection = order.StopMarket, order.Sell, 0, 90000, order.MarkPrice, order.StopUp
		}, err: errStopDirectionUnsupported},
		{name: "stop market that asks on a rise", mutate: func(s *order.Submit) {
			s.Type, s.Side, s.TriggerPrice, s.TriggerPriceType, s.StopDirection = order.StopMarket, order.Ask, 90000, order.MarkPrice, order.StopUp
		}, err: errStopDirectionUnsupported},
		{name: "take profit that bids on a rise", mutate: func(s *order.Submit) {
			s.Type, s.Side, s.TriggerPrice, s.TriggerPriceType, s.StopDirection = order.TakeProfit, order.Bid, 90000, order.MarkPrice, order.StopUp
		}, err: errStopDirectionUnsupported},
		{name: "stop market that buys and sells on a rise", mutate: func(s *order.Submit) {
			s.Type, s.Side, s.TriggerPrice, s.TriggerPriceType, s.StopDirection = order.StopMarket, order.Buy|order.Sell, 90000, order.MarkPrice, order.StopUp
		}, err: errStopDirectionUnsupported},
		{name: "stop market without a time in force that sells on a rise", mutate: func(s *order.Submit) {
			s.Type, s.Side, s.TimeInForce, s.TriggerPrice, s.TriggerPriceType, s.StopDirection = order.StopMarket, order.Sell, order.UnknownTIF, 90000, order.MarkPrice, order.StopUp
		}, err: errStopDirectionUnsupported},
		{name: "stop limit priced at its trigger that sells on a rise", mutate: func(s *order.Submit) {
			s.Type, s.Side, s.Price, s.TriggerPrice, s.TriggerPriceType, s.StopDirection = order.StopLimit, order.Sell, 90000, 90000, order.MarkPrice, order.StopUp
		}, err: errStopDirectionUnsupported},
		{name: "stop limit priced above its trigger that sells on a rise", mutate: func(s *order.Submit) {
			s.Type, s.Side, s.Price, s.TriggerPrice, s.TriggerPriceType, s.StopDirection = order.StopLimit, order.Sell, 95000, 90000, order.MarkPrice, order.StopUp
		}, err: errStopDirectionUnsupported},
		{name: "take profit that buys and bids on a rise", mutate: func(s *order.Submit) {
			s.Type, s.Side, s.TriggerPrice, s.TriggerPriceType, s.StopDirection = order.TakeProfit, order.Buy|order.Bid, 90000, order.MarkPrice, order.StopUp
		}, err: errStopDirectionUnsupported},
		{name: "stop limit with a take profit child that sells on a rise", mutate: func(s *order.Submit) {
			s.Type, s.Side, s.TriggerPrice, s.TriggerPriceType, s.StopDirection = order.StopLimit, order.Sell, 90000, order.MarkPrice, order.StopUp
			s.RiskManagementModes.TakeProfit = order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 80000}
		}, err: errStopDirectionUnsupported},
		{name: "stop limit with a stop loss child that sells on a rise", mutate: func(s *order.Submit) {
			s.Type, s.Side, s.TriggerPrice, s.TriggerPriceType, s.StopDirection = order.StopLimit, order.Sell, 90000, order.MarkPrice, order.StopUp
			s.RiskManagementModes.StopLoss = order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 95000}
		}, err: errStopDirectionUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := *limit
			tc.mutate(&invalid)
			_, err = unavailable.SubmitOrder(t.Context(), &invalid)
			assert.ErrorIsf(t, err, tc.err, "SubmitOrder should reject a %s before any request", tc.name)
			if tc.err == errStopDirectionUnsupported {
				assert.ErrorContainsf(t, err, "a "+invalid.Side.String()+" "+invalid.Type.String()+" order triggers as the price falls", "SubmitOrder should name the %s whose stop direction it refuses", tc.name)
			}
		})
	}
	invalid := *limit
	invalid.Amount = 0.000001
	_, err = newTradingServerExchange(t, nil, nil).SubmitOrder(t.Context(), &invalid)
	require.ErrorIs(t, err, errSizePrecision, "SubmitOrder must reject a size beyond the market's precision")

	stopMarket := &order.Submit{
		Exchange:         e.Name,
		Type:             order.StopMarket,
		Side:             order.Sell,
		Pair:             currency.NewBTCUSDC(),
		AssetType:        asset.PerpetualContract,
		Amount:           0.1,
		Price:            80,
		TriggerPrice:     90,
		TriggerPriceType: order.MarkPrice,
		ReduceOnly:       true,
	}
	var action string
	trigger := newTradingServerExchange(t, nil, captureAction(t, &action, statusesResponse("order", `{"resting":{"oid":9}}`)))
	result, err := trigger.SubmitOrder(t.Context(), stopMarket)
	require.NoError(t, err, "SubmitOrder must not error for a stop market order")
	assert.JSONEq(t, `{"type":"order","orders":[{"a":0,"b":false,"p":"80","s":"0.1","r":true,"t":{"trigger":{"isMarket":true,"triggerPx":"90","tpsl":"sl"}}}],"grouping":"na"}`, action, "SubmitOrder should send the stop market order")
	exp := &order.SubmitResponse{
		Exchange:     stopMarket.Exchange,
		Type:         order.StopMarket,
		Side:         order.Sell,
		Pair:         currency.NewBTCUSDC(),
		AssetType:    asset.PerpetualContract,
		TimeInForce:  order.UnknownTIF,
		ReduceOnly:   true,
		Price:        80,
		Amount:       0.1,
		TriggerPrice: 90,
		Status:       order.New,
		OrderID:      "9",
		Date:         result.Date,
		LastUpdated:  result.LastUpdated,
	}
	exp.RemainingAmount = 0.1
	assert.Equal(t, exp, result, "SubmitOrder should return the resting trigger order")
	stopEntry := *stopMarket
	stopEntry.ReduceOnly = false
	action = ""
	result, err = trigger.SubmitOrder(t.Context(), &stopEntry)
	require.NoError(t, err, "SubmitOrder must not error for a trigger order that may open a position")
	assert.JSONEq(t, `{"type":"order","orders":[{"a":0,"b":false,"p":"80","s":"0.1","r":false,"t":{"trigger":{"isMarket":true,"triggerPx":"90","tpsl":"sl"}}}],"grouping":"na"}`, action, "SubmitOrder should send a trigger order that is not reduce-only")
	assert.False(t, result.ReduceOnly, "SubmitOrder should return a trigger order that is not reduce-only")
	timed := *stopMarket
	timed.TimeInForce = order.GoodTillCancel
	t.Run("a trigger order given a time in force", func(t *testing.T) {
		t.Parallel()
		submitted, err := newTradingServerExchange(t, nil, respondWith(statusesResponse("order", `{"resting":{"oid":9}}`))).SubmitOrder(t.Context(), &timed)
		require.NoError(t, err, "SubmitOrder must not error for a trigger order given a time in force")
		assert.Equal(t, order.UnknownTIF, submitted.TimeInForce, "SubmitOrder should return no time in force for a trigger order, which has none")
	})
	t.Run("an API wallet's key", func(t *testing.T) {
		t.Parallel()
		submission := *limit
		ex := newTradingServerExchange(t, nil, respondWith(statusesResponse("order", `{"resting":{"oid":9}}`)))
		sharedtestvalues.SetTestCredentials(ex, agentCredentials())
		submitted, err := ex.SubmitOrder(t.Context(), &submission)
		require.NoError(t, err, "SubmitOrder must not error with an approved API wallet's key")
		assert.Equal(t, "9", submitted.OrderID, "SubmitOrder should place an order with an approved API wallet's key")
	})
	t.Run("a post-only order", func(t *testing.T) {
		t.Parallel()
		submission := *limit
		submission.TimeInForce = order.PostOnly
		submitted, err := newTradingServerExchange(t, nil, respondWith(statusesResponse("order", `{"resting":{"oid":9}}`))).SubmitOrder(t.Context(), &submission)
		require.NoError(t, err, "SubmitOrder must not error for a post-only order")
		assert.Equal(t, order.PostOnly, submitted.TimeInForce, "SubmitOrder should return a post-only order's time in force")
	})
	t.Run("a client order ID with capital letters", func(t *testing.T) {
		t.Parallel()
		submission := *limit
		submission.ClientOrderID = strings.ToUpper(testClientOrderID)
		var sent string
		submitted, err := newTradingServerExchange(t, nil, captureAction(t, &sent, statusesResponse("order", `{"resting":{"oid":9}}`))).SubmitOrder(t.Context(), &submission)
		require.NoError(t, err, "SubmitOrder must not error for a client order ID with capital letters")
		assert.Contains(t, sent, `"c":"`+testClientOrderID+`"`, "SubmitOrder should send the client order ID in lower case")
		assert.Equal(t, testClientOrderID, submitted.ClientOrderID, "SubmitOrder should return the client order ID it sent")
	})

	const restingStatus = `{"resting":{"oid":9}}`
	for _, tc := range []struct {
		name     string
		mutate   func(*order.Submit)
		statuses []string
		prices   []string
	}{
		{name: "market order with a priced stop loss", mutate: func(s *order.Submit) {
			s.Type, s.Price, s.TimeInForce = order.Market, 90000, order.UnknownTIF
			s.RiskManagementModes.StopLoss = order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 80000, LimitPrice: 79000}
		}, statuses: []string{`{"filled":{"oid":9,"totalSz":"0.001","avgPx":"85000"}}`, `"waitingForTrigger"`}, prices: []string{"102000", "79000"}},
		{name: "stop order without a limit price", mutate: func(s *order.Submit) {
			s.Type, s.Price, s.TriggerPrice, s.TriggerPriceType = order.Stop, 0, 90000, order.MarkPrice
		}, statuses: []string{restingStatus}, prices: []string{"108000"}},
		{name: "stop market order without a limit price", mutate: func(s *order.Submit) {
			s.Type, s.Price, s.TriggerPrice, s.TriggerPriceType = order.StopMarket, 0, 90000, order.MarkPrice
		}, statuses: []string{restingStatus}, prices: []string{"108000"}},
		{name: "take profit market order without a limit price", mutate: func(s *order.Submit) {
			s.Type, s.Price, s.TriggerPrice, s.TriggerPriceType = order.TakeProfitMarket, 0, 80000, order.MarkPrice
		}, statuses: []string{restingStatus}, prices: []string{"96000"}},
		{name: "take profit without a limit price", mutate: func(s *order.Submit) {
			s.RiskManagementModes.TakeProfit = order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 90000}
			s.RiskManagementModes.StopLoss = order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 80000, LimitPrice: 79000}
		}, statuses: []string{restingStatus, `"waitingForFill"`, `"waitingForFill"`}, prices: []string{"85000", "72000", "79000"}},
		{name: "stop loss without a limit price", mutate: func(s *order.Submit) {
			s.RiskManagementModes.TakeProfit = order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 90000, LimitPrice: 89000}
			s.RiskManagementModes.StopLoss = order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 80000}
		}, statuses: []string{restingStatus, `"waitingForFill"`, `"waitingForFill"`}, prices: []string{"85000", "89000", "64000"}},
	} {
		t.Run("slippage tolerance of a "+tc.name, func(t *testing.T) {
			t.Parallel()
			submission := *limit
			submission.SlippageTolerance = 0.2
			tc.mutate(&submission)
			var sent string
			ex := newTradingServerExchange(t, map[string]string{"allMids": `{"BTC":"85000"}`}, captureAction(t, &sent, statusesResponse("order", tc.statuses...)))
			_, err := ex.SubmitOrder(t.Context(), &submission)
			require.NoErrorf(t, err, "SubmitOrder must accept the slippage tolerance of a %s", tc.name)
			var action OrderAction
			require.NoError(t, json.Unmarshal([]byte(sent), &action), "The sent action must decode")
			prices := make([]string, len(action.Orders))
			for i := range action.Orders {
				prices[i] = action.Orders[i].Price
			}
			assert.Equalf(t, tc.prices, prices, "SubmitOrder should price a %s by the slippage tolerance", tc.name)
		})
	}

	t.Run("stop direction the trigger follows", func(t *testing.T) {
		t.Parallel()
		for _, trigger := range []struct {
			orderType order.Type
			isMarket  bool
		}{{order.Stop, true}, {order.StopLimit, false}, {order.StopMarket, true}, {order.TakeProfit, false}, {order.TakeProfitLimit, false}, {order.TakeProfitMarket, true}} {
			orderType := trigger.orderType
			for _, side := range []struct {
				name  string
				side  order.Side
				isBuy bool
			}{{"buy", order.Buy, true}, {"sell", order.Sell, false}, {"long", order.Long, true}, {"short", order.Short, false}, {"bid", order.Bid, true}, {"ask", order.Ask, false}, {"buy and sell", order.Buy | order.Sell, false}} {
				for _, direction := range []order.StopDirection{order.StopDown, order.StopUp} {
					for _, reduceOnly := range []bool{true, false} {
						// Hyperliquid triggers a stop that sells, and a take profit that buys, as the price falls; an order
						// with both sides is sent as a sell
						takeProfit := orderType.Is(order.TakeProfit)
						if direction == order.StopUp && takeProfit == side.isBuy {
							continue
						}
						name := side.name + " " + orderType.String() + " without a direction"
						if direction == order.StopUp {
							name = side.name + " " + orderType.String() + " set to rise"
						}
						if !reduceOnly {
							name += " that may open a position"
						}
						t.Run(name, func(t *testing.T) {
							t.Parallel()
							var sent string
							ex := newTradingServerExchange(t, nil, captureAction(t, &sent, statusesResponse("order", `{"resting":{"oid":9}}`)))
							submit := *stopMarket
							submit.Type, submit.Side, submit.StopDirection, submit.ReduceOnly = orderType, side.side, direction, reduceOnly
							_, err := ex.SubmitOrder(t.Context(), &submit)
							require.NoErrorf(t, err, "SubmitOrder must not error for a %s %s order", side.name, orderType)
							kind := TriggerStopLoss
							if takeProfit {
								kind = TriggerTakeProfit
							}
							exp := fmt.Sprintf(`{"type":"order","orders":[{"a":0,"b":%t,"p":"80","s":"0.1","r":%t,"t":{"trigger":{"isMarket":%t,"triggerPx":"90","tpsl":%q}}}],"grouping":"na"}`,
								side.isBuy, reduceOnly, trigger.isMarket, kind)
							assert.JSONEqf(t, exp, sent, "SubmitOrder should send a %s %s order as its type and side trigger it", side.name, orderType)
						})
					}
				}
			}
		}
		// Orders without a trigger, and a bracket's children, which take their trigger's direction from their kind and side,
		// are sent with a direction as they are without one
		market := order.Submit{Exchange: e.Name, Type: order.Market, Pair: perpetualPair, AssetType: asset.PerpetualContract, Amount: 0.001, SlippageTolerance: 0.01}
		withChildren := *limit
		withChildren.RiskManagementModes = order.RiskManagementModes{
			TakeProfit: order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 90000},
			StopLoss:   order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 80000},
		}
		filled := `{"filled":{"oid":9,"totalSz":"0.001","avgPx":"85000"}}`
		for _, tc := range []struct {
			name     string
			submit   order.Submit
			side     order.Side
			statuses []string
		}{
			{name: "buy limit", submit: *limit, side: order.Buy, statuses: []string{`{"resting":{"oid":9}}`}},
			{name: "sell limit", submit: *limit, side: order.Sell, statuses: []string{`{"resting":{"oid":9}}`}},
			{name: "buy market", submit: market, side: order.Buy, statuses: []string{filled}},
			{name: "sell market", submit: market, side: order.Sell, statuses: []string{filled}},
			{name: "buy limit with a take profit and stop loss", submit: withChildren, side: order.Buy, statuses: []string{`{"resting":{"oid":9}}`, `"waitingForFill"`, `"waitingForFill"`}},
		} {
			t.Run(tc.name+" set to rise", func(t *testing.T) {
				t.Parallel()
				send := func(direction order.StopDirection) string {
					var sent string
					ex := newTradingServerExchange(t, map[string]string{"allMids": `{"BTC":"85000"}`}, captureAction(t, &sent, statusesResponse("order", tc.statuses...)))
					submit := tc.submit
					submit.Side, submit.StopDirection = tc.side, direction
					_, err := ex.SubmitOrder(t.Context(), &submit)
					require.NoErrorf(t, err, "SubmitOrder must not error for a %s", tc.name)
					return sent
				}
				without := send(order.StopDown)
				require.NotEmptyf(t, without, "SubmitOrder must send a %s", tc.name)
				assert.JSONEqf(t, without, send(order.StopUp), "SubmitOrder should send a %s set to rise as it does without a direction", tc.name)
			})
		}
	})

	for name, submit := range map[string]order.Submit{
		"market":              {Type: order.Market},
		"immediate or cancel": {Type: order.Limit, TimeInForce: order.ImmediateOrCancel, Price: 85000},
	} {
		t.Run(name+" order with an end time", func(t *testing.T) {
			t.Parallel()
			submit.Exchange, submit.Pair, submit.AssetType, submit.Side, submit.Amount, submit.EndTime = e.Name, perpetualPair, asset.PerpetualContract, order.Buy, 0.001, endTime
			var sent string
			ex := newTradingServerExchange(t, map[string]string{"allMids": `{"BTC":"85000"}`}, captureAction(t, &sent, statusesResponse("order", `{"filled":{"oid":9,"totalSz":"0.001","avgPx":"85000"}}`)))
			resp, err := ex.SubmitOrder(t.Context(), &submit)
			require.NoErrorf(t, err, "SubmitOrder must not error for the %s order's end time, as it never rests", name)
			assert.Equalf(t, "9", resp.OrderID, "SubmitOrder should place the %s order despite its end time", name)
			assert.Containsf(t, sent, `"tif":"Ioc"`, "SubmitOrder should send the %s order as one that never rests", name)
			for child, risk := range map[string]order.RiskManagementModes{
				"take profit": {TakeProfit: order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 90000}},
				"stop loss":   {StopLoss: order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 80000}},
			} {
				t.Run("with a "+child, func(t *testing.T) {
					t.Parallel()
					withChild := submit
					withChild.RiskManagementModes = risk
					_, err := unavailable.SubmitOrder(t.Context(), &withChild)
					assert.ErrorIsf(t, err, errEndTimeUnsupported, "SubmitOrder should reject the %s order's end time with a %s, which rests, before any request", name, child)
				})
			}
		})
	}

	bracket := *limit
	bracket.Exchange = trigger.Name
	bracket.RiskManagementModes = order.RiskManagementModes{
		TakeProfit: order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 90000},
		StopLoss:   order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 80000, LimitPrice: 79000, OrderType: order.Limit},
	}
	action = ""
	grouped := newTradingServerExchange(t, nil, captureAction(t, &action, statusesResponse("order", `{"resting":{"oid":10}}`, `"waitingForFill"`, `"waitingForFill"`)))
	result, err = grouped.SubmitOrder(t.Context(), &bracket)
	require.NoError(t, err, "SubmitOrder must not error for a bracket order")
	assert.JSONEq(t, `{"type":"order","orders":[`+
		`{"a":0,"b":true,"p":"85000","s":"0.001","r":false,"t":{"limit":{"tif":"Gtc"}},"c":"`+testClientOrderID+`"},`+
		`{"a":0,"b":false,"p":"81000","s":"0.001","r":true,"t":{"trigger":{"isMarket":true,"triggerPx":"90000","tpsl":"tp"}}},`+
		`{"a":0,"b":false,"p":"79000","s":"0.001","r":true,"t":{"trigger":{"isMarket":false,"triggerPx":"80000","tpsl":"sl"}}}],"grouping":"normalTpsl"}`,
		action, "SubmitOrder should send the parent with its take-profit and stop-loss children")
	assert.Equal(t, "10", result.OrderID, "SubmitOrder should return the parent's order ID")
	assert.Equal(t, testClientOrderID, result.ClientOrderID, "SubmitOrder should return the parent's client order ID")
	assert.NoError(t, result.SubmissionError, "SubmitOrder should accept children that wait for their parent's fill")
	t.Run("both children rejected", func(t *testing.T) {
		t.Parallel()
		submission := bracket
		submitted, err := newTradingServerExchange(t, nil, respondWith(statusesResponse("order", `{"resting":{"oid":11}}`, `{"error":"bad TP"}`, `{"error":"bad SL"}`))).SubmitOrder(t.Context(), &submission)
		require.NoError(t, err, "SubmitOrder must not error for an accepted parent")
		assert.ErrorIs(t, submitted.SubmissionError, errGroupedOrderChildFailure, "SubmitOrder should return the rejected children as such")
		for _, refusal := range []string{"child 1: bad TP", "child 2: bad SL"} {
			assert.ErrorContains(t, submitted.SubmissionError, refusal, "SubmitOrder should report every rejected child")
		}
	})

	// The cases pass the test's submissions to SubmitOrder by pointer, like the calls that follow, so they run in order
	for _, tc := range []struct {
		name       string
		submit     *order.Submit
		mids       string
		statuses   []string
		status     order.Status
		remaining  float64
		submission error
		refusal    string
		err        error
	}{
		{name: "partial GTC fill", submit: limit, statuses: []string{`{"filled":{"oid":7,"totalSz":"0.0004","avgPx":"85000"}}`}, status: order.PartiallyFilledCancelled, remaining: 0.0006},
		{name: "rejected take profit", submit: &bracket, statuses: []string{`{"resting":{"oid":11}}`, `{"error":"bad TP"}`, `"waitingForFill"`}, status: order.New, remaining: 0.001, submission: errGroupedOrderChildFailure, refusal: "child 1: bad TP"},
		{name: "rejected stop loss", submit: &bracket, statuses: []string{`{"resting":{"oid":11}}`, `"waitingForFill"`, `{"error":"bad SL"}`}, status: order.New, remaining: 0.001, submission: errGroupedOrderChildFailure, refusal: "child 2: bad SL"},
		{name: "filled bracket", submit: &bracket, statuses: []string{`{"filled":{"oid":11,"totalSz":"0.001","avgPx":"85000"}}`, `"waitingForTrigger"`, `"waitingForTrigger"`}, status: order.Filled},
		{name: "partial ALO fill", submit: func() *order.Submit { s := *limit; s.TimeInForce = order.PostOnly; return &s }(), statuses: []string{`{"filled":{"oid":7,"totalSz":"0.0004","avgPx":"85000"}}`}, err: errActionStatusMalformed},
		{name: "partial trigger fill", submit: stopMarket, statuses: []string{`{"filled":{"oid":9,"totalSz":"0.04","avgPx":"90"}}`}, err: errActionStatusMalformed},
		{name: "rejected batch", submit: &bracket, statuses: []string{`{"error":"batch rejected"}`}, err: order.ErrUnableToPlaceOrder},
		{name: "waiting parent", submit: &bracket, statuses: []string{`"waitingForFill"`, `"waitingForFill"`, `"waitingForFill"`}, err: errActionStatusMalformed},
		{name: "over-reported fill", submit: limit, statuses: []string{`{"filled":{"oid":7,"totalSz":"0.002","avgPx":"85000"}}`}, err: errInvalidFilledSize},
		{name: "fill beyond the market's precision", submit: limit, statuses: []string{`{"filled":{"oid":7,"totalSz":"0.000400001","avgPx":"85000"}}`}, err: errInvalidFilledSize},
		{name: "missing status", submit: limit, err: errActionStatusCount},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex := newTradingServerExchange(t, map[string]string{"allMids": `{"BTC":"85000"}`}, respondWith(statusesResponse("order", tc.statuses...)))
			submitted, err := ex.SubmitOrder(t.Context(), tc.submit)
			if tc.err != nil {
				assert.ErrorIsf(t, err, tc.err, "SubmitOrder should reject a %s", tc.name)
				return
			}
			require.NoErrorf(t, err, "SubmitOrder must not error for a %s", tc.name)
			assert.Equalf(t, tc.status, submitted.Status, "SubmitOrder should return the status of a %s", tc.name)
			assert.InDeltaf(t, tc.remaining, submitted.RemainingAmount, 1e-12, "SubmitOrder should return the remaining amount of a %s", tc.name)
			assert.ErrorIsf(t, submitted.SubmissionError, tc.submission, "SubmitOrder should return the submission error of a %s", tc.name)
			if tc.refusal != "" {
				assert.ErrorContains(t, submitted.SubmissionError, tc.refusal, "SubmitOrder should report which child was rejected")
			}
		})
	}
	_, err = newTradingServerExchange(t, nil, respondWith(`{"status":"err","response":"Insufficient margin to place order."}`)).SubmitOrder(t.Context(), limit)
	assert.ErrorIs(t, err, errActionResponse, "SubmitOrder should return a rejected action")
	failed := newUnavailableServerExchange(t)
	failed.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
	_, err = failed.SubmitOrder(t.Context(), limit)
	assert.ErrorIs(t, err, request.ErrBadStatus, "SubmitOrder should return an action failure")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if !mockTests || e.HTTPRecording {
		skipLiveWithoutPrivateKey(t, e)
	}
	resting := restingOrderSubmission(t)
	result, err = e.SubmitOrder(t.Context(), resting)
	require.NoError(t, err, "SubmitOrder must not error for a resting limit order")
	cancelOnCleanup(t, resting.ClientOrderID)
	if mockTests && !e.HTTPRecording {
		exp = &order.SubmitResponse{
			Exchange:        e.Name,
			Type:            order.Limit,
			Side:            order.Buy,
			Pair:            perpetualPair,
			AssetType:       asset.PerpetualContract,
			TimeInForce:     order.GoodTillCancel,
			Price:           85000,
			Amount:          0.001,
			RemainingAmount: 0.001,
			ClientOrderID:   testClientOrderID,
			Status:          order.New,
			OrderID:         strconv.FormatUint(testOrderID, 10),
			Date:            result.Date,
			LastUpdated:     result.LastUpdated,
		}
		assert.Equal(t, exp, result, "SubmitOrder should return the resting limit order")
	} else {
		assert.Equal(t, order.New, result.Status, "SubmitOrder should leave the limit order resting")
		assert.NotEmpty(t, result.OrderID, "SubmitOrder should return the limit order's ID")
	}

	mapping, mid := perpetualTestMarket(t)
	market := &order.Submit{Exchange: e.Name, Type: order.Market, Side: order.Buy, Pair: perpetualPair, AssetType: asset.PerpetualContract, Amount: liveOrderSize(mid, mapping.sizeDecimals), SlippageTolerance: liveMarketOrderSlippage}
	result, err = e.SubmitOrder(t.Context(), market)
	require.NoError(t, err, "SubmitOrder must not error for a market order")
	if !mockTests || e.HTTPRecording {
		// The market buy changes the account's position, so its fill is sold back when the test ends
		filled := result.Amount - result.RemainingAmount
		t.Cleanup(func() {
			closing := &order.Submit{Exchange: e.Name, Type: order.Market, Side: order.Sell, Pair: perpetualPair, AssetType: asset.PerpetualContract, Amount: filled, SlippageTolerance: liveMarketOrderSlippage}
			_, err := e.SubmitOrder(context.WithoutCancel(t.Context()), closing)
			assert.NoError(t, err, "SubmitOrder should sell back the test market order's fill")
		})
		assert.Positive(t, result.AverageExecutedPrice, "SubmitOrder should return the market order's average price")
		return
	}
	exp = &order.SubmitResponse{
		Exchange:             e.Name,
		Type:                 order.Market,
		Side:                 order.Buy,
		Pair:                 perpetualPair,
		AssetType:            asset.PerpetualContract,
		TimeInForce:          order.ImmediateOrCancel,
		Price:                86670,
		Amount:               0.00013,
		AverageExecutedPrice: 85813,
		Status:               order.Filled,
		OrderID:              "566563303542",
		Date:                 result.Date,
		LastUpdated:          result.LastUpdated,
	}
	assert.Equal(t, exp, result, "SubmitOrder should return the filled market order, bounded above the mid price by the slippage tolerance")
}

func TestModifyOrder(t *testing.T) {
	t.Parallel()
	_, err := e.ModifyOrder(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrModifyOrderIsNil, "ModifyOrder must reject a nil modification")

	const openOrderStatus = `{"status":"order","order":{"order":{"coin":"BTC","side":"B","limitPx":"100","sz":"1","origSz":"2","oid":7,"timestamp":1791275926947,"isTrigger":false,"triggerPx":"0","reduceOnly":true,"orderType":"Limit","tif":"Gtc","cloid":"0x00000000000000000000000000000001"},"status":"open","statusTimestamp":1791275930650}}`
	watchOnly := newTradingServerExchange(t, nil, nil)
	sharedtestvalues.SetTestCredentials(watchOnly, &accounts.Credentials{Key: testAccountAddress})
	_, err = watchOnly.ModifyOrder(t.Context(), &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract})
	require.ErrorIs(t, err, request.ErrAuthRequestFailed, "ModifyOrder must require a private key")
	// The wrapper standards modify an IOC limit order with a watch-only address, which accepts only the credential failure
	_, err = watchOnly.ModifyOrder(t.Context(), &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract, Type: order.Limit, TimeInForce: order.ImmediateOrCancel})
	require.ErrorIs(t, err, request.ErrAuthRequestFailed, "ModifyOrder must check the credentials before the modification")

	// An unavailable server fails every request, so these errors prove the modification is checked before any request
	unavailable := newUnavailableServerExchange(t)
	// The cases share unavailable in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name   string
		modify *order.Modify
		err    error
	}{
		{name: "invalid order ID", modify: &order.Modify{OrderID: "bad", Pair: perpetualPair, AssetType: asset.PerpetualContract}, err: order.ErrOrderIDNotSet},
		{name: "zero order ID", modify: &order.Modify{OrderID: "0", Pair: perpetualPair, AssetType: asset.PerpetualContract}, err: order.ErrOrderIDNotSet},
		{name: "client order ID as the order ID", modify: &order.Modify{OrderID: "0x00000000000000000000000000000001", Pair: perpetualPair, AssetType: asset.PerpetualContract}, err: order.ErrOrderIDNotSet},
		{name: "invalid client order ID", modify: &order.Modify{ClientOrderID: "invalid", Pair: perpetualPair, AssetType: asset.PerpetualContract}, err: errClientOrderIDInvalid},
		{name: "client order ID that reads as an order ID", modify: &order.Modify{ClientOrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract}, err: errClientOrderIDInvalid},
		{name: "market order", modify: &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract, Type: order.Market}, err: order.ErrUnsupportedOrderType},
		{name: "stop market order", modify: &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract, Type: order.StopMarket}, err: errModifyOrderTypeUnsupported},
		{name: "immediate or cancel", modify: &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract, TimeInForce: order.ImmediateOrCancel}, err: order.ErrUnsupportedTimeInForce},
		{name: "fill or kill", modify: &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract, TimeInForce: order.FillOrKill}, err: order.ErrUnsupportedTimeInForce},
		{name: "trigger price", modify: &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract, TriggerPrice: 90}, err: errRiskManagementUnsupported},
		{name: "slippage tolerance", modify: &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract, SlippageTolerance: 0.01}, err: errSlippageUnsupported},
		{name: "negative slippage tolerance beside a spot order's new price", modify: &order.Modify{OrderID: "7", Pair: spotPair, AssetType: asset.Spot, Price: 101, SlippageTolerance: -0.01}, err: errSlippageUnsupported},
		{name: "take profit", modify: &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract, RiskManagementModes: order.RiskManagementModes{TakeProfit: order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 110}}}, err: errRiskManagementUnsupported},
		{name: "stop loss", modify: &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract, RiskManagementModes: order.RiskManagementModes{StopLoss: order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 90}}}, err: errRiskManagementUnsupported},
		{name: "stop entry", modify: &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract, RiskManagementModes: order.RiskManagementModes{StopEntry: order.RiskManagement{Enabled: true, Price: 90}}}, err: errRiskManagementUnsupported},
		{name: "stop loss without a price", modify: &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract, RiskManagementModes: order.RiskManagementModes{StopLoss: order.RiskManagement{Enabled: true}}}, err: errRiskManagementUnsupported},
		{name: "any side", modify: &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract, Side: order.AnySide}, err: order.ErrSideIsInvalid},
		{name: "close position side", modify: &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract, Side: order.ClosePosition}, err: order.ErrSideIsInvalid},
		{name: "could not buy side", modify: &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract, Side: order.CouldNotBuy}, err: order.ErrSideIsInvalid},
		{name: "missing data side", modify: &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract, Side: order.MissingData}, err: order.ErrSideIsInvalid},
		{name: "invalid new client order ID", modify: &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract, NewClientOrderID: "invalid"}, err: errClientOrderIDInvalid},
		{name: "invalid new client order ID beside a client order ID", modify: &order.Modify{ClientOrderID: testClientOrderID, Pair: perpetualPair, AssetType: asset.PerpetualContract, NewClientOrderID: "invalid"}, err: errClientOrderIDInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := unavailable.ModifyOrder(t.Context(), tc.modify)
			assert.ErrorIsf(t, err, tc.err, "ModifyOrder should reject %+v before any request", tc.modify)
		})
	}
	// These pass the checks and fail only at the order lookup; they share unavailable in order, so each also checks
	// that a call keeps nothing from the last
	for _, side := range []order.Side{order.Bid, order.Ask, order.Long, order.Short} {
		t.Run(side.String(), func(t *testing.T) {
			_, err := unavailable.ModifyOrder(t.Context(), &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract, Side: side})
			assert.ErrorIsf(t, err, request.ErrBadStatus, "ModifyOrder should accept the %s side and look the order up", side)
		})
	}
	_, err = unavailable.ModifyOrder(t.Context(), &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract, RiskManagementModes: order.RiskManagementModes{TakeProfit: order.RiskManagement{TriggerPriceType: order.MarkPrice, Price: 110}}})
	assert.ErrorIs(t, err, request.ErrBadStatus, "ModifyOrder should accept a take profit that is not enabled and look the order up")
	_, err = newTradingServerExchange(t, map[string]string{"orderStatus": openOrderStatus, "frontendOpenOrders": listedOpenOrder(openOrderStatus)}, nil).ModifyOrder(t.Context(), &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract, Amount: 1.000001})
	assert.ErrorIs(t, err, errSizePrecision, "ModifyOrder should reject a size beyond the market's precision")
	_, err = newTradingServerExchange(t, map[string]string{"orderStatus": openOrderStatus, "frontendOpenOrders": listedOpenOrder(openOrderStatus)}, nil).ModifyOrder(t.Context(), &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract, Amount: 1})
	assert.ErrorIs(t, err, order.ErrAmountIsInvalid, "ModifyOrder should reject an amount the executed size already reaches")
	_, err = unavailable.ModifyOrder(t.Context(), &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract})
	assert.ErrorIs(t, err, request.ErrBadStatus, "ModifyOrder should return an order status failure")
	const triggerOrderStatus = `{"status":"order","order":{"order":{"coin":"BTC","side":"A","limitPx":"80","sz":"1","origSz":"1","oid":12,"timestamp":1791275926947,"isTrigger":true,"triggerPx":"90","reduceOnly":true,"orderType":"Stop Market","tif":null},"status":"open","statusTimestamp":1791275930650}}`
	triggerOrder := newTradingServerExchange(t, map[string]string{"orderStatus": triggerOrderStatus, "frontendOpenOrders": listedOpenOrder(triggerOrderStatus)}, nil)
	_, err = triggerOrder.ModifyOrder(t.Context(), &order.Modify{OrderID: "12", Pair: perpetualPair, AssetType: asset.PerpetualContract})
	assert.ErrorIs(t, err, errModifyOrderTypeUnsupported, "ModifyOrder should reject a trigger order, which only always-place modifies replace")
	for _, orderType := range []string{"Stop Market", "Stop Limit", "Take Profit Market", "Take Profit Limit", "Trailing Stop Market"} {
		t.Run(orderType+" asked to become a limit order", func(t *testing.T) {
			t.Parallel()
			status := strings.Replace(triggerOrderStatus, `"orderType":"Stop Market"`, `"orderType":"`+orderType+`"`, 1)
			ex := newTradingServerExchange(t, map[string]string{"orderStatus": status, "frontendOpenOrders": listedOpenOrder(status)}, func(map[string]any) string {
				assert.Failf(t, "ModifyOrder should send nothing", "a replacement request should not be sent for a %s order", orderType)
				return ""
			})
			_, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "12", Pair: perpetualPair, AssetType: asset.PerpetualContract, Type: order.Limit, Price: 85})
			assert.ErrorIsf(t, err, errModifyOrderTypeUnsupported, "ModifyOrder should reject a %s order asked to become a limit order", orderType)
		})
	}
	t.Run("order only openOrders lists asked to become a limit order", func(t *testing.T) {
		t.Parallel()
		// frontendOpenOrders returns only 100 orders for an account with very many
		listed := make([]string, 100)
		for i := range listed {
			listed[i] = `{"coin":"BTC","side":"B","limitPx":"90","sz":"1","origSz":"1","oid":` + strconv.Itoa(1000+i) + `,"timestamp":1791275926947,"orderType":"Limit","tif":"Gtc"}`
		}
		ex := newTradingServerExchange(t, map[string]string{
			"orderStatus":        `{"status":"unknownOid"}`,
			"frontendOpenOrders": "[" + strings.Join(listed, ",") + "]",
			"openOrders":         `[{"coin":"BTC","side":"A","limitPx":"80","sz":"1","origSz":"1","oid":12,"timestamp":1791275926947,"reduceOnly":true}]`,
		}, func(map[string]any) string {
			assert.Fail(t, "ModifyOrder should send no replacement for an order whose type it cannot read")
			return ""
		})
		_, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "12", Pair: perpetualPair, AssetType: asset.PerpetualContract, Type: order.Limit, Price: 85})
		assert.ErrorIs(t, err, errModifyOrderTypeUnsupported, "ModifyOrder should reject an order only openOrders lists, whose type it cannot read")
	})
	t.Run("order partly filled between the two listings", func(t *testing.T) {
		t.Parallel()
		// openOrders is read after a frontendOpenOrders reply of 100 orders or more
		const row = `{"coin":"BTC","side":"B","limitPx":"100","sz":"1","origSz":"2","oid":7,"timestamp":1791275926947,"reduceOnly":true,"cloid":"0x00000000000000000000000000000001"`
		earlier, later := make([]string, maximumFrontendOpenOrders), make([]string, maximumFrontendOpenOrders)
		for i := range earlier {
			later[i] = strings.Replace(row, `"oid":7`, `"oid":`+strconv.Itoa(7+i), 1)
			earlier[i] = later[i] + `,"orderType":"Limit","tif":"Gtc"}`
			later[i] += "}"
		}
		later[0] = strings.Replace(later[0], `"sz":"1"`, `"sz":"0.4"`, 1)
		var action string
		ex := newTradingServerExchange(t, map[string]string{
			"orderStatus":        openOrderStatus,
			"frontendOpenOrders": `[` + strings.Join(earlier, ",") + `]`,
			"openOrders":         `[` + strings.Join(later, ",") + `]`,
		}, captureAction(t, &action, statusesResponse("order", `{"resting":{"oid":1200}}`)))
		_, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract, Amount: 2})
		require.NoError(t, err, "ModifyOrder must not error for an order partly filled between the two listings")
		assert.JSONEq(t, `{"type":"batchModify","modifies":[{"oid":7,"order":{"a":0,"b":true,"p":"100","s":"0.4","r":true,"t":{"limit":{"tif":"Gtc"}},"c":"0x00000000000000000000000000000001"}}]}`, action, "ModifyOrder should send the size left in the second listing")
	})
	_, err = newTradingServerExchange(t, map[string]string{"orderStatus": `{"status":"unknownOid"}`, "frontendOpenOrders": `[]`}, nil).ModifyOrder(t.Context(), &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract})
	assert.ErrorIs(t, err, order.ErrOrderNotFound, "ModifyOrder should report an unknown order")
	for _, tc := range []struct {
		name, status string
		pair         currency.Pair
		a            asset.Item
		err          error
	}{
		{name: "an order of another pair", status: openOrderStatus, pair: testBuilderPair, a: asset.PerpetualContract, err: order.ErrOrderNotFound},
		{name: "an order of another asset", status: openOrderStatus, pair: perpetualPair, a: asset.Spot, err: order.ErrOrderNotFound},
		{name: "a cancelled order with size left", status: strings.Replace(openOrderStatus, `"status":"open"`, `"status":"canceled"`, 1), pair: perpetualPair, a: asset.PerpetualContract, err: errOrderNotModifiable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTradingServerExchange(t, map[string]string{"orderStatus": tc.status, "frontendOpenOrders": listedOpenOrder(openOrderStatus)}, nil)
			_, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "7", Pair: tc.pair, AssetType: tc.a})
			assert.ErrorIsf(t, err, tc.err, "ModifyOrder should refuse %s", tc.name)
		})
	}
	filledOrder := strings.Replace(strings.Replace(openOrderStatus, `"sz":"1"`, `"sz":"0"`, 1), `"status":"open"`, `"status":"filled"`, 1)
	filled, requests := newCountingServerExchange(t, map[string]string{"orderStatus": filledOrder})
	sharedtestvalues.SetTestCredentials(filled, &accounts.Credentials{Key: testAccountAddress, Secret: testPrivateKey})
	filled.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping, testBuilderMapping})
	_, err = filled.ModifyOrder(t.Context(), &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract})
	assert.ErrorIs(t, err, errOrderNotModifiable, "ModifyOrder should reject a filled order")
	assert.NotContains(t, requests(), "userFillsByTime:", "ModifyOrder should not read the fills of the order it looks up")

	var action string
	explicit := newTradingServerExchange(t, map[string]string{"orderStatus": openOrderStatus, "frontendOpenOrders": listedOpenOrder(openOrderStatus)}, captureAction(t, &action, statusesResponse("order", `{"resting":{"oid":8}}`)))
	before := time.Now()
	result, err := explicit.ModifyOrder(t.Context(), &order.Modify{
		OrderID:          "7",
		Pair:             currency.NewBTCUSDC(),
		AssetType:        asset.PerpetualContract,
		Price:            101,
		Amount:           1.5,
		Side:             order.Sell,
		Type:             order.Limit,
		TimeInForce:      order.PostOnly,
		NewClientOrderID: "0x00000000000000000000000000000002",
	})
	require.NoError(t, err, "ModifyOrder must not error")
	assert.JSONEq(t, `{"type":"batchModify","modifies":[{"oid":7,"order":{"a":0,"b":false,"p":"101","s":"0.5","r":true,"t":{"limit":{"tif":"Alo"}},"c":"0x00000000000000000000000000000002"}}]}`, action, "ModifyOrder should send a replacement of the amount less the executed size")
	exp := &order.ModifyResponse{
		Exchange:        explicit.Name,
		OrderID:         "8",
		ClientOrderID:   "0x00000000000000000000000000000002",
		Pair:            currency.NewBTCUSDC(),
		Type:            order.Limit,
		Side:            order.Sell,
		Status:          order.New,
		AssetType:       asset.PerpetualContract,
		TimeInForce:     order.PostOnly,
		Price:           101,
		Amount:          0.5,
		RemainingAmount: 0.5,
		Date:            result.LastUpdated,
		LastUpdated:     result.LastUpdated,
	}
	assert.Equal(t, exp, result, "ModifyOrder should return the resting replacement")
	assert.WithinRange(t, result.LastUpdated, before, time.Now(), "ModifyOrder should time the replacement")

	for _, tc := range []struct {
		name, original, remaining string
		total, replacement        float64
		err                       error
	}{
		{name: "omitted total", original: "2", remaining: "1", replacement: 1},
		{name: "engine price only", original: "2", remaining: "1", total: 2, replacement: 1},
		{name: "unexecuted", original: "2", remaining: "2", total: 1.5, replacement: 1.5},
		{name: "below executed", original: "2", remaining: "1", total: 0.5, err: order.ErrAmountIsInvalid},
		{name: "equal executed", original: "2", remaining: "1", total: 1, err: order.ErrAmountIsInvalid},
		{name: "over precise total", original: "2", remaining: "1", total: 1.000001, err: errSizePrecision},
		{name: "over precise below executed", original: "2", remaining: "1", total: 0.000001, err: errSizePrecision},
		{name: "minimum remaining unit", original: "2", remaining: "1", total: 1.00001, replacement: 0.00001},
		{name: "scaled total below a whole unit", original: "2", remaining: "1", total: 1.00002, replacement: 0.00002},
		{name: "scaled total above a whole unit", original: "2", remaining: "1", total: 1.1, replacement: 0.1},
		{name: "floating subtraction residue", original: "0.3", remaining: "0.2", total: 0.3, replacement: 0.2},
		{name: "inherited floating subtraction residue", original: "0.3", remaining: "0.2", replacement: 0.2},
		{name: "a large order's floating subtraction residue", original: "10000.3", remaining: "0.1", total: 10000.3, replacement: 0.1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			status := strings.ReplaceAll(strings.ReplaceAll(openOrderStatus, `"origSz":"2"`, `"origSz":"`+tc.original+`"`), `"sz":"1"`, `"sz":"`+tc.remaining+`"`)
			var calls atomic.Int32
			ex := newTradingServerExchange(t, map[string]string{"orderStatus": status, "frontendOpenOrders": listedOpenOrder(status)}, func(action map[string]any) string {
				calls.Add(1)
				encoded, err := json.Marshal(action)
				assert.NoError(t, err, "Marshal should encode the replacement")
				assert.Contains(t, string(encoded), `"s":"`+strconv.FormatFloat(tc.replacement, 'f', -1, 64)+`"`, "ModifyOrder should send only the unexecuted requested size")
				return statusesResponse("order", `{"resting":{"oid":8}}`)
			})
			modified, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract, Price: 99, Amount: tc.total})
			require.ErrorIs(t, err, tc.err, "ModifyOrder must return the expected error")
			if tc.err != nil {
				if tc.err == order.ErrAmountIsInvalid {
					assert.ErrorContains(t, err, fmt.Sprintf("total %v does not exceed executed size 1", tc.total), "ModifyOrder should explain the total and executed size conflict")
				}
				assert.Zero(t, calls.Load(), "ModifyOrder should reject invalid totals before an exchange request")
				assert.Nil(t, modified, "ModifyOrder should return no invalid replacement")
				return
			}
			require.NotNil(t, modified, "ModifyOrder must return a replacement")
			assert.Equal(t, int32(1), calls.Load(), "ModifyOrder should send one replacement")
			assert.Equal(t, tc.replacement, modified.Amount, "ModifyOrder should report the replacement total")
			assert.Equal(t, tc.replacement, modified.RemainingAmount, "ModifyOrder should report the resting replacement size")
		})
	}

	// OrderManager defaults an omitted amount to the stored total; each replacement starts its own execution history.
	for _, tc := range []struct {
		name, remaining string
		exp             float64
	}{
		{name: "resting replacement", remaining: "1", exp: 1},
		{name: "partly filled replacement", remaining: "0.6", exp: 0.6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stored := &order.Detail{OrderID: "7", Amount: 2, ExecutedAmount: 1, RemainingAmount: 1}
			// The cases amend stored in turn, so they run in order
			for _, tc := range []struct {
				name        string
				status      string
				replacement uint64
				exp         float64
			}{
				{name: "first amendment", status: openOrderStatus, replacement: 8, exp: 1},
				{name: "second amendment", status: strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(openOrderStatus, `"origSz":"2"`, `"origSz":"1"`), `"sz":"1"`, `"sz":"`+tc.remaining+`"`), `"oid":7`, `"oid":8`), replacement: 9, exp: tc.exp},
			} {
				t.Run(tc.name, func(t *testing.T) {
					var replacementAction string
					ex := newTradingServerExchange(t, map[string]string{"orderStatus": tc.status, "frontendOpenOrders": listedOpenOrder(tc.status)}, captureAction(t, &replacementAction, statusesResponse("order", `{"resting":{"oid":`+strconv.FormatUint(tc.replacement, 10)+`}}`)))
					modified, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: stored.OrderID, Pair: perpetualPair, AssetType: asset.PerpetualContract, Price: 99, Amount: stored.Amount})
					require.NoError(t, err, "ModifyOrder must accept consecutive engine amendments")
					assert.Contains(t, replacementAction, `"s":"`+strconv.FormatFloat(tc.exp, 'f', -1, 64)+`"`, "ModifyOrder should subtract only the current venue order's execution")
					stored.UpdateOrderFromModifyResponse(modified)
					assert.Equal(t, strconv.FormatUint(tc.replacement, 10), stored.OrderID, "UpdateOrderFromModifyResponse should track the replacement ID")
					assert.Equal(t, tc.exp, stored.Amount, "UpdateOrderFromModifyResponse should track the replacement total")
				})
			}
		})
	}

	for _, tc := range []struct {
		name, action, clientOrderID string
		modify                      order.Modify
	}{
		{
			name:          "spot order resized by client order ID",
			modify:        order.Modify{ClientOrderID: "0xabcdef0123456789abcdef0123456789", Pair: spotPair, AssetType: asset.Spot, Amount: 3},
			action:        `{"oid":590283728884,"order":{"a":10107,"b":true,"p":"100","s":"3","r":false,"t":{"limit":{"tif":"Gtc"}},"c":"0xabcdef0123456789abcdef0123456789"}}`,
			clientOrderID: "0xabcdef0123456789abcdef0123456789",
		},
		{
			name:          "spot order resized by client order ID under a new one",
			modify:        order.Modify{ClientOrderID: "0xabcdef0123456789abcdef0123456789", NewClientOrderID: testClientOrderID, Pair: spotPair, AssetType: asset.Spot, Amount: 3},
			action:        `{"oid":590283728884,"order":{"a":10107,"b":true,"p":"100","s":"3","r":false,"t":{"limit":{"tif":"Gtc"}},"c":"` + testClientOrderID + `"}}`,
			clientOrderID: testClientOrderID,
		},
		{
			name:          "new client order ID with capital letters and a 0X prefix",
			modify:        order.Modify{OrderID: "7", NewClientOrderID: strings.ToUpper(testClientOrderID), Pair: perpetualPair, AssetType: asset.PerpetualContract},
			action:        `{"oid":7,"order":{"a":0,"b":true,"p":"100","s":"1","r":true,"t":{"limit":{"tif":"Gtc"}},"c":"` + testClientOrderID + `"}}`,
			clientOrderID: testClientOrderID,
		},
		{
			name:          "new client order ID with capital letters",
			modify:        order.Modify{OrderID: "7", NewClientOrderID: "0x" + strings.ToUpper(testClientOrderID[2:]), Pair: perpetualPair, AssetType: asset.PerpetualContract},
			action:        `{"oid":7,"order":{"a":0,"b":true,"p":"100","s":"1","r":true,"t":{"limit":{"tif":"Gtc"}},"c":"` + testClientOrderID + `"}}`,
			clientOrderID: testClientOrderID,
		},
		{
			name:          "order ID beside another order's client order ID",
			modify:        order.Modify{OrderID: "7", ClientOrderID: "0x00000000000000000000000000000099", Pair: perpetualPair, AssetType: asset.PerpetualContract, Price: 101},
			action:        `{"oid":7,"order":{"a":0,"b":true,"p":"101","s":"1","r":true,"t":{"limit":{"tif":"Gtc"}},"c":"0x00000000000000000000000000000001"}}`,
			clientOrderID: "0x00000000000000000000000000000001",
		},
		{
			name:   "order ID of an order without a client order ID beside another order's",
			modify: order.Modify{OrderID: "8", ClientOrderID: "0x00000000000000000000000000000099", Pair: perpetualPair, AssetType: asset.PerpetualContract, Price: 101},
			action: `{"oid":8,"order":{"a":0,"b":true,"p":"101","s":"1","r":true,"t":{"limit":{"tif":"Gtc"}}}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var sent string
			ex := newTradingServerExchange(t, map[string]string{
				"orderStatus": `{"status":"unknownOid"}`,
				"frontendOpenOrders": `[{"coin":"@107","side":"B","limitPx":"100","sz":"2","origSz":"2","oid":590283728884,"timestamp":1791275926947,"orderType":"Limit","tif":"Gtc","cloid":"0xabcdef0123456789abcdef0123456789"},` +
					`{"coin":"BTC","side":"A","limitPx":"104","sz":"3","origSz":"3","oid":19,"timestamp":1791275926947,"orderType":"Limit","tif":"Gtc","cloid":"0x00000000000000000000000000000099"},` +
					`{"coin":"BTC","side":"B","limitPx":"100","sz":"1","origSz":"1","oid":8,"timestamp":1791275926947,"reduceOnly":true,"orderType":"Limit","tif":"Gtc"},` + strings.TrimPrefix(listedOpenOrder(openOrderStatus), "["),
			}, captureAction(t, &sent, statusesResponse("order", `{"resting":{"oid":590283728885}}`)))
			modified, err := ex.ModifyOrder(t.Context(), &tc.modify)
			require.NoErrorf(t, err, "ModifyOrder must not error for %s", tc.name)
			assert.JSONEqf(t, `{"type":"batchModify","modifies":[`+tc.action+`]}`, sent, "ModifyOrder should replace the order it read for %s", tc.name)
			assert.Equalf(t, "590283728885", modified.OrderID, "ModifyOrder should return the replacement's order ID for %s", tc.name)
			assert.Equalf(t, tc.modify.AssetType, modified.AssetType, "ModifyOrder should return the replacement's asset for %s", tc.name)
			assert.Equalf(t, tc.clientOrderID, modified.ClientOrderID, "ModifyOrder should return the replacement's client order ID for %s", tc.name)
		})
	}

	action = ""
	inherited := newTradingServerExchange(t, map[string]string{"orderStatus": openOrderStatus, "frontendOpenOrders": listedOpenOrder(openOrderStatus)}, captureAction(t, &action, statusesResponse("order", `{"resting":{"oid":8}}`)))
	result, err = inherited.ModifyOrder(t.Context(), &order.Modify{ClientOrderID: "0X00000000000000000000000000000001", Pair: perpetualPair, AssetType: asset.PerpetualContract})
	require.NoError(t, err, "ModifyOrder must not error by client order ID")
	assert.JSONEq(t, `{"type":"batchModify","modifies":[{"oid":7,"order":{"a":0,"b":true,"p":"100","s":"1","r":true,"t":{"limit":{"tif":"Gtc"}},"c":"0x00000000000000000000000000000001"}}]}`, action, "ModifyOrder should replace the order with its own remaining size and fields")
	assert.Equal(t, "8", result.OrderID, "ModifyOrder should return the order ID")
	assert.Equal(t, "0x00000000000000000000000000000001", result.ClientOrderID, "ModifyOrder should return the client order ID the replacement keeps")
	assert.Equal(t, 100.0, result.Price, "ModifyOrder should return the price of an order it does not reprice")

	// Serial, so the cases run before the ModifyOrder calls that follow
	for _, tc := range []struct {
		name      string
		status    string
		exp       order.Status
		remaining float64
		err       error
	}{
		{name: "full fill", status: `{"filled":{"oid":7,"totalSz":"1","avgPx":"100"}}`, exp: order.Filled},
		{name: "partial fill", status: `{"filled":{"oid":7,"totalSz":"0.4","avgPx":"100"}}`, exp: order.PartiallyFilledCancelled, remaining: 0.6},
		{name: "over-reported fill", status: `{"filled":{"oid":7,"totalSz":"2","avgPx":"100"}}`, err: errInvalidFilledSize},
		{name: "fill beyond the market's precision", status: `{"filled":{"oid":7,"totalSz":"0.400001","avgPx":"100"}}`, err: errInvalidFilledSize},
		{name: "rejected modification", status: `{"error":"Cannot modify canceled or filled order"}`, err: order.ErrUnableToPlaceOrder},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex := newTradingServerExchange(t, map[string]string{"orderStatus": openOrderStatus, "frontendOpenOrders": listedOpenOrder(openOrderStatus)}, respondWith(statusesResponse("order", tc.status)))
			modified, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract})
			if tc.err != nil {
				assert.ErrorIsf(t, err, tc.err, "ModifyOrder should reject status %s", tc.status)
				return
			}
			require.NoErrorf(t, err, "ModifyOrder must not error for status %s", tc.status)
			assert.Equalf(t, tc.exp, modified.Status, "ModifyOrder should derive the status of %s", tc.status)
			assert.InDeltaf(t, tc.remaining, modified.RemainingAmount, 1e-12, "ModifyOrder should derive the remaining amount of %s", tc.status)
		})
	}
	t.Run("an API wallet's key", func(t *testing.T) {
		t.Parallel()
		ex := newTradingServerExchange(t, map[string]string{"orderStatus": openOrderStatus, "frontendOpenOrders": listedOpenOrder(openOrderStatus)}, respondWith(statusesResponse("order", `{"resting":{"oid":8}}`)))
		sharedtestvalues.SetTestCredentials(ex, agentCredentials())
		modified, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract})
		require.NoError(t, err, "ModifyOrder must not error with an approved API wallet's key")
		assert.Equal(t, "8", modified.OrderID, "ModifyOrder should replace an order with an approved API wallet's key")
	})
	t.Run("a replacement filled at once", func(t *testing.T) {
		t.Parallel()
		ex := newTradingServerExchange(t, map[string]string{"orderStatus": openOrderStatus, "frontendOpenOrders": listedOpenOrder(openOrderStatus)}, respondWith(statusesResponse("order", `{"filled":{"oid":8,"totalSz":"1","avgPx":"100"}}`)))
		modified, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract})
		require.NoError(t, err, "ModifyOrder must not error for a replacement filled at once")
		assert.Equal(t, "8", modified.OrderID, "ModifyOrder should return the order ID of a replacement filled at once")
		assert.Equal(t, "0x00000000000000000000000000000001", modified.ClientOrderID, "ModifyOrder should return the client order ID of a replacement filled at once")
	})
	// A rejected replacement can leave the order cancelled. The cases assign the test's err and run before the
	// ModifyOrder calls that follow, so they run in order
	for _, rejection := range []string{"Post only order would have immediately matched, bbo was 99.9@100.", "Cannot modify canceled or filled order"} {
		t.Run(subtestName(rejection), func(t *testing.T) {
			_, err = newTradingServerExchange(t, map[string]string{"orderStatus": openOrderStatus, "frontendOpenOrders": listedOpenOrder(openOrderStatus)}, respondWith(statusesResponse("order", `{"error":"`+rejection+`"}`))).ModifyOrder(t.Context(), &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract, Price: 101})
			assert.ErrorIsf(t, err, order.ErrUnableToPlaceOrder, "ModifyOrder should return ErrUnableToPlaceOrder for rejection %s", rejection)
			assert.ErrorContainsf(t, err, rejection, "ModifyOrder should keep rejection %s", rejection)
			assert.ErrorContainsf(t, err, "order 7 may no longer be open", "ModifyOrder should say rejection %s can leave the order cancelled", rejection)
		})
	}
	// The cases assign the test's err and run before the ModifyOrder calls that follow, so they run in order
	for _, tc := range []struct {
		name, orderID, clientOrderID, newClientOrderID, exp string
	}{
		{name: "order ID", orderID: "7", exp: "7"},
		{name: "order ID beside a client order ID", orderID: "7", clientOrderID: "0x00000000000000000000000000000099", exp: "7"},
		{name: "order ID with a new client order ID", orderID: "7", newClientOrderID: "0x00000000000000000000000000000002", exp: "7"},
		{name: "client order ID", clientOrderID: "0X00000000000000000000000000000001", exp: "0x00000000000000000000000000000001"},
		{name: "client order ID with a new client order ID", clientOrderID: "0X00000000000000000000000000000001", newClientOrderID: "0x00000000000000000000000000000002", exp: "0x00000000000000000000000000000001"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			action = ""
			_, err = newTradingServerExchange(t, map[string]string{"orderStatus": openOrderStatus, "frontendOpenOrders": listedOpenOrder(openOrderStatus)}, captureAction(t, &action, statusesResponse("order", `{"error":"Post only order would have immediately matched, bbo was 99.9@100."}`))).ModifyOrder(t.Context(), &order.Modify{OrderID: tc.orderID, ClientOrderID: tc.clientOrderID, NewClientOrderID: tc.newClientOrderID, Pair: perpetualPair, AssetType: asset.PerpetualContract, Price: 101})
			assert.ErrorContainsf(t, err, "order "+tc.exp+" may no longer be open", "ModifyOrder should name the amended order for order ID %q, client order ID %q and new client order ID %q", tc.orderID, tc.clientOrderID, tc.newClientOrderID)
			assert.Containsf(t, action, `"modifies":[{"oid":7,`, "ModifyOrder should replace the order it read for order ID %q, client order ID %q and new client order ID %q", tc.orderID, tc.clientOrderID, tc.newClientOrderID)
		})
	}
	_, err = newTradingServerExchange(t, map[string]string{"orderStatus": openOrderStatus, "frontendOpenOrders": listedOpenOrder(openOrderStatus)}, respondWith(statusesResponse("order"))).ModifyOrder(t.Context(), &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract})
	assert.ErrorIs(t, err, errActionStatusCount, "ModifyOrder should reject a response without a status")
	_, err = newTradingServerExchange(t, map[string]string{"orderStatus": openOrderStatus, "frontendOpenOrders": listedOpenOrder(openOrderStatus)}, respondWith(`{"status":"err","response":"modify failed"}`)).ModifyOrder(t.Context(), &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract})
	assert.ErrorIs(t, err, errActionResponse, "ModifyOrder should return a rejected action")

	// The engine fills a price-only amendment's amount with the order's total, of which only what is left is replaced
	action = ""
	partlyFilled := newTradingServerExchange(t, map[string]string{"orderStatus": partlyFilledOrderStatus, "frontendOpenOrders": partlyFilledOpenOrders}, captureAction(t, &action, statusesResponse("order", `{"resting":{"oid":590283728885}}`)))
	result, err = partlyFilled.ModifyOrder(t.Context(), &order.Modify{OrderID: "590283728884", Pair: perpetualPair, AssetType: asset.PerpetualContract, Price: 77549, Amount: 0.10316})
	require.NoError(t, err, "ModifyOrder must not error for a partly filled order")
	assert.JSONEq(t, `{"type":"batchModify","modifies":[{"oid":590283728884,"order":{"a":0,"b":false,"p":"77549","s":"0.103","r":false,"t":{"limit":{"tif":"Alo"}},"c":"0x3431564378e884e0000000008ab21bc4"}}]}`, action, "ModifyOrder should replace only what is left of a partly filled order")
	assert.Equal(t, 0.103, result.Amount, "ModifyOrder should report the replacement size")

	t.Run("an order amended", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("The recorded order is not the account's, so Hyperliquid would refuse to amend it")
		}
		result, err := e.ModifyOrder(t.Context(), &order.Modify{OrderID: strconv.FormatUint(testOrderID, 10), Pair: perpetualPair, AssetType: asset.PerpetualContract, Price: 84000})
		require.NoError(t, err, "ModifyOrder must not error")
		exp := &order.ModifyResponse{
			Exchange:        e.Name,
			OrderID:         "566563303537",
			ClientOrderID:   testClientOrderID,
			Pair:            perpetualPair,
			Type:            order.Limit,
			Side:            order.Buy,
			Status:          order.New,
			AssetType:       asset.PerpetualContract,
			TimeInForce:     order.PostOnly,
			Price:           84000,
			Amount:          0.001,
			RemainingAmount: 0.001,
			Date:            result.LastUpdated,
			LastUpdated:     result.LastUpdated,
		}
		assert.Equal(t, exp, result, "ModifyOrder should return the replacement order")
	})
	t.Run("an order Hyperliquid does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex := e
		var action string
		if mockTests {
			ex = newTradingServerExchange(t, map[string]string{"orderStatus": `{"status":"unknownOid"}`, "frontendOpenOrders": `[]`}, captureAction(t, &action, statusesResponse("order", `{"error":"`+finishedOrderAmendRefusal+`"}`)))
		} else {
			skipLiveWithoutPrivateKey(t, e)
		}
		_, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "1", Pair: perpetualPair, AssetType: asset.PerpetualContract, Price: 42000})
		assert.ErrorIs(t, err, order.ErrOrderNotFound, "ModifyOrder should report an order Hyperliquid does not know as not found")
		assert.Empty(t, action, "ModifyOrder should send no amendment for an order Hyperliquid does not know")
	})
}

func TestValidateModifiableOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		orderType   order.Type
		timeInForce order.TimeInForce
		err         error
	}{
		{name: "limit", orderType: order.Limit},
		{name: "good till cancel limit", orderType: order.Limit, timeInForce: order.GoodTillCancel},
		{name: "post only limit", orderType: order.Limit, timeInForce: order.PostOnly},
		{name: "market", orderType: order.Market, err: errModifyOrderTypeUnsupported},
		{name: "stop market", orderType: order.StopMarket, err: order.ErrUnsupportedOrderType},
		{name: "immediate or cancel limit", orderType: order.Limit, timeInForce: order.ImmediateOrCancel, err: errModifyOrderTypeUnsupported},
		{name: "fill or kill limit", orderType: order.Limit, timeInForce: order.FillOrKill, err: order.ErrUnsupportedTimeInForce},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, validateModifiableOrder(tc.orderType, tc.timeInForce), tc.err, "validateModifiableOrder should return the expected error for a %s %s order", tc.orderType, tc.timeInForce)
		})
	}
}

func TestCancelOrder(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, e.CancelOrder(t.Context(), nil), order.ErrCancelOrderIsNil, "CancelOrder must reject a nil cancel")
	require.ErrorIs(t, e.CancelOrder(t.Context(), &order.Cancel{OrderID: "bad", Pair: perpetualPair, AssetType: asset.PerpetualContract}), order.ErrOrderIDNotSet, "CancelOrder must reject an invalid order ID")
	t.Run("orders cancelled", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("The recorded orders are not the account's, so Hyperliquid would refuse to cancel them")
		}
		assert.NoError(t, e.CancelOrder(t.Context(), &order.Cancel{OrderID: strconv.FormatUint(testOrderID, 10), Pair: perpetualPair, AssetType: asset.PerpetualContract}), "CancelOrder should cancel an order by its order ID")
		assert.NoError(t, e.CancelOrder(t.Context(), &order.Cancel{ClientOrderID: testClientOrderID, Pair: perpetualPair, AssetType: asset.PerpetualContract}), "CancelOrder should cancel an order by its client order ID")
	})
	for _, tc := range []struct {
		name   string
		cancel order.Cancel
		action string
	}{
		{name: "an order ID Hyperliquid does not know", cancel: order.Cancel{OrderID: "1", Pair: perpetualPair, AssetType: asset.PerpetualContract}, action: `{"type":"cancel","cancels":[{"a":0,"o":1}]}`},
		{name: "a client order ID Hyperliquid does not know", cancel: order.Cancel{ClientOrderID: unusedClientOrderID, Pair: perpetualPair, AssetType: asset.PerpetualContract}, action: `{"type":"cancelByCloid","cancels":[{"asset":0,"cloid":"` + unusedClientOrderID + `"}]}`},
		{name: "a limit order's ID Hyperliquid does not know", cancel: order.Cancel{OrderID: "1", Type: order.Limit, Pair: perpetualPair, AssetType: asset.PerpetualContract}, action: `{"type":"cancel","cancels":[{"a":0,"o":1}],"f":true}`},
		{name: "a limit order's client order ID Hyperliquid does not know", cancel: order.Cancel{ClientOrderID: unusedClientOrderID, Type: order.Limit, Pair: perpetualPair, AssetType: asset.PerpetualContract}, action: `{"type":"cancelByCloid","cancels":[{"asset":0,"cloid":"` + unusedClientOrderID + `"}],"f":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
			ex := e
			var action string
			if mockTests {
				ex = newTradingServerExchange(t, nil, captureAction(t, &action, statusesResponse("cancel", `{"error":"`+unknownOrderRefusal+`"}`)))
			} else {
				skipLiveWithoutPrivateKey(t, e)
			}
			err := ex.CancelOrder(t.Context(), &tc.cancel)
			require.ErrorIs(t, err, errActionResponse, "CancelOrder must return Hyperliquid's refusal")
			assertRefusedFor(t, []string{err.Error()}, []string{unknownOrderRefusal}, "CancelOrder")
			if mockTests {
				assert.JSONEq(t, tc.action, action, "CancelOrder should send the identifier, with the fast flag only for a limit order")
			}
		})
	}

	// The fields Hyperliquid gives a trigger order, and those it gives one that has triggered and rests on the book
	const untriggered = `"isTrigger":true,"triggerPx":"90","triggerCondition":"Price below 90","tif":null`
	const triggered = `"isTrigger":false,"triggerPx":"0.0","triggerCondition":"Triggered","tif":"Gtc"`
	for _, tc := range []struct {
		name, orderType, fields string
		exp                     string
	}{
		{name: "a limit order", orderType: "Limit", fields: `"isTrigger":false,"triggerPx":"0.0","triggerCondition":"N/A","tif":"Gtc"`, exp: `{"type":"cancel","cancels":[{"a":0,"o":7}],"f":true}`},
		{name: "a stop market order", orderType: "Stop Market", fields: untriggered, exp: `{"type":"cancel","cancels":[{"a":0,"o":7}]}`},
		{name: "a stop limit order", orderType: "Stop Limit", fields: untriggered, exp: `{"type":"cancel","cancels":[{"a":0,"o":7}]}`},
		{name: "a take profit market order", orderType: "Take Profit Market", fields: untriggered, exp: `{"type":"cancel","cancels":[{"a":0,"o":7}]}`},
		{name: "a take profit limit order", orderType: "Take Profit Limit", fields: untriggered, exp: `{"type":"cancel","cancels":[{"a":0,"o":7}]}`},
		{name: "a trailing stop order", orderType: "Trailing Stop Market", fields: untriggered, exp: `{"type":"cancel","cancels":[{"a":0,"o":7}]}`},
		{name: "a triggered stop limit order", orderType: "Stop Limit", fields: triggered, exp: `{"type":"cancel","cancels":[{"a":0,"o":7}]}`},
		{name: "a triggered take profit limit order", orderType: "Take Profit Limit", fields: triggered, exp: `{"type":"cancel","cancels":[{"a":0,"o":7}]}`},
	} {
		t.Run(tc.name+" GetActiveOrders returned", func(t *testing.T) {
			t.Parallel()
			var action string
			listed := `[{"coin":"BTC","side":"A","limitPx":"80","sz":"1","origSz":"1","oid":7,"cloid":"` + testClientOrderID + `","timestamp":1791275926947,"orderType":"` + tc.orderType + `",` + tc.fields + `}]`
			ex := newTradingServerExchange(t, map[string]string{"frontendOpenOrders": listed}, captureAction(t, &action, statusesResponse("cancel", `"success"`)))
			orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.PerpetualContract, Pairs: currency.Pairs{perpetualPair}, Side: order.AnySide, Type: order.AnyType})
			require.NoError(t, err, "GetActiveOrders must not error")
			require.Len(t, orders, 1, "GetActiveOrders must return the order")
			cancel, err := orders[0].DeriveCancel()
			require.NoError(t, err, "DeriveCancel must not error")
			require.NoError(t, ex.CancelOrder(t.Context(), cancel), "CancelOrder must not error")
			assert.JSONEqf(t, tc.exp, action, "CancelOrder should cancel %s fast only when it cannot be a trigger order", tc.name)
		})
	}
}

func TestCancelBatchOrders(t *testing.T) {
	t.Parallel()
	for name, cancels := range map[string][]order.Cancel{"no list": nil, "an empty list": {}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := e.CancelBatchOrders(t.Context(), cancels)
			assert.ErrorIs(t, err, order.ErrCancelOrderIsNil, "CancelBatchOrders should require a cancel")
		})
	}
	_, err := e.CancelBatchOrders(t.Context(), []order.Cancel{{ClientOrderID: "invalid", Pair: perpetualPair, AssetType: asset.PerpetualContract}})
	require.ErrorIs(t, err, errClientOrderIDInvalid, "CancelBatchOrders must reject an invalid client order ID")
	// assertRefusals checks that err holds the refusal exp gives each order, matched whole between the separators either
	// side, as order 1's refusal would otherwise match the end of a client order ID's
	assertRefusals := func(t *testing.T, err error, exp map[string]string) {
		t.Helper()
		message := ", " + err.Error() + ", "
		for identifier, refusal := range exp {
			assert.Containsf(t, message, ", "+identifier+": "+errActionResponse.Error()+": "+refusal+", ", "CancelBatchOrders should return the refusal of order %s", identifier)
		}
	}
	t.Run("orders cancelled", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("The recorded orders are not the account's, so Hyperliquid would refuse to cancel them")
		}
		result, err := e.CancelBatchOrders(t.Context(), []order.Cancel{
			{OrderID: strconv.FormatUint(testOrderID, 10), Pair: perpetualPair, AssetType: asset.PerpetualContract},
			{ClientOrderID: testClientOrderID, Pair: perpetualPair, AssetType: asset.PerpetualContract},
		})
		require.NoError(t, err, "CancelBatchOrders must not error")
		exp := &order.CancelBatchResponse{Status: map[string]string{strconv.FormatUint(testOrderID, 10): "success", testClientOrderID: "success"}}
		assert.Equal(t, exp, result, "CancelBatchOrders should return each cancel's status")
	})
	t.Run("orders Hyperliquid does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex := e
		var actions []string
		if mockTests {
			ex = newTradingServerExchange(t, nil, func(action map[string]any) string {
				encoded, err := json.Marshal(action)
				assert.NoError(t, err, "Encoding the action should not error")
				actions = append(actions, string(encoded))
				cancels, _ := action["cancels"].([]any)
				refusals := make([]string, len(cancels))
				for i := range cancels {
					cancel, _ := cancels[i].(map[string]any)
					assetID, ok := cancel["a"]
					if !ok {
						assetID = cancel["asset"]
					}
					// Each refusal ends in its order's asset, as the mock responses' refusals do, so that the refusals of orders
					// on different markets differ
					refusals[i] = fmt.Sprintf(`{"error":"%s asset=%v"}`, unknownOrderRefusal, assetID)
				}
				return statusesResponse("cancel", refusals...)
			})
		} else {
			skipLiveWithoutPrivateKey(t, e)
		}
		// The client order IDs take the markets in the other order, so that the stand-in's answers to the two actions differ
		// position by position
		identifiers := []string{"1", "2", unusedClientOrderID, secondUnusedClientOrderID}
		result, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{
			{OrderID: identifiers[0], Pair: perpetualPair, AssetType: asset.PerpetualContract},
			{OrderID: identifiers[1], Pair: spotPair, AssetType: asset.Spot},
			{ClientOrderID: identifiers[2], Pair: spotPair, AssetType: asset.Spot},
			{ClientOrderID: identifiers[3], Pair: perpetualPair, AssetType: asset.PerpetualContract},
		})
		require.ErrorIs(t, err, errActionResponse, "CancelBatchOrders must return Hyperliquid's refusals")
		require.Len(t, result.Status, len(identifiers), "CancelBatchOrders must return each cancel's status")
		statuses := make([]string, len(identifiers))
		for i, identifier := range identifiers {
			statuses[i] = result.Status[identifier]
		}
		assertRefusedFor(t, statuses, []string{unknownOrderRefusal}, "CancelBatchOrders")
		exp := result.Status
		if mockTests {
			exp = map[string]string{
				identifiers[0]: unknownOrderRefusal + " asset=0", identifiers[1]: unknownOrderRefusal + " asset=10107",
				identifiers[2]: unknownOrderRefusal + " asset=10107", identifiers[3]: unknownOrderRefusal + " asset=0",
			}
			assert.Equal(t, exp, result.Status, "CancelBatchOrders should return each order's own refusal")
			require.Len(t, actions, 2, "CancelBatchOrders must send one cancel by order ID and one by client order ID")
			assert.JSONEq(t, `{"type":"cancel","cancels":[{"a":0,"o":1},{"a":10107,"o":2}]}`, actions[0], "CancelBatchOrders should cancel the order IDs")
			assert.JSONEq(t, `{"type":"cancelByCloid","cancels":[{"asset":10107,"cloid":"`+unusedClientOrderID+`"},{"asset":0,"cloid":"`+secondUnusedClientOrderID+`"}]}`, actions[1], "CancelBatchOrders should cancel the client order IDs")
		}
		assertRefusals(t, err, exp)
	})
	t.Run("orders of one market refused alike", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("The case checks the answers of a stand-in, which only the mock build uses")
		}
		var actions []string
		ex := newTradingServerExchange(t, nil, func(action map[string]any) string {
			encoded, err := json.Marshal(action)
			assert.NoError(t, err, "Encoding the action should not error")
			actions = append(actions, string(encoded))
			cancels, _ := action["cancels"].([]any)
			return statusesResponse("cancel", slices.Repeat([]string{`{"error":"` + unknownOrderRefusal + `"}`}, len(cancels))...)
		})
		identifiers := []string{"1", "2", unusedClientOrderID, secondUnusedClientOrderID}
		result, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{
			{OrderID: identifiers[0], Pair: perpetualPair, AssetType: asset.PerpetualContract},
			{OrderID: identifiers[1], Pair: perpetualPair, AssetType: asset.PerpetualContract},
			{ClientOrderID: identifiers[2], Pair: perpetualPair, AssetType: asset.PerpetualContract},
			{ClientOrderID: identifiers[3], Pair: perpetualPair, AssetType: asset.PerpetualContract},
		})
		require.ErrorIs(t, err, errActionResponse, "CancelBatchOrders must return the refusals")
		exp := map[string]string{identifiers[0]: unknownOrderRefusal, identifiers[1]: unknownOrderRefusal, identifiers[2]: unknownOrderRefusal, identifiers[3]: unknownOrderRefusal}
		assert.Equal(t, exp, result.Status, "CancelBatchOrders should return each order's refusal")
		assertRefusals(t, err, exp)
		require.Len(t, actions, 2, "CancelBatchOrders must send one cancel by order ID and one by client order ID")
		assert.JSONEq(t, `{"type":"cancel","cancels":[{"a":0,"o":1},{"a":0,"o":2}]}`, actions[0], "CancelBatchOrders should cancel the order IDs")
		assert.JSONEq(t, `{"type":"cancelByCloid","cancels":[{"asset":0,"cloid":"`+unusedClientOrderID+`"},{"asset":0,"cloid":"`+secondUnusedClientOrderID+`"}]}`, actions[1], "CancelBatchOrders should cancel the client order IDs")
	})
	t.Run("limit orders beside a stop order", func(t *testing.T) {
		t.Parallel()
		var sent []SignedActionRequest
		result, err := newCancelServerExchange(t, &sent).CancelBatchOrders(t.Context(), []order.Cancel{
			{OrderID: "1", Type: order.Limit, Pair: perpetualPair, AssetType: asset.PerpetualContract},
			{ClientOrderID: unusedClientOrderID, Type: order.Limit, Pair: perpetualPair, AssetType: asset.PerpetualContract},
			{ClientOrderID: secondUnusedClientOrderID, Type: order.StopMarket, Pair: perpetualPair, AssetType: asset.PerpetualContract},
		})
		require.NoError(t, err, "CancelBatchOrders must not error")
		assert.Equal(t, map[string]string{"1": "success", unusedClientOrderID: "success", secondUnusedClientOrderID: "success"}, result.Status, "CancelBatchOrders should return each cancel's status")
		require.Len(t, sent, 2, "CancelBatchOrders must send one cancel by order ID and one by client order ID")
		assert.JSONEq(t, `{"type":"cancel","cancels":[{"a":0,"o":1}],"f":true}`, capturedAction(t, &sent[0]), "CancelBatchOrders should send an action of limit orders fast")
		assert.JSONEq(t, `{"type":"cancelByCloid","cancels":[{"asset":0,"cloid":"`+unusedClientOrderID+`"},{"asset":0,"cloid":"`+secondUnusedClientOrderID+`"}]}`, capturedAction(t, &sent[1]), "CancelBatchOrders should not send an action holding a stop order fast")
	})
}

func TestCancelOrderBatch(t *testing.T) {
	t.Parallel()
	record := func(actions *[]string) func(action map[string]any) string {
		return func(action map[string]any) string {
			encoded, err := json.Marshal(action)
			assert.NoError(t, err, "Encoding the action should not error")
			*actions = append(*actions, string(encoded))
			cancels, _ := action["cancels"].([]any)
			return statusesResponse("cancel", slices.Repeat([]string{`"success"`}, len(cancels))...)
		}
	}
	var actions []string
	ex := newTradingServerExchange(t, nil, record(&actions))
	statuses, err := ex.cancelOrderBatch(t.Context(), nil)
	require.NoError(t, err, "cancelOrderBatch must not error for no cancels")
	assert.Empty(t, statuses, "cancelOrderBatch should return no statuses for no cancels")
	_, err = ex.cancelOrderBatch(t.Context(), make([]order.Cancel, maximumActionBatchSize+1))
	require.ErrorIs(t, err, errActionBatchTooLarge, "cancelOrderBatch must reject an oversized batch")

	// The cases share ex in order, and the check that follows reads the actions they send
	for _, tc := range []struct {
		name    string
		cancels []order.Cancel
		err     error
	}{
		{name: "missing pair", cancels: []order.Cancel{{OrderID: "1", AssetType: asset.PerpetualContract}}, err: order.ErrPairIsEmpty},
		{name: "missing asset", cancels: []order.Cancel{{OrderID: "1", Pair: perpetualPair}}, err: order.ErrAssetNotSet},
		{name: "unmapped pair", cancels: []order.Cancel{{OrderID: "1", Pair: currency.NewPair(currency.ETH, currency.USDC), AssetType: asset.PerpetualContract}}, err: errPairMappingNotFound},
		{name: "invalid order ID", cancels: []order.Cancel{{OrderID: "bad", Pair: perpetualPair, AssetType: asset.PerpetualContract}}, err: order.ErrOrderIDNotSet},
		{name: "zero order ID", cancels: []order.Cancel{{OrderID: "0", Pair: perpetualPair, AssetType: asset.PerpetualContract}}, err: order.ErrOrderIDNotSet},
		{name: "order ID past 64 bits", cancels: []order.Cancel{{OrderID: "18446744073709551616", Pair: perpetualPair, AssetType: asset.PerpetualContract}}, err: order.ErrOrderIDNotSet},
		{name: "invalid client order ID", cancels: []order.Cancel{{ClientOrderID: "invalid", Pair: perpetualPair, AssetType: asset.PerpetualContract}}, err: errClientOrderIDInvalid},
		{name: "missing identifier", cancels: []order.Cancel{{Pair: perpetualPair, AssetType: asset.PerpetualContract}}, err: order.ErrOrderIDNotSet},
		{name: "missing pair after a valid cancel", cancels: []order.Cancel{{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract}, {OrderID: "8", AssetType: asset.PerpetualContract}}, err: order.ErrPairIsEmpty},
		{name: "missing asset before a valid cancel", cancels: []order.Cancel{{OrderID: "8", Pair: perpetualPair}, {OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract}}, err: order.ErrAssetNotSet},
		{name: "order ID beside an invalid client order ID", cancels: []order.Cancel{{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract}, {ClientOrderID: "0x" + strings.Repeat("z", 32), Pair: perpetualPair, AssetType: asset.PerpetualContract}}, err: errClientOrderIDInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ex.cancelOrderBatch(t.Context(), tc.cancels)
			assert.ErrorIsf(t, err, tc.err, "cancelOrderBatch should reject %+v", tc.cancels)
		})
	}
	assert.Empty(t, actions, "cancelOrderBatch should not send an invalid batch")
	// An unavailable server fails every request, so this error proves identifiers are checked before any market lookup
	_, err = newUnavailableServerExchange(t).cancelOrderBatch(t.Context(), []order.Cancel{
		{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract},
		{OrderID: "bad", Pair: perpetualPair, AssetType: asset.PerpetualContract},
	})
	assert.ErrorIs(t, err, order.ErrOrderIDNotSet, "cancelOrderBatch should check every identifier before looking up any market")

	upperClientOrderID := strings.ToUpper(testClientOrderID[2:])
	statuses, err = ex.cancelOrderBatch(t.Context(), []order.Cancel{
		{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract},
		{ClientOrderID: "0x" + upperClientOrderID, Pair: spotPair, AssetType: asset.Spot},
		{OrderID: "8", Pair: testBuilderPair, AssetType: asset.PerpetualContract},
	})
	require.NoError(t, err, "cancelOrderBatch must not error")
	assert.Equal(t, map[string]string{"7": "success", "0x" + upperClientOrderID: "success", "8": "success"}, statuses, "cancelOrderBatch should key each status by the caller's identifier")
	assert.Equal(t, []string{
		`{"cancels":[{"a":0,"o":7},{"a":110000,"o":8}],"type":"cancel"}`,
		`{"cancels":[{"asset":10107,"cloid":"` + testClientOrderID + `"}],"type":"cancelByCloid"}`,
	}, actions, "cancelOrderBatch should cancel order IDs and client order IDs in one action each")

	for name, cached := range map[string][]pairMapping{"cached as delisted": {testDelistedMapping}, "its look-up finds delisted": nil} {
		t.Run("orders in a market "+name, func(t *testing.T) {
			t.Parallel()
			var sent []string
			ex := newTradingServerExchange(t, map[string]string{"meta:": `{"universe":[{"name":"BTC"},{"name":"ETH"},{"name":"MATIC","isDelisted":true}]}`}, record(&sent))
			ex.delistedPairMappings = cached
			result, err := ex.cancelOrderBatch(t.Context(), []order.Cancel{
				{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract},
				{OrderID: "9", Pair: testDelistedMapping.pair, AssetType: asset.PerpetualContract},
				{ClientOrderID: testClientOrderID, Pair: testDelistedMapping.pair, AssetType: asset.PerpetualContract},
			})
			require.NoError(t, err, "cancelOrderBatch must not refuse an order in a delisted market, or the others with it")
			assert.Equal(t, map[string]string{"7": "success", "9": "success", testClientOrderID: "success"}, result, "cancelOrderBatch should return the status of every cancel")
			assert.Equal(t, []string{
				`{"cancels":[{"a":0,"o":7},{"a":2,"o":9}],"type":"cancel"}`,
				`{"cancels":[{"asset":2,"cloid":"` + testClientOrderID + `"}],"type":"cancelByCloid"}`,
			}, sent, "cancelOrderBatch should cancel orders in a delisted market by its asset ID")
		})
	}
	statuses, err = newTradingServerExchange(t, nil, respondWith(`{"status":"err","response":"cancel failed"}`)).cancelOrderBatch(t.Context(), []order.Cancel{
		{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract},
		{ClientOrderID: testClientOrderID, Pair: perpetualPair, AssetType: asset.PerpetualContract},
	})
	assert.ErrorIs(t, err, errActionResponse, "cancelOrderBatch should return a rejected action")
	assert.Empty(t, statuses, "cancelOrderBatch should not report a rejected action's cancels as successful")
	for _, tc := range []struct {
		name                      string
		orderIDReply, clientReply string
		statuses                  map[string]string
		reasons                   []string
	}{
		{name: "a refused order ID action", orderIDReply: `{"status":"err","response":"order ID refusal"}`, clientReply: statusesResponse("cancel", `"success"`), statuses: map[string]string{testClientOrderID: "success"}, reasons: []string{"order ID refusal"}},
		{name: "a refused client order ID action", orderIDReply: statusesResponse("cancel", `"success"`), clientReply: `{"status":"err","response":"client refusal"}`, statuses: map[string]string{"7": "success"}, reasons: []string{"client refusal"}},
		{name: "both actions refused", orderIDReply: `{"status":"err","response":"order ID refusal"}`, clientReply: `{"status":"err","response":"client refusal"}`, statuses: map[string]string{}, reasons: []string{"order ID refusal", "client refusal"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTradingServerExchange(t, nil, func(action map[string]any) string {
				if action["type"] == "cancelByCloid" {
					return tc.clientReply
				}
				return tc.orderIDReply
			})
			result, err := ex.cancelOrderBatch(t.Context(), []order.Cancel{
				{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract},
				{ClientOrderID: testClientOrderID, Pair: perpetualPair, AssetType: asset.PerpetualContract},
			})
			require.ErrorIs(t, err, errActionResponse, "cancelOrderBatch must return a refused action")
			for _, reason := range tc.reasons {
				assert.ErrorContains(t, err, reason, "cancelOrderBatch should return each refused action's reason")
			}
			assert.Equal(t, tc.statuses, result, "cancelOrderBatch should keep the statuses of an action Hyperliquid accepts")
		})
	}
	_, err = newTradingServerExchange(t, nil, respondWith(statusesResponse("cancel"))).cancelOrderBatch(t.Context(), []order.Cancel{{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract}})
	assert.ErrorIs(t, err, errActionStatusCount, "cancelOrderBatch should reject a response without a status")

	for _, tc := range []struct {
		name                             string
		orderIDTypes, clientOrderIDTypes []order.Type
		fastOrderIDs, fastClientOrderIDs bool
		oneMarket                        bool // Puts every order on one market, where checking only its first would miss a later trigger order
	}{
		{name: "a limit order by order ID", orderIDTypes: []order.Type{order.Limit}, fastOrderIDs: true},
		{name: "a market order by order ID", orderIDTypes: []order.Type{order.Market}, fastOrderIDs: true},
		{name: "a limit order by client order ID", clientOrderIDTypes: []order.Type{order.Limit}, fastClientOrderIDs: true},
		{name: "a market order by client order ID", clientOrderIDTypes: []order.Type{order.Market}, fastClientOrderIDs: true},
		{name: "limit and market orders", orderIDTypes: []order.Type{order.Limit, order.Market, order.Limit}, clientOrderIDTypes: []order.Type{order.Market, order.Limit}, fastOrderIDs: true, fastClientOrderIDs: true},
		{name: "a stop first by order ID", orderIDTypes: []order.Type{order.StopMarket, order.Limit, order.Limit}, clientOrderIDTypes: []order.Type{order.Limit, order.Market}, fastClientOrderIDs: true},
		{name: "a stop between others by order ID", orderIDTypes: []order.Type{order.Limit, order.StopLimit, order.Market}, clientOrderIDTypes: []order.Type{order.Limit}, fastClientOrderIDs: true},
		{name: "a stop last by order ID", orderIDTypes: []order.Type{order.Limit, order.Market, order.Stop}, clientOrderIDTypes: []order.Type{order.Limit}, fastClientOrderIDs: true},
		{name: "a take profit first by client order ID", orderIDTypes: []order.Type{order.Limit}, clientOrderIDTypes: []order.Type{order.TakeProfit, order.Limit, order.Limit}, fastOrderIDs: true},
		{name: "a take profit between others by client order ID", orderIDTypes: []order.Type{order.Market, order.Limit}, clientOrderIDTypes: []order.Type{order.Limit, order.TakeProfitMarket, order.Limit}, fastOrderIDs: true},
		{name: "a take profit last by client order ID", orderIDTypes: []order.Type{order.Limit}, clientOrderIDTypes: []order.Type{order.Limit, order.Market, order.TakeProfitLimit}, fastOrderIDs: true},
		{name: "a stop by each identifier", orderIDTypes: []order.Type{order.Limit, order.TrailingStop}, clientOrderIDTypes: []order.Type{order.StopMarket, order.Limit}},
		{name: "an order without a type by order ID", orderIDTypes: []order.Type{order.Limit, order.UnknownType}, clientOrderIDTypes: []order.Type{order.Limit}, fastClientOrderIDs: true},
		{name: "an order without a type by client order ID", orderIDTypes: []order.Type{order.Limit}, clientOrderIDTypes: []order.Type{order.UnknownType, order.Limit}, fastOrderIDs: true},
		{name: "an order of any type by order ID", orderIDTypes: []order.Type{order.AnyType, order.Limit}, clientOrderIDTypes: []order.Type{order.Limit}, fastClientOrderIDs: true},
		{name: "an order of any type by client order ID", orderIDTypes: []order.Type{order.Limit}, clientOrderIDTypes: []order.Type{order.Limit, order.AnyType}, fastOrderIDs: true},
		{name: "orders without types", orderIDTypes: []order.Type{order.UnknownType}, clientOrderIDTypes: []order.Type{order.UnknownType}},
		{name: "a stop after a limit order of its market by order ID", orderIDTypes: []order.Type{order.Limit, order.StopLimit}, clientOrderIDTypes: []order.Type{order.Limit, order.Market}, fastClientOrderIDs: true, oneMarket: true},
		{name: "a take profit after a limit order of its market by client order ID", orderIDTypes: []order.Type{order.Limit, order.Market}, clientOrderIDTypes: []order.Type{order.Limit, order.TakeProfit}, fastOrderIDs: true, oneMarket: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			markets := []order.Cancel{{Pair: perpetualPair, AssetType: asset.PerpetualContract}, {Pair: spotPair, AssetType: asset.Spot}, {Pair: testBuilderPair, AssetType: asset.PerpetualContract}}
			assetIDs := []uint64{0, 10107, 110000}
			if tc.oneMarket {
				markets, assetIDs = markets[:1], assetIDs[:1]
			}
			// The two kinds of cancel alternate, and each by order ID also names a client order ID, as DeriveCancel's can
			var cancels []order.Cancel
			var byOrderID []CancelRequest
			var byClientOrderID []CancelByClientOrderIDRequest
			for i := range max(len(tc.orderIDTypes), len(tc.clientOrderIDTypes)) {
				if i < len(tc.orderIDTypes) {
					cancel := markets[i%len(markets)]
					cancel.OrderID, cancel.ClientOrderID, cancel.Type = strconv.Itoa(i+1), unusedClientOrderID, tc.orderIDTypes[i]
					cancels = append(cancels, cancel)
					byOrderID = append(byOrderID, CancelRequest{Asset: assetIDs[i%len(markets)], OrderID: uint64(i + 1)})
				}
				if i < len(tc.clientOrderIDTypes) {
					cancel := markets[(i+1)%len(markets)]
					cancel.ClientOrderID, cancel.Type = fmt.Sprintf("0x%032x", i+1), tc.clientOrderIDTypes[i]
					cancels = append(cancels, cancel)
					byClientOrderID = append(byClientOrderID, CancelByClientOrderIDRequest{Asset: assetIDs[(i+1)%len(markets)], ClientOrderID: cancel.ClientOrderID})
				}
			}
			var exp []any
			if len(byOrderID) != 0 {
				exp = append(exp, CancelAction{Type: "cancel", Cancels: byOrderID, Fast: tc.fastOrderIDs})
			}
			if len(byClientOrderID) != 0 {
				exp = append(exp, CancelByClientOrderIDAction{Type: "cancelByCloid", Cancels: byClientOrderID, Fast: tc.fastClientOrderIDs})
			}

			// Neither a side nor a time in force says whether an order is a trigger order
			for name, details := range map[string]order.Cancel{"no side or time in force": {}, "a side and a time in force": {Side: order.Sell, TimeInForce: order.GoodTillCancel}} {
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					batch := slices.Clone(cancels)
					for i := range batch {
						batch[i].Side, batch[i].TimeInForce = details.Side, details.TimeInForce
					}
					var sent []SignedActionRequest
					_, err := newCancelServerExchange(t, &sent).cancelOrderBatch(t.Context(), batch)
					require.NoError(t, err, "cancelOrderBatch must not error")
					require.Len(t, sent, len(exp), "cancelOrderBatch must send one action for each kind of identifier")
					for i, action := range exp {
						encoded, err := json.Marshal(action)
						require.NoError(t, err, "Marshal must not error")
						assert.JSONEq(t, string(encoded), capturedAction(t, &sent[i]), "cancelOrderBatch should send an action fast only when no order in it can be a trigger order")
						signature, err := signL1Action(testPrivateKey, action, "", sent[i].Nonce, nil, true)
						require.NoError(t, err, "signL1Action must not error")
						assert.Equal(t, SignedActionRequest{Nonce: sent[i].Nonce, Signature: signature}, sent[i], "cancelOrderBatch should send the action's signature, with no vault or expiry")
					}
				})
			}
		})
	}
}

func TestCanCancelFast(t *testing.T) {
	t.Parallel()
	for orderType, exp := range map[string]bool{
		"Limit": true, "Market": true,
		"Stop Market": false, "Stop Limit": false, "Take Profit Market": false, "Take Profit Limit": false, "Trailing Stop Market": false,
	} {
		t.Run("Hyperliquid's "+orderType, func(t *testing.T) {
			t.Parallel()
			parsed, err := parseOrderType(orderType)
			require.NoError(t, err, "parseOrderType must not error")
			assert.Equalf(t, exp, canCancelFast(parsed), "canCancelFast should report whether a %s order is never a trigger order", orderType)
		})
	}

	others := []order.Type{order.UnknownType, order.Bracket, order.Limit | order.Market}
	for flag := order.Type(1); flag != 0; flag <<= 1 {
		if flag != order.Limit && flag != order.Market {
			// Types combine, as StopLimit and StopMarket do, so each is tried beside Limit and Market too
			others = append(others, flag, flag|order.Limit, flag|order.Market)
		}
	}
	for _, orderType := range others {
		t.Run(fmt.Sprintf("type %d %s", uint64(orderType), orderType), func(t *testing.T) {
			t.Parallel()
			assert.False(t, canCancelFast(orderType), "canCancelFast should refuse a type a trigger order may have")
		})
	}
}

func TestRecordCancelStatuses(t *testing.T) {
	t.Parallel()
	statuses := make(map[string]string)
	err := recordCancelStatuses(statuses, []string{"1", "2"}, []CancelActionStatusResponse{{}, {Error: "Order was never placed, already canceled, or filled."}})
	assert.ErrorIs(t, err, errActionResponse, "recordCancelStatuses should return each failed cancel")
	assert.Equal(t, map[string]string{"1": "success", "2": "Order was never placed, already canceled, or filled."}, statuses, "recordCancelStatuses should record each cancel's outcome")
}

//nolint:tparallel // Live and while recording, the test is serial while its filter subtests run in parallel
func TestCancelAllOrders(t *testing.T) {
	// Live and while recording, CancelAllOrders cancels every open order of the test pair, so the test runs before the
	// parallel tests place their own orders on it
	if mockTests && !e.HTTPRecording {
		t.Parallel()
	}
	_, err := e.CancelAllOrders(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrCancelOrderIsNil, "CancelAllOrders must reject a nil cancel")
	_, err = e.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Options})
	require.ErrorIs(t, err, asset.ErrNotSupported, "CancelAllOrders must reject an unsupported asset")
	unconfigured := new(Exchange)
	unconfigured.SetDefaults()
	_, err = unconfigured.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.PerpetualContract})
	require.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "CancelAllOrders must require credentials")
	testSingleAsset(t, func(ex *Exchange, ctx context.Context, a asset.Item) error {
		_, err := ex.CancelAllOrders(ctx, &order.Cancel{AssetType: a})
		return err
	})

	successes := func(action map[string]any) string {
		assert.NotContains(t, action, "f", "CancelAllOrders should send no fast cancel, as openOrders lists trigger orders without a type")
		cancels, _ := action["cancels"].([]any)
		return statusesResponse("cancel", slices.Repeat([]string{`"success"`}, len(cancels))...)
	}
	openOrders := `[{"coin":"BTC","oid":7},{"coin":"@107","oid":8},{"coin":"MISSING","oid":9}]`
	ex := newTradingServerExchange(t, map[string]string{"openOrders": openOrders}, successes)
	result, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.PerpetualContract})
	assert.ErrorIs(t, err, errCoinMappingNotFound, "CancelAllOrders should report an order without a market")
	assert.Equal(t, order.CancelAllResponse{Status: map[string]string{"7": "success"}}, result, "CancelAllOrders should cancel the asset's orders")
	result, err = ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.PerpetualContract, Pair: currency.NewPair(currency.ETH, currency.USDC)})
	assert.ErrorIs(t, err, errCoinMappingNotFound, "CancelAllOrders should report an order without a market")
	assert.Empty(t, result.Status, "CancelAllOrders should cancel only the requested pair's orders")
	upperCaseDEX := pairMapping{pair: currency.NewPairWithDelimiter("XYZ:HIGH", "USDC", "-"), coin: "XYZ:HIGH", dex: "XYZ", assetID: 130000}
	for _, tc := range []struct {
		name string
		pair currency.Pair
		exp  map[string]string
	}{
		{name: "the pair in lower case with a delimiter", pair: perpetualPair.Format(typedFormat), exp: map[string]string{"7": "success"}},
		{name: "the pair without a delimiter", pair: currency.NewBTCUSDC(), exp: map[string]string{"7": "success"}},
		{name: "the pair in lower case without a delimiter", pair: perpetualPair.Format(currency.EMPTYFORMAT), exp: map[string]string{"7": "success"}},
		{name: "the pair of a market with a lower-case name in upper case", pair: testLowerCaseMapping.pair.Upper(), exp: map[string]string{"8": "success"}},
		{name: "a builder DEX pair in another quote without a delimiter", pair: currency.NewPair(currency.NewCode("flx:TSLA"), currency.NewCode("USDH")), exp: map[string]string{"9": "success"}},
		{name: "a pair of a DEX with its name in upper case", pair: upperCaseDEX.pair, exp: map[string]string{"10": "success"}},
		{name: "the reversed pair", pair: perpetualPair.Swap(), exp: map[string]string{}},
		{name: "the base in another quote", pair: currency.NewBTCUSD(), exp: map[string]string{}},
		{name: "a pair of spot alone", pair: spotPair, exp: map[string]string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			responses := map[string]string{"openOrders": `[{"coin":"BTC","oid":7},{"coin":"abc","oid":8},{"coin":"@107","oid":11}]`, "openOrders:flx": `[{"coin":"flx:TSLA","oid":9}]`, "openOrders:XYZ": `[{"coin":"XYZ:HIGH","oid":10}]`}
			if len(tc.exp) != 0 {
				// A listed pair's DEX and coin are known however the pair is written, so no other order's market is looked up
				responses["perpDexs"], responses["openOrders"] = `{`, `[{"coin":"btc","oid":5},{"coin":"BTCDOM","oid":6},{"coin":"BTC","oid":7},{"coin":"abc","oid":8}]`
			}
			ex := newTradingServerExchange(t, responses, successes)
			ex.setPairMappings(asset.PerpetualContract, append([]pairMapping{testLowerCaseMapping, upperCaseDEX}, testPerpetualMappings...))
			cancelled, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.PerpetualContract, Pair: tc.pair})
			require.NoError(t, err, "CancelAllOrders must not error")
			assert.Equalf(t, tc.exp, cancelled.Status, "CancelAllOrders should cancel only the orders of %s", tc.pair)
		})
	}
	for a, orderID := range map[asset.Item]string{asset.Spot: "8", asset.PerpetualContract: "7"} {
		t.Run("a pair of both assets for "+a.String(), func(t *testing.T) {
			t.Parallel()
			ex := newTradingServerExchange(t, map[string]string{"openOrders": `[{"coin":"MISSING","oid":6},{"coin":"HYPE","oid":7},{"coin":"@107","oid":8}]`}, successes)
			ex.setPairMappings(asset.PerpetualContract, []pairMapping{{pair: spotPair, coin: "HYPE", assetID: 159}})
			cancelled, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: a, Pair: spotPair})
			require.NoError(t, err, "CancelAllOrders must not error")
			assert.Equal(t, map[string]string{orderID: "success"}, cancelled.Status, "CancelAllOrders should leave the other asset's orders for the same pair")
		})
	}
	t.Run("an order on each DEX, one with the largest order ID", func(t *testing.T) {
		t.Parallel()
		each := newTradingServerExchange(t, map[string]string{"openOrders": `[{"coin":"BTC","side":"B","oid":7}]`, "openOrders:xyz": `[{"coin":"xyz:XYZ100","side":"A","oid":18446744073709551615}]`}, successes)
		cancelled, err := each.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.PerpetualContract})
		require.NoError(t, err, "CancelAllOrders must not error")
		assert.Equal(t, order.CancelAllResponse{Status: map[string]string{"7": "success", "18446744073709551615": "success"}}, cancelled, "CancelAllOrders should cancel the orders of every DEX")
	})
	for _, tc := range []struct {
		name      string
		side      order.Side
		responses map[string]string
		unread    string // the info request that fails until an order is cancelled
		reply     string
		exp       map[string]string
		sent      []any
	}{
		{
			name:      "each DEX's orders before the next DEX is read",
			responses: map[string]string{"perpDexs": `[null,{"name":"xyz"}]`, "openOrders:": `[{"coin":"BTC","side":"B","oid":7}]`},
			unread:    "openOrders:xyz", reply: `[{"coin":"xyz:XYZ100","side":"A","oid":10}]`,
			exp:  map[string]string{"7": "success", "10": "success"},
			sent: []any{[]any{map[string]any{"a": 0., "o": 7.}}, []any{map[string]any{"a": 110000., "o": 10.}}},
		},
		{
			name:      "orders with a cached market before the others' markets are fetched",
			responses: map[string]string{"openOrders": `[{"coin":"ETH","oid":5},{"coin":"BTC","oid":7},{"coin":"ETH","oid":8},{"coin":"BTC","oid":9}]`, "spotMeta": `{"universe":[],"tokens":[]}`},
			unread:    "meta", reply: `{"universe":[{"name":"BTC"},{"name":"ETH"}]}`,
			exp:  map[string]string{"5": "success", "7": "success", "8": "success", "9": "success"},
			sent: []any{[]any{map[string]any{"a": 0., "o": 7.}, map[string]any{"a": 0., "o": 9.}}, []any{map[string]any{"a": 1., "o": 5.}, map[string]any{"a": 1., "o": 8.}}},
		},
		{
			name:      "one side's orders, one of them on a later DEX whose market must be fetched",
			side:      order.Buy,
			responses: map[string]string{"perpDexs": `[null,{"name":"xyz"}]`, "openOrders:": `[{"coin":"BTC","side":"B","oid":7}]`, "openOrders:xyz": `[{"coin":"xyz:TSLA","side":"A","oid":9},{"coin":"xyz:TSLA","side":"B","oid":10}]`, "meta:": `{"universe":[{"name":"BTC"}]}`, "spotMeta": `{"universe":[],"tokens":[]}`},
			unread:    "meta:xyz", reply: `{"universe":[{"name":"xyz:XYZ100"},{"name":"xyz:TSLA"}]}`,
			exp:  map[string]string{"7": "success", "10": "success"},
			sent: []any{[]any{map[string]any{"a": 0., "o": 7.}}, []any{map[string]any{"a": 110001., "o": 10.}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var sent []any
			ex := newInfoServerExchange(t, tc.responses, func(action map[string]any) string {
				tc.responses[tc.unread] = tc.reply
				sent = append(sent, action["cancels"])
				return successes(action)
			})
			ex.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping, testBuilderMapping})
			cancelled, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.PerpetualContract, Side: tc.side})
			require.NoErrorf(t, err, "CancelAllOrders must cancel an order before it sends the %s request", tc.unread)
			assert.Equal(t, order.CancelAllResponse{Status: tc.exp}, cancelled, "CancelAllOrders should cancel every order")
			assert.Equal(t, tc.sent, sent, "CancelAllOrders should cancel each order once")
		})
	}
	for _, tc := range []struct {
		name    string
		pair    currency.Pair
		builder string // the builder DEX's orders, when they aren't only its usual one
		unread  []string
		refused map[any]string // by order ID, the replies to cancels that fail
		exp     map[string]string
		errs    []string
		causes  []error
	}{
		{name: "a first DEX pair while no other DEX can be read", pair: perpetualPair, unread: []string{"perpDexs", "openOrders:xyz"}, exp: map[string]string{"7": "success"}},
		{name: "a builder DEX pair while no other DEX can be read", pair: testBuilderPair, unread: []string{"perpDexs", "openOrders"}, exp: map[string]string{"10": "success"}},
		{name: "a pair whose DEX cannot be read", pair: perpetualPair, unread: []string{"openOrders"}, exp: map[string]string{}, errs: []string{`DEX "" open orders`}},
		{name: "every pair while the list of DEXs cannot be read", unread: []string{"perpDexs"}, exp: map[string]string{"7": "success"}, errs: []string{"perpetual DEXs: "}, causes: []error{errUnexpectedResponseLength}},
		{name: "every pair while the list of DEXs cannot be read and the first DEX's cancels are refused", unread: []string{"perpDexs"}, refused: map[any]string{7.: rejectedActionResponse}, exp: map[string]string{}, errs: []string{"perpetual DEXs: ", `DEX "" cancels`}, causes: []error{errUnexpectedResponseLength, errActionResponse}},
		{name: "every pair while the first DEX cannot be read", unread: []string{"openOrders"}, exp: map[string]string{"10": "success"}, errs: []string{`DEX "" open orders`}},
		{name: "every pair while a builder DEX cannot be read", unread: []string{"openOrders:xyz"}, exp: map[string]string{"7": "success"}, errs: []string{`DEX "xyz" open orders`}},
		{name: "every pair while neither DEX can be read", unread: []string{"openOrders", "openOrders:xyz"}, exp: map[string]string{}, errs: []string{`DEX "" open orders`, `DEX "xyz" open orders`}},
		{name: "every pair while the first DEX's cancels are refused", refused: map[any]string{7.: rejectedActionResponse}, exp: map[string]string{"10": "success"}, errs: []string{`DEX "" cancels`}},
		{name: "every pair while both DEXs' cancels fail", refused: map[any]string{7.: rejectedActionResponse, 10.: statusesResponse("cancel", `{"error":"refused"}`)}, exp: map[string]string{"10": "refused"}, errs: []string{`DEX "" cancels`, `DEX "xyz" cancels`}},
		{name: "every pair while the first DEX's cancels are refused and another's order has no market", builder: `[{"coin":"xyz:MISSING","oid":11},{"coin":"xyz:XYZ100","side":"A","oid":10}]`, refused: map[any]string{7.: rejectedActionResponse}, exp: map[string]string{"10": "success"}, errs: []string{`DEX "" cancels`, "order 11: "}, causes: []error{errActionResponse, errCoinMappingNotFound}},
		{name: "every pair while the first DEX cannot be read, another's order has no market and its cancels fail", builder: `[{"coin":"xyz:MISSING","oid":11},{"coin":"xyz:XYZ100","side":"A","oid":10}]`, unread: []string{"openOrders"}, refused: map[any]string{10.: statusesResponse("cancel", `{"error":"refused"}`)}, exp: map[string]string{"10": "refused"}, errs: []string{`DEX "" open orders`, "order 11: ", `DEX "xyz" cancels: 10: `}, causes: []error{errCoinMappingNotFound, errActionResponse}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			responses := map[string]string{"openOrders": `[{"coin":"BTC","side":"B","oid":7}]`, "openOrders:xyz": cmp.Or(tc.builder, `[{"coin":"xyz:XYZ100","side":"A","oid":10}]`)}
			for _, reply := range tc.unread {
				responses[reply] = `[{"coin":"BTC","side":"B","oid":9},{"oid":"x"}]` // Its first order decodes
			}
			cancelled, err := newTradingServerExchange(t, responses, func(action map[string]any) string {
				cancels, _ := action["cancels"].([]any)
				first, _ := cancels[0].(map[string]any)
				return cmp.Or(tc.refused[first["o"]], successes(action))
			}).CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.PerpetualContract, Pair: tc.pair})
			if len(tc.errs) == 0 {
				require.NoError(t, err, "CancelAllOrders must read only the DEX of the requested pair")
			}
			for _, expected := range tc.errs {
				assert.ErrorContains(t, err, expected, "CancelAllOrders should name each DEX it cannot read or whose cancels fail, and each order without a market")
			}
			for _, cause := range tc.causes {
				assert.ErrorIs(t, err, cause, "CancelAllOrders should keep the cause of each failure")
			}
			assert.Equal(t, tc.exp, cancelled.Status, "CancelAllOrders should cancel the orders it can read")
		})
	}
	for _, tc := range []struct {
		name string
		pair currency.Pair
		exp  []any
	}{
		{name: "every pair", exp: []any{map[string]any{"a": 0., "o": 7.}, map[string]any{"a": 2., "o": 8.}}},
		{name: "one pair", pair: testDelistedMapping.pair, exp: []any{map[string]any{"a": 2., "o": 8.}}},
	} {
		t.Run(tc.name+" with an order in a market cached as delisted", func(t *testing.T) {
			t.Parallel()
			var sent []any
			ex := newTradingServerExchange(t, map[string]string{"openOrders": `[{"coin":"BTC","oid":7},{"coin":"MATIC","oid":8}]`}, func(action map[string]any) string {
				sent = append(sent, action["cancels"])
				return successes(action)
			})
			ex.delistedPairMappings = []pairMapping{testDelistedMapping}
			cancelled, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.PerpetualContract, Pair: tc.pair})
			require.NoError(t, err, "CancelAllOrders must not error")
			assert.Equal(t, []any{tc.exp}, sent, "CancelAllOrders should cancel the order by its market's asset ID, and the others with it")
			assert.Len(t, cancelled.Status, len(tc.exp), "CancelAllOrders should return the status of each cancel")
		})
	}
	t.Run("one side of every pair while the list of DEXs cannot be read", func(t *testing.T) {
		t.Parallel()
		ex := newTradingServerExchange(t, map[string]string{"perpDexs": `[]`, "openOrders": `[{"coin":"ETH","side":"B","oid":5},{"coin":"BTC","side":"X","oid":6},{"coin":"BTC","side":"B","oid":7}]`}, successes)
		cancelled, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.PerpetualContract, Side: order.Buy})
		for failure, cause := range map[string]error{"perpetual DEXs: ": errUnexpectedResponseLength, "order 5: " + errCoinMappingNotFound.Error(): errCoinMappingNotFound, "order 6: ": order.ErrSideIsInvalid} {
			require.ErrorIs(t, err, cause, "CancelAllOrders must keep the cause of each failure")
			assert.ErrorContains(t, err, failure, "CancelAllOrders should name each failure, and not fetch a market without the list")
		}
		assert.Equal(t, map[string]string{"7": "success"}, cancelled.Status, "CancelAllOrders should cancel the order with a cached market")
	})
	t.Run("every pair while the first DEX's cancels and another's read are refused", func(t *testing.T) {
		t.Parallel()
		ex := newInfoServerExchange(t, map[string]string{"perpDexs": `[null,{"name":"xyz"}]`, "openOrders:": `[{"coin":"BTC","side":"B","oid":7}]`}, respondWith(rejectedActionResponse))
		ex.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
		cancelled, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.PerpetualContract})
		for dex, cause := range map[string]error{`DEX "" cancels`: errActionResponse, `DEX "xyz" open orders`: request.ErrBadStatus} {
			require.ErrorIs(t, err, cause, "CancelAllOrders must keep the cause of each failure")
			assert.ErrorContains(t, err, dex, "CancelAllOrders should name each DEX it cannot read or whose cancels fail")
		}
		assert.Empty(t, cancelled.Status, "CancelAllOrders should return no status for an order it did not cancel")
	})
	for name, pair := range map[string]currency.Pair{"every pair": currency.EMPTYPAIR, "one pair": perpetualPair} {
		t.Run(name+" with its context cancelled", func(t *testing.T) {
			t.Parallel()
			ex, requests := newCountingServerExchange(t, nil)
			ex.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			_, err := ex.CancelAllOrders(ctx, &order.Cancel{AssetType: asset.PerpetualContract, Pair: pair})
			require.ErrorIs(t, err, context.Canceled, "CancelAllOrders must return why it stopped")
			assert.Empty(t, requests(), "CancelAllOrders should send nothing once its context is cancelled")
		})
	}
	t.Run("spot orders while the list of DEXs cannot be read", func(t *testing.T) {
		t.Parallel()
		spot := newTradingServerExchange(t, map[string]string{"openOrders": `[{"coin":"@107","side":"B","oid":8}]`, "perpDexs": `{`}, successes)
		cancelled, err := spot.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot})
		require.NoError(t, err, "CancelAllOrders must cancel spot orders without the list of DEXs, as the first DEX lists them all")
		assert.Equal(t, order.CancelAllResponse{Status: map[string]string{"8": "success"}}, cancelled, "CancelAllOrders should cancel the spot order")
	})
	bothSides := `[{"coin":"BTC","side":"B","oid":1},{"coin":"BTC","side":"A","oid":2},{"coin":"@107","side":"B","oid":3},{"coin":"@107","side":"A","oid":4}]`
	sided := newTradingServerExchange(t, map[string]string{"openOrders": bothSides}, successes)
	// The cases share sided in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		side      order.Side
		perpetual map[string]string
		spot      map[string]string
	}{
		{side: order.Buy, perpetual: map[string]string{"1": "success"}, spot: map[string]string{"3": "success"}},
		{side: order.Bid, perpetual: map[string]string{"1": "success"}, spot: map[string]string{"3": "success"}},
		{side: order.Long, perpetual: map[string]string{"1": "success"}, spot: map[string]string{"3": "success"}},
		{side: order.Sell, perpetual: map[string]string{"2": "success"}, spot: map[string]string{"4": "success"}},
		{side: order.Ask, perpetual: map[string]string{"2": "success"}, spot: map[string]string{"4": "success"}},
		{side: order.Short, perpetual: map[string]string{"2": "success"}, spot: map[string]string{"4": "success"}},
		{side: order.AnySide, perpetual: map[string]string{"1": "success", "2": "success"}, spot: map[string]string{"3": "success", "4": "success"}},
		{side: order.UnknownSide, perpetual: map[string]string{"1": "success", "2": "success"}, spot: map[string]string{"3": "success", "4": "success"}},
	} {
		t.Run(tc.side.String(), func(t *testing.T) {
			result, err = sided.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.PerpetualContract, Side: tc.side})
			require.NoErrorf(t, err, "CancelAllOrders must not error for perpetual side %s", tc.side)
			assert.Equalf(t, order.CancelAllResponse{Status: tc.perpetual}, result, "CancelAllOrders should cancel only perpetual side %s", tc.side)
			result, err = sided.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot, Side: tc.side})
			require.NoErrorf(t, err, "CancelAllOrders must not error for spot side %s", tc.side)
			assert.Equalf(t, order.CancelAllResponse{Status: tc.spot}, result, "CancelAllOrders should cancel only spot side %s", tc.side)
		})
	}
	result, err = sided.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.PerpetualContract, Pair: perpetualPair, Side: order.Sell})
	require.NoError(t, err, "CancelAllOrders must not error for a side of a pair")
	assert.Equal(t, order.CancelAllResponse{Status: map[string]string{"2": "success"}}, result, "CancelAllOrders should cancel only the requested side of the requested pair")
	_, err = newUnavailableServerExchange(t).CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.PerpetualContract, Side: order.ClosePosition})
	assert.ErrorIs(t, err, order.ErrSideIsInvalid, "CancelAllOrders should reject a side no order has before any request")
	for _, tc := range []struct {
		name   string
		cancel order.Cancel
	}{
		{name: "an order ID", cancel: order.Cancel{AssetType: asset.PerpetualContract, OrderID: "11"}},
		{name: "an order ID beside a pair and side", cancel: order.Cancel{AssetType: asset.PerpetualContract, Pair: perpetualPair, Side: order.Buy, OrderID: "11"}},
		{name: "a client order ID", cancel: order.Cancel{AssetType: asset.Spot, ClientOrderID: testClientOrderID}},
		{name: "both order IDs among other fields", cancel: order.Cancel{
			Exchange: "Hyperliquid", OrderID: "11", ClientOrderID: testClientOrderID, AccountID: testAccountAddress, ClientID: "client",
			AssetType: asset.PerpetualContract, Pair: perpetualPair, Side: order.AnySide, Type: order.AnyType,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, requests := newCountingServerExchange(t, nil)
			_, err := ex.CancelAllOrders(t.Context(), &tc.cancel)
			assert.ErrorIsf(t, err, order.ErrCancelAllByOrderID, "CancelAllOrders should refuse %s", tc.name)
			assert.Empty(t, requests(), "CancelAllOrders should refuse an order ID before any request")
		})
	}

	t.Run("filters openOrders cannot apply", func(t *testing.T) {
		t.Parallel()
		// An unavailable server fails every request, so these errors tell a refused filter from a failed request
		unavailable := newUnavailableServerExchange(t)
		type refusal struct {
			name   string
			cancel order.Cancel
			err    error
		}
		var refusals []refusal
		for orderType := order.Type(1); orderType != 0; orderType <<= 1 {
			if orderType == order.AnyType {
				continue
			}
			for _, side := range []order.Side{order.UnknownSide, order.AnySide, order.Buy, order.Sell} {
				refusals = append(refusals, refusal{
					name:   fmt.Sprintf("order type %d %s with side %s", uint64(orderType), orderType, side),
					cancel: order.Cancel{AssetType: asset.PerpetualContract, Pair: perpetualPair, Side: side, Type: orderType},
					err:    order.ErrUnsupportedOrderType,
				})
			}
		}
		for _, orderType := range []order.Type{order.StopLimit, order.StopMarket, order.TakeProfitMarket, order.TrailingStopLimit} {
			refusals = append(refusals, refusal{name: "spot order type " + orderType.String(), cancel: order.Cancel{AssetType: asset.Spot, Type: orderType}, err: order.ErrUnsupportedOrderType})
		}
		refusals = append(refusals, refusal{name: "spot order type of any type and limit", cancel: order.Cancel{AssetType: asset.Spot, Type: order.AnyType | order.Limit}, err: order.ErrUnsupportedOrderType})
		for timeInForce := order.TimeInForce(1); timeInForce != 0; timeInForce <<= 1 {
			refusals = append(refusals, refusal{
				name:   fmt.Sprintf("time in force %d %s", uint16(timeInForce), timeInForce),
				cancel: order.Cancel{AssetType: asset.PerpetualContract, Type: order.AnyType, TimeInForce: timeInForce},
				err:    order.ErrUnsupportedTimeInForce,
			})
		}
		refusals = append(refusals,
			refusal{name: "combined time in force", cancel: order.Cancel{AssetType: asset.Spot, TimeInForce: order.GoodTillCancel | order.PostOnly}, err: order.ErrUnsupportedTimeInForce},
			refusal{name: "time in force for one side", cancel: order.Cancel{AssetType: asset.PerpetualContract, Pair: perpetualPair, Side: order.Sell, TimeInForce: order.PostOnly}, err: order.ErrUnsupportedTimeInForce},
		)
		for marginType := margin.Type(1); marginType != 0; marginType <<= 1 {
			refusals = append(refusals, refusal{
				name:   fmt.Sprintf("margin type %d %s", uint8(marginType), marginType),
				cancel: order.Cancel{AssetType: asset.PerpetualContract, Side: order.AnySide, MarginType: marginType},
				err:    margin.ErrMarginTypeUnsupported,
			})
		}
		refusals = append(refusals,
			refusal{name: "spot margin type for one side", cancel: order.Cancel{AssetType: asset.Spot, Side: order.Buy, MarginType: margin.SpotIsolated}, err: margin.ErrMarginTypeUnsupported},
			refusal{name: "spot margin type of cash", cancel: order.Cancel{AssetType: asset.Spot, Pair: spotPair, MarginType: margin.NoMargin}, err: margin.ErrMarginTypeUnsupported},
			refusal{name: "combined margin type", cancel: order.Cancel{AssetType: asset.PerpetualContract, MarginType: margin.Isolated | margin.Multi}, err: margin.ErrMarginTypeUnsupported},
		)
		for _, tc := range refusals {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				_, err := unavailable.CancelAllOrders(t.Context(), &tc.cancel)
				assert.ErrorIsf(t, err, tc.err, "CancelAllOrders should refuse a %s before any request", tc.name)
				refused := tc.cancel.Type.String()
				switch tc.err {
				case order.ErrUnsupportedTimeInForce:
					refused = tc.cancel.TimeInForce.String()
				case margin.ErrMarginTypeUnsupported:
					refused = tc.cancel.MarginType.String()
				}
				assert.ErrorContainsf(t, err, ": "+refused, "CancelAllOrders should name the filter value it refuses for a %s", tc.name)
			})
		}

		// A limit and a stop of the same market and side, which openOrders lists alike
		listed := `[{"coin":"BTC","side":"B","oid":11},{"coin":"BTC","side":"B","oid":12},{"coin":"BTC","side":"A","oid":13}]`
		for _, tc := range []struct {
			name   string
			cancel order.Cancel
			exp    map[string]string
		}{
			{name: "any type", cancel: order.Cancel{AssetType: asset.PerpetualContract, Type: order.AnyType}, exp: map[string]string{"11": "success", "12": "success", "13": "success"}},
			{name: "any type of one side", cancel: order.Cancel{AssetType: asset.PerpetualContract, Side: order.Buy, Type: order.AnyType}, exp: map[string]string{"11": "success", "12": "success"}},
			{name: "no type of one side", cancel: order.Cancel{AssetType: asset.PerpetualContract, Side: order.Sell}, exp: map[string]string{"13": "success"}},
			{name: "every other field set", cancel: order.Cancel{
				Exchange: "Hyperliquid", AccountID: testAccountAddress, ClientID: "client",
				AssetType: asset.PerpetualContract, Pair: perpetualPair, Side: order.AnySide, Type: order.AnyType,
			}, exp: map[string]string{"11": "success", "12": "success", "13": "success"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				cancelled, err := newTradingServerExchange(t, map[string]string{"openOrders": listed}, successes).CancelAllOrders(t.Context(), &tc.cancel)
				require.NoErrorf(t, err, "CancelAllOrders must not error for %s", tc.name)
				assert.Equalf(t, order.CancelAllResponse{Status: tc.exp}, cancelled, "CancelAllOrders should cancel the orders of %s", tc.name)
			})
		}
	})
	t.Run("an order listed after ones it leaves", func(t *testing.T) {
		t.Parallel()
		var action string
		listed := `[{"coin":"#90700","oid":1},{"coin":"MISSING","oid":2},{"oid":5},{"coin":"@107","oid":3},{"coin":"BTC","oid":4}]`
		cancelled, err := newTradingServerExchange(t, map[string]string{"openOrders": listed}, captureAction(t, &action, statusesResponse("cancel", `"success"`))).CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.PerpetualContract})
		assert.ErrorIs(t, err, errCoinMappingNotFound, "CancelAllOrders should report an order without a market")
		assert.ErrorIs(t, err, errCoinRequired, "CancelAllOrders should report an order without a coin")
		assert.Equal(t, order.CancelAllResponse{Status: map[string]string{"4": "success"}}, cancelled, "CancelAllOrders should cancel an order listed after ones it leaves")
		assert.JSONEq(t, `{"type":"cancel","cancels":[{"a":0,"o":4}]}`, action, "CancelAllOrders should send only the orders it cancels")
	})
	for side, code := range map[order.Side]string{order.Buy: "B", order.Sell: "A"} {
		t.Run("a "+side.String()+" beside an order with an unknown side", func(t *testing.T) {
			t.Parallel()
			unknownSide := newTradingServerExchange(t, map[string]string{"openOrders": `[{"coin":"BTC","side":"X","oid":1},{"coin":"BTC","side":"` + code + `","oid":2}]`}, successes)
			cancelled, err := unknownSide.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.PerpetualContract, Side: side})
			assert.ErrorIs(t, err, order.ErrSideIsInvalid, "CancelAllOrders should report an order whose side it cannot read")
			assert.ErrorContains(t, err, "order 1: ", "CancelAllOrders should name the order whose side it cannot read")
			assert.Equal(t, order.CancelAllResponse{Status: map[string]string{"2": "success"}}, cancelled, "CancelAllOrders should leave an order whose side it cannot read")
		})
	}
	t.Run("an order without a market before one with an unknown side", func(t *testing.T) {
		t.Parallel()
		ex := newTradingServerExchange(t, map[string]string{"openOrders": `[{"coin":"MISSING","side":"B","oid":1},{"coin":"BTC","side":"X","oid":2},{"coin":"BTC","side":"B","oid":3}]`}, successes)
		cancelled, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.PerpetualContract, Side: order.Buy})
		assert.ErrorIs(t, err, errCoinMappingNotFound, "CancelAllOrders should report the order without a market")
		assert.ErrorIs(t, err, order.ErrSideIsInvalid, "CancelAllOrders should report the order whose side it cannot read")
		assert.Equal(t, order.CancelAllResponse{Status: map[string]string{"3": "success"}}, cancelled, "CancelAllOrders should cancel an order listed after both")
	})
	otherAsset := newTradingServerExchange(t, map[string]string{"openOrders": `[{"coin":"@107","side":"X","oid":1},{"coin":"BTC","side":"B","oid":2}]`}, successes)
	result, err = otherAsset.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.PerpetualContract, Side: order.Buy})
	require.NoError(t, err, "CancelAllOrders must not read the side of an order of another asset")
	assert.Equal(t, order.CancelAllResponse{Status: map[string]string{"2": "success"}}, result, "CancelAllOrders should cancel only the requested asset's side")
	t.Run("an order of another pair with an unknown side", func(t *testing.T) {
		t.Parallel()
		ex := newTradingServerExchange(t, map[string]string{"openOrders": `[{"coin":"BTC","side":"X","oid":1}]`}, successes)
		_, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.PerpetualContract, Pair: currency.NewPair(currency.ETH, currency.USDC), Side: order.Buy})
		require.NoError(t, err, "CancelAllOrders must not read the side of an order of another pair")
	})

	orders := make([]string, maximumActionBatchSize+1)
	for i := range orders {
		orders[i] = `{"coin":"BTC","oid":` + strconv.Itoa(i+1) + `}`
	}
	chunked := newTradingServerExchange(t, map[string]string{"openOrders": `[` + strings.Join(orders, ",") + `]`}, successes)
	result, err = chunked.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.PerpetualContract})
	require.NoError(t, err, "CancelAllOrders must not error beyond one action's batch")
	assert.Len(t, result.Status, maximumActionBatchSize+1, "CancelAllOrders should cancel every order across batches")
	t.Run("a batch after a refused one", func(t *testing.T) {
		t.Parallel()
		ex := newTradingServerExchange(t, map[string]string{"openOrders": `[` + strings.Join(orders, ",") + `]`}, func(action map[string]any) string {
			if cancels, _ := action["cancels"].([]any); len(cancels) == maximumActionBatchSize {
				return rejectedActionResponse
			}
			return successes(action)
		})
		cancelled, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.PerpetualContract})
		assert.ErrorIs(t, err, errActionResponse, "CancelAllOrders should report a refused batch")
		assert.Equal(t, order.CancelAllResponse{Status: map[string]string{strconv.Itoa(len(orders)): "success"}}, cancelled, "CancelAllOrders should send the batches after a refused one")
	})
	t.Run("its context cancelled by the first of two batches", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		var sent atomic.Int64
		ex := newTradingServerExchange(t, map[string]string{"openOrders": `[{"coin":"ETH","oid":5000},` + strings.Join(orders, ",") + `]`}, func(map[string]any) string {
			sent.Add(1)
			cancel()
			return ""
		})
		_, err := ex.CancelAllOrders(ctx, &order.Cancel{AssetType: asset.PerpetualContract})
		require.ErrorIs(t, err, context.Canceled, "CancelAllOrders must return why it stopped")
		assert.EqualValues(t, 1, sent.Load(), "CancelAllOrders should send no batch once its context is cancelled")
		assert.NotErrorIs(t, err, errCoinMappingNotFound, "CancelAllOrders should fetch no market once its context is cancelled")
	})
	// Serial, so the cases run before the CancelAllOrders calls that follow
	for _, a := range []asset.Item{asset.Spot, asset.PerpetualContract} {
		t.Run(a.String()+" open orders failure", func(t *testing.T) {
			_, err = newUnavailableServerExchange(t).CancelAllOrders(t.Context(), &order.Cancel{AssetType: a})
			assert.ErrorIsf(t, err, request.ErrBadStatus, "CancelAllOrders should return a %s open orders failure", a)
		})
	}
	const missingOrder = "Order was never placed, already canceled, or filled. asset=10107"
	failed := newTradingServerExchange(t, map[string]string{"openOrders": openOrders}, respondWith(statusesResponse("cancel", `{"error":"`+missingOrder+`"}`)))
	result, err = failed.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot})
	assert.ErrorIs(t, err, errActionResponse, "CancelAllOrders should report a failed cancel")
	assert.Equal(t, order.CancelAllResponse{Status: map[string]string{"8": missingOrder}}, result, "CancelAllOrders should return a failed cancel's reason")
	outcomes, requests := newCountingServerExchange(t, map[string]string{"openOrders": `[{"coin":"#90700","oid":10},{"coin":"#90411","oid":11}]`})
	outcomes.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
	result, err = outcomes.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.PerpetualContract})
	require.NoError(t, err, "CancelAllOrders must leave HIP-4 outcome orders open")
	assert.Empty(t, result.Status, "CancelAllOrders should not cancel HIP-4 outcome orders")
	assert.Equal(t, map[string]int{"perpDexs:": 1, "openOrders:": 1}, requests(), "CancelAllOrders should not look up the markets of HIP-4 outcome orders")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if !mockTests || e.HTTPRecording {
		skipLiveWithoutPrivateKey(t, e)
		open, err := e.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.PerpetualContract, Pairs: currency.Pairs{perpetualPair}, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetActiveOrders must not error")
		if len(open) != 0 {
			t.Skipf("Live CancelAllOrders would cancel the account's %d open %s orders", len(open), perpetualPair)
		}
	}
	result, err = e.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.PerpetualContract, Pair: perpetualPair})
	require.NoError(t, err, "CancelAllOrders must not error for the perpetual test pair")
	if mockTests && !e.HTTPRecording {
		exp := order.CancelAllResponse{Status: map[string]string{strconv.FormatUint(testOrderID, 10): "success", "566563303543": "success"}}
		assert.Equal(t, exp, result, "CancelAllOrders should cancel the pair's perpetual orders, including its position TP/SL, and leave the outcome order open")
		return
	}
	for orderID, status := range result.Status {
		assert.Equalf(t, "success", status, "CancelAllOrders should cancel order %s", orderID)
	}
}

func TestGetOrderInfo(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderInfo(t.Context(), "", perpetualPair, asset.PerpetualContract)
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetOrderInfo must require an order ID")
	_, err = e.GetOrderInfo(t.Context(), "7", perpetualPair, asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetOrderInfo must reject an unsupported asset")
	_, err = new(Exchange).GetOrderInfo(t.Context(), "7", perpetualPair, asset.Empty)
	require.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "GetOrderInfo must require an account address")

	const openOrderStatus = `{"status":"order","order":{"order":{"coin":"BTC","side":"B","limitPx":"100","sz":"1","origSz":"2","oid":7,"timestamp":1791275926947,"isTrigger":false,"reduceOnly":false,"orderType":"Limit","tif":"Gtc"},"status":"open","statusTimestamp":1791275930650}}`
	ex := newTradingServerExchange(t, map[string]string{"orderStatus": openOrderStatus, "frontendOpenOrders": listedOpenOrder(openOrderStatus)}, nil)
	_, err = ex.GetOrderInfo(t.Context(), "invalid", currency.EMPTYPAIR, asset.Empty)
	assert.ErrorIs(t, err, errClientOrderIDInvalid, "GetOrderInfo should reject an identifier that is neither an order ID nor a client order ID")
	_, err = ex.GetOrderInfo(t.Context(), "7", spotPair, asset.Empty)
	assert.ErrorIs(t, err, order.ErrOrderNotFound, "GetOrderInfo should not return an order of another pair")
	for name, pair := range map[string]currency.Pair{
		"the reversed pair":         perpetualPair.Swap(),
		"the base in another quote": currency.NewBTCUSD(),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := newTradingServerExchange(t, map[string]string{"orderStatus": openOrderStatus, "frontendOpenOrders": listedOpenOrder(openOrderStatus)}, nil).GetOrderInfo(t.Context(), "7", pair, asset.Empty)
			assert.ErrorIsf(t, err, order.ErrOrderNotFound, "GetOrderInfo should not return a pair's order for %s", name)
		})
	}
	t.Run("the pair of a market with a lower-case name in upper case", func(t *testing.T) {
		t.Parallel()
		status := strings.Replace(openOrderStatus, `"BTC"`, `"abc"`, 1)
		lowerCase := newTradingServerExchange(t, map[string]string{"orderStatus": status, "frontendOpenOrders": listedOpenOrder(status)}, nil)
		lowerCase.setPairMappings(asset.PerpetualContract, []pairMapping{testLowerCaseMapping})
		result, err := lowerCase.GetOrderInfo(t.Context(), "7", testLowerCaseMapping.pair.Upper(), asset.PerpetualContract)
		require.NoError(t, err, "GetOrderInfo must not error")
		assert.Equal(t, testLowerCaseMapping.pair, result.Pair, "GetOrderInfo should return the order under its market's own pair")
	})
	_, err = ex.GetOrderInfo(t.Context(), "7", currency.EMPTYPAIR, asset.Spot)
	assert.ErrorIs(t, err, order.ErrOrderNotFound, "GetOrderInfo should not return an order of another asset")
	spotOrderStatus := strings.Replace(openOrderStatus, `"coin":"BTC"`, `"coin":"@107"`, 1)
	spotStatusOrder, err := newTradingServerExchange(t, map[string]string{"orderStatus": spotOrderStatus, "frontendOpenOrders": listedOpenOrder(spotOrderStatus)}, nil).GetOrderInfo(t.Context(), "7", currency.EMPTYPAIR, asset.Empty)
	require.NoError(t, err, "GetOrderInfo must not error for a spot order")
	assert.Equal(t, asset.Spot, spotStatusOrder.AssetType, "GetOrderInfo should return a spot order under the spot asset")
	assert.Equal(t, spotPair, spotStatusOrder.Pair, "GetOrderInfo should return a spot order under its spot pair")
	partlyFilledOrder, err := newTradingServerExchange(t, map[string]string{"orderStatus": partlyFilledOrderStatus, "frontendOpenOrders": partlyFilledOpenOrders}, nil).GetOrderInfo(t.Context(), "590283728884", perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetOrderInfo must not error for a partly filled open order")
	partlyFilledPlaced := time.UnixMilli(1793328290928).UTC()
	// Sizes are subtracted in float64, as the conversion subtracts them
	partlyFilledSize, partlyFilledLeft := 0.10316, 0.103
	expPartlyFilled := &order.Detail{TimeInForce: order.PostOnly, Price: 77548, Amount: partlyFilledSize, ExecutedAmount: partlyFilledSize - partlyFilledLeft, RemainingAmount: partlyFilledLeft, Exchange: partlyFilledOrder.Exchange, OrderID: "590283728884", ClientOrderID: "0x3431564378e884e0000000008ab21bc4", Type: order.Limit, Side: order.Sell, Status: order.PartiallyFilled, AssetType: asset.PerpetualContract, Date: partlyFilledPlaced, LastUpdated: partlyFilledPlaced, Pair: perpetualPair}
	assert.Equal(t, expPartlyFilled, partlyFilledOrder, "GetOrderInfo should return a partly filled open order's sizes as the open orders list it")
	counted, requests := newCountingServerExchange(t, map[string]string{"orderStatus": partlyFilledOrderStatus, "frontendOpenOrders": partlyFilledOpenOrders})
	counted.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping, testBuilderMapping})
	counted.setPairMappings(asset.Spot, []pairMapping{testSpotMapping})
	_, err = counted.GetOrderInfo(t.Context(), "590283728884", currency.EMPTYPAIR, asset.Empty)
	require.NoError(t, err, "GetOrderInfo must not error for an open order looked up without its pair or asset")
	assert.Equal(t, map[string]int{"orderStatus:": 1, "frontendOpenOrders:": 1}, requests(), "GetOrderInfo should read only the open orders of the order's own market")
	spotRecord := strings.NewReplacer(`"coin":"BTC"`, `"coin":"@107"`, `"sz":"1"`, `"sz":"2"`).Replace(openOrderStatus)
	countedSpot, spotRequests := newCountingServerExchange(t, map[string]string{"orderStatus": spotRecord, "frontendOpenOrders": listedOpenOrder(strings.Replace(spotRecord, `"sz":"2"`, `"sz":"0.4"`, 1))})
	countedSpot.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping, testBuilderMapping})
	countedSpot.setPairMappings(asset.Spot, []pairMapping{testSpotMapping})
	spotListed, err := countedSpot.GetOrderInfo(t.Context(), "7", currency.EMPTYPAIR, asset.Empty)
	require.NoError(t, err, "GetOrderInfo must not error for an open spot order looked up without its pair or asset")
	assert.Equal(t, 0.4, spotListed.RemainingAmount, "GetOrderInfo should take an open spot order's remaining size from the open orders")
	assert.Equal(t, map[string]int{"orderStatus:": 1, "frontendOpenOrders:": 1}, spotRequests(), "GetOrderInfo should read only the open orders of a spot order's market")
	// A client order ID passes to an order's replacement, so the open orders are searched by the record's order ID
	const replacedRecord = `{"status":"order","order":{"order":{"coin":"BTC","side":"A","limitPx":"100","sz":"2","origSz":"2","oid":7,"timestamp":1791275926947,"reduceOnly":false,"orderType":"Limit","tif":"Alo","cloid":"0x00000000000000000000000000000007"},"status":"open","statusTimestamp":1791275930650}}`
	const replacementRow = `{"coin":"BTC","side":"B","limitPx":"110","sz":"0.4","origSz":"1","oid":8,"timestamp":1791275935000,"reduceOnly":true,"orderType":"Limit","tif":"Gtc","cloid":"0x00000000000000000000000000000007"}`
	_, err = newTradingServerExchange(t, map[string]string{"orderStatus": replacedRecord, "frontendOpenOrders": "[" + replacementRow + "]"}, nil).GetOrderInfo(t.Context(), "0x00000000000000000000000000000007", perpetualPair, asset.PerpetualContract)
	assert.ErrorIs(t, err, order.ErrOrderNotFound, "GetOrderInfo should not combine an order's record with its replacement's listing")
	bothListed, err := newTradingServerExchange(t, map[string]string{"orderStatus": replacedRecord, "frontendOpenOrders": "[" + replacementRow + "," + strings.Replace(listedOpenOrder(replacedRecord)[1:], `"sz":"2"`, `"sz":"1.2"`, 1)}, nil).GetOrderInfo(t.Context(), "0x00000000000000000000000000000007", perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetOrderInfo must not error for an open order listed beside another with its client order ID")
	recordSize, listedLeft := 2.0, 1.2
	assert.Equal(t, "7", bothListed.OrderID, "GetOrderInfo should return the order its record names")
	assert.Equal(t, listedLeft, bothListed.RemainingAmount, "GetOrderInfo should take the remaining size of the order its record names")
	assert.Equal(t, recordSize-listedLeft, bothListed.ExecutedAmount, "GetOrderInfo should derive the executed size of the order its record names")
	// An open order's remaining size comes from the open orders whatever its market, status or recorded execution, and
	// its other fields from its record. Serial at every level, so the cases run before the GetOrderInfo calls that follow
	for _, market := range []struct {
		coin, dex string
		pair      currency.Pair
		a         asset.Item
	}{
		{coin: "BTC", pair: perpetualPair, a: asset.PerpetualContract},
		{coin: "@107", pair: spotPair, a: asset.Spot},
		{coin: "xyz:XYZ100", dex: "xyz", pair: testBuilderPair, a: asset.PerpetualContract},
	} {
		t.Run(subtestName(market.coin), func(t *testing.T) {
			for _, tc := range []struct {
				status, orderType string
				exp               order.Type
			}{
				{status: "open", orderType: "Limit", exp: order.Limit},
				{status: "triggered", orderType: "Stop Limit", exp: order.StopLimit},
			} {
				t.Run(tc.status, func(t *testing.T) {
					for _, recorded := range []string{"2", "0.6"} {
						t.Run("recorded with "+recorded+" left", func(t *testing.T) {
							record := `{"coin":"` + market.coin + `","side":"A","limitPx":"100","sz":"` + recorded + `","origSz":"2","oid":7,"timestamp":1791275926947,"isTrigger":false,"triggerPx":"0.0","reduceOnly":false,"orderType":"` + tc.orderType + `","tif":"Alo","cloid":"0x00000000000000000000000000000007"}`
							ex := newTradingServerExchange(t, map[string]string{
								"orderStatus":                      `{"status":"order","order":{"order":` + record + `,"status":"` + tc.status + `","statusTimestamp":1791275930650}}`,
								"frontendOpenOrders:" + market.dex: "[" + strings.Replace(record, `"sz":"`+recorded+`"`, `"sz":"0.4"`, 1) + "]",
							}, nil)
							result, err := ex.GetOrderInfo(t.Context(), "7", market.pair, market.a)
							require.NoErrorf(t, err, "GetOrderInfo must not error for a %s %s order recorded with %s left", market.coin, tc.status, recorded)
							exp := &order.Detail{Price: 100, Amount: 2, ExecutedAmount: 1.6, RemainingAmount: 0.4, Exchange: ex.Name, OrderID: "7", ClientOrderID: "0x00000000000000000000000000000007", Type: tc.exp, TimeInForce: order.PostOnly, Side: order.Sell, Status: order.PartiallyFilled, AssetType: market.a, Date: time.UnixMilli(1791275926947).UTC(), LastUpdated: time.UnixMilli(1791275930650).UTC(), Pair: market.pair}
							assert.Equalf(t, exp, result, "GetOrderInfo should take a %s %s order's sizes from the open orders though its record shows %s left", market.coin, tc.status, recorded)
						})
					}
				})
			}
		})
	}
	// Past frontendOpenOrders' limit, the open orders come from openOrders, without the type, time in force or trigger
	// price the order's record keeps
	cappedOrders := make([]string, maximumFrontendOpenOrders)
	for i := range cappedOrders {
		cappedOrders[i] = `{"coin":"BTC","side":"B","limitPx":"90","sz":"1","origSz":"1","oid":` + strconv.Itoa(1000+i) + `,"timestamp":1791275926947,"orderType":"Limit","tif":"Gtc"}`
	}
	cappedRecord := func(orderType, trigger, tif string) string {
		return `{"status":"order","order":{"order":{"coin":"BTC","side":"A","limitPx":"100","sz":"2","origSz":"2","oid":7,"timestamp":1791275926947,"isTrigger":` + strconv.FormatBool(trigger != "0.0") + `,"triggerPx":"` + trigger + `","reduceOnly":true,"orderType":"` + orderType + `","tif":` + tif + `,"cloid":"0x00000000000000000000000000000007"},"status":"open","statusTimestamp":1791275930650}}`
	}
	cappedResponses := func(record string) map[string]string {
		return map[string]string{
			"orderStatus":         record,
			"frontendOpenOrders:": "[" + strings.Join(cappedOrders, ",") + "]",
			"openOrders:":         `[{"coin":"BTC","side":"A","limitPx":"100","sz":"0.4","origSz":"2","oid":7,"timestamp":1791275926947,"reduceOnly":true,"cloid":"0x00000000000000000000000000000007"}]`,
		}
	}
	var cappedAction string
	capped := newTradingServerExchange(t, cappedResponses(cappedRecord("Limit", "0.0", `"Alo"`)), captureAction(t, &cappedAction, statusesResponse("order", `{"resting":{"oid":8}}`)))
	cappedOrder, err := capped.GetOrderInfo(t.Context(), "7", perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetOrderInfo must not error for an open order past frontendOpenOrders' limit")
	expCapped := &order.Detail{ReduceOnly: true, Price: 100, Amount: 2, ExecutedAmount: 1.6, RemainingAmount: 0.4, Exchange: capped.Name, OrderID: "7", ClientOrderID: "0x00000000000000000000000000000007", Type: order.Limit, TimeInForce: order.PostOnly, Side: order.Sell, Status: order.PartiallyFilled, AssetType: asset.PerpetualContract, Date: time.UnixMilli(1791275926947).UTC(), LastUpdated: time.UnixMilli(1791275930650).UTC(), Pair: perpetualPair}
	assert.Equal(t, expCapped, cappedOrder, "GetOrderInfo should keep the record's fields of an open order past frontendOpenOrders' limit")
	_, err = capped.ModifyOrder(t.Context(), &order.Modify{OrderID: "7", Pair: perpetualPair, AssetType: asset.PerpetualContract, Price: 101, Amount: 2})
	require.NoError(t, err, "ModifyOrder must not error for an open order past frontendOpenOrders' limit")
	assert.JSONEq(t, `{"type":"batchModify","modifies":[{"oid":7,"order":{"a":0,"b":false,"p":"101","s":"0.4","r":true,"t":{"limit":{"tif":"Alo"}},"c":"0x00000000000000000000000000000007"}}]}`, cappedAction, "ModifyOrder should replace what is left of an order past frontendOpenOrders' limit with its own fields")
	cappedTrigger, err := newTradingServerExchange(t, cappedResponses(cappedRecord("Stop Limit", "90.0", "null")), nil).GetOrderInfo(t.Context(), "7", perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetOrderInfo must not error for a trigger order past frontendOpenOrders' limit")
	assert.Equal(t, order.StopLimit, cappedTrigger.Type, "GetOrderInfo should keep the record's type of a trigger order past frontendOpenOrders' limit")
	assert.Equal(t, 90.0, cappedTrigger.TriggerPrice, "GetOrderInfo should keep the record's trigger price of a trigger order past frontendOpenOrders' limit")
	const unlistedTrigger = `{"status":"order","order":{"order":{"coin":"BTC","side":"A","limitPx":"80","sz":"1","origSz":"1","oid":12,"timestamp":1791275926947,"isTrigger":true,"triggerPx":"90","reduceOnly":true,"orderType":"Stop Limit","tif":null},"status":"open","statusTimestamp":1791275930650}}`
	// The cases assign the test's err and run before the GetOrderInfo calls that follow, so they run in order
	for _, tc := range []struct{ name, id, record string }{
		{name: "partly filled order", id: "590283728884", record: partlyFilledOrderStatus},
		{name: "open order", id: "7", record: openOrderStatus},
		{name: "triggered order", id: "7", record: strings.Replace(openOrderStatus, `"status":"open"`, `"status":"triggered"`, 1)},
		{name: "unlisted trigger order", id: "12", record: unlistedTrigger},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err = newTradingServerExchange(t, map[string]string{"orderStatus": tc.record, "frontendOpenOrders": `[]`}, nil).GetOrderInfo(t.Context(), tc.id, currency.EMPTYPAIR, asset.Empty)
			assert.ErrorIsf(t, err, order.ErrOrderNotFound, "GetOrderInfo should not return the record of open order %s, which the open orders no longer list", tc.id)
		})
	}
	_, err = newTradingServerExchange(t, map[string]string{"orderStatus": openOrderStatus, "frontendOpenOrders": `{`}, nil).GetOrderInfo(t.Context(), "7", perpetualPair, asset.PerpetualContract)
	require.Error(t, err, "GetOrderInfo must return the open orders' failure for an open order")
	assert.NotErrorIs(t, err, order.ErrOrderNotFound, "GetOrderInfo should not report an open order as not found when its open orders cannot be read")
	_, err = newTradingServerExchange(t, map[string]string{"orderStatus": openOrderStatus}, nil).GetOrderInfo(t.Context(), "7", perpetualPair, asset.PerpetualContract)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetOrderInfo should return the open orders' request failure for an open order")
	_, err = newTradingServerExchange(t, map[string]string{"orderStatus": openOrderStatus, "frontendOpenOrders": `{}`}, nil).GetOrderInfo(t.Context(), "7", perpetualPair, asset.PerpetualContract)
	require.Error(t, err, "GetOrderInfo must return an open orders reply that is not a list")
	assert.NotErrorIs(t, err, order.ErrOrderNotFound, "GetOrderInfo should not report an open order as not found when its open orders do not decode")
	_, err = newTradingServerExchange(t, map[string]string{"orderStatus": openOrderStatus, "frontendOpenOrders": `[{"coin":"MISSING","side":"B","limitPx":"1","sz":"1","origSz":"1","oid":8,"timestamp":1791275926947,"orderType":"Limit","tif":"Gtc"}]`}, nil).GetOrderInfo(t.Context(), "7", perpetualPair, asset.PerpetualContract)
	assert.ErrorIs(t, err, errCoinMappingNotFound, "GetOrderInfo should return the open orders' conversion failure for an open order it does not find")
	rejected, err := newTradingServerExchange(t, map[string]string{"orderStatus": strings.Replace(openOrderStatus, `"status":"open"`, `"status":"rejected"`, 1), "userFillsByTime": `[]`}, nil).GetOrderInfo(t.Context(), "7", perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetOrderInfo must not read the open orders for a rejected order")
	assert.Equal(t, order.Rejected, rejected.Status, "GetOrderInfo should return a rejected order's record")
	t.Run("an open order with nothing filled", func(t *testing.T) {
		t.Parallel()
		record := strings.Replace(openOrderStatus, `"sz":"1"`, `"sz":"2"`, 1)
		unfilled, err := newTradingServerExchange(t, map[string]string{"orderStatus": record, "frontendOpenOrders": listedOpenOrder(record)}, nil).GetOrderInfo(t.Context(), "7", perpetualPair, asset.PerpetualContract)
		require.NoError(t, err, "GetOrderInfo must not error for an open order with nothing filled")
		assert.Equal(t, order.Open, unfilled.Status, "GetOrderInfo should return an order with nothing filled as open")
	})
	// One size unit filled of a BTC order still makes it partly filled
	unitRecord := strings.NewReplacer(`"sz":"1"`, `"sz":"0.01"`, `"origSz":"2"`, `"origSz":"0.01"`).Replace(openOrderStatus)
	unitFilled, err := newTradingServerExchange(t, map[string]string{"orderStatus": unitRecord, "frontendOpenOrders": listedOpenOrder(strings.Replace(unitRecord, `"sz":"0.01"`, `"sz":"0.00999"`, 1))}, nil).GetOrderInfo(t.Context(), "7", perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetOrderInfo must not error for an order one size unit filled")
	unitSize, unitLeft := 0.01, 0.00999
	assert.Equal(t, order.PartiallyFilled, unitFilled.Status, "GetOrderInfo should report an order one size unit filled as partly filled")
	assert.Equal(t, unitSize-unitLeft, unitFilled.ExecutedAmount, "GetOrderInfo should report the size unit an order executed")
	// The cases assign the test's err and run before the GetOrderInfo calls that follow, so they run in order
	for _, response := range []string{`{"status":"unknownOid"}`, `{"status":"order","order":null}`} {
		t.Run(subtestName(response), func(t *testing.T) {
			_, err = newTradingServerExchange(t, map[string]string{"orderStatus": response, "frontendOpenOrders": `[]`}, nil).GetOrderInfo(t.Context(), "7", currency.EMPTYPAIR, asset.Empty)
			assert.ErrorIsf(t, err, order.ErrOrderNotFound, "GetOrderInfo should report %s as not found", response)
		})
	}
	// orderStatus can report an older order that is still open as unknown, so such an order is found among the open orders
	const olderOpenOrders = `[{"coin":"BTC","side":"A","limitPx":"85260.0","sz":"0.04384","origSz":"0.05","oid":573783590636,"timestamp":1791950640557,"orderType":"Limit","tif":"Alo","reduceOnly":true,"cloid":"0x0000000000000000000000000000000a"},` +
		`{"coin":"BTC","side":"A","limitPx":"80.0","sz":"1.0","origSz":"1.0","oid":573783590638,"timestamp":1791950640557,"orderType":"Stop Market","isTrigger":true,"triggerPx":"90.0","reduceOnly":true,"tif":null},` +
		`{"coin":"@107","side":"B","limitPx":"95.5","sz":"1.5","origSz":"1.5","oid":573783590637,"timestamp":1791950640557,"orderType":"Limit","tif":"Gtc"}]`
	beyondReach := newTradingServerExchange(t, map[string]string{"orderStatus": `{"status":"unknownOid"}`, "frontendOpenOrders": olderOpenOrders}, nil)
	placed := time.UnixMilli(1791950640557).UTC()
	// Sizes are subtracted in float64, as the conversion subtracts them
	originalSize, remainingSize := 0.05, 0.04384
	perpetualOrder := &order.Detail{TimeInForce: order.PostOnly, ReduceOnly: true, Price: 85260, Amount: originalSize, ExecutedAmount: originalSize - remainingSize, RemainingAmount: remainingSize, Exchange: beyondReach.Name, OrderID: "573783590636", ClientOrderID: "0x0000000000000000000000000000000a", Type: order.Limit, Side: order.Sell, Status: order.PartiallyFilled, AssetType: asset.PerpetualContract, Date: placed, LastUpdated: placed, Pair: perpetualPair}
	triggerOrder := &order.Detail{TimeInForce: order.GoodTillCancel, ReduceOnly: true, Price: 80, Amount: 1, TriggerPrice: 90, RemainingAmount: 1, Exchange: beyondReach.Name, OrderID: "573783590638", Type: order.StopMarket, Side: order.Sell, Status: order.Open, AssetType: asset.PerpetualContract, Date: placed, LastUpdated: placed, Pair: perpetualPair}
	spotOrder := &order.Detail{TimeInForce: order.GoodTillCancel, Price: 95.5, Amount: 1.5, RemainingAmount: 1.5, Exchange: beyondReach.Name, OrderID: "573783590637", Type: order.Limit, Side: order.Buy, Status: order.Open, AssetType: asset.Spot, Date: placed, LastUpdated: placed, Pair: spotPair}
	// The cases share beyondReach in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name       string
		identifier string
		pair       currency.Pair
		a          asset.Item
		exp        *order.Detail
	}{
		{name: "order ID with its market", identifier: "573783590636", pair: perpetualPair, a: asset.PerpetualContract, exp: perpetualOrder},
		{name: "zero-padded order ID", identifier: "000573783590636", exp: perpetualOrder},
		{name: "client order ID", identifier: "0x0000000000000000000000000000000a", exp: perpetualOrder},
		{name: "upper-case client order ID", identifier: "0X0000000000000000000000000000000A", exp: perpetualOrder},
		{name: "trigger order ID with its market", identifier: "573783590638", pair: perpetualPair, a: asset.PerpetualContract, exp: triggerOrder},
		{name: "spot order ID", identifier: "573783590637", exp: spotOrder},
		{name: "spot order ID with its market", identifier: "573783590637", pair: spotPair, a: asset.Spot, exp: spotOrder},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := beyondReach.GetOrderInfo(t.Context(), tc.identifier, tc.pair, tc.a)
			require.NoErrorf(t, err, "GetOrderInfo must find the open order %s that orderStatus no longer resolves", tc.identifier)
			assert.Equalf(t, tc.exp, result, "GetOrderInfo should return the open order %s from the open orders", tc.identifier)
		})
	}
	// The cases share beyondReach in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name       string
		identifier string
		pair       currency.Pair
		a          asset.Item
	}{
		{name: "truncated order ID", identifier: "57378359063"},
		{name: "another pair", identifier: "573783590636", pair: spotPair},
		{name: "another pair of its asset", identifier: "573783590636", pair: spotPair, a: asset.PerpetualContract},
		{name: "another asset", identifier: "573783590636", a: asset.Spot},
		{name: "its pair under another asset", identifier: "573783590636", pair: perpetualPair, a: asset.Spot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err = beyondReach.GetOrderInfo(t.Context(), tc.identifier, tc.pair, tc.a)
			assert.ErrorIsf(t, err, order.ErrOrderNotFound, "GetOrderInfo should not return another open order for %s with pair %q and asset %q", tc.identifier, tc.pair, tc.a)
		})
	}
	failedDEX := newInfoServerExchange(t, map[string]string{"orderStatus": `{"status":"unknownOid"}`, "perpDexs": `[null,{"name":"xyz"}]`, "frontendOpenOrders:": `[]`}, nil)
	failedDEX.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping, testBuilderMapping})
	failedDEX.setPairMappings(asset.Spot, []pairMapping{testSpotMapping})
	_, err = failedDEX.GetOrderInfo(t.Context(), "7", currency.EMPTYPAIR, asset.Empty)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetOrderInfo should report a DEX's failed open order listing though the next asset type's listing succeeds")
	unknownMarket := newTradingServerExchange(t, map[string]string{"orderStatus": `{"status":"unknownOid"}`, "frontendOpenOrders": `[{"coin":"MISSING","side":"B","limitPx":"1","sz":"1","origSz":"1","oid":8,"timestamp":1791950640557,"orderType":"Limit","tif":"Gtc"},` + olderOpenOrders[1:]}, nil)
	found, err := unknownMarket.GetOrderInfo(t.Context(), "573783590637", currency.EMPTYPAIR, asset.Empty)
	require.NoError(t, err, "GetOrderInfo must find an open spot order though a perpetual order fails to convert")
	assert.Equal(t, "573783590637", found.OrderID, "GetOrderInfo should return the requested open spot order")
	_, err = unknownMarket.GetOrderInfo(t.Context(), "9", currency.EMPTYPAIR, asset.Empty)
	assert.ErrorIs(t, err, errCoinMappingNotFound, "GetOrderInfo should report an open order it cannot convert rather than an unknown order as not found")
	_, err = newTradingServerExchange(t, map[string]string{"orderStatus": `{"status":"unknownOid"}`, "frontendOpenOrders": `{`}, nil).GetOrderInfo(t.Context(), "573783590636", perpetualPair, asset.PerpetualContract)
	require.Error(t, err, "GetOrderInfo must return an open order listing failure")
	assert.NotErrorIs(t, err, order.ErrOrderNotFound, "GetOrderInfo should not report an order as not found when its open orders cannot be read")
	_, err = newTradingServerExchange(t, map[string]string{"orderStatus": strings.Replace(openOrderStatus, `"BTC"`, `"MISSING"`, 1)}, nil).GetOrderInfo(t.Context(), "7", currency.EMPTYPAIR, asset.Empty)
	assert.ErrorIs(t, err, errCoinMappingNotFound, "GetOrderInfo should report an order without a market")
	_, err = newUnavailableServerExchange(t).GetOrderInfo(t.Context(), "7", currency.EMPTYPAIR, asset.Empty)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetOrderInfo should return an order status failure")

	// orderStatus lists a position TP/SL order without a size, as live, so an open one takes the size of the position it
	// closes, as GetActiveOrders sizes it
	const positionOrderStatus = `{"status":"order","order":{"order":{"coin":"BTC","side":"B","limitPx":"99000.0","sz":"0.0","origSz":"0.0","oid":14,"timestamp":1791275926947,"triggerCondition":"Price above 90000","isTrigger":true,"triggerPx":"90000.0","isPositionTpsl":true,"reduceOnly":true,"orderType":"Stop Market","tif":null},"status":"open","statusTimestamp":1791275926947}}`
	const btcShortPosition = `{"assetPositions":[{"type":"oneWay","position":{"coin":"ETH","szi":"3"}},{"type":"oneWay","position":{"coin":"BTC","szi":"-0.25"}}]}`
	positioned := newTradingServerExchange(t, map[string]string{"orderStatus": positionOrderStatus, "clearinghouseState": btcShortPosition}, nil)
	positionOrder, err := positioned.GetOrderInfo(t.Context(), "14", perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetOrderInfo must not error for an open position TP/SL order")
	positionPlaced := time.UnixMilli(1791275926947).UTC()
	expPositionOrder := &order.Detail{TimeInForce: order.GoodTillCancel, ReduceOnly: true, Price: 99000, Amount: 0.25, TriggerPrice: 90000, RemainingAmount: 0.25, Exchange: positioned.Name, OrderID: "14", Type: order.StopMarket, Side: order.Buy, Status: order.Open, AssetType: asset.PerpetualContract, Date: positionPlaced, LastUpdated: positionPlaced, Pair: perpetualPair}
	assert.Equal(t, expPositionOrder, positionOrder, "GetOrderInfo should size an open position TP/SL order from its position")
	_, err = newTradingServerExchange(t, map[string]string{"orderStatus": positionOrderStatus}, nil).GetOrderInfo(t.Context(), "14", perpetualPair, asset.PerpetualContract)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetOrderInfo should return the positions failure of an open position TP/SL order")
	// A closed position also leaves its TP/SL order at size 0, which a failure other than a position read must not hide
	listedPositionOrder := listedOpenOrder(positionOrderStatus)
	unreadPositionOrder, err := newTradingServerExchange(t, map[string]string{"orderStatus": `{"status":"unknownOid"}`, "frontendOpenOrders:": listedPositionOrder}, nil).GetOrderInfo(t.Context(), "14", currency.EMPTYPAIR, asset.Empty)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetOrderInfo should return the positions failure of an open position TP/SL order orderStatus reports as unknown")
	assert.ErrorIs(t, err, errPositionSizesUnread, "GetOrderInfo should report an unknown position TP/SL order it cannot size as such")
	assert.Nil(t, unreadPositionOrder, "GetOrderInfo should return no order it cannot size")
	const positionClientOrderID = "0x00000000000000000000000000000014"
	_, err = newTradingServerExchange(t, map[string]string{"orderStatus": `{"status":"unknownOid"}`, "frontendOpenOrders:": strings.Replace(listedPositionOrder, `"tif":null`, `"tif":null,"cloid":"`+positionClientOrderID+`"`, 1)}, nil).GetOrderInfo(t.Context(), positionClientOrderID, currency.EMPTYPAIR, asset.Empty)
	assert.ErrorIs(t, err, errPositionSizesUnread, "GetOrderInfo should report an unknown position TP/SL order found by its client order ID that it cannot size as such")
	_, err = newTradingServerExchange(t, map[string]string{"orderStatus": `{"status":"unknownOid"}`, "frontendOpenOrders:": listedPositionOrder, "clearinghouseState:": `{`}, nil).GetOrderInfo(t.Context(), "14", currency.EMPTYPAIR, asset.Empty)
	assert.ErrorIs(t, err, errPositionSizesUnread, "GetOrderInfo should report any failure of the position read of an unknown position TP/SL order")
	_, err = newTradingServerExchange(t, map[string]string{"orderStatus": `{"status":"unknownOid"}`, "frontendOpenOrders:": "[" + strings.Join(cappedOrders, ",") + "]", "openOrders:": `[{"coin":"BTC","side":"B","limitPx":"99000.0","sz":"0.0","origSz":"0.0","oid":14,"timestamp":1791275926947}]`}, nil).GetOrderInfo(t.Context(), "14", currency.EMPTYPAIR, asset.Empty)
	assert.ErrorIs(t, err, errPositionSizesUnread, "GetOrderInfo should report an unknown position TP/SL order past frontendOpenOrders' limit it cannot size as such")
	unknownPositionOrder, err := newTradingServerExchange(t, map[string]string{"orderStatus": `{"status":"unknownOid"}`, "frontendOpenOrders:": listedPositionOrder, "clearinghouseState:": btcShortPosition}, nil).GetOrderInfo(t.Context(), "14", currency.EMPTYPAIR, asset.Empty)
	require.NoError(t, err, "GetOrderInfo must not error for an open position TP/SL order orderStatus reports as unknown")
	assert.Equal(t, 0.25, unknownPositionOrder.Amount, "GetOrderInfo should size an open position TP/SL order orderStatus reports as unknown from its position")
	positionRow := strings.Trim(listedPositionOrder, "[]")
	unconvertibleRow := `{"coin":"NOTACOIN","side":"B","limitPx":"90","sz":"1","origSz":"1","oid":15,"timestamp":1791275926947}`
	cappedBesidePosition := "[" + positionRow + "," + strings.Join(cappedOrders[1:], ",") + "]"
	// Serial, so the cases run before the GetOrderInfo calls that follow
	for _, tc := range []struct {
		failure   string
		responses map[string]string
	}{
		{failure: "another DEX's listing", responses: map[string]string{"frontendOpenOrders:": listedPositionOrder, "frontendOpenOrders:xyz": `{`}},
		{failure: "an order that cannot convert", responses: map[string]string{"frontendOpenOrders:": "[" + positionRow + "," + unconvertibleRow + "]"}},
		{failure: "the open orders past frontendOpenOrders' limit", responses: map[string]string{"frontendOpenOrders:": cappedBesidePosition}},
		{failure: "an order past frontendOpenOrders' limit that cannot convert", responses: map[string]string{"frontendOpenOrders:": cappedBesidePosition, "openOrders:": `[{"coin":"BTC","side":"B","limitPx":"99000.0","sz":"0.0","origSz":"0.0","oid":14,"timestamp":1791275926947,"reduceOnly":true},` + unconvertibleRow + "]"}},
		{failure: "another DEX's open orders past frontendOpenOrders' limit", responses: map[string]string{"frontendOpenOrders:": listedPositionOrder, "frontendOpenOrders:xyz": "[" + strings.ReplaceAll(strings.Join(cappedOrders, ","), "BTC", "xyz:XYZ100") + "]", "openOrders:xyz": `{`}},
		{failure: "another DEX's order that cannot convert", responses: map[string]string{"frontendOpenOrders:": listedPositionOrder, "frontendOpenOrders:xyz": "[" + strings.Replace(unconvertibleRow, "NOTACOIN", "xyz:NEW", 1) + "]"}},
	} {
		t.Run(tc.failure, func(t *testing.T) {
			tc.responses["orderStatus"] = `{"status":"unknownOid"}`
			unreadPositionOrder, err := newTradingServerExchange(t, tc.responses, nil).GetOrderInfo(t.Context(), "14", currency.EMPTYPAIR, asset.Empty)
			assert.ErrorIs(t, err, errPositionSizesUnread, "GetOrderInfo should report the failed position read")
			assert.Nil(t, unreadPositionOrder, "GetOrderInfo should return no order when the position read fails")
			tc.responses["clearinghouseState:"] = `{"assetPositions":[]}`
			closedPositionOrder, err := newTradingServerExchange(t, tc.responses, nil).GetOrderInfo(t.Context(), "14", currency.EMPTYPAIR, asset.Empty)
			require.NoErrorf(t, err, "GetOrderInfo must not return the failure of %s for a position TP/SL order whose position has closed", tc.failure)
			assert.Zerof(t, closedPositionOrder.Amount, "GetOrderInfo should leave a position TP/SL order unsized beside the failure of %s once its position has closed", tc.failure)
		})
	}
	// Serial, so the cases run before the GetOrderInfo calls that follow
	for _, remaining := range []string{"1", "2"} {
		t.Run(remaining+" left", func(t *testing.T) {
			listed := strings.Replace(listedOpenOrder(openOrderStatus), `"sz":"1"`, `"sz":"`+remaining+`"`, 1)
			sizedBesideUnread, err := newTradingServerExchange(t, map[string]string{"orderStatus": `{"status":"unknownOid"}`, "frontendOpenOrders:": listed, "frontendOpenOrders:xyz": strings.Replace(listedPositionOrder, `"coin":"BTC"`, `"coin":"xyz:XYZ100"`, 1)}, nil).GetOrderInfo(t.Context(), "7", currency.EMPTYPAIR, asset.Empty)
			require.NoErrorf(t, err, "GetOrderInfo must not return another DEX's positions failure for a sized order with %s left", remaining)
			assert.Equalf(t, 2.0, sizedBesideUnread.Amount, "GetOrderInfo should keep the size of an order with %s left, listed beside one it cannot size", remaining)
		})
	}
	t.Run("an order it cannot size after one with a size", func(t *testing.T) {
		t.Parallel()
		listed := "[" + strings.Trim(listedOpenOrder(openOrderStatus), "[]") + "," + positionRow + "]"
		_, err := newTradingServerExchange(t, map[string]string{"orderStatus": `{"status":"unknownOid"}`, "frontendOpenOrders:": listed}, nil).GetOrderInfo(t.Context(), "14", currency.EMPTYPAIR, asset.Empty)
		assert.ErrorIs(t, err, errPositionSizesUnread, "GetOrderInfo should return the failed position read for an order whose size comes from the position, though an order with a size is listed first")
	})
	cancelledPositionOrder, err := newTradingServerExchange(t, map[string]string{"orderStatus": strings.Replace(positionOrderStatus, `"status":"open"`, `"status":"canceled"`, 1)}, nil).GetOrderInfo(t.Context(), "14", perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetOrderInfo must not read positions for a cancelled position TP/SL order")
	assert.Zero(t, cancelledPositionOrder.Amount, "GetOrderInfo should leave a cancelled position TP/SL order unsized")
	sizedPositionStatus := strings.NewReplacer(`"sz":"0.0"`, `"sz":"0.1"`, `"origSz":"0.0"`, `"origSz":"0.1"`).Replace(positionOrderStatus)
	partlyFilledPosition, err := newTradingServerExchange(t, map[string]string{"orderStatus": sizedPositionStatus, "frontendOpenOrders": listedOpenOrder(strings.Replace(sizedPositionStatus, `"sz":"0.1"`, `"sz":"0.04"`, 1))}, nil).GetOrderInfo(t.Context(), "14", perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetOrderInfo must not error for a partly filled position TP/SL order placed with a size")
	assert.Equal(t, 0.04, partlyFilledPosition.RemainingAmount, "GetOrderInfo should take a sized position TP/SL order's remaining size from the open orders")
	sizedPositionOrder, err := newTradingServerExchange(t, map[string]string{"orderStatus": sizedPositionStatus, "frontendOpenOrders": listedOpenOrder(sizedPositionStatus)}, nil).GetOrderInfo(t.Context(), "14", perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetOrderInfo must not read positions for a position TP/SL order with a size")
	assert.Equal(t, 0.1, sizedPositionOrder.Amount, "GetOrderInfo should keep the size of a position TP/SL order placed with one")
	unsizedStatus := strings.Replace(positionOrderStatus, `"isPositionTpsl":true`, `"isPositionTpsl":false`, 1)
	unsizedOrder, err := newTradingServerExchange(t, map[string]string{"orderStatus": unsizedStatus, "frontendOpenOrders": listedOpenOrder(unsizedStatus)}, nil).GetOrderInfo(t.Context(), "14", perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetOrderInfo must not read positions for an order that is not a position TP/SL")
	assert.Zero(t, unsizedOrder.Amount, "GetOrderInfo should size only position TP/SL orders from their positions")
	builderPositioned := newInfoServerExchange(t, map[string]string{
		"orderStatus":            strings.Replace(positionOrderStatus, `"coin":"BTC"`, `"coin":"xyz:XYZ100"`, 1),
		"clearinghouseState:":    btcShortPosition,
		"clearinghouseState:xyz": `{"assetPositions":[{"type":"oneWay","position":{"coin":"xyz:XYZ100","szi":"0.5"}}]}`,
	}, nil)
	builderPositioned.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping, testBuilderMapping})
	builderPositionOrder, err := builderPositioned.GetOrderInfo(t.Context(), "14", testBuilderPair, asset.PerpetualContract)
	require.NoError(t, err, "GetOrderInfo must not error for an open position TP/SL order on a builder-deployed DEX")
	assert.Equal(t, 0.5, builderPositionOrder.Amount, "GetOrderInfo should size a position TP/SL order from its own DEX's position")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	if mockTests && e.HTTPRecording {
		// Ahead of the unknown order's lookup, as recording it would replace the open orders holding the recorded order
		t.Skip("The recorded order exists only in the mock responses")
	}
	_, err = e.GetOrderInfo(t.Context(), "1", perpetualPair, asset.PerpetualContract)
	assert.ErrorIs(t, err, order.ErrOrderNotFound, "GetOrderInfo should report an unknown order as not found")
	if !mockTests {
		t.Run("an order of the account's", func(t *testing.T) {
			t.Parallel()
			// liveOrderID is the order ID of a BTC perpetual limit order of the account the credentials act for; please
			// supply your own for live testing
			liveOrderID := uint64(0)
			if liveOrderID == 0 {
				t.Skip("liveOrderID names no order of the account's to look up")
			}
			orderID := strconv.FormatUint(liveOrderID, 10)
			result, err := e.GetOrderInfo(t.Context(), orderID, perpetualPair, asset.PerpetualContract)
			require.NoError(t, err, "GetOrderInfo must not error for the account's order")
			exp := &order.Detail{Exchange: e.Name, OrderID: orderID, Type: order.Limit, Pair: perpetualPair, AssetType: asset.PerpetualContract}
			assert.Equal(t, exp, &order.Detail{Exchange: result.Exchange, OrderID: result.OrderID, Type: result.Type, Pair: result.Pair, AssetType: result.AssetType}, "GetOrderInfo should return the limit order asked for")
			assert.NotEqual(t, order.UnknownSide, result.Side, "GetOrderInfo should return the order's side")
			assert.NotEqual(t, order.UnknownStatus, result.Status, "GetOrderInfo should return the order's status")
			assert.Positive(t, result.Price, "GetOrderInfo should return the order's limit price")
			assert.Positive(t, result.Amount, "GetOrderInfo should return the order's amount")
			assert.False(t, result.Date.IsZero(), "GetOrderInfo should return the order's placement time")
		})
		return
	}
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name    string
		orderID string
		pair    currency.Pair
		a       asset.Item
	}{
		{name: "recorded order ID", orderID: strconv.FormatUint(testOrderID, 10), pair: perpetualPair, a: asset.PerpetualContract},
		{name: "recorded order ID with the pair in lower case with a delimiter", orderID: strconv.FormatUint(testOrderID, 10), pair: perpetualPair.Format(typedFormat), a: asset.PerpetualContract},
		{name: "recorded order ID with the pair without a delimiter", orderID: strconv.FormatUint(testOrderID, 10), pair: currency.NewBTCUSDC(), a: asset.PerpetualContract},
		{name: "recorded order ID with the pair in lower case without a delimiter", orderID: strconv.FormatUint(testOrderID, 10), pair: perpetualPair.Format(currency.EMPTYFORMAT), a: asset.PerpetualContract},
		{name: "recorded client order ID", orderID: testClientOrderID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := e.GetOrderInfo(t.Context(), tc.orderID, tc.pair, tc.a)
			require.NoErrorf(t, err, "GetOrderInfo must not error for %s", tc.orderID)
			exp := testOpenOrderDetail(e.Name, time.UnixMilli(1791275926947))
			assert.Equalf(t, &exp, result, "GetOrderInfo should convert the order for %s", tc.orderID)
		})
	}
}

func TestFindOpenOrder(t *testing.T) {
	t.Parallel()
	const listing = `[{"coin":"BTC","side":"A","limitPx":"100","sz":"1","origSz":"1","oid":7,"timestamp":1791275926947,"orderType":"Limit","tif":"Gtc","cloid":"0x0000000000000000000000000000000b"},` +
		`{"coin":"@107","side":"B","limitPx":"95.5","sz":"1.5","origSz":"1.5","oid":8,"timestamp":1791275926947,"orderType":"Limit","tif":"Gtc"}]`
	ex := newTradingServerExchange(t, map[string]string{"frontendOpenOrders": listing}, nil)
	// The market's base is in lower case, as that of one named without a capital letter would be
	ex.setPairMappings(asset.Spot, []pairMapping{{pair: currency.NewPairWithDelimiter("hype", "USDC", "-"), coin: "@107"}})
	// The cases share ex and its server in order, so each also checks that a lookup keeps nothing from the last
	for _, tc := range []struct {
		name       string
		identifier *OrderStatusRequest
		pair       currency.Pair
		a          asset.Item
		exp        string
		err        error
	}{
		{name: "order ID of the asset", identifier: &OrderStatusRequest{OrderID: 7}, a: asset.PerpetualContract, exp: "7"},
		{name: "client order ID in another case", identifier: &OrderStatusRequest{ClientOrderID: "0x0000000000000000000000000000000B"}, exp: "7"},
		{name: "order ID of the pair", identifier: &OrderStatusRequest{OrderID: 8}, pair: spotPair, exp: "8"},
		{name: "order ID of the pair in lower case with a delimiter", identifier: &OrderStatusRequest{OrderID: 8}, pair: spotPair.Format(typedFormat), exp: "8"},
		{name: "order ID of the pair without a delimiter", identifier: &OrderStatusRequest{OrderID: 7}, pair: currency.NewBTCUSDC(), exp: "7"},
		{name: "order ID of the pair in lower case without a delimiter", identifier: &OrderStatusRequest{OrderID: 8}, pair: spotPair.Format(currency.EMPTYFORMAT), exp: "8"},
		{name: "order ID of another asset", identifier: &OrderStatusRequest{OrderID: 8}, a: asset.PerpetualContract, err: order.ErrOrderNotFound},
		{name: "order ID of another pair", identifier: &OrderStatusRequest{OrderID: 7}, pair: spotPair, err: order.ErrOrderNotFound},
		{name: "order ID of the reversed pair", identifier: &OrderStatusRequest{OrderID: 7}, pair: perpetualPair.Swap(), err: order.ErrOrderNotFound},
		{name: "unlisted order ID", identifier: &OrderStatusRequest{OrderID: 9}, err: order.ErrOrderNotFound},
		{name: "unlisted client order ID", identifier: &OrderStatusRequest{ClientOrderID: testClientOrderID}, err: order.ErrOrderNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := ex.findOpenOrder(t.Context(), tc.identifier, tc.pair, tc.a)
			if tc.err != nil {
				assert.ErrorIsf(t, err, tc.err, "findOpenOrder should not find %+v with pair %q and asset %q", tc.identifier, tc.pair, tc.a)
				return
			}
			require.NoErrorf(t, err, "findOpenOrder must find %+v with pair %q and asset %q", tc.identifier, tc.pair, tc.a)
			assert.Equalf(t, tc.exp, result.OrderID, "findOpenOrder should return order %s", tc.exp)
		})
	}
	t.Run("client order ID of a later order", func(t *testing.T) {
		t.Parallel()
		later := newTradingServerExchange(t, map[string]string{"frontendOpenOrders": strings.TrimSuffix(listing, "]") +
			`,{"coin":"BTC","side":"B","limitPx":"90","sz":"1","origSz":"1","oid":10,"timestamp":1791275926947,"orderType":"Limit","tif":"Gtc","cloid":"0x0000000000000000000000000000000c"}]`}, nil)
		result, err := later.findOpenOrder(t.Context(), &OrderStatusRequest{ClientOrderID: "0x0000000000000000000000000000000c"}, currency.EMPTYPAIR, asset.Empty)
		require.NoError(t, err, "findOpenOrder must find an order listed after another of its asset")
		assert.Equal(t, "10", result.OrderID, "findOpenOrder should return the order with the client order ID")
	})
	_, err := newTradingServerExchange(t, map[string]string{"frontendOpenOrders": `{`}, nil).findOpenOrder(t.Context(), &OrderStatusRequest{OrderID: 7}, currency.EMPTYPAIR, asset.Empty)
	require.Error(t, err, "findOpenOrder must return a listing failure")
	assert.NotErrorIs(t, err, order.ErrOrderNotFound, "findOpenOrder should not report an order as not found when the listings fail")
}

// testTimeWindow checks that a listing refuses a pair of times it can't use before it sends a request, and applies one
// alone, or two within a second, by the second its orders were placed in
func testTimeWindow(t *testing.T, list func(*Exchange, context.Context, *order.MultiOrderRequest) (order.FilteredOrders, error)) {
	t.Helper()
	now := time.Now()
	for _, tc := range []struct {
		name       string
		start, end time.Time
		err        error
	}{
		{name: "a start after the end", start: now, end: now.Add(-time.Hour), err: common.ErrStartAfterEnd},
		{name: "a start equal to the end", start: now, end: now, err: common.ErrStartEqualsEnd},
		{name: "a start in the future", start: now.Add(time.Hour), end: now.Add(2 * time.Hour), err: common.ErrStartAfterTimeNow},
		{name: "a start at the Unix epoch", start: time.Unix(0, 0), end: now, err: common.ErrDateUnset},
	} {
		for _, a := range []asset.Item{asset.Spot, asset.PerpetualContract} {
			t.Run(tc.name+" for "+a.String()+" orders", func(t *testing.T) {
				t.Parallel()
				ex, requests := newCountingServerExchange(t, nil)
				_, err := list(ex, t.Context(), &order.MultiOrderRequest{AssetType: a, Side: order.AnySide, Type: order.AnyType, StartTime: tc.start, EndTime: tc.end})
				assert.ErrorIs(t, err, tc.err, "The listing should refuse this pair of times")
				assert.Empty(t, requests(), "The listing should refuse them before it sends a request")
			})
		}
	}
	// Two orders placed ten seconds apart. The history gives both a later change, a minute after the first was placed
	const listed = `{"coin":"BTC","side":"B","limitPx":"100","sz":"1","origSz":"1","oid":1,"timestamp":1791275926947,"orderType":"Limit","tif":"Gtc"}`
	later := strings.NewReplacer(`"oid":1`, `"oid":2`, "1791275926947", "1791275936947").Replace(listed)
	responses := map[string]string{
		"frontendOpenOrders": `[` + later + `,` + listed + `]`,
		"historicalOrders":   `[{"order":` + later + `,"status":"open","statusTimestamp":1791275986947},{"order":` + listed + `,"status":"open","statusTimestamp":1791275986947}]`,
	}
	between := time.UnixMilli(1791275931947)
	for _, tc := range []struct {
		name       string
		start, end time.Time
		exp        string
	}{
		{name: "a start alone", start: between, exp: "2"},
		{name: "an end alone", end: between, exp: "1"},
		{name: "a start and an end within a second", start: time.UnixMilli(1791275926100), end: time.UnixMilli(1791275926200), exp: "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			orders, err := list(newTradingServerExchange(t, responses, nil), t.Context(), &order.MultiOrderRequest{AssetType: asset.PerpetualContract, Side: order.AnySide, Type: order.AnyType, StartTime: tc.start, EndTime: tc.end})
			require.NoErrorf(t, err, "The listing must not error for %s", tc.name)
			require.Lenf(t, orders, 1, "The listing must return exactly one order for %s", tc.name)
			assert.Equalf(t, tc.exp, orders[0].OrderID, "The listing should filter by placement time for %s", tc.name)
		})
	}
}

func TestGetActiveOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetActiveOrders(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrGetOrdersRequestIsNil, "GetActiveOrders must reject a nil request")
	_, err = e.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Options, Side: order.AnySide, Type: order.AnyType})
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetActiveOrders must reject an unsupported asset")
	perpetualRequest := &order.MultiOrderRequest{AssetType: asset.PerpetualContract, Side: order.AnySide, Type: order.AnyType}
	unconfigured := new(Exchange)
	unconfigured.SetDefaults()
	_, err = unconfigured.GetActiveOrders(t.Context(), perpetualRequest)
	require.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "GetActiveOrders must require an account address")
	testTimeWindow(t, (*Exchange).GetActiveOrders)
	testSingleAsset(t, func(ex *Exchange, ctx context.Context, a asset.Item) error {
		_, err := ex.GetActiveOrders(ctx, &order.MultiOrderRequest{AssetType: a, Side: order.AnySide, Type: order.AnyType})
		return err
	})
	// Serial: the cases assign the test's err, and parallel ones would run after the GetActiveOrders calls that follow
	for _, a := range []asset.Item{asset.Spot, asset.PerpetualContract} {
		t.Run(a.String()+" open orders failure", func(t *testing.T) {
			_, err = newUnavailableServerExchange(t).GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: a, Side: order.AnySide, Type: order.AnyType})
			require.ErrorIsf(t, err, request.ErrBadStatus, "GetActiveOrders must return a %s open orders failure", a)
		})
	}

	mixed := newTradingServerExchange(t, map[string]string{
		"frontendOpenOrders": `[{"coin":"MISSING","side":"B","limitPx":"1","sz":"1","origSz":"1","oid":7,"timestamp":1791275926947,"orderType":"Limit","tif":"Gtc"},{"coin":"BTC","side":"B","limitPx":"100","sz":"1","origSz":"2","oid":8,"timestamp":1791275926947,"orderType":"Limit","tif":"Gtc"}]`,
	}, nil)
	orders, err := mixed.GetActiveOrders(t.Context(), perpetualRequest)
	assert.ErrorIs(t, err, errCoinMappingNotFound, "GetActiveOrders should report an order without a market")
	require.Len(t, orders, 1, "GetActiveOrders must return the convertible orders")
	assert.Equal(t, "8", orders[0].OrderID, "GetActiveOrders should return the convertible order")

	t.Run("take profit limit orders", func(t *testing.T) {
		t.Parallel()
		ex := newTradingServerExchange(t, map[string]string{
			"frontendOpenOrders": `[{"coin":"BTC","side":"A","limitPx":"109","sz":"1","origSz":"1","oid":9,"timestamp":1791275926947,"triggerCondition":"Price above 110","isTrigger":true,"triggerPx":"110","reduceOnly":true,"orderType":"Take Profit Limit","tif":null},` +
				`{"coin":"BTC","side":"B","limitPx":"91","sz":"1","origSz":"1","oid":10,"timestamp":1791275926947,"triggerCondition":"Price below 90","isTrigger":true,"triggerPx":"90","reduceOnly":true,"orderType":"Take Profit Limit","tif":null}]`,
		}, nil)
		takeProfits, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.PerpetualContract, Side: order.AnySide, Type: order.TakeProfitLimit})
		require.NoError(t, err, "GetActiveOrders must not error when asked for take profit limit orders")
		require.Len(t, takeProfits, 2, "GetActiveOrders must return take profit limit orders by their type")
		assert.Equal(t, order.TakeProfitLimit, takeProfits[0].Type, "GetActiveOrders should return the order's type")
		sells, buys := takeProfits[:1], takeProfits[1:]
		for side, exp := range map[order.Side]order.FilteredOrders{order.AnySide: takeProfits, order.Ask: sells, order.Short: sells, order.Bid: buys, order.Long: buys} {
			t.Run(side.String()+" take profit orders", func(t *testing.T) {
				t.Parallel()
				listed, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.PerpetualContract, Side: side, Type: order.TakeProfit})
				require.NoError(t, err, "GetActiveOrders must not error when asked for take profit orders")
				assert.Equal(t, exp, listed, "GetActiveOrders should list the take profit limit orders of the side asked for")
			})
		}
	})

	frontendOrders := make([]string, maximumFrontendOpenOrders)
	basicOrders := make([]string, maximumFrontendOpenOrders+2)
	for i := range maximumFrontendOpenOrders + 1 {
		basicOrder := `{"coin":"BTC","side":"B","limitPx":"100","sz":"1","origSz":"1","oid":` + strconv.Itoa(i+1) + `,"timestamp":1791275926947`
		if i < maximumFrontendOpenOrders {
			frontendOrders[i] = basicOrder + `,"orderType":"Limit","tif":"Alo"}`
		}
		basicOrders[i] = basicOrder + `}`
	}
	basicOrders[maximumFrontendOpenOrders+1] = `{"coin":"MISSING","side":"B","oid":102,"timestamp":1791275926947}`
	capped := newTradingServerExchange(t, map[string]string{
		"frontendOpenOrders": `[` + strings.Join(frontendOrders, ",") + `]`,
		"openOrders":         `[` + strings.Join(basicOrders, ",") + `]`,
	}, nil)
	orders, err = capped.GetActiveOrders(t.Context(), perpetualRequest)
	assert.ErrorIs(t, err, errCoinMappingNotFound, "GetActiveOrders should report an older order without a market")
	require.Len(t, orders, maximumFrontendOpenOrders+1, "GetActiveOrders must add the orders beyond the frontendOpenOrders limit")
	placed := time.UnixMilli(1791275926947).UTC()
	exp := order.Detail{Price: 100, Amount: 1, RemainingAmount: 1, Exchange: capped.Name, OrderID: "1", Type: order.Limit, TimeInForce: order.PostOnly, Side: order.Buy, Status: order.Open, AssetType: asset.PerpetualContract, Date: placed, LastUpdated: placed, Pair: perpetualPair}
	assert.Equal(t, exp, orders[0], "GetActiveOrders should keep the frontend fields of the orders within the limit")
	exp = order.Detail{Price: 100, Amount: 1, RemainingAmount: 1, Exchange: capped.Name, OrderID: "101", Side: order.Buy, Status: order.Open, AssetType: asset.PerpetualContract, Date: placed, LastUpdated: placed, Pair: perpetualPair}
	assert.Equal(t, exp, orders[maximumFrontendOpenOrders], "GetActiveOrders should add an order beyond the limit without its order type or time in force")
	// The first listing holds all 101 orders here. Before the second one, order 101 fills in part, order 9 closes and others
	// can be placed and fill in part, which openOrders lists first, as the newest
	clientOrderID := func(id string) string { return testClientOrderID[:len(testClientOrderID)-len(id)] + id }
	partlyFilledRow := func(id string) string {
		return strings.NewReplacer(`"oid":1,`, `"oid":`+id+`,"cloid":"`+clientOrderID(id)+`",`, `"sz":"1"`, `"sz":"0.4"`).Replace(basicOrders[0])
	}
	earlier := strings.Join(frontendOrders, ",") + "," + strings.NewReplacer(`"sz":"0.4"`, `"sz":"1"`, "}", `,"orderType":"Limit","tif":"Alo"}`).Replace(partlyFilledRow("101"))
	later := append(slices.Delete(slices.Clone(basicOrders[:maximumFrontendOpenOrders]), 8, 9), partlyFilledRow("101"))
	for _, tc := range []struct {
		name   string
		asset  asset.Item
		market pairMapping
		placed []string
	}{
		{name: "orders that change before a shorter second listing", asset: asset.Spot, market: testSpotMapping},
		{name: "orders that change before a second listing as long", asset: asset.PerpetualContract, market: testPerpetualMapping, placed: []string{"102"}},
		{name: "orders that change before a longer second listing", asset: asset.PerpetualContract, market: testPerpetualMapping, placed: []string{"103", "102"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			open := order.Detail{Price: 100, Amount: 1, RemainingAmount: 1, Exchange: t.Name(), Side: order.Buy, Status: order.Open, AssetType: tc.asset, Date: placed, LastUpdated: placed, Pair: tc.market.pair}
			partlyFilled := open
			partlyFilled.ExecutedAmount, partlyFilled.RemainingAmount, partlyFilled.Status = 0.6, 0.4, order.PartiallyFilled
			var opened []string
			var expected order.FilteredOrders
			for _, id := range tc.placed {
				opened = append(opened, partlyFilledRow(id))
				partlyFilled.OrderID, partlyFilled.ClientOrderID = id, clientOrderID(id)
				expected = append(expected, partlyFilled)
			}
			open.Type, open.TimeInForce = order.Limit, order.PostOnly
			for i := range maximumFrontendOpenOrders {
				open.OrderID = strconv.Itoa(i + 1)
				expected = append(expected, open)
			}
			expected = slices.Delete(expected, len(opened)+8, len(opened)+9)
			partlyFilled.OrderID, partlyFilled.ClientOrderID, partlyFilled.Type, partlyFilled.TimeInForce = "101", clientOrderID("101"), order.Limit, order.PostOnly
			expected = append(expected, partlyFilled)
			ofMarket := strings.NewReplacer("BTC", tc.market.coin)
			listed, err := newTradingServerExchange(t, map[string]string{
				"frontendOpenOrders:": ofMarket.Replace(`[` + earlier + `]`),
				"openOrders:":         ofMarket.Replace(`[` + strings.Join(append(opened, later...), ",") + `]`),
			}, nil).GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: tc.asset, Side: order.AnySide, Type: order.AnyType})
			require.NoError(t, err, "GetActiveOrders must not error for orders that change between the two listings")
			assert.Equal(t, expected, listed, "GetActiveOrders should return only the orders still open, with their sizes from the second listing")
		})
	}
	t.Run("orders that all close between the two listings", func(t *testing.T) {
		t.Parallel()
		ex := newTradingServerExchange(t, map[string]string{"frontendOpenOrders": `[` + strings.Join(frontendOrders, ",") + `]`, "openOrders": `[]`}, nil)
		listed, err := ex.GetActiveOrders(t.Context(), perpetualRequest)
		require.NoError(t, err, "GetActiveOrders must not error when every order closes between the two listings")
		assert.Empty(t, listed, "GetActiveOrders should leave out the orders that the second listing lacks")
	})
	reduceOnly := newTradingServerExchange(t, map[string]string{
		"frontendOpenOrders": `[` + strings.Join(frontendOrders, ",") + `]`,
		"openOrders":         `[` + strings.Join(basicOrders[:maximumFrontendOpenOrders], ",") + `,{"coin":"BTC","side":"A","limitPx":"100","sz":"1","origSz":"1","oid":104,"timestamp":1791275926947,"reduceOnly":true}]`,
	}, nil)
	orders, err = reduceOnly.GetActiveOrders(t.Context(), perpetualRequest)
	require.NoError(t, err, "GetActiveOrders must not error for a reduce-only order beyond the limit")
	require.Len(t, orders, maximumFrontendOpenOrders+1, "GetActiveOrders must add the reduce-only order beyond the frontendOpenOrders limit")
	exp = order.Detail{ReduceOnly: true, Price: 100, Amount: 1, RemainingAmount: 1, Exchange: reduceOnly.Name, OrderID: "104", Side: order.Sell, Status: order.Open, AssetType: asset.PerpetualContract, Date: placed, LastUpdated: placed, Pair: perpetualPair}
	assert.Equal(t, exp, orders[maximumFrontendOpenOrders], "GetActiveOrders should keep the reduce-only flag openOrders sends")
	for _, a := range []asset.Item{asset.Spot, asset.PerpetualContract} {
		t.Run(a.String()+" fallback asset filtering", func(t *testing.T) {
			t.Parallel()
			filtered, requests := newCountingServerExchange(t, map[string]string{
				"frontendOpenOrders": `[` + strings.Join(frontendOrders, ",") + `]`,
				"openOrders":         `[` + strings.Join(basicOrders[:maximumFrontendOpenOrders+1], ",") + `,{"coin":"@107","side":"A","limitPx":"95.5","sz":"1.5","origSz":"1.5","oid":103,"timestamp":1791275926947}]`,
			})
			filtered.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
			filtered.setPairMappings(asset.Spot, []pairMapping{testSpotMapping})
			filteredOrders, filterErr := filtered.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: a, Side: order.AnySide, Type: order.AnyType})
			require.NoError(t, filterErr, "GetActiveOrders must filter fallback orders by asset")
			expected := order.FilteredOrders{{Price: 95.5, Amount: 1.5, RemainingAmount: 1.5, Exchange: filtered.Name, OrderID: "103", Side: order.Sell, Status: order.Open, AssetType: asset.Spot, Date: placed, LastUpdated: placed, Pair: spotPair}}
			expectedRequests := map[string]int{"frontendOpenOrders:": 1, "openOrders:": 1}
			if a == asset.PerpetualContract {
				expected = make(order.FilteredOrders, maximumFrontendOpenOrders+1)
				for i := range expected {
					expected[i] = order.Detail{Price: 100, Amount: 1, RemainingAmount: 1, Exchange: filtered.Name, OrderID: strconv.Itoa(i + 1), Side: order.Buy, Status: order.Open, AssetType: asset.PerpetualContract, Date: placed, LastUpdated: placed, Pair: perpetualPair}
					if i < maximumFrontendOpenOrders {
						expected[i].Type = order.Limit
						expected[i].TimeInForce = order.PostOnly
					}
				}
				expectedRequests["perpDexs:"] = 1
			}
			assert.Equal(t, expected, filteredOrders, "GetActiveOrders should retain only orders of the requested asset")
			assert.Equal(t, expectedRequests, requests(), "GetActiveOrders should fetch fallback orders once without extra metadata requests")
		})
	}
	unavailable := newTradingServerExchange(t, map[string]string{"frontendOpenOrders": `[` + strings.Join(frontendOrders, ",") + `]`, "openOrders": `{`}, nil)
	orders, err = unavailable.GetActiveOrders(t.Context(), perpetualRequest)
	assert.Error(t, err, "GetActiveOrders should return an openOrders failure")
	require.Len(t, orders, maximumFrontendOpenOrders, "GetActiveOrders must still return the frontendOpenOrders listing beside an openOrders failure")
	assert.Equal(t, order.Limit, orders[0].Type, "GetActiveOrders should keep an order's type beside an openOrders failure")
	assert.Equal(t, order.PostOnly, orders[0].TimeInForce, "GetActiveOrders should keep an order's time in force beside an openOrders failure")
	t.Run("one order fewer than the limit", func(t *testing.T) {
		t.Parallel()
		ex := newTradingServerExchange(t, map[string]string{"frontendOpenOrders": `[` + strings.Join(frontendOrders[1:], ",") + `]`}, nil)
		listed, err := ex.GetActiveOrders(t.Context(), perpetualRequest)
		require.NoError(t, err, "GetActiveOrders must not error below the limit, where it does not read openOrders")
		assert.Len(t, listed, maximumFrontendOpenOrders-1, "GetActiveOrders should return as many orders as are listed")
	})
	failedDEX := newTradingServerExchange(t, map[string]string{"frontendOpenOrders": `[` + frontendOrders[0] + `]`, "frontendOpenOrders:xyz": `{`}, nil)
	orders, err = failedDEX.GetActiveOrders(t.Context(), perpetualRequest)
	assert.Error(t, err, "GetActiveOrders should report a DEX whose open orders cannot be read")
	require.Len(t, orders, 1, "GetActiveOrders must return the other DEXs' orders beside a failed listing")
	assert.Equal(t, "1", orders[0].OrderID, "GetActiveOrders should return the readable DEX's order")

	// Serial: parallel cases would run after the GetActiveOrders calls that follow
	for _, tc := range []struct {
		name  string
		pairs currency.Pairs
		exp   map[string]int
	}{
		{name: "no pairs", exp: map[string]int{"perpDexs:": 1, "frontendOpenOrders:": 1, "frontendOpenOrders:xyz": 1, "frontendOpenOrders:flx": 1}},
		{name: "a first DEX pair", pairs: currency.Pairs{perpetualPair}, exp: map[string]int{"frontendOpenOrders:": 1}},
		{name: "pairs of two DEXs", pairs: currency.Pairs{testBuilderPair, perpetualPair, testBuilderPair}, exp: map[string]int{"frontendOpenOrders:": 1, "frontendOpenOrders:xyz": 1}},
		{name: "an uncached pair", pairs: currency.Pairs{perpetualPair, currency.NewPair(currency.SOL, currency.USDC)}, exp: map[string]int{"perpDexs:": 1, "frontendOpenOrders:": 1, "frontendOpenOrders:xyz": 1, "frontendOpenOrders:flx": 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex, requests := newCountingServerExchange(t, map[string]string{"perpDexs": `[null,{"name":"xyz"},{"name":"flx"}]`, "frontendOpenOrders": `[]`})
			ex.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping, testBuilderMapping})
			_, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.PerpetualContract, Pairs: tc.pairs, Side: order.AnySide, Type: order.AnyType})
			require.NoErrorf(t, err, "GetActiveOrders must not error for %s", tc.name)
			assert.Equalf(t, tc.exp, requests(), "GetActiveOrders should request only the open orders of the DEXs it needs for %s", tc.name)
		})
	}

	// HIP-4 outcome orders, in the shape of live outcome orders, are skipped before any market lookup
	const outcomeOrders = `{"coin":"#90700","side":"A","limitPx":"0.26401","sz":"130.0","origSz":"130.0","oid":211,"timestamp":1791275926947,"orderType":"Limit","tif":"Alo"},` +
		`{"coin":"#90411","side":"B","limitPx":"0.65336","sz":"459.0","origSz":"459.0","oid":212,"timestamp":1791275926947,"orderType":"Limit","tif":"Alo"}`
	basicOutcomeOrders := strings.ReplaceAll(outcomeOrders, `,"orderType":"Limit","tif":"Alo"`, "")
	outcomes, requests := newCountingServerExchange(t, map[string]string{
		"frontendOpenOrders": `[` + outcomeOrders + `,{"coin":"BTC","side":"B","limitPx":"100","sz":"1","origSz":"1","oid":213,"timestamp":1791275926947,"orderType":"Limit","tif":"Gtc"}]`,
	})
	outcomes.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
	orders, err = outcomes.GetActiveOrders(t.Context(), perpetualRequest)
	require.NoError(t, err, "GetActiveOrders must skip HIP-4 outcome orders")
	require.Len(t, orders, 1, "GetActiveOrders must return only the supported order")
	assert.Equal(t, "213", orders[0].OrderID, "GetActiveOrders should return the supported order")
	assert.Equal(t, map[string]int{"perpDexs:": 1, "frontendOpenOrders:": 1}, requests(), "GetActiveOrders should not look up the markets of HIP-4 outcome orders")
	cappedOutcomes := newTradingServerExchange(t, map[string]string{
		"frontendOpenOrders": `[` + strings.Join(frontendOrders, ",") + `]`,
		"openOrders":         `[` + strings.Join(basicOrders[:maximumFrontendOpenOrders], ",") + `,` + basicOutcomeOrders + `]`,
	}, nil)
	orders, err = cappedOutcomes.GetActiveOrders(t.Context(), perpetualRequest)
	require.NoError(t, err, "GetActiveOrders must skip HIP-4 outcome orders beyond the frontendOpenOrders limit")
	assert.Len(t, orders, maximumFrontendOpenOrders, "GetActiveOrders should add no HIP-4 outcome order beyond the frontendOpenOrders limit")
	t.Run("outcome orders among the first 100", func(t *testing.T) {
		t.Parallel()
		ex := newTradingServerExchange(t, map[string]string{
			"frontendOpenOrders": `[` + outcomeOrders + `,` + strings.Join(frontendOrders[2:], ",") + `]`,
			"openOrders":         `[` + basicOutcomeOrders + `,` + strings.Join(basicOrders[2:maximumFrontendOpenOrders+1], ",") + `]`,
		}, nil)
		listed, err := ex.GetActiveOrders(t.Context(), perpetualRequest)
		require.NoError(t, err, "GetActiveOrders must not error for outcome orders among the first 100")
		require.Len(t, listed, maximumFrontendOpenOrders-1, "GetActiveOrders must count outcome orders towards the limit past which it reads openOrders")
		assert.Equal(t, "101", listed[len(listed)-1].OrderID, "GetActiveOrders should return the order that only openOrders has")
	})

	// Position TP/SL orders are listed without a size, as live, so they take the size of the position they close, read
	// once per DEX and only when such an order is listed
	const positionOrder = `{"coin":"BTC","side":"B","limitPx":"99000.0","sz":"0.0","origSz":"0.0","oid":14,"timestamp":1791275926947,"triggerCondition":"Price above 90000","isTrigger":true,"triggerPx":"90000.0","isPositionTpsl":true,"reduceOnly":true,"orderType":"Stop Market","tif":null}`
	const btcShortPositions = `{"assetPositions":[{"type":"oneWay","position":{"coin":"ETH","szi":"3"}},{"type":"oneWay","position":{"coin":"BTC","szi":"-0.25"}}]}`
	sized, requests := newCountingServerExchange(t, map[string]string{
		"perpDexs":               `[null,{"name":"xyz"}]`,
		"frontendOpenOrders:":    `[` + positionOrder + `,` + strings.Replace(positionOrder, `"oid":14`, `"oid":15`, 1) + `]`,
		"frontendOpenOrders:xyz": `[{"coin":"xyz:XYZ100","side":"A","limitPx":"27000.0","sz":"0.0","origSz":"0.0","oid":16,"timestamp":1791275926947,"isTrigger":true,"triggerPx":"30000.0","isPositionTpsl":true,"reduceOnly":true,"orderType":"Take Profit Market","tif":null}]`,
		"clearinghouseState:":    btcShortPositions,
		"clearinghouseState:xyz": `{"assetPositions":[]}`,
	})
	sized.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping, testBuilderMapping})
	orders, err = sized.GetActiveOrders(t.Context(), perpetualRequest)
	require.NoError(t, err, "GetActiveOrders must not error for position TP/SL orders")
	positionTPSL := order.Detail{TimeInForce: order.GoodTillCancel, ReduceOnly: true, Price: 99000, Amount: 0.25, TriggerPrice: 90000, RemainingAmount: 0.25, Exchange: sized.Name, OrderID: "14", Type: order.StopMarket, Side: order.Buy, Status: order.Open, AssetType: asset.PerpetualContract, Date: placed, LastUpdated: placed, Pair: perpetualPair}
	secondPositionTPSL := positionTPSL
	secondPositionTPSL.OrderID = "15"
	closedPositionTPSL := order.Detail{TimeInForce: order.GoodTillCancel, ReduceOnly: true, Price: 27000, TriggerPrice: 30000, Exchange: sized.Name, OrderID: "16", Type: order.TakeProfitMarket, Side: order.Sell, Status: order.Open, AssetType: asset.PerpetualContract, Date: placed, LastUpdated: placed, Pair: testBuilderPair}
	assert.Equal(t, order.FilteredOrders{positionTPSL, secondPositionTPSL, closedPositionTPSL}, orders, "GetActiveOrders should size position TP/SL orders from their positions, leaving one whose position has closed unsized")
	expRequests := map[string]int{"perpDexs:": 1, "frontendOpenOrders:": 1, "frontendOpenOrders:xyz": 1, "clearinghouseState:": 1, "clearinghouseState:xyz": 1}
	assert.Equal(t, expRequests, requests(), "GetActiveOrders should read each DEX's positions once")
	_, err = sized.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
	require.NoError(t, err, "GetActiveOrders must not error for spot beside position TP/SL orders")
	expRequests["frontendOpenOrders:"]++
	assert.Equal(t, expRequests, requests(), "GetActiveOrders should not read positions for spot orders")
	t.Run("a triggered position take profit limit order", func(t *testing.T) {
		t.Parallel()
		ex := newTradingServerExchange(t, map[string]string{
			"frontendOpenOrders": `[{"coin":"BTC","side":"B","limitPx":"90000.0","sz":"0.1","origSz":"0.2","oid":14,"timestamp":1791275926947,"triggerCondition":"Triggered","isTrigger":false,"triggerPx":"0.0","isPositionTpsl":true,"reduceOnly":true,"orderType":"Take Profit Limit","tif":"Gtc"}]`,
			"clearinghouseState": btcShortPositions,
		}, nil)
		active, err := ex.GetActiveOrders(t.Context(), perpetualRequest)
		require.NoError(t, err, "GetActiveOrders must not error for a triggered position order")
		require.Len(t, active, 1, "GetActiveOrders must return the triggered position order")
		assert.Equal(t, 0.2, active[0].Amount, "GetActiveOrders should keep the size of a position order that has its own")
		assert.Equal(t, 0.1, active[0].RemainingAmount, "GetActiveOrders should keep the remaining size of a position order that has its own")
	})
	for _, tc := range []struct {
		name      string
		responses map[string]string
		exp       float64
	}{
		{name: "a position order between orders of other coins", responses: map[string]string{
			"frontendOpenOrders": `[` + outcomeOrders + `,` + positionOrder + `,{"coin":"@107","side":"B","limitPx":"95.5","sz":"1.5","origSz":"1.5","oid":17,"timestamp":1791275926947,"orderType":"Limit","tif":"Gtc"}]`,
			"clearinghouseState": btcShortPositions,
		}, exp: 0.25},
		{name: "a builder DEX's position order", responses: map[string]string{
			"frontendOpenOrders":     `[]`,
			"frontendOpenOrders:xyz": `[` + strings.Replace(positionOrder, "BTC", "xyz:XYZ100", 1) + `]`,
			"clearinghouseState:xyz": `{"assetPositions":[{"type":"oneWay","position":{"coin":"xyz:XYZ100","szi":"-0.25"}}]}`,
		}, exp: 0.25},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			active, err := newTradingServerExchange(t, tc.responses, nil).GetActiveOrders(t.Context(), perpetualRequest)
			require.NoErrorf(t, err, "GetActiveOrders must not error for %s", tc.name)
			require.Lenf(t, active, 1, "GetActiveOrders must return %s alone", tc.name)
			assert.Equalf(t, tc.exp, active[0].Amount, "GetActiveOrders should size %s from its own coin's position", tc.name)
		})
	}
	const unsizedOrder = `{"coin":"BTC","side":"B","limitPx":"99000.0","sz":"0.0","origSz":"0.0","oid":117,"timestamp":1791275926947,"reduceOnly":true}`
	cappedPosition := newTradingServerExchange(t, map[string]string{
		"frontendOpenOrders": `[` + strings.Join(frontendOrders, ",") + `]`,
		"openOrders":         `[` + strings.Join(basicOrders[:maximumFrontendOpenOrders], ",") + `,` + unsizedOrder + `]`,
		"clearinghouseState": btcShortPositions,
	}, nil)
	orders, err = cappedPosition.GetActiveOrders(t.Context(), perpetualRequest)
	require.NoError(t, err, "GetActiveOrders must not error for a position TP/SL order beyond the frontendOpenOrders limit")
	require.Len(t, orders, maximumFrontendOpenOrders+1, "GetActiveOrders must add the position TP/SL order beyond the frontendOpenOrders limit")
	exp = order.Detail{ReduceOnly: true, Price: 99000, Amount: 0.25, RemainingAmount: 0.25, Exchange: cappedPosition.Name, OrderID: "117", Side: order.Buy, Status: order.Open, AssetType: asset.PerpetualContract, Date: placed, LastUpdated: placed, Pair: perpetualPair}
	assert.Equal(t, exp, orders[maximumFrontendOpenOrders], "GetActiveOrders should size an openOrders order without a size from its position")
	t.Run("position orders in both listings beside one only openOrders has", func(t *testing.T) {
		t.Parallel()
		// Order 118 triggers and fills in part between the two listings, and only the first says that it is reduce-only
		ex := newTradingServerExchange(t, map[string]string{
			"frontendOpenOrders": `[` + strings.NewReplacer("99000", "90000", `"oid":14`, `"oid":118`, "above", "below", "Stop Market", "Take Profit Limit").Replace(positionOrder) + `,` + strings.Replace(positionOrder, `"oid":14`, `"oid":116`, 1) + `,` + strings.Join(frontendOrders[2:], ",") + `]`,
			"openOrders": `[{"coin":"BTC","side":"B","limitPx":"90000.0","sz":"0.1","origSz":"0.2","oid":118,"timestamp":1791275926948},` + unsizedOrder + `,` +
				strings.Replace(unsizedOrder, `"oid":117`, `"oid":116`, 1) + `,` + strings.Join(basicOrders[:maximumFrontendOpenOrders], ",") + `]`,
			"clearinghouseState": btcShortPositions,
		}, nil)
		listed, err := ex.GetActiveOrders(t.Context(), perpetualRequest)
		require.NoError(t, err, "GetActiveOrders must not error for position TP/SL orders in both listings")
		require.Len(t, listed, maximumFrontendOpenOrders+3, "GetActiveOrders must return every position TP/SL order")
		inBoth, onlyBasic := positionTPSL, exp
		inBoth.OrderID, inBoth.Exchange, onlyBasic.Exchange = "116", ex.Name, ex.Name
		triggered := inBoth
		triggered.OrderID, triggered.Type, triggered.Status, triggered.Date, triggered.LastUpdated = "118", order.TakeProfitLimit, order.PartiallyFilled, placed.Add(time.Millisecond), placed.Add(time.Millisecond)
		triggered.Price, triggered.Amount, triggered.ExecutedAmount, triggered.RemainingAmount = 90000, 0.2, 0.1, 0.1
		assert.Equal(t, order.FilteredOrders{triggered, onlyBasic, inBoth}, listed[:3], "GetActiveOrders should size the triggered order from openOrders and the others from their position, and give those in both listings the type, trigger price and reduce-only flag that frontendOpenOrders has")
	})
	orders, err = newTradingServerExchange(t, map[string]string{"frontendOpenOrders": `[` + positionOrder + `]`}, nil).GetActiveOrders(t.Context(), perpetualRequest)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetActiveOrders should return a positions failure")
	assert.ErrorIs(t, err, errPositionSizesUnread, "GetActiveOrders should report a positions failure as such")
	require.Len(t, orders, 1, "GetActiveOrders must still return a position TP/SL order whose position cannot be read")
	assert.Zero(t, orders[0].Amount, "GetActiveOrders should leave a position TP/SL order unsized when its position cannot be read")
	for unread, first := range map[string]map[string]string{
		"open orders":           {"frontendOpenOrders:": `{`},
		"orders past the limit": {"frontendOpenOrders:": `[` + strings.Join(frontendOrders, ",") + `]`, "openOrders:": `{`},
		"positions":             {"frontendOpenOrders:": `[` + positionOrder + `]`},
	} {
		t.Run("a DEX past the limit after one whose "+unread+" cannot be read", func(t *testing.T) {
			t.Parallel()
			responses := maps.Clone(first)
			responses["frontendOpenOrders:xyz"] = `[` + strings.ReplaceAll(strings.Join(frontendOrders, ","), "BTC", testBuilderMapping.coin) + `]`
			responses["openOrders:xyz"] = `[` + basicOutcomeOrders + `,` + basicOrders[maximumFrontendOpenOrders+1] + `,` + strings.Replace(basicOrders[maximumFrontendOpenOrders], "BTC", testBuilderMapping.coin, 1) + `]`
			active, err := newTradingServerExchange(t, responses, nil).GetActiveOrders(t.Context(), perpetualRequest)
			assert.ErrorIs(t, err, errCoinMappingNotFound, "GetActiveOrders should report an order past the limit without a market")
			require.NotEmpty(t, active, "GetActiveOrders must return the later DEX's orders")
			assert.Equal(t, "101", active[len(active)-1].OrderID, "GetActiveOrders should return the later DEX's last order past the limit")
		})
	}

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	orders, err = e.GetActiveOrders(t.Context(), perpetualRequest)
	require.NoError(t, err, "GetActiveOrders must not error for perpetuals")
	spotOrders, err := e.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
	require.NoError(t, err, "GetActiveOrders must not error for spot")
	if !mockTests || e.HTTPRecording {
		return
	}
	expOrders := order.FilteredOrders{
		{TimeInForce: order.GoodTillCancel, Price: 85000, Amount: 0.002, ExecutedAmount: 0.001, RemainingAmount: 0.001, Exchange: e.Name, OrderID: strconv.FormatUint(testOrderID, 10), ClientOrderID: testClientOrderID, Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled, AssetType: asset.PerpetualContract, Date: placed, LastUpdated: placed, Pair: perpetualPair},
		{TimeInForce: order.GoodTillCancel, ReduceOnly: true, Price: 99000, Amount: 0.01, TriggerPrice: 90000, RemainingAmount: 0.01, Exchange: e.Name, OrderID: "566563303543", Type: order.StopMarket, Side: order.Buy, Status: order.Open, AssetType: asset.PerpetualContract, Date: placed, LastUpdated: placed, Pair: perpetualPair},
		{TimeInForce: order.GoodTillCancel, ReduceOnly: true, Price: 27000, Amount: 0.05, TriggerPrice: 30000, RemainingAmount: 0.05, Exchange: e.Name, OrderID: "566563303539", Type: order.StopMarket, Side: order.Sell, Status: order.Open, AssetType: asset.PerpetualContract, Date: placed, LastUpdated: placed, Pair: testBuilderPair},
	}
	assert.Equal(t, expOrders, orders, "GetActiveOrders should convert every DEX's perpetual orders, sizing the position TP/SL from its position and skipping the outcome order")
	expOrders = order.FilteredOrders{
		{TimeInForce: order.PostOnly, Price: 95.5, Amount: 1.5, RemainingAmount: 1.5, Exchange: e.Name, OrderID: "566563303538", Type: order.Limit, Side: order.Sell, Status: order.Open, AssetType: asset.Spot, Date: placed, LastUpdated: placed, Pair: spotPair},
	}
	assert.Equal(t, expOrders, spotOrders, "GetActiveOrders should convert the spot orders")
}

func TestGetOrderInfoExecution(t *testing.T) {
	t.Parallel()
	// orderStatus reports no execution price, cost or fee, so a finished order that executed something takes them from the
	// account's fills between its placement and its final status
	const placedAt, finishedAt = 1791275926000, 1791275926500
	status := func(state, remaining string) string {
		return `{"status":"order","order":{"order":{"coin":"BTC","side":"B","limitPx":"89924.0","sz":"` + remaining + `","origSz":"0.5","oid":21,"timestamp":1791275926000,"orderType":"Market","tif":"FrontendMarket"},"status":"` + state + `","statusTimestamp":1791275926500}}`
	}
	fill := func(orderID, tradeID uint64, price, size, fee, feeToken string, at int64) string {
		return `{"coin":"BTC","px":"` + price + `","sz":"` + size + `","side":"B","time":` + strconv.FormatInt(at, 10) + `,"oid":` + strconv.FormatUint(orderID, 10) + `,"crossed":true,"fee":"` + fee + `","tid":` + strconv.FormatUint(tradeID, 10) + `,"feeToken":"` + feeToken + `"}`
	}
	first, second := fill(21, 1, "80000", "0.25", "8", "USDC", placedAt+100), fill(21, 2, "84000", "0.25", "8.5", "USDC", placedAt+400)
	other := fill(99, 3, "1", "1", "1", "USDC", placedAt+200)
	// The markets of the orders captured live in testdata/order_execution.json
	ethPair, fartcoinPair, hypePair := currency.NewPair(currency.ETH, currency.USDC), currency.NewPair(currency.NewCode("FARTCOIN"), currency.USDC), currency.NewPair(currency.HYPE, currency.USDC)
	capturedMappings := []pairMapping{
		{pair: ethPair, coin: "ETH", assetID: 1, sizeDecimals: 4, maxLeverage: 25},
		{pair: fartcoinPair, coin: "FARTCOIN", assetID: 165, sizeDecimals: 1, maxLeverage: 10},
		{pair: hypePair, coin: "HYPE", assetID: 159, sizeDecimals: 2, maxLeverage: 10},
	}
	newExecutionServer := func(t *testing.T, orderStatus string, pages map[uint64]string) (*Exchange, func() []InfoRequest) {
		t.Helper()
		var mu sync.Mutex
		var fillRequests []InfoRequest
		ex := newInfoAnswerExchange(t, func(body *InfoRequest) string {
			response := orderStatus
			switch body.Type {
			case "userFillsByTime":
				mu.Lock()
				fillRequests = append(fillRequests, *body)
				requests := len(fillRequests)
				mu.Unlock()
				// Capped, so a pager that stops advancing fails rather than requesting the same page until go test's timeout
				if requests > 5 {
					assert.Fail(t, "GetOrderInfo should not request more than five pages of fills")
					return ""
				}
				var ok bool
				if response, ok = pages[body.StartTime]; !ok {
					return ""
				}
			case "frontendOpenOrders":
				response = listedOpenOrder(orderStatus)
			case "orderStatus":
			default:
				return ""
			}
			return response
		})
		ex.Name = t.Name()
		sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testAccountAddress, Secret: testPrivateKey})
		ex.setPairMappings(asset.PerpetualContract, append([]pairMapping{testPerpetualMapping, testBuilderMapping}, capturedMappings...))
		ex.setPairMappings(asset.Spot, []pairMapping{testSpotMapping})
		return ex, func() []InfoRequest {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(fillRequests)
		}
	}

	ex, fillRequests := newExecutionServer(t, status("filled", "0.0"), map[uint64]string{placedAt: `[` + first + `,` + other + `,` + first + `,` + second + `]`})
	result, err := ex.GetOrderInfo(t.Context(), "21", perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetOrderInfo must not error for a filled order")
	assert.Equal(t, 41000.0, result.Cost, "GetOrderInfo should add up the cost of the order's own fills, once each")
	assert.Equal(t, 82000.0, result.AverageExecutedPrice, "GetOrderInfo should report the order's average execution price")
	assert.Equal(t, 16.5, result.Fee, "GetOrderInfo should add up the fees of the order's fills")
	assert.Equal(t, currency.USDC, result.FeeAsset, "GetOrderInfo should report the fee token of the order's fills")
	assert.Equal(t, []InfoRequest{{Type: "userFillsByTime", User: testAccountAddress, StartTime: placedAt, EndTime: finishedAt}}, fillRequests(), "GetOrderInfo should read the fills between the order's placement and its final status")

	ex, _ = newExecutionServer(t, status("filled", "0.0"), map[uint64]string{placedAt: `[` + first + `,` + strings.Replace(second, `"feeToken":"USDC"`, `"feeToken":"HYPE"`, 1) + `]`})
	result, err = ex.GetOrderInfo(t.Context(), "21", perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetOrderInfo must not error for fills paying fees in different tokens")
	assert.Equal(t, 82000.0, result.AverageExecutedPrice, "GetOrderInfo should report the average price of fills paying fees in different tokens")
	assert.Zero(t, result.Fee, "GetOrderInfo should leave the fee unset when the fills paid it in different tokens")
	assert.True(t, result.FeeAsset.IsEmpty(), "GetOrderInfo should leave the fee token unset when the fills paid fees in different tokens")

	// A page short of the maximum holds every fill left in the range, so an empty page after it must not be read
	ex, _ = newExecutionServer(t, status("filled", "0.0"), map[uint64]string{placedAt: `[` + first + `]`, placedAt + 100: `[]`})
	result, err = ex.GetOrderInfo(t.Context(), "21", perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetOrderInfo must not error when the fills fall short of the executed size")
	assert.Zero(t, result.Cost, "GetOrderInfo should leave the cost unset when the fills fall short of the executed size")
	assert.Zero(t, result.AverageExecutedPrice, "GetOrderInfo should leave the average price unset when the fills fall short of the executed size")
	assert.Zero(t, result.Fee, "GetOrderInfo should leave the fee unset when the fills fall short of the executed size")

	// Sizes are summed in floating point, where 0.10001 and 0.20003 do not add up to exactly 0.30004, and a resting
	// order's maker fill, at its limit price, earns a rebate
	limitStatus := func(size, limitPrice string) string {
		return strings.NewReplacer(`"origSz":"0.5"`, `"origSz":"`+size+`"`, `"limitPx":"89924.0"`, `"limitPx":"`+limitPrice+`"`, `"orderType":"Market","tif":"FrontendMarket"`, `"orderType":"Limit","tif":"Gtc"`).Replace(status("filled", "0.0"))
	}
	maker := func(tradeID uint64, price, size string) string {
		return strings.Replace(fill(21, tradeID, price, size, "-0.05", "USDC", placedAt+400), `"crossed":true`, `"crossed":false`, 1)
	}
	ex, _ = newExecutionServer(t, limitStatus("0.30004", "84001.0"), map[uint64]string{placedAt: `[` + fill(21, 4, "80001", "0.10001", "8.000123", "USDC", placedAt+100) + `,` + maker(5, "84001", "0.20003") + `]`})
	result, err = ex.GetOrderInfo(t.Context(), "21", perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetOrderInfo must not error for fills whose sizes do not sum exactly")
	assert.InDelta(t, 24803.62004, result.Cost, 1e-6, "GetOrderInfo should add up the cost of fills whose sizes sum to the executed size within half a size step")
	assert.InDelta(t, 24803.62004/0.30004, result.AverageExecutedPrice, 1e-6, "GetOrderInfo should divide the fills' cost by their size")
	assert.InDelta(t, 7.950123, result.Fee, 1e-9, "GetOrderInfo should net a maker rebate against the fees")
	ex, _ = newExecutionServer(t, limitStatus("0.25", "80000.0"), map[uint64]string{placedAt: `[` + maker(6, "80000", "0.25") + `]`})
	result, err = ex.GetOrderInfo(t.Context(), "21", perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetOrderInfo must not error for an order filled as a maker")
	assert.InDelta(t, -0.05, result.Fee, 1e-9, "GetOrderInfo should report fees that net to a rebate")

	// This market order is not reduce-only, so fills a size step short of its executed size are not all of its fills
	ex, _ = newExecutionServer(t, status("filled", "0.0"), map[uint64]string{placedAt: `[` + first + `,` + strings.Replace(second, `"sz":"0.25"`, `"sz":"0.24999"`, 1) + `]`})
	result, err = ex.GetOrderInfo(t.Context(), "21", perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetOrderInfo must not error for fills a size step short of the executed size")
	assert.Zero(t, result.Cost, "GetOrderInfo should leave the cost unset when the fills are a size step short of the executed size")

	// A full page continues from its last fill's time, and the fills repeated there are dropped by trade ID
	page := make([]string, 0, maximumUserFillsCount)
	for i := range 1999 {
		page = append(page, fill(99, uint64(1000+i), "1", "1", "1", "USDC", placedAt+50))
	}
	page = append(page, first)
	stuckAtEnd := make([]string, 0, maximumUserFillsCount)
	for i := range maximumUserFillsCount - 2 {
		stuckAtEnd = append(stuckAtEnd, fill(99, uint64(9000+i), "1", "1", "1", "USDC", placedAt))
	}
	stuckAtEnd = append(stuckAtEnd, strings.Replace(first, `"time":`+strconv.FormatInt(placedAt+100, 10), `"time":`+strconv.FormatInt(placedAt, 10), 1), strings.Replace(second, `"time":`+strconv.FormatInt(placedAt+400, 10), `"time":`+strconv.FormatInt(placedAt, 10), 1))
	ex, fillRequests = newExecutionServer(t, status("filled", "0.0"), map[uint64]string{placedAt: `[` + strings.Join(page, ",") + `]`, placedAt + 100: `[` + first + `,` + second + `]`})
	result, err = ex.GetOrderInfo(t.Context(), "21", perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetOrderInfo must not error for fills over two pages")
	assert.Equal(t, 41000.0, result.Cost, "GetOrderInfo should add up the order's fills across pages, once each")
	assert.Len(t, fillRequests(), 2, "GetOrderInfo should read the next page from the last fill of a full one")

	// A full page ending at the order's final status is read on from that time, where more of its fills can follow
	t.Run("full page ending at the final status", func(t *testing.T) {
		t.Parallel()
		endPage := make([]string, 0, maximumUserFillsCount)
		endPage = append(endPage, first)
		for i := range maximumUserFillsCount - 1 {
			endPage = append(endPage, fill(99, uint64(20000+i), "1", "1", "1", "USDC", finishedAt))
		}
		secondAtEnd := strings.Replace(second, `"time":`+strconv.FormatInt(placedAt+400, 10), `"time":`+strconv.FormatInt(finishedAt, 10), 1)
		paged, pagedRequests := newExecutionServer(t, status("filled", "0.0"), map[uint64]string{placedAt: `[` + strings.Join(endPage, ",") + `]`, finishedAt: `[` + endPage[len(endPage)-1] + `,` + secondAtEnd + `]`})
		got, err := paged.GetOrderInfo(t.Context(), "21", perpetualPair, asset.PerpetualContract)
		require.NoError(t, err, "GetOrderInfo must not error for a full page ending at the order's final status")
		assert.Equal(t, 82000.0, got.AverageExecutedPrice, "GetOrderInfo should add the fills on the page after one ending at the order's final status")
		assert.Len(t, pagedRequests(), 2, "GetOrderInfo should read on from a full page ending at the order's final status")
	})

	// A full page sharing a later read's cursor time is read on from a millisecond after it, as on the first read
	t.Run("full page stuck at a later cursor", func(t *testing.T) {
		t.Parallel()
		atCursor := make([]string, 0, maximumUserFillsCount)
		atCursor = append(atCursor, first)
		for i := range maximumUserFillsCount - 1 {
			atCursor = append(atCursor, fill(99, uint64(30000+i), "1", "1", "1", "USDC", placedAt+100))
		}
		again, againRequests := newExecutionServer(t, status("filled", "0.0"), map[uint64]string{placedAt: `[` + strings.Join(page, ",") + `]`, placedAt + 100: `[` + strings.Join(atCursor, ",") + `]`, placedAt + 101: `[` + second + `]`})
		got, err := again.GetOrderInfo(t.Context(), "21", perpetualPair, asset.PerpetualContract)
		require.NoError(t, err, "GetOrderInfo must not error for a full page stuck at a later cursor")
		assert.Equal(t, 82000.0, got.AverageExecutedPrice, "GetOrderInfo should add the fills after a full page stuck at a later cursor")
		assert.Len(t, againRequests(), 3, "GetOrderInfo should read on from a millisecond after a full page stuck at a later cursor")
	})

	// A full page holding all of the order's fills is the last read
	complete := append(append(make([]string, 0, maximumUserFillsCount), page[:maximumUserFillsCount-2]...), first, second)
	ex, fillRequests = newExecutionServer(t, status("filled", "0.0"), map[uint64]string{placedAt: `[` + strings.Join(complete, ",") + `]`})
	result, err = ex.GetOrderInfo(t.Context(), "21", perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetOrderInfo must not error for a full page holding all of the order's fills")
	assert.Equal(t, 82000.0, result.AverageExecutedPrice, "GetOrderInfo should use a full page holding all of the order's fills")
	assert.Len(t, fillRequests(), 1, "GetOrderInfo should stop reading once the order's fills sum to its executed size")

	// A full page of fills sharing the cursor's time cannot be read further, so the next page starts a millisecond on
	stuck := make([]string, 0, maximumUserFillsCount)
	for i := range maximumUserFillsCount {
		stuck = append(stuck, fill(99, uint64(5000+i), "1", "1", "1", "USDC", placedAt))
	}
	ex, fillRequests = newExecutionServer(t, status("filled", "0.0"), map[uint64]string{placedAt: `[` + strings.Join(stuck, ",") + `]`, placedAt + 1: `[` + first + `,` + second + `]`})
	result, err = ex.GetOrderInfo(t.Context(), "21", perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetOrderInfo must not error for a full page of fills sharing one time")
	assert.Equal(t, 82000.0, result.AverageExecutedPrice, "GetOrderInfo should read the fills after a full page sharing one time")
	assert.Equal(t, 16.5, result.Fee, "GetOrderInfo should add up the fees of the fills after a full page sharing one time")
	assert.Len(t, fillRequests(), 2, "GetOrderInfo should read on from a millisecond after a full page sharing the cursor's time")
	// The range ends at the order's final status, so for an order placed and filled in one millisecond, a full page of
	// that millisecond is the last, whether or not it holds all of the order's fills
	sameTime := strings.Replace(status("filled", "0.0"), `"statusTimestamp":1791275926500`, `"statusTimestamp":1791275926000`, 1)
	ex, fillRequests = newExecutionServer(t, sameTime, map[uint64]string{placedAt: `[` + strings.Join(stuckAtEnd, ",") + `]`})
	result, err = ex.GetOrderInfo(t.Context(), "21", perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetOrderInfo must not error for a full page of the order's final millisecond")
	assert.Equal(t, 82000.0, result.AverageExecutedPrice, "GetOrderInfo should use the fills of the order's final millisecond")
	assert.Len(t, fillRequests(), 1, "GetOrderInfo should not read past the order's final status")
	shortAtEnd := append(slices.Clone(stuckAtEnd[:maximumUserFillsCount-1]), fill(99, 8999, "1", "1", "1", "USDC", placedAt))
	ex, fillRequests = newExecutionServer(t, sameTime, map[uint64]string{placedAt: `[` + strings.Join(shortAtEnd, ",") + `]`})
	result, err = ex.GetOrderInfo(t.Context(), "21", perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetOrderInfo must not error for a full page of the order's final millisecond short of its fills")
	assert.Zero(t, result.AverageExecutedPrice, "GetOrderInfo should leave the average price unset when the order's final millisecond holds too few of its fills")
	assert.Len(t, fillRequests(), 1, "GetOrderInfo should not read past the order's final status when its fills fall short")

	// An order that executed nothing has no average price, which an empty page of fills must not make 0/0
	ex, _ = newExecutionServer(t, status("canceled", "0.5"), map[uint64]string{placedAt: `[]`})
	result, err = ex.GetOrderInfo(t.Context(), "21", perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetOrderInfo must not error for a cancelled order that executed nothing")
	assert.Equal(t, order.Cancelled, result.Status, "GetOrderInfo should report an unexecuted order cancelled")
	assert.Zero(t, result.AverageExecutedPrice, "GetOrderInfo should leave an unexecuted order's average price unset")

	ex, _ = newExecutionServer(t, status("canceled", "0.25"), map[uint64]string{placedAt: `[` + first + `]`})
	result, err = ex.GetOrderInfo(t.Context(), "21", perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetOrderInfo must not error for a partly filled cancelled order")
	assert.Equal(t, order.PartiallyFilledCancelled, result.Status, "GetOrderInfo should report the order partly filled and cancelled")
	assert.Equal(t, 80000.0, result.AverageExecutedPrice, "GetOrderInfo should report the average price of a partly filled cancelled order")

	// Hyperliquid cuts a reduce-only order down to the position it closes without a fill, as it cut order 577148510333
	// from 30000 to the 20000 it filled, so such an order's fills can fall short of its original size less its remaining
	// size and still be all of them; one that executed something then takes its executed and remaining sizes as its size
	reduceOnly := func(state, remaining string) string {
		return strings.Replace(status(state, remaining), `"orderType":"Market","tif":"FrontendMarket"`, `"reduceOnly":true,"orderType":"Limit","tif":"Gtc"`, 1)
	}
	read := func(start, end uint64) InfoRequest {
		return InfoRequest{Type: "userFillsByTime", User: testAccountAddress, StartTime: start, EndTime: end}
	}
	earlier, kept := read(1, placedAt-1), `[`+fill(99, 7, "80100", "0.01", "0.36045", "USDC", placedAt-1000)+`]`
	third := fill(21, 8, "86000", "0.25", "9", "USDC", placedAt+450)
	reduceOnlySameTime := strings.Replace(reduceOnly("filled", "0.0"), `"statusTimestamp":1791275926500`, `"statusTimestamp":1791275926000`, 1)
	firstAtPlacement := strings.Replace(first, `"time":`+strconv.FormatInt(placedAt+100, 10), `"time":`+strconv.FormatInt(placedAt, 10), 1)
	for _, tc := range []struct {
		name, orderStatus                                    string
		pages                                                map[uint64]string
		amount, executed, remaining, cost, averagePrice, fee float64
		feeAsset                                             currency.Code
		status                                               order.Status
		requests                                             []InfoRequest
		err                                                  error
	}{
		{name: "filled", orderStatus: reduceOnly("filled", "0.0"), pages: map[uint64]string{placedAt: `[` + first + `,` + other + `]`, 1: kept}, amount: 0.25, executed: 0.25, cost: 20000, averagePrice: 80000, fee: 8, feeAsset: currency.USDC, status: order.Filled, requests: []InfoRequest{read(placedAt, finishedAt), earlier}},
		{name: "filled to a size step", orderStatus: reduceOnly("filled", "0.0"), pages: map[uint64]string{placedAt: `[` + fill(21, 9, "80000", "0.12345", "4.444", "USDC", placedAt+100) + `]`, 1: kept}, amount: 0.12345, executed: 0.12345, cost: 9876, averagePrice: 80000, fee: 4.444, feeAsset: currency.USDC, status: order.Filled, requests: []InfoRequest{read(placedAt, finishedAt), earlier}},
		{name: "filled in its millisecond", orderStatus: reduceOnlySameTime, pages: map[uint64]string{placedAt: `[` + firstAtPlacement + `]`, 1: kept}, amount: 0.25, executed: 0.25, cost: 20000, averagePrice: 80000, fee: 8, feeAsset: currency.USDC, status: order.Filled, requests: []InfoRequest{read(placedAt, placedAt), earlier}},
		// The order store keeps the executed size it holds when a lookup reports none, so such an order keeps its size
		{name: "cancelled unfilled", orderStatus: reduceOnly("reduceOnlyCanceled", "0.3"), pages: map[uint64]string{placedAt: `[` + other + `]`, 1: kept}, amount: 0.5, remaining: 0.3, status: order.Cancelled, requests: []InfoRequest{read(placedAt, finishedAt), earlier}},
		{name: "cancelled partly filled", orderStatus: reduceOnly("canceled", "0.1"), pages: map[uint64]string{placedAt: `[` + first + `]`, 1: kept}, amount: 0.35, executed: 0.25, remaining: 0.1, cost: 20000, averagePrice: 80000, fee: 8, feeAsset: currency.USDC, status: order.PartiallyFilledCancelled, requests: []InfoRequest{read(placedAt, finishedAt), earlier}},
		{name: "fills over two pages", orderStatus: reduceOnly("filled", "0.0"), pages: map[uint64]string{placedAt: `[` + strings.Join(page, ",") + `]`, placedAt + 100: `[` + first + `]`, 1: kept}, amount: 0.25, executed: 0.25, cost: 20000, averagePrice: 80000, fee: 8, feeAsset: currency.USDC, status: order.Filled, requests: []InfoRequest{read(placedAt, finishedAt), read(placedAt+100, finishedAt), earlier}},
		{name: "fills on a page one short of full", orderStatus: reduceOnly("filled", "0.0"), pages: map[uint64]string{placedAt: `[` + strings.Join(page[1:], ",") + `]`, 1: kept}, amount: 0.25, executed: 0.25, cost: 20000, averagePrice: 80000, fee: 8, feeAsset: currency.USDC, status: order.Filled, requests: []InfoRequest{read(placedAt, finishedAt), earlier}},
		// Hyperliquid drops an account's oldest fills first, so without an earlier fill the order's may have been dropped
		{name: "earlier fills dropped", orderStatus: reduceOnly("filled", "0.0"), pages: map[uint64]string{placedAt: `[` + first + `]`, 1: `[]`}, amount: 0.5, executed: 0.5, status: order.Filled, requests: []InfoRequest{read(placedAt, finishedAt), earlier}},
		{name: "fills after a full page unread", orderStatus: status("filled", "0.0"), pages: map[uint64]string{placedAt: `[` + strings.Join(page, ",") + `]`}, requests: []InfoRequest{read(placedAt, finishedAt), read(placedAt+100, finishedAt)}, err: request.ErrBadStatus},
		{name: "earlier fills unread", orderStatus: reduceOnly("filled", "0.0"), pages: map[uint64]string{placedAt: `[` + first + `]`}, requests: []InfoRequest{read(placedAt, finishedAt), earlier}, err: request.ErrBadStatus},
		{name: "millisecond passed over", orderStatus: reduceOnly("filled", "0.0"), pages: map[uint64]string{placedAt: `[` + strings.Join(stuck, ",") + `]`, placedAt + 1: `[` + first + `]`, 1: kept}, amount: 0.5, executed: 0.5, status: order.Filled, requests: []InfoRequest{read(placedAt, finishedAt), read(placedAt+1, finishedAt)}},
		{name: "final millisecond unread", orderStatus: reduceOnlySameTime, pages: map[uint64]string{placedAt: `[` + strings.Join(shortAtEnd, ",") + `]`, 1: kept}, amount: 0.5, executed: 0.5, status: order.Filled, requests: []InfoRequest{read(placedAt, placedAt)}},
		// Fills beyond the executed size are not the fills of an order cut down without one
		{name: "fills exceed executed size", orderStatus: reduceOnly("filled", "0.0"), pages: map[uint64]string{placedAt: `[` + first + `,` + second + `,` + third + `]`, 1: kept}, amount: 0.5, executed: 0.5, status: order.Filled, requests: []InfoRequest{read(placedAt, finishedAt)}},
		{name: "fills match executed size", orderStatus: reduceOnly("filled", "0.0"), pages: map[uint64]string{placedAt: `[` + first + `,` + second + `]`, 1: kept}, amount: 0.5, executed: 0.5, cost: 41000, averagePrice: 82000, fee: 16.5, feeAsset: currency.USDC, status: order.Filled, requests: []InfoRequest{read(placedAt, finishedAt)}},
		// Hyperliquid cuts only reduce-only orders down without a fill
		{name: "not reduce-only", orderStatus: status("filled", "0.0"), pages: map[uint64]string{placedAt: `[` + first + `]`, 1: kept}, amount: 0.5, executed: 0.5, status: order.Filled, requests: []InfoRequest{read(placedAt, finishedAt)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server, sent := newExecutionServer(t, tc.orderStatus, tc.pages)
			got, err := server.GetOrderInfo(t.Context(), "21", perpetualPair, asset.PerpetualContract)
			require.ErrorIs(t, err, tc.err, "GetOrderInfo must return the expected error")
			assert.Equal(t, tc.requests, sent(), "GetOrderInfo should check that earlier fills are kept, after reading the order's, only for a cut reduce-only order")
			if err != nil {
				return
			}
			assert.Equal(t, tc.amount, got.Amount, "GetOrderInfo should report the order's size")
			assert.Equal(t, tc.executed, got.ExecutedAmount, "GetOrderInfo should report the order's executed size")
			assert.Equal(t, tc.remaining, got.RemainingAmount, "GetOrderInfo should keep the order's remaining size")
			assert.Equal(t, tc.cost, got.Cost, "GetOrderInfo should report the cost of the order's fills")
			assert.Equal(t, tc.averagePrice, got.AverageExecutedPrice, "GetOrderInfo should report the average price of the order's fills")
			assert.Equal(t, tc.fee, got.Fee, "GetOrderInfo should report the fees of the order's fills")
			assert.Equal(t, tc.feeAsset, got.FeeAsset, "GetOrderInfo should report the fee token of the order's fills")
			assert.Equal(t, tc.status, got.Status, "GetOrderInfo should report the order's status")

			// The engine merges the lookup into the order it holds, which can carry the size cut as executed, as a lookup
			// that could not show its fills complete reports it
			pages := maps.Clone(tc.pages)
			pages[1] = `[]`
			unproven, _ := newExecutionServer(t, tc.orderStatus, pages)
			held, err := unproven.GetOrderInfo(t.Context(), "21", perpetualPair, asset.PerpetualContract)
			require.NoError(t, err, "GetOrderInfo must not error for a reduce-only order whose earlier fills were dropped")
			merged := mergeOrderUpdates(t, *held, *got)
			assert.InDelta(t, merged.RemainingAmount, merged.Amount-merged.ExecutedAmount, 1e-9, "The merged order's size should be its executed and remaining sizes")
		})
	}

	// Live replies: position TP/SL order 585000471462 triggered and filled within one millisecond, and Hyperliquid cut
	// reduce-only orders 577148510333 and 574372010549 down to their positions; each witness reply keeps the first of its
	// 2000 fills
	raw, err := os.ReadFile("testdata/order_execution.json")
	require.NoError(t, err, "Reading the order execution captures must not error")
	var captures map[string]struct {
		OrderStatus, Fills, Witness json.RawMessage
	}
	require.NoError(t, json.Unmarshal(raw, &captures), "Decoding the order execution captures must not error")
	for _, tc := range []struct {
		orderID                                              string
		pair                                                 currency.Pair
		placedAt, finishedAt                                 uint64
		amount, executed, remaining, cost, averagePrice, fee float64
		feeAsset                                             currency.Code
		status                                               order.Status
		witness                                              bool
	}{
		{orderID: "585000471462", pair: ethPair, placedAt: 1792906755936, finishedAt: 1792906755936, amount: 19.7784, executed: 19.7784, cost: 46548.00531, averagePrice: 2353.476788314525, fee: 20.946597, feeAsset: currency.USDC, status: order.Filled},
		{orderID: "577148510333", pair: fartcoinPair, placedAt: 1792192466897, finishedAt: 1792192552969, amount: 20000, executed: 20000, cost: 3086.4, averagePrice: 0.15432, fee: 1.004687, feeAsset: currency.USDC, status: order.Filled, witness: true},
		{orderID: "574372010549", pair: hypePair, placedAt: 1791994300968, finishedAt: 1791994306173, amount: 505.62, remaining: 319.27, status: order.Cancelled, witness: true},
	} {
		t.Run(tc.orderID, func(t *testing.T) {
			t.Parallel()
			capture, ok := captures[tc.orderID]
			require.True(t, ok, "The captures must hold the order")
			pages := map[uint64]string{tc.placedAt: string(capture.Fills)}
			requests := []InfoRequest{read(tc.placedAt, tc.finishedAt)}
			if tc.witness {
				pages[1] = string(capture.Witness)
				requests = append(requests, read(1, tc.placedAt-1))
			}
			server, sent := newExecutionServer(t, string(capture.OrderStatus), pages)
			got, err := server.GetOrderInfo(t.Context(), tc.orderID, tc.pair, asset.PerpetualContract)
			require.NoError(t, err, "GetOrderInfo must not error for a captured order")
			assert.Equal(t, tc.amount, got.Amount, "GetOrderInfo should report the order's size")
			assert.Equal(t, tc.executed, got.ExecutedAmount, "GetOrderInfo should report the order's executed size")
			assert.Equal(t, tc.remaining, got.RemainingAmount, "GetOrderInfo should report the order's remaining size")
			assert.InDelta(t, tc.cost, got.Cost, 1e-6, "GetOrderInfo should report the cost of the order's fills")
			assert.InDelta(t, tc.averagePrice, got.AverageExecutedPrice, 1e-9, "GetOrderInfo should report the average price of the order's fills")
			assert.InDelta(t, tc.fee, got.Fee, 1e-9, "GetOrderInfo should report the fees of the order's fills")
			assert.Equal(t, tc.feeAsset, got.FeeAsset, "GetOrderInfo should report the fee token of the order's fills")
			assert.Equal(t, tc.status, got.Status, "GetOrderInfo should report the order's status")
			assert.Equal(t, requests, sent(), "GetOrderInfo should read the order's fills, and whether earlier fills are kept only when they fall short")
		})
	}

	t.Run("a local clock behind Hyperliquid's", func(t *testing.T) {
		t.Parallel()
		placed := time.Now().Add(time.Hour).Truncate(time.Second)
		start := uint64(placed.UnixMilli())
		ahead := strings.NewReplacer("1791275926", strconv.FormatInt(placed.Unix(), 10))
		server, sent := newExecutionServer(t, ahead.Replace(status("filled", "0.0")), map[uint64]string{start: ahead.Replace(`[` + first + `,` + second + `]`)})
		got, err := server.GetOrderInfo(t.Context(), "21", perpetualPair, asset.PerpetualContract)
		require.NoError(t, err, "GetOrderInfo must not error for an order placed after the local time")
		assert.Equal(t, 82000.0, got.AverageExecutedPrice, "GetOrderInfo should report the average price of an order placed after the local time")
		assert.Equal(t, 41000.0, got.Cost, "GetOrderInfo should report the cost of an order placed after the local time")
		assert.Equal(t, 16.5, got.Fee, "GetOrderInfo should report the fees of an order placed after the local time")
		assert.Equal(t, []InfoRequest{read(start, start+finishedAt-placedAt)}, sent(), "GetOrderInfo should read the fills from the order's placement to its final status")
	})

	// An open order is still trading, so its fills are not read
	ex, fillRequests = newExecutionServer(t, status("open", "0.25"), nil)
	result, err = ex.GetOrderInfo(t.Context(), "21", perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "GetOrderInfo must not read fills for an open order")
	assert.Zero(t, result.AverageExecutedPrice, "GetOrderInfo should leave an open order's average price unset")
	assert.Empty(t, fillRequests(), "GetOrderInfo should not read fills for an open order")
}

func TestAddOrderExecution(t *testing.T) {
	t.Parallel()
	const placedAt, finishedAt = 1791275926000, 1791275926500
	fill := func(orderID, tradeID uint64, price, fee, feeToken string) string {
		return fmt.Sprintf(`{"coin":"BTC","px":%q,"sz":"0.25","side":"B","time":1791275926100,"oid":%d,"crossed":true,"fee":%q,"tid":%d,"feeToken":%q}`, price, orderID, fee, tradeID, feeToken)
	}
	// The other order's fill shares the first fill's trade ID, as both sides of one trade do
	first, second, other := fill(21, 1, "80000", "8", "USDC"), fill(21, 2, "84000", "8.5", "USDC"), fill(99, 1, "1", "1", "USDC")
	otherSpot := func(tradeID uint64) string {
		return strings.Replace(fill(98, tradeID, "95.5", "0.0001", "HYPE"), "BTC", "@107", 1)
	}
	filled := order.Detail{Date: time.UnixMilli(placedAt), LastUpdated: time.UnixMilli(finishedAt), Amount: 0.5, ExecutedAmount: 0.5, Status: order.Filled}
	whole := filled
	whole.Amount, whole.ExecutedAmount = 3, 3
	four := filled
	four.Amount, four.ExecutedAmount = 1, 1
	cut := filled
	cut.ReduceOnly = true
	cutCancelled := cut
	cutCancelled.ExecutedAmount, cutCancelled.RemainingAmount, cutCancelled.Status = 0.375, 0.125, order.PartiallyFilledCancelled
	partlyFilled := filled
	partlyFilled.Amount, partlyFilled.RemainingAmount, partlyFilled.Status = 1, 0.5, order.PartiallyFilledCancelled
	// 1.1 less 0.6 is slightly more than 0.5 in floating point
	inexact := partlyFilled
	inexact.Amount, inexact.RemainingAmount = 1.1, 0.6
	inexact.ExecutedAmount = inexact.Amount - inexact.RemainingAmount
	fullPage := append(make([]string, 0, maximumUserFillsCount), first, second)
	for tradeID := range uint64(maximumUserFillsCount - 2) {
		fullPage = append(fullPage, fill(99, tradeID+3, "1", "1", "USDC"))
	}
	for _, tc := range []struct {
		name         string
		detail       order.Detail
		wholeUnits   bool
		sourceStatus string
		// fills answers the request for the fills between the order's placement and its final status, and earlier the one
		// for the fills before its placement; an empty answer fails the request
		fills, earlier                            string
		amount, executed, cost, averagePrice, fee float64
		feeAsset                                  currency.Code
		status                                    order.Status
		err                                       error
	}{
		{name: "the order's fills, once each", detail: filled, sourceStatus: "filled", fills: `[` + other + `,` + first + `,` + first + `,` + second + `]`, amount: 0.5, executed: 0.5, cost: 41000, averagePrice: 82000, fee: 16.5, feeAsset: currency.USDC, status: order.Filled},
		{name: "a fill of an order with a lower ID beside the order's own", detail: filled, sourceStatus: "filled", fills: `[` + fill(7, 3, "1", "1", "USDC") + `,` + first + `,` + second + `]`, amount: 0.5, executed: 0.5, cost: 41000, averagePrice: 82000, fee: 16.5, feeAsset: currency.USDC, status: order.Filled},
		{name: "fees in HYPE", detail: filled, sourceStatus: "filled", fills: `[` + fill(21, 1, "80000", "0.25", "HYPE") + `,` + fill(21, 2, "84000", "0.5", "HYPE") + `]`, amount: 0.5, executed: 0.5, cost: 41000, averagePrice: 82000, fee: 0.75, feeAsset: currency.HYPE, status: order.Filled},
		{name: "fees in different tokens", detail: filled, sourceStatus: "filled", fills: `[` + first + `,` + fill(21, 2, "84000", "8.5", "HYPE") + `]`, amount: 0.5, executed: 0.5, cost: 41000, averagePrice: 82000, status: order.Filled},
		{name: "a fee in HYPE between fees in USDC", detail: four, sourceStatus: "filled", fills: `[` + first + `,` + fill(21, 2, "84000", "0.5", "HYPE") + `,` + fill(21, 3, "80000", "8", "USDC") + `,` + fill(21, 4, "84000", "8.5", "USDC") + `]`, amount: 1, executed: 1, cost: 82000, averagePrice: 82000, status: order.Filled},
		{name: "fees in USDC between a spot order's fees in HYPE", detail: filled, sourceStatus: "filled", fills: `[` + otherSpot(3) + `,` + first + `,` + second + `,` + otherSpot(4) + `]`, amount: 0.5, executed: 0.5, cost: 41000, averagePrice: 82000, fee: 16.5, feeAsset: currency.USDC, status: order.Filled},
		{name: "fills short of the executed size", detail: filled, sourceStatus: "filled", fills: `[` + first + `]`, earlier: `[` + other + `]`, amount: 0.5, executed: 0.5, status: order.Filled},
		{name: "fills one unit short in a market of whole units", detail: whole, wholeUnits: true, sourceStatus: "filled", fills: `[` + strings.Replace(first, `"sz":"0.25"`, `"sz":"2"`, 1) + `]`, amount: 3, executed: 3, status: order.Filled},
		{name: "fills unread", detail: filled, sourceStatus: "filled", amount: 0.5, executed: 0.5, status: order.Filled, err: request.ErrBadStatus},
		{name: "fills after a full page unread", detail: filled, sourceStatus: "filled", fills: `[` + strings.Replace(strings.Join(fullPage, ","), `"oid":21`, `"oid":99`, 1) + `]`, amount: 0.5, executed: 0.5, status: order.Filled, err: request.ErrBadStatus},
		{name: "a partly filled order whose fills are all on a full page", detail: partlyFilled, sourceStatus: "canceled", fills: `[` + strings.Join(fullPage, ",") + `]`, amount: 1, executed: 0.5, cost: 41000, averagePrice: 82000, fee: 16.5, feeAsset: currency.USDC, status: order.PartiallyFilledCancelled},
		{name: "an executed size that its fills on a full page do not sum to exactly", detail: inexact, sourceStatus: "canceled", fills: `[` + strings.Join(fullPage, ",") + `]`, amount: 1.1, executed: inexact.ExecutedAmount, cost: 41000, averagePrice: 82000, fee: 16.5, feeAsset: currency.USDC, status: order.PartiallyFilledCancelled},
		{name: "a reduce-only order cut to its fills", detail: cut, sourceStatus: "filled", fills: `[` + first + `]`, earlier: `[` + other + `]`, amount: 0.25, executed: 0.25, cost: 20000, averagePrice: 80000, fee: 8, feeAsset: currency.USDC, status: order.Filled},
		{name: "a cancelled reduce-only order cut to its fills", detail: cutCancelled, sourceStatus: "canceled", fills: `[` + first + `]`, earlier: `[` + other + `]`, amount: 0.375, executed: 0.25, cost: 20000, averagePrice: 80000, fee: 8, feeAsset: currency.USDC, status: order.PartiallyFilledCancelled},
		{name: "a reduce-only order cut, partly filled without a fee and cancelled", detail: cutCancelled, sourceStatus: "canceled", fills: `[` + fill(21, 1, "80000", "0", "USDC") + `]`, earlier: `[` + other + `]`, amount: 0.375, executed: 0.25, cost: 20000, averagePrice: 80000, feeAsset: currency.USDC, status: order.PartiallyFilledCancelled},
		{name: "a cut reduce-only order that ended filled with a rest", detail: cutCancelled, sourceStatus: "filled", fills: `[` + first + `]`, earlier: `[` + other + `]`, amount: 0.375, executed: 0.25, cost: 20000, averagePrice: 80000, fee: 8, feeAsset: currency.USDC, status: order.PartiallyFilledCancelled},
		{name: "a cancelled reduce-only order that executed nothing", detail: cutCancelled, sourceStatus: "canceled", fills: `[]`, earlier: `[` + other + `]`, amount: 0.5, status: order.Cancelled},
		{name: "a cut reduce-only order whose earlier fills were dropped", detail: cut, sourceStatus: "filled", fills: `[` + first + `]`, earlier: `[]`, amount: 0.5, executed: 0.5, status: order.Filled},
		{name: "a cut reduce-only order whose earlier fills are unread", detail: cut, sourceStatus: "filled", fills: `[` + first + `]`, amount: 0.5, executed: 0.5, status: order.Filled, err: request.ErrBadStatus},
		{name: "a cut reduce-only order with an unknown status", detail: cut, sourceStatus: "unlisted", fills: `[` + first + `]`, earlier: `[` + other + `]`, amount: 0.5, executed: 0.5, status: order.Filled, err: order.ErrUnsupportedStatusType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			ex := newInfoAnswerExchange(t, func(body *InfoRequest) string {
				var response string
				switch *body {
				case InfoRequest{Type: "userFillsByTime", User: testAccountAddress, StartTime: placedAt, EndTime: finishedAt}:
					requests.Add(1)
					response = tc.fills
				case InfoRequest{Type: "userFillsByTime", User: testAccountAddress, StartTime: 1, EndTime: placedAt - 1}:
					response = tc.earlier
				}
				return cmp.Or(response, infoUnavailable)
			})
			sizeDecimals := uint64(5)
			if tc.wholeUnits {
				sizeDecimals = 0
			}
			detail := tc.detail
			err := ex.addOrderExecution(t.Context(), testAccountAddress, &detail, &HistoricalOrderResponse{Order: FrontendOpenOrderResponse{OrderID: 21}, Status: tc.sourceStatus}, sizeDecimals)
			require.ErrorIs(t, err, tc.err, "addOrderExecution must return the expected error")
			exp := tc.detail
			exp.Amount, exp.ExecutedAmount, exp.Status = tc.amount, tc.executed, tc.status
			exp.Cost, exp.AverageExecutedPrice, exp.Fee, exp.FeeAsset = tc.cost, tc.averagePrice, tc.fee, tc.feeAsset
			assert.Equal(t, exp, detail, "addOrderExecution should set only what the order's fills show")
			assert.Equal(t, int32(1), requests.Load(), "addOrderExecution should request the first page of fills once")
		})
	}
}

func TestKeepsFillsBefore(t *testing.T) {
	t.Parallel()
	const before = 1791275926000
	for _, tc := range []struct {
		name string
		// fills answers the request; an empty answer fails it
		fills string
		kept  bool
		err   error
	}{
		{name: "an earlier fill kept", fills: `[{"coin":"BTC","px":"80100","sz":"0.01","side":"B","time":1791275925000,"oid":99,"crossed":true,"fee":"0.36045","tid":7,"feeToken":"USDC"}]`, kept: true},
		{name: "every earlier fill dropped", fills: `[]`},
		{name: "fills unread", err: request.ErrBadStatus},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var sent []InfoRequest
			ex := newInfoAnswerExchange(t, func(body *InfoRequest) string {
				sent = append(sent, *body)
				return cmp.Or(tc.fills, infoUnavailable)
			})
			kept, err := ex.keepsFillsBefore(t.Context(), testAccountAddress, time.UnixMilli(before))
			require.ErrorIs(t, err, tc.err, "keepsFillsBefore must return the expected error")
			assert.Equal(t, tc.kept, kept, "keepsFillsBefore should report whether an earlier fill is kept")
			assert.Equal(t, []InfoRequest{{Type: "userFillsByTime", User: testAccountAddress, StartTime: 1, EndTime: before - 1}}, sent, "keepsFillsBefore should read the fills up to the millisecond before the time")
		})
	}
}

func TestGetOrderInfoInternal(t *testing.T) {
	t.Parallel()
	newExchange := func(t *testing.T, responses map[string]string) (*Exchange, func() map[string]int) {
		t.Helper()
		ex, requests := newCountingServerExchange(t, responses)
		ex.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping, testBuilderMapping})
		ex.setPairMappings(asset.Spot, []pairMapping{testSpotMapping})
		return ex, requests
	}
	// ModifyOrder looks an order up without its fills, which only a finished order that executed something reads
	const filledOrderStatus = `{"status":"order","order":{"order":{"coin":"BTC","side":"B","limitPx":"89924.0","sz":"0.0","origSz":"0.5","oid":21,"timestamp":1791275926000,"orderType":"Market","tif":"FrontendMarket"},"status":"filled","statusTimestamp":1791275926500}}`
	const filledOrderFills = `[{"coin":"BTC","px":"80000","sz":"0.5","side":"B","time":1791275926100,"oid":21,"crossed":true,"fee":"8","tid":1,"feeToken":"USDC"}]`
	// Serial: parallel cases would run after the getOrderInfo calls that follow
	for _, tc := range []struct {
		withExecution bool
		cost, fee     float64
		requests      map[string]int
	}{
		{withExecution: false, requests: map[string]int{"orderStatus:": 1}},
		{withExecution: true, cost: 40000, fee: 8, requests: map[string]int{"orderStatus:": 1, "userFillsByTime:": 1}},
	} {
		t.Run("filled order with execution "+strconv.FormatBool(tc.withExecution), func(t *testing.T) {
			ex, requests := newExchange(t, map[string]string{"orderStatus": filledOrderStatus, "userFillsByTime": filledOrderFills})
			filled, err := ex.getOrderInfo(t.Context(), "21", perpetualPair, asset.PerpetualContract, tc.withExecution)
			require.NoErrorf(t, err, "getOrderInfo must not error for a filled order with execution %t", tc.withExecution)
			assert.Equalf(t, order.Filled, filled.Status, "getOrderInfo should return a filled order as filled with execution %t", tc.withExecution)
			assert.Equalf(t, tc.cost, filled.Cost, "getOrderInfo should take a filled order's cost from its fills only with execution, here %t", tc.withExecution)
			assert.Equalf(t, tc.fee, filled.Fee, "getOrderInfo should take a filled order's fee from its fills only with execution, here %t", tc.withExecution)
			assert.Equalf(t, tc.requests, requests(), "getOrderInfo should read a filled order's fills only with execution, here %t", tc.withExecution)
		})
	}
	t.Run("filled order whose fills cannot be read", func(t *testing.T) {
		t.Parallel()
		ex, requests := newExchange(t, map[string]string{"orderStatus": filledOrderStatus})
		unread, err := ex.getOrderInfo(t.Context(), "21", perpetualPair, asset.PerpetualContract, true)
		assert.ErrorIs(t, err, request.ErrBadStatus, "getOrderInfo should return the failure of its fills request, so that the engine asks again")
		assert.ErrorContains(t, err, "order 21 fills", "getOrderInfo should name the order whose fills it could not read")
		assert.Nil(t, unread, "getOrderInfo should return no order when its fills cannot be read")
		assert.Equal(t, map[string]int{"orderStatus:": 1, "userFillsByTime:": 1}, requests(), "getOrderInfo should ask for the fills once")
	})
	// An open order's remaining size comes from the open orders whether or not fills are read. Serial: parallel cases
	// would run after the getOrderInfo call that follows
	for _, withExecution := range []bool{false, true} {
		t.Run("partly filled open order with execution "+strconv.FormatBool(withExecution), func(t *testing.T) {
			ex, requests := newExchange(t, map[string]string{"orderStatus": partlyFilledOrderStatus, "frontendOpenOrders": partlyFilledOpenOrders})
			partlyFilled, err := ex.getOrderInfo(t.Context(), "590283728884", perpetualPair, asset.PerpetualContract, withExecution)
			require.NoErrorf(t, err, "getOrderInfo must not error for a partly filled open order with execution %t", withExecution)
			// Sizes are subtracted in float64, as the conversion subtracts them
			size, left := 0.10316, 0.103
			assert.Equalf(t, order.PartiallyFilled, partlyFilled.Status, "getOrderInfo should return a partly filled open order as partly filled with execution %t", withExecution)
			assert.Equalf(t, left, partlyFilled.RemainingAmount, "getOrderInfo should take an open order's remaining size from the open orders with execution %t", withExecution)
			assert.Equalf(t, size-left, partlyFilled.ExecutedAmount, "getOrderInfo should derive an open order's executed size from the open orders with execution %t", withExecution)
			assert.Equalf(t, map[string]int{"orderStatus:": 1, "frontendOpenOrders:": 1}, requests(), "getOrderInfo should read the open orders of an open order's market and no fills with execution %t", withExecution)
			unlisted, _ := newExchange(t, map[string]string{"orderStatus": partlyFilledOrderStatus, "frontendOpenOrders": `[]`})
			_, err = unlisted.getOrderInfo(t.Context(), "590283728884", perpetualPair, asset.PerpetualContract, withExecution)
			assert.ErrorIsf(t, err, order.ErrOrderNotFound, "getOrderInfo should not return an open order the open orders no longer list with execution %t", withExecution)
			unlistable, _ := newExchange(t, map[string]string{"orderStatus": partlyFilledOrderStatus})
			_, err = unlistable.getOrderInfo(t.Context(), "590283728884", perpetualPair, asset.PerpetualContract, withExecution)
			assert.ErrorIsf(t, err, request.ErrBadStatus, "getOrderInfo should return the open orders' request failure with execution %t", withExecution)
		})
	}
	unconvertible, _ := newExchange(t, map[string]string{"orderStatus": strings.Replace(partlyFilledOrderStatus, `"status":"open"`, `"status":"unlisted"`, 1)})
	_, err := unconvertible.getOrderInfo(t.Context(), "590283728884", perpetualPair, asset.PerpetualContract, false)
	assert.ErrorIs(t, err, order.ErrUnsupportedStatusType, "getOrderInfo should return a status record's conversion failure")
}

func TestGetOrderHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderHistory(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrGetOrdersRequestIsNil, "GetOrderHistory must reject a nil request")
	_, err = e.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Options, Side: order.AnySide, Type: order.AnyType})
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetOrderHistory must reject an unsupported asset")
	perpetualRequest := &order.MultiOrderRequest{AssetType: asset.PerpetualContract, Side: order.AnySide, Type: order.AnyType}
	unconfigured := new(Exchange)
	unconfigured.SetDefaults()
	_, err = unconfigured.GetOrderHistory(t.Context(), perpetualRequest)
	require.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "GetOrderHistory must require an account address")
	testTimeWindow(t, (*Exchange).GetOrderHistory)
	_, err = newUnavailableServerExchange(t).GetOrderHistory(t.Context(), perpetualRequest)
	require.ErrorIs(t, err, request.ErrBadStatus, "GetOrderHistory must return a history failure")

	mixed := newTradingServerExchange(t, map[string]string{
		"historicalOrders": `[{"order":{"coin":"MISSING","side":"B","limitPx":"1","sz":"1","origSz":"1","oid":7,"timestamp":1791275926947,"orderType":"Limit","tif":"Gtc"},"status":"open","statusTimestamp":1791275930650},{"order":{"coin":"BTC","side":"B","limitPx":"100","sz":"0","origSz":"2","oid":8,"timestamp":1791275926947,"orderType":"Limit","tif":"Gtc"},"status":"filled","statusTimestamp":1791275930650}]`,
	}, nil)
	orders, err := mixed.GetOrderHistory(t.Context(), perpetualRequest)
	assert.ErrorIs(t, err, errCoinMappingNotFound, "GetOrderHistory should report an order without a market")
	require.Len(t, orders, 1, "GetOrderHistory must return the convertible orders")
	assert.Equal(t, order.Filled, orders[0].Status, "GetOrderHistory should convert the order's status")

	// Hyperliquid lists an order once per status change, newest first, as order 566563324876 is in the live captures
	repeated := newTradingServerExchange(t, map[string]string{
		"historicalOrders": `[{"order":{"coin":"BTC","side":"B","limitPx":"100","sz":"1","origSz":"1","oid":9,"timestamp":1791275926947,"orderType":"Limit","tif":"Gtc"},"status":"canceled","statusTimestamp":1791275930650},` +
			`{"order":{"coin":"BTC","side":"B","limitPx":"100","sz":"1","origSz":"1","oid":9,"timestamp":1791275926947,"orderType":"Limit","tif":"Gtc"},"status":"open","statusTimestamp":1791275930036}]`,
	}, nil)
	orders, err = repeated.GetOrderHistory(t.Context(), perpetualRequest)
	require.NoError(t, err, "GetOrderHistory must not error for an order listed once per status change")
	placed := time.UnixMilli(1791275926947).UTC()
	exp := order.FilteredOrders{{TimeInForce: order.GoodTillCancel, Price: 100, Amount: 1, RemainingAmount: 1, Exchange: repeated.Name, OrderID: "9", Type: order.Limit, Side: order.Buy, Status: order.Cancelled, AssetType: asset.PerpetualContract, Date: placed, LastUpdated: time.UnixMilli(1791275930650).UTC(), Pair: perpetualPair}}
	assert.Equal(t, exp, orders, "GetOrderHistory should return an order once, with its latest status")
	orders, err = repeated.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.PerpetualContract, Side: order.Bid, Type: order.AnyType})
	require.NoError(t, err, "GetOrderHistory must not error when asked for bids")
	assert.Equal(t, exp, orders, "GetOrderHistory should list a buy when asked for bids")

	// A trigger order's changes as live for stop market order 570654892796 of 0xd80adf681abe30a3d644db1daae9abaa2d25a895,
	// on BTC: once it triggered and filled, it was listed without its trigger flag and price and with the trigger time
	triggered := newTradingServerExchange(t, map[string]string{
		"historicalOrders": `[{"order":{"coin":"BTC","side":"A","limitPx":"4.7932","sz":"0.0","oid":570654892796,"timestamp":1791654299637,"triggerCondition":"Triggered","isTrigger":false,"triggerPx":"0.0","children":[],"isPositionTpsl":true,"reduceOnly":true,"orderType":"Stop Market","origSz":"4026.5","tif":"Gtc","cloid":null},"status":"filled","statusTimestamp":1791654299637},` +
			`{"order":{"coin":"BTC","side":"A","limitPx":"4.7931","sz":"0.0","oid":570654892796,"timestamp":1791651887088,"triggerCondition":"Price below 5.3257","isTrigger":true,"triggerPx":"5.3257","children":[],"isPositionTpsl":true,"reduceOnly":true,"orderType":"Stop Market","origSz":"0.0","tif":null,"cloid":null},"status":"triggered","statusTimestamp":1791654299637},` +
			`{"order":{"coin":"BTC","side":"A","limitPx":"4.7931","sz":"0.0","oid":570654892796,"timestamp":1791651887088,"triggerCondition":"Price below 5.3257","isTrigger":true,"triggerPx":"5.3257","children":[],"isPositionTpsl":true,"reduceOnly":true,"orderType":"Stop Market","origSz":"0.0","tif":null,"cloid":null},"status":"open","statusTimestamp":1791651887088}]`,
	}, nil)
	orders, err = triggered.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.PerpetualContract, Side: order.AnySide, Type: order.StopMarket})
	require.NoError(t, err, "GetOrderHistory must not error for a triggered stop market order")
	exp = order.FilteredOrders{{TimeInForce: order.GoodTillCancel, ReduceOnly: true, Price: 4.7932, Amount: 4026.5, ExecutedAmount: 4026.5, TriggerPrice: 5.3257, Exchange: triggered.Name, OrderID: "570654892796", Type: order.StopMarket, Side: order.Sell, Status: order.Filled, AssetType: asset.PerpetualContract, Date: time.UnixMilli(1791651887088).UTC(), LastUpdated: time.UnixMilli(1791654299637).UTC(), Pair: perpetualPair}}
	assert.Equal(t, exp, orders, "GetOrderHistory should return a triggered order by its type, with its trigger price and placement time")
	for side, exp := range map[order.Side]order.FilteredOrders{order.Short: exp, order.Long: {}} {
		t.Run(side.String()+" stop orders", func(t *testing.T) {
			t.Parallel()
			listed, err := triggered.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.PerpetualContract, Side: side, Type: order.Stop})
			require.NoError(t, err, "GetOrderHistory must not error when asked for stop orders")
			assert.Equal(t, exp, listed, "GetOrderHistory should list a sell stop market order unless asked for buys")
		})
	}

	delisted := newInfoServerExchange(t, map[string]string{
		"meta":             `{"universe":[{"name":"BTC","szDecimals":5},{"name":"MATIC","szDecimals":1,"maxLeverage":20,"isDelisted":true}]}`,
		"spotMeta":         `{"universe":[],"tokens":[{"name":"USDC","index":0}]}`,
		"historicalOrders": `[{"order":{"coin":"MATIC","side":"A","limitPx":"0.38","sz":"0.0","origSz":"25.0","oid":10,"timestamp":1791275910000,"orderType":"Limit","tif":"Ioc"},"status":"filled","statusTimestamp":1791275910000}]`,
	}, nil)
	orders, err = delisted.GetOrderHistory(t.Context(), perpetualRequest)
	require.NoError(t, err, "GetOrderHistory must not error for an order of a delisted market")
	maticFilled := time.UnixMilli(1791275910000).UTC()
	exp = order.FilteredOrders{{TimeInForce: order.ImmediateOrCancel, Price: 0.38, Amount: 25, ExecutedAmount: 25, Exchange: delisted.Name, OrderID: "10", Type: order.Limit, Side: order.Sell, Status: order.Filled, AssetType: asset.PerpetualContract, Date: maticFilled, LastUpdated: maticFilled, Pair: testDelistedMapping.pair}}
	assert.Equal(t, exp, orders, "GetOrderHistory should convert an order of a delisted market")

	outcomes, requests := newCountingServerExchange(t, map[string]string{
		"historicalOrders": `[{"order":{"coin":"#90700","side":"A","limitPx":"0.26401","sz":"0.0","origSz":"130.0","oid":11,"timestamp":1791275926947,"orderType":"Limit","tif":"Alo"},"status":"filled","statusTimestamp":1791275930650},` +
			`{"order":{"coin":"BTC","side":"B","limitPx":"100","sz":"0","origSz":"2","oid":8,"timestamp":1791275926947,"orderType":"Limit","tif":"Gtc"},"status":"filled","statusTimestamp":1791275930650}]`,
	})
	outcomes.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
	orders, err = outcomes.GetOrderHistory(t.Context(), perpetualRequest)
	require.NoError(t, err, "GetOrderHistory must skip HIP-4 outcome orders")
	require.Len(t, orders, 1, "GetOrderHistory must return only the supported order")
	assert.Equal(t, "8", orders[0].OrderID, "GetOrderHistory should return the supported order")
	assert.Equal(t, map[string]int{"historicalOrders:": 1}, requests(), "GetOrderHistory should not look up the markets of HIP-4 outcome orders")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	orders, err = e.GetOrderHistory(t.Context(), perpetualRequest)
	require.NoError(t, err, "GetOrderHistory must not error for perpetuals")
	spotOrders, err := e.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
	require.NoError(t, err, "GetOrderHistory must not error for spot")
	if !mockTests || e.HTTPRecording {
		return
	}
	exp = order.FilteredOrders{
		{TimeInForce: order.ImmediateOrCancel, Price: 86500, Amount: 0.01, ExecutedAmount: 0.01, Exchange: e.Name, OrderID: "566563303540", Type: order.Limit, Side: order.Sell, Status: order.Filled, AssetType: asset.PerpetualContract, Date: placed, LastUpdated: time.UnixMilli(1791275930650).UTC(), Pair: perpetualPair},
		{TimeInForce: order.GoodTillCancel, Price: 85000, Amount: 0.002, ExecutedAmount: 0.001, RemainingAmount: 0.001, Exchange: e.Name, OrderID: strconv.FormatUint(testOrderID, 10), ClientOrderID: testClientOrderID, Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled, AssetType: asset.PerpetualContract, Date: placed, LastUpdated: placed, Pair: perpetualPair},
		{TimeInForce: order.GoodTillCancel, ReduceOnly: true, Price: 76500, Amount: 0.01, ExecutedAmount: 0.01, TriggerPrice: 85000, Exchange: e.Name, OrderID: "566563303546", Type: order.StopMarket, Side: order.Sell, Status: order.Filled, AssetType: asset.PerpetualContract, Date: time.UnixMilli(1791275900000).UTC(), LastUpdated: time.UnixMilli(1791275920000).UTC(), Pair: perpetualPair},
		{TimeInForce: order.ImmediateOrCancel, Price: 0.38, Amount: 25, ExecutedAmount: 25, Exchange: e.Name, OrderID: "566563303545", Type: order.Limit, Side: order.Sell, Status: order.Filled, AssetType: asset.PerpetualContract, Date: time.UnixMilli(1791275910000).UTC(), LastUpdated: time.UnixMilli(1791275910000).UTC(), Pair: testDelistedMapping.pair},
	}
	assert.Equal(t, exp, orders, "GetOrderHistory should convert the perpetual orders, the triggered stop order with its trigger price and placement time and the delisted market's order, skipping the outcome order")
	exp = order.FilteredOrders{
		{TimeInForce: order.GoodTillCancel, Price: 90, Amount: 2, RemainingAmount: 2, Exchange: e.Name, OrderID: "566563303541", Type: order.Limit, Side: order.Buy, Status: order.Cancelled, AssetType: asset.Spot, Date: placed, LastUpdated: time.UnixMilli(1791275931000).UTC(), Pair: spotPair},
	}
	assert.Equal(t, exp, spotOrders, "GetOrderHistory should convert the spot order once, from its cancellation")
}

func TestLatestOrderStatuses(t *testing.T) {
	t.Parallel()
	assert.Empty(t, latestOrderStatuses(nil), "latestOrderStatuses should return nothing for no status changes")
	statusChange := func(orderID uint64, status string, statusTimestamp int64) HistoricalOrderResponse {
		return HistoricalOrderResponse{Order: FrontendOpenOrderResponse{OrderID: orderID, Timestamp: milli(1791275926947)}, Status: status, StatusTimestamp: milli(statusTimestamp)}
	}
	statusChanges := []HistoricalOrderResponse{
		statusChange(1, "canceled", 1791275930650),
		statusChange(2, "open", 1791275930000),
		statusChange(1, "open", 1791275930036),
		statusChange(3, "open", 1791275931000),
		statusChange(3, "filled", 1791275931000),
		statusChange(2, "filled", 1791275932000),
	}
	exp := []HistoricalOrderResponse{
		statusChange(1, "canceled", 1791275930650),
		statusChange(2, "filled", 1791275932000),
		statusChange(3, "filled", 1791275931000),
	}
	assert.Equal(t, exp, latestOrderStatuses(statusChanges), "latestOrderStatuses should keep each order's latest status in first-listed order")

	for _, statuses := range [][]string{
		{"triggered", "filled", "open"},
		{"triggered", "open", "filled"},
		{"filled", "triggered", "open"},
		{"filled", "open", "triggered"},
		{"open", "triggered", "filled"},
		{"open", "filled", "triggered"},
	} {
		t.Run(strings.Join(statuses, ", "), func(t *testing.T) {
			t.Parallel()
			changes := make([]HistoricalOrderResponse, len(statuses))
			for i, status := range statuses {
				changes[i] = statusChange(4, status, 1791275933000)
			}
			assert.Equalf(t, []HistoricalOrderResponse{statusChange(4, "filled", 1791275933000)}, latestOrderStatuses(changes), "latestOrderStatuses should keep the final change of %v at one time", statuses)
		})
	}
	for _, statuses := range [][]string{{"triggered", "open"}, {"open", "triggered"}} {
		t.Run(strings.Join(statuses, ", "), func(t *testing.T) {
			t.Parallel()
			changes := []HistoricalOrderResponse{statusChange(5, statuses[0], 1791275934000), statusChange(5, statuses[1], 1791275934000)}
			assert.Equalf(t, []HistoricalOrderResponse{statusChange(5, "triggered", 1791275934000)}, latestOrderStatuses(changes), "latestOrderStatuses should keep the triggered change of %v at one time", statuses)
		})
	}

	// Once triggered, an order's changes give the trigger time as its timestamp and no trigger price, as live
	placed, triggeredAt := milli(1791651887088), milli(1791654299637)
	triggerChange := func(status string, statusTimestamp, timestamp types.Time, triggerPrice types.Number) HistoricalOrderResponse {
		return HistoricalOrderResponse{Order: FrontendOpenOrderResponse{OrderID: 6, Timestamp: timestamp, TriggerPrice: triggerPrice}, Status: status, StatusTimestamp: statusTimestamp}
	}
	filled := triggerChange("filled", triggeredAt, triggeredAt, 0)
	triggered := triggerChange("triggered", triggeredAt, placed, 5.3257)
	opened := triggerChange("open", placed, placed, 5.3257)
	for name, changes := range map[string][]HistoricalOrderResponse{
		"trigger order newest first":            {filled, triggered, opened},
		"trigger order oldest first":            {opened, triggered, filled},
		"trigger order without its open change": {triggered, filled},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, []HistoricalOrderResponse{triggerChange("filled", triggeredAt, placed, 5.3257)}, latestOrderStatuses(changes), "latestOrderStatuses should keep the final change with the trigger price and placement time of the earlier ones")
		})
	}
	t.Run("trailing stop whose trigger price moved", func(t *testing.T) {
		t.Parallel()
		moved := triggerChange("triggered", triggeredAt, placed, 5.4)
		assert.Equal(t, []HistoricalOrderResponse{triggerChange("filled", triggeredAt, placed, 5.4)}, latestOrderStatuses([]HistoricalOrderResponse{filled, moved, opened}), "latestOrderStatuses should keep the latest trigger price")
	})
}

func TestOrderStatusRank(t *testing.T) {
	t.Parallel()
	assert.Zero(t, orderStatusRank("open"), "orderStatusRank should rank open first")
	assert.Equal(t, 1, orderStatusRank("triggered"), "orderStatusRank should rank triggered after open")
	for _, status := range []string{
		"filled", "canceled", "scheduledCancel", "marginCanceled", "vaultWithdrawalCanceled", "openInterestCapCanceled",
		"selfTradeCanceled", "reduceOnlyCanceled", "siblingFilledCanceled", "delistedCanceled", "liquidatedCanceled",
		"rejected", "tickRejected", "minTradeNtlRejected", "perpMarginRejected", "reduceOnlyRejected", "badAloPxRejected",
		"iocCancelRejected", "badTriggerPxRejected", "marketOrderNoLiquidityRejected",
		"positionIncreaseAtOpenInterestCapRejected", "positionFlipAtOpenInterestCapRejected",
		"tooAggressiveAtOpenInterestCapRejected", "openInterestIncreaseRejected", "insufficientSpotBalanceRejected",
		"oracleRejected", "perpMaxPositionRejected",
	} {
		t.Run(subtestName(status), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, 2, orderStatusRank(status), "orderStatusRank should rank the final status %s last", status)
		})
	}
}

func TestOpenOrderDEXes(t *testing.T) {
	t.Parallel()
	ex := newTradingServerExchange(t, nil, nil)
	_, err := ex.openOrderDEXes(t.Context(), asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported, "openOrderDEXes must reject an unsupported asset")
	dexes, err := ex.openOrderDEXes(t.Context(), asset.Spot)
	require.NoError(t, err, "openOrderDEXes must not error for spot")
	assert.Equal(t, []string{""}, dexes, "openOrderDEXes should return the first DEX, which lists spot orders, for spot")
	dexes, err = ex.openOrderDEXes(t.Context(), asset.PerpetualContract)
	require.NoError(t, err, "openOrderDEXes must not error for perpetuals")
	assert.Equal(t, []string{"", "xyz"}, dexes, "openOrderDEXes should return every DEX for perpetuals")
	_, err = newUnavailableServerExchange(t).openOrderDEXes(t.Context(), asset.PerpetualContract)
	assert.ErrorIs(t, err, request.ErrBadStatus, "openOrderDEXes should return a registry failure")
}

func TestFilterOrders(t *testing.T) {
	t.Parallel()
	placed := time.UnixMilli(1791275926947)
	listed := []order.Detail{
		{OrderID: "1", Side: order.Buy, Type: order.Limit},
		{OrderID: "2", Side: order.Sell, Type: order.StopMarket},
		{OrderID: "3", Side: order.Buy, Type: order.StopLimit},
		{OrderID: "4", Side: order.Sell, Type: order.TakeProfitMarket},
		{OrderID: "5", Side: order.Buy, Type: order.TakeProfitLimit},
		{OrderID: "6", Side: order.Sell, Type: order.TrailingStop},
		{OrderID: "7", Side: order.Buy}, // As openOrders lists it, without a type
		{OrderID: "8", Side: order.Buy, Type: order.StopLimit, Pair: testBuilderPair},
		{OrderID: "9", Side: order.Buy, Type: order.StopLimit, Date: placed.Add(time.Hour)},
	}
	for _, tc := range []struct {
		side      order.Side
		orderType order.Type
		exp       string
	}{
		{side: order.AnySide, orderType: order.AnyType, exp: "1234567"},
		{side: order.Buy, orderType: order.AnyType, exp: "1357"},
		{side: order.Bid, orderType: order.AnyType, exp: "1357"},
		{side: order.Long, orderType: order.AnyType, exp: "1357"},
		{side: order.Sell, orderType: order.AnyType, exp: "246"},
		{side: order.Ask, orderType: order.AnyType, exp: "246"},
		{side: order.Short, orderType: order.AnyType, exp: "246"},
		{side: order.AnySide, orderType: order.Limit, exp: "17"},
		{side: order.AnySide, orderType: order.Stop, exp: "237"},
		{side: order.AnySide, orderType: order.StopMarket, exp: "27"},
		{side: order.AnySide, orderType: order.StopLimit, exp: "37"},
		{side: order.AnySide, orderType: order.TakeProfit, exp: "457"},
		{side: order.AnySide, orderType: order.TakeProfitMarket, exp: "47"},
		{side: order.AnySide, orderType: order.TakeProfitLimit, exp: "57"},
		{side: order.AnySide, orderType: order.TrailingStop, exp: "67"},
		{side: order.Bid, orderType: order.Stop, exp: "37"},
		{side: order.Short, orderType: order.TakeProfit, exp: "4"},
	} {
		t.Run(tc.side.String()+" "+tc.orderType.String(), func(t *testing.T) {
			t.Parallel()
			req := &order.MultiOrderRequest{
				AssetType: asset.PerpetualContract, Pairs: currency.Pairs{perpetualPair}, Side: tc.side, Type: tc.orderType,
				StartTime: placed.Add(-time.Minute), EndTime: placed,
			}
			sent := *req
			sent.Pairs = slices.Clone(req.Pairs)
			var got []string
			for _, d := range e.filterOrders(req, slices.Clone(listed)) {
				got = append(got, d.OrderID)
			}
			assert.Equal(t, strings.Split(tc.exp, ""), got, "filterOrders should return the orders asked for, by any name of their side and type")
			assert.Equal(t, sent, *req, "filterOrders should leave the request as it was")
		})
	}
	// Orders placed two seconds before the first bound, earlier in its second, between the bounds, later in the second of
	// the last one and a second after it, and one without a date, all changed after the last bound
	start, end := placed.Truncate(time.Second), placed.Truncate(time.Second).Add(time.Minute)
	dated := make([]order.Detail, 6)
	for i, date := range []time.Time{start.Add(-1500 * time.Millisecond), start, start.Add(time.Second), end.Add(500 * time.Millisecond), end.Add(time.Second), {}} {
		dated[i] = order.Detail{OrderID: strconv.Itoa(i + 1), Side: order.Buy, Type: order.Limit, Date: date, LastUpdated: end.Add(time.Hour)}
	}
	for _, tc := range []struct {
		name       string
		start, end time.Time
		exp        string
	}{
		{name: "no window", exp: "123456"},
		{name: "start alone", start: start.Add(500 * time.Millisecond), exp: "23456"},
		{name: "end alone", end: end, exp: "12346"},
		{name: "start and end", start: start.Add(500 * time.Millisecond), end: end, exp: "2346"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got []string
			for _, d := range e.filterOrders(&order.MultiOrderRequest{Side: order.AnySide, Type: order.AnyType, StartTime: tc.start, EndTime: tc.end}, slices.Clone(dated)) {
				got = append(got, d.OrderID)
			}
			assert.Equal(t, strings.Split(tc.exp, ""), got, "filterOrders should return the orders placed within the window asked for")
		})
	}
}

//nolint:tparallel // The cases share ex and its request counts in order
func TestActiveOrderDEXes(t *testing.T) {
	t.Parallel()
	ex, requests := newCountingServerExchange(t, map[string]string{"perpDexs": `[null,{"name":"xyz"},{"name":"flx"}]`})
	ex.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping, testBuilderMapping})
	_, err := ex.activeOrderDEXes(t.Context(), &order.MultiOrderRequest{AssetType: asset.Options})
	require.ErrorIs(t, err, asset.ErrNotSupported, "activeOrderDEXes must reject an unsupported asset")
	// The cases share ex and its request counts in order, as each counts the registry reads it adds
	for _, tc := range []struct {
		name     string
		filter   *order.MultiOrderRequest
		exp      []string
		registry int
	}{
		{name: "spot", filter: &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{spotPair}}, exp: []string{""}},
		{name: "pairs of two DEXs", filter: &order.MultiOrderRequest{AssetType: asset.PerpetualContract, Pairs: currency.Pairs{testBuilderPair, perpetualPair, testBuilderPair}}, exp: []string{"xyz", ""}},
		{name: "a builder DEX's pair after the first DEX's", filter: &order.MultiOrderRequest{AssetType: asset.PerpetualContract, Pairs: currency.Pairs{perpetualPair, testBuilderPair}}, exp: []string{"", "xyz"}},
		{name: "no pairs", filter: &order.MultiOrderRequest{AssetType: asset.PerpetualContract}, exp: []string{"", "xyz", "flx"}, registry: 1},
		{name: "an uncached pair", filter: &order.MultiOrderRequest{AssetType: asset.PerpetualContract, Pairs: currency.Pairs{perpetualPair, currency.NewPair(currency.SOL, currency.USDC)}}, exp: []string{"", "xyz", "flx"}, registry: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fetched := requests()["perpDexs:"]
			dexes, err := ex.activeOrderDEXes(t.Context(), tc.filter)
			require.NoErrorf(t, err, "activeOrderDEXes must not error for %s", tc.name)
			assert.Equalf(t, tc.exp, dexes, "activeOrderDEXes should return the DEXs of %s", tc.name)
			assert.Equalf(t, tc.registry, requests()["perpDexs:"]-fetched, "activeOrderDEXes should read the DEX registry only when it needs every DEX for %s", tc.name)
		})
	}
	_, err = newUnavailableServerExchange(t).activeOrderDEXes(t.Context(), &order.MultiOrderRequest{AssetType: asset.PerpetualContract})
	assert.ErrorIs(t, err, request.ErrBadStatus, "activeOrderDEXes should return a registry failure")
	t.Run("an uncached pair and no DEX registry", func(t *testing.T) {
		_, err := newUnavailableServerExchange(t).activeOrderDEXes(t.Context(), &order.MultiOrderRequest{AssetType: asset.PerpetualContract, Pairs: currency.Pairs{currency.NewPair(currency.SOL, currency.USDC)}})
		assert.ErrorIs(t, err, request.ErrBadStatus, "activeOrderDEXes should return a registry failure for an uncached pair")
	})
}

func TestSizePositionOrders(t *testing.T) {
	t.Parallel()
	ex := newTradingServerExchange(t, map[string]string{
		"clearinghouseState:xyz": `{"assetPositions":[{"type":"oneWay","position":{"coin":"xyz:XYZ100","szi":"-0.25"}},{"type":"oneWay","position":{"coin":"xyz:TSLA","szi":"3"}}]}`,
	}, nil)
	orders := []order.Detail{{OrderID: "1"}, {OrderID: "2"}, {OrderID: "3"}}
	require.NoError(t, ex.sizePositionOrders(t.Context(), testAccountAddress, "xyz", orders, map[int]string{0: "xyz:XYZ100", 2: "xyz:GOLD"}), "sizePositionOrders must not error")
	exp := []order.Detail{{OrderID: "1", Amount: 0.25, RemainingAmount: 0.25}, {OrderID: "2"}, {OrderID: "3"}}
	assert.Equal(t, exp, orders, "sizePositionOrders should size each position TP/SL order from the size of its position, leaving one whose position has closed unsized")
	err := newUnavailableServerExchange(t).sizePositionOrders(t.Context(), testAccountAddress, "", orders, map[int]string{0: "BTC"})
	assert.ErrorIs(t, err, request.ErrBadStatus, "sizePositionOrders should return a positions failure")
}

func TestConvertOpenOrder(t *testing.T) {
	t.Parallel()
	ex := newTradingServerExchange(t, nil, nil)
	_, err := ex.convertOpenOrder(t.Context(), &BasicOrderResponse{Coin: "MISSING", Side: "B"})
	assert.ErrorIs(t, err, errCoinMappingNotFound, "convertOpenOrder should reject an order without a market")
	detail, err := ex.convertOpenOrder(t.Context(), &BasicOrderResponse{Coin: "BTC", Side: "X", ReduceOnly: true})
	assert.ErrorIs(t, err, order.ErrSideIsInvalid, "convertOpenOrder should reject an order with an unknown side")
	assert.Zero(t, detail, "convertOpenOrder should return no order when it cannot convert one")
	detail, err = ex.convertOpenOrder(t.Context(), &BasicOrderResponse{Coin: "@107", Side: "A", LimitPrice: 95.5, Size: 1, OrderID: 9, Timestamp: milli(1791275926947), OriginalSize: 1.5, ClientOrderID: testClientOrderID})
	require.NoError(t, err, "convertOpenOrder must not error")
	placed := time.UnixMilli(1791275926947).UTC()
	exp := order.Detail{Price: 95.5, Amount: 1.5, ExecutedAmount: 0.5, RemainingAmount: 1, Exchange: ex.Name, OrderID: "9", ClientOrderID: testClientOrderID, Side: order.Sell, Status: order.PartiallyFilled, AssetType: asset.Spot, Date: placed, LastUpdated: placed, Pair: spotPair}
	assert.Equal(t, exp, detail, "convertOpenOrder should convert the order without its order type or time in force")
	detail, err = ex.convertOpenOrder(t.Context(), &BasicOrderResponse{Coin: "BTC", Side: "A", LimitPrice: 100, Size: 1, OrderID: 10, Timestamp: milli(1791275926947), OriginalSize: 1, ReduceOnly: true})
	require.NoError(t, err, "convertOpenOrder must not error for a reduce-only order")
	exp = order.Detail{ReduceOnly: true, Price: 100, Amount: 1, RemainingAmount: 1, Exchange: ex.Name, OrderID: "10", Side: order.Sell, Status: order.Open, AssetType: asset.PerpetualContract, Date: placed, LastUpdated: placed, Pair: perpetualPair}
	assert.Equal(t, exp, detail, "convertOpenOrder should keep a reduce-only order's flag")
	t.Run("an order whose market isn't cached", func(t *testing.T) {
		t.Parallel()
		ex := newTradingServerExchange(t, nil, nil)
		ex.setPairMappings(asset.Spot, nil)
		detail, err := ex.convertOpenOrder(t.Context(), &BasicOrderResponse{Coin: "@107", Side: "A", LimitPrice: 95.5, Size: 1, OrderID: 9, Timestamp: milli(1791275926947), OriginalSize: 1})
		require.NoError(t, err, "convertOpenOrder must look up a market that isn't cached")
		assert.Equal(t, spotPair, detail.Pair, "convertOpenOrder should return the order's own pair")
		assert.Equal(t, asset.Spot, detail.AssetType, "convertOpenOrder should return the order's own asset")
	})
}

func TestWithdrawCryptocurrencyFunds(t *testing.T) {
	t.Parallel()
	_, err := e.WithdrawCryptocurrencyFunds(t.Context(), nil)
	require.ErrorIs(t, err, withdraw.ErrRequestCannotBeNil, "WithdrawCryptocurrencyFunds must reject a nil request")
	newRequest := func() *withdraw.Request {
		return &withdraw.Request{Exchange: e.Name, Currency: currency.USDC, Amount: 25, Type: withdraw.Crypto, InternalTransfer: true, Crypto: withdraw.CryptoRequest{Address: testWithdrawalAddress}}
	}
	for _, tc := range []struct {
		name   string
		mutate func(*withdraw.Request)
		err    error
	}{
		{name: "a request without an exchange name", mutate: func(r *withdraw.Request) { r.Exchange = "" }, err: common.ErrExchangeNameNotSet},
		{name: "a withdrawal off Hyperliquid", mutate: func(r *withdraw.Request) { r.InternalTransfer = false }, err: common.ErrFunctionNotSupported},
		{name: "a currency other than USDC", mutate: func(r *withdraw.Request) { r.Currency = currency.BTC }, err: errTransferCurrencyInvalid},
		{name: "another stablecoin", mutate: func(r *withdraw.Request) { r.Currency = currency.USDT }, err: errTransferCurrencyInvalid},
		{name: "an address tag", mutate: func(r *withdraw.Request) { r.Crypto.AddressTag = "tag" }, err: errWithdrawalAddressTag},
		{name: "a fee", mutate: func(r *withdraw.Request) { r.Crypto.FeeAmount = 1 }, err: errWithdrawalFeeInput},
		{name: "an invalid address", mutate: func(r *withdraw.Request) { r.Crypto.Address = "invalid" }, err: errInvalidAddress},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			withdrawal, sent := newRequest(), new(SignedActionRequest)
			tc.mutate(withdrawal)
			_, err := newActionServerExchange(t, signingCredentials(), sent, defaultActionResponse).WithdrawCryptocurrencyFunds(t.Context(), withdrawal)
			assert.ErrorIsf(t, err, tc.err, "WithdrawCryptocurrencyFunds should reject %s", tc.name)
			assert.Zerof(t, *sent, "WithdrawCryptocurrencyFunds should send nothing for %s", tc.name)
		})
	}
	t.Run("USDC in lower case", func(t *testing.T) {
		t.Parallel()
		withdrawal, sent := newRequest(), new(SignedActionRequest)
		withdrawal.Currency = currency.NewCode("usdc")
		_, err := newActionServerExchange(t, signingCredentials(), sent, defaultActionResponse).WithdrawCryptocurrencyFunds(t.Context(), withdrawal)
		require.NoError(t, err, "WithdrawCryptocurrencyFunds must accept USDC in lower case")
		assert.Contains(t, capturedAction(t, sent), `"amount":"25"`, "WithdrawCryptocurrencyFunds should send the amount")
	})
	testUSDCAmounts(t, signingCredentials(), "", "", func(t *testing.T, ex *Exchange, amount float64) error {
		t.Helper()
		withdrawal := newRequest()
		withdrawal.Amount = amount
		response, err := ex.WithdrawCryptocurrencyFunds(t.Context(), withdrawal)
		assert.Equalf(t, err != nil, response == nil, "WithdrawCryptocurrencyFunds should return a response for %v unless it refuses it", amount)
		return err
	})
	_, err = new(Exchange).WithdrawCryptocurrencyFunds(t.Context(), newRequest())
	require.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "WithdrawCryptocurrencyFunds must require credentials")
	_, err = newUnavailableServerExchange(t).WithdrawCryptocurrencyFunds(t.Context(), newRequest())
	require.ErrorIs(t, err, request.ErrBadStatus, "WithdrawCryptocurrencyFunds must return an action failure")

	withdrawal := newRequest()
	ex := newUserSignedTestExchange(t)
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests, canManipulateRealOrders)
	useFixtureNonce(ex)
	if !mockTests || ex.HTTPRecording {
		skipLiveUnlessAccountSigner(t, ex)
		skipLiveWithoutTransferDestination(t)
		withdrawal.Amount, withdrawal.Crypto.Address = 1, liveTransferDestination
	}
	result, err := ex.WithdrawCryptocurrencyFunds(t.Context(), withdrawal)
	require.NoError(t, err, "WithdrawCryptocurrencyFunds must not error for an internal transfer")
	if mockTests && !ex.HTTPRecording {
		exp := &withdraw.ExchangeResponse{Name: ex.Name, ID: strconv.FormatUint(mockUserSignedNonce, 10), Status: "submitted"}
		assert.Equal(t, exp, result, "WithdrawCryptocurrencyFunds should return the transfer's nonce")
		return
	}
	assert.Equal(t, "submitted", result.Status, "WithdrawCryptocurrencyFunds should submit the internal transfer")
	assert.NotEmpty(t, result.ID, "WithdrawCryptocurrencyFunds should return the transfer's nonce")
}

func TestGetFeeByType(t *testing.T) {
	t.Parallel()
	_, err := e.GetFeeByType(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFeeByType must reject a nil fee builder")
	_, err = e.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.InternationalBankWithdrawalFee, Pair: perpetualPair})
	require.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetFeeByType must reject an unsupported fee type")
	_, err = e.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.OfflineTradeFee})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetFeeByType must require a pair")
	// Serial: the cases assign the test's err, and parallel ones would run after the GetFeeByType calls that follow
	for _, notional := range [][2]float64{{-1, 1}, {1, -1}, {math.NaN(), 1}, {1, math.NaN()}, {math.Inf(1), 1}, {1, math.Inf(1)}} {
		t.Run("price "+strconv.FormatFloat(notional[0], 'g', -1, 64)+" and amount "+strconv.FormatFloat(notional[1], 'g', -1, 64), func(t *testing.T) {
			_, err = e.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.OfflineTradeFee, Pair: perpetualPair, PurchasePrice: notional[0], Amount: notional[1]})
			assert.ErrorIsf(t, err, order.ErrAmountIsInvalid, "GetFeeByType should reject price %v and amount %v", notional[0], notional[1])
		})
	}

	// The mock responses list the builder market xyz:XYZ100 in growth mode with a deployer fee scale of 1, which the
	// docs' table charges at 0.1 + 0.1 of the normal fee; a scale of 2 outside growth mode charges 2 + 2 of it. As live,
	// USDH quotes HYPE-USDH, so USDH-USDC is a pair between two spot quote assets, which pays a fifth of the normal fee
	growthBuilder := testBuilderMapping
	scaledBuilder := pairMapping{pair: currency.NewPair(currency.NewCode("xyz:TSLA"), currency.USDC), coin: "xyz:TSLA", dex: "xyz", assetID: 110001, sizeDecimals: 3, maxLeverage: 20, deployerFeeScale: 2}
	usdh := currency.NewCode("USDH")
	stableMapping := pairMapping{pair: currency.NewPair(usdh, currency.USDC), coin: "@230", assetID: 10230, sizeDecimals: 2}
	usdhQuotedMapping := pairMapping{pair: currency.NewPair(currency.HYPE, usdh), coin: "@232", assetID: 10232, sizeDecimals: 2}
	offline := new(Exchange)
	require.NoError(t, testexch.Setup(offline), "Setup must not error")
	offline.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping, growthBuilder, scaledBuilder})
	offline.setPairMappings(asset.Spot, []pairMapping{testSpotMapping, stableMapping, usdhQuotedMapping})
	// The cases share offline in order, so each also checks that an estimate keeps nothing from the last
	for _, tc := range []struct {
		name    string
		pair    currency.Pair
		isMaker bool
		exp     float64
	}{
		{name: "offline perpetual taker", pair: perpetualPair, exp: 100 * 2 * 0.00045},
		{name: "offline perpetual maker", pair: perpetualPair, isMaker: true, exp: 100 * 2 * 0.00015},
		{name: "offline spot taker", pair: spotPair, exp: 100 * 2 * 0.0007},
		{name: "offline spot maker", pair: spotPair, isMaker: true, exp: 100 * 2 * 0.0004},
		{name: "offline growth mode builder taker", pair: growthBuilder.pair, exp: 100 * 2 * perpetualTakerBaseFeeRate * 0.2},
		{name: "offline growth mode builder maker", pair: growthBuilder.pair, isMaker: true, exp: 100 * 2 * perpetualMakerBaseFeeRate * 0.2},
		{name: "offline scaled builder taker", pair: scaledBuilder.pair, exp: 100 * 2 * perpetualTakerBaseFeeRate * 4},
		{name: "offline stable pair taker", pair: stableMapping.pair, exp: 100 * 2 * spotTakerBaseFeeRate * 0.2},
		{name: "offline stable pair maker", pair: stableMapping.pair, isMaker: true, exp: 100 * 2 * spotMakerBaseFeeRate * 0.2},
		{name: "offline USDH quoted pair taker", pair: usdhQuotedMapping.pair, exp: 100 * 2 * spotTakerBaseFeeRate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			builder := &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: tc.pair, IsMaker: tc.isMaker, PurchasePrice: 100, Amount: 2}
			fee, err := offline.GetFeeByType(t.Context(), builder)
			require.NoErrorf(t, err, "GetFeeByType must not error for %s maker %t without credentials", tc.pair, tc.isMaker)
			assert.InDeltaf(t, tc.exp, fee, 1e-12, "GetFeeByType should use the base %s rate for maker %t", tc.pair, tc.isMaker)
			assert.Equalf(t, exchange.OfflineTradeFee, builder.FeeType, "GetFeeByType should estimate offline without credentials for %s", tc.pair)
		})
	}

	t.Run("a market fetched without credentials", func(t *testing.T) {
		t.Parallel()
		uncached := newInfoServerExchange(t, map[string]string{"meta": `{"universe":[{"name":"BTC","szDecimals":5,"maxLeverage":40}]}`}, nil)
		uncached.SetCredentials(nil)
		fee, err := uncached.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: perpetualPair, PurchasePrice: 100, Amount: 2})
		require.NoError(t, err, "GetFeeByType must not error without credentials")
		assert.InDelta(t, 100*2*perpetualTakerBaseFeeRate, fee, 1e-12, "GetFeeByType should use the base rate for a market it has to fetch")
	})

	// ETH-USDC is enabled for neither asset, so only the cached mappings can identify its fee schedule
	ethPair := currency.NewPair(currency.ETH, currency.USDC)
	ethMapping := pairMapping{pair: ethPair, coin: "ETH", assetID: 1, sizeDecimals: 4, maxLeverage: 25}
	unmapped := newInfoServerExchange(t, nil, nil)
	_, err = unmapped.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.OfflineTradeFee, Pair: ethPair})
	assert.ErrorIs(t, err, errPairMappingNotFound, "GetFeeByType should reject a pair of neither asset")
	unmapped.setPairMappings(asset.Spot, []pairMapping{{pair: ethPair, coin: "@1"}})
	unmapped.setPairMappings(asset.PerpetualContract, []pairMapping{ethMapping})
	_, err = unmapped.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.OfflineTradeFee, Pair: ethPair})
	assert.ErrorIs(t, err, errAmbiguousCoinMapping, "GetFeeByType should reject a pair traded by both assets")
	unmapped.setPairMappings(asset.Spot, nil)
	fee, err := unmapped.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.OfflineTradeFee, Pair: ethPair, PurchasePrice: 100, Amount: 2})
	require.NoError(t, err, "GetFeeByType must not error for a mapped pair that is not enabled")
	assert.InDelta(t, 100*2*perpetualTakerBaseFeeRate, fee, 1e-12, "GetFeeByType should identify the asset of a mapped pair")
	for _, tc := range []struct {
		enabled, disabled asset.Item
		exp               float64
	}{
		{enabled: asset.Spot, disabled: asset.PerpetualContract, exp: 100 * 2 * spotTakerBaseFeeRate},
		{enabled: asset.PerpetualContract, disabled: asset.Spot, exp: 100 * 2 * perpetualTakerBaseFeeRate},
	} {
		t.Run("a pair of both assets enabled only for "+tc.enabled.String(), func(t *testing.T) {
			t.Parallel()
			both := newInfoServerExchange(t, nil, nil)
			setTestPairs(t, both, asset.Spot, testSpotMapping, pairMapping{pair: ethPair, coin: "@1"})
			setTestPairs(t, both, asset.PerpetualContract, testPerpetualMapping, ethMapping)
			require.NoError(t, both.CurrencyPairs.DisablePair(tc.disabled, ethPair), "DisablePair must not error")
			estimate, err := both.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.OfflineTradeFee, Pair: ethPair, PurchasePrice: 100, Amount: 2})
			require.NoError(t, err, "GetFeeByType must not error for a pair enabled for one asset")
			assert.InDelta(t, tc.exp, estimate, 1e-12, "GetFeeByType should use the rate of the asset the pair is enabled for")
		})
	}
	unlisted := newInfoServerExchange(t, map[string]string{"meta": `{"universe":[]}`, "spotMeta": `{"universe":[],"tokens":[]}`}, nil)
	// The cases share unlisted and the test's err in order
	for _, pair := range []currency.Pair{perpetualPair, spotPair} {
		t.Run(pair.String()+" without a market", func(t *testing.T) {
			_, err = unlisted.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.OfflineTradeFee, Pair: pair})
			assert.ErrorIsf(t, err, errPairMappingNotFound, "GetFeeByType should report an enabled pair without a market for %s", pair)
		})
	}

	// Spot quote assets come from spot metadata, shaped as live: USDC quotes every market and USDH quotes HYPE-USDH, so
	// USDH-USDC is between two spot quote assets while HYPE-USDH is not. HYPE-USDC, being enabled, fetches the metadata,
	// whose cached markets then identify the other pairs
	quoted := newInfoServerExchange(t, map[string]string{"spotMeta": `{"universe":[` +
		`{"tokens":[150,0],"name":"@107","index":107},{"tokens":[360,0],"name":"@230","index":230},{"tokens":[150,360],"name":"@232","index":232}],` +
		`"tokens":[{"name":"USDC","szDecimals":8,"weiDecimals":8,"index":0},{"name":"HYPE","szDecimals":2,"weiDecimals":8,"index":150},` +
		`{"name":"USDH","szDecimals":2,"weiDecimals":8,"index":360}]}`}, nil)
	// The cases share quoted in order: the first fetches the spot metadata that identifies the others
	for _, tc := range []struct {
		pair currency.Pair
		exp  float64
	}{
		{pair: spotPair, exp: 100 * 2 * spotTakerBaseFeeRate},
		{pair: stableMapping.pair, exp: 100 * 2 * spotTakerBaseFeeRate * 0.2},
		{pair: usdhQuotedMapping.pair, exp: 100 * 2 * spotTakerBaseFeeRate},
	} {
		t.Run(tc.pair.String()+" from fetched spot metadata", func(t *testing.T) {
			quotedFee, err := quoted.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.OfflineTradeFee, Pair: tc.pair, PurchasePrice: 100, Amount: 2})
			require.NoErrorf(t, err, "GetFeeByType must not error for %s from fetched spot metadata", tc.pair)
			assert.InDeltaf(t, tc.exp, quotedFee, 1e-12, "GetFeeByType should identify whether %s is between two spot quote assets from fetched spot metadata", tc.pair)
		})
	}

	online := newInfoServerExchange(t, map[string]string{"userFees": `{"userCrossRate":"0.000315","userAddRate":"-0.00001","userSpotCrossRate":"0.00049","userSpotAddRate":"0.00028","activeReferralDiscount":"0.04"}`}, nil)
	online.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping, growthBuilder})
	online.setPairMappings(asset.Spot, []pairMapping{testSpotMapping, stableMapping, usdhQuotedMapping})
	// The cases share online and its server in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name    string
		pair    currency.Pair
		isMaker bool
		rate    float64
	}{
		{name: "account perpetual taker", pair: perpetualPair, rate: 0.000315 * 0.96},
		{name: "account perpetual maker", pair: perpetualPair, isMaker: true, rate: -0.00001},
		{name: "account spot taker", pair: spotPair, rate: 0.00049 * 0.96},
		{name: "account spot maker", pair: spotPair, isMaker: true, rate: 0.00028 * 0.96},
		{name: "account growth mode builder taker", pair: growthBuilder.pair, rate: 0.000315 * 0.2 * 0.96},
		{name: "account growth mode builder maker", pair: growthBuilder.pair, isMaker: true, rate: -0.00001 * 0.1},
		{name: "account stable pair taker", pair: stableMapping.pair, rate: 0.00049 * 0.2 * 0.96},
		{name: "account stable pair maker", pair: stableMapping.pair, isMaker: true, rate: 0.00028 * 0.2 * 0.96},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accountFee, err := online.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: tc.pair, IsMaker: tc.isMaker, PurchasePrice: 100, Amount: 2})
			require.NoErrorf(t, err, "GetFeeByType must not error for %s maker %t", tc.pair, tc.isMaker)
			assert.InDeltaf(t, 100*2*tc.rate, accountFee, 1e-12, "GetFeeByType should scale the account's %s rate for maker %t as the fee formula does, discounting fees but not rebates", tc.pair, tc.isMaker)
		})
	}
	// Serial: the cases assign the test's err, and parallel ones would run after the GetFeeByType calls that follow
	for _, pair := range []currency.Pair{perpetualPair, spotPair} {
		t.Run(pair.String()+" metadata failure", func(t *testing.T) {
			_, err = newUnavailableServerExchange(t).GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: pair})
			assert.ErrorIsf(t, err, request.ErrBadStatus, "GetFeeByType should return a %s metadata failure", pair)
		})
	}
	failed := newUnavailableServerExchange(t)
	failed.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
	failed.setPairMappings(asset.Spot, []pairMapping{testSpotMapping})
	// The cases share failed and the test's err in order
	for _, pair := range []currency.Pair{perpetualPair, spotPair} {
		t.Run(pair.String()+" fee failure", func(t *testing.T) {
			_, err = failed.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: pair})
			assert.ErrorIsf(t, err, request.ErrBadStatus, "GetFeeByType should return a %s fee failure", pair)
		})
	}
	malformedAddress := newInfoServerExchange(t, nil, nil)
	malformedAddress.setPairMappings(asset.Spot, []pairMapping{testSpotMapping})
	sharedtestvalues.SetTestCredentials(malformedAddress, &accounts.Credentials{Key: "invalid", Secret: testPrivateKey})
	_, err = malformedAddress.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: spotPair})
	assert.ErrorIs(t, err, errInvalidAddress, "GetFeeByType should reject a configured account address that is not an address")

	if !mockTests {
		// Live spot metadata lists markets quoted in USDH, so USDH-USDC is between two spot quote assets; estimating
		// HYPE-USDC first caches every spot market, as USDH-USDC is not enabled
		_, err = e.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.OfflineTradeFee, Pair: spotPair})
		require.NoError(t, err, "GetFeeByType must not error for HYPE-USDC")
		fee, err = e.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.OfflineTradeFee, Pair: stableMapping.pair, PurchasePrice: 100, Amount: 2})
		require.NoError(t, err, "GetFeeByType must not error for USDH-USDC")
		assert.InDelta(t, 100*2*spotTakerBaseFeeRate*0.2, fee, 1e-12, "GetFeeByType should identify USDH-USDC as a pair between two spot quote assets")
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	}
	fee, err = e.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: perpetualPair, PurchasePrice: 100, Amount: 2})
	require.NoError(t, err, "GetFeeByType must not error")
	if mockTests {
		// The mock exchange skips the credential check, so it estimates offline at the base taker rate
		assert.InDelta(t, 100*2*perpetualTakerBaseFeeRate, fee, 1e-12, "GetFeeByType should return the base taker fee")
	} else {
		assert.Positive(t, fee, "GetFeeByType should return the fee")
	}
}

func TestTradeFeeRate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		rate             float64
		referralDiscount float64
		isMaker          bool
		stablePair       bool
		scale            float64
		growthMode       bool
		exp              float64
	}{
		// The deployer fee table of the HIP-3 deployer actions docs, for a normal fee of 1
		{name: "no deployer fee scale", rate: 1, exp: 1},
		{name: "scale 0.5", rate: 1, scale: 0.5, exp: 1.5},
		{name: "scale 1", rate: 1, scale: 1, exp: 2},
		{name: "scale 3", rate: 1, scale: 3, exp: 6},
		{name: "growth mode without a scale", rate: 1, growthMode: true, exp: 0.1},
		{name: "growth mode at scale 0.5", rate: 1, scale: 0.5, growthMode: true, exp: 0.15},
		{name: "growth mode at scale 1", rate: 1, scale: 1, growthMode: true, exp: 0.2},
		{name: "growth mode at scale 3.01", rate: 1, scale: 3.01, growthMode: true, exp: 0.602},
		{name: "growth mode at scale 9.99", rate: 1, scale: 9.99, growthMode: true, exp: 1.998},
		{name: "maker fee in growth mode at scale 3", rate: 1, isMaker: true, scale: 3, growthMode: true, exp: 0.6},
		// Growth mode cuts a maker rebate too, which the deployer fee scale leaves whole
		{name: "maker rebate in growth mode at scale 3", rate: -0.00001, isMaker: true, scale: 3, growthMode: true, exp: -0.000001},
		{name: "maker rebate at scale 3", rate: -0.00001, isMaker: true, scale: 3, exp: -0.00001},
		{name: "zero taker rate in growth mode at scale 3", scale: 3, growthMode: true},
		{name: "zero maker rate in growth mode at scale 3", isMaker: true, scale: 3, growthMode: true},
		// A pair between two spot quote assets pays a fifth of any rate, rebates included
		{name: "stable pair taker fee", rate: 0.0007, stablePair: true, exp: 0.00014},
		{name: "stable pair maker fee", rate: 0.0004, isMaker: true, stablePair: true, exp: 0.00008},
		{name: "stable pair maker rebate", rate: -0.00002, isMaker: true, stablePair: true, exp: -0.000004},
		// The referral discount cuts fees but not maker rebates
		{name: "referral discount on a taker fee", rate: 0.00045, referralDiscount: 0.04, exp: 0.000432},
		{name: "referral discount on a maker fee", rate: 0.00015, referralDiscount: 0.04, isMaker: true, exp: 0.000144},
		{name: "referral discount on a maker rebate", rate: -0.00001, referralDiscount: 0.04, isMaker: true, exp: -0.00001},
		{name: "referral discount on a stable pair fee", rate: 0.0007, referralDiscount: 0.04, stablePair: true, exp: 0.0001344},
		{name: "referral discount in growth mode at scale 1", rate: 1, referralDiscount: 0.04, scale: 1, growthMode: true, exp: 0.192},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result := tradeFeeRate(tc.rate, tc.referralDiscount, tc.isMaker, tc.stablePair, &pairMapping{deployerFeeScale: tc.scale, growthMode: tc.growthMode})
			assert.InDeltaf(t, tc.exp, result, 1e-12, "tradeFeeRate should scale rate %v with referral discount %v, maker %t, stable pair %t, scale %v and growth mode %t as the fee formula does", tc.rate, tc.referralDiscount, tc.isMaker, tc.stablePair, tc.scale, tc.growthMode)
		})
	}
}

//nolint:tparallel // The cases share ex, reading the spot markets it caches
func TestIsSpotQuoteAsset(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	assert.False(t, ex.isSpotQuoteAsset(currency.USDC), "isSpotQuoteAsset should not identify a quote asset without cached spot markets")
	// As live, USDC quotes HYPE and USDH, USDH quotes HYPE, and HYPE quotes only a builder DEX's perpetuals
	usdh := currency.NewCode("USDH")
	ex.setPairMappings(asset.Spot, []pairMapping{
		testSpotMapping,
		{pair: currency.NewPair(usdh, currency.USDC), coin: "@230", assetID: 10230, sizeDecimals: 2},
		{pair: currency.NewPair(currency.HYPE, usdh), coin: "@232", assetID: 10232, sizeDecimals: 2},
	})
	ex.setPairMappings(asset.PerpetualContract, []pairMapping{{pair: currency.NewPair(currency.NewCode("xyz:XYZ100"), currency.HYPE), coin: "xyz:XYZ100", dex: "xyz", assetID: 110000, sizeDecimals: 4}})
	// The cases share ex, reading the spot markets it caches
	for token, exp := range map[currency.Code]bool{currency.USDC: true, usdh: true, currency.HYPE: false, currency.NewCode("PURR"): false} {
		t.Run(token.String(), func(t *testing.T) {
			assert.Equalf(t, exp, ex.isSpotQuoteAsset(token), "isSpotQuoteAsset should identify whether %s quotes a cached spot market", token)
		})
	}
}

func TestValidateAPICredentials(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, e.ValidateAPICredentials(t.Context(), asset.Options), asset.ErrNotSupported, "ValidateAPICredentials must reject an unsupported asset")
	require.ErrorIs(t, new(Exchange).ValidateAPICredentials(t.Context(), asset.Empty), request.ErrAuthRequestFailed, "ValidateAPICredentials must require credentials")
	missing := newInfoServerExchange(t, map[string]string{"userRole": `{"role":"missing"}`}, nil)
	err := missing.ValidateAPICredentials(t.Context(), asset.Spot)
	assert.ErrorIs(t, err, errConfiguredAccountMissing, "ValidateAPICredentials should report a missing account")
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "ValidateAPICredentials should report a missing account as an authentication failure")
	t.Run("an existing account twice", func(t *testing.T) {
		t.Parallel()
		ex, roleLookups := newRoleServerExchange(t, map[string]string{testAccountAddress: `{"role":"user"}`}, nil, nil)
		sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testAccountAddress})
		for range 2 {
			require.NoError(t, ex.ValidateAPICredentials(t.Context(), asset.Spot), "ValidateAPICredentials must not error for an existing account")
		}
		assert.Equal(t, int32(2), roleLookups.Load(), "ValidateAPICredentials should check the account each time")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	assert.NoError(t, e.ValidateAPICredentials(t.Context(), asset.PerpetualContract), "ValidateAPICredentials should not error for the configured account")
}

//nolint:tparallel // The cases share ex and its server in order
func TestSetLeverage(t *testing.T) {
	t.Parallel()
	ethPair := currency.NewPair(currency.ETH, currency.USDC)
	isolatedPair := currency.NewPair(currency.NewCode("HPOS"), currency.USDC)
	var action string
	ex := newTradingServerExchange(t, map[string]string{
		"meta:": `{"universe":[{"name":"BTC","szDecimals":5,"maxLeverage":40},{"name":"ETH"},{"name":"OLD","isDelisted":true},{"name":"HPOS","maxLeverage":3,"onlyIsolated":true,"marginMode":"strictIsolated"}]}`,
	}, captureAction(t, &action, `{"status":"ok","response":{"type":"default"}}`))
	// The cases share ex and its server in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name       string
		a          asset.Item
		pair       currency.Pair
		marginType margin.Type
		amount     float64
		err        error
	}{
		{name: "spot", a: asset.Spot, pair: spotPair, marginType: margin.Multi, amount: 1, err: asset.ErrNotSupported},
		{name: "pair without a market", a: asset.PerpetualContract, pair: currency.NewPair(currency.SOL, currency.USDC), marginType: margin.Multi, amount: 1, err: errPairMappingNotFound},
		{name: "zero leverage", a: asset.PerpetualContract, pair: perpetualPair, marginType: margin.Multi, amount: 0, err: errInvalidLeverage},
		{name: "negative leverage", a: asset.PerpetualContract, pair: perpetualPair, marginType: margin.Multi, amount: -1, err: errInvalidLeverage},
		{name: "fractional leverage", a: asset.PerpetualContract, pair: perpetualPair, marginType: margin.Multi, amount: 1.5, err: errInvalidLeverage},
		{name: "NaN leverage", a: asset.PerpetualContract, pair: perpetualPair, marginType: margin.Multi, amount: math.NaN(), err: errInvalidLeverage},
		{name: "infinite leverage", a: asset.PerpetualContract, pair: perpetualPair, marginType: margin.Multi, amount: math.Inf(1), err: errInvalidLeverage},
		{name: "leverage above the maximum", a: asset.PerpetualContract, pair: perpetualPair, marginType: margin.Multi, amount: 41, err: errInvalidLeverage},
		{name: "market without a maximum leverage", a: asset.PerpetualContract, pair: ethPair, marginType: margin.Multi, amount: 1, err: errInvalidLeverage},
		{name: "no margin", a: asset.PerpetualContract, pair: perpetualPair, marginType: margin.NoMargin, amount: 1, err: margin.ErrMarginTypeUnsupported},
		{name: "cross margin on an isolated-only market", a: asset.PerpetualContract, pair: isolatedPair, marginType: margin.Multi, amount: 1, err: errCrossMarginUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ex.SetLeverage(t.Context(), tc.a, tc.pair, tc.marginType, tc.amount, order.UnknownSide)
			assert.ErrorIsf(t, err, tc.err, "SetLeverage should reject %s %s %s leverage %v", tc.a, tc.pair, tc.marginType, tc.amount)
		})
	}

	// The cases share ex and the action its server captures in order, as each checks the action it sent
	for _, tc := range []struct {
		name       string
		pair       currency.Pair
		marginType margin.Type
		amount     float64
		exp        string
	}{
		{name: "unset margin as cross", pair: perpetualPair, marginType: margin.Unset, amount: 10, exp: `{"type":"updateLeverage","asset":0,"isCross":true,"leverage":10}`},
		{name: "cross margin", pair: perpetualPair, marginType: margin.Multi, amount: 20, exp: `{"type":"updateLeverage","asset":0,"isCross":true,"leverage":20}`},
		{name: "isolated margin", pair: perpetualPair, marginType: margin.Isolated, amount: 40, exp: `{"type":"updateLeverage","asset":0,"isCross":false,"leverage":40}`},
		{name: "isolated-only market", pair: isolatedPair, marginType: margin.Isolated, amount: 3, exp: `{"type":"updateLeverage","asset":3,"isCross":false,"leverage":3}`},
		{name: "builder DEX market", pair: testBuilderPair, marginType: margin.Multi, amount: 30, exp: `{"type":"updateLeverage","asset":110000,"isCross":true,"leverage":30}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			action = ""
			require.NoErrorf(t, ex.SetLeverage(t.Context(), asset.PerpetualContract, tc.pair, tc.marginType, tc.amount, order.UnknownSide), "SetLeverage must not error for %s %s", tc.pair, tc.marginType)
			assert.JSONEqf(t, tc.exp, action, "SetLeverage should send the leverage of %s %s", tc.pair, tc.marginType)
		})
	}
	err := newTradingServerExchange(t, nil, respondWith(`{"status":"err","response":"leverage update failed"}`)).SetLeverage(t.Context(), asset.PerpetualContract, perpetualPair, margin.Multi, 1, order.UnknownSide)
	assert.ErrorIs(t, err, errActionResponse, "SetLeverage should return a rejected action")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if !mockTests || e.HTTPRecording {
		skipLiveWithoutPrivateKey(t, e)
	}
	// Setting the account's current margin mode and leverage back leaves a live account unchanged
	address, err := e.getWatchAddress(t.Context())
	require.NoError(t, err, "getWatchAddress must not error")
	current, err := e.GetActiveAssetData(t.Context(), address, testPerpetualMapping.coin)
	require.NoError(t, err, "GetActiveAssetData must not error")
	marginType := margin.Isolated
	if strings.EqualFold(current.Leverage.Type, "cross") {
		marginType = margin.Multi
	}
	assert.NoError(t, e.SetLeverage(t.Context(), asset.PerpetualContract, perpetualPair, marginType, float64(current.Leverage.Value), order.UnknownSide), "SetLeverage should set the account's current margin mode and leverage")
}

func TestGetLeverage(t *testing.T) {
	t.Parallel()
	_, err := e.GetLeverage(t.Context(), asset.Spot, spotPair, margin.Unset, order.UnknownSide)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetLeverage must reject spot")
	_, err = newTradingServerExchange(t, nil, nil).GetLeverage(t.Context(), asset.PerpetualContract, currency.EMPTYPAIR, margin.Unset, order.UnknownSide)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetLeverage must require a pair")
	unconfigured := new(Exchange)
	unconfigured.SetDefaults()
	unconfigured.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
	_, err = unconfigured.GetLeverage(t.Context(), asset.PerpetualContract, perpetualPair, margin.Unset, order.UnknownSide)
	require.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "GetLeverage must require an account address")

	// Serial: parallel cases would run after the GetLeverage calls that follow
	for _, tc := range []struct {
		name       string
		leverage   string
		marginType margin.Type
		exp        float64
		err        error
	}{
		{name: "cross leverage without a margin type", leverage: `{"type":"cross","value":20}`, marginType: margin.Unset, exp: 20},
		{name: "cross leverage as cross", leverage: `{"type":"cross","value":20}`, marginType: margin.Multi, exp: 20},
		{name: "cross leverage as isolated", leverage: `{"type":"cross","value":20}`, marginType: margin.Isolated, err: margin.ErrMarginTypeUnsupported},
		{name: "isolated leverage as isolated", leverage: `{"type":"isolated","value":5,"rawUsd":"-95.06"}`, marginType: margin.Isolated, exp: 5},
		{name: "isolated leverage without a margin type", leverage: `{"type":"isolated","value":5,"rawUsd":"-95.06"}`, marginType: margin.Unset, exp: 5},
		{name: "isolated leverage as cross", leverage: `{"type":"isolated","value":5,"rawUsd":"-95.06"}`, marginType: margin.Multi, err: margin.ErrMarginTypeUnsupported},
		{name: "portfolio margin", leverage: `{"type":"portfolio","value":5}`, marginType: margin.Unset, err: margin.ErrMarginTypeUnsupported},
		{name: "zero leverage", leverage: `{"type":"cross","value":0}`, marginType: margin.Unset, err: errInvalidLeverage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex := newTradingServerExchange(t, map[string]string{"activeAssetData": `{"user":"` + testAccountAddress + `","coin":"BTC","leverage":` + tc.leverage + `}`}, nil)
			value, err := ex.GetLeverage(t.Context(), asset.PerpetualContract, perpetualPair, tc.marginType, order.UnknownSide)
			if tc.err != nil {
				assert.ErrorIsf(t, err, tc.err, "GetLeverage should reject leverage %s as %s", tc.leverage, tc.marginType)
				return
			}
			require.NoErrorf(t, err, "GetLeverage must not error for leverage %s as %s", tc.leverage, tc.marginType)
			assert.Equalf(t, tc.exp, value, "GetLeverage should return leverage %s as %s", tc.leverage, tc.marginType)
		})
	}
	t.Run("a builder DEX's market", func(t *testing.T) {
		t.Parallel()
		ex := newTradingServerExchange(t, map[string]string{"activeAssetData:xyz:XYZ100": `{"user":"` + testAccountAddress + `","coin":"xyz:XYZ100","leverage":{"type":"isolated","value":5}}`}, nil)
		value, err := ex.GetLeverage(t.Context(), asset.PerpetualContract, testBuilderPair, margin.Unset, order.UnknownSide)
		require.NoError(t, err, "GetLeverage must ask for a market by Hyperliquid's name")
		assert.Equal(t, 5.0, value, "GetLeverage should return the account's leverage for the market")
	})
	failed := newUnavailableServerExchange(t)
	failed.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
	_, err = failed.GetLeverage(t.Context(), asset.PerpetualContract, perpetualPair, margin.Unset, order.UnknownSide)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetLeverage should return an asset data failure")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	value, err := e.GetLeverage(t.Context(), asset.PerpetualContract, perpetualPair, margin.Unset, order.UnknownSide)
	require.NoError(t, err, "GetLeverage must not error")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, 20.0, value, "GetLeverage should return the account's leverage")
	} else {
		assert.Positive(t, value, "GetLeverage should return the account's leverage")
	}
}

func TestGetLatestFundingRates(t *testing.T) {
	t.Parallel()
	_, err := e.GetLatestFundingRates(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetLatestFundingRates must reject a nil request")
	_, err = e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Spot})
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetLatestFundingRates must reject spot")
	_, err = e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.PerpetualContract, IncludePredictedRate: true})
	require.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetLatestFundingRates must reject predicted rates")

	rates, err := e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.PerpetualContract, Pair: perpetualPair})
	require.NoError(t, err, "GetLatestFundingRates must not error for a pair")
	require.Len(t, rates, 1, "GetLatestFundingRates must return the pair's rate")
	checked := rates[0].TimeChecked
	assert.WithinDuration(t, time.Now(), checked, time.Minute, "GetLatestFundingRates should time the check when it is made")
	exp := fundingrate.LatestRateResponse{
		Exchange:       e.Name,
		Asset:          asset.PerpetualContract,
		Pair:           perpetualPair,
		LatestRate:     fundingrate.Rate{Time: checked.Truncate(time.Hour), Rate: rates[0].LatestRate.Rate},
		TimeOfNextRate: checked.Truncate(time.Hour).Add(time.Hour),
		TimeChecked:    checked,
	}
	if mockTests && !e.HTTPRecording {
		exp.LatestRate.Rate = decimal.MustFromFloat(0.0000125)
	}
	assert.Equal(t, exp, rates[0], "GetLatestFundingRates should return the current hour's rate")

	rates, err = e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.PerpetualContract})
	require.NoError(t, err, "GetLatestFundingRates must not error for every pair")
	if mockTests && !e.HTTPRecording {
		require.NotEmpty(t, rates, "GetLatestFundingRates must return every market's rate")
		checked = rates[0].TimeChecked
		expRates := make([]fundingrate.LatestRateResponse, len(testPerpetualMappings))
		for i, rate := range []float64{0.0000125, 0.0000125, 0.0000125, 0.00000625, 0.00000625, 0.0000125} {
			expRates[i] = fundingrate.LatestRateResponse{
				Exchange:       e.Name,
				Asset:          asset.PerpetualContract,
				Pair:           testPerpetualMappings[i].pair,
				LatestRate:     fundingrate.Rate{Time: checked.Truncate(time.Hour), Rate: decimal.MustFromFloat(rate)},
				TimeOfNextRate: checked.Truncate(time.Hour).Add(time.Hour),
				TimeChecked:    checked,
			}
		}
		assert.Equal(t, expRates, rates, "GetLatestFundingRates should return every DEX's current rates")
	} else {
		assert.NotEmpty(t, rates, "GetLatestFundingRates should return every market's rate")
	}

	empty := newInfoServerExchange(t, map[string]string{"meta": `{"universe":[]}`}, nil)
	_, err = empty.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.PerpetualContract})
	assert.ErrorIs(t, err, fundingrate.ErrNoFundingRatesFound, "GetLatestFundingRates should report no markets")
	_, err = empty.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.PerpetualContract, Pair: perpetualPair})
	assert.ErrorIs(t, err, errPairMappingNotFound, "GetLatestFundingRates should report a pair without a market")
	failed := newUnavailableServerExchange(t)
	failed.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
	_, err = failed.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.PerpetualContract})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetLatestFundingRates should return a context failure")
	_, err = newUnavailableServerExchange(t).GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.PerpetualContract})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetLatestFundingRates should return a metadata failure")

	// ETH was delisted after the mappings were cached: Hyperliquid keeps it in the universe with a frozen context
	ethMapping := pairMapping{pair: currency.NewPair(currency.ETH, currency.USDC), coin: "ETH", assetID: 1, sizeDecimals: 4, maxLeverage: 25}
	delisted := newInfoServerExchange(t, map[string]string{"metaAndAssetCtxs": `[{"universe":[{"name":"BTC"},{"name":"ETH","isDelisted":true}]},[{"funding":"0.0000125","openInterest":"100"},{"funding":"0.0","openInterest":"0.0"}]]`}, nil)
	delisted.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping, ethMapping})
	rates, err = delisted.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.PerpetualContract})
	require.NoError(t, err, "GetLatestFundingRates must not error for every market once a cached market is delisted")
	require.Len(t, rates, 1, "GetLatestFundingRates must return the listed market's rate")
	assert.Equal(t, perpetualPair, rates[0].Pair, "GetLatestFundingRates should leave out a market delisted since the mappings were cached")
	_, err = delisted.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.PerpetualContract, Pair: ethMapping.pair})
	assert.ErrorIs(t, err, errAssetContextNotFound, "GetLatestFundingRates should report a requested market delisted since the mappings were cached")
}

func TestGetHistoricalFundingRates(t *testing.T) {
	t.Parallel()
	start, end := getTime()
	_, err := e.GetHistoricalFundingRates(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetHistoricalFundingRates must reject a nil request")
	// The cases share e, and parallel ones would run after the GetHistoricalFundingRates calls that follow
	for _, tc := range []struct {
		name string
		arg  fundingrate.HistoricalRatesRequest
		err  error
	}{
		{name: "spot", arg: fundingrate.HistoricalRatesRequest{Asset: asset.Spot}, err: asset.ErrNotSupported},
		{name: "no pair", arg: fundingrate.HistoricalRatesRequest{Asset: asset.PerpetualContract}, err: currency.ErrCurrencyPairEmpty},
		{name: "predicted rates", arg: fundingrate.HistoricalRatesRequest{Asset: asset.PerpetualContract, Pair: perpetualPair, IncludePredictedRate: true}, err: common.ErrFunctionNotSupported},
		{name: "account payments", arg: fundingrate.HistoricalRatesRequest{Asset: asset.PerpetualContract, Pair: perpetualPair, IncludePayments: true}, err: common.ErrFunctionNotSupported},
		{name: "start after end", arg: fundingrate.HistoricalRatesRequest{Asset: asset.PerpetualContract, Pair: perpetualPair, StartDate: end, EndDate: start}, err: common.ErrStartAfterEnd},
		{name: "payment currency other than the market's quote", arg: fundingrate.HistoricalRatesRequest{Asset: asset.PerpetualContract, Pair: perpetualPair, StartDate: start, EndDate: end, PaymentCurrency: currency.BTC}, err: asset.ErrNotSupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.GetHistoricalFundingRates(t.Context(), &tc.arg)
			assert.ErrorIsf(t, err, tc.err, "GetHistoricalFundingRates should reject %+v", tc.arg)
		})
	}

	result, err := e.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.PerpetualContract, Pair: perpetualPair, StartDate: start, EndDate: end, PaymentCurrency: currency.USDC})
	require.NoError(t, err, "GetHistoricalFundingRates must not error")
	if mockTests && !e.HTTPRecording {
		rates := []fundingrate.Rate{
			{Time: time.UnixMilli(1791255600057).UTC(), Rate: decimal.MustFromFloat(0.0000125)},
			{Time: time.UnixMilli(1791259200041).UTC(), Rate: decimal.MustFromFloat(-0.0000032)},
		}
		exp := &fundingrate.HistoricalRates{
			Exchange:        e.Name,
			Asset:           asset.PerpetualContract,
			Pair:            perpetualPair,
			StartDate:       start,
			EndDate:         end,
			LatestRate:      rates[1],
			FundingRates:    rates,
			PaymentCurrency: currency.USDC,
		}
		assert.Equal(t, exp, result, "GetHistoricalFundingRates should return every hourly rate in the range")
	} else {
		assert.NotEmpty(t, result.FundingRates, "GetHistoricalFundingRates should return rates")
	}

	pageStart := time.UnixMilli(mockStartTime).Add(-(maximumFundingHistoryCount + 2) * time.Hour)
	pageEnd := pageStart.Add((maximumFundingHistoryCount + 1) * time.Hour)
	var pages atomic.Int32
	paged := newInfoAnswerExchange(t, func(body *InfoRequest) string {
		number := pages.Add(1)
		// Capped, so a pager that stops advancing fails rather than requesting the same page until go test's timeout
		if number > 5 {
			assert.Fail(t, "GetHistoricalFundingRates should not request more than five funding pages")
			return ""
		}
		count := 2
		if number == 1 {
			count = 500
		}
		records := make([]string, 0, count)
		for i := range uint64(count) {
			records = append(records, fmt.Sprintf(`{"coin":"BTC","fundingRate":"0.0001","premium":"0.0","time":%d}`, body.StartTime+i*uint64(time.Hour/time.Millisecond)))
		}
		return "[" + strings.Join(records, ",") + "]"
	})
	paged.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
	result, err = paged.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.PerpetualContract, Pair: perpetualPair, StartDate: pageStart, EndDate: pageEnd})
	require.NoError(t, err, "GetHistoricalFundingRates must not error across pages")
	rate := decimal.MustFromFloat(0.0001)
	pagedRates := make([]fundingrate.Rate, 0, maximumFundingHistoryCount+2)
	for i := range maximumFundingHistoryCount {
		pagedRates = append(pagedRates, fundingrate.Rate{Time: pageStart.Add(time.Duration(i) * time.Hour).UTC(), Rate: rate})
	}
	// The server times the second page's rates from its start, a millisecond after the first page's last rate
	secondPage := pageStart.Add((maximumFundingHistoryCount-1)*time.Hour + time.Millisecond).UTC()
	pagedRates = append(pagedRates, fundingrate.Rate{Time: secondPage, Rate: rate}, fundingrate.Rate{Time: secondPage.Add(time.Hour), Rate: rate})
	assert.Equal(t, pagedRates, result.FundingRates, "GetHistoricalFundingRates should return every page's rates in order")
	assert.Equal(t, pagedRates[len(pagedRates)-1], result.LatestRate, "GetHistoricalFundingRates should take the latest rate from the last page")
	assert.Equal(t, int32(2), pages.Load(), "GetHistoricalFundingRates should request the next page after a full page")

	// early starts each page that many milliseconds before its request, so that a page repeats the last one's final rate
	rangeServerExchange := func(t *testing.T, early uint64) (ex *Exchange, requests func() []InfoRequest) {
		t.Helper()
		var mu sync.Mutex
		var received []InfoRequest
		ex = newInfoAnswerExchange(t, func(body *InfoRequest) string {
			mu.Lock()
			received = append(received, *body)
			number := len(received)
			mu.Unlock()
			// Capped, so a pager that stops advancing fails rather than requesting the same page until go test's timeout
			if number > 5 {
				assert.Fail(t, "GetHistoricalFundingRates should not request more than five funding pages")
				return ""
			}
			// Funding settles hourly from pageStart, and a page holds the records of the range up to the page size
			var records []string
			for recordTime := uint64(pageStart.UnixMilli()); recordTime <= body.EndTime && len(records) < maximumFundingHistoryCount; recordTime += uint64(time.Hour / time.Millisecond) {
				if recordTime >= body.StartTime-early {
					records = append(records, fmt.Sprintf(`{"coin":"BTC","fundingRate":"0.0001","premium":"0.0","time":%d}`, recordTime))
				}
			}
			return "[" + strings.Join(records, ",") + "]"
		})
		ex.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
		return ex, func() []InfoRequest {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(received)
		}
	}

	// A full page ending a millisecond before the end date leaves a request for the end date alone, whose bounds are
	// both inclusive, so it must be sent rather than rejected
	boundary, requests := rangeServerExchange(t, 0)
	boundaryEnd := pageStart.Add((maximumFundingHistoryCount-1)*time.Hour + time.Millisecond)
	result, err = boundary.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.PerpetualContract, Pair: perpetualPair, StartDate: pageStart, EndDate: boundaryEnd})
	require.NoError(t, err, "GetHistoricalFundingRates must not error when a full page ends a millisecond before the end date")
	assert.Equal(t, pagedRates[:maximumFundingHistoryCount], result.FundingRates, "GetHistoricalFundingRates should return the full page's rates")
	require.Len(t, requests(), 2, "GetHistoricalFundingRates must request the end date after the full page")
	assert.Equal(t, uint64(boundaryEnd.UnixMilli()), requests()[1].StartTime, "GetHistoricalFundingRates should start the last request at the end date")
	assert.Equal(t, uint64(boundaryEnd.UnixMilli()), requests()[1].EndTime, "GetHistoricalFundingRates should end the last request at the end date")

	t.Run("a payment currency in lower case", func(t *testing.T) {
		t.Parallel()
		ex, _ := rangeServerExchange(t, 0)
		rates, err := ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.PerpetualContract, Pair: perpetualPair, StartDate: pageStart, EndDate: pageStart.Add(time.Minute), PaymentCurrency: currency.NewCode("usdc")})
		require.NoError(t, err, "GetHistoricalFundingRates must accept the market's quote in lower case")
		assert.Equal(t, currency.USDC, rates.PaymentCurrency, "GetHistoricalFundingRates should return the market's quote")
	})
	t.Run("one rate fewer than a full page", func(t *testing.T) {
		t.Parallel()
		partial, partialRequests := rangeServerExchange(t, 0)
		rates, err := partial.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.PerpetualContract, Pair: perpetualPair, StartDate: pageStart, EndDate: pageStart.Add((maximumFundingHistoryCount-2)*time.Hour + 30*time.Minute)})
		require.NoError(t, err, "GetHistoricalFundingRates must not error for one rate fewer than a full page")
		assert.Equal(t, pagedRates[:maximumFundingHistoryCount-1], rates.FundingRates, "GetHistoricalFundingRates should return the page's rates")
		assert.Len(t, partialRequests(), 1, "GetHistoricalFundingRates should request nothing after a page that is not full")
	})
	t.Run("a full page ending on the end date", func(t *testing.T) {
		t.Parallel()
		full, fullRequests := rangeServerExchange(t, 0)
		rates, err := full.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.PerpetualContract, Pair: perpetualPair, StartDate: pageStart, EndDate: pageStart.Add((maximumFundingHistoryCount - 1) * time.Hour)})
		require.NoError(t, err, "GetHistoricalFundingRates must not error when a full page ends on the end date")
		assert.Equal(t, pagedRates[:maximumFundingHistoryCount], rates.FundingRates, "GetHistoricalFundingRates should return the full page's rates")
		assert.Len(t, fullRequests(), 1, "GetHistoricalFundingRates should request nothing after the end date")
	})
	t.Run("a single rate after the full page", func(t *testing.T) {
		t.Parallel()
		// A full page followed by a page holding the range's last rate alone, which must not be taken for a repeat
		single, singleRequests := rangeServerExchange(t, 0)
		singleEnd := pageStart.Add(maximumFundingHistoryCount * time.Hour)
		rates, err := single.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.PerpetualContract, Pair: perpetualPair, StartDate: pageStart, EndDate: singleEnd})
		require.NoError(t, err, "GetHistoricalFundingRates must not error when the last page holds a single rate")
		singleRates := append(slices.Clone(pagedRates[:maximumFundingHistoryCount]), fundingrate.Rate{Time: singleEnd.UTC(), Rate: rate})
		assert.Equal(t, singleRates, rates.FundingRates, "GetHistoricalFundingRates should keep a last page's single rate")
		assert.Equal(t, singleRates[len(singleRates)-1], rates.LatestRate, "GetHistoricalFundingRates should take the latest rate from a last page's single rate")
		assert.Len(t, singleRequests(), 2, "GetHistoricalFundingRates should read the single rate's page after the full page")
	})
	t.Run("a page that repeats the last one's final rate", func(t *testing.T) {
		t.Parallel()
		repeating, _ := rangeServerExchange(t, 1)
		_, err := repeating.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.PerpetualContract, Pair: perpetualPair, StartDate: pageStart, EndDate: pageEnd})
		assert.ErrorIs(t, err, errMalformedResponse, "GetHistoricalFundingRates should reject a page that repeats the last one's final rate")
	})

	builder := newTradingServerExchange(t, map[string]string{"fundingHistory:xyz:XYZ100": `[{"coin":"xyz:XYZ100","fundingRate":"0.0002","premium":"0.0001","time":` + strconv.FormatInt(pageStart.UnixMilli(), 10) + `}]`}, nil)
	builderPair := currency.NewPairWithDelimiter("xyz:XYZ100", "HYPE", "-")
	builder.setPairMappings(asset.PerpetualContract, []pairMapping{{pair: builderPair, coin: "xyz:XYZ100", dex: "xyz"}})
	builderRequest := &fundingrate.HistoricalRatesRequest{Asset: asset.PerpetualContract, Pair: currency.NewPair(builderPair.Base, builderPair.Quote), StartDate: pageStart, EndDate: pageEnd}
	result, err = builder.GetHistoricalFundingRates(t.Context(), builderRequest)
	require.NoError(t, err, "GetHistoricalFundingRates must not error for a builder DEX")
	assert.Equal(t, builderPair, result.Pair, "GetHistoricalFundingRates should return the market's own pair, not the caller's")
	assert.Equal(t, currency.HYPE, result.PaymentCurrency, "GetHistoricalFundingRates should pay funding in the DEX's collateral")
	builderRequest.PaymentCurrency = currency.USDC
	_, err = builder.GetHistoricalFundingRates(t.Context(), builderRequest)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "GetHistoricalFundingRates should reject a payment currency other than the DEX's collateral")

	record := `{"coin":"BTC","fundingRate":"0.0001","time":` + strconv.FormatInt(pageStart.UnixMilli(), 10) + `}`
	// Serial: parallel cases would run after the GetHistoricalFundingRates calls that follow
	for _, tc := range []struct {
		name    string
		history string
		err     error
	}{
		{name: "empty history", history: `[]`, err: fundingrate.ErrNoFundingRatesFound},
		{name: "oversized page", history: `[` + strings.Repeat(record+",", maximumFundingHistoryCount) + record + `]`, err: errUnexpectedResponseLength},
		{name: "page of another coin", history: `[{"coin":"ETH","fundingRate":"0.1","time":` + strconv.FormatInt(pageStart.UnixMilli(), 10) + `}]`, err: errMalformedResponse},
		{name: "repeated time", history: `[` + record + `,` + record + `]`, err: errMalformedResponse},
		{name: "record before the range", history: `[{"coin":"BTC","fundingRate":"0.1","time":` + strconv.FormatInt(pageStart.UnixMilli()-1, 10) + `}]`, err: errMalformedResponse},
		{name: "record outside the range", history: `[{"coin":"BTC","fundingRate":"0.1","time":` + strconv.FormatInt(pageEnd.Add(time.Hour).UnixMilli(), 10) + `}]`, err: errMalformedResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex := newTradingServerExchange(t, map[string]string{"fundingHistory": tc.history}, nil)
			_, err := ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.PerpetualContract, Pair: perpetualPair, StartDate: pageStart, EndDate: pageEnd})
			assert.ErrorIsf(t, err, tc.err, "GetHistoricalFundingRates should reject an %s", tc.name)
		})
	}
	_, err = newInfoServerExchange(t, map[string]string{"meta": `{"universe":[]}`}, nil).GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.PerpetualContract, Pair: perpetualPair, StartDate: pageStart, EndDate: pageEnd})
	assert.ErrorIs(t, err, errPairMappingNotFound, "GetHistoricalFundingRates should report a pair without a market")
	failed := newUnavailableServerExchange(t)
	failed.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
	_, err = failed.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.PerpetualContract, Pair: perpetualPair, StartDate: pageStart, EndDate: pageEnd})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetHistoricalFundingRates should return a history failure")
}

func TestGetOpenInterest(t *testing.T) {
	t.Parallel()
	_, err := e.GetOpenInterest(t.Context(), key.PairAsset{Base: spotPair.Base.Item, Quote: spotPair.Quote.Item, Asset: asset.Spot})
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetOpenInterest must reject spot")

	result, err := e.GetOpenInterest(t.Context(), key.PairAsset{Base: perpetualPair.Base.Item, Quote: perpetualPair.Quote.Item, Asset: asset.PerpetualContract})
	require.NoError(t, err, "GetOpenInterest must not error for a pair")
	require.Len(t, result, 1, "GetOpenInterest must return the pair's open interest")
	if mockTests && !e.HTTPRecording {
		exp := []futures.OpenInterest{{Key: key.NewExchangeAssetPair(e.Name, asset.PerpetualContract, perpetualPair), OpenInterest: 39310.43958}}
		assert.Equal(t, exp, result, "GetOpenInterest should return the pair's open interest")
	} else {
		assert.Positive(t, result[0].OpenInterest, "GetOpenInterest should return the pair's open interest")
	}
	t.Run("pairs of two DEXs", func(t *testing.T) {
		t.Parallel()
		ex := newInfoServerExchange(t, map[string]string{
			"metaAndAssetCtxs:xyz": `[{"universe":[{"name":"xyz:XYZ100"}]},[{"openInterest":"7148.95"}]]`,
			"metaAndAssetCtxs:":    `[{"universe":[{"name":"BTC"}]},[{"openInterest":"39310.43958"}]]`,
		}, nil)
		ex.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping, testBuilderMapping})
		interest, err := ex.GetOpenInterest(t.Context(),
			key.PairAsset{Base: testBuilderPair.Base.Item, Quote: testBuilderPair.Quote.Item, Asset: asset.PerpetualContract},
			key.PairAsset{Base: perpetualPair.Base.Item, Quote: perpetualPair.Quote.Item, Asset: asset.PerpetualContract})
		require.NoError(t, err, "GetOpenInterest must not error for two pairs")
		exp := []futures.OpenInterest{
			{Key: key.NewExchangeAssetPair(ex.Name, asset.PerpetualContract, testBuilderPair), OpenInterest: 7148.95},
			{Key: key.NewExchangeAssetPair(ex.Name, asset.PerpetualContract, perpetualPair), OpenInterest: 39310.43958},
		}
		assert.Equal(t, exp, interest, "GetOpenInterest should return each pair's open interest, in the order asked for")
	})
	perpetual := key.PairAsset{Base: perpetualPair.Base.Item, Quote: perpetualPair.Quote.Item, Asset: asset.PerpetualContract}
	spot := key.PairAsset{Base: spotPair.Base.Item, Quote: spotPair.Quote.Item, Asset: asset.Spot}
	for name, requested := range map[string][]key.PairAsset{
		"a spot pair after a perpetual one":  {perpetual, spot},
		"a spot pair before a perpetual one": {spot, perpetual},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := e.GetOpenInterest(t.Context(), requested...)
			assert.ErrorIs(t, err, asset.ErrNotSupported, "GetOpenInterest should reject spot wherever it is listed")
		})
	}
	result, err = e.GetOpenInterest(t.Context())
	require.NoError(t, err, "GetOpenInterest must not error for every pair")
	if mockTests && !e.HTTPRecording {
		exp := make([]futures.OpenInterest, len(testPerpetualMappings))
		for i, openInterest := range []float64{39310.43958, 1184127.1915999996, 1250, 7148.95, 133465.102, 1520.5} {
			exp[i] = futures.OpenInterest{Key: key.NewExchangeAssetPair(e.Name, asset.PerpetualContract, testPerpetualMappings[i].pair), OpenInterest: openInterest}
		}
		assert.Equal(t, exp, result, "GetOpenInterest should return every DEX's active markets")
	} else {
		assert.NotEmpty(t, result, "GetOpenInterest should return every market's open interest")
	}

	empty := newInfoServerExchange(t, map[string]string{"meta": `{"universe":[]}`}, nil)
	result, err = empty.GetOpenInterest(t.Context())
	require.NoError(t, err, "GetOpenInterest must not error without markets")
	assert.Empty(t, result, "GetOpenInterest should return nothing without markets")
	_, err = empty.GetOpenInterest(t.Context(), key.PairAsset{Base: perpetualPair.Base.Item, Quote: perpetualPair.Quote.Item, Asset: asset.PerpetualContract})
	assert.ErrorIs(t, err, errPairMappingNotFound, "GetOpenInterest should report a pair without a market")
	failed := newUnavailableServerExchange(t)
	failed.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
	_, err = failed.GetOpenInterest(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetOpenInterest should return a context failure")
	_, err = newUnavailableServerExchange(t).GetOpenInterest(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetOpenInterest should return a metadata failure")

	// ETH was delisted after the mappings were cached: Hyperliquid keeps it in the universe with a frozen context
	ethMapping := pairMapping{pair: currency.NewPair(currency.ETH, currency.USDC), coin: "ETH", assetID: 1, sizeDecimals: 4, maxLeverage: 25}
	delisted := newInfoServerExchange(t, map[string]string{"metaAndAssetCtxs": `[{"universe":[{"name":"BTC"},{"name":"ETH","isDelisted":true}]},[{"funding":"0.0000125","openInterest":"100"},{"funding":"0.0","openInterest":"0.0"}]]`}, nil)
	delisted.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping, ethMapping})
	result, err = delisted.GetOpenInterest(t.Context())
	require.NoError(t, err, "GetOpenInterest must not error for every market once a cached market is delisted")
	assert.Equal(t, []futures.OpenInterest{{Key: key.NewExchangeAssetPair(delisted.Name, asset.PerpetualContract, perpetualPair), OpenInterest: 100}}, result, "GetOpenInterest should leave out a market delisted since the mappings were cached")
	_, err = delisted.GetOpenInterest(t.Context(), key.PairAsset{Base: currency.ETH.Item, Quote: currency.USDC.Item, Asset: asset.PerpetualContract})
	assert.ErrorIs(t, err, errAssetContextNotFound, "GetOpenInterest should report a requested market delisted since the mappings were cached")
	_, err = delisted.GetOpenInterest(t.Context(), key.PairAsset{Base: currency.BTC.Item, Quote: currency.USDC.Item, Asset: asset.PerpetualContract}, key.PairAsset{Base: currency.ETH.Item, Quote: currency.USDC.Item, Asset: asset.PerpetualContract})
	assert.ErrorIs(t, err, errAssetContextNotFound, "GetOpenInterest should report a requested market delisted since the mappings were cached beside a listed one")
}

//nolint:tparallel // The cases share their fixtures in order, before the buildOrderRequest calls that follow them
func TestBuildOrderRequest(t *testing.T) {
	t.Parallel()
	ex := newTradingServerExchange(t, map[string]string{"allMids": `{"BTC":"100","@107":"10"}`, "allMids:xyz": `{"xyz:XYZ100":"50"}`}, nil)
	// The cases share ex and its server in order, so each also checks that a build keeps nothing from the last
	for _, tc := range []struct {
		name         string
		pair         currency.Pair
		a            asset.Item
		orderType    order.Type
		side         order.Side
		timeInForce  order.TimeInForce
		amount       float64
		price        float64
		triggerPrice float64
		slippage     float64
		reduceOnly   bool
		exp          OrderRequest
	}{
		{
			name: "limit", pair: perpetualPair, a: asset.PerpetualContract, orderType: order.Limit, side: order.Buy, timeInForce: order.GoodTillCancel, amount: 0.12345, price: 100.5, reduceOnly: true,
			exp: OrderRequest{Asset: 0, IsBuy: true, Price: 100.5, Size: 0.12345, ReduceOnly: true, Limit: &LimitOrderType{TimeInForce: TimeInForceGTC}, ClientOrderID: testClientOrderID},
		},
		{
			name: "spot limit with more price decimals than a perpetual's", pair: spotPair, a: asset.Spot, orderType: order.Limit, side: order.Buy, timeInForce: order.GoodTillCancel, amount: 1, price: 0.012345,
			exp: OrderRequest{Asset: 10107, IsBuy: true, Price: 0.012345, Size: 1, Limit: &LimitOrderType{TimeInForce: TimeInForceGTC}, ClientOrderID: testClientOrderID},
		},
		{
			name: "market buy", pair: perpetualPair, a: asset.PerpetualContract, orderType: order.Market, side: order.Buy, amount: 0.1, slippage: 0.01,
			exp: OrderRequest{IsBuy: true, Price: 101, Size: 0.1, Limit: &LimitOrderType{TimeInForce: TimeInForceIOC}, ClientOrderID: testClientOrderID},
		},
		{
			name: "market sell", pair: spotPair, a: asset.Spot, orderType: order.Market, side: order.Sell, amount: 1, slippage: 0.01,
			exp: OrderRequest{Asset: 10107, Price: 9.9, Size: 1, Limit: &LimitOrderType{TimeInForce: TimeInForceIOC}, ClientOrderID: testClientOrderID},
		},
		{
			name: "market buy between ticks", pair: perpetualPair, a: asset.PerpetualContract, orderType: order.Market, side: order.Buy, amount: 0.1, slippage: 0.0123,
			exp: OrderRequest{IsBuy: true, Price: 101.2, Size: 0.1, Limit: &LimitOrderType{TimeInForce: TimeInForceIOC}, ClientOrderID: testClientOrderID},
		},
		{
			name: "market sell between ticks", pair: perpetualPair, a: asset.PerpetualContract, orderType: order.Market, side: order.Sell, amount: 0.1, slippage: 0.0123,
			exp: OrderRequest{Price: 98.8, Size: 0.1, Limit: &LimitOrderType{TimeInForce: TimeInForceIOC}, ClientOrderID: testClientOrderID},
		},
		{
			name: "builder DEX market", pair: testBuilderPair, a: asset.PerpetualContract, orderType: order.Market, side: order.Buy, amount: 1, slippage: 0.01,
			exp: OrderRequest{Asset: 110000, IsBuy: true, Price: 50.5, Size: 1, Limit: &LimitOrderType{TimeInForce: TimeInForceIOC}, ClientOrderID: testClientOrderID},
		},
		{
			name: "stop market", pair: perpetualPair, a: asset.PerpetualContract, orderType: order.StopMarket, side: order.Sell, amount: 0.1, triggerPrice: 90, slippage: 0.1, reduceOnly: true,
			exp: OrderRequest{Price: 81, Size: 0.1, ReduceOnly: true, Trigger: &TriggerOrderType{IsMarket: true, TriggerPrice: 90, TakeProfitStopLoss: TriggerStopLoss}, ClientOrderID: testClientOrderID},
		},
		{
			name: "stop market between ticks", pair: perpetualPair, a: asset.PerpetualContract, orderType: order.StopMarket, side: order.Sell, amount: 0.1, triggerPrice: 90, slippage: 0.0123, reduceOnly: true,
			exp: OrderRequest{Price: 88.9, Size: 0.1, ReduceOnly: true, Trigger: &TriggerOrderType{IsMarket: true, TriggerPrice: 90, TakeProfitStopLoss: TriggerStopLoss}, ClientOrderID: testClientOrderID},
		},
		{
			name: "stop market buy between ticks", pair: perpetualPair, a: asset.PerpetualContract, orderType: order.StopMarket, side: order.Buy, amount: 0.1, triggerPrice: 110, slippage: 0.0123,
			exp: OrderRequest{IsBuy: true, Price: 111.3, Size: 0.1, Trigger: &TriggerOrderType{IsMarket: true, TriggerPrice: 110, TakeProfitStopLoss: TriggerStopLoss}, ClientOrderID: testClientOrderID},
		},
		{
			name: "stop market that may open a position", pair: perpetualPair, a: asset.PerpetualContract, orderType: order.StopMarket, side: order.Buy, amount: 0.1, triggerPrice: 110, slippage: 0.1,
			exp: OrderRequest{IsBuy: true, Price: 121, Size: 0.1, Trigger: &TriggerOrderType{IsMarket: true, TriggerPrice: 110, TakeProfitStopLoss: TriggerStopLoss}, ClientOrderID: testClientOrderID},
		},
		{
			name: "stop market with a price bound", pair: perpetualPair, a: asset.PerpetualContract, orderType: order.StopMarket, side: order.Buy, amount: 0.1, price: 120, triggerPrice: 110,
			exp: OrderRequest{IsBuy: true, Price: 120, Size: 0.1, Trigger: &TriggerOrderType{IsMarket: true, TriggerPrice: 110, TakeProfitStopLoss: TriggerStopLoss}, ClientOrderID: testClientOrderID},
		},
		{
			name: "take profit", pair: perpetualPair, a: asset.PerpetualContract, orderType: order.TakeProfit, side: order.Buy, amount: 0.1, price: 111, triggerPrice: 110, reduceOnly: true,
			exp: OrderRequest{IsBuy: true, Price: 111, Size: 0.1, ReduceOnly: true, Trigger: &TriggerOrderType{TriggerPrice: 110, TakeProfitStopLoss: TriggerTakeProfit}, ClientOrderID: testClientOrderID},
		},
		{
			name: "take profit limit", pair: perpetualPair, a: asset.PerpetualContract, orderType: order.TakeProfitLimit, side: order.Buy, amount: 0.1, price: 111, triggerPrice: 110, reduceOnly: true,
			exp: OrderRequest{IsBuy: true, Price: 111, Size: 0.1, ReduceOnly: true, Trigger: &TriggerOrderType{TriggerPrice: 110, TakeProfitStopLoss: TriggerTakeProfit}, ClientOrderID: testClientOrderID},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, _, err := ex.buildOrderRequest(t.Context(), tc.pair, tc.a, tc.orderType, tc.side, tc.timeInForce, tc.amount, tc.price, tc.triggerPrice, tc.slippage, tc.reduceOnly, strings.ToUpper(testClientOrderID[:2])+testClientOrderID[2:])
			require.NoErrorf(t, err, "buildOrderRequest must not error for a %s order", tc.name)
			assert.Equalf(t, tc.exp, result, "buildOrderRequest should build the %s order", tc.name)
		})
	}

	// An unavailable server fails every request and no market is cached, so these errors prove the parameters are
	// checked before the market lookup. The cases share unavailable in order, and parallel ones would run after the
	// buildOrderRequest calls that follow
	unavailable := newUnavailableServerExchange(t)
	for _, tc := range []struct {
		name      string
		a         asset.Item
		orderType order.Type
		clientID  string
		err       error
	}{
		{name: "invalid client order ID", a: asset.PerpetualContract, orderType: order.Limit, clientID: "invalid", err: errClientOrderIDInvalid},
		{name: "spot trigger", a: asset.Spot, orderType: order.StopLimit, err: errTriggerOrderPerpetualOnly},
		{name: "unsupported type", a: asset.PerpetualContract, orderType: order.TrailingStop, err: order.ErrUnsupportedOrderType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := unavailable.buildOrderRequest(t.Context(), perpetualPair, tc.a, tc.orderType, order.Buy, order.UnknownTIF, 1, 1, 1, 0, false, tc.clientID)
			assert.ErrorIsf(t, err, tc.err, "buildOrderRequest should reject a %s before looking up the market", tc.name)
		})
	}

	// The cases share ex and its server in order, so each also checks that a build keeps nothing from the last
	for _, tc := range []struct {
		name         string
		pair         currency.Pair
		orderType    order.Type
		amount       float64
		price        float64
		triggerPrice float64
		slippage     float64
		err          error
	}{
		{name: "pair without a market", pair: currency.NewPair(currency.SOL, currency.USDC), orderType: order.Limit, amount: 1, price: 1, err: errPairMappingNotFound},
		{name: "size beyond the market's precision", pair: perpetualPair, orderType: order.Limit, amount: 0.000001, price: 1, err: errSizePrecision},
		{name: "price beyond the market's precision", pair: perpetualPair, orderType: order.Limit, amount: 1, price: 100.55, err: errPricePrecision},
		{name: "limit without a price", pair: perpetualPair, orderType: order.Limit, amount: 1, err: errInvalidMarketPrice},
		{name: "trigger price beyond the market's precision", pair: perpetualPair, orderType: order.StopMarket, amount: 1, triggerPrice: 100.55, slippage: 0.1, err: errPricePrecision},
		{name: "unbounded trigger market price", pair: perpetualPair, orderType: order.StopMarket, amount: 1, triggerPrice: math.MaxFloat64, slippage: 0.9, err: errInvalidMarketPrice},
		{name: "trigger limit without price", pair: perpetualPair, orderType: order.StopLimit, amount: 1, triggerPrice: 100, err: errOrderPriceInvalid},
		{name: "take profit limit without price", pair: perpetualPair, orderType: order.TakeProfitLimit, amount: 1, triggerPrice: 100, err: errOrderPriceInvalid},
		{name: "take profit limit without trigger price", pair: perpetualPair, orderType: order.TakeProfitLimit, amount: 1, price: 100, err: errTriggerPriceRequired},
		{name: "take profit limit price beyond the market's precision", pair: perpetualPair, orderType: order.TakeProfitLimit, amount: 1, price: 100.55, triggerPrice: 100, err: errPricePrecision},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := ex.buildOrderRequest(t.Context(), tc.pair, asset.PerpetualContract, tc.orderType, order.Buy, order.UnknownTIF, tc.amount, tc.price, tc.triggerPrice, tc.slippage, false, "")
			assert.ErrorIsf(t, err, tc.err, "buildOrderRequest should reject a %s", tc.name)
		})
	}

	// Serial: parallel cases would run after the buildOrderRequest calls that follow
	for _, mids := range []string{`{}`, `{"BTC":"0"}`} {
		t.Run("mid prices "+mids, func(t *testing.T) {
			_, _, err := newTradingServerExchange(t, map[string]string{"allMids": mids}, nil).buildOrderRequest(t.Context(), perpetualPair, asset.PerpetualContract, order.Market, order.Buy, order.UnknownTIF, 1, 0, 0, 0.01, false, "")
			assert.ErrorIsf(t, err, errMarketMidPriceNotFound, "buildOrderRequest should reject mid prices %s", mids)
		})
	}
	t.Run("a mid price below 1", func(t *testing.T) {
		low := newTradingServerExchange(t, map[string]string{"allMids": `{"@107":"0.005"}`}, nil)
		result, _, err := low.buildOrderRequest(t.Context(), spotPair, asset.Spot, order.Market, order.Buy, order.UnknownTIF, 1, 0, 0, 0.01, false, "")
		require.NoError(t, err, "buildOrderRequest must not error for a mid price below 1")
		assert.Equal(t, 0.00505, result.Price, "buildOrderRequest should bound the order by the slippage from a mid price below 1")
	})
	failed := newUnavailableServerExchange(t)
	failed.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
	_, _, err := failed.buildOrderRequest(t.Context(), perpetualPair, asset.PerpetualContract, order.Market, order.Buy, order.UnknownTIF, 1, 0, 0, 0.01, false, "")
	assert.ErrorIs(t, err, request.ErrBadStatus, "buildOrderRequest should return a mid price failure")
	delisted := newInfoServerExchange(t, map[string]string{"meta": `{"universe":[{"name":"BTC","szDecimals":5},{"name":"MATIC","szDecimals":1,"isDelisted":true}]}`}, nil)
	_, _, err = delisted.buildOrderRequest(t.Context(), testDelistedMapping.pair, asset.PerpetualContract, order.Limit, order.Buy, order.GoodTillCancel, 10, 0.4, 0, 0, false, "")
	assert.ErrorIs(t, err, errMarketDelisted, "buildOrderRequest should refuse an order on a delisted market")
	unpriceable := newTradingServerExchange(t, map[string]string{"allMids": `{"BTC":"100"}`}, nil)
	unpriceable.setPairMappings(asset.PerpetualContract, []pairMapping{{pair: perpetualPair, coin: "BTC", sizeDecimals: 7}})
	_, _, err = unpriceable.buildOrderRequest(t.Context(), perpetualPair, asset.PerpetualContract, order.Market, order.Buy, order.UnknownTIF, 1, 0, 0, 0.01, false, "")
	assert.ErrorIs(t, err, errSizePrecision, "buildOrderRequest should reject a market whose size decimals leave no price decimals")
}

func TestValidateOrderType(t *testing.T) {
	t.Parallel()
	triggers := []order.Type{order.Stop, order.StopLimit, order.StopMarket, order.TakeProfit, order.TakeProfitLimit, order.TakeProfitMarket}
	accepted := map[order.Type][]order.TimeInForce{
		order.Limit:  {order.UnknownTIF, order.GoodTillCancel, order.ImmediateOrCancel, order.PostOnly, order.GoodTillCancel | order.PostOnly},
		order.Market: {order.UnknownTIF, order.ImmediateOrCancel},
	}
	for _, orderType := range triggers {
		accepted[orderType] = []order.TimeInForce{order.UnknownTIF, order.GoodTillCancel}
	}
	unsupported := []order.Type{order.TrailingStop, order.TrailingStopLimit, order.OCO, order.Bracket, order.ConditionalStop, order.Trigger, order.TWAP, order.Chase, order.OptimalLimit, order.MarketMakerProtection, order.LimitMaker, order.IOS, order.Liquidation, order.AnyType}
	timesInForce := []order.TimeInForce{
		order.UnknownTIF, order.GoodTillCancel, order.GoodTillDay, order.GoodTillTime, order.GoodTillCrossing, order.FillOrKill, order.ImmediateOrCancel, order.PostOnly, order.StopOrReduce,
		order.GoodTillCancel | order.PostOnly, order.GoodTillTime | order.PostOnly,
	}
	for _, orderType := range slices.Concat([]order.Type{order.Limit, order.Market}, triggers, unsupported) {
		for _, a := range []asset.Item{asset.Spot, asset.PerpetualContract} {
			for _, timeInForce := range timesInForce {
				t.Run(fmt.Sprintf("%s %s %q", a, orderType, timeInForce), func(t *testing.T) {
					t.Parallel()
					var exp error
					spotTrigger := a == asset.Spot && slices.Contains(triggers, orderType)
					switch {
					case accepted[orderType] == nil, spotTrigger:
						exp = order.ErrUnsupportedOrderType
					case !slices.Contains(accepted[orderType], timeInForce):
						exp = order.ErrUnsupportedTimeInForce
					}
					err := validateOrderType(a, orderType, timeInForce)
					assert.ErrorIs(t, err, exp, "validateOrderType should return the expected error")
					if spotTrigger {
						assert.ErrorIs(t, err, errTriggerOrderPerpetualOnly, "validateOrderType should say that trigger orders are for perpetuals only")
					}
				})
			}
		}
	}
}

func TestValidateOrderParameters(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		a            asset.Item
		orderType    order.Type
		timeInForce  order.TimeInForce
		price        float64
		triggerPrice float64
		slippage     float64
		clientID     string
		err          error
	}{
		{name: "limit", a: asset.Spot, orderType: order.Limit, timeInForce: order.PostOnly, price: 1, clientID: testClientOrderID},
		{name: "market", a: asset.Spot, orderType: order.Market, slippage: 0.5},
		{name: "IOC market", a: asset.Spot, orderType: order.Market, timeInForce: order.ImmediateOrCancel, slippage: 0.5},
		{name: "FOK market", a: asset.Spot, orderType: order.Market, timeInForce: order.FillOrKill, slippage: 0.5, err: order.ErrUnsupportedTimeInForce},
		{name: "GTC market", a: asset.Spot, orderType: order.Market, timeInForce: order.GoodTillCancel, slippage: 0.5, err: order.ErrUnsupportedTimeInForce},
		{name: "post-only market", a: asset.Spot, orderType: order.Market, timeInForce: order.PostOnly, slippage: 0.5, err: order.ErrUnsupportedTimeInForce},
		{name: "trigger market", a: asset.PerpetualContract, orderType: order.StopMarket, triggerPrice: 1, slippage: 0.5},
		{name: "trigger market with a limit price", a: asset.PerpetualContract, orderType: order.TakeProfitMarket, price: 2, triggerPrice: 1},
		{name: "trigger limit", a: asset.PerpetualContract, orderType: order.StopLimit, price: 2, triggerPrice: 1},
		{name: "GTC trigger limit", a: asset.PerpetualContract, orderType: order.TakeProfit, timeInForce: order.GoodTillCancel, price: 2, triggerPrice: 1},
		{name: "GTC take profit limit at its trigger price", a: asset.PerpetualContract, orderType: order.TakeProfitLimit, timeInForce: order.GoodTillCancel, price: 1, triggerPrice: 1},
		{name: "IOC trigger market", a: asset.PerpetualContract, orderType: order.StopMarket, timeInForce: order.ImmediateOrCancel, triggerPrice: 1, slippage: 0.5, err: order.ErrUnsupportedTimeInForce},
		{name: "FOK trigger limit", a: asset.PerpetualContract, orderType: order.StopLimit, timeInForce: order.FillOrKill, price: 2, triggerPrice: 1, err: order.ErrUnsupportedTimeInForce},
		{name: "post-only trigger limit", a: asset.PerpetualContract, orderType: order.TakeProfit, timeInForce: order.PostOnly, price: 2, triggerPrice: 1, err: order.ErrUnsupportedTimeInForce},
		{name: "post-only take profit limit", a: asset.PerpetualContract, orderType: order.TakeProfitLimit, timeInForce: order.PostOnly, price: 2, triggerPrice: 1, err: order.ErrUnsupportedTimeInForce},
		{name: "invalid client order ID", a: asset.Spot, orderType: order.Limit, price: 1, clientID: "invalid", err: errClientOrderIDInvalid},
		{name: "negative price", a: asset.Spot, orderType: order.Limit, price: -1, err: errInvalidMarketPrice},
		{name: "NaN price", a: asset.Spot, orderType: order.Limit, price: math.NaN(), err: errInvalidMarketPrice},
		{name: "infinite price", a: asset.Spot, orderType: order.Limit, price: math.Inf(1), err: errInvalidMarketPrice},
		{name: "limit trigger price", a: asset.Spot, orderType: order.Limit, price: 1, triggerPrice: 2, err: errRiskManagementUnsupported},
		{name: "unsupported time in force", a: asset.Spot, orderType: order.Limit, timeInForce: order.FillOrKill, price: 1, err: order.ErrUnsupportedTimeInForce},
		{name: "market trigger price", a: asset.Spot, orderType: order.Market, triggerPrice: 2, slippage: 0.5, err: errRiskManagementUnsupported},
		{name: "zero slippage", a: asset.Spot, orderType: order.Market, err: errSlippageTolerance},
		{name: "negative slippage", a: asset.Spot, orderType: order.Market, slippage: -0.5, err: errSlippageTolerance},
		{name: "whole slippage", a: asset.Spot, orderType: order.Market, slippage: 1, err: errSlippageTolerance},
		{name: "slippage above 1", a: asset.Spot, orderType: order.Market, slippage: 1.5, err: errSlippageTolerance},
		{name: "NaN slippage", a: asset.Spot, orderType: order.Market, slippage: math.NaN(), err: errSlippageTolerance},
		{name: "spot trigger", a: asset.Spot, orderType: order.StopMarket, triggerPrice: 1, slippage: 0.5, err: errTriggerOrderPerpetualOnly},
		{name: "spot take profit limit", a: asset.Spot, orderType: order.TakeProfitLimit, price: 2, triggerPrice: 1, err: errTriggerOrderPerpetualOnly},
		{name: "NaN trigger price", a: asset.PerpetualContract, orderType: order.StopLimit, price: 1, triggerPrice: math.NaN(), err: errInvalidMarketPrice},
		{name: "missing trigger price", a: asset.PerpetualContract, orderType: order.StopLimit, price: 1, err: errTriggerPriceRequired},
		{name: "stop limit without a limit price", a: asset.PerpetualContract, orderType: order.StopLimit, triggerPrice: 1, err: errOrderPriceInvalid},
		{name: "take profit without a limit price", a: asset.PerpetualContract, orderType: order.TakeProfit, triggerPrice: 1, slippage: 0.5, err: errOrderPriceInvalid},
		{name: "take profit limit without a limit price", a: asset.PerpetualContract, orderType: order.TakeProfitLimit, triggerPrice: 1, err: errOrderPriceInvalid},
		{name: "trigger market without slippage", a: asset.PerpetualContract, orderType: order.Stop, triggerPrice: 1, err: errSlippageTolerance},
		{name: "unsupported type", a: asset.PerpetualContract, orderType: order.TrailingStop, price: 1, err: order.ErrUnsupportedOrderType},
		{name: "bracket", a: asset.PerpetualContract, orderType: order.Bracket, price: 2, triggerPrice: 1, err: order.ErrUnsupportedOrderType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := validateOrderParameters(tc.a, tc.orderType, tc.timeInForce, tc.price, tc.triggerPrice, tc.slippage, tc.clientID)
			assert.ErrorIsf(t, err, tc.err, "validateOrderParameters should return the expected error for a %s", tc.name)
		})
	}
}

func TestIsOutcomeCoin(t *testing.T) {
	t.Parallel()
	for coin, exp := range map[string]bool{
		"#85440":     true,
		"BTC":        false,
		"@107":       false,
		"xyz:XYZ100": false,
	} {
		t.Run(subtestName(coin), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, isOutcomeCoin(coin), "isOutcomeCoin should report whether %s is an outcome market", coin)
		})
	}
}

func TestIsMarketTriggerOrder(t *testing.T) {
	t.Parallel()
	for orderType, exp := range map[order.Type]bool{
		order.Stop:             true,
		order.StopMarket:       true,
		order.TakeProfitMarket: true,
		order.StopLimit:        false,
		order.TakeProfit:       false,
		order.TakeProfitLimit:  false,
		order.Market:           false,
	} {
		t.Run(orderType.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, isMarketTriggerOrder(orderType), "isMarketTriggerOrder should report whether a %s executes at market", orderType)
		})
	}
}

func TestBuildOrderRequests(t *testing.T) {
	t.Parallel()
	ex := newTradingServerExchange(t, nil, nil)
	submit := testLimitSubmission(ex.Name, 0.1, 100)
	parent := OrderRequest{IsBuy: true, Price: 100, Size: 0.1, Limit: &LimitOrderType{TimeInForce: TimeInForceGTC}, ClientOrderID: testClientOrderID}
	orders, mapping, grouping, err := ex.buildOrderRequests(t.Context(), submit)
	require.NoError(t, err, "buildOrderRequests must not error")
	assert.Equal(t, []OrderRequest{parent}, orders, "buildOrderRequests should build the order")
	assert.Equal(t, testPerpetualMapping, mapping, "buildOrderRequests should return the market's mapping")
	assert.Equal(t, GroupingNone, grouping, "buildOrderRequests should not group an order without children")

	t.Run("spot order", func(t *testing.T) {
		t.Parallel()
		spot := testLimitSubmission(ex.Name, 0.1, 100)
		spot.Pair, spot.AssetType = spotPair, asset.Spot
		requests, mapping, _, err := ex.buildOrderRequests(t.Context(), spot)
		require.NoError(t, err, "buildOrderRequests must not error for a spot order")
		exp := parent
		exp.Asset = 10107
		assert.Equal(t, []OrderRequest{exp}, requests, "buildOrderRequests should build the spot order")
		assert.Equal(t, testSpotMapping, mapping, "buildOrderRequests should return the spot market's mapping")
	})

	grouped := *submit
	grouped.RiskManagementModes = order.RiskManagementModes{
		Mode:       GroupingNormalTPSL,
		TakeProfit: order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 110, OrderType: order.Market},
		StopLoss:   order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 90, LimitPrice: 89, OrderType: order.StopLimit},
	}
	orders, _, grouping, err = ex.buildOrderRequests(t.Context(), &grouped)
	require.NoError(t, err, "buildOrderRequests must not error with children")
	exp := []OrderRequest{
		parent,
		{Price: 99, Size: 0.1, ReduceOnly: true, Trigger: &TriggerOrderType{IsMarket: true, TriggerPrice: 110, TakeProfitStopLoss: TriggerTakeProfit}},
		{Price: 89, Size: 0.1, ReduceOnly: true, Trigger: &TriggerOrderType{TriggerPrice: 90, TakeProfitStopLoss: TriggerStopLoss}},
	}
	assert.Equal(t, exp, orders, "buildOrderRequests should add reduce-only children on the opposite side, bounding a market child by the default slippage")
	assert.Equal(t, GroupingNormalTPSL, grouping, "buildOrderRequests should group children with their parent")

	short := grouped
	short.Side = order.Sell
	short.RiskManagementModes.TakeProfit = order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 90, LimitPrice: 91, OrderType: order.TakeProfit}
	short.RiskManagementModes.StopLoss = order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 110, OrderType: order.Stop}
	orders, _, _, err = ex.buildOrderRequests(t.Context(), &short)
	require.NoError(t, err, "buildOrderRequests must not error for a short parent")
	exp = []OrderRequest{
		{Price: 100, Size: 0.1, Limit: &LimitOrderType{TimeInForce: TimeInForceGTC}, ClientOrderID: testClientOrderID},
		{IsBuy: true, Price: 91, Size: 0.1, ReduceOnly: true, Trigger: &TriggerOrderType{TriggerPrice: 90, TakeProfitStopLoss: TriggerTakeProfit}},
		{IsBuy: true, Price: 121, Size: 0.1, ReduceOnly: true, Trigger: &TriggerOrderType{IsMarket: true, TriggerPrice: 110, TakeProfitStopLoss: TriggerStopLoss}},
	}
	assert.Equal(t, exp, orders, "buildOrderRequests should add buying children to a short parent")
	for side, parent := range map[order.Side]order.Submit{order.Bid: grouped, order.Long: grouped, order.Ask: short, order.Short: short} {
		t.Run("children of a "+side.String()+" order", func(t *testing.T) {
			t.Parallel()
			plain, _, _, err := ex.buildOrderRequests(t.Context(), &parent)
			require.NoErrorf(t, err, "buildOrderRequests must not error for a %s", parent.Side)
			parent.Side = side
			requests, _, _, err := ex.buildOrderRequests(t.Context(), &parent)
			require.NoErrorf(t, err, "buildOrderRequests must not error for a %s", side)
			assert.Equalf(t, plain, requests, "buildOrderRequests should build a %s and its children as it does for a buy or a sell", side)
		})
	}
	// Serial, as it reads the expected orders that the calls after it replace
	t.Run("take profit limit child", func(t *testing.T) {
		limited := short
		limited.RiskManagementModes.TakeProfit.OrderType = order.TakeProfitLimit
		requests, _, _, err := ex.buildOrderRequests(t.Context(), &limited)
		require.NoError(t, err, "buildOrderRequests must not error for a take profit limit child")
		assert.Equal(t, exp, requests, "buildOrderRequests should build a take profit limit child as a take profit one")
		limited.RiskManagementModes.TakeProfit.LimitPrice = 0
		_, _, _, err = ex.buildOrderRequests(t.Context(), &limited)
		assert.ErrorIs(t, err, errOrderPriceInvalid, "buildOrderRequests should require a take profit limit child's limit price")
	})

	market := *submit
	market.Type, market.TimeInForce, market.Price = order.Market, order.UnknownTIF, 0
	orders, _, _, err = newTradingServerExchange(t, map[string]string{"allMids": `{"BTC":"100"}`}, nil).buildOrderRequests(t.Context(), &market)
	require.NoError(t, err, "buildOrderRequests must not error for a market order without a slippage tolerance")
	exp = []OrderRequest{{IsBuy: true, Price: 105, Size: 0.1, Limit: &LimitOrderType{TimeInForce: TimeInForceIOC}, ClientOrderID: testClientOrderID}}
	assert.Equal(t, exp, orders, "buildOrderRequests should bound a market order without a slippage tolerance by the default")
	stopMarket := *submit
	stopMarket.Type, stopMarket.Side, stopMarket.TimeInForce, stopMarket.Price, stopMarket.TriggerPrice, stopMarket.TriggerPriceType = order.StopMarket, order.Sell, order.UnknownTIF, 0, 90, order.MarkPrice
	orders, _, _, err = ex.buildOrderRequests(t.Context(), &stopMarket)
	require.NoError(t, err, "buildOrderRequests must not error for a market trigger order without a limit price or slippage tolerance")
	exp = []OrderRequest{{Price: 81, Size: 0.1, Trigger: &TriggerOrderType{IsMarket: true, TriggerPrice: 90, TakeProfitStopLoss: TriggerStopLoss}, ClientOrderID: testClientOrderID}}
	assert.Equal(t, exp, orders, "buildOrderRequests should bound a market trigger order without a limit price or slippage tolerance by the trigger default")

	// An unavailable server fails every request and no market is cached, so these errors prove the submission is
	// checked before the parent's market lookup. The cases share unavailable in order, and parallel ones would run
	// after the buildOrderRequests calls that follow
	unavailable := newUnavailableServerExchange(t)
	for _, orderType := range []order.Type{order.Stop, order.StopLimit, order.StopMarket, order.TakeProfit, order.TakeProfitLimit, order.TakeProfitMarket} {
		for _, priceType := range []order.PriceType{order.LastPrice, order.IndexPrice} {
			t.Run(orderType.String()+" on the "+priceType.String(), func(t *testing.T) {
				invalid := *submit
				invalid.Type, invalid.TriggerPrice, invalid.TriggerPriceType, invalid.SlippageTolerance = orderType, 90, priceType, 0.1
				orders, _, _, err := unavailable.buildOrderRequests(t.Context(), &invalid)
				assert.ErrorIsf(t, err, errRiskManagementUnsupported, "buildOrderRequests should reject a %s on the %s before any request", orderType, priceType)
				assert.Nilf(t, orders, "buildOrderRequests should not build a %s on the %s", orderType, priceType)
			})
		}
	}
	for _, tc := range []struct {
		name   string
		mutate func(*order.Submit)
		err    error
	}{
		{name: "spot children", mutate: func(s *order.Submit) {
			s.Pair, s.AssetType = spotPair, asset.Spot
			s.RiskManagementModes.TakeProfit = order.RiskManagement{Enabled: true, Price: 11}
		}, err: errRiskManagementUnsupported},
		{name: "child without a trigger price", mutate: func(s *order.Submit) { s.RiskManagementModes.TakeProfit.Enabled = true }, err: errTriggerPriceRequired},
		{name: "child on the index price", mutate: func(s *order.Submit) {
			s.RiskManagementModes.TakeProfit = order.RiskManagement{Enabled: true, Price: 110, TriggerPriceType: order.IndexPrice}
		}, err: errRiskManagementUnsupported},
		{name: "limit order with a slippage tolerance", mutate: func(s *order.Submit) { s.SlippageTolerance = 0.2 }, err: errSlippageUnsupported},
		{name: "whole child slippage", mutate: func(s *order.Submit) {
			s.SlippageTolerance = 1
			s.RiskManagementModes.TakeProfit = order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 110}
		}, err: errSlippageTolerance},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := *submit
			tc.mutate(&invalid)
			orders, _, _, err := unavailable.buildOrderRequests(t.Context(), &invalid)
			assert.ErrorIsf(t, err, tc.err, "buildOrderRequests should reject a %s before any request", tc.name)
			assert.Nilf(t, orders, "buildOrderRequests should not build a %s", tc.name)
		})
	}

	// The cases share ex and its server in order, so each also checks that a build keeps nothing from the last
	for _, tc := range []struct {
		name   string
		mutate func(*order.Submit)
		err    error
	}{
		{name: "invalid parent", mutate: func(s *order.Submit) { s.Amount = 0.000001 }, err: errSizePrecision},
		{name: "child price beyond the market's precision", mutate: func(s *order.Submit) {
			s.RiskManagementModes.TakeProfit = order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 110, LimitPrice: 100.55, OrderType: order.Limit}
		}, err: errPricePrecision},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := *submit
			tc.mutate(&invalid)
			_, _, _, err := ex.buildOrderRequests(t.Context(), &invalid)
			assert.ErrorIsf(t, err, tc.err, "buildOrderRequests should reject a %s", tc.name)
		})
	}
}

func TestRiskManagementChildren(t *testing.T) {
	t.Parallel()
	submit := &order.Submit{Type: order.Limit, Side: order.Buy, Pair: perpetualPair, AssetType: asset.PerpetualContract, Amount: 0.1, Price: 100}
	children, err := riskManagementChildren(submit)
	require.NoError(t, err, "riskManagementChildren must not error without children")
	assert.Empty(t, children, "riskManagementChildren should return no children when none are enabled")

	takeProfit := order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 110}
	stopLoss := order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 90, LimitPrice: 89, OrderType: order.Limit}
	submit.RiskManagementModes = order.RiskManagementModes{Mode: GroupingNormalTPSL, TakeProfit: takeProfit, StopLoss: stopLoss}
	children, err = riskManagementChildren(submit)
	require.NoError(t, err, "riskManagementChildren must not error")
	exp := []riskManagementChild{
		{settings: takeProfit, takeProfit: true, orderType: order.TakeProfitMarket, slippage: defaultTriggerSlippage},
		{settings: stopLoss, orderType: order.StopLimit},
	}
	assert.Equal(t, exp, children, "riskManagementChildren should return the take profit first, bounding its market order by the default slippage")
	submit.SlippageTolerance = 0.05
	submit.RiskManagementModes.StopLoss = order.RiskManagement{}
	children, err = riskManagementChildren(submit)
	require.NoError(t, err, "riskManagementChildren must not error with a slippage tolerance")
	exp = []riskManagementChild{{settings: takeProfit, takeProfit: true, orderType: order.TakeProfitMarket, slippage: 0.05}}
	assert.Equal(t, exp, children, "riskManagementChildren should bound a market child by the submission's slippage tolerance")
	for name, alone := range map[string]order.RiskManagement{
		"a stop loss alone":                       stopLoss,
		"a stop loss alone that triggers below 1": {Enabled: true, TriggerPriceType: order.MarkPrice, Price: 0.005, LimitPrice: 0.0049, OrderType: order.Limit},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			children, err := riskManagementChildren(&order.Submit{Type: order.Limit, Side: order.Buy, Pair: perpetualPair, AssetType: asset.PerpetualContract, Amount: 0.1, Price: 100, RiskManagementModes: order.RiskManagementModes{StopLoss: alone}})
			require.NoError(t, err, "riskManagementChildren must not error for a stop loss without a take profit")
			assert.Equal(t, []riskManagementChild{{settings: alone, orderType: order.StopLimit}}, children, "riskManagementChildren should return a stop loss without a take profit")
		})
	}

	for _, tc := range []struct {
		name   string
		mutate func(*order.Submit)
		err    error
	}{
		{name: "spot parent", mutate: func(s *order.Submit) { s.AssetType = asset.Spot }, err: errRiskManagementUnsupported},
		{name: "stop entry", mutate: func(s *order.Submit) { s.RiskManagementModes.StopEntry.Enabled = true }, err: errRiskManagementUnsupported},
		{name: "position grouping", mutate: func(s *order.Submit) { s.RiskManagementModes.Mode = GroupingPositionTPSL }, err: errRiskManagementUnsupported},
		{name: "child without a trigger price", mutate: func(s *order.Submit) { s.RiskManagementModes.TakeProfit.Price = 0 }, err: errTriggerPriceRequired},
		{name: "child on the last price", mutate: func(s *order.Submit) { s.RiskManagementModes.TakeProfit.TriggerPriceType = order.LastPrice }, err: errRiskManagementUnsupported},
		{name: "stop take profit", mutate: func(s *order.Submit) { s.RiskManagementModes.TakeProfit.OrderType = order.Stop }, err: order.ErrUnsupportedOrderType},
		{name: "NaN child limit price", mutate: func(s *order.Submit) { s.RiskManagementModes.TakeProfit.LimitPrice = math.NaN() }, err: errInvalidMarketPrice},
		{name: "whole child slippage", mutate: func(s *order.Submit) { s.SlippageTolerance = 1 }, err: errSlippageTolerance},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			invalid := *submit
			tc.mutate(&invalid)
			_, err := riskManagementChildren(&invalid)
			assert.ErrorIsf(t, err, tc.err, "riskManagementChildren should reject a %s", tc.name)
		})
	}
}

func TestOrderSlippage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		orderType order.Type
		price     float64
		slippage  float64
		exp       float64
	}{
		{name: "market with a slippage tolerance", orderType: order.Market, slippage: 0.2, exp: 0.2},
		{name: "market with a negative slippage tolerance", orderType: order.Market, slippage: -0.1, exp: -0.1},
		{name: "market without a slippage tolerance", orderType: order.Market, exp: defaultMarketSlippage},
		{name: "stop market without a slippage tolerance", orderType: order.StopMarket, exp: defaultTriggerSlippage},
		{name: "take profit market with a slippage tolerance", orderType: order.TakeProfitMarket, slippage: 0.2, exp: 0.2},
		{name: "stop with a limit price", orderType: order.Stop, price: 80},
		{name: "stop limit", orderType: order.StopLimit},
		{name: "limit", orderType: order.Limit, price: 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, orderSlippage(tc.orderType, tc.price, tc.slippage), "orderSlippage should return the slippage tolerance of a %s priced %v with %v", tc.orderType, tc.price, tc.slippage)
		})
	}
}

func TestRiskManagementOrderType(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		orderType  order.Type
		takeProfit bool
		exp        order.Type
		err        error
	}{
		{name: "take profit of unknown type", orderType: order.UnknownType, takeProfit: true, exp: order.TakeProfitMarket},
		{name: "take profit of market type", orderType: order.Market, takeProfit: true, exp: order.TakeProfitMarket},
		{name: "take profit of take profit market type", orderType: order.TakeProfitMarket, takeProfit: true, exp: order.TakeProfitMarket},
		{name: "take profit of limit type", orderType: order.Limit, takeProfit: true, exp: order.TakeProfit},
		{name: "take profit of take profit type", orderType: order.TakeProfit, takeProfit: true, exp: order.TakeProfit},
		{name: "take profit of take profit limit type", orderType: order.TakeProfitLimit, takeProfit: true, exp: order.TakeProfit},
		{name: "take profit of stop type", orderType: order.Stop, takeProfit: true, err: order.ErrUnsupportedOrderType},
		{name: "take profit of stop limit type", orderType: order.StopLimit, takeProfit: true, err: order.ErrUnsupportedOrderType},
		{name: "take profit of bracket type", orderType: order.Bracket, takeProfit: true, err: order.ErrUnsupportedOrderType},
		{name: "stop loss of unknown type", orderType: order.UnknownType, exp: order.StopMarket},
		{name: "stop loss of market type", orderType: order.Market, exp: order.StopMarket},
		{name: "stop loss of stop type", orderType: order.Stop, exp: order.StopMarket},
		{name: "stop loss of stop market type", orderType: order.StopMarket, exp: order.StopMarket},
		{name: "stop loss of limit type", orderType: order.Limit, exp: order.StopLimit},
		{name: "stop loss of stop limit type", orderType: order.StopLimit, exp: order.StopLimit},
		{name: "stop loss of take profit type", orderType: order.TakeProfit, err: order.ErrUnsupportedOrderType},
		{name: "stop loss of take profit limit type", orderType: order.TakeProfitLimit, err: order.ErrUnsupportedOrderType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := riskManagementOrderType(tc.orderType, tc.takeProfit)
			require.ErrorIsf(t, err, tc.err, "riskManagementOrderType must return the expected error for %s take profit %t", tc.orderType, tc.takeProfit)
			assert.Equalf(t, tc.exp, result, "riskManagementOrderType should map %s take profit %t", tc.orderType, tc.takeProfit)
		})
	}
}

// testOpenOrderDetail returns testOpenOrder converted on the named exchange, last updated at updated
func testOpenOrderDetail(exchangeName string, updated time.Time) order.Detail {
	return order.Detail{
		TimeInForce:     order.GoodTillCancel,
		Price:           85000,
		Amount:          0.002,
		ExecutedAmount:  0.001,
		RemainingAmount: 0.001,
		Exchange:        exchangeName,
		OrderID:         strconv.FormatUint(testOrderID, 10),
		ClientOrderID:   testClientOrderID,
		Type:            order.Limit,
		Side:            order.Buy,
		Status:          order.PartiallyFilled,
		AssetType:       asset.PerpetualContract,
		Date:            time.UnixMilli(1791275926947).UTC(),
		LastUpdated:     updated.UTC(),
		Pair:            perpetualPair,
	}
}

func TestConvertOrder(t *testing.T) {
	t.Parallel()
	ex := newTradingServerExchange(t, nil, nil)
	source := testOpenOrder()
	result, err := ex.convertOrder(t.Context(), &source, "open", time.UnixMilli(1791275930650))
	require.NoError(t, err, "convertOrder must not error")
	exp := testOpenOrderDetail(ex.Name, time.UnixMilli(1791275930650))
	assert.Equal(t, exp, result, "convertOrder should convert the order")
	t.Run("an order of an unknown type", func(t *testing.T) {
		t.Parallel()
		unknown := testOpenOrder()
		unknown.OrderType = "Pegged"
		_, err := ex.convertOrder(t.Context(), &unknown, "open", time.Time{})
		assert.ErrorIs(t, err, order.ErrTypeIsInvalid, "convertOrder should report an order of an unknown type")
	})
	source.Coin = "MISSING"
	_, err = ex.convertOrder(t.Context(), &source, "open", time.Time{})
	assert.ErrorIs(t, err, errCoinMappingNotFound, "convertOrder should report an order without a market")
}

func TestConvertOrderFromMapping(t *testing.T) {
	t.Parallel()
	child := testOpenOrder().Children[0]
	result, err := e.convertOrderFromMapping(&child, "triggered", time.Time{}, &testPerpetualMapping, asset.PerpetualContract)
	require.NoError(t, err, "convertOrderFromMapping must not error")
	exp := order.Detail{
		TimeInForce:     order.GoodTillCancel,
		ReduceOnly:      true,
		Price:           90000,
		Amount:          0.001,
		TriggerPrice:    90000,
		RemainingAmount: 0.001,
		Exchange:        e.Name,
		OrderID:         "566563303536",
		Type:            order.TakeProfitMarket,
		Side:            order.Sell,
		Status:          order.Open,
		AssetType:       asset.PerpetualContract,
		Date:            time.UnixMilli(1791275926947).UTC(),
		LastUpdated:     time.UnixMilli(1791275926947).UTC(),
		Pair:            perpetualPair,
	}
	assert.Equal(t, exp, result, "convertOrderFromMapping should convert a triggered order as open, as a triggered limit order rests")

	// Once triggered and filled, Hyperliquid clears the order's trigger flag and price but keeps its type, as live
	filled := child
	filled.Size, filled.IsTrigger, filled.TriggerPrice, filled.TriggerCondition, filled.TimeInForce = 0, false, 0, "Triggered", TimeInForceGTC
	result, err = e.convertOrderFromMapping(&filled, "filled", time.UnixMilli(1791275930650), &testPerpetualMapping, asset.PerpetualContract)
	require.NoError(t, err, "convertOrderFromMapping must not error for a filled trigger order")
	exp = order.Detail{
		TimeInForce:    order.GoodTillCancel,
		ReduceOnly:     true,
		Price:          90000,
		Amount:         0.001,
		ExecutedAmount: 0.001,
		Exchange:       e.Name,
		OrderID:        "566563303536",
		Type:           order.TakeProfitMarket,
		Side:           order.Sell,
		Status:         order.Filled,
		AssetType:      asset.PerpetualContract,
		Date:           time.UnixMilli(1791275926947).UTC(),
		LastUpdated:    time.UnixMilli(1791275930650).UTC(),
		Pair:           perpetualPair,
	}
	assert.Equal(t, exp, result, "convertOrderFromMapping should classify a filled trigger order by its type, whatever its trigger flag")

	for _, tc := range []struct {
		name   string
		mutate func(*FrontendOpenOrderResponse)
		status string
		err    error
	}{
		{name: "unknown order type", mutate: func(o *FrontendOpenOrderResponse) { o.OrderType = "unknown" }, status: "open", err: order.ErrTypeIsInvalid},
		{name: "unknown time in force", mutate: func(o *FrontendOpenOrderResponse) { o.TimeInForce = "bad" }, status: "open", err: order.ErrInvalidTimeInForce},
		{name: "unknown side", mutate: func(o *FrontendOpenOrderResponse) { o.Side = "X" }, status: "open", err: order.ErrSideIsInvalid},
		{name: "unknown status", mutate: func(*FrontendOpenOrderResponse) {}, status: "unknown", err: order.ErrUnsupportedStatusType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			invalid := testOpenOrder()
			tc.mutate(&invalid)
			_, err := e.convertOrderFromMapping(&invalid, tc.status, time.Time{}, &testPerpetualMapping, asset.PerpetualContract)
			assert.ErrorIsf(t, err, tc.err, "convertOrderFromMapping should reject %+v with status %s", invalid, tc.status)
		})
	}
}

func TestConvertWebsocketOrder(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.Name = t.Name()
	update := &WebsocketOrder{Order: testOpenOrder().BasicOrderResponse, Status: "canceled", StatusTimestamp: milli(1791275930650)}
	_, err := ex.convertWsOrder(update)
	require.ErrorIs(t, err, errCoinMappingNotFound, "convertWsOrder must report an order without a cached market")
	ex.setPairMappings(asset.PerpetualContract, []pairMapping{testPerpetualMapping})
	result, err := ex.convertWsOrder(update)
	require.NoError(t, err, "convertWsOrder must not error")
	exp := testOpenOrderDetail(ex.Name, time.UnixMilli(1791275930650))
	exp.TimeInForce, exp.Type, exp.Status = order.UnknownTIF, order.UnknownType, order.PartiallyFilledCancelled
	assert.Equal(t, exp, result, "convertWsOrder should convert the update without an order type or time in force")
}

//nolint:tparallel // The cases pass the test's source by pointer in order
func TestConvertBasicOrder(t *testing.T) {
	t.Parallel()
	source := BasicOrderResponse{Coin: "BTC", Side: "A", LimitPrice: 100, Size: 1, OrderID: 7, Timestamp: milli(1791275926947)}
	result, err := e.convertBasicOrder(&source, "filled", time.Time{}, perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "convertBasicOrder must not error")
	exp := order.Detail{
		Price:           100,
		Amount:          1,
		RemainingAmount: 1,
		Exchange:        e.Name,
		OrderID:         "7",
		Side:            order.Sell,
		Status:          order.Filled,
		AssetType:       asset.PerpetualContract,
		Date:            time.UnixMilli(1791275926947).UTC(),
		LastUpdated:     time.UnixMilli(1791275926947).UTC(),
		Pair:            perpetualPair,
	}
	assert.Equal(t, exp, result, "convertBasicOrder should use the remaining size as the amount without an original size, and the placement time as the update time")
	source.OriginalSize = 2
	// The cases pass the test's source by pointer, and must run before the statements that follow change it
	for status, exp := range map[string]order.Status{
		"open":           order.PartiallyFilled,
		"canceled":       order.PartiallyFilledCancelled,
		"marginCanceled": order.PartiallyFilledCancelled,
		"filled":         order.PartiallyFilledCancelled,
		"rejected":       order.Rejected,
	} {
		t.Run(status+" with an executed size", func(t *testing.T) {
			result, err := e.convertBasicOrder(&source, status, time.Time{}, perpetualPair, asset.PerpetualContract)
			require.NoErrorf(t, err, "convertBasicOrder must not error for status %s", status)
			assert.Equalf(t, exp, result.Status, "convertBasicOrder should report a %s order with an executed size as %s", status, exp)
		})
	}
	source.Size = 0
	fullyFilled, err := e.convertBasicOrder(&source, "filled", time.Time{}, perpetualPair, asset.PerpetualContract)
	require.NoError(t, err, "convertBasicOrder must not error for a fully filled order")
	assert.Equal(t, order.Filled, fullyFilled.Status, "convertBasicOrder should report an order that executed its whole size as filled")
	source.Size = 1
	source.OriginalSize = 0
	source.Side = "X"
	_, err = e.convertBasicOrder(&source, "open", time.Time{}, perpetualPair, asset.PerpetualContract)
	assert.ErrorIs(t, err, order.ErrSideIsInvalid, "convertBasicOrder should reject an invalid side")
	source.Side = "B"
	_, err = e.convertBasicOrder(&source, "unknown", time.Time{}, perpetualPair, asset.PerpetualContract)
	assert.ErrorIs(t, err, order.ErrUnsupportedStatusType, "convertBasicOrder should reject an unknown status")
	source.ReduceOnly = true
	// The cases pass the test's source by pointer in order
	for _, status := range []string{"open", "triggered", "filled", "reduceOnlyCanceled"} {
		t.Run("reduce-only "+status+" row", func(t *testing.T) {
			reduceOnly, err := e.convertBasicOrder(&source, status, time.Time{}, perpetualPair, asset.PerpetualContract)
			require.NoErrorf(t, err, "convertBasicOrder must not error for a reduce-only order's %s row", status)
			assert.Truef(t, reduceOnly.ReduceOnly, "convertBasicOrder should keep a reduce-only order's flag on its %s row", status)
		})
	}
}

func TestPerpetualTickerPrice(t *testing.T) {
	t.Parallel()
	market := &PerpetualAssetContext{Funding: 0.0001, OpenInterest: 10, PreviousDayPrice: 99, DayNotionalVolume: 1000, OraclePrice: 100, MarkPrice: 101, MidPrice: 100.5, DayBaseVolume: 10}
	result := e.perpetualTickerPrice(perpetualPair, market)
	exp := &ticker.Price{Last: 100.5, Open: 99, BaseVolume: 10, QuoteVolume: 1000, OpenInterest: 10, MarkPrice: 101, IndexPrice: 100, Pair: perpetualPair, ExchangeName: e.Name, AssetType: asset.PerpetualContract, LastUpdated: result.LastUpdated}
	assert.Equal(t, exp, result, "perpetualTickerPrice should use the mid price as the last price")
	market.MidPrice = 0
	assert.Equal(t, 101.0, e.perpetualTickerPrice(perpetualPair, market).Last, "perpetualTickerPrice should use the mark price without a mid price")
}

func TestSpotTickerPrice(t *testing.T) {
	t.Parallel()
	market := &SpotAssetContext{PreviousDayPrice: 9, DayNotionalVolume: 100, MarkPrice: 10, MidPrice: 9.5, Coin: "@107", DayBaseVolume: 10}
	result := e.spotTickerPrice(spotPair, market)
	exp := &ticker.Price{Last: 9.5, Open: 9, BaseVolume: 10, QuoteVolume: 100, MarkPrice: 10, Pair: spotPair, ExchangeName: e.Name, AssetType: asset.Spot, LastUpdated: result.LastUpdated}
	assert.Equal(t, exp, result, "spotTickerPrice should use the mid price as the last price")
	market.MidPrice = 0
	assert.Equal(t, 10.0, e.spotTickerPrice(spotPair, market).Last, "spotTickerPrice should use the mark price without a mid price")
	t.Run("a volume unlike the mark price", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, 10.0, e.spotTickerPrice(spotPair, &SpotAssetContext{MarkPrice: 10, DayBaseVolume: 11}).Last, "spotTickerPrice should use the mark price without a mid price")
	})
}

func TestParseSide(t *testing.T) {
	t.Parallel()
	for side, exp := range map[string]order.Side{"A": order.Sell, "B": order.Buy} {
		t.Run(subtestName(side), func(t *testing.T) {
			t.Parallel()
			result, err := parseSide(side)
			require.NoErrorf(t, err, "parseSide must not error for %s", side)
			assert.Equalf(t, exp, result, "parseSide should parse %s", side)
		})
	}
	_, err := parseSide("b")
	assert.ErrorIs(t, err, order.ErrSideIsInvalid, "parseSide should reject an unknown side")
}

func TestParseOrderStatus(t *testing.T) {
	t.Parallel()
	for status, exp := range map[string]order.Status{
		"open":                           order.Open,
		"filled":                         order.Filled,
		"triggered":                      order.Open,
		"canceled":                       order.Cancelled,
		"scheduledCancel":                order.Cancelled,
		"marginCanceled":                 order.Cancelled,
		"vaultWithdrawalCanceled":        order.Cancelled,
		"openInterestCapCanceled":        order.Cancelled,
		"selfTradeCanceled":              order.Cancelled,
		"reduceOnlyCanceled":             order.Cancelled,
		"siblingFilledCanceled":          order.Cancelled,
		"delistedCanceled":               order.Cancelled,
		"liquidatedCanceled":             order.Cancelled,
		"rejected":                       order.Rejected,
		"tickRejected":                   order.Rejected,
		"minTradeNtlRejected":            order.Rejected,
		"perpMarginRejected":             order.Rejected,
		"reduceOnlyRejected":             order.Rejected,
		"badAloPxRejected":               order.Rejected,
		"iocCancelRejected":              order.Rejected,
		"badTriggerPxRejected":           order.Rejected,
		"marketOrderNoLiquidityRejected": order.Rejected,
		"positionIncreaseAtOpenInterestCapRejected": order.Rejected,
		"positionFlipAtOpenInterestCapRejected":     order.Rejected,
		"tooAggressiveAtOpenInterestCapRejected":    order.Rejected,
		"openInterestIncreaseRejected":              order.Rejected,
		"insufficientSpotBalanceRejected":           order.Rejected,
		"oracleRejected":                            order.Rejected,
		"perpMaxPositionRejected":                   order.Rejected,
	} {
		t.Run(subtestName(status), func(t *testing.T) {
			t.Parallel()
			result, err := parseOrderStatus(status)
			require.NoErrorf(t, err, "parseOrderStatus must not error for %s", status)
			assert.Equalf(t, exp, result, "parseOrderStatus should parse %s", status)
		})
	}
	_, err := parseOrderStatus("unknown")
	assert.ErrorIs(t, err, order.ErrUnsupportedStatusType, "parseOrderStatus should reject an unknown status")
}

func TestExecutionStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		status              order.Status
		executed, remaining float64
		exp                 order.Status
	}{
		{name: "open without an execution", status: order.Open, remaining: 0.5, exp: order.Open},
		{name: "open with an execution", status: order.Open, executed: 0.25, remaining: 0.25, exp: order.PartiallyFilled},
		{name: "cancelled without an execution", status: order.Cancelled, remaining: 0.5, exp: order.Cancelled},
		{name: "cancelled with an execution and a rest", status: order.Cancelled, executed: 0.25, remaining: 0.25, exp: order.PartiallyFilledCancelled},
		{name: "cancelled with an execution and no rest", status: order.Cancelled, executed: 0.25, exp: order.PartiallyFilledCancelled},
		{name: "filled", status: order.Filled, executed: 0.5, exp: order.Filled},
		// A GTC order whose rest is under the minimum order value ends filled with that rest as its size
		{name: "filled with a rest", status: order.Filled, executed: 0.49998, remaining: 0.00002, exp: order.PartiallyFilledCancelled},
		{name: "rejected with an execution", status: order.Rejected, executed: 0.25, remaining: 0.25, exp: order.Rejected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, executionStatus(tc.status, tc.executed, tc.remaining), "executionStatus should return %s for a %s order with %v executed and %v left", tc.exp, tc.status, tc.executed, tc.remaining)
		})
	}
}

func TestTriggersOnFall(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		orderType order.Type
		isBuy     bool
		exp       bool
	}{
		{orderType: order.Stop, exp: true},
		{orderType: order.StopLimit, exp: true},
		{orderType: order.StopMarket, exp: true},
		{orderType: order.Stop, isBuy: true},
		{orderType: order.StopLimit, isBuy: true},
		{orderType: order.StopMarket, isBuy: true},
		{orderType: order.TakeProfit, isBuy: true, exp: true},
		{orderType: order.TakeProfitLimit, isBuy: true, exp: true},
		{orderType: order.TakeProfitMarket, isBuy: true, exp: true},
		{orderType: order.TakeProfit},
		{orderType: order.TakeProfitLimit},
		{orderType: order.TakeProfitMarket},
		{orderType: order.Limit},
		{orderType: order.Limit, isBuy: true},
		{orderType: order.Market, isBuy: true},
	} {
		t.Run(fmt.Sprintf("%s buy %t", tc.orderType, tc.isBuy), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, triggersOnFall(tc.orderType, tc.isBuy), "triggersOnFall should report whether a %s order sent with buy %t triggers as the price falls", tc.orderType, tc.isBuy)
		})
	}
}

func TestParseOrderType(t *testing.T) {
	t.Parallel()
	for orderType, exp := range map[string]order.Type{
		"Limit":              order.Limit,
		"Market":             order.Market,
		"Stop Limit":         order.StopLimit,
		"Stop Market":        order.StopMarket,
		"Stop":               order.Stop,
		"Take Profit Limit":  order.TakeProfitLimit,
		"Take Profit Market": order.TakeProfitMarket,
		"Take Limit":         order.TakeProfitLimit,
		"Take Market":        order.TakeProfitMarket,
		// The type of the orders PlaceTrailingStopOrder places
		"Trailing Stop Market": order.TrailingStop,
	} {
		t.Run(subtestName(orderType), func(t *testing.T) {
			t.Parallel()
			result, err := parseOrderType(orderType)
			require.NoErrorf(t, err, "parseOrderType must not error for %s", orderType)
			assert.Equalf(t, exp, result, "parseOrderType should parse %s", orderType)
		})
	}
	_, err := parseOrderType("unknown")
	assert.ErrorIs(t, err, order.ErrTypeIsInvalid, "parseOrderType should reject an unknown type")
}

func TestParseTimeInForce(t *testing.T) {
	t.Parallel()
	for timeInForce, exp := range map[string]order.TimeInForce{
		"":                  order.GoodTillCancel,
		"Gtc":               order.GoodTillCancel,
		"Alo":               order.PostOnly,
		"Ioc":               order.ImmediateOrCancel,
		"FrontendMarket":    order.ImmediateOrCancel,
		"LiquidationMarket": order.ImmediateOrCancel,
	} {
		t.Run(subtestName(timeInForce), func(t *testing.T) {
			t.Parallel()
			result, err := parseTimeInForce(timeInForce)
			require.NoErrorf(t, err, "parseTimeInForce must not error for %q", timeInForce)
			assert.Equalf(t, exp, result, "parseTimeInForce should parse %q", timeInForce)
		})
	}
	_, err := parseTimeInForce("bad")
	assert.ErrorIs(t, err, order.ErrInvalidTimeInForce, "parseTimeInForce should reject an unknown time in force")
}

func TestFormatOrderTimeInForce(t *testing.T) {
	t.Parallel()
	for timeInForce, exp := range map[order.TimeInForce]string{
		order.UnknownTIF:                      TimeInForceGTC,
		order.GoodTillCancel:                  TimeInForceGTC,
		order.PostOnly:                        TimeInForceALO,
		order.GoodTillCancel | order.PostOnly: TimeInForceALO,
		order.ImmediateOrCancel:               TimeInForceIOC,
	} {
		t.Run(subtestName(timeInForce.String()), func(t *testing.T) {
			t.Parallel()
			result, err := formatOrderTimeInForce(timeInForce)
			require.NoErrorf(t, err, "formatOrderTimeInForce must not error for %s", timeInForce)
			assert.Equalf(t, exp, result, "formatOrderTimeInForce should format %s", timeInForce)
		})
	}
	_, err := formatOrderTimeInForce(order.FillOrKill)
	assert.ErrorIs(t, err, order.ErrUnsupportedTimeInForce, "formatOrderTimeInForce should reject fill or kill")
}

func TestValidateOrderSize(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		size     float64
		decimals uint64
		err      error
	}{
		{name: "whole size without decimals", size: 2},
		{name: "size at its decimals", size: 1.23, decimals: 2},
		{name: "size at eight decimals", size: 0.00000001, decimals: 8},
		{name: "the float sum of 1000.1 and 0.2", size: 1000.3000000000001, decimals: 1},
		{name: "zero size", size: 0, decimals: 2, err: errSizePrecision},
		{name: "negative size", size: -1, decimals: 2, err: errSizePrecision},
		{name: "NaN size", size: math.NaN(), decimals: 2, err: errSizePrecision},
		{name: "infinite size", size: math.Inf(1), decimals: 2, err: errSizePrecision},
		{name: "nine decimals", size: 1, decimals: 9, err: errSizePrecision},
		{name: "size beyond its decimals", size: 1.234, decimals: 2, err: errSizePrecision},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, validateOrderSize(tc.size, tc.decimals), tc.err, "validateOrderSize should return the expected error for %v with %d decimals", tc.size, tc.decimals)
		})
	}
}

func TestDeriveFilledOrderState(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		requested, filled float64
		decimals          uint64
		timeInForce       string
		status            order.Status
		remaining         float64
		err               error
	}{
		{name: "whole fill", requested: 0.1, filled: 0.1, decimals: 5, timeInForce: TimeInForceGTC, status: order.Filled},
		{name: "whole fill whose scaled sizes are above a whole unit", requested: 1.1, filled: 1.1, decimals: 5, timeInForce: TimeInForceGTC, status: order.Filled},
		{name: "partial GTC fill", requested: 0.1, filled: 0.04, decimals: 5, timeInForce: TimeInForceGTC, status: order.PartiallyFilledCancelled, remaining: 0.06},
		{name: "partial IOC fill", requested: 0.1, filled: 0.04, decimals: 5, timeInForce: TimeInForceIOC, status: order.PartiallyFilledCancelled, remaining: 0.06},
		{name: "partial ALO fill", requested: 0.1, filled: 0.04, decimals: 5, timeInForce: TimeInForceALO, err: errActionStatusMalformed},
		{name: "partial fill without a time in force", requested: 0.1, filled: 0.04, decimals: 5, err: errActionStatusMalformed},
		{name: "zero requested size", requested: 0, filled: 0.04, decimals: 5, timeInForce: TimeInForceGTC, err: errInvalidFilledSize},
		{name: "filled size beyond its decimals", requested: 0.1, filled: 0.0400001, decimals: 5, timeInForce: TimeInForceGTC, err: errInvalidFilledSize},
		{name: "nine decimals", requested: 0.1, filled: 0.04, decimals: 9, timeInForce: TimeInForceGTC, err: errInvalidFilledSize},
		{name: "fill above the requested size", requested: 0.1, filled: 0.11, decimals: 5, timeInForce: TimeInForceGTC, err: errInvalidFilledSize},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			status, remaining, err := deriveFilledOrderState(tc.requested, tc.filled, tc.decimals, tc.timeInForce)
			require.ErrorIsf(t, err, tc.err, "deriveFilledOrderState must return the expected error for %v of %v %q", tc.filled, tc.requested, tc.timeInForce)
			assert.Equalf(t, tc.status, status, "deriveFilledOrderState should derive the status of %v of %v %q", tc.filled, tc.requested, tc.timeInForce)
			assert.InDeltaf(t, tc.remaining, remaining, 1e-12, "deriveFilledOrderState should derive the remainder of %v of %v %q", tc.filled, tc.requested, tc.timeInForce)
		})
	}
}

func TestPriceDecimalBase(t *testing.T) {
	t.Parallel()
	for a, exp := range map[asset.Item]uint64{asset.Spot: spotPriceDecimalBase, asset.PerpetualContract: perpetualPriceDecimalBase} {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			result, err := priceDecimalBase(a, 2)
			require.NoErrorf(t, err, "priceDecimalBase must not error for %s", a)
			assert.Equalf(t, exp, result, "priceDecimalBase should return the %s decimal base", a)
		})
	}
	_, err := priceDecimalBase(asset.Options, 0)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "priceDecimalBase should reject an unsupported asset")
	_, err = priceDecimalBase(asset.PerpetualContract, 7)
	assert.ErrorIs(t, err, errSizePrecision, "priceDecimalBase should reject size decimals above the decimal base")
}

func TestValidateLimitPrice(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		price    float64
		a        asset.Item
		decimals uint64
		err      error
	}{
		{name: "perpetual price at its decimals", price: 1234.5, a: asset.PerpetualContract, decimals: 5},
		{name: "spot price at its decimals", price: 0.001234, a: asset.Spot, decimals: 2},
		{name: "integer price beyond five figures", price: 123456789, a: asset.PerpetualContract, decimals: 5},
		{name: "zero price", a: asset.Spot, err: errInvalidMarketPrice},
		{name: "NaN price", price: math.NaN(), a: asset.Spot, err: errInvalidMarketPrice},
		{name: "infinite price", price: math.Inf(1), a: asset.Spot, err: errInvalidMarketPrice},
		{name: "unsupported asset", price: 1, a: asset.Options, err: asset.ErrNotSupported},
		{name: "size decimals above the decimal base", price: 1, a: asset.PerpetualContract, decimals: 7, err: errSizePrecision},
		{name: "price beyond its decimals", price: 100.55, a: asset.PerpetualContract, decimals: 5, err: errPricePrecision},
		{name: "more than five significant figures", price: 12.3456, a: asset.Spot, decimals: 2, err: errPricePrecision},
		{name: "price beyond the wire precision", price: 0.000000001, a: asset.Spot, err: errWireNumberRounding},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, validateLimitPrice(tc.price, tc.a, tc.decimals), tc.err, "validateLimitPrice should return the expected error for %v %s with %d size decimals", tc.price, tc.a, tc.decimals)
		})
	}
}

func TestRoundMarketPrice(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		price    float64
		side     order.Side
		a        asset.Item
		decimals uint64
		exp      float64
		err      error
	}{
		{name: "spot buy to five significant figures", price: 123.456789, side: order.Buy, a: asset.Spot, decimals: 2, exp: 123.45},
		{name: "spot sell to five significant figures", price: 123.456789, side: order.Sell, a: asset.Spot, decimals: 2, exp: 123.46},
		{name: "spot bid", price: 123.456789, side: order.Bid, a: asset.Spot, decimals: 2, exp: 123.45},
		{name: "spot long", price: 123.456789, side: order.Long, a: asset.Spot, decimals: 2, exp: 123.45},
		{name: "spot ask", price: 123.456789, side: order.Ask, a: asset.Spot, decimals: 2, exp: 123.46},
		{name: "spot short", price: 123.456789, side: order.Short, a: asset.Spot, decimals: 2, exp: 123.46},
		{name: "perpetual buy to the price decimals", price: 123.456789, side: order.Buy, a: asset.PerpetualContract, decimals: 5, exp: 123.4},
		{name: "perpetual sell to the price decimals", price: 123.456789, side: order.Sell, a: asset.PerpetualContract, decimals: 5, exp: 123.5},
		{name: "five-figure buy", price: 12345.67, side: order.Buy, a: asset.Spot, exp: 12345},
		{name: "five-figure sell", price: 12345.67, side: order.Sell, a: asset.Spot, exp: 12346},
		{name: "six-figure buy", price: 123456.7, side: order.Buy, a: asset.Spot, exp: 123456},
		{name: "six-figure sell", price: 123456.7, side: order.Sell, a: asset.Spot, exp: 123457},
		{name: "buy below a power of ten", price: 9.99995, side: order.Buy, a: asset.Spot, decimals: 2, exp: 9.9999},
		{name: "sell up to a power of ten", price: 9.99995, side: order.Sell, a: asset.Spot, decimals: 2, exp: 10},
		{name: "small buy", price: 0.000012345678, side: order.Buy, a: asset.Spot, exp: 0.00001234},
		{name: "small sell", price: 0.000012345678, side: order.Sell, a: asset.Spot, exp: 0.00001235},
		{name: "buy one ulp below a tick", price: math.Nextafter(105, 0), side: order.Buy, a: asset.PerpetualContract, decimals: 5, exp: 105},
		{name: "sell one ulp above a tick", price: math.Nextafter(99, 100), side: order.Sell, a: asset.PerpetualContract, decimals: 5, exp: 99},
		{name: "buy beyond the slack below a tick", price: 99.99999, side: order.Buy, a: asset.PerpetualContract, decimals: 5, exp: 99.9},
		{name: "sell beyond the slack above a tick", price: 99.00001, side: order.Sell, a: asset.PerpetualContract, decimals: 5, exp: 99.1},
		{name: "large sell one ulp below a tick", price: math.Nextafter(1e15, 0), side: order.Sell, a: asset.Spot, exp: 1e15},
		{name: "large buy", price: 1000000000000.75, side: order.Buy, a: asset.Spot, exp: 1000000000000},
		{name: "buy a few ulps below a tick", price: 602.9999999999999, side: order.Buy, a: asset.Spot, decimals: 2, exp: 603},
		{name: "small buy beyond the slack below a tick", price: 0.009999999999999992, side: order.Buy, a: asset.Spot, exp: 0.0099999},
		{name: "large sell", price: 1000000000000.25, side: order.Sell, a: asset.Spot, exp: 1000000000001},
		{name: "sell without price decimals", price: 0.4, side: order.Sell, a: asset.PerpetualContract, decimals: 6, exp: 1},
		{name: "buy without price decimals", price: 0.4, side: order.Buy, a: asset.PerpetualContract, decimals: 6, err: errInvalidMarketPrice},
		{name: "zero price", side: order.Buy, a: asset.Spot, err: errInvalidMarketPrice},
		{name: "NaN price", price: math.NaN(), side: order.Buy, a: asset.Spot, err: errInvalidMarketPrice},
		{name: "infinite price", price: math.Inf(1), side: order.Sell, a: asset.Spot, err: errInvalidMarketPrice},
		{name: "unsupported asset", price: 1, side: order.Buy, a: asset.Options, err: asset.ErrNotSupported},
		{name: "size decimals above the decimal base", price: 1, side: order.Buy, a: asset.PerpetualContract, decimals: 7, err: errSizePrecision},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := roundMarketPrice(tc.price, tc.side, tc.a, tc.decimals)
			require.ErrorIsf(t, err, tc.err, "roundMarketPrice must return the expected error for a %s at %v %s with %d size decimals", tc.side, tc.price, tc.a, tc.decimals)
			assert.Equalf(t, tc.exp, result, "roundMarketPrice should round a %s at %v %s with %d size decimals", tc.side, tc.price, tc.a, tc.decimals)
		})
	}

	// Each rounded price must be valid, within its bound, and the valid price nearest the bound on the bound's side
	random := rand.New(rand.NewPCG(2303, 1)) //nolint:gosec // A fixed sequence of test prices needs no cryptographic randomness
	for range 20000 {
		a, decimalBase := asset.PerpetualContract, uint64(perpetualPriceDecimalBase)
		if random.IntN(2) == 0 {
			a, decimalBase = asset.Spot, spotPriceDecimalBase
		}
		sizeDecimals := random.Uint64N(decimalBase + 1)
		side := order.Buy
		if random.IntN(2) == 0 {
			side = order.Sell
		}
		// Rounding each product first keeps an architecture that fuses multiplies and adds to the same prices
		bound := slippagePrice(math.Pow(10, float64(random.Float64()*20)-6), float64(random.Float64()*0.99)+0.001, side)
		// roundMarketPrice absorbs four units in the last place of the bound's tick count, at most eight of the bound's own
		slack := 8 * (math.Nextafter(bound, math.Inf(1)) - bound)
		result, err := roundMarketPrice(bound, side, a, sizeDecimals)
		if side == order.Buy && errors.Is(err, errInvalidMarketPrice) {
			require.Greaterf(t, math.Pow10(-int(decimalBase-sizeDecimals)), bound, "roundMarketPrice must only refuse a buy bounded below the smallest price, got %v %s with %d size decimals", bound, a, sizeDecimals)
			continue
		}
		require.NoErrorf(t, err, "roundMarketPrice must not error for a %s at %v %s with %d size decimals", side, bound, a, sizeDecimals)
		require.NoErrorf(t, validateLimitPrice(result, a, sizeDecimals), "roundMarketPrice must return a valid price for a %s at %v %s with %d size decimals, got %v", side, bound, a, sizeDecimals, result)
		beyond := nextValidPrice(t, result, side.IsLong(), a, sizeDecimals)
		if side == order.Buy {
			require.LessOrEqualf(t, result, bound+slack, "roundMarketPrice must not raise a buy above %v %s with %d size decimals", bound, a, sizeDecimals)
			require.Greaterf(t, beyond, bound-slack, "roundMarketPrice must round a buy at %v %s with %d size decimals to the highest valid price within it, got %v", bound, a, sizeDecimals, result)
		} else {
			require.GreaterOrEqualf(t, result, bound-slack, "roundMarketPrice must not lower a sell below %v %s with %d size decimals", bound, a, sizeDecimals)
			require.Lessf(t, beyond, bound+slack, "roundMarketPrice must round a sell at %v %s with %d size decimals to the lowest valid price within it, got %v", bound, a, sizeDecimals, result)
		}
	}
}

// nextValidPrice returns the valid price next to a valid price, above it or below it, found as the smallest power of ten
// step that validateLimitPrice accepts, or zero when no valid price lies below it
func nextValidPrice(t *testing.T, price float64, above bool, a asset.Item, sizeDecimals uint64) float64 {
	t.Helper()
	for exponent := -8; exponent <= 20; exponent++ {
		next := price - math.Pow10(exponent)
		if above {
			next = price + math.Pow10(exponent)
		}
		if next <= 0 {
			return 0
		}
		if next != price && validateLimitPrice(next, a, sizeDecimals) == nil {
			return next
		}
	}
	require.FailNowf(t, "no valid price found", "nextValidPrice must find a valid price next to %v", price)
	return 0
}

func TestSlippagePrice(t *testing.T) {
	t.Parallel()
	for side, exp := range map[order.Side]float64{order.Buy: 101, order.Bid: 101, order.Long: 101, order.Sell: 99, order.Ask: 99, order.Short: 99} {
		t.Run(side.String(), func(t *testing.T) {
			t.Parallel()
			assert.InDelta(t, exp, slippagePrice(100, 0.01, side), 1e-12, "slippagePrice should raise the price of an order that buys and lower that of one that sells")
		})
	}
}
