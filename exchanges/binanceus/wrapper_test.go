package binanceus

import (
	"cmp"
	"context"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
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
	"github.com/thrasher-corp/gocryptotrader/core"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/deposit"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/mock"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/logtest"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/standin"
	testutils "github.com/thrasher-corp/gocryptotrader/internal/testing/utils"
	"github.com/thrasher-corp/gocryptotrader/portfolio/withdraw"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// routedTestExchange returns an exchange named after the test whose REST requests are answered by the handler of
// their method and path, failing the test for any other request
func routedTestExchange(t *testing.T, routes map[string]http.HandlerFunc) *Exchange {
	t.Helper()
	return newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
		handler, ok := routes[r.Method+" "+r.URL.Path]
		if !assert.Truef(t, ok, "%s %s should not be requested", r.Method, r.URL.Path) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		handler(w, r)
	})
}

// reply returns a handler answering every request with body, after checking its query, less any timestamp, signature
// and recvWindow, against exp when exp is not nil
func reply(t *testing.T, exp url.Values, body string) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		if exp != nil {
			q := r.URL.Query()
			q.Del("timestamp")
			q.Del("signature")
			q.Del("recvWindow")
			assert.Equalf(t, exp, q, "%s %s should send the expected parameters", r.Method, r.URL.Path)
		}
		writeResponse(t, w, body)
	}
}

// connectWebsocketAPI connects ex to a local WebSocket API server and lets it send requests with credentials there. The
// server answers each method with its result in results and fails the test when sent another, while ex keeps its REST
// routes, so that a request over the wrong transport fails the test too. It returns the count of the server's requests
func connectWebsocketAPI(t *testing.T, ex *Exchange, results map[string]string) *atomic.Int32 {
	t.Helper()
	requests := new(atomic.Int32)
	useMockWebsocket(t, ex, ex.websocketAPIConnectionSetup(ex.Config), func(tb testing.TB, msg []byte, w *gws.Conn) error {
		tb.Helper()
		requests.Add(1)
		var req WebsocketAPIRequest
		require.NoError(tb, json.Unmarshal(msg, &req), "request must decode")
		result, ok := results[req.Method]
		assert.Truef(tb, ok, "%s should not be requested", req.Method)
		return w.WriteMessage(gws.TextMessage, []byte(`{"id":"`+req.ID+`","status":200,"result":`+result+`}`))
	})
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	return requests
}

// assertOneAccount checks that call makes every request, which replies answers in turn, for the account it began with
// when the configured account or the one its context carries changes before the first reply arrives, and that it returns
// the error resolving its account
func assertOneAccount(t *testing.T, replies []string, call func(context.Context, *Exchange) error) {
	t.Helper()
	first := &accounts.Credentials{Key: "account-a-key", Secret: "account-a-secret"}
	second := &accounts.Credentials{Key: "account-b-key", Secret: "account-b-secret"}
	t.Run("no account", func(t *testing.T) {
		t.Parallel()
		ex := newLocalTestExchange(t)
		ex.SetCredentials(nil)
		ex.SkipAuthCheck = false
		assert.ErrorIs(t, call(t.Context(), ex), exchange.ErrCredentialsAreEmpty, "the call should return the error resolving its account")
	})
	for _, tc := range []struct {
		name    string
		carried bool
	}{
		{name: "the configured account changes"},
		{name: "the account its context carries changes", carried: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, configured := t.Context(), first
			store := new(accounts.ContextCredentialsStore)
			store.Load(first)
			if tc.carried {
				ctx, configured = context.WithValue(ctx, accounts.ContextCredentialsFlag, store), second
			}
			var ex *Exchange
			var keys []string
			ex = newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
				keys = append(keys, r.Header.Get("X-MBX-APIKEY"))
				ex.SetCredentials(second)
				store.Load(second)
				writeResponse(t, w, replies[min(len(keys), len(replies))-1])
			})
			ex.SetCredentials(configured)
			require.NoError(t, call(ctx, ex), "the call must not error")
			assert.Equal(t, slices.Repeat([]string{first.Key}, len(replies)), keys, "every request should be made for the account the call began with")
		})
	}
}

// replyInTurn, given at least one body, returns a handler answering its requests with bodies in turn, and any later
// ones with the last, after checking each query as reply does when exp is not nil
func replyInTurn(t *testing.T, exp url.Values, bodies ...string) http.HandlerFunc {
	t.Helper()
	var requests atomic.Int32
	return func(w http.ResponseWriter, r *http.Request) {
		reply(t, exp, bodies[min(int(requests.Add(1)), len(bodies))-1])(w, r)
	}
}

// replyError returns a handler answering every request with a Binance.US error
func replyError(t *testing.T, code int, msg string) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		writeResponse(t, w, `{"code":`+strconv.Itoa(code)+`,"msg":"`+msg+`"}`)
	}
}

// recordedTickerReply returns the 24hr ticker response testdata/http.json records for query, matched as the mock server
// matches requests
func recordedTickerReply(t *testing.T, query url.Values) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "http.json"))
	require.NoError(t, err, "ReadFile must not error for the recorded responses")
	var recorded mock.VCRMock
	require.NoError(t, json.Unmarshal(data, &recorded), "the recorded responses must decode")
	reply, err := mock.MatchAndGetResponse(recorded.Routes["/api/v3/ticker/24hr"][http.MethodGet], query, true)
	require.NoErrorf(t, err, "testdata/http.json must record a 24hr ticker response for %s", query.Encode())
	return string(reply)
}

// recordedSpotTickers are the symbols whose 24hr tickers testdata/http.json records, with the tickers those convert to,
// less the exchange name, which each test takes from its own exchange
var recordedSpotTickers = []struct {
	name   string
	symbol string
	exp    ticker.Price
}{
	{
		name:   "recorded reply",
		symbol: "BTCUSDT",
		exp: ticker.Price{
			Last:                       73716.55,
			LastSize:                   0.00198,
			VolumeWeightedAveragePrice: 73982.27701898,
			High:                       74797.33,
			Low:                        73398.96,
			Bid:                        73735.39,
			BidSize:                    0.00626,
			Ask:                        73735.4,
			AskSize:                    0.02715,
			BaseVolume:                 52.65434,
			QuoteVolume:                3895487.9681315,
			Open:                       73844.32,
			PercentChange24Hour:        -0.173,
			Close:                      73716.55,
			PreviousClose:              73814.69,
			Pair:                       currency.NewBTCUSDT(),
			AssetType:                  asset.Spot,
			LastUpdated:                time.UnixMilli(1794464780886),
		},
	},
	{
		name:   "recorded reply of a market sharing a base with BTCUSDT",
		symbol: "BTCUSD",
		exp: ticker.Price{
			Last: 59910.86, LastSize: 0.00018, VolumeWeightedAveragePrice: 60468.52878059, High: 61443.55, Low: 59461.09,
			Bid: 59914.25, BidSize: 0.00018, Ask: 59914.26, AskSize: 0.00114, BaseVolume: 151.89491, QuoteVolume: 9184861.7369608,
			Open: 60848.57, PercentChange24Hour: -1.541, Close: 59910.86, PreviousClose: 60848.56, Pair: currency.NewBTCUSD(),
			AssetType: asset.Spot, LastUpdated: time.UnixMilli(1796202915344),
		},
	},
	{
		name:   "recorded reply of a market without a trade in its window",
		symbol: "FORTHUSDT",
		exp: ticker.Price{
			Bid: 0.1, BidSize: 19.23, Ask: 0.114, AskSize: 81.64, PreviousClose: 0.168, Pair: currency.NewPair(currency.FORTH, currency.USDT),
			AssetType: asset.Spot, LastUpdated: time.UnixMilli(1796197264231),
		},
	},
	{
		name:   "recorded reply of a market in BREAK status without a previous close",
		symbol: "LRCUSDT",
		exp: ticker.Price{
			Last: 0.01589, LastSize: 1410, VolumeWeightedAveragePrice: 0.06760783, High: 0.1265, Low: 0.01355,
			BaseVolume: 3548137, QuoteVolume: 239881.82696, Open: 0.106, PercentChange24Hour: -85.009, Close: 0.01589,
			Pair: currency.NewPair(currency.LRC, currency.USDT), AssetType: asset.Spot, LastUpdated: time.UnixMilli(1795059005332),
		},
	},
	{
		name:   "recorded reply of a market whose previous close equals its latest price",
		symbol: "ICPUSD",
		exp: ticker.Price{
			Last: 1.985, LastSize: 103.59, VolumeWeightedAveragePrice: 1.985, High: 1.985, Low: 1.985, Bid: 1.944, BidSize: 206.08,
			Ask: 1.96, AskSize: 2.5, BaseVolume: 103.59, QuoteVolume: 205.62615, Open: 1.985, Close: 1.985, PreviousClose: 1.985,
			Pair: currency.NewPair(currency.ICP, currency.USD), AssetType: asset.Spot, LastUpdated: time.UnixMilli(1796202912447),
		},
	},
}

const testExchangeInfo = `{"timezone":"UTC","serverTime":1794466395184,"symbols":[` +
	`{"symbol":"BTCUSDT","status":"TRADING","baseAsset":"BTC","quoteAsset":"USDT","isSpotTradingAllowed":true,"filters":[` +
	`{"filterType":"PRICE_FILTER","minPrice":"0.01000000","maxPrice":"1000000.00000000","tickSize":"0.01000000"},` +
	`{"filterType":"PERCENT_PRICE_BY_SIDE","bidMultiplierUp":"5","bidMultiplierDown":"0.2","askMultiplierUp":"4","askMultiplierDown":"0.1","avgPriceMins":5},` +
	`{"filterType":"LOT_SIZE","minQty":"0.00001000","maxQty":"9000.00000000","stepSize":"0.00001000"},` +
	`{"filterType":"NOTIONAL","minNotional":"1.00000000","applyMinToMarket":true,"maxNotional":"9000000.00000000","applyMaxToMarket":false,"avgPriceMins":5},` +
	`{"filterType":"ICEBERG_PARTS","limit":10},` +
	`{"filterType":"MARKET_LOT_SIZE","minQty":"0.00000000","maxQty":"40.00000000","stepSize":"0.00000000"},` +
	`{"filterType":"MAX_NUM_ORDERS","maxNumOrders":200},` +
	`{"filterType":"MAX_NUM_ALGO_ORDERS","maxNumAlgoOrders":5}]},` +
	`{"symbol":"ETHUSDT","status":"BREAK","baseAsset":"ETH","quoteAsset":"USDT","isSpotTradingAllowed":true,"filters":[]},` +
	`{"symbol":"LTCUSDT","status":"TRADING","baseAsset":"LTC","quoteAsset":"USDT","isSpotTradingAllowed":false,"filters":[]}]}`

// testUnlistedExchangeInfo lists two invented symbols no available pairs have, one trading and one halted, whose
// symbols alone give the wrong pairs: currency.NewPairFromString splits both after three letters, and the halted one's
// quote asset is not the USD its symbol ends with, as for six symbols Binance.US lists
const testUnlistedExchangeInfo = `{"symbols":[{"symbol":"BTCUSDT","status":"TRADING","baseAsset":"BTC","quoteAsset":"USDT"},` +
	`{"symbol":"NEWCOINUSDT","status":"TRADING","baseAsset":"NEWCOIN","quoteAsset":"USDT"},` +
	`{"symbol":"OLDCOINUSD","status":"BREAK","baseAsset":"OLDCOIN","quoteAsset":"USD4"}]}`

const testRefusedExchangeInfo = `{"code":-1000,"msg":"An unknown error occurred while processing the request."}`

func TestSetDefaults(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.SetDefaults()
	assert.Equal(t, "Binanceus", ex.Name, "SetDefaults should name the exchange")
	for endpoint, exp := range map[exchange.URL]string{
		exchange.RestSpot:       apiURL,
		exchange.WebsocketSpot:  websocketStreamsURL,
		exchange.WebsocketTrade: websocketAPIURL,
	} {
		t.Run(endpoint.String(), func(t *testing.T) {
			t.Parallel()
			got, err := ex.API.Endpoints.GetURL(endpoint)
			require.NoErrorf(t, err, "GetURL must not error for %s", endpoint)
			assert.Equalf(t, exp, got, "SetDefaults should set the %s endpoint", endpoint)
		})
	}
	capacities := make([]kline.IntervalCapacity, len(documentedKlineIntervals))
	for i := range documentedKlineIntervals {
		capacities[i].Interval = documentedKlineIntervals[i].Interval
	}
	assert.Equal(t, kline.DeployExchangeIntervals(capacities...), ex.Features.Enabled.Kline.Intervals, "SetDefaults should offer every documented kline interval")

	t.Run("rate limits shared across instances", func(t *testing.T) {
		t.Parallel()
		other := new(Exchange)
		other.SetDefaults()
		definitions, otherDefinitions := ex.Requester.GetRateLimiterDefinitions(), other.Requester.GetRateLimiterDefinitions()
		require.Len(t, definitions, len(rateLimits), "SetDefaults must install every endpoint limit")
		require.Len(t, otherDefinitions, len(rateLimits), "SetDefaults must install every endpoint limit")
		for epl, limiter := range rateLimits {
			require.Containsf(t, definitions, epl, "SetDefaults must install endpoint limit %d", epl)
			require.Containsf(t, otherDefinitions, epl, "SetDefaults must install endpoint limit %d", epl)
			assert.Truef(t, limiter.SharesBudgetWith(definitions[epl]), "endpoint limit %d should draw on the package's limiter", epl)
			assert.Truef(t, definitions[epl].SharesBudgetWith(otherDefinitions[epl]), "endpoint limit %d should draw on the same limiter in both instances", epl)
		}
	})
}

// TestSetup is not parallel: its previous configuration's rows load it through config.LoadConfig, which sets the global
// logger, database and bank account settings
func TestSetup(t *testing.T) {
	ex := new(Exchange)
	ex.SetDefaults()
	cfg, err := ex.GetStandardConfig()
	require.NoError(t, err, "GetStandardConfig must not error")
	cfg.Enabled = false
	require.NoError(t, ex.Setup(cfg), "Setup must not error for a disabled exchange")
	assert.False(t, ex.IsEnabled(), "Setup should leave a disabled exchange disabled")
	assert.Error(t, ex.Setup(nil), "Setup should error without a configuration")

	ex = new(Exchange)
	ex.SetDefaults()
	// Accounts of its own keep SetupDefaults from registering the exchange in the global accounts store
	ex.Accounts = accounts.MustNewAccounts(&ex.Base)
	t.Cleanup(func() { assert.NoError(t, ex.Shutdown(), "Shutdown should not error") })
	cfg, err = ex.GetStandardConfig()
	require.NoError(t, err, "GetStandardConfig must not error")
	cfg.API.AuthenticatedWebsocketSupport = true
	ex.wsAPI.set(newFakeConnection(), time.Second)
	require.NoError(t, ex.Setup(cfg), "Setup must not error")
	assert.NotNil(t, ex.orderbookSync, "Setup should set up the order book synchronisation")
	assert.Nil(t, ex.wsAPI.kept(), "Setup should forget a WebSocket API connection of an earlier setup")

	t.Run("a previous version's configuration", func(t *testing.T) {
		// The configuration a previous version saved, from upstream's test configuration, holds neither the WebSocket API
		// endpoint nor subscriptions, as that version had no WebSocket API connection and ignored configured subscriptions
		raw, err := os.ReadFile("testdata/previous_config.json")
		require.NoError(t, err, "ReadFile must not error")
		root, err := testutils.RootPathFromCWD()
		require.NoError(t, err, "RootPathFromCWD must not error")
		data, err := os.ReadFile(filepath.Join(root, "testdata", "configtest.json"))
		require.NoError(t, err, "ReadFile must not error for the test configuration")
		var saved map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(data, &saved), "the test configuration must decode")
		var exchanges []json.RawMessage
		require.NoError(t, json.Unmarshal(saved["exchanges"], &exchanges), "the test configuration's exchanges must decode")
		at := slices.IndexFunc(exchanges, func(e json.RawMessage) bool {
			var named struct {
				Name string `json:"name"`
			}
			return json.Unmarshal(e, &named) == nil && named.Name == "Binanceus"
		})
		require.NotEqual(t, -1, at, "the test configuration must hold Binance.US")
		var set func(t *testing.T, document json.RawMessage, value any, path ...string) json.RawMessage
		set = func(t *testing.T, document json.RawMessage, value any, path ...string) json.RawMessage {
			t.Helper()
			var fields map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(document, &fields), "the previous configuration must decode")
			if len(path) > 1 {
				fields[path[0]] = set(t, fields[path[0]], value, path[1:]...)
			} else {
				encoded, err := json.Marshal(value)
				require.NoError(t, err, "Marshal must not error for the value")
				fields[path[0]] = encoded
			}
			out, err := json.Marshal(fields)
			require.NoError(t, err, "Marshal must not error for the previous configuration")
			return out
		}
		const defaultAPIURL, defaultStreamsURL = "https://api.binance.us", "wss://stream.binance.us:9443/stream"
		for _, shape := range []struct {
			name      string
			endpoints map[exchange.URL]string
			pairs     string
			symbols   []string
		}{
			{
				name:      "as saved",
				endpoints: map[exchange.URL]string{exchange.RestSpot: defaultAPIURL, exchange.RestSpotSupplementary: defaultAPIURL, exchange.WebsocketSpot: defaultStreamsURL, exchange.WebsocketSpotSupplementary: defaultStreamsURL},
				symbols:   []string{"btcusdt", "ethusdt", "ltcusdt", "adausdt"},
			},
			{
				name: "configured endpoints and fewer enabled pairs",
				endpoints: map[exchange.URL]string{
					exchange.RestSpot:                   "https://rest.example.com/custom-rest",
					exchange.RestSpotSupplementary:      "https://rest-supplementary.example.com/custom-rest",
					exchange.WebsocketSpot:              "wss://streams.example.com/custom-stream",
					exchange.WebsocketSpotSupplementary: "wss://streams-supplementary.example.com/custom-stream",
				},
				pairs:   "BTC-USDT,ADA-USDT",
				symbols: []string{"btcusdt", "adausdt"},
			},
		} {
			// Every combination of the exchange disabled, the websocket disabled, authenticated REST support, authenticated
			// websocket support and credentials in place of the saved placeholders
			for combination := range 32 {
				exchangeDisabled, websocketDisabled, restAuthenticated, websocketAuthenticated, credentials := combination&1 != 0, combination&2 != 0, combination&4 != 0, combination&8 != 0, combination&16 != 0
				name := []string{shape.name}
				for _, setting := range []struct {
					on   bool
					name string
				}{
					{exchangeDisabled, "exchange disabled"},
					{websocketDisabled, "websocket disabled"},
					{restAuthenticated, "authenticated REST support"},
					{websocketAuthenticated, "authenticated websocket support"},
					{credentials, "credentials"},
				} {
					if setting.on {
						name = append(name, setting.name)
					}
				}
				t.Run(strings.Join(name, ", "), func(t *testing.T) {
					endpoints := make(map[string]string, len(shape.endpoints)+1)
					for endpoint, u := range shape.endpoints {
						endpoints[endpoint.String()] = u
					}
					entry := set(t, raw, !exchangeDisabled, "enabled")
					entry = set(t, entry, !websocketDisabled, "features", "enabled", "websocketAPI")
					entry = set(t, entry, restAuthenticated, "api", "authenticatedSupport")
					entry = set(t, entry, websocketAuthenticated, "api", "authenticatedWebsocketApiSupport")
					entry = set(t, entry, endpoints, "api", "urlEndpoints")
					if credentials {
						entry = set(t, entry, map[string]string{"key": "mock-api-key", "secret": "mock-api-secret"}, "api", "credentials")
					}
					if shape.pairs != "" {
						entry = set(t, entry, shape.pairs, "currencyPairs", "pairs", "spot", "enabled")
					}
					var exp config.Exchange
					require.NoError(t, json.Unmarshal(entry, &exp), "the row's configuration must decode")
					if !exchangeDisabled && !credentials {
						// The loader turns authenticated support off while the credentials are the saved placeholders
						exp.API.AuthenticatedSupport, exp.API.AuthenticatedWebsocketSupport = false, false
					}
					rowExchanges := slices.Clone(exchanges)
					rowExchanges[at] = entry
					exchangesData, err := json.Marshal(rowExchanges)
					require.NoError(t, err, "Marshal must not error for the exchanges")
					rowSaved := maps.Clone(saved)
					rowSaved["exchanges"] = exchangesData
					rowData, err := json.Marshal(rowSaved)
					require.NoError(t, err, "Marshal must not error for the configuration")
					path := filepath.Join(t.TempDir(), "config.json")
					require.NoError(t, os.WriteFile(path, rowData, 0o600), "WriteFile must not error")

					cfg := new(config.Config)
					require.NoError(t, cfg.LoadConfig(path, true), "LoadConfig must load the previous configuration")
					exch, err := cfg.GetExchangeConfig("Binanceus")
					require.NoError(t, err, "GetExchangeConfig must not error")
					assert.Equal(t, &exp, exch, "LoadConfig should load the previous configuration as saved")
					ex := new(Exchange)
					ex.SetDefaults()
					// Accounts of its own keep SetupDefaults from registering the exchange in the global accounts store
					ex.Accounts = accounts.MustNewAccounts(&ex.Base)
					t.Cleanup(func() { assert.NoError(t, ex.Shutdown(), "Shutdown should not error") })
					require.NoError(t, ex.Setup(exch), "Setup must not error")
					if exchangeDisabled {
						assert.False(t, ex.IsEnabled(), "Setup should leave a disabled exchange disabled")
						return
					}
					assert.Equal(t, !websocketDisabled, ex.Websocket.IsEnabled(), "a previous configuration should keep its websocket setting")
					for endpoint, u := range shape.endpoints {
						got, err := ex.API.Endpoints.GetURL(endpoint)
						require.NoErrorf(t, err, "GetURL must not error for %s", endpoint)
						assert.Equalf(t, u, got, "a previous configuration should keep its %s endpoint", endpoint)
					}
					u, err := ex.API.Endpoints.GetURL(exchange.WebsocketTrade)
					require.NoError(t, err, "GetURL must not error")
					assert.Equal(t, websocketAPIURL, u, "a previous configuration should take the WebSocket API's default endpoint")
					endpoints[exchange.WebsocketTrade.String()] = websocketAPIURL
					assert.Equal(t, endpoints, exch.API.Endpoints, "Setup should save the WebSocket API's default endpoint beside the saved endpoints")
					expURLs := []string{shape.endpoints[exchange.WebsocketSpot]}
					if exp.API.AuthenticatedWebsocketSupport {
						expURLs = append(expURLs, websocketAPIURL)
					}
					urls, err := ex.Websocket.GetConfiguredWebsocketURLs()
					require.NoError(t, err, "GetConfiguredWebsocketURLs must not error")
					assert.ElementsMatch(t, expURLs, urls, "a previous configuration should set up the streams, and the WebSocket API only with authenticated websocket support")
					assert.Equal(t, exp.API.AuthenticatedWebsocketSupport, ex.Websocket.CanUseAuthenticatedEndpoints(), "a previous configuration should let the websocket use authenticated endpoints only with authenticated websocket support")
					channels := make([]string, len(exch.Features.Subscriptions))
					for i, s := range exch.Features.Subscriptions {
						channels[i] = s.Channel
					}
					assert.Equal(t, []string{subscription.TickerChannel, subscription.AllTradesChannel, subscription.CandlesChannel, subscription.OrderbookChannel}, channels,
						"a previous configuration should take the default subscriptions, the streams the previous version subscribed")
					// The streams the previous version subscribed for each enabled pair
					previousStreams := make([]string, 0, 4*len(shape.symbols))
					for _, symbol := range shape.symbols {
						for _, stream := range []string{"ticker", "trade", "kline_1m", "depth@100ms"} {
							previousStreams = append(previousStreams, symbol+"@"+stream)
						}
					}
					subs, err := ex.generateSubscriptions(t.Context())
					require.NoError(t, err, "generateSubscriptions must not error")
					assert.ElementsMatch(t, previousStreams, subs.QualifiedChannels(), "a previous configuration should subscribe the streams the previous version subscribed")
				})
			}
		}
	})

	t.Run("sets up its connections", func(t *testing.T) {
		// The endpoints are spelled out rather than taken from the package's constants, so a wrong default fails too
		const streamsURL, apiURL = "wss://stream.binance.us:9443/stream", "wss://ws-api.binance.us:443/ws-api/v3"
		const configuredStreamsURL, configuredAPIURL = "wss://streams.example.com/custom-stream", "wss://api.example.com/custom-ws-api"
		for _, endpoints := range []struct {
			name       string
			configured map[exchange.URL]string
			streams    string
			api        string
		}{
			{name: "default endpoints", streams: streamsURL, api: apiURL},
			{name: "configured endpoints", configured: map[exchange.URL]string{exchange.WebsocketSpot: configuredStreamsURL, exchange.WebsocketTrade: configuredAPIURL}, streams: configuredStreamsURL, api: configuredAPIURL},
			{name: "a configured WebSocket API endpoint alone", configured: map[exchange.URL]string{exchange.WebsocketTrade: configuredAPIURL}, streams: streamsURL, api: configuredAPIURL},
			{name: "a configured streams endpoint alone", configured: map[exchange.URL]string{exchange.WebsocketSpot: configuredStreamsURL}, streams: configuredStreamsURL, api: apiURL},
			{name: "a configured supplementary websocket endpoint", configured: map[exchange.URL]string{exchange.WebsocketSpotSupplementary: "wss://supplementary.example.com/custom-stream"}, streams: streamsURL, api: apiURL},
		} {
			// Every combination of the websocket disabled, authenticated REST support, authenticated websocket support, no
			// credentials and every subscription disabled, with the WebSocket API connection kept from an earlier setup closed,
			// connected with a User Data Stream, connected with its User Data Stream unsubscribed, connected with no account
			// configured, or connected carrying the configured account's and other accounts' User Data Streams and requests
			for combination := range 160 {
				websocketDisabled, restAuthenticated, websocketAuthenticated, noCredentials, noSubscriptions := combination&1 != 0, combination&2 != 0, combination&4 != 0, combination&8 != 0, combination&16 != 0
				keptSubscribed, keptUnsubscribed, keptWithoutAccount, keptShared := combination/32 == 1, combination/32 == 2, combination/32 == 3, combination/32 == 4
				name := []string{endpoints.name}
				for _, setting := range []struct {
					on   bool
					name string
				}{
					{websocketDisabled, "websocket disabled"},
					{restAuthenticated, "authenticated REST support"},
					{websocketAuthenticated, "authenticated websocket support"},
					{noCredentials, "no credentials"},
					{noSubscriptions, "every subscription disabled"},
					{keptSubscribed, "a connected WebSocket API connection with a User Data Stream kept"},
					{keptUnsubscribed, "a connected WebSocket API connection with its User Data Stream unsubscribed kept"},
					{keptWithoutAccount, "a connected WebSocket API connection with no account configured kept"},
					{keptShared, "a connected WebSocket API connection carrying several accounts' User Data Streams kept"},
				} {
					if setting.on {
						name = append(name, setting.name)
					}
				}
				exp := []string{endpoints.streams}
				if websocketAuthenticated {
					exp = append(exp, endpoints.api)
				}
				t.Run(strings.Join(name, ", "), func(t *testing.T) {
					t.Parallel()
					ex := new(Exchange)
					ex.SetDefaults()
					// Accounts of its own keep SetupDefaults from registering the exchange in the global accounts store
					ex.Accounts = accounts.MustNewAccounts(&ex.Base)
					t.Cleanup(func() { assert.NoError(t, ex.Shutdown(), "Shutdown should not error") })
					cfg, err := ex.GetStandardConfig()
					require.NoError(t, err, "GetStandardConfig must not error")
					cfg.Features = &config.FeaturesConfig{Enabled: config.FeaturesEnabledConfig{Websocket: !websocketDisabled}}
					if noSubscriptions {
						cfg.Features.Subscriptions = defaultSubscriptions.Clone()
						for _, s := range cfg.Features.Subscriptions {
							s.Enabled = false
						}
					}
					cfg.API.AuthenticatedSupport = restAuthenticated
					cfg.API.AuthenticatedWebsocketSupport = websocketAuthenticated
					if !noCredentials {
						cfg.API.Credentials.Key, cfg.API.Credentials.Secret = "mock-api-key", "mock-api-secret"
					}
					if endpoints.configured != nil {
						cfg.API.Endpoints = make(map[string]string, len(endpoints.configured))
						for endpoint, u := range endpoints.configured {
							cfg.API.Endpoints[endpoint.String()] = u
						}
					}
					kept, limit := newFakeConnection(), time.Second
					// The account an earlier setup configured, for the connected kept connections that have one
					account := &accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"}
					if keptWithoutAccount || keptShared {
						// An earlier authenticated setup of the exchange leaves its configuration, the flag and any account it
						// configured in place through SetDefaults, and kept its connection with the limit this configuration gives
						earlier := *cfg
						earlier.API.Endpoints = maps.Clone(cfg.API.Endpoints)
						earlier.API.AuthenticatedWebsocketSupport = true
						earlier.API.Credentials.Key, earlier.API.Credentials.Secret = "", ""
						if keptShared {
							earlier.API.Credentials.Key, earlier.API.Credentials.Secret = account.Key, account.Secret
						}
						features := *cfg.Features
						features.Enabled.Websocket, features.Subscriptions = true, cfg.Features.Subscriptions.Clone()
						earlier.Features = &features
						require.NoError(t, ex.Setup(&earlier), "Setup must not error for the earlier configuration")
						earlierRequester := ex.Requester
						t.Cleanup(func() { assert.NoError(t, earlierRequester.Shutdown(), "Shutdown should not error") })
						ex.SetDefaults()
						limit = websocketAPIResponseLimit(cfg)
					}
					switch {
					case keptSubscribed:
						ex.SetCredentials(account)
						ex.userData.expect("kept", account)
						ex.userData.recordResponse("kept", []byte(`{"result":{"subscriptionId":1}}`))
						recorded, ok := ex.userData.credentials(1)
						require.True(t, ok, "the kept connection's User Data Stream subscription must be recorded")
						require.True(t, ex.isConfiguredAccount(recorded), "the kept connection's User Data Stream subscription must be the configured account's")
					case keptUnsubscribed:
						ex.SetCredentials(account)
						ex.userData.setWanted(false)
					case keptShared:
						ex.SetCredentials(account)
						ex.userData.expect("kept", account)
						ex.userData.recordResponse("kept", []byte(`{"result":{"subscriptionId":0}}`))
						ex.userData.expect("other", &accounts.Credentials{Key: "other-api-key", Secret: "other-api-secret"})
						ex.userData.recordResponse("other", []byte(`{"result":{"subscriptionId":1}}`))
						ex.userData.expect("another", &accounts.Credentials{Key: "another-api-key", Secret: "another-api-secret"})
						ex.userData.recordResponse("another", []byte(`{"result":{"subscriptionId":2}}`))
						ex.userData.expect("awaited", &accounts.Credentials{Key: "awaited-api-key", Secret: "awaited-api-secret"})
						ex.userData.expect("abandoned", &accounts.Credentials{Key: "abandoned-api-key", Secret: "abandoned-api-secret"})
						ex.userData.returned("abandoned")
						_, ok := ex.userData.credentials(2)
						require.True(t, ok, "subscription 2 must be recorded on the kept connection")
					case keptWithoutAccount:
					default:
						require.NoError(t, kept.Shutdown(), "Shutdown must not error")
					}
					ex.wsAPI.set(kept, limit)
					require.NoError(t, ex.Setup(cfg), "Setup must not error")
					assert.NotNil(t, ex.orderbookSync, "Setup should set up the order book synchronisation")
					urls, err := ex.Websocket.GetConfiguredWebsocketURLs()
					require.NoError(t, err, "GetConfiguredWebsocketURLs must not error")
					assert.ElementsMatch(t, exp, urls, "Setup should set up the expected connections")
					assert.Equal(t, websocketAuthenticated, ex.Websocket.CanUseAuthenticatedEndpoints(), "Setup should let the websocket use authenticated endpoints only with authenticated websocket support")
					assert.Nil(t, ex.wsAPI.kept(), "Setup should forget a WebSocket API connection of an earlier setup")
					// The manager refuses a second connection with the same URL and message filter
					streams := ex.streamConnectionSetup(cfg)
					streams.URL = endpoints.streams
					assert.Error(t, ex.Websocket.SetupNewConnection(streams), "SetupNewConnection should refuse the streams' setup again")
					if websocketAuthenticated {
						api := ex.websocketAPIConnectionSetup(cfg)
						api.URL = endpoints.api
						assert.Error(t, ex.Websocket.SetupNewConnection(api), "SetupNewConnection should refuse the WebSocket API's setup again")
					}
				})
			}
		}
	})

	t.Run("keeps the WebSocket API connection when it sets up no connection", func(t *testing.T) {
		ex := newWebsocketTestExchange(t)
		// The configuration Setup is given again matches the exchange's own settings, which SetupDefaults applies before
		// the websocket refuses a second setup
		ex.SetCredentials(&accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
		ex.Config.API.Credentials.Key, ex.Config.API.Credentials.Secret = "mock-api-key", "mock-api-secret"
		ex.Config.API.AuthenticatedSupport, ex.Config.API.AuthenticatedWebsocketSupport = true, true
		useMockWebsocket(t, ex, ex.websocketAPIConnectionSetup(ex.Config), websocketAPIMock)
		require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
		kept := ex.wsAPI.kept()
		require.NotNil(t, kept, "the WebSocket API connection must be kept")
		answers := func(when string) {
			t.Helper()
			assert.Samef(t, kept, ex.wsAPI.kept(), "Setup should keep the WebSocket API connection %s", when)
			_, err := ex.WebsocketAPI().GetExchangeServerTime(t.Context())
			assert.NoErrorf(t, err, "the WebSocket API connection should answer a public request %s", when)
			_, err = ex.WebsocketAPI().GetAccount(t.Context())
			assert.NoErrorf(t, err, "the WebSocket API connection should answer a signed request %s", when)
		}
		assert.Error(t, ex.Setup(nil), "Setup should error without a configuration")
		answers("when it refuses a configuration")
		assert.Error(t, ex.Setup(ex.Config), "Setup should error once the websocket is set up")
		answers("when the websocket refuses a second setup")
		disabled := *ex.Config
		disabled.Enabled = false
		require.NoError(t, ex.Setup(&disabled), "Setup must not error for a disabled exchange")
		answers("when it only disables the exchange")
	})

	t.Run("synchronises order books for the websocket it sets up", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ex := new(Exchange)
			ex.SetDefaults()
			ex.Accounts = accounts.MustNewAccounts(&ex.Base)
			cfg, err := ex.GetStandardConfig()
			require.NoError(t, err, "GetStandardConfig must not error")
			cfg.Name = t.Name()
			cfg.Features = &config.FeaturesConfig{Enabled: config.FeaturesEnabledConfig{Websocket: true}}
			require.NoError(t, ex.Setup(cfg), "Setup must not error")
			// SetDefaults gives the exchange a new websocket, whose order books the next Setup must synchronise
			require.NoError(t, ex.Shutdown(), "Shutdown must not error")
			ex.SetDefaults()
			ex.Name = cfg.Name
			ex.Accounts = accounts.MustNewAccounts(&ex.Base)
			require.NoError(t, ex.Setup(cfg), "Setup must not error")
			t.Cleanup(func() { assert.NoError(t, ex.Shutdown(), "Shutdown should not error") })
			require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
			pair := currency.NewBTCUSDT()
			require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{pair}, false), "StorePairs must not error")
			require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{pair}, true), "StorePairs must not error")
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(nil, &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: "btcusdt@depth@100ms", Asset: asset.Spot, Pairs: currency.Pairs{pair}}),
				"AddSuccessfulSubscriptions must not error")
			// The snapshot arrives 3 seconds after its request, which the order book synchronisation Setup builds sends 2
			// seconds after the first update and waits up to 2 minutes for
			require.NoError(t, ex.SetHTTPClient(standin.Client(func(r *http.Request) (standin.Reply, error) {
				select {
				case <-r.Context().Done():
					return standin.Reply{}, r.Context().Err()
				case <-time.After(3 * time.Second):
					return orderBookResponse(100), nil
				}
			})), "SetHTTPClient must not error")
			update := []byte(`{"stream":"btcusdt@depth@100ms","data":{"e":"depthUpdate","E":1641806714000,"s":"BTCUSDT","U":101,"u":101,"b":[["69999","3"]],"a":[]}}`)
			require.NoError(t, ex.wsHandleData(t.Context(), nil, update), "wsHandleData must not error")
			time.Sleep(10 * time.Second)
			synctest.Wait()
			id, err := ex.Websocket.Orderbook.LastUpdateID(pair, asset.Spot)
			require.NoError(t, err, "LastUpdateID must not error once the order book has synchronised")
			assert.Equal(t, int64(101), id, "the order book should apply the update to the snapshot")
		})
	})

	t.Run("keeps each account's balance order", func(t *testing.T) {
		ex := new(Exchange)
		ex.SetDefaults()
		ex.Accounts = accounts.MustNewAccounts(&ex.Base)
		cfg, err := ex.GetStandardConfig()
		require.NoError(t, err, "GetStandardConfig must not error")
		cfg.Name = t.Name()
		cfg.API.AuthenticatedSupport = true
		setup := func(account string, enabled bool) {
			t.Helper()
			require.NoError(t, ex.Shutdown(), "Shutdown must not error")
			ex.SetDefaults()
			ex.Name = cfg.Name
			cfg.Enabled = enabled
			cfg.API.Credentials.Key, cfg.API.Credentials.Secret = "account-"+account+"-key", "account-"+account+"-secret"
			require.NoErrorf(t, ex.Setup(cfg), "Setup must not error for account %s", account)
		}
		t.Cleanup(func() { assert.NoError(t, ex.Shutdown(), "Shutdown should not error") })
		setup("A", true)
		accountA := configuredCredentials(t, ex)
		ex.recordBalanceSnapshot(accountA, time.UnixMilli(1794466000000))
		ex.recordBalanceEvent(accountA, time.UnixMilli(1794466000001), currency.ETH)
		keepsAccountA := func(when string) {
			t.Helper()
			assert.Equalf(t, time.UnixMilli(1794466000000), ex.balanceSnapshotTime(accountA), "account A's snapshot time should be kept %s", when)
			assert.Equalf(t, map[*currency.Item]time.Time{currency.ETH.Item: time.UnixMilli(1794466000001)}, ex.balanceEventTimes(accountA), "account A's event times should be kept %s", when)
		}
		for _, step := range []struct {
			account string
			enabled bool
			when    string
		}{
			{account: "A", enabled: true, when: "after a Setup with its credentials again"},
			{account: "B", enabled: true, when: "after a Setup with account B's credentials"},
			{account: "A", enabled: false, when: "after a Setup that disables the exchange"},
			{account: "A", enabled: true, when: "after a Setup enables the exchange again"},
		} {
			setup(step.account, step.enabled)
			keepsAccountA(step.when)
		}
	})
}

func TestParseOrderID(t *testing.T) {
	t.Parallel()
	id, err := parseOrderID("")
	require.NoError(t, err, "parseOrderID must not error for an empty ID")
	assert.Zero(t, id, "an empty ID should be 0")
	id, err = parseOrderID("12345")
	require.NoError(t, err, "parseOrderID must not error")
	assert.Equal(t, uint64(12345), id, "parseOrderID should parse the ID")
	_, err = parseOrderID("x")
	assert.ErrorIs(t, err, errInvalidOrderID, "parseOrderID should reject an ID that is not a number")
}

func TestFormatOrderListID(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "list-5", formatOrderListID(5), "formatOrderListID should tag the order list ID")
}

func TestParseSpotOrderID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		orderID string
		id      uint64
		isList  bool
		err     error
	}{
		{orderID: "", id: 0},
		{orderID: "7", id: 7},
		{orderID: "list-5", id: 5, isList: true},
		{orderID: "list-x", isList: true, err: errInvalidOrderID},
		{orderID: "x", err: errInvalidOrderID},
	} {
		t.Run(cmp.Or(tc.orderID, "empty"), func(t *testing.T) {
			t.Parallel()
			id, isList, err := parseSpotOrderID(tc.orderID)
			require.ErrorIsf(t, err, tc.err, "parseSpotOrderID must return the expected error for %q", tc.orderID)
			assert.Equalf(t, tc.id, id, "parseSpotOrderID should return the ID of %q", tc.orderID)
			assert.Equalf(t, tc.isList, isList, "parseSpotOrderID should report whether %q is an order list's", tc.orderID)
		})
	}
}

func TestRemainingAmount(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                          string
		original, executed, prevented types.Number
		status                        order.Status
		expected                      float64
	}{
		{name: "a partly filled order", original: 1.1, executed: 0.3, status: order.PartiallyFilled, expected: 0.8},
		{name: "a new order with part of its quantity prevented", original: 1.1, prevented: 0.3, status: order.New, expected: 0.8},
		{name: "a partly filled order with part of its quantity prevented", original: 1.1, executed: 0.3, prevented: 0.2, status: order.PartiallyFilled, expected: 0.6},
		{name: "a filled order with part of its quantity prevented", original: 1.1, executed: 0.8, prevented: 0.3, status: order.Filled, expected: 0},
		{name: "a filled order whose executed and prevented quantities add inexactly in binary", original: 0.3, executed: 0.1, prevented: 0.2, status: order.Filled, expected: 0},
		{name: "a cancelled order with part of its quantity prevented", original: 1.1, executed: 0.3, prevented: 0.2, status: order.Cancelled, expected: 0.8},
		{name: "an order self-trade prevention expired", original: 1.1, executed: 0.3, prevented: 0.8, status: order.Expired, expected: 0.8},
		{name: "a new order with a prevented quantity finer than its own", original: 0.01, prevented: 0.00021, status: order.New, expected: 0.00979},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.expected, remainingAmount(tc.original, tc.executed, tc.prevented, tc.status), "remainingAmount should subtract exactly")
		})
	}
}

func TestAveragePrice(t *testing.T) {
	t.Parallel()
	assert.Zero(t, averagePrice(10, 0), "averagePrice should be zero without fills")
	assert.Equal(t, 2.5, averagePrice(10, 4), "averagePrice should divide the quote amount by the quantity")
}

func TestSpotOrderTypeString(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		orderType order.Type
		tif       order.TimeInForce
		exp       OrderType
	}{
		{orderType: order.Limit, exp: OrderTypeLimit},
		{orderType: order.Limit, tif: order.PostOnly, exp: OrderTypeLimitMaker},
		{orderType: order.LimitMaker, exp: OrderTypeLimitMaker},
		{orderType: order.Market, exp: OrderTypeMarket},
		{orderType: order.StopMarket, exp: OrderTypeStopLoss},
		{orderType: order.StopLimit, exp: OrderTypeStopLossLimit},
		{orderType: order.TakeProfitMarket, exp: OrderTypeTakeProfit},
		{orderType: order.TakeProfitLimit, exp: OrderTypeTakeProfitLimit},
	} {
		t.Run(strings.TrimSpace(tc.orderType.String()+" "+tc.tif.String()), func(t *testing.T) {
			t.Parallel()
			got, err := spotOrderTypeString(tc.orderType, tc.tif)
			require.NoErrorf(t, err, "spotOrderTypeString must not error for %s %s", tc.orderType, tc.tif)
			assert.Equalf(t, tc.exp, got, "spotOrderTypeString should convert %s %s", tc.orderType, tc.tif)
		})
	}
	_, err := spotOrderTypeString(order.TrailingStop, order.UnknownTIF)
	assert.ErrorIs(t, err, order.ErrUnsupportedOrderType, "spotOrderTypeString should reject an unsupported type")
}

var spotOrderTypes = map[OrderType]order.Type{
	OrderTypeLimit:           order.Limit,
	OrderTypeMarket:          order.Market,
	OrderTypeStopLoss:        order.StopMarket,
	OrderTypeStopLossLimit:   order.StopLimit,
	OrderTypeTakeProfit:      order.TakeProfitMarket,
	OrderTypeTakeProfitLimit: order.TakeProfitLimit,
	OrderTypeLimitMaker:      order.LimitMaker,
}

var spotTimesInForce = map[TimeInForce]order.TimeInForce{
	TimeInForceGoodTillCancel:    order.GoodTillCancel,
	TimeInForceImmediateOrCancel: order.ImmediateOrCancel,
	TimeInForceFillOrKill:        order.FillOrKill,
}

func TestStringToSpotOrderType(t *testing.T) {
	t.Parallel()
	for orderType, exp := range spotOrderTypes {
		t.Run(string(orderType), func(t *testing.T) {
			t.Parallel()
			got, err := stringToSpotOrderType(orderType)
			require.NoErrorf(t, err, "stringToSpotOrderType must not error for %s", orderType)
			assert.Equalf(t, exp, got, "stringToSpotOrderType should convert %s", orderType)
		})
	}
	_, err := stringToSpotOrderType("UNKNOWN")
	assert.ErrorIs(t, err, order.ErrUnrecognisedOrderType, "stringToSpotOrderType should reject an unknown type")
}

func TestTrailingOrderType(t *testing.T) {
	t.Parallel()
	for orderType, exp := range map[order.Type]order.Type{
		order.StopMarket:       order.TrailingStop,
		order.StopLimit:        order.TrailingStopLimit,
		order.TakeProfitMarket: order.TakeProfitMarket,
		order.TakeProfitLimit:  order.TakeProfitLimit,
	} {
		t.Run(orderType.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, exp, trailingOrderType(orderType, 1), "trailingOrderType should return the type of an order with a trailing delta")
			assert.Equal(t, orderType, trailingOrderType(orderType, 0), "trailingOrderType should keep the type of an order without one")
		})
	}
}

func TestSpotTimeInForce(t *testing.T) {
	t.Parallel()
	assert.Equal(t, order.PostOnly, spotTimeInForce(order.LimitMaker, order.GoodTillCancel), "a LIMIT_MAKER order should read as post only")
	assert.Equal(t, order.ImmediateOrCancel, spotTimeInForce(order.Limit, order.ImmediateOrCancel), "another type should keep its time in force")

	for _, typ := range spotOrderTypes {
		t.Run(typ.String(), func(t *testing.T) {
			t.Parallel()
			for _, tif := range spotTimesInForce {
				t.Run(tif.String(), func(t *testing.T) {
					t.Parallel()
					exp := tif
					if typ == order.LimitMaker {
						exp = order.PostOnly
					}
					assert.Equalf(t, exp, spotTimeInForce(typ, tif), "spotTimeInForce should return %s for a %s order reported as %s", exp, typ, tif)
				})
			}
		})
	}
}

func TestOrderListStatus(t *testing.T) {
	t.Parallel()
	for status, exp := range map[string]order.Status{"EXECUTING": order.Active, "ALL_DONE": order.Closed, "REJECT": order.Rejected} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			got, err := orderListStatus(status)
			require.NoErrorf(t, err, "orderListStatus must not error for %s", status)
			assert.Equalf(t, exp, got, "orderListStatus should convert %s", status)
		})
	}
	_, err := orderListStatus("UNKNOWN")
	assert.ErrorIs(t, err, errUnknownOrderStatus, "orderListStatus should reject an unknown status")
}

func TestOrderListDetail(t *testing.T) {
	t.Parallel()
	ex := &Exchange{Name: "test"}
	at := time.UnixMilli(1794466395184)
	d, err := ex.orderListDetail(5, "listClient", "EXECUTING", at, currency.NewBTCUSDT())
	require.NoError(t, err, "orderListDetail must not error")
	assert.Equal(t, order.Detail{
		Exchange:      "test",
		OrderID:       "list-5",
		ClientOrderID: "listClient",
		Type:          order.OCO,
		Status:        order.Active,
		AssetType:     asset.Spot,
		Date:          at,
		LastUpdated:   at,
		Pair:          currency.NewBTCUSDT(),
	}, d, "orderListDetail should convert the order list")
	assert.True(t, d.IsActive(), "an executing order list should read as active, so the order manager keeps checking it")
	assert.False(t, d.IsInactive(), "an executing order list should not read as inactive")
	_, err = ex.orderListDetail(5, "", "UNKNOWN", at, currency.NewBTCUSDT())
	assert.ErrorIs(t, err, errUnknownOrderStatus, "orderListDetail should return an unknown status")

	t.Run("an order list on another pair that is all done", func(t *testing.T) {
		t.Parallel()
		done := time.UnixMilli(1794466395190)
		d, err := ex.orderListDetail(12569099453, "other", "ALL_DONE", done, currency.NewPair(currency.ETH, currency.BTC))
		require.NoError(t, err, "orderListDetail must not error")
		assert.Equal(t, order.Detail{
			Exchange: "test", OrderID: "list-12569099453", ClientOrderID: "other", Type: order.OCO, Status: order.Closed,
			AssetType: asset.Spot, Date: done, LastUpdated: done, Pair: currency.NewPair(currency.ETH, currency.BTC),
		}, d, "orderListDetail should convert an order list's pair, status and order list ID")
		assert.True(t, d.IsInactive(), "an order list that is all done should read as inactive")
		assert.False(t, d.IsActive(), "an order list that is all done should not read as active")
	})

	t.Run("a rejected order list", func(t *testing.T) {
		t.Parallel()
		d, err := ex.orderListDetail(6, "rejected", "REJECT", at, currency.NewBTCUSDT())
		require.NoError(t, err, "orderListDetail must not error")
		assert.Equal(t, order.Rejected, d.Status, "orderListDetail should convert a rejected order list's status")
		assert.True(t, d.IsInactive(), "a rejected order list should read as inactive")
		assert.False(t, d.IsActive(), "a rejected order list should not read as active")
	})
}

func TestFetchTradablePairs(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		skipUnlessLive(t, false)
		pairs, err := e.FetchTradablePairs(t.Context(), asset.Spot)
		require.NoError(t, err, "FetchTradablePairs must not error")
		assert.NotEmpty(t, pairs, "FetchTradablePairs should return the tradable pairs")
	})

	ex := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/exchangeInfo": reply(t, url.Values{}, testExchangeInfo)})
	pairs, err := ex.FetchTradablePairs(t.Context(), asset.Spot)
	require.NoError(t, err, "FetchTradablePairs must not error")
	require.Len(t, pairs, 1, "FetchTradablePairs must return only the symbols trading on the spot market")
	assert.Equal(t, "BTC-USDT", pairs[0].String(), "FetchTradablePairs should return pairs in the config format")
	_, err = ex.FetchTradablePairs(t.Context(), asset.Futures)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "FetchTradablePairs should reject an asset other than spot")
}

func TestUpdateTradablePairs(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		skipUnlessLive(t, false)
		require.NoError(t, e.UpdateTradablePairs(t.Context()), "UpdateTradablePairs must not error")
		pairs, err := e.GetAvailablePairs(asset.Spot)
		require.NoError(t, err, "GetAvailablePairs must not error")
		assert.NotEmpty(t, pairs, "UpdateTradablePairs should store the tradable pairs")
	})

	ex := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/exchangeInfo": reply(t, url.Values{}, testExchangeInfo)})
	require.NoError(t, ex.UpdateTradablePairs(t.Context()), "UpdateTradablePairs must not error")
	pairs, err := ex.GetAvailablePairs(asset.Spot)
	require.NoError(t, err, "GetAvailablePairs must not error")
	require.Len(t, pairs, 1, "UpdateTradablePairs must store the tradable pairs alone")
	assert.True(t, pairs.Contains(currency.NewBTCUSDT(), true), "UpdateTradablePairs should store the tradable pairs")
}

func TestUpdateTickers(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		skipUnlessLive(t, false)
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		testexch.UpdatePairsOnce(t, ex)
		ex.Name = t.Name()
		require.NoError(t, ex.UpdateTickers(t.Context(), asset.Spot), "UpdateTickers must not error")
		_, err := ticker.GetTicker(ex.Name, spotTradablePair, asset.Spot)
		assert.NoError(t, err, "UpdateTickers should store the enabled pair's ticker")
	})

	replies := make([]string, len(recordedSpotTickers))
	for i, tc := range recordedSpotTickers {
		replies[i] = recordedTickerReply(t, url.Values{"symbol": {tc.symbol}})
	}
	// Made up: rows shaped like Binance.US's for symbols that are not trading, which its reply lists ahead of and among trading ones
	mixed := "[" +
		`{"symbol":"BTCUSD4","lastPrice":"1","prevClosePrice":"0","volume":"11","count":21,"closeTime":1794466395184},` +
		`{"symbol":"ETHUSD4","lastPrice":"2","prevClosePrice":"0","volume":"12","count":22,"closeTime":1794466395184},` +
		`{"symbol":"XRPUSD4","lastPrice":"3","prevClosePrice":"0","volume":"13","count":23,"closeTime":1794466395184},` +
		`{"symbol":"BCHUSD4","lastPrice":"4","prevClosePrice":"0","volume":"14","count":24,"closeTime":1794466395184},` +
		`{"symbol":"LTCUSD4","lastPrice":"5","prevClosePrice":"0","volume":"15","count":25,"closeTime":1794466395184},` +
		`{"symbol":"USDTUSD4","lastPrice":"6","prevClosePrice":"0","volume":"16","count":26,"closeTime":1794466395184},` +
		replies[0] + "," +
		replies[1] + "," +
		`{"symbol":"LTCBTC","lastPrice":"7","prevClosePrice":"0","volume":"17","count":27,"closeTime":1794466395184},` +
		`{"symbol":"BCHBTC","lastPrice":"8","prevClosePrice":"0","volume":"18","count":28,"closeTime":1794466395184},` +
		replies[2] + "," +
		`{"symbol":"XRPBTC","lastPrice":"9","prevClosePrice":"0","volume":"19","count":29,"closeTime":1794466395184},` +
		replies[3] + "," +
		replies[4] + "]"
	for _, batch := range []struct {
		name    string
		reply   string
		tickers int
	}{
		{name: "recorded reply", reply: "[" + replies[0] + "]", tickers: 1},
		{name: "recorded replies", reply: "[" + strings.Join(replies, ",") + "]", tickers: len(recordedSpotTickers)},
		{name: "symbols without an available pair among ones with a pair", reply: mixed, tickers: 5},
	} {
		t.Run(batch.name, func(t *testing.T) {
			t.Parallel()
			recorded := recordedSpotTickers[:batch.tickers]
			ex := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/ticker/24hr": reply(t, url.Values{}, batch.reply)})
			require.NoError(t, ex.UpdateTickers(t.Context(), asset.Spot), "UpdateTickers must not error")
			stored, err := ticker.GetExchangeTickers(ex.Name)
			require.NoError(t, err, "GetExchangeTickers must not error")
			assert.Len(t, stored, len(recorded), "UpdateTickers should store a ticker only for each symbol with an available pair")
			for _, tc := range recorded {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					tick, err := ticker.GetTicker(ex.Name, tc.exp.Pair, asset.Spot)
					require.NoError(t, err, "GetTicker must not error")
					exp := tc.exp
					exp.Pair.Delimiter = currency.DashDelimiter
					exp.ExchangeName = ex.Name
					assert.Equal(t, &exp, tick, "UpdateTickers should store the latest price as Close and the previous close as PreviousClose, under the configured available pair")
				})
			}
		})
	}

	t.Run("every available pair among symbols without one", func(t *testing.T) {
		t.Parallel()
		routes := make(map[string]http.HandlerFunc)
		ex := routedTestExchange(t, routes)
		available, err := ex.GetAvailablePairs(asset.Spot)
		require.NoError(t, err, "GetAvailablePairs must not error")
		type closes struct{ Last, PreviousClose float64 }
		exp := make(map[string]closes, len(available))
		rows := make([]string, 0, 2*len(available))
		// Made up: a numbered row for each available pair, every fourth with a one-sided book and every third after a row for a symbol that is not trading, as Binance.US's reply has such rows
		for i, pair := range available {
			symbol, err := ex.FormatSymbol(pair, asset.Spot)
			require.NoError(t, err, "FormatSymbol must not error")
			n := strconv.Itoa(i + 1)
			if i%3 == 0 {
				rows = append(rows, `{"symbol":"`+symbol+`4","lastPrice":"`+n+`.25","prevClosePrice":"0","volume":"1","count":1,"closeTime":1794466395184}`)
			}
			var book string
			if i%4 == 0 {
				book = `"bidPrice":"0","askPrice":"` + n + `.75",`
			}
			rows = append(rows, `{"symbol":"`+symbol+`","lastPrice":"`+n+`",`+book+`"prevClosePrice":"`+n+`.5","volume":"1","count":1,"closeTime":1794466395184}`)
			exp[pair.String()] = closes{Last: float64(i + 1), PreviousClose: float64(i+1) + 0.5}
		}
		routes["GET /api/v3/ticker/24hr"] = reply(t, url.Values{}, "["+strings.Join(rows, ",")+"]")
		require.NoError(t, ex.UpdateTickers(t.Context(), asset.Spot), "UpdateTickers must not error")
		stored, err := ticker.GetExchangeTickers(ex.Name)
		require.NoError(t, err, "GetExchangeTickers must not error")
		assert.Len(t, stored, len(available), "UpdateTickers should store a ticker only for each available pair")
		got := make(map[string]closes, len(stored))
		for _, tick := range stored {
			got[tick.Pair.String()] = closes{Last: tick.Last, PreviousClose: tick.PreviousClose}
		}
		assert.Equal(t, exp, got, "UpdateTickers should store each available pair's ticker from its own row")
	})

	t.Run("later reply replaces the stored ticker", func(t *testing.T) {
		t.Parallel()
		ex := routedTestExchange(t, map[string]http.HandlerFunc{
			"GET /api/v3/ticker/24hr": replyInTurn(t, url.Values{},
				// Made up: any earlier ticker of the pair
				`[{"symbol":"BTCUSDT","lastPrice":"70000","prevClosePrice":"69000","closeTime":1794464700000}]`,
				"["+recordedTickerReply(t, url.Values{"symbol": {"BTCUSDT"}})+"]"),
		})
		for range 2 {
			require.NoError(t, ex.UpdateTickers(t.Context(), asset.Spot), "UpdateTickers must not error")
		}
		tick, err := ticker.GetTicker(ex.Name, currency.NewBTCUSDT(), asset.Spot)
		require.NoError(t, err, "GetTicker must not error")
		exp := recordedSpotTickers[0].exp
		exp.Pair.Delimiter = currency.DashDelimiter
		exp.ExchangeName = ex.Name
		assert.Equal(t, &exp, tick, "UpdateTickers should replace the stored ticker with the later reply's")
	})

	body := `[{"symbol":"BTCUSDT","lastPrice":"70000","bidPrice":"69999","askPrice":"70001","volume":"10","closeTime":1794466395184},` +
		`{"symbol":"NOTAPAIR","lastPrice":"1","closeTime":1794466395184}]`
	ex := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/ticker/24hr": reply(t, url.Values{}, body)})
	require.NoError(t, ex.UpdateTickers(t.Context(), asset.Spot), "UpdateTickers must not error")
	tick, err := ticker.GetTicker(ex.Name, currency.NewBTCUSDT(), asset.Spot)
	require.NoError(t, err, "GetTicker must not error")
	assert.Equal(t, 70000.0, tick.Last, "UpdateTickers should store the pair's ticker")
	assert.ErrorIs(t, ex.UpdateTickers(t.Context(), asset.Futures), asset.ErrNotSupported, "UpdateTickers should reject an asset other than spot")
}

func TestTickerPair(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	pair, ok, err := ex.tickerPair("BTCUSDT")
	require.NoError(t, err, "tickerPair must not error")
	assert.True(t, ok, "tickerPair should find an available pair")
	assert.True(t, pair.Equal(currency.NewBTCUSDT()), "tickerPair should return the stored pair")
	_, ok, err = ex.tickerPair("NOTAPAIR")
	require.NoError(t, err, "tickerPair must not error for an unknown symbol")
	assert.False(t, ok, "tickerPair should report an unknown symbol")
	_, _, err = ex.tickerPair("")
	assert.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "tickerPair should return an error other than an unknown symbol")

	for _, tc := range []struct {
		name   string
		symbol string
		pair   currency.Pair
	}{
		{name: "base longer than six letters", symbol: "VIRTUALUSDT", pair: currency.NewPair(currency.NewCode("VIRTUAL"), currency.USDT)},
		{name: "base starting with digits", symbol: "1000MOGUSDT", pair: currency.NewPair(currency.NewCode("1000MOG"), currency.USDT)},
		{name: "quote other than USD or USDT", symbol: "ETHBTC", pair: currency.NewPair(currency.ETH, currency.BTC)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSDT(), tc.pair}, false), "StorePairs must not error")
			pair, ok, err := ex.tickerPair(tc.symbol)
			require.NoError(t, err, "tickerPair must not error")
			assert.True(t, ok, "tickerPair should find the symbol's available pair")
			assert.True(t, pair.Equal(tc.pair), "tickerPair should return the stored pair")
		})
	}

	t.Run("pair only the configuration has available", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		pair := currency.NewPair(currency.LTC, currency.USDT)
		configured, err := ex.Config.CurrencyPairs.GetPairs(asset.Spot, false)
		require.NoError(t, err, "GetPairs must not error")
		require.True(t, configured.Contains(pair, true), "the test configuration must have the pair available")
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSDT()}, false), "StorePairs must not error")
		_, ok, err := ex.tickerPair("LTCUSDT")
		require.NoError(t, err, "tickerPair must not error")
		assert.False(t, ok, "tickerPair should report a symbol whose pair the exchange does not have available")
	})
}

func TestUpdateTicker(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		skipUnlessLive(t, false)
		tick, err := e.UpdateTicker(t.Context(), spotTradablePair, asset.Spot)
		require.NoError(t, err, "UpdateTicker must not error")
		assert.True(t, tick.Pair.Equal(spotTradablePair), "UpdateTicker should return the pair's ticker")
	})

	for _, tc := range recordedSpotTickers {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			query := url.Values{"symbol": {tc.symbol}}
			ex := routedTestExchange(t, map[string]http.HandlerFunc{
				"GET /api/v3/ticker/24hr": reply(t, query, recordedTickerReply(t, query)),
			})
			tick, err := ex.UpdateTicker(t.Context(), tc.exp.Pair, asset.Spot)
			require.NoError(t, err, "UpdateTicker must not error")
			exp := tc.exp
			exp.ExchangeName = ex.Name
			assert.Equal(t, &exp, tick, "UpdateTicker should return the latest price as Close and the previous close as PreviousClose")
			stored, err := ticker.GetTicker(ex.Name, exp.Pair, asset.Spot)
			require.NoError(t, err, "GetTicker must not error")
			assert.Equal(t, &exp, stored, "UpdateTicker should store the ticker it returns")
		})
	}

	t.Run("later reply replaces the stored ticker", func(t *testing.T) {
		t.Parallel()
		query := url.Values{"symbol": {"BTCUSDT"}}
		ex := routedTestExchange(t, map[string]http.HandlerFunc{
			"GET /api/v3/ticker/24hr": replyInTurn(t, query,
				// Made up: any earlier ticker of the pair
				`{"symbol":"BTCUSDT","lastPrice":"70000","prevClosePrice":"69000","closeTime":1794464700000}`,
				recordedTickerReply(t, query)),
		})
		var tick *ticker.Price
		for range 2 {
			var err error
			tick, err = ex.UpdateTicker(t.Context(), currency.NewBTCUSDT(), asset.Spot)
			require.NoError(t, err, "UpdateTicker must not error")
		}
		exp := recordedSpotTickers[0].exp
		exp.ExchangeName = ex.Name
		assert.Equal(t, &exp, tick, "UpdateTicker should return the later reply's ticker")
		stored, err := ticker.GetTicker(ex.Name, exp.Pair, asset.Spot)
		require.NoError(t, err, "GetTicker must not error")
		assert.Equal(t, &exp, stored, "UpdateTicker should replace the stored ticker with the later reply's")
	})

	ex := routedTestExchange(t, map[string]http.HandlerFunc{
		"GET /api/v3/ticker/24hr": reply(t, url.Values{"symbol": {"BTCUSDT"}}, `{"symbol":"BTCUSDT","lastPrice":"70000","closeTime":1794466395184}`),
	})
	tick, err := ex.UpdateTicker(t.Context(), currency.NewBTCUSDT(), asset.Spot)
	require.NoError(t, err, "UpdateTicker must not error")
	assert.Equal(t, 70000.0, tick.Last, "UpdateTicker should return the stored ticker")
	_, err = ex.UpdateTicker(t.Context(), currency.EMPTYPAIR, asset.Spot)
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "UpdateTicker should reject an empty pair")
	_, err = ex.UpdateTicker(t.Context(), currency.NewBTCUSDT(), asset.Futures)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "UpdateTicker should reject an asset other than spot")

	empty := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/ticker/24hr": reply(t, nil, `[]`)})
	_, err = empty.UpdateTicker(t.Context(), currency.NewBTCUSDT(), asset.Spot)
	assert.ErrorIs(t, err, ticker.ErrTickerNotFound, "UpdateTicker should error when no ticker is returned")
}

func TestSpotTickerPrice(t *testing.T) {
	t.Parallel()
	ex := &Exchange{Name: "test"}
	t.Run("every field", func(t *testing.T) {
		t.Parallel()
		stats := &PriceChangeStatisticsResponse{
			PriceChangePercent: 1.5, WeightedAveragePrice: 69000, PreviousClosePrice: 68000, LastPrice: 70000, LastQuantity: 0.1,
			BidPrice: 69999, BidQuantity: 1, AskPrice: 70001, AskQuantity: 2, OpenPrice: 68500, HighPrice: 71000, LowPrice: 67000,
			Volume: 10, QuoteVolume: 700000, CloseTime: types.Time(time.UnixMilli(1794466395184)),
		}
		assert.Equal(t, ticker.Price{
			Last: 70000, LastSize: 0.1, VolumeWeightedAveragePrice: 69000, High: 71000, Low: 67000, Bid: 69999, BidSize: 1,
			Ask: 70001, AskSize: 2, BaseVolume: 10, QuoteVolume: 700000, Open: 68500, PercentChange24Hour: 1.5, Close: 70000,
			PreviousClose: 68000, Pair: currency.NewBTCUSDT(), ExchangeName: "test", AssetType: asset.Spot,
			LastUpdated: time.UnixMilli(1794466395184),
		}, ex.spotTickerPrice(stats, currency.NewBTCUSDT()), "spotTickerPrice should convert every field")
	})

	for _, tc := range recordedSpotTickers {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stats PriceChangeStatisticsResponse
			require.NoError(t, json.Unmarshal([]byte(recordedTickerReply(t, url.Values{"symbol": {tc.symbol}})), &stats), "the recorded reply must decode")
			exp := tc.exp
			exp.ExchangeName = ex.Name
			assert.Equal(t, exp, ex.spotTickerPrice(&stats, exp.Pair), "spotTickerPrice should take Close from the latest price and PreviousClose from the previous close")
		})
	}
}

func TestUpdateOrderbook(t *testing.T) { //nolint:tparallel // Its limits can run out beside other tests, so only its cases run in parallel
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		skipUnlessLive(t, false)
		book, err := e.UpdateOrderbook(t.Context(), spotTradablePair, asset.Spot)
		require.NoError(t, err, "UpdateOrderbook must not error")
		assert.NotEmpty(t, book.Bids, "UpdateOrderbook should return the book's bids")
	})

	ex := routedTestExchange(t, map[string]http.HandlerFunc{
		"GET /api/v3/depth": reply(t, url.Values{"symbol": {"BTCUSDT"}, "limit": {"1000"}}, `{"lastUpdateId":42,"bids":[["69999","1"]],"asks":[["70001","2"]]}`),
	})
	book, err := ex.UpdateOrderbook(t.Context(), currency.NewBTCUSDT(), asset.Spot)
	require.NoError(t, err, "UpdateOrderbook must not error")
	assert.Equal(t, int64(42), book.LastUpdateID, "UpdateOrderbook should store the snapshot's update ID")
	assert.Equal(t, orderbook.Levels{{Price: 69999, Amount: 1}}, book.Bids, "UpdateOrderbook should store the bids")
	_, err = ex.UpdateOrderbook(t.Context(), currency.EMPTYPAIR, asset.Spot)
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "UpdateOrderbook should reject an empty pair")
	_, err = ex.UpdateOrderbook(t.Context(), currency.NewBTCUSDT(), asset.Futures)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "UpdateOrderbook should reject an asset other than spot")

	for _, tc := range []struct {
		name   string
		stream bool
		state  subscription.State
		kept   bool
	}{
		{name: "websocket book of a subscribed order book stream", stream: true, state: subscription.SubscribedState, kept: true},
		{name: "websocket book of an order book stream unsubscribing", stream: true, state: subscription.UnsubscribingState},
		{name: "websocket book without an order book stream"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := routedTestExchange(t, map[string]http.HandlerFunc{
				"GET /api/v3/depth": reply(t, url.Values{"symbol": {"BTCUSDT"}, "limit": {"1000"}}, orderBookReply(42)),
			})
			p := currency.NewBTCUSDT()
			if tc.stream {
				s := &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Spot, Pairs: currency.Pairs{p}}
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(nil, s), "AddSuccessfulSubscriptions must not error")
				if tc.state != subscription.SubscribedState {
					require.NoError(t, s.SetState(tc.state), "SetState must not error")
				}
			}
			streamed := loadWebsocketBook(t, ex, p, 43)
			book, err := ex.UpdateOrderbook(t.Context(), p, asset.Spot)
			require.NoError(t, err, "UpdateOrderbook must not error")
			if tc.kept {
				assert.Equal(t, int64(43), book.LastUpdateID, "UpdateOrderbook should leave in place a book the websocket updated within websocketBookFreshness")
				assert.Equal(t, streamed.Bids, book.Bids, "UpdateOrderbook should return the websocket book's bids")
				assert.False(t, book.RestSnapshot, "UpdateOrderbook should return the websocket book")
				return
			}
			assert.Equal(t, int64(42), book.LastUpdateID, "UpdateOrderbook should replace a websocket book no subscribed order book stream maintains")
			assert.True(t, book.RestSnapshot, "UpdateOrderbook should return the REST snapshot")
		})
	}

	t.Run("reply slower than websocketBookFreshness", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ex := newLocalTestExchange(t)
			p := currency.NewBTCUSDT()
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(nil, &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Spot, Pairs: currency.Pairs{p}}), "AddSuccessfulSubscriptions must not error")
			client := orderBookClient(42, func() {
				// Binance.US has read its book for the reply when the websocket loads a newer one
				loadWebsocketBook(t, ex, p, 43)
				time.Sleep(websocketBookFreshness + time.Second)
			})
			client.Timeout = time.Minute
			require.NoError(t, ex.SetHTTPClient(client), "SetHTTPClient must not error")
			requireOwnSnapshotLimit(t, ex)
			book, err := ex.UpdateOrderbook(t.Context(), p, asset.Spot)
			require.NoError(t, err, "UpdateOrderbook must not error")
			assert.Equal(t, int64(43), book.LastUpdateID, "UpdateOrderbook should leave in place a book the websocket updated after the request was made, however long the reply took")
		})
	})

	for _, stop := range []string{"shutdown", "unsubscription"} {
		t.Run("book a snapshot fetch in flight loads after "+stop, func(t *testing.T) {
			t.Parallel()
			ex, conn := newSubscriptionTestExchange(t)
			p := currency.NewBTCUSDT()
			require.NoError(t, ex.SetHTTPClient(orderBookClient(12, nil)), "SetHTTPClient must not error")
			subs := subscription.List{{Channel: subscription.OrderbookChannel, QualifiedChannel: "btcusdt@depth@100ms", Asset: asset.Spot, Pairs: currency.Pairs{p}}}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, subs...), "AddSuccessfulSubscriptions must not error")
			loadWebsocketBook(t, ex, p, 10)
			fetching, release := make(chan struct{}), make(chan struct{})
			releaseOnce := sync.OnceFunc(func() { close(release) })
			t.Cleanup(releaseOnce)
			ex.orderbookSync = ex.newOrderbookSync(func(ctx context.Context, _ currency.Pair, _ asset.Item) (*orderbook.Book, error) {
				close(fetching)
				select {
				case <-release:
					return &orderbook.Book{Exchange: ex.Name, Pair: p, Asset: asset.Spot, Bids: orderbook.Levels{{Price: 1, Amount: 1}}, Asks: orderbook.Levels{{Price: 2, Amount: 1}}, LastUpdated: time.Now(), LastUpdateID: 11}, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}, 0, time.Minute)
			require.NoError(t, ex.processOrderbookUpdate(t.Context(), 11, &orderbook.Update{Pair: p, Asset: asset.Spot, UpdateID: 11, UpdateTime: time.Now(), AllowEmpty: true}), "processOrderbookUpdate must not error")
			select {
			case <-fetching:
			case <-time.After(5 * time.Second):
				require.FailNow(t, "the diff event must start a snapshot fetch")
			}
			if stop == "shutdown" {
				require.NoError(t, ex.Websocket.Shutdown(), "Shutdown must not error")
			} else {
				require.NoError(t, ex.manageSubs(t.Context(), conn, wsUnsubscribeMethod, subs), "manageSubs must not error")
			}
			releaseOnce()
			require.Eventually(t, func() bool {
				b, err := orderbook.Get(ex.Name, p, asset.Spot)
				return err == nil && b.LastUpdateID == 11
			}, 5*time.Second, time.Millisecond, "the fetched snapshot must load after the stream stopped")
			book, err := ex.UpdateOrderbook(t.Context(), p, asset.Spot)
			require.NoError(t, err, "UpdateOrderbook must not error")
			assert.Equal(t, int64(12), book.LastUpdateID, "UpdateOrderbook should replace a book no subscribed order book stream maintains")
		})
	}

	for _, stream := range []struct{ name, channel, frame string }{
		{name: "partial depth", channel: "btcusdt@depth5@100ms", frame: `{"stream":"btcusdt@depth5@100ms","data":{"lastUpdateId":11,"bids":[["1","1"]],"asks":[["2","1"]]}}`},
		{name: "diff depth", channel: "btcusdt@depth@100ms", frame: `{"stream":"btcusdt@depth@100ms","data":{"e":"depthUpdate","s":"BTCUSDT","E":1794466395184,"U":11,"u":11,"b":[["1","1"]],"a":[["2","1"]]}}`},
	} {
		t.Run("book a "+stream.name+" frame loads after an unanswered unsubscription", func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			p := currency.NewBTCUSDT()
			handling, release := make(chan struct{}), make(chan struct{})
			handlingOnce, releaseOnce := sync.OnceFunc(func() { close(handling) }), sync.OnceFunc(func() { close(release) })
			setup := ex.streamConnectionSetup(ex.Config)
			setup.ResponseMaxLimit = 2 * time.Second
			setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) {
				return subscription.List{{Channel: "keepalive", QualifiedChannel: "btcusdt@trade", Asset: asset.Spot, Pairs: currency.Pairs{p}}}, nil
			}
			setup.Handler = func(ctx context.Context, conn websocket.Connection, data []byte) error {
				if strings.Contains(string(data), `"stream"`) {
					// The reader stalls on the stream's last frame, leaving the unsubscription's answer behind it unread
					handlingOnce()
					select {
					case <-release:
					case <-ex.Websocket.ShutdownC: // A shutdown waits for the reader
					}
				}
				return ex.wsHandleData(ctx, conn, data)
			}
			useMockWebsocket(t, ex, setup, func(tb testing.TB, msg []byte, w *gws.Conn) error {
				tb.Helper()
				var req WebsocketPayloadRequest
				require.NoError(tb, json.Unmarshal(msg, &req), "request must decode")
				if req.Method == wsUnsubscribeMethod {
					if err := w.WriteMessage(gws.TextMessage, []byte(stream.frame)); err != nil {
						return err
					}
				}
				return streamsMock(tb, msg, w)
			})
			// Registered after the websocket's shutdown cleanup so it runs first: the shutdown waits for the stalled reader
			t.Cleanup(releaseOnce)
			require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
			conn, err := ex.Websocket.GetConnection(asset.Spot)
			require.NoError(t, err, "GetConnection must not error")
			require.NoError(t, ex.SetHTTPClient(orderBookClient(12, nil)), "SetHTTPClient must not error")
			loadWebsocketBook(t, ex, p, 10)
			ex.orderbookSync = ex.newOrderbookSync(func(context.Context, currency.Pair, asset.Item) (*orderbook.Book, error) {
				return &orderbook.Book{Exchange: ex.Name, Pair: p, Asset: asset.Spot, Bids: orderbook.Levels{{Price: 1, Amount: 1}}, Asks: orderbook.Levels{{Price: 2, Amount: 1}}, LastUpdated: time.Now(), LastUpdateID: 11}, nil
			}, 0, time.Minute)
			subs := subscription.List{{Channel: subscription.OrderbookChannel, QualifiedChannel: stream.channel, Asset: asset.Spot, Pairs: currency.Pairs{p}}}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, subs...), "AddSuccessfulSubscriptions must not error")
			require.ErrorIs(t, ex.manageSubs(t.Context(), conn, wsUnsubscribeMethod, subs), websocket.ErrSignatureTimeout, "manageSubs must time out behind the stalled reader")
			select {
			case <-handling:
			case <-time.After(5 * time.Second):
				require.FailNow(t, "the reader must be handling the stream's last frame")
			}
			releaseOnce()
			require.Eventually(t, func() bool {
				b, err := orderbook.Get(ex.Name, p, asset.Spot)
				return err == nil && b.LastUpdateID == 11
			}, 5*time.Second, time.Millisecond, "the stalled frame must load its book after the unsubscription")
			book, err := ex.UpdateOrderbook(t.Context(), p, asset.Spot)
			require.NoError(t, err, "UpdateOrderbook must not error")
			assert.Equal(t, int64(12), book.LastUpdateID, "UpdateOrderbook should replace a book whose order book stream is unsubscribing")
		})
	}

	for _, tc := range []struct {
		stop          string
		releaseBefore bool
	}{
		{stop: "shutdown", releaseBefore: true},
		{stop: "shutdown"},
		{stop: "unsubscription", releaseBefore: true},
		{stop: "unsubscription"},
	} {
		name := "snapshot fetched across a " + tc.stop + " returning after the stream subscribes again"
		if tc.releaseBefore {
			name = "snapshot fetched across a " + tc.stop + " returning before the stream subscribes again"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex, conn := newSubscriptionTestExchange(t)
			p := currency.NewBTCUSDT()
			fetching, release := make(chan struct{}), make(chan struct{})
			fetchingOnce, releaseOnce := sync.OnceFunc(func() { close(fetching) }), sync.OnceFunc(func() { close(release) })
			t.Cleanup(releaseOnce)
			var requests atomic.Int32
			require.NoError(t, ex.SetHTTPClient(standin.Client(func(r *http.Request) (standin.Reply, error) {
				if requests.Add(1) == 1 {
					// The diff depth synchronisation's snapshot, held until the stream has stopped
					fetchingOnce()
					select {
					case <-release:
						return orderBookResponse(11), nil
					case <-r.Context().Done():
						return standin.Reply{}, r.Context().Err()
					}
				}
				return orderBookResponse(12), nil
			})), "SetHTTPClient must not error")
			streams := func() subscription.List {
				return subscription.List{{Channel: subscription.OrderbookChannel, QualifiedChannel: "btcusdt@depth@100ms", Asset: asset.Spot, Pairs: currency.Pairs{p}}}
			}
			stopped := streams()
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, stopped...), "AddSuccessfulSubscriptions must not error")
			loadWebsocketBook(t, ex, p, 10)
			fetched := make(chan error, 1)
			ex.orderbookSync = ex.newOrderbookSync(func(ctx context.Context, p currency.Pair, a asset.Item) (*orderbook.Book, error) {
				book, err := ex.fetchOrderbookSnapshot(ctx, p, a)
				select {
				case fetched <- err:
				default:
				}
				return book, err
			}, 0, time.Minute)
			require.NoError(t, ex.processOrderbookUpdate(t.Context(), 11, &orderbook.Update{Pair: p, Asset: asset.Spot, UpdateID: 11, UpdateTime: time.Now(), AllowEmpty: true}), "processOrderbookUpdate must not error")
			select {
			case <-fetching:
			case <-time.After(5 * time.Second):
				require.FailNow(t, "the diff event must start a snapshot fetch")
			}
			if tc.stop == "shutdown" {
				require.NoError(t, ex.Websocket.Shutdown(), "Shutdown must not error")
			} else {
				require.NoError(t, ex.manageSubs(t.Context(), conn, wsUnsubscribeMethod, stopped), "manageSubs must unsubscribe the order book stream")
			}
			subscribeAgain := func() {
				if tc.stop == "shutdown" {
					require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
					var err error
					conn, err = ex.Websocket.GetConnection(asset.Spot)
					require.NoError(t, err, "GetConnection must not error")
				}
				require.NoError(t, ex.manageSubs(t.Context(), conn, wsSubscribeMethod, streams()), "manageSubs must subscribe the order book stream again")
			}
			if !tc.releaseBefore {
				subscribeAgain()
			}
			releaseOnce()
			select {
			case err := <-fetched:
				require.ErrorIs(t, err, errOrderbookStreamStopped, "fetchOrderbookSnapshot must discard the snapshot fetched across the stop")
			case <-time.After(5 * time.Second):
				require.FailNow(t, "the snapshot fetch must return")
			}
			if tc.releaseBefore {
				subscribeAgain()
			}
			book, err := ex.UpdateOrderbook(t.Context(), p, asset.Spot)
			require.NoError(t, err, "UpdateOrderbook must not error")
			assert.Equal(t, int64(12), book.LastUpdateID, "UpdateOrderbook should replace the book the stopped stream left")
		})
	}

	for _, tc := range []struct {
		name string
		age  time.Duration
		kept bool
	}{
		{name: "websocket book updated within websocketBookFreshness before the request", age: websocketBookFreshness - time.Second, kept: true},
		{name: "websocket book last updated longer than websocketBookFreshness before the request", age: websocketBookFreshness + time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ex := newLocalTestExchange(t)
				p := currency.NewBTCUSDT()
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(nil, &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Spot, Pairs: currency.Pairs{p}}), "AddSuccessfulSubscriptions must not error")
				require.NoError(t, ex.SetHTTPClient(orderBookClient(42, nil)), "SetHTTPClient must not error")
				loadWebsocketBook(t, ex, p, 43)
				time.Sleep(tc.age)
				requireOwnSnapshotLimit(t, ex)
				book, err := ex.UpdateOrderbook(t.Context(), p, asset.Spot)
				require.NoError(t, err, "UpdateOrderbook must not error")
				if tc.kept {
					assert.Equal(t, int64(43), book.LastUpdateID, "UpdateOrderbook should leave in place a book the websocket updated within websocketBookFreshness before the request")
					return
				}
				assert.Equal(t, int64(42), book.LastUpdateID, "UpdateOrderbook should replace a book the websocket last updated longer than websocketBookFreshness before the request")
			})
		})
	}
}

// requireOwnSnapshotLimit requires ex's requester to hold an order book snapshot limiter sharing no budget with the
// package's shared one: a reservation at a synctest bubble's clock, years behind the real one, would make the shared IP
// limiter forget the requests queued on it
func requireOwnSnapshotLimit(t *testing.T, ex *Exchange) {
	t.Helper()
	limiter := ex.Requester.GetRateLimiterDefinitions()[orderbookDepth1000Rate]
	require.NotNil(t, limiter, "the requester must have an order book snapshot limiter")
	require.False(t, limiter.SharesBudgetWith(rateLimits[orderbookDepth1000Rate]), "the exchange's order book snapshot limiter must share no budget with the shared one")
}

// orderBookReply returns a REST order book reply whose lastUpdateId is id
func orderBookReply(id int64) string {
	return `{"lastUpdateId":` + strconv.FormatInt(id, 10) + `,"bids":[["69999","1"]],"asks":[["70001","2"]]}`
}

// orderBookResponse returns a stand-in reply holding orderBookReply(id)
func orderBookResponse(id int64) standin.Reply {
	return standin.Reply{Status: http.StatusOK, Body: orderBookReply(id)}
}

// orderBookClient returns an HTTP client answering every request with orderBookReply(id), after calling before when it
// is not nil
func orderBookClient(id int64, before func()) *http.Client {
	return standin.Client(func(*http.Request) (standin.Reply, error) {
		if before != nil {
			before()
		}
		return orderBookResponse(id), nil
	})
}

// loadWebsocketBook loads a book of p whose update ID is id, as the websocket loads one, and returns it
func loadWebsocketBook(tb testing.TB, ex *Exchange, p currency.Pair, id int64) *orderbook.Book {
	tb.Helper()
	b := &orderbook.Book{Exchange: ex.Name, Pair: p, Asset: asset.Spot, Bids: orderbook.Levels{{Price: 70000, Amount: 3}}, Asks: orderbook.Levels{{Price: 70002, Amount: 4}}, LastUpdated: time.Now(), LastUpdateID: id}
	require.NoError(tb, ex.Websocket.Orderbook.LoadSnapshot(tb.Context(), b), "LoadSnapshot must load the websocket book")
	return b
}

func TestUpdateAccountBalances(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		skipUnlessLive(t, true)
		_, err := e.UpdateAccountBalances(t.Context(), asset.Spot)
		assert.NoError(t, err, "UpdateAccountBalances should not error")
	})

	body := `{"updateTime":1794466000000,"balances":[{"asset":"BTC","free":"1.5","locked":"0.5"},{"asset":"ETH","free":"2","locked":"0"}]}`
	ex := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/account": reply(t, url.Values{}, body)})
	creds := configuredCredentials(t, ex)
	// The stream reported ETH after the snapshot's account update time, so the snapshot's ETH predates the stored one
	stored := accounts.NewSubAccount(asset.Spot, "")
	stored.Balances.Set(currency.ETH, accounts.Balance{Total: 9, Free: 9})
	require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{stored}, true), "Save must not error")
	ex.recordBalanceEvent(creds, time.UnixMilli(1794466000001), currency.ETH)

	subAccounts, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
	require.NoError(t, err, "UpdateAccountBalances must not error")
	require.Len(t, subAccounts, 1, "UpdateAccountBalances must return one sub-account")
	btc := subAccounts[0].Balances[currency.BTC]
	assert.Equal(t, [3]float64{2, 1.5, 0.5}, [3]float64{btc.Total, btc.Free, btc.Hold}, "UpdateAccountBalances should convert the snapshot's total, free and held balances")
	eth, err := ex.Accounts.GetBalance("", creds, asset.Spot, currency.ETH)
	require.NoError(t, err, "GetBalance must not error")
	assert.Equal(t, 9.0, eth.Total, "a currency streamed after the snapshot should keep its stored balance")
	assert.Equal(t, time.UnixMilli(1794466000000), ex.balanceSnapshotTime(creds), "UpdateAccountBalances should record the snapshot's account update time")

	stale := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/account": reply(t, url.Values{}, `{"updateTime":1794465000000,"balances":[{"asset":"BTC","free":"1","locked":"0"}]}`)})
	newer := accounts.NewSubAccount(asset.Spot, "")
	newer.Balances.Set(currency.BTC, accounts.Balance{Total: 2, Free: 2})
	require.NoError(t, stale.Accounts.Save(t.Context(), accounts.SubAccounts{newer}, true), "Save must not error")
	staleCreds := configuredCredentials(t, stale)
	stale.recordBalanceSnapshot(staleCreds, time.UnixMilli(1794466000000))
	subAccounts, err = stale.UpdateAccountBalances(t.Context(), asset.Spot)
	require.NoError(t, err, "UpdateAccountBalances must not error for a snapshot older than the stored one")
	require.Len(t, subAccounts, 1, "UpdateAccountBalances must return the stored sub-account")
	assert.Equal(t, 2.0, subAccounts[0].Balances[currency.BTC].Total, "UpdateAccountBalances should return the stored balances in place of an older snapshot's")
	btcStored, err := stale.Accounts.GetBalance("", staleCreds, asset.Spot, currency.BTC)
	require.NoError(t, err, "GetBalance must not error")
	assert.Equal(t, 2.0, btcStored.Total, "an older snapshot should not replace the stored balances")
	assert.Equal(t, time.UnixMilli(1794466000000), stale.balanceSnapshotTime(staleCreds), "an older snapshot should leave the stored snapshot's time")
	_, err = ex.UpdateAccountBalances(t.Context(), asset.Futures)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "UpdateAccountBalances should reject an asset other than spot")

	t.Run("without credentials", func(t *testing.T) {
		t.Parallel()
		unconfigured := routedTestExchange(t, nil)
		unconfigured.SetCredentials(nil)
		_, err := unconfigured.UpdateAccountBalances(t.Context(), asset.Spot)
		assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "UpdateAccountBalances should refuse a poll without credentials before any request")
	})

	t.Run("each configured account is ordered by its own updates", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		// Replies by account, which each request's API key names
		replies := map[string][]string{
			"A": {
				`{"updateTime":1794466000000,"balances":[{"asset":"BTC","free":"1","locked":"0"}]}`,
				`{"updateTime":1794466100000,"balances":[{"asset":"BTC","free":"1.25","locked":"0"}]}`,
				`{"updateTime":1794466050000,"balances":[{"asset":"BTC","free":"1.1","locked":"0"}]}`,
				`{"updateTime":1794466020000,"balances":[{"asset":"BTC","free":"0.9","locked":"0"}]}`,
			},
			"B": {
				`{"updateTime":1794465000000,"balances":[{"asset":"BTC","free":"0.5","locked":"0"}]}`,
				`{"updateTime":1794465500000,"balances":[{"asset":"BTC","free":"2","locked":"0.5"}]}`,
				`{"updateTime":1794465200000,"balances":[{"asset":"BTC","free":"0.75","locked":"0"}]}`,
				`{"updateTime":1794465550000,"balances":[{"asset":"BTC","free":"0.8","locked":"0"},{"asset":"ETH","free":"1","locked":"0"}]}`,
			},
			"C": {`{"updateTime":1794464000000,"balances":[{"asset":"BTC","free":"3","locked":"0"}]}`},
			"D": {
				`{"updateTime":1794465000000,"balances":[{"asset":"BTC","free":"0.5","locked":"0"}]}`,
				`{"updateTime":1794465500000,"balances":[{"asset":"BTC","free":"2","locked":"0"}]}`,
			},
		}
		ex := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/account": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			account := strings.TrimSuffix(strings.TrimPrefix(r.Header.Get("X-MBX-APIKEY"), "account-"), "-key")
			if !assert.NotEmptyf(t, replies[account], "account %s should be polled once for each of its snapshots", account) {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			writeResponse(t, w, replies[account][0])
			replies[account] = replies[account][1:]
		}})
		configure := func(account string) *accounts.Credentials {
			creds := &accounts.Credentials{Key: "account-" + account + "-key", Secret: "account-" + account + "-secret"}
			ex.SetCredentials(creds)
			return creds
		}
		poll := func(account string, totals map[currency.Code]float64) {
			t.Helper()
			creds := configure(account)
			subAccounts, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
			require.NoErrorf(t, err, "UpdateAccountBalances must not error for account %s", account)
			require.Lenf(t, subAccounts, 1, "UpdateAccountBalances must return one sub-account for account %s", account)
			for c, total := range totals {
				assert.Equalf(t, total, subAccounts[0].Balances[c].Total, "UpdateAccountBalances should return the latest %s balance of account %s", c, account)
				stored, err := ex.Accounts.GetBalance("", creds, asset.Spot, c)
				require.NoErrorf(t, err, "GetBalance must not error for the %s balance of account %s", c, account)
				assert.Equalf(t, total, stored.Total, "UpdateAccountBalances should store the latest %s balance of account %s", c, account)
			}
		}
		poll("B", map[currency.Code]float64{currency.BTC: 0.5})
		poll("A", map[currency.Code]float64{currency.BTC: 1})
		// A poll carrying D's credentials stores D's balances before D is configured
		subAccounts, err := ex.UpdateAccountBalances(accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "account-D-key", Secret: "account-D-secret"}), asset.Spot)
		require.NoError(t, err, "UpdateAccountBalances must not error for a poll carrying account D's credentials")
		require.Len(t, subAccounts, 1, "UpdateAccountBalances must return one sub-account for a poll carrying account D's credentials")
		assert.Equal(t, 0.5, subAccounts[0].Balances[currency.BTC].Total, "UpdateAccountBalances should return account D's balance for a poll carrying its credentials")
		poll("D", map[currency.Code]float64{currency.BTC: 2})
		// The accounts of C and B last changed before A's, and C has no balances stored yet
		poll("C", map[currency.Code]float64{currency.BTC: 3})
		poll("B", map[currency.Code]float64{currency.BTC: 2.5})
		// B's stream reports its ETH after its latest snapshot, before A is configured again
		streamed := accounts.NewSubAccount(asset.Spot, "")
		streamed.Balances.Set(currency.BTC, accounts.Balance{Total: 2.5, Free: 2, Hold: 0.5})
		streamed.Balances.Set(currency.ETH, accounts.Balance{Total: 9, Free: 9})
		accountB := configure("B")
		require.NoError(t, ex.Accounts.Save(accounts.DeployCredentialsToContext(t.Context(), accountB), accounts.SubAccounts{streamed}, true), "Save must not error")
		ex.recordBalanceEvent(accountB, time.UnixMilli(1794465600000), currency.ETH)
		poll("A", map[currency.Code]float64{currency.BTC: 1.25})
		// Back on B, a snapshot older than B's latest is left out, and a newer one keeps the ETH B's stream reported later
		poll("B", map[currency.Code]float64{currency.BTC: 2.5, currency.ETH: 9})
		poll("B", map[currency.Code]float64{currency.BTC: 0.8, currency.ETH: 9})
		// A snapshot older than A's latest is left out after the credentials are cleared and A is configured again
		ex.SetCredentials(nil)
		poll("A", map[currency.Code]float64{currency.BTC: 1.25})
		// An account sharing A's API key with a sub-account of its own is ordered by its own updates alone
		sub := &accounts.Credentials{Key: "account-A-key", Secret: "account-A-secret", SubAccount: "account-A-sub"}
		ex.SetCredentials(sub)
		subAccounts, err = ex.UpdateAccountBalances(t.Context(), asset.Spot)
		require.NoError(t, err, "UpdateAccountBalances must not error for account A's sub-account")
		require.Len(t, subAccounts, 1, "UpdateAccountBalances must return one sub-account for account A's sub-account")
		assert.Equal(t, 0.9, subAccounts[0].Balances[currency.BTC].Total, "UpdateAccountBalances should return the sub-account's snapshot though account A's latest is later")
	})

	// balanceVenue returns an exchange whose fake venue answers each account's polls with its replies in turn, by the API
	// key a poll is signed with, holding each of the first holds polls signed with the key held until it is released
	balanceVenue := func(t *testing.T, held string, holds int, replies map[string][]string) (ex *Exchange, reached <-chan int, release func(poll int)) {
		t.Helper()
		reachedC := make(chan int, holds)
		releases := make([]chan struct{}, holds)
		releaseOnce := make([]sync.Once, holds)
		for i := range releases {
			releases[i] = make(chan struct{})
		}
		var mu sync.Mutex
		polls := make(map[string]int)
		ex = routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/account": func(w http.ResponseWriter, r *http.Request) {
			key := r.Header.Get("X-MBX-APIKEY")
			mu.Lock()
			polls[key]++
			poll := polls[key]
			var reply string
			if queue := replies[key]; len(queue) > 0 {
				reply, replies[key] = queue[0], queue[1:]
			}
			mu.Unlock()
			if !assert.NotEmptyf(t, reply, "poll %d should have a reply for its account", poll) {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if key == held && poll <= holds {
				reachedC <- poll
				select {
				case <-releases[poll-1]:
				case <-time.After(5 * time.Second):
					assert.Failf(t, "held poll not released", "held poll %d should be released", poll)
				}
			}
			writeResponse(t, w, reply)
		}})
		release = func(poll int) { releaseOnce[poll-1].Do(func() { close(releases[poll-1]) }) }
		// Registered after the test server's cleanup, so it runs first and a held reply never outlasts the test
		t.Cleanup(func() {
			for poll := range holds {
				release(poll + 1)
			}
		})
		return ex, reachedC, release
	}
	type pollResult struct {
		subAccounts accounts.SubAccounts
		err         error
	}
	startPoll := func(ctx context.Context, ex *Exchange) <-chan pollResult {
		done := make(chan pollResult, 1)
		go func() {
			subAccounts, err := ex.UpdateAccountBalances(ctx, asset.Spot)
			done <- pollResult{subAccounts, err}
		}()
		return done
	}
	awaitPoll := func(t *testing.T, done <-chan pollResult) accounts.SubAccounts {
		t.Helper()
		select {
		case got := <-done:
			require.NoError(t, got.err, "UpdateAccountBalances must not error for the held poll")
			require.Len(t, got.subAccounts, 1, "UpdateAccountBalances must return one sub-account for the held poll")
			return got.subAccounts
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the held poll must return once released")
			return nil
		}
	}
	awaitHeld := func(t *testing.T, reached <-chan int, poll int) {
		t.Helper()
		select {
		case got := <-reached:
			require.Equal(t, poll, got, "the held polls must reach the venue in turn")
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the held poll must reach the venue")
		}
	}
	pollSpot := func(t *testing.T, ctx context.Context, ex *Exchange) accounts.CurrencyBalances {
		t.Helper()
		subAccounts, err := ex.UpdateAccountBalances(ctx, asset.Spot)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		require.Len(t, subAccounts, 1, "UpdateAccountBalances must return one sub-account")
		return subAccounts[0].Balances
	}
	storedTotal := func(t *testing.T, ex *Exchange, account *accounts.Credentials, c currency.Code) float64 {
		t.Helper()
		stored, err := ex.Accounts.GetBalance("", account, asset.Spot, c)
		require.NoErrorf(t, err, "GetBalance must not error for %s", c)
		return stored.Total
	}
	accountA := &accounts.Credentials{Key: "account-a-key", Secret: "account-a-secret"}
	accountB := &accounts.Credentials{Key: "account-b-key", Secret: "account-b-secret"}
	saveSpot := func(t *testing.T, ex *Exchange, account *accounts.Credentials, balances map[currency.Code]float64) {
		t.Helper()
		subAccount := accounts.NewSubAccount(asset.Spot, "")
		for c, total := range balances {
			subAccount.Balances.Set(c, accounts.Balance{Total: total, Free: total})
		}
		require.NoError(t, ex.Accounts.Save(accounts.DeployCredentialsToContext(t.Context(), account), accounts.SubAccounts{subAccount}, true), "Save must not error")
	}

	t.Run("a poll older than its account's latest is its own account's when the configured account changes before its reply arrives", func(t *testing.T) {
		t.Parallel()
		ex, reached, release := balanceVenue(t, accountA.Key, 1, map[string][]string{
			accountA.Key: {`{"updateTime":1794466000000,"balances":[{"asset":"BTC","free":"2","locked":"0"}]}`, `{"updateTime":1794466100000,"balances":[{"asset":"BTC","free":"3","locked":"0"}]}`},
			accountB.Key: {`{"updateTime":1794465000000,"balances":[{"asset":"BTC","free":"8","locked":"0"}]}`},
		})
		ex.SetCredentials(accountA)
		held := startPoll(t.Context(), ex)
		awaitHeld(t, reached, 1)
		assert.Equal(t, 3.0, pollSpot(t, t.Context(), ex)[currency.BTC].Total, "UpdateAccountBalances should return account A's second snapshot")
		saveSpot(t, ex, accountB, map[currency.Code]float64{currency.BTC: 9})
		ex.SetCredentials(accountB)
		release(1)
		assert.Equal(t, 3.0, awaitPoll(t, held)[0].Balances[currency.BTC].Total, "account A's first poll should return account A's latest balances in place of its older reply")
		assert.Equal(t, 3.0, storedTotal(t, ex, accountA, currency.BTC), "account A's older reply should not replace its latest balances")
		assert.Equal(t, 9.0, storedTotal(t, ex, accountB, currency.BTC), "account A's reply should not be stored for account B")
		assert.Zero(t, ex.balanceSnapshotTime(accountB), "account A's reply should record no snapshot time for account B")
		assert.Equal(t, 8.0, pollSpot(t, t.Context(), ex)[currency.BTC].Total, "UpdateAccountBalances should return account B's own snapshot")
		assert.Equal(t, 8.0, storedTotal(t, ex, accountB, currency.BTC), "account B's own snapshot should be stored")
	})

	t.Run("a poll newer than its account's latest is its own account's when the configured account changes before its reply arrives", func(t *testing.T) {
		t.Parallel()
		ex, reached, release := balanceVenue(t, accountA.Key, 1, map[string][]string{
			accountA.Key: {`{"updateTime":1794466000000,"balances":[{"asset":"BTC","free":"2","locked":"0"}]}`},
			accountB.Key: {`{"updateTime":1794465000000,"balances":[{"asset":"BTC","free":"8","locked":"0"}]}`},
		})
		ex.SetCredentials(accountA)
		held := startPoll(t.Context(), ex)
		awaitHeld(t, reached, 1)
		// Account A's stream reports its ETH after the held reply's update time, and account B's stream its USDT
		saveSpot(t, ex, accountA, map[currency.Code]float64{currency.ETH: 5})
		ex.recordBalanceEvent(accountA, time.UnixMilli(1794466000500), currency.ETH)
		saveSpot(t, ex, accountB, map[currency.Code]float64{currency.BTC: 9, currency.ETH: 6, currency.USDT: 7})
		ex.recordBalanceEvent(accountB, time.UnixMilli(1794466000500), currency.USDT)
		ex.SetCredentials(accountB)
		release(1)
		balances := awaitPoll(t, held)[0].Balances
		assert.Equal(t, 2.0, balances[currency.BTC].Total, "account A's first poll should return its reply's BTC")
		assert.Equal(t, 5.0, balances[currency.ETH].Total, "account A's first poll should return the ETH account A's stream reported later")
		assert.NotContains(t, balances, currency.USDT, "account A's first poll should return none of account B's streamed balances")
		assert.Equal(t, 2.0, storedTotal(t, ex, accountA, currency.BTC), "account A's reply should be stored for account A")
		assert.Equal(t, 5.0, storedTotal(t, ex, accountA, currency.ETH), "account A's streamed ETH should be kept")
		_, err := ex.Accounts.GetBalance("", accountA, asset.Spot, currency.USDT)
		assert.ErrorIs(t, err, accounts.ErrNoBalances, "account B's streamed USDT should not be stored for account A")
		assert.Equal(t, 9.0, storedTotal(t, ex, accountB, currency.BTC), "account A's reply should not be stored for account B")
		assert.Zero(t, ex.balanceSnapshotTime(accountB), "account A's reply should record no snapshot time for account B")
		assert.Equal(t, 8.0, pollSpot(t, t.Context(), ex)[currency.BTC].Total, "UpdateAccountBalances should return account B's own snapshot")
	})

	for _, initial := range []struct {
		name    string
		account *accounts.Credentials
	}{{name: "another account", account: accountA}, {name: "no account"}} {
		t.Run("a poll begun with another account's credentials while "+initial.name+" is configured is ordered by that account's updates once it is configured", func(t *testing.T) {
			t.Parallel()
			ex, reached, release := balanceVenue(t, accountB.Key, 1, map[string][]string{
				accountB.Key: {`{"updateTime":1794466000000,"balances":[{"asset":"BTC","free":"2","locked":"0"}]}`, `{"updateTime":1794466100000,"balances":[{"asset":"BTC","free":"3","locked":"0"}]}`},
			})
			ex.SetCredentials(initial.account)
			held := startPoll(accounts.DeployCredentialsToContext(t.Context(), accountB), ex)
			awaitHeld(t, reached, 1)
			ex.SetCredentials(accountB)
			assert.Equal(t, 3.0, pollSpot(t, t.Context(), ex)[currency.BTC].Total, "UpdateAccountBalances should return account B's newer snapshot")
			release(1)
			assert.Equal(t, 3.0, awaitPoll(t, held)[0].Balances[currency.BTC].Total, "the earlier poll should return account B's latest balances in place of its older reply")
			assert.Equal(t, 3.0, storedTotal(t, ex, accountB, currency.BTC), "the earlier poll's older reply should not replace account B's latest balances")
		})
	}

	t.Run("a poll begun with another account's credentials keeps that account's streamed balances once it is configured", func(t *testing.T) {
		t.Parallel()
		ex, reached, release := balanceVenue(t, accountB.Key, 1, map[string][]string{
			accountB.Key: {`{"updateTime":1794466000000,"balances":[{"asset":"BTC","free":"2","locked":"0"}]}`},
		})
		ex.SetCredentials(accountA)
		held := startPoll(accounts.DeployCredentialsToContext(t.Context(), accountB), ex)
		awaitHeld(t, reached, 1)
		// Account A's stream reports its ETH, and account B's its BTC, after the held reply's update time
		saveSpot(t, ex, accountA, map[currency.Code]float64{currency.ETH: 9})
		ex.recordBalanceEvent(accountA, time.UnixMilli(1794466000500), currency.ETH)
		ex.SetCredentials(accountB)
		saveSpot(t, ex, accountB, map[currency.Code]float64{currency.BTC: 3})
		ex.recordBalanceEvent(accountB, time.UnixMilli(1794466000500), currency.BTC)
		release(1)
		balances := awaitPoll(t, held)[0].Balances
		assert.Equal(t, 3.0, balances[currency.BTC].Total, "the earlier poll should return the BTC account B's stream reported later")
		assert.NotContains(t, balances, currency.ETH, "the earlier poll should return none of account A's streamed balances")
		assert.Equal(t, 3.0, storedTotal(t, ex, accountB, currency.BTC), "account B's streamed BTC should be kept")
		_, err := ex.Accounts.GetBalance("", accountB, asset.Spot, currency.ETH)
		assert.ErrorIs(t, err, accounts.ErrNoBalances, "account A's streamed ETH should not be stored for account B")
	})

	t.Run("polls begun with another account's credentials are ordered by that account's updates once it is configured, the newer reply first", func(t *testing.T) {
		t.Parallel()
		ex, reached, release := balanceVenue(t, accountB.Key, 2, map[string][]string{
			accountB.Key: {`{"updateTime":1794466000000,"balances":[{"asset":"BTC","free":"2","locked":"0"}]}`, `{"updateTime":1794466100000,"balances":[{"asset":"BTC","free":"3","locked":"0"}]}`},
		})
		ex.SetCredentials(accountA)
		ctx := accounts.DeployCredentialsToContext(t.Context(), accountB)
		older := startPoll(ctx, ex)
		awaitHeld(t, reached, 1)
		newer := startPoll(ctx, ex)
		awaitHeld(t, reached, 2)
		ex.SetCredentials(accountB)
		release(2)
		assert.Equal(t, 3.0, awaitPoll(t, newer)[0].Balances[currency.BTC].Total, "the newer poll should return its reply")
		release(1)
		assert.Equal(t, 3.0, awaitPoll(t, older)[0].Balances[currency.BTC].Total, "the older poll should return account B's latest balances in place of its reply")
		assert.Equal(t, 3.0, storedTotal(t, ex, accountB, currency.BTC), "the older reply should not replace account B's latest balances")
	})

	t.Run("another account's polls and events are ordered by that account's updates", func(t *testing.T) {
		t.Parallel()
		ex, _, _ := balanceVenue(t, "", 0, map[string][]string{
			accountB.Key: {
				`{"updateTime":1794466000000,"balances":[{"asset":"BTC","free":"2","locked":"0"}]}`,
				`{"updateTime":1794466000000,"balances":[]}`,
				`{"updateTime":1794466200000,"balances":[{"asset":"BTC","free":"5","locked":"0"}]}`,
				`{"updateTime":1794466200000,"balances":[{"asset":"BTC","free":"4","locked":"0"}]}`,
				`{"updateTime":1794466150000,"balances":[{"asset":"BTC","free":"3","locked":"0"}]}`,
			},
		})
		ex.SetCredentials(accountA)
		ctx := accounts.DeployCredentialsToContext(t.Context(), accountB)
		require.NoError(t, ex.processAccountPosition(ctx, accountB, []byte(`{"e":"outboundAccountPosition","E":1794466100003,"u":1794466100000,"B":[{"a":"BTC","f":"3","l":"0"}]}`)), "processAccountPosition must not error")
		assert.Equal(t, 3.0, pollSpot(t, ctx, ex)[currency.BTC].Total, "a poll older than account B's event should return the event's balance")
		assert.Equal(t, 3.0, storedTotal(t, ex, accountB, currency.BTC), "a poll older than account B's event should leave the event's balance stored")
		assert.Equal(t, 3.0, pollSpot(t, ctx, ex)[currency.BTC].Total, "a poll older than account B's event that lists no balances should return the event's")
		assert.Equal(t, 5.0, pollSpot(t, ctx, ex)[currency.BTC].Total, "a poll newer than account B's event should return its reply")
		assert.Equal(t, 4.0, pollSpot(t, ctx, ex)[currency.BTC].Total, "a poll as of the same time as account B's latest should return its reply")
		require.NoError(t, ex.processAccountPosition(ctx, accountB, []byte(`{"e":"outboundAccountPosition","E":1794466100003,"u":1794466100000,"B":[{"a":"BTC","f":"3","l":"0"}]}`)), "processAccountPosition must not error for an event older than the latest poll")
		assert.Equal(t, 4.0, storedTotal(t, ex, accountB, currency.BTC), "an event older than account B's latest poll should not replace its balance")
		assert.Equal(t, 4.0, pollSpot(t, ctx, ex)[currency.BTC].Total, "a poll older than account B's latest should return the latest balance")
		assert.Equal(t, 4.0, storedTotal(t, ex, accountB, currency.BTC), "a poll older than account B's latest should not replace its balance")
		assert.Empty(t, ex.balanceEventTimes(accountA), "account B's events should record nothing for the configured account")
		assert.Zero(t, ex.balanceSnapshotTime(accountA), "account B's polls should record nothing for the configured account")
	})

	t.Run("a snapshot with a balance that can't be stored still leaves out older events and polls", func(t *testing.T) {
		t.Parallel()
		ex, _, _ := balanceVenue(t, "", 0, map[string][]string{
			accountB.Key: {
				`{"updateTime":1794466100000,"balances":[{"asset":"BTC","free":"3","locked":"0"},{"asset":"USDT","free":"500","locked":"0"}]}`,
				`{"updateTime":1794466000000,"balances":[{"asset":"BTC","free":"2","locked":"0"},{"asset":"USDT","free":"1000","locked":"0"}]}`,
			},
		})
		ex.SetCredentials(accountA)
		ctx := accounts.DeployCredentialsToContext(t.Context(), accountB)
		// The stored USDT carries an update time an hour ahead, so no poll can replace it
		ahead := accounts.NewSubAccount(asset.Spot, "")
		ahead.Balances.Set(currency.USDT, accounts.Balance{Total: 7, Free: 7, UpdatedAt: time.Now().Add(time.Hour)})
		require.NoError(t, ex.Accounts.Save(ctx, accounts.SubAccounts{ahead}, true), "Save must not error")
		_, err := ex.UpdateAccountBalances(ctx, asset.Spot)
		require.ErrorContains(t, err, "out of sequence", "UpdateAccountBalances must return the error storing a balance")
		require.NoError(t, ex.processAccountPosition(ctx, accountB, []byte(`{"e":"outboundAccountPosition","E":1794466050003,"u":1794466050000,"B":[{"a":"BTC","f":"2.5","l":"0"}]}`)), "processAccountPosition must not error for an event older than the snapshot")
		assert.Equal(t, 3.0, storedTotal(t, ex, accountB, currency.BTC), "an older event should not replace a balance the snapshot stored")
		assert.Equal(t, 3.0, pollSpot(t, ctx, ex)[currency.BTC].Total, "UpdateAccountBalances should return the stored balances in place of an older snapshot's")
		assert.Equal(t, 3.0, storedTotal(t, ex, accountB, currency.BTC), "an older snapshot should not replace a balance the latest one stored")
	})

	t.Run("a poll before Setup, with no store to save it, leaves the next one to be stored", func(t *testing.T) {
		t.Parallel()
		ex, _, _ := balanceVenue(t, "", 0, map[string][]string{
			accountA.Key: {`{"updateTime":1794466100000,"balances":[{"asset":"BTC","free":"3","locked":"0"}]}`, `{"updateTime":1794466000000,"balances":[{"asset":"BTC","free":"2","locked":"0"}]}`},
		})
		ex.SetCredentials(accountA)
		store := ex.Accounts
		ex.Accounts = nil
		_, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
		require.ErrorIs(t, err, common.ErrNilPointer, "UpdateAccountBalances must return the error of an exchange without a store")
		ex.Accounts = store
		assert.Equal(t, 2.0, pollSpot(t, t.Context(), ex)[currency.BTC].Total, "a poll that stored nothing should not leave out an older one")
		assert.Equal(t, 2.0, storedTotal(t, ex, accountA, currency.BTC), "a poll after one that stored nothing should be stored")
	})

	t.Run("a poll older than its account's latest is left out when the credentials are cleared before its reply arrives", func(t *testing.T) {
		t.Parallel()
		ex, reached, release := balanceVenue(t, accountA.Key, 1, map[string][]string{
			accountA.Key: {`{"updateTime":1794466000000,"balances":[{"asset":"BTC","free":"2","locked":"0"}]}`, `{"updateTime":1794466100000,"balances":[{"asset":"BTC","free":"3","locked":"0"}]}`},
		})
		ex.SetCredentials(accountA)
		held := startPoll(t.Context(), ex)
		awaitHeld(t, reached, 1)
		assert.Equal(t, 3.0, pollSpot(t, t.Context(), ex)[currency.BTC].Total, "UpdateAccountBalances should return account A's second snapshot")
		ex.SetCredentials(nil)
		release(1)
		assert.Equal(t, 3.0, awaitPoll(t, held)[0].Balances[currency.BTC].Total, "account A's first poll should return account A's latest balances in place of its older reply")
		assert.Equal(t, 3.0, storedTotal(t, ex, accountA, currency.BTC), "account A's older reply should not replace its latest balances")
	})

	t.Run("a newer snapshot with its balances at zero orders an older one", func(t *testing.T) {
		t.Parallel()
		ex, _, _ := balanceVenue(t, "", 0, map[string][]string{
			accountA.Key: {`{"updateTime":1794466100000,"balances":[{"asset":"BTC","free":"0","locked":"0"}]}`, `{"updateTime":1794466000000,"balances":[{"asset":"BTC","free":"2","locked":"0"}]}`},
		})
		ex.SetCredentials(accountA)
		assert.Zero(t, pollSpot(t, t.Context(), ex)[currency.BTC].Total, "UpdateAccountBalances should return the snapshot's zero BTC")
		assert.Zero(t, pollSpot(t, t.Context(), ex)[currency.BTC].Total, "UpdateAccountBalances should return the latest zero BTC in place of an older snapshot")
		assert.Zero(t, storedTotal(t, ex, accountA, currency.BTC), "an older snapshot should not replace the latest zero BTC")
	})

	t.Run("a reply without an account update time is stored without ordering later replies", func(t *testing.T) {
		t.Parallel()
		ex, _, _ := balanceVenue(t, "", 0, map[string][]string{
			accountA.Key: {`{"balances":[{"asset":"BTC","free":"1","locked":"0"}]}`, `{"updateTime":1794466000000,"balances":[{"asset":"BTC","free":"3","locked":"0"}]}`},
		})
		ex.SetCredentials(accountA)
		assert.Equal(t, 1.0, pollSpot(t, t.Context(), ex)[currency.BTC].Total, "UpdateAccountBalances should return a reply without an account update time")
		assert.Zero(t, ex.balanceSnapshotTime(accountA), "a reply without an account update time should record no snapshot time")
		assert.Equal(t, 3.0, pollSpot(t, t.Context(), ex)[currency.BTC].Total, "UpdateAccountBalances should return the next reply")
		assert.Equal(t, 3.0, storedTotal(t, ex, accountA, currency.BTC), "the next reply should be stored")
	})

	t.Run("a configured account with a sub-account is stored, ordered and returned as that sub-account", func(t *testing.T) {
		t.Parallel()
		ex, _, _ := balanceVenue(t, "", 0, map[string][]string{
			accountA.Key: {`{"updateTime":1794466100000,"balances":[{"asset":"BTC","free":"3","locked":"0"}]}`, `{"updateTime":1794466000000,"balances":[{"asset":"BTC","free":"2","locked":"0"}]}`},
		})
		sub := &accounts.Credentials{Key: accountA.Key, Secret: accountA.Secret, SubAccount: "account-a-sub"}
		saveSpot(t, ex, accountA, map[currency.Code]float64{currency.BTC: 9})
		ex.SetCredentials(sub)
		assert.Equal(t, 3.0, pollSpot(t, t.Context(), ex)[currency.BTC].Total, "UpdateAccountBalances should return the sub-account's snapshot")
		assert.Equal(t, 3.0, pollSpot(t, t.Context(), ex)[currency.BTC].Total, "UpdateAccountBalances should return the sub-account's latest balances in place of an older snapshot")
		assert.Equal(t, 3.0, storedTotal(t, ex, sub, currency.BTC), "the sub-account's latest snapshot should be stored for it")
		assert.Equal(t, 9.0, storedTotal(t, ex, accountA, currency.BTC), "the sub-account's snapshots should not be stored for the main account")
	})

	t.Run("a poll with a sub-account override is stored for that sub-account", func(t *testing.T) {
		t.Parallel()
		ex, _, _ := balanceVenue(t, "", 0, map[string][]string{
			accountA.Key: {`{"updateTime":1794466000000,"balances":[{"asset":"BTC","free":"3","locked":"0"}]}`},
		})
		ex.SetCredentials(accountA)
		saveSpot(t, ex, accountA, map[currency.Code]float64{currency.BTC: 9})
		assert.Equal(t, 3.0, pollSpot(t, accounts.DeploySubAccountOverrideToContext(t.Context(), "account-a-sub"), ex)[currency.BTC].Total, "UpdateAccountBalances should return the sub-account's snapshot")
		sub := &accounts.Credentials{Key: accountA.Key, Secret: accountA.Secret, SubAccount: "account-a-sub"}
		assert.Equal(t, 3.0, storedTotal(t, ex, sub, currency.BTC), "the snapshot should be stored for the sub-account")
		assert.Equal(t, 9.0, storedTotal(t, ex, accountA, currency.BTC), "the snapshot should not be stored for the main account")
	})

	t.Run("a poll carrying the configured account's credentials with authenticated support off is ordered by that account's updates", func(t *testing.T) {
		t.Parallel()
		ex, reached, release := balanceVenue(t, accountA.Key, 1, map[string][]string{
			accountA.Key: {`{"updateTime":1794466000000,"balances":[{"asset":"BTC","free":"2","locked":"0"}]}`, `{"updateTime":1794466100000,"balances":[{"asset":"BTC","free":"3","locked":"0"}]}`},
		})
		ex.SetCredentials(accountA)
		ex.LoadedByConfig = true
		ex.API.AuthenticatedSupport, ex.API.AuthenticatedWebsocketSupport = false, false
		ctx := accounts.DeployCredentialsToContext(t.Context(), accountA)
		held := startPoll(ctx, ex)
		awaitHeld(t, reached, 1)
		assert.Equal(t, 3.0, pollSpot(t, ctx, ex)[currency.BTC].Total, "UpdateAccountBalances should return account A's second snapshot")
		ex.SetCredentials(accountB)
		release(1)
		assert.Equal(t, 3.0, awaitPoll(t, held)[0].Balances[currency.BTC].Total, "account A's first poll should return account A's latest balances in place of its older reply")
		assert.Equal(t, 3.0, storedTotal(t, ex, accountA, currency.BTC), "account A's older reply should not replace its latest balances")
	})

	t.Run("a poll resolving its credentials as the configured account changes is ordered by its own account's updates", func(t *testing.T) {
		t.Parallel()
		ex, _, _ := balanceVenue(t, "", 0, map[string][]string{
			accountA.Key: {`{"updateTime":1794466100000,"balances":[{"asset":"BTC","free":"3","locked":"0"}]}`, `{"updateTime":1794466000000,"balances":[{"asset":"BTC","free":"2","locked":"0"}]}`},
		})
		ex.SetCredentials(accountA)
		assert.Equal(t, 3.0, pollSpot(t, t.Context(), ex)[currency.BTC].Total, "UpdateAccountBalances should return account A's snapshot")
		// GetCredentials looks the sub-account override up after copying the configured credentials, so the change lands
		// between the poll's credentials and any later read of the configured account
		ctx := &subAccountLookupHook{Context: t.Context(), hook: func() { ex.SetCredentials(accountB) }}
		assert.Equal(t, 3.0, pollSpot(t, ctx, ex)[currency.BTC].Total, "the poll should return account A's latest balances in place of its older reply")
		assert.Equal(t, 3.0, storedTotal(t, ex, accountA, currency.BTC), "account A's older reply should not replace its latest balances")
		_, err := ex.Accounts.GetBalance("", accountB, asset.Spot, currency.BTC)
		assert.ErrorIs(t, err, accounts.ErrNoBalances, "account A's reply should not be stored for account B")
	})
}

// subAccountLookupHook is a context that runs hook the first time its sub-account override is looked up
type subAccountLookupHook struct {
	context.Context //nolint:containedctx // subAccountLookupHook implements context.Context
	once            sync.Once
	hook            func()
}

// Value runs the hook on the first sub-account override lookup, then returns the context's value
func (c *subAccountLookupHook) Value(k any) any {
	if k == accounts.ContextSubAccountFlag {
		c.once.Do(c.hook)
	}
	return c.Context.Value(k)
}

func TestGetRecentTrades(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		skipUnlessLive(t, false)
		trades, err := e.GetRecentTrades(t.Context(), spotTradablePair, asset.Spot)
		require.NoError(t, err, "GetRecentTrades must not error")
		assert.NotEmpty(t, trades, "GetRecentTrades should return the pair's trades")
	})

	body := `[{"id":2,"price":"70001","qty":"0.2","time":1794466395185,"isBuyerMaker":true},{"id":1,"price":"70000","qty":"0.1","time":1794466395184,"isBuyerMaker":false}]`
	ex := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/trades": reply(t, url.Values{"symbol": {"BTCUSDT"}, "limit": {"1000"}}, body)})
	trades, err := ex.GetRecentTrades(t.Context(), currency.NewBTCUSDT(), asset.Spot)
	require.NoError(t, err, "GetRecentTrades must not error")
	require.Len(t, trades, 2, "GetRecentTrades must return every trade")
	assert.Equal(t, trade.Data{
		TID: "1", Exchange: ex.Name, CurrencyPair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy,
		Price: 70000, Amount: 0.1, Timestamp: time.UnixMilli(1794466395184),
	}, trades[0], "GetRecentTrades should convert the trades sorted by time")
	assert.Equal(t, order.Sell, trades[1].Side, "a trade whose buyer made the market should be a sell")
	_, err = ex.GetRecentTrades(t.Context(), currency.NewBTCUSDT(), asset.Futures)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "GetRecentTrades should reject an asset other than spot")
}

func TestTradeTakerSide(t *testing.T) {
	t.Parallel()
	assert.Equal(t, order.Sell, tradeTakerSide(true), "the taker should sell when the buyer made the market")
	assert.Equal(t, order.Buy, tradeTakerSide(false), "the taker should buy when the seller made the market")
}

func TestGetHistoricTrades(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		skipUnlessLive(t, false)
		_, err := e.GetHistoricTrades(t.Context(), spotTradablePair, asset.Spot, time.Now().Add(-15*time.Minute), time.Now())
		assert.NoError(t, err, "GetHistoricTrades should not error")
	})

	start, end := time.UnixMilli(1794466000000), time.UnixMilli(1794466400000)
	var requests atomic.Int32
	ex := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/aggTrades": func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if requests.Add(1) == 1 {
			assert.Equal(t, url.Values{"symbol": {"BTCUSDT"}, "startTime": {"1794466000000"}, "endTime": {"1794466400000"}, "limit": {"1000"}}, q, "the first page should cover the window")
			writeResponse(t, w, `[{"a":1,"p":"70000","q":"0.1","T":1794466100000,"m":true},{"a":2,"p":"70001","q":"0.2","T":1794466200000,"m":false}]`)
			return
		}
		assert.Equal(t, url.Values{"symbol": {"BTCUSDT"}, "fromId": {"2"}, "limit": {"1000"}}, q, "a later page should start at the last trade")
		writeResponse(t, w, `[{"a":2,"p":"70001","q":"0.2","T":1794466200000,"m":false},{"a":3,"p":"70002","q":"0.3","T":1794466400000,"m":true},{"a":4,"p":"70003","q":"0.4","T":1794466500000,"m":false}]`)
	}})
	trades, err := ex.GetHistoricTrades(t.Context(), currency.NewBTCUSDT(), asset.Spot, start, end)
	require.NoError(t, err, "GetHistoricTrades must not error")
	assert.Equal(t, []trade.Data{{
		TID: "1", Exchange: ex.Name, CurrencyPair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell,
		Price: 70000, Amount: 0.1, Timestamp: time.UnixMilli(1794466100000),
	}, {
		TID: "2", Exchange: ex.Name, CurrencyPair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy,
		Price: 70001, Amount: 0.2, Timestamp: time.UnixMilli(1794466200000),
	}, {
		TID: "3", Exchange: ex.Name, CurrencyPair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell,
		Price: 70002, Amount: 0.3, Timestamp: end,
	}}, trades, "GetHistoricTrades should return the window's trades once each")
	assert.Equal(t, int32(2), requests.Load(), "GetHistoricTrades should ask for the trades after the first page")
	_, err = ex.GetHistoricTrades(t.Context(), currency.NewBTCUSDT(), asset.Spot, end, start)
	assert.ErrorIs(t, err, common.ErrStartAfterEnd, "GetHistoricTrades should reject a reversed window")
	_, err = ex.GetHistoricTrades(t.Context(), currency.NewBTCUSDT(), asset.Futures, start, end)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "GetHistoricTrades should reject an asset other than spot")
}

func TestCanUseWebsocketAPIForOrders(t *testing.T) {
	t.Parallel()
	assert.False(t, newWebsocketTestExchange(t).canUseWebsocketAPIForOrders(t.Context()), "orders should not go over a disconnected WebSocket API")
	ex := newWebsocketAPITestExchange(t, false)
	assert.False(t, ex.canUseWebsocketAPIForOrders(t.Context()), "orders should not go over the WebSocket API without authenticated websocket use")
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	assert.True(t, ex.canUseWebsocketAPIForOrders(t.Context()), "orders should go over a connected WebSocket API with authenticated websocket use")
	other := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "other-api-key", Secret: "other-api-secret"})
	assert.False(t, ex.canUseWebsocketAPIForOrders(other), "orders carrying other credentials should not go over the WebSocket API, whose connection a refusal closes")
	otherSecret := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: ex.GetDefaultCredentials().Key, Secret: "other-api-secret"})
	assert.False(t, ex.canUseWebsocketAPIForOrders(otherSecret), "orders carrying another secret for the configured key should not go over the WebSocket API")
	ex.websocketAPIKeyRejected.Store(true)
	assert.False(t, ex.canUseWebsocketAPIForOrders(t.Context()), "orders should not go over the WebSocket API once it refused the configured account's key")

	t.Run("requests carrying other credentials go over REST", func(t *testing.T) {
		t.Parallel()
		placed := `{"symbol":"BTCUSDT","orderId":1,"clientOrderId":"c","transactTime":1794466395184,"price":"70000","origQty":"0.5","executedQty":"0","cummulativeQuoteQty":"0","status":"NEW","timeInForce":"GTC","type":"LIMIT","side":"BUY"}`
		list := `{"orderListId":7,"contingencyType":"OCO","listStatusType":"EXEC_STARTED","listOrderStatus":"EXECUTING","listClientOrderId":"l","transactionTime":1794466395184,"symbol":"BTCUSDT"}`
		p := currency.NewBTCUSDT()
		for _, tc := range []struct {
			name string
			call func(context.Context, *Exchange) error
		}{
			{name: "order submission", call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.SubmitOrder(ctx, &order.Submit{Exchange: ex.Name, Pair: p, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 70000, Amount: 0.5})
				return err
			}},
			{name: "order list submission", call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.SubmitOrder(ctx, &order.Submit{Exchange: ex.Name, Pair: p, AssetType: asset.Spot, Side: order.Sell, Type: order.OCO, Price: 80000, TriggerPrice: 69000, Amount: 0.5})
				return err
			}},
			{name: "order cancellation", call: func(ctx context.Context, ex *Exchange) error {
				return ex.CancelOrder(ctx, &order.Cancel{OrderID: "1", Pair: p, AssetType: asset.Spot})
			}},
			{name: "order list cancellation", call: func(ctx context.Context, ex *Exchange) error {
				return ex.CancelOrder(ctx, &order.Cancel{OrderID: formatOrderListID(7), Pair: p, AssetType: asset.Spot})
			}},
			{name: "order lookup", call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.GetOrderInfo(ctx, "1", p, asset.Spot)
				return err
			}},
			{name: "open orders", call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.GetActiveOrders(ctx, &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{p}})
				return err
			}},
			{name: "open order lists", call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.GetActiveOrders(ctx, &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.OCO, Pairs: currency.Pairs{p}})
				return err
			}},
			{name: "pair cancellation", call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.CancelAllOrders(ctx, &order.Cancel{AssetType: asset.Spot, Pair: p})
				return err
			}},
			{name: "every symbol's cancellation", call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.CancelAllOrders(ctx, &order.Cancel{AssetType: asset.Spot})
				return err
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var wsRequests atomic.Int32
				ex, streamDials, _ := newTwoServerTestExchange(t, func(tb testing.TB, msg []byte, w *gws.Conn) error {
					tb.Helper()
					var req WebsocketAPIRequest
					require.NoError(tb, json.Unmarshal(msg, &req), "request must decode")
					if req.Method == "userDataStream.subscribe.signature" {
						return w.WriteMessage(gws.TextMessage, []byte(`{"id":"`+req.ID+`","status":200,"result":{"subscriptionId":0}}`))
					}
					wsRequests.Add(1)
					return rejectKey(tb, msg, w)
				}, true)
				server := httptest.NewTestServer(t, capRequests(t, func(w http.ResponseWriter, r *http.Request) {
					switch r.Method + " " + r.URL.Path {
					case "GET /api/v3/orderList":
						w.WriteHeader(http.StatusBadRequest)
						writeResponse(t, w, `{"code":-2011,"msg":"Order list does not exist."}`)
					case "GET /api/v3/openOrders":
						writeResponse(t, w, `[`+placed+`]`)
					case "GET /api/v3/openOrderList":
						writeResponse(t, w, `[`+list+`]`)
					case "DELETE /api/v3/openOrders":
						writeResponse(t, w, `[{"orderId":1,"status":"CANCELED"}]`)
					case "POST /api/v3/order/oco", "DELETE /api/v3/orderList":
						writeResponse(t, w, list)
					default:
						writeResponse(t, w, placed)
					}
				}))
				require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
				require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpotSupplementary.String(), server.URL), "SetRunningURL must not error")
				require.True(t, ex.canUseWebsocketAPIForOrders(t.Context()), "the configured account's requests must go over the WebSocket API")
				other := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "other-api-key", Secret: "other-api-secret"})
				assert.NoError(t, tc.call(other, ex), "the request should be sent over REST")
				assert.Zero(t, wsRequests.Load(), "a request carrying other credentials should not reach the WebSocket API")
				assert.Equal(t, int32(1), streamDials.Load(), "the market data streams should stay connected")
			})
		}
	})
}

func TestOverWebsocketAPI(t *testing.T) {
	t.Parallel()
	ex := newWebsocketAPITestExchange(t, false)
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	assert.True(t, ex.overWebsocketAPI(t.Context(), true, false), "a request naming an order ID alone should go over the WebSocket API")
	assert.True(t, ex.overWebsocketAPI(t.Context(), false, true), "a request naming a client order ID alone should go over the WebSocket API")
	assert.False(t, ex.overWebsocketAPI(t.Context(), true, true), "a request naming both IDs should go over REST, which checks both")
	other := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "other-api-key", Secret: "other-api-secret"})
	assert.False(t, ex.overWebsocketAPI(other, true, false), "a request carrying other credentials should go over REST")
}

// TestRESTWithWebsocketAuthentication checks that the wrapper methods that keep to REST, though the WebSocket API has
// their requests too, do so with websocket authentication on: that setting does not mean the WebSocket API is connected
func TestRESTWithWebsocketAuthentication(t *testing.T) {
	t.Parallel()
	p := currency.NewBTCUSDT()
	end := time.UnixMilli(1794466200000)
	start := end.Add(-time.Hour)
	for _, tc := range []struct {
		name string
		call func(context.Context, *Exchange) error
	}{
		{name: "FetchTradablePairs", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.FetchTradablePairs(ctx, asset.Spot)
			return err
		}},
		{name: "UpdateTickers", call: func(ctx context.Context, ex *Exchange) error {
			return ex.UpdateTickers(ctx, asset.Spot)
		}},
		{name: "UpdateTicker", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.UpdateTicker(ctx, p, asset.Spot)
			return err
		}},
		{name: "UpdateOrderbook", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.UpdateOrderbook(ctx, p, asset.Spot)
			return err
		}},
		{name: "UpdateAccountBalances", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.UpdateAccountBalances(ctx, asset.Spot)
			return err
		}},
		{name: "GetRecentTrades", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetRecentTrades(ctx, p, asset.Spot)
			return err
		}},
		{name: "GetHistoricTrades", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetHistoricTrades(ctx, p, asset.Spot, start, end)
			return err
		}},
		{name: "GetOrderHistory of orders", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetOrderHistory(ctx, &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{p}, StartTime: start, EndTime: end})
			return err
		}},
		{name: "GetOrderHistory of OCO order lists", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetOrderHistory(ctx, &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.OCO, Pairs: currency.Pairs{p}, StartTime: start, EndTime: end})
			return err
		}},
		{name: "GetHistoricCandles", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetHistoricCandles(ctx, p, asset.Spot, kline.OneMin, start, end)
			return err
		}},
		{name: "UpdateOrderExecutionLimits", call: func(ctx context.Context, ex *Exchange) error {
			return ex.UpdateOrderExecutionLimits(ctx, asset.Spot)
		}},
		{name: "GetServerTime", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetServerTime(ctx, asset.Spot)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestServerExchange(t, replyError(t, -1000, "An unknown error occurred while processing the request."))
			ex.API.AuthenticatedWebsocketSupport = true
			assert.ErrorIsf(t, tc.call(t.Context(), ex), errAPIResponse, "%s should return the refusal of its REST request", tc.name)
		})
	}
}

func TestContextWithCredentials(t *testing.T) {
	t.Parallel()
	ex := newLocalTestExchange(t)
	ex.SetCredentials(nil)
	ex.SkipAuthCheck = false
	_, err := ex.contextWithCredentials(t.Context())
	assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "contextWithCredentials should return the error resolving the credentials")

	configured := &accounts.Credentials{Key: "account-a-key", Secret: "account-a-secret", SubAccount: "account-a-sub"}
	other := &accounts.Credentials{Key: "account-b-key", Secret: "account-b-secret"}
	ex.SetCredentials(configured)
	caller, cancel := context.WithCancel(t.Context())
	ctx, err := ex.contextWithCredentials(caller)
	require.NoError(t, err, "contextWithCredentials must not error with credentials")
	ex.SetCredentials(other)
	creds, err := ex.GetCredentials(ctx)
	require.NoError(t, err, "GetCredentials must not error")
	assert.Equal(t, configured, creds, "contextWithCredentials should keep the configured account it resolved once another is configured")
	cancel()
	assert.ErrorIs(t, ctx.Err(), context.Canceled, "contextWithCredentials should keep the caller's cancellation")

	store := new(accounts.ContextCredentialsStore)
	store.Load(configured)
	ctx, err = ex.contextWithCredentials(context.WithValue(t.Context(), accounts.ContextCredentialsFlag, store))
	require.NoError(t, err, "contextWithCredentials must not error with a context's credentials")
	store.Load(other)
	creds, err = ex.GetCredentials(ctx)
	require.NoError(t, err, "GetCredentials must not error")
	assert.Equal(t, configured, creds, "contextWithCredentials should keep the account its context carried once the context carries another")
}

func TestLogOrderIssue(t *testing.T) {
	logged := logtest.Capture(t) // Not parallel: the captured logger is process-wide
	ex := new(Exchange)
	ex.Name = t.Name()
	ex.logOrderIssue("1", errUnknownOrderStatus)
	exp := logtest.Line{Header: "[WARN]", SubLogger: "EXCHANGE", Message: "TestLogOrderIssue spot order 1: " + errUnknownOrderStatus.Error()}
	assert.Equal(t, []logtest.Line{exp}, logged(), "logOrderIssue should log the issue with its exchange and order")
}

func TestOrderSideString(t *testing.T) {
	t.Parallel()
	for side, exp := range map[order.Side]Side{order.Buy: SideBuy, order.Bid: SideBuy, order.Sell: SideSell, order.Ask: SideSell} {
		t.Run(side.String(), func(t *testing.T) {
			t.Parallel()
			got, err := orderSideString(side)
			require.NoErrorf(t, err, "orderSideString must not error for %s", side)
			assert.Equalf(t, exp, got, "orderSideString should convert %s", side)
		})
	}
	_, err := orderSideString(order.UnknownSide)
	assert.ErrorIs(t, err, order.ErrSideIsInvalid, "orderSideString should reject an unknown side")
}

func TestListedSide(t *testing.T) {
	t.Parallel()
	for side, exp := range map[order.Side]order.Side{
		order.Buy: order.Buy, order.Bid: order.Buy, order.Long: order.Buy,
		order.Sell: order.Sell, order.Ask: order.Sell, order.Short: order.Sell,
		order.AnySide: order.AnySide, order.ClosePosition: order.ClosePosition,
	} {
		t.Run(side.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, exp, listedSide(side), "listedSide should map long sides to Buy and short sides to Sell and preserve other values")
		})
	}
}

func TestResolveTriggerOrderType(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		typ   order.Type
		price float64
		exp   order.Type
	}{
		{name: "a priced stop", typ: order.Stop, price: 1, exp: order.StopLimit},
		{name: "an unpriced stop", typ: order.Stop, exp: order.StopMarket},
		{name: "a stop with a negative price", typ: order.Stop, price: -1, exp: order.StopLimit},
		{name: "a priced take profit", typ: order.TakeProfit, price: 1, exp: order.TakeProfitLimit},
		{name: "an unpriced take profit", typ: order.TakeProfit, exp: order.TakeProfitMarket},
		{name: "a take profit with a negative price", typ: order.TakeProfit, price: -1, exp: order.TakeProfitLimit},
		{name: "a limit order", typ: order.Limit, price: 1, exp: order.Limit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, resolveTriggerOrderType(tc.typ, tc.price), "resolveTriggerOrderType should resolve the type from the order's type and price")
		})
	}
}

func TestSubmittedOrderType(t *testing.T) {
	t.Parallel()
	assert.Equal(t, order.LimitMaker, submittedOrderType(&order.Submit{Type: order.Limit, TimeInForce: order.PostOnly}), "a post only limit order should be placed as LIMIT_MAKER")
	assert.Equal(t, order.StopLimit, submittedOrderType(&order.Submit{Type: order.Stop, Price: 1}), "a bare stop should resolve to its placed form")
	assert.Equal(t, order.Market, submittedOrderType(&order.Submit{Type: order.Market}), "another type should be kept")
}

func TestTimeInForceString(t *testing.T) {
	t.Parallel()
	for tif, exp := range map[order.TimeInForce]TimeInForce{
		order.UnknownTIF: TimeInForceGoodTillCancel, order.GoodTillCancel: TimeInForceGoodTillCancel,
		order.ImmediateOrCancel: TimeInForceImmediateOrCancel, order.FillOrKill: TimeInForceFillOrKill,
	} {
		t.Run(cmp.Or(tif.String(), "unset"), func(t *testing.T) {
			t.Parallel()
			got, err := timeInForceString(tif)
			require.NoErrorf(t, err, "timeInForceString must not error for %s", tif)
			assert.Equalf(t, exp, got, "timeInForceString should convert %s", tif)
		})
	}
	_, err := timeInForceString(order.GoodTillDay)
	assert.ErrorIs(t, err, order.ErrUnsupportedTimeInForce, "timeInForceString should reject an unsupported time in force")
}

func TestNewSpotOrderValues(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		s    order.Submit
		exp  *spotOrderValues
		err  error
	}{
		{name: "limit", s: order.Submit{Side: order.Buy, Type: order.Limit, Price: 1, Amount: 2}, exp: &spotOrderValues{side: SideBuy, orderType: OrderTypeLimit, timeInForce: TimeInForceGoodTillCancel, price: 1, quantity: 2}},
		{name: "limit maker", s: order.Submit{Side: order.Sell, Type: order.LimitMaker, Price: 1, Amount: 2}, exp: &spotOrderValues{side: SideSell, orderType: OrderTypeLimitMaker, price: 1, quantity: 2}},
		{name: "quote market", s: order.Submit{Side: order.Sell, Type: order.Market, QuoteAmount: 5}, exp: &spotOrderValues{side: SideSell, orderType: OrderTypeMarket, quoteOrderQuantity: 5}},
		{name: "stop limit", s: order.Submit{Side: order.Buy, Type: order.StopLimit, Price: 1, TriggerPrice: 2, Amount: 3, TimeInForce: order.FillOrKill}, exp: &spotOrderValues{side: SideBuy, orderType: OrderTypeStopLossLimit, timeInForce: TimeInForceFillOrKill, price: 1, stopPrice: 2, quantity: 3}},
		{name: "take profit", s: order.Submit{Side: order.Buy, Type: order.TakeProfitMarket, TriggerPrice: 2, Amount: 3}, exp: &spotOrderValues{side: SideBuy, orderType: OrderTypeTakeProfit, stopPrice: 2, quantity: 3}},
		{name: "no side", s: order.Submit{Type: order.Limit, Price: 1, Amount: 2}, err: order.ErrSideIsInvalid},
		{name: "unsupported type", s: order.Submit{Side: order.Buy, Type: order.TrailingStop, Amount: 2}, err: order.ErrUnsupportedOrderType},
		{name: "market time in force", s: order.Submit{Side: order.Buy, Type: order.Market, Amount: 2, TimeInForce: order.FillOrKill}, err: order.ErrUnsupportedTimeInForce},
		{name: "limit time in force", s: order.Submit{Side: order.Buy, Type: order.Limit, Price: 1, Amount: 2, TimeInForce: order.GoodTillDay}, err: order.ErrUnsupportedTimeInForce},
		{name: "unpriced limit", s: order.Submit{Side: order.Buy, Type: order.Limit, Amount: 2}, err: order.ErrPriceMustBeSetIfLimitOrder},
		{name: "a stop with a negative price", s: order.Submit{Side: order.Sell, Type: order.Stop, Price: -1, TriggerPrice: 2, Amount: 3}, err: order.ErrPriceMustBeSetIfLimitOrder},
		{name: "a take profit with a negative price", s: order.Submit{Side: order.Sell, Type: order.TakeProfit, Price: -1, TriggerPrice: 2, Amount: 3}, err: order.ErrPriceMustBeSetIfLimitOrder},
		{name: "untriggered stop", s: order.Submit{Side: order.Buy, Type: order.StopMarket, Amount: 2}, err: errTriggerPriceRequired},
		{name: "no amount", s: order.Submit{Side: order.Buy, Type: order.Limit, Price: 1}, err: order.ErrAmountIsInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := newSpotOrderValues(&tc.s)
			require.ErrorIsf(t, err, tc.err, "newSpotOrderValues must return the expected error for %s", tc.name)
			assert.Equalf(t, tc.exp, got, "newSpotOrderValues should work out the values of %s", tc.name)
		})
	}
}

func TestCheckUntimedSpotTimeInForce(t *testing.T) {
	t.Parallel()
	assert.NoError(t, checkUntimedSpotTimeInForce(OrderTypeLimit, order.FillOrKill), "a timed type should take any time in force")
	assert.NoError(t, checkUntimedSpotTimeInForce(OrderTypeLimitMaker, order.PostOnly), "a LIMIT_MAKER order should take post only")
	assert.NoError(t, checkUntimedSpotTimeInForce(OrderTypeMarket, order.ImmediateOrCancel), "a MARKET order should take IOC")
	assert.ErrorIs(t, checkUntimedSpotTimeInForce(OrderTypeStopLoss, order.ImmediateOrCancel), order.ErrUnsupportedTimeInForce, "a STOP_LOSS order should refuse IOC")
}

// The order types Binance.US places, by how a stop direction applies to them, some it does not place, and each side
// family's aliases, alone and combined
var (
	untriggeredOrderTypes = []order.Type{order.Limit, order.LimitMaker, order.Market}
	stopLossOrderTypes    = []order.Type{order.Stop, order.StopLimit, order.StopMarket, order.OCO}
	takeProfitOrderTypes  = []order.Type{order.TakeProfit, order.TakeProfitLimit, order.TakeProfitMarket}
	unplacedOrderTypes    = []order.Type{order.TrailingStop, order.TrailingStopLimit, order.ConditionalStop, order.Trigger, order.Bracket}
	longSides             = []order.Side{order.Buy, order.Bid, order.Long, order.Buy | order.Bid, order.Bid | order.Long, order.Buy | order.Bid | order.Long}
	shortSides            = []order.Side{order.Sell, order.Ask, order.Short, order.Sell | order.Ask, order.Ask | order.Short, order.Sell | order.Ask | order.Short}
)

func TestCheckSpotSubmitOptions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		modify func(*order.Submit)
		err    error
		option string
	}{
		{name: "limit order", modify: func(*order.Submit) {}},
		{name: "cash", modify: func(s *order.Submit) { s.MarginType = margin.NoMargin }},
		{name: "market order with a quote amount alone", modify: func(s *order.Submit) { s.Type, s.Price, s.Amount, s.QuoteAmount = order.Market, 0, 0, 100 }},
		{name: "NaN base amount alone", modify: func(s *order.Submit) { s.Amount = math.NaN() }},
		{name: "stop limit on the last price", modify: func(s *order.Submit) {
			s.Type, s.TriggerPrice, s.TriggerPriceType = order.StopLimit, 69000, order.LastPrice
		}},
		{name: "OCO order list with an enabled stop limit price", modify: func(s *order.Submit) {
			s.Type, s.Side, s.Price, s.TriggerPrice = order.OCO, order.Sell, 80000, 69000
			s.RiskManagementModes.StopLoss.Enabled, s.RiskManagementModes.StopLoss.LimitPrice = true, 68000
		}},
		{name: "isolated margin", modify: func(s *order.Submit) { s.MarginType = margin.Isolated }, err: margin.ErrMarginTypeUnsupported, option: "isolated"},
		{name: "base and quote amount", modify: func(s *order.Submit) { s.QuoteAmount = 100 }, err: errQuoteAmountWithAmount},
		{name: "market order with a base and quote amount", modify: func(s *order.Submit) { s.Type, s.Price, s.QuoteAmount = order.Market, 0, 100 }, err: errQuoteAmountWithAmount},
		{name: "base amount and a NaN quote amount", modify: func(s *order.Submit) { s.QuoteAmount = math.NaN() }, err: errQuoteAmountWithAmount},
		{name: "NaN base amount and a quote amount", modify: func(s *order.Submit) { s.Amount, s.QuoteAmount = math.NaN(), 100 }, err: errQuoteAmountWithAmount},
		{name: "reduce only", modify: func(s *order.Submit) { s.ReduceOnly = true }, err: errOrderOptionUnsupported, option: "reduce only"},
		{name: "auto borrow", modify: func(s *order.Submit) { s.AutoBorrow = true }, err: errOrderOptionUnsupported, option: "borrowing"},
		{name: "auto repay", modify: func(s *order.Submit) { s.AutoRepay = true }, err: errOrderOptionUnsupported, option: "borrowing"},
		{name: "end time", modify: func(s *order.Submit) { s.EndTime = time.Now().Add(time.Hour) }, err: errOrderOptionUnsupported, option: "an end time"},
		{name: "mark price trigger", modify: func(s *order.Submit) {
			s.Type, s.TriggerPrice, s.TriggerPriceType = order.StopLimit, 69000, order.MarkPrice
		}, err: errOrderOptionUnsupported, option: "trigger price type"},
		{name: "tracking mode", modify: func(s *order.Submit) { s.TrackingMode = order.Percentage }, err: errOrderOptionUnsupported, option: "price tracking"},
		{name: "tracking value", modify: func(s *order.Submit) { s.TrackingValue = 1 }, err: errOrderOptionUnsupported, option: "price tracking"},
		{name: "limit tracking mode", modify: func(s *order.Submit) { s.LimitTrackingMode = order.Distance }, err: errOrderOptionUnsupported, option: "price tracking"},
		{name: "limit tracking value", modify: func(s *order.Submit) { s.LimitTrackingValue = 1 }, err: errOrderOptionUnsupported, option: "price tracking"},
		{name: "slippage tolerance", modify: func(s *order.Submit) { s.SlippageTolerance = 0.01 }, err: errOrderOptionUnsupported, option: "slippage tolerance"},
		{name: "risk management mode", modify: func(s *order.Submit) { s.RiskManagementModes.Mode = "full" }, err: errOrderOptionUnsupported, option: "take profit or stop loss"},
		{name: "take profit", modify: func(s *order.Submit) { s.RiskManagementModes.TakeProfit.Price = 80000 }, err: errOrderOptionUnsupported, option: "take profit or stop loss"},
		{name: "stop loss limit price on a limit order", modify: func(s *order.Submit) { s.RiskManagementModes.StopLoss.LimitPrice = 68000 }, err: errOrderOptionUnsupported, option: "take profit or stop loss"},
		{name: "OCO order list with a stop loss price", modify: func(s *order.Submit) {
			s.Type, s.Side, s.Price, s.TriggerPrice = order.OCO, order.Sell, 80000, 69000
			s.RiskManagementModes.StopLoss.Price = 68000
		}, err: errOrderOptionUnsupported, option: "take profit or stop loss"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := &order.Submit{Exchange: "test", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 70000, Amount: 0.5}
			tc.modify(s)
			err := checkSpotSubmitOptions(s)
			if tc.err == nil {
				assert.NoError(t, err, "checkSpotSubmitOptions should accept what a spot order can carry")
				return
			}
			require.ErrorIs(t, err, tc.err, "checkSpotSubmitOptions must refuse what a spot order cannot carry")
			assert.ErrorContains(t, err, tc.option, "checkSpotSubmitOptions should name what it refuses")
		})
	}

	t.Run("trigger price", func(t *testing.T) {
		t.Parallel()
		for _, orderType := range slices.Concat(untriggeredOrderTypes, stopLossOrderTypes, takeProfitOrderTypes, unplacedOrderTypes) {
			for _, triggerPrice := range []float64{-1, -0.5, 0, 0.5, 69000} {
				t.Run(orderType.String()+" "+strconv.FormatFloat(triggerPrice, 'f', -1, 64), func(t *testing.T) {
					t.Parallel()
					err := checkSpotSubmitOptions(&order.Submit{Type: orderType, Side: order.Buy, TriggerPrice: triggerPrice})
					if triggerPrice != 0 && slices.Contains(untriggeredOrderTypes, orderType) {
						require.ErrorIs(t, err, errOrderOptionUnsupported, "checkSpotSubmitOptions must refuse a trigger price on a type placed without one")
						assert.ErrorContains(t, err, "a trigger price", "checkSpotSubmitOptions should name the trigger price it refuses")
						return
					}
					assert.NoError(t, err, "checkSpotSubmitOptions should leave a trigger price to the types that take one, and an unsupported type to its own refusal")
				})
			}
		}
	})

	t.Run("rising trigger", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			types []order.Type
			rises []order.Side
		}{
			{types: stopLossOrderTypes, rises: longSides},
			{types: takeProfitOrderTypes, rises: shortSides},
			{types: untriggeredOrderTypes},
		} {
			for _, orderType := range tc.types {
				for _, side := range slices.Concat(longSides, shortSides) {
					t.Run(orderType.String()+" side "+strconv.FormatUint(uint64(side), 10), func(t *testing.T) {
						t.Parallel()
						err := checkSpotSubmitOptions(&order.Submit{Type: orderType, Side: side, StopDirection: order.StopUp})
						if slices.Contains(tc.rises, side) {
							assert.NoError(t, err, "checkSpotSubmitOptions should take a rising trigger where Binance.US triggers as the price rises")
							return
						}
						require.ErrorIs(t, err, errOrderOptionUnsupported, "checkSpotSubmitOptions must refuse a rising trigger where Binance.US triggers as the price falls, or not at all")
						assert.ErrorContains(t, err, "a trigger on a rising price", "checkSpotSubmitOptions should name the rising trigger it refuses")
					})
				}
			}
		}
		for _, orderType := range unplacedOrderTypes {
			for _, side := range slices.Concat(longSides, shortSides) {
				t.Run("unplaced "+orderType.String()+" side "+strconv.FormatUint(uint64(side), 10), func(t *testing.T) {
					t.Parallel()
					assert.NoError(t, checkSpotSubmitOptions(&order.Submit{Type: orderType, Side: side, StopDirection: order.StopUp}), "checkSpotSubmitOptions should leave a type Binance.US does not place to its own refusal")
				})
			}
		}
	})
}

func TestRisingTriggerUnsupported(t *testing.T) {
	t.Parallel()
	neither := []order.Side{order.UnknownSide, order.Buy | order.Sell}
	for _, tc := range []struct {
		orderTypes  []order.Type
		unsupported []order.Side
	}{
		{orderTypes: stopLossOrderTypes, unsupported: slices.Concat(shortSides, neither)},
		{orderTypes: takeProfitOrderTypes, unsupported: slices.Concat(longSides, neither)},
		{orderTypes: untriggeredOrderTypes, unsupported: slices.Concat(longSides, shortSides, neither)},
		{orderTypes: unplacedOrderTypes},
	} {
		for _, orderType := range tc.orderTypes {
			for _, side := range slices.Concat(longSides, shortSides, neither) {
				t.Run(orderType.String()+" side "+strconv.FormatUint(uint64(side), 10), func(t *testing.T) {
					t.Parallel()
					assert.Equal(t, slices.Contains(tc.unsupported, side), risingTriggerUnsupported(&order.Submit{Type: orderType, Side: side}), "risingTriggerUnsupported should report whether the order cannot trigger as the price rises")
				})
			}
		}
	}
}

func TestSubmitOrder(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		skipUnlessLive(t, true, canManipulateRealOrders)
		require.NoError(t, e.UpdateOrderExecutionLimits(t.Context(), asset.Spot), "UpdateOrderExecutionLimits must not error")
		l, err := e.GetOrderExecutionLimits(asset.Spot, spotTradablePair)
		require.NoError(t, err, "GetOrderExecutionLimits must not error")
		tick, err := e.UpdateTicker(t.Context(), spotTradablePair, asset.Spot)
		require.NoError(t, err, "UpdateTicker must not error")
		// A post only buy at half the last price rests on the book until it is cancelled
		price := l.FloorPriceToStepIncrement(tick.Last / 2)
		require.Positive(t, price, "the order's price must be positive")
		amount := l.FloorAmountToStepIncrement(max(l.MinimumBaseAmount, l.MinNotional/price) * 2)
		resp, err := e.SubmitOrder(t.Context(), &order.Submit{
			Exchange:    e.Name,
			Pair:        spotTradablePair,
			AssetType:   asset.Spot,
			Side:        order.Buy,
			Type:        order.Limit,
			TimeInForce: order.PostOnly,
			Price:       price,
			Amount:      amount,
		})
		require.NoError(t, err, "SubmitOrder must not error")
		t.Cleanup(func() {
			ctx := context.WithoutCancel(t.Context())
			require.NoError(t, e.CancelOrder(ctx, &order.Cancel{OrderID: resp.OrderID, Pair: spotTradablePair, AssetType: asset.Spot}), "CancelOrder must cancel the live order")
			detail, err := e.GetOrderInfo(ctx, resp.OrderID, spotTradablePair, asset.Spot)
			require.NoError(t, err, "GetOrderInfo must not error")
			assert.Equal(t, order.Cancelled, detail.Status, "the live order should read back cancelled")
		})
		assert.Equal(t, order.New, resp.Status, "SubmitOrder should report the resting order as new")
	})

	placed := `{"symbol":"BTCUSDT","orderId":28,"clientOrderId":"gct-1","transactTime":1794466395184,"price":"70000","origQty":"0.5","executedQty":"0","cummulativeQuoteQty":"0","status":"NEW","timeInForce":"GTC","type":"LIMIT_MAKER","side":"BUY"}`
	ex := routedTestExchange(t, map[string]http.HandlerFunc{"POST /api/v3/order": reply(t, url.Values{
		"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT_MAKER"}, "price": {"70000"}, "quantity": {"0.5"},
		"newClientOrderId": {"gct-1"}, "newOrderRespType": {"FULL"},
	}, placed)})
	resp, err := ex.SubmitOrder(t.Context(), &order.Submit{
		Exchange: ex.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit,
		TimeInForce: order.PostOnly, Price: 70000, Amount: 0.5, ClientOrderID: "gct-1",
	})
	require.NoError(t, err, "SubmitOrder must not error")
	assert.Equal(t, "28", resp.OrderID, "SubmitOrder should return the order ID")
	assert.Equal(t, ex.Name, resp.Exchange, "SubmitOrder should report the exchange")
	assert.True(t, resp.Pair.Equal(currency.NewBTCUSDT()), "SubmitOrder should report the pair")
	assert.Equal(t, asset.Spot, resp.AssetType, "SubmitOrder should report the asset")
	assert.Equal(t, order.Buy, resp.Side, "SubmitOrder should report the side")
	assert.Equal(t, order.LimitMaker, resp.Type, "SubmitOrder should report the type placed")
	assert.Equal(t, order.PostOnly, resp.TimeInForce, "SubmitOrder should report a LIMIT_MAKER order as post only")
	assert.Equal(t, order.New, resp.Status, "SubmitOrder should report the order's status")

	_, err = ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Futures, Side: order.Buy, Type: order.Market, Amount: 1})
	assert.ErrorIs(t, err, asset.ErrNotSupported, "SubmitOrder should reject an asset other than spot")
	_, err = ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Market, Amount: 1, Leverage: 2})
	assert.ErrorIs(t, err, order.ErrSubmitLeverageNotSupported, "SubmitOrder should reject leverage")
	_, err = ex.SubmitOrder(t.Context(), nil)
	assert.ErrorIs(t, err, order.ErrSubmissionIsNil, "SubmitOrder should reject a nil submission")

	list := `{"orderListId":9,"contingencyType":"OCO","listOrderStatus":"EXECUTING","symbol":"BTCUSDT"}`
	for _, tc := range []struct {
		name          string
		orderType     order.Type
		timeInForce   order.TimeInForce
		overWebsocket bool
	}{
		{name: "an order", orderType: order.Limit},
		{name: "an order over the WebSocket API", orderType: order.Limit, overWebsocket: true},
		{name: "a post only order", orderType: order.Limit, timeInForce: order.PostOnly},
		{name: "an OCO order list", orderType: order.OCO},
		{name: "an OCO order list over the WebSocket API", orderType: order.OCO, overWebsocket: true},
	} {
		t.Run(tc.name+" is reported under the exchange's own name when the submission spells it in another case", func(t *testing.T) {
			t.Parallel()
			var ex *Exchange
			if tc.overWebsocket {
				ex = routedTestExchange(t, nil)
				connectWebsocketAPI(t, ex, map[string]string{"order.place": placed, "orderList.place": list})
			} else {
				ex = routedTestExchange(t, map[string]http.HandlerFunc{"POST /api/v3/order": reply(t, nil, placed), "POST /api/v3/order/oco": reply(t, nil, list)})
			}
			s := &order.Submit{Exchange: strings.ToUpper(ex.Name), Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell, Type: tc.orderType, TimeInForce: tc.timeInForce, Price: 80000, Amount: 0.5}
			if tc.orderType == order.OCO {
				s.TriggerPrice = 70000
			}
			resp, err := ex.SubmitOrder(t.Context(), s)
			require.NoError(t, err, "SubmitOrder must not error")
			assert.Equal(t, ex.Name, resp.Exchange, "SubmitOrder should report the exchange's own name")
			assert.Equal(t, strings.ToUpper(ex.Name), s.Exchange, "SubmitOrder should leave the submission's exchange name as it was given")
		})
	}

	limit := func(name string) order.Submit {
		return order.Submit{Exchange: name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 70000, Amount: 0.5}
	}
	riskFields := []struct {
		name string
		set  func(*order.RiskManagement)
	}{
		{name: "enabled", set: func(r *order.RiskManagement) { r.Enabled = true }},
		{name: "trigger price type", set: func(r *order.RiskManagement) { r.TriggerPriceType = order.MarkPrice }},
		{name: "price", set: func(r *order.RiskManagement) { r.Price = 60000 }},
		{name: "limit price", set: func(r *order.RiskManagement) { r.LimitPrice = 59000 }},
		{name: "order type", set: func(r *order.RiskManagement) { r.OrderType = order.Limit }},
	}
	riskModes := []struct {
		name string
		mode func(*order.RiskManagementModes) *order.RiskManagement
	}{
		{name: "take profit", mode: func(r *order.RiskManagementModes) *order.RiskManagement { return &r.TakeProfit }},
		{name: "stop loss", mode: func(r *order.RiskManagementModes) *order.RiskManagement { return &r.StopLoss }},
		{name: "stop entry", mode: func(r *order.RiskManagementModes) *order.RiskManagement { return &r.StopEntry }},
	}

	t.Run("an option a spot order cannot carry is refused", func(t *testing.T) {
		t.Parallel()
		refusing := routedTestExchange(t, nil)
		type refusal struct {
			name   string
			modify func(*order.Submit)
			err    error
		}
		refusals := []refusal{
			{name: "isolated margin", modify: func(s *order.Submit) { s.MarginType = margin.Isolated }, err: margin.ErrMarginTypeUnsupported},
			{name: "cross margin", modify: func(s *order.Submit) { s.MarginType = margin.Multi }, err: margin.ErrMarginTypeUnsupported},
			{name: "spot isolated margin", modify: func(s *order.Submit) { s.MarginType = margin.SpotIsolated }, err: margin.ErrMarginTypeUnsupported},
			{name: "unknown margin", modify: func(s *order.Submit) { s.MarginType = margin.Unknown }, err: margin.ErrMarginTypeUnsupported},
			{name: "market order with a base and a quote amount", modify: func(s *order.Submit) { s.Type, s.Price, s.QuoteAmount = order.Market, 0, 100 }, err: errQuoteAmountWithAmount},
			{name: "limit order with a base and a quote amount", modify: func(s *order.Submit) { s.QuoteAmount = 100 }, err: errQuoteAmountWithAmount},
			{name: "reduce only", modify: func(s *order.Submit) { s.ReduceOnly = true }, err: errOrderOptionUnsupported},
			{name: "auto borrow", modify: func(s *order.Submit) { s.AutoBorrow = true }, err: errOrderOptionUnsupported},
			{name: "auto repay", modify: func(s *order.Submit) { s.AutoRepay = true }, err: errOrderOptionUnsupported},
			{name: "end time", modify: func(s *order.Submit) { s.EndTime = time.Now().Add(time.Hour) }, err: errOrderOptionUnsupported},
			{name: "index price trigger", modify: func(s *order.Submit) {
				s.Type, s.TriggerPrice, s.TriggerPriceType = order.StopLimit, 69000, order.IndexPrice
			}, err: errOrderOptionUnsupported},
			{name: "mark price trigger", modify: func(s *order.Submit) {
				s.Type, s.TriggerPrice, s.TriggerPriceType = order.StopLimit, 69000, order.MarkPrice
			}, err: errOrderOptionUnsupported},
			{name: "unknown price trigger", modify: func(s *order.Submit) {
				s.Type, s.TriggerPrice, s.TriggerPriceType = order.StopLimit, 69000, order.UnknownPriceType
			}, err: errOrderOptionUnsupported},
			{name: "tracking mode", modify: func(s *order.Submit) { s.TrackingMode = order.Percentage }, err: errOrderOptionUnsupported},
			{name: "tracking value", modify: func(s *order.Submit) { s.TrackingValue = 1 }, err: errOrderOptionUnsupported},
			{name: "limit tracking mode", modify: func(s *order.Submit) { s.LimitTrackingMode = order.Distance }, err: errOrderOptionUnsupported},
			{name: "limit tracking value", modify: func(s *order.Submit) { s.LimitTrackingValue = 1 }, err: errOrderOptionUnsupported},
			{name: "slippage tolerance", modify: func(s *order.Submit) { s.SlippageTolerance = 0.01 }, err: errOrderOptionUnsupported},
			{name: "trigger price on a limit order", modify: func(s *order.Submit) { s.TriggerPrice = 69000 }, err: errOrderOptionUnsupported},
			{name: "trigger price on a market order", modify: func(s *order.Submit) { s.Type, s.Price, s.TriggerPrice = order.Market, 0, 69000 }, err: errOrderOptionUnsupported},
			{name: "rising trigger on a stop loss sell", modify: func(s *order.Submit) {
				s.Type, s.Side, s.TriggerPrice, s.StopDirection = order.StopLimit, order.Sell, 69000, order.StopUp
			}, err: errOrderOptionUnsupported},
			{name: "rising trigger on an OCO order list sell", modify: func(s *order.Submit) {
				s.Type, s.Side, s.Price, s.TriggerPrice, s.StopDirection = order.OCO, order.Sell, 80000, 69000, order.StopUp
			}, err: errOrderOptionUnsupported},
			{name: "unsupported type with a rising trigger", modify: func(s *order.Submit) {
				s.Type, s.TriggerPrice, s.StopDirection = order.TrailingStop, 69000, order.StopUp
			}, err: order.ErrUnsupportedOrderType},
			{name: "a stop with a negative price", modify: func(s *order.Submit) {
				s.Type, s.Side, s.Price, s.TriggerPrice = order.Stop, order.Sell, -69000, 69500
			}, err: order.ErrPriceMustBeSetIfLimitOrder},
			{name: "a take profit with a negative price", modify: func(s *order.Submit) {
				s.Type, s.Side, s.Price, s.TriggerPrice = order.TakeProfit, order.Sell, -80000, 80500
			}, err: order.ErrPriceMustBeSetIfLimitOrder},
			{name: "OCO order list with a negative stop limit price", modify: func(s *order.Submit) {
				s.Type, s.Side, s.Price, s.TriggerPrice = order.OCO, order.Sell, 80000, 69000
				s.RiskManagementModes.StopLoss.Enabled, s.RiskManagementModes.StopLoss.LimitPrice = true, -1
			}, err: errNegativeStopLimitPrice},
			{name: "risk management mode", modify: func(s *order.Submit) { s.RiskManagementModes.Mode = "full" }, err: errOrderOptionUnsupported},
		}
		for _, m := range riskModes {
			for _, f := range riskFields {
				refusals = append(refusals, refusal{name: m.name + " " + f.name, modify: func(s *order.Submit) { f.set(m.mode(&s.RiskManagementModes)) }, err: errOrderOptionUnsupported})
				if m.name == "stop loss" && (f.name == "enabled" || f.name == "limit price") {
					continue
				}
				refusals = append(refusals, refusal{name: "OCO order list with a " + m.name + " " + f.name, modify: func(s *order.Submit) {
					s.Type, s.TriggerPrice = order.OCO, 69000
					f.set(m.mode(&s.RiskManagementModes))
				}, err: errOrderOptionUnsupported})
			}
		}
		for _, tc := range refusals {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				s := limit(refusing.Name)
				tc.modify(&s)
				_, err := refusing.SubmitOrder(t.Context(), &s)
				assert.ErrorIs(t, err, tc.err, "SubmitOrder should refuse an option it cannot send")
			})
		}
	})

	t.Run("options a spot order can carry are placed", func(t *testing.T) {
		t.Parallel()
		placing := routedTestExchange(t, map[string]http.HandlerFunc{
			"POST /api/v3/order": reply(t, nil, placed),
			"POST /api/v3/order/oco": func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "68000", r.URL.Query().Get("stopLimitPrice"), "SubmitOrder should send an OCO order list's stop limit price")
				writeResponse(t, w, `{"orderListId":7,"contingencyType":"OCO","listStatusType":"EXEC_STARTED","listOrderStatus":"EXECUTING","listClientOrderId":"gct-2","transactionTime":1794466395184,"symbol":"BTCUSDT"}`)
			},
		})
		for _, tc := range []struct {
			name   string
			modify func(*order.Submit)
		}{
			{name: "no margin type", modify: func(*order.Submit) {}},
			{name: "cash", modify: func(s *order.Submit) { s.MarginType = margin.NoMargin }},
			{name: "stop limit on the last price", modify: func(s *order.Submit) {
				s.Type, s.TriggerPrice, s.TriggerPriceType = order.StopLimit, 69000, order.LastPrice
			}},
			{name: "market order with a quote amount", modify: func(s *order.Submit) { s.Type, s.Price, s.Amount, s.QuoteAmount = order.Market, 0, 0, 100 }},
			{name: "OCO order list with a stop limit price", modify: func(s *order.Submit) {
				s.Type, s.Side, s.Price, s.TriggerPrice, s.RiskManagementModes.StopLoss.LimitPrice = order.OCO, order.Sell, 80000, 69000, 68000
			}},
			{name: "OCO order list with an enabled stop limit price", modify: func(s *order.Submit) {
				s.Type, s.Side, s.Price, s.TriggerPrice = order.OCO, order.Sell, 80000, 69000
				s.RiskManagementModes.StopLoss.Enabled, s.RiskManagementModes.StopLoss.LimitPrice = true, 68000
			}},
			{name: "rising trigger on a stop loss buy", modify: func(s *order.Submit) {
				s.Type, s.TriggerPrice, s.StopDirection = order.StopLimit, 71000, order.StopUp
			}},
			{name: "rising trigger on an OCO order list buy", modify: func(s *order.Submit) {
				s.Type, s.Price, s.TriggerPrice, s.StopDirection = order.OCO, 60000, 75000, order.StopUp
				s.RiskManagementModes.StopLoss.LimitPrice = 68000
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				s := limit(placing.Name)
				tc.modify(&s)
				_, err := placing.SubmitOrder(t.Context(), &s)
				assert.NoError(t, err, "SubmitOrder should place the order")
			})
		}
	})
}

func TestSubmitSpotOrder(t *testing.T) {
	t.Parallel()
	ex := routedTestExchange(t, map[string]http.HandlerFunc{"POST /api/v3/order": reply(t, url.Values{
		"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"MARKET"}, "quoteOrderQty": {"25"}, "newOrderRespType": {"FULL"},
	}, `{"orderId":29,"transactTime":1794466395184,"origQty":"0","executedQty":"0.0003","cummulativeQuoteQty":"25","status":"FILLED"}`)})
	resp, err := ex.submitSpotOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell, Type: order.Market, QuoteAmount: 25})
	require.NoError(t, err, "submitSpotOrder must not error")
	assert.Equal(t, order.Filled, resp.Status, "a quote sized market order should keep Binance.US's status")
	t.Run("a quote sized market order expired after a partial fill is left to a later query", func(t *testing.T) {
		t.Parallel()
		expiring := routedTestExchange(t, map[string]http.HandlerFunc{"POST /api/v3/order": reply(t, nil, `{"orderId":32,"transactTime":1794466395184,"origQty":"0.0005","executedQty":"0.0003","cummulativeQuoteQty":"25","status":"EXPIRED"}`)})
		resp, err := expiring.submitSpotOrder(t.Context(), &order.Submit{Exchange: expiring.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell, Type: order.Market, QuoteAmount: 40})
		require.NoError(t, err, "submitSpotOrder must not error")
		assert.Equal(t, order.New, resp.Status, "a quote sized market order finished after a partial execution should be reported New for the order manager to settle")
		assert.Equal(t, 0.0005, resp.Amount, "a quote sized market order should report the quantity Binance.US worked out, not what it filled")
		assert.Equal(t, 40.0, resp.QuoteAmount, "a quote sized market order should report the quote amount it was placed for, not what it spent")
		assert.Equal(t, 0.0002, resp.RemainingAmount, "a quote sized market order should report the quantity Binance.US left unfilled")
	})
	_, err = ex.submitSpotOrder(t.Context(), &order.Submit{Side: order.Sell, Type: order.Market})
	assert.ErrorIs(t, err, order.ErrAmountIsInvalid, "submitSpotOrder should reject an order without an amount")
}

func TestSpotSubmitResponse(t *testing.T) {
	t.Parallel()
	ex := &Exchange{Name: "test"}
	s := &order.Submit{Exchange: "test", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 70000, Amount: 1}
	resp, err := ex.spotSubmitResponse(s, &NewOrderResponse{
		OrderID: 30, ClientOrderID: "c", TransactTime: types.Time(time.UnixMilli(1794466395184)), OriginalQuantity: 1,
		ExecutedQuantity: 0.4, CumulativeQuoteQuantity: 28000, Status: "EXPIRED",
		Fills: []OrderFill{
			{Price: 70000, Quantity: 0.3, Commission: 0.0003, CommissionAsset: currency.BTC, TradeID: 77},
			{Price: 70000, Quantity: 0.1, Commission: 0.0001, CommissionAsset: currency.BTC, TradeID: 78},
		},
	})
	require.NoError(t, err, "spotSubmitResponse must not error")
	assert.Equal(t, order.New, resp.Status, "an order finished after a partial execution should be reported New for the order manager to settle")
	assert.Equal(t, "c", resp.ClientOrderID, "spotSubmitResponse should report the client order ID Binance.US gave the order")
	assert.Equal(t, time.UnixMilli(1794466395184), resp.LastUpdated, "spotSubmitResponse should report the placement as the order's last update")
	assert.Equal(t, 0.6, resp.RemainingAmount, "spotSubmitResponse should report the remaining amount")
	assert.Equal(t, 28000.0, resp.Cost, "spotSubmitResponse should report the cost")
	assert.Equal(t, 70000.0, resp.AverageExecutedPrice, "spotSubmitResponse should report the average price")
	exp := []order.TradeHistory{
		{Price: 70000, Amount: 0.3, Fee: 0.0003, Exchange: "test", TID: "77", Type: order.Limit, Side: order.Buy, Timestamp: time.UnixMilli(1794466395184), FeeAsset: "BTC", Total: 21000},
		{Price: 70000, Amount: 0.1, Fee: 0.0001, Exchange: "test", TID: "78", Type: order.Limit, Side: order.Buy, Timestamp: time.UnixMilli(1794466395184), FeeAsset: "BTC", Total: 7000},
	}
	assert.Equal(t, exp, resp.Trades, "spotSubmitResponse should report each fill with its trade ID")
	d := &order.Detail{Exchange: "test", OrderID: resp.OrderID, Trades: resp.Trades}
	cp := d.Copy()
	require.NoError(t, d.UpdateOrderFromDetail(&cp), "UpdateOrderFromDetail must not error")
	assert.Equal(t, exp, d.Trades, "fills should stay distinct when the order is merged with a copy of itself")

	resp, err = ex.spotSubmitResponse(s, &NewOrderResponse{OrderID: 31, Status: "UNKNOWN"})
	require.NoError(t, err, "spotSubmitResponse must not error for an unknown status")
	assert.Equal(t, order.UnknownStatus, resp.Status, "an unknown status should be left unset")
	assert.Equal(t, 1.0, resp.Amount, "spotSubmitResponse should keep the amount an order was placed for when the reply has no quantity")

	t.Run("a market order's fills report their own prices, fee assets and the order's totals", func(t *testing.T) {
		t.Parallel()
		buy := &order.Submit{Exchange: "test", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Market, Amount: 1.1}
		resp, err := ex.spotSubmitResponse(buy, &NewOrderResponse{
			OrderID: 32, TransactTime: types.Time(time.UnixMilli(1794466395184)), OriginalQuantity: 1.1,
			ExecutedQuantity: 0.5, CumulativeQuoteQuantity: 33300, Status: "EXPIRED",
			Fills: []OrderFill{
				{Price: 66500, Quantity: 0.25, Commission: 0.0001, CommissionAsset: currency.BNB, TradeID: 79},
				{Price: 66700, Quantity: 0.25, Commission: 0.0001, CommissionAsset: currency.BNB, TradeID: 80},
			},
		})
		require.NoError(t, err, "spotSubmitResponse must not error")
		assert.Equal(t, 66600.0, resp.AverageExecutedPrice, "spotSubmitResponse should report the average price the order executed at")
		assert.Equal(t, 33300.0, resp.Cost, "spotSubmitResponse should report the quote amount the fills cost")
		assert.Equal(t, 0.6, resp.RemainingAmount, "spotSubmitResponse should report the quantity left to fill")
		assert.Equal(t, []order.TradeHistory{
			{Price: 66500, Amount: 0.25, Fee: 0.0001, Exchange: "test", TID: "79", Type: order.Market, Side: order.Buy, Timestamp: time.UnixMilli(1794466395184), FeeAsset: "BNB", Total: 16625},
			{Price: 66700, Amount: 0.25, Fee: 0.0001, Exchange: "test", TID: "80", Type: order.Market, Side: order.Buy, Timestamp: time.UnixMilli(1794466395184), FeeAsset: "BNB", Total: 16675},
		}, resp.Trades, "spotSubmitResponse should report each fill at its own price, with the asset its fee was taken in")
	})

	t.Run("fills whose float products miss their exact quote totals", func(t *testing.T) {
		t.Parallel()
		sell := &order.Submit{Exchange: "test", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell, Type: order.Market, Amount: 0.00426}
		resp, err := ex.spotSubmitResponse(sell, &NewOrderResponse{
			OrderID: 33, TransactTime: types.Time(time.UnixMilli(1794466395184)), OriginalQuantity: 0.00426,
			ExecutedQuantity: 0.00426, CumulativeQuoteQuantity: 283.2946158, Status: "FILLED",
			Fills: []OrderFill{
				{Price: 66512.37, Quantity: 0.00037, Commission: 0.02460958, CommissionAsset: currency.USDT, TradeID: 81},
				{Price: 66500.01, Quantity: 0.00389, Commission: 0.25868504, CommissionAsset: currency.USDT, TradeID: 82},
			},
		})
		require.NoError(t, err, "spotSubmitResponse must not error")
		require.Len(t, resp.Trades, 2, "spotSubmitResponse must report both fills")
		assert.Equal(t, 24.6095769, resp.Trades[0].Total, "spotSubmitResponse should report a fill's quote total as its price times its quantity, exactly")
		assert.Equal(t, 258.6850389, resp.Trades[1].Total, "spotSubmitResponse should report a fill's quote total as its price times its quantity, exactly")
	})

	t.Run("a fill whose quote total runs to the quote's eighth decimal place", func(t *testing.T) {
		t.Parallel()
		buy := &order.Submit{Exchange: "test", Pair: currency.NewPair(currency.SHIB, currency.USDT), AssetType: asset.Spot, Side: order.Buy, Type: order.Market, Amount: 123457}
		resp, err := ex.spotSubmitResponse(buy, &NewOrderResponse{
			OrderID: 34, TransactTime: types.Time(time.UnixMilli(1794466395184)), OriginalQuantity: 123457,
			ExecutedQuantity: 123457, CumulativeQuoteQuantity: 2.90247407, Status: "FILLED",
			Fills: []OrderFill{{Price: 0.00002351, Quantity: 123457, Commission: 123.457, CommissionAsset: currency.SHIB, TradeID: 83}},
		})
		require.NoError(t, err, "spotSubmitResponse must not error")
		require.Len(t, resp.Trades, 1, "spotSubmitResponse must report the fill")
		assert.Equal(t, 2.90247407, resp.Trades[0].Total, "spotSubmitResponse should report a fill's quote total to the quote's eighth decimal place")
	})

	t.Run("a fill whose quote total runs past the quote's eighth decimal place", func(t *testing.T) {
		t.Parallel()
		buy := &order.Submit{Exchange: "test", Pair: currency.NewPair(currency.ETH, currency.BTC), AssetType: asset.Spot, Side: order.Buy, Type: order.Market, Amount: 0.0085}
		resp, err := ex.spotSubmitResponse(buy, &NewOrderResponse{
			OrderID: 35, TransactTime: types.Time(time.UnixMilli(1794466395184)), OriginalQuantity: 0.0085,
			ExecutedQuantity: 0.0085, CumulativeQuoteQuantity: 0.00025253, Status: "FILLED",
			Fills: []OrderFill{{Price: 0.02971, Quantity: 0.0085, Commission: 0.0000085, CommissionAsset: currency.ETH, TradeID: 84}},
		})
		require.NoError(t, err, "spotSubmitResponse must not error")
		require.Len(t, resp.Trades, 1, "spotSubmitResponse must report the fill")
		assert.Equal(t, 0.00025253, resp.Trades[0].Total, "spotSubmitResponse should report a fill's quote total truncated to the quote's eighth decimal place")
		assert.Equal(t, resp.Cost, resp.Trades[0].Total, "spotSubmitResponse should report a lone fill's quote total as the order's cost")
	})

	t.Run("fills whose quote totals Binance.US truncates one by one", func(t *testing.T) {
		t.Parallel()
		sell := &order.Submit{Exchange: "test", Pair: currency.NewPair(currency.ETH, currency.BTC), AssetType: asset.Spot, Side: order.Sell, Type: order.Market, Amount: 0.0352}
		resp, err := ex.spotSubmitResponse(sell, &NewOrderResponse{
			OrderID: 36, TransactTime: types.Time(time.UnixMilli(1793911868242)), OriginalQuantity: 0.0352,
			ExecutedQuantity: 0.0352, CumulativeQuoteQuantity: 0.00104088, Status: "FILLED",
			Fills: []OrderFill{
				{Price: 0.02959, Quantity: 0.0014, Commission: 0.00000004, CommissionAsset: currency.BTC, TradeID: 5804413},
				{Price: 0.02957, Quantity: 0.0338, Commission: 0.00000099, CommissionAsset: currency.BTC, TradeID: 5804414},
			},
		})
		require.NoError(t, err, "spotSubmitResponse must not error")
		require.Len(t, resp.Trades, 2, "spotSubmitResponse must report both fills")
		assert.Equal(t, []float64{0.00004142, 0.00099946}, []float64{resp.Trades[0].Total, resp.Trades[1].Total}, "spotSubmitResponse should truncate each fill's quote total on its own, as Binance.US reports each trade's")
	})

	t.Run("placements at each status they report, most with part of their quantity prevented by a DECREMENT or TRANSFER match", func(t *testing.T) {
		t.Parallel()
		sell := &order.Submit{Exchange: "test", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell, Type: order.Limit, Price: 66000.01, Amount: 0.006}
		for _, tc := range []struct {
			name      string
			submit    *order.Submit
			placed    *NewOrderResponse
			status    order.Status
			remaining float64
		}{
			{
				name: "a limit sell left resting", submit: sell, status: order.New, remaining: 0.004,
				placed: &NewOrderResponse{
					OrderID: 37, TransactTime: types.Time(time.UnixMilli(1794466395184)), Price: 66000.01, OriginalQuantity: 0.006, Status: "NEW",
					SelfTradePreventionMode: SelfTradePreventionModeDecrement, PreventedMatchID: 5, PreventedQuantity: 0.002,
				},
			},
			{
				name: "a limit buy left resting after the symbol's first prevented match", status: order.New, remaining: 0.004,
				submit: &order.Submit{Exchange: "test", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 65999.99, Amount: 0.006},
				placed: &NewOrderResponse{
					OrderID: 42, TransactTime: types.Time(time.UnixMilli(1794466395184)), Price: 65999.99, OriginalQuantity: 0.006, Status: "NEW",
					SelfTradePreventionMode: SelfTradePreventionModeDecrement, PreventedQuantity: 0.002,
				},
			},
			{
				name: "a limit sell partly filled and left resting", submit: sell, status: order.PartiallyFilled, remaining: 0.003,
				placed: &NewOrderResponse{
					OrderID: 39, TransactTime: types.Time(time.UnixMilli(1794466395184)), Price: 66000.01, OriginalQuantity: 0.006, ExecutedQuantity: 0.001,
					CumulativeQuoteQuantity: 66.00001, Status: "PARTIALLY_FILLED", SelfTradePreventionMode: SelfTradePreventionModeTransfer,
					PreventedMatchID: 7, PreventedQuantity: 0.002,
					Fills: []OrderFill{{Price: 66000.01, Quantity: 0.001, Commission: 0.06600001, CommissionAsset: currency.USDT, TradeID: 86}},
				},
			},
			{
				name: "a limit sell filled for the rest of its quantity", submit: sell, status: order.New,
				placed: &NewOrderResponse{
					OrderID: 40, TransactTime: types.Time(time.UnixMilli(1794466395184)), Price: 66000.01, OriginalQuantity: 0.006, ExecutedQuantity: 0.004,
					CumulativeQuoteQuantity: 264.00004, Status: "FILLED", SelfTradePreventionMode: SelfTradePreventionModeDecrement,
					PreventedMatchID: 8, PreventedQuantity: 0.002,
					Fills: []OrderFill{{Price: 66000.01, Quantity: 0.004, Commission: 0.26400004, CommissionAsset: currency.USDT, TradeID: 87}},
				},
			},
			{
				name: "a market buy filled for the rest of its quantity", status: order.New,
				submit: &order.Submit{Exchange: "test", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Market, Amount: 0.006},
				placed: &NewOrderResponse{
					OrderID: 43, TransactTime: types.Time(time.UnixMilli(1794466395184)), OriginalQuantity: 0.006, ExecutedQuantity: 0.004,
					CumulativeQuoteQuantity: 264.00004, Status: "FILLED", Type: OrderTypeMarket, SelfTradePreventionMode: SelfTradePreventionModeDecrement,
					PreventedMatchID: 10, PreventedQuantity: 0.002,
					Fills: []OrderFill{{Price: 66000.01, Quantity: 0.004, Commission: 0.000004, CommissionAsset: currency.BTC, TradeID: 89}},
				},
			},
			{
				name: "an IOC limit buy expired after a partial fill", status: order.New, remaining: 0.002,
				submit: &order.Submit{
					Exchange: "test", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 66000.01, Amount: 0.003,
					TimeInForce: order.ImmediateOrCancel,
				},
				placed: &NewOrderResponse{
					OrderID: 41, TransactTime: types.Time(time.UnixMilli(1794466395184)), Price: 66000.01, OriginalQuantity: 0.003, ExecutedQuantity: 0.001,
					CumulativeQuoteQuantity: 66.00001, Status: "EXPIRED", TimeInForce: TimeInForceImmediateOrCancel,
					SelfTradePreventionMode: SelfTradePreventionModeDecrement, PreventedMatchID: 9, PreventedQuantity: 0.001,
					Fills: []OrderFill{{Price: 66000.01, Quantity: 0.001, Commission: 0.000001, CommissionAsset: currency.BTC, TradeID: 88}},
				},
			},
			{
				name: "a FOK limit buy expired unfilled", status: order.Expired, remaining: 0.006,
				submit: &order.Submit{
					Exchange: "test", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 65950, Amount: 0.006,
					TimeInForce: order.FillOrKill,
				},
				placed: &NewOrderResponse{
					OrderID: 44, TransactTime: types.Time(time.UnixMilli(1794466395184)), Price: 65950, OriginalQuantity: 0.006, Status: "EXPIRED",
					TimeInForce: TimeInForceFillOrKill,
				},
			},
			{
				name: "an untriggered stop loss limit sell", status: order.New, remaining: 0.006,
				submit: &order.Submit{
					Exchange: "test", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell, Type: order.StopLimit, Price: 64000.01,
					TriggerPrice: 64100.01, Amount: 0.006,
				},
				placed: &NewOrderResponse{
					OrderID: 45, TransactTime: types.Time(time.UnixMilli(1794466395184)), Price: 64000.01, OriginalQuantity: 0.006, Status: "NEW",
					Type: OrderTypeStopLossLimit, WorkingTime: -1, StopPrice: 64100.01,
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				resp, err := ex.spotSubmitResponse(tc.submit, tc.placed)
				require.NoError(t, err, "spotSubmitResponse must not error")
				assert.Equal(t, tc.status, resp.Status, "spotSubmitResponse should report the order's status, or New for an order finished after a partial execution")
				assert.Equal(t, tc.remaining, resp.RemainingAmount, "spotSubmitResponse should leave the prevented quantity out of the remaining amount only while the order is open or once it is filled")
			})
		}
	})

	t.Run("a market order sized by its quote amount reports the quantity Binance.US gives it", func(t *testing.T) {
		t.Parallel()
		sell := &order.Submit{Exchange: "test", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell, Type: order.Market, QuoteAmount: 40}
		for _, tc := range []struct {
			name              string
			placed            *NewOrderResponse
			status            order.Status
			amount, remaining float64
		}{
			{name: "filled", placed: &NewOrderResponse{OrderID: 46, OriginalQuantity: 0.0005, ExecutedQuantity: 0.0005, CumulativeQuoteQuantity: 40, Status: "FILLED"}, status: order.Filled, amount: 0.0005},
			{name: "expired after a partial fill", placed: &NewOrderResponse{OrderID: 47, OriginalQuantity: 0.0005, ExecutedQuantity: 0.0003, CumulativeQuoteQuantity: 24, Status: "EXPIRED"}, status: order.New, amount: 0.0005, remaining: 0.0002},
			{name: "expired unfilled", placed: &NewOrderResponse{OrderID: 48, OriginalQuantity: 0.0005, Status: "EXPIRED"}, status: order.Expired, amount: 0.0005, remaining: 0.0005},
			{name: "expired without a quantity", placed: &NewOrderResponse{OrderID: 49, Status: "EXPIRED"}, status: order.Expired},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				resp, err := ex.spotSubmitResponse(sell, tc.placed)
				require.NoError(t, err, "spotSubmitResponse must not error")
				assert.Equal(t, tc.amount, resp.Amount, "spotSubmitResponse should report the order's quantity rather than what it filled")
				assert.Equal(t, tc.remaining, resp.RemainingAmount, "spotSubmitResponse should report the quantity left unfilled")
				assert.Equal(t, 40.0, resp.QuoteAmount, "spotSubmitResponse should report the quote amount the order was placed for")
				assert.Equal(t, tc.status, resp.Status, "spotSubmitResponse should report the order's status, or New for an order finished after a partial execution")
			})
		}
	})

	t.Run("a limit buy self-trade prevention expired after a partial fill", func(t *testing.T) {
		t.Parallel()
		buy := &order.Submit{Exchange: "test", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 66000.01, Amount: 0.003}
		resp, err := ex.spotSubmitResponse(buy, &NewOrderResponse{
			OrderID: 38, TransactTime: types.Time(time.UnixMilli(1794466395184)), Price: 66000.01, OriginalQuantity: 0.003, ExecutedQuantity: 0.001,
			CumulativeQuoteQuantity: 66.00001, Status: "EXPIRED_IN_MATCH", SelfTradePreventionMode: SelfTradePreventionModeExpireTaker,
			PreventedMatchID: 6, PreventedQuantity: 0.002,
			Fills: []OrderFill{{Price: 66000.01, Quantity: 0.001, Commission: 0.000001, CommissionAsset: currency.BTC, TradeID: 85}},
		})
		require.NoError(t, err, "spotSubmitResponse must not error")
		assert.Equal(t, order.New, resp.Status, "an order expired after a partial execution should be reported New for the order manager to settle")
		assert.Equal(t, 0.002, resp.RemainingAmount, "spotSubmitResponse should report all an expired order did not execute as remaining")
	})
}

func TestFillQuoteTotal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		price    types.Number
		quantity types.Number
		exp      float64
	}{
		{name: "a BTCUSDT fill whose float product misses its total", price: 66512.37, quantity: 0.00037, exp: 24.6095769},
		{name: "a SHIBUSDT fill to the quote's eighth decimal place", price: 0.00002351, quantity: 123457, exp: 2.90247407},
		{name: "an ETHBTC fill past the quote's eighth decimal place", price: 0.02971, quantity: 0.0085, exp: 0.00025253},
		{name: "a SOLBTC fill past the quote's eighth decimal place", price: 0.0012166, quantity: 0.71, exp: 0.00086378},
		{name: "a BNBBTC fill whose float product misses its total", price: 0.009393, quantity: 0.042, exp: 0.0003945},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, fillQuoteTotal(tc.price, tc.quantity), "fillQuoteTotal should truncate a fill's price times its quantity to eight decimal places, as Binance.US reports a trade's quote quantity")
		})
	}
}

func TestNewOneCancelsTheOtherOrderRequest(t *testing.T) {
	t.Parallel()
	s := order.Submit{Pair: currency.NewBTCUSDT(), Side: order.Sell, Type: order.OCO, Amount: 0.002, Price: 80000, TriggerPrice: 70000, ClientOrderID: "gct-oco-1"}
	req, err := newOneCancelsTheOtherOrderRequest(&s)
	require.NoError(t, err, "newOneCancelsTheOtherOrderRequest must not error")
	assert.Equal(t, &OneCancelsTheOtherOrderRequest{Symbol: currency.NewBTCUSDT(), ListClientOrderID: "gct-oco-1", Side: SideSell, Quantity: 0.002, Price: 80000, StopPrice: 70000}, req, "newOneCancelsTheOtherOrderRequest should work out a stop loss list")

	withLimit := s
	withLimit.RiskManagementModes.StopLoss.LimitPrice = 69900
	withLimit.TimeInForce = order.PostOnly | order.ImmediateOrCancel
	req, err = newOneCancelsTheOtherOrderRequest(&withLimit)
	require.NoError(t, err, "newOneCancelsTheOtherOrderRequest must not error with a stop limit price")
	assert.Equal(t, 69900.0, req.StopLimitPrice, "a stop limit price should make the stop order a stop limit order")
	assert.Equal(t, TimeInForceImmediateOrCancel, req.StopLimitTimeInForce, "the time in force should be the stop limit order's")

	for _, tc := range []struct {
		name   string
		modify func(*order.Submit)
		err    error
	}{
		{name: "no side", modify: func(s *order.Submit) { s.Side = order.UnknownSide }, err: order.ErrSideIsInvalid},
		{name: "no price", modify: func(s *order.Submit) { s.Price = 0 }, err: order.ErrPriceMustBeSetIfLimitOrder},
		{name: "no trigger price", modify: func(s *order.Submit) { s.TriggerPrice = 0 }, err: errTriggerPriceRequired},
		{name: "time in force", modify: func(s *order.Submit) { s.TimeInForce = order.FillOrKill }, err: order.ErrUnsupportedTimeInForce},
		{name: "stop limit time in force", modify: func(s *order.Submit) {
			s.RiskManagementModes.StopLoss.LimitPrice, s.TimeInForce = 69900, order.GoodTillDay
		}, err: order.ErrUnsupportedTimeInForce},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			invalid := s
			tc.modify(&invalid)
			_, err := newOneCancelsTheOtherOrderRequest(&invalid)
			assert.ErrorIsf(t, err, tc.err, "newOneCancelsTheOtherOrderRequest should reject a list with %s", tc.name)
		})
	}

	for _, limitPrice := range []float64{-1, -0.5, -math.SmallestNonzeroFloat64} {
		t.Run("negative stop limit price "+strconv.FormatFloat(limitPrice, 'g', -1, 64), func(t *testing.T) {
			t.Parallel()
			negative := s
			negative.RiskManagementModes.StopLoss.LimitPrice = limitPrice
			_, err := newOneCancelsTheOtherOrderRequest(&negative)
			assert.ErrorIs(t, err, errNegativeStopLimitPrice, "newOneCancelsTheOtherOrderRequest should refuse a negative stop limit price")
		})
	}

	t.Run("NaN stop limit price", func(t *testing.T) {
		t.Parallel()
		withNaN := s
		withNaN.RiskManagementModes.StopLoss.LimitPrice = math.NaN()
		req, err := newOneCancelsTheOtherOrderRequest(&withNaN)
		require.NoError(t, err, "newOneCancelsTheOtherOrderRequest must leave a NaN stop limit price for Binance.US to refuse")
		assert.True(t, math.IsNaN(req.StopLimitPrice), "a NaN stop limit price should be sent on rather than left out of the list")
		assert.Equal(t, TimeInForceGoodTillCancel, req.StopLimitTimeInForce, "the stop limit order should keep its time in force")
	})
}

func TestSubmitOneCancelsTheOtherOrder(t *testing.T) {
	t.Parallel()
	ex := routedTestExchange(t, map[string]http.HandlerFunc{"POST /api/v3/order/oco": reply(t, url.Values{
		"symbol": {"BTCUSDT"}, "side": {"SELL"}, "quantity": {"0.002"}, "price": {"80000"}, "stopPrice": {"70000"}, "listClientOrderId": {"gct-oco-1"},
	}, `{"orderListId":9,"contingencyType":"OCO","listOrderStatus":"EXECUTING","listClientOrderId":"gct-oco-1","transactionTime":1794466395184,"symbol":"BTCUSDT"}`)})
	resp, err := ex.SubmitOrder(t.Context(), &order.Submit{
		Exchange: ex.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell, Type: order.OCO,
		Amount: 0.002, Price: 80000, TriggerPrice: 70000, ClientOrderID: "gct-oco-1",
	})
	require.NoError(t, err, "SubmitOrder must not error for an OCO order list")
	assert.Equal(t, "list-9", resp.OrderID, "an OCO order list should be identified by its tagged order list ID")
	assert.Equal(t, order.Active, resp.Status, "an executing order list should be active")
	_, err = ex.submitOneCancelsTheOtherOrder(t.Context(), &order.Submit{Side: order.Sell})
	assert.ErrorIs(t, err, order.ErrPriceMustBeSetIfLimitOrder, "submitOneCancelsTheOtherOrder should reject an unpriced list")

	unreadable := routedTestExchange(t, map[string]http.HandlerFunc{"POST /api/v3/order/oco": reply(t, nil, `{"orderListId":9,"contingencyType":"OCO","listOrderStatus":"UNKNOWN","symbol":"BTCUSDT"}`)})
	resp, err = unreadable.SubmitOrder(t.Context(), &order.Submit{
		Exchange: unreadable.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell, Type: order.OCO,
		Amount: 0.002, Price: 80000, TriggerPrice: 70000,
	})
	require.NoError(t, err, "SubmitOrder must not report a placed order list as failed for a status it cannot read")
	assert.Equal(t, "list-9", resp.OrderID, "SubmitOrder should return the placed order list")

	t.Run("reports the list client order ID Binance.US generated", func(t *testing.T) {
		t.Parallel()
		ex := routedTestExchange(t, map[string]http.HandlerFunc{"POST /api/v3/order/oco": reply(t, nil, `{"orderListId":9,"contingencyType":"OCO","listOrderStatus":"EXECUTING","listClientOrderId":"JYVpp3F0f5CAG15DhtrqLp","transactionTime":1794466395184,"symbol":"BTCUSDT"}`)})
		resp, err := ex.SubmitOrder(t.Context(), &order.Submit{
			Exchange: ex.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell, Type: order.OCO,
			Amount: 0.002, Price: 80000, TriggerPrice: 70000,
		})
		require.NoError(t, err, "SubmitOrder must not error")
		assert.Equal(t, "JYVpp3F0f5CAG15DhtrqLp", resp.ClientOrderID, "SubmitOrder should report the list client order ID Binance.US generated")
		assert.Equal(t, time.UnixMilli(1794466395184), resp.Date, "SubmitOrder should report the order list's transaction time as its date")
		assert.Equal(t, time.UnixMilli(1794466395184), resp.LastUpdated, "SubmitOrder should report the order list's transaction time as its last update")
	})
}

func TestModifyOrder(t *testing.T) {
	t.Parallel()
	_, err := new(Exchange).ModifyOrder(t.Context(), &order.Modify{})
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "ModifyOrder should not be supported")
}

func TestCancelOrder(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		skipUnlessLive(t, true, canManipulateRealOrders)
		err := e.CancelOrder(t.Context(), &order.Cancel{OrderID: "1", Pair: spotTradablePair, AssetType: asset.Spot})
		assert.ErrorIs(t, err, order.ErrOrderNotFound, "CancelOrder should report an order the account does not have as not found")
	})

	listBody := `{"orderListId":9,"contingencyType":"OCO","listOrderStatus":"ALL_DONE","listClientOrderId":"L","symbol":"BTCUSDT"}`
	ex := routedTestExchange(t, map[string]http.HandlerFunc{
		"DELETE /api/v3/orderList": reply(t, url.Values{"symbol": {"BTCUSDT"}, "orderListId": {"9"}}, listBody),
		"GET /api/v3/orderList":    replyError(t, -2011, "Order list does not exist."),
		"DELETE /api/v3/order":     reply(t, url.Values{"symbol": {"BTCUSDT"}, "orderId": {"5"}}, `{"orderId":5,"status":"CANCELED"}`),
	})
	cancel := order.Cancel{Exchange: ex.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot}
	listCancel := cancel
	listCancel.OrderID = "list-9"
	require.NoError(t, ex.CancelOrder(t.Context(), &listCancel), "CancelOrder must cancel an order list by its tagged ID")
	untyped := cancel
	untyped.OrderID = "5"
	require.NoError(t, ex.CancelOrder(t.Context(), &untyped), "CancelOrder must cancel an untyped request's order when no order list has its ID")

	noID := cancel
	assert.ErrorIs(t, ex.CancelOrder(t.Context(), &noID), order.ErrOrderIDNotSet, "CancelOrder should reject a request without an ID")
	futures := cancel
	futures.AssetType = asset.Futures
	futures.OrderID = "5"
	assert.ErrorIs(t, ex.CancelOrder(t.Context(), &futures), asset.ErrNotSupported, "CancelOrder should reject an asset other than spot")
	invalid := cancel
	invalid.OrderID = "x"
	assert.ErrorIs(t, ex.CancelOrder(t.Context(), &invalid), errInvalidOrderID, "CancelOrder should reject an invalid order ID")

	zero := routedTestExchange(t, map[string]http.HandlerFunc{
		"DELETE /api/v3/orderList": reply(t, url.Values{"symbol": {"BTCUSDT"}, "orderListId": {"0"}}, `{"orderListId":0,"contingencyType":"OCO","listOrderStatus":"ALL_DONE","symbol":"BTCUSDT"}`),
	})
	listZero := cancel
	listZero.OrderID = formatOrderListID(0)
	require.NoError(t, zero.CancelOrder(t.Context(), &listZero), "CancelOrder must cancel the order list SubmitOrder returns as list-0")

	gone := routedTestExchange(t, map[string]http.HandlerFunc{"DELETE /api/v3/order": replyError(t, -2011, "Unknown order sent.")})
	typed := cancel
	typed.OrderID, typed.Type = "5", order.Limit
	assert.ErrorIs(t, gone.CancelOrder(t.Context(), &typed), order.ErrOrderNotFound, "CancelOrder should report an unknown order as not found")

	ocoTyped := cancel
	ocoTyped.OrderID, ocoTyped.Type = "9", order.OCO
	require.NoError(t, ex.CancelOrder(t.Context(), &ocoTyped), "CancelOrder must cancel an OCO order list by its untagged ID")

	listOnly := routedTestExchange(t, map[string]http.HandlerFunc{
		"GET /api/v3/orderList":    reply(t, url.Values{"orderListId": {"9"}}, listBody),
		"GET /api/v3/order":        replyError(t, -2013, "Order does not exist."),
		"DELETE /api/v3/orderList": reply(t, url.Values{"symbol": {"BTCUSDT"}, "orderListId": {"9"}}, listBody),
	})
	untypedList := cancel
	untypedList.OrderID = "9"
	require.NoError(t, listOnly.CancelOrder(t.Context(), &untypedList), "CancelOrder must cancel the order list an untyped request's ID names")

	listCancelFails := routedTestExchange(t, map[string]http.HandlerFunc{
		"GET /api/v3/orderList":    reply(t, nil, listBody),
		"GET /api/v3/order":        replyError(t, -2013, "Order does not exist."),
		"DELETE /api/v3/orderList": replyError(t, -1000, "An unknown error occurred while processing the request."),
	})
	err := listCancelFails.CancelOrder(t.Context(), &untypedList)
	assert.ErrorIs(t, err, errAPIResponse, "CancelOrder should return the order list cancellation's error")
	assert.ErrorContains(t, err, "error cancelling order list", "CancelOrder should say the order list was not cancelled")

	lookupFails := routedTestExchange(t, map[string]http.HandlerFunc{
		"GET /api/v3/orderList": replyError(t, -1000, "An unknown error occurred while processing the request."),
		"DELETE /api/v3/order":  replyError(t, -2011, "Unknown order sent."),
	})
	err = lookupFails.CancelOrder(t.Context(), &untypedList)
	require.ErrorIs(t, err, errFetchingOrderList, "CancelOrder must say the order list lookup failed when no order has the ID")
	assert.ErrorIs(t, err, errAPIResponse, "CancelOrder should return the order list lookup's error")
	assert.NotErrorIs(t, err, order.ErrOrderNotFound, "CancelOrder should not report an ID as not found when its order list lookup fails")

	byClientID := cancel
	byClientID.ClientOrderID, byClientID.Type = "L", order.AnyType
	byBothIDs := untypedList
	byBothIDs.ClientOrderID = "L"
	for _, tc := range []struct {
		name      string
		cancel    order.Cancel
		routes    map[string]http.HandlerFunc
		websocket map[string]string
		err       error
	}{
		{name: "an order whose order list lookup finds none", cancel: untypedList, routes: map[string]http.HandlerFunc{
			"GET /api/v3/orderList": replyError(t, -2018, "Order list does not exist."),
			"DELETE /api/v3/order":  reply(t, url.Values{"symbol": {"BTCUSDT"}, "orderId": {"9"}}, `{"orderId":9,"status":"CANCELED"}`),
		}},
		{name: "an order whose order list lookup fails", cancel: untypedList, routes: map[string]http.HandlerFunc{
			"GET /api/v3/orderList": replyError(t, -1000, "An unknown error occurred while processing the request."),
			"DELETE /api/v3/order":  reply(t, url.Values{"symbol": {"BTCUSDT"}, "orderId": {"9"}}, `{"orderId":9,"status":"CANCELED"}`),
		}},
		{name: "an order whose order list lookup over the WebSocket API fails", cancel: untypedList, websocket: map[string]string{
			"orderList.status": "null", "order.cancel": `{"orderId":9,"status":"CANCELED"}`,
		}},
		{name: "an order named by its client order ID, whose order list lookup fails", cancel: byClientID, routes: map[string]http.HandlerFunc{
			"GET /api/v3/orderList": replyError(t, -1000, "An unknown error occurred while processing the request."),
			"DELETE /api/v3/order":  reply(t, url.Values{"symbol": {"BTCUSDT"}, "origClientOrderId": {"L"}}, `{"orderId":9,"status":"CANCELED"}`),
		}},
		{name: "an order named by both IDs, over REST though the WebSocket API is connected", cancel: byBothIDs, websocket: map[string]string{}, routes: map[string]http.HandlerFunc{
			"GET /api/v3/orderList": replyError(t, -1000, "An unknown error occurred while processing the request."),
			"DELETE /api/v3/order":  reply(t, url.Values{"symbol": {"BTCUSDT"}, "orderId": {"9"}, "origClientOrderId": {"L"}}, `{"orderId":9,"status":"CANCELED"}`),
		}},
		{name: "an order whose order list lookup and cancellation both fail", cancel: untypedList, routes: map[string]http.HandlerFunc{
			"GET /api/v3/orderList": replyError(t, -1000, "An unknown error occurred while processing the request."),
			"DELETE /api/v3/order":  replyError(t, -1121, "Invalid symbol."),
		}, err: currency.ErrPairNotFound},
		{name: "an order whose order list lookup returns nothing and whose cancellation is refused", cancel: untypedList, routes: map[string]http.HandlerFunc{
			"GET /api/v3/orderList": reply(t, nil, "null"),
			"DELETE /api/v3/order":  replyError(t, -2011, "This action is disabled on this account."),
		}, err: errAPIResponse},
		{name: "an OCO whose ID no order list has", cancel: ocoTyped, routes: map[string]http.HandlerFunc{
			"DELETE /api/v3/orderList": replyError(t, -2011, "Order list does not exist."),
		}, err: order.ErrOrderNotFound},
		{name: "an order list named by its client order ID", cancel: byClientID, routes: map[string]http.HandlerFunc{
			"GET /api/v3/orderList":    reply(t, url.Values{"origClientOrderId": {"L"}}, listBody),
			"GET /api/v3/order":        replyError(t, -2013, "Order does not exist."),
			"DELETE /api/v3/orderList": reply(t, url.Values{"symbol": {"BTCUSDT"}, "orderListId": {"9"}}, listBody),
		}},
		{name: "an ID both an order and an order list have", cancel: untypedList, routes: map[string]http.HandlerFunc{
			"GET /api/v3/orderList": reply(t, nil, listBody),
			"GET /api/v3/order":     reply(t, nil, `{"orderId":9,"symbol":"BTCUSDT","status":"NEW"}`),
		}, err: errAmbiguousOrderListID},
		{name: "an order list found, but its ID's order lookup fails", cancel: untypedList, routes: map[string]http.HandlerFunc{
			"GET /api/v3/orderList": reply(t, nil, listBody),
			"GET /api/v3/order":     replyError(t, -1000, "An unknown error occurred while processing the request."),
		}, err: errAPIResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var overREST atomic.Int32
			for route, handler := range tc.routes {
				tc.routes[route] = func(w http.ResponseWriter, r *http.Request) {
					overREST.Add(1)
					handler(w, r)
				}
			}
			ex := routedTestExchange(t, tc.routes)
			overWebsocket := new(atomic.Int32)
			if tc.websocket != nil {
				overWebsocket = connectWebsocketAPI(t, ex, tc.websocket)
			}
			assert.ErrorIs(t, ex.CancelOrder(t.Context(), &tc.cancel), tc.err, "CancelOrder should return the expected error")
			assert.Equal(t, len(tc.routes), int(overREST.Load()), "CancelOrder should make the expected number of REST requests")
			assert.Equal(t, len(tc.websocket), int(overWebsocket.Load()), "CancelOrder should make the expected number of WebSocket API requests")
		})
	}

	t.Run("every request is made for one account", func(t *testing.T) {
		t.Parallel()
		assertOneAccount(t, []string{`{"symbol":"ETHUSDT"}`, `{}`}, func(ctx context.Context, ex *Exchange) error {
			return ex.CancelOrder(ctx, &order.Cancel{AssetType: asset.Spot, Pair: currency.NewBTCUSDT(), OrderID: "1"})
		})
	})
}

func TestIsUntypedRequest(t *testing.T) {
	t.Parallel()
	assert.True(t, isUntypedRequest(order.UnknownType), "an unknown type should be untyped")
	assert.True(t, isUntypedRequest(order.AnyType), "any type should be untyped")
	assert.False(t, isUntypedRequest(order.Limit), "a limit type should be typed")
}

func TestIsUnknownOrder(t *testing.T) {
	t.Parallel()
	assert.True(t, isUnknownOrder(order.ErrOrderNotFound), "order.ErrOrderNotFound should be an unknown order")
	assert.True(t, isUnknownOrder(&APIError{Code: -2011, Message: "Unknown order sent."}), "-2011 Unknown order should be an unknown order")
	assert.True(t, isUnknownOrder(&APIError{Code: -2011, Message: "Order list does not exist."}), "-2011 for an order list should be an unknown order")
	assert.False(t, isUnknownOrder(&APIError{Code: -2011, Message: "Something else"}), "another -2011 message should not be an unknown order")
	assert.False(t, isUnknownOrder(errAPIResponse), "another error should not be an unknown order")
}

func TestCancelError(t *testing.T) {
	t.Parallel()
	assert.NoError(t, cancelError(nil), "cancelError should keep a nil error")
	assert.ErrorIs(t, cancelError(&APIError{Code: -2011, Message: "Unknown order sent."}), order.ErrOrderNotFound, "cancelError should wrap an unknown order as not found")
	assert.Equal(t, errAPIResponse, cancelError(errAPIResponse), "cancelError should keep another error")
}

func TestUntaggedOrderList(t *testing.T) {
	t.Parallel()
	listBody := `{"orderListId":5,"contingencyType":"OCO","listOrderStatus":"EXECUTING","listClientOrderId":"L","symbol":"BTCUSDT"}`
	ex := routedTestExchange(t, map[string]http.HandlerFunc{
		"GET /api/v3/orderList": reply(t, url.Values{"orderListId": {"5"}}, listBody),
		"GET /api/v3/order":     replyError(t, -2013, "Order does not exist."),
	})
	found, err := ex.untaggedOrderList(t.Context(), currency.NewBTCUSDT(), 5, "")
	require.NoError(t, err, "untaggedOrderList must not error")
	assert.Equal(t, &foundOrderList{orderListID: 5}, found, "untaggedOrderList should find the order list with the ID")

	ambiguous := routedTestExchange(t, map[string]http.HandlerFunc{
		"GET /api/v3/orderList": reply(t, nil, listBody),
		"GET /api/v3/order":     reply(t, nil, `{"orderId":5,"symbol":"BTCUSDT","status":"NEW"}`),
	})
	_, err = ambiguous.untaggedOrderList(t.Context(), currency.NewBTCUSDT(), 5, "")
	assert.ErrorIs(t, err, errAmbiguousOrderListID, "untaggedOrderList should reject an ID naming both an order and an order list")

	none := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/orderList": replyError(t, -2011, "Order list does not exist.")})
	found, err = none.untaggedOrderList(t.Context(), currency.NewBTCUSDT(), 5, "")
	require.NoError(t, err, "untaggedOrderList must not error without an order list")
	assert.Nil(t, found, "untaggedOrderList should find nothing without an order list")

	byClientID := routedTestExchange(t, map[string]http.HandlerFunc{
		"GET /api/v3/orderList": reply(t, url.Values{"origClientOrderId": {"L"}}, listBody),
		"GET /api/v3/order":     reply(t, url.Values{"symbol": {"BTCUSDT"}, "origClientOrderId": {"L"}}, `{"orderId":7,"symbol":"BTCUSDT","status":"NEW"}`),
	})
	_, err = byClientID.untaggedOrderList(t.Context(), currency.NewBTCUSDT(), 0, "L")
	assert.ErrorIs(t, err, errAmbiguousOrderListID, "untaggedOrderList should reject a client order ID naming both an order and an order list")
	assert.ErrorContains(t, err, "name the order by its order ID", "untaggedOrderList should name the order ID as what tells a client order ID's order apart")

	orderLookupFails := routedTestExchange(t, map[string]http.HandlerFunc{
		"GET /api/v3/orderList": reply(t, nil, listBody),
		"GET /api/v3/order":     replyError(t, -1000, "An unknown error occurred while processing the request."),
	})
	_, err = orderLookupFails.untaggedOrderList(t.Context(), currency.NewBTCUSDT(), 5, "")
	assert.ErrorIs(t, err, errAPIResponse, "untaggedOrderList should return the order lookup's error")
	assert.ErrorContains(t, err, "error fetching order", "untaggedOrderList should say the order lookup failed")

	listLookupFails := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/orderList": replyError(t, -1000, "An unknown error occurred while processing the request.")})
	_, err = listLookupFails.untaggedOrderList(t.Context(), currency.NewBTCUSDT(), 5, "")
	assert.ErrorIs(t, err, errAPIResponse, "untaggedOrderList should return the order list lookup's error")
	assert.ErrorIs(t, err, errFetchingOrderList, "untaggedOrderList should say the order list lookup failed")
}

func TestUntaggedID(t *testing.T) {
	t.Parallel()
	assert.Nil(t, untaggedID(0), "an empty order ID should name no order list")
	assert.Equal(t, new(uint64(5)), untaggedID(5), "an untagged order ID should name the order list with that ID")
}

func TestIsStaleSpotSnapshot(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	account := balanceTestAccount()
	ex.recordBalanceSnapshot(account, time.UnixMilli(2000))
	assert.True(t, ex.isStaleSpotSnapshot(account, time.UnixMilli(1000)), "a snapshot older than the stored one should be stale")
	assert.False(t, ex.isStaleSpotSnapshot(account, time.UnixMilli(2000)), "a snapshot as new as the stored one should not be stale")
	assert.False(t, ex.isStaleSpotSnapshot(account, time.Time{}), "a snapshot without a time should not be stale")
	for _, other := range otherBalanceTestAccounts() {
		t.Run("judges an account with another "+other.differs+" by that account's snapshots alone", func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			ex.recordBalanceSnapshot(balanceTestAccount(), time.UnixMilli(2000))
			assert.False(t, ex.isStaleSpotSnapshot(other.account, time.UnixMilli(1000)), "a snapshot of the other account should be judged by that account's snapshots alone")
		})
	}
}

func TestCancelBatchOrders(t *testing.T) {
	t.Parallel()
	_, err := new(Exchange).CancelBatchOrders(t.Context(), []order.Cancel{{}})
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "CancelBatchOrders should not be supported")
}

func TestCancelAllOrders(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		skipUnlessLive(t, true, canManipulateRealOrders)
		_, err := e.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot, Pair: spotTradablePair})
		assert.NoError(t, err, "CancelAllOrders should not error")
	})

	ex := routedTestExchange(t, map[string]http.HandlerFunc{
		"GET /api/v3/openOrders": reply(t, url.Values{}, `[{"symbol":"BTCUSDT","orderId":1},{"symbol":"BTCUSDT","orderId":2},{"symbol":"ETHUSDT","orderId":3}]`),
		"DELETE /api/v3/openOrders": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("symbol") == "ETHUSDT" {
				w.WriteHeader(http.StatusBadRequest)
				writeResponse(t, w, `{"code":-2011,"msg":"Unknown order sent."}`)
				return
			}
			writeResponse(t, w, `[{"orderId":1,"status":"CANCELED"},{"orderListId":7,"contingencyType":"OCO","orderReports":[{"orderId":4,"status":"CANCELED"},{"orderId":5,"status":"EXPIRED"}]}]`)
		},
	})
	resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Exchange: ex.Name, AssetType: asset.Spot})
	require.NoError(t, err, "CancelAllOrders must not error when a pair has no orders left")
	assert.Equal(t, map[string]string{"1": "CANCELED", "4": "CANCELED", "5": "EXPIRED"}, resp.Status, "CancelAllOrders should report each cancelled order's status")
	_, err = ex.CancelAllOrders(t.Context(), &order.Cancel{Exchange: ex.Name, AssetType: asset.Futures})
	assert.ErrorIs(t, err, asset.ErrNotSupported, "CancelAllOrders should reject an asset other than spot")

	failing := routedTestExchange(t, map[string]http.HandlerFunc{"DELETE /api/v3/openOrders": replyError(t, -1021, "Timestamp for this request is outside of the recvWindow.")})
	_, err = failing.CancelAllOrders(t.Context(), &order.Cancel{Exchange: failing.Name, AssetType: asset.Spot, Pair: currency.NewBTCUSDT()})
	assert.ErrorIs(t, err, errAPIResponse, "CancelAllOrders should return a pair's failed cancellation")

	t.Run("one side or type is refused", func(t *testing.T) {
		t.Parallel()
		refusing := routedTestExchange(t, nil)
		refused := []order.Cancel{{Side: order.Buy | order.Sell}}
		for s := order.Side(1); s != 0; s <<= 1 {
			if s != order.AnySide {
				refused = append(refused, order.Cancel{Side: s}, order.Cancel{Side: s | order.AnySide}, order.Cancel{Side: s, Type: order.AnyType})
			}
		}
		for typ := order.Type(1); typ != 0; typ <<= 1 {
			if typ != order.AnyType {
				refused = append(refused, order.Cancel{Type: typ}, order.Cancel{Type: typ | order.AnyType}, order.Cancel{Side: order.AnySide, Type: typ})
			}
		}
		for _, typ := range []order.Type{order.StopLimit, order.StopMarket, order.TakeProfitMarket, order.TakeProfitLimit, order.TrailingStopLimit, order.Bracket} {
			refused = append(refused, order.Cancel{Type: typ})
		}
		for _, c := range refused {
			for _, p := range []currency.Pair{currency.NewBTCUSDT(), currency.EMPTYPAIR} {
				t.Run("side "+strconv.FormatUint(uint64(c.Side), 10)+" type "+strconv.FormatUint(uint64(c.Type), 10)+" pair "+p.String(), func(t *testing.T) {
					t.Parallel()
					_, err := refusing.CancelAllOrders(t.Context(), &order.Cancel{Exchange: refusing.Name, AssetType: asset.Spot, Pair: p, Side: c.Side, Type: c.Type})
					assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "CancelAllOrders should refuse cancelling one side's or type's orders")
				})
			}
		}
	})

	t.Run("any side and type", func(t *testing.T) {
		t.Parallel()
		cancelling := routedTestExchange(t, map[string]http.HandlerFunc{
			"GET /api/v3/openOrders":    reply(t, url.Values{}, `[{"symbol":"BTCUSDT","orderId":1}]`),
			"DELETE /api/v3/openOrders": reply(t, url.Values{"symbol": {"BTCUSDT"}}, `[{"orderId":1,"status":"CANCELED"}]`),
		})
		for _, side := range []order.Side{order.UnknownSide, order.AnySide} {
			for _, typ := range []order.Type{order.UnknownType, order.AnyType} {
				for _, p := range []currency.Pair{currency.NewBTCUSDT(), currency.EMPTYPAIR} {
					t.Run(side.String()+" "+typ.String()+" pair "+p.String(), func(t *testing.T) {
						t.Parallel()
						resp, err := cancelling.CancelAllOrders(t.Context(), &order.Cancel{Exchange: cancelling.Name, AssetType: asset.Spot, Pair: p, Side: side, Type: typ})
						require.NoError(t, err, "CancelAllOrders must not error")
						assert.Equal(t, map[string]string{"1": "CANCELED"}, resp.Status, "CancelAllOrders should cancel the orders")
					})
				}
			}
		}
	})

	t.Run("every request is made for one account", func(t *testing.T) {
		t.Parallel()
		assertOneAccount(t, []string{`[{"symbol":"BTCUSDT","orderId":1},{"symbol":"ETHUSDT","orderId":2}]`, `[]`, `[]`}, func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelAllOrders(ctx, &order.Cancel{AssetType: asset.Spot})
			return err
		})
	})
}

func TestSymbolPairs(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	pairs, err := ex.symbolPairs([]string{"BTCUSDT", "XRPUSDT"})
	require.NoError(t, err, "symbolPairs must not error")
	require.Len(t, pairs, 2, "symbolPairs must return a pair per symbol")
	assert.True(t, pairs[0].Equal(currency.NewBTCUSDT()), "symbolPairs should return the available pair of a symbol")
	formatted, err := ex.FormatSymbol(pairs[1], asset.Spot)
	require.NoError(t, err, "FormatSymbol must not error")
	assert.Equal(t, "XRPUSDT", formatted, "symbolPairs should return a pair formatting back to an unavailable symbol")
}

func TestCancelAllPairError(t *testing.T) {
	t.Parallel()
	assert.NoError(t, cancelAllPairError(currency.NewBTCUSDT(), &APIError{Code: -2011, Message: "Unknown order sent."}), "a pair without orders left to cancel should not error")
	assert.ErrorIs(t, cancelAllPairError(currency.NewBTCUSDT(), errAPIResponse), errAPIResponse, "another error should be returned")
}

func TestGetOrderInfo(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		skipUnlessLive(t, true)
		_, err := e.GetOrderInfo(t.Context(), "1", spotTradablePair, asset.Spot)
		assert.ErrorIs(t, err, order.ErrOrderNotFound, "GetOrderInfo should report an order the account does not have as not found")
	})

	orderBody := `{"symbol":"BTCUSDT","orderId":5,"clientOrderId":"c","price":"70000","origQty":"1","executedQty":"0.25","cummulativeQuoteQty":"17500","status":"PARTIALLY_FILLED","timeInForce":"GTC","type":"LIMIT","side":"BUY","time":1794466395184,"updateTime":1794466395185}`
	listBody := `{"orderListId":9,"contingencyType":"OCO","listOrderStatus":"EXECUTING","listClientOrderId":"L","transactionTime":1794466395184,"symbol":"BTCUSDT"}`
	ex := routedTestExchange(t, map[string]http.HandlerFunc{
		"GET /api/v3/order": reply(t, url.Values{"symbol": {"BTCUSDT"}, "orderId": {"5"}}, orderBody),
		"GET /api/v3/orderList": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("orderListId") == "9" {
				writeResponse(t, w, listBody)
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			writeResponse(t, w, `{"code":-2011,"msg":"Order list does not exist."}`)
		},
	})
	d, err := ex.GetOrderInfo(t.Context(), "5", currency.NewBTCUSDT(), asset.Spot)
	require.NoError(t, err, "GetOrderInfo must not error")
	assert.Equal(t, 0.75, d.RemainingAmount, "GetOrderInfo should report the remaining amount")
	assert.Equal(t, order.PartiallyFilled, d.Status, "GetOrderInfo should convert the status")
	d, err = ex.GetOrderInfo(t.Context(), "list-9", currency.NewBTCUSDT(), asset.Spot)
	require.NoError(t, err, "GetOrderInfo must not error for an order list")
	assert.Equal(t, order.OCO, d.Type, "GetOrderInfo should return an order list as an OCO order")

	zero := routedTestExchange(t, map[string]http.HandlerFunc{
		"GET /api/v3/orderList": reply(t, url.Values{"orderListId": {"0"}}, `{"orderListId":0,"contingencyType":"OCO","listOrderStatus":"EXECUTING","symbol":"BTCUSDT"}`),
	})
	d, err = zero.GetOrderInfo(t.Context(), formatOrderListID(0), currency.NewBTCUSDT(), asset.Spot)
	require.NoError(t, err, "GetOrderInfo must look up the order list SubmitOrder returns as list-0")
	assert.Equal(t, "list-0", d.OrderID, "GetOrderInfo should return the order list by its tagged ID")

	_, err = ex.GetOrderInfo(t.Context(), "", currency.NewBTCUSDT(), asset.Spot)
	assert.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetOrderInfo should reject an empty ID")
	_, err = ex.GetOrderInfo(t.Context(), "5", currency.EMPTYPAIR, asset.Spot)
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetOrderInfo should reject an empty pair")
	_, err = ex.GetOrderInfo(t.Context(), "5", currency.NewBTCUSDT(), asset.Futures)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "GetOrderInfo should reject an asset other than spot")

	ambiguous := routedTestExchange(t, map[string]http.HandlerFunc{
		"GET /api/v3/order":     reply(t, nil, orderBody),
		"GET /api/v3/orderList": reply(t, nil, `{"orderListId":5,"contingencyType":"OCO","listOrderStatus":"EXECUTING","symbol":"BTCUSDT"}`),
	})
	_, err = ambiguous.GetOrderInfo(t.Context(), "5", currency.NewBTCUSDT(), asset.Spot)
	assert.ErrorIs(t, err, errAmbiguousOrderListID, "GetOrderInfo should reject an ID naming both an order and an order list")

	listOnly := routedTestExchange(t, map[string]http.HandlerFunc{
		"GET /api/v3/order":     replyError(t, -2013, "Order does not exist."),
		"GET /api/v3/orderList": reply(t, url.Values{"orderListId": {"9"}}, listBody),
	})
	d, err = listOnly.GetOrderInfo(t.Context(), "9", currency.NewBTCUSDT(), asset.Spot)
	require.NoError(t, err, "GetOrderInfo must not error for an untagged order list ID")
	assert.Equal(t, "list-9", d.OrderID, "GetOrderInfo should return the order list an untagged ID names")

	neither := routedTestExchange(t, map[string]http.HandlerFunc{
		"GET /api/v3/order":     replyError(t, -2013, "Order does not exist."),
		"GET /api/v3/orderList": replyError(t, -2011, "Order list does not exist."),
	})
	_, err = neither.GetOrderInfo(t.Context(), "9", currency.NewBTCUSDT(), asset.Spot)
	assert.ErrorIs(t, err, order.ErrOrderNotFound, "GetOrderInfo should report an ID naming neither an order nor an order list as not found")

	orderFails := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/order": replyError(t, -1000, "An unknown error occurred while processing the request.")})
	_, err = orderFails.GetOrderInfo(t.Context(), "5", currency.NewBTCUSDT(), asset.Spot)
	assert.ErrorIs(t, err, errAPIResponse, "GetOrderInfo should return the order lookup's error")

	listFails := routedTestExchange(t, map[string]http.HandlerFunc{
		"GET /api/v3/order":     replyError(t, -2013, "Order does not exist."),
		"GET /api/v3/orderList": replyError(t, -1000, "An unknown error occurred while processing the request."),
	})
	_, err = listFails.GetOrderInfo(t.Context(), "5", currency.NewBTCUSDT(), asset.Spot)
	require.ErrorIs(t, err, errFetchingOrderList, "GetOrderInfo must say the order list lookup failed when no order has the ID")
	assert.ErrorIs(t, err, errAPIResponse, "GetOrderInfo should return the order list lookup's error")
	assert.NotErrorIs(t, err, order.ErrOrderNotFound, "GetOrderInfo should not report an ID as not found when its order list lookup fails")

	t.Run("an ID no order has, whose order list lookup returns nothing", func(t *testing.T) {
		t.Parallel()
		ex := routedTestExchange(t, map[string]http.HandlerFunc{
			"GET /api/v3/order":     replyError(t, -2013, "Order does not exist."),
			"GET /api/v3/orderList": reply(t, nil, "null"),
		})
		_, err := ex.GetOrderInfo(t.Context(), "5", currency.NewBTCUSDT(), asset.Spot)
		require.ErrorIs(t, err, errFetchingOrderList, "GetOrderInfo must say the order list lookup failed when no order has the ID")
		assert.ErrorIs(t, err, common.ErrNoResponse, "GetOrderInfo should return the order list lookup's error")
		assert.NotErrorIs(t, err, order.ErrOrderNotFound, "GetOrderInfo should not report an ID as not found when its order list lookup returns nothing")
	})

	for _, tc := range []struct {
		name      string
		routes    map[string]http.HandlerFunc
		websocket map[string]string
	}{
		{name: "an order whose order list lookup finds none", routes: map[string]http.HandlerFunc{
			"GET /api/v3/order":     reply(t, nil, orderBody),
			"GET /api/v3/orderList": replyError(t, -2018, "Order list does not exist."),
		}},
		{name: "an order whose order list lookup fails", routes: map[string]http.HandlerFunc{
			"GET /api/v3/order":     reply(t, nil, orderBody),
			"GET /api/v3/orderList": replyError(t, -1000, "An unknown error occurred while processing the request."),
		}},
		{name: "an order whose order list lookup over the WebSocket API fails", websocket: map[string]string{
			"order.status": orderBody, "orderList.status": "null",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := routedTestExchange(t, tc.routes)
			overWebsocket := new(atomic.Int32)
			if tc.websocket != nil {
				overWebsocket = connectWebsocketAPI(t, ex, tc.websocket)
			}
			d, err := ex.GetOrderInfo(t.Context(), "5", currency.NewBTCUSDT(), asset.Spot)
			require.NoError(t, err, "GetOrderInfo must not error for an order it found")
			assert.Equal(t, "5", d.OrderID, "GetOrderInfo should return the order")
			assert.Equal(t, order.PartiallyFilled, d.Status, "GetOrderInfo should return the order's status")
			assert.Equal(t, len(tc.websocket), int(overWebsocket.Load()), "GetOrderInfo should make the expected number of WebSocket API requests")
		})
	}

	unconvertible := routedTestExchange(t, map[string]http.HandlerFunc{
		"GET /api/v3/order":     reply(t, nil, strings.Replace(orderBody, `"status":"PARTIALLY_FILLED"`, `"status":"UNKNOWN"`, 1)),
		"GET /api/v3/orderList": replyError(t, -2011, "Order list does not exist."),
	})
	_, err = unconvertible.GetOrderInfo(t.Context(), "5", currency.NewBTCUSDT(), asset.Spot)
	assert.ErrorIs(t, err, errUnknownOrderStatus, "GetOrderInfo should return an order it cannot convert as an error")

	t.Run("every request is made for one account", func(t *testing.T) {
		t.Parallel()
		assertOneAccount(t, []string{`{"symbol":"BTCUSDT","orderId":1}`, `{"symbol":"ETHUSDT"}`}, func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetOrderInfo(ctx, "1", currency.NewBTCUSDT(), asset.Spot)
			return err
		})
	})
}

func TestSpotOrder(t *testing.T) {
	t.Parallel()
	ex := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/order": replyError(t, -2013, "Order does not exist.")})
	_, err := ex.spotOrder(t.Context(), currency.NewBTCUSDT(), 5, "", queryOrderRate)
	assert.ErrorIs(t, err, order.ErrOrderNotFound, "spotOrder should report an unknown order as not found")
}

func TestSpotOrderList(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"another symbol":           `{"orderListId":5,"contingencyType":"OCO","listClientOrderId":"L","symbol":"ETHUSDT"}`,
		"another contingency type": `{"orderListId":5,"contingencyType":"OTO","listClientOrderId":"L","symbol":"BTCUSDT"}`,
		"another client ID":        `{"orderListId":5,"contingencyType":"OCO","listClientOrderId":"other","symbol":"BTCUSDT"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/orderList": reply(t, nil, body)})
			_, err := ex.spotOrderList(t.Context(), new(uint64(5)), "L", currency.NewBTCUSDT(), queryOrderListRate)
			assert.ErrorIsf(t, err, order.ErrOrderNotFound, "spotOrderList should not find an order list of %s", name)
		})
	}
	ex := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/orderList": reply(t, url.Values{"orderListId": {"5"}, "origClientOrderId": {"L"}}, `{"orderListId":5,"contingencyType":"OCO","listClientOrderId":"L","symbol":"BTCUSDT"}`)})
	list, err := ex.spotOrderList(t.Context(), new(uint64(5)), "L", currency.NewBTCUSDT(), queryOrderListRate)
	require.NoError(t, err, "spotOrderList must not error")
	assert.Equal(t, uint64(5), list.OrderListID, "spotOrderList should return the order list")
}

func TestOrderListInfo(t *testing.T) {
	t.Parallel()
	ex := &Exchange{Name: "test"}
	d, err := ex.orderListInfo(&OneCancelsTheOtherOrderResponse{OrderListID: 5, ListOrderStatus: "ALL_DONE"}, currency.NewBTCUSDT())
	require.NoError(t, err, "orderListInfo must not error")
	assert.Equal(t, order.Closed, d.Status, "orderListInfo should convert the order list")
	_, err = ex.orderListInfo(&OneCancelsTheOtherOrderResponse{OrderListID: 5, ListOrderStatus: "UNKNOWN"}, currency.NewBTCUSDT())
	assert.ErrorIs(t, err, errUnknownOrderStatus, "orderListInfo should return a conversion error")
}

func TestOrderPair(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	unavailable := currency.NewPairWithDelimiter("ltc", "usdt", currency.UnderscoreDelimiter)
	sharingSymbol := currency.NewPairWithDelimiter("BTCU", "SDT", currency.DashDelimiter)
	requested := map[string]currency.Pair{"LTCUSDT": unavailable, "BTCUSDT": sharingSymbol}
	for _, tc := range []struct {
		name   string
		listed currency.Pair
		symbol string
		exp    currency.Pair
		err    error
	}{
		{name: "the pair its orders were listed for", listed: currency.NewPair(currency.ETH, currency.USDT), symbol: "BTCUSDT", exp: currency.NewPair(currency.ETH, currency.USDT)},
		{name: "an available pair a requested pair shares its symbol with", symbol: "BTCUSDT", exp: currency.NewBTCUSDT()},
		{name: "a requested pair the available pairs lack", symbol: "LTCUSDT", exp: unavailable},
		{name: "neither an available nor a requested pair", symbol: "XRPUSDT", exp: currency.EMPTYPAIR, err: currency.ErrPairNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pair, err := ex.orderPair(tc.listed, tc.symbol, requested)
			require.ErrorIs(t, err, tc.err, "orderPair must return the expected error")
			assert.Equal(t, tc.exp, pair, "orderPair should return the listed pair, else the available pair, else the requested pair as requested")
		})
	}
}

func TestAppendListedOrder(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	orders := ex.appendListedOrder(nil, "1", currency.EMPTYPAIR, "NOTAPAIR", nil, func(currency.Pair) (order.Detail, error) {
		return order.Detail{OrderID: "1"}, nil
	})
	assert.Empty(t, orders, "an order of an unknown symbol should be left out")
	orders = ex.appendListedOrder(nil, "2", currency.EMPTYPAIR, "BTCUSDT", nil, func(currency.Pair) (order.Detail, error) {
		return order.Detail{OrderID: "2"}, errUnknownOrderStatus
	})
	assert.Equal(t, []order.Detail{{OrderID: "2"}}, orders, "an order with a value that cannot be converted should be kept")

	t.Run("an order of a requested pair the available pairs lack", func(t *testing.T) {
		t.Parallel()
		unavailable := currency.NewPairWithDelimiter("ltc", "usdt", currency.UnderscoreDelimiter)
		orders := ex.appendListedOrder(nil, "3", currency.EMPTYPAIR, "LTCUSDT", map[string]currency.Pair{"LTCUSDT": unavailable}, func(p currency.Pair) (order.Detail, error) {
			return order.Detail{OrderID: "3", Pair: p}, nil
		})
		assert.Equal(t, []order.Detail{{OrderID: "3", Pair: unavailable}}, orders, "an order of a requested pair the available pairs lack should be kept with that pair")
	})
}

func TestSpotOrderVars(t *testing.T) {
	t.Parallel()
	vars, err := spotOrderVars(SideSell, "FILLED", OrderTypeStopLossLimit, TimeInForceFillOrKill)
	require.NoError(t, err, "spotOrderVars must not error")
	assert.Equal(t, orderVars{side: order.Sell, status: order.Filled, orderType: order.StopLimit, timeInForce: order.FillOrKill}, vars, "spotOrderVars should convert every value")
	vars, err = spotOrderVars("", "", "", "")
	require.NoError(t, err, "spotOrderVars must not error for empty values")
	assert.Equal(t, orderVars{}, vars, "spotOrderVars should leave empty values unset")
	_, err = spotOrderVars("X", "X", "X", "X")
	assert.ErrorIs(t, err, errUnknownOrderStatus, "spotOrderVars should join the conversion errors")
	assert.ErrorIs(t, err, order.ErrUnrecognisedOrderType, "spotOrderVars should join the conversion errors")

	for orderType, expType := range spotOrderTypes {
		t.Run(string(orderType), func(t *testing.T) {
			t.Parallel()
			for side, expSide := range map[Side]order.Side{SideBuy: order.Buy, SideSell: order.Sell} {
				for status, expStatus := range orderStatuses {
					for tif, expTIF := range spotTimesInForce {
						t.Run(string(side)+" "+status+" "+string(tif), func(t *testing.T) {
							t.Parallel()
							vars, err := spotOrderVars(side, status, orderType, tif)
							require.NoErrorf(t, err, "spotOrderVars must not error for %s %s %s %s", side, status, orderType, tif)
							assert.Equalf(t, orderVars{side: expSide, status: expStatus, orderType: expType, timeInForce: expTIF}, vars,
								"spotOrderVars should convert %s %s %s %s", side, status, orderType, tif)
						})
					}
				}
			}
		})
	}
}

func TestSetFilledCost(t *testing.T) {
	t.Parallel()
	d := &order.Detail{Pair: currency.NewBTCUSDT()}
	setFilledCost(d, -1, 1)
	assert.Zero(t, d.Cost, "a negative quote amount, unavailable for some historical orders, should be left out")
	setFilledCost(d, 30, 0.5)
	assert.Equal(t, 30.0, d.Cost, "setFilledCost should set the cost")
	assert.Equal(t, currency.USDT, d.CostAsset, "setFilledCost should set the cost asset")
	assert.Equal(t, 60.0, d.AverageExecutedPrice, "setFilledCost should set the average price")
}

func TestSpotOrderDetail(t *testing.T) {
	t.Parallel()
	ex := &Exchange{Name: "test"}
	o := &TradeOrderResponse{
		OrderID: 5, ClientOrderID: "c", Price: 70000, OriginalQuantity: 1, ExecutedQuantity: 0.25, CumulativeQuoteQuantity: 17500,
		OriginalQuoteOrderQuantity: 0, Status: "PARTIALLY_FILLED", TimeInForce: TimeInForceGoodTillCancel, Type: OrderTypeLimitMaker,
		Side: SideBuy, Time: types.Time(time.UnixMilli(1794466395184)), UpdateTime: types.Time(time.UnixMilli(1794466395185)),
		StopPrice: 0,
	}
	d, err := ex.spotOrderDetail(o, currency.NewBTCUSDT())
	require.NoError(t, err, "spotOrderDetail must not error")
	assert.Equal(t, order.Detail{
		TimeInForce: order.PostOnly, Price: 70000, Amount: 1, ExecutedAmount: 0.25, RemainingAmount: 0.75, Cost: 17500,
		CostAsset: currency.USDT, AverageExecutedPrice: 70000, Exchange: "test", OrderID: "5", ClientOrderID: "c",
		Type: order.LimitMaker, Side: order.Buy, Status: order.PartiallyFilled, AssetType: asset.Spot,
		Date: time.UnixMilli(1794466395184), LastUpdated: time.UnixMilli(1794466395185), Pair: currency.NewBTCUSDT(),
	}, d, "spotOrderDetail should convert every field, the remaining amount included")

	t.Run("an IOC stop limit sell that expired after a partial fill above its limit price", func(t *testing.T) {
		t.Parallel()
		stopLimit := &TradeOrderResponse{
			OrderID: 12569099453, ClientOrderID: "s", Price: 66000.01, StopPrice: 67500.03, OriginalQuantity: 0.001, ExecutedQuantity: 0.0004,
			CumulativeQuoteQuantity: 26.800421, Status: "EXPIRED", TimeInForce: TimeInForceImmediateOrCancel, Type: OrderTypeStopLossLimit,
			Side: SideSell, Time: types.Time(time.UnixMilli(1794466395184)), UpdateTime: types.Time(time.UnixMilli(1794466395186)),
		}
		d, err := ex.spotOrderDetail(stopLimit, currency.NewBTCUSDT())
		require.NoError(t, err, "spotOrderDetail must not error")
		assert.Equal(t, order.Detail{
			TimeInForce: order.ImmediateOrCancel, Price: 66000.01, Amount: 0.001, TriggerPrice: 67500.03, ExecutedAmount: 0.0004, RemainingAmount: 0.0006,
			Cost: 26.800421, CostAsset: currency.USDT, AverageExecutedPrice: 67001.0525, Exchange: "test", OrderID: "12569099453", ClientOrderID: "s",
			Type: order.StopLimit, Side: order.Sell, Status: order.Expired, AssetType: asset.Spot,
			Date: time.UnixMilli(1794466395184), LastUpdated: time.UnixMilli(1794466395186), Pair: currency.NewBTCUSDT(),
		}, d, "spotOrderDetail should convert a stop limit sell's trigger price, side, time in force, remaining amount and average price")
	})

	for name, tc := range map[string]struct {
		reply string
		exp   order.Type
	}{
		"a trailing stop not yet tracking the price": {exp: order.TrailingStop, reply: `{"orderId":9,"origQty":"0.001","status":"NEW","timeInForce":"GTC","type":"STOP_LOSS","side":"SELL","stopPrice":"0.0","trailingDelta":1,"trailingTime":-1}`},
		"a trailing stop limit tracking the price":   {exp: order.TrailingStopLimit, reply: `{"orderId":9,"price":"59000","origQty":"0.001","status":"NEW","timeInForce":"GTC","type":"STOP_LOSS_LIMIT","side":"SELL","stopPrice":"60000","trailingDelta":1024,"trailingTime":1661236190512}`},
		"a trailing stop limit buy once filled":      {exp: order.TrailingStopLimit, reply: `{"orderId":9,"price":"61000","origQty":"0.001","executedQty":"0.001","cummulativeQuoteQty":"60.5","status":"FILLED","timeInForce":"GTC","type":"STOP_LOSS_LIMIT","side":"BUY","stopPrice":"60000","trailingDelta":1024,"trailingTime":1661236190512}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var trailing *TradeOrderResponse
			require.NoError(t, json.Unmarshal([]byte(tc.reply), &trailing), "the order must decode")
			d, err := ex.spotOrderDetail(trailing, currency.NewBTCUSDT())
			require.NoError(t, err, "spotOrderDetail must not error")
			assert.Equal(t, tc.exp, d.Type, "spotOrderDetail should report the order as a trailing stop")
		})
	}

	t.Run("a quote sized market buy", func(t *testing.T) {
		t.Parallel()
		market := &TradeOrderResponse{
			OrderID: 7, ClientOrderID: "q", OriginalQuantity: 0.0015, ExecutedQuantity: 0.0015, CumulativeQuoteQuantity: 99.75, OriginalQuoteOrderQuantity: 100.05,
			Status: "FILLED", TimeInForce: TimeInForceGoodTillCancel, Type: OrderTypeMarket, Side: SideBuy,
			Time: types.Time(time.UnixMilli(1794466395184)), UpdateTime: types.Time(time.UnixMilli(1794466395184)),
		}
		d, err := ex.spotOrderDetail(market, currency.NewBTCUSD())
		require.NoError(t, err, "spotOrderDetail must not error")
		assert.Equal(t, order.Detail{
			TimeInForce: order.GoodTillCancel, Amount: 0.0015, QuoteAmount: 100.05, ExecutedAmount: 0.0015, Cost: 99.75, CostAsset: currency.USD,
			AverageExecutedPrice: 66500, Exchange: "test", OrderID: "7", ClientOrderID: "q", Type: order.Market, Side: order.Buy,
			Status: order.Filled, AssetType: asset.Spot, Date: time.UnixMilli(1794466395184), LastUpdated: time.UnixMilli(1794466395184),
			Pair: currency.NewBTCUSD(),
		}, d, "spotOrderDetail should convert a quote sized market order's quote amount and cost asset")
	})

	t.Run("a fill or kill limit buy that expired with nothing filled", func(t *testing.T) {
		t.Parallel()
		unfilled := &TradeOrderResponse{
			OrderID: 8, ClientOrderID: "o", Price: 69000, OriginalQuantity: 0.5, Status: "EXPIRED", TimeInForce: TimeInForceFillOrKill,
			Type: OrderTypeLimit, Side: SideBuy, Time: types.Time(time.UnixMilli(1794466395184)), UpdateTime: types.Time(time.UnixMilli(1794466395184)),
		}
		d, err := ex.spotOrderDetail(unfilled, currency.NewBTCUSDT())
		require.NoError(t, err, "spotOrderDetail must not error")
		assert.Equal(t, order.Detail{
			TimeInForce: order.FillOrKill, Price: 69000, Amount: 0.5, RemainingAmount: 0.5, Exchange: "test", OrderID: "8", ClientOrderID: "o",
			Type: order.Limit, Side: order.Buy, Status: order.Expired, AssetType: asset.Spot, Date: time.UnixMilli(1794466395184),
			LastUpdated: time.UnixMilli(1794466395184), Pair: currency.NewBTCUSDT(),
		}, d, "spotOrderDetail should convert an unfilled order's time in force and leave its cost, cost asset and average price unset")
	})

	t.Run("a take profit limit buy priced to eight decimals and partly filled for under one USDT", func(t *testing.T) {
		t.Parallel()
		takeProfit := &TradeOrderResponse{
			OrderID: 9, ClientOrderID: "p", Price: 0.00000387, StopPrice: 0.00000383, OriginalQuantity: 400000, ExecutedQuantity: 160000,
			CumulativeQuoteQuantity: 0.61366784, Status: "PARTIALLY_FILLED", TimeInForce: TimeInForceGoodTillCancel, Type: OrderTypeTakeProfitLimit,
			Side: SideBuy, Time: types.Time(time.UnixMilli(1794466395184)), UpdateTime: types.Time(time.UnixMilli(1794466395187)),
		}
		d, err := ex.spotOrderDetail(takeProfit, currency.NewPair(currency.SHIB, currency.USDT))
		require.NoError(t, err, "spotOrderDetail must not error")
		assert.Equal(t, order.Detail{
			TimeInForce: order.GoodTillCancel, Price: 0.00000387, Amount: 400000, TriggerPrice: 0.00000383, ExecutedAmount: 160000, RemainingAmount: 240000,
			Cost: 0.61366784, CostAsset: currency.USDT, AverageExecutedPrice: 0.000003835424, Exchange: "test", OrderID: "9", ClientOrderID: "p",
			Type: order.TakeProfitLimit, Side: order.Buy, Status: order.PartiallyFilled, AssetType: asset.Spot,
			Date: time.UnixMilli(1794466395184), LastUpdated: time.UnixMilli(1794466395187), Pair: currency.NewPair(currency.SHIB, currency.USDT),
		}, d, "spotOrderDetail should keep the prices, cost and average price of a fill costing under one USDT to their last decimal")
	})

	t.Run("a limit sell cancelled after a partial fill in quantities to five decimals", func(t *testing.T) {
		t.Parallel()
		cancelled := &TradeOrderResponse{
			OrderID: 10, ClientOrderID: "b", Price: 64821.44, OriginalQuantity: 0.00123, ExecutedQuantity: 0.00011, CumulativeQuoteQuantity: 7.1303585,
			Status: "CANCELED", TimeInForce: TimeInForceGoodTillCancel, Type: OrderTypeLimit, Side: SideSell,
			Time: types.Time(time.UnixMilli(1794466395184)), UpdateTime: types.Time(time.UnixMilli(1794466395188)),
		}
		d, err := ex.spotOrderDetail(cancelled, currency.NewBTCUSDT())
		require.NoError(t, err, "spotOrderDetail must not error")
		assert.Equal(t, order.Detail{
			TimeInForce: order.GoodTillCancel, Price: 64821.44, Amount: 0.00123, ExecutedAmount: 0.00011, RemainingAmount: 0.00112, Cost: 7.1303585,
			CostAsset: currency.USDT, AverageExecutedPrice: 64821.44090909091, Exchange: "test", OrderID: "10", ClientOrderID: "b", Type: order.Limit,
			Side: order.Sell, Status: order.Cancelled, AssetType: asset.Spot, Date: time.UnixMilli(1794466395184),
			LastUpdated: time.UnixMilli(1794466395188), Pair: currency.NewBTCUSDT(),
		}, d, "spotOrderDetail should keep the amounts and cost of a partial fill to their last decimal")
	})

	t.Run("a quote sized market buy whose budget runs to eight decimals", func(t *testing.T) {
		t.Parallel()
		market := &TradeOrderResponse{
			OrderID: 11, ClientOrderID: "m", OriginalQuantity: 1327320, ExecutedQuantity: 1327320, CumulativeQuoteQuantity: 5.1234552,
			OriginalQuoteOrderQuantity: 5.12345678, Status: "FILLED", TimeInForce: TimeInForceGoodTillCancel, Type: OrderTypeMarket, Side: SideBuy,
			Time: types.Time(time.UnixMilli(1794466395184)), UpdateTime: types.Time(time.UnixMilli(1794466395184)),
		}
		d, err := ex.spotOrderDetail(market, currency.NewPair(currency.SHIB, currency.USDT))
		require.NoError(t, err, "spotOrderDetail must not error")
		assert.Equal(t, order.Detail{
			TimeInForce: order.GoodTillCancel, Amount: 1327320, QuoteAmount: 5.12345678, ExecutedAmount: 1327320, Cost: 5.1234552,
			CostAsset: currency.USDT, AverageExecutedPrice: 0.00000386, Exchange: "test", OrderID: "11", ClientOrderID: "m", Type: order.Market,
			Side: order.Buy, Status: order.Filled, AssetType: asset.Spot, Date: time.UnixMilli(1794466395184),
			LastUpdated: time.UnixMilli(1794466395184), Pair: currency.NewPair(currency.SHIB, currency.USDT),
		}, d, "spotOrderDetail should keep a quote sized order's quote amount to its last decimal")
	})

	t.Run("a limit buy that self-trade prevention expired after a partial fill", func(t *testing.T) {
		t.Parallel()
		binanceUS := &Exchange{Name: "Binanceus"}
		prevented := &TradeOrderResponse{
			OrderID: 12, ClientOrderID: "GCTstpTakerExpiry-7Kq2Wm9Zr4Lt8Vx", Price: 64821.45, OriginalQuantity: 0.00389, ExecutedQuantity: 0.00071,
			CumulativeQuoteQuantity: 46.0232225, Status: "EXPIRED_IN_MATCH", TimeInForce: TimeInForceGoodTillCancel, Type: OrderTypeLimit, Side: SideBuy,
			Time: types.Time(time.UnixMilli(1794466395184)), UpdateTime: types.Time(time.UnixMilli(1794466395189)),
			SelfTradePreventionMode: SelfTradePreventionModeExpireTaker, PreventedMatchID: 1, PreventedQuantity: 0.00318,
		}
		d, err := binanceUS.spotOrderDetail(prevented, currency.NewBTCUSDT())
		require.NoError(t, err, "spotOrderDetail must not error")
		assert.Equal(t, order.Detail{
			TimeInForce: order.GoodTillCancel, Price: 64821.45, Amount: 0.00389, ExecutedAmount: 0.00071, RemainingAmount: 0.00318, Cost: 46.0232225,
			CostAsset: currency.USDT, AverageExecutedPrice: 64821.44014084507, Exchange: "Binanceus", OrderID: "12",
			ClientOrderID: "GCTstpTakerExpiry-7Kq2Wm9Zr4Lt8Vx", Type: order.Limit, Side: order.Buy, Status: order.Expired, AssetType: asset.Spot,
			Date: time.UnixMilli(1794466395184), LastUpdated: time.UnixMilli(1794466395189), Pair: currency.NewBTCUSDT(),
		}, d, "spotOrderDetail should keep the exchange name and client order ID as sent and report all an expired order did not execute as remaining")
	})

	t.Run("orders a DECREMENT or TRANSFER taker prevented part of, at each status they can reach", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name            string
			status          string
			side            Side
			orderType       OrderType
			mode            SelfTradePreventionMode
			matchID         uint64
			iceberg         types.Number
			timeInForce     TimeInForce
			executed, quote types.Number
			remaining       float64
			expected        order.Detail
		}{
			{
				name: "a new iceberg limit buy prevented in the symbol's first prevented match", status: "NEW", side: SideBuy, orderType: OrderTypeLimit,
				mode: SelfTradePreventionModeDecrement, iceberg: 0.001, remaining: 0.004,
				expected: order.Detail{Type: order.Limit, Side: order.Buy, Status: order.New, TimeInForce: order.GoodTillCancel},
			},
			{
				name: "a partly filled limit buy", status: "PARTIALLY_FILLED", side: SideBuy, orderType: OrderTypeLimit, mode: SelfTradePreventionModeTransfer,
				matchID: 4, executed: 0.001, quote: 66.00001, remaining: 0.003,
				expected: order.Detail{Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel},
			},
			{
				name: "a filled limit buy", status: "FILLED", side: SideBuy, orderType: OrderTypeLimit, mode: SelfTradePreventionModeDecrement, matchID: 4,
				executed: 0.004, quote: 264.00004,
				expected: order.Detail{Type: order.Limit, Side: order.Buy, Status: order.Filled, TimeInForce: order.GoodTillCancel},
			},
			{
				name: "a cancelled limit buy", status: "CANCELED", side: SideBuy, orderType: OrderTypeLimit, mode: SelfTradePreventionModeTransfer, matchID: 4,
				executed: 0.001, quote: 66.00001, remaining: 0.005,
				expected: order.Detail{Type: order.Limit, Side: order.Buy, Status: order.Cancelled, TimeInForce: order.GoodTillCancel},
			},
			{
				name: "an IOC limit buy expired after a fill", status: "EXPIRED", side: SideBuy, orderType: OrderTypeLimit, mode: SelfTradePreventionModeDecrement,
				matchID: 4, timeInForce: TimeInForceImmediateOrCancel, executed: 0.001, quote: 66.00001, remaining: 0.005,
				expected: order.Detail{Type: order.Limit, Side: order.Buy, Status: order.Expired, TimeInForce: order.ImmediateOrCancel},
			},
			{
				name: "a new limit maker sell", status: "NEW", side: SideSell, orderType: OrderTypeLimitMaker, mode: SelfTradePreventionModeDecrement, matchID: 5,
				remaining: 0.004, expected: order.Detail{Type: order.LimitMaker, Side: order.Sell, Status: order.New, TimeInForce: order.PostOnly},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				d, err := ex.spotOrderDetail(&TradeOrderResponse{
					OrderID: 14, ClientOrderID: "d", Price: 66000.01, OriginalQuantity: 0.006, ExecutedQuantity: tc.executed, CumulativeQuoteQuantity: tc.quote,
					Status: tc.status, TimeInForce: cmp.Or(tc.timeInForce, TimeInForceGoodTillCancel), Type: tc.orderType, Side: tc.side,
					Time: types.Time(time.UnixMilli(1794466395184)), UpdateTime: types.Time(time.UnixMilli(1794466395190)), IsWorking: true, WorkingTime: 1794466395184,
					SelfTradePreventionMode: tc.mode, PreventedMatchID: tc.matchID, PreventedQuantity: 0.002, IcebergQuantity: tc.iceberg,
				}, currency.NewBTCUSDT())
				require.NoError(t, err, "spotOrderDetail must not error")
				expected := tc.expected
				expected.Price, expected.Amount, expected.ExecutedAmount, expected.RemainingAmount = 66000.01, 0.006, tc.executed.Float64(), tc.remaining
				expected.Exchange, expected.OrderID, expected.ClientOrderID, expected.AssetType = "test", "14", "d", asset.Spot
				expected.Date, expected.LastUpdated, expected.Pair = time.UnixMilli(1794466395184), time.UnixMilli(1794466395190), currency.NewBTCUSDT()
				if tc.executed > 0 {
					expected.Cost, expected.CostAsset, expected.AverageExecutedPrice = tc.quote.Float64(), currency.USDT, 66000.01
				}
				assert.Equal(t, expected, d, "spotOrderDetail should leave the prevented quantity out of the remaining amount only while the order is open or once it is filled")
			})
		}
	})

	t.Run("a filled order of each type leaves its prevented quantity out of the remaining amount", func(t *testing.T) {
		t.Parallel()
		for _, orderType := range []OrderType{
			OrderTypeLimit, OrderTypeLimitMaker, OrderTypeMarket, OrderTypeStopLoss, OrderTypeStopLossLimit, OrderTypeTakeProfit, OrderTypeTakeProfitLimit,
		} {
			t.Run(string(orderType), func(t *testing.T) {
				t.Parallel()
				var price, stopPrice types.Number
				switch orderType {
				case OrderTypeLimit, OrderTypeLimitMaker:
					price = 66000.01
				case OrderTypeStopLossLimit:
					price, stopPrice = 66000.01, 66000
				case OrderTypeTakeProfitLimit:
					price, stopPrice = 66000.01, 66000.02
				case OrderTypeStopLoss:
					stopPrice = 66000
				case OrderTypeTakeProfit:
					stopPrice = 66000.02
				}
				d, err := ex.spotOrderDetail(&TradeOrderResponse{
					OrderID: 15, ClientOrderID: "f", Price: price, StopPrice: stopPrice, OriginalQuantity: 0.006, ExecutedQuantity: 0.004,
					CumulativeQuoteQuantity: 264.00004, Status: "FILLED", TimeInForce: TimeInForceGoodTillCancel, Type: orderType, Side: SideBuy,
					Time:       types.Time(time.UnixMilli(1794466395184)),
					UpdateTime: types.Time(time.UnixMilli(1794466395192)), IsWorking: true, WorkingTime: 1794466395184,
					SelfTradePreventionMode: SelfTradePreventionModeDecrement, PreventedMatchID: 6, PreventedQuantity: 0.002,
				}, currency.NewBTCUSDT())
				require.NoError(t, err, "spotOrderDetail must not error")
				assert.Equal(t, order.Filled, d.Status, "spotOrderDetail should report the order filled")
				assert.Zero(t, d.RemainingAmount, "spotOrderDetail should report nothing remaining once an order whose executed and prevented quantities make up its quantity is filled")
			})
		}
	})

	t.Run("an untriggered stop loss limit sell keeps its whole quantity remaining", func(t *testing.T) {
		t.Parallel()
		d, err := ex.spotOrderDetail(&TradeOrderResponse{
			OrderID: 16, ClientOrderID: "u", Price: 64000.01, StopPrice: 64100.01, OriginalQuantity: 0.006, Status: "NEW", TimeInForce: TimeInForceGoodTillCancel,
			Type: OrderTypeStopLossLimit, Side: SideSell, Time: types.Time(time.UnixMilli(1794466395184)), UpdateTime: types.Time(time.UnixMilli(1794466395184)),
			WorkingTime: -1,
		}, currency.NewBTCUSDT())
		require.NoError(t, err, "spotOrderDetail must not error")
		assert.Equal(t, 0.006, d.RemainingAmount, "spotOrderDetail should report an order not yet working with its whole quantity remaining")
	})

	t.Run("a filled historical order whose quote total Binance.US reports as negative", func(t *testing.T) {
		t.Parallel()
		historical := &TradeOrderResponse{
			OrderID: 13, ClientOrderID: "h", Price: 10250.5, OriginalQuantity: 0.5, ExecutedQuantity: 0.5, CumulativeQuoteQuantity: -1,
			Status: "FILLED", TimeInForce: TimeInForceGoodTillCancel, Type: OrderTypeLimit, Side: SideSell,
			Time: types.Time(time.UnixMilli(1568937600000)), UpdateTime: types.Time(time.UnixMilli(1568937600000)),
		}
		d, err := ex.spotOrderDetail(historical, currency.NewBTCUSDT())
		require.NoError(t, err, "spotOrderDetail must not error")
		assert.Equal(t, order.Detail{
			TimeInForce: order.GoodTillCancel, Price: 10250.5, Amount: 0.5, ExecutedAmount: 0.5, Exchange: "test", OrderID: "13", ClientOrderID: "h",
			Type: order.Limit, Side: order.Sell, Status: order.Filled, AssetType: asset.Spot, Date: time.UnixMilli(1568937600000),
			LastUpdated: time.UnixMilli(1568937600000), Pair: currency.NewBTCUSDT(),
		}, d, "spotOrderDetail should leave the cost, cost asset and average price of an order without a quote total unset")
	})
}

func TestGetActiveOrders(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		skipUnlessLive(t, true)
		_, err := e.GetActiveOrders(t.Context(), &order.MultiOrderRequest{Type: order.AnyType, Side: order.AnySide, AssetType: asset.Spot, Pairs: currency.Pairs{spotTradablePair}})
		assert.NoError(t, err, "GetActiveOrders should not error")
	})

	ex := routedTestExchange(t, map[string]http.HandlerFunc{
		"GET /api/v3/openOrders":    reply(t, url.Values{"symbol": {"BTCUSDT"}}, `[{"symbol":"BTCUSDT","orderId":5,"origQty":"1","executedQty":"0.4","status":"PARTIALLY_FILLED","type":"LIMIT","side":"BUY","timeInForce":"GTC"}]`),
		"GET /api/v3/openOrderList": reply(t, url.Values{}, `[{"orderListId":9,"contingencyType":"OCO","listOrderStatus":"EXECUTING","symbol":"BTCUSDT"},{"orderListId":10,"contingencyType":"OTO","symbol":"BTCUSDT"}]`),
	})
	orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{currency.NewBTCUSDT()}})
	require.NoError(t, err, "GetActiveOrders must not error")
	require.Len(t, orders, 1, "GetActiveOrders must return the open order")
	assert.Equal(t, 0.6, orders[0].RemainingAmount, "GetActiveOrders should report the remaining amount")

	lists, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.OCO})
	require.NoError(t, err, "GetActiveOrders must not error for OCO order lists")
	require.Len(t, lists, 1, "GetActiveOrders must return the OCO order lists alone")
	assert.Equal(t, "list-9", lists[0].OrderID, "GetActiveOrders should identify an order list by its tagged ID")

	_, err = ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType})
	assert.ErrorIs(t, err, asset.ErrNotSupported, "GetActiveOrders should reject an asset other than spot")

	every := routedTestExchange(t, map[string]http.HandlerFunc{
		"GET /api/v3/openOrders": reply(t, url.Values{}, `[{"symbol":"BTCUSDT","orderId":5,"origQty":"1","executedQty":"0","status":"NEW","type":"LIMIT","side":"BUY","timeInForce":"GTC"},{"symbol":"ETHUSDT","orderId":6,"origQty":"2","executedQty":"0","status":"NEW","type":"LIMIT","side":"SELL","timeInForce":"GTC"}]`),
	})
	orders, err = every.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
	require.NoError(t, err, "GetActiveOrders must not error without pairs")
	require.Len(t, orders, 2, "GetActiveOrders must return every symbol's open orders without pairs")
	assert.True(t, orders[1].Pair.Equal(currency.NewPair(currency.ETH, currency.USDT)), "GetActiveOrders should give each order its symbol's pair")

	t.Run("one pair's open orders of the requested side and type", func(t *testing.T) {
		t.Parallel()
		ex := routedTestExchange(t, map[string]http.HandlerFunc{
			"GET /api/v3/openOrders": reply(t, url.Values{"symbol": {"BTCUSDT"}}, `[`+
				`{"symbol":"BTCUSDT","orderId":5,"price":"70000","origQty":"1","executedQty":"0","status":"NEW","type":"LIMIT","side":"SELL","timeInForce":"GTC"},`+
				`{"symbol":"BTCUSDT","orderId":6,"price":"60000","origQty":"1","executedQty":"0","status":"NEW","type":"LIMIT","side":"BUY","timeInForce":"GTC"},`+
				`{"symbol":"BTCUSDT","orderId":7,"price":"59000","stopPrice":"60000","origQty":"1","executedQty":"0","status":"NEW","type":"STOP_LOSS_LIMIT","side":"SELL","timeInForce":"GTC"}]`),
		})
		orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.Sell, Type: order.Limit, Pairs: currency.Pairs{currency.NewBTCUSDT()}})
		require.NoError(t, err, "GetActiveOrders must not error")
		require.Len(t, orders, 1, "GetActiveOrders must return the open orders of the requested side and type alone")
		assert.Equal(t, "5", orders[0].OrderID, "GetActiveOrders should return the open order of the requested side and type")
	})

	for side, exp := range map[order.Side][]string{
		order.Buy: {"5"}, order.Bid: {"5"}, order.Long: {"5"},
		order.Sell: {"6"}, order.Ask: {"6"}, order.Short: {"6"},
		order.AnySide: {"5", "6"},
	} {
		t.Run("open orders asked for as "+side.String(), func(t *testing.T) {
			t.Parallel()
			ex := routedTestExchange(t, map[string]http.HandlerFunc{
				"GET /api/v3/openOrders": reply(t, url.Values{"symbol": {"BTCUSDT"}}, `[`+
					`{"symbol":"BTCUSDT","orderId":4,"status":"NEW","type":"LIMIT","side":"BUY","time":1794300000000},`+
					`{"symbol":"BTCUSDT","orderId":5,"status":"NEW","type":"LIMIT","side":"BUY","time":1794400000000},`+
					`{"symbol":"BTCUSDT","orderId":6,"status":"NEW","type":"LIMIT","side":"SELL","time":1794400000001}]`),
			})
			req := &order.MultiOrderRequest{AssetType: asset.Spot, Side: side, Type: order.AnyType, Pairs: currency.Pairs{currency.NewBTCUSDT()}, StartTime: time.UnixMilli(1794380000000), EndTime: time.UnixMilli(1794466000000)}
			orders, err := ex.GetActiveOrders(t.Context(), req)
			require.NoError(t, err, "GetActiveOrders must not error")
			ids := make([]string, len(orders))
			for i := range orders {
				ids[i] = orders[i].OrderID
			}
			assert.Equal(t, exp, ids, "GetActiveOrders should return the window's orders of the side asked for, whichever name it has")
			assert.Equal(t, side, req.Side, "GetActiveOrders should leave the request's side as given")
		})
	}

	t.Run("a bare stop asked for as a bid", func(t *testing.T) {
		t.Parallel()
		ex := routedTestExchange(t, map[string]http.HandlerFunc{
			"GET /api/v3/openOrders": reply(t, url.Values{"symbol": {"BTCUSDT"}}, `[`+
				`{"symbol":"BTCUSDT","orderId":5,"status":"NEW","type":"STOP_LOSS_LIMIT","side":"BUY"},`+
				`{"symbol":"BTCUSDT","orderId":6,"status":"NEW","type":"STOP_LOSS_LIMIT","side":"SELL"},`+
				`{"symbol":"BTCUSDT","orderId":7,"status":"NEW","type":"LIMIT","side":"BUY"}]`),
		})
		orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.Bid, Type: order.Stop, Pairs: currency.Pairs{currency.NewBTCUSDT()}})
		require.NoError(t, err, "GetActiveOrders must not error")
		require.Len(t, orders, 1, "GetActiveOrders must return only the buy stop")
		assert.Equal(t, "5", orders[0].OrderID, "GetActiveOrders should match a bid to the buy stop")
	})

	for typ, exp := range map[order.Type]string{order.AnyType: "6", order.OCO: "list-6"} {
		t.Run("every symbol's open "+typ.String()+" orders of a window", func(t *testing.T) {
			t.Parallel()
			ex := routedTestExchange(t, map[string]http.HandlerFunc{
				"GET /api/v3/openOrders": reply(t, url.Values{}, `[`+
					`{"symbol":"BTCUSDT","orderId":5,"status":"NEW","type":"LIMIT","side":"BUY","time":1794300000000},`+
					`{"symbol":"ETHUSDT","orderId":6,"status":"NEW","type":"LIMIT","side":"BUY","time":1794400000000}]`),
				"GET /api/v3/openOrderList": reply(t, url.Values{}, `[`+
					`{"orderListId":5,"contingencyType":"OCO","listOrderStatus":"EXECUTING","symbol":"BTCUSDT","transactionTime":1794300000000},`+
					`{"orderListId":6,"contingencyType":"OCO","listOrderStatus":"EXECUTING","symbol":"ETHUSDT","transactionTime":1794400000000}]`),
			})
			orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: typ, StartTime: time.UnixMilli(1794380000000), EndTime: time.UnixMilli(1794466000000)})
			require.NoError(t, err, "GetActiveOrders must not error without pairs")
			require.Len(t, orders, 1, "GetActiveOrders must return the window's order alone")
			assert.Equal(t, exp, orders[0].OrderID, "GetActiveOrders should return the window's order")
		})
	}

	t.Run("an open order of a requested pair the available pairs lack, among pairs enough to list every symbol", func(t *testing.T) {
		t.Parallel()
		ex := routedTestExchange(t, map[string]http.HandlerFunc{
			"GET /api/v3/openOrders": reply(t, url.Values{}, `[{"symbol":"LTCUSDT","orderId":7,"origQty":"1","executedQty":"0","status":"NEW","type":"LIMIT","side":"BUY","timeInForce":"GTC"}]`),
		})
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSDT()}, false), "StorePairs must not error")
		requested := currency.NewPairWithDelimiter("LTC", "USDT", currency.DashDelimiter)
		bases := []currency.Code{currency.ETH, currency.BNB, currency.ADA, currency.XRP, currency.DOGE, currency.SOL, currency.TRX, currency.DOT, currency.BCH, currency.XLM, currency.LINK, currency.AVAX, currency.ATOM}
		pairs := make(currency.Pairs, 0, len(bases)+1)
		pairs = append(pairs, requested)
		for _, c := range bases {
			pairs = append(pairs, currency.NewPair(c, currency.USDT))
		}
		require.Len(t, pairs, openOrdersAllSymbolsFrom, "the request must hold enough pairs to list every symbol's open orders")
		orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType, Pairs: pairs})
		require.NoError(t, err, "GetActiveOrders must not error")
		require.Len(t, orders, 1, "GetActiveOrders must return the requested pair's open order")
		assert.True(t, orders[0].Pair.Equal(requested), "GetActiveOrders should give an open order of a requested pair that pair")
	})

	t.Run("an order list of a requested pair the available pairs lack", func(t *testing.T) {
		t.Parallel()
		ex := routedTestExchange(t, map[string]http.HandlerFunc{
			"GET /api/v3/openOrderList": reply(t, url.Values{}, `[{"orderListId":9,"contingencyType":"OCO","listOrderStatus":"EXECUTING","symbol":"LTCUSDT"},{"orderListId":10,"contingencyType":"OCO","listOrderStatus":"EXECUTING","symbol":"BTCUSDT"}]`),
		})
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSDT()}, false), "StorePairs must not error")
		requested := currency.NewPairWithDelimiter("LTC", "USDT", currency.DashDelimiter)
		lists, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.OCO, Pairs: currency.Pairs{requested}})
		require.NoError(t, err, "GetActiveOrders must not error for OCO order lists")
		require.Len(t, lists, 1, "GetActiveOrders must return the requested pair's order list alone")
		assert.True(t, lists[0].Pair.Equal(requested), "GetActiveOrders should give an order list of a requested pair that pair")
	})

	t.Run("every symbol's open orders, mixing requested and available pairs", func(t *testing.T) {
		t.Parallel()
		ex := routedTestExchange(t, map[string]http.HandlerFunc{
			"GET /api/v3/openOrders": reply(t, url.Values{}, `[`+
				`{"symbol":"LTCUSDT","orderId":7,"origQty":"1","executedQty":"0","status":"NEW","type":"LIMIT","side":"BUY","timeInForce":"GTC"},`+
				`{"symbol":"BTCUSDT","orderId":8,"origQty":"1","executedQty":"0","status":"NEW","type":"LIMIT","side":"BUY","timeInForce":"GTC"},`+
				`{"symbol":"ETHUSDT","orderId":9,"origQty":"1","executedQty":"0","status":"NEW","type":"LIMIT","side":"BUY","timeInForce":"GTC"},`+
				`{"symbol":"XRPUSDT","orderId":10,"origQty":"1","executedQty":"0","status":"NEW","type":"LIMIT","side":"BUY","timeInForce":"GTC"},`+
				`{"symbol":"LINKBTC","orderId":11,"origQty":"1","executedQty":"0","status":"NEW","type":"LIMIT","side":"BUY","timeInForce":"GTC"}]`),
		})
		available := currency.NewPairWithDelimiter("eth", "usdt", currency.UnderscoreDelimiter)
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSDT(), available, currency.NewPair(currency.LINK, currency.BTC)}, false), "StorePairs must not error")
		unavailable := currency.NewPairWithDelimiter("ltc", "usdt", currency.UnderscoreDelimiter)
		sharingSymbol := currency.NewPairWithDelimiter("BTCU", "SDT", currency.DashDelimiter)
		pairs := make(currency.Pairs, 0, openOrdersAllSymbolsFrom)
		pairs = append(pairs, unavailable, sharingSymbol, currency.NewPair(currency.ETH, currency.USDT))
		for _, c := range []currency.Code{currency.BNB, currency.ADA, currency.DOGE, currency.SOL, currency.TRX, currency.DOT, currency.BCH, currency.XLM, currency.LINK, currency.AVAX, currency.ATOM} {
			pairs = append(pairs, currency.NewPair(c, currency.USDT))
		}
		require.Len(t, pairs, openOrdersAllSymbolsFrom, "the request must hold enough pairs to list every symbol's open orders")
		orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType, Pairs: pairs})
		require.NoError(t, err, "GetActiveOrders must not error")
		require.Len(t, orders, 2, "GetActiveOrders must return the requested pairs' open orders alone")
		assert.Equal(t, "7", orders[0].OrderID, "GetActiveOrders should return the open order of the requested pair the available pairs lack")
		assert.Equal(t, unavailable, orders[0].Pair, "GetActiveOrders should give that order the pair as requested")
		assert.Equal(t, "9", orders[1].OrderID, "GetActiveOrders should return the open order of the requested available pair, leaving out an unrequested available pair's order and the available pair's order a requested pair shares a symbol with")
		assert.Equal(t, available, orders[1].Pair, "GetActiveOrders should give that order its available pair as stored")
	})

	t.Run("open orders listed pair by pair keep each pair as requested", func(t *testing.T) {
		t.Parallel()
		bySymbol := map[string]string{
			"BTCUSDT": `[{"symbol":"BTCUSDT","orderId":5,"origQty":"1","executedQty":"0","status":"NEW","type":"LIMIT","side":"BUY","timeInForce":"GTC"}]`,
			"LTCUSDT": `[{"symbol":"LTCUSDT","orderId":7,"origQty":"1","executedQty":"0","status":"NEW","type":"LIMIT","side":"BUY","timeInForce":"GTC"}]`,
		}
		ex := routedTestExchange(t, map[string]http.HandlerFunc{
			"GET /api/v3/openOrders": func(w http.ResponseWriter, r *http.Request) {
				body, ok := bySymbol[r.URL.Query().Get("symbol")]
				assert.True(t, ok, "openOrders should be requested for a requested pair's symbol")
				writeResponse(t, w, body)
			},
		})
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSDT()}, false), "StorePairs must not error")
		available := currency.NewPairWithDelimiter("btc", "usdt", currency.UnderscoreDelimiter)
		unavailable := currency.NewPairWithDelimiter("ltc", "usdt", currency.UnderscoreDelimiter)
		orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{available, unavailable}})
		require.NoError(t, err, "GetActiveOrders must not error")
		require.Len(t, orders, 2, "GetActiveOrders must return each requested pair's open order")
		assert.Equal(t, available, orders[0].Pair, "GetActiveOrders should give an open order listed for an available pair that pair as requested")
		assert.Equal(t, unavailable, orders[1].Pair, "GetActiveOrders should give an open order listed for a pair the available pairs lack that pair as requested")
	})

	for _, tc := range []struct {
		name          string
		pairs         currency.Pairs
		side          order.Side
		orderType     order.Type
		overWebsocket bool
	}{
		{name: "open orders without pairs", side: order.AnySide, orderType: order.AnyType},
		{name: "open orders for the empty pair", pairs: currency.Pairs{currency.EMPTYPAIR}, side: order.AnySide, orderType: order.AnyType},
		{name: "open limit buys over the WebSocket API", side: order.Buy, orderType: order.Limit, overWebsocket: true},
		{name: "OCO order lists without pairs", pairs: currency.Pairs{}, side: order.AnySide, orderType: order.OCO},
		{name: "OCO order lists for the empty pair over the WebSocket API", pairs: currency.Pairs{currency.EMPTYPAIR}, side: order.AnySide, orderType: order.OCO, overWebsocket: true},
		{name: "OCO order lists of sells over the WebSocket API", side: order.Sell, orderType: order.OCO, overWebsocket: true},
	} {
		t.Run(tc.name+", one of a symbol the available pairs lack", func(t *testing.T) {
			t.Parallel()
			open := `[{"symbol":"BTCUSDT","orderId":7,"origQty":"1","executedQty":"0","status":"NEW","type":"LIMIT","side":"BUY","timeInForce":"GTC"},{"symbol":"NEWCOINUSDT","orderId":8,"origQty":"1","executedQty":"0","status":"NEW","type":"LIMIT","side":"BUY","timeInForce":"GTC"}]`
			lists := `[{"orderListId":7,"contingencyType":"OCO","listOrderStatus":"EXECUTING","symbol":"BTCUSDT"},{"orderListId":8,"contingencyType":"OCO","listOrderStatus":"EXECUTING","symbol":"NEWCOINUSDT"}]`
			routes := map[string]http.HandlerFunc{"GET /api/v3/exchangeInfo": replyInTurn(t, url.Values{}, testRefusedExchangeInfo, testUnlistedExchangeInfo, testRefusedExchangeInfo)}
			if !tc.overWebsocket {
				routes["GET /api/v3/openOrders"], routes["GET /api/v3/openOrderList"] = reply(t, url.Values{}, open), reply(t, url.Values{}, lists)
			}
			ex := routedTestExchange(t, routes)
			if tc.overWebsocket {
				connectWebsocketAPI(t, ex, map[string]string{"openOrders.status": open, "openOrderLists.status": lists})
			}
			req := &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: tc.pairs, Side: tc.side, Type: tc.orderType}
			orders, err := ex.GetActiveOrders(t.Context(), req)
			require.ErrorIs(t, err, errAPIResponse, "GetActiveOrders must return the error fetching the pairs rather than leave an order out")
			assert.Empty(t, orders, "GetActiveOrders should return no orders with an error")
			orders, err = ex.GetActiveOrders(t.Context(), req)
			require.NoError(t, err, "GetActiveOrders must not error once it can fetch the pairs, which it requests once")
			require.Len(t, orders, 2, "GetActiveOrders must return every symbol's orders")
			assert.Equal(t, []string{"BTC-USDT", "NEWCOIN-USDT"}, []string{orders[0].Pair.String(), orders[1].Pair.String()}, "GetActiveOrders should give each order the pair Binance.US names for its symbol")
		})
	}

	t.Run("requested pairs the exchange cannot format", func(t *testing.T) {
		t.Parallel()
		_, err := new(Exchange).GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{currency.NewBTCUSDT()}})
		assert.ErrorIs(t, err, currency.ErrPairManagerNotInitialised, "GetActiveOrders should return the error formatting a requested pair")
	})

	t.Run("every request is made for one account", func(t *testing.T) {
		t.Parallel()
		assertOneAccount(t, []string{`[]`, `[]`}, func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetActiveOrders(ctx, &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)}})
			return err
		})
	})
}

func TestEveryPairBySymbol(t *testing.T) {
	t.Parallel()
	symbolOf := func(symbol *string) string { return *symbol }
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		skipUnlessLive(t, false)
		pairs, err := everyPairBySymbol(t.Context(), e, []string{"NOTASYMBOL"}, symbolOf)
		require.NoError(t, err, "everyPairBySymbol must not error")
		assert.Contains(t, pairs, "BTCUSDT", "everyPairBySymbol should return every pair Binance.US names when the available pairs lack one of the symbols")
	})

	t.Run("symbols the available pairs have", func(t *testing.T) {
		t.Parallel()
		ex := routedTestExchange(t, nil)
		disabled := currency.NewPairWithDelimiter("NEWCOIN", "USDT", currency.DashDelimiter)
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSDT(), disabled}, false), "StorePairs must not error")
		pairs, err := everyPairBySymbol(t.Context(), ex, []string{"BTCUSDT", "NEWCOINUSDT"}, symbolOf)
		require.NoError(t, err, "everyPairBySymbol must not error")
		assert.Equal(t, map[string]currency.Pair{"BTCUSDT": currency.NewBTCUSDT(), "NEWCOINUSDT": disabled}, pairs, "everyPairBySymbol should return the available pairs, enabled or not, without requesting any")
	})

	t.Run("symbols the available pairs lack", func(t *testing.T) {
		t.Parallel()
		ex := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/exchangeInfo": replyInTurn(t, url.Values{}, testUnlistedExchangeInfo, testRefusedExchangeInfo)})
		pairs, err := everyPairBySymbol(t.Context(), ex, []string{"BTCUSDT", "NOTASYMBOL", "NEWCOINUSDT", "OLDCOINUSD"}, symbolOf)
		require.NoError(t, err, "everyPairBySymbol must not error, and must request the pairs once")
		assert.Equal(t, map[string]currency.Pair{
			"BTCUSDT":     currency.NewPairWithDelimiter("BTC", "USDT", currency.DashDelimiter),
			"NEWCOINUSDT": currency.NewPairWithDelimiter("NEWCOIN", "USDT", currency.DashDelimiter),
			"OLDCOINUSD":  currency.NewPairWithDelimiter("OLDCOIN", "USD4", currency.DashDelimiter),
		}, pairs, "everyPairBySymbol should return every pair as Binance.US names it, trading or halted, and none for a symbol it lacks too")
	})

	t.Run("a cancelled context", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := everyPairBySymbol(ctx, routedTestExchange(t, nil), []string{"NEWCOINUSDT"}, symbolOf)
		assert.ErrorIs(t, err, context.Canceled, "everyPairBySymbol should request no pairs once its context is cancelled")
	})

	t.Run("an exchange without a pair format", func(t *testing.T) {
		t.Parallel()
		_, err := everyPairBySymbol(t.Context(), new(Exchange), []string{"NEWCOINUSDT"}, symbolOf)
		assert.ErrorIs(t, err, currency.ErrPairManagerNotInitialised, "everyPairBySymbol should return the error getting the pair format")
	})
}

func TestAppendOrderLists(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	orders := ex.appendOrderLists(nil, []OneCancelsTheOtherOrderResponse{
		{OrderListID: 1, ContingencyType: "OCO", ListOrderStatus: "EXECUTING", Symbol: "BTCUSDT"},
		{OrderListID: 2, ContingencyType: "OTO", ListOrderStatus: "EXECUTING", Symbol: "BTCUSDT"},
	}, nil)
	require.Len(t, orders, 1, "appendOrderLists must add the OCO order lists alone")
	assert.Equal(t, "list-1", orders[0].OrderID, "appendOrderLists should add an order list by its tagged ID")

	t.Run("an order list of a requested pair the available pairs lack", func(t *testing.T) {
		t.Parallel()
		requested := currency.NewPair(currency.LTC, currency.USDT)
		orders := ex.appendOrderLists([]order.Detail{{OrderID: "4"}}, []OneCancelsTheOtherOrderResponse{
			{OrderListID: 3, ContingencyType: "OCO", ListOrderStatus: "EXECUTING", Symbol: "LTCUSDT"},
		}, map[string]currency.Pair{"LTCUSDT": requested})
		require.Len(t, orders, 2, "appendOrderLists must add an order list of a requested pair after the orders it is given")
		assert.Equal(t, "4", orders[0].OrderID, "appendOrderLists should keep the orders it is given")
		assert.True(t, orders[1].Pair.Equal(requested), "appendOrderLists should give an order list of a requested pair that pair")
	})

	t.Run("order lists mixing requested and available pairs", func(t *testing.T) {
		t.Parallel()
		unavailable := currency.NewPairWithDelimiter("ltc", "usdt", currency.UnderscoreDelimiter)
		requested := map[string]currency.Pair{"LTCUSDT": unavailable, "BTCUSDT": currency.NewPairWithDelimiter("BTCU", "SDT", currency.DashDelimiter)}
		orders := ex.appendOrderLists(nil, []OneCancelsTheOtherOrderResponse{
			{OrderListID: 0, ContingencyType: "OCO", ListOrderStatus: "EXECUTING", Symbol: "BTCUSDT"},
			{OrderListID: 6, ContingencyType: "OCO", ListOrderStatus: "EXECUTING", Symbol: "LTCUSDT"},
			{OrderListID: 7, ContingencyType: "OCO", ListOrderStatus: "EXECUTING", Symbol: "XRPUSDT"},
		}, requested)
		require.Len(t, orders, 2, "appendOrderLists must leave out an order list of a symbol neither available nor requested")
		assert.Equal(t, []string{"list-0", "list-6"}, []string{orders[0].OrderID, orders[1].OrderID}, "appendOrderLists should add the order lists in their listed order")
		assert.Equal(t, currency.NewBTCUSDT(), orders[0].Pair, "appendOrderLists should give an order list its available pair, though a requested pair shares its symbol")
		assert.Equal(t, unavailable, orders[1].Pair, "appendOrderLists should give an order list of a requested pair the available pairs lack that pair as requested")
	})
}

func TestRequestedPairsBySymbol(t *testing.T) {
	t.Parallel()
	requested := currency.NewPairWithDelimiter("LTC", "USDT", currency.DashDelimiter)
	t.Run("pairs available or not", func(t *testing.T) {
		t.Parallel()
		lowerCase := currency.NewPairWithDelimiter("eth", "btc", currency.DashDelimiter)
		underscored := currency.NewPairWithDelimiter("Sol", "usd", currency.UnderscoreDelimiter)
		bySymbol, err := newWebsocketTestExchange(t).requestedPairsBySymbol(currency.Pairs{currency.NewBTCUSDT(), requested, lowerCase, underscored})
		require.NoError(t, err, "requestedPairsBySymbol must not error")
		assert.Equal(t, map[string]currency.Pair{"BTCUSDT": currency.NewBTCUSDT(), "LTCUSDT": requested, "ETHBTC": lowerCase, "SOLUSD": underscored}, bySymbol, "requestedPairsBySymbol should key each requested pair by its symbol, available or not")
	})
	t.Run("a pair it cannot format", func(t *testing.T) {
		t.Parallel()
		_, err := new(Exchange).requestedPairsBySymbol(currency.Pairs{requested})
		assert.ErrorIs(t, err, currency.ErrPairManagerNotInitialised, "requestedPairsBySymbol should return the error formatting a pair")
	})
}

func TestFilterOrders(t *testing.T) {
	t.Parallel()
	ex := &Exchange{Name: "test"}
	orders := []order.Detail{
		{Exchange: "test", OrderID: "1", Type: order.StopLimit, Side: order.Buy, AssetType: asset.Spot},
		{Exchange: "test", OrderID: "2", Type: order.Limit, Side: order.Buy, AssetType: asset.Spot},
	}
	filtered := ex.filterOrders(&order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.Stop}, orders)
	require.Len(t, filtered, 1, "a bare stop filter must keep the stop orders")
	assert.Equal(t, "1", filtered[0].OrderID, "a bare stop filter should keep the stop limit order")
	assert.Len(t, ex.filterOrders(&order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType}, orders), 2, "any type should keep every order")

	mixed := []order.Detail{
		{Exchange: "test", OrderID: "3", Type: order.StopLimit, Side: order.Sell, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot},
		{Exchange: "test", OrderID: "4", Type: order.StopLimit, Side: order.Buy, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot},
		{Exchange: "test", OrderID: "5", Type: order.StopLimit, Side: order.Sell, Pair: currency.NewPair(currency.LTC, currency.USD), AssetType: asset.Spot},
		{Exchange: "test", OrderID: "6", Type: order.Limit, Side: order.Sell, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot},
		{Exchange: "test", OrderID: "7", Type: order.Limit, Side: order.Buy, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot},
	}
	for _, tc := range []struct {
		name string
		typ  order.Type
		exp  string
	}{
		{name: "a type with the request's side and pairs", typ: order.Limit, exp: "6"},
		{name: "a bare stop type with the request's side and pairs", typ: order.Stop, exp: "3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			kept := ex.filterOrders(&order.MultiOrderRequest{AssetType: asset.Spot, Side: order.Sell, Type: tc.typ, Pairs: currency.Pairs{currency.NewBTCUSDT()}}, mixed)
			require.Len(t, kept, 1, "filterOrders must keep only the order of the requested type, side and pair")
			assert.Equal(t, tc.exp, kept[0].OrderID, "filterOrders should keep the order of the requested type, side and pair")
		})
	}

	forms := []order.Detail{
		{Exchange: "test", OrderID: "8", Type: order.StopLimit, Side: order.Sell, AssetType: asset.Spot},
		{Exchange: "test", OrderID: "9", Type: order.StopMarket, Side: order.Sell, AssetType: asset.Spot},
		{Exchange: "test", OrderID: "10", Type: order.TakeProfitLimit, Side: order.Sell, AssetType: asset.Spot},
		{Exchange: "test", OrderID: "11", Type: order.TakeProfitMarket, Side: order.Sell, AssetType: asset.Spot},
		{Exchange: "test", OrderID: "12", Type: order.Market, Side: order.Sell, AssetType: asset.Spot},
		{Exchange: "test", OrderID: "13", Type: order.TrailingStop, Side: order.Sell, AssetType: asset.Spot},
		{Exchange: "test", OrderID: "14", Type: order.TrailingStopLimit, Side: order.Sell, AssetType: asset.Spot},
	}
	for _, tc := range []struct {
		typ order.Type
		exp []string
	}{
		{typ: order.Stop, exp: []string{"8", "9", "13", "14"}},
		{typ: order.StopLimit, exp: []string{"8"}},
		{typ: order.StopMarket, exp: []string{"9"}},
		{typ: order.TrailingStop, exp: []string{"13"}},
		{typ: order.TrailingStopLimit, exp: []string{"14"}},
		{typ: order.TakeProfit, exp: []string{"10", "11"}},
	} {
		t.Run("a "+tc.typ.String()+" type keeps the orders it covers", func(t *testing.T) {
			t.Parallel()
			kept := ex.filterOrders(&order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: tc.typ}, forms)
			ids := make([]string, len(kept))
			for i := range kept {
				ids[i] = kept[i].OrderID
			}
			assert.Equal(t, tc.exp, ids, "filterOrders should keep only the orders the requested type covers")
		})
	}
}

func TestGetOrderHistory(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		skipUnlessLive(t, true)
		_, err := e.GetOrderHistory(t.Context(), &order.MultiOrderRequest{Type: order.AnyType, Side: order.AnySide, AssetType: asset.Spot, Pairs: currency.Pairs{spotTradablePair}, StartTime: time.Now().Add(-24 * time.Hour), EndTime: time.Now()})
		assert.NoError(t, err, "GetOrderHistory should not error")
	})

	start, end := time.UnixMilli(1794380000000), time.UnixMilli(1794466000000)
	ex := routedTestExchange(t, map[string]http.HandlerFunc{
		"GET /api/v3/allOrders": reply(t, url.Values{"symbol": {"BTCUSDT"}, "startTime": {"1794380000000"}, "endTime": {"1794466000000"}, "limit": {"1000"}},
			`[{"symbol":"BTCUSDT","orderId":5,"origQty":"1","executedQty":"1","cummulativeQuoteQty":"70000","status":"FILLED","type":"MARKET","side":"SELL","time":1794400000000}]`),
		"GET /api/v3/allOrderList": reply(t, url.Values{"startTime": {"1794380000000"}, "endTime": {"1794466000000"}, "limit": {"1000"}},
			`[{"orderListId":9,"contingencyType":"OCO","listOrderStatus":"ALL_DONE","symbol":"BTCUSDT","transactionTime":1794400000000}]`),
	})
	req := order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{currency.NewBTCUSDT()}, StartTime: start, EndTime: end}
	orders, err := ex.GetOrderHistory(t.Context(), &req)
	require.NoError(t, err, "GetOrderHistory must not error")
	require.Len(t, orders, 1, "GetOrderHistory must return the window's orders")
	assert.Equal(t, order.Filled, orders[0].Status, "GetOrderHistory should convert the orders")

	lists := req
	lists.Type = order.OCO
	orders, err = ex.GetOrderHistory(t.Context(), &lists)
	require.NoError(t, err, "GetOrderHistory must not error for OCO order lists")
	require.Len(t, orders, 1, "GetOrderHistory must return the window's order lists")
	assert.Equal(t, "list-9", orders[0].OrderID, "GetOrderHistory should identify an order list by its tagged ID")

	listFrom := req
	listFrom.FromOrderID = "list-9"
	_, err = ex.GetOrderHistory(t.Context(), &listFrom)
	assert.ErrorIs(t, err, errOrderListIDRequiresOCOType, "GetOrderHistory should reject an order list ID without the OCO type")
	noPairs := req
	noPairs.Pairs = nil
	_, err = ex.GetOrderHistory(t.Context(), &noPairs)
	assert.ErrorIs(t, err, currency.ErrCurrencyPairsEmpty, "GetOrderHistory should reject a request without pairs")
	futures := req
	futures.AssetType = asset.Futures
	_, err = ex.GetOrderHistory(t.Context(), &futures)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "GetOrderHistory should reject an asset other than spot")

	// Replies listing their most recent first, as the order list history does
	reversed := routedTestExchange(t, map[string]http.HandlerFunc{
		"GET /api/v3/allOrders":    reply(t, nil, `[{"symbol":"BTCUSDT","orderId":6,"origQty":"1","executedQty":"1","status":"FILLED","type":"MARKET","side":"SELL","time":1794400000001},{"symbol":"BTCUSDT","orderId":5,"origQty":"1","executedQty":"1","status":"FILLED","type":"MARKET","side":"SELL","time":1794400000000}]`),
		"GET /api/v3/allOrderList": reply(t, nil, `[{"orderListId":10,"contingencyType":"OCO","listOrderStatus":"ALL_DONE","symbol":"BTCUSDT","transactionTime":1794400000001},{"orderListId":9,"contingencyType":"OCO","listOrderStatus":"ALL_DONE","symbol":"BTCUSDT","transactionTime":1794400000000}]`),
	})
	orders, err = reversed.GetOrderHistory(t.Context(), &req)
	require.NoError(t, err, "GetOrderHistory must not error")
	require.Len(t, orders, 2, "GetOrderHistory must return the window's orders")
	assert.Equal(t, []string{"5", "6"}, []string{orders[0].OrderID, orders[1].OrderID}, "GetOrderHistory should put the orders in time order")
	orders, err = reversed.GetOrderHistory(t.Context(), &lists)
	require.NoError(t, err, "GetOrderHistory must not error for OCO order lists")
	require.Len(t, orders, 2, "GetOrderHistory must return the window's order lists")
	assert.Equal(t, []string{"list-9", "list-10"}, []string{orders[0].OrderID, orders[1].OrderID}, "GetOrderHistory should put the order lists in time order")

	for side, exp := range map[order.Side][]string{
		order.Buy: {"5"}, order.Bid: {"5"}, order.Long: {"5"},
		order.Sell: {"6"}, order.Ask: {"6"}, order.Short: {"6"},
		order.AnySide: {"5", "6"},
	} {
		t.Run("orders asked for as "+side.String(), func(t *testing.T) {
			t.Parallel()
			ex := routedTestExchange(t, map[string]http.HandlerFunc{
				"GET /api/v3/allOrders": reply(t, nil, `[`+
					`{"symbol":"BTCUSDT","orderId":5,"status":"FILLED","type":"LIMIT","side":"BUY","time":1794400000000},`+
					`{"symbol":"BTCUSDT","orderId":6,"status":"FILLED","type":"LIMIT","side":"SELL","time":1794400000001}]`),
			})
			request := req
			request.Side = side
			orders, err := ex.GetOrderHistory(t.Context(), &request)
			require.NoError(t, err, "GetOrderHistory must not error")
			ids := make([]string, len(orders))
			for i := range orders {
				ids[i] = orders[i].OrderID
			}
			assert.Equal(t, exp, ids, "GetOrderHistory should return the window's orders of the side asked for, whichever name it has")
			assert.Equal(t, side, request.Side, "GetOrderHistory should leave the request's side as given")
		})
	}

	for _, typ := range []order.Type{order.AnyType, order.OCO} {
		t.Run("an end alone is refused for "+typ.String(), func(t *testing.T) {
			t.Parallel()
			refusing := routedTestExchange(t, nil)
			_, err := refusing.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}, Side: order.AnySide, Type: typ, EndTime: time.UnixMilli(1794466000000)})
			assert.ErrorIs(t, err, common.ErrDateUnset, "GetOrderHistory should refuse an end alone without a request")
		})

		t.Run("a start alone is paged up to now for "+typ.String(), func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var windows [][2]time.Time
			page := func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				from, errFrom := strconv.ParseInt(r.URL.Query().Get("startTime"), 10, 64)
				to, errTo := strconv.ParseInt(r.URL.Query().Get("endTime"), 10, 64)
				if !assert.NoError(t, errFrom, "each request should carry a start time") || !assert.NoError(t, errTo, "each request should carry an end time") {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				windows = append(windows, [2]time.Time{time.UnixMilli(from), time.UnixMilli(to)})
				writeResponse(t, w, "[]")
			}
			paging := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/allOrders": page, "GET /api/v3/allOrderList": page})
			since := time.Now().Add(-30 * time.Hour).Truncate(time.Millisecond)
			_, err := paging.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}, Side: order.AnySide, Type: typ, StartTime: since})
			require.NoError(t, err, "GetOrderHistory must not error for a start alone")
			mu.Lock()
			defer mu.Unlock()
			require.Len(t, windows, 2, "GetOrderHistory must request a start alone a day at a time")
			assert.Equal(t, [2]time.Time{since, since.Add(24 * time.Hour)}, windows[0], "GetOrderHistory should request the start's first day first")
			assert.Equal(t, since.Add(24*time.Hour), windows[1][0], "GetOrderHistory should request the next day from where the first ended")
			assert.WithinDuration(t, time.Now(), windows[1][1], time.Minute, "GetOrderHistory should page a start alone up to the time of the request")
		})

		t.Run("an ID of 0 counts as none for "+typ.String(), func(t *testing.T) {
			t.Parallel()
			fromID, exp := "0", []string{"5", "6"}
			routes := map[string]http.HandlerFunc{"GET /api/v3/allOrders": reply(t, url.Values{"symbol": {"BTCUSDT"}, "startTime": {"1794380000000"}, "endTime": {"1794466000000"}, "limit": {"1000"}},
				`[{"symbol":"BTCUSDT","orderId":5,"origQty":"1","executedQty":"1","status":"FILLED","type":"LIMIT","side":"SELL","time":1794370000000,"updateTime":1794400000000},`+
					`{"symbol":"BTCUSDT","orderId":6,"origQty":"1","executedQty":"1","status":"FILLED","type":"LIMIT","side":"SELL","time":1794400000000,"updateTime":1794470000000}]`)}
			if typ == order.OCO {
				fromID, exp = "list-0", []string{"list-9", "list-10"}
				routes = map[string]http.HandlerFunc{"GET /api/v3/allOrderList": reply(t, url.Values{"startTime": {"1794380000000"}, "endTime": {"1794466000000"}, "limit": {"1000"}},
					`[{"orderListId":9,"contingencyType":"OCO","listOrderStatus":"ALL_DONE","symbol":"BTCUSDT","transactionTime":1794370000000},`+
						`{"orderListId":10,"contingencyType":"OCO","listOrderStatus":"ALL_DONE","symbol":"BTCUSDT","transactionTime":1794470000000}]`)}
			}
			orders, err := routedTestExchange(t, routes).GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}, Side: order.AnySide, Type: typ, FromOrderID: fromID, StartTime: start, EndTime: end})
			require.NoError(t, err, "GetOrderHistory must not error for an ID of 0")
			require.Len(t, orders, 2, "GetOrderHistory must return what Binance.US returns for the window")
			assert.Equal(t, exp, []string{orders[0].OrderID, orders[1].OrderID}, "GetOrderHistory should return each order whatever its times")
		})

		t.Run("an end alone from an order ID is one request from that ID for "+typ.String(), func(t *testing.T) {
			t.Parallel()
			until := time.UnixMilli(1794400000000)
			fromID := "8"
			routes := map[string]http.HandlerFunc{"GET /api/v3/allOrders": reply(t, url.Values{"symbol": {"BTCUSDT"}, "orderId": {"8"}, "limit": {"1000"}},
				`[{"symbol":"BTCUSDT","orderId":8,"origQty":"1","executedQty":"1","status":"FILLED","type":"MARKET","side":"SELL","time":1794400000000,"updateTime":1794400000001},`+
					`{"symbol":"BTCUSDT","orderId":9,"origQty":"1","executedQty":"1","status":"FILLED","type":"MARKET","side":"SELL","time":1794400000001}]`)}
			if typ == order.OCO {
				fromID = "list-8"
				routes = map[string]http.HandlerFunc{"GET /api/v3/allOrderList": reply(t, url.Values{"fromId": {"8"}, "limit": {"1000"}},
					`[{"orderListId":9,"contingencyType":"OCO","listOrderStatus":"ALL_DONE","symbol":"BTCUSDT","transactionTime":1794400000001},`+
						`{"orderListId":8,"contingencyType":"OCO","listOrderStatus":"ALL_DONE","symbol":"BTCUSDT","transactionTime":1794400000000}]`)}
			}
			orders, err := routedTestExchange(t, routes).GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}, Side: order.AnySide, Type: typ, FromOrderID: fromID, EndTime: until})
			require.NoError(t, err, "GetOrderHistory must not error for an end alone from an order ID")
			require.Len(t, orders, 1, "GetOrderHistory must return the orders from the ID up to the end alone")
			assert.Equal(t, fromID, orders[0].OrderID, "GetOrderHistory should return the order at the end")
		})

		t.Run("more than a page of orders from an order ID for "+typ.String(), func(t *testing.T) {
			t.Parallel()
			const count = 1001
			tag, idParam := "", "orderId"
			if typ == order.OCO {
				tag, idParam = "list-", "fromId"
			}
			exp := make([]string, count)
			for i := range exp {
				exp[i] = tag + strconv.Itoa(i+1)
			}
			page := func(w http.ResponseWriter, r *http.Request) {
				from, err := strconv.Atoi(r.URL.Query().Get(idParam))
				assert.NoError(t, err, "each request should carry an ID")
				var listed []string
				for i := from; i <= count && len(listed) < 1000; i++ {
					id, at := strconv.Itoa(i), strconv.FormatInt(1794400000000+int64(i), 10)
					listed = append(listed, `{"symbol":"BTCUSDT","orderId":`+id+`,"orderListId":`+id+`,"contingencyType":"OCO","listOrderStatus":"ALL_DONE","time":`+at+`,"transactionTime":`+at+`}`)
				}
				writeResponse(t, w, "["+strings.Join(listed, ",")+"]")
			}
			paging := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/allOrders": page, "GET /api/v3/allOrderList": page})
			orders, err := paging.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}, Side: order.AnySide, Type: typ, FromOrderID: exp[0]})
			require.NoError(t, err, "GetOrderHistory must not error from an order ID")
			got := make([]string, len(orders))
			for i := range orders {
				got[i] = orders[i].OrderID
			}
			assert.Equal(t, exp, got, "GetOrderHistory should return every order from the ID on")
		})

		t.Run("every request is made for one account for "+typ.String(), func(t *testing.T) {
			t.Parallel()
			// Two days of two pairs' orders take four requests, and of every symbol's order lists two
			replies := []string{`[]`, `[]`, `[]`, `[]`}
			if typ == order.OCO {
				replies = replies[:2]
			}
			assertOneAccount(t, replies, func(ctx context.Context, ex *Exchange) error {
				_, err := ex.GetOrderHistory(ctx, &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)}, Side: order.AnySide, Type: typ, StartTime: start, EndTime: start.Add(48 * time.Hour)})
				return err
			})
		})

		t.Run("every page from an order ID is requested for one account for "+typ.String(), func(t *testing.T) {
			t.Parallel()
			fromID := "8"
			if typ == order.OCO {
				fromID = "list-8"
			}
			listed := `{"symbol":"BTCUSDT","orderId":8,"orderListId":8,"status":"FILLED","type":"MARKET","side":"SELL","contingencyType":"OCO","listOrderStatus":"ALL_DONE"}`
			assertOneAccount(t, []string{"[" + listed + strings.Repeat(","+listed, 999) + "]", `[]`}, func(ctx context.Context, ex *Exchange) error {
				_, err := ex.GetOrderHistory(ctx, &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}, Side: order.AnySide, Type: typ, FromOrderID: fromID})
				return err
			})
		})

		t.Run("a start alone returns more than a page of orders within a day for "+typ.String(), func(t *testing.T) {
			t.Parallel()
			since := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
			const count = 1001
			exp := make([]string, count)
			for i := range exp {
				exp[i] = strconv.Itoa(i + 1)
				if typ == order.OCO {
					exp[i] = "list-" + exp[i]
				}
			}
			// Orders three seconds apart, a window listing up to limit of its oldest as Binance.US does, order lists most
			// recent first
			page := func(w http.ResponseWriter, r *http.Request) {
				from, errFrom := strconv.ParseInt(r.URL.Query().Get("startTime"), 10, 64)
				to, errTo := strconv.ParseInt(r.URL.Query().Get("endTime"), 10, 64)
				limit, errLimit := strconv.Atoi(r.URL.Query().Get("limit"))
				if !assert.NoError(t, errFrom, "each request should carry a start time") || !assert.NoError(t, errTo, "each request should carry an end time") || !assert.NoError(t, errLimit, "each request should carry a limit") {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				var listed []string
				for i := range count {
					at := since.Add(time.Duration(i) * 3 * time.Second).UnixMilli()
					if at < from || at > to || len(listed) == limit {
						continue
					}
					id, listedAt := strconv.Itoa(i+1), strconv.FormatInt(at, 10)
					if typ == order.OCO {
						listed = append(listed, `{"orderListId":`+id+`,"contingencyType":"OCO","listOrderStatus":"ALL_DONE","symbol":"BTCUSDT","transactionTime":`+listedAt+`}`)
					} else {
						listed = append(listed, `{"symbol":"BTCUSDT","orderId":`+id+`,"origQty":"1","executedQty":"1","status":"FILLED","type":"MARKET","side":"SELL","time":`+listedAt+`}`)
					}
				}
				if typ == order.OCO {
					slices.Reverse(listed)
				}
				writeResponse(t, w, "["+strings.Join(listed, ",")+"]")
			}
			paging := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/allOrders": page, "GET /api/v3/allOrderList": page})
			orders, err := paging.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}, Side: order.AnySide, Type: typ, StartTime: since})
			require.NoError(t, err, "GetOrderHistory must not error for a start alone")
			got := make([]string, len(orders))
			for i := range orders {
				got[i] = orders[i].OrderID
			}
			assert.Equal(t, exp, got, "GetOrderHistory should return every order from a start alone, in time order")
		})
	}

	t.Run("orders placed before the window or last updated after it are kept", func(t *testing.T) {
		t.Parallel()
		ex := routedTestExchange(t, map[string]http.HandlerFunc{
			"GET /api/v3/allOrders": reply(t, nil, `[`+
				`{"symbol":"BTCUSDT","orderId":14,"origQty":"1","executedQty":"1","status":"FILLED","type":"STOP_LOSS_LIMIT","side":"SELL","time":1794370000000,"updateTime":1794400000000},`+
				`{"symbol":"BTCUSDT","orderId":15,"origQty":"1","executedQty":"1","status":"FILLED","type":"STOP_LOSS_LIMIT","side":"BUY","time":1794400000000,"updateTime":1794400000000},`+
				`{"symbol":"BTCUSDT","orderId":16,"origQty":"1","executedQty":"1","status":"FILLED","type":"LIMIT","side":"SELL","time":1794400000000,"updateTime":1794400000000},`+
				`{"symbol":"BTCUSDT","orderId":17,"origQty":"1","executedQty":"1","status":"FILLED","type":"STOP_LOSS_LIMIT","side":"SELL","time":1794400000000,"updateTime":1794470000000}]`),
		})
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.Sell, Type: order.Stop, Pairs: currency.Pairs{currency.NewBTCUSDT()}, StartTime: start, EndTime: end})
		require.NoError(t, err, "GetOrderHistory must not error")
		require.Len(t, orders, 2, "GetOrderHistory must return the stop sells Binance.US returns for the window")
		assert.Equal(t, []string{"14", "17"}, []string{orders[0].OrderID, orders[1].OrderID}, "GetOrderHistory should keep a stop sell whichever of its times is in the window")
	})

	t.Run("order lists with a transaction time outside the window are kept", func(t *testing.T) {
		t.Parallel()
		ex := routedTestExchange(t, map[string]http.HandlerFunc{
			"GET /api/v3/allOrderList": reply(t, nil, `[`+
				`{"orderListId":13,"contingencyType":"OCO","listOrderStatus":"ALL_DONE","symbol":"BTCUSDT","transactionTime":1794370000000},`+
				`{"orderListId":14,"contingencyType":"OCO","listOrderStatus":"ALL_DONE","symbol":"LTCUSDT","transactionTime":1794400000000},`+
				`{"orderListId":15,"contingencyType":"OCO","listOrderStatus":"ALL_DONE","symbol":"BTCUSDT","transactionTime":1794470000000}]`),
		})
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.LTC, currency.USDT)}, false), "StorePairs must not error")
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.OCO, Pairs: currency.Pairs{currency.NewBTCUSDT()}, StartTime: start, EndTime: end})
		require.NoError(t, err, "GetOrderHistory must not error for OCO order lists")
		require.Len(t, orders, 2, "GetOrderHistory must return the requested pair's order lists Binance.US returns for the window")
		assert.Equal(t, []string{"list-13", "list-15"}, []string{orders[0].OrderID, orders[1].OrderID}, "GetOrderHistory should keep an order list from either side of the window")
	})

	t.Run("an order list of a requested pair the available pairs lack", func(t *testing.T) {
		t.Parallel()
		ex := routedTestExchange(t, map[string]http.HandlerFunc{
			"GET /api/v3/allOrderList": reply(t, nil, `[{"orderListId":11,"contingencyType":"OCO","listOrderStatus":"ALL_DONE","symbol":"LTCUSDT","transactionTime":1794400000000}]`),
		})
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSDT()}, false), "StorePairs must not error")
		requested := currency.NewPairWithDelimiter("LTC", "USDT", currency.DashDelimiter)
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.OCO, Pairs: currency.Pairs{requested}, StartTime: start, EndTime: end})
		require.NoError(t, err, "GetOrderHistory must not error")
		require.Len(t, orders, 1, "GetOrderHistory must return the requested pair's order list")
		assert.True(t, orders[0].Pair.Equal(requested), "GetOrderHistory should give an order list of a requested pair that pair")
	})

	t.Run("orders listed pair by pair keep each pair as requested", func(t *testing.T) {
		t.Parallel()
		window := url.Values{"startTime": {"1794380000000"}, "endTime": {"1794466000000"}, "limit": {"1000"}}
		bySymbol := map[string]http.HandlerFunc{
			"BTCUSDT": reply(t, url.Values{"symbol": {"BTCUSDT"}, "startTime": window["startTime"], "endTime": window["endTime"], "limit": window["limit"]},
				`[{"symbol":"BTCUSDT","orderId":12,"origQty":"1","executedQty":"1","status":"FILLED","type":"MARKET","side":"SELL","time":1794400000000}]`),
			"LTCUSDT": reply(t, url.Values{"symbol": {"LTCUSDT"}, "startTime": window["startTime"], "endTime": window["endTime"], "limit": window["limit"]},
				`[{"symbol":"LTCUSDT","orderId":13,"origQty":"1","executedQty":"1","status":"FILLED","type":"MARKET","side":"SELL","time":1794400000000}]`),
		}
		ex := routedTestExchange(t, map[string]http.HandlerFunc{
			"GET /api/v3/allOrders": func(w http.ResponseWriter, r *http.Request) {
				handler, ok := bySymbol[r.URL.Query().Get("symbol")]
				if !assert.True(t, ok, "allOrders should be requested for a requested pair's symbol") {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				handler(w, r)
			},
		})
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSDT()}, false), "StorePairs must not error")
		available := currency.NewPairWithDelimiter("btc", "usdt", currency.UnderscoreDelimiter)
		unavailable := currency.NewPairWithDelimiter("ltc", "usdt", currency.UnderscoreDelimiter)
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{available, unavailable}, StartTime: start, EndTime: end})
		require.NoError(t, err, "GetOrderHistory must not error")
		require.Len(t, orders, 2, "GetOrderHistory must return each requested pair's order")
		assert.Equal(t, available, orders[0].Pair, "GetOrderHistory should give an order listed for an available pair that pair as requested")
		assert.Equal(t, unavailable, orders[1].Pair, "GetOrderHistory should give an order listed for a pair the available pairs lack that pair as requested")
	})

	t.Run("every symbol's order lists, mixing requested and available pairs", func(t *testing.T) {
		t.Parallel()
		ex := routedTestExchange(t, map[string]http.HandlerFunc{
			"GET /api/v3/allOrderList": reply(t, nil, `[`+
				`{"orderListId":0,"contingencyType":"OCO","listOrderStatus":"ALL_DONE","symbol":"BTCUSDT","transactionTime":1794400000000},`+
				`{"orderListId":11,"contingencyType":"OCO","listOrderStatus":"ALL_DONE","symbol":"LTCUSDT","transactionTime":1794400000001},`+
				`{"orderListId":12,"contingencyType":"OCO","listOrderStatus":"ALL_DONE","symbol":"XRPUSDT","transactionTime":1794400000002}]`),
		})
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSDT()}, false), "StorePairs must not error")
		unavailable := currency.NewPairWithDelimiter("ltc", "usdt", currency.UnderscoreDelimiter)
		reciprocal := currency.NewPair(currency.USDT, currency.BTC)
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.OCO, Pairs: currency.Pairs{reciprocal, unavailable}, StartTime: start, EndTime: end})
		require.NoError(t, err, "GetOrderHistory must not error")
		require.Len(t, orders, 2, "GetOrderHistory must return the requested pairs' order lists alone")
		assert.Equal(t, []string{"list-0", "list-11"}, []string{orders[0].OrderID, orders[1].OrderID}, "GetOrderHistory should return the requested pairs' order lists in time order")
		assert.Equal(t, currency.NewBTCUSDT(), orders[0].Pair, "GetOrderHistory should give an order list its available pair, which the request's reciprocal pair matches")
		assert.Equal(t, unavailable, orders[1].Pair, "GetOrderHistory should give an order list of a requested pair the available pairs lack that pair as requested")
	})

	for name, req := range map[string]*order.MultiOrderRequest{
		"in a time window":                  {StartTime: start, EndTime: end},
		"from an order list ID":             {FromOrderID: "list-11"},
		"without a window or order list ID": {},
		"of sells":                          {Side: order.Sell},
	} {
		t.Run("every symbol's order lists "+name+", one of a symbol the available pairs lack", func(t *testing.T) {
			t.Parallel()
			ex := routedTestExchange(t, map[string]http.HandlerFunc{
				"GET /api/v3/allOrderList": reply(t, nil, `[`+
					`{"orderListId":11,"contingencyType":"OCO","listOrderStatus":"ALL_DONE","symbol":"BTCUSDT","transactionTime":1794400000000},`+
					`{"orderListId":12,"contingencyType":"OCO","listOrderStatus":"ALL_DONE","symbol":"OLDCOINUSD","transactionTime":1794400000001}]`),
				"GET /api/v3/exchangeInfo": replyInTurn(t, url.Values{}, testRefusedExchangeInfo, testUnlistedExchangeInfo, testRefusedExchangeInfo),
			})
			req.AssetType, req.Side, req.Type, req.Pairs = asset.Spot, cmp.Or(req.Side, order.AnySide), order.OCO, currency.Pairs{currency.EMPTYPAIR}
			orders, err := ex.GetOrderHistory(t.Context(), req)
			require.ErrorIs(t, err, errAPIResponse, "GetOrderHistory must return the error fetching the pairs rather than leave an order list out")
			assert.Empty(t, orders, "GetOrderHistory should return no order lists with an error")
			orders, err = ex.GetOrderHistory(t.Context(), req)
			require.NoError(t, err, "GetOrderHistory must not error once it can fetch the pairs, which it requests once")
			require.Len(t, orders, 2, "GetOrderHistory must return every symbol's order lists")
			assert.Equal(t, []string{"BTC-USDT", "OLDCOIN-USD4"}, []string{orders[0].Pair.String(), orders[1].Pair.String()}, "GetOrderHistory should give each order list the pair Binance.US names for its symbol")
		})
	}

	t.Run("order lists of requested pairs the exchange cannot format", func(t *testing.T) {
		t.Parallel()
		ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "account-key", Secret: "account-secret"})
		_, err := new(Exchange).GetOrderHistory(ctx, &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.OCO, Pairs: currency.Pairs{currency.NewBTCUSDT()}, StartTime: start, EndTime: end})
		assert.ErrorIs(t, err, currency.ErrPairManagerNotInitialised, "GetOrderHistory should return the error formatting a requested pair")
	})
}

func TestPagedOrderHistory(t *testing.T) {
	t.Parallel()
	type record struct {
		id uint64
		at time.Time
	}
	timeOf := func(r *record) time.Time { return r.at }
	idOf := func(r *record) uint64 { return r.id }
	// capped fails a pager that keeps requesting pages, as capRequests does for the HTTP tests
	capped := func(fetchPage func(start, end time.Time) ([]record, error)) func(start, end time.Time) ([]record, error) {
		var calls int
		return func(start, end time.Time) ([]record, error) {
			calls++
			require.LessOrEqual(t, calls, 100, "pagedOrderHistory must not request more pages than any case needs")
			return fetchPage(start, end)
		}
	}

	var windows [][2]time.Time
	fetch := func(records []record) func(start, end time.Time) ([]record, error) {
		return func(start, end time.Time) ([]record, error) {
			windows = append(windows, [2]time.Time{start, end})
			var page []record
			for _, r := range records {
				if (start.IsZero() || !r.at.Before(start)) && (end.IsZero() || !r.at.After(end)) && len(page) < 2 {
					page = append(page, r)
				}
			}
			return page, nil
		}
	}
	base := time.UnixMilli(1794380000000)
	records := []record{{1, base}, {2, base.Add(time.Hour)}, {3, base.Add(2 * time.Hour)}, {4, base.Add(25 * time.Hour)}}

	got, err := pagedOrderHistory(base, base.Add(30*time.Hour), 0, 24*time.Hour, 2, capped(fetch(records)), timeOf, idOf)
	require.NoError(t, err, "pagedOrderHistory must not error")
	assert.Equal(t, records, got, "pagedOrderHistory should collect every record over spans and full pages once each")
	assert.Greater(t, len(windows), 2, "pagedOrderHistory should page within spans and across them")

	_, err = pagedOrderHistory(base.Add(time.Hour), base, 1, 24*time.Hour, 2, capped(fetch(records)), timeOf, idOf)
	assert.ErrorIs(t, err, common.ErrStartAfterEnd, "pagedOrderHistory should reject a reversed window")

	for _, tc := range []struct {
		name       string
		start, end time.Time
		exp        []record
	}{
		{name: "a window", start: base.Add(time.Hour), end: base.Add(2 * time.Hour), exp: records[1:3]},
		{name: "a start alone", start: base.Add(time.Hour), exp: records[1:]},
		{name: "an end alone", end: base.Add(time.Hour), exp: records[:2]},
	} {
		t.Run("a request from an order ID applies "+tc.name, func(t *testing.T) {
			t.Parallel()
			var requests int
			kept, err := pagedOrderHistory(tc.start, tc.end, 1, 24*time.Hour, len(records), func(start, end time.Time) ([]record, error) {
				requests++
				require.Equal(t, 1, requests, "pagedOrderHistory must ask for the orders from an order ID once")
				assert.True(t, start.IsZero() && end.IsZero(), "a request from an order ID should send no window")
				return slices.Clone(records), nil
			}, timeOf, idOf)
			require.NoError(t, err, "pagedOrderHistory must not error from an order ID")
			assert.Equal(t, tc.exp, kept, "a request from an order ID should apply the window to the records returned")
		})
	}

	// The order list history lists its most recent order lists first
	windows = nil
	descending := fetch(records)
	got, err = pagedOrderHistory(base, base.Add(30*time.Hour), 0, 24*time.Hour, 2, capped(func(start, end time.Time) ([]record, error) {
		page, err := descending(start, end)
		slices.Reverse(page)
		return page, err
	}), timeOf, idOf)
	require.NoError(t, err, "pagedOrderHistory must not error for pages in descending order")
	assert.Equal(t, records, got, "pagedOrderHistory should collect every record of pages in descending order once each, in time order")
	assert.LessOrEqual(t, len(windows), 8, "pagedOrderHistory should page descending records as few times as ascending ones")

	calls := 0
	_, err = pagedOrderHistory(time.Time{}, time.Time{}, 0, 24*time.Hour, 2, capped(func(time.Time, time.Time) ([]record, error) {
		calls++
		return nil, nil
	}), timeOf, idOf)
	require.NoError(t, err, "pagedOrderHistory must not error without a window")
	assert.Equal(t, 1, calls, "a request without a window should be one request")

	windows = nil
	within := base.Add(500 * time.Microsecond)
	_, err = pagedOrderHistory(base, within, 0, 24*time.Hour, 2, capped(fetch(records)), timeOf, idOf)
	require.NoError(t, err, "pagedOrderHistory must not error for a window within one millisecond")
	assert.Equal(t, [][2]time.Time{{base, within}}, windows, "a window within one millisecond should be one request for the window")

	// newest answers as a venue returning a window's most recent records would
	newest := func(records []record) func(start, end time.Time) ([]record, error) {
		return func(start, end time.Time) ([]record, error) {
			var page []record
			for i := len(records) - 1; i >= 0 && len(page) < 2; i-- {
				if r := records[i]; !r.at.Before(start) && !r.at.After(end) {
					page = append(page, r)
				}
			}
			return page, nil
		}
	}
	hourly := make([]record, 7)
	for i := range hourly {
		hourly[i] = record{uint64(i + 1), base.Add(time.Duration(i) * time.Hour)}
	}
	got, err = pagedOrderHistory(base, base.Add(30*time.Hour), 0, 24*time.Hour, 2, capped(newest(hourly)), timeOf, idOf)
	require.NoError(t, err, "pagedOrderHistory must not error for a venue returning a window's most recent records")
	assert.Equal(t, hourly, got, "pagedOrderHistory should page back through a span from its full first page's earliest record")

	crowded := []record{{1, base}, {2, base.Add(5 * time.Hour)}, {3, base.Add(5 * time.Hour)}, {4, base.Add(5 * time.Hour)}}
	got, err = pagedOrderHistory(base, base.Add(24*time.Hour), 0, 24*time.Hour, 2, capped(newest(crowded)), timeOf, idOf)
	require.NoError(t, err, "pagedOrderHistory must not error for a millisecond holding more records than a page")
	assert.Equal(t, []record{crowded[0], crowded[3], crowded[2]}, got, "pagedOrderHistory should page past a millisecond holding more records than a page, forward and back")

	edge := []record{{1, base}, {2, base.Add(2 * time.Hour)}, {3, base.Add(2 * time.Hour)}}
	windows = nil
	got, err = pagedOrderHistory(base, base.Add(2*time.Hour), 0, 24*time.Hour, 2, capped(fetch(edge)), timeOf, idOf)
	require.NoError(t, err, "pagedOrderHistory must not error for records in a span's last millisecond")
	assert.Equal(t, edge, got, "pagedOrderHistory should page the span's last millisecond from the millisecond before it")
	assert.Contains(t, windows, [2]time.Time{base.Add(2*time.Hour - time.Millisecond), base.Add(2 * time.Hour)}, "the span's last millisecond should be paged from the millisecond before it")

	t.Run("a start alone is paged up to now", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			since   time.Duration
			offsets []time.Duration
		}{
			{name: "over three spans", since: 50 * time.Hour, offsets: []time.Duration{0, time.Hour, 25 * time.Hour, 26 * time.Hour, 49 * time.Hour}},
			{name: "over two spans", since: 30 * time.Hour, offsets: []time.Duration{0, time.Hour, 2 * time.Hour, 25 * time.Hour, 29 * time.Hour}},
			{name: "within one span", since: time.Hour, offsets: []time.Duration{0, 10 * time.Minute, 20 * time.Minute, 30 * time.Minute, 40 * time.Minute}},
			{name: "within the current second", since: 250 * time.Millisecond, offsets: []time.Duration{0, 100 * time.Millisecond, 200 * time.Millisecond}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					// Off the bubble's whole second, where a clock read rounded to the second would differ
					time.Sleep(750*time.Millisecond + 123*time.Microsecond)
					now := time.Now()
					start := now.Add(-tc.since).Truncate(time.Millisecond)
					recent := make([]record, len(tc.offsets))
					for i, offset := range tc.offsets {
						recent[i] = record{uint64(i + 1), start.Add(offset)}
					}
					var requests int
					var earliestStart, latestEnd time.Time
					got, err := pagedOrderHistory(start, time.Time{}, 0, 24*time.Hour, 2, func(from, to time.Time) ([]record, error) {
						requests++
						require.LessOrEqual(t, requests, 100, "pagedOrderHistory must not request more pages than the window needs")
						require.LessOrEqual(t, to.Sub(from), 24*time.Hour, "pagedOrderHistory must request at most a day at a time")
						if earliestStart.IsZero() || from.Before(earliestStart) {
							earliestStart = from
						}
						if to.After(latestEnd) {
							latestEnd = to
						}
						var page []record
						for _, r := range recent {
							if !r.at.Before(from) && !r.at.After(to) && len(page) < 2 {
								page = append(page, r)
							}
						}
						return page, nil
					}, timeOf, idOf)
					require.NoError(t, err, "pagedOrderHistory must not error for a start alone")
					assert.Equal(t, recent, got, "pagedOrderHistory should return every record from a start alone up to now")
					assert.Equal(t, start, earliestStart, "pagedOrderHistory should page a start alone from the start")
					assert.Equal(t, now.Truncate(time.Millisecond), latestEnd, "pagedOrderHistory should page a start alone up to the millisecond of the request")
				})
			})
		}
	})

	t.Run("a start alone at the current time is one request", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			now := time.Now()
			var requests int
			got, err := pagedOrderHistory(now, time.Time{}, 0, 24*time.Hour, 2, func(time.Time, time.Time) ([]record, error) {
				requests++
				require.LessOrEqual(t, requests, 100, "pagedOrderHistory must not request more pages than the window needs")
				return []record{{1, now}}, nil
			}, timeOf, idOf)
			require.NoError(t, err, "pagedOrderHistory must not error for a start at the current time")
			assert.Equal(t, 1, requests, "a start at the current time should be one request")
			assert.Equal(t, []record{{1, now}}, got, "a start at the current time should return the record at that time")
			_, err = pagedOrderHistory(now.Add(time.Nanosecond), time.Time{}, 0, 24*time.Hour, 2, func(time.Time, time.Time) ([]record, error) {
				require.Fail(t, "pagedOrderHistory must not request a window starting after now")
				return nil, nil
			}, timeOf, idOf)
			assert.ErrorIs(t, err, common.ErrStartAfterTimeNow, "pagedOrderHistory should refuse a start a nanosecond after now")
		})
	})

	t.Run("a start alone earlier in the current millisecond is one request", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			time.Sleep(750*time.Millisecond + 123*time.Microsecond)
			start := time.Now().Add(-23 * time.Microsecond)
			var requests int
			got, err := pagedOrderHistory(start, time.Time{}, 0, 24*time.Hour, 2, func(time.Time, time.Time) ([]record, error) {
				requests++
				require.LessOrEqual(t, requests, 100, "pagedOrderHistory must not request more pages than the window needs")
				return []record{{1, start}}, nil
			}, timeOf, idOf)
			require.NoError(t, err, "pagedOrderHistory must not error for a start earlier in the current millisecond")
			assert.Equal(t, 1, requests, "a start earlier in the current millisecond should be one request")
			assert.Equal(t, []record{{1, start}}, got, "a start earlier in the current millisecond should return its record")
		})
	})

	t.Run("a window ending after now is paged to its end", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			time.Sleep(750*time.Millisecond + 123*time.Microsecond)
			now := time.Now()
			start, end := now.Add(-25*time.Hour).Truncate(time.Millisecond), now.Add(time.Hour).Truncate(time.Millisecond)
			var requests int
			var latestEnd time.Time
			_, err := pagedOrderHistory(start, end, 0, 24*time.Hour, 2, func(_, to time.Time) ([]record, error) {
				requests++
				require.LessOrEqual(t, requests, 100, "pagedOrderHistory must not request more pages than the window needs")
				if to.After(latestEnd) {
					latestEnd = to
				}
				return nil, nil
			}, timeOf, idOf)
			require.NoError(t, err, "pagedOrderHistory must not error for a window ending after now")
			assert.Equal(t, end, latestEnd, "pagedOrderHistory should page a window ending after now to its end")
		})
	})

	t.Run("an end alone is refused", func(t *testing.T) {
		t.Parallel()
		_, err := pagedOrderHistory(time.Time{}, base, 0, 24*time.Hour, 2, func(time.Time, time.Time) ([]record, error) {
			require.Fail(t, "pagedOrderHistory must not request a window with an end alone")
			return nil, nil
		}, timeOf, idOf)
		assert.ErrorIs(t, err, common.ErrDateUnset, "pagedOrderHistory should refuse an end alone")
	})

	t.Run("a start alone after now is refused", func(t *testing.T) {
		t.Parallel()
		_, err := pagedOrderHistory(time.Now().Add(time.Hour), time.Time{}, 0, 24*time.Hour, 2, func(time.Time, time.Time) ([]record, error) {
			require.Fail(t, "pagedOrderHistory must not request a window starting after now")
			return nil, nil
		}, timeOf, idOf)
		assert.ErrorIs(t, err, common.ErrStartAfterTimeNow, "pagedOrderHistory should refuse a start alone after now")
	})

	t.Run("order IDs differing only above 32 bits", func(t *testing.T) {
		t.Parallel()
		wide := []record{{7, base}, {1<<32 | 7, base.Add(time.Hour)}}
		var calls int
		got, err := pagedOrderHistory(base, base.Add(2*time.Hour), 0, 24*time.Hour, 2, func(start, end time.Time) ([]record, error) {
			calls++
			require.LessOrEqual(t, calls, 100, "pagedOrderHistory must not request more pages than the case needs")
			var page []record
			for _, r := range wide {
				if !r.at.Before(start) && !r.at.After(end) && len(page) < 2 {
					page = append(page, r)
				}
			}
			return page, nil
		}, timeOf, idOf)
		require.NoError(t, err, "pagedOrderHistory must not error")
		assert.Equal(t, wide, got, "pagedOrderHistory should keep each order whose ID differs from another's only above 32 bits")
	})
}

func TestOrdersFromID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		fromID   uint64
		held     []uint64
		newest   bool
		requests []uint64
		exp      []uint64
	}{
		{name: "one page", fromID: 5, held: []uint64{3, 5}, requests: []uint64{5}, exp: []uint64{5}},
		{name: "a last page with one order", fromID: 3, held: []uint64{3, 5, 9}, requests: []uint64{3, 6}, exp: []uint64{3, 5, 9}},
		{name: "a last page that is full", fromID: 3, held: []uint64{3, 5, 9, 12}, requests: []uint64{3, 6, 13}, exp: []uint64{3, 5, 9, 12}},
		{name: "pages listing their most recent first", fromID: 3, held: []uint64{3, 5, 9}, newest: true, requests: []uint64{3, 6}, exp: []uint64{5, 3, 9}},
		{name: "no ID", held: []uint64{3, 5, 9}, requests: []uint64{0}, exp: []uint64{3, 5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var requests []uint64
			orders, err := ordersFromID(tc.fromID, 2, func(fromID uint64) ([]uint64, error) {
				requests = append(requests, fromID)
				require.LessOrEqual(t, len(requests), len(tc.requests), "ordersFromID must not request more pages than the case needs")
				var page []uint64
				for _, id := range tc.held {
					if id >= fromID && len(page) < 2 {
						page = append(page, id)
					}
				}
				if tc.newest {
					slices.Reverse(page)
				}
				return page, nil
			}, func(id *uint64) uint64 { return *id })
			require.NoError(t, err, "ordersFromID must not error")
			assert.Equal(t, tc.exp, orders, "ordersFromID should return every order from the ID on once")
			assert.Equal(t, tc.requests, requests, "ordersFromID should request each page from the ID after the last page's highest")
		})
	}

	t.Run("a venue repeating orders", func(t *testing.T) {
		t.Parallel()
		pages := [][]uint64{{3, 5}, {5, 6}, {6, 7}, {6, 7}}
		var requests int
		orders, err := ordersFromID(3, 2, func(uint64) ([]uint64, error) {
			require.Less(t, requests, len(pages), "ordersFromID must stop once a page has no order from the ID it was requested from")
			requests++
			return pages[requests-1], nil
		}, func(id *uint64) uint64 { return *id })
		require.NoError(t, err, "ordersFromID must not error")
		assert.Equal(t, []uint64{3, 5, 6, 7}, orders, "ordersFromID should return a repeated order once")
	})

	t.Run("a failed page", func(t *testing.T) {
		t.Parallel()
		var requests int
		orders, err := ordersFromID(3, 2, func(fromID uint64) ([]uint64, error) {
			requests++
			require.LessOrEqual(t, requests, 2, "ordersFromID must request nothing after a page fails")
			if requests == 2 {
				return nil, errAPIResponse
			}
			return []uint64{fromID, fromID + 1}, nil
		}, func(id *uint64) uint64 { return *id })
		assert.ErrorIs(t, err, errAPIResponse, "ordersFromID should return a page's error")
		assert.Nil(t, orders, "ordersFromID should return no orders when a page fails, as they would look complete")
	})
}

func TestGetFeeByType(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	ex.SetCredentials(&accounts.Credentials{})
	ex.SkipAuthCheck = false
	feeBuilder := &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: currency.NewBTCUSDT(), PurchasePrice: 100, Amount: 2}
	fee, err := ex.GetFeeByType(t.Context(), feeBuilder)
	require.NoError(t, err, "GetFeeByType must not error")
	assert.Equal(t, exchange.OfflineTradeFee, feeBuilder.FeeType, "GetFeeByType should estimate trade fees offline without credentials")
	assert.InDelta(t, 0.2, fee, 1e-12, "GetFeeByType should return the offline estimate")
	_, err = ex.GetFeeByType(t.Context(), nil)
	assert.ErrorIs(t, err, common.ErrNilPointer, "GetFeeByType should reject a nil fee builder")
}

func TestGetFee(t *testing.T) {
	t.Parallel()
	ex := routedTestExchange(t, map[string]http.HandlerFunc{
		"GET /sapi/v1/asset/query/trading-fee": reply(t, url.Values{"symbol": {"BTCUSDT"}}, `[{"symbol":"BTCUSDT","makerCommission":"0.004","takerCommission":"0.006"}]`),
	})
	fee, err := ex.GetFee(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: currency.NewBTCUSDT(), PurchasePrice: 100, Amount: 2})
	require.NoError(t, err, "GetFee must not error")
	assert.InDelta(t, 1.2, fee, 1e-12, "GetFee should charge the taker rate, a fraction of the trade's value")
	fee, err = ex.GetFee(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: currency.NewBTCUSDT(), PurchasePrice: 100, Amount: 2, IsMaker: true})
	require.NoError(t, err, "GetFee must not error for a maker")
	assert.InDelta(t, 0.8, fee, 1e-12, "GetFee should charge a maker the maker rate")
	fee, err = ex.GetFee(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyDepositFee})
	require.NoError(t, err, "GetFee must not error for a deposit")
	assert.Zero(t, fee, "deposits should cost nothing")
	_, err = ex.GetFee(t.Context(), nil)
	assert.ErrorIs(t, err, common.ErrNilPointer, "GetFee should reject a nil fee builder")

	t.Run("through the shared exchange", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		fee, err := e.GetFee(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: currency.NewBTCUSDT(), PurchasePrice: 100, Amount: 2})
		require.NoError(t, err, "GetFee must not error")
		assert.GreaterOrEqual(t, fee, 0.0, "GetFee should not return a negative fee")
	})
}

func TestGetOfflineTradeFee(t *testing.T) {
	t.Parallel()
	assert.InDelta(t, 0.2, getOfflineTradeFee(100, 2), 1e-12, "getOfflineTradeFee should charge the worst case rate")
}

func TestTradeFeeRate(t *testing.T) {
	t.Parallel()
	ex := routedTestExchange(t, map[string]http.HandlerFunc{
		"GET /sapi/v1/asset/query/trading-fee": reply(t, nil, `[{"symbol":"ETHUSDT","makerCommission":"0.004","takerCommission":"0.006"}]`),
	})
	_, err := ex.tradeFeeRate(t.Context(), currency.NewBTCUSDT(), false)
	assert.ErrorIs(t, err, errTradeFeeNotFound, "tradeFeeRate should error when the pair's fee is not returned")
	_, err = ex.tradeFeeRate(t.Context(), currency.EMPTYPAIR, false)
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "tradeFeeRate should reject an empty pair")
}

func TestValidateAPICredentials(t *testing.T) {
	t.Parallel()
	ex := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/account": reply(t, nil, `{"balances":[]}`)})
	assert.NoError(t, ex.ValidateAPICredentials(t.Context(), asset.Spot), "ValidateAPICredentials should accept credentials that fetch balances")
	assert.ErrorIs(t, ex.ValidateAPICredentials(t.Context(), asset.Futures), asset.ErrNotSupported, "ValidateAPICredentials should reject an asset other than spot")
}

func TestGetHistoricCandles(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		skipUnlessLive(t, false)
		end := time.Now().Truncate(time.Hour)
		candles, err := e.GetHistoricCandles(t.Context(), spotTradablePair, asset.Spot, kline.OneHour, end.Add(-24*time.Hour), end)
		require.NoError(t, err, "GetHistoricCandles must not error")
		assert.NotEmpty(t, candles.Candles, "GetHistoricCandles should return the pair's candles")
	})

	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	ex := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/klines": func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "1h", r.URL.Query().Get("interval"), "the candles should be requested by the interval's name")
		writeResponse(t, w, `[[1793491200000,"1","2","0.5","1.5","10",1793494799999,"15",3,"5","7","0"],[1793494800000,"1.5","2.5","1","2","20",1793498399999,"40",4,"10","20","0"]]`)
	}})
	candles, err := ex.GetHistoricCandles(t.Context(), currency.NewBTCUSDT(), asset.Spot, kline.OneHour, start, start.Add(2*time.Hour))
	require.NoError(t, err, "GetHistoricCandles must not error")
	assert.Equal(t, []kline.Candle{
		{Time: start, Open: 1, High: 2, Low: 0.5, Close: 1.5, Volume: 10},
		{Time: start.Add(time.Hour), Open: 1.5, High: 2.5, Low: 1, Close: 2, Volume: 20},
	}, candles.Candles, "GetHistoricCandles should return the candles")
	_, err = ex.GetHistoricCandles(t.Context(), currency.NewBTCUSDT(), asset.Futures, kline.OneHour, start, start.Add(time.Hour))
	assert.Error(t, err, "GetHistoricCandles should reject an asset other than spot")
}

func TestGetHistoricCandlesExtended(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		skipUnlessLive(t, false)
		end := time.Now().Truncate(time.Hour)
		candles, err := e.GetHistoricCandlesExtended(t.Context(), spotTradablePair, asset.Spot, kline.OneHour, end.Add(-60*24*time.Hour), end)
		require.NoError(t, err, "GetHistoricCandlesExtended must not error")
		assert.NotEmpty(t, candles.Candles, "GetHistoricCandlesExtended should return the pair's candles")
	})

	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	const firstHours = `[[1793491200000,"1","2","0.5","1.5","10",1793494799999,"15",3,"5","7","0"],[1793494800000,"1.5","2.5","1","2","20",1793498399999,"40",4,"10","20","0"]]`
	exp := []kline.Candle{
		{Time: start, Open: 1, High: 2, Low: 0.5, Close: 1.5, Volume: 10},
		{Time: start.Add(time.Hour), Open: 1.5, High: 2.5, Low: 1, Close: 2, Volume: 20},
		{Time: start.Add(2 * time.Hour), Open: 2, High: 3, Low: 1.5, Close: 2.5, Volume: 30},
	}
	ex := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/klines": reply(t, nil, firstHours)})
	candles, err := ex.GetHistoricCandlesExtended(t.Context(), currency.NewBTCUSDT(), asset.Spot, kline.OneHour, start, start.Add(2*time.Hour))
	require.NoError(t, err, "GetHistoricCandlesExtended must not error")
	assert.Equal(t, exp[:2], candles.Candles, "GetHistoricCandlesExtended should return the candles")

	t.Run("window of two requests", func(t *testing.T) {
		t.Parallel()
		var requests atomic.Int32
		ex := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/klines": func(w http.ResponseWriter, r *http.Request) {
			if requests.Add(1) == 1 {
				assert.Equal(t, url.Values{"symbol": {"BTCUSDT"}, "interval": {"1h"}, "startTime": {"1793491200000"}, "endTime": {"1793498400000"}, "limit": {"2"}}, r.URL.Query(), "the first request should cover the first two hours")
				writeResponse(t, w, firstHours)
				return
			}
			assert.Equal(t, url.Values{"symbol": {"BTCUSDT"}, "interval": {"1h"}, "startTime": {"1793498400000"}, "endTime": {"1793502000000"}, "limit": {"2"}}, r.URL.Query(), "the second request should cover the last hour")
			writeResponse(t, w, `[[1793498400000,"2","3","1.5","2.5","30",1793501999999,"75",5,"15","37","0"]]`)
		}})
		ex.Features.Enabled.Kline.GlobalResultLimit = 2
		candles, err := ex.GetHistoricCandlesExtended(t.Context(), currency.NewBTCUSDT(), asset.Spot, kline.OneHour, start, start.Add(3*time.Hour))
		require.NoError(t, err, "GetHistoricCandlesExtended must not error")
		assert.Equal(t, exp, candles.Candles, "GetHistoricCandlesExtended should return the candles of both requests")
		assert.Equal(t, int32(2), requests.Load(), "GetHistoricCandlesExtended should ask for each part of the window once")
	})
}

func TestKlineCandles(t *testing.T) {
	t.Parallel()
	ex := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/klines": replyError(t, -1121, "Invalid symbol.")})
	_, err := ex.klineCandles(t.Context(), currency.NewBTCUSDT(), kline.OneHour, time.Time{}, time.Time{}, 1)
	assert.ErrorIs(t, err, currency.ErrPairNotFound, "klineCandles should return a failed request")
}

func TestUpdateOrderExecutionLimits(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		skipUnlessLive(t, false)
		require.NoError(t, e.UpdateOrderExecutionLimits(t.Context(), asset.Spot), "UpdateOrderExecutionLimits must not error")
		_, err := e.GetOrderExecutionLimits(asset.Spot, spotTradablePair)
		assert.NoError(t, err, "UpdateOrderExecutionLimits should store the enabled pair's limits")
	})

	ex := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/exchangeInfo": reply(t, url.Values{}, testExchangeInfo)})
	require.NoError(t, ex.UpdateOrderExecutionLimits(t.Context(), asset.Spot), "UpdateOrderExecutionLimits must not error")
	l, err := limits.GetOrderExecutionLimits(key.NewExchangeAssetPair(ex.Name, asset.Spot, currency.NewBTCUSDT()))
	require.NoError(t, err, "GetOrderExecutionLimits must not error")
	assert.Equal(t, 0.01, l.PriceStepIncrementSize, "UpdateOrderExecutionLimits should load the price filter")
	assert.ErrorIs(t, ex.UpdateOrderExecutionLimits(t.Context(), asset.Futures), asset.ErrNotSupported, "UpdateOrderExecutionLimits should reject an asset other than spot")
}

func TestNarrowPriceBand(t *testing.T) {
	t.Parallel()
	var mml limits.MinMaxLevel
	narrowPriceBand(&mml, 5, 0.2, 5)
	assert.Equal(t, limits.MinMaxLevel{MultiplierUp: 5, MultiplierDown: 0.2, AveragePriceMinutes: 5}, mml, "narrowPriceBand should take the first price band")
	narrowPriceBand(&mml, 1.2, 0.8, 5)
	assert.Equal(t, limits.MinMaxLevel{MultiplierUp: 1.2, MultiplierDown: 0.8, AveragePriceMinutes: 5}, mml, "narrowPriceBand should narrow to a narrower price band")
	narrowPriceBand(&mml, 4, 0.1, 5)
	assert.Equal(t, limits.MinMaxLevel{MultiplierUp: 1.2, MultiplierDown: 0.8, AveragePriceMinutes: 5}, mml, "narrowPriceBand should keep a band narrower than the next")
}

func TestFetchExchangeLimits(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		skipUnlessLive(t, false)
		l, err := e.FetchExchangeLimits(t.Context(), asset.Spot)
		require.NoError(t, err, "FetchExchangeLimits must not error")
		assert.NotEmpty(t, l, "FetchExchangeLimits should return the spot symbols' limits")
	})

	ex := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/exchangeInfo": reply(t, url.Values{}, testExchangeInfo)})
	l, err := ex.FetchExchangeLimits(t.Context(), asset.Spot)
	require.NoError(t, err, "FetchExchangeLimits must not error")
	require.Len(t, l, 2, "FetchExchangeLimits must return the limits of the symbols trading on the spot market")
	assert.Equal(t, limits.MinMaxLevel{
		Key:                     key.NewExchangeAssetPair(ex.Name, asset.Spot, currency.NewBTCUSDT()),
		MinPrice:                0.01,
		MaxPrice:                1000000,
		PriceStepIncrementSize:  0.01,
		MultiplierUp:            5,
		MultiplierDown:          0.1,
		AveragePriceMinutes:     5,
		MinimumBaseAmount:       0.00001,
		MaximumBaseAmount:       9000,
		AmountStepIncrementSize: 0.00001,
		MinNotional:             1,
		MaxIcebergParts:         10,
		MarketMaxQty:            40,
		MaxTotalOrders:          200,
		MaxAlgoOrders:           5,
	}, l[0], "FetchExchangeLimits should convert every filter")
	_, err = ex.FetchExchangeLimits(t.Context(), asset.Futures)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "FetchExchangeLimits should reject an asset other than spot")

	// Binance.US's TUSDUSDT, as exchangeInfo returned it on 2026-11-11, has both price band filters, which differ
	tusdusdt := `{"symbols":[{"symbol":"TUSDUSDT","status":"BREAK","baseAsset":"TUSD","baseAssetPrecision":8,"quoteAsset":"USDT","quotePrecision":8,"quoteAssetPrecision":8,"baseCommissionPrecision":8,"quoteCommissionPrecision":8,"orderTypes":["LIMIT","LIMIT_MAKER","MARKET","STOP_LOSS_LIMIT","TAKE_PROFIT_LIMIT"],"icebergAllowed":true,"ocoAllowed":true,"otoAllowed":false,"opoAllowed":false,"quoteOrderQtyMarketAllowed":true,"allowTrailingStop":true,"cancelReplaceAllowed":true,"amendAllowed":false,"pegInstructionsAllowed":false,"isSpotTradingAllowed":true,"isMarginTradingAllowed":false,"filters":[{"filterType":"PRICE_FILTER","minPrice":"0.00010000","maxPrice":"1000.00000000","tickSize":"0.00010000"},{"filterType":"PERCENT_PRICE","multiplierUp":"1.2","multiplierDown":"0.8","avgPriceMins":5},{"filterType":"LOT_SIZE","minQty":"1.00000000","maxQty":"900000.00000000","stepSize":"1.00000000"},{"filterType":"MIN_NOTIONAL","minNotional":"1.00000000","applyToMarket":true,"avgPriceMins":5},{"filterType":"ICEBERG_PARTS","limit":10},{"filterType":"MARKET_LOT_SIZE","minQty":"0.00000000","maxQty":"718.00000000","stepSize":"0.00000000"},{"filterType":"TRAILING_DELTA","minTrailingAboveDelta":10,"maxTrailingAboveDelta":2000,"minTrailingBelowDelta":10,"maxTrailingBelowDelta":2000},{"filterType":"PERCENT_PRICE_BY_SIDE","bidMultiplierUp":"1.05","bidMultiplierDown":"0.2","askMultiplierUp":"5","askMultiplierDown":"0.95","avgPriceMins":5},{"filterType":"MAX_NUM_ORDERS","maxNumOrders":200},{"filterType":"MAX_NUM_ALGO_ORDERS","maxNumAlgoOrders":5}],"permissions":[],"permissionSets":[["SPOT"]],"defaultSelfTradePreventionMode":"EXPIRE_MAKER","allowedSelfTradePreventionModes":["EXPIRE_TAKER","EXPIRE_MAKER","EXPIRE_BOTH"]}]}`
	both := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/exchangeInfo": reply(t, url.Values{}, tusdusdt)})
	l, err = both.FetchExchangeLimits(t.Context(), asset.Spot)
	require.NoError(t, err, "FetchExchangeLimits must not error")
	require.Len(t, l, 1, "FetchExchangeLimits must return the symbol's limits")
	assert.Equal(t, 1.2, l[0].MultiplierUp, "FetchExchangeLimits should take the lower of two price bands' upper multipliers")
	assert.Equal(t, 0.8, l[0].MultiplierDown, "FetchExchangeLimits should take the higher of two price bands' lower multipliers")
	assert.Equal(t, 1.0, l[0].MinNotional, "FetchExchangeLimits should take MIN_NOTIONAL's minimum notional")
}

func TestBoundedInt64(t *testing.T) {
	t.Parallel()
	assert.Equal(t, int64(5), boundedInt64(5), "boundedInt64 should keep a count that fits")
	assert.Equal(t, int64(math.MaxInt64), boundedInt64(math.MaxUint64), "boundedInt64 should cap a count that does not fit")
}

func TestGetServerTime(t *testing.T) {
	t.Parallel()
	serverTime, err := e.GetServerTime(t.Context(), asset.Spot)
	require.NoError(t, err, "GetServerTime must not error")
	assert.NotZero(t, serverTime, "GetServerTime should return the server time")
	_, err = e.GetServerTime(t.Context(), asset.Futures)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "GetServerTime should reject an asset other than spot")
	failing := routedTestExchange(t, map[string]http.HandlerFunc{"GET /api/v3/time": replyError(t, -1000, "An unknown error occurred while processing the request.")})
	_, err = failing.GetServerTime(t.Context(), asset.Spot)
	assert.ErrorIs(t, err, errAPIResponse, "GetServerTime should return the request's error")
}

func TestGetFuturesContractDetails(t *testing.T) {
	t.Parallel()
	_, err := new(Exchange).GetFuturesContractDetails(t.Context(), asset.Futures)
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetFuturesContractDetails should not be supported")
}

func TestGetLatestFundingRates(t *testing.T) {
	t.Parallel()
	_, err := new(Exchange).GetLatestFundingRates(t.Context(), nil)
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetLatestFundingRates should not be supported")
}

func TestGetCurrencyTradeURL(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	u, err := ex.GetCurrencyTradeURL(t.Context(), asset.Spot, currency.NewBTCUSDT())
	require.NoError(t, err, "GetCurrencyTradeURL must not error")
	assert.Equal(t, tradeBaseURL+"BTCUSDT", u, "GetCurrencyTradeURL should return the pair's trade page")
	_, err = ex.GetCurrencyTradeURL(t.Context(), asset.Spot, currency.EMPTYPAIR)
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetCurrencyTradeURL should reject an empty pair")
	_, err = ex.GetCurrencyTradeURL(t.Context(), asset.Futures, currency.NewBTCUSDT())
	assert.ErrorIs(t, err, asset.ErrNotSupported, "GetCurrencyTradeURL should reject an asset other than spot")
}

// testCoinInfo lists a coin with a default network before BTC, as a fee taken from the first default network is wrong
const testCoinInfo = `[{"coin":"ETH","networkList":[{"network":"ETH","coin":"ETH","isDefault":true,"depositEnable":true,"withdrawFee":"0.004"}]},` +
	`{"coin":"BTC","networkList":[{"network":"BNB","coin":"BTC","isDefault":false,"depositEnable":false,"withdrawFee":"0.0001"},` +
	`{"network":"BTC","coin":"BTC","isDefault":true,"depositEnable":true,"withdrawFee":"0.0005"}]},` +
	`{"coin":"XRP","networkList":[{"network":"XRP","coin":"XRP","isDefault":false,"depositEnable":true}]}]`

func TestGetAccountFundingHistory(t *testing.T) {
	t.Parallel()
	_, err := new(Exchange).GetAccountFundingHistory(t.Context())
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetAccountFundingHistory should not be supported")
}

func TestGetWithdrawalsHistory(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		skipUnlessLive(t, true)
		_, err := e.GetWithdrawalsHistory(t.Context(), currency.BTC, asset.Spot)
		assert.NoError(t, err, "GetWithdrawalsHistory should not error")
	})

	var full strings.Builder
	full.WriteByte('[')
	exp := make([]exchange.WithdrawalHistory, 0, fundingHistoryPageLimit+1)
	for i := range fundingHistoryPageLimit {
		if i > 0 {
			full.WriteByte(',')
		}
		full.WriteString(`{"id":"w` + strconv.Itoa(i) + `","amount":"0.1","transactionFee":"0.0005","coin":"BTC","status":6,"address":"addr","applyTime":"2026-11-12 08:00:00","network":"BTC"}`)
		exp = append(exp, exchange.WithdrawalHistory{
			Status: "Completed", TransferID: "w" + strconv.Itoa(i), Timestamp: time.Date(2026, 11, 12, 8, 0, 0, 0, time.UTC), Currency: "BTC",
			Amount: 0.1, Fee: 0.0005, TransferType: "withdrawal", CryptoToAddress: "addr", CryptoChain: "BTC",
		})
	}
	full.WriteByte(']')
	// An undocumented status is reported by its code
	exp = append(exp, exchange.WithdrawalHistory{
		Status: "9", TransferID: "last", Timestamp: time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC), Currency: "BTC",
		Amount: 1, Fee: 0.0005, TransferType: "withdrawal", CryptoToAddress: "addr", CryptoChain: "BTC",
	})
	ex := routedTestExchange(t, map[string]http.HandlerFunc{"GET /sapi/v1/capital/withdraw/history": func(w http.ResponseWriter, r *http.Request) {
		q := signedQuery(t, r)
		assert.Equal(t, "BTC", q.Get("coin"), "each page should be requested for the coin")
		assert.Equal(t, "1000", q.Get("limit"), "each page should be requested in full")
		if q.Get("offset") == "1000" {
			writeResponse(t, w, `[{"id":"last","amount":"1","transactionFee":"0.0005","coin":"BTC","status":9,"address":"addr","applyTime":"2026-11-12 09:00:00","network":"BTC"}]`)
			return
		}
		assert.Empty(t, q.Get("offset"), "the first page should start at the first record")
		writeResponse(t, w, full.String())
	}})
	history, err := ex.GetWithdrawalsHistory(t.Context(), currency.BTC, asset.Spot)
	require.NoError(t, err, "GetWithdrawalsHistory must not error")
	assert.Equal(t, exp, history, "GetWithdrawalsHistory should return every page's withdrawals in order")

	_, err = ex.GetWithdrawalsHistory(t.Context(), currency.EMPTYCODE, asset.Spot)
	assert.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetWithdrawalsHistory should require a coin")
	_, err = ex.GetWithdrawalsHistory(t.Context(), currency.BTC, asset.Futures)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "GetWithdrawalsHistory should reject an asset other than spot")

	t.Run("every request is made for one account", func(t *testing.T) {
		t.Parallel()
		assertOneAccount(t, []string{"[{}" + strings.Repeat(",{}", fundingHistoryPageLimit-1) + "]", `[]`}, func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetWithdrawalsHistory(ctx, currency.BTC, asset.Spot)
			return err
		})
	})
}

func TestWithdrawalStatusString(t *testing.T) {
	t.Parallel()
	for status, exp := range map[uint64]string{0: "Email sent", 1: "Cancelled", 2: "Awaiting approval", 3: "Rejected", 4: "Processing", 5: "Failure", 6: "Completed", 9: "9"} {
		t.Run(exp, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, withdrawalStatusString(status), "withdrawalStatusString should name status %d", status)
		})
	}
}

func TestGetDepositAddress(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		skipUnlessLive(t, true)
		_, err := e.GetDepositAddress(t.Context(), currency.BTC, "", "")
		assert.NoError(t, err, "GetDepositAddress should not error")
	})

	ex := routedTestExchange(t, map[string]http.HandlerFunc{
		"GET /sapi/v1/capital/deposit/address": reply(t, url.Values{"coin": {"XRP"}, "network": {"XRP"}}, `{"coin":"XRP","address":"rAddress","tag":"100345"}`),
	})
	addr, err := ex.GetDepositAddress(t.Context(), currency.XRP, "", "XRP")
	require.NoError(t, err, "GetDepositAddress must not error")
	assert.Equal(t, &deposit.Address{Address: "rAddress", Tag: "100345", Chain: "XRP"}, addr, "GetDepositAddress should return the address and its tag")
}

func TestWithdrawCryptocurrencyFunds(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		skipUnlessLive(t, true, canManipulateRealOrders)
		_, err := e.WithdrawCryptocurrencyFunds(t.Context(), &withdraw.Request{Exchange: e.Name, Currency: currency.BTC, Amount: 0.001, Type: withdraw.Crypto, Crypto: withdraw.CryptoRequest{Address: core.BitcoinDonationAddress, Chain: "BTC"}})
		assert.NoError(t, err, "WithdrawCryptocurrencyFunds should not error")
	})

	var withdrawals atomic.Int32
	ex := routedTestExchange(t, map[string]http.HandlerFunc{
		"POST /sapi/v1/capital/withdraw/apply": func(w http.ResponseWriter, r *http.Request) {
			withdrawals.Add(1)
			assert.Equal(t, url.Values{
				"coin": {"BTC"}, "network": {"BNB"}, "address": {core.BitcoinDonationAddress}, "addressTag": {"memo"}, "amount": {"0.01"}, "withdrawOrderId": {"mine"},
			}, signedQuery(t, r), "a withdrawal should be sent as requested, on the network its chain names")
			writeResponse(t, w, `{"id":"withdrawal-1"}`)
		},
	})
	req := &withdraw.Request{
		Exchange: ex.Name, Currency: currency.BTC, Amount: 0.01, Type: withdraw.Crypto, ClientOrderID: "mine",
		Crypto: withdraw.CryptoRequest{Address: core.BitcoinDonationAddress, AddressTag: "memo", Chain: "BNB"},
	}
	resp, err := ex.WithdrawCryptocurrencyFunds(t.Context(), req)
	require.NoError(t, err, "WithdrawCryptocurrencyFunds must not error")
	assert.Equal(t, "withdrawal-1", resp.ID, "WithdrawCryptocurrencyFunds should return the withdrawal ID")
	assert.Equal(t, int32(1), withdrawals.Load(), "WithdrawCryptocurrencyFunds should withdraw once")
	_, err = ex.WithdrawCryptocurrencyFunds(t.Context(), &withdraw.Request{})
	assert.Error(t, err, "WithdrawCryptocurrencyFunds should reject an invalid request")

	t.Run("a request without a chain is refused", func(t *testing.T) {
		t.Parallel()
		noChain := &withdraw.Request{Exchange: ex.Name, Currency: currency.BTC, Amount: 0.01, Type: withdraw.Crypto, Crypto: withdraw.CryptoRequest{Address: core.BitcoinDonationAddress}}
		_, err := routedTestExchange(t, nil).WithdrawCryptocurrencyFunds(t.Context(), noChain)
		assert.ErrorIs(t, err, errNetworkRequired, "WithdrawCryptocurrencyFunds should not choose the network")
	})

	t.Run("every request is made for one account", func(t *testing.T) {
		t.Parallel()
		assertOneAccount(t, []string{`{"id":"withdrawal-1"}`}, func(ctx context.Context, ex *Exchange) error {
			_, err := ex.WithdrawCryptocurrencyFunds(ctx, &withdraw.Request{Exchange: ex.Name, Currency: currency.BTC, Amount: 0.01, Type: withdraw.Crypto, Crypto: withdraw.CryptoRequest{Address: core.BitcoinDonationAddress, Chain: "BTC"}})
			return err
		})
	})
}

func TestWithdrawFiatFunds(t *testing.T) {
	t.Parallel()
	_, err := new(Exchange).WithdrawFiatFunds(t.Context(), &withdraw.Request{})
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "WithdrawFiatFunds should not be supported")
}

func TestWithdrawFiatFundsToInternationalBank(t *testing.T) {
	t.Parallel()
	_, err := new(Exchange).WithdrawFiatFundsToInternationalBank(t.Context(), &withdraw.Request{})
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "WithdrawFiatFundsToInternationalBank should not be supported")
}

func TestCoinInfo(t *testing.T) {
	t.Parallel()
	ex := routedTestExchange(t, map[string]http.HandlerFunc{"GET /sapi/v1/capital/config/getall": reply(t, url.Values{}, testCoinInfo)})
	coin, err := ex.coinInfo(t.Context(), currency.XRP)
	require.NoError(t, err, "coinInfo must not error")
	assert.True(t, coin.Coin.Equal(currency.XRP), "coinInfo should return the coin's information")
	_, err = ex.coinInfo(t.Context(), currency.LTC)
	assert.ErrorIs(t, err, currency.ErrCurrencyNotFound, "coinInfo should error for a coin Binance.US does not list")
	_, err = ex.coinInfo(t.Context(), currency.EMPTYCODE)
	assert.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "coinInfo should reject an empty coin")
}

func TestDefaultNetwork(t *testing.T) {
	t.Parallel()
	ex := routedTestExchange(t, map[string]http.HandlerFunc{"GET /sapi/v1/capital/config/getall": reply(t, nil, testCoinInfo)})
	network, err := ex.defaultNetwork(t.Context(), currency.BTC)
	require.NoError(t, err, "defaultNetwork must not error")
	assert.Equal(t, "BTC", network.Network, "defaultNetwork should return the coin's default network")
	_, err = ex.defaultNetwork(t.Context(), currency.XRP)
	assert.ErrorIs(t, err, errDefaultNetworkNotFound, "defaultNetwork should error for a coin without a default network")
}

func TestCryptocurrencyWithdrawalFee(t *testing.T) {
	t.Parallel()
	ex := routedTestExchange(t, map[string]http.HandlerFunc{"GET /sapi/v1/capital/config/getall": reply(t, nil, testCoinInfo)})
	fee, err := ex.cryptocurrencyWithdrawalFee(t.Context(), currency.BTC)
	require.NoError(t, err, "cryptocurrencyWithdrawalFee must not error")
	assert.Equal(t, 0.0005, fee, "cryptocurrencyWithdrawalFee should return the coin's default network fee, not another coin's")
	fee, err = ex.GetFee(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyWithdrawalFee, Pair: currency.NewBTCUSDT()})
	require.NoError(t, err, "GetFee must not error for a withdrawal")
	assert.Equal(t, 0.0005, fee, "GetFee should return the base coin's withdrawal fee")
}

func TestGetAvailableTransferChains(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		skipUnlessLive(t, true)
		chains, err := e.GetAvailableTransferChains(t.Context(), currency.BTC)
		require.NoError(t, err, "GetAvailableTransferChains must not error")
		assert.NotEmpty(t, chains, "GetAvailableTransferChains should return the coin's networks")
	})

	ex := routedTestExchange(t, map[string]http.HandlerFunc{"GET /sapi/v1/capital/config/getall": reply(t, nil, testCoinInfo)})
	chains, err := ex.GetAvailableTransferChains(t.Context(), currency.BTC)
	require.NoError(t, err, "GetAvailableTransferChains must not error")
	assert.Equal(t, []string{"BTC"}, chains, "GetAvailableTransferChains should return the networks deposits are enabled on")
	_, err = ex.GetAvailableTransferChains(t.Context(), currency.EMPTYCODE)
	assert.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetAvailableTransferChains should reject an empty coin")
}
