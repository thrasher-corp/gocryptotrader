package binanceus

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	testutils "github.com/thrasher-corp/gocryptotrader/internal/testing/utils"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestGetSupportedCoinPairs(t *testing.T) {
	t.Parallel()
	t.Run("sends the set coins", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name             string
			fromCoin, toCoin currency.Code
			exp              url.Values
		}{
			{name: "neither", exp: url.Values{}},
			{name: "from coin", fromCoin: currency.NewCode("shib"), exp: url.Values{"fromCoin": {"SHIB"}}},
			{name: "to coin", toCoin: currency.NewCode("KSHIB"), exp: url.Values{"toCoin": {"KSHIB"}}},
			{name: "both", fromCoin: currency.BTC, toCoin: currency.USDT, exp: url.Values{"fromCoin": {"BTC"}, "toCoin": {"USDT"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := signedRequestExchange(t, http.MethodGet, "/sapi/v1/otc/coinPairs", tc.exp, `[]`)
				_, err := ex.GetSupportedCoinPairs(t.Context(), tc.fromCoin, tc.toCoin)
				require.NoError(t, err, "GetSupportedCoinPairs must not error")
			})
		}
	})

	// supportedCoinPairsAs lists the supported coin pairs as a run of the given mode: live runs and recordings need
	// credentials alone, as listing the pairs changes nothing on the account, and only replays compare the reply with the
	// fixture's
	supportedCoinPairsAs := func(tb testing.TB, ex *Exchange, mocked, recording bool) {
		tb.Helper()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(tb, ex, mocked)
		result, err := ex.GetSupportedCoinPairs(tb.Context(), currency.EMPTYCODE, currency.EMPTYCODE)
		require.NoError(tb, err, "GetSupportedCoinPairs must not error")
		if mocked && !recording {
			exp := []CoinPairResponse{
				{FromCoin: currency.BTC, ToCoin: currency.USDT, FromCoinMinimumAmount: 0.1, FromCoinMaximumAmount: 100, ToCoinMinimumAmount: 1000, ToCoinMaximumAmount: 500000},
				{FromCoin: currency.USDT, ToCoin: currency.BNB, FromCoinMinimumAmount: 2000, FromCoinMaximumAmount: 600000, ToCoinMinimumAmount: 10, ToCoinMaximumAmount: 4000},
			}
			assert.Equal(tb, exp, result, "GetSupportedCoinPairs should decode every field")
		}
	}
	supportedCoinPairs := func(tb testing.TB, ex *Exchange) {
		tb.Helper()
		supportedCoinPairsAs(tb, ex, mockTests, ex.HTTPRecording)
	}
	// The fixture's pairs with one amount changed, so that only a comparison of every field tells them apart
	otherPairs := `[{"fromCoin":"BTC","toCoin":"USDT","fromCoinMinAmount":"0.1","fromCoinMaxAmount":"100","toCoinMinAmount":"1000","toCoinMaxAmount":"500000"},{"fromCoin":"USDT","toCoin":"BNB","fromCoinMinAmount":"2000","fromCoinMaxAmount":"600000","toCoinMinAmount":"10","toCoinMaxAmount":"4001"}]`

	t.Run("a recording requests the pairs with credentials alone", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			credentials *accounts.Credentials
			exp         []string
		}{
			{name: "with credentials", exp: []string{http.MethodGet + " /sapi/v1/otc/coinPairs"}},
			{name: "without credentials", credentials: new(accounts.Credentials)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				sent := requestsWhileRecording(t, func(tb testing.TB, ex *Exchange) {
					tb.Helper()
					// Lets the exchange send a request without credentials, so that only the test's own check can hold
					// it back
					ex.SkipAuthCheck = true
					if tc.credentials != nil {
						ex.SetCredentials(tc.credentials)
					}
					supportedCoinPairs(tb, ex)
				})
				assert.Equal(t, tc.exp, sent, "a recording should request the pairs only when the exchange has credentials")
			})
		}
	})

	t.Run("a recording accepts pairs unlike the fixture's", func(t *testing.T) {
		// Not parallel, as it swaps supportedCoinPairsAs, which the parallel subtests and the call for e use, for a spy
		if !mockTests {
			t.Skip("recordings run in the mock build")
		}
		body := supportedCoinPairsAs
		t.Cleanup(func() { supportedCoinPairsAs = body })
		var called, mocked, recording bool
		supportedCoinPairsAs = func(_ testing.TB, _ *Exchange, m, r bool) { called, mocked, recording = true, m, r }
		require.Empty(t, requestsWhileRecording(t, supportedCoinPairs), "the spy must send no request")
		require.True(t, called, "the call for e must pass its modes to the spy")
		ex := routedTestExchange(t, map[string]http.HandlerFunc{
			http.MethodGet + " /sapi/v1/otc/coinPairs": reply(t, url.Values{}, otherPairs),
		})
		body(t, ex, mocked, recording)
	})

	t.Run("a replay compares the pairs with the fixture's", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("replays run in the mock build")
		}
		ex := routedTestExchange(t, map[string]http.HandlerFunc{
			http.MethodGet + " /sapi/v1/otc/coinPairs": reply(t, url.Values{}, otherPairs),
		})
		failures := testutils.RecordFailures(t, func(tb testing.TB) {
			tb.Helper()
			supportedCoinPairs(tb, ex)
		})
		require.Len(t, failures, 1, "pairs unlike the fixture's must fail one check")
		assert.Contains(t, failures[0], "GetSupportedCoinPairs should decode every field", "a replay should compare the pairs with the fixture's")
	})

	t.Run("lists the pairs live or on replay", func(t *testing.T) {
		t.Parallel()
		supportedCoinPairs(t, e)
	})
}

