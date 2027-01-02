//go:build !mock_test_off

// This will build if build tag mock_test_off is not parsed and will try to mock
// all tests in _test.go
package bybit

import (
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/mock"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
)

var mockTests = true

func TestMain(m *testing.M) {
	// The fixtures record these pairs. Tests read them in parallel, so they are set once, before any test runs
	spotTradablePair = currency.NewBTCUSDT()
	usdtMarginedTradablePair = currency.NewPair(currency.NewCode("10000LADYS"), currency.USDT)
	usdcMarginedTradablePair = currency.NewPair(currency.ETH, currency.PERP)
	inverseTradablePair = currency.NewPair(currency.ADA, currency.USD)
	optionsTradablePair = currency.NewPairWithDelimiter(currency.BTC.String(), "26NOV24-92000-C", currency.DashDelimiter)
	// Local replies need no throttling, so the limits every exchange shares are lifted. The linear batch budget keeps its
	// size, over a window too short to wait for, as TestSendWebsocketBatchOrderRequest checks that a larger batch is
	// refused. Tests of the limits themselves build their own
	for epl := range rateLimits {
		rateLimits[epl] = request.NewRateLimitWithWeight(0, 0, 1)
	}
	rateLimits[wsCreateBatchOrderEPL] = request.GetRateLimiterWithWindowBudget(request.NewWindowBudget(time.Nanosecond, endpointBudgets[createBatchOrderEPL].requests), 1)
	e = new(Exchange)
	if err := setupMockExchange(e); err != nil {
		log.Fatalf("Bybit mock setup error: %s", err)
	}
	os.Exit(m.Run())
}

// setupMockExchange serves an exchange from the recorded responses in testdata/http.json, signing with placeholder
// credentials so authenticated endpoints run against their recorded responses too
func setupMockExchange(ex *Exchange) error {
	if err := testexch.Setup(ex); err != nil {
		return err
	}
	if err := testexch.MockHTTPInstance(withMockCredentials(ex)); err != nil {
		return err
	}
	// MockHTTPInstance turns the limits off, and the mock README's recording lines turn them back on for requests that
	// reach Bybit, so they are Bybit's own rather than the shared ones TestMain lifts
	request.WithLimiter(rateLimitDefinitions())(ex.Requester)
	for a, p := range map[asset.Item]currency.Pair{
		asset.Spot:                spotTradablePair,
		asset.USDTMarginedFutures: usdtMarginedTradablePair,
		asset.USDCMarginedFutures: usdcMarginedTradablePair,
		asset.CoinMarginedFutures: inverseTradablePair,
		asset.Options:             optionsTradablePair,
	} {
		if enabled, err := ex.CurrencyPairs.IsPairEnabled(p, a); err == nil && enabled {
			continue
		}
		available, err := ex.GetAvailablePairs(a)
		if err != nil {
			return err
		}
		if !available.Contains(p, true) {
			if err := ex.CurrencyPairs.StorePairs(a, append(available, p), false); err != nil {
				return err
			}
		}
		if err := ex.CurrencyPairs.EnablePair(a, p); err != nil {
			return err
		}
	}
	return nil
}

// testInstance returns a new exchange served from the recorded responses, for tests that need their own instance
func testInstance(tb testing.TB) *Exchange {
	tb.Helper()
	ex := new(Exchange)
	require.NoError(tb, setupMockExchange(ex), "setupMockExchange must not error")
	return ex
}

// TestSetupMockExchange checks that a recording, which turns the exchange's limits back on, is held to Bybit's
func TestSetupMockExchange(t *testing.T) {
	t.Parallel()
	ex := testInstance(t)
	require.NoError(t, ex.EnableRateLimiter(), "EnableRateLimiter must not error")
	synctest.Test(t, func(t *testing.T) { //nolint:thelper,nolintlint // false positive
		ctx := request.WithDelayNotAllowed(t.Context())
		require.NoError(t, ex.InitiateRateLimit(ctx, getCoinInfoEPL), "InitiateRateLimit must not hold back a recording's first request")
		assert.ErrorIs(t, ex.InitiateRateLimit(ctx, getCoinInfoEPL), request.ErrDelayNotAllowed, "InitiateRateLimit should hold back a request beyond Bybit's limit")
	})
}

// ensureTradablePairs is a no-op for mock tests, which use the fixed pairs their fixtures record
func ensureTradablePairs(testing.TB) {}

var writeTestPairsOnce = new(sync.Once)

