package btse

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fundingrate"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/standin"
	testsubs "github.com/thrasher-corp/gocryptotrader/internal/testing/subscriptions"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// Please supply your own keys here to do better tests
const canManipulateRealOrders = false

var apiCredentials = &accounts.Credentials{
	Key:    "",
	Secret: "",
}

var (
	e           *Exchange
	futuresPair = currency.NewPair(currency.ENJ, currency.PFC)
	spotPair    = currency.NewPairWithDelimiter("BTC", "USD", "-")
)

func TestMain(m *testing.M) {
	e = new(Exchange)
	if err := testexch.Setup(e); err != nil {
		log.Fatalf("BTSE Setup error: %s", err)
	}

	if apiCredentials.Key != "" && apiCredentials.Secret != "" {
		e.API.AuthenticatedSupport = true
		e.SetCredentials(apiCredentials)
	}

	os.Exit(m.Run())
}

func TestUpdateTradablePairs(t *testing.T) {
	t.Parallel()
	testexch.UpdatePairsOnce(t, e)
	expected := map[asset.Item][]string{
		asset.Spot:    {"BTCUSD", "BTCUSDT", "ETHBTC"},
		asset.Futures: {"BTCPFC", "ETHPFC"},
	}
	for a, pairs := range expected {
		for _, symb := range pairs {
			_, err := e.CurrencyPairs.Match(symb, a)
			assert.NoErrorf(t, err, "Should find pair %s for %s", symb, a)
		}
	}
}

func TestFetchFundingHistory(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name      string
		symbol    string
		wantQuery string
	}{
		{name: "without symbol"},
		{name: "with symbol", symbol: "BTC-PERP", wantQuery: "symbol=BTC-PERP"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			t.Run("mocked", func(t *testing.T) {
				t.Parallel()

				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Test exchange Setup must not error")

				server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, http.MethodGet, r.Method, "FetchFundingHistory should use GET")
					assert.Equal(t, "/futures/api/v2.1/funding_history", r.URL.Path, "FetchFundingHistory should request the funding history path")
					assert.Equal(t, tt.wantQuery, r.URL.RawQuery, "FetchFundingHistory should send the correct query")
					_, err := io.WriteString(w, `{}`)
					assert.NoError(t, err, "writing mock response should not error")
				}))
				require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
				require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestFutures.String(), server.URL), "SetRunningURL must not error")

				_, err := ex.FetchFundingHistory(t.Context(), tt.symbol)
				require.NoErrorf(t, err, "FetchFundingHistory must not error for symbol %q", tt.symbol)
			})

			t.Run("live", func(t *testing.T) {
				t.Parallel()

				result, err := e.FetchFundingHistory(t.Context(), tt.symbol)
				require.NoErrorf(t, err, "FetchFundingHistory must not error for symbol %q", tt.symbol)
				assert.NotEmptyf(t, result, "FetchFundingHistory should return funding history for symbol %q", tt.symbol)
			})
		})
	}
}

func TestGetMarketsSummary(t *testing.T) {
	t.Parallel()
	_, err := e.GetMarketSummary(t.Context(), "", true)
	assert.NoError(t, err, "GetMarketSummary should not error")

	ret, err := e.GetMarketSummary(t.Context(), spotPair.String(), true)
	assert.NoError(t, err, "GetMarketSummary should not error")
	assert.Len(t, ret, 1, "expected only one result when requesting BTC-USD data received")

	_, err = e.GetMarketSummary(t.Context(), "", false)
	assert.NoError(t, err, "GetMarketSummary should not error")
}

func TestFetchOrderBook(t *testing.T) {
	t.Parallel()
	_, err := e.FetchOrderbook(t.Context(), spotPair.String(), 0, 1, 1, true)
	assert.NoError(t, err, "FetchOrderBook should not error")

	_, err = e.FetchOrderbook(t.Context(), futuresPair.String(), 0, 1, 1, false)
	assert.NoError(t, err, "FetchOrderBook should not error")

	_, err = e.FetchOrderbook(t.Context(), spotPair.String(), 1, 1, 1, true)
	assert.NoError(t, err, "FetchOrderBook should not error")
}

func TestUpdateOrderbook(t *testing.T) {
	t.Parallel()
	_, err := e.UpdateOrderbook(t.Context(), spotPair, asset.Spot)
	assert.NoError(t, err, "UpdateOrderbook should not error")

	_, err = e.UpdateOrderbook(t.Context(), futuresPair, asset.Futures)
	assert.NoError(t, err, "UpdateOrderbook should not error")
}

func TestFetchOrderBookL2(t *testing.T) {
	t.Parallel()
	_, err := e.FetchOrderbookL2(t.Context(), spotPair.String(), 20)
	assert.NoError(t, err, "FetchOrderBookL2 should not error")
}

func TestOHLCV(t *testing.T) {
	t.Parallel()
	_, err := e.GetOHLCV(t.Context(), spotPair.String(), time.Now().AddDate(0, 0, -1), time.Now(), 60, asset.Spot)
	assert.NoError(t, err, "GetOHLCV should not error")

	_, err = e.GetOHLCV(t.Context(), spotPair.String(), time.Now(), time.Now().AddDate(0, 0, -1), 60, asset.Spot)
	assert.ErrorIs(t, err, common.ErrStartAfterEnd, "GetOHLCV should error if start date after end date")

	_, err = e.GetOHLCV(t.Context(), futuresPair.String(), time.Now().AddDate(0, 0, -1), time.Now(), 60, asset.Futures)
	assert.NoError(t, err, "GetOHLCV should not error")
}

func TestGetPrice(t *testing.T) {
	t.Parallel()
	_, err := e.GetPrice(t.Context(), spotPair.String())
	assert.NoError(t, err, "GetPrice should not error")
}

func TestFormatExchangeKlineInterval(t *testing.T) {
	ret := e.FormatExchangeKlineInterval(kline.OneDay)
	assert.Equal(t, "1440", ret, "FormatExchangeKlineInterval should return correct value")
}

func TestGetHistoricCandles(t *testing.T) {
	t.Parallel()
	r := e.Requester
	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "Test exchange Setup must not error")
	e.Requester = r
	start := time.Now().AddDate(0, 0, -3)
	_, err := e.GetHistoricCandles(t.Context(), spotPair, asset.Spot, kline.OneHour, start, time.Now())
	assert.NoError(t, err, "GetHistoricCandles should not error")

	_, err = e.GetHistoricCandles(t.Context(), spotPair, asset.Spot, kline.OneDay, start, time.Now())
	assert.NoError(t, err, "GetHistoricCandles should not error")
}

func TestGetHistoricCandlesExtended(t *testing.T) {
	t.Parallel()
	r := e.Requester
	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "Test exchange Setup must not error")
	e.Requester = r
	err := e.CurrencyPairs.StorePairs(asset.Futures, currency.Pairs{futuresPair}, true)
	assert.NoError(t, err, "StorePairs should not error")

	start := time.Now().AddDate(0, 0, -1)
	_, err = e.GetHistoricCandlesExtended(t.Context(), spotPair, asset.Spot, kline.OneHour, start, time.Now())
	assert.NoError(t, err, "GetHistoricCandlesExtended should not error")

	_, err = e.GetHistoricCandlesExtended(t.Context(), futuresPair, asset.Futures, kline.OneHour, start, time.Now())
	assert.NoError(t, err, "GetHistoricCandlesExtended should not error")
}

func TestGetTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetTrades(t.Context(), spotPair.String(), time.Now().AddDate(0, 0, -1), time.Now(), 0, 0, 50, false, true)
	assert.NoError(t, err, "GetTrades should not error")

	_, err = e.GetTrades(t.Context(), spotPair.String(), time.Now(), time.Now().AddDate(0, -1, 0), 0, 0, 50, false, true)
	assert.ErrorIs(t, err, common.ErrStartAfterEnd, "GetTrades should error if start date after end date")

	_, err = e.GetTrades(t.Context(), futuresPair.String(), time.Now().AddDate(0, 0, -1), time.Now(), 0, 0, 50, false, false)
	assert.NoError(t, err, "GetTrades should not error")
}

func TestUpdateTicker(t *testing.T) {
	t.Parallel()
	// both pairs come from a summary that excludes locked books, so neither call below needs the
	// ErrBidEqualsAsk tolerance
	spot := busiestSpotPair(t)
	p, err := currency.NewPairFromString(spot.Symbol)
	require.NoError(t, err, "NewPairFromString must not error")
	tick, err := e.UpdateTicker(t.Context(), p, asset.Spot)
	require.NoErrorf(t, err, "UpdateTicker must not error for %s", p)
	assert.InEpsilonf(t, spot.BaseVolume24Hour, tick.BaseVolume, 0.05, "UpdateTicker should take the base volume for %s from size", p)
	assert.InEpsilonf(t, spot.QuoteVolume24Hour, tick.QuoteVolume, 0.05, "UpdateTicker should take the quote volume for %s from volume", p)

	futures := futuresPairWithOpenInterest(t)
	fp, err := currency.NewPairFromString(futures.Symbol)
	require.NoError(t, err, "NewPairFromString must not error")
	futuresTick, err := e.UpdateTicker(t.Context(), fp, asset.Futures)
	require.NoErrorf(t, err, "UpdateTicker must not error for %s", fp)
	assert.Zerof(t, futuresTick.BaseVolume, "UpdateTicker should report no base volume for futures %s, since that summary omits size", fp)
	assert.InEpsilonf(t, futures.OpenInterest, futuresTick.OpenInterest, 0.05, "UpdateTicker should carry open interest for %s", fp)
}

func TestUpdateTickers(t *testing.T) {
	t.Parallel()

	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "Test instance Setup must not error")
	e.Name = t.Name()

	err := e.UpdateTickers(t.Context(), asset.Spot)
	assert.NoError(t, common.ExcludeError(err, ticker.ErrBidEqualsAsk), "UpdateTickers may only error about locked markets")

	err = e.UpdateTickers(t.Context(), asset.Futures)
	assert.NoError(t, common.ExcludeError(err, ticker.ErrBidEqualsAsk), "UpdateTickers may only error about locked markets")

	spot := busiestSpotPair(t)
	p, err := currency.NewPairFromString(spot.Symbol)
	require.NoError(t, err, "NewPairFromString must not error")
	stored, err := ticker.GetTicker(e.Name, p, asset.Spot)
	require.NoErrorf(t, err, "ticker.GetTicker must not error for %s", p)
	assert.InEpsilonf(t, spot.BaseVolume24Hour, stored.BaseVolume, 0.05, "UpdateTickers should take the base volume for %s from size", p)
	assert.InEpsilonf(t, spot.QuoteVolume24Hour, stored.QuoteVolume, 0.05, "UpdateTickers should take the quote volume for %s from volume", p)

	futures := futuresPairWithOpenInterest(t)
	fp, err := currency.NewPairFromString(futures.Symbol)
	require.NoError(t, err, "NewPairFromString must not error")
	futuresStored, err := ticker.GetTicker(e.Name, fp, asset.Futures)
	require.NoErrorf(t, err, "ticker.GetTicker must not error for %s", fp)
	assert.Zerof(t, futuresStored.BaseVolume, "UpdateTickers should report no base volume for futures %s, since that summary omits size", fp)
	assert.InEpsilonf(t, futures.OpenInterest, futuresStored.OpenInterest, 0.05, "UpdateTickers should carry open interest for %s", fp)
}