func TestRequestForQuote(t *testing.T) {
	t.Parallel()
	_, err := e.RequestForQuote(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "RequestForQuote must reject a nil request")
	for _, tc := range []struct {
		name  string
		req   *QuoteRequest
		err   error
		param string
	}{
		{name: "no from coin", req: &QuoteRequest{ToCoin: currency.USDT, RequestCoin: currency.BTC, RequestAmount: 1}, err: currency.ErrCurrencyCodeEmpty, param: "fromCoin"},
		{name: "no to coin", req: &QuoteRequest{FromCoin: currency.BTC, RequestCoin: currency.BTC, RequestAmount: 1}, err: currency.ErrCurrencyCodeEmpty, param: "toCoin"},
		{name: "no request coin", req: &QuoteRequest{FromCoin: currency.BTC, ToCoin: currency.USDT, RequestAmount: 1}, err: currency.ErrCurrencyCodeEmpty, param: "requestCoin"},
		{name: "no request amount", req: &QuoteRequest{FromCoin: currency.BTC, ToCoin: currency.USDT, RequestCoin: currency.BTC}, err: order.ErrAmountIsInvalid, param: "amount"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := e.RequestForQuote(t.Context(), tc.req)
			require.ErrorIs(t, err, tc.err, "RequestForQuote must reject an incomplete request")
			assert.ErrorContains(t, err, tc.param, "RequestForQuote should name the missing parameter")
		})
	}

	t.Run("sends a fractional amount in full", func(t *testing.T) {
		t.Parallel()
		exp := url.Values{"fromCoin": {"SHIB"}, "toCoin": {"KSHIB"}, "requestCoin": {"SHIB"}, "requestAmount": {"50000.12345678"}}
		ex := signedRequestExchange(t, http.MethodPost, "/sapi/v1/otc/quotes", exp, `{}`)
		_, err := ex.RequestForQuote(t.Context(), &QuoteRequest{FromCoin: currency.SHIB, ToCoin: currency.NewCode("KSHIB"), RequestCoin: currency.SHIB, RequestAmount: 50000.12345678})
		require.NoError(t, err, "RequestForQuote must not error")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.RequestForQuote(t.Context(), &QuoteRequest{FromCoin: currency.USDC, ToCoin: currency.USD, RequestCoin: currency.USDC, RequestAmount: 5})
	require.NoError(t, err, "RequestForQuote must not error")
	require.NotNil(t, result, "RequestForQuote must return a quote")
	if mockTests && !e.HTTPRecording {
		exp := &QuoteResponse{
			QuoteID:        "9ef49bbf386a4a1294350d3331c0bd34",
			Symbol:         "USDCUSD",
			Ratio:          1,
			InverseRatio:   1,
			ValidTimestamp: types.Time(time.UnixMilli(1778611657644)),
			FromAmount:     5,
			ToAmount:       5,
		}
		assert.Equal(t, exp, result, "RequestForQuote should decode every field of a quote the account can settle")
	}

	result, err = e.RequestForQuote(t.Context(), &QuoteRequest{FromCoin: currency.BTC, ToCoin: currency.USDT, RequestCoin: currency.BTC, RequestAmount: 1})
	require.NoError(t, err, "RequestForQuote must not error")
	require.NotNil(t, result, "RequestForQuote must return a quote")
	if mockTests && !e.HTTPRecording {
		exp := &QuoteResponse{
			Symbol:         "BTCUSDT",
			Ratio:          50550.26,
			InverseRatio:   0.00001978,
			ValidTimestamp: types.Time(time.Unix(1641806714, 0)),
			FromAmount:     1,
			ToAmount:       50550.26,
		}
		assert.Equal(t, exp, result, "RequestForQuote should decode a quote the account cannot settle, which has no quote ID")
	}
}

func TestPlaceOverTheCounterTradeOrder(t *testing.T) {
	t.Parallel()
	_, err := e.PlaceOverTheCounterTradeOrder(t.Context(), "")
	require.ErrorIs(t, err, errQuoteIDRequired, "PlaceOverTheCounterTradeOrder must reject an empty quote ID")

	t.Run("posts the quote ID", func(t *testing.T) {
		t.Parallel()
		ex := signedRequestExchange(t, http.MethodPost, "/sapi/v1/otc/orders", url.Values{"quoteId": {"15848701022"}}, `{}`)
		_, err := ex.PlaceOverTheCounterTradeOrder(t.Context(), "15848701022")
		require.NoError(t, err, "PlaceOverTheCounterTradeOrder must not error")
	})

	// placeOrderAs places an order on a quote as a run of the given mode: replays place the fixture's quote and check the
	// recorded reply, while live runs and recordings place the quote they request
	placeOrderAs := func(tb testing.TB, ex *Exchange, mocked, recording bool) {
		tb.Helper()
		quoteID := "9ef49bbf386a4a1294350d3331c0bd34"
		if !mocked || recording {
			quote, err := ex.RequestForQuote(tb.Context(), &QuoteRequest{FromCoin: currency.USDC, ToCoin: currency.USD, RequestCoin: currency.USDC, RequestAmount: 5})
			require.NoError(tb, err, "RequestForQuote must not error")
			require.NotNil(tb, quote, "RequestForQuote must return a quote")
			if quote.QuoteID == "" {
				tb.Skip("the account holds too little USDC for a quote it can place")
			}
			quoteID = quote.QuoteID
		}
		result, err := ex.PlaceOverTheCounterTradeOrder(tb.Context(), quoteID)
		require.NoError(tb, err, "PlaceOverTheCounterTradeOrder must not error")
		require.NotNil(tb, result, "PlaceOverTheCounterTradeOrder must return the order")
		if mocked && !recording {
			exp := &PlaceOverTheCounterTradeOrderResponse{OrderID: "10002349", CreateTime: types.Time(time.Unix(1641906714, 0)), OrderStatus: OverTheCounterOrderStatusProcess}
			assert.Equal(tb, exp, result, "PlaceOverTheCounterTradeOrder should decode every field")
			return
		}
		assert.Equal(tb, OverTheCounterOrderStatusProcess, result.OrderStatus, "PlaceOverTheCounterTradeOrder should return an order still being processed")
	}
	// placeOrder places an order on a quote as this run's mode and ex's recording require
	placeOrder := func(tb testing.TB, ex *Exchange) {
		tb.Helper()
		placeOrderAs(tb, ex, mockTests, ex.HTTPRecording)
	}

	t.Run("a recording places an order on the quote it requests", func(t *testing.T) {
		t.Parallel()
		ex := routedTestExchange(t, map[string]http.HandlerFunc{
			http.MethodPost + " /sapi/v1/otc/quotes": reply(t, nil, `{"quoteId":"recorded-quote","symbol":"USDCUSD","ratio":"1","inverseRatio":"1","validTimestamp":1778611657644,"fromAmount":"5","toAmount":"5"}`),
			http.MethodPost + " /sapi/v1/otc/orders": func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, url.Values{"quoteId": {"recorded-quote"}}, signedQuery(t, r), "a recording should place the quote it requested")
				writeResponse(t, w, `{"orderId":"1","createTime":1778611650000,"orderStatus":"PROCESS"}`)
			},
		})
		placeOrderAs(t, ex, true, true)
	})

	t.Run("a recording requests a quote first", func(t *testing.T) {
		t.Parallel()
		sent := requestsWhileRecording(t, placeOrder)
		assert.Equal(t, []string{http.MethodPost + " /sapi/v1/otc/quotes"}, sent, "a recording should request a quote before placing an order")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	placeOrder(t, e)
}

func TestGetOverTheCounterTradeOrder(t *testing.T) {
	t.Parallel()
	_, err := e.GetOverTheCounterTradeOrder(t.Context(), "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetOverTheCounterTradeOrder must reject an empty order ID")

	t.Run("decodes the order", func(t *testing.T) {
		t.Parallel()
		body := `{"quoteId":"15848645308","orderId":"10002380","orderStatus":"PROCESS","fromCoin":"SHIB","fromAmount":"10000","toCoin":"KSHIB","toAmount":"10","ratio":"0.001","inverseRatio":"1000","createTime":1641916714}`
		ex := signedRequestExchange(t, http.MethodGet, "/sapi/v1/otc/orders/10002380", url.Values{}, body)
		result, err := ex.GetOverTheCounterTradeOrder(t.Context(), "10002380")
		require.NoError(t, err, "GetOverTheCounterTradeOrder must not error")
		exp := &OverTheCounterTradeOrderResponse{
			QuoteID:      "15848645308",
			OrderID:      "10002380",
			OrderStatus:  OverTheCounterOrderStatusProcess,
			FromCoin:     currency.SHIB,
			FromAmount:   10000,
			ToCoin:       currency.NewCode("KSHIB"),
			ToAmount:     10,
			Ratio:        0.001,
			InverseRatio: 1000,
			CreateTime:   types.Time(time.Unix(1641916714, 0)),
		}
		assert.Equal(t, exp, result, "GetOverTheCounterTradeOrder should decode every field")
	})

	t.Run("escapes the order ID in the path", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/sapi/v1/otc/orders/"+url.PathEscape("1/2?3"), r.URL.EscapedPath(), "GetOverTheCounterTradeOrder should escape the order ID")
			assert.Equal(t, url.Values{}, signedQuery(t, r), "GetOverTheCounterTradeOrder should send no parameters besides the signed ones")
			writeResponse(t, w, `{}`)
		})
		_, err := ex.GetOverTheCounterTradeOrder(t.Context(), "1/2?3")
		require.NoError(t, err, "GetOverTheCounterTradeOrder must not error")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	orders, err := e.GetAllOverTheCounterTradeOrders(t.Context(), nil)
	require.NoError(t, err, "GetAllOverTheCounterTradeOrders must not error")
	require.NotNil(t, orders, "GetAllOverTheCounterTradeOrders must return a page of orders")
	if len(orders.Rows) == 0 {
		t.Skip("the account has no over-the-counter orders to query")
	}
	result, err := e.GetOverTheCounterTradeOrder(t.Context(), orders.Rows[0].OrderID)
	require.NoError(t, err, "GetOverTheCounterTradeOrder must not error")
	require.NotNil(t, result, "GetOverTheCounterTradeOrder must return the order")
	if mockTests && !e.HTTPRecording {
		exp := &OverTheCounterTradeOrderResponse{
			QuoteID:      "4e5446f2cc6f44ab86ab02abf19a2fd2",
			OrderID:      "10002349",
			OrderStatus:  OverTheCounterOrderStatusSuccess,
			FromCoin:     currency.BTC,
			FromAmount:   1,
			ToCoin:       currency.USDT,
			ToAmount:     50550.26,
			Ratio:        50550.26,
			InverseRatio: 0.00001978,
			CreateTime:   types.Time(time.Unix(1641806714, 0)),
		}
		assert.Equal(t, exp, result, "GetOverTheCounterTradeOrder should decode every field")
		return
	}
	assert.Equal(t, orders.Rows[0].OrderID, result.OrderID, "GetOverTheCounterTradeOrder should return the requested order")
}

