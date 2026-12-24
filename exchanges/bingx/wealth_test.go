package bingx

import (
	"io"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestGetDualCurrencyProducts(t *testing.T) {
	t.Parallel()
	t.Run("nil request", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetDualCurrencyProducts(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "GetDualCurrencyProducts should reject a nil request")
	})
	for _, tc := range []struct {
		name string
		arg  *DualCurrencyProductsRequest
	}{
		{name: "begin duration of part of a day", arg: &DualCurrencyProductsRequest{BeginDuration: 36 * time.Hour}},
		{name: "end duration of part of a day", arg: &DualCurrencyProductsRequest{EndDuration: 36 * time.Hour}},
		{name: "negative duration", arg: &DualCurrencyProductsRequest{Duration: -24 * time.Hour}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestServerExchange(t, func(http.ResponseWriter, *http.Request) {
				assert.Failf(t, "unexpected request", "GetDualCurrencyProducts should send no request for a %s", tc.name)
			})
			_, err := ex.GetDualCurrencyProducts(t.Context(), tc.arg)
			assert.ErrorIsf(t, err, errDualCurrencyInvalidDuration, "GetDualCurrencyProducts should refuse a %s", tc.name)
		})
	}
	t.Run("every filter sent", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodPost, r.Method, "method should be POST")
			verifyQuerySignature(t, r.URL.RawQuery)
			q := r.URL.Query()
			q.Del("timestamp")
			q.Del("signature")
			exp := url.Values{
				"pageIndex": {"2"}, "pageSize": {"20"}, "beginDuration": {"1"}, "endDuration": {"7"}, "duration": {"3"},
				"investmentAsset": {"ETH"}, "exerciseAsset": {"USDT"}, "direction": {"PUT"}, "recvWindow": {"5000"},
			}
			assert.Equal(t, exp, q, "every filter should be sent")
			_, _ = io.WriteString(w, `{"code":0,"msg":"success","data":{"direction":"PUT"}}`)
		})
		result, err := ex.GetDualCurrencyProducts(t.Context(), &DualCurrencyProductsRequest{
			PageIndex:       2,
			PageSize:        20,
			BeginDuration:   24 * time.Hour,
			EndDuration:     7 * 24 * time.Hour,
			Duration:        3 * 24 * time.Hour,
			InvestmentAsset: currency.ETH.Lower(),
			ExerciseAsset:   currency.USDT,
			Direction:       DualCurrencyDirectionPut,
		})
		require.NoError(t, err, "GetDualCurrencyProducts must not error")
		assert.Equal(t, &DualCurrencyProductsResponse{Direction: DualCurrencyDirectionPut}, result, "GetDualCurrencyProducts should decode the reply")
	})
	t.Run("durations in days", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"code":0,"msg":"","data":{"recommendVo":{"duration":1},"subVos":[{"duration":"2","items":[{"duration":3}]}],"durationRangeList":[{"lowerLimit":4,"upperLimit":"5"}]}}`)
		})
		result, err := ex.GetDualCurrencyProducts(t.Context(), &DualCurrencyProductsRequest{})
		require.NoError(t, err, "GetDualCurrencyProducts must not error")
		exp := &DualCurrencyProductsResponse{
			RecommendValueObject: DualCurrencyRecommendedProduct{Duration: types.DurationDays(24 * time.Hour)},
			SubValueObjects: []DualCurrencyProductGroup{{
				Duration: types.DurationDays(2 * 24 * time.Hour),
				Items:    []DualCurrencyProduct{{Duration: types.DurationDays(3 * 24 * time.Hour)}},
			}},
			DurationRangeList: []DualCurrencyDurationRange{{LowerLimit: types.DurationDays(4 * 24 * time.Hour), UpperLimit: types.DurationDays(5 * 24 * time.Hour)}},
		}
		assert.Equal(t, exp, result, "GetDualCurrencyProducts should read every duration in days")
	})
	t.Run("stock keeping units", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"code":0,"msg":"","data":{"recommendVo":{"sku":"DUAL-BTC-USDT-CALL-8H"},"subVos":[{"items":[{"sku":"DUAL-BTC-USDT-PUT-8H"}]}]}}`)
		})
		result, err := ex.GetDualCurrencyProducts(t.Context(), &DualCurrencyProductsRequest{})
		require.NoError(t, err, "GetDualCurrencyProducts must not error")
		exp := &DualCurrencyProductsResponse{
			RecommendValueObject: DualCurrencyRecommendedProduct{StockKeepingUnit: "DUAL-BTC-USDT-CALL-8H"},
			SubValueObjects:      []DualCurrencyProductGroup{{Items: []DualCurrencyProduct{{StockKeepingUnit: "DUAL-BTC-USDT-PUT-8H"}}}},
		}
		assert.Equal(t, exp, result, "GetDualCurrencyProducts should read each product's stock keeping unit")
	})
	t.Run("expiry time and sold out products", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"code":0,"msg":"","data":{"subVos":[{"expiryTime":"1767254400000","items":[{"soldOut":1},{"soldOut":0}]}]}}`)
		})
		result, err := ex.GetDualCurrencyProducts(t.Context(), &DualCurrencyProductsRequest{})
		require.NoError(t, err, "GetDualCurrencyProducts must not error")
		exp := &DualCurrencyProductsResponse{SubValueObjects: []DualCurrencyProductGroup{{
			ExpiryTime: types.Time(time.UnixMilli(1767254400000)),
			Items:      []DualCurrencyProduct{{SoldOut: true}, {}},
		}}}
		assert.Equal(t, exp, result, "GetDualCurrencyProducts should read the expiry time and which products are sold out")
	})
	t.Run("valid request", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetDualCurrencyProducts(t.Context(), &DualCurrencyProductsRequest{
			PageSize:        10,
			InvestmentAsset: currency.BTC,
			ExerciseAsset:   currency.USDT,
			Direction:       DualCurrencyDirectionCall,
		})
		require.NoError(t, err, "GetDualCurrencyProducts must not error")
		require.NotNil(t, result, "GetDualCurrencyProducts must return a result")
		if !mockTests {
			return
		}
		exp := &DualCurrencyProductsResponse{
			InvestmentAsset:      currency.BTC,
			ExerciseAsset:        currency.USDT,
			Direction:            DualCurrencyDirectionCall,
			RecommendValueObject: DualCurrencyRecommendedProduct{Duration: types.DurationDays(24 * time.Hour)},
			SubValueObjects: []DualCurrencyProductGroup{{
				Duration: types.DurationDays(24 * time.Hour),
				Items:    []DualCurrencyProduct{{Duration: types.DurationDays(24 * time.Hour)}},
			}},
			DurationRangeList: []DualCurrencyDurationRange{{UpperLimit: types.DurationDays(7 * 24 * time.Hour)}},
		}
		assert.Equal(t, exp, result, "GetDualCurrencyProducts should decode the documented example")
	})
}

func TestSetDays(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		duration time.Duration
		expected url.Values
		err      error
	}{
		{name: "zero left out", expected: url.Values{}},
		{name: "one day", duration: 24 * time.Hour, expected: url.Values{"duration": {"1"}}},
		{name: "a week", duration: 7 * 24 * time.Hour, expected: url.Values{"duration": {"7"}}},
		{name: "negative", duration: -24 * time.Hour, expected: url.Values{}, err: errDualCurrencyInvalidDuration},
		{name: "part of a day", duration: 36 * time.Hour, expected: url.Values{}, err: errDualCurrencyInvalidDuration},
		{name: "a nanosecond over a day", duration: 24*time.Hour + time.Nanosecond, expected: url.Values{}, err: errDualCurrencyInvalidDuration},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params := url.Values{}
			require.ErrorIs(t, setDays(params, "duration", tc.duration), tc.err, "setDays must return the expected error")
			assert.Equal(t, tc.expected, params, "setDays should set the duration in whole days alone")
		})
	}
}

func TestGetDualCurrencyPreOrderQuote(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		arg  *DualCurrencyPreOrderQuoteRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "missing stock keeping unit", arg: &DualCurrencyPreOrderQuoteRequest{StrikePrice: 77900, ProductID: 1234567890}, err: errDualCurrencyStockKeepingUnitRequired},
		{name: "missing strike price", arg: &DualCurrencyPreOrderQuoteRequest{StockKeepingUnit: "DUAL-BTC-USDT-CALL-8H", ProductID: 1234567890}, err: errDualCurrencyStrikePriceRequired},
		{name: "missing product ID", arg: &DualCurrencyPreOrderQuoteRequest{StockKeepingUnit: "DUAL-BTC-USDT-CALL-8H", StrikePrice: 77900}, err: errDualCurrencyProductIDRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := e.GetDualCurrencyPreOrderQuote(t.Context(), tc.arg)
			assert.ErrorIs(t, err, tc.err, "GetDualCurrencyPreOrderQuote should reject the request")
		})
	}
	t.Run("duration in days", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"code":0,"msg":"","data":{"duration":3}}`)
		})
		result, err := ex.GetDualCurrencyPreOrderQuote(t.Context(), &DualCurrencyPreOrderQuoteRequest{StockKeepingUnit: "DUAL-BTC-USDT-CALL-8H", StrikePrice: 77900, ProductID: 1234567890})
		require.NoError(t, err, "GetDualCurrencyPreOrderQuote must not error")
		assert.Equal(t, &DualCurrencyPreOrderQuoteResponse{Duration: types.DurationDays(3 * 24 * time.Hour)}, result, "GetDualCurrencyPreOrderQuote should read the duration in days")
	})
	t.Run("stock keeping unit", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"code":0,"msg":"","data":{"sku":"DUAL-BTC-USDT-CALL-8H"}}`)
		})
		result, err := ex.GetDualCurrencyPreOrderQuote(t.Context(), &DualCurrencyPreOrderQuoteRequest{StockKeepingUnit: "DUAL-BTC-USDT-CALL-8H", StrikePrice: 77900, ProductID: 1234567890})
		require.NoError(t, err, "GetDualCurrencyPreOrderQuote must not error")
		assert.Equal(t, &DualCurrencyPreOrderQuoteResponse{StockKeepingUnit: "DUAL-BTC-USDT-CALL-8H"}, result, "GetDualCurrencyPreOrderQuote should read the stock keeping unit")
	})
	t.Run("times", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"code":0,"msg":"","data":{"purchaseEndTime":"1767250800000","expiryTime":"1767254400000","settledTime":"1767258000000","startCloseTime":"1767168000000"}}`)
		})
		result, err := ex.GetDualCurrencyPreOrderQuote(t.Context(), &DualCurrencyPreOrderQuoteRequest{StockKeepingUnit: "DUAL-BTC-USDT-CALL-8H", StrikePrice: 77900, ProductID: 1234567890})
		require.NoError(t, err, "GetDualCurrencyPreOrderQuote must not error")
		exp := &DualCurrencyPreOrderQuoteResponse{
			PurchaseEndTime: types.Time(time.UnixMilli(1767250800000)),
			ExpiryTime:      types.Time(time.UnixMilli(1767254400000)),
			SettledTime:     types.Time(time.UnixMilli(1767258000000)),
			StartCloseTime:  types.Time(time.UnixMilli(1767168000000)),
		}
		assert.Equal(t, exp, result, "GetDualCurrencyPreOrderQuote should read each time")
	})
	t.Run("valid request", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetDualCurrencyPreOrderQuote(t.Context(), &DualCurrencyPreOrderQuoteRequest{
			StockKeepingUnit: "DUAL-BTC-USDT-CALL-8H",
			StrikePrice:      77900,
			ProductID:        1234567890,
		})
		require.NoError(t, err, "GetDualCurrencyPreOrderQuote must not error")
		require.NotNil(t, result, "GetDualCurrencyPreOrderQuote must return a result")
		if !mockTests {
			return
		}
		assert.Equal(t, &DualCurrencyPreOrderQuoteResponse{}, result, "GetDualCurrencyPreOrderQuote should decode the documented example, whose values are all empty")
	})
}