// BTSE rate limits aggressively, so each summary is fetched once and shared by the ticker tests
var (
	spotSummaryOnce    = sync.OnceValues(func() (MarketSummary, error) { return e.GetMarketSummary(context.Background(), "", true) })
	futuresSummaryOnce = sync.OnceValues(func() (MarketSummary, error) { return e.GetMarketSummary(context.Background(), "", false) })
)

// busiestSpotPair returns the spot pair with the most turnover whose two volume figures differ, so
// that a swapped base and quote mapping cannot pass, and whose book is not locked
func busiestSpotPair(tb testing.TB) *MarketPair {
	tb.Helper()
	summary, err := spotSummaryOnce()
	require.NoError(tb, err, "GetMarketSummary must not error")
	var busiest *MarketPair
	for _, m := range summary {
		if m.BaseVolume24Hour != 0 && m.BaseVolume24Hour != m.QuoteVolume24Hour &&
			m.LowestAsk != m.HighestBid && (busiest == nil || m.QuoteVolume24Hour > busiest.QuoteVolume24Hour) {
			busiest = m
		}
	}
	require.NotNil(tb, busiest, "a spot pair reporting base and quote volumes that differ must exist")
	return busiest
}

// futuresPairWithOpenInterest returns the futures contract carrying the most open interest whose
// book is not locked
func futuresPairWithOpenInterest(tb testing.TB) *MarketPair {
	tb.Helper()
	summary, err := futuresSummaryOnce()
	require.NoError(tb, err, "GetMarketSummary must not error")
	var most *MarketPair
	for _, m := range summary {
		if m.LowestAsk != m.HighestBid && (most == nil || m.OpenInterest > most.OpenInterest) {
			most = m
		}
	}
	require.NotNil(tb, most, "a futures contract reporting open interest must exist")
	return most
}

func TestGetCurrentServerTime(t *testing.T) {
	t.Parallel()
	_, err := e.GetCurrentServerTime(t.Context())
	assert.NoError(t, err, "GetCurrentServerTime should not error")
}

func TestWrapperGetServerTime(t *testing.T) {
	t.Parallel()
	st, err := e.GetServerTime(t.Context(), asset.Spot)
	assert.NoError(t, err, "GetServerTime should not error")
	assert.WithinRange(t, st, time.Now().Add(-24*time.Hour), time.Now().Add(24*time.Hour), "Time should be within a day of now")
}

func TestGetWalletInformation(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err := e.GetWalletInformation(t.Context())
	assert.NoError(t, err, "GetWalletInformation should not error")
}

func TestGetFeeInformation(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err := e.GetFeeInformation(t.Context(), "")
	assert.NoError(t, err, "GetFeeInformation should not error")
}

func TestGetWalletHistory(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err := e.GetWalletHistory(t.Context(), spotPair.String(), time.Time{}, time.Time{}, 50)
	assert.NoError(t, err, "GetWalletHistory should not error")
}

func TestGetWalletAddress(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err := e.GetWalletAddress(t.Context(), "XRP")
	assert.NoError(t, err, "GetWalletAddress should not error")
}

func TestCreateWalletAddress(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err := e.CreateWalletAddress(t.Context(), "XRP")
	assert.NoError(t, err, "CreateWalletAddress should not error")
}

func TestCreateWalletAddressErrorHandling(t *testing.T) {
	t.Parallel()

	t.Run("ordinary BTSE error", func(t *testing.T) {
		t.Parallel()
		ex := newCreateWalletAddressTestExchange(t, http.StatusBadRequest, `{"code":1234,"msg":"BADREQUEST: invalid currency","success":false}`)
		resp, err := ex.CreateWalletAddress(t.Context(), "INVALID")
		assert.Empty(t, resp, "CreateWalletAddress response should be empty")
		assert.ErrorIs(t, err, request.ErrBadStatus, "CreateWalletAddress should preserve the request error")
		assert.ErrorContains(t, err, `"code":1234`, "CreateWalletAddress should preserve the BTSE response")
		responseErr, ok := errors.AsType[*responseError](err)
		require.True(t, ok, "CreateWalletAddress must return a structured BTSE error")
		assert.Equal(t, int64(1234), responseErr.response.code(), "BTSE error code should be captured")
		assert.Equal(t, "BADREQUEST: invalid currency", responseErr.response.message(), "BTSE error message should be captured")
	})

	t.Run("missing raw response", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.SkipAuthCheck = true
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		resp, err := ex.CreateWalletAddress(ctx, "BTC")
		assert.Empty(t, resp, "CreateWalletAddress response should be empty")
		assert.ErrorIs(t, err, context.Canceled, "CreateWalletAddress should preserve the context error")
	})

	t.Run("created address", func(t *testing.T) {
		t.Parallel()
		ex := newCreateWalletAddressTestExchange(t, http.StatusOK, `[{"address":"new-address","created":1592627542}]`)
		resp, err := ex.CreateWalletAddress(t.Context(), "BTC")
		require.NoError(t, err, "CreateWalletAddress must decode a successful response")
		require.Len(t, resp, 1, "CreateWalletAddress must return one address")
		assert.Equal(t, "new-address", resp[0].Address, "CreateWalletAddress should return the new address")
	})

	t.Run("undecodable created address", func(t *testing.T) {
		t.Parallel()
		ex := newCreateWalletAddressTestExchange(t, http.StatusOK, `{"address":"new-address"}`)
		_, err := ex.CreateWalletAddress(t.Context(), "BTC")
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "CreateWalletAddress should report an undecodable response as a failed authenticated request")
	})

	for _, tt := range []struct {
		name     string
		response string
	}{
		{name: "malformed existing address message", response: `{"errorCode":3528,"message":"unexpected format","status":400}`},
		{name: "empty existing address", response: `{"errorCode":3528,"message":"BADREQUEST: ","status":400}`},
		{name: "undecodable existing address response", response: `{"errorCode":3528,"message":"BADREQUEST: existing-address","status":"invalid"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ex := newCreateWalletAddressTestExchange(t, http.StatusBadRequest, tt.response)
			resp, err := ex.CreateWalletAddress(t.Context(), "BTC")
			assert.Empty(t, resp, "CreateWalletAddress response should be empty")
			assert.ErrorIs(t, err, request.ErrBadStatus, "CreateWalletAddress should preserve the request error")
		})
	}

	for _, tt := range []struct {
		name     string
		response string
	}{
		{name: "legacy existing address response", response: `{"errorCode":3528,"message":"BADREQUEST: existing-address","status":400}`},
		{name: "spot existing address response", response: `{"code":3528,"msg":"BADREQUEST: existing-address","success":false}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ex := newCreateWalletAddressTestExchange(t, http.StatusBadRequest, tt.response)
			resp, err := ex.CreateWalletAddress(t.Context(), "BTC")
			require.NoError(t, err, "CreateWalletAddress must accept BTSE's existing address response")
			require.Len(t, resp, 1, "CreateWalletAddress must return one address")
			assert.Equal(t, "existing-address", resp[0].Address, "CreateWalletAddress should return the existing address")
		})
	}
}

func newCreateWalletAddressTestExchange(t *testing.T, status int, response string) *Exchange {
	t.Helper()
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method, "CreateWalletAddress should use POST")
		assert.Equal(t, "/spot/api/v3.2/user/wallet/address", r.URL.Path, "CreateWalletAddress should use the wallet address endpoint")
		w.WriteHeader(status)
		_, err := fmt.Fprint(w, response)
		assert.NoError(t, err, "writing the wallet address response should not error")
	}))

	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.SkipAuthCheck = true
	require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
	require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), server.URL), "SetRunningURL must not error")
	return ex
}

func TestSendAuthenticatedHTTPRequestWithoutResult(t *testing.T) {
	t.Parallel()
	ex := newCreateWalletAddressTestExchange(t, http.StatusOK, "")
	err := ex.SendAuthenticatedHTTPRequest(t.Context(), exchange.RestSpot, http.MethodPost, btseWalletAddress, true, nil, map[string]any{"currency": "BTC"}, nil, queryFunc)
	assert.NoError(t, err, "SendAuthenticatedHTTPRequest should accept a 200 without a body when no result is wanted")
}

func TestWalletAddressUnmarshalJSON(t *testing.T) {
	t.Parallel()
	const inp = `
[
	{
		"address": "Blockchain address",
		"created": 1592627542
	}
]
`
	var resp []WalletAddress
	require.NoError(t, json.Unmarshal([]byte(inp), &resp), "Unmarshal must not error")
	exp := []WalletAddress{
		{
			Address: "Blockchain address",
			Created: types.Time(time.Unix(1592627542, 0)),
		},
	}
	assert.Equal(t, exp, resp, "WalletAddress should unmarshal correctly")
}

func TestGetDepositAddress(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err := e.GetDepositAddress(t.Context(), currency.BTC, "", "")
	assert.NoError(t, err, "GetDepositAddress should not error")
}