// ensureWriteTestPairs keeps the fixed pairs on replay. While e records, a test that changes the account sends its live
// requests, which Bybit refuses for a delisted or expired pair, so it loads the pairs Bybit lists into e once, as a live
// run does, and sets each asset's test pair to its first enabled pair. They are loaded through an exchange of their own,
// which does not record, so loading them records nothing over the instrument listings replay reads
func ensureWriteTestPairs(tb testing.TB) {
	tb.Helper()
	if !e.HTTPRecording {
		return
	}
	writeTestPairsOnce.Do(func() {
		lister := new(Exchange)
		require.NoError(tb, testexch.Setup(lister), "Setup must not error")
		for k, u := range e.API.Endpoints.GetURLMap() {
			require.NoErrorf(tb, lister.API.Endpoints.SetRunningURL(k, u), "SetRunningURL must not error for %s", k)
		}
		require.NoError(tb, lister.UpdateTradablePairs(tb.Context()), "UpdateTradablePairs must not error")
		e.CurrencyPairs.Load(&lister.CurrencyPairs)
		setFirstEnabledPairs(tb)
	})
}

func testPairs() map[asset.Item]currency.Pair {
	return map[asset.Item]currency.Pair{
		asset.Spot:                spotTradablePair,
		asset.USDTMarginedFutures: usdtMarginedTradablePair,
		asset.USDCMarginedFutures: usdcMarginedTradablePair,
		asset.CoinMarginedFutures: inverseTradablePair,
		asset.Options:             optionsTradablePair,
	}
}

// TestEnsureWriteTestPairs checks that a write test keeps the fixed pairs on replay and, while e records, takes the pairs
// Bybit lists without recording the listings. It runs serially, as it changes the exchange and pairs every test shares
func TestEnsureWriteTestPairs(t *testing.T) {
	fixed := testPairs()
	ensureWriteTestPairs(t)
	assert.Equal(t, fixed, testPairs(), "ensureWriteTestPairs should keep the fixed pairs on replay")

	saved := new(currency.PairsManager)
	saved.Load(&e.CurrencyPairs)
	once := writeTestPairsOnce
	writeTestPairsOnce = new(sync.Once)
	t.Cleanup(func() {
		e.CurrencyPairs.Load(saved)
		writeTestPairsOnce = once
		spotTradablePair, usdtMarginedTradablePair, usdcMarginedTradablePair = fixed[asset.Spot], fixed[asset.USDTMarginedFutures], fixed[asset.USDCMarginedFutures]
		inverseTradablePair, optionsTradablePair = fixed[asset.CoinMarginedFutures], fixed[asset.Options]
	})

	// Bybit lists neither the fixed USDT margined pair nor the fixed option, nor the option the config enables, so the
	// listed option is enabled in its place
	instrument := func(symbol, base, quote string) string {
		return `{"symbol":"` + symbol + `","status":"Trading","baseCoin":"` + base + `","quoteCoin":"` + quote + `"}`
	}
	page := func(category string, instruments ...string) string {
		return `{"retCode":0,"retMsg":"OK","result":{"category":"` + category + `","list":[` + strings.Join(instruments, ",") + `],"nextPageCursor":""},"retExtInfo":{},"time":1765360800000}`
	}
	listings := map[string]string{
		"/v5/market/instruments-info?category=spot&limit=1000&status=Trading":                page("spot", instrument("ETHUSDT", "ETH", "USDT"), instrument("BTCUSDT", "BTC", "USDT")),
		"/v5/market/instruments-info?category=linear&limit=1000&status=Trading":              page("linear", instrument("ETHUSDT", "ETH", "USDT"), instrument("BTCUSDT", "BTC", "USDT"), instrument("ETHPERP", "ETH", "USDC"), instrument("BTCPERP", "BTC", "USDC")),
		"/v5/market/instruments-info?category=inverse&limit=1000&status=Trading":             page("inverse", instrument("ETHUSD", "ETH", "USD"), instrument("BTCUSD", "BTC", "USD")),
		"/v5/market/option-base-coins?underlyingType=0":                                      `{"retCode":0,"retMsg":"success","result":{"list":[{"baseCoin":"SOL","quoteCoin":"USDT","settleCoin":"USDT","hasSymbol":1,"underlyingType":0}]},"retExtInfo":{},"time":1765360800000}`,
		"/v5/market/instruments-info?baseCoin=SOL&category=option&limit=1000&status=Trading": page("option", instrument("SOL-11DEC26-140-C-USDT", "SOL", "USDT")),
	}
	venue := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply, ok := listings[r.URL.Path+"?"+r.URL.RawQuery]
		if !assert.Truef(t, ok, "The listing exchange should request only Bybit's instrument listings, not %s", r.URL) {
			http.Error(w, "unexpected request", http.StatusNotFound)
			return
		}
		_, err := io.WriteString(w, reply)
		assert.NoError(t, err, "WriteString should not error")
	}))
	t.Cleanup(venue.Close)

	sent := testexch.RequestsWhileRecording(t, e, map[string]func(*testing.T){
		"ensureWriteTestPairs": func(t *testing.T) { //nolint:thelper // A test the helper runs, not a helper
			require.NoError(t, e.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), venue.URL), "SetRunningURL must not error")
			ensureWriteTestPairs(t)
		},
	})
	assert.Empty(t, sent, "ensureWriteTestPairs should send no listing request through the recording exchange")
	exp := map[asset.Item]currency.Pair{
		asset.Spot:                currency.NewBTCUSDT(),
		asset.USDTMarginedFutures: currency.NewBTCUSDT(),
		asset.USDCMarginedFutures: currency.NewPair(currency.BTC, currency.PERP),
		asset.CoinMarginedFutures: currency.NewBTCUSD(),
		asset.Options:             currency.NewPair(currency.SOL, currency.NewCode("11DEC26-140-C-USDT")),
	}
	for a, p := range testPairs() {
		assert.Truef(t, exp[a].Equal(p), "ensureWriteTestPairs should set the %s test pair to its first enabled pair %s, not %s", a, exp[a], p)
	}
	available, err := e.GetAvailablePairs(asset.Spot)
	require.NoError(t, err, "GetAvailablePairs must not error")
	assert.Truef(t, available.Equal(currency.Pairs{currency.NewPair(currency.ETH, currency.USDT), currency.NewBTCUSDT()}), "ensureWriteTestPairs should load the listed spot pairs into e, not %s", available)
}