func TestPlaceDualCurrencyOrder(t *testing.T) {
	t.Parallel()
	valid := DualCurrencyOrderRequest{
		InvestmentAsset:     currency.BTC,
		ExerciseAsset:       currency.USDT,
		Amount:              0.01,
		SelectAccounts:      []DualCurrencyAccount{DualCurrencyAccountFund},
		StockKeepingUnit:    "DUAL-BTC-USDT-CALL-8H",
		ProductID:           1234567890,
		StrikePrice:         77900,
		QuoteID:             "quote_id_from_pre_order",
		SettleTargetAccount: DualCurrencyAccountFund,
	}
	for _, tc := range []struct {
		name   string
		modify func(*DualCurrencyOrderRequest)
		err    error
	}{
		{name: "missing amount", modify: func(r *DualCurrencyOrderRequest) { r.Amount = 0 }, err: order.ErrAmountIsInvalid},
		{name: "negative amount", modify: func(r *DualCurrencyOrderRequest) { r.Amount = -1 }, err: order.ErrAmountIsInvalid},
		{name: "missing stock keeping unit", modify: func(r *DualCurrencyOrderRequest) { r.StockKeepingUnit = "" }, err: errDualCurrencyStockKeepingUnitRequired},
		{name: "missing product ID", modify: func(r *DualCurrencyOrderRequest) { r.ProductID = 0 }, err: errDualCurrencyProductIDRequired},
		{name: "missing strike price", modify: func(r *DualCurrencyOrderRequest) { r.StrikePrice = 0 }, err: errDualCurrencyStrikePriceRequired},
		{name: "missing quote ID", modify: func(r *DualCurrencyOrderRequest) { r.QuoteID = "" }, err: errDualCurrencyQuoteIDRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			arg := valid
			tc.modify(&arg)
			_, err := e.PlaceDualCurrencyOrder(t.Context(), &arg)
			assert.ErrorIs(t, err, tc.err, "PlaceDualCurrencyOrder should reject the request")
		})
	}
	t.Run("nil request", func(t *testing.T) {
		t.Parallel()
		_, err := e.PlaceDualCurrencyOrder(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "PlaceDualCurrencyOrder should reject a nil request")
	})
	for _, tc := range []struct {
		name         string
		order        DualCurrencyOrderRequest
		body, signed string
	}{
		{
			name: "accounts sent as a JSON array",
			order: DualCurrencyOrderRequest{
				Amount:              0.01,
				SelectAccounts:      []DualCurrencyAccount{DualCurrencyAccountFund, DualCurrencyAccountSpot},
				StockKeepingUnit:    "DUAL-BTC-USDT-CALL-8H",
				ProductID:           1234567890,
				StrikePrice:         77900.5,
				QuoteID:             "quote_id_from_pre_order",
				SettleTargetAccount: DualCurrencyAccountSpot,
			},
			body:   `{"amount":"0.01","productId":1234567890,"quoteId":"quote_id_from_pre_order","selectAccounts":["FUND","SPOT"],"settleTargetAccount":"SPOT","sku":"DUAL-BTC-USDT-CALL-8H","strikePrice":"77900.5"}`,
			signed: `amount=0.01&productId=1234567890&quoteId=quote_id_from_pre_order&recvWindow=5000&selectAccounts=["FUND","SPOT"]&settleTargetAccount=SPOT&sku=DUAL-BTC-USDT-CALL-8H&strikePrice=77900.5&timestamp=TIME`,
		},
		{
			name: "accounts with the exercise asset",
			order: DualCurrencyOrderRequest{
				ExerciseAsset:    currency.USDT.Lower(),
				Amount:           0.0123,
				SelectAccounts:   []DualCurrencyAccount{DualCurrencyAccountFund, DualCurrencyAccountSpot},
				StockKeepingUnit: "DUAL-BTC-USDT-CALL-8H",
				ProductID:        1800000000000000001,
				StrikePrice:      77900.5,
				QuoteID:          "q1",
			},
			body:   `{"amount":"0.0123","exerciseAsset":"USDT","productId":1800000000000000001,"quoteId":"q1","selectAccounts":["FUND","SPOT"],"sku":"DUAL-BTC-USDT-CALL-8H","strikePrice":"77900.5"}`,
			signed: `amount=0.0123&exerciseAsset=USDT&productId=1800000000000000001&quoteId=q1&recvWindow=5000&selectAccounts=["FUND","SPOT"]&sku=DUAL-BTC-USDT-CALL-8H&strikePrice=77900.5&timestamp=TIME`,
		},
		{
			name: "settlement account with the investment asset",
			order: DualCurrencyOrderRequest{
				InvestmentAsset:     currency.BTC.Lower(),
				Amount:              0.0123,
				StockKeepingUnit:    "DUAL-BTC-USDT-CALL-8H",
				ProductID:           1800000000000000001,
				StrikePrice:         77900.5,
				QuoteID:             "q1",
				SettleTargetAccount: DualCurrencyAccountSpot,
			},
			body:   `{"amount":"0.0123","investmentAsset":"BTC","productId":1800000000000000001,"quoteId":"q1","settleTargetAccount":"SPOT","sku":"DUAL-BTC-USDT-CALL-8H","strikePrice":"77900.5"}`,
			signed: `amount=0.0123&investmentAsset=BTC&productId=1800000000000000001&quoteId=q1&recvWindow=5000&settleTargetAccount=SPOT&sku=DUAL-BTC-USDT-CALL-8H&strikePrice=77900.5&timestamp=TIME`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var query string
			ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodPost, r.Method, "method should be POST")
				assert.Equal(t, "/openApi/wealth/v1/product/dual-currency/order", r.URL.Path, "path should be the place order path")
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err, "reading the body should not error")
				assert.JSONEq(t, tc.body, string(body), "the body should hold the order's fields, without the optional ones left empty")
				assert.Contains(t, string(body), `"productId":`+strconv.FormatUint(tc.order.ProductID, 10), "the body should hold the product ID exactly")
				query = r.URL.RawQuery
				_, _ = io.WriteString(w, `{"code":0,"msg":"success","data":{"orderNo":"1","bizCode":0}}`)
			})
			result, err := ex.PlaceDualCurrencyOrder(t.Context(), &tc.order)
			require.NoError(t, err, "PlaceDualCurrencyOrder must not error")
			assert.Equal(t, &DualCurrencyOrderResponse{OrderNumber: "1"}, result, "PlaceDualCurrencyOrder should decode the reply")
			verifyBodyAndQuerySignature(t, query, tc.signed)
		})
	}
	t.Run("refused order", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"code":100400,"msg":"Request body is required","timestamp":1797412080450}`)
		})
		arg := valid
		result, err := ex.PlaceDualCurrencyOrder(t.Context(), &arg)
		require.ErrorIs(t, err, errAPIResponse, "PlaceDualCurrencyOrder must return BingX's refusal")
		assert.Nil(t, result, "PlaceDualCurrencyOrder should return no order for a refusal")
	})
	t.Run("stock keeping unit", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"code":0,"msg":"","data":{"sku":"DUAL-BTC-USDT-CALL-8H"}}`)
		})
		arg := valid
		result, err := ex.PlaceDualCurrencyOrder(t.Context(), &arg)
		require.NoError(t, err, "PlaceDualCurrencyOrder must not error")
		assert.Equal(t, &DualCurrencyOrderResponse{StockKeepingUnit: "DUAL-BTC-USDT-CALL-8H"}, result, "PlaceDualCurrencyOrder should read the stock keeping unit")
	})
	t.Run("times", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"code":0,"msg":"","data":{"expiryTime":"1767254400000","settledTime":"1767258000000","startCloseTime":"1767168000000"}}`)
		})
		arg := valid
		result, err := ex.PlaceDualCurrencyOrder(t.Context(), &arg)
		require.NoError(t, err, "PlaceDualCurrencyOrder must not error")
		exp := &DualCurrencyOrderResponse{
			ExpiryTime:     types.Time(time.UnixMilli(1767254400000)),
			SettledTime:    types.Time(time.UnixMilli(1767258000000)),
			StartCloseTime: types.Time(time.UnixMilli(1767168000000)),
		}
		assert.Equal(t, exp, result, "PlaceDualCurrencyOrder should read each time")
	})
	t.Run("valid request", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		arg := valid
		result, err := e.PlaceDualCurrencyOrder(t.Context(), &arg)
		require.NoError(t, err, "PlaceDualCurrencyOrder must not error")
		require.NotNil(t, result, "PlaceDualCurrencyOrder must return a result")
		if !mockTests {
			return
		}
		assert.Equal(t, &DualCurrencyOrderResponse{OrderNumber: "1800000000000000001"}, result, "PlaceDualCurrencyOrder should decode the documented example, which gives only an order number")
	})
}

func TestGetDualCurrencyPositions(t *testing.T) {
	t.Parallel()
	t.Run("order number sent", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodGet, r.Method, "method should be GET")
			assert.Equal(t, "1234", r.URL.Query().Get("orderNo"), "the order number should be sent")
			_, _ = io.WriteString(w, `{"code":0,"msg":"success","data":[{"orderNo":"1234","status":7}]}`)
		})
		result, err := ex.GetDualCurrencyPositions(t.Context(), "1234")
		require.NoError(t, err, "GetDualCurrencyPositions must not error")
		assert.Equal(t, []DualCurrencyPositionResponse{{OrderNumber: "1234", Status: DualCurrencyOrderStatusSettled}}, result, "GetDualCurrencyPositions should decode the reply")
	})
	t.Run("times", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"code":0,"msg":"","data":[{"expiryTime":"1767254400000","createTime":"1767164400000"}]}`)
		})
		result, err := ex.GetDualCurrencyPositions(t.Context(), "")
		require.NoError(t, err, "GetDualCurrencyPositions must not error")
		exp := []DualCurrencyPositionResponse{{ExpiryTime: types.Time(time.UnixMilli(1767254400000)), CreateTime: types.Time(time.UnixMilli(1767164400000))}}
		assert.Equal(t, exp, result, "GetDualCurrencyPositions should read each time")
	})
	t.Run("valid request", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetDualCurrencyPositions(t.Context(), "")
		require.NoError(t, err, "GetDualCurrencyPositions must not error")
		if !mockTests {
			return
		}
		exp := []DualCurrencyPositionResponse{{Status: DualCurrencyOrderStatusConfirmingShares}}
		assert.Equal(t, exp, result, "GetDualCurrencyPositions should decode the documented example")
	})
}