// testPlacement checks that place, which passes on the parameters of the request below, sends BTSE each of them once and
// returns the order BTSE answers with
func testPlacement(t *testing.T, place func(ctx context.Context, ex *Exchange, deviation float64) ([]Order, error)) {
	t.Helper()
	for _, deviation := range []float64{-10, 0, 2.5, 10} {
		t.Run(fmt.Sprintf("placed with a deviation of %v", deviation), func(t *testing.T) {
			t.Parallel()
			var sent string
			if deviation != 0 {
				sent = fmt.Sprintf(`"deviation":%v,`, deviation)
			}
			orders, err := place(t.Context(), newMockSpotExchange(t, map[string]string{
				fmt.Sprintf(`POST order {"clOrderID":"Mine-1",%s"postOnly":true,"price":22062.5,"side":"BUY","size":1.5,"stealth":0.2,"stopPrice":21000,"symbol":"BTC-USD","time_in_force":"GTC","trailValue":10,"triggerPrice":21500,"txType":"STOP","type":"PEG"}`, sent): fmt.Sprintf(`[{"status":2,"symbol":"BTC-USD","orderType":80,"price":22062.5,"side":"BUY","size":1.5,"orderID":"990db9b6-2ed4-4c68-b46e-827c88cc3884","timestamp":1660208800123,"triggerPrice":0.0,"stopPrice":null,"trigger":false,"message":"","averageFillPrice":0.0,"fillSize":0.0,"clOrderID":"Mine-1","stealth":0.2,"deviation":%v,"postOnly":true,"originalSize":1.5,"remainingSize":1.5,"time_in_force":"GTC"}]`, deviation),
			}), deviation)
			require.NoError(t, err, "placing an order must not error")
			assert.Equal(t, []Order{{
				OrderID:       "990db9b6-2ed4-4c68-b46e-827c88cc3884",
				ClientOrderID: "Mine-1",
				Symbol:        "BTC-USD",
				Side:          "BUY",
				OrderType:     80,
				Status:        orderInserted,
				Price:         22062.5,
				Size:          1.5,
				Stealth:       0.2,
				Deviation:     deviation,
				Timestamp:     types.Time(time.UnixMilli(1660208800123)),
			}}, orders, "the order BTSE placed should be returned")
		})
	}
	t.Run("timed out", func(t *testing.T) {
		t.Parallel()
		ex := newMockSpotExchange(t, nil)
		require.NoError(t, ex.SetHTTPClient(standin.Client(standin.TimeoutOnce(t))), "SetHTTPClient must not error")
		_, err := place(t.Context(), ex, 1)
		assert.ErrorIs(t, err, context.DeadlineExceeded, "the timeout should be returned")
	})
}

func TestCreateOrder(t *testing.T) {
	t.Parallel()
	testPlacement(t, func(ctx context.Context, ex *Exchange, deviation float64) ([]Order, error) {
		return ex.CreateOrder(ctx, "Mine-1", deviation, true, 22062.5, "BUY", 1.5, 0.2, 21000, "BTC-USD", "GTC", 10, 21500, "STOP", "PEG")
	})
	for i, name := range []string{"deviation", "price", "size", "stealth", "stopPrice", "trailValue", "triggerPrice"} {
		create := func(t *testing.T, value float64) ([]Order, error) {
			t.Helper()
			var values [7]float64
			values[i] = value
			ex := newMockSpotExchange(t, map[string]string{`POST order {"` + name + `":-7}`: `[{"orderID":"1"}]`})
			return ex.CreateOrder(t.Context(), "", values[0], false, values[1], "", values[2], values[3], values[4], "", "", values[5], values[6], "", "")
		}
		t.Run(name+" below zero", func(t *testing.T) {
			t.Parallel()
			orders, err := create(t, -7)
			require.NoError(t, err, "CreateOrder must not error")
			assert.Equal(t, []Order{{OrderID: "1"}}, orders, "BTSE's reply should be returned")
		})
		t.Run(name+" that is not a number", func(t *testing.T) {
			t.Parallel()
			_, err := create(t, math.NaN())
			assert.ErrorContains(t, err, "unsupported value", "CreateOrder should return an error without sending the order")
		})
	}
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		_, err := e.CreateOrder(t.Context(), "", 0.0, false, 1, "BUY", 100, 0, 0, spotPair.String(), "GTC", 0.0, 0.0, "LIMIT", "LIMIT")
		assert.NoError(t, err, "CreateOrder should not error")
	})
}

func TestIndexOrderPeg(t *testing.T) {
	t.Parallel()
	testPlacement(t, func(ctx context.Context, ex *Exchange, deviation float64) ([]Order, error) {
		return ex.IndexOrderPeg(ctx, "Mine-1", deviation, true, 22062.5, "BUY", 1.5, 0.2, 21000, "BTC-USD", "GTC", 10, 21500, "STOP", "PEG")
	})
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		_, err := e.IndexOrderPeg(t.Context(), "", 0.0, false, 1, "BUY", 100, 0, 0, spotPair.String(), "GTC", 0.0, 0.0, "", "LIMIT")
		assert.NoError(t, err, "IndexOrderPeg should not error")
	})
}

func TestGetOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err := e.GetOrders(t.Context(), spotPair.String(), "", "")
	assert.NoError(t, err, "GetOrders should not error")
}

// openOrderSides holds the sides BTSE sends for an open order, and one it does not
var openOrderSides = []struct {
	side string
	exp  order.Side
	err  error
}{
	{side: "BUY", exp: order.Buy},
	{side: "SELL", exp: order.Sell},
	{side: "NEITHER", err: order.ErrSideIsInvalid},
}

// newMockSpotExchange returns an exchange whose spot account requests are answered by their endpoint and query, such as
// "open_orders?symbol=BTC-USD", and whose order requests by their method and body too, such as `POST order {"size":1}`. A
// request whose reply is empty fails with standin.ErrNoReply. One that replies does not have, or that comes twice, fails the
// test.
func newMockSpotExchange(t *testing.T, replies map[string]string) *Exchange {
	t.Helper()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.SkipAuthCheck = true
	ex.SetCredentials(&accounts.Credentials{Key: "mock-key", Secret: "mock-secret", ClientID: "mock-client"})
	require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
	// BTSE's spot and futures APIs share a URL by default, so the mock gives futures its own
	require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestFutures.String(), "https://futures.test"), "SetRunningURL must not error")
	var sent sync.Map
	require.NoError(t, ex.SetHTTPClient(standin.Client(func(r *http.Request) (standin.Reply, error) {
		assert.Equal(t, btseAPIURL, r.URL.Scheme+"://"+r.URL.Host, "a request should go to the spot API")
		req := strings.TrimPrefix(r.URL.RequestURI(), "/spot/api/v3.2/user/")
		if r.Method != http.MethodGet {
			req = r.Method + " " + strings.TrimPrefix(r.URL.RequestURI(), "/spot/api/v3.2/")
		}
		if r.Body != nil {
			payload, err := io.ReadAll(r.Body)
			if err != nil {
				return standin.Reply{}, err
			}
			req += " " + string(payload)
		}
		_, again := sent.LoadOrStore(req, true)
		body, expected := replies[req]
		if !assert.Falsef(t, again, "a request should be sent once: %s", req) || !assert.Truef(t, expected, "no other request should be sent: %s", req) || body == "" {
			return standin.Reply{}, fmt.Errorf("%w for %s", standin.ErrNoReply, req)
		}
		return standin.Reply{Status: http.StatusOK, Body: body}, nil
	})), "SetHTTPClient must not error")
	return ex
}

func TestGetOrderInfo(t *testing.T) {
	t.Parallel()

	for _, tc := range openOrderSides {
		t.Run(tc.side+" order", func(t *testing.T) {
			t.Parallel()
			ex := newMockSpotExchange(t, map[string]string{
				"open_orders?orderID=1&symbol=": `[{"orderID":"1","symbol":"BTC-USD","side":"` + tc.side + `","orderState":"open","orderType":76}]`,
				"trade_history?orderID=1":       `[]`,
			})
			resp, err := ex.GetOrderInfo(t.Context(), "1", currency.NewBTCUSD(), asset.Spot)
			require.ErrorIs(t, err, tc.err, "GetOrderInfo must return the expected error")
			if tc.err != nil {
				return
			}
			assert.Equal(t, tc.exp, resp.Side, "Side should be the side BTSE returned")
		})
	}

	const openOrders = `[{"orderID":"1","symbol":"ETH-USD","side":"BUY","size":3,"orderState":"ORDER_INSERTED","orderType":80},{"orderID":"2","clOrderID":"Mine-2","symbol":"BTC-USD","side":"SELL","price":60000,"averageFillPrice":60050.5,"size":2,"filledSize":0.5,"orderState":"STATUS_ACTIVE","orderType":76,"timestamp":1789618131546},{"orderID":"3","clOrderID":"Mine-3","symbol":"LTC-USD","side":"BUY","price":80,"averageFillPrice":79.5,"size":5,"filledSize":1,"orderState":"ORDER_PARTIALLY_TRANSACTED","orderType":80,"timestamp":1789618131547}]`

	for name, exp := range map[string]*order.Detail{
		"partly filled sell": {
			Exchange:             "BTSE",
			OrderID:              "2",
			ClientOrderID:        "Mine-2",
			AssetType:            asset.Spot,
			Pair:                 currency.NewPairWithDelimiter("BTC", "USD", "-"),
			Side:                 order.Sell,
			Type:                 order.Limit,
			Status:               order.Active,
			Price:                60000,
			AverageExecutedPrice: 60050.5,
			Amount:               2,
			ExecutedAmount:       0.5,
			RemainingAmount:      1.5,
			Date:                 time.UnixMilli(1789618131546),
			Trades:               []order.TradeHistory{{Exchange: "BTSE", TID: "fill-1", Side: order.Sell, Amount: 0.2, Fee: 12, FeeAsset: "USD"}},
		},
		"partly filled buy": {
			Exchange:             "BTSE",
			OrderID:              "3",
			ClientOrderID:        "Mine-3",
			AssetType:            asset.Spot,
			Pair:                 currency.NewPairWithDelimiter("LTC", "USD", "-"),
			Side:                 order.Buy,
			Status:               order.PartiallyFilled,
			Price:                80,
			AverageExecutedPrice: 79.5,
			Amount:               5,
			ExecutedAmount:       1,
			RemainingAmount:      4,
			Date:                 time.UnixMilli(1789618131547),
			Trades:               []order.TradeHistory{{Exchange: "BTSE", TID: "fill-2", Side: order.Buy, Amount: 1, Fee: 0.002, FeeAsset: "LTC"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := newMockSpotExchange(t, map[string]string{
				"open_orders?orderID=" + exp.OrderID + "&symbol=": openOrders,
				"trade_history?orderID=2":                         `[{"orderId":"2","tradeId":"fill-1","side":"SELL","size":2,"filledSize":0.2,"feeAmount":12,"feeCurrency":"USD"}]`,
				"trade_history?orderID=3":                         `[{"orderId":"3","tradeId":"fill-2","side":"BUY","size":5,"filledSize":1,"feeAmount":0.002,"feeCurrency":"LTC"}]`,
			})
			resp, err := ex.GetOrderInfo(t.Context(), exp.OrderID, currency.NewPair(currency.ETH, currency.USD), asset.Futures)
			require.NoError(t, err, "GetOrderInfo must not error")
			assert.Equal(t, exp, resp, "GetOrderInfo should return the order asked for, with its own pair and asset whatever the caller's")
		})
	}

	for _, tc := range []struct {
		name, openOrders, fills string
		err                     error
	}{
		{name: "failed order request", err: standin.ErrNoReply},
		{name: "no open orders", openOrders: `[]`, err: order.ErrOrderNotFound},
		{name: "order not listed", openOrders: `[{"orderID":"1","symbol":"BTC-USD","side":"BUY","orderState":"STATUS_ACTIVE"}]`, err: order.ErrOrderNotFound},
		{name: "failed fills request", openOrders: openOrders, err: standin.ErrNoReply},
		{name: "fill with an unknown side", openOrders: openOrders, fills: `[{"orderId":"2","tradeId":"fill-1","side":"NEITHER"}]`, err: order.ErrSideIsInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newMockSpotExchange(t, map[string]string{"open_orders?orderID=2&symbol=": tc.openOrders, "trade_history?orderID=2": tc.fills})
			_, err := ex.GetOrderInfo(t.Context(), "2", currency.NewBTCUSD(), asset.Spot)
			assert.ErrorIs(t, err, tc.err, "GetOrderInfo should return the expected error")
		})
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

		orders, err := e.GetOrders(t.Context(), spotPair.String(), "", "")
		require.NoError(t, err, "GetOrders must not error")
		if len(orders) == 0 {
			t.Skip("the account has no open order to look up")
		}
		_, err = e.GetOrderInfo(t.Context(), orders[0].OrderID, spotPair, asset.Spot)
		assert.NoError(t, err, "GetOrderInfo should not error")
	})
}