func TestGetAllOverTheCounterTradeOrders(t *testing.T) {
	t.Parallel()
	start := time.UnixMilli(1641806714000)
	_, err := e.GetAllOverTheCounterTradeOrders(t.Context(), &OverTheCounterTradeOrdersRequest{StartTime: start, EndTime: start.Add(-time.Second)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetAllOverTheCounterTradeOrders must reject a start after the end")

	t.Run("sends the set filters", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *OverTheCounterTradeOrdersRequest
			exp  url.Values
		}{
			{name: "nil request", exp: url.Values{}},
			{
				name: "every filter",
				req:  &OverTheCounterTradeOrdersRequest{OrderID: "10002349", FromCoin: currency.BTC, ToCoin: currency.USDT, StartTime: start, EndTime: start.Add(time.Hour), Page: 2, Limit: 100},
				exp:  url.Values{"orderId": {"10002349"}, "fromCoin": {"BTC"}, "toCoin": {"USDT"}, "startTime": {"1641806714000"}, "endTime": {"1641810314000"}, "page": {"2"}, "limit": {"100"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := signedRequestExchange(t, http.MethodGet, "/sapi/v1/otc/orders", tc.exp, `{}`)
				_, err := ex.GetAllOverTheCounterTradeOrders(t.Context(), tc.req)
				require.NoError(t, err, "GetAllOverTheCounterTradeOrders must not error")
			})
		}
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetAllOverTheCounterTradeOrders(t.Context(), nil)
	require.NoError(t, err, "GetAllOverTheCounterTradeOrders must not error")
	require.NotNil(t, result, "GetAllOverTheCounterTradeOrders must return a page of orders")
	if mockTests && !e.HTTPRecording {
		exp := &OverTheCounterTradeOrdersResponse{
			Total: 2,
			Rows: []OverTheCounterTradeOrderResponse{
				{
					QuoteID:      "4e5446f2cc6f44ab86ab02abf19a2fd2",
					OrderID:      "10002349",
					OrderStatus:  OverTheCounterOrderStatusSuccess,
					FromCoin:     currency.BTC,
					FromAmount:   1,
					ToCoin:       currency.USDT,
					ToAmount:     50550.26,
					Ratio:        50550.26,
					InverseRatio: 0.00001978,
					CreateTime:   types.Time(time.Unix(1641806714, 0)),
				},
				{
					QuoteID:      "15848645308",
					OrderID:      "10002380",
					OrderStatus:  OverTheCounterOrderStatusProcess,
					FromCoin:     currency.SHIB,
					FromAmount:   10000,
					ToCoin:       currency.NewCode("KSHIB"),
					ToAmount:     10,
					Ratio:        0.001,
					InverseRatio: 1000,
					CreateTime:   types.Time(time.Unix(1641916714, 0)),
				},
			},
		}
		assert.Equal(t, exp, result, "GetAllOverTheCounterTradeOrders should decode the total and every field of each order")
	}
}

func TestGetAllOneClickBuySellTradeOrders(t *testing.T) {
	t.Parallel()
	start := time.UnixMilli(1641806714000)
	_, err := e.GetAllOneClickBuySellTradeOrders(t.Context(), &OneClickBuySellTradeOrdersRequest{StartTime: start, EndTime: start.Add(-time.Second)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetAllOneClickBuySellTradeOrders must reject a start after the end")

	t.Run("sends the set filters", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *OneClickBuySellTradeOrdersRequest
			exp  url.Values
		}{
			{name: "nil request", exp: url.Values{}},
			{name: "end time alone", req: &OneClickBuySellTradeOrdersRequest{EndTime: start}, exp: url.Values{"endTime": {"1641806714000"}}},
			{
				name: "every filter",
				req:  &OneClickBuySellTradeOrdersRequest{OrderID: "1000238000", StartTime: start, EndTime: start.Add(time.Hour), Page: 2, Limit: 100},
				exp:  url.Values{"orderId": {"1000238000"}, "startTime": {"1641806714000"}, "endTime": {"1641810314000"}, "page": {"2"}, "limit": {"100"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := signedRequestExchange(t, http.MethodGet, "/sapi/v1/ocbs/orders", tc.exp, `{}`)
				_, err := ex.GetAllOneClickBuySellTradeOrders(t.Context(), tc.req)
				require.NoError(t, err, "GetAllOneClickBuySellTradeOrders must not error")
			})
		}
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetAllOneClickBuySellTradeOrders(t.Context(), nil)
	require.NoError(t, err, "GetAllOneClickBuySellTradeOrders must not error")
	require.NotNil(t, result, "GetAllOneClickBuySellTradeOrders must return a page of orders")
	if mockTests && !e.HTTPRecording {
		exp := &OneClickBuySellTradeOrdersResponse{
			Total: 2,
			DataList: []OneClickBuySellTradeOrder{
				{
					QuoteID:     "4e5446f2cc6f44ab86ab02abf19a7654",
					OrderID:     "10090821212",
					OrderStatus: OverTheCounterOrderStatusSuccess,
					FromCoin:    currency.BTC,
					FromAmount:  1,
					ToCoin:      currency.USD,
					ToAmount:    50550.26,
					FeeCoin:     currency.USD,
					FeeAmount:   0.26,
					Ratio:       50550.26,
					CreateTime:  types.Time(time.Unix(1641806714, 0)),
				},
				{
					QuoteID:     "4e5446f2cc6f44ab86ab02abf19abvd",
					OrderID:     "1000238000",
					OrderStatus: OverTheCounterOrderStatusFail,
					FromCoin:    currency.USD,
					FromAmount:  1000.5,
					ToCoin:      currency.ETH,
					ToAmount:    0.5,
					FeeCoin:     currency.USD,
					FeeAmount:   0.5,
					Ratio:       2000,
					CreateTime:  types.Time(time.Unix(1641916714, 0)),
				},
			},
		}
		assert.Equal(t, exp, result, "GetAllOneClickBuySellTradeOrders should decode the total and every field of each order")
	}
}