func TestGetDualCurrencyOrderRecords(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		arg  *DualCurrencyOrderRecordsRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "missing page ID", arg: &DualCurrencyOrderRecordsRequest{PageSize: 10}, err: errPageIndexRequired},
		{name: "missing page size", arg: &DualCurrencyOrderRecordsRequest{PageID: 1}, err: errPageSizeRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := e.GetDualCurrencyOrderRecords(t.Context(), tc.arg)
			assert.ErrorIs(t, err, tc.err, "GetDualCurrencyOrderRecords should reject the request")
		})
	}
	t.Run("order number sent", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			for k, v := range map[string]string{"orderNo": "1234", "pageId": "2", "pageSize": "5"} {
				assert.Equalf(t, v, q.Get(k), "%s should be sent", k)
			}
			_, _ = io.WriteString(w, `{"code":0,"msg":"success","data":{"total":6,"pages":2,"current":2,"size":5,"records":[]}}`)
		})
		result, err := ex.GetDualCurrencyOrderRecords(t.Context(), &DualCurrencyOrderRecordsRequest{OrderNumber: "1234", PageID: 2, PageSize: 5})
		require.NoError(t, err, "GetDualCurrencyOrderRecords must not error")
		exp := &DualCurrencyOrderRecordsResponse{Total: 6, Pages: 2, Current: 2, Size: 5, Records: []DualCurrencyOrderRecord{}}
		assert.Equal(t, exp, result, "GetDualCurrencyOrderRecords should decode the reply")
	})
	t.Run("stock keeping unit", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"code":0,"msg":"success","data":{"records":[{"sku":"DUAL-BTC-USDT-CALL-8H"}]}}`)
		})
		result, err := ex.GetDualCurrencyOrderRecords(t.Context(), &DualCurrencyOrderRecordsRequest{PageID: 1, PageSize: 10})
		require.NoError(t, err, "GetDualCurrencyOrderRecords must not error")
		assert.Equal(t, &DualCurrencyOrderRecordsResponse{Records: []DualCurrencyOrderRecord{{StockKeepingUnit: "DUAL-BTC-USDT-CALL-8H"}}}, result, "GetDualCurrencyOrderRecords should read the stock keeping unit")
	})
	t.Run("times", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"code":0,"msg":"","data":{"records":[{"expiryTime":"1767254400000","settledTime":"1767258000000","createTime":"1767164400000"}]}}`)
		})
		result, err := ex.GetDualCurrencyOrderRecords(t.Context(), &DualCurrencyOrderRecordsRequest{PageID: 1, PageSize: 10})
		require.NoError(t, err, "GetDualCurrencyOrderRecords must not error")
		exp := &DualCurrencyOrderRecordsResponse{Records: []DualCurrencyOrderRecord{{
			ExpiryTime:  types.Time(time.UnixMilli(1767254400000)),
			SettledTime: types.Time(time.UnixMilli(1767258000000)),
			CreateTime:  types.Time(time.UnixMilli(1767164400000)),
		}}}
		assert.Equal(t, exp, result, "GetDualCurrencyOrderRecords should read each time")
	})
	t.Run("valid request", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetDualCurrencyOrderRecords(t.Context(), &DualCurrencyOrderRecordsRequest{PageID: 1, PageSize: 10})
		require.NoError(t, err, "GetDualCurrencyOrderRecords must not error")
		require.NotNil(t, result, "GetDualCurrencyOrderRecords must return a result")
		if !mockTests {
			return
		}
		exp := &DualCurrencyOrderRecordsResponse{
			Current: 1,
			Size:    10,
			Records: []DualCurrencyOrderRecord{{Status: DualCurrencyOrderStatusSettled, Duration: types.DurationDays(24 * time.Hour)}},
		}
		assert.Equal(t, exp, result, "GetDualCurrencyOrderRecords should decode the documented example")
	})
}