func TestOpenOrderDetail(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	placed := time.UnixMilli(1789618131546)

	t.Run("partly filled sell", func(t *testing.T) {
		t.Parallel()
		detail, err := ex.openOrderDetail(&OpenOrder{OrderID: "1", Symbol: "BTC-USD", ClientOrderID: "mine-1", Side: "SELL", OrderState: "ORDER_PARTIALLY_TRANSACTED", OrderType: 76, Price: 60000, AverageFillPrice: 60010, Size: 2, FilledSize: 0.5, Timestamp: types.Time(placed)})
		require.NoError(t, err, "openOrderDetail must not error")
		assert.Equal(t, &order.Detail{
			Exchange:             ex.Name,
			OrderID:              "1",
			ClientOrderID:        "mine-1",
			AssetType:            asset.Spot,
			Pair:                 currency.NewPairWithDelimiter("BTC", "USD", "-"),
			Side:                 order.Sell,
			Type:                 order.Limit,
			Status:               order.PartiallyFilled,
			Price:                60000,
			AverageExecutedPrice: 60010,
			Amount:               2,
			ExecutedAmount:       0.5,
			RemainingAmount:      1.5,
			Date:                 placed,
		}, detail, "openOrderDetail should convert every field")
	})

	t.Run("unknown symbol format, state and type", func(t *testing.T) {
		t.Parallel()
		detail, err := ex.openOrderDetail(&OpenOrder{OrderID: "1", Symbol: "BTCUSD", Side: "BUY", OrderState: "STATUS_UNHEARD_OF"})
		require.NoError(t, err, "openOrderDetail must not error")
		assert.Equal(t, "1", detail.OrderID, "the order should still be returned")
		assert.Empty(t, detail.Pair, "Pair should be empty")
		assert.Equal(t, order.UnknownStatus, detail.Status, "Status should be unknown")
		assert.Equal(t, order.UnknownType, detail.Type, "Type should be unknown")
	})

	t.Run("unknown side", func(t *testing.T) {
		t.Parallel()
		_, err := ex.openOrderDetail(&OpenOrder{OrderID: "1", Symbol: "BTC-USD", Side: "NEITHER", OrderState: "STATUS_ACTIVE"})
		assert.ErrorIs(t, err, order.ErrSideIsInvalid, "openOrderDetail should reject an unknown side")
	})

	t.Run("no spot pair format", func(t *testing.T) {
		t.Parallel()
		_, err := new(Exchange).openOrderDetail(&OpenOrder{OrderID: "1", Symbol: "BTC-USD", Side: "BUY", OrderState: "STATUS_ACTIVE"})
		assert.ErrorIs(t, err, currency.ErrPairManagerNotInitialised, "openOrderDetail should return the pair format's error")
	})
}

func TestOrderFills(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, reply string
		exp         []order.TradeHistory
		err         error
	}{
		{
			name:  "fills",
			reply: `[{"orderId":"1","tradeId":"fill-1","side":"BUY","price":60000,"size":2,"filledSize":0.5,"feeAmount":0.001,"feeCurrency":"BTC","timestamp":1789618131546},{"orderId":"1","tradeId":"fill-2","side":"SELL","feeAmount":30,"feeCurrency":"USD"}]`,
			exp: []order.TradeHistory{
				{Exchange: "BTSE", TID: "fill-1", Side: order.Buy, Price: 60000, Amount: 0.5, Fee: 0.001, FeeAsset: "BTC", Timestamp: time.UnixMilli(1789618131546)},
				{Exchange: "BTSE", TID: "fill-2", Side: order.Sell, Fee: 30, FeeAsset: "USD"},
			},
		},
		{name: "no fills", reply: `[]`, exp: []order.TradeHistory{}},
		{name: "unknown side", reply: `[{"orderId":"1","tradeId":"fill-1","side":"BUY"},{"orderId":"1","tradeId":"fill-2","side":"NEITHER"}]`, err: order.ErrSideIsInvalid},
		{name: "failed request", err: standin.ErrNoReply},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fills, err := newMockSpotExchange(t, map[string]string{"trade_history?orderID=1": tc.reply}).orderFills(t.Context(), "1")
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err, "orderFills must return the cause")
				assert.ErrorContains(t, err, "unable to get order fills for orderID 1", "orderFills should say which order it is")
				return
			}
			require.NoError(t, err, "orderFills must not error")
			assert.Equal(t, tc.exp, fills, "orderFills should convert each fill")
		})
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

		trades, err := e.TradeHistory(t.Context(), "", time.Time{}, time.Time{}, 0, 0, 0, false, "", "")
		require.NoError(t, err, "TradeHistory must not error")
		if len(trades) == 0 {
			t.Skip("the account has no recent fill to look up")
		}
		fills, err := e.orderFills(t.Context(), trades[0].OrderID)
		require.NoError(t, err, "orderFills must not error")
		assert.NotEmpty(t, fills, "orderFills should return the order's fills")
	})
}