// TestSendsReplayInputs checks that the inputs only the fixtures answer are sent on replay but not while e records. It
// runs serially, as recording changes the exchange every test shares
func TestSendsReplayInputs(t *testing.T) {
	assert.True(t, sendsReplayInputs(e), "sendsReplayInputs should report that replay sends its inputs")
	sent := testexch.RequestsWhileRecording(t, e, map[string]func(*testing.T){
		"placeholder cursor": func(t *testing.T) { //nolint:thelper // A test the helper runs, not a helper
			if !sendsReplayInputs(e) {
				t.Skip("request carries a placeholder cursor")
			}
			_, err := e.GetOpenOrders(t.Context(), &OpenOrdersRequest{Category: cLinear, Symbol: "ETHUSDT", Limit: 2, Cursor: "page2"})
			assert.Error(t, err, "GetOpenOrders should be refused while recording")
		},
	})
	assert.Empty(t, sent, "A recording should send no replay input, so it cannot save Bybit's refusal over the reply replay reads")
}

// TestSkipWhileRecording checks that the tests which skip while e records, as they send the fixtures' IDs, send nothing
// then. It runs serially, as recording changes the exchange every test shares
func TestSkipWhileRecording(t *testing.T) {
	// The Cancel Event Quote and Place RWA Order tests reach their recording skip only when canManipulateRealOrders is set
	sent := testexch.RequestsWhileRecording(t, e, map[string]func(*testing.T){
		"CancelEventQuote":          TestCancelEventQuote,
		"GetEventActiveOrders":      TestGetEventActiveOrders,
		"GetEventOrderHistory":      TestGetEventOrderHistory,
		"GetEventPositionInfo":      TestGetEventPositionInfo,
		"GetEventSettlementRecords": TestGetEventSettlementRecords,
		"GetEventTradeHistory":      TestGetEventTradeHistory,
		"PlaceRealWorldAssetOrder":  TestPlaceRealWorldAssetOrder,
	})
	assert.Empty(t, sent, "A recording should send none of the fixtures' IDs, so it cannot save Bybit's reply to them over the reply replay reads")
}

// TestMockFixtureContentTypes checks that each recorded POST names the content type it is sent with, which
// mock.HTTPRecord reads to match a re-recorded request by its body or by its query string
func TestMockFixtureContentTypes(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("testdata/http.json")
	require.NoError(t, err, "ReadFile must not error")
	var fixtures mock.VCRMock
	require.NoError(t, json.Unmarshal(b, &fixtures), "Unmarshal must not error")
	for path, methods := range fixtures.Routes {
		for _, r := range methods[http.MethodPost] {
			// The Bybit Card asset record and reward requests that take parameters carry them in the query string and send
			// no body or content type
			if r.BodyParams == "" {
				assert.Emptyf(t, r.Headers["Content-Type"], "POST %s without a body should record no content type", path)
				continue
			}
			assert.Equalf(t, []string{"application/json"}, r.Headers["Content-Type"], "POST %s with body %s should record its content type", path, r.BodyParams)
		}
	}
}
