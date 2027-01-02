package bitfinex

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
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
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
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
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/logtest"
	testsubs "github.com/thrasher-corp/gocryptotrader/internal/testing/subscriptions"
	"github.com/thrasher-corp/gocryptotrader/portfolio/withdraw"
	"github.com/thrasher-corp/gocryptotrader/types"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

// testWrapperOrderID is the order the wrapper's mock order tests act on, the documented Submit Order example's, and
// testDerivativeOrderID a derivative order following it
const (
	testWrapperOrderID    = "1747566428"
	testDerivativeOrderID = "1747566430"
)

// testDerivativeNextFunding is the next funding event of the derivatives' recorded status
var testDerivativeNextFunding = time.UnixMilli(1792368000000)

// testHistoryStart starts the window the mock history tests ask for, which their fixtures were recorded with
var testHistoryStart = time.UnixMilli(1792022400000).UTC()

// storeTestPairs makes pairs an asset's available and its enabled ones
func storeTestPairs(t *testing.T, ex *Exchange, a asset.Item, pairs currency.Pairs) {
	t.Helper()
	for _, enabled := range []bool{false, true} {
		require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, pairs, enabled), "StorePairs must not error for %s, enabled %t", a, enabled)
	}
}

// newWrapperTestExchange returns an exchange named after the test, trading BTCUSD and ETHUSD on spot, BTCUSD on
// margin, funding USD, and trading the perpetual contracts BTCF0:USTF0, margined by USDT, and ETHF0:BTCF0, by bitcoin
func newWrapperTestExchange(t *testing.T) *Exchange {
	t.Helper()
	ex := newTestExchange(t)
	for a, pairs := range map[asset.Item]currency.Pairs{
		asset.Spot:                {currency.NewBTCUSD(), testETHUSD},
		asset.Margin:              {currency.NewBTCUSD()},
		asset.MarginFunding:       {testFundingUSD},
		asset.USDTMarginedFutures: {testDerivativePair},
		asset.CoinMarginedFutures: {testCoinMarginedPair},
	} {
		storeTestPairs(t, ex, a, pairs)
	}
	return ex
}

// liveOrderCode reports whether a wrapper order test takes its live code, which signs requests through shared as well
// as ex: always live, and in the mock build only while both record. A recording then gives ex shared's requester, as
// live exchanges share it, since Bitfinex refuses a nonce below the key's last. In the mock build it skips the test
// while only ex records, as the wrapper order tests guard shared and could send fixture order requests through ex. It
// must run before ex's websocket connects, as the connection's monitor signs reauthentication with ex's requester
func liveOrderCode(t *testing.T, shared, ex *Exchange) bool {
	t.Helper()
	require.False(t, ex.Websocket.IsConnected() || ex.Websocket.IsConnecting(), "liveOrderCode must run before ex's websocket connects")
	if !mockTests {
		return true
	}
	if ex.HTTPRecording && !shared.HTTPRecording {
		t.Skip("Only the test's own exchange is recording: also record the shared exchange, which the wrapper order tests check for credentials and order permission")
	}
	if !shared.HTTPRecording || !ex.HTTPRecording {
		return false
	}
	ex.Requester = shared.Requester
	return true
}

// historyWindow returns the window of length d a history test asks for: from the mock's recorded start, or up to the
// current minute live
func historyWindow(d time.Duration) (start, end time.Time) {
	if mockTests {
		return testHistoryStart, testHistoryStart.Add(d)
	}
	end = time.Now().UTC().Truncate(time.Minute)
	return end.Add(-d), end
}

// hourlyCandlesWindow returns the window a test of hourly candles asks for when funding's are among them: the day the
// mock records, or a week live, as a day can pass without a candle of 30-day funding
func hourlyCandlesWindow() (start, end time.Time) {
	start, end = historyWindow(24 * time.Hour)
	if !mockTests {
		start = end.AddDate(0, 0, -7)
	}
	return start, end
}

// testOrderRecord is an order a test server holds, which it sends as Bitfinex sends an order
type testOrderRecord struct {
	id, flags                               uint64
	symbol, orderType, status, meta         string
	amount, original, price, auxiliaryLimit float64
	// createdAt and updatedAt are the order's times as sent, 1678987199446 and 1678987199448 when not given
	createdAt, updatedAt string
}

// String returns the order as Bitfinex sends it, its meta data null when it has none
func (o *testOrderRecord) String() string {
	meta := o.meta
	if meta == "" {
		meta = "null"
	}
	createdAt, updatedAt := cmp.Or(o.createdAt, "1678987199446"), cmp.Or(o.updatedAt, "1678987199448")
	number := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	return `[` + strconv.FormatUint(o.id, 10) + `,null,null,"` + o.symbol + `",` + createdAt + `,` + updatedAt + `,` + number(o.amount) + `,` + number(o.original) +
		`,"` + o.orderType + `",null,null,null,` + strconv.FormatUint(o.flags, 10) + `,"` + o.status + `",null,null,` + number(o.price) + `,0,0,` + number(o.auxiliaryLimit) +
		`,null,null,null,0,0,null,null,null,"API>BFX",null,null,` + meta + `]`
}

// trade returns one of the order's trades as Bitfinex sends it among the account's. An order's own leave out its price
func (o *testOrderRecord) trade(id, at, amount string) string {
	return `[` + id + `,"` + o.symbol + `",` + at + `,` + strconv.FormatUint(o.id, 10) + `,` + amount + `,100,"` + o.orderType + `",100,1,-0.01,"USD",0]`
}

// testRecords returns records as a list Bitfinex sends
func testRecords(records ...string) string {
	return `[` + strings.Join(records, ",") + `]`
}

// testOrderRecords returns orders as a list Bitfinex sends
func testOrderRecords(orders []testOrderRecord) string {
	records := make([]string, len(orders))
	for i := range orders {
		records[i] = orders[i].String()
	}
	return testRecords(records...)
}

// orderIDs returns the IDs of orders, in the order given
func orderIDs(orders []order.Detail) []string {
	ids := make([]string, len(orders))
	for i := range orders {
		ids[i] = orders[i].OrderID
	}
	return ids
}

// newOrderUpdateTestExchange returns an exchange whose open orders are those given, which it looks up by ID, and the
// order updates it sends, decoded, in the order sent
func newOrderUpdateTestExchange(t *testing.T, open ...testOrderRecord) (ex *Exchange, updates func() []map[string]any) {
	t.Helper()
	var mu sync.Mutex
	var sent []map[string]any
	ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req), "Decoding the request should not error") {
			http.Error(w, "undecodable", http.StatusBadRequest)
			return
		}
		body := `[]`
		switch r.URL.Path {
		case "/v2/auth/r/orders":
			ids, ok := req["id"].([]any)
			if !assert.True(t, ok && len(ids) == 1, "an order lookup should name one order") {
				http.Error(w, "no order named", http.StatusBadRequest)
				return
			}
			for i := range open {
				if ids[0] == float64(open[i].id) {
					body = `[` + open[i].String() + `]`
				}
			}
		case "/v2/auth/w/order/update":
			mu.Lock()
			sent = append(sent, req)
			mu.Unlock()
			id, _ := req["id"].(float64)
			body = `[1678988263842,"ou-req",null,null,[` + strconv.FormatFloat(id, 'f', -1, 64) + `],null,"SUCCESS","Submitting update"]`
		default:
			http.Error(w, "unexpected path", http.StatusNotFound)
			assert.Failf(t, "the test server should receive only the requests expected", "%s %s", r.Method, r.URL.Path)
			return
		}
		_, err := w.Write([]byte(body))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	return ex, func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(sent)
	}
}

// TestLiveOrderCode runs serially, as its cases set the keys and recording of the exchange every test shares
func TestLiveOrderCode(t *testing.T) {
	if e.HTTPRecording {
		t.Skip("e is already recording: this test's cases set e's recording themselves, and leave e not recording")
	}
	keys := &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret}
	for _, tc := range []struct {
		name                string
		eRecords, exRecords bool
	}{
		{name: "neither recording"},
		{name: "only e recording", eRecords: true},
		{name: "only the test's exchange recording", exRecords: true},
		{name: "both recording", eRecords: true, exRecords: true},
	} {
		for _, k := range []struct {
			name          string
			eKeys, exKeys *accounts.Credentials
		}{
			{name: "with keys", eKeys: keys, exKeys: keys},
			{name: "e without keys", exKeys: keys},
			{name: "the test's exchange without keys", eKeys: keys},
			{name: "without keys"},
		} {
			t.Run(tc.name+", "+k.name, func(t *testing.T) {
				creds := e.GetDefaultCredentials()
				t.Cleanup(func() { e.SetCredentials(creds) })
				e.SetCredentials(k.eKeys)
				check := func(t *testing.T) {
					t.Helper()
					// As at the call sites, the test calling liveOrderCode makes ex, whose websocket is set up but not
					// connected; neither exchange sends a request
					ex := newWrapperTestExchange(t)
					ex.SetCredentials(k.exKeys)
					require.Equal(t, k.eKeys != nil, sharedtestvalues.AreAPICredentialsSet(e), "e must hold keys only in the cases with them")
					require.Equal(t, k.exKeys != nil, sharedtestvalues.AreAPICredentialsSet(ex), "ex must hold keys only in the cases with them")
					ex.HTTPRecording = tc.exRecords
					eOwn, own := e.Requester, ex.Requester
					live := !mockTests || (tc.eRecords && tc.exRecords)
					var got, returned bool
					// liveOrderCode skips by ending the test, which still runs this
					defer func() {
						assert.Equal(t, mockTests && tc.exRecords && !tc.eRecords, t.Skipped(), "liveOrderCode should skip the test only while its exchange records alone")
						if returned {
							assert.Equal(t, live, got, "liveOrderCode should take the live code live, or while both exchanges record")
						}
						assert.Same(t, eOwn, e.Requester, "liveOrderCode should leave e's requester")
						if mockTests && live {
							assert.Same(t, eOwn, ex.Requester, "liveOrderCode should give a recording ex e's requester and its nonces")
						} else {
							assert.Same(t, own, ex.Requester, "liveOrderCode should leave ex's requester")
						}
					}()
					got = liveOrderCode(t, e, ex)
					returned = true
				}
				switch {
				case !tc.eRecords:
					check(t)
				case !mockTests:
					// Live, RequestsWhileRecording would leave e on the mock HTTP server for the tests after this one
					e.HTTPRecording = true
					t.Cleanup(func() { e.HTTPRecording = false })
					check(t)
				default:
					assert.Empty(t, testexch.RequestsWhileRecording(t, e, map[string]func(*testing.T){"liveOrderCode": check}), "liveOrderCode should send no request through e while it records")
				}
			})
		}
	}
}

// testFundingTicker is what follows a funding currency's symbol in its ticker
const testFundingTicker = `,0.0003,0.0002,30,1000,0.0001,2,2000,0.00001,0.05,0.0002,30000,0.0005,0.0001,null,null,5000,1469734163000]`

func TestFetchTradablePairs(t *testing.T) {
	t.Parallel()
	_, err := e.FetchTradablePairs(t.Context(), asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported, "FetchTradablePairs must refuse an asset Bitfinex does not trade")
	derivative := func(base string) currency.Pair {
		return currency.NewPairWithDelimiter(base, "USTF0", ":")
	}
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for a, exp := range map[asset.Item]currency.Pairs{
		asset.Spot: {
			currency.NewPairWithDelimiter("AAVE", "USD", ":"), currency.NewPairWithDelimiter("AAVE", "UST", ":"), currency.NewPair(currency.ADA, currency.BTC),
			currency.NewPair(currency.ADA, currency.USD), currency.NewPair(currency.ADA, currency.UST),
		},
		asset.Margin: {
			currency.NewPair(currency.ADA, currency.BTC), currency.NewPair(currency.ADA, currency.USD), currency.NewPair(currency.ADA, currency.UST),
			currency.NewPair(currency.NewCode("ALG"), currency.USD), currency.NewPair(currency.APT, currency.USD),
		},
		asset.MarginFunding:       {testFundingUSD, {Base: currency.BTC}},
		asset.USDTMarginedFutures: {derivative("AAVEF0"), derivative("ADAF0"), derivative("ALGF0"), derivative("ALLOF0"), derivative("APEF0"), testDerivativeSymbolPair},
		asset.CoinMarginedFutures: {testCoinMarginedSymbolPair},
	} {
		t.Run(a.String(), func(t *testing.T) {
			pairs, err := e.FetchTradablePairs(t.Context(), a)
			require.NoErrorf(t, err, "FetchTradablePairs must not error for %s", a)
			require.NotEmptyf(t, pairs, "FetchTradablePairs must return %s pairs", a)
			for _, p := range pairs {
				assert.NotContainsf(t, p.String(), testListingMarker, "FetchTradablePairs should leave out %s test pairs", a)
				if isDerivativeAsset(a) {
					assert.Equalf(t, a, derivativeAsset(p.Quote), "FetchTradablePairs should return only the derivative pairs %s margins, got %s", a, p)
				}
			}
			if mockTests {
				assert.Truef(t, slices.Equal(exp, pairs), "FetchTradablePairs should return the %s pairs Bitfinex lists, got %s", a, pairs)
				return
			}
			want := map[asset.Item]currency.Pair{
				asset.MarginFunding:       testFundingUSD,
				asset.USDTMarginedFutures: testDerivativePair,
				asset.CoinMarginedFutures: testCoinMarginedPair,
			}[a]
			if want.IsEmpty() {
				want = currency.NewBTCUSD()
			}
			assert.Truef(t, pairs.Contains(want, true), "FetchTradablePairs should return %s for %s", want, a)
		})
	}

	const spotPath, securitiesPath = "/v2/conf/pub:list:pair:exchange", "/v2/conf/pub:list:pair:securities"
	spot := currency.Pairs{currency.NewPair(currency.ADA, currency.USD), currency.NewBTCUSD()}
	for _, tc := range []struct {
		name   string
		a      asset.Item
		bodies map[string]string
		exp    currency.Pairs
	}{
		{
			name: "spot pairs around a test pair and a security", a: asset.Spot, exp: spot,
			bodies: map[string]string{spotPath: `[["ADAUSD","TESTBTC:TESTUSD","ALKN:USD","BTCUSD"]]`, securitiesPath: `[["ALKN:USD"]]`},
		},
		{
			name: "spot pairs around two securities", a: asset.Spot, exp: spot,
			bodies: map[string]string{spotPath: `[["ADAUSD","ALKN:USD","ALT2612:UST","BTCUSD"]]`, securitiesPath: `[["ALKN:USD","ALT2612:UST"]]`},
		},
		{
			name: "funding currencies around a test currency", a: asset.MarginFunding, exp: currency.Pairs{testFundingUSD, {Base: currency.BTC}},
			bodies: map[string]string{"/v2/tickers": `[["fUSD"` + testFundingTicker + `,["fTESTUSD"` + testFundingTicker + `,["fBTC"` + testFundingTicker + `]`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pairs, err := newPathResponseServerExchange(t, tc.bodies).FetchTradablePairs(t.Context(), tc.a)
			require.NoError(t, err, "FetchTradablePairs must not error")
			assert.Truef(t, slices.Equal(tc.exp, pairs), "FetchTradablePairs should return the %s, got %s", tc.name, pairs)
		})
	}
	const refusal = `["error",10020,"symbol: invalid"]`
	for _, tc := range []struct {
		name   string
		a      asset.Item
		bodies map[string]string
	}{
		{name: "spot", a: asset.Spot, bodies: map[string]string{spotPath: refusal, securitiesPath: `[["ALKN:USD"]]`}},
		{name: "securities", a: asset.Spot, bodies: map[string]string{spotPath: `[["ALKN:USD","BTCUSD"]]`, securitiesPath: refusal}},
		{name: "margin", a: asset.Margin, bodies: map[string]string{"/v2/conf/pub:list:pair:margin": refusal}},
		{name: "funding", a: asset.MarginFunding, bodies: map[string]string{"/v2/tickers": refusal}},
		{name: "derivatives", a: asset.USDTMarginedFutures, bodies: map[string]string{"/v2/conf/pub:list:pair:futures": refusal}},
	} {
		t.Run("a refused list of "+tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := newPathResponseServerExchange(t, tc.bodies).FetchTradablePairs(t.Context(), tc.a)
			var apiErr *APIError
			assert.ErrorAs(t, err, &apiErr, "FetchTradablePairs should return the error Bitfinex reports")
		})
	}
	t.Run("a pair it cannot read", func(t *testing.T) {
		t.Parallel()
		_, err := newPathResponseServerExchange(t, map[string]string{"/v2/conf/pub:list:pair:margin": `[["BTCUSD","BTC"]]`}).FetchTradablePairs(t.Context(), asset.Margin)
		assert.ErrorIs(t, err, errSymbolUnparsable, "FetchTradablePairs should refuse a pair it cannot read")
	})
}

func TestUpdateTradablePairs(t *testing.T) {
	t.Parallel()
	t.Run("a refused list of pairs", func(t *testing.T) {
		t.Parallel()
		var apiErr *APIError
		assert.ErrorAs(t, newResponseServerExchange(t, `["error",10020,"symbol: invalid"]`).UpdateTradablePairs(t.Context()), &apiErr, "UpdateTradablePairs should return the error Bitfinex reports")
	})
	t.Run("test pairs alone", func(t *testing.T) {
		t.Parallel()
		const testPairs = `[["TESTBTC:TESTUSD"]]`
		ex := newPathResponseServerExchange(t, map[string]string{
			"/v2/conf/pub:list:pair:exchange": testPairs, "/v2/conf/pub:list:pair:securities": testPairs, "/v2/conf/pub:list:pair:margin": testPairs,
			"/v2/conf/pub:list:pair:futures": testPairs, "/v2/tickers": `[["fTESTUSD"` + testFundingTicker + `]`,
		})
		assert.ErrorIs(t, ex.UpdateTradablePairs(t.Context()), currency.ErrCurrencyPairsEmpty, "UpdateTradablePairs should report an asset left without pairs")
	})
	t.Run("every asset disabled, without stored pairs", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		for _, a := range ex.GetAssetTypes(false) {
			storeTestPairs(t, ex, a, nil)
			require.NoErrorf(t, ex.CurrencyPairs.SetAssetEnabled(a, false), "SetAssetEnabled must not error for %s", a)
		}
		assert.ErrorIs(t, ex.UpdateTradablePairs(t.Context()), currency.ErrCurrencyPairsEmpty, "UpdateTradablePairs should report that it has no pair to enable")
	})
	t.Run("without stored pairs", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		for _, a := range ex.GetAssetTypes(false) {
			storeTestPairs(t, ex, a, nil)
		}
		require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.CoinMarginedFutures, false), "SetAssetEnabled must not error")
		require.NoError(t, ex.UpdateTradablePairs(t.Context()), "UpdateTradablePairs must not error without stored pairs")
		var enabled currency.Pairs
		for _, a := range ex.GetAssetTypes(false) {
			available, err := ex.GetAvailablePairs(a)
			require.NoErrorf(t, err, "GetAvailablePairs must not error for %s", a)
			assert.NotEmptyf(t, available, "UpdateTradablePairs should store %s's available pairs", a)
			pairs, err := ex.CurrencyPairs.GetPairs(a, true)
			require.NoErrorf(t, err, "GetPairs must not error for %s", a)
			enabled = append(enabled, pairs...)
		}
		assert.Len(t, enabled, 1, "UpdateTradablePairs should enable a pair when none is")
	})
	t.Run("an enabled pair Bitfinex no longer lists", func(t *testing.T) {
		t.Parallel()
		ex, delisted := newWrapperTestExchange(t), currency.Pairs{currency.NewPairWithDelimiter("DELISTED", "USD", ":")}
		for _, a := range ex.GetAssetTypes(false) {
			storeTestPairs(t, ex, a, delisted)
		}
		require.NoError(t, ex.UpdateTradablePairs(t.Context()), "UpdateTradablePairs must not error with a delisted pair")
		for _, a := range ex.GetAssetTypes(false) {
			_, err := ex.GetEnabledPairs(a)
			assert.NoErrorf(t, err, "UpdateTradablePairs should leave only listed pairs enabled for %s", a)
		}
	})
	ex := newWrapperTestExchange(t)
	require.NoError(t, ex.UpdateTradablePairs(t.Context()), "UpdateTradablePairs must not error")
	for _, a := range ex.GetAssetTypes(false) {
		available, err := ex.GetAvailablePairs(a)
		require.NoErrorf(t, err, "GetAvailablePairs must not error for %s", a)
		assert.NotEmptyf(t, available, "UpdateTradablePairs should store %s's available pairs", a)
		if mockTests { // Bitfinex could list or delist a pair between two live reads
			listed, err := ex.FetchTradablePairs(t.Context(), a)
			require.NoErrorf(t, err, "FetchTradablePairs must not error for %s", a)
			assert.NoErrorf(t, available.ContainsAll(listed, true), "UpdateTradablePairs should store every pair listed for %s", a)
			assert.Lenf(t, available, len(listed), "UpdateTradablePairs should store only the pairs listed for %s", a)
		}
	}
}

func TestUpdateOrderExecutionLimits(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	assert.ErrorIs(t, ex.UpdateOrderExecutionLimits(t.Context(), asset.MarginFunding), common.ErrNotYetImplemented, "UpdateOrderExecutionLimits should not load funding limits")
	assert.ErrorIs(t, ex.UpdateOrderExecutionLimits(t.Context(), asset.Options), asset.ErrNotSupported, "UpdateOrderExecutionLimits should refuse an asset Bitfinex does not trade")
	var apiErr *APIError
	assert.ErrorAs(t, newResponseServerExchange(t, `["error",10020,"symbol: invalid"]`).UpdateOrderExecutionLimits(t.Context(), asset.Spot), &apiErr, "UpdateOrderExecutionLimits should return the error Bitfinex reports")
	unparsable := newPathResponseServerExchange(t, map[string]string{"/v2/conf/pub:info:pair": `[[["BTC",[1596710520048,null,null,"4.0","250000.0",null,null,null,0.3,0.15,null,null]]]]`})
	assert.ErrorIs(t, unparsable.UpdateOrderExecutionLimits(t.Context(), asset.Spot), errSymbolUnparsable, "UpdateOrderExecutionLimits should refuse a pair it cannot read")
	t.Run("a pair after a test pair", func(t *testing.T) {
		t.Parallel()
		listed := newPathResponseServerExchange(t, map[string]string{
			"/v2/conf/pub:info:pair": `[[["TESTBTC:TESTUSD",[1592991523941,null,null,"0.00004","2000.0",null,null,null,0.3,0.15,null,null]],` +
				`["BTCUSD",[1358182043000,null,null,"0.00004","2000.0",null,null,null,0.1,0.05,null,null]]]]`,
		})
		require.NoError(t, listed.UpdateOrderExecutionLimits(t.Context(), asset.Spot), "UpdateOrderExecutionLimits must not error beside a test pair")
		_, err := limits.GetOrderExecutionLimits(key.NewExchangeAssetPair(listed.Name, asset.Spot, currency.NewBTCUSD()))
		assert.NoError(t, err, "UpdateOrderExecutionLimits should store the limits after a test pair's")
		_, err = limits.GetOrderExecutionLimits(key.NewExchangeAssetPair(listed.Name, asset.Spot, currency.NewPair(currency.NewCode("TESTBTC"), currency.NewCode("TESTUSD"))))
		assert.ErrorIs(t, err, limits.ErrOrderLimitNotFound, "UpdateOrderExecutionLimits should leave out a test pair")
	})
	t.Run("a minimum above the maximum", func(t *testing.T) {
		t.Parallel()
		inverted := newPathResponseServerExchange(t, map[string]string{"/v2/conf/pub:info:pair": `[[["BTCUSD",[1358182043000,null,null,"2000.0","0.00004",null,null,null,0.1,0.05,null,null]]]]`})
		assert.ErrorContains(t, inverted.UpdateOrderExecutionLimits(t.Context(), asset.Spot), "invalid amount levels", "UpdateOrderExecutionLimits should report limits it cannot store")
	})
	p := currency.NewBTCUSD()
	if mockTests {
		p = currency.NewPair(currency.ADA, currency.USD)
	}
	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for _, a := range []asset.Item{asset.Spot, asset.Margin} {
		t.Run(a.String(), func(t *testing.T) {
			require.NoErrorf(t, ex.UpdateOrderExecutionLimits(t.Context(), a), "UpdateOrderExecutionLimits must not error for %s", a)
			l, err := limits.GetOrderExecutionLimits(key.NewExchangeAssetPair(ex.Name, a, p))
			require.NoErrorf(t, err, "GetOrderExecutionLimits must not error for %s %s", a, p)
			if mockTests {
				assert.Equalf(t, 4.0, l.MinimumBaseAmount, "the %s minimum order should be Bitfinex's", a)
				assert.Equalf(t, 250000.0, l.MaximumBaseAmount, "the %s maximum order should be Bitfinex's", a)
				return
			}
			assert.Positivef(t, l.MinimumBaseAmount, "the %s minimum order should be set", a)
			assert.Greaterf(t, l.MaximumBaseAmount, l.MinimumBaseAmount, "the %s maximum order should exceed the minimum", a)
		})
	}
	// The cases share ex in order after those above, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		a             asset.Item
		p, other      currency.Pair
		minimum, most float64
	}{
		{a: asset.USDTMarginedFutures, p: testDerivativePair, other: testCoinMarginedPair, minimum: 0.00004, most: 100},
		{a: asset.CoinMarginedFutures, p: testCoinMarginedPair, other: testDerivativePair, minimum: 0.0008, most: 100},
	} {
		t.Run(tc.a.String(), func(t *testing.T) {
			require.NoErrorf(t, ex.UpdateOrderExecutionLimits(t.Context(), tc.a), "UpdateOrderExecutionLimits must not error for %s", tc.a)
			l, err := limits.GetOrderExecutionLimits(key.NewExchangeAssetPair(ex.Name, tc.a, tc.p))
			require.NoErrorf(t, err, "GetOrderExecutionLimits must not error for %s %s", tc.a, tc.p)
			_, err = limits.GetOrderExecutionLimits(key.NewExchangeAssetPair(ex.Name, tc.a, tc.other))
			assert.ErrorIsf(t, err, limits.ErrOrderLimitNotFound, "%s should hold no limits for %s, which another asset trades", tc.a, tc.other)
			if mockTests {
				assert.Equalf(t, tc.minimum, l.MinimumBaseAmount, "the %s minimum order should be Bitfinex's", tc.a)
				assert.Equalf(t, tc.most, l.MaximumBaseAmount, "the %s maximum order should be Bitfinex's", tc.a)
				return
			}
			assert.Positivef(t, l.MinimumBaseAmount, "the %s minimum order should be set", tc.a)
			assert.Greaterf(t, l.MaximumBaseAmount, l.MinimumBaseAmount, "the %s maximum order should exceed the minimum", tc.a)
		})
	}
}

func TestUpdateTickers(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	require.ErrorIs(t, ex.UpdateTickers(t.Context(), asset.Options), asset.ErrNotSupported, "UpdateTickers must refuse an asset Bitfinex does not trade")
	t.Run("a missing pair store", func(t *testing.T) {
		t.Parallel()
		noSpot := newTestExchange(t)
		noSpot.CurrencyPairs.Delete(asset.Spot)
		assert.ErrorIs(t, noSpot.UpdateTickers(t.Context(), asset.Spot), currency.ErrAssetNotFound, "UpdateTickers should report a missing pair store")
	})
	t.Run("the configured case and delimiter for a long symbol", func(t *testing.T) {
		t.Parallel()
		slashed := newResponseServerExchange(t, `[["tAVAX:USD",5.7139,9013.49502603,5.7254,5845.32461964,0.1079,0.01921331,5.7238,4244.53564431,5.831,5.4809,1600862465185]]`)
		p := currency.NewPair(currency.AVAX, currency.USD)
		require.NoError(t, slashed.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{p}, true), "StorePairs must enable AVAX-USD")
		require.NoError(t, slashed.CurrencyPairs.StoreFormat(asset.Spot, &currency.PairFormat{Delimiter: "/"}, true), "StoreFormat must set the spot format")
		require.NoError(t, slashed.UpdateTickers(t.Context(), asset.Spot), "UpdateTickers must accept a long spot symbol")
		got, err := ticker.GetTicker(slashed.Name, p, asset.Spot)
		require.NoError(t, err, "UpdateTickers must store the spot ticker")
		assert.Equal(t, "avax/usd", got.Pair.String(), "the ticker should name its pair in the configured case and delimiter")
	})
	t.Run("a refused request", func(t *testing.T) {
		t.Parallel()
		var apiErr *APIError
		assert.ErrorAs(t, newResponseServerExchange(t, `["error",10020,"symbol: invalid"]`).UpdateTickers(t.Context(), asset.Spot), &apiErr, "UpdateTickers should return the error Bitfinex reports")
	})
	t.Run("tickers after one that cannot be stored", func(t *testing.T) {
		t.Parallel()
		partial := newResponseServerExchange(t, `[["tBTCUSD",100,1,100,1,2,0.02,100,10,110,90,1358182043000],["tETHUSD",200,1,201,1,2,0.01,200,10,210,190,1457539475000],`+
			`["tADAUSD",1,1,2,1,1,1,2,10,2,1,1596708663880],["tETHUST",200,1,201,1,2,0.01,200,10,210,190,1575024475000]]`)
		require.NoError(t, partial.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSD(), testETHUSD, currency.NewPair(currency.ADA, currency.UST)}, true), "StorePairs must not error")
		assert.ErrorIs(t, partial.UpdateTickers(t.Context(), asset.Spot), ticker.ErrBidEqualsAsk, "UpdateTickers should report a ticker it cannot store")
		_, err := ticker.GetTicker(partial.Name, testETHUSD, asset.Spot)
		assert.NoError(t, err, "UpdateTickers should store the tickers after one it cannot")
		for _, p := range []currency.Pair{currency.NewPair(currency.ADA, currency.USD), currency.NewPair(currency.ETH, currency.UST)} {
			_, err = ticker.GetTicker(partial.Name, p, asset.Spot)
			assert.ErrorIsf(t, err, ticker.ErrTickerNotFound, "UpdateTickers should leave out %s, which is not enabled", p)
		}
	})
	t.Run("tickers that cannot be stored", func(t *testing.T) {
		t.Parallel()
		err := newResponseServerExchange(t, `[["tBTCUSD",100,1,100,1,2,0.02,100,10,110,90,1358182043000],["tETHUSD",200,1,200,1,2,0.01,200,10,210,190,1457539475000]]`).UpdateTickers(t.Context(), asset.Spot)
		assert.ErrorContains(t, err, "BTC-USD", "UpdateTickers should report the first ticker it cannot store")
		assert.ErrorContains(t, err, "ETH-USD", "UpdateTickers should report the last ticker it cannot store")
	})
	t.Run("a funding ticker that cannot be stored", func(t *testing.T) {
		t.Parallel()
		unnamed := newResponseServerExchange(t, `[["fUSD"`+testFundingTicker+`]`)
		require.NoError(t, unnamed.CurrencyPairs.StorePairs(asset.MarginFunding, currency.Pairs{testFundingUSD}, true), "StorePairs must not error")
		unnamed.Name = ""
		assert.ErrorIs(t, unnamed.UpdateTickers(t.Context(), asset.MarginFunding), common.ErrExchangeNameNotSet, "UpdateTickers should report a funding ticker it cannot store")
	})
	for _, tc := range []struct {
		name, data string
		a          asset.Item
		pairs      currency.Pairs
		last       []float64
	}{
		{
			name: "several funding currencies", a: asset.MarginFunding,
			data:  `[["fUSD"` + testFundingTicker + `,["fBTC"` + strings.Replace(testFundingTicker, ",0.0002,30000,", ",0.0004,30000,", 1) + `]`,
			pairs: currency.Pairs{testFundingUSD, {Base: currency.BTC}}, last: []float64{0.0002, 0.0004},
		},
		{
			name: "two pairs on a base", a: asset.Spot,
			data:  `[["tETHUSD",200,1,201,1,2,0.01,200,10,210,190,1457539475000],["tETHBTC",0.03,1,0.04,1,0.001,0.01,0.035,10,0.04,0.03,1457539475000]]`,
			pairs: currency.Pairs{testETHUSD, currency.NewPair(currency.ETH, currency.BTC)}, last: []float64{200, 0.035},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			several := newResponseServerExchange(t, tc.data)
			require.NoError(t, several.CurrencyPairs.StorePairs(tc.a, tc.pairs, true), "StorePairs must not error")
			require.NoErrorf(t, several.UpdateTickers(t.Context(), tc.a), "UpdateTickers must not error for %s", tc.a)
			for i, p := range tc.pairs {
				got, err := ticker.GetTicker(several.Name, p, tc.a)
				require.NoErrorf(t, err, "UpdateTickers must store the %s ticker of %s", tc.a, p)
				assert.Equalf(t, tc.last[i], got.Last, "UpdateTickers should store %s %s's own last price", tc.a, p)
			}
		})
	}
	// The cases share ex in order
	for a, pairs := range map[asset.Item]map[string]currency.Pair{
		asset.Spot:                {"BTC-USD": currency.NewBTCUSD(), "ETH-USD": testETHUSD},
		asset.Margin:              {"BTC:USD": currency.NewBTCUSD()},
		asset.MarginFunding:       {"USD-": testFundingUSD},
		asset.USDTMarginedFutures: {"BTCF0-USTF0": testDerivativePair},
		asset.CoinMarginedFutures: {"ETHF0-BTCF0": testCoinMarginedPair},
	} {
		t.Run(a.String(), func(t *testing.T) {
			before := time.Now()
			require.NoErrorf(t, ex.UpdateTickers(t.Context(), a), "UpdateTickers must not error for %s", a)
			after := time.Now()
			for name, p := range pairs {
				got, err := ticker.GetTicker(ex.Name, p, a)
				require.NoErrorf(t, err, "UpdateTickers must store %s %s's ticker", a, p)
				assert.Equalf(t, name, got.Pair.String(), "the %s %s ticker should name its pair as the configuration does", a, p)
				assert.Positivef(t, got.Last, "the %s %s ticker should have a last price", a, p)
				assert.WithinRangef(t, got.LastUpdated, before, after, "the %s %s ticker should be stamped when received, not with its first trade", a, p)
			}
			if mockTests && a == asset.Spot {
				got, err := ticker.GetTicker(ex.Name, currency.NewBTCUSD(), a)
				require.NoError(t, err, "GetTicker must not error")
				got.LastUpdated = time.Time{}
				dailyChangeRelative := 0.01367597
				assert.Equal(t, ticker.Price{
					Last: 82126, High: 82641, Low: 79821, Bid: 82109, Ask: 82121, BaseVolume: 505.79793186,
					Open24Hour: 82126 - 1108, PercentChange24Hour: dailyChangeRelative * 100, Pair: currency.NewPairWithDelimiter("BTC", "USD", "-"), ExchangeName: ex.Name, AssetType: a,
				}, *got, "the stored spot ticker should be Bitfinex's, its open the last price less the daily change")
			}
		})
	}
}

func TestUpdateTicker(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	_, err := ex.UpdateTicker(t.Context(), currency.EMPTYPAIR, asset.Spot)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "UpdateTicker must refuse an empty pair")
	_, err = ex.UpdateTicker(t.Context(), currency.NewBTCUSD(), asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported, "UpdateTicker must refuse an asset Bitfinex has no symbol for")
	_, err = ex.UpdateTicker(t.Context(), currency.NewBTCUSD(), asset.USDTMarginedFutures)
	require.ErrorIs(t, err, errPairNotOfAsset, "UpdateTicker must refuse a pair the asset does not trade")
	for a, p := range map[asset.Item]currency.Pair{asset.Spot: currency.NewBTCUSD(), asset.MarginFunding: testFundingUSD} {
		t.Run("a refused "+a.String()+" ticker", func(t *testing.T) {
			t.Parallel()
			_, err := newResponseServerExchange(t, `["error",10020,"symbol: invalid"]`).UpdateTicker(t.Context(), p, a)
			var apiErr *APIError
			assert.ErrorAs(t, err, &apiErr, "UpdateTicker should return the error Bitfinex reports")
		})
	}
	t.Run("a missing pair store", func(t *testing.T) {
		t.Parallel()
		noSpot := newTestExchange(t)
		noSpot.CurrencyPairs.Delete(asset.Spot)
		_, err := noSpot.UpdateTicker(t.Context(), currency.NewBTCUSD(), asset.Spot)
		assert.ErrorIs(t, err, currency.ErrAssetNotFound, "UpdateTicker should report a missing pair store")
	})
	t.Run("another funding currency", func(t *testing.T) {
		t.Parallel()
		got, err := newRequestCheckExchange(t, http.StatusOK, `[`+testFundingTicker[1:], "GET /v2/ticker/fBTC ").UpdateTicker(t.Context(), testFundingBTC, asset.MarginFunding)
		require.NoError(t, err, "UpdateTicker must not error for another funding currency")
		assert.Equal(t, "BTC-", got.Pair.String(), "the ticker should name the funding currency asked for")
	})
	t.Run("a margin pair given in lower case with an underscore", func(t *testing.T) {
		t.Parallel()
		marginEx := newWrapperTestExchange(t)
		got, err := marginEx.UpdateTicker(t.Context(), currency.NewPairWithDelimiter("btc", "usd", "_"), asset.Margin)
		require.NoError(t, err, "UpdateTicker must accept a pair in another spelling")
		assert.Equal(t, "BTC:USD", got.Pair.String(), "the ticker should name its pair as the configuration does, however it is given")
		stored, err := ticker.GetTicker(marginEx.Name, currency.NewBTCUSD(), asset.Margin)
		require.NoError(t, err, "GetTicker must not error")
		assert.Equal(t, got, stored, "UpdateTicker should store the ticker it returns")
	})
	t.Run("the configured case and delimiter for a coin margined contract that isn't enabled", func(t *testing.T) {
		t.Parallel()
		slashed := newResponseServerExchange(t, `[0.032061,537.93723559,0.032073,444.78928819,-0.000229,-0.00707795,0.032125,445.41620819,0.032542,0.031773,1608633542930]`)
		require.NoError(t, slashed.CurrencyPairs.StorePairs(asset.CoinMarginedFutures, nil, true), "StorePairs must clear the enabled contracts")
		require.NoError(t, slashed.CurrencyPairs.StoreFormat(asset.CoinMarginedFutures, &currency.PairFormat{Delimiter: "/"}, true), "StoreFormat must set the contract format")
		got, err := slashed.UpdateTicker(t.Context(), testCoinMarginedPair, asset.CoinMarginedFutures)
		require.NoError(t, err, "UpdateTicker must accept a coin margined contract")
		assert.Equal(t, "ethf0/btcf0", got.Pair.String(), "the ticker should name its pair in the configured case and delimiter")
	})
	t.Run("a ticker that cannot be stored", func(t *testing.T) {
		t.Parallel()
		_, err := newResponseServerExchange(t, `[100,1,100,1,2,0.02,100,10,110,90,1358182043000]`).UpdateTicker(t.Context(), currency.NewBTCUSD(), asset.Spot)
		assert.ErrorIs(t, err, ticker.ErrBidEqualsAsk, "UpdateTicker should report a ticker it cannot store")
	})
	names := map[asset.Item]string{asset.Spot: "BTC-USD", asset.Margin: "BTC:USD", asset.MarginFunding: "USD-", asset.USDTMarginedFutures: "BTCF0-USTF0"}
	recorded := map[asset.Item]float64{asset.Spot: 82424, asset.Margin: 82424, asset.MarginFunding: 0.000125, asset.USDTMarginedFutures: 81662}
	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for a, p := range map[asset.Item]currency.Pair{asset.Spot: currency.NewBTCUSD(), asset.Margin: currency.NewBTCUSD(), asset.MarginFunding: testFundingUSD, asset.USDTMarginedFutures: testDerivativePair} {
		t.Run(a.String(), func(t *testing.T) {
			got, err := ex.UpdateTicker(t.Context(), p, a)
			require.NoErrorf(t, err, "UpdateTicker must not error for %s", a)
			assert.Equalf(t, names[a], got.Pair.String(), "the %s ticker should name its pair as the configuration does", a)
			assert.Positivef(t, got.Last, "the %s ticker should have a last price", a)
			if mockTests {
				assert.Equalf(t, recorded[a], got.Last, "the %s ticker should have its own pair's last price", a)
			}
			assert.Equalf(t, a, got.AssetType, "the %s ticker should be stored for its asset", a)
		})
	}
}

// testConfiguredPairs holds a pair of each asset, and what the test configuration makes of it, spot's once its format is
// in lower case with a slash
var testConfiguredPairs = map[asset.Item]struct{ p, exp currency.Pair }{
	asset.Spot:                {p: currency.NewBTCUSD(), exp: currency.NewPairWithDelimiter("btc", "usd", "/")},
	asset.Margin:              {p: currency.NewPairWithDelimiter("btc", "usd", ":"), exp: currency.NewPairWithDelimiter("BTC", "USD", ":")},
	asset.MarginFunding:       {p: testFundingUSD, exp: currency.NewPairWithDelimiter("USD", "", "-")},
	asset.USDTMarginedFutures: {p: testDerivativePair, exp: currency.NewPairWithDelimiter("BTCF0", "USTF0", "-")},
	asset.CoinMarginedFutures: {p: testCoinMarginedSymbolPair, exp: currency.NewPairWithDelimiter("ETHF0", "BTCF0", "-")},
}

func TestConfiguredPair(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	require.NoError(t, ex.CurrencyPairs.StoreFormat(asset.Spot, &currency.PairFormat{Delimiter: "/"}, true), "StoreFormat must set the spot format")
	for a, tc := range testConfiguredPairs {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			got, err := ex.configuredPair(tc.p, a)
			require.NoError(t, err, "configuredPair must not error")
			assert.Equal(t, tc.exp, got, "configuredPair should write the pair as the configuration does")
		})
	}
	t.Run("a missing pair store", func(t *testing.T) {
		t.Parallel()
		noSpot := newTestExchange(t)
		noSpot.CurrencyPairs.Delete(asset.Spot)
		_, err := noSpot.configuredPair(currency.NewBTCUSD(), asset.Spot)
		assert.ErrorIs(t, err, currency.ErrAssetNotFound, "configuredPair should report a missing pair store")
	})
}

func TestTickerPrice(t *testing.T) {
	t.Parallel()
	got := e.tickerPrice(&TickerResponse{
		Bid: 1, BidSize: 2, Ask: 3, AskSize: 4, DailyChange: 5, DailyChangeRelative: 0.25, LastPrice: 107, Volume: 8, High: 109, Low: 100,
		FirstTradeTime: types.Time(time.UnixMilli(1358182043000)),
	}, currency.NewBTCUSD(), asset.Spot)
	assert.Equal(t, &ticker.Price{
		ExchangeName: e.Name, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Bid: 1, Ask: 3, Last: 107, BaseVolume: 8, High: 109,
		Low: 100, Open24Hour: 102, PercentChange24Hour: 25,
	}, got, "tickerPrice should convert the ticker, its open the last price less the daily change, and leave its first trade time and its sizes out")
}

func TestFundingTickerPrice(t *testing.T) {
	t.Parallel()
	got := e.fundingTickerPrice(&FundingTickerResponse{
		FlashReturnRate: 0.0002, Bid: 0.0001, BidPeriod: 30, BidSize: 1000, Ask: 0.0003, AskPeriod: 2, AskSize: 500, DailyChange: 0.00001,
		DailyChangeRelative: 0.05, LastRate: 0.00025, Volume: 9, High: 0.0004, Low: 0.00005, FlashReturnRateAmountAvailable: 7,
		FirstTradeTime: types.Time(time.UnixMilli(1358182043000)),
	}, testFundingUSD, asset.MarginFunding)
	assert.Equal(t, &ticker.Price{
		ExchangeName: e.Name, Pair: testFundingUSD, AssetType: asset.MarginFunding, FlashReturnRate: 0.0002, Bid: 0.0001, BidPeriod: 30, BidSize: 1000,
		Ask: 0.0003, AskPeriod: 2, AskSize: 500, Last: 0.00025, BaseVolume: 9, High: 0.0004, Low: 0.00005, FlashReturnRateAmount: 7,
		Open24Hour: 0.00024, PercentChange24Hour: 4.166666666666666,
	}, got, "fundingTickerPrice should convert the funding ticker, its rates as prices")
	for name, tc := range map[string]struct{ last, change, relative, exp float64 }{
		"a rate that halved from under 0.0001": {last: 1e-8, change: -1e-8, relative: -0.0001, exp: -50},
		"a rate that opened at 0":              {last: 0.0002, change: 0.0002, relative: 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := e.fundingTickerPrice(&FundingTickerResponse{LastRate: tc.last, DailyChange: tc.change, DailyChangeRelative: tc.relative}, testFundingUSD, asset.MarginFunding)
			assert.Equal(t, tc.exp, got.PercentChange24Hour, "fundingTickerPrice should give the percentage change from the opening rate, or 0 if that was 0")
		})
	}
}

func TestUpdateOrderbook(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	_, err := ex.UpdateOrderbook(t.Context(), currency.EMPTYPAIR, asset.Spot)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "UpdateOrderbook must refuse an empty pair")
	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for a, p := range map[asset.Item]currency.Pair{asset.Spot: currency.NewBTCUSD(), asset.Margin: currency.NewBTCUSD(), asset.MarginFunding: testFundingUSD, asset.USDTMarginedFutures: testDerivativePair} {
		t.Run(a.String(), func(t *testing.T) {
			book, err := ex.UpdateOrderbook(t.Context(), p, a)
			require.NoErrorf(t, err, "UpdateOrderbook must not error for %s", a)
			require.NotEmptyf(t, book.Bids, "the %s book must hold bids", a)
			require.NotEmptyf(t, book.Asks, "the %s book must hold asks", a)
			assert.Equalf(t, a == asset.MarginFunding, book.IsFundingRate, "the %s book should be marked a funding book only for funding", a)
			assert.NotZerof(t, book.Bids[0].ID, "the %s book should hold orders by ID", a)
			if a == asset.MarginFunding {
				assert.NotZero(t, book.Bids[0].Period, "the funding book should hold each offer's period")
			}
			stored, err := orderbook.Get(ex.Name, p, a)
			require.NoErrorf(t, err, "the %s book must be stored", a)
			assert.Equalf(t, book.Bids, stored.Bids, "the %s book's bids should be stored as returned", a)
			assert.Equalf(t, book.Asks, stored.Asks, "the %s book's asks should be stored as returned", a)
		})
	}

	for _, tc := range []struct {
		name string
		a    asset.Item
		// rest is whether REST rather than the websocket loaded the book already stored, invalid whether nothing updates it
		// since, and age how long ago it was loaded
		rest, invalid bool
		age           time.Duration
		kept          bool
	}{
		{name: "a book the websocket has just updated", a: asset.Spot, kept: true},
		{name: "a margin book the websocket has just updated", a: asset.Margin, kept: true},
		{name: "a book the websocket updated less than a minute ago", a: asset.Spot, age: time.Minute - time.Nanosecond, kept: true},
		{name: "a book the websocket updated a minute ago", a: asset.Spot, age: time.Minute},
		{name: "a book the websocket no longer updates", a: asset.Spot, invalid: true},
		{name: "a book REST loaded", a: asset.Spot, rest: true},
	} {
		for i, reply := range []string{`[[1,81643,0.5],[2,81661,-0.25]]`, `[[1,81643,0.5],[2,81661,-0.25],[3,81642,1],[4,81662,-2]]`} {
			depth := i + 1
			t.Run(tc.name+", REST's "+strconv.Itoa(depth)+" deep", func(t *testing.T) {
				t.Parallel()
				// The book ages on the bubble's clock, which a stall of the test cannot move
				synctest.Test(t, func(t *testing.T) {
					ex := newResponseServerExchange(t, reply)
					p := currency.NewBTCUSD()
					loadTestBook(t, ex, tc.a, tc.rest)
					if tc.invalid {
						ex.invalidateWebsocketBook(p, tc.a)
					}
					before, _ := orderbook.Get(ex.Name, p, tc.a)
					time.Sleep(tc.age)
					book, err := ex.UpdateOrderbook(t.Context(), p, tc.a)
					require.NoError(t, err, "UpdateOrderbook must not error")
					assert.Equal(t, time.Now(), book.LastUpdated, "UpdateOrderbook should date the REST book when it is read")
					assert.Equal(t, orderbook.Levels{{ID: 1, Price: 81643, Amount: 0.5}, {ID: 3, Price: 81642, Amount: 1}}[:depth], book.Bids, "UpdateOrderbook should return the REST book's bids")
					assert.Equal(t, orderbook.Levels{{ID: 2, Price: 81661, Amount: 0.25}, {ID: 4, Price: 81662, Amount: 2}}[:depth], book.Asks, "UpdateOrderbook should return the REST book's asks")
					stored, err := orderbook.Get(ex.Name, p, tc.a)
					require.NoError(t, err, "a valid book must be stored")
					if tc.kept {
						assert.Equal(t, before, stored, "UpdateOrderbook should leave the websocket's book as it was")
						return
					}
					assert.True(t, stored.RestSnapshot, "UpdateOrderbook should store the REST book")
					assert.Equal(t, book.Bids, stored.Bids, "UpdateOrderbook should store the REST book's bids")
					assert.Equal(t, book.Asks, stored.Asks, "UpdateOrderbook should store the REST book's asks")
				})
			})
		}
	}

	t.Run("a disabled asset", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Margin, false), "SetAssetEnabled must not error")
		_, err := ex.UpdateOrderbook(t.Context(), currency.NewBTCUSD(), asset.Margin)
		assert.ErrorIs(t, err, asset.ErrNotEnabled, "UpdateOrderbook should refuse an asset that is not enabled")
	})
	t.Run("a pair of another asset", func(t *testing.T) {
		t.Parallel()
		_, err := newWrapperTestExchange(t).UpdateOrderbook(t.Context(), testDerivativePair, asset.Spot)
		assert.ErrorIs(t, err, errPairNotOfAsset, "UpdateOrderbook should refuse a pair the asset does not trade")
	})
	for a, p := range map[asset.Item]currency.Pair{asset.Spot: currency.NewBTCUSD(), asset.MarginFunding: testFundingUSD} {
		t.Run("a "+a.String()+" book Bitfinex refuses", func(t *testing.T) {
			t.Parallel()
			ex := newResponseServerExchange(t, `["error",10020,"symbol: invalid"]`)
			_, err := ex.UpdateOrderbook(t.Context(), p, a)
			var apiErr *APIError
			require.ErrorAs(t, err, &apiErr, "UpdateOrderbook must return the error Bitfinex reports")
			assert.Equal(t, &APIError{Code: 10020, Message: "symbol: invalid"}, apiErr, "UpdateOrderbook should decode the reported error")
			_, err = orderbook.Get(ex.Name, p, a)
			assert.ErrorIs(t, err, orderbook.ErrOrderbookNotFound, "UpdateOrderbook should store no book Bitfinex refuses")
		})
		t.Run("a "+a.String()+" book read with an ended context", func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			_, err := newResponseServerExchange(t, `[]`).UpdateOrderbook(ctx, p, a)
			assert.ErrorIsf(t, err, context.Canceled, "UpdateOrderbook should read the %s book with its caller's context", a)
		})
	}
	for a, tc := range map[asset.Item]struct {
		p          currency.Pair
		body       string
		bids, asks orderbook.Levels
	}{
		asset.Spot: {p: currency.NewBTCUSD(), body: `[[1,0,0.5],[2,81661,-0.25]]`, bids: orderbook.Levels{{ID: 1, Amount: 0.5}}, asks: orderbook.Levels{{ID: 2, Price: 81661, Amount: 0.25}}},
		// The order book package accepts a funding rate of 0 only from an exchange named Bitfinex
		asset.MarginFunding: {p: testFundingUSD, body: `[[1,2,0,-0.5],[2,30,0.001,0.25]]`, bids: orderbook.Levels{{ID: 1, Period: 2, Amount: 0.5}}, asks: orderbook.Levels{{ID: 2, Price: 0.001, Period: 30, Amount: 0.25}}},
	} {
		for name, checked := range map[string]bool{"failing its checks": true, "left unchecked": false} {
			t.Run("a "+a.String()+" book "+name, func(t *testing.T) {
				t.Parallel()
				ex := newResponseServerExchange(t, tc.body)
				ex.ValidateOrderbook = checked
				book, err := ex.UpdateOrderbook(t.Context(), tc.p, a)
				if checked {
					assert.ErrorIsf(t, err, orderbook.ErrPriceZero, "UpdateOrderbook should refuse a %s book failing the checks its configuration asks for", a)
					assert.Nilf(t, book, "UpdateOrderbook should return no %s book it refuses", a)
					return
				}
				require.NoErrorf(t, err, "UpdateOrderbook must not check a %s book its configuration leaves unchecked", a)
				assert.Equalf(t, tc.bids, book.Bids, "UpdateOrderbook should return an unchecked %s book's bids as they are", a)
				assert.Equalf(t, tc.asks, book.Asks, "UpdateOrderbook should return an unchecked %s book's asks as they are", a)
			})
		}
	}
}

func TestAddBookLevel(t *testing.T) {
	t.Parallel()
	book := new(orderbook.Book)
	for _, level := range []wsBookLevel{
		&RawBookLevelResponse{OrderID: 1, Price: 100, Amount: 0.5},
		&RawBookLevelResponse{OrderID: 2, Price: 101, Amount: -0.25},
		&RawBookLevelResponse{OrderID: 3, Price: 99, Amount: 2},
		// A negative amount bids for funding
		&RawFundingBookLevelResponse{OfferID: 4, Period: 30, Rate: 0.0001, Amount: -1000},
		&RawFundingBookLevelResponse{OfferID: 5, Period: 2, Rate: 0.0002, Amount: 500},
	} {
		addBookLevel(book, level)
	}
	assert.Equal(t, &orderbook.Book{
		Bids: orderbook.Levels{{ID: 1, Price: 100, Amount: 0.5}, {ID: 3, Price: 99, Amount: 2}, {ID: 4, Price: 0.0001, Amount: 1000, Period: 30}},
		Asks: orderbook.Levels{{ID: 2, Price: 101, Amount: 0.25}, {ID: 5, Price: 0.0002, Amount: 500, Period: 2}},
	}, book, "addBookLevel should add each level to the end of its side")
}

func TestContextWithCredentials(t *testing.T) {
	t.Parallel()
	first := &accounts.Credentials{Key: "account-a-key", Secret: "account-a-secret"}
	second := &accounts.Credentials{Key: "account-b-key", Secret: "account-b-secret"}
	every := &accounts.Credentials{Key: "account-c-key", Secret: "account-c-secret", ClientID: "account-c-client", PEMKey: "account-c-pem", SubAccount: "desk", OneTimePassword: "account-c-otp", SecretBase64Decoded: true}
	override, named := *every, *first
	override.SubAccount, named.SubAccount = "another desk", "main"
	for _, tc := range []struct {
		name                       string
		configured, inContext, exp *accounts.Credentials
		subAccount                 string
	}{
		{name: "the configured account", configured: first, exp: first},
		{name: "every credential of the configured account", configured: every, exp: every},
		{name: "a sub account the context names", configured: every, subAccount: override.SubAccount, exp: &override},
		{name: "the context's account", configured: first, inContext: every, exp: every},
		{name: "the context's account, configured too", configured: every, inContext: every, exp: every},
		{name: "the context's account, with none configured", inContext: every, exp: every},
		{name: "the context's account, over a sub account it names too", configured: first, inContext: every, subAccount: override.SubAccount, exp: every},
		{name: "the context's account, its sub account named main and the configured one's unnamed", configured: first, inContext: &named, exp: &named},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newRefusingTestExchange(t)
			ex.SetCredentials(tc.configured)
			ctx, store := t.Context(), new(accounts.ContextCredentialsStore)
			if tc.inContext != nil {
				store.Load(tc.inContext)
				ctx = context.WithValue(ctx, accounts.ContextCredentialsFlag, store)
			}
			if tc.subAccount != "" {
				ctx = accounts.DeploySubAccountOverrideToContext(ctx, tc.subAccount)
			}
			ctx, err := ex.contextWithCredentials(ctx)
			require.NoError(t, err, "contextWithCredentials must not error with credentials")
			ex.SetCredentials(second)
			store.Load(second)
			creds, err := ex.GetCredentials(ctx)
			require.NoError(t, err, "GetCredentials must not error")
			assert.Equal(t, tc.exp, creds, "contextWithCredentials should keep the account, whatever is configured or loaded since")
		})
	}

	t.Run("no account, or authentication turned off", func(t *testing.T) {
		t.Parallel()
		ex := newRefusingTestExchange(t)
		ex.SkipAuthCheck = false
		ex.SetCredentials(nil)
		_, err := ex.contextWithCredentials(t.Context())
		assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "contextWithCredentials should return the error resolving the credentials")
		ex.SetCredentials(first)
		ex.API.AuthenticatedSupport, ex.API.AuthenticatedWebsocketSupport = false, false
		_, err = ex.contextWithCredentials(t.Context())
		assert.ErrorIs(t, err, exchange.ErrAuthenticationSupportNotEnabled, "contextWithCredentials should tell authentication turned off from missing credentials")
	})
	t.Run("the caller's cancellation", func(t *testing.T) {
		t.Parallel()
		caller, cancel := context.WithCancel(t.Context())
		ctx, err := newRefusingTestExchange(t).contextWithCredentials(caller)
		require.NoError(t, err, "contextWithCredentials must not error with credentials")
		cancel()
		assert.ErrorIs(t, ctx.Err(), context.Canceled, "contextWithCredentials should keep the caller's cancellation")
	})

	// A status cut short has ModifyOrder read the order's trades when the amount changes, and a trade newer than the
	// order's last update has GetOrderInfo read the order again
	o := testOrderRecord{id: 1, symbol: "tBTCUSD", orderType: "EXCHANGE LIMIT", status: "... 100.0(0.5)", amount: 0.5, original: 1, price: 100}
	orders := testOrderRecords([]testOrderRecord{o})
	filled, later := testRecords(o.trade("1", "1678987199448", "0.5")), testRecords(o.trade("1", "1678987199450", "0.5"))
	const (
		movement = `[1,"BTC","BITCOIN",null,null,1678987199446,1678987199446,null,null,"COMPLETED",null,null,-1,-0.1,null,null,"address",null,null,null,"transaction",null]`

		transferMethods = `[[["BITCOIN",["BTC"]]]]`
	)
	movements := `[` + strings.Repeat(movement+",", movementsPageLimit-1) + movement + `]`
	historyPage := testOrderRecords(slices.Repeat([]testOrderRecord{o}, ordersHistoryPageLimit))
	history := func(ctx context.Context, ex *Exchange, pairs ...currency.Pair) error {
		_, err := ex.GetOrderHistory(ctx, &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: pairs, Side: order.AnySide, Type: order.AnyType})
		return err
	}
	positions := func(ctx context.Context, ex *Exchange, pairs ...currency.Pair) error {
		now := time.Now()
		_, err := ex.GetFuturesPositionOrders(ctx, &futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: pairs, StartDate: now.Add(-time.Hour), EndDate: now})
		return err
	}
	wallet := func(walletType string, c currency.Code) []string {
		return []string{`[["` + walletType + `","` + c.String() + `",1,0,1,null,null]]`}
	}
	balances := func(a asset.Item, c currency.Code) func(context.Context, *Exchange) error {
		return func(ctx context.Context, ex *Exchange) error {
			if _, err := ex.UpdateAccountBalances(ctx, a); err != nil {
				return err
			}
			// The account has changed by now, and what was read is the first's
			_, err := ex.Accounts.GetBalance("", first, a, c)
			return err
		}
	}
	for _, tc := range []struct {
		name    string
		public  int // public is how many requests the call makes first that carry no account
		replies []string
		call    func(ctx context.Context, ex *Exchange) error
	}{
		{name: "UpdateAccountBalances of spot", replies: wallet(WalletTypeExchange, currency.BTC), call: balances(asset.Spot, currency.BTC)},
		{name: "UpdateAccountBalances of margin", replies: wallet(WalletTypeMargin, currency.USD), call: balances(asset.Margin, currency.USD)},
		{name: "UpdateAccountBalances of margin funding", replies: wallet(WalletTypeFunding, currency.USD), call: balances(asset.MarginFunding, currency.USD)},
		{name: "UpdateAccountBalances of USDT margined futures", replies: wallet(WalletTypeMargin, testDerivativePair.Quote), call: balances(asset.USDTMarginedFutures, testDerivativePair.Quote)},
		{name: "UpdateAccountBalances of coin margined futures", replies: wallet(WalletTypeMargin, testCoinMarginedPair.Quote), call: balances(asset.CoinMarginedFutures, testCoinMarginedPair.Quote)},
		{name: "GetAccountFundingHistory", replies: []string{movements, `[]`}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetAccountFundingHistory(ctx)
			return err
		}},
		{name: "GetWithdrawalsHistory", replies: []string{movements, `[]`}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetWithdrawalsHistory(ctx, currency.BTC, asset.Spot)
			return err
		}},
		{name: "ModifyOrder", replies: []string{orders, `[]`, filled, `[1678988263842,"ou-req",null,null,[1],null,"SUCCESS","Submitting update"]`}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.ModifyOrder(ctx, &order.Modify{OrderID: "1", AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Side: order.Buy, Amount: 2})
			return err
		}},
		{name: "ModifyOrder of a price", replies: []string{orders, `[1678988263842,"ou-req",null,null,[1],null,"SUCCESS","Submitting update"]`}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.ModifyOrder(ctx, &order.Modify{OrderID: "1", AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Side: order.Buy, Price: 101})
			return err
		}},
		{name: "CancelAllOrders", replies: []string{`[1678988263842,"oc_multi-req",null,null,` + orders + `,null,"SUCCESS","Submitting 1 order cancellations."]`}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelAllOrders(ctx, nil)
			return err
		}},
		{name: "CancelAllOrders of a pair", replies: []string{orders, `[1678988263842,"oc_multi-req",null,null,` + orders + `,null,"SUCCESS","Submitting 1 order cancellations."]`}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelAllOrders(ctx, &order.Cancel{AssetType: asset.Spot, Pair: currency.NewBTCUSD()})
			return err
		}},
		{name: "CancelAllOrders of a side", replies: []string{orders, `[1678988263842,"oc_multi-req",null,null,` + orders + `,null,"SUCCESS","Submitting 1 order cancellations."]`}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelAllOrders(ctx, &order.Cancel{Side: order.Buy})
			return err
		}},
		{name: "CancelAllOrders of a type", replies: []string{orders, `[1678988263842,"oc_multi-req",null,null,` + orders + `,null,"SUCCESS","Submitting 1 order cancellations."]`}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelAllOrders(ctx, &order.Cancel{Type: order.Limit})
			return err
		}},
		{name: "GetOrderInfo", replies: []string{`[]`, orders, later, `[]`, orders, later}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetOrderInfo(ctx, "1", currency.NewBTCUSD(), asset.Spot)
			return err
		}},
		{name: "GetOrderHistory", replies: []string{historyPage, `[]`}, call: func(ctx context.Context, ex *Exchange) error {
			return history(ctx, ex)
		}},
		{name: "GetOrderHistory of a pair", replies: []string{historyPage, `[]`}, call: func(ctx context.Context, ex *Exchange) error {
			return history(ctx, ex, currency.NewBTCUSD())
		}},
		{name: "GetOrderHistory of two pairs", replies: []string{`[]`, `[]`}, call: func(ctx context.Context, ex *Exchange) error {
			return history(ctx, ex, currency.NewBTCUSD(), testETHUSD)
		}},
		{name: "GetFuturesPositionOrders", replies: []string{`[]`, `[]`, `[]`, `[]`}, call: func(ctx context.Context, ex *Exchange) error {
			return positions(ctx, ex, testDerivativePair, testDerivativePair)
		}},
		{name: "GetFuturesPositionOrders of a contract", replies: []string{`[]`, `[]`}, call: func(ctx context.Context, ex *Exchange) error {
			return positions(ctx, ex, testDerivativePair)
		}},
		{name: "SubmitOrder over REST", replies: []string{`[1678988263842,"on-req",null,null,` + orders + `,null,"SUCCESS","Submitting limit buy order for 1 BTC."]`}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.SubmitOrder(ctx, &order.Submit{Exchange: ex.Name, AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100})
			return err
		}},
		{name: "CancelOrder over REST", replies: []string{`[1678988263842,"oc-req",null,null,` + o.String() + `,null,"SUCCESS","Submitted for cancellation; waiting for confirmation (ID: 1)."]`}, call: func(ctx context.Context, ex *Exchange) error {
			return ex.CancelOrder(ctx, &order.Cancel{OrderID: "1", AssetType: asset.Spot, Pair: currency.NewBTCUSD()})
		}},
		{name: "GetDepositAddress", public: 1, replies: []string{transferMethods, `[1568738594687,"acc_dep",null,null,[null,"BITCOIN","BTC",null,"address",null],null,"SUCCESS","success"]`}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetDepositAddress(ctx, currency.BTC, "", "")
			return err
		}},
		{name: "WithdrawCryptocurrencyFunds", public: 1, replies: []string{transferMethods, `[1568742390999,"acc_wd-req",null,null,[13080092,null,"bitcoin",null,"exchange",0.01,null,null,0.0004],null,"SUCCESS","Your withdrawal request has been successfully submitted."]`}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.WithdrawCryptocurrencyFunds(ctx, &withdraw.Request{Exchange: ex.Name, Currency: currency.BTC, Amount: 0.01, Type: withdraw.Crypto, Crypto: withdraw.CryptoRequest{Address: "address"}})
			return err
		}},
	} {
		t.Run(tc.name+", no account", func(t *testing.T) {
			t.Parallel()
			ex := newRefusingTestExchange(t)
			ex.SkipAuthCheck = false
			ex.SetCredentials(nil)
			ctx := &changingContext{Context: t.Context(), change: func() { ex.SetCredentials(first) }}
			assert.ErrorIs(t, tc.call(ctx, ex), exchange.ErrCredentialsAreEmpty, "the call should return the error of its first look-up of its account")
		})
		for _, configured := range []bool{true, false} {
			t.Run(tc.name+", configured account "+strconv.FormatBool(configured), func(t *testing.T) {
				t.Parallel()
				store := new(accounts.ContextCredentialsStore)
				store.Load(first)
				ctx, account := t.Context(), first
				if !configured {
					ctx, account = context.WithValue(ctx, accounts.ContextCredentialsFlag, store), second
				}
				var mu sync.Mutex
				var ex *Exchange
				var keys []string
				change := func() {
					ex.SetCredentials(second)
					store.Load(second)
				}
				ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					defer mu.Unlock()
					keys = append(keys, r.Header.Get("bfx-apikey"))
					// The account changes before the first request's reply arrives, or else before the call looks it up again
					change()
					_, err := w.Write([]byte(tc.replies[min(len(keys), len(tc.replies))-1]))
					assert.NoError(t, err, "Writing the response should not error")
				}))
				ex.SetCredentials(account)
				require.NoError(t, tc.call(&changingContext{Context: ctx, change: change}, ex), "the call must not error")
				mu.Lock()
				defer mu.Unlock()
				assert.Equal(t, slices.Concat(make([]string, tc.public), slices.Repeat([]string{first.Key}, len(tc.replies)-tc.public)), keys, "every signed request should be made for the account the call began with")
			})
		}
	}
}

func TestUpdateAccountBalances(t *testing.T) {
	t.Parallel()
	_, err := e.UpdateAccountBalances(t.Context(), asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported, "UpdateAccountBalances must refuse an asset Bitfinex has no wallet for")
	_, err = newRefusingServerExchange(t, `["error",10100,"apikey: invalid"]`).UpdateAccountBalances(t.Context(), asset.Spot)
	var apiErr *APIError
	assert.ErrorAs(t, err, &apiErr, "UpdateAccountBalances should return the error Bitfinex reports")
	for name, reply := range map[string]string{
		"a read that can't be saved":                                     `[["exchange","BTC",1,0,1]]`,
		"a read holding a wallet without a currency that can't be saved": `[["exchange","BTC",1,0,1,null,null],["exchange","",4,0,4,null,null]]`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := newResponseServerExchange(t, reply)
			ex.Accounts.Exchange = failedCredentialLookup{Exchange: ex}
			_, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
			assert.ErrorIs(t, err, errCredentialLookup, "UpdateAccountBalances should return the error saving the balances")
		})
	}
	for name, tc := range map[string]struct {
		reply  string
		err    error
		totals map[currency.Code]float64
	}{
		"wallet events during a read": {
			reply:  `[["exchange","USD",60000,0,60000,null,null],["margin","XRP",5,0,5,null,null],["margin","UST",9,0,9,null,null]]`,
			totals: map[currency.Code]float64{currency.USD: 10000, currency.BTC: 1, currency.XRP: 0, currency.UST: 9},
		},
		"wallet events during a read holding a wallet without a currency": {
			reply:  `[["exchange","",4,0,4,null,null],["exchange","USD",60000,0,60000,null,null],["margin","XRP",5,0,5,null,null],["margin","UST",9,0,9,null,null]]`,
			err:    currency.ErrCurrencyCodeEmpty,
			totals: map[currency.Code]float64{currency.USD: 10000, currency.BTC: 1, currency.ETH: 3, currency.XRP: 0, currency.UST: 9},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// The bubble's clock dates an event during a read after its request, as a coarse system clock may not
			synctest.Test(t, func(t *testing.T) {
				var ex *Exchange
				handle := func(wallet string) {
					time.Sleep(time.Nanosecond)
					assert.NoErrorf(t, ex.wsHandleWalletUpdate(t.Context(), &sentConnection{}, []byte(`[0,"wu",`+wallet+`]`)), "wsHandleWalletUpdate should store %s", wallet)
				}
				reply, events := tc.reply, []string{`["exchange","USD",10000,0,10000,null,null]`, `["exchange","BTC",1,0,1,null,null]`, `["margin","XRP",0,0,0,null,null]`}
				ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					for _, wallet := range events {
						handle(wallet)
					}
					_, err := w.Write([]byte(reply))
					assert.NoError(t, err, "Writing the response should not error")
				}))
				assertTotals := func(exp map[currency.Code]float64, msg string) {
					t.Helper()
					stored, err := ex.Accounts.CurrencyBalances(nil, asset.All)
					require.NoError(t, err, "CurrencyBalances must not error")
					totals := make(map[currency.Code]float64, len(stored))
					for c, b := range stored {
						totals[c] = b.Total
					}
					assert.Equal(t, exp, totals, msg)
				}

				handle(`["exchange","ETH",3,0,3,null,null]`)
				subAccts, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
				require.ErrorIs(t, err, tc.err, "UpdateAccountBalances must return the expected error")
				assert.Len(t, subAccts, 1, "UpdateAccountBalances should return one wallet")
				assertTotals(tc.totals, "UpdateAccountBalances should keep the balances stored during the read, over the older reply's")
				if tc.err == nil {
					stored, err := ex.Accounts.SubAccounts(nil, asset.Spot)
					require.NoError(t, err, "SubAccounts must not error")
					assert.Equal(t, stored, subAccts, "UpdateAccountBalances should return the spot wallet as stored")
				}

				reply, events = `[["exchange","USD",7,0,7,null,null]]`, nil
				_, err = ex.UpdateAccountBalances(t.Context(), asset.Spot)
				require.NoError(t, err, "UpdateAccountBalances must not error")
				assertTotals(map[currency.Code]float64{currency.USD: 7}, "a later read should replace the balances the events stored")
			})
		})
	}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ex := newWrapperTestExchange(t)
	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for _, a := range []asset.Item{asset.Spot, asset.Margin, asset.MarginFunding, asset.USDTMarginedFutures, asset.CoinMarginedFutures} {
		t.Run(a.String(), func(t *testing.T) {
			subAccts, err := ex.UpdateAccountBalances(t.Context(), a)
			require.NoErrorf(t, err, "UpdateAccountBalances must not error for %s", a)
			require.Lenf(t, subAccts, 1, "UpdateAccountBalances must return %s's wallet", a)
			assert.Equalf(t, a, subAccts[0].AssetType, "UpdateAccountBalances should return the %s wallet", a)
			if !mockTests {
				return
			}
			switch a {
			case asset.Spot:
				assert.Equal(t, accounts.CurrencyBalances{currency.UST: {Currency: currency.UST, Total: 19788.6529257, Free: 19788.6529257, UpdatedAt: subAccts[0].Balances[currency.UST].UpdatedAt}}, subAccts[0].Balances, "the exchange wallet should hold its balances")
			case asset.Margin:
				assert.Empty(t, subAccts[0].Balances, "the margin wallet should hold nothing beside the derivatives' collateral")
			case asset.MarginFunding:
				b := subAccts[0].Balances[currency.BTC]
				assert.Equal(t, 0.5, b.Total, "the funding wallet should hold its balance")
				assert.Zero(t, b.Free, "a balance whose available amount Bitfinex has not calculated should not be free")
				assert.Equal(t, 0.5, b.Hold, "a balance whose available amount Bitfinex has not calculated should be held")
			case asset.USDTMarginedFutures:
				c := testDerivativePair.Quote
				assert.Equal(t, accounts.CurrencyBalances{c: {Currency: c, Total: 500, Free: 300, Hold: 200, UpdatedAt: subAccts[0].Balances[c].UpdatedAt}}, subAccts[0].Balances, "the derivatives wallet should fund USDT margined futures with its USTF0")
			case asset.CoinMarginedFutures:
				c := testCoinMarginedPair.Quote
				assert.Equal(t, accounts.CurrencyBalances{c: {Currency: c, Total: 0.01, Free: 0.01, UpdatedAt: subAccts[0].Balances[c].UpdatedAt}}, subAccts[0].Balances, "the derivatives wallet should fund coin margined futures with its BTCF0")
			}
		})
	}
}

func TestUpdateAccountBalancesStoresEveryWallet(t *testing.T) { //nolint:tparallel // The cases read ex's account store in order
	t.Parallel()
	replies := []string{
		// Led by a wallet of a type Bitfinex may yet add, which funds no asset GCT knows, with a zero balance, a negative
		// available balance, and interest the funding wallet has yet to settle, which is no part of its balance
		`[["novel","XRP",4,0,4],["exchange","BTC",1,0,1],["exchange","ETH",0,0,0],["margin","ETH",2,0,2],["margin","UST",1,0,-0.5],["funding","USD",3,0.5,3],["margin","USTF0",500,0,300],["margin","BTCF0",0.01,0,0.01]]`,
		// The ETH has since moved from the margin wallet to the exchange wallet, beside the same unknown wallet
		`[["exchange","BTC",1,0,1],["exchange","ETH",2,0,2],["novel","XRP",4,0,4],["funding","USD",3,0,3],["margin","USTF0",500,0,300],["margin","BTCF0",0.01,0,0.01]]`,
		// The exchange wallet's BTC has since grown, behind a wallet of each known type without a currency
		`[["exchange","",1,0,1],["margin","",1,0,1],["funding","",1,0,1],["exchange","BTC",5,0,5]]`,
		// And every wallet has since been emptied
		`[]`,
	}
	var requests int
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, err := w.Write([]byte(replies[min(requests, len(replies)-1)]))
		requests++
		assert.NoError(t, err, "Writing the response should not error")
	}))
	counter := &credentialLookupCounter{Exchange: ex}
	ex.Accounts.Exchange = counter
	creds := &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret}
	// The engine's portfolio manager updates spot alone
	subAccts, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
	require.NoError(t, err, "UpdateAccountBalances must not error")
	require.Len(t, subAccts, 1, "UpdateAccountBalances must return one wallet")
	assert.Equal(t, asset.Spot, subAccts[0].AssetType, "UpdateAccountBalances should return the spot wallet")
	assert.Equal(t, 1, requests, "UpdateAccountBalances should read the wallets once")
	assert.Equal(t, 1, counter.lookups, "UpdateAccountBalances should store every wallet in one save")
	stored, err := ex.Accounts.SubAccounts(creds, asset.Spot)
	require.NoError(t, err, "SubAccounts must not error")
	assert.Equal(t, stored, subAccts, "UpdateAccountBalances should return the spot wallet as stored")
	assertWalletBalances(t, ex, map[asset.Item]map[currency.Code][3]float64{
		asset.Spot:                {currency.BTC: {1, 1, 0}, currency.ETH: {0, 0, 0}},
		asset.Margin:              {currency.ETH: {2, 2, 0}, currency.UST: {1, -0.5, 1.5}},
		asset.MarginFunding:       {currency.USD: {3, 3, 0}},
		asset.USDTMarginedFutures: {testDerivativePair.Quote: {500, 300, 200}},
		asset.CoinMarginedFutures: {testCoinMarginedPair.Quote: {0.01, 0.01, 0}},
	})
	for _, a := range walletAssets {
		_, err = ex.Accounts.GetBalance("", creds, a, currency.XRP)
		assert.ErrorIsf(t, err, accounts.ErrNoBalances, "UpdateAccountBalances should store no %s balance from a wallet of an unknown type", a)
	}

	_, err = ex.UpdateAccountBalances(t.Context(), asset.MarginFunding)
	require.NoError(t, err, "UpdateAccountBalances must not error")
	assert.Equal(t, 2, requests, "UpdateAccountBalances should read the wallets once an update")
	assert.Equal(t, 2, counter.lookups, "UpdateAccountBalances should store every wallet in one save an update")
	assertWalletBalances(t, ex, map[asset.Item]map[currency.Code][3]float64{asset.Spot: {currency.BTC: {1, 1, 0}, currency.ETH: {2, 2, 0}}})
	_, err = ex.Accounts.GetBalance("", creds, asset.Margin, currency.ETH)
	assert.ErrorIs(t, err, accounts.ErrNoBalances, "UpdateAccountBalances should remove a balance a wallet no longer holds, whichever asset it updates")

	_, err = ex.UpdateAccountBalances(t.Context(), asset.Spot)
	assert.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "UpdateAccountBalances should report a wallet without a currency")
	for _, w := range []string{WalletTypeExchange, WalletTypeMargin, WalletTypeFunding} {
		assert.ErrorContainsf(t, err, w+" wallet", "UpdateAccountBalances should report the %s wallet among those without a currency", w)
	}
	// The read cannot be taken to list every balance, so it removes none
	assertWalletBalances(t, ex, map[asset.Item]map[currency.Code][3]float64{
		asset.Spot:          {currency.BTC: {5, 5, 0}, currency.ETH: {2, 2, 0}},
		asset.MarginFunding: {currency.USD: {3, 3, 0}},
	})
	_, err = ex.Accounts.CurrencyBalances(nil, asset.All)
	assert.NoError(t, err, "the stored balances should collate, as UpdateAccountBalances should store none without a currency")

	_, err = ex.UpdateAccountBalances(t.Context(), asset.Spot)
	require.NoError(t, err, "UpdateAccountBalances must not error")
	// The cases read ex's account store and assign the test's err, as the checks above do, so they run in order
	for a, c := range map[asset.Item]currency.Code{asset.Spot: currency.BTC, asset.MarginFunding: currency.USD, asset.USDTMarginedFutures: testDerivativePair.Quote} {
		t.Run(a.String(), func(t *testing.T) {
			_, err = ex.Accounts.GetBalance("", creds, a, c)
			assert.ErrorIsf(t, err, accounts.ErrNoBalances, "UpdateAccountBalances should remove the %s %s balance once no wallet is listed", a, c)
		})
	}
}

func TestValidateAPICredentials(t *testing.T) {
	t.Parallel()
	t.Run("refused credentials", func(t *testing.T) {
		t.Parallel()
		var apiErr *APIError
		assert.ErrorAs(t, newRefusingServerExchange(t, `["error",10100,"apikey: invalid"]`).ValidateAPICredentials(t.Context(), asset.Spot), &apiErr, "ValidateAPICredentials should return the error Bitfinex refuses the credentials with")
	})
	t.Run("an asset Bitfinex does not trade", func(t *testing.T) {
		t.Parallel()
		assert.ErrorIs(t, newUnavailableServerExchange(t).ValidateAPICredentials(t.Context(), asset.Options), asset.ErrNotSupported, "ValidateAPICredentials should check the asset given")
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	assert.NoError(t, newWrapperTestExchange(t).ValidateAPICredentials(t.Context(), asset.Spot), "ValidateAPICredentials should not error")
}

// testDeposit is a deposit of BTC in a movements history. testMovements is the history of USDT, a deposit charged for
// between two withdrawals, the second cancelled with no fee
const testDeposit = `[13105604,"BTC","BITCOIN",null,null,1569348775000,1569349000000,null,null,"PENDING",null,null,"0.5","0",null,null,"BITCOIN_ADDRESS",null,null,null,"TXID3","savings"]`

const testMovements = `[[13105603,"UST","TETHERUSX",null,null,1569348774000,1569349000000,null,null,"COMPLETED",null,null,"-26.5","-1.35",null,null,"TO","MEMO",null,null,"TXID","rent"],` +
	`[13105602,"UST","TETHERUSE",null,null,1569348773000,1569348900000,null,null,"COMPLETED",null,null,"24","-0.5",null,null,"DEPOSIT",null,null,null,"TXID2",null],` +
	`[13105601,"UST","TETHERUSX",null,null,1569348772000,1569348800000,null,null,"CANCELED",null,null,"-3","0",null,null,"TO",null,null,null,null,null]]`

func TestGetAccountFundingHistory(t *testing.T) {
	// Not parallel, as other tests sharing the CPU could push it past its time limits
	_, err := newRefusingServerExchange(t, `["error",10100,"apikey: invalid"]`).GetAccountFundingHistory(t.Context())
	var apiErr *APIError
	assert.ErrorAs(t, err, &apiErr, "GetAccountFundingHistory should return the error Bitfinex reports")
	for _, tc := range []struct {
		name, movements string
		skipped         int
	}{
		{name: "a deposit between withdrawals", movements: testMovements, skipped: 1},
		{name: "another currency's deposit before them", movements: "[" + testDeposit + "," + testMovements[1:]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex := newPathResponseServerExchange(t, map[string]string{"/v2/auth/r/movements/hist": tc.movements})
			history, err := ex.GetAccountFundingHistory(t.Context())
			require.NoError(t, err, "GetAccountFundingHistory must not error")
			assert.Equal(t, []exchange.FundingHistory{
				{
					ExchangeName: ex.Name, Status: "PENDING", TransferID: "13105604", Description: "savings", Timestamp: time.UnixMilli(1569348775000), Currency: "BTC", Amount: 0.5,
					TransferType: "deposit", CryptoToAddress: "BITCOIN_ADDRESS", CryptoTxID: "TXID3", CryptoChain: "bitcoin",
				},
				{
					ExchangeName: ex.Name, Status: "COMPLETED", TransferID: "13105603", Description: "rent", Timestamp: time.UnixMilli(1569348774000), Currency: "UST", Amount: 26.5,
					Fee: 1.35, TransferType: "withdrawal", CryptoToAddress: "TO", CryptoTxID: "TXID", CryptoChain: "tetherusx",
				},
				{
					ExchangeName: ex.Name, Status: "COMPLETED", TransferID: "13105602", Timestamp: time.UnixMilli(1569348773000), Currency: "UST", Amount: 24,
					Fee: 0.5, TransferType: "deposit", CryptoToAddress: "DEPOSIT", CryptoTxID: "TXID2", CryptoChain: "tetheruse",
				},
				{
					ExchangeName: ex.Name, Status: "CANCELED", TransferID: "13105601", Timestamp: time.UnixMilli(1569348772000), Currency: "UST", Amount: 3,
					TransferType: "withdrawal", CryptoToAddress: "TO", CryptoChain: "tetherusx",
				},
			}[tc.skipped:], history, "GetAccountFundingHistory should report deposits and withdrawals as Bitfinex lists them")
		})
	}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	history, err := e.GetAccountFundingHistory(mockRequestContext(t))
	require.NoError(t, err, "GetAccountFundingHistory must not error")
	if !mockTests {
		return
	}
	require.Len(t, history, 2, "GetAccountFundingHistory must return every movement")
	assert.Equal(t, exchange.FundingHistory{
		ExchangeName: e.Name, Status: "COMPLETED", TransferID: "13105603", Timestamp: time.UnixMilli(1569348774000), Currency: "ETH", Amount: 0.26300954,
		Fee: 0.00135, TransferType: "withdrawal", CryptoToAddress: "DESTINATION_ADDRESS", CryptoTxID: "TRANSACTION_ID", CryptoChain: "ethereum",
	}, history[0], "a withdrawal should be reported with its positive amount and fee, and the method it moved over")
	assert.Equal(t, "deposit", history[1].TransferType, "a positive movement should be a deposit")
}

func TestGetWithdrawalsHistory(t *testing.T) {
	// Not parallel, as other tests sharing the CPU could push it past its time limits
	_, err := newRefusingServerExchange(t, `["error",10100,"apikey: invalid"]`).GetWithdrawalsHistory(t.Context(), currency.ETH, asset.Spot)
	var apiErr *APIError
	assert.ErrorAs(t, err, &apiErr, "GetWithdrawalsHistory should return the error Bitfinex reports")
	for _, tc := range []struct {
		name, path, movements string
		c                     currency.Code
	}{
		{name: "withdrawals of USDT around a deposit", path: "/v2/auth/r/movements/UST/hist", movements: testMovements, c: currency.USDT},
		{name: "withdrawals after another currency's deposit", path: "/v2/auth/r/movements/hist", movements: "[" + testDeposit + "," + testMovements[1:]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			history, err := newPathResponseServerExchange(t, map[string]string{tc.path: tc.movements}).GetWithdrawalsHistory(t.Context(), tc.c, asset.Spot)
			require.NoError(t, err, "GetWithdrawalsHistory must not error")
			assert.Equal(t, []exchange.WithdrawalHistory{
				{
					Status: "COMPLETED", TransferID: "13105603", Description: "rent", Timestamp: time.UnixMilli(1569348774000), Currency: "UST", Amount: 26.5,
					Fee: 1.35, TransferType: "withdrawal", CryptoToAddress: "TO", CryptoTxID: "TXID", CryptoChain: "tetherusx",
				},
				{Status: "CANCELED", TransferID: "13105601", Timestamp: time.UnixMilli(1569348772000), Currency: "UST", Amount: 3, TransferType: "withdrawal", CryptoToAddress: "TO", CryptoChain: "tetherusx"},
			}, history, "GetWithdrawalsHistory should report the withdrawals around its deposits as Bitfinex lists them")
		})
	}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ctx := mockRequestContext(t)
	// The cases share e and ctx in order, so each also checks that a call keeps nothing from the last
	for _, c := range []currency.Code{currency.ETH, currency.EMPTYCODE} {
		t.Run(subtestName(c.String()), func(t *testing.T) {
			history, err := e.GetWithdrawalsHistory(ctx, c, asset.Spot)
			require.NoErrorf(t, err, "GetWithdrawalsHistory must not error for currency %q", c)
			for i := range history {
				assert.Equal(t, "withdrawal", history[i].TransferType, "GetWithdrawalsHistory should return withdrawals alone")
			}
			if mockTests {
				require.Lenf(t, history, 1, "GetWithdrawalsHistory must leave out the deposit for currency %q", c)
				assert.Equal(t, 0.26300954, history[0].Amount, "a withdrawal's amount should be positive")
			}
		})
	}
}

func TestGetMovementsHistory(t *testing.T) {
	t.Parallel()
	_, err := newRefusingServerExchange(t, `["error",10020,"symbol: invalid"]`).getMovementsHistory(t.Context(), currency.ETH)
	var apiErr *APIError
	assert.ErrorAs(t, err, &apiErr, "getMovementsHistory should return the error Bitfinex reports")

	// Deposits and withdrawals alternate, up to four to a millisecond, so that a page can end inside one, and two of a kind
	// there differ only by ID. Those milliseconds are an hour and a millisecond apart, so that most aren't whole seconds.
	// Each movement started 10 minutes before its last update, by which the pager steps back, so a bound taken from when
	// one started would leave out the rest of its millisecond. A page holds 1,000, the most Bitfinex documents
	updatedAt := func(id int) int64 { return 1574181326000 + int64(id/4)*3600001 }
	for held, exp := range map[int][][2]int64{
		0:    {{0, 0}},
		1:    {{0, 0}},
		999:  {{0, 0}},
		1000: {{0, 0}, {0, updatedAt(1)}},
		1001: {{0, 0}, {0, updatedAt(2)}},
		1002: {{0, 0}, {0, updatedAt(3)}},
		2002: {{0, 0}, {0, updatedAt(1003)}, {0, updatedAt(4)}},
	} {
		t.Run(strconv.Itoa(held)+" movements", func(t *testing.T) {
			t.Parallel()
			times, rows := make([]int64, held), make([]string, held)
			for i := range rows {
				id := held - i
				times[i] = updatedAt(id)
				amount, fee, address := "-0.24", "-0.00135", "DESTINATION_ADDRESS"
				if id%2 == 0 {
					amount, fee, address = "0.24", "0", "DEPOSIT_ADDRESS"
				}
				started, updated := strconv.FormatInt(times[i]-600000, 10), strconv.FormatInt(times[i], 10)
				rows[i] = `[` + strconv.Itoa(id) + `,"ETH","ETHEREUM",null,null,` + started + `,` + updated + `,null,null,"COMPLETED",null,null,"` + amount + `","` + fee + `",null,null,"` + address + `",null,null,null,"TRANSACTION_ID",null]`
			}
			var served []MovementResponse
			require.NoError(t, json.Unmarshal([]byte(testRecords(rows...)), &served), "Unmarshal must not error for the movements held")
			row := func(i int) string { return rows[i] }
			var allWindows, ethWindows [][2]int64
			ex := newTestServerExchange(t, historyHandler(t, map[string]historyFixture{
				"/v2/auth/r/movements/hist":     {times: times, row: row, windows: &allWindows, limit: 1000},
				"/v2/auth/r/movements/ETH/hist": {times: times, row: row, windows: &ethWindows, limit: 1000},
			}))
			// The cases share ex, so each also checks that a call keeps nothing from the other
			for c, windows := range map[currency.Code]*[][2]int64{currency.EMPTYCODE: &allWindows, currency.ETH: &ethWindows} {
				t.Run(subtestName(c.String()), func(t *testing.T) {
					got, err := ex.getMovementsHistory(t.Context(), c)
					require.NoError(t, err, "getMovementsHistory must not error")
					assert.Equal(t, exp, *windows, "getMovementsHistory should read each page back from the last one's oldest update")
					require.Len(t, got, held, "getMovementsHistory must return every movement once")
					for i := range served {
						require.Equalf(t, served[i], got[i], "getMovementsHistory must return movement %d at index %d, as the server sent it", served[i].ID, i)
					}
				})
			}
		})
	}
}

func TestMovementChain(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "tetheruse", movementChain(&MovementResponse{Method: "TETHERUSE"}), "movementChain should give the method in lower case, as GetAvailableTransferChains does")
}

func TestMovementType(t *testing.T) {
	t.Parallel()
	for amount, exp := range map[types.Number]string{-0.24: "withdrawal", 0.26: "deposit"} {
		t.Run(exp, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, movementType(&MovementResponse{Amount: amount}), "movementType should call a movement of %v a %s", amount, exp)
		})
	}
}

func TestPageBack(t *testing.T) {
	t.Parallel()
	type record struct {
		id uint64
		at time.Time
	}
	ms := time.UnixMilli
	id := func(r *record) uint64 { return r.id }
	at := func(r *record) time.Time { return r.at }
	// errPagerStalled refuses a page past one per record, which only a pager no longer advancing asks for, so it fails
	// the test rather than hangs it
	errPagerStalled := errors.New("pager stalled")
	// errWindowRefused is Bitfinex's refusal of a window ending where it starts, time_interval: invalid
	errWindowRefused := errors.New("window ending where it starts")
	// serve returns a fetch serving history as Bitfinex does, newest first, records up to the end and from the start,
	// both included, refusing a window ending where it starts; a server ignoring the start also serves records before it
	serve := func(history []record, ignoreStart bool, limit int, starts, ends *[]time.Time) func(time.Time, time.Time) ([]record, error) {
		var pages int
		return func(start, end time.Time) ([]record, error) {
			pages++
			if pages > len(history)+1 {
				return nil, errPagerStalled
			}
			*starts, *ends = append(*starts, start), append(*ends, end)
			if !start.IsZero() && !end.IsZero() && !end.After(start) {
				return nil, errWindowRefused
			}
			var page []record
			for _, r := range history {
				if (end.IsZero() || !r.at.After(end)) && (ignoreStart || !r.at.Before(start)) && len(page) < limit {
					page = append(page, r)
				}
			}
			return page, nil
		}
	}
	history := []record{{9, ms(50)}, {8, ms(40)}, {7, ms(40)}, {6, ms(30)}, {5, ms(30)}, {4, ms(20)}, {3, ms(10)}}
	var starts, ends []time.Time
	got, err := pageBack(time.Time{}, time.Time{}, 3, serve(history, false, 3, &starts, &ends), id, at)
	require.NoError(t, err, "pageBack must not error")
	assert.Equal(t, history, got, "pageBack should return each record once, newest first")
	assert.Equal(t, []time.Time{{}, ms(40), ms(30), ms(20)}, ends, "each page should end at its predecessor's oldest record")

	starts, ends = nil, nil
	got, err = pageBack(ms(30), time.Time{}, 3, serve(history, false, 3, &starts, &ends), id, at)
	require.NoError(t, err, "pageBack must not error")
	assert.Equal(t, history[:5], got, "pageBack should return the records from the start")
	assert.Equal(t, []time.Time{{}, ms(40), ms(30)}, ends, "pageBack should page no further than the start")
	assert.Equal(t, []time.Time{ms(30), ms(30), ms(29)}, starts, "the page ending at the start should begin a millisecond earlier, as Bitfinex refuses a window ending where it starts")

	starts, ends = nil, nil
	got, err = pageBack(ms(35), time.Time{}, 3, serve(history, true, 3, &starts, &ends), id, at)
	require.NoError(t, err, "pageBack must not error")
	assert.Equal(t, history[:4], got, "pageBack should stop at a page reaching before the start")
	assert.Equal(t, []time.Time{{}, ms(40)}, ends, "pageBack should not fetch past a page reaching before the start")

	crowded := []record{{4, ms(20)}, {3, ms(20)}, {2, ms(20)}, {1, ms(20)}, {0, ms(10)}}
	_, err = pageBack(time.Time{}, time.Time{}, 3, serve(crowded, false, 3, &starts, &ends), id, at)
	assert.ErrorIs(t, err, errHistoryPageFull, "pageBack should error for a millisecond holding a page of records")

	t.Run("a later page refused", func(t *testing.T) {
		t.Parallel()
		var pages int
		got, err := pageBack(time.Time{}, time.Time{}, 3, func(time.Time, time.Time) ([]record, error) {
			pages++
			require.LessOrEqual(t, pages, 2, "pageBack must not ask again after an error")
			if pages == 1 {
				return history[:3], nil
			}
			return nil, errWindowRefused
		}, id, at)
		assert.ErrorIs(t, err, errWindowRefused, "pageBack should return the error of a later page")
		assert.Empty(t, got, "pageBack should not return part of a history")
	})

	t.Run("a first page with no end whose oldest record is at the start", func(t *testing.T) {
		t.Parallel()
		var starts, ends []time.Time
		got, err := pageBack(ms(30), time.Time{}, 3, serve([]record{{9, ms(50)}, {8, ms(40)}, {6, ms(30)}}, false, 3, &starts, &ends), id, at)
		require.NoError(t, err, "pageBack must not error for a first page with no end whose oldest record is at the start")
		assert.Equal(t, []record{{9, ms(50)}, {8, ms(40)}, {6, ms(30)}}, got, "pageBack should return each record from the start once, newest first")
		assert.Equal(t, []time.Time{ms(30), ms(29)}, starts, "the page ending at the start should begin a millisecond earlier")
		assert.Equal(t, []time.Time{{}, ms(30)}, ends, "each page should end at its predecessor's oldest record")
	})

	t.Run("an end with no start", func(t *testing.T) {
		t.Parallel()
		var starts, ends []time.Time
		got, err := pageBack(time.Time{}, ms(40), 3, serve(history, false, 3, &starts, &ends), id, at)
		require.NoError(t, err, "pageBack must not error for an end with no start")
		assert.Equal(t, history[1:], got, "pageBack should return every record to the end once, newest first")
		assert.Equal(t, []time.Time{ms(40), ms(30), ms(20)}, ends, "pageBack should read back from the end, each page ending at its predecessor's oldest record")
	})

	t.Run("a start in another location", func(t *testing.T) {
		t.Parallel()
		// The records' times are local, so a pager comparing times as values rather than instants misses the start
		var starts, ends []time.Time
		got, err := pageBack(ms(30).UTC(), ms(60), 3, serve([]record{{9, ms(50)}, {8, ms(40)}, {6, ms(30)}}, false, 3, &starts, &ends), id, at)
		require.NoError(t, err, "pageBack must not error for a start in another location")
		assert.Equal(t, []record{{9, ms(50)}, {8, ms(40)}, {6, ms(30)}}, got, "pageBack should return each record from the start once, newest first")
		assert.Len(t, starts, 2, "pageBack should read the page ending at the start")
	})

	t.Run("a window ending where it starts", func(t *testing.T) {
		t.Parallel()
		var starts, ends []time.Time
		_, err := pageBack(ms(30), ms(30), 3, serve(history, false, 3, &starts, &ends), id, at)
		assert.ErrorIs(t, err, errWindowRefused, "pageBack should ask for a window ending where it starts as given")
		assert.Equal(t, []time.Time{ms(30)}, starts, "pageBack should ask for the window given first")
	})

	t.Run("a record at the start first read on the page after", func(t *testing.T) {
		t.Parallel()
		// An order created at the start that closes between the two reads is in the order history for the second alone
		pages := [][]record{{{9, ms(50)}, {8, ms(40)}, {7, ms(30)}}, {{5, ms(30)}, {7, ms(30)}}}
		var starts, ends []time.Time
		fetch := func(start, end time.Time) ([]record, error) {
			starts, ends = append(starts, start), append(ends, end)
			if len(starts) > len(pages) {
				return nil, errPagerStalled
			}
			return pages[len(starts)-1], nil
		}
		got, err := pageBack(ms(30), ms(60), 3, fetch, id, at)
		require.NoError(t, err, "pageBack must not error for a record at the start first read on the page after")
		assert.Equal(t, []record{{9, ms(50)}, {8, ms(40)}, {7, ms(30)}, {5, ms(30)}}, got, "pageBack should keep each record once, a record first read on the page after included")
		assert.Equal(t, []time.Time{ms(30), ms(29)}, starts, "the page ending at the start should begin a millisecond earlier")
		assert.Equal(t, []time.Time{ms(60), ms(30)}, ends, "each page should end at its predecessor's oldest record")
	})

	t.Run("a page ending at the start", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			history []record
			// exp is what pageBack returns from a start of 30 ms, and starts and ends the windows it asks for
			exp          []record
			starts, ends []time.Time
			err          error
		}{
			{
				name:    "a full page whose oldest record is at the start",
				history: []record{{9, ms(50)}, {8, ms(40)}, {6, ms(30)}},
				exp:     []record{{9, ms(50)}, {8, ms(40)}, {6, ms(30)}},
				starts:  []time.Time{ms(30), ms(29)},
				ends:    []time.Time{ms(60), ms(30)},
			},
			{
				name:    "a full page whose oldest record, at the start, is not its last",
				history: []record{{9, ms(50)}, {7, ms(30)}, {8, ms(40)}, {6, ms(30)}},
				exp:     []record{{9, ms(50)}, {7, ms(30)}, {8, ms(40)}, {6, ms(30)}},
				starts:  []time.Time{ms(30), ms(29)},
				ends:    []time.Time{ms(60), ms(30)},
			},
			{
				name:    "records at the start on both sides of a page boundary",
				history: []record{{9, ms(50)}, {8, ms(40)}, {7, ms(30)}, {6, ms(30)}},
				exp:     []record{{9, ms(50)}, {8, ms(40)}, {7, ms(30)}, {6, ms(30)}},
				starts:  []time.Time{ms(30), ms(29)},
				ends:    []time.Time{ms(60), ms(30)},
			},
			{
				name:    "a second full page whose oldest record is at the start",
				history: []record{{9, ms(55)}, {8, ms(50)}, {7, ms(45)}, {6, ms(40)}, {5, ms(30)}},
				exp:     []record{{9, ms(55)}, {8, ms(50)}, {7, ms(45)}, {6, ms(40)}, {5, ms(30)}},
				starts:  []time.Time{ms(30), ms(30), ms(29)},
				ends:    []time.Time{ms(60), ms(45), ms(30)},
			},
			{
				name:    "a full page whose oldest record is a millisecond after the start",
				history: []record{{9, ms(50)}, {8, ms(40)}, {7, ms(31)}, {6, ms(30)}},
				exp:     []record{{9, ms(50)}, {8, ms(40)}, {7, ms(31)}, {6, ms(30)}},
				starts:  []time.Time{ms(30), ms(30)},
				ends:    []time.Time{ms(60), ms(31)},
			},
			{
				name:    "a record a millisecond before the start",
				history: []record{{9, ms(50)}, {8, ms(40)}, {7, ms(30)}, {6, ms(29)}},
				exp:     []record{{9, ms(50)}, {8, ms(40)}, {7, ms(30)}},
				starts:  []time.Time{ms(30), ms(29)},
				ends:    []time.Time{ms(60), ms(30)},
			},
			{
				name:    "two records at the start on a full page, then one before it",
				history: []record{{9, ms(50)}, {7, ms(30)}, {6, ms(30)}, {5, ms(29)}},
				exp:     []record{{9, ms(50)}, {7, ms(30)}, {6, ms(30)}},
				starts:  []time.Time{ms(30), ms(29)},
				ends:    []time.Time{ms(60), ms(30)},
			},
			{
				name:    "a full page of records a millisecond before the start",
				history: []record{{9, ms(50)}, {8, ms(40)}, {7, ms(30)}, {6, ms(29)}, {5, ms(29)}},
				exp:     []record{{9, ms(50)}, {8, ms(40)}, {7, ms(30)}},
				starts:  []time.Time{ms(30), ms(29)},
				ends:    []time.Time{ms(60), ms(30)},
			},
			{
				name:    "a full page reaching a millisecond before the start",
				history: []record{{9, ms(50)}, {8, ms(40)}, {7, ms(30)}, {6, ms(30)}, {5, ms(29)}, {4, ms(29)}},
				exp:     []record{{9, ms(50)}, {8, ms(40)}, {7, ms(30)}, {6, ms(30)}},
				starts:  []time.Time{ms(30), ms(29)},
				ends:    []time.Time{ms(60), ms(30)},
			},
			{
				name:    "a page of records from the start's millisecond",
				history: []record{{9, ms(40)}, {8, ms(30)}, {7, ms(30)}, {6, ms(30)}, {5, ms(30)}},
				starts:  []time.Time{ms(30), ms(29)},
				ends:    []time.Time{ms(60), ms(30)},
				err:     errHistoryPageFull,
			},
			{
				name:    "a first page all from the start's millisecond",
				history: []record{{8, ms(30)}, {7, ms(30)}, {6, ms(30)}, {5, ms(30)}},
				starts:  []time.Time{ms(30), ms(29)},
				ends:    []time.Time{ms(60), ms(30)},
				err:     errHistoryPageFull,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var starts, ends []time.Time
				got, err := pageBack(ms(30), ms(60), 3, serve(tc.history, false, 3, &starts, &ends), id, at)
				require.ErrorIs(t, err, tc.err, "pageBack must return the expected error")
				assert.Equal(t, tc.exp, got, "pageBack should return each record from the start once, in the order sent, or none with an error")
				assert.Equal(t, tc.starts, starts, "the page ending at the start should begin a millisecond earlier, as Bitfinex refuses a window ending where it starts")
				assert.Equal(t, tc.ends, ends, "each page should end at its predecessor's oldest record")
			})
		}
	})

	var calls int
	ignoringEnd := func(time.Time, time.Time) ([]record, error) {
		calls++
		if calls > len(history) {
			return nil, errPagerStalled
		}
		return history[:3], nil
	}
	_, err = pageBack(time.Time{}, time.Time{}, 3, ignoringEnd, id, at)
	assert.ErrorIs(t, err, errHistoryPageFull, "pageBack should error for a server ignoring the end")
	assert.Equal(t, 2, calls, "pageBack should stop paging a server ignoring the end at its second page")

	errPageRefused := errors.New("page refused")
	var refusals int
	// Pages after the refusal are empty, so a pager retrying it returns without the error rather than hangs
	refusedOnce := func(time.Time, time.Time) ([]record, error) {
		refusals++
		if refusals > 1 {
			return nil, nil
		}
		return nil, errPageRefused
	}
	_, err = pageBack(time.Time{}, time.Time{}, 3, refusedOnce, id, at)
	assert.ErrorIs(t, err, errPageRefused, "pageBack should return a page's error")
	assert.Equal(t, 1, refusals, "pageBack should not fetch again after a page is refused")
}

func TestGetRecentTrades(t *testing.T) {
	t.Parallel()
	t.Run("a refused request", func(t *testing.T) {
		t.Parallel()
		_, err := newResponseServerExchange(t, `["error",10020,"symbol: invalid"]`).GetRecentTrades(t.Context(), currency.NewBTCUSD(), asset.Spot)
		var apiErr *APIError
		assert.ErrorAs(t, err, &apiErr, "GetRecentTrades should return the error Bitfinex reports")
	})
	t.Run("a trade that cannot be saved", func(t *testing.T) {
		t.Parallel()
		ex := newResponseServerExchange(t, `[[1,1678987199446,0,82200]]`)
		ex.SetSaveTradeDataStatus(true)
		_, err := ex.GetRecentTrades(t.Context(), currency.NewBTCUSD(), asset.Spot)
		assert.ErrorContains(t, err, "received invalid trade data", "GetRecentTrades should report a trade with an amount of 0, which the save buffer refuses")
	})
	ex := newWrapperTestExchange(t)
	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for a, p := range map[asset.Item]currency.Pair{asset.Spot: currency.NewBTCUSD(), asset.MarginFunding: testFundingUSD, asset.USDTMarginedFutures: testDerivativePair} {
		t.Run(a.String(), func(t *testing.T) {
			trades, err := ex.GetRecentTrades(t.Context(), p, a)
			require.NoErrorf(t, err, "GetRecentTrades must not error for %s", a)
			require.NotEmptyf(t, trades, "GetRecentTrades must return %s trades", a)
			assert.Falsef(t, trades[0].Timestamp.After(trades[len(trades)-1].Timestamp), "GetRecentTrades should return %s trades oldest first", a)
			for i := range trades {
				assert.Positivef(t, trades[i].Amount, "a %s trade's amount should be positive, its side giving its sign", a)
			}
		})
	}
}

func TestGetHistoricTrades(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	histories := []struct {
		name, path string
		pair       currency.Pair
		asset      asset.Item
		// batch is how many trades share a time on a full page that ends at the start, step how far apart those times are,
		// and offset where in its second the window starts
		batch        int
		step, offset time.Duration
	}{
		{name: "pair", path: "/v2/trades/tBTCUSD/hist", pair: currency.NewBTCUSD(), asset: asset.Spot, batch: 2, step: time.Millisecond, offset: 437 * time.Millisecond},
		{name: "funding currency", path: "/v2/trades/fUSD/hist", pair: testFundingUSD, asset: asset.MarginFunding, batch: 100, step: time.Second},
	}
	tradeRow := func(a asset.Item, id string, at int64, amount, price float64) string {
		r := `[` + id + `,` + strconv.FormatInt(at, 10) + `,` + strconv.FormatFloat(amount, 'f', -1, 64) + `,` + strconv.FormatFloat(price, 'f', -1, 64)
		if a == asset.MarginFunding {
			r += `,2`
		}
		return r + `]`
	}
	t.Run("a full page whose oldest trades are at the start", func(t *testing.T) {
		t.Parallel()
		// Pair trades come two to a millisecond from a start partway through a second, and funding trades in batches on
		// whole seconds, as Bitfinex's do
		second := time.Now().Add(-4 * time.Hour).Truncate(time.Second)
		for _, tc := range histories {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				start := second.Add(tc.offset)
				end := start.Add(3 * time.Hour)
				times := make([]int64, tradesPageLimit+1)
				for i := range tradesPageLimit {
					times[i] = start.Add(time.Duration((tradesPageLimit-1-i)/tc.batch) * tc.step).UnixMilli()
				}
				times[tradesPageLimit] = start.UnixMilli() - 1
				amount := func(i int) float64 {
					if i%3 == 0 {
						return -0.01
					}
					return 0.01
				}
				price := func(i int) float64 { return 70000 + float64(i)/100 }
				row := func(i int) string {
					return tradeRow(tc.asset, strconv.Itoa(len(times)-i), times[i], amount(i), price(i))
				}
				var windows [][2]int64
				ex := newHistoryWindowExchange(t, tc.path, times, row, &windows)
				// trade.FilterTradesByTime leaves out the trades at the start, and a funding trade with a negative amount took
				// funding, so bought
				record := func(exchange, id string, p currency.Pair, a asset.Item, side order.Side, price, amount float64, at time.Time) string {
					return strings.Join([]string{exchange, id, p.String(), a.String(), side.String(), strconv.FormatFloat(price, 'f', -1, 64), strconv.FormatFloat(amount, 'f', -1, 64), at.UTC().Format(time.RFC3339Nano)}, " ")
				}
				want := make([]string, 0, tradesPageLimit)
				for i := range tradesPageLimit {
					if times[i] == start.UnixMilli() {
						continue
					}
					side := order.Buy
					if (amount(i) < 0) != (tc.asset == asset.MarginFunding) {
						side = order.Sell
					}
					want = append(want, record(ex.Name, strconv.Itoa(len(times)-i), tc.pair, tc.asset, side, price(i), 0.01, time.UnixMilli(times[i])))
				}
				trades, err := ex.GetHistoricTrades(t.Context(), tc.pair, tc.asset, start, end)
				require.NoErrorf(t, err, "GetHistoricTrades must not error for a full page whose oldest %s trades are at the start", tc.name)
				require.Lenf(t, trades, len(want), "GetHistoricTrades must return every %s trade after the start once", tc.name)
				got := make([]string, len(trades))
				for i := range trades {
					require.Falsef(t, i > 0 && trades[i].Timestamp.Before(trades[i-1].Timestamp), "GetHistoricTrades must return %s trades oldest first", tc.name)
					got[i] = record(trades[i].Exchange, trades[i].TID, trades[i].CurrencyPair, trades[i].AssetType, trades[i].Side, trades[i].Price, trades[i].Amount, trades[i].Timestamp)
				}
				slices.Sort(got)
				slices.Sort(want)
				for i := range want {
					require.Equalf(t, want[i], got[i], "GetHistoricTrades must return each %s trade as Bitfinex sent it", tc.name)
				}
				assert.Equalf(t, [][2]int64{{start.UnixMilli(), end.UnixMilli()}, {start.UnixMilli() - 1, start.UnixMilli()}}, windows, "GetHistoricTrades should read the page ending at the start from a millisecond earlier for %s trades", tc.name)
			})
		}
	})
	t.Run("one short of a page, all at one time", func(t *testing.T) {
		t.Parallel()
		// Bitfinex's funding trades come in batches at one time, some of more than 100
		at := time.UnixMilli(1798474263000)
		times := slices.Repeat([]int64{at.UnixMilli()}, tradesPageLimit-1)
		row := func(i int) string {
			return `[` + strconv.Itoa(len(times)-i) + `,` + strconv.FormatInt(times[i], 10) + `,-151,0.00041,20]`
		}
		var windows [][2]int64
		ex := newHistoryWindowExchange(t, "/v2/trades/fUSD/hist", times, row, &windows)
		trades, err := ex.GetHistoricTrades(t.Context(), testFundingUSD, asset.MarginFunding, at.Add(-time.Minute), at.Add(time.Minute))
		require.NoError(t, err, "GetHistoricTrades must not error")
		want, got := make([]string, len(times)), make([]string, len(trades))
		for i := range times {
			want[i] = strconv.Itoa(i + 1)
		}
		for i := range trades {
			got[i] = trades[i].TID
		}
		slices.Sort(want)
		slices.Sort(got)
		assert.Equal(t, want, got, "GetHistoricTrades should return every trade once")
		assert.Equal(t, [][2]int64{{at.Add(-time.Minute).UnixMilli(), at.Add(time.Minute).UnixMilli()}}, windows, "GetHistoricTrades should read no more after a page that is not full")
	})
	t.Run("a window within a millisecond", func(t *testing.T) {
		t.Parallel()
		start := time.UnixMilli(1678987199446)
		times := []int64{start.UnixMilli() + 1, start.UnixMilli()}
		row := func(i int) string {
			return `[` + strconv.Itoa(2-i) + `,` + strconv.FormatInt(times[i], 10) + `,0.01,70000]`
		}
		var windows [][2]int64
		ex := newHistoryWindowExchange(t, "/v2/trades/tBTCUSD/hist", times, row, &windows)
		trades, err := ex.GetHistoricTrades(t.Context(), currency.NewBTCUSD(), asset.Spot, start, start.Add(500*time.Microsecond))
		require.NoError(t, err, "GetHistoricTrades must not error")
		assert.Empty(t, trades, "GetHistoricTrades should leave out the trades at the start and after the end")
		assert.Equal(t, [][2]int64{{start.UnixMilli(), start.UnixMilli() + 1}}, windows, "GetHistoricTrades should end the window in the next millisecond, as Bitfinex refuses equal times")
	})
	t.Run("trades at the end, which Bitfinex sends and trade.FilterTradesByTime leaves out", func(t *testing.T) {
		t.Parallel()
		start := time.Now().Add(-4 * time.Hour).Truncate(time.Second).Add(437 * time.Millisecond)
		end := start.Add(3 * time.Hour)
		times := []int64{end.UnixMilli(), end.UnixMilli(), end.UnixMilli() - 1, start.UnixMilli() + 1}
		for _, tc := range histories {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				row := func(i int) string {
					return tradeRow(tc.asset, strconv.Itoa(len(times)-i), times[i], 0.01, 70000+float64(i)/100)
				}
				var windows [][2]int64
				ex := newHistoryWindowExchange(t, tc.path, times, row, &windows)
				trades, err := ex.GetHistoricTrades(t.Context(), tc.pair, tc.asset, start, end)
				require.NoErrorf(t, err, "GetHistoricTrades must not error for %s trades at the end", tc.name)
				ids := make([]string, len(trades))
				for i := range trades {
					ids[i] = trades[i].TID
				}
				require.Equalf(t, []string{"1", "2"}, ids, "GetHistoricTrades must return the %s trades before the end, oldest first, and leave out those at it", tc.name)
				for j, i := range []int{3, 2} {
					got := &trades[j]
					assert.Equalf(t, tradeFields(ex.Name, tc.pair, tc.asset, historicTradeSide(tc.asset), 70000+float64(i)/100, 0.01, time.UnixMilli(times[i])), tradeFields(got.Exchange, got.CurrencyPair, got.AssetType, got.Side, got.Price, got.Amount, got.Timestamp), "GetHistoricTrades should return the expected fields for %s trade %s", tc.name, got.TID)
				}
				assert.Equalf(t, [][2]int64{{start.UnixMilli(), end.UnixMilli()}}, windows, "GetHistoricTrades should read one page of %s trades for the window", tc.name)
			})
		}
	})
	// Each full page's trades are after the start and two milliseconds apart, but for those at its oldest time: two or
	// three on the first page, alike but for their IDs, and one or three left for the second, which may also hold a trade
	// five milliseconds older. Bitfinex's trades of one millisecond come back numbered in no order, so three on the first
	// page are listed out of order, and three left are numbered below, between and above them, the one between alike
	for _, shape := range []struct {
		name  string
		left  int
		older bool
	}{
		{name: "a full page and one trade left", left: 1},
		{name: "a full page and two trades left, one older than the first page", left: 1, older: true},
		{name: "a full page and three trades left at its oldest time, numbered below, between and above it", left: 3},
		{name: "a full page, three trades left at its oldest time, numbered below, between and above it, and one older", left: 3, older: true},
	} {
		name := shape.name
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			start := time.Now().Add(-4 * time.Hour).Truncate(time.Second).Add(437 * time.Millisecond)
			end := start.Add(3 * time.Hour)
			// The first page's trades at its oldest time, two or three
			firstAtOldest := tradesPageLimit - 2
			if shape.left == 3 {
				firstAtOldest--
			}
			times := make([]int64, tradesPageLimit+shape.left, tradesPageLimit+shape.left+1)
			for i := range times {
				times[i] = start.Add(time.Hour - time.Duration(2*min(i, firstAtOldest))*time.Millisecond).UnixMilli()
			}
			if shape.older {
				times = append(times, times[tradesPageLimit]-5)
			}
			// tradeID numbers the trades newest first, or with three left, the full page's oldest three 40, 20 and 30, those
			// left 5, 35 and 50,000, the older one 2, and the rest from 20,100 down in twos
			tradeID := func(i int) string {
				if shape.left == 1 {
					return strconv.Itoa(len(times) - i)
				}
				switch i - tradesPageLimit {
				case -3:
					return "40"
				case -2:
					return "20"
				case -1:
					return "30"
				case 0:
					return "5"
				case 1:
					return "35"
				case 2:
					return "50000"
				case 3:
					return "2"
				}
				return strconv.Itoa(100 + 2*(tradesPageLimit-i))
			}
			// values gives each trade's amount and price, a funding trade's rate, those on the first page at its oldest time
			// alike, and with three left, the one numbered between them too
			values := func(i int, funding bool) (amount, price float64) {
				if i > firstAtOldest && i < tradesPageLimit || (shape.left == 3 && i == tradesPageLimit+1) {
					i = firstAtOldest
				}
				amount = 0.01 + float64(i)/1e6
				if i%3 == 0 {
					amount = -amount
				}
				if funding {
					return amount, 0.0001 + float64(i)/1e8
				}
				return amount, 70000 + float64(i)/100
			}
			for _, tc := range histories {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					funding := tc.asset == asset.MarginFunding
					row := func(i int) string {
						amount, price := values(i, funding)
						return tradeRow(tc.asset, tradeID(i), times[i], amount, price)
					}
					var windows [][2]int64
					ex := newHistoryWindowExchange(t, tc.path, times, row, &windows)
					trades, err := ex.GetHistoricTrades(t.Context(), tc.pair, tc.asset, start, end)
					require.NoErrorf(t, err, "GetHistoricTrades must not error for %s trades, %s", tc.name, name)
					require.Lenf(t, trades, len(times), "GetHistoricTrades must return every %s trade once, those left for the second page included", tc.name)
					// Trades of one time come back in no set order, so each is found by its ID; a funding trade with a negative
					// amount took funding, so bought
					byID := make(map[string]int, len(trades))
					for i := range trades {
						require.Falsef(t, i > 0 && trades[i].Timestamp.Before(trades[i-1].Timestamp), "GetHistoricTrades must return %s trades oldest first", tc.name)
						byID[trades[i].TID] = i
					}
					for i := range times {
						amount, price := values(i, funding)
						side := order.Buy
						if (amount < 0) != funding {
							side = order.Sell
						}
						id := tradeID(i)
						j, ok := byID[id]
						require.Truef(t, ok, "GetHistoricTrades must return %s trade %s", tc.name, id)
						got := &trades[j]
						want := []string{ex.Name, tc.pair.Base.String(), tc.pair.Quote.String(), tc.asset.String(), side.String(), strconv.FormatFloat(price, 'f', -1, 64), strconv.FormatFloat(math.Abs(amount), 'f', -1, 64), time.UnixMilli(times[i]).UTC().Format(time.RFC3339Nano)}
						have := []string{got.Exchange, got.CurrencyPair.Base.String(), got.CurrencyPair.Quote.String(), got.AssetType.String(), got.Side.String(), strconv.FormatFloat(got.Price, 'f', -1, 64), strconv.FormatFloat(got.Amount, 'f', -1, 64), got.Timestamp.UTC().Format(time.RFC3339Nano)}
						require.Equalf(t, want, have, "GetHistoricTrades must return the expected fields for %s trade %s", tc.name, id)
					}
					assert.Equalf(t, [][2]int64{{start.UnixMilli(), end.UnixMilli()}, {start.UnixMilli(), times[tradesPageLimit-1]}}, windows, "GetHistoricTrades should read the second page of %s trades from the start to the first's oldest trade", tc.name)
				})
			}
		})
	}
	// The second page is full counting the first page's oldest trade, which it holds again, so a pager judging a page full
	// by what it adds, rather than by what Bitfinex sent, stops before the third
	t.Run("two full pages and a third with the trades left", func(t *testing.T) {
		t.Parallel()
		start := time.Now().Add(-4 * time.Hour).Truncate(time.Second).Add(437 * time.Millisecond)
		end := start.Add(3 * time.Hour)
		times := make([]int64, 2*tradesPageLimit+1)
		for i := range times {
			times[i] = start.Add(time.Hour - time.Duration(2*i)*time.Millisecond).UnixMilli()
		}
		for _, tc := range histories {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				row := func(i int) string {
					return tradeRow(tc.asset, strconv.Itoa(len(times)-i), times[i], 0.01+float64(i)/1e6, 70000+float64(i)/100)
				}
				var windows [][2]int64
				ex := newHistoryWindowExchange(t, tc.path, times, row, &windows)
				trades, err := ex.GetHistoricTrades(t.Context(), tc.pair, tc.asset, start, end)
				require.NoErrorf(t, err, "GetHistoricTrades must not error for three pages of %s trades", tc.name)
				require.Lenf(t, trades, len(times), "GetHistoricTrades must return every %s trade of three pages once", tc.name)
				byID := make(map[string]int, len(trades))
				for i := range trades {
					require.Falsef(t, i > 0 && trades[i].Timestamp.Before(trades[i-1].Timestamp), "GetHistoricTrades must return %s trades oldest first", tc.name)
					byID[trades[i].TID] = i
				}
				for i := range times {
					id := strconv.Itoa(len(times) - i)
					j, ok := byID[id]
					require.Truef(t, ok, "GetHistoricTrades must return %s trade %s of the three pages", tc.name, id)
					got := &trades[j]
					require.Equalf(t, tradeFields(ex.Name, tc.pair, tc.asset, historicTradeSide(tc.asset), 70000+float64(i)/100, 0.01+float64(i)/1e6, time.UnixMilli(times[i])), tradeFields(got.Exchange, got.CurrencyPair, got.AssetType, got.Side, got.Price, got.Amount, got.Timestamp), "GetHistoricTrades must return the expected fields for %s trade %s", tc.name, id)
				}
				assert.Equalf(t, [][2]int64{{start.UnixMilli(), end.UnixMilli()}, {start.UnixMilli(), times[tradesPageLimit-1]}, {start.UnixMilli(), times[2*tradesPageLimit-2]}}, windows, "GetHistoricTrades should read each page of %s trades from the start to its predecessor's oldest trade", tc.name)
			})
		}
	})
	ex := newWrapperTestExchange(t)
	start, end := historyWindow(time.Hour)
	_, err := ex.GetHistoricTrades(t.Context(), currency.NewBTCUSD(), asset.Spot, end, start)
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetHistoricTrades must refuse a window ending before it starts")
	t.Run("no start", func(t *testing.T) {
		t.Parallel()
		_, err := newUnavailableServerExchange(t).GetHistoricTrades(t.Context(), currency.NewBTCUSD(), asset.Spot, time.Time{}, end)
		assert.ErrorIs(t, err, common.ErrDateUnset, "GetHistoricTrades should need a start")
	})
	t.Run("a refused request", func(t *testing.T) {
		t.Parallel()
		_, err := newRefusingServerExchange(t, `["error",10020,"symbol: invalid"]`).GetHistoricTrades(t.Context(), currency.NewBTCUSD(), asset.Spot, start, end)
		var apiErr *APIError
		assert.ErrorAs(t, err, &apiErr, "GetHistoricTrades should return the error Bitfinex reports")
	})
	t.Run("a trade that cannot be saved", func(t *testing.T) {
		t.Parallel()
		saving := newResponseServerExchange(t, `[[1,1678987199446,0,82200]]`)
		saving.SetSaveTradeDataStatus(true)
		_, err := saving.GetHistoricTrades(t.Context(), currency.NewBTCUSD(), asset.Spot, time.UnixMilli(1678987199446), time.UnixMilli(1678987200446))
		assert.ErrorContains(t, err, "received invalid trade data", "GetHistoricTrades should report a trade with an amount of 0, which the save buffer refuses")
	})
	trades, err := ex.GetHistoricTrades(mockRequestContext(t), currency.NewBTCUSD(), asset.Spot, start, end)
	require.NoError(t, err, "GetHistoricTrades must not error")
	require.NotEmpty(t, trades, "GetHistoricTrades must return trades")
	for i := range trades {
		assert.Falsef(t, trades[i].Timestamp.Before(start) || trades[i].Timestamp.After(end), "trade %s should be within the window", trades[i].TID)
	}
}

func TestGetTrades(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	_, err := ex.getTrades(t.Context(), currency.NewBTCUSD(), asset.Options, &PublicTradesRequest{})
	require.ErrorIs(t, err, asset.ErrNotSupported, "getTrades must refuse an asset Bitfinex does not trade")
	start, end := testPublicHistoryWindow()
	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	type recordedTrade struct {
		id            string
		side          order.Side
		price, amount float64
		at            time.Time
	}
	bitcoinTrades := []recordedTrade{
		{id: "1993816156", side: order.Sell, price: 81678, amount: 0.00020198, at: time.UnixMilli(1792022401421)},
		{id: "1993816158", side: order.Buy, price: 81688, amount: 0.00000329, at: time.UnixMilli(1792022402063)},
		{id: "1993816159", side: order.Buy, price: 81688, amount: 0.00003671, at: time.UnixMilli(1792022402064)},
	}
	for _, tc := range []struct {
		a   asset.Item
		p   currency.Pair
		exp []recordedTrade
	}{
		{a: asset.Spot, p: currency.NewBTCUSD(), exp: bitcoinTrades},
		{a: asset.Margin, p: currency.NewBTCUSD(), exp: bitcoinTrades},
		// A negative amount takes funding, which buys from the book's offers
		{a: asset.MarginFunding, p: testFundingUSD, exp: []recordedTrade{
			{id: "434057819", side: order.Sell, price: 0.00026938, amount: 773.566735, at: time.UnixMilli(1792022451000)},
			{id: "434058034", side: order.Buy, price: 0.00016127, amount: 599.18397559, at: time.UnixMilli(1792023032000)},
			{id: "434058030", side: order.Buy, price: 0.00016127, amount: 500, at: time.UnixMilli(1792023032000)},
		}},
	} {
		t.Run(tc.a.String(), func(t *testing.T) {
			trades, err := ex.getTrades(t.Context(), tc.p, tc.a, &PublicTradesRequest{Start: start, End: end, Limit: testPublicHistoryLimit, Sort: 1})
			require.NoErrorf(t, err, "getTrades must not error for %s", tc.a)
			if !mockTests {
				assert.NotEmptyf(t, trades, "getTrades should return %s trades", tc.a)
				return
			}
			require.Lenf(t, trades, len(tc.exp), "getTrades must return the %s trades asked for", tc.a)
			for i, exp := range tc.exp {
				got := &trades[i]
				assert.Equalf(t, exp.id, got.TID, "getTrades should return the %s trades in Bitfinex's order", tc.a)
				assert.Equalf(t, tradeFields(ex.Name, tc.p, tc.a, exp.side, exp.price, exp.amount, exp.at), tradeFields(got.Exchange, got.CurrencyPair, got.AssetType, got.Side, got.Price, got.Amount, got.Timestamp), "getTrades should return %s trade %s as Bitfinex sent it", tc.a, exp.id)
			}
		})
		t.Run(tc.a.String()+" refused", func(t *testing.T) {
			t.Parallel()
			_, err := newResponseServerExchange(t, `["error",10020,"symbol: invalid"]`).getTrades(t.Context(), tc.p, tc.a, &PublicTradesRequest{})
			var apiErr *APIError
			assert.ErrorAsf(t, err, &apiErr, "getTrades should return the error Bitfinex reports for %s trades", tc.a)
		})
		t.Run(tc.a.String()+" with an ended context", func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			_, err := newResponseServerExchange(t, `[]`).getTrades(ctx, tc.p, tc.a, &PublicTradesRequest{})
			assert.ErrorIsf(t, err, context.Canceled, "getTrades should read %s trades with its caller's context", tc.a)
		})
	}
	t.Run("another funding currency", func(t *testing.T) {
		t.Parallel()
		trades, err := newRequestCheckExchange(t, http.StatusOK, `[[434057819,1792022451000,773.566735,0.00026938,120]]`, "GET /v2/trades/fBTC/hist ").getTrades(t.Context(), testFundingBTC, asset.MarginFunding, &PublicTradesRequest{})
		require.NoError(t, err, "getTrades must not error for another funding currency")
		require.Len(t, trades, 1, "getTrades must return the currency's trade")
		assert.Equal(t, testFundingBTC, trades[0].CurrencyPair, "getTrades should return the trades of the funding currency asked for")
	})
}

func TestPlaceOrderRequest(t *testing.T) {
	t.Parallel()
	t.Run("margin type and quote amount refusals", func(t *testing.T) {
		t.Parallel()
		// Every order type placeOrderRequest takes, and every name for a side, as neither refusal depends on them
		orders := []order.Submit{
			{Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100},
			{Type: order.Market, Side: order.Sell, Amount: 1},
			{Type: order.Stop, Side: order.Bid, Amount: 1, TriggerPrice: 100},
			{Type: order.StopLimit, Side: order.Ask, Amount: 1, Price: 90, TriggerPrice: 95},
			{Type: order.TrailingStop, Side: order.Long, Amount: 1, TrackingValue: 10},
			{Type: order.Limit, Side: order.Short, Amount: 1, Price: 100},
		}
		// The cases and those within them run in order, as placeOrderRequest is called again after them
		for _, tc := range []struct {
			a       asset.Item
			applied margin.Type
		}{
			{a: asset.Spot, applied: margin.NoMargin},
			{a: asset.Margin, applied: margin.Multi},
			{a: asset.USDTMarginedFutures, applied: margin.Isolated},
			{a: asset.CoinMarginedFutures, applied: margin.Isolated},
		} {
			t.Run(tc.a.String(), func(t *testing.T) {
				for _, s := range orders {
					t.Run(s.Side.String()+" "+s.Type.String(), func(t *testing.T) {
						s.AssetType, s.Pair = tc.a, testOrderAssetPairs[tc.a]
						exp, err := placeOrderRequest(&s)
						require.NoErrorf(t, err, "placeOrderRequest must not error for a %s %s %s order without a margin type", tc.a, s.Side, s.Type)
						// The cases set the margin type of s in turn, and the quote amount check after them reuses s, so they run in order
						for _, mt := range []struct {
							name       string
							marginType margin.Type
						}{
							{name: "unset", marginType: margin.Unset},
							{name: "isolated", marginType: margin.Isolated},
							{name: "multi", marginType: margin.Multi},
							{name: "no margin", marginType: margin.NoMargin},
							{name: "spot isolated", marginType: margin.SpotIsolated},
							{name: "unknown", marginType: margin.Unknown},
							{name: "isolated, multi and no margin at once", marginType: margin.Isolated | margin.Multi | margin.NoMargin},
						} {
							t.Run(mt.name, func(t *testing.T) {
								s.MarginType = mt.marginType
								got, err := placeOrderRequest(&s)
								if mt.marginType == margin.Unset || mt.marginType == tc.applied {
									require.NoErrorf(t, err, "placeOrderRequest must not error for a %s %s %s order of margin type %s", tc.a, s.Side, s.Type, mt.marginType)
									assert.Equalf(t, exp, got, "a %s %s %s order of margin type %s should send the same request", tc.a, s.Side, s.Type, mt.marginType)
									return
								}
								assert.ErrorIsf(t, err, margin.ErrMarginTypeUnsupported, "placeOrderRequest should refuse a %s %s %s order of margin type %s", tc.a, s.Side, s.Type, mt.marginType)
								assert.Nilf(t, got, "placeOrderRequest should return no request for a %s %s %s order of margin type %s", tc.a, s.Side, s.Type, mt.marginType)
							})
						}
						s.MarginType, s.QuoteAmount = margin.Unset, 0.5
						got, err := placeOrderRequest(&s)
						assert.ErrorIsf(t, err, errQuoteAmountUnsupported, "placeOrderRequest should refuse a quote amount for a %s %s %s order", tc.a, s.Side, s.Type)
						assert.Nilf(t, got, "placeOrderRequest should return no request for a %s %s %s order with a quote amount", tc.a, s.Side, s.Type)
					})
				}
			})
		}
		got, err := placeOrderRequest(&order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Market, Side: order.Buy, QuoteAmount: 50})
		assert.ErrorIs(t, err, errQuoteAmountUnsupported, "placeOrderRequest should refuse a quote amount given in place of an amount")
		assert.Nil(t, got, "placeOrderRequest should return no request for a quote amount given in place of an amount")
	})

	for _, orderType := range append(testOtherOrderTypes(), order.UnknownType, order.AnyType) {
		for _, a := range testOrderAssets {
			t.Run("refuses "+a.String()+" "+testOrderTypeName(orderType)+" before its settings", func(t *testing.T) {
				t.Parallel()
				got, err := placeOrderRequest(&order.Submit{
					AssetType: a, Pair: testOrderAssetPairs[a], Type: orderType, MarginType: margin.Unknown, QuoteAmount: 50,
					RiskManagementModes: order.RiskManagementModes{TakeProfit: order.RiskManagement{Enabled: true, Price: 110}},
				})
				assert.ErrorIs(t, err, order.ErrUnsupportedOrderType, "placeOrderRequest should refuse the order for its type")
				assert.Nil(t, got, "placeOrderRequest should return no request for an order it refuses")
			})
		}
	}

	t.Run("take profit, stop loss, trigger price type and slippage tolerance refusals", func(t *testing.T) {
		t.Parallel()
		// Every order type placeOrderRequest takes, every name for a side and every time in force it takes, as none of these
		// refusals depends on them
		orders := []order.Submit{
			{Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100},
			{Type: order.Market, Side: order.Sell, Amount: 1, TimeInForce: order.ImmediateOrCancel},
			{Type: order.Stop, Side: order.Bid, Amount: 1, TriggerPrice: 100, TimeInForce: order.PostOnly},
			{Type: order.StopLimit, Side: order.Ask, Amount: 1, Price: 90, TriggerPrice: 95},
			{Type: order.TrailingStop, Side: order.Long, Amount: 1, TrackingValue: 10, ReduceOnly: true},
			{Type: order.Limit, Side: order.Short, Amount: 1, Price: 100, TimeInForce: order.FillOrKill},
			{Type: order.StopLimit, Side: order.Sell, Amount: 1, Price: 90, TriggerPrice: 95, TimeInForce: order.GoodTillTime, EndTime: time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)},
			{Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, TimeInForce: order.GoodTillCrossing},
			{Type: order.Limit, Side: order.Sell, Amount: 1, Price: 100, TimeInForce: order.GoodTillCancel},
			{Type: order.Limit, Side: order.Sell, Amount: 1, Price: 100, TimeInForce: order.PostOnly},
			{Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, TimeInForce: order.GoodTillDay | order.GoodTillTime, EndTime: time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)},
		}
		options := orderOptionCases()
		for _, a := range []asset.Item{asset.Spot, asset.Margin, asset.USDTMarginedFutures, asset.CoinMarginedFutures} {
			for _, s := range orders {
				s.AssetType, s.Pair = a, testOrderAssetPairs[a]
				name := a.String() + " " + s.Side.String() + " " + s.Type.String()
				if s.TimeInForce != order.UnknownTIF {
					name += " " + s.TimeInForce.String()
				}
				for _, option := range options {
					t.Run(name+" with "+option.name, func(t *testing.T) {
						t.Parallel()
						_, err := placeOrderRequest(&s)
						require.NoErrorf(t, err, "placeOrderRequest must place a %s order", name)
						with := s
						with.RiskManagementModes, with.TriggerPriceType, with.SlippageTolerance = option.risk, option.triggerPriceType, option.slippageTolerance
						got, err := placeOrderRequest(&with)
						assert.ErrorIsf(t, err, option.err, "placeOrderRequest should refuse a %s order with %s", name, option.name)
						assert.Nilf(t, got, "placeOrderRequest should return no request for a %s order with %s", name, option.name)
					})
				}
			}
		}

		t.Run("slippage tolerances on each type, time in force and reduce only", func(t *testing.T) {
			t.Parallel()
			var slippages []orderOptionCase
			for _, option := range options {
				if option.err == errSlippageUnsupported {
					slippages = append(slippages, option)
				}
			}
			// Each time in force placeOrderRequest takes alone for each type, and good till day with good till time
			stopTIFs := []order.TimeInForce{order.UnknownTIF, order.PostOnly, order.GoodTillCancel, order.GoodTillTime, order.GoodTillDay | order.GoodTillTime}
			marketTIFs := append([]order.TimeInForce{order.ImmediateOrCancel}, stopTIFs...)
			limitTIFs := append([]order.TimeInForce{order.FillOrKill, order.GoodTillCrossing}, marketTIFs...)
			for _, o := range []struct {
				s    order.Submit
				tifs []order.TimeInForce
			}{
				{s: order.Submit{Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100}, tifs: limitTIFs},
				{s: order.Submit{Type: order.Market, Side: order.Sell, Amount: 1}, tifs: marketTIFs},
				{s: order.Submit{Type: order.Market, Side: order.Buy, Amount: 1, Price: 100}, tifs: marketTIFs},
				{s: order.Submit{Type: order.Stop, Side: order.Sell, Amount: 1, TriggerPrice: 95}, tifs: stopTIFs},
				{s: order.Submit{Type: order.StopLimit, Side: order.Buy, Amount: 1, Price: 110, TriggerPrice: 105}, tifs: stopTIFs},
				{s: order.Submit{Type: order.TrailingStop, Side: order.Sell, Amount: 1, TrackingValue: 10}, tifs: stopTIFs},
				{s: order.Submit{Type: order.TrailingStop, Side: order.Buy, Amount: 1, TrackingValue: 10, TrackingMode: order.Distance}, tifs: stopTIFs},
			} {
				for _, tif := range o.tifs {
					for _, reduceOnly := range []bool{false, true} {
						s := o.s
						s.TimeInForce, s.ReduceOnly = tif, reduceOnly
						if tif.Is(order.GoodTillTime) {
							s.EndTime = time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
						}
						kind := s.Side.String() + " " + s.Type.String()
						switch {
						case s.Type == order.Market && s.Price != 0:
							kind += " with a reference price"
						case s.TrackingMode == order.Distance:
							kind += " by a distance"
						}
						if tif != order.UnknownTIF {
							kind += " " + tif.String()
						}
						if reduceOnly {
							kind += " reduce only"
						}
						for _, a := range []asset.Item{asset.Spot, asset.Margin, asset.USDTMarginedFutures, asset.CoinMarginedFutures} {
							placed := s
							placed.AssetType, placed.Pair = a, testOrderAssetPairs[a]
							_, err := placeOrderRequest(&placed)
							require.NoErrorf(t, err, "placeOrderRequest must place a %s %s order", a, kind)
							for _, option := range slippages {
								t.Run(a.String()+" "+kind+" with "+option.name, func(t *testing.T) {
									t.Parallel()
									with := placed
									with.SlippageTolerance = option.slippageTolerance
									got, err := placeOrderRequest(&with)
									assert.ErrorIsf(t, err, errSlippageUnsupported, "placeOrderRequest should refuse a %s %s order with %s", a, kind, option.name)
									assert.Nilf(t, got, "placeOrderRequest should return no request for a %s %s order with %s", a, kind, option.name)
								})
							}
						}
					}
				}
			}
		})
	})

	t.Run("stop directions of each asset, type, time in force and side", func(t *testing.T) {
		t.Parallel()
		for _, a := range []asset.Item{asset.Spot, asset.Margin, asset.USDTMarginedFutures, asset.CoinMarginedFutures} {
			for _, o := range []order.Submit{
				{Type: order.Stop, Amount: 1, TriggerPrice: 100},
				{Type: order.StopLimit, Amount: 1, Price: 90, TriggerPrice: 95},
				{Type: order.TrailingStop, Amount: 1, TrackingValue: 10},
				{Type: order.TrailingStop, Amount: 1, TrackingValue: 10, TrackingMode: order.Distance},
				{Type: order.Limit, Amount: 1, Price: 100},
				{Type: order.Market, Amount: 1},
			} {
				for _, tif := range []order.TimeInForce{order.UnknownTIF, order.PostOnly, order.GoodTillCancel, order.GoodTillTime, order.GoodTillDay | order.GoodTillTime} {
					for _, side := range []order.Side{order.Buy, order.Bid, order.Long, order.Sell, order.Ask, order.Short} {
						s := o
						s.AssetType, s.Pair, s.Side, s.TimeInForce = a, testOrderAssetPairs[a], side, tif
						name := a.String() + " " + side.String() + " " + s.Type.String()
						if s.TrackingMode == order.Distance {
							name += " by a distance"
						}
						if tif != order.UnknownTIF {
							name += " " + tif.String()
						}
						if tif.Is(order.GoodTillTime) {
							s.EndTime = time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
						}
						t.Run(name, func(t *testing.T) {
							t.Parallel()
							exp, err := placeOrderRequest(&s)
							require.NoErrorf(t, err, "placeOrderRequest must build a %s order", name)
							down := s
							down.StopDirection = order.StopDown
							got, err := placeOrderRequest(&down)
							require.NoErrorf(t, err, "placeOrderRequest must build a %s order given order.StopDown", name)
							assert.Equalf(t, exp, got, "placeOrderRequest should build a %s order given order.StopDown as one given no direction, its zero value", name)
							up := s
							up.StopDirection = order.StopUp
							got, err = placeOrderRequest(&up)
							if side.IsShort() && (s.Type == order.Stop || s.Type == order.StopLimit || s.Type == order.TrailingStop) {
								assert.ErrorIsf(t, err, errStopDirectionUnsupported, "placeOrderRequest should refuse a %s order given order.StopUp, as Bitfinex's sell stops trigger as the price falls", name)
								assert.Nilf(t, got, "placeOrderRequest should return no request for a %s order given order.StopUp", name)
								return
							}
							require.NoErrorf(t, err, "placeOrderRequest must build a %s order given order.StopUp", name)
							assert.Equalf(t, exp, got, "placeOrderRequest should build a %s order given order.StopUp as one given no direction", name)
						})
					}
				}
			}
		}
	})

	t.Run("amounts signed by each name for a side, on each asset and type, with its times in force, reduce only and other options", func(t *testing.T) {
		t.Parallel()
		// Each time in force placeOrderRequest takes alone for each type, none among them, good till day with good till
		// time, post only with good till time, and every flag the type takes at once that order.Submit.Validate takes
		everyStopTIF := order.GoodTillCancel | order.PostOnly | order.GoodTillDay | order.GoodTillTime
		stopTIFs := []order.TimeInForce{order.UnknownTIF, order.PostOnly, order.GoodTillCancel, order.GoodTillTime, order.GoodTillDay | order.GoodTillTime, order.PostOnly | order.GoodTillTime, everyStopTIF}
		marketTIFs := append([]order.TimeInForce{order.ImmediateOrCancel}, stopTIFs...)
		limitTIFs := append([]order.TimeInForce{order.FillOrKill, order.GoodTillCrossing, everyStopTIF | order.GoodTillCrossing}, marketTIFs...)
		// The other options an order of each asset takes, all set at once or none: a derivative order's leverage, a
		// leverage of 1 on spot and margin, which reads as none, the margin type the asset trades on, a client order ID
		// and a trailing stop's distance mode
		marginTypes := map[asset.Item]margin.Type{asset.Spot: margin.NoMargin, asset.Margin: margin.Multi, asset.USDTMarginedFutures: margin.Isolated, asset.CoinMarginedFutures: margin.Isolated}
		const amount = 0.29345678
		for _, a := range []asset.Item{asset.Spot, asset.Margin, asset.USDTMarginedFutures, asset.CoinMarginedFutures} {
			for _, o := range []struct {
				s    order.Submit
				tifs []order.TimeInForce
			}{
				{s: order.Submit{Type: order.Limit, Amount: amount, Price: 100}, tifs: limitTIFs},
				{s: order.Submit{Type: order.Market, Amount: amount}, tifs: marketTIFs},
				{s: order.Submit{Type: order.Stop, Amount: amount, TriggerPrice: 100}, tifs: stopTIFs},
				{s: order.Submit{Type: order.StopLimit, Amount: amount, Price: 90, TriggerPrice: 95}, tifs: stopTIFs},
				{s: order.Submit{Type: order.TrailingStop, Amount: amount, TrackingValue: 10}, tifs: stopTIFs},
			} {
				for _, tif := range o.tifs {
					for _, reduceOnly := range []bool{false, true} {
						for _, options := range []bool{false, true} {
							name := a.String() + " " + o.s.Type.String()
							if tif != order.UnknownTIF {
								name += " " + tif.String()
							}
							if reduceOnly {
								name += " reduce only"
							}
							if options {
								name += " with leverage, margin type and client order ID"
							}
							t.Run(name, func(t *testing.T) {
								t.Parallel()
								s := o.s
								s.AssetType, s.Pair, s.TimeInForce, s.ReduceOnly = a, testOrderAssetPairs[a], tif, reduceOnly
								if tif.Is(order.GoodTillTime) {
									s.EndTime = time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
								}
								if options {
									s.Leverage, s.MarginType, s.ClientOrderID = 1, marginTypes[a], "493"
									if isDerivativeAsset(a) {
										s.Leverage = 10
									}
									if s.Type == order.TrailingStop {
										s.TrackingMode = order.Distance
									}
								}
								// Sides are flags, and order.Submit.Validate takes every set of the six names for a side. Bitfinex signs an
								// order's amount by its side, buying positive and selling negative, so no sign fits one that does both
								const buys, sells = order.Buy | order.Bid | order.Long, order.Sell | order.Ask | order.Short
								for side := range order.ClosePosition {
									if side == order.UnknownSide || side&^(buys|sells) != 0 {
										continue
									}
									s.Side = side
									if side&buys != 0 && side&sells != 0 {
										up, larger := s, s
										up.StopDirection, larger.Amount = order.StopUp, 2
										for _, s := range []order.Submit{s, up, larger} {
											req, err := placeOrderRequest(&s)
											assert.ErrorIsf(t, err, order.ErrSideIsInvalid, "placeOrderRequest should refuse a %s order of %v given side flags %d, which both buy and sell, and stop direction %t", name, s.Amount, side, s.StopDirection)
											assert.Nilf(t, req, "placeOrderRequest should return no request for a %s order of %v given side flags %d and stop direction %t", name, s.Amount, side, s.StopDirection)
										}
										continue
									}
									req, err := placeOrderRequest(&s)
									require.NoErrorf(t, err, "placeOrderRequest must build a %s order given side flags %d", name, side)
									exp := amount
									if side&sells != 0 {
										exp = -amount
									}
									assert.Equalf(t, exp, req.Amount, "placeOrderRequest should sign a %s order's amount by its side given side flags %d", name, side)
								}
							})
						}
					}
				}
			}
		}
	})

	t.Run("client order IDs of each asset and type", func(t *testing.T) {
		t.Parallel()
		orders := []order.Submit{
			{Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100},
			{Type: order.Market, Side: order.Sell, Amount: 1},
			{Type: order.Stop, Side: order.Sell, Amount: 1, TriggerPrice: 90},
			{Type: order.StopLimit, Side: order.Buy, Amount: 1, Price: 105, TriggerPrice: 110},
			{Type: order.TrailingStop, Side: order.Sell, Amount: 1, TrackingValue: 10},
		}
		// The margin type placeOrderRequest applies to each asset's orders, which it takes when given too
		marginTypes := map[asset.Item]margin.Type{
			asset.Spot:                margin.NoMargin,
			asset.Margin:              margin.Multi,
			asset.USDTMarginedFutures: margin.Isolated,
			asset.CoinMarginedFutures: margin.Isolated,
		}
		// The client order ID is checked and sent, changing nothing else in the request, whatever else the order sets
		options := []struct {
			name        string
			types       []order.Type // The order types the option is for, or every type when empty
			timeInForce order.TimeInForce
			endTime     time.Time
			reduceOnly  bool
			marginType  bool
			clientID    string
		}{
			{name: "no option"},
			{name: "post only", timeInForce: order.PostOnly},
			{name: "fill or kill", types: []order.Type{order.Limit}, timeInForce: order.FillOrKill},
			{name: "immediate or cancel", types: []order.Type{order.Limit, order.Market}, timeInForce: order.ImmediateOrCancel},
			{name: "good till time", timeInForce: order.GoodTillTime, endTime: time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)},
			{name: "reduce only", reduceOnly: true},
			{name: "its margin type", marginType: true},
			{name: "a client ID", clientID: "desk"},
		}
		for a, p := range testOrderAssetPairs {
			for _, s := range orders {
				for _, o := range options {
					if len(o.types) != 0 && !slices.Contains(o.types, s.Type) {
						continue
					}
					t.Run(a.String()+" "+s.Type.String()+" with "+o.name, func(t *testing.T) {
						t.Parallel()
						with := s
						with.AssetType, with.Pair, with.TimeInForce, with.EndTime, with.ReduceOnly, with.ClientID = a, p, o.timeInForce, o.endTime, o.reduceOnly, o.clientID
						if o.marginType {
							with.MarginType = marginTypes[a]
						}
						exp, err := placeOrderRequest(&with)
						require.NoErrorf(t, err, "placeOrderRequest must take a %s %s order with %s", a, with.Type, o.name)
						exp.ClientOrderID = 1
						with.ClientOrderID = "1"
						got, err := placeOrderRequest(&with)
						require.NoErrorf(t, err, "placeOrderRequest must take client order ID 1 for a %s %s order with %s", a, with.Type, o.name)
						assert.Equalf(t, exp, got, "placeOrderRequest should send client order ID 1, and the rest of a %s %s order with %s as without it", a, with.Type, o.name)
						for _, cid := range []string{"0", "01"} {
							t.Run("refuses client order ID "+cid, func(t *testing.T) {
								t.Parallel()
								refusing := with
								refusing.ClientOrderID = cid
								refused, err := placeOrderRequest(&refusing)
								assert.ErrorIsf(t, err, errInvalidClientOrderID, "placeOrderRequest should refuse client order ID %q for a %s %s order with %s", cid, a, with.Type, o.name)
								assert.Nilf(t, refused, "placeOrderRequest should return no request for client order ID %q for a %s %s order with %s", cid, a, with.Type, o.name)
							})
						}
					})
				}
			}
		}
	})

	t.Run("prices past Bitfinex's precision, of each asset and priced order type", func(t *testing.T) {
		t.Parallel()
		// Each order's prices are within five significant figures and eight decimals, and the order refused is the same
		// with one of them given a sixth figure or a ninth decimal
		for _, tc := range []struct {
			name      string
			kept, cut order.Submit
		}{
			{name: "limit", kept: order.Submit{Type: order.Limit, Price: 60412}, cut: order.Submit{Type: order.Limit, Price: 60412.9}},
			{name: "limit of eight decimals", kept: order.Submit{Type: order.Limit, Price: 0.00012345}, cut: order.Submit{Type: order.Limit, Price: 0.000012345}},
			{name: "fill or kill limit", kept: order.Submit{Type: order.Limit, TimeInForce: order.FillOrKill, Price: 60412}, cut: order.Submit{Type: order.Limit, TimeInForce: order.FillOrKill, Price: 60412.9}},
			{name: "immediate or cancel limit", kept: order.Submit{Type: order.Limit, TimeInForce: order.ImmediateOrCancel, Price: 60412}, cut: order.Submit{Type: order.Limit, TimeInForce: order.ImmediateOrCancel, Price: 60412.9}},
			{name: "stop", kept: order.Submit{Type: order.Stop, TriggerPrice: 59000}, cut: order.Submit{Type: order.Stop, TriggerPrice: 59000.5}},
			{name: "stop limit's stop", kept: order.Submit{Type: order.StopLimit, Price: 58900, TriggerPrice: 59000}, cut: order.Submit{Type: order.StopLimit, Price: 58900, TriggerPrice: 59000.5}},
			{name: "stop limit's limit", kept: order.Submit{Type: order.StopLimit, Price: 58900, TriggerPrice: 59000}, cut: order.Submit{Type: order.StopLimit, Price: 58900.5, TriggerPrice: 59000}},
		} {
			for a, p := range testOrderAssetPairs {
				for _, side := range []order.Side{order.Buy, order.Sell} {
					t.Run(a.String()+" "+side.String()+" "+tc.name, func(t *testing.T) {
						t.Parallel()
						kept, cut := tc.kept, tc.cut
						kept.AssetType, kept.Pair, kept.Side, kept.Amount = a, p, side, 0.37
						cut.AssetType, cut.Pair, cut.Side, cut.Amount = a, p, side, 0.37
						_, err := placeOrderRequest(&kept)
						require.NoErrorf(t, err, "placeOrderRequest must take a %s %s %s order's prices within Bitfinex's precision", a, side, tc.name)
						_, err = placeOrderRequest(&cut)
						assert.ErrorIsf(t, err, errPriceTooPrecise, "placeOrderRequest should refuse a %s %s %s order's price past Bitfinex's precision", a, side, tc.name)
					})
				}
			}
		}
	})

	t.Run("end times without good till time, and trailing stops' trigger prices", func(t *testing.T) {
		t.Parallel()
		until := time.Date(2032, 2, 29, 12, 34, 56, 0, time.FixedZone("AEDT", 11*60*60))
		orders := []order.Submit{
			{Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100},
			{Type: order.Limit, Side: order.Sell, Amount: 1, Price: 100, TimeInForce: order.GoodTillCancel},
			{Type: order.Limit, Side: order.Bid, Amount: 1, Price: 100, TimeInForce: order.GoodTillCancel | order.PostOnly, ReduceOnly: true},
			{Type: order.Limit, Side: order.Ask, Amount: 1, Price: 100, TimeInForce: order.GoodTillCrossing},
			{Type: order.Limit, Side: order.Long, Amount: 1, Price: 100, TimeInForce: order.FillOrKill},
			{Type: order.Limit, Side: order.Short, Amount: 1, Price: 100, TimeInForce: order.ImmediateOrCancel},
			{Type: order.Market, Side: order.Buy, Amount: 1, Leverage: 1},
			{Type: order.Stop, Side: order.Sell, Amount: 1, TriggerPrice: 90, TimeInForce: order.PostOnly},
			{Type: order.StopLimit, Side: order.Buy, Amount: 1, Price: 105, TriggerPrice: 110, StopDirection: order.StopUp},
			{Type: order.TrailingStop, Side: order.Sell, Amount: 1},
			{Type: order.TrailingStop, Side: order.Long, Amount: 1, TrackingValue: 5, StopDirection: order.StopUp},
			{Type: order.TrailingStop, Side: order.Ask, Amount: 1, Price: 89, TrackingMode: order.Distance, TrackingValue: 5, TimeInForce: order.GoodTillCancel, ReduceOnly: true, Leverage: 1, ClientOrderID: "493"},
		}
		for a, marginType := range map[asset.Item]margin.Type{asset.Spot: margin.NoMargin, asset.Margin: margin.Multi, asset.USDTMarginedFutures: margin.Isolated, asset.CoinMarginedFutures: margin.Isolated} {
			for _, s := range orders {
				s.AssetType, s.Pair = a, testOrderAssetPairs[a]
				if s.Leverage != 0 {
					s.MarginType = marginType
				}
				t.Run(a.String()+" "+s.Side.String()+" "+s.Type.String()+" "+s.TimeInForce.String(), func(t *testing.T) {
					t.Parallel()
					exp, err := placeOrderRequest(&s)
					require.NoError(t, err, "placeOrderRequest must build the order with neither")
					placed := []order.Submit{s}
					for _, end := range []time.Time{until, time.Unix(0, 0).UTC()} {
						t.Run("refuses end time "+end.Format(time.DateTime), func(t *testing.T) {
							t.Parallel()
							with := s
							with.EndTime = end
							got, err := placeOrderRequest(&with)
							assert.ErrorIs(t, err, order.ErrUnsupportedTimeInForce, "placeOrderRequest should refuse an end time without good till time")
							assert.Nil(t, got, "placeOrderRequest should return no request for an end time without good till time")
						})
					}
					if timed := s.TimeInForce | order.GoodTillTime; timed.IsValid() {
						with := s
						with.TimeInForce, with.EndTime, exp.TimeInForce = timed, until, until
						got, err := placeOrderRequest(&with)
						require.NoError(t, err, "placeOrderRequest must take an end time with good till time")
						assert.Equal(t, exp, got, "placeOrderRequest should set the end time, and leave the rest of the order as without it")
						placed = append(placed, with)
					}
					if s.Type != order.TrailingStop {
						return
					}
					for _, with := range placed {
						// A trigger equal to the order's distance of 5 or its price of 89 must be refused too
						for _, trigger := range []float64{90, -90, 5, 89, 1e-9, math.NaN()} {
							t.Run("refuses trigger price "+strconv.FormatFloat(trigger, 'g', -1, 64)+", time in force "+with.TimeInForce.String(), func(t *testing.T) {
								t.Parallel()
								s := with
								s.TriggerPrice = trigger
								got, err := placeOrderRequest(&s)
								assert.ErrorIs(t, err, errTriggerPriceUnsupported, "placeOrderRequest should refuse a trailing stop's trigger price")
								assert.Nil(t, got, "placeOrderRequest should return no request for a trailing stop with a trigger price")
							})
						}
					}
				})
			}
		}
	})

	until := time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		s    *order.Submit
		exp  *PlaceOrderRequest
		err  error
	}{
		{
			name: "spot limit buy",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, ClientOrderID: "12"},
			exp:  &PlaceOrderRequest{Type: "EXCHANGE LIMIT", Symbol: "tBTCUSD", Amount: 1, Price: 100, ClientOrderID: 12},
		},
		{
			name: "margin limit sell, post only and reduce only",
			s:    &order.Submit{AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Sell, Amount: 1, Price: 100, TimeInForce: order.PostOnly, ReduceOnly: true},
			exp:  &PlaceOrderRequest{Type: "LIMIT", Symbol: "tBTCUSD", Amount: -1, Price: 100, Flags: OrderFlagPostOnly | OrderFlagReduceOnly},
		},
		{
			name: "fill or kill",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, TimeInForce: order.FillOrKill},
			exp:  &PlaceOrderRequest{Type: "EXCHANGE FOK", Symbol: "tBTCUSD", Amount: 1, Price: 100},
		},
		{
			name: "immediate or cancel",
			s:    &order.Submit{AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Short, Amount: 1, Price: 100, TimeInForce: order.ImmediateOrCancel},
			exp:  &PlaceOrderRequest{Type: "IOC", Symbol: "tBTCUSD", Amount: -1, Price: 100},
		},
		{
			name: "good till time",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, TimeInForce: order.GoodTillTime, EndTime: until},
			exp:  &PlaceOrderRequest{Type: "EXCHANGE LIMIT", Symbol: "tBTCUSD", Amount: 1, Price: 100, TimeInForce: until},
		},
		{
			name: "market",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Market, Side: order.Sell, Amount: 1, Price: 100},
			exp:  &PlaceOrderRequest{Type: "EXCHANGE MARKET", Symbol: "tBTCUSD", Amount: -1},
		},
		{
			name: "stop",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Stop, Side: order.Sell, Amount: 1, TriggerPrice: 90},
			exp:  &PlaceOrderRequest{Type: "EXCHANGE STOP", Symbol: "tBTCUSD", Amount: -1, Price: 90},
		},
		{
			name: "stop limit",
			s:    &order.Submit{AssetType: asset.Margin, Pair: currency.NewPair(currency.AVAX, currency.USD), Type: order.StopLimit, Side: order.Buy, Amount: 1, Price: 105, TriggerPrice: 110},
			exp:  &PlaceOrderRequest{Type: "STOP LIMIT", Symbol: "tAVAX:USD", Amount: 1, Price: 110, AuxiliaryLimitPrice: 105},
		},
		{
			name: "trailing stop",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.TrailingStop, Side: order.Sell, Amount: 1, TrackingValue: 50},
			exp:  &PlaceOrderRequest{Type: "EXCHANGE TRAILING STOP", Symbol: "tBTCUSD", Amount: -1, TrailingPrice: 50},
		},
		{
			name: "trailing stop distance of six figures, which the wrapper does not report",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.TrailingStop, Side: order.Sell, Amount: 1, TrackingValue: 12.3456},
			exp:  &PlaceOrderRequest{Type: "EXCHANGE TRAILING STOP", Symbol: "tBTCUSD", Amount: -1, TrailingPrice: 12.3456},
		},
		{
			name: "every digit of a trailing stop's distance",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.TrailingStop, Side: order.Sell, Amount: 1, TrackingValue: 1234567.1234567892},
			exp:  &PlaceOrderRequest{Type: "EXCHANGE TRAILING STOP", Symbol: "tBTCUSD", Amount: -1, TrailingPrice: 1234567.1234567892},
		},
		{
			name: "USDT margined derivative limit buy with leverage",
			s:    &order.Submit{AssetType: asset.USDTMarginedFutures, Pair: testDerivativePair, Type: order.Limit, Side: order.Buy, Amount: 0.001, Price: 70000, Leverage: 20},
			exp:  &PlaceOrderRequest{Type: "LIMIT", Symbol: "tBTCF0:USTF0", Amount: 0.001, Price: 70000, Leverage: 20},
		},
		{
			name: "coin margined derivative market sell, reduce only, at Bitfinex's default leverage",
			s:    &order.Submit{AssetType: asset.CoinMarginedFutures, Pair: testCoinMarginedPair, Type: order.Market, Side: order.Sell, Amount: 1, ReduceOnly: true},
			exp:  &PlaceOrderRequest{Type: "MARKET", Symbol: "tETHF0:BTCF0", Amount: -1, Flags: OrderFlagReduceOnly},
		},
		{
			name: "USDT margined derivative limit sell at a leverage of 1",
			s:    &order.Submit{AssetType: asset.USDTMarginedFutures, Pair: testDerivativePair, Type: order.Limit, Side: order.Sell, Amount: 0.001, Price: 70000, Leverage: 1},
			exp:  &PlaceOrderRequest{Type: "LIMIT", Symbol: "tBTCF0:USTF0", Amount: -0.001, Price: 70000, Leverage: 1},
		},
		{
			name: "coin margined derivative limit buy, reduce only, with leverage",
			s:    &order.Submit{AssetType: asset.CoinMarginedFutures, Pair: testCoinMarginedPair, Type: order.Limit, Side: order.Buy, Amount: 1, Price: 0.03, ReduceOnly: true, Leverage: 7},
			exp:  &PlaceOrderRequest{Type: "LIMIT", Symbol: "tETHF0:BTCF0", Amount: 1, Price: 0.03, Leverage: 7, Flags: OrderFlagReduceOnly},
		},
		{
			name: "derivative limit with every option",
			s:    &order.Submit{AssetType: asset.USDTMarginedFutures, Pair: testDerivativePair, Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, TimeInForce: order.PostOnly | order.GoodTillTime, EndTime: until, ReduceOnly: true, MarginType: margin.Isolated, Leverage: 5, ClientOrderID: "12"},
			exp:  &PlaceOrderRequest{Type: "LIMIT", Symbol: "tBTCF0:USTF0", Amount: 1, Price: 100, Leverage: 5, ClientOrderID: 12, Flags: OrderFlagPostOnly | OrderFlagReduceOnly, TimeInForce: until},
		},
		{
			name: "derivative market with every option",
			s:    &order.Submit{AssetType: asset.USDTMarginedFutures, Pair: testDerivativePair, Type: order.Market, Side: order.Sell, Amount: 1, TimeInForce: order.GoodTillTime, EndTime: until, ReduceOnly: true, MarginType: margin.Isolated, Leverage: 5, ClientOrderID: "12"},
			exp:  &PlaceOrderRequest{Type: "MARKET", Symbol: "tBTCF0:USTF0", Amount: -1, Leverage: 5, ClientOrderID: 12, Flags: OrderFlagReduceOnly, TimeInForce: until},
		},
		{
			name: "derivative stop with every option",
			s:    &order.Submit{AssetType: asset.USDTMarginedFutures, Pair: testDerivativePair, Type: order.Stop, Side: order.Buy, Amount: 1, TriggerPrice: 110, StopDirection: order.StopUp, TimeInForce: order.GoodTillTime, EndTime: until, ReduceOnly: true, MarginType: margin.Isolated, Leverage: 5, ClientOrderID: "12"},
			exp:  &PlaceOrderRequest{Type: "STOP", Symbol: "tBTCF0:USTF0", Amount: 1, Price: 110, Leverage: 5, ClientOrderID: 12, Flags: OrderFlagReduceOnly, TimeInForce: until},
		},
		{
			name: "derivative stop limit with every option",
			s:    &order.Submit{AssetType: asset.USDTMarginedFutures, Pair: testDerivativePair, Type: order.StopLimit, Side: order.Buy, Amount: 1, Price: 105, TriggerPrice: 110, StopDirection: order.StopUp, TimeInForce: order.PostOnly | order.GoodTillTime, EndTime: until, ReduceOnly: true, MarginType: margin.Isolated, Leverage: 5, ClientOrderID: "12"},
			exp:  &PlaceOrderRequest{Type: "STOP LIMIT", Symbol: "tBTCF0:USTF0", Amount: 1, Price: 110, AuxiliaryLimitPrice: 105, Leverage: 5, ClientOrderID: 12, Flags: OrderFlagPostOnly | OrderFlagReduceOnly, TimeInForce: until},
		},
		{
			name: "derivative trailing stop with every option",
			s:    &order.Submit{AssetType: asset.USDTMarginedFutures, Pair: testDerivativePair, Type: order.TrailingStop, Side: order.Buy, Amount: 1, TrackingMode: order.Distance, TrackingValue: 10, StopDirection: order.StopUp, TimeInForce: order.GoodTillTime, EndTime: until, ReduceOnly: true, MarginType: margin.Isolated, Leverage: 5, ClientOrderID: "12"},
			exp:  &PlaceOrderRequest{Type: "TRAILING STOP", Symbol: "tBTCF0:USTF0", Amount: 1, TrailingPrice: 10, Leverage: 5, ClientOrderID: 12, Flags: OrderFlagReduceOnly, TimeInForce: until},
		},
		{
			name: "derivative fill or kill with every option",
			s:    &order.Submit{AssetType: asset.USDTMarginedFutures, Pair: testDerivativePair, Type: order.Limit, Side: order.Sell, Amount: 1, Price: 100, TimeInForce: order.FillOrKill, ReduceOnly: true, MarginType: margin.Isolated, Leverage: 5, ClientOrderID: "12"},
			exp:  &PlaceOrderRequest{Type: "FOK", Symbol: "tBTCF0:USTF0", Amount: -1, Price: 100, Leverage: 5, ClientOrderID: 12, Flags: OrderFlagReduceOnly},
		},
		{
			name: "derivative immediate or cancel with every option",
			s:    &order.Submit{AssetType: asset.USDTMarginedFutures, Pair: testDerivativePair, Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, TimeInForce: order.ImmediateOrCancel, ReduceOnly: true, MarginType: margin.Isolated, Leverage: 5, ClientOrderID: "12"},
			exp:  &PlaceOrderRequest{Type: "IOC", Symbol: "tBTCF0:USTF0", Amount: 1, Price: 100, Leverage: 5, ClientOrderID: 12, Flags: OrderFlagReduceOnly},
		},
		{
			name: "margin order leverage, which Bitfinex takes for derivatives only",
			s:    &order.Submit{AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, Leverage: 3},
			err:  order.ErrSubmitLeverageNotSupported,
		},
		{
			name: "spot order leverage, which Bitfinex takes for derivatives only",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, Leverage: 3},
			err:  order.ErrSubmitLeverageNotSupported,
		},
		{
			name: "margin order leverage of 1, which is none",
			s:    &order.Submit{AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Sell, Amount: 1, Price: 100, Leverage: 1},
			exp:  &PlaceOrderRequest{Type: "LIMIT", Symbol: "tBTCUSD", Amount: -1, Price: 100},
		},
		{
			name: "spot order leverage of 1, which is none",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Market, Side: order.Sell, Amount: 1, Leverage: 1},
			exp:  &PlaceOrderRequest{Type: "EXCHANGE MARKET", Symbol: "tBTCUSD", Amount: -1},
		},
		{
			name: "margin stop order leverage",
			s:    &order.Submit{AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Type: order.Stop, Side: order.Sell, Amount: 1, TriggerPrice: 90, Leverage: 2},
			err:  order.ErrSubmitLeverageNotSupported,
		},
		{
			name: "margin trailing stop order leverage",
			s:    &order.Submit{AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Type: order.TrailingStop, Side: order.Sell, Amount: 1, TrackingValue: 10, Leverage: 2},
			err:  order.ErrSubmitLeverageNotSupported,
		},
		{
			name: "spot stop limit order leverage",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.StopLimit, Side: order.Buy, Amount: 1, Price: 105, TriggerPrice: 110, Leverage: 2},
			err:  order.ErrSubmitLeverageNotSupported,
		},
		{
			name: "cross margin order leverage",
			s:    &order.Submit{AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, MarginType: margin.Multi, Leverage: 3},
			err:  order.ErrSubmitLeverageNotSupported,
		},
		{
			name: "spot order leverage of 10, a derivative's default",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, Leverage: 10},
			err:  order.ErrSubmitLeverageNotSupported,
		},
		{
			name: "spot order fractional leverage",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, Leverage: 0.5},
			err:  order.ErrSubmitLeverageNotSupported,
		},
		{
			name: "margin order leverage on a pair Bitfinex writes with a colon",
			s:    &order.Submit{AssetType: asset.Margin, Pair: currency.NewPair(currency.AVAX, currency.USD), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 10, Leverage: 3},
			err:  order.ErrSubmitLeverageNotSupported,
		},
		{
			name: "reduce only margin order leverage",
			s:    &order.Submit{AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Sell, Amount: 1, Price: 100, ReduceOnly: true, Leverage: 3},
			err:  order.ErrSubmitLeverageNotSupported,
		},
		{
			name: "spot order negative leverage",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, Leverage: -1},
			err:  order.ErrSubmitLeverageNotSupported,
		},
		{
			name: "spot order leverage between 1 and 2",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, Leverage: 1.5},
			err:  order.ErrSubmitLeverageNotSupported,
		},
		{
			name: "spot order leverage of the float after 1",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, Leverage: math.Nextafter(1, 2)},
			err:  order.ErrSubmitLeverageNotSupported,
		},
		{
			name: "margin order leverage that is not a number",
			s:    &order.Submit{AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, Leverage: math.NaN()},
			err:  order.ErrSubmitLeverageNotSupported,
		},
		{
			name: "spot order leverage with no margin",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Sell, Amount: 1, Price: 100, MarginType: margin.NoMargin, Leverage: 2},
			err:  order.ErrSubmitLeverageNotSupported,
		},
		{name: "fractional leverage", s: &order.Submit{AssetType: asset.USDTMarginedFutures, Pair: testDerivativePair, Type: order.Limit, Leverage: 2.5}, err: errInvalidLeverage},
		{name: "leverage above 100", s: &order.Submit{AssetType: asset.USDTMarginedFutures, Pair: testDerivativePair, Type: order.Limit, Leverage: 101}, err: errInvalidLeverage},
		{name: "leverage below 1", s: &order.Submit{AssetType: asset.CoinMarginedFutures, Pair: testCoinMarginedPair, Type: order.Limit, Leverage: 0.5}, err: errInvalidLeverage},
		{name: "spot pair as a derivative", s: &order.Submit{AssetType: asset.USDTMarginedFutures, Pair: currency.NewBTCUSD(), Type: order.Limit}, err: errPairNotOfAsset},
		{name: "derivative pair on margin", s: &order.Submit{AssetType: asset.Margin, Pair: testDerivativePair, Type: order.Limit}, err: errPairNotOfAsset},
		{name: "derivative pair of the other collateral", s: &order.Submit{AssetType: asset.CoinMarginedFutures, Pair: testDerivativePair, Type: order.Limit}, err: errPairNotOfAsset},
		{name: "funding", s: &order.Submit{AssetType: asset.MarginFunding, Pair: testFundingUSD, Type: order.Limit}, err: asset.ErrNotSupported},
		{name: "unsupported type", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.OCO}, err: order.ErrUnsupportedOrderType},
		{name: "stop without a trigger price", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Stop, Side: order.Sell, Amount: 1, Price: 90}, err: errTriggerPriceRequired},
		{name: "stop limit without a trigger price", s: &order.Submit{AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Type: order.StopLimit, Side: order.Buy, Amount: 1, Price: 105}, err: errTriggerPriceRequired},
		{name: "stop limit without a limit price", s: &order.Submit{AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Type: order.StopLimit, Side: order.Buy, Amount: 1, TriggerPrice: 110}, err: order.ErrPriceMustBeSetIfLimitOrder},
		{name: "stop with a negative trigger price", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Stop, Side: order.Sell, Amount: 1, TriggerPrice: -90}, err: errTriggerPriceRequired},
		{name: "stop limit with a negative limit price", s: &order.Submit{AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Type: order.StopLimit, Side: order.Buy, Amount: 1, Price: -105, TriggerPrice: 110}, err: order.ErrPriceMustBeSetIfLimitOrder},
		{name: "limit with a trigger price", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, TriggerPrice: 90}, err: errTriggerPriceUnsupported},
		{name: "limit with a negative trigger price", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Sell, Amount: 1, Price: 100, TriggerPrice: -90}, err: errTriggerPriceUnsupported},
		{name: "market with a negative trigger price", s: &order.Submit{AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Type: order.Market, Side: order.Sell, Amount: 1, TriggerPrice: -90}, err: errTriggerPriceUnsupported},
		{
			name: "fill or kill derivative limit with a trigger price",
			s:    &order.Submit{AssetType: asset.USDTMarginedFutures, Pair: testDerivativePair, Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, TriggerPrice: 90, TimeInForce: order.FillOrKill},
			err:  errTriggerPriceUnsupported,
		},
		{name: "market with a trigger price", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Market, Side: order.Buy, Amount: 1, TriggerPrice: 90}, err: errTriggerPriceUnsupported},
		{name: "limit with a NaN trigger price", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, TriggerPrice: math.NaN()}, err: errTriggerPriceUnsupported},
		{
			name: "immediate or cancel limit with a trigger price",
			s:    &order.Submit{AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Sell, Amount: 1, Price: 100, TriggerPrice: 110, TimeInForce: order.ImmediateOrCancel},
			err:  errTriggerPriceUnsupported,
		},
		{
			name: "coin margined derivative market with a trigger price",
			s:    &order.Submit{AssetType: asset.CoinMarginedFutures, Pair: testCoinMarginedPair, Type: order.Market, Side: order.Sell, Amount: 1, TriggerPrice: 90},
			err:  errTriggerPriceUnsupported,
		},
		{name: "limit with a fractional trigger price", s: &order.Submit{AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Sell, Amount: 1, Price: 100, TriggerPrice: 0.5}, err: errTriggerPriceUnsupported},
		{
			name: "post only limit with a trigger price",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, TriggerPrice: 90, TimeInForce: order.PostOnly},
			err:  errTriggerPriceUnsupported,
		},
		{
			name: "good till time limit with a trigger price",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, TriggerPrice: 90, TimeInForce: order.GoodTillTime, EndTime: until},
			err:  errTriggerPriceUnsupported,
		},
		{
			name: "good till crossing limit with a trigger price",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, TriggerPrice: 90, TimeInForce: order.GoodTillCrossing},
			err:  errTriggerPriceUnsupported,
		},
		{name: "good till day", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, TimeInForce: order.GoodTillDay}, err: order.ErrUnsupportedTimeInForce},
		{name: "good till time without an end time", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, TimeInForce: order.GoodTillTime}, err: order.ErrUnsupportedTimeInForce},
		{
			name: "good till day with an end time",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, TimeInForce: order.GoodTillDay | order.GoodTillTime, EndTime: until},
			exp:  &PlaceOrderRequest{Type: "EXCHANGE LIMIT", Symbol: "tBTCUSD", Amount: 1, Price: 100, TimeInForce: until},
		},
		{
			name: "good till crossing, which is post only",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, TimeInForce: order.GoodTillCrossing},
			exp:  &PlaceOrderRequest{Type: "EXCHANGE LIMIT", Symbol: "tBTCUSD", Amount: 1, Price: 100, Flags: OrderFlagPostOnly},
		},
		{
			name: "good till crossing and post only",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, TimeInForce: order.GoodTillCrossing | order.PostOnly},
			exp:  &PlaceOrderRequest{Type: "EXCHANGE LIMIT", Symbol: "tBTCUSD", Amount: 1, Price: 100, Flags: OrderFlagPostOnly},
		},
		{name: "good till crossing market", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Market, Side: order.Buy, Amount: 1, TimeInForce: order.GoodTillCrossing}, err: order.ErrUnsupportedTimeInForce},
		{name: "good till crossing stop", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Stop, Side: order.Sell, Amount: 1, TriggerPrice: 90, TimeInForce: order.GoodTillCrossing}, err: order.ErrUnsupportedTimeInForce},
		{name: "stop or reduce", s: &order.Submit{AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Sell, Amount: 1, Price: 100, TimeInForce: order.StopOrReduce}, err: order.ErrUnsupportedTimeInForce},
		{name: "stop or reduce and post only", s: &order.Submit{AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Sell, Amount: 1, Price: 100, TimeInForce: order.StopOrReduce | order.PostOnly}, err: order.ErrUnsupportedTimeInForce},
		{name: "good till crossing and post only stop", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Stop, Side: order.Sell, Amount: 1, TriggerPrice: 90, TimeInForce: order.GoodTillCrossing | order.PostOnly}, err: order.ErrUnsupportedTimeInForce},
		{name: "good till day and post only", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, TimeInForce: order.GoodTillDay | order.PostOnly}, err: order.ErrUnsupportedTimeInForce},
		{name: "good till time and post only without an end time", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, TimeInForce: order.GoodTillTime | order.PostOnly}, err: order.ErrUnsupportedTimeInForce},
		{name: "fill or kill market", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Market, Side: order.Buy, Amount: 1, TimeInForce: order.FillOrKill}, err: order.ErrUnsupportedTimeInForce},
		{name: "immediate or cancel stop", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Stop, Side: order.Sell, Amount: 1, TriggerPrice: 90, TimeInForce: order.ImmediateOrCancel}, err: order.ErrUnsupportedTimeInForce},
		{name: "fill or kill stop limit", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.StopLimit, Side: order.Sell, Amount: 1, Price: 89, TriggerPrice: 90, TimeInForce: order.FillOrKill}, err: order.ErrUnsupportedTimeInForce},
		{
			name: "immediate or cancel market, which a market order already is",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Market, Side: order.Sell, Amount: 1, TimeInForce: order.ImmediateOrCancel},
			exp:  &PlaceOrderRequest{Type: "EXCHANGE MARKET", Symbol: "tBTCUSD", Amount: -1},
		},
		{name: "percentage trailing stop", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.TrailingStop, Side: order.Sell, Amount: 1, TrackingMode: order.Percentage, TrackingValue: 5}, err: errTrackingModeUnsupported},
		{
			name: "distance trailing stop",
			s:    &order.Submit{AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Type: order.TrailingStop, Side: order.Buy, Amount: 1, TrackingMode: order.Distance, TrackingValue: 50},
			exp:  &PlaceOrderRequest{Type: "TRAILING STOP", Symbol: "tBTCUSD", Amount: 1, TrailingPrice: 50},
		},
		{name: "client order ID", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, ClientOrderID: "abc"}, err: errInvalidClientOrderID},
		{name: "zero client order ID", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, ClientOrderID: "0"}, err: errInvalidClientOrderID},
		{name: "client order ID with leading zeros", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, ClientOrderID: "012"}, err: errInvalidClientOrderID},
		{name: "client order ID with a sign", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, ClientOrderID: "+12"}, err: errInvalidClientOrderID},
		{name: "client order ID with spaces", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, ClientOrderID: " 12 "}, err: errInvalidClientOrderID},
		{name: "client order ID of a space", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, ClientOrderID: " "}, err: errInvalidClientOrderID},
		{name: "client order ID with a trailing space", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, ClientOrderID: "12 "}, err: errInvalidClientOrderID},
		{name: "client order ID with a leading space", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, ClientOrderID: " 12"}, err: errInvalidClientOrderID},
		{name: "client order ID with a digit separator", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, ClientOrderID: "1_2"}, err: errInvalidClientOrderID},
		{name: "negative client order ID", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, ClientOrderID: "-12"}, err: errInvalidClientOrderID},
		{name: "margin client order ID with leading zeros", s: &order.Submit{AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, ClientOrderID: "012"}, err: errInvalidClientOrderID},
		{name: "client order ID past the largest", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, ClientOrderID: "18446744073709551616"}, err: errInvalidClientOrderID},
		{name: "client order ID with a line ending", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, ClientOrderID: "12\n"}, err: errInvalidClientOrderID},
		{name: "client order ID with a fraction", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, ClientOrderID: "7.0"}, err: errInvalidClientOrderID},
		{name: "client order ID with an exponent", s: &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, ClientOrderID: "7e0"}, err: errInvalidClientOrderID},
		{
			name: "price of five significant figures",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Sell, Amount: 1, Price: 60412},
			exp:  &PlaceOrderRequest{Type: "EXCHANGE LIMIT", Symbol: "tBTCUSD", Amount: -1, Price: 60412},
		},
		{
			name: "price of five significant figures and trailing zeros",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Sell, Amount: 1, Price: 123450},
			exp:  &PlaceOrderRequest{Type: "EXCHANGE LIMIT", Symbol: "tBTCUSD", Amount: -1, Price: 123450},
		},
		{
			name: "price of five significant figures and eight decimals",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 0.00012345},
			exp:  &PlaceOrderRequest{Type: "EXCHANGE LIMIT", Symbol: "tBTCUSD", Amount: 1, Price: 0.00012345},
		},
		{
			name: "stop limit's prices within Bitfinex's precision",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.StopLimit, Side: order.Sell, Amount: 1, Price: 58900, TriggerPrice: 59000},
			exp:  &PlaceOrderRequest{Type: "EXCHANGE STOP LIMIT", Symbol: "tBTCUSD", Amount: -1, Price: 59000, AuxiliaryLimitPrice: 58900},
		},
		{
			name: "stop limit at the lowest price with eight decimals",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.StopLimit, Side: order.Sell, Amount: 1, Price: 1e-8, TriggerPrice: 1e-8},
			exp:  &PlaceOrderRequest{Type: "EXCHANGE STOP LIMIT", Symbol: "tBTCUSD", Amount: -1, Price: 1e-8, AuxiliaryLimitPrice: 1e-8},
		},
		{
			name: "market order's price, which the request replaces with zero",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Market, Side: order.Buy, Amount: 1, Price: 60412.9},
			exp:  &PlaceOrderRequest{Type: "EXCHANGE MARKET", Symbol: "tBTCUSD", Amount: 1},
		},
		{
			name: "trailing stop's price, which the request replaces with zero",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.TrailingStop, Side: order.Sell, Amount: 1, Price: 89, TrackingValue: 50},
			exp:  &PlaceOrderRequest{Type: "EXCHANGE TRAILING STOP", Symbol: "tBTCUSD", Amount: -1, TrailingPrice: 50},
		},
		{
			name: "largest client order ID",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, ClientOrderID: "18446744073709551615"},
			exp:  &PlaceOrderRequest{Type: "EXCHANGE LIMIT", Symbol: "tBTCUSD", Amount: 1, Price: 100, ClientOrderID: math.MaxUint64},
		},
		{
			name: "client order ID ending in zero",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, ClientOrderID: "1678987199440"},
			exp:  &PlaceOrderRequest{Type: "EXCHANGE LIMIT", Symbol: "tBTCUSD", Amount: 1, Price: 100, ClientOrderID: 1678987199440},
		},
		{
			name: "client ID without a client order ID",
			s:    &order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, ClientID: "desk"},
			exp:  &PlaceOrderRequest{Type: "EXCHANGE LIMIT", Symbol: "tBTCUSD", Amount: 1, Price: 100},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := placeOrderRequest(tc.s)
			require.ErrorIs(t, err, tc.err, "placeOrderRequest must return the expected error")
			assert.Equal(t, tc.exp, got, "placeOrderRequest should map the order to Bitfinex's request")
		})
	}
}

// orderOptionCase is an option of an order or a modification that Bitfinex takes no field for, set alone, and the error
// refusing it
type orderOptionCase struct {
	name              string
	risk              order.RiskManagementModes
	triggerPriceType  order.PriceType
	slippageTolerance float64
	err               error
}

// orderOptionCases returns each take profit and stop loss mode, each field of a take profit, stop loss and stop entry set
// alone, as wrappers read them by price or by flag, each price type for a trigger but the last price, and slippage
// tolerances within the range orders take, above it and below it
func orderOptionCases() []orderOptionCase {
	legs := []struct {
		name string
		of   func(*order.RiskManagementModes) *order.RiskManagement
	}{
		{"take profit", func(r *order.RiskManagementModes) *order.RiskManagement { return &r.TakeProfit }},
		{"stop loss", func(r *order.RiskManagementModes) *order.RiskManagement { return &r.StopLoss }},
		{"stop entry", func(r *order.RiskManagementModes) *order.RiskManagement { return &r.StopEntry }},
	}
	fields := []struct {
		name string
		set  func(*order.RiskManagement)
	}{
		{"flag", func(m *order.RiskManagement) { m.Enabled = true }},
		{"mark price trigger", func(m *order.RiskManagement) { m.TriggerPriceType = order.MarkPrice }},
		{"index price trigger", func(m *order.RiskManagement) { m.TriggerPriceType = order.IndexPrice }},
		{"unknown price type trigger", func(m *order.RiskManagement) { m.TriggerPriceType = order.UnknownPriceType }},
		{"price", func(m *order.RiskManagement) { m.Price = 120 }},
		{"negative price", func(m *order.RiskManagement) { m.Price = -120 }},
		{"price that is not a number", func(m *order.RiskManagement) { m.Price = math.NaN() }},
		{"limit price", func(m *order.RiskManagement) { m.LimitPrice = 121 }},
		{"order type", func(m *order.RiskManagement) { m.OrderType = order.Limit }},
	}
	cases := make([]orderOptionCase, 0, 14+len(legs)*len(fields))
	cases = append(cases,
		orderOptionCase{name: "a full take profit and stop loss mode", risk: order.RiskManagementModes{Mode: "full"}, err: errRiskManagementUnsupported},
		orderOptionCase{name: "a partial take profit and stop loss mode", risk: order.RiskManagementModes{Mode: "partial"}, err: errRiskManagementUnsupported},
		orderOptionCase{name: "a trigger on the index price", triggerPriceType: order.IndexPrice, err: errTriggerPriceTypeUnsupported},
		orderOptionCase{name: "a trigger on the mark price", triggerPriceType: order.MarkPrice, err: errTriggerPriceTypeUnsupported},
		orderOptionCase{name: "a trigger on an unknown price type", triggerPriceType: order.UnknownPriceType, err: errTriggerPriceTypeUnsupported},
		orderOptionCase{name: "a slippage tolerance", slippageTolerance: 0.001, err: errSlippageUnsupported},
		orderOptionCase{name: "the positive slippage tolerance closest to zero", slippageTolerance: math.SmallestNonzeroFloat64, err: errSlippageUnsupported},
		orderOptionCase{name: "a slippage tolerance of 1", slippageTolerance: 1, err: errSlippageUnsupported},
		orderOptionCase{name: "a slippage tolerance above 1", slippageTolerance: 2, err: errSlippageUnsupported},
		orderOptionCase{name: "a negative slippage tolerance", slippageTolerance: -0.001, err: errSlippageUnsupported},
		orderOptionCase{name: "the negative slippage tolerance closest to zero", slippageTolerance: -math.SmallestNonzeroFloat64, err: errSlippageUnsupported},
		orderOptionCase{name: "a slippage tolerance that is not a number", slippageTolerance: math.NaN(), err: errSlippageUnsupported},
		orderOptionCase{name: "an infinite slippage tolerance", slippageTolerance: math.Inf(1), err: errSlippageUnsupported},
		orderOptionCase{name: "a negative infinite slippage tolerance", slippageTolerance: math.Inf(-1), err: errSlippageUnsupported},
	)
	for _, leg := range legs {
		for _, field := range fields {
			c := orderOptionCase{name: "a " + leg.name + "'s " + field.name, err: errRiskManagementUnsupported}
			field.set(leg.of(&c.risk))
			cases = append(cases, c)
		}
	}
	return cases
}

func TestCheckPricePrecision(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		prices []float64
		err    error
	}{
		{name: "no price"},
		{name: "zero", prices: []float64{0}},
		{name: "one figure", prices: []float64{1}},
		{name: "five figures", prices: []float64{60412}},
		{name: "five figures and trailing zeros", prices: []float64{123450}},
		{name: "one figure and trailing zeros", prices: []float64{100000}},
		{name: "five figures with decimals", prices: []float64{23.456}},
		{name: "five figures and eight decimals", prices: []float64{0.00012345}},
		{name: "one figure and eight decimals", prices: []float64{0.00000001}},
		{name: "three figures and eight decimals", prices: []float64{0.00000355}},
		{name: "seven at the eighth decimal", prices: []float64{0.00000007}},
		{name: "two decimals no float holds exactly", prices: []float64{0.29}},
		{name: "five figures and seven trailing zeros", prices: []float64{123450000000}},
		{name: "one figure and nine trailing zeros", prices: []float64{1000000000}},
		{name: "five figures and eight trailing zeros", prices: []float64{5903100000000}},
		{name: "six figures with a decimal", prices: []float64{60412.5}, err: errPriceTooPrecise},
		{name: "six figures", prices: []float64{123456}, err: errPriceTooPrecise},
		{name: "six figures with interior zeros", prices: []float64{100001}, err: errPriceTooPrecise},
		{name: "six figures with zeros after the point", prices: []float64{1000.05}, err: errPriceTooPrecise},
		{name: "six figures below one", prices: []float64{0.123456}, err: errPriceTooPrecise},
		{name: "six figures with decimals", prices: []float64{23.4567}, err: errPriceTooPrecise},
		{name: "six figures and nine decimals", prices: []float64{0.000123456}, err: errPriceTooPrecise},
		{name: "five figures and nine decimals", prices: []float64{0.000012345}, err: errPriceTooPrecise},
		{name: "one figure and nine decimals", prices: []float64{0.000000001}, err: errPriceTooPrecise},
		{name: "four figures and nine decimals", prices: []float64{0.000003555}, err: errPriceTooPrecise},
		{name: "the float after 0.3, which the request writes with 17 figures", prices: []float64{math.Nextafter(0.3, 1)}, err: errPriceTooPrecise},
		{name: "the float before 23.456, which the request writes with 17 figures", prices: []float64{math.Nextafter(23.456, 0)}, err: errPriceTooPrecise},
		{name: "a negative price, which the request's body refuses", prices: []float64{-60412.5}},
		{name: "not a number, which the request's body refuses", prices: []float64{math.NaN()}},
		{name: "infinity, which the request's body refuses", prices: []float64{math.Inf(1)}},
		{name: "two prices within the precision", prices: []float64{60412, 58900}},
		{name: "two prices within the precision, of different magnitudes", prices: []float64{100000, 99999}},
		{name: "no price, then a price of six figures", prices: []float64{0, 60412.5}, err: errPriceTooPrecise},
		{name: "a price of five figures and none", prices: []float64{60412, 0}},
		{name: "a first price of six figures", prices: []float64{60412.5, 60412}, err: errPriceTooPrecise},
		{name: "a second price of six figures", prices: []float64{60412, 60412.5}, err: errPriceTooPrecise},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, checkPricePrecision(tc.prices...), tc.err, "checkPricePrecision should check %v against five significant figures and eight decimals", tc.prices)
		})
	}
}

func TestCheckOrderOptions(t *testing.T) {
	t.Parallel()
	assert.NoError(t, checkOrderOptions(new(order.RiskManagementModes), order.LastPrice, 0), "checkOrderOptions should take a trigger on the last price, a price type's zero value, as none")
	t.Run("a slippage tolerance of negative zero", func(t *testing.T) {
		t.Parallel()
		assert.NoError(t, checkOrderOptions(new(order.RiskManagementModes), order.LastPrice, math.Copysign(0, -1)), "checkOrderOptions should take a slippage tolerance of negative zero as none")
	})
	for _, tc := range orderOptionCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, checkOrderOptions(&tc.risk, tc.triggerPriceType, tc.slippageTolerance), tc.err, "checkOrderOptions should refuse %s", tc.name)
		})
	}
}

func TestCheckStopDirection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		s    order.Submit
		err  error
	}{
		{name: "a buy triggering as the price rises", s: order.Submit{Type: order.Stop, Amount: 1, Side: order.Buy, StopDirection: order.StopUp}},
		{name: "a bid triggering as the price rises", s: order.Submit{Type: order.Stop, Amount: 1, Side: order.Bid, StopDirection: order.StopUp}},
		{name: "a long triggering as the price rises", s: order.Submit{Type: order.Stop, Amount: 1, Side: order.Long, StopDirection: order.StopUp}},
		{name: "a sell triggering as the price rises", s: order.Submit{Type: order.Stop, Amount: 1, Side: order.Sell, StopDirection: order.StopUp}, err: errStopDirectionUnsupported},
		{name: "an ask triggering as the price rises", s: order.Submit{Type: order.Stop, Amount: 1, Side: order.Ask, StopDirection: order.StopUp}, err: errStopDirectionUnsupported},
		{name: "a short triggering as the price rises", s: order.Submit{Type: order.Stop, Amount: 1, Side: order.Short, StopDirection: order.StopUp}, err: errStopDirectionUnsupported},
		{name: "a sell and an ask at once triggering as the price rises", s: order.Submit{Type: order.Stop, Amount: 1, Side: order.Sell | order.Ask, StopDirection: order.StopUp}, err: errStopDirectionUnsupported},
		{name: "a buy triggering as the price falls, the direction's zero value", s: order.Submit{Type: order.Stop, Amount: 1, Side: order.Buy, StopDirection: order.StopDown}},
		{name: "a bid triggering as the price falls", s: order.Submit{Type: order.Stop, Amount: 1, Side: order.Bid, StopDirection: order.StopDown}},
		{name: "a long triggering as the price falls", s: order.Submit{Type: order.Stop, Amount: 1, Side: order.Long, StopDirection: order.StopDown}},
		{name: "a sell triggering as the price falls", s: order.Submit{Type: order.Stop, Amount: 1, Side: order.Sell, StopDirection: order.StopDown}},
		{name: "an ask triggering as the price falls", s: order.Submit{Type: order.Stop, Amount: 1, Side: order.Ask, StopDirection: order.StopDown}},
		{name: "a short triggering as the price falls", s: order.Submit{Type: order.Stop, Amount: 1, Side: order.Short, StopDirection: order.StopDown}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, checkStopDirection(&tc.s), tc.err, "checkStopDirection should take or refuse %s as Bitfinex's stops trigger", tc.name)
		})
	}
}

func TestSubmitOrder(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	_, err := e.SubmitOrder(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrSubmissionIsNil, "SubmitOrder must refuse a nil submission")
	_, err = e.SubmitOrder(t.Context(), &order.Submit{Exchange: e.Name, AssetType: asset.MarginFunding, Pair: testFundingUSD, Type: order.Limit, Side: order.Buy, Amount: 1, Price: 1})
	require.ErrorIs(t, err, asset.ErrNotSupported, "SubmitOrder must refuse funding orders")
	limit := order.Submit{AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 1}
	refused := newRequestCheckExchange(t, http.StatusOK, `["error",10020,"symbol: invalid"]`, `POST /v2/auth/w/order/submit {"type":"EXCHANGE LIMIT","symbol":"tBTCUSD","amount":"1","price":"1"}`)
	limit.Exchange = refused.Name
	_, err = refused.SubmitOrder(t.Context(), &limit)
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr, "SubmitOrder must return the error Bitfinex reports, placing the order once")
	assert.Equal(t, &APIError{Code: 10020, Message: "symbol: invalid"}, apiErr, "SubmitOrder should return the error Bitfinex reports as it reports it")
	unanswered := newResponseServerExchange(t, `[1678987199,"on-req",null,null,[],null,"SUCCESS","Submitting 0 orders."]`)
	limit.Exchange = unanswered.Name
	_, err = unanswered.SubmitOrder(t.Context(), &limit)
	require.ErrorIs(t, err, common.ErrNoResponse, "SubmitOrder must report a reply without the order placed")
	unsent, bodies := newRequestBodyExchange(t, "/v2/auth/w/order/submit", `[1678987199,"on-req",null,null,[],null,"SUCCESS","Submitting 0 orders."]`)
	limit.Exchange, limit.RiskManagementModes = unsent.Name, order.RiskManagementModes{StopLoss: order.RiskManagement{Enabled: true, Price: 0.9}}
	_, err = unsent.SubmitOrder(t.Context(), &limit)
	assert.ErrorIs(t, err, errRiskManagementUnsupported, "SubmitOrder should refuse a stop loss, which Bitfinex takes no field for")
	// Serial, as the order is used again and the requests sent are checked after it
	t.Run("an OCO order with a stop loss", func(t *testing.T) {
		limit.Type = order.OCO
		_, err := unsent.SubmitOrder(t.Context(), &limit)
		assert.ErrorIs(t, err, order.ErrUnsupportedOrderType, "SubmitOrder should refuse an OCO order for its type, whatever its stop loss")
	})
	limit.Type, limit.RiskManagementModes, limit.TriggerPriceType = order.Limit, order.RiskManagementModes{}, order.MarkPrice
	_, err = unsent.SubmitOrder(t.Context(), &limit)
	assert.ErrorIs(t, err, errTriggerPriceTypeUnsupported, "SubmitOrder should refuse a trigger price type, which Bitfinex takes no field for")
	limit.TriggerPriceType, limit.Leverage = order.LastPrice, 3
	_, err = unsent.SubmitOrder(t.Context(), &limit)
	assert.ErrorIs(t, err, order.ErrSubmitLeverageNotSupported, "SubmitOrder should refuse a spot order's leverage, which Bitfinex takes only with a derivative order")
	assert.Empty(t, bodies, "SubmitOrder should send no order it refuses")
	refuses := func(t *testing.T, s *order.Submit, exp error) {
		t.Helper()
		ex := newRefusingTestExchange(t)
		s.Exchange, s.AssetType, s.Pair, s.Amount = ex.Name, asset.Spot, currency.NewBTCUSD(), 1
		_, err := ex.SubmitOrder(t.Context(), s)
		assert.ErrorIs(t, err, exp, "SubmitOrder should refuse the order, sending nothing")
	}
	for _, tc := range []struct {
		name string
		s    order.Submit
		err  error
	}{
		// Bitfinex signs an amount by its side
		{name: "a side that both buys and sells", s: order.Submit{Type: order.Limit, Side: order.Buy | order.Sell, Price: 1}, err: order.ErrSideIsInvalid},
		// Bitfinex would trail by a price distance of 5
		{name: "a stop trailing by a percentage", s: order.Submit{Type: order.TrailingStop, Side: order.Sell, TrackingMode: order.Percentage, TrackingValue: 5}, err: errTrackingModeUnsupported},
		{name: "a quote amount", s: order.Submit{Type: order.Market, Side: order.Buy, QuoteAmount: 50}, err: errQuoteAmountUnsupported},
		{name: "a margin type for a spot order", s: order.Submit{Type: order.Limit, Side: order.Buy, Price: 1, MarginType: margin.Isolated}, err: margin.ErrMarginTypeUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			refuses(t, &tc.s, tc.err)
		})
	}
	for _, tc := range orderOptionCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			refuses(t, &order.Submit{Type: order.Limit, Side: order.Buy, Price: 1, RiskManagementModes: tc.risk, TriggerPriceType: tc.triggerPriceType, SlippageTolerance: tc.slippageTolerance}, tc.err)
		})
	}

	// Bitfinex places each order with its price at 90: a stop's and a stop limit's trigger, and a trailing stop's stop
	placed := newResponseServerExchange(t, `[1678987199,"on-req",null,null,[[1747566431,null,1678987199446,"tBTCUSD",1678987199446,1678987199448,-1,-1,"EXCHANGE STOP",null,null,null,0,"ACTIVE",null,null,90,0,0,0,null,null,null,0,0,null,null,null,"API>BFX",null,null,null]],null,"SUCCESS","Submitting exchange stop sell order for 1 BTC."]`)
	// The cases share placed in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		s                   order.Submit
		price, triggerPrice float64
	}{
		{s: order.Submit{Type: order.Stop, Price: 89, TriggerPrice: 90}, triggerPrice: 90},
		{s: order.Submit{Type: order.StopLimit, Price: 89, TriggerPrice: 90}, price: 89, triggerPrice: 90},
		{s: order.Submit{Type: order.TrailingStop, Price: 89, TrackingMode: order.Distance, TrackingValue: 5}, triggerPrice: 90},
	} {
		for _, clientID := range []string{"", "desk"} {
			t.Run(tc.s.Type.String()+" with client ID "+strconv.Quote(clientID), func(t *testing.T) {
				s := tc.s
				s.Exchange, s.AssetType, s.Pair, s.Side, s.Amount, s.ClientID = placed.Name, asset.Spot, currency.NewBTCUSD(), order.Sell, 1, clientID
				given := s
				resp, err := placed.SubmitOrder(t.Context(), &s)
				require.NoErrorf(t, err, "SubmitOrder must not error for a %s order", tc.s.Type)
				assert.Equal(t, given, s, "SubmitOrder should leave the order it is given unchanged")
				assert.Equalf(t, &order.SubmitResponse{
					Exchange: placed.Name, Type: tc.s.Type, Side: order.Sell, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Price: tc.price, Amount: 1, TriggerPrice: tc.triggerPrice,
					ClientID: clientID, LastUpdated: resp.LastUpdated, Date: resp.Date, Status: order.Active, OrderID: "1747566431",
				}, resp, "SubmitOrder should report a %s order as asked for, with a limit price only for a stop limit, and a trailing stop's trigger price as Bitfinex placed it", tc.s.Type)
			})
		}
	}
	for _, tc := range []struct {
		orderType                  order.Type
		remaining, average, status string
		exp                        order.Status
	}{
		{order.Limit, "0", "100", `"EXECUTED @ 100.0(1.0)"`, order.Filled},
		{order.Limit, "1", "0", `"NOVEL"`, order.New},
		{order.Market, "1", "0", `"ACTIVE"`, order.Active},
		{order.Market, "0.5", "100", `"PARTIALLY FILLED @ 100.0(0.5)"`, order.PartiallyFilled},
		{order.Market, "1", "0", `"CANCELED"`, order.Cancelled},
		{order.Market, "1", "0", `"NOVEL"`, order.New},
		{order.Market, "1", "0", "null", order.New},
	} {
		t.Run("a "+tc.orderType.Lower()+" order accepted with status "+tc.status, func(t *testing.T) {
			t.Parallel()
			ex := newResponseServerExchange(t, `[1678987199,"on-req",null,null,[[1747566431,null,1678987199446,"tBTCUSD",1678987199446,1678987199448,`+tc.remaining+`,1,"EXCHANGE `+tc.orderType.String()+`",null,null,null,0,`+tc.status+`,null,null,100,`+tc.average+`,0,0,null,null,null,0,0,null,null,null,"API>BFX",null,null,null]],null,"SUCCESS","Submitting 1 orders."]`)
			resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: tc.orderType, Side: order.Buy, Amount: 1, Price: 100})
			require.NoErrorf(t, err, "SubmitOrder must not error for a %s order accepted with status %s", tc.orderType, tc.status)
			assert.Equalf(t, tc.exp, resp.Status, "SubmitOrder should report a %s order accepted with status %s as %s", tc.orderType, tc.status, tc.exp)
		})
	}
	t.Run("client order IDs", func(t *testing.T) {
		t.Parallel()
		ex, bodies := newRequestBodyExchange(t, "/v2/auth/w/order/submit", `[1678987199,"on-req",null,null,[[1747566431,null,7,"tBTCUSD",1678987199446,1678987199448,1,1,"EXCHANGE LIMIT",null,null,null,0,"ACTIVE",null,null,100,0,0,0,null,null,null,0,0,null,null,null,"API>BFX",null,null,null]],null,"SUCCESS","Submitting exchange limit buy order for 1 BTC."]`)
		// The cases share ex in order, as each placed order's body is read from it in turn
		for _, clientID := range []string{"", "desk"} {
			t.Run("client ID "+cmp.Or(clientID, "unset"), func(t *testing.T) {
				for _, cid := range []string{"0", "007"} {
					t.Run("refuses client order ID "+cid, func(t *testing.T) {
						s := order.Submit{Exchange: ex.Name, AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, ClientID: clientID, ClientOrderID: cid}
						resp, err := ex.SubmitOrder(t.Context(), &s)
						assert.ErrorIsf(t, err, errInvalidClientOrderID, "SubmitOrder should refuse client order ID %q beside client ID %q", cid, clientID)
						assert.Nilf(t, resp, "SubmitOrder should return no response for client order ID %q", cid)
					})
				}
				assert.Empty(t, bodies, "SubmitOrder should send no order whose client order ID it refuses")
				for _, cid := range []string{"7", "4294967297"} {
					t.Run("places client order ID "+cid, func(t *testing.T) {
						s := order.Submit{Exchange: ex.Name, AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, ClientID: clientID, ClientOrderID: cid}
						resp, err := ex.SubmitOrder(t.Context(), &s)
						require.NoErrorf(t, err, "SubmitOrder must place an order with client order ID %s beside client ID %q", cid, clientID)
						assert.Equalf(t, cid, resp.ClientOrderID, "SubmitOrder should report client order ID %s, which it sends, beside client ID %q", cid, clientID)
						var sent map[string]any
						require.NoError(t, json.Unmarshal([]byte(requestBody(t, bodies)), &sent), "Decoding the order sent must not error")
						exp, err := strconv.ParseFloat(cid, 64)
						require.NoError(t, err, "ParseFloat must not error")
						assert.Equalf(t, exp, sent["cid"], "SubmitOrder should send client order ID %s as its number beside client ID %q", cid, clientID)
					})
				}
			})
		}
	})
	t.Run("client order IDs through the websocket", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the websocket would place the order on Bitfinex")
		}
		ex := newRefusingTestExchange(t)
		venue := connectLoggedInTestExchange(t, ex)
		req := wsTestOrderRequest(t)
		clientIDs := []string{"", "desk"}
		// The cases share the websocket in order: each placement finds the order it sent by how many came before it, and the
		// check after them reads every order the placements that ran reported
		for _, clientID := range clientIDs {
			for _, cid := range []string{"0", "007"} {
				t.Run("refuses client order ID "+cid+" beside client ID "+cmp.Or(clientID, "unset"), func(t *testing.T) {
					s := order.Submit{Exchange: ex.Name, AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: req.Amount, Price: req.Price, ClientID: clientID, ClientOrderID: cid}
					resp, err := ex.SubmitOrder(t.Context(), &s)
					assert.ErrorIsf(t, err, errInvalidClientOrderID, "SubmitOrder should refuse client order ID %q beside client ID %q through the websocket", cid, clientID)
					assert.Nilf(t, resp, "SubmitOrder should return no response for client order ID %q through the websocket", cid)
				})
			}
		}
		assertNoWebsocketInputs(t, venue, "SubmitOrder")
		var placedIDs []float64
		for _, clientID := range clientIDs {
			for _, cid := range []string{"7", "4294967297"} {
				t.Run("places client order ID "+cid+" beside client ID "+cmp.Or(clientID, "unset"), func(t *testing.T) {
					placed := len(venue.inputs(wsOrderNew))
					s := order.Submit{Exchange: ex.Name, AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: req.Amount, Price: req.Price, ClientID: clientID, ClientOrderID: cid}
					resp, err := ex.SubmitOrder(t.Context(), &s)
					require.NoErrorf(t, err, "SubmitOrder must place an order with client order ID %s beside client ID %q through the websocket", cid, clientID)
					exp, err := strconv.ParseFloat(cid, 64)
					require.NoError(t, err, "ParseFloat must not error")
					placedIDs = append(placedIDs, exp)
					assert.Equalf(t, cid, resp.ClientOrderID, "SubmitOrder should report client order ID %s, which it sends, beside client ID %q through the websocket", cid, clientID)
					inputs := venue.inputs(wsOrderNew)
					require.Lenf(t, inputs, placed+1, "SubmitOrder must place the order with client order ID %s beside client ID %q through the websocket", cid, clientID)
					var sent map[string]any
					require.NoError(t, json.Unmarshal(inputs[placed], &sent), "Decoding the order sent must not error")
					assert.Equalf(t, exp, sent["cid"], "SubmitOrder should send client order ID %s as its number beside client ID %q through the websocket", cid, clientID)
				})
			}
		}
		inputs := venue.inputs(wsOrderNew)
		require.Len(t, inputs, len(placedIDs), "SubmitOrder must place each order it reports placed once through the websocket")
		for i := range inputs {
			var sent map[string]any
			require.NoError(t, json.Unmarshal(inputs[i], &sent), "Decoding the order sent must not error")
			assert.Equalf(t, placedIDs[i], sent["cid"], "SubmitOrder should send client order ID %v as its number through the websocket", placedIDs[i])
		}
	})
	t.Run("stop directions, slippage tolerances, trigger prices, end times and flags over REST and the websocket", func(t *testing.T) {
		t.Parallel()
		until := time.Date(2032, 2, 29, 12, 34, 56, 0, time.FixedZone("AEDT", 11*60*60))
		cases := []struct {
			name string
			s    order.Submit
			// err is the refusal, sending nothing; without one the order is placed as it would be with no direction
			err error
		}{
			{name: "a sell stop triggering as the price rises", s: order.Submit{Type: order.Stop, Side: order.Sell, Amount: 1, TriggerPrice: 90, StopDirection: order.StopUp}, err: errStopDirectionUnsupported},
			{name: "an ask stop limit triggering as the price rises", s: order.Submit{Type: order.StopLimit, Side: order.Ask, Amount: 1, Price: 89, TriggerPrice: 90, StopDirection: order.StopUp}, err: errStopDirectionUnsupported},
			{name: "an ask stop limit triggering as the price rises, at its limit price", s: order.Submit{Type: order.StopLimit, Side: order.Ask, Amount: 1, Price: 90, TriggerPrice: 90, StopDirection: order.StopUp}, err: errStopDirectionUnsupported},
			{name: "an ask stop limit triggering as the price rises, below its limit price", s: order.Submit{Type: order.StopLimit, Side: order.Ask, Amount: 1, Price: 91, TriggerPrice: 90, StopDirection: order.StopUp}, err: errStopDirectionUnsupported},
			{name: "a short trailing stop triggering as the price rises", s: order.Submit{Type: order.TrailingStop, Side: order.Short, Amount: 1, TrackingValue: 5, StopDirection: order.StopUp}, err: errStopDirectionUnsupported},
			{name: "a reduce only sell stop triggering as the price rises", s: order.Submit{Type: order.Stop, Side: order.Sell, Amount: 1, TriggerPrice: 90, StopDirection: order.StopUp, ReduceOnly: true}, err: errStopDirectionUnsupported},
			{name: "an ask and short stop triggering as the price rises", s: order.Submit{Type: order.Stop, Side: order.Ask | order.Short, Amount: 1, TriggerPrice: 90, StopDirection: order.StopUp}, err: errStopDirectionUnsupported},
			{name: "a buy stop triggering as the price rises, with a slippage tolerance", s: order.Submit{Type: order.Stop, Side: order.Buy, Amount: 1, TriggerPrice: 110, StopDirection: order.StopUp, SlippageTolerance: 0.001}, err: errSlippageUnsupported},
			{name: "a market buy with a slippage tolerance", s: order.Submit{Type: order.Market, Side: order.Buy, Amount: 1, SlippageTolerance: 0.001}, err: errSlippageUnsupported},
			{name: "a market buy with a slippage tolerance past eight decimals", s: order.Submit{Type: order.Market, Side: order.Buy, Amount: 1, SlippageTolerance: 1e-9}, err: errSlippageUnsupported},
			{name: "a limit sell with an infinite slippage tolerance", s: order.Submit{Type: order.Limit, Side: order.Sell, Amount: 1, Price: 100, SlippageTolerance: math.Inf(1)}, err: errSlippageUnsupported},
			{name: "a reduce only market sell with a slippage tolerance", s: order.Submit{Type: order.Market, Side: order.Sell, Amount: 1, ReduceOnly: true, SlippageTolerance: 0.001}, err: errSlippageUnsupported},
			{name: "a post only limit buy with a slippage tolerance", s: order.Submit{Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, TimeInForce: order.PostOnly, SlippageTolerance: 0.001}, err: errSlippageUnsupported},
			{name: "an immediate or cancel limit sell with a negative slippage tolerance", s: order.Submit{Type: order.Limit, Side: order.Sell, Amount: 1, Price: 100, TimeInForce: order.ImmediateOrCancel, SlippageTolerance: -0.001}, err: errSlippageUnsupported},
			{name: "a sell trailing stop with a slippage tolerance", s: order.Submit{Type: order.TrailingStop, Side: order.Sell, Amount: 1, TrackingValue: 5, SlippageTolerance: 0.001}, err: errSlippageUnsupported},
			{name: "a sell trailing stop with a trigger price", s: order.Submit{Type: order.TrailingStop, Side: order.Sell, Amount: 1, Price: 89, TriggerPrice: 70, TrackingMode: order.Distance, TrackingValue: 5}, err: errTriggerPriceUnsupported},
			{name: "a sell trailing stop with a trigger price and no distance", s: order.Submit{Type: order.TrailingStop, Side: order.Sell, Amount: 1, TriggerPrice: 70}, err: errTriggerPriceUnsupported},
			{name: "a sell trailing stop with its price as its trigger price", s: order.Submit{Type: order.TrailingStop, Side: order.Sell, Amount: 1, Price: 70, TriggerPrice: 70, TrackingValue: 5}, err: errTriggerPriceUnsupported},
			{name: "a buy limit with an end time but no time in force", s: order.Submit{Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, EndTime: until}, err: order.ErrUnsupportedTimeInForce},
			{name: "a good till cancelled buy limit with an end time", s: order.Submit{Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, TimeInForce: order.GoodTillCancel, EndTime: until}, err: order.ErrUnsupportedTimeInForce},
			{name: "a good till day buy limit with an end time", s: order.Submit{Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, TimeInForce: order.GoodTillDay, EndTime: until}, err: order.ErrUnsupportedTimeInForce},
			{name: "an immediate or cancel buy limit with an end time", s: order.Submit{Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, TimeInForce: order.ImmediateOrCancel, EndTime: until}, err: order.ErrUnsupportedTimeInForce},
			{name: "a fill or kill buy limit with an end time", s: order.Submit{Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, TimeInForce: order.FillOrKill, EndTime: until}, err: order.ErrUnsupportedTimeInForce},
			{name: "a market sell with an end time", s: order.Submit{Type: order.Market, Side: order.Sell, Amount: 1, EndTime: until}, err: order.ErrUnsupportedTimeInForce},
			{name: "a sell stop with an end time", s: order.Submit{Type: order.Stop, Side: order.Sell, Amount: 1, TriggerPrice: 90, EndTime: until}, err: order.ErrUnsupportedTimeInForce},
			{name: "a sell stop limit with an end time", s: order.Submit{Type: order.StopLimit, Side: order.Sell, Amount: 1, Price: 89, TriggerPrice: 90, EndTime: until}, err: order.ErrUnsupportedTimeInForce},
			{name: "a sell trailing stop with an end time", s: order.Submit{Type: order.TrailingStop, Side: order.Sell, Amount: 1, TrackingValue: 5, EndTime: until}, err: order.ErrUnsupportedTimeInForce},
			{name: "a good till time sell limit with its end time", s: order.Submit{Type: order.Limit, Side: order.Sell, Amount: 1, Price: 100, TimeInForce: order.GoodTillTime, EndTime: until}},
			{name: "a post only and reduce only sell limit", s: order.Submit{Type: order.Limit, Side: order.Sell, Amount: 1, Price: 100, TimeInForce: order.PostOnly, ReduceOnly: true}},
			{name: "a buy stop triggering as the price rises", s: order.Submit{Type: order.Stop, Side: order.Buy, Amount: 1, TriggerPrice: 110, StopDirection: order.StopUp}},
			{name: "a buy stop triggering as the price rises, with a client order ID", s: order.Submit{Type: order.Stop, Side: order.Buy, Amount: 1, TriggerPrice: 110, StopDirection: order.StopUp, ClientOrderID: "493"}},
			{name: "a bid stop limit triggering as the price rises", s: order.Submit{Type: order.StopLimit, Side: order.Bid, Amount: 1, Price: 111, TriggerPrice: 110, StopDirection: order.StopUp}},
			{name: "a long trailing stop triggering as the price rises", s: order.Submit{Type: order.TrailingStop, Side: order.Long, Amount: 1, TrackingValue: 5, StopDirection: order.StopUp}},
			{name: "a buy stop with no direction", s: order.Submit{Type: order.Stop, Side: order.Buy, Amount: 1, TriggerPrice: 110}},
			{name: "a bid stop limit with no direction", s: order.Submit{Type: order.StopLimit, Side: order.Bid, Amount: 1, Price: 111, TriggerPrice: 110}},
			{name: "a long trailing stop with no direction", s: order.Submit{Type: order.TrailingStop, Side: order.Long, Amount: 1, TrackingValue: 5}},
			{name: "a sell stop triggering as the price falls", s: order.Submit{Type: order.Stop, Side: order.Sell, Amount: 1, TriggerPrice: 90, StopDirection: order.StopDown}},
			{name: "a sell and ask stop triggering as the price falls", s: order.Submit{Type: order.Stop, Side: order.Sell | order.Ask, Amount: 1, TriggerPrice: 90, StopDirection: order.StopDown}},
			{name: "a market buy with a slippage tolerance of negative zero, taken as none", s: order.Submit{Type: order.Market, Side: order.Buy, Amount: 1, SlippageTolerance: math.Copysign(0, -1)}},
			{name: "a sell limit given a rising direction", s: order.Submit{Type: order.Limit, Side: order.Sell, Amount: 1, Price: 100, StopDirection: order.StopUp}},
			{name: "a market sell given a rising direction", s: order.Submit{Type: order.Market, Side: order.Sell, Amount: 1, StopDirection: order.StopUp}},
		}
		assets := []asset.Item{asset.Spot, asset.Margin, asset.USDTMarginedFutures, asset.CoinMarginedFutures}
		// placed returns the body an accepted order is sent with, the one it builds with no direction, as Bitfinex takes none
		placed := func(t *testing.T, s *order.Submit) map[string]any {
			t.Helper()
			plain := *s
			plain.StopDirection = order.StopDown
			req, err := placeOrderRequest(&plain)
			require.NoError(t, err, "placeOrderRequest must build the order with no direction")
			body, err := req.body()
			require.NoError(t, err, "body must not error")
			b, err := json.Marshal(body)
			require.NoError(t, err, "Marshal must not error")
			var exp map[string]any
			require.NoError(t, json.Unmarshal(b, &exp), "Unmarshal must not error")
			// Written out, so that a wrong conversion fails: until in UTC, and post only (4096) with reduce only (1024)
			if !s.EndTime.IsZero() {
				exp["tif"] = "2032-02-29 01:34:56"
			}
			if s.ReduceOnly {
				exp["flags"] = 5120.0
			}
			return exp
		}
		// checkResponse checks what is reported of an order placed: neither a stop nor a trailing stop has a price of its
		// own, and a trailing stop's trigger is the price Bitfinex placed it at, 100 over REST and the websocket
		checkResponse := func(t *testing.T, name string, s *order.Submit, resp *order.SubmitResponse) {
			t.Helper()
			require.NotNilf(t, resp, "SubmitOrder must return a response for %s", name)
			assert.Equalf(t, s.Side, resp.Side, "SubmitOrder should report the side of %s", name)
			assert.Equalf(t, s.TimeInForce, resp.TimeInForce, "SubmitOrder should report the time in force of %s", name)
			assert.Equalf(t, order.Active, resp.Status, "SubmitOrder should report %s active, as Bitfinex placed it", name)
			switch s.Type {
			case order.Stop:
				assert.Zerof(t, resp.Price, "SubmitOrder should report no price for %s", name)
				assert.Equalf(t, s.TriggerPrice, resp.TriggerPrice, "SubmitOrder should report the trigger price of %s", name)
			case order.StopLimit:
				assert.Equalf(t, s.Price, resp.Price, "SubmitOrder should report the limit price of %s", name)
				assert.Equalf(t, s.TriggerPrice, resp.TriggerPrice, "SubmitOrder should report the trigger price of %s", name)
			case order.TrailingStop:
				assert.Zerof(t, resp.Price, "SubmitOrder should report no price for %s", name)
				assert.Equalf(t, 100.0, resp.TriggerPrice, "SubmitOrder should report the trigger price Bitfinex placed %s at", name)
			case order.Limit:
				assert.Equalf(t, s.Price, resp.Price, "SubmitOrder should report the limit price of %s", name)
			}
		}
		t.Run("over REST", func(t *testing.T) {
			t.Parallel()
			for _, a := range assets {
				for _, tc := range cases {
					t.Run(a.String()+" "+tc.name, func(t *testing.T) {
						t.Parallel()
						ex, bodies := newRequestBodyExchange(t, "/v2/auth/w/order/submit", `[1678987199,"on-req",null,null,[[1747566431,null,1678987199446,"tBTCUSD",1678987199446,1678987199448,1,1,"EXCHANGE STOP",null,null,null,0,"ACTIVE",null,null,100,0,0,0,null,null,null,0,0,null,null,null,"API>BFX",null,null,null]],null,"SUCCESS","Submitting order."]`)
						s := tc.s
						s.Exchange, s.AssetType, s.Pair = ex.Name, a, testOrderAssetPairs[a]
						resp, err := ex.SubmitOrder(t.Context(), &s)
						if tc.err != nil {
							assert.ErrorIsf(t, err, tc.err, "SubmitOrder should refuse %s over REST", tc.name)
							assert.Nilf(t, resp, "SubmitOrder should return no response for %s over REST", tc.name)
							assert.Emptyf(t, bodies, "SubmitOrder should send nothing for %s over REST", tc.name)
							return
						}
						require.NoErrorf(t, err, "SubmitOrder must place %s over REST", tc.name)
						checkResponse(t, tc.name, &s, resp)
						var sent map[string]any
						require.NoError(t, json.Unmarshal([]byte(requestBody(t, bodies)), &sent), "Decoding the order sent must not error")
						assert.Equalf(t, placed(t, &s), sent, "SubmitOrder should send %s over REST as with no direction", tc.name)
					})
				}
			}
		})
		t.Run("through the websocket", func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				t.Skip("the websocket would reach Bitfinex")
			}
			ex := newRefusingTestExchange(t)
			venue := connectLoggedInTestExchange(t, ex)
			// The cases share the websocket in order, each reading the orders it received before and after its own
			for _, a := range assets {
				for _, tc := range cases {
					t.Run(a.String()+" "+tc.name, func(t *testing.T) {
						before := len(venue.inputs(wsOrderNew))
						s := tc.s
						s.Exchange, s.AssetType, s.Pair = ex.Name, a, testOrderAssetPairs[a]
						resp, err := ex.SubmitOrder(t.Context(), &s)
						inputs := venue.inputs(wsOrderNew)
						if tc.err != nil {
							assert.ErrorIsf(t, err, tc.err, "SubmitOrder should refuse %s through the websocket", tc.name)
							assert.Nilf(t, resp, "SubmitOrder should return no response for %s through the websocket", tc.name)
							assert.Lenf(t, inputs, before, "SubmitOrder should send nothing for %s through the websocket", tc.name)
							return
						}
						require.NoErrorf(t, err, "SubmitOrder must place %s through the websocket", tc.name)
						checkResponse(t, tc.name, &s, resp)
						require.Lenf(t, inputs, before+1, "SubmitOrder must send %s through the websocket once", tc.name)
						var sent map[string]any
						require.NoError(t, json.Unmarshal(inputs[before], &sent), "Decoding the order sent must not error")
						// The websocket client supplies a missing client order ID before sending
						if s.ClientOrderID == "" {
							delete(sent, "cid")
						}
						assert.Equalf(t, placed(t, &s), sent, "SubmitOrder should send %s through the websocket as with no direction", tc.name)
					})
				}
			}
			for _, input := range []string{wsOrderUpdate, wsOrderCancel, wsOrderCancelMulti, wsFundingOfferNew, wsFundingOfferCancel, wsCalc} {
				assert.Emptyf(t, venue.inputs(input), "SubmitOrder should send no %s input through the websocket", input)
			}
		})
	})
	for _, configured := range []bool{true, false} {
		t.Run("another account's order with the websocket connected, that account configured "+strconv.FormatBool(configured), func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				t.Skip("the websocket would reach Bitfinex")
			}
			ex, bodies := newRequestBodyExchange(t, "/v2/auth/w/order/submit", `[1678987199,"on-req",null,null,[[1747566431,null,1678987199446,"tBTCUSD",1678987199446,1678987199448,1,1,"EXCHANGE LIMIT",null,null,null,0,"ACTIVE",null,null,100,0,0,0,null,null,null,0,0,null,null,null,"API>BFX",null,null,null]],null,"SUCCESS","Submitting limit buy order for 1 BTC."]`)
			venue := connectLoggedInTestExchange(t, ex)
			resp, err := ex.SubmitOrder(asAnotherAccount(t, ex, configured), &order.Submit{Exchange: ex.Name, AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100})
			require.NoError(t, err, "SubmitOrder must not error")
			requestBody(t, bodies)
			assert.Equal(t, "1747566431", resp.OrderID, "SubmitOrder should place the order over REST, as the websocket is logged in as another account")
			assert.Empty(t, venue.inputs(wsOrderNew), "SubmitOrder should place no order on the account the websocket is logged in as")
		})
	}
	for name, contextOf := range loggedInAccountContexts {
		t.Run(name+" with the websocket connected", func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				t.Skip("the websocket would reach Bitfinex")
			}
			ex := newTestExchange(t)
			venue := connectLoggedInTestExchange(t, ex)
			_, err := ex.SubmitOrder(contextOf(t, ex), &order.Submit{Exchange: ex.Name, AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100})
			require.NoError(t, err, "SubmitOrder must not error")
			assert.Len(t, venue.inputs(wsOrderNew), 1, "SubmitOrder should place the order through the websocket, which is logged in as the call's account")
		})
	}
	t.Run("an order the websocket places with a reply it cannot read", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the websocket would reach Bitfinex")
		}
		pair, err := currency.NewPairFromString(strings.TrimPrefix(venueUnreadableSymbol, "t"))
		require.NoError(t, err, "NewPairFromString must not error")
		ex := newRefusingTestExchange(t)
		venue := connectLoggedInTestExchange(t, ex)
		_, err = ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, AssetType: asset.Spot, Pair: pair, Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100})
		assert.ErrorIs(t, err, json.ErrTupleElementType, "SubmitOrder should return the websocket's error rather than place the order again over REST")
		assert.Len(t, venue.inputs(wsOrderNew), 1, "SubmitOrder should place the order through the websocket")
	})
	t.Run("a spot or margin order's leverage of 1, which is none", func(t *testing.T) {
		t.Parallel()
		for a, orderType := range map[asset.Item]string{asset.Spot: "EXCHANGE LIMIT", asset.Margin: "LIMIT"} {
			t.Run(a.String(), func(t *testing.T) {
				t.Parallel()
				ex, bodies := newRequestBodyExchange(t, "/v2/auth/w/order/submit", `[1678987199,"on-req",null,null,[[1747566431,null,1678987199446,"tBTCUSD",1678987199446,1678987199448,1,1,"`+orderType+`",null,null,null,0,"ACTIVE",null,null,100,0,0,0,null,null,null,0,0,null,null,null,"API>BFX",null,null,null]],null,"SUCCESS","Submitting limit buy order for 1 BTC."]`)
				resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, AssetType: a, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 1, Price: 100, Leverage: 1})
				require.NoErrorf(t, err, "SubmitOrder must place a %s order with a leverage of 1", a)
				assert.Equalf(t, 1.0, resp.Leverage, "SubmitOrder should report the %s order's leverage of 1", a)
				var sent map[string]any
				require.NoError(t, json.Unmarshal([]byte(requestBody(t, bodies)), &sent), "Decoding the order sent must not error")
				assert.Equalf(t, map[string]any{"type": orderType, "symbol": "tBTCUSD", "amount": "1", "price": "100"}, sent, "SubmitOrder should send the %s order without a leverage", a)
			})
		}
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ex := newWrapperTestExchange(t)
	live := liveOrderCode(t, e, ex)
	s := &order.Submit{Exchange: ex.Name, AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: 0.1, Price: 10000, ClientOrderID: "1678987199446"}
	if live {
		req := liveTestOrderRequest(t)
		s.Amount, s.Price, s.ClientOrderID = req.Amount, req.Price, ""
	}
	resp, err := ex.SubmitOrder(t.Context(), s)
	require.NoError(t, err, "SubmitOrder must not error")
	if live {
		id, err := parseOrderID(resp.OrderID)
		require.NoError(t, err, "SubmitOrder must return the order's ID")
		cancelLiveTestOrderOnCleanup(t, id)
	} else {
		assert.Equal(t, testWrapperOrderID, resp.OrderID, "SubmitOrder should return the order's ID")
	}
	assert.Equal(t, order.Active, resp.Status, "SubmitOrder should return the order's status")
	if live {
		return
	}
	resp, err = ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, AssetType: asset.USDTMarginedFutures, Pair: testDerivativePair, Type: order.Limit, Side: order.Buy, Amount: 0.001, Price: 70000, Leverage: 20})
	require.NoError(t, err, "SubmitOrder must not error for a derivative order")
	assert.Equal(t, testDerivativeOrderID, resp.OrderID, "SubmitOrder should return the derivative order's ID")
	assert.Equal(t, asset.USDTMarginedFutures, resp.AssetType, "SubmitOrder should return the derivative order's asset")
}

func TestSetDefaults(t *testing.T) {
	t.Parallel()
	t.Run("the turns websocket inputs wait for", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		cancelTurn, offerTurn := ex.wsCancelTurn, ex.wsOfferTurn
		require.NotNil(t, cancelTurn, "SetDefaults must make the turn a cancellation waits for")
		require.NotNil(t, offerTurn, "SetDefaults must make the turn a funding offer waits for")
		ex.SetDefaults()
		assert.Equal(t, cancelTurn, ex.wsCancelTurn, "SetDefaults should keep the turn a cancellation can be waiting for")
		assert.Equal(t, offerTurn, ex.wsOfferTurn, "SetDefaults should keep the turn a funding offer can be waiting for")
	})
	t.Run("features, endpoints and pair formats", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		assert.True(t, ex.IsEnabled(), "an exchange should be enabled until its configuration disables it")
		assert.True(t, ex.Verbose, "an exchange should log its requests until its configuration turns that off")
		assert.True(t, ex.API.CredentialsValidator.RequiresKey, "a signed request should need an API key")
		assert.True(t, ex.API.CredentialsValidator.RequiresSecret, "a signed request should need an API secret")
		assert.True(t, ex.SupportsREST(), "REST should be supported")
		assert.True(t, ex.SupportsWebsocket(), "the websocket should be supported")
		assert.True(t, ex.SupportsAutoPairUpdates(), "the pairs should be updated from Bitfinex's lists")
		assert.True(t, ex.GetEnabledFeatures().AutoPairUpdates, "the pairs should be updated until told otherwise")
		assert.True(t, ex.SupportsRESTTickerBatchUpdates(), "tickers should be updated in batches")
		assert.True(t, ex.Features.Supports.RESTCapabilities.GetOrder, "orders that have left the book should be looked up one by one")
		assert.True(t, ex.Features.Supports.ModifyOrderAmountOptional, "a modification should need no amount")
		assert.Equal(t, rateLimits, ex.GetRateLimiterDefinitions(), "the requester should hold Bitfinex's rate limits")
		assert.Equal(t, exchange.AutoWithdrawCryptoWithAPIPermission|exchange.AutoWithdrawFiatWithAPIPermission, ex.GetWithdrawPermissions(), "cryptocurrency and fiat should be withdrawable")
		require.Len(t, ex.Features.Subscriptions, len(defaultSubscriptions), "an exchange must have as many channels as the defaults")
		testsubs.EqualLists(t, defaultSubscriptions.Clone(), ex.Features.Subscriptions)
		assert.NotSame(t, defaultSubscriptions[0], ex.Features.Subscriptions[0], "an exchange should have default channels of its own")
		for _, i := range []kline.Interval{
			kline.OneMin, kline.FiveMin, kline.FifteenMin, kline.ThirtyMin, kline.OneHour, kline.ThreeHour, kline.SixHour, kline.TwelveHour, kline.OneDay,
			kline.OneWeek, kline.TwoWeek, kline.OneMonth,
		} {
			assert.Truef(t, ex.Features.Enabled.Kline.Intervals.ExchangeSupported(i), "%s candles should be supported", i)
		}
		for a, delimiter := range map[asset.Item]string{asset.Spot: "-", asset.Margin: ":", asset.MarginFunding: "-", asset.USDTMarginedFutures: "-", asset.CoinMarginedFutures: "-"} {
			format, err := ex.GetPairFormat(a, false)
			require.NoErrorf(t, err, "GetPairFormat must not error for %s", a)
			assert.Equalf(t, currency.PairFormat{Uppercase: true, Delimiter: delimiter}, format, "%s pairs should be saved in upper case", a)
			format, err = ex.GetPairFormat(a, true)
			require.NoErrorf(t, err, "GetPairFormat must not error for %s requests", a)
			assert.Equalf(t, currency.PairFormat{Uppercase: true}, format, "%s pairs should be requested in upper case", a)
		}
		for u, exp := range map[exchange.URL]string{
			exchange.RestSpot:         "https://api.bitfinex.com",
			exchange.WebsocketSpot:    "wss://api-pub.bitfinex.com/ws/2",
			exchange.WebsocketPrivate: "wss://api.bitfinex.com/ws/2",
		} {
			endpoint, err := ex.API.Endpoints.GetURL(u)
			require.NoErrorf(t, err, "GetURL must not error for %s", u)
			assert.Equalf(t, exp, endpoint, "%s should be Bitfinex's", u)
		}
	})
	t.Run("transfer chains", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		f := ex.Features.Supports.RESTCapabilities
		assert.True(t, f.MultiChainDeposits, "deposits should be supported over each of a currency's methods")
		assert.True(t, f.MultiChainWithdrawals, "withdrawals should be supported over each of a currency's methods")
		assert.True(t, f.MultiChainDepositRequiresChainSet, "a deposit address should need its method, as a currency with several has no default")
	})
	t.Run("derivatives", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		// The cases share ex, so they run in order
		for _, a := range []asset.Item{asset.USDTMarginedFutures, asset.CoinMarginedFutures} {
			t.Run(a.String(), func(t *testing.T) {
				assert.NoErrorf(t, ex.CurrencyPairs.IsAssetEnabled(a), "SetDefaults should enable %s", a)
			})
		}
		f := ex.Features.Supports.FuturesCapabilities
		assert.True(t, f.FundingRates, "funding rates should be supported")
		assert.Equal(t, map[kline.Interval]bool{kline.EightHour: true}, f.SupportedFundingRateFrequencies, "funding should be set every 8 hours")
		assert.Equal(t, map[asset.Item]bool{asset.USDTMarginedFutures: true, asset.CoinMarginedFutures: true}, f.FundingRateBatching, "every pair's funding should come in one request")
		assert.True(t, f.Positions, "positions should be supported")
		assert.True(t, f.Leverage, "leverage should be supported")
		assert.Equal(t, exchange.OpenInterestSupport{Supported: true, SupportsRestBatch: true}, f.OpenInterest, "open interest should come in one request")
	})
}

func TestSetup(t *testing.T) {
	t.Parallel()
	t.Run("a nil configuration", func(t *testing.T) {
		t.Parallel()
		ex, _ := newUnsetExchange(t)
		refusal := (*config.Exchange)(nil).Validate()
		require.Error(t, refusal, "Validate must refuse a nil configuration")
		assert.ErrorIs(t, ex.Setup(nil), refusal, "Setup should return the configuration's refusal")
	})
	t.Run("a disabled exchange", func(t *testing.T) {
		t.Parallel()
		ex, exch := newUnsetExchange(t)
		ex.SetEnabled(true)
		exch.Enabled = false
		exch.ProxyAddress = "://no-scheme"
		require.NoError(t, ex.Setup(exch), "Setup must not apply a disabled exchange's configuration, so one it could not apply must not error")
		assert.False(t, ex.IsEnabled(), "Setup should disable an exchange its configuration disables")
		assert.False(t, ex.Websocket.IsInitialised(), "Setup should not set a disabled exchange's websocket up")
	})
	t.Run("an enabled exchange", func(t *testing.T) {
		t.Parallel()
		ex, exch := newUnsetExchange(t)
		require.NoError(t, ex.Setup(exch), "Setup must not error")
		assert.True(t, ex.IsEnabled(), "Setup should enable an exchange its configuration enables")
		assert.Same(t, exch, ex.Config, "Setup should keep the configuration it loaded")
		urls, err := ex.Websocket.GetConfiguredWebsocketURLs()
		require.NoError(t, err, "GetConfiguredWebsocketURLs must not error")
		assert.ElementsMatch(t, []string{publicWebsocketURL, authenticatedWebsocketURL}, urls, "Setup should set the public and account connections up")
	})
	for _, tc := range []struct {
		name   string
		books  *subscription.Subscription
		margin bool
	}{
		{name: "order books for all assets", books: &subscription.Subscription{Enabled: true, Channel: subscription.OrderbookChannel, Asset: asset.All}, margin: true},
		{name: "order books for spot alone", books: &subscription.Subscription{Enabled: true, Channel: subscription.OrderbookChannel, Asset: asset.Spot}},
		{name: "order books switched off", books: &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.All}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, exch := newUnsetExchange(t)
			exch.Features.Subscriptions = subscription.List{{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.All}, tc.books}
			require.NoError(t, ex.Setup(exch), "Setup must not error")
			for _, a := range ex.GetAssetTypes(false) {
				assert.Equalf(t, a != asset.Margin || tc.margin, ex.IsAssetWebsocketSupported(a), "Setup should leave %s to the websocket, but margin only if it subscribes to margin's order books", a)
			}
			assert.True(t, ex.Websocket.IsInitialised(), "Setup should set the websocket up, with margin's order books or without")
		})
	}
	t.Run("order books for spot alone, without margin", func(t *testing.T) {
		t.Parallel()
		ex, exch := newUnsetExchange(t)
		ex.CurrencyPairs.Delete(asset.Margin)
		exch.Features.Subscriptions = subscription.List{{Enabled: true, Channel: subscription.OrderbookChannel, Asset: asset.Spot}}
		assert.ErrorIs(t, ex.Setup(exch), asset.ErrNotSupported, "Setup should return the error taking margin off the websocket")
	})
	t.Run("a configuration it cannot apply", func(t *testing.T) {
		t.Parallel()
		ex, exch := newUnsetExchange(t)
		exch.ProxyAddress = "://no-scheme"
		assert.ErrorIs(t, ex.Setup(exch), exchange.ErrSettingProxyAddress, "Setup should return the error applying its configuration")
		assert.False(t, ex.Websocket.IsInitialised(), "Setup should not set the websocket up once applying its configuration fails")
	})
	t.Run("a websocket it cannot set up", func(t *testing.T) {
		t.Parallel()
		ex, exch := newUnsetExchange(t)
		require.NoError(t, ex.setupWebsocket(exch), "setupWebsocket must not error")
		assert.ErrorContains(t, ex.Setup(exch), "already initialised", "Setup should return the error setting its websocket up")
	})
}

func TestCoversMarginBooks(t *testing.T) {
	t.Parallel()
	margins := &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Margin}
	refused := &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.All, Params: map[string]any{"subId": "1"}}
	for name, tc := range map[string]struct {
		subs subscription.List
		exp  bool
	}{
		"the default subscriptions":  {subs: defaultSubscriptions, exp: true},
		"margin's order books":       {subs: subscription.List{margins}, exp: true},
		"no subscriptions":           {},
		"margin's tickers":           {subs: subscription.List{{Channel: subscription.TickerChannel, Asset: asset.Margin}}},
		"spot's order books":         {subs: subscription.List{{Channel: subscription.OrderbookChannel, Asset: asset.Spot}}},
		"order books of pairs named": {subs: subscription.List{{Channel: subscription.OrderbookChannel, Asset: asset.All, Pairs: currency.Pairs{currency.NewBTCUSD()}}}},
		"margin's of pairs named":    {subs: subscription.List{{Channel: subscription.OrderbookChannel, Asset: asset.Margin, Pairs: currency.Pairs{currency.NewBTCUSD()}}}},
		"authenticated order books":  {subs: subscription.List{{Channel: subscription.OrderbookChannel, Asset: asset.All, Authenticated: true}}},
		"margin's authenticated":     {subs: subscription.List{{Channel: subscription.OrderbookChannel, Asset: asset.Margin, Authenticated: true}}},
		"order books GCT refuses":    {subs: subscription.List{refused}},
		"margin's after refused":     {subs: subscription.List{refused, margins}, exp: true},
		"margin's before refused":    {subs: subscription.List{margins, refused}, exp: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, coversMarginBooks(tc.subs), "coversMarginBooks should want a public order book subscription for all margin's pairs")
		})
	}
}

func TestModifyOrder(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	t.Run("sends once", func(t *testing.T) {
		t.Parallel()
		o := testOrderRecord{id: 21, symbol: "tBTCUSD", orderType: "LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 100}
		for _, tc := range []struct {
			name   string
			status int
			reply  string
			price  float64
			err    error
		}{
			{name: "a rate limit refusal", status: http.StatusTooManyRequests, reply: `{"message":"ratelimit"}`, err: request.ErrAuthRequestFailed},
			{name: "a rate limit refusal of a price alone", status: http.StatusTooManyRequests, reply: `{"message":"ratelimit"}`, price: 101, err: request.ErrAuthRequestFailed},
			{name: "a refused update", status: http.StatusOK, reply: `[1678988263842,"ou-req",null,null,[21],null,"ERROR","Update refused"]`, err: errNotificationFailed},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var updates atomic.Int64
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/v2/auth/r/orders" {
						_, err := w.Write([]byte(`[` + o.String() + `]`))
						assert.NoError(t, err, "Writing the response should not error")
						return
					}
					assert.Equal(t, "/v2/auth/w/order/update", r.URL.Path, "the test server should receive only the order's lookup and its update")
					// Only the first update is refused, so a repeat of it would succeed
					if updates.Add(1) > 1 {
						_, err := w.Write([]byte(`[1678988263842,"ou-req",null,null,[21],null,"SUCCESS","Submitting update"]`))
						assert.NoError(t, err, "Writing the response should not error")
						return
					}
					w.WriteHeader(tc.status)
					_, err := w.Write([]byte(tc.reply))
					assert.NoError(t, err, "Writing the response should not error")
				}))
				m := &order.Modify{OrderID: "21", AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Side: order.Buy, Price: tc.price}
				if tc.price == 0 {
					m.Amount = 2
				}
				_, err := ex.ModifyOrder(t.Context(), m)
				assert.ErrorIsf(t, err, tc.err, "ModifyOrder should return %s", tc.name)
				assert.Equalf(t, int64(1), updates.Load(), "ModifyOrder should send an update once for %s, as a repeat of an amount would put back a fill made since", tc.name)
			})
		}
	})

	// Beside the scenario above, as when it was a test of its own
	t.Run("modifications", func(t *testing.T) {
		t.Parallel()
		_, err := e.ModifyOrder(t.Context(), nil)
		require.ErrorIs(t, err, order.ErrModifyOrderIsNil, "ModifyOrder must reject a nil modification")
		_, err = e.ModifyOrder(t.Context(), &order.Modify{OrderID: "x", AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Amount: 1})
		require.ErrorIs(t, err, errOrderIDRequired, "ModifyOrder must need a numeric order ID")
		t.Run("a client order ID alone", func(t *testing.T) {
			t.Parallel()
			_, err := e.ModifyOrder(t.Context(), &order.Modify{ClientOrderID: testWrapperOrderID, AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Amount: 1})
			assert.ErrorIs(t, err, order.ErrOrderIDNotSet, "ModifyOrder should not take a client order ID as an order ID")
		})
		_, err = e.ModifyOrder(t.Context(), &order.Modify{OrderID: testWrapperOrderID, AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Amount: 1})
		require.ErrorIs(t, err, order.ErrSideIsInvalid, "ModifyOrder must need the side of an order whose amount it changes")

		t.Run("amount signed by side", func(t *testing.T) {
			t.Parallel()
			const buys, sells = order.Buy | order.Bid | order.Long, order.Sell | order.Ask | order.Short
			for _, tc := range []struct {
				name string
				o    testOrderRecord // A buy, as a sell's amounts are negative
				m    order.Modify
				exp  map[string]any // A buy's update
			}{
				{name: "a limit's price", o: testOrderRecord{symbol: "tBTCUSD", orderType: "EXCHANGE LIMIT", status: "ACTIVE", amount: 0.4}, m: order.Modify{AssetType: asset.Spot, Price: 25000}, exp: map[string]any{"id": 1.0, "price": "25000"}},
				{name: "a limit's lower amount and price", o: testOrderRecord{symbol: "tBTCUSD", orderType: "EXCHANGE LIMIT", status: "ACTIVE", amount: 0.4}, m: order.Modify{AssetType: asset.Spot, Amount: 0.25, Price: 25000}, exp: map[string]any{"id": 1.0, "amount": "0.25", "price": "25000"}},
				{name: "a limit's amount of 16 digits", o: testOrderRecord{symbol: "tBTCUSD", orderType: "EXCHANGE LIMIT", status: "ACTIVE", amount: 0.4}, m: order.Modify{AssetType: asset.Spot, Amount: 35000000.00000019}, exp: map[string]any{"id": 1.0, "amount": "35000000.00000019"}},
				{name: "a margin limit's price with its amount repeated", o: testOrderRecord{symbol: "tBTCUSD", orderType: "LIMIT", status: "ACTIVE", amount: 0.4}, m: order.Modify{AssetType: asset.Margin, Type: order.Limit, Amount: 0.4, Price: 25000}, exp: map[string]any{"id": 1.0, "price": "25000"}},
				{name: "a stop's higher amount and trigger price", o: testOrderRecord{symbol: "tBTCUSD", orderType: "EXCHANGE STOP", status: "ACTIVE", amount: 0.4}, m: order.Modify{AssetType: asset.Spot, Type: order.Stop, Amount: 0.5, TriggerPrice: 25000}, exp: map[string]any{"id": 1.0, "amount": "0.5", "price": "25000"}},
				{name: "a stop limit's lower amount", o: testOrderRecord{symbol: "tBTCUSD", orderType: "EXCHANGE STOP LIMIT", status: "ACTIVE", amount: 0.4, auxiliaryLimit: 24100}, m: order.Modify{AssetType: asset.Spot, Type: order.StopLimit, Amount: 0.25}, exp: map[string]any{"id": 1.0, "amount": "0.25"}},
				{name: "a spot trailing stop's higher amount, given as a derivative's", o: testOrderRecord{symbol: "tBTCUSD", orderType: "EXCHANGE TRAILING STOP", status: "ACTIVE", amount: 0.4}, m: order.Modify{AssetType: asset.USDTMarginedFutures, Type: order.TrailingStop, Amount: 1.5}, exp: map[string]any{"id": 1.0, "amount": "1.5"}},
				{name: "a partly filled derivative limit's lower amount", o: testOrderRecord{symbol: "tBTCF0:USTF0", orderType: "LIMIT", status: "PARTIALLY FILLED @ 24000.0(0.1)", amount: 0.3, meta: `{"$F33":10}`}, m: order.Modify{AssetType: asset.USDTMarginedFutures, Type: order.Limit, Amount: 0.25}, exp: map[string]any{"id": 1.0, "amount": "0.15", "lev": 10.0}},
				{name: "a partly filled coin margined limit's amount lowered to what remained", o: testOrderRecord{symbol: "tETHF0:BTCF0", orderType: "LIMIT", status: "PARTIALLY FILLED @ 0.03(0.1)", amount: 0.3, price: 0.03, meta: `{"$F33":10}`}, m: order.Modify{AssetType: asset.CoinMarginedFutures, Type: order.AnyType, Amount: 0.3}, exp: map[string]any{"id": 1.0, "amount": "0.2", "lev": 10.0}},
				{name: "a derivative limit's higher amount and price, with flags, a client ID and a time in force", o: testOrderRecord{symbol: "tBTCF0:USTF0", orderType: "LIMIT", status: "ACTIVE", amount: 0.4, flags: OrderFlagReduceOnly | OrderFlagPostOnly, meta: `{"$F33":1}`}, m: order.Modify{Exchange: "Bitfinex", ClientOrderID: "493", AssetType: asset.USDTMarginedFutures, Type: order.Limit, TimeInForce: order.PostOnly, Amount: 1, Price: 25000}, exp: map[string]any{"id": 1.0, "amount": "1", "price": "25000", "lev": 1.0}},
			} {
				for own, names := range map[order.Side]order.Side{order.Buy: buys, order.Sell: sells} {
					t.Run(tc.name+" on a "+own.String(), func(t *testing.T) {
						t.Parallel()
						o, exp := tc.o, maps.Clone(tc.exp)
						o.id, o.original, o.price = 1, 0.4, cmp.Or(o.price, 24000)
						if own == order.Sell {
							o.amount, o.original, o.status = -o.amount, -o.original, strings.Replace(o.status, "(", "(-", 1)
							if amount, ok := exp["amount"].(string); ok {
								exp["amount"] = "-" + amount
							}
						}
						ex, updates := newOrderUpdateTestExchange(t, o)
						// Sides are flags, so these are every set of the six names for a side, order.AnySide and no side
						for side := range order.ClosePosition {
							if side != order.AnySide && side&^(buys|sells) != 0 {
								continue
							}
							m := tc.m
							m.OrderID, m.Pair, m.Side = "1", testOrderAssetPairs[tc.m.AssetType], side
							before := len(updates())
							resp, err := ex.ModifyOrder(t.Context(), &m)
							sent := updates()[before:]
							if m.Amount != 0 && (side == order.UnknownSide || side&^names != 0) {
								assert.ErrorIsf(t, err, order.ErrSideIsInvalid, "ModifyOrder should refuse an amount for a %s given side flags %d", own, side)
								assert.Emptyf(t, sent, "ModifyOrder should send no update for a %s given an amount and side flags %d", own, side)
								continue
							}
							require.NoErrorf(t, err, "ModifyOrder must not error for a %s given side flags %d", own, side)
							assert.Equalf(t, []map[string]any{exp}, sent, "ModifyOrder should send a %s's update once given side flags %d, any amount signed by its side", own, side)
							assert.Equalf(t, "1", resp.OrderID, "ModifyOrder should return the %s modified given side flags %d", own, side)
							assert.Equalf(t, own, resp.Side, "ModifyOrder should report the side of the %s modified given side flags %d", own, side)
						}
					})
				}
			}
		})

		t.Run("prices by type", func(t *testing.T) {
			t.Parallel()
			ex, updates := newOrderUpdateTestExchange(t,
				testOrderRecord{id: 2, symbol: "tBTCUSD", orderType: "EXCHANGE STOP LIMIT", status: "ACTIVE", amount: -1, original: -1, price: 90, auxiliaryLimit: 89},
				testOrderRecord{id: 3, symbol: "tBTCUSD", orderType: "EXCHANGE STOP", status: "ACTIVE", amount: -1, original: -1, price: 90},
				testOrderRecord{id: 4, symbol: "tBTCUSD", orderType: "LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 100},
				testOrderRecord{id: 5, symbol: "tBTCF0:USTF0", orderType: "STOP LIMIT", status: "ACTIVE", amount: 0.1, original: 0.1, price: 70000, auxiliaryLimit: 70500, meta: `{"$F33":10}`},
				testOrderRecord{id: 6, symbol: "tBTCUSD", orderType: "EXCHANGE TRAILING STOP", status: "ACTIVE", amount: -1, original: -1, price: 95},
				testOrderRecord{id: 7, symbol: "tBTCF0:USTF0", orderType: "LIMIT", status: "ACTIVE", amount: 0.1, original: 0.1, price: 70000, meta: `{"$F33":1}`},
			)
			orderTypes := map[string]order.Type{"2": order.StopLimit, "3": order.Stop, "4": order.Limit, "5": order.StopLimit, "6": order.TrailingStop, "7": order.Limit}
			// The cases share ex in order, each checking the last update it recorded, and the refusal after them counts them
			for _, tc := range []struct {
				name  string
				m     order.Modify
				exp   map[string]any
				price float64
			}{
				{
					// The order manager fills a modification's price from the stored order, whose price is a stop limit's limit
					name:  "a stop limit's amount alone",
					m:     order.Modify{OrderID: "2", Side: order.Sell, Amount: 2, Price: 89},
					exp:   map[string]any{"id": 2.0, "amount": "-2", "price_aux_limit": "89"},
					price: 89,
				},
				{
					name:  "a stop limit's trigger price",
					m:     order.Modify{OrderID: "2", Side: order.Sell, Amount: 2, Price: 89, TriggerPrice: 92},
					exp:   map[string]any{"id": 2.0, "amount": "-2", "price": "92", "price_aux_limit": "89"},
					price: 89,
				},
				{
					name:  "a stop limit's prices, given any type",
					m:     order.Modify{OrderID: "2", Side: order.Sell, Type: order.AnyType, Price: 88, TriggerPrice: 91},
					exp:   map[string]any{"id": 2.0, "price": "91", "price_aux_limit": "88"},
					price: 88,
				},
				{
					name:  "a stop limit's prices, given its own type and no side",
					m:     order.Modify{OrderID: "2", Type: order.StopLimit, Price: 87, TriggerPrice: 90},
					exp:   map[string]any{"id": 2.0, "price": "90", "price_aux_limit": "87"},
					price: 87,
				},
				{name: "a stop's trigger price", m: order.Modify{OrderID: "3", Side: order.Sell, Amount: 1, TriggerPrice: 92}, exp: map[string]any{"id": 3.0, "price": "92"}},
				{name: "a stop's price, which it has none of, with its trigger price", m: order.Modify{OrderID: "3", Side: order.Sell, Price: 91, TriggerPrice: 93}, exp: map[string]any{"id": 3.0, "price": "93"}},
				{name: "a stop's price, which it has none of, with its trigger price and amount", m: order.Modify{OrderID: "3", Side: order.Sell, Amount: 2, Price: 91, TriggerPrice: 93}, exp: map[string]any{"id": 3.0, "amount": "-2", "price": "93"}},
				{
					name:  "a derivative stop limit, modified as another asset, at its own leverage",
					m:     order.Modify{OrderID: "5", Side: order.Buy, Price: 71000, TriggerPrice: 72000},
					exp:   map[string]any{"id": 5.0, "price": "72000", "price_aux_limit": "71000", "lev": 10.0},
					price: 71000,
				},
				{
					name:  "a derivative limit at a leverage of 1",
					m:     order.Modify{OrderID: "7", Side: order.Buy, Price: 70500},
					exp:   map[string]any{"id": 7.0, "price": "70500", "lev": 1.0},
					price: 70500,
				},
				{name: "a derivative limit's amount alone at a leverage of 1", m: order.Modify{OrderID: "7", Side: order.Buy, Amount: 0.2}, exp: map[string]any{"id": 7.0, "amount": "0.2", "lev": 1.0}},
				{name: "a trailing stop's amount", m: order.Modify{OrderID: "6", Side: order.Sell, Amount: 1}, exp: map[string]any{"id": 6.0}},
				{name: "a trailing stop's new amount", m: order.Modify{OrderID: "6", Side: order.Sell, Amount: 2}, exp: map[string]any{"id": 6.0, "amount": "-2"}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					before := len(updates())
					tc.m.AssetType, tc.m.Pair = asset.Spot, currency.NewBTCUSD()
					resp, err := ex.ModifyOrder(t.Context(), &tc.m)
					require.NoErrorf(t, err, "ModifyOrder must not error for %s", tc.name)
					sent := updates()
					require.Lenf(t, sent, before+1, "ModifyOrder must send %s once", tc.name)
					assert.Equalf(t, tc.exp, sent[before], "ModifyOrder should send %s as Bitfinex takes it for the order's type", tc.name)
					assert.Equalf(t, tc.price, resp.Price, "ModifyOrder should report the price it sent for %s, and none for a stop", tc.name)
					assert.Equalf(t, tc.m.TriggerPrice, resp.TriggerPrice, "ModifyOrder should report the trigger price it sent for %s", tc.name)
					assert.Equalf(t, orderTypes[tc.m.OrderID], resp.Type, "ModifyOrder should report the order's own type for %s", tc.name)
					assert.Equalf(t, tc.m.OrderID, resp.OrderID, "ModifyOrder should return the order modified for %s", tc.name)
				})
			}
			sent := len(updates())
			_, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "4", AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Side: order.Buy, TriggerPrice: 92})
			assert.ErrorIs(t, err, errTriggerPriceUnsupported, "ModifyOrder should refuse a trigger price for a limit order, rather than report one it never sent")
			assert.Len(t, updates(), sent, "ModifyOrder should send nothing for a modification it refuses")
		})

		t.Run("what remains of a partly filled order", func(t *testing.T) {
			t.Parallel()
			ex, updates := newOrderUpdateTestExchange(t,
				testOrderRecord{id: 7, symbol: "tBTCUSD", orderType: "LIMIT", status: "PARTIALLY FILLED @ 100.0(0.4)", amount: 0.6, original: 1, price: 100},
				testOrderRecord{id: 14, symbol: "tBTCUSD", orderType: "LIMIT", status: "PARTIALLY FILLED @ 100.0(-0.4)", amount: -0.6, original: -1, price: 100},
				testOrderRecord{id: 20, symbol: "tBTCUSD", orderType: "LIMIT", status: "ACTIVE", amount: 10000000.12345678, original: 10000000.12345678, price: 100},
				testOrderRecord{id: 22, symbol: "tBTCUSD", orderType: "LIMIT", status: "PARTIALLY FILLED @ 100.0(0.2), PARTIALLY FILLED @ 100.0(0.3)", amount: 0.3, original: 1, price: 100},
			)
			// A caller can give the order's whole amount with a price change
			resp, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "7", AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Side: order.Buy, Amount: 1, Price: 101})
			require.NoError(t, err, "ModifyOrder must not error for a price change")
			require.Len(t, updates(), 1, "ModifyOrder must send the price change")
			assert.Equal(t, map[string]any{"id": 7.0, "price": "101"}, updates()[0], "ModifyOrder should send no amount for a partly filled order whose whole amount is unchanged, leaving what remains to Bitfinex")
			assert.Zero(t, resp.RemainingAmount, "ModifyOrder should report no remainder for a price change, as the one it looked up can be older than a fill the order store holds")
			assert.Equal(t, 1.0, resp.Amount, "ModifyOrder should report the order's whole amount")
			assert.Equal(t, "7", resp.OrderID, "ModifyOrder should return the order whose price it changed")

			resp, err = ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "7", AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Side: order.Buy, Amount: 0.5})
			require.NoError(t, err, "ModifyOrder must not error for an amount change")
			require.Len(t, updates(), 2, "ModifyOrder must send the amount change")
			assert.Equal(t, map[string]any{"id": 7.0, "amount": "0.1"}, updates()[1], "ModifyOrder should send what remains of the new amount, worked out without rounding error")
			assert.Equal(t, 0.1, resp.RemainingAmount, "ModifyOrder should report what remains of the amount it sends")
			assert.Equal(t, "7", resp.OrderID, "ModifyOrder should return the order whose amount it changed")

			_, err = ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "7", AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Side: order.Buy, Amount: 0.4})
			assert.ErrorIs(t, err, errInvalidAmount, "ModifyOrder should refuse an amount no more than the order has executed")
			assert.Len(t, updates(), 2, "ModifyOrder should send nothing for an amount it refuses")

			resp, err = ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "7", AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Side: order.Buy, Amount: 0.99999999})
			require.NoError(t, err, "ModifyOrder must not error for an amount change of the smallest step")
			require.Len(t, updates(), 3, "ModifyOrder must send an amount change of the smallest step")
			assert.Equal(t, map[string]any{"id": 7.0, "amount": "0.59999999"}, updates()[2], "ModifyOrder should send an amount the smallest step from what remains")
			assert.Equal(t, "7", resp.OrderID, "ModifyOrder should return the order whose amount it changed by the smallest step")

			resp, err = ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "14", AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Side: order.Sell, Amount: 1, Price: 99})
			require.NoError(t, err, "ModifyOrder must not error for a sell's price change")
			require.Len(t, updates(), 4, "ModifyOrder must send the sell's price change")
			assert.Equal(t, map[string]any{"id": 14.0, "price": "99"}, updates()[3], "ModifyOrder should send no amount for a partly filled sell whose whole amount is unchanged")
			assert.Equal(t, "14", resp.OrderID, "ModifyOrder should return the sell whose price it changed")

			resp, err = ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "20", AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Side: order.Buy, Amount: 10000000.12345679})
			require.NoError(t, err, "ModifyOrder must not error for a change of a large amount by its smallest step")
			require.Len(t, updates(), 5, "ModifyOrder must send a change of a large amount by its smallest step")
			assert.Equal(t, map[string]any{"id": 20.0, "amount": "10000000.12345679"}, updates()[4], "ModifyOrder should send a large amount changed by its smallest step")
			assert.Equal(t, "20", resp.OrderID, "ModifyOrder should return the order whose large amount it changed")

			resp, err = ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "14", AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Side: order.Sell, Amount: 0.5})
			require.NoError(t, err, "ModifyOrder must not error for a sell's amount change")
			require.Len(t, updates(), 6, "ModifyOrder must send the sell's amount change")
			assert.Equal(t, map[string]any{"id": 14.0, "amount": "-0.1"}, updates()[5], "ModifyOrder should send what remains of a sell as negative")
			assert.Equal(t, 0.1, resp.RemainingAmount, "ModifyOrder should report what remains of a sell as positive")
			assert.Equal(t, "14", resp.OrderID, "ModifyOrder should return the sell whose amount it changed")

			// A new whole amount can equal what remains of the old one
			resp, err = ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "7", AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Side: order.Buy, Amount: 0.6})
			require.NoError(t, err, "ModifyOrder must not error for a new amount equal to what remains")
			require.Len(t, updates(), 7, "ModifyOrder must send a new amount equal to what remains")
			assert.Equal(t, map[string]any{"id": 7.0, "amount": "0.2"}, updates()[6], "ModifyOrder should send what remains of a new amount equal to what remains")
			assert.Equal(t, 0.2, resp.RemainingAmount, "ModifyOrder should report what remains of a new amount equal to what remains")
			assert.Equal(t, "7", resp.OrderID, "ModifyOrder should return the order given a new amount equal to what remains")

			// Bitfinex keeps an order's original amount from before any update, so its original amount less what remains, 0.7, is more than it executed.
			// The cases share ex in order, each checking the update it sent
			for _, tc := range []struct {
				name              string
				amount, remaining float64
				sent              string
			}{
				{name: "a new amount for an order updated before", amount: 1.2, remaining: 0.7, sent: "0.7"},
				{name: "its original amount for an order updated before", amount: 1, remaining: 0.5, sent: "0.5"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					before := len(updates())
					resp, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "22", AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Side: order.Buy, Amount: tc.amount})
					require.NoError(t, err, "ModifyOrder must not error")
					require.Len(t, updates(), before+1, "ModifyOrder must send the change")
					assert.Equal(t, map[string]any{"id": 22.0, "amount": tc.sent}, updates()[before], "ModifyOrder should send the new amount less the fills the order's status lists")
					assert.Equal(t, tc.remaining, resp.RemainingAmount, "ModifyOrder should report the new amount less the fills the order's status lists")
					assert.Equal(t, "22", resp.OrderID, "ModifyOrder should return the order modified")
				})
			}
		})

		t.Run("an order whose status was cut short", func(t *testing.T) {
			t.Parallel()
			read := time.Now().Add(-time.Hour)
			// trades returns an order's trades of these amounts, newest first, the oldest made as the order was placed
			trades := func(o *testOrderRecord, amounts ...string) []string {
				records := make([]string, len(amounts))
				for i, amount := range amounts {
					at := timeParam(read.Add(-time.Minute))
					if i == len(amounts)-1 {
						at = o.createdAt
					}
					records[i] = o.trade(strconv.Itoa(len(amounts)-i), at, amount)
				}
				return records
			}
			// The order, placed for 1 and lowered to 0.8, executed 0.5, of which its cut status lists 0.4, so its original
			// amount less what remains, 0.7, is more than it executed. A list of orders reports it as 1
			o := testOrderRecord{
				id: 18, symbol: "tBTCUSD", orderType: "LIMIT", status: "... 100.0(0.1), PARTIALLY FILLED @ 100.0(0.2), PARTIALLY FILLED @ 100.0(0.2)",
				amount: 0.3, original: 1, price: 100, createdAt: timeParam(read.Add(-time.Hour)), updatedAt: timeParam(read),
			}
			filled := trades(&o, "0.2", "0.2", "0.1")
			own := testRecords(filled...)
			// The nearly filled order, placed for 1 and lowered to 0.8 too, executed 0.6, of which its status lists 0.4. A list of
			// orders reports it as 1 with 0.8 executed
			nearly := o
			nearly.status, nearly.amount = "... 100.0(0.2), PARTIALLY FILLED @ 100.0(0.2), PARTIALLY FILLED @ 100.0(0.2)", 0.2
			// The account's trades hold another order's too
			other := testOrderRecord{id: 99, symbol: "tBTCUSD", orderType: "LIMIT"}
			account := testRecords(append([]string{other.trade("4", o.updatedAt, "5")}, filled...)...)
			busy := make([]string, 0, tradesPageLimit-1)
			for id := tradesPageLimit - 1; id > len(filled); id-- {
				busy = append(busy, other.trade(strconv.Itoa(id), o.updatedAt, "5"))
			}
			busy = append(busy, filled...)
			// The old order, placed for 1 and raised to 1.2, executed 0.5, of which its status lists 0.2. Its own trades no longer
			// reach the first 0.1. A list of orders reports it as 1, and GetOrderInfo as 1.1, or 1 when its own trades come back empty
			old := o
			old.status, old.amount, old.createdAt = "... 100.0(0.2), PARTIALLY FILLED @ 100.0(0.2)", 0.7, timeParam(read.Add(-12*24*time.Hour))
			oldFilled := trades(&old, "0.2", "0.2", "0.1")
			oldSell := old
			oldSell.status, oldSell.amount, oldSell.original = "... 100.0(-0.2), PARTIALLY FILLED @ 100.0(-0.2)", -0.7, -1
			oldSold := trades(&oldSell, "-0.2", "-0.2", "-0.1")
			// The old ETHUSD order is modified with BTCUSD given as its pair
			oldETH := old
			oldETH.symbol = "tETHUSD"
			oldETHFilled := trades(&oldETH, "0.2", "0.2", "0.1")
			// The raised order, placed for 1, has as much left to fill, and its status lists none of the 0.5 it executed in full
			raised := o
			raised.status, raised.amount = "... 100.0(0.2)", 1
			// The large order's whole amount, and what it executed, have more digits than a float holds
			large := o
			large.status, large.amount, large.original = "... 100.0(100000000), PARTIALLY FILLED @ 100.0(0.20000001)", 0.12345678, 100000001
			largeOwn := testRecords(trades(&large, "0.20000001", "100000000")...)
			// The large sell has so much left to fill that a whole amount can differ from its own and leave it the same
			largeSell := o
			largeSell.status, largeSell.amount, largeSell.original = "... 100.0(-0.00000001), PARTIALLY FILLED @ 100.0(-0.00000005)", -33554432.00000005, -33554434
			// The precise order, placed for 1 and raised, has amounts that fill a float
			precise := o
			precise.id, precise.status, precise.amount = 19, "... 100.0(0.2692516051954019), PARTIALLY FILLED @ 100.0(0.7)", 0.949681784542512
			const refused = `["error",10020,"symbol: invalid"]`
			for _, tc := range []struct {
				name string
				o    testOrderRecord
				// own are the order's trades and account the account's on its pair
				own, account string
				side         order.Side
				amount       float64
				amountOnly   bool
				// sent is the amount an update asks for, if any
				sent float64
				// reads counts those of the order's trades and of the account's
				reads [2]int
				// refusal is what the error says when no update is sent, and status the one Bitfinex refuses the trades with, if it does
				refusal string
				status  int
			}{
				{name: "no amount, as the order manager sends a price change", o: o, own: own},
				{name: "the whole amount the order is reported with", o: o, own: own, amount: 1},
				{name: "the whole amount the order is reported with, carried as a float", o: o, own: own, amount: math.Nextafter(1, 2)},
				{name: "the whole amount the order has, by its trades", o: o, own: own, amount: 0.8, reads: [2]int{1, 0}},
				{name: "a new whole amount, less what its trades executed", o: o, own: own, amount: 1.2, sent: 0.7, reads: [2]int{1, 0}},
				{name: "a new whole amount alone", o: o, own: own, amount: 1.2, amountOnly: true, sent: 0.7, reads: [2]int{1, 0}},
				{name: "a new whole amount below what the order is reported to have executed", o: o, own: own, amount: 0.6, sent: 0.1, reads: [2]int{1, 0}},
				{name: "the whole amount a nearly filled order has, as much as it's reported to have executed", o: nearly, own: testRecords(trades(&nearly, "0.2", "0.2", "0.2")...), amount: 0.8, reads: [2]int{1, 0}},
				{name: "the whole amount the order has, its own trades empty", o: o, own: `[]`, account: account, amount: 0.8, reads: [2]int{1, 1}},
				{name: "a new whole amount, its own trades empty", o: o, own: `[]`, account: account, amount: 1.2, sent: 0.7, reads: [2]int{1, 1}},
				{name: "a new whole amount, its own trades empty and the account's one short of a page", o: o, own: `[]`, account: testRecords(busy...), amount: 1.2, sent: 0.7, reads: [2]int{1, 1}},
				{name: "the whole amount an old order has", o: old, own: testRecords(oldFilled[:2]...), account: testRecords(oldFilled...), amount: 1.2, reads: [2]int{1, 1}},
				{name: "the whole amount GetOrderInfo reports an old order with, carried as a float", o: old, own: testRecords(oldFilled[:2]...), amount: math.Nextafter(1.1, 2), reads: [2]int{1, 0}},
				{name: "a new whole amount for an old order", o: old, own: testRecords(oldFilled[:2]...), account: testRecords(oldFilled...), amount: 1.5, sent: 1, reads: [2]int{1, 1}},
				{name: "a new whole amount for an old order on another pair than the one given", o: oldETH, own: testRecords(oldETHFilled[:2]...), account: testRecords(oldETHFilled...), amount: 1.5, sent: 1, reads: [2]int{1, 1}},
				{name: "a new whole amount equal to what remains of an old order, its own trades empty", o: old, own: `[]`, account: testRecords(oldFilled...), amount: 0.7, sent: 0.2, reads: [2]int{1, 1}},
				{name: "the whole amount GetOrderInfo reports an old sell with", o: oldSell, own: testRecords(oldSold[:2]...), side: order.Sell, amount: 1.1, reads: [2]int{1, 0}},
				{name: "a new whole amount for an old sell", o: oldSell, own: testRecords(oldSold[:2]...), account: testRecords(oldSold...), side: order.Sell, amount: 1.5, sent: -1, reads: [2]int{1, 1}},
				{name: "a new whole amount for a raised order, its own trades empty", o: raised, own: `[]`, account: account, amount: 2, sent: 1.5, reads: [2]int{1, 1}},
				{name: "the whole amount GetOrderInfo reports a large order with", o: large, own: largeOwn, amount: 100000000.32345679, reads: [2]int{1, 0}},
				{name: "the whole amount a large order has, its own trades empty", o: large, own: `[]`, account: largeOwn, amount: 100000000.32345679, reads: [2]int{1, 1}},
				{name: "a new whole amount for a large order", o: large, own: largeOwn, amount: 100000200, sent: 199.79999999, reads: [2]int{1, 0}},
				{name: "a new whole amount that leaves a large sell the same to fill", o: largeSell, own: testRecords(trades(&largeSell, "-0.00000005", "-0.00000001", "-1")...), side: order.Sell, amount: 33554433.000000104, reads: [2]int{1, 0}},
				{name: "the whole amount GetOrderInfo reports a precise order with, rounded to a float", o: precise, own: testRecords(trades(&precise, "0.7", "0.2692516051954019")...), amount: 1.918933389737914, reads: [2]int{1, 0}},
				{name: "a new whole amount, its own trades refused", o: o, own: refused, account: account, amount: 1.2, amountOnly: true, reads: [2]int{1, 0}, refusal: "10020 symbol: invalid", status: http.StatusOK},
				{name: "a new whole amount, its own trades refused with a failing status", o: o, own: refused, account: account, amount: 1.2, reads: [2]int{1, 0}, refusal: "10020 symbol: invalid", status: http.StatusInternalServerError},
				{name: "a new whole amount, its own trades empty and the account's refused", o: o, own: `[]`, account: refused, amount: 1.2, reads: [2]int{1, 1}, refusal: "10020 symbol: invalid", status: http.StatusOK},
				{name: "a new whole amount, its own trades empty and the account's refused with a failing status", o: o, own: `[]`, account: refused, amount: 1.2, amountOnly: true, reads: [2]int{1, 1}, refusal: "10020 symbol: invalid", status: http.StatusInternalServerError},
				{name: "a new whole amount, its own trades and the account's empty", o: o, own: `[]`, account: `[]`, amount: 1.2, amountOnly: true, reads: [2]int{1, 1}, refusal: "order 18"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					id := strconv.FormatUint(tc.o.id, 10)
					var mu sync.Mutex
					var updates []map[string]any
					var reads [2]int
					ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						mu.Lock()
						defer mu.Unlock()
						body := testRecords(tc.o.String())
						switch r.URL.Path {
						case "/v2/auth/r/orders":
						case "/v2/auth/r/order/" + tc.o.symbol + ":" + id + "/trades":
							reads[0]++
							body = tc.own
						case "/v2/auth/r/trades/" + tc.o.symbol + "/hist":
							reads[1]++
							body = tc.account
						case "/v2/auth/w/order/update":
							var req map[string]any
							assert.NoError(t, json.NewDecoder(r.Body).Decode(&req), "Decoding the update should not error")
							updates = append(updates, req)
							body = `[` + timeParam(time.Now()) + `,"ou-req",null,null,` + tc.o.String() + `,null,"SUCCESS","Submitting update"]`
						default:
							http.Error(w, "unexpected path", http.StatusNotFound)
							assert.Failf(t, "the test server should receive only the requests expected", "%s %s", r.Method, r.URL.Path)
							return
						}
						if body == refused {
							w.WriteHeader(tc.status)
						}
						_, err := w.Write([]byte(body))
						assert.NoError(t, err, "Writing the response should not error")
					}))
					m := &order.Modify{OrderID: id, AssetType: asset.Margin, Pair: currency.NewBTCUSD(), Side: cmp.Or(tc.side, order.Buy), Amount: tc.amount}
					exp := map[string]any{"id": float64(tc.o.id)}
					if !tc.amountOnly {
						m.Price, exp["price"] = 101, "101"
					}
					if tc.sent != 0 {
						exp["amount"] = strconv.FormatFloat(tc.sent, 'f', -1, 64)
					}
					stored, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Margin, Side: order.AnySide, Type: order.AnyType})
					require.NoError(t, err, "GetActiveOrders must not error")
					require.Len(t, stored, 1, "GetActiveOrders must return the order")
					resp, err := ex.ModifyOrder(t.Context(), m)
					mu.Lock()
					defer mu.Unlock()
					assert.Equal(t, tc.reads, reads, "ModifyOrder should read the order's trades, and the account's, only for an amount that needs them")
					if tc.refusal != "" {
						if tc.status == 0 {
							assert.ErrorIs(t, err, errOrderExecutedUnknown, "ModifyOrder should refuse a new amount it cannot work out what remains of")
						} else {
							var apiErr *APIError
							assert.ErrorAs(t, err, &apiErr, "ModifyOrder should return the error Bitfinex reports reading the trades")
							if tc.status == http.StatusOK {
								assert.NotErrorIs(t, err, request.ErrAuthRequestFailed, "ModifyOrder should not return a request that succeeded as a failed one")
							} else {
								assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "ModifyOrder should return a failed request as one")
							}
						}
						assert.ErrorContains(t, err, tc.refusal, "ModifyOrder should say what Bitfinex refused, or name the order")
						assert.Empty(t, updates, "ModifyOrder should send no update it cannot work out the amount of")
						return
					}
					require.NoError(t, err, "ModifyOrder must not error")
					assert.Equal(t, []map[string]any{exp}, updates, "ModifyOrder should send one update, giving what remains only for a new amount")
					assert.Equal(t, math.Abs(tc.sent), resp.RemainingAmount, "ModifyOrder should report what remains only of an amount it sends")
					assert.Equal(t, tc.amount, resp.Amount, "ModifyOrder should report the whole amount it was given")
					assert.Equal(t, id, resp.OrderID, "ModifyOrder should return the order modified")
					stored[0].UpdateOrderFromModifyResponse(resp)
					// The order manager looks up an order of unknown status too, as the raised one is
					assert.True(t, stored[0].IsActive() || stored[0].Status == order.UnknownStatus, "An open order should stay eligible for a lookup once its record takes the reply")
				})
			}
		})

		t.Run("prices past Bitfinex's precision", func(t *testing.T) {
			t.Parallel()
			ex, updates := newOrderUpdateTestExchange(t,
				testOrderRecord{id: 20, symbol: "tBTCUSD", orderType: "EXCHANGE LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 60000},
				testOrderRecord{id: 21, symbol: "tBTCUSD", orderType: "EXCHANGE STOP", status: "ACTIVE", amount: -1, original: -1, price: 59000},
				testOrderRecord{id: 22, symbol: "tBTCUSD", orderType: "EXCHANGE STOP LIMIT", status: "ACTIVE", amount: -1, original: -1, price: 59000, auxiliaryLimit: 58900},
				testOrderRecord{id: 23, symbol: "tBTCF0:USTF0", orderType: "LIMIT", status: "ACTIVE", amount: 0.1, original: 0.1, price: 60000, meta: `{"$F33":10}`},
				testOrderRecord{id: 24, symbol: "tBTCUSD", orderType: "LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 60000},
				testOrderRecord{id: 25, symbol: "tETHF0:BTCF0", orderType: "LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 0.03, meta: `{"$F33":10}`},
			)
			spot := func(m order.Modify) order.Modify {
				m.AssetType, m.Pair = asset.Spot, currency.NewBTCUSD()
				return m
			}
			derivative := func(m order.Modify) order.Modify {
				m.AssetType, m.Pair = asset.USDTMarginedFutures, testDerivativePair
				return m
			}
			marginOrder := func(m order.Modify) order.Modify {
				m.AssetType, m.Pair = asset.Margin, currency.NewBTCUSD()
				return m
			}
			coinMargined := func(m order.Modify) order.Modify {
				m.AssetType, m.Pair = asset.CoinMarginedFutures, testCoinMarginedPair
				return m
			}
			// The cases share ex in order, and the checks after them count the updates they sent
			for _, tc := range []struct {
				name string
				m    order.Modify
			}{
				{name: "a limit price", m: spot(order.Modify{OrderID: "20", Side: order.Buy, Price: 60412.5})},
				{name: "a limit price of nine decimals", m: spot(order.Modify{OrderID: "20", Side: order.Buy, Price: 0.000012345})},
				{name: "a stop price", m: spot(order.Modify{OrderID: "21", Side: order.Sell, TriggerPrice: 59000.5})},
				{name: "a stop limit's stop price", m: spot(order.Modify{OrderID: "22", Side: order.Sell, Price: 58900, TriggerPrice: 59000.5})},
				{name: "a stop limit's limit price", m: spot(order.Modify{OrderID: "22", Side: order.Sell, Price: 58900.5, TriggerPrice: 59000})},
				{name: "a stop limit's limit price alone", m: spot(order.Modify{OrderID: "22", Side: order.Sell, Price: 58900.5})},
				{name: "a derivative's limit price", m: derivative(order.Modify{OrderID: "23", Side: order.Buy, Price: 60412.5})},
				{name: "a margin order's limit price", m: marginOrder(order.Modify{OrderID: "24", Side: order.Buy, Price: 60412.5})},
				{name: "a coin margined derivative's limit price", m: coinMargined(order.Modify{OrderID: "25", Side: order.Buy, Price: 0.0312345})},
				{name: "a limit price with a new amount", m: spot(order.Modify{OrderID: "20", Side: order.Buy, Price: 60412.5, Amount: 2})},
			} {
				t.Run(tc.name, func(t *testing.T) {
					_, err := ex.ModifyOrder(t.Context(), &tc.m)
					assert.ErrorIsf(t, err, errPriceTooPrecise, "ModifyOrder should refuse %s past Bitfinex's precision", tc.name)
				})
			}
			assert.Empty(t, updates(), "ModifyOrder should send no modification with a price past Bitfinex's precision")
			var want []map[string]any
			for _, tc := range []struct {
				name string
				m    order.Modify
				exp  map[string]any
			}{
				{name: "a limit price", m: spot(order.Modify{OrderID: "20", Side: order.Buy, Price: 60412}), exp: map[string]any{"id": 20.0, "price": "60412"}},
				{name: "a stop price", m: spot(order.Modify{OrderID: "21", Side: order.Sell, TriggerPrice: 59001}), exp: map[string]any{"id": 21.0, "price": "59001"}},
				{name: "a stop limit's prices", m: spot(order.Modify{OrderID: "22", Side: order.Sell, Price: 58901, TriggerPrice: 59001}), exp: map[string]any{"id": 22.0, "price": "59001", "price_aux_limit": "58901"}},
				{name: "a stop limit's limit price alone", m: spot(order.Modify{OrderID: "22", Side: order.Sell, Price: 58902}), exp: map[string]any{"id": 22.0, "price_aux_limit": "58902"}},
				{name: "a derivative's limit price", m: derivative(order.Modify{OrderID: "23", Side: order.Buy, Price: 60412}), exp: map[string]any{"id": 23.0, "price": "60412", "lev": 10.0}},
				{name: "a margin order's limit price", m: marginOrder(order.Modify{OrderID: "24", Side: order.Buy, Price: 60412}), exp: map[string]any{"id": 24.0, "price": "60412"}},
				{name: "a coin margined derivative's limit price", m: coinMargined(order.Modify{OrderID: "25", Side: order.Buy, Price: 0.031234}), exp: map[string]any{"id": 25.0, "price": "0.031234", "lev": 10.0}},
			} {
				t.Run(tc.name+" within it", func(t *testing.T) {
					sent := len(updates())
					resp, err := ex.ModifyOrder(t.Context(), &tc.m)
					require.NoErrorf(t, err, "ModifyOrder must take %s within Bitfinex's precision", tc.name)
					assert.Equalf(t, tc.m.OrderID, resp.OrderID, "ModifyOrder should return the order modified for %s within Bitfinex's precision", tc.name)
					want = append(want, tc.exp)
					got := updates()
					require.Lenf(t, got, sent+1, "ModifyOrder must send one modification for %s within Bitfinex's precision", tc.name)
					assert.Equalf(t, tc.exp, got[sent], "ModifyOrder should send %s within Bitfinex's precision", tc.name)
				})
			}
			assert.Equal(t, want, updates(), "ModifyOrder should send each modification within Bitfinex's precision once, in turn")
		})

		t.Run("a slippage tolerance of negative zero, taken as none", func(t *testing.T) {
			t.Parallel()
			ex, updates := newOrderUpdateTestExchange(t, testOrderRecord{id: 17, symbol: "tBTCUSD", orderType: "EXCHANGE LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 100})
			resp, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "17", AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Side: order.Buy, Price: 101, SlippageTolerance: math.Copysign(0, -1)})
			require.NoError(t, err, "ModifyOrder must take a slippage tolerance of negative zero as none")
			require.NotNil(t, resp, "ModifyOrder must return a response for a modification with a slippage tolerance of negative zero")
			assert.Equal(t, "17", resp.OrderID, "ModifyOrder should return the order modified with a slippage tolerance of negative zero")
			assert.Equal(t, []map[string]any{{"id": 17.0, "price": "101"}}, updates(), "ModifyOrder should send the new price of a modification with a slippage tolerance of negative zero")
		})

		t.Run("the order's own details", func(t *testing.T) {
			t.Parallel()
			ex, updates := newOrderUpdateTestExchange(t,
				testOrderRecord{id: 16, symbol: "tBTCUSD", orderType: "EXCHANGE LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 100, meta: `{"$F7":1}`},
				testOrderRecord{id: 17, symbol: "tBTCUSD", orderType: "LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 100, meta: `{"$F7":1}`},
				testOrderRecord{id: 18, symbol: "tBTCF0:USTF0", orderType: "LIMIT", status: "ACTIVE", amount: -1, original: -1, price: 100, meta: `{"$F7":1,"$F33":10}`},
			)
			own := func(id string, a asset.Item, p currency.Pair, side order.Side) order.ModifyResponse {
				return order.ModifyResponse{OrderID: id, AssetType: a, Pair: p, Side: side, Type: order.Limit, TimeInForce: order.PostOnly, Price: 101}
			}
			// Each modification gives either side, a time in force other than the order's, and the order's own asset and pair,
			// another asset, another pair or both, with the exchange's name, which the response gives back, and without it. The
			// cases run in turn, as each counts the updates ex sends
			for _, orderType := range []order.Type{order.UnknownType, order.AnyType, order.Limit} {
				for _, side := range []order.Side{order.Buy, order.Sell} {
					for _, tc := range []struct {
						name  string
						asset asset.Item
						pair  currency.Pair
						exp   order.ModifyResponse
						sent  map[string]any
					}{
						{name: "a spot buy given its own asset and pair", asset: asset.Spot, pair: currency.NewBTCUSD(), exp: own("16", asset.Spot, currency.NewBTCUSD(), order.Buy), sent: map[string]any{"id": 16.0, "price": "101"}},
						{name: "a spot buy given margin", asset: asset.Margin, pair: currency.NewBTCUSD(), exp: own("16", asset.Spot, currency.NewBTCUSD(), order.Buy), sent: map[string]any{"id": 16.0, "price": "101"}},
						{name: "a spot buy given a derivative", asset: asset.USDTMarginedFutures, pair: testDerivativePair, exp: own("16", asset.Spot, currency.NewBTCUSD(), order.Buy), sent: map[string]any{"id": 16.0, "price": "101"}},
						{name: "a margin buy given another pair", asset: asset.Margin, pair: currency.NewBTCUSDT(), exp: own("17", asset.Margin, currency.NewBTCUSD(), order.Buy), sent: map[string]any{"id": 17.0, "price": "101"}},
						{name: "a spot buy given margin and another pair with a delimiter", asset: asset.Margin, pair: currency.NewPairWithDelimiter("eth", "ust", "/"), exp: own("16", asset.Spot, currency.NewPairWithDelimiter("BTC", "USD", "/"), order.Buy), sent: map[string]any{"id": 16.0, "price": "101"}},
						{name: "a derivative sell given spot", asset: asset.Spot, pair: currency.NewBTCUSD(), exp: own("18", asset.USDTMarginedFutures, testDerivativePair, order.Sell), sent: map[string]any{"id": 18.0, "price": "101", "lev": 10.0}},
					} {
						for _, exchangeName := range []string{ex.Name, ""} {
							t.Run(tc.name+", side "+side.String()+", type "+orderType.String()+" and exchange named "+strconv.FormatBool(exchangeName != ""), func(t *testing.T) {
								sent, exp := len(updates()), tc.exp
								exp.Exchange = exchangeName
								resp, err := ex.ModifyOrder(t.Context(), &order.Modify{Exchange: exchangeName, OrderID: exp.OrderID, AssetType: tc.asset, Pair: tc.pair, Side: side, Type: orderType, TimeInForce: order.GoodTillCancel, Price: 101})
								require.NoErrorf(t, err, "ModifyOrder must not error for a modification of side %s and type %s", side, orderType)
								assert.Equalf(t, &exp, resp, "ModifyOrder should report the order's own asset, pair, with the delimiter given, side, type and time in force for a modification of side %s and type %s", side, orderType)
								assert.Equal(t, []map[string]any{tc.sent}, updates()[sent:], "ModifyOrder should send the price alone, and a derivative order's leverage, leaving the order's expiry and flags, post only among them, as they are")
							})
						}
					}
				}
			}
			sent := len(updates())
			_, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "16", AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Side: order.Buy, Type: order.Stop, Price: 95})
			assert.ErrorIs(t, err, errOrderTypeUnchangeable, "ModifyOrder should refuse to make the order another type")
			assert.Len(t, updates(), sent, "ModifyOrder should send nothing for a modification it refuses")
		})

		t.Run("a client order ID without a new one", func(t *testing.T) {
			t.Parallel()
			for _, connected := range []bool{false, true} {
				for _, tc := range []struct {
					a             asset.Item
					clientOrderID string
					amount        float64
					o             testOrderRecord
					exp           map[string]any
				}{
					{a: asset.Margin, clientOrderID: "493", amount: 2, o: testOrderRecord{id: 28, symbol: "tBTCUSD", orderType: "LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 100}, exp: map[string]any{"id": 28.0, "price": "101", "amount": "2"}},
					{a: asset.Spot, clientOrderID: "493", o: testOrderRecord{id: 26, symbol: "tBTCUSD", orderType: "EXCHANGE LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 100}, exp: map[string]any{"id": 26.0, "price": "101"}},
					{a: asset.USDTMarginedFutures, clientOrderID: "ref-A", o: testOrderRecord{id: 27, symbol: "tBTCF0:USTF0", orderType: "LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 100, meta: `{"$F33":10}`}, exp: map[string]any{"id": 27.0, "price": "101", "lev": 10.0}},
				} {
					t.Run(tc.a.String()+", websocket connected "+strconv.FormatBool(connected), func(t *testing.T) {
						t.Parallel()
						if connected && !mockTests {
							t.Skip("the websocket would reach Bitfinex")
						}
						ex, updates := newOrderUpdateTestExchange(t, tc.o)
						if connected {
							connectLoggedInTestExchange(t, ex)
						}
						resp, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: strconv.FormatUint(tc.o.id, 10), ClientOrderID: tc.clientOrderID, AssetType: tc.a, Pair: testOrderAssetPairs[tc.a], Type: order.Limit, Side: order.Buy, Amount: tc.amount, Price: 101})
						require.NoError(t, err, "ModifyOrder must take a client order ID without a new one")
						assert.Equal(t, tc.clientOrderID, resp.ClientOrderID, "ModifyOrder should report the client order ID it was given")
						assert.Equal(t, []map[string]any{tc.exp}, updates(), "ModifyOrder should send the new price, and the amount when it changes")
					})
				}
			}
		})

		t.Run("take profit, stop loss, trigger price type, slippage tolerance and new client order ID refusals", func(t *testing.T) {
			t.Parallel()
			ex, updates := newOrderUpdateTestExchange(t, testOrderRecord{id: 11, symbol: "tBTCUSD", orderType: "LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 100})
			// No side, any side and every name for one, no type, any type and every type Bitfinex places, every time in force,
			// and new prices, amounts and trigger prices, as no refusal depends on them
			modifications := []struct {
				name string
				m    order.Modify
			}{
				{name: "a buy's new price", m: order.Modify{Side: order.Buy, Price: 101}},
				{name: "an ask limit's new amount", m: order.Modify{Side: order.Ask, Type: order.Limit, Amount: 2}},
				{name: "a post only long's new price", m: order.Modify{Side: order.Long, Price: 101, TimeInForce: order.PostOnly}},
				{name: "a post only bid limit's new price", m: order.Modify{Side: order.Bid, Type: order.Limit, Price: 101, TimeInForce: order.PostOnly}},
				{name: "a sell's new amount", m: order.Modify{Side: order.Sell, Amount: 2}},
				{name: "a short stop's new trigger price", m: order.Modify{Side: order.Short, Type: order.Stop, TriggerPrice: 92}},
				{name: "a good till time bid stop limit's new prices", m: order.Modify{Side: order.Bid, Type: order.StopLimit, Price: 99, TriggerPrice: 92, TimeInForce: order.GoodTillTime}},
				{name: "a good till cancelled sell limit's new price", m: order.Modify{Side: order.Sell, Type: order.Limit, Price: 101, TimeInForce: order.GoodTillCancel}},
				{name: "an immediate or cancel buy market's new amount", m: order.Modify{Side: order.Buy, Type: order.Market, Amount: 2, TimeInForce: order.ImmediateOrCancel}},
				{name: "a fill or kill short limit's new amount", m: order.Modify{Side: order.Short, Type: order.Limit, Amount: 2, TimeInForce: order.FillOrKill}},
				{name: "a good till crossing bid limit's new price", m: order.Modify{Side: order.Bid, Type: order.Limit, Price: 101, TimeInForce: order.GoodTillCrossing}},
				{name: "a long trailing stop's new amount", m: order.Modify{Side: order.Long, Type: order.TrailingStop, Amount: 2}},
				{name: "a new price without a side", m: order.Modify{Price: 101}},
				{name: "a new price for any side", m: order.Modify{Side: order.AnySide, Price: 101}},
				{name: "a buy's new price for any type", m: order.Modify{Side: order.Buy, Type: order.AnyType, Price: 101}},
				{name: "a good till day sell's new price", m: order.Modify{Side: order.Sell, Price: 101, TimeInForce: order.GoodTillDay}},
				{name: "a stop or reduce short's new amount", m: order.Modify{Side: order.Short, Amount: 2, TimeInForce: order.StopOrReduce}},
				{name: "a buy's new amount and price", m: order.Modify{Side: order.Buy, Amount: 2, Price: 101}},
				{name: "a stop limit sell's new amount and prices", m: order.Modify{Side: order.Sell, Type: order.StopLimit, Amount: 2, Price: 99, TriggerPrice: 92}},
				{name: "a buy's options alone", m: order.Modify{Side: order.Buy}},
			}
			options := orderOptionCases()
			// The cases share ex in order, and the check after them expects none of them to have sent an update
			for _, a := range []asset.Item{asset.Spot, asset.Margin, asset.USDTMarginedFutures, asset.CoinMarginedFutures} {
				for _, mod := range modifications {
					for _, option := range options {
						t.Run(a.String()+" "+mod.name+" with "+option.name, func(t *testing.T) {
							m := mod.m
							m.OrderID, m.AssetType, m.Pair = "11", a, testOrderAssetPairs[a]
							m.RiskManagementModes, m.TriggerPriceType, m.SlippageTolerance = option.risk, option.triggerPriceType, option.slippageTolerance
							resp, err := ex.ModifyOrder(t.Context(), &m)
							assert.ErrorIsf(t, err, option.err, "ModifyOrder should refuse %s with %s for a %s order", mod.name, option.name, a)
							assert.Nilf(t, resp, "ModifyOrder should return no response when it refuses %s with %s for a %s order", mod.name, option.name, a)
						})
					}
				}
			}
			assert.Empty(t, updates(), "ModifyOrder should send no update it refuses")

			for _, connected := range []bool{false, true} {
				t.Run("refused before looking the order up, websocket connected "+strconv.FormatBool(connected), func(t *testing.T) {
					t.Parallel()
					if connected && !mockTests {
						t.Skip("the websocket would reach Bitfinex")
					}
					refusing := newRefusingTestExchange(t)
					var venue *websocketVenue
					if connected {
						venue = connectLoggedInTestExchange(t, refusing)
					}
					// Connected, the cases share the websocket, and the check after them reads every input it received
					for _, a := range []asset.Item{asset.Spot, asset.Margin, asset.USDTMarginedFutures, asset.CoinMarginedFutures} {
						for _, mod := range modifications {
							for _, option := range options {
								t.Run(a.String()+" "+mod.name+" with "+option.name, func(t *testing.T) {
									if !connected {
										t.Parallel()
									}
									m := mod.m
									m.OrderID, m.AssetType, m.Pair = "11", a, testOrderAssetPairs[a]
									m.RiskManagementModes, m.TriggerPriceType, m.SlippageTolerance = option.risk, option.triggerPriceType, option.slippageTolerance
									resp, err := refusing.ModifyOrder(t.Context(), &m)
									assert.ErrorIsf(t, err, option.err, "ModifyOrder should refuse %s with %s for a %s order before looking it up", mod.name, option.name, a)
									assert.Nilf(t, resp, "ModifyOrder should return no response when it refuses %s with %s for a %s order", mod.name, option.name, a)
								})
							}
							for _, ids := range [][2]string{{"", "493"}, {"492", "493"}, {"492", "492"}, {"492", "0"}, {"492", "11"}, {"", " "}, {"", "abc"}} {
								t.Run(a.String()+" "+mod.name+" with client order ID "+strconv.Quote(ids[0])+" and new one "+strconv.Quote(ids[1]), func(t *testing.T) {
									if !connected {
										t.Parallel()
									}
									m := mod.m
									m.OrderID, m.AssetType, m.Pair, m.ClientOrderID, m.NewClientOrderID = "11", a, testOrderAssetPairs[a], ids[0], ids[1]
									resp, err := refusing.ModifyOrder(t.Context(), &m)
									assert.ErrorIsf(t, err, errClientOrderIDUnchangeable, "ModifyOrder should refuse %s with new client order ID %q for a %s order before looking it up", mod.name, ids[1], a)
									assert.ErrorContainsf(t, err, strconv.Quote(ids[1]), "ModifyOrder should name the new client order ID it refuses, for %s of a %s order", mod.name, a)
									assert.Nilf(t, resp, "ModifyOrder should return no response when it refuses %s with new client order ID %q for a %s order", mod.name, ids[1], a)
								})
							}
						}
					}
					if connected {
						assertNoWebsocketInputs(t, venue, "ModifyOrder")
					}
				})
			}

			t.Run("slippage tolerances refused before looking the order up, for each type and change", func(t *testing.T) {
				t.Parallel()
				refusing := newRefusingTestExchange(t)
				for _, a := range []asset.Item{asset.Spot, asset.Margin, asset.USDTMarginedFutures, asset.CoinMarginedFutures} {
					for _, orderType := range []order.Type{order.UnknownType, order.AnyType, order.Limit, order.Market, order.Stop, order.StopLimit, order.TrailingStop} {
						for _, change := range []struct {
							name string
							m    order.Modify
						}{
							{name: "a new price", m: order.Modify{Price: 101}},
							{name: "a new amount", m: order.Modify{Amount: 2}},
							{name: "a new trigger price", m: order.Modify{TriggerPrice: 96}},
							{name: "a new amount and price", m: order.Modify{Amount: 2, Price: 99}},
							{name: "a new amount and trigger price", m: order.Modify{Amount: 2, TriggerPrice: 96}},
							{name: "new prices", m: order.Modify{Price: 99, TriggerPrice: 96}},
							{name: "a new amount and prices", m: order.Modify{Amount: 2, Price: 99, TriggerPrice: 96}},
							{name: "nothing new", m: order.Modify{}},
						} {
							for _, option := range options {
								if option.err != errSlippageUnsupported {
									continue
								}
								t.Run(a.String()+" "+orderType.String()+" buy's "+change.name+" with "+option.name, func(t *testing.T) {
									t.Parallel()
									m := change.m
									m.OrderID, m.AssetType, m.Pair, m.Type, m.Side = "11", a, testOrderAssetPairs[a], orderType, order.Buy
									m.SlippageTolerance = option.slippageTolerance
									resp, err := refusing.ModifyOrder(t.Context(), &m)
									assert.ErrorIsf(t, err, errSlippageUnsupported, "ModifyOrder should refuse a %s %s buy's %s with %s before looking it up", a, orderType, change.name, option.name)
									assert.Nilf(t, resp, "ModifyOrder should return no response when it refuses a %s %s buy's %s with %s", a, orderType, change.name, option.name)
								})
							}
						}
					}
				}
			})
		})

		t.Run("refusals", func(t *testing.T) {
			t.Parallel()
			ex, updates := newOrderUpdateTestExchange(t,
				testOrderRecord{id: 9, symbol: "tBTC", orderType: "LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 100},
				testOrderRecord{id: 10, symbol: "tBTCF0:USTF0", orderType: "LIMIT", status: "ACTIVE", amount: 0.1, original: 0.1, price: 70000},
				testOrderRecord{id: 11, symbol: "tBTCUSD", orderType: "LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 100},
				testOrderRecord{id: 12, symbol: "tBTCUSD", orderType: "NOVEL", status: "ACTIVE", amount: 1, original: 1, price: 100},
				testOrderRecord{id: 13, symbol: "tBTCUSD", orderType: "EXCHANGE STOP LIMIT", status: "ACTIVE", amount: -1, original: -1, price: 90, auxiliaryLimit: 89},
				testOrderRecord{id: 15, symbol: "tBTCUSD", orderType: "EXCHANGE STOP", status: "ACTIVE", amount: -1, original: -1, price: 90},
				testOrderRecord{id: 17, symbol: "tBTCUSD", orderType: "EXCHANGE TRAILING STOP", status: "ACTIVE", amount: -1, original: -1, price: 95},
				testOrderRecord{id: 18, symbol: "tBTCUSD", orderType: "LIMIT", status: "... 100.0(0.1), PARTIALLY FILLED @ 100.0(0.2)", amount: 0.3, original: 1, price: 100},
			)
			// The cases share ex in order, and the check after them expects none of them to have sent an update
			for _, tc := range []struct {
				name string
				m    order.Modify
				err  error
			}{
				{name: "a stop's price without its trigger price, as the RPC sends", m: order.Modify{OrderID: "15", Side: order.Sell, Amount: 1, Price: 95}, err: errTriggerPriceRequired},
				{name: "a trailing stop's price", m: order.Modify{OrderID: "17", Side: order.Sell, Amount: 1, Price: 95}, err: errPriceUnsupported},
				{name: "a negative amount", m: order.Modify{OrderID: "11", Side: order.Buy, Amount: -1, Price: 101}, err: errInvalidAmount},
				{name: "a limit's negative trigger price", m: order.Modify{OrderID: "11", Side: order.Buy, Price: 101, TriggerPrice: -1}, err: errTriggerPriceUnsupported},
				{name: "a stop's negative price", m: order.Modify{OrderID: "15", Side: order.Sell, Price: -1}, err: errTriggerPriceRequired},
				{name: "a trailing stop's negative price", m: order.Modify{OrderID: "17", Side: order.Sell, Price: -1}, err: errPriceUnsupported},
				{name: "a trailing stop's negative trigger price", m: order.Modify{OrderID: "17", Side: order.Sell, TriggerPrice: -1}, err: errPriceUnsupported},
				{name: "an order that is not open", m: order.Modify{OrderID: "8", Side: order.Buy, Amount: 1}, err: order.ErrOrderNotFound},
				{name: "an order on a symbol that is not a pair", m: order.Modify{OrderID: "9", Side: order.Buy, Amount: 1}, err: errSymbolUnparsable},
				{name: "a derivative order without leverage", m: order.Modify{OrderID: "10", Side: order.Buy, Amount: 0.2}, err: errOrderLeverageUnknown},
				{name: "a negative price", m: order.Modify{OrderID: "11", Side: order.Buy, Price: -1}, err: errInvalidPrice},
				{name: "an order of an unknown type", m: order.Modify{OrderID: "12", Side: order.Buy, Price: 101}, err: order.ErrUnrecognisedOrderType},
				{name: "a stop limit given as a stop", m: order.Modify{OrderID: "13", Side: order.Sell, Type: order.Stop, TriggerPrice: 92}, err: errOrderTypeUnchangeable},
				{name: "a stop limit given as a limit", m: order.Modify{OrderID: "13", Side: order.Sell, Type: order.Limit, Price: 88}, err: errOrderTypeUnchangeable},
				{name: "a stop limit given as a limit, with an amount alone", m: order.Modify{OrderID: "13", Side: order.Sell, Type: order.Limit, Amount: 2}, err: errOrderTypeUnchangeable},
				{name: "a stop limit's negative limit price", m: order.Modify{OrderID: "13", Side: order.Sell, Price: -1, TriggerPrice: 92}, err: errInvalidPrice},
				{name: "a stop limit's trigger price that is not a number", m: order.Modify{OrderID: "13", Side: order.Sell, TriggerPrice: math.NaN()}, err: errInvalidPrice},
				{name: "the opposite side's amount for an order whose status was cut short", m: order.Modify{OrderID: "18", Side: order.Sell, Amount: 2}, err: order.ErrSideIsInvalid},
			} {
				t.Run(tc.name, func(t *testing.T) {
					tc.m.AssetType, tc.m.Pair = asset.Spot, currency.NewBTCUSD()
					_, err := ex.ModifyOrder(t.Context(), &tc.m)
					assert.ErrorIsf(t, err, tc.err, "ModifyOrder should refuse %s", tc.name)
				})
			}
			assert.Empty(t, updates(), "ModifyOrder should send no update it refuses")
		})
		t.Run("orders modified", func(t *testing.T) {
			t.Parallel()
			ex := newWrapperTestExchange(t)
			if !mockTests || e.HTTPRecording || ex.HTTPRecording {
				t.Skip("The recorded orders are not the account's, so Bitfinex would refuse to modify them")
			}
			resp, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: testWrapperOrderID, AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Side: order.Buy, Amount: 0.25, Price: 25000})
			require.NoError(t, err, "ModifyOrder must not error")
			assert.Equal(t, testWrapperOrderID, resp.OrderID, "ModifyOrder should return the order modified")
			// The recorded update matches only a request sending the order's own leverage, which Bitfinex needs to update it
			resp, err = ex.ModifyOrder(t.Context(), &order.Modify{OrderID: testDerivativeOrderID, AssetType: asset.USDTMarginedFutures, Pair: testDerivativePair, Side: order.Buy, Amount: 0.002, Price: 75000})
			require.NoError(t, err, "ModifyOrder must not error for a derivative order")
			assert.Equal(t, testDerivativeOrderID, resp.OrderID, "ModifyOrder should return the derivative order modified")

			wsEx, updates := newOrderUpdateTestExchange(t,
				testOrderRecord{id: 1747566428, symbol: "tBTCUSD", orderType: "EXCHANGE LIMIT", status: "ACTIVE", amount: 0.4, original: 0.4, price: 24000},
				testOrderRecord{id: 1747566429, symbol: "tBTCUSD", orderType: "EXCHANGE LIMIT", status: "ACTIVE", amount: -0.4, original: -0.4, price: 26000},
			)
			venue := connectLoggedInTestExchange(t, wsEx)
			// The cases share wsEx, and resp and err above, so run in order
			for _, tc := range []struct {
				id   string
				pair currency.Pair
				name string // The pair in the response
				side order.Side
				exp  map[string]any
			}{
				{id: "1747566428", pair: currency.NewBTCUSD(), name: "BTCUSD", side: order.Buy, exp: map[string]any{"id": 1747566428.0, "amount": "0.25", "price": "25000"}},
				{id: "1747566428", pair: currency.NewPairWithDelimiter("btc", "usd", "_"), name: "BTC_USD", side: order.Buy, exp: map[string]any{"id": 1747566428.0, "amount": "0.25", "price": "25000"}},
				{id: "1747566429", pair: currency.NewBTCUSD(), name: "BTCUSD", side: order.Sell, exp: map[string]any{"id": 1747566429.0, "amount": "-0.25", "price": "25000"}},
				{id: "1747566429", pair: currency.NewPairWithDelimiter("btc", "usd", "_"), name: "BTC_USD", side: order.Sell, exp: map[string]any{"id": 1747566429.0, "amount": "-0.25", "price": "25000"}},
			} {
				t.Run(tc.side.String()+" with the websocket connected, given "+tc.pair.String(), func(t *testing.T) {
					sent := len(updates())
					resp, err = wsEx.ModifyOrder(t.Context(), &order.Modify{OrderID: tc.id, AssetType: asset.Spot, Pair: tc.pair, Side: tc.side, Amount: 0.25, Price: 25000})
					require.NoErrorf(t, err, "ModifyOrder must not error for a %s with the websocket connected", tc.side)
					require.Lenf(t, updates(), sent+1, "ModifyOrder must send the update of a %s over REST with the websocket connected", tc.side)
					assert.Equalf(t, tc.exp, updates()[sent], "ModifyOrder should send a %s's update over REST with the websocket connected", tc.side)
					assert.Equalf(t, tc.id, resp.OrderID, "ModifyOrder should return the %s modified with the websocket connected", tc.side)
					assert.Equalf(t, tc.name, resp.Pair.String(), "ModifyOrder should give the %s's own pair the delimiter given with the websocket connected", tc.side)
					assert.Zerof(t, resp.RemainingAmount, "ModifyOrder should leave what remains of a %s to the websocket's order events, which can reach the order store ahead of its reply", tc.side)
				})
			}
			t.Run("the opposite side's amount with the websocket connected", func(t *testing.T) {
				sent := len(updates())
				_, err := wsEx.ModifyOrder(t.Context(), &order.Modify{OrderID: "1747566428", AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Side: order.Sell, Amount: 0.5})
				assert.ErrorIs(t, err, order.ErrSideIsInvalid, "ModifyOrder should refuse an amount given with the side opposite the order's with the websocket connected")
				assert.Len(t, updates(), sent, "ModifyOrder should send no update it refuses with the websocket connected")
			})
			assert.Empty(t, venue.inputs(wsOrderUpdate), "ModifyOrder should send nothing through the websocket, where a late notification would answer the order's next update")
			_, err = wsEx.ModifyOrder(t.Context(), &order.Modify{OrderID: testWrapperOrderID, AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Side: order.Buy, Price: -1})
			assert.ErrorIs(t, err, errInvalidPrice, "ModifyOrder should return the update's error with the websocket connected")
		})
		for _, configured := range []bool{true, false} {
			t.Run("another account's order with the websocket connected, that account configured "+strconv.FormatBool(configured), func(t *testing.T) {
				t.Parallel()
				if !mockTests {
					t.Skip("the mock's order is not the account's, so Bitfinex would refuse to update it")
				}
				ex := newTestExchange(t)
				connectLoggedInTestExchange(t, ex)
				resp, err := ex.ModifyOrder(asAnotherAccount(t, ex, configured), &order.Modify{OrderID: testWrapperOrderID, AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Side: order.Buy, Amount: 0.25, Price: 25000})
				require.NoError(t, err, "ModifyOrder must not error")
				assert.Equal(t, 0.25, resp.RemainingAmount, "ModifyOrder should report what remains of another account's order, whose events the websocket does not receive")
			})
		}
		t.Run("an order Bitfinex does not know", func(t *testing.T) {
			t.Parallel()
			sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
			var ex *Exchange
			if mockTests {
				// No order is open, and any request after the lookup, such as an update, fails the check
				ex = newRequestCheckExchange(t, http.StatusOK, `[]`, `POST /v2/auth/r/orders {"id":[4503599627370496]}`)
			} else {
				ex = newWrapperTestExchange(t)
			}
			_, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: strconv.FormatUint(liveForeignID, 10), AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Side: order.Buy, Amount: 0.25, Price: 25000})
			require.ErrorIs(t, err, order.ErrOrderNotFound, "ModifyOrder must refuse an order Bitfinex does not hold open")
		})
	})
}

func TestSameAmount(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		a, b float64
		exp  bool
	}{
		{name: "equal", a: 1, b: 1, exp: true},
		{name: "differing past 8 decimal places", a: 0.949681784542512, b: 0.9496817845425121, exp: true},
		{name: "above one, differing past 8 decimal places", a: 1.918933389737914, b: 1.9189333897379142, exp: true},
		{name: "differing in the 9th decimal place", a: 1, b: 1.000000001, exp: true},
		{name: "differing in the 8th decimal place", a: 0.6, b: 0.60000001},
		{name: "ten thousand, differing in the 8th decimal place", a: 10000.12345678, b: 10000.12345679},
		{name: "ten million, differing in the 8th decimal place", a: 10000000.12345678, b: 10000000.12345679},
		{name: "opposite signs", a: 1, b: -1},
		{name: "not a number", a: math.NaN(), b: math.NaN()},
		{name: "infinity", a: math.Inf(1), b: math.Inf(1)},
		{name: "not a number and zero", a: math.NaN()},
		{name: "zero and infinity", b: math.Inf(1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, sameAmount(tc.a, tc.b), "sameAmount should report whether %v and %v are the same amount to Bitfinex's 8 decimal places", tc.a, tc.b)
		})
	}
}

func TestSetUpdatePrices(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		orderType order.Type
		m         order.Modify
		exp       UpdateOrderRequest
		err       error
	}{
		{name: "limit price", orderType: order.Limit, m: order.Modify{Price: 100}, exp: UpdateOrderRequest{Price: 100}},
		{name: "market price", orderType: order.Market, m: order.Modify{Price: 100}, exp: UpdateOrderRequest{Price: 100}},
		{name: "limit trigger price", orderType: order.Limit, m: order.Modify{Price: 100, TriggerPrice: 90}, err: errTriggerPriceUnsupported},
		{name: "stop price and trigger price", orderType: order.Stop, m: order.Modify{Price: 100, TriggerPrice: 90}, exp: UpdateOrderRequest{Price: 90}},
		{name: "stop trigger price", orderType: order.Stop, m: order.Modify{TriggerPrice: 90}, exp: UpdateOrderRequest{Price: 90}},
		{name: "stop price without a trigger price", orderType: order.Stop, m: order.Modify{Price: 100}, err: errTriggerPriceRequired},
		{name: "stop without prices", orderType: order.Stop},
		{name: "stop limit price", orderType: order.StopLimit, m: order.Modify{Price: 89}, exp: UpdateOrderRequest{AuxiliaryLimitPrice: 89}},
		{name: "stop limit price and trigger price", orderType: order.StopLimit, m: order.Modify{Price: 89, TriggerPrice: 90}, exp: UpdateOrderRequest{Price: 90, AuxiliaryLimitPrice: 89}},
		{name: "trailing stop without prices", orderType: order.TrailingStop},
		{name: "trailing stop price", orderType: order.TrailingStop, m: order.Modify{Price: 95}, err: errPriceUnsupported},
		{name: "trailing stop trigger price", orderType: order.TrailingStop, m: order.Modify{TriggerPrice: 95}, err: errPriceUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got UpdateOrderRequest
			err := setUpdatePrices(&got, tc.orderType, &tc.m)
			require.ErrorIsf(t, err, tc.err, "setUpdatePrices must return the expected error for a %s order", tc.orderType)
			assert.Equalf(t, tc.exp, got, "setUpdatePrices should set the prices a %s order is updated by", tc.orderType)
		})
	}
}

func TestRemainingOrderAmount(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		amount   float64
		executed string
		exp      float64
		err      error
	}{
		{name: "nothing executed", amount: 1, executed: "0", exp: 1},
		{name: "part executed", amount: 1, executed: "0.4", exp: 0.6},
		{name: "part executed, without rounding error", amount: 0.3, executed: "0.1", exp: 0.2},
		{name: "all executed", amount: 0.3, executed: "0.3", err: errInvalidAmount},
		{name: "more than the amount executed", amount: 0.25, executed: "0.4", err: errInvalidAmount},
		{name: "a negative amount", amount: -1, executed: "0", err: errInvalidAmount},
		{name: "an amount that is not a number", amount: math.NaN(), executed: "0", err: errInvalidAmount},
		{name: "an infinite amount", amount: math.Inf(1), executed: "0", err: errInvalidAmount},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := remainingOrderAmount(tc.amount, 1, decimal.MustFromString(tc.executed))
			require.ErrorIsf(t, err, tc.err, "remainingOrderAmount must return the expected error for %v of an order that executed %s", tc.amount, tc.executed)
			assert.Equalf(t, tc.exp, got, "remainingOrderAmount should leave what an order of %v that executed %s has yet to execute", tc.amount, tc.executed)
		})
	}
}

func TestOpenOrder(t *testing.T) {
	t.Parallel()
	ex, _ := newOrderUpdateTestExchange(t, testOrderRecord{id: 5, symbol: "tBTCF0:USTF0", orderType: "LIMIT", status: "ACTIVE", amount: 0.1, original: 0.1, price: 70000, meta: `{"$F33":10}`})
	got, err := ex.openOrder(t.Context(), 5)
	require.NoError(t, err, "openOrder must not error")
	assert.Equal(t, &OrderResponse{
		ID: 5, Symbol: "tBTCF0:USTF0", CreatedAt: types.Time(time.UnixMilli(1678987199446)), UpdatedAt: types.Time(time.UnixMilli(1678987199448)), Amount: 0.1,
		OriginalAmount: 0.1, Type: OrderTypeLimit, Status: "ACTIVE", Price: 70000, Routing: "API>BFX", Meta: json.RawMessage(`{"$F33":10}`),
	}, got, "openOrder should return the open order")
	_, err = ex.openOrder(t.Context(), 6)
	assert.ErrorIs(t, err, order.ErrOrderNotFound, "openOrder should report an order that is not open")
	t.Run("another order alone", func(t *testing.T) {
		t.Parallel()
		_, err := newResponseServerExchange(t, testOrderRecords([]testOrderRecord{{id: 5, symbol: "tBTCUSD", orderType: "LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 100}})).openOrder(t.Context(), 6)
		assert.ErrorIs(t, err, order.ErrOrderNotFound, "openOrder should not take another order listed for the one asked for")
	})
	t.Run("another order first", func(t *testing.T) {
		t.Parallel()
		got, err := newResponseServerExchange(t, testOrderRecords([]testOrderRecord{
			{id: 5, symbol: "tBTCUSD", orderType: "LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 100},
			{id: 6, symbol: "tBTCUSD", orderType: "LIMIT", status: "ACTIVE", amount: 2, original: 2, price: 200},
		})).openOrder(t.Context(), 6)
		require.NoError(t, err, "openOrder must find an order listed after another")
		assert.Equal(t, uint64(6), got.ID, "openOrder should return the order asked for, not the first listed")
	})
	_, err = newResponseServerExchange(t, `["error",10100,"apikey: invalid"]`).openOrder(t.Context(), 5)
	var apiErr *APIError
	assert.ErrorAs(t, err, &apiErr, "openOrder should return the error Bitfinex reports")
}

func TestOrderLeverage(t *testing.T) {
	t.Parallel()
	got, err := orderLeverage(&OrderResponse{ID: 1, Meta: json.RawMessage(`{"$F33":20}`)})
	require.NoError(t, err, "orderLeverage must not error")
	assert.Equal(t, uint64(20), got, "orderLeverage should return the leverage the order's meta data holds")
	for _, tc := range []struct {
		meta string
		err  error
	}{
		{meta: `null`, err: errOrderLeverageUnknown},
		{meta: `{"$F7":1}`, err: errOrderLeverageUnknown},
		{meta: `{"$F33":2.5}`, err: errInvalidLeverage},
		{meta: `{"$F33":101}`, err: errInvalidLeverage},
	} {
		t.Run(tc.meta, func(t *testing.T) {
			t.Parallel()
			_, err := orderLeverage(&OrderResponse{ID: 1, Meta: json.RawMessage(tc.meta)})
			assert.ErrorIsf(t, err, tc.err, "orderLeverage should return the expected error for meta data %s", tc.meta)
		})
	}
}

func TestDerivativeLeverage(t *testing.T) {
	t.Parallel()
	// Serial, as derivativeLeverage is called again after these cases
	for _, leverage := range []float64{1, 20, 100} {
		t.Run(strconv.FormatFloat(leverage, 'f', -1, 64), func(t *testing.T) {
			got, err := derivativeLeverage(leverage)
			require.NoErrorf(t, err, "derivativeLeverage must not error for %v", leverage)
			assert.Equalf(t, uint64(leverage), got, "derivativeLeverage should take leverage %v as it is", leverage)
		})
	}
	for _, leverage := range []float64{0, 0.5, 2.5, 101, -1} {
		t.Run(strconv.FormatFloat(leverage, 'f', -1, 64), func(t *testing.T) {
			t.Parallel()
			_, err := derivativeLeverage(leverage)
			assert.ErrorIsf(t, err, errInvalidLeverage, "derivativeLeverage should refuse leverage %v", leverage)
		})
	}
}

func TestCancelOrder(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	require.ErrorIs(t, e.CancelOrder(t.Context(), nil), order.ErrCancelOrderIsNil, "CancelOrder must reject a nil request")
	require.ErrorIs(t, e.CancelOrder(t.Context(), &order.Cancel{AssetType: asset.Spot}), order.ErrOrderIDNotSet, "CancelOrder must need an order ID")
	require.ErrorIs(t, e.CancelOrder(t.Context(), &order.Cancel{OrderID: "x", AssetType: asset.Spot}), errOrderIDRequired, "CancelOrder must need a numeric order ID")
	t.Run("an order cancelled", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		if !mockTests || e.HTTPRecording || ex.HTTPRecording {
			t.Skip("The recorded order is not the account's, so Bitfinex would refuse to cancel it")
		}
		assert.NoError(t, ex.CancelOrder(t.Context(), &order.Cancel{OrderID: testWrapperOrderID, AssetType: asset.Spot, Pair: currency.NewBTCUSD()}), "CancelOrder should cancel the order")
	})
	for _, configured := range []bool{true, false} {
		t.Run("another account's order with the websocket connected, that account configured "+strconv.FormatBool(configured), func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				t.Skip("the websocket would reach Bitfinex")
			}
			ex := newRequestCheckExchange(t, http.StatusInternalServerError, unknownOrderRefusal, `POST /v2/auth/w/order/cancel {"id":1747566428}`)
			venue := connectLoggedInTestExchange(t, ex)
			err := ex.CancelOrder(asAnotherAccount(t, ex, configured), &order.Cancel{OrderID: testWrapperOrderID, AssetType: asset.Spot, Pair: currency.NewBTCUSD()})
			requireRefusedAsUnknownOrder(t, err, "CancelOrder")
			assert.Empty(t, venue.inputs(wsOrderCancel), "CancelOrder should send the cancellation over REST, as the websocket is logged in as another account")
		})
	}
	for name, contextOf := range loggedInAccountContexts {
		t.Run(name+" with the websocket connected", func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				t.Skip("the websocket would reach Bitfinex")
			}
			ex := newTestExchange(t)
			venue := connectLoggedInTestExchange(t, ex)
			require.NoError(t, ex.CancelOrder(contextOf(t, ex), &order.Cancel{OrderID: "1185815100", AssetType: asset.Spot, Pair: currency.NewBTCUSD()}), "CancelOrder must not error")
			assert.Len(t, venue.inputs(wsOrderCancel), 1, "CancelOrder should cancel the order through the websocket, which is logged in as the call's account")
		})
	}
	t.Run("a flush under way with the websocket connected", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the websocket would reach Bitfinex")
		}
		ex, venue := newWebsocketTestExchange(t, enabledFixtureSubscriptions(t, "ticker:tBTCUSD"))
		callDuringFlush(t, ex, func() {
			assert.NoError(t, ex.CancelOrder(t.Context(), &order.Cancel{OrderID: "1185815100", AssetType: asset.Spot, Pair: currency.NewBTCUSD()}), "CancelOrder should not error during a flush")
		})
		assert.Len(t, venue.inputs(wsOrderCancel), 1, "CancelOrder should cancel the order through the websocket")
	})
	t.Run("an order Bitfinex does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		var ex *Exchange
		if mockTests {
			ex = newRequestCheckExchange(t, http.StatusInternalServerError, unknownOrderRefusal, `POST /v2/auth/w/order/cancel {"id":4503599627370496}`)
		} else {
			ex = newWrapperTestExchange(t)
		}
		err := ex.CancelOrder(t.Context(), &order.Cancel{OrderID: strconv.FormatUint(liveForeignID, 10), AssetType: asset.Spot, Pair: currency.NewBTCUSD()})
		requireRefusedAsUnknownOrder(t, err, "CancelOrder")
	})
}

// connectLoggedInTestExchange connects an exchange's websocket without channels and requires its account logged in, as
// orders go over REST otherwise
func connectLoggedInTestExchange(t *testing.T, ex *Exchange, opts ...websocketVenueOption) *websocketVenue {
	t.Helper()
	venue := connectWebsocketTestExchange(t, ex, nil, opts...)
	require.True(t, ex.canUseWebsocket(t.Context()), "the wrapper must be able to use the authenticated websocket")
	return venue
}

// asAnotherAccount returns the context of a call for another account than the one a connected exchange logged in as. It
// configures that account's credentials, or puts them in the context only
func asAnotherAccount(t *testing.T, ex *Exchange, configured bool) context.Context {
	t.Helper()
	other := &accounts.Credentials{Key: "other", Secret: "other-secret"}
	if !configured {
		return accounts.DeployCredentialsToContext(t.Context(), other)
	}
	ex.SetCredentials(other)
	return t.Context()
}

// changingContext calls change before a call given it looks its account up a second time
type changingContext struct {
	context.Context //nolint:containedctx // It is a context itself
	change          func()
	lookUps         atomic.Uint64
}

func (c *changingContext) Value(k any) any {
	if k == accounts.ContextCredentialsFlag && c.lookUps.Add(1) == 2 {
		c.change()
	}
	return c.Context.Value(k)
}

// loggedInAccountContexts give the context of a call for the account a connected exchange logged in as, while another
// is configured: by the call's second look at its account, or before the call, which has the account in its context
var loggedInAccountContexts = map[string]func(*testing.T, *Exchange) context.Context{
	"its account looked up once": func(t *testing.T, ex *Exchange) context.Context {
		t.Helper()
		return &changingContext{Context: t.Context(), change: func() { asAnotherAccount(t, ex, true) }}
	},
	"its account in the context and another configured": func(t *testing.T, ex *Exchange) context.Context {
		t.Helper()
		ctx := accounts.DeployCredentialsToContext(t.Context(), ex.GetDefaultCredentials())
		asAnotherAccount(t, ex, true)
		return ctx
	},
}

func TestCanUseWebsocket(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	assert.False(t, newTestExchange(t).canUseWebsocket(t.Context()), "canUseWebsocket should be false without a connection")
	// Serial, as the logger is process-wide
	t.Run("authenticated websocket use off, logged", func(t *testing.T) {
		ex, _ := newWebsocketTestExchange(t, nil)
		ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
		logged := logtest.Capture(t)
		assert.False(t, ex.canUseWebsocket(t.Context()), "canUseWebsocket should be false while authenticated websocket use is off")
		exp := logtest.Line{Header: "[INFO]", SubLogger: "WEBSOCKET", Message: "Bitfinex - Websocket not authenticated, using REST\n"}
		assert.Equal(t, []logtest.Line{exp}, logged(), "canUseWebsocket should log that REST takes the call")
	})
	t.Run("a connected websocket", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t, nil)
		assert.True(t, ex.canUseWebsocket(t.Context()), "canUseWebsocket should be true for the account logged in")
		login := accounts.DeployCredentialsToContext(t.Context(), ex.GetDefaultCredentials())
		for _, configured := range []bool{false, true} {
			assert.Falsef(t, ex.canUseWebsocket(asAnotherAccount(t, ex, configured)), "canUseWebsocket should be false for another account, configured %t", configured)
		}
		assert.True(t, ex.canUseWebsocket(login), "canUseWebsocket should be true for the account logged in while another is configured")
		ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
		assert.False(t, ex.canUseWebsocket(login), "canUseWebsocket should be false while authenticated websocket use is off")
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		ex.SkipAuthCheck = false
		ex.SetCredentials(nil)
		assert.False(t, ex.canUseWebsocket(t.Context()), "canUseWebsocket should be false without credentials")
		assert.True(t, ex.canUseWebsocket(login), "canUseWebsocket should be true for the account logged in while none is configured")
	})
}

func TestParseOrderID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		orderID string
		exp     uint64
		err     error
	}{
		{orderID: testWrapperOrderID, exp: 1747566428},
		{orderID: "18446744073709551615", exp: math.MaxUint64},
		{orderID: "18446744073709551616", err: errOrderIDRequired},
		{orderID: "0", err: errOrderIDRequired},
		{orderID: "-1", err: errOrderIDRequired},
		{orderID: "+1", err: errOrderIDRequired},
		{orderID: "1.5", err: errOrderIDRequired},
		{orderID: "0x10", err: errOrderIDRequired},
		{orderID: "x", err: errOrderIDRequired},
		{orderID: "", err: order.ErrOrderIDNotSet},
	} {
		t.Run(subtestName(tc.orderID), func(t *testing.T) {
			t.Parallel()
			id, err := parseOrderID(tc.orderID)
			require.ErrorIs(t, err, tc.err, "parseOrderID must return the expected error")
			assert.Equal(t, tc.exp, id, "parseOrderID should return the order's number, or none for an ID it refuses")
		})
	}
}

func TestCancelBatchOrders(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	_, err := e.CancelBatchOrders(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrCancelOrderIsNil, "CancelBatchOrders must need orders")
	_, err = e.CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "x"}})
	require.ErrorIs(t, err, errOrderIDRequired, "CancelBatchOrders must need numeric order IDs")
	_, err = newResponseServerExchange(t, `["error",10001,"cancel: invalid"]`).CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "1"}})
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr, "CancelBatchOrders must return the error Bitfinex reports")
	for _, tc := range []struct {
		name string
		c    order.Cancel
		err  error
	}{
		{name: "refuses a hexadecimal order ID", c: order.Cancel{OrderID: "0x2A"}, err: errOrderIDRequired},
		{name: "refuses a client order ID alone", c: order.Cancel{ClientOrderID: "1747566428"}, err: order.ErrOrderIDNotSet},
		{name: "refuses a client ID alone", c: order.Cancel{ClientID: "42"}, err: order.ErrOrderIDNotSet},
	} {
		for name, cancels := range map[string][]order.Cancel{tc.name: {tc.c}, tc.name + " after a valid order": {{OrderID: "1747566428"}, tc.c}} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				_, err := newRefusingTestExchange(t).CancelBatchOrders(t.Context(), cancels)
				assert.ErrorIs(t, err, tc.err, "CancelBatchOrders should refuse an entry without a decimal order ID")
			})
		}
	}
	t.Run("an order of each asset and type the wrapper places", func(t *testing.T) {
		t.Parallel()
		ex, cancellations := newCancelTestExchange(t, nil, nil)
		cancels := make([]order.Cancel, 0, len(testOrderAssets)+len(testOrderTypes)+2)
		for _, a := range testOrderAssets {
			cancels = append(cancels, order.Cancel{AssetType: a})
		}
		for _, orderType := range slices.Concat(testOrderTypes, []order.Type{order.AnyType}) {
			cancels = append(cancels, order.Cancel{Type: orderType})
		}
		cancels = append(cancels, order.Cancel{
			Exchange: ex.Name, ClientOrderID: "1678987199446", AccountID: "1", ClientID: "2", Type: order.Limit, Side: order.Sell, AssetType: asset.Spot,
			Pair: currency.NewBTCUSD(), MarginType: margin.Isolated, TimeInForce: order.GoodTillCancel,
		})
		ids := make([]any, len(cancels))
		for i := range cancels {
			cancels[i].OrderID = strconv.Itoa(1747566428 + i)
			ids[i] = float64(1747566428 + i)
		}
		_, err := ex.CancelBatchOrders(t.Context(), cancels)
		require.NoError(t, err, "CancelBatchOrders must accept an order of each asset and type the wrapper places")
		assert.Equal(t, []map[string]any{{"id": ids}}, cancellations(), "CancelBatchOrders should send every order in one request")
	})
	t.Run("an order of each asset with each type the wrapper places", func(t *testing.T) {
		t.Parallel()
		ex, cancellations := newCancelTestExchange(t, nil, nil)
		assets := slices.Concat([]asset.Item{asset.Empty}, testOrderAssets)
		orderTypes := slices.Concat([]order.Type{order.UnknownType, order.AnyType}, testOrderTypes)
		cancels := make([]order.Cancel, 0, len(assets)*len(orderTypes)+1)
		for _, a := range assets {
			for _, orderType := range orderTypes {
				cancels = append(cancels, order.Cancel{AssetType: a, Type: orderType})
			}
		}
		cancels = append(cancels, order.Cancel{
			Exchange: ex.Name, ClientOrderID: "1678987199446", AccountID: "1", ClientID: "2", Type: order.Limit, Side: order.Sell, AssetType: asset.Spot,
			Pair: currency.NewBTCUSD(), MarginType: margin.Isolated, TimeInForce: order.GoodTillCancel,
		})
		ids := make([]any, len(cancels))
		for i := range cancels {
			cancels[i].OrderID = strconv.Itoa(1747566428 + i)
			ids[i] = float64(1747566428 + i)
		}
		_, err := ex.CancelBatchOrders(t.Context(), cancels)
		require.NoError(t, err, "CancelBatchOrders must accept an order of each asset with each type the wrapper places")
		assert.Equal(t, []map[string]any{{"id": ids}}, cancellations(), "CancelBatchOrders should send every order in one request")
	})
	for _, a := range append(asset.Supported(), asset.All, asset.All+1) {
		if slices.Contains(testOrderAssets, a) {
			continue
		}
		t.Run("refuses "+cmp.Or(a.String(), "an undefined asset"), func(t *testing.T) {
			t.Parallel()
			ex := newRefusingTestExchange(t)
			for _, tc := range []cancelCase{
				{name: "the asset alone", c: order.Cancel{OrderID: "1747566429", AssetType: a}},
				{name: "any side and type", c: order.Cancel{OrderID: "1747566429", AssetType: a, Side: order.AnySide, Type: order.AnyType}},
				{name: "a USDT margined contract", c: order.Cancel{OrderID: "1747566429", AssetType: a, Pair: testDerivativePair}},
				{name: "a coin margined contract", c: order.Cancel{OrderID: "1747566429", AssetType: a, Pair: testCoinMarginedPair}},
				{name: "a pair without a quote", c: order.Cancel{OrderID: "1747566429", AssetType: a, Pair: currency.NewPair(currency.USD, currency.EMPTYCODE)}},
				{name: "every field set", c: order.Cancel{
					Exchange: ex.Name, OrderID: "1747566429", ClientOrderID: "1678987199446", AccountID: "1", ClientID: "2", Type: order.Limit, Side: order.Sell,
					AssetType: a, Pair: currency.NewBTCUSD(), MarginType: margin.Isolated, TimeInForce: order.GoodTillCancel,
				}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					for _, batch := range refusedCancelBatches(&tc.c, &order.Cancel{OrderID: "1747566428", AssetType: asset.Spot}) {
						t.Run(batch.name, func(t *testing.T) {
							t.Parallel()
							resp, err := ex.CancelBatchOrders(t.Context(), batch.cancels)
							assert.ErrorIsf(t, err, asset.ErrNotSupported, "CancelBatchOrders should refuse an order of asset %q on pair %s", a, tc.c.Pair)
							assert.Nilf(t, resp, "CancelBatchOrders should return no response when it refuses an order of asset %q", a)
						})
					}
				})
			}
		})
	}
	for _, orderType := range testOtherOrderTypes() {
		t.Run("refuses "+testOrderTypeName(orderType), func(t *testing.T) {
			t.Parallel()
			ex := newRefusingTestExchange(t)
			assets := slices.Concat([]asset.Item{asset.Empty}, testOrderAssets)
			sides := []order.Side{order.UnknownSide, order.AnySide, order.Buy, order.Sell, order.Bid, order.Ask, order.Long, order.Short}
			cancels := make([]cancelCase, 0, 2*len(assets)*len(sides)+1)
			cancels = append(cancels, cancelCase{name: "every field set", c: order.Cancel{
				Exchange: ex.Name, OrderID: "1747566429", ClientOrderID: "1678987199446", AccountID: "1", ClientID: "2", Type: orderType, Side: order.Sell,
				AssetType: asset.Spot, Pair: currency.NewBTCUSD(), MarginType: margin.Isolated, TimeInForce: order.GoodTillCancel,
			}})
			for _, a := range assets {
				for _, side := range sides {
					cancels = append(cancels, newCancelCase(&order.Cancel{OrderID: "1747566429", AssetType: a, Side: side, Type: orderType}))
					if p, ok := testOrderAssetPairs[a]; ok {
						cancels = append(cancels, newCancelCase(&order.Cancel{OrderID: "1747566429", AssetType: a, Pair: p, Side: side, Type: orderType}))
					}
				}
			}
			// Serial, as the types' cases number tens of thousands, and parallel ones would each hold a goroutine until they run
			for _, tc := range cancels {
				t.Run(tc.name, func(t *testing.T) {
					for _, batch := range refusedCancelBatches(&tc.c, &order.Cancel{OrderID: "1747566428", AssetType: asset.Spot, Type: order.Limit}) {
						t.Run(batch.name, func(t *testing.T) {
							resp, err := ex.CancelBatchOrders(t.Context(), batch.cancels)
							assert.ErrorIsf(t, err, order.ErrUnsupportedOrderType, "CancelBatchOrders should refuse an order of type %s and asset %q on pair %s and side %s", orderType, tc.c.AssetType, tc.c.Pair, tc.c.Side)
							assert.Nilf(t, resp, "CancelBatchOrders should return no response when it refuses an order of type %s", orderType)
						})
					}
				})
			}
		})
	}
	t.Run("refuses with the websocket connected", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the websocket would connect to Bitfinex")
		}
		ex := newRefusingTestExchange(t)
		venue := connectLoggedInTestExchange(t, ex)
		_, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "1747566428", AssetType: asset.MarginFunding}})
		assert.ErrorIs(t, err, asset.ErrNotSupported, "CancelBatchOrders should refuse an order of margin funding with the websocket connected")
		_, err = ex.CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "1747566428", AssetType: asset.Spot, Type: order.OCO}})
		assert.ErrorIs(t, err, order.ErrUnsupportedOrderType, "CancelBatchOrders should refuse an OCO order with the websocket connected")
		assertNoWebsocketInputs(t, venue, "CancelBatchOrders")
	})
	t.Run("orders cancelled", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		if !mockTests || e.HTTPRecording || ex.HTTPRecording {
			t.Skip("The recorded orders are not the account's, so Bitfinex would refuse to cancel them")
		}
		resp, err := ex.CancelBatchOrders(t.Context(), spotCancels(testWrapperOrderID, "1747566429"))
		require.NoError(t, err, "CancelBatchOrders must not error")
		exp := map[string]string{testWrapperOrderID: order.PendingCancel.String(), "1747566429": order.UnknownStatus.String()}
		assert.Equal(t, exp, resp.Status, "CancelBatchOrders should report the order Bitfinex accepted pending cancellation until it closes, and the one it did not report unknown")
	})
	// Cancel Orders (multiple) names only the orders it cancels, so a cancellation of orders Bitfinex does not know is
	// expected to succeed naming none, which is not verified live
	t.Run("orders Bitfinex does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		var ex *Exchange
		if mockTests {
			ex = newRequestCheckExchange(t, http.StatusOK, noOrdersCancelled, `POST /v2/auth/w/order/cancel/multi {"id":[4503599627370496,4503599627370497]}`)
		} else {
			ex = newWrapperTestExchange(t)
		}
		ids := []string{strconv.FormatUint(liveForeignID, 10), strconv.FormatUint(liveForeignID+1, 10)}
		resp, err := ex.CancelBatchOrders(t.Context(), spotCancels(ids...))
		require.NoError(t, err, "CancelBatchOrders must not error for orders Bitfinex does not know")
		exp := map[string]string{ids[0]: order.UnknownStatus.String(), ids[1]: order.UnknownStatus.String()}
		assert.Equal(t, exp, resp.Status, "CancelBatchOrders should report orders Bitfinex does not know unknown, as its reply names neither")
	})
}

// spotCancels returns cancellations of BTCUSD spot orders with the IDs given
func spotCancels(ids ...string) []order.Cancel {
	cancels := make([]order.Cancel, len(ids))
	for i := range ids {
		cancels[i] = order.Cancel{OrderID: ids[i], AssetType: asset.Spot, Pair: currency.NewBTCUSD()}
	}
	return cancels
}

// newCancelTestExchange returns an exchange whose open orders are those given, and whose cancellations Bitfinex
// answers naming those replied, and the cancellations it sends, decoded, in the order sent
func newCancelTestExchange(t *testing.T, open, replied []testOrderRecord) (ex *Exchange, cancellations func() []map[string]any) {
	t.Helper()
	var mu sync.Mutex
	var sent []map[string]any
	ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body string
		switch {
		case r.URL.Path == "/v2/auth/r/orders":
			body = testOrderRecords(open)
		case strings.HasPrefix(r.URL.Path, "/v2/auth/r/orders/"):
			symbol := strings.TrimPrefix(r.URL.Path, "/v2/auth/r/orders/")
			body = testOrderRecords(slices.DeleteFunc(slices.Clone(open), func(o testOrderRecord) bool { return o.symbol != symbol }))
		case r.URL.Path == "/v2/auth/w/order/cancel/multi":
			var req map[string]any
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req), "Decoding the cancellation should not error") {
				http.Error(w, "undecodable", http.StatusBadRequest)
				return
			}
			mu.Lock()
			sent = append(sent, req)
			mu.Unlock()
			body = `[1678987199,"oc_multi-req",null,null,` + testOrderRecords(replied) + `,null,"SUCCESS","Submitting order cancellations."]`
		default:
			http.Error(w, "unexpected path", http.StatusNotFound)
			assert.Failf(t, "the test server should receive only the requests expected", "%s %s", r.Method, r.URL.Path)
			return
		}
		_, err := w.Write([]byte(body))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	return ex, func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(sent)
	}
}

// newRefusingTestExchange returns an exchange whose test server fails the test on any request, for calls that must send
// none
func newRefusingTestExchange(t *testing.T) *Exchange {
	t.Helper()
	return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Failf(t, "the test server should receive no request", "%s %s", r.Method, r.URL.Path)
		http.Error(w, "unexpected request", http.StatusBadRequest)
	}))
}

// cancelCase is a cancellation a test sends, under the name of its subtest
type cancelCase struct {
	name string
	c    order.Cancel
}

// newCancelCase returns a cancellation named by its asset, side and pair
func newCancelCase(c *order.Cancel) cancelCase {
	name := cmp.Or(c.AssetType.String(), "no asset") + ", side " + c.Side.String()
	if !c.Pair.IsEmpty() {
		name += ", pair " + c.Pair.String()
	}
	return cancelCase{name: name, c: *c}
}

// cancelBatchCase is a batch of cancellations a test sends, under the name of its shape
type cancelBatchCase struct {
	name    string
	cancels []order.Cancel
}

// refusedCancelBatches returns batches holding a cancellation CancelBatchOrders refuses: alone, beside valid ones, and
// after a valid one whose order ID it shares
func refusedCancelBatches(refused, valid *order.Cancel) []cancelBatchCase {
	sameID := *refused
	sameID.OrderID = valid.OrderID
	return []cancelBatchCase{
		{name: "in a batch of its own", cancels: []order.Cancel{*refused}},
		{name: "after a valid one", cancels: []order.Cancel{*valid, *refused}},
		{name: "before a valid one", cancels: []order.Cancel{*refused, *valid}},
		{name: "between valid ones", cancels: []order.Cancel{*valid, *refused, *valid}},
		{name: "after a valid one with its order ID", cancels: []order.Cancel{*valid, sameID}},
	}
}

// assertNoWebsocketInputs checks that the mock websocket received no input request of any type
func assertNoWebsocketInputs(t *testing.T, venue *websocketVenue, caller string) {
	t.Helper()
	for _, input := range []string{wsOrderNew, wsOrderUpdate, wsOrderCancel, wsOrderCancelMulti, wsFundingOfferNew, wsFundingOfferCancel, wsCalc} {
		assert.Emptyf(t, venue.inputs(input), "%s should send no %s input through the websocket for what it refuses", caller, input)
	}
}

func TestSubmitOrderCancellations(t *testing.T) {
	// Not parallel, as other tests sharing the CPU could push it past its time limits
	spot := testOrderRecord{id: 1747566428, symbol: "tBTCUSD", orderType: "EXCHANGE LIMIT", status: "ACTIVE", amount: 0.1, original: 0.1, price: 10000}
	margined := testOrderRecord{id: 1747566431, symbol: "tETHUSD", orderType: "LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 2000}
	// Bitfinex replies with the orders it accepted for cancellation still active
	ex, cancellations := newCancelTestExchange(t, nil, []testOrderRecord{spot, margined})
	got, err := ex.submitOrderCancellations(t.Context(), &CancelOrdersRequest{All: true}, nil)
	require.NoError(t, err, "submitOrderCancellations must not error")
	assert.Equal(t, map[string]string{"1747566428": order.PendingCancel.String(), "1747566431": order.PendingCancel.String()}, got, "submitOrderCancellations should report the orders Bitfinex accepted pending cancellation")
	assert.Equal(t, []map[string]any{{"all": 1.0}}, cancellations(), "submitOrderCancellations should send the request it is given")

	_, err = newResponseServerExchange(t, `["error",10001,"cancel: invalid"]`).submitOrderCancellations(t.Context(), &CancelOrdersRequest{IDs: []uint64{1}}, []uint64{1})
	var apiErr *APIError
	assert.ErrorAs(t, err, &apiErr, "submitOrderCancellations should return the error Bitfinex reports")

	for name, req := range map[string]*CancelOrdersRequest{"every order": {All: true}, "orders by their IDs": {IDs: []uint64{1}}} {
		t.Run("a rate limit refusal cancelling "+name, func(t *testing.T) {
			var cancels atomic.Int64
			limited := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				// Only the first request is refused, so a repeat of it would succeed
				if cancels.Add(1) > 1 {
					_, err := w.Write([]byte(`[1678987199,"oc_multi-req",null,null,[],null,"SUCCESS","Submitting order cancellations."]`))
					assert.NoError(t, err, "Writing the response should not error")
					return
				}
				w.WriteHeader(http.StatusTooManyRequests)
			}))
			_, err := limited.submitOrderCancellations(t.Context(), req, req.IDs)
			assert.ErrorIsf(t, err, request.ErrAuthRequestFailed, "submitOrderCancellations should return a rate limit refusal cancelling %s", name)
			assert.Equalf(t, int64(1), cancels.Load(), "submitOrderCancellations should send a request cancelling %s once, as a repeat of one cancelling every order would reach an order placed since", name)
		})
	}

	t.Run("the second order alone accepted", func(t *testing.T) {
		ids := []uint64{1747566429, 1747566428}
		ex, _ := newCancelTestExchange(t, nil, []testOrderRecord{spot})
		statuses, err := ex.submitOrderCancellations(t.Context(), &CancelOrdersRequest{IDs: ids}, ids)
		require.NoError(t, err, "submitOrderCancellations must not error")
		assert.Equal(t, map[string]string{"1747566429": order.UnknownStatus.String(), "1747566428": order.PendingCancel.String()}, statuses, "submitOrderCancellations should report the order Bitfinex's reply names pending cancellation, wherever the request lists it")
	})

	if !mockTests {
		return
	}
	wsEx, wsCancellations := newCancelTestExchange(t, nil, []testOrderRecord{spot})
	venue := connectLoggedInTestExchange(t, wsEx)
	ids := []uint64{1747566428, 1747566429}
	got, err = wsEx.submitOrderCancellations(t.Context(), &CancelOrdersRequest{IDs: ids}, ids)
	require.NoError(t, err, "submitOrderCancellations must not error with the websocket connected")
	assert.Equal(t, map[string]string{"1747566428": order.PendingCancel.String(), "1747566429": order.UnknownStatus.String()}, got, "submitOrderCancellations should report an order Bitfinex's reply leaves out unknown")
	assert.Equal(t, []map[string]any{{"id": []any{1747566428.0, 1747566429.0}}}, wsCancellations(), "submitOrderCancellations should send the request over REST with the websocket connected")
	assert.Empty(t, venue.inputs(wsOrderCancelMulti), "submitOrderCancellations should send nothing through the websocket, where a late notification would answer the next request")
	_, err = wsEx.submitOrderCancellations(t.Context(), &CancelOrdersRequest{}, nil)
	assert.ErrorIs(t, err, errOrdersToCancelRequired, "submitOrderCancellations should return the cancellation's error with the websocket connected")
}

func TestCancelAllOrders(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	t.Run("by side and type", func(t *testing.T) {
		t.Parallel()
		buy := testOrderRecord{id: 101, symbol: "tBTCUSD", orderType: "EXCHANGE LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 100}
		sell := testOrderRecord{id: 102, symbol: "tBTCUSD", orderType: "EXCHANGE LIMIT", status: "ACTIVE", amount: -1, original: -1, price: 120}
		stop := testOrderRecord{id: 103, symbol: "tBTCUSD", orderType: "EXCHANGE STOP", status: "ACTIVE", amount: 1, original: 1, price: 130}
		margined := testOrderRecord{id: 104, symbol: "tETHUSD", orderType: "LIMIT", status: "ACTIVE", amount: -1, original: -1, price: 200}
		stopLimit := testOrderRecord{id: 105, symbol: "tBTCUSD", orderType: "EXCHANGE STOP LIMIT", status: "ACTIVE", amount: -1, original: -1, price: 90, auxiliaryLimit: 85}
		spotPair := currency.NewBTCUSD()
		for _, tc := range []struct {
			name string
			c    order.Cancel
			exp  []testOrderRecord
		}{
			{name: "buys", c: order.Cancel{AssetType: asset.Spot, Side: order.Buy}, exp: []testOrderRecord{buy, stop}},
			{name: "bids", c: order.Cancel{AssetType: asset.Spot, Side: order.Bid}, exp: []testOrderRecord{buy, stop}},
			{name: "longs", c: order.Cancel{AssetType: asset.Spot, Side: order.Long}, exp: []testOrderRecord{buy, stop}},
			{name: "sells", c: order.Cancel{AssetType: asset.Spot, Side: order.Sell}, exp: []testOrderRecord{sell, stopLimit}},
			{name: "asks", c: order.Cancel{AssetType: asset.Spot, Side: order.Ask}, exp: []testOrderRecord{sell, stopLimit}},
			{name: "shorts", c: order.Cancel{AssetType: asset.Spot, Side: order.Short}, exp: []testOrderRecord{sell, stopLimit}},
			{name: "any side", c: order.Cancel{AssetType: asset.Spot, Side: order.AnySide}, exp: []testOrderRecord{buy, sell, stop, stopLimit}},
			{name: "limit orders", c: order.Cancel{AssetType: asset.Spot, Type: order.Limit}, exp: []testOrderRecord{buy, sell}},
			{name: "stop orders", c: order.Cancel{AssetType: asset.Spot, Type: order.Stop}, exp: []testOrderRecord{stop}},
			{name: "stop limit orders", c: order.Cancel{AssetType: asset.Spot, Type: order.StopLimit}, exp: []testOrderRecord{stopLimit}},
			{name: "any type", c: order.Cancel{AssetType: asset.Spot, Type: order.AnyType}, exp: []testOrderRecord{buy, sell, stop, stopLimit}},
			{name: "a side and type", c: order.Cancel{AssetType: asset.Spot, Side: order.Buy, Type: order.Limit}, exp: []testOrderRecord{buy}},
			{name: "bids of a type", c: order.Cancel{AssetType: asset.Spot, Side: order.Bid, Type: order.Limit}, exp: []testOrderRecord{buy}},
			{name: "asks of a type", c: order.Cancel{AssetType: asset.Spot, Side: order.Ask, Type: order.Limit}, exp: []testOrderRecord{sell}},
			{name: "longs of a type", c: order.Cancel{AssetType: asset.Spot, Side: order.Long, Type: order.Limit}, exp: []testOrderRecord{buy}},
			{name: "shorts of a type", c: order.Cancel{AssetType: asset.Spot, Side: order.Short, Type: order.Limit}, exp: []testOrderRecord{sell}},
			{name: "a side of a pair", c: order.Cancel{AssetType: asset.Spot, Pair: spotPair, Side: order.Sell}, exp: []testOrderRecord{sell, stopLimit}},
			{name: "a type of a pair", c: order.Cancel{AssetType: asset.Spot, Pair: spotPair, Type: order.Stop}, exp: []testOrderRecord{stop}},
			{name: "a side of every asset", c: order.Cancel{AssetType: asset.All, Side: order.Sell}, exp: []testOrderRecord{sell, margined, stopLimit}},
			{name: "a side with no asset", c: order.Cancel{Side: order.Sell}, exp: []testOrderRecord{sell, margined, stopLimit}},
			{name: "a type of every asset", c: order.Cancel{AssetType: asset.All, Type: order.Limit}, exp: []testOrderRecord{buy, sell, margined}},
			{name: "a type with no asset", c: order.Cancel{Type: order.Stop}, exp: []testOrderRecord{stop}},
			{name: "a side and type matching nothing", c: order.Cancel{AssetType: asset.Spot, Side: order.Sell, Type: order.Stop}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, cancellations := newCancelTestExchange(t, []testOrderRecord{buy, sell, stop, margined, stopLimit}, tc.exp)
				resp, err := ex.CancelAllOrders(t.Context(), &tc.c)
				require.NoError(t, err, "CancelAllOrders must not error")
				status := map[string]string{}
				var ids []any
				for i := range tc.exp {
					status[strconv.FormatUint(tc.exp[i].id, 10)] = order.PendingCancel.String()
					ids = append(ids, float64(tc.exp[i].id))
				}
				assert.Equal(t, status, resp.Status, "CancelAllOrders should report the orders of the side and type asked for")
				if len(ids) == 0 {
					assert.Empty(t, cancellations(), "CancelAllOrders should send no cancellation when nothing matches")
					return
				}
				assert.Equal(t, []map[string]any{{"id": ids}}, cancellations(), "CancelAllOrders should cancel only the orders of the side and type asked for, by their IDs")
			})
		}
		refused, cancellations := newCancelTestExchange(t, []testOrderRecord{buy}, []testOrderRecord{buy})
		_, err := refused.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot, Side: order.ClosePosition})
		assert.ErrorIs(t, err, order.ErrSideIsInvalid, "CancelAllOrders should refuse a side no order has")
		assert.Empty(t, cancellations(), "CancelAllOrders should cancel nothing for a side it refuses")
	})

	// Beside the scenario above, as when it was a test of its own
	t.Run("cancellations", func(t *testing.T) {
		t.Parallel()
		spot := testOrderRecord{id: 1747566428, symbol: "tBTCUSD", orderType: "EXCHANGE LIMIT", status: "ACTIVE", amount: 0.1, original: 0.1, price: 10000}
		derivative := testOrderRecord{id: 1747566430, symbol: "tBTCF0:USTF0", orderType: "LIMIT", status: "ACTIVE", amount: 0.002, original: 0.002, price: 70000, meta: `{"$F33":20}`}
		late := testOrderRecord{id: 1747566431, symbol: "tETHUSD", orderType: "LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 2000}
		sell := testOrderRecord{id: 1747566432, symbol: "tBTCUSD", orderType: "EXCHANGE LIMIT", status: "ACTIVE", amount: -0.1, original: -0.1, price: 11000}
		stop := testOrderRecord{id: 1747566433, symbol: "tBTCUSD", orderType: "EXCHANGE STOP", status: "ACTIVE", amount: 0.1, original: 0.1, price: 12000}
		trailing := testOrderRecord{id: 1747566434, symbol: "tBTCUSD", orderType: "EXCHANGE TRAILING STOP", status: "ACTIVE", amount: -0.1, original: -0.1, price: 9000}
		pending, unknown := order.PendingCancel.String(), order.UnknownStatus.String()
		for _, tc := range []struct {
			name          string
			c             *order.Cancel
			open, replied []testOrderRecord
			exp           map[string]string
			expSent       []map[string]any
		}{
			{
				// As the cancel all orders RPC calls it; every order the reply names is reported
				name: "nil", open: []testOrderRecord{spot, derivative}, replied: []testOrderRecord{spot, derivative, late},
				exp: map[string]string{"1747566428": pending, "1747566430": pending, "1747566431": pending}, expSent: []map[string]any{{"all": 1.0}},
			},
			{
				name: "empty, an order left out of the reply", c: &order.Cancel{}, open: []testOrderRecord{spot, derivative}, replied: []testOrderRecord{spot},
				exp: map[string]string{"1747566428": pending}, expSent: []map[string]any{{"all": 1.0}},
			},
			{name: "empty, nothing open", c: &order.Cancel{}, exp: map[string]string{}, expSent: []map[string]any{{"all": 1.0}}},
			{
				name: "every asset", c: &order.Cancel{AssetType: asset.All}, open: []testOrderRecord{spot, derivative}, replied: []testOrderRecord{spot, derivative},
				exp: map[string]string{"1747566428": pending, "1747566430": pending}, expSent: []map[string]any{{"all": 1.0}},
			},
			{
				name: "any side and type of every asset", c: &order.Cancel{AssetType: asset.All, Side: order.AnySide, Type: order.AnyType}, open: []testOrderRecord{spot, derivative},
				replied: []testOrderRecord{spot, derivative, late}, exp: map[string]string{"1747566428": pending, "1747566430": pending, "1747566431": pending},
				expSent: []map[string]any{{"all": 1.0}},
			},
			{
				name: "trailing stops with no asset", c: &order.Cancel{Type: order.TrailingStop}, open: []testOrderRecord{spot, trailing},
				replied: []testOrderRecord{trailing}, exp: map[string]string{"1747566434": pending}, expSent: []map[string]any{{"id": []any{1747566434.0}}},
			},
			{
				name: "any side and type with no asset", c: &order.Cancel{Side: order.AnySide, Type: order.AnyType}, open: []testOrderRecord{spot, derivative},
				replied: []testOrderRecord{spot, derivative, late}, exp: map[string]string{"1747566428": pending, "1747566430": pending, "1747566431": pending},
				expSent: []map[string]any{{"all": 1.0}},
			},
			{
				name: "any side with no asset", c: &order.Cancel{Side: order.AnySide}, open: []testOrderRecord{spot, derivative},
				replied: []testOrderRecord{spot, derivative, late}, exp: map[string]string{"1747566428": pending, "1747566430": pending, "1747566431": pending},
				expSent: []map[string]any{{"all": 1.0}},
			},
			{
				name: "any type with no asset", c: &order.Cancel{Type: order.AnyType}, open: []testOrderRecord{spot, derivative},
				replied: []testOrderRecord{spot, derivative, late}, exp: map[string]string{"1747566428": pending, "1747566430": pending, "1747566431": pending},
				expSent: []map[string]any{{"all": 1.0}},
			},
			{
				name: "a side of any type with no asset", c: &order.Cancel{Side: order.Sell, Type: order.AnyType}, open: []testOrderRecord{spot, sell},
				replied: []testOrderRecord{sell}, exp: map[string]string{"1747566432": pending}, expSent: []map[string]any{{"id": []any{1747566432.0}}},
			},
			{
				name: "a type on any side with no asset", c: &order.Cancel{Side: order.AnySide, Type: order.Stop}, open: []testOrderRecord{spot, stop},
				replied: []testOrderRecord{stop}, exp: map[string]string{"1747566433": pending}, expSent: []map[string]any{{"id": []any{1747566433.0}}},
			},
			{
				// The side or type asked for holds even when every listed order has it, as an order placed after the listing may not
				name: "a side every open order is of", c: &order.Cancel{Side: order.Sell}, open: []testOrderRecord{sell},
				replied: []testOrderRecord{sell}, exp: map[string]string{"1747566432": pending}, expSent: []map[string]any{{"id": []any{1747566432.0}}},
			},
			{
				name: "a type every open order is of", c: &order.Cancel{Type: order.Stop}, open: []testOrderRecord{stop},
				replied: []testOrderRecord{stop}, exp: map[string]string{"1747566433": pending}, expSent: []map[string]any{{"id": []any{1747566433.0}}},
			},
			{
				name: "an asset", c: &order.Cancel{AssetType: asset.Spot}, open: []testOrderRecord{spot, derivative}, replied: []testOrderRecord{spot},
				exp: map[string]string{"1747566428": pending}, expSent: []map[string]any{{"id": []any{1747566428.0}}},
			},
			{
				name: "a pair", c: &order.Cancel{AssetType: asset.USDTMarginedFutures, Pair: testDerivativePair}, open: []testOrderRecord{spot, derivative},
				replied: []testOrderRecord{derivative}, exp: map[string]string{"1747566430": pending}, expSent: []map[string]any{{"id": []any{1747566430.0}}},
			},
			{
				name: "an asset, the reply naming none of its orders", c: &order.Cancel{AssetType: asset.Spot}, open: []testOrderRecord{spot, derivative},
				exp: map[string]string{"1747566428": unknown}, expSent: []map[string]any{{"id": []any{1747566428.0}}},
			},
			{name: "an asset with nothing open", c: &order.Cancel{AssetType: asset.Margin}, open: []testOrderRecord{spot, derivative}, exp: map[string]string{}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, cancellations := newCancelTestExchange(t, tc.open, tc.replied)
				resp, err := ex.CancelAllOrders(t.Context(), tc.c)
				require.NoError(t, err, "CancelAllOrders must not error")
				assert.Equal(t, tc.exp, resp.Status, "CancelAllOrders should report the orders Bitfinex accepted pending cancellation, and any cancelled by ID that it left out unknown")
				assert.Equal(t, tc.expSent, cancellations(), "CancelAllOrders should cancel every open order through Bitfinex's own cancellation of them all, and an asset's or pair's by their IDs")
			})
		}
		for _, connected := range []bool{false, true} {
			for name, c := range map[string]*order.Cancel{"nil": nil, "every asset": {AssetType: asset.All}, "any side and type": {Side: order.AnySide, Type: order.AnyType}} {
				t.Run("the open orders can't be listed, websocket connected "+strconv.FormatBool(connected)+", "+name, func(t *testing.T) {
					t.Parallel()
					if connected && !mockTests {
						t.Skip("the websocket would connect to Bitfinex")
					}
					ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if r.URL.Path != "/v2/auth/w/order/cancel/multi" {
							http.Error(w, `["error",10001,"orders: invalid"]`, http.StatusInternalServerError)
							return
						}
						_, err := w.Write([]byte(`[1678987199,"oc_multi-req",null,null,` + testOrderRecords([]testOrderRecord{spot}) + `,null,"SUCCESS","Submitting 1 order cancellations."]`))
						assert.NoError(t, err, "Writing the response should not error")
					}))
					if connected {
						connectLoggedInTestExchange(t, ex)
					}
					resp, err := ex.CancelAllOrders(t.Context(), c)
					require.NoError(t, err, "CancelAllOrders must cancel every order when Bitfinex refuses to list the open ones")
					assert.Equal(t, map[string]string{"1747566428": pending}, resp.Status, "CancelAllOrders should report the order the reply names")
				})
			}
		}
		var requests atomic.Int64
		refusing := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			_, err := w.Write([]byte(`["error",10001,"orders: invalid"]`))
			assert.NoError(t, err, "Writing the response should not error")
		}))
		_, err := refusing.CancelAllOrders(t.Context(), nil)
		var apiErr *APIError
		assert.ErrorAs(t, err, &apiErr, "CancelAllOrders should return the error Bitfinex refuses the cancellation of every order with")
		assert.EqualValues(t, 1, requests.Load(), "CancelAllOrders should send the cancellation of every order once, as a repeat would reach an order placed since")
		_, err = refusing.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot})
		assert.ErrorAs(t, err, &apiErr, "CancelAllOrders should return the error Bitfinex reports listing the open orders")
		t.Run("an asset's orders, whose cancellation is refused", func(t *testing.T) {
			t.Parallel()
			_, err := newPathResponseServerExchange(t, map[string]string{
				"/v2/auth/r/orders":             testOrderRecords([]testOrderRecord{spot}),
				"/v2/auth/w/order/cancel/multi": `["error",10001,"orders: invalid"]`,
			}).CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot})
			var apiErr *APIError
			assert.ErrorAs(t, err, &apiErr, "CancelAllOrders should return the error Bitfinex refuses the cancellation with")
		})
		unnumbered, _ := newCancelTestExchange(t, []testOrderRecord{{symbol: "tBTCUSD", orderType: "EXCHANGE LIMIT", status: "ACTIVE", amount: 0.1, original: 0.1, price: 10000}}, nil)
		_, err = unnumbered.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot})
		assert.ErrorIs(t, err, errOrderIDRequired, "CancelAllOrders should refuse an open order without an ID")
		refused, cancellations := newCancelTestExchange(t, []testOrderRecord{spot}, []testOrderRecord{spot})
		_, err = refused.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.All + 1})
		assert.ErrorIs(t, err, asset.ErrNotSupported, "CancelAllOrders should refuse an asset that is not one, rather than cancel every order")
		assert.Empty(t, cancellations(), "CancelAllOrders should cancel nothing for an asset it refuses")
		for _, a := range append(asset.Supported(), asset.All+1) {
			if slices.Contains(testOrderAssets, a) {
				continue
			}
			t.Run("refuses "+cmp.Or(a.String(), "an undefined asset"), func(t *testing.T) {
				t.Parallel()
				ex := newRefusingTestExchange(t)
				for _, tc := range []cancelCase{
					{name: "the asset alone", c: order.Cancel{AssetType: a}},
					{name: "any side and type", c: order.Cancel{AssetType: a, Side: order.AnySide, Type: order.AnyType}},
					{name: "a spot pair", c: order.Cancel{AssetType: a, Pair: currency.NewBTCUSD()}},
					{name: "a USDT margined contract", c: order.Cancel{AssetType: a, Pair: testDerivativePair}},
					{name: "a coin margined contract", c: order.Cancel{AssetType: a, Pair: testCoinMarginedPair}},
					{name: "a pair without a quote", c: order.Cancel{AssetType: a, Pair: currency.NewPair(currency.USD, currency.EMPTYCODE)}},
					{name: "every field set", c: order.Cancel{
						Exchange: ex.Name, AccountID: "1", ClientID: "2", Type: order.Limit, Side: order.Sell,
						AssetType: a, MarginType: margin.Isolated, TimeInForce: order.GoodTillCancel,
					}},
				} {
					t.Run(tc.name, func(t *testing.T) {
						t.Parallel()
						_, err := ex.CancelAllOrders(t.Context(), &tc.c)
						assert.ErrorIsf(t, err, asset.ErrNotSupported, "CancelAllOrders should refuse orders of asset %q on pair %s, rather than report nothing to cancel", a, tc.c.Pair)
					})
				}
			})
		}
		for _, orderType := range testOtherOrderTypes() {
			t.Run("refuses "+testOrderTypeName(orderType), func(t *testing.T) {
				t.Parallel()
				ex := newRefusingTestExchange(t)
				assets := slices.Concat([]asset.Item{asset.Empty, asset.All}, testOrderAssets)
				sides := []order.Side{order.UnknownSide, order.AnySide, order.Buy, order.Sell, order.Bid, order.Ask, order.Long, order.Short}
				cancels := make([]cancelCase, 0, 2*len(assets)*len(sides)+1)
				cancels = append(cancels, cancelCase{name: "every field set", c: order.Cancel{
					Exchange: ex.Name, AccountID: "1", ClientID: "2", Type: orderType, Side: order.Sell,
					AssetType: asset.All, Pair: currency.NewBTCUSD(), MarginType: margin.Isolated, TimeInForce: order.GoodTillCancel,
				}})
				for _, a := range assets {
					for _, side := range sides {
						cancels = append(cancels, newCancelCase(&order.Cancel{AssetType: a, Side: side, Type: orderType}))
						if p, ok := testOrderAssetPairs[a]; ok {
							cancels = append(cancels, newCancelCase(&order.Cancel{AssetType: a, Pair: p, Side: side, Type: orderType}))
						}
					}
				}
				// Serial, as the types' cases number thousands, and parallel ones would each hold a goroutine until they run
				for _, tc := range cancels {
					t.Run(tc.name, func(t *testing.T) {
						_, err := ex.CancelAllOrders(t.Context(), &tc.c)
						assert.ErrorIsf(t, err, order.ErrUnsupportedOrderType, "CancelAllOrders should refuse %s orders of asset %q on pair %s and side %s, rather than report nothing to cancel", orderType, tc.c.AssetType, tc.c.Pair, tc.c.Side)
					})
				}
			})
		}
		for _, orderType := range slices.Concat(testOrderTypes, []order.Type{order.AnyType}) {
			t.Run("takes "+orderType.String(), func(t *testing.T) {
				t.Parallel()
				ex, cancellations := newCancelTestExchange(t, nil, nil)
				// The cases share ex, and the check after them reads the cancellations they sent
				for _, a := range testOrderAssets {
					t.Run(a.String(), func(t *testing.T) {
						resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: a, Type: orderType})
						require.NoErrorf(t, err, "CancelAllOrders must take %s orders of asset %s", orderType, a)
						assert.Emptyf(t, resp.Status, "CancelAllOrders should report no %s order of asset %s with none open", orderType, a)
					})
				}
				assert.Emptyf(t, cancellations(), "CancelAllOrders should send no cancellation with no %s order open", orderType)
			})
		}
		t.Run("refuses with the websocket connected", func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				t.Skip("the websocket would connect to Bitfinex")
			}
			ex := newRefusingTestExchange(t)
			venue := connectLoggedInTestExchange(t, ex)
			_, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.MarginFunding})
			assert.ErrorIs(t, err, asset.ErrNotSupported, "CancelAllOrders should refuse orders of margin funding with the websocket connected")
			_, err = ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot, Type: order.OCO})
			assert.ErrorIs(t, err, order.ErrUnsupportedOrderType, "CancelAllOrders should refuse OCO orders with the websocket connected")
			assertNoWebsocketInputs(t, venue, "CancelAllOrders")
		})
		t.Run("refuses an order ID, time in force or margin type", func(t *testing.T) {
			t.Parallel()
			tifs := []struct {
				name string
				tif  order.TimeInForce
			}{
				{name: "good till cancelled", tif: order.GoodTillCancel},
				{name: "post only", tif: order.PostOnly},
				{name: "good till time", tif: order.GoodTillTime},
				{name: "good till day", tif: order.GoodTillDay},
				{name: "good till day and good till time", tif: order.GoodTillDay | order.GoodTillTime},
				{name: "good till crossing", tif: order.GoodTillCrossing},
				{name: "immediate or cancel", tif: order.ImmediateOrCancel},
				{name: "fill or kill", tif: order.FillOrKill},
				{name: "stop or reduce", tif: order.StopOrReduce},
				{name: "post only and good till time", tif: order.PostOnly | order.GoodTillTime},
				{name: "immediate or cancel and post only", tif: order.ImmediateOrCancel | order.PostOnly},
				{name: "an undefined time in force below good till cancelled", tif: order.TimeInForce(1)},
				{name: "an undefined time in force", tif: order.TimeInForce(1 << 15)},
			}
			margins := []struct {
				name       string
				marginType margin.Type
			}{
				{name: "isolated", marginType: margin.Isolated},
				{name: "multi", marginType: margin.Multi},
				{name: "no margin", marginType: margin.NoMargin},
				{name: "spot isolated", marginType: margin.SpotIsolated},
				{name: "unknown", marginType: margin.Unknown},
				{name: "isolated and multi", marginType: margin.Isolated | margin.Multi},
				{name: "an undefined margin type", marginType: margin.Type(1 << 7)},
			}
			sides := []struct {
				name string
				side order.Side
			}{
				{name: "no side", side: order.UnknownSide},
				{name: "any side", side: order.AnySide},
				{name: "buy", side: order.Buy},
				{name: "bid", side: order.Bid},
				{name: "long", side: order.Long},
				{name: "sell", side: order.Sell},
				{name: "ask", side: order.Ask},
				{name: "short", side: order.Short},
				{name: "sell and ask", side: order.Sell | order.Ask},
				{name: "buy and long", side: order.Buy | order.Long},
			}
			orderTypes := []order.Type{order.UnknownType, order.AnyType, order.Limit, order.Market, order.Stop, order.StopLimit, order.TrailingStop}
			type refusalCase struct {
				name string
				c    order.Cancel
				err  error
			}
			var cases []refusalCase
			// refusals adds c with a time in force and with a margin type, which CancelAllOrders refuses whatever else it names
			refusals := func(name string, c order.Cancel) {
				withTIF, withMargin := c, c
				withTIF.TimeInForce, withMargin.MarginType = order.PostOnly, margin.Isolated
				cases = append(cases,
					refusalCase{name: name + ", time in force post only", c: withTIF, err: order.ErrUnsupportedTimeInForce},
					refusalCase{name: name + ", margin type isolated", c: withMargin, err: margin.ErrMarginTypeUnsupported})
			}
			longSymbolPair := currency.NewPair(currency.DOGE, currency.USD)
			for _, a := range slices.Concat([]asset.Item{asset.Empty, asset.All}, testOrderAssets) {
				// Each asset alone and on a pair it trades, spot and margin also on a pair Bitfinex spells with a colon; no
				// asset, or every one, on each of those
				pairs := []currency.Pair{currency.EMPTYPAIR, currency.NewBTCUSD(), longSymbolPair, testDerivativePair, testCoinMarginedPair}
				if p, ok := testOrderAssetPairs[a]; ok {
					pairs = []currency.Pair{currency.EMPTYPAIR, p}
					if !isDerivativeAsset(a) {
						pairs = append(pairs, longSymbolPair)
					}
				}
				for _, p := range pairs {
					name := cmp.Or(a.String(), "no asset")
					if !p.IsEmpty() {
						name += ", pair " + p.String()
					}
					for _, side := range sides {
						for _, orderType := range orderTypes {
							refusals(name+", side "+side.name+", type "+cmp.Or(orderType.String(), "none"), order.Cancel{AssetType: a, Pair: p, Side: side.side, Type: orderType})
						}
					}
					cases = append(cases,
						refusalCase{name: name + ", an order ID", c: order.Cancel{AssetType: a, Pair: p, OrderID: "41"}, err: order.ErrCancelAllByOrderID},
						refusalCase{name: name + ", a client order ID", c: order.Cancel{AssetType: a, Pair: p, ClientOrderID: "941"}, err: order.ErrCancelAllByOrderID},
						refusalCase{name: name + ", both IDs of a limit buy", c: order.Cancel{AssetType: a, Pair: p, Side: order.Buy, Type: order.Limit, OrderID: "41", ClientOrderID: "941"}, err: order.ErrCancelAllByOrderID})
					// Every time in force and margin type, alone and together, with each order type
					for _, orderType := range orderTypes {
						typed := name + ", type " + cmp.Or(orderType.String(), "none")
						for _, tif := range tifs {
							cases = append(cases, refusalCase{name: typed + ", time in force " + tif.name, c: order.Cancel{AssetType: a, Pair: p, Type: orderType, TimeInForce: tif.tif}, err: order.ErrUnsupportedTimeInForce})
						}
						for _, m := range margins {
							cases = append(cases, refusalCase{name: typed + ", margin type " + m.name, c: order.Cancel{AssetType: a, Pair: p, Type: orderType, MarginType: m.marginType}, err: margin.ErrMarginTypeUnsupported})
						}
						cases = append(cases,
							refusalCase{name: typed + ", post only and isolated", c: order.Cancel{AssetType: a, Pair: p, Type: orderType, TimeInForce: order.PostOnly, MarginType: margin.Isolated}, err: order.ErrUnsupportedTimeInForce},
							refusalCase{name: typed + ", good till cancelled and no margin", c: order.Cancel{AssetType: a, Pair: p, Type: orderType, TimeInForce: order.GoodTillCancel, MarginType: margin.NoMargin}, err: order.ErrUnsupportedTimeInForce})
					}
				}
			}
			for _, connected := range []bool{false, true} {
				t.Run("websocket connected "+strconv.FormatBool(connected), func(t *testing.T) {
					t.Parallel()
					if connected && !mockTests {
						t.Skip("the websocket would reach Bitfinex")
					}
					ex := newRefusingTestExchange(t)
					var venue *websocketVenue
					if connected {
						venue = connectLoggedInTestExchange(t, ex)
					}
					// Connected, the cases share the websocket, and the check after them reads every input it received
					for _, tc := range cases {
						t.Run(tc.name, func(t *testing.T) {
							if !connected {
								t.Parallel()
							}
							resp, err := ex.CancelAllOrders(t.Context(), &tc.c)
							assert.ErrorIsf(t, err, tc.err, "CancelAllOrders should refuse %s before reading any order, rather than cancel the orders of every other", tc.name)
							assert.Emptyf(t, resp.Status, "CancelAllOrders should report no cancellation for %s", tc.name)
						})
					}
					if connected {
						assertNoWebsocketInputs(t, venue, "CancelAllOrders")
					}
				})
			}
		})

		t.Run("orders cancelled", func(t *testing.T) {
			t.Parallel()
			ex := newWrapperTestExchange(t)
			if !mockTests || e.HTTPRecording || ex.HTTPRecording {
				t.Skip("The mock's documented open order is not the account's, and a recording would overwrite it")
			}
			resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot, Pair: currency.NewBTCUSD()})
			require.NoError(t, err, "CancelAllOrders must not error")
			assert.Equal(t, map[string]string{testWrapperOrderID: order.PendingCancel.String()}, resp.Status, "CancelAllOrders should report the mock's open spot order pending cancellation until it closes")
		})
		t.Run("live", func(t *testing.T) {
			t.Parallel()
			if mockTests {
				t.Skip("The mock serves the documented open order and its cancellation, which the case above checks and a recording would overwrite")
			}
			sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
			resp, err := newWrapperTestExchange(t).CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot, Pair: currency.NewBTCUSD()})
			require.NoError(t, err, "CancelAllOrders must not error")
			if len(resp.Status) == 0 {
				t.Skip("The account holds no open BTC/USD spot order, so CancelAllOrders sent no cancellation")
			}
			// Logged rather than checked, as another live test's order can close between being listed and being cancelled
			t.Logf("CancelAllOrders reported the statuses %v", resp.Status)
		})
	})

	t.Run("a pair of every asset", func(t *testing.T) {
		t.Parallel()
		testListingPair := currency.NewPair(currency.NewCode("TESTBTCF0"), currency.NewCode("TESTUSDTF0"))
		fourLetterPair := currency.NewPair(currency.DOGE, currency.USD)
		// Each asset a pair trades has a buy and a sell of each type, one of them twice side by side, read in an order its IDs
		// do not sort to, so no order of an asset, side or type goes unread, uncancelled or unfiltered, and none is merged
		// with or reordered past another; ETH-USD's order is on another symbol. Each order's pair, asset, side and type are
		// given beside it rather than read from it, as the wrapper reads them
		open := []struct {
			record testOrderRecord
			pair   currency.Pair
			a      asset.Item
			side   order.Side
			typ    order.Type
		}{
			{testOrderRecord{id: 201, symbol: "tBTCUSD", orderType: "EXCHANGE LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 100}, currency.NewBTCUSD(), asset.Spot, order.Buy, order.Limit},
			{testOrderRecord{id: 230, symbol: "tBTCUSD", orderType: "EXCHANGE LIMIT", status: "ACTIVE", amount: 3, original: 3, price: 95}, currency.NewBTCUSD(), asset.Spot, order.Buy, order.Limit},
			{testOrderRecord{id: 208, symbol: "tBTCUSD", orderType: "EXCHANGE LIMIT", status: "ACTIVE", amount: -2, original: -2, price: 130}, currency.NewBTCUSD(), asset.Spot, order.Sell, order.Limit},
			{testOrderRecord{id: 202, symbol: "tBTCUSD", orderType: "LIMIT", status: "ACTIVE", amount: -1, original: -1, price: 120}, currency.NewBTCUSD(), asset.Margin, order.Sell, order.Limit},
			{testOrderRecord{id: 231, symbol: "tBTCUSD", orderType: "LIMIT", status: "ACTIVE", amount: -3, original: -3, price: 125}, currency.NewBTCUSD(), asset.Margin, order.Sell, order.Limit},
			{testOrderRecord{id: 210, symbol: "tBTCUSD", orderType: "LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 90}, currency.NewBTCUSD(), asset.Margin, order.Buy, order.Limit},
			{testOrderRecord{id: 209, symbol: "tBTCUSD", orderType: "EXCHANGE STOP", status: "ACTIVE", amount: -1, original: -1, price: 80}, currency.NewBTCUSD(), asset.Spot, order.Sell, order.Stop},
			{testOrderRecord{id: 211, symbol: "tBTCUSD", orderType: "STOP", status: "ACTIVE", amount: 1, original: 1, price: 150}, currency.NewBTCUSD(), asset.Margin, order.Buy, order.Stop},
			{testOrderRecord{id: 232, symbol: "tBTCUSD", orderType: "EXCHANGE STOP", status: "ACTIVE", amount: 1, original: 1, price: 160}, currency.NewBTCUSD(), asset.Spot, order.Buy, order.Stop},
			{testOrderRecord{id: 233, symbol: "tBTCUSD", orderType: "STOP", status: "ACTIVE", amount: -1, original: -1, price: 70}, currency.NewBTCUSD(), asset.Margin, order.Sell, order.Stop},
			{testOrderRecord{id: 203, symbol: "tETHUSD", orderType: "LIMIT", status: "ACTIVE", amount: -1, original: -1, price: 200}, currency.NewPair(currency.ETH, currency.USD), asset.Margin, order.Sell, order.Limit},
			{testOrderRecord{id: 234, symbol: "tBTCF0:USTF0", orderType: "LIMIT", status: "ACTIVE", amount: 0.3, original: 0.3, price: 69000, meta: `{"$F33":10}`}, testDerivativePair, asset.USDTMarginedFutures, order.Buy, order.Limit},
			{testOrderRecord{id: 204, symbol: "tBTCF0:USTF0", orderType: "LIMIT", status: "ACTIVE", amount: 0.1, original: 0.1, price: 70000, meta: `{"$F33":10}`}, testDerivativePair, asset.USDTMarginedFutures, order.Buy, order.Limit},
			{testOrderRecord{id: 212, symbol: "tBTCF0:USTF0", orderType: "LIMIT", status: "ACTIVE", amount: -0.2, original: -0.2, price: 75000, meta: `{"$F33":10}`}, testDerivativePair, asset.USDTMarginedFutures, order.Sell, order.Limit},
			{testOrderRecord{id: 213, symbol: "tBTCF0:USTF0", orderType: "STOP", status: "ACTIVE", amount: -0.1, original: -0.1, price: 65000, meta: `{"$F33":10}`}, testDerivativePair, asset.USDTMarginedFutures, order.Sell, order.Stop},
			{testOrderRecord{id: 235, symbol: "tBTCF0:USTF0", orderType: "STOP", status: "ACTIVE", amount: 0.1, original: 0.1, price: 80000, meta: `{"$F33":10}`}, testDerivativePair, asset.USDTMarginedFutures, order.Buy, order.Stop},
			{testOrderRecord{id: 236, symbol: "tETHF0:BTCF0", orderType: "LIMIT", status: "ACTIVE", amount: 2, original: 2, price: 0.025, meta: `{"$F33":10}`}, testCoinMarginedPair, asset.CoinMarginedFutures, order.Buy, order.Limit},
			{testOrderRecord{id: 205, symbol: "tETHF0:BTCF0", orderType: "LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 0.03, meta: `{"$F33":10}`}, testCoinMarginedPair, asset.CoinMarginedFutures, order.Buy, order.Limit},
			{testOrderRecord{id: 214, symbol: "tETHF0:BTCF0", orderType: "LIMIT", status: "ACTIVE", amount: -1, original: -1, price: 0.04, meta: `{"$F33":10}`}, testCoinMarginedPair, asset.CoinMarginedFutures, order.Sell, order.Limit},
			{testOrderRecord{id: 215, symbol: "tETHF0:BTCF0", orderType: "STOP", status: "ACTIVE", amount: 1, original: 1, price: 0.05, meta: `{"$F33":10}`}, testCoinMarginedPair, asset.CoinMarginedFutures, order.Buy, order.Stop},
			{testOrderRecord{id: 237, symbol: "tETHF0:BTCF0", orderType: "STOP", status: "ACTIVE", amount: -1, original: -1, price: 0.02, meta: `{"$F33":10}`}, testCoinMarginedPair, asset.CoinMarginedFutures, order.Sell, order.Stop},
			{testOrderRecord{id: 238, symbol: "tTESTBTCF0:TESTUSDTF0", orderType: "LIMIT", status: "ACTIVE", amount: 0.2, original: 0.2, price: 69000, meta: `{"$F33":10}`}, testListingPair, asset.USDTMarginedFutures, order.Buy, order.Limit},
			{testOrderRecord{id: 206, symbol: "tTESTBTCF0:TESTUSDTF0", orderType: "LIMIT", status: "ACTIVE", amount: 0.1, original: 0.1, price: 70000, meta: `{"$F33":10}`}, testListingPair, asset.USDTMarginedFutures, order.Buy, order.Limit},
			{testOrderRecord{id: 239, symbol: "tTESTBTCF0:TESTUSDTF0", orderType: "LIMIT", status: "ACTIVE", amount: -0.1, original: -0.1, price: 75000, meta: `{"$F33":10}`}, testListingPair, asset.USDTMarginedFutures, order.Sell, order.Limit},
			{testOrderRecord{id: 216, symbol: "tTESTBTCF0:TESTUSDTF0", orderType: "STOP", status: "ACTIVE", amount: -0.1, original: -0.1, price: 65000, meta: `{"$F33":10}`}, testListingPair, asset.USDTMarginedFutures, order.Sell, order.Stop},
			{testOrderRecord{id: 240, symbol: "tTESTBTCF0:TESTUSDTF0", orderType: "STOP", status: "ACTIVE", amount: 0.1, original: 0.1, price: 80000, meta: `{"$F33":10}`}, testListingPair, asset.USDTMarginedFutures, order.Buy, order.Stop},
			{testOrderRecord{id: 241, symbol: "tDOGE:USD", orderType: "EXCHANGE LIMIT", status: "ACTIVE", amount: 200, original: 200, price: 0.19}, fourLetterPair, asset.Spot, order.Buy, order.Limit},
			{testOrderRecord{id: 207, symbol: "tDOGE:USD", orderType: "EXCHANGE LIMIT", status: "ACTIVE", amount: 100, original: 100, price: 0.2}, fourLetterPair, asset.Spot, order.Buy, order.Limit},
			{testOrderRecord{id: 242, symbol: "tDOGE:USD", orderType: "EXCHANGE LIMIT", status: "ACTIVE", amount: -100, original: -100, price: 0.3}, fourLetterPair, asset.Spot, order.Sell, order.Limit},
			{testOrderRecord{id: 217, symbol: "tDOGE:USD", orderType: "EXCHANGE STOP", status: "ACTIVE", amount: -100, original: -100, price: 0.1}, fourLetterPair, asset.Spot, order.Sell, order.Stop},
			{testOrderRecord{id: 243, symbol: "tDOGE:USD", orderType: "EXCHANGE STOP", status: "ACTIVE", amount: 100, original: 100, price: 0.4}, fourLetterPair, asset.Spot, order.Buy, order.Stop},
			{testOrderRecord{id: 245, symbol: "tDOGE:USD", orderType: "LIMIT", status: "ACTIVE", amount: 100, original: 100, price: 0.18}, fourLetterPair, asset.Margin, order.Buy, order.Limit},
			{testOrderRecord{id: 244, symbol: "tDOGE:USD", orderType: "LIMIT", status: "ACTIVE", amount: 50, original: 50, price: 0.17}, fourLetterPair, asset.Margin, order.Buy, order.Limit},
			{testOrderRecord{id: 246, symbol: "tDOGE:USD", orderType: "LIMIT", status: "ACTIVE", amount: -100, original: -100, price: 0.31}, fourLetterPair, asset.Margin, order.Sell, order.Limit},
			{testOrderRecord{id: 247, symbol: "tDOGE:USD", orderType: "STOP", status: "ACTIVE", amount: 100, original: 100, price: 0.41}, fourLetterPair, asset.Margin, order.Buy, order.Stop},
			{testOrderRecord{id: 248, symbol: "tDOGE:USD", orderType: "STOP", status: "ACTIVE", amount: -100, original: -100, price: 0.09}, fourLetterPair, asset.Margin, order.Sell, order.Stop},
		}
		records := make([]testOrderRecord, len(open))
		for i := range open {
			records[i] = open[i].record
		}
		for _, p := range []struct {
			name   string
			pair   currency.Pair
			assets []asset.Item
		}{
			{name: "a spot pair", pair: currency.NewBTCUSD(), assets: []asset.Item{asset.Spot, asset.Margin}},
			{name: "a USDT margined pair", pair: testDerivativePair, assets: []asset.Item{asset.USDTMarginedFutures}},
			{name: "a coin margined pair", pair: testCoinMarginedPair, assets: []asset.Item{asset.CoinMarginedFutures}},
			{name: "a test listing's pair", pair: testListingPair, assets: []asset.Item{asset.USDTMarginedFutures}},
			{name: "a four letter currency's pair", pair: fourLetterPair, assets: []asset.Item{asset.Spot, asset.Margin}},
		} {
			for _, a := range append([]asset.Item{asset.All, asset.Empty}, p.assets...) {
				assets := "of " + a.String()
				switch a {
				case asset.All:
					assets = "of every asset"
				case asset.Empty:
					assets = "with no asset"
				}
				// side is the side asked for, by every name for one, and matches the side of the orders it names; no order is a
				// market order
				for _, filter := range []struct {
					name    string
					side    order.Side
					matches order.Side
					typ     order.Type
				}{
					{name: ""},
					{name: ", buys", side: order.Buy, matches: order.Buy},
					{name: ", bids", side: order.Bid, matches: order.Buy},
					{name: ", longs", side: order.Long, matches: order.Buy},
					{name: ", sells", side: order.Sell, matches: order.Sell},
					{name: ", asks", side: order.Ask, matches: order.Sell},
					{name: ", shorts", side: order.Short, matches: order.Sell},
					{name: ", limit orders", typ: order.Limit},
					{name: ", stops", typ: order.Stop},
					{name: ", limit buys", side: order.Buy, matches: order.Buy, typ: order.Limit},
					{name: ", sell stops", side: order.Sell, matches: order.Sell, typ: order.Stop},
					{name: ", market orders", typ: order.Market},
				} {
					var exp []testOrderRecord
					for i := range open {
						o := &open[i]
						if o.pair.Equal(p.pair) && (a == asset.All || a == asset.Empty || o.a == a) &&
							(filter.matches == order.UnknownSide || o.side == filter.matches) && (filter.typ == order.UnknownType || o.typ == filter.typ) {
							exp = append(exp, o.record)
						}
					}
					t.Run(p.name+" "+assets+filter.name, func(t *testing.T) {
						t.Parallel()
						ex, cancellations := newCancelTestExchange(t, records, exp)
						resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: a, Pair: p.pair, Side: filter.side, Type: filter.typ})
						require.NoError(t, err, "CancelAllOrders must not error")
						status := make(map[string]string, len(exp))
						ids := make([]any, len(exp))
						for i := range exp {
							status[strconv.FormatUint(exp[i].id, 10)] = order.PendingCancel.String()
							ids[i] = float64(exp[i].id)
						}
						assert.Equal(t, status, resp.Status, "CancelAllOrders should report the pair's orders of the assets, side and type asked for")
						if len(exp) == 0 {
							assert.Empty(t, cancellations(), "CancelAllOrders should send no cancellation when none of the pair's orders matches")
							return
						}
						assert.Equal(t, []map[string]any{{"id": ids}}, cancellations(), "CancelAllOrders should cancel only the pair's orders of the assets, side and type asked for, by their IDs")
					})
				}
			}
		}
		t.Run("a derivative pair of the other collateral", func(t *testing.T) {
			t.Parallel()
			ex, cancellations := newCancelTestExchange(t, records, nil)
			_, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.CoinMarginedFutures, Pair: testDerivativePair})
			assert.ErrorIs(t, err, errPairNotOfAsset, "CancelAllOrders should refuse a pair of another asset than the one asked for")
			assert.Empty(t, cancellations(), "CancelAllOrders should cancel nothing for a pair it refuses")
		})
	})
}

// newPathResponseServerExchange returns an exchange whose REST requests each receive the body given for their path, or
// an empty list
func newPathResponseServerExchange(t *testing.T, bodies map[string]string) *Exchange {
	t.Helper()
	return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := bodies[r.URL.Path]
		if !ok {
			body = `[]`
		}
		_, err := w.Write([]byte(body))
		assert.NoError(t, err, "Writing the response should not error")
	}))
}

// newHistoryWindowExchange returns an exchange whose history at path holds a record for each time given, newest first,
// and serves it as Bitfinex does: the records from the start to the end of the window asked, both included, newest
// first, or oldest first for a sort of 1, and at most the limit asked, refusing a window ending where it starts. row
// gives the record at an index, and windows records each window asked for, its start and end in milliseconds
func newHistoryWindowExchange(t *testing.T, path string, times []int64, row func(i int) string, windows *[][2]int64) *Exchange {
	t.Helper()
	return newTestServerExchange(t, historyHandler(t, map[string]historyFixture{path: {times: times, row: row, windows: windows}}))
}

// historyFixture is the history a path serves: a record for each time given, newest first, row giving the record at an
// index, windows recording each window asked for, its start and end in milliseconds, and limit, when set, the limit each
// request should ask for
type historyFixture struct {
	times   []int64
	row     func(i int) string
	windows *[][2]int64
	limit   int64
}

// historyHandler returns a handler serving each path's history as newHistoryWindowExchange serves one
func historyHandler(t *testing.T, histories map[string]historyFixture) http.HandlerFunc {
	t.Helper()
	var mu sync.Mutex
	return func(w http.ResponseWriter, r *http.Request) {
		h, ok := histories[r.URL.Path]
		if !assert.Truef(t, ok, "the request should read a history, not %s", r.URL.Path) {
			http.Error(w, "unexpected path", http.StatusNotFound)
			return
		}
		var q struct{ Start, End, Limit, Sort int64 }
		var body map[string]json.RawMessage
		if r.Method == http.MethodPost && !assert.NoError(t, json.NewDecoder(r.Body).Decode(&body), "Decoding the request should not error") {
			http.Error(w, "undecodable request", http.StatusBadRequest)
			return
		}
		for k, v := range map[string]*int64{"start": &q.Start, "end": &q.End, "limit": &q.Limit, "sort": &q.Sort} {
			var err error
			if raw, ok := body[k]; ok {
				err = json.Unmarshal(raw, v)
			} else if r.Method != http.MethodPost && r.URL.Query().Has(k) {
				*v, err = strconv.ParseInt(r.URL.Query().Get(k), 10, 64)
			} else {
				continue
			}
			assert.NoErrorf(t, err, "the request's %s should be a number", k)
			assert.NotZerof(t, *v, "the request should leave out a %s of zero rather than send it", k)
		}
		mu.Lock()
		*h.windows = append(*h.windows, [2]int64{q.Start, q.End})
		mu.Unlock()
		if h.limit != 0 {
			assert.Equal(t, h.limit, q.Limit, "the request should ask for pages of the limit given")
		}
		if q.Start != 0 && q.End != 0 && q.End <= q.Start {
			w.WriteHeader(http.StatusInternalServerError)
			_, err := w.Write([]byte(`["error",10020,"time_interval: invalid"]`))
			assert.NoError(t, err, "Writing the response should not error")
			return
		}
		var b strings.Builder
		b.WriteByte('[')
		var n int64
		for j := range h.times {
			i := j
			if q.Sort == 1 {
				i = len(h.times) - 1 - j
			}
			if at := h.times[i]; (q.Start != 0 && at < q.Start) || (q.End != 0 && at > q.End) {
				continue
			}
			if n == q.Limit {
				break
			}
			if n > 0 {
				b.WriteByte(',')
			}
			b.WriteString(h.row(i))
			n++
		}
		b.WriteByte(']')
		_, err := w.Write([]byte(b.String()))
		assert.NoError(t, err, "Writing the response should not error")
	}
}

// newOrderInfoTestExchange returns an exchange whose open orders and order history are those given, which it looks up
// by ID, and whose orders' trades are those given by their paths
func newOrderInfoTestExchange(t *testing.T, open, history []testOrderRecord, trades map[string]string) *Exchange {
	t.Helper()
	return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := trades[r.URL.Path]
		switch {
		case ok:
		case r.URL.Path == "/v2/auth/r/orders", r.URL.Path == "/v2/auth/r/orders/hist":
			var req struct {
				IDs []uint64 `json:"id"`
			}
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req), "Decoding the order lookup should not error") ||
				!assert.Len(t, req.IDs, 1, "GetOrderInfo should look the order up by its ID") {
				http.Error(w, "unexpected lookup", http.StatusBadRequest)
				return
			}
			orders := open
			if r.URL.Path == "/v2/auth/r/orders/hist" {
				orders = history
			}
			body = testOrderRecords(slices.DeleteFunc(slices.Clone(orders), func(o testOrderRecord) bool { return o.id != req.IDs[0] }))
		default:
			body = `[]`
			if strings.HasSuffix(r.URL.Path, "/trades") {
				break
			}
			http.Error(w, "unexpected path", http.StatusNotFound)
			assert.Failf(t, "the test server should receive only the requests expected", "%s %s", r.Method, r.URL.Path)
			return
		}
		_, err := w.Write([]byte(body))
		assert.NoError(t, err, "Writing the response should not error")
	}))
}

// newOrderReadsTestExchange returns an exchange whose open orders, order history and order trades change from one read
// to the next, each read's body given in turn and the last repeated, and how often the open orders, the history and the
// trades were read
func newOrderReadsTestExchange(t *testing.T, open, history []string, trades ...string) (ex *Exchange, reads func() [3]int) {
	t.Helper()
	var mu sync.Mutex
	var openReads, historyReads, tradeReads int
	next := func(bodies []string, n *int) string {
		*n++
		if len(bodies) == 0 {
			return `[]`
		}
		return bodies[min(*n, len(bodies))-1]
	}
	ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var body string
		switch {
		case r.URL.Path == "/v2/auth/r/orders":
			body = next(open, &openReads)
		case r.URL.Path == "/v2/auth/r/orders/hist":
			body = next(history, &historyReads)
		case strings.HasSuffix(r.URL.Path, "/trades"):
			body = next(trades, &tradeReads)
		default:
			http.Error(w, "unexpected path", http.StatusNotFound)
			assert.Failf(t, "the test server should receive only the requests expected", "%s %s", r.Method, r.URL.Path)
			return
		}
		_, err := w.Write([]byte(body))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	return ex, func() [3]int {
		mu.Lock()
		defer mu.Unlock()
		return [3]int{openReads, historyReads, tradeReads}
	}
}

func TestGetOrderInfo(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderInfo(t.Context(), "x", currency.EMPTYPAIR, asset.Empty)
	require.ErrorIs(t, err, errOrderIDRequired, "GetOrderInfo must need a numeric order ID")
	t.Run("no order ID", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetOrderInfo(t.Context(), "", currency.EMPTYPAIR, asset.Empty)
		assert.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetOrderInfo should need an order ID")
	})

	// A derivative sell from the history whose remainder was cancelled after a taker fill charged a fee and a maker fill
	// paid a rebate, which the history reports PARTIALLY FILLED, and a spot market buy charged its fee in the currency it
	// bought
	derivative := testOrderRecord{
		id: 33963608932, symbol: "tBTCF0:USTF0", orderType: "LIMIT", status: "PARTIALLY FILLED @ 69600.0(-0.5), PARTIALLY FILLED @ 69000.0(-0.25)",
		amount: -0.25, original: -1, price: 69000, meta: `{"$F33":20}`,
	}
	spot := testOrderRecord{id: 33963608933, symbol: "tBTCUSD", orderType: "EXCHANGE MARKET", status: "EXECUTED @ 69010.0(0.5)", original: 0.5, price: 69000}
	ex := newOrderInfoTestExchange(t, nil, []testOrderRecord{derivative, spot}, map[string]string{
		"/v2/auth/r/order/tBTCF0:USTF0:33963608932/trades": `[[399251013,"tBTCF0:USTF0",1573485492500,33963608932,-0.5,69600,"LIMIT",null,-1,-2.5,"USTF0",1573485491000],` +
			`[399251014,"tBTCF0:USTF0",1573485493500,33963608932,-0.25,69000,"LIMIT",null,1,0.625,"USTF0",1573485491000]]`,
		"/v2/auth/r/order/tBTCUSD:33963608933/trades": `[[399251015,"tBTCUSD",1573485495500,33963608933,0.5,69010,"EXCHANGE MARKET",69000,-1,-0.001,"BTC",1573485491001]]`,
	})
	created, updated := time.UnixMilli(1678987199446), time.UnixMilli(1678987199448)
	other := currency.NewPair(currency.ETH, currency.USD)
	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for _, exp := range []*order.Detail{
		{
			Exchange: ex.Name, OrderID: "33963608932", Pair: testDerivativeSymbolPair, AssetType: asset.USDTMarginedFutures, Side: order.Sell, Type: order.Limit,
			Status: order.PartiallyFilledCancelled, Price: 69000, Amount: 1, RemainingAmount: 0.25, ExecutedAmount: 0.75, Leverage: 20, Fee: 1.875,
			Date: created, LastUpdated: updated,
			Trades: []order.TradeHistory{
				{Price: 69600, Amount: 0.5, Fee: 2.5, FeeAsset: "USTF0", Exchange: ex.Name, TID: "399251013", Type: order.Limit, Side: order.Sell, Timestamp: time.UnixMilli(1573485492500)},
				{Price: 69000, Amount: 0.25, Fee: -0.625, FeeAsset: "USTF0", Exchange: ex.Name, TID: "399251014", Type: order.Limit, Side: order.Sell, Timestamp: time.UnixMilli(1573485493500), IsMaker: true},
			},
		},
		{
			Exchange: ex.Name, OrderID: "33963608933", Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: order.Buy, Type: order.Market,
			Status: order.Filled, Price: 69000, Amount: 0.5, ExecutedAmount: 0.5, Fee: 0.001, Date: created, LastUpdated: updated,
			Trades: []order.TradeHistory{
				{Price: 69010, Amount: 0.5, Fee: 0.001, FeeAsset: "BTC", Exchange: ex.Name, TID: "399251015", Type: order.Market, Side: order.Buy, Timestamp: time.UnixMilli(1573485495500)},
			},
		},
	} {
		for _, asked := range []struct {
			name string
			pair currency.Pair
			a    asset.Item
		}{
			{name: "its pair and asset", pair: currency.NewPair(exp.Pair.Base, exp.Pair.Quote), a: exp.AssetType},
			{name: "another pair", pair: other},
			{name: "another pair and asset", pair: other, a: asset.Margin},
		} {
			t.Run(exp.AssetType.String()+" asked for as "+asked.name, func(t *testing.T) {
				got, err := ex.GetOrderInfo(t.Context(), exp.OrderID, asked.pair, asked.a)
				require.NoErrorf(t, err, "GetOrderInfo must not error for order %s in the history", exp.OrderID)
				assert.Equalf(t, exp, got, "GetOrderInfo should return order %s from the history on its own pair and asset, closed, with each trade's fee as charged, a rebate negative, its currency and whether it was made", exp.OrderID)
			})
		}
	}

	t.Run("trades charged in two currencies", func(t *testing.T) {
		t.Parallel()
		charged := newOrderInfoTestExchange(t, nil, []testOrderRecord{spot}, map[string]string{
			"/v2/auth/r/order/tBTCUSD:33963608933/trades": `[[399251015,"tBTCUSD",1678987199447,33963608933,0.25,69010,"EXCHANGE MARKET",null,-1,-0.0005,"BTC",1573485491001],` +
				`[399251016,"tBTCUSD",1678987199447,33963608933,0.25,69010,"EXCHANGE MARKET",null,-1,-34.5,"USD",1573485491001]]`,
		})
		got, err := charged.GetOrderInfo(t.Context(), "33963608933", currency.EMPTYPAIR, asset.Empty)
		require.NoError(t, err, "GetOrderInfo must not error")
		require.Len(t, got.Trades, 2, "GetOrderInfo must return both trades")
		assert.Equal(t, [2]string{"BTC", "USD"}, [2]string{got.Trades[0].FeeAsset, got.Trades[1].FeeAsset}, "GetOrderInfo should name the currency each trade's own fee was charged in")
	})
	for _, tc := range []struct {
		name, maker, charged string
		isMaker              bool
		fee                  float64
	}{
		{name: "a rebate without a fee", maker: "1", charged: "0.625", isMaker: true, fee: -0.625},
		{name: "a maker's trade charged a fee", maker: "1", charged: "-0.625", isMaker: true, fee: 0.625},
		{name: "a taker's trade at its order's price", maker: "-1", charged: "-0.625", fee: 0.625},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tradeEx := newOrderInfoTestExchange(t, nil, []testOrderRecord{derivative}, map[string]string{
				"/v2/auth/r/order/tBTCF0:USTF0:33963608932/trades": `[[399251014,"tBTCF0:USTF0",1678987199447,33963608932,-0.25,69000,"LIMIT",null,` + tc.maker + `,` + tc.charged + `,"USTF0",1573485491000]]`,
			})
			got, err := tradeEx.GetOrderInfo(t.Context(), "33963608932", currency.EMPTYPAIR, asset.Empty)
			require.NoError(t, err, "GetOrderInfo must not error")
			assert.Equal(t, tc.fee, got.Fee, "GetOrderInfo should report what an order was charged, less than nothing for a rebate alone")
			require.Len(t, got.Trades, 1, "GetOrderInfo must return the order's trade")
			assert.Equal(t, tc.isMaker, got.Trades[0].IsMaker, "GetOrderInfo should take a trade for a maker's only when Bitfinex says so, whatever its fee and price")
		})
	}

	// An open order's trades, reaching back 10 days, can fall short of the fills its status lists
	beyondTrades := testOrderRecord{
		id: 33963608934, symbol: "tETHUSD", orderType: "EXCHANGE LIMIT", status: "PARTIALLY FILLED @ 100.0(0.25), PARTIALLY FILLED @ 100.0(0.5)",
		amount: 0.25, original: 1, price: 100,
	}
	ex = newOrderInfoTestExchange(t, []testOrderRecord{beyondTrades}, nil, map[string]string{
		"/v2/auth/r/order/tETHUSD:33963608934/trades": `[[399251016,"tETHUSD",1573485495500,33963608934,0.5,100,"EXCHANGE LIMIT",100,1,-0.05,"ETH",0]]`,
	})
	got, err := ex.GetOrderInfo(t.Context(), "33963608934", currency.EMPTYPAIR, asset.Empty)
	require.NoError(t, err, "GetOrderInfo must not error for an open order")
	assert.Equal(t, order.PartiallyFilled, got.Status, "GetOrderInfo should report the open order partially filled")
	assert.Equal(t, [3]float64{1, 0.75, 0.25}, [3]float64{got.Amount, got.ExecutedAmount, got.RemainingAmount},
		"GetOrderInfo should report the open order's whole amount, what it executed by its status and what remains")
	assert.Equal(t, [2]time.Time{created, updated}, [2]time.Time{got.Date, got.LastUpdated}, "GetOrderInfo should report when the open order was created and last updated")
	require.Len(t, got.Trades, 1, "GetOrderInfo must return the open order's trade")
	assert.True(t, got.Trades[0].IsMaker, "GetOrderInfo should report an open order's maker's trade as one")

	// The order, created at 1678987198000, before its fills, was read at 1678987199448 unless given another update time
	read := func(status string, remaining, original float64, updatedAt string) string {
		return `[` + (&testOrderRecord{
			id: 33963608936, symbol: "tETHUSD", orderType: "EXCHANGE LIMIT", status: status, amount: remaining, original: original, price: 100,
			createdAt: "1678987198000", updatedAt: updatedAt,
		}).String() + `]`
	}
	trade := func(id, at, amount string) string {
		return (&testOrderRecord{id: 33963608936, symbol: "tETHUSD", orderType: "EXCHANGE LIMIT"}).trade(id, at, amount)
	}
	// Serial, as GetOrderInfo is called again after these cases
	for _, tc := range []struct {
		name                        string
		open, history               []string
		trades                      string
		laterTrades                 []string
		status                      order.Status
		amount, executed, remaining float64
		lastUpdated                 time.Time
		tids                        []string
		openReads, historyReads     int
	}{
		{
			name: "no fill since the order was read", open: []string{read("PARTIALLY FILLED @ 100.0(0.4)", 0.6, 1, "")}, trades: `[` + trade("1", "1678987199000", "0.4") + `]`,
			status: order.PartiallyFilled, amount: 1, executed: 0.4, remaining: 0.6, lastUpdated: updated, tids: []string{"1"}, openReads: 1,
		},
		{
			name:   "a fill since the order was read, read again",
			open:   []string{read("PARTIALLY FILLED @ 100.0(0.4)", 0.6, 1, ""), read("PARTIALLY FILLED @ 100.0(0.4), PARTIALLY FILLED @ 100.0(0.1)", 0.5, 1, "1678987200000")},
			trades: `[` + trade("1", "1678987199000", "0.4") + `,` + trade("2", "1678987200000", "0.1") + `]`,
			status: order.PartiallyFilled, amount: 1, executed: 0.5, remaining: 0.5, lastUpdated: time.UnixMilli(1678987200000), tids: []string{"1", "2"}, openReads: 2,
		},
		{
			name:        "fills since the order was read and since its trades were, read again with its trades",
			open:        []string{read("ACTIVE", 1, 1, ""), read("PARTIALLY FILLED @ 100.0(0.25), PARTIALLY FILLED @ 100.0(0.5)", 0.25, 1, "1678987200001")},
			trades:      `[` + trade("1", "1678987200000", "0.25") + `]`,
			laterTrades: []string{`[` + trade("1", "1678987200000", "0.25") + `,` + trade("2", "1678987200001", "0.5") + `]`},
			status:      order.PartiallyFilled, amount: 1, executed: 0.75, remaining: 0.25, lastUpdated: time.UnixMilli(1678987200001), tids: []string{"1", "2"}, openReads: 2,
		},
		{
			name:        "fills since the order was read and since its trades were, read again with its trades listed newest first",
			open:        []string{read("ACTIVE", 1, 1, ""), read("PARTIALLY FILLED @ 100.0(0.25), PARTIALLY FILLED @ 100.0(0.5)", 0.25, 1, "1678987200001")},
			trades:      `[` + trade("1", "1678987200000", "0.25") + `]`,
			laterTrades: []string{`[` + trade("2", "1678987200001", "0.5") + `,` + trade("1", "1678987200000", "0.25") + `]`},
			status:      order.PartiallyFilled, amount: 1, executed: 0.75, remaining: 0.25, lastUpdated: time.UnixMilli(1678987200001), tids: []string{"1", "2"}, openReads: 2,
		},
		{
			name:    "the order filled since it was read, read again from the history",
			open:    []string{read("ACTIVE", 1, 1, ""), `[]`},
			history: []string{read("EXECUTED @ 100.0(1)", 0, 1, "1678987200000")},
			trades:  `[` + trade("1", "1678987200000", "1") + `]`,
			status:  order.Filled, amount: 1, executed: 1, lastUpdated: time.UnixMilli(1678987200000), tids: []string{"1"}, openReads: 2, historyReads: 1,
		},
		{
			name:    "the order partly filled and cancelled since it was read, read again from the history",
			open:    []string{read("ACTIVE", 1, 1, ""), `[]`},
			history: []string{read("PARTIALLY FILLED @ 100.0(0.25)", 0.75, 1, "1678987200000")},
			trades:  `[` + trade("1", "1678987200000", "0.25") + `]`,
			status:  order.PartiallyFilledCancelled, amount: 1, executed: 0.25, remaining: 0.75, lastUpdated: time.UnixMilli(1678987200000), tids: []string{"1"}, openReads: 2, historyReads: 1,
		},
		{
			name:    "a sell partly filled and cancelled since it was read, read again from the history",
			open:    []string{read("ACTIVE", -1, -1, ""), `[]`},
			history: []string{read("PARTIALLY FILLED @ 100.0(-0.25)", -0.75, -1, "1678987200000")},
			trades:  `[` + trade("1", "1678987200000", "-0.25") + `]`,
			status:  order.PartiallyFilledCancelled, amount: 1, executed: 0.25, remaining: 0.75, lastUpdated: time.UnixMilli(1678987200000), tids: []string{"1"}, openReads: 2, historyReads: 1,
		},
		{
			name:    "the order partly filled and cancelled in the millisecond it was read, read again from the history",
			open:    []string{read("ACTIVE", 1, 1, ""), `[]`},
			history: []string{read("PARTIALLY FILLED @ 100.0(0.25)", 0.75, 1, "")},
			trades:  `[` + trade("1", "1678987199448", "0.25") + `]`,
			status:  order.PartiallyFilledCancelled, amount: 1, executed: 0.25, remaining: 0.75, lastUpdated: updated, tids: []string{"1"}, openReads: 2, historyReads: 1,
		},
		{
			name:    "the order, its status cut, filled further and cancelled since it was read, read again from the history",
			open:    []string{read("... 100.0(0.1), PARTIALLY FILLED @ 100.0(0.2), PARTIALLY FILLED @ 100.0(0.2)", 0.5, 1, ""), `[]`},
			history: []string{read("...LLED @ 100.0(0.2), PARTIALLY FILLED @ 100.0(0.2), PARTIALLY FILLED @ 100.0(0.25)", 0.25, 1, "1678987200000")},
			trades: `[` + trade("1", "1678987199446", "0.1") + `,` + trade("2", "1678987199447", "0.2") + `,` + trade("3", "1678987199448", "0.2") + `,` +
				trade("4", "1678987200000", "0.25") + `]`,
			status: order.PartiallyFilledCancelled, amount: 1, executed: 0.75, remaining: 0.25, lastUpdated: time.UnixMilli(1678987200000), tids: []string{"1", "2", "3", "4"}, openReads: 2, historyReads: 1,
		},
		{
			name: "a fill its second read predates too, of an order whose status was cut, left to its next read",
			open: []string{read("... 100.0(0.1), PARTIALLY FILLED @ 100.0(0.2), PARTIALLY FILLED @ 100.0(0.2)", 0.3, 0.8, "")},
			trades: `[` + trade("1", "1678987199446", "0.1") + `,` + trade("2", "1678987199447", "0.2") + `,` + trade("3", "1678987199448", "0.2") + `,` +
				trade("4", "1678987200000", "0.3") + `]`,
			status: order.PartiallyFilled, amount: 0.8, executed: 0.5, remaining: 0.3, lastUpdated: updated, tids: []string{"1", "2", "3", "4"}, openReads: 2,
		},
		{
			name:   "an order whose status was cut, its whole amount added up as decimals",
			open:   []string{read("... 100.0(0.4), PARTIALLY FILLED @ 100.0(0.2)", 0.3, 0.8, "")},
			trades: `[` + trade("1", "1678987199446", "0.4") + `,` + trade("2", "1678987199447", "0.2") + `]`,
			status: order.PartiallyFilled, amount: 0.9, executed: 0.6, remaining: 0.3, lastUpdated: updated, tids: []string{"1", "2"}, openReads: 1,
		},
		{
			name:    "a raised sell partly filled and cancelled, its status cut in the fills before its cancellation",
			open:    []string{`[]`},
			history: []string{read("CANCELED was: ... 100.0(-0.4), PARTIALLY FILLED @ 100.0(-0.2)", -0.3, -0.8, "")},
			trades:  testRecords(trade("1", "1678987199446", "-0.4"), trade("2", "1678987199447", "-0.2")),
			status:  order.PartiallyFilledCancelled, amount: 0.9, executed: 0.6, remaining: 0.3, lastUpdated: updated, tids: []string{"1", "2"}, openReads: 1, historyReads: 1,
		},
		{
			name: "a fill its second read predates too, left to its next read", open: []string{read("ACTIVE", 1, 1, "")}, trades: `[` + trade("1", "1678987200000", "0.25") + `]`,
			status: order.Active, amount: 1, remaining: 1, lastUpdated: updated, tids: []string{"1"}, openReads: 2,
		},
		{
			name: "a fill made in the millisecond the order was read, which its status does not list, read again",
			open: []string{
				read("PARTIALLY FILLED @ 100.0(0.25)", 0.75, 1, ""),
				read("PARTIALLY FILLED @ 100.0(0.25), PARTIALLY FILLED @ 100.0(0.5)", 0.25, 1, ""),
			},
			trades: `[` + trade("1", "1678987199000", "0.25") + `,` + trade("2", "1678987199448", "0.5") + `]`,
			status: order.PartiallyFilled, amount: 1, executed: 0.75, remaining: 0.25, lastUpdated: updated, tids: []string{"1", "2"}, openReads: 2,
		},
		{
			name: "a fill its status lists in neither read, left to its next read", open: []string{read("PARTIALLY FILLED @ 100.0(0.25)", 0.75, 1, "")},
			trades: `[` + trade("1", "1678987199000", "0.25") + `,` + trade("2", "1678987199448", "0.5") + `]`,
			status: order.PartiallyFilled, amount: 1, executed: 0.25, remaining: 0.75, lastUpdated: updated, tids: []string{"1", "2"}, openReads: 2,
		},
		{
			name: "an order without its update time, whose trades cannot be told from its read", open: []string{read("PARTIALLY FILLED @ 100.0(0.4)", 0.6, 1, "null")},
			trades: `[` + trade("1", "1678987199000", "0.4") + `,` + trade("2", "1678987200000", "0.1") + `]`,
			status: order.PartiallyFilled, amount: 1, executed: 0.4, remaining: 0.6, tids: []string{"1", "2"}, openReads: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reread, reads := newOrderReadsTestExchange(t, tc.open, tc.history, append([]string{tc.trades}, tc.laterTrades...)...)
			info, err := reread.GetOrderInfo(t.Context(), "33963608936", currency.EMPTYPAIR, asset.Empty)
			require.NoErrorf(t, err, "GetOrderInfo must not error for %s", tc.name)
			assert.Equalf(t, tc.status, info.Status, "GetOrderInfo should report the status of %s", tc.name)
			assert.Equalf(t, [3]float64{tc.amount, tc.executed, tc.remaining}, [3]float64{info.Amount, info.ExecutedAmount, info.RemainingAmount},
				"GetOrderInfo should report the whole amount, what was executed and what remains of %s", tc.name)
			assert.Truef(t, tc.lastUpdated.Equal(info.LastUpdated), "GetOrderInfo should report %s last updated at %s, as last read, not %s", tc.name, tc.lastUpdated, info.LastUpdated)
			tids := make([]string, len(info.Trades))
			for i := range info.Trades {
				tids[i] = info.Trades[i].TID
			}
			assert.ElementsMatchf(t, tc.tids, tids, "GetOrderInfo should return the trades of %s as last read", tc.name)
			assert.Equalf(t, [3]int{tc.openReads, tc.historyReads, tc.openReads}, reads(), "GetOrderInfo should read the order as often as %s needs, and its trades after each read", tc.name)
		})
	}
	ex, _ = newOrderReadsTestExchange(t, []string{read("ACTIVE", 1, 1, ""), `["error",10020,"symbol: invalid"]`}, nil, `[`+trade("1", "1678987200000", "0.25")+`]`)
	_, err = ex.GetOrderInfo(t.Context(), "33963608936", currency.EMPTYPAIR, asset.Empty)
	var apiErr *APIError
	assert.ErrorAs(t, err, &apiErr, "GetOrderInfo should return the error Bitfinex reports when reading the order again")
	ex, _ = newOrderReadsTestExchange(t, []string{read("ACTIVE", 1, 1, "")}, nil, `[`+trade("1", "1678987200000", "0.25")+`]`, `["error",10020,"symbol: invalid"]`)
	_, err = ex.GetOrderInfo(t.Context(), "33963608936", currency.EMPTYPAIR, asset.Empty)
	assert.ErrorAs(t, err, &apiErr, "GetOrderInfo should return the error Bitfinex reports when reading the order's trades again")

	// A cut status lists only the latest fills: 0.1 was cut short, so the status lists 0.4 in full. The order, placed for
	// 1, was lowered to 0.8, which Bitfinex's original amount from before the update does not show
	cut := "... 100.0(0.1), PARTIALLY FILLED @ 100.0(0.2), PARTIALLY FILLED @ 100.0(0.2)"
	ago := func(d time.Duration) string { return timeParam(time.Now().Add(-d)) }
	// Serial, as GetOrderInfo is called again after these cases
	for _, tc := range []struct {
		name                        string
		createdAt, trades           string
		closed                      bool
		status                      order.Status
		amount, executed, remaining float64
	}{
		{
			name: "a cut status of an order within its trades' reach", createdAt: ago(2 * time.Hour), status: order.PartiallyFilled, amount: 0.8, executed: 0.5, remaining: 0.3,
			trades: `[` + trade("1", ago(100*time.Minute), "0.1") + `,` + trade("2", ago(90*time.Minute), "0.2") + `,` + trade("3", ago(80*time.Minute), "0.2") + `]`,
		},
		{
			name: "a cut status of an order beyond its trades' reach, whose original amount less what remains is taken", createdAt: ago(11 * 24 * time.Hour),
			status: order.PartiallyFilled, amount: 1, executed: 0.7, remaining: 0.3,
			trades: `[` + trade("2", ago(90*time.Minute), "0.2") + `,` + trade("3", ago(80*time.Minute), "0.2") + `]`,
		},
		{
			name: "a cut status of an order within its trades' reach, from the history", createdAt: ago(2 * time.Hour), closed: true,
			status: order.PartiallyFilledCancelled, amount: 0.8, executed: 0.5, remaining: 0.3,
			trades: `[` + trade("1", ago(100*time.Minute), "0.1") + `,` + trade("2", ago(90*time.Minute), "0.2") + `,` + trade("3", ago(80*time.Minute), "0.2") + `]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := testOrderRecord{id: 33963608936, symbol: "tETHUSD", orderType: "EXCHANGE LIMIT", status: cut, amount: 0.3, original: 1, price: 100, createdAt: tc.createdAt, updatedAt: ago(time.Hour)}
			open, history, historyReads := []string{`[` + o.String() + `]`}, []string(nil), 0
			if tc.closed {
				open, history, historyReads = nil, open, 1
			}
			cutEx, reads := newOrderReadsTestExchange(t, open, history, tc.trades)
			info, err := cutEx.GetOrderInfo(t.Context(), "33963608936", currency.EMPTYPAIR, asset.Empty)
			require.NoErrorf(t, err, "GetOrderInfo must not error for %s", tc.name)
			assert.Equalf(t, tc.status, info.Status, "GetOrderInfo should report the status of %s", tc.name)
			assert.Equalf(t, [3]float64{tc.amount, tc.executed, tc.remaining}, [3]float64{info.Amount, info.ExecutedAmount, info.RemainingAmount},
				"GetOrderInfo should report the whole amount, what was executed and what remains of %s", tc.name)
			assert.Equalf(t, [3]int{1, historyReads, 1}, reads(), "GetOrderInfo should read %s and its trades once, with no fill since", tc.name)
		})
	}

	const refused = `["error",10020,"symbol: invalid"]`
	open := `[` + (&testOrderRecord{id: 33963608936, symbol: "tBTCUSD", orderType: "EXCHANGE LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 100}).String() + `]`
	// Serial, as GetOrderInfo is called again after these cases
	for _, tc := range []struct {
		name    string
		bodies  map[string]string
		refused bool
		err     error
	}{
		{name: "the open orders refused", bodies: map[string]string{"/v2/auth/r/orders": refused}, refused: true},
		{name: "the history refused", bodies: map[string]string{"/v2/auth/r/orders/hist": refused}, refused: true},
		{name: "an order of an unknown type", bodies: map[string]string{"/v2/auth/r/orders": `[[33963608936,null,null,"tBTCUSD",null,null,1,1,"NOVEL"]]`}, err: order.ErrUnrecognisedOrderType},
		{name: "the trades refused", bodies: map[string]string{"/v2/auth/r/orders": open, "/v2/auth/r/order/tBTCUSD:33963608936/trades": refused}, refused: true},
		{
			name:   "a trade without an amount",
			bodies: map[string]string{"/v2/auth/r/orders": open, "/v2/auth/r/order/tBTCUSD:33963608936/trades": `[[1,"tBTCUSD",1573485495500,33963608936,0,100,"EXCHANGE LIMIT",null,1,0,"USD",0]]`},
			err:    errOrderSideUnresolved,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := newPathResponseServerExchange(t, tc.bodies).GetOrderInfo(t.Context(), "33963608936", currency.EMPTYPAIR, asset.Empty)
			if tc.refused {
				var apiErr *APIError
				assert.ErrorAsf(t, err, &apiErr, "GetOrderInfo should return the error Bitfinex reports with %s", tc.name)
				return
			}
			assert.ErrorIsf(t, err, tc.err, "GetOrderInfo should return the expected error for %s", tc.name)
		})
	}

	t.Run("an order of the account's", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		id, p := "33950998275", currency.NewPair(currency.ETH, currency.USD)
		if !mockTests {
			// liveTestOrderID is the ID of an ETH/USD order of the account's, open or from the last two weeks' history;
			// please supply your own for live testing
			liveTestOrderID := ""
			if liveTestOrderID == "" {
				t.Skip("liveTestOrderID names no order of the account's to look up")
			}
			id = liveTestOrderID
		}
		got, err := e.GetOrderInfo(t.Context(), id, p, asset.Empty)
		require.NoError(t, err, "GetOrderInfo must not error")
		assert.Equal(t, id, got.OrderID, "GetOrderInfo should return the order")
		if mockTests {
			assert.Equal(t, p, got.Pair, "GetOrderInfo should return the order's pair")
			assert.Equal(t, asset.Margin, got.AssetType, "the documented LIMIT order should be margin")
			require.Len(t, got.Trades, 1, "GetOrderInfo must return the order's trades")
			assert.InDelta(t, 0.09868591, got.Fee, 1e-12, "GetOrderInfo should total the order's trading fees as positive")
			// The cases share e, so each also checks that a call keeps nothing from the last
			for _, tc := range []struct {
				name string
				pair currency.Pair
				a    asset.Item
			}{
				{name: "another base", pair: currency.NewBTCUSD()},
				{name: "another base and its asset", pair: currency.NewBTCUSD(), a: asset.Margin},
				{name: "another quote", pair: currency.NewPair(currency.ETH, currency.BTC)},
				{name: "another quote and its asset", pair: currency.NewPair(currency.ETH, currency.BTC), a: asset.Margin},
				{name: "the reciprocal pair", pair: currency.NewPair(currency.USD, currency.ETH)},
				{name: "its pair in another format", pair: currency.NewPairWithDelimiter("eth", "usd", "-")},
				{name: "another asset and its pair", pair: p, a: asset.Spot},
				{name: "another asset and no pair", a: asset.Spot},
				{name: "a pair and an asset that does not trade it", pair: currency.NewBTCUSD(), a: asset.USDTMarginedFutures},
				{name: "its asset alone", a: asset.Margin},
				{name: "every asset", a: asset.All},
				{name: "its pair and asset", pair: p, a: asset.Margin},
				{name: "its pair again", pair: p},
			} {
				t.Run(tc.name, func(t *testing.T) {
					again, err := e.GetOrderInfo(t.Context(), id, tc.pair, tc.a)
					require.NoErrorf(t, err, "GetOrderInfo must not error given %s", tc.name)
					assert.Equalf(t, got, again, "GetOrderInfo should return the same order given %s", tc.name)
				})
			}
			_, err = e.GetOrderInfo(t.Context(), "1", currency.EMPTYPAIR, asset.Empty)
			assert.ErrorIs(t, err, order.ErrOrderNotFound, "GetOrderInfo should report an order neither open nor in the history")
		}
	})
}

func TestIsOrderReadBehindTrades(t *testing.T) {
	t.Parallel()
	read := time.UnixMilli(1678987199448)
	trade := func(at time.Time, amount float64) AccountTradeResponse {
		return AccountTradeResponse{ExecutedAt: types.Time(at), ExecutedAmount: amount}
	}
	cut := "... 100.0(0.1), PARTIALLY FILLED @ 100.0(0.2)"
	phraseCut := "...LLED @ 100.0(0.1), PARTIALLY FILLED @ 100.0(0.2)"
	for _, tc := range []struct {
		name   string
		o      *OrderResponse
		trades []AccountTradeResponse
		exp    bool
	}{
		{name: "no trades", o: &OrderResponse{UpdatedAt: types.Time(read), Status: "ACTIVE"}},
		{name: "a fill its status lists", o: &OrderResponse{UpdatedAt: types.Time(read), Status: "PARTIALLY FILLED @ 100.0(-0.25)"}, trades: []AccountTradeResponse{trade(read, -0.25)}},
		{name: "a fill made after the read", o: &OrderResponse{UpdatedAt: types.Time(read), Status: "ACTIVE"}, trades: []AccountTradeResponse{trade(read.Add(time.Millisecond), 0.25)}, exp: true},
		{name: "a fill in the read's millisecond its status does not list", o: &OrderResponse{UpdatedAt: types.Time(read), Status: "ACTIVE"}, trades: []AccountTradeResponse{trade(read, -0.25)}, exp: true},
		{name: "more fills than a cut status lists", o: &OrderResponse{UpdatedAt: types.Time(read), Status: cut}, trades: []AccountTradeResponse{trade(read, 0.1), trade(read, 0.1), trade(read, 0.2)}},
		{name: "a fill an hour after the read of an order whose status was cut", o: &OrderResponse{UpdatedAt: types.Time(read), Status: cut}, trades: []AccountTradeResponse{trade(read.Add(time.Hour), 0.2)}, exp: true},
		{name: "a fill after the read, listed after older ones, of an order whose status was cut", o: &OrderResponse{UpdatedAt: types.Time(read), Status: cut}, trades: []AccountTradeResponse{trade(read, 0.1), trade(read, 0.2), trade(read.Add(time.Millisecond), 0.2)}, exp: true},
		{
			name: "a sell after the read, listed before an older one, of an order whose status was cut", o: &OrderResponse{UpdatedAt: types.Time(read), Status: "... 100.0(-0.1), PARTIALLY FILLED @ 100.0(-0.2)"},
			trades: []AccountTradeResponse{trade(read.Add(time.Millisecond), -0.2), trade(read, -0.2)}, exp: true,
		},
		{
			name: "a fill after the read of an order whose listed fills its trades no longer reach", o: &OrderResponse{UpdatedAt: types.Time(read), Status: "PARTIALLY FILLED @ 100.0(0.25)"},
			trades: []AccountTradeResponse{trade(read.Add(time.Millisecond), 0.25)}, exp: true,
		},
		{
			name: "a fill its status lists, made since the order was created", o: &OrderResponse{CreatedAt: types.Time(read.Add(-time.Hour)), UpdatedAt: types.Time(read), Status: "PARTIALLY FILLED @ 100.0(0.25)"},
			trades: []AccountTradeResponse{trade(read.Add(-time.Second), 0.25)},
		},
		{
			name: "a fill of 0.00000001 in the read's millisecond, after one its status lists", o: &OrderResponse{UpdatedAt: types.Time(read), Status: "PARTIALLY FILLED @ 100.0(0.25)"},
			trades: []AccountTradeResponse{trade(read.Add(-time.Second), 0.25), trade(read, 0.00000001)}, exp: true,
		},
		{name: "a fill after the read, listed between older ones, of an order whose status was cut", o: &OrderResponse{UpdatedAt: types.Time(read), Status: cut}, trades: []AccountTradeResponse{trade(read, 0.1), trade(read.Add(time.Millisecond), 0.2), trade(read, 0.2)}, exp: true},
		{name: "a fill a day after the read of an order whose status was cut", o: &OrderResponse{UpdatedAt: types.Time(read), Status: cut}, trades: []AccountTradeResponse{trade(read.Add(24*time.Hour), 0.2)}, exp: true},
		{name: "a fill after the read of an order whose status was cut inside a fill's phrase", o: &OrderResponse{UpdatedAt: types.Time(read), Status: phraseCut}, trades: []AccountTradeResponse{trade(read.Add(time.Millisecond), 0.2)}, exp: true},
		{name: "more fills than a status cut inside a fill's phrase lists", o: &OrderResponse{UpdatedAt: types.Time(read), Status: phraseCut}, trades: []AccountTradeResponse{trade(read, 0.1), trade(read, 0.1), trade(read, 0.2)}},
		{
			name: "fills its status lists of 0.1 and 0.2, whose sum as floats is more than 0.3", o: &OrderResponse{UpdatedAt: types.Time(read), Status: "PARTIALLY FILLED @ 100.0(0.1), PARTIALLY FILLED @ 100.0(0.2)"},
			trades: []AccountTradeResponse{trade(read.Add(-time.Second), 0.1), trade(read, 0.2)},
		},
		{
			name: "fills its status lists of 0.5 and 0.25", o: &OrderResponse{UpdatedAt: types.Time(read), Status: "PARTIALLY FILLED @ 100.0(0.5), PARTIALLY FILLED @ 100.0(0.25)"},
			trades: []AccountTradeResponse{trade(read.Add(-time.Second), 0.5), trade(read, 0.25)},
		},
		{
			name: "fewer fills than its status lists, the others beyond its trades' reach", o: &OrderResponse{UpdatedAt: types.Time(read), Status: "PARTIALLY FILLED @ 100.0(0.25), PARTIALLY FILLED @ 100.0(0.5)"},
			trades: []AccountTradeResponse{trade(read, 0.5)},
		},
		{
			name: "a sell in the read's millisecond its status does not list, after one it does", o: &OrderResponse{UpdatedAt: types.Time(read), Status: "PARTIALLY FILLED @ 100.0(-0.25)"},
			trades: []AccountTradeResponse{trade(read.Add(-time.Second), -0.25), trade(read, -0.25)}, exp: true,
		},
		{
			name: "a fill of 0.00000001 in the read's millisecond, after one of 100 its status lists", o: &OrderResponse{UpdatedAt: types.Time(read), Status: "PARTIALLY FILLED @ 100.0(100)"},
			trades: []AccountTradeResponse{trade(read.Add(-time.Second), 100), trade(read, 0.00000001)}, exp: true,
		},
		{name: "more fills than a status cut without a mark lists", o: &OrderResponse{UpdatedAt: types.Time(read), Status: "(0.1), PARTIALLY FILLED @ 100.0(0.2)"}, trades: []AccountTradeResponse{trade(read, 0.1), trade(read, 0.1), trade(read, 0.2)}},
		{name: "a fill after the read of an order without its update time", o: &OrderResponse{Status: "ACTIVE"}, trades: []AccountTradeResponse{trade(read, 0.25)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, isOrderReadBehindTrades(tc.o, tc.trades), "isOrderReadBehindTrades should report whether %s leaves the read behind", tc.name)
		})
	}
}

func TestCutOrderExecutedAmount(t *testing.T) { //nolint:tparallel // serial subtests share trades in order
	t.Parallel()
	read := time.Now().Add(-time.Hour)
	trades := []AccountTradeResponse{
		{ExecutedAt: types.Time(read.Add(-time.Minute)), ExecutedAmount: 0.1},
		{ExecutedAt: types.Time(read.Add(-time.Second)), ExecutedAmount: 0.2},
		{ExecutedAt: types.Time(read), ExecutedAmount: 0.2},
		{ExecutedAt: types.Time(read.Add(time.Second)), ExecutedAmount: 0.3},
	}
	// The order, placed for 1, was lowered to 0.8, so its original amount less what remains, 0.7, is more than it executed
	cut := "... 100.0(0.1), PARTIALLY FILLED @ 100.0(0.2), PARTIALLY FILLED @ 100.0(0.2)"

	// The cases share trades in order, so each also checks that cutOrderExecutedAmount leaves them as they were
	for _, tc := range []struct {
		name   string
		o      *OrderResponse
		trades []AccountTradeResponse
		exp    string
	}{
		{name: "an order within its trades' reach", o: &OrderResponse{CreatedAt: types.Time(read.Add(-time.Hour)), UpdatedAt: types.Time(read), Amount: 0.3, OriginalAmount: 1, Status: cut}, trades: trades, exp: "0.5"},
		{name: "an order created nine and a half days before its read, within its trades' reach", o: &OrderResponse{CreatedAt: types.Time(read.Add(-228 * time.Hour)), UpdatedAt: types.Time(read), Amount: 0.3, OriginalAmount: 1, Status: cut}, trades: trades, exp: "0.5"},
		{
			name: "an order within its trades' reach whose cut status still lists every fill", trades: trades, exp: "0.5",
			o: &OrderResponse{CreatedAt: types.Time(read.Add(-time.Hour)), UpdatedAt: types.Time(read), Amount: 0.3, OriginalAmount: 1, Status: "...LLED @ 100.0(0.1), PARTIALLY FILLED @ 100.0(0.2), PARTIALLY FILLED @ 100.0(0.2)"},
		},
		{
			name: "a sell within its trades' reach", o: &OrderResponse{CreatedAt: types.Time(read.Add(-time.Hour)), UpdatedAt: types.Time(read), Amount: -0.3, OriginalAmount: -1, Status: "... 100.0(-0.1), PARTIALLY FILLED @ 100.0(-0.2), PARTIALLY FILLED @ 100.0(-0.2)"},
			trades: []AccountTradeResponse{
				{ExecutedAt: types.Time(read.Add(-time.Minute)), ExecutedAmount: -0.1},
				{ExecutedAt: types.Time(read.Add(-time.Second)), ExecutedAmount: -0.2},
				{ExecutedAt: types.Time(read), ExecutedAmount: -0.2},
				{ExecutedAt: types.Time(read.Add(time.Second)), ExecutedAmount: -0.3},
			},
			exp: "0.5",
		},
		{
			name: "an order within its trades' reach whose newest trade is listed first", o: &OrderResponse{CreatedAt: types.Time(read.Add(-time.Hour)), UpdatedAt: types.Time(read), Amount: 0.3, OriginalAmount: 1, Status: cut},
			trades: []AccountTradeResponse{trades[3], trades[2], trades[1], trades[0]}, exp: "0.5",
		},
		{
			name: "an order within its trades' reach whose fills of 0.1 and 0.2 add up exactly", o: &OrderResponse{CreatedAt: types.Time(read.Add(-time.Hour)), UpdatedAt: types.Time(read), Amount: 0.3, OriginalAmount: 1, Status: "... 100.0(0.1), PARTIALLY FILLED @ 100.0(0.2)"},
			trades: trades[:2], exp: "0.3",
		},
		{name: "an order beyond its trades' reach", o: &OrderResponse{CreatedAt: types.Time(read.Add(-11 * 24 * time.Hour)), UpdatedAt: types.Time(read), Amount: 0.3, OriginalAmount: 1, Status: cut}, trades: trades, exp: "0.7"},
		{name: "an order beyond its trades' reach raised by more than it executed, and no trades within it", o: &OrderResponse{CreatedAt: types.Time(read.Add(-11 * 24 * time.Hour)), UpdatedAt: types.Time(read), Amount: 1.2, OriginalAmount: 1, Status: cut}, exp: "0.4"},
		{name: "an order beyond its trades' reach, last updated within it", o: &OrderResponse{CreatedAt: types.Time(read.Add(30*time.Minute - orderTradesReach)), UpdatedAt: types.Time(read), Amount: 0.3, OriginalAmount: 1, Status: cut}, trades: trades, exp: "0.7"},
		{name: "an order beyond its trades' reach whose trades count more than its estimate", o: &OrderResponse{UpdatedAt: types.Time(read), Amount: 0.9, OriginalAmount: 1, Status: cut}, trades: trades, exp: "0.5"},
		{name: "an order within its trades' reach whose trades count less than its status lists", o: &OrderResponse{CreatedAt: types.Time(read.Add(-time.Hour)), UpdatedAt: types.Time(read), Amount: 0.3, OriginalAmount: 1, Status: cut}, trades: trades[:1], exp: "0.7"},
		{name: "an order within its trades' reach whose trades come back empty, and no fill listed in full", o: &OrderResponse{CreatedAt: types.Time(read.Add(-time.Hour)), UpdatedAt: types.Time(read), Amount: 0.3, OriginalAmount: 1, Status: "... 100.0(0.2)"}, exp: "0.7"},
		{name: "an order within its trades' reach whose only trade is since the read, and no fill listed in full", o: &OrderResponse{CreatedAt: types.Time(read.Add(-time.Hour)), UpdatedAt: types.Time(read), Amount: 0.3, OriginalAmount: 1, Status: "... 100.0(0.2)"}, trades: trades[3:], exp: "0.7"},
		{name: "an order without its update time", o: &OrderResponse{CreatedAt: types.Time(read.Add(-time.Hour)), Amount: 0.3, OriginalAmount: 1, Status: cut}, trades: trades, exp: "0.7"},
		{name: "an order without its update time whose status lists no fill in full", o: &OrderResponse{CreatedAt: types.Time(read.Add(-time.Hour)), Amount: 0.3, OriginalAmount: 1, Status: "... 100.0(0.2)"}, trades: trades, exp: "0.7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := cutOrderExecutedAmount(tc.o, tc.trades)
			assert.Truef(t, decimal.MustFromString(tc.exp).Equal(got), "cutOrderExecutedAmount should report %s executed for %s, got %s", tc.exp, tc.name, got)
		})
	}
}

func TestOrderTradedAmount(t *testing.T) {
	t.Parallel()
	read := time.UnixMilli(1_800_000_000_000)
	// The first fill is timed before the order, as by another clock
	o := &OrderResponse{ID: 18, CreatedAt: types.Time(read.Add(time.Millisecond - time.Second)), UpdatedAt: types.Time(read)}
	assert.True(t, orderTradedAmount(o, nil).IsZero(), "orderTradedAmount should count nothing without trades")
	for side, sign := range map[order.Side]float64{order.Buy: 1, order.Sell: -1} {
		t.Run(side.String(), func(t *testing.T) {
			t.Parallel()
			// A fill made since the order was read and another order's trade count for nothing
			executed := orderTradedAmount(o, []AccountTradeResponse{
				{OrderID: 18, ExecutedAt: types.Time(read.Add(-time.Second)), ExecutedAmount: 0.1 * sign},
				{OrderID: 18, ExecutedAt: types.Time(read), ExecutedAmount: 0.2 * sign},
				{OrderID: 18, ExecutedAt: types.Time(read.Add(time.Millisecond)), ExecutedAmount: 0.4 * sign},
				{OrderID: 99, ExecutedAt: types.Time(read), ExecutedAmount: 5 * sign},
			})
			assert.Truef(t, decimal.MustFromString("0.3").Equal(executed), "orderTradedAmount should count 0.3 executed, got %s", executed)
		})
	}
}

func TestCountOrderExecutedAmount(t *testing.T) {
	t.Parallel()
	const (
		cut     = "... 100.0(0.1), PARTIALLY FILLED @ 100.0(0.2)"
		refused = `["error",10020,"symbol: invalid"]`
	)
	now := time.UnixMilli(time.Now().UnixMilli())
	read := now.Add(-time.Hour)
	// One order is half an hour inside orderTradesReach and the other half an hour past it
	recent, old := now.Add(30*time.Minute-orderTradesReach), now.Add(-30*time.Minute-orderTradesReach)
	record := func(id, orderID uint64, at time.Time, amount string) string {
		return (&testOrderRecord{id: orderID, symbol: "tBTCF0:USTF0", orderType: "LIMIT"}).trade(strconv.FormatUint(id, 10), timeParam(at), amount)
	}
	first, second := record(1, 18, recent, "0.1"), record(2, 18, read, "0.2")
	// A fill made since the order was read and another order's trade count for nothing
	later := record(4, 18, read.Add(time.Millisecond), "0.4")
	all := testRecords(later, record(3, 99, read, "5"), second, first)

	// The account's trades fill a page with another order's, the oldest of them the other side of the order's newest fill
	// under the same ID. The next page starts with that ID and holds a fill from the order's first millisecond
	page := make([]string, 0, tradesPageLimit)
	for i := range uint64(tradesPageLimit) {
		page = append(page, record(tradesPageLimit+1-i, 99, read.Add(-time.Duration(i)*time.Second), "-0.2"))
	}
	last := read.Add(-(tradesPageLimit - 1) * time.Second)
	window := func(from time.Time, end string) string {
		return `{"start":` + timeParam(from.Add(-time.Minute)) + end + `,"limit":10000,"sort":-1}`
	}
	for _, tc := range []struct {
		name    string
		created time.Time
		status  string
		own     string
		// account are the pages of the account's trades on the order's pair, and sent the requests for them
		account, sent []string
		exp           string
		err           error
	}{
		{name: "its own trades", created: recent, status: cut, own: testRecords(later, second, first), exp: "0.3"},
		{name: "a sell", created: recent, status: "... 100.0(-0.1), PARTIALLY FILLED @ 100.0(-0.2)", own: testRecords(record(2, 18, read, "-0.2"), record(1, 18, recent, "-0.1")), exp: "0.3"},
		{name: "a status cut inside a fill's words, which still lists every fill", created: recent, status: "...LLED @ 100.0(0.1), PARTIALLY FILLED @ 100.0(0.2)", own: testRecords(second, first), exp: "0.3"},
		{name: "its own trades, and no fill listed in full", created: recent, status: "... 100.0(0.2)", own: testRecords(second, first), exp: "0.3"},
		{name: "its own trades empty", created: recent, status: cut, own: `[]`, account: []string{all}, sent: []string{window(recent, "")}, exp: "0.3"},
		{name: "its own trades empty, and every fill listed", created: recent, status: "...LLED @ 100.0(0.1), PARTIALLY FILLED @ 100.0(0.2)", own: `[]`, account: []string{all}, sent: []string{window(recent, "")}, exp: "0.3"},
		{name: "its own trades empty, and no fill listed in full", created: recent, status: "... 100.0(0.1)", own: `[]`, account: []string{testRecords(first)}, sent: []string{window(recent, "")}, exp: "0.1"},
		{name: "its own trades short of the fills listed", created: recent, status: cut, own: testRecords(first), account: []string{all}, sent: []string{window(recent, "")}, exp: "0.3"},
		{
			name: "past orderTradesReach", created: old, status: cut, own: testRecords(record(2, 18, last, "0.2")), exp: "0.3",
			account: []string{testRecords(page...), testRecords(record(2, 99, last, "-0.2"), record(2, 18, last, "0.2"), record(1, 18, old, "0.1"))},
			sent:    []string{window(old, ""), window(old, `,"end":`+timeParam(last))},
		},
		{
			name: "its own trades empty, and the fill listed in full on both of two pages", created: recent, status: cut, own: `[]`, exp: "0.3",
			account: []string{testRecords(append(page[:tradesPageLimit-1:tradesPageLimit-1], record(2, 18, last, "0.2"))...), testRecords(record(2, 18, last, "0.2"), first)},
			sent:    []string{window(recent, ""), window(recent, `,"end":`+timeParam(last))},
		},
		{name: "every trade empty", created: recent, status: cut, own: `[]`, account: []string{`[]`}, sent: []string{window(recent, "")}, err: errOrderExecutedUnknown},
		{name: "every trade empty, and no fill listed in full", created: old, status: "... 100.0(0.1)", own: `[]`, account: []string{`[]`}, sent: []string{window(old, "")}, err: errOrderExecutedUnknown},
		{name: "every trade short of the fills listed", created: recent, status: cut, own: testRecords(first), account: []string{testRecords(first)}, sent: []string{window(recent, "")}, err: errOrderExecutedUnknown},
		{name: "the account's trades short of its own", created: old, status: cut, own: testRecords(second, first), account: []string{testRecords(second)}, sent: []string{window(old, "")}, err: errOrderExecutedUnknown},
		{name: "the account's trades refused", created: recent, status: cut, own: `[]`, account: []string{refused}, sent: []string{window(recent, "")}, err: request.ErrAuthRequestFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var sent []string
			ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err, "Reading the request should not error")
				mu.Lock()
				defer mu.Unlock()
				sent = append(sent, string(body))
				if !assert.Equal(t, "/v2/auth/r/trades/tBTCF0:USTF0/hist", r.URL.Path, "countOrderExecutedAmount should ask for the account's trades on the order's pair") ||
					!assert.LessOrEqual(t, len(sent), len(tc.account), "countOrderExecutedAmount should ask for no more pages than the account has") {
					http.Error(w, "unexpected request", http.StatusNotFound)
					return
				}
				reply := tc.account[len(sent)-1]
				if reply == refused {
					w.WriteHeader(http.StatusInternalServerError)
				}
				_, err = w.Write([]byte(reply))
				assert.NoError(t, err, "Writing the response should not error")
			}))
			var own []AccountTradeResponse
			require.NoError(t, json.Unmarshal([]byte(tc.own), &own), "Decoding the order's own trades must not error")
			executed, err := ex.countOrderExecutedAmount(t.Context(), &OrderResponse{ID: 18, Symbol: "tBTCF0:USTF0", Status: tc.status, CreatedAt: types.Time(tc.created), UpdatedAt: types.Time(read)}, own)
			assert.ErrorIs(t, err, tc.err, "countOrderExecutedAmount should return the error expected")
			exp := decimal.MustFromString(cmp.Or(tc.exp, "0"))
			assert.Truef(t, exp.Equal(executed), "countOrderExecutedAmount should count %s executed, got %s", exp, executed)
			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, tc.sent, sent, "countOrderExecutedAmount should send the requests expected for the account's trades")
		})
	}

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("The mock serves only the times it recorded, and this case asks from the order's")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		_, err := e.countOrderExecutedAmount(t.Context(), &OrderResponse{ID: 1, Symbol: "tBTCUSD", Status: cut, CreatedAt: types.Time(recent), UpdatedAt: types.Time(read)}, nil)
		assert.ErrorIs(t, err, errOrderExecutedUnknown, "countOrderExecutedAmount should count no trades for an order the account never placed")
	})
}

func TestOrderByID(t *testing.T) {
	t.Parallel()
	open := testOrderRecord{id: 1, symbol: "tBTCUSD", orderType: "EXCHANGE LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 100}
	other := testOrderRecord{id: 2, symbol: "tBTCUSD", orderType: "EXCHANGE LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 100}
	newer := other
	newer.id = 5
	closed := testOrderRecord{id: 3, symbol: "tBTCUSD", orderType: "EXCHANGE LIMIT", status: "EXECUTED @ 100.0(1)", original: 1, price: 100}
	// Serial, as orderByID is called again after these cases
	for _, tc := range []struct {
		name          string
		open, history []string
		id            uint64
		closed        bool
		err           error
	}{
		{name: "an open order", open: []string{testOrderRecords([]testOrderRecord{other, open})}, id: 1},
		{name: "an order from the history", open: []string{testOrderRecords([]testOrderRecord{other})}, history: []string{testOrderRecords([]testOrderRecord{closed})}, id: 3, closed: true},
		{name: "an order from the history beside a newer one", open: []string{testOrderRecords([]testOrderRecord{newer})}, history: []string{testOrderRecords([]testOrderRecord{newer, closed})}, id: 3, closed: true},
		{name: "the only order in the history", history: []string{testOrderRecords([]testOrderRecord{closed})}, id: 3, closed: true},
		{name: "an order neither open nor in the history", history: []string{testOrderRecords([]testOrderRecord{closed})}, id: 4, err: order.ErrOrderNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex, _ := newOrderReadsTestExchange(t, tc.open, tc.history, `[]`)
			got, gotClosed, err := ex.orderByID(t.Context(), tc.id)
			require.ErrorIsf(t, err, tc.err, "orderByID must return the expected error for %s", tc.name)
			if tc.err != nil {
				return
			}
			assert.Equalf(t, tc.id, got.ID, "orderByID should return %s", tc.name)
			assert.Equalf(t, tc.closed, gotClosed, "orderByID should report whether %s is from the history", tc.name)
		})
	}
	const refused = `["error",10020,"symbol: invalid"]`
	for _, tc := range []struct {
		name          string
		open, history []string
	}{
		{name: "the open orders", open: []string{refused}},
		{name: "the history", history: []string{refused}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, _ := newOrderReadsTestExchange(t, tc.open, tc.history, `[]`)
			_, _, err := ex.orderByID(t.Context(), 1)
			var apiErr *APIError
			assert.ErrorAsf(t, err, &apiErr, "orderByID should return the error Bitfinex reports reading %s", tc.name)
		})
	}
}

func TestOpenOrderDetails(t *testing.T) {
	t.Parallel()
	spot := testOrderRecord{id: 1, symbol: "tBTCUSD", orderType: "EXCHANGE LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 100}
	marginOrder := testOrderRecord{id: 2, symbol: "tBTCUSD", orderType: "LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 100}
	var mu sync.Mutex
	var paths []string
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		_, err := w.Write([]byte(testOrderRecords([]testOrderRecord{spot, marginOrder})))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	// The cases share ex and its recorded paths in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		p    currency.Pair
		a    asset.Item
		path string
		ids  []string
	}{
		{a: asset.Spot, path: "/v2/auth/r/orders", ids: []string{"1"}},
		{p: currency.NewBTCUSD(), a: asset.Margin, path: "/v2/auth/r/orders/tBTCUSD", ids: []string{"2"}},
		{a: asset.Empty, path: "/v2/auth/r/orders", ids: []string{"1", "2"}},
	} {
		t.Run(subtestName(tc.a.String()), func(t *testing.T) {
			got, err := ex.openOrderDetails(t.Context(), tc.p, tc.a)
			require.NoErrorf(t, err, "openOrderDetails must not error for %s %s", tc.a, tc.p)
			assert.Equalf(t, tc.ids, orderIDs(got), "openOrderDetails should return the open %s orders on %s", tc.a, tc.p)
			mu.Lock()
			assert.Equalf(t, tc.path, paths[len(paths)-1], "openOrderDetails should read the open %s orders on %s", tc.a, tc.p)
			mu.Unlock()
		})
	}
	_, err := ex.openOrderDetails(t.Context(), testFundingUSD, asset.MarginFunding)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "openOrderDetails should refuse funding, which takes offers rather than orders")
	_, err = newResponseServerExchange(t, `["error",10020,"symbol: invalid"]`).openOrderDetails(t.Context(), currency.EMPTYPAIR, asset.Spot)
	var apiErr *APIError
	assert.ErrorAs(t, err, &apiErr, "openOrderDetails should return the error Bitfinex reports")
	t.Run("an order of a type GCT does not know", func(t *testing.T) {
		t.Parallel()
		unknown := spot
		unknown.id, unknown.orderType = 3, "EXCHANGE NOVEL"
		_, err := newResponseServerExchange(t, testOrderRecords([]testOrderRecord{spot, unknown})).openOrderDetails(t.Context(), currency.EMPTYPAIR, asset.Spot)
		assert.ErrorIs(t, err, order.ErrUnrecognisedOrderType, "openOrderDetails should return the error of an order it cannot convert")
	})
}

func TestOrderDetails(t *testing.T) { //nolint:tparallel // serial subtests share e
	t.Parallel()
	orders := []OrderResponse{
		{ID: 1, Symbol: "tBTCUSD", Type: ExchangeOrderTypePrefix + OrderTypeLimit, Status: "ACTIVE", Amount: 1, OriginalAmount: 1},
		{ID: 2, Symbol: "tBTCUSD", Type: OrderTypeLimit, Status: "ACTIVE", Amount: -1, OriginalAmount: -1},
		// Unlike the first in every field orderDetail reads
		{
			ID: 4, ClientOrderID: 5, Symbol: "tETHUSD", Type: OrderTypeStopLimit, Status: "PARTIALLY FILLED @ 95.0(-0.5)", Amount: -1.5, OriginalAmount: -2, Price: 90,
			AuxiliaryLimitPrice: 95, AveragePrice: 95, Hidden: true, Flags: OrderFlagReduceOnly | OrderFlagPostOnly, Meta: json.RawMessage(`{"$F33":5}`),
			TimeInForce: types.Time(time.UnixMilli(1700000000003)), CreatedAt: types.Time(time.UnixMilli(1700000000001)), UpdatedAt: types.Time(time.UnixMilli(1700000000002)),
		},
	}
	details := make([]order.Detail, len(orders))
	for i := range orders {
		d, err := e.orderDetail(&orders[i])
		require.NoErrorf(t, err, "orderDetail must not error for order %d", orders[i].ID)
		details[i] = *d
	}
	assert.Equal(t, []string{"1", "2", "4"}, orderIDs(details), "orderDetail should give each order's own ID")
	// The cases share e and orders, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name   string
		orders []OrderResponse
		a      asset.Item
		exp    []order.Detail
	}{
		{name: "two orders, spot", orders: orders[:2], a: asset.Spot, exp: details[:1]},
		{name: "two orders, margin", orders: orders[:2], a: asset.Margin, exp: details[1:2]},
		{name: "two orders, no asset", orders: orders[:2], exp: details[:2]},
		{name: "three orders, spot", orders: orders, a: asset.Spot, exp: details[:1]},
		{name: "three orders, margin", orders: orders, a: asset.Margin, exp: details[1:]},
		{name: "three orders, no asset", orders: orders, exp: details},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := e.orderDetails(tc.orders, tc.a)
			require.NoError(t, err, "orderDetails must not error")
			assert.Equal(t, tc.exp, got, "orderDetails should return the asset's orders alone, or every order without an asset, each as its own record gives it")
		})
	}
	unknown := OrderResponse{ID: 3, Symbol: "tBTCUSD", Type: "NOVEL", OriginalAmount: 1}
	for name, refused := range map[string][]OrderResponse{"an order of an unknown type": {unknown}, "an order of an unknown type after another": {orders[0], unknown}} {
		t.Run(name, func(t *testing.T) {
			_, err := e.orderDetails(refused, asset.Spot)
			assert.ErrorIs(t, err, order.ErrUnrecognisedOrderType, "orderDetails should return the error of an order it cannot convert")
			assert.ErrorContains(t, err, "order 3:", "orderDetails should name the order it cannot convert")
		})
	}
}

func TestFilterOrders(t *testing.T) {
	t.Parallel()
	placed := time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
	ex := newTestExchange(t)
	for a, p := range testOrderAssetPairs {
		// full has every other field orderDetail sets, and plain all of them but full's flags
		full := order.Detail{
			Pair: p, Type: order.Limit, Date: placed, LastUpdated: placed, ClientOrderID: "7", TimeInForce: order.PostOnly, Status: order.PartiallyFilled,
			Price: 100, TriggerPrice: 90, Amount: 2, RemainingAmount: 1, ExecutedAmount: 1, AverageExecutedPrice: 99, HiddenOrder: true, ReduceOnly: true, Leverage: 3,
		}
		plain := full
		plain.TimeInForce, plain.HiddenOrder, plain.ReduceOnly = order.UnknownTIF, false, false
		// Each side's first and last two orders are the ones the pairs, type and times ask for, and each of the rest differs
		// in one of them
		buys := order.FilteredOrders{
			{Pair: p, Type: order.Limit, Date: placed},
			{Pair: testETHUSD, Type: order.Limit, Date: placed},
			{Pair: currency.NewPair(p.Base, currency.EUR), Type: order.Limit, Date: placed},
			{Pair: p, Type: order.Stop, Date: placed},
			{Pair: p, Type: order.Limit, Date: placed.Add(-2 * time.Hour)},
			{Pair: p, Type: order.Limit, Date: placed.Add(2 * time.Hour)},
			full,
			plain,
		}
		sells := slices.Clone(buys)
		for i := range buys {
			buys[i].Exchange, buys[i].AssetType, buys[i].Side, buys[i].OrderID = ex.Name, a, order.Buy, "buy "+strconv.Itoa(i)
			sells[i].Exchange, sells[i].AssetType, sells[i].Side, sells[i].OrderID = ex.Name, a, order.Sell, "sell "+strconv.Itoa(i)
		}
		for side, listed := range map[order.Side][]order.FilteredOrders{
			order.AnySide: {buys, sells},
			order.Buy:     {buys},
			order.Bid:     {buys},
			order.Long:    {buys},
			order.Sell:    {sells},
			order.Ask:     {sells},
			order.Short:   {sells},
		} {
			// Neither of these pairs has an order
			ltc, xrp := currency.NewPair(currency.LTC, currency.USD), currency.NewPair(currency.XRP, currency.EUR)
			for name, pairs := range map[string]currency.Pairs{
				"without other filters":                                 nil,
				"by pair, type and time":                                {ltc, p.Lower(), xrp},
				"by pair, type and time, the pairs the other way round": {xrp, p.Lower(), ltc},
			} {
				t.Run(a.String()+" "+side.String()+" "+name, func(t *testing.T) {
					t.Parallel()
					req := order.MultiOrderRequest{AssetType: a, Side: side, Type: order.AnyType}
					exp := slices.Concat(listed...)
					if pairs != nil {
						req.Pairs, req.Type, req.StartTime, req.EndTime = pairs, order.Limit, placed.Add(-time.Hour), placed.Add(time.Hour)
						exp = nil
						for _, orders := range listed {
							exp = append(append(exp, orders[0]), orders[len(orders)-2:]...)
						}
					}
					asked := req
					asked.Pairs = slices.Clone(req.Pairs)
					assert.ElementsMatch(t, exp, ex.filterOrders(&req, slices.Concat(buys, sells)), "filterOrders should take the side's orders the other filters ask for, by whichever name the side is given")
					assert.Equal(t, asked, req, "filterOrders should leave the request as it was asked")
				})
			}
		}
	}
}

// checkSideNames checks that a listing takes a side's orders by every name for the side, for each asset, with and
// without its other filters, and leaves its request as it was asked
func checkSideNames(t *testing.T, status string, list func(*Exchange, context.Context, *order.MultiOrderRequest) (order.FilteredOrders, error)) {
	t.Helper()
	placed := time.UnixMilli(1678987199446)
	for a, p := range testOrderAssetPairs {
		symbol, err := orderSymbol(a, p)
		require.NoErrorf(t, err, "orderSymbol must not error for %s", p)
		buy := testOrderRecord{id: 1, symbol: symbol, orderType: "LIMIT", status: status, amount: 1, original: 1, price: 100, meta: `{"$F33":10}`, createdAt: strconv.FormatInt(placed.UnixMilli(), 10)}
		buyStop := buy
		buyStop.id, buyStop.orderType = 3, "STOP"
		if a == asset.Spot {
			buy.orderType, buyStop.orderType = "EXCHANGE LIMIT", "EXCHANGE STOP"
		}
		sell, sellStop := buy, buyStop
		sell.id, sell.amount, sell.original = 2, -1, -1
		sellStop.id, sellStop.amount, sellStop.original = 4, -1, -1
		ex := newResponseServerExchange(t, testOrderRecords([]testOrderRecord{sellStop, buyStop, sell, buy}))
		buys, sells := []string{"1", "3"}, []string{"2", "4"}
		for side, listed := range map[order.Side][]string{order.Buy: buys, order.Bid: buys, order.Long: buys, order.Sell: sells, order.Ask: sells, order.Short: sells} {
			for _, filtered := range []bool{false, true} {
				t.Run(a.String()+" "+side.String()+", filtered by pair, type and time "+strconv.FormatBool(filtered), func(t *testing.T) {
					t.Parallel()
					exp, req := listed, order.MultiOrderRequest{AssetType: a, Side: side, Type: order.AnyType}
					if filtered {
						req.Pairs, req.Type, req.StartTime, req.EndTime = currency.Pairs{p}, order.Limit, placed.Add(-time.Hour), placed.Add(time.Hour)
						exp = listed[:1]
					}
					asked := req
					asked.Pairs = slices.Clone(req.Pairs)
					orders, err := list(ex, t.Context(), &req)
					require.NoError(t, err, "the listing must not error")
					assert.ElementsMatch(t, exp, orderIDs(orders), "the listing should return the side's orders its other filters ask for")
					assert.Equal(t, asked, req, "the listing should leave its request as it was asked")
				})
			}
		}
	}
}

func TestGetActiveOrders(t *testing.T) {
	t.Parallel()
	t.Run("every name for a side", func(t *testing.T) {
		t.Parallel()
		checkSideNames(t, "ACTIVE", (*Exchange).GetActiveOrders)
	})
	// Bitfinex returns every open order, so the request's pairs, side and type select from them
	ethBuy := testOrderRecord{id: 1, symbol: "tETHUSD", orderType: "LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 100}
	btcSell := testOrderRecord{id: 2, symbol: "tBTCUSD", orderType: "LIMIT", status: "ACTIVE", amount: -1, original: -1, price: 70000}
	btcStop := testOrderRecord{id: 3, symbol: "tBTCUSD", orderType: "STOP", status: "ACTIVE", amount: 1, original: 1, price: 80000}
	ex := newResponseServerExchange(t, testOrderRecords([]testOrderRecord{ethBuy, btcSell, btcStop}))
	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name string
		req  order.MultiOrderRequest
		ids  []string
	}{
		{name: "a pair", req: order.MultiOrderRequest{AssetType: asset.Margin, Pairs: currency.Pairs{currency.NewBTCUSD()}, Side: order.AnySide, Type: order.AnyType}, ids: []string{"2", "3"}},
		{name: "a side", req: order.MultiOrderRequest{AssetType: asset.Margin, Side: order.Sell, Type: order.AnyType}, ids: []string{"2"}},
		{name: "a type", req: order.MultiOrderRequest{AssetType: asset.Margin, Side: order.AnySide, Type: order.Stop}, ids: []string{"3"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			orders, err := ex.GetActiveOrders(t.Context(), &tc.req)
			require.NoErrorf(t, err, "GetActiveOrders must not error for %s", tc.name)
			assert.ElementsMatchf(t, tc.ids, orderIDs(orders), "GetActiveOrders should return the open orders of %s alone", tc.name)
		})
	}
	// Both Bitcoin orders were last updated an hour after the Ether order, when the stop was created
	btcSell.updatedAt = "1678990799448"
	btcStop.createdAt, btcStop.updatedAt = "1678990799446", "1678990799448"
	start, end := time.UnixMilli(1678987000000), time.UnixMilli(1678988000000)
	for _, tc := range []struct {
		name       string
		pairs      currency.Pairs
		start, end time.Time
		ids        []string
	}{
		{name: "orders created an hour apart, with no window", ids: []string{"1", "2", "3"}},
		{name: "a window", start: start, end: end, ids: []string{"1", "2"}},
		{name: "a pair in a window", pairs: currency.Pairs{currency.NewBTCUSD()}, start: start, end: end, ids: []string{"2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			orders, err := newResponseServerExchange(t, testOrderRecords([]testOrderRecord{ethBuy, btcSell, btcStop})).
				GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Margin, Pairs: tc.pairs, Side: order.AnySide, Type: order.AnyType, StartTime: tc.start, EndTime: tc.end})
			require.NoErrorf(t, err, "GetActiveOrders must not error for %s", tc.name)
			assert.ElementsMatch(t, tc.ids, orderIDs(orders), "GetActiveOrders should return the open orders created in the window, if any, alone, on the pair given, if any")
		})
	}
	_, err := newRefusingServerExchange(t, `["error",10100,"apikey: invalid"]`).GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Margin, Side: order.AnySide, Type: order.AnyType})
	var apiErr *APIError
	assert.ErrorAs(t, err, &apiErr, "GetActiveOrders should return the error Bitfinex reports")
	_, err = e.GetActiveOrders(t.Context(), nil)
	assert.ErrorIs(t, err, order.ErrGetOrdersRequestIsNil, "GetActiveOrders should reject a nil request")
	unreadable := testOrderRecord{id: 1, symbol: "tX", orderType: "LIMIT", status: "ACTIVE", amount: 1, original: 1, price: 100}
	_, err = newResponseServerExchange(t, testOrderRecords([]testOrderRecord{unreadable})).GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Margin, Side: order.AnySide, Type: order.AnyType})
	assert.ErrorIs(t, err, errSymbolUnparsable, "GetActiveOrders should report an order it cannot read")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, a := range []asset.Item{asset.Spot, asset.Margin} {
		t.Run(a.String(), func(t *testing.T) {
			orders, err := e.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: a, Side: order.AnySide, Type: order.AnyType})
			require.NoErrorf(t, err, "GetActiveOrders must not error for %s", a)
			for i := range orders {
				assert.Equalf(t, a, orders[i].AssetType, "GetActiveOrders should return %s orders alone", a)
			}
			if mockTests && a == asset.Margin {
				require.Len(t, orders, 1, "GetActiveOrders must return the open margin order")
				assert.Equal(t, "33950998275", orders[0].OrderID, "GetActiveOrders should return the open order")
			}
		})
	}
}

func TestGetOrderHistory(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	histories := map[string]currency.Pairs{"/v2/auth/r/orders/hist": nil, "/v2/auth/r/orders/tETHUSD/hist": {testETHUSD}}
	// cancelledOrders returns the orders created at the times given, their IDs counting down from the newest's. Bitfinex
	// bounds the history by when its orders were created, and each of these was updated an hour later, so a page ending at an
	// update time would return the same orders again rather than reach the oldest
	cancelledOrders := func(symbol string, newest uint64, times []int64) (row func(i int) string, ids []string) {
		rows := make([]string, len(times))
		ids = make([]string, len(times))
		for i, createdAt := range times {
			o := testOrderRecord{
				id: newest - uint64(i), symbol: symbol, orderType: "EXCHANGE LIMIT", status: "CANCELED", amount: 1, original: 1, price: 100,
				createdAt: strconv.FormatInt(createdAt, 10), updatedAt: strconv.FormatInt(createdAt+time.Hour.Milliseconds(), 10),
			}
			rows[i], ids[i] = o.String(), strconv.FormatUint(o.id, 10)
		}
		return func(i int) string { return rows[i] }, ids
	}

	const createdFrom = 1678987199446
	overAPage := make([]int64, ordersHistoryPageLimit+1)
	for i := range overAPage {
		overAPage[i] = createdFrom + int64(ordersHistoryPageLimit-i)
	}
	tomorrow := time.Now().Add(24 * time.Hour).Truncate(time.Millisecond)
	for _, tc := range []struct {
		name       string
		times      []int64
		start, end time.Time
		// after is how many of the orders were created after the end
		after   int
		windows [][2]int64
	}{
		{name: "pages back through every order", times: overAPage, windows: [][2]int64{{0, 0}, {0, createdFrom + 1}}},
		{name: "one short of a page, all created at one time", times: slices.Repeat([]int64{createdFrom}, ordersHistoryPageLimit-1), windows: [][2]int64{{0, 0}}},
		{name: "an end with no start", times: []int64{createdFrom + 1, createdFrom}, end: time.UnixMilli(createdFrom), after: 1, windows: [][2]int64{{0, createdFrom}}},
		{name: "an end at the Unix epoch, as an unset protobuf timestamp gives", times: []int64{createdFrom + 1, createdFrom}, end: time.Unix(0, 0), windows: [][2]int64{{0, 0}}},
		{name: "a full page with an order created after an end still to come", times: slices.Concat([]int64{tomorrow.Add(time.Hour).UnixMilli()}, overAPage), end: tomorrow, after: 1, windows: [][2]int64{{0, 0}, {0, createdFrom + 2}}},
		{name: "a full page, all created in the millisecond of a start still to come", times: slices.Repeat([]int64{tomorrow.UnixMilli()}, ordersHistoryPageLimit), start: tomorrow.Add(750 * time.Microsecond), windows: [][2]int64{{tomorrow.UnixMilli(), 0}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			row, ids := cancelledOrders("tETHUSD", uint64(len(tc.times)), tc.times)
			for path, pairs := range histories {
				t.Run(subtestName(pairs.Join()), func(t *testing.T) {
					t.Parallel()
					var windows [][2]int64
					history, err := newHistoryWindowExchange(t, path, tc.times, row, &windows).GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: pairs, StartTime: tc.start, EndTime: tc.end, Side: order.AnySide, Type: order.AnyType})
					require.NoErrorf(t, err, "GetOrderHistory must not error for pairs %s", pairs)
					assert.Equalf(t, ids[tc.after:], orderIDs(history), "GetOrderHistory should return every order to the end, if any, once, newest first, for pairs %s", pairs)
					assert.Equalf(t, tc.windows, windows, "GetOrderHistory should read on after a full page alone, back from its oldest order, for pairs %s", pairs)
				})
			}
		})
	}

	t.Run("two pairs, the second with nothing but an order created after an end still to come", func(t *testing.T) {
		t.Parallel()
		row, ids := cancelledOrders("tETHUSD", uint64(len(overAPage)), overAPage)
		late := []int64{tomorrow.UnixMilli() + 1}
		lateRow, _ := cancelledOrders("tBTCUSD", 1, late)
		var windows [][2]int64
		history, err := newTestServerExchange(t, historyHandler(t, map[string]historyFixture{
			"/v2/auth/r/orders/tETHUSD/hist": {times: overAPage, row: row, windows: &windows},
			"/v2/auth/r/orders/tBTCUSD/hist": {times: late, row: lateRow, windows: &windows},
		})).GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{testETHUSD, currency.NewBTCUSD()}, EndTime: tomorrow, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetOrderHistory must not error for two pairs")
		assert.Equal(t, [][2]int64{{0, 0}, {0, createdFrom + 1}, {0, 0}}, windows, "GetOrderHistory should leave an end still to come out of each pair's first request")
		assert.Equal(t, ids, orderIDs(history), "GetOrderHistory should return the first pair's orders alone")
	})

	t.Run("a full page whose oldest order is at the start", func(t *testing.T) {
		t.Parallel()
		// Two orders are created at the start, one on each page
		start := time.UnixMilli(1678987199446)
		times := make([]int64, ordersHistoryPageLimit+2)
		for i := range ordersHistoryPageLimit {
			times[i] = start.UnixMilli() + int64(ordersHistoryPageLimit-1-i)
		}
		times[ordersHistoryPageLimit], times[ordersHistoryPageLimit+1] = start.UnixMilli(), start.UnixMilli()-1
		row, ids := cancelledOrders("tETHUSD", uint64(len(times)), times)
		want := ids[:ordersHistoryPageLimit+1]
		for path, pairs := range histories {
			for _, w := range []struct {
				name     string
				fraction time.Duration
				end      time.Time
				wireEnd  int64
			}{
				{name: "ending an hour after the start", end: start.Add(time.Hour), wireEnd: start.Add(time.Hour).UnixMilli()},
				{name: "with no end"},
				{name: "ending in 2500", end: time.Date(2500, time.January, 1, 0, 0, 0, 0, time.UTC)},
				{name: "starting between two milliseconds, ending in 2500", fraction: 750 * time.Microsecond, end: time.Date(2500, time.January, 1, 0, 0, 0, 0, time.UTC)},
			} {
				t.Run(subtestName(pairs.Join())+", "+w.name, func(t *testing.T) {
					t.Parallel()
					var windows [][2]int64
					ex := newHistoryWindowExchange(t, path, times, row, &windows)
					req := &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: slices.Clone(pairs), StartTime: start.Add(w.fraction), EndTime: w.end, Side: order.AnySide, Type: order.AnyType}
					asked := *req
					asked.Pairs = slices.Clone(req.Pairs)
					history, err := ex.GetOrderHistory(t.Context(), req)
					require.NoErrorf(t, err, "GetOrderHistory must not error for a full page whose oldest order is at the start, for pairs %s %s", pairs, w.name)
					assert.Equalf(t, want, orderIDs(history), "GetOrderHistory should return every order from the start once, newest first, for pairs %s %s", pairs, w.name)
					assert.Equalf(t, [][2]int64{{start.UnixMilli(), w.wireEnd}, {start.UnixMilli() - 1, start.UnixMilli()}}, windows, "GetOrderHistory should read the page ending at the start from a millisecond earlier, for pairs %s %s", pairs, w.name)
					assert.Equalf(t, asked, *req, "GetOrderHistory should leave the request as it was asked, for pairs %s %s", pairs, w.name)
				})
			}
		}

		t.Run("two pairs", func(t *testing.T) {
			t.Parallel()
			btcTimes := []int64{start.UnixMilli() + 10, start.UnixMilli(), start.UnixMilli() - 1}
			btcRow, _ := cancelledOrders("tBTCUSD", 3003, btcTimes)
			ethOrders := make([]string, len(want))
			for i := range want {
				ethOrders[i] = want[i] + " ETHUSD"
			}
			end := start.Add(time.Hour).UnixMilli()
			for _, tc := range []struct {
				name                  string
				end                   time.Time
				ethTimes              []int64
				exp                   []string
				ethWindows, btcWindow [][2]int64
			}{
				{
					name: "the first with a full page whose oldest order is at the start", end: time.UnixMilli(end), ethTimes: times,
					exp:        append(slices.Clone(ethOrders), "3003 BTCUSD", "3002 BTCUSD"),
					ethWindows: [][2]int64{{start.UnixMilli(), end}, {start.UnixMilli() - 1, start.UnixMilli()}}, btcWindow: [][2]int64{{start.UnixMilli(), end}},
				},
				{
					name: "the first with a full page whose oldest order is at the start, with no end", ethTimes: times,
					exp:        append(slices.Clone(ethOrders), "3003 BTCUSD", "3002 BTCUSD"),
					ethWindows: [][2]int64{{start.UnixMilli(), 0}, {start.UnixMilli() - 1, start.UnixMilli()}}, btcWindow: [][2]int64{{start.UnixMilli(), 0}},
				},
				{
					name: "the first with no orders", end: time.UnixMilli(end),
					exp:        []string{"3003 BTCUSD", "3002 BTCUSD"},
					ethWindows: [][2]int64{{start.UnixMilli(), end}}, btcWindow: [][2]int64{{start.UnixMilli(), end}},
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					var ethWindows, btcWindows [][2]int64
					ex := newTestServerExchange(t, historyHandler(t, map[string]historyFixture{
						"/v2/auth/r/orders/tETHUSD/hist": {times: tc.ethTimes, row: row, windows: &ethWindows},
						"/v2/auth/r/orders/tBTCUSD/hist": {times: btcTimes, row: btcRow, windows: &btcWindows},
					}))
					// The pairs carry a delimiter, which Bitfinex's symbols do not, in an order a sort would change
					req := &order.MultiOrderRequest{
						AssetType: asset.Spot, Pairs: currency.Pairs{currency.NewPairWithDelimiter("ETH", "USD", "/"), currency.NewPairWithDelimiter("BTC", "USD", "/")},
						StartTime: start, EndTime: tc.end, Side: order.AnySide, Type: order.AnyType,
					}
					asked := *req
					asked.Pairs = slices.Clone(req.Pairs)
					history, err := ex.GetOrderHistory(t.Context(), req)
					require.NoErrorf(t, err, "GetOrderHistory must not error for two pairs, %s", tc.name)
					got := make([]string, len(history))
					for i := range history {
						got[i] = history[i].OrderID + " " + history[i].Pair.Base.String() + history[i].Pair.Quote.String()
					}
					assert.Equalf(t, tc.exp, got, "GetOrderHistory should return each pair's orders from the start once, newest first, for two pairs, %s", tc.name)
					assert.Equalf(t, tc.ethWindows, ethWindows, "the first pair's history should be read for the window asked, for two pairs, %s", tc.name)
					assert.Equalf(t, tc.btcWindow, btcWindows, "the second pair's history should be read for the window asked, whatever the first's paging reached, for two pairs, %s", tc.name)
					assert.Equalf(t, asked, *req, "GetOrderHistory should leave the request as it was asked, for two pairs, %s", tc.name)
				})
			}
			t.Run("the second's history refused", func(t *testing.T) {
				t.Parallel()
				first, _ := cancelledOrders("tETHUSD", 101, []int64{start.UnixMilli() + 5})
				ex := newPathResponseServerExchange(t, map[string]string{
					"/v2/auth/r/orders/tETHUSD/hist": testRecords(first(0)),
					"/v2/auth/r/orders/tBTCUSD/hist": `["error",10001,"symbol: invalid"]`,
				})
				history, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{currency.NewPair(currency.ETH, currency.USD), currency.NewBTCUSD()}, StartTime: start, EndTime: time.UnixMilli(end), Side: order.AnySide, Type: order.AnyType})
				var apiErr *APIError
				require.ErrorAs(t, err, &apiErr, "GetOrderHistory must return the error Bitfinex reports")
				assert.Equal(t, &APIError{Code: 10001, Message: "symbol: invalid"}, apiErr, "GetOrderHistory should return the error of the second pair's history")
				assert.Nil(t, history, "GetOrderHistory should return no orders of the first pair without the second's")
			})
		})
	})

	t.Run("a window around the present", func(t *testing.T) {
		t.Parallel()
		// Bitfinex's clock is ahead of this computer's, so its newest orders were created after the present. It takes a second
		// to send each, so an end in a second has passed by the time they are read
		now := time.Date(2026, 10, 15, 13, 0, 0, 123_750_000, time.UTC)
		present := now.UnixMilli()
		soon := time.UnixMilli(present + 1000)
		times := []int64{present + 1001, present + 1000, present + 500, present, present - 1}
		orders, ids := cancelledOrders("tETHUSD", 5, times)
		row := func(i int) string { time.Sleep(time.Second); return orders(i) }
		for name, tc := range map[string]struct {
			start, end time.Time
			windows    [][2]int64
			exp        []string
			err        error
		}{
			"ending now":                               {start: now.Add(-time.Millisecond), end: now, windows: [][2]int64{{present - 1, present}}, exp: ids[3:]},
			"ending in under a millisecond":            {start: now.Add(-time.Microsecond), end: now.Add(time.Microsecond), windows: [][2]int64{{present, 0}}, exp: ids[3:4]},
			"ending in a second":                       {start: now, end: soon, windows: [][2]int64{{present, 0}}, exp: ids[1:4]},
			"ending in a second, between milliseconds": {start: now, end: soon.Add(750 * time.Microsecond), windows: [][2]int64{{present, 0}}, exp: ids[1:4]},
			"ending in a second, with no start":        {end: soon, windows: [][2]int64{{0, 0}}, exp: ids[1:]},
			"ending in a second, from the Unix epoch":  {start: time.Unix(0, 0), end: soon, exp: []string{}, err: common.ErrDateUnset},
			"starting in a second, with no end":        {start: soon, windows: [][2]int64{{present + 1000, 0}}, exp: ids[:2]},
			"starting in under a millisecond":          {start: now.Add(time.Microsecond), end: soon, exp: []string{}, err: common.ErrStartAfterTimeNow},
			"starting and ending in a second":          {start: soon, end: soon, exp: []string{}, err: common.ErrStartEqualsEnd},
			"ending in a second, reversed":             {start: soon.Add(time.Second), end: soon, exp: []string{}, err: common.ErrStartAfterEnd},
		} {
			for path, pairs := range histories {
				t.Run(name+", for "+subtestName(pairs.Join()), func(t *testing.T) {
					t.Parallel()
					synctest.Test(t, func(t *testing.T) {
						time.Sleep(time.Until(now))
						var windows [][2]int64
						req := &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: pairs, StartTime: tc.start, EndTime: tc.end, Side: order.AnySide, Type: order.AnyType}
						asked := *req
						history, err := newHistoryWindowExchange(t, path, times, row, &windows).GetOrderHistory(t.Context(), req)
						require.ErrorIs(t, err, tc.err, "GetOrderHistory must refuse only a window it cannot read")
						assert.Equal(t, tc.windows, windows, "GetOrderHistory should ask for the expected windows")
						assert.Equal(t, tc.exp, orderIDs(history), "GetOrderHistory should return only the expected orders, newest first")
						assert.Equal(t, asked, *req, "GetOrderHistory should leave the request as it was asked")
					})
				})
			}
		}
	})

	t.Run("every name for a side", func(t *testing.T) {
		t.Parallel()
		checkSideNames(t, "CANCELED", (*Exchange).GetOrderHistory)
	})

	t.Run("history", func(t *testing.T) {
		t.Parallel()
		// The history reports an order whose remainder was cancelled PARTIALLY FILLED, and holds margin orders beside spot's
		partial := testOrderRecord{id: 33963608932, symbol: "tETHUSD", orderType: "EXCHANGE LIMIT", status: "PARTIALLY FILLED @ 100.0(0.25)", amount: 0.75, original: 1, price: 100}
		older, onMargin := partial, partial
		older.id, onMargin.id, onMargin.orderType = 33963608931, 33963608930, "LIMIT"
		for _, tc := range []struct {
			name   string
			orders []testOrderRecord
			exp    []string
		}{
			{name: "one order", orders: []testOrderRecord{partial}, exp: []string{"33963608932"}},
			{name: "two orders and a margin order", orders: []testOrderRecord{partial, older, onMargin}, exp: []string{"33963608932", "33963608931"}},
		} {
			body := testOrderRecords(tc.orders)
			ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Containsf(t, histories, r.URL.Path, "GetOrderHistory should read the history, not %s", r.URL.Path)
				_, err := w.Write([]byte(body))
				assert.NoError(t, err, "Writing the response should not error")
			}))
			// The cases share ex in order, so each also checks that a call keeps nothing from the last
			for _, pairs := range []currency.Pairs{nil, {currency.NewPair(currency.ETH, currency.USD)}} {
				t.Run(tc.name+" for "+subtestName(pairs.Join()), func(t *testing.T) {
					history, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: pairs, Side: order.AnySide, Type: order.AnyType})
					require.NoErrorf(t, err, "GetOrderHistory must not error for pairs %s", pairs)
					assert.Equalf(t, tc.exp, orderIDs(history), "GetOrderHistory should return the spot orders alone for pairs %s", pairs)
					for i := range history {
						assert.Equalf(t, order.PartiallyFilledCancelled, history[i].Status, "GetOrderHistory should report a partially filled order from the history cancelled, its remainder no longer in the book, for pairs %s", pairs)
					}
				})
			}
		}
		ex := newRefusingTestExchange(t)
		_, err := ex.GetOrderHistory(t.Context(), nil)
		assert.ErrorIs(t, err, order.ErrGetOrdersRequestIsNil, "GetOrderHistory should refuse a nil request")
		_, err = ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{testDerivativePair}, Side: order.AnySide, Type: order.AnyType})
		assert.ErrorIs(t, err, errPairNotOfAsset, "GetOrderHistory should refuse a pair the asset does not trade")
		unknownType := newResponseServerExchange(t, `[[33963608937,null,null,"tETHUSD",null,null,1,1,"NOVEL"]]`)
		// The cases share unknownType in order, so each also checks that a call keeps nothing from the last
		for _, pairs := range []currency.Pairs{nil, {currency.NewPair(currency.ETH, currency.USD)}} {
			t.Run("errors for "+subtestName(pairs.Join()), func(t *testing.T) {
				req := &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: pairs, Side: order.AnySide, Type: order.AnyType}
				_, err = newRefusingServerExchange(t, `["error",10020,"symbol: invalid"]`).GetOrderHistory(t.Context(), req)
				var apiErr *APIError
				assert.ErrorAsf(t, err, &apiErr, "GetOrderHistory should return the error Bitfinex reports for pairs %s", pairs)
				_, err = unknownType.GetOrderHistory(t.Context(), req)
				assert.ErrorIsf(t, err, order.ErrUnrecognisedOrderType, "GetOrderHistory should refuse an order of an unknown type for pairs %s", pairs)
			})
		}

		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ctx := mockRequestContext(t)
		// The cases share e in order, so each also checks that a call keeps nothing from the last
		for _, pairs := range []currency.Pairs{nil, {currency.NewBTCUSD()}} {
			t.Run("account history for "+subtestName(pairs.Join()), func(t *testing.T) {
				orders, err := e.GetOrderHistory(ctx, &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: pairs, Side: order.AnySide, Type: order.AnyType})
				require.NoErrorf(t, err, "GetOrderHistory must not error for pairs %s", pairs)
				for i := range orders {
					assert.Equal(t, asset.Spot, orders[i].AssetType, "GetOrderHistory should return spot orders alone")
				}
			})
		}
	})
}

func TestGetDepositAddress(t *testing.T) {
	t.Parallel()
	ex := newRefusingTestExchange(t)
	ex.SkipAuthCheck = false
	ex.SetCredentials(nil)
	_, err := ex.GetDepositAddress(t.Context(), currency.EMPTYCODE, "", "")
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetDepositAddress must need a currency, before an account")
	t.Run("a currency without a transfer method", func(t *testing.T) {
		t.Parallel()
		ex := newPathResponseServerExchange(t, map[string]string{"/v2/conf/pub:map:tx:method": `[[["BITCOIN",["BTC"]]]]`})
		_, err := ex.GetDepositAddress(t.Context(), currency.NewCode("NOPE"), "", "")
		assert.ErrorIs(t, err, currency.ErrCurrencyNotSupported, "GetDepositAddress should return the shared error for a currency Bitfinex does not deposit")
	})
	t.Run("a currency without a tag", func(t *testing.T) {
		t.Parallel()
		got, err := newPathResponseServerExchange(t, map[string]string{
			"/v2/conf/pub:map:tx:method": `[[["ETHEREUM",["ETH"]]]]`,
			"/v2/auth/w/deposit/address": `[1568738594687,"acc_dep",null,null,[null,"ETHEREUM","ETH",null,"address",null],null,"SUCCESS","success"]`,
		}).GetDepositAddress(t.Context(), currency.ETH, "", "")
		require.NoError(t, err, "GetDepositAddress must not error for a currency without a tag")
		assert.Equal(t, &deposit.Address{Address: "address", Chain: "ethereum"}, got, "GetDepositAddress should return the chain the currency deposits over")
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	got, err := e.GetDepositAddress(t.Context(), currency.BTC, WalletTypeExchange, "")
	require.NoError(t, err, "GetDepositAddress must not error")
	assert.NotEmpty(t, got.Address, "GetDepositAddress should return an address")
	if mockTests {
		assert.Equal(t, "YOURADDRESS", got.Address, "GetDepositAddress should return the address Bitfinex gives")
	}
	assert.Equal(t, "bitcoin", got.Chain, "GetDepositAddress should return the method the address deposits over")
}

func TestGetDepositAddressTagsAndChains(t *testing.T) {
	t.Parallel()
	var deposits []string
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body string
		switch r.URL.Path {
		case "/v2/conf/pub:map:tx:method":
			body = `[[["BITCOIN",["BTC"]],["RIPPLE",["XRP"]],["TETHERUSE",["UST"]],["TETHERUSX",["UST"]]]]`
		case "/v2/auth/w/deposit/address":
			raw, err := io.ReadAll(r.Body)
			assert.NoError(t, err, "Reading the request should not error")
			deposits = append(deposits, string(raw))
			body = `[1568738594687,"acc_dep",null,null,[null,"RIPPLE","XRP",null,"2011546049","rLW9gnQo7BQhU6igk5keqYnH3TVrCxGRzm"],null,"SUCCESS","success"]`
		default:
			assert.Failf(t, "the test server should receive only the requests expected", "%s %s", r.Method, r.URL.Path)
		}
		_, err := w.Write([]byte(body))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	got, err := ex.GetDepositAddress(t.Context(), currency.XRP, "", "")
	require.NoError(t, err, "GetDepositAddress must not error for a currency with a tag")
	assert.Equal(t, &deposit.Address{Address: "rLW9gnQo7BQhU6igk5keqYnH3TVrCxGRzm", Tag: "2011546049", Chain: "ripple"}, got, "a tagged currency's address should be its pool address, with its tag")
	assert.Equal(t, []string{`{"wallet":"funding","method":"ripple"}`}, deposits, "GetDepositAddress should deposit into the funding wallet by default")

	_, err = ex.GetDepositAddress(t.Context(), currency.USDT, "", "")
	assert.ErrorIs(t, err, errTransferMethodNeeded, "GetDepositAddress should need a chain for a currency with several")
	chains, err := ex.GetAvailableTransferChains(t.Context(), currency.USDT)
	require.NoError(t, err, "GetAvailableTransferChains must not error for USDT")
	assert.Equal(t, []string{"tetheruse", "tetherusx"}, chains, "USDT, which Bitfinex names UST, should have both its chains")
	_, err = ex.GetDepositAddress(t.Context(), currency.BTC, "", "dogecoin")
	assert.ErrorIs(t, err, errTransferMethodUnknown, "GetDepositAddress should refuse a chain the currency has not")
	got, err = ex.GetDepositAddress(t.Context(), currency.USDT, "", "TetherUSX")
	require.NoError(t, err, "GetDepositAddress must not error for a chain the currency has")
	assert.Equal(t, "tetherusx", got.Chain, "GetDepositAddress should return the chain the address deposits over")
	assert.JSONEq(t, `{"wallet":"funding","method":"tetherusx"}`, deposits[len(deposits)-1], "GetDepositAddress should deposit over the chain named, as Bitfinex names it")

	var apiErr *APIError
	_, err = newPathResponseServerExchange(t, map[string]string{
		"/v2/conf/pub:map:tx:method": `[[["RIPPLE",["XRP"]]]]`,
		"/v2/auth/w/deposit/address": `["error",10100,"apikey: invalid"]`,
	}).GetDepositAddress(t.Context(), currency.XRP, "", "")
	assert.ErrorAs(t, err, &apiErr, "GetDepositAddress should return the error Bitfinex reports")
}

func TestGetAvailableTransferChains(t *testing.T) {
	t.Parallel()
	_, err := e.GetAvailableTransferChains(t.Context(), currency.EMPTYCODE)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetAvailableTransferChains must need a currency")
	for _, c := range []currency.Code{currency.BTC, currency.BTC.Lower()} {
		t.Run(c.String(), func(t *testing.T) {
			t.Parallel()
			chains, err := e.GetAvailableTransferChains(t.Context(), c)
			require.NoError(t, err, "GetAvailableTransferChains must not error")
			assert.Contains(t, chains, "bitcoin", "BTC should be transferred over bitcoin, however it is written")
		})
	}
	_, err = e.GetAvailableTransferChains(t.Context(), currency.NewCode("NOPE"))
	assert.ErrorIs(t, err, errTransferMethodUnknown, "GetAvailableTransferChains should report a currency without a method")
	assert.ErrorIs(t, err, currency.ErrCurrencyNotSupported, "GetAvailableTransferChains should return the shared error for a currency without a method")
	assert.ErrorContains(t, err, "NOPE", "GetAvailableTransferChains should name the currency without a method")
	for _, c := range []currency.Code{currency.USDT, currency.USDT.Lower()} {
		t.Run("no method for "+c.String(), func(t *testing.T) {
			t.Parallel()
			_, err := newPathResponseServerExchange(t, map[string]string{"/v2/conf/pub:map:tx:method": `[[["BITCOIN",["BTC"]]]]`}).GetAvailableTransferChains(t.Context(), c)
			assert.ErrorIs(t, err, currency.ErrCurrencyNotSupported, "GetAvailableTransferChains should return the shared error for a currency without a method")
			assert.ErrorContains(t, err, "no transfer method for currency "+c.String(), "GetAvailableTransferChains should name a currency as it was asked for, not by Bitfinex's UST")
		})
	}
}

func TestTransferMethod(t *testing.T) { //nolint:tparallel // serial subtests share ex in order
	t.Parallel()
	ex := newPathResponseServerExchange(t, map[string]string{"/v2/conf/pub:map:tx:method": `[[["BITCOIN",["BTC"]],["WIRE",["USD","EUR"]],["EURQ",["EURQ"]],["TETHERUSE",["UST"]],["TETHERUSX",["UST"]]]]`})
	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name  string
		c     currency.Code
		chain string
		exp   string
		err   error
	}{
		{name: "a currency with one method", c: currency.BTC, exp: "bitcoin"},
		{name: "a currency listed before another for its method", c: currency.USD, exp: "wire"},
		{name: "a currency listed after another for its method", c: currency.EUR, exp: "wire"},
		{name: "a method in another case", c: currency.BTC, chain: "BitCoin", exp: "bitcoin"},
		{name: "a method the currency has not", c: currency.BTC, chain: "tetheruse", err: errTransferMethodUnknown},
		{name: "the start of a method", c: currency.USDT, chain: "tetherus", err: errTransferMethodUnknown},
		{name: "a chain that starts with a method", c: currency.BTC, chain: "bitcoincash", err: errTransferMethodUnknown},
		{name: "the first of a currency's methods", c: currency.USDT, chain: "TetherUSE", exp: "tetheruse"},
		{name: "the last of a currency's methods", c: currency.USDT, chain: "TetherUSX", exp: "tetherusx"},
		{name: "a currency with several methods", c: currency.USDT, err: errTransferMethodNeeded},
		{name: "a currency without a method", c: currency.NewCode("NOPE"), err: errTransferMethodUnknown},
		{name: "no currency", err: currency.ErrCurrencyCodeEmpty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			method, err := ex.transferMethod(t.Context(), tc.c, tc.chain)
			if tc.err != nil {
				assert.ErrorIs(t, err, tc.err, "transferMethod should return the expected error")
				assert.Empty(t, method, "transferMethod should return no method")
				return
			}
			require.NoError(t, err, "transferMethod must not error")
			assert.Equal(t, tc.exp, method, "transferMethod should return the method as Bitfinex takes it")
		})
	}
	t.Run("an ended context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := ex.transferMethod(ctx, currency.BTC, "")
		assert.ErrorIs(t, err, context.Canceled, "transferMethod should read the methods with its caller's context")
	})
}

// newWithdrawalTestExchange returns an exchange that reads methods as Bitfinex's method map, and whose withdrawals are
// answered with record and their bodies added to sent
func newWithdrawalTestExchange(t *testing.T, methods, record string, sent *[]string) *Exchange {
	t.Helper()
	return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response := methods
		if r.URL.Path == "/v2/auth/w/withdraw" {
			body, err := io.ReadAll(r.Body)
			assert.NoError(t, err, "Reading the withdrawal's body should not error")
			*sent = append(*sent, string(body))
			response = `[1568742390999,"acc_wd-req",null,null,` + record + `,null,"SUCCESS","Your withdrawal request has been successfully submitted."]`
		}
		_, err := w.Write([]byte(response))
		assert.NoError(t, err, "Writing the response should not error")
	}))
}

func TestWithdrawCryptocurrencyFunds(t *testing.T) { //nolint:tparallel // the folded scenarios run together before the test's own call
	t.Parallel()
	// The scenarios run together, as they could when they were tests of their own, and before this test's own call
	t.Run("scenarios", func(t *testing.T) {
		t.Run("Lightning invoice", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name    string
				invoice string
				chain   string
				amount  float64
				fee     float64
				note    string
				travel  withdraw.TravelRule
				details string // what the note and the beneficiary add to the request
				err     error
			}{
				{name: "asking for no amount", invoice: "lnbc1invoice", amount: 0.001, err: errLightningInvoiceAmountMissing},
				{name: "asking for the amount", invoice: testLightningInvoice, amount: 0.0025},
				{name: "asking for the amount in upper case", invoice: strings.ToUpper(testLightningInvoice), amount: 0.0025},
				{name: "asking for the amount in trillionths", invoice: testLightningInvoicePico, amount: 0.00967878534},
				{name: "asking for the amount of 1,000 satoshis", invoice: "lnbc10u1" + testLightningInvoiceData, amount: 0.00001},
				{name: "asking for the amount of a satoshi", invoice: "lnbc10n1" + testLightningInvoiceData, amount: 0.00000001},
				{name: "asking for the amount of 1.001 bitcoin", invoice: "lnbc1001m1" + testLightningInvoiceData, amount: 1.001},
				{name: "asking for the amount of 0.200000001 bitcoin", invoice: "lnbc200000001n1" + testLightningInvoiceData, amount: 0.200000001},
				{name: "asking for the amount in trillionths in upper case", invoice: strings.ToUpper(testLightningInvoicePico), amount: 0.00967878534},
				{name: "asking for the amount over the chain named, with a fee given", invoice: testLightningInvoice, chain: "lnx", amount: 0.0025, fee: 0.0001},
				{name: "asking for the amount, with a note", invoice: testLightningInvoice, amount: 0.0025, note: "test", details: `,"note":"test"`},
				{name: "asking for the amount, for the account itself", invoice: testLightningInvoice, amount: 0.0025, travel: withdraw.TravelRule{IsSelf: true}, details: `,"travel_rule_tos":true,"beneficiary_self":true`},
				{
					name: "asking for the amount, with a beneficiary", invoice: testLightningInvoice, amount: 0.0025,
					travel:  withdraw.TravelRule{BeneficiaryName: "Mary Ann Smith", BeneficiaryFinancialInstitution: "Strawb Exchange Ltd"},
					details: `,"travel_rule_tos":true,"vasp_name":"Strawb Exchange Ltd","dest_firstname":"Mary Ann","dest_lastname":"Smith"`,
				},
				{name: "asking for another amount", invoice: testLightningInvoice, amount: 0.001, err: errLightningInvoiceAmountMismatch},
				{name: "asking for another amount over the chain named in upper case", invoice: testLightningInvoice, chain: "LNX", amount: 0.001, err: errLightningInvoiceAmountMismatch},
				{name: "asking for an amount the request rounds to eight decimals", invoice: testLightningInvoicePico, amount: 0.00967879, err: errLightningInvoiceAmountMismatch},
				{name: "asking for a millisatoshi more than the request", invoice: testLightningInvoicePico, amount: 0.00967878533, err: errLightningInvoiceAmountMismatch},
				{name: "asking for a tenth of a millisatoshi less than the request", invoice: testLightningInvoicePico, amount: 0.009678785341, err: errLightningInvoiceAmountMismatch},
				{name: "asking for a tenth of a millisatoshi more than the request", invoice: testLightningInvoicePico, amount: 0.009678785339, err: errLightningInvoiceAmountMismatch},
				{name: "asking for the request's amount less its fee", invoice: testLightningInvoice, amount: 0.0026, fee: 0.0001, err: errLightningInvoiceAmountMismatch},
				{name: "asking for the request's amount with its fee added", invoice: testLightningInvoice, amount: 0.0024, fee: 0.0001, err: errLightningInvoiceAmountMismatch},
				{name: "asking for 25 bitcoin, a millisatoshi less than the request", invoice: "lnbc251" + testLightningInvoiceData, amount: 25.00000000001, err: errLightningInvoiceAmountMismatch},
				{name: "for a request amount that is not a number", invoice: testLightningInvoice, amount: math.NaN(), err: errLightningInvoiceAmountMismatch},
				{name: "on testnet", invoice: "lntb2500u1" + testLightningInvoiceData, amount: 0.0025, err: errInvalidLightningInvoice},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					var sent []string
					ex := newWithdrawalTestExchange(t, `[[["LNX",["LNX"]]]]`, `[13080092,null,"lnx",null,"exchange",0.001,null,null,0]`, &sent)
					req := &withdraw.Request{Exchange: ex.Name, Currency: currency.NewCode("LNX"), Amount: tc.amount, Description: tc.note, Type: withdraw.Crypto, Crypto: withdraw.CryptoRequest{Address: tc.invoice, Chain: tc.chain, FeeAmount: tc.fee}, Travel: tc.travel}
					resp, err := ex.WithdrawCryptocurrencyFunds(t.Context(), req)
					require.ErrorIsf(t, err, tc.err, "WithdrawCryptocurrencyFunds must return the expected error for a Lightning invoice %s", tc.name)
					if tc.err != nil {
						assert.Emptyf(t, sent, "WithdrawCryptocurrencyFunds should send no withdrawal for a Lightning invoice %s", tc.name)
						return
					}
					assert.Equal(t, "13080092", resp.ID, "WithdrawCryptocurrencyFunds should return the withdrawal's ID")
					require.Len(t, sent, 1, "WithdrawCryptocurrencyFunds must send one withdrawal")
					assert.JSONEq(t, `{"wallet":"exchange","method":"lnx","invoice":"`+tc.invoice+`"`+tc.details+`}`, sent[0], "a Lightning withdrawal should send its invoice in place of an address and an amount, with its note and its beneficiary")
				})
			}
		})

		for _, tc := range []struct {
			name, tag string
			travel    withdraw.TravelRule
			sent      string
		}{
			{
				name: "travel rule", travel: withdraw.TravelRule{BeneficiaryName: "Mary Ann Smith", BeneficiaryFinancialInstitution: "Strawb Exchange Ltd"},
				sent: `"vasp_name":"Strawb Exchange Ltd","dest_firstname":"Mary Ann","dest_lastname":"Smith"`,
			},
			{
				name: "travel rule and address tag", tag: "12345", travel: withdraw.TravelRule{BeneficiaryName: "Mary Ann Smith", BeneficiaryFinancialInstitution: "Strawb Exchange Ltd"},
				sent: `"payment_id":"12345","vasp_name":"Strawb Exchange Ltd","dest_firstname":"Mary Ann","dest_lastname":"Smith"`,
			},
			{name: "travel rule for the account's own wallet", travel: withdraw.TravelRule{IsSelf: true}, sent: `"beneficiary_self":true`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var sent []string
				ex := newWithdrawalTestExchange(t, `[[["ETHEREUM",["ETH"]]]]`, `[13080092,null,"ethereum",null,"exchange",0.01,null,null,0.00135]`, &sent)
				w := &withdraw.Request{
					Exchange: ex.Name, Currency: currency.ETH, Amount: 0.01, Description: "test", Type: withdraw.Crypto,
					Crypto: withdraw.CryptoRequest{Address: "0x6C20eBD2222CE0F80971A5D2C4Da29e70a0B9b23", AddressTag: tc.tag},
					Travel: tc.travel,
				}
				_, err := ex.WithdrawCryptocurrencyFunds(t.Context(), w)
				require.NoError(t, err, "WithdrawCryptocurrencyFunds must not error")
				require.Len(t, sent, 1, "WithdrawCryptocurrencyFunds must send one withdrawal")
				assert.JSONEq(t, `{"wallet":"exchange","method":"ethereum","amount":"0.01","address":"0x6C20eBD2222CE0F80971A5D2C4Da29e70a0B9b23","note":"test","travel_rule_tos":true,`+tc.sent+`}`, sent[0], "a withdrawal should send its beneficiary's names and provider, or name the account itself")
			})
		}

		t.Run("named chain", func(t *testing.T) {
			t.Parallel()
			var sent []string
			ex := newWithdrawalTestExchange(t, `[[["TETHERUSE",["UST"]],["TETHERUSX",["UST"]]]]`, `[13080092,null,"tetherusx",null,"exchange",1,null,null,0.00135]`, &sent)
			req := &withdraw.Request{Exchange: ex.Name, Currency: currency.USDT, Amount: 1, Type: withdraw.Crypto, Crypto: withdraw.CryptoRequest{Address: "TQ1", Chain: "TetherUSX"}}
			resp, err := ex.WithdrawCryptocurrencyFunds(t.Context(), req)
			require.NoError(t, err, "WithdrawCryptocurrencyFunds must not error for a chain the currency has")
			assert.Equal(t, "13080092", resp.ID, "WithdrawCryptocurrencyFunds should return the withdrawal's ID")
			require.Len(t, sent, 1, "WithdrawCryptocurrencyFunds must send one withdrawal")
			assert.JSONEq(t, `{"wallet":"exchange","method":"tetherusx","amount":"1","address":"TQ1"}`, sent[0], "a withdrawal should go over the chain named, as Bitfinex names it")
			// The cases share the withdrawals sent, so they run in order. Only the last gives an amount, so the others also
			// check that a call leaves req's as it was
			for _, tc := range []struct {
				name, wallet, tag string
				fee, amount       float64
				body              string
			}{
				{name: "wallet and address tag", wallet: WalletTypeMargin, tag: "12345", body: `{"wallet":"margin","method":"tetherusx","amount":"1","address":"TQ1","payment_id":"12345"}`},
				{name: "wallet", wallet: WalletTypeMargin, body: `{"wallet":"margin","method":"tetherusx","amount":"1","address":"TQ1"}`},
				{name: "address tag", tag: "12345", body: `{"wallet":"exchange","method":"tetherusx","amount":"1","address":"TQ1","payment_id":"12345"}`},
				{name: "a fee, which Bitfinex sets", fee: 0.5, body: `{"wallet":"exchange","method":"tetherusx","amount":"1","address":"TQ1"}`},
				{name: "every digit of an amount", amount: 1234567.1234567892, body: `{"wallet":"exchange","method":"tetherusx","amount":"1234567.1234567892","address":"TQ1"}`},
			} {
				t.Run(tc.name, func(t *testing.T) {
					sent, req.WalletID, req.Crypto.AddressTag, req.Crypto.FeeAmount, req.Amount = nil, tc.wallet, tc.tag, tc.fee, cmp.Or(tc.amount, req.Amount)
					_, err := ex.WithdrawCryptocurrencyFunds(t.Context(), req)
					require.NoError(t, err, "WithdrawCryptocurrencyFunds must not error")
					require.Len(t, sent, 1, "WithdrawCryptocurrencyFunds must send one withdrawal")
					assert.JSONEq(t, tc.body, sent[0], "a withdrawal should leave the wallet named, or else the exchange wallet, for the address's tag, if any")
				})
			}
		})

		t.Run("failures", func(t *testing.T) {
			t.Parallel()
			_, err := e.WithdrawCryptocurrencyFunds(t.Context(), nil)
			require.ErrorIs(t, err, withdraw.ErrRequestCannotBeNil, "WithdrawCryptocurrencyFunds must reject a nil request")
			ex := newPathResponseServerExchange(t, map[string]string{
				"/v2/conf/pub:map:tx:method": `[[["TETHERUSE",["UST"]],["TETHERUSX",["UST"]]]]`,
				"/v2/auth/w/withdraw":        `["error",10100,"apikey: invalid"]`,
			})
			req := withdraw.Request{Exchange: ex.Name, Currency: currency.USDT, Amount: 1, Type: withdraw.Crypto, Crypto: withdraw.CryptoRequest{Address: "TQ1", Chain: "dogecoin"}}
			_, err = ex.WithdrawCryptocurrencyFunds(t.Context(), &req)
			assert.ErrorIs(t, err, errTransferMethodUnknown, "WithdrawCryptocurrencyFunds should refuse a chain the currency has not")
			unmoved := req
			unmoved.Currency = currency.NewCode("NOPE")
			t.Run("a currency without a chain", func(t *testing.T) {
				t.Parallel()
				_, err := ex.WithdrawCryptocurrencyFunds(t.Context(), &unmoved)
				assert.ErrorIs(t, err, currency.ErrCurrencyNotSupported, "WithdrawCryptocurrencyFunds should refuse a currency Bitfinex moves over no chain")
			})
			req.Crypto.Chain = "tetherusx"
			req.Travel.BeneficiaryName = "Satoshi"
			_, err = ex.WithdrawCryptocurrencyFunds(t.Context(), &req)
			assert.ErrorIs(t, err, errTravelRuleNameIncomplete, "WithdrawCryptocurrencyFunds should refuse a beneficiary without a last name")
			req.Travel.BeneficiaryName = ""
			var apiErr *APIError
			_, err = ex.WithdrawCryptocurrencyFunds(t.Context(), &req)
			assert.ErrorAs(t, err, &apiErr, "WithdrawCryptocurrencyFunds should return the error Bitfinex reports")
		})
	})

	// A withdrawal cannot be undone, so the live case asks for more than any account holds, to no address
	t.Run("live", func(t *testing.T) {
		if mockTests {
			t.Skip("The mock records no reply to a request built to be refused")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.WithdrawCryptocurrencyFunds(t.Context(), &withdraw.Request{
			Exchange: e.Name, Currency: currency.BTC, Amount: liveUnaffordableBitcoin, Type: withdraw.Crypto,
			Crypto: withdraw.CryptoRequest{Address: liveInvalidAddress},
		})
		requireRefusedOnMerits(t, err, "WithdrawCryptocurrencyFunds")
	})

	if mockTests && !e.HTTPRecording {
		resp, err := e.WithdrawCryptocurrencyFunds(t.Context(), &withdraw.Request{
			Exchange: e.Name, Currency: currency.ETH, Amount: 0.01, Description: "test", Type: withdraw.Crypto,
			Crypto: withdraw.CryptoRequest{Address: "0x6C20eBD2222CE0F80971A5D2C4Da29e70a0B9b23"},
		})
		require.NoError(t, err, "WithdrawCryptocurrencyFunds must not error")
		assert.Equal(t, &withdraw.ExchangeResponse{ID: "13080092", Status: NotificationStatusSuccess}, resp, "WithdrawCryptocurrencyFunds should return the withdrawal's ID")
	}
}

func TestWithdrawalTravelRule(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		travel withdraw.TravelRule
		exp    *TravelRuleDetails
		err    error
	}{
		{name: "none"},
		{name: "self", travel: withdraw.TravelRule{IsSelf: true, BeneficiaryName: "John Doe"}, exp: &TravelRuleDetails{BeneficiarySelf: true}},
		{name: "self, unnamed", travel: withdraw.TravelRule{IsSelf: true}, exp: &TravelRuleDetails{BeneficiarySelf: true}},
		{name: "self, with one name", travel: withdraw.TravelRule{IsSelf: true, BeneficiaryName: "Satoshi"}, exp: &TravelRuleDetails{BeneficiarySelf: true}},
		{name: "self, at a provider", travel: withdraw.TravelRule{IsSelf: true, BeneficiaryFinancialInstitution: "Strawb Exchange Ltd"}, exp: &TravelRuleDetails{BeneficiarySelf: true, VirtualAssetServiceProviderName: "Strawb Exchange Ltd"}},
		{name: "provider", travel: withdraw.TravelRule{BeneficiaryFinancialInstitution: "Strawb Exchange Ltd"}, exp: &TravelRuleDetails{VirtualAssetServiceProviderName: "Strawb Exchange Ltd"}},
		{name: "person", travel: withdraw.TravelRule{BeneficiaryName: "  John   Doe "}, exp: &TravelRuleDetails{FirstName: "John", LastName: "Doe"}},
		{name: "one name", travel: withdraw.TravelRule{BeneficiaryName: "Satoshi"}, err: errTravelRuleNameIncomplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := withdrawalTravelRule(&tc.travel)
			require.ErrorIsf(t, err, tc.err, "withdrawalTravelRule must return the expected error for %s", tc.name)
			assert.Equalf(t, tc.exp, got, "withdrawalTravelRule should return the travel rule details of %s", tc.name)
		})
	}
}

// testLightningInvoice asks for 2500u, 0.0025 BTC, and testLightningInvoicePico for 9678785340p, 0.00967878534 BTC: two
// of BOLT11's examples, https://github.com/lightning/bolts/blob/191462825ae341f0a27098765c075f01ca9bc6c2/11-payment-encoding.md#examples.
// testLightningInvoiceData is the first's data part, after its human-readable part and separator
const (
	testLightningInvoice     = "lnbc2500u1" + testLightningInvoiceData
	testLightningInvoiceData = "pvjluezsp5zyg3zyg3zyg3zyg3zyg3zyg3zyg3zyg3zyg3zyg3zyg3zyg3zygspp5qqqsyqcyq5rqwzqfqqqsyqcyq5rqwzqfqqqsyqcyq5rqwzqfqypqdq5xysxxatsyp3k7enxv4jsxqzpu9qrsgquk0rl77nj30yxdy8j9vdx85fkpmdla2087ne0xh8nhedh8w27kyke0lp53ut353s06fv3qfegext0eh0ymjpf39tuven09sam30g4vgpfna3rh"
	testLightningInvoicePico = "lnbc9678785340p1pwmna7lpp5gc3xfm08u9qy06djf8dfflhugl6p7lgza6dsjxq454gxhj9t7a0sd8dgfkx7cmtwd68yetpd5s9xar0wfjn5gpc8qhrsdfq24f5ggrxdaezqsnvda3kkum5wfjkzmfqf3jkgem9wgsyuctwdus9xgrcyqcjcgpzgfskx6eqf9hzqnteypzxz7fzypfhg6trddjhygrcyqezcgpzfysywmm5ypxxjemgw3hxjmn8yptk7untd9hxwg3q2d6xjcmtv4ezq7pqxgsxzmnyyqcjqmt0wfjjq6t5v4khxsp5zyg3zyg3zyg3zyg3zyg3zyg3zyg3zyg3zyg3zyg3zyg3zyg3zygsxqyjw5qcqp2rzjq0gxwkzc8w6323m55m4jyxcjwmy7stt9hwkwe2qxmy8zpsgg7jcuwz87fcqqeuqqqyqqqqlgqqqqn3qq9q9qrsgqrvgkpnmps664wgkp43l22qsgdw4ve24aca4nymnxddlnp8vh9v2sdxlu5ywdxefsfvm0fq3sesf08uf6q9a2ke0hc9j6z6wlxg5z5kqpu2v9wz"
)

func TestLightningInvoiceAmount(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		invoice string
		exp     string
		err     error
	}{
		{name: "two bitcoin", invoice: "lnbc21" + testLightningInvoiceData, exp: "2"},
		{name: "ten bitcoin", invoice: "lnbc101" + testLightningInvoiceData, exp: "10"},
		{name: "1140 thousandths", invoice: "lnbc1140m1" + testLightningInvoiceData, exp: "1.14"},
		{name: "13 thousandths", invoice: "lnbc13m1" + testLightningInvoiceData, exp: "0.013"},
		{name: "2500 millionths", invoice: testLightningInvoice, exp: "0.0025"},
		{name: "1000 millionths", invoice: "lnbc1000u1" + testLightningInvoiceData, exp: "0.001"},
		{name: "1001 thousandths", invoice: "lnbc1001m1" + testLightningInvoiceData, exp: "1.001"},
		{name: "15 millionths", invoice: "lnbc15u1" + testLightningInvoiceData, exp: "0.000015"},
		{name: "11 billionths", invoice: "lnbc11n1" + testLightningInvoiceData, exp: "0.000000011"},
		{name: "9678785340 trillionths", invoice: testLightningInvoicePico, exp: "0.00967878534"},
		{name: "990 trillionths", invoice: "lnbc990p1" + testLightningInvoiceData, exp: "0.00000000099"},
		{name: "one millisatoshi", invoice: "lnbc10p1" + testLightningInvoiceData, exp: "0.00000000001"},
		{name: "ten millisatoshis", invoice: "lnbc100p1" + testLightningInvoiceData, exp: "0.0000000001"},
		{name: "a bitcoin and a millisatoshi in trillionths", invoice: "lnbc1000000000010p1" + testLightningInvoiceData, exp: "1.00000000001"},
		{name: "upper case", invoice: strings.ToUpper(testLightningInvoice), exp: "0.0025"},
		{name: "no amount", invoice: "lnbc1" + testLightningInvoiceData, err: errLightningInvoiceAmountMissing},
		{name: "trillionths short of a millisatoshi", invoice: "lnbc2500000001p1" + testLightningInvoiceData, err: errInvalidLightningInvoice},
		{name: "12 trillionths", invoice: "lnbc12p1" + testLightningInvoiceData, err: errInvalidLightningInvoice},
		{name: "unknown multiplier", invoice: "lnbc2500x1" + testLightningInvoiceData, err: errInvalidLightningInvoice},
		{name: "multiplier alone", invoice: "lnbcu1" + testLightningInvoiceData, err: errInvalidLightningInvoice},
		{name: "signed amount", invoice: "lnbc+2500u1" + testLightningInvoiceData, err: errInvalidLightningInvoice},
		{name: "amount with an underscore", invoice: "lnbc2_500u1" + testLightningInvoiceData, err: errInvalidLightningInvoice},
		{name: "testnet", invoice: "lntb2500u1" + testLightningInvoiceData, err: errInvalidLightningInvoice},
		{name: "signet", invoice: "lntbs2500u1" + testLightningInvoiceData, err: errInvalidLightningInvoice},
		{name: "regtest", invoice: "lnbcrt2500u1" + testLightningInvoiceData, err: errInvalidLightningInvoice},
		{name: "no separator", invoice: testLightningInvoiceData, err: errInvalidLightningInvoice},
		{name: "empty", err: errInvalidLightningInvoice},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := lightningInvoiceAmount(tc.invoice)
			require.ErrorIsf(t, err, tc.err, "lightningInvoiceAmount must return the expected error for %s", tc.name)
			if tc.err == nil {
				assert.Truef(t, decimal.MustFromString(tc.exp).Equal(got), "lightningInvoiceAmount should return %s BTC for %s, not %s", tc.exp, tc.name, got)
			}
		})
	}
}

// testWire checks that a wrapper asks for a wire once, with each detail it is given, from the wallet named or else the
// exchange wallet
func testWire(t *testing.T, wrapper string, withdrawWire func(*Exchange, context.Context, *withdraw.Request) (*withdraw.ExchangeResponse, error)) {
	t.Helper()
	for wallet, sent := range map[string]string{"": "exchange", WalletTypeMargin: "trading", WalletTypeFunding: "deposit"} {
		for _, tc := range []struct {
			name   string
			full   bool
			iban   string
			digits bool
		}{
			{name: "its bank's details alone"},
			{name: "every detail", full: true},
			{name: "every detail and its intermediary bank's IBAN", full: true, iban: "DE89370400440532013000"},
			{name: "every digit of its amount", digits: true},
		} {
			t.Run("from wallet "+strconv.Quote(wallet)+", with "+tc.name, func(t *testing.T) {
				t.Parallel()
				wire, exp := newTestWire(tc.full)
				wire.WalletID, exp["walletselected"] = wallet, sent
				if tc.iban != "" {
					wire.Fiat.IntermediaryIBAN, exp["intermediary_bank_account"] = tc.iban, tc.iban
				}
				if tc.digits {
					wire.Amount, exp["amount"] = 1234567.1234567892, "1234567.1234567892"
				}
				var requests atomic.Int32
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					decoded, err := base64.StdEncoding.DecodeString(r.Header.Get("X-BFX-PAYLOAD"))
					assert.NoError(t, err, "a wire's payload should be base64 encoded")
					var payload map[string]any
					assert.NoError(t, json.Unmarshal(decoded, &payload), "a wire's payload should be JSON")
					delete(payload, "nonce")
					assert.Equalf(t, exp, payload, "%s should send a wire's details as given, from the wallet named or else the exchange wallet", wrapper)
					_, err = w.Write([]byte(testWireReply))
					assert.NoError(t, err, "Writing the response should not error")
				}))
				resp, err := withdrawWire(ex, t.Context(), wire)
				require.NoErrorf(t, err, "%s must not error", wrapper)
				assert.Equalf(t, "586829", resp.ID, "%s should return the withdrawal's ID", wrapper)
				assert.EqualValuesf(t, 1, requests.Load(), "%s should ask for one wire", wrapper)
			})
		}
	}
}

func TestWithdrawFiatFunds(t *testing.T) {
	t.Parallel()
	// A withdrawal cannot be undone, so the live case asks for more than any account holds
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("The mock records no reply to a request built to be refused")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.WithdrawFiatFunds(t.Context(), liveWireWithdrawal())
		requireRefusedOnMerits(t, err, "WithdrawFiatFunds")
	})

	testWire(t, "WithdrawFiatFunds", (*Exchange).WithdrawFiatFunds)

	if mockTests && !e.HTTPRecording {
		resp, err := e.WithdrawFiatFunds(t.Context(), testWireWithdrawal())
		require.NoError(t, err, "WithdrawFiatFunds must not error")
		assert.Equal(t, &withdraw.ExchangeResponse{ID: "586829", Status: "success"}, resp, "WithdrawFiatFunds should return the withdrawal's ID")
	}
}

func TestWithdrawFiatFundsToInternationalBank(t *testing.T) {
	t.Parallel()
	// A withdrawal cannot be undone, so the live case asks for more than any account holds
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("The mock records no reply to a request built to be refused")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.WithdrawFiatFundsToInternationalBank(t.Context(), liveWireWithdrawal())
		requireRefusedOnMerits(t, err, "WithdrawFiatFundsToInternationalBank")
	})

	t.Run("one request", func(t *testing.T) {
		t.Parallel()
		ex := newRequestCheckExchange(t, http.StatusOK, testWireReply, "POST /v1/withdraw ")
		resp, err := ex.WithdrawFiatFundsToInternationalBank(t.Context(), testWireWithdrawal())
		require.NoError(t, err, "WithdrawFiatFundsToInternationalBank must not error")
		assert.Equal(t, "586829", resp.ID, "WithdrawFiatFundsToInternationalBank should return the withdrawal's ID")
	})

	testWire(t, "WithdrawFiatFundsToInternationalBank", (*Exchange).WithdrawFiatFundsToInternationalBank)

	t.Run("a refused wire", func(t *testing.T) {
		t.Parallel()
		const reason = "Could not find a key matching the given X-BFX-APIKEY."
		ex := newRequestCheckExchange(t, http.StatusUnauthorized, `{"message":"`+reason+`"}`, "POST /v1/withdraw ")
		_, err := ex.WithdrawFiatFundsToInternationalBank(t.Context(), testWireWithdrawal())
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "WithdrawFiatFundsToInternationalBank should mark a refused wire's error as a signed request's")
		assert.ErrorContains(t, err, reason, "WithdrawFiatFundsToInternationalBank should return the reason Bitfinex refuses a wire")
	})

	if mockTests && !e.HTTPRecording {
		resp, err := e.WithdrawFiatFundsToInternationalBank(t.Context(), testWireWithdrawal())
		require.NoError(t, err, "WithdrawFiatFundsToInternationalBank must not error")
		assert.Equal(t, "586829", resp.ID, "WithdrawFiatFundsToInternationalBank should withdraw by wire")
	}
}

func TestWithdrawFiatFundsFailures(t *testing.T) {
	t.Parallel()
	_, err := e.WithdrawFiatFunds(t.Context(), nil)
	require.ErrorIs(t, err, withdraw.ErrRequestCannotBeNil, "WithdrawFiatFunds must reject a nil request")
	_, err = e.RequestFiatWithdrawal(t.Context(), &FiatWithdrawalRequest{Wallet: WalletTypeExchange})
	require.ErrorIs(t, err, common.ErrNilPointer, "RequestFiatWithdrawal must reject a request without its withdrawal")
	req := testWireWithdrawal()
	var apiErr *APIError
	_, err = newResponseServerExchange(t, `["error",10100,"apikey: invalid"]`).WithdrawFiatFunds(t.Context(), req)
	assert.ErrorAs(t, err, &apiErr, "WithdrawFiatFunds should return the error Bitfinex reports")
	_, err = newResponseServerExchange(t, `[]`).WithdrawFiatFunds(t.Context(), req)
	assert.ErrorIs(t, err, common.ErrNoResponse, "WithdrawFiatFunds should report a reply without the withdrawal")
	_, err = newResponseServerExchange(t, `[{"status":"error","message":"Invalid bank details","withdrawal_id":0}]`).WithdrawFiatFunds(t.Context(), req)
	assert.ErrorIs(t, err, errFiatWithdrawalFailed, "WithdrawFiatFunds should report a withdrawal Bitfinex did not make")
	assert.ErrorContains(t, err, "error: Invalid bank details", "WithdrawFiatFunds should report why Bitfinex did not make a withdrawal")
	uncredentialed := newResponseServerExchange(t, `[]`)
	uncredentialed.SetCredentials(&accounts.Credentials{})
	uncredentialed.SkipAuthCheck = false
	_, err = uncredentialed.RequestFiatWithdrawal(t.Context(), &FiatWithdrawalRequest{Wallet: WalletTypeExchange, Withdrawal: req})
	assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "RequestFiatWithdrawal should need credentials")
}

const (
	// withdrawalFees is Bitfinex's fee map of October 2026, trimmed to ADA, ALG, BTC and Tether's tokens. Bitfinex prices
	// the tokens by chain, each under its method less the TETHER prefix
	withdrawalFees = `[[["ADA",[0,0.3]],["ALG",[0,0]],["BTC",[0,0.00006]],["CNHTE",[0,35.817]],["CNHTX",[0,0]],["EUE",[0,0.001]],["MXNTE",[0,7.0351]],["USE",[0,2.1479]],["USX",[0,0]],["XAUTE",[0,0.00046028]]]]`
	// withdrawalMethods is Bitfinex's method map of that month, trimmed to BTC, wires and Tether's tokens
	withdrawalMethods = `[[["BITCOIN",["BTC"]],["WIRE",["USD","GBP","HKD","EUR","SGD","TWD","CHF"]],["TETHERUSE",["UST"]],["TETHEREUE",["EUT"]],["TETHERUSX",["UST"]],["TETHERCNHTE",["CNHT"]],["TETHERXAUTE",["XAUT"]],["TETHERMXNTE",["MXNT"]],["TETHERCNHTX",["CNHT"]]]]`
)

// withdrawalFeeCases are the fees withdrawalFees and withdrawalMethods give, or why they give none
var withdrawalFeeCases = []struct {
	c    currency.Code
	exp  float64
	errs []error
}{
	{c: currency.ADA, exp: 0.3},
	// Bitfinex charges nothing to withdraw some currencies
	{c: currency.NewCode("ALG")},
	{c: currency.BTC, exp: 0.00006},
	{c: currency.NewCode("EUT"), exp: 0.001},
	{c: currency.XAUT, exp: 0.00046028},
	{c: currency.NewCode("xaut"), exp: 0.00046028},
	{c: currency.USDT, errs: []error{errTransferMethodNeeded}},
	{c: currency.NewCode("usdt"), errs: []error{errTransferMethodNeeded}},
	{c: currency.USD, errs: []error{currency.ErrCurrencyNotSupported}},
	{c: currency.NewCode("NOPE"), errs: []error{currency.ErrCurrencyNotSupported, errTransferMethodUnknown}},
	{c: currency.NewCode("BTCF0"), errs: []error{currency.ErrCurrencyNotSupported, errTransferMethodUnknown}},
}

// newWithdrawalFeeExchange returns an exchange that reads fees as Bitfinex's fee map and methods as its method map
func newWithdrawalFeeExchange(t *testing.T, fees, methods string) *Exchange {
	t.Helper()
	return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply, ok := map[string]string{
			"/v2/conf/pub:map:currency:tx:fee": fees,
			"/v2/conf/pub:map:tx:method":       methods,
		}[r.URL.Path]
		if !assert.Truef(t, ok, "a withdrawal fee should be read from only the fee and method maps, not %s", r.URL.Path) {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		_, err := w.Write([]byte(reply))
		assert.NoError(t, err, "Writing the response should not error")
	}))
}

func TestGetFeeByType(t *testing.T) {
	t.Parallel()
	_, err := e.GetFeeByType(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFeeByType must reject a nil fee builder")
	wires := newTestExchange(t)
	// The cases share wires in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name    string
		feeType exchange.FeeType
		c       currency.Code
		amount  float64
		exp     float64
	}{
		{name: "USD deposit", feeType: exchange.InternationalBankDepositFee, c: currency.USD, amount: 10000, exp: 60},
		{name: "EUR deposit", feeType: exchange.InternationalBankDepositFee, c: currency.EUR, amount: 100000, exp: 100},
		{name: "GBP deposit", feeType: exchange.InternationalBankDepositFee, c: currency.GBP, amount: 1000, exp: 1},
		{name: "USD withdrawal", feeType: exchange.InternationalBankWithdrawalFee, c: currency.USD, amount: 10000, exp: 100},
		{name: "EUR withdrawal", feeType: exchange.InternationalBankWithdrawalFee, c: currency.EUR, amount: 200000, exp: 200},
		{name: "GBP withdrawal", feeType: exchange.InternationalBankWithdrawalFee, c: currency.GBP, amount: 1000, exp: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fee, err := wires.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: tc.feeType, FiatCurrency: tc.c, Amount: tc.amount})
			require.NoErrorf(t, err, "GetFeeByType must not error for a %s wire", tc.c)
			assert.Equalf(t, tc.exp, fee, "a %s wire of %v should cost a tenth of a percent, and at least Bitfinex's minimum for dollars and euros", tc.c, tc.amount)
		})
	}
	offline := newTestExchange(t)
	offline.SetCredentials(&accounts.Credentials{})
	ctx := t.Context()
	// Serial, so the calls after it also check that it leaves nothing behind
	t.Run("a nil fee builder without credentials", func(t *testing.T) {
		_, err := offline.GetFeeByType(ctx, nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "GetFeeByType should reject a nil fee builder without credentials too")
	})
	fee, err := offline.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, PurchasePrice: 100, Amount: 1})
	require.NoError(t, err, "GetFeeByType must not error without credentials")
	assert.Zero(t, fee, "a trade without credentials should be estimated free, as Bitfinex charges no trading fees")
	t.Run("a wire without credentials", func(t *testing.T) {
		t.Parallel()
		charged, err := offline.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.InternationalBankDepositFee, FiatCurrency: currency.USD, Amount: 10000})
		require.NoError(t, err, "GetFeeByType must not error for a wire without credentials")
		assert.Equal(t, 60.0, charged, "a wire should cost the same without credentials")
	})
	t.Run("a trade of the account in the context, with none configured", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex := newTestExchange(t)
		ex.SkipAuthCheck = false
		ex.SetCredentials(nil)
		ctx := accounts.DeployCredentialsToContext(t.Context(), e.GetDefaultCredentials())
		charged, err := ex.GetFeeByType(ctx, &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: currency.NewBTCUSD(), PurchasePrice: 1000, Amount: 1})
		require.NoError(t, err, "GetFeeByType must not error for the account in the context")
		if mockTests {
			assert.Equal(t, 2.0, charged, "a trade should be charged the rate of the account in the context")
		}
	})

	fee, err = e.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyWithdrawalFee, Pair: currency.NewPair(currency.ADA, currency.USD)})
	require.NoError(t, err, "GetFeeByType must not error for a withdrawal fee")
	if mockTests {
		assert.Equal(t, 0.3, fee, "the withdrawal fee should be Bitfinex's")
	}
	_, err = e.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyWithdrawalFee, Pair: currency.NewPair(currency.NewCode("NOPE"), currency.USD)})
	assert.ErrorIs(t, err, currency.ErrCurrencyNotSupported, "GetFeeByType should report a currency without a withdrawal fee")

	tether := newWithdrawalFeeExchange(t, withdrawalFees, withdrawalMethods)
	// The cases share tether in order, so each also checks that a call keeps nothing from the last
	for _, tc := range withdrawalFeeCases {
		t.Run(tc.c.String(), func(t *testing.T) {
			charged, err := tether.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyWithdrawalFee, Pair: currency.Pair{Base: tc.c}})
			for _, target := range tc.errs {
				assert.ErrorIsf(t, err, target, "GetFeeByType should refuse a withdrawal fee for %s", tc.c)
			}
			if tc.errs != nil {
				return
			}
			require.NoErrorf(t, err, "GetFeeByType must not error for a withdrawal fee for %s", tc.c)
			assert.Equalf(t, tc.exp, charged, "a withdrawal of %s should cost the fee Bitfinex sets for it", tc.c)
		})
	}
	t.Run("a refused method map", func(t *testing.T) {
		t.Parallel()
		_, err := newWithdrawalFeeExchange(t, withdrawalFees, `["error",10020,"symbol: invalid"]`).GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyWithdrawalFee, Pair: currency.Pair{Base: currency.XAUT}})
		var apiErr *APIError
		assert.ErrorAs(t, err, &apiErr, "GetFeeByType should return the error Bitfinex reports for its method map")
	})

	refused := newResponseServerExchange(t, `["error",10020,"symbol: invalid"]`)
	// The cases share refused in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name    string
		feeType exchange.FeeType
	}{
		{name: "trade", feeType: exchange.CryptocurrencyTradeFee},
		{name: "withdrawal", feeType: exchange.CryptocurrencyWithdrawalFee},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err = refused.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: tc.feeType, Pair: currency.NewBTCUSD(), PurchasePrice: 1, Amount: 1})
			var apiErr *APIError
			assert.ErrorAsf(t, err, &apiErr, "GetFeeByType should return the error Bitfinex reports for fee type %v", tc.feeType)
		})
	}

	for _, tc := range []struct {
		name   string
		p      currency.Pair
		amount float64
		maker  bool
		exp    float64
	}{
		{name: "a taker trade quoted in fiat", p: currency.NewBTCUSD(), amount: 1, exp: 2},
		{name: "a maker trade of a larger amount", p: currency.NewBTCUSD(), amount: 2.5, maker: true, exp: 2.5},
		{name: "a derivative taker trade", p: testDerivativePair, amount: 1, exp: 6.5},
		{name: "a derivative maker trade, which Bitfinex pays a rebate for", p: testDerivativePair, amount: 1, maker: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
			charged, err := e.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: tc.p, PurchasePrice: 1000, Amount: tc.amount, IsMaker: tc.maker})
			require.NoErrorf(t, err, "GetFeeByType must not error for %s", tc.name)
			if mockTests || tc.exp == 0 {
				assert.InDeltaf(t, tc.exp, charged, min(tc.exp, 1e-9), "%s should be charged the account's rate for it, and exactly nothing for a rebate", tc.name)
			}
		})
	}
}

func TestCryptocurrencyWithdrawalFee(t *testing.T) {
	t.Parallel()
	tether := newWithdrawalFeeExchange(t, withdrawalFees, withdrawalMethods)
	// The cases share tether in order, so each also checks that a call keeps nothing from the last
	for _, tc := range withdrawalFeeCases {
		t.Run(tc.c.String(), func(t *testing.T) {
			fee, err := tether.cryptocurrencyWithdrawalFee(t.Context(), tc.c)
			for _, target := range tc.errs {
				assert.ErrorIsf(t, err, target, "cryptocurrencyWithdrawalFee should refuse %s", tc.c)
			}
			if tc.errs != nil {
				assert.ErrorContainsf(t, err, tc.c.String(), "cryptocurrencyWithdrawalFee should name %s as it was asked for", tc.c)
				if !slices.Contains(tc.errs, currency.ErrCurrencyNotSupported) {
					assert.NotErrorIsf(t, err, currency.ErrCurrencyNotSupported, "cryptocurrencyWithdrawalFee should take %s as unsupported only when Bitfinex withdraws it over no chain, or sets it no fee", tc.c)
				}
				return
			}
			require.NoErrorf(t, err, "cryptocurrencyWithdrawalFee must not error for %s", tc.c)
			assert.Equalf(t, tc.exp, fee, "a withdrawal of %s should cost the fee Bitfinex sets for it", tc.c)
		})
	}
	for _, c := range []currency.Code{currency.USDT, currency.NewCode("usdt")} {
		t.Run(c.String()+" with a fee of its own", func(t *testing.T) {
			t.Parallel()
			fee, err := newWithdrawalFeeExchange(t, `[[["UST",[0,5]]]]`, withdrawalMethods).cryptocurrencyWithdrawalFee(t.Context(), c)
			require.NoErrorf(t, err, "cryptocurrencyWithdrawalFee must not error for %s, a token with a fee of its own", c)
			assert.Equalf(t, 5.0, fee, "a withdrawal of %s should cost the fee Bitfinex sets for its UST", c)
		})
	}
	t.Run("a token over a chain Bitfinex charges nothing for", func(t *testing.T) {
		t.Parallel()
		fee, err := newWithdrawalFeeExchange(t, withdrawalFees, `[[["TETHERUSX",["UST"]]]]`).cryptocurrencyWithdrawalFee(t.Context(), currency.USDT)
		require.NoError(t, err, "cryptocurrencyWithdrawalFee must not error for a token whose chain Bitfinex charges nothing for")
		assert.Zero(t, fee, "a withdrawal over a chain Bitfinex charges nothing for should cost nothing")
	})
	t.Run("a token over a chain without a fee", func(t *testing.T) {
		t.Parallel()
		_, err := newWithdrawalFeeExchange(t, withdrawalFees, `[[["TETHERUSN",["UST"]]]]`).cryptocurrencyWithdrawalFee(t.Context(), currency.USDT)
		assert.ErrorIs(t, err, currency.ErrCurrencyNotSupported, "cryptocurrencyWithdrawalFee should refuse a token over a chain the fee map leaves out")
		assert.ErrorContains(t, err, "no withdrawal fee for USDT", "cryptocurrencyWithdrawalFee should name a token as it was asked for, not by Bitfinex's UST")
	})
	const refusal = `["error",10020,"symbol: invalid"]`
	for _, tc := range []struct {
		name          string
		fees, methods string
		c             currency.Code
	}{
		{name: "a refused fee map", fees: refusal, methods: withdrawalMethods, c: currency.XAUT},
		{name: "a refused method map", fees: withdrawalFees, methods: refusal, c: currency.XAUT},
		{name: "both maps refused", fees: refusal, methods: `["error",10100,"apikey: invalid"]`, c: currency.ADA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := newWithdrawalFeeExchange(t, tc.fees, tc.methods).cryptocurrencyWithdrawalFee(t.Context(), tc.c)
			var apiErr *APIError
			require.ErrorAsf(t, err, &apiErr, "cryptocurrencyWithdrawalFee must return the error Bitfinex reports for %s", tc.name)
			assert.Equalf(t, &APIError{Code: 10020, Message: "symbol: invalid"}, apiErr, "cryptocurrencyWithdrawalFee should report the first map refused for %s", tc.name)
		})
	}
	t.Run("an ended context", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		// Bitfinex sets ADA's fee itself, so only the fee map is read
		_, err := newWithdrawalFeeExchange(t, withdrawalFees, withdrawalMethods).cryptocurrencyWithdrawalFee(ctx, currency.ADA)
		assert.ErrorIs(t, err, context.Canceled, "cryptocurrencyWithdrawalFee should read the fees with its caller's context")
	})
	t.Run("a context ending as the methods are read", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reply := withdrawalFees
			if r.URL.Path == "/v2/conf/pub:map:tx:method" {
				cancel()
				// A request made with ctx ends with it, and only one made without it is answered
				select {
				case <-r.Context().Done():
					return
				case <-time.After(5 * time.Second):
				}
				reply = withdrawalMethods
			}
			_, err := w.Write([]byte(reply))
			assert.NoError(t, err, "Writing the response should not error")
		}))
		_, err := ex.cryptocurrencyWithdrawalFee(ctx, currency.XAUT)
		assert.ErrorIs(t, err, context.Canceled, "cryptocurrencyWithdrawalFee should read the methods with its caller's context")
	})
}

func TestWireFeeMinimum(t *testing.T) {
	t.Parallel()
	for c, exp := range map[currency.Code]float64{
		currency.USD:            60,
		currency.USD.Lower():    60,
		currency.EUR:            60,
		currency.NewCode("eur"): 60,
		currency.GBP:            0,
		currency.USDT:           0,
	} {
		t.Run(c.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, exp, wireFeeMinimum(c, 60), "wireFeeMinimum should return the minimum for dollars and euros alone")
		})
	}
}

func TestTradingFeeRate(t *testing.T) { //nolint:tparallel // serial subtests share rates in order
	t.Parallel()
	rates := &SummaryFeeRates{
		Maker: SummaryMakerFeeRates{ToCrypto: 0.0001, ToStable: 0.0002, ToFiat: 0.0003, DerivativeRebate: 0.0007},
		Taker: SummaryTakerFeeRates{ToCrypto: 0.0004, ToStable: 0.0005, ToFiat: 0.0006, Derivative: 0.0008},
	}
	// The cases share rates in order, so each also checks that tradingFeeRate leaves them as they were
	for _, tc := range []struct {
		name  string
		p     currency.Pair
		maker bool
		exp   float64
	}{
		{name: "maker crypto", p: currency.NewPair(currency.ETH, currency.BTC), maker: true, exp: 0.0001},
		{name: "maker UST", p: currency.NewPair(currency.ETH, currency.UST), maker: true, exp: 0.0002},
		{name: "maker USDT", p: currency.NewPair(currency.ETH, currency.USDT), maker: true, exp: 0.0002},
		{name: "maker fiat", p: currency.NewPair(currency.ETH, currency.USD), maker: true, exp: 0.0003},
		{name: "taker crypto", p: currency.NewPair(currency.ETH, currency.BTC), exp: 0.0004},
		{name: "taker UST", p: currency.NewPair(currency.ETH, currency.UST), exp: 0.0005},
		{name: "taker fiat", p: currency.NewPair(currency.ETH, currency.EUR), exp: 0.0006},
		{name: "maker derivative", p: testDerivativePair, maker: true, exp: -0.0007},
		{name: "taker derivative", p: testCoinMarginedPair, exp: 0.0008},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equalf(t, tc.exp, tradingFeeRate(rates, tc.p, tc.maker), "tradingFeeRate should give %s's rate, maker %t", tc.p, tc.maker)
		})
	}
}

func TestExchangeCurrency(t *testing.T) {
	t.Parallel()
	for c, exp := range map[currency.Code]currency.Code{
		currency.USDT: currency.UST,
		currency.UST:  currency.UST,
		currency.BTC:  currency.BTC,
		currency.USD:  currency.USD,
	} {
		t.Run(c.String(), func(t *testing.T) {
			t.Parallel()
			assert.Truef(t, exp.Equal(exchangeCurrency(c)), "exchangeCurrency should name %s as %s", c, exp)
		})
	}
}

func TestGetHistoricCandles(t *testing.T) {
	t.Parallel()
	// Serial, so its two-week requests run before the hourly requests below, as they could when it was a test of its
	// own, while the current two weeks' cases run after them
	t.Run("two weeks", func(t *testing.T) {
		// Bitfinex's 14D candles open on Thursdays, where GCT's two weeks open on Mondays, so two-week candles are made from
		// weekly ones
		var paths []string
		ex := newWeeklyCandlesExchange(t, &paths)
		start := time.Date(2026, 8, 31, 0, 0, 0, 0, time.UTC)
		// A request returns at most its limit of weekly candles, two to a two-week candle, so six make the three asked for
		for _, limit := range []uint64{ex.Features.Enabled.Kline.GlobalResultLimit, 6} {
			t.Run("up to "+strconv.FormatUint(limit, 10)+" candles a request", func(t *testing.T) {
				paths, ex.Features.Enabled.Kline.GlobalResultLimit = nil, limit
				item, err := ex.GetHistoricCandles(t.Context(), currency.NewBTCUSD(), asset.Spot, kline.TwoWeek, start, start.AddDate(0, 0, 42))
				require.NoError(t, err, "GetHistoricCandles must not error")
				assert.Equal(t, []string{"/v2/candles/trade:1W:tBTCUSD/hist?end=1791763200000&limit=" + strconv.FormatUint(limit, 10) + "&sort=1&start=1788134400000"}, paths, "GetHistoricCandles should read weekly candles, as many as a request returns")
				checkTwoWeekCandles(t, "GetHistoricCandles", item, start)
			})
		}

		ex.Features.Enabled.Kline.GlobalResultLimit = 5
		paths = nil
		_, err := ex.GetHistoricCandles(t.Context(), currency.NewBTCUSD(), asset.Spot, kline.TwoWeek, start, start.AddDate(0, 0, 42))
		assert.ErrorIs(t, err, kline.ErrRequestExceedsExchangeLimits, "GetHistoricCandles should refuse two-week candles needing more weekly ones than a request returns")
		assert.Empty(t, paths, "GetHistoricCandles should send no request it cannot fill")

		// The weekly candles' own limit applies, should it differ from the two-week candles'
		ex.Features.Enabled.Kline.GlobalResultLimit = 10000
		ex.Features.Enabled.Kline.Intervals = kline.DeployExchangeIntervals(kline.IntervalCapacity{Interval: kline.OneWeek, Capacity: 5}, kline.IntervalCapacity{Interval: kline.TwoWeek})
		_, err = ex.GetHistoricCandles(t.Context(), currency.NewBTCUSD(), asset.Spot, kline.TwoWeek, start, start.AddDate(0, 0, 42))
		assert.ErrorIs(t, err, kline.ErrRequestExceedsExchangeLimits, "GetHistoricCandles should refuse more weekly candles than their limit")
		assert.Empty(t, paths, "GetHistoricCandles should send no request beyond the weekly candles' limit")
	})

	t.Run("current two weeks", func(t *testing.T) {
		t.Parallel()
		testCurrentTwoWeeks(t, "GetHistoricCandles", (*Exchange).GetHistoricCandles)
	})

	t.Run("minute candles from years ago", func(t *testing.T) {
		t.Parallel()
		rows := []string{`[1577836920000,7200,7200.0385917,7200.0385917,7200,0.02224822]`, `[1577836860000,7200,7200,7200,7200,0.53679461]`, `[1577836800000,7208.2,7200,7208.2,7200,0.59313]`}
		ex := newHistoryWindowExchange(t, "/v2/candles/trade:1m:tBTCUSD/hist", []int64{1577836920000, 1577836860000, 1577836800000}, func(i int) string { return rows[i] }, new([][2]int64))
		start := time.UnixMilli(1577836800000)
		item, err := ex.GetHistoricCandles(t.Context(), currency.NewBTCUSD(), asset.Spot, kline.OneMin, start.Add(30*time.Second), start.Add(2*time.Minute))
		require.NoError(t, err, "GetHistoricCandles must not count the candles since the window against a request's limit")
		assert.Equal(t, []kline.Candle{
			{Time: start, Open: 7208.2, High: 7208.2, Low: 7200, Close: 7200, Volume: 0.59313},
			{Time: start.Add(time.Minute), Open: 7200, High: 7200, Low: 7200, Close: 7200, Volume: 0.53679461},
		}, item.Candles, "GetHistoricCandles should return the window's candles, from the minute it starts in")
	})

	ex := newWrapperTestExchange(t)
	start, end := hourlyCandlesWindow()
	t.Run("no interval", func(t *testing.T) {
		t.Parallel()
		_, err := newUnavailableServerExchange(t).GetHistoricCandles(t.Context(), currency.NewBTCUSD(), asset.Spot, 0, start, end)
		assert.ErrorIs(t, err, kline.ErrInvalidInterval, "GetHistoricCandles should need an interval")
	})
	t.Run("a refused request", func(t *testing.T) {
		t.Parallel()
		_, err := newResponseServerExchange(t, `["error",10020,"symbol: invalid"]`).GetHistoricCandles(t.Context(), currency.NewBTCUSD(), asset.Spot, kline.OneHour, start, end)
		var apiErr *APIError
		assert.ErrorAs(t, err, &apiErr, "GetHistoricCandles should return the error Bitfinex reports")
	})
	// The cases share ex, so each also checks that a call keeps nothing from the last
	for a, p := range map[asset.Item]currency.Pair{asset.Spot: currency.NewBTCUSD(), asset.MarginFunding: testFundingUSD, asset.USDTMarginedFutures: testDerivativePair} {
		t.Run(a.String(), func(t *testing.T) {
			item, err := ex.GetHistoricCandles(t.Context(), p, a, kline.OneHour, start, end)
			require.NoErrorf(t, err, "GetHistoricCandles must not error for %s", a)
			require.NotEmptyf(t, item.Candles, "GetHistoricCandles must return %s candles", a)
			assert.Truef(t, item.Candles[0].Time.Before(item.Candles[len(item.Candles)-1].Time), "GetHistoricCandles should return %s candles oldest first", a)
		})
	}
}

func TestHistoryEnd(t *testing.T) {
	t.Parallel()
	past := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	start := past.Add(-time.Microsecond)
	assert.Equal(t, past, historyEnd(start, past), "historyEnd should keep a window ending in the past, though a microsecond long, as its times differ in milliseconds")
	before := time.Now()
	end := historyEnd(start, before.Add(25*time.Hour))
	assert.WithinRange(t, end, before, time.Now(), "historyEnd should end a window ending in the future now")
	t.Run("a window starting in the present millisecond", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			time.Sleep(437 * time.Millisecond)
			start := time.Now()
			time.Sleep(500 * time.Microsecond)
			end := historyEnd(start, start.Add(time.Hour))
			assert.Equal(t, start.UnixMilli()+1, end.UnixMilli(), "historyEnd should end the window in the next millisecond, as Bitfinex refuses equal times")
		})
	})
}

func TestHistoryRequestsEndNoLaterThanNow(t *testing.T) {
	t.Parallel()
	var ends []int64
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		end, err := strconv.ParseInt(r.URL.Query().Get("end"), 10, 64)
		assert.NoErrorf(t, err, "%s should have an end", r.URL.Path)
		ends = append(ends, end)
		_, err = w.Write([]byte(`[]`))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSD()}, true), "StorePairs must not error")
	// A candle request ends at the next candle boundary, the next UTC midnight for daily candles, which Bitfinex refuses
	_, err := ex.GetHistoricCandles(t.Context(), currency.NewBTCUSD(), asset.Spot, kline.OneDay, time.Now().Add(-72*time.Hour), time.Now())
	require.ErrorIs(t, err, kline.ErrNoTimeSeriesDataToConvert, "GetHistoricCandles must find no candles in an empty history")
	_, err = ex.GetHistoricTrades(t.Context(), currency.NewBTCUSD(), asset.Spot, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	require.NoError(t, err, "GetHistoricTrades must not error for an empty history")
	require.Len(t, ends, 2, "GetHistoricCandles and GetHistoricTrades must each request one page")
	for _, end := range ends {
		assert.LessOrEqual(t, end, time.Now().UnixMilli(), "a history request should end no later than now")
	}
}

// newWeeklyCandlesExchange returns an exchange trading BTCUSD spot that serves Bitfinex's weekly candles for the six
// weeks from 31 August 2026, and the next, as a window's end is inclusive, the way newHistoryWindowExchange serves its
// history, recording each request's path and query
func newWeeklyCandlesExchange(t *testing.T, paths *[]string) *Exchange {
	t.Helper()
	rows := []string{
		`[1791763200000,83777,82159,84378,79821,2889.43614902]`, `[1791158400000,86504,83800,86969,80347,4323.98135151]`,
		`[1790553600000,84451,86501,87197,82491,6971.19971307]`, `[1789948800000,81184,84464,87392,80846,7312.9739249]`,
		`[1789344000000,76881,81184,81922,74985,7700.72194816]`, `[1788739200000,80450,76833,80542,76043,9418.91123549]`,
		`[1788134400000,77683,80430,82320,76321,5293.42158328]`,
	}
	serve := historyHandler(t, map[string]historyFixture{"/v2/candles/trade:1W:tBTCUSD/hist": {
		times:   []int64{1791763200000, 1791158400000, 1790553600000, 1789948800000, 1789344000000, 1788739200000, 1788134400000},
		row:     func(i int) string { return rows[i] },
		windows: new([][2]int64),
	}})
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*paths = append(*paths, r.URL.RequestURI())
		serve(w, r)
	}))
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSD()}, true), "StorePairs must not error")
	return ex
}

// checkTwoWeekCandles checks that item holds the two-week candles newWeeklyCandlesExchange's weekly candles make from
// start, 31 August 2026. Volumes may differ by the rounding of their sum
func checkTwoWeekCandles(t *testing.T, method string, item *kline.Item, start time.Time) {
	t.Helper()
	assert.Equalf(t, kline.TwoWeek, item.Interval, "%s should return two-week candles", method)
	exp := []kline.Candle{
		{Time: start, Open: 77683, Close: 76833, High: 82320, Low: 76043, Volume: 14712.33281877},
		{Time: start.AddDate(0, 0, 14), Open: 76881, Close: 84464, High: 87392, Low: 74985, Volume: 15013.69587306},
		{Time: start.AddDate(0, 0, 28), Open: 84451, Close: 83800, High: 87197, Low: 80347, Volume: 11295.18106458},
	}
	require.Lenf(t, item.Candles, len(exp), "%s must return each two weeks' candle", method)
	for i := range exp {
		assert.Truef(t, exp[i].Time.Equal(item.Candles[i].Time), "%s candle %d should open at %s, not %s", method, i, exp[i].Time, item.Candles[i].Time)
		assert.InDeltaf(t, exp[i].Volume, item.Candles[i].Volume, 1e-8, "%s candle %d should total its weeks' volume", method, i)
		exp[i].Time, exp[i].Volume = item.Candles[i].Time, item.Candles[i].Volume
		assert.Equalf(t, exp[i], item.Candles[i], "%s candle %d should open with its first week, close with its second, and span both", method, i)
	}
}

// testCurrentTwoWeeks checks that two weeks yet to end have a candle, marked partial, only once each week has one
func testCurrentTwoWeeks(t *testing.T, method string, getCandles func(*Exchange, context.Context, currency.Pair, asset.Item, kline.Interval, time.Time, time.Time) (*kline.Item, error)) {
	t.Helper()
	start, firstWeek, bothWeeks := currentTwoWeeksReplies()
	for _, tc := range []struct {
		name  string
		reply string
		err   error
	}{
		{name: "first week has a candle", reply: firstWeek, err: kline.ErrInsufficientCandleData},
		{name: "both weeks have a candle", reply: bothWeeks},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newResponseServerExchange(t, tc.reply)
			require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSD()}, true), "StorePairs must not error")
			item, err := getCandles(ex, t.Context(), currency.NewBTCUSD(), asset.Spot, kline.TwoWeek, start, start.Add(kline.TwoWeek.Duration()))
			skipIfTwoWeeksEnded(t, start)
			if tc.err != nil {
				assert.ErrorIsf(t, err, tc.err, "%s should error with too few weeks for a two-week candle", method)
				assert.Nilf(t, item, "%s should return no candles", method)
				return
			}
			require.NoErrorf(t, err, "%s must not error", method)
			require.Lenf(t, item.Candles, 1, "%s must return the current two weeks' candle", method)
			exp := kline.Candle{Time: start, Open: 100, High: 104, Low: 98, Close: 103, Volume: 8, ValidationIssues: kline.PartialCandle}
			assert.Truef(t, exp.Time.Equal(item.Candles[0].Time), "%s candle should open at %s, not %s", method, exp.Time, item.Candles[0].Time)
			exp.Time = item.Candles[0].Time
			assert.Equalf(t, exp, item.Candles[0], "%s should return the two weeks' candle, marked partial", method)
		})
	}
}

// currentTwoWeeksReplies returns the start of the current two weeks and replies in Bitfinex's format for their weekly
// candles: the first week's alone, as before their second week trades, then both weeks'. Until their second week has a
// candle, it is dropped as an empty partial candle, leaving one week, too few to make the two-week candle
func currentTwoWeeksReplies() (start time.Time, firstWeek, bothWeeks string) {
	start = time.Now().UTC().Truncate(kline.TwoWeek.Duration())
	first := "[" + strconv.FormatInt(start.UnixMilli(), 10) + ",100,101,102,99,5]"
	second := "[" + strconv.FormatInt(start.AddDate(0, 0, 7).UnixMilli(), 10) + ",101,103,104,98,3]"
	return start, "[" + first + "]", "[" + first + "," + second + "]"
}

// skipIfTwoWeeksEnded skips a test whose request for the two weeks from start was made as or after they ended, when the
// request could have fallen in the next two weeks
func skipIfTwoWeeksEnded(t *testing.T, start time.Time) {
	t.Helper()
	if !time.Now().UTC().Truncate(kline.TwoWeek.Duration()).Equal(start) {
		t.Skip("The current two weeks ended during the test, so its request could have fallen in the next two weeks")
	}
}

func TestGetHistoricCandlesExtended(t *testing.T) {
	t.Parallel()
	// Serial, so its two-week requests run before the hourly requests below, as they could when it was a test of its
	// own, while the current two weeks' cases run after them
	t.Run("two weeks", func(t *testing.T) {
		var paths []string
		ex := newWeeklyCandlesExchange(t, &paths)
		start := time.Date(2026, 8, 31, 0, 0, 0, 0, time.UTC)
		check := func(name string, requests ...string) {
			t.Run(name, func(t *testing.T) {
				paths = nil
				item, err := ex.GetHistoricCandlesExtended(t.Context(), currency.NewBTCUSD(), asset.Spot, kline.TwoWeek, start, start.AddDate(0, 0, 42))
				require.NoError(t, err, "GetHistoricCandlesExtended must not error")
				assert.Equal(t, requests, paths, "GetHistoricCandlesExtended should read weekly candles, as many as a request returns")
				checkTwoWeekCandles(t, "GetHistoricCandlesExtended", item, start)
			})
		}
		check("in one request", "/v2/candles/trade:1W:tBTCUSD/hist?end=1791763200000&limit=10000&sort=1&start=1788134400000")

		// A request returns at most its limit of weekly candles, two to a two-week candle, so they are paged
		pages := []string{
			"/v2/candles/trade:1W:tBTCUSD/hist?end=1791158400000&limit=5&sort=1&start=1788134400000",
			"/v2/candles/trade:1W:tBTCUSD/hist?end=1791763200000&limit=5&sort=1&start=1791158400000",
		}
		ex.Features.Enabled.Kline.GlobalResultLimit = 5
		check("over two requests", pages...)

		// The weekly candles' own limit applies, should it differ from the two-week candles'
		ex.Features.Enabled.Kline.GlobalResultLimit = 10000
		ex.Features.Enabled.Kline.Intervals = kline.DeployExchangeIntervals(kline.IntervalCapacity{Interval: kline.OneWeek, Capacity: 5}, kline.IntervalCapacity{Interval: kline.TwoWeek})
		check("over two requests by the weekly candles' own limit", pages...)
	})

	t.Run("current two weeks", func(t *testing.T) {
		t.Parallel()
		testCurrentTwoWeeks(t, "GetHistoricCandlesExtended", (*Exchange).GetHistoricCandlesExtended)
	})

	ex := newWrapperTestExchange(t)
	start, end := historyWindow(24 * time.Hour)
	t.Run("no interval", func(t *testing.T) {
		t.Parallel()
		_, err := newUnavailableServerExchange(t).GetHistoricCandlesExtended(t.Context(), currency.NewBTCUSD(), asset.Spot, 0, start, end)
		assert.ErrorIs(t, err, kline.ErrInvalidInterval, "GetHistoricCandlesExtended should need an interval")
	})
	for _, tc := range []struct {
		name string
		a    asset.Item
		p    currency.Pair
		path string
		// untraded is how many minutes before the pair's first trade the window starts
		untraded int
	}{
		{name: "candles over two requests", a: asset.Spot, p: currency.NewBTCUSD(), path: "/v2/candles/trade:1m:tBTCUSD/hist"},
		{name: "a derivative's candles over two requests", a: asset.USDTMarginedFutures, p: testDerivativePair, path: "/v2/candles/trade:1m:tBTCF0:USTF0/hist"},
		{name: "candles after two requests without any", a: asset.Spot, p: currency.NewBTCUSD(), path: "/v2/candles/trade:1m:tBTCUSD/hist", untraded: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			first := time.UnixMilli(1577836800000)
			times, exp := make([]int64, 3), make([]kline.Candle, 3)
			for i := range exp {
				exp[i] = kline.Candle{Time: first.Add(time.Duration(i) * time.Minute), Open: 7200, High: 7201, Low: 7199, Close: 7200 + float64(i)/10, Volume: 1}
				times[len(times)-1-i] = exp[i].Time.UnixMilli()
			}
			var windows [][2]int64
			paged := newHistoryWindowExchange(t, tc.path, times, func(i int) string {
				return `[` + strconv.FormatInt(times[i], 10) + `,7200,` + strconv.FormatFloat(exp[len(exp)-1-i].Close, 'f', -1, 64) + `,7201,7199,1]`
			}, &windows)
			paged.Features.Enabled.Kline.GlobalResultLimit = 2
			expWindows := [][2]int64{{times[2], times[0]}, {times[0], times[0] + time.Minute.Milliseconds()}}
			for i := range tc.untraded {
				at := first.Add(-time.Duration(i+1) * time.Minute).UTC()
				exp = slices.Insert(exp, 0, kline.Candle{Time: at})
				if i%2 == 1 {
					expWindows = slices.Insert(expWindows, 0, [2]int64{at.UnixMilli(), at.Add(2 * time.Minute).UnixMilli()})
				}
			}
			item, err := paged.GetHistoricCandlesExtended(t.Context(), tc.p, tc.a, kline.OneMin, exp[0].Time, first.Add(3*time.Minute))
			require.NoError(t, err, "GetHistoricCandlesExtended must not error over several requests")
			assert.Equal(t, exp, item.Candles, "GetHistoricCandlesExtended should return the candles of every request, and an empty one for each minute before the pair's first trade")
			assert.Equal(t, expWindows, windows, "GetHistoricCandlesExtended should ask for each part of the window once")
		})
	}
	for name, ends := range map[string]time.Duration{"in a day": 24 * time.Hour, "half an hour ago": -30 * time.Minute} {
		t.Run("pages that start in the future, for a window ending "+name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				// Four-hour candles are made from hourly ones, one to a request here. The second hour of the last one opens now, so
				// its page is asked for, by a window that ended in the first hour too, and the pages of the two hours after it
				// start in the future
				time.Sleep(time.Until(time.Date(2026, 10, 15, 13, 0, 0, 0, time.UTC)))
				times := make([]int64, 6)
				for i := range times {
					times[i] = time.Now().Add(-time.Duration(i) * time.Hour).UnixMilli()
				}
				var windows [][2]int64
				paged := newHistoryWindowExchange(t, "/v2/candles/trade:1h:tBTCUSD/hist", times, func(i int) string {
					return `[` + strconv.FormatInt(times[i], 10) + `,7200,7200,7201,7199,1]`
				}, &windows)
				paged.Features.Enabled.Kline.GlobalResultLimit = 1
				item, err := paged.GetHistoricCandlesExtended(t.Context(), currency.NewBTCUSD(), asset.Spot, kline.FourHour, time.UnixMilli(times[5]), time.Now().Add(ends))
				require.NoError(t, err, "GetHistoricCandlesExtended must not error for pages that start in the future")
				assert.Equal(t, [][2]int64{{times[5], times[4]}, {times[4], times[3]}, {times[3], times[2]}, {times[2], times[1]}, {times[1], times[0]}, {times[0], times[0] + 1}}, windows, "GetHistoricCandlesExtended should ask only for the pages that have started")
				assert.Equal(t, []kline.Candle{{Time: time.UnixMilli(times[5]), Open: 7200, High: 7201, Low: 7199, Close: 7200, Volume: 4}}, item.Candles, "GetHistoricCandlesExtended should return the candles of the pages it read")
			})
		})
	}
	t.Run("a refused request", func(t *testing.T) {
		t.Parallel()
		_, err := newResponseServerExchange(t, `["error",10020,"symbol: invalid"]`).GetHistoricCandlesExtended(t.Context(), currency.NewBTCUSD(), asset.Spot, kline.OneHour, start, end)
		var apiErr *APIError
		assert.ErrorAs(t, err, &apiErr, "GetHistoricCandlesExtended should return the error Bitfinex reports")
	})
	item, err := ex.GetHistoricCandlesExtended(t.Context(), currency.NewBTCUSD(), asset.Spot, kline.OneHour, start, end)
	require.NoError(t, err, "GetHistoricCandlesExtended must not error")
	assert.NotEmpty(t, item.Candles, "GetHistoricCandlesExtended should return candles")
}

func TestReadWeeklyForTwoWeeks(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	ex.Features.Enabled.Kline.GlobalResultLimit = 10000
	ex.Features.Enabled.Kline.Intervals = kline.DeployExchangeIntervals(kline.IntervalCapacity{Interval: kline.OneWeek, Capacity: 5}, kline.IntervalCapacity{Interval: kline.TwoWeek})
	for _, tc := range []struct {
		name     string
		interval kline.Interval
		weekly   bool
		exp      kline.Request
	}{
		{name: "daily candles", interval: kline.OneDay, exp: kline.Request{ExchangeInterval: kline.OneDay, RequestLimit: 10000}},
		{name: "weekly candles", interval: kline.OneWeek, exp: kline.Request{ExchangeInterval: kline.OneWeek, RequestLimit: 10000}},
		{name: "two-week candles", interval: kline.TwoWeek, weekly: true, exp: kline.Request{ExchangeInterval: kline.OneWeek, RequestLimit: 5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := &kline.Request{ExchangeInterval: tc.interval, RequestLimit: 10000}
			weekly, err := ex.readWeeklyForTwoWeeks(req)
			require.NoError(t, err, "readWeeklyForTwoWeeks must not error")
			assert.Equal(t, tc.weekly, weekly, "readWeeklyForTwoWeeks should report only two-week candles read weekly")
			assert.Equal(t, &tc.exp, req, "readWeeklyForTwoWeeks should change only a request for two-week candles, to weekly ones up to their limit")
		})
	}
	t.Run("weekly candles unsupported", func(t *testing.T) {
		t.Parallel()
		dailyOnly := newTestExchange(t)
		dailyOnly.Features.Enabled.Kline.Intervals = kline.DeployExchangeIntervals(kline.IntervalCapacity{Interval: kline.OneDay})
		req := &kline.Request{ExchangeInterval: kline.TwoWeek, RequestLimit: 10000}
		weekly, err := dailyOnly.readWeeklyForTwoWeeks(req)
		assert.Error(t, err, "readWeeklyForTwoWeeks should error without a limit for weekly candles")
		assert.False(t, weekly, "readWeeklyForTwoWeeks should not report weekly candles it cannot read")
		assert.Equal(t, &kline.Request{ExchangeInterval: kline.TwoWeek, RequestLimit: 10000}, req, "readWeeklyForTwoWeeks should leave the request as it was")
	})
}

func TestGetCandles(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	_, err := ex.getCandles(t.Context(), currency.NewBTCUSD(), asset.Options, kline.OneHour, time.Time{}, time.Time{}, 1)
	require.ErrorIs(t, err, asset.ErrNotSupported, "getCandles must refuse an asset Bitfinex does not trade")
	start, end := hourlyCandlesWindow()
	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		a     asset.Item
		p     currency.Pair
		limit uint64
		exp   []kline.Candle
	}{
		{a: asset.Spot, p: currency.NewBTCUSD(), limit: testPublicHistoryLimit, exp: []kline.Candle{
			{Time: time.UnixMilli(1792022400000), Open: 81678, High: 81845, Low: 81368, Close: 81659, Volume: 7.16225303},
			{Time: time.UnixMilli(1792026000000), Open: 81675, High: 81930, Low: 81504, Close: 81663, Volume: 6.00131924},
			{Time: time.UnixMilli(1792029600000), Open: 81640, High: 81808, Low: 80210, Close: 81557, Volume: 53.38772928},
		}},
		{a: asset.MarginFunding, p: testFundingUSD, limit: candlesPageLimit, exp: []kline.Candle{
			{Time: time.UnixMilli(1792036800000), Open: 0.00019179, High: 0.00022151, Low: 0.00019179, Close: 0.00022151, Volume: 119250.81208678},
			{Time: time.UnixMilli(1792047600000), Open: 0.00019179, High: 0.00019968, Low: 0.00019179, Close: 0.00019968, Volume: 15762.1},
			{Time: time.UnixMilli(1792054800000), Open: 0.00019179, High: 0.00019179, Low: 0.00016, Close: 0.00019179, Volume: 15728.789999999999},
			{Time: time.UnixMilli(1792058400000), Open: 0.00016, High: 0.00016, Low: 0.00016, Close: 0.00016, Volume: 883.1700000000001},
			{Time: time.UnixMilli(1792069200000), Open: 0.00013055, High: 0.00013055, Low: 0.00013055, Close: 0.00013055, Volume: 402.63},
			{Time: time.UnixMilli(1792076400000), Open: 0.0001511, High: 0.0001511, Low: 0.0001511, Close: 0.0001511, Volume: 14000},
			{Time: time.UnixMilli(1792083600000), Open: 0.0001511, High: 0.00018001, Low: 0.0001511, Close: 0.00018001, Volume: 203495.5745481},
			{Time: time.UnixMilli(1792094400000), Open: 0.0001511, High: 0.0001511, Low: 0.0001511, Close: 0.0001511, Volume: 987},
			{Time: time.UnixMilli(1792098000000), Open: 0.0001511, High: 0.00016, Low: 0.0001511, Close: 0.00016, Volume: 87003.42727405},
			{Time: time.UnixMilli(1792101600000), Open: 0.0001511, High: 0.0001511, Low: 0.0001511, Close: 0.0001511, Volume: 465.04197894},
			{Time: time.UnixMilli(1792105200000), Open: 0.00016, High: 0.00016, Low: 0.0001511, Close: 0.0001511, Volume: 1071.05197894},
			{Time: time.UnixMilli(1792108800000), Open: 0.00016, High: 0.00016, Low: 0.00016, Close: 0.00016, Volume: 606.01},
		}},
	} {
		t.Run(tc.a.String(), func(t *testing.T) {
			candles, err := ex.getCandles(t.Context(), tc.p, tc.a, kline.OneHour, start, end, tc.limit)
			require.NoErrorf(t, err, "getCandles must not error for %s", tc.a)
			require.NotEmptyf(t, candles, "getCandles must return %s candles", tc.a)
			assert.Truef(t, slices.IsSortedFunc(candles, func(a, b kline.Candle) int { return a.Time.Compare(b.Time) }), "getCandles should return %s candles oldest first", tc.a)
			if mockTests {
				assert.Equalf(t, tc.exp, candles, "getCandles should return %s candles as Bitfinex sends them", tc.a)
			}
		})
		t.Run(tc.a.String()+" refused", func(t *testing.T) {
			t.Parallel()
			_, err := newResponseServerExchange(t, `["error",10020,"time_interval: invalid"]`).getCandles(t.Context(), tc.p, tc.a, kline.OneHour, start, end, 1)
			var apiErr *APIError
			assert.ErrorAsf(t, err, &apiErr, "getCandles should return the error Bitfinex reports for %s candles", tc.a)
		})
		t.Run(tc.a.String()+" with an ended context", func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			_, err := newResponseServerExchange(t, `[]`).getCandles(ctx, tc.p, tc.a, kline.OneHour, start, end, 1)
			assert.ErrorIsf(t, err, context.Canceled, "getCandles should read %s candles with its caller's context", tc.a)
		})
	}
	t.Run("an end after now", func(t *testing.T) {
		t.Parallel()
		var query url.Values
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			query = r.URL.Query()
			_, err := w.Write([]byte(`[]`))
			assert.NoError(t, err, "Writing the response should not error")
		}))
		before := time.Now()
		candles, err := ex.getCandles(t.Context(), currency.NewBTCUSD(), asset.Spot, kline.OneHour, before.Add(-time.Hour), before.Add(time.Hour), 2)
		require.NoError(t, err, "getCandles must not error")
		assert.Empty(t, candles, "getCandles should return no candles for an empty history")
		sent, err := strconv.ParseInt(query.Get("end"), 10, 64)
		require.NoError(t, err, "getCandles must send an end")
		assert.GreaterOrEqual(t, sent, before.UnixMilli(), "getCandles should read candles up to now")
		assert.LessOrEqual(t, sent, time.Now().UnixMilli(), "getCandles should end its window now, as Bitfinex refuses a later end")
	})
	t.Run("a window within a millisecond", func(t *testing.T) {
		t.Parallel()
		start := time.UnixMilli(1792022400000)
		var windows [][2]int64
		ex := newHistoryWindowExchange(t, "/v2/candles/trade:1h:tBTCUSD/hist", []int64{start.UnixMilli()}, func(int) string { return `[1792022400000,1,1,1,1,1]` }, &windows)
		candles, err := ex.getCandles(t.Context(), currency.NewBTCUSD(), asset.Spot, kline.OneHour, start, start.Add(500*time.Microsecond), 1)
		require.NoError(t, err, "getCandles must not error")
		assert.Len(t, candles, 1, "getCandles should return the candle opening at the start")
		assert.Equal(t, [][2]int64{{start.UnixMilli(), start.UnixMilli() + 1}}, windows, "getCandles should end the window in the next millisecond, as Bitfinex refuses equal times")
	})
}

func TestGetServerTime(t *testing.T) {
	t.Parallel()
	at, err := e.GetServerTime(t.Context(), asset.Spot)
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetServerTime should not be supported")
	assert.Zero(t, at, "GetServerTime should return no time")
}

func TestGetCurrencyTradeURL(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	btcUSD, ethBTC := currency.NewBTCUSD(), currency.NewPair(currency.ETH, currency.BTC)
	storeTestPairs(t, ex, asset.Spot, currency.Pairs{btcUSD, ethBTC})
	storeTestPairs(t, ex, asset.Margin, currency.Pairs{btcUSD, ethBTC})
	storeTestPairs(t, ex, asset.MarginFunding, currency.Pairs{testFundingUSD, testFundingBTC})
	for _, tc := range []struct {
		name string
		a    asset.Item
		p    currency.Pair
		exp  string
	}{
		{name: "a spot pair", a: asset.Spot, p: btcUSD, exp: "https://trading.bitfinex.com/t/BTC:USD?type=exchange"},
		{name: "a spot pair in lower case", a: asset.Spot, p: btcUSD.Lower(), exp: "https://trading.bitfinex.com/t/BTC:USD?type=exchange"},
		{name: "another spot pair", a: asset.Spot, p: ethBTC, exp: "https://trading.bitfinex.com/t/ETH:BTC?type=exchange"},
		{name: "a margin pair", a: asset.Margin, p: btcUSD, exp: "https://trading.bitfinex.com/t/BTC:USD?type=margin"},
		{name: "another margin pair, in lower case", a: asset.Margin, p: ethBTC.Lower(), exp: "https://trading.bitfinex.com/t/ETH:BTC?type=margin"},
		{name: "a funding currency", a: asset.MarginFunding, p: testFundingUSD, exp: "https://trading.bitfinex.com/f/USD"},
		{name: "another funding currency, in lower case", a: asset.MarginFunding, p: testFundingBTC.Lower(), exp: "https://trading.bitfinex.com/f/BTC"},
		{name: "a USDT margined contract", a: asset.USDTMarginedFutures, p: testDerivativePair, exp: "https://trading.bitfinex.com/t/BTCF0:USTF0"},
		{name: "a coin margined contract", a: asset.CoinMarginedFutures, p: testCoinMarginedPair, exp: "https://trading.bitfinex.com/t/ETHF0:BTCF0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ex.GetCurrencyTradeURL(t.Context(), tc.a, tc.p)
			require.NoErrorf(t, err, "GetCurrencyTradeURL must not error for %s on %s", tc.p, tc.a)
			assert.Equalf(t, tc.exp, got, "GetCurrencyTradeURL should link the trade page of %s on %s", tc.p, tc.a)
		})
	}
	_, err := ex.GetCurrencyTradeURL(t.Context(), asset.Spot, currency.EMPTYPAIR)
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetCurrencyTradeURL should refuse an empty pair")
}

func TestCancelBatchOrdersWithWebsocketConnected(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	t.Run("orders cancelled", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		if !mockTests || e.HTTPRecording || ex.HTTPRecording {
			t.Skip("The recorded orders are not the account's, so Bitfinex would refuse to cancel them")
		}
		venue := connectLoggedInTestExchange(t, ex)
		resp, err := ex.CancelBatchOrders(t.Context(), spotCancels(testWrapperOrderID, "1747566429"))
		require.NoError(t, err, "CancelBatchOrders must not error with the websocket connected")
		exp := map[string]string{testWrapperOrderID: order.PendingCancel.String(), "1747566429": order.UnknownStatus.String()}
		assert.Equal(t, exp, resp.Status, "CancelBatchOrders should report the order Bitfinex's reply names pending cancellation until its close event confirms it, and the one it leaves out unknown")
		assert.Empty(t, venue.inputs(wsOrderCancelMulti), "CancelBatchOrders should send nothing through the websocket, where a late notification would answer the next request")
	})
	// Cancel Orders (multiple) names only the orders it cancels, so a cancellation of orders Bitfinex does not know is
	// expected to succeed naming none, which is not verified live
	t.Run("orders Bitfinex does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		var ex *Exchange
		if mockTests {
			ex = newRequestCheckExchange(t, http.StatusOK, noOrdersCancelled, `POST /v2/auth/w/order/cancel/multi {"id":[4503599627370496,4503599627370497]}`)
		} else {
			ex = newTestExchange(t)
		}
		venue := connectLoggedInTestExchange(t, ex)
		ids := []string{strconv.FormatUint(liveForeignID, 10), strconv.FormatUint(liveForeignID+1, 10)}
		resp, err := ex.CancelBatchOrders(t.Context(), spotCancels(ids...))
		require.NoError(t, err, "CancelBatchOrders must not error with the websocket connected for orders Bitfinex does not know")
		exp := map[string]string{ids[0]: order.UnknownStatus.String(), ids[1]: order.UnknownStatus.String()}
		assert.Equal(t, exp, resp.Status, "CancelBatchOrders should report orders Bitfinex does not know unknown with the websocket connected, as its reply names neither")
		assert.Empty(t, venue.inputs(wsOrderCancelMulti), "CancelBatchOrders should send nothing through the websocket, where a late notification would answer the next request")
	})
}

func TestWrapperOrdersThroughWebsocket(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	t.Run("an order submitted", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex := newTestExchange(t)
		venue := connectLoggedInTestExchange(t, ex)
		req := wsTestOrderRequest(t)
		resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: req.Amount, Price: req.Price})
		require.NoError(t, err, "SubmitOrder must not error through the websocket")
		_, err = ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Stop, Side: order.Sell, Amount: req.Amount, TriggerPrice: math.Inf(1)})
		assert.ErrorIs(t, err, errInvalidPrice, "SubmitOrder should return the websocket order's error")
		_, err = ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Limit, Side: order.Buy, Amount: req.Amount, Price: req.Price, RiskManagementModes: order.RiskManagementModes{StopLoss: order.RiskManagement{Enabled: true, Price: req.Price / 2}}})
		assert.ErrorIs(t, err, errRiskManagementUnsupported, "SubmitOrder should refuse a stop loss through the websocket")
		_, err = ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, AssetType: asset.Spot, Pair: currency.NewBTCUSD(), Type: order.Stop, Side: order.Sell, Amount: req.Amount, TriggerPrice: req.Price / 2, TriggerPriceType: order.MarkPrice})
		assert.ErrorIs(t, err, errTriggerPriceTypeUnsupported, "SubmitOrder should refuse a trigger on the mark price through the websocket")
		if !mockTests {
			id, err := parseOrderID(resp.OrderID)
			require.NoError(t, err, "SubmitOrder must return the order's ID")
			cancelLiveTestOrderOnCleanup(t, id)
			return
		}
		assert.Equal(t, "1185815098", resp.OrderID, "SubmitOrder should return the ID of the order the websocket placed")
		assert.Len(t, venue.inputs(wsOrderNew), 1, "SubmitOrder should place the order through the websocket, and send none it refuses")
	})
	t.Run("an order cancelled", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("The mock's order is not the account's, so Bitfinex would refuse to cancel it")
		}
		ex := newTestExchange(t)
		venue := connectLoggedInTestExchange(t, ex)
		require.NoError(t, ex.CancelOrder(t.Context(), &order.Cancel{OrderID: "1185815100", AssetType: asset.Spot, Pair: currency.NewBTCUSD()}), "CancelOrder must not error through the websocket")
		require.Equal(t, []string{wsOrderCancel}, venue.inputTypes(), "CancelOrder must cancel the order through the websocket, sending no other input")
		inputs := venue.inputs(wsOrderCancel)
		assert.JSONEq(t, `{"id":1185815100}`, string(inputs[0]), "CancelOrder should cancel the order by its ID through the websocket")
	})
	t.Run("an order Bitfinex does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex := newTestExchange(t)
		venue := connectLoggedInTestExchange(t, ex, withUnknownIDs(liveForeignID))
		err := ex.CancelOrder(t.Context(), &order.Cancel{OrderID: strconv.FormatUint(liveForeignID, 10), AssetType: asset.Spot, Pair: currency.NewBTCUSD()})
		requireRefusedAsUnknownOrder(t, err, "CancelOrder through the websocket")
		if mockTests {
			require.Equal(t, []string{wsOrderCancel}, venue.inputTypes(), "CancelOrder must cancel the order through the websocket, sending no other input")
			inputs := venue.inputs(wsOrderCancel)
			assert.JSONEq(t, `{"id":4503599627370496}`, string(inputs[0]), "CancelOrder should cancel the order by its ID through the websocket")
		}
	})
}

func TestAuthenticateWebsocket(t *testing.T) {
	// Not parallel, as other tests sharing the CPU could push it past its time limits
	t.Run("without the account connection", func(t *testing.T) {
		assert.ErrorIs(t, newTestExchange(t).AuthenticateWebsocket(t.Context()), websocket.ErrNotConnected, "AuthenticateWebsocket should need the account connection")
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ex, venue := newWebsocketTestExchange(t, nil)
	require.NoError(t, ex.AuthenticateWebsocket(t.Context()), "AuthenticateWebsocket must not error")
	if mockTests {
		assert.Len(t, venue.events("auth"), 1, "AuthenticateWebsocket should send no login on a connection already logged in as its account")
	}
	ctx := accounts.DeployCredentialsToContext(t.Context(), ex.GetDefaultCredentials())
	ex.SetCredentials(&accounts.Credentials{Key: "other", Secret: "other-secret"})
	require.NoError(t, ex.AuthenticateWebsocket(ctx), "AuthenticateWebsocket must not error with the call's own credentials")
	assert.ErrorIs(t, ex.AuthenticateWebsocket(t.Context()), errWebsocketAuthentication, "AuthenticateWebsocket should refuse another account's login on a connection logged in")
	assert.True(t, ex.canUseWebsocket(ctx), "AuthenticateWebsocket should leave the connection logged in as its account")
	if mockTests {
		assert.Len(t, venue.events("auth"), 1, "AuthenticateWebsocket should send neither the login of the account the connection has, though another is configured, nor the other's")
	}

	t.Run("logins that cannot be sent", func(t *testing.T) {
		if !mockTests {
			t.Skip("only the mock can hold a reply back")
		}
		ex := newTestExchange(t)
		// The mock refuses this key, which leaves the connection without a login
		ex.SetCredentials(&accounts.Credentials{Key: "other", Secret: testAPISecret})
		var logins atomic.Int32
		overlapping := make(chan error, 1)
		venue := connectWebsocketTestExchange(t, ex, nil, withAuthHook(func() {
			// Connecting sends the first
			if logins.Add(1) == 2 {
				overlapping <- ex.AuthenticateWebsocket(t.Context())
			}
		}))
		require.ErrorContains(t, ex.AuthenticateWebsocket(t.Context()), "apikey: invalid", "AuthenticateWebsocket must report a login Bitfinex refuses")
		require.ErrorIs(t, <-overlapping, errWebsocketAuthentication, "AuthenticateWebsocket must refuse a login while another awaits its reply")
		participants, err := request.NewRateLimitBarrierContexts(t.Context(), 2)
		require.NoError(t, err, "NewRateLimitBarrierContexts must not error")
		ctx, cancel := context.WithCancel(participants[0])
		cancel()
		require.ErrorIs(t, ex.AuthenticateWebsocket(ctx), context.Canceled, "AuthenticateWebsocket must report a login whose context ends before it can be sent")
		require.Len(t, venue.events("auth"), 2, "the mock must receive no more than the two logins it refuses")
		ex.SetCredentials(&accounts.Credentials{Key: testAPIKey, Secret: testAPISecret})
		assert.NoError(t, ex.AuthenticateWebsocket(t.Context()), "AuthenticateWebsocket should send another account's login once every login sent is answered")
	})
}

// testStatusReplyAge allows for a live status reply taken before a funding event and read just after it, as the replies
// have been read up to 9 seconds old
const testStatusReplyAge = 30 * time.Second

// testStatusRow returns a contract's status as Bitfinex sends it, up to its current funding rate, with that rate and the
// time of its next funding event
func testStatusRow(symbol, next, rate string) string {
	return `["` + symbol + `",1792129748000,null,70000,70001,null,1000,null,` + next + `,0.00001,10,null,` + rate + `]`
}

// testStatusHistoryRow returns a row of a contract's status history as Bitfinex sends it, with its current funding rate
// and the time of its next funding event
func testStatusHistoryRow(at int64, next time.Time, rate float64) string {
	return `[` + strconv.FormatInt(at, 10) + `,null,70000,70001,null,1000,null,` + strconv.FormatInt(next.UnixMilli(), 10) + `,0.00001,10,null,` + strconv.FormatFloat(rate, 'f', -1, 64) + `,null,null,70000,null,null,100,null,null,null,0.0005,0.0025]`
}

func TestGetFuturesContractDetails(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesContractDetails(t.Context(), asset.Spot)
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset, "GetFuturesContractDetails must refuse a spot asset")
	_, err = e.GetFuturesContractDetails(t.Context(), asset.Futures)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetFuturesContractDetails must refuse a futures asset Bitfinex does not trade")
	const refused = `["error",10020,"symbol: invalid"]`
	info := func(pair string) string {
		return `[[["` + pair + `",[1562164542332,null,null,"0.00004","100.0",null,null,null,0.01,0.005]]]]`
	}
	// Serial, as GetFuturesContractDetails is called again after these cases
	for name, bodies := range map[string]map[string]string{
		"the pair information refused": {"/v2/conf/pub:info:pair:futures": refused},
		"the statuses refused":         {"/v2/conf/pub:info:pair:futures": info("BTCF0:USTF0"), "/v2/status/deriv": refused},
	} {
		t.Run(name, func(t *testing.T) {
			_, err = newPathResponseServerExchange(t, bodies).GetFuturesContractDetails(t.Context(), asset.USDTMarginedFutures)
			var apiErr *APIError
			assert.ErrorAsf(t, err, &apiErr, "GetFuturesContractDetails should return the error Bitfinex reports with %s", name)
		})
	}
	_, err = newPathResponseServerExchange(t, map[string]string{"/v2/conf/pub:info:pair:futures": info("BTCF0")}).GetFuturesContractDetails(t.Context(), asset.USDTMarginedFutures)
	assert.ErrorIs(t, err, errSymbolUnparsable, "GetFuturesContractDetails should refuse a contract it cannot read")
	t.Run("a contract without an initial margin, after a test contract", func(t *testing.T) {
		t.Parallel()
		contracts, err := newPathResponseServerExchange(t, map[string]string{
			"/v2/conf/pub:info:pair:futures": `[[["TESTBTCF0:TESTUSDTF0",[1594021206659,null,null,"0.00004","1000.0",null,null,null,0.01,0.005]],` +
				`["BTCF0:USTF0",[1562164542332,null,null,"0.00004","100.0",null,null,null,null,null]]]]`,
			"/v2/status/deriv": `[["tBTCF0:USTF0",1798398794000,null,50175,50143.5,null,57554625.9,null,1798416000000,0.00023,3696,null,0,null,null,50150.7,null,null,9787.6,null,null,null,0.0005,0.0025]]`,
		}).GetFuturesContractDetails(t.Context(), asset.USDTMarginedFutures)
		require.NoError(t, err, "GetFuturesContractDetails must not error for a contract without an initial margin")
		require.Len(t, contracts, 1, "GetFuturesContractDetails must return the contract after a test contract")
		assert.Zero(t, contracts[0].MaxLeverage, "GetFuturesContractDetails should give no leverage for a contract without an initial margin")
		assert.Equal(t, decimal.MustFromFloat(0.0025), contracts[0].FundingRateCeiling, "GetFuturesContractDetails should give the contract's funding cap from the only status")
	})
	for a, exp := range map[asset.Item][]string{
		asset.USDTMarginedFutures: {"BTCF0:USTF0 0.0001", "ETHF0:USTF0 0.0002"},
		asset.CoinMarginedFutures: {"ETHF0:BTCF0 0.0003"},
	} {
		t.Run(a.String()+" contracts, their statuses in another order", func(t *testing.T) {
			t.Parallel()
			const next = "1792137600000"
			contracts, err := newPathResponseServerExchange(t, map[string]string{
				"/v2/conf/pub:info:pair:futures": `[[["BTCF0:USTF0",[1562164542332,null,null,"0.00004","100.0",null,null,null,0.01,0.005]],["ETHF0:USTF0",[1566972142699,null,null,"0.0008","1000.0",null,null,null,0.01,0.005]],` +
					`["ETHF0:BTCF0",[1608633542930,null,null,"0.0008","100.0",null,null,null,0.01,0.005]]]]`,
				"/v2/status/deriv": testRecords(testStatusRow("tETHF0:BTCF0", next, "0.0003"), testStatusRow("tETHF0:USTF0", next, "0.0002"), testStatusRow("tBTCF0:USTF0", next, "0.0001")),
			}).GetFuturesContractDetails(t.Context(), a)
			require.NoErrorf(t, err, "GetFuturesContractDetails must not error for %s", a)
			rates := make([]string, len(contracts))
			for i := range contracts {
				rates[i] = contracts[i].Name.String() + " " + contracts[i].LatestRate.Rate.String()
			}
			assert.Equalf(t, exp, rates, "GetFuturesContractDetails should give each %s contract its own rate", a)
		})
	}
	// The cases share e, so each also checks that a call keeps nothing from the last
	for a, p := range map[asset.Item]currency.Pair{asset.USDTMarginedFutures: testDerivativeSymbolPair, asset.CoinMarginedFutures: testCoinMarginedSymbolPair} {
		t.Run(a.String(), func(t *testing.T) {
			before := time.Now()
			contracts, err := e.GetFuturesContractDetails(t.Context(), a)
			require.NoErrorf(t, err, "GetFuturesContractDetails must not error for %s", a)
			i := slices.IndexFunc(contracts, func(c futures.Contract) bool { return c.Name.Equal(p) })
			require.NotEqualf(t, -1, i, "GetFuturesContractDetails must return %s's %s contract", a, p)
			for j := range contracts {
				assert.Equalf(t, a, derivativeAsset(contracts[j].Name.Quote), "GetFuturesContractDetails should return only the contracts %s margins, got %s", a, contracts[j].Name)
				assert.NotContainsf(t, contracts[j].Name.String(), testListingMarker, "GetFuturesContractDetails should leave out %s test contracts", a)
			}
			if !mockTests {
				c := contracts[i]
				assert.Equalf(t, futures.Perpetual, c.Type, "%s should be perpetual", p)
				assert.Equalf(t, p.Quote.Upper(), c.SettlementCurrency, "%s should settle in its collateral", p)
				assert.Positivef(t, c.MaxLeverage, "%s should have a maximum leverage", p)
				assert.WithinDurationf(t, before, c.LatestRate.Time, derivativeFundingInterval+testStatusReplyAge, "%s's latest funding rate should be from its last funding event", p)
				return
			}
			collateral := p.Quote.Upper()
			exp := futures.Contract{
				Exchange: e.Name, Name: p, Asset: a, IsActive: true, Type: futures.Perpetual, SettlementType: futures.Linear, SettlementCurrency: collateral,
				MarginCurrency: collateral, Multiplier: 1, MaxLeverage: 100, FundingRateFloor: decimal.MustFromFloat(-0.0025), FundingRateCeiling: decimal.MustFromFloat(0.0025),
			}
			if a == asset.USDTMarginedFutures {
				exp.Underlying, exp.StartDate = currency.NewPair(currency.BTC, currency.UST), time.UnixMilli(1562164542332)
				exp.LatestRate = fundingrate.Rate{Time: testDerivativeNextFunding.Add(-8 * time.Hour), Rate: decimal.MustFromFloat(0.00003859)}
			} else {
				exp.Underlying, exp.StartDate = currency.NewPair(currency.ETH, currency.BTC), time.UnixMilli(1608633542930)
				exp.LatestRate = fundingrate.Rate{Time: testDerivativeNextFunding.Add(-8 * time.Hour), Rate: decimal.MustFromFloat(0)}
			}
			assert.Equalf(t, exp, contracts[i], "GetFuturesContractDetails should describe the %s contract", p)
		})
	}
	if mockTests {
		contracts, err := e.GetFuturesContractDetails(t.Context(), asset.USDTMarginedFutures)
		require.NoError(t, err, "GetFuturesContractDetails must not error")
		leverages := make(map[string]float64, len(contracts))
		for i := range contracts {
			leverages[contracts[i].Name.String()] = contracts[i].MaxLeverage
		}
		assert.Len(t, contracts, len(leverages), "GetFuturesContractDetails should return each USDT margined contract once")
		assert.Equal(t, map[string]float64{"AAVEF0:USTF0": 100, "ADAF0:USTF0": 100, "ALGF0:USTF0": 100, "ALLOF0:USTF0": 20, "APEF0:USTF0": 100, "BTCF0:USTF0": 100}, leverages, "GetFuturesContractDetails should give every USDT margined contract recorded its own leverage")
	}
}

func TestLatestFundingRate(t *testing.T) {
	t.Parallel()
	next := time.UnixMilli(1792137600000)
	assert.Equal(t, fundingrate.Rate{Time: next.Add(-derivativeFundingInterval), Rate: decimal.MustFromFloat(0.00010884)},
		latestFundingRate(&DerivativeStatusResponse{CurrentFunding: 0.00010884, NextFundingTime: types.Time(next)}), "latestFundingRate should be the current funding, set a funding interval before the next event")
	assert.Equal(t, fundingrate.Rate{Rate: decimal.MustFromFloat(0.00010884)}, latestFundingRate(&DerivativeStatusResponse{CurrentFunding: 0.00010884}),
		"latestFundingRate should leave the time unset without the next funding event's")
}

func TestGetLatestFundingRates(t *testing.T) {
	t.Parallel()
	_, err := e.GetLatestFundingRates(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetLatestFundingRates must reject a nil request")
	_, err = e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Margin, Pair: currency.NewBTCUSD()})
	require.ErrorIs(t, err, futures.ErrNotPerpetualFuture, "GetLatestFundingRates must refuse an asset trading no perpetual contracts")
	_, err = e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair, IncludePredictedRate: true})
	require.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetLatestFundingRates must refuse a predicted rate, which Bitfinex does not give")
	_, err = e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.USDTMarginedFutures, Pair: testCoinMarginedPair})
	require.ErrorIs(t, err, errPairNotOfAsset, "GetLatestFundingRates must refuse a pair the asset does not trade")
	var apiErr *APIError
	_, err = newResponseServerExchange(t, `["error",10020,"symbol: invalid"]`).GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair})
	require.ErrorAs(t, err, &apiErr, "GetLatestFundingRates must return the error Bitfinex reports")
	_, err = newResponseServerExchange(t, `[]`).GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair})
	require.ErrorIs(t, err, fundingrate.ErrNoFundingRatesFound, "GetLatestFundingRates must report a contract Bitfinex has no status for")
	disabled := newWrapperTestExchange(t)
	require.NoError(t, disabled.CurrencyPairs.SetAssetEnabled(asset.CoinMarginedFutures, false), "SetAssetEnabled must not error")
	_, err = disabled.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.CoinMarginedFutures})
	require.ErrorIs(t, err, asset.ErrNotEnabled, "GetLatestFundingRates must refuse the enabled pairs of an asset not enabled")
	none := newWrapperTestExchange(t)
	require.NoError(t, none.CurrencyPairs.StorePairs(asset.CoinMarginedFutures, nil, true), "StorePairs must not error")
	_, err = none.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.CoinMarginedFutures})
	require.ErrorIs(t, err, currency.ErrCurrencyPairsEmpty, "GetLatestFundingRates must refuse an asset without enabled pairs")
	ex := newWrapperTestExchange(t)
	// The cases share ex, so each also checks that a call keeps nothing from the last
	for a, req := range map[asset.Item]*fundingrate.LatestRateRequest{
		asset.USDTMarginedFutures: {Asset: asset.USDTMarginedFutures, Pair: testDerivativePair},
		// The asset's enabled pairs, without a pair
		asset.CoinMarginedFutures: {Asset: asset.CoinMarginedFutures},
	} {
		t.Run(a.String(), func(t *testing.T) {
			before := time.Now()
			rates, err := ex.GetLatestFundingRates(t.Context(), req)
			after := time.Now()
			require.NoErrorf(t, err, "GetLatestFundingRates must not error for %s", a)
			require.Lenf(t, rates, 1, "GetLatestFundingRates must return %s's rate", a)
			assert.WithinRangef(t, rates[0].TimeChecked, before, after, "the %s rate should be checked now", a)
			rates[0].TimeChecked = time.Time{}
			if !mockTests {
				assert.Equalf(t, derivativeFundingInterval, rates[0].TimeOfNextRate.Sub(rates[0].LatestRate.Time), "the %s rate should be set a funding interval before the next", a)
				assert.Truef(t, rates[0].TimeOfNextRate.After(before.Add(-testStatusReplyAge)), "the %s rate's next funding event should be to come", a)
				return
			}
			exp := fundingrate.LatestRateResponse{Exchange: ex.Name, Asset: a, Pair: testDerivativePair, TimeOfNextRate: testDerivativeNextFunding}
			exp.LatestRate = fundingrate.Rate{Time: testDerivativeNextFunding.Add(-8 * time.Hour), Rate: decimal.MustFromFloat(0.00003859)}
			if a == asset.CoinMarginedFutures {
				enabled, err := ex.GetEnabledPairs(a)
				require.NoError(t, err, "GetEnabledPairs must not error")
				exp.Pair, exp.LatestRate.Rate = enabled[0], decimal.MustFromFloat(0)
			}
			assert.Equalf(t, exp, rates[0], "GetLatestFundingRates should return the rate Bitfinex set at %s's latest funding event", exp.Pair)
		})
	}
	btc, eth := testStatusRow("tBTCF0:USTF0", "1792137600000", "0.0001"), testStatusRow("tETHF0:USTF0", "1792166400000", "0.0002")
	for _, tc := range []struct {
		name, statuses string
		err            error
	}{
		{name: "two contracts, their statuses in another order", statuses: testRecords(eth, btc)},
		{name: "two contracts, one without a status", statuses: testRecords(btc), err: fundingrate.ErrNoFundingRatesFound},
		{name: "two contracts, one with another's status on its base", statuses: testRecords(btc, testStatusRow("tETHF0:BTCF0", "1792137600000", "0.0003")), err: fundingrate.ErrNoFundingRatesFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newResponseServerExchange(t, tc.statuses)
			pairs := currency.Pairs{testDerivativePair, currency.NewPair(currency.NewCode("ETHF0"), currency.NewCode("USTF0"))}
			storeTestPairs(t, ex, asset.USDTMarginedFutures, pairs)
			pairs, err := ex.GetEnabledPairs(asset.USDTMarginedFutures)
			require.NoError(t, err, "GetEnabledPairs must not error")
			require.Len(t, pairs, 2, "GetEnabledPairs must return both contracts")
			rates, err := ex.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.USDTMarginedFutures})
			require.ErrorIs(t, err, tc.err, "GetLatestFundingRates must error only for a contract without a status")
			if tc.err != nil {
				assert.Nil(t, rates, "GetLatestFundingRates should return no rates when a contract has none")
				return
			}
			for i := range rates {
				rates[i].TimeChecked = time.Time{}
			}
			rate := func(p currency.Pair, next int64, rate float64) fundingrate.LatestRateResponse {
				at := time.UnixMilli(next)
				return fundingrate.LatestRateResponse{Exchange: ex.Name, Asset: asset.USDTMarginedFutures, Pair: p, LatestRate: fundingrate.Rate{Time: at.Add(-derivativeFundingInterval), Rate: decimal.MustFromFloat(rate)}, TimeOfNextRate: at}
			}
			assert.Equal(t, []fundingrate.LatestRateResponse{rate(pairs[0], 1792137600000, 0.0001), rate(pairs[1], 1792166400000, 0.0002)}, rates, "GetLatestFundingRates should return each contract's own rate, in its pairs' order")
		})
	}
}

func TestGetHistoricalFundingRates(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	t.Run("rates over two pages of snapshots", func(t *testing.T) {
		t.Parallel()
		// A snapshot a minute, seven seconds past it, so no page ends at the window's start
		start := time.Now().Add(-10 * 24 * time.Hour).Truncate(derivativeFundingInterval)
		end := start.Add(90 * time.Hour)
		// The snapshots of the interval before the window report the rate of the event at its start
		first := start.Add(-derivativeFundingInterval)
		const snapshots = 6000
		times := make([]int64, snapshots)
		for i := range snapshots {
			times[i] = first.Add(time.Duration(snapshots-1-i)*time.Minute + 7*time.Second).UnixMilli()
		}
		event := func(ms int64) int { return int(time.UnixMilli(ms).Sub(first) / derivativeFundingInterval) }
		rate := func(e int) float64 { return float64(e+1) / 10000 }
		row := func(i int) string {
			e := event(times[i])
			next := start.Add(time.Duration(e) * derivativeFundingInterval)
			current := rate(e)
			if i > 0 && event(times[i-1]) == e {
				// A rate can change before its event, as BTC's did on 25 March 2026, so only the last snapshot has the one applied
				current /= 2
			}
			return testStatusHistoryRow(times[i], next, current)
		}
		var windows [][2]int64
		ex := newHistoryWindowExchange(t, "/v2/status/deriv/tBTCF0:USTF0/hist", times, row, &windows)
		rates, err := ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair, StartDate: start, EndDate: end})
		require.NoError(t, err, "GetHistoricalFundingRates must not error over two pages of snapshots")
		exp := make([]fundingrate.Rate, 0, 12)
		for e := 0; !start.Add(time.Duration(e) * derivativeFundingInterval).After(end); e++ {
			exp = append(exp, fundingrate.Rate{Time: start.Add(time.Duration(e) * derivativeFundingInterval), Rate: decimal.MustFromFloat(rate(e))})
		}
		assert.Equal(t, exp, rates.FundingRates, "GetHistoricalFundingRates should return every funding event's rate in the window, oldest first")
		require.Len(t, windows, 2, "GetHistoricalFundingRates must read two pages of snapshots")
		assert.Equal(t, [2]int64{first.UnixMilli(), end.UnixMilli()}, windows[0], "the first page should cover the window and a funding interval before it")
		newest := slices.IndexFunc(times, func(ms int64) bool { return ms <= end.UnixMilli() })
		assert.Equal(t, [2]int64{first.UnixMilli(), times[newest+statusHistoryPageLimit-1]}, windows[1], "the second page should end at the first's oldest snapshot")
	})
	t.Run("a page of snapshots back to the window's start", func(t *testing.T) {
		t.Parallel()
		event := time.UnixMilli(1790812800000)
		first := event.Add(-derivativeFundingInterval)
		times := make([]int64, statusHistoryPageLimit)
		for i := range times {
			times[i] = first.UnixMilli() + int64(len(times)-1-i)
		}
		var windows [][2]int64
		ex := newHistoryWindowExchange(t, "/v2/status/deriv/tBTCF0:USTF0/hist", times, func(i int) string { return testStatusHistoryRow(times[i], event, 0.0001) }, &windows)
		rates, err := ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair, StartDate: event, EndDate: event.Add(time.Hour)})
		require.NoError(t, err, "GetHistoricalFundingRates must not error for a page of snapshots back to the window's start")
		assert.Equal(t, []fundingrate.Rate{{Time: event, Rate: decimal.MustFromFloat(0.0001)}}, rates.FundingRates, "GetHistoricalFundingRates should return the event's rate once")
		assert.Equal(t, [][2]int64{{first.UnixMilli(), event.Add(time.Hour).UnixMilli()}, {first.UnixMilli() - 1, first.UnixMilli()}}, windows, "the second page should start a millisecond earlier, as Bitfinex refuses a window ending where it starts")
	})

	for name, set := range map[string][]float64{
		"one snapshot between funding events":                           {0.0003, 0.0002, 0.0001},
		"one snapshot between funding events, the last two at one rate": {0.0003, 0.0002, 0.0001, 0.0001},
		"one snapshot between funding events, one negative, one zero":   {-0.0001, 0, 0.0001},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			first, events := time.UnixMilli(1790812800000), len(set)
			// The snapshots, newest first, come three hours before each funding event, whose rate they report
			times, exp := make([]int64, events), make([]fundingrate.Rate, events)
			for i, rate := range set {
				event := first.Add(time.Duration(i) * derivativeFundingInterval)
				times[events-1-i] = event.Add(-3 * time.Hour).UnixMilli()
				exp[i] = fundingrate.Rate{Time: event, Rate: decimal.MustFromFloat(rate)}
			}
			row := func(i int) string {
				next := first.Add(time.Duration(events-1-i) * derivativeFundingInterval)
				return testStatusHistoryRow(times[i], next, set[events-1-i])
			}
			for name, tc := range map[string]struct {
				start time.Time
				exp   []fundingrate.Rate
			}{
				"a window starting at an event":        {start: first, exp: exp},
				"a window starting between two events": {start: first.Add(4 * time.Hour), exp: exp[1:]},
			} {
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					var windows [][2]int64
					ex := newHistoryWindowExchange(t, "/v2/status/deriv/tBTCF0:USTF0/hist", times, row, &windows)
					end := exp[events-1].Time.Add(4 * time.Hour)
					rates, err := ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair, StartDate: tc.start, EndDate: end})
					require.NoError(t, err, "GetHistoricalFundingRates must not error")
					assert.Equal(t, tc.exp, rates.FundingRates, "GetHistoricalFundingRates should return the rates applied within the window alone")
				})
			}
		})
	}

	t.Run("window end", func(t *testing.T) {
		t.Parallel()
		var ends []int64
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			end, err := strconv.ParseInt(r.URL.Query().Get("end"), 10, 64)
			assert.NoError(t, err, "the status history request should have an end")
			ends = append(ends, end)
			_, err = w.Write([]byte(`[]`))
			assert.NoError(t, err, "Writing the response should not error")
		}))
		past, now := time.UnixMilli(1792022400000), time.Now()
		// The cases share ex and the ends it records in order, so each also checks that a call keeps nothing from the last
		for _, tc := range []struct {
			name       string
			start, end time.Time
			// exp is the end the request should give, or now when unset
			exp int64
		}{
			// The window's own snapshots report the rate of an event at its end
			{name: "a past window", start: past, end: past.Add(16 * time.Hour), exp: past.Add(16 * time.Hour).UnixMilli()},
			{name: "a window ending now", start: now.Add(-16 * time.Hour), end: now, exp: now.UnixMilli()},
			// Bitfinex refuses a window ending after the current UTC day, so one ending later than now ends now
			{name: "a window ending after now", start: now.Add(-16 * time.Hour), end: now.Add(derivativeFundingInterval)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ends = nil
				earliest := time.Now().UnixMilli()
				_, err := ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair, StartDate: tc.start, EndDate: tc.end})
				latest := time.Now().UnixMilli()
				require.ErrorIs(t, err, fundingrate.ErrNoFundingRatesFound, "GetHistoricalFundingRates must find no rates in an empty history")
				require.Len(t, ends, 1, "GetHistoricalFundingRates must request one page of the status history")
				if tc.exp != 0 {
					earliest, latest = tc.exp, tc.exp
				}
				assert.GreaterOrEqualf(t, ends[0], earliest, "a window ending at %s should request the status history up to its end, but not past now", tc.end)
				assert.LessOrEqualf(t, ends[0], latest, "a window ending at %s should request the status history up to its end, but not past now", tc.end)
			})
		}
	})

	t.Run("a window starting in the present millisecond", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			time.Sleep(437 * time.Millisecond)
			start := time.Now()
			var windows [][2]int64
			ex := newHistoryWindowExchange(t, "/v2/status/deriv/tBTCF0:USTF0/hist", nil, nil, &windows)
			_, err := ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair, StartDate: start, EndDate: start.Add(time.Hour)})
			require.ErrorIs(t, err, fundingrate.ErrNoFundingRatesFound, "GetHistoricalFundingRates must find no rates in an empty history")
			assert.Equal(t, [][2]int64{{start.Add(-derivativeFundingInterval).UnixMilli(), start.UnixMilli()}}, windows, "GetHistoricalFundingRates should end the window now")
		})
	})

	// The cases' times run from a funding event three hours before the present, their snapshots newest first. The history is
	// read from 8 hours before the window where a case doesn't say from when
	type snapshot struct {
		at, next time.Duration
		rate     float64
	}
	year1970 := time.Unix(0, 0).Sub(testHistoryStart)
	for name, tc := range map[string]struct {
		start, end, from time.Duration
		history          []snapshot
		exp              []float64
	}{
		"a window ending at an event yet to come":          {end: 8 * time.Hour, history: []snapshot{{2 * time.Hour, 8 * time.Hour, 0.0002}, {-time.Hour, 0, 0.0001}}, exp: []float64{0.0001}},
		"a window within the millisecond before the event": {start: -time.Millisecond, end: -time.Nanosecond, history: []snapshot{{-time.Minute, 0, 0.0001}}},
		"a window starting a nanosecond after the event":   {start: time.Nanosecond, end: time.Hour, history: []snapshot{{-time.Minute, 0, 0.0001}}},
		"a window starting a second into 1970":             {start: year1970 + time.Second, end: time.Hour, from: year1970 + time.Second, history: []snapshot{{-time.Minute, 0, 0.0001}}, exp: []float64{0.0001}},
		"a window starting 8 hours into 1970":              {start: year1970 + 8*time.Hour, end: time.Hour, from: year1970 + 8*time.Hour, history: []snapshot{{-time.Minute, 0, 0.0001}}, exp: []float64{0.0001}},
		"a window starting just over 8 hours into 1970":    {start: year1970 + 8*time.Hour + time.Millisecond, end: time.Hour, history: []snapshot{{-time.Minute, 0, 0.0001}}, exp: []float64{0.0001}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				event := testHistoryStart
				time.Sleep(time.Until(event.Add(3 * time.Hour)))
				times := make([]int64, len(tc.history))
				for i, s := range tc.history {
					times[i] = event.Add(s.at).UnixMilli()
				}
				row := func(i int) string {
					return testStatusHistoryRow(times[i], event.Add(tc.history[i].next), tc.history[i].rate)
				}
				var windows [][2]int64
				ex := newHistoryWindowExchange(t, "/v2/status/deriv/tBTCF0:USTF0/hist", times, row, &windows)
				rates, err := ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair, StartDate: event.Add(tc.start), EndDate: event.Add(tc.end)})
				require.Len(t, windows, 1, "GetHistoricalFundingRates must request one page of the status history")
				assert.Equal(t, event.Add(cmp.Or(tc.from, tc.start-derivativeFundingInterval)).UnixMilli(), windows[0][0], "GetHistoricalFundingRates should read the status history from 8 hours before the window, or from its start in the first hours of 1970")
				if len(tc.exp) == 0 {
					require.ErrorIs(t, err, fundingrate.ErrNoFundingRatesFound, "GetHistoricalFundingRates must leave out an event outside the window")
					return
				}
				require.NoError(t, err, "GetHistoricalFundingRates must not error")
				assert.Equal(t, []fundingrate.Rate{{Time: time.UnixMilli(event.UnixMilli()), Rate: decimal.MustFromFloat(tc.exp[0])}}, rates.FundingRates, "GetHistoricalFundingRates should return the window's event, and none yet to come")
			})
		})
	}

	t.Run("a coin margined contract in lower case", func(t *testing.T) {
		t.Parallel()
		event, pair := time.UnixMilli(1792022400000), testCoinMarginedSymbolPair.Lower()
		at := event.Add(-time.Minute).UnixMilli()
		var windows [][2]int64
		ex := newHistoryWindowExchange(t, "/v2/status/deriv/tETHF0:BTCF0/hist", []int64{at}, func(int) string { return testStatusHistoryRow(at, event, 0.0001) }, &windows)
		rates, err := ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.CoinMarginedFutures, Pair: pair, StartDate: event, EndDate: event.Add(time.Hour)})
		require.NoError(t, err, "GetHistoricalFundingRates must not error for a coin margined contract")
		rate := fundingrate.Rate{Time: event, Rate: decimal.MustFromFloat(0.0001)}
		assert.Equal(t, &fundingrate.HistoricalRates{
			Exchange: ex.Name, Asset: asset.CoinMarginedFutures, Pair: pair, StartDate: event, EndDate: event, LatestRate: rate, FundingRates: []fundingrate.Rate{rate},
		}, rates, "GetHistoricalFundingRates should return a coin margined contract's own rates")
	})

	// Beside the scenario above, as when it was a test of its own
	t.Run("rates over a window", func(t *testing.T) {
		t.Parallel()
		start, end := historyWindow(16 * time.Hour)
		_, err := e.GetHistoricalFundingRates(t.Context(), nil)
		require.ErrorIs(t, err, common.ErrNilPointer, "GetHistoricalFundingRates must reject a nil request")
		// The cases share e in order, so each also checks that a call keeps nothing from the last
		for _, tc := range []struct {
			name string
			r    fundingrate.HistoricalRatesRequest
			err  error
		}{
			{name: "spot", r: fundingrate.HistoricalRatesRequest{Asset: asset.Spot, Pair: currency.NewBTCUSD(), StartDate: start, EndDate: end}, err: futures.ErrNotPerpetualFuture},
			{name: "payments", r: fundingrate.HistoricalRatesRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair, StartDate: start, EndDate: end, IncludePayments: true}, err: common.ErrFunctionNotSupported},
			{name: "predicted rate", r: fundingrate.HistoricalRatesRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair, StartDate: start, EndDate: end, IncludePredictedRate: true}, err: common.ErrFunctionNotSupported},
			{name: "start after end", r: fundingrate.HistoricalRatesRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair, StartDate: end, EndDate: start}, err: common.ErrStartAfterEnd},
			{name: "no start", r: fundingrate.HistoricalRatesRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair, EndDate: end}, err: common.ErrDateUnset},
			{name: "no pair", r: fundingrate.HistoricalRatesRequest{Asset: asset.USDTMarginedFutures, StartDate: start, EndDate: end}, err: currency.ErrCurrencyPairEmpty},
			{name: "a coin margined contract as a USDT margined one", r: fundingrate.HistoricalRatesRequest{Asset: asset.USDTMarginedFutures, Pair: testCoinMarginedPair, StartDate: start, EndDate: end}, err: errPairNotOfAsset},
			{name: "a USDT margined contract as a coin margined one", r: fundingrate.HistoricalRatesRequest{Asset: asset.CoinMarginedFutures, Pair: testDerivativePair, StartDate: start, EndDate: end}, err: errPairNotOfAsset},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := e.GetHistoricalFundingRates(t.Context(), &tc.r)
				assert.ErrorIsf(t, err, tc.err, "GetHistoricalFundingRates should refuse %+v", tc.r)
			})
		}
		_, err = newRefusingServerExchange(t, `["error",10020,"symbol: invalid"]`).GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair, StartDate: start, EndDate: end})
		var apiErr *APIError
		assert.ErrorAs(t, err, &apiErr, "GetHistoricalFundingRates should return the error Bitfinex reports")
		// The recorded request starts an interval before the window
		start, end = historyWindow(24 * time.Hour)
		start = start.Add(derivativeFundingInterval)
		rates, err := e.GetHistoricalFundingRates(mockRequestContext(t), &fundingrate.HistoricalRatesRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair, StartDate: start, EndDate: end})
		require.NoError(t, err, "GetHistoricalFundingRates must not error")
		if !mockTests {
			require.NotEmpty(t, rates.FundingRates, "GetHistoricalFundingRates must return the window's rates")
			for i := range rates.FundingRates {
				set := rates.FundingRates[i].Time
				assert.Falsef(t, set.Before(start) || set.After(end), "the rate applied at %s should be within the window", set)
				if i > 0 {
					assert.Equal(t, derivativeFundingInterval, set.Sub(rates.FundingRates[i-1].Time), "rates should be applied a funding interval apart, oldest first")
				}
			}
			assert.Equal(t, rates.FundingRates[len(rates.FundingRates)-1], rates.LatestRate, "the latest rate should be the window's last")
			return
		}
		// The window covers three funding events, whose rates the snapshots before each report
		set := func(hours int, rate float64) fundingrate.Rate {
			return fundingrate.Rate{Time: time.UnixMilli(testHistoryStart.UnixMilli()).Add(time.Duration(hours) * time.Hour), Rate: decimal.MustFromFloat(rate)}
		}
		exp := []fundingrate.Rate{set(8, 0.0001331), set(16, 0.00003394), set(24, 0.0000682)}
		assert.Equal(t, &fundingrate.HistoricalRates{
			Exchange: e.Name, Asset: asset.USDTMarginedFutures, Pair: testDerivativePair, StartDate: exp[0].Time, EndDate: exp[2].Time, LatestRate: exp[2], FundingRates: exp,
		}, rates, "GetHistoricalFundingRates should return the rate applied at each of the window's funding events")

		empty := newResponseServerExchange(t, `[]`)
		_, err = empty.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair, StartDate: start, EndDate: end})
		assert.ErrorIs(t, err, fundingrate.ErrNoFundingRatesFound, "GetHistoricalFundingRates should report a window without funding rates")
	})
}

func TestIsPerpetualFutureCurrency(t *testing.T) { //nolint:tparallel // serial subtests share e
	t.Parallel()
	// The cases share e, so each also checks that a call keeps nothing from the last
	for a, exp := range map[asset.Item]bool{asset.USDTMarginedFutures: true, asset.CoinMarginedFutures: true, asset.Spot: false, asset.Margin: false, asset.Futures: false} {
		t.Run(a.String(), func(t *testing.T) {
			got, err := e.IsPerpetualFutureCurrency(a, testDerivativePair)
			require.NoErrorf(t, err, "IsPerpetualFutureCurrency must not error for %s", a)
			assert.Equalf(t, exp, got, "IsPerpetualFutureCurrency should report whether %s trades perpetual contracts", a)
		})
	}
}

func TestGetCollateralCurrencyForContract(t *testing.T) { //nolint:tparallel // serial subtests share e
	t.Parallel()
	// The cases share e, so each also checks that a call keeps nothing from the last
	for a, p := range map[asset.Item]currency.Pair{asset.USDTMarginedFutures: testDerivativePair, asset.CoinMarginedFutures: currency.NewPairWithDelimiter("ETHF0", "btcf0", "-")} {
		t.Run(a.String(), func(t *testing.T) {
			c, ca, err := e.GetCollateralCurrencyForContract(a, p)
			require.NoErrorf(t, err, "GetCollateralCurrencyForContract must not error for %s", a)
			assert.Truef(t, p.Quote.Equal(c), "%s's collateral should be its quote currency", p)
			assert.Equalf(t, p.Quote.Upper().String(), c.String(), "%s's collateral should be named in upper case", p)
			assert.Equalf(t, a, ca, "%s's collateral should be held for its asset", p)
		})
	}
	_, _, err := e.GetCollateralCurrencyForContract(asset.Margin, currency.NewBTCUSD())
	assert.ErrorIs(t, err, futures.ErrNotPerpetualFuture, "GetCollateralCurrencyForContract should refuse an asset trading no perpetual contracts")
	_, _, err = e.GetCollateralCurrencyForContract(asset.USDTMarginedFutures, testCoinMarginedPair)
	assert.ErrorIs(t, err, errPairNotOfAsset, "GetCollateralCurrencyForContract should refuse a pair the asset does not trade")
}

func TestGetOpenInterest(t *testing.T) {
	t.Parallel()
	spot := key.PairAsset{Base: currency.BTC.Item, Quote: currency.USD.Item, Asset: asset.Spot}
	_, err := e.GetOpenInterest(t.Context(), spot)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetOpenInterest must refuse an asset trading no perpetual contracts")
	t.Run("a pair the asset does not trade", func(t *testing.T) {
		t.Parallel()
		_, err := newUnavailableServerExchange(t).GetOpenInterest(t.Context(), key.PairAsset{Base: currency.BTC.Item, Quote: currency.USD.Item, Asset: asset.USDTMarginedFutures})
		assert.ErrorIs(t, err, errPairNotOfAsset, "GetOpenInterest should refuse a pair the asset does not trade")
	})
	t.Run("a refused request", func(t *testing.T) {
		t.Parallel()
		_, err := newResponseServerExchange(t, `["error",10020,"symbol: invalid"]`).GetOpenInterest(t.Context())
		var apiErr *APIError
		assert.ErrorAs(t, err, &apiErr, "GetOpenInterest should return the error Bitfinex reports")
	})
	t.Run("a contract it cannot read", func(t *testing.T) {
		t.Parallel()
		_, err := newResponseServerExchange(t, `[["tBTCF0",1798398794000,null,50175,50143.5,null,57554625.9,null,1798416000000,0.00023,3696,null,0,null,null,50150.7,null,null,9787.6,null,null,null,0.0005,0.0025]]`).GetOpenInterest(t.Context())
		assert.ErrorIs(t, err, errSymbolUnparsable, "GetOpenInterest should refuse a contract it cannot read")
	})
	p := currency.NewPair(currency.NewCode("TESTBTCF0"), currency.NewCode("TESTUSDTF0"))
	testKey := key.PairAsset{Base: p.Base.Item, Quote: p.Quote.Item, Asset: asset.USDTMarginedFutures}
	for _, tc := range []struct {
		name, symbols string
		keys          []key.PairAsset
	}{
		{name: "a test contract asked for by name", symbols: "tTESTBTCF0%3ATESTUSDTF0", keys: []key.PairAsset{testKey}},
		{
			name: "a test contract asked for by name, after a contract Bitfinex does not list", symbols: "tXYZF0%3ABTCF0%2CtTESTBTCF0%3ATESTUSDTF0",
			keys: []key.PairAsset{{Base: currency.NewCode("XYZF0").Item, Quote: testCoinMarginedPair.Quote.Item, Asset: asset.CoinMarginedFutures}, testKey},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newRequestCheckExchange(t, http.StatusOK, `[["tTESTBTCF0:TESTUSDTF0",1798399868000,null,50267,50212,null,9888937369.391788,null,1798416000000,0.00003463,4039,null,0,null,null,50212,null,null,8603.18833328,null,null,null,0.0005,0.0025]]`, "GET /v2/status/deriv?keys="+tc.symbols+" ")
			got, err := ex.GetOpenInterest(t.Context(), tc.keys...)
			require.NoError(t, err, "GetOpenInterest must not error for a test contract")
			assert.Equal(t, []futures.OpenInterest{{Key: key.NewExchangeAssetPair(ex.Name, asset.USDTMarginedFutures, p), OpenInterest: 8603.18833328}}, got, "GetOpenInterest should return a test contract asked for by name")
		})
	}
	keys := []key.PairAsset{
		{Base: testDerivativePair.Base.Item, Quote: testDerivativePair.Quote.Item, Asset: asset.USDTMarginedFutures},
		{Base: testCoinMarginedPair.Base.Item, Quote: testCoinMarginedPair.Quote.Item, Asset: asset.CoinMarginedFutures},
	}
	t.Run("a spot pair beside a contract", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetOpenInterest(t.Context(), keys[0], spot)
		assert.ErrorIs(t, err, asset.ErrNotSupported, "GetOpenInterest should refuse an asset trading no perpetual contracts beside one that does")
	})
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, requested := range [][]key.PairAsset{keys, nil} {
		t.Run(strconv.Itoa(len(requested))+" keys", func(t *testing.T) {
			got, err := e.GetOpenInterest(t.Context(), requested...)
			require.NoErrorf(t, err, "GetOpenInterest must not error for %d keys", len(requested))
			for i := range got {
				assert.NotContains(t, got[i].Key.Base.Symbol, testListingMarker, "GetOpenInterest should leave out test contracts")
				assert.Equalf(t, derivativeAsset(got[i].Key.Pair().Quote), got[i].Key.Asset, "%s's open interest should be its asset's", got[i].Key.Pair())
			}
			if !mockTests {
				if len(requested) != 0 {
					assert.Len(t, got, len(requested), "GetOpenInterest should return each contract's open interest")
				}
				return
			}
			assert.Equalf(t, []futures.OpenInterest{
				{Key: key.NewExchangeAssetPair(e.Name, asset.USDTMarginedFutures, testDerivativePair), OpenInterest: 9268.71813464},
				{Key: key.NewExchangeAssetPair(e.Name, asset.CoinMarginedFutures, testCoinMarginedPair), OpenInterest: 6061.94360798},
			}, got, "GetOpenInterest should return each contract's open interest for %d keys", len(requested))
		})
	}
}

func TestSetLeverage(t *testing.T) {
	t.Parallel()
	err := e.SetLeverage(t.Context(), asset.USDTMarginedFutures, testDerivativePair, margin.Isolated, 10, order.Buy)
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "SetLeverage should not be supported, as Bitfinex takes leverage with each order")
}

func TestGetLeverage(t *testing.T) {
	t.Parallel()
	_, err := e.GetLeverage(t.Context(), asset.Margin, currency.NewBTCUSD(), margin.Isolated, order.Buy)
	require.ErrorIs(t, err, futures.ErrNotPerpetualFuture, "GetLeverage must refuse an asset trading no perpetual contracts")
	for name, marginType := range map[string]margin.Type{"multi": margin.Multi, "no margin": margin.NoMargin, "spot isolated": margin.SpotIsolated, "unknown": margin.Unknown, "isolated and multi": margin.Isolated | margin.Multi} {
		t.Run("margin type "+name, func(t *testing.T) {
			t.Parallel()
			_, err := e.GetLeverage(t.Context(), asset.USDTMarginedFutures, testDerivativePair, marginType, order.Buy)
			assert.ErrorIs(t, err, margin.ErrMarginTypeUnsupported, "GetLeverage should refuse any margin but isolated, as each derivative position holds its own collateral")
		})
	}
	for _, tc := range []struct {
		name       string
		marginType margin.Type
		side       order.Side
	}{
		{name: "no margin type or side"},
		{name: "isolated margin and a side", marginType: margin.Isolated, side: order.Buy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
			leverage, err := e.GetLeverage(t.Context(), asset.USDTMarginedFutures, testDerivativePair, tc.marginType, tc.side)
			if !mockTests {
				if err != nil {
					require.ErrorIs(t, err, futures.ErrNoPositionsFound, "GetLeverage must error only for want of a position")
				} else {
					assert.Positive(t, leverage, "GetLeverage should return a positive leverage for a position")
				}
				return
			}
			require.NoErrorf(t, err, "GetLeverage must take %s, as a contract has only isolated margin", tc.name)
			assert.Equal(t, 80.0, leverage, "GetLeverage should return the derivative position's leverage")
			_, err = e.GetLeverage(t.Context(), asset.CoinMarginedFutures, testCoinMarginedPair, tc.marginType, tc.side)
			assert.ErrorIs(t, err, futures.ErrNoPositionsFound, "GetLeverage should report a contract without a position")
		})
	}
	t.Run("a leverage that is no whole number", func(t *testing.T) {
		t.Parallel()
		ex := newResponseServerExchange(t, `[["tBTCF0:USTF0","ACTIVE",0.2,80000,0,0,-12.5,-0.0625,79400,1.409288545397275,null,142355653,1792022400000,1792026000000,null,1,null,200,160,null]]`)
		leverage, err := ex.GetLeverage(t.Context(), asset.USDTMarginedFutures, testDerivativePair, margin.Isolated, order.Buy)
		require.NoError(t, err, "GetLeverage must not error")
		assert.Equal(t, 1.409288545397275, leverage, "GetLeverage should return the leverage Bitfinex gives")
	})
}

func TestDerivativePosition(t *testing.T) {
	t.Parallel()
	_, err := e.derivativePosition(t.Context(), asset.Margin, currency.NewBTCUSD())
	require.ErrorIs(t, err, futures.ErrNotPerpetualFuture, "derivativePosition must refuse an asset trading no perpetual contracts")
	_, err = e.derivativePosition(t.Context(), asset.USDTMarginedFutures, testCoinMarginedPair)
	require.ErrorIs(t, err, errPairNotOfAsset, "derivativePosition must refuse a pair the asset does not trade")
	const (
		position = `["tBTCF0:USTF0","ACTIVE",0.2,80000,0,0,-12.5,-0.0625,79400,80,null,142355653,1792022400000,1792026000000,null,1,null,200,160,null]`
		another  = `["tETHF0:USTF0","ACTIVE",-1,3000,0,0,2,0.0667,3300,10,null,142355652,1792022400000,1792026000000,null,1,null,300,15,null]`
	)
	for name, positions := range map[string]string{
		"one position":                  testRecords(position),
		"a position after another one":  testRecords(another, position),
		"a position before another one": testRecords(position, another),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := newResponseServerExchange(t, positions)
			got, err := ex.derivativePosition(t.Context(), asset.USDTMarginedFutures, testDerivativePair)
			require.NoError(t, err, "derivativePosition must not error")
			assert.Equal(t, uint64(142355653), got.ID, "derivativePosition should return the contract's active position")
			_, err = ex.derivativePosition(t.Context(), asset.CoinMarginedFutures, testCoinMarginedPair)
			assert.ErrorIs(t, err, futures.ErrNoPositionsFound, "derivativePosition should report a contract without a position")
		})
	}
	_, err = newResponseServerExchange(t, `["error",10020,"symbol: invalid"]`).derivativePosition(t.Context(), asset.USDTMarginedFutures, testDerivativePair)
	var apiErr *APIError
	assert.ErrorAs(t, err, &apiErr, "derivativePosition should return the error Bitfinex reports")
}

func TestGetFuturesPositionSummary(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	_, err := e.GetFuturesPositionSummary(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFuturesPositionSummary must reject a nil request")
	_, err = e.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Margin, Pair: currency.NewBTCUSD()})
	require.ErrorIs(t, err, futures.ErrNotPerpetualFuture, "GetFuturesPositionSummary must refuse an asset trading no perpetual contracts")
	t.Run("an offline calculation", func(t *testing.T) {
		t.Parallel()
		usdt := futures.PositionSummaryRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair, CalculateOffline: true}
		coin := futures.PositionSummaryRequest{Asset: asset.CoinMarginedFutures, Pair: testCoinMarginedPair, CalculateOffline: true}
		with := func(r futures.PositionSummaryRequest, set func(*futures.PositionSummaryRequest)) futures.PositionSummaryRequest {
			set(&r)
			return r
		}
		opening := func(r *futures.PositionSummaryRequest) {
			r.Direction, r.CurrentPrice, r.OpeningPrice, r.OpeningSize = order.Long, decimal.NewFromInt(75000), decimal.NewFromInt(70000), decimal.NewFromInt(2)
		}
		// Each value an offline calculation takes, set alone; together they leave a long direction
		values := []struct {
			name string
			set  func(*futures.PositionSummaryRequest)
		}{
			{name: "a buy's direction", set: func(r *futures.PositionSummaryRequest) { r.Direction = order.Buy }},
			{name: "a bid's direction", set: func(r *futures.PositionSummaryRequest) { r.Direction = order.Bid }},
			{name: "a sell's direction", set: func(r *futures.PositionSummaryRequest) { r.Direction = order.Sell }},
			{name: "an ask's direction", set: func(r *futures.PositionSummaryRequest) { r.Direction = order.Ask }},
			{name: "a short's direction", set: func(r *futures.PositionSummaryRequest) { r.Direction = order.Short }},
			{name: "a long's direction", set: func(r *futures.PositionSummaryRequest) { r.Direction = order.Long }},
			{name: "free collateral", set: func(r *futures.PositionSummaryRequest) { r.FreeCollateral = decimal.NewFromInt(1000) }},
			{name: "total collateral", set: func(r *futures.PositionSummaryRequest) { r.TotalCollateral = decimal.NewFromInt(2500) }},
			{name: "a current price", set: func(r *futures.PositionSummaryRequest) { r.CurrentPrice = decimal.NewFromInt(75000) }},
			{name: "a current size", set: func(r *futures.PositionSummaryRequest) { r.CurrentSize = decimal.NewFromInt(2) }},
			{name: "the collateral used", set: func(r *futures.PositionSummaryRequest) { r.CollateralUsed = decimal.NewFromInt(1500) }},
			{name: "a notional price", set: func(r *futures.PositionSummaryRequest) { r.NotionalPrice = decimal.NewFromInt(150000) }},
			{name: "the account's maximum leverage", set: func(r *futures.PositionSummaryRequest) { r.MaxLeverageForAccount = decimal.NewFromInt(100) }},
			{name: "the open positions' total notional", set: func(r *futures.PositionSummaryRequest) { r.TotalOpenPositionNotional = decimal.NewFromInt(150000) }},
			{name: "a position to estimate", set: func(r *futures.PositionSummaryRequest) { r.EstimatePosition = true }},
			{name: "an opening price", set: func(r *futures.PositionSummaryRequest) { r.OpeningPrice = decimal.NewFromInt(70000) }},
			{name: "an opening size", set: func(r *futures.PositionSummaryRequest) { r.OpeningSize = decimal.NewFromInt(2) }},
			{name: "a leverage", set: func(r *futures.PositionSummaryRequest) { r.Leverage = decimal.NewFromInt(10) }},
			{name: "the account's total value", set: func(r *futures.PositionSummaryRequest) { r.TotalAccountValue = decimal.NewFromInt(3000) }},
		}
		every := func(r *futures.PositionSummaryRequest) {
			for _, v := range values {
				v.set(r)
			}
		}
		type summaryCase struct {
			name string
			r    futures.PositionSummaryRequest
		}
		cases := make([]summaryCase, 0, 6+len(values))
		cases = append(cases,
			summaryCase{name: "a USDT margined position's", r: with(usdt, opening)},
			summaryCase{name: "a coin margined position's", r: with(coin, func(r *futures.PositionSummaryRequest) {
				r.Direction, r.CurrentPrice, r.OpeningPrice, r.OpeningSize = order.Short, decimal.MustFromFloat(0.03), decimal.MustFromFloat(0.031), decimal.NewFromInt(3)
			})},
			summaryCase{name: "a USDT margined position's, given nothing but the flag", r: usdt},
			summaryCase{name: "a coin margined position's, given nothing but the flag", r: coin},
			summaryCase{name: "a USDT margined position's, given every offline value", r: with(usdt, every)},
			summaryCase{name: "a coin margined position's, given every offline value", r: with(coin, every)},
		)
		for _, v := range values {
			cases = append(cases, summaryCase{name: "a position's, given only " + v.name, r: with(usdt, v.set)})
		}
		for _, connected := range []bool{false, true} {
			t.Run("websocket connected "+strconv.FormatBool(connected), func(t *testing.T) {
				t.Parallel()
				if connected && !mockTests {
					t.Skip("the websocket would reach Bitfinex")
				}
				ex := newRefusingTestExchange(t)
				var venue *websocketVenue
				if connected {
					venue = connectLoggedInTestExchange(t, ex)
				}
				// Connected, the cases share the websocket, and the check after them reads every input it received
				for _, tc := range cases {
					t.Run(tc.name, func(t *testing.T) {
						if !connected {
							t.Parallel()
						}
						summary, err := ex.GetFuturesPositionSummary(t.Context(), &tc.r)
						assert.ErrorIsf(t, err, common.ErrCannotCalculateOffline, "GetFuturesPositionSummary should refuse to calculate %s offline rather than return the account's position", tc.name)
						assert.Nilf(t, summary, "GetFuturesPositionSummary should return no summary when it refuses to calculate %s offline", tc.name)
					})
				}
				if connected {
					assertNoWebsocketInputs(t, venue, "GetFuturesPositionSummary")
				}
			})
		}

		bare := futures.PositionSummaryRequest{Asset: usdt.Asset, Pair: usdt.Pair}
		// Each online request is compared with a bare one's summary of the same account, which holds a position, the same
		// position with its profit, liquidation price, leverage and collateral null, or none
		holdings := []struct {
			name, positions string
			held            bool
			read            *futures.PositionSummary
		}{
			{name: "a position", held: true, positions: `[["tBTCF0:USTF0","ACTIVE",0.2,80000,0,0,-12.5,null,79400,80,null,123,1792022400000,1792022400000,null,0,null,200,null,null]]`},
			{name: "a position with null fields", held: true, positions: `[["tBTCF0:USTF0","ACTIVE",0.2,80000,0,0,null,null,null,null,null,123,1792022400000,1792022400000,null,0,null,null,null,null]]`},
			{name: "no position", positions: `[]`},
		}
		online := make([]*Exchange, len(holdings))
		for i := range holdings {
			online[i] = newPathResponseServerExchange(t, map[string]string{"/v2/auth/r/positions": holdings[i].positions})
			read, err := online[i].GetFuturesPositionSummary(t.Context(), &bare)
			if !holdings[i].held {
				require.ErrorIs(t, err, futures.ErrNoPositionsFound, "GetFuturesPositionSummary must find no position on an account without one")
				continue
			}
			require.NoErrorf(t, err, "GetFuturesPositionSummary must not error for an online request on an account with %s", holdings[i].name)
			require.NotNilf(t, read, "GetFuturesPositionSummary must return the position for an online request on an account with %s", holdings[i].name)
			require.Equalf(t, decimal.MustFromFloat(0.2), read.CurrentSize, "GetFuturesPositionSummary must return the server's position size on an account with %s", holdings[i].name)
			holdings[i].read = read
		}
		carried := make([]summaryCase, 0, 2+len(values))
		carried = append(carried, summaryCase{name: "the opening values", r: with(usdt, opening)}, summaryCase{name: "every offline value", r: with(usdt, every)})
		for _, v := range values {
			carried = append(carried, summaryCase{name: v.name, r: with(usdt, v.set)})
		}
		for i, holding := range holdings {
			for _, tc := range carried {
				t.Run("an online request carrying "+tc.name+" on an account with "+holding.name, func(t *testing.T) {
					t.Parallel()
					r := tc.r
					r.CalculateOffline = false
					summary, err := online[i].GetFuturesPositionSummary(t.Context(), &r)
					if !holding.held {
						assert.ErrorIsf(t, err, futures.ErrNoPositionsFound, "GetFuturesPositionSummary should find no position for an online request carrying %s, as for a bare one", tc.name)
						assert.Nilf(t, summary, "GetFuturesPositionSummary should return no summary for an online request carrying %s on an account without a position", tc.name)
						return
					}
					require.NoErrorf(t, err, "GetFuturesPositionSummary must not error for an online request carrying %s on an account with %s", tc.name, holding.name)
					assert.Equalf(t, holding.read, summary, "GetFuturesPositionSummary should return what a bare online request does on an account with %s, whatever offline values it carries, such as %s", holding.name, tc.name)
				})
			}
		}
	})
	t.Run("a coin margined position", func(t *testing.T) {
		t.Parallel()
		ex := newResponseServerExchange(t, `[["tETHF0:BTCF0","ACTIVE",2,0.03,0,0,-0.0002,null,0.02955,50,null,123,1792022400123,1792026000456,null,1,null,0.0012,null,null]]`)
		summary, err := ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.CoinMarginedFutures, Pair: testCoinMarginedSymbolPair})
		require.NoError(t, err, "GetFuturesPositionSummary must not error for a coin margined position")
		assert.Equal(t, &futures.PositionSummary{
			Pair: testCoinMarginedSymbolPair, Asset: asset.CoinMarginedFutures, MarginType: margin.Isolated, Currency: currency.NewCode("BTCF0"),
			StartDate: time.UnixMilli(1792022400123), IsolatedMargin: decimal.MustFromFloat(0.0012), CollateralUsed: decimal.MustFromFloat(0.0012), Leverage: decimal.MustFromFloat(50),
			EstimatedLiquidationPrice: decimal.MustFromFloat(0.02955), CurrentSize: decimal.MustFromFloat(2), ContractSettlementType: futures.Linear,
			AverageOpenPrice: decimal.MustFromFloat(0.03), UnrealisedPNL: decimal.MustFromFloat(-0.0002),
		}, summary, "GetFuturesPositionSummary should give a coin margined position under its own asset, its collateral in the currency that margins it")
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	summary, err := e.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair})
	if !mockTests {
		if err != nil {
			require.ErrorIs(t, err, futures.ErrNoPositionsFound, "GetFuturesPositionSummary must error only for want of a position")
		}
		return
	}
	require.NoError(t, err, "GetFuturesPositionSummary must not error")
	assert.Equal(t, &futures.PositionSummary{
		Pair: testDerivativePair, Asset: asset.USDTMarginedFutures, MarginType: margin.Isolated, Currency: testDerivativePair.Quote.Upper(),
		StartDate: time.UnixMilli(1792022400000), IsolatedMargin: decimal.MustFromFloat(200), CollateralUsed: decimal.MustFromFloat(200), Leverage: decimal.MustFromFloat(80),
		EstimatedLiquidationPrice: decimal.MustFromFloat(79400), CurrentSize: decimal.MustFromFloat(0.2), ContractSettlementType: futures.Linear,
		AverageOpenPrice: decimal.MustFromFloat(80000), UnrealisedPNL: decimal.MustFromFloat(-12.5),
	}, summary, "GetFuturesPositionSummary should summarise the derivative position")
	t.Run("a pair in lower case", func(t *testing.T) {
		t.Parallel()
		lower, err := e.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair.Lower()})
		require.NoError(t, err, "GetFuturesPositionSummary must not error for a pair in lower case")
		exp := *summary
		exp.Pair = testDerivativePair.Lower()
		assert.Equal(t, &exp, lower, "GetFuturesPositionSummary should summarise the same position, its currency in upper case, however its pair is written")
	})
	t.Run("a short position", func(t *testing.T) {
		t.Parallel()
		ex := newResponseServerExchange(t, `[["tBTCF0:USTF0","ACTIVE",-0.2,80000,0,0,12.5,null,80600,80,null,123,1792022400000,1792022400000,null,0,null,200,null,null]]`)
		short, err := ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair})
		require.NoError(t, err, "GetFuturesPositionSummary must not error for a short position")
		exp := *summary
		exp.CurrentSize, exp.UnrealisedPNL, exp.EstimatedLiquidationPrice = decimal.MustFromFloat(-0.2), decimal.MustFromFloat(12.5), decimal.MustFromFloat(80600)
		assert.Equal(t, &exp, short, "GetFuturesPositionSummary should give a short position's size below zero, as Bitfinex does")
	})
	_, err = e.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.CoinMarginedFutures, Pair: testCoinMarginedPair})
	assert.ErrorIs(t, err, futures.ErrNoPositionsFound, "GetFuturesPositionSummary should report a contract without a position")
}

func TestGetFuturesPositionOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesPositionOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFuturesPositionOrders must reject a nil request")
	now := time.Now().Truncate(time.Millisecond)
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name string
		r    futures.PositionsRequest
		err  error
	}{
		{name: "margin", r: futures.PositionsRequest{Asset: asset.Margin, Pairs: currency.Pairs{currency.NewBTCUSD()}, StartDate: now.Add(-time.Hour), EndDate: now}, err: futures.ErrNotPerpetualFuture},
		{name: "no pairs", r: futures.PositionsRequest{Asset: asset.USDTMarginedFutures, StartDate: now.Add(-time.Hour), EndDate: now}, err: currency.ErrCurrencyPairsEmpty},
		{name: "start after end", r: futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testDerivativePair}, StartDate: now, EndDate: now.Add(-time.Hour)}, err: common.ErrStartAfterEnd},
		{name: "no start", r: futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testDerivativePair}, EndDate: now, RespectOrderHistoryLimits: true}, err: common.ErrDateUnset},
		{name: "no end", r: futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testDerivativePair}, StartDate: now.Add(-time.Hour), RespectOrderHistoryLimits: true}, err: common.ErrDateUnset},
		{name: "start equal to end", r: futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testDerivativePair}, StartDate: now, EndDate: now, RespectOrderHistoryLimits: true}, err: common.ErrStartEqualsEnd},
		{name: "too long a window", r: futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testDerivativePair}, StartDate: now.AddDate(0, 0, -20), EndDate: now}, err: futures.ErrOrderHistoryTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.GetFuturesPositionOrders(t.Context(), &tc.r)
			assert.ErrorIsf(t, err, tc.err, "GetFuturesPositionOrders should refuse %+v", tc.r)
		})
	}
	orderArray := func(id uint64, created time.Time, status string) string {
		remaining, average := "0.1", "0"
		if strings.HasPrefix(status, "EXECUTED") {
			remaining, average = "0", "80000"
		}
		return `[` + strconv.FormatUint(id, 10) + `,null,null,"tBTCF0:USTF0",` + strconv.FormatInt(created.UnixMilli(), 10) + `,` + strconv.FormatInt(created.UnixMilli(), 10) +
			`,` + remaining + `,0.1,"LIMIT",null,null,null,0,"` + status + `",null,null,80000,` + average + `,0,0,null,null,null,0,0,null,null,null,"API>BFX",null,null,{"$F33":10}]`
	}
	var historyBodies []map[string]any
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body string
		switch r.URL.Path {
		case "/v2/auth/r/orders/tBTCF0:USTF0/hist":
			var req map[string]any
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req), "Decoding the order history request should not error")
			historyBodies = append(historyBodies, req)
			body = `[` + orderArray(2, now.Add(-30*time.Minute), "EXECUTED @ 80000.0(0.1)") + `]`
		case "/v2/auth/r/orders/tBTCF0:USTF0":
			body = `[` + orderArray(3, now.Add(-10*time.Minute), "ACTIVE") + `,` + orderArray(4, now.AddDate(0, 0, -15), "ACTIVE") + `]`
		default:
			assert.Failf(t, "the test server should receive only the requests expected", "%s %s", r.Method, r.URL.Path)
		}
		_, err := w.Write([]byte(body))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	got, err := ex.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testDerivativePair}, StartDate: now.Add(-time.Hour), EndDate: now})
	require.NoError(t, err, "GetFuturesPositionOrders must not error")
	require.Len(t, got, 1, "GetFuturesPositionOrders must return the pair's orders")
	assert.Equal(t, testDerivativePair, got[0].Pair, "GetFuturesPositionOrders should return the pair's orders")
	assert.Equal(t, futures.Linear, got[0].ContractSettlementType, "Bitfinex's derivatives should settle linearly")
	for i := range got[0].Orders {
		assert.Equal(t, asset.USDTMarginedFutures, got[0].Orders[i].AssetType, "each order should be the derivative's")
	}
	assert.Equal(t, []string{"3", "2"}, orderIDs(got[0].Orders), "GetFuturesPositionOrders should return the window's open and closed orders")
	require.Len(t, historyBodies, 1, "GetFuturesPositionOrders must read one page of the order history")
	assert.Equal(t, map[string]any{"start": float64(now.Add(-time.Hour).UnixMilli()), "end": float64(now.UnixMilli()), "limit": float64(ordersHistoryPageLimit)}, historyBodies[0], "the order history should be read for the window")

	historyBodies = nil
	earliest := time.Now().Add(-14 * 24 * time.Hour).UnixMilli()
	clamped := &futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testDerivativePair}, StartDate: now.AddDate(0, 0, -20), EndDate: now, RespectOrderHistoryLimits: true}
	asked := *clamped
	asked.Pairs = slices.Clone(clamped.Pairs)
	got, err = ex.GetFuturesPositionOrders(t.Context(), clamped)
	latest := time.Now().Add(-14 * 24 * time.Hour).UnixMilli()
	require.NoError(t, err, "GetFuturesPositionOrders must not error for a window starting before the order history")
	assert.Equal(t, asked, *clamped, "GetFuturesPositionOrders should leave the request as it was asked, its start included")
	require.Len(t, got, 1, "GetFuturesPositionOrders must return the pair's orders for a window starting before the order history")
	assert.Equal(t, []string{"3", "2"}, orderIDs(got[0].Orders), "GetFuturesPositionOrders should leave out an open order placed before the order history's reach")
	require.Len(t, historyBodies, 1, "GetFuturesPositionOrders must read the order history")
	historyStart, ok := historyBodies[0]["start"].(float64)
	require.True(t, ok, "the order history request must have a start")
	assert.GreaterOrEqual(t, historyStart, float64(earliest), "a window starting before the order history should start as far back as it reaches")
	assert.LessOrEqual(t, historyStart, float64(latest), "a window starting before the order history should start as far back as it reaches")

	t.Run("a window starting before the order history and ending four days ago", func(t *testing.T) {
		t.Parallel()
		historyBodies = nil
		ended := now.AddDate(0, 0, -4)
		got, err := ex.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testDerivativePair}, StartDate: now.AddDate(0, 0, -20), EndDate: ended, RespectOrderHistoryLimits: true})
		require.NoError(t, err, "GetFuturesPositionOrders must not error for a window starting before the order history and ending four days ago")
		require.Len(t, got, 1, "GetFuturesPositionOrders must return the pair's orders for a window ending four days ago")
		assert.Empty(t, got[0].Orders, "GetFuturesPositionOrders should leave out the orders placed after the window's end and before the order history's reach")
		require.Len(t, historyBodies, 1, "GetFuturesPositionOrders must read the order history for a window ending four days ago")
		assert.Equal(t, float64(ended.UnixMilli()), historyBodies[0]["end"], "the order history should be read to the window's end")
	})

	t.Run("a window ending in a day", func(t *testing.T) {
		t.Parallel()
		var openWindows, windows [][2]int64
		end := now.Add(24 * time.Hour)
		// The newer order was created a minute after the end, and is of a type GCT cannot read, which should not matter
		late, closed := end.Add(time.Minute), now.Add(-30*time.Minute)
		rows := []string{strings.Replace(orderArray(3, late, "EXECUTED @ 80000.0(0.1)"), "LIMIT", "UNKNOWN", 1), orderArray(2, closed, "EXECUTED @ 80000.0(0.1)")}
		got, err := newTestServerExchange(t, historyHandler(t, map[string]historyFixture{
			"/v2/auth/r/orders/tBTCF0:USTF0": {windows: &openWindows},
			"/v2/auth/r/orders/tBTCF0:USTF0/hist": {
				times: []int64{late.UnixMilli(), closed.UnixMilli()}, windows: &windows,
				row: func(i int) string { return rows[i] },
			},
		})).GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testDerivativePair}, StartDate: now.Add(-time.Hour), EndDate: end})
		require.NoError(t, err, "GetFuturesPositionOrders must not error for a window ending in a day")
		require.Len(t, got, 1, "GetFuturesPositionOrders must return the pair's orders for a window ending in a day")
		assert.Equal(t, []string{"2"}, orderIDs(got[0].Orders), "GetFuturesPositionOrders should return the order created before the end alone")
		assert.Equal(t, [][2]int64{{now.Add(-time.Hour).UnixMilli(), 0}}, windows, "GetFuturesPositionOrders should read the order history without an end still to come")
	})

	for name, tc := range map[string]struct {
		a     asset.Item
		pairs currency.Pairs
		ended time.Duration
	}{
		"a window ending before the order history's reach":                        {a: asset.USDTMarginedFutures, pairs: currency.Pairs{testDerivativePair}, ended: 20 * 24 * time.Hour},
		"a coin margined contract's window ending where the order history begins": {a: asset.CoinMarginedFutures, pairs: currency.Pairs{testCoinMarginedPair}, ended: 14 * 24 * time.Hour},
		"three contracts' window ending before the order history's reach":         {a: asset.USDTMarginedFutures, pairs: currency.Pairs{currency.NewPairWithDelimiter("BTCF0", "USTF0", "-"), currency.NewPairWithDelimiter("ETHF0", "USTF0", "-"), currency.NewPairWithDelimiter("SOLF0", "USTF0", "-")}, ended: 20 * 24 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// The bubble's clock stands still, so the order history begins at the same instant for the test and the call
			synctest.Test(t, func(t *testing.T) {
				end := time.Now().Add(-tc.ended)
				asked := futures.PositionsRequest{Asset: tc.a, Pairs: tc.pairs, StartDate: end.AddDate(0, 0, -10), EndDate: end, RespectOrderHistoryLimits: true}
				r := asked
				r.Pairs = slices.Clone(tc.pairs)
				got, err := newRefusingTestExchange(t).GetFuturesPositionOrders(t.Context(), &r)
				require.NoError(t, err, "GetFuturesPositionOrders must not error for a window before the order history when the request respects its limits")
				assert.Equal(t, asked, r, "GetFuturesPositionOrders should leave the request as it was asked")
				exp := make([]futures.PositionResponse, len(tc.pairs))
				for i, p := range tc.pairs {
					exp[i] = futures.PositionResponse{Pair: p, Asset: tc.a, ContractSettlementType: futures.Linear}
				}
				assert.Equal(t, exp, got, "GetFuturesPositionOrders should return each pair without orders for a window before the order history")
			})
		})
	}

	t.Run("a request refused before any order is read", func(t *testing.T) {
		t.Parallel()
		unsent := newRefusingTestExchange(t)
		ethPair := currency.NewPair(currency.NewCode("ETHF0"), currency.NewCode("USTF0"))
		for _, tc := range []struct {
			name string
			r    futures.PositionsRequest
			err  error
		}{
			{name: "a window ending before the order history's reach, without respecting its limits", r: futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testDerivativePair}, StartDate: now.AddDate(0, 0, -30), EndDate: now.AddDate(0, 0, -20)}, err: futures.ErrOrderHistoryTooLarge},
			{name: "a reversed window before the order history's reach", r: futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testDerivativePair}, StartDate: now.AddDate(0, 0, -20), EndDate: now.AddDate(0, 0, -30), RespectOrderHistoryLimits: true}, err: common.ErrStartAfterEnd},
			{name: "an empty pair", r: futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{currency.EMPTYPAIR}, StartDate: now.Add(-time.Hour), EndDate: now}, err: currency.ErrCurrencyPairEmpty},
			{name: "an empty pair and a window ending before the order history's reach", r: futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{currency.EMPTYPAIR}, StartDate: now.AddDate(0, 0, -30), EndDate: now.AddDate(0, 0, -20), RespectOrderHistoryLimits: true}, err: currency.ErrCurrencyPairEmpty},
			{name: "a spot pair and a window ending before the order history's reach", r: futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{currency.NewBTCUSD()}, StartDate: now.AddDate(0, 0, -30), EndDate: now.AddDate(0, 0, -20), RespectOrderHistoryLimits: true}, err: errPairNotOfAsset},
			{name: "an empty pair after a contract", r: futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testDerivativePair, currency.EMPTYPAIR}, StartDate: now.Add(-time.Hour), EndDate: now}, err: currency.ErrCurrencyPairEmpty},
			{name: "a spot pair after a contract", r: futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testDerivativePair, ethPair, currency.NewBTCUSD()}, StartDate: now.Add(-time.Hour), EndDate: now}, err: errPairNotOfAsset},
			{name: "an empty pair before a contract", r: futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{currency.EMPTYPAIR, testDerivativePair}, StartDate: now.Add(-time.Hour), EndDate: now}, err: currency.ErrCurrencyPairEmpty},
			{name: "an empty pair between contracts", r: futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testDerivativePair, currency.EMPTYPAIR, ethPair}, StartDate: now.Add(-time.Hour), EndDate: now}, err: currency.ErrCurrencyPairEmpty},
			{name: "a coin margined contract after a USDT margined one", r: futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testDerivativePair, testCoinMarginedPair}, StartDate: now.Add(-time.Hour), EndDate: now}, err: errPairNotOfAsset},
			{name: "an empty pair after a coin margined contract", r: futures.PositionsRequest{Asset: asset.CoinMarginedFutures, Pairs: currency.Pairs{testCoinMarginedPair, currency.EMPTYPAIR}, StartDate: now.Add(-time.Hour), EndDate: now}, err: currency.ErrCurrencyPairEmpty},
			{name: "an empty pair before a spot pair", r: futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{currency.EMPTYPAIR, currency.NewBTCUSD()}, StartDate: now.Add(-time.Hour), EndDate: now}, err: currency.ErrCurrencyPairEmpty},
			{name: "a spot pair before an empty pair", r: futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{currency.NewBTCUSD(), currency.EMPTYPAIR}, StartDate: now.Add(-time.Hour), EndDate: now}, err: errPairNotOfAsset},
			{name: "a pair whose base is no contract's", r: futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testDerivativePair, currency.NewPair(currency.BTC, currency.NewCode("USTF0"))}, StartDate: now.Add(-time.Hour), EndDate: now}, err: errPairNotOfAsset},
			{name: "a USDT margined contract after a coin margined one", r: futures.PositionsRequest{Asset: asset.CoinMarginedFutures, Pairs: currency.Pairs{testCoinMarginedPair, testDerivativePair}, StartDate: now.Add(-time.Hour), EndDate: now}, err: errPairNotOfAsset},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				_, err := unsent.GetFuturesPositionOrders(t.Context(), &tc.r)
				assert.ErrorIsf(t, err, tc.err, "GetFuturesPositionOrders should refuse %+v", tc.r)
			})
		}
	})

	for _, tc := range []struct {
		name   string
		a      asset.Item
		p      currency.Pair
		symbol string
	}{
		{name: "a paper trading contract", a: asset.USDTMarginedFutures, p: currency.NewPair(currency.NewCode("TESTBTCF0"), currency.NewCode("TESTUSDTF0")), symbol: "tTESTBTCF0:TESTUSDTF0"},
		{name: "a coin margined contract", a: asset.CoinMarginedFutures, p: testCoinMarginedPair, symbol: "tETHF0:BTCF0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var paths []string
			ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				paths = append(paths, r.URL.Path)
				mu.Unlock()
				_, err := w.Write([]byte(`[]`))
				assert.NoError(t, err, "Writing the response should not error")
			}))
			got, err := ex.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: tc.a, Pairs: currency.Pairs{tc.p}, StartDate: now.Add(-time.Hour), EndDate: now})
			require.NoErrorf(t, err, "GetFuturesPositionOrders must take %s", tc.name)
			require.Lenf(t, got, 1, "GetFuturesPositionOrders must return %s's orders", tc.name)
			assert.Equalf(t, tc.p, got[0].Pair, "GetFuturesPositionOrders should return %s's orders", tc.name)
			assert.Equalf(t, tc.a, got[0].Asset, "GetFuturesPositionOrders should report %s as of its asset", tc.name)
			mu.Lock()
			defer mu.Unlock()
			assert.Equalf(t, []string{"/v2/auth/r/orders/" + tc.symbol, "/v2/auth/r/orders/" + tc.symbol + "/hist"}, paths, "GetFuturesPositionOrders should read %s's open orders, then its order history", tc.name)
		})
	}

	req := &futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testDerivativePair}, StartDate: now.Add(-time.Hour), EndDate: now}
	const refusal = `["error",10100,"apikey: invalid"]`
	both := *req
	both.Pairs = currency.Pairs{testDerivativePair, currency.NewPair(currency.NewCode("ETHF0"), currency.NewCode("USTF0"))}
	openOrders := `[` + orderArray(3, now.Add(-10*time.Minute), "ACTIVE") + `]`
	for _, tc := range []struct {
		name    string
		req     *futures.PositionsRequest
		replies map[string]string
	}{
		{name: "the order history refused", req: req, replies: map[string]string{"/v2/auth/r/orders/tBTCF0:USTF0": openOrders, "/v2/auth/r/orders/tBTCF0:USTF0/hist": refusal}},
		{name: "the open orders refused", req: req, replies: map[string]string{"/v2/auth/r/orders/tBTCF0:USTF0": refusal}},
		{name: "a second contract's open orders refused", req: &both, replies: map[string]string{"/v2/auth/r/orders/tETHF0:USTF0": refusal}},
		{name: "a second contract's order history refused", req: &both, replies: map[string]string{"/v2/auth/r/orders/tETHF0:USTF0/hist": refusal}},
		{name: "a second contract's order history refused, the first having an order", req: &both, replies: map[string]string{"/v2/auth/r/orders/tBTCF0:USTF0": openOrders, "/v2/auth/r/orders/tETHF0:USTF0/hist": refusal}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := newPathResponseServerExchange(t, tc.replies).GetFuturesPositionOrders(t.Context(), tc.req)
			var apiErr *APIError
			require.ErrorAs(t, err, &apiErr, "GetFuturesPositionOrders must return the refusal")
			assert.Equal(t, &APIError{Code: 10100, Message: "apikey: invalid"}, apiErr, "GetFuturesPositionOrders should return the refusal as Bitfinex reports it")
			assert.Nil(t, got, "GetFuturesPositionOrders should return no orders without every contract's")
		})
	}

	record := func(symbol string, id, cid uint64, created, updated time.Time, remaining float64, status string) string {
		// Bitfinex averages the prices an order has filled at, so one nothing has filled has no average
		average := "0"
		if remaining < 0.1 {
			average = "80000"
		}
		return `[` + strconv.FormatUint(id, 10) + `,null,` + strconv.FormatUint(cid, 10) + `,"` + symbol + `",` + strconv.FormatInt(created.UnixMilli(), 10) + `,` +
			strconv.FormatInt(updated.UnixMilli(), 10) + `,` + strconv.FormatFloat(remaining, 'f', -1, 64) +
			`,0.1,"LIMIT",null,null,null,0,"` + status + `",null,null,80000,` + average + `,0,0,null,null,null,0,0,null,null,null,"API>BFX",null,null,{"$F33":10}]`
	}
	listed := func(orders []order.Detail) []string {
		l := make([]string, len(orders))
		for i := range orders {
			l[i] = orders[i].OrderID + " " + orders[i].Status.String() + " " + strconv.FormatFloat(orders[i].RemainingAmount, 'f', -1, 64)
		}
		return l
	}

	t.Run("the only order closing between the two reads", func(t *testing.T) {
		t.Parallel()
		placed := now.Add(-time.Minute)
		got, err := newPathResponseServerExchange(t, map[string]string{
			"/v2/auth/r/orders/tBTCF0:USTF0":      `[` + orderArray(105, placed, "ACTIVE") + `]`,
			"/v2/auth/r/orders/tBTCF0:USTF0/hist": `[` + orderArray(105, placed, "EXECUTED @ 80000.0(0.1)") + `]`,
		}).GetFuturesPositionOrders(t.Context(), req)
		require.NoError(t, err, "GetFuturesPositionOrders must not error for an order closing between the two reads")
		require.Len(t, got, 1, "GetFuturesPositionOrders must return the pair's orders")
		assert.Equal(t, []string{"105 " + order.Filled.String() + " 0"}, listed(got[0].Orders), "GetFuturesPositionOrders should return the order once, as the history has it")
	})

	t.Run("an order closing between the two reads", func(t *testing.T) {
		t.Parallel()
		// The replies list orders newest first, numbered in the order they were placed. Order 105 is partly filled for the
		// first request and closed for every later one, whichever list each reads, and orders 104, 103 and 99 close
		// alongside it: 104 fills, 103 is refused for want of balance in the millisecond of its last update, and 99, last
		// updated on an earlier day, is cancelled; order 106 was placed in the same millisecond as order 105 and order 102
		// earlier, and both stay open, as does order 108, placed as the window ends and partly filled since; order 107
		// filled before either read, order 110 is open but newer than the window, and order 101 closed on an earlier day,
		// under the client order ID order 106 has since reused, as Bitfinex's are unique within a day
		const symbol = "tBTCF0:USTF0"
		end, placed, before := now.Add(-5*time.Minute), now.Add(-20*time.Minute), now.Add(-30*time.Hour)
		refused, longAgo := now.Add(-time.Minute), now.Add(-40*time.Hour)
		open := func(closed bool) string {
			latest := record(symbol, 110, 1010, now.Add(-2*time.Minute), now.Add(-2*time.Minute), 0.1, "ACTIVE") + `,` +
				record(symbol, 108, 880, end, now.Add(-time.Minute), 0.05, "PARTIALLY FILLED @ 80000.0(0.05)")
			opened := record(symbol, 106, 777, placed, placed, 0.1, "ACTIVE")
			older := record(symbol, 102, 808, now.Add(-50*time.Minute), now.Add(-50*time.Minute), 0.1, "ACTIVE")
			if closed {
				return `[` + latest + `,` + opened + `,` + older + `]`
			}
			return `[` + latest + `,` + opened + `,` + record(symbol, 105, 505, placed, placed.Add(time.Minute), 0.05, "PARTIALLY FILLED @ 80000.0(0.05)") + `,` +
				record(symbol, 104, 909, now.Add(-25*time.Minute), now.Add(-25*time.Minute), 0.1, "ACTIVE") + `,` +
				record(symbol, 103, 303, now.Add(-40*time.Minute), refused, 0.1, "ACTIVE") + `,` + older + `,` +
				record(symbol, 99, 990, longAgo, longAgo, 0.1, "ACTIVE") + `]`
		}
		for _, tc := range []struct {
			name      string
			closed    string
			remaining float64
			status    order.Status
		}{
			{name: "filled", closed: "EXECUTED @ 80000.0(0.1)", status: order.Filled},
			{name: "cancelled", closed: "CANCELED was: PARTIALLY FILLED @ 80000.0(0.05)", remaining: 0.05, status: order.PartiallyFilledCancelled},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var mu sync.Mutex
				var requests int
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					defer mu.Unlock()
					requests++
					closed := requests > 1
					var body string
					switch r.URL.Path {
					case "/v2/auth/r/orders/" + symbol + "/hist":
						filledBefore := record(symbol, 107, 707, now.Add(-10*time.Minute), now.Add(-9*time.Minute), 0, "EXECUTED @ 80000.0(0.1)")
						earlierDay := record(symbol, 101, 777, before, before.Add(time.Minute), 0, "EXECUTED @ 80000.0(0.1)")
						body = `[` + filledBefore + `,` + earlierDay + `]`
						if closed {
							body = `[` + filledBefore + `,` + record(symbol, 105, 505, placed, now.Add(-time.Minute), tc.remaining, tc.closed) + `,` +
								record(symbol, 104, 909, now.Add(-25*time.Minute), now.Add(-time.Minute), 0, "EXECUTED @ 80000.0(0.1)") + `,` +
								record(symbol, 103, 303, now.Add(-40*time.Minute), refused, 0.1, "INSUFFICIENT BALANCE (U1)") + `,` + earlierDay + `,` +
								record(symbol, 99, 990, longAgo, now.Add(-time.Minute), 0.1, "CANCELED") + `]`
						}
					case "/v2/auth/r/orders/" + symbol:
						body = open(closed)
					default:
						assert.Failf(t, "the test server should receive only the requests expected", "%s %s", r.Method, r.URL.Path)
					}
					_, err := w.Write([]byte(body))
					assert.NoError(t, err, "Writing the response should not error")
				}))
				got, err := ex.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testDerivativePair}, StartDate: now.Add(-48 * time.Hour), EndDate: end})
				require.NoError(t, err, "GetFuturesPositionOrders must not error for an order closing between its reads")
				require.Len(t, got, 1, "GetFuturesPositionOrders must return the pair's orders")
				assert.Equal(t, []string{
					"108 " + order.PartiallyFilled.String() + " 0.05",
					"106 " + order.Active.String() + " 0.1",
					"102 " + order.Active.String() + " 0.1",
					"107 " + order.Filled.String() + " 0",
					"105 " + tc.status.String() + " " + strconv.FormatFloat(tc.remaining, 'f', -1, 64),
					"104 " + order.Filled.String() + " 0",
					"103 " + order.InsufficientBalance.String() + " 0.1",
					"101 " + order.Filled.String() + " 0",
					"99 " + order.Cancelled.String() + " 0.1",
				}, listed(got[0].Orders), "GetFuturesPositionOrders should list the open orders, then the closed ones, each once, and an order closing between its reads as it closed")
			})
		}
	})

	t.Run("the orders of three contracts", func(t *testing.T) {
		t.Parallel()
		// The second contract's history in the window is empty, and the third has no open orders
		ethPair := currency.NewPair(currency.NewCode("ETHF0"), currency.NewCode("USTF0"))
		solPair := currency.NewPair(currency.NewCode("SOLF0"), currency.NewCode("USTF0"))
		placed := now.Add(-10 * time.Minute)
		bodies := map[string]string{
			"/v2/auth/r/orders/tBTCF0:USTF0":      `[` + record("tBTCF0:USTF0", 202, 2, placed, placed, 0.1, "ACTIVE") + `]`,
			"/v2/auth/r/orders/tBTCF0:USTF0/hist": `[` + record("tBTCF0:USTF0", 201, 1, placed, placed.Add(time.Minute), 0, "EXECUTED @ 80000.0(0.1)") + `]`,
			"/v2/auth/r/orders/tETHF0:USTF0":      `[` + record("tETHF0:USTF0", 302, 4, placed, placed, 0.1, "ACTIVE") + `]`,
			"/v2/auth/r/orders/tETHF0:USTF0/hist": `[]`,
			"/v2/auth/r/orders/tSOLF0:USTF0":      `[]`,
			"/v2/auth/r/orders/tSOLF0:USTF0/hist": `[` + record("tSOLF0:USTF0", 401, 6, placed, placed.Add(time.Minute), 0.1, "CANCELED") + `]`,
		}
		got, err := newPathResponseServerExchange(t, bodies).GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testDerivativePair, ethPair, solPair}, StartDate: now.Add(-time.Hour), EndDate: now})
		require.NoError(t, err, "GetFuturesPositionOrders must not error for three contracts")
		require.Len(t, got, 3, "GetFuturesPositionOrders must return each contract's orders")
		assert.Equal(t, testDerivativePair, got[0].Pair, "GetFuturesPositionOrders should return the first contract's orders first")
		assert.Equal(t, []string{"202 " + order.Active.String() + " 0.1", "201 " + order.Filled.String() + " 0"}, listed(got[0].Orders), "GetFuturesPositionOrders should list each contract's own orders")
		assert.Equal(t, ethPair, got[1].Pair, "GetFuturesPositionOrders should return the second contract's orders second")
		assert.Equal(t, []string{"302 " + order.Active.String() + " 0.1"}, listed(got[1].Orders), "GetFuturesPositionOrders should list each contract's own orders")
		assert.Equal(t, solPair, got[2].Pair, "GetFuturesPositionOrders should return the third contract's orders third")
		assert.Equal(t, []string{"401 " + order.Cancelled.String() + " 0.1"}, listed(got[2].Orders), "GetFuturesPositionOrders should list the closed orders of a contract with none open")
	})

	t.Run("sells and orders of other types", func(t *testing.T) {
		t.Parallel()
		placed := timeParam(now.Add(-10 * time.Minute))
		stop := testOrderRecord{id: 502, symbol: "tBTCF0:USTF0", orderType: "STOP", status: "ACTIVE", amount: -0.1, original: -0.1, price: 70000, createdAt: placed, updatedAt: placed}
		market := testOrderRecord{id: 501, symbol: "tBTCF0:USTF0", orderType: "MARKET", status: "EXECUTED @ 80000.0(-0.1)", original: -0.1, createdAt: placed, updatedAt: placed}
		got, err := newPathResponseServerExchange(t, map[string]string{
			"/v2/auth/r/orders/tBTCF0:USTF0":      testRecords(stop.String()),
			"/v2/auth/r/orders/tBTCF0:USTF0/hist": testRecords(market.String()),
		}).GetFuturesPositionOrders(t.Context(), req)
		require.NoError(t, err, "GetFuturesPositionOrders must not error for sells and orders of other types")
		require.Len(t, got, 1, "GetFuturesPositionOrders must return the pair's orders")
		orders := make([]string, len(got[0].Orders))
		for i := range got[0].Orders {
			orders[i] = got[0].Orders[i].OrderID + " " + got[0].Orders[i].Type.String() + " " + got[0].Orders[i].Side.String()
		}
		assert.Equal(t, []string{"502 STOP SELL", "501 MARKET SELL"}, orders, "GetFuturesPositionOrders should return a position's sells, and its orders of other types than limit")
	})

	t.Run("live", func(t *testing.T) {
		if mockTests {
			t.Skip("The mock holds no recorded replies to the requests GetFuturesPositionOrders sends")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		start, end := historyWindow(time.Hour)
		got, err := e.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testDerivativePair}, StartDate: start, EndDate: end})
		require.NoError(t, err, "GetFuturesPositionOrders must not error")
		require.Len(t, got, 1, "GetFuturesPositionOrders must return an entry for the pair")
		assert.Equal(t, testDerivativePair, got[0].Pair, "GetFuturesPositionOrders should return the pair's entry")
	})
}

func TestChangePositionMargin(t *testing.T) {
	t.Parallel()
	_, err := e.ChangePositionMargin(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "ChangePositionMargin must reject a nil request")
	for _, tc := range []struct {
		name string
		r    margin.PositionChangeRequest
		err  error
	}{
		{name: "margin", r: margin.PositionChangeRequest{Asset: asset.Margin, Pair: currency.NewBTCUSD(), MarginType: margin.Isolated, NewAllocatedMargin: 1}, err: futures.ErrNotPerpetualFuture},
		{name: "multi margin", r: margin.PositionChangeRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair, MarginType: margin.Multi, NewAllocatedMargin: 1}, err: margin.ErrMarginTypeUnsupported},
		{name: "a spot order's no margin", r: margin.PositionChangeRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair, MarginType: margin.NoMargin, NewAllocatedMargin: 1}, err: margin.ErrMarginTypeUnsupported},
		{name: "spot isolated margin", r: margin.PositionChangeRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair, MarginType: margin.SpotIsolated, NewAllocatedMargin: 1}, err: margin.ErrMarginTypeUnsupported},
		{name: "an unknown margin type", r: margin.PositionChangeRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair, MarginType: margin.Unknown, NewAllocatedMargin: 1}, err: margin.ErrMarginTypeUnsupported},
		{name: "isolated and multi margin", r: margin.PositionChangeRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair, MarginType: margin.Isolated | margin.Multi, NewAllocatedMargin: 1}, err: margin.ErrMarginTypeUnsupported},
		{name: "no allocated margin", r: margin.PositionChangeRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair, MarginType: margin.Isolated}, err: margin.ErrNewAllocatedMarginRequired},
		{name: "another asset's pair", r: margin.PositionChangeRequest{Asset: asset.USDTMarginedFutures, Pair: testCoinMarginedPair, MarginType: margin.Isolated, NewAllocatedMargin: 1}, err: errPairNotOfAsset},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := newRefusingTestExchange(t).ChangePositionMargin(t.Context(), &tc.r)
			assert.ErrorIsf(t, err, tc.err, "ChangePositionMargin should refuse %+v", tc.r)
		})
	}
	_, err = newResponseServerExchange(t, `[[0]]`).ChangePositionMargin(t.Context(), &margin.PositionChangeRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair, MarginType: margin.Isolated, NewAllocatedMargin: 1})
	assert.ErrorIs(t, err, errPositionCollateralNotSet, "ChangePositionMargin should report collateral Bitfinex did not set")
	var apiErr *APIError
	_, err = newResponseServerExchange(t, `["error",10100,"apikey: invalid"]`).ChangePositionMargin(t.Context(), &margin.PositionChangeRequest{Asset: asset.USDTMarginedFutures, Pair: testDerivativePair, MarginType: margin.Isolated, NewAllocatedMargin: 1})
	assert.ErrorAs(t, err, &apiErr, "ChangePositionMargin should return the error Bitfinex reports")

	// Setting a position's own collateral leaves the account unchanged
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("The mock records no reply to setting the recorded position's own collateral")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		position := activePositionOfType(t, PositionTypeDerivative)
		if position.Collateral == 0 {
			t.Skip("The derivative position reports no collateral to set")
		}
		pair, err := pairFromSymbol(position.Symbol)
		require.NoError(t, err, "pairFromSymbol must not error")
		a := derivativeAsset(pair.Quote)
		resp, err := e.ChangePositionMargin(t.Context(), &margin.PositionChangeRequest{Exchange: e.Name, Asset: a, Pair: pair, MarginType: margin.Isolated, NewAllocatedMargin: position.Collateral})
		require.NoError(t, err, "ChangePositionMargin must not error")
		assert.Equal(t, &margin.PositionChangeResponse{
			Exchange: e.Name, Asset: a, Pair: pair, MarginType: margin.Isolated, AllocatedMargin: position.Collateral,
		}, resp, "ChangePositionMargin should return the position's collateral")
	})

	for a, symbol := range map[asset.Item]string{asset.USDTMarginedFutures: "tBTCF0:USTF0", asset.CoinMarginedFutures: "tETHF0:BTCF0"} {
		for name, marginType := range map[string]margin.Type{"no margin type": margin.Unset, "isolated margin": margin.Isolated} {
			for sent, collateral := range map[string]float64{"1150.61": 1150.61, "1234567.1234567892": 1234567.1234567892} {
				t.Run(a.String()+" with "+name+" and collateral of "+sent, func(t *testing.T) {
					t.Parallel()
					ex := newRequestCheckExchange(t, http.StatusOK, `[[1]]`, `POST /v2/auth/w/deriv/collateral/set {"symbol":"`+symbol+`","collateral":`+sent+`}`)
					resp, err := ex.ChangePositionMargin(t.Context(), &margin.PositionChangeRequest{Exchange: ex.Name, Asset: a, Pair: testOrderAssetPairs[a], MarginType: marginType, NewAllocatedMargin: collateral})
					require.NoErrorf(t, err, "ChangePositionMargin must take %s, as a contract has only isolated margin", name)
					assert.Equal(t, &margin.PositionChangeResponse{
						Exchange: ex.Name, Asset: a, Pair: testOrderAssetPairs[a], MarginType: margin.Isolated, AllocatedMargin: collateral,
					}, resp, "ChangePositionMargin should return the position's new collateral and its margin type")
				})
			}
		}
	}
}

// historicTradeSide returns the side of a trade the history test server sends with a positive amount: a pair's trade
// buys, and a funding trade provides funding, so sells
func historicTradeSide(a asset.Item) order.Side {
	if a == asset.MarginFunding {
		return order.Sell
	}
	return order.Buy
}

// tradeFields returns a trade's exchange, base and quote currencies, asset, side, price, amount and time as text, for
// comparing a trade returned with the one the case expects
func tradeFields(exchangeName string, p currency.Pair, a asset.Item, side order.Side, price, amount float64, at time.Time) []string {
	return []string{exchangeName, p.Base.String(), p.Quote.String(), a.String(), side.String(), strconv.FormatFloat(price, 'f', -1, 64), strconv.FormatFloat(amount, 'f', -1, 64), at.UTC().Format(time.RFC3339Nano)}
}