func TestGetActiveOrders(t *testing.T) {
	t.Parallel()
	for _, tc := range openOrderSides {
		for i, sides := range [][]string{{tc.side, "BUY"}, {"BUY", tc.side}} {
			t.Run(fmt.Sprintf("%s order %d", tc.side, i+1), func(t *testing.T) {
				t.Parallel()
				ex := newMockSpotExchange(t, map[string]string{
					"open_orders?symbol=BTC-USD": `[{"orderID":"1","symbol":"BTC-USD","side":"` + sides[0] + `","orderState":"open","orderType":76},{"orderID":"2","symbol":"BTC-USD","side":"` + sides[1] + `","orderState":"open","orderType":76}]`,
					"trade_history?orderID=1":    `[]`,
					"trade_history?orderID=2":    `[]`,
				})
				orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSD()}, Side: order.AnySide, Type: order.AnyType})
				require.ErrorIs(t, err, tc.err, "GetActiveOrders must return the expected error")
				if tc.err != nil {
					return
				}
				require.Len(t, orders, 2, "both orders must be returned")
				assert.Equal(t, tc.exp, orders[i].Side, "Side should be the side BTSE returned")
			})
		}
	}
	t.Run("orders in two markets", func(t *testing.T) {
		t.Parallel()
		replies := map[string]string{
			"open_orders?symbol=BTC-USD": `[{"orderID":"1","clOrderID":"Mine-1","symbol":"BTC-USD","side":"BUY","price":59000,"averageFillPrice":58920,"size":2,"filledSize":0.5,"orderState":"ORDER_PARTIALLY_TRANSACTED","orderType":76,"timestamp":1789618131546},{"orderID":"2","clOrderID":"Mine-2","symbol":"BTC-USD","side":"SELL","price":61000,"averageFillPrice":61050.5,"size":3,"filledSize":1,"orderState":"STATUS_ACTIVE","orderType":80,"timestamp":1789618131547}]`,
			"open_orders?symbol=ETH-USD": `[{"orderID":"3","symbol":"ETH-USD","side":"SELL","price":4000,"size":1,"orderState":"ORDER_INSERTED","orderType":76,"timestamp":1789618131548},{"orderID":"4","symbol":"ETH-USD","side":"SELL","price":4100,"size":2,"filledSize":0.4,"orderState":"STATUS_ACTIVE","orderType":76,"timestamp":1789618131549}]`,
			"trade_history?orderID=1":    `[{"orderId":"1","tradeId":"fill-1","side":"BUY","price":58900,"size":2,"filledSize":0.3,"feeAmount":0.0003,"feeCurrency":"BTC"},{"orderId":"1","tradeId":"fill-2","side":"BUY","price":58950,"size":2,"filledSize":0.2}]`,
			"trade_history?orderID=2":    `[{"orderId":"2","tradeId":"fill-3","side":"SELL","price":61050.5,"size":3,"filledSize":1,"feeAmount":61,"feeCurrency":"USD"}]`,
			"trade_history?orderID=3":    `[]`,
			"trade_history?orderID=4":    `[{"orderId":"4","tradeId":"fill-4","side":"SELL","price":4110,"size":2,"filledSize":0.4}]`,
		}
		btcusd := currency.NewPairWithDelimiter("BTC", "USD", "-")
		exp := order.FilteredOrders{
			{Exchange: e.Name, OrderID: "1", ClientOrderID: "Mine-1", AssetType: asset.Spot, Pair: btcusd, Side: order.Buy, Type: order.Limit, Status: order.PartiallyFilled, Price: 59000, AverageExecutedPrice: 58920, Amount: 2, ExecutedAmount: 0.5, RemainingAmount: 1.5, Date: time.UnixMilli(1789618131546), Trades: []order.TradeHistory{{Exchange: e.Name, TID: "fill-1", Side: order.Buy, Price: 58900, Amount: 0.3, Fee: 0.0003, FeeAsset: "BTC"}, {Exchange: e.Name, TID: "fill-2", Side: order.Buy, Price: 58950, Amount: 0.2}}},
			{Exchange: e.Name, OrderID: "2", ClientOrderID: "Mine-2", AssetType: asset.Spot, Pair: btcusd, Side: order.Sell, Type: order.UnknownType, Status: order.Active, Price: 61000, AverageExecutedPrice: 61050.5, Amount: 3, ExecutedAmount: 1, RemainingAmount: 2, Date: time.UnixMilli(1789618131547), Trades: []order.TradeHistory{{Exchange: e.Name, TID: "fill-3", Side: order.Sell, Price: 61050.5, Amount: 1, Fee: 61, FeeAsset: "USD"}}},
			{Exchange: e.Name, OrderID: "3", AssetType: asset.Spot, Pair: currency.NewPairWithDelimiter("ETH", "USD", "-"), Side: order.Sell, Type: order.Limit, Status: order.New, Price: 4000, Amount: 1, RemainingAmount: 1, Date: time.UnixMilli(1789618131548), Trades: []order.TradeHistory{}},
			{Exchange: e.Name, OrderID: "4", AssetType: asset.Spot, Pair: currency.NewPairWithDelimiter("ETH", "USD", "-"), Side: order.Sell, Type: order.Limit, Status: order.Active, Price: 4100, Amount: 2, ExecutedAmount: 0.4, RemainingAmount: 1.6, Date: time.UnixMilli(1789618131549), Trades: []order.TradeHistory{{Exchange: e.Name, TID: "fill-4", Side: order.Sell, Price: 4110, Amount: 0.4}}},
		}
		req := &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSD(), currency.NewPair(currency.ETH, currency.USD)}, Type: order.AnyType}
		for side, onSide := range map[order.Side]order.FilteredOrders{order.AnySide: exp, order.Sell: exp[1:]} {
			req.Side = side
			orders, err := newMockSpotExchange(t, replies).GetActiveOrders(t.Context(), req)
			require.NoErrorf(t, err, "GetActiveOrders must not error for side %s", side)
			assert.Equalf(t, onSide, orders, "each order on side %s, and no other, should have the details and fills BTSE returned for it", side)
		}
	})
	t.Run("reported spot asset", func(t *testing.T) {
		t.Parallel()
		// GetActiveOrders queries the spot API whatever asset the caller requests
		for _, requested := range []asset.Item{asset.Spot, asset.Futures} {
			t.Run(requested.String()+" request", func(t *testing.T) {
				t.Parallel()
				ex := newMockSpotExchange(t, map[string]string{
					"open_orders?symbol=BTC-USD": `[{"orderID":"1","symbol":"BTC-USD","side":"BUY","orderState":"open","orderType":76},{"orderID":"2","symbol":"BTC-USD","side":"BUY","orderState":"open","orderType":76}]`,
					"trade_history?orderID=1":    `[{"orderId":"1","tradeId":"fill-1","side":"BUY","timestamp":1789618131546}]`,
					"trade_history?orderID=2":    `[]`,
				})
				sharedtestvalues.SetupCurrencyPairsForExchangeAsset(t, ex, asset.Spot, currency.NewBTCUSD())
				orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: requested, Pairs: currency.Pairs{currency.NewBTCUSD()}, Side: order.AnySide, Type: order.AnyType})
				require.NoError(t, err, "active orders must remain readable")
				require.Len(t, orders, 2, "the wrapper must return both active orders")
				for i := range orders {
					assert.Equalf(t, asset.Spot, orders[i].AssetType, "active order %s should identify its actual spot endpoint", orders[i].OrderID)
				}
				assert.Len(t, orders[0].Trades, 1, "asset classification should retain fills")
				assert.Empty(t, orders[1].Trades, "an unfilled order should have no fills")
			})
		}
	})
	for name, pairs := range map[string]currency.Pairs{
		"failed order request":       {currency.NewBTCUSD()},
		"failed first order request": {currency.NewBTCUSD(), currency.NewPair(currency.ETH, currency.USD)},
		"failed last order request":  {currency.NewPair(currency.ETH, currency.USD), currency.NewBTCUSD()},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := newMockSpotExchange(t, map[string]string{"open_orders?symbol=BTC-USD": "", "open_orders?symbol=ETH-USD": `[]`})
			_, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: pairs, Side: order.AnySide, Type: order.AnyType})
			assert.ErrorIs(t, err, standin.ErrNoReply, "GetActiveOrders should return the error")
		})
	}
	t.Run("fills that cannot be read", func(t *testing.T) {
		t.Parallel()
		ex := newMockSpotExchange(t, map[string]string{
			"open_orders?symbol=BTC-USD": `[{"orderID":"1","symbol":"BTC-USD","side":"BUY","orderState":"STATUS_ACTIVE"},{"orderID":"2","symbol":"BTC-USD","side":"BUY","orderState":"STATUS_ACTIVE"},{"orderID":"3","symbol":"BTC-USD","side":"BUY","orderState":"STATUS_ACTIVE"}]`,
			"trade_history?orderID=1":    "",
			"trade_history?orderID=2":    `[{"orderId":"2","tradeId":"fill-1","side":"NEITHER"}]`,
			"trade_history?orderID=3":    `[{"orderId":"3","tradeId":"fill-2","side":"BUY"}]`,
		})
		orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSD()}, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetActiveOrders must not error")
		require.Len(t, orders, 3, "every open order must be returned")
		assert.Empty(t, orders[0].Trades, "an order whose fills request fails should have no fills")
		assert.Empty(t, orders[1].Trades, "an order with an unknown fill side should have no fills")
		assert.Len(t, orders[2].Trades, 1, "the next order should have its fills")
	})
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

		getOrdersRequest := order.MultiOrderRequest{
			Pairs: []currency.Pair{
				{
					Delimiter: "-",
					Base:      currency.BTC,
					Quote:     currency.USD,
				},
				{
					Delimiter: "-",
					Base:      currency.XRP,
					Quote:     currency.USD,
				},
			},
			Type:      order.AnyType,
			AssetType: asset.Spot,
			Side:      order.AnySide,
		}

		_, err := e.GetActiveOrders(t.Context(), &getOrdersRequest)
		assert.NoError(t, err, "GetActiveOrders should not error")
	})
}

func TestGetOrderHistory(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	getOrdersRequest := order.MultiOrderRequest{
		Type:      order.AnyType,
		AssetType: asset.Spot,
		Side:      order.AnySide,
	}
	_, err := e.GetOrderHistory(t.Context(), &getOrdersRequest)
	assert.NoError(t, err, "GetOrderHistory should not error")
}

func TestTradeHistory(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err := e.TradeHistory(t.Context(), "", time.Time{}, time.Time{}, 0, 0, 0, false, "", "")
	assert.NoError(t, err, "TradeHistory should not error")
}

func TestFormatWithdrawPermissions(t *testing.T) {
	t.Parallel()
	assert.Equal(t, exchange.NoAPIWithdrawalMethodsText, e.FormatWithdrawPermissions(), "FormatWithdrawPermissions should return correct format")
}

func TestGetFeeByTypeOfflineTradeFee(t *testing.T) {
	feeBuilder := &exchange.FeeBuilder{
		FeeType:       exchange.CryptocurrencyTradeFee,
		Pair:          spotPair,
		IsMaker:       true,
		Amount:        1,
		PurchasePrice: 1000,
	}

	_, err := e.GetFeeByType(t.Context(), feeBuilder)
	assert.NoError(t, err, "GetFeeByType should not error")
	if !sharedtestvalues.AreAPICredentialsSet(e) {
		assert.Equal(t, exchange.OfflineTradeFee, feeBuilder.FeeType, "FeeBuilder should give offline trade fee type")
	} else {
		assert.Equal(t, exchange.CryptocurrencyTradeFee, feeBuilder.FeeType, "FeeBuilder should give crypto trade fee type")
	}
}

func TestGetFee(t *testing.T) {
	t.Parallel()

	feeBuilder := &exchange.FeeBuilder{
		FeeType:       exchange.CryptocurrencyTradeFee,
		Pair:          spotPair,
		IsMaker:       true,
		Amount:        1,
		PurchasePrice: 1000,
	}

	_, err := e.GetFee(t.Context(), feeBuilder)
	assert.NoError(t, err, "fee builuder should not error for maker")

	feeBuilder.IsMaker = false
	_, err = e.GetFee(t.Context(), feeBuilder)
	assert.NoError(t, err, "fee builuder should not error for taker")

	feeBuilder.FeeType = exchange.CryptocurrencyWithdrawalFee
	_, err = e.GetFee(t.Context(), feeBuilder)
	assert.NoError(t, err, "fee builuder should not error for withdrawal")

	feeBuilder.Pair.Base = currency.USDT
	_, err = e.GetFee(t.Context(), feeBuilder)
	assert.NoError(t, err, "fee builuder should not error for USDT")

	feeBuilder.FeeType = exchange.InternationalBankDepositFee
	_, err = e.GetFee(t.Context(), feeBuilder)
	assert.NoError(t, err, "fee builuder should not error for International deposits")

	feeBuilder.Amount = 1000000
	_, err = e.GetFee(t.Context(), feeBuilder)
	assert.NoError(t, err, "fee builuder should not error for a squillion")

	feeBuilder.FeeType = exchange.InternationalBankWithdrawalFee
	_, err = e.GetFee(t.Context(), feeBuilder)
	assert.NoError(t, err, "fee builuder should not error for International withdrawals")

	feeBuilder.Amount = 1000
	_, err = e.GetFee(t.Context(), feeBuilder)
	assert.NoError(t, err, "fee builuder should not error for a fraction of a squillion")
}

func TestSubmitOrder(t *testing.T) {
	t.Parallel()
	t.Run("client order identifier on the wire", func(t *testing.T) {
		t.Parallel()
		h := newMockSpotExchange(t, map[string]string{
			`POST order {"clOrderID":"4242","price":100,"side":"BUY","size":1,"symbol":"BTC-USD","time_in_force":"GTC","type":"LIMIT"}`: `[{"orderID":"server-order"}]`,
		})
		submission := &order.Submit{Exchange: h.Name, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 100, Amount: 1, ClientID: "account", ClientOrderID: "4242"}
		response, err := h.SubmitOrder(t.Context(), submission)
		require.NoError(t, err, "order must accept the dedicated client order ID")
		assert.Equal(t, "server-order", response.OrderID, "OrderID should be BTSE's")
		assert.Equal(t, "4242", response.ClientOrderID, "response should retain the client order ID")
		assert.Equal(t, "account", submission.ClientID, "submission should retain its account identifier")
	})

	limit := order.Submit{Exchange: e.Name, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: order.Sell, Type: order.Limit, Price: 100, Amount: 1}
	t.Run("trigger price below zero", func(t *testing.T) {
		t.Parallel()
		ex := newMockSpotExchange(t, map[string]string{
			`POST order {"price":100,"side":"SELL","size":1,"symbol":"BTC-USD","time_in_force":"GTC","triggerPrice":-7,"type":"LIMIT"}`: `[{"orderID":"1"}]`,
		})
		submission := limit
		submission.TriggerPrice = -7
		response, err := ex.SubmitOrder(t.Context(), &submission)
		require.NoError(t, err, "SubmitOrder must send the trigger price for BTSE to refuse")
		assert.Equal(t, "1", response.OrderID, "OrderID should be BTSE's")
	})
	t.Run("price that is not a number", func(t *testing.T) {
		t.Parallel()
		submission := limit
		submission.Price = math.NaN()
		_, err := newMockSpotExchange(t, nil).SubmitOrder(t.Context(), &submission)
		assert.ErrorContains(t, err, "unsupported value", "SubmitOrder should return an error without sending the order")
	})
	t.Run("order that times out", func(t *testing.T) {
		t.Parallel()
		ex := newMockSpotExchange(t, nil)
		require.NoError(t, ex.SetHTTPClient(standin.Client(standin.TimeoutOnce(t))), "SetHTTPClient must not error")
		submission := limit
		_, err := ex.SubmitOrder(t.Context(), &submission)
		assert.ErrorIs(t, err, context.DeadlineExceeded, "SubmitOrder should return the timeout")
	})

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		submission := limit
		submission.Side, submission.Price = order.Buy, 1
		response, err := e.SubmitOrder(t.Context(), &submission)
		require.NoError(t, err, "SubmitOrder must not error")
		assert.Equal(t, order.New, response.Status, "Status should be New")
	})
}

func TestCancelAllAfter(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)

	err := e.CancelAllAfter(t.Context(), 1)
	assert.NoError(t, err, "CancelAllAfter should not error")
}

func TestOrderCancelError(t *testing.T) {
	t.Parallel()
	assert.NoError(t, (&Order{OrderID: "1", Status: orderCancelled, Message: "done"}).cancelError(), "a cancelled order should have no error")
	for _, status := range []int64{-1, 0, orderInserted, 4, 5, 7, 15, 16, 17, 20} {
		t.Run(fmt.Sprintf("status %d", status), func(t *testing.T) {
			t.Parallel()
			err := (&Order{OrderID: "1", Status: status, Message: "try again"}).cancelError()
			require.ErrorIs(t, err, order.ErrCancelFailed, "an order in any other status must have an error")
			assert.ErrorContains(t, err, fmt.Sprintf(`order ID 1 has status %d, message "try again"`, status), "the error should say what BTSE answered")
		})
	}
}

func TestCancelExchangeOrder(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, orderID, clientOrderID, reply string
		err                                 error
	}{
		{name: "order with a client order ID", orderID: "Order-1", clientOrderID: "shared", reply: `[{"orderID":"Order-1","clOrderID":"shared","symbol":"BTC-USD","status":6}]`},
		{name: "order without a client order ID", orderID: "Order-1", reply: `[{"orderID":"Order-1","symbol":"BTC-USD","status":6}]`},
		{name: "order whose client order ID is not given", orderID: "Order-1", reply: `[{"orderID":"Order-1","clOrderID":"shared","symbol":"BTC-USD","status":6}]`},
		{name: "cancelled half of an OCO order", orderID: "Order-1", reply: `[{"orderID":"Order-1","status":6},{"orderID":"Order-2","status":17}]`},
		{name: "cancelled half of an OCO order, named second", orderID: "Order-1", reply: `[{"orderID":"Order-2","status":17},{"orderID":"Order-1","status":6}]`},
		{name: "half of an OCO order whose other half is cancelled", orderID: "Order-1", reply: `[{"orderID":"Order-2","status":6},{"orderID":"Order-1","status":17}]`, err: order.ErrCancelFailed},
		{name: "order that is not found", orderID: "Order-1", reply: `[{"orderID":"Order-1","status":16}]`, err: order.ErrCancelFailed},
		{name: "reply without an order", orderID: "Order-1", reply: `[]`, err: order.ErrCancelFailed},
		{name: "reply about another order", orderID: "Order-1", reply: `[{"orderID":"Order-2","status":6}]`, err: order.ErrCancelFailed},
		{name: "reply that does not decode", orderID: "Order-1", reply: `[{"orderID":"Order-1","status":6},{"orderID":"Order-2","status":"6"}]`, err: request.ErrAuthRequestFailed},
		{name: "failed request with a client order ID", orderID: "Order-1", clientOrderID: "shared", err: standin.ErrNoReply},
		{name: "failed request without a client order ID", orderID: "Order-1", err: standin.ErrNoReply},
		{name: "client order ID alone", clientOrderID: "shared", err: order.ErrOrderIDNotSet},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newMockSpotExchange(t, map[string]string{"DELETE order?orderID=Order-1&symbol=BTC-USD": tc.reply})
			err := ex.CancelOrder(t.Context(), &order.Cancel{OrderID: tc.orderID, ClientOrderID: tc.clientOrderID, ClientID: "client", AccountID: "account", Pair: currency.NewBTCUSD(), AssetType: asset.Spot})
			assert.ErrorIs(t, err, tc.err, "CancelOrder should return the expected error")
		})
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)

		err := e.CancelOrder(t.Context(), &order.Cancel{OrderID: "b334ecef-2b42-4998-b8a4-b6b14f6d2671", Pair: spotPair, AssetType: asset.Spot})
		assert.Error(t, err, "CancelOrder should error when the account does not have the order")
	})
}

func TestCancelOrder(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)

	// TODO: Place an order to make sure we can cancel it
	_, err := e.CancelExistingOrder(t.Context(), "", spotPair.String(), "")
	assert.NoError(t, err, "CancelExistingOrder should not error")
}

func TestCancelAllExchangeOrders(t *testing.T) {
	t.Parallel()

	const openOrders = `[{"orderID":"buy-1","clOrderID":"Mine-1","symbol":"BTC-USD","side":"BUY"},{"orderID":"sell-1","clOrderID":"Mine-2","symbol":"BTC-USD","side":"SELL"},{"orderID":"sell-2","symbol":"BTC-USD","side":"SELL"},{"orderID":"buy-2","symbol":"BTC-USD","side":"BUY","orderType":80,"triggerOrder":true},{"symbol":"BTC-USD","side":"BUY"},{"symbol":"BTC-USD","side":"SELL"},{"orderID":"buy-3","symbol":"BTC-USD","side":"BUY"},{"orderID":"sell-3","symbol":"BTC-USD","side":"SELL"}]`
	for _, tc := range []struct {
		sides   []order.Side
		replies map[string]string
		exp     map[string]string
	}{
		{
			sides:   []order.Side{order.UnknownSide, order.AnySide},
			replies: map[string]string{"DELETE order?symbol=BTC-USD": `[{"orderID":"buy-1","side":"BUY","status":6},{"orderID":"sell-1","side":"SELL","status":16,"message":"gone"},{"orderID":"buy-2","side":"BUY","status":6}]`},
			exp:     map[string]string{"buy-1": "CANCELLED", "sell-1": `cancel order failed: order ID sell-1 has status 16, message "gone"`, "buy-2": "CANCELLED"},
		},
		{
			sides: []order.Side{order.Buy, order.Bid, order.Long},
			replies: map[string]string{
				"open_orders?symbol=BTC-USD":                openOrders,
				"DELETE order?orderID=buy-1&symbol=BTC-USD": `[{"orderID":"buy-1","side":"BUY","status":17,"message":"busy"}]`,
				"DELETE order?orderID=buy-2&symbol=BTC-USD": `[{"orderID":"buy-2","side":"BUY","status":6},{"orderID":"buy-3","side":"BUY","status":6}]`,
			},
			exp: map[string]string{"buy-1": `cancel order failed: order ID buy-1 has status 17, message "busy"`, "buy-2": "CANCELLED", "buy-3": "CANCELLED"},
		},
		{
			sides: []order.Side{order.Sell, order.Ask, order.Short},
			replies: map[string]string{
				"open_orders?symbol=BTC-USD":                 openOrders,
				"DELETE order?orderID=sell-1&symbol=BTC-USD": `[]`,
				"DELETE order?orderID=sell-2&symbol=BTC-USD": `[{"orderID":"sell-3","side":"SELL","status":17,"message":"busy"},{"orderID":"sell-2","side":"SELL","status":6}]`,
				"DELETE order?orderID=sell-3&symbol=BTC-USD": `[{"orderID":"sell-3","side":"SELL","status":6}]`,
			},
			exp: map[string]string{"sell-1": "not confirmed as cancelled", "sell-2": "CANCELLED", "sell-3": "CANCELLED"},
		},
	} {
		for _, side := range tc.sides {
			t.Run(side.String(), func(t *testing.T) {
				t.Parallel()
				resp, err := newMockSpotExchange(t, tc.replies).CancelAllOrders(t.Context(), &order.Cancel{Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: side})
				require.NoError(t, err, "CancelAllOrders must not error")
				assert.Equal(t, tc.exp, resp.Status, "each order on the side, and no other, should have its own result")
			})
		}
	}

	t.Run("cancellation that fails", func(t *testing.T) {
		t.Parallel()
		resp, err := newMockSpotExchange(t, map[string]string{
			"open_orders?symbol=ETH-USD":                `[{"orderID":"buy-1","side":"BUY"},{"orderID":"buy-2","side":"BUY"},{"orderID":"buy-3","side":"BUY"}]`,
			"DELETE order?orderID=buy-1&symbol=ETH-USD": "",
			"DELETE order?orderID=buy-2&symbol=ETH-USD": `[{"orderID":"buy-3","status":17},{"orderID":"buy-2","status":"6"}]`,
			"DELETE order?orderID=buy-3&symbol=ETH-USD": `[{"orderID":"buy-3","status":6}]`,
		}).CancelAllOrders(t.Context(), &order.Cancel{Pair: currency.NewPair(currency.ETH, currency.USD), AssetType: asset.Spot, Side: order.Buy})
		require.NoError(t, err, "CancelAllOrders must not error")
		assert.Contains(t, resp.Status["buy-1"], standin.ErrNoReply.Error(), "the order should have its request's error")
		assert.Contains(t, resp.Status["buy-2"], request.ErrAuthRequestFailed.Error(), "the order should have the error of a reply that does not decode")
		assert.Equal(t, "CANCELLED", resp.Status["buy-3"], "the last order should have the result of its own cancellation")
	})

	for _, tc := range []struct {
		name         string
		cancellation *order.Cancel
		replies      map[string]string
		err          error
	}{
		{name: "no cancellation", err: order.ErrCancelOrderIsNil},
		{name: "side that both buys and sells", cancellation: &order.Cancel{Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: order.Buy | order.Sell}, err: order.ErrSideIsInvalid},
		{name: "no pair", cancellation: &order.Cancel{AssetType: asset.Spot}, err: currency.ErrCurrencyPairEmpty},
		{name: "failed cancellation of both sides", cancellation: &order.Cancel{Pair: currency.NewBTCUSD(), AssetType: asset.Spot}, replies: map[string]string{"DELETE order?symbol=BTC-USD": ""}, err: standin.ErrNoReply},
		{name: "reply for both sides that does not decode", cancellation: &order.Cancel{Pair: currency.NewBTCUSD(), AssetType: asset.Spot}, replies: map[string]string{"DELETE order?symbol=BTC-USD": `[{"orderID":"buy-1","status":6},{"orderID":"sell-1","status":"6"}]`}, err: request.ErrAuthRequestFailed},
		{name: "no orders on either side", cancellation: &order.Cancel{Pair: currency.NewBTCUSD(), AssetType: asset.Spot}, replies: map[string]string{"DELETE order?symbol=BTC-USD": "[]"}},
		{name: "no open orders", cancellation: &order.Cancel{Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: order.Buy}, replies: map[string]string{"open_orders?symbol=BTC-USD": "[]"}},
		{name: "failed order list", cancellation: &order.Cancel{Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: order.Buy}, replies: map[string]string{"open_orders?symbol=BTC-USD": ""}, err: standin.ErrNoReply},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp, err := newMockSpotExchange(t, tc.replies).CancelAllOrders(t.Context(), tc.cancellation)
			assert.ErrorIs(t, err, tc.err, "CancelAllOrders should return the expected error")
			assert.Empty(t, resp.Status, "no order should have a result")
		})
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		resp, err := e.CancelAllOrders(t.Context(), &order.Cancel{Pair: spotPair, AssetType: asset.Spot})
		require.NoError(t, err, "CancelAllOrders must not error")
		for id, status := range resp.Status {
			assert.Equalf(t, order.Cancelled.String(), status, "order %s should be cancelled", id)
		}
	})
}

func TestWsOrderbook(t *testing.T) {
	t.Parallel()
	pressXToJSON := []byte(`{"topic":"orderBookL2Api:BTC-USD_0","data":{"buyQuote":[{"price":"9272.0","size":"0.077"},{"price":"9271.0","size":"1.122"},{"price":"9270.0","size":"2.548"},{"price":"9267.5","size":"1.015"},{"price":"9265.5","size":"0.930"},{"price":"9265.0","size":"0.475"},{"price":"9264.5","size":"2.216"},{"price":"9264.0","size":"9.709"},{"price":"9263.5","size":"3.667"},{"price":"9263.0","size":"8.481"},{"price":"9262.5","size":"7.660"},{"price":"9262.0","size":"9.689"},{"price":"9261.5","size":"4.213"},{"price":"9261.0","size":"1.491"},{"price":"9260.5","size":"6.264"},{"price":"9260.0","size":"1.690"},{"price":"9259.5","size":"5.718"},{"price":"9259.0","size":"2.706"},{"price":"9258.5","size":"0.192"},{"price":"9258.0","size":"1.592"},{"price":"9257.5","size":"1.749"},{"price":"9257.0","size":"8.104"},{"price":"9256.0","size":"0.161"},{"price":"9252.0","size":"1.544"},{"price":"9249.5","size":"1.462"},{"price":"9247.5","size":"1.833"},{"price":"9247.0","size":"0.168"},{"price":"9245.5","size":"1.941"},{"price":"9244.0","size":"1.423"},{"price":"9243.5","size":"0.175"}],"currency":"USD","sellQuote":[{"price":"9303.5","size":"1.839"},{"price":"9303.0","size":"2.067"},{"price":"9302.0","size":"0.117"},{"price":"9298.5","size":"1.569"},{"price":"9297.0","size":"1.527"},{"price":"9295.0","size":"0.184"},{"price":"9294.0","size":"1.785"},{"price":"9289.0","size":"1.673"},{"price":"9287.5","size":"4.194"},{"price":"9287.0","size":"6.622"},{"price":"9286.5","size":"2.147"},{"price":"9286.0","size":"3.348"},{"price":"9285.5","size":"5.655"},{"price":"9285.0","size":"10.423"},{"price":"9284.5","size":"6.233"},{"price":"9284.0","size":"8.860"},{"price":"9283.5","size":"9.441"},{"price":"9283.0","size":"3.455"},{"price":"9282.5","size":"11.033"},{"price":"9282.0","size":"11.471"},{"price":"9281.5","size":"4.742"},{"price":"9281.0","size":"14.789"},{"price":"9280.5","size":"11.117"},{"price":"9280.0","size":"0.807"},{"price":"9279.5","size":"1.651"},{"price":"9279.0","size":"0.244"},{"price":"9278.5","size":"0.533"},{"price":"9277.0","size":"1.447"},{"price":"9273.0","size":"1.976"},{"price":"9272.5","size":"0.093"}]}}`)
	err := e.wsHandleData(t.Context(), pressXToJSON)
	assert.NoError(t, err, "wsHandleData orderBookL2Api should not error")
	// TODO: Meaningful test of data parsing
}

func TestWSTrades(t *testing.T) {
	t.Parallel()

	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "Setup Instance must not error")
	testexch.FixtureToDataHandler(t, "testdata/wsAllTrades.jsonl", e.wsHandleData)
	e.Websocket.DataHandler.Close()

	exp := []trade.Data{
		{
			Exchange:     e.Name,
			CurrencyPair: spotPair,
			Timestamp:    time.UnixMilli(1741836562893).UTC(),
			Price:        83894.01,
			Amount:       0.00067,
			Side:         order.Buy,
			TID:          "74040596",
			AssetType:    asset.Spot,
		},
		{
			Exchange:     e.Name,
			CurrencyPair: spotPair,
			Timestamp:    time.UnixMilli(1741836562687).UTC(),
			Price:        83894.87,
			Amount:       0.0035,
			Side:         order.Sell,
			TID:          "74040529",
			AssetType:    asset.Spot,
		},
	}
	require.Len(t, e.Websocket.DataHandler.C, 2, "Must see the correct number of trades")
	for resp := range e.Websocket.DataHandler.C {
		switch v := resp.Data.(type) {
		case trade.Data:
			i := 1 - len(e.Websocket.DataHandler.C)
			require.Equalf(t, exp[i], v, "Trade [%d] must be correct", i)
		case error:
			t.Error(v)
		default:
			t.Errorf("Unexpected type in DataHandler: %T(%s)", v, v)
		}
	}
}

func TestWsOrderNotification(t *testing.T) {
	t.Parallel()
	status := []string{"ORDER_INSERTED", "ORDER_CANCELLED", "TRIGGER_INSERTED", "ORDER_FULL_TRANSACTED", "ORDER_PARTIALLY_TRANSACTED", "INSUFFICIENT_BALANCE", "TRIGGER_ACTIVATED", "MARKET_UNAVAILABLE"}
	for i := range status {
		pressXToJSON := []byte(`{"topic": "notificationApi","data": [{"symbol": "BTC-USD","orderID": "1234","orderMode": "MODE_BUY","orderType": "TYPE_LIMIT","price": "1","size": "1","status": "` + status[i] + `","timestamp": "1580349090693","type": "STOP","triggerPrice": "1"}]}`)
		err := e.wsHandleData(t.Context(), pressXToJSON)
		assert.NoErrorf(t, err, "wsHandleData notificationApi should not error on %s", status[i])
		// TODO: Meaningful test of data parsing
	}
}

func TestStatusToStandardStatus(t *testing.T) {
	type TestCases struct {
		Case   string
		Result order.Status
	}
	testCases := []*TestCases{
		{Case: "ORDER_INSERTED", Result: order.New},
		{Case: "TRIGGER_INSERTED", Result: order.New},
		{Case: "ORDER_CANCELLED", Result: order.Cancelled},
		{Case: "ORDER_FULL_TRANSACTED", Result: order.Filled},
		{Case: "ORDER_PARTIALLY_TRANSACTED", Result: order.PartiallyFilled},
		{Case: "TRIGGER_ACTIVATED", Result: order.Active},
		{Case: "INSUFFICIENT_BALANCE", Result: order.InsufficientBalance},
		{Case: "MARKET_UNAVAILABLE", Result: order.MarketUnavailable},
		{Case: "LOL", Result: order.UnknownStatus},
	}
	for _, tt := range testCases {
		result, err := stringToOrderStatus(tt.Case)
		if tt.Result != order.UnknownStatus {
			assert.NoErrorf(t, err, "stringToOrderStatus should not error for %s", tt.Case)
		}
		assert.Equalf(t, tt.Result, result, "stringToOrderStatus should return correct value for %s", tt.Case)
	}
}

func TestFetchTradablePairs(t *testing.T) {
	t.Parallel()
	assets := e.GetAssetTypes(false)
	for i := range assets {
		data, err := e.FetchTradablePairs(t.Context(), assets[i])
		assert.NoErrorf(t, err, "FetchTradablePairs should not error for %s", assets[i])
		assert.NotEmpty(t, data, "FetchTradablePairs should return some pairs")
	}
}

func TestMatchType(t *testing.T) {
	t.Parallel()
	ret := matchType(1, order.AnyType)
	assert.True(t, ret, "matchType should match AnyType")

	ret = matchType(76, order.Market)
	assert.False(t, ret, "matchType should not false positive")

	ret = matchType(76, order.Limit)
	assert.True(t, ret, "matchType should match")

	ret = matchType(77, order.Market)
	assert.True(t, ret, "matchType should match")
}

func TestUpdateOrderExecutionLimits(t *testing.T) {
	t.Parallel()
	testexch.UpdatePairsOnce(t, e)
	for _, a := range e.GetAssetTypes(false) {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			require.NoError(t, e.UpdateOrderExecutionLimits(t.Context(), a), "UpdateOrderExecutionLimits must not error")
			pairs, err := e.CurrencyPairs.GetPairs(a, true)
			require.NoError(t, err, "GetPairs must not error")
			for _, p := range pairs {
				l, err := e.GetOrderExecutionLimits(a, p)
				require.NoError(t, err, "GetOrderExecutionLimits must not error")
				assert.Positive(t, l.MinimumBaseAmount, "MinimumBaseAmount should be positive")
				assert.Positive(t, l.MaximumBaseAmount, "MaximumBaseAmount should be positive")
				assert.Positive(t, l.AmountStepIncrementSize, "AmountStepIncrementSize should be positive")
				assert.Positive(t, l.MinPrice, "MinPrice should be positive")
				assert.Positive(t, l.PriceStepIncrementSize, "PriceStepIncrementSize should be positive")
			}
		})
	}
	t.Run("unsupported asset", func(t *testing.T) {
		t.Parallel()
		require.ErrorIs(t, e.UpdateOrderExecutionLimits(t.Context(), asset.Binary), asset.ErrNotSupported)
	})
}

func TestGetRecentTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetRecentTrades(t.Context(), spotPair, asset.Spot)
	assert.NoError(t, err, "GetRecentTrades Should not error")

	_, err = e.GetRecentTrades(t.Context(), futuresPair, asset.Futures)
	assert.NoError(t, err, "GetRecentTrades Should not error")
}

func TestGetHistoricTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetHistoricTrades(t.Context(), spotPair, asset.Spot, time.Now().Add(-time.Minute), time.Now())
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetHistoricTrades should not be supported")
}

func TestOrderbookFilter(t *testing.T) {
	t.Parallel()
	assert.True(t, e.orderbookFilter(0, 1), "orderbookFilter should return correctly")
	assert.True(t, e.orderbookFilter(1, 0), "orderbookFilter should return correctly")
	assert.True(t, e.orderbookFilter(0, 0), "orderbookFilter should return correctly")
	assert.False(t, e.orderbookFilter(1, 1), "orderbookFilter should return correctly")
}

func TestWsLogin(t *testing.T) {
	t.Parallel()
	data := []byte(`{"event":"login","success":true}`)
	err := e.wsHandleData(t.Context(), data)
	assert.NoError(t, err, "wsHandleData login should not error")
	assert.True(t, e.Websocket.CanUseAuthenticatedEndpoints(), "CanUseAuthenticatedEndpoints should be true after login")

	data = []byte(`{"event":"login","success":false}`)
	err = e.wsHandleData(t.Context(), data)
	assert.NoError(t, err, "wsHandleData login should not error")
	assert.False(t, e.Websocket.CanUseAuthenticatedEndpoints(), "CanUseAuthenticatedEndpoints should be false failed login")
}

func TestWsSubscription(t *testing.T) {
	t.Parallel()
	data := []byte(`{"event":"subscribe","channel":["orderBookL2Api:SFI-ETH_0","tradeHistory:SFI-ETH"]}`)
	err := e.wsHandleData(t.Context(), data)
	assert.NoError(t, err, "wsHandleData subscribe should not error")
}

func TestWsUnexpectedData(t *testing.T) {
	t.Parallel()
	data := []byte(`{}`)
	err := e.wsHandleData(t.Context(), data)
	assert.ErrorContains(t, err, websocket.UnhandledMessage, "wsHandleData should error on empty message")
}

func TestGetFuturesContractDetails(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesContractDetails(t.Context(), asset.Margin)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "GetFuturesContractDetails should error correctly on Margin")

	_, err = e.GetFuturesContractDetails(t.Context(), asset.Futures)
	assert.NoError(t, err, "GetFuturesContractDetails should not error on Futures")
}

func TestGetLatestFundingRates(t *testing.T) {
	t.Parallel()
	_, err := e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{
		Asset:                asset.USDTMarginedFutures,
		Pair:                 currency.NewBTCUSDT(),
		IncludePredictedRate: true,
	})
	assert.ErrorIs(t, err, asset.ErrNotSupported, "GetLatestFundingRates should error on Margin")

	_, err = e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{
		Asset: asset.Futures,
	})
	assert.NoError(t, err, "GetLatestFundingRates should not error on futures")

	_, err = e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{
		Asset: asset.Futures,
		Pair:  futuresPair,
	})
	assert.NoError(t, err, "GetLatestFundingRates should not error on futures")
}

func TestIsPerpetualFutureCurrency(t *testing.T) {
	t.Parallel()
	isPerp, err := e.IsPerpetualFutureCurrency(asset.CoinMarginedFutures, currency.NewBTCUSD())
	assert.NoError(t, err, "IsPerpetualFutureCurrency should not error")
	assert.False(t, isPerp, "IsPerpetualFutureCurrency should return true for a Margin pair")

	isPerp, err = e.IsPerpetualFutureCurrency(asset.Futures, futuresPair)
	assert.NoError(t, err, "IsPerpetualFutureCurrency should not error")
	assert.True(t, isPerp, "IsPerpetualFutureCurrency should return true for a futures pair")

	isPerp, err = e.IsPerpetualFutureCurrency(asset.Futures, spotPair)
	assert.NoError(t, err, "IsPerpetualFutureCurrency should not error")
	assert.False(t, isPerp, "IsPerpetualFutureCurrency should return false for a spot pair")
}

func TestGetOpenInterest(t *testing.T) {
	t.Parallel()
	r := e.Requester
	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "Test exchange Setup must not error")
	testexch.UpdatePairsOnce(t, e)
	e.Requester = r
	cp1 := currency.NewPair(currency.BTC, currency.PFC)
	cp2 := currency.NewPair(currency.ETH, currency.PFC)
	sharedtestvalues.SetupCurrencyPairsForExchangeAsset(t, e, asset.Futures, futuresPair, cp1, cp2)

	resp, err := e.GetOpenInterest(t.Context(), key.PairAsset{
		Base:  cp1.Base.Item,
		Quote: cp1.Quote.Item,
		Asset: asset.Futures,
	})
	assert.NoError(t, err)
	assert.NotEmpty(t, resp)

	resp, err = e.GetOpenInterest(t.Context(),
		key.PairAsset{
			Base:  cp1.Base.Item,
			Quote: cp1.Quote.Item,
			Asset: asset.Futures,
		},
		key.PairAsset{
			Base:  cp2.Base.Item,
			Quote: cp2.Quote.Item,
			Asset: asset.Futures,
		})
	assert.NoError(t, err)
	assert.NotEmpty(t, resp)

	resp, err = e.GetOpenInterest(t.Context())
	assert.NoError(t, err)
	assert.NotEmpty(t, resp)

	_, err = e.GetOpenInterest(t.Context(), key.PairAsset{
		Base:  currency.BTC.Item,
		Quote: currency.USDT.Item,
		Asset: asset.Spot,
	})
	assert.ErrorIs(t, err, asset.ErrNotSupported)
}

func TestGetCurrencyTradeURL(t *testing.T) {
	t.Parallel()
	testexch.UpdatePairsOnce(t, e)
	for _, a := range e.GetAssetTypes(false) {
		pairs, err := e.CurrencyPairs.GetPairs(a, false)
		require.NoErrorf(t, err, "cannot get pairs for %s", a)
		require.NotEmptyf(t, pairs, "no pairs for %s", a)
		resp, err := e.GetCurrencyTradeURL(t.Context(), a, pairs[0])
		require.NoError(t, err)
		assert.NotEmpty(t, resp)
	}
}

// TestStripExponent exercises StripExponent
func TestStripExponent(t *testing.T) {
	t.Parallel()
	s, err := (&MarketPair{Symbol: "BTC-ETH"}).StripExponent()
	assert.NoError(t, err, "Should not error on a symbol without exponent")
	assert.Empty(t, s, "Should return an empty symbol without exponent")

	for _, p := range []string{"B", "M", "K"} {
		s, err = (&MarketPair{Symbol: p + "_BTC-ETH"}).StripExponent()
		assert.NoError(t, err, "Should not error on a symbol with exponent")
		assert.Equal(t, "BTC-ETH", s, "Should return the symbol without the exponent")
	}

	_, err = (&MarketPair{Symbol: "Z_BTC-ETH"}).StripExponent()
	assert.ErrorIs(t, err, errInvalidPairSymbol, "Should error on a symbol with unknown exponent")

	_, err = (&MarketPair{Symbol: "M_BTC_ETH"}).StripExponent()
	assert.ErrorIs(t, err, errInvalidPairSymbol, "Should error on a symbol with too many underscores")
}

func TestMarketPair(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		symbol         string
		base           currency.Code
		futures        bool
		expectedErr    error
		expectedSymbol string
	}{
		{symbol: "RUNEPFC", base: currency.RUNE, futures: true, expectedSymbol: "RUNEPFC"},
		{symbol: "TRUMPPFC", base: currency.NewCode("TRUMPSOL"), futures: true, expectedSymbol: "TRUMPPFC"},
		{symbol: "BTCUSD", base: currency.NewCode("NAUGHTYBASE"), futures: true, expectedErr: errInvalidPairSymbol},
		{symbol: "NAUGHTYSYMBOL", base: currency.BTC, expectedErr: errInvalidPairSymbol},
		{symbol: "BTC-USD", base: currency.BTC, expectedSymbol: "BTCUSD"},
	} {
		mp := MarketPair{Symbol: tt.symbol, Base: tt.base, Quote: currency.USD, Futures: tt.futures}
		p, err := mp.Pair()
		assert.ErrorIs(t, err, tt.expectedErr, "Pair should not error")
		assert.Equal(t, tt.expectedSymbol, p.String(), "Pair should return the expected symbol")
	}
}

func TestGenerateSubscriptions(t *testing.T) {
	t.Parallel()

	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "Test instance Setup must not error")

	exp := subscription.List{
		{Channel: subscription.AllTradesChannel, QualifiedChannel: "tradeHistoryApi:BTC-USD", Asset: asset.Spot, Pairs: currency.Pairs{spotPair}},
		{Channel: subscription.MyTradesChannel, QualifiedChannel: "notificationApi"},
	}

	e.Websocket.SetCanUseAuthenticatedEndpoints(true)
	subs, err := e.generateSubscriptions(t.Context())
	require.NoError(t, err, "generateSubscriptions must not error")
	testsubs.EqualLists(t, exp, subs)

	_, err = subscription.List{{Channel: subscription.OrderbookChannel}}.ExpandTemplates(e)
	assert.ErrorContains(t, err, "Channel not supported", "Sub template should error on unsupported channels")
}
